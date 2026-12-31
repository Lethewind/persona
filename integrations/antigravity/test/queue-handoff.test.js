import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import fs, { appendFileSync, chmodSync, cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, statSync, symlinkSync, unlinkSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { CONTEXT_NAMES } from '../../runtime-sdk/lib/compat.js'
import { AgyAcpClient } from '../lib/acp.js'
import { cleanUserText, stepsToItems, toPersonaId } from '../lib/map.js'
import { createQueuedInputs } from '../lib/queued-inputs.js'
import { buildPromptBlocks, comparablePromptText, createPromptRetries, PromptSession } from '../lib/prompt-session.js'
import { createAgyRuntime } from './fast-timing.mjs'

const FAKE_REWIND = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))

const SESSION = '22222222-3333-4444-8555-666666666666'
const SLOW = 15_000
const BACKGROUND_BUSY = { code: 'busy', data: { delivered: 'none', reason: 'background_tasks', retryable: true } }

const FAKE_ACP_SOURCE = `
import { appendFileSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }

const dir = process.argv[2]
const sessionId = '${SESSION}'
const send = (value) => process.stdout.write(\`\${JSON.stringify({ jsonrpc: '2.0', ...value })}\\n\`)
const readControl = () => {
  try { return JSON.parse(readFileSync(\`\${dir}/control.json\`, 'utf8')) } catch { return {} }
}

const configState = {
  thought_level: 'medium',
  'orchestrator.planner': 'test-model',
  'orchestrator.executor': 'test-model',
}
const allConfigOptions = ctrl => Object.entries(configState)
  .filter(([id]) => !ctrl.omitOptions?.includes(id))
  .map(([id, currentValue]) => ({ id, currentValue, options: ctrl.choices?.[id], readOnly: ctrl.readOnly?.includes(id) }))

let promptIds = []
let consumed = 0
let nextPermId = 1
const openPerms = new Set()
let cancelled = false

// What Antigravity 1.6.4 does with a message (control.real, measured): the model has it at once (taken.jsonl), its record
// some 20 to 60 ms later. Cut before that, it never gets into the record. A cut that comes when nothing runs hits the
// message of the next 10 ms the same way.
let steps = 0, writing, strayCut = 0
const record = (type, content) => appendFileSync(join(dir, 'config', 'brain', sessionId, '.system_generated', 'logs', 'transcript_full.jsonl'),
  JSON.stringify({ step_index: steps++, type, source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', content, status: 'DONE', created_at: new Date().toISOString() }) + '\\n')
const swallow = () => { if (writing) { clearTimeout(writing); writing = undefined; steps++ } }
const answerAll = stopReason => { while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason } }) }
function realPrompt(req, real) {
  const text = req.params.prompt[0].text
  appendFileSync(join(dir, 'taken.jsonl'), JSON.stringify(text) + '\\n')
  if (Date.now() - strayCut < (real.strayMs ?? 10)) { steps++; answerAll('cancelled'); return }
  if (text === real.hidden) { steps++; return }
  writing = setTimeout(() => {
    writing = undefined
    record('USER_INPUT', text)
    if (!real.hold?.includes(text)) setTimeout(() => { if (promptIds.includes(req.id)) { record('PLANNER_RESPONSE', 'Reply to ' + text); answerAll('end_turn') } }, 40)
  }, real.recordMs ?? 40)
}

setInterval(() => {
  let raw = ''
  try { raw = readFileSync(\`\${dir}/updates.jsonl\`, 'utf8') } catch { return }
  const lines = raw.split('\\n').filter(Boolean)
  for (const line of lines.slice(consumed)) {
    const { sessionId: target = sessionId, worker_pid, ...update } = JSON.parse(line)
    if (worker_pid !== undefined && worker_pid !== process.pid) continue
    if (update.exit) process.exit(0)
    if (update.end && promptIds.length > 0) {
      cancelled = false
      openPerms.clear()
      while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'end_turn' } })
    } else if (update.replyTo !== undefined) {
      const id = update.replyTo
      promptIds = promptIds.filter(pending => pending !== id)
      send(update.error ? { id, error: update.error } : { id, result: { stopReason: 'end_turn' } })
    } else if (update.raisePermission) {
      // Simulate a background command inside the already-held prompt asking the owner
      // for permission AFTER the foreground turn released (#32423 unsafe-cancel arm).
      const permId = \`perm-late-\${nextPermId++}\`
      openPerms.add(permId)
      send({
        id: permId,
        method: 'session/request_permission',
        params: {
          sessionId: target,
          toolCall: { toolCallId: \`call-\${permId}\`, title: 'run_command', rawInput: { command: 'ls' } },
          options: [
            { optionId: 'allow', name: 'Allow', kind: 'allow_once' },
            { optionId: 'reject', name: 'Reject', kind: 'reject_once' },
          ],
        },
      })
    } else if (!update.end) {
      send({ method: 'session/update', params: { sessionId: target, update } })
    }
  }
  consumed = lines.length
}, 10)

const input = createInterface({ input: process.stdin })
input.on('line', (line) => {
  const req = JSON.parse(line)
  appendFileSync(\`\${dir}/calls.jsonl\`, JSON.stringify({ ...req, worker_pid: process.pid, receiptDir: process.env.PERSONA_AGY_RECEIPT_DIR }) + '\\n')
  const ctrl = readControl()
  if (req.method === 'initialize') {
    send({ id: req.id, result: { agentCapabilities: { sessionCapabilities: { additionalDirectories: true } } } })
    return
  }
  if (req.method === 'session/new' || req.method === 'session/resume') {
    const resolvedId = req.method === 'session/resume'
      ? (req.params?.sessionId || sessionId)
      : (ctrl.nextSessionId || sessionId)
    // Stand in for the live mcp-proxy: write this worker's pid into the receipt the runtime hands us.
    if (ctrl.confirmMcp) {
      for (const server of req.params?.mcpServers || []) {
        const args = server?.args || []
        const receiptAt = args.indexOf('--receipt')
        if (receiptAt >= 0 && args[receiptAt + 1]) {
          writeFileSync(join(process.env.PERSONA_AGY_RECEIPT_DIR, args[receiptAt + 1]), ctrl.badMcp ? 'proxy_exited' : String(process.pid))
        }
      }
    }
    send({
      id: req.id,
      result: {
        sessionId: resolvedId,
        modes: { currentModeId: 'default', availableModes: [{ id: 'default', name: 'Default' }, { id: 'plan', name: 'Plan' }] },
        models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }, { modelId: 'other-model', name: 'Other Model' }] },
        configOptions: req.method === 'session/resume' && ctrl.omitOnResume ? undefined : allConfigOptions(ctrl),
      },
    })
    return
  }
  if (req.method === 'session/set_config_option') {
    if (ctrl.failOption && req.params.configId === ctrl.failOption) {
      send({ id: req.id, error: { code: -32000, message: 'Option refused before prompt' } })
      return
    }
    if (req.params?.configId && req.params.configId !== ctrl.ignoreOption) configState[req.params.configId] = req.params.value
    send({ id: req.id, result: { configOptions: allConfigOptions(ctrl) } })
    return
  }
  if (req.method === 'session/set_mode') {
    const answer = ctrl.failSetMode ? { error: { code: -32000, message: 'Setup failed before prompt' } } : { result: {} }
    const ms = Number(ctrl.setModeDelayMs || 0)
    if (ms > 0) {
      setTimeout(() => send({ id: req.id, ...answer }), ms)
      return
    }
    send({ id: req.id, ...answer })
    return
  }
  if (!req.method && req.id !== undefined) {
    if (openPerms.delete(req.id) && cancelled && openPerms.size === 0) {
      cancelled = false
      while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
    }
    return
  }
  if (req.method === 'session/cancel') {
    if (ctrl.real) {
      if (ctrl.real.endsBeforeCut && promptIds.length > 0) { record('PLANNER_RESPONSE', 'Just in time'); answerAll('end_turn') }
      if (promptIds.length === 0) strayCut = Date.now()
      swallow()
      answerAll('cancelled')
      return
    }
    cancelled = true
    if (openPerms.size === 0) {
      cancelled = false
      if (ctrl.cancelFirstOnly && promptIds.length > 0) {
        send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
      } else {
        while (promptIds.length > 0) send({ id: promptIds.shift(), result: { stopReason: 'cancelled' } })
      }
    }
    return
  }
  if (req.method === 'session/prompt') {
    promptIds.push(req.id)
    if (ctrl.real) return realPrompt(req, ctrl.real)
    if (ctrl.askPermission) {
      const permId = \`perm-\${nextPermId++}\`
      openPerms.add(permId)
      send({
        id: permId,
        method: 'session/request_permission',
        params: {
          sessionId: req.params?.sessionId || sessionId,
          toolCall: { toolCallId: \`call-\${permId}\`, title: 'run_command', rawInput: { command: 'ls' } },
          options: [
            { optionId: 'allow', name: 'Allow', kind: 'allow_once' },
            { optionId: 'reject', name: 'Reject', kind: 'reject_once' },
          ],
        },
      })
    }
    return
  }
  if (req.method && req.id !== undefined) send({ id: req.id, result: {} })
})
`

async function startFixture(t, initialControl = {}, runtimeOpts = {}, nodeFeatures = []) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-q-handoff-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const fakeScript = join(dir, 'fake-acp.mjs')
  const agyBin = join(dir, 'agy')
  const agyDir = join(dir, 'config')
  const brainLogs = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
  mkdirSync(brainLogs, { recursive: true })
  writeFileSync(join(dir, 'calls.jsonl'), '')
  writeFileSync(join(dir, 'updates.jsonl'), '')
  writeFileSync(join(dir, 'control.json'), JSON.stringify(initialControl))
  writeFileSync(fakeScript, FAKE_ACP_SOURCE)
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' '${dir}' "$@"\n`)
  chmodSync(agyBin, 0o755)

  const n = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp', ...nodeFeatures] })
  let a2aTokenRequests = 0
  n.a2aMcpToken = (id) => {
    a2aTokenRequests++
    return `agy:ticket-${id}`
  }
  const personadBin = join(dir, 'personad')
  writeFileSync(personadBin, '#!/bin/sh\nexit 0\n')
  chmodSync(personadBin, 0o755)
  const rejections = []
  const makeRuntime = () => createAgyRuntime({
    agyBin,
    agyDir,
    personadBin,
    home: dir,
    socketPath: n.path,
    exportPollMs: 50,
    log: line => {
      if (line.includes('"agy_queue_rpc_rejected"')) rejections.push(JSON.parse(line))
    },
    ...runtimeOpts,
    // identity.stateDir honors PERSONA_HOME. Default it to empty so the boundary record resolves
    // under the fixture home instead of a developer machine's real state root; a test may override
    // via runtimeOpts.env to exercise a custom state root.
    env: { ...process.env, PERSONA_HOME: '', ...(runtimeOpts.env || {}) },
  })
  let runtime = makeRuntime()
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready

  const pid = toPersonaId(SESSION)
  const calls = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const pushUpdate = (update) => {
    const rawId = update.sessionId ?? SESSION
    const request = calls().findLast(call => call.method === 'session/prompt' && call.params.sessionId === rawId)
    appendJsonLine(join(dir, 'updates.jsonl'), { worker_pid: request?.worker_pid, ...update })
  }
  const setControl = (c) => writeFileSync(join(dir, 'control.json'), JSON.stringify(c))
  const row = (id = pid) => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === id)
  const pushedItems = () => n.all('session.items').flatMap((ev) => ev?.items ?? [])
  const restart = async () => {
    const previous = n.peer
    await runtime.stop()
    await previous.done // Drain the old socket before observing the next inventory.
    const before = n.all('runtime.sessions').length
    runtime = makeRuntime()
    runtime.start()
    await until('inventory from the new companion', () => n.all('runtime.sessions').length > before && row(), SLOW)
  }
  return { rejections, dir, agyBin, agyDir, personadBin, get runtime() { return runtime }, restart, n, pid, calls, pushUpdate, setControl, row, pushedItems, a2aTokenRequests: () => a2aTokenRequests }
}

function appendJsonLine(path, value) {
  appendFileSync(path, JSON.stringify(value) + '\n')
}

function receiptPaths(fx) {
  return fx.calls().flatMap((call) => {
    if (call.method !== 'session/resume' && call.method !== 'session/new') return []
    return (call.params?.mcpServers || []).flatMap((server) => {
      const args = server?.args || []
      const at = args.indexOf('--receipt')
      return at >= 0 && args[at + 1] ? [join(call.receiptDir, args[at + 1])] : []
    })
  })
}

function removeAllReceipts(fx) {
  for (const path of receiptPaths(fx)) rmSync(path, { force: true })
}

function heldPromptExport(fx) {
  const brain = join(fx.agyDir, 'brain', SESSION)
  const log = join(brain, '.system_generated', 'logs', 'transcript_full.jsonl')
  const marker = join(brain, '.persona-turn-completion')
  let stepIndex = 0
  const step = (type, source, content, client_msg_id, media, model) => appendJsonLine(log, {
    step_index: stepIndex++, type, source, content, status: 'DONE', created_at: new Date().toISOString(),
    client_msg_id: typeof client_msg_id === 'string' ? client_msg_id : undefined, media, model,
  })
  const promptRequests = () => fx.calls().filter(call => call.method === 'session/prompt')
  writeFileSync(log, '')
  return {
    marker: () => readFileSync(marker, 'utf8').trim(),
    input: (text, id, media) => step('USER_INPUT', 'USER_EXPLICIT', text, id, media),
    reply: (text, model) => step('PLANNER_RESPONSE', 'MODEL', text, undefined, undefined, model),
    backgroundTask: (num = 1, description = 'Background work') => {
      const createdAt = new Date().toISOString()
      appendJsonLine(log, {
        step_index: stepIndex++, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: createdAt,
        tool_calls: [{ name: 'run_command', args: { CommandLine: 'sleep 60' } }],
      })
      appendJsonLine(log, {
        step_index: stepIndex++, type: 'GENERIC', source: 'SYSTEM', status: 'RUNNING', created_at: createdAt,
        content: `Created At: ${createdAt}\nTool is running as a background task with task id: ${SESSION}/task-${num}\nTask Description: ${description}`,
      })
    },
    checkpoint: () => step('CHECKPOINT', 'SYSTEM', '# Resuming from compaction'),
    prompts: () => promptRequests().map(call => call.params.prompt[0].text),
    // The last prompt as Antigravity records it: its blocks run together, a context resource under a label.
    recorded: () => promptRequests().at(-1).params.prompt.map(block => block.type === 'text' ? block.text
      : block.resource.uri.startsWith('persona-context:') ? `Content of ${block.resource.uri}:\n${block.resource.text}` : '').join(''),
    respond: (index, error) => {
      const { id, worker_pid } = promptRequests()[index]
      fx.pushUpdate({ replyTo: id, worker_pid, error })
    },
  }
}

function rejection(op, code, detail, queue_len) {
  return { event: 'agy_queue_rpc_rejected', op, code, detail, queue_len }
}

async function heldQueue(t, options, nodeFeatures = [], control = {}) {
  const fx = await startFixture(t, control, options, nodeFeatures)
  const history = heldPromptExport(fx)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  const queue = async (text, id, options) => {
    const response = await call('session.send', { assistant: true, text, client_msg_id: id, ...options })
    assert.deepEqual(response, { ok: true, queued: true })
  }
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('first prompt held by ACP', () => history.prompts().length === 1, SLOW)
  history.input('Opening turn')
  const brain = join(fx.agyDir, 'brain', SESSION)
  const journal = () => join(brain, readdirSync(brain).find(name => name.startsWith('.persona-queue-')))
  const blockWrites = () => {
    const path = journal()
    renameSync(path, path + '.saved')
    mkdirSync(path) // Force rename to fail even under a privileged test runner.
    return () => {
      rmSync(path, { recursive: true })
      renameSync(path + '.saved', path)
    }
  }
  return { fx, history, call, queue, journal, blockWrites }
}

const unsupportedOrchestrator = {
  code: 'orchestrator_override_unsupported', data: { delivered: 'none', retryable: false },
}

test('a busy Orchestrator rejects an incompatible relay before enqueue and accepts a corrected same-ID send', async t => {
  const { fx, history, call } = await heldQueue(t, {}, [], { omitOptions: ['orchestrator.executor'] })
  const path = join(fx.agyDir, 'settings.json')
  writeFileSync(path, JSON.stringify({ orchestrator: { executor: 'Test Model' } }))
  const roles = { planner: 'other-model', executor: 'other-model' }
  const probe = (args = {}) => call('launchers.orchestrator.check', { orchestrator: roles, ...args })
  const send = (orchestrator) => call('session.send', {
    assistant: true, text: 'Review', client_msg_id: 'follow-up', once_id: 'relay-one', steer: true, orchestrator,
  })
  const changes = () => fx.calls().filter(c => c.method === 'session/set_config_option' && c.params.configId.startsWith('orchestrator.'))
  const before = fx.calls().length
  assert.deepEqual(await probe({ session_id: undefined }), { ok: true, agent: 'agy', orchestrator_checked: false })
  assert.equal((await probe({ model: 'another-model' })).orchestrator_checked, false)
  assert.equal((await probe({ channel: { id: 'different', auth_mode: 'oauth' } })).orchestrator_checked, false)
  await assert.rejects(probe(), unsupportedOrchestrator)
  await assert.rejects(send(roles), unsupportedOrchestrator)
  assert.equal(fx.calls().length, before, 'no ACP call for the probe or refusal')
  assert.equal(fx.row()?.queued, undefined)
  const corrected = { planner: 'other-model', executor: 'test-model' }
  assert.equal((await probe({ orchestrator: corrected })).orchestrator_checked, true)
  const queued = { ok: true, queued: true }
  assert.deepEqual(await send(corrected), queued)
  assert.deepEqual(await send(roles), queued, 'an existing receipt takes priority over a new validation error')
  assert.deepEqual(changes(), [], 'the busy worker is unchanged until dispatch')
  history.reply('Opening reply')
  history.respond(0)
  await until('the corrected relay reaches ACP exactly once', () => history.prompts().length === 2, SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Review'])
  assert.deepEqual(changes().map(c => [c.params.configId, c.params.value]), [['orchestrator.planner', 'other-model']])
})

test('a live Orchestrator checks advertised role values and resolves native option labels', async t => {
  const { fx, call } = await heldQueue(t, {}, [], { choices: {
    'orchestrator.planner': [{ value: 'other-model', name: 'Alternate planner' }],
    'orchestrator.executor': [{ group: 'Models', options: [{ value: 'test-model', name: 'Test Model' }] }],
  } })
  const check = orchestrator => call('launchers.orchestrator.check', { orchestrator, model: 'test-model' })
  const params = { planner: 'Alternate planner', executor: 'Test Model' }
  assert.equal((await check(params)).orchestrator_checked, true)
  const incompatible = { ...params, executor: 'other-model' }
  await assert.rejects(check(incompatible), unsupportedOrchestrator)
  await assert.rejects(call('session.modes', { orchestrator: incompatible }), unsupportedOrchestrator)
  const writes = () => fx.calls().filter(c => c.method === 'session/set_config_option')
  assert.deepEqual(writes(), [], 'a failed second check must not write the first option')
  await call('session.modes', { orchestrator: params })
  assert.deepEqual(writes().map(c => c.params.value), ['other-model', 'test-model'])
})

test('a resume without configOptions leaves the probe undecided and preserves known controls on that worker', async t => {
  const { fx, call } = await heldQueue(t, {}, [], { omitOnResume: true })
  assert.ok(fx.calls().some(c => c.method === 'session/resume'))
  const params = { orchestrator: { planner: 'other-model' } }
  assert.equal((await call('launchers.orchestrator.check', params)).orchestrator_checked, false)
  await call('session.modes', params)
  const changes = fx.calls().filter(c => c.method === 'session/set_config_option')
  assert.deepEqual(changes.map(c => [c.params.configId, c.params.value]), [['orchestrator.planner', 'other-model']])
})

test('a read-only role must already match and incomplete option metadata cannot prove a conflict', async t => {
  const { fx, call } = await heldQueue(t, {}, [], {
    readOnly: ['orchestrator.executor'], choices: { 'orchestrator.planner': [{ name: 'label without an ID' }] },
  })
  const check = executor => call('launchers.orchestrator.check', { orchestrator: { planner: 'other-model', executor } })
  await assert.rejects(check('other-model'), unsupportedOrchestrator)
  await check('test-model')
  await call('session.modes', { orchestrator: { planner: 'other-model', executor: 'test-model' } })
  const changes = fx.calls().filter(c => c.method === 'session/set_config_option')
  assert.deepEqual(changes.map(c => c.params.configId), ['orchestrator.planner'])
})

test('a changed Orchestrator default after queue admission preserves the draft with a repairable reason', async t => {
  const { fx, history, call, queue } = await heldQueue(t, {}, [], { omitOptions: ['orchestrator.planner'] })
  const settings = planner => writeFileSync(join(fx.agyDir, 'settings.json'), JSON.stringify({ orchestrator: { planner } }))
  settings('test-model')
  await queue('Keep me', 'review', { orchestrator: { planner: 'test-model' } })
  settings('other-model')
  history.reply('Opening reply')
  history.respond(0)
  await until('the queue reports a role error', () => fx.runtime.idle() && fx.row()?.turn_error, SLOW)
  assert.equal(fx.row().turn_error_code, 'orchestrator_override_unsupported')
  assert.deepEqual(fx.row().queued, ['Keep me'])
  assert.deepEqual(history.prompts(), ['Opening turn'])
  settings('test-model')
  await call('session.queue.send_now')
  await until('the retained input is delivered after repair', () => history.prompts().length === 2, SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Keep me'])
})

test('a successful ACP reply that reports a different role must not send or cache the selection', async t => {
  const fx = await startFixture(t, { ignoreOption: 'orchestrator.executor' })
  await fx.n.peer.call('session.start', { cwd: fx.dir })
  const send = () => fx.n.peer.call('session.send', {
    session_id: fx.pid, client_msg_id: 'one', text: 'Review', orchestrator: { executor: 'other-model' },
  })
  const prompts = () => fx.calls().filter(c => c.method === 'session/prompt')
  await assert.rejects(send(), unsupportedOrchestrator)
  assert.equal(prompts().length, 0)
  fx.setControl({})
  await send()
  await until('the corrected role was applied once', () => prompts().length === 1, SLOW)
})

test('Orchestrator restores the first ACP role when the second write fails', async t => {
  const fx = await startFixture(t, { failOption: 'orchestrator.executor' })
  await fx.n.peer.call('session.start', { cwd: fx.dir })
  const params = { session_id: fx.pid, orchestrator: { planner: 'other-model', executor: 'other-model' } }
  await assert.rejects(fx.n.peer.call('session.modes', params), /Option refused before prompt/)
  const changes = () => fx.calls().filter(c => c.method === 'session/set_config_option')
    .map(c => [c.params.configId, c.params.value])
  assert.deepEqual(changes(), [
    ['orchestrator.planner', 'other-model'], ['orchestrator.executor', 'other-model'], ['orchestrator.planner', 'test-model'],
  ])
  fx.setControl({})
  await fx.n.peer.call('session.modes', params)
  assert.deepEqual(changes().slice(3), [['orchestrator.planner', 'other-model'], ['orchestrator.executor', 'other-model']])
})

test('only replayable journaled relays acknowledge durable admission, including after restart', async t => {
  const { fx, call, journal, blockWrites } = await heldQueue(t)
  const send = (once_id, options) => call('session.send', { assistant: true, text: 'Review', once_id, ...options })
  const durable = { ok: true, queued: true, queued_durable: true }
  assert.deepEqual(await send('relay-one'), durable)
  const [input] = JSON.parse(readFileSync(journal(), 'utf8')).inputs
  assert.equal(input.onceId, 'relay-one')
  assert.ok(input.resumeKey)
  const unblock = blockWrites()
  await assert.rejects(send('relay-two'), { code: 'queue_unavailable' })
  unblock()
  assert.deepEqual(await send('relay-three', { context: 'ephemeral' }), { ok: true, queued: true })
  assert.deepEqual(await send('relay-four', { orchestrator: { planner: 'test-model' } }), { ok: true, queued: true })
  await fx.restart()
  assert.deepEqual(await send('relay-one'), durable)
  assert.deepEqual(await send('relay-three'), { ok: true, queued: true })
  assert.deepEqual(await send('relay-four'), { ok: true, queued: true })
})

test('cold queue retains both acknowledged follow-ups and resumes them once in FIFO order', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('First follow-up', 'one')
  await queue('Second follow-up', 'two')
  await until('both queued before shutdown', () => fx.row()?.queued?.length === 2)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['First follow-up', 'Second follow-up'])
  assert.deepEqual(history.prompts(), ['Opening turn'])
  assert.deepEqual((await call('session.items')).items.filter(i => i.role === 'user').map(i => i.text), ['Opening turn'])

  await queue('First follow-up', 'one')
  await call('session.queue.send_now')
  await until('resumed first head', () => history.prompts().length === 2, SLOW)
  history.input('First follow-up')
  history.reply('First reply')
  history.respond(1)
  await until('resumed second head', () => history.prompts().length === 3, SLOW)
  history.input('Second follow-up')
  history.reply('Second reply')
  history.respond(2)
  await until('queue drained', () => fx.runtime.idle())
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  const users = (await call('session.items')).items.filter(i => i.role === 'user')
  assert.deepEqual(users.slice(1).map(i => [i.text, i.client_msg_id]), [['First follow-up', 'one'], ['Second follow-up', 'two']])
  await call('session.send', { assistant: true, text: 'First follow-up', client_msg_id: 'one' })
  assert.deepEqual(history.prompts(), ['Opening turn', 'First follow-up', 'Second follow-up'])
})

test('a rewritten native history does not inherit a receipt for identical input at the old position', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Same body', 'original')
  history.reply('Ready')
  history.respond(0)
  await until('queued input sent', () => history.prompts().length === 2, SLOW)
  history.input('Same body')
  history.reply('Done')
  history.respond(1)
  await until('settled', () => fx.runtime.idle(), SLOW)
  await fx.restart()
  const users = async () => (await call('session.items')).items.filter(item => item.role === 'user')
  assert.equal((await users()).at(-1).client_msg_id, 'original')

  // After a native rewind the same words can occupy the same input ordinal and step index.
  const path = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  const steps = readFileSync(path, 'utf8').trim().split('\n').map(JSON.parse)
  for (const step of steps.slice(2)) step.created_at = new Date(Date.parse(step.created_at) + 60_000).toISOString()
  writeFileSync(path, steps.map(step => JSON.stringify(step) + '\n').join(''))
  await fx.restart()
  const replacement = (await users()).at(-1)
  assert.equal(replacement.text, 'Same body')
  assert.equal(replacement.client_msg_id, undefined)
})

test('cold queue retains edits, equal text with distinct IDs and photo-only input, then honors interrupt', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  const image = { mime: 'image/png', data: 'aW1hZ2U=' }
  await queue('Withdraw me', 'drop')
  await queue('Same text', 'a')
  await queue('Same text', 'b')
  await queue('', 'photo', { images: [image] })
  await call('session.queue.edit', { keep: [2, 3, 1] })
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Same text', '', 'Same text'])
  await assert.rejects(call('session.send', { text: 'Withdraw me', client_msg_id: 'drop' }), { code: 'cancelled' })
  await queue('Same text', 'b')
  const edited = await call('session.queue.edit', { keep: [1, 2] })
  assert.deepEqual(edited, { queue: ['Same text', '', 'Same text'], images: [null, [image], null] })
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['', 'Same text'])
  await call('session.interrupt')
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  await assert.rejects(call('session.send', { text: 'Same text', client_msg_id: 'a' }), { code: 'cancelled' })
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

// Baseline JPEG with a quantization table, frame and scan.
const jpeg = Buffer.from('ffd8ffdb0043' + '00'.repeat(65) + 'ffc0000b' + '00'.repeat(9) +
  'ffda000a' + '00'.repeat(8) + '12ff0034ffd9', 'hex')
const photo = { mime: 'image/jpeg', data: jpeg.toString('base64') }

test('native image receipts require the time, caption and every image in order, including late files', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'queue-media-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const q = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const second = { ...photo, data: Buffer.concat([jpeg, Buffer.from('two')]).toString('base64') }
  const input = { text: 'Compare', images: [photo, second], clientMsgId: 'photos' }
  q.replace(SESSION, [], [input])
  q.dispatch(SESSION, input, 1, 10)
  const media = input.images.map(({ mime, data }) => ({ mime_type: mime, data }))
  const step = { type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: input.text, media,
    step_index: 11, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }
  const check = steps => q.reconcile(SESSION, steps, () => false)
  for (const change of [{ status: 'RUNNING' }, { created_at: new Date(0).toISOString() },
    { source: 'MODEL' }, { content: '' }, { media: [] }, { media: media.slice(1) }, { media: media.toReversed() },
    { client_msg_id: 'other' }]) {
    assert.equal(await check([{ ...step, ...change }]), undefined)
  }
  const late = [{ ...step, media: [media[0], { mime_type: photo.mime, uri: 'late.jpg' }] }]
  assert.equal(await check(late), undefined)
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'uncertain')
  writeFileSync(join(dir, 'brain', SESSION, 'late.jpg'), Buffer.from(second.data, 'base64'))
  assert.deepEqual(await check(late), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

function nativeQueue(t, text, images = [], options) {
  const dir = mkdtempSync(join(tmpdir(), 'queue-text-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const events = []
  const q = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' }, {
    ...options,
    log: line => events.push(JSON.parse(line)),
  })
  const input = { text, images, clientMsgId: 'relay' }
  q.replace(SESSION, [], [input])
  q.dispatch(SESSION, input, 1, 10)
  const step = { type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: text,
    step_index: 11, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }
  const brain = join(dir, 'brain', SESSION)
  const logs = join(brain, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  return { events, dir, brain, q, input, step, logs, check: steps => q.reconcile(SESSION, steps, () => false) }
}

// What a written message is recognised by is its text and its time (claimSteps). The texts here are made up; the first
// two differences are the ones that kept a real queue paused.
for (const [what, text, change, before = []] of [
  ['characters nobody sees', 'Check the \u200b\u200bbuild log, then report.', { content: 'Check the build log, then report.' }],
  ['a step number that was used before', 'Check the build log.', { step_index: 10 }],
  ['another place among the messages', 'Check the build log.', { step_index: 13 }, [{ content: 'Earlier', step_index: 11 }]],
]) {
  test(`a written message is found in spite of ${what}, also after a restart`, async t => {
    const { q, dir, step, check } = nativeQueue(t, text)
    const steps = [...before.map(other => ({ ...step, ...other })), { ...step, ...change }]
    const restarted = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    assert.equal(restarted.restore(SESSION).length, 1, 'an older version left it in the queue')
    assert.deepEqual(await restarted.reconcile(SESSION, steps, () => false), [])
    assert.equal(restarted.lookup(SESSION, 'relay'), 'confirmed')
    assert.deepEqual(await check(steps), [])
    assert.equal(q.clientMsgId(SESSION, steps.at(-1).step_index, steps.at(-1).content, steps.length, step.created_at), 'relay')
  })
}

// The short export leaves out the middle of a long message. The full one has all of it, sometimes a little later.
for (const [what, change, before = []] of [
  ['a step number that was used before', { step_index: 10 }],
  ['another place among the messages', { step_index: 13 }, [{ content: 'Earlier', step_index: 11 }]],
]) {
  test(`a long message is found in spite of ${what}, once the full record has it`, async t => {
    const text = `${'Check the build log. '.repeat(400)}Then report.`, omitted = Buffer.byteLength(text) - 400
    const short = { content: `${text.slice(0, 200)}<truncated ${omitted} bytes>${text.slice(-200)}`, truncated_fields: ['content'] }
    for (const [full, found] of [[text, true], [`${text.slice(0, 400)}${'x'.repeat(5)}${text.slice(405)}`, false]]) {
      const { q, logs, step, check } = nativeQueue(t, text)
      const steps = [...before.map(other => ({ ...step, ...other })), { ...step, ...change, ...short }]
      assert.equal(await check(steps), undefined, 'the short export alone does not say')
      assert.equal(q.lookup(SESSION, 'relay'), 'uncertain')
      writeFileSync(join(logs, 'transcript_full.jsonl'), JSON.stringify({ ...step, ...change, content: full }) + '\n')
      assert.equal(q.needsReconcile(SESSION, steps), true, 'the full record is looked at again')
      assert.deepEqual(await check(steps), found ? [] : undefined)
      assert.equal(q.lookup(SESSION, 'relay'), found ? 'confirmed' : 'uncertain')
      if (found) assert.equal(q.clientMsgId(SESSION, steps.at(-1).step_index, short.content, steps.length, step.created_at), 'relay')
    }
  })
}

test('a message stays unconfirmed when its text, its time or its claim is in doubt', async t => {
  const refuses = async (text, make, what) => {
    const { q, step, check } = nativeQueue(t, text)
    assert.equal(await check(make(step)), undefined, what)
    assert.equal(q.lookup(SESSION, 'relay'), 'uncertain', what)
  }
  const at = (step, ms) => new Date(Date.parse(step.created_at) + ms).toISOString()
  const shifted = { step_index: 10 }
  await refuses('Go on, please', step => [{ ...step, ...shifted, content: 'Go on please' }], 'punctuation')
  await refuses('Go on', step => [{ ...step, ...shifted, content: 'Goon' }], 'a space')
  await refuses('Go\non', step => [{ ...step, ...shifted, content: 'Goon' }], 'a line break')
  await refuses('\u200b\u200b', step => [{ ...step, content: '' }], 'nothing to see')
  await refuses('Go on', step => [{ ...step, ...shifted, created_at: at(step, 62_000) }], 'much later')
  await refuses('Go on', step => [{ ...step, content: 'Earlier' }, { ...step, step_index: 12 }, { ...step, step_index: 13 }], 'two that read the same')
})

test('messages that read the same take one step each, in the order they were written', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'queue-same-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(join(dir, 'brain', SESSION), { recursive: true })
  const q = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const inputs = ['one', 'two'].map(clientMsgId => ({ text: 'Go on', images: [], clientMsgId }))
  q.replace(SESSION, [], inputs)
  q.dispatch(SESSION, inputs[0], 1, 10)
  q.dispatch(SESSION, inputs[1], 2, 10)
  const step = { type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Go on',
    created_at: new Date(Math.floor(inputs[0].dispatch.at / 1000) * 1000).toISOString() }
  const first = { ...step, content: 'Earlier', step_index: 9 }
  assert.equal(await q.reconcile(SESSION, [first, { ...step, step_index: 10 }], () => false), undefined, 'one step for two messages')
  assert.deepEqual(await q.reconcile(SESSION, [first, { ...step, step_index: 10 }, { ...step, step_index: 11 }], () => false), [])
  assert.equal(q.clientMsgId(SESSION, 10, 'Go on', 2, step.created_at), 'one')
  assert.equal(q.clientMsgId(SESSION, 11, 'Go on', 3, step.created_at), 'two')

  const later = { text: 'Go on', images: [], clientMsgId: 'three' }
  q.replace(SESSION, [], [later])
  q.dispatch(SESSION, later, 4, 11)
  assert.equal(await q.reconcile(SESSION, [first, { ...step, step_index: 10 }, { ...step, step_index: 11 }], () => false), undefined, 'both steps are taken')
  assert.equal(q.lookup(SESSION, 'three'), 'uncertain')
})

// A message that never arrived stays in doubt when the same words arrive later: the record then proves the later one.
function lostMessage(t) {
  t.mock.timers.enable({ apis: ['Date'], now: Date.parse('2026-01-05T10:00:00.400Z') })
  const dir = mkdtempSync(join(tmpdir(), 'queue-lost-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(join(dir, 'brain', SESSION), { recursive: true })
  const open = () => createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const q = open()
  const queue = (clientMsgId, ordinal, after, text = 'Go on', images = []) => {
    const input = { text, images, clientMsgId }
    q.replace(SESSION, [], [input])
    q.dispatch(SESSION, input, ordinal, after)
    return input
  }
  const recorded = (step_index, content = 'Go on') => ({ type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content,
    step_index, created_at: new Date(Math.floor(Date.now() / 1000) * 1000).toISOString() })
  const restarted = () => { const next = open(); next.restore(SESSION); return next }
  return { dir, q, queue, recorded, restarted, pass: ms => t.mock.timers.setTime(Date.now() + ms) }
}

for (const [what, wait] of [['at once', 200], ['20 s later', 20_000], ['an hour later', 3_600_000]]) {
  test(`a lost message is not confirmed by the same words sent directly ${what}, also after a restart`, async t => {
    for (const other of ['in the place of the lost one', 'behind another message']) {
      const { q, queue, recorded, restarted, pass } = lostMessage(t)
      queue('lost', 1, 10)
      const steps = other.startsWith('in') ? [] : [recorded(11, 'Something else')]
      pass(wait)
      q.sentDirectly(SESSION, 'Go\u200b on', [])
      steps.push(recorded(12))
      for (const each of [restarted(), q]) {
        assert.equal(await each.reconcile(SESSION, steps, () => false), undefined, other)
        assert.equal(each.lookup(SESSION, 'lost'), 'uncertain', other)
      }
      t.mock.timers.reset()
    }
  })
}

test('a message that did arrive is confirmed also when the same words went out again', async t => {
  const { q, queue, recorded, pass } = lostMessage(t)
  queue('first', 1, 10)
  const steps = [recorded(10)]
  pass(20_000)
  q.sentDirectly(SESSION, 'Go on', [])
  steps.push(recorded(11))
  assert.deepEqual(await q.reconcile(SESSION, steps, () => false), [])
  assert.equal(q.clientMsgId(SESSION, 10, 'Go on', 1, steps[0].created_at), 'first')
})

test('a message lost days ago stays in doubt and holds no later one with the same words back', async t => {
  for (const place of ['its own place', 'a step number used before']) {
    const { q, queue, recorded, pass } = lostMessage(t)
    queue('lost', 1, 10)
    pass(3 * 24 * 3_600_000)
    queue('today', 1, 10)
    const step = recorded(place === 'its own place' ? 11 : 10)
    assert.equal((await q.reconcile(SESSION, [step], () => false))?.length, 1, place)
    assert.equal(q.lookup(SESSION, 'today'), 'confirmed', place)
    assert.equal(q.lookup(SESSION, 'lost'), 'uncertain', place)
    t.mock.timers.reset()
  }
})

test('a lost message is not confirmed by a later queued one, also when that one was taken off the list', async t => {
  const { q, queue, recorded, pass } = lostMessage(t)
  queue('lost', 1, 10)
  pass(5_000)
  const later = queue('later', 1, 10)
  const steps = [recorded(11)]
  assert.equal(await q.reconcile(SESSION, steps, () => false), undefined, 'one record for two messages')
  q.replace(SESSION, [later], [])
  assert.equal(await q.reconcile(SESSION, [...steps], () => false), undefined)
  assert.equal(q.lookup(SESSION, 'lost'), 'uncertain')
})

test('a lost message is not confirmed by the same words sent just before it', async t => {
  for (const [gap, late] of [[0, 0], [300, 300], [1_000, 5_000]]) {
    const { q, queue, recorded, pass } = lostMessage(t)
    q.sentDirectly(SESSION, 'Go on', [])
    pass(gap)
    queue('lost', 2, 10)
    pass(late) // when agy takes the direct one
    assert.equal(await q.reconcile(SESSION, [recorded(11)], () => false), undefined, `${gap} ms before`)
    assert.equal(q.lookup(SESSION, 'lost'), 'uncertain')
    t.mock.timers.reset()
  }
})

test('a lost message is not confirmed by the same words that wait in a long turn since before it', async t => {
  let runs = true
  for (const stillRuns of [true, false]) {
    const { q, queue, recorded, pass } = lostMessage(t)
    runs = true
    q.sentDirectly(SESSION, 'Go on', [], () => runs)
    pass(62_000)
    runs = stillRuns
    queue('later', 2, 10)
    pass(8_000)
    const steps = [recorded(11)]
    // Once the turn is over, agy has taken what had joined it.
    assert.deepEqual(await q.reconcile(SESSION, steps, () => false), stillRuns ? undefined : [])
    if (stillRuns) {
      pass(5_000)
      assert.deepEqual(await q.reconcile(SESSION, [...steps, recorded(12)], () => false), [], 'both are recorded')
    }
    t.mock.timers.reset()
  }
})

test('a message that was refused and written again is no other send of itself', async t => {
  const { q, queue, recorded, pass } = lostMessage(t)
  const input = queue('again', 1, 10)
  pass(400)
  q.dispatch(SESSION, input, 1, 10)
  assert.deepEqual(await q.reconcile(SESSION, [recorded(11)], () => false), [])
})

test('a direct message that was refused and written again counts once', async t => {
  const { q, queue, recorded, pass } = lostMessage(t)
  const direct = {}
  q.sentDirectly(SESSION, 'Go on', [], () => true, direct)
  pass(400)
  q.sentDirectly(SESSION, 'Go on', [], () => true, direct)
  const steps = [recorded(11)]
  pass(5_000)
  queue('queued', 2, 11)
  assert.deepEqual(await q.reconcile(SESSION, [...steps, recorded(12)], () => false), [])
})

test('a lost message is not confirmed by the same words that went out before a restart', async t => {
  for (const [what, before] of [
    ['directly', ({ q }) => q.sentDirectly(SESSION, 'Go\u200b on', [])],
    ['from the queue, and were then taken off the list', ({ q, queue }) => q.replace(SESSION, [queue('withdrawn', 1, 10)], [])],
  ]) {
    for (const both of [false, true]) {
      const { q, restarted, recorded, pass, ...rest } = lostMessage(t)
      const waiting = { text: 'Go on', images: [], clientMsgId: 'waiting' }
      q.replace(SESSION, [], [waiting])
      before({ q, ...rest })
      pass(200)
      const next = restarted()
      next.dispatch(SESSION, next.restore(SESSION)[0], 2, 10)
      const steps = [recorded(11), ...(both ? [recorded(12)] : [])]
      assert.deepEqual(await next.reconcile(SESSION, steps, () => false), both ? [] : undefined, what)
      assert.equal(next.lookup(SESSION, 'waiting'), both ? 'confirmed' : 'uncertain', what)
      if (both) assert.equal(next.clientMsgId(SESSION, 12, 'Go on', 2, steps[1].created_at), 'waiting', what)
      t.mock.timers.reset()
    }
  }
})

test('the same words queued all day hold no later message back and confirm no lost one', async t => {
  const { q, recorded, pass } = lostMessage(t)
  const inputs = Array.from({ length: 40 }, (_, i) => ({ text: 'Go on', images: [], clientMsgId: `m${i}` }))
  q.replace(SESSION, [], inputs)
  const steps = [recorded(9, 'Earlier')]
  for (const [i, input] of inputs.entries()) {
    pass(10 * 60_000)
    q.dispatch(SESSION, input, i + 1, 10 + i) // its record stands one place later
    if (i === 39) break // the last one is lost
    steps.push(recorded(11 + i))
    await q.reconcile(SESSION, [...steps], () => false)
    assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed', input.clientMsgId)
  }
  pass(5_000)
  q.sentDirectly(SESSION, 'Go on', [])
  await q.reconcile(SESSION, [...steps, recorded(60)], () => false)
  assert.equal(q.lookup(SESSION, 'm39'), 'uncertain')
})

test('a message queued after a restart is not confirmed by the same words sent directly just before it', async t => {
  for (const [what, gap, both] of [['lost', 200, false], ['recorded too', 200, true], ['a minute later', 62_000, false]]) {
    const { q, restarted, recorded, pass } = lostMessage(t)
    q.sentDirectly(SESSION, 'Go\u200b on', []) // nothing is queued, and no queue was ever saved
    pass(gap)
    const next = restarted(), later = { text: 'Go on', images: [], clientMsgId: 'later' }
    next.replace(SESSION, [], [later])
    next.dispatch(SESSION, later, 2, 10)
    const steps = [recorded(11), ...(both ? [recorded(12)] : [])], found = both || gap > 61_000
    assert.deepEqual(await next.reconcile(SESSION, steps, () => false), found ? [] : undefined, what)
    assert.equal(next.lookup(SESSION, 'later'), found ? 'confirmed' : 'uncertain', what)
    t.mock.timers.reset()
  }
})

test('a branch that brings a copy of another conversation\'s queue has none of its own', t => {
  const { dir, q, queue, restarted } = lostMessage(t), branch = '99999999-9999-4999-8999-999999999999'
  queue('one', 1, 10)
  cpSync(join(dir, 'brain', SESSION), join(dir, 'brain', branch), { recursive: true })
  const next = restarted(), input = { text: 'Go on here', images: [], clientMsgId: 'here' }
  assert.deepEqual([next.restore(branch), next.unavailable(branch)], [[], false])
  next.replace(branch, [], [input])
  assert.deepEqual([restarted().restore(branch), q.lookup(SESSION, 'one'), restarted().restore(SESSION).length], [[input], 'uncertain', 1])
})

test('the notes of what went out stay few and push no real receipt out', async t => {
  const { dir, q, recorded, pass } = lostMessage(t)
  const first = { text: 'Check the build', images: [], clientMsgId: 'first' }
  q.replace(SESSION, [], [first])
  q.dispatch(SESSION, first, 1, 10)
  await q.reconcile(SESSION, [recorded(11, 'Check the build')], () => false)
  for (let i = 0; i < 600; i++) { pass(10_000); q.sentDirectly(SESSION, `Go on ${i}`, []) }
  assert.equal(q.lookup(SESSION, 'first'), 'confirmed')
  const file = readdirSync(join(dir, 'brain', SESSION)).find(name => name.startsWith('.persona-queue-'))
  const { receipts, onceReceipts } = JSON.parse(readFileSync(join(dir, 'brain', SESSION, file), 'utf8'))
  assert.equal(receipts.length, 1)
  assert.ok(onceReceipts.length <= 8, `${onceReceipts.length} notes`)
})

test('a message that goes out while a delivery is being checked does not undo the check', async t => {
  const { q, queue, recorded } = lostMessage(t), steps = [recorded(9, 'Earlier')]
  queue('first', 2, 9)
  steps.push(recorded(10))
  const checking = q.reconcile(SESSION, steps, () => false)
  q.sentDirectly(SESSION, 'Something else', [])
  assert.deepEqual(await checking, [])
  assert.equal(q.lookup(SESSION, 'first'), 'confirmed')
  // It adds a note, which is nothing to check again.
  assert.equal(await q.reconcile(SESSION, steps, () => false), undefined)
  const checked = q.needsReconcile(SESSION, steps)
  q.sentDirectly(SESSION, 'Another one', [])
  assert.equal(q.needsReconcile(SESSION, steps), checked)
  assert.equal(q.state(SESSION).receipts.filter(({ onceId }) => onceId?.startsWith('sent ')).length, 3)
})

test('what joined a long turn counts until a minute after the turn ended', async t => {
  let runs = true
  // Written directly, taken 90 s later, right before the turn ended. The queued one behind it is lost.
  const { q, queue, recorded, pass } = lostMessage(t), steps = [recorded(9, 'Earlier')]
  q.sentDirectly(SESSION, 'Go on', [], () => runs)
  for (let i = 0; i < 9; i++) { pass(10_000); q.needsReconcile(SESSION, steps) }
  steps.push(recorded(11))
  runs = false
  queue('lost', 3, 11)
  assert.equal(await q.reconcile(SESSION, [...steps], () => false), undefined)
  assert.equal(q.lookup(SESSION, 'lost'), 'uncertain')
  t.mock.timers.reset()

  // One direct, one queued 40 s later, both taken at 80 s. The turn ends and the same words go out again.
  const next = lostMessage(t), all = []
  runs = true
  next.q.sentDirectly(SESSION, 'Go on', [], () => runs)
  next.pass(40_000)
  next.q.needsReconcile(SESSION, all)
  next.queue('second', 2, 10)
  next.pass(40_000)
  next.q.needsReconcile(SESSION, all)
  all.push(next.recorded(11), next.recorded(12))
  runs = false
  next.pass(5_000)
  next.queue('third', 3, 12)
  all.push(next.recorded(13))
  assert.deepEqual(await next.q.reconcile(SESSION, all, () => false), [])
  assert.deepEqual([12, 13].map((index, i) => next.q.clientMsgId(SESSION, index, 'Go on', i + 2, all[i + 1].created_at)), ['second', 'third'])
  t.mock.timers.reset()

  // The first is just within the minute, the second just after it, while the turn still runs. Only the first is taken.
  const edge = lostMessage(t)
  runs = true
  edge.q.sentDirectly(SESSION, 'Go on', [], () => runs)
  edge.pass(60_800)
  edge.queue('lost', 2, 10)
  edge.pass(2_000)
  assert.equal(await edge.q.reconcile(SESSION, [edge.recorded(11)], () => false), undefined)
  t.mock.timers.reset()

  // Taken 80 s late, and the same words again 30 s after the turn, under a step number that was used before.
  const reused = lostMessage(t), late = []
  runs = true
  reused.q.sentDirectly(SESSION, 'Go on', [], () => runs)
  for (let i = 0; i < 8; i++) { reused.pass(10_000); reused.q.needsReconcile(SESSION, late) }
  late.push(reused.recorded(11))
  runs = false
  reused.pass(30_000)
  reused.queue('again', 2, 12)
  late.push(reused.recorded(12))
  assert.deepEqual(await reused.q.reconcile(SESSION, late, () => false), [])
  assert.equal(reused.q.clientMsgId(SESSION, 12, 'Go on', 2, late[1].created_at), 'again')
})

test('messages that read the same take their steps in order also when they went out in one millisecond', async t => {
  for (const [what, prepare] of [
    ['both from the queue', ({ queue }) => { queue('one', 1, 10); queue('two', 2, 10) }],
    ['the first one directly', ({ q, queue }) => { q.sentDirectly(SESSION, 'Go on', []); queue('two', 2, 10) }],
    ['three from the queue', ({ queue }) => { queue('one', 1, 10); queue('two', 2, 10); queue('three', 3, 10) }],
    ['written by an older version', ({ queue }) => { for (const input of [queue('one', 1, 10), queue('two', 2, 10)]) delete input.dispatch.others }],
  ]) {
    const made = lostMessage(t), { q, recorded } = made
    prepare(made)
    const ids = what === 'the first one directly' ? [undefined, 'two'] : what.startsWith('three') ? ['one', 'two', 'three'] : ['one', 'two']
    const steps = ids.map((_, i) => recorded(11 + i))
    assert.equal(await q.reconcile(SESSION, steps.slice(1), () => false), undefined, `${what}: a record is missing`)
    assert.deepEqual(await q.reconcile(SESSION, steps, () => false), [], what)
    assert.deepEqual(ids.map((_, i) => q.clientMsgId(SESSION, 11 + i, 'Go on', i + 1, steps[i].created_at)), ids, what)
    t.mock.timers.reset()
  }
})

test('two sends in one millisecond before a restart still count as two', async t => {
  const { q, restarted, recorded, pass } = lostMessage(t)
  q.replace(SESSION, [], [{ text: 'Go on', images: [], clientMsgId: 'waiting' }])
  q.sentDirectly(SESSION, 'Go on', [])
  q.sentDirectly(SESSION, 'Go on', [])
  pass(200)
  const next = restarted()
  next.dispatch(SESSION, next.restore(SESSION)[0], 3, 10)
  assert.equal(await next.reconcile(SESSION, [recorded(11), recorded(12)], () => false), undefined)
  assert.equal(next.lookup(SESSION, 'waiting'), 'uncertain')
})

test('a step that confirmed one message confirms no later one with the same words, whatever its place', async t => {
  for (const [what, id, shift] of [['a relay', { onceId: 'relay' }, 0], ['a message at another place now', { clientMsgId: 'first' }, 1]]) {
    const { q, restarted, recorded } = lostMessage(t)
    const first = { text: 'Go on', images: [], ...id }, steps = [recorded(11)]
    q.replace(SESSION, [], [first])
    q.dispatch(SESSION, first, 1, 10)
    assert.deepEqual(await q.reconcile(SESSION, steps, () => false), [], what)
    const next = restarted(), later = { text: 'Go on', images: [], clientMsgId: 'later' }
    next.replace(SESSION, [], [later])
    next.dispatch(SESSION, later, 2, 11)
    const moved = [...Array(shift).fill(recorded(9, 'Earlier')), ...steps]
    assert.equal(await next.reconcile(SESSION, moved, () => false), undefined, what)
    assert.equal(next.lookup(SESSION, 'later'), 'uncertain', what)
    t.mock.timers.reset()
  }
})

test('two direct messages at the same moment do not confirm a lost one with the same words', async t => {
  const { q, queue, recorded } = lostMessage(t)
  queue('lost', 1, 10)
  q.sentDirectly(SESSION, 'Go on', [])
  q.sentDirectly(SESSION, 'Go on', [])
  assert.equal(await q.reconcile(SESSION, [recorded(11), recorded(12)], () => false), undefined)
})

test('the same words with a photo do not confirm a lost message without one, also when the record has no photo', async t => {
  for (const media of [undefined, [{ mime_type: photo.mime, data: photo.data }]]) {
    const { q, queue, recorded, pass } = lostMessage(t)
    queue('lost', 1, 10)
    pass(5_000)
    q.sentDirectly(SESSION, 'Go on', [photo])
    assert.equal(await q.reconcile(SESSION, [{ ...recorded(11), media }], () => false), undefined)
    t.mock.timers.reset()
  }
})

for (const [what, text, images] of [
  ['the same words', 'Go on', [[], []]],
  ['two photos without words', '', [[photo], [{ ...photo, data: Buffer.concat([jpeg, Buffer.from('two')]).toString('base64') }]]],
  ['the same photo without words', '', [[photo], [photo]]],
]) {
  test(`${what} written twice are both confirmed once both are recorded, however late agy takes them`, async t => {
    for (const late of [0, 90_000]) {
      const { q, queue, recorded, pass } = lostMessage(t)
      const step = (index, of) => ({ ...recorded(index, text), media: images[of].map(({ mime, data }) => ({ mime_type: mime, data })) })
      queue('one', 1, 10, text, images[0])
      pass(300)
      queue('two', 2, 10, text, images[1])
      pass(late)
      const steps = [step(11, 0), step(12, 1)]
      assert.deepEqual(await q.reconcile(SESSION, steps, () => false), [], `${late} ms later`)
      t.mock.timers.reset()
    }
  })

  test(`${what} written twice leave the lost one in doubt when only one is recorded`, async t => {
    for (const late of [0, 90_000]) {
      const { q, queue, recorded, pass } = lostMessage(t)
      queue('one', 1, 10, text, images[0])
      pass(300)
      queue('two', 2, 10, text, images[1])
      pass(late)
      const second = { ...recorded(11, text), media: images[1].map(({ mime, data }) => ({ mime_type: mime, data })) }
      await q.reconcile(SESSION, [second], () => false)
      assert.equal(q.lookup(SESSION, 'one'), 'uncertain', `${late} ms later`)
      t.mock.timers.reset()
    }
  })
}

test('a direct message with the words of a lost one leaves the lost one on the list', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Go on', 'lost')
  history.reply('Opening reply')
  history.respond(0)
  await until('the queued message is written', () => history.prompts().length === 2, SLOW)
  await fx.restart() // before agy recorded it
  await until('it stays unconfirmed', () => fx.row()?.queued_unconfirmed?.length === 1, SLOW)
  assert.equal((await call('session.send', { assistant: true, text: 'Go on', client_msg_id: 'again' })).ok, true)
  await until('the direct message is written', () => history.prompts().length === 3, SLOW)
  history.input('Go on')
  history.reply('Going on.')
  history.respond(2)
  await until('the direct message is answered', () => fx.runtime.idle() && fx.row()?.last_text === 'Going on.', SLOW)
  await new Promise(resolve => setTimeout(resolve, 300))
  assert.deepEqual([fx.row().queued, fx.row().queued_unconfirmed], [['Go on'], [0]])
})

// The node tests verify the same vectors with the real encoder. Keep the companion suite Node-only.
const jpegEchoes = JSON.parse(readFileSync(new URL('./fixtures/jpeg-echo.json', import.meta.url)))
const jpegDigest = async ({ mime, data }) => {
  const sample = jpegEchoes.find(s => s.mime === mime && s.data === data)
  return sample && createHash('sha256').update('image/jpeg\0' + sample.jpeg).digest('hex')
}

for (const { mime, data, jpeg: encoded } of jpegEchoes) {
  test(`queued ${mime} confirms only its exact JPEG transcode and pins the receipt across restart`, async t => {
    const { events, q, dir, brain, step, check } = nativeQueue(t, 'Compare', [{ mime, data }], { jpegDigest })
    const uri = '.user_uploaded/photo.jpg'
    const path = join(brain, uri)
    mkdirSync(join(brain, '.user_uploaded'))
    const other = jpegEchoes.find(s => s.mime !== mime).jpeg
    const media = [{ mime_type: 'image/jpeg', uri }]
    const native = { ...step, media }
    writeFileSync(path, Buffer.from(other, 'base64')) // Same dimensions and encoder, different pixels.
    assert.equal(await check([native]), undefined)
    assert.equal(q.hasDispatch(SESSION), true)
    assert.equal(events.at(-1).reason, 'mismatch')
    writeFileSync(path, Buffer.from(encoded, 'base64'))
    assert.equal(await check([{ ...step, media: [...media, ...media] }]), undefined)
    assert.equal(await check([{ ...step, media: [{ mime_type: 'image/jpeg', data: encoded }] }]), undefined)
    assert.deepEqual(await check([native]), [])
    assert.equal(q.hasDispatch(SESSION), false)
    const id = queue => queue.clientMsgId(SESSION, 11, step.content, 1, step.created_at, undefined, native)
    assert.equal(id(q), 'relay')
    const restarted = createQueuedInputs(dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    restarted.restore(SESSION)
    await restarted.reconcile(SESSION, [native], () => false)
    assert.equal(id(restarted), 'relay')
    writeFileSync(path, Buffer.from(other, 'base64'))
    assert.equal(id(restarted), undefined)
    await restarted.reconcile(SESSION, [native], () => false)
    assert.equal(id(restarted), undefined)
  })
}

test('a missing encoder or a file swap during encoding cannot confirm an upload', async t => {
  const [{ mime, data, jpeg: encoded }, other] = jpegEchoes
  for (const swap of [false, true]) {
    const uri = '.user_uploaded/image.jpg'
    const { q, brain, step, check } = nativeQueue(t, '', [{ mime, data }], swap ? {
      jpegDigest: async image => {
        writeFileSync(join(brain, uri), Buffer.from(other.jpeg, 'base64'))
        return jpegDigest(image)
      },
    } : {})
    mkdirSync(join(brain, '.user_uploaded'))
    writeFileSync(join(brain, uri), Buffer.from(encoded, 'base64'))
    const native = { ...step, media: [{ mime_type: 'image/jpeg', uri }] }
    assert.equal(await check([native]), undefined)
    assert.equal(q.lookup(SESSION, 'relay'), 'uncertain')
  }
})

test('compact and full exports must agree byte for byte on a transcoded upload', async t => {
  for (const explicit of [false, true]) {
    const [{ mime, data, jpeg: encoded }, other] = jpegEchoes
    const { q, brain, logs, step, check } = nativeQueue(t, 'abcdef', [{ mime, data }], { jpegDigest })
    mkdirSync(join(brain, '.user_uploaded'))
    const uri = '.user_uploaded/image.jpg'
    writeFileSync(join(brain, uri), Buffer.from(encoded, 'base64'))
    const compact = { ...step, content: 'a<truncated 4 bytes>f', truncated_fields: ['content'],
      media: [{ mime_type: 'image/jpeg', uri }], ...(explicit ? { client_msg_id: 'relay' } : {}) }
    const full = { ...step, media: [{ mime_type: 'image/jpeg', data: encoded }] }
    const log = join(logs, 'transcript_full.jsonl')
    if (!explicit) {
      writeFileSync(log, JSON.stringify({ ...step, media: [{ mime_type: 'image/jpeg', data: other.jpeg }] }) + '\n')
      assert.equal(await check([compact]), undefined)
    }
    writeFileSync(log, JSON.stringify(full) + '\n')
    assert.deepEqual(await check([compact]), [])
    for (const s of [compact, full]) {
      assert.equal(q.clientMsgId(SESSION, 11, s.content, 1, s.created_at, undefined, s), 'relay')
    }
  }
})

test('a shifted dispatch still reconciles on a live history read without marking the queued tail', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t, { exportPollMs: 60_000 })
  await queue('First', 'first')
  await queue('Later', 'later')
  await call('session.queue.send_now')
  await until('only the unsent tail is visible', () => history.prompts().length === 2 && fx.row()?.queued?.length === 1, SLOW)
  assert.deepEqual(fx.row().queued, ['Later'])
  assert.equal(fx.row().queued_unconfirmed, undefined)
  const snapshot = () => JSON.parse(readFileSync(journal(), 'utf8'))
  assert.ok(snapshot().inputs[0].dispatch)
  await call('session.queue.edit', { keep: [0], expected_queue: ['Later'], expected_unconfirmed: [] })
  await call('session.items')
  history.input('First')
  await call('session.items')
  assert.deepEqual(snapshot().inputs.map(i => i.clientMsgId), ['later'])
  assert.deepEqual(snapshot().receipts.map(r => r.clientMsgId), ['first'])
  assert.deepEqual(history.prompts(), ['Opening turn', 'First'])
})

test('queue diagnostics redact payloads and log once per dispatch and reason', async t => {
  const { events, brain, q, input, step, check } = nativeQueue(t, 'Private prompt', [photo])
  const file = join(brain, 'private.jpg')
  const candidate = { ...step, media: [{ mime_type: photo.mime, uri: 'private.jpg' }] }
  const poll = async () => {
    await check([candidate])
    await check([{ ...candidate }])
  }
  await poll()
  writeFileSync(file, 'invalid image')
  await poll()
  writeFileSync(file, Buffer.concat([jpeg, Buffer.from('different')]))
  await poll()
  unlinkSync(file)
  await poll()
  const images = { count: 1, mimes: [photo.mime] }
  assert.deepEqual(events, ['missing', 'invalid', 'mismatch', 'missing'].map(reason => ({
    event: 'agy_queue_reconcile_blocked', reason, input_images: images, step_images: images, pending_dispatches: 1,
  })))

  writeFileSync(file, jpeg)
  const journal = join(brain, readdirSync(brain).find(name => name.startsWith('.persona-queue-')))
  renameSync(journal, journal + '.saved')
  mkdirSync(journal)
  await assert.rejects(check([candidate]))
  await assert.rejects(check([candidate]))
  assert.equal(events.length, 5)
  assert.deepEqual(events.at(-1), { ...events[0], reason: 'checkpoint_error' })
  rmSync(journal, { recursive: true })
  renameSync(journal + '.saved', journal)
  assert.deepEqual(await check([candidate]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')

  const next = { text: input.text, images: [{ ...photo, mime: 'image/private/path' }] }
  q.replace(SESSION, [], [next])
  q.dispatch(SESSION, next, 1, 10)
  await poll()
  assert.deepEqual(events.at(-1), { ...events[2], input_images: { count: 1, mimes: ['unknown'] } })
  q.clear(SESSION)
  q.replace(SESSION, [], [next])
  await poll()
  assert.equal(events.length, 7)
})

test('queue diagnostics track simultaneous dispatches independently', async t => {
  const { events, q, input, step, check } = nativeQueue(t, 'First')
  const other = { text: 'Second', images: [], clientMsgId: 'second' }
  q.replace(SESSION, [input], [input, other])
  q.dispatch(SESSION, other, 2, 10)
  await check([])
  await check([])
  assert.deepEqual(events.map(e => [e.reason, e.pending_dispatches]), [['missing', 2], ['missing', 2]])
  await check([step])
  await check([step])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
  assert.equal(events.length, 2)
  await check([step, { ...step, step_index: 12 }])
  assert.deepEqual(events.at(-1), {
    event: 'agy_queue_reconcile_blocked', reason: 'mismatch', pending_dispatches: 1,
    input_images: { count: 0, mimes: [] }, step_images: { count: 0, mimes: [] },
  })
})

test('a whole-file snapshot echo confirms exactly the queued text', async t => {
  const { q, input, step, check } = nativeQueue(t, 'Review @[report.pdf]')
  const refs = '@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'
  const content = `<USER_REQUEST>\n${input.text}${refs}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>live</ADDITIONAL_METADATA>`
  assert.deepEqual(await check([{ ...step, content }]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

test('a native echo without an ID confirms delivery despite an injected compaction recovery block', async t => {
  const { q, input, step, check } = nativeQueue(t, 'Check progress on the release')
  const recovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">\nEarlier work, summarized\n</persona-context>'
  assert.equal(await check([{ ...step, content: `Check progress on the release, then stop\n\n${recovery}` }]), undefined)
  assert.equal(await check([{ ...step, content: recovery }]), undefined)
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'uncertain')
  assert.deepEqual(await check([{ ...step, content: `${input.text}\n\n${recovery}` }]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

test('a truncated compact echo confirms a long prompt only from the matching full export step', async t => {
  const text = 'Plan the trip. ' + 'Compare every option in detail. '.repeat(400)
  const { q, input, step, logs, check } = nativeQueue(t, text)
  const compact = { ...step, content: `${text.slice(0, 200)}<truncated ${Buffer.byteLength(text) - 400} bytes>${text.slice(-200)}`,
    truncated_fields: ['content'] }
  const full = join(logs, 'transcript_full.jsonl')
  writeFileSync(full, JSON.stringify({ ...step, content: text.replace('Plan the trip.', 'Plan the move, too.') }) + '\n')
  assert.equal(await check([compact]), undefined)
  writeFileSync(full, JSON.stringify({ ...step, step_index: 112, content: text }) + '\n')
  assert.equal(await check([compact]), undefined)
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'uncertain')
  writeFileSync(full, JSON.stringify({ ...step, content: text }) + '\n')
  assert.deepEqual(await check([compact]), [])
  assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
})

test('buildPromptBlocks routes ephemeral typed context to file:///.persona-snapshot and only durable context to persona-context:///typed.txt', () => {
  const snapshot = '<persona-context>\nClock: 10:01\n</persona-context>'
  const recovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">\nEarlier work\n</persona-context>'
  const skillInst = '<persona-context kind="skill-instructions">Use skill X</persona-context>'
  const fileInst = '<persona-context kind="file-instructions">Read file Y</persona-context>'
  const pinnedSkills = '<persona-context kind="pinned-shared-skills">Shared skills</persona-context>'
  const transientCtx = '<persona-context kind="context" title="Background">Transient note</persona-context>'
  const larkCtx = '<persona-context kind="lark" chat="oc_1">Connector note</persona-context>'
  const quote = '<persona-context kind="quote" title="Prev">Quoted line</persona-context>'
  const msgSource = '<persona-context kind="message-source" title="">\n{"kind":"supervision"}\n</persona-context>'
  const fileResource = text => ({ type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text } })
  const typedResource = text => ({ type: 'resource', resource: { uri: 'persona-context:///typed.txt', mimeType: 'text/plain', text } })
  const ephemeralCombined = [recovery, skillInst, fileInst, pinnedSkills, transientCtx, larkCtx, snapshot].join('\n\n')
  const durableCombined = `${quote}\n\n${snapshot}`

  // Whole-file live snapshots and ephemeral typed context (recovery, skill/file instructions, transient
  // context/connector envelopes) travel via file:///.persona-snapshot and need no extra newline.
  assert.deepEqual(buildPromptBlocks({ text: 'Check progress', context: snapshot }, []), [
    { type: 'text', text: 'Check progress' },
    fileResource(snapshot),
  ])
  assert.deepEqual(buildPromptBlocks({ text: 'Check progress', context: ephemeralCombined }, []), [
    { type: 'text', text: 'Check progress' },
    fileResource(ephemeralCombined),
  ])
  // Standalone ephemeral typed blocks stay cleanly tagged without redundant outer <persona-context> wrapping.
  assert.deepEqual(buildPromptBlocks({ text: 'Check progress', context: recovery }, []), [
    { type: 'text', text: 'Check progress' },
    fileResource(recovery),
  ])
  assert.deepEqual(buildPromptBlocks({ text: 'Check progress', context: skillInst }, []), [
    { type: 'text', text: 'Check progress' },
    fileResource(skillInst),
  ])
  // Trailing persona-context:// resources (durable quote/provenance records) get a trailing newline boundary.
  assert.deepEqual(buildPromptBlocks({ text: 'Check progress', context: durableCombined }, []), [
    { type: 'text', text: 'Check progress\n' },
    typedResource(quote),
    fileResource(snapshot),
  ])
  assert.deepEqual(buildPromptBlocks({ text: 'Already ends with newline\n', context: durableCombined }, []), [
    { type: 'text', text: 'Already ends with newline\n' },
    typedResource(quote),
    fileResource(snapshot),
  ])
  assert.deepEqual(buildPromptBlocks({ text: 'CRLF ending\r\n', context: durableCombined }, []), [
    { type: 'text', text: 'CRLF ending\r\n' },
    typedResource(quote),
    fileResource(snapshot),
  ])
  // Mixed durable + ephemeral context keeps durable records in persona-context:///typed.txt and folds
  // remaining live + ephemeral blocks into a single file:///.persona-snapshot without blank-line bloat.
  assert.deepEqual(buildPromptBlocks({
    text: 'Check progress',
    context: [snapshot, quote, recovery, msgSource, transientCtx, larkCtx].join('\n\n'),
  }, []), [
    { type: 'text', text: 'Check progress\n' },
    typedResource(quote),
    typedResource(msgSource),
    fileResource([snapshot, recovery, transientCtx, larkCtx].join('\n\n')),
  ])
  // Attribute edge cases: data-kind spoofing, Kelvin U+212A, and mismatched closing tags never enter typed.txt.
  const spoofed = [
    '<persona-context data-kind="quote">spoof</persona-context>',
    '<persona-context \u212aind="quote">kelvin</persona-context>',
    '<persona-context kind="quote">mismatch</jarvis-context>',
  ].join('\n\n')
  assert.deepEqual(buildPromptBlocks({ text: 'Check progress', context: spoofed }, []), [
    { type: 'text', text: 'Check progress' },
    fileResource(spoofed),
  ])
  assert.deepEqual(buildPromptBlocks({ text: 'No context here' }, []), [
    { type: 'text', text: 'No context here' },
  ])
  assert.deepEqual(buildPromptBlocks({ text: 'Whitespace context only', context: '   \n  ' }, []), [
    { type: 'text', text: 'Whitespace context only' },
  ])
  assert.deepEqual(buildPromptBlocks({ text: '/tmp/report.md', context: ephemeralCombined }, []), [
    fileResource(ephemeralCombined),
    { type: 'text', text: '/tmp/report.md' },
  ])
  assert.deepEqual(buildPromptBlocks({ text: '/tmp/report.md', context: durableCombined }, []), [
    typedResource(quote),
    fileResource(snapshot),
    { type: 'text', text: '/tmp/report.md' },
  ])
})

test('a native echo with a zero-separator fused trailing snapshot confirms delivery, preserves client_msg_id, and handles compaction recovery and truncation', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const recovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">\nEarlier work, summarized\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>`

  // 1. Plain fused trailing snapshot confirms and preserves clientMsgId.
  {
    const { q, input, step, check } = nativeQueue(t, 'Check progress on the release')
    const fused = wrap(`${input.text}${label}${snapshot}`)
    assert.deepEqual(await check([{ ...step, content: fused }]), [])
    assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed')
    assert.equal(q.clientMsgId(SESSION, step.step_index, cleanUserText(fused), 1, step.created_at), input.clientMsgId)
  }

  // 2. Fused trailing snapshot combined with compaction-recovery (both orders).
  for (const [name, content] of [
    ['recovery before fused snapshot', wrap(`Check progress on the release\n\n${recovery}${label}${snapshot}`)],
    ['recovery after fused snapshot', wrap(`Check progress on the release${label}${snapshot}\n\n${recovery}`)],
  ]) {
    const { q, input, step, check } = nativeQueue(t, 'Check progress on the release')
    assert.deepEqual(await check([{ ...step, content }]), [], name)
    assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed', name)
    assert.equal(q.clientMsgId(SESSION, step.step_index, cleanUserText(content), 1, step.created_at), input.clientMsgId, name)
  }

  // 3. Truncated compact export with fused trailing snapshot resolves full export and preserves clientMsgId on BOTH compact and full representations (with and without explicit step.client_msg_id).
  for (const explicitId of [false, true]) {
    const text = 'A' + 'a'.repeat(100) + 'Z'
    const { q, input, step, logs, check } = nativeQueue(t, text)
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
    const compact = {
      ...step,
      content: compactContent,
      truncated_fields: ['content'],
      ...(explicitId ? { client_msg_id: input.clientMsgId } : {}),
    }
    writeFileSync(join(logs, 'transcript_full.jsonl'), JSON.stringify({ ...step, content: fullExport }) + '\n')
    assert.deepEqual(await check([compact]), [], `explicitId=${explicitId}`)
    assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed', `explicitId=${explicitId}`)
    // Both compact and full cleaned step representations resolve the same client_msg_id.
    assert.equal(q.clientMsgId(SESSION, step.step_index, cleanUserText(compactContent), 1, step.created_at), input.clientMsgId, `compact lookup explicitId=${explicitId}`)
    assert.equal(q.clientMsgId(SESSION, step.step_index, cleanUserText(fullExport), 1, step.created_at), input.clientMsgId, `full lookup explicitId=${explicitId}`)
    // Index, timestamp, and content mismatch guards stay enforced.
    assert.equal(q.clientMsgId(SESSION, step.step_index + 1, cleanUserText(fullExport), 1, step.created_at), undefined, `wrong index explicitId=${explicitId}`)
    assert.equal(q.clientMsgId(SESSION, step.step_index, cleanUserText(fullExport), 1, new Date(0).toISOString()), undefined, `wrong created_at explicitId=${explicitId}`)
    assert.equal(q.clientMsgId(SESSION, step.step_index, text + '!', 1, step.created_at), undefined, `wrong text explicitId=${explicitId}`)

    // Persisted journal reloads dual-digest receipts cleanly, and legacy single-digest receipts stay readable.
    const brain = join(logs, '..', '..')
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    assert.ok(Array.isArray(raw.receipts[0].echo.digests) && raw.receipts[0].echo.digests.length === 1)
    const reloaded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    reloaded.restore(SESSION)
    assert.equal(reloaded.clientMsgId(SESSION, step.step_index, cleanUserText(compactContent), 1, step.created_at), input.clientMsgId)
    assert.equal(reloaded.clientMsgId(SESSION, step.step_index, cleanUserText(fullExport), 1, step.created_at), input.clientMsgId)
    delete raw.receipts[0].echo.digests
    delete raw.receipts[0].echo.textDigest
    delete raw.receipts[0].echo.paired
    writeFileSync(join(brain, queueFile), JSON.stringify(raw))
    const legacy = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    legacy.restore(SESSION)
    assert.equal(legacy.clientMsgId(SESSION, step.step_index, cleanUserText(compactContent), 1, step.created_at), input.clientMsgId)
  }

  // 4. Producer -> native export -> cleanUserText -> queue reconcile -> withoutRetriedInputs round-trip
  // for BOTH legacy fused nested snapshot resources and #32955 typed recovery + whole-file virtual editor mentions.
  for (const [variant, nativeExport] of [
    ['legacy nested snapshot resource', wrap(`Check${label}<persona-context>\nHeader\n<persona-context kind="note">inner</persona-context>\n\nSnapshot detail\n</persona-context>`)],
    ['ephemeral recovery + file snapshot producer round-trip', (() => {
      const blocks = buildPromptBlocks({ text: 'Check', context: `${recovery}\n\n<persona-context>\nHeader\n<persona-context kind="note">inner</persona-context>\n\nSnapshot detail\n</persona-context>` }, [])
      assert.equal(blocks.some(b => b.type === 'resource' && b.resource.uri === 'persona-context:///typed.txt'), false)
      return wrap(blocks.map(b => b.type !== 'resource' ? b.text
        : b.resource.uri === 'file:///.persona-snapshot' ? '@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]'
        : `Content of ${b.resource.uri}:\n${b.resource.text}`).join(''))
    })()],
    ['fused typed recovery + file snapshot', wrap(`CheckContent of persona-context:///typed.txt:\n${recovery}@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]`)],
    ['typed skill-instructions + file snapshot', wrap('Check\nContent of persona-context:///typed.txt:\n<persona-context kind="skill-instructions">Use skill X</persona-context>@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]')],
  ]) {
    const text = 'Check'
    assert.equal(cleanUserText(nativeExport), text, variant)

    const { q, input, step, check } = nativeQueue(t, text)
    assert.deepEqual(await check([{ ...step, content: nativeExport }]), [], variant)
    assert.equal(q.lookup(SESSION, input.clientMsgId), 'confirmed', variant)
    assert.equal(q.clientMsgId(SESSION, step.step_index, cleanUserText(nativeExport), 1, step.created_at), input.clientMsgId, variant)

    const baseAt = Date.parse('2026-12-15T08:00:00.000Z')
    const steps = [
      { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt).toISOString(), content: nativeExport },
      { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt + 2000).toISOString(), content: nativeExport },
    ]
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 0 })
    retries.promptRetries.set(SESSION, [{ base: 0, inputCount: 1, text, startedAt: baseAt, retriedAt: baseAt + 1000, endedAt: baseAt + 5000 }])
    assert.deepEqual(retries.withoutRetriedInputs(SESSION, steps).map(s => s.step_index), [1], variant)
  }

  // 5. Attributed quote inside USER_REQUEST (both fused and newline-preceded) stays intact, never falsely confirms shorter queued prompt, and never falsely deduplicates retries.
  for (const [variant, quoteText] of [
    ['fused', `Explain ${label}<persona-context kind="quote">keep</persona-context>`],
    ['newline-preceded', `Explain\n${label}<persona-context kind="quote">keep</persona-context>`],
    ['newline-preceded url attr', `Explain\n${label}<persona-context url="u">keep</persona-context>`],
  ]) {
    const exportedQuote = wrap(quoteText)
    assert.equal(cleanUserText(exportedQuote), quoteText, variant)

    const shorter = nativeQueue(t, 'Explain')
    assert.equal(await shorter.check([{ ...shorter.step, content: exportedQuote }]), undefined, variant)
    assert.equal(shorter.q.lookup(SESSION, shorter.input.clientMsgId), 'uncertain', variant)

    const exact = nativeQueue(t, quoteText)
    assert.deepEqual(await exact.check([{ ...exact.step, content: exportedQuote }]), [], variant)
    assert.equal(exact.q.lookup(SESSION, exact.input.clientMsgId), 'confirmed', variant)
    assert.equal(exact.q.clientMsgId(SESSION, exact.step.step_index, cleanUserText(exportedQuote), 1, exact.step.created_at), exact.input.clientMsgId, variant)

    const baseAt = Date.parse('2026-12-15T08:00:00.000Z')
    const steps = [
      { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt).toISOString(), content: wrap('Explain') },
      { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt + 2000).toISOString(), content: exportedQuote },
    ]
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 0 })
    retries.promptRetries.set(SESSION, [{ base: 0, inputCount: 1, text: 'Explain', startedAt: baseAt, retriedAt: baseAt + 1000, endedAt: baseAt + 5000 }])
    assert.deepEqual(retries.withoutRetriedInputs(SESSION, steps).map(s => s.step_index), [1, 2], variant)
  }

  // 6. Malformed <persona-view-errors> (including mixed-case inner open) preserves user prose, never falsely confirms a shorter queued prompt, and never deduplicates retries.
  for (const [labelCase, inner] of [
    ['lowercase inner', 'Explain\n<persona-view-errors>open\nKeep this user prose <persona-view-errors>second</persona-view-errors>'],
    ['mixed-case inner', 'Explain\n<persona-view-errors>open\nKeep this user prose <PERSONA-VIEW-ERRORS>second</persona-view-errors>'],
  ]) {
    const malformed = wrap(inner)
    assert.equal(cleanUserText(malformed), 'Explain\n<persona-view-errors>open\nKeep this user prose', labelCase)
    const shorter = nativeQueue(t, 'Explain')
    assert.equal(await shorter.check([{ ...shorter.step, content: malformed }]), undefined, labelCase)
    assert.equal(shorter.q.lookup(SESSION, shorter.input.clientMsgId), 'uncertain', labelCase)

    const baseAt = Date.parse('2026-12-15T08:00:00.000Z')
    const steps = [
      { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt).toISOString(), content: wrap('Explain') },
      { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt + 2000).toISOString(), content: malformed },
    ]
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 0 })
    retries.promptRetries.set(SESSION, [{ base: 0, inputCount: 1, text: 'Explain', startedAt: baseAt, retriedAt: baseAt + 1000, endedAt: baseAt + 5000 }])
    assert.deepEqual(retries.withoutRetriedInputs(SESSION, steps).map(s => s.step_index), [1, 2], labelCase)
  }

  // 6b. comparablePromptText only strips strictly balanced standalone kind="compaction-recovery" blocks,
  // preserving data-kind='compaction-recovery' quotes, quoted ">", U+212A Kelvin kind, mismatched nested tags,
  // and unclosed compaction-recovery tags across queue and retry checks.
  {
    const [canonicalCtx, legacyCtx] = CONTEXT_NAMES
    const nestedSnapshot = '<persona-context>\nHeader\n<persona-context kind="note">inner</persona-context>\n\nSnapshot detail\n</persona-context>'
    const dataKindQuote = "<persona-context kind=\"quote\" data-kind='compaction-recovery'>keep</persona-context>"
    const titleAttrQuote = `<persona-context title='x kind="compaction-recovery"'>keep</persona-context>`
    const quotedGtQuote = `<persona-context kind="quote" title='x kind="compaction-recovery" > y'>keep</persona-context>`
    const kelvinKindQuote = `<persona-context \u212Aind="compaction-recovery">keep</persona-context>`
    const nestedMismatchRecovery = `<${canonicalCtx} kind="compaction-recovery"><${canonicalCtx}>inner</${legacyCtx}></${canonicalCtx}>`
    const unclosedRecoveryWithQuote = "<persona-context kind='compaction-recovery'>open\nKeep prose <persona-context kind=\"quote\">q</persona-context>"
    const nestedRealRecovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">Summary <persona-context kind="note">inner</persona-context> end</persona-context>'

    assert.equal(comparablePromptText(wrap(`Explain\n${label}${nestedSnapshot}\n\n${nestedRealRecovery}`)), 'Explain')
    for (const [name, exported, expected] of [
      ['data-kind quote after nested snapshot', wrap(`Explain\n${label}${nestedSnapshot}\n\n${dataKindQuote}`), `Explain\n\n${dataKindQuote}`],
      ['title attr quote after nested snapshot', wrap(`Explain\n${label}${nestedSnapshot}\n\n${titleAttrQuote}`), `Explain\n\n${titleAttrQuote}`],
      ['quoted greater-than in title with embedded kind', wrap(`Explain\n${quotedGtQuote}`), `Explain\n${quotedGtQuote}`],
      ['unicode Kelvin sign kind attribute', wrap(`Explain\n${kelvinKindQuote}`), `Explain\n${kelvinKindQuote}`],
      ['nested canonical/legacy tag mismatch inside compaction-recovery', wrap(`Explain\n${nestedMismatchRecovery}`), `Explain\n${nestedMismatchRecovery}`],
      ['unclosed recovery before quote', wrap(`Explain\n\n${unclosedRecoveryWithQuote}`), `Explain\n\n${unclosedRecoveryWithQuote}`],
      ['unclosed recovery before real recovery keeps prose', wrap(`Explain\n<persona-context kind='compaction-recovery'>open\nKeep prose\n${nestedRealRecovery}`), "Explain\n<persona-context kind='compaction-recovery'>open\nKeep prose"],
    ]) {
      assert.equal(comparablePromptText(exported), expected, name)
      const shorter = nativeQueue(t, 'Explain')
      assert.equal(await shorter.check([{ ...shorter.step, content: exported }]), undefined, name)
      assert.equal(shorter.q.lookup(SESSION, shorter.input.clientMsgId), 'uncertain', name)

      const baseAt = Date.parse('2026-12-15T08:00:00.000Z')
      const steps = [
        { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt).toISOString(), content: wrap('Explain') },
        { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt + 2000).toISOString(), content: exported },
      ]
      const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 0 })
      retries.promptRetries.set(SESSION, [{ base: 0, inputCount: 1, text: 'Explain', startedAt: baseAt, retriedAt: baseAt + 1000, endedAt: baseAt + 5000 }])
      assert.deepEqual(retries.withoutRetriedInputs(SESSION, steps).map(s => s.step_index), [1, 2], name)
    }
  }

  // 7. withoutRetriedInputs and retryPrompt match retried native steps carrying fused snapshots or nested snapshot + compaction-recovery.
  {
    const baseAt = Date.parse('2026-12-15T08:00:00.000Z')
    const fused = wrap(`Retry me${label}${snapshot}`)
    const steps = [
      { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt).toISOString(), content: fused },
      { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(baseAt + 2000).toISOString(), content: fused },
    ]
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 0 })
    retries.promptRetries.set(SESSION, [{ base: 0, inputCount: 1, text: 'Retry me', startedAt: baseAt, retriedAt: baseAt + 1000, endedAt: baseAt + 5000 }])
    assert.deepEqual(retries.withoutRetriedInputs(SESSION, steps).map(s => s.step_index), [1])

    // Nested snapshot + compaction-recovery through retryPrompt() -> withoutRetriedInputs().
    const nestedSnapshot = '<persona-context>\nHeader\n<persona-context kind="note">inner</persona-context>\n\nSnapshot detail\n</persona-context>'
    const nestedWithRecovery = wrap(`Check\n${label}${nestedSnapshot}\n\n${recovery}`)
    const now = Date.now()
    const exportedSteps = [
      { step_index: 11, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(now).toISOString(), content: nestedWithRecovery },
    ]
    const retryHarness = createPromptRetries({ exported: () => exportedSteps, signInRequired: /$^/, delayMs: 0 })
    const turn = {
      userText: 'Check',
      streamingText: '',
      exportedBaseMax: 10,
      inputCount: 1,
      priorPending: [],
      liveSteps: [{ step_index: 11, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Check' }],
      startedIso: new Date(now).toISOString(),
      activeThoughtStep: null,
      pendingThought: '',
    }
    await retryHarness.retryPrompt(SESSION, turn, {
      result: { stopReason: 'end_turn' },
      cancelled: () => false,
      closeError: () => undefined,
      allowAuthRetry: false,
      send: async () => {
        exportedSteps.push({
          step_index: 12, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
          created_at: new Date(Date.now()).toISOString(), content: nestedWithRecovery,
        })
        return { result: { stopReason: 'end_turn' } }
      },
    })
    assert.deepEqual(retryHarness.withoutRetriedInputs(SESSION, exportedSteps).map(s => s.step_index), [11])

    // P2-3: retry.text must not be double-normalized in withoutRetriedInputs() (e.g. "/plan /plan task").
    const planNow = Date.now()
    const planSteps = [
      { step_index: 11, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date(planNow).toISOString(), content: wrap('/plan /plan task') },
    ]
    const planRetries = createPromptRetries({ exported: () => planSteps, signInRequired: /$^/, delayMs: 0 })
    const planTurn = {
      userText: '/plan /plan task',
      streamingText: '',
      exportedBaseMax: 10,
      inputCount: 1,
      priorPending: [],
      liveSteps: [{ step_index: 11, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '/plan /plan task' }],
      startedIso: new Date(planNow).toISOString(),
      activeThoughtStep: null,
      pendingThought: '',
    }
    await planRetries.retryPrompt(SESSION, planTurn, {
      result: { stopReason: 'end_turn' },
      cancelled: () => false,
      closeError: () => undefined,
      allowAuthRetry: false,
      send: async () => {
        planSteps.push({
          step_index: 12, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
          created_at: new Date(Date.now()).toISOString(), content: wrap('/plan /plan task'),
        })
        return { result: { stopReason: 'end_turn' } }
      },
    })
    assert.deepEqual(planRetries.withoutRetriedInputs(SESSION, planSteps).map(s => s.step_index), [11])
  }
})

test('dual-digest fullContent rejects mismatched identity, source, status, and truncation, supports late exports, legacy receipts, and digest bounds', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const text = 'A' + 'a'.repeat(100) + 'Z'
  const fullExport = wrap(`${text}${label}${snapshot}`)
  const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)

  // 1. All four P1-2 cross-message misattribution counterexamples must be rejected.
  {
    // 1a. Compact (no ID, truncated) + Full (same text, foreign client_msg_id).
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'] }
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, client_msg_id: 'not-relay' }) + '\n')
    assert.equal(await fx.check([compact]), undefined)
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
  }
  {
    // 1b. Compact (no ID, truncated) + Full (same text, source: SYSTEM).
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'] }
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, source: 'SYSTEM' }) + '\n')
    assert.equal(await fx.check([compact]), undefined)
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
  }
  {
    // 1c. Compact (no ID, truncated) + Full (same text, cancelled status in short or Cortex enum form).
    {
      const fx = nativeQueue(t, text)
      const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'] }
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, status: 'CANCELLED' }) + '\n')
      assert.equal(await fx.check([compact]), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    }
    for (const status of ['CANCELLED', 'CANCELED', 'CORTEX_STEP_STATUS_CANCELLED', 'CORTEX_STEP_STATUS_CANCELED']) {
      const fx = nativeQueue(t, text)
      const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], status }
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, status }) + '\n')
      assert.equal(await fx.check([compact]), undefined, status)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain', status)

      // Full step with explicit client_msg_id and cancelled status must not pair with a compact record via compatibleFullRecord.
      const fxFull = nativeQueue(t, text)
      writeFileSync(join(fxFull.logs, 'transcript.jsonl'), JSON.stringify({ ...fxFull.step, content: compactContent, truncated_fields: ['content'], status }) + '\n')
      const fullStep = { ...fxFull.step, content: fullExport, status, client_msg_id: fxFull.input.clientMsgId }
      assert.deepEqual(await fxFull.check([fullStep]), [], status)
      assert.equal(fxFull.q.clientMsgId(SESSION, fxFull.step.step_index, cleanUserText(compactContent), 1, fxFull.step.created_at), undefined, `${status} must not attach compact digest`)
    }
  }
  {
    // 1d. Compact (explicit ID, truncated) + Full (no ID, completely different text): confirms compact only, never attaches unrelated full text digest.
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    const unrelated = wrap(`Completely different prompt${label}${snapshot}`)
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: unrelated }) + '\n')
    assert.deepEqual(await fx.check([compact]), [])
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(unrelated), 1, fx.step.created_at), undefined)
  }

  // 2. Late full export (no ID) reusing the exact same steps array reference resolves once transcript_full.jsonl arrives.
  {
    const fx = nativeQueue(t, text)
    const steps = [{ ...fx.step, content: compactContent, truncated_fields: ['content'] }]
    assert.equal(await fx.check(steps), undefined)
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
    assert.deepEqual(await fx.check(steps), [])
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
  }

  // 3. Late full export (explicit ID): compact confirms before transcript_full.jsonl exists, later reconcile attaches validated full digest.
  for (const passFull of [false, true]) {
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    const compactSteps = [compact]
    if (passFull) writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compact) + '\n')
    assert.deepEqual(await fx.check(compactSteps), [], `passFull=${passFull}`)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)

    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
    const nextSteps = passFull ? [{ ...fx.step, content: fullExport }] : compactSteps
    assert.equal(fx.q.needsReconcile(SESSION, nextSteps), true, `needsReconcile passFull=${passFull}`)
    assert.deepEqual(await fx.check(nextSteps), [], `amend passFull=${passFull}`)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
  }

  // 4. Full arrives first, compact arrives later: attaches validated compact digest.
  {
    const fx = nativeQueue(t, text)
    const fullStep = { ...fx.step, content: fullExport }
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify(fullStep) + '\n')
    assert.deepEqual(await fx.check([fullStep]), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), undefined)

    const compactStep = { ...fx.step, content: compactContent, truncated_fields: ['content'] }
    assert.equal(fx.q.needsReconcile(SESSION, [compactStep]), true)
    assert.deepEqual(await fx.check([compactStep]), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
  }

  // 5. Legacy leaked-label receipt migration (P2-2): exact step_index + created_at + fused label migrates cleanly.
  {
    const fx = nativeQueue(t, 'Check')
    const fused = wrap(`Check${label}${snapshot}`)
    assert.deepEqual(await fx.check([{ ...fx.step, content: fused }]), [])
    const brain = join(fx.logs, '..', '..')
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, 'CheckContent of persona-context:///snapshot.txt:', fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
    writeFileSync(join(brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, 'Check', 1, fx.step.created_at), undefined)
    // Wrong step_index, wrong created_at, or non-fused rewrite must NOT migrate.
    assert.equal(await upgraded.reconcile(SESSION, [{ ...fx.step, step_index: fx.step.step_index + 1, content: fused }], () => false), undefined)
    assert.equal(await upgraded.reconcile(SESSION, [{ ...fx.step, created_at: new Date(0).toISOString(), content: fused }], () => false), undefined)
    assert.equal(await upgraded.reconcile(SESSION, [{ ...fx.step, content: wrap('Check') }], () => false), undefined)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, 'Check', 1, fx.step.created_at), undefined)

    // Exact fused step migrates cleanly and restores clientMsgId.
    const fusedSteps = [{ ...fx.step, content: fused }]
    assert.equal(upgraded.needsReconcile(SESSION, fusedSteps), true)
    assert.deepEqual(await upgraded.reconcile(SESSION, fusedSteps, () => false), [])
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, 'Check', 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(upgraded.needsReconcile(SESSION, fusedSteps), false)
  }

  // 6. Persisted echo validation rejects invalid digests, >2 extra digests, invalid textDigest, or non-boolean paired.
  for (const [labelCase, mutate] of [
    ['non-hex digest', echo => { echo.digests = ['not-a-sha256'] }],
    ['more than two extra digests', echo => { echo.digests = ['a'.repeat(64), 'b'.repeat(64), 'c'.repeat(64)] }],
    ['invalid textDigest', echo => { echo.textDigest = 'not-a-sha256' }],
    ['non-boolean paired', echo => { echo.paired = 'yes' }],
  ]) {
    const fx = nativeQueue(t, 'Check')
    assert.deepEqual(await fx.check([{ ...fx.step, content: wrap('Check') }]), [])
    const brain = join(fx.logs, '..', '..')
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    mutate(raw.receipts[0].echo)
    writeFileSync(join(brain, queueFile), JSON.stringify(raw))
    const reloaded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    reloaded.restore(SESSION)
    assert.equal(reloaded.unavailable(SESSION), true, labelCase)
  }

  // 7. Equal-length same-prefix/suffix full collision (Aaaa...Z vs Abbb...Z) must NEVER be authorized
  // across immediate, late-full, reverse completion, or pre-fix receipts lacking textDigest (P1-1).
  const collidingText = 'A' + 'b'.repeat(100) + 'Z'
  const collidingFullExport = wrap(`${collidingText}${label}${snapshot}`)
  const atomicReplace = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  {
    // 7a. Immediate confirmation with explicit ID on compact + colliding full (no ID):
    // confirms compact only, never grants clientMsgId to Abbb...Z, and later accepts genuine Aaaa...Z.
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    const compactSteps = [compact]
    atomicReplace(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: collidingFullExport }) + '\n')
    assert.deepEqual(await fx.check(compactSteps), [])
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(collidingFullExport), 1, fx.step.created_at), undefined)

    atomicReplace(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
    assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true)
    assert.deepEqual(await fx.check(compactSteps), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(collidingFullExport), 1, fx.step.created_at), undefined)
  }
  {
    // 7b. Late-full completion: compact confirms before full exists, colliding Abbb...Z arrives first (rejected),
    // then genuine Aaaa...Z arrives (accepted).
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    const compactSteps = [compact]
    assert.deepEqual(await fx.check(compactSteps), [])

    atomicReplace(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: collidingFullExport }) + '\n')
    assert.equal(await fx.check(compactSteps), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(collidingFullExport), 1, fx.step.created_at), undefined)

    atomicReplace(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
    assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true)
    assert.deepEqual(await fx.check(compactSteps), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
  }
  {
    // 7c. Reverse completion: compact confirms first, colliding full step passed directly (rejected),
    // genuine full step passed directly (accepted).
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compact) + '\n')
    assert.deepEqual(await fx.check([compact]), [])

    assert.equal(await fx.check([{ ...fx.step, content: collidingFullExport }]), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(collidingFullExport), 1, fx.step.created_at), undefined)

    assert.deepEqual(await fx.check([{ ...fx.step, content: fullExport }]), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
  }
  {
    // 7d. Older persisted receipt lacking textDigest must never blindly attach unverified full text.
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compact) + '\n')
    assert.deepEqual(await fx.check([compact]), [])
    const brain = join(fx.logs, '..', '..')
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    delete raw.receipts[0].echo.textDigest
    delete raw.receipts[0].echo.paired
    writeFileSync(join(brain, queueFile), JSON.stringify(raw))

    const reloaded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    reloaded.restore(SESSION)
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: collidingFullExport }) + '\n')
    assert.equal(await reloaded.reconcile(SESSION, [compact], () => false), undefined)
    assert.equal(await reloaded.reconcile(SESSION, [{ ...fx.step, content: collidingFullExport }], () => false), undefined)
    assert.equal(reloaded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(collidingFullExport), 1, fx.step.created_at), undefined)
  }

  // 8. Conflicting client_msg_id against receipt.clientMsgId rejects forward completion,
  // reverse completion, and legacy receipt migration (P1-2).
  {
    // 8a. Forward completion: compact later carries conflicting client_msg_id (or full carries conflicting ID).
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    assert.deepEqual(await fx.check([compact]), [])
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
    assert.equal(await fx.check([{ ...compact, client_msg_id: 'not-relay' }]), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)

    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, client_msg_id: 'not-relay' }) + '\n')
    assert.equal(await fx.check([{ ...fx.step, content: compactContent, truncated_fields: ['content'] }]), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)
  }
  {
    // 8b. Reverse completion: transcript.jsonl compact record carries conflicting client_msg_id,
    // or incoming full step carries conflicting client_msg_id.
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    assert.deepEqual(await fx.check([compact]), [])
    writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify({ ...compact, client_msg_id: 'not-relay' }) + '\n')
    assert.equal(await fx.check([{ ...fx.step, content: fullExport }]), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)

    writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compact) + '\n')
    assert.equal(await fx.check([{ ...fx.step, content: fullExport, client_msg_id: 'not-relay' }]), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)
  }
  {
    // 8c. Legacy receipt migration: fused step carrying conflicting client_msg_id must NOT migrate.
    const fx = nativeQueue(t, 'Check')
    const fused = wrap(`Check${label}${snapshot}`)
    assert.deepEqual(await fx.check([{ ...fx.step, content: fused }]), [])
    const brain = join(fx.logs, '..', '..')
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, 'CheckContent of persona-context:///snapshot.txt:', fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
    writeFileSync(join(brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    assert.equal(await upgraded.reconcile(SESSION, [{ ...fx.step, content: fused, client_msg_id: 'not-relay' }], () => false), undefined)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, 'Check', 1, fx.step.created_at), undefined)
  }

  // 9. Late export & reverse completion edge cases (P2-1).
  {
    // 9a. Compact has NO client_msg_id while full carries matching input.clientMsgId -> confirms and maps both.
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'] }
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, client_msg_id: fx.input.clientMsgId }) + '\n')
    assert.deepEqual(await fx.check([compact]), [])
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
  }
  {
    // 9b. Compact confirmed -> fullSteps read before transcript.jsonl exists (must NOT permanently cache checked)
    // -> transcript.jsonl arrives later -> needsReconcile() returns true and same fullSteps reference completes.
    const fx = nativeQueue(t, text)
    const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    assert.deepEqual(await fx.check([compact]), [])

    const fullSteps = [{ ...fx.step, content: fullExport }]
    assert.equal(fx.q.needsReconcile(SESSION, fullSteps), true)
    assert.equal(await fx.check(fullSteps), undefined)
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)

    writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compact) + '\n')
    assert.equal(fx.q.needsReconcile(SESSION, fullSteps), true)
    assert.deepEqual(await fx.check(fullSteps), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(fx.q.needsReconcile(SESSION, fullSteps), false)
  }
  {
    // 9c. Compact lacks truncated_fields metadata (only <truncated N bytes> marker): does not permanently
    // cache checked while transcript_full.jsonl is absent, and completes once full arrives (with/without ID).
    for (const explicitId of [false, true]) {
      const fx = nativeQueue(t, text)
      const compactNoMeta = {
        ...fx.step,
        content: compactContent,
        ...(explicitId ? { client_msg_id: fx.input.clientMsgId } : {}),
      }
      const compactSteps = [compactNoMeta]
      if (explicitId) {
        assert.deepEqual(await fx.check(compactSteps), [], 'explicit confirm without truncated_fields')
        assert.equal(await fx.check(compactSteps), undefined, 'still pending before full arrives')
      } else {
        assert.equal(await fx.check(compactSteps), undefined, 'no-id uncertain before full arrives')
      }
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true, `needsReconcile explicitId=${explicitId}`)
      assert.deepEqual(await fx.check(compactSteps), [], `reconcile explicitId=${explicitId}`)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
    }
  }

  // 10. Combined legacy HEAD^ receipt migration scenarios (P2-2).
  {
    // 10a. Fused snapshot followed by <truncated 123 bytes>/compact (HEAD^ kept /compact after <truncated>).
    const fx = nativeQueue(t, 'Check progress')
    const fusedTruncCompact = wrap(`Check progress${label}${snapshot}<truncated 123 bytes>/compact`)
    assert.equal(cleanUserText(fusedTruncCompact), 'Check progress\n\n<truncated 123 bytes>')
    assert.deepEqual(await fx.check([{ ...fx.step, content: wrap('Check progress') }]), [])
    const brain = join(fx.logs, '..', '..')
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    const headParentText = 'Check progressContent of persona-context:///snapshot.txt:\n<truncated 123 bytes>/compact'
    const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, headParentText, fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
    writeFileSync(join(brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    const steps = [{ ...fx.step, content: fusedTruncCompact, truncated_fields: ['content'] }]
    assert.equal(upgraded.needsReconcile(SESSION, steps), true)
    assert.deepEqual(await upgraded.reconcile(SESSION, steps, () => false), [])
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fusedTruncCompact), 1, fx.step.created_at), fx.input.clientMsgId)
  }
  {
    // 10b. Legacy compact receipt (no textDigest) migrates first (digests now has 1 entry, paired still false),
    // then late full arrives later: needsReconcile() must NOT infer completion from digests.length and must
    // still attach the authorized full digest. Current-version receipts (with textDigest) attach via textDigest.
    {
      const fx = nativeQueue(t, text)
      assert.deepEqual(await fx.check([{ ...fx.step, content: fullExport }]), [])
      const brain = join(fx.logs, '..', '..')
      const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
      const raw = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
      const headParentCompact = `A<truncated 100 bytes>ZContent of persona-context:///snapshot.txt:`
      const legacyCompactDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, headParentCompact, fx.step.created_at])).digest('hex')
      raw.receipts[0].echo = { ordinal: 1, digest: legacyCompactDigest }
      writeFileSync(join(brain, queueFile), JSON.stringify(raw))

      const upgraded = createQueuedInputs(join(brain, '..', '..'), { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      upgraded.restore(SESSION)
      const compactSteps = [{ ...fx.step, content: compactContent, truncated_fields: ['content'] }]
      // Phase 1: pre-fix compact migrates before transcript_full.jsonl exists (digests now has 1 entry).
      assert.deepEqual(await upgraded.reconcile(SESSION, compactSteps, () => false), [], 'phase1 legacy')
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), fx.input.clientMsgId)

      // Phase 2: late full arrives with matching explicit client_msg_id on legacy receipt.
      atomicReplace(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, client_msg_id: fx.input.clientMsgId }) + '\n')
      assert.equal(upgraded.needsReconcile(SESSION, compactSteps), true, 'phase2 needsReconcile legacy')
      assert.deepEqual(await upgraded.reconcile(SESSION, compactSteps, () => false), [], 'phase2 reconcile legacy')
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
      assert.equal(upgraded.needsReconcile(SESSION, compactSteps), false, 'settled legacy')
    }
    {
      const fx = nativeQueue(t, text)
      const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
      const compactSteps = [compact]
      assert.deepEqual(await fx.check(compactSteps), [])
      // Phase 2: late un-IDd full arrives on current-version receipt (authorized via textDigest).
      atomicReplace(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true, 'phase2 needsReconcile current')
      assert.deepEqual(await fx.check(compactSteps), [], 'phase2 reconcile current')
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), false, 'settled current')
    }
  }
})

test('un-IDd truncated previews never fall back, media digests gate pairing, companion-versioned cache recovers without repolling, and HEAD^ nested snapshots migrate', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }

  // 1. P1-1: Un-IDd truncated compact step must NEVER fall back to compact preview when full is missing,
  // carries a conflicting client_msg_id, or reveals hidden user prose; literal user <truncated N bytes> still confirms.
  {
    const leakedMiddle = '</persona-context>\n\nWhy did this leak?\nContent of persona-context:///snapshot.txt:\n<persona-context>'
    const omitted = Buffer.byteLength(leakedMiddle, 'utf8')
    const compactHidden = wrap(`Check${label}<persona-context>abc<truncated ${omitted} bytes>xyz</persona-context>`)
    const fullLeaked = wrap(`Check${label}<persona-context>abc${leakedMiddle}xyz</persona-context>`)
    assert.equal(cleanUserText(compactHidden), 'Check')
    assert.equal(cleanUserText(fullLeaked), 'CheckContent of persona-context:///snapshot.txt:\nWhy did this leak?')

    // 1a. truncated_fields: ['content'] + missing full -> stays uncertain.
    {
      const fx = nativeQueue(t, 'Check')
      assert.equal(await fx.check([{ ...fx.step, content: compactHidden, truncated_fields: ['content'] }]), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    }
    // 1b. truncated_fields: ['content'] + conflicting client_msg_id on full -> stays uncertain.
    {
      const fx = nativeQueue(t, 'Check')
      const fullForeign = wrap(`Check${label}<persona-context>abc${'x'.repeat(omitted)}xyz</persona-context>`)
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullForeign, client_msg_id: 'not-relay' }) + '\n')
      assert.equal(await fx.check([{ ...fx.step, content: compactHidden, truncated_fields: ['content'] }]), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    }
    // 1c. truncated_fields: ['content'] + leaked user text in full -> stays uncertain.
    {
      const fx = nativeQueue(t, 'Check')
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullLeaked }) + '\n')
      assert.equal(await fx.check([{ ...fx.step, content: compactHidden, truncated_fields: ['content'] }]), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    }
    // 1d. No truncated_fields, but <truncated> marker was stripped inside snapshot -> stays uncertain without full.
    {
      const fx = nativeQueue(t, 'Check')
      assert.equal(await fx.check([{ ...fx.step, content: compactHidden }]), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    }
    // 1e. Literal user prompt containing <truncated 100 bytes> (no truncated_fields) confirms cleanly without full
    // and with matching full, but stays uncertain if full carries a conflicting client_msg_id.
    {
      const literal = 'Check <truncated 100 bytes> literal'
      const fx1 = nativeQueue(t, literal)
      assert.deepEqual(await fx1.check([{ ...fx1.step, content: wrap(literal) }]), [])
      assert.equal(fx1.q.lookup(SESSION, fx1.input.clientMsgId), 'confirmed')

      const fx2 = nativeQueue(t, literal)
      writeFileSync(join(fx2.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx2.step, content: wrap(literal), client_msg_id: 'not-relay' }) + '\n')
      assert.equal(await fx2.check([{ ...fx2.step, content: wrap(literal) }]), undefined)
      assert.equal(fx2.q.lookup(SESSION, fx2.input.clientMsgId), 'uncertain')
    }
  }

  // 2. P1-4: Compact and full media bytes/digests must match across immediate, late-full, reverse completion, and restart.
  {
    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
    const jpeg2 = Buffer.concat([jpeg, Buffer.from('second-image-bytes')])
    const photo2 = { mime: 'image/jpeg', data: jpeg2.toString('base64') }
    const setupPhotos = (brain) => {
      const p1 = join(brain, 'img1.jpg')
      const p2 = join(brain, 'img2.jpg')
      writeFileSync(p1, jpeg)
      writeFileSync(p2, jpeg2)
      return {
        m1: [{ mime_type: photo.mime, uri: pathToFileURL(p1).href }],
        m2: [{ mime_type: photo2.mime, uri: pathToFileURL(p2).href }],
      }
    }

    // 2a. Immediate no-ID compact (img1) + full (img2) -> stays uncertain (no confirm, no paired).
    {
      const fx = nativeQueue(t, text, [photo])
      const { m1, m2 } = setupPhotos(fx.brain)
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, media: m2 }) + '\n')
      assert.equal(await fx.check([{ ...fx.step, content: compactContent, truncated_fields: ['content'], media: m1 }]), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
    }

    // 2b. Explicit-ID compact (img1) + immediate wrong-image full (img2) -> confirms compact ONLY, rejects full binding across restart,
    // then binds cleanly once full carries img1 (and never binds without passing a verified step).
    {
      const fx = nativeQueue(t, text, [photo])
      const { m1, m2 } = setupPhotos(fx.brain)
      const compactStep = { ...fx.step, content: compactContent, truncated_fields: ['content'], media: m1, client_msg_id: fx.input.clientMsgId }
      const fullStepM1 = { ...fx.step, content: fullExport, media: m1 }
      const fullStepM2 = { ...fx.step, content: fullExport, media: m2 }
      atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify(fullStepM2) + '\n')
      assert.deepEqual(await fx.check([compactStep]), [])
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at, undefined, compactStep), fx.input.clientMsgId)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(compactContent), 1, fx.step.created_at), undefined)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at, undefined, fullStepM2), undefined)

      // Reload across restart: persisted mediaDigests still rejects wrong-image full (even if full had matching explicit ID).
      const reloaded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      reloaded.restore(SESSION)
      const compactSteps = [compactStep]
      assert.equal(await reloaded.reconcile(SESSION, compactSteps, () => false), undefined)
      assert.equal(reloaded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at, undefined, fullStepM2), undefined)

      // Fix transcript_full.jsonl to img1 -> same compactSteps reference now binds cleanly and persists across restart.
      atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify(fullStepM1) + '\n')
      assert.equal(reloaded.needsReconcile(SESSION, compactSteps), true)
      assert.deepEqual(await reloaded.reconcile(SESSION, compactSteps, () => false), [])
      assert.equal(reloaded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at, undefined, fullStepM1), fx.input.clientMsgId)

      const reloaded2 = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      reloaded2.restore(SESSION)
      const freshFull = { ...fx.step, content: fullExport, media: m1 }
      assert.equal(reloaded2.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at, undefined, freshFull), undefined)
      assert.equal(reloaded2.needsReconcile(SESSION, [freshFull]), true)
      assert.equal(await reloaded2.reconcile(SESSION, [freshFull], () => false), undefined)
      assert.equal(reloaded2.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at, undefined, freshFull), fx.input.clientMsgId)
      assert.equal(reloaded2.needsReconcile(SESSION, [freshFull]), false)
    }

    // 2c. Reverse completion: compact (img1) confirmed -> inspecting full (img2) must NOT bind.
    {
      const fx = nativeQueue(t, text, [photo])
      const { m1, m2 } = setupPhotos(fx.brain)
      const compactStep = { ...fx.step, content: compactContent, truncated_fields: ['content'], media: m1, client_msg_id: fx.input.clientMsgId }
      assert.deepEqual(await fx.check([compactStep]), [])
      writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compactStep) + '\n')
      assert.equal(await fx.check([{ ...fx.step, content: fullExport, media: m2 }]), undefined)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)
    }

    // 2d. Persisted mediaDigests validation rejects malformed hex, >16 digests, and non-arrays.
    for (const [labelCase, mutate] of [
      ['invalid mediaDigests hex', echo => { echo.mediaDigests = ['not-hex'] }],
      ['too many mediaDigests', echo => { echo.mediaDigests = Array.from({ length: 17 }, () => 'a'.repeat(64)) }],
      ['non-array mediaDigests', echo => { echo.mediaDigests = 'a'.repeat(64) }],
    ]) {
      const fx = nativeQueue(t, text, [photo])
      const { m1 } = setupPhotos(fx.brain)
      atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, media: m1 }) + '\n')
      assert.deepEqual(await fx.check([{ ...fx.step, content: compactContent, truncated_fields: ['content'], media: m1 }]), [])
      const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
      const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      mutate(raw.receipts[0].echo)
      writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))
      const reloaded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      reloaded.restore(SESSION)
      assert.equal(reloaded.unavailable(SESSION), true, labelCase)
    }
  }

  // 3. P2-1: Companion-version-aware checked cache recovers on SAME steps array when companion file changes,
  // and avoids repeated polling while companion file is unchanged.
  {
    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const wrongFullExport = wrap(`${'A' + 'b'.repeat(100) + 'Z'}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)

    // 3a. Conflicting compact ID in transcript.jsonl corrected later on SAME fullSteps reference -> recovers relay.
    {
      const fx = nativeQueue(t, text)
      const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
      assert.deepEqual(await fx.check([compact]), [])

      atomicWrite(join(fx.logs, 'transcript.jsonl'), JSON.stringify({ ...compact, client_msg_id: 'not-relay' }) + '\n')
      const fullSteps = [{ ...fx.step, content: fullExport }]
      assert.equal(fx.q.needsReconcile(SESSION, fullSteps), true)
      assert.equal(await fx.check(fullSteps), undefined)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), undefined)
      // Unchanged companion file -> cached (0 repeated opens).
      assert.equal(fx.q.needsReconcile(SESSION, fullSteps), false)

      // Fix transcript.jsonl atomically -> SAME fullSteps reference immediately re-reconciles and recovers relay.
      atomicWrite(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compact) + '\n')
      assert.equal(fx.q.needsReconcile(SESSION, fullSteps), true)
      assert.deepEqual(await fx.check(fullSteps), [])
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
      assert.equal(fx.q.needsReconcile(SESSION, fullSteps), false)
    }

    // 3b. Wrong equal-length full corrected later on SAME compactSteps reference -> confirms relay.
    {
      const fx = nativeQueue(t, text)
      const compactSteps = [{ ...fx.step, content: compactContent, truncated_fields: ['content'] }]
      atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: wrongFullExport }) + '\n')
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true)
      assert.equal(await fx.check(compactSteps), undefined)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain')
      // Unchanged transcript_full.jsonl -> cached (0 repeated opens).
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), false)

      // Fix transcript_full.jsonl atomically -> SAME compactSteps reference immediately confirms relay.
      atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport }) + '\n')
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true)
      assert.deepEqual(await fx.check(compactSteps), [])
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullExport), 1, fx.step.created_at), fx.input.clientMsgId)
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), false)
    }

    // 3c. Legacy receipt without textDigest + permanent un-IDd full mismatch over 10 consecutive polls:
    // needsReconcile() stays false on polls 2..10 (no infinite repolling).
    {
      const fx = nativeQueue(t, text)
      const compact = { ...fx.step, content: compactContent, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
      assert.deepEqual(await fx.check([compact]), [])
      const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
      const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      delete raw.receipts[0].echo.textDigest
      delete raw.receipts[0].echo.paired
      writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

      atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: wrongFullExport }) + '\n')
      const reloaded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      reloaded.restore(SESSION)
      const compactSteps = [{ ...fx.step, content: compactContent, truncated_fields: ['content'] }]
      assert.equal(reloaded.needsReconcile(SESSION, compactSteps), true)
      assert.equal(await reloaded.reconcile(SESSION, compactSteps, () => false), undefined)
      for (let poll = 2; poll <= 10; poll++) {
        assert.equal(reloaded.needsReconcile(SESSION, compactSteps), false, `poll ${poll} must reuse companion-versioned cache`)
      }
    }
  }

  // 4. P2-2: Faithful HEAD^ migration for nested snapshot with blank line.
  {
    const fx = nativeQueue(t, 'Check')
    const nestedRaw = wrap(`Check\n${label}<persona-context>\n<persona-context>foo</persona-context>\n\nSnapshot detail\n</persona-context>`)
    assert.equal(cleanUserText(nestedRaw), 'Check')
    assert.equal(cleanUserText(nestedRaw, { legacyCompat: true }), 'Check\n\nSnapshot detail\n</persona-context>')
    assert.deepEqual(await fx.check([{ ...fx.step, content: wrap('Check') }]), [])
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, 'Check\n\nSnapshot detail\n</persona-context>', fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
    writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    const steps = [{ ...fx.step, content: nestedRaw }]
    assert.equal(upgraded.needsReconcile(SESSION, steps), true)
    assert.deepEqual(await upgraded.reconcile(SESSION, steps, () => false), [])
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, 'Check', 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(upgraded.needsReconcile(SESSION, steps), false)
  }
})

test('hidden comparablePromptText truncation, step-level mediaDigests binding, current-version legacy guard, and HEAD^ title="a/>b" migration', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }

  // 1. P1-1: Truncation markers hidden inside compaction-recovery or <attached_images> (stripped by
  // comparablePromptText, not cleanUserText) must stay uncertain without a matching full step, while
  // literal user <truncated N bytes> present in input.text still confirms.
  {
    const recoveryHidden = 'Check\n<persona-context kind="compaction-recovery">abc<truncated 83 bytes>xyz</persona-context>'
    const attachedHidden = 'Check\n<attached_images>abc<truncated 56 bytes>xyz</attached_images>'
    for (const [name, content] of [['compaction-recovery', recoveryHidden], ['attached_images', attachedHidden]]) {
      const fx = nativeQueue(t, 'Check')
      assert.equal(await fx.check([{ ...fx.step, content }]), undefined, name)
      assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'uncertain', name)
    }
    const literal = 'Explain <truncated 100 bytes> verbatim'
    const fxLit = nativeQueue(t, literal)
    assert.deepEqual(await fxLit.check([{ ...fxLit.step, content: wrap(literal) }]), [])
    assert.equal(fxLit.q.lookup(SESSION, fxLit.input.clientMsgId), 'confirmed')
  }

  // 2. P1-2: Same cleaned text digest must never bypass mediaDigests verification in clientMsgId() / stepsToItems().
  {
    const omitted = Buffer.byteLength('Expanded snapshot payload', 'utf8')
    const compactSnap = wrap(`Check${label}<persona-context>abc<truncated ${omitted} bytes>xyz</persona-context>`)
    const fullSnap = wrap(`Check${label}<persona-context>abcExpanded snapshot payloadxyz</persona-context>`)
    assert.equal(cleanUserText(compactSnap), 'Check')
    assert.equal(cleanUserText(fullSnap), 'Check')
    const jpeg2 = Buffer.concat([jpeg, Buffer.from('different-image-payload')])
    const fx = nativeQueue(t, 'Check', [photo])
    const p1 = join(fx.brain, 'img1.jpg')
    const p2 = join(fx.brain, 'img2.jpg')
    const pMissing = join(fx.brain, 'does-not-exist.jpg')
    writeFileSync(p1, jpeg)
    writeFileSync(p2, jpeg2)
    const m1 = [{ mime_type: photo.mime, uri: pathToFileURL(p1).href }]
    const m2 = [{ mime_type: photo.mime, uri: pathToFileURL(p2).href }]
    const mMissing = [{ mime_type: photo.mime, uri: pathToFileURL(pMissing).href }]

    // Confirm compact (img1, explicit relay) with mismatched full (img2) on disk.
    const compactStep = { ...fx.step, content: compactSnap, truncated_fields: ['content'], media: m1, client_msg_id: fx.input.clientMsgId }
    atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullSnap, media: m2 }) + '\n')
    assert.deepEqual(await fx.check([compactStep]), [])
    assert.equal(fx.q.lookup(SESSION, fx.input.clientMsgId), 'confirmed')

    // After restart: un-IDd full carrying img2 has the EXACT same cleaned text ("Check") and digest,
    // yet clientMsgId() and stepsToItems() MUST return undefined.
    const changed = []
    const reloaded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' }, {
      onMediaChanged: id => changed.push(id),
    })
    reloaded.restore(SESSION)
    const msgIdFor = (index, text, ordinal, createdAt, step) =>
      reloaded.clientMsgId(SESSION, index, text, ordinal, createdAt, undefined, step)

    const fullImg2Step = { ...fx.step, content: fullSnap, media: m2 }
    assert.equal(stepsToItems([fullImg2Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg2Step]), true)
    assert.equal(await reloaded.reconcile(SESSION, [fullImg2Step], () => false), undefined)
    assert.equal(stepsToItems([fullImg2Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg2Step]), false)
    assert.deepEqual(changed, [])

    // Matching img1 full step: unverified -> needsReconcile -> verify + onMediaChanged -> binds relay, 0 repoll.
    const fullImg1Step = { ...fx.step, content: fullSnap, media: m1 }
    assert.equal(stepsToItems([fullImg1Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg1Step]), true)
    assert.equal(await reloaded.reconcile(SESSION, [fullImg1Step], () => false), undefined)
    assert.deepEqual(changed, [SESSION])
    assert.equal(stepsToItems([fullImg1Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, fx.input.clientMsgId)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg1Step]), false)

    // Replacing img1 on disk with img2 bytes immediately stops returning relay.
    atomicWrite(p1, jpeg2)
    assert.equal(stepsToItems([fullImg1Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg1Step]), true)
    assert.equal(changed.length, 2)
    assert.equal(await reloaded.reconcile(SESSION, [fullImg1Step], () => false), undefined)
    assert.equal(stepsToItems([fullImg1Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg1Step]), false)

    // Restoring img1 bytes recovers relay cleanly, then deleting img1 immediately revokes relay.
    atomicWrite(p1, jpeg)
    assert.equal(reloaded.needsReconcile(SESSION, [fullImg1Step]), true)
    assert.equal(await reloaded.reconcile(SESSION, [fullImg1Step], () => false), undefined)
    assert.equal(stepsToItems([fullImg1Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, fx.input.clientMsgId)
    rmSync(p1)
    assert.equal(stepsToItems([fullImg1Step], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)

    // Pointing to a nonexistent file never binds relay and settles without infinite repolling.
    const fullMissingStep = { ...fx.step, content: fullSnap, media: mMissing }
    assert.equal(reloaded.needsReconcile(SESSION, [fullMissingStep]), true)
    assert.equal(await reloaded.reconcile(SESSION, [fullMissingStep], () => false), undefined)
    assert.equal(stepsToItems([fullMissingStep], { clientMsgIdFor: msgIdFor }).items[0].client_msg_id, undefined)
    assert.equal(reloaded.needsReconcile(SESSION, [fullMissingStep]), false)

    // Current-version text-only receipt (with textDigest, no mediaDigests) must never bind an image-carrying step.
    const fxText = nativeQueue(t, 'Check')
    assert.deepEqual(await fxText.check([{ ...fxText.step, content: wrap('Check') }]), [])
    assert.equal(fxText.q.clientMsgId(SESSION, fxText.step.step_index, 'Check', 1, fxText.step.created_at, undefined, { ...fxText.step, content: wrap('Check') }), fxText.input.clientMsgId)
    assert.equal(fxText.q.clientMsgId(SESSION, fxText.step.step_index, 'Check', 1, fxText.step.created_at, undefined, { ...fxText.step, content: wrap('Check'), media: m2 }), undefined)
  }

  // 3. P1-3: Current-version receipts (with textDigest) must NEVER enter legacyDigestIfMatched().
  {
    const omittedText = `</persona-context>\n${label}<persona-context kind="quote">`
    const omitted = Buffer.byteLength(omittedText, 'utf8')
    assert.equal(omitted, 93)
    const compactQuoteLeak = wrap(`Check\n${label}<persona-context>a<truncated ${omitted} bytes>KEEP</persona-context>`)
    const fullQuoteLeak = wrap(`Check\n${label}<persona-context>a${omittedText}KEEP</persona-context>`)
    assert.equal(cleanUserText(compactQuoteLeak), 'Check')
    assert.notEqual(cleanUserText(fullQuoteLeak), 'Check')
    assert.equal(cleanUserText(fullQuoteLeak, { legacyCompat: true }), 'Check')

    const fx = nativeQueue(t, 'Check')
    const compactStep = { ...fx.step, content: compactQuoteLeak, truncated_fields: ['content'], client_msg_id: fx.input.clientMsgId }
    atomicWrite(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compactStep) + '\n')
    atomicWrite(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullQuoteLeak }) + '\n')
    assert.deepEqual(await fx.check([compactStep]), [])
    assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullQuoteLeak), 1, fx.step.created_at), undefined)

    // Across restart, reverse-reconciling the full step must NOT enter legacyDigestIfMatched, set paired, or bind relay.
    const reloaded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    reloaded.restore(SESSION)
    assert.equal(await reloaded.reconcile(SESSION, [{ ...fx.step, content: fullQuoteLeak }], () => false), undefined)
    assert.equal(reloaded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullQuoteLeak), 1, fx.step.created_at), undefined)
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const saved = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    assert.equal(saved.receipts[0].echo.paired, undefined)
  }

  // 4. P2-2: Faithful HEAD^ migration for quoted attribute containing "/>" followed by bare context block.
  {
    const rawQuote = 'Check\n<persona-context kind="quote" title="a/>b">keep <persona-context>literal</persona-context></persona-context>'
    const headParentCleaned = 'Check\n<persona-context kind="quote" title="a/>b">keep </persona-context>'
    assert.equal(cleanUserText(rawQuote), rawQuote)
    assert.equal(cleanUserText(rawQuote, { legacyCompat: true }), headParentCleaned)

    const fx = nativeQueue(t, rawQuote)
    assert.deepEqual(await fx.check([{ ...fx.step, content: rawQuote }]), [])
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, headParentCleaned, fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
    writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    const steps = [{ ...fx.step, content: rawQuote }]
    assert.equal(upgraded.needsReconcile(SESSION, steps), true)
    assert.deepEqual(await upgraded.reconcile(SESSION, steps, () => false), [])
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, rawQuote, 1, fx.step.created_at), fx.input.clientMsgId)
    assert.equal(upgraded.needsReconcile(SESSION, steps), false)
  }
})

test('projection cache hits with promptNotices or promptRetries still reconcile companion file updates', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const text = 'A' + 'a'.repeat(100) + 'Z'
  const fullExport = wrap(`${text}${label}${snapshot}`)
  const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }

  for (const mode of ['promptNotices', 'promptRetries']) {
    const fx = await startFixture(t, {}, { transient401RetryDelayMs: 10 })
    const logs = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs')
    const fullLog = join(logs, 'transcript_full.jsonl')
    const compactLog = join(logs, 'transcript.jsonl')
    const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
    const promptRequests = () => fx.calls().filter(c => c.method === 'session/prompt')
    const respond = (index, error) => {
      const { id, worker_pid } = promptRequests()[index]
      fx.pushUpdate({ replyTo: id, worker_pid, error })
    }

    // Turn 1: Opening turn held while queuing 'relay'.
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
    await until(`turn 1 held (${mode})`, () => promptRequests().length === 1, SLOW)
    const step0 = { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: 'Opening turn' }
    const step1 = { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), content: 'Ready' }
    atomicWrite(compactLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)
    assert.deepEqual(await call('session.send', { assistant: true, text, client_msg_id: 'relay' }), { ok: true, queued: true })
    respond(0)

    // Turn 2: 'relay' dispatches; export compact ONLY so receipt confirms on compact (unpaired).
    await until(`turn 2 dispatched (${mode})`, () => promptRequests().length === 2, SLOW)
    const t2 = new Date().toISOString()
    const compactStep2 = { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: compactContent, truncated_fields: ['content'], client_msg_id: 'relay' }
    const replyStep3 = { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), content: 'Checked' }
    atomicWrite(compactLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n${JSON.stringify(compactStep2)}\n${JSON.stringify(replyStep3)}\n`)
    respond(1)
    await until(`turn 2 confirmed on compact (${mode})`, () => fx.runtime.idle() && !fx.row()?.queued, SLOW)

    // Turn 3: Populate promptNotices (cancelled empty turn) or promptRetries (transient 401 retry).
    const fullStep2 = { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: fullExport }
    const badCompactStep2 = { ...compactStep2, client_msg_id: 'not-relay' }
    let step4
    if (mode === 'promptNotices') {
      const sendPromise = call('session.send', { assistant: true, text: `Trigger ${mode}`, client_msg_id: 't3' })
      await until('turn 3 held for cancel', () => promptRequests().length === 3, SLOW)
      step4 = { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: `Trigger ${mode}` }
      atomicWrite(compactLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n${JSON.stringify(badCompactStep2)}\n${JSON.stringify(replyStep3)}\n${JSON.stringify(step4)}\n`)
      await call('session.items') // it has read this one before the full one is there: a read under way pairs the new full one with the old compact one
      atomicWrite(fullLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n${JSON.stringify(fullStep2)}\n${JSON.stringify(replyStep3)}\n${JSON.stringify(step4)}\n`)
      await call('session.interrupt')
      await sendPromise.catch(() => {})
      await until('turn 3 cancelled idle', () => fx.runtime.idle(), SLOW)
    } else {
      const sendPromise = call('session.send', { assistant: true, text: `Trigger ${mode}`, client_msg_id: 't3' })
      await until('turn 3 attempt 1 held', () => promptRequests().length === 3, SLOW)
      step4 = { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: `Trigger ${mode}` }
      respond(2, { code: -32000, message: 'UNAUTHENTICATED (code 401): Request is missing required authentication credential.' })
      await until('turn 3 retry attempt 2 sent', () => promptRequests().length === 4, SLOW)
      const step5 = { step_index: 5, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: new Date().toISOString(), content: `Trigger ${mode}` }
      const step6 = { step_index: 6, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), content: 'Retried ok' }
      atomicWrite(compactLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n${JSON.stringify(badCompactStep2)}\n${JSON.stringify(replyStep3)}\n${JSON.stringify(step4)}\n${JSON.stringify(step5)}\n${JSON.stringify(step6)}\n`)
      await call('session.items') // it has read this one before the full one is there: a read under way pairs the new full one with the old compact one
      atomicWrite(fullLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n${JSON.stringify(fullStep2)}\n${JSON.stringify(replyStep3)}\n${JSON.stringify(step4)}\n${JSON.stringify(step5)}\n${JSON.stringify(step6)}\n`)
      respond(3)
      await sendPromise
      await until('turn 3 retry idle', () => fx.runtime.idle(), SLOW)
    }

    // First session.items populates exportedProjections cache (with promptNotices/promptRetries) and fails
    // reverse pairing against the conflicting transcript.jsonl.
    const beforePage = await call('session.items')
    if (mode === 'promptNotices') {
      assert.ok(beforePage.items.some(it => it.kind === 'notice'), 'expected promptNotices projection active')
    } else {
      assert.equal(beforePage.items.filter(it => it.role === 'user' && it.text === `Trigger ${mode}`).length, 1, 'expected promptRetries projection active')
    }
    const relayBefore = beforePage.items.find(it => it.role === 'user' && it.text === text)
    assert.ok(relayBefore, `expected full user item (${mode})`)
    assert.equal(relayBefore.client_msg_id, undefined, `conflicting compact must not bind (${mode})`)

    // Fix transcript.jsonl atomically while leaving transcript_full.jsonl completely untouched:
    // the next session.items hits exportedProjections cache and MUST still trigger reconcileQueue().
    atomicWrite(compactLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n${JSON.stringify(compactStep2)}\n${JSON.stringify(replyStep3)}\n${JSON.stringify(step4)}\n`)
    await until(`projection cache hit reconciles companion update (${mode})`, async () => {
      const page = await call('session.items')
      const item = page.items.find(it => it.role === 'user' && it.text === text)
      return item?.client_msg_id === 'relay'
    }, SLOW)
  }
})

function cleanupRuntimeDir(t, dir, beforeStop) {
  let runtime
  t.after(async () => {
    try {
      beforeStop?.()
    } finally {
      try {
        await runtime?.stop()
      } finally {
        rmSync(dir, { recursive: true, force: true })
      }
    }
  })
  return rt => {
    runtime = rt
    return rt
  }
}

test('history caches invalidate on media swap/deletion, normal-session companion repair, and single EMFILE without restart', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('replacement-image-bytes')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  // 1. P1-1a & P1-1b: Valid paired Image-1 receipt cached in rollingTails + coldHistory + navHighlightIndexes ->
  //    atomic image swap, restore, and image deletion must take effect immediately in session.items without restart.
  {
    const dir = mkdtempSync(join(tmpdir(), 'agy-cache-media-'))
    const trackRuntime = cleanupRuntimeDir(t, dir)
    const agyDir = join(dir, '.gemini', 'antigravity-cli')
    const brain = join(agyDir, 'brain', SESSION)
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const imgPath = join(brain, 'img1.jpg')
    writeFileSync(imgPath, jpeg)

    const text = 'Check attached photo'
    const createdAt = '2026-12-15T08:00:00.000Z'
    const fullContent = wrap(`${text}${label}${snapshot}`)
    const step0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: fullContent,
      media: [{ mime_type: photo.mime, uri: 'img1.jpg' }],
    }
    const step1 = {
      step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
      created_at: '2026-12-15T08:00:01.000Z', content: 'Looks good',
    }
    const fullLog = join(logs, 'transcript_full.jsonl')
    writeFileSync(fullLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)
    const settledTime = new Date(Date.now() - 10_000)
    utimesSync(fullLog, settledTime, settledTime)
    const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)').run(SESSION, 'CASCADE_RUN_STATUS_IDLE', 'Photo chat', JSON.stringify([`file://${dir}`]), createdAt)
    db.close()

    // Persist a valid paired Image-1 receipt via createQueuedInputs.
    const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    const input = { text, images: [photo], clientMsgId: 'relay' }
    qSeed.replace(SESSION, [], [input])
    qSeed.dispatch(SESSION, input, 1, -1)
    assert.deepEqual(await qSeed.reconcile(SESSION, [{ ...step0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    const cleanDigest = createHash('sha256').update(JSON.stringify([0, text, createdAt])).digest('hex')
    saved.receipts[0].echo = {
      ordinal: 1,
      digest: cleanDigest,
      textDigest: createHash('sha256').update(text).digest('hex'),
      mediaDigests: [img1Digest],
      paired: true,
    }
    writeFileSync(join(brain, queueFile), JSON.stringify(saved))

    const node = await startFakeNode(t)
    const runtime = trackRuntime(createAgyRuntime({ home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0 }))
    await runtime.start()
    await node.ready
    const session_id = toPersonaId(SESSION)

    // Warm rollingTails, navHighlightIndexes, and coldHistory tip (advance clock past settled grace).
    const origNow = Date.now
    let clockOffset = 5000
    Date.now = () => origNow() + clockOffset
    try {
      const page1 = await node.peer.call('session.items', { session_id })
      const user1 = page1.items.find(it => it.role === 'user')
      assert.equal(user1?.text, text)
      assert.equal(user1?.client_msg_id, 'relay')
      assert.equal(runtime._debugStats().rollingTailCount, 1)
      assert.equal(runtime._debugStats().navHighlightCount, 1)

      const page2 = await node.peer.call('session.items', { session_id })
      assert.equal(page2.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
      assert.ok(runtime._debugStats().coldTipCount >= 1, 'expected coldHistory tip cached')
      const page3 = await node.peer.call('session.items', { session_id })
      assert.equal(page3.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
      const nav1 = await node.peer.call('session.items', { session_id, user_inputs: true, compact_events: true })
      assert.equal(nav1.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
      const item1 = await node.peer.call('session.item', { session_id, item_id: user1.id })
      assert.equal(item1.client_msg_id, 'relay')

      // Atomically replace img1 with img2 bytes -> session.items, nav, and session.item immediately drop relay without restart.
      atomicWrite(imgPath, jpeg2)
      const afterSwap = await node.peer.call('session.items', { session_id })
      assert.equal(afterSwap.items.find(it => it.role === 'user')?.client_msg_id, undefined)
      const navAfterSwap = await node.peer.call('session.items', { session_id, user_inputs: true, compact_events: true })
      assert.equal(navAfterSwap.items.find(it => it.role === 'user')?.client_msg_id, undefined)
      const itemAfterSwap = await node.peer.call('session.item', { session_id, item_id: user1.id })
      assert.equal(itemAfterSwap.client_msg_id, undefined)

      // Restore img1 bytes -> session.items and session.item immediately recover relay without restart.
      atomicWrite(imgPath, jpeg)
      const afterRestore = await node.peer.call('session.items', { session_id })
      assert.equal(afterRestore.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
      // Populate rolling tail and cold tip again before testing deletion.
      const afterRestoreWarm = await node.peer.call('session.items', { session_id })
      assert.equal(afterRestoreWarm.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
      assert.equal(runtime._debugStats().rollingTailCount, 1)
      assert.ok(runtime._debugStats().coldTipCount >= 1)

      // Delete img1 from disk -> session.items immediately drops relay without restart.
      unlinkSync(imgPath)
      const afterDelete = await node.peer.call('session.items', { session_id })
      assert.equal(afterDelete.items.find(it => it.role === 'user')?.client_msg_id, undefined)

      // Recreate img1 on disk -> session.items recovers relay without restart.
      atomicWrite(imgPath, jpeg)
      const afterRecreate = await node.peer.call('session.items', { session_id })
      assert.equal(afterRecreate.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
    } finally {
      Date.now = origNow
    }
  }

  // 2. P1-1c: Normal session (no promptNotices, no promptRetries) hitting rollingTails ->
  //    fixing transcript.jsonl from not-relay to relay while transcript_full.jsonl is untouched recovers relay without restart.
  {
    const dir = mkdtempSync(join(tmpdir(), 'agy-cache-companion-'))
    const trackRuntime = cleanupRuntimeDir(t, dir)
    const agyDir = join(dir, '.gemini', 'antigravity-cli')
    const brain = join(agyDir, 'brain', SESSION)
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })

    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
    const createdAt = '2026-12-15T08:05:00.000Z'
    const fullStep0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: fullExport,
    }
    const badCompactStep0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: compactContent, truncated_fields: ['content'], client_msg_id: 'not-relay',
    }
    const goodCompactStep0 = { ...badCompactStep0, client_msg_id: 'relay' }
    const step1 = {
      step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
      created_at: '2026-12-15T08:05:01.000Z', content: 'Done',
    }
    writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify(fullStep0)}\n${JSON.stringify(step1)}\n`)
    writeFileSync(join(logs, 'transcript.jsonl'), `${JSON.stringify(badCompactStep0)}\n${JSON.stringify(step1)}\n`)

    // Persist an unpaired compact-only receipt for 'relay'.
    const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    const input = { text, images: [], clientMsgId: 'relay' }
    qSeed.replace(SESSION, [], [input])
    qSeed.dispatch(SESSION, input, 1, -1)
    assert.deepEqual(await qSeed.reconcile(SESSION, [{ ...goodCompactStep0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    const compactCleanDigest = createHash('sha256').update(JSON.stringify([0, 'A<truncated 100 bytes>Z', createdAt])).digest('hex')
    saved.receipts[0].echo = {
      ordinal: 1,
      digest: compactCleanDigest,
      textDigest: createHash('sha256').update(text).digest('hex'),
    }
    writeFileSync(join(brain, queueFile), JSON.stringify(saved))

    const node = await startFakeNode(t)
    const runtime = trackRuntime(createAgyRuntime({ home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0 }))
    await runtime.start()
    await node.ready
    const session_id = toPersonaId(SESSION)

    // Warm rollingTails with conflicting transcript.jsonl -> no relay yet.
    const before1 = await node.peer.call('session.items', { session_id })
    assert.equal(before1.items.find(it => it.role === 'user')?.client_msg_id, undefined)
    assert.equal(runtime._debugStats().rollingTailCount, 1)
    const before2 = await node.peer.call('session.items', { session_id })
    assert.equal(before2.items.find(it => it.role === 'user')?.client_msg_id, undefined)

    // Fix transcript.jsonl atomically while leaving transcript_full.jsonl untouched -> recovers relay without restart.
    atomicWrite(join(logs, 'transcript.jsonl'), `${JSON.stringify(goodCompactStep0)}\n${JSON.stringify(step1)}\n`)
    const afterFix = await node.peer.call('session.items', { session_id })
    assert.equal(afterFix.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
  }

  // 3. P2-3 end-to-end: Single EMFILE on fs.promises.open() during first runtime session.items recovers relay on next call without restart.
  {
    const dir = mkdtempSync(join(tmpdir(), 'agy-cache-emfile-'))
    const trackRuntime = cleanupRuntimeDir(t, dir)
    const agyDir = join(dir, '.gemini', 'antigravity-cli')
    const brain = join(agyDir, 'brain', SESSION)
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const imgPath = join(brain, 'emfile.jpg')
    writeFileSync(imgPath, jpeg)

    const text = 'Check transient open error'
    const createdAt = '2026-12-15T08:10:00.000Z'
    const step0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: wrap(text),
      media: [{ mime_type: photo.mime, uri: 'emfile.jpg' }],
    }
    const step1 = {
      step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
      created_at: '2026-12-15T08:10:01.000Z', content: 'Ack',
    }
    const fullLog = join(logs, 'transcript_full.jsonl')
    writeFileSync(fullLog, `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)
    const settledTime = new Date(Date.now() - 10_000)
    utimesSync(fullLog, settledTime, settledTime)
    const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)').run(SESSION, 'CASCADE_RUN_STATUS_IDLE', 'Photo chat', JSON.stringify([`file://${dir}`]), createdAt)
    db.close()

    const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    const input = { text, images: [photo], clientMsgId: 'relay' }
    qSeed.replace(SESSION, [], [input])
    qSeed.dispatch(SESSION, input, 1, -1)
    assert.deepEqual(await qSeed.reconcile(SESSION, [{ ...step0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    saved.receipts[0].echo = {
      ordinal: 1,
      digest: createHash('sha256').update(JSON.stringify([0, text, createdAt])).digest('hex'),
      textDigest: createHash('sha256').update(text).digest('hex'),
      mediaDigests: [img1Digest],
      paired: true,
    }
    writeFileSync(join(brain, queueFile), JSON.stringify(saved))

    const node = await startFakeNode(t)
    const runtime = trackRuntime(createAgyRuntime({ home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0 }))
    await runtime.start()
    await node.ready
    const session_id = toPersonaId(SESSION)

    const origOpen = fs.promises.open
    let injected = false
    fs.promises.open = async (...args) => {
      if (!injected && String(args[0]).endsWith('emfile.jpg')) {
        injected = true
        throw Object.assign(new Error('EMFILE: too many open files'), { code: 'EMFILE' })
      }
      return origOpen(...args)
    }
    try {
      const first = await node.peer.call('session.items', { session_id })
      assert.equal(injected, true)
      assert.equal(first.items.find(it => it.role === 'user')?.client_msg_id, undefined)
      const second = await node.peer.call('session.items', { session_id })
      assert.equal(second.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
    } finally {
      fs.promises.open = origOpen
    }
  }
})

test('legacy HEAD^ image receipts backfill mediaDigests, image-only edits retrigger pairing/confirm, and transient EMFILE errors recover cleanly', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('second-distinct-image')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  // 1. P2-1: Pre-fix HEAD^ legacy receipts WITH Image 1 (truncated A...Z, title="a/>b", and fused snapshot)
  //    must backfill BOTH textDigest and mediaDigests, preserving relay before/after migration and across restart,
  //    while rejecting Image 2 and never turning a missing-media legacy receipt into text-only.
  {
    const cases = [
      {
        name: 'truncated A...Z with Image 1',
        text: 'A' + 'a'.repeat(100) + 'Z',
        fullContent: wrap(`${'A' + 'a'.repeat(100) + 'Z'}${label}${snapshot}`),
        compactContent: wrap(`A<truncated 100 bytes>Z${label}${snapshot}`),
        truncated: true,
      },
      {
        name: 'title="a/>b" with Image 1',
        text: 'Check\n<persona-context kind="quote" title="a/>b">keep <persona-context>literal</persona-context></persona-context>',
        fullContent: 'Check\n<persona-context kind="quote" title="a/>b">keep <persona-context>literal</persona-context></persona-context>',
        truncated: false,
      },
      {
        name: 'fused snapshot with Image 1',
        text: 'Check photo',
        fullContent: wrap(`Check photo${label}${snapshot}`),
        truncated: false,
      },
    ]

    for (const tc of cases) {
      const fx = nativeQueue(t, tc.text, [photo])
      const img1Path = join(fx.brain, 'legacy-img1.jpg')
      const img2Path = join(fx.brain, 'legacy-img2.jpg')
      writeFileSync(img1Path, jpeg)
      writeFileSync(img2Path, jpeg2)
      const m1 = [{ mime_type: photo.mime, uri: 'legacy-img1.jpg' }]
      const m2 = [{ mime_type: photo.mime, uri: 'legacy-img2.jpg' }]

      // Seed queue file, then overwrite receipt echo with exact HEAD^ legacy shape (no textDigest, no mediaDigests).
      assert.deepEqual(await fx.check([{ ...fx.step, content: tc.fullContent, media: m1 }]), [])
      const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
      const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      const legacyClean = cleanUserText(tc.fullContent, { legacyCompat: true })
      const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, legacyClean, fx.step.created_at])).digest('hex')
      raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
      writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

      if (tc.truncated) {
        writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: tc.fullContent, media: m1 }) + '\n')
      }

      const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      upgraded.restore(SESSION)
      const step = tc.truncated
        ? { ...fx.step, content: tc.compactContent, truncated_fields: ['content'], media: m1 }
        : { ...fx.step, content: tc.fullContent, media: m1 }
      assert.equal(upgraded.needsReconcile(SESSION, [step]), true, `${tc.name}: needs migration`)
      assert.deepEqual(await upgraded.reconcile(SESSION, [step], () => false), [], `${tc.name}: migrates cleanly`)

      const persisted = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      assert.equal(persisted.receipts[0].echo.textDigest, createHash('sha256').update(tc.text).digest('hex'), `${tc.name}: textDigest backfilled`)
      assert.deepEqual(persisted.receipts[0].echo.mediaDigests, [img1Digest], `${tc.name}: mediaDigests backfilled`)
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, cleanUserText(step.content), 1, fx.step.created_at, undefined, step), 'relay', `${tc.name}: relay preserved after migration`)

      // Reload across restart: relay preserved for Image 1, rejected for Image 2.
      const restarted = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      restarted.restore(SESSION)
      const fullStep = { ...fx.step, content: tc.fullContent, media: m1 }
      assert.equal(await restarted.reconcile(SESSION, [fullStep], () => false), undefined)
      assert.equal(restarted.clientMsgId(SESSION, fx.step.step_index, cleanUserText(fullStep.content), 1, fx.step.created_at, undefined, fullStep), 'relay', `${tc.name}: relay preserved after restart`)
      const wrongStep = { ...fx.step, content: tc.fullContent, media: m2 }
      assert.equal(restarted.clientMsgId(SESSION, fx.step.step_index, cleanUserText(wrongStep.content), 1, fx.step.created_at, undefined, wrongStep), undefined, `${tc.name}: wrong image rejected after migration`)
    }

    // Legacy image receipt with temporarily missing file must NOT backfill textDigest without mediaDigests;
    // once the image appears on disk, it migrates atomically with both textDigest and mediaDigests.
    {
      const text = 'Delayed legacy photo'
      const fullContent = wrap(`${text}${label}${snapshot}`)
      const fx = nativeQueue(t, text, [photo])
      const imgPath = join(fx.brain, 'missing-then-arrives.jpg')
      writeFileSync(imgPath, jpeg)
      const m1 = [{ mime_type: photo.mime, uri: 'missing-then-arrives.jpg' }]
      assert.deepEqual(await fx.check([{ ...fx.step, content: fullContent, media: m1 }]), [])
      const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
      const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, cleanUserText(fullContent, { legacyCompat: true }), fx.step.created_at])).digest('hex')
      raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
      writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))
      unlinkSync(imgPath)

      const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      upgraded.restore(SESSION)
      const steps = [{ ...fx.step, content: fullContent, media: m1 }]
      assert.equal(await upgraded.reconcile(SESSION, steps, () => false), undefined)
      const stillLegacy = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      assert.equal(stillLegacy.receipts[0].echo.textDigest, undefined, 'must never backfill textDigest without mediaDigests')
      assert.equal(stillLegacy.receipts[0].echo.mediaDigests, undefined)
      assert.equal(upgraded.needsReconcile(SESSION, steps), false)

      // Write missing image -> needsReconcile immediately flips true and migrates with both textDigest + mediaDigests.
      atomicWrite(imgPath, jpeg)
      assert.equal(upgraded.needsReconcile(SESSION, steps), true)
      assert.deepEqual(await upgraded.reconcile(SESSION, steps, () => false), [])
      const migrated = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      assert.equal(migrated.receipts[0].echo.textDigest, createHash('sha256').update(text).digest('hex'))
      assert.deepEqual(migrated.receipts[0].echo.mediaDigests, [img1Digest])
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, steps[0]), 'relay')
    }

    // Current-version text-only receipt (with textDigest, no mediaDigests) STILL rejects an image-carrying step.
    {
      const fxText = nativeQueue(t, 'Pure text')
      const m1 = [{ mime_type: photo.mime, data: photo.data }]
      assert.deepEqual(await fxText.check([{ ...fxText.step, content: wrap('Pure text') }]), [])
      assert.equal(fxText.q.clientMsgId(SESSION, fxText.step.step_index, 'Pure text', 1, fxText.step.created_at, undefined, { ...fxText.step, content: wrap('Pure text'), media: m1 }), undefined)
    }
  }

  // 2. P2-2: Overwriting ONLY the image file on disk (leaving JSONLs and steps reference identical)
  //    must invalidate checked and trigger forward pairing, reverse pairing, and unconfirmed confirmation.
  {
    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)

    // 2a. Forward pairing on same compactSteps after image-only replacement.
    {
      const fx = nativeQueue(t, text, [photo])
      const img1Path = join(fx.brain, 'fwd-1.jpg')
      const img2Path = join(fx.brain, 'fwd-2.jpg')
      writeFileSync(img1Path, jpeg)
      writeFileSync(img2Path, jpeg2)
      const m1 = [{ mime_type: photo.mime, uri: 'fwd-1.jpg' }]
      const m2 = [{ mime_type: photo.mime, uri: 'fwd-2.jpg' }]
      writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, media: m2 }) + '\n')
      const compactSteps = [{ ...fx.step, content: compactContent, truncated_fields: ['content'], media: m1, client_msg_id: 'relay' }]
      assert.deepEqual(await fx.check(compactSteps), [])
      // Second pass caches checked with companions including fwd-2.jpg.
      assert.equal(await fx.check(compactSteps), undefined)
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), false)

      // Overwrite ONLY fwd-2.jpg with img1 bytes -> same compactSteps immediately re-reconciles and pairs!
      atomicWrite(img2Path, jpeg)
      assert.equal(fx.q.needsReconcile(SESSION, compactSteps), true)
      assert.deepEqual(await fx.check(compactSteps), [])
      const fullStep = { ...fx.step, content: fullExport, media: m2 }
      assert.equal(await fx.check([fullStep]), undefined)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, fullStep), 'relay')
    }

    // 2b. Reverse pairing on same fullSteps after image-only replacement.
    {
      const fx = nativeQueue(t, text, [photo])
      const img1Path = join(fx.brain, 'rev-1.jpg')
      const img2Path = join(fx.brain, 'rev-2.jpg')
      writeFileSync(img1Path, jpeg)
      writeFileSync(img2Path, jpeg2)
      const m1 = [{ mime_type: photo.mime, uri: 'rev-1.jpg' }]
      const m2 = [{ mime_type: photo.mime, uri: 'rev-2.jpg' }]
      const compactStep = { ...fx.step, content: compactContent, truncated_fields: ['content'], media: m1, client_msg_id: 'relay' }
      writeFileSync(join(fx.logs, 'transcript.jsonl'), JSON.stringify(compactStep) + '\n')
      assert.deepEqual(await fx.check([compactStep]), [])

      const fullSteps = [{ ...fx.step, content: fullExport, media: m2 }]
      assert.equal(await fx.check(fullSteps), undefined)
      assert.equal(fx.q.needsReconcile(SESSION, fullSteps), false)
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, fullSteps[0]), undefined)

      // Overwrite ONLY rev-2.jpg with img1 bytes -> same fullSteps immediately re-reconciles and pairs!
      atomicWrite(img2Path, jpeg)
      assert.equal(fx.q.needsReconcile(SESSION, fullSteps), true)
      assert.deepEqual(await fx.check(fullSteps), [])
      assert.equal(fx.q.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, fullSteps[0]), 'relay')
    }

    // 2c. Unconfirmed input confirmation (truncated compact+full AND non-truncated) after image-only replacement.
    {
      const fxTrunc = nativeQueue(t, text, [photo])
      const img1Path = join(fxTrunc.brain, 'unc-1.jpg')
      const img2Path = join(fxTrunc.brain, 'unc-2.jpg')
      writeFileSync(img1Path, jpeg)
      writeFileSync(img2Path, jpeg2)
      const m1 = [{ mime_type: photo.mime, uri: 'unc-1.jpg' }]
      const m2 = [{ mime_type: photo.mime, uri: 'unc-2.jpg' }]
      writeFileSync(join(fxTrunc.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fxTrunc.step, content: fullExport, media: m2 }) + '\n')
      const compactSteps = [{ ...fxTrunc.step, content: compactContent, truncated_fields: ['content'], media: m1 }]
      assert.equal(await fxTrunc.check(compactSteps), undefined)
      assert.equal(fxTrunc.q.lookup(SESSION, 'relay'), 'uncertain')
      assert.equal(fxTrunc.q.needsReconcile(SESSION, compactSteps), false)

      atomicWrite(img2Path, jpeg)
      assert.equal(fxTrunc.q.needsReconcile(SESSION, compactSteps), true)
      assert.deepEqual(await fxTrunc.check(compactSteps), [])
      assert.equal(fxTrunc.q.lookup(SESSION, 'relay'), 'confirmed')

      const fxPlain = nativeQueue(t, 'Plain image confirm', [photo])
      const plainImgPath = join(fxPlain.brain, 'plain-img.jpg')
      writeFileSync(plainImgPath, jpeg2)
      const plainSteps = [{ ...fxPlain.step, content: wrap('Plain image confirm'), media: [{ mime_type: photo.mime, uri: 'plain-img.jpg' }] }]
      assert.equal(await fxPlain.check(plainSteps), undefined)
      assert.equal(fxPlain.q.lookup(SESSION, 'relay'), 'uncertain')
      assert.equal(fxPlain.q.needsReconcile(SESSION, plainSteps), false)

      atomicWrite(plainImgPath, jpeg)
      assert.equal(fxPlain.q.needsReconcile(SESSION, plainSteps), true)
      assert.deepEqual(await fxPlain.check(plainSteps), [])
      assert.equal(fxPlain.q.lookup(SESSION, 'relay'), 'confirmed')
    }
  }

  // 3. P2-3: Single EMFILE never poisons WeakMap/LRU and recovers without restart;
  //    deterministic corrupt image caches with 0 repeated opens and still recovers if repaired.
  {
    const fx = nativeQueue(t, 'Check transient recovery', [photo])
    const imgPath = join(fx.brain, 'transient.jpg')
    writeFileSync(imgPath, jpeg)
    const m1 = [{ mime_type: photo.mime, uri: 'transient.jpg' }]
    const step = { ...fx.step, content: wrap('Check transient recovery'), media: m1 }
    assert.deepEqual(await fx.check([step]), [])

    // Reload after restart with single EMFILE on first open().
    const reloaded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    reloaded.restore(SESSION)
    const origOpen = fs.promises.open
    let openCount = 0
    let failOnce = true
    fs.promises.open = async (...args) => {
      if (String(args[0]).endsWith('transient.jpg')) {
        openCount++
        if (failOnce) {
          failOnce = false
          throw Object.assign(new Error('EMFILE: too many open files'), { code: 'EMFILE' })
        }
      }
      return origOpen(...args)
    }
    try {
      const s1 = [{ ...step }]
      assert.equal(await reloaded.reconcile(SESSION, s1, () => false), undefined)
      assert.equal(openCount, 1)
      assert.equal(reloaded.clientMsgId(SESSION, step.step_index, 'Check transient recovery', 1, step.created_at, undefined, s1[0]), undefined)
      // Immediate retry succeeds without restart on both same and fresh steps arrays.
      assert.equal(reloaded.needsReconcile(SESSION, s1), true)
      assert.equal(await reloaded.reconcile(SESSION, s1, () => false), undefined)
      assert.equal(openCount, 2)
      assert.equal(reloaded.clientMsgId(SESSION, step.step_index, 'Check transient recovery', 1, step.created_at, undefined, s1[0]), 'relay')
      // Fresh steps array reuses LRU with 0 extra opens.
      const s2 = [{ ...step }]
      assert.equal(reloaded.needsReconcile(SESSION, s2), false)
      assert.equal(reloaded.clientMsgId(SESSION, step.step_index, 'Check transient recovery', 1, step.created_at, undefined, s2[0]), 'relay')
      assert.equal(openCount, 2)

      // Deterministic corrupt file caches digests:null with 0 repeated opens across 5 fresh steps arrays,
      // then recovers when repaired with valid JPEG bytes.
      atomicWrite(imgPath, Buffer.from('not-a-valid-jpeg-signature'))
      const corruptSteps = () => [{ ...step }]
      const c1 = corruptSteps()
      assert.equal(reloaded.needsReconcile(SESSION, c1), true)
      assert.equal(await reloaded.reconcile(SESSION, c1, () => false), undefined)
      const opensAfterCorrupt = openCount
      assert.equal(opensAfterCorrupt, 3)
      for (let i = 0; i < 5; i++) {
        const fresh = corruptSteps()
        assert.equal(reloaded.needsReconcile(SESSION, fresh), false)
        assert.equal(await reloaded.reconcile(SESSION, fresh, () => false), undefined)
        assert.equal(reloaded.clientMsgId(SESSION, step.step_index, 'Check transient recovery', 1, step.created_at, undefined, fresh[0]), undefined)
      }
      assert.equal(openCount, opensAfterCorrupt, 'deterministic bad image must cache with 0 repeated opens')

      // Repairing the corrupt file invalidates the cached null entry and restores relay.
      atomicWrite(imgPath, jpeg)
      const repaired = corruptSteps()
      assert.equal(reloaded.needsReconcile(SESSION, repaired), true)
      assert.equal(await reloaded.reconcile(SESSION, repaired, () => false), undefined)
      assert.equal(reloaded.clientMsgId(SESSION, step.step_index, 'Check transient recovery', 1, step.created_at, undefined, repaired[0]), 'relay')

      // Repeated EMFILE respects bounded retry backoff + cap on unchanged file sig, then resets immediately when file sig changes.
      const capFx = nativeQueue(t, 'Bounded transient retries', [photo])
      const capImgPath = join(capFx.brain, 'bounded-emfile.jpg')
      writeFileSync(capImgPath, jpeg)
      const capStep = { ...capFx.step, content: wrap('Bounded transient retries'), media: [{ mime_type: photo.mime, uri: 'bounded-emfile.jpg' }] }
      assert.deepEqual(await capFx.check([capStep]), [])
      const capReloaded = createQueuedInputs(capFx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      capReloaded.restore(SESSION)
      let capOpens = 0
      let alwaysEmfile = true
      fs.promises.open = async (...args) => {
        if (String(args[0]).endsWith('bounded-emfile.jpg')) {
          capOpens++
          if (alwaysEmfile) throw Object.assign(new Error('EMFILE'), { code: 'EMFILE' })
        }
        return origOpen(...args)
      }
      const origNow = Date.now
      let fakeNow = origNow()
      Date.now = () => fakeNow
      try {
        // Initial failure + 5 bounded retries = 6 opens total before exhausting retry budget for unchanged sig.
        for (let attempt = 0; attempt < 8; attempt++) {
          const s = [{ ...capStep }]
          if (capReloaded.needsReconcile(SESSION, s)) {
            await capReloaded.reconcile(SESSION, s, () => false)
          }
          fakeNow += 2000
        }
        assert.equal(capOpens, 6, 'bounded transient retry cap must stop spinning after 5 retries on unchanged file sig')
        assert.equal(capReloaded.needsReconcile(SESSION, [{ ...capStep }]), false)

        // Changing the file sig resets the transient retry budget immediately and recovers relay once EMFILE clears.
        alwaysEmfile = false
        atomicWrite(capImgPath, jpeg)
        const afterReset = [{ ...capStep }]
        assert.equal(capReloaded.needsReconcile(SESSION, afterReset), true)
        assert.equal(await capReloaded.reconcile(SESSION, afterReset, () => false), undefined)
        assert.equal(capReloaded.clientMsgId(SESSION, capStep.step_index, 'Bounded transient retries', 1, capStep.created_at, undefined, afterReset[0]), 'relay')
      } finally {
        Date.now = origNow
      }
    } finally {
      fs.promises.open = origOpen
    }
  }

  // 4. Settled pure-text session has empty watchedDeps (0 stat / 0 open in checkTrackedFiles).
  {
    const fx = nativeQueue(t, 'Pure text settled')
    const steps = [{ ...fx.step, content: wrap('Pure text settled') }]
    assert.deepEqual(await fx.check(steps), [])
    assert.equal(fx.q.needsReconcile(SESSION, steps), false)
    assert.deepEqual(fx.q.checkTrackedFiles(SESSION), { staleMedia: false, needsReconcile: false, changedSeqs: [] })
  }
})

test('multi-image read races and mid-read atomic repairs preserve unconfirmed queue safety and recover immediately', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('distinct-second-jpeg-payload')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  // 1. P1-1: Queued input requires [Image 1, Image 1]. Disk starts [Image 1, Image 2];
  //    after reading image 0, disk atomically swaps to [Image 2, Image 2] then [Image 2, Image 1].
  //    Disk never held [Image 1, Image 1]: reconcile MUST NOT confirm or remove the queued input,
  //    and real runtime session.items MUST NOT bind relay.
  {
    const dir = mkdtempSync(join(tmpdir(), 'agy-p1-race-'))
    const trackRuntime = cleanupRuntimeDir(t, dir)
    const agyDir = join(dir, '.gemini', 'antigravity-cli')
    const brain = join(agyDir, 'brain', SESSION)
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const imgA = join(brain, 'slot-a.jpg')
    const imgB = join(brain, 'slot-b.jpg')
    writeFileSync(imgA, jpeg)
    writeFileSync(imgB, jpeg2)

    const text = 'Two identical photos'
    const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    const input = { text, images: [photo, photo], clientMsgId: 'relay' }
    qSeed.replace(SESSION, [], [input])
    qSeed.dispatch(SESSION, input, 1, -1)
    const createdAt = new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString()
    const step0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: wrap(text),
      media: [
        { mime_type: photo.mime, uri: 'slot-a.jpg' },
        { mime_type: photo.mime, uri: 'slot-b.jpg' },
      ],
    }
    const step1 = {
      step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
      created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000 + 1000).toISOString(), content: 'Noted',
    }
    writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)

    const origOpen = fs.promises.open
    let hooked = false
    let swapped = false
    fs.promises.open = async (...args) => {
      const target = String(args[0])
      const handle = await origOpen(...args)
      if (!hooked && target.endsWith('slot-a.jpg')) {
        hooked = true
        // Wait until slot-a is read and closed, then atomically swap disk [1,2] -> [2,2] -> [2,1] before slot-b opens.
        const origClose = handle.close.bind(handle)
        handle.close = async (...cArgs) => {
          const out = await origClose(...cArgs)
          atomicWrite(imgA, jpeg2)
          atomicWrite(imgB, jpeg)
          swapped = true
          return out
        }
      }
      return handle
    }
    try {
      const node = await startFakeNode(t)
      const runtime = trackRuntime(createAgyRuntime({ home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0 }))
      await runtime.start()
      await node.ready
      const session_id = toPersonaId(SESSION)
      const page = await node.peer.call('session.items', { session_id })
      assert.equal(swapped, true)
      assert.equal(page.items.find(it => it.role === 'user')?.client_msg_id, undefined, 'raced multi-image step must not bind relay')

      const qCheck = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      const remaining = qCheck.restore(SESSION)
      assert.equal(remaining.length, 1, 'unsent queued input must remain in journal after multi-image read race')
      assert.notEqual(qCheck.lookup(SESSION, 'relay'), 'confirmed')
    } finally {
      fs.promises.open = origOpen
    }
  }

  // 2. P1-1 (truncated+full branch): race during compact verification must NOT confirm queued input either.
  {
    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
    const fx = nativeQueue(t, text, [photo, photo])
    const imgA = join(fx.brain, 't-a.jpg')
    const imgB = join(fx.brain, 't-b.jpg')
    writeFileSync(imgA, jpeg)
    writeFileSync(imgB, jpeg2)
    const media = [
      { mime_type: photo.mime, uri: 't-a.jpg' },
      { mime_type: photo.mime, uri: 't-b.jpg' },
    ]
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, media }) + '\n')
    const compactStep = { ...fx.step, content: compactContent, truncated_fields: ['content'], media }

    const origOpen = fs.promises.open
    let hooked = false
    let swapped = false
    fs.promises.open = async (...args) => {
      const target = String(args[0])
      const handle = await origOpen(...args)
      if (!hooked && target.endsWith('t-a.jpg')) {
        hooked = true
        const origClose = handle.close.bind(handle)
        handle.close = async (...cArgs) => {
          const out = await origClose(...cArgs)
          atomicWrite(imgA, jpeg2)
          atomicWrite(imgB, jpeg)
          swapped = true
          return out
        }
      }
      return handle
    }
    try {
      assert.equal(await fx.check([compactStep]), undefined)
      assert.equal(swapped, true)
      assert.deepEqual(fx.events.map(e => e.reason), ['raced'])
      assert.equal(fx.q.lookup(SESSION, 'relay'), 'uncertain')
    } finally {
      fs.promises.open = origOpen
    }
  }

  // 3. P2-1: Atomic image repair in flight during async read MUST NOT cache stale negative result;
  //    real runtime recovers relay immediately without a second file write or restart (reverse pairing + unconfirmed input).
  {
    // 3a. Reverse pairing: compact -> img1, full -> img2; while full's first read is in flight, atomically replace img2 with img1.
    const dir = mkdtempSync(join(tmpdir(), 'agy-p2-1-rev-'))
    const trackRuntime = cleanupRuntimeDir(t, dir)
    const agyDir = join(dir, '.gemini', 'antigravity-cli')
    const brain = join(agyDir, 'brain', SESSION)
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const img1Path = join(brain, 'rev-race-1.jpg')
    const img2Path = join(brain, 'rev-race-2.jpg')
    writeFileSync(img1Path, jpeg)
    writeFileSync(img2Path, jpeg2)

    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
    const createdAt = '2026-12-15T08:15:00.000Z'
    const m1 = [{ mime_type: photo.mime, uri: 'rev-race-1.jpg' }]
    const m2 = [{ mime_type: photo.mime, uri: 'rev-race-2.jpg' }]
    const compactStep0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: compactContent, truncated_fields: ['content'], media: m1, client_msg_id: 'relay',
    }
    const fullStep0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: fullExport, media: m2,
    }
    const step1 = {
      step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
      created_at: '2026-12-15T08:15:01.000Z', content: 'Ack',
    }
    writeFileSync(join(logs, 'transcript.jsonl'), `${JSON.stringify(compactStep0)}\n${JSON.stringify(step1)}\n`)
    writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify(fullStep0)}\n${JSON.stringify(step1)}\n`)

    const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    const input = { text, images: [photo], clientMsgId: 'relay' }
    qSeed.replace(SESSION, [], [input])
    qSeed.dispatch(SESSION, input, 1, -1)
    assert.deepEqual(await qSeed.reconcile(SESSION, [{ ...compactStep0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    saved.receipts[0].echo = {
      ordinal: 1,
      digest: createHash('sha256').update(JSON.stringify([0, 'A<truncated 100 bytes>Z', createdAt])).digest('hex'),
      textDigest: createHash('sha256').update(text).digest('hex'),
      mediaDigests: [img1Digest],
    }
    writeFileSync(join(brain, queueFile), JSON.stringify(saved))

    const origOpen = fs.promises.open
    let hooked = false
    let repairedMidRead = false
    fs.promises.open = async (...args) => {
      const target = String(args[0])
      const handle = await origOpen(...args)
      if (!hooked && target.endsWith('rev-race-2.jpg')) {
        hooked = true
        const origClose = handle.close.bind(handle)
        handle.close = async (...cArgs) => {
          const out = await origClose(...cArgs)
          atomicWrite(img2Path, jpeg)
          repairedMidRead = true
          return out
        }
      }
      return handle
    }
    try {
      const node = await startFakeNode(t)
      const runtime = trackRuntime(createAgyRuntime({ home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0 }))
      await runtime.start()
      await node.ready
      const session_id = toPersonaId(SESSION)

      await node.peer.call('session.items', { session_id })
      assert.equal(repairedMidRead, true)
      // Without any second file write or restart, the very next call recovers relay!
      const second = await node.peer.call('session.items', { session_id })
      assert.equal(second.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
    } finally {
      fs.promises.open = origOpen
    }

    // 3b. Unconfirmed input: file starts as Image 2; while first read is in flight, atomically replace with Image 1 -> next call confirms!
    const fxUnc = nativeQueue(t, 'Mid-read repair unconfirmed', [photo])
    const uncImg = join(fxUnc.brain, 'unc-race.jpg')
    writeFileSync(uncImg, jpeg2)
    const uncSteps = [{ ...fxUnc.step, content: wrap('Mid-read repair unconfirmed'), media: [{ mime_type: photo.mime, uri: 'unc-race.jpg' }] }]
    let uncHooked = false
    let uncRepaired = false
    fs.promises.open = async (...args) => {
      const target = String(args[0])
      const handle = await origOpen(...args)
      if (!uncHooked && target.endsWith('unc-race.jpg')) {
        uncHooked = true
        const origClose = handle.close.bind(handle)
        handle.close = async (...cArgs) => {
          const out = await origClose(...cArgs)
          atomicWrite(uncImg, jpeg)
          uncRepaired = true
          return out
        }
      }
      return handle
    }
    try {
      assert.equal(await fxUnc.check(uncSteps), undefined)
      assert.equal(uncRepaired, true)
      assert.equal(fxUnc.q.lookup(SESSION, 'relay'), 'uncertain')
      assert.equal(fxUnc.q.needsReconcile(SESSION, uncSteps), true)
      assert.deepEqual(await fxUnc.check(uncSteps), [])
      assert.equal(fxUnc.q.lookup(SESSION, 'relay'), 'confirmed')
    } finally {
      fs.promises.open = origOpen
    }
  }
})

test('legacy HEAD^ image receipts backfill mediaDigests when matchesRaw is true, after corrupt repair, or when truncated without full', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('legacy-second-image')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  // 1. Unchanged-text normal image message (matchesRaw === true) with real HEAD^ { ordinal, digest } receipt:
  //    must backfill textDigest + mediaDigests, then drop relay on swap to Image 2 or delete.
  {
    const text = 'Normal unchanged photo prompt'
    const fx = nativeQueue(t, text, [photo])
    const imgPath = join(fx.brain, 'normal-legacy.jpg')
    writeFileSync(imgPath, jpeg)
    const m1 = [{ mime_type: photo.mime, uri: 'normal-legacy.jpg' }]
    assert.deepEqual(await fx.check([{ ...fx.step, content: wrap(text), media: m1 }]), [])
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    const rawDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, text, fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: rawDigest }
    writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    const steps = [{ ...fx.step, content: wrap(text), media: m1 }]
    assert.equal(upgraded.needsReconcile(SESSION, steps), true)
    assert.deepEqual(await upgraded.reconcile(SESSION, steps, () => false), [])

    const migrated = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    assert.equal(migrated.receipts[0].echo.textDigest, createHash('sha256').update(text).digest('hex'))
    assert.deepEqual(migrated.receipts[0].echo.mediaDigests, [img1Digest])
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, steps[0]), 'relay')

    // Swap to Image 2 -> drops relay.
    atomicWrite(imgPath, jpeg2)
    assert.equal(upgraded.checkTrackedFiles(SESSION).staleMedia, true)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, steps[0]), undefined)

    // Restore Image 1 -> recovers relay; delete -> drops relay.
    atomicWrite(imgPath, jpeg)
    assert.equal(upgraded.checkTrackedFiles(SESSION).staleMedia, true)
    assert.equal(await upgraded.reconcile(SESSION, steps, () => false), undefined)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, steps[0]), 'relay')
    unlinkSync(imgPath)
    assert.equal(upgraded.checkTrackedFiles(SESSION).staleMedia, true)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, steps[0]), undefined)
  }

  // 2. Fused-snapshot HEAD^ image message starting with corrupt image:
  //    migrates rawDigest while preserving legacy compatibility (0 repeated opens while corrupt),
  //    then repairing image on disk backfills BOTH textDigest and mediaDigests, and swap/delete drops relay.
  {
    const text = 'Fused corrupt then repaired'
    const fullContent = wrap(`${text}${label}${snapshot}`)
    const fx = nativeQueue(t, text, [photo])
    const imgPath = join(fx.brain, 'corrupt-legacy.jpg')
    writeFileSync(imgPath, jpeg)
    const m1 = [{ mime_type: photo.mime, uri: 'corrupt-legacy.jpg' }]
    assert.deepEqual(await fx.check([{ ...fx.step, content: fullContent, media: m1 }]), [])
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    const legacyDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, cleanUserText(fullContent, { legacyCompat: true }), fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: legacyDigest }
    writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))
    atomicWrite(imgPath, Buffer.from('corrupt-jpeg-bytes'))

    const origOpen = fs.promises.open
    let opens = 0
    fs.promises.open = async (...args) => {
      if (String(args[0]).endsWith('corrupt-legacy.jpg')) opens++
      return origOpen(...args)
    }
    try {
      const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
      upgraded.restore(SESSION)
      const step = { ...fx.step, content: fullContent, media: m1 }
      assert.equal(upgraded.needsReconcile(SESSION, [step]), true)
      assert.deepEqual(await upgraded.reconcile(SESSION, [step], () => false), [])
      assert.equal(opens, 1)

      const afterFirst = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      assert.equal(afterFirst.receipts[0].echo.textDigest, undefined)
      assert.equal(afterFirst.receipts[0].echo.mediaDigests, undefined)
      assert.equal(afterFirst.receipts[0].echo.digests.length, 1)
      // Legacy compatibility kept while permanently unreadable.
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, step), 'relay')

      // Repeated checks across fresh steps arrays do 0 opens while still corrupt.
      for (let i = 0; i < 6; i++) {
        const fresh = [{ ...step }]
        assert.equal(upgraded.needsReconcile(SESSION, fresh), false)
        assert.equal(await upgraded.reconcile(SESSION, fresh, () => false), undefined)
      }
      assert.equal(opens, 1, 'corrupt legacy image must stay cached with 0 repeated opens')

      // Repair image on disk -> checkTrackedFiles invalidates -> backfills BOTH textDigest and mediaDigests!
      atomicWrite(imgPath, jpeg)
      const tracked = upgraded.checkTrackedFiles(SESSION)
      assert.equal(tracked.staleMedia, true)
      assert.equal(tracked.needsReconcile, true)
      const afterRepairSteps = [{ ...step }]
      assert.equal(upgraded.needsReconcile(SESSION, afterRepairSteps), true)
      assert.deepEqual(await upgraded.reconcile(SESSION, afterRepairSteps, () => false), [])

      const backfilled = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
      assert.equal(backfilled.receipts[0].echo.textDigest, createHash('sha256').update(text).digest('hex'))
      assert.deepEqual(backfilled.receipts[0].echo.mediaDigests, [img1Digest])
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, afterRepairSteps[0]), 'relay')

      // Swapping to Image 2 or deleting now drops relay.
      atomicWrite(imgPath, jpeg2)
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, afterRepairSteps[0]), undefined)
      unlinkSync(imgPath)
      assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, afterRepairSteps[0]), undefined)
    } finally {
      fs.promises.open = origOpen
    }
  }

  // 3. Truncated HEAD^ image receipt without full transcript: backfills ONLY mediaDigests (never hashes truncated text into textDigest).
  {
    const compactText = 'A<truncated 100 bytes>Z'
    const fx = nativeQueue(t, 'A' + 'a'.repeat(100) + 'Z', [photo])
    const imgPath = join(fx.brain, 'trunc-legacy.jpg')
    writeFileSync(imgPath, jpeg)
    const m1 = [{ mime_type: photo.mime, uri: 'trunc-legacy.jpg' }]
    assert.deepEqual(await fx.check([{ ...fx.step, content: wrap('A' + 'a'.repeat(100) + 'Z'), media: m1 }]), [])
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    const compactDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, compactText, fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: compactDigest }
    writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    const step = { ...fx.step, content: wrap(compactText), truncated_fields: ['content'], media: m1 }
    assert.equal(upgraded.needsReconcile(SESSION, [step]), true)
    assert.deepEqual(await upgraded.reconcile(SESSION, [step], () => false), [])

    const migrated = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    assert.equal(migrated.receipts[0].echo.textDigest, undefined, 'must never write truncated text digest into textDigest')
    assert.deepEqual(migrated.receipts[0].echo.mediaDigests, [img1Digest])
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, compactText, 1, fx.step.created_at, undefined, step), 'relay')
    atomicWrite(imgPath, jpeg2)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, compactText, 1, fx.step.created_at, undefined, step), undefined)
  }

  // 4. Legacy receipt with >16 images keeps textDigest unset (never turned text-only).
  {
    const text = 'Seventeen legacy images'
    const fx = nativeQueue(t, text, Array.from({ length: 17 }, () => photo))
    const imgPath = join(fx.brain, 'many.jpg')
    writeFileSync(imgPath, jpeg)
    const manyMedia = Array.from({ length: 17 }, () => ({ mime_type: photo.mime, uri: 'many.jpg' }))
    assert.deepEqual(await fx.check([{ ...fx.step, content: wrap(text), media: manyMedia }]), [])
    const queueFile = readdirSync(fx.brain).find(name => name.startsWith('.persona-queue-'))
    const raw = JSON.parse(readFileSync(join(fx.brain, queueFile), 'utf8'))
    const rawDigest = createHash('sha256').update(JSON.stringify([fx.step.step_index, text, fx.step.created_at])).digest('hex')
    raw.receipts[0].echo = { ordinal: 1, digest: rawDigest }
    writeFileSync(join(fx.brain, queueFile), JSON.stringify(raw))

    const upgraded = createQueuedInputs(fx.dir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
    upgraded.restore(SESSION)
    const step = { ...fx.step, content: wrap(text), media: manyMedia }
    assert.equal(upgraded.needsReconcile(SESSION, [step]), false)
    assert.equal(upgraded.clientMsgId(SESSION, fx.step.step_index, text, 1, fx.step.created_at, undefined, step), 'relay')
  }
})

test('unconfirmed inputs and paired authorization obey transient EMFILE backoff/cap and corrupt-image LRU cache', async t => {
  const label = 'Content of persona-context:///snapshot.txt:\n'
  const snapshot = '<persona-context>\nTask snapshot\n</persona-context>'
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const origOpen = fs.promises.open
  const origNow = Date.now

  // 1. Unconfirmed input + persistent EMFILE across 12 fresh steps arrays at fixed clock -> <= 2 opens,
  //    then advancing clock obeys exact 6-open retry cap; changing file sig resets and confirms.
  {
    const fx = nativeQueue(t, 'Pending EMFILE image', [photo])
    const imgPath = join(fx.brain, 'pending-emfile.jpg')
    writeFileSync(imgPath, jpeg)
    const m1 = [{ mime_type: photo.mime, uri: 'pending-emfile.jpg' }]
    let opens = 0
    let failEmfile = true
    let fakeNow = origNow()
    Date.now = () => fakeNow
    fs.promises.open = async (...args) => {
      if (String(args[0]).endsWith('pending-emfile.jpg')) {
        opens++
        if (failEmfile) throw Object.assign(new Error('EMFILE'), { code: 'EMFILE' })
      }
      return origOpen(...args)
    }
    try {
      for (let i = 0; i < 12; i++) {
        const fresh = [
          { ...fx.step, content: wrap('Pending EMFILE image'), media: m1 },
          { step_index: i + 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: fx.step.created_at, content: `reply ${i}` },
        ]
        assert.equal(await fx.q.reconcile(SESSION, fresh, () => false), undefined)
      }
      assert.deepEqual(fx.events.map(e => e.reason), ['transient'])
      assert.ok(opens <= 2, `expected <= 2 opens at fixed clock, got ${opens}`)
      assert.equal(fx.q.lookup(SESSION, 'relay'), 'uncertain')

      for (let i = 0; i < 8; i++) {
        fakeNow += 2000
        const fresh = [{ ...fx.step, content: wrap('Pending EMFILE image'), media: m1 }]
        await fx.q.reconcile(SESSION, fresh, () => false)
      }
      assert.equal(opens, 6, 'unconfirmed input EMFILE retries must stop at 6 opens total on unchanged sig')

      failEmfile = false
      atomicWrite(imgPath, jpeg)
      assert.deepEqual(await fx.q.reconcile(SESSION, [{ ...fx.step, content: wrap('Pending EMFILE image'), media: m1 }], () => false), [])
      assert.equal(fx.q.lookup(SESSION, 'relay'), 'confirmed')
    } finally {
      Date.now = origNow
      fs.promises.open = origOpen
    }
  }

  // 2. Pairing + authorization persistent EMFILE across 10 requests at fixed clock -> no 3x open storm;
  //    obeys exact <= 2 opens at fixed clock and <= 6 opens total across clock advance.
  {
    const text = 'A' + 'a'.repeat(100) + 'Z'
    const fullExport = wrap(`${text}${label}${snapshot}`)
    const compactContent = wrap(`A<truncated 100 bytes>Z${label}${snapshot}`)
    const fx = nativeQueue(t, text, [photo])
    const imgCompact = join(fx.brain, 'pair-auth-c.jpg')
    const imgFull = join(fx.brain, 'pair-auth-f.jpg')
    writeFileSync(imgCompact, jpeg)
    writeFileSync(imgFull, jpeg)
    const mC = [{ mime_type: photo.mime, uri: 'pair-auth-c.jpg' }]
    const mF = [{ mime_type: photo.mime, uri: 'pair-auth-f.jpg' }]
    const compactStep = { ...fx.step, content: compactContent, truncated_fields: ['content'], media: mC, client_msg_id: 'relay' }
    assert.deepEqual(await fx.check([compactStep]), [])
    writeFileSync(join(fx.logs, 'transcript_full.jsonl'), JSON.stringify({ ...fx.step, content: fullExport, media: mF }) + '\n')

    let fullOpens = 0
    let fakeNow = origNow()
    Date.now = () => fakeNow
    fs.promises.open = async (...args) => {
      if (String(args[0]).endsWith('pair-auth-f.jpg')) {
        fullOpens++
        throw Object.assign(new Error('EMFILE'), { code: 'EMFILE' })
      }
      return origOpen(...args)
    }
    try {
      for (let i = 0; i < 10; i++) {
        const fresh = [
          { ...compactStep },
          { step_index: i + 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: fx.step.created_at, content: `r${i}` },
        ]
        assert.equal(await fx.q.reconcile(SESSION, fresh, () => false), undefined)
      }
      assert.ok(fullOpens <= 2, `expected <= 2 full opens at fixed clock across 10 requests, got ${fullOpens}`)

      for (let i = 0; i < 8; i++) {
        fakeNow += 2000
        await fx.q.reconcile(SESSION, [{ ...compactStep }], () => false)
      }
      assert.equal(fullOpens, 6, 'paired authorization EMFILE must cap at 6 opens on unchanged sig')
    } finally {
      Date.now = origNow
      fs.promises.open = origOpen
    }
  }

  // 3. Unconfirmed input + deterministic corrupt image across 12 fresh steps arrays -> EXACTLY 1 open total,
  //    then repairing image on disk invalidates LRU and confirms immediately!
  {
    const fx = nativeQueue(t, 'Pending corrupt image', [photo])
    const imgPath = join(fx.brain, 'pending-corrupt.jpg')
    writeFileSync(imgPath, Buffer.from('not-a-valid-jpeg'))
    const m1 = [{ mime_type: photo.mime, uri: 'pending-corrupt.jpg' }]
    let opens = 0
    fs.promises.open = async (...args) => {
      if (String(args[0]).endsWith('pending-corrupt.jpg')) opens++
      return origOpen(...args)
    }
    try {
      for (let i = 0; i < 12; i++) {
        const fresh = [
          { ...fx.step, content: wrap('Pending corrupt image'), media: m1 },
          { step_index: i + 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: fx.step.created_at, content: `r${i}` },
        ]
        assert.equal(await fx.q.reconcile(SESSION, fresh, () => false), undefined)
      }
      assert.equal(opens, 1, 'corrupt pending input must hit LRU with 0 repeated opens across 12 fresh steps arrays')
      assert.equal(fx.q.lookup(SESSION, 'relay'), 'uncertain')

      atomicWrite(imgPath, jpeg)
      const repaired = [{ ...fx.step, content: wrap('Pending corrupt image'), media: m1 }]
      assert.equal(fx.q.checkTrackedFiles(SESSION).needsReconcile, true)
      assert.deepEqual(await fx.q.reconcile(SESSION, repaired, () => false), [])
      assert.equal(opens, 2)
      assert.equal(fx.q.lookup(SESSION, 'relay'), 'confirmed')
    } finally {
      fs.promises.open = origOpen
    }
  }
})

test('subscribed session.watch clients receive incremental update:true pushes when image verification toggles client_msg_id', { timeout: 20_000 }, async t => {
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('watch-distinct-image-2')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  const dir = mkdtempSync(join(tmpdir(), 'agy-watch-media-'))
  const trackRuntime = cleanupRuntimeDir(t, dir)
  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  const brain = join(agyDir, 'brain', SESSION)
  const logs = join(brain, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const imgPath = join(brain, 'watch-photo.jpg')
  writeFileSync(imgPath, jpeg)

  const text = 'Watched photo prompt'
  const createdAt = '2026-12-15T08:20:00.000Z'
  const step0 = {
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: createdAt, content: wrap(text),
    media: [{ mime_type: photo.mime, uri: 'watch-photo.jpg' }],
  }
  const step1 = {
    step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
    created_at: '2026-12-15T08:20:01.000Z', content: 'Ready',
  }
  writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)

  const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const input = { text, images: [photo], clientMsgId: 'relay' }
  qSeed.replace(SESSION, [], [input])
  qSeed.dispatch(SESSION, input, 1, -1)
  assert.deepEqual(await qSeed.reconcile(SESSION, [{ ...step0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
  const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
  const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
  saved.receipts[0].echo = {
    ordinal: 1,
    digest: createHash('sha256').update(JSON.stringify([0, text, createdAt])).digest('hex'),
    textDigest: createHash('sha256').update(text).digest('hex'),
    mediaDigests: [img1Digest],
    paired: true,
  }
  writeFileSync(join(brain, queueFile), JSON.stringify(saved))

  const node = await startFakeNode(t)
  const runtime = trackRuntime(createAgyRuntime({
    home: dir, agyDir, agyBin: 'agy', socketPath: node.path,
    watchPollMs: 40, watchIdleMaxMs: 80, log: () => {}, coldStartGateMs: 0,
  }))
  await runtime.start()
  await node.ready
  const session_id = toPersonaId(SESSION)

  // Warm initial items & subscribe session.watch at tip.
  const initial = await node.peer.call('session.items', { session_id })
  assert.equal(initial.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
  await node.peer.call('session.watch', { session_id, since_seq: initial.to_seq, history: initial.history })

  // Let a couple of idle watch ticks run: 0 spurious pushes.
  await new Promise(resolve => setTimeout(resolve, 160))
  assert.equal(node.all('session.items').length, 0, 'idle watch polls must emit 0 pushes')

  // 1. Swap Image 1 -> Image 2: watch pushes incremental update:true WITHOUT relay and without reset.
  const beforeSwap = node.all('session.items').length
  atomicWrite(imgPath, jpeg2)
  const swapBatch = await until('watch push removing relay on image swap', () =>
    node.all('session.items').slice(beforeSwap).find(b =>
      b.update === true && !b.reset &&
      (b.items ?? []).some(it => it.role === 'user' && it.seq === 1 && it.client_msg_id === undefined)),
  5_000)
  assert.equal(swapBatch.reset, undefined)

  // Wait across idle polls: 0 extra spurious pushes.
  const afterSwapCount = node.all('session.items').length
  await new Promise(resolve => setTimeout(resolve, 200))
  assert.equal(node.all('session.items').length, afterSwapCount, 'no spurious pushes while swapped image stays unchanged')

  // 2. Restore Image 1: watch pushes incremental update:true WITH relay and without reset.
  const beforeRestore = node.all('session.items').length
  atomicWrite(imgPath, jpeg)
  const restoreBatch = await until('watch push restoring relay on image restore', () =>
    node.all('session.items').slice(beforeRestore).find(b =>
      b.update === true && !b.reset &&
      (b.items ?? []).some(it => it.role === 'user' && it.seq === 1 && it.client_msg_id === 'relay')),
  5_000)
  assert.equal(restoreBatch.reset, undefined)

  // Wait across idle polls: 0 extra spurious pushes.
  const afterRestoreCount = node.all('session.items').length
  await new Promise(resolve => setTimeout(resolve, 200))
  assert.equal(node.all('session.items').length, afterRestoreCount, 'no spurious pushes while restored image stays unchanged')

  // 3. RPC session.items detecting deletion while watched STILL triggers watch push!
  const beforeDelete = node.all('session.items').length
  unlinkSync(imgPath)
  const rpcDeleted = await node.peer.call('session.items', { session_id })
  assert.equal(rpcDeleted.items.find(it => it.role === 'user')?.client_msg_id, undefined)
  const deleteBatch = await until('watch push after RPC-detected delete', () =>
    node.all('session.items').slice(beforeDelete).find(b =>
      b.update === true && !b.reset &&
      (b.items ?? []).some(it => it.role === 'user' && it.seq === 1 && it.client_msg_id === undefined)),
  5_000)
  assert.equal(deleteBatch.reset, undefined)

  // 4. Unwatched session emits 0 pushes on image restore.
  await node.peer.call('session.unwatch', { session_id })
  const afterUnwatchCount = node.all('session.items').length
  atomicWrite(imgPath, jpeg)
  await new Promise(resolve => setTimeout(resolve, 200))
  assert.equal(node.all('session.items').length, afterUnwatchCount, 'unwatched session must emit 0 pushes')
})

test('same file path reused across multiple steps in one reconcile pass does not overwrite earlier failed signature', { timeout: 20_000 }, async t => {
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg1 = Buffer.from(jpeg)
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('same-path-img-2')])
  const jpeg3 = Buffer.concat([jpeg, Buffer.from('same-path-img-3')])
  const p1 = { mime: 'image/jpeg', data: jpeg1.toString('base64') }
  const p2 = { mime: 'image/jpeg', data: jpeg2.toString('base64') }
  const p3 = { mime: 'image/jpeg', data: jpeg3.toString('base64') }

  const dir = mkdtempSync(join(tmpdir(), 'agy-same-path-race-'))
  const origOpen = fs.promises.open
  const trackRuntime = cleanupRuntimeDir(t, dir, () => { fs.promises.open = origOpen })
  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  const brain = join(agyDir, 'brain', SESSION)
  const logs = join(brain, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const pathA = join(brain, 'a.jpg')
  const pathB = join(brain, 'b.jpg')
  writeFileSync(pathA, jpeg2)
  writeFileSync(pathB, jpeg3)

  const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const in1 = { text: 'First', images: [p1], clientMsgId: 'relay-1' }
  const in2 = { text: 'Second', images: [p2], clientMsgId: 'relay-2' }
  const in3 = { text: 'Third', images: [p3], clientMsgId: 'relay-3' }
  qSeed.replace(SESSION, [], [in1, in2, in3])
  qSeed.dispatch(SESSION, in1, 1, -1)
  qSeed.dispatch(SESSION, in2, 2, 0)
  qSeed.dispatch(SESSION, in3, 3, 1)
  const createdAt = new Date(Math.floor(in3.dispatch.at / 1000) * 1000 + 1000).toISOString()

  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: createdAt, content: wrap('First'), media: [{ mime_type: p1.mime, uri: 'a.jpg' }] },
    { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: createdAt, content: wrap('Second'), media: [{ mime_type: p2.mime, uri: 'b.jpg' }] },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: createdAt, content: wrap('Third'), media: [{ mime_type: p3.mime, uri: 'a.jpg' }] },
  ]
  writeFileSync(join(logs, 'transcript_full.jsonl'), steps.map(s => JSON.stringify(s)).join('\n') + '\n')

  let repairedA = false
  fs.promises.open = async (...args) => {
    const handle = await origOpen(...args)
    if (!repairedA && String(args[0]).endsWith('b.jpg')) {
      repairedA = true
      atomicWrite(pathA, jpeg1)
    }
    return handle
  }

  const node = await startFakeNode(t)
  const runtime = trackRuntime(createAgyRuntime({
    home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0,
  }))
  await runtime.start()
  await node.ready
  const session_id = toPersonaId(SESSION)

  // First RPC: step 1 reads old a.jpg (img2), step 2 reads b.jpg and repairs a.jpg -> img1,
  // step 3 reads new a.jpg (img1 != img3) and must NOT overwrite step 1's failed signature.
  const first = await node.peer.call('session.items', { session_id })
  assert.equal(repairedA, true)
  assert.equal(first.items.find(it => it.seq === 1)?.client_msg_id, undefined)

  // Immediate next RPC without appending any assistant turn: step 1 must recover immediately!
  const second = await node.peer.call('session.items', { session_id })
  assert.equal(second.items.find(it => it.seq === 1)?.client_msg_id, 'relay-1')
  const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
  const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
  assert.deepEqual(saved.inputs.map(i => i.clientMsgId), ['relay-2', 'relay-3'])
  assert.deepEqual(saved.receipts.map(r => r.clientMsgId), ['relay-1'])
})

test('session.interrupt preserves confirmed receipt media tracking across items and watch while clearing pending-only deps', { timeout: 20_000 }, async t => {
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('interrupt-image-2')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  // Part 1: Confirmed receipt survives session.interrupt -> swap, delete, and restore all invalidate immediately.
  const dir = mkdtempSync(join(tmpdir(), 'agy-interrupt-media-'))
  const trackRuntime = cleanupRuntimeDir(t, dir)
  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  const brain = join(agyDir, 'brain', SESSION)
  const logs = join(brain, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const imgPath = join(brain, 'interrupt-photo.jpg')
  writeFileSync(imgPath, jpeg)

  const text = 'Confirmed before interrupt'
  const createdAt = '2026-12-15T08:30:00.000Z'
  const step0 = {
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: createdAt, content: wrap(text),
    media: [{ mime_type: photo.mime, uri: 'interrupt-photo.jpg' }],
  }
  const step1 = {
    step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
    created_at: '2026-12-15T08:30:01.000Z', content: 'Done',
  }
  writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)

  const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const input = { text, images: [photo], clientMsgId: 'relay' }
  qSeed.replace(SESSION, [], [input])
  qSeed.dispatch(SESSION, input, 1, -1)
  assert.deepEqual(await qSeed.reconcile(SESSION, [{ ...step0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
  const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
  const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
  saved.receipts[0].echo = {
    ordinal: 1,
    digest: createHash('sha256').update(JSON.stringify([0, text, createdAt])).digest('hex'),
    textDigest: createHash('sha256').update(text).digest('hex'),
    mediaDigests: [img1Digest],
    paired: true,
  }
  writeFileSync(join(brain, queueFile), JSON.stringify(saved))

  const node = await startFakeNode(t)
  const runtime = trackRuntime(createAgyRuntime({
    home: dir, agyDir, agyBin: 'agy', socketPath: node.path,
    watchPollMs: 40, watchIdleMaxMs: 80, log: () => {}, coldStartGateMs: 0,
  }))
  await runtime.start()
  await node.ready
  const session_id = toPersonaId(SESSION)

  // Warm session.items and subscribe session.watch.
  const initial = await node.peer.call('session.items', { session_id })
  assert.equal(initial.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
  await node.peer.call('session.watch', { session_id, since_seq: initial.to_seq, history: initial.history })

  // Interrupt the session (calls queuedInputs.clear(rawId) while receipt survives).
  await node.peer.call('session.interrupt', { session_id })

  // Swap Image 1 -> Image 2: both session.items and session.watch must drop relay immediately.
  const beforeSwap = node.all('session.items').length
  atomicWrite(imgPath, jpeg2)
  const afterSwap = await node.peer.call('session.items', { session_id })
  assert.equal(afterSwap.items.find(it => it.role === 'user')?.client_msg_id, undefined)
  await until('watch push after interrupt + image swap', () =>
    node.all('session.items').slice(beforeSwap).some(b =>
      b.update === true && !b.reset &&
      (b.items ?? []).some(it => it.role === 'user' && it.seq === 1 && it.client_msg_id === undefined)),
  5_000)

  // Delete image: relay stays absent.
  unlinkSync(imgPath)
  const afterDelete = await node.peer.call('session.items', { session_id })
  assert.equal(afterDelete.items.find(it => it.role === 'user')?.client_msg_id, undefined)

  // Restore Image 1: both session.items and session.watch recover relay immediately.
  const beforeRestore = node.all('session.items').length
  atomicWrite(imgPath, jpeg)
  const afterRestore = await node.peer.call('session.items', { session_id })
  assert.equal(afterRestore.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
  await until('watch push after interrupt + image restore', () =>
    node.all('session.items').slice(beforeRestore).some(b =>
      b.update === true && !b.reset &&
      (b.items ?? []).some(it => it.role === 'user' && it.seq === 1 && it.client_msg_id === 'relay')),
  5_000)

  // Part 2: Pending-only session (no confirmed receipts) deletes watchedDeps on clear().
  const fxPending = nativeQueue(t, 'Pending only', [photo])
  const pendingImg = join(fxPending.brain, 'pending-only.jpg')
  writeFileSync(pendingImg, jpeg2)
  const pendingSteps = [{ ...fxPending.step, content: wrap('Pending only'), media: [{ mime_type: photo.mime, uri: 'pending-only.jpg' }] }]
  assert.equal(await fxPending.q.reconcile(SESSION, pendingSteps, () => false), undefined)
  fxPending.q.clear(SESSION)
  atomicWrite(pendingImg, jpeg)
  assert.deepEqual(fxPending.q.checkTrackedFiles(SESSION), { staleMedia: false, needsReconcile: false, changedSeqs: [] })
})

test('session.unwatch immediately clears pending media projection handoffs with zero leak and zero duplicate re-watch pushes', { timeout: 20_000 }, async t => {
  const wrap = inner => `<USER_REQUEST>\n${inner}\n</USER_REQUEST>`
  const atomicWrite = (target, content) => {
    const tmp = `${target}.tmp-${process.pid}-${Math.random().toString(16).slice(2)}`
    writeFileSync(tmp, content)
    renameSync(tmp, target)
  }
  const jpeg2 = Buffer.concat([jpeg, Buffer.from('unwatch-image-2')])
  const img1Digest = createHash('sha256').update(`${photo.mime}\0${photo.data}`).digest('hex')

  const dir = mkdtempSync(join(tmpdir(), 'agy-unwatch-handoffs-'))
  const trackRuntime = cleanupRuntimeDir(t, dir)
  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  const sessionIds = [
    '11111111-1111-4111-8111-111111111111',
    '22222222-2222-4222-8222-222222222222',
    '33333333-3333-4333-8333-333333333333',
    '44444444-4444-4444-8444-444444444444',
  ]
  const imgPaths = new Map()
  const qSeed = createQueuedInputs(agyDir, { runtime: 'agy', launcher: 'agy', prefix: 'agy-' })
  const createdAt = '2026-12-15T08:40:00.000Z'

  for (const sid of sessionIds) {
    const brain = join(agyDir, 'brain', sid)
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const imgPath = join(brain, 'photo.jpg')
    writeFileSync(imgPath, jpeg)
    imgPaths.set(sid, imgPath)
    const text = `Watched ${sid.slice(0, 8)}`
    const step0 = {
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
      created_at: createdAt, content: wrap(text),
      media: [{ mime_type: photo.mime, uri: 'photo.jpg' }],
    }
    const step1 = {
      step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE',
      created_at: '2026-12-15T08:40:01.000Z', content: 'Ready',
    }
    writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify(step0)}\n${JSON.stringify(step1)}\n`)
    const input = { text, images: [photo], clientMsgId: 'relay' }
    qSeed.replace(sid, [], [input])
    qSeed.dispatch(sid, input, 1, -1)
    assert.deepEqual(await qSeed.reconcile(sid, [{ ...step0, created_at: new Date(Math.floor(input.dispatch.at / 1000) * 1000).toISOString() }], () => false), [])
    const queueFile = readdirSync(brain).find(name => name.startsWith('.persona-queue-'))
    const saved = JSON.parse(readFileSync(join(brain, queueFile), 'utf8'))
    saved.receipts[0].echo = {
      ordinal: 1,
      digest: createHash('sha256').update(JSON.stringify([0, text, createdAt])).digest('hex'),
      textDigest: createHash('sha256').update(text).digest('hex'),
      mediaDigests: [img1Digest],
      paired: true,
    }
    writeFileSync(join(brain, queueFile), JSON.stringify(saved))
  }

  const node = await startFakeNode(t)
  const runtime = trackRuntime(createAgyRuntime({
    home: dir, agyDir, agyBin: 'agy', socketPath: node.path,
    watchPollMs: 500, watchIdleMaxMs: 500, log: () => {}, coldStartGateMs: 0,
  }))
  await runtime.start()
  await node.ready

  for (const sid of sessionIds) {
    const pid = toPersonaId(sid)
    const initial = await node.peer.call('session.items', { session_id: pid })
    assert.equal(initial.items.find(it => it.role === 'user')?.client_msg_id, 'relay')
    await node.peer.call('session.watch', { session_id: pid, since_seq: initial.to_seq, history: initial.history })
    atomicWrite(imgPaths.get(sid), jpeg2)
    const afterSwap = await node.peer.call('session.items', { session_id: pid })
    assert.equal(afterSwap.items.find(it => it.role === 'user')?.client_msg_id, undefined)
    assert.equal(runtime._debugStats().mediaProjectionHandoffCount, 1)
    await node.peer.call('session.unwatch', { session_id: pid })
    assert.equal(runtime._debugStats().mediaProjectionHandoffCount, 0)
  }

  // Wait past the 500ms watch poll interval: map stays empty at 0.
  await new Promise(resolve => setTimeout(resolve, 630))
  assert.equal(runtime._debugStats().mediaProjectionHandoffCount, 0)

  // Re-fetch latest page and re-watch session 1: must emit 0 redundant update:true pushes.
  const s1 = sessionIds[0]
  const pid1 = toPersonaId(s1)
  const latest = await node.peer.call('session.items', { session_id: pid1 })
  assert.equal(latest.items.find(it => it.role === 'user')?.client_msg_id, undefined)
  const beforeRewatch = node.all('session.items').length
  await node.peer.call('session.watch', { session_id: pid1, since_seq: latest.to_seq, history: latest.history })
  await new Promise(resolve => setTimeout(resolve, 650))
  assert.equal(node.all('session.items').length, beforeRewatch, 're-watching after unwatch + fresh items must emit 0 duplicate update:true pushes')

  // Live updates still work after re-watch: restoring Image 1 pushes update:true with relay.
  atomicWrite(imgPaths.get(s1), jpeg)
  await until('re-watched session still pushes subsequent media restore', () =>
    node.all('session.items').slice(beforeRewatch).some(b =>
      b.update === true && !b.reset &&
      (b.items ?? []).some(it => it.role === 'user' && it.seq === 1 && it.client_msg_id === 'relay')),
  5_000)
})

test('resubscribing with a pre-fix content-v3 history cursor triggers a content-v4 history reset for cleaned snapshots', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-history-v4-'))
  const trackRuntime = cleanupRuntimeDir(t, dir)
  const agyDir = join(dir, '.gemini', 'antigravity-cli')
  const logs = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const fused = '<USER_REQUEST>\nCheckContent of persona-context:///snapshot.txt:\n<persona-context>\nSnapshot\n</persona-context>\n</USER_REQUEST>'
  writeFileSync(join(logs, 'transcript_full.jsonl'), JSON.stringify({
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: '2026-12-15T08:00:00.000Z', content: fused,
  }) + '\n')

  const node = await startFakeNode(t)
  const runtime = trackRuntime(createAgyRuntime({ home: dir, agyDir, agyBin: 'agy', socketPath: node.path, log: () => {}, coldStartGateMs: 0 }))
  await runtime.start()
  await node.ready

  const session_id = toPersonaId(SESSION)
  const page = await node.peer.call('session.items', { session_id })
  assert.match(page.history, /:content-v4:/)
  assert.equal(page.items[0].text, 'Check')

  const oldHistory = page.history.replace(':content-v4:', ':content-v3:')
  assert.notEqual(oldHistory, page.history)
  const before = node.all('session.items').length
  await node.peer.call('session.watch', { session_id, since_seq: 1, history: oldHistory })
  await until('content-v4 reset emitted for stale content-v3 cursor', () =>
    node.all('session.items').slice(before).some(m => m.history === page.history), SLOW)
})

test('cold queue reconciles already-exported zero-separator fused trailing snapshot echoes across restart', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  const recovery = '<persona-context kind="compaction-recovery" checkpoint="cp-1">\nEarlier work\n</persona-context>'
  const snapshot = '<persona-context>\nLive task snapshot\n</persona-context>'
  await queue('Check queue handoff', 'fused-q', { context: `${recovery}\n\n${snapshot}` })
  await call('session.queue.send_now')
  await until('queued follow-up sent with context', () => history.prompts().length === 2, SLOW)
  const sentBlocks = fx.calls().filter(c => c.method === 'session/prompt')[1].params.prompt
  assert.deepEqual(sentBlocks, [
    { type: 'text', text: 'Check queue handoff' },
    { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: `${recovery}\n\n${snapshot}` } },
  ])

  await fx.runtime.stop()
  // Simulate an already-exported native agy 1.5.14 record where [text, resource] was fused with no separator.
  history.input(`<USER_REQUEST>\nCheck queue handoffContent of persona-context:///snapshot.txt:\n${snapshot}\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>`)
  history.reply('All clear')
  await fx.restart()

  assert.equal(fx.row().queued, undefined)
  assert.equal(fx.row().queued_unconfirmed, undefined)
  assert.equal(fx.row().turn_error, undefined)
  const users = (await call('session.items')).items.filter(item => item.role === 'user')
  assert.deepEqual(users.at(-1).text, 'Check queue handoff')
  assert.equal(users.at(-1).client_msg_id, 'fused-q')
  assert.equal(users.at(-1).queued, true)
})

test('cold queue reconciles supervision and native JPEG echoes without IDs and preserves the unsent photo', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  const path = join(fx.agyDir, 'brain', SESSION, 'photo one.jpg')
  writeFileSync(path, jpeg)
  const media = [{ mime_type: photo.mime, uri: pathToFileURL(path).href }]
  await queue('Check progress', 'supervision', { context: 'Supervision update' })
  await queue('Compare this', 'caption', { images: [photo] })
  await queue('', 'fresh', { images: [photo] })
  await call('session.queue.send_now')
  await until('supervision sent', () => history.prompts().length === 2, SLOW)
  await call('session.queue.send_now')
  await until('caption sent', () => history.prompts().length === 3, SLOW)
  await fx.runtime.stop()
  history.input('Check progress')
  history.input('Compare this', undefined, media)
  history.reply('Compared')
  await fx.restart()
  assert.deepEqual(fx.row().queued, [''])
  assert.equal(fx.row().turn_error, undefined)
  const snapshot = () => JSON.parse(readFileSync(journal(), 'utf8'))
  assert.deepEqual(snapshot().inputs.map(i => [i.clientMsgId, i.images, i.dispatch]), [['fresh', [photo], undefined]])
  assert.deepEqual(snapshot().receipts.map(r => r.clientMsgId), ['supervision', 'caption'])
  await call('session.queue.send_now')
  await until('photo-only input written', () => history.prompts().length === 4, SLOW)
  assert.deepEqual(fx.calls().filter(c => c.method === 'session/prompt').at(-1).params.prompt,
    [{ type: 'image', mimeType: photo.mime, data: photo.data }])
  await fx.runtime.stop()
  history.input('', undefined, [{ ...media[0], uri: 'photo one.jpg' }])
  history.reply('Received')
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(snapshot().receipts.map(r => r.clientMsgId), ['supervision', 'caption', 'fresh'])
  await call('session.send', { text: '', client_msg_id: 'fresh', images: [photo] })
  assert.equal(history.prompts().length, 4)
})

test('mismatched native bytes require review while a fresh row can resume and steer independently', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Review', 'old', { images: [photo], context: 'Private context' })
  await queue('Resume', 'next')
  await call('session.queue.send_now')
  await until('first steer written', () => history.prompts().length === 2, SLOW)
  const other = Buffer.concat([jpeg, Buffer.from('different')])
  history.input('Review', undefined, [{ mime_type: photo.mime, data: other.toString('base64') }])
  await fx.restart()
  assert.deepEqual(fx.row().queued_unconfirmed, [0])
  assert.equal(fx.row().turn_error, undefined)
  await call('session.queue.send_now')
  await until('next input resumed', () => history.prompts().length === 3, SLOW)
  await queue('Steer', 'steer')
  await call('session.queue.send_now')
  await until('fresh steer written', () => history.prompts().length === 4, SLOW)
  await until('only unknown remains', () => fx.row()?.queued?.length === 1)
  assert.deepEqual(fx.row().queued, ['Review'])
  await assert.rejects(call('session.queue.send_now'), { code: 'echo_unconfirmed' })
  await assert.rejects(call('session.send', { text: 'Review', client_msg_id: 'old' }),
    { code: 'echo_unconfirmed', data: { delivered: 'unknown' } })
  await queue('Retained', 'tail', { images: [photo] })
  const expected_queue = ['Review', 'Retained']
  await assert.rejects(call('session.queue.edit', { keep: [1], expected_queue, expected_unconfirmed: [1] }), { code: 'queue_changed' })
  assert.deepEqual(fx.rejections, [
    rejection('send_now', 'echo_unconfirmed', 'no_sendable_head', 1),
    rejection('send', 'echo_unconfirmed', 'pending_dispatch', 1),
    rejection('edit_queue', 'queue_changed', 'stale_snapshot', 2),
  ])
  assert.deepEqual(await call('session.queue.edit', { keep: [1], expected_queue, expected_unconfirmed: [0] }), {
    queue: ['Review', 'Retained'], images: [[photo], [photo]],
  })
  history.input('Resume', 'next')
  history.input('Steer', 'steer')
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Retained'])
  assert.equal(fx.row().queued_unconfirmed, undefined)
  await assert.rejects(call('session.send', { text: 'Review', client_msg_id: 'old' }), { code: 'cancelled' })
  assert.deepEqual(history.prompts(), ['Opening turn', 'Review', 'Resume', 'Steer'])
})

test('cold queue isolates uncertain dispatch until a matching native export arrives', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Opening turn', 'repeat')
  await queue('Do this later', 'later')
  history.reply('Ready')
  history.respond(0)
  await until('head written without native echo', () => history.prompts().length === 2, SLOW)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Opening turn', 'Do this later'])
  assert.equal(fx.row().turn_error, undefined)
  assert.deepEqual(fx.row().queued_unconfirmed, [0])
  // Prime the rolling history cache before the late native append.
  assert.equal((await call('session.items')).items.filter(item => item.role === 'user').length, 1)
  await assert.rejects(call('session.send', { text: 'Opening turn', client_msg_id: 'repeat' }),
    { code: 'echo_unconfirmed', data: { delivered: 'unknown' } })
  await queue('Do this last', 'last')
  assert.deepEqual(history.prompts(), ['Opening turn', 'Opening turn'])
  history.input('Opening turn', 'repeat')
  await call('session.items')
  await until('late export reconciled without another restart', () => fx.row()?.queued?.[0] === 'Do this later', SLOW)
  await assert.rejects(call('session.queue.edit', {
    keep: [1, 2], expected_queue: ['Opening turn', 'Do this later', 'Do this last'], expected_unconfirmed: [0],
  }), { code: 'queue_changed' })
  await call('session.send_unseen', { text: 'Opening turn', client_msg_id: 'repeat' })
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Do this later', 'Do this last'])
  assert.deepEqual(history.prompts(), ['Opening turn', 'Opening turn'])
})

// Antigravity left two characters nobody sees out of what it recorded, and the queue stayed paused through every restart.
test('a queue that an older version left paused goes on by itself after the update', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Check the \u200b\u200bbuild log.', 'stuck')
  history.reply('Ready')
  history.respond(0)
  await until('it was written', () => history.prompts().length === 2, SLOW)
  await fx.runtime.stop()
  history.input('Check the build log.')
  history.reply('The build passed.')
  await fx.restart()
  await call('session.items')
  await until('nothing is queued any more', () => fx.row() && !fx.row().queued && !fx.row().queued_unconfirmed, SLOW)
  await call('session.send', { assistant: true, text: 'And the tests?', client_msg_id: 'next' })
  await until('the next one runs', () => history.prompts().length === 3, SLOW)
  assert.deepEqual(history.prompts().slice(1), ['Check the \u200b\u200bbuild log.', 'And the tests?'], 'nothing was sent twice')
})

// A queued message that leads with a quote (`> ` lines, as the apps send "Quote") and lost its write receipt clears once
// the native export shows what was written, with or without its client_msg_id.
for (const withId of [true, false]) {
  test(`a quoted message in doubt clears when its native export arrives (${withId ? 'with' : 'without'} client_msg_id)`, async t => {
    const { fx, history, call, queue } = await heldQueue(t)
    const quoted = '> Summary: the **garden** plan is settled as of **2026-01-15**, but the budget is still open\n' +
      '> 总结：“花园”计划——截至 **2026-01-15** 已经定了，预算还没定，也…\n\nWhat do you make of this?' // i18n-ignore: synthetic quoted reply
    await queue(quoted, 'quoted')
    await queue('Do this later', 'later')
    history.reply('Ready')
    history.respond(0)
    await until('head written without native echo', () => history.prompts().length === 2, SLOW)
    await fx.restart()
    assert.deepEqual(fx.row().queued_unconfirmed, [0])
    const sent = history.prompts().at(-1)
    assert.equal(sent, quoted, 'written as queued')
    history.input(sent, withId ? 'quoted' : undefined)
    await call('session.items')
    await until('the quoted message confirmed', () => fx.row()?.queued?.[0] === 'Do this later' && !fx.row()?.queued_unconfirmed, SLOW)
  })
}

test('cold queue refuses to replay a steered prompt when a different ID echoes the same text', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('Same text', 'steered')
  await call('session.queue.send_now')
  await until('steer written', () => history.prompts().length === 2, SLOW)
  history.input('Same text', 'different')
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Same text'])
  await assert.rejects(call('session.queue.send_now'), { code: 'echo_unconfirmed' })
  assert.deepEqual(history.prompts(), ['Opening turn', 'Same text'])
})

for (const path of ['steer', 'handoff']) {
  test(`a lost ${path} write receipt cannot dispatch the same head again`, async t => {
    const { fx, history, call, queue } = await heldQueue(t)
    await queue('Do once', 'once')
    const write = AgyAcpClient.prototype._send
    let lose = true
    t.mock.method(AgyAcpClient.prototype, '_send', function (request) {
      const result = write.call(this, request)
      if (request.method === 'session/prompt' && lose) {
        lose = false
        throw new Error('Lost the write receipt')
      }
      return result
    })
    if (path === 'steer') {
      await call('session.queue.send_now')
      await until('steered head reached ACP', () => history.prompts().length === 2, SLOW)
    }
    history.reply('Done')
    history.respond(0)
    // The companion can go idle before the child reads the last write from the pipe.
    await until('handoff or duplicate', () => {
      const count = history.prompts().length
      return count > 2 || count === 2 && fx.runtime.idle()
    }, SLOW)
    assert.deepEqual(history.prompts(), ['Opening turn', 'Do once'])
    await assert.rejects(call('session.queue.send_now'), { code: 'echo_unconfirmed' })
    history.input('Do once', 'once')
    await call('session.items')
    await until('late input confirmed', () => !fx.row()?.queued, SLOW)
  })
}

// A pipe that closed before the client handled the process's exit refuses the write. That input certainly never went
// in, so it stays an ordinary queued message instead of one in doubt that only a native echo could clear.
for (const path of ['steer', 'handoff']) {
  test(`a ${path} refused before the write leaves the head sendable`, async t => {
    const { fx, history, call, queue } = await heldQueue(t)
    await queue('Do once', 'once')
    const prompt = AgyAcpClient.prototype.call
    let refuse = true
    t.mock.method(AgyAcpClient.prototype, 'call', function (method, ...args) {
      if (method !== 'session/prompt' || !refuse || !this.proc) return prompt.call(this, method, ...args)
      refuse = false
      // The pipe is already closed; the exit has not been handled yet.
      const stdin = this.proc.stdin
      Object.defineProperty(stdin, 'writable', { value: false, configurable: true })
      return prompt.call(this, method, ...args).finally(() => delete stdin.writable)
    })
    if (path === 'steer') {
      await call('session.queue.send_now')
      await until('steer refused', () => !refuse, SLOW)
    }
    history.reply('Done')
    history.respond(0)
    if (path === 'handoff') await until('handoff refused', () => !refuse, SLOW)
    await until('head settled', () => history.prompts().length > 1 || fx.runtime.idle(), SLOW)
    assert.equal(fx.row()?.queued_unconfirmed, undefined, 'not in doubt')
    if (history.prompts().length === 1) await call('session.queue.send_now')
    await until('head written', () => history.prompts().length === 2, SLOW)
    assert.deepEqual(history.prompts(), ['Opening turn', 'Do once'])
  })
}

test('Send Now logs only the busy or orchestrator guard on a recovered queue', async t => {
  const { fx, call, queue } = await heldQueue(t)
  await queue('Private prompt', 'private', { orchestrator: { planner: 'test-model' } })
  await fx.runtime.stop()
  const db = new DatabaseSync(join(fx.agyDir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 1, ?, ?, ?)').run(
    SESSION, 'CASCADE_RUN_STATUS_RUNNING', 'Private title', JSON.stringify([`file://${fx.dir}`]), new Date().toISOString())
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'busy' })
  db.exec("UPDATE conversation_summaries SET status = 'CASCADE_RUN_STATUS_IDLE'")
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed' })
  assert.deepEqual(fx.rejections, [
    rejection('send_now', 'agy_prompt_busy', 'live_work', 1),
    rejection('send_now', 'queue_changed', 'orchestrator_key', 1),
  ])
})

test('cold queue preserves input for editing without serializing the original execution context', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  const image = { mime: 'image/png', data: 'aW1hZ2U=' }
  await queue('Plain head', 'plain')
  await queue('Keep the input', 'private', {
    env: { EXAMPLE: 'ephemeral-value' }, context: 'ephemeral-context', images: [image],
  })
  assert.equal(statSync(journal()).mode & 0o777, 0o600)
  assert.doesNotMatch(readFileSync(journal(), 'utf8'), /ephemeral/)
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(fx.rejections, [rejection('send_now', 'queue_changed', 'review_key', 2)])
  assert.deepEqual(await call('session.queue.edit', { keep: [] }), {
    queue: ['Plain head', 'Keep the input'], images: [null, [image]],
  })
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('routine Assistant env and native channel produce a fingerprint and Send Now recovers', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  // The node injects a session-scoped Assistant environment and native channel on every send.
  // Env values never reach the journal and the ACP layer rebuilds the worker env on spawn, so
  // this ordinary dimension must not veto recovery (the write/context authority keys still do).
  await queue('With runtime env', 'env-one', {
    env: { PERSONA_SPACE: 'assistant-space', PERSONA_ASSISTANT_BIN: '/tmp/persona-bin', PATH: '/usr/bin' },
    channel: { id: 'native', auth_mode: 'oauth' },
  })
  await queue('Second plain', 'env-two')
  await until('both queued before shutdown', () => fx.row()?.queued?.length === 2)
  const snapshot = () => JSON.parse(readFileSync(journal(), 'utf8'))
  assert.ok(snapshot().inputs.every(i => typeof i.resumeKey === 'string' && i.resumeKey.length === 64))
  assert.doesNotMatch(readFileSync(journal(), 'utf8'), /assistant-space|persona-bin/)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['With runtime env', 'Second plain'])
  await call('session.queue.send_now')
  await until('env-bearing head resumed', () => history.prompts().length === 2, SLOW)
  history.input('With runtime env')
  history.reply('Env ok')
  history.respond(1)
  await until('second head resumed', () => history.prompts().length === 3, SLOW)
  history.input('Second plain')
  history.reply('Plain ok')
  history.respond(2)
  await until('queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'With runtime env', 'Second plain'])
})

test('legacy keyless journal entries migrate on explicit Send Now once the Node boundary is off', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  await queue('Legacy one', 'legacy-one')
  await queue('Legacy two', 'legacy-two')
  await until('both queued before shutdown', () => fx.row()?.queued?.length === 2)
  // Reproduce journals written before routine Assistant settings earned a resume key: strip every key.
  await fx.runtime.stop()
  const path = journal()
  const legacy = JSON.parse(readFileSync(path, 'utf8'))
  assert.ok(legacy.inputs.length === 2)
  for (const input of legacy.inputs) delete input.resumeKey
  writeFileSync(path, JSON.stringify(legacy))
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Legacy one', 'Legacy two'])
  // ma-review P1: a missing key may hide unpersisted env/authority, so with no Node policy record
  // the explicit Send Now stays fail-closed instead of migrating blindly.
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(fx.rejections, [rejection('send_now', 'queue_changed', 'keyless_boundary_unknown', 2)])
  assert.deepEqual(history.prompts(), ['Opening turn'])
  // The Node's persisted record proves the write boundary is off; the owner's next Send Now migrates.
  mkdirSync(join(fx.dir, '.persona'), { recursive: true })
  writeFileSync(join(fx.dir, '.persona', 'write-boundary.json'),
    JSON.stringify({ manager_id: 'm', write_boundary: {} }), { mode: 0o600 })
  await call('session.queue.send_now')
  await until('legacy head sent after migration', () => history.prompts().length === 2, SLOW)
  history.input('Legacy one')
  history.reply('One')
  history.respond(1)
  await until('legacy second sent', () => history.prompts().length === 3, SLOW)
  history.input('Legacy two')
  history.reply('Two')
  history.respond(2)
  await until('legacy queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Legacy one', 'Legacy two'])
})

test('interleaved historical review and keyless context queues drain when the Node boundary is off', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  // Reproduce the live 08fa5e8b journal shape: keyless plain entries, #34537 review markers
  // (many produced by the Node's per-send context snapshot), interleaved in FIFO order.
  const envelope = kind => `<persona-context kind="message-source" title="">{"kind":"${kind}"}</persona-context>\n`
  const texts = [
    envelope('supervision') + 'plain one',
    envelope('supervision') + 'plain two',
    envelope('conversation') + 'plain three',
    envelope('supervision') + 'review one',
    envelope('conversation') + 'review two',
    envelope('supervision') + 'plain four',
    envelope('supervision') + 'review three',
  ]
  for (let i = 0; i < texts.length; i++) await queue(texts[i], `mix-${i}`)
  await until('all queued before shutdown', () => fx.row()?.queued?.length === texts.length)
  await fx.runtime.stop()
  const path = journal()
  const data = JSON.parse(readFileSync(path, 'utf8'))
  assert.equal(data.inputs.length, texts.length)
  // Force the exact field pattern observed on the production journal (P/R interleaving).
  const pattern = ['P', 'P', 'P', 'R', 'R', 'P', 'R']
  data.inputs.forEach((input, i) => {
    if (pattern[i] === 'P') delete input.resumeKey
    else input.resumeKey = 'persona-resume-review:v1'
  })
  writeFileSync(path, JSON.stringify(data))
  await fx.restart()
  assert.deepEqual(fx.row().queued, texts)
  // With no Node policy record the first review marker locks the whole queue (fail closed).
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(history.prompts(), ['Opening turn'])
  // The Node's persisted off boundary is the authority gate; every interleaved entry drains in order.
  mkdirSync(join(fx.dir, '.persona'), { recursive: true })
  writeFileSync(join(fx.dir, '.persona', 'write-boundary.json'),
    JSON.stringify({ manager_id: 'm', write_boundary: {} }), { mode: 0o600 })
  await call('session.queue.send_now')
  for (let i = 0; i < texts.length; i++) {
    await until(`mixed prompt ${i + 1} sent`, () => history.prompts().length === i + 2, SLOW)
    history.input(texts[i])
    history.reply(`mixed reply ${i}`)
    history.respond(i + 1)
  }
  await until('mixed queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', ...texts])
})

test('historical mixed queues recover from the persisted off write-boundary without a Node resume block', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  // The fixture home is fx.dir; personad writes the node policy record under <home>/.persona.
  const personaDir = join(fx.dir, '.persona')
  mkdirSync(personaDir, { recursive: true })
  const boundaryFile = join(personaDir, 'write-boundary.json')
  const envelope = kind => `<persona-context kind="message-source" title="">{"kind":"${kind}"}</persona-context>\n`
  const texts = [envelope('supervision') + 'off one', envelope('conversation') + 'off two', envelope('supervision') + 'off three']
  for (let i = 0; i < texts.length; i++) await queue(texts[i], `off-${i}`)
  await until('queued', () => fx.row()?.queued?.length === texts.length)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  data.inputs[1].resumeKey = 'persona-resume-review:v1'
  delete data.inputs[2].resumeKey
  writeFileSync(journal(), JSON.stringify(data))
  // The live machine record is {"write_boundary":{}} (mode absent => off).
  writeFileSync(boundaryFile, JSON.stringify({ manager_id: 'm', write_boundary: {}, updated_at: new Date().toISOString() }), { mode: 0o600 })
  await fx.restart()
  // No `resume` field is sent by an older/current Node path: the persisted record is the gate.
  await call('session.queue.send_now')
  for (let i = 0; i < texts.length; i++) {
    await until(`off prompt ${i + 1} sent`, () => history.prompts().length === i + 2, SLOW)
    history.input(texts[i])
    history.reply(`off reply ${i}`)
    history.respond(i + 1)
  }
  await until('off queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', ...texts])
})

test('a persisted enabled write boundary keeps historical review queues gated', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  const personaDir = join(fx.dir, '.persona')
  mkdirSync(personaDir, { recursive: true })
  await queue('Protected one', 'prot-1', { context: 'live snapshot', assistant_write_boundary: false, assistant_write_generation: 7 })
  await until('queued', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  assert.equal(data.inputs[0].resumeKey, 'persona-resume-review:v1')
  writeFileSync(journal(), JSON.stringify(data))
  // An enabled/confirm boundary record must fail closed even though the journal marker is opaque.
  writeFileSync(join(personaDir, 'write-boundary.json'), JSON.stringify({
    manager_id: 'm', write_boundary: { mode: 'enforce', ossandbox: false },
  }), { mode: 0o600 })
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('a failed whole-queue migration does not persist upgraded keys before the blocking entry is edited away', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  const personaDir = join(fx.dir, '.persona')
  mkdirSync(personaDir, { recursive: true })
  // Two historical review heads followed by an un-recoverable orchestrator tail.
  await queue('Review head one', 'partial-one')
  await queue('Review head two', 'partial-two')
  await queue('Orchestrator tail', 'partial-three', { orchestrator: { planner: 'p' } })
  await until('three queued before shutdown', () => fx.row()?.queued?.length === 3)
  await fx.runtime.stop()
  const path = journal()
  const data = JSON.parse(readFileSync(path, 'utf8'))
  assert.equal(data.inputs.length, 3)
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  data.inputs[1].resumeKey = 'persona-resume-review:v1'
  data.inputs[2].resumeKey = 'persona-resume-review:orchestrator:v1'
  writeFileSync(path, JSON.stringify(data))
  // The Node record currently proves the boundary is off, so the first two heads are eligible.
  writeFileSync(join(personaDir, 'write-boundary.json'),
    JSON.stringify({ manager_id: 'm', write_boundary: {} }), { mode: 0o600 })
  await fx.restart()
  // The orchestrator tail fails the all-or-nothing validation; nothing is dispatched.
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(history.prompts(), ['Opening turn'])
  // Remove only the blocking tail through queue.edit, exactly as the UI recovery path does.
  await call('session.queue.edit', { keep: [0, 1] })
  // The earlier review markers must survive the failed migration and the edit persistence.
  const afterEdit = JSON.parse(readFileSync(path, 'utf8'))
  assert.equal(afterEdit.inputs.length, 2)
  assert.equal(afterEdit.inputs[0].resumeKey, 'persona-resume-review:v1')
  assert.equal(afterEdit.inputs[1].resumeKey, 'persona-resume-review:v1')
  // If the off proof is later revoked (boundary enabled) and the companion restarts, the two heads
  // must still be review-gated rather than accepted as fingerprints migrated during the failed pass.
  writeFileSync(join(personaDir, 'write-boundary.json'),
    JSON.stringify({ manager_id: 'm', write_boundary: { mode: 'enforce' } }), { mode: 0o600 })
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('the write-boundary record resolves through PERSONA_HOME like the Node state directory', async t => {
  const customRoot = join(tmpdir(), `agy-custom-home-${process.pid}-${Date.now()}`)
  mkdirSync(customRoot, { recursive: true })
  t.after(() => rmSync(customRoot, { recursive: true, force: true }))
  // The fixture passes env to createAgyRuntime; identity.stateDir honors PERSONA_HOME. The default
  // fixture home record below says enforce (the old hard-coded path), while the PERSONA_HOME root the
  // Node actually writes says off and must be the one read.
  const fx = await startFixture(t, {}, { env: { PERSONA_HOME: customRoot } })
  const history = heldPromptExport(fx)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('first prompt held by ACP', () => history.prompts().length === 1, SLOW)
  history.input('Opening turn')
  const brain = join(fx.agyDir, 'brain', SESSION)
  const journal = () => join(brain, readdirSync(brain).find(name => name.startsWith('.persona-queue-')))
  // Wrong-root record (must not be read): enforce under the fixture home's default state root.
  mkdirSync(join(fx.dir, '.persona'), { recursive: true })
  writeFileSync(join(fx.dir, '.persona', 'write-boundary.json'),
    JSON.stringify({ manager_id: 'm', write_boundary: { mode: 'enforce' } }), { mode: 0o600 })
  // Correct PERSONA_HOME record: off.
  writeFileSync(join(customRoot, 'write-boundary.json'),
    JSON.stringify({ manager_id: 'm', write_boundary: {} }), { mode: 0o600 })
  await call('session.send', { assistant: true, text: 'Custom root head', client_msg_id: 'custom-1' })
  await until('custom-root head queued', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  writeFileSync(journal(), JSON.stringify(data))
  await fx.restart()
  await call('session.queue.send_now')
  await until('head recovered via PERSONA_HOME off record', () => history.prompts().length === 2, SLOW)
  history.input('Custom root head')
  history.reply('Ok')
  history.respond(1)
  await until('custom-root queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Custom root head'])
  rmSync(customRoot, { recursive: true, force: true })
})

test('a stored resumeKey that no longer matches current settings still refuses Send Now for review', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  await queue('Settings drifted', 'drift-one')
  await until('queued before shutdown', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const path = journal()
  const data = JSON.parse(readFileSync(path, 'utf8'))
  assert.match(data.inputs[0].resumeKey, /^[0-9a-f]{64}$/)
  data.inputs[0].resumeKey = '0'.repeat(64) // A different settings/authority fingerprint.
  writeFileSync(path, JSON.stringify(data))
  await fx.restart()
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed', data: { delivered: 'none' } })
  assert.deepEqual(fx.rejections, [rejection('send_now', 'queue_changed', 'fingerprint_mismatch', 1)])
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('the original six-element #31491 fingerprint stays valid after the seven-element upgrade', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  await queue('Old fingerprint entry', 'old-key-one')
  await until('queued before shutdown', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const path = journal()
  const data = JSON.parse(readFileSync(path, 'utf8'))
  const { createHash } = await import('node:crypto')
  const { readFileSync: rf } = await import('node:fs')
  const sessionState = JSON.parse(rf(join(fx.agyDir, 'brain', SESSION, '.persona-session.json'), 'utf8'))
  // restoreQueue rebuilds params without effort; the fingerprint falls back to the mode the fake
  // ACP reports (its fixed thought_level is "medium"). Model is absent -> JSON null.
  const legacy = createHash('sha256')
    .update(JSON.stringify([sessionState.cwd, true, '', 'default', null, 'medium']))
    .digest('hex')
  assert.match(legacy, /^[0-9a-f]{64}$/)
  data.inputs[0].resumeKey = legacy
  writeFileSync(path, JSON.stringify(data))
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Old fingerprint entry'])
  // The old encoding must be accepted without a Node resume block and canonicalized to the new one.
  await call('session.queue.send_now')
  await until('old-fingerprint head sent', () => history.prompts().length === 2, SLOW)
  history.input('Old fingerprint entry')
  history.reply('Recovered')
  history.respond(1)
  await until('queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Old fingerprint entry'])
})

test('cold queue returns main Assistant inputs for a fresh node request in order', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  // The node includes its write policy even when the boundary is currently disabled.
  const policy = { assistant_write_boundary: false, assistant_write_generation: 1 }
  await queue('First task', 'one', policy)
  await queue('Second task', 'two', policy)
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['First task', 'Second task'])
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed' })
  // Edit returns one input to the composer at a time. The first refreshed input must wait
  // behind the second until both requests have current authority.
  const fresh = { ...policy, assistant_write_generation: 2 }
  const first = (await call('session.queue.edit', { keep: [1] })).queue[0]
  await queue(first, 'fresh-one', fresh)
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed' })
  const second = (await call('session.queue.edit', { keep: [1] })).queue[0]
  await queue(second, 'fresh-two', fresh)
  assert.deepEqual(history.prompts(), ['Opening turn'])
  await call('session.queue.send_now')
  await until('first fresh request', () => history.prompts().length === 2, SLOW)
  history.input(first, 'fresh-one')
  history.reply('Done')
  history.respond(1)
  await until('second fresh request', () => history.prompts().length === 3, SLOW)
  history.input(second, 'fresh-two')
  history.reply('Done')
  history.respond(2)
  await until('both requests settled', () => fx.runtime.idle(), SLOW)
  await fx.restart()
  assert.deepEqual(history.prompts(), ['Opening turn', 'First task', 'Second task'])
  assert.equal(fx.row().queued, undefined)
  const users = (await call('session.items')).items.filter(item => item.role === 'user')
  assert.deepEqual(users.slice(1).map(item => [item.text, item.client_msg_id]),
    [['First task', 'fresh-one'], ['Second task', 'fresh-two']])
})

test('cold queue never acknowledges a failed write, edits only after commit and checks storage before ACP', async t => {
  const { fx, history, call, queue, blockWrites } = await heldQueue(t)
  await queue('Keep the head', 'first')
  await queue('Keep the tail', 'second')
  const restore = blockWrites()
  const failure = { code: 'queue_unavailable', data: { delivered: 'none' } }
  await assert.rejects(call('session.send', { text: 'No receipt', client_msg_id: 'failed' }), failure)
  await assert.rejects(call('session.queue.edit', { keep: [1] }), failure)
  assert.deepEqual(fx.rejections, [
    rejection('send', 'queue_unavailable', 'checkpoint_error', 2),
    rejection('edit_queue', 'queue_unavailable', 'checkpoint_error', 2),
  ])
  history.reply('Done')
  history.respond(0)
  await until('failed head stopped without draining the tail', () => fx.runtime.idle() && fx.row()?.turn_error, SLOW)
  assert.deepEqual(fx.row().queued, ['Keep the head', 'Keep the tail'])
  assert.deepEqual((await call('session.items')).items.filter(i => i.role === 'user').map(i => i.text), ['Opening turn'])
  restore()
  await fx.restart()
  assert.deepEqual(fx.row().queued, ['Keep the head', 'Keep the tail'])
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('a failed queue clear still cancels the active prompt and parks the remaining input', async t => {
  const { fx, history, call, queue, blockWrites } = await heldQueue(t)
  await queue('Keep pending', 'pending')
  const restore = blockWrites()
  await assert.rejects(call('session.interrupt'), { code: 'queue_unavailable' })
  await until('ACP cancellation requested', () => fx.calls().some(c => c.method === 'session/cancel'), SLOW)
  await until('paused with the pending input', () => fx.runtime.idle() && fx.row()?.queued?.[0] === 'Keep pending', SLOW)
  restore()
  await call('session.interrupt')
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('cold queue rejects a symlink even if the target contains a valid backup', { skip: process.platform === 'win32' }, async t => {
  const { fx, call, queue, journal } = await heldQueue(t)
  await queue('Keep this input', 'one')
  const path = journal()
  const backup = join(fx.dir, 'backup')
  renameSync(path, backup)
  symlinkSync(backup, path)
  await fx.restart()
  assert.equal(fx.row().queued, undefined)
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_unavailable' })
  await assert.rejects(call('session.send', { text: 'A new request' }), { code: 'queue_unavailable' })
  assert.deepEqual(fx.rejections, Array(2).fill(rejection('check_queue', 'queue_unavailable', 'unreadable_snapshot', 0)))
  assert.match(readFileSync(backup, 'utf8'), /Keep this input/)
})

test('cold queue never overwrites a journal it cannot read', async t => {
  const { fx, history, call, queue, journal } = await heldQueue(t)
  await queue('Unrecoverable', 'saved')
  const path = journal()
  const original = readFileSync(path, 'utf8')
  const future = JSON.stringify({ ...JSON.parse(original), version: 42 })
  writeFileSync(path, future)
  await fx.restart()
  assert.ok(fx.row().turn_error)
  await assert.rejects(call('session.send', { text: 'Do not overwrite' }), { code: 'queue_unavailable' })
  assert.equal(readFileSync(path, 'utf8'), future)
  // A compatible backup can be restored without restarting or resubmitting from the client.
  writeFileSync(path, original)
  assert.deepEqual(await call('session.queue.edit', { keep: [] }), { queue: ['Unrecoverable'] })
  await until('storage error cleared', () => !fx.row()?.turn_error, SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn'])
})

test('settling successive foregrounds retains one passive ACP request for the session', async () => {
  const client = new AgyAcpClient()
  const writes = []
  const proc = client.proc = {}
  client.ready = true
  client._send = request => writes.push(request)
  const session = new PromptSession(client, SESSION)
  const run = continuing => session.run([], {
    cancelled: () => false, continuing,
    startSteering: send => {
      send([], { onSent() {} })
      send([], { onSent() {} })
    },
    stopSteering() {},
    drain: () => false,
  })

  for (const continuing of [false, true, true]) {
    const result = run(continuing)
    session.settle()
    assert.deepEqual(await result, { semantic: true })
    assert.deepEqual([...client.pending.keys()], [writes[0].id])
  }
  client._onMessage({ id: writes[0].id, result: { stopReason: 'end_turn' } }, proc)
  await until('the passive request retires', () => !session.open)
  assert.equal(client.pending.size, 0)
})

test('a late reply to the held first ACP prompt cannot settle or displace the handed-off queue head', async (t) => {
  const fx = await startFixture(t, {}, { promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20 })
  const history = heldPromptExport(fx)
  const send = (text, steer) => fx.n.peer.call('session.send', {
    session_id: fx.pid, assistant: true, text, steer, client_msg_id: text,
  })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Initial request' })
  await until('initial request written', () => history.prompts().length === 1)
  await send('First interjection', true)
  await send('Second interjection', true)
  await until('both interjections written', () => history.prompts().length === 3)
  assert.equal((await send('First queued message')).queued, true)
  assert.equal((await send('Second queued message')).queued, true)

  const initial = ['Initial request', 'First interjection', 'Second interjection']
  initial.forEach(history.input)
  history.reply('Reply after the interjections.')
  await until('semantic completion hands off the first head', () => history.prompts().length === 4)
  assert.deepEqual(history.prompts(), [...initial, 'First queued message'])

  history.input('First queued message')
  history.reply('Reply to the first head.')
  history.respond(3)
  await until('its own reply hands off the next head with the first ACP request still open', () => history.prompts().length === 5)
  const ordered = [...initial, 'First queued message', 'Second queued message']
  assert.deepEqual(history.prompts(), ordered)

  history.respond(0, { code: -32000, message: 'Invalid session for the initial request' })
  fx.pushUpdate({ sessionUpdate: 'session_info_update', title: 'Reply barrier' })
  await until('the worker processed the late reply', () => fx.row()?.title === 'Reply barrier')
  assert.equal(fx.row().status, 'working')
  assert.equal(fx.row().turn_error, undefined)
  assert.equal(fx.row().queued, undefined)
  assert.deepEqual(history.prompts(), ordered)
  await assert.rejects(fx.n.peer.call('session.queue.send_now', { session_id: fx.pid }), { code: 'nothing_queued' })

  history.input('Second queued message')
  history.reply('Reply to the second head.')
  await until('the second head settles', () => fx.row()?.status === 'done' && history.marker())
  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid, limit: 50 })).items
  for (const text of ordered.slice(1)) {
    assert.deepEqual(items.filter(item => item.role === 'user' && item.text === text).map(item => item.client_msg_id), [text])
  }
  assert.equal(fx.calls().filter(call => call.method === 'initialize').length, 1)
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
})

// #32474: background work holds the native request open and the message cannot join it. The refusal says so
// (reason background_tasks, which the node words with the session's background tasks) and is not a failed turn, and
// the Persona message leaves the queue: the hub keeps it and sends it again once the work ends.
test('incompatible queue heads are refused for background work and left to the hub while the native prompt stays open', async (t) => {
  for (const [boundary, change, rpc] of [
    ['model', { model: 'other-model' }, 'session/set_model'],
    ['permission mode', { mode: 'plan' }, 'session/set_mode'],
    ['guest permission scope', { guest_policy: { kind: 'guest_chat', tools: ['read_note'] }, guest_token: 'guest-example' }, 'session/resume'],
    ['origin', { origin: 'inbox', origin_token: 'inbox-example', inbox_policy: { deny_read_paths: [] } }, 'session/resume'],
  ]) {
    await t.test(boundary, async (t) => {
      const fx = await startFixture(t, {}, {
        promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
      })
      const history = heldPromptExport(fx)
      await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold the native request' })
      await until('initial prompt written', () => history.prompts().length === 1)
      history.input('Hold the native request')
      history.reply('The foreground reply is complete.')
      await until('foreground releases before the native reply', () => fx.row()?.status === 'done' && history.marker())
      const original = history.marker()
      const writes = fx.calls().filter(call => call.method === rpc).length
      const text = 'Keep this message for safe delivery.'
      const params = { session_id: fx.pid, assistant: true, text, client_msg_id: 'queued-example', ...change }
      await assert.rejects(fx.n.peer.call('session.send', params), BACKGROUND_BUSY)
      await until('the refused message leaves the queue', () => fx.row()?.status === 'done' && !fx.row().queued)
      assert.equal(fx.row().turn_error, undefined, 'waiting for background work is not a failed model request')
      assert.equal(fx.calls().filter(call => call.method === rpc).length, writes)
      assert.deepEqual(history.prompts(), ['Hold the native request'])
      assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

      history.respond(0)
      await until('the native request ends', () => fx.runtime.idle(), SLOW)
      const sent = fx.n.peer.call('session.send', params)
      await until('the kept message enters as a new turn', () => history.prompts().length === 2, SLOW)
      await sent
      assert.deepEqual(history.prompts(), ['Hold the native request', text])
      assert.ok(fx.calls().filter(call => call.method === rpc).length > writes, 'the new configuration is applied before delivery')
      history.input(text)
      history.reply('Safe delivery finished.')
      await until('retained message settles', () => fx.row()?.status === 'done' && history.marker() && history.marker() !== original)
      const items = (await fx.n.peer.call('session.items', { session_id: fx.pid, limit: 20 })).items
      assert.deepEqual(items.filter(item => item.text === text).map(item => item.client_msg_id), ['queued-example'])
      assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
    })
  }
})

const MESSAGE = kind => `<persona-context kind="message-source" title="">\n${JSON.stringify(kind)}\n</persona-context>\n`
const SUPERVISION = MESSAGE({ kind: 'supervision', relay_id: 'relay-sup' })
const RELAY = MESSAGE({ kind: 'relay', relay_id: 'relay-chat' })
const OWN_MODEL = { model: 'test-model', effort: 'medium' }
const OTHER_MODEL = { model: 'other-model' }

// A turn whose foreground is done while a command it started runs on, so that its native request stays open.
async function heldByWork(t, { opening = {}, supervision = false, options = {}, runtime = {}, control = {}, whileBusy } = {}) {
  const { supervision: _openingSupervision, ...openingParams } = opening
  const fx = await startFixture(t, control, { promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120, ...runtime })
  const history = heldPromptExport(fx)
  const send = (text, id, more) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id: id, ...options, ...more })
  const inEffect = openingParams.model || 'test-model'
  const answered = async (text, id, reply, model = inEffect) => {
    history.input(history.recorded(), id)
    history.reply(reply, model)
    await until('the reply is seen', () => fx.row()?.status === 'done' && !fx.row().queued, SLOW)
  }
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open', ...options })
  await until('the first prompt is written', () => history.prompts().length === 1, SLOW)
  history.respond(0)
  await answered('Opening turn', 'open', 'Opened.', 'test-model')
  await until('the first turn ends', () => fx.runtime.idle(), SLOW)
  const start = (supervision || _openingSupervision ? SUPERVISION : '') + 'Start the long check.'
  const started = send(start, 'start', openingParams)
  await until('the turn that leaves work behind is written', () => history.prompts().length === 2, SLOW)
  await started
  await whileBusy?.(send, fx)
  history.input(start, 'start')
  history.backgroundTask(1, 'Long check')
  history.reply('It runs in the background.', inEffect)
  await until('the foreground is done and the work runs', () => fx.row()?.status === 'done' && fx.row().background?.length === 1, SLOW)
  const written = n => until(`prompt ${n} is written`, () => history.prompts().length === n, 4_000)
  const models = () => fx.calls().filter(call => call.method === 'session/set_model').map(call => call.params.modelId)
  const workGoesOn = () => {
    assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
    assert.equal(fx.row().background?.length, 1)
  }
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  return { fx, history, call, send, answered, written, models, workGoesOn }
}

for (const [held, supervision] of [["the owner's turn", false], ['a supervision turn', true]]) {
  for (const [named, options] of [['no model named', {}], ['the same model named', OWN_MODEL]]) {
    test(`background work of ${held} lets every message in, ${named}`, async t => {
      const { send, answered, written, workGoesOn } = await heldByWork(t, { supervision, options })
      let n = 2
      for (const [text, more] of [[SUPERVISION + 'The report is in.', {}], [RELAY + 'The other conversation is done.', {}], ['How is it going?', {}]]) {
        await Promise.all([send(text, `m${++n}`, more), written(n)])
        await answered(text, `m${n}`, `Answer ${n}.`)
      }
      workGoesOn()
    })
  }
}

test('a supervision message naming the model in effect joins at once without switching it', async t => {
  const { send, answered, written, models, fx, workGoesOn } = await heldByWork(t, { options: OWN_MODEL })
  const before = models()
  await Promise.all([send(SUPERVISION + 'The report is in.', 'sup', OWN_MODEL), written(3)])
  await answered(SUPERVISION + 'The report is in.', 'sup', 'Noted.')
  await Promise.all([send('How is it going?', 'own'), written(4)])
  await answered('How is it going?', 'own', 'Well.')
  assert.deepEqual(models(), before, 'the model did not change')
  assert.equal(fx.row().model, 'test-model')
  workGoesOn()
})

test("background work of a supervision turn naming another model holds the owner's words back only so long", async t => {
  const { history, send, answered, written, models, workGoesOn } = await heldByWork(t, {
    supervision: true,
    opening: { ...OTHER_MODEL, effort: undefined }, runtime: { modelYieldMs: 900 },
  })
  assert.equal(models().at(-1), 'other-model', 'the turn runs on the model it named')
  await assert.rejects(send('How is it going?', 'own', { model: 'test-model' }), BACKGROUND_BUSY)
  assert.equal(history.prompts().length, 2)
  await new Promise(done => setTimeout(done, 900))
  await Promise.all([send('How is it going?', 'own', { model: 'test-model' }), written(3)])
  await answered('How is it going?', 'own', 'Well.')
  await Promise.all([send('And the other one?', 'new'), written(4)]) // one that was never refused does not wait all over again
  await answered('And the other one?', 'new', 'Well too.')
  // What never yields, however long the request is held.
  for (const change of [
    { mode: 'plan' }, { effort: undefined, orchestrator: { planner: 'other-model', executor: 'other-model' } }, { env: { PERSONA_EXAMPLE: 'other' } },
    { guest_policy: { kind: 'guest_chat', tools: ['read_note'] }, guest_token: 'guest-example' },
    { origin: 'inbox', origin_token: 'inbox-example', inbox_policy: { deny_read_paths: [] } },
  ]) await assert.rejects(send('Under other rules.', 'rules', change), BACKGROUND_BUSY, JSON.stringify(change))
  assert.equal(history.prompts().length, 4)
  workGoesOn()
})

test('supervision and a message with another model join only a request on their own account', async t => {
  const channel = { id: 'other-account', auth_mode: 'gemini-api-key', env: { GEMINI_API_KEY: 'other' } }
  const { send, answered, written, workGoesOn } = await heldByWork(t, { options: { ...OWN_MODEL, channel }, runtime: { modelYieldMs: 0 } })
  // Naming no account is naming the default one: the conversation went back to it while the work ran.
  await assert.rejects(send('How is it going?', 'own', { model: 'other-model', channel: undefined }), BACKGROUND_BUSY)
  for (const [id, more] of [['sup', OTHER_MODEL], ['sup-own', { ...OWN_MODEL }], ['sup-none', { model: undefined, effort: undefined }]]) {
    await assert.rejects(send(SUPERVISION + 'The report is in.', id, { ...more, channel: undefined }), BACKGROUND_BUSY)
  }
  await Promise.all([send('How is it going?', 'again', { model: 'other-model' }), written(3)])
  await answered('How is it going?', 'again', 'Well.')
  workGoesOn()
})

test('neither supervision nor a message with another model joins while a permission change is on its way', async t => {
  const { fx, call, send, answered, written, workGoesOn } = await heldByWork(t, { options: OWN_MODEL, runtime: { modelYieldMs: 0 } })
  const modeCalls = () => fx.calls().filter(call => call.method === 'session/set_mode').length
  const before = modeCalls()
  fx.setControl({ setModeDelayMs: 400 })
  const change = call('session.modes', { permission_mode: 'bypassPermissions' })
  await until('the change is on its way', () => modeCalls() > before, SLOW)
  for (const [id, more, supervision] of [['sup', OTHER_MODEL, true], ['sup-own', { ...OWN_MODEL }, true], ['own', { model: 'other-model' }, false]]) {
    await assert.rejects(send((supervision ? SUPERVISION : '') + 'The report is in.', id, { ...more, mode: 'default' }), BACKGROUND_BUSY)
  }
  await change
  await assert.rejects(send(SUPERVISION + 'The report is in.', 'sup-2', { ...OTHER_MODEL, mode: 'default' }), BACKGROUND_BUSY)
  await Promise.all([send(SUPERVISION + 'The report is in.', 'sup-3', { ...OTHER_MODEL, mode: 'bypassPermissions' }), written(3)])
  await answered(SUPERVISION + 'The report is in.', 'sup-3', 'Noted.')
  workGoesOn()
})

test('a message queued while the turn was busy goes in by itself once its model has waited long enough', async t => {
  const { history, written, fx, workGoesOn } = await heldByWork(t, {
    options: OWN_MODEL, runtime: { modelYieldMs: 900 },
    whileBusy: async send => assert.equal((await send('Use the other model.', 'early', { model: 'other-model' })).queued, true),
  })
  await new Promise(done => setTimeout(done, 400))
  assert.equal(history.prompts().length, 2, 'it waits first')
  await written(3)
  await until('it left the queue', () => !fx.row().queued, SLOW)
  workGoesOn()
})

test('a queued message whose turn came during a permission change goes in once the change is over', async t => {
  const { history, call, written, fx, workGoesOn } = await heldByWork(t, {
    options: OWN_MODEL, runtime: { modelYieldMs: 500 },
    whileBusy: async send => assert.equal((await send('Use the other model.', 'early', { model: 'other-model' })).queued, true),
  })
  fx.setControl({ setModeDelayMs: 1_200, failSetMode: true })
  const change = assert.rejects(call('session.modes', { permission_mode: 'plan' }))
  await new Promise(done => setTimeout(done, 900))
  assert.equal(history.prompts().length, 2, 'it waits for the change')
  await change
  await written(3)
  await until('it left the queue', () => !fx.row().queued, SLOW)
  workGoesOn()
})

// #33670: when an incompatible assistant head expires and leaves the queue, PromptSession.next() must immediately
// re-evaluate the newly promoted head so a compatible follow-up hands off instead of parking without a timer.
test('compatible follow-up hands off immediately after an incompatible assistant head expires', async (t) => {
  const fx = await startFixture(t, {}, {
    promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold the native request' })
  await until('initial prompt written', () => history.prompts().length === 1)
  history.input('Hold the native request')
  history.reply('The foreground reply is complete.')
  await until('foreground releases before the native reply', () => fx.row()?.status === 'done' && history.marker())

  const firstText = 'Incompatible head.'
  const secondText = 'Compatible follow-up.'
  const first = fx.n.peer.call('session.send', {
    session_id: fx.pid, assistant: true, text: firstText, client_msg_id: 'q-incompat', model: 'other-model',
  })
  await until('incompatible head queued', () => fx.row()?.queued?.[0] === firstText)
  const second = fx.n.peer.call('session.send', {
    session_id: fx.pid, assistant: true, text: secondText, client_msg_id: 'q-compat',
  })

  await assert.rejects(first, BACKGROUND_BUSY)
  await until('compatible follow-up hands off onto the open prompt', () => history.prompts().length === 2, 1_500)
  await second
  assert.deepEqual(history.prompts(), ['Hold the native request', secondText])
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  history.input(secondText)
  history.reply('Follow-up finished.')
  await until('follow-up settles', () => fx.row()?.status === 'done' && !fx.row().queued)
  history.respond(0)
  await until('the native request ends', () => fx.runtime.idle(), SLOW)
})

// #32423: a message already answered queued stays behind background work. A plain Send now no longer
// throws background_tasks when the held prompt can be cancelled safely: it cancels the hold once and the
// unchanged FIFO pump admits the preserved head as a new turn (the head carries its own model). The
// explicit stop_background path converges on the same result. If the owner simply lets the work finish,
// the natural completion releases the head with no cancellation.
test('Send now behind background work cancels the safe hold and admits the FIFO head; stop_background and natural end converge', async (t) => {
  for (const trigger of ['send_now', 'stop_background', 'natural_end']) {
    await t.test(trigger, async (t) => {
      const fx = await startFixture(t, {}, {
        promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
      })
      const history = heldPromptExport(fx)
      await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Start background work' })
      await until('initial prompt written', () => history.prompts().length === 1)
      const text = 'Use the other model next.'
      const queued = await fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id: 'q-other', model: 'other-model' })
      assert.equal(queued.queued, true)
      history.input('Start background work')
      history.backgroundTask(1, 'Long-running job')
      history.reply('Started; it keeps running in the background.')
      await until('foreground releases with the head waiting', () => fx.row()?.status === 'done' && fx.row().queued?.[0] === text && history.marker())
      await new Promise(resolve => setTimeout(resolve, 200)) // past the settle window: the head cannot join
      assert.equal(fx.row().turn_error, undefined)
      const cancelCount = () => fx.calls().filter(call => call.method === 'session/cancel').length
      const cancelsBefore = cancelCount()

      if (trigger === 'send_now') {
        // The #32423 escape: resolves instead of rejecting, cancels the held wait once.
        await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
        await until('send_now records exactly one session/cancel', () => cancelCount() === cancelsBefore + 1, SLOW)
      } else if (trigger === 'stop_background') {
        await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid, stop_background: true })
        await until('stop_background records exactly one session/cancel', () => cancelCount() === cancelsBefore + 1, SLOW)
      } else {
        // Owner declines the forced stop: let the held native request finish naturally.
        history.respond(0)
      }
      await until('the head enters as a new turn', () => history.prompts().length === 2, SLOW)
      assert.deepEqual(history.prompts(), ['Start background work', text])
      assert.equal(cancelCount(),
        trigger === 'natural_end' ? cancelsBefore : cancelsBefore + 1)
      assert.ok(fx.calls().some(call => call.method === 'session/set_model'), 'the head runs on its own model')
      history.input(text, 'q-other')
      history.reply('Now on the other model.')
      await until('the new turn settles', () => fx.row()?.status === 'done' && !fx.row().queued && !fx.row().turn_error, SLOW)
    })
  }
})

// The busy rejection survives only when the held wait cannot be cancelled safely, e.g. an owner question
// is outstanding on the background-held prompt. The pure decision matrix is covered in turn-machine.test.js;
// this pins the RPC contract. The head is enqueued before the foreground reply (so it carries no delivery
// reject and survives the native compatibility timeout) and uses another model, so it cannot be handed off.
test('Send now stays busy behind an unsafe-to-cancel held prompt with an open permission ask', async (t) => {
  const fx = await startFixture(t, {}, {
    promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Start a question' })
  await until('initial prompt written', () => history.prompts().length === 1)
  const text = 'Queued while the question waits.'
  const queued = await fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id: 'q-ask', model: 'other-model' })
  assert.equal(queued.queued, true)
  history.input('Start a question')
  history.reply('Foreground done; a background permission question is pending.')
  await until('foreground releases with the held prompt open and the head queued', () =>
    fx.row()?.status === 'done' && fx.row().queued?.[0] === text && history.marker(), SLOW)
  // The held background request raises an owner question after release. Hang the hub answer so the ask
  // remains in the runtime's permission map (cancel is unsafe while it is outstanding).
  fx.n.resolve = () => new Promise(() => {})
  fx.pushUpdate({ raisePermission: true })
  await until('permission card raised for the held request', () => fx.n.asked.length === 1, SLOW)
  await new Promise(resolve => setTimeout(resolve, 200))
  await assert.rejects(fx.n.peer.call('session.queue.send_now', { session_id: fx.pid }), BACKGROUND_BUSY)
  assert.equal(fx.row().queued?.[0], text, 'an unsafe Send now keeps the message queued')
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
})

// The hub keeps a refused Persona message, so the runtime's queue can be empty when the owner stops the background
// work: stop_background still ends the held request, and the message the hub sends again starts a new turn.
test('stop_background with nothing queued ends the held request so the kept message goes in next', async (t) => {
  const fx = await startFixture(t, {}, {
    promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold the native request' })
  await until('initial prompt written', () => history.prompts().length === 1)
  history.input('Hold the native request')
  history.reply('Done in the foreground.')
  await until('foreground releases', () => fx.row()?.status === 'done' && history.marker())
  const params = { session_id: fx.pid, assistant: true, text: 'Kept by the hub', client_msg_id: 'kept-1', mode: 'plan' }
  await assert.rejects(fx.n.peer.call('session.send', params), BACKGROUND_BUSY)
  await until('nothing stays queued', () => !fx.row()?.queued)

  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid, stop_background: true })
  await until('the held request ends', () => fx.runtime.idle(), SLOW)
  assert.equal(fx.calls().filter(call => call.method === 'session/cancel').length, 1)
  const sent = fx.n.peer.call('session.send', params)
  await until('the kept message starts a new turn', () => history.prompts().length === 2, SLOW)
  await sent
  assert.deepEqual(history.prompts(), ['Hold the native request', 'Kept by the hub'])
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid, stop_background: true })
  assert.equal(fx.calls().filter(call => call.method === 'session/cancel').length, 1, 'a turn that runs is not stopped this way')
})

test('compaction checkpoint with an open native prompt keeps the queued continuation on the live MCP receipt and resumes only on the first independent turn', async (t) => {
  const fx = await startFixture(t, { confirmMcp: true }, {
    verifyPersonaMcp: true, promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  const send = (text, id) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id: id })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Open background work' })
  await until('turn 1 prompt held by ACP', () => history.prompts().length === 1, SLOW)
  await until('initial MCP receipt is live', () => receiptPaths(fx).some(p => existsSync(p)), SLOW)

  // Turn 1 exports a compaction checkpoint and its foreground reply releases while the ACP prompt stays held.
  history.input('Open background work')
  history.reply('Foreground answer.')
  history.checkpoint()
  await until('turn 1 releases while the native prompt stays open', () => fx.row()?.status === 'done' && history.marker(), SLOW)
  // Let the scheduler park on the open PromptSession with the deferred finish pending.
  await new Promise((resolve) => setTimeout(resolve, 60))

  // Queue turn 2 after release: native.next admits it as a continuation before the deferred finish() runs,
  // which is exactly the ordering that used to delete the live receipt and poison the head.
  const turn2Sent = send('Queued continuation', 'q-cont')
  await until('queued turn 2 is sent as a continuation', () => history.prompts().length === 2, SLOW)
  assert.equal(history.prompts()[1], 'Queued continuation')
  await turn2Sent
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
  assert.equal((fx.row()?.turn_error || '').includes('Persona tools'), false)

  // Complete turn 2's own request; the held first request (the background keepalive) still keeps native open.
  history.input('Queued continuation')
  history.reply('Continuation answer.')
  history.respond(1)
  await new Promise((resolve) => setTimeout(resolve, 120))

  // Closing the held native prompt flushes the deferred invalidation; the next message is an independent turn.
  const resumesBeforeClose = fx.calls().filter(call => call.method === 'session/resume').length
  history.respond(0)
  await until('runner drains after the native prompt closes', () => fx.runtime.idle(), SLOW)
  const resumesAtClose = fx.calls().filter(call => call.method === 'session/resume').length
  assert.ok(resumesAtClose >= resumesBeforeClose)

  const turn3 = send('Independent after close', 'q-indep')
  await until('independent turn 3 is sent', () => history.prompts().length === 3, SLOW)
  await turn3
  assert.ok(
    fx.calls().filter(call => call.method === 'session/resume').length > resumesAtClose,
    'the first independent turn must session/resume to reconfirm MCP',
  )
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)
  assert.equal((fx.row()?.turn_error || '').includes('Persona tools'), false)

  history.input('Independent after close')
  history.reply('Recovered answer.')
  history.respond(2)
  await until('independent turn settles', () => fx.runtime.idle(), SLOW)
})

test('a compaction checkpoint with no queued turn invalidates after the native prompt closes and the next message resumes MCP', async (t) => {
  const fx = await startFixture(t, { confirmMcp: true }, {
    verifyPersonaMcp: true, promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Compact then idle' })
  await until('turn 1 prompt held by ACP', () => history.prompts().length === 1, SLOW)
  await until('initial MCP receipt is live', () => receiptPaths(fx).some(p => existsSync(p)), SLOW)

  history.input('Compact then idle')
  history.reply('Answer before compaction.')
  history.checkpoint()
  await until('turn 1 releases with a checkpoint', () => fx.row()?.status === 'done' && history.marker(), SLOW)

  const resumesBeforeClose = fx.calls().filter(call => call.method === 'session/resume').length
  history.respond(0)
  await until('runner drains after close', () => fx.runtime.idle(), SLOW)

  await fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text: 'Next message', client_msg_id: 'next-1' })
  await until('next turn is sent', () => history.prompts().length === 2, SLOW)
  assert.ok(
    fx.calls().filter(call => call.method === 'session/resume').length > resumesBeforeClose,
    'the next independent turn must session/resume to reconfirm MCP',
  )
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  history.input('Next message')
  history.reply('Next answer.')
  history.respond(1)
  await until('next turn settles', () => fx.runtime.idle(), SLOW)
})

test('a dead MCP receipt while the native prompt is open returns retryable busy instead of poisoning a continuation, then resumes after close', async (t) => {
  const fx = await startFixture(t, { confirmMcp: true }, {
    verifyPersonaMcp: true, promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Hold with a failing proxy' })
  await until('turn 1 prompt held by ACP', () => history.prompts().length === 1, SLOW)
  await until('initial MCP receipt is live', () => receiptPaths(fx).some(p => existsSync(p)), SLOW)

  history.input('Hold with a failing proxy')
  history.reply('Foreground answer.')
  await until('turn 1 releases while the native prompt stays open', () => fx.row()?.status === 'done' && history.marker(), SLOW)

  // The proxy dies / its receipt is invalid while the session is still open.
  fx.setControl({ confirmMcp: true, badMcp: true })
  for (const path of receiptPaths(fx)) writeFileSync(path, 'proxy_exited')

  const params = { session_id: fx.pid, assistant: true, text: 'Deliver despite the proxy', client_msg_id: 'dead-receipt' }
  const busyStarted = Date.now()
  await assert.rejects(fx.n.peer.call('session.send', params), BACKGROUND_BUSY)
  const busyElapsed = Date.now() - busyStarted
  // The eligibility gate must hold the head for the settle window and only then return the retryable busy,
  // rather than wrongly dispatching a continuation that fails verifyMcp and poisons steerFailed.
  assert.ok(busyElapsed >= 90, `expected the scheduler settle delay (~120ms), got ${busyElapsed}ms`)
  await until('the refused message is left to the hub that keeps it (#32474)', () => !fx.row()?.queued, SLOW)
  assert.equal(history.prompts().length, 1, 'the head must never be sent as a doomed continuation')
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  // Restore a healthy proxy for the resume that follows the native prompt closing.
  fx.setControl({ confirmMcp: true })
  const resumesBeforeClose = fx.calls().filter(call => call.method === 'session/resume').length
  history.respond(0)
  await until('the native prompt closes', () => fx.runtime.idle(), SLOW)
  const sent = fx.n.peer.call('session.send', params)
  await until('the kept message is delivered as an independent turn', () => history.prompts().length === 2, SLOW)
  await sent
  assert.ok(
    fx.calls().filter(call => call.method === 'session/resume').length > resumesBeforeClose,
    'closing the native prompt must resume and reconfirm MCP',
  )
  assert.equal(fx.calls().some(call => call.method === 'session/cancel'), false)

  history.input('Deliver despite the proxy')
  history.reply('Recovered delivery.')
  history.respond(1)
  await until('recovered turn settles', () => fx.runtime.idle(), SLOW)
  assert.equal((fx.row()?.turn_error || '').includes('Persona tools'), false)
})

test('flushes turn 1 output immediately and publishes synthetic USER_INPUT for queued turn 2 before delayed setup completes', async (t) => {
  const fx = await startFixture(t)
  const { session } = await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'first turn',
    assistant: true,
    client_msg_id: 'cmsg-1',
    supervision_instructions: 'Follow policy.',
  })
  assert.equal(session.session_id, fx.pid)
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

  // Turn 1 produces live output, then turn 2 is queued with a different mode whose ACP setup takes 1500ms.
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
  await until('turn 1 live delta reached node', () => fx.n.all('session.delta').some((d) => String(d?.text || '').includes('turn 1 answer')), SLOW)

  fx.setControl({ setModeDelayMs: 1500 })
  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'second queued turn',
    client_msg_id: 'cmsg-2',
    mode: 'plan',
    assistant: true,
    supervision_instructions: 'Follow policy.',
  })
  assert.equal(queued.queued, true)
  await until('queued row appears on session', () => fx.row()?.queued?.includes('second queued turn'), SLOW)

  // End turn 1: verify turn 1 reply AND turn 2 synthetic USER_INPUT (with client_msg_id) arrive well under 400ms
  // despite session/set_mode still blocking for 1500ms!
  fx.pushUpdate({ end: true })
  let dequeuedAt = 0
  await until('session.queued clears on dequeue', () => {
    const q = fx.row()?.queued
    if (!q || q.length === 0) {
      if (!dequeuedAt) dequeuedAt = Date.now()
      return true
    }
    return false
  }, SLOW)

  let turn1ReplyAt = 0
  let turn2InputAt = 0
  await until('turn 1 reply and turn 2 synthetic USER_INPUT arrive before slow setup finishes', async () => {
    const res = await fx.n.peer.call('session.items', { session_id: fx.pid })
    const items = res.items ?? []
    const hasT1 = items.some((it) => it.role === 'assistant' && String(it.text || '').includes('turn 1 answer'))
    const hasT2 = items.some((it) => it.role === 'user' && it.client_msg_id === 'cmsg-2' && it.text === 'second queued turn')
    if (hasT1 && !turn1ReplyAt) turn1ReplyAt = Date.now()
    if (hasT2 && !turn2InputAt) turn2InputAt = Date.now()
    return hasT1 && hasT2
  }, SLOW)

  assert.ok(turn2InputAt - dequeuedAt < 350, `synthetic USER_INPUT took ${turn2InputAt - dequeuedAt}ms after dequeue`)
  // Also confirm via pushed session.items events (zero polling needed by hub).
  await until('pushed session.items includes turn 1 reply and turn 2 user input', () => {
    const pushed = fx.pushedItems()
    return pushed.some((it) => String(it.text || '').includes('turn 1 answer'))
      && pushed.some((it) => it.client_msg_id === 'cmsg-2')
  }, SLOW)
  // At this moment session/set_mode (1500ms) is still delaying turn 2 prompt; assert turn 2 prompt hasn't even fired yet or completes cleanly now.
  const promptsBeforeFinish = fx.calls().filter((c) => c.method === 'session/prompt').length
  assert.ok(promptsBeforeFinish <= 2)

  // Finish turn 2 cleanly and verify zero duplicate turn 2 user bubbles.
  await until('turn 2 prompt eventually reaches ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 2 answer' } })
  fx.pushUpdate({ end: true })
  await until('turn 2 finishes and session settles', () => {
    const r = fx.row()
    return r && r.status !== 'working' && String(r.last_text || '').includes('turn 2 answer')
  }, SLOW)

  const finalItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const t2Users = finalItems.filter((it) => it.role === 'user' && (it.client_msg_id === 'cmsg-2' || it.text === 'second queued turn'))
  assert.equal(t2Users.length, 1, 'queued turn 2 must appear exactly once after completion')
})

test('rolls back early synthetic USER_INPUT cleanly when queued turn setup fails before acp.prompt', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'first turn', assistant: true, client_msg_id: 'cmsg-1' })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
  await until('turn 1 live delta reached node', () => fx.n.all('session.delta').some((d) => String(d?.text || '').includes('turn 1 answer')), SLOW)

  fx.setControl({ failSetMode: true })
  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'fails in setup',
    client_msg_id: 'cmsg-fail',
    mode: 'plan',
    assistant: true,
  })
  assert.equal(queued.queued, true)
  await until('queued item visible', () => fx.row()?.queued?.includes('fails in setup'), SLOW)

  fx.pushUpdate({ end: true })
  await until('turn 2 setup failure recorded on session row', () => String(fx.row()?.turn_error || '').includes('Setup failed before prompt'), SLOW)
  await until('session settles non-working after failed setup', () => fx.row()?.status !== 'working', SLOW)

  // acp.prompt must never have been called for the failed turn 2 setup.
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 1)

  const finalItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  assert.equal(finalItems.some((it) => it.client_msg_id === 'cmsg-fail' || it.text === 'fails in setup'), false,
    'early synthetic USER_INPUT must be rolled back without leaving a ghost step')
  assert.deepEqual(fx.row().queued, ['fails in setup'])
  fx.setControl({})
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('explicit retry after setup was repaired', () =>
    fx.calls().filter(c => c.method === 'session/prompt').length === 2, SLOW)
  assert.match(JSON.stringify(fx.calls().findLast(c => c.method === 'session/prompt').params.prompt), /fails in setup/)
})

test('steers mid-turn immediately when steer: true carries unchanged Assistant options and wrapped interject context', async (t) => {
  const fx = await startFixture(t)
  const opts = {
    model: 'test-model',
    mode: 'plan',
    effort: 'high',
    orchestrator: { planner: 'test-model', executor: 'test-model' },
    supervision_instructions: 'Follow policy.',
  }
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'initial work',
    assistant: true,
    client_msg_id: 'cmsg-base',
    permission_mode: opts.mode,
    model: opts.model,
    effort: opts.effort,
    orchestrator: opts.orchestrator,
    supervision_instructions: opts.supervision_instructions,
  })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

  const wrappedContext = [
    '<persona-context>\n<snapshot>state</snapshot>\n</persona-context>',
    '<persona-context>\n<persona-context kind="context" title="插话" url="">\n用户在你这一轮还没做完时发来下面这条消息。在调用下一个工具之前，先用一句话回应用户。\n</persona-context>\n</persona-context>',
  ].join('\n\n')
  const steered = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'status update?',
    assistant: true,
    client_msg_id: 'cmsg-steer',
    steer: true,
    context: wrappedContext,
    ...opts,
  })
  assert.equal(steered.queued, undefined, 'unchanged Assistant options must steer instead of queuing')

  await until('steered session/prompt reaches ACP immediately', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const steerItem = items.find((it) => it.role === 'user' && it.client_msg_id === 'cmsg-steer')
  assert.ok(steerItem, 'steered USER_INPUT must be published immediately')
  assert.equal(steerItem.text, 'status update?', 'wrapped snapshot and interject note must strip cleanly from user text')

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'steered reply' } })
  fx.pushUpdate({ end: true })
  await until('session settles cleanly', () => fx.row()?.status !== 'working', SLOW)
})

test('keeps steering after a foreground reply settles while a background command runs', { timeout: 20_000 }, async (t) => {
  const fx = await startFixture(t, {}, { bgWaitGraceMs: 0, exportPollMs: 20 })
  const request = 'Start a background check.'
  const reply = 'The check has started.'
  const opts = { model: 'test-model', effort: 'high', assistant: true }
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: request, ...opts })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  const prompts = () => fx.calls().filter((call) => call.method === 'session/prompt')
  await until('first prompt reached ACP', () => prompts().length === 1)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: reply } })
  await until('the foreground reply is streaming', () => fx.n.last('session.delta')?.text === reply)

  const brain = join(fx.agyDir, 'brain', SESSION)
  const marker = join(brain, '.persona-turn-completion')
  const at = new Date().toISOString()
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: request, created_at: at },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', tool_calls: [{ name: 'run_command' }], created_at: at },
    { step_index: 2, type: 'GENERIC', status: 'RUNNING', content: 'Tool is running as a background task with task id: ' + SESSION + '/task-1', created_at: at },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', content: reply, created_at: at },
  ]
  const exportSteps = () => {
    for (const file of ['transcript.jsonl', 'transcript_full.jsonl']) {
      writeFileSync(join(brain, '.system_generated', 'logs', file), steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
    }
  }
  exportSteps()
  await until('the foreground reply settled', () => readFileSync(marker, 'utf8').trim())
  assert.equal(fx.runtime.idle(), false, 'the ACP prompt is still pending')
  const firstSettlement = readFileSync(marker, 'utf8')

  const sendSteer = (text) => fx.n.peer.call('session.send', { session_id: fx.pid, text, steer: true, ...opts })
  const first = 'Tell me the next step.'
  // handed to the open prompt, it is answered once sent, with its marks on the way (#36136)
  const { timing: steerTiming, ...steered } = await sendSteer(first)
  assert.deepEqual(steered, { ok: true })
  assert.equal(typeof steerTiming?.sent, 'number')
  await until('first steer reached ACP', () => prompts().length === 2)
  assert.equal(readFileSync(marker, 'utf8').trim(), '', 'the old reply must stop settling the resumed turn')
  const resumedReply = 'Review the output.'
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: resumedReply } })
  await until('the resumed reply is streaming', () => fx.n.last('session.delta')?.text === resumedReply)
  assert.ok(fx.n.last('session.live')?.live, 'the settled live tracker must resume with the prompt')

  const second = 'Summarize it too.'
  assert.deepEqual(await sendSteer(second), { ok: true })
  await until('second steer reached the same ACP worker', () => prompts().length === 3)
  assert.equal(fx.row()?.queued, undefined)
  assert.equal(fx.calls().filter((call) => call.method === 'session/cancel').length, 0)
  assert.deepEqual(prompts().map((call) => call.params.prompt[0].text), [request, first, second])

  steps.push(
    { ...steps[0], step_index: 4, content: first },
    { ...steps[3], step_index: 5, content: resumedReply },
    { ...steps[0], step_index: 6, content: second },
    { ...steps[3], step_index: 7, content: 'The output is clear.' },
  )
  exportSteps()
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'The output is clear.' } })
  fx.pushUpdate({ end: true })
  await until('the new reply settles', () => fx.runtime.idle() && readFileSync(marker, 'utf8').trim() && readFileSync(marker, 'utf8') !== firstSettlement)
})

test('publishes foreground completion after repeated background task wakes and accepts a relay', async (t) => {
  const fx = await startFixture(t, {}, { bgWaitGraceMs: 0, exportPollMs: 20 })
  const opts = { model: 'test-model', effort: 'high', assistant: true }
  const request = 'Run the checks.'
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: request, ...opts })
  const prompts = () => fx.calls().filter((call) => call.method === 'session/prompt')
  await until('the prompt reached ACP', () => prompts().length === 1)
  const brain = join(fx.agyDir, 'brain', SESSION)
  const marker = join(brain, '.persona-turn-completion')
  const steps = []
  const step = (type, fields = {}) => steps.push({
    step_index: steps.length, type, status: 'DONE', created_at: new Date().toISOString(), ...fields,
  })
  const exportSteps = () => {
    const content = steps.map((s) => JSON.stringify(s)).join('\n') + '\n'
    for (const file of ['transcript.jsonl', 'transcript_full.jsonl']) {
      writeFileSync(join(brain, '.system_generated', 'logs', file), content)
    }
  }
  const startShell = (description) => {
    const id = `${SESSION}/task-${steps.length + 1}`
    const at = new Date().toISOString()
    step('PLANNER_RESPONSE', { tool_calls: [{ name: 'run_command', args: { CommandLine: 'example-check' } }] })
    step('GENERIC', {
      status: 'RUNNING', created_at: at,
      content: `Created At: ${at}\nTool is running as a background task with task id: ${id}\nTask Description: ${description}`,
    })
    return id
  }
  const finishShell = (id) => {
    const at = new Date().toISOString()
    step('SYSTEM_MESSAGE', { created_at: at,
      content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${at} sender=${id} priority=MESSAGE_PRIORITY_HIGH content=Task id "${id}" finished with result: OK\n</SYSTEM_MESSAGE>`,
    })
    exportSteps()
  }
  const reply = (content) => {
    step('PLANNER_RESPONSE', { content })
    exportSteps()
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: content } })
  }
  const running = () => fx.row()?.background?.map(({ id }) => id) ?? []
  const ended = () => fx.row()?.background_ended?.map(({ id }) => id) ?? []

  step('USER_INPUT', { content: request, source: 'USER_EXPLICIT' })
  const long = startShell('Keep the watcher running')
  const first = startShell('Check the first report')
  reply('The checks have started.')
  await until('the first reply was recorded', () => readFileSync(marker, 'utf8').trim())
  await until('the first foreground reply releases Working', () => fx.row()?.status === 'done', 2500)
  assert.deepEqual(running(), [long, first])
  const worker = fx.row().agy_acp_pid
  assert.ok(Number.isInteger(worker) && worker > 0)

  finishShell(first)
  await until('the first report is visible', () => ended().includes(first))
  assert.equal(fx.row()?.status, 'done')
  fx.pushUpdate({ sessionUpdate: 'agent_thought_chunk', content: { text: 'Reviewing the first report.' } })
  await until('model work wakes the foreground', () => fx.row()?.status === 'working')
  const second = startShell('Check the second report')
  reply('The first report is ready.')
  await until('the second foreground reply settles', () => fx.row()?.status === 'done' && running().includes(second))
  assert.deepEqual(running(), [long, second])
  assert.deepEqual(ended(), [first])

  finishShell(second)
  await until('the second report is visible', () => ended().includes(second))
  assert.equal(fx.row()?.status, 'done')
  fx.pushUpdate({ sessionUpdate: 'agent_thought_chunk', content: { text: 'Reviewing the second report.' } })
  await until('model work wakes the foreground again', () => fx.row()?.status === 'working')
  reply('Both reports are ready.')
  await until('the final foreground reply settles', () => fx.row()?.status === 'done')
  assert.deepEqual(running(), [long])
  assert.deepEqual(ended(), [first, second])
  assert.equal(fx.row().agy_acp_pid, worker)
  assert.equal(fx.runtime.idle(), false, 'the ACP request still owns the background command')

  const relay = 'Please summarize both reports.'
  const { timing: relayTiming, ...relayed } = await fx.n.peer.call('session.send', {
    session_id: fx.pid, text: relay, client_msg_id: 'relay-example', ...opts,
  })
  assert.deepEqual(relayed, { ok: true })
  assert.equal(typeof relayTiming?.sent, 'number', 'handed to the open prompt, it is answered once sent (#36136)')
  await until('the relay reaches the same ACP as the first prompt', () => prompts().length === 2)
  const queued = ['Compare the reports.', 'List any follow-up actions.']
  for (const text of queued) {
    assert.deepEqual(await fx.n.peer.call('session.send', {
      session_id: fx.pid, text, ...opts,
    }), { ok: true, queued: true })
  }
  await until('both messages are queued', () => fx.row()?.queued?.length === 2)
  step('USER_INPUT', { content: relay, source: 'USER_EXPLICIT' })
  reply('Here is a summary.')
  await until('the first queued message reaches ACP', () => prompts().length === 3)
  assert.deepEqual(prompts().map((call) => call.params.prompt[0].text), [request, relay, queued[0]])
  await until('the second queued message stays queued', () => fx.row()?.queued?.length === 1)
  assert.deepEqual(fx.row().queued, [queued[1]])
  step('USER_INPUT', { content: queued[0], source: 'USER_EXPLICIT' })
  reply('Here is the comparison.')
  await until('the second queued message reaches ACP after the comparison', () => prompts().length === 4)
  assert.deepEqual(prompts().map((call) => call.params.prompt[0].text), [request, relay, ...queued])
  assert.equal(fx.calls().some((call) => call.method === 'session/cancel'), false)
})

test('queues steer: true instead of steering mid-turn when model, mode, effort, or orchestrator changes', async (t) => {
  for (const tc of [
    { name: 'model changed', patch: { model: 'other-model' } },
    { name: 'mode changed', patch: { mode: 'default' } },
    { name: 'effort changed', patch: { effort: 'low' } },
    { name: 'orchestrator changed', patch: { orchestrator: { planner: 'other-model', executor: 'test-model' } } },
  ]) {
    await t.test(tc.name, async (st) => {
      const fx = await startFixture(st)
      const baseOpts = {
        model: 'test-model',
        mode: 'plan',
        effort: 'high',
        orchestrator: { planner: 'test-model', executor: 'test-model' },
        supervision_instructions: 'Follow policy.',
      }
      await fx.n.peer.call('session.start', {
        cwd: fx.dir,
        prompt: 'initial work',
        assistant: true,
        client_msg_id: 'cmsg-1',
        permission_mode: baseOpts.mode,
        model: baseOpts.model,
        effort: baseOpts.effort,
        orchestrator: baseOpts.orchestrator,
        supervision_instructions: baseOpts.supervision_instructions,
      })
      await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

      const res = await fx.n.peer.call('session.send', {
        session_id: fx.pid,
        text: `follow up (${tc.name})`,
        assistant: true,
        client_msg_id: 'cmsg-queued',
        steer: true,
        ...baseOpts,
        ...tc.patch,
      })
      assert.equal(res.queued, true, `${tc.name} must fall back to queueing`)
      assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 1, 'queued message must not steer active turn')

      fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
      fx.pushUpdate({ end: true })
      await until('queued turn prompt eventually fires', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
      fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 2 answer' } })
      fx.pushUpdate({ end: true })
      await until('session settles', () => fx.row()?.status !== 'working', SLOW)
    })
  }
})

test('uses runner.activeEffort before stale stored effort for steer eligibility', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'turn with explicit high effort',
    assistant: true,
    client_msg_id: 'cmsg-start-high',
    permission_mode: 'plan',
    model: 'test-model',
    effort: 'high',
  })
  await until('turn 1 prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)

  // Simulate ACP reporting a stale/reverted config_option_update while the turn keeps runner.activeEffort="high".
  fx.pushUpdate({
    sessionUpdate: 'config_option_update',
    configOptions: [{ id: 'thought_level', currentValue: 'medium' }],
  })
  fx.pushUpdate({
    sessionUpdate: 'session_info_update',
    title: 'sync-config-update',
  })
  await until('config_option_update processed before follow-up send', () => fx.row()?.title === 'sync-config-update', SLOW)

  const steered = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'steer with active high effort',
    assistant: true,
    client_msg_id: 'cmsg-steer-high',
    steer: true,
    model: 'test-model',
    mode: 'plan',
    effort: 'high',
  })
  assert.equal(steered.queued, undefined, 'explicit turn effort "high" must steer despite stale stored "medium"')
  await until('steered prompt reaches ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'queue mismatched medium effort',
    assistant: true,
    client_msg_id: 'cmsg-queue-medium',
    steer: true,
    model: 'test-model',
    mode: 'plan',
    effort: 'medium',
  })
  assert.equal(queued.queued, true, 'effort matching stale stored mode rather than active turn must queue')
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2, 'queued turn must wait for active turn completion')

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 1 answer' } })
  fx.pushUpdate({ end: true })
  await until('queued medium turn prompt fires', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'turn 2 answer' } })
  fx.pushUpdate({ end: true })
  await until('session settles', () => fx.row()?.status !== 'working', SLOW)
})

test('buffers steer: true arriving during runSetup and steers immediately once acp.prompt begins', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    assistant: true,
    permission_mode: 'default',
    model: 'test-model',
    effort: 'medium',
  })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })

  // Delay Turn 1's runSetup on a mode transition to 'plan' so steer arrives before runner.steer is armed.
  fx.setControl({ setModeDelayMs: 600 })
  const turn1Send = fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'long background turn',
    assistant: true,
    client_msg_id: 'cmsg-bg-1',
    mode: 'plan',
    model: 'test-model',
    effort: 'medium',
  })
  await until('turn 1 entered runSetup set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 0, 'turn 1 must still be in runSetup')

  const steerRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'urgent interject during setup',
    assistant: true,
    client_msg_id: 'cmsg-setup-steer',
    steer: true,
    mode: 'plan',
    model: 'test-model',
    effort: 'medium',
  })
  assert.equal(steerRes.queued, undefined, 'setup-window steer must buffer instead of queuing behind the whole turn')
  assert.equal(fx.row()?.queued?.length ?? 0, 0, 'buffered steer must not appear in queuedTurns')

  await turn1Send
  await until('both turn 1 and buffered steer session/prompt reach ACP immediately', () =>
    fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  const prompts = fx.calls().filter((c) => c.method === 'session/prompt')
  assert.match(JSON.stringify(prompts[0].params.prompt), /long background turn/)
  assert.match(JSON.stringify(prompts[1].params.prompt), /urgent interject during setup/)

  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  assert.ok(items.some((it) => it.role === 'user' && it.client_msg_id === 'cmsg-setup-steer' && it.text === 'urgent interject during setup'))

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'handled interject' } })
  fx.pushUpdate({ end: true })
  await until('session settles cleanly', () => fx.row()?.status !== 'working', SLOW)
})

test('deduplicates unchanged model, mode, effort, orchestrator, and a2aMcpToken setup RPCs across cold start and turns', async (t) => {
  const fx = await startFixture(t)
  const opts = {
    model: 'test-model',
    mode: 'plan',
    effort: 'high',
    orchestrator: { planner: 'test-model', executor: 'test-model' },
  }
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    assistant: true,
    permission_mode: opts.mode,
    model: opts.model,
    effort: opts.effort,
    orchestrator: opts.orchestrator,
  })

  for (let i = 1; i <= 3; i++) {
    await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: `turn ${i}`,
      assistant: true,
      client_msg_id: `cmsg-dedup-${i}`,
      ...opts,
    })
    await until(`turn ${i} prompt reached ACP`, () => fx.calls().filter((c) => c.method === 'session/prompt').length === i, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `reply ${i}` } })
    fx.pushUpdate({ end: true })
    await until(`turn ${i} settled`, () => fx.row()?.status !== 'working', SLOW)
  }

  const allCalls = fx.calls()
  assert.equal(allCalls.filter((c) => c.method === 'session/set_model').length, 1, 'unchanged model must be sent once')
  assert.equal(allCalls.filter((c) => c.method === 'session/set_mode').length, 1, 'unchanged mode must be sent once')
  assert.equal(allCalls.filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'thought_level').length, 1, 'unchanged effort must be sent once')
  assert.equal(allCalls.filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'orchestrator.planner').length, 1, 'unchanged planner must be sent once')

  // Changing mode on turn 4 must still invoke session/set_mode immediately.
  await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'turn 4 switch mode',
    assistant: true,
    client_msg_id: 'cmsg-dedup-4',
    ...opts,
    mode: 'default',
  })
  await until('turn 4 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 4, SLOW)
  assert.equal(fx.calls().filter((c) => c.method === 'session/set_mode').length, 2, 'changed mode must invoke session/set_mode')
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'reply 4' } })
  fx.pushUpdate({ end: true })
  await until('turn 4 settled', () => fx.row()?.status !== 'working', SLOW)
})

test('caches deterministic a2aMcpToken per non-assistant Agent session across turns', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    assistant: false,
    permission_mode: 'default',
    model: 'test-model',
  })
  for (let i = 1; i <= 3; i++) {
    await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: `agent turn ${i}`,
      assistant: false,
      client_msg_id: `cmsg-a2a-${i}`,
      mode: 'default',
      model: 'test-model',
    })
    await until(`agent turn ${i} prompt reached ACP`, () => fx.calls().filter((c) => c.method === 'session/prompt').length === i, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `agent reply ${i}` } })
    fx.pushUpdate({ end: true })
    await until(`agent turn ${i} settled`, () => fx.row()?.status !== 'working', SLOW)
  }
  assert.equal(fx.a2aTokenRequests(), 1, 'a2aMcpToken must be requested once per session instead of every turn')
  assert.equal(fx.calls().filter((c) => c.method === 'session/resume').length, 1, 'cached a2aMcpToken must avoid redundant session/resume')
})

test('preserves accepted setup-window steer when acpFor throws before runTurn enters its inner try', async (t) => {
  const savedChannel = { id: 'custom-provider', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_EXTENSION_CREDENTIAL: 'example-credential' } }
  const warmupRaw = '33333333-4444-4444-8555-777777777777'
  const warmupPid = toPersonaId(warmupRaw)

  // First runtime: prepare SESSION with a saved non-default channel, then stop to simulate companion restart.
  const first = await startFixture(t)
  await first.n.peer.call('session.start', {
    cwd: first.dir,
    assistant: true,
    channel: savedChannel,
  })
  await first.runtime.stop()

  // Second runtime on the same agyDir with a controllable credential-stamp gate so we deterministically pause
  // inside checkCredentials() before acpFor() runs. Disable periodic credentialCheckMs so background reapers
  // cannot trip blockStamp concurrently with the explicit credGate1 call.
  mkdirSync(join(first.agyDir, 'brain', warmupRaw, '.system_generated', 'logs'), { recursive: true })
  let blockStamp = false
  let stampEnteredResolve
  const stampReleases = []
  let stampEntered = new Promise((r) => { stampEnteredResolve = r })
  const n2 = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  const rt2 = createAgyRuntime({
    agyBin: first.agyBin,
    agyDir: first.agyDir,
    personadBin: first.personadBin,
    home: first.dir,
    socketPath: n2.path,
    exportPollMs: 50,
    credentialCheckMs: 60_000,
    readCredentialStamp: async () => {
      if (!blockStamp) return 'stamp-1'
      stampEnteredResolve?.()
      await new Promise((r) => { stampReleases.push(r) })
      return 'stamp-1'
    },
    log: () => {},
  })
  t.after(() => rt2.stop())
  rt2.start()
  await n2.ready

  // Start a separate default-OAuth session so checkCredentials() has a live OAuth ACP process and awaits readCredentialStamp().
  first.setControl({ nextSessionId: warmupRaw })
  await n2.peer.call('session.start', { cwd: first.dir, assistant: false, prompt: 'warm up oauth worker' })
  await until('warmup prompt reached ACP', () => first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw), SLOW)
  first.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warmed' } })
  first.pushUpdate({ sessionId: warmupRaw, end: true })
  await until('warmup settled', () => n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === warmupPid)?.status !== 'working', SLOW)

  // Case 1: send #1 omits required channel and pauses in checkCredentials(); matching steer #2 supplies the channel
  // and is accepted into runner.pendingSteers before acpFor throws channel_required. Steer #2 must be requeued and
  // delivered exactly once instead of vanishing silently.
  // Clear any background credential check before arming the gate so stampEntered is guaranteed to resolve from credGate1,
  // and wait until send1 has entered activeTurns before issuing steer #2 so send #2 never races ahead of send1's setup.
  await rt2._checkCredentials(false)
  blockStamp = true
  const credGate1 = rt2._checkCredentials(true)
  await stampEntered
  const send1 = n2.peer.call('session.send', {
    session_id: first.pid,
    text: 'turn 1 missing channel',
    assistant: true,
    client_msg_id: 'cmsg-acpfor-1',
  })
  await until('send1 entered setup window', () =>
    n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)?.status === 'working', SLOW)
  const steerRes = await n2.peer.call('session.send', {
    session_id: first.pid,
    text: 'steered before acpFor throws',
    assistant: true,
    steer: true,
    channel: savedChannel,
    client_msg_id: 'cmsg-acpfor-steer',
  })
  assert.equal(steerRes?.queued, undefined, 'setup-window steer must be accepted into pendingSteers')

  blockStamp = false
  for (const r of stampReleases.splice(0)) r()
  await credGate1
  await assert.rejects(send1, (err) => err?.code === 'channel_required')

  await until('requeued steer prompt reached ACP', () =>
    first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steered before acpFor throws')), SLOW)
  first.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'steer delivered' } })
  first.pushUpdate({ sessionId: SESSION, end: true })
  await until('requeued steer settled', () => n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)?.status !== 'working', SLOW)

  const deliveredSteers = first.calls().filter((c) =>
    c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steered before acpFor throws'))
  assert.equal(deliveredSteers.length, 1, 'requeued setup-window steer must be delivered exactly once')

  // Case 2: if the requeued steer also fails acpFor (both omit required channel), it must surface an explicit turn_error
  // instead of silently disappearing.
  await rt2.stop()
  let blockStamp2 = false
  let stampEntered2Resolve
  const stampReleases2 = []
  const stampEntered2 = new Promise((r) => { stampEntered2Resolve = r })
  const n3 = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  const rt3 = createAgyRuntime({
    agyBin: first.agyBin,
    agyDir: first.agyDir,
    personadBin: first.personadBin,
    home: first.dir,
    socketPath: n3.path,
    exportPollMs: 50,
    credentialCheckMs: 60_000,
    readCredentialStamp: async () => {
      if (!blockStamp2) return 'stamp-1'
      stampEntered2Resolve?.()
      await new Promise((r) => { stampReleases2.push(r) })
      return 'stamp-1'
    },
    log: () => {},
  })
  t.after(() => rt3.stop())
  rt3.start()
  await n3.ready

  first.setControl({ nextSessionId: warmupRaw })
  await n3.peer.call('session.start', { cwd: first.dir, assistant: false, prompt: 'warm up oauth worker 2' })
  await until('warmup 2 prompt reached ACP', () => first.calls().filter((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw).length >= 2, SLOW)
  first.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warmed 2' } })
  first.pushUpdate({ sessionId: warmupRaw, end: true })
  await until('warmup 2 settled', () => n3.last('runtime.sessions')?.sessions.find((s) => s.session_id === warmupPid)?.status !== 'working', SLOW)

  await rt3._checkCredentials(false)
  blockStamp2 = true
  const credGate2 = rt3._checkCredentials(true)
  await stampEntered2
  const sendBad1 = n3.peer.call('session.send', {
    session_id: first.pid,
    text: 'bad turn 1 missing channel',
    assistant: true,
    client_msg_id: 'cmsg-acpfor-bad-1',
  })
  await until('sendBad1 entered setup window', () =>
    n3.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)?.status === 'working', SLOW)
  const steerBadRes = await n3.peer.call('session.send', {
    session_id: first.pid,
    text: 'bad steer also missing channel',
    assistant: true,
    steer: true,
    client_msg_id: 'cmsg-acpfor-bad-steer',
  })
  assert.equal(steerBadRes?.queued, undefined)

  blockStamp2 = false
  for (const r of stampReleases2.splice(0)) r()
  await credGate2
  await assert.rejects(sendBad1, (err) => err?.code === 'channel_required')
  await until('requeued failing steer surfaces explicit turn_error', () => {
    const row = n3.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)
    return row && row.status !== 'working' && /channel/i.test(row.turn_error || '')
  }, SLOW)
})

test('an input queued behind a turn refused for good with channel_required leaves the queue instead of parking it (#36759)', async (t) => {
  const savedChannel = { id: 'custom-provider', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_EXTENSION_CREDENTIAL: 'example-credential' } }
  const warmupRaw = '33333333-4444-4444-8555-888888888888'
  const first = await startFixture(t)
  await first.n.peer.call('session.start', { cwd: first.dir, assistant: true, channel: savedChannel })
  await first.runtime.stop()

  mkdirSync(join(first.agyDir, 'brain', warmupRaw, '.system_generated', 'logs'), { recursive: true })
  let blockStamp = false
  let stampEnteredResolve
  let releaseStamp
  const stampEntered = new Promise((r) => { stampEnteredResolve = r })
  const n2 = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  const rt2 = createAgyRuntime({
    agyBin: first.agyBin,
    agyDir: first.agyDir,
    personadBin: first.personadBin,
    home: first.dir,
    socketPath: n2.path,
    exportPollMs: 50,
    readCredentialStamp: async () => {
      if (!blockStamp) return 'stamp-1'
      stampEnteredResolve?.()
      await new Promise((r) => { releaseStamp = r })
      return 'stamp-1'
    },
    log: () => {},
  })
  t.after(() => rt2.stop())
  rt2.start()
  await n2.ready

  first.setControl({ nextSessionId: warmupRaw })
  await n2.peer.call('session.start', { cwd: first.dir, assistant: false, prompt: 'warm up oauth worker' })
  await until('warmup prompt reached ACP', () => first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw), SLOW)
  first.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warmed' } })
  first.pushUpdate({ sessionId: warmupRaw, end: true })
  await until('warmup settled', () => n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === toPersonaId(warmupRaw))?.status !== 'working', SLOW)

  // The first send waits in setup, so the second one queues behind it; then both meet the missing channel.
  blockStamp = true
  const credGate = rt2._checkCredentials(true)
  await stampEntered
  const send1 = n2.peer.call('session.send', { session_id: first.pid, text: 'first, no channel', assistant: true, client_msg_id: 'cmsg-refused-1' })
  const send2 = n2.peer.call('session.send', { session_id: first.pid, text: 'second, no channel', assistant: true, client_msg_id: 'cmsg-refused-2' })
    .then((value) => value, (error) => error)
  blockStamp = false
  releaseStamp()
  await credGate
  const refused = (error) => error?.code === 'channel_required' && error.data?.delivered === 'none' && error.data?.retryable === false
  await assert.rejects(send1, refused)
  const second = await send2
  assert.ok(second?.queued === true || refused(second), `the second send is queued or refused for good, got ${JSON.stringify(second)}`)

  // Nothing stays held: the queue is empty (not paused behind a parked head) and the row says why it stopped.
  await until('the refused input left the queue', () => {
    const row = n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)
    return row && row.status !== 'working' && !(row.queued?.length) && /channel/i.test(row.turn_error || '')
  }, SLOW)
  assert.equal(first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION), false)
})

test('a long queue behind a channel_required head is refused at once with one turn setup, and an input with its channel goes on (#37348)', async (t) => {
  const savedChannel = { id: 'custom-provider', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_EXTENSION_CREDENTIAL: 'example-credential' } }
  const warmupRaw = '33333333-4444-4444-8555-999999999999'
  const first = await startFixture(t)
  await first.n.peer.call('session.start', { cwd: first.dir, assistant: true, channel: savedChannel })
  await first.runtime.stop()

  mkdirSync(join(first.agyDir, 'brain', warmupRaw, '.system_generated', 'logs'), { recursive: true })
  let blockStamp = false
  let stampEnteredResolve
  let releaseStamp
  const stampEntered = new Promise((r) => { stampEnteredResolve = r })
  const lines = []
  const n2 = await startFakeNode(t, { features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'assistant_pids', 'a2a_mcp'] })
  const rt2 = createAgyRuntime({
    agyBin: first.agyBin,
    agyDir: first.agyDir,
    personadBin: first.personadBin,
    home: first.dir,
    socketPath: n2.path,
    exportPollMs: 50,
    readCredentialStamp: async () => {
      if (!blockStamp) return 'stamp-1'
      stampEnteredResolve?.()
      await new Promise((r) => { releaseStamp = r })
      return 'stamp-1'
    },
    log: (line) => lines.push(String(line)),
  })
  t.after(() => rt2.stop())
  rt2.start()
  await n2.ready

  first.setControl({ nextSessionId: warmupRaw })
  await n2.peer.call('session.start', { cwd: first.dir, assistant: false, prompt: 'warm up oauth worker' })
  await until('warmup prompt reached ACP', () => first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw), SLOW)
  first.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warmed' } })
  first.pushUpdate({ sessionId: warmupRaw, end: true })
  await until('warmup settled', () => n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === toPersonaId(warmupRaw))?.status !== 'working', SLOW)

  // The head waits in setup while 120 inputs without a channel queue behind it, then one that brings its channel.
  // A 121-item backlog drains through the fake process and file-backed queue; under a busy 4-CPU runner the default
  // 30 s RPC deadline can expire before the drain finishes, so give this deliberately large backlog a wide deadline.
  const sendBacklog = (params) => n2.peer.call('session.send', params, { timeoutMs: 120_000 })
  const BACKLOG_SLOW = 60_000
  blockStamp = true
  const credGate = rt2._checkCredentials(true)
  await stampEntered
  const head = sendBacklog({ session_id: first.pid, text: 'head, no channel', assistant: true, client_msg_id: 'cmsg-backlog-head' })
  const backlog = []
  for (let i = 0; i < 120; i++) {
    backlog.push(sendBacklog({ session_id: first.pid, text: `backlog ${i}`, assistant: true, client_msg_id: `cmsg-backlog-${i}` })
      .then((value) => value, (error) => error))
  }
  const withChannel = sendBacklog({ session_id: first.pid, text: 'brings its channel', assistant: true, channel: savedChannel, client_msg_id: 'cmsg-backlog-channel' })
    .then((value) => value, (error) => error)
  await until('the whole backlog queued behind the head', () =>
    (n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)?.queued?.length ?? 0) >= 121, BACKLOG_SLOW)
  blockStamp = false
  releaseStamp()
  await credGate
  const refused = (error) => error?.code === 'channel_required' && error.data?.delivered === 'none' && error.data?.retryable === false
  await assert.rejects(head, refused)
  for (const answer of await Promise.all(backlog)) {
    assert.ok(answer?.queued === true || refused(answer), `a backlog send is queued or refused for good, got ${JSON.stringify(answer)}`)
  }

  await until('the input with its channel reached ACP', () =>
    first.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('brings its channel')), BACKLOG_SLOW)
  first.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
  first.pushUpdate({ sessionId: SESSION, end: true })
  await until('the queue is empty and the session idle', () => {
    const row = n2.last('runtime.sessions')?.sessions.find((s) => s.session_id === first.pid)
    return row && row.status !== 'working' && !(row.queued?.length)
  }, BACKLOG_SLOW)
  const answer = await withChannel
  assert.ok(!refused(answer), `the input with its channel is not refused: ${JSON.stringify(answer)}`)

  // One turn setup for the whole backlog, one line for it, and no backlog text ever reached Antigravity.
  assert.equal(lines.filter((l) => /agy prompt setup failed/.test(l)).length, 1, lines.filter((l) => /setup failed|refused for good/.test(l)).join('\n'))
  const once = lines.filter((l) => /agy queue refused for good/.test(l))
  assert.equal(once.length, 1, once.join('\n'))
  assert.match(once[0], /: 12\d input\(s\)$/)
  assert.equal(first.calls().some((c) => c.method === 'session/prompt' && /backlog \d/.test(JSON.stringify(c.params?.prompt))), false)
})

test('steered mid-turn USER_INPUT persists .persona-steered-inputs before brain dir exists and keeps queued:true across settle and cold restart', async (t) => {
  const fx = await startFixture(t)
  // Delete brain/<rawId> beforehand to verify persistSteeredInputs creates it when steering a brand-new conversation.
  rmSync(join(fx.agyDir, 'brain', SESSION), { recursive: true, force: true })

  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'First turn',
    assistant: true,
    client_msg_id: 'cmsg-open',
  })
  await fx.n.peer.call('session.watch', { session_id: fx.pid, since_seq: 0 })
  await until('opening prompt reached ACP', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Before steer.' } })
  await until('live delta arrived', () => fx.n.all('session.delta').some((d) => String(d?.text || '').includes('Before steer.')), SLOW)

  const steerRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'Steered mid-turn',
    steer: true,
    assistant: true,
    client_msg_id: 'cmsg-steer',
  })
  assert.deepEqual(steerRes, { ok: true })
  await until('steered prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

  const steerFile = join(fx.agyDir, 'brain', SESSION, '.persona-steered-inputs')
  assert.equal(existsSync(steerFile), true, 'steered input must persist even before agy creates brain/<rawId>')

  // Export persisted steps without step.steered or client_msg_id to exercise .persona-steered-inputs on settle and cold restart.
  const at = '2026-12-05T14:00:00Z'
  mkdirSync(join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs'), { recursive: true })
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'First turn' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Before steer.' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Steered mid-turn' },
  ]
  const transcript = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  writeFileSync(transcript, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  const liveUsers = await until('the confirmed steer appears in the live transcript', async () => {
    const { items } = await fx.n.peer.call('session.items', { session_id: fx.pid })
    const users = items.filter((it) => it.role === 'user')
    return users.length === 2 && users
  }, SLOW)
  assert.deepEqual(liveUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])
  appendJsonLine(transcript, { ...steps[1], step_index: 3, content: 'After steer.' })
  const db = new DatabaseSync(join(fx.agyDir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 4, ?, ?, ?)').run(SESSION, 'CASCADE_RUN_STATUS_IDLE', 'Steered chat', JSON.stringify([`file://${fx.dir}`]), new Date().toISOString())

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After steer.' } })
  fx.pushUpdate({ end: true })
  await until('settled after steer', () => {
    const r = fx.row()
    return r && r.status !== 'working' && String(r.last_text || '').includes('After steer.')
  }, SLOW)

  const settledItems = await until('settled items include turn_duration', async () => {
    const { items } = await fx.n.peer.call('session.items', { session_id: fx.pid })
    return items?.some((it) => it.kind === 'turn_duration') ? items : false
  }, SLOW)
  const settledUsers = settledItems.filter((it) => it.role === 'user')
  assert.deepEqual(settledUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])
  const settledTds = settledItems.filter((it) => it.kind === 'turn_duration')
  assert.equal(settledTds.length, 1)
  assert.equal(settledTds[0].turn_duration.user_item_id, settledUsers[0].id)

  // Cold restart with the same agyDir must preserve queued:true and opening user_item_id from .persona-steered-inputs.
  await fx.runtime.stop()
  const beforeRestart = fx.n.all('runtime.sessions').length
  const rt2 = createAgyRuntime({
    agyBin: fx.agyBin,
    agyDir: fx.agyDir,
    personadBin: fx.personadBin,
    home: fx.dir,
    socketPath: fx.n.path,
    exportPollMs: 50,
    log: () => {},
  })
  t.after(() => rt2.stop())
  rt2.start()
  await until('cold restarted inventory includes steered session', () => fx.n.all('runtime.sessions').length > beforeRestart && Boolean(fx.row()), SLOW)

  const coldItems = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const coldUsers = coldItems.filter((it) => it.role === 'user')
  assert.deepEqual(coldUsers.map((u) => [u.text, u.queued === true]), [
    ['First turn', false],
    ['Steered mid-turn', true],
  ])
  const coldTds = coldItems.filter((it) => it.kind === 'turn_duration')
  assert.equal(coldTds.length, 1)
  assert.equal(coldTds[0].turn_duration.user_item_id, coldUsers[0].id)
})

test('unsteered follow-up turn after an empty tool-only turn is never marked queued', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'Run tool without prose',
    assistant: true,
    client_msg_id: 'cmsg-empty-1',
  })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
  fx.pushUpdate({ sessionUpdate: 'tool_call', toolCallId: 'tc-1', title: 'run_command', kind: 'execute', status: 'completed', rawInput: { command: 'true' }, content: [{ type: 'text', text: 'ok' }] })
  fx.pushUpdate({ end: true })
  await until('turn 1 settled empty', () => fx.row() && fx.row().status !== 'working', SLOW)

  await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'Ordinary second turn',
    assistant: true,
    client_msg_id: 'cmsg-next-2',
  })
  await until('turn 2 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Second turn reply' } })
  fx.pushUpdate({ end: true })
  await until('turn 2 settled', () => fx.row() && fx.row().status !== 'working' && String(fx.row()?.last_text || '').includes('Second turn reply'), SLOW)

  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const users = items.filter((it) => it.role === 'user' && it.kind === 'text')
  assert.deepEqual(users.map((u) => [u.text, u.queued === true]), [
    ['Run tool without prose', false],
    ['Ordinary second turn', false],
  ])
})

test('session.rewind prunes .persona-steered-inputs entries past the retained prompt count', async (t) => {
  const rawId = '33333333-4444-4555-8666-777777777777'
  const sessionId = toPersonaId(rawId)
  const at = '2026-01-01T00:00:00Z'
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'P1' },
    { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'S2' },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Reply 1' },
    { step_index: 3, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'P3' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'S4' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Reply 2' },
  ]
  const nativeStep = (step) => ({
    type: `CORTEX_STEP_TYPE_${step.type}`,
    metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
    ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
    ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
  })

  const home = mkdtempSync(join(tmpdir(), 'agy-steer-rewind-'))
  const config = join(home, 'config')
  const brainDir = join(config, 'brain', rawId)
  mkdirSync(join(brainDir, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(join(brainDir, '.system_generated', 'logs', 'transcript_full.jsonl'), steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  const steerPath = join(brainDir, '.persona-steered-inputs')
  writeFileSync(steerPath, JSON.stringify([{ ordinal: 2, text: 'S2' }, { ordinal: 4, text: 'S4' }]) + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({
    status: 'CASCADE_RUN_STATUS_IDLE',
    trajectory: { cascadeId: rawId, steps: steps.map(nativeStep) },
  }))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(rawId, 'CASCADE_RUN_STATUS_IDLE', steps.length, 'Steer rewind', JSON.stringify([`file://${home}`]), new Date().toISOString())
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE_REWIND}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir: config, agyBin: binary, socketPath: node.path, log: () => {} })
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await until('rewind inventory loaded', () => node.last('runtime.sessions')?.sessions.length, SLOW)

  const before = (await node.peer.call('session.items', { session_id: sessionId })).items ?? []
  assert.deepEqual(before.filter((it) => it.role === 'user').map((u) => [u.text, u.queued === true]), [
    ['P1', false],
    ['S2', true],
    ['P3', false],
    ['S4', true],
  ])

  await node.peer.call('session.rewind', { session_id: sessionId, prompt: 'P3', occurrence: 1, prompts_after: 1, restore: 'conversation' })
  const keptSteers = JSON.parse(readFileSync(steerPath, 'utf8'))
  assert.deepEqual(keptSteers, [{ ordinal: 2, text: 'S2' }], 'entries past retained prompt count must be pruned on rewind')

  const after = (await node.peer.call('session.items', { session_id: sessionId })).items ?? []
  assert.deepEqual(after.filter((it) => it.role === 'user').map((u) => [u.text, u.queued === true]), [
    ['P1', false],
    ['S2', true],
  ])
  const afterTds = after.filter((it) => it.kind === 'turn_duration')
  assert.equal(afterTds.length, 1)
  assert.equal(afterTds[0].turn_duration.user_item_id, after.find((it) => it.role === 'user').id)
})

test('session.queue.send_now steers head queued item without cancelling active turn and preserves remaining FIFO queue', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Turn 1', assistant: true, client_msg_id: 'cmsg-1' })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Working...' } })

  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Queued first', assistant: true, client_msg_id: 'cmsg-q1' })).queued, true)
  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Queued second', assistant: true, client_msg_id: 'cmsg-q2' })).queued, true)
  await until('both queued visible', () => fx.row()?.queued?.length === 2, SLOW)

  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('head queued item steered via session/prompt', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0, 'eligible send_now must steer without session/cancel')
  await until('only head item leaves queuedTurns in FIFO order', () => {
    const q = fx.row()?.queued
    return Array.isArray(q) && q.length === 1 && q[0] === 'Queued second'
  }, SLOW)

  const at = '2026-12-05T14:10:00Z'
  const transcript = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Turn 1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'Working...' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Queued first' },
  ]
  writeFileSync(transcript, steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
  await until('steered head item marked queued in live session.items', async () => {
    const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
    return items.some((it) => it.client_msg_id === 'cmsg-q1' && it.queued === true)
  }, SLOW)

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After q1' } })
  fx.pushUpdate({ end: true })
  await until('remaining queued second auto-starts turn 2', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  writeFileSync(transcript, [
    ...steps,
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'After q1' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: at, content: 'Queued second' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: at, content: 'After q2' },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')
  const db = new DatabaseSync(join(fx.agyDir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 6, ?, ?, ?)').run(SESSION, 'CASCADE_RUN_STATUS_IDLE', 'FIFO send_now', JSON.stringify([`file://${fx.dir}`]), new Date().toISOString())

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After q2' } })
  fx.pushUpdate({ end: true })
  await until('turn 2 finishes', () => fx.row() && fx.row().status !== 'working' && String(fx.row()?.last_text || '').includes('After q2'), SLOW)

  const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
  const users = items.filter((it) => it.role === 'user')
  assert.deepEqual(users.map((u) => [u.text, u.queued === true]), [
    ['Turn 1', false],
    ['Queued first', true],
    ['Queued second', false],
  ])
  assert.equal(items.filter((it) => it.kind === 'turn_duration').length, 2)
})

test('session.queue.send_now falls back to session/cancel on option change or open permission ask', async (t) => {
  const fx = await startFixture(t)
  await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Base turn', assistant: true })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

  // Option change (mode: plan) must cancel the running prompt rather than steering.
  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Plan turn', mode: 'plan', assistant: true })).queued, true)
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('option change triggers session/cancel and restarts', () =>
    fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
    fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Plan done' } })
  fx.pushUpdate({ end: true })
  await until('plan turn settles', () => fx.row() && fx.row().status !== 'working', SLOW)

  // Open permission ask must also fall back to session/cancel rather than steering.
  fx.n.resolve = () => new Promise(() => {})
  fx.setControl({ askPermission: true })
  await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Ask turn', mode: 'plan', assistant: true })
  await until('permission card raised', () => fx.n.asked.length === 1, SLOW)
  fx.setControl({ askPermission: false })
  assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'After ask', mode: 'plan', assistant: true })).queued, true)
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('open permission ask falls back to session/cancel and starts queued follow-up', () =>
    fx.calls().filter((c) => c.method === 'session/cancel').length === 2 &&
    fx.calls().filter((c) => c.method === 'session/prompt').length === 4, SLOW)
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'After ask done' } })
  fx.pushUpdate({ end: true })
  await until('ask follow-up settles', () => fx.row() && fx.row().status !== 'working', SLOW)
})

test('queues steer: true and cancels on send_now when channel changes instead of steering into stale worker', async (t) => {
  const fx = await startFixture(t)
  const channelA = { id: 'prov-a', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_CRED: 'a' } }
  const channelB = { id: 'prov-b', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_CRED: 'b' } }

  await fx.n.peer.call('session.start', {
    cwd: fx.dir,
    prompt: 'turn on channel A',
    assistant: true,
    channel: channelA,
    client_msg_id: 'cmsg-ch-1',
  })
  await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
  const initsBefore = fx.calls().filter((c) => c.method === 'initialize').length

  // Same channel still steers immediately.
  const sameRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'same channel steer',
    assistant: true,
    channel: channelA,
    steer: true,
    client_msg_id: 'cmsg-ch-same',
  })
  assert.equal(sameRes.queued, undefined, 'unchanged channel must still steer mid-turn')
  await until('same-channel steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

  // Different channel must queue instead of steering into channelA's worker.
  const changedRes = await fx.n.peer.call('session.send', {
    session_id: fx.pid,
    text: 'switch to channel B',
    assistant: true,
    channel: channelB,
    steer: true,
    client_msg_id: 'cmsg-ch-b',
  })
  assert.equal(changedRes.queued, true, 'changed channel must queue instead of steering into active worker')
  assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2, 'channel change must not steer into active turn')

  // send_now must cancel the active turn and rotate to a fresh worker for channelB.
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('send_now cancels turn 1 and starts channel B on a new worker', () =>
    fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
    fx.calls().filter((c) => c.method === 'initialize').length > initsBefore &&
    fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
  const prompts = fx.calls().filter((c) => c.method === 'session/prompt')
  assert.match(JSON.stringify(prompts[2].params.prompt), /switch to channel B/)

  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'channel B reply' } })
  fx.pushUpdate({ end: true })
  await until('channel B turn settles', () => fx.row()?.status !== 'working', SLOW)
})

test('queues steer: true and rotates attested worker when guest_policy or inbox_policy changes mid-turn', async (t) => {
  await t.test('guest_policy change', async (st) => {
    const fx = await startFixture(st)
    const policyWide = { kind: 'guest_chat', tools: ['read_note', 'write_note'], cwd: fx.dir }
    const policyNarrow = { kind: 'guest_chat', tools: ['read_note'], cwd: fx.dir }

    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'guest turn 1',
      assistant: true,
      guest_policy: policyWide,
      guest_token: 'guest-tok-1',
      client_msg_id: 'cmsg-guest-1',
    })
    await until('guest turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.equal(fx.n.guestAttestations.length, 1)

    // Identical guest_policy still steers cleanly.
    const sameRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'same guest policy steer',
      assistant: true,
      guest_policy: { kind: 'guest_chat', tools: ['write_note', 'read_note'], cwd: fx.dir },
      guest_token: 'guest-tok-same',
      steer: true,
      client_msg_id: 'cmsg-guest-same',
    })
    assert.equal(sameRes.queued, undefined, 'equivalent guest_policy must still steer')
    await until('same guest policy steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    // Narrower guest_policy must NOT steer into the wider guest worker.
    const changedRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'narrower guest turn',
      assistant: true,
      guest_policy: policyNarrow,
      guest_token: 'guest-tok-2',
      steer: true,
      client_msg_id: 'cmsg-guest-2',
    })
    assert.equal(changedRes.queued, true, 'changed guest_policy must queue instead of steering')
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2)

    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('send_now cancels turn 1 and attests fresh guest worker with narrower policy', () =>
      fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
      fx.n.guestAttestations.length === 2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    assert.deepEqual(fx.n.guestAttestations[1].tools, ['read_note'])
    assert.notEqual(fx.n.guestAttestations[1].worker_pid, fx.n.guestAttestations[0].worker_pid)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'guest narrowed reply' } })
    fx.pushUpdate({ end: true })
    await until('guest turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('inbox_policy change', async (st) => {
    const fx = await startFixture(st)
    const secretA = join(fx.dir, 'secret-a.txt')
    const secretB = join(fx.dir, 'secret-b.txt')
    const policyA = { deny_read_paths: [secretA] }
    const policyB = { deny_read_paths: [secretA, secretB] }

    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'inbox turn 1',
      assistant: true,
      origin: 'inbox',
      origin_token: 'inbox-tok-1',
      inbox_policy: policyA,
      client_msg_id: 'cmsg-inbox-1',
    })
    await until('inbox turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.equal(fx.n.attestations.length, 1)

    // Identical inbox_policy still steers cleanly.
    const sameRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'same inbox policy steer',
      assistant: true,
      origin: 'inbox',
      origin_token: 'inbox-tok-same',
      inbox_policy: policyA,
      steer: true,
      client_msg_id: 'cmsg-inbox-same',
    })
    assert.equal(sameRes.queued, undefined, 'equivalent inbox_policy must still steer')
    await until('same inbox policy steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    // Stricter inbox_policy must NOT steer into the old inbox worker.
    const changedRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'stricter inbox turn',
      assistant: true,
      origin: 'inbox',
      origin_token: 'inbox-tok-2',
      inbox_policy: policyB,
      steer: true,
      client_msg_id: 'cmsg-inbox-2',
    })
    assert.equal(changedRes.queued, true, 'changed inbox_policy must queue instead of steering')
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2)

    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('send_now cancels turn 1 and attests fresh inbox worker', () =>
      fx.calls().filter((c) => c.method === 'session/cancel').length === 1 &&
      fx.n.attestations.length === 2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    assert.notEqual(fx.n.attestations[1].worker_pid, fx.n.attestations[0].worker_pid)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'inbox stricter reply' } })
    fx.pushUpdate({ end: true })
    await until('inbox turn settles', () => fx.row()?.status !== 'working', SLOW)
  })
})

test('keeps the cut turn and its buffered pendingSteers when send_now cancels setupPending, while explicit interrupt discards them', async (t) => {
  await t.test('send_now during setupPending sends the asked message first and keeps the others in their order', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      assistant: true,
      permission_mode: 'default',
      model: 'test-model',
      effort: 'medium',
    })

    // Hold Turn 1 inside runSetup (set_mode delay) so steer buffers in runner.pendingSteers.
    fx.setControl({ setModeDelayMs: 600 })
    const turn1 = fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'turn 1 delayed setup',
      assistant: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-setup-1',
    })
    await until('turn 1 entered runSetup set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 0)

    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'buffered steer during setup',
      assistant: true,
      steer: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-buffered-steer',
    })
    assert.equal(steerRes.queued, undefined, 'matching steer during setupPending must be accepted into pendingSteers')

    // Queue a second message with a mode change, then trigger send_now while Turn 1 is still in setupPending.
    const queuedRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'queued follow-up after steer',
      assistant: true,
      mode: 'default',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-queued-after',
    })
    assert.equal(queuedRes.queued, true)

    fx.setControl({ setModeDelayMs: 0 })
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await turn1

    // The message Send now was pressed for goes first. Turn 1, cut before it was written, and its buffered steer are
    // kept and follow in the order they were sent.
    const texts = () => fx.calls().filter((c) => c.method === 'session/prompt').map(c => c.params.prompt[0].text)
    for (const [i, text] of ['queued follow-up after steer', 'turn 1 delayed setup', 'buffered steer during setup'].entries()) {
      await until(`${text} reaches ACP`, () => texts().length === i + 1, SLOW)
      assert.equal(texts()[i], text)
      fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `reply ${i}` } })
      fx.pushUpdate({ end: true })
    }
    await until('session settles cleanly', () => fx.row()?.status !== 'working', SLOW)
    assert.equal(texts().length, 3)
  })

  await t.test('explicit session.interrupt during setupPending still discards pendingSteers', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      assistant: true,
      permission_mode: 'default',
      model: 'test-model',
      effort: 'medium',
    })

    fx.setControl({ setModeDelayMs: 600 })
    const turn1 = fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'turn 1 interrupted in setup',
      assistant: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-int-1',
    })
    await until('turn 1 entered runSetup set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)

    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'steer discarded by interrupt',
      assistant: true,
      steer: true,
      mode: 'plan',
      model: 'test-model',
      effort: 'medium',
      client_msg_id: 'cmsg-int-steer',
    })
    assert.equal(steerRes.queued, undefined)

    await fx.n.peer.call('session.interrupt', { session_id: fx.pid })
    await turn1
    await until('session settles idle after interrupt', () => fx.row()?.status !== 'working', SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 0, 'explicit interrupt must discard buffered pendingSteers')
  })
})

test('hardens steer drain bounds, microtask ordering, non-assistant channel switches, and checkCredentials send_now', async (t) => {
  await t.test('non-assistant channel rev bump and switch back to native queue instead of steering', async (st) => {
    const fx = await startFixture(st)
    const chR1 = { id: 'prov-non-asst', auth_mode: 'oauth', rev: 'r1', env: { EXAMPLE_CRED: 'r1' } }
    const chR2 = { id: 'prov-non-asst', auth_mode: 'oauth', rev: 'r2', env: { EXAMPLE_CRED: 'r2' } }
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'agent turn on r1',
      assistant: false,
      channel: chR1,
      client_msg_id: 'cmsg-na-1',
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    const inits1 = fx.calls().filter((c) => c.method === 'initialize').length

    // Same channel rev steers.
    const sameRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'same rev steer',
      assistant: false,
      channel: chR1,
      steer: true,
    })
    assert.equal(sameRes.queued, undefined)
    await until('same rev steer reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    // Bumped rev must queue, not steer.
    const r2Res = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'switch to r2',
      assistant: false,
      channel: chR2,
      steer: true,
    })
    assert.equal(r2Res.queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('r2 starts on fresh pooled worker', () =>
      fx.calls().filter((c) => c.method === 'initialize').length > inits1 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    const inits2 = fx.calls().filter((c) => c.method === 'initialize').length

    // Explicit switch back to native channel must also queue, not steer.
    const nativeRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'switch back to native',
      assistant: false,
      channel: { id: 'native' },
      steer: true,
    })
    assert.equal(nativeRes.queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('native switch starts on native pooled worker', () =>
      fx.calls().filter((c) => c.method === 'initialize').length > inits2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 4, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'native reply' } })
    fx.pushUpdate({ end: true })
    await until('native turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('channel change during setupPending queues instead of buffering in pendingSteers', async (st) => {
    const fx = await startFixture(st)
    const chA = { id: 'prov-setup-a', auth_mode: 'oauth', rev: 'r1' }
    const chB = { id: 'prov-setup-b', auth_mode: 'oauth', rev: 'r1' }
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, channel: chA, permission_mode: 'default' })
    fx.setControl({ setModeDelayMs: 600 })
    const t1 = fx.n.peer.call('session.send', { session_id: fx.pid, text: 'setup turn A', assistant: true, channel: chA, mode: 'plan' })
    await until('entered set_mode', () => fx.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), SLOW)

    const changed = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'setup turn B', assistant: true, channel: chB, mode: 'plan', steer: true })
    assert.equal(changed.queued, true, 'channel change during setupPending must queue, not buffer into pendingSteers')

    fx.setControl({ setModeDelayMs: 0 })
    await t1
    await until('turn A prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'A done' } })
    fx.pushUpdate({ end: true })
    await until('turn B prompt reached ACP after A', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'B done' } })
    fx.pushUpdate({ end: true })
    await until('setupPending channel test settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('bounded steeredPromises drain never deadlocks with promptInactivityMs=0 when ACP ignores cancelled steer', async (st) => {
    const fx = await startFixture(st, { cancelFirstOnly: true }, { promptInactivityMs: 0, interruptSettleMs: 250 })
    const policyWide = { kind: 'guest_chat', tools: ['read_note', 'write_note'], cwd: fx.dir }
    const policyNarrow = { kind: 'guest_chat', tools: ['read_note'], cwd: fx.dir }
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'guest base',
      assistant: true,
      guest_policy: policyWide,
      guest_token: 'gt-1',
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)
    assert.equal((await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'unanswered steer',
      assistant: true,
      guest_policy: policyWide,
      steer: true,
    })).queued, undefined)
    await until('steer prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)

    assert.equal((await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'narrow guest turn',
      assistant: true,
      guest_policy: policyNarrow,
      guest_token: 'gt-2',
      steer: true,
    })).queued, true)

    const startedAt = Date.now()
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('bounded drain aborts stuck steer and rotates guest worker', () =>
      fx.n.guestAttestations.length === 2 &&
      fx.calls().filter((c) => c.method === 'session/prompt').length === 3, SLOW)
    assert.ok(Date.now() - startedAt < 5000, 'bounded drain must not hang indefinitely')
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'rotated ok' } })
    fx.pushUpdate({ end: true })
    await until('rotated guest settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('pipelined steer + interrupt writes session/prompt before session/cancel on warm worker', async (st) => {
    const fx = await startFixture(st, {}, { interruptSettleMs: 1000 })
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'warm turn', assistant: true })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await Promise.all([
      fx.n.peer.call('session.send', { session_id: fx.pid, text: 'pipelined steer', assistant: true, steer: true }),
      fx.n.peer.call('session.interrupt', { session_id: fx.pid }),
    ])
    await until('session settles after pipelined interrupt', () => fx.row()?.status !== 'working', SLOW)

    const methods = fx.calls().map((c) => c.method)
    const cancelIdx = methods.lastIndexOf('session/cancel')
    const lastPromptIdx = methods.lastIndexOf('session/prompt')
    assert.ok(cancelIdx >= 0, 'session/cancel must be sent')
    assert.ok(lastPromptIdx < cancelIdx, `session/prompt (idx ${lastPromptIdx}) must never be sent after session/cancel (idx ${cancelIdx}): ${JSON.stringify(methods)}`)
  })

  await t.test('nativeProxy steer cancelled before _send leaves no phantom USER_INPUT or .persona-steered-inputs and never respawns on crash', async (st) => {
    let holdProxy = false
    let proxyEnteredResolve
    let releaseProxy
    let proxyEntered = new Promise((r) => { proxyEnteredResolve = r })
    const nativeProxy = {
      async check() {
        if (!holdProxy) return
        proxyEnteredResolve?.()
        await new Promise((r) => { releaseProxy = r })
      },
      command: (bin, args, env) => ({ bin, args, env }),
    }
    const fx = await startFixture(st, {}, { nativeProxy, interruptSettleMs: 1000 })
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'proxy base turn', assistant: true, client_msg_id: 'cmsg-px-1' })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    // Hold proxy.check() on the steered prompt, then interrupt before proxy.check() resolves.
    holdProxy = true
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'cancelled before proxy check',
      assistant: true,
      steer: true,
      client_msg_id: 'cmsg-px-phantom',
    })
    assert.equal(steerRes.queued, undefined)
    await proxyEntered

    const interruptDone = fx.n.peer.call('session.interrupt', { session_id: fx.pid })
    await until('session/cancel arrived before proxy.check resolves', () => fx.calls().some((c) => c.method === 'session/cancel'), SLOW)
    holdProxy = false
    releaseProxy()
    await interruptDone
    await until('session settles after proxy-cancelled steer', () => fx.row()?.status !== 'working', SLOW)

    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 1, 'cancelled steer must never write session/prompt after proxy.check()')
    assert.equal(existsSync(join(fx.agyDir, 'brain', SESSION, '.persona-steered-inputs')), false, 'unsent steer must not pollute .persona-steered-inputs')
    const items = (await fx.n.peer.call('session.items', { session_id: fx.pid })).items ?? []
    assert.equal(items.some((it) => it.client_msg_id === 'cmsg-px-phantom' || it.text === 'cancelled before proxy check'), false, 'unsent steer must not leave phantom USER_INPUT')

    // Crash during proxy.check() on steer must NOT respawn an unconfigured ACP worker.
    await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'turn 2 before crash', assistant: true, client_msg_id: 'cmsg-px-2' })
    await until('turn 2 is working and its prompt reached ACP', () =>
      fx.row()?.status === 'working' && fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
    const initsBeforeCrash = fx.calls().filter((c) => c.method === 'initialize').length

    proxyEntered = new Promise((r) => { proxyEnteredResolve = r })
    holdProxy = true
    await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'steer during crash', assistant: true, steer: true, client_msg_id: 'cmsg-px-crash' })
    await proxyEntered
    fx.pushUpdate({ exit: true })
    await until('turn 2 exits on crash', () => fx.row()?.status !== 'working', SLOW)
    holdProxy = false
    releaseProxy()
    await new Promise((r) => setTimeout(r, 150))
    assert.equal(fx.calls().filter((c) => c.method === 'initialize').length, initsBeforeCrash, 'steered prompt must never respawn an unconfigured ACP process after worker exit')
    assert.equal(fx.calls().filter((c) => c.method === 'session/prompt').length, 2)
  })

  await t.test('send_now cancelling during checkCredentials clears cancelling and preserves pendingSteers', async (st) => {
    const warmupRaw = '44444444-5555-4666-8777-888888888888'
    const warmupPid = toPersonaId(warmupRaw)
    let blockStamp = false
    let stampEnteredResolve
    let releaseStamp
    const stampEntered = new Promise((r) => { stampEnteredResolve = r })
    const fx = await startFixture(st, {}, {
      readCredentialStamp: async () => {
        if (!blockStamp) return 'stamp-1'
        stampEnteredResolve?.()
        await new Promise((r) => { releaseStamp = r })
        return 'stamp-1'
      },
    })
    mkdirSync(join(fx.agyDir, 'brain', warmupRaw, '.system_generated', 'logs'), { recursive: true })
    fx.setControl({ nextSessionId: warmupRaw })
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: false, prompt: 'warm up oauth' })
    await until('warmup prompt', () => fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === warmupRaw), SLOW)
    fx.pushUpdate({ sessionId: warmupRaw, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'warm' } })
    fx.pushUpdate({ sessionId: warmupRaw, end: true })
    await until('warmup idle', () => fx.row(warmupPid)?.status !== 'working', SLOW)

    fx.setControl({ nextSessionId: SESSION })
    await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true })

    blockStamp = true
    const credGate = fx.runtime._checkCredentials(true)
    await stampEntered
    const send1 = fx.n.peer.call('session.send', { session_id: fx.pid, text: 'turn 1 in checkCredentials', assistant: true })
    const steerRes = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'steer in checkCredentials', assistant: true, steer: true })
    assert.equal(steerRes.queued, undefined)
    const queuedRes = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'queued after checkCredentials', assistant: true, mode: 'plan' })
    assert.equal(queuedRes.queued, true)

    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    blockStamp = false
    releaseStamp()
    await credGate
    await send1

    // The message Send now was pressed for goes first, then the cut turn's own, then the steer that waited for it.
    const reached = text => () => fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes(text))
    await until('the asked plan turn runs first', reached('queued after checkCredentials'), SLOW)
    assert.equal(reached('steer in checkCredentials')(), false)
    fx.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done 1' } })
    fx.pushUpdate({ sessionId: SESSION, end: true })

    await until('the cut turn goes next', reached('turn 1 in checkCredentials'), SLOW)
    assert.equal(reached('steer in checkCredentials')(), false)
    fx.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done turn 1' } })
    fx.pushUpdate({ sessionId: SESSION, end: true })
    await until('then the preserved steer', reached('steer in checkCredentials'), SLOW)
    // Verify cancelling was cleared: with queuedTurns now empty, steering onto the active turn must succeed.
    const nextSteer = await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'steer after cleared cancelling', assistant: true, steer: true })
    assert.equal(nextSteer.queued, undefined, 'cancelling must be cleared after early checkCredentials exit')
    await until('steer after cleared cancelling reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && c.params?.sessionId === SESSION && JSON.stringify(c.params?.prompt).includes('steer after cleared cancelling')), SLOW)
    fx.pushUpdate({ sessionId: SESSION, sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done 2' } })
    fx.pushUpdate({ sessionId: SESSION, end: true })
    await until('checkCredentials send_now settles', () => fx.row()?.status !== 'working', SLOW)
  })
})

test('mid-turn session.modes keeps active turn steer options in sync', async (t) => {
  await t.test('mid-turn session.modes permission_mode updates steer matching in both directions', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Turn 1 default', assistant: true })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await fx.n.peer.call('session.modes', { session_id: fx.pid, permission_mode: 'plan', assistant: true })
    assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Matches updated plan mode', mode: 'plan', assistant: true })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })

    await until('plan-mode prompt steered without cancelling', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Matches updated plan mode')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0, 'send_now matching updated plan mode must steer without session/cancel')

    // A queued prompt requesting the old default mode must NOT steer into the plan-mode turn.
    assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Needs old default mode', mode: 'default', assistant: true })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('stale default-mode prompt triggers session/cancel', () => fx.calls().filter((c) => c.method === 'session/cancel').length === 1, SLOW)
    await until('default-mode turn starts after cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Needs old default mode')), SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('mid-turn session.modes effort updates steer matching in both directions', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', { cwd: fx.dir, prompt: 'Turn 1 medium', effort: 'medium', assistant: true })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await fx.n.peer.call('session.modes', { session_id: fx.pid, effort: 'high', assistant: true })
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Steer with updated high effort',
      effort: 'high',
      steer: true,
      assistant: true,
    })
    assert.equal(steerRes.queued, undefined, 'steer matching updated high effort must not queue')
    await until('high-effort steer reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Steer with updated high effort')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0)

    // A queued prompt requesting old medium effort must cancel instead of steering into high effort.
    assert.equal((await fx.n.peer.call('session.send', { session_id: fx.pid, text: 'Needs old medium effort', effort: 'medium', assistant: true })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('stale medium-effort prompt triggers session/cancel', () => fx.calls().filter((c) => c.method === 'session/cancel').length === 1, SLOW)
    await until('medium-effort turn starts after cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Needs old medium effort')), SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('mid-turn permission_mode change preserves activeEffort after a stale config_option_update', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'Turn 1 explicit high effort',
      effort: 'high',
      permission_mode: 'default',
      assistant: true,
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    // Stale ACP config_option_update reverts stored thought_level to medium while the turn stays on high.
    fx.pushUpdate({ sessionUpdate: 'config_option_update', configOptions: [{ id: 'thought_level', currentValue: 'medium' }] })
    fx.pushUpdate({ sessionUpdate: 'session_info_update', title: 'stale-effort-echo' })
    await until('stale update processed', () => fx.row()?.title === 'stale-effort-echo', SLOW)

    await fx.n.peer.call('session.modes', { session_id: fx.pid, permission_mode: 'plan', assistant: true })
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Steer with updated plan mode and original high effort',
      mode: 'plan',
      effort: 'high',
      steer: true,
      assistant: true,
    })
    assert.equal(steerRes.queued, undefined, 'permission_mode update must sync activeMode without overwriting activeEffort with stale stored value')
    await until('steered prompt reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Steer with updated plan mode and original high effort')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0)

    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })

  await t.test('mid-turn session.modes orchestrator updates steer matching in both directions', async (st) => {
    const fx = await startFixture(st)
    await fx.n.peer.call('session.start', {
      cwd: fx.dir,
      prompt: 'Turn 1 orchestrator',
      orchestrator: { planner: 'test-model', executor: 'test-model' },
      assistant: true,
    })
    await until('turn 1 prompt reached ACP', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 1, SLOW)

    await fx.n.peer.call('session.modes', {
      session_id: fx.pid,
      orchestrator: { planner: 'other-model' },
      assistant: true,
    })
    const steerRes = await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Steer matching updated orchestrator',
      orchestrator: { planner: 'other-model', executor: 'test-model' },
      steer: true,
      assistant: true,
    })
    assert.equal(steerRes.queued, undefined, 'steer matching merged orchestrator update must not queue')
    await until('updated orchestrator steer reached ACP', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Steer matching updated orchestrator')), SLOW)
    assert.equal(fx.calls().filter((c) => c.method === 'session/cancel').length, 0)

    assert.equal((await fx.n.peer.call('session.send', {
      session_id: fx.pid,
      text: 'Needs old orchestrator planner',
      orchestrator: { planner: 'test-model', executor: 'test-model' },
      assistant: true,
    })).queued, true)
    await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
    await until('stale orchestrator triggers session/cancel', () => fx.calls().filter((c) => c.method === 'session/cancel').length === 1, SLOW)
    await until('old orchestrator turn starts after cancel', () =>
      fx.calls().some((c) => c.method === 'session/prompt' && JSON.stringify(c.params?.prompt).includes('Needs old orchestrator planner')), SLOW)
    fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done' } })
    fx.pushUpdate({ end: true })
    await until('turn settles', () => fx.row()?.status !== 'working', SLOW)
  })
})

test('context-bearing sends need explicit current authority before cold recovery', async (t) => {
  const { fx, history, call, queue, journal } = await heldQueue(t, undefined, ['assistant_write_boundary'])
  await queue('Routine context send', 'ctx-1', {
    context: '<persona-context>\nClock: 10:00\n</persona-context>',
    assistant_write_boundary: false,
    assistant_write_generation: 7,
  })
  await until('queued before restart', () => fx.row()?.queued?.length === 1)
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  assert.equal(data.inputs[0].resumeKey, 'persona-resume-review:v1')
  await fx.restart()
  assert.deepEqual(fx.row()?.queued, ['Routine context send'])
  await assert.rejects(call('session.queue.send_now'), { code: 'queue_changed' })
  assert.deepEqual(history.prompts(), ['Opening turn'])
  await call('session.queue.send_now', { assistant_write_boundary: false, assistant_write_generation: 8 })
  await until('routine send resumed', () => history.prompts().length === 2, SLOW)
  history.input('Routine context send', 'ctx-1')
  history.reply('Recovered cleanly.')
  history.respond(1)
  await until('queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Routine context send'])
})

test('parked non-recovered queue on an idle chat auto-drains when a new sendTurn arrives', async (t) => {
  const fx = await startFixture(t)
  const history = heldPromptExport(fx)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })

  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'First turn', client_msg_id: 'turn-1' })
  await until('first prompt held', () => history.prompts().length === 1, SLOW)
  history.input('First turn', 'turn-1')

  // Queue a follow-up that requires session/set_mode and cause a transient setup failure so runQueue parks it.
  fx.setControl({ failSetMode: true })
  assert.deepEqual(await call('session.send', { assistant: true, text: 'Parked follow-up', client_msg_id: 'parked-1', mode: 'plan' }), { ok: true, queued: true })
  history.reply('First reply.')
  history.respond(0)
  await until('runner parked non-recovered head and went idle', () => fx.runtime.idle() && fx.row()?.queued?.[0] === 'Parked follow-up', SLOW)

  // Clear the transient setup error and send a new message: must auto-drain from the parked head in FIFO order.
  fx.setControl({})
  assert.deepEqual(await call('session.send', { assistant: true, text: 'Trigger auto-drain', client_msg_id: 'drain-2' }), { ok: true, queued: true })
  await until('parked head dispatched first', () => history.prompts().length === 2, SLOW)
  assert.equal(history.prompts()[1], 'Parked follow-up')
  history.input('Parked follow-up', 'parked-1')
  history.reply('Parked reply.')
  history.respond(1)
  await until('new follow-up dispatched second', () => history.prompts().length === 3, SLOW)
  assert.equal(history.prompts()[2], 'Trigger auto-drain')
  history.input('Trigger auto-drain', 'drain-2')
  history.reply('Drained reply.')
  history.respond(2)
  await until('all queued messages drained', () => fx.runtime.idle() && !fx.row()?.queued, SLOW)
  assert.deepEqual(history.prompts(), ['First turn', 'Parked follow-up', 'Trigger auto-drain'])
})

test('open idle PromptSession closes and dispatches an incompatible already-queued head instead of hanging with deadline=0', async (t) => {
  const fx = await startFixture(t, {}, {
    promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 120,
  })
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'First idle-open turn' })
  await until('initial prompt written', () => history.prompts().length === 1, SLOW)
  const text = 'Switch model after idle prompt'
  const queued = await fx.n.peer.call('session.send', {
    session_id: fx.pid, assistant: true, text, client_msg_id: 'q-idle-model', model: 'other-model',
  })
  assert.equal(queued.queued, true)

  // Foreground settles with NO active background tasks, leaving the native prompt open and idle.
  history.input('First idle-open turn')
  history.reply('Foreground finished with no background work.')
  await until('idle native prompt closes and dispatches incompatible head', () => history.prompts().length === 2, SLOW)
  assert.deepEqual(history.prompts(), ['First idle-open turn', text])
  assert.ok(fx.calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'other-model'))
  history.input(text, 'q-idle-model')
  history.reply('Ran on other-model.')
  history.respond(1)
  await until('incompatible head settled cleanly', () => fx.runtime.idle() && !fx.row()?.queued && !fx.row()?.turn_error, SLOW)
})

test('Send Now verified-off profile injection clears historical markers without a disk record', async t => {
  // P1 follow-up to #34785/#35093: after a cold companion restart the Node sends the current
  // verified write-boundary profile on session.queue.send_now. A verified-off profile (false +
  // positive generation) is fresh authority, so review/keyless markers migrate without any
  // persisted write-boundary record.
  const { fx, history, call, queue, journal } = await heldQueue(t, undefined, ['assistant_write_boundary', 'assistant_write_profiles'])
  await queue('Fresh off one', 'fresh-off-1')
  await queue('Fresh off two', 'fresh-off-2')
  await until('both queued before shutdown', () => fx.row()?.queued?.length === 2)
  await fx.runtime.stop()
  const path = journal()
  const data = JSON.parse(readFileSync(path, 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  delete data.inputs[1].resumeKey
  writeFileSync(path, JSON.stringify(data))
  await fx.restart()
  await call('session.queue.send_now', { assistant_write_boundary: false, assistant_write_generation: 42 })
  await until('first head drained with fresh off authority', () => history.prompts().length === 2, SLOW)
  history.input('Fresh off one')
  history.reply('One')
  history.respond(1)
  await until('second head drained', () => history.prompts().length === 3, SLOW)
  history.input('Fresh off two')
  history.reply('Two')
  history.respond(2)
  await until('queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Fresh off one', 'Fresh off two'])
  const migrated = JSON.parse(readFileSync(journal(), 'utf8'))
  assert.ok(migrated.inputs.every(i => typeof i.resumeKey === 'string' && i.resumeKey.length === 64))
})

test('Send Now verified-enforce profile migrates markers and drains into the write gate', async t => {
  // A fresh verified-enforce profile is current authority: the stale marker clears and the queue
  // drains; execution keeps the write gate (the dedicated permission test pins the card path).
  const { fx, history, call, queue, journal } = await heldQueue(t, undefined, ['assistant_write_boundary', 'assistant_write_profiles'])
  await queue('Enforced drain', 'enforced-1')
  await until('queued before shutdown', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  writeFileSync(journal(), JSON.stringify(data))
  await fx.restart()
  await call('session.queue.send_now', { assistant_write_boundary: true, assistant_write_generation: 7 })
  await until('enforced head sent after migration', () => history.prompts().length === 2, SLOW)
  history.input('Enforced drain')
  history.reply('Done')
  history.respond(1)
  await until('enforced queue drained', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'Enforced drain'])
  const migrated = JSON.parse(readFileSync(journal(), 'utf8'))
  assert.ok(migrated.inputs.every(i => typeof i.resumeKey === 'string' && i.resumeKey.length === 64))
})

test('Send Now unverified false profile without generation stays fail-closed', async t => {
  const { fx, call, queue, journal } = await heldQueue(t, undefined, ['assistant_write_boundary', 'assistant_write_profiles'])
  await queue('Unverified off', 'unverified-1')
  await until('queued before shutdown', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  writeFileSync(journal(), JSON.stringify(data))
  await fx.restart()
  await assert.rejects(
    call('session.queue.send_now', { assistant_write_boundary: false }),
    { code: 'queue_changed', data: { delivered: 'none' } },
  )
  assert.deepEqual(fx.rejections.at(-1), rejection('send_now', 'queue_changed', 'review_key', 1))
})


test('verified-off Send Now restores transparent bypass without a Hub permission card', async t => {
  // P1 contract: a verified-off profile on Send Now clears the stale-seed gate AND keeps the
  // owner's silent bypass draining (no per-write Hub card). The fake ACP asks once for a command
  // write; the runtime answers from bypass locally instead of calling interaction.create.
  const { fx, call, queue, journal } = await heldQueue(t, undefined, ['assistant_write_boundary', 'assistant_write_profiles'])
  writeFileSync(join(fx.agyDir, 'settings.json'), JSON.stringify({ agentMode: 'bypassPermissions' }))
  await queue('Bypass drain', 'bypass-drain-1')
  await until('queued before shutdown', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  writeFileSync(journal(), JSON.stringify(data))
  await fx.restart()
  const askedBefore = fx.n.asked.length
  fx.setControl({ askPermission: true })
  await call('session.queue.send_now', { assistant_write_boundary: false, assistant_write_generation: 42 })
  await until('bypass permission answered locally', () => fx.calls().some(c => typeof c.id === 'string' && c.id.startsWith('perm-')), SLOW)
  assert.equal(fx.n.asked.length, askedBefore, 'verified-off bypass must not raise a Hub card')
  const answer = fx.calls().findLast(c => typeof c.id === 'string' && c.id.startsWith('perm-'))
  assert.deepEqual(answer?.result?.outcome, { outcome: 'selected', optionId: 'allow' })
})

test('enforced Send Now still routes writes through the Node permission gate', async t => {
  // In bypassPermissions mode a current enforce profile keeps gateWrite on: the write reaches
  // interaction.create (a real Hub card) rather than the local bypass shortcut.
  const { fx, call, queue, journal } = await heldQueue(t, undefined, ['assistant_write_boundary', 'assistant_write_profiles'])
  writeFileSync(join(fx.agyDir, 'settings.json'), JSON.stringify({ agentMode: 'bypassPermissions' }))
  await queue('Enforced drain', 'enforced-drain-1')
  await until('queued before shutdown', () => fx.row()?.queued?.length === 1)
  await fx.runtime.stop()
  const data = JSON.parse(readFileSync(journal(), 'utf8'))
  data.inputs[0].resumeKey = 'persona-resume-review:v1'
  writeFileSync(journal(), JSON.stringify(data))
  await fx.restart()
  const askedBefore = fx.n.asked.length
  fx.setControl({ askPermission: true })
  await call('session.queue.send_now', { assistant_write_boundary: true, assistant_write_generation: 7 })
  await until('enforced write reached the Hub gate', () => fx.n.asked.length > askedBefore, SLOW)
  const card = fx.n.asked.at(-1)
  assert.equal(card.session_id, fx.pid)
  assert.ok(card.tool_name)
})

test('queued sandboxed turn and Send Now report write_sandboxed only once replaced worker activates', async t => {
  if (process.platform === 'win32') return t.skip('unix env wrapper')
  const { fx, history, call } = await heldQueue(t, undefined, ['assistant_write_boundary', 'assistant_write_profiles'])
  assert.deepEqual(fx.n.last('runtime.assistant_pids')?.write_sandboxed, {})
  assert.deepEqual(fx.n.last('runtime.assistant_pids')?.write_profiles, {})
  const sandbox = ['/usr/bin/env', 'PERSONA_ACP_WRAPPER=fixture']
  const tightenedSandbox = ['/usr/bin/env', 'PERSONA_ACP_WRAPPER=tightened']
  assert.equal((await call('session.send', { assistant: true, text: 'Sandboxed queued', client_msg_id: 'sb-1', assistant_write_boundary: true, assistant_write_generation: 2, assistant_sandbox: sandbox, assistant_write_profile: 'profile-wide' })).queued, true)
  assert.equal(fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid], undefined)
  assert.equal(fx.n.last('runtime.assistant_pids')?.write_profiles?.[fx.pid], undefined)
  history.reply('Unsandboxed done')
  history.respond(0)
  await until('sandboxed worker activated', () => history.prompts().length === 2 && fx.n.last('runtime.assistant_pids')?.write_profiles?.[fx.pid] === 'profile-wide', SLOW)
  assert.equal(fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid], true)
  // Tightening writable roots on an active turn invalidates the old live worker's reported profile until replaced.
  await call('session.modes', { assistant: true, assistant_write_boundary: true, assistant_write_generation: 3, assistant_sandbox: tightenedSandbox, assistant_write_profile: 'profile-tight' })
  await until('tightened profile clears old live worker report', () => fx.n.last('runtime.assistant_pids')?.write_profiles?.[fx.pid] === undefined && fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid] === undefined, SLOW)
  assert.equal((await call('session.send', { assistant: true, text: 'Tightened queued', client_msg_id: 'sb-tight', assistant_write_boundary: true, assistant_write_generation: 3, assistant_sandbox: tightenedSandbox, assistant_write_profile: 'profile-tight' })).queued, true)
  history.input('Sandboxed queued', 'sb-1'); history.reply('Sandboxed done'); history.respond(1)
  await until('tightened worker activated with new profile', () => history.prompts().length === 3 && fx.n.last('runtime.assistant_pids')?.write_profiles?.[fx.pid] === 'profile-tight', SLOW)
  assert.equal(fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid], true)
  assert.equal((await call('session.send', { assistant: true, text: 'Unsandboxed next', client_msg_id: 'sb-2', assistant_write_boundary: true, assistant_write_generation: 4 })).queued, true)
  await until('downgrade clears write_sandboxed', () => fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid] === undefined && fx.n.last('runtime.assistant_pids')?.write_profiles?.[fx.pid] === undefined, SLOW)
  history.input('Tightened queued', 'sb-tight'); history.reply('Tightened done'); history.respond(2)
  await until('unsandboxed turn active', () => history.prompts().length === 4 && fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid] === undefined, SLOW)
  assert.equal((await call('session.send', { assistant: true, text: 'SendNow sandboxed', client_msg_id: 'sb-3', assistant_write_boundary: true, assistant_write_generation: 5 })).queued, true)
  await call('session.queue.send_now', { assistant_write_boundary: true, assistant_write_generation: 6, assistant_sandbox: tightenedSandbox, assistant_write_profile: 'profile-sendnow' })
  await until('send_now sandboxed worker activated', () => history.prompts().length === 5 && fx.n.last('runtime.assistant_pids')?.write_profiles?.[fx.pid] === 'profile-sendnow', SLOW)
  assert.equal(fx.n.last('runtime.assistant_pids')?.write_sandboxed?.[fx.pid], true)
  history.input('SendNow sandboxed', 'sb-3'); history.reply('Done'); history.respond(4)
  await until('queue drained', () => fx.runtime.idle(), SLOW)
})

// agy takes one request for the turn and one for each message that joins it. A model error can end the turn with one
// of them unanswered for good (#41373).
const STREAM_ERROR = 'API error (attempt 7): stream error: stream ID 431; INTERNAL_ERROR; received from peer'

async function failedJoinedTurn(t, { options, asks = false, error = STREAM_ERROR, native = {}, joinedAt = -60_000, before = () => {} } = {}) {
  const logs = []
  const held = await heldQueue(t, { bgWaitGraceMs: 150, log: line => logs.push(line), ...options })
  const { fx, history, call } = held
  if (asks) {
    fx.n.resolve = () => new Promise(() => {}) // the card stays open
    fx.setControl({ askPermission: true })
  }
  assert.deepEqual(await call('session.send', { assistant: true, text: 'Also check the tests.', client_msg_id: 'more', steer: true }), { ok: true })
  await until('the message joins the turn', () => history.prompts().length === 2 && (!asks || fx.n.asked.length === 1), SLOW)
  const path = join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')
  const count = () => readFileSync(path, 'utf8').split('\n').filter(Boolean).length
  const step = value => appendJsonLine(path, { step_index: count(), source: 'MODEL', status: 'DONE', created_at: new Date().toISOString(), ...value })
  const db = new DatabaseSync(join(fx.agyDir, 'conversation_summaries.db'), { timeout: 5_000 })
  t.after(() => db.close())
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const summary = ({ status = 'CASCADE_RUN_STATUS_IDLE', busy = 0, behind = 0 } = {}) =>
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, ?, 0, ?, ?, ?, ?)')
      .run(SESSION, status, busy, count() - behind, 'Chat', JSON.stringify([`file://${fx.dir}`]), new Date().toISOString())
  step({ type: 'PLANNER_RESPONSE', content: 'Looking.' })
  before({ ...held, step })
  if (error) step({ type: 'ERROR_MESSAGE', source: 'SYSTEM', content: error, error, error_code: 2 })
  if (joinedAt !== null) step({ type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Also check the tests.', created_at: new Date(Date.now() + joinedAt).toISOString() })
  summary(native)
  const ended = () => logs.filter(line => line.includes('"agy_joined_turn_failed"')).length
  const shown = () => (({ status, turn_error, turn_error_kind, turn_error_code, queued }) => ({ status, turn_error, turn_error_kind, turn_error_code, queued }))(fx.row())
  const cancels = () => fx.calls().filter(c => c.method === 'session/cancel').length
  return { ...held, logs, step, summary, ended, shown, cancels }
}

for (const [what, error] of [
  ['a broken stream', STREAM_ERROR],
  ['a used up quota', 'API error (attempt 1): RESOURCE_EXHAUSTED: You have exhausted your capacity on this model. Your quota will reset after 3h.'],
  ['a lost sign-in', 'API error (attempt 1): 401 UNAUTHENTICATED: Request had invalid authentication credentials.'],
]) {
  for (const [which, answered] of [['the first request', [0]], ['the second request', [1]], ['no request', []]]) {
    test(`${what} ends a turn that a message joined when agy answers ${which}`, async t => {
      const both = await failedJoinedTurn(t, { error })
      both.history.respond(0)
      both.history.respond(1)
      await until('both requests answered', () => both.fx.runtime.idle() && both.fx.row()?.status !== 'working', SLOW)
      const expected = both.shown()
      assert.ok(expected.turn_error.includes(error.slice(0, 40)), expected.turn_error)
      const one = await failedJoinedTurn(t, { error })
      for (const index of answered) one.history.respond(index)
      await until('the turn ends', () => one.fx.runtime.idle() && one.fx.row()?.status !== 'working', SLOW)
      assert.deepEqual(one.shown(), expected)
      assert.equal(one.ended(), 1)
      assert.equal(one.cancels(), 0, 'agy is not told to stop')
      assert.deepEqual(one.logs.filter(line => line.includes('"agy_acp_error"')), [], 'giving a request up is no error of agy')
      assert.deepEqual(one.history.prompts(), ['Opening turn', 'Also check the tests.'], 'nothing is sent again')
    })
  }
}

test('a message recorded before the error ends with the turn too, and a restart keeps the error', async t => {
  const one = await failedJoinedTurn(t, { joinedAt: null, before: ({ step }) => {
    step({ type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Also check the tests.' })
    step({ type: 'PLANNER_RESPONSE', content: 'Checking.' })
  } })
  one.history.respond(0)
  await until('the turn ends', () => one.fx.runtime.idle() && one.fx.row()?.status !== 'working', SLOW)
  const expected = one.shown()
  assert.equal(expected.turn_error, STREAM_ERROR)
  await one.fx.restart()
  assert.deepEqual(one.shown(), expected)
  assert.equal(one.history.prompts().length, 2)
})

for (const [what, options] of [
  ['agy still works', { native: { status: 'CASCADE_RUN_STATUS_RUNNING' } }],
  ['agy is not fully idle', { native: { busy: 1 } }],
  ['agy has steps it did not write yet', { native: { behind: 1 } }],
  ['the message is newer than the error', { joinedAt: 60_000 }],
  ['the message is not in the record', { joinedAt: null }],
  ['the turn did not end with an error', { error: '' }],
  ['a background command runs', { before: ({ step }) => step({ type: 'GENERIC', source: 'SYSTEM', status: 'RUNNING',
    content: `Created At: ${new Date().toISOString()}\nTool is running as a background task with task id: ${SESSION}/task-1\nTask Description: Tests\nTask logs are available at: /tmp/task-1.log` }) }],
]) {
  test(`a joined turn goes on while ${what}`, async t => {
    const one = await failedJoinedTurn(t, options)
    one.history.respond(0)
    await new Promise(r => setTimeout(r, 900))
    assert.equal(one.ended(), 0)
    assert.equal(one.fx.row().status, 'working')
  })
}

for (const [what, value] of [
  ['works again', { type: 'PLANNER_RESPONSE', content: 'Trying again.', tool_calls: [{ name: 'view_file', args: {} }] }],
  ['still writes something down', { type: 'SYSTEM_MESSAGE', source: 'SYSTEM', content: 'Background command finished.' }],
]) {
  test(`a joined turn goes on while agy ${what} after the error`, async t => {
    const one = await failedJoinedTurn(t, { options: { bgWaitGraceMs: 1_000 } })
    one.history.respond(0)
    for (let i = 0; i < 2; i++) {
      await new Promise(r => setTimeout(r, 700)) // longer than the wait in all, shorter each time
      one.step(value)
      one.summary()
    }
    await new Promise(r => setTimeout(r, 500))
    assert.equal(one.ended(), 0)
    assert.equal(one.fx.row().status, 'working')
  })
}

test('a joined turn goes on while agy streams text after the error', async t => {
  const one = await failedJoinedTurn(t, { options: { bgWaitGraceMs: 700 } })
  one.history.respond(0)
  for (let i = 0; i < 8; i++) {
    one.fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Trying again. ' } })
    await new Promise(r => setTimeout(r, 200))
  }
  assert.equal(one.ended(), 0)
  assert.equal(one.fx.row().status, 'working')
  await until('the turn ends once agy is quiet', () => one.fx.runtime.idle() && one.ended() === 1, SLOW)
})

test('a joined turn goes on while agy waits for a permission', async t => {
  const one = await failedJoinedTurn(t, { asks: true })
  one.history.respond(0)
  await new Promise(r => setTimeout(r, 900))
  assert.equal(one.ended(), 0)
  assert.equal(one.fx.row().status, 'blocked')
})

// Once the foreground has settled behind a background command, the runtime waits for no answer of the turn any more.
// An error in the work that follows ends at the limit of the foreground, as in a turn that no message joined.
for (const [what, answered] of [['both requests', [0, 1]], ['no request', []]]) {
  test(`a joined turn that fails after a background command ends at the limit when agy answers ${what}`, async t => {
    const task = `${SESSION}/task-1`
    const one = await failedJoinedTurn(t, { error: '', options: { foregroundLimitMs: 2_000 }, before: ({ step }) => {
      step({ type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'run_command', args: { CommandLine: 'sleep 60' } }] })
      step({ type: 'GENERIC', source: 'SYSTEM', status: 'RUNNING',
        content: `Created At: ${new Date().toISOString()}\nTool is running as a background task with task id: ${task}\nTask Description: Tests` })
    } })
    const say = (text, more) => {
      one.step({ type: 'PLANNER_RESPONSE', content: text, ...more })
      one.fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } })
    }
    say('The tests are running.')
    await until('the reply settles behind the command', () => one.fx.row()?.status === 'done' && one.fx.row().background?.length === 1, SLOW)
    const at = new Date().toISOString()
    one.step({ type: 'SYSTEM_MESSAGE', source: 'SYSTEM',
      content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${at} sender=${task} priority=MESSAGE_PRIORITY_HIGH content=Task id "${task}" finished with result: OK\n</SYSTEM_MESSAGE>` })
    say('The tests ended. Reading the log.', { tool_calls: [{ name: 'view_file', args: {} }] })
    await until('the end of the command wakes agy', () => one.fx.row()?.status === 'working', SLOW)
    one.step({ type: 'ERROR_MESSAGE', source: 'SYSTEM', content: STREAM_ERROR, error: STREAM_ERROR, error_code: 2 })
    one.summary()
    for (const index of answered) one.history.respond(index)
    await until('the limit ends the turn', () => one.fx.row()?.status === 'idle' && one.fx.row().turn_error, SLOW)
    assert.equal(one.ended(), 0)
    await one.call('session.send', { assistant: true, text: 'Continue', client_msg_id: 'go-on' })
    await until('the next message reaches agy', () => one.history.prompts().length === 3, SLOW)
    assert.equal(one.history.prompts()[2], 'Continue')
  })
}

test('an error that agy records after the limit of a joined turn is not looked at on every poll', async t => {
  const one = await failedJoinedTurn(t, { error: '', native: { status: 'CASCADE_RUN_STATUS_RUNNING' }, options: { foregroundLimitMs: 700 } })
  const unconfirmed = () => one.fx.row()?.turn_error_code === 'foreground_unconfirmed'
  await until('the limit ends the turn', unconfirmed, SLOW)
  one.step({ type: 'ERROR_MESSAGE', source: 'SYSTEM', content: STREAM_ERROR, error: STREAM_ERROR, error_code: 2 })
  one.summary()
  await new Promise(r => setTimeout(r, 900))
  assert.equal(one.ended(), 0)
  assert.ok(unconfirmed())
})

test('stopping a joined turn that failed stays a stop', async t => {
  const one = await failedJoinedTurn(t, { native: { status: 'CASCADE_RUN_STATUS_RUNNING' } })
  one.history.respond(0)
  await one.call('session.interrupt', {})
  one.summary()
  await until('the stop ends the turn', () => one.fx.runtime.idle(), SLOW)
  assert.equal(one.ended(), 0)
  assert.equal(one.cancels(), 1)
})

test('the next message goes on in the same conversation behind the joined one, and a late answer changes nothing', async t => {
  const { fx, history, call, step, summary, shown, ended } = await failedJoinedTurn(t)
  history.respond(0)
  await until('the turn ends', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  const over = shown()
  const before = fx.calls().length
  await call('session.send', { assistant: true, text: 'Continue', client_msg_id: 'go-on' })
  await until('the next turn reaches agy', () => history.prompts().length === 3, SLOW)
  assert.deepEqual(fx.calls().slice(before).filter(c => ['session/new', 'session/load', 'session/resume'].includes(c.method)), [], 'the session agy has in memory goes on')
  assert.equal(new Set(fx.calls().filter(c => c.method === 'session/prompt').map(c => c.params.sessionId)).size, 1)
  step({ type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Continue' })
  summary({ status: 'CASCADE_RUN_STATUS_RUNNING' })
  await until('the new turn runs', () => fx.row()?.status === 'working', SLOW)
  history.respond(1) // the answer the failed turn never got
  await new Promise(r => setTimeout(r, 600))
  assert.equal(fx.row().status, 'working', 'a late answer does not end the new turn')
  assert.equal(fx.row().turn_error, undefined)
  step({ type: 'PLANNER_RESPONSE', content: 'The tests pass.' })
  summary()
  history.respond(2)
  await until('the new turn is done', () => fx.runtime.idle() && fx.row()?.last_text === 'The tests pass.', SLOW)
  assert.equal(fx.row().turn_error, undefined)
  assert.equal(ended(), 1)
  assert.equal(over.turn_error, STREAM_ERROR)
  const { items } = await call('session.items', { limit: 50 })
  assert.deepEqual(items.filter(i => i.kind === 'text').map(i => [i.role, i.text.replace(/^API Error: /, '')]), [
    ['user', 'Opening turn'], ['assistant', 'Looking.'], ['assistant', STREAM_ERROR],
    ['user', 'Also check the tests.'], ['user', 'Continue'], ['assistant', 'The tests pass.'],
  ])
})

test('a late answer to a joined turn that is over leaves it as it is', async t => {
  const one = await failedJoinedTurn(t)
  one.history.respond(0)
  await until('the turn ends', () => one.fx.runtime.idle() && one.fx.row()?.status !== 'working', SLOW)
  const over = one.shown()
  one.history.respond(1)
  await new Promise(r => setTimeout(r, 600))
  assert.deepEqual(one.shown(), over)
  assert.ok(one.fx.runtime.idle())
})

// A conversation with an Antigravity that behaves like the real one. The opening turn runs until it is cut.
async function realQueue(t, real = {}, options) {
  const fx = await startFixture(t, { real: { hold: ['Opening turn'], ...real } }, options)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  const lines = path => { try { return readFileSync(path, 'utf8').split('\n').filter(Boolean).map(JSON.parse) } catch { return [] } }
  const taken = () => lines(join(fx.dir, 'taken.jsonl'))
  const record = () => lines(join(fx.agyDir, 'brain', SESSION, '.system_generated', 'logs', 'transcript_full.jsonl')).filter(step => step.type === 'USER_INPUT').map(step => step.content)
  const shown = async () => (await call('session.items')).items.filter(item => item.role === 'user').map(item => item.client_msg_id)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('the opening turn is in the record', () => record().length === 1, SLOW)
  // Two messages that cannot join the running turn: each needs a mode of its own.
  for (const [text, client_msg_id, mode] of [['First', 'one', 'plan'], ['Second', 'two', 'default']]) {
    assert.deepEqual(await call('session.send', { assistant: true, text, client_msg_id, mode }), { ok: true, queued: true })
  }
  return { fx, call, taken, record, shown, cuts: () => fx.calls().filter(c => c.method === 'session/cancel').length }
}

test('Send now pressed again right after a message went out: both are read once, in order, and both are shown', async t => {
  const { fx, call, taken, record, shown, cuts } = await realQueue(t, { hold: ['Opening turn', 'First'] })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  await call('session.queue.send_now')
  await until('the second is answered', () => record().includes('Second') && fx.runtime.idle(), SLOW)
  assert.deepEqual(taken(), ['Opening turn', 'First', 'Second'])
  assert.deepEqual(record(), ['Opening turn', 'First', 'Second'])
  assert.deepEqual(await shown(), ['open', 'one', 'two'])
  assert.equal(cuts(), 2)
  assert.equal(fx.row().queued, undefined)
})

test('Send now pressed twice at once: both go out, in the order of the presses', async t => {
  const { fx, call, taken, record, shown } = await realQueue(t, { hold: ['Opening turn', 'First'] })
  await call('session.queue.send_now')
  await until('the first is on its way, not written yet', () => fx.row()?.queued?.join() === 'Second', SLOW)
  assert.deepEqual(taken(), ['Opening turn'])
  await call('session.queue.send_now')
  await until('the second is answered', () => record().includes('Second') && fx.runtime.idle(), SLOW)
  assert.deepEqual(taken(), ['Opening turn', 'First', 'Second'])
  assert.deepEqual(record(), ['Opening turn', 'First', 'Second'])
  assert.deepEqual(await shown(), ['open', 'one', 'two'])
})

test('a cut that comes just as the turn ends does not hit the message after it', async t => {
  const { fx, call, taken, record, shown } = await realQueue(t, { endsBeforeCut: true, strayMs: 60 })
  await call('session.queue.send_now')
  await until('the second is answered', () => record().includes('Second') && fx.runtime.idle(), SLOW)
  assert.deepEqual(taken(), ['Opening turn', 'First', 'Second'])
  assert.deepEqual(record(), ['Opening turn', 'First', 'Second'])
  assert.deepEqual(await shown(), ['open', 'one', 'two'])
})

test('a turn that ends while Send now waits for the record is not cut, and the message goes out next', async t => {
  const { fx, call, taken, record, cuts } = await realQueue(t, { recordMs: 300 })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  const second = call('session.queue.send_now')
  fx.setControl({ real: { recordMs: 0 } })
  await second
  await until('the second is answered', () => record().includes('Second') && fx.runtime.idle(), SLOW)
  assert.deepEqual(record(), ['Opening turn', 'First', 'Second'])
  assert.ok(cuts() <= 2)
})

test('a message that the record never shows stays as unconfirmed, is not sent again, and the next one goes on', async t => {
  const { fx, call, taken, record } = await realQueue(t, { hidden: 'First' })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  await call('session.queue.send_now')
  await until('the second is answered', () => record().includes('Second') && fx.runtime.idle(), SLOW)
  assert.deepEqual(taken(), ['Opening turn', 'First', 'Second'])
  await until('the first is unconfirmed', () => fx.row()?.queued?.join() === 'First' && fx.row().queued_unconfirmed?.join() === '0', SLOW)
  await fx.restart()
  assert.deepEqual([fx.row().queued, fx.row().queued_unconfirmed], [['First'], [0]])
  assert.equal(taken().length, 3)
})

test('Stop pressed while Send now waits for the record: one cut, and nothing goes on', async t => {
  const { fx, call, taken, cuts } = await realQueue(t)
  fx.setControl({ real: { recordMs: 5000 } })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  const pressed = call('session.queue.send_now')
  await new Promise(resolve => setTimeout(resolve, 100))
  await call('session.interrupt', { interactive: true })
  await pressed.catch(() => {})
  await until('stopped', () => fx.runtime.idle() && !fx.row()?.queued, SLOW)
  await new Promise(resolve => setTimeout(resolve, 1200))
  assert.deepEqual(taken(), ['Opening turn', 'First'])
  assert.equal(cuts(), 2)
})

test('Stop does not wait for the record', async t => {
  const { fx, call, taken, cuts } = await realQueue(t)
  fx.setControl({ real: { recordMs: 5000 } })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  const before = Date.now()
  await call('session.interrupt', { interactive: true })
  assert.equal(cuts(), 2)
  assert.ok(Date.now() - before < 800, `${Date.now() - before} ms`)
  await until('stopped', () => fx.runtime.idle(), SLOW)
  await until('nothing waits', () => !fx.row()?.queued, SLOW)
  assert.deepEqual(taken(), ['Opening turn', 'First'])
})

test('Send now on the next message, pressed while the first is still being prepared, sends that one and keeps the first', async t => {
  const fx = await startFixture(t)
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true })
  fx.setControl({ setModeDelayMs: 400 })
  const send = (text, client_msg_id, options) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id, ...options })
  const first = send('First message', 'one', { mode: 'plan' })
  await until('the first is being prepared', () => fx.calls().some(c => c.method === 'session/set_mode'), SLOW)
  assert.deepEqual(await send('Second message', 'two', { mode: 'plan' }), { ok: true, queued: true })
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await first
  await until('the second is out', () => history.prompts().length === 1, SLOW)
  assert.deepEqual(history.prompts(), ['Second message'])
  await until('the first waits', () => fx.row()?.queued?.join() === 'First message', SLOW)
  assert.match(readFileSync(readdirSync(join(fx.agyDir, 'brain', SESSION)).filter(name => name.startsWith('.persona-queue-')).map(name => join(fx.agyDir, 'brain', SESSION, name))[0], 'utf8'), /First message/) // also over a restart
  history.input('Second message', 'two')
  history.reply('Second reply')
  history.respond(0)
  await until('the first follows', () => history.prompts().length === 2, SLOW)
  assert.equal(history.prompts()[1], 'First message')
})

test('Stop right after a cut does not wait either, when the record never comes', async t => {
  const { fx, call, taken, cuts } = await realQueue(t, { hidden: 'First' })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  fx.setControl({ real: { recordMs: 5000 } })
  const pressed = call('session.queue.send_now').catch(() => {})
  await until('the second cut', () => cuts() === 2, SLOW)
  const before = Date.now()
  await call('session.interrupt')
  await until('stopped', () => fx.runtime.idle(), SLOW)
  assert.ok(Date.now() - before < 600, `${Date.now() - before} ms`)
  await pressed
})

test('Send now waits a second for the record of a turn, before and after the cut together', async t => {
  const { call, taken } = await realQueue(t, { hidden: 'First' })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  const before = Date.now()
  await call('session.queue.send_now')
  await until('the second is out', () => taken().includes('Second'), SLOW)
  assert.ok(Date.now() - before < 1700, `${Date.now() - before} ms`)
})

test('a message withdrawn while Send now waits for the record cuts nothing', async t => {
  const { fx, call, taken, cuts } = await realQueue(t, { hold: ['Opening turn', 'First'] })
  fx.setControl({ real: { recordMs: 400, hold: ['First'] } })
  await call('session.queue.send_now')
  await until('the first is out', () => taken().includes('First'), SLOW)
  const pressed = call('session.queue.send_now')
  await new Promise(resolve => setTimeout(resolve, 100))
  await call('session.queue.edit', { keep: [] })
  await pressed
  assert.equal(cuts(), 1)
  assert.equal(fx.row().status, 'working')
})

test('a message cut before it was written keeps its place over a restart', async t => {
  const fx = await startFixture(t)
  heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true })
  fx.setControl({ setModeDelayMs: 400 })
  const send = (text, client_msg_id) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id, mode: 'plan' })
  const first = send('First', 'one')
  await until('the first is being prepared', () => fx.calls().some(c => c.method === 'session/set_mode'), SLOW)
  await send('Second', 'two')
  await send('Third', 'three')
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await first
  await until('the first waits before the third', () => fx.row()?.queued?.join() === 'First,Third', SLOW)
  await fx.restart()
  assert.deepEqual(fx.row().queued.filter(text => text !== 'Second'), ['First', 'Third'])
})

test('the order of the presses holds over a restart also when the cut message came from the queue', async t => {
  const { fx, call } = await realQueue(t, { hold: ['Opening turn'] })
  fx.setControl({ setModeDelayMs: 2_500, real: {} })
  await call('session.queue.send_now')
  await until('the first is being prepared', () => fx.row()?.queued?.join() === 'Second', SLOW)
  await call('session.queue.send_now') // the first takes too long and goes behind the second
  await until('the first waits again', () => fx.row()?.queued?.includes('First'), SLOW)
  await fx.restart() // before the second is written
  assert.deepEqual(fx.row().queued, ['Second', 'First'])
})

test('a message that Stop dropped while a model change was applied before it stays dropped when Send now cuts it', async t => {
  const fx = await startFixture(t), history = heldPromptExport(fx)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('the opening turn is out', () => history.prompts().length === 1, SLOW)
  history.input('Opening turn', 'open')
  await call('session.modes', { model: 'other-model' }) // waits for the turn
  await call('session.send', { assistant: true, text: 'Stopped', client_msg_id: 'one' })
  const { setModel, ensureSessionLoaded } = AgyAcpClient.prototype, slow = {}
  const slowOnce = (name, original, ms) => t.mock.method(AgyAcpClient.prototype, name, async function (...args) {
    if (!slow[name]) { slow[name] = true; await new Promise(resolve => setTimeout(resolve, ms)) }
    return original.apply(this, args)
  })
  slowOnce('setModel', setModel, 500)
  history.reply('Opening reply')
  history.respond(0)
  await until('the change is applied, the message has left the queue', () => slow.setModel, SLOW)
  slowOnce('ensureSessionLoaded', ensureSessionLoaded, 1_500) // now: the change loads the conversation too
  await call('session.interrupt', { interactive: true })
  await call('session.send', { assistant: true, text: 'Next', client_msg_id: 'two', mode: 'plan' })
  await until('the stopped one is being prepared', () => slow.ensureSessionLoaded, SLOW)
  await call('session.queue.send_now')
  await until('the next one is out', () => history.prompts().length === 2, SLOW)
  history.input('Next', 'two')
  history.reply('Next reply')
  history.respond(1)
  await until('nothing runs', () => fx.runtime.idle(), SLOW)
  await new Promise(resolve => setTimeout(resolve, 300))
  assert.deepEqual(history.prompts(), ['Opening turn', 'Next'])
  assert.equal(fx.row().queued, undefined)
})

for (const step of ['ensureSessionLoaded', 'setMode']) test(`a message whose own preparation fails (${step}) after Send now cut it is not sent later, as its sender heard that it was not sent`, async t => {
  const fx = await startFixture(t)
  const history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true })
  const original = AgyAcpClient.prototype[step], gate = Promise.withResolvers()
  let calls = 0
  t.mock.method(AgyAcpClient.prototype, step, async function (...args) {
    if (++calls > 1) return original.apply(this, args)
    await gate.promise
    throw new Error('Refused by the program')
  })
  const send = (text, client_msg_id, mode) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id, mode })
  const first = send('First', 'one', 'plan').then(() => 'sent', error => error.message)
  await until('the first is being prepared', () => calls === 1, SLOW)
  await send('Second', 'two', 'default')
  await fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  gate.resolve()
  assert.match(await first, /Refused by the program/)
  await until('the second is out', () => history.prompts().length === 1, SLOW)
  history.input('Second', 'two')
  history.reply('Second reply')
  history.respond(0)
  await until('nothing runs', () => fx.runtime.idle(), SLOW)
  await new Promise(resolve => setTimeout(resolve, 200))
  assert.deepEqual(history.prompts(), ['Second'])
  assert.equal(fx.row().queued, undefined)
})

test('Send now pressed twice after a restart: the first message is out before the second press cuts', async t => {
  const { fx, history, call, queue } = await heldQueue(t)
  await queue('First', 'one')
  await queue('Second', 'two')
  await fx.restart()
  const original = AgyAcpClient.prototype.ensureSessionLoaded
  let loads = 0
  t.mock.method(AgyAcpClient.prototype, 'ensureSessionLoaded', async function (...args) {
    const loaded = await original.apply(this, args)
    loads++
    await new Promise(resolve => setTimeout(resolve, 400))
    return loaded
  })
  const one = call('session.queue.send_now') // answered only once the first message is out
  await until('the first is being prepared', () => loads > 0, SLOW)
  assert.deepEqual(fx.row().queued, ['Second'])
  const two = call('session.queue.send_now')
  await until('one is out', () => history.prompts().length >= 2, SLOW)
  assert.equal(history.prompts()[1], 'First')
  history.input('First', 'one')
  await Promise.all([one, two])
  await until('both are out', () => history.prompts().length === 3, SLOW)
  assert.deepEqual(history.prompts(), ['Opening turn', 'First', 'Second'])
})

test('the turn ends while the first press waits for its record: the second press lets the first message out', async t => {
  const fx = await startFixture(t)
  const history = heldPromptExport(fx)
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, ...params })
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('the opening turn is out', () => history.prompts().length === 1, SLOW)
  for (const [text, client_msg_id, mode] of [['First', 'one', 'plan'], ['Second', 'two', 'default']]) await call('session.send', { assistant: true, text, client_msg_id, mode })
  fx.setControl({ setModeDelayMs: 300 })
  const pressed = call('session.queue.send_now') // the opening turn is not in the record yet
  await new Promise(resolve => setTimeout(resolve, 60))
  fx.pushUpdate({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Opening reply' } })
  fx.pushUpdate({ end: true })
  await pressed
  await until('the first is being prepared', () => fx.row()?.queued?.join() === 'Second', SLOW)
  assert.equal(fx.calls().filter(c => c.method === 'session/cancel').length, 0)
  const second = call('session.queue.send_now')
  await until('one is out', () => history.prompts().length === 2, SLOW)
  assert.equal(history.prompts()[1], 'First')
  history.input('First', 'one')
  await second
  await until('the second is out', () => history.prompts().at(-1) === 'Second', SLOW)
})

test('a press whose message was withdrawn does not use up the second of the next press', async t => {
  const { fx, call, taken, record, cuts } = await realQueue(t, { hold: ['Opening turn', 'Joined'], recordMs: 40 })
  await call('session.queue.edit', { keep: [] })
  fx.setControl({ real: { recordMs: 1_500, hold: ['Opening turn', 'Filler'] } })
  await call('session.send', { assistant: true, text: 'Filler', client_msg_id: 'fill', steer: true })
  await call('session.send', { assistant: true, text: 'Gone', client_msg_id: 'gone', mode: 'plan' })
  const withdrawn = call('session.queue.send_now')
  await new Promise(resolve => setTimeout(resolve, 30))
  await call('session.queue.edit', { keep: [] })
  await withdrawn
  assert.equal(cuts(), 0)
  await until('the filler is in the record', () => record().includes('Filler'), SLOW)
  fx.setControl({ real: { recordMs: 40, hold: ['Opening turn', 'Filler', 'Joined'] } })
  await call('session.send', { assistant: true, text: 'Joined', client_msg_id: 'joined', steer: true })
  await call('session.send', { assistant: true, text: 'Next', client_msg_id: 'next', mode: 'plan' })
  await call('session.queue.send_now')
  await until('the next one is answered', () => taken().includes('Next') && fx.runtime.idle(), SLOW)
  assert.deepEqual(record(), ['Opening turn', 'Filler', 'Joined', 'Next'])
})

test('messages that joined a turn and were not written yet when Send now cut that turn go on in the queue, in their order', async t => {
  const fx = await startFixture(t), history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true })
  const send = (text, client_msg_id, options) => fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text, client_msg_id, ...options })
  const original = AgyAcpClient.prototype.prompt, gate = Promise.withResolvers()
  let writes = 0
  t.mock.method(AgyAcpClient.prototype, 'prompt', async function (...args) { // as within the 100 ms after a cut
    if (++writes <= 3) await gate.promise
    return original.apply(this, args)
  })
  assert.equal((await send('First', 'one')).queued, undefined)
  for (const [text, id] of [['Joins', 'two'], ['Joins too', 'three']]) assert.equal((await send(text, id, { steer: true })).queued, undefined)
  await until('all wait to be written', () => writes === 3, SLOW)
  assert.equal((await send('Pressed', 'four', { mode: 'plan' })).queued, true)
  const pressed = fx.n.peer.call('session.queue.send_now', { session_id: fx.pid })
  await until('the turn is cut', () => fx.calls().some(c => c.method === 'session/cancel'), SLOW)
  gate.resolve()
  await pressed
  const order = ['Pressed', 'First', 'Joins', 'Joins too']
  for (const [i, text] of order.entries()) {
    await until(`${text} is out`, () => history.prompts().length === i + 1, SLOW)
    history.input(text)
    history.reply(`Reply to ${text}`)
    history.respond(i)
  }
  await until('nothing runs', () => fx.runtime.idle(), SLOW)
  assert.deepEqual(history.prompts(), order)
})

test('a message that joins a turn and cannot be written still shows its error', async t => {
  const nativeProxy = { down: false, async check() { if (this.down) throw new Error('The local proxy does not answer') }, command: (bin, args, env) => ({ bin, args, env }) }
  const fx = await startFixture(t, {}, { nativeProxy }), history = heldPromptExport(fx)
  await fx.n.peer.call('session.start', { cwd: fx.dir, assistant: true, prompt: 'Running', client_msg_id: 'run' })
  await until('it runs', () => history.prompts().length === 1, SLOW)
  history.input('Running', 'run')
  nativeProxy.down = true
  await fx.n.peer.call('session.send', { session_id: fx.pid, assistant: true, text: 'Joins', client_msg_id: 'two', steer: true })
  await until('the row says why', () => /proxy does not answer/.test(fx.row()?.turn_error ?? ''), SLOW)
})

// A message belongs to a sender that still waits for its answer, or to the queue. Whatever goes wrong: one whose sender
// heard that it was not sent never goes out later, and any other one goes out once.
const KINDS = ['sent directly', 'sent directly without an id', 'sent directly to an Agent', 'queued', 'queued before a restart', 'put back before']
const TROUBLES = {
  'nothing else': {},
  'its preparation fails': { fails: 'now' },
  'its next preparation fails': { fails: 'next' },
  'the one before it leaves work in the background': { background: true },
  'its preparation fails and nothing cuts it': { fails: 'now', cut: false },
}
for (const kind of KINDS) for (const [trouble, { fails, background, cut = true }] of Object.entries(TROUBLES)) test(`cut while it is prepared: ${kind}, ${trouble}`, async t => {
  const assistant = kind !== 'sent directly to an Agent', queuedFirst = kind.startsWith('queued')
  const fx = await startFixture(t, {}, { promptInactivityMs: 0, quietSettleMs: 70, exportPollMs: 20, interruptSettleMs: 300 })
  const history = heldPromptExport(fx), original = AgyAcpClient.prototype.ensureSessionLoaded
  let next, prepared = 0, done = 0, held = Boolean(background)
  t.mock.method(AgyAcpClient.prototype, 'ensureSessionLoaded', async function (...args) {
    const step = next
    next = undefined
    prepared++
    if (step?.ms) await new Promise(resolve => setTimeout(resolve, step.ms))
    if (step?.fails) throw new Error('Refused by the program')
    return original.apply(this, args)
  })
  const call = (method, params) => fx.n.peer.call(method, { session_id: fx.pid, assistant, ...params })
  // Different models: neither can join the other's turn.
  const send = (text, client_msg_id, model) => call('session.send', { text, client_msg_id, model }).then(() => 'ok', () => 'failed')
  const answer = async () => { // whatever is out by now
    for (; done < history.prompts().length; done++) {
      const text = history.prompts()[done]
      history.input(text)
      if (text === 'Second' && held) { held = false; history.backgroundTask(1, 'Long job'); history.reply('In the background.'); await new Promise(resolve => setTimeout(resolve, 600)) }
      history.reply(`Reply to ${text}`)
      history.respond(done)
    }
  }
  const quiet = () => fx.runtime.idle() && !fx.row()?.queued?.length && done === history.prompts().length
  const drained = async () => { // the row can list a message again a moment after the runtime rests
    await answer()
    if (!quiet()) return false
    await new Promise(resolve => setTimeout(resolve, 250))
    return quiet()
  }
  await call('session.start', { cwd: fx.dir, prompt: 'Opening turn', client_msg_id: 'open' })
  await until('the opening turn is out', () => history.prompts().length === 1, SLOW)
  const id = kind === 'sent directly without an id' ? undefined : 'one'
  let first
  if (queuedFirst) {
    first = send('First', id, kind === 'queued' ? 'other-model' : undefined)
    assert.equal(await first, 'ok')
    if (kind === 'queued before a restart') await fx.restart()
    else await until('the first waits', () => fx.row()?.queued?.length === 1, SLOW)
  } else {
    await answer()
    await until('the opening turn is over', () => fx.runtime.idle(), SLOW)
  }
  const slow = { ms: queuedFirst ? 1_200 : 250, fails: fails === 'now' && kind !== 'put back before' }
  next = slow
  let before = prepared
  if (kind === 'queued') await answer() // it starts by itself
  else if (kind === 'queued before a restart') void call('session.queue.send_now').catch(() => {})
  else first = send('First', id, 'other-model')
  await until('the first is being prepared', () => prepared > before, SLOW)
  assert.equal(await send('Second', 'two', kind === 'queued before a restart' ? undefined : 'test-model'), 'ok')
  if (cut || kind === 'put back before') await call('session.queue.send_now').catch(() => {})
  if (kind === 'put back before') { // and once more, now from the queue
    await until('the second is out', () => history.prompts().at(-1) === 'Second', SLOW)
    assert.equal(await first, 'ok')
    before = prepared
    next = { ms: 1_200, fails: fails === 'now' }
    await answer()
    held = Boolean(background)
    await until('the first is being prepared again', () => prepared > before, SLOW)
    assert.equal(await send('Second', 'three', 'test-model'), 'ok')
    if (cut) await call('session.queue.send_now').catch(() => {})
  }
  if (cut) await until('the pressed one goes out without another press', () => history.prompts().filter(text => text === 'Second').length === (kind === 'put back before' ? 2 : 1), 5_000)
  if (fails === 'next') next = { fails: true }
  const heard = await first
  for (let press = 0; press < 5 && !await until('all are answered', drained, 1_000).then(() => true, () => false); press++) await call('session.queue.send_now').catch(() => {})
  const out = history.prompts().slice(1)
  assert.deepEqual({ heard, first: out.filter(text => text === 'First').length, second: out.filter(text => text === 'Second').length, queued: fx.row()?.queued },
    { heard, first: heard === 'ok' ? 1 : 0, second: kind === 'put back before' ? 2 : 1, queued: undefined })
})


test('a relay withdrawn before dispatch returns a definitive refusal after restart', async t => {
  const { fx, call, queue } = await heldQueue(t)
  await queue('Earlier input', 'first')
  const send = () => call('session.send', { assistant: true, text: 'Review the draft', once_id: 'relay-review' })
  assert.equal((await send()).queued, true)
  await fx.restart()
  await call('session.queue.edit', { keep: [0] })
  await fx.restart()
  await assert.rejects(send(), { code: 'input_dismissed', data: { delivered: 'none' } })
  assert.deepEqual(fx.row().queued, ['Earlier input'])
})
