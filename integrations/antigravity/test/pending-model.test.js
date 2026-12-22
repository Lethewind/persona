// A model change (also a thinking effort: on Antigravity each is a model variant) made while an Antigravity conversation
// replies is kept for after the reply (#38181; docs/protocol/protocol.md "Queuing a model change").
import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createPendingModels, PENDING_MODEL, PENDING_MODEL_TTL_MS } from '../lib/pending-model.js'
import { POLICY_DIR_NAME } from '../lib/policy.js'
import { createAgyRuntime } from '../lib/runtime.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const SLOW = 15_000
const at = '2026-01-01T00:00:00Z'

const baseRecords = [
  { step_index: 0, type: 'USER_INPUT', content: 'First prompt' },
  { step_index: 1, type: 'PLANNER_RESPONSE', content: 'First answer' },
].map((step) => ({ ...step, status: 'DONE', created_at: at }))

const nativeRecord = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})

async function setup(t, { promptPlan = [], snapshotExtra = {}, beforeStart } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-pending-model-'))
  const config = join(home, 'config')
  const brain = join(config, 'brain', RAW)
  const logs = join(brain, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({
    status: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan,
    trajectory: { cascadeId: RAW, steps: baseRecords.map(nativeRecord) },
    ...snapshotExtra,
  }))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const setSummary = (status, count = baseRecords.length) => {
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(RAW, status, count, 'Pending model example', JSON.stringify([`file://${home}`]), new Date().toISOString())
  }
  setSummary('CASCADE_RUN_STATUS_IDLE')
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  beforeStart?.({ home, config, brain })

  const node = await startFakeNode(t)
  const logLines = []
  let runtime
  const startRuntime = () => {
    runtime = createAgyRuntime({
      home, agyDir: config, agyBin: binary, policyRoot: join(config, POLICY_DIR_NAME), socketPath: node.path,
      log: (line) => logLines.push(line), pendingModelCheckMs: 50,
    })
    runtime.start()
  }
  startRuntime()
  t.after(async () => { await runtime?.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  await until('initial inventory', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), SLOW)

  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const modelCalls = () => calls().filter((c) => c.method === 'session/set_model').map((c) => c.params?.modelId)
  const prompts = () => calls().filter((c) => c.method === 'session/prompt')
  const release = (name) => writeFileSync(join(home, name), '')
  const restart = async () => {
    await runtime.stop()
    const before = node.all('runtime.sessions').length
    startRuntime()
    await until('restarted inventory', () => node.all('runtime.sessions').length > before && row(), SLOW)
  }
  // a reply that runs until release(name)
  const replying = async (name, text = 'Go on') => {
    const before = prompts().length
    const sent = node.peer.call('session.send', { session_id: SESSION, text })
    await until(`${name} reached agy`, () => prompts().length > before, SLOW)
    return sent
  }
  return { node, get runtime() { return runtime }, home, brain, calls, row, modelCalls, prompts, release, replying, restart, setSummary, logs: logLines }
}

const held = (name, reply = 'Done.') => ({ holdUntil: name, export: true, reply })

test('a model picked during a reply waits for it to end, the last pick winning', async (t) => {
  const s = await setup(t, { promptPlan: [held('release-1')] })
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  assert.deepEqual(s.modelCalls(), ['gemini-base'], 'a pick at rest applies at once')
  await until('row offers the queue', () => s.row()?.capabilities?.model_queue === true, SLOW)

  await s.replying('release-1')
  const first = await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-a' })
  assert.equal(first.queued, true)
  await until('row names the pending model', () => s.row()?.pending_model?.model === 'gemini-a', SLOW)
  const second = await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-b', queue: true })
  assert.equal(second.queued, true)
  await until('the later pick replaces it', () => s.row()?.pending_model?.model === 'gemini-b', SLOW)
  assert.deepEqual(s.modelCalls(), ['gemini-base'], 'nothing changes while the reply runs')
  assert.ok(existsSync(join(s.brain, PENDING_MODEL)), 'kept on disk')

  s.release('release-1')
  await until('applied once the reply ends', () => s.modelCalls().includes('gemini-b') && !s.row()?.pending_model, SLOW)
  assert.deepEqual(s.modelCalls(), ['gemini-base', 'gemini-b'])
  assert.equal(s.row().model, 'gemini-b')
  assert.equal(readFileSync(join(s.brain, PENDING_MODEL), 'utf8').trim(), '', 'the file is cleared')
})

test('a message waiting behind the reply starts on the pending model', async (t) => {
  const s = await setup(t, { promptPlan: [held('release-1'), { export: true, reply: 'Second.' }] })
  const first = await s.replying('release-1', 'One')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-next' })).queued, true)
  const second = s.node.peer.call('session.send', { session_id: SESSION, text: 'Two' })
  s.release('release-1')
  await Promise.all([first, second])
  await until('second prompt sent', () => s.prompts().length === 2, SLOW)
  const order = s.calls().map((c) => c.method === 'session/set_model' ? `model:${c.params.modelId}` : c.method).filter((m) => m === 'session/prompt' || m.startsWith('model:'))
  assert.deepEqual(order, ['session/prompt', 'model:gemini-next', 'session/prompt'])
  await until('nothing pending', () => !s.row()?.pending_model, SLOW)
})

test('picking the running model or cancel_queued_model drops the pending one', async (t) => {
  const s = await setup(t, { promptPlan: [held('release-1')] })
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  await s.replying('release-1')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-a' })).queued, true)
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })).cancelled, true)
  await until('row clears', () => s.row() && !s.row().pending_model, SLOW)
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-a' })).queued, true)
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, cancel_queued_model: true })).cancelled, true)
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, cancel_queued_model: true })).applied, true)
  s.release('release-1')
  await until('reply ends', () => s.runtime.idle(), SLOW)
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.deepEqual(s.modelCalls(), ['gemini-base'], 'a dropped pick never applies')
})

