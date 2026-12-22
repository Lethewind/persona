import assert from 'node:assert/strict'
import { once } from 'node:events'
import { access, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { KiroAcp } from '../lib/acp.js'
import { effortsFor, normalizeCwd } from '../lib/catalog.js'
import { stateHome } from '../lib/identity.js'
import { addItem, reconcileReplay, toolName, transcript } from '../lib/items.js'
import { childEnv, createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const usageFeatures = ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions', 'usage_windows']
const sessionText = (sessionUpdate, text) => ({ sessionUpdate, content: { type: 'text', text } })
const effortCatalog = {
  models: [
    { model_id: 'claude-opus-5.5', model_name: 'Claude Opus 5.5' },
    { model_id: 'claude-opus-4.6', model_name: 'Claude Opus 4.6' },
    { model_id: 'gpt-5.6-sol', model_name: 'GPT-5.6 Sol' },
    { model_id: 'claude-haiku-4.5', model_name: 'Claude Haiku 4.5' },
  ],
  default_model: 'auto',
}
const effortEnv = { KIRO_TEST_MODELS: JSON.stringify(effortCatalog) }
// Windows keeps a worker's cwd locked for a moment after the process exits.
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function seedSession(storage, cwd, extra = {}, updates = []) {
  await writeFile(join(storage, 'native-seeded.json'), JSON.stringify({
    info: { sessionId: 'native-seeded', cwd, updatedAt: new Date().toISOString() }, updates, ...extra,
  }))
  return { session_id: 'kiro-native-seeded' }
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-test-'))
  const storage = join(root, 'state')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true, ...(options.features ? { features: options.features } : {}) })
  const env = { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, ...options.env }
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({
      bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140, sessionsDir: storage,
    })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  return { node, cwd, storage, env, restart, call: (method, params) => node.peer.call(method, params) }
}

test('discovery only marks a saved identity claimed by that session as started by Persona', async (t) => {
  const { cwd, storage, restart, call } = await setup(t)
  const identities = join(storage, 'identities')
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
  assert.deepEqual(flags, { 'persona-start': true, 'kiro-native-b': false })
  const items = async (session_id) => (await call('session.items', { session_id })).items
  assert.equal((await items('persona-start'))[0].text, 'native-a')
  assert.equal((await items('kiro-native-b'))[0].text, 'native-b')
})

