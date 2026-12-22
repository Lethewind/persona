import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { isPidDead } from '../lib/acp.js'
import { POLICY_DIR_NAME, readPolicy, syncPolicy } from '../lib/policy.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { STALE_WORKING } from '../lib/work-progress.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const FORK_ID = '22222222-3333-4444-8555-666666666666'
const SESSION = `agy-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const SLOW = 15_000
const at = '2026-01-01T00:00:00Z'

const baseRecords = [
  { step_index: 0, type: 'USER_INPUT', content: 'First prompt' },
  { step_index: 1, type: 'PLANNER_RESPONSE', content: 'First answer' },
  { step_index: 2, type: 'USER_INPUT', content: 'Second prompt' },
  { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Second answer' },
].map((step) => ({ ...step, status: 'DONE', created_at: at }))

const nativeRecord = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})

const cancelledInputNative = nativeRecord({ step_index: 4, type: 'USER_INPUT', content: 'Interrupt me', status: 'DONE', created_at: at })

// A model change while Antigravity is busy waits for it to rest instead of being refused (#38181): the probe that a
// conversation still counts as busy. The probe's pick is dropped again so it never applies later.
async function assertModesHeld(node, calls, message = 'session.modes must wait while the conversation is busy') {
  const reply = await node.peer.call('session.modes', { session_id: SESSION, model: 'held-probe-model' })
  assert.equal(reply.queued, true, message)
  assert.ok(!calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'held-probe-model'), message)
  assert.equal((await node.peer.call('session.modes', { session_id: SESSION, cancel_queued_model: true })).cancelled, true, message)
}

async function setupSession(t, {
  extraNativeSteps = [],
  promptPlan = [{ holdForCancel: true, export: true, stopReason: 'cancelled' }],
  summaryStatus = 'CASCADE_RUN_STATUS_RUNNING',
  summarySteps,
  snapshotExtra = {},
  runtimeOpts = {},
  triggerStale = 'cancel', // 'cancel' | 'released' | 'none'
} = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-stale-working-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')

  const nativeSteps = triggerStale === 'none'
    ? [...baseRecords.map(nativeRecord), ...extraNativeSteps]
    : [...baseRecords.map(nativeRecord), cancelledInputNative, ...extraNativeSteps]
  const stepCount = summarySteps ?? nativeSteps.length
  const snapshot = {
    status: 'CASCADE_RUN_STATUS_IDLE',
    forkId: FORK_ID,
    promptPlan,
    trajectory: { cascadeId: RAW, steps: nativeSteps },
    ...snapshotExtra,
  }
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify(snapshot))

  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const setSummary = (status, count, modifiedAt = new Date().toISOString()) => {
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(RAW, status, count, 'Stale working example', JSON.stringify([`file://${home}`]), modifiedAt)
  }
  setSummary(summaryStatus, stepCount)

  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)

  const node = await startFakeNode(t)
  const policyRoot = join(config, POLICY_DIR_NAME)
  const logsOut = []
  let runtime
  const startRuntime = (extraOpts = {}) => {
    runtime = createAgyRuntime({
      home, agyDir: config, agyBin: binary, policyRoot, socketPath: node.path,
      log: (line) => logsOut.push(line),
      ...runtimeOpts,
      ...extraOpts,
    })
    runtime.start()
    return runtime
  }
  startRuntime()
  t.after(async () => { await runtime?.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  await until('initial inventory', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), SLOW)

  const restart = async (extraOpts = {}) => {
    await runtime.stop()
    const before = node.all('runtime.sessions').length
    startRuntime(extraOpts)
    await until('restarted inventory', () => node.all('runtime.sessions').length > before && node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), SLOW)
    return runtime
  }

  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)

  if (triggerStale === 'cancel') {
    await node.peer.call('session.send', { session_id: SESSION, text: 'Interrupt me' })
    await until('held prompt reached fake agy', () => calls().some((c) => c.method === 'session/prompt'), SLOW)
    assert.equal((await node.peer.call('session.interrupt', { session_id: SESSION }))?.settled, true)
    await until('row settles out of working via withoutStaleWorking', () => runtime.idle() && row() && row().status !== 'working', SLOW)
  } else if (triggerStale === 'released') {
    await node.peer.call('session.send', { session_id: SESSION, text: 'Interrupt me' })
    await until('the foreground releases without a result', () => row()?.status === 'idle' && row().turn_error, SLOW)
  }

  return {
    node, get runtime() { return runtime }, restart, home, config, policyRoot, db,
    setSummary, calls, row, stepCount, logs: logsOut,
    brainDir: join(config, 'brain', RAW),
  }
}

