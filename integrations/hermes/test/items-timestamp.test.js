import assert from 'node:assert/strict'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { addItem, applyUpdate, eventTs, flush, reconcileReplay, restoreFailures, transcript } from '../lib/items.js'
import { createHermesRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))

// Synthetic fixtures: fixed ancient instants and generic placeholder text.
const ANCIENT_ISO = '2025-01-01T00:00:00.000Z'
const ANCIENT_MS = Date.parse(ANCIENT_ISO)
const DAY_MS = 24 * 60 * 60 * 1000
const ISO_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/

const textUpdate = (sessionUpdate, text, extra = {}) => ({
  sessionUpdate,
  content: { type: 'text', text },
  ...extra,
})

test('eventTs parses epoch seconds, epoch milliseconds, numeric strings and RFC 3339', () => {
  assert.equal(eventTs(1735689600), ANCIENT_ISO) // 2025-01-01T00:00:00Z in seconds
  assert.equal(eventTs(1735689600000), ANCIENT_ISO)
  assert.equal(eventTs('1735689600'), ANCIENT_ISO)
  assert.equal(eventTs('1735689600000'), ANCIENT_ISO)
  assert.equal(eventTs('2025-01-01T00:00:00Z'), ANCIENT_ISO)
  assert.equal(eventTs('2025-01-01T08:00:00+08:00'), ANCIENT_ISO)
  assert.equal(eventTs('not-a-time'), undefined)
  assert.equal(eventTs(''), undefined)
  assert.equal(eventTs(null), undefined)
  assert.equal(eventTs(undefined), undefined)
  assert.equal(eventTs(Number.NaN), undefined)
})

test('addItem stamps replay items with the stable session fallback, never the read moment', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const item = addItem(state, { role: 'user', kind: 'text', text: 'synthetic user prompt' })
  assert.equal(item.ts, ANCIENT_ISO)
  assert.match(item.ts, ISO_RE)
  assert.ok(Date.now() - Date.parse(item.ts) > DAY_MS, 'fallback stamp must stay in the past')
})

test('addItem prefers an explicit persisted item timestamp over the fallback', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const item = addItem(state, {
    role: 'assistant', kind: 'text', text: 'synthetic reply', ts: '2025-06-01T12:00:00Z',
  })
  assert.equal(item.ts, '2025-06-01T12:00:00.000Z')
})

test('addItem repairs a non-parseable item.ts instead of emitting an invalid stamp', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const item = addItem(state, { role: 'user', kind: 'text', text: 'synthetic prompt', ts: 'garbage' })
  assert.equal(item.ts, ANCIENT_ISO)
})

test('a live state without a fallback keeps the observation timestamp', () => {
  const state = transcript()
  const before = Date.now()
  const item = addItem(state, { role: 'user', kind: 'text', text: 'live prompt' })
  assert.match(item.ts, ISO_RE)
  assert.ok(Date.parse(item.ts) >= before - 1000)
})

test('replayed chunked messages keep the first chunk persisted timestamp', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, textUpdate('agent_message_chunk', 'first ', {
    messageId: 'synthetic-message-1', timestamp: '2025-03-01T08:00:00Z',
  }), true)
  applyUpdate(state, textUpdate('agent_message_chunk', 'second', {
    messageId: 'synthetic-message-1', timestamp: '2025-03-01T08:00:05Z',
  }), true)
  flush(state)
  assert.equal(state.items.length, 1)
  assert.equal(state.items[0].text, 'first second')
  assert.equal(state.items[0].ts, '2025-03-01T08:00:00.000Z')
})

test('replayed events without timestamps inherit the session fallback across text and tool pairs', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, textUpdate('user_message_chunk', 'synthetic user prompt'), true)
  flush(state)
  applyUpdate(state, {
    sessionUpdate: 'tool_call', toolCallId: 'synthetic-tool-1', kind: 'execute',
    title: 'Echo', rawInput: { command: 'echo synthetic' },
  }, true)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update', toolCallId: 'synthetic-tool-1',
    status: 'completed', rawOutput: 'synthetic tool output',
  }, true)
  assert.equal(state.items.length, 3)
  assert.deepEqual(state.items.map((i) => i.kind), ['text', 'tool_use', 'tool_result'])
  for (const item of state.items) {
    assert.equal(item.ts, ANCIENT_ISO)
    assert.ok(Date.now() - Date.parse(item.ts) > DAY_MS)
  }
})

test('the notification envelope timestamp is used when the update carries none', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  const envelopeTs = Date.parse('2025-03-01T00:00:00Z')
  applyUpdate(state, textUpdate('agent_message_chunk', 'enveloped reply'), true, { timestamp: envelopeTs })
  flush(state)
  assert.equal(state.items[0].ts, '2025-03-01T00:00:00.000Z')
})

test('an explicit update timestamp on a tool call wins over the session fallback', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, {
    sessionUpdate: 'tool_call', toolCallId: 'synthetic-tool-2', kind: 'execute',
    rawInput: { command: 'true' }, timestamp: 1741392000000, // 2025-03-08T00:00:00Z
  }, true)
  const toolUse = state.items.find((i) => i.kind === 'tool_use')
  assert.equal(toolUse.ts, '2025-03-08T00:00:00.000Z')
})