test('launch, stream, page, deduplicate and recover across node reconnect and companion restart', async (t) => {
  const { node, cwd, restart, call } = await setup(t)
  assert.equal(node.hello.runtime, 'kiro')
  assert.equal(node.hello.launchers[0].name, 'kiro')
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
  await assert.rejects(call('session.items', { session_id: 'kiro-unknown' }), { code: 'not_found' })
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
  const stop = KiroAcp.prototype.stop
  let failCleanup = true
  t.mock.method(KiroAcp.prototype, 'stop', function () {
    if (failCleanup) {
      failCleanup = false
      return Promise.reject(new Error('Could not stop the first worker'))
    }
    return stop.call(this)
  })
  await assert.rejects(call('session.items', session), /Kiro ACP session\/load failed/)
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
  // Kiro's permission toolCall has no kind; the card must use the earlier tool_call's kind, not the title.
  const expectedTool = toolName({ kind: 'execute' })
  assert.notEqual(expectedTool, toolName({ title: 'Echo' }))
  assert.ok(node.asked.every((i) => i.tool_name === expectedTool), JSON.stringify(node.asked.map((i) => i.tool_name)))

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

test('permission approvals map to allow once and denials to reject once, never allow always', async (t) => {
  const { node, cwd, call } = await setup(t)
  const start = async () => ({ session_id: (await call('session.start', { cwd })).session.session_id })
  const [allow, deny] = await Promise.all([start(), start()])
  node.resolve = (ix) => ({ allow: ix.session_id === allow.session_id })
  await Promise.all([allow, deny].map((s) => call('session.send', { ...s, text: 'permission' })))
  const replyText = async (s) => (await call('session.items', s)).items.filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text
  await until('permission outcomes', async () => await replyText(allow) === 'once' && await replyText(deny) === 'deny')
  assert.equal(await replyText(allow), 'once')
  assert.equal(await replyText(deny), 'deny')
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

test('missing Kiro executable rejects startup and cleans up without a close event', { timeout: 3_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-missing-'))
  t.after(() => removeRoot(root))
  const bin = join(root, 'missing-kiro')
  const worker = new KiroAcp({ bin })
  // Some spawn failures may never deliver close to the transport.
  worker.child.removeAllListeners('close')
  const failed = assert.rejects(worker.initialize(), /Kiro ACP disconnected/)
  await worker.stop()
  assert.equal(worker.closed, true)
  assert.equal(worker.pending.size, 0)
  await Promise.all([failed, worker.exited, worker.drained])
  const runtime = createKiroRuntime({ bin, env: { ...process.env, KIRO_PERSONA_STATE: root } })
  await assert.rejects(runtime.start(), /Kiro CLI could not list sessions/)
  await runtime.stop()
})

test('ended or destroyed stdin rejects new calls without leaving a pending request', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-input-'))
  const workers = []
  t.after(async () => {
    for (const worker of workers) await worker.stop()
    await removeRoot(root)
  })
  for (const closeInput of ['end', 'destroy']) {
    const worker = new KiroAcp({ bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root } })
    workers.push(worker)
    await worker.initialize()
    worker.child.stdin[closeInput]()
    await assert.rejects(worker.call('session/list', {}, 0), /Kiro ACP disconnected/)
    assert.equal(worker.pending.size, 0)
    await worker.stop()
  }
})

test('an asynchronous pipe write failure rejects a call before worker exit', {
  skip: process.platform === 'win32', timeout: 5_000,
}, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-pipe-'))
  const worker = new KiroAcp({
    bin: fixture, cwd: root,
    env: { ...process.env, KIRO_TEST_STATE: root, KIRO_TEST_CLOSE_STDIN_AFTER_LIST: '1' },
  })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  await worker.initialize()
  await assert.rejects(worker.call('session/list', {}), /Kiro ACP session\/list failed \(-32601\)/)
  assert.equal(worker.child.stdin.writable, true)
  await assert.rejects(worker.call('session/list', {}, 0), /Kiro ACP disconnected/)
  assert.equal(worker.pending.size, 0)
  assert.equal(worker.child.exitCode, null)
  assert.equal(worker.child.signalCode, null)
  assert.equal(worker.writable, false)
})

test('a failed prompt write ends the turn and retains its failure across reload', {
  skip: process.platform === 'win32',
}, async (t) => {
  const { node, cwd, call } = await setup(t, { features: usageFeatures })
  const { session } = await call('session.start', { cwd, prompt: 'close input' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('last successful reply', async () => (await read()).at(-1)?.text === 'input closed')
  await until('usage response after input closed', () => node.last('usage.windows'))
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
  const root = await mkdtemp(join(tmpdir(), 'kiro-permission-'))
  const permissions = []
  const worker = new KiroAcp({
    bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root },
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
  const root = await mkdtemp(join(tmpdir(), 'kiro-exit-'))
  t.after(() => removeRoot(root))
  const worker = new KiroAcp({
    bin: fixture, cwd: root,
    env: { ...process.env, KIRO_TEST_STATE: root, KIRO_TEST_EXIT_AFTER_LIST: '1' },
  })
  await worker.initialize()
  worker.child.removeAllListeners('close')
  worker.child.stdout.pause()
  const exit = once(worker.child, 'exit')
  const reply = worker.call('session/list', {})
  const stop = worker.stop()
  // Defer reads until after exit to exercise data still buffered in stdout.
  assert.deepEqual(await exit, [0, null])
  worker.child.stdout.resume()
  await assert.rejects(reply, /Kiro ACP session\/list failed \(-32601\)/)
  await stop
  await worker.drained
  assert.equal(worker.closed, true)
  assert.equal(worker.child.stdout.destroyed, true)
  assert.equal(worker.child.stderr.destroyed, true)
})

test('consecutive Kiro message IDs live-stream the full text and clear it at the turn boundary', async (t) => {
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

test('a failed CLI session listing rejects history and a later scan recovers', async (t) => {
  const { cwd, storage, env, call } = await setup(t)
  await writeFile(join(storage, 'native-seeded.json'), JSON.stringify({
    info: { sessionId: 'native-seeded', cwd, updatedAt: '2025-01-01T00:00:00.000Z' }, updates: [],
  }))
  env.KIRO_TEST_LIST_FAIL = '1'
  await until('a scan observes the listing failure', async () => {
    try {
      await call('sessions.history', { since: new Date(0).toISOString() })
      return false
    } catch {
      return true
    }
  })
  delete env.KIRO_TEST_LIST_FAIL
  await until('recovered listing', async () => {
    const { rows } = await call('sessions.history', { since: new Date(0).toISOString() })
    return rows.some((r) => r.session_id === 'kiro-native-seeded')
  })
})

test('numeric Unix timestamps, millisecond strings, and the Kiro state home resolve accurately', async (t) => {
  assert.equal(stateHome({ USERPROFILE: 'C:\\Users\\example', KIRO_PERSONA_STATE: 'custom-kiro' }), resolve('custom-kiro'))
  assert.equal(stateHome({ USERPROFILE: 'C:\\Users\\example' }), join('C:\\Users\\example', '.persona', 'kiro-runtime'))
  assert.equal(stateHome({ HOME: '/Users/example', KIRO_PERSONA_STATE: '   ' }), join('/Users/example', '.persona', 'kiro-runtime'))
  const { cwd, storage, call } = await setup(t)
  await writeFile(join(storage, 'num-sec.json'), JSON.stringify({
    info: { sessionId: 'num-sec', cwd, updatedAt: 1700000000.5 }, updates: [],
  }))
  await writeFile(join(storage, 'str-ms.json'), JSON.stringify({
    info: { sessionId: 'str-ms', cwd, updatedAt: '1700000005000' }, updates: [],
  }))
  const { rows } = await call('sessions.history', { since: new Date(0).toISOString() })
  const byId = Object.fromEntries(rows.map((r) => [r.session_id, r.updated_at]))
  assert.equal(byId['kiro-num-sec'], '2023-11-14T22:13:20.500Z')
  assert.equal(byId['kiro-str-ms'], '2023-11-14T22:13:25.000Z')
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
  const session = { session_id: 'kiro-ancient-history' }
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

test('a loaded idle worker arms an idle timer and its exit clears it', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-idle-'))
  const storage = join(root, 'state')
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

  const loadedWorkers = []
  const origCall = KiroAcp.prototype.call
  t.mock.method(KiroAcp.prototype, 'call', async function (method, params, timeout) {
    const result = await origCall.call(this, method, params, timeout)
    if (method === 'session/load') loadedWorkers.push(this)
    return result
  })

  const runtime = createKiroRuntime({
    bin: fixture, socketPath: node.path,
    env: { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage },
    retryMs: 20, scanMs: 60_000, idleMs: IDLE_MS,
  })
  t.after(async () => {
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)

  const seeded = await seedSession(storage, cwd)
  await node.peer.call('session.items', seeded)
  assert.equal(timers.length, 1, 'loaded idle session should arm an idle timer')
  assert.equal(timers[0].cleared, false)
  const worker = loadedWorkers.at(-1)
  worker.child.kill('SIGKILL')
  await worker.drained
  assert.equal(timers[0].cleared, true, 'exited worker must clear its pending idle timer')
})

test('KiroAcp handles repeated stdin errors and stdout/stderr stream errors without crashing', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-stream-err-'))
  const worker = new KiroAcp({ bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root } })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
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

test('KiroAcp retires worker and fails pending calls when stdin.write throws synchronously', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-sync-write-'))
  const worker = new KiroAcp({ bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root } })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  await worker.initialize()

  let writes = 0
  worker.child.stdin.write = () => {
    if (++writes === 1) return true
    throw new Error('sync EPIPE')
  }
  const pending = worker.call('test/pending', {}, 10_000)
  const failing = worker.call('test/failing', {}, 10_000)

  await assert.rejects(failing, /Kiro ACP disconnected/)
  await assert.rejects(pending, /Kiro ACP disconnected/)
  assert.equal(worker.writable, false)
  await worker.drained
})

test('KiroAcp retires worker and fails pending calls when stdin.write callback reports an error', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-cb-write-'))
  const worker = new KiroAcp({ bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root } })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  await worker.initialize()

  let writes = 0
  worker.child.stdin.write = (_line, cb) => {
    if (++writes === 1) return true
    queueMicrotask(() => cb?.(new Error('async EPIPE')))
    return false
  }
  const pending = worker.call('test/pending', {}, 10_000)
  const failing = worker.call('test/failing', {}, 10_000)

  await assert.rejects(failing, /Kiro ACP disconnected/)
  await assert.rejects(pending, /Kiro ACP disconnected/)
  assert.equal(worker.writable, false)
  await worker.drained
})

test('KiroAcp retires worker and fails pending calls on stdout error event', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-stdout-err-'))
  const worker = new KiroAcp({ bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root } })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  await worker.initialize()

  worker.child.stdin.write = () => true
  const pending = worker.call('test/pending', {}, 10_000)
  worker.child.stdout.emit('error', Object.assign(new Error('stdout EIO'), { code: 'EIO' }))

  assert.equal(worker.writable, false)
  await assert.rejects(pending, /Kiro ACP disconnected/)
  await worker.drained
})

test('failed initial prompt during session.start does not poison client_msg_id in startClients', async (t) => {
  const origCall = KiroAcp.prototype.call
  let failFirstNew = true
  let failedNativeId
  let storageDir
  t.mock.method(KiroAcp.prototype, 'call', async function (method, params, timeout) {
    const result = await origCall.call(this, method, params, timeout)
    if (method === 'session/new' && failFirstNew) {
      failFirstNew = false
      failedNativeId = result.sessionId
      // Persist a native session whose first session/load fails, and end stdin so begin() must reload and fails.
      await writeFile(join(storageDir, `${result.sessionId}.json`), JSON.stringify({
        info: { sessionId: result.sessionId, cwd: params.cwd, updatedAt: new Date().toISOString() },
        updates: [],
        failLoad: true,
      }))
      this.child.stdin.end()
    }
    return result
  })

  const { cwd, storage, call } = await setup(t)
  storageDir = storage

  // Ending stdin races the start's own disconnect check: the start fails either there or when
  // begin() has to reload. Both fail before the client ID is recorded, which is what this checks.
  await assert.rejects(
    call('session.start', { cwd, prompt: 'initial prompt', client_msg_id: 'start-retry-msg' }),
    /Kiro ACP (session\/load failed|disconnected during startup)/,
  )

  // Rediscover the unprompted native session via scan.
  await call('sessions.history', { since: new Date(0).toISOString() })

  // Retrying session.start with the same client_msg_id must start cleanly and deliver the initial prompt.
  const retried = await call('session.start', { cwd, prompt: 'initial prompt', client_msg_id: 'start-retry-msg' })
  assert.notEqual(retried.session.session_id, `kiro-${failedNativeId}`, 'retry must not return the failed unprompted session')
  await until(
    'retried initial prompt delivered',
    async () => (await call('session.items', { session_id: retried.session.session_id })).items.at(-1)?.text === 'echo: initial prompt',
  )
})

test('a failed overlapping scan clears rescanning instead of permanently poisoning later overlapping scans', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-rescan-'))
  const storage = join(root, 'state')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })
  const env = { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage }

  const runtime = createKiroRuntime({
    bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 60_000, idleMs: 60_000,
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

  // Case 1: Both an in-flight scan and its immediate follow-up fail, then Kiro recovers.
  env.KIRO_TEST_LIST_FAIL = '1'
  const fail1 = history()
  await syncOrdered()
  const fail2 = history()
  await syncOrdered()
  await assert.rejects(fail1, /Kiro CLI could not list sessions/)
  await assert.rejects(fail2, /Kiro CLI could not list sessions/)
  delete env.KIRO_TEST_LIST_FAIL

  // After recovery, a fresh overlapping pair of scans must both succeed (no stale failure cached in rescanning).
  const ok1 = history()
  const ok2 = history()
  await syncOrdered()
  const [res1, res2] = await Promise.all([ok1, ok2])
  assert.ok(res1.rows.some((r) => r.session_id === 'kiro-native-seeded'))
  assert.ok(res2.rows.some((r) => r.session_id === 'kiro-native-seeded'))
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
    ['kiro-dated-old'],
    'undated sessions must be excluded from history until a real timestamp is reported',
  )

  const recentListed = node.last('runtime.sessions')?.sessions ?? []
  assert.equal(recentListed.some((r) => r.session_id === 'kiro-undated-missing'), false)
  assert.equal(recentListed.some((r) => r.session_id === 'kiro-undated-invalid'), false)

  // A subsequent scan reporting the real persisted timestamp must populate s.updated and replay fallbackTs.
  await writeFile(missingFile, JSON.stringify({
    info: { sessionId: 'undated-missing', cwd, updatedAt: recoveredTs },
    updates: [sessionText('user_message_chunk', 'historical prompt')],
  }))

  const afterRecovery = await call('sessions.history', { since: new Date(0).toISOString() })
  const recoveredRow = afterRecovery.rows.find((r) => r.session_id === 'kiro-undated-missing')
  assert.ok(recoveredRow, 'session must appear in history once a real updatedAt is scanned')
  assert.equal(recoveredRow.updated_at, recoveredTs)

  const { items } = await call('session.items', { session_id: 'kiro-undated-missing' })
  assert.equal(items.length, 1)
  assert.equal(items[0].ts, recoveredTs)

  // Locally created sessions must still receive a current updated_at timestamp.
  const beforeStart = Date.now()
  const { session: created } = await call('session.start', { cwd })
  assert.ok(Number.isFinite(Date.parse(created.updated_at)))
  assert.ok(Date.parse(created.updated_at) >= beforeStart - 1000)
})