test('prepareTranscript and readNativeError backfill unexported native errors under stale CASCADE_RUN_STATUS_RUNNING', async (t) => {
  const errorStep = {
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    metadata: { createdAt: '2026-01-01T00:00:05Z' },
    errorMessage: { error: { userErrorMessage: 'Native provider error 503', errorCode: 503 } },
  }
  // Keep the native prompt open after the foreground release so only the requested transcript reads the error.
  const { node, calls } = await setupSession(t, {
    extraNativeSteps: [errorStep],
    summarySteps: 6,
    triggerStale: 'released',
    runtimeOpts: { foregroundLimitMs: 250 },
  })

  assert.equal(
    calls().filter((c) => c.method === 'GetCascadeTrajectorySteps').length,
    0,
    'precondition: foreground release must not have pre-fetched native errors',
  )
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.ok(
    calls().some((c) => c.method === 'GetCascadeTrajectorySteps'),
    'prepareTranscript/readNativeError should query GetCascadeTrajectorySteps when running status is stale',
  )
  assert.equal(page.items.at(-1)?.text, 'API Error: Native provider error 503')
})

test('session.modes respects withoutStaleWorking and still blocks on genuine new native steps', async (t) => {
  const { node, calls, setSummary, stepCount } = await setupSession(t)

  await node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.ok(calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'test-model'))

  setSummary('CASCADE_RUN_STATUS_RUNNING', stepCount + 1)
  // A reasoning-effort change is a model change on Antigravity (each effort is a variant). During a reply it waits for
  // the reply to end instead of being refused (#38181, pending-model.test.js); picking the running model changes nothing.
  assert.deepEqual(await node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' }), { ok: true })
  assert.deepEqual(await node.peer.call('session.modes', { session_id: SESSION, model: 'other-model' }), { ok: true, queued: true })
  assert.equal(calls().filter((c) => c.method === 'session/set_model').length, 1)
})

test('session.fork respects withoutStaleWorking and still blocks on genuine new native steps', async (t) => {
  const { node, setSummary, stepCount } = await setupSession(t)

  const forked = await node.peer.call('session.fork', { session_id: SESSION })
  assert.equal(forked.session_id, `agy-${FORK_ID}`)

  setSummary('CASCADE_RUN_STATUS_RUNNING', stepCount + 1)
  await assert.rejects(
    node.peer.call('session.fork', { session_id: SESSION }),
    /Wait for the current turn to finish before branching/,
  )
})

test('session.send supervision policy changes respect withoutStaleWorking and still block on genuine new native steps', async (t) => {
  // 1. Stale CASCADE_RUN_STATUS_RUNNING at the recorded mark allows a supervision policy change.
  const accepted = await setupSession(t, {
    promptPlan: [
      { holdForCancel: true, export: true, stopReason: 'cancelled' },
      { reply: 'Policy cleared.', stopReason: 'end_turn' },
    ],
  })
  syncPolicy(accepted.policyRoot, RAW, 'Keep replies brief.')
  assert.equal(readPolicy(accepted.policyRoot, RAW), 'Keep replies brief.')
  await accepted.node.peer.call('session.send', { session_id: SESSION, text: 'Continue', supervision_instructions: '' })
  await until('accepted policy-change turn finishes cleanly', () => accepted.runtime.idle() && readPolicy(accepted.policyRoot, RAW) === '', SLOW)

  // 2. Against a fresh stale-working session (staleWorkingAt populated, runtime idle), advancing step_count
  // past staleWorkingAt represents genuine running native work and must reject policy changes as busy.
  const blocked = await setupSession(t)
  syncPolicy(blocked.policyRoot, RAW, 'Restored policy.')
  assert.equal(blocked.runtime.idle(), true)
  blocked.setSummary('CASCADE_RUN_STATUS_RUNNING', blocked.stepCount + 1)
  await assert.rejects(
    blocked.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked', supervision_instructions: '' }),
    /Wait for the current turn to finish before changing supervision policy/,
  )
})

