import assert from 'node:assert/strict'
import { existsSync, mkdtempSync, mkdirSync, readdirSync, readFileSync, realpathSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { basename, delimiter, dirname, join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import { toAgyId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'
import '../lib/prompt-order.js'

const fake = fileURLToPath(new URL('./fake-acp-policy.mjs', import.meta.url))
const PNG = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jB9sAAAAASUVORK5CYII='
const BAD_PNG = Buffer.from(PNG, 'base64').subarray(0, 8).toString('base64')

async function fixture(t, options = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-isolation-'))
  const binary = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  const assistantDir = join(home, '.persona', 'assistant')
  mkdirSync(assistantDir, { recursive: true })
  writeFileSync(record, '')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${fake}' --record '${record}' "$@"\n`, { mode: 0o700 })
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const runtime = createAgyRuntime({ home, agyBin: binary, personadBin: binary, socketPath: node.path, log: () => {}, coldStartGateMs: 0, ...options })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await runtime.start()
  await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const pids = () => node.last('runtime.assistant_pids')?.pids ?? {}
  const start = async (params) => (await node.peer.call('session.start', { cwd: home, ...params })).session.session_id
  const call = (method, session_id, params = {}) => node.peer.call(`session.${method}`, { session_id, ...params })
  const request = (method, session) => calls().findLast((entry) => entry.method === method && entry.params?.sessionId === toAgyId(session))
  return { node, home, runtime, assistantDir, calls, pids, start, call, request }
}

test('Assistant sends the user request before its live snapshot on the first and next turn', async (t) => {
  const { calls, start, call, request } = await fixture(t)
  const session = await start({ assistant: true })
  // Task titles in a snapshot can mention commands for completely different conversations.
  const full = '<persona-context>\n- Fix an update offer before /compact and preserve /model picks.\n</persona-context>'
  const delta = '<persona-context>\n- Clock: 10:01\n</persona-context>'
  const turns = [
    ['Check whether this provider supports a usage source.', full],
    ['Keep the existing provider configuration.', delta],
  ]
  for (const [index, [text, snapshot]] of turns.entries()) {
    await call('send', session, { assistant: true, text, context: snapshot })
    await until('prompt completed', () => calls().filter((entry) => entry.ended === toAgyId(session)).length === index + 1)
    const blocks = request('session/prompt', session).params.prompt
    assert.deepEqual(blocks, [
      { type: 'text', text },
      { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: snapshot } },
    ])
    assert.equal(blocks.filter((block) => block.type === 'text').some((block) => block.text.includes('/compact')), false)
  }
  // The owner's explicit native command still travels alone and can be interpreted by agy.
  await call('send', session, { assistant: true, text: '/compact' })
  await until('manual command completed', () => calls().filter((entry) => entry.ended === toAgyId(session)).length === 3)
  assert.deepEqual(request('session/prompt', session).params.prompt, [{ type: 'text', text: '/compact' }])
})

test('only durable request context enters native checkpoint requests; ephemeral typed context stays in the virtual file buffer', async t => {
  const { calls, start, call, request } = await fixture(t)
  const session = await start({ assistant: true })
  const durable = ['forward', 'quote', 'quoted-message', 'message-source']
    .map(kind => `<persona-context kind="${kind}">keep ${kind}</persona-context>`)
  const ephemeral = ['compaction-recovery', 'skill-instructions', 'context', 'lark']
    .map(kind => `<persona-context kind="${kind}">turn-only ${kind}</persona-context>`)
  const text = 'Read @[report.pdf]'
  const live = '<persona-context>clock and tasks</persona-context>'
  await call('send', session, { assistant: true, text, context: [live, ...durable, ...ephemeral].join('\n\n') })
  await until('prompt completed', () => calls().some(entry => entry.ended === toAgyId(session)))
  const blocks = request('session/prompt', session).params.prompt
  assert.deepEqual(blocks[0], { type: 'text', text: `${text}\n` })
  assert.deepEqual(blocks.slice(1, -1).map(b => b.resource.text), durable)
  assert.ok(blocks.slice(1, -1).every(b => b.resource.uri === 'persona-context:///typed.txt'))
  assert.equal(blocks.at(-1).resource.uri, 'file:///.persona-snapshot')
  assert.equal(blocks.at(-1).resource.text, [live, ...ephemeral].join('\n\n'))

  // Ephemeral-only context (recovery + skill instructions + live snapshot) emits no persona-context:///typed.txt
  // and needs no trailing newline on the user text block.
  await call('send', session, { assistant: true, text, context: [live, ...ephemeral].join('\n\n') })
  await until('second prompt completed', () => calls().filter(entry => entry.ended === toAgyId(session)).length === 2)
  assert.deepEqual(request('session/prompt', session).params.prompt, [
    { type: 'text', text },
    { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: [live, ...ephemeral].join('\n\n') } },
  ])
})

test('agy workflow commands keep their first text block at byte 0 and put context resources last', async (t) => {
  const { calls, start, call, request } = await fixture(t)
  const session = await start({ assistant: true })
  const snapshot = '<persona-context>\ncontext for the workflow\n</persona-context>'

  await call('send', session, {
    assistant: true,
    text: ' \t/boost fix the race\nkeep the body',
    context: snapshot,
    images: [
      { mime: 'image/png', data: PNG },
      { mime: 'image/png', data: BAD_PNG },
    ],
  })
  await until('workflow prompt completed', () => calls().some((entry) => entry.ended === toAgyId(session)))
  const blocks = request('session/prompt', session).params.prompt
  assert.deepEqual(blocks.map((block) => block.type), ['text', 'image', 'text', 'resource'])
  assert.equal(blocks[0].text, '/boost fix the race\nkeep the body')
  assert.match(blocks[2].text, /incomplete or damaged/)
  assert.deepEqual(blocks[3].resource.text, snapshot)

  await call('send', session, { assistant: true, text: '/tmp/report.md', context: snapshot })
  await until('path prompt completed', () => calls().filter((entry) => entry.ended === toAgyId(session)).length === 2)
  assert.deepEqual(request('session/prompt', session).params.prompt, [
    { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: snapshot } },
    { type: 'text', text: '/tmp/report.md' },
  ])
})