test('normalizeCwd strips the extended-length prefix and converts UNC paths', () => {
  assert.equal(normalizeCwd('\\\\?\\C:\\a\\b'), resolve('C:\\a\\b'))
  assert.equal(normalizeCwd('\\\\?\\UNC\\server\\share\\x'), resolve('\\\\server\\share\\x'))
  assert.equal(normalizeCwd('D:\\plain\\path'), resolve('D:\\plain\\path'))
})

test('v3 sessions are not discovered and never appear in runtime sessions', async (t) => {
  const { node, cwd, storage, call } = await setup(t)
  for (const [sessionId, source] of [['native-v2', 'v2'], ['native-v3', 'v3']]) {
    await writeFile(join(storage, sessionId + '.json'), JSON.stringify({
      info: { sessionId, cwd, updatedAt: new Date().toISOString(), source },
      updates: [sessionText('user_message_chunk', sessionId)],
    }))
  }
  // The SDK's default until is now, exclusive, which leaves out a session updated in this very millisecond: pass an
  // until just past now (the node always passes one).
  const { rows } = await call('sessions.history', { since: new Date(0).toISOString(), until: new Date(Date.now() + 1).toISOString() })
  assert.deepEqual(rows.map((row) => row.session_id), ['kiro-native-v2'])
  await until('runtime sessions push', () =>
    (node.last('runtime.sessions')?.sessions ?? []).some((row) => row.session_id === 'kiro-native-v2'))
  const listed = node.last('runtime.sessions').sessions
  assert.equal(listed.some((row) => row.session_id === 'kiro-native-v3'), false)
  assert.equal(listed.some((row) => row.session_id === 'kiro-native-v2'), true)
})

test('initialize accepts Kiro capabilities without session listing and ignores private notifications', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-capabilities-'))
  const worker = new KiroAcp({ bin: fixture, cwd: root, env: { ...process.env, KIRO_TEST_STATE: root } })
  t.after(async () => {
    await worker.stop()
    await removeRoot(root)
  })
  const capabilities = await worker.initialize()
  assert.deepEqual(capabilities, { loadSession: true, sessionCapabilities: {} })
  // The fixture emits `_kiro.dev/subagent/list_update` after initialize; a later
  // request must still be answered normally.
  const { sessionId } = await worker.call('session/new', { cwd: root, mcpServers: [] })
  assert.match(sessionId, /^[a-zA-Z0-9_-]+$/)
})

test('childEnv removes Kiro session variables and preserves proxy settings', () => {
  const env = {
    HTTP_PROXY: 'http://proxy.example:3128', KIRO_PERSONA_STATE: 'state',
    KIRO_SESSION_ID: 'session', KIRO_CLI_IS_CHILD_PROCESS: '1', KIRO_CLI_ACP_CLIENT_NAME: 'client',
    KIRO_FEED_FILE: 'feed', KIRO_TURN_MARKER_DIR: 'markers', KIRO_TUI_WIDTH: '80',
  }
  const next = childEnv(env)
  for (const key of ['KIRO_SESSION_ID', 'KIRO_CLI_IS_CHILD_PROCESS', 'KIRO_CLI_ACP_CLIENT_NAME',
    'KIRO_FEED_FILE', 'KIRO_TURN_MARKER_DIR', 'KIRO_TUI_WIDTH']) {
    assert.equal(next[key], undefined)
  }
  assert.equal(next.HTTP_PROXY, env.HTTP_PROXY)
  assert.equal(next.KIRO_PERSONA_STATE, 'state')
  assert.equal(env.KIRO_SESSION_ID, 'session')
})

test('a failed CLI listing rejects startup without leaving a worker behind', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-list-fail-'))
  const storage = join(root, 'state')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  let runtime
  let retry
  t.after(async () => {
    await retry?.stop()
    await runtime?.stop()
    await removeRoot(root)
  })
  const node = await startFakeNode(t, { strict: true })
  const env = { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_LIST_FAIL: '1' }
  runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 60_000 })
  await assert.rejects(runtime.start(), /Kiro CLI could not list sessions/)
  await runtime.stop()
  assert.equal(node.hellos, 0, 'a failed startup must not connect to the node')

  // With the failure removed, a fresh runtime on the same state starts normally.
  delete env.KIRO_TEST_LIST_FAIL
  retry = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 60_000 })
  await retry.start()
  await until('runtime hello', () => node.hellos > 0)
})

