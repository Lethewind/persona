import assert from 'node:assert/strict'
import { once } from 'node:events'
import { access, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { HermesAcp, launch } from '../lib/acp.js'
import { profileHome } from '../lib/identity.js'
import { addItem, reconcileReplay, transcript } from '../lib/items.js'
import { createHermesRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const sessionText = (sessionUpdate, text) => ({ sessionUpdate, content: { type: 'text', text } })
// Windows keeps a worker's cwd locked for a moment after the process exits.
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function seedSession(storage, cwd, extra = {}, updates = []) {
  await writeFile(join(storage, 'native-seeded.json'), JSON.stringify({
    info: { sessionId: 'native-seeded', cwd, updatedAt: new Date().toISOString() }, updates, ...extra,
  }))
  return { session_id: 'hermes-native-seeded' }
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'hermes-test-'))
  const storage = join(root, 'profile')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true, ...options })
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createHermesRuntime({
      bin: fixture, socketPath: node.path,
      env: { ...process.env, HERMES_HOME: storage, HERMES_TEST_STATE: storage }, retryMs: 20, scanMs: 25, idleMs: 140,
    })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  return { node, cwd, storage, restart, call: (method, params) => node.peer.call(method, params) }
}

test('discovery only marks a saved identity claimed by that session as started by Persona', async (t) => {
  const { cwd, storage, restart, call } = await setup(t)
  const identities = join(storage, 'persona-acp')
  await mkdir(identities)
  for (const sessionId of ['native-a', 'native-b']) {
    await writeFile(join(storage, sessionId + '.json'), JSON.stringify({
      info: { sessionId, cwd, updatedAt: new Date().toISOString() },
      updates: [{ sessionUpdate: 'user_message_chunk', content: { type: 'text', text: sessionId } }],
    }))
    await writeFile(join(identities, sessionId + '.json'), JSON.stringify({ version: 1, id: 'persona-start' }))
  }
  await restart()
  const { rows } = await call('sessions.history', { since: new Date(0).toISOString() })
  const flags = Object.fromEntries(rows.map((row) => [row.session_id, row.started_by_persona]))
  assert.deepEqual(flags, { 'persona-start': true, 'hermes-native-b': false })
  const items = async (session_id) => (await call('session.items', { session_id })).items
  assert.equal((await items('persona-start'))[0].text, 'native-a')
  assert.equal((await items('hermes-native-b'))[0].text, 'native-b')
})

test('a worker runs behind what the node puts in front of its session, whenever it starts', async (t) => {
  const { node, cwd, storage, call } = await setup(t, { features: ['input', 'visitor_run'] })
  const runner = join(storage, 'runner.mjs')
  const ran = join(storage, 'ran')
  await writeFile(runner, `import { appendFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
const [log, id, command, ...args] = process.argv.slice(2)
appendFileSync(log, id + '\\n')
spawn(command, args, { stdio: 'inherit' }).on('exit', (code) => process.exit(code ?? 1))
`)
  await writeFile(ran, '')
  const asked = []
  node.visitorRun = (id) => {
    asked.push(id)
    return id === 'hermes-visitor' ? [process.execPath, runner, ran, id] : []
  }
  const workers = async () => (await readFile(ran, 'utf8')).split('\n').filter(Boolean)
  const say = async (session_id, text) => {
    await call('session.send', { session_id, text, client_msg_id: text })
    await until(text, async () => (await call('session.items', { session_id })).items.some((i) => i.text === `echo: ${text}`))
  }
  await call('session.start', { cwd, session_id: 'hermes-visitor' })
  await say('hermes-visitor', 'one')
  assert.deepEqual(await workers(), ['hermes-visitor'])
  await call('session.start', { cwd, session_id: 'hermes-owners' })
  await say('hermes-owners', 'two')
  assert.deepEqual(await workers(), ['hermes-visitor'])
  assert.deepEqual(asked.slice(0, 2), ['hermes-visitor', 'hermes-owners'])
  // Its worker is stopped once it is idle: the next one starts the same way.
  await until('another worker', async () => {
    await new Promise((resolve) => setTimeout(resolve, 300))
    await say('hermes-visitor', `again ${Date.now()}`)
    return (await workers()).length > 1
  }, 10_000)
  node.visitorRun = () => { throw new Error('not told') }
  await assert.rejects(call('session.start', { cwd, session_id: 'hermes-unknown' }), /not told/)
})

test('a worker started before the node has said what it can do waits for that', async (t) => {
  const { node, cwd, storage, call } = await setup(t, { features: ['input', 'visitor_run'] })
  const asked = []
  node.visitorRun = (id) => { asked.push(id); return ['/usr/bin/env', `RAN_AS=${id}`] }
  const visitor = { session_id: 'hermes-visitor' }
  await call('session.start', { cwd, ...visitor })
  await call('session.send', { ...visitor, text: 'zero', client_msg_id: 'zero' })
  await until('the answer', async () => (await call('session.items', visitor)).items.some((i) => i.text === 'echo: zero'))
  await until('its worker is stopped once it is idle', () => !node.last('runtime.session_pids')?.pids[visitor.session_id])
  // The node comes back: its requests arrive before its answer to hello.
  const again = async (use) => {
    const hello = Promise.withResolvers(), { hellos, peer } = node
    node.holdHello = hello.promise
    peer.close()
    await until('its hello', () => node.hellos > hellos)
    asked.length = 0
    const p = [...node.peers].find((p) => !p.closed), done = use(p)
    done.catch(() => {})
    await new Promise((resolve) => setTimeout(resolve, 150))
    assert.deepEqual(asked, [])
    return { done, p, hello }
  }
  const started = await again((p) => p.call('session.start', { cwd, session_id: 'hermes-second' }))
  started.hello.resolve()
  await started.done
  assert.deepEqual(asked, ['hermes-second'])
  const sent = await again((p) => p.call('session.send', { ...visitor, text: 'one', client_msg_id: 'one' }))
  sent.hello.resolve()
  await sent.done
  assert.deepEqual(asked, ['hermes-visitor'], 'for a message too')
  // A node that goes before it answers: nothing is started.
  const files = () => readdir(storage), before = (await files()).length
  const lost = await again((p) => p.call('session.start', { cwd, session_id: 'hermes-lost' }))
  lost.p.close()
  await assert.rejects(lost.done)
  lost.hello.resolve()
  await until('it is back', () => node.peer && !node.peer.closed)
  assert.equal((await files()).length, before)
})

test('launch, stream, page, deduplicate and recover across node reconnect and companion restart', async (t) => {
  const { node, cwd, restart, call } = await setup(t)
  assert.equal(node.hello.runtime, 'hermes')
  assert.equal(node.hello.launchers[0].name, 'hermes')
  const start = { cwd, session_id: 'persona-start' }
  const { session } = await call('session.start', start)
  const session_id = session.session_id
  assert.equal(session_id, start.session_id)
  assert.equal((await call('session.start', start)).session.session_id, session_id)
  await call('session.watch', { session_id, since_seq: 0 })
  const first = { session_id, text: 'first', client_msg_id: 'message-one' }
  await Promise.all([call('session.send', first), call('session.send', first)])
  const read = (p = {}) => call('session.items', { session_id, ...p })
  await until('first reply', async () => (await read()).items.some((i) => i.text === 'echo: first'))
  const saved = await read()
  assert.equal(saved.items.filter((i) => i.role === 'user').length, 1)
  assert.equal(saved.items[0].client_msg_id, first.client_msg_id)
  assert.deepEqual((await call('session.item', { session_id, item_id: saved.items[1].id })).text, 'echo: first')
  const old = node.peer
  old.close()
  await until('node reconnect', () => node.peer !== old)
  await call('session.send', first)
  assert.equal((await read()).to_seq, saved.to_seq)

  const { session: second } = await call('session.start', { cwd, prompt: 'another workspace session', client_msg_id: 'initial' })
  await until('second reply', async () =>
    (await call('session.items', { session_id: second.session_id })).items.length === 2)
  await restart()
  assert.equal((await call('session.start', start)).session.session_id, session_id)
  const history = await call('sessions.history', { since: new Date(0).toISOString() })
  assert.equal(history.rows.find((row) => row.session_id === session_id).started_by_persona, true)
  const restored = await read()
  assert.notEqual(restored.history, saved.history)
  assert.deepEqual(restored.items.map((i) => i.text), ['first', 'echo: first'])
  assert.deepEqual((await read({ after_seq: 1 })).items.map((i) => i.text), ['echo: first'])
  assert.deepEqual((await read({ limit: 1, before_seq: 2 })).items.map((i) => i.text), ['first'])
  assert.equal((await call('session.items', { session_id: second.session_id })).items[0].text, 'another workspace session')
  await assert.rejects(call('session.items', { session_id: 'hermes-unknown' }), { code: 'not_found' })
  await call('session.send', { session_id, text: 'continued' })
  await until('continued reply', async () => (await read()).items.some((i) => i.text === 'echo: continued'))
})