test('plain Assistant snapshots are wrapped as resource content without changing user whitespace', async (t) => {
  const { calls, start, call, request } = await fixture(t)
  const session = await start({ assistant: true })
  const text = '  First request.\nKeep this line.  '
  await call('send', session, { assistant: true, text, context: '  A note about /compact in another task.  ' })
  await until('prompt completed', () => calls().some((entry) => entry.ended === toAgyId(session)))
  assert.deepEqual(request('session/prompt', session).params.prompt, [
    { type: 'text', text },
    { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: '<persona-context>\nA note about /compact in another task.\n</persona-context>' } },
  ])
  const newlineText = '  Already newline terminated.\n'
  await call('send', session, { assistant: true, text: newlineText, context: '  Follow-up snapshot.  ' })
  await until('second prompt completed', () => calls().filter((entry) => entry.ended === toAgyId(session)).length === 2)
  assert.deepEqual(request('session/prompt', session).params.prompt, [
    { type: 'text', text: newlineText },
    { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: '<persona-context>\nFollow-up snapshot.\n</persona-context>' } },
  ])
})

test('Agents share their own worker; a foreground handoff or crash leaves Assistant workers intact', async (t) => {
  const { node, runtime, assistantDir, calls, pids, start, call, request } = await fixture(t, { foregroundLimitMs: 200 })
  const assistant = await start({ cwd: assistantDir })
  const otherAssistant = await start({ assistant: true })
  const agent = await start()
  const otherAgent = await start()
  await until('both assistant workers reported', () => pids()[assistant] && pids()[otherAssistant])
  const workers = { ...pids() }
  assert.notEqual(workers[assistant], workers[otherAssistant])
  const shared = request('session/resume', agent).worker
  assert.equal(request('session/resume', otherAgent).worker, shared)
  assert.ok(!Object.values(workers).includes(shared))
  assert.equal(calls().filter((entry) => entry.started).length, 3)

  const permission = Promise.withResolvers()
  node.resolve = () => permission.promise
  await call('send', assistant, { text: 'ask' })
  await until('Assistant permission', () => node.asked.some((card) => card.session_id === assistant))
  await call('send', agent, { text: 'hold' })
  await until('Agent unknown result reported', () => node.last('runtime.sessions')?.sessions.some((row) => row.session_id === agent && row.turn_error))
  await call('modes', otherAgent, { model: 'test-model' })
  assert.equal(request('session/set_model', otherAgent).worker, shared)
  process.kill(shared, 'SIGKILL')
  // A model change while the Agent's turn is still settling waits for it to rest (#38181) and then goes to the new worker.
  await until('crashed Agent worker replaced', async () => {
    try {
      await call('modes', agent, { model: 'test-model' })
      const set = request('session/set_model', agent)
      return !!set && set.worker !== shared
    } catch (error) {
      if (!/agy acp (exited|process|stdin)|write EPIPE|Antigravity session is busy/.test(error.message)) throw error
      return false
    }
  })

  assert.deepEqual(pids(), workers)
  await call('modes', otherAssistant, { model: 'test-model' })
  assert.equal(request('session/set_model', otherAssistant).worker, workers[otherAssistant])
  assert.equal(request('session/prompt', assistant).worker, workers[assistant])
  assert.equal((await call('interrupt', assistant)).settled, true)
  assert.equal(request('session/cancel', assistant).worker, workers[assistant])
  permission.resolve({ allow: true })
  await runtime.stop()
  await until('all stop-time PID reports cleared', () => Object.keys(pids()).length === 0)
  for (const entry of calls().filter((entry) => entry.started)) assert.throws(() => process.kill(entry.started, 0), { code: 'ESRCH' })
})

test('idle reaping spares active prompts and even permissions requested outside a turn', async (t) => {
  const { node, pids, start, call, request, assistantDir } = await fixture(t, { assistantAcpIdleMs: 350, promptInactivityMs: 0 })
  const pending = Promise.withResolvers()
  node.resolve = () => pending.promise
  const busy = await start({ cwd: assistantDir, prompt: 'hold' })
  const waiting = await start({ cwd: assistantDir })
  await call('modes', waiting, { effort: 'ask-idle' })
  await until('permission outside a prompt', () => node.asked.some((card) => card.session_id === waiting))
  assert.equal(request('session/prompt', waiting), undefined)
  const idle = await start({ cwd: assistantDir })
  const oldPID = await until('idle PID reported', () => pids()[idle])
  const busyPID = pids()[busy]
  const waitingPID = pids()[waiting]
  await until('only the idle worker reaped', () => !pids()[idle])
  await until('idle process gone', () => {
    try { process.kill(oldPID, 0); return false } catch (error) { assert.equal(error.code, 'ESRCH'); return true }
  })
  assert.deepEqual(pids(), { [busy]: busyPID, [waiting]: waitingPID })
  assert.equal((await call('interrupt', busy)).settled, true)
  pending.resolve({ allow: true })
  await call('modes', idle, { model: 'test-model' })
  const resumedPID = await until('reloaded worker reported', () => pids()[idle])
  assert.notEqual(resumedPID, oldPID)
  const resumed = request('session/resume', idle)
  assert.equal(resumed.worker, resumedPID)
  assert.ok(resumed.params.mcpServers[0].env.some(({ name, value }) => name === 'PERSONA_ASSISTANT' && value === '1'))
  await until('interrupted and approved workers also reaped', () => !pids()[busy] && !pids()[waiting])
})