test('the launcher lists Kiro models and offers Launcher default and Allow all', async (t) => {
  const { node } = await setup(t)
  assert.deepEqual(node.hello.launchers, [{
    name: 'kiro', agent: 'kiro', display_name: 'Kiro CLI', prompt_optional: true, assistant: true,
    permission_modes: ['default', 'bypassPermissions'],
    models: [
      { id: 'auto', name: 'auto', default: true, context_window: 1000000 },
      { id: 'model-a', name: 'Model A', default: false, context_window: 200000 },
      { id: 'model-b', name: 'Model B', default: false, context_window: 986000 },
    ],
  }])
  assert.equal(node.hello.caps.modes, true)
  assert.equal(node.hello.caps.model, true)
  assert.equal(node.hello.caps.models, true)
})

test('the effort table lists the levels each Kiro model accepts', () => {
  const five = ['low', 'medium', 'high', 'xhigh', 'max']
  const four = ['low', 'medium', 'high', 'max']
  for (const id of ['claude-opus-5.5', 'claude-opus-5', 'claude-opus-4.8', 'claude-opus-4.7',
    'claude-sonnet-5.5', 'claude-sonnet-5', 'gpt-5.6-terra', 'gpt-5.6-sol', 'gpt-5.6-luna']) {
    assert.deepEqual(effortsFor(id), five, id)
  }
  for (const id of ['claude-opus-4.6', 'claude-sonnet-4.6']) assert.deepEqual(effortsFor(id), four, id)
  for (const id of ['auto', 'claude-haiku-4.5', 'grok-code-fast-1', 'kimi-k2', 'amazon-ergo', '', undefined]) {
    assert.equal(effortsFor(id), undefined, String(id))
  }
})

test('a failed model listing keeps startup working with the default launcher model', async (t) => {
  const { node, env, restart } = await setup(t)
  env.KIRO_TEST_MODELS_FAIL = '1'
  await restart()
  assert.deepEqual(node.hello.launchers[0].permission_modes, ['default', 'bypassPermissions'])
  assert.deepEqual(node.hello.launchers[0].models, [{ id: 'auto', name: 'auto', default: true }])
})

test('the launcher lists efforts only on models that accept them', async (t) => {
  const { node } = await setup(t, { env: effortEnv })
  const models = node.hello.launchers[0].models
  const byId = Object.fromEntries(models.map((model) => [model.id, model]))
  assert.deepEqual(byId['claude-opus-5.5'].efforts, ['low', 'medium', 'high', 'xhigh', 'max'])
  assert.deepEqual(byId['claude-opus-4.6'].efforts, ['low', 'medium', 'high', 'max'])
  assert.deepEqual(byId['gpt-5.6-sol'].efforts, ['low', 'medium', 'high', 'xhigh', 'max'])
  assert.equal('efforts' in byId.auto, false)
  assert.equal('efforts' in byId['claude-haiku-4.5'], false)
})

test('a requested model is switched through ACP while an effort it does not list is ignored', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', {
    cwd, model: 'model-b', effort: 'high', permission_mode: 'bypassPermissions',
  })
  assert.equal(session.model, 'model-b')
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which model' })
  await until('switched model reply', async () => (await read()).at(-1)?.text === 'model: model-b')
  assert.equal((await call('session.items', { session_id: session.session_id })).items.at(-1).text, 'model: model-b')
  await call('session.send', { session_id: session.session_id, text: 'which effort' })
  await until('ignored effort reply', async () => (await read()).at(-1)?.text === 'effort: none')
  assert.equal((await read()).at(-1).text, 'effort: none')
})

test('start passes --effort when the session model accepts the chosen level', async (t) => {
  const { node, cwd, call } = await setup(t, { env: effortEnv })
  const { session } = await call('session.start', {
    cwd, model: 'claude-opus-5.5', effort: 'xhigh', permission_mode: 'bypassPermissions',
  })
  assert.equal(session.model, 'claude-opus-5.5')
  assert.equal(session.effort, 'xhigh')
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session.session_id)
  await until('row reports effort', () => row()?.effort === 'xhigh')
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which effort' })
  await until('effort reply', async () => (await read()).at(-1)?.text === 'effort: xhigh')
  assert.equal((await read()).at(-1).text, 'effort: xhigh')
})

test('start ignores an effort the model does not list and models without efforts', async (t) => {
  const { cwd, call } = await setup(t, { env: effortEnv })
  for (const request of [
    { model: 'claude-opus-4.6', effort: 'xhigh' },
    { model: 'claude-haiku-4.5', effort: 'high' },
    { model: 'claude-opus-5.5', effort: 'ultra' },
    { model: 'claude-opus-5.5' },
  ]) {
    const { session } = await call('session.start', { cwd, ...request, permission_mode: 'bypassPermissions' })
    const label = JSON.stringify(request)
    assert.equal(session.effort, undefined, label)
    const read = async () => (await call('session.items', { session_id: session.session_id })).items
    await call('session.send', { session_id: session.session_id, text: 'which effort' })
    await until(`ignored effort reply ${label}`, async () => (await read()).at(-1)?.text === 'effort: none')
    assert.equal((await read()).at(-1).text, 'effort: none', label)
  }
})

test('switching to a model without levels clears the session effort', async (t) => {
  const { node, cwd, call } = await setup(t, { env: effortEnv })
  const { session } = await call('session.start', {
    cwd, model: 'claude-opus-5.5', effort: 'xhigh', permission_mode: 'bypassPermissions',
  })
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session.session_id)
  await until('row reports effort', () => row()?.effort === 'xhigh')
  await call('session.modes', { session_id: session.session_id, model: 'claude-haiku-4.5' })
  await until('effort cleared for a model without levels', () =>
    row()?.model === 'claude-haiku-4.5' && row()?.effort === undefined)
  assert.equal('effort' in row(), false)
})

test('a chosen effort is applied again when the session worker is loaded again', async (t) => {
  const { cwd, call } = await setup(t, { env: effortEnv })
  const stopped = []
  const stop = KiroAcp.prototype.stop
  t.mock.method(KiroAcp.prototype, 'stop', function () {
    stopped.push(this)
    return stop.call(this)
  })
  const { session } = await call('session.start', {
    cwd, model: 'gpt-5.6-sol', effort: 'medium', permission_mode: 'bypassPermissions',
  })
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which effort' })
  await until('effort reply', async () => (await read()).at(-1)?.text === 'effort: medium')
  await until('idle worker retired', () => stopped.length > 0)
  await call('session.send', { session_id: session.session_id, text: 'which effort' })
  await until('effort after reload', async () => (await read()).at(-1)?.text === 'effort: medium')
  assert.equal((await read()).at(-1).text, 'effort: medium')
})

test('changing effort in a running chat is refused and leaves the session unchanged', async (t) => {
  const { node, cwd, call } = await setup(t, { env: effortEnv })
  const { session } = await call('session.start', {
    cwd, model: 'claude-opus-5.5', effort: 'high', permission_mode: 'bypassPermissions',
  })
  assert.equal(session.effort, 'high')
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session.session_id)
  await until('row reports effort', () => row()?.effort === 'high')
  await assert.rejects(
    call('session.modes', { session_id: session.session_id, effort: 'low', permission_mode: 'default' }),
    (error) => error.code === 'unsupported' && /starting a session/i.test(error.message),
  )
  assert.equal(row().effort, 'high')
  assert.equal(row().permission_mode, 'bypassPermissions')
  await call('session.modes', { session_id: session.session_id, effort: 'high' })
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which effort' })
  await until('effort unchanged', async () => (await read()).at(-1)?.text === 'effort: high')
  assert.equal((await read()).at(-1).text, 'effort: high')
})

