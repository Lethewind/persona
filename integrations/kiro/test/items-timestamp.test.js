import assert from 'node:assert/strict'
import { chmod, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { addItem, applyUpdate, eventTs, flush, insertCreditNotices, reconcileReplay, restoreFailures, transcript } from '../lib/items.js'
import { createKiroRuntime } from '../lib/runtime.js'

// Synthetic, fully sanitized fixtures: fixed ancient instants and generic placeholder text.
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

test('insertCreditNotices stamps replayed credit notices with turn or fallback timestamps, never the read moment', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  applyUpdate(state, textUpdate('user_message_chunk', 'turn one'), true)
  flush(state)
  applyUpdate(state, textUpdate('agent_message_chunk', 'reply one'), true)
  flush(state)
  applyUpdate(state, textUpdate('user_message_chunk', 'turn two', { timestamp: '2025-03-01T08:00:00Z' }), true)
  flush(state)
  applyUpdate(state, textUpdate('agent_message_chunk', 'reply two', { timestamp: '2025-03-01T08:00:05Z' }), true)
  flush(state)

  assert.equal(insertCreditNotices(state, [0.5, 0.25]), true)
  const notices = state.items.filter((item) => item.kind === 'notice')
  assert.equal(notices.length, 2)
  assert.equal(notices[0].ts, ANCIENT_ISO)
  assert.equal(notices[1].ts, '2025-03-01T08:00:05.000Z')
  for (const notice of notices) {
    assert.ok(Date.now() - Date.parse(notice.ts) > DAY_MS, 'replayed credit notice must never be stamped with read time')
  }
})

test('restoreFailures uses replay fallbackTs while copying historical items and clears it before returning', () => {
  const state = transcript()
  state.fallbackTs = ANCIENT_MS
  addItem(state, { role: 'user', kind: 'text', text: 'first prompt' })
  addItem(state, { role: 'assistant', kind: 'text', text: 'first reply' })

  const restored = restoreFailures(state, [{
    userIndex: 1,
    items: [
      { role: 'user', kind: 'text', text: 'lost prompt' },
      { role: 'system', kind: 'notice', text: '出错了' },
    ],
  }])

  assert.equal(restored.fallbackTs, undefined)
  for (const item of restored.items) {
    assert.equal(item.ts, ANCIENT_ISO)
    assert.ok(Date.now() - Date.parse(item.ts) > DAY_MS)
  }

  const before = Date.now()
  const live = addItem(restored, { role: 'user', kind: 'text', text: 'post-recovery live prompt' })
  assert.ok(Date.parse(live.ts) >= before - 1000, `live item after restoreFailures was backdated to ${live.ts}`)
})

test('reconcileReplay clears fallbackTs at the replay-to-live boundary for both initial load and recovery', () => {
  const cold = transcript()
  cold.fallbackTs = ANCIENT_MS
  addItem(cold, { role: 'user', kind: 'text', text: 'old prompt' })
  const promotedCold = reconcileReplay(undefined, cold)
  assert.equal(promotedCold.fallbackTs, undefined)
  const beforeCold = Date.now()
  const liveAfterCold = addItem(promotedCold, { role: 'user', kind: 'text', text: 'live after cold load' })
  assert.ok(Date.parse(liveAfterCold.ts) >= beforeCold - 1000, `live item after cold load was backdated to ${liveAfterCold.ts}`)

  const previous = transcript()
  addItem(previous, { role: 'user', kind: 'text', text: 'old prompt' })
  addItem(previous, { role: 'assistant', kind: 'text', text: 'partial unsaved reply' })
  const next = transcript()
  next.fallbackTs = ANCIENT_MS
  addItem(next, { role: 'user', kind: 'text', text: 'old prompt' })
  const promotedRecovery = reconcileReplay(previous, next)
  assert.equal(promotedRecovery, next)
  assert.equal(promotedRecovery.fallbackTs, undefined)
  const beforeRecovery = Date.now()
  const liveAfterRecovery = addItem(promotedRecovery, { role: 'user', kind: 'text', text: 'live after recovery' })
  assert.ok(Date.parse(liveAfterRecovery.ts) >= beforeRecovery - 1000, `live item after recovery was backdated to ${liveAfterRecovery.ts}`)
})

