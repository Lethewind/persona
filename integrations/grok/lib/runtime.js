import { createHash, randomUUID } from 'node:crypto'
import { mkdir, readFile, readdir, rename, rm, rmdir, stat, unlink, writeFile } from 'node:fs/promises'
import { homedir } from 'node:os'
import { basename, dirname, join, resolve } from 'node:path'
import { createRuntime, interactionId, page, RpcError, summaryOf } from '../../runtime-sdk/index.js'
import { isAssistantDir, stateDir } from '../../runtime-sdk/lib/identity.js'
import { contextWrapped } from '../../runtime-sdk/lib/compat.js'
import { extractShellGates, matchShellGate } from '../../runtime-sdk/lib/shell-gates.js'
import { GrokAcp } from './acp.js'
import { createMcpProxy } from './mcp.js'
import { isMemoryWriteToolCall } from './memory-write.js'
import { addItem, blankItems, modelOptions, parseTranscript, parseTsMs, toolName, updateItems, visibleText } from './map.js'

const PREFIX = 'grok-chat-'
const HOOKS = { pre_tool_use: [{ matcher: '.*', hookCallbackIds: ['persona-tools'], timeoutS: 600 }] }
const READ_TOOLS = new Set(['read_file', 'list_directory', 'search_files', 'grep', 'glob', 'web_search', 'web_fetch', 'search_tool'])
const WRITE_TOOLS = new Set(['write_file', 'edit_file', 'apply_patch'])
const SHELL_TOOLS = new Set(['run_terminal_command', 'bash', 'shell', 'exec_command', 'execute_command', 'run_command'])

function shellCommandsOf(...inputs) {
  const out = []
  for (const input of inputs) {
    if (!input || typeof input !== 'object' || Array.isArray(input)) continue
    for (const key of ['command', 'cmd']) {
      if (typeof input[key] === 'string' && input[key].trim()) out.push(input[key])
    }
  }
  return out
}

function checkShellGate(s, name, kind, ...inputs) {
  const gates = extractShellGates(s.personaTools)
  if (!gates.length) return null
  const commands = shellCommandsOf(...inputs)
  for (const cmd of commands) {
    const hit = matchShellGate(cmd, gates)
    if (hit) return { reason: `Use the Persona tool ${hit.name} for this command.` }
  }
  const normalized = String(name || '').trim().toLowerCase()
  const isShell = SHELL_TOOLS.has(normalized) || toolName(name) === 'Bash' || kind === 'execute'
  if (isShell && commands.length === 0) {
    return { reason: 'Shell command could not be inspected against Persona tool gates.' }
  }
  return null
}
const MODES = new Set(['default', 'acceptEdits', 'auto', 'plan', 'bypassPermissions'])
const validRaw = (raw) => /^[a-f0-9-]{36}$/i.test(raw)
// Conversations started in a terminal are listed for this long after their last update, like the SDK's recent window.
const TERMINAL_RECENT_MS = 7 * 24 * 60 * 60 * 1000
// The companion's own metadata beside a native transcript (saveMetadata): written for every conversation it starts,
// continues or configures, and for one it found a terminal holding.
const METADATA = 'persona-runtime.json'

// Match the node's assistant/health directories, including manager-scoped conversations.
export function isConversationDir(cwd, home, env) {
  return /^(assistant|health)(-m-[a-f0-9]+)?$/.test(basename(cwd)) && isAssistantDir(join(dirname(cwd), 'assistant'), home, env)
}

