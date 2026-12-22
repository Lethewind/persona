#!/usr/bin/env node
import { randomUUID } from 'node:crypto'
import { closeSync, realpathSync } from 'node:fs'
import { access, appendFile, readdir, readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { setTimeout as delay } from 'node:timers/promises'

const root = process.env.KIRO_TEST_STATE

function fixtureModels() {
  if (process.env.KIRO_TEST_MODELS) {
    try {
      const data = JSON.parse(process.env.KIRO_TEST_MODELS)
      if (Array.isArray(data?.models)) return data
    } catch {}
  }
  return {
    models: [
      { model_id: 'auto', model_name: 'auto', context_window_tokens: 1000000 },
      { model_id: 'model-a', model_name: 'Model A', context_window_tokens: 200000 },
      { model_id: 'model-b', model_name: 'Model B', context_window_tokens: 986000 },
    ],
    default_model: 'auto',
  }
}

// A shared log lets a test inspect what each short-lived worker saw: ACP params
// (including mcpServers), the prompt block order, and permission outcomes.
async function record(value) {
  if (!root) return
  try {
    await appendFile(join(root, 'acp-calls.jsonl'), JSON.stringify(value) + '\n')
  } catch {}
}

if (process.argv.includes('--list-models')) {
  if (process.env.KIRO_TEST_MODELS_FAIL) {
    process.stderr.write('model listing failed\n')
    process.exit(1)
  }
  process.stdout.write(JSON.stringify(fixtureModels()), () => process.exit(0))
} else if (process.argv.includes('--list-sessions')) {
  if (process.env.KIRO_TEST_LIST_FAIL) {
    process.stderr.write('session listing failed\n')
    process.exit(1)
  }
  const entries = await readdir(root, { withFileTypes: true })
  const groups = new Map()
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    if (!entry.isFile() || !entry.name.endsWith('.json')) continue
    const session = JSON.parse(await readFile(join(root, entry.name), 'utf-8'))
    const cwd = session.info?.cwd
    if (typeof cwd !== 'string') continue
    // Windows reports the extended-length prefix on native session paths.
    const key = process.platform === 'win32' ? '\\\\?\\' + cwd : cwd
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key).push({
      sessionId: session.info.sessionId,
      source: session.info.source ?? 'v2',
      title: session.info.title,
      updatedAt: session.info.updatedAt,
      messageCount: session.updates?.length ?? 0,
    })
  }
  const json = JSON.stringify([...groups].map(([cwd, sessions]) => ({ cwd, complete: true, sessions })))
  process.stdout.write(json, () => process.exit(0))
} else if (process.argv.includes('acp')) {
  await acp()
}

