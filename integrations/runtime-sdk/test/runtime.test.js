import { test } from 'node:test'
import assert from 'node:assert/strict'
import { randomBytes } from 'node:crypto'
import { EventEmitter } from 'node:events'
import { mkdtempSync, rmSync } from 'node:fs'
import { createConnection } from 'node:net'
import { join } from 'node:path'
import { createRuntime, interactionId, light, PAGE_TEXT, Peer, RpcError } from '../index.js'
import { socketDir } from '../lib/identity.js'
import { startFakeNode, until } from '../testing/fake-node.js'
import { createEchoRuntime } from '../examples/echo-runtime.mjs'

const minimal = (extra = {}) => ({ listSessions: async () => [{ session_id: 's1', status: 'idle' }], items: async () => ({ items: [], to_seq: 0 }), ...extra })
const dialHint = process.platform === 'win32'
  ? `; endpoint file: ${join(socketDir(), 'runtime.pipe')}; start the node as this user, or override with --socket / PERSONA_RUNTIME_SOCKET`
  : ''

function tempEndpoint(t) {
  if (process.platform === 'win32') {
    return { path: String.raw`\\.\pipe\jrt-${randomBytes(6).toString('hex')}`, unlink() {} }
  }
  const dir = mkdtempSync('/tmp/jrt-') // unix socket paths are short on macOS: not under $TMPDIR
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const path = join(dir, 'runtime.sock')
  return { path, unlink: () => rmSync(path, { force: true }) }
}

for (const first of ['sync', 'async']) {
  test(`dial failures share a minute of rate limiting when the first is ${first}`, { timeout: 3000 }, async (t) => {
    const node = await startFakeNode(t)
    const hello = Promise.withResolvers()
    const logs = []
    const syncError = Object.assign(new Error('dial threw'), { errno: -22 })
    const asyncError = Object.assign(new Error('dial refused'), { code: 'ECONNREFUSED', errno: -111 })
    const syncLog = `persona: dial ${node.path} failed: -22${dialHint}`
    const asyncLog = `persona: dial ${node.path} failed: ECONNREFUSED, -111${dialHint}`
    let elapsed = 0
    let outcome = first
    let attempts = 0
    t.mock.method(performance, 'now', () => elapsed)
    t.mock.timers.enable({ apis: ['setTimeout'] })
    const rt = createRuntime(minimal(), {
      runtime: 'toy', socketPath: node.path, retryMs: 1, refreshMs: 0, log: (m) => logs.push(m), onHello: hello.resolve,
      connect(path) {
        attempts++
        assert.equal(path, node.path)
        if (outcome === 'ready') return createConnection(path)
        if (outcome === 'sync') throw syncError
        const socket = new EventEmitter()
        queueMicrotask(() => {
          socket.emit('error', asyncError)
          socket.emit('close')
        })
        return socket
      },
    })
    t.after(() => rt.stop())

    const firstLog = first === 'sync' ? syncLog : asyncLog
    const secondLog = first === 'sync' ? asyncLog : syncLog
    await rt.start()
    assert.deepEqual(logs, [firstLog], 'first failure at 0s')

    elapsed = 59_000
    outcome = first === 'sync' ? 'async' : 'sync'
    t.mock.timers.runAll()
    await Promise.resolve()
    assert.equal(attempts, 2)
    assert.deepEqual(logs, [firstLog], 'different failure at 59s is still rate limited')

    elapsed = 60_000
    t.mock.timers.runAll()
    await Promise.resolve()
    assert.equal(attempts, 3)
    assert.deepEqual(logs, [firstLog, secondLog], 'retry at 60s logs exactly once')

    outcome = 'ready'
    t.mock.timers.runAll()
    await hello.promise
    assert.equal(rt.connected, true)
    assert.deepEqual(logs, [firstLog, secondLog, 'persona: connected to the node'])
    rt.stop()
    outcome = 'async'
    await rt.start()
    assert.deepEqual(logs, [firstLog, secondLog, 'persona: connected to the node', asyncLog],
      'a successful hello makes a new failure immediately visible')
  })
}

test('dial diagnostics use the configured pipe name and are independent for each runtime instance', async (t) => {
  const pipe = String.raw`\\.\pipe\persona-test-runtime`
  const logs = []
  t.mock.method(performance, 'now', () => 0)
  for (const instance of ['one', 'two']) {
    const rt = createRuntime(minimal(), {
      runtime: 'toy', instance, socketPath: pipe, refreshMs: 0, log: (m) => logs.push(m),
      connect(path) {
        assert.equal(path, pipe)
        throw Object.assign(new Error('pipe not found'), { code: 'ENOENT' })
      },
    })
    t.after(() => rt.stop())
    await rt.start()
    rt.stop()
  }
  assert.deepEqual(logs, Array(2).fill(`persona: dial ${pipe} failed: ENOENT${dialHint}`))
})

test('hello names the runtime and declares only the caps whose driver methods exist', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ send: async () => {} }), { runtime: 'toy', name: 'Toy', agent: 'claude', launcher: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.equal(n.hello.runtime, 'toy')
  assert.equal(n.hello.name, 'Toy')
  assert.equal(n.hello.agent, 'claude')
  assert.deepEqual(n.hello.caps, { start: false, send: true, interrupt: false, rename: false, close: false, assistant: false,
    queue_edit: false, queue_send_now: false, check_idle: true })
  assert.equal(n.hello.launcher, undefined, 'no launcher without start')
  await until('list', () => n.last('runtime.sessions'))
  await n.peer.call('session.send', { session_id: 's1', text: 'x' })
  await assert.rejects(n.peer.call('session.interrupt', { session_id: 's1' }), /unsupported/)
  for (const method of ['session.queue.edit', 'session.queue.send_now']) {
    await assert.rejects(n.peer.call(method, { session_id: 's1' }), { code: 'unsupported' })
  }
  await assert.rejects(n.peer.call('session.fork', { session_id: 's1' }), (error) => error.code === 'unsupported')
  assert.throws(() => createRuntime(minimal(), {}), /runtime id/)
})

test('queue capabilities forward edits and steering, and publish both changes', async (t) => {
  const node = await startFakeNode(t)
  const session_id = 's1'
  let queued = ['first', 'second']
  const rt = createRuntime(minimal({
    listSessions: async () => [{ session_id, status: 'working', queued }],
    editQueue: async (params) => {
      assert.deepEqual(params, { session_id, keep: [1] })
      const queue = queued
      queued = params.keep.map((index) => queue[index])
      return { queue }
    },
    sendNow: async (params) => {
      assert.deepEqual(params, { session_id })
      queued = []
    },
  }), { runtime: 'toy', socketPath: node.path, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  await rt.start()
  await until('initial queue published', () => node.last('runtime.sessions')?.sessions[0]?.queued?.length === 2)
  assert.equal(node.hello.caps.queue_edit, true)
  assert.equal(node.hello.caps.queue_send_now, true)
  assert.deepEqual(await node.peer.call('session.queue.edit', { session_id, keep: [1] }), { queue: ['first', 'second'] })
  await until('edit published', () => node.last('runtime.sessions').sessions[0].queued?.length === 1)
  assert.deepEqual(await node.peer.call('session.queue.send_now', { session_id }), { sent: true })
  await until('send-now published', () => node.last('runtime.sessions').sessions[0].queued?.length === 0)
})

test('session.send deduplicates retries by independent once_id and preserves queued receipt', async (t) => {
  const node = await startFakeNode(t)
  const received = []
  const rt = createRuntime(minimal({
    send: async (params) => {
      received.push(params)
      return params.once_id ? { queued: true, queued_durable: true } : { queued: true }
    },
  }), { runtime: 'toy', socketPath: node.path, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  await rt.start()
  await node.ready

  const first = await node.peer.call('session.send', { session_id: 's1', text: 'digest', once_id: 'relay-x' })
  const retry = await node.peer.call('session.send', { session_id: 's1', text: 'digest', once_id: 'relay-x' })
  assert.deepEqual(first, { ok: true, queued: true, queued_durable: true })
  assert.deepEqual(retry, { ok: true, queued: true, queued_durable: true })
  assert.equal(received.length, 1)
  assert.equal(received[0].once_id, 'relay-x')
  assert.equal(received[0].client_msg_id, undefined)

  // A client_msg_id with the same raw string uses a separate namespace from once_id.
  const owner = await node.peer.call('session.send', { session_id: 's1', text: 'owner', client_msg_id: 'relay-x' })
  assert.deepEqual(owner, { ok: true, queued: true })
  assert.equal(received.length, 2)

  // A client can supply a string that looks exactly like the internal relay cache key.
  const collision = { session_id: 's1', text: 'another input', client_msg_id: 'once:relay-x' }
  for (let attempt = 0; attempt < 2; attempt++) {
    assert.deepEqual(await node.peer.call('session.send', collision), owner)
  }
  assert.equal(received.length, 3)
  assert.equal(received[2].text, collision.text)
})

test('fork advertises native support and returns the driver response', async (t) => {
  const node = await startFakeNode(t)
  const params = { session_id: 's1', at_item_id: '12#0' }
  const rt = createRuntime(minimal({ fork: async (input) => {
    assert.deepEqual(input, params)
    return { session_id: 's2' }
  } }), { runtime: 'toy', socketPath: node.path })
  t.after(() => rt.stop())
  rt.start()
  await node.ready
  assert.equal(node.hello.caps.fork, true)
  assert.deepEqual(await node.peer.call('session.fork', params), { session_id: 's2' })
})

test('assistant worker PID snapshots report updates and replay only live workers after reconnect', async (t) => {
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const rt = createRuntime(minimal({ start: async () => ({}), send: async () => {} }), {
    runtime: 'toy', assistant: true, socketPath: node.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => rt.stop())
  assert.equal(rt.assistantPid('s1', 110), false)
  assert.throws(() => rt.assistantPid('s1', -1), TypeError)
  await rt.start()
  await until('first PID report', () => node.last('runtime.assistant_pids')?.pids.s1 === 110)
  rt.assistantPid('s2', 220)
  rt.assistantPid('s1', 0)
  await until('s1 removed', () => node.last('runtime.assistant_pids')?.pids.s2 === 220 && !node.last('runtime.assistant_pids').pids.s1)
  const peer = node.peer
  const reports = node.all('runtime.assistant_pids').length
  peer.close()
  await until('replayed on new connection', () => node.peer !== peer && node.all('runtime.assistant_pids').length > reports)
  assert.deepEqual(node.last('runtime.assistant_pids'), { pids: { s2: 220 } })
  rt.assistantPid('s2', 0)
  await until('empty snapshot', () => Object.keys(node.last('runtime.assistant_pids').pids).length === 0)
})

test('assistantPid reports write_sandboxed and write_profiles snapshot when assistantWriteBoundary is enabled', async (t) => {
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const rt = createRuntime(minimal({ start: async () => ({}), send: async () => {} }), { runtime: 'toy', assistant: true, assistantEnvironment: true, assistantWriteBoundary: true, socketPath: node.path, refreshMs: 0 })
  t.after(() => rt.stop())
  await rt.start()
  rt.assistantPid('s1', 110, { writeSandboxed: true, writeProfile: 'prof-1' })
  await until('sandboxed worker', () => node.last('runtime.assistant_pids')?.write_profiles?.s1 === 'prof-1')
  assert.deepEqual(node.last('runtime.assistant_pids'), { pids: { s1: 110 }, write_sandboxed: { s1: true }, write_profiles: { s1: 'prof-1' } })
  rt.assistantPid('s1', 110, { writeSandboxed: true, writeProfile: 'prof-2' })
  await until('updated profile', () => node.last('runtime.assistant_pids')?.write_profiles?.s1 === 'prof-2')
  assert.deepEqual(node.last('runtime.assistant_pids'), { pids: { s1: 110 }, write_sandboxed: { s1: true }, write_profiles: { s1: 'prof-2' } })
  rt.assistantPid('s1', 110, { writeSandboxed: false })
  await until('unsandboxed clears', () => node.last('runtime.assistant_pids')?.write_sandboxed?.s1 === undefined && node.last('runtime.assistant_pids')?.write_profiles?.s1 === undefined)
  rt.assistantPid('s1', 0)
  await until('exit clears both', () => Object.keys(node.last('runtime.assistant_pids').pids).length === 0)
  assert.deepEqual(node.last('runtime.assistant_pids'), { pids: {}, write_sandboxed: {}, write_profiles: {} })
})

test('the last assistant worker exiting while the hub is down replays an empty snapshot when it returns', async (t) => {
  const node = await startFakeNode(t, { features: ['assistant_pids'] })
  const rt = createRuntime(minimal({ start: async () => ({}), send: async () => {} }), {
    runtime: 'toy', assistant: true, socketPath: node.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => rt.stop())
  await rt.start()
  await until('connected and listed', () => rt.hubConnected && node.last('runtime.sessions'))
  rt.assistantPid('s1', 110)
  await until('worker reported', () => node.last('runtime.assistant_pids')?.pids.s1 === 110)
  node.setHub(false)
  await until('hub gone', () => !rt.hubConnected)
  rt.assistantPid('s1', 0)
  await until('worker removed', () => Object.keys(node.last('runtime.assistant_pids').pids).length === 0)
  const reports = node.all('runtime.assistant_pids').length
  const peer = node.peer
  node.setHub(true)
  await until('snapshot replayed', () => node.all('runtime.assistant_pids').length > reports)
  assert.equal(node.peer, peer)
  assert.deepEqual(node.last('runtime.assistant_pids'), { pids: {} })
  node.setHub(false)
  await until('hub gone again', () => !rt.hubConnected)
  const beforeReconnect = node.all('runtime.assistant_pids').length
  peer.close()
  await until('next socket sends its empty snapshot', () => node.peer !== peer && node.all('runtime.assistant_pids').length > beforeReconnect)
  assert.deepEqual(node.last('runtime.assistant_pids'), { pids: {} })
})

for (const [assistant, features] of [[true, []], [false, ['assistant_pids']]]) {
  test(`assistant PID reports require both sides to opt in (assistant=${assistant})`, async (t) => {
    const node = await startFakeNode(t, { features })
    const rt = createRuntime(minimal({ start: async () => ({}), send: async () => {} }), {
      runtime: 'toy', assistant, socketPath: node.path, refreshMs: 0,
    })
    t.after(() => rt.stop())
    await rt.start()
    await until('runtime listed', () => node.last('runtime.sessions'))
    assert.equal(rt.assistantPid('s1', 110), false)
    await rt.pushNow()
    assert.equal(node.last('runtime.assistant_pids'), undefined)
  })
}

test('a list carries the transcripts the runtime names as its own though it does not list them', async (t) => {
  const n = await startFakeNode(t)
  let past = ['aaaaaaaa-0000-4000-8000-0000000000a1']
  let title
  const rt = createRuntime(minimal({
    listSessions: async () => [{ session_id: 's1', status: 'idle', ...(title ? { title } : {}) }],
    unlistedTranscripts: async () => past,
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('the list', () => n.last('runtime.sessions'))
  assert.deepEqual(n.last('runtime.sessions'), { sessions: [{ session_id: 's1', status: 'idle' }], unlisted_transcripts: past })
  past = []
  rt.sessionsChanged()
  await until('none any more: the list says so', () => n.all('runtime.sessions').length >= 2 && n.last('runtime.sessions').unlisted_transcripts?.length === 0)
  // It cannot say now (its archive is being read again): the field is left out, and the node keeps what it was told.
  past = undefined
  title = 'rechecking'
  rt.sessionsChanged()
  await until('listed again', () => n.all('runtime.sessions').length >= 3)
  assert.deepEqual(n.last('runtime.sessions').unlisted_transcripts, [], 'what it named last')
  // One that has never said sends the rows alone.
  const q = await startFakeNode(t)
  const unsure = createRuntime(minimal({ unlistedTranscripts: () => undefined }), { runtime: 'toy', socketPath: q.path, retryMs: 20 })
  t.after(() => unsure.stop())
  unsure.start()
  await until('its list', () => q.last('runtime.sessions'))
  assert.deepEqual(q.last('runtime.sessions'), { sessions: [{ session_id: 's1', status: 'idle' }] })
  // A runtime without the method sends the rows alone, as before.
  const m = await startFakeNode(t)
  const plain = createRuntime(minimal(), { runtime: 'toy', socketPath: m.path, retryMs: 20 })
  t.after(() => plain.stop())
  plain.start()
  await until('its list', () => m.last('runtime.sessions'))
  assert.deepEqual(m.last('runtime.sessions'), { sessions: [{ session_id: 's1', status: 'idle' }] })
})

test('a driver that cannot name its transcripts now still lists its sessions, with the ones it named last', async (t) => {
  const n = await startFakeNode(t)
  const past = ['aaaaaaaa-0000-4000-8000-0000000000a1']
  let fail = false
  let rev = 1
  const logs = []
  const unlistedTranscripts = () => {
    if (fail) throw new Error('boom')
    return [...past, '', 7] // only ids go out
  }
  const rt = createRuntime(minimal({
    listSessions: async () => [{ session_id: 's1', status: 'idle', rev }],
    unlistedTranscripts,
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0, log: (m) => logs.push(m) })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('the list', () => n.last('runtime.sessions'))
  assert.deepEqual(n.last('runtime.sessions').unlisted_transcripts, past)
  fail = true
  rev = 2
  rt.sessionsChanged()
  await until('listed again', () => n.all('runtime.sessions').length >= 2)
  assert.deepEqual(n.last('runtime.sessions'), { sessions: [{ session_id: 's1', status: 'idle', rev: 2 }], unlisted_transcripts: past })
  assert.ok(logs.some((l) => /unlisted transcripts: boom/.test(l)), 'and the log says why')
})

test('a card for a session new in the list waits for that list, however long the driver takes to name its transcripts', async (t) => {
  const n = await startFakeNode(t, { strict: true })
  n.resolve = () => ({ allow: true })
  let rows = [{ session_id: 's1', status: 'idle' }]
  let naming = 0
  let named = () => {}
  const unlistedTranscripts = async () => {
    if (++naming > 1) await new Promise((r) => { named = r }) // the second list on: as slow as the test says
    return []
  }
  const rt = createRuntime(minimal({ listSessions: async () => rows, unlistedTranscripts }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('the first list', () => n.last('runtime.sessions'))
  rows = [...rows, { session_id: 'new', status: 'working' }]
  rt.sessionsChanged()
  await until('the driver asked for its transcripts', () => naming === 2)
  // The list with the new session is read but not sent yet: its card must not be sent now (the node refuses a card for
  // a session it has not been told of).
  const asking = rt.ask({ id: 'toy-new', kind: 'permission', session_id: 'new', tool_name: 'Bash', tool_input: {} })
  await new Promise((r) => setTimeout(r, 30))
  assert.equal(n.asked.length + n.refused.length, 0, 'held until the list is out')
  const release = setInterval(() => named(), 5) // every list from here on
  t.after(() => clearInterval(release))
  assert.deepEqual(await asking, { allow: true })
  assert.equal(n.refused.length, 0)
})

test('appended content goes out as continuous batches, and a gap says where it starts', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ cursor: async () => 10 }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  rt.append('s1', { items: [{ id: 'x' }], fromSeq: 9, toSeq: 10 }) // not watched: nothing is pushed
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  for (const seq of [11, 12]) rt.append('s1', { items: [{ id: `i${seq}`, seq }], fromSeq: seq - 1, toSeq: seq, history: 'h' })
  rt.append('s1', { items: [], fromSeq: 12, toSeq: 13, history: 'h' }) // a step the chat does not show still moves the seq
  await until('first batch', () => n.all('session.items').length === 1)
  assert.deepEqual(n.all('session.items')[0], { session_id: 's1', items: [{ id: 'i11', seq: 11 }, { id: 'i12', seq: 12 }], from_seq: 10, to_seq: 13, history: 'h' })
  rt.append('s1', { items: [{ id: 'i20', seq: 20 }], fromSeq: 19, toSeq: 20, history: 'h' })
  await until('gap batch', () => n.all('session.items').length === 2)
  assert.equal(n.all('session.items')[1].from_seq, 19)
})

test('content rewritten under another history goes out even where its seq did not grow, and goes on from there', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ items: async () => ({ items: [], history: 'h1', to_seq: 10 }) }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  rt.append('s1', { items: [], toSeq: 10, history: 'h2' }) // another branch of as many entries
  await until('the same seq, another history', () => n.all('session.items').length === 1)
  assert.deepEqual(n.all('session.items')[0], { session_id: 's1', items: [], to_seq: 10, history: 'h2' })
  rt.append('s1', { items: [], toSeq: 4, history: 'h3' }) // a rewind: a shorter one
  await until('a lower seq, another history', () => n.all('session.items').length === 2)
  assert.deepEqual(n.all('session.items')[1], { session_id: 's1', items: [], to_seq: 4, history: 'h3' })
  rt.append('s1', { items: [{ id: 'i5', seq: 5 }], fromSeq: 4, toSeq: 5, history: 'h3' }) // below the old 10, still new
  await until('goes on from the rewrite', () => n.all('session.items').length === 3)
  assert.deepEqual(n.all('session.items')[2], { session_id: 's1', items: [{ id: 'i5', seq: 5 }], from_seq: 4, to_seq: 5, history: 'h3' })
  rt.append('s1', { items: [], fromSeq: 4, toSeq: 5, history: 'h3' }) // the same again: already pushed
  await new Promise((r) => setTimeout(r, 100))
  assert.equal(n.all('session.items').length, 3)
})

test('a wake batch reaches a watcher before the first live text of the new exchange', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ items: async () => ({ items: [], history: 'h', to_seq: 0 }) }), { runtime: 'toy', socketPath: n.path })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  rt.append('s1', { items: [{ id: 'reply#0', seq: 1, kind: 'text' }], fromSeq: 0, toSeq: 1, history: 'h' })
  rt.append('s1', { items: [{ id: 'reply#-1', seq: 2, kind: 'notice', wake: true }], fromSeq: 1, toSeq: 2, history: 'h' })
  rt.stream('s1', 'Checking again.')
  await until('new exchange starts streaming', () => n.last('session.delta')?.text === 'Checking again.')
  const events = n.events.filter(entry => entry.event === 'session.items' || entry.event === 'session.delta')
  assert.deepEqual(events.map(entry => entry.event), ['session.items', 'session.delta'])
  assert.deepEqual(events[0].params.items.map(item => item.id), ['reply#0', 'reply#-1'])
})

test('live text waits for held catch-up wake batches and flushes pending items before sending delta', async (t) => {
  const n = await startFakeNode(t)
  let releaseCatchup
  let inCatchup = false
  const catchup = new Promise((resolve) => { releaseCatchup = resolve })
  const rt = createRuntime(minimal({
    items: async () => {
      inCatchup = true
      await catchup
      return { items: [{ id: 'reply#0', seq: 1, kind: 'text' }], history: 'h', to_seq: 1 }
    },
  }), { runtime: 'toy', socketPath: n.path })
  t.after(() => { releaseCatchup?.(); rt.stop() })
  rt.start()
  await n.ready
  const watching = n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  await until('driver is catching up', () => inCatchup)
  rt.append('s1', { items: [{ id: 'reply#-1', seq: 2, kind: 'notice', wake: true }], fromSeq: 1, toSeq: 2, history: 'h' })
  rt.stream('s1', 'Resumed progress.')
  await new Promise((r) => setTimeout(r, 40))
  assert.equal(n.all('session.delta').length, 0, 'delta must not overtake held wake items during catch-up')
  releaseCatchup()
  await watching
  await until('resumed progress streams after wake', () => n.last('session.delta')?.text === 'Resumed progress.')
  const events = n.events.filter((entry) => entry.event === 'session.items' || entry.event === 'session.delta')
  assert.deepEqual(events.map((entry) => entry.event), ['session.items', 'session.delta'])
  assert.equal(events[0].params.items.some((item) => item.wake === true), true)

  // A buffered non-wake batch must also flush before a following live delta.
  const before = n.events.length
  rt.append('s1', { items: [{ id: 'step#0', seq: 3, kind: 'thinking', text: 'Working' }], fromSeq: 2, toSeq: 3, history: 'h' })
  rt.stream('s1', 'Next line.')
  await until('next delta arrives after buffered item', () => n.last('session.delta')?.text === 'Next line.')
  const tail = n.events.slice(before).filter((entry) => entry.event === 'session.items' || entry.event === 'session.delta')
  assert.deepEqual(tail.map((entry) => entry.event), ['session.items', 'session.delta'])
  assert.deepEqual(tail[0].params.items.map((item) => item.id), ['step#0'])
})

test('in-place item updates under the same history go out without advancing seq and coalesce by id', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ items: async () => ({ items: [], history: 'h1', to_seq: 5 }) }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  // Two rapid in-place updates within the append window coalesce into the latest copy of that item id.
  rt.append('s1', { items: [{ id: '5#0', seq: 5, kind: 'thinking', text: 'Step 1' }], fromSeq: 5, toSeq: 5, history: 'h1', update: true })
  rt.append('s1', { items: [{ id: '5#0', seq: 5, kind: 'thinking', text: 'Step 1 + 2' }], fromSeq: 5, toSeq: 5, history: 'h1', update: true })
  await until('coalesced in-place update pushed', () => n.all('session.items').length === 1)
  assert.deepEqual(n.all('session.items')[0], {
    session_id: 's1',
    items: [{ id: '5#0', seq: 5, kind: 'thinking', text: 'Step 1 + 2' }],
    from_seq: 5,
    to_seq: 5,
    history: 'h1',
    update: true,
  })
  // Without update: true, a same-seq append is still ignored as already pushed.
  rt.append('s1', { items: [{ id: '5#0', seq: 5, kind: 'thinking', text: 'ignored' }], fromSeq: 5, toSeq: 5, history: 'h1' })
  await new Promise((r) => setTimeout(r, 120))
  assert.equal(n.all('session.items').length, 1)
  // A follow-up in-place update after flush still goes out under the same history and seq.
  rt.append('s1', { items: [{ id: '5#0', seq: 5, kind: 'thinking', text: 'Step 1 + 2 + 3' }], fromSeq: 5, toSeq: 5, history: 'h1', update: true })
  await until('second in-place update pushed', () => n.all('session.items').length === 2)
  assert.deepEqual(n.all('session.items')[1], {
    session_id: 's1',
    items: [{ id: '5#0', seq: 5, kind: 'thinking', text: 'Step 1 + 2 + 3' }],
    from_seq: 5,
    to_seq: 5,
    history: 'h1',
    update: true,
  })
})

test('mixed append batches preserve update in either order without leaking to later batches', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ cursor: async () => ({ history: 'h', to_seq: 5 }) }), { runtime: 'toy', socketPath: n.path })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1' })
  for (const updateFirst of [true, false]) {
    const from = updateFirst ? 5 : 6
    const append = { items: [{ id: `i${from + 1}`, seq: from + 1 }], fromSeq: from, toSeq: from + 1, history: 'h' }
    const update = { items: [{ id: `i${from}`, seq: from, text: 'revised' }], toSeq: from, history: 'h', update: true }
    for (const a of updateFirst ? [update, append] : [append, update]) rt.append('s1', a)
    await until('mixed batch', () => n.all('session.items').length === (updateFirst ? 1 : 2))
    assert.equal(n.last('session.items').update, true)
    assert.equal(n.last('session.items').items.length, 2)
  }
  rt.append('s1', { items: [], fromSeq: 7, toSeq: 8, history: 'h' })
  await until('plain batch', () => n.all('session.items').length === 3)
  assert.equal(n.last('session.items').update, undefined)
})