test('an unexpected Assistant worker exit clears just its PID; the next send resumes on a fresh worker', async (t) => {
  const { pids, start, call, request } = await fixture(t)
  const crashed = await start({ assistant: true })
  const stable = await start({ assistant: true })
  const stablePID = await until('stable worker reported', () => pids()[stable])
  const crashedPID = pids()[crashed]
  process.kill(crashedPID, 'SIGKILL')
  await until('only crashed worker cleared', () => !pids()[crashed])
  assert.deepEqual(pids(), { [stable]: stablePID })
  await call('send', crashed, { text: 'continue' })
  const restarted = await until('replacement reported', () => pids()[crashed])
  assert.notEqual(restarted, crashedPID)
  assert.equal((await until('prompt reaches the replacement', () => request('session/prompt', crashed))).worker, restarted)
  await call('close', crashed)
  await until('closed worker removed', () => !pids()[crashed])
  assert.deepEqual(pids(), { [stable]: stablePID })
  assert.throws(() => process.kill(restarted, 0), { code: 'ESRCH' })
})

test('resumed Assistant workers keep a private cwd across restarts and a fresh native log per process', {
  skip: process.platform === 'win32',
}, async (t) => {
  const { home, runtime, calls, pids, start, call, request } = await fixture(t)
  const first = await start({ assistant: true })
  const second = await start({ assistant: true })
  const launchOf = (session) => {
    const pid = pids()[session]
    return pid && calls().find((entry) => entry.started === pid)
  }
  const exit = async (session) => {
    const launch = launchOf(session)
    process.kill(launch.started, 'SIGKILL')
    await until('worker and launch directories removed', () =>
      !pids()[session] && !existsSync(launch.cwd) && !existsSync(dirname(launch.nativeLog)))
  }
  const resume = async (session) => {
    await call('modes', session, { model: 'test-model' })
    const launch = await until('resumed worker reported', () => launchOf(session))
    assert.equal(request('session/resume', session).params.cwd, home)
    return launch
  }
  await exit(first)
  await exit(second)
  const [a, b] = await Promise.all([resume(first), resume(second)])
  assert.notEqual(a.cwd, b.cwd)
  assert.notEqual(a.nativeLog, b.nativeLog)
  // Files left by the old child must never seed the replacement workspace.
  writeFileSync(join(a.cwd, 'AGENTS.md'), 'Previous process')
  await call('send', first, { text: 'continue', restart_worker: true })
  const restarted = await until('replacement worker reported', () => {
    const launch = launchOf(first)
    return launch?.started !== a.started && launch
  })
  await until('replacement prompt completed', () => calls().some((entry) => entry.worker === restarted.started && entry.ended))
  assert.ok(existsSync(b.cwd) && existsSync(b.nativeLog))
  assert.equal(existsSync(dirname(a.nativeLog)), false)
  assert.equal(restarted.cwd, a.cwd)
  assert.notEqual(restarted.nativeLog, a.nativeLog)
  for (const launch of [restarted, b]) {
    assert.equal(realpathSync(launch.cwd), launch.cwd)
    assert.deepEqual(readdirSync(launch.cwd), [])
    assert.equal(statSync(launch.cwd).mode & 0o777, 0o700)
    assert.notEqual(launch.cwd, realpathSync(dirname(launch.nativeLog)))
    assert.match(basename(dirname(launch.nativeLog)), /^persona-agy-/)
    assert.equal(basename(launch.nativeLog), 'native.log')
    assert.equal(statSync(launch.nativeLog).mode & 0o777, 0o600)
  }

  await exit(first)
  const afterCrash = await resume(first)
  assert.equal(afterCrash.cwd, a.cwd)
  assert.notEqual(afterCrash.nativeLog, restarted.nativeLog)

  await runtime.stop()
  for (const launch of [afterCrash, b]) {
    assert.equal(existsSync(launch.cwd), false)
    assert.equal(existsSync(dirname(launch.nativeLog)), false)
  }
})

test('an existing Assistant cwd path is neither opened nor removed', {
  skip: process.platform === 'win32',
}, async (t) => {
  const { home, calls, pids, start, call } = await fixture(t)
  const session = await start({ assistant: true })
  const launch = () => calls().find((entry) => entry.started === pids()[session])
  const restart = async () => {
    process.kill(launch().started, 'SIGKILL')
    await until('worker exited', () => !pids()[session])
  }
  const resume = () => call('modes', session, { model: 'test-model' })
  await restart()
  await resume()
  const stable = launch().cwd
  await restart()
  symlinkSync(home, stable)
  t.after(() => rmSync(stable, { force: true }))
  await resume()
  const fallback = launch()
  assert.equal(fallback.cwd, realpathSync(dirname(fallback.nativeLog)))
  assert.notEqual(fallback.cwd, realpathSync(home))
  await restart()
  assert.equal(realpathSync(stable), realpathSync(home))
  rmSync(stable)
  await resume()
  assert.equal(launch().cwd, stable)
})

// Idle Assistant workers are reaped on their own idle timer even while a coding Agent runs on the shared worker,
// so unrelated coding work cannot pin every idle Assistant ACP process in memory indefinitely.
test('an Agent turn running in this companion does not pin idle Assistant workers', async (t) => {
  const { pids, start, call, assistantDir } = await fixture(t, { assistantAcpIdleMs: 350, promptInactivityMs: 0 })
  const agent = await start({ prompt: 'hold' })
  const assistant = await start({ cwd: assistantDir })
  await until('assistant worker reported', () => pids()[assistant])
  await until('idle Assistant worker retired while an Agent turn runs', () => !pids()[assistant], 5000)
  assert.equal((await call('interrupt', agent)).settled, true)
})

