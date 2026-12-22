import { randomUUID } from 'node:crypto'
import { readFile, stat } from 'node:fs/promises'
import { homedir } from 'node:os'
import { basename, isAbsolute, join, resolve } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { createRuntime, interactionId, light, page, RpcError } from '../../runtime-sdk/index.js'
import { extractShellGates, matchShellGate } from '../../runtime-sdk/lib/shell-gates.js'
import { acpArgs, KiroAcp } from './acp.js'
import { assistantMcpServers, hasCommandField, isAssistantCwd, isMemoryWrite, isReadOnlyKind, isShellKind, isWriteKind, personadBinary, shellCommand } from './assistant.js'
import { effortsFor, listModels, listNativeSessions } from './catalog.js'
import { identities, nativeID, personaID, stateHome } from './identity.js'
import { addItem, applyUpdate, creditNotice, flush, insertCreditNotices, isUserText, reconcileReplay, restoreFailures, toolInput, toolName, transcript } from './items.js'
import { usageReport } from './usage.js'

const RUNTIME = 'kiro'
const LABEL = 'Kiro CLI'
const CANCEL_TIMEOUT = 15_000
const USAGE_COMMAND = '_kiro.dev/commands/execute'
const USAGE_INTERVAL = 60_000
const USAGE_FRESH = 5 * 60_000
const ASSISTANT_IDLE_MS = 5 * 60_000
const now = () => new Date().toISOString()
const cancelled = { outcome: 'cancelled' }
const SESSION_VARS = [
  'KIRO_SESSION_ID', 'KIRO_CLI_IS_CHILD_PROCESS', 'KIRO_CLI_ACP_CLIENT_NAME',
  'KIRO_FEED_FILE', 'KIRO_TURN_MARKER_DIR',
]

// A worker must not inherit the session that launched the ACP client: Kiro reads
// these variables to adopt an existing TUI session or feed file. Everything else,
// proxies included, is passed through.
export function childEnv(env) {
  const next = { ...env }
  for (const key of SESSION_VARS) delete next[key]
  for (const key of Object.keys(next)) {
    if (key.startsWith('KIRO_TUI_')) delete next[key]
  }
  return next
}

function timestamp(value) {
  let ms
  if (typeof value === 'number') {
    ms = Math.abs(value) < 1e11 ? value * 1000 : value
  } else if (typeof value === 'string' && /^\d+(\.\d+)?$/.test(value)) {
    const num = Number(value)
    ms = Math.abs(num) < 1e11 ? num * 1000 : num
  } else {
    ms = Date.parse(value)
  }
  return Number.isFinite(ms) && Math.abs(ms) <= 8.64e15 ? new Date(ms).toISOString() : undefined
}

function promptText(value, optional = false) {
  const text = typeof value === 'string' ? value.trim() : ''
  if (!text && !optional) throw new RpcError('A message is required', 'invalid_params')
  return text
}

// Kiro's ACP initialize declares promptCapabilities.image, so prompt images travel
// as image blocks next to the text. Entries without data carry nothing to send.
function imageBlocks(images) {
  return (Array.isArray(images) ? images : [])
    .filter((image) => image?.data)
    .map((image) => ({
      type: 'image', data: image.data,
      mimeType: image.media_type || image.mime || image.mimeType || 'image/png',
    }))
}

// Kiro asks for every tool approval itself, so the launcher offers its own
// default and a bypass that answers each request with Allow once. Models come
// from `kiro-cli chat --list-models`. Assistant conversations additionally take
// Persona's full permission-mode set.
const PERMISSION_MODES = ['default', 'bypassPermissions']
const ASSISTANT_MODES = ['default', 'acceptEdits', 'auto', 'plan', 'bypassPermissions']
const READ_ONLY_REASON = 'This assistant conversation is read-only.'

function launcherList(models) {
  return [{
    name: RUNTIME, agent: RUNTIME, display_name: LABEL, prompt_optional: true, assistant: true,
    permission_modes: PERMISSION_MODES, models,
  }]
}