test('watch catch-up signals a rewind without claiming its missing items are complete', async (t) => {
  const { page } = await import('../index.js')
  for (const toSeq of [5, 0]) {
    await t.test(`cursor ${toSeq}`, async (t) => {
      const n = await startFakeNode(t)
      const all = Array.from({ length: toSeq }, (_, i) => ({ id: `i${i + 1}`, seq: i + 1, role: 'user', kind: 'text', text: `message ${i + 1}` }))
      const requests = []
      const rt = createRuntime(minimal({ cursor: async () => toSeq, items: async (params) => {
        requests.push(params)
        return page(all, params, { history: 'rewritten', toSeq })
      } }), { runtime: 'toy', socketPath: n.path })
      t.after(() => rt.stop())
      rt.start()
      await n.ready
      await n.peer.call('session.watch', { session_id: 's1', since_seq: 20 })
      assert.equal(n.all('session.items').length, 1)
      const batch = n.last('session.items')
      assert.equal(batch.history, 'rewritten')
      assert.equal(batch.to_seq, toSeq)
      assert.equal(batch.from_seq, 20, 'a continuing batch from another history must trigger reload')
      assert.deepEqual(batch.items, [])
      assert.deepEqual(requests, [{ session_id: 's1', after_seq: 20 }], 'the catch-up response carries the real cursor')
      const reloaded = await n.peer.call('session.items', { session_id: 's1', limit: 80 })
      assert.deepEqual(reloaded.items, all, 'reload recovers every rewound message')
      rt.append('s1', { items: [{ id: 'next', seq: toSeq + 1 }], fromSeq: toSeq, toSeq: toSeq + 1, history: 'rewritten' })
      await until('content after rewind', () => n.all('session.items').length === 2)
      assert.equal(n.last('session.items').to_seq, toSeq + 1)
    })
  }
})

test('an idle watch reads one catch-up page without pushing an empty batch', async (t) => {
  const { page } = await import('../index.js')
  const n = await startFakeNode(t)
  const requests = []
  const rt = createRuntime(minimal({ items: async (params) => {
    requests.push(params)
    return page([{ id: 'last', seq: 20 }], params, { history: 'current', toSeq: 20 })
  } }), { runtime: 'toy', socketPath: n.path })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 20 })
  assert.deepEqual(requests, [{ session_id: 's1', after_seq: 20 }])
  assert.deepEqual(n.all('session.items'), [])
})

test('rewatching a known history reports a same-length rewrite', async (t) => {
  const { page } = await import('../index.js')
  const n = await startFakeNode(t)
  let history = 'old'
  const rt = createRuntime(minimal({ items: async (params) => page([{ id: 'last', seq: 20 }], params, { history, toSeq: 20 }) }), { runtime: 'toy', socketPath: n.path })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  history = 'rewritten'
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 20 })
  assert.equal(n.all('session.items').length, 1)
  assert.equal(n.last('session.items').history, history)
  assert.equal(n.last('session.items').from_seq, 20)
  assert.equal(n.last('session.items').to_seq, 20)
})

test('watch history detects same-length rewrites after unwatch or reconnect', async (t) => {
  const { page } = await import('../index.js')
  for (const reconnect of [false, true]) {
    await t.test(reconnect ? 'reconnect' : 'unwatch', async (t) => {
      const n = await startFakeNode(t)
      let history = 'old'
      let reads = 0
      const rt = createRuntime(minimal({ items: async (params) => {
        reads++
        return page([{ id: 'last', seq: 20 }], params, { history, toSeq: 20 })
      } }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
      t.after(() => rt.stop())
      rt.start()
      await n.ready
      await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
      if (reconnect) {
        const oldPeer = n.peer
        oldPeer.close()
        await until('runtime reconnects', () => n.peer !== oldPeer && n.hellos === 2)
      } else {
        await n.peer.call('session.unwatch', { session_id: 's1' })
      }
      reads = 0
      await n.peer.call('session.watch', { session_id: 's1', since_seq: 20, history: 'old' })
      assert.equal(reads, 1)
      assert.deepEqual(n.all('session.items'), [], 'known unchanged history stays quiet')
      await n.peer.call('session.unwatch', { session_id: 's1' })
      history = 'rewritten'
      await n.peer.call('session.watch', { session_id: 's1', since_seq: 20, history: 'old' })
      assert.equal(n.all('session.items').length, 1, 'the supplied history survives a lost watch')
      assert.deepEqual(n.last('session.items'), { session_id: 's1', items: [], history, from_seq: 20, to_seq: 20 })
    })
  }
})

test('an explicit zero start resets append watermarks without a new history', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ cursor: async () => ({ history: 'h', to_seq: 20 }) }), { runtime: 'toy', socketPath: n.path })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1' })
  rt.append('s1', { items: Array.from({ length: 5 }, (_, i) => ({ id: `i${i + 1}`, seq: i + 1 })), fromSeq: 0, toSeq: 5, history: 'h' })
  await until('explicit reset', () => n.all('session.items').length === 1)
  assert.equal(n.last('session.items').to_seq, 5)
  rt.append('s1', { items: [{ id: 'next', seq: 6 }], fromSeq: 5, toSeq: 6, history: 'h' })
  await until('content after reset', () => n.all('session.items').length === 2)
  assert.equal(n.last('session.items').to_seq, 6)
})