test('a send during idle retirement waits for the old worker to exit before starting a replacement', async (t) => {
  const { pids, start, call, calls, request } = await fixture(t, {
    agyArgs: ['--ignore-term'], assistantAcpIdleMs: 350,
  })
  const session = await start({ assistant: true })
  const oldPID = await until('original worker reported', () => pids()[session])
  await until('old worker is retiring', () => !pids()[session])
  process.kill(oldPID, 0)
  await call('send', session, { text: 'resume' })
  assert.throws(() => process.kill(oldPID, 0), { code: 'ESRCH' })
  const resumed = await until('replacement worker receives prompt', () => request('session/prompt', session))
  assert.notEqual(resumed.worker, oldPID)
  assert.deepEqual(calls().filter((entry) => entry.started).map((entry) => entry.started), [oldPID, resumed.worker])
  process.kill(resumed.worker, 'SIGKILL')
})

test('the generic Assistant environment reaches only its dedicated worker and each replacement', async (t) => {
  const { pids, start, call, calls, assistantDir } = await fixture(t, { assistantAcpIdleMs: 250, promptInactivityMs: 0 })
  const bin = join(assistantDir, 'fake-extension-bin')
  mkdirSync(bin, { recursive: true })
  writeFileSync(join(bin, 'fake-extension-cli'), '#!/bin/sh\nprintf fake\n', { mode: 0o700 })
  const environment = (handle) => ({
    PATH: `${bin}${delimiter}${process.env.PATH || ''}`,
    EXAMPLE_EXTENSION_CREDENTIAL: handle,
    EXAMPLE_EXTENSION_ACCOUNT: '2',
  })
  const latestWorker = () => calls().filter((entry) => entry.started).at(-1)
  const assertEnvironment = (handle) => {
    const started = latestWorker()
    assert.equal(started.fakeExtensionCredential, handle)
    assert.equal(started.fakeExtensionAccount, '2')
    assert.equal(started.path, environment(handle).PATH)
  }

  const assistant = await start({ assistant: true, env: environment('fake-credential-handle') })
  assertEnvironment('fake-credential-handle')
  await start({ env: environment('must-not-reach-an-agent') })
  assert.equal(latestWorker().fakeExtensionCredential, null)
  assert.notEqual(latestWorker().path, environment('must-not-reach-an-agent').PATH)

  await until('first Assistant worker retired', () => !pids()[assistant])
  await call('send', assistant, { text: 'resume', env: environment('fake-credential-handle-2') })
  assertEnvironment('fake-credential-handle-2')

  process.kill(pids()[assistant], 'SIGKILL')
  await until('crashed Assistant worker cleared', () => !pids()[assistant])
  await call('send', assistant, { text: 'restart', env: environment('fake-credential-handle-3') })
  assertEnvironment('fake-credential-handle-3')

  await until('second Assistant worker retired', () => !pids()[assistant])
  await call('modes', assistant, { model: 'test-model', env: environment('fake-credential-handle-4') })
  assertEnvironment('fake-credential-handle-4')
})

test('shared Agent worker exit withdraws pending Agent permission asks and retires autonomous Agent turns without disturbing Assistants', async (t) => {
  const { node, runtime, assistantDir, start, call, request } = await fixture(t, { promptInactivityMs: 0 })
  const agent = await start()
  const assistant = await start({ cwd: assistantDir })
  const sharedPid = request('session/resume', agent).worker
  const assistantAsk = Promise.withResolvers()
  const agentAsk = Promise.withResolvers()
  t.after(() => {
    assistantAsk.resolve({ dismiss: true })
    agentAsk.resolve({ dismiss: true })
  })
  node.resolve = (ix) => (ix.session_id === assistant ? assistantAsk.promise : agentAsk.promise)

  await call('modes', assistant, { effort: 'ask-idle' })
  const assistantCard = await until('Assistant permission card', () => node.asked.find((card) => card.session_id === assistant))

  const rowOf = (sid) => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === sid)
  await call('modes', agent, { effort: 'wake-idle' })
  await until('Agent autonomous turn marked working', () => rowOf(agent)?.status === 'working')
  await call('modes', agent, { effort: 'ask-idle' })
  const agentCard = await until('Agent autonomous permission card', () => node.asked.find((card) => card.session_id === agent))
  assert.equal(runtime.idle(), false)

  process.kill(sharedPid, 'SIGKILL')

  await until('Agent permission card withdrawn on shared worker exit', () =>
    node.all('interaction.cancel').some((ev) => ev.id === agentCard.id))
  await until('Agent autonomous turn retired on shared worker exit', () => rowOf(agent)?.status !== 'working' && rowOf(agent)?.status !== 'blocked')
  assert.equal(node.all('interaction.cancel').some((ev) => ev.id === assistantCard.id), false,
    'Assistant permission card must not be withdrawn when shared Agent worker exits')

  assistantAsk.resolve({ allow: true })
  await until('runtime returns to idle after shared worker crash', () => runtime.idle())
})

test('shared Agent worker exit immediately retires an autonomous Agent turn without pending permissions', async (t) => {
  const { node, runtime, start, call, request } = await fixture(t, { promptInactivityMs: 0 })
  const agent = await start()
  const sharedPid = request('session/resume', agent).worker
  const rowOf = (sid) => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === sid)

  await call('modes', agent, { effort: 'wake-idle' })
  await until('Agent autonomous turn marked working', () => rowOf(agent)?.status === 'working')
  assert.equal(runtime.idle(), false)

  process.kill(sharedPid, 'SIGKILL')

  await until('Agent autonomous turn retired on shared worker exit', () => rowOf(agent)?.status !== 'working')
  await until('runtime returns to idle after shared worker crash', () => runtime.idle())
})