test('session.rewind succeeds under stale CASCADE_RUN_STATUS_RUNNING, survives async SQLite lag, and re-anchors staleWorkingAt to target.index', async (t) => {
  const { node, calls, home, setSummary, row, stepCount } = await setupSession(t, {
    snapshotExtra: { holdAfterRevertOnce: true },
  })

  const rewinding = node.peer.call('session.rewind', {
    session_id: SESSION,
    prompt: 'Second prompt',
    occurrence: 1,
    prompts_after: 1,
    restore: 'conversation',
  })
  try {
    // Simulate real-world async SQLite lag: RevertToCascadeStep returned, GetCascadeTrajectory is paused, and
    // conversation_summaries.db still holds the pre-rewind step_count (5) while a concurrent reader runs.
    await until('after-revert trajectory held', () => existsSync(join(home, 'after-trajectory-held')), SLOW)
    setSummary('CASCADE_RUN_STATUS_RUNNING', stepCount)
    await node.peer.call('session.items', { session_id: SESSION })
    // Now let SQLite finish syncing step_count down to target.index (2), still with stale RUNNING status.
    setSummary('CASCADE_RUN_STATUS_RUNNING', 2)
  } finally {
    writeFileSync(join(home, 'release-after-trajectory'), '')
  }

  const res = await rewinding
  assert.equal(res.prompt, 'Second prompt')

  // Because staleWorkingAt was re-anchored AFTER SQLite synced to target.index (2), the concurrent reader during
  // async SQLite lag could not delete staleWorkingAt, and the rewound row stays non-working at step_count=2.
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Settled after rewind' })
  await until('rewound row stays non-working at target.index', () => row()?.title === 'Settled after rewind' && row()?.status !== 'working', SLOW)

  // Once new native work advances step_count to 3 (> target.index 2, even though <= pre-rewind mark 5),
  // it must be detected as working and guard modes and rewind again.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 3)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Refresh after rewind' })
  await until('new native turn at lower step_count is reported working', () => row()?.title === 'Refresh after rewind' && row()?.status === 'working', SLOW)
  await assertModesHeld(node, calls)
  await assert.rejects(
    node.peer.call('session.rewind', {
      session_id: SESSION,
      prompt: 'First prompt',
      occurrence: 1,
      prompts_after: 0,
      restore: 'conversation',
    }),
    /Wait for the current turn to finish before rewinding/,
  )
})

test('session.rewind on a non-stale idle session does not inject staleWorkingAt', async (t) => {
  const { node, setSummary, row } = await setupSession(t, {
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    triggerStale: 'none',
  })

  const res = await node.peer.call('session.rewind', {
    session_id: SESSION,
    prompt: 'Second prompt',
    occurrence: 1,
    prompts_after: 0,
    restore: 'conversation',
  })
  assert.equal(res.prompt, 'Second prompt')

  // Even at step_count === target.index (2), a real RUNNING summary must show working because the session was
  // never stale-working prior to the rewind.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 2)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Running after clean rewind' })
  await until('non-stale rewind does not mask RUNNING at target.index', () => row()?.title === 'Running after clean rewind' && row()?.status === 'working', SLOW)
})

test('withoutStaleWorking masks stale CANCELING and BUSY summaries after cancel and unmasks when step_count advances', async (t) => {
  for (const staleStatus of ['CASCADE_RUN_STATUS_CANCELING', 'CASCADE_RUN_STATUS_BUSY']) {
    const { node, setSummary, row, stepCount } = await setupSession(t, { summaryStatus: staleStatus })
    assert.notEqual(row().status, 'working', `stale ${staleStatus} must not stay working after cancel`)

    setSummary(staleStatus, stepCount + 1)
    await node.peer.call('session.rename', { session_id: SESSION, title: `Active ${staleStatus}` })
    await until(
      `new native step unmasks ${staleStatus}`,
      () => row()?.title === `Active ${staleStatus}` && row()?.status === 'working',
      SLOW,
    )
  }
})