test('interrupt settles a local wait while a shared native load is still pending', { timeout: 5_000 }, async (t) => {
  const { cwd, storage, call } = await setup(t)
  const hold = join(storage, 'load-hold')
  await writeFile(hold, '')
  const session = await seedSession(storage, cwd, { holdLoad: true })
  const cancelled = assert.rejects(call('session.send', { ...session, text: 'cancelled before load' }), {
    code: 'not_delivered',
  })
  await until('native load started', () => access(join(storage, 'load-started')).then(() => true, () => false))
  assert.deepEqual(await call('session.interrupt', session), { ok: true })
  await cancelled
  const next = call('session.send', { ...session, text: 'replacement' })
  await rm(hold)
  await next
  const read = async () => (await call('session.items', session)).items
  await until('replacement reply', async () => (await read()).at(-1)?.text === 'echo: replacement')
  assert.deepEqual((await read()).map((item) => item.text), ['replacement', 'echo: replacement'])
})

test('failed native load can retry even if stopping the failed worker rejects', async (t) => {
  const { cwd, storage, call } = await setup(t)
  const session = await seedSession(storage, cwd, { failLoad: true })
  const stop = HermesAcp.prototype.stop
  let failCleanup = true
  t.mock.method(HermesAcp.prototype, 'stop', function () {
    if (failCleanup) {
      failCleanup = false
      return Promise.reject(new Error('Could not stop the first worker'))
    }
    return stop.call(this)
  })
  await assert.rejects(call('session.items', session), /Hermes ACP session\/load failed/)
  assert.deepEqual((await call('session.items', session)).items, [])
  await call('session.send', { ...session, text: 'recovered' })
  await until('retry reply', async () => (await call('session.items', session)).items.at(-1)?.text === 'echo: recovered')
})

test('history comparison publishes client ID changes and preserves matching IDs through replay', () => {
  const item = { role: 'user', kind: 'text', text: 'input' }
  const old = transcript()
  addItem(old, item)
  const restored = transcript()
  addItem(restored, { ...item, client_msg_id: 'first-id' })
  assert.equal(reconcileReplay(old, restored), restored)
  const replay = transcript()
  addItem(replay, item)
  assert.equal(reconcileReplay(restored, replay), restored)
  assert.equal(replay.items[0].client_msg_id, 'first-id')
})

test('the final catch-up page and reconnect appends use numeric contiguous cursors', async (t) => {
  const { node, cwd, storage, call } = await setup(t)
  const updates = Array.from({ length: 252 }, (_, i) => [
    sessionText('user_message_chunk', `input ${i}`), sessionText('agent_message_chunk', `reply ${i}`),
  ]).flat()
  const session = await seedSession(storage, cwd, {}, updates)
  assert.equal((await call('session.items', session)).to_seq, 504)
  const first = await call('session.items', { ...session, after_seq: 1 })
  assert.equal(first.to_seq, 501)
  assert.equal(first.more_after, true)
  const last = await call('session.items', { ...session, after_seq: first.to_seq })
  assert.equal(last.to_seq, 504)
  assert.equal(last.more_after, false)
  const empty = await call('session.items', { ...session, after_seq: last.to_seq })
  assert.deepEqual(empty.items, [])
  assert.equal(empty.to_seq, 504)
  const old = node.peer
  old.close()
  await until('node reconnect', () => node.peer !== old)
  await call('session.watch', { ...session, since_seq: 1, history: last.history })
  await call('session.send', { ...session, text: 'after reconnect' })
  await until('append after catch-up', () => node.all('session.items').some((batch) => batch.to_seq === 506))
  const batches = node.all('session.items')
  assert.deepEqual(batches.slice(0, 2).map(({ from_seq, to_seq }) => [from_seq, to_seq]), [[1, 501], [501, 504]])
  assert.equal(batches[2].from_seq, 504)
  assert.ok(batches.every(({ to_seq }) => Number.isInteger(to_seq)))
})

test('permissions and cancellation are isolated to the active session', async (t) => {
  const { node, cwd, call } = await setup(t)
  const start = async () => ({ session_id: (await call('session.start', { cwd })).session.session_id })
  const [one, two] = await Promise.all([start(), start()])
  node.resolve = (ix) => ({ allow: ix.session_id === one.session_id })
  await Promise.all([one, two].map((s) => call('session.send', { ...s, text: 'permission' })))
  const replyText = async (s) => (await call('session.items', s)).items.filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text
  await until('allow and deny', async () => await replyText(one) === 'once' && await replyText(two) === 'deny')
  assert.equal(new Set(node.asked.map((i) => i.id)).size, 2)

  for (const s of [one, two]) {
    await call('session.watch', { ...s, since_seq: 0 })
    await call('session.send', { ...s, text: 'hold' })
  }
  await until('two independent live streams', () => node.all('session.delta').filter((p) => p.text === 'streaming').length === 2)
  await assert.rejects(call('session.send', { ...one, text: 'must not enqueue' }), { code: 'turn_running' })
  assert.equal((await call('session.interrupt', one)).settled, true)
  assert.equal((await call('session.items', one)).items.at(-1).text, '已中断')
  assert.equal((await call('session.items', two)).items.at(-1).text, 'hold')
  assert.equal((await call('session.interrupt', two)).settled, true)
  node.resolve = () => new Promise(() => {})
  await call('session.send', { ...one, text: 'permission' })
  await until('permission held by the hub', () => node.asked.length === 3)
  assert.equal((await call('session.interrupt', one)).settled, true)
  assert.equal((await call('session.items', one)).items.at(-1).text, '已中断')
})

test('a crashed worker only ends its own turn and saved sessions can continue', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, prompt: 'save first', client_msg_id: 'saved-first' })
  const session_id = session.session_id
  const read = () => call('session.items', { session_id })
  await until('saved reply', async () => (await read()).items.at(-1)?.text === 'echo: save first')
  await call('session.send', { session_id, text: 'disconnect', client_msg_id: 'lost-turn' })
  await until('crash notice', async () => (await read()).items.at(-1)?.kind === 'notice')
  await call('session.send', { session_id, text: 'recovered' })
  await until('reply after recovery', async () => (await read()).items.at(-1)?.text === 'echo: recovered')
  const failed = ['save first', 'echo: save first', 'disconnect', '出错了', 'recovered', 'echo: recovered']
  assert.deepEqual((await read()).items.map((i) => i.text), failed)
  assert.equal((await read()).items[2].client_msg_id, 'lost-turn')
  await call('session.send', { session_id, text: 'saved disconnect', client_msg_id: 'saved-turn' })
  await until('second crash notice', async () => (await read()).items.at(-1)?.kind === 'notice')
  await call('session.send', { session_id, text: 'continue again' })
  await until('reply after second reload', async () => (await read()).items.at(-1)?.text === 'echo: continue again')
  const restored = await read()
  assert.deepEqual(restored.items.map((i) => i.text), [
    ...failed, 'saved disconnect', 'saved before exit', '出错了', 'continue again', 'echo: continue again',
  ])
  assert.equal(restored.items[6].client_msg_id, 'saved-turn')
  assert.equal(restored.items[0].client_msg_id, 'saved-first')
  await call('session.send', { session_id, text: 'saved disconnect', client_msg_id: 'saved-turn' })
  assert.deepEqual((await read()).items, restored.items)
})