export function createKiroRuntime({
  bin = 'kiro-cli', env = process.env, socketPath, instance, log = () => {},
  scanMs = 10_000, idleMs = 60_000, assistantIdleMs = ASSISTANT_IDLE_MS, retryMs, sessionsDir, personadBin,
} = {}) {
  const executable = bin.includes('/') || bin.includes('\\') ? resolve(bin) : bin
  const home = stateHome(env)
  // Kiro owns its transcripts under ~/.kiro; the fixture uses the same layout through sessionsDir.
  const nativeSessionsDir = sessionsDir ??
    join(env.USERPROFILE || env.HOME || homedir(), '.kiro', 'sessions', 'cli')
  const saved = identities(home, log)
  const sessions = new Map()
  const nativeSessions = new Map()
  const starts = new Map()
  const startClients = new Map()
  const workers = new Set()
  let scanning
  let rescanning
  let scanTimer
  let scanComplete = false
  let stopping
  let stopped = false
  let catalog = [{ id: 'auto', name: 'auto', default: true }]
  let usageSample
  let usageFlight
  let usageAt = 0
  let warnedPersonad = false
  // Assistant shell gates: the hub's tools with a `shell` declaration. The list is
  // cached, dropped when the hub reconnects, and fetched again after a failure.
  const gates = { shell: [], ready: false, epoch: 0, promise: undefined }

  function resetShellGates() {
    gates.epoch++
    gates.shell = []
    gates.ready = false
    gates.promise = undefined
  }

  function refreshShellGates() {
    if (!rt.connected || !rt.hubConnected) {
      resetShellGates()
      return Promise.resolve(null)
    }
    if (gates.promise) return gates.promise
    const epoch = gates.epoch
    const done = rt.tools({ assistant: true }).then((tools) => {
      if (!rt.hubConnected || gates.epoch !== epoch) return null
      gates.shell = extractShellGates(tools)
      gates.ready = true
      return gates.shell
    }, (error) => {
      if (gates.epoch === epoch) {
        gates.shell = []
        gates.ready = false
      }
      log(`Kiro could not load the hub's assistant tools: ${error?.message || String(error)}`)
      return null
    })
    const tracked = done.finally(() => {
      if (gates.promise === tracked) gates.promise = undefined
    })
    gates.promise = tracked
    return tracked
  }

  async function shellGatesReady() {
    if (gates.ready) return true
    await refreshShellGates()
    return gates.ready
  }

  function requirePersonad() {
    const binary = personadBinary(env, { personadBin })
    if (binary) return binary
    if (!warnedPersonad) {
      warnedPersonad = true
      log('Kiro cannot run the Persona assistant: the personad binary was not found')
    }
    throw new RpcError('Persona\'s personad binary was not found, so the assistant cannot use Persona tools', 'unsupported')
  }

  function mcpServersFor(s) {
    return s.assistant ? assistantMcpServers(s.id, requirePersonad()) : []
  }

  const rt = createRuntime({ listSessions, listHistory, items, item, image, cursor, start, send, interrupt, modes, models }, {
    runtime: RUNTIME, name: LABEL, launcher: RUNTIME,
    launchers: launcherList(catalog),
    modelSwitch: true, assistant: true, socketPath, retryMs, log, instance,
    onHub: (connected) => {
      resetShellGates()
      if (!connected || stopped) return
      void refreshShellGates()
      if (usageSample && Date.now() - Date.parse(usageSample.sampled_at) < USAGE_FRESH) {
        sendUsage(usageSample)
        return
      }
      const live = [...sessions.values()].find((s) => s.acp?.writable)
      if (live) void refreshUsage(live, live.acp)
    },
  })

  // Kiro reports a turn's credit in `_kiro.dev/metadata` before `session/prompt` resolves.
  function meteredCredits(metering) {
    if (!Array.isArray(metering)) return undefined
    let total = 0
    let found = false
    for (const entry of metering) {
      if (entry?.unit !== 'credit' || typeof entry.value !== 'number' || !Number.isFinite(entry.value)) continue
      total += entry.value
      found = true
    }
    return found ? total : undefined
  }

  // The session file keeps one user_turn_metadatas entry per saved turn. A session that was
  // never written (a fresh one, or one the companion just started) has no earlier credits.
  async function turnCredits(raw) {
    let text
    try {
      text = await readFile(join(nativeSessionsDir, raw + '.json'), 'utf8')
    } catch (error) {
      return error?.code === 'ENOENT' ? [] : undefined
    }
    try {
      const turns = JSON.parse(text)?.session_state?.conversation_metadata?.user_turn_metadatas
      return Array.isArray(turns) ? turns.map((turn) => meteredCredits(turn?.metering_usage)) : undefined
    } catch {
      return undefined
    }
  }

  async function previousCredits(raw) {
    const turns = await turnCredits(raw)
    if (!turns) return undefined
    return turns.reduce((sum, credit) => sum + (credit ?? 0), 0)
  }

  // Kiro saves the last turn's context usage in the session file; old sessions may have none.
  async function savedContextUsage(raw) {
    let text
    try {
      text = await readFile(join(nativeSessionsDir, raw + '.json'), 'utf8')
    } catch {
      return undefined
    }
    try {
      const usage = JSON.parse(text)?.session_state?.conversation_metadata?.last_context_usage
      const percentage = usage?.percentage
      if (typeof percentage !== 'number' || !Number.isFinite(percentage) || percentage < 0) return undefined
      return {
        percentage,
        model: typeof usage?.model_id === 'string' && usage.model_id ? usage.model_id : undefined,
      }
    } catch {
      return undefined
    }
  }

  function restoreContextUsage(s, usage) {
    if (!usage) return
    s.contextPercent = usage.percentage
    s.contextModel = usage.model
  }

  function onNotify(s, method, params) {
    if (method !== '_kiro.dev/metadata' || params?.sessionId !== s.raw) return
    const turn = s.turn
    if (!turn?.dispatched) return
    const credit = meteredCredits(params.meteringUsage)
    if (credit !== undefined) turn.credit = credit
    const percentage = params.contextUsagePercentage
    if (typeof percentage === 'number' && Number.isFinite(percentage) && percentage >= 0) {
      turn.contextPercent = percentage
    }
  }

  function usageCode(error) {
    return String(error?.rpc?.code ?? error?.code ?? error?.name ?? 'unknown')
  }

  function sendUsage(report) {
    try {
      rt.usageWindows(report)
      usageSample = report
    } catch (error) {
      log(`Kiro usage report failed (usage.windows): ${usageCode(error)}`)
    }
  }

  async function queryUsage(s, acp) {
    if (stopped || !acp?.writable || s.acp !== acp) return
    const at = Date.now()
    if (at - usageAt < USAGE_INTERVAL) return
    usageAt = at
    let result
    try {
      result = await acp.call(USAGE_COMMAND, { sessionId: s.raw, command: { command: 'usage', args: {} } })
    } catch (error) {
      log(`Kiro usage query failed (${USAGE_COMMAND}): ${usageCode(error)}`)
      return
    }
    if (stopped) return
    const report = usageReport(result?.data, new Date())
    if (report) sendUsage(report)
  }

  // Usage never starts a worker, never overlaps another read, and never affects the chat.
  function refreshUsage(s, acp) {
    if (usageFlight) return usageFlight
    const flight = queryUsage(s, acp).catch(() => {}).finally(() => {
      if (usageFlight === flight) usageFlight = undefined
    })
    usageFlight = flight
    return flight
  }

  // Kiro's `--effort` is fixed for the life of the ACP process, so a worker
  // only gets it when the session's model accepts the recorded level.
  function effectiveEffort(model, effort) {
    return typeof effort === 'string' && effort && effortsFor(model)?.includes(effort) ? effort : ''
  }

  function sessionEffort(s) {
    return effectiveEffort(s.wantedModel || s.model, s.effort)
  }

  function worker(cwd, s, effort = sessionEffort(s)) {
    const acp = new KiroAcp({
      bin: executable, args: acpArgs(effort), cwd, env: childEnv(env),
      onUpdate: (params) => {
        if (s.acp === acp && params?.sessionId === s.raw && params.update) onUpdate(s, params.update, params)
      },
      onNotify: (method, params) => {
        if (s.acp === acp) onNotify(s, method, params)
      },
      onPermission: (params) => s.acp === acp ? permission(s, params) : cancelled,
      onExit: () => {
        if (s.acp === acp) {
          keepWorker(s)
          s.acp = undefined
          if (s.assistant && s.id) rt.assistantPid(s.id, 0)
          s.turn?.abort.abort()
          if (!s.turn && !s.persisted && sessions.has(s.id)) {
            s.status = 'offline'
            rt.sessionsChanged()
          }
        }
        workers.delete(acp)
      },
    })
    workers.add(acp)
    // Only an assistant conversation's own dedicated worker is reported, never an
    // ordinary Agent's. The node verifies it is a descendant of this runtime process.
    if (s.assistant && s.id && Number.isSafeInteger(acp.child?.pid) && acp.child.pid > 0) {
      rt.assistantPid(s.id, acp.child.pid)
    }
    return acp
  }

  function state(raw, cwd, info = {}) {
    return {
      raw, cwd, title: info.title || basename(cwd) || LABEL,
      updated: timestamp(info.updatedAt), status: 'idle', history: randomUUID(), rev: 0,
      seen: new Set(), failures: [], startedHere: false, persisted: false, stale: false, model: '',
      mode: 'default', effort: '', available: new Set(), wantedModel: '',
      assistant: false, memoryDir: '', pendingPermissions: 0,
    }
  }

  function contextFields(s) {
    const percent = s.contextPercent
    if (typeof percent !== 'number' || !Number.isFinite(percent) || percent < 0) return {}
    const model = s.contextModel || s.model
    const entry = catalog.find((item) => item.id === model)
    const window = entry?.context_window
    if (typeof window !== 'number' || !Number.isFinite(window) || window <= 0) return {}
    const tokens = Math.round((percent / 100) * window)
    if (!Number.isFinite(tokens) || tokens <= 0) return {}
    return { context_tokens: tokens, context_window: window }
  }

  function row(s) {
    const effort = sessionEffort(s)
    return {
      session_id: s.id, cwd: s.cwd, title: s.title, status: s.turn ? 'working' : s.status,
      ...(s.updated ? { updated_at: s.updated } : {}), history: s.history, rev: s.rev, last_text: s.content?.lastText,
      model: s.model, ...(effort ? { effort } : {}), started_by_persona: s.startedHere, turn_error: s.turnError,
      permission_mode: s.mode, launcher: RUNTIME,
      capabilities: { permission_modes: s.assistant ? ASSISTANT_MODES : PERMISSION_MODES },
      ...contextFields(s),
    }
  }

  function listSessions() {
    const all = [...sessions.values()].filter((s) => !s.starting)
    return rt.recent(all.map(row), { pinned: ({ session_id }) => {
      const s = sessions.get(session_id)
      return Boolean(s.turn || !s.persisted)
    } })
  }

  async function listHistory(params) {
    await scan()
    return rt.history([...sessions.values()].filter((s) => !s.starting).map(row), params, { complete: scanComplete })
  }

  async function scan() {
    if (scanning) {
      const rerun = () => { rescanning = undefined; return scan() }
      return (rescanning ||= scanning.then(rerun, rerun))
    }
    scanning = (async () => {
      if (stopped) return
      const result = await listNativeSessions({ bin: executable, env: childEnv(env) })
      if (stopped) return
      for (const info of result.sessions) {
        if (typeof info.sessionId !== 'string' || !nativeID.test(info.sessionId) ||
            typeof info.cwd !== 'string' || !isAbsolute(info.cwd)) continue
        const cwd = resolve(info.cwd)
        let s = nativeSessions.get(info.sessionId)
        if (!s) {
          s = state(info.sessionId, cwd, info)
          // The transcript's directory and the persisted identity both say whether this is
          // an assistant conversation, so a companion restart keeps passing Persona's MCP.
          s.assistant = isAssistantCwd(cwd, env)
          const savedRecord = saved.get(s.raw)
          if (savedRecord) {
            s.assistant ||= savedRecord.assistant === true
            s.startedHere = !sessions.has(savedRecord.id)
          }
          s.id = s.startedHere ? savedRecord.id : `${RUNTIME}-${s.raw}`
          if (sessions.has(s.id)) continue
          nativeSessions.set(s.raw, s)
          sessions.set(s.id, s)
          restoreContextUsage(s, await savedContextUsage(s.raw))
        }
        s.persisted = true
        if (!s.turn) {
          s.title = info.title || s.title
          const updated = timestamp(info.updatedAt)
          if (updated && (!s.updated || updated > s.updated)) {
            s.updated = updated
            if (s.loading || (s.content && !s.acp?.writable)) s.stale = true
            if (!s.acp?.writable) restoreContextUsage(s, await savedContextUsage(s.raw))
          }
          scheduleIdle(s)
        }
      }
      scanComplete = result.complete
      rt.sessionsChanged()
    })().finally(() => { scanning = undefined })
    return scanning
  }

  async function requireSession(id) {
    let s = sessions.get(id)
    if (!s && typeof id === 'string' && id.startsWith(`${RUNTIME}-`)) {
      await scan()
      s = sessions.get(id)
    }
    if (!s || s.starting) throw new RpcError('Kiro session not found', 'not_found')
    return s
  }

  function scheduleIdle(s) {
    if (!s.acp || !s.persisted || s.turn || s.pendingPermissions || s.loading || s.starting || s.modeChange || s.idleTimer || stopped) return
    const target = s.acp
    // An assistant conversation keeps its dedicated worker warm for five minutes; an
    // active turn or an unanswered permission keeps it alive regardless.
    const wait = s.assistant ? assistantIdleMs : idleMs
    s.idleTimer = setTimeout(() => {
      s.idleTimer = undefined
      if (s.acp === target && !s.turn && !s.pendingPermissions && !s.loading && !s.starting && !s.modeChange && !stopped) discardWorker(s, target)
    }, wait)
    s.idleTimer.unref()
  }

  function keepWorker(s) {
    clearTimeout(s.idleTimer)
    s.idleTimer = undefined
  }

  function discardWorker(s, acp) {
    if (s.acp === acp) {
      keepWorker(s)
      s.acp = undefined
      if (s.assistant && s.id) rt.assistantPid(s.id, 0)
    }
    void acp.stop().catch(() => log('Could not stop a retired Kiro worker'))
  }

  // session/set_model accepts any model ID, including one Kiro does not offer,
  // and only fails later when the next prompt runs. Check the session's own list
  // first so a bad model can never poison it.
  function adoptModels(s, value) {
    const listed = Array.isArray(value?.availableModels) ? value.availableModels : []
    const ids = listed.map((model) => model?.modelId).filter((id) => typeof id === 'string' && id)
    s.available = new Set(ids.length > 0 ? ids : catalog.map((model) => model.id))
    if (typeof value?.currentModelId === 'string' && value.currentModelId) s.model = value.currentModelId
  }

  function errorDetail(error) {
    return [error?.message, error?.rpc?.message, typeof error?.rpc?.data === 'string' ? error.rpc.data : JSON.stringify(error?.rpc?.data ?? '')]
      .filter(Boolean).join(' | ').slice(0, 300)
  }

  async function applyModel(s, acp, model) {
    if (typeof model !== 'string' || !model) return false
    if (model === s.model) return true
    if (!s.available.has(model)) return false
    try {
      await acp.call('session/set_model', { sessionId: s.raw, modelId: model })
      s.model = model
      return true
    } catch (error) {
      log(`Kiro could not switch to ${model}; using its default (${errorDetail(error) || 'unknown error'})`)
      return false
    }
  }

  function loaded(s) {
    if (s.loading) return s.loading
    if (s.acp?.writable && !s.stale) return Promise.resolve(s.acp)
    keepWorker(s)
    if (s.acp) discardWorker(s, s.acp)
    const wasStale = s.stale
    const loadUpdated = s.updated
    s.stale = false
    s.loading = (async () => {
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (!s.persisted) await scan()
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (!s.persisted) throw new RpcError('Kiro has no saved transcript for this session', 'not_found')
      // Resolve Persona's MCP before spawning: a missing server must fail the assistant
      // conversation rather than silently run it without tools.
      const mcpServers = mcpServersFor(s)
      const acp = worker(s.cwd, s)
      s.acp = acp
      s.replay = transcript()
      // An assistant prompt carries the node's private context block; replay must hide it.
      s.replay.stripContext = s.assistant === true
      // The catalog's persisted updatedAt is the stable fallback stamp for replayed items whose
      // ACP events carry no timestamp; replay must never stamp items with the load moment.
      const fallbackMs = Date.parse(s.updated)
      if (Number.isFinite(fallbackMs)) s.replay.fallbackTs = fallbackMs
      try {
        await acp.initialize()
        let result
        try {
          result = await acp.call('session/load', { sessionId: s.raw, cwd: s.cwd, mcpServers })
          if (!result) throw new RpcError('Kiro could not load this session', 'not_found')
        } catch (error) {
          // Kiro refuses a session another kiro-cli process still holds; the raw
          // RPC error is the only place that reason appears.
          log(`Kiro could not load ${s.raw}: ${errorDetail(error) || 'unknown error'}`)
          throw error
        }
        adoptModels(s, result.models)
        restoreContextUsage(s, await savedContextUsage(s.raw))
        flush(s.replay)
        const credits = await turnCredits(s.raw)
        if (stopped) throw new Error('Kiro runtime has stopped')
        if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
        if (insertCreditNotices(s.replay, credits) === false) {
          log('Kiro skipped credit notices: the saved turn count does not match the native transcript')
        }
        const previous = s.content
        const next = reconcileReplay(previous, restoreFailures(s.replay, s.failures))
        if (next !== previous) {
          if (previous) s.history = randomUUID()
          s.content = next
          publish(s, 0)
        }
        // A new worker starts on Kiro's own default; restore the model the user
        // chose on the previous one. A failure leaves the default in place.
        if (s.wantedModel && s.wantedModel !== s.model &&
            !(await applyModel(s, acp, s.wantedModel))) {
          log('Kiro could not restore the selected model')
        }
        if (stopped) throw new Error('Kiro runtime has stopped')
        if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
        s.effort = effectiveEffort(s.model, s.effort)
        return acp
      } catch (error) {
        if (wasStale || (s.updated && (!loadUpdated || s.updated > loadUpdated))) s.stale = true
        discardWorker(s, acp)
        throw error
      } finally {
        s.replay = undefined
      }
    })().finally(() => {
      s.loading = undefined
      scheduleIdle(s)
    })
    return s.loading
  }

  async function content(s) {
    while (s.loading || !s.content || (s.stale && !s.turn && !s.modeChange)) {
      if (s.loading) await s.loading
      else await loaded(s)
    }
    return s.content.items
  }

  // Pages and pushes carry image placeholders; the original bytes come from
  // session.item or session.image on demand.
  const placeholder = (i) => i.image
    ? { ...i, image: { mime: i.image.mime, data: '', lazy: true, size: Buffer.from(i.image.data, 'base64').length } }
    : i

  async function items(params) {
    const s = await requireSession(params.session_id)
    const all = await content(s)
    return page(all.map(placeholder), params, { history: s.history, toSeq: all.length })
  }

  async function item(params) {
    const s = await requireSession(params.session_id)
    const value = (await content(s)).find((i) => i.id === params.item_id)
    if (!value) throw new RpcError('Kiro item not found', 'not_found')
    return value
  }

  async function image(params) {
    const value = await item(params)
    if (!value.image) throw new RpcError('Kiro image not found', 'not_found')
    return value.image
  }

  async function cursor(id) {
    const s = await requireSession(id)
    return { to_seq: (await content(s)).length, history: s.history }
  }

  function publish(s, fromSeq) {
    const toSeq = s.content.items.length
    s.rev++
    rt.append(s.id, {
      items: s.content.items.slice(fromSeq).map((i) => light(placeholder(i))), fromSeq, toSeq, history: s.history,
    })
    rt.sessionsChanged()
  }

  function onUpdate(s, update, envelope) {
    if (update.sessionUpdate === 'session_info_update' && update.title) {
      s.title = update.title
      rt.sessionsChanged()
    }
    if (s.replay) {
      applyUpdate(s.replay, update, true, envelope)
      return
    }
    // Live content belongs to a prompt sent by this companion. Another attached
    // ACP viewer can receive other clients' chunks without their prompt outcome.
    const turn = s.turn
    if (!turn?.dispatched || !s.content) return
    const before = s.content.items.length
    const previous = s.content.segment
    applyUpdate(s.content, update, false, envelope)
    const segment = s.content.segment
    if (previous?.kind === 'text' && segment?.kind !== 'text') {
      turn.livePrefix = ''
      rt.streamEnd(s.id)
    }
    if (segment?.kind === 'text' && update.sessionUpdate === 'agent_message_chunk') {
      if (previous?.kind === 'text' && previous !== segment) turn.livePrefix += previous.text
      rt.stream(s.id, turn.livePrefix + segment.text)
    }
    if (s.content.items.length !== before) publish(s, before)
  }

  function permissionInput(call, tracked) {
    const input = {}
    for (const value of [tracked?.item?.tool_input, call?.rawInput]) {
      if (value && typeof value === 'object' && !Array.isArray(value)) Object.assign(input, value)
    }
    return input
  }

  function allowOnce(options) {
    const allowed = options.find((option) => option.kind === 'allow_once')
    return allowed ? { outcome: 'selected', optionId: allowed.optionId } : cancelled
  }

  function denyOnce(options, reason) {
    const denied = options.find((option) => option.kind === 'reject_once') ??
      options.find((option) => option.kind === 'reject_always')
    if (!denied) return cancelled
    // ACP carries no model-visible denial text; the reason travels in the protocol's
    // extension field and in the companion log, while the reject option is the signal.
    return {
      outcome: 'selected', optionId: denied.optionId,
      ...(reason ? { _meta: { 'persona/reason': reason } } : {}),
    }
  }

  async function askPermission(s, turn, named, call, input, options) {
    s.pendingPermissions++
    keepWorker(s)
    try {
      const response = await rt.ask({
        id: interactionId(RUNTIME, s.id, 'permission', `${turn.key}:${call.toolCallId}`), kind: 'permission', session_id: s.id,
        tool_name: toolName(named),
        tool_input: Object.keys(input).length ? toolInput({ ...call, rawInput: input }) : toolInput(call),
        summary: call.title,
      }, { signal: turn.abort.signal })
      if (turn.abort.signal.aborted || response?.dismiss) return cancelled
      return response?.allow ? allowOnce(options) : denyOnce(options)
    } finally {
      s.pendingPermissions = Math.max(0, s.pendingPermissions - 1)
      if (!s.turn) scheduleIdle(s)
    }
  }

  async function permission(s, params) {
    const turn = s.turn
    const call = params?.toolCall
    const options = params?.options
    if (params?.sessionId !== s.raw || !turn || turn.abort.signal.aborted || stopped || !call?.toolCallId || !Array.isArray(options)) return cancelled
    // Allow all never grants Kiro's Always: each request is answered once.
    if (!s.assistant) {
      if (s.mode === 'bypassPermissions') return allowOnce(options)
      // Kiro's permission toolCall omits `kind`; the preceding tool_call update carries it.
      const named = call.kind ? call : { ...call, kind: s.content?.activeTools.get(call.toolCallId)?.kind }
      return askPermission(s, turn, named, call, {}, options)
    }
    const tracked = s.content?.activeTools.get(call.toolCallId)
    const kind = typeof call.kind === 'string' && call.kind ? call.kind : tracked?.kind
    const named = kind ? { ...call, kind } : call
    const input = permissionInput(call, tracked)
    const shell = isShellKind(kind)
    // A command in the input meets the gates whatever the tool kind, so a request whose
    // kind is unknown cannot slip a gated command past them.
    const command = shellCommand(input)
    // Persona command gates deny first, in every mode, so a gated Lark command can never
    // be run through the shell. If the tool list is unavailable the command is not
    // auto-approved; it falls through to the phone.
    if (command) {
      const ready = await shellGatesReady()
      if (turn.abort.signal.aborted || stopped || s.turn !== turn) return cancelled
      if (ready) {
        const gate = matchShellGate(command, gates.shell)
        if (gate) {
          const reason = `Use the Persona tool ${gate.name} for this command instead of the shell.`
          log(`Kiro assistant denied a gated shell command: ${reason}`)
          return denyOnce(options, reason)
        }
      }
    }
    if (s.mode === 'plan') {
      // Kinds mapped read-only here: read, search, web_extract, fetch, think.
      if (isReadOnlyKind(kind)) return allowOnce(options)
      const reason = `${READ_ONLY_REASON} ${toolName(named)} may not run.`
      log(`Kiro assistant denied a non-read-only tool: ${reason}`)
      return denyOnce(options, reason)
    }
    // Writes inside the memory directory are the assistant's own notes: never asked
    // about outside plan mode.
    if (isMemoryWrite(kind, input, s.memoryDir, s.cwd)) return allowOnce(options)
    if (s.mode === 'acceptEdits' && isWriteKind(kind)) return allowOnce(options)
    if (s.mode === 'auto' || s.mode === 'bypassPermissions') {
      // A shell tool, or any tool whose input carries a command, is auto-approved only when
      // that command could be checked against a loaded gate list.
      if (!(shell || hasCommandField(input)) || (command && gates.ready)) return allowOnce(options)
    }
    return askPermission(s, turn, named, call, input, options)
  }

  function newPersonaID() {
    let id
    do { id = `${RUNTIME}-${randomUUID()}` } while (sessions.has(id))
    return id
  }

  async function createSession(params, text, markDriven) {
    if (stopped) throw new Error('Kiro runtime has stopped')
    if (typeof params.cwd !== 'string' || !isAbsolute(params.cwd) ||
        !(await stat(params.cwd).catch(() => null))?.isDirectory()) {
      throw new RpcError('An existing workspace directory is required', 'invalid_params')
    }
    const cwd = resolve(params.cwd)
    if (stopped) throw new Error('Kiro runtime has stopped')
    const assistant = params.assistant === true || isAssistantCwd(cwd, env)
    const proposed = params.session_id
    if (proposed !== undefined && (typeof proposed !== 'string' || !personaID.test(proposed))) {
      throw new RpcError('Invalid Kiro session ID', 'invalid_params')
    }
    if (proposed !== undefined && sessions.has(proposed)) {
      throw new RpcError('The requested session ID is already in use', 'invalid_params')
    }
    // An assistant conversation's Persona ID must exist before session/new so Persona's
    // MCP server can be told which conversation it serves.
    const personaId = proposed ?? (assistant ? newPersonaID() : undefined)
    // Bind handlers when session/new gives us the worker's native session ID.
    const s = state('', cwd, { updatedAt: now() })
    s.assistant = assistant
    s.id = personaId
    const requestedModel = typeof params.model === 'string' && params.model ? params.model : ''
    // Without a requested model Kiro starts on its own default, which the launcher
    // catalog names; `--effort` has to be decided before the worker exists.
    const startModel = requestedModel || catalog.find((model) => model.default)?.id || ''
    s.effort = effectiveEffort(startModel, params.effort)
    const requestedMode = typeof params.mode === 'string' ? params.mode : params.permission_mode
    if (assistant && ASSISTANT_MODES.includes(requestedMode)) s.mode = requestedMode
    else if (!assistant && requestedMode === 'bypassPermissions') s.mode = 'bypassPermissions'
    if (assistant && typeof params.memory_dir === 'string' && params.memory_dir) s.memoryDir = params.memory_dir
    // Resolved before the worker exists: a missing personad fails the start clearly.
    const mcpServers = mcpServersFor(s)
    const acp = worker(cwd, s, s.effort)
    s.acp = acp
    try {
      await acp.initialize()
      const result = await acp.call('session/new', { cwd, mcpServers })
      if (typeof result?.sessionId !== 'string' || !nativeID.test(result.sessionId) || nativeSessions.has(result.sessionId)) {
        throw new Error('Kiro ACP returned an invalid or duplicate session ID')
      }
      s.raw = result.sessionId
      s.id = personaId ?? `${RUNTIME}-${s.raw}`
      if (sessions.has(s.id)) throw new Error('Kiro ACP returned a conflicting session ID')
      // Reserve the binding before the async write, but publish the row only after it is durable.
      s.starting = true
      nativeSessions.set(s.raw, s)
      sessions.set(s.id, s)
      await saved.save(s.raw, s.id, { assistant: s.assistant })
      if (stopped || acp.closed) throw new Error('Kiro ACP disconnected during startup')
      s.content = transcript()
      adoptModels(s, result.models)
      const wanted = typeof params.model === 'string' ? params.model : ''
      if (wanted) {
        if (await applyModel(s, acp, wanted)) s.wantedModel = wanted
        else log('Kiro does not offer the requested model; using its default')
      }
      if (stopped || !acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected during startup')
      // A model that cannot switch leaves the session on Kiro's default, whose
      // efforts may differ from the requested model's.
      if (s.effort && !effortsFor(s.wantedModel || s.model)?.includes(s.effort)) s.effort = ''
      s.startedHere = true
      s.starting = false
      markDriven?.(s.id)
      if (text || imageBlocks(params.images).length) {
        await begin(s, text, params.client_msg_id, params.images, {
          context: s.assistant ? params.context : undefined,
        })
      }
      if (params.client_msg_id) {
        startClients.set(params.client_msg_id, s.id)
        if (startClients.size > 500) startClients.delete(startClients.keys().next().value)
      }
      rt.sessionsChanged()
      return { session: row(s) }
    } catch (error) {
      keepWorker(s)
      const hadSession = sessions.get(s.id) === s
      const wasPublished = hadSession && !s.starting
      if (hadSession) sessions.delete(s.id)
      if (nativeSessions.get(s.raw) === s) nativeSessions.delete(s.raw)
      if (s.assistant && s.id) rt.assistantPid(s.id, 0)
      if (wasPublished && !stopped) rt.sessionsChanged()
      await acp.stop()
      throw error
    }
  }

  async function start(params, markDriven) {
    if (params.resume || (params.launcher && params.launcher !== RUNTIME)) {
      throw new RpcError('Select a Kiro session or the Kiro launcher', 'unsupported')
    }
    const text = promptText(params.prompt, true)
    if (params.session_id !== undefined && (typeof params.session_id !== 'string' || !personaID.test(params.session_id))) {
      throw new RpcError('Invalid Kiro session ID', 'invalid_params')
    }
    const normalizedCwd = typeof params.cwd === 'string' && isAbsolute(params.cwd) ? resolve(params.cwd) : params.cwd
    const existingId = params.session_id || (params.client_msg_id ? startClients.get(params.client_msg_id) : undefined)
    const previous = existingId ? sessions.get(existingId) : undefined
    if (previous && !previous.starting) {
      if (!previous.startedHere || previous.cwd !== normalizedCwd) {
        throw new RpcError('The requested session ID is already in use', 'invalid_params')
      }
      return { session: row(previous) }
    }
    const key = params.session_id || params.client_msg_id
    if (!key) return createSession(params, text, markDriven)
    const active = starts.get(key)
    if (active) {
      if (active.cwd !== normalizedCwd) throw new RpcError('The requested session ID is already in use', 'invalid_params')
      return active.promise
    }
    const promise = createSession(params, text, markDriven).finally(() => {
      if (starts.get(key)?.promise === promise) starts.delete(key)
    })
    starts.set(key, { cwd: normalizedCwd, promise })
    return promise
  }

  // The chat switches permission mode and model on a session that already
  // exists. Reasoning effort is chosen when the session starts, so a request to
  // change it in a running chat is refused rather than silently ignored.
  async function modes({ session_id, permission_mode, model, effort }) {
    const s = await requireSession(session_id)
    if (stopped) throw new Error('Kiro runtime has stopped')
    if (s.turn) throw new RpcError('Kiro is processing a message', 'turn_running')
    // Validate everything before changing anything, so a refused request leaves the session as it was.
    if (effort && effort !== sessionEffort(s)) {
      throw new RpcError('Kiro reasoning effort can only be chosen when starting a session', 'unsupported')
    }
    if (permission_mode) {
      const allowed = s.assistant ? ASSISTANT_MODES : PERMISSION_MODES
      if (!allowed.includes(permission_mode)) {
        throw new RpcError(s.assistant
          ? 'Kiro assistant supports default, acceptEdits, auto, plan and bypassPermissions only'
          : 'Kiro supports Launcher default and Allow all only', 'unsupported')
      }
    }
    if (typeof model === 'string' && model) {
      const acp = await loaded(s)
      while (s.modeChange) await s.modeChange
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (s.turn) throw new RpcError('Kiro is processing a message', 'turn_running')
      if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
      keepWorker(s)
      let finishMode
      const switching = new Promise((resolve) => { finishMode = resolve })
      s.modeChange = switching
      try {
        if (!(await applyModel(s, acp, model))) {
          throw new RpcError('Kiro does not offer this model', 'invalid_params')
        }
        if (stopped) throw new Error('Kiro runtime has stopped')
        s.wantedModel = model
        s.effort = effectiveEffort(s.model, s.effort)
        if (permission_mode) s.mode = permission_mode
      } finally {
        if (s.modeChange === switching) s.modeChange = undefined
        finishMode()
        scheduleIdle(s)
      }
    } else if (permission_mode) {
      while (s.modeChange) await s.modeChange
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (s.turn) throw new RpcError('Kiro is processing a message', 'turn_running')
      s.mode = permission_mode
    }
    rt.sessionsChanged()
    scheduleIdle(s)
  }

  async function models({ refresh } = {}) {
    if (refresh) {
      try {
        const listed = await listModels({ bin: executable, env: childEnv(env) })
        if (listed.length > 0) {
          catalog = listed
          rt.launchersChanged(launcherList(catalog))
        }
      } catch {
        log('Could not list Kiro models')
      }
    }
    return { models: catalog }
  }

  async function send(params) {
    const images = imageBlocks(params.images)
    const text = promptText(params.text, images.length > 0)
    const s = await requireSession(params.session_id)
    let mode
    let memoryDir
    if (s.assistant) {
      const requested = typeof params.mode === 'string' ? params.mode : params.permission_mode
      if (typeof requested === 'string' && requested) {
        if (!ASSISTANT_MODES.includes(requested)) {
          throw new RpcError('Kiro assistant does not support this permission mode', 'invalid_params')
        }
        mode = requested
      }
      if (typeof params.memory_dir === 'string' && params.memory_dir) memoryDir = params.memory_dir
    }
    await begin(s, text, params.client_msg_id, params.images, {
      context: s.assistant ? params.context : undefined, mode, memoryDir,
    })
  }

  function seen(s, key) {
    return key && (s.seen.has(key) || s.content?.items.some((item) => item.client_msg_id === key))
  }

  async function begin(s, text, key, images, options = {}) {
    if (seen(s, key)) return
    const blocks = imageBlocks(images)
    const context = typeof options.context === 'string' && options.context.trim() ? options.context : ''
    // The model reads the context before the user's text (docs/integrations/runtimes.md), then the images.
    const prompt = [...(context ? [{ type: 'text', text: context }] : []), ...(text ? [{ type: 'text', text }] : []), ...blocks]
    if (prompt.length === 0) throw new RpcError('A message is required', 'invalid_params')
    if (s.turn) throw new RpcError('Kiro is already processing a message', 'turn_running', { delivered: 'none' })
    if (options.mode && !(s.assistant ? ASSISTANT_MODES : PERMISSION_MODES).includes(options.mode)) {
      throw new RpcError('Kiro does not support this permission mode', 'invalid_params')
    }
    keepWorker(s)
    let settle
    const turn = { key: key || randomUUID(), abort: new AbortController(), livePrefix: '',
      done: new Promise((resolve) => { settle = resolve }) }
    s.turn = turn
    s.turnError = undefined
    rt.sessionsChanged()
    const signal = turn.abort.signal
    const notDelivered = () => new RpcError('Kiro did not receive the message', 'not_delivered', { delivered: 'none' })
    let cancelWait
    const interrupted = new Promise((_, reject) => {
      cancelWait = () => reject(notDelivered())
      signal.addEventListener('abort', cancelWait, { once: true })
    })
    const release = () => {
      s.turn = undefined
      scheduleIdle(s)
      rt.sessionsChanged()
      settle()
    }
    try {
      while (s.modeChange) {
        await Promise.race([s.modeChange, interrupted])
        if (signal.aborted || stopped) throw notDelivered()
      }
      do {
        turn.acp = await Promise.race([loaded(s), interrupted])
        if (signal.aborted || !turn.acp.writable || stopped) throw notDelivered()
      } while (s.stale)
      // Loading may have restored the ID from a previously failed turn.
      if (seen(s, key)) return release()
      // Read the session's earlier credits before this turn lands in the file, so the
      // notice can show the session total without double counting the current turn.
      turn.creditBefore = await previousCredits(s.raw)
      if (signal.aborted || !turn.acp.writable || stopped) throw notDelivered()
      if (options.mode) s.mode = options.mode
      if (options.memoryDir) s.memoryDir = options.memoryDir
      if (key) s.seen.add(key)
      if (s.seen.size > 500) s.seen.delete(s.seen.values().next().value)
      const from = s.content.items.length
      turn.from = from
      // Images render before the text they arrived with; the message's client ID sits on
      // its leading item (the first image, else the text), so a replay can restore it.
      const entries = [
        ...blocks.map((block) => ({ role: 'user', kind: 'image', image: { mime: block.mimeType, data: block.data } })),
        ...(text ? [{ role: 'user', kind: 'text', text }] : []),
      ]
      entries.forEach((entry, index) => {
        addItem(s.content, index === 0 && key ? { ...entry, client_msg_id: key } : entry)
      })
      s.updated = now()
      publish(s, from)
      const answer = turn.acp.call('session/prompt', { sessionId: s.raw, prompt }, 0)
      turn.dispatched = true
      void finish(s, turn, answer).then(settle, () => {
        log('Could not publish the final Kiro turn state')
        settle()
      })
    } catch (error) {
      release()
      throw error
    } finally {
      signal.removeEventListener('abort', cancelWait)
    }
  }

  async function finish(s, turn, prompt) {
    let stopReason
    try { stopReason = (await prompt)?.stopReason } catch {}
    turn.abort.abort()
    const from = s.content.items.length
    flush(s.content)
    s.content.activeTools.clear()
    // These transcript markers are localized by the hub.
    if (stopReason === 'cancelled') {
      addItem(s.content, { role: 'system', kind: 'notice', text: '已中断' })
    } else if (stopReason !== 'end_turn') {
      s.turnError = '出错了'
      addItem(s.content, { role: 'system', kind: 'notice', text: s.turnError })
      if (!turn.acp.writable) {
        // Retain the dispatched turn locally until a fresh native replay can tell
        // whether Kiro had saved its input before the disconnect.
        // Only unsaved user text occupies no native position; an image-only failure
        // adds items to the transcript but never a native user-text turn.
        const localOnly = s.failures
          .filter((failure) => !failure.persisted)
          .reduce((n, failure) => n + failure.items.filter(isUserText).length, 0)
        const userIndex = s.content.items.slice(0, turn.from).filter(isUserText).length - localOnly
        s.failures.push({ userIndex, items: s.content.items.slice(turn.from) })
      }
    }
    const credit = turn.credit
    if (stopReason === 'end_turn' && credit > 0) {
      const total = Number.isFinite(turn.creditBefore) ? turn.creditBefore + credit : undefined
      addItem(s.content, { role: 'system', kind: 'notice', text: creditNotice(credit, total) })
    }
    if (stopReason === 'end_turn' && Number.isFinite(turn.contextPercent)) {
      s.contextPercent = turn.contextPercent
      s.contextModel = s.model
    }
    s.turn = undefined
    s.status = stopReason ? 'done' : 'offline'
    s.updated = now()
    rt.streamEnd(s.id)
    publish(s, from)
    scheduleIdle(s)
    if (turn.acp) void refreshUsage(s, turn.acp)
  }

  async function interrupt({ session_id }) {
    const s = await requireSession(session_id)
    const turn = s.turn
    if (!turn) return { settled: true }
    turn.abort.abort()
    if (!turn.dispatched) {
      await turn.done
      return
    }
    turn.acp.notify('session/cancel', { sessionId: s.raw })
    const timeout = new AbortController()
    try {
      await Promise.race([
        turn.done,
        delay(CANCEL_TIMEOUT, undefined, { signal: timeout.signal, ref: false }).then(() => {
          throw new RpcError('Kiro has not confirmed that the turn ended', 'timeout')
        }),
      ])
      return { settled: true }
    } finally {
      timeout.abort()
    }
  }

  return {
    async start() {
      await saved.load()
      await scan()
      if (stopped) return
      try {
        const listed = await listModels({ bin: executable, env: childEnv(env) })
        if (listed.length > 0) {
          catalog = listed
          rt.launchersChanged(launcherList(catalog))
        }
      } catch {
        log('Could not list Kiro models')
      }
      rt.start()
      scanTimer = setInterval(() => {
        void scan().catch(() => log('Could not refresh Kiro sessions'))
      }, scanMs)
      scanTimer.unref()
    },
    stop() {
      return stopping ??= (async () => {
        stopped = true
        clearInterval(scanTimer)
        rt.stop()
        for (const s of sessions.values()) {
          keepWorker(s)
          s.turn?.abort.abort()
        }
        await Promise.all([...workers].map((acp) => acp.stop()))
      })()
    },
  }
}