test('an empty effort in session.modes is ignored while permission and model switches still apply', async (t) => {
  const { node, cwd, call } = await setup(t, { env: effortEnv })
  const { session } = await call('session.start', {
    cwd, model: 'claude-opus-5.5', effort: 'high', permission_mode: 'bypassPermissions',
  })
  assert.equal(session.effort, 'high')
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session.session_id)
  await until('row reports effort', () => row()?.effort === 'high')
  await call('session.modes', { session_id: session.session_id, effort: '', permission_mode: 'default' })
  await until('permission mode switched with empty effort', () => row()?.permission_mode === 'default')
  assert.equal(row().effort, 'high')
  await call('session.modes', { session_id: session.session_id, effort: '', model: 'gpt-5.6-sol' })
  await until('model switched with empty effort', () => row()?.model === 'gpt-5.6-sol')
  assert.equal(row().effort, 'high')
  for (const effort of ['low', 123]) {
    await assert.rejects(
      call('session.modes', { session_id: session.session_id, effort, permission_mode: 'bypassPermissions' }),
      (error) => error.code === 'unsupported' && /starting a session/i.test(error.message),
      `effort ${JSON.stringify(effort)}`,
    )
  }
  assert.equal(row().permission_mode, 'default')
  assert.equal(row().effort, 'high')
})

test('an unknown requested model is never sent and keeps the session on Kiro\'s default', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, model: 'nope' })
  assert.equal(session.model, 'auto')
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which model' })
  await until('default model reply', async () => (await read()).at(-1)?.text === 'model: auto')
  await call('session.send', { session_id: session.session_id, text: 'set model calls' })
  await until('no set_model request', async () => (await read()).at(-1)?.text === 'calls: 0')
  await call('session.send', { session_id: session.session_id, text: 'hello' })
  await until('conversation continues', async () => (await read()).at(-1)?.text === 'echo: hello')
})

test('Kiro workers start on the v2 ACP engine, where session/set_model works', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which engine' })
  await until('engine reply', async () => (await read()).at(-1)?.text === 'engine: v2')
})

test('starting with a model still succeeds when Kiro cannot switch models', async (t) => {
  const { cwd, env, call } = await setup(t)
  env.KIRO_TEST_NO_SET_MODEL = '1'
  const { session } = await call('session.start', { cwd, model: 'model-b' })
  assert.equal(session.model, 'auto')
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which model' })
  await until('unsupported switch reply', async () => (await read()).at(-1)?.text === 'model: auto')
})

test('Allow all answers each permission request with Allow once and never asks the hub', async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, permission_mode: 'bypassPermissions' })
  const asked = node.asked.length
  await call('session.send', { session_id: session.session_id, text: 'permission' })
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await until('automatic allow', async () => (await read()).at(-1)?.text === 'once')
  assert.equal((await read()).at(-1)?.text, 'once')
  assert.equal(node.asked.length, asked)
})

test('session.modes can return a session to Kiro\'s own approval cards', async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, permission_mode: 'bypassPermissions' })
  await call('session.modes', { session_id: session.session_id, permission_mode: 'default' })
  const asked = node.asked.length
  node.resolve = () => ({ allow: true })
  await call('session.send', { session_id: session.session_id, text: 'permission' })
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await until('approval card', () => node.asked.length === asked + 1)
  await until('approval reply', async () => (await read()).at(-1)?.text === 'once')
})

test('session.modes rejects a permission mode Kiro cannot offer', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  await assert.rejects(
    call('session.modes', { session_id: session.session_id, permission_mode: 'plan' }),
    { code: 'unsupported' },
  )
})

test('session.modes switches the model and the session row reports it', async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  await call('session.modes', { session_id: session.session_id, model: 'model-a' })
  await until('row reports the model', () =>
    node.last('runtime.sessions')?.sessions.find((row) => row.session_id === session.session_id)?.model === 'model-a')
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'which model' })
  await until('switched model reply', async () => (await read()).at(-1)?.text === 'model: model-a')
  assert.equal((await read()).at(-1)?.text, 'model: model-a')
})

test('a completed turn reports context usage and a model switch keeps the window that produced it', async (t) => {
  const { node, cwd, call } = await setup(t, { env: { KIRO_TEST_CONTEXT_USAGE: '1.46' } })
  const { session } = await call('session.start', { cwd, model: 'model-a', prompt: 'first' })
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session.session_id)
  await until('context usage after the turn', () => row()?.context_tokens === 2920)
  assert.equal(row().context_window, 200000)
  await call('session.modes', { session_id: session.session_id, model: 'model-b' })
  await until('row reports the switched model', () => row()?.model === 'model-b')
  assert.equal(row().context_tokens, 2920)
  assert.equal(row().context_window, 200000)
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'second' })
  await until('second reply', async () => (await read()).some((item) => item.text === 'echo: second'))
  await until('new usage uses the new model', () => row()?.context_window === 986000)
  assert.equal(row().context_tokens, 14396)
})

test('reopening a saved conversation restores the last context usage from Kiro\'s session file', async (t) => {
  const { node, cwd, call, restart } = await setup(t, { env: { KIRO_TEST_CONTEXT_USAGE: '1.46' } })
  const { session } = await call('session.start', { cwd, prompt: 'first' })
  const id = session.session_id
  const read = async () => (await call('session.items', { session_id: id })).items
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === id)
  await until('reply', async () => (await read()).at(-1)?.text === 'echo: first')
  await until('live context usage', () => row()?.context_tokens === 14600)
  assert.equal(row().context_window, 1000000)
  const pushedBefore = node.all('runtime.sessions').length
  await restart()
  await call('session.items', { session_id: id })
  const restored = (await call('sessions.history', { since: new Date(0).toISOString() }))
    .rows.find((item) => item.session_id === id)
  assert.equal(restored.context_tokens, 14600)
  assert.equal(restored.context_window, 1000000)
  const pushed = () => node.all('runtime.sessions').slice(pushedBefore)
    .flatMap((payload) => payload.sessions).filter((item) => item.session_id === id).at(-1)
  await until('restored context usage pushed', () => pushed()?.model === 'auto')
  assert.equal(pushed().context_tokens, 14600)
  assert.equal(pushed().context_window, 1000000)
})

test('restoring a non-default model keeps the context window that produced the saved usage', async (t) => {
  const { node, cwd, call, restart } = await setup(t, { env: { KIRO_TEST_CONTEXT_USAGE: '1.46' } })
  const { session } = await call('session.start', { cwd, model: 'model-a', prompt: 'first' })
  const id = session.session_id
  const read = async () => (await call('session.items', { session_id: id })).items
  const row = () => node.last('runtime.sessions')?.sessions.find((item) => item.session_id === id)
  await until('reply', async () => (await read()).at(-1)?.text === 'echo: first')
  await until('live context usage', () => row()?.context_tokens === 2920)
  assert.equal(row().context_window, 200000)
  const pushedBefore = node.all('runtime.sessions').length
  await restart()
  // Kiro loads the saved session on its own default model; the saved usage still belongs to model-a.
  await call('session.items', { session_id: id })
  const restored = (await call('sessions.history', { since: new Date(0).toISOString() }))
    .rows.find((item) => item.session_id === id)
  assert.equal(restored.model, 'auto')
  assert.equal(restored.context_tokens, 2920)
  assert.equal(restored.context_window, 200000)
  const pushed = () => node.all('runtime.sessions').slice(pushedBefore)
    .flatMap((payload) => payload.sessions).filter((item) => item.session_id === id).at(-1)
  await until('restored context usage pushed', () => pushed()?.model === 'auto')
  assert.equal(pushed().context_tokens, 2920)
  assert.equal(pushed().context_window, 200000)
})