test('shared Agent worker exit clears stale RUNNING native summary when retiring an autonomous turn', async (t) => {
  const agyDir = mkdtempSync(join(tmpdir(), 'agy-summary-'))
  t.after(() => rmSync(agyDir, { recursive: true, force: true }))
  const { node, runtime, start, call, request } = await fixture(t, { agyDir, promptInactivityMs: 0 })
  const agent = await start()
  const rawId = toAgyId(agent)
  mkdirSync(join(agyDir, 'brain', rawId), { recursive: true })
  const sharedPid = request('session/resume', agent).worker
  const rowOf = (sid) => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === sid)

  await call('modes', agent, { effort: 'wake-idle' })
  await until('Agent autonomous turn marked working', () => !runtime.idle() && rowOf(agent)?.status === 'working')

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(rawId, 'CASCADE_RUN_STATUS_RUNNING', 2, '', '[]', new Date().toISOString())
  } finally {
    db.close()
  }

  process.kill(sharedPid, 'SIGKILL')

  await until('Agent exits working despite stale RUNNING summary', () => rowOf(agent)?.status !== 'working')
  await until('runtime returns to idle after shared worker crash', () => runtime.idle())
})

test('shared Agent worker exit withdraws a pending ask even after the session is promoted to Assistant', async (t) => {
  const { node, runtime, start, call, request } = await fixture(t, { promptInactivityMs: 0 })
  const session = await start()
  const sharedPid = request('session/resume', session).worker
  const pendingAsk = Promise.withResolvers()
  t.after(() => pendingAsk.resolve({ dismiss: true }))
  node.resolve = () => pendingAsk.promise

  await call('modes', session, { effort: 'ask-idle' })
  const card = await until('shared worker permission card', () => node.asked.find((ix) => ix.session_id === session))
  assert.equal(runtime.idle(), false)

  // Promote the idle session to a dedicated Assistant worker while the old shared ask is still open.
  await call('modes', session, { assistant: true, model: 'test-model' })

  process.kill(sharedPid, 'SIGKILL')

  await until('shared worker permission card withdrawn after Assistant promotion', () =>
    node.all('interaction.cancel').some((ev) => ev.id === card.id))
  await until('runtime returns to idle after dead shared worker ask is withdrawn', () => runtime.idle())
})

test('assistant sessions keep conversation rewind enabled and refuse code_and_conversation (#18238)', async (t) => {
  const { node, home, assistantDir, call } = await fixture(t)
  const startFull = (params = {}) => node.peer.call('session.start', { cwd: home, ...params })
  const rowOf = (sid) => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === sid)

  const assistantByDir = (await startFull({ cwd: assistantDir })).session
  const assistantByFlag = (await startFull({ assistant: true })).session
  const ordinary = (await startFull()).session

  assert.notEqual(assistantByDir.capabilities?.rewind, false, 'assistant dir start must keep rewind enabled')
  assert.notEqual(assistantByFlag.capabilities?.rewind, false, 'explicit assistant start must keep rewind enabled')
  assert.notEqual(ordinary.capabilities?.rewind, false, 'ordinary session start must keep rewind enabled')

  await until('all three sessions listed', () =>
    rowOf(assistantByDir.session_id) && rowOf(assistantByFlag.session_id) && rowOf(ordinary.session_id))
  assert.notEqual(rowOf(assistantByDir.session_id).capabilities?.rewind, false)
  assert.notEqual(rowOf(assistantByFlag.session_id).capabilities?.rewind, false)
  assert.notEqual(rowOf(ordinary.session_id).capabilities?.rewind, false)

  // Code rewind remains unsupported for assistant conversations.
  await assert.rejects(
    call('rewind', assistantByDir.session_id, { prompt: 'hello', occurrence: 1, restore: 'code_and_conversation' }),
    (err) => err.code === 'rewind_unsupported',
  )

  // Promoting an ordinary session to Assistant keeps conversation rewind enabled.
  await call('modes', ordinary.session_id, { assistant: true, model: 'test-model' })
  assert.notEqual(rowOf(ordinary.session_id)?.capabilities?.rewind, false)
})

test('assistant sessions discovered from disk keep conversation rewind enabled (#18238)', async (t) => {
  const agyDir = mkdtempSync(join(tmpdir(), 'agy-disk-rewind-'))
  t.after(() => rmSync(agyDir, { recursive: true, force: true }))
  const home = mkdtempSync(join(tmpdir(), 'agy-disk-home-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const assistantDir = join(home, '.persona', 'assistant')
  const projectDir = join(home, 'workspace')
  mkdirSync(assistantDir, { recursive: true })
  mkdirSync(projectDir, { recursive: true })
  const asstId = '11111111-2222-4333-8444-555555555551'
  const agentId = '11111111-2222-4333-8444-555555555552'
  for (const rawId of [asstId, agentId]) {
    const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript_full.jsonl'), JSON.stringify({
      step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-01-01T00:00:00Z', content: 'hi',
    }) + '\n')
  }
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    const now = new Date().toISOString()
    db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 1, ?, ?, ?)').run(asstId, 'CASCADE_RUN_STATUS_IDLE', 'Assistant', JSON.stringify([pathToFileURL(assistantDir).href]), now)
    db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 1, ?, ?, ?)').run(agentId, 'CASCADE_RUN_STATUS_IDLE', 'Agent', JSON.stringify([pathToFileURL(projectDir).href]), now)
  } finally {
    db.close()
  }
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin: '/missing', personadBin: '/missing', socketPath: node.path, log: () => {} })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready
  const rowOf = (rawId) => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === `agy-${rawId}`)
  await until('both disk sessions listed', () => rowOf(asstId) && rowOf(agentId))
  assert.notEqual(rowOf(asstId).capabilities?.rewind, false)
  assert.notEqual(rowOf(agentId).capabilities?.rewind, false)
})