test('a capped watch catch-up says there is more after its last batch', async (t) => {
  const n = await startFakeNode(t)
  const { page } = await import('../index.js')
  const all = Array.from({ length: 4500 }, (_, i) => ({ id: `${i + 2}#0`, seq: i + 2, role: 'assistant', kind: 'text', text: `item ${i + 2}` }))
  let calls = 0
  const rt = createRuntime(minimal({
    items: async (params) => {
      calls++
      return page(all, params, { history: 'h', toSeq: 4501 })
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 1 })
  const batches = n.all('session.items')
  assert.equal(calls, 8, 'the existing catch-up cap stays at eight pages')
  assert.equal(batches.length, 8)
  assert.equal(batches.at(-1).to_seq, 4001)
  assert.equal(batches.at(-1).more_after, true, 'the client must fetch the 500 items still missing')
  assert.ok(batches.slice(0, -1).every((b) => b.more_after === undefined), 'only the capped batch needs client recovery')
})

test('watch catch-up separates internal batch continuation from client more_after and forwards commit watermark', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({
    items: async (params) => {
      if (params.after_seq === 1) {
        return {
          items: [{ id: 'i2#0', seq: 2, role: 'assistant', kind: 'text', text: 'two' }],
          history: 'h', from_seq: 1, to_seq: 2, more_after: true, committed_to_seq: 2,
        }
      }
      return {
        items: [{ id: 'i3#0', seq: 3, role: 'assistant', kind: 'text', text: 'three' }],
        history: 'h', from_seq: 2, to_seq: 3, more_after: false, committed_to_seq: 3,
      }
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 1 })
  await until('two catch-up batches', () => n.all('session.items').length === 2)
  const [first, second] = n.all('session.items')
  // Internal continuation is truthfully reported on every page that has a next page.
  assert.equal(first.batch_more, true, 'the hub cache must know another catch-up page follows')
  assert.equal(first.more_after, undefined, 'intermediate pages must not ask clients to page again')
  assert.equal(first.committed_to_seq, 2, 'the commit watermark must reach the hub')
  // The terminal page proves the end: no continuation hint and no client recovery flag.
  assert.equal(second.batch_more, undefined)
  assert.equal(second.more_after, undefined)
  assert.equal(second.committed_to_seq, 3)
})

test('content committed while a watch catches up is held, then sent once without repeats', async (t) => {
  const n = await startFakeNode(t)
  let release
  const gate = new Promise((r) => { release = r })
  const rt = createRuntime(minimal({
    items: async (p) => {
      await gate
      return { items: [{ id: 'c', seq: 3 }], history: 'h', from_seq: p.after_seq, to_seq: 3 }
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  const watching = n.peer.call('session.watch', { session_id: 's1', since_seq: 2 })
  await until('watching', () => rt.watching('s1'))
  rt.append('s1', { items: [{ id: 'c', seq: 3 }], fromSeq: 2, toSeq: 3, history: 'h' }) // also in the catch-up page
  rt.append('s1', { items: [{ id: 'd', seq: 4 }], fromSeq: 3, toSeq: 4, history: 'h' })
  release()
  await watching
  await until('two batches', () => n.all('session.items').length === 2)
  const [catchUp, live] = n.all('session.items')
  assert.deepEqual([catchUp.from_seq, catchUp.to_seq, live.from_seq, live.to_seq], [2, 3, 3, 4])
  assert.deepEqual(live.items.map((i) => i.id), ['d'])
})

test('a rewatch preserves a committed reply waiting in the append batch', async (t) => {
  const n = await startFakeNode(t)
  const id = 'active-segment'
  const reply = { id: 'reply', seq: 2, role: 'assistant', kind: 'text', text: 'The report is ready.' }
  let saved = [{ id: 'input', seq: 1 }]
  const rt = createRuntime(minimal({
    cursor: () => ({ to_seq: saved.at(-1).seq, history: 'segment-history' }),
    items: () => ({ items: saved, to_seq: saved.at(-1).seq, history: 'segment-history' }),
  }), { runtime: 'toy', socketPath: n.path })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: id })

  // The first chunk is eligible immediately, before the throttle window.
  t.mock.timers.enable({ apis: ['setTimeout'] })
  rt.stream(id, 'The report')
  t.mock.timers.tick(0)
  await n.peer.call('session.items', { session_id: id })
  assert.equal(n.last('session.delta')?.text, 'The report')

  // Leave the timer paused so the next watch reaches the runtime before the batch flush.
  const before = n.events.length
  saved = [...saved, reply]
  assert.equal(rt.append(id, { items: [reply], fromSeq: 1, toSeq: 2, history: 'segment-history' }), true)
  await n.peer.call('session.watch', { session_id: id })
  rt.streamEnd(id)
  t.mock.timers.runAll()
  await n.peer.call('session.items', { session_id: id })

  const frames = n.events.slice(before).filter(({ params }) => params.session_id === id)
  assert.deepEqual(frames.map(({ event, params }) => [event, params.items ?? params.text]), [
    ['session.items', [reply]],
    ['session.delta', ''],
  ])
})

for (const since of [0, 1]) test(`a stream clear follows the committed text held during watch catch-up (${since})`, async (t) => {
  const n = await startFakeNode(t)
  const id = 'active-segment'
  const entered = Promise.withResolvers()
  const release = Promise.withResolvers()
  let initial = true
  const read = async () => {
    entered.resolve()
    return release.promise
  }
  const rt = createRuntime(minimal({
    cursor: () => {
      if (!initial) return read()
      initial = false
      return { to_seq: 1, history: 'segment-history' }
    },
    items: read,
  }), { runtime: 'toy', socketPath: n.path })
  t.after(() => {
    release.resolve({ items: [], to_seq: 1, history: 'segment-history' })
    rt.stop()
  })
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: id })
  rt.stream(id, 'Checking')
  await until('first live text', () => n.last('session.delta')?.text === 'Checking')

  const before = n.events.length
  const watch = n.peer.call('session.watch', { session_id: id, since_seq: since })
  await entered.promise
  const items = [
    { id: 'note', seq: 2, role: 'assistant', kind: 'text', text: 'Checking the report.' },
    { id: 'tool', seq: 3, role: 'assistant', kind: 'tool_use', tool_name: 'Read' },
  ]
  rt.stream(id, items[0].text)
  assert.equal(rt.append(id, { items, fromSeq: 1, toSeq: 3, history: 'segment-history' }), true)
  rt.streamEnd(id)
  // A cursor-only watch saw the new tip but sent no transcript items about it.
  release.resolve({ items: [], from_seq: 1, to_seq: since === 0 ? 3 : 1, history: 'segment-history' })
  await watch
  await until('the stream ended', () => n.last('session.delta')?.text === '')
  if (since > 0) await until('the held items were sent', () => n.last('session.items')?.to_seq === 3)
  const frames = n.events.slice(before).filter(({ params }) => params.session_id === id)
  assert.deepEqual(frames.map(({ event, params }) => [event, params.items ?? params.text]), [
    ['session.items', items],
    ['session.delta', ''],
  ])
})

test('asking the phone marks the session as needing you, and a withdrawn ask takes the card off', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ hasLocalClient: () => false }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))
  assert.equal(rt.phoneFirst('s1'), true, 'no local UI open: the phone first')
  assert.equal(rt.phoneFirst('unlisted'), false)
  let answer
  n.resolve = () => new Promise((r) => { answer = r })
  const id = interactionId('toy', 's1', 'permission', 'call-1')
  const asking = rt.ask({ id, kind: 'permission', session_id: 's1', tool_name: 'Bash' })
  await until('blocked', () => n.last('runtime.sessions')?.sessions[0].status === 'blocked')
  answer({ allow: true })
  assert.deepEqual(await asking, { allow: true })
  await until('back to idle', () => n.last('runtime.sessions')?.sessions[0].status === 'idle')

  n.resolve = () => new Promise(() => {}) // never answered
  const ac = new AbortController()
  const withdrawn = rt.ask({ id: 'toy-2', kind: 'question', session_id: 's1' }, { signal: ac.signal })
  await until('asked', () => n.asked.length === 2)
  ac.abort(new Error('gone'))
  await assert.rejects(withdrawn, /gone/)
  await until('cancelled', () => n.last('interaction.cancel')?.id === 'toy-2')
  assert.equal(interactionId('toy', 's1', 'permission', 'call-1'), id, 'stable ids')
})

for (const loss of ['hub', 'node']) {
  test(`an aborted ask withdraws its card after ${loss} recovery`, async (t) => {
    const n = await startFakeNode(t)
    const rt = createRuntime(minimal(), { runtime: `toy-cancel-${loss}`, socketPath: n.path, retryMs: loss === 'node' ? 200 : 20, pushDelayMs: 5, resumeWaitMs: 5000 })
    t.after(() => rt.stop())
    rt.start()
    await n.ready
    await until('listed', () => n.last('runtime.sessions'))
    n.resolve = () => new Promise(() => {})
    const ac = new AbortController()
    const asking = rt.ask({ id: `cancel-after-${loss}`, kind: 'question', session_id: 's1' }, { signal: ac.signal })
    await until('asked', () => n.asked.length === 1)
    if (loss === 'hub') {
      n.setHub(false)
      await until('hub lost', () => !rt.hubConnected)
    } else {
      n.peer.close(new Error('node restarted'))
      await until('node lost', () => !rt.connected)
    }
    ac.abort(new Error('answered elsewhere'))
    await assert.rejects(asking, /answered elsewhere/)
    assert.equal(n.all('interaction.cancel').length, 0, 'the cancel waits for a connected hub')
    if (loss === 'hub') n.setHub(true)
    await until('cancel delivered after recovery', () => n.last('interaction.cancel')?.id === `cancel-after-${loss}`)
    assert.equal(n.asked.length, 1, 'the aborted ask is not resumed')
  })
}

test('an aborted ask retains its cancel when the peer has just closed', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy-cancel-closing', socketPath: n.path, retryMs: 200, pushDelayMs: 5, resumeWaitMs: 5000 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))
  n.resolve = () => new Promise(() => {})
  const ac = new AbortController()
  const asking = rt.ask({ id: 'cancel-while-closing', kind: 'question', session_id: 's1' }, { signal: ac.signal })
  await until('asked', () => n.asked.length === 1)
  const close = Peer.prototype.close
  let closing = true
  Peer.prototype.close = function (err) {
    close.call(this, err)
    if (closing && this.prefix === 'd') ac.abort(new Error('answered elsewhere'))
  }
  t.after(() => { Peer.prototype.close = close })
  n.peer.close(new Error('node restarted'))
  await assert.rejects(asking, /connection closed/)
  closing = false
  assert.equal(n.all('interaction.cancel').length, 0)
  await until('cancel delivered after recovery', () => n.last('interaction.cancel')?.id === 'cancel-while-closing')
  assert.equal(n.asked.length, 1, 'the aborted ask is not resumed')
})

test("a card up longer than the resume wait still waits for the hub that went away under it, from when it went", async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, resumeWaitMs: 400 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))
  const gone = () => Promise.reject(new RpcError('node going away', 'node_gone')) // the node's hub link dropped under the card
  let drop
  n.resolve = () => new Promise((_, reject) => { drop = () => reject(new RpcError('node going away', 'node_gone')) })
  const id = interactionId('toy', 's1', 'permission', 'call-1')
  const asking = rt.ask({ id, kind: 'permission', session_id: 's1', tool_name: 'Bash' })
  await until('on the phone', () => n.asked.length === 1 && drop)
  await new Promise((r) => setTimeout(r, 600)) // up longer than the wait
  n.resolve = gone
  n.setHub(false)
  drop()
  await new Promise((r) => setTimeout(r, 250)) // a while with no hub
  n.resolve = () => ({ allow: true })
  n.setHub(true) // back: the next ask, with the same id, is answered
  assert.deepEqual(await asking, { allow: true }, 'the next hub answers it, not a dismiss at once')
  assert.deepEqual(n.asked.map((ix) => ix.id), [id, id], 'asked again with the same id')

  // A hub that does not come back: the wait ends that long after it went, not at once and not never.
  n.resolve = () => new Promise((_, reject) => { drop = () => reject(new RpcError('node going away', 'node_gone')) })
  drop = undefined
  const again = rt.ask({ id: 'toy-2', kind: 'permission', session_id: 's1', tool_name: 'Bash' })
  await until('on the phone again', () => drop)
  await new Promise((r) => setTimeout(r, 600))
  n.resolve = gone
  n.setHub(false)
  const lostAt = Date.now()
  drop()
  const ended = await again
  assert.equal(ended.dismiss, true)
  assert.equal(ended.unavailable, true, 'an exhausted hub resume is unavailable, not a person handing the card back')
  assert.equal(ended.error_code, 'node_gone')
  const waited = Date.now() - lostAt
  assert.ok(waited >= 350 && waited < 1500, `dismissed ${waited} ms after the hub went`)
})

test('an update-only or unavailable node is reported as unavailable, while a real dismissal stays a plain dismiss', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))

  for (const code of ['runtime_conflict', 'runtime_unavailable', 'hub_away', 'unavailable']) {
    n.resolve = () => { throw new RpcError(`temporary ${code}`, code) }
    const res = await rt.ask({ id: `toy-${code}`, kind: 'permission', session_id: 's1', tool_name: 'Bash' })
    assert.equal(res.dismiss, true)
    assert.equal(res.unavailable, true, `${code} must not look like an ordinary dismissal`)
    assert.equal(res.error_code, code)
  }
  assert.equal(n.asked.length, 4, 'these errors settle at once instead of retrying a non-resumable rejection')

  n.resolve = () => ({ dismiss: true }) // the person handed the card back, or it expired on the hub
  assert.deepEqual(await rt.ask({ id: 'toy-dismiss', kind: 'permission', session_id: 's1', tool_name: 'Bash' }), { dismiss: true })
})

test('rewrites held while a watch catches up go out in order: to another history and back', async (t) => {
  const n = await startFakeNode(t)
  let release
  const gate = new Promise((r) => { release = r })
  const rt = createRuntime(minimal({
    items: async (p) => {
      await gate
      return { items: [{ id: 'c', seq: 10 }], history: 'h1', from_seq: p.after_seq, to_seq: 10 }
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  const watching = n.peer.call('session.watch', { session_id: 's1', since_seq: 9 })
  await until('watching', () => rt.watching('s1'))
  rt.append('s1', { items: [], toSeq: 6, history: 'h2' }) // to a shorter branch
  rt.append('s1', { items: [], toSeq: 10, history: 'h1' }) // and back to the first, as long as it was
  release()
  await watching
  await until('the catch-up and both moves', () => n.all('session.items').length === 3)
  assert.deepEqual(n.all('session.items').map((b) => [b.history, b.to_seq]), [['h1', 10], ['h2', 6], ['h1', 10]])
})

test('live text is throttled to the latest whole text, and ends empty', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  rt.stream('s1', 'ignored: not watched')
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  for (const text of ['H', 'He', 'Hel', 'Hell', 'Hello']) rt.stream('s1', text)
  await until('the latest text', () => n.last('session.delta')?.text === 'Hello', 1000)
  assert.ok(n.all('session.delta').length <= 2, 'updates within one window are merged')
  assert.ok(!n.all('session.delta').some((d) => d.text.startsWith('ignored')), 'unwatched sessions get no deltas')
  rt.streamEnd('s1')
  await until('end', () => n.last('session.delta')?.text === '')
})

test('a stream ending after unwatch clears the published text and cancels its pending batch', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  rt.stream('s1', 'Previous reply.')
  await until('the published reply', () => n.last('session.delta')?.text === 'Previous reply.')
  rt.stream('s1', 'Previous reply. More text.')
  await n.peer.call('session.unwatch', { session_id: 's1' })
  rt.streamEnd('s1')
  await until('the unwatched reply ends', () => n.last('session.delta')?.text === '', 2000)
  await new Promise((resolve) => setTimeout(resolve, 150))
  assert.equal(n.last('session.delta').text, '', 'the pending batch cannot restore the old text')
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  rt.stream('s1', 'Previous reply.')
  await until('a new reply may repeat the earlier words', () => n.last('session.delta')?.text === 'Previous reply.')
  rt.streamEnd('never-watched')
  await new Promise((resolve) => setTimeout(resolve, 20))
  assert.ok(n.all('session.delta').every((delta) => delta.session_id === 's1'))
})

test('live text flows again after stop() then start(): a text pending at stop does not hold the session silent', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  rt.stream('s1', 'a')
  await until('the first text', () => n.last('session.delta')?.text === 'a')
  rt.stream('s1', 'ab') // within the window: waits on the throttle timer
  rt.stop()
  rt.start()
  await until('hello again', () => n.hellos === 2)
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  rt.stream('s1', 'abc')
  await until('the text after the restart', () => n.last('session.delta')?.text === 'abc', 1000)
})

test('item helpers cut long text the way the apps expect', () => {
  const it = light({ kind: 'text', text: 'a'.repeat(PAGE_TEXT + 10) })
  assert.equal(it.full_size, PAGE_TEXT + 10)
  assert.match(it.text, /已截断/)
})

test('the echo example is a complete runtime: start, send, stream, ask, page', async (t) => {
  const n = await startFakeNode(t)
  const { runtime } = createEchoRuntime({ socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'phone' })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  assert.equal(n.hello.launcher, 'echo')
  const { session } = await n.peer.call('session.start', { cwd: '/w/demo' })
  await n.peer.call('session.watch', { session_id: session.session_id, since_seq: 0 })
  n.resolve = () => ({ allow: true })
  await n.peer.call('session.send', { session_id: session.session_id, text: 'please ask first', client_msg_id: 'm1' })
  await until('reply', () => n.all('session.items').flatMap((b) => b.items).some((i) => i.text === 'echo: please ask first'), 3000)
  assert.equal(n.asked[0].kind, 'permission')
  assert.ok(n.all('session.delta').some((d) => d.text.startsWith('echo')))
  const page = await n.peer.call('session.items', { session_id: session.session_id, limit: 10 })
  assert.deepEqual(page.items.map((i) => i.role), ['user', 'assistant'])
  const batches = n.all('session.items')
  assert.deepEqual(batches.slice(1).filter((b, i) => b.from_seq !== batches[i].to_seq), [])
})

test('explicit phone-first admits an unlisted session, while local-first and a missing peer do not (#8203)', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'phone' })
  t.after(() => rt.stop())
  assert.equal(rt.phoneFirst('s1'), false, 'no node peer: nobody can answer on the phone')
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))
  assert.equal(rt.phoneFirst('unlisted'), true, 'explicit phone-first does not depend on inventory membership')
  assert.equal(rt.phoneFirst('s1'), true, 'the listed behavior is unchanged')
  n.setHub(false)
  await until('hub gone', () => !rt.hubConnected)
  assert.equal(rt.phoneFirst('unlisted'), false, 'no hub: even an explicitly phone-first session asks locally')

  const other = await startFakeNode(t)
  const local = createRuntime(minimal(), { runtime: 'toy-local', socketPath: other.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'local' })
  t.after(() => local.stop())
  assert.equal(local.phoneFirst('s1'), false, 'local-first also stays local without a peer')
  local.start()
  await other.ready
  await until('listed', () => other.last('runtime.sessions'))
  assert.equal(local.phoneFirst('s1'), false)
  assert.equal(local.phoneFirst('unlisted'), false)
  other.peer.notify('runtime.driven', { session_id: 'unlisted' })
  await until('phone-driven', () => local.touched('unlisted'))
  assert.equal(local.phoneFirst('unlisted'), false, 'recent phone activity never overrides explicit local-first')
})