test('a reloaded conversation without saved context usage reports no context fields', async (t) => {
  const { node, cwd, storage, call } = await setup(t)
  const session = await seedSession(storage, cwd)
  await call('session.items', session)
  await call('sessions.history', { since: new Date(0).toISOString() })
  await until('session row pushed', () =>
    node.last('runtime.sessions')?.sessions.some((item) => item.session_id === session.session_id))
  const row = node.last('runtime.sessions').sessions.find((item) => item.session_id === session.session_id)
  assert.equal('context_tokens' in row, false)
  assert.equal('context_window' in row, false)
})

test('session.modes rejects a model Kiro does not offer and the conversation continues', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  await assert.rejects(
    call('session.modes', { session_id: session.session_id, model: 'nope' }),
    { code: 'invalid_params' },
  )
  const read = async () => (await call('session.items', { session_id: session.session_id })).items
  await call('session.send', { session_id: session.session_id, text: 'hello' })
  await until('conversation continues', async () => (await read()).at(-1)?.text === 'echo: hello')
})

test('session.modes refuses to switch while Kiro is processing a message', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  await call('session.send', { session_id: session.session_id, text: 'hold' })
  await assert.rejects(
    call('session.modes', { session_id: session.session_id, model: 'model-a' }),
    { code: 'turn_running' },
  )
  await call('session.interrupt', { session_id: session.session_id })
})

test('a model chosen in the chat survives idle worker recycling', async (t) => {
  const { cwd, storage, call } = await setup(t)
  const stopped = []
  const stop = KiroAcp.prototype.stop
  t.mock.method(KiroAcp.prototype, 'stop', function () {
    stopped.push(this)
    return stop.call(this)
  })
  const session = await seedSession(storage, cwd)
  await call('session.modes', { ...session, model: 'model-a' })
  const read = async () => (await call('session.items', session)).items
  await call('session.send', { ...session, text: 'which model' })
  await until('selected model reply', async () => (await read()).at(-1)?.text === 'model: model-a')
  await until('idle worker retired', () => stopped.length > 0)
  await call('session.send', { ...session, text: 'which model' })
  await until('model restored after load', async () => (await read()).at(-1)?.text === 'model: model-a')
  await call('session.send', { ...session, text: 'set model calls' })
  await until('model reapplied on the new worker', async () => (await read()).at(-1)?.text === 'calls: 1')
})

test('discovered and newly started session rows name the Kiro launcher', async (t) => {
  const { node, cwd, storage, call } = await setup(t)
  const discovered = await seedSession(storage, cwd)
  await call('sessions.history', { since: new Date(0).toISOString() })
  const { session } = await call('session.start', { cwd })
  const ids = [discovered.session_id, session.session_id]
  await until('both session rows pushed', () =>
    ids.every((id) => (node.last('runtime.sessions')?.sessions ?? []).some((row) => row.session_id === id)))
  const rows = node.last('runtime.sessions').sessions
  for (const id of ids) assert.equal(rows.find((row) => row.session_id === id)?.launcher, 'kiro')
})

test('text and one PNG image are delivered, listed, and served by session.image', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await call('session.send', {
    session_id, text: 'look at this',
    images: [{ type: 'image', media_type: 'image/png', data: 'AA==' }],
  })
  await until('image reply', async () => (await read()).some((item) => item.text === 'images: 1 image/png'))
  const items = await read()
  const image = items.find((item) => item.role === 'user' && item.kind === 'image')
  const text = items.find((item) => item.role === 'user' && item.kind === 'text')
  assert.ok(image, 'the user image item must be listed')
  assert.equal(text?.text, 'look at this')
  assert.deepEqual(await call('session.image', { session_id, item_id: image.id }), { mime: 'image/png', data: 'AA==' })
})

test('an image-only message is accepted', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await call('session.send', { session_id, text: '', images: [{ data: 'AA==', mime: 'image/jpeg' }] })
  await until('image-only reply', async () => (await read()).some((item) => item.text === 'images: 1 image/jpeg'))
  const items = await read()
  assert.equal(items.filter((item) => item.role === 'user' && item.kind === 'image').length, 1)
  assert.equal(items.filter((item) => item.role === 'user' && item.kind === 'text').length, 0)
})

test('a message with neither text nor images is rejected', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  await assert.rejects(call('session.send', { session_id: session.session_id, text: '' }), { code: 'invalid_params' })
})

test('a repeated image message with the same client ID is delivered once', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const params = {
    session_id: session.session_id, text: 'same picture', client_msg_id: 'image-once',
    images: [{ data: 'AA==', media_type: 'image/png' }],
  }
  const read = async () => (await call('session.items', { session_id: params.session_id })).items
  await Promise.all([call('session.send', params), call('session.send', params)])
  await until('image reply', async () => (await read()).some((item) => item.text === 'images: 1 image/png'))
  const items = await read()
  assert.equal(items.filter((item) => item.role === 'user' && item.kind === 'image').length, 1)
  assert.equal(items.filter((item) => item.role === 'user' && item.kind === 'text').length, 1)
})

test('a companion restart reloads the image item from the Kiro transcript', async (t) => {
  const { cwd, restart, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await call('session.send', {
    session_id, text: 'remember this',
    images: [{ data: 'AA==', media_type: 'image/png' }],
  })
  await until('image reply', async () => (await read()).some((item) => item.text === 'images: 1 image/png'))
  await restart()
  const items = await read()
  const image = items.find((item) => item.role === 'user' && item.kind === 'image')
  assert.ok(image, 'the replayed transcript must keep the image item')
  assert.deepEqual(image.image, { mime: 'image/png', data: '', lazy: true, size: 1 })
  assert.deepEqual(await call('session.image', { session_id, item_id: image.id }), { mime: 'image/png', data: 'AA==' })
  assert.equal(items.find((item) => item.role === 'user' && item.kind === 'text')?.text, 'remember this')
})

test('image items in pages and pushes are placeholders served by session.item and session.image', async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const data = 'iVBORw0KGgo='
  const read = async () => (await call('session.items', { session_id })).items
  await call('session.watch', { session_id, since_seq: 0 })
  await call('session.send', {
    session_id, text: 'look at this',
    images: [{ data, media_type: 'image/png' }],
  })
  await until('image reply', async () => (await read()).some((item) => item.text === 'images: 1 image/png'))
  const pushed = node.all('session.items').flatMap((batch) => batch.items)
    .filter((item) => item.role === 'user' && item.kind === 'image')
  assert.ok(pushed.length > 0, 'the image push must be recorded')
  const listed = (await read()).find((item) => item.role === 'user' && item.kind === 'image')
  for (const image of [pushed[0], listed]) {
    assert.equal(image.image.data, '')
    assert.equal(image.image.lazy, true)
    assert.equal(image.image.size, 8)
    assert.equal(image.image.mime, 'image/png')
  }
  const full = await call('session.item', { session_id, item_id: listed.id })
  assert.deepEqual(full.image, { mime: 'image/png', data })
  assert.deepEqual(await call('session.image', { session_id, item_id: listed.id }), full.image)
})

