import assert from 'node:assert/strict'
import { access, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { KiroAcp } from '../lib/acp.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const sessionText = (sessionUpdate, text) => ({ sessionUpdate, content: { type: 'text', text } })
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function setup(t, { idleMs = 60, scanMs = 60_000 } = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-refresh-'))
  const storage = join(root, 'state')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })
  const env = { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage }
  const runtime = createKiroRuntime({
    bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs, idleMs, sessionsDir: storage,
  })
  t.after(async () => {
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)
  return { node, cwd, storage, call: (method, params) => node.peer.call(method, params) }
}

test('session.items reloads cached transcript when scan sees external updatedAt advance after idle worker exit', async (t) => {
  const { node, cwd, storage, call } = await setup(t, { idleMs: 40 })
  const stopped = []
  const origStop = KiroAcp.prototype.stop
  t.mock.method(KiroAcp.prototype, 'stop', function () {
    stopped.push(this)
    return origStop.call(this)
  })

  const t1 = new Date(Date.now() - 60_000).toISOString()
  const t2 = new Date(Date.now() - 10_000).toISOString()
  const file = join(storage, 'native-continued.json')
  const session = { session_id: 'kiro-native-continued' }
  await writeFile(file, JSON.stringify({
    info: { sessionId: 'native-continued', cwd, updatedAt: t1 },
    updates: [
      sessionText('user_message_chunk', 'turn 1'),
      sessionText('agent_message_chunk', 'reply 1'),
    ],
  }))

  const first = await call('session.items', session)
  assert.deepEqual(first.items.map((i) => i.text), ['turn 1', 'reply 1'])

  await until('idle worker retired', () => stopped.length > 0)

  // Simulate a native kiro-cli process continuing the session after Persona's idle worker exited.
  await writeFile(file, JSON.stringify({
    info: { sessionId: 'native-continued', cwd, updatedAt: t2 },
    updates: [
      sessionText('user_message_chunk', 'turn 1'),
      sessionText('agent_message_chunk', 'reply 1'),
      sessionText('user_message_chunk', 'turn 2'),
      sessionText('agent_message_chunk', 'reply 2'),
    ],
  }))

  // Trigger a catalog scan that observes the newer updatedAt.
  await call('sessions.history', { since: new Date(0).toISOString() })

  const refreshed = await call('session.items', session)
  assert.deepEqual(refreshed.items.map((i) => i.text), ['turn 1', 'reply 1', 'turn 2', 'reply 2'])
  assert.notEqual(refreshed.history, first.history)
  await until('session row updates last_text after reload', () =>
    node.last('runtime.sessions')?.sessions.find((r) => r.session_id === session.session_id)?.last_text === 'reply 2')
})

test('session.items reloads when scan sees external updatedAt advance while session/load is in flight', async (t) => {
  const { cwd, storage, call } = await setup(t, { idleMs: 60_000 })
  const t1 = new Date(Date.now() - 60_000).toISOString()
  const t2 = new Date(Date.now() - 10_000).toISOString()
  const file = join(storage, 'native-midload.json')
  const hold = join(storage, 'load-hold')
  const session = { session_id: 'kiro-native-midload' }

  await writeFile(hold, '')
  await writeFile(file, JSON.stringify({
    info: { sessionId: 'native-midload', cwd, updatedAt: t1 },
    holdLoad: true,
    updates: [
      sessionText('user_message_chunk', 'turn 1'),
      sessionText('agent_message_chunk', 'reply 1'),
    ],
  }))

  const loading = call('session.items', session)
  await until('initial load started', () => access(join(storage, 'load-started')).then(() => true, () => false))

  // While the first session/load is still blocked, native kiro-cli writes turn 2 and scan() sees the newer updatedAt.
  await writeFile(file, JSON.stringify({
    info: { sessionId: 'native-midload', cwd, updatedAt: t2 },
    updates: [
      sessionText('user_message_chunk', 'turn 1'),
      sessionText('agent_message_chunk', 'reply 1'),
      sessionText('user_message_chunk', 'turn 2'),
      sessionText('agent_message_chunk', 'reply 2'),
    ],
  }))
  await call('sessions.history', { since: new Date(0).toISOString() })
  await rm(hold)

  const result = await loading
  assert.deepEqual(result.items.map((i) => i.text), ['turn 1', 'reply 1', 'turn 2', 'reply 2'])
})

test('failed reload of a stale session keeps stale flag so a later read recovers', async (t) => {
  const { cwd, storage, call } = await setup(t, { idleMs: 40 })
  const stopped = []
  const origStop = KiroAcp.prototype.stop
  t.mock.method(KiroAcp.prototype, 'stop', function () {
    stopped.push(this)
    return origStop.call(this)
  })

  const t1 = new Date(Date.now() - 60_000).toISOString()
  const t2 = new Date(Date.now() - 10_000).toISOString()
  const file = join(storage, 'native-retry.json')
  const session = { session_id: 'kiro-native-retry' }
  await writeFile(file, JSON.stringify({
    info: { sessionId: 'native-retry', cwd, updatedAt: t1 },
    updates: [
      sessionText('user_message_chunk', 'turn 1'),
      sessionText('agent_message_chunk', 'reply 1'),
    ],
  }))

  const first = await call('session.items', session)
  assert.deepEqual(first.items.map((i) => i.text), ['turn 1', 'reply 1'])
  await until('idle worker retired', () => stopped.length > 0)

  // Native continuation arrives, but the first reload transiently fails (failLoad is auto-cleared by fixture).
  await writeFile(file, JSON.stringify({
    info: { sessionId: 'native-retry', cwd, updatedAt: t2 },
    failLoad: true,
    updates: [
      sessionText('user_message_chunk', 'turn 1'),
      sessionText('agent_message_chunk', 'reply 1'),
      sessionText('user_message_chunk', 'turn 2'),
      sessionText('agent_message_chunk', 'reply 2'),
    ],
  }))
  await call('sessions.history', { since: new Date(0).toISOString() })

  await assert.rejects(call('session.items', session), /Kiro ACP session\/load failed/)
  const recovered = await call('session.items', session)
  assert.deepEqual(recovered.items.map((i) => i.text), ['turn 1', 'reply 1', 'turn 2', 'reply 2'])
})