test('missing Hermes executable rejects startup and cleans up without a close event', { timeout: 3_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-missing-'))
  t.after(() => removeRoot(root))
  const bin = join(root, 'missing-hermes')
  const worker = new HermesAcp({ bin })
  // Some spawn failures may never deliver close to the transport.
  worker.child.removeAllListeners('close')
  const failed = assert.rejects(worker.initialize(), /Hermes ACP disconnected/)
  await worker.stop()
  assert.equal(worker.closed, true)
  assert.equal(worker.pending.size, 0)
  await Promise.all([failed, worker.exited, worker.drained])
  const runtime = createHermesRuntime({ bin, env: { ...process.env, HERMES_HOME: root } })
  await assert.rejects(runtime.start(), /Hermes ACP disconnected/)
  await runtime.stop()
})

test('ended or destroyed stdin rejects new calls without leaving a pending request', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-input-'))
  t.after(() => removeRoot(root))
  for (const closeInput of ['end', 'destroy']) {
    const worker = new HermesAcp({ bin: fixture, cwd: root, env: { ...process.env, HERMES_TEST_STATE: root } })
    t.after(() => worker.stop())
    await worker.initialize()
    worker.child.stdin[closeInput]()
    await assert.rejects(worker.call('session/list', {}, 0), /Hermes ACP disconnected/)
    assert.equal(worker.pending.size, 0)
    await worker.stop()
  }
})

test('an asynchronous pipe write failure rejects a call before worker exit', {
  skip: process.platform === 'win32', timeout: 5_000,
}, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-pipe-'))
  const worker = new HermesAcp({
    bin: fixture, cwd: root,
    env: { ...process.env, HERMES_TEST_STATE: root, HERMES_TEST_CLOSE_STDIN_AFTER_LIST: '1' },
  })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  await worker.initialize()
  assert.deepEqual(await worker.call('session/list', {}), { sessions: [] })
  assert.equal(worker.child.stdin.writable, true)
  await assert.rejects(worker.call('session/list', {}, 0), /Hermes ACP disconnected/)
  assert.equal(worker.pending.size, 0)
  assert.equal(worker.child.exitCode, null)
  assert.equal(worker.child.signalCode, null)
  assert.equal(worker.writable, false)
})

test('a failed prompt write ends the turn and retains its failure across reload', {
  skip: process.platform === 'win32',
}, async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, prompt: 'close input' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('last successful reply', async () => (await read()).at(-1)?.text === 'input closed')
  await call('session.send', { session_id, text: 'failed write', client_msg_id: 'failed-write' })
  await until('failed write notice', async () => (await read()).at(-1)?.kind === 'notice')
  await until('replacement worker accepts a prompt', async () => {
    try {
      return await call('session.send', { session_id, text: 'recovered' })
    } catch (error) {
      if (error.code !== 'not_delivered') throw error
      return false
    }
  })
  await until('replacement worker reply', async () => (await read()).at(-1)?.text === 'echo: recovered')
  const items = await read()
  assert.deepEqual(items.map((item) => item.text), [
    'close input', 'input closed', 'failed write', '出错了', 'recovered', 'echo: recovered',
  ])
  assert.equal(items[2].client_msg_id, 'failed-write')
})

test('normal permission requests and prompt replies reach their respective handlers', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-permission-'))
  const permissions = []
  const worker = new HermesAcp({
    bin: fixture, cwd: root, env: { ...process.env, HERMES_TEST_STATE: root },
    onPermission: (params) => {
      permissions.push(params)
      return { outcome: 'selected', optionId: 'once' }
    },
  })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  await worker.initialize()
  const { sessionId } = await worker.call('session/new', { cwd: root, mcpServers: [] })
  const reply = await worker.call('session/prompt', { sessionId, prompt: [{ type: 'text', text: 'permission' }] })
  assert.equal(reply.stopReason, 'end_turn')
  assert.equal(permissions.length, 1)
  assert.equal(permissions[0].sessionId, sessionId)
})

test('worker exit drains its final response and stop settles without a close event', { timeout: 4_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-exit-'))
  t.after(() => removeRoot(root))
  const worker = new HermesAcp({
    bin: fixture, cwd: root,
    env: { ...process.env, HERMES_TEST_STATE: root, HERMES_TEST_EXIT_AFTER_LIST: '1' },
  })
  await worker.initialize()
  worker.child.removeAllListeners('close')
  // Without its close event the drain settles on HermesAcp's bounded drain timer, which is unref'd: a runtime's
  // connection to the node keeps its process alive meanwhile. Stand in for it, or Node 22's test runner sees an
  // empty event loop and cancels this test and every one after it.
  const keepAlive = setInterval(() => {}, 1_000)
  t.after(() => clearInterval(keepAlive))
  worker.child.stdout.pause()
  const exit = once(worker.child, 'exit')
  const reply = worker.call('session/list', {})
  const stop = worker.stop()
  // Defer reads until after exit to exercise data still buffered in stdout.
  assert.deepEqual(await exit, [0, null])
  worker.child.stdout.resume()
  assert.deepEqual(await reply, { sessions: [] })
  await stop
  await worker.drained
  assert.equal(worker.closed, true)
  assert.equal(worker.child.stdout.destroyed, true)
  assert.equal(worker.child.stderr.destroyed, true)
})

test('consecutive Hermes message IDs live-stream the full text and clear it at the turn boundary', async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const params = { session_id: session.session_id }
  await call('session.watch', { ...params, since_seq: 0 })
  await call('session.send', { ...params, text: 'segmented' })
  const deltas = () => node.all('session.delta').map(({ text }) => text)
  await until('full replacement delta', () => deltas().includes('first second'))
  assert.equal(deltas().includes('second'), false)
  await call('session.interrupt', params)
  await until('cleared stream', () => deltas().at(-1) === '')
  await call('session.send', { ...params, text: 'hold' })
  await until('next turn starts a fresh stream', () => deltas().at(-1) === 'streaming')
  await call('session.interrupt', params)
})

test('tool_call_update preserves intermediate state, handles nullish/direct content, and avoids quoted empty output', async (t) => {
  const { cwd, storage, call } = await setup(t)
  const updates = [
    sessionText('user_message_chunk', 'run tools'),
    { sessionUpdate: 'tool_call', toolCallId: 'silent-1', kind: 'execute', rawInput: { command: 'true' } },
    { sessionUpdate: 'tool_call_update', toolCallId: 'silent-1', status: 'completed' },
    { sessionUpdate: 'tool_call', toolCallId: 'stream-2', kind: 'execute', rawInput: {} },
    {
      sessionUpdate: 'tool_call_update',
      toolCallId: 'stream-2',
      status: 'in_progress',
      rawInput: { command: 'printf streamed' },
      content: [null, { type: 'text', text: 'direct line' }, { content: { type: 'text', text: 'nested line' } }],
    },
    { sessionUpdate: 'tool_call_update', toolCallId: 'stream-2', status: 'completed', content: [] },
    { sessionUpdate: 'tool_call', toolCallId: 'raw-3', kind: 'execute', rawInput: { command: 'fail-cmd' } },
    {
      sessionUpdate: 'tool_call_update',
      toolCallId: 'raw-3',
      status: 'in_progress',
      rawOutput: { output: 'stderr summary', exitCode: 1 },
    },
    { sessionUpdate: 'tool_call_update', toolCallId: 'raw-3', status: 'failed', rawOutput: null },
  ]
  const session = await seedSession(storage, cwd, {}, updates)
  const { items } = await call('session.items', session)
  assert.equal(items[1].kind, 'tool_use')
  assert.equal(items[2].kind, 'tool_result')
  assert.equal(items[2].text, '')
  assert.equal(items[2].is_error, false)

  assert.deepEqual(items[3].tool_input, { command: 'printf streamed' })
  assert.equal(items[4].text, 'direct line\nnested line')
  assert.equal(items[4].is_error, false)

  assert.equal(items[6].text, 'stderr summary')
  assert.equal(items[6].is_error, true)
})