test('session.interrupt settles stale native-working summaries when no active turn exists and unmasks on newer steps', async (t) => {
  for (const staleStatus of ['CASCADE_RUN_STATUS_RUNNING', 'CASCADE_RUN_STATUS_CANCELING', 'CASCADE_RUN_STATUS_BUSY']) {
    const { node, calls, setSummary, row, stepCount } = await setupSession(t, {
      summaryStatus: staleStatus,
      triggerStale: 'none',
    })

    await until(
      `initial ${staleStatus} row reports working`,
      () => row()?.status === 'working',
      SLOW,
    )

    const res = await node.peer.call('session.interrupt', { session_id: SESSION })
    assert.equal(res?.settled, true)
    assert.equal(calls().some((c) => c.method === 'session/prompt'), false, 'must not spawn a prompt just to interrupt stale state')

    await until(
      `interrupt clears stale ${staleStatus} out of working`,
      () => row() && row().status !== 'working',
      SLOW,
    )

    setSummary(staleStatus, stepCount + 1)
    await node.peer.call('session.rename', { session_id: SESSION, title: `Resumed ${staleStatus}` })
    await until(
      `new native step unmasks ${staleStatus} after idle interrupt`,
      () => row()?.title === `Resumed ${staleStatus}` && row()?.status === 'working',
      SLOW,
    )
  }
})

test('persisted stale-working mark survives companion restart, unlocks modes and send, and unmasks on newer external steps', async (t) => {
  const fx = await setupSession(t, {
    snapshotExtra: {
      promptQueue: [
        { holdForCancel: true, export: true, stopReason: 'cancelled' },
        { export: true, reply: 'Recovered after restart.', stopReason: 'end_turn' },
      ],
    },
    runtimeOpts: { coldStartGateMs: 500 },
  })
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), String(fx.stepCount))

  // Restart with fresh empty in-memory staleWorkingAt while conversation_summaries.db still holds RUNNING.
  fx.logs.length = 0
  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working', 'restarted companion keeps stale RUNNING masked')

  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.ok(fx.calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'test-model'))
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'cold-start gate must not treat persisted stale RUNNING as external_native_working',
  )

  // Genuine external progress (step_count advancing past the persisted mark) unmasks and blocks again.
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', fx.stepCount + 1)
  await assertModesHeld(fx.node, fx.calls)
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), '', 'unmask clears persisted stale mark')

  // Re-mark via idle interrupt, restart again, and verify send with restart_worker recovers cleanly.
  assert.equal((await fx.node.peer.call('session.interrupt', { session_id: SESSION }))?.settled, true)
  await fx.restart()
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Resume after restart', restart_worker: true })
  await until('recovered turn completes cleanly', () => fx.runtime.idle() && fx.row()?.last_text === 'Recovered after restart.', SLOW)
})

test('normal turn completion while DB stays RUNNING persists stale mark across restart while genuine new external steps still block', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    summarySteps: 6,
    snapshotExtra: {
      promptQueue: [
        { export: true, reply: 'Settled turn one.', stopReason: 'end_turn' },
        { export: true, reply: 'Follow-up delivered.', stopReason: 'end_turn' },
      ],
    },
  })

  // Complete a real turn while conversation_summaries.db remains stuck at RUNNING (step_count=6).
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Finish cleanly' })
  await until('first turn settled with completion receipt and stale mark', () =>
    fx.runtime.idle() &&
    existsSync(join(fx.brainDir, '.persona-turn-completion')) &&
    readFileSync(join(fx.brainDir, '.persona-turn-completion'), 'utf8').trim() !== '' &&
    existsSync(join(fx.brainDir, STALE_WORKING)) &&
    readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim() === '6', SLOW)

  // Companion restarts with empty in-memory staleWorkingAt while DB still holds RUNNING at step_count=6.
  await fx.restart()
  assert.equal(fx.row()?.status, 'done', 'persisted stale mark keeps completed turn done across restart')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })

  // If external work advances step_count past the persisted mark, modes must reject as busy.
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 7)
  await assertModesHeld(fx.node, fx.calls)

  // Re-mark via idle interrupt, restart again, and verify follow-up send succeeds.
  assert.equal((await fx.node.peer.call('session.interrupt', { session_id: SESSION }))?.settled, true)
  await fx.restart()
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Follow-up after restart', restart_worker: true })
  await until('follow-up completed after stale RUNNING', () => fx.runtime.idle() && fx.row()?.last_text === 'Follow-up delivered.', SLOW)
})