test('an image turn Kiro saved before a worker disconnect is restored once with its client ID', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await call('session.send', {
    session_id, text: 'saved disconnect', client_msg_id: 'saved-image-turn',
    images: [{ data: 'AA==', media_type: 'image/png' }],
  })
  await until('crash notice', async () => (await read()).at(-1)?.kind === 'notice')
  await call('session.send', { session_id, text: 'continue image' })
  await until('reply after image reload', async () => (await read()).at(-1)?.text === 'echo: continue image')
  const items = await read()
  const inputs = items.filter((item) => item.role === 'user' && item.kind === 'text')
  const images = items.filter((item) => item.role === 'user' && item.kind === 'image')
  assert.deepEqual(inputs.map((item) => item.text), ['saved disconnect', 'continue image'])
  assert.equal(images.length, 1)
  assert.equal(inputs[0].client_msg_id, 'saved-image-turn')
})

test('an image turn lost before Kiro saved it is kept once after reload', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, prompt: 'save first' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('saved reply', async () => (await read()).at(-1)?.text === 'echo: save first')
  await call('session.send', {
    session_id, text: 'disconnect', client_msg_id: 'lost-image-turn',
    images: [{ data: 'AA==', media_type: 'image/png' }],
  })
  await until('crash notice', async () => (await read()).at(-1)?.kind === 'notice')
  await call('session.send', { session_id, text: 'after lost image' })
  await until('reply after lost image', async () => (await read()).at(-1)?.text === 'echo: after lost image')
  const items = await read()
  const inputs = items.filter((item) => item.role === 'user' && item.kind === 'text')
  const images = items.filter((item) => item.role === 'user' && item.kind === 'image')
  assert.deepEqual(inputs.map((item) => item.text), ['save first', 'disconnect', 'after lost image'])
  assert.equal(images.length, 1)
  assert.equal(images[0].client_msg_id, 'lost-image-turn')
})

test('an unsaved text failure after an unsaved image-only turn restores once in order', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, prompt: 'save first', client_msg_id: 'saved-first' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('saved reply', async () => (await read()).at(-1)?.text === 'echo: save first')
  await call('session.send', {
    session_id, text: '', client_msg_id: 'image-only-lost',
    images: [{ data: 'ZGlzY29ubmVjdA==', media_type: 'image/png' }],
  })
  await until('image crash notice', async () => (await read()).at(-1)?.kind === 'notice')
  await call('session.send', { session_id, text: 'disconnect', client_msg_id: 'text-lost' })
  await until('text crash notice', async () => (await read()).filter((item) => item.kind === 'notice').length === 2)
  await call('session.send', { session_id, text: 'after both' })
  await until('reply after both failures', async () => (await read()).at(-1)?.text === 'echo: after both')
  const items = await read()
  const inputs = items.filter((item) => item.role === 'user' && item.kind === 'text')
  const images = items.filter((item) => item.role === 'user' && item.kind === 'image')
  assert.deepEqual(inputs.map((item) => item.text), ['save first', 'disconnect', 'after both'])
  assert.equal(items.filter((item) => item.text === 'echo: save first').length, 1)
  assert.equal(images.length, 1)
  assert.equal(images[0].client_msg_id, 'image-only-lost')
  assert.ok(items.indexOf(images[0]) < items.indexOf(inputs[1]), 'the image must stay before the lost text turn')
  assert.ok(items.indexOf(inputs[1]) < items.indexOf(inputs[2]), 'the lost text turn must stay before the next turn')
})

