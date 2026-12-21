import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`

async function fixture(t) {
  const directory = mkdtempSync(join(tmpdir(), 'agy-committed-cursor-'))
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  const win = process.platform === 'win32'
  const binary = join(directory, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(directory, 'config/brain', RAW), { recursive: true })
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, directory, 'acp'] } : { agyBin: binary }),
    agyDir: join(directory, 'config'),
    home: directory,
    socketPath: node.path,
    exportPollMs: 40,
    log: () => {},
  })
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory })
  await node.peer.call('session.watch', { session_id: SESSION })
  await until('initial session listed', () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION))
  const calls = () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const update = (value) => appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify(value)}\n`)
  const promptCount = (count) => until(`${count} prompts started`, () => calls().filter((r) => r.method === 'session/prompt').length === count, 15_000)
  return { node, directory, update, promptCount }
}

test('AGY session.items exposes committed_to_seq during active synthetic turns and shrinks cleanly on export', { timeout: 20_000 }, async (t) => {
  const { node, directory, update, promptCount } = await fixture(t)
  const logs = join(directory, 'config', 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const writeExport = (steps) => writeFileSync(file, `${steps.map((s) => JSON.stringify(s)).join('\n')}\n`)
  const t1 = '2026-11-30T10:00:00.000Z'
  const t2 = '2026-11-30T10:01:00.000Z'
  const t3 = '2026-11-30T10:02:00.000Z'

  // Seed an already-committed first turn (steps 0..1 -> to_seq = 2).
  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'first prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'first reply' },
  ])
  const idleTail = await node.peer.call('session.items', { session_id: SESSION, limit: 1, lazy_images: true })
  assert.equal(idleTail.to_seq, 2)
  assert.equal(idleTail.committed_to_seq, undefined, 'idle exported transcript omits committed_to_seq')

  // Start Turn 2 and inflate synthetic liveSteps with thinking, pre-tool text, and multiple tool calls/results.
  await node.peer.call('session.send', { session_id: SESSION, text: 'busy turn', client_msg_id: 'app-busy-1' })
  await promptCount(1)
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'checking files' } })
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Inspecting first...' } })
  update({ sessionUpdate: 'tool_call', toolCallId: 'tc1', title: 'read_file', rawInput: { AbsolutePath: '/tmp/a' } })
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc1', status: 'completed', rawOutput: 'contents-a' })
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'checking second file' } })
  update({ sessionUpdate: 'tool_call', toolCallId: 'tc2', title: 'read_file', rawInput: { AbsolutePath: '/tmp/b' } })
  update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc2', status: 'completed', rawOutput: 'contents-b' })

  const liveTail = await until('synthetic liveSteps inflate to_seq past exported 6', async () => {
    const page = await node.peer.call('session.items', { session_id: SESSION, limit: 1, lazy_images: true })
    return page.to_seq >= 7 ? page : null
  }, 5_000)

  assert.ok(liveTail.to_seq >= 7, `expected inflated live to_seq >= 7, got ${liveTail.to_seq}`)
  assert.equal(liveTail.committed_to_seq, 2, 'committed_to_seq stays anchored at the exported prefix before liveSteps')
  assert.ok(liveTail.history, 'live tail reports a history generation')

  // Incremental after_seq reads carry the same watermark, so a forward reader can tell the live projection apart.
  const liveAfter = await node.peer.call('session.items', { session_id: SESSION, after_seq: 0, lazy_images: true })
  assert.equal(liveAfter.committed_to_seq, 2)
  assert.equal(liveAfter.to_seq, liveTail.to_seq)
  const liveUser = liveAfter.items.find((it) => it.client_msg_id === 'app-busy-1')
  assert.ok(liveUser && liveUser.seq > liveAfter.committed_to_seq, 'the live USER_INPUT lies above the watermark')
  // A bounded range read stays without it.
  const ranged = await node.peer.call('session.items', { session_id: SESSION, from_seq: 1, through_seq: 2, lazy_images: true })
  assert.equal(ranged.committed_to_seq, undefined)

  // Assistant uses an empty older page to verify the same source generation.
  const generation = await node.peer.call('session.items', { session_id: SESSION, before_seq: 1, limit: 1, lazy_images: true })
  assert.equal(generation.history, liveAfter.history)
  assert.deepEqual(generation.items, [])
  assert.ok(Buffer.byteLength(JSON.stringify(generation)) <= 4096)

  // Queue an incoming channel message while Turn 2 is active.
  const queuedRes = await node.peer.call('session.send', { session_id: SESSION, text: 'queued channel question', client_msg_id: 'feishu-queued-1' })
  assert.equal(queuedRes.queued, true)

  // End Turn 2 and write its shorter exported steps (2..3 instead of 2..9).
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'busy turn done' } })
  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'first prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'first reply' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: 'busy turn' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t2, content: 'busy turn done' },
  ])
  update({ end: true })

  // Queued Turn 3 starts automatically, finishes, and exports at steps 4..5 (seq 5..6, still <= inflated liveTail.to_seq).
  await promptCount(2)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'queued channel reply' } })
  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'first prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'first reply' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: 'busy turn' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t2, content: 'busy turn done' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t3, content: 'queued channel question' },
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t3, content: 'queued channel reply' },
  ])
  update({ end: true })

  const settledTail = await until('exported transcript settled without synthetic overlay', async () => {
    const page = await node.peer.call('session.items', { session_id: SESSION, limit: 1, lazy_images: true })
    return page.committed_to_seq === undefined && page.to_seq === 6 ? page : null
  }, 5_000)

  assert.ok(settledTail.to_seq < liveTail.to_seq, `expected shrunk to_seq (${settledTail.to_seq}) < inflated live to_seq (${liveTail.to_seq})`)
  assert.notEqual(settledTail.history, liveTail.history, 'export replacement changes history generation')

  // Using committed_to_seq (2) finds the queued message and reply in one page.
  const fromCommitted = await node.peer.call('session.items', { session_id: SESSION, after_seq: liveTail.committed_to_seq, lazy_images: true })
  const queuedUser = fromCommitted.items.find((it) => it.client_msg_id === 'feishu-queued-1')
  assert.ok(queuedUser, 'queued message keeps its client_msg_id after export')
  assert.ok(queuedUser.seq <= liveTail.to_seq, 'queued message seq lies at or below the inflated live to_seq')
  assert.ok(fromCommitted.items.some((it) => it.role === 'assistant' && it.text === 'queued channel reply'))

  // Reading past the inflated live to_seq (older hub without committed_to_seq) exposes both shrunk to_seq and changed history.
  const pastInflated = await node.peer.call('session.items', { session_id: SESSION, after_seq: liveTail.to_seq, lazy_images: true })
  assert.equal(pastInflated.items.length, 0)
  assert.equal(pastInflated.to_seq, 6)
  assert.notEqual(pastInflated.history, liveTail.history)
})