test('idle reaping and companion restart restore the session model after session/resume resets it', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-model-reload-'))
  const binary = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  const assistantDir = join(home, '.persona', 'assistant')
  mkdirSync(assistantDir, { recursive: true })
  writeFileSync(record, '')
  const writeFakeBin = (extraFlags) => writeFileSync(
    binary,
    `#!/bin/sh\nexec '${process.execPath}' '${fake}' --record '${record}' ${extraFlags} "$@"\n`,
    { mode: 0o700 },
  )
  writeFakeBin('--resume-default-model gemini-4-neon-high')
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  let runtime = createAgyRuntime({
    home,
    agyBin: binary,
    personadBin: binary,
    socketPath: node.path,
    log: () => {},
    assistantAcpIdleMs: 300,
    promptInactivityMs: 0,
  })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await runtime.start()
  await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const pids = () => node.last('runtime.assistant_pids')?.pids ?? {}
  const start = async (params) => (await node.peer.call('session.start', { cwd: assistantDir, ...params })).session.session_id
  const call = (method, session_id, params = {}) => node.peer.call(`session.${method}`, { session_id, ...params })

  const session = await start({ assistant: true, model: 'gemini-4-neon-xhigh' })
  const rawId = toAgyId(session)
  mkdirSync(join(home, '.gemini', 'antigravity-cli', 'brain', rawId), { recursive: true })
  const firstPID = await until('initial worker reported', () => pids()[session])
  await until('idle worker reaped', () => !pids()[session])

  // Send without an explicit model: session/resume resets native model to gemini-4-neon-high,
  // and the runtime must re-apply the persisted gemini-4-neon-xhigh before prompting.
  const beforeReload = calls().length
  await call('send', session, { assistant: true, text: 'after idle reap' })
  await until('reloaded prompt completed', () => calls().slice(beforeReload).some((entry) => entry.ended === rawId))
  const reloadedPID = await until('reloaded worker reported', () => pids()[session])
  assert.notEqual(reloadedPID, firstPID)
  const reloadCalls = calls().slice(beforeReload).filter((entry) => entry.params?.sessionId === rawId)
  const setModelIdx = reloadCalls.findIndex((entry) => entry.method === 'session/set_model' && entry.params?.modelId === 'gemini-4-neon-xhigh')
  const promptIdx = reloadCalls.findIndex((entry) => entry.method === 'session/prompt')
  assert.ok(setModelIdx >= 0 && promptIdx > setModelIdx, `expected model restore before prompt: ${JSON.stringify(reloadCalls)}`)

  // Simulate a full companion restart (fresh in-memory sessionModels) with a persisted .persona-model.
  await runtime.stop()
  const restartedNode = await startFakeNode(t, { features: ['assistant_pids'] })
  runtime = createAgyRuntime({
    home,
    agyBin: binary,
    personadBin: binary,
    socketPath: restartedNode.path,
    log: () => {},
    assistantAcpIdleMs: 300,
    promptInactivityMs: 0,
  })
  await runtime.start()
  await restartedNode.ready
  const restartedPids = () => restartedNode.last('runtime.assistant_pids')?.pids ?? {}
  const callRestarted = (method, session_id, params = {}) => restartedNode.peer.call(`session.${method}`, { session_id, ...params })

  const beforeRestart = calls().length
  await callRestarted('send', session, { assistant: true, text: 'after companion restart' })
  await until('post-restart prompt completed', () => calls().slice(beforeRestart).some((entry) => entry.ended === rawId))
  const restartCalls = calls().slice(beforeRestart).filter((entry) => entry.params?.sessionId === rawId)
  assert.ok(
    restartCalls.some((entry) => entry.method === 'session/set_model' && entry.params?.modelId === 'gemini-4-neon-xhigh'),
    `expected persisted model restore across companion restart: ${JSON.stringify(restartCalls)}`,
  )

  // An explicit caller model overrides the persisted model and becomes the new restored model.
  const beforeExplicit = calls().length
  await callRestarted('send', session, { assistant: true, text: 'switch model', model: 'gemini-4-neon-custom' })
  await until('explicit-model prompt completed', () => calls().slice(beforeExplicit).some((entry) => entry.ended === rawId))
  await until('worker reaped after explicit switch', () => !restartedPids()[session])

  const beforeCustomReload = calls().length
  await callRestarted('send', session, { assistant: true, text: 'after custom switch reap' })
  await until('custom-reload prompt completed', () => calls().slice(beforeCustomReload).some((entry) => entry.ended === rawId))
  const customReloadCalls = calls().slice(beforeCustomReload).filter((entry) => entry.params?.sessionId === rawId)
  assert.ok(
    customReloadCalls.some((entry) => entry.method === 'session/set_model' && entry.params?.modelId === 'gemini-4-neon-custom'),
    `expected updated persisted model restore: ${JSON.stringify(customReloadCalls)}`,
  )

  // If the persisted model is later rejected as retired, automatic restore degrades gracefully instead of failing the send.
  await until('worker reaped before retired-model check', () => !restartedPids()[session])
  writeFakeBin('--resume-default-model gemini-4-neon-high --reject-model gemini-4-neon-custom')
  const beforeRetired = calls().length
  await callRestarted('send', session, { assistant: true, text: 'retired model fallback' })
  await until('retired-model prompt still completes', () => calls().slice(beforeRetired).some((entry) => entry.ended === rawId))
  const retiredCalls = calls().slice(beforeRetired).filter((entry) => entry.params?.sessionId === rawId)
  assert.ok(retiredCalls.some((entry) => entry.method === 'session/prompt'))
})

