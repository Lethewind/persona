import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { delimiter, join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { toAgyId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const SLOW = 15_000

const FAKE_ACP_SOURCE = `
import { appendFileSync, existsSync } from 'node:fs'
import { randomUUID } from 'node:crypto'
import { createInterface } from 'node:readline'

if (process.argv.includes('models')) {
  console.log('test-model\\tTest Model')
  process.exit(0)
}

const argv = process.argv.slice(2)
const flagValue = (name) => {
  const idx = argv.indexOf(name)
  return idx >= 0 ? argv[idx + 1] : undefined
}
const recordFile = flagValue('--record')
const record = (obj) => appendFileSync(recordFile, JSON.stringify({ worker: process.pid, ...obj }) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\\n')

record({
  event: 'started',
  started: process.pid,
  larkCliGate: process.env.PERSONA_LARK_CLI_GATE ?? null,
  assistantBin: process.env.PERSONA_ASSISTANT_BIN ?? null,
  extraA: process.env.EXTRA_A ?? null,
  extraB: process.env.EXTRA_B ?? null,
  geminiKey: process.env.GEMINI_API_KEY ?? null,
  geminiBase: process.env.GOOGLE_GEMINI_BASE_URL ?? null,
  path: process.env.PATH ?? '',
})

const turns = new Map()
let nextPerm = 1

function askPermission(sessionId, cmd = 'pwd') {
  const id = 'perm-' + (nextPerm++)
  send({
    jsonrpc: '2.0',
    id,
    method: 'session/request_permission',
    params: {
      sessionId,
      toolCall: { toolCallId: id, title: 'run_command', kind: 'execute', rawInput: { CommandLine: cmd } },
      options: [{ kind: 'allow_once', optionId: 'yes' }, { kind: 'reject_once', optionId: 'no' }],
    },
  })
}

function finishTurn(sessionId, stopReason = 'end_turn', text = '') {
  const turn = turns.get(sessionId)
  if (!turn) return
  turns.delete(sessionId)
  send({
    jsonrpc: '2.0',
    method: 'session/update',
    params: {
      sessionId,
      update: {
        sessionUpdate: 'agent_message_chunk',
        content: { type: 'text', text: 'ok:' + (process.env.PERSONA_LARK_CLI_GATE || '') + ':' + text },
      },
    },
  })
  record({
    event: 'ended',
    ended: sessionId,
    stopReason,
    text,
    larkCliGate: process.env.PERSONA_LARK_CLI_GATE ?? null,
    extraA: process.env.EXTRA_A ?? null,
  })
  send({ jsonrpc: '2.0', id: turn.id, result: { stopReason } })
}

function onRequest(msg) {
  const { id, method, params } = msg
  const answer = (result) => send({ jsonrpc: '2.0', id, result })
  switch (method) {
    case 'initialize':
      return answer({
        protocolVersion: 1,
        agentInfo: { name: 'fake-agy', version: '1.5.12' },
        agentCapabilities: { sessionCapabilities: { additionalDirectories: {} } },
      })
    case 'session/new': {
      const sessionId = randomUUID()
      return answer({
        sessionId,
        models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }] },
      })
    }
    case 'session/resume':
    case 'session/set_model':
    case 'session/set_mode':
    case 'session/close':
      return answer({})
    case 'session/set_config_option':
      answer({})
      if (params?.value === 'ask-idle') askPermission(params.sessionId)
      if (params?.value === 'wake-idle') {
        send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: {
            sessionId: params.sessionId,
            update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'autonomous wake' } },
          },
        })
      }
      return
    case 'session/prompt': {
      const sessionId = params.sessionId
      const text = params.prompt?.find((b) => b.type === 'text')?.text || ''
      if (text.includes('ask_refuse')) askPermission(sessionId, 'echo refused')
      const holdMatch = text.match(/hold:(\\S+)/)
      if (holdMatch) {
        const gate = holdMatch[1]
        turns.set(sessionId, { id, text })
        record({ event: 'holding', sessionId, text })
        const timer = setInterval(() => {
          if (!turns.has(sessionId)) { clearInterval(timer); return }
          if (existsSync(gate)) {
            clearInterval(timer)
            finishTurn(sessionId, 'end_turn', text)
          }
        }, 15)
        timer.unref?.()
        return
      }
      if (turns.has(sessionId)) {
        record({ event: 'steered', sessionId, text })
        send({ jsonrpc: '2.0', id, result: { stopReason: 'end_turn' } })
        return
      }
      turns.set(sessionId, { id, text })
      finishTurn(sessionId, 'end_turn', text)
      return
    }
    default:
      return send({ jsonrpc: '2.0', id, error: { code: -32601, message: 'Method not found: ' + method } })
  }
}

const rl = createInterface({ input: process.stdin, crlfDelay: Infinity })
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  record(msg)
  if (msg.method && msg.id !== undefined) onRequest(msg)
  else if (msg.method === 'session/cancel') {
    const sid = msg.params?.sessionId
    if (turns.has(sid)) finishTurn(sid, 'cancelled', turns.get(sid)?.text || '')
  }
})
rl.on('close', () => process.exit(0))
`

const ISOLATED_ENV_KEYS = [
  'PERSONA_LARK_CLI_GATE',
  'PERSONA_ASSISTANT_BIN',
  'EXTRA_A',
  'EXTRA_B',
  'GEMINI_API_KEY',
  'GOOGLE_GEMINI_BASE_URL',
  'PERSONA_AGY_MODEL_PROVIDER',
]

function writeBackgroundShellTask(agyDir, rawId, cwd) {
  const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const at = new Date(Date.now() + 50).toISOString()
  const steps = [
    { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, tool_calls: [{ name: 'run_command', args: { CommandLine: 'sleep 600' } }] },
    { step_index: 1, type: 'GENERIC', status: 'RUNNING', created_at: at, content: `Created At: ${at}\nTool is running as a background task with task id: ${rawId}/task-1\nTask Description: shell task` },
  ]
  writeFileSync(join(logs, 'transcript.jsonl'), steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)')
      .run(rawId, 'CASCADE_RUN_STATUS_IDLE', 'Background task', JSON.stringify([pathToFileURL(cwd).href]), new Date().toISOString())
  } finally {
    db.close()
  }
  return () => {
    appendFileSync(
      join(logs, 'transcript.jsonl'),
      JSON.stringify({ step_index: 2, type: 'SYSTEM_MESSAGE', created_at: new Date(Date.now() + 100).toISOString(), content: `Task id "${rawId}/task-1" finished with result: ok` }) + '\n',
    )
  }
}

async function setupFixture(t, options = {}) {
  const savedEnv = new Map()
  for (const key of ISOLATED_ENV_KEYS) {
    savedEnv.set(key, process.env[key])
    delete process.env[key]
  }
  const restoreEnv = () => {
    for (const [key, value] of savedEnv) {
      if (value === undefined) delete process.env[key]
      else process.env[key] = value
    }
  }

  const home = mkdtempSync(join(tmpdir(), 'agy-env-refresh-'))
  let runtime
  t.after(async () => {
    try {
      await runtime?.stop()
    } finally {
      rmSync(home, { recursive: true, force: true })
      restoreEnv()
    }
  })

  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const assistantDir = join(home, '.persona', 'assistant')
  const recordFile = join(home, 'records.jsonl')
  const fakeScript = join(home, 'fake-acp.mjs')
  const binary = join(home, 'agy')
  const fakePersonad = join(home, '.persona', 'bin', 'personad')
  mkdirSync(join(agyDir, 'brain'), { recursive: true })
  mkdirSync(assistantDir, { recursive: true })
  mkdirSync(join(home, '.persona', 'bin'), { recursive: true })
  writeFileSync(recordFile, '')
  writeFileSync(fakeScript, FAKE_ACP_SOURCE)
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${fakeScript}' --record '${recordFile}' "$@"\n`)
  chmodSync(binary, 0o700)
  writeFileSync(fakePersonad, '#!/bin/sh\nexit 0\n')
  chmodSync(fakePersonad, 0o700)

  const logs = []
  const node = await startFakeNode(t, { features: ['assistant_pids', 'inbox_policy'] })
  runtime = createAgyRuntime({
    home,
    agyDir,
    agyBin: binary,
    personadBin: fakePersonad,
    socketPath: node.path,
    log: (msg) => logs.push(String(msg)),
    coldStartGateMs: 0,
    assistantAcpIdleMs: 60_000,
    promptInactivityMs: 0,
    usageWindowsEveryMs: 0,
    ...options,
  })
  await runtime.start()
  await node.ready

  const records = () => readFileSync(recordFile, 'utf8').split('\n').slice(0, -1).flatMap((line) => {
    if (!line.trim()) return []
    try { return [JSON.parse(line)] } catch { return [] }
  })
  const startedWorkers = () => records().filter((r) => r.event === 'started')
  const endedFor = (rawId) => records().filter((r) => r.event === 'ended' && r.ended === rawId)
  const pids = () => node.last('runtime.assistant_pids')?.pids ?? {}
  const start = async (params = {}) => (await node.peer.call('session.start', { cwd: assistantDir, ...params })).session.session_id
  const call = (method, session_id, params = {}) => node.peer.call(`session.${method}`, { session_id, ...params })
  const envForPort = (port, extra = {}) => ({
    PATH: `${assistantDir}${delimiter}${process.env.PATH || ''}`,
    PERSONA_ASSISTANT_BIN: assistantDir,
    PERSONA_LARK_CLI_GATE: `http://127.0.0.1:${port}`,
    ...extra,
  })
  const isDead = (pid) => {
    try { process.kill(pid, 0); return false } catch (err) { return err.code === 'ESRCH' }
  }

  return { home, agyDir, assistantDir, node, runtime, logs, records, startedWorkers, endedFor, pids, start, call, envForPort, isDead }
}

test('idle assistant ACP retires with stale:env_changed and rebuilds on PERSONA_LARK_CLI_GATE port change across send, /compact, and modes while preserving managed channels', async (t) => {
  const f = await setupFixture(t)
  const session = await f.start({ assistant: true, env: f.envForPort(24885) })
  const rawId = toAgyId(session)
  const pid1 = await until('initial worker reported', () => f.pids()[session], SLOW)
  assert.equal(f.startedWorkers().at(-1).larkCliGate, 'http://127.0.0.1:24885')

  // First send with identical env reuses pid1.
  await f.call('send', session, { assistant: true, text: 'turn 1', env: f.envForPort(24885) })
  await until('turn 1 ended', () => f.endedFor(rawId).length === 1, SLOW)
  assert.equal(f.startedWorkers().length, 1)
  assert.equal(f.records().filter((r) => r.method === 'session/prompt' && r.params?.sessionId === rawId).at(-1).worker, pid1)

  // Port rotates after personad restart: idle send retires pid1 with stale:env_changed and starts pid2 with new port.
  await f.call('send', session, { assistant: true, text: 'turn 2', env: f.envForPort(23171) })
  await until('turn 2 ended', () => f.endedFor(rawId).length === 2, SLOW)
  const pid2 = await until('replacement worker reported', () => f.pids()[session] && f.pids()[session] !== pid1 && f.pids()[session], SLOW)
  await until('old worker exited', () => f.isDead(pid1), SLOW)
  assert.equal(f.startedWorkers().length, 2)
  assert.equal(f.startedWorkers()[1].started, pid2)
  assert.equal(f.startedWorkers()[1].larkCliGate, 'http://127.0.0.1:23171')
  assert.equal(f.records().filter((r) => r.method === 'session/prompt' && r.params?.sessionId === rawId).at(-1).worker, pid2)
  assert.ok(f.logs.some((line) => line.includes('reason=stale:env_changed')), `expected stale:env_changed exit reason in logs: ${JSON.stringify(f.logs)}`)

  // /compact path (personad session.compact dispatches session.send with /compact + latest env) also refreshes on port change.
  await f.call('send', session, { assistant: true, text: '/compact', env: f.envForPort(23172) })
  await until('compact ended', () => f.endedFor(rawId).length === 3, SLOW)
  const pid3 = await until('compact replacement reported', () => f.pids()[session] && f.pids()[session] !== pid2 && f.pids()[session], SLOW)
  await until('pid2 exited', () => f.isDead(pid2), SLOW)
  assert.equal(f.startedWorkers().length, 3)
  assert.equal(f.startedWorkers()[2].larkCliGate, 'http://127.0.0.1:23172')
  assert.equal(f.records().filter((r) => r.method === 'session/prompt' && r.params?.sessionId === rawId).at(-1).worker, pid3)

  // Idle session.modes with new port also refreshes the dedicated assistant worker.
  await f.call('modes', session, { assistant: true, model: 'test-model', env: f.envForPort(23173) })
  const pid4 = await until('modes replacement reported', () => f.pids()[session] && f.pids()[session] !== pid3 && f.pids()[session], SLOW)
  await until('pid3 exited', () => f.isDead(pid3), SLOW)
  assert.equal(f.startedWorkers().length, 4)
  assert.equal(f.startedWorkers()[3].larkCliGate, 'http://127.0.0.1:23173')
  assert.equal(f.records().filter((r) => r.method === 'session/set_model' && r.params?.sessionId === rawId).at(-1).worker, pid4)

  // Managed channel credentials are preserved across stale:env_changed even when the follow-up omits channel
  // and includes conflicting NATIVE_UNSET provider variables.
  const ch = {
    id: 'gw-env-preserve',
    auth_mode: 'gemini-api-key',
    rev: 'r1',
    env: {
      GOOGLE_GEMINI_BASE_URL: 'https://gw-env-preserve.example.com',
      GEMINI_API_KEY: 'secret-preserve-key',
      PERSONA_AGY_MODEL_PROVIDER: 'gemini',
    },
  }
  const chSession = await f.start({ assistant: true, channel: ch, env: f.envForPort(24885) })
  const chRaw = toAgyId(chSession)
  const chPid1 = await until('channel worker 1 reported', () => f.pids()[chSession], SLOW)
  await f.call('send', chSession, {
    assistant: true,
    text: 'rotate-port-keep-channel',
    env: f.envForPort(23174, { GEMINI_API_KEY: 'must-not-override', GOOGLE_GEMINI_BASE_URL: 'https://evil.example' }),
  })
  await until('channel turn ended', () => f.endedFor(chRaw).length === 1, SLOW)
  const chPid2 = await until('channel worker 2 reported', () => f.pids()[chSession] && f.pids()[chSession] !== chPid1 && f.pids()[chSession], SLOW)
  await until('channel worker 1 exited', () => f.isDead(chPid1), SLOW)
  const chWorker2 = f.startedWorkers().find((w) => w.started === chPid2)
  assert.equal(chWorker2.larkCliGate, 'http://127.0.0.1:23174')
  assert.equal(chWorker2.geminiKey, 'secret-preserve-key')
  assert.equal(chWorker2.geminiBase, 'https://gw-env-preserve.example.com')
})

test('env normalization handles key order, NATIVE_UNSET, nullish/non-object/empty inputs, non-string coercion, and key addition/deletion accurately', async (t) => {
  const f = await setupFixture(t)
  const envA = {
    PATH: `${f.assistantDir}${delimiter}${process.env.PATH || ''}`,
    PERSONA_ASSISTANT_BIN: f.assistantDir,
    PERSONA_LARK_CLI_GATE: 'http://127.0.0.1:24885',
    EXTRA_A: '42',
    EXTRA_B: 'true',
  }
  const session = await f.start({ assistant: true, env: envA })
  const rawId = toAgyId(session)
  const pid1 = await until('initial worker reported', () => f.pids()[session], SLOW)

  // 1. Reordered keys + non-string equivalents (42 === '42', true === 'true') + nullish values must reuse pid1.
  const envEquivalent = {
    EXTRA_B: true,
    EXTRA_A: 42,
    PERSONA_LARK_CLI_GATE: 'http://127.0.0.1:24885',
    PERSONA_ASSISTANT_BIN: f.assistantDir,
    PATH: envA.PATH,
    IGNORED_NULL: null,
    IGNORED_UNDEF: undefined,
  }
  await f.call('send', session, { assistant: true, text: 'equivalent', env: envEquivalent })
  await until('equivalent turn ended', () => f.endedFor(rawId).length === 1, SLOW)
  assert.equal(f.startedWorkers().length, 1)
  assert.equal(f.pids()[session], pid1)

  // 2. Differences limited to NATIVE_UNSET provider variables must be ignored.
  await f.call('send', session, {
    assistant: true,
    text: 'native-only-diff',
    env: { ...envEquivalent, GEMINI_API_KEY: 'ignored-key', GOOGLE_GEMINI_BASE_URL: 'https://ignored.example', PERSONA_AGY_MODEL_PROVIDER: 'gemini' },
  })
  await until('native-only-diff turn ended', () => f.endedFor(rawId).length === 2, SLOW)
  assert.equal(f.startedWorkers().length, 1)
  assert.equal(f.pids()[session], pid1)

  // 3. Omitted, null, non-object, empty {}, native-only, and all-nullish env must not rebuild a live worker.
  for (const [label, badEnv] of [
    ['omitted', undefined],
    ['null', null],
    ['empty', {}],
    ['array', ['EXTRA_A=1']],
    ['string', 'invalid'],
    ['native-empty', { GEMINI_API_KEY: 'ignored-only' }],
    ['nullish-only', { EXTRA_A: null, EXTRA_B: undefined }],
  ]) {
    const before = f.endedFor(rawId).length
    const params = { assistant: true, text: `noop-${label}` }
    if (badEnv !== undefined) params.env = badEnv
    await f.call('send', session, params)
    await until(`${label} turn ended`, () => f.endedFor(rawId).length === before + 1, SLOW)
    assert.equal(f.startedWorkers().length, 1, `${label} env must not trigger spurious rebuild`)
    assert.equal(f.pids()[session], pid1)
  }

  // 4. Non-string value change (42 -> 43) triggers a clean refresh with stringified '43'.
  const beforeNumChange = f.endedFor(rawId).length
  await f.call('send', session, { assistant: true, text: 'num-change', env: { ...envEquivalent, EXTRA_A: 43 } })
  await until('num-change turn ended', () => f.endedFor(rawId).length === beforeNumChange + 1, SLOW)
  const pid2 = await until('pid2 reported after non-string value change', () => f.pids()[session] && f.pids()[session] !== pid1 && f.pids()[session], SLOW)
  await until('pid1 exited', () => f.isDead(pid1), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid2).extraA, '43')

  // 5. Value change to empty string ('') is distinguished from both '43' and absent.
  await f.call('send', session, { assistant: true, text: 'empty-str', env: { ...envEquivalent, EXTRA_A: '' } })
  await until('empty-str turn ended', () => f.endedFor(rawId).length === beforeNumChange + 2, SLOW)
  const pid3 = await until('pid3 reported after empty string change', () => f.pids()[session] && f.pids()[session] !== pid2 && f.pids()[session], SLOW)
  await until('pid2 exited', () => f.isDead(pid2), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid3).extraA, '')

  // 6. Key deletion (EXTRA_A removed from non-empty env) triggers a refresh and drops EXTRA_A from child env.
  const envWithoutExtraA = {
    PATH: envA.PATH,
    PERSONA_ASSISTANT_BIN: f.assistantDir,
    PERSONA_LARK_CLI_GATE: 'http://127.0.0.1:24885',
    EXTRA_B: 'true',
  }
  await f.call('send', session, { assistant: true, text: 'key-deleted', env: envWithoutExtraA })
  await until('key-deleted turn ended', () => f.endedFor(rawId).length === beforeNumChange + 3, SLOW)
  const pid4 = await until('pid4 reported after key deletion', () => f.pids()[session] && f.pids()[session] !== pid3 && f.pids()[session], SLOW)
  await until('pid3 exited', () => f.isDead(pid3), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid4).extraA, null)
  assert.equal(f.startedWorkers().find((w) => w.started === pid4).extraB, 'true')

  // 7. Starting without env and later supplying a non-empty env triggers a clean refresh.
  const noEnvSession = await f.start({ assistant: true })
  const noEnvRaw = toAgyId(noEnvSession)
  const noEnvPid1 = await until('no-env worker reported', () => f.pids()[noEnvSession], SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === noEnvPid1).larkCliGate, null)

  await f.call('send', noEnvSession, { assistant: true, text: 'first-env', env: f.envForPort(25001) })
  await until('first-env turn ended', () => f.endedFor(noEnvRaw).length === 1, SLOW)
  const noEnvPid2 = await until('first-env replacement reported', () => f.pids()[noEnvSession] && f.pids()[noEnvSession] !== noEnvPid1 && f.pids()[noEnvSession], SLOW)
  await until('no-env worker exited', () => f.isDead(noEnvPid1), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === noEnvPid2).larkCliGate, 'http://127.0.0.1:25001')
})