test('a saved text failure after an unsaved image-only turn keeps its native position and client ID', async (t) => {
  const { cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd, prompt: 'save first', client_msg_id: 'saved-first' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('saved reply', async () => (await read()).at(-1)?.text === 'echo: save first')
  await call('session.send', {
    session_id, text: '', client_msg_id: 'image-only-lost',
    images: [{ data: 'ZGlzY29ubmVjdA==', media_type: 'image/png' }],
  })
  await until('image crash notice', async () => (await read()).at(-1)?.kind === 'notice')
  await call('session.send', { session_id, text: 'saved disconnect', client_msg_id: 'saved-text-lost' })
  await until('saved text crash notice', async () => (await read()).filter((item) => item.kind === 'notice').length === 2)
  await call('session.send', { session_id, text: 'after both failures' })
  await until('reply after saved text', async () => (await read()).at(-1)?.text === 'echo: after both failures')
  const items = await read()
  const inputs = items.filter((item) => item.role === 'user' && item.kind === 'text')
  const images = items.filter((item) => item.role === 'user' && item.kind === 'image')
  assert.deepEqual(inputs.map((item) => item.text), ['save first', 'saved disconnect', 'after both failures'])
  assert.equal(inputs[1].client_msg_id, 'saved-text-lost')
  assert.equal(items.filter((item) => item.text === 'echo: save first').length, 1)
  assert.equal(items.filter((item) => item.text === 'saved before exit').length, 1)
  assert.equal(images.length, 1)
  assert.equal(images[0].client_msg_id, 'image-only-lost')
  assert.ok(items.indexOf(images[0]) < items.indexOf(inputs[1]), 'the image must stay before the saved text turn')
  assert.ok(items.indexOf(inputs[1]) < items.indexOf(inputs[2]), 'the saved text turn must stay before the next turn')
})

test('each completed turn ends with its own credit notice and a growing session total', async (t) => {
  const { cwd, call } = await setup(t, { env: { KIRO_TEST_METERING: '1' } })
  const { session } = await call('session.start', { cwd, prompt: 'first' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('first credit notice', async () =>
    (await read()).some((item) => item.text === 'Credits: turn 0.50 · session 0.50'))
  await call('session.send', { session_id, text: 'second' })
  await until('second credit notice', async () =>
    (await read()).some((item) => item.text === 'Credits: turn 0.50 · session 1.00'))
  assert.deepEqual((await read()).map((item) => item.text), [
    'first', 'echo: first', 'Credits: turn 0.50 · session 0.50',
    'second', 'echo: second', 'Credits: turn 0.50 · session 1.00',
  ])
})

test('credit notices survive a reload once per turn, in the same place and with the same IDs', async (t) => {
  const { cwd, call, restart } = await setup(t, { env: { KIRO_TEST_METERING: '1' } })
  const { session } = await call('session.start', { cwd, prompt: 'first' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('first credit notice', async () => (await read()).at(-1)?.text === 'Credits: turn 0.50 · session 0.50')
  await call('session.send', { session_id, text: 'second' })
  await until('second credit notice', async () => (await read()).at(-1)?.text === 'Credits: turn 0.50 · session 1.00')
  const live = await read()
  await restart()
  const reloaded = await read()
  const shape = (items) => items.map(({ id, seq, role, kind, text }) => ({ id, seq, role, kind, text }))
  assert.deepEqual(shape(reloaded), shape(live))
  assert.deepEqual(reloaded.filter((item) => item.kind === 'notice').map((item) => item.text), [
    'Credits: turn 0.50 · session 0.50', 'Credits: turn 0.50 · session 1.00',
  ])
})

test('a disconnected turn has no credit notice and later turns keep their place', async (t) => {
  const { cwd, call, restart } = await setup(t, { env: { KIRO_TEST_METERING: '1' } })
  const { session } = await call('session.start', { cwd, prompt: 'first' })
  const session_id = session.session_id
  const read = async () => (await call('session.items', { session_id })).items
  await until('first credit notice', async () => (await read()).at(-1)?.text === 'Credits: turn 0.50 · session 0.50')
  await call('session.send', { session_id, text: 'disconnect', client_msg_id: 'lost-turn' })
  await until('crash notice', async () => (await read()).at(-1)?.text === '出错了')
  await call('session.send', { session_id, text: 'recovered' })
  await until('recovered credit notice', async () => (await read()).at(-1)?.text === 'Credits: turn 0.50 · session 1.00')
  const live = await read()
  assert.deepEqual(live.map((item) => item.text), [
    'first', 'echo: first', 'Credits: turn 0.50 · session 0.50',
    'disconnect', '出错了',
    'recovered', 'echo: recovered', 'Credits: turn 0.50 · session 1.00',
  ])
  await restart()
  const reloaded = await read()
  // A turn Kiro never saved cannot survive a companion restart; its credits never existed.
  assert.deepEqual(reloaded.map((item) => item.text), [
    'first', 'echo: first', 'Credits: turn 0.50 · session 0.50',
    'recovered', 'echo: recovered', 'Credits: turn 0.50 · session 1.00',
  ])
  assert.equal(reloaded.filter((item) => item.text.startsWith('Credits:')).length, 2)
})

test('a completed turn reports Kiro usage windows to the node', async (t) => {
  const { node, cwd, call } = await setup(t, { env: { KIRO_TEST_METERING: '1' }, features: usageFeatures })
  const { session } = await call('session.start', { cwd, prompt: 'first' })
  const session_id = session.session_id
  await until('reply', async () => (await call('session.items', { session_id })).items.at(-1)?.text.startsWith('Credits:'))
  const report = await until('usage windows', () => node.last('usage.windows'))
  assert.equal(report.provider, 'kiro')
  assert.equal(report.name, 'KIRO PRO')
  assert.equal(report.plan, 'KIRO PRO')
  assert.equal(report.windows.length, 3)
  const [monthly, bonus, trial] = report.windows
  assert.deepEqual(monthly, {
    label: 'Monthly 1000', window_minutes: 44_640, used_percent: 25, resets_at: '2027-01-01T00:00:00.000Z',
  })
  assert.equal(bonus.label, 'Promotional bonus credits f 2000')
  assert.equal(bonus.window_minutes, 30 * 1_440)
  assert.equal(bonus.used_percent, 0)
  assert.equal(trial.label, 'Trial credits 500')
  assert.equal(trial.window_minutes, 120 * 1_440)
  assert.ok(!JSON.stringify(report).includes('me@example.com'), 'the command message must never be reported')
})

test('session.modes rejects with turn_running if a turn starts while cold session/load is pending', { timeout: 5_000 }, async (t) => {
  const { node, cwd, storage, call } = await setup(t)
  const hold = join(storage, 'load-hold')
  await writeFile(hold, '')
  const session = await seedSession(storage, cwd, { holdLoad: true })
  const modesReq = call('session.modes', { ...session, model: 'model-a', permission_mode: 'bypassPermissions' })
  // Attach a catch handler immediately so an expected rejection never surfaces unhandled if assertions fail early.
  modesReq.catch(() => {})
  let sendReq
  try {
    await until('native load started', () => access(join(storage, 'load-started')).then(() => true, () => false))
    sendReq = call('session.send', { ...session, text: 'hold' })
    await until('turn marked working before load completes', () =>
      node.last('runtime.sessions')?.sessions.find((row) => row.session_id === session.session_id)?.status === 'working')
  } finally {
    await rm(hold, { force: true })
  }
  await assert.rejects(modesReq, { code: 'turn_running' })
  await sendReq
  await call('session.interrupt', session)
  await until('interrupted turn settled', () =>
    node.last('runtime.sessions')?.sessions.find((row) => row.session_id === session.session_id)?.status === 'done')
  const row = node.last('runtime.sessions').sessions.find((r) => r.session_id === session.session_id)
  assert.equal(row.model, 'auto')
  assert.equal(row.permission_mode, 'default')
  await call('session.send', { ...session, text: 'set model calls' })
  await until('set model calls reply', async () =>
    (await call('session.items', session)).items.some((item) => item.text === 'calls: 0'))
})

test('session.send waits for an in-flight session/set_model before dispatching session/prompt', { timeout: 5_000 }, async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const origCall = KiroAcp.prototype.call
  let entered
  const setModelEntered = new Promise((resolve) => { entered = resolve })
  let release
  const setModelGate = new Promise((resolve) => { release = resolve })
  const order = []
  t.mock.method(KiroAcp.prototype, 'call', async function (method, params, timeout) {
    if (method === 'session/set_model') {
      entered()
      await setModelGate
      const res = await origCall.call(this, method, params, timeout)
      order.push('set_model:done')
      return res
    }
    if (method === 'session/prompt') order.push('prompt:start')
    return origCall.call(this, method, params, timeout)
  })

  const modesReq = call('session.modes', { session_id, model: 'model-a', permission_mode: 'bypassPermissions' })
  let sendReq
  try {
    await setModelEntered
    sendReq = call('session.send', { session_id, text: 'which model' })
    await until('send entered while set_model is in flight', () =>
      order.includes('prompt:start') ||
      node.last('runtime.sessions')?.sessions.find((row) => row.session_id === session_id)?.status === 'working')
    assert.deepEqual(order, [], 'session/prompt must not dispatch before session/set_model completes')
  } finally {
    release()
  }
  await Promise.all([modesReq, sendReq])
  await until('model reply', async () =>
    (await call('session.items', { session_id })).items.some((item) => item.text === 'model: model-a'))
  assert.deepEqual(order, ['set_model:done', 'prompt:start'])
  const row = await until('session row reflects model and mode', () => {
    const r = node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session_id)
    return r?.model === 'model-a' && r?.permission_mode === 'bypassPermissions' ? r : undefined
  })
  assert.equal(row.model, 'model-a')
  assert.equal(row.permission_mode, 'bypassPermissions')
})

test('session.interrupt cancels session.send while waiting on an in-flight session/set_model', { timeout: 5_000 }, async (t) => {
  const { node, cwd, call } = await setup(t)
  const { session } = await call('session.start', { cwd })
  const session_id = session.session_id
  const origCall = KiroAcp.prototype.call
  let entered
  const setModelEntered = new Promise((resolve) => { entered = resolve })
  let release
  const setModelGate = new Promise((resolve) => { release = resolve })
  t.mock.method(KiroAcp.prototype, 'call', async function (method, params, timeout) {
    if (method === 'session/set_model') {
      entered()
      await setModelGate
    }
    return origCall.call(this, method, params, timeout)
  })

  const modesReq = call('session.modes', { session_id, model: 'model-a' })
  try {
    await setModelEntered
    const sendReq = call('session.send', { session_id, text: 'cancelled during model switch' })
    const rejected = assert.rejects(sendReq, { code: 'not_delivered' })
    await until('send marked working while set_model is in flight', () =>
      node.last('runtime.sessions')?.sessions.find((row) => row.session_id === session_id)?.status === 'working')
    await call('session.interrupt', { session_id })
    await rejected
  } finally {
    release()
  }
  await modesReq
  const row = await until('session row reflects switched model', () => {
    const r = node.last('runtime.sessions')?.sessions.find((item) => item.session_id === session_id)
    return r?.model === 'model-a' ? r : undefined
  })
  assert.equal(row.model, 'model-a')
})