test('live chunked messages without persisted times stamp the observation moment', () => {
  const state = transcript()
  const before = Date.now()
  applyUpdate(state, textUpdate('agent_message_chunk', 'live ', { messageId: 'live-1' }), false)
  applyUpdate(state, textUpdate('agent_message_chunk', 'reply', { messageId: 'live-1' }), false)
  flush(state)
  assert.equal(state.items[0].text, 'live reply')
  assert.ok(Date.parse(state.items[0].ts) >= before - 1000)
})

test('restoreFailures and reconcileReplay clear replay fallbackTs so subsequent live turns use wall-clock time', () => {
  // Empty failures path: replay state returned verbatim must clear fallbackTs.
  const replay = transcript()
  replay.fallbackTs = ANCIENT_MS
  applyUpdate(replay, textUpdate('user_message_chunk', 'old prompt'), true)
  applyUpdate(replay, textUpdate('agent_message_chunk', 'old reply'), true)
  flush(replay)
  assert.equal(replay.items[0].ts, ANCIENT_ISO)

  const live = reconcileReplay(undefined, restoreFailures(replay, []))
  assert.equal(live.fallbackTs, undefined)

  const beforeLive = Date.now()
  const livePrompt = addItem(live, { role: 'user', kind: 'text', text: 'new live prompt' })
  applyUpdate(live, textUpdate('agent_message_chunk', 'new live reply'), false)
  flush(live)
  const liveReply = live.items.at(-1)
  assert.ok(Date.parse(livePrompt.ts) >= beforeLive - 1000, `live prompt must not be backdated: ${livePrompt.ts}`)
  assert.ok(Date.parse(liveReply.ts) >= beforeLive - 1000, `live reply must not be backdated: ${liveReply.ts}`)

  // Non-empty failures path: historical items missing ts inherit state.fallbackTs during copy,
  // and restored state clears fallbackTs before returning so later live items use wall-clock time.
  const replayWithFailure = transcript()
  replayWithFailure.fallbackTs = ANCIENT_MS
  replayWithFailure.items.push({ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'historical without ts' })
  const restored = restoreFailures(replayWithFailure, [{
    userIndex: 1,
    items: [
      { role: 'user', kind: 'text', text: 'failed turn', ts: '2025-02-01T00:00:00.000Z' },
      { role: 'system', kind: 'notice', text: '出错了', ts: '2025-02-01T00:00:01.000Z' },
    ],
  }])
  assert.equal(restored.items[0].ts, ANCIENT_ISO)
  assert.equal(restored.fallbackTs, undefined)
  const afterRestore = addItem(restored, { role: 'user', kind: 'text', text: 'live after restore' })
  assert.ok(Date.parse(afterRestore.ts) >= beforeLive - 1000, `post-restore live item must not be backdated: ${afterRestore.ts}`)
})

test('live prompts and replies sent after loading an ancient Hermes session keep current timestamps', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'hermes-live-ts-'))
  const storage = join(root, 'profile')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd)])
  const node = await startFakeNode(t, { strict: true })
  const runtime = createHermesRuntime({
    bin: fixture, socketPath: node.path,
    env: { ...process.env, HERMES_HOME: storage, HERMES_TEST_STATE: storage },
    retryMs: 20, scanMs: 60_000, idleMs: 60_000,
  })
  t.after(async () => {
    await runtime.stop()
    await rm(root, { recursive: true, force: true })
  })

  await writeFile(join(storage, 'ancient-live.json'), JSON.stringify({
    info: { sessionId: 'ancient-live', cwd, updatedAt: ANCIENT_ISO },
    updates: [
      textUpdate('user_message_chunk', 'historical prompt'),
      textUpdate('agent_message_chunk', 'historical reply'),
    ],
  }))
  await runtime.start()
  await until('runtime hello', () => node.hellos > 0 && node.peer)

  const session = { session_id: 'hermes-ancient-live' }
  const loaded = await node.peer.call('session.items', session)
  assert.deepEqual(loaded.items.map((i) => i.ts), [ANCIENT_ISO, ANCIENT_ISO])

  const beforeSend = Date.now()
  await node.peer.call('session.send', { ...session, text: 'live follow-up' })
  await until(
    'live follow-up reply received',
    async () => (await node.peer.call('session.items', session)).items.at(-1)?.text === 'echo: live follow-up',
  )
  const after = await node.peer.call('session.items', session)
  assert.equal(after.items.length, 4)
  assert.equal(after.items[0].ts, ANCIENT_ISO)
  assert.equal(after.items[1].ts, ANCIENT_ISO)
  assert.ok(Date.parse(after.items[2].ts) >= beforeSend - 1000, `live user prompt was backdated to ${after.items[2].ts}`)
  assert.ok(Date.parse(after.items[3].ts) >= beforeSend - 1000, `live assistant reply was backdated to ${after.items[3].ts}`)
})