test('dead crashed turn owner immediately unlocks stuck RUNNING on restart while a live child worker stays protected', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    snapshotExtra: {
      promptQueue: [{ export: true, reply: 'Recovered from crash.', stopReason: 'end_turn' }],
    },
  })
  // Simulate a previous companion (999991) and its agy child (999992) killed mid-turn with fresh RUNNING in DB.
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')

  // While child agy (999992) is still alive, the runtime must keep protecting the active external turn.
  await fx.restart({ isPidDead: (pid) => pid === 999991 })
  assert.equal(fx.row()?.status, 'working', 'live child agy process must stay working')
  await assertModesHeld(fx.node, fx.calls)
  await assert.rejects(
    fx.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked', restart_worker: true }),
    /Antigravity session is busy/,
  )

  // Once both old companion and child agy are dead, restart immediately promotes the owner record to a step mark.
  await fx.restart({ isPidDead: (pid) => pid === 999991 || pid === 999992 })
  assert.notEqual(fx.row()?.status, 'working', 'dead crashed owner immediately clears working without quiet wait')
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), String(fx.stepCount))
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Recover now', restart_worker: true })
  await until('crashed session recovers and finishes new turn', () => fx.runtime.idle() && fx.row()?.last_text === 'Recovered from crash.', SLOW)
})

test('abandoned quiet RUNNING without markers unlocks modes, send_now, and cold-start gate while fresh activity or task logs stay protected', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    snapshotExtra: {
      promptQueue: [
        { holdForCancel: true, export: true, stopReason: 'cancelled' },
        { export: true, reply: 'Sent from recovered queue.', stopReason: 'end_turn' },
      ],
    },
    runtimeOpts: { coldStartGateMs: 500 },
  })

  // Queue a follow-up during an active turn with test-model already active so modes warm-loads ACP without invalidating resumeKey.
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Opening turn', model: 'test-model' })
  await until('opening prompt active', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Queued after crash', client_msg_id: 'q-after-crash' }))?.queued, true)
  await until('queued message visible on row', () => fx.row()?.queued?.[0] === 'Queued after crash', SLOW)

  // Simulate companion restart onto a pre-existing stuck DB with NO stale marker and NO completion receipt.
  await fx.runtime.stop()
  rmSync(join(fx.brainDir, STALE_WORKING), { force: true })
  rmSync(join(fx.brainDir, '.persona-turn-completion'), { force: true })
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  const staleAt = new Date(Date.now() - 25 * 60_000)
  utimesSync(transcriptPath, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 5, staleAt.toISOString())

  // Restart with a fresh active task log first: must stay protected as busy.
  const tasksDir = join(fx.brainDir, '.system_generated', 'tasks')
  mkdirSync(tasksDir, { recursive: true })
  const taskLog = join(tasksDir, 'task-active.log')
  writeFileSync(taskLog, 'still running\n')
  await fx.restart()
  assert.equal(fx.row()?.status, 'working', 'fresh task log keeps quiet RUNNING protected')
  await assertModesHeld(fx.node, fx.calls)
  await assert.rejects(
    fx.node.peer.call('session.queue.send_now', { session_id: SESSION }),
    /Antigravity session is busy/,
  )

  // Age the task log past the quiet window: abandoned RUNNING self-heals across list, cold-start gate, modes, and send_now.
  utimesSync(taskLog, staleAt, staleAt)
  fx.logs.length = 0
  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working', 'abandoned Persona-managed RUNNING self-heals out of working')
  assert.deepEqual(fx.row()?.queued, ['Queued after crash'])

  // Calling modes warm-loads the session into ACP; send_now immediately afterwards must still succeed.
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'abandoned RUNNING must not block cold-start gate with external_native_working',
  )
  await fx.node.peer.call('session.queue.send_now', { session_id: SESSION })
  await until('recovered queued message delivered after abandoned RUNNING', () =>
    fx.runtime.idle() && fx.row()?.last_text === 'Sent from recovered queue.', SLOW)
})

test('mid-turn prompt failure persists stale-working mark so restart does not deadlock on stuck RUNNING', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    snapshotExtra: {
      promptQueue: [
        { error: 'upstream failure' },
        { export: true, reply: 'Recovered after failed turn.', stopReason: 'end_turn' },
      ],
    },
  })

  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Trigger failure' })
  await until('failed turn settled with persisted stale mark', () =>
    fx.runtime.idle() && fx.row()?.turn_error?.includes('upstream failure') &&
    existsSync(join(fx.brainDir, STALE_WORKING)) &&
    readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim() === String(fx.stepCount), SLOW)

  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Retry after restart', restart_worker: true })
  await until('retry succeeds after restart', () => fx.runtime.idle() && fx.row()?.last_text === 'Recovered after failed turn.', SLOW)
})