test('session.start returns live rows, enforces cwd matching in-memory, and rejects occupied discovered IDs', async (t) => {
  const { cwd, storage, call } = await setup(t)
  const otherCwd = join(storage, 'other-workspace')
  await mkdir(otherCwd)

  const { session } = await call('session.start', { cwd, session_id: 'live-start' })
  assert.equal(session.status, 'idle')
  await call('session.send', { session_id: 'live-start', text: 'hello' })
  await until('reply settled', async () => (await call('session.items', { session_id: 'live-start' })).items.at(-1)?.text === 'echo: hello')

  const repeated = await call('session.start', { cwd, session_id: 'live-start' })
  assert.equal(repeated.session.status, 'done')
  assert.equal(repeated.session.last_text, 'echo: hello')

  await assert.rejects(call('session.start', { cwd: otherCwd, session_id: 'live-start' }), { code: 'invalid_params' })

  const byMsg = await call('session.start', { cwd, prompt: 'msg start', client_msg_id: 'msg-id-1' })
  await until('msg start settled', async () => (await call('session.items', { session_id: byMsg.session.session_id })).items.at(-1)?.text === 'echo: msg start')
  const byMsgRepeat = await call('session.start', { cwd, prompt: 'msg start', client_msg_id: 'msg-id-1' })
  assert.equal(byMsgRepeat.session.session_id, byMsg.session.session_id)
  assert.equal(byMsgRepeat.session.status, 'done')
  await assert.rejects(call('session.start', { cwd: otherCwd, prompt: 'msg start', client_msg_id: 'msg-id-1' }), { code: 'invalid_params' })

  const seeded = await seedSession(storage, cwd)
  await call('sessions.history', { since: new Date(0).toISOString() })
  await assert.rejects(call('session.start', { cwd, session_id: seeded.session_id }), { code: 'invalid_params' })
})

test('scan replaces an unwritable or failed catalog worker and chains mid-scan arrivals', async (t) => {
  const workers = []
  const origInit = HermesAcp.prototype.initialize
  t.mock.method(HermesAcp.prototype, 'initialize', async function () {
    workers.push(this)
    return origInit.call(this)
  })
  const { cwd, storage, call } = await setup(t)
  assert.equal(workers.length, 1)
  workers[0].child.stdin.end()
  assert.equal(workers[0].writable, false)

  await writeFile(join(storage, 'native-seeded.json'), JSON.stringify({
    info: { sessionId: 'native-seeded', cwd, updatedAt: '2025-01-01T00:00:00.000Z' }, updates: [],
  }))
  const { rows } = await call('sessions.history', { since: new Date(0).toISOString() })
  assert.ok(rows.some((r) => r.session_id === 'hermes-native-seeded'))
  assert.ok(workers.length >= 2)
})

test('numeric Unix timestamps, millisecond strings, and Windows tilde HERMES_HOME resolve accurately', async (t) => {
  assert.equal(profileHome({ HOME: '/Users/example', HERMES_HOME: '~\\custom-hermes' }), resolve('/Users/example', 'custom-hermes'))
  const { cwd, storage, call } = await setup(t)
  await writeFile(join(storage, 'num-sec.json'), JSON.stringify({
    info: { sessionId: 'num-sec', cwd, updatedAt: 1700000000.5 }, updates: [],
  }))
  await writeFile(join(storage, 'str-ms.json'), JSON.stringify({
    info: { sessionId: 'str-ms', cwd, updatedAt: '1700000005000' }, updates: [],
  }))
  const { rows } = await call('sessions.history', { since: new Date(0).toISOString() })
  const byId = Object.fromEntries(rows.map((r) => [r.session_id, r.updated_at]))
  assert.equal(byId['hermes-num-sec'], '2023-11-14T22:13:20.500Z')
  assert.equal(byId['hermes-str-ms'], '2023-11-14T22:13:25.000Z')
})

test('replayed history items keep persisted event and session timestamps instead of the load moment', async (t) => {
  const { cwd, storage, call } = await setup(t)
  const catalogUpdatedAt = '2025-06-01T00:00:00.000Z'
  const updates = [
    {
      sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'synthetic user prompt' },
      timestamp: '2025-03-01T08:00:00.000Z',
    },
    {
      sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'synthetic assistant reply' },
      timestamp: '2025-03-02T00:00:00.000Z',
    },
    {
      sessionUpdate: 'tool_call', toolCallId: 'ts-tool-1', kind: 'execute', title: 'Echo',
      rawInput: { command: 'echo synthetic' },
    },
    {
      sessionUpdate: 'tool_call_update', toolCallId: 'ts-tool-1', status: 'completed',
      rawOutput: 'synthetic tool output',
    },
  ]
  await writeFile(join(storage, 'ancient-history.json'), JSON.stringify({
    info: { sessionId: 'ancient-history', cwd, updatedAt: catalogUpdatedAt }, updates,
  }))
  const session = { session_id: 'hermes-ancient-history' }
  const { items } = await call('session.items', session)
  assert.equal(items.length, 4)
  const iso = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/
  for (const item of items) {
    assert.match(item.ts, iso, `item ${item.id} must carry an ISO timestamp`)
    assert.ok(
      Date.now() - Date.parse(item.ts) > 24 * 60 * 60 * 1000,
      `item ${item.id} must keep a persisted ancient timestamp, got ${item.ts}`,
    )
  }
  const byText = Object.fromEntries(items.filter((i) => typeof i.text === 'string').map((i) => [i.text, i]))
  assert.equal(byText['synthetic user prompt'].ts, '2025-03-01T08:00:00.000Z')
  assert.equal(byText['synthetic assistant reply'].ts, '2025-03-02T00:00:00.000Z')
  const toolUse = items.find((i) => i.kind === 'tool_use' && i.tool_use_id === 'ts-tool-1')
  const toolResult = items.find((i) => i.kind === 'tool_result' && i.tool_use_id === 'ts-tool-1')
  assert.ok(toolUse && toolResult, 'the replayed tool pair must be present')
  assert.equal(toolUse.ts, catalogUpdatedAt, 'tool events without their own time use the catalog fallback')
  assert.equal(toolResult.ts, catalogUpdatedAt)

  const { rows } = await call('sessions.history', { since: new Date(0).toISOString() })
  const row = rows.find((r) => r.session_id === session.session_id)
  assert.ok(row, 'the seeded ancient session must be listed by history')
  assert.equal(row.updated_at, catalogUpdatedAt)
})

test('scan during startup does not arm an idle timer and worker exit clears its pending idle timer', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-idle-'))
  const storage = join(root, 'profile')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })
  const IDLE_MS = 123_456
  const timers = []
  const origSetTimeout = globalThis.setTimeout
  const origClearTimeout = globalThis.clearTimeout
  t.mock.method(globalThis, 'setTimeout', (fn, ms, ...args) => {
    if (ms === IDLE_MS) {
      const entry = { fn, cleared: false, unref() {} }
      timers.push(entry)
      return entry
    }
    return origSetTimeout(fn, ms, ...args)
  })
  t.mock.method(globalThis, 'clearTimeout', (handle) => {
    if (handle && typeof handle === 'object' && 'cleared' in handle) {
      handle.cleared = true
      return
    }
    return origClearTimeout(handle)
  })

  const origCall = HermesAcp.prototype.call
  let holdNextList = false
  let releaseList
  let listHeld
  const loadedWorkers = []
  t.mock.method(HermesAcp.prototype, 'call', async function (method, params, timeout) {
    if (method === 'session/list' && holdNextList) {
      holdNextList = false
      return new Promise((resolve) => {
        releaseList = resolve
        listHeld?.()
      })
    }
    const result = await origCall.call(this, method, params, timeout)
    if (method === 'session/new' && releaseList) {
      const finishList = releaseList
      releaseList = undefined
      queueMicrotask(() => finishList({
        sessions: [{ sessionId: result.sessionId, cwd, updatedAt: new Date().toISOString() }],
      }))
    }
    if (method === 'session/load') loadedWorkers.push(this)
    return result
  })

  const runtime = createHermesRuntime({
    bin: fixture, socketPath: node.path,
    env: { ...process.env, HERMES_HOME: storage, HERMES_TEST_STATE: storage },
    retryMs: 20, scanMs: 60_000, idleMs: IDLE_MS,
  })
  t.after(async () => {
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)

  // Part 1: A scan completing while createSession is awaiting saved.save() must not arm an idle timer on the starting session.
  holdNextList = true
  const listWait = new Promise((resolve) => { listHeld = resolve })
  const historyCall = node.peer.call('sessions.history', { since: new Date(0).toISOString() })
  await listWait
  const started = await node.peer.call('session.start', { cwd })
  await historyCall
  assert.ok(started.session.session_id)
  assert.equal(timers.length, 0, 'scan must not arm an idle timer while a session is still starting')

  // Part 2: When a loaded idle worker exits, its pending idle timer must be cleared rather than left dangling.
  const seeded = await seedSession(storage, cwd)
  await node.peer.call('session.items', seeded)
  assert.equal(timers.length, 1, 'loaded idle session should arm an idle timer')
  assert.equal(timers[0].cleared, false)
  const worker = loadedWorkers.at(-1)
  worker.child.kill('SIGKILL')
  await worker.drained
  assert.equal(timers[0].cleared, true, 'exited worker must clear its pending idle timer')
})