export function createGrokRuntime(options = {}) {
  const home = options.home || homedir()
  const grokHome = options.grokHome || process.env.GROK_HOME || join(home, '.grok')
  const launcher = options.launcher || 'grok-chat'
  // What the apps call it, and the Agent launcher (a Paseo provider running this Grok CLI and account) it runs the
  // assistant for: only what the person setting it up declares, never guessed from names.
  const displayName = typeof options.displayName === 'string' && options.displayName.trim() ? options.displayName.trim() : 'Grok'
  const assistantFor = typeof options.assistantFor === 'string' ? options.assistantFor.trim() : ''
  if (assistantFor && (!/^[A-Za-z_][A-Za-z0-9_-]*$/.test(assistantFor) || assistantFor === launcher)) throw new Error('Unsupported Grok assistant-for launcher')
  const launcherEntry = (model, models) => ({ name: launcher, agent: 'grok', display_name: displayName, ...(assistantFor ? { assistant_for: assistantFor } : {}),
    ...(model ? { model } : {}), ...(models ? { models } : {}) })
  const defaultModel = options.model || ''
  const defaultEffort = options.effort || ''
  const defaultMode = options.mode || 'default'
  if (!MODES.has(defaultMode)) throw new Error('Unsupported Grok permission mode')
  const log = options.log || (() => {})
  const sessions = new Map()
  const probes = new Map()
  let catalog = []
  let selectedModel = defaultModel
  let scanning
  let rescanning
  let stopped = false
  const acp = options.acp || new GrokAcp({ bin: options.bin, args: options.args,
    env: { ...process.env, GROK_HOME: grokHome }, log, request: handleRequest })
  acp.request = handleRequest
  const mcp = createMcpProxy({
    tools: async (s) => {
      if (!s.raw || s.closed || !sessions.has(s.id)) throw new Error('Conversation is not available')
      s.personaTools = await rt.tools({ assistant: s.assistant, sessionId: s.id })
      return s.personaTools
    },
    call: async (s, name, args) => {
      if (!s.raw || s.closed || !sessions.has(s.id)) throw new Error('Conversation is not available')
      if (s.mode === 'plan' && !['a2a_get', 'a2a_read', 'a2a_report', 'a2a_sessions'].includes(name)) {
        return { content: [{ type: 'text', text: 'Persona tools are unavailable in read-only mode.' }], is_error: true }
      }
      return rt.callTool({ name, args, session_id: s.id, assistant: s.assistant }, { signal: s.abort?.signal })
    },
  })

  const rt = createRuntime({ listSessions, listHistory, items, cursor, item, image, start, send, interrupt, rename: renameSession, close, models, modes, check }, {
    runtime: 'grok-chat', name: 'Grok', agent: 'grok', launcher, launcherModel: defaultModel, launchers: [launcherEntry(defaultModel)],
    assistant: true, answerFirst: 'phone', modelSwitch: true, readonly: true,
    socketPath: options.socketPath, connect: options.connect, log, refreshMs: options.refreshMs || 10_000,
    pushDelayMs: options.pushDelayMs ?? 50, retryMs: options.retryMs,
  })
  acp.on('gone', () => {
    for (const s of sessions.values()) s.loaded = 0
  })
  acp.on('notification', (method, params) => {
    if (method !== 'session/update') return
    const probe = probes.get(params.sessionId)
    if (probe) {
      if (params.update?.sessionUpdate === 'agent_message_chunk') probe.text += params.update.content?.text || ''
      return
    }
    const s = sessions.get(PREFIX + params.sessionId)
    if (!s || s.loading) return
    const u = params.update
    if (u?.sessionUpdate === 'config_option_update') configuration(s, u)
    updateItems(s, u)
    s.updated = new Date().toISOString()
    if (u?.sessionUpdate === 'agent_message_chunk') rt.stream(s.id, s.segment?.kind === 'text' ? s.segment.text : '')
    if (u?.sessionUpdate === 'tool_call') rt.streamEnd(s.id)
    push(s)
  })

  function createState(raw, cwd, restored = false) {
      // A rediscovered conversation belongs to the assistant only in its directories (or by its metadata, readMetadata).
    const s = { ...blankItems(), raw, id: PREFIX + raw, cwd, assistant: !restored || isConversationDir(cwd, home, options.env || process.env), title: 'Grok', mode: restored ? 'default' : defaultMode, modeKnown: !restored,
      model: '', effort: '', updated: new Date().toISOString(), history: `grok:${raw}`,
      restored, loaded: 0, running: false, tail: Promise.resolve(), queued: 0, epoch: 0, seen: new Set(), asks: new Set(), approved: new Set() }
    sessions.set(s.id, s)
    rt.sessionsChanged()
    return s
  }

  function requireSession(id) {
    const s = sessions.get(id)
    if (!s) throw new RpcError('Grok conversation is unavailable', 'not_found')
    return s
  }

  async function findSession(id) {
    if (!sessions.has(id)) await scan()
    return requireSession(id)
  }

  // A grok running in a terminal records the conversation it holds in active_sessions.json, with its pid; a session
  // opened through ACP (`grok agent stdio`: Orca's, Paseo's, the companion's own) is never entered there (Grok CLI
  // 1.0.97). One open in a terminal is shown read-only: a second writer through ACP would interleave with its turns.
  let terminalHeld = new Set()
  async function readTerminalHeld() {
    const held = new Set()
    try {
      const list = JSON.parse(await readFile(join(grokHome, 'active_sessions.json'), 'utf8'))
      for (const entry of Array.isArray(list) ? list : []) {
        if (!validRaw(entry?.session_id) || !Number.isInteger(entry.pid) || entry.pid <= 0 || entry.pid === acp.child?.pid) continue
        try { process.kill(entry.pid, 0) } catch (error) { if (error.code !== 'EPERM') continue }
        held.add(entry.session_id)
      }
    } catch (error) { if (error.code !== 'ENOENT' && !(error instanceof SyntaxError)) log(`Grok active sessions read: ${error.code || error.name}`) }
    terminalHeld = held
  }
  const inTerminal = (s) => terminalHeld.has(s.raw) && s.loaded !== acp.generation
  async function requireWritable(id) {
    if (!sessions.has(id)) await scan()
    await readTerminalHeld()
    const s = requireSession(id)
    if (inTerminal(s)) throw new RpcError('This Grok conversation is open in a terminal. Continue it there, or exit Grok in that terminal first.', 'terminal_open')
    return s
  }

  function configuration(s, value) {
    const offered = value?.models?.availableModels || value?._meta?.modelState?.availableModels
    if (offered) catalog = offered
    s.model = value?.models?.currentModelId || s.model
    for (const option of value?.configOptions || []) {
      if (option.id === 'model') s.model = option.currentValue
      if (option.id === 'reasoning_effort') s.effort = option.currentValue
    }
    selectedModel ||= s.model
    rt.launchersChanged([launcherEntry(defaultModel || selectedModel, modelOptions(catalog, defaultModel || selectedModel))])
  }

  const sessionDir = (s) => s.file ? dirname(s.file) : join(grokHome, 'sessions', encodeURIComponent(s.cwd), s.raw)
  const inputKey = (s) => createHash('sha256').update(JSON.stringify(s.items.filter((i) => i.role === 'user' &&
    (i.kind === 'image' || (i.kind === 'text' && i.text))).map((i) => [i.kind, i.text, i.image?.data]))).digest('hex')

  // create: false for a conversation found on disk, whose folder Grok may have removed since; it is not made again.
  async function saveMetadata(s, { create = true } = {}) {
    if (s.probe) return
    // Provider-owned metadata shares the native session's lifecycle. Nothing is written to Persona's server state directory.
    const data = JSON.stringify({ version: 1, session_id: s.raw, assistant: s.assistant, ...(s.closed ? { closed: true } : {}),
      ...(s.terminal ? { terminal: true } : {}),
      ...(s.modeKnown ? { mode: s.mode } : {}), ...(s.failure ? { failure: { message: s.failure.slice(0, 8192), input: s.failureKey } } : {}) })
    s.metadataLoaded = true
    s.saving = (s.saving || Promise.resolve()).catch(() => {}).then(async () => {
      const dir = sessionDir(s)
      if (create) await mkdir(dir, { recursive: true, mode: 0o700 })
      const file = join(dir, METADATA)
      const temporary = `${file}.${randomUUID()}.tmp`
      try { await writeFile(temporary, data, { mode: 0o600 }); await rename(temporary, file) }
      finally { await unlink(temporary).catch(() => {}) }
    })
    return s.saving
  }

  // Reads s's metadata once. False when there is none: a conversation the companion neither started nor continued, or
  // one created before metadata was supported.
  async function readMetadata(s) {
    if (s.metadataLoaded) return true
    try {
      const data = await readFile(join(sessionDir(s), METADATA), 'utf8')
      if (data.length > 32 * 1024) throw new Error('Oversized Grok runtime metadata')
      const value = JSON.parse(data)
      if (value.version !== 1 || value.session_id !== s.raw) throw new Error('Invalid Grok runtime metadata')
      if (MODES.has(value.mode)) { s.mode = value.mode; s.modeKnown = true }
      s.assistant = value.assistant === true
      if (value.closed === true) s.closed = true
      if (value.terminal === true) s.terminal = true
      if (typeof value.failure?.message === 'string' && value.failure.input === inputKey(s)) {
        s.failure = value.failure.message
        s.failureKey = value.failure.input
        recordFailure(s)
      }
      s.metadataLoaded = true
    } catch (error) {
      // A conversation created before metadata was supported has no verified permission setting. Keep default approval.
      if (error.code === 'ENOENT') return false
      log(`Grok runtime metadata read: ${error.code || error.name}`)
    }
    return true
  }

  // Whether the companion's metadata is beside a native transcript. A stat: another program's session costs no read.
  async function hasMetadata(dir) {
    try { await stat(join(dir, METADATA)); return true } catch (error) {
      if (error.code !== 'ENOENT' && error.code !== 'ENOTDIR') log(`Grok runtime metadata stat: ${error.code || error.name}`)
      return false
    }
  }

  async function scan() {
    // A caller arriving mid-scan waits for one more scan, which sees what changed after the running one began.
    if (scanning) {
      const rerun = () => { rescanning = null; return scan() }
      return (rescanning ||= scanning.then(rerun, rerun))
    }
    scanning = (async () => {
      await readTerminalHeld()
      let dirs = []
      try { dirs = await readdir(join(grokHome, 'sessions'), { withFileTypes: true }) } catch (error) { if (error.code !== 'ENOENT') throw error }
      for (const dir of dirs) {
        if (!dir.isDirectory()) continue
        let cwd
        try { cwd = decodeURIComponent(dir.name) } catch { continue }
        // Every working directory: the assistant's, and the ones where Grok was started in a terminal.
        const conversations = isConversationDir(cwd, home, options.env || process.env)
        const base = join(grokHome, 'sessions', dir.name)
        let entries
        try { entries = await readdir(base, { withFileTypes: true }) } catch (error) { if (error.code === 'ENOENT') continue; throw error }
        for (const entry of entries) {
          if (!entry.isDirectory() || !validRaw(entry.name) || probes.has(entry.name)) continue
          const held = terminalHeld.has(entry.name)
          // Outside the assistant's directories a conversation is listed only when the companion's metadata is beside
          // it (one it started or continued, or found a terminal holding) or Grok's active-session registry holds it now
          // (a grok in a terminal enters its session there; a session opened through ACP never is). Grok's record does
          // not say which client opened a session, and Orca and Paseo open theirs through ACP as the companion does:
          // such a session (an Orca chat, a Paseo agent or one of Paseo's helper calls, one nobody ever prompted) is
          // that program's to list, or nobody's (#20079).
          if (!conversations && !held && !sessions.has(PREFIX + entry.name) && !await hasMetadata(join(base, entry.name))) continue
          try {
            const summary = JSON.parse(await readFile(join(base, entry.name, 'summary.json'), 'utf8'))
            if (summary.info?.cwd !== cwd || summary.info?.id !== entry.name) continue
            // Background CLI runs and child agents are not interactive terminal conversations.
            if (!conversations && (summary.session_kind === 'headless' || summary.session_kind === 'subagent')) continue
            // Older terminal conversations are left unread until they are updated again.
            if (!conversations && !sessions.has(PREFIX + entry.name) && !held &&
              !(Date.now() - Date.parse(summary.updated_at) < TERMINAL_RECENT_MS)) continue
            const s = sessions.get(PREFIX + entry.name) || createState(entry.name, cwd, true)
            s.file = join(base, entry.name, 'updates.jsonl')
            if (!s.running) {
              s.title = summary.generated_title || summary.title || summary.session_summary || s.title
              s.model = summary.current_model_id || s.model
              s.effort = summary.reasoning_effort || s.effort
              s.updated = summary.updated_at || s.updated
              // A terminal's turns reach a watching phone as the native transcript grows.
              if (await readTranscript(s) && rt.watching(s.id)) rt.append(s.id, { items: s.items.map(placeholder), fromSeq: 0, toSeq: s.items.length, history: s.history })
              // A terminal's conversation is remembered beside its transcript, so it stays listed after the terminal exits.
              // A write that failed is tried again on the next scan, whether or not the terminal still holds it.
              if (!stopped && !await readMetadata(s) && !conversations && (held || s.terminal)) {
                s.terminal = true
                await saveMetadata(s, { create: false }).catch((error) => {
                  s.metadataLoaded = false
                  log(`Grok runtime metadata write: ${error.code || error.name}`)
                })
              }
            }
          } catch (error) { if (error.code !== 'ENOENT' && !(error instanceof SyntaxError)) log(`Grok transcript read: ${error.code || error.name}`) }
        }
      }
      // Native cleanup can remove a whole cwd group between scans. Forget only rediscovered, unowned conversations;
      // a new chat may not have flushed its summary yet, and the assistant keeps its own conversation lifecycle.
      for (const [id, s] of sessions) {
        if (!s.restored || s.assistant) continue
        try { await stat(join(sessionDir(s), 'summary.json')) }
        catch (error) {
          if (error.code !== 'ENOENT') { log(`Grok summary stat: ${error.code || error.name}`); continue }
          // Check after the filesystem await: a turn may have started or queued while the summary was checked.
          if (s.running || s.queued || s.loading || terminalHeld.has(s.raw)) continue
          sessions.delete(id)
          mcp.release(s)
          rt.sessionsChanged()
        }
      }
    })().finally(() => { scanning = null })
    return scanning
  }

  async function readTranscript(s) {
    const file = s.file || join(grokHome, 'sessions', encodeURIComponent(s.cwd), s.raw, 'updates.jsonl')
    try {
      const info = await stat(file)
      const stamp = `${info.mtimeMs}:${info.size}`
      if (stamp === s.stamp) return false
      const data = await readFile(file, 'utf8')
      // Records without their own timestamp inherit the session summary's time or the transcript file's stable
      // mtime, never the moment this replay runs.
      const fallbackMs = parseTsMs(s.updated) || info.mtimeMs
      const parsed = parseTranscript(data, fallbackMs)
      // A newly-created chat can be listed before Grok flushes its first response.
      if (!parsed.items.length && s.items.length) return false
      const echoes = new Map()
      for (const i of s.items) if (i.client_msg_id) echoes.set(i.text, [...(echoes.get(i.text) || []), i.client_msg_id])
      for (const i of parsed.items) if (i.role === 'user' && i.kind === 'text' && echoes.get(i.text)?.length) i.client_msg_id = echoes.get(i.text).shift()
      Object.assign(s, parsed, { stamp, file, history: `grok:${s.raw}:${createHash('sha256').update(data).digest('hex').slice(0, 16)}` })
      if (s.failure && s.failureKey !== inputKey(s)) { s.failure = null; s.failureKey = null }
      if (s.failure) recordFailure(s)
      return true
    } catch (error) { if (error.code !== 'ENOENT') throw error }
    return false
  }

  function row(s) {
    return { session_id: s.id, cwd: s.cwd, title: s.title, status: s.running || s.queued ? 'working' : s.items.length ? 'done' : 'idle',
      updated_at: s.updated, rev: s.rev, model: s.model, effort: s.effort, ...(s.modeKnown ? { permission_mode: s.mode } : {}),
      last_text: s.lastText, launcher, agent: 'grok', agent_label: 'Grok', space_id: s.cwd, space_name: basename(s.cwd),
      ...(s.failure ? { turn_error: `API Error: ${s.failure}` } : {}),
      efforts: modelOptions(catalog, s.model).find((m) => m.id === s.model)?.efforts }
  }

  // A conversation a terminal holds stays listed however long ago it was last updated.
  async function listSessions() { await scan(); return rt.recent([...sessions.values()].filter((s) => !s.closed).map(row), { pinned: (r) => r.status === 'working' || terminalHeld.has(sessions.get(r.session_id)?.raw) }) }

  // listHistory (#24036) is the uncapped, windowed counterpart of listSessions: it enumerates the full
  // on-disk Grok catalog instead of rt.recent's 7-day / 80-row live window. It keeps scan()'s ownership gates so
  // sessions another ACP program opened (Orca, Paseo) stay that program's, and keeps the headless/subagent
  // exclusion, but it does not apply the TERMINAL_RECENT_MS age cut. Rows carry the summary's real updated_at as
  // both updated_at and active_at; the shared rt.history helper applies since/until/cursor/limit ordering and paging.
  // user_messages is intentionally not counted here: history enumeration reads summary.json only and stays light.
  async function listHistory(params) {
    let diskRows = []
    let complete = true
    try {
      await readTerminalHeld()
      diskRows = await historyDiskRows()
    } catch (error) {
      // A failed enumeration must not be reported as a complete window; the in-memory rows still answer.
      complete = false
      log(`Grok list history sessions: ${error.code || error.name}`)
    }
    const byId = new Map()
    for (const r of diskRows) byId.set(r.session_id, r)
    for (const s of sessions.values()) {
      if (s.closed) continue
      const liveRow = row(s)
      const liveMs = parseTsMs(liveRow.active_at || liveRow.updated_at)
      const disk = byId.get(liveRow.session_id)
      // The live row is fresher for session state, but it carries no history-only fields; keep the disk summary's
      // start time and archive mark, and pick the fresher of live and disk activity timestamps so recent live turns
      // are never shadowed by an unflushed summary.json.
      if (disk) {
        const diskMs = parseTsMs(disk.active_at || disk.updated_at)
        if (Number.isFinite(liveMs) && (!Number.isFinite(diskMs) || liveMs >= diskMs)) {
          liveRow.active_at = new Date(liveMs).toISOString()
        } else if (Number.isFinite(diskMs)) {
          const diskIso = new Date(diskMs).toISOString()
          liveRow.active_at = diskIso
          liveRow.updated_at = diskIso
        }
        if (!liveRow.started_at && disk.started_at) liveRow.started_at = disk.started_at
        if (!liveRow.archived && disk.archived) liveRow.archived = disk.archived
        // The live list row carries the runtime identity too; keep the disk row's agent as a
        // fallback so a merge source can never yield a history row without its agent.
        if (!liveRow.agent && disk.agent) liveRow.agent = disk.agent
        if (!liveRow.agent_label && disk.agent_label) liveRow.agent_label = disk.agent_label
      } else if (!liveRow.active_at && Number.isFinite(liveMs)) {
        liveRow.active_at = new Date(liveMs).toISOString()
      }
      byId.set(liveRow.session_id, liveRow)
    }
    return rt.history([...byId.values()], params, { complete })
  }

  // historyDiskRows enumerates every owned conversation directory under Grok's sessions root. Read-only and light:
  // each conversation's summary.json only (never updates.jsonl), so a large catalog stays cheap.
  async function historyDiskRows() {
    let dirs = []
    try { dirs = await readdir(join(grokHome, 'sessions'), { withFileTypes: true }) }
    catch (error) { if (error.code === 'ENOENT') return []; throw error }
    const out = []
    for (const dir of dirs) {
      if (!dir.isDirectory()) continue
      let cwd
      try { cwd = decodeURIComponent(dir.name) } catch { continue }
      const base = join(grokHome, 'sessions', dir.name)
      let entries
      try { entries = await readdir(base, { withFileTypes: true }) }
      catch (error) { if (error.code === 'ENOENT') continue; throw error }
      const conversations = isConversationDir(cwd, home, options.env || process.env)
      for (const entry of entries) {
        if (!entry.isDirectory() || !validRaw(entry.name) || probes.has(entry.name)) continue
        const raw = entry.name
        try {
          const dirPath = join(base, raw)
          const summaryFile = join(dirPath, 'summary.json')
          const summary = JSON.parse(await readFile(summaryFile, 'utf8'))
          if (summary?.info?.id !== raw || summary.info?.cwd !== cwd) continue
          const held = terminalHeld.has(raw)
          const known = sessions.has(PREFIX + raw)
          // Same ownership gate as scan(): an unowned ACP session belongs to Orca/Paseo/nobody, not this runtime.
          if (!conversations && !held && !known && !await hasMetadata(dirPath)) continue
          if (!conversations && (summary.session_kind === 'headless' || summary.session_kind === 'subagent')) continue
          const summaryMs = parseTsMs(summary.updated_at)
          const fileMs = await stat(summaryFile).then((st) => st.mtimeMs).catch(() => 0)
          const atMs = Number.isFinite(summaryMs) ? summaryMs : fileMs
          if (!atMs) continue
          const sessionCwd = typeof summary.info?.cwd === 'string' ? summary.info.cwd : cwd
          const title = summary.generated_title || summary.title || summary.session_summary || basename(sessionCwd)
          const historyRow = {
            session_id: PREFIX + raw,
            cwd: sessionCwd,
            title,
            status: 'offline',
            updated_at: new Date(atMs).toISOString(),
            active_at: new Date(atMs).toISOString(),
            rev: Math.round(atMs),
            agent: 'grok',
            agent_label: 'Grok',
            space_id: sessionCwd,
            space_name: basename(sessionCwd),
          }
          if (summary.current_model_id) historyRow.model = summary.current_model_id
          if (summary.reasoning_effort) historyRow.effort = summary.reasoning_effort
          const startedMs = parseTsMs(summary.created_at ?? summary.createdAt ?? summary.info?.created_at)
          if (Number.isFinite(startedMs)) historyRow.started_at = new Date(startedMs).toISOString()
          if (summary.archived === true || summary.is_archived === true) historyRow.archived = true
          out.push(historyRow)
        } catch (error) {
          if (error.code !== 'ENOENT' && !(error instanceof SyntaxError)) {
            log(`Grok history summary read: ${error.code || error.name}`)
          }
        }
      }
    }
    return out
  }

  const placeholder = (i) => i.image ? { ...i, image: { mime: i.image.mime, data: '', lazy: true, size: Buffer.from(i.image.data, 'base64').length } } : i
  function push(s) { rt.append(s.id, { items: s.items.map(placeholder), fromSeq: 0, toSeq: s.items.length, history: s.history }); rt.sessionsChanged() }
  async function items(params) { await scan(); const s = requireSession(params.session_id); return page(s.items.map(placeholder), params, { history: s.history, toSeq: s.items.length }) }
  async function cursor(id) { const s = await findSession(id); return { to_seq: s.items.length, history: s.history } }
  async function item({ session_id, item_id }) { const s = await findSession(session_id); const value = s.items.find((i) => i.id === item_id); if (!value) throw new RpcError('Item not found', 'not_found'); return value }
  async function image(params) { const value = await item(params); if (!value.image) throw new RpcError('Image not found', 'not_found'); return value.image }

  function recordFailure(s) {
    s.lastText = `API Error: ${s.failure}`
    if (s.items.at(-1)?.text !== s.lastText) addItem(s, { role: 'assistant', kind: 'text', text: s.lastText })
    if (!s.history.endsWith(':error')) s.history += ':error'
  }

  async function models() {
    const info = await acp.ready()
    catalog = info?._meta?.modelState?.availableModels || catalog
    selectedModel ||= info?._meta?.modelState?.currentModelId || ''
    return { models: modelOptions(catalog, defaultModel || selectedModel) }
  }

  async function apply(s, { model, effort, mode } = {}, remaining) {
    if (mode && !MODES.has(mode)) throw new RpcError('Unsupported Grok permission mode', 'invalid_params')
    if (model && model !== s.model) {
      configuration(s, await acp.call('session/set_config_option', { sessionId: s.raw, configId: 'model', value: model }, remaining?.()))
      if (s.model !== model) throw new Error('Grok did not apply the selected model')
    }
    if (effort) {
      const offered = modelOptions(catalog, s.model).find((m) => m.id === s.model)?.efforts || []
      if (!offered.includes(effort)) throw new Error(`The Grok model does not offer reasoning effort ${effort}`)
      if (effort !== s.effort) configuration(s, await acp.call('session/set_config_option', { sessionId: s.raw, configId: 'reasoning_effort', value: effort }, remaining?.()))
      if (s.effort !== effort) throw new Error('Grok did not apply the selected reasoning effort')
    }
    if (mode) { s.mode = mode; s.modeKnown = true }
    await saveMetadata(s)
  }

  async function check(params) {
    if (!params.cwd || !params.prompt) throw new Error('Grok checks require a temporary directory and prompt')
    const started = Date.now()
    const deadline = started + (options.checkTimeoutMs ?? 75_000)
    const remaining = () => {
      if (Date.now() >= deadline) throw new Error('Grok availability check timed out')
      return deadline - Date.now()
    }
    const cwd = resolve(params.cwd)
    let s
    try {
      await acp.ready()
      const value = await acp.call('session/new', { cwd, mcpServers: [], _meta: { 'x.ai/hooks': HOOKS, yoloMode: false } }, remaining())
      if (!validRaw(value.sessionId)) throw new Error('Grok returned an invalid check session ID')
      s = { raw: value.sessionId, cwd, probe: true, model: '', effort: '', text: '' }
      probes.set(s.raw, s)
      configuration(s, value)
      await apply(s, { model: defaultModel, effort: defaultEffort, mode: 'plan' }, remaining)
      const result = await acp.call('session/prompt', { sessionId: s.raw, prompt: [{ type: 'text', text: params.prompt }] }, remaining())
      if (result?.stopReason !== 'end_turn') throw new Error(`Grok availability check ended with ${result?.stopReason || 'no stop reason'}`)
      if (!s.text.trim()) throw new Error('Grok availability check returned no answer')
      return { ok: true, agent: 'grok', model: s.model, answer: s.text.trim().slice(0, 400), millis: Date.now() - started }
    } catch (error) {
      return { ok: false, agent: 'grok', model: s?.model, error: error.message, millis: Date.now() - started }
    } finally {
      if (s) {
        acp.notify('session/cancel', { sessionId: s.raw })
        let closed = false
        try { await acp.call('session/close', { sessionId: s.raw }, 5000); closed = true } catch { log('Grok check session could not be closed') }
        probes.delete(s.raw)
        // Delete only this successfully closed probe's own native record. Other chats in the directory are untouched.
        if (closed) {
          const dir = sessionDir(s)
          await rm(dir, { recursive: true, force: true })
          await rmdir(dirname(dir)).catch(() => {})
        }
      }
    }
  }

  async function loaded(s) {
    for (;;) {
      if (s.closed) return
      await acp.ready()
      if (s.closed || s.loaded === acp.generation) return
      if (s.loadingPromise) {
        await s.loadingPromise
        continue
      }
      s.loading = true
      s.loadingPromise = (async () => {
        try {
          const mcpServers = await mcp.forSession(s)
          if (s.closed) return
          await acp.ready()
          const gen = acp.generation
          configuration(s, await acp.call('session/load', { sessionId: s.raw, cwd: s.cwd, mcpServers, _meta: { 'x.ai/hooks': HOOKS, yoloMode: true } }))
          if (!s.closed && acp.generation === gen) s.loaded = gen
          await readTranscript(s)
        } finally {
          s.loading = false
          s.loadingPromise = null
        }
      })()
      await s.loadingPromise
    }
  }

  async function start(params) {
    const cwd = resolve(params.cwd || join(stateDir(home), 'assistant'))
    const value = await acp.call('session/new', { cwd, mcpServers: [], _meta: { 'x.ai/hooks': HOOKS, yoloMode: true } })
    if (!validRaw(value.sessionId)) throw new Error('Grok returned an invalid session ID')
    const s = createState(value.sessionId, cwd)
    s.assistant = params.assistant === true || isConversationDir(cwd, home, options.env || process.env)
    configuration(s, value)
    await loaded(s)
    await apply(s, { model: params.model || defaultModel, effort: params.effort || defaultEffort, mode: params.permission_mode })
    rt.sessionsChanged()
    const hasImages = Array.isArray(params.images) && params.images.some((i) => i?.data)
    if (params.prompt || hasImages) await send({ ...params, session_id: s.id, text: params.prompt || '' })
    return { session: row(s) }
  }

  async function send(params) {
    const s = await requireWritable(params.session_id)
    if (s.closed) throw new RpcError('Grok conversation is closed', 'closed')
    const msgId = params.client_msg_id
    if (msgId && s.seen.has(msgId)) return { queued: s.running || s.queued > 0 }
    if (msgId) {
      s.seen.add(msgId)
      while (s.seen.size > 1000) s.seen.delete(s.seen.values().next().value)
    }
    try {
      await loaded(s)
      if (s.closed) throw new RpcError('Grok conversation is closed', 'closed')
    } catch (error) {
      if (msgId) s.seen.delete(msgId)
      throw error
    }
    const wasBusy = s.running || s.queued > 0
    const epoch = s.epoch
    s.queued++
    s.tail = s.tail.catch(() => {}).then(async () => {
      s.queued--
      if (stopped || epoch !== s.epoch || s.closed) { if (msgId) s.seen.delete(msgId); return }
      s.running = true
      s.abort = new AbortController()
      s.memoryDir = params.memory_dir
      s.segment = null
      s.lastText = ''
      s.echo = { text: params.text || '', id: params.client_msg_id }
      s.failure = null
      s.failureKey = null
      let echoed = false
      const echoUser = () => {
        if (echoed) return
        echoed = true
        addItem(s, { role: 'user', kind: 'text', text: params.text || '', ...(params.client_msg_id ? { client_msg_id: params.client_msg_id } : {}) })
        for (const i of params.images || []) if (i.data) addItem(s, { role: 'user', kind: 'image', image: { mime: i.media_type || i.mime || 'image/png', data: i.data } })
        rt.streamEnd(s.id)
        push(s)
      }
      try {
        await loaded(s)
        if (stopped || epoch !== s.epoch || s.closed || s.abort.signal.aborted) { if (msgId) s.seen.delete(msgId); return }
        echoUser()
        await apply(s, { model: params.model, effort: params.effort, mode: params.mode || params.permission_mode })
        s.personaTools = await rt.tools({ assistant: s.assistant, sessionId: s.id })
        const context = params.context ? (contextWrapped(params.context) ? params.context + '\n\n' : `<persona-context>\n${params.context}\n</persona-context>\n\n`) : ''
        const prompt = [{ type: 'text', text: context + (params.text || '') }, ...(params.images || []).filter((i) => i.data).map((i) => ({ type: 'image', data: i.data, mimeType: i.media_type || i.mime || 'image/png' }))]
        await acp.call('session/prompt', { sessionId: s.raw, prompt }, 0)
      } catch (error) {
        if (!stopped && !s.abort.signal.aborted) { echoUser(); s.failure = error.message; s.failureKey = inputKey(s) }
      } finally {
        s.running = false
        s.segment = null
        s.echo = null
        s.abort.abort()
        for (const abort of s.asks) abort.abort()
        s.approved.clear()
        if (!stopped) {
          s.updated = new Date().toISOString()
          await readTranscript(s)
          if (s.failure) recordFailure(s)
          await saveMetadata(s)
          rt.streamEnd(s.id)
          push(s)
        }
      }
    })
    // A turn's error is part of its transcript, and cannot become an unhandled rejection in the companion.
    s.tail.catch((error) => { log(`Grok turn cleanup: ${error.code || error.name}`); s.running = false; rt.sessionsChanged() })
    rt.sessionsChanged()
    return wasBusy ? { queued: true } : {}
  }

  async function interrupt({ session_id }) {
    const s = requireSession(session_id)
    s.epoch++
    s.abort?.abort()
    for (const abort of s.asks) abort.abort()
    if (!s.running && !s.queued) return { settled: true }
    acp.notify('session/cancel', { sessionId: s.raw })
    let timer
    try { await Promise.race([s.tail, new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('Grok has not stopped yet')), 15_000); timer.unref() })]) } finally { clearTimeout(timer) }
    return { settled: true }
  }
  async function renameSession({ session_id, title }) {
    const name = typeof title === 'string' ? title.trim() : ''
    if (!name) throw new RpcError('A conversation title is required', 'invalid_params')
    await scan()
    const s = await requireWritable(session_id)
    if (s.closed) throw new RpcError('Grok conversation is closed', 'closed')
    // The native operation persists a manual title, so refreshes and later turns keep the user's name.
    const result = await acp.call('_x.ai/session/rename', { sessionId: s.raw, title: name, cwd: s.cwd })
    if (result?.success !== true) throw new Error('Grok did not rename the conversation')
    s.title = name
    rt.sessionsChanged()
  }
  async function close(params) {
    await scan()
    await requireWritable(params.session_id)
    await interrupt(params)
    const s = requireSession(params.session_id)
    await acp.call('session/close', { sessionId: s.raw })
    s.closed = true
    s.loaded = 0
    mcp.release(s)
    await saveMetadata(s)
    rt.sessionsChanged()
  }
  async function modes({ session_id, permission_mode, model, effort }) {
    const s = await requireWritable(session_id)
    if (s.closed) throw new RpcError('Grok conversation is closed', 'closed')
    await loaded(s)
    await apply(s, { mode: permission_mode, model, effort })
    rt.sessionsChanged()
  }

  async function ask(s, name, input, key) {
    const abort = new AbortController()
    const timer = setTimeout(() => abort.abort(), 540_000)
    s.asks.add(abort)
    try {
      const answer = await rt.ask({ id: interactionId('grok', s.id, 'permission', key), kind: 'permission', session_id: s.id,
        tool_name: toolName(name), tool_input: input, summary: summaryOf(name, input) }, { signal: abort.signal, timeoutSeconds: 530 })
      return answer?.allow === true
    } catch { return false } finally { clearTimeout(timer); s.asks.delete(abort) }
  }

  async function handleRequest(method, params) {
    const s = sessions.get(PREFIX + params?.sessionId)
    const deny = { decision: 'deny', reason: 'Persona could not authorize this tool.' }
    if (method === '_x.ai/hooks/run' || method === 'x.ai/hooks/run') {
      if (!s || s.abort?.signal.aborted) return deny
      const name = params.toolName || ''
      const input = params.toolInput || {}
      const stored = params.toolUseId ? s.tools.get(params.toolUseId) : undefined
      const gate = checkShellGate(s, name, stored?.kind, input, stored?.rawInput)
      if (gate) return { decision: 'deny', reason: gate.reason }
      const details = stored?._meta?.['x.ai/tool']
      const readOnly = details?.read_only === true || READ_TOOLS.has(name)
      if (s.mode === 'plan' && !readOnly) return { decision: 'deny', reason: 'This conversation is read-only.' }
      const memoryWrite = s.assistant && isMemoryWriteToolCall(name, input, s.memoryDir, s.cwd)
      const ownTool = name.startsWith('persona__') || name.startsWith('mcp__persona__')
      const allowed = readOnly || ownTool || memoryWrite || s.mode === 'bypassPermissions' ||
        (s.mode === 'acceptEdits' && WRITE_TOOLS.has(name)) || await ask(s, name, input, params.toolUseId || name)
      if (allowed) { if (params.toolUseId) s.approved.add(params.toolUseId); return {} }
      return deny
    }
    if (method === 'session/request_permission') {
      if (!s || s.abort?.signal.aborted) return { outcome: { outcome: 'cancelled' } }
      const call = params.toolCall || {}
      const stored = call.toolCallId ? s.tools.get(call.toolCallId) : undefined
      const name = call._meta?.['x.ai/tool']?.name || stored?._meta?.['x.ai/tool']?.name || call.title || stored?.title || ''
      const details = call._meta?.['x.ai/tool'] || stored?._meta?.['x.ai/tool']
      // The native permission request is a second boundary: a missing or late hook must not make plan mode writable or bypass shell gates.
      if (s.mode === 'plan' && details?.read_only !== true && !READ_TOOLS.has(name)) return { outcome: { outcome: 'cancelled' } }
      if (checkShellGate(s, name, call.kind || stored?.kind, call.rawInput, stored?.rawInput)) return { outcome: { outcome: 'cancelled' } }
      const options = params.options || []
      const allowing = options.filter((o) => o.kind?.startsWith('allow'))
      if (new Set(allowing.map((o) => o.kind)).size < allowing.length) {
        // ACP also carries questions as several options of the same allow kind. Automatic permissions never choose an answer.
        const question = call.title || 'Grok needs your choice'
        const abort = new AbortController()
        const timer = setTimeout(() => abort.abort(), 540_000)
        s.asks.add(abort)
        try {
          const answer = await rt.ask({ id: interactionId('grok', s.id, 'question', call.toolCallId || question), kind: 'question', session_id: s.id,
            tool_name: 'AskUserQuestion', questions: [{ question, options: allowing.map((o) => ({ label: o.name || o.optionId, description: '' })), multi_select: false }] },
          { signal: abort.signal, timeoutSeconds: 530 })
          const selected = allowing.find((o) => (o.name || o.optionId) === answer?.answers?.[question])
          return selected ? { outcome: { outcome: 'selected', optionId: selected.optionId } } : { outcome: { outcome: 'cancelled' } }
        } catch { return { outcome: { outcome: 'cancelled' } } } finally { clearTimeout(timer); s.asks.delete(abort) }
      }
      const allow = options.find((o) => o.kind === 'allow_once')
      const rawInput = (call.rawInput && typeof call.rawInput === 'object' && !Array.isArray(call.rawInput) && Object.keys(call.rawInput).length
        ? call.rawInput
        : stored?.rawInput) || {}
      const accepted = Boolean(call.toolCallId && s.approved.has(call.toolCallId)) || (s.mode === 'bypassPermissions') || await ask(s, name || 'Tool', rawInput, call.toolCallId || 'permission')
      return accepted && allow ? { outcome: { outcome: 'selected', optionId: allow.optionId } } : { outcome: { outcome: 'cancelled' } }
    }
    throw new Error(`Unsupported Grok request: ${method}`)
  }

  return {
    start: () => rt.start(),
    stop: async () => {
      stopped = true
      for (const s of sessions.values()) {
        s.epoch++
        s.abort?.abort()
        for (const abort of s.asks) abort.abort()
      }
      rt.stop()
      await acp.stop()
      mcp.stop()
      await Promise.all([...sessions.values()].map((s) => s.tail.catch(() => {})))
      await scanning?.catch(() => {})
      await Promise.all([...sessions.values()].map((s) => s.saving?.catch(() => {})))
    },
    runtime: rt, driver: { start, send, interrupt, rename: renameSession, models, modes, items, listSessions, listHistory, check }, sessions }
}