test('abandoned unowned native RUNNING skips cold-start gate and allows modes while fresh external RUNNING blocks', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    runtimeOpts: { coldStartGateMs: 500 },
  })
  // Fresh external RUNNING must block session.modes.
  await assertModesHeld(fx.node, fx.calls)

  // Age both the transcript and summary past the quiet threshold without any Persona ownership markers.
  const staleAt = new Date(Date.now() - 25 * 60_000)
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  utimesSync(transcriptPath, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', fx.stepCount, staleAt.toISOString())
  fx.logs.length = 0
  await fx.restart()

  // Passive inventory preserves unowned native working status, while cold-start gate and explicit modes recover cleanly.
  assert.equal(fx.row()?.status, 'working')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'abandoned unowned native RUNNING must not emit external_native_working in cold-start gate',
  )
})

test('live crashed turn owner stays busy across quiet files past staleNativeWorkingMs, including EPERM fail-closed, until both pids exit', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    snapshotExtra: {
      promptQueue: [
        { holdForCancel: true, export: true, stopReason: 'cancelled' },
        { export: true, reply: 'Recovered after both pids died.', stopReason: 'end_turn' },
      ],
    },
    runtimeOpts: { coldStartGateMs: 30 },
  })

  // Queue a follow-up before restart so session.queue.send_now exercises the busy gate.
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Opening turn', model: 'test-model' })
  await until('opening prompt active', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Queued during live owner', client_msg_id: 'q-live-owner' }))?.queued, true)
  await until('queued message visible on row', () => fx.row()?.queued?.[0] === 'Queued during live owner', SLOW)

  // Stop runtime, backdate DB, transcript, summary, and task log past staleNativeWorkingMs (default 16 min),
  // and persist an owner record (p:<ownerPid>:<childPid>).
  await fx.runtime.stop()
  rmSync(join(fx.brainDir, '.persona-turn-completion'), { force: true })
  const staleAt = new Date(Date.now() - 25 * 60_000)
  const convDir = join(fx.config, 'conversations')
  mkdirSync(convDir, { recursive: true })
  const convDb = join(convDir, `${RAW}.db`)
  writeFileSync(convDb, 'stub')
  utimesSync(convDb, staleAt, staleAt)
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  utimesSync(transcriptPath, staleAt, staleAt)
  const tasksDir = join(fx.brainDir, '.system_generated', 'tasks')
  mkdirSync(tasksDir, { recursive: true })
  const taskLog = join(tasksDir, 'task-quiet.log')
  writeFileSync(taskLog, 'long running step\n')
  utimesSync(taskLog, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 5, staleAt.toISOString())
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')

  const errCode = (code) => Object.assign(new Error(code), { code })
  const killByState = (states) => (pid) => {
    const state = states[pid]
    if (state === 'alive') return true
    throw errCode(state || 'ESRCH')
  }

  const protectedCases = [
    ['dead companion with live child worker', { 999991: 'ESRCH', 999992: 'alive' }],
    ['live companion with dead child worker', { 999991: 'alive', 999992: 'ESRCH' }],
    ['EPERM fail-closed on companion with dead child', { 999991: 'EPERM', 999992: 'ESRCH' }],
    ['dead companion with EPERM fail-closed on child', { 999991: 'ESRCH', 999992: 'EPERM' }],
  ]

  for (const [label, states] of protectedCases) {
    fx.logs.length = 0
    const killFn = killByState(states)
    await fx.restart({ coldStartGateMs: 30, isPidDead: (pid) => isPidDead(pid, killFn) })
    assert.equal(fx.row()?.status, 'working', `${label}: listSessions must keep working`)
    await fx.node.peer.call('launchers.models', { refresh: true })
    assert.ok(
      fx.logs.some((line) => line.includes('"source":"external_native_working"')),
      `${label}: coldStartBusy must report external_native_working`,
    )
    await assertModesHeld(fx.node, fx.calls, `${label}: session.modes must stay blocked`)
    await assert.rejects(
      fx.node.peer.call('session.queue.send_now', { session_id: SESSION }),
      /Antigravity session is busy/,
      `${label}: session.queue.send_now must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.fork', { session_id: SESSION }),
      /Wait for the current turn to finish before branching/,
      `${label}: session.fork must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.rewind', {
        session_id: SESSION,
        prompt: 'Second prompt',
        occurrence: 1,
        prompts_after: 0,
        restore: 'conversation',
      }),
      /Wait for the current turn to finish before rewinding/,
      `${label}: session.rewind must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked restart', restart_worker: true }),
      /Antigravity session is busy/,
      `${label}: session.send restart_worker must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked policy', supervision_instructions: 'New policy.' }),
      /Wait for the current turn to finish before changing supervision policy/,
      `${label}: session.send policy change must stay blocked`,
    )
    assert.equal(
      readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(),
      'p:999991:999992',
      `${label}: owner marker must remain intact`,
    )
  }

  // Once both owner and child exit (ESRCH), restart upgrades the owner marker to a step mark and unlocks recovery.
  fx.logs.length = 0
  const bothDead = killByState({ 999991: 'ESRCH', 999992: 'ESRCH' })
  await fx.restart({ coldStartGateMs: 30, isPidDead: (pid) => isPidDead(pid, bothDead) })
  assert.notEqual(fx.row()?.status, 'working', 'dead owner and child must clear working')
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), '5', 'dead owner upgrades to step mark')
  await fx.node.peer.call('launchers.models', { refresh: true })
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'dead owner must not trigger external_native_working in coldStartBusy',
  )
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  const forked = await fx.node.peer.call('session.fork', { session_id: SESSION })
  assert.equal(forked.session_id, `agy-${FORK_ID}`)
  await fx.node.peer.call('session.queue.send_now', { session_id: SESSION })
  await until('queued message delivers after dead owner recovery', () =>
    fx.runtime.idle() && fx.row()?.last_text === 'Recovered after both pids died.', SLOW)
})