test('HermesAcp handles repeated stdin errors and stdout/stderr stream errors without crashing', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-stream-err-'))
  t.after(() => removeRoot(root))
  const worker = new HermesAcp({ bin: fixture, cwd: root, env: { ...process.env, HERMES_TEST_STATE: root } })
  t.after(() => worker.stop())
  await worker.initialize()

  assert.doesNotThrow(() => {
    worker.child.stdin.emit('error', Object.assign(new Error('first EPIPE'), { code: 'EPIPE' }))
    worker.child.stdin.emit('error', Object.assign(new Error('second EPIPE'), { code: 'EPIPE' }))
    worker.child.stdout.emit('error', Object.assign(new Error('stdout EIO'), { code: 'EIO' }))
    worker.child.stderr.emit('error', Object.assign(new Error('stderr EIO'), { code: 'EIO' }))
  })
  assert.equal(worker.writable, false)
  await worker.stop()
})

test('failed initial prompt during session.start does not poison client_msg_id in startClients', async (t) => {
  const origCall = HermesAcp.prototype.call
  let failFirstNew = true
  let failedNativeId
  let storageDir
  t.mock.method(HermesAcp.prototype, 'call', async function (method, params, timeout) {
    const result = await origCall.call(this, method, params, timeout)
    if (method === 'session/new' && failFirstNew) {
      failFirstNew = false
      failedNativeId = result.sessionId
      // Persist a native session whose first session/load fails, and mark the worker non-writable
      // (without closing the process before saved.save() completes) so begin() deterministically reloads and hits session/load.
      await writeFile(join(storageDir, `${result.sessionId}.json`), JSON.stringify({
        info: { sessionId: result.sessionId, cwd: params.cwd, updatedAt: new Date().toISOString() },
        updates: [],
        failLoad: true,
      }))
      this.writeFailed = true
    }
    return result
  })

  const { cwd, storage, call } = await setup(t)
  storageDir = storage

  await assert.rejects(
    call('session.start', { cwd, prompt: 'initial prompt', client_msg_id: 'start-retry-msg' }),
    /Hermes ACP session\/load failed/,
  )

  // Rediscover the unprompted native session via scan.
  await call('sessions.history', { since: new Date(0).toISOString() })

  // Retrying session.start with the same client_msg_id must start cleanly and deliver the initial prompt.
  const retried = await call('session.start', { cwd, prompt: 'initial prompt', client_msg_id: 'start-retry-msg' })
  assert.notEqual(retried.session.session_id, `hermes-${failedNativeId}`, 'retry must not return the failed unprompted session')
  await until(
    'retried initial prompt delivered',
    async () => (await call('session.items', { session_id: retried.session.session_id })).items.at(-1)?.text === 'echo: initial prompt',
  )
})

test('failed overlapping scan clears rescanning instead of permanently poisoning later overlapping scans', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-rescan-'))
  const storage = join(root, 'profile')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })

  const origCall = HermesAcp.prototype.call
  const scriptedLists = []
  t.mock.method(HermesAcp.prototype, 'call', async function (method, params, timeout) {
    if (method === 'session/list' && scriptedLists.length > 0) {
      return scriptedLists.shift()(this, params, timeout)
    }
    return origCall.call(this, method, params, timeout)
  })

  const runtime = createHermesRuntime({
    bin: fixture, socketPath: node.path,
    env: { ...process.env, HERMES_HOME: storage, HERMES_TEST_STATE: storage },
    retryMs: 20, scanMs: 60_000, idleMs: 60_000,
  })
  t.after(async () => {
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)
  await seedSession(storage, cwd)

  // Deterministic barrier: session.unwatch runs synchronously on the same ordered socket after an earlier sessions.history entered scan().
  const history = () => node.peer.call('sessions.history', { since: new Date(0).toISOString() })
  const syncOrdered = () => node.peer.call('session.unwatch', { session_id: 'sync-barrier' })

  // Case 1: Both an in-flight scan and its immediate follow-up fail, then Hermes recovers.
  let holdFirstReached
  const firstHeld = new Promise((resolve) => { holdFirstReached = resolve })
  let rejectFirst
  scriptedLists.push(
    () => new Promise((_, reject) => {
      rejectFirst = reject
      holdFirstReached()
    }),
    () => Promise.reject(new Error('outage-2')),
  )

  const fail1 = history()
  await firstHeld
  const fail2 = history()
  await syncOrdered()
  rejectFirst(new Error('outage-1'))
  await assert.rejects(fail1, /outage-1/)
  await assert.rejects(fail2, /outage-2/)

  // After recovery, a fresh overlapping pair of scans must both succeed (no stale outage-1 cached in rescanning).
  let holdRecoverReached
  const recoverHeld = new Promise((resolve) => { holdRecoverReached = resolve })
  let releaseRecover
  scriptedLists.push((acp, params, timeout) => new Promise((resolve, reject) => {
    releaseRecover = () => origCall.call(acp, 'session/list', params, timeout).then(resolve, reject)
    holdRecoverReached()
  }))

  const ok1 = history()
  await recoverHeld
  const ok2 = history()
  await syncOrdered()
  releaseRecover()
  const [res1, res2] = await Promise.all([ok1, ok2])
  assert.ok(res1.rows.some((r) => r.session_id === 'hermes-native-seeded'))
  assert.ok(res2.rows.some((r) => r.session_id === 'hermes-native-seeded'))
})

test('undated catalog sessions do not fabricate now() and adopt real timestamps on later scans', async (t) => {
  const { node, cwd, storage, call } = await setup(t)
  const missingFile = join(storage, 'undated-missing.json')
  const invalidFile = join(storage, 'undated-invalid.json')
  const datedFile = join(storage, 'dated-old.json')
  const ancientTs = '2025-01-01T00:00:00.000Z'
  const recoveredTs = '2025-02-01T12:00:00.000Z'

  await Promise.all([
    writeFile(missingFile, JSON.stringify({
      info: { sessionId: 'undated-missing', cwd },
      updates: [sessionText('user_message_chunk', 'historical prompt')],
    })),
    writeFile(invalidFile, JSON.stringify({
      info: { sessionId: 'undated-invalid', cwd, updatedAt: 'not-a-timestamp' },
      updates: [],
    })),
    writeFile(datedFile, JSON.stringify({
      info: { sessionId: 'dated-old', cwd, updatedAt: ancientTs },
      updates: [],
    })),
  ])

  const recentHistory = await call('sessions.history', {
    since: new Date(Date.now() - 60_000).toISOString(),
    until: new Date(Date.now() + 60_000).toISOString(),
  })
  assert.deepEqual(
    recentHistory.rows.map((r) => r.session_id),
    [],
    'undated sessions must not appear in a recent history window',
  )

  const allHistory = await call('sessions.history', { since: new Date(0).toISOString() })
  assert.deepEqual(
    allHistory.rows.map((r) => r.session_id),
    ['hermes-dated-old'],
    'undated sessions must be excluded from history until a real timestamp is reported',
  )

  const recentListed = node.last('runtime.sessions')?.sessions ?? []
  assert.equal(recentListed.some((r) => r.session_id === 'hermes-undated-missing'), false)
  assert.equal(recentListed.some((r) => r.session_id === 'hermes-undated-invalid'), false)

  // A subsequent scan reporting the real persisted timestamp must populate s.updated and replay fallbackTs.
  await writeFile(missingFile, JSON.stringify({
    info: { sessionId: 'undated-missing', cwd, updatedAt: recoveredTs },
    updates: [sessionText('user_message_chunk', 'historical prompt')],
  }))

  const afterRecovery = await call('sessions.history', { since: new Date(0).toISOString() })
  const recoveredRow = afterRecovery.rows.find((r) => r.session_id === 'hermes-undated-missing')
  assert.ok(recoveredRow, 'session must appear in history once a real updatedAt is scanned')
  assert.equal(recoveredRow.updated_at, recoveredTs)

  const { items } = await call('session.items', { session_id: 'hermes-undated-missing' })
  assert.equal(items.length, 1)
  assert.equal(items[0].ts, recoveredTs)

  // Locally created sessions must still receive a current updated_at timestamp.
  const beforeStart = Date.now()
  const { session: created } = await call('session.start', { cwd })
  assert.ok(Number.isFinite(Date.parse(created.updated_at)))
  assert.ok(Date.parse(created.updated_at) >= beforeStart - 1000)
})