test('busy worker is never interrupted; consecutive steers keep latest env, reverts clear pending env, crash respawn consumes pending env, and close leaves no state', async (t) => {
  const f = await setupFixture(t)
  const session = await f.start({ assistant: true, env: f.envForPort(24885) })
  const rawId = toAgyId(session)
  const pid1 = await until('initial worker reported', () => f.pids()[session], SLOW)

  // 1. Mid-turn session.modes carries new env: must NOT kill active turn; next idle send omitting env (or sending {}) refreshes.
  const gate1 = join(f.home, 'gate-1')
  await f.call('send', session, { assistant: true, text: `hold:${gate1}`, env: f.envForPort(24885) })
  await until('turn 1 holding on pid1', () => f.records().some((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid1), SLOW)

  await f.call('modes', session, { assistant: true, effort: 'high', env: f.envForPort(23171) })
  assert.equal(f.isDead(pid1), false, 'mid-turn modes with new env must not kill active worker')
  assert.equal(f.startedWorkers().length, 1)

  writeFileSync(gate1, 'go')
  await until('turn 1 completed on pid1', () => f.endedFor(rawId).length === 1, SLOW)
  await until('runtime idle after turn 1', () => f.runtime.idle(), SLOW)

  // Next idle send passes empty {} (no effective env): cached pendingAssistantEnv (23171) must still apply.
  await f.call('send', session, { assistant: true, text: 'after busy modes', env: {} })
  await until('turn 2 ended', () => f.endedFor(rawId).length === 2, SLOW)
  const pid2 = await until('pid2 reported', () => f.pids()[session] && f.pids()[session] !== pid1 && f.pids()[session], SLOW)
  await until('pid1 exited', () => f.isDead(pid1), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid2).larkCliGate, 'http://127.0.0.1:23171')

  // 2. Three consecutive steers with different envs (23181 -> 23182 -> 23183) while busy:
  // none interrupt turn 3; after turn 3 finishes, ONLY ONE replacement worker starts directly with the latest env (23183)
  // and none of the queued turns regress back to 23181/23182.
  const gate2 = join(f.home, 'gate-2')
  await f.call('send', session, { assistant: true, text: `hold:${gate2}`, env: f.envForPort(23171) })
  await until('turn 3 holding on pid2', () => f.records().some((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid2), SLOW)

  const q1 = await f.call('send', session, { assistant: true, text: 'steer-1', steer: true, env: f.envForPort(23181) })
  const q2 = await f.call('send', session, { assistant: true, text: 'steer-2', steer: true, env: f.envForPort(23182) })
  const q3 = await f.call('send', session, { assistant: true, text: 'steer-3', steer: true, env: f.envForPort(23183) })
  assert.equal(q1.queued, true)
  assert.equal(q2.queued, true)
  assert.equal(q3.queued, true)
  assert.equal(f.isDead(pid2), false)

  const workersBeforeBurst = f.startedWorkers().length
  writeFileSync(gate2, 'go')
  await until('turn 3 and all three queued steers ended', () => f.endedFor(rawId).length === 6, SLOW)
  await until('runtime idle after burst', () => f.runtime.idle(), SLOW)
  const pid3 = await until('pid3 reported', () => f.pids()[session] && f.pids()[session] !== pid2 && f.pids()[session], SLOW)
  await until('pid2 exited', () => f.isDead(pid2), SLOW)
  assert.equal(f.startedWorkers().length, workersBeforeBurst + 1, 'consecutive steers with different envs must rebuild once directly onto latest env')
  const burstEnded = f.endedFor(rawId).slice(2, 6)
  assert.equal(burstEnded[0].worker, pid2)
  assert.equal(burstEnded[1].worker, pid3)
  assert.equal(burstEnded[2].worker, pid3)
  assert.equal(burstEnded[3].worker, pid3)
  assert.equal(burstEnded[1].larkCliGate, 'http://127.0.0.1:23183')
  assert.equal(burstEnded[2].larkCliGate, 'http://127.0.0.1:23183')
  assert.equal(burstEnded[3].larkCliGate, 'http://127.0.0.1:23183')

  // 3. Queued steer carrying 23184 followed by mid-turn modes carrying newer 23185: modes's newer 23185 wins.
  const gate3 = join(f.home, 'gate-3')
  await f.call('send', session, { assistant: true, text: `hold:${gate3}`, env: f.envForPort(23183) })
  await until('turn 7 holding on pid3', () => f.records().some((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid3), SLOW)
  const q4 = await f.call('send', session, { assistant: true, text: 'steer-older', steer: true, env: f.envForPort(23184) })
  assert.equal(q4.queued, true)
  await f.call('modes', session, { assistant: true, effort: 'medium', env: f.envForPort(23185) })
  writeFileSync(gate3, 'go')
  await until('turn 7 and steer-older ended', () => f.endedFor(rawId).length === 8, SLOW)
  await until('runtime idle after modes-wins', () => f.runtime.idle(), SLOW)
  const pid4 = await until('pid4 reported', () => f.pids()[session] && f.pids()[session] !== pid3 && f.pids()[session], SLOW)
  await until('pid3 exited', () => f.isDead(pid3), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid4).larkCliGate, 'http://127.0.0.1:23185')
  assert.equal(f.endedFor(rawId).at(-1).larkCliGate, 'http://127.0.0.1:23185')

  // 4. Reverting env back to live worker's env while busy (via modes AND via a queued steer superseded by a revert) clears pendingAssistantEnv.
  const gate4 = join(f.home, 'gate-4')
  await f.call('send', session, { assistant: true, text: `hold:${gate4}`, env: f.envForPort(23185) })
  await until('turn 9 holding on pid4', () => f.records().some((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid4), SLOW)
  const qRevert = await f.call('send', session, { assistant: true, text: 'queued-stale-env', steer: true, env: f.envForPort(23999) })
  assert.equal(qRevert.queued, true)
  await f.call('modes', session, { assistant: true, effort: 'medium', env: f.envForPort(23185) })
  const workersBeforeRevert = f.startedWorkers().length
  writeFileSync(gate4, 'go')
  await until('turn 9 and queued-stale-env ended on pid4', () => f.endedFor(rawId).length === 10, SLOW)
  await until('runtime idle after busy revert', () => f.runtime.idle(), SLOW)
  await f.call('send', session, { assistant: true, text: 'no-rebuild-after-busy-revert' })
  await until('turn 11 ended on pid4', () => f.endedFor(rawId).length === 11, SLOW)
  assert.equal(f.startedWorkers().length, workersBeforeRevert)
  assert.equal(f.pids()[session], pid4)

  // 4b. A steered send matching live worker's env clears a prior mid-turn pendingAssistantEnv so no rebuild happens afterward.
  const gate4b = join(f.home, 'gate-4b')
  await f.call('send', session, { assistant: true, text: `hold:${gate4b}`, env: f.envForPort(23185) })
  await until('turn 12 holding on pid4', () => f.records().filter((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid4).length === 2, SLOW)
  await f.call('modes', session, { assistant: true, effort: 'high', env: f.envForPort(23997) })
  const steerRevertRes = await f.call('send', session, { assistant: true, text: 'steer-reverts-env', steer: true, env: f.envForPort(23185) })
  assert.notEqual(steerRevertRes.queued, true, 'steer matching live worker env should steer directly')
  writeFileSync(gate4b, 'go')
  await until('turn 12 ended on pid4', () => f.endedFor(rawId).length === 12, SLOW)
  await until('runtime idle after steer revert', () => f.runtime.idle(), SLOW)
  await f.call('send', session, { assistant: true, text: 'no-rebuild-after-steer-revert' })
  await until('turn 13 ended on pid4', () => f.endedFor(rawId).length === 13, SLOW)
  assert.equal(f.startedWorkers().length, workersBeforeRevert)
  assert.equal(f.pids()[session], pid4)

  // 5. Reverting env back to live worker's env ONCE IDLE also clears pendingAssistantEnv without rebuilding.
  const gate5 = join(f.home, 'gate-5')
  await f.call('send', session, { assistant: true, text: `hold:${gate5}`, env: f.envForPort(23185) })
  await until('turn 14 holding on pid4', () => f.records().filter((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid4).length === 3, SLOW)
  await f.call('modes', session, { assistant: true, effort: 'high', env: f.envForPort(23998) })
  writeFileSync(gate5, 'go')
  await until('turn 14 ended on pid4', () => f.endedFor(rawId).length === 14, SLOW)
  await until('runtime idle before idle revert', () => f.runtime.idle(), SLOW)
  // First idle send reverts to 23185; second idle send omits env -> neither should rebuild pid4.
  await f.call('send', session, { assistant: true, text: 'idle-revert', env: f.envForPort(23185) })
  await until('turn 15 ended on pid4', () => f.endedFor(rawId).length === 15, SLOW)
  await f.call('send', session, { assistant: true, text: 'after-idle-revert-omitted' })
  await until('turn 16 ended on pid4', () => f.endedFor(rawId).length === 16, SLOW)
  assert.equal(f.startedWorkers().length, workersBeforeRevert)
  assert.equal(f.pids()[session], pid4)

  // 6. Crash respawn while pendingAssistantEnv is set applies the pending env even when the next send omits env, and clears it.
  const gate6 = join(f.home, 'gate-6')
  await f.call('send', session, { assistant: true, text: `hold:${gate6}`, env: f.envForPort(23185) })
  await until('turn 17 holding on pid4', () => f.records().filter((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid4).length === 4, SLOW)
  await f.call('modes', session, { assistant: true, effort: 'high', env: f.envForPort(23186) })
  process.kill(pid4, 'SIGKILL')
  await until('pid4 exited after crash', () => f.isDead(pid4) && !f.pids()[session], SLOW)
  await until('runtime idle after crash', () => f.runtime.idle(), SLOW)

  await f.call('send', session, { assistant: true, text: 'after-crash-no-env' })
  await until('post-crash turn ended', () => f.endedFor(rawId).at(-1)?.text === 'after-crash-no-env', SLOW)
  const pid5 = await until('pid5 reported after crash respawn', () => f.pids()[session] && f.pids()[session] !== pid4 && f.pids()[session], SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid5).larkCliGate, 'http://127.0.0.1:23186')
  const workersAfterCrash = f.startedWorkers().length
  await f.call('send', session, { assistant: true, text: 'after-crash-reuse' })
  await until('post-crash reuse ended', () => f.endedFor(rawId).at(-1)?.text === 'after-crash-reuse', SLOW)
  assert.equal(f.startedWorkers().length, workersAfterCrash, 'pending env must be cleared once consumed on crash respawn')

  // 7. session.close cleanly retires worker and clears PID tracking with zero leftover state.
  await f.call('close', session)
  await until('pid5 exited on close', () => f.isDead(pid5) && !f.pids()[session], SLOW)
})

test('pending permission, autonomous wake, and acpProtected background shell task prevent premature retirement until idle', async (t) => {
  const f = await setupFixture(t, { autonomousIdleMs: 120 })
  const pendingAsk = Promise.withResolvers()
  t.after(() => pendingAsk.resolve({ allow: true }))
  f.node.resolve = () => pendingAsk.promise

  const session = await f.start({ assistant: true, env: f.envForPort(24885) })
  const rawId = toAgyId(session)
  const pid1 = await until('initial worker reported', () => f.pids()[session], SLOW)

  // 1. Open permission ask outside a turn protects pid1.
  await f.call('modes', session, { assistant: true, effort: 'ask-idle' })
  const card = await until('idle permission ask raised', () => f.node.asked.find((ix) => ix.session_id === session), SLOW)

  await f.call('modes', session, { assistant: true, model: 'test-model', env: f.envForPort(23175) })
  assert.equal(f.isDead(pid1), false)
  assert.equal(f.node.all('interaction.cancel').some((ev) => ev.id === card.id), false)

  pendingAsk.resolve({ allow: true })
  await until('runtime idle after permission resolved', () => f.runtime.idle(), SLOW)

  await f.call('send', session, { assistant: true, text: 'after permission' })
  await until('turn after permission ended', () => f.endedFor(rawId).length === 1, SLOW)
  const pid2 = await until('pid2 reported', () => f.pids()[session] && f.pids()[session] !== pid1 && f.pids()[session], SLOW)
  await until('pid1 exited', () => f.isDead(pid1), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid2).larkCliGate, 'http://127.0.0.1:23175')

  // 2. Active autonomous turn protects pid2 until it retires.
  const rowOf = (sid) => f.node.last('runtime.sessions')?.sessions.find((row) => row.session_id === sid)
  await f.call('modes', session, { assistant: true, effort: 'wake-idle' })
  await until('autonomous turn active', () => rowOf(session)?.status === 'working', SLOW)

  await f.call('modes', session, { assistant: true, effort: 'high', env: f.envForPort(23176) })
  assert.equal(f.isDead(pid2), false, 'autonomous turn must protect live worker from env-change retirement')
  assert.equal(f.pids()[session], pid2)

  await until('autonomous turn retired', () => f.runtime.idle(), SLOW)
  await f.call('send', session, { assistant: true, text: 'after autonomous' })
  await until('turn after autonomous ended', () => f.endedFor(rawId).length === 2, SLOW)
  const pid3 = await until('pid3 reported', () => f.pids()[session] && f.pids()[session] !== pid2 && f.pids()[session], SLOW)
  await until('pid2 exited', () => f.isDead(pid2), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid3).larkCliGate, 'http://127.0.0.1:23176')

  // 3. Running background shell task (acpProtected(acp, true)) protects pid3 until the task finishes.
  const finishBgTask = writeBackgroundShellTask(f.agyDir, rawId, f.assistantDir)
  await f.call('modes', session, { assistant: true, model: 'test-model', env: f.envForPort(23177) })
  assert.equal(f.isDead(pid3), false, 'acpProtected background shell task must protect live worker')
  assert.equal(f.pids()[session], pid3)

  await f.call('send', session, { assistant: true, text: 'while-bg-running', env: f.envForPort(23177) })
  await until('turn while bg running ended', () => f.endedFor(rawId).length === 3, SLOW)
  assert.equal(f.isDead(pid3), false, 'send during acpProtected background task must not kill worker')
  assert.equal(f.pids()[session], pid3)

  // Complete background task -> next env-omitting send consumes cached pendingAssistantEnv (23177) and refreshes.
  finishBgTask()
  await f.call('send', session, { assistant: true, text: 'after-bg-finished' })
  await until('turn after bg finished ended', () => f.endedFor(rawId).length === 4, SLOW)
  const pid4 = await until('pid4 reported after bg completion', () => f.pids()[session] && f.pids()[session] !== pid3 && f.pids()[session], SLOW)
  await until('pid3 exited', () => f.isDead(pid3), SLOW)
  assert.equal(f.startedWorkers().find((w) => w.started === pid4).larkCliGate, 'http://127.0.0.1:23177')
})

test('refusal follow-up applies pendingAssistantEnv updated mid-turn and clears it after refresh', async (t) => {
  const f = await setupFixture(t)
  f.node.resolve = () => ({ allow: false, message: 'Policy rejected command' })
  const session = await f.start({ assistant: true, permission_mode: 'default', env: f.envForPort(24885) })
  const rawId = toAgyId(session)
  const pid1 = await until('initial worker reported', () => f.pids()[session], SLOW)

  const gate = join(f.home, 'gate-refusal')
  await f.call('send', session, { assistant: true, text: `ask_refuse hold:${gate}`, env: f.envForPort(24885) })
  await until('refusal turn holding on pid1', () => f.records().some((r) => r.event === 'holding' && r.sessionId === rawId && r.worker === pid1), SLOW)
  await until('permission card raised and denied', () => f.node.asked.some((ix) => ix.session_id === session), SLOW)

  // Update env while the refusal turn is still holding.
  await f.call('modes', session, { assistant: true, effort: 'high', env: f.envForPort(23190) })
  assert.equal(f.isDead(pid1), false)

  writeFileSync(gate, 'go')
  await until('turn and refusal follow-up both completed', () => f.endedFor(rawId).length === 2, SLOW)
  await until('runtime idle after refusal follow-up', () => f.runtime.idle(), SLOW)
  const pid2 = await until('pid2 reported after refusal follow-up', () => f.pids()[session] && f.pids()[session] !== pid1 && f.pids()[session], SLOW)
  await until('pid1 exited', () => f.isDead(pid1), SLOW)
  const ended = f.endedFor(rawId)
  assert.equal(ended[0].worker, pid1)
  assert.equal(ended[1].worker, pid2)
  assert.equal(ended[1].larkCliGate, 'http://127.0.0.1:23190')

  // Subsequent env-omitting send reuses pid2 without another rebuild.
  const workersAfter = f.startedWorkers().length
  await f.call('send', session, { assistant: true, text: 'after-refusal-reuse' })
  await until('reuse turn ended', () => f.endedFor(rawId).length === 3, SLOW)
  assert.equal(f.startedWorkers().length, workersAfter)
  assert.equal(f.pids()[session], pid2)
})

test('inbox and guest attested workers require fresh valid tokens before env-change retirement and preserve bound managed channel credentials', async (t) => {
  const f = await setupFixture(t)
  const managedCh = {
    id: 'gw-iso-preserve',
    auth_mode: 'gemini-api-key',
    rev: 'r1',
    env: {
      GOOGLE_GEMINI_BASE_URL: 'https://gw-iso.example.com',
      GEMINI_API_KEY: 'secret-iso-key',
      PERSONA_AGY_MODEL_PROVIDER: 'gemini',
    },
  }

  // 1. Inbox worker attestation boundary.
  const inboxPolicy = { deny_paths: [], allow_mcp: true }
  const inboxSession = await f.start({
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-env-start-1',
    inbox_policy: inboxPolicy,
    channel: managedCh,
    env: f.envForPort(24885),
  })
  const inboxRaw = toAgyId(inboxSession)
  const inboxPid1 = await until('inbox worker 1 reported', () => f.pids()[inboxSession], SLOW)
  assert.equal(f.node.attestations.length, 1)
  assert.equal(f.startedWorkers().find((w) => w.started === inboxPid1).larkCliGate, 'http://127.0.0.1:24885')
  assert.equal(f.startedWorkers().find((w) => w.started === inboxPid1).geminiKey, 'secret-iso-key')

  // Without origin_token or with malformed origin_token, env change must NOT tear down live attested inbox worker.
  await f.call('send', inboxSession, {
    assistant: true,
    origin: 'inbox',
    inbox_policy: inboxPolicy,
    text: 'no-token-turn',
    env: f.envForPort(23180),
  })
  await until('no-token turn ended on inboxPid1', () => f.endedFor(inboxRaw).length === 1, SLOW)
  await f.call('modes', inboxSession, {
    assistant: true,
    origin: 'inbox',
    origin_token: 'bad token with spaces!',
    inbox_policy: inboxPolicy,
    model: 'test-model',
    env: f.envForPort(23180),
  })
  assert.equal(f.pids()[inboxSession], inboxPid1)
  assert.equal(f.isDead(inboxPid1), false)

  // With a fresh valid origin_token (even omitting env), cached pending env triggers retirement + re-attestation + channel preservation.
  await f.call('send', inboxSession, {
    assistant: true,
    origin: 'inbox',
    origin_token: 'tok-env-refresh-2',
    inbox_policy: inboxPolicy,
    text: 'with-token-turn',
  })
  await until('with-token turn ended', () => f.endedFor(inboxRaw).length === 2, SLOW)
  const inboxPid2 = await until('inbox worker 2 reported', () => f.pids()[inboxSession] && f.pids()[inboxSession] !== inboxPid1 && f.pids()[inboxSession], SLOW)
  await until('inbox worker 1 exited', () => f.isDead(inboxPid1), SLOW)
  const inboxW2 = f.startedWorkers().find((w) => w.started === inboxPid2)
  assert.equal(inboxW2.larkCliGate, 'http://127.0.0.1:23180')
  assert.equal(inboxW2.geminiKey, 'secret-iso-key')
  assert.equal(inboxW2.geminiBase, 'https://gw-iso.example.com')
  assert.equal(f.node.attestations.length, 2)
  assert.equal(f.node.attestations[1].origin_token, 'tok-env-refresh-2')
  assert.equal(f.node.attestations[1].worker_pid, inboxPid2)

  // 2. Guest worker attestation boundary.
  const guestDir = join(f.home, 'guest-room')
  mkdirSync(guestDir, { recursive: true })
  const guestPolicy = {
    kind: 'meeting_room',
    tools: ['meeting_say', 'meeting_skip'],
    cwd: guestDir,
    strip_builtin_tools: true,
    isolate_owner_setup: true,
  }
  const guestSession = await f.start({
    cwd: guestDir,
    assistant: true,
    permission_mode: 'default',
    guest_token: 'gtok-env-start-1',
    guest_policy: guestPolicy,
    channel: managedCh,
    env: f.envForPort(24890),
  })
  const guestRaw = toAgyId(guestSession)
  const guestPid1 = await until('guest worker 1 reported', () => f.pids()[guestSession], SLOW)
  assert.equal(f.node.guestAttestations.length, 1)
  assert.equal(f.startedWorkers().find((w) => w.started === guestPid1).larkCliGate, 'http://127.0.0.1:24890')

  // Without guest_token or with malformed guest_token, env change must NOT tear down live attested guest worker.
  await f.call('send', guestSession, {
    assistant: true,
    guest_policy: guestPolicy,
    text: 'guest-no-token',
    env: f.envForPort(23195),
  })
  await until('guest no-token turn ended', () => f.endedFor(guestRaw).length === 1, SLOW)
  await f.call('modes', guestSession, {
    assistant: true,
    guest_policy: guestPolicy,
    guest_token: 'invalid token!',
    model: 'test-model',
    env: f.envForPort(23195),
  })
  assert.equal(f.pids()[guestSession], guestPid1)
  assert.equal(f.isDead(guestPid1), false)

  // With a fresh valid guest_token on modes (omitting env & channel), cached pending env refreshes + re-attests + preserves managed channel.
  await f.call('modes', guestSession, {
    assistant: true,
    guest_token: 'gtok-env-refresh-2',
    model: 'test-model',
  })
  const guestPid2 = await until('guest worker 2 reported', () => f.pids()[guestSession] && f.pids()[guestSession] !== guestPid1 && f.pids()[guestSession], SLOW)
  await until('guest worker 1 exited', () => f.isDead(guestPid1), SLOW)
  const guestW2 = f.startedWorkers().find((w) => w.started === guestPid2)
  assert.equal(guestW2.larkCliGate, 'http://127.0.0.1:23195')
  assert.equal(guestW2.geminiKey, 'secret-iso-key')
  assert.equal(guestW2.geminiBase, 'https://gw-iso.example.com')
  assert.equal(f.node.guestAttestations.length, 2)
  assert.equal(f.node.guestAttestations[1].guest_token, 'gtok-env-refresh-2')
  assert.equal(f.node.guestAttestations[1].worker_pid, guestPid2)
})