test('post-recovery live send stamps new messages with current time instead of persisted session fallbackTs', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-live-ts-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const cwd = join(root, 'work')
  const scriptDir = join(root, 'bin')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(cwd), mkdir(scriptDir)])
  const rawId = '11111111-2222-3333-4444-555555555555'
  const pastIso = new Date(Date.now() - 2 * DAY_MS).toISOString()
  const mockBin = join(scriptDir, 'mock-kiro.mjs')
  await writeFile(mockBin, `#!/usr/bin/env node
import { createInterface } from 'node:readline'

const cwd = ${JSON.stringify(cwd)}
const rawId = ${JSON.stringify(rawId)}
const pastIso = ${JSON.stringify(pastIso)}

if (process.argv.includes('--list-models')) {
  process.stdout.write(JSON.stringify({ models: [{ model_id: 'auto', model_name: 'auto', context_window_tokens: 1000000 }], default_model: 'auto' }), () => process.exit(0))
} else if (process.argv.includes('--list-sessions')) {
  process.stdout.write(JSON.stringify([{ cwd, complete: true, sessions: [{ sessionId: rawId, title: 'Old session', updatedAt: pastIso, source: 'v2' }] }]), () => process.exit(0))
} else if (process.argv.includes('acp')) {
  const write = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
  const lines = createInterface({ input: process.stdin, crlfDelay: Infinity })
  for await (const line of lines) {
    const { id, method, params } = JSON.parse(line)
    if (method === 'initialize') {
      write({ id, result: { protocolVersion: 1, agentInfo: { name: 'Mock Kiro' }, agentCapabilities: { loadSession: true, sessionCapabilities: {} } } })
    } else if (method === 'session/load') {
      write({ method: 'session/update', params: { sessionId: params.sessionId, update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'historical prompt' } } } })
      write({ method: 'session/update', params: { sessionId: params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'historical reply' } } } })
      write({ id, result: { models: { currentModelId: 'auto', availableModels: [{ modelId: 'auto', name: 'auto' }] } } })
    } else if (method === 'session/prompt') {
      write({ method: 'session/update', params: { sessionId: params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'live reply' } } } })
      write({ id, result: { stopReason: 'end_turn' } })
    }
  }
}
`)
  await chmod(mockBin, 0o755)

  const node = await startFakeNode(t, {
    strict: true,
    hub: false,
    features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'],
  })
  const runtime = createKiroRuntime({
    bin: mockBin,
    socketPath: node.path,
    env: { ...process.env, HOME: home, USERPROFILE: home, KIRO_PERSONA_STATE: storage },
    retryMs: 20,
    scanMs: 5000,
    idleMs: 5000,
    sessionsDir: storage,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  await runtime.start()
  await node.ready
  const sessionId = `kiro-${rawId}`
  await until('persisted session listed', () => node.last('runtime.sessions')?.sessions.some((r) => r.session_id === sessionId))

  // Load historical transcript first: replayed items must keep the persisted fallback stamp.
  const beforePage = await node.peer.call('session.items', { session_id: sessionId })
  assert.equal(beforePage.items.length, 2)
  for (const item of beforePage.items) assert.equal(item.ts, pastIso)

  // Send a live message after reload: both the live user prompt and live assistant reply must use current time.
  const beforeSend = Date.now()
  await node.peer.call('session.send', { session_id: sessionId, text: 'live follow-up' })
  await until('live turn settled', () => {
    const row = node.last('runtime.sessions')?.sessions.find((r) => r.session_id === sessionId)
    return row?.status === 'done'
  })

  const afterPage = await node.peer.call('session.items', { session_id: sessionId })
  assert.equal(afterPage.items.length, 4)
  assert.equal(afterPage.items[0].ts, pastIso)
  assert.equal(afterPage.items[1].ts, pastIso)
  assert.ok(Date.parse(afterPage.items[2].ts) >= beforeSend - 1000, `live prompt was backdated to ${afterPage.items[2].ts}`)
  assert.ok(Date.parse(afterPage.items[3].ts) >= beforeSend - 1000, `live reply was backdated to ${afterPage.items[3].ts}`)
})