test('recent phone-driven automatic sessions are phone-first before listing, unlike unrelated unlisted sessions (#8203)', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ hasLocalClient: () => false }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))
  assert.equal(rt.phoneFirst('s1'), true, 'a listed session with no local client remains phone-first')
  assert.equal(rt.phoneFirst('unrelated'), false, 'no local client alone does not admit an unknown automatic session')
  n.peer.notify('runtime.driven', { session_id: 'session-new' })
  await until('phone-driven', () => rt.touched('session-new'))
  assert.equal(rt.phoneFirst('session-new'), true, 'recent phone activity is enough before the delayed inventory')
  assert.equal(rt.phoneFirst('unrelated'), false, 'admitting one phone-driven session does not admit every unlisted session')
})

test('without a hub on the node the phone is not asked first; it is again once the hub is back', async (t) => {
  const n = await startFakeNode(t, { hub: false })
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'phone' })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))
  assert.equal(rt.hubConnected, false)
  assert.equal(rt.phoneFirst('s1'), false, 'no hub: the local UI asks, even with answerFirst phone')
  n.setHub(true)
  await until('hub back', () => rt.hubConnected)
  assert.equal(rt.phoneFirst('s1'), true)
  n.setHub(false)
  await until('hub gone', () => !rt.hubConnected)
  assert.equal(rt.phoneFirst('s1'), false)
})

test('while the socket file is there (a node restarting) it retries every second, not on the long back-off', { skip: process.platform === 'win32' }, async (t) => {
  const { mkdtempSync, rmSync, writeFileSync } = await import('node:fs')
  const { join } = await import('node:path')
  const dir = mkdtempSync('/tmp/jrt-')
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const path = join(dir, 'runtime.sock')
  writeFileSync(path, '') // what a node that went away leaves: the file, nobody listening
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: path, retryMs: 8000 }) // a long back-off otherwise
  t.after(() => rt.stop())
  rt.start()
  await new Promise((r) => setTimeout(r, 300))
  rmSync(path)
  const started = Date.now()
  const n = await startFakeNode(t, { path }) // the node is back
  await n.ready
  assert.ok(Date.now() - started < 2000, `reconnected after ${Date.now() - started} ms`)
})

test('page: from the end by turns or limit, back from a seq, forward with a cut, and a span', async () => {
  const { page } = await import('../index.js')
  const it = (seq, role, kind = 'text', text = `${role}${seq}`) => ({ id: `${seq}#0`, seq, role, kind, text })
  const all = [it(1, 'user'), it(2, 'assistant'), it(3, 'user'), it(4, 'assistant'), { ...it(4, 'assistant', 'tool_use'), id: '4#1' }, it(5, 'user'), it(6, 'assistant')]
  const at = { history: 'h', toSeq: 9 }
  const last = page(all, { turns: 2 }, at)
  assert.deepEqual(last.items.map((i) => i.seq), [3, 4, 4, 5, 6])
  assert.equal(last.has_more, true)
  assert.equal(last.to_seq, 9)
  const back = page(all, { before_seq: 5, limit: 1 }, at)
  assert.deepEqual(back.items.map((i) => i.id), ['4#0', '4#1'], 'a record is not split')
  assert.equal(back.to_seq, 4)
  const fwd = page(all, { after_seq: 4 }, at)
  assert.deepEqual([fwd.from_seq, fwd.to_seq, fwd.more_after, fwd.items.length], [4, 9, false, 2])
  const span = page(all, { from_seq: 2, through_seq: 3 }, at)
  assert.deepEqual(span.items.map((i) => i.seq), [2, 3])
  assert.deepEqual([span.history, span.from_seq, span.to_seq, span.more], ['h', 1, 3, false])
  const many = Array.from({ length: 600 }, (_, i) => it(i + 1, 'assistant'))
  const cut = page(many, { after_seq: 0 }, { history: 'h', toSeq: 600 })
  assert.deepEqual([cut.items.length, cut.more_after, cut.to_seq], [500, true, 500])
})

test('fold range pages keep sequence groups intact and cover gaps up to the transcript tip', async () => {
  const { page } = await import('../index.js')
  const all = Array.from({ length: 1000 }, (_, i) => ({ seq: i + 1 }))
  all.push({ seq: 1000 }, { seq: 1002 })
  const state = { history: 'h', toSeq: 1005 }

  const first = page(all, { through_seq: 1007 }, state)
  assert.deepEqual([first.history, first.from_seq, first.to_seq, first.more], ['h', 0, 1000, true])
  assert.deepEqual(first.items, all.slice(0, 1001))
  const rest = page(all, { from_seq: first.to_seq + 1, through_seq: 1007 }, state)
  assert.deepEqual(rest, { items: [{ seq: 1002 }], more: false, history: 'h', from_seq: 1000, to_seq: 1005 })

  const wholeGroup = page(all, { through_seq: 1001 }, state)
  assert.deepEqual([wholeGroup.history, wholeGroup.from_seq, wholeGroup.to_seq, wholeGroup.more], ['h', 0, 1001, false])
  assert.deepEqual(wholeGroup.items, first.items)
  const pastTip = page(all, { from_seq: 1008, through_seq: 1010 }, state)
  assert.deepEqual(pastTip, { items: [], more: false, history: 'h', from_seq: 1005, to_seq: 1005 })
})

test('a runtime that requires a node feature stays off an older node until a new one replaces the socket', async (t) => {
  const { path, unlink } = tempEndpoint(t)
  const old = await startFakeNode(t, { path, features: [] })
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: path, retryMs: 20, pushDelayMs: 5, requires: ['prefer_running'] })
  t.after(() => rt.stop())
  rt.start()
  await old.ready
  await new Promise((r) => setTimeout(r, 1500))
  assert.equal(rt.connected, false)
  assert.equal(old.all('runtime.sessions').length, 0, 'nothing listed to an older node')
  assert.equal(old.hellos, 1, 'not reconnecting to the older node meanwhile')
  old.close() // the node restarts as a newer one: a new socket file at the same path
  unlink()
  const fresh = await startFakeNode(t, { path })
  await fresh.ready
  await until('listed to the new node', () => fresh.last('runtime.sessions'), 10_000)
  assert.equal(rt.connected, true)
})