test('a pick of the running model during a reply still applies the permission mode sent with it', async (t) => {
  const s = await setup(t, { promptPlan: [held('release-1')] })
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  await s.replying('release-1')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-a' })).queued, true)
  const reply = await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base', permission_mode: 'plan' })
  assert.equal(reply.cancelled, true)
  assert.equal(reply.permission_mode, 'plan')
  assert.ok(s.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), 'the mode reached agy')
  assert.deepEqual(s.modelCalls(), ['gemini-base'], 'and the model did not change')
  s.release('release-1')
  await until('reply ends', () => s.runtime.idle(), SLOW)
})

test('cancelling a change while it is being applied answers applied', async (t) => {
  const s = await setup(t, { promptPlan: [held('release-1')], snapshotExtra: { holdModels: { 'gemini-a': 'model-a-done' } } })
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  await s.replying('release-1')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-a' })).queued, true)
  s.release('release-1')
  await until('the change is being applied', () => s.modelCalls().includes('gemini-a'), SLOW)
  const reply = await s.node.peer.call('session.modes', { session_id: SESSION, cancel_queued_model: true })
  assert.equal(reply.applied, true)
  assert.equal(reply.cancelled, undefined)
  s.release('model-a-done')
  await until('applied and cleared', () => s.row() && !s.row().pending_model && s.row().model === 'gemini-a', SLOW)
})

test('a stopped reply still applies the change', async (t) => {
  const s = await setup(t, { promptPlan: [{ holdForCancel: true, export: true, stopReason: 'cancelled' }] })
  await s.replying('cancel')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, effort: 'high', model: 'gemini-x-high' })).queued, true)
  await until('row names it', () => s.row()?.pending_model?.model === 'gemini-x-high' && s.row().pending_model.effort === 'high', SLOW)
  await s.node.peer.call('session.interrupt', { session_id: SESSION })
  await until('applied after the stop', () => s.modelCalls().includes('gemini-x-high') && !s.row()?.pending_model, SLOW)
})