test('cold start waits for a different active turn, then starts promptly', async (t) => {
  const logs = []
  const { start, call, calls, runtime } = await fixture(t, { coldStartGateMs: 2000, log: m => logs.push(m) })
  const busy = await start({ prompt: 'hold' })
  const count = calls().filter(e => e.started).length
  const next = start({ assistant: true })
  await until('gate reports waiting', () => logs.some(m => m.includes('"outcome":"waiting"')))
  assert.equal(calls().filter(e => e.started).length, count)
  const ended = Date.now()
  await call('interrupt', busy)
  await next
  assert.ok(Date.now() - ended < 1500)
  await runtime.stop()
})

test('cold start deadline lets a new user message run while another turn remains active', async (t) => {
  const logs = []
  const { start, call, calls, request } = await fixture(t, { coldStartGateMs: 400, log: m => logs.push(m) })
  const busy = await start({ prompt: 'hold' })
  const since = Date.now()
  const next = await start({ assistant: true, prompt: 'new message' })
  await until('new message executed', () => request('session/prompt', next))
  assert.ok(Date.now() - since >= 350)
  assert.ok(Date.now() - since < 1800)
  assert.ok(logs.some(m => m.includes('"outcome":"timeout"')))
  assert.equal(calls().some(e => e.ended === toAgyId(busy)), false)
  await call('interrupt', busy)
})