test('a send is made once per client_msg_id: a retry gets the first answer, a failed one may go again', async (t) => {
  const n = await startFakeNode(t)
  let calls = 0
  let fail = false
  const rt = createRuntime({ ...minimal(), send: async () => { calls++; if (fail) throw new Error('down') } }, { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await Promise.all([n.peer.call('session.send', { session_id: 's1', text: 'a', client_msg_id: 'm1' }), n.peer.call('session.send', { session_id: 's1', text: 'a', client_msg_id: 'm1' })])
  await n.peer.call('session.send', { session_id: 's1', text: 'a', client_msg_id: 'm1' })
  assert.equal(calls, 1)
  fail = true
  await assert.rejects(n.peer.call('session.send', { session_id: 's1', text: 'b', client_msg_id: 'm2' }))
  fail = false
  await n.peer.call('session.send', { session_id: 's1', text: 'b', client_msg_id: 'm2' })
  assert.equal(calls, 3)
  assert.equal(rt.touched('s1'), true)
  assert.equal(rt.touched('s2'), false)
})

test('an in-doubt send stays cached, while an explicit non-delivery may go again', async (t) => {
  const n = await startFakeNode(t)
  const calls = new Map()
  const rt = createRuntime({ ...minimal(), send: async ({ client_msg_id: id }) => {
    calls.set(id, (calls.get(id) ?? 0) + 1)
    throw new RpcError(`send ${id}`, 'send_failed', { delivered: id })
  } }, { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  const send = async (id) => {
    const err = await n.peer.call('session.send', { session_id: 's1', text: 'x', client_msg_id: id }).then(() => undefined, (err) => err)
    assert.ok(err, 'the send must fail')
    assert.equal(err.code, 'send_failed')
    assert.equal(err.message, `send ${id}`)
    assert.deepEqual(err.data, { delivered: id })
    return err
  }
  const first = await send('unknown')
  const retry = await send('unknown')
  assert.deepEqual({ message: retry.message, code: retry.code, data: retry.data },
    { message: first.message, code: first.code, data: first.data })
  assert.equal(calls.get('unknown'), 1, 'an in-doubt retry returns the original outcome without calling the driver')
  await send('none')
  await send('none')
  assert.equal(calls.get('none'), 2, 'an explicit non-delivery may be retried')
})

test('an in-doubt send stays cached across a node-only restart', async (t) => {
  const { path, unlink } = tempEndpoint(t)
  const first = await startFakeNode(t, { path })
  let calls = 0
  const rt = createRuntime({ ...minimal(), send: async () => {
    calls++
    throw new RpcError('send outcome is unknown', 'send_failed', { delivered: 'unknown' })
  } }, { runtime: 'toy', socketPath: path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  await rt.start()
  await first.ready
  const params = { session_id: 's1', text: 'x', client_msg_id: 'm-unknown' }
  const send = (node) => assert.rejects(node.peer.call('session.send', params),
    (err) => err.code === 'send_failed' && err.data?.delivered === 'unknown')
  await send(first)
  first.peer.close(new Error('node restarts'))
  await until('node disconnected', () => !rt.connected)
  first.close()
  unlink()
  const second = await startFakeNode(t, { path })
  await second.ready
  await send(second)
  assert.equal(calls, 1, 'the live companion answers the retry from its cache')
})

test('session.send_unseen supersedes only a completed in-doubt send', async (t) => {
  const n = await startFakeNode(t)
  let calls = 0
  const rt = createRuntime({ ...minimal(), send: async () => {
    calls++
    if (calls === 1) throw new RpcError('send outcome is unknown', 'send_failed', { delivered: 'unknown' })
  } }, { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  await rt.start()
  await n.ready
  const params = { session_id: 's1', text: 'x', client_msg_id: 'm-superseded' }
  await assert.rejects(n.peer.call('session.send', params), (err) => err.data?.delivered === 'unknown')
  await assert.rejects(n.peer.call('session.send', params), (err) => err.data?.delivered === 'unknown')
  assert.equal(calls, 1)
  assert.deepEqual(await n.peer.call('session.send_unseen', params), { ok: true })
  assert.equal(calls, 2, 'the checked owner-forced retry calls the driver')
  await n.peer.call('session.send', params)
  await n.peer.call('session.send_unseen', params)
  assert.equal(calls, 2, 'neither retry supersedes the acknowledged attempt')
})

test('session.send_unseen does not supersede a pending send', async (t) => {
  const n = await startFakeNode(t)
  let calls = 0
  let release
  const gate = new Promise((resolve) => { release = resolve })
  const rt = createRuntime({ ...minimal(), send: async () => {
    calls++
    await gate
    throw new RpcError('send outcome is unknown', 'send_failed', { delivered: 'unknown' })
  } }, { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  await rt.start()
  await n.ready
  const params = { session_id: 's1', text: 'x', client_msg_id: 'm-pending' }
  const first = n.peer.call('session.send', params)
  await until('the original driver call', () => calls === 1)
  const superseding = n.peer.call('session.send_unseen', params)
  await new Promise((resolve) => setTimeout(resolve, 20))
  release()
  await Promise.all([
    assert.rejects(first, (err) => err.data?.delivered === 'unknown'),
    assert.rejects(superseding, (err) => err.data?.delivered === 'unknown'),
  ])
  assert.equal(calls, 1, 'the checked retry waits for the pending attempt instead of replacing it')
})

test('an in-doubt send expires after ten minutes', async (t) => {
  t.mock.timers.enable({ apis: ['Date'] })
  const n = await startFakeNode(t)
  let calls = 0
  const rt = createRuntime({ ...minimal(), send: async () => {
    calls++
    if (calls === 1) throw new RpcError('send outcome is unknown', 'send_failed', { delivered: 'unknown' })
  } }, { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  await rt.start()
  await n.ready
  const params = { session_id: 's1', text: 'x', client_msg_id: 'm-expiry' }
  await assert.rejects(n.peer.call('session.send', params), (err) => err.data?.delivered === 'unknown')
  t.mock.timers.tick(10 * 60 * 1000)
  await assert.rejects(n.peer.call('session.send', params), (err) => err.data?.delivered === 'unknown')
  assert.equal(calls, 1, 'the outcome remains cached through the TTL boundary')
  t.mock.timers.tick(1)
  assert.deepEqual(await n.peer.call('session.send', params), { ok: true })
  assert.equal(calls, 2, 'an expired in-doubt outcome no longer blocks a resend')
})

test('recent: pinned and phone-touched sessions always, the rest by age up to the limit, newest first', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ send: async () => {} }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.send', { session_id: 'old-touched', text: 'x', client_msg_id: 'r1' })
  const day = 86400_000
  const row = (id, ago, running = false) => ({ session_id: id, updated_at: new Date(Date.now() - ago).toISOString(), running })
  const rows = [row('a', 1000), row('b', 2000), row('c', 3000), row('ancient', 30 * day), row('old-running', 40 * day, true), row('old-touched', 50 * day)]
  const got = rt.recent(rows, { days: 7, max: 4, pinned: (r) => r.running })
  assert.deepEqual(got.map((r) => r.session_id), ['a', 'b', 'old-running', 'old-touched'])
  const { appToolName } = await import('../index.js')
  assert.deepEqual([appToolName('bash'), appToolName('find', { find: 'Glob' }), appToolName('mystery')], ['Bash', 'Glob', 'mystery'])
})

test('hello carries one instance per runtime, the same on every reconnect', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  const first = n.hello.instance
  assert.match(first, /^[0-9a-f-]{36}$/)
  n.peer.close(new Error('node restarts'))
  await until('hello again', () => n.hellos >= 2)
  assert.equal(n.hello.instance, first)
  const other = createRuntime(minimal(), { runtime: 'toy2', socketPath: n.path, retryMs: 20 })
  t.after(() => other.stop())
  other.start()
  await until('the other runtime', () => n.hello.runtime === 'toy2')
  assert.notEqual(n.hello.instance, first)
})

test('a runtime id another process holds is not fought over: it is tried again only every 30 seconds', async (t) => {
  const n = await startFakeNode(t)
  n.conflict()
  const logs = []
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, log: (m) => logs.push(m) })
  t.after(() => rt.stop())
  rt.start()
  await until('refused', () => n.hellos >= 1)
  await new Promise((r) => setTimeout(r, 300))
  assert.equal(n.hellos, 1, 'not retried on the short back-off')
  assert.equal(rt.connected, false)
  assert.ok(logs.some((m) => m.includes('another runtime id')), logs.join('\n'))
})

test('the hub\'s tools: listed and called through the node, onHub after hello and as the hub comes and goes', async (t) => {
  const n = await startFakeNode(t, { tools: [{ name: 'phone_contacts', description: 'Contacts', input_schema: { type: 'object' } }] })
  const hubs = []
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, onHub: (c) => hubs.push(c) })
  t.after(() => rt.stop())
  assert.deepEqual(await rt.tools(), [], 'no node yet: none')
  rt.start()
  await n.ready
  await until('onHub after hello', () => hubs.length === 1)
  assert.deepEqual(hubs, [true])
  assert.deepEqual((await rt.tools()).map((x) => x.name), ['phone_contacts'])
  const res = await rt.callTool({ name: 'phone_contacts', args: { q: 'li' }, session_id: 's1' })
  assert.equal(res.content[0].text, 'phone_contacts ran')
  assert.deepEqual(n.toolCalls[0], { name: 'phone_contacts', args: { q: 'li' }, session_id: 's1' })
  n.setHub(false)
  await until('onHub: gone', () => hubs.length === 2)
  n.setHub(false) // no change: not called again
  n.setHub(true)
  await until('onHub: back', () => hubs.length === 3)
  assert.deepEqual(hubs, [true, false, true])
})

test('a refusal with data reaches the node with its data (delivered: none)', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({ send: async () => { throw new RpcError('handed over', 'handover', { delivered: 'none' }) } }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await assert.rejects(n.peer.call('session.send', { session_id: 's1', text: 'x' }), (err) => err.code === 'handover' && err.data?.delivered === 'none')
})

test('a runtime running several agents: launchers in hello and when they change, modes, takeovers', async (t) => {
  const n = await startFakeNode(t)
  const got = []
  const launchers = [{ name: 'paseo-claude', agent: 'claude', model: 'Opus', models: [{ id: 'opus', name: 'Opus', default: true }] }]
  const rt = createRuntime(minimal({
    start: async (p) => {
      got.push(['start', p])
      // What it asked for and does not run with goes back with the row (caps.same_kind).
      return { session: { session_id: p.resume ?? 'new', status: 'idle' }, ...(p.resume ? {} : { instead: { launcher: p.launcher } }) }
    },
    modes: async (p) => got.push(['modes', p]),
  }), { runtime: 'paseo', socketPath: n.path, retryMs: 20, launchers, resume: true, readonly: true, sameKind: true })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.equal(n.hello.caps.modes, true)
  assert.equal(n.hello.caps.resume, true)
  assert.equal(n.hello.caps.readonly, true)
  assert.equal(n.hello.caps.same_kind, true)
  assert.deepEqual(n.hello.launchers, launchers)
  await n.peer.call('session.modes', { session_id: 's1', permission_mode: 'plan', effort: 'high' })
  const res = await n.peer.call('session.start', { cwd: '/w', resume: 'cccccccc-0000-0000-0000-000000000001', launcher: 'paseo-claude', model: 'opus' })
  assert.equal(res.session.session_id, 'cccccccc-0000-0000-0000-000000000001')
  const fresh = await n.peer.call('session.start', { cwd: '/w', launcher: 'cc-gateway', agent_type: 'claude' })
  assert.deepEqual(fresh.instead, { launcher: 'cc-gateway' })
  assert.equal(got.at(-1)[1].agent_type, 'claude')
  assert.deepEqual(got[0], ['modes', { session_id: 's1', permission_mode: 'plan', effort: 'high' }])
  assert.equal(got[1][1].model, 'opus')
  rt.launchersChanged([{ name: 'paseo-codex', agent: 'paseo' }])
  await until('runtime.launchers', () => n.last('runtime.launchers'))
  assert.deepEqual(n.last('runtime.launchers').launchers, [{ name: 'paseo-codex', agent: 'paseo' }])
})

test('session.modes forwards optional settled permission_mode returned by the driver (#17239)', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({
    modes: async (p) => (p.permission_mode === 'auto' ? { permission_mode: 'bypassPermissions' } : undefined),
  }), { runtime: 'agy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.deepEqual(await n.peer.call('session.modes', { session_id: 's1', permission_mode: 'auto' }), { ok: true, permission_mode: 'bypassPermissions' })
  assert.deepEqual(await n.peer.call('session.modes', { session_id: 's1', permission_mode: 'plan' }), { ok: true })
})

test('session.modes forwards what the driver says of a queued model change, and nothing else (#38181)', async (t) => {
  const n = await startFakeNode(t)
  const replies = {
    a: { queued: true, extra: 'x' },
    b: { cancelled: true, permission_mode: 'plan' },
    c: { applied: true },
    d: { queued: 'yes', applied: 'now' },
  }
  const rt = createRuntime(minimal({ modes: async (p) => replies[p.model] }), { runtime: 'agy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.deepEqual(await n.peer.call('session.modes', { session_id: 's1', model: 'a' }), { ok: true, queued: true })
  assert.deepEqual(await n.peer.call('session.modes', { session_id: 's1', model: 'b' }), { ok: true, permission_mode: 'plan', cancelled: true })
  assert.deepEqual(await n.peer.call('session.modes', { session_id: 's1', model: 'c' }), { ok: true, applied: true })
  assert.deepEqual(await n.peer.call('session.modes', { session_id: 's1', model: 'd' }), { ok: true })
})

test('archive: caps.archive only with both ways, calls reach the driver, one way alone is not offered', async (t) => {
  const n = await startFakeNode(t)
  const got = []
  const rt = createRuntime(minimal({
    archive: async (p) => got.push(['archive', p.session_id]),
    unarchive: async (p) => got.push(['unarchive', p.session_id]),
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.equal(n.hello.caps.archive, true)
  assert.deepEqual(await n.peer.call('session.archive', { session_id: 's1' }), { ok: true })
  assert.deepEqual(await n.peer.call('session.unarchive', { session_id: 's1' }), { ok: true })
  assert.deepEqual(got, [['archive', 's1'], ['unarchive', 's1']])

  const half = await startFakeNode(t)
  const rt2 = createRuntime(minimal({ archive: async () => {} }), { runtime: 'half', socketPath: half.path, retryMs: 20 })
  t.after(() => rt2.stop())
  rt2.start()
  await half.ready
  assert.equal(half.hello.caps.archive, undefined)
  await assert.rejects(half.peer.call('session.archive', { session_id: 's1' }), (err) => err.code === 'unsupported')
})

test('workspaces: caps.workspaces with createWorkspace and prepareWorkspace, the list on change and to every node, creation and its folder', async (t) => {
  const n = await startFakeNode(t)
  const got = []
  const row = { workspace_id: 'ws-1', title: 'main', cwd: '/w/app', kind: 'checkout', branch: 'main', space_id: 'p1', space_name: 'app' }
  const rt = createRuntime(minimal({
    createWorkspace: async (p) => {
      got.push(['create', p])
      return { workspace: { workspace_id: 'ws-2', title: p.branch, cwd: `/w/trees/${p.name}`, kind: 'worktree', branch: p.branch, owned: true } }
    },
    prepareWorkspace: async (p) => {
      got.push(['prepare', p])
      return { checkouts: '/w/trees' }
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.workspacesChanged([row]) // before any node: said once one is there
  rt.start()
  await n.ready
  assert.equal(n.hello.caps.workspaces, true)
  await until('the workspaces after hello', () => n.last('runtime.workspaces'))
  assert.deepEqual(n.last('runtime.workspaces'), { workspaces: [row] })
  assert.deepEqual(await n.peer.call('workspace.prepare', { cwd: '/w/app', repo_root: '/w/app' }), { checkouts: '/w/trees' })
  const made = await n.peer.call('workspace.create', { cwd: '/w/app', workspace_id: 'ws-1', branch: 'feat', create_branch: true, base: 'main', name: 'feat', key: 'k1' })
  assert.equal(made.workspace.cwd, '/w/trees/feat')
  assert.deepEqual(got, [['prepare', { cwd: '/w/app', repo_root: '/w/app' }],
    ['create', { cwd: '/w/app', workspace_id: 'ws-1', branch: 'feat', create_branch: true, base: 'main', name: 'feat', key: 'k1' }]])
  rt.workspacesChanged([row, made.workspace])
  await until('the new list', () => n.last('runtime.workspaces')?.workspaces.length === 2)
  // Renaming and archiving are asked of the driver that has them, and refused as unsupported by one that has not.
  await assert.rejects(n.peer.call('workspace.rename', { workspace_id: 'ws-2', title: 'x' }), (err) => err.code === 'unsupported')
  await assert.rejects(n.peer.call('workspace.archive', { workspace_id: 'ws-2' }), (err) => err.code === 'unsupported')
  const n2 = await startFakeNode(t)
  const rt3 = createRuntime(minimal({
    createWorkspace: async () => ({}),
    prepareWorkspace: async () => ({ checkouts: '/w/trees' }),
    renameWorkspace: async (p) => { got.push(['rename', p]); return p.space_id ? { space_name: p.title } : { workspace: { ...row, title: p.title } } },
    archiveWorkspace: async (p) => { got.push(['archive', p]); return { archived_at: '2026-11-12T00:00:00.000Z' } },
  }), { runtime: 'toy2', socketPath: n2.path, retryMs: 20 })
  t.after(() => rt3.stop())
  rt3.start()
  await n2.ready
  assert.equal((await n2.peer.call('workspace.rename', { workspace_id: 'ws-1', title: 'Main' })).workspace.title, 'Main')
  assert.deepEqual(await n2.peer.call('workspace.rename', { space_id: 'p1', title: 'App' }), { space_name: 'App' })
  assert.deepEqual(await n2.peer.call('workspace.archive', { workspace_id: 'ws-1' }), { archived_at: '2026-11-12T00:00:00.000Z' })
  assert.deepEqual(got.slice(2), [['rename', { workspace_id: 'ws-1', title: 'Main' }], ['rename', { space_id: 'p1', title: 'App' }],
    ['archive', { workspace_id: 'ws-1' }]])

  // Without both nothing is declared, said or answered: the node asks where the worktrees go before each one it has
  // made, so either alone could make none.
  const renames = { renameWorkspace: async () => ({ space_name: 'x' }), archiveWorkspace: async () => ({}) }
  for (const [name, half] of [['prepare-only', { prepareWorkspace: async () => ({ checkouts: '/x' }), ...renames }],
    ['create-only', { createWorkspace: async () => ({ workspace: { workspace_id: 'ws-9', cwd: '/x/y' } }), ...renames }]]) {
    const plain = await startFakeNode(t)
    const rt2 = createRuntime(minimal(half), { runtime: name, socketPath: plain.path, retryMs: 20 })
    t.after(() => rt2.stop())
    rt2.workspacesChanged([row])
    rt2.start()
    await plain.ready
    assert.equal(plain.hello.caps.workspaces, undefined, name)
    await assert.rejects(plain.peer.call('workspace.create', { cwd: '/w/app' }), (err) => err.code === 'unsupported')
    await assert.rejects(plain.peer.call('workspace.prepare', { cwd: '/w/app' }), (err) => err.code === 'unsupported')
    await assert.rejects(plain.peer.call('workspace.rename', { space_id: 'p1', title: 'x' }), (err) => err.code === 'unsupported')
    await assert.rejects(plain.peer.call('workspace.archive', { workspace_id: 'ws-1' }), (err) => err.code === 'unsupported')
    assert.equal(plain.last('runtime.workspaces'), undefined, name)
  }
})

test('a watch for a session the node reads from its transcript streams live text only', async (t) => {
  const n = await startFakeNode(t)
  let paged = 0
  const rt = createRuntime(minimal({ items: async () => { paged++; return { items: [], to_seq: 5 } } }), { runtime: 'paseo', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0, transcript: true })
  assert.equal(paged, 0, 'no catch-up: the items are the transcript\'s')
  assert.ok(rt.watching('s1'))
  rt.append('s1', { items: [{ id: 'x', seq: 6 }], fromSeq: 5, toSeq: 6, history: 'h' })
  rt.stream('s1', 'thinking about')
  await until('the live text', () => n.all('session.delta').length === 1)
  await new Promise((r) => setTimeout(r, 150))
  assert.equal(n.all('session.items').length, 0)
  assert.equal(n.all('session.delta')[0].text, 'thinking about')
})

test('the driver hears which sessions are watched: started, stopped, and all of them when the node is new', async (t) => {
  const n = await startFakeNode(t)
  const heard = []
  const rt = createRuntime(minimal({ cursor: async () => 0, watchChanged: (id, on, o) => heard.push([id, on, o?.transcript]) }),
    { runtime: 'toy', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  await n.peer.call('session.watch', { session_id: 's2', since_seq: 0, transcript: true })
  await n.peer.call('session.unwatch', { session_id: 's1' })
  await n.peer.call('session.unwatch', { session_id: 'never' })
  assert.deepEqual(heard, [['s1', true, false], ['s2', true, true], ['s1', false, undefined]])
  n.peer.close(new Error('node restarting'))
  await until('a new hello', () => n.hellos === 2)
  assert.deepEqual(heard.at(-1), ['s2', false, undefined], 'a new node asks again for what it watches')
})

test('a card for a session not listed yet: the list goes out first, so the node takes the card', async (t) => {
  const n = await startFakeNode(t)
  let rows = []
  const rt = createRuntime(minimal({ listSessions: async () => rows }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5000 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('the first list', () => n.last('runtime.sessions'))
  const order = []
  const orig = n.peer.onEvent
  n.peer.onEvent = (event, params) => {
    if (event === 'runtime.sessions') order.push(['list', params.sessions.map((s) => s.session_id)])
    orig(event, params)
  }
  n.resolve = (ix) => {
    order.push(['card', ix.session_id])
    return { allow: true }
  }
  rows = [{ session_id: 'new', status: 'working' }]
  const res = await rt.ask({ id: 'toy-1', kind: 'permission', session_id: 'new', tool_name: 'Bash', tool_input: {} })
  assert.deepEqual(res, { allow: true })
  assert.deepEqual(order.slice(0, 2), [['list', ['new']], ['card', 'new']])
})

test('stop() then start() in the same tick dials once more, not again and again (dialing mode)', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.equal(n.hellos, 1)
  rt.stop()
  rt.start() // as a runtime restarting itself does (Paseo's version changed)
  await new Promise((r) => setTimeout(r, 1000))
  assert.equal(n.hellos, 2, 'the old connection\'s close and tail do not dial again')
})

test('stop() then start() while hello is in flight: the failed hello of the old run does not dial again', async (t) => {
  const n = await startFakeNode(t)
  n.holdHello = new Promise(() => {}) // the first hello is never answered
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await until('hello sent', () => n.hellos === 1)
  n.holdHello = undefined // the next one is answered
  rt.stop()
  rt.start()
  await n.ready
  await new Promise((r) => setTimeout(r, 1000))
  assert.equal(n.hellos, 2, 'the old hello failing does not dial again')
})

test('stop() before the dial has connected: the connection is dropped, not taken (dialing mode)', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  rt.stop() // the socket is still connecting
  await new Promise((r) => setTimeout(r, 300))
  assert.equal(n.hellos, 0, 'a stopped runtime says no hello')
  assert.equal(rt.connected, false)
})

test('a card for a new session waits for a slow list already under way, then for the list with it', async (t) => {
  const n = await startFakeNode(t)
  let rows = []
  let slow = false
  const listSessions = async () => {
    const now = rows // what the list is when it is read
    if (slow) {
      slow = false // only the push under way is slow
      await new Promise((r) => setTimeout(r, 6000)) // longer than the 5 s listNow used to wait
    }
    return now
  }
  const rt = createRuntime(minimal({ listSessions }), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('the first list', () => n.last('runtime.sessions'))
  slow = true
  rt.sessionsChanged(0) // a slow push starts, before the session is there
  await new Promise((r) => setTimeout(r, 50))
  const order = []
  const orig = n.peer.onEvent
  n.peer.onEvent = (event, params) => {
    if (event === 'runtime.sessions') order.push(['list', params.sessions.map((s) => s.session_id)])
    orig(event, params)
  }
  n.resolve = (ix) => {
    order.push(['card', ix.session_id])
    return { allow: true }
  }
  rows = [{ session_id: 'new', status: 'working' }]
  const res = await rt.ask({ id: 'toy-2', kind: 'permission', session_id: 'new', tool_name: 'Bash', tool_input: {} })
  assert.deepEqual(res, { allow: true })
  const card = order.findIndex((e) => e[0] === 'card')
  assert.ok(order.slice(0, card).some((e) => e[0] === 'list' && e[1].includes('new')), JSON.stringify(order))
})


test('native rewind is advertised and returns the driver result with a refreshed inventory', async (t) => {
  const node = await startFakeNode(t)
  let called
  const result = { prompt: 'Example', restore: 'conversation', input_cleared: true, code_restored: false }
  const rt = createRuntime(minimal({ listSessions: async () => [{ session_id: 's1', status: 'idle', rev: called ? 2 : 1 }], rewind: async (params) => { called = params; return result } }), { runtime: 'toy', socketPath: node.path, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await node.ready
  assert.equal(node.hello.caps.rewind, true)
  await until('initial rewind inventory', () => node.last('runtime.sessions'))
  const params = { session_id: 's1', prompt: 'Example', occurrence: 1, prompts_after: 0, restore: 'conversation' }
  assert.deepEqual(await node.peer.call('session.rewind', params), result)
  assert.deepEqual(called, params)
  await until('inventory after rewind', () => node.all('runtime.sessions').length > 1)
})

test('seen is advertised only by a driver that has it, and reaches the driver (#6299)', async (t) => {
  const node = await startFakeNode(t)
  const seen = []
  const rt = createRuntime(minimal({ listSessions: async () => [{ session_id: 's1', status: 'done', rev: 1 }], seen: async (params) => { seen.push(params) } }),
    { runtime: 'toy', socketPath: node.path, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await node.ready
  assert.equal(node.hello.caps.seen, true)
  assert.deepEqual(await node.peer.call('session.seen', { session_id: 's1' }), { ok: true })
  assert.deepEqual(seen, [{ session_id: 's1' }])

  const other = await startFakeNode(t)
  const plain = createRuntime(minimal({}), { runtime: 'toy2', socketPath: other.path, pushDelayMs: 5 })
  t.after(() => plain.stop())
  plain.start()
  await other.ready
  assert.equal(other.hello.caps.seen, undefined, 'not said without the method')
  await assert.rejects(other.peer.call('session.seen', { session_id: 's1' }), /unsupported/)
})

test('runtime_driven_from_the_node_makes_the_phone_answer_first', async (t) => {
  // The session was started from Persona through another runtime (pi's companion starts it in pi-web): the node tells
  // the runtime running it, which then puts its cards on the phone first.
  const n = await startFakeNode(t)
  let asked
  const rt = createRuntime(minimal({ hasLocalClient: (id) => { asked = id; return true } }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('list', () => n.last('runtime.sessions'))
  assert.equal(rt.phoneFirst('s1'), false, 'a local UI is open and the phone never drove it')
  assert.equal(asked, 's1', 'the driver is asked about that session')
  n.peer.notify('runtime.driven', { session_id: 's1' })
  await until('driven', () => rt.phoneFirst('s1'))
  assert.equal(rt.touched('s1'), true)
})

test('waiting_on_user_lists_the_session_blocked_until_released', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('idle', () => n.last('runtime.sessions')?.sessions[0].status === 'idle')
  const release = rt.waitingOnUser('s1')
  await until('blocked', () => n.last('runtime.sessions')?.sessions[0].status === 'blocked')
  assert.equal(rt.busy(), true, 'a question waiting holds a version switch too')
  release()
  release() // twice: once
  await until('idle again', () => n.last('runtime.sessions')?.sessions[0].status === 'idle')
  assert.equal(rt.busy(), false)
})

test('send_and_interrupt_say_queued_and_settled_as_the_driver_does', async (t) => {
  const n = await startFakeNode(t)
  let queue = false
  let settle = false
  let cancelling = false
  const rt = createRuntime(minimal({
    send: async () => (queue ? { queued: true } : undefined),
    interrupt: async () => (settle ? { settled: true } : cancelling ? { settled: false, state: 'cancelling' } : undefined),
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.deepEqual(await n.peer.call('session.send', { session_id: 's1', text: 'a' }), { ok: true })
  queue = true
  assert.deepEqual(await n.peer.call('session.send', { session_id: 's1', text: 'b' }), { ok: true, queued: true })
  assert.deepEqual(await n.peer.call('session.interrupt', { session_id: 's1' }), { ok: true }, 'a stop not confirmed says nothing more')
  cancelling = true
  assert.deepEqual(await n.peer.call('session.interrupt', { session_id: 's1' }), { ok: true, state: 'cancelling' }, 'an acknowledged cancel reaches the node')
  cancelling = false
  settle = true
  assert.deepEqual(await n.peer.call('session.interrupt', { session_id: 's1' }), { ok: true, settled: true })
})

test('supervision_policy and assistant_environment are explicit assistant-only capabilities', async (t) => {
  const full = await startFakeNode(t)
  const capable = createRuntime(
    minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }),
    { runtime: 'agy-like', socketPath: full.path, retryMs: 20, assistant: true, supervisionPolicy: true, assistantEnvironment: true },
  )
  t.after(() => capable.stop())
  capable.start()
  await full.ready
  assert.equal(full.hello.caps.assistant, true)
  assert.equal(full.hello.caps.supervision_policy, true)
  assert.equal(full.hello.caps.assistant_environment, true)

  const legacy = await startFakeNode(t)
  const plainAsst = createRuntime(
    minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }),
    { runtime: 'dsh-like', socketPath: legacy.path, retryMs: 20, assistant: true },
  )
  t.after(() => plainAsst.stop())
  plainAsst.start()
  await legacy.ready
  assert.equal(legacy.hello.caps.assistant, true)
  assert.equal(legacy.hello.caps.supervision_policy, undefined, 'absent unless explicitly opted in')
  assert.equal(legacy.hello.caps.assistant_environment, undefined, 'environment is absent unless explicitly opted in')

  const noAsst = await startFakeNode(t)
  const nonAsst = createRuntime(
    minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }),
    { runtime: 'plain', socketPath: noAsst.path, retryMs: 20, assistant: false, supervisionPolicy: true, assistantEnvironment: true },
  )
  t.after(() => nonAsst.stop())
  nonAsst.start()
  await noAsst.ready
  assert.equal(noAsst.hello.caps.assistant, false)
  assert.equal(noAsst.hello.caps.supervision_policy, undefined, 'never advertised without assistant')
  assert.equal(noAsst.hello.caps.assistant_environment, undefined)

  const noSend = await startFakeNode(t)
  const incomplete = createRuntime(
    minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }) }),
    { runtime: 'half-asst', socketPath: noSend.path, retryMs: 20, assistant: true, supervisionPolicy: true, assistantEnvironment: true },
  )
  t.after(() => incomplete.stop())
  incomplete.start()
  await noSend.ready
  assert.equal(noSend.hello.caps.assistant, false)
  assert.equal(noSend.hello.caps.supervision_policy, undefined, 'never advertised when start/send are incomplete')
  assert.equal(noSend.hello.caps.assistant_environment, undefined)
})

test('session.send passes on context_reset, queued and the timing marks, and nothing else the driver returns', async (t) => {
  const node = await startFakeNode(t)
  const answers = [{ context_reset: true, queued_durable: true }, { queued: true, context_reset: true, queued_durable: 'yes' }, { context_reset: 'yes', secret: 1 }, undefined,
    { timing: { turn: 1, worker: 5.5, ready: 9, label: 'x', lost: Infinity } }, { timing: 'soon' }]
  const rt = createRuntime(minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => answers.shift() }),
    { runtime: 'reset-like', socketPath: node.path, retryMs: 20, assistant: true })
  t.after(() => rt.stop())
  rt.start()
  await node.ready
  const send = () => node.peer.call('session.send', { session_id: 's1', text: 'x' })
  assert.deepEqual(await send(), { ok: true, context_reset: true })
  assert.deepEqual(await send(), { ok: true, queued: true, context_reset: true })
  assert.deepEqual(await send(), { ok: true })
  assert.deepEqual(await send(), { ok: true })
  assert.deepEqual(await send(), { ok: true, timing: { turn: 1, worker: 5.5, ready: 9 } }, 'numbers only (#36136)')
  assert.deepEqual(await send(), { ok: true })
})

test('supervision_policy_rotates is advertised only beside supervision_policy', async (t) => {
  const send = async () => {}
  const start = async () => ({ session: { session_id: 's1', status: 'idle' } })
  const hello = async (options) => {
    const node = await startFakeNode(t)
    const rt = createRuntime(minimal({ start, send }), { runtime: 'rotating', socketPath: node.path, retryMs: 20, ...options })
    t.after(() => rt.stop())
    rt.start()
    await node.ready
    return node.hello.caps
  }
  const rotating = await hello({ assistant: true, supervisionPolicy: true, supervisionPolicyRotates: true })
  assert.equal(rotating.supervision_policy, true)
  assert.equal(rotating.supervision_policy_rotates, true)
  assert.equal((await hello({ assistant: true, supervisionPolicy: true })).supervision_policy_rotates, undefined, 'absent unless opted in')
  assert.equal((await hello({ assistant: true, supervisionPolicyRotates: true })).supervision_policy_rotates, undefined, 'never without a policy channel')
  assert.equal((await hello({ assistant: false, supervisionPolicy: true, supervisionPolicyRotates: true })).supervision_policy_rotates, undefined)
})

test('remote_agent is an explicit assistant-only capability that excludes a local environment and listening', async (t) => {
  const remote = await startFakeNode(t)
  const rt = createRuntime(
    minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }),
    { runtime: 'remote-like', socketPath: remote.path, retryMs: 20, assistant: true, remoteAgent: true },
  )
  t.after(() => rt.stop())
  rt.start()
  await remote.ready
  assert.equal(remote.hello.caps.assistant, true)
  assert.equal(remote.hello.caps.remote_agent, true)
  assert.equal(remote.hello.caps.assistant_environment, undefined)

  const plain = await startFakeNode(t)
  const local = createRuntime(
    minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }),
    { runtime: 'local-like', socketPath: plain.path, retryMs: 20, assistant: true },
  )
  t.after(() => local.stop())
  local.start()
  await plain.ready
  assert.equal(plain.hello.caps.remote_agent, undefined, 'absent unless explicitly opted in')

  const noAsst = await startFakeNode(t)
  const nonAsst = createRuntime(minimal(), { runtime: 'plain', socketPath: noAsst.path, retryMs: 20, remoteAgent: true })
  t.after(() => nonAsst.stop())
  nonAsst.start()
  await noAsst.ready
  assert.equal(noAsst.hello.caps.remote_agent, undefined, 'never advertised without assistant')

  assert.throws(() => createRuntime(minimal(), { runtime: 'x', assistant: true, remoteAgent: true, assistantEnvironment: true }),
    /remoteAgent and assistantEnvironment cannot be combined/)
  assert.throws(() => createRuntime(minimal(), { runtime: 'x', assistant: true, remoteAgent: true, listen: { token: 't' } }),
    /listening runtime cannot be a remote agent/)
})

test('hello carries codex_claims only when codexClaims names an app-server instance (#12571)', async (t) => {
  const plain = await startFakeNode(t)
  const unclaimed = createRuntime(minimal(), { runtime: 'plain', socketPath: plain.path, retryMs: 20 })
  t.after(() => unclaimed.stop())
  unclaimed.start()
  await plain.ready
  assert.equal(plain.hello.codex_claims, undefined, 'absent without the option')

  const n = await startFakeNode(t, { features: ['prefer_running', 'codex_claims'] })
  let asked = 0
  const rt = createRuntime(minimal(), {
    runtime: 'codexd',
    socketPath: n.path,
    retryMs: 20,
    codexClaims: () => {
      asked++
      return [{ home: '/srv/codex', endpoint: 'unix:///srv/codex/app.sock' }, { endpoint: 'ws://127.0.0.1:4500', note: 'x' }, { home: 7 }, null, {}]
    },
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.deepEqual(n.hello.codex_claims, [{ home: '/srv/codex', endpoint: 'unix:///srv/codex/app.sock' }, { endpoint: 'ws://127.0.0.1:4500' }],
    'only the entries that name a home or an endpoint, with nothing else')
  assert.equal(asked, 1, 'a function is asked once per hello')
  await until('the node took the claims', () => rt.nodeHas('codex_claims'))

  const old = await startFakeNode(t)
  const listed = createRuntime(minimal(), { runtime: 'listed', socketPath: old.path, retryMs: 20, codexClaims: [{ home: '/srv/codex' }] })
  t.after(() => listed.stop())
  listed.start()
  await old.ready
  assert.deepEqual(old.hello.codex_claims, [{ home: '/srv/codex' }], 'a list is sent as it is')
  assert.equal(listed.nodeHas('codex_claims'), false, 'a node without the feature ignores the claims')

  for (const codexClaims of [[], [{}], () => { throw new Error('not yet') }]) {
    const none = await startFakeNode(t)
    const logged = []
    const quiet = createRuntime(minimal(), { runtime: 'none', socketPath: none.path, retryMs: 20, codexClaims, log: (line) => logged.push(line) })
    t.after(() => quiet.stop())
    quiet.start()
    await none.ready
    assert.equal(none.hello.codex_claims, undefined, 'nothing to claim sends no codex_claims')
    if (typeof codexClaims === 'function') assert.ok(logged.some((line) => line.includes('codexClaims: not yet')), 'a failing function is logged')
  }
})

test('compactionSettled notifies the node with session_id and optional error', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  assert.equal(rt.compactionSettled('s1'), false)
  assert.equal(rt.compactionSettled(''), false)
  assert.equal(rt.compactionSettled(null), false)
  await rt.start()
  await n.ready
  assert.equal(rt.compactionSettled('s1'), true)
  assert.equal(rt.compactionSettled('s1', 'boom'), true)
  await until('both compaction settlement events received', () => n.all('session.compaction.settled').length === 2)
  assert.deepEqual(n.all('session.compaction.settled'), [
    { session_id: 's1' },
    { session_id: 's1', error: 'boom' },
  ])
})

test('hello advertises inbox_policy only with assistant and attestOrigin calls session.attest_origin', async (t) => {
  const n = await startFakeNode(t, { features: ['inbox_policy'] })
  const rt = createRuntime(minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }), {
    runtime: 'agy', assistant: true, inboxPolicy: true, socketPath: n.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => rt.stop())
  await assert.rejects(rt.attestOrigin({ session_id: 's1', origin: 'inbox', origin_token: 'tok-1', worker_pid: 42 }), /not connected/)
  await rt.start()
  await n.ready
  assert.equal(n.hello.caps.assistant, true)
  assert.equal(n.hello.caps.inbox_policy, true)
  await until('runtime received hello features', () => rt.nodeHas('inbox_policy'))

  const res = await rt.attestOrigin({ session_id: 's1', origin: 'inbox', origin_token: 'tok-1', worker_pid: 42 })
  assert.deepEqual(res, { ok: true })
  assert.deepEqual(n.attestations, [{ session_id: 's1', origin: 'inbox', origin_token: 'tok-1', worker_pid: 42 }])

  // Non-true ok reply MUST reject fail-closed (JS-MINOR-5).
  for (const badReply of [{ ok: false }, {}, null]) {
    n.attestOrigin = () => badReply
    await assert.rejects(
      rt.attestOrigin({ session_id: 's1', origin: 'inbox', origin_token: 'tok-bad-reply', worker_pid: 42 }),
      (err) => err.code === 'origin_attestation_rejected',
    )
  }
  n.attestOrigin = () => ({ ok: true })

  for (const bad of [
    null,
    { session_id: '', origin: 'inbox', origin_token: 'tok-1', worker_pid: 42 },
    { session_id: 's1', origin: '', origin_token: 'tok-1', worker_pid: 42 },
    { session_id: 's1', origin: 'inbox', origin_token: '', worker_pid: 42 },
    { session_id: 's1', origin: 'inbox', origin_token: 'tok-1', worker_pid: 0 },
  ]) {
    await assert.rejects(rt.attestOrigin(bad), TypeError)
  }

  // session.start with origin: 'inbox' arriving during runtime.hello waits for handshake completion (JS-MINOR-5).
  let startSawReady = null
  const holdNode = await startFakeNode(t, { features: ['inbox_policy'] })
  const handshake = Promise.withResolvers()
  const holdRt = createRuntime(minimal({
    start: async () => {
      startSawReady = holdRt.nodeHas('inbox_policy')
      return { session: { session_id: 's-inbox-race', status: 'idle' } }
    },
    send: async () => {},
  }), {
    runtime: 'agy-race', assistant: true, inboxPolicy: true, socketPath: holdNode.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => holdRt.stop())
  await holdRt.start()
  await holdNode.ready
  holdNode.holdHello = handshake.promise
  holdNode.peer.close()
  await until('second hello pending', () => holdNode.hellos === 2)
  const connecting = [...holdNode.peers].find((p) => !p.closed)
  const startCall = connecting.call('session.start', { session_id: 's-inbox-race', origin: 'inbox', origin_token: 'tok-race' })
  await connecting.call('session.unwatch', { session_id: 's-inbox-race' })
  assert.equal(startSawReady, null, 'inbox session.start must wait until runtime.hello completes')
  handshake.resolve()
  await startCall
  assert.equal(startSawReady, true, 'driver.start must observe negotiated nodeFeatures after hello')

  const noAsstNode = await startFakeNode(t)
  const noAsst = createRuntime(minimal({ start: async () => ({}), send: async () => {} }), {
    runtime: 'toy', assistant: false, inboxPolicy: true, socketPath: noAsstNode.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => noAsst.stop())
  await noAsst.start()
  await noAsstNode.ready
  assert.equal(noAsstNode.hello.caps.inbox_policy, undefined)
})

test('session.send dedup refreshes origin_token on an in-flight call when a retry arrives with a newer token', async (t) => {
  const n = await startFakeNode(t, { features: ['inbox_policy'] })
  let gate = Promise.withResolvers()
  let entered = Promise.withResolvers()
  let calls = 0
  let lastParams = null
  const rt = createRuntime(minimal({
    start: async () => ({ session: { session_id: 's-dedup', status: 'idle' } }),
    send: async (params) => {
      calls++
      lastParams = params
      entered.resolve()
      await gate.promise
      return { ok: true }
    },
  }), {
    runtime: 'agy-dedup', assistant: true, inboxPolicy: true, socketPath: n.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => rt.stop())
  await rt.start()
  await n.ready

  // 1. In-flight inbox send with unconsumed origin_token accepts refresh from matching inbox retry,
  //    rejects mismatched session_id/origin, and releases entry.params after completion.
  const first = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-retry-1',
    text: 'hello',
    origin: 'inbox',
    origin_token: 'tok-stale-1',
    inbox_policy: { deny_read_paths: ['/old'] },
  })
  await entered.promise

  const mismatchSession = n.peer.call('session.send', {
    session_id: 's-other',
    client_msg_id: 'cm-retry-1',
    text: 'hello',
    origin: 'inbox',
    origin_token: 'tok-wrong-session',
  })
  const mismatchOrigin = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-retry-1',
    text: 'hello',
    origin: 'user',
    origin_token: 'tok-wrong-origin',
    inbox_policy: { deny_read_paths: ['/bad'] },
  })

  const retry = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-retry-1',
    text: 'hello',
    origin: 'inbox',
    origin_token: 'tok-fresh-2',
    inbox_policy: { deny_read_paths: ['/fresh'] },
  })
  await n.peer.call('session.unwatch', { session_id: 's-dedup' })
  gate.resolve()
  await Promise.all([first, mismatchSession, mismatchOrigin, retry])
  assert.equal(calls, 1)
  assert.equal(lastParams.origin_token, 'tok-fresh-2')
  assert.deepEqual(lastParams.inbox_policy, { deny_read_paths: ['/fresh'] })

  // After settlement, a subsequent cached retry MUST NOT mutate the completed call's params (entry.params released).
  const settledParamsRef = lastParams
  await n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-retry-1',
    text: 'hello',
    origin: 'inbox',
    origin_token: 'tok-after-done',
    inbox_policy: { deny_read_paths: ['/after'] },
  })
  assert.equal(settledParamsRef.origin_token, 'tok-fresh-2')
  assert.deepEqual(settledParamsRef.inbox_policy, { deny_read_paths: ['/fresh'] })

  // 2. Once driver.send consumes/clears origin_token (post-attestation), an in-flight retry MUST NOT backfill it.
  gate = Promise.withResolvers()
  entered = Promise.withResolvers()
  const consumedCall = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-retry-2',
    text: 'consumed',
    origin: 'inbox',
    origin_token: 'tok-once-consumed',
    inbox_policy: { deny_read_paths: ['/orig'] },
  })
  await entered.promise
  lastParams.origin_token = ''
  const lateRetry = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-retry-2',
    text: 'consumed',
    origin: 'inbox',
    origin_token: 'tok-late-backfill',
    inbox_policy: { deny_read_paths: ['/backfill'] },
  })
  await n.peer.call('session.unwatch', { session_id: 's-dedup' })
  assert.equal(lastParams.origin_token, '', 'consumed origin_token must not be backfilled')
  assert.deepEqual(lastParams.inbox_policy, { deny_read_paths: ['/orig'] }, 'inbox_policy must not be overwritten after token consumption')
  gate.resolve()
  await Promise.all([consumedCall, lateRetry])

  // 3. Non-inbox sends MUST NEVER store/mutate inbox_policy even if a retry carries origin_token.
  gate = Promise.withResolvers()
  entered = Promise.withResolvers()
  const nonInbox = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-non-inbox',
    text: 'ordinary',
    origin: 'user',
    origin_token: 'tok-non-inbox-1',
  })
  await entered.promise
  const nonInboxRetry = n.peer.call('session.send', {
    session_id: 's-dedup',
    client_msg_id: 'cm-non-inbox',
    text: 'ordinary',
    origin: 'user',
    origin_token: 'tok-non-inbox-2',
    inbox_policy: { deny_read_paths: ['/injected'] },
  })
  await n.peer.call('session.unwatch', { session_id: 's-dedup' })
  assert.equal(lastParams.origin_token, 'tok-non-inbox-1', 'non-inbox send must not refresh origin_token')
  assert.equal(lastParams.inbox_policy, undefined, 'non-inbox send must never receive inbox_policy')
  gate.resolve()
  await Promise.all([nonInbox, nonInboxRetry])
})