test('unexpected agy acp exit (code=2) guards against late SQLite RUNNING flush while genuine new external steps still unmask', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-crash-stale-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const setSummary = (status, count, modifiedAt = new Date().toISOString()) => {
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(RAW, status, count, 'Crash stale example', JSON.stringify([`file://${home}`]), modifiedAt)
  }
  // Start IDLE at step_count=4 so finishNative is NOT nativeWorking when agy acp crashes.
  setSummary('CASCADE_RUN_STATUS_IDLE', 4)

  const crashFake = join(home, 'fake-crash-acp.mjs')
  writeFileSync(crashFake, `
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...v }) + '\\n')
createInterface({ input: process.stdin }).on('line', (line) => {
  const req = JSON.parse(line)
  if (req.method === 'initialize') return send({ id: req.id, result: { agentInfo: { version: '1.6.0' }, agentCapabilities: { sessionCapabilities: {} } } })
  if (req.method === 'session/resume' || req.method === 'session/new') {
    return send({ id: req.id, result: { sessionId: req.params?.sessionId || '${RAW}', modes: { currentModeId: 'default', availableModes: [{ id: 'default', name: 'Default' }] }, models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }] } } })
  }
  if (req.method === 'session/prompt') process.exit(2)
  if (req.id !== undefined) send({ id: req.id, result: {} })
})
`)
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${crashFake}' "$@"\n`)
  chmodSync(binary, 0o700)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir: config, agyBin: binary, socketPath: node.path, log: () => {} })
  runtime.start()
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  await until('initial inventory', () => row()?.status === 'done', SLOW)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Trigger crash' })
  await until('crash settled with turn_error', () => runtime.idle() && row()?.turn_error === 'agy acp exited (2)', SLOW)
  assert.notEqual(row()?.status, 'working')
  assert.equal(row()?.turn_error_kind, 'transient')
  assert.equal(readFileSync(join(config, 'brain', RAW, STALE_WORKING), 'utf8').trim(), '4')

  // Simulate a post-crash SQLite WAL flush bumping step_count (4 -> 5) with RUNNING status.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 5)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'After post-crash flush' })
  await until('post-crash flush stays non-working', () => row()?.title === 'After post-crash flush' && row()?.status !== 'working', SLOW)
  assert.equal(readFileSync(join(config, 'brain', RAW, STALE_WORKING), 'utf8').trim(), '5')

  // A subsequent genuinely new external process writing further steps (5 -> 6) still unmasks working.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 6)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Desktop took over' })
  await until('genuine new external steps unmask working', () => row()?.title === 'Desktop took over' && row()?.status === 'working', SLOW)
})

test('same-process dead childPid owner record immediately unlocks stuck RUNNING without quiet wait', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
  })
  writeFileSync(join(fx.brainDir, STALE_WORKING), `p:${process.pid}:999992\n`)
  await fx.restart({ isPidDead: (pid) => pid === 999992 })
  assert.notEqual(fx.row()?.status, 'working', 'same-process dead childPid must immediately clear working')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
})