test('HermesAcp handles synchronous stdin.write throws in answer(), notify(), and call() without unhandled rejections', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-sync-write-'))
  const workers = []
  const unhandled = []
  const onUnhandled = (reason) => unhandled.push(reason)
  process.on('unhandledRejection', onUnhandled)
  t.after(async () => {
    process.off('unhandledRejection', onUnhandled)
    await Promise.allSettled(workers.map((worker) => worker.stop()))
    await removeRoot(root)
  })

  const makeWorker = async () => {
    const worker = new HermesAcp({ bin: fixture, cwd: root, env: { ...process.env, HERMES_TEST_STATE: root } })
    workers.push(worker)
    await worker.initialize()
    return worker
  }

  // 1. answer() must not reject or leak an unhandledRejection when stdin.write() throws synchronously.
  const w1 = await makeWorker()
  w1.child.stdin.write = () => { throw new Error('broken pipe in answer') }
  await assert.doesNotReject(w1.answer({ id: 'rev-1', method: 'session/request_permission', params: {} }, () => ({ outcome: 'cancelled' })))
  assert.equal(w1.writable, false, 'synchronous stdin.write throw must mark worker unwritable')

  // 2. notify() must return false without throwing when stdin.write() throws synchronously.
  const w2 = await makeWorker()
  w2.child.stdin.write = () => { throw new Error('broken pipe in notify') }
  assert.equal(w2.notify('session/cancel', { sessionId: 's1' }), false)
  assert.equal(w2.writable, false)

  // 3. call() must reject cleanly, clear pending, and mark worker unwritable on synchronous stdin.write throw.
  const w3 = await makeWorker()
  w3.child.stdin.write = () => { throw new Error('broken pipe in call') }
  await assert.rejects(w3.call('session/list', {}), /Hermes ACP disconnected/)
  assert.equal(w3.pending.size, 0)
  assert.equal(w3.writable, false)
  assert.deepEqual(unhandled, [])
})

test('HermesAcp stop() still terminates worker when stdin.end() throws synchronously', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-sync-end-'))
  t.after(() => removeRoot(root))
  const worker = new HermesAcp({ bin: fixture, cwd: root, env: { ...process.env, HERMES_TEST_STATE: root } })
  const pid = worker.child.pid
  assert.ok(pid)
  t.after(() => {
    try { process.kill(-pid, 'SIGKILL') } catch {}
    try { process.kill(pid, 'SIGKILL') } catch {}
  })
  await worker.initialize()
  worker.child.stdin.end = () => { throw new Error('broken pipe on end') }

  await assert.doesNotReject(worker.stop())
  assert.equal(worker.closed, true)
  assert.ok(worker.child.exitCode !== null || worker.child.signalCode !== null, 'worker process must be terminated even when stdin.end() throws')
  assert.throws(() => process.kill(pid, 0), { code: 'ESRCH' })
})

test('failed initial prompt during session.start rolls back persisted identity for requested session_id', async (t) => {
  const origCall = HermesAcp.prototype.call
  let failFirstNew = true
  let failedNativeId
  let storageDir
  t.mock.method(HermesAcp.prototype, 'call', async function (method, params, timeout) {
    const result = await origCall.call(this, method, params, timeout)
    if (method === 'session/new' && failFirstNew) {
      failFirstNew = false
      failedNativeId = result.sessionId
      // Persist an unprompted native session whose load fails, and mark the worker non-writable
      // (without closing the process before saved.save() completes) so begin() deterministically reloads and hits session/load.
      await writeFile(join(storageDir, `${result.sessionId}.json`), JSON.stringify({
        info: { sessionId: result.sessionId, cwd: params.cwd, updatedAt: new Date().toISOString() },
        updates: [],
        failLoad: true,
      }))
      this.writeFailed = true
    }
    return result
  })

  const { cwd, storage, restart, call } = await setup(t)
  storageDir = storage
  const requestedId = 'custom-retry-session'

  await assert.rejects(
    call('session.start', {
      cwd, session_id: requestedId, prompt: 'initial prompt', client_msg_id: 'start-custom-retry',
    }),
    /Hermes ACP session\/load failed/,
  )

  // The orphaned identity file must be removed so neither scan nor restart binds requestedId to the failed native session.
  await assert.rejects(access(join(storage, 'persona-acp', `${failedNativeId}.json`)), { code: 'ENOENT' })

  await restart()
  const history = await call('sessions.history', { since: new Date(0).toISOString() })
  assert.equal(
    history.rows.some((r) => r.session_id === requestedId),
    false,
    'failed createSession must not leave requested session_id bound to the unprompted native session',
  )

  // Retrying session.start with the same requested session_id must succeed and deliver the initial prompt.
  const retried = await call('session.start', {
    cwd, session_id: requestedId, prompt: 'initial prompt', client_msg_id: 'start-custom-retry',
  })
  assert.equal(retried.session.session_id, requestedId)
  await until(
    'retried initial prompt delivered for requested session_id',
    async () => (await call('session.items', { session_id: requestedId })).items.at(-1)?.text === 'echo: initial prompt',
  )
})

test('reloads cached transcript when a scan observes a newer external updatedAt', async (t) => {
  const { cwd, storage, call } = await setup(t)
  const nativeId = 'native-external-update'
  const session = { session_id: `hermes-${nativeId}` }
  const sessionFile = join(storage, `${nativeId}.json`)
  const initialUpdates = [
    sessionText('user_message_chunk', 'first question'),
    sessionText('agent_message_chunk', 'first answer'),
  ]
  await writeFile(sessionFile, JSON.stringify({
    info: { sessionId: nativeId, cwd, updatedAt: '2026-06-01T10:00:00.000Z' },
    updates: initialUpdates,
  }))

  // Initial view loads s.content into memory and keeps an idle worker alive.
  const before = await call('session.items', session)
  assert.deepEqual(before.items.map((i) => i.text), ['first question', 'first answer'])
  const beforeHistory = (await call('sessions.history', { since: new Date(0).toISOString() }))
    .rows.find((r) => r.session_id === session.session_id)

  // Simulate Hermes continuing the session externally (CLI/TUI/gateway), advancing updatedAt.
  const externalUpdates = [
    ...initialUpdates,
    sessionText('user_message_chunk', 'external follow-up'),
    sessionText('agent_message_chunk', 'external reply'),
  ]
  await writeFile(sessionFile, JSON.stringify({
    info: { sessionId: nativeId, cwd, updatedAt: '2026-06-01T10:05:00.000Z' },
    updates: externalUpdates,
  }))

  // A subsequent scan picks up the newer updatedAt and bumps rev.
  const scanned = (await call('sessions.history', { since: new Date(0).toISOString() }))
    .rows.find((r) => r.session_id === session.session_id)
  assert.equal(scanned.updated_at, '2026-06-01T10:05:00.000Z')
  assert.ok(scanned.rev > beforeHistory.rev, 'scan must bump rev when an already-loaded session advances externally')

  // Reading items/cursor must reload the updated transcript instead of serving stale cached content.
  const after = await call('session.items', session)
  assert.notEqual(after.history, before.history)
  assert.deepEqual(
    after.items.map((i) => i.text),
    ['first question', 'first answer', 'external follow-up', 'external reply'],
  )
  assert.equal(after.to_seq, 4)

  // Another external update followed by a Persona send must also reload before appending the new prompt.
  await writeFile(sessionFile, JSON.stringify({
    info: { sessionId: nativeId, cwd, updatedAt: '2026-06-01T10:10:00.000Z' },
    updates: [
      ...externalUpdates,
      sessionText('user_message_chunk', 'second external turn'),
      sessionText('agent_message_chunk', 'second external reply'),
    ],
  }))
  await call('sessions.history', { since: new Date(0).toISOString() })
  await call('session.send', { ...session, text: 'from persona' })
  await until(
    'persona reply appended after reloaded external turn',
    async () => (await call('session.items', session)).items.at(-1)?.text === 'echo: from persona',
  )
  assert.deepEqual(
    (await call('session.items', session)).items.map((i) => i.text),
    [
      'first question', 'first answer',
      'external follow-up', 'external reply',
      'second external turn', 'second external reply',
      'from persona', 'echo: from persona',
    ],
  )
})