test('hello advertises guest_isolation only with assistant and attestGuest calls session.attest_guest', async (t) => {
  const n = await startFakeNode(t, { features: ['guest_isolation'] })
  const rt = createRuntime(minimal({ start: async () => ({ session: { session_id: 's1', status: 'idle' } }), send: async () => {} }), {
    runtime: 'agy', assistant: true, guestIsolation: true, socketPath: n.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => rt.stop())
  await assert.rejects(
    rt.attestGuest({ session_id: 's1', kind: 'meeting_room', tools: ['meeting_say'], guest_token: 'gtok-1', worker_pid: 42 }),
    /not connected/,
  )
  await rt.start()
  await n.ready
  assert.equal(n.hello.caps.assistant, true)
  assert.equal(n.hello.caps.guest_isolation, true)
  await until('runtime received hello features', () => rt.nodeHas('guest_isolation'))

  const res = await rt.attestGuest({ session_id: 's1', kind: 'meeting_room', tools: ['meeting_say', 'meeting_skip'], guest_token: 'gtok-1', worker_pid: 42 })
  assert.deepEqual(res, { ok: true })
  assert.deepEqual(n.guestAttestations, [{ session_id: 's1', kind: 'meeting_room', tools: ['meeting_say', 'meeting_skip'], guest_token: 'gtok-1', worker_pid: 42 }])

  for (const badReply of [{ ok: false }, {}, null]) {
    n.attestGuest = () => badReply
    await assert.rejects(
      rt.attestGuest({ session_id: 's1', kind: 'meeting_room', tools: ['meeting_say'], guest_token: 'gtok-bad', worker_pid: 42 }),
      (err) => err.code === 'guest_attestation_rejected',
    )
  }
  n.attestGuest = () => ({ ok: true })

  for (const bad of [
    null,
    { session_id: '', kind: 'meeting_room', tools: ['meeting_say'], guest_token: 'gtok-1', worker_pid: 42 },
    { session_id: 's1', kind: '', tools: ['meeting_say'], guest_token: 'gtok-1', worker_pid: 42 },
    { session_id: 's1', kind: 'meeting_room', tools: [], guest_token: 'gtok-1', worker_pid: 42 },
    { session_id: 's1', kind: 'meeting_room', tools: [''], guest_token: 'gtok-1', worker_pid: 42 },
    { session_id: 's1', kind: 'meeting_room', tools: ['meeting_say'], guest_token: '', worker_pid: 42 },
    { session_id: 's1', kind: 'meeting_room', tools: ['meeting_say'], guest_token: 'gtok-1', worker_pid: 0 },
  ]) {
    await assert.rejects(rt.attestGuest(bad), TypeError)
  }

  let startSawReady = null
  const holdNode = await startFakeNode(t, { features: ['guest_isolation'] })
  const handshake = Promise.withResolvers()
  const holdRt = createRuntime(minimal({
    start: async () => {
      startSawReady = holdRt.nodeHas('guest_isolation')
      return { session: { session_id: 's-guest-race', status: 'idle' } }
    },
    send: async () => {},
  }), {
    runtime: 'agy-guest-race', assistant: true, guestIsolation: true, socketPath: holdNode.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => holdRt.stop())
  await holdRt.start()
  await holdNode.ready
  holdNode.holdHello = handshake.promise
  holdNode.peer.close()
  await until('second hello pending', () => holdNode.hellos === 2)
  const connecting = [...holdNode.peers].find((p) => !p.closed)
  const startCall = connecting.call('session.start', { session_id: 's-guest-race', guest_policy: { kind: 'meeting_room', tools: ['meeting_say'] }, guest_token: 'gtok-race' })
  await connecting.call('session.unwatch', { session_id: 's-guest-race' })
  assert.equal(startSawReady, null, 'guest session.start must wait until runtime.hello completes')
  handshake.resolve()
  await startCall
  assert.equal(startSawReady, true, 'driver.start must observe negotiated nodeFeatures after hello')

  const noAsstNode = await startFakeNode(t)
  const noAsst = createRuntime(minimal({ start: async () => ({}), send: async () => {} }), {
    runtime: 'toy', assistant: false, guestIsolation: true, socketPath: noAsstNode.path, retryMs: 20, refreshMs: 0,
  })
  t.after(() => noAsst.stop())
  await noAsst.start()
  await noAsstNode.ready
  assert.equal(noAsstNode.hello.caps.guest_isolation, undefined)
})

test('append reports whether items were accepted and unwatched append does not postpone urgent session pushes', async (t) => {
  const n = await startFakeNode(t)
  let releaseCatchup
  let inCatchup = false
  let rev = 1
  const catchup = new Promise((resolve) => { releaseCatchup = resolve })
  const rt = createRuntime(minimal({
    listSessions: async () => [{ session_id: 's1', status: 'idle', rev }],
    cursor: async () => {
      inCatchup = true
      await catchup
      return { seq: 5, history: 'h1' }
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 50, refreshMs: 0 })
  t.after(() => { releaseCatchup?.(); rt.stop() })
  rt.start()
  await n.ready

  // Unwatched session -> returns false.
  assert.equal(rt.append('s1', { items: [{ id: 'i1', seq: 1 }], fromSeq: 0, toSeq: 1, history: 'h1' }), false)

  // Unwatched append must not postpone an already-scheduled urgent sessionsChanged(0) push.
  const beforeLists = n.all('runtime.sessions').length
  rev++
  rt.sessionsChanged(0)
  assert.equal(rt.append('s1', { items: [{ id: 'i1', seq: 1 }], fromSeq: 0, toSeq: 1, history: 'h1' }), false)
  await until('urgent sessions push arrives promptly', () => n.all('runtime.sessions').length > beforeLists, 500)

  // Transcript-only watch -> returns false.
  await n.peer.call('session.watch', { session_id: 's1', transcript: true })
  assert.equal(rt.append('s1', { items: [{ id: 'i2', seq: 2 }], fromSeq: 1, toSeq: 2, history: 'h1' }), false)

  // Live watch while catching up -> held in w.held and returns true.
  const watching = n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  await until('driver is catching up', () => inCatchup)
  assert.equal(rt.append('s1', { items: [{ id: 'i6', seq: 6 }], fromSeq: 5, toSeq: 6, history: 'h1' }), true)
  releaseCatchup()
  await watching
  await until('held item flushed after catch-up', () => n.all('session.items').length === 1)

  // Already-covered seq without update: true -> ignored, returns false.
  assert.equal(rt.append('s1', { items: [{ id: 'i6', seq: 6 }], fromSeq: 5, toSeq: 6, history: 'h1' }), false)

  // Same-seq in-place update with update: true -> accepted, returns true.
  assert.equal(rt.append('s1', { items: [{ id: 'i6', seq: 6, text: 'final' }], fromSeq: 6, toSeq: 6, history: 'h1', update: true }), true)
  await until('in-place update delivered', () => n.all('session.items').length === 2)

  // After unwatch -> returns false again.
  await n.peer.call('session.unwatch', { session_id: 's1' })
  assert.equal(rt.append('s1', { items: [{ id: 'i7', seq: 7 }], fromSeq: 6, toSeq: 7, history: 'h1' }), false)
})

test('append with reset: true emits a lightweight history-reset span without leaking reset on the wire', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal({
    cursor: async () => ({ seq: 20, history: 'h2' }),
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready

  await n.peer.call('session.watch', { session_id: 's1', since_seq: 0 })
  assert.equal(rt.append('s1', { items: [], fromSeq: 20, toSeq: 20, history: 'h2', reset: true }), true)
  await until('lightweight history reset delivered', () => n.all('session.items').length === 1)
  assert.deepEqual(n.all('session.items')[0], {
    session_id: 's1',
    items: [],
    from_seq: 20,
    to_seq: 20,
    history: 'h2',
  })
})

test('session.start receives rpc.cancel signal and runtime.binary_update is advertised when implemented', async (t) => {
  const n = await startFakeNode(t, { cancels: ['session.start'] })
  let startAborted = false
  let updatedPath = ''
  const rt = createRuntime(minimal({
    start: async (_params, _onEarlyId, { signal }) => {
      await new Promise((_resolve, reject) => {
        signal.addEventListener('abort', () => {
          startAborted = true
          reject(signal.reason)
        }, { once: true })
      })
    },
    updateBinary: async ({ path }) => {
      updatedPath = path
      return { ok: true, binary_gen: 1 }
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready

  assert.equal(n.hello.caps.binary_update, true)
  const updated = await n.peer.call('runtime.binary_update', { path: '/opt/new/agy' })
  assert.deepEqual(updated, { ok: true, binary_gen: 1 })
  assert.equal(updatedPath, '/opt/new/agy')

  await assert.rejects(n.peer.call('session.start', { cwd: '/tmp' }, { timeoutMs: 40 }), (err) => err.code === 'timeout')
  await until('driver.start signal aborted by rpc.cancel', () => startAborted)
})

test('session.start strips timeout_ms, clamps huge values, and fires deadline AbortSignal', async (t) => {
  const n = await startFakeNode(t, { cancels: ['session.start'] })
  const calls = []
  const rt = createRuntime(minimal({
    start: async (params, _onEarlyId, ctx) => {
      const entry = { params, timeoutMs: ctx?.timeoutMs, remaining: ctx?.remainingMs?.(), aborted: false, reason: null }
      calls.push(entry)
      await new Promise((resolve) => {
        ctx.signal.addEventListener('abort', () => {
          entry.aborted = true
          entry.reason = ctx.signal.reason
          resolve()
        }, { once: true })
      })
      throw ctx.signal.reason
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready

  // 1. timeout_ms is stripped from driver params and aborts startCtx.signal with code 'timeout'.
  await assert.rejects(
    n.peer.call('session.start', { cwd: '/w/a', timeout_ms: 50 }, { timeoutMs: 5000 }),
    (err) => err?.code === 'timeout',
  )
  assert.equal(calls.length, 1)
  assert.equal(Object.hasOwn(calls[0].params, 'timeout_ms'), false)
  assert.equal(calls[0].timeoutMs, 50)
  assert.ok(calls[0].remaining > 0 && calls[0].remaining <= 50)
  assert.equal(calls[0].aborted, true)
  assert.equal(calls[0].reason?.code, 'timeout')

  // 2. Huge timeout_ms (> 2^31 - 1) is clamped to 2147483647 without overflowing to immediate 1ms abort.
  const warnings = []
  const onWarning = (w) => warnings.push(w)
  process.on('warning', onWarning)
  try {
    const ac = new AbortController()
    const p = n.peer.call('session.start', { cwd: '/w/b', timeout_ms: 1e12 }, { timeoutMs: 5000, signal: ac.signal })
    await until('second start reached driver', () => calls.length === 2)
    await new Promise((resolve) => setTimeout(resolve, 25))
    assert.equal(calls[1].timeoutMs, 2147483647)
    assert.equal(calls[1].aborted, false)
    assert.equal(warnings.filter((w) => w.name === 'TimeoutOverflowWarning').length, 0)
    ac.abort(new Error('cancel-huge'))
    await assert.rejects(p, /cancel-huge/)
    await until('second start cancelled by rpc.cancel', () => calls[1].aborted)
  } finally {
    process.off('warning', onWarning)
  }
})

test('poolsChanged reports worker pools to a node that takes them, again after every connect, and never to one that does not', async (t) => {
  const n = await startFakeNode(t, { features: ['runtime_pools'] })
  const rt = createRuntime(minimal(), { runtime: 'pooled', socketPath: n.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt.stop())
  const full = [{ name: 'shared', limit: 2, busy: 2, waiting: 1 }]
  rt.poolsChanged(full) // before any node: said once one is there
  rt.start()
  await n.ready
  await until('the pools after hello', () => n.last('runtime.pools'))
  assert.deepEqual(n.last('runtime.pools'), { pools: full })
  rt.poolsChanged([{ name: 'shared', limit: 2, busy: 1, waiting: 0 }])
  await until('the freed slot', () => n.last('runtime.pools')?.pools[0].busy === 1)

  const old = await startFakeNode(t) // a node without runtime_pools hears nothing of them
  const rt2 = createRuntime(minimal(), { runtime: 'pooled-old', socketPath: old.path, retryMs: 20, refreshMs: 0 })
  t.after(() => rt2.stop())
  rt2.poolsChanged(full)
  rt2.start()
  await old.ready
  rt2.poolsChanged(full)
  await rt2.sessionsChanged(0)
  await until('a sessions push', () => old.last('runtime.sessions'))
  assert.equal(old.last('runtime.pools'), undefined)
})

test('append and recent accept null arrays without throwing', async (t) => {
  const n = await startFakeNode(t)
  const rt = createRuntime(minimal(), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  assert.deepEqual(rt.recent(null), [])
  await n.peer.call('session.watch', { session_id: 's1' })
  assert.equal(rt.append('s1', { items: null, toSeq: 1, history: 'h' }), true)
  await until('session.items pushed', () => n.last('session.items')?.to_seq === 1)
  assert.deepEqual(n.last('session.items').items, [])
})

test('recent: node keep_sessions via hello and runtime.keep survive age and max caps without consuming quota or fabricating missing rows', async (t) => {
  const day = 86400_000
  const row = (id, ago, running = false) => ({ session_id: id, updated_at: new Date(Date.now() - ago).toISOString(), running })
  const rows = [
    row('s1', 1000),
    row('s2', 2000),
    row('s3', 3000),
    row('s4', 4000),
    row('kept-old', 30 * day),
    row('kept-crowded', 5000),
  ]
  const n = await startFakeNode(t, { keepSessions: ['kept-old', 'kept-deleted'] })
  let rt
  rt = createRuntime({
    listSessions: async () => rt.recent(rows, { days: 7, max: 3 }),
    items: async () => ({ items: [], to_seq: 0 }),
  }, { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('initial list pushed', () => n.all('runtime.sessions').length >= 1)

  assert.equal(rt.kept('kept-old'), true)
  assert.equal(rt.kept('s1'), false)
  // kept-old survives past 7d and max=3 without consuming the 3-row quota; kept-deleted is never fabricated.
  assert.deepEqual(
    n.last('runtime.sessions').sessions.map((r) => r.session_id),
    ['s1', 's2', 's3', 'kept-old'],
  )

  const before = n.all('runtime.sessions').length
  n.setKeep(['kept-old', 'kept-crowded', 'kept-deleted'])
  await until('updated list pushed after runtime.keep', () => n.all('runtime.sessions').length > before)
  assert.deepEqual(
    n.last('runtime.sessions').sessions.map((r) => r.session_id),
    ['s1', 's2', 's3', 'kept-crowded', 'kept-old'],
  )

  // Clearing keep_sessions drops old/crowded kept rows back under the normal window.
  const beforeClear = n.all('runtime.sessions').length
  n.setKeep([])
  await until('list pushed after clearing runtime.keep', () => n.all('runtime.sessions').length > beforeClear)
  assert.deepEqual(
    n.last('runtime.sessions').sessions.map((r) => r.session_id),
    ['s1', 's2', 's3'],
  )
})

test('runtime.sessions skips byte-identical socket writes and resets dedup on hub reconnect and pushNow', async (t) => {
  const n = await startFakeNode(t)
  let listCalls = 0
  let rev = 1
  const rt = createRuntime(minimal({
    listSessions: async () => {
      listCalls++
      return [{ session_id: 's1', status: 'idle', rev }]
    },
  }), { runtime: 'toy', socketPath: n.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('initial list pushed', () => n.all('runtime.sessions').length === 1)

  // Repeated unchanged refreshes listSessions() but write 0 duplicate runtime.sessions frames.
  const callsBefore = listCalls
  rt.sessionsChanged(0)
  await until('unchanged list ran', () => listCalls > callsBefore)
  const callsMid = listCalls
  rt.sessionsChanged(0)
  await until('second unchanged list ran', () => listCalls > callsMid)
  assert.equal(n.all('runtime.sessions').length, 1, 'byte-identical runtime.sessions payload must not be re-written to runtime.sock')

  // A genuine change writes immediately.
  rev = 2
  rt.sessionsChanged(0)
  await until('changed list pushed', () => n.all('runtime.sessions').length === 2)
  assert.equal(n.last('runtime.sessions').sessions[0].rev, 2)

  // Explicit pushNow() resets dedup and writes once even if unchanged.
  await rt.pushNow()
  await until('pushNow forced write', () => n.all('runtime.sessions').length === 3)

  // Hub disconnect -> reconnect resets dedup so the refreshed hub gets the current snapshot.
  n.peer.notify('runtime.hub', { connected: false })
  n.peer.notify('runtime.hub', { connected: true })
  rt.sessionsChanged(0)
  await until('hub reconnect pushed snapshot', () => n.all('runtime.sessions').length === 4)
})

test('hostPids, caps.verify_session, and caps.resolve_call flow across hello, updates, and reconnects', async (t) => {
  const n = await startFakeNode(t)
  const verifyCalls = []
  const resolveCalls = []
  const rt = createRuntime(minimal({
    verifySession: async (params) => {
      verifyCalls.push(params)
      return { active: true, session_id: params.session_id }
    },
    resolveCall: async (params) => {
      resolveCalls.push(params)
      return { session_id: 'desktop-agy-11111111-2222-3333-4444-555555555555', matches: 1 }
    },
  }), {
    runtime: 'antigravity-desktop',
    socketPath: n.path,
    hostPids: [4100, 4100, 1, -5, process.pid],
    retryMs: 20,
    pushDelayMs: 5,
    refreshMs: 0,
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('runtime ready', () => rt.ready)

  assert.deepEqual(n.hello.host_pids, [4100])
  assert.equal(n.hello.caps.verify_session, true)
  assert.equal(n.hello.caps.resolve_call, true)

  // Calling hostPids with the same effective list is a deduped no-op; changing it emits runtime.host_pids.
  assert.equal(rt.hostPids([4100]), false)
  assert.equal(n.all('runtime.host_pids').length, 0)
  assert.equal(rt.hostPids([4200]), true)
  await until('updated host_pids received', () => n.last('runtime.host_pids')?.pids?.[0] === 4200)

  // RPC dispatch for session.verify and session.resolve_call.
  const vres = await n.peer.call('session.verify', { session_id: 'desktop-agy-11111111-2222-3333-4444-555555555555' })
  assert.deepEqual(vres, { active: true, session_id: 'desktop-agy-11111111-2222-3333-4444-555555555555' })
  assert.equal(verifyCalls.length, 1)

  const rres = await n.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: 'abc' })
  assert.deepEqual(rres, { session_id: 'desktop-agy-11111111-2222-3333-4444-555555555555', matches: 1 })
  assert.equal(resolveCalls.length, 1)

  // Clearing hostPids emits an empty list, and reconnecting carries the latest non-empty list in hello.
  assert.equal(rt.hostPids([]), true)
  await until('cleared host_pids received', () => Array.isArray(n.last('runtime.host_pids')?.pids) && n.last('runtime.host_pids').pids.length === 0)
  assert.equal(rt.hostPids([4300]), true)
  await until('restored host_pids received', () => n.last('runtime.host_pids')?.pids?.[0] === 4300)

  const prevHellos = n.hellos
  n.peer.close(new Error('drop for reconnect'))
  await until('reconnected with updated host_pids in hello', () => n.hellos > prevHellos)
  assert.deepEqual(n.hello.host_pids, [4300])
})

test('enforceReadonly advertises caps.enforce_readonly and captures readonlySandbox from hello', async (t) => {
  const sb = ['/usr/bin/sandbox-exec', '-p', '(version 1)']
  const n = await startFakeNode(t, {
    features: ['prefer_running', 'enforce_readonly'],
    readonlySandbox: sb,
  })
  const starts = []
  const rt = createRuntime(minimal({
    start: async (p) => { starts.push(p); return { session: { session_id: 's-ro', status: 'idle' } } },
  }), {
    runtime: 'agy',
    socketPath: n.path,
    enforceReadonly: true,
    retryMs: 20,
    refreshMs: 0,
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('runtime ready', () => rt.ready)

  assert.equal(n.hello.caps.enforce_readonly, true)
  assert.deepEqual(rt.readonlySandbox, sb)
  assert.equal(rt.nodeHas('enforce_readonly'), true)

  const res = await n.peer.call('session.start', { cwd: '/tmp', enforce_readonly: true })
  assert.equal(res.session.session_id, 's-ro')
  assert.equal(starts[0].enforce_readonly, true)
})

test('dataDirChanged republishes identical sessions and retains per-profile send receipts across A->B->A', async (t) => {
  const n = await startFakeNode(t)
  let profile = '/profile/a'
  const sends = []
  const row = { session_id: 'desktop-agy-11111111-2222-4333-8444-555555555555', status: 'idle', cwd: '/w/app' }
  const rt = createRuntime(minimal({
    listSessions: async () => [{ ...row }],
    syncProfile: async () => { rt.dataDirChanged(profile) },
    send: async (p) => { sends.push({ profile, id: p.session_id, key: p.client_msg_id }); return { ok: true } },
  }), {
    runtime: 'antigravity-desktop',
    agent: 'antigravity-desktop',
    dataDir: profile,
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    refreshMs: 0,
  })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('initial list', () => n.all('runtime.sessions').length >= 1)

  // Send on profile A -> delivered once.
  await n.peer.call('session.send', { session_id: row.session_id, text: 'hi', client_msg_id: 'msg-1' })
  assert.equal(sends.length, 1)

  // Switch to profile B with byte-identical session list -> must republish runtime.sessions AND deliver new send to B.
  const listsBefore = n.all('runtime.sessions').length
  profile = '/profile/b'
  assert.equal(rt.dataDirChanged(profile), true)
  rt.listNow()
  await until('profile B republished identical list', () => n.all('runtime.sessions').length > listsBefore)
  await until('runtime.data_dir emitted', () => n.last('runtime.data_dir')?.data_dir === '/profile/b')

  await n.peer.call('session.send', { session_id: row.session_id, text: 'hi', client_msg_id: 'msg-1' })
  assert.equal(sends.length, 2)
  assert.equal(sends[1].profile, '/profile/b')

  // 505 unique sends on profile B must NOT evict profile A's cached receipt (per-profile bounded map).
  for (let i = 0; i < 505; i++) {
    await n.peer.call('session.send', { session_id: row.session_id, text: 'b', client_msg_id: `b-${i}` })
  }
  const sendsAfterB = sends.length
  assert.equal(sendsAfterB, 507)

  // Switch back to profile A: BEFORE A publishes replacement inventory, even a cached receipt MUST reject.
  profile = '/profile/a'
  assert.equal(rt.dataDirChanged(profile), true)
  await assert.rejects(
    n.peer.call('session.send', { session_id: row.session_id, text: 'hi', client_msg_id: 'msg-1' }),
    (err) => err?.code === 'cancelled',
  )
  const listsBeforeA = n.all('runtime.sessions').length
  await rt.listNow()
  await until('profile A republished', () => n.all('runtime.sessions').length > listsBeforeA)

  // After A publishes, A's receipt is STILL preserved (no duplicate native send despite 505 B sends).
  await n.peer.call('session.send', { session_id: row.session_id, text: 'hi', client_msg_id: 'msg-1' })
  assert.equal(sends.length, sendsAfterB)

  // R10-01: suspended syncProfile during A-originated session.send and session.send_unseen while B switches & publishes MUST reject.
  for (const method of ['session.send', 'session.send_unseen']) {
    let releaseSync, syncEntered
    const entered = new Promise((r) => { syncEntered = r })
    const held = new Promise((r) => { releaseSync = r })
    let holdOnce = true
    const origSync = rt
    void origSync
    // Switch to B while syncProfile is held (using a fresh driver hook below).
    let sends2 = 0
    let p2 = '/p/a'
    const n2 = await startFakeNode(t)
    const rt2 = createRuntime(minimal({
      listSessions: async () => [{ ...row }],
      syncProfile: async () => {
        if (holdOnce) { holdOnce = false; syncEntered(); await held }
        rt2.dataDirChanged(p2)
      },
      send: async () => { sends2++; return { ok: true } },
    }), { runtime: 'antigravity-desktop', agent: 'antigravity-desktop', dataDir: p2, socketPath: n2.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
    t.after(() => rt2.stop())
    rt2.start()
    await n2.ready
    await until('rt2 initial list', () => n2.all('runtime.sessions').length >= 1)
    const sendPromise = n2.peer.call(method, { session_id: row.session_id, text: 'a-msg', client_msg_id: `r10-${method}` })
    await entered
    p2 = '/p/b'
    rt2.dataDirChanged(p2)
    const bLists = n2.all('runtime.sessions').length
    await rt2.listNow()
    await until('rt2 B published', () => n2.all('runtime.sessions').length > bLists)
    releaseSync()
    await assert.rejects(sendPromise, (err) => err?.code === 'cancelled')
    assert.equal(sends2, 0, `${method} must NOT deliver A-originated message to profile B`)
    rt2.stop()
  }
})

test('session.archive_guarded rejects without fallback and sendGuard fences syncProfile', async (t) => {
  const row = { session_id: 'desktop-agy-r15-sdk', name: 'r15', status: 'idle', updated_at: 10 }

  // 1. Driver with archive but NO archiveGuarded -> session.archive_guarded rejects with unsupported and NEVER calls archive.
  let plainArchiveCalls = 0
  const n1 = await startFakeNode(t)
  const rt1 = createRuntime(minimal({
    listSessions: async () => [{ ...row }],
    archive: async () => { plainArchiveCalls++; return { ok: true } },
  }), { runtime: 'antigravity-desktop', agent: 'antigravity-desktop', socketPath: n1.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt1.stop())
  rt1.start()
  await n1.ready
  await until('rt1 listed', () => n1.all('runtime.sessions').length >= 1)
  await assert.rejects(
    n1.peer.call('session.archive_guarded', { session_id: row.session_id, retirement_token: 'tok-1' }),
    (err) => err?.code === 'unsupported',
  )
  assert.equal(plainArchiveCalls, 0, 'session.archive_guarded must NEVER fall back to plain archive')
  rt1.stop()

  // 2. Driver with archiveGuarded + captureSendGuard/sendGuardValid.
  let guardedParams = null
  let guardValid = true
  let sendCalls = 0
  let releaseSync, syncEntered
  const entered = new Promise((r) => { syncEntered = r })
  const held = new Promise((r) => { releaseSync = r })
  const n2 = await startFakeNode(t)
  const rt2 = createRuntime(minimal({
    listSessions: async () => [{ ...row }],
    archiveGuarded: async (params, opts) => {
      guardedParams = { params, hasSignal: Boolean(opts?.signal) }
      return { ok: true, native: 'updated' }
    },
    captureSendGuard: () => ({ gen: 1 }),
    sendGuardValid: () => guardValid,
    syncProfile: async () => { syncEntered(); await held },
    send: async () => { sendCalls++; return { ok: true } },
  }), { runtime: 'antigravity-desktop', agent: 'antigravity-desktop', socketPath: n2.path, retryMs: 20, pushDelayMs: 5, refreshMs: 0 })
  t.after(() => rt2.stop())
  rt2.start()
  await n2.ready
  await until('rt2 listed', () => n2.all('runtime.sessions').length >= 1)

  const res = await n2.peer.call('session.archive_guarded', { session_id: row.session_id, retirement_token: 'tok-2' })
  assert.equal(res.ok, true)
  assert.equal(guardedParams?.params?.retirement_token, 'tok-2')
  assert.equal(guardedParams?.hasSignal, true)

  const sp = n2.peer.call('session.send', { session_id: row.session_id, text: 'late', client_msg_id: 'r15-late-1' })
  await entered
  guardValid = false
  releaseSync()
  await assert.rejects(sp, (err) => err?.code === 'cancelled')
  assert.equal(sendCalls, 0, 'invalidated sendGuard during syncProfile must cancel before driver.send')
  rt2.stop()
})

test('an idle probe reads the driver again and checks native activity even when the visible list is empty', async t => {
  const n = await startFakeNode(t)
  let rows = [{ session_id: 's', status: 'idle' }]
  let busy = false
  const rt = createRuntime(minimal({ listSessions: async () => rows, checkIdle: () => !busy }),
    { runtime: 'toy', name: 'Toy', agent: 'claude', socketPath: n.path, retryMs: 20 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('list', () => n.last('runtime.sessions'))
  const check = () => n.peer.call('runtime.check_idle', {})
  assert.deepEqual(await check(), { idle: true })
  for (const patch of [{ status: 'working' }, { status: 'unknown' }, { status: undefined }, { state: 'unknown' },
    { compaction: {} }, { compaction: { state: 'future' } }, { compaction: null },
    { state: null }, { state: false }, { queued: {} }, { subagents: [null] }, { workflows: [null] },
    { workflows: [{ status: 'stalled' }] }, { workflows: [{ status: 'failed', phase_stats: [{ running: 1 }] }] },
    { workflows: [{ status: 'completed', agents: [{ status: 'running' }] }] },
    { background_working: true }, { background_waiting: true }, { pending_switch: {} }, { compaction: { state: 'running' } },
    { workflows: [{ running: true, status: 'completed' }] }, { workflows: [{ status: 'running' }] },
    { workflows: [{ status: 'completed', agents_running: 1 }] }, { workflows: [{ status: 'future' }] },
    { pending_interactions: 1 }, { queued: ['queued'] }, { background: [{}] }, { subagents: [{ running: true }] }]) {
    rows = [{ session_id: 's', status: 'idle', ...patch }]
    assert.deepEqual(await check(), { idle: false })
  }
  rows = [{ session_id: 's', status: 'interrupted', state: '', workflows: [{ status: 'completed', agents: [{ status: 'done' }] }] }]
  assert.deepEqual(await check(), { idle: true })
  for (const state of ['done', 'failed']) {
    rows[0].compaction = { state }
    assert.deepEqual(await check(), { idle: true })
  }
  rows[0].workflows[0].running = true
  assert.deepEqual(await check(), { idle: false })
  rows = null
  assert.deepEqual(await check(), { idle: false })
  rows = []
  busy = true
  assert.deepEqual(await check(), { idle: false })
  busy = false
  assert.deepEqual(await check(), { idle: true })
})