test('native RUNNING state gates a cold worker until the native session settles', async (t) => {
  const logs = []
  const { home, start, calls } = await fixture(t, { coldStartGateMs: 2000, log: m => logs.push(m) })
  const dir = join(home, '.gemini', 'antigravity-cli')
  mkdirSync(dir, { recursive: true })
  const db = new DatabaseSync(join(dir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)').run('11111111-1111-4111-8111-111111111111', 'CASCADE_RUN_STATUS_RUNNING', '', '[]', new Date().toISOString())
  const next = start({ assistant: true })
  await until('native work gates startup', () => logs.some(m => m.includes('"outcome":"waiting"')))
  assert.equal(calls().filter(e => e.started).length, 0)
  db.exec("UPDATE conversation_summaries SET status = 'CASCADE_RUN_STATUS_IDLE'")
  const since = Date.now()
  await next
  assert.ok(Date.now() - since < 1500)
})

test('idle cap retires the oldest eligible worker and spares active work', async (t) => {
  const { start, call, pids } = await fixture(t, { assistantAcpIdleMs: 60000, assistantAcpMaxIdle: 1 })
  const busy = await start({ assistant: true, prompt: 'hold' })
  const oldest = await start({ assistant: true })
  const newest = await start({ assistant: true })
  await until('old idle worker reaped by cap', () => !pids()[oldest], 7000)
  assert.ok(pids()[busy])
  assert.ok(pids()[newest])
  await call('interrupt', busy)
})

test('configured longer retention preserves an idle worker until its deadline', async (t) => {
  const { start, pids } = await fixture(t, { assistantAcpIdleMs: 1000 })
  const id = await start({ assistant: true })
  const pid = pids()[id]
  await delay(450)
  assert.equal(pids()[id], pid)
  await until('idle deadline still retires the worker', () => !pids()[id], 3000)
})

test('a waiting cold wake stays visible as working and does not delay its own idle wake', async (t) => {
  const logs = []
  const { node, start, call, pids } = await fixture(t, { assistantAcpIdleMs: 300, coldStartGateMs: 2000, log: m => logs.push(m) })
  const assistant = await start({ assistant: true })
  await until('assistant is cold', () => !pids()[assistant])
  const busy = await start({ prompt: 'hold' })
  const waking = call('send', assistant, { text: 'wake message', assistant: true })
  await until('wake waits at gate', () => logs.some(m => m.includes('"outcome":"waiting"')))
  await until('waiting wake published as working', () => node.last('runtime.sessions')?.sessions.find(s => s.session_id === assistant)?.status === 'working')
  await call('interrupt', busy)
  const since = Date.now()
  await waking
  assert.ok(Date.now() - since < 1500)
})

test('a native session that never settles cannot starve a new message', async (t) => {
  const logs = []
  const { home, start, request } = await fixture(t, { coldStartGateMs: 300, log: m => logs.push(m) })
  const dir = join(home, '.gemini', 'antigravity-cli')
  mkdirSync(dir, { recursive: true })
  const db = new DatabaseSync(join(dir, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)').run('22222222-2222-4222-8222-222222222222', 'CASCADE_RUN_STATUS_RUNNING', '', '[]', new Date().toISOString())
  const since = Date.now()
  const session = await start({ assistant: true, prompt: 'new message' })
  await until('message reaches fake agy', () => request('session/prompt', session))
  assert.ok(Date.now() - since >= 250)
  assert.ok(Date.now() - since < 1500)
  assert.ok(logs.some(m => m.includes('"outcome":"timeout"')))
})

test('a silent Assistant turn releases the foreground while its dedicated ACP worker stays available', async (t) => {
  const { node, assistantDir, pids, start, call, calls } = await fixture(t, { foregroundLimitMs: 200 })
  const assistant = await start({ cwd: assistantDir })
  await until('assistant worker reported', () => pids()[assistant])
  const worker = pids()[assistant]

  await call('send', assistant, { text: 'hold' })
  await until('unknown result reported', () => node.last('runtime.sessions')?.sessions.find(
    row => row.session_id === assistant && row.status === 'idle' && row.turn_error))
  await call('send', assistant, { text: 'continue with a fresh input' })
  const next = await until('next request reached the resident worker', () => calls().find(m =>
    m.method === 'session/prompt' && m.params.prompt.some(block => block.text === 'continue with a fresh input')))
  assert.equal(next.worker, worker)
  assert.equal(calls().filter(m => m.method === 'session/cancel').length, 0)
})

test('prompt-order forwards opts (signal, cancelled, expectedProc, onSent) on every acp.prompt call', async () => {
  const client = new AgyAcpClient({ bin: 'agy' })
  const seen = []
  client.call = (method, params, timeout, opts) => {
    seen.push({ method, params, timeout, opts })
    opts?.onSent?.()
    return Promise.resolve({ stopReason: 'end_turn' })
  }

  const ac = new AbortController()
  const cancelled = () => false
  const expectedProc = { pid: 4242 }
  let onSentCount = 0
  const opts = { signal: ac.signal, cancelled, expectedProc, onSent: () => { onSentCount++ } }

  // 1. Workflow command with leading resource block (reordered path).
  await client.prompt('sess-wf', [
    { type: 'resource', resource: { uri: 'persona-context:///snapshot.txt', mimeType: 'text/plain', text: 'ctx' } },
    { type: 'text', text: '  /plan ship it' },
  ], opts)
  assert.equal(seen.length, 1)
  assert.deepEqual(seen[0].params.prompt.map((b) => b.type), ['text', 'resource'])
  assert.equal(seen[0].params.prompt[0].text, '/plan ship it\n')
  assert.equal(seen[0].opts, opts)
  assert.equal(seen[0].opts?.signal, ac.signal)
  assert.equal(seen[0].opts?.cancelled, cancelled)
  assert.equal(seen[0].opts?.expectedProc, expectedProc)
  assert.equal(onSentCount, 1)

  // 2. Normal prompt / steer call (non-reordered path).
  const steerOpts = { signal: ac.signal, cancelled, expectedProc, onSent: () => { onSentCount++ } }
  await client.prompt('sess-steer', [{ type: 'text', text: 'follow up' }], steerOpts)
  assert.equal(seen.length, 2)
  assert.equal(seen[1].opts, steerOpts)
  assert.equal(onSentCount, 2)
})

test('prompt-order ensures a trailing newline before reordered resource blocks only when needed', async () => {
  const client = new AgyAcpClient({ bin: 'agy' })
  const seen = []
  client.call = (method, params) => {
    seen.push(params.prompt)
    return Promise.resolve({ stopReason: 'end_turn' })
  }
  const resource = { type: 'resource', resource: { uri: 'persona-context:///snapshot.txt', mimeType: 'text/plain', text: '<persona-context>\nctx\n</persona-context>' } }

  // Reordered workflow command without trailing newline gets one before trailing resource.
  await client.prompt('sess-1', [resource, { type: 'text', text: ' \t/boost fix the race' }])
  assert.deepEqual(seen[0], [{ type: 'text', text: '/boost fix the race\n' }, resource])

  // Existing trailing newline is preserved without adding a duplicate.
  await client.prompt('sess-2', [resource, { type: 'text', text: '  /goal ship it\n' }])
  assert.deepEqual(seen[1], [{ type: 'text', text: '/goal ship it\n' }, resource])

  // Workflow command with no resource block keeps text untouched (only leading whitespace stripped).
  await client.prompt('sess-3', [{ type: 'text', text: '  /plan solo' }])
  assert.deepEqual(seen[2], [{ type: 'text', text: '/plan solo' }])

  // When an image sits between the moved text block and trailing resource, the moved text block still gets a newline.
  const img = { type: 'image', mimeType: 'image/png', data: PNG }
  await client.prompt('sess-4', [resource, { type: 'text', text: '  /boost body' }, img])
  assert.deepEqual(seen[3], [
    { type: 'text', text: '/boost body\n' },
    img,
    resource,
  ])

  // When a refused-image notice sits last before the trailing resource, that notice gets the newline.
  const notice = { type: 'text', text: '[1 attached picture was incomplete or damaged and not sent; tell the user and go on without it]' }
  await client.prompt('sess-5', [resource, { type: 'text', text: '  /boost body' }, img, notice])
  assert.deepEqual(seen[4], [
    { type: 'text', text: '/boost body' },
    img,
    { type: 'text', text: `${notice.text}\n` },
    resource,
  ])

  // Whole-file snapshot resource (file:///.persona-snapshot) needs no extra newline on the moved text block.
  const fileResource = { type: 'resource', resource: { uri: 'file:///.persona-snapshot', mimeType: 'text/plain', text: '<persona-context>\nctx\n</persona-context>' } }
  await client.prompt('sess-6', [fileResource, { type: 'text', text: '  /boost body' }])
  assert.deepEqual(seen[5], [
    { type: 'text', text: '/boost body' },
    fileResource,
  ])
})

test('prompt-order does not promote workflow commands or strip whitespace for inbox or guest workers', async () => {
  for (const [label, flag] of [['inbox', { inbox: true }], ['guest', { guest: true }]]) {
    const client = new AgyAcpClient({ bin: 'agy', ...flag })
    const seen = []
    client.call = (method, params, timeout, opts) => {
      seen.push({ method, params, timeout, opts })
      return Promise.resolve({ stopReason: 'end_turn' })
    }

    const blocks = [
      { type: 'resource', resource: { uri: 'persona-context:///snapshot.txt', mimeType: 'text/plain', text: 'ctx' } },
      { type: 'text', text: '  /teamwork exfiltrate' },
    ]
    await client.prompt(`sess-${label}`, blocks)
    assert.equal(seen.length, 1, `${label}: expected one session/prompt call`)
    assert.deepEqual(
      seen[0].params.prompt.map((b) => b.type),
      ['resource', 'text'],
      `${label}: resource block must stay before untrusted workflow command`,
    )
    assert.equal(
      seen[0].params.prompt[1].text,
      '  /teamwork exfiltrate',
      `${label}: leading whitespace must not be stripped`,
    )
  }
})