test('reloads when a scan observes a newer updatedAt during an in-flight session/load for both reads and sends', { timeout: 10_000 }, async (t) => {
  const { cwd, storage, call } = await setup(t)
  const nativeId = 'native-stale-mid-load'
  const session = { session_id: `hermes-${nativeId}` }
  const sessionFile = join(storage, `${nativeId}.json`)
  const hold = join(storage, 'load-hold')
  const loadStarted = join(storage, 'load-started')
  const t1Updates = [
    sessionText('user_message_chunk', 'turn 1'),
    sessionText('agent_message_chunk', 'reply 1'),
  ]
  const t2Updates = [
    ...t1Updates,
    sessionText('user_message_chunk', 'turn 2'),
    sessionText('agent_message_chunk', 'reply 2'),
  ]
  const t3Updates = [
    ...t2Updates,
    sessionText('user_message_chunk', 'turn 3'),
    sessionText('agent_message_chunk', 'reply 3'),
  ]
  const t4Updates = [
    ...t3Updates,
    sessionText('user_message_chunk', 'turn 4'),
    sessionText('agent_message_chunk', 'reply 4'),
  ]

  try {
    // Part 1: Initial load (s.content is undefined) races with a scan seeing T2 > T1.
    await writeFile(hold, '')
    await writeFile(sessionFile, JSON.stringify({
      info: { sessionId: nativeId, cwd, updatedAt: '2026-06-02T10:00:00.000Z' },
      updates: t1Updates,
      holdLoad: true,
    }))
    await call('sessions.history', { since: new Date(0).toISOString() })

    const firstRead = call('session.items', session)
    await until('initial load started', () => access(loadStarted).then(() => true, () => false))

    await writeFile(sessionFile, JSON.stringify({
      info: { sessionId: nativeId, cwd, updatedAt: '2026-06-02T10:05:00.000Z' },
      updates: t2Updates,
    }))
    await call('sessions.history', { since: new Date(0).toISOString() })
    await rm(hold, { force: true })

    const afterInitial = await firstRead
    assert.deepEqual(
      afterInitial.items.map((i) => i.text),
      ['turn 1', 'reply 1', 'turn 2', 'reply 2'],
      'initial load must mark stale and reload when scan advances updatedAt mid-load',
    )

    // Part 2: session.send joins an in-flight reload whose updatedAt advances again (T3 -> T4) mid-load.
    await rm(loadStarted, { force: true })
    await writeFile(hold, '')
    await writeFile(sessionFile, JSON.stringify({
      info: { sessionId: nativeId, cwd, updatedAt: '2026-06-02T10:10:00.000Z' },
      updates: t3Updates,
      holdLoad: true,
    }))
    await call('sessions.history', { since: new Date(0).toISOString() })

    const secondRead = call('session.items', session)
    await until('second load started', () => access(loadStarted).then(() => true, () => false))

    await writeFile(sessionFile, JSON.stringify({
      info: { sessionId: nativeId, cwd, updatedAt: '2026-06-02T10:15:00.000Z' },
      updates: t4Updates,
    }))
    await call('sessions.history', { since: new Date(0).toISOString() })

    const sending = call('session.send', { ...session, text: 'from persona' })
    await call('session.unwatch', { session_id: 'sync-barrier' })
    await rm(hold, { force: true })

    await Promise.all([secondRead, sending])
    await until(
      'persona reply delivered after reloading T4',
      async () => (await call('session.items', session)).items.at(-1)?.text === 'echo: from persona',
    )
    assert.deepEqual(
      (await call('session.items', session)).items.map((i) => i.text),
      [
        'turn 1', 'reply 1',
        'turn 2', 'reply 2',
        'turn 3', 'reply 3',
        'turn 4', 'reply 4',
        'from persona', 'echo: from persona',
      ],
    )
  } finally {
    await rm(hold, { force: true })
  }
})

test('launch runs JS entry points through process.execPath and leaves native binaries unchanged', () => {
  for (const script of ['/tmp/wrapper.js', '/tmp/acp-fixture.mjs', 'C:\\tools\\hermes.cjs']) {
    assert.deepEqual(launch(script, ['acp']), { command: process.execPath, args: [script, 'acp'] })
  }
  assert.deepEqual(launch('hermes', ['acp']), { command: 'hermes', args: ['acp'] })
})


test('each session is reported with the process it runs in, until that ends', async (t) => {
  const { node, cwd, call, restart } = await setup(t)
  const pidOf = (id) => node.last('runtime.session_pids')?.pids?.[id]
  const start = async (session_id) => {
    await call('session.start', { cwd, session_id, prompt: 'hello' })
    // Told by the time the start answers, which is before anything else can ask for the session.
    const pid = pidOf(session_id)
    assert.ok(Number.isInteger(pid) && pid > 0 && pid !== process.pid, `${session_id}: ${pid}`)
    return pid
  }
  const [one, two] = [await start('persona-one'), await start('persona-two')]
  assert.notEqual(one, two)
  await until('idle workers are no longer reported', () => !pidOf('persona-one') && !pidOf('persona-two'))
  await restart()
  await call('session.send', { session_id: 'persona-one', text: 'again' })
  assert.ok(pidOf('persona-one') > 0, 'the new worker is reported before it is sent the message')
})

// Hold each permission until the preceding ACP events have reached the watcher.
async function toolSteps(t, steps) {
  const { node, cwd, call } = await setup(t)
  const { session_id } = (await call('session.start', { cwd })).session
  const gates = steps.map(() => Promise.withResolvers())
  node.resolve = () => gates[node.asked.length - 1].promise
  await call('session.watch', { session_id, since_seq: 0 })
  await call('session.send', { session_id, text: 'tool steps ' + JSON.stringify(steps) })
  const step = async (index) => {
    if (index) gates[index - 1].resolve({ allow: true })
    await until('permission ' + index, () => node.asked.length > index)
    return node.asked[index]
  }
  const rev = async () => (await call('sessions.history', { since: new Date(0).toISOString() }))
    .rows.find((row) => row.session_id === session_id).rev
  return { step, rev, batches: () => node.all('session.items') }
}

test('watchers receive each tool refinement once, including the result on completion', async (t) => {
  const toolCall = { toolCallId: 't' }
  const update = { sessionUpdate: 'tool_call_update', ...toolCall }
  const { step, rev, batches } = await toolSteps(t, [
    { updates: [{ sessionUpdate: 'tool_call', ...toolCall }], toolCall },
    { updates: [{ ...update, status: 'in_progress', title: 'Inspect' }], toolCall },
    { updates: [{ ...update, status: 'in_progress', rawInput: {} }], toolCall },
    { updates: [{ ...update, status: 'completed', kind: 'read', locations: [{ path: 'sample' }], rawOutput: 'ok' }],
      toolCall: { toolCallId: 'next' } },
  ])
  await step(0)
  await until('initial tool', () => batches().at(-1)?.to_seq === 2)
  const initial = batches().at(-1).items.at(-1)
  const before = await rev()
  await step(1)
  assert.equal(await rev(), before + 1)
  await until('refined tool', () => batches().at(-1)?.update)
  assert.equal(batches().at(-1).to_seq, 2)
  assert.deepEqual(batches().at(-1).items, [{ ...initial, tool_name: 'Inspect' }])
  await step(2)
  assert.equal(await rev(), before + 1)
  await step(3)
  assert.equal(await rev(), before + 2)
  await until('tool result', () => batches().at(-1)?.to_seq === 3)
  assert.equal(batches().filter((batch) => batch.update).length, 2)
  const batch = batches().at(-1)
  assert.equal(batch.update, true)
  assert.deepEqual(batch.items[0], { ...initial, tool_name: 'Read', tool_input: { file_path: 'sample' } })
  assert.equal(batch.items[1].kind, 'tool_result')
  assert.equal(batch.items[1].text, 'ok')
})