async function acp() {
  const write = (message) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...message }) + '\n')
  const reply = (id, result) => write({ id, result })
  const update = (sessionId, update) => write({ method: 'session/update', params: { sessionId, update } })
  const user = (text) => ({ sessionUpdate: 'user_message_chunk', content: { type: 'text', text } })
  const userImage = (block) => ({ sessionUpdate: 'user_message_chunk',
    content: { type: 'image', mimeType: block.mimeType, data: block.data } })
  const agent = (text, messageId) => ({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text }, messageId })
  const tool = { toolCallId: 'tool-1', title: 'Echo', kind: 'execute', rawInput: { command: 'echo sample' } }
  // `permission`, or `permission <kind> <argument>` so a test can choose the tool kind
  // and the path/command the companion must inspect.
  const permissionTool = (text) => {
    const [verb, ...rest] = text.split(' ')
    if (verb !== 'permission') return tool
    const kind = rest[0]
    const argument = rest.slice(1).join(' ')
    if (kind === 'edit') return { toolCallId: 'tool-1', title: 'Edit file', kind: 'edit', rawInput: { file_path: argument } }
    if (kind === 'write') return { toolCallId: 'tool-1', title: 'Write file', kind: 'write', rawInput: { file_path: argument, content: 'x' } }
    if (kind === 'execute') return { toolCallId: 'tool-1', title: 'Run command', kind: 'execute', rawInput: { command: argument } }
    if (kind === 'read') return { toolCallId: 'tool-1', title: 'Read file', kind: 'read', rawInput: { path: argument } }
    if (kind === 'search') return { toolCallId: 'tool-1', title: 'Search', kind: 'search', rawInput: { query: argument } }
    // A shell request whose tool_call never arrived: the companion cannot learn its kind.
    if (kind === 'untracked') return { toolCallId: 'tool-1', title: 'Run command', untracked: true, rawInput: { command: argument } }
    // A non-shell tool whose input carries two different commands.
    if (kind === 'mixed') return { toolCallId: 'tool-1', title: 'Other tool', kind: 'other', rawInput: { command: argument, cmd: 'mail-gate send' } }
    // A non-shell tool whose command is an argv array rather than a string.
    if (kind === 'argv') return { toolCallId: 'tool-1', title: 'Other tool', kind: 'other', rawInput: { command: argument.split(' ') } }
    // A tool with an inspectable string command alongside a non-string cmd payload.
    if (kind === 'mixed-argv') return { toolCallId: 'tool-1', title: 'Run command', kind: 'execute', rawInput: { command: argument, cmd: ['mail-gate', 'send'] } }
    // `permission patch <memory file> <other file>`: a memory path with a patch body for another file.
    if (kind === 'patch') {
      const [file, other] = rest.slice(1)
      return { toolCallId: 'tool-1', title: 'Edit file', kind: 'edit', rawInput: { file_path: file, patch: `*** Update File: ${other}` } }
    }
    return tool
  }
  // Real Kiro reports the same list on session/new and session/load.
  const listed = fixtureModels()
  const availableModels = []
  const addModel = (id, name) => {
    if (typeof id !== 'string' || !id || availableModels.some((model) => model.modelId === id)) return
    availableModels.push({ modelId: id, name: name || id })
  }
  addModel(listed.default_model)
  for (const model of listed.models) addModel(model?.model_id, model?.model_name)
  const modelIds = availableModels.map((model) => model.modelId)
  const models = (currentModelId) => ({ currentModelId, availableModels })
  // Opt-in so existing transcript expectations stay untouched: every completed turn reports
  // the same metering credit and records it in the session file as real Kiro does.
  const metering = process.env.KIRO_TEST_METERING ? Number(process.env.KIRO_TEST_CREDIT || 0.5) : undefined
  const contextEnv = process.env.KIRO_TEST_CONTEXT_USAGE
  const contextPercent = contextEnv !== undefined ? Number(contextEnv)
    : metering !== undefined ? 1.46 : undefined
  const usageData = {
    planName: 'KIRO PRO', billingCycleReset: '2027-01-01',
    overagesEnabled: false, isEnterprise: false,
    usageBreakdowns: [{
      resourceType: 'CREDIT', displayName: 'Credits', used: 250, limit: 1000, percentage: 25,
      currentOverages: 0, overageRate: 0.04, overageCharges: 0, currency: 'USD', hasLimit: true,
    }],
    bonusCredits: [
      { name: 'Promotional bonus credits for testing', used: 0, total: 2000, daysUntilExpiry: 30 },
      { name: 'Trial credits', used: 0, total: 500, daysUntilExpiry: 120, bonusType: 'FIRST_UPGRADE_TRIAL' },
    ],
    addOnCredits: [], overageCapable: true,
  }
  let session
  let active
  let permissionId = 0
  // Kiro remembers the selected model only inside one worker process.
  let processModel = ''
  let setModelCalls = 0
  let closeAfterUsage = false

  const lines = createInterface({ input: process.stdin, crlfDelay: Infinity })
  const closeInput = () => {
    lines.close()
    closeSync(0)
    // Stay alive so the host observes a write failure before a process exit.
    setTimeout(() => process.exit(0), 8_000)
  }

  for await (const line of lines) {
    const { id, method, params, result } = JSON.parse(line)
    switch (method) {
      case 'initialize':
        reply(id, { protocolVersion: 1, agentInfo: { name: 'Kiro CLI Agent' },
          agentCapabilities: { loadSession: true, sessionCapabilities: {} } })
        write({ method: '_kiro.dev/subagent/list_update', params: { subagents: [] } })
        break
      case 'session/list':
        if (process.env.KIRO_TEST_CLOSE_STDIN_AFTER_LIST) closeInput()
        write({ id, error: { code: -32601, message: 'Method not found' } })
        if (process.env.KIRO_TEST_EXIT_AFTER_LIST) process.stdout.write('', () => process.exit(0))
        break
      case 'session/new':
        // process.cwd() is resolved; a temporary folder can be behind a link (macOS /var -> /private/var).
        if (process.cwd() !== realpathSync(params.cwd)) throw new Error('wrong worker directory')
        session = { info: { sessionId: randomUUID(), cwd: params.cwd }, updates: [], model: 'auto' }
        await record({ type: 'new', cwd: params.cwd, mcpServers: params.mcpServers, args: process.argv.slice(2) })
        reply(id, { sessionId: session.info.sessionId, models: models('auto') })
        break
      case 'session/set_model': {
        setModelCalls++
        if (process.env.KIRO_TEST_NO_SET_MODEL) {
          write({ id, error: { code: -32601, message: 'Method not found' } })
        } else {
          // Real Kiro acknowledges every model ID, even one it never offers.
          session.model = params.modelId
          processModel = params.modelId
          reply(id, {})
        }
        break
      }
      case 'session/load':
        session = JSON.parse(await readFile(join(root, params.sessionId + '.json'), 'utf-8'))
        if (process.cwd() !== realpathSync(session.info.cwd)) throw new Error('wrong restored worker directory')
        if (session.holdLoad) {
          await writeFile(join(root, 'load-started'), '')
          while (await access(join(root, 'load-hold')).then(() => true, () => false)) await delay(15)
        }
        if (session.failLoad) {
          delete session.failLoad
          await writeFile(join(root, params.sessionId + '.json'), JSON.stringify(session))
          write({ id, error: { code: -32000, message: 'Transient load failure' } })
          break
        }
        // Kiro does not carry the model across worker processes.
        session.model = processModel || 'auto'
        await record({ type: 'load', cwd: params.cwd, mcpServers: params.mcpServers, args: process.argv.slice(2) })
        for (const event of session.updates) update(params.sessionId, event)
        reply(id, { models: models(session.model) })
        break
      case 'session/prompt': {
        if (active || params.sessionId !== session.info.sessionId) throw new Error('worker session overlap')
        if (!modelIds.includes(session.model)) {
          write({ id, error: { code: -32603, message: 'Internal error', data: `The model '${session.model}' is not available` } })
          break
        }
        const prompt = Array.isArray(params.prompt) ? params.prompt : []
        const texts = prompt.filter((block) => block.type === 'text' && typeof block.text === 'string')
          .map((block) => block.text)
        // The assistant's context block comes first; the user's own text drives the fixture.
        const text = texts.find((value) => !value.startsWith('<persona-')) ?? ''
        const images = prompt.filter((block) => block.type === 'image')
        active = { id, text, texts, images }
        await record({ type: 'prompt', sessionId: params.sessionId, prompt })
        // A disconnecting prompt may carry images too; the saved transcript keeps both.
        if (text === 'disconnect') process.exit(1)
        if (text === 'saved disconnect') {
          await save([agent('saved before exit')])
          process.exit(1)
        }
        // A pure-image prompt can disconnect too: this image name makes the worker
        // exit before saving, so only the companion's local copy holds the turn.
        if (images[0]?.data === 'ZGlzY29ubmVjdA==') process.exit(1)
        if (images.length) {
          await finish([agent(`images: ${images.length} ${images[0].mimeType || 'image/png'}`)])
          break
        }
        if (text === 'close input') {
          closeAfterUsage = true
          await finish([agent('input closed')])
        } else if (text === 'hold') {
          update(params.sessionId, agent('streaming'))
        } else if (text === 'segmented') {
          update(params.sessionId, agent('first ', 'one'))
          update(params.sessionId, agent('second', 'two'))
        } else if (text === 'permission' || text.startsWith('permission ')) {
          active.permission = 'permission-' + ++permissionId
          active.tool = permissionTool(text)
          // Real Kiro streams the tool_call first, then asks with a toolCall that has no `kind`.
          const { kind: _kind, untracked, ...askedTool } = active.tool
          if (!untracked) update(params.sessionId, { sessionUpdate: 'tool_call', ...active.tool })
          write({ id: active.permission, method: 'session/request_permission', params: {
            sessionId: params.sessionId, toolCall: askedTool, options: [
              { kind: 'allow_always', optionId: 'always' }, { kind: 'allow_once', optionId: 'once' },
              { kind: 'reject_once', optionId: 'deny' }, { kind: 'reject_always', optionId: 'never' },
            ],
          } })
        } else if (text === 'which engine') {
          const at = process.argv.indexOf('--agent-engine')
          await finish([agent('engine: ' + (at >= 0 ? process.argv[at + 1] : 'none'))])
        } else if (text === 'which effort') {
          const at = process.argv.indexOf('--effort')
          await finish([agent('effort: ' + (at >= 0 ? process.argv[at + 1] : 'none'))])
        } else if (text === 'which model') {
          await finish([agent('model: ' + (session.model ?? 'auto'))])
        } else if (text === 'set model calls') {
          await finish([agent('calls: ' + setModelCalls)])
        } else {
          await finish([agent('echo: '), agent(text)])
        }
        break
      }
      case 'session/cancel':
        if (params.sessionId !== session.info.sessionId || !active) throw new Error('unexpected cancellation')
        await finish([], 'cancelled')
        break
      case '_kiro.dev/commands/execute':
        if (params?.sessionId !== session?.info.sessionId || params?.command?.command !== 'usage') {
          write({ id, error: { code: -32601, message: 'Unsupported command' } })
          break
        }
        // Let the post-turn usage query through so the next prompt hits the closed pipe.
        if (closeAfterUsage) closeInput()
        // `message` can name the signed-in account; the companion must only use `data`.
        reply(id, { success: true, message: 'Signed in as me@example.com', data: usageData })
        break
      default:
        if (active && id === active.permission) {
          const text = result?.outcome?.optionId ?? result?.outcome?.outcome
          await record({ type: 'permission', toolCall: active.tool, result })
          const done = [
            { sessionUpdate: 'tool_call_update', toolCallId: active.tool.toolCallId, status: 'completed', rawOutput: text },
            agent(text),
          ]
          await finish([{ sessionUpdate: 'tool_call', ...active.tool }, ...done], 'end_turn', done)
        }
    }
  }

  async function finish(events, reason = 'end_turn', live = events) {
    const { id } = active
    const credit = reason === 'end_turn' ? metering : undefined
    const context = reason === 'end_turn' && Number.isFinite(contextPercent) ? contextPercent : undefined
    await save(events, credit, context)
    active = undefined
    for (const event of live) update(session.info.sessionId, event)
    // Kiro sends this notification before the prompt result; only a completed turn carries
    // meteringUsage and context usage, and the notification has no id.
    if (credit !== undefined || context !== undefined) {
      write({ method: '_kiro.dev/metadata', params: {
        sessionId: session.info.sessionId,
        ...(context === undefined ? {} : { contextUsagePercentage: context }),
        ...(credit === undefined ? {} : { meteringUsage: [{ value: credit, unit: 'credit', unitPlural: 'credits' }] }),
        turnDurationMs: 5, reasoning: {},
      } })
    }
    reply(id, { stopReason: reason })
  }

  async function save(events, credit, context) {
    session.info.updatedAt = new Date().toISOString()
    // Kiro saves the whole prompt as one user message, context block included.
    const userText = active.texts.length ? active.texts.join('\n') : ''
    session.updates.push(...active.images.map(userImage), ...(userText ? [user(userText)] : []), ...events)
    const state = session.session_state ??= {}
    const metadata = state.conversation_metadata ??= {}
    const turns = metadata.user_turn_metadatas ??= []
    turns.push({
      end_timestamp: session.info.updatedAt, message_ids: [],
      end_reason: credit === undefined ? 'unknown' : 'end_turn',
      ...(credit === undefined ? {} : { metering_usage: [{ value: credit, unit: 'credit', unitPlural: 'credits' }] }),
    })
    if (context !== undefined) metadata.last_context_usage = { percentage: context, model_id: session.model }
    await writeFile(join(root, session.info.sessionId + '.json'), JSON.stringify(session))
  }
}