test('a run Antigravity makes on its own holds the change until it rests', async (t) => {
  const s = await setup(t)
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  s.setSummary('CASCADE_RUN_STATUS_RUNNING', baseRecords.length + 1)
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-a' })).queued, true)
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.deepEqual(s.modelCalls(), ['gemini-base'])
  s.setSummary('CASCADE_RUN_STATUS_IDLE', baseRecords.length + 1)
  await until('applied when Antigravity rests', () => s.modelCalls().includes('gemini-a') && !s.row()?.pending_model, SLOW)
})

test('a change Antigravity refuses is dropped with its error, and the conversation goes on', async (t) => {
  const s = await setup(t, { promptPlan: [held('release-1'), { export: true, reply: 'Still here.' }], snapshotExtra: { rejectModels: ['gemini-gone'] } })
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  await s.replying('release-1')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-gone' })).queued, true)
  s.release('release-1')
  await until('row shows the failure', () => s.row()?.pending_model?.error && s.row().pending_model.model === 'gemini-gone', SLOW)
  assert.equal(s.row().model, 'gemini-base')
  await s.node.peer.call('session.send', { session_id: SESSION, text: 'Next' })
  await until('the next message goes', () => s.prompts().length === 2, SLOW)
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, cancel_queued_model: true })).cancelled, true)
  await until('error cleared', () => s.row() && !s.row().pending_model, SLOW)
})

test('a pending change survives a runtime restart and applies once it rests', async (t) => {
  const s = await setup(t, { promptPlan: [held('never')] })
  await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-base' })
  await s.replying('never')
  assert.equal((await s.node.peer.call('session.modes', { session_id: SESSION, model: 'gemini-after' })).queued, true)
  await s.restart()
  await until('applied after the restart', () => s.modelCalls().includes('gemini-after') && s.row() && !s.row().pending_model, SLOW)
})

test('a pending change older than a day is dropped unapplied', async (t) => {
  const s = await setup(t, {
    beforeStart: ({ brain }) => writeFileSync(join(brain, PENDING_MODEL),
      JSON.stringify({ model: 'gemini-old', at: new Date(Date.now() - PENDING_MODEL_TTL_MS - 60_000).toISOString() })),
  })
  await new Promise((resolve) => setTimeout(resolve, 300))
  assert.equal(s.row().pending_model, undefined)
  assert.ok(!s.modelCalls().includes('gemini-old'))
})

test('pending model store: one per conversation, kept on disk, errors in memory only, expiry', () => {
  const files = new Map()
  let clock = Date.parse('2026-12-22T00:00:00Z')
  const store = createPendingModels({ read: (id) => files.get(id), write: (id, text) => files.set(id, text) }, () => clock)
  const a = store.set('a', 'm1', 'high')
  assert.deepEqual(JSON.parse(files.get('a')), { model: 'm1', effort: 'high', at: '2026-12-22T00:00:00.000Z' })
  store.set('a', 'm2')
  assert.equal(store.waiting('a').model, 'm2')
  assert.equal(store.clear('a', a), false, 'only the change it names')
  const b = store.waiting('a')
  store.fail('a', b, 'refused')
  assert.equal(store.get('a').error, 'refused')
  assert.equal(store.waiting('a'), undefined)
  assert.equal(files.get('a'), '')
  assert.deepEqual(store.waitingIds(), [])

  files.set('c', JSON.stringify({ model: 'm3', at: new Date(clock).toISOString() }))
  files.set('d', '{"model":1}')
  const reloaded = createPendingModels({ read: (id) => files.get(id), write: (id, text) => files.set(id, text) }, () => clock)
  reloaded.load('c'); reloaded.load('d')
  assert.equal(reloaded.waiting('c').model, 'm3')
  assert.equal(reloaded.get('d'), undefined)
  clock += PENDING_MODEL_TTL_MS
  assert.equal(reloaded.get('c'), undefined, 'expired')
  assert.equal(files.get('c'), '')
})