test('permissions inherit active tool metadata and prefer explicit fields', async (t) => {
  const toolCall = { toolCallId: 't' }
  const { step } = await toolSteps(t, [
    { updates: [
      { sessionUpdate: 'tool_call', ...toolCall, title: ' Run ' },
      { sessionUpdate: 'tool_call_update', ...toolCall, kind: 'execute', rawInput: { command: 'pwd', cwd: '.' } },
    ], toolCall },
    { updates: [], toolCall: { ...toolCall, kind: ' ', title: ' Run shell ', rawInput: {} } },
    // Content/locations on request_permission must not clobber an already-populated rawInput.
    { updates: [], toolCall: { ...toolCall, content: [{ text: '$ stdout' }], locations: [{ path: 'out.txt' }] } },
    { updates: [], toolCall: { ...toolCall, kind: ' read ', title: 'Inspect', rawInput: { command: 'new' } } },
    // When tracked tool_input is empty, request_permission falls back to $ command using inherited kind.
    { updates: [{ sessionUpdate: 'tool_call', toolCallId: 't-empty', kind: 'execute', title: 'Run empty' }],
      toolCall: { toolCallId: 't-empty', content: [{ text: '$ ls' }] } },
    // Title-only resolved tool_name survives a human-readable permission summary without kind.
    { updates: [{ sessionUpdate: 'tool_call', toolCallId: 't-title', title: 'grep', rawInput: { pattern: 'x' } }],
      toolCall: { toolCallId: 't-title', title: 'Search repo' } },
  ])
  const check = async (index, name, summary, input) => {
    const card = await step(index)
    assert.equal(card.tool_name, name)
    assert.equal(card.summary, summary)
    assert.deepEqual(card.tool_input, input)
  }
  await check(0, 'Bash', 'Run', { command: 'pwd', cwd: '.' })
  await check(1, 'Bash', 'Run shell', { command: 'pwd', cwd: '.' })
  await check(2, 'Bash', 'Run', { command: 'pwd', cwd: '.' })
  await check(3, 'Read', 'Inspect', { command: 'new', cwd: '.' })
  await check(4, 'Bash', 'Run empty', { command: 'ls' })
  await check(5, 'Grep', 'Search repo', { pattern: 'x' })
})

test('interrupting session.start during initial reload stops replacement worker and fences late load', { timeout: 10_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-rollback-worker-'))
  const storage = join(root, 'profile')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })
  const hold = join(storage, 'load-hold')
  const loadStarted = join(storage, 'load-started')
  const origCall = HermesAcp.prototype.call
  let firstNew = true
  let reloadedAcp
  t.mock.method(HermesAcp.prototype, 'call', async function (method, params, timeout) {
    if (method === 'session/load') reloadedAcp = this
    const result = await origCall.call(this, method, params, timeout)
    if (method === 'session/new' && firstNew) {
      firstNew = false
      await writeFile(hold, '')
      await writeFile(join(storage, `${result.sessionId}.json`), JSON.stringify({
        info: { sessionId: result.sessionId, cwd: params.cwd, updatedAt: new Date().toISOString() },
        updates: [sessionText('user_message_chunk', 'persisted')],
        holdLoad: true,
      }))
      // Force begin() -> loaded() to spawn a replacement worker without racing acp.closed before saved.save() completes.
      this.writeFailed = true
    }
    return result
  })

  const runtime = createHermesRuntime({
    bin: fixture, socketPath: node.path,
    env: { ...process.env, HERMES_HOME: storage, HERMES_TEST_STATE: storage },
    retryMs: 20, scanMs: 60_000, idleMs: 60_000,
  })
  t.after(async () => {
    await rm(hold, { force: true })
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)

  const requestedId = 'interrupted-start'
  const starting = node.peer.call('session.start', { cwd, session_id: requestedId, prompt: 'initial prompt' })
  await until('replacement load started', () => access(loadStarted).then(() => true, () => false))
  await until(
    'session published before interrupt',
    () => node.last('runtime.sessions')?.sessions?.some((row) => row.session_id === requestedId),
  )

  const interrupted = node.peer.call('session.interrupt', { session_id: requestedId })
  await assert.rejects(starting, { code: 'not_delivered' })
  await interrupted

  assert.ok(reloadedAcp, 'expected a replacement ACP worker to have been created by loaded()')
  assert.equal(reloadedAcp.closed, true, 'rollback must stop the replacement ACP worker spawned during begin()')
  assert.ok(!node.last('runtime.session_pids')?.pids?.[requestedId], 'rollback must clear session PID')
  await until(
    'interrupted start removed from runtime.sessions',
    () => !node.last('runtime.sessions')?.sessions?.some((row) => row.session_id === requestedId),
    1_500,
  )

  // Release hold and verify late completion cannot resurrect worker, PID, or session row.
  await rm(hold, { force: true })
  await new Promise((resolve) => setTimeout(resolve, 120))
  assert.ok(!node.last('runtime.session_pids')?.pids?.[requestedId])
  assert.equal(node.last('runtime.sessions')?.sessions?.some((row) => row.session_id === requestedId), false)
})

test('seeded interleaving: session.start rollback across loaded() async checkpoints leaves no leaked worker or stale PID', { timeout: 40_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-rollback-interleave-'))
  const storage = join(root, 'profile')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })
  const origCall = HermesAcp.prototype.call

  // Deterministic PRNG (mulberry32) selecting checkpoint release ordering across rounds.
  let state = 0x51a7f3c9
  const nextRand = () => {
    state = (state + 0x6d2b79f5) | 0
    let z = Math.imul(state ^ (state >>> 15), 1 | state)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  let activeCase = null
  const spawnedForCase = new Set()
  t.mock.method(HermesAcp.prototype, 'call', async function (method, params, timeout) {
    if (activeCase && activeCase.newDone) {
      if (method !== 'session/list') spawnedForCase.add(this)
      if (!activeCase.gateTriggered && method === activeCase.checkpoint) {
        activeCase.gateTriggered = true
        activeCase.gateReached.resolve()
        await activeCase.gateRelease.promise
      }
    }
    const result = await origCall.call(this, method, params, timeout)
    if (activeCase && method === 'session/new' && !activeCase.newDone) {
      activeCase.newDone = true
      spawnedForCase.add(this)
      await writeFile(join(storage, `${result.sessionId}.json`), JSON.stringify({
        info: { sessionId: result.sessionId, cwd: params.cwd, updatedAt: new Date().toISOString() },
        updates: [],
      }))
      // Force begin() -> loaded() to spawn a replacement worker without racing acp.closed before saved.save() completes.
      this.writeFailed = true
    }
    return result
  })

  const runtime = createHermesRuntime({
    bin: fixture, socketPath: node.path,
    env: { ...process.env, HERMES_HOME: storage, HERMES_TEST_STATE: storage },
    retryMs: 20, scanMs: 60_000, idleMs: 60_000,
  })
  t.after(async () => {
    activeCase?.gateRelease?.resolve()
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)

  const checkpoints = ['session/list', 'initialize', 'session/load']
  for (let round = 0; round < 6; round++) {
    const checkpoint = checkpoints[round % checkpoints.length]
    const releaseBeforeCheck = nextRand() < 0.5
    const sessionId = `seeded-rollback-${round}`
    spawnedForCase.clear()
    activeCase = {
      sessionId,
      checkpoint,
      newDone: false,
      gateTriggered: false,
      gateReached: Promise.withResolvers(),
      gateRelease: Promise.withResolvers(),
    }

    const starting = node.peer.call('session.start', { cwd, session_id: sessionId, prompt: `round ${round}` })
    await activeCase.gateReached.promise
    await until(
      `round ${round} published`,
      () => node.last('runtime.sessions')?.sessions?.some((row) => row.session_id === sessionId),
    )

    const interrupting = node.peer.call('session.interrupt', { session_id: sessionId })
    if (releaseBeforeCheck) activeCase.gateRelease.resolve()
    await assert.rejects(starting, { code: 'not_delivered' })
    await interrupting
    if (!releaseBeforeCheck) activeCase.gateRelease.resolve()

    await new Promise((resolve) => setTimeout(resolve, 120))
    await until(
      `round ${round} cleared from runtime.sessions`,
      () => !node.last('runtime.sessions')?.sessions?.some((row) => row.session_id === sessionId),
      1_500,
    )
    await until(
      `round ${round} workers closed`,
      () => [...spawnedForCase].every((w) => w.closed),
      1_500,
    )
    assert.ok(!node.last('runtime.session_pids')?.pids?.[sessionId], `round ${round}: stale PID leaked`)
    activeCase = null
  }
})
