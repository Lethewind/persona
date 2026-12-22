import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { cleanUserText, isCompactCommand, stepsToItems, transcriptStatus } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`
const AT = '2026-11-27T01:00:00Z'
const AT2 = '2026-11-27T01:15:00Z'
const AT3 = '2026-11-27T01:15:10Z'

test('isCompactCommand matches /compact with or without trailing instructions', () => {
  assert.equal(isCompactCommand('/compact'), true)
  assert.equal(isCompactCommand('  /COMPACT keep test failures  '), true)
  assert.equal(isCompactCommand('/compaction'), false)
  assert.equal(isCompactCommand('please run /compact'), false)
})

test('stepsToItems maps /compact and CHECKPOINT to divider notices without clearing lastText', () => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nhi\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Previous reply.', input_tokens: 4000, cache_read_tokens: 475000, output_tokens: 150 },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT2, content: '<USER_REQUEST>\n/compact\n</USER_REQUEST>', client_msg_id: 'cmp-1' },
    { step_index: 3, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: AT3, content: '# Resuming from compaction', input_tokens: 3797, cache_read_tokens: 478978, output_tokens: 6696 },
  ]
  const parsed = stepsToItems(steps)
  assert.equal(parsed.lastText, 'Previous reply.')
  assert.equal(parsed.usage.contextTokens, 0)
  assert.equal(parsed.usage.outputTokens, 150)
  assert.equal(parsed.items.some((it) => it.role === 'user' && it.text === '/compact'), false)
  const cmd = parsed.items.find((it) => it.role === 'system' && it.kind === 'notice' && it.text === '压缩上下文')
  assert.ok(cmd, 'expected CompactNotice item for /compact')
  assert.equal(cmd.client_msg_id, 'cmp-1')
  const cp = parsed.items.find((it) => it.role === 'system' && it.kind === 'notice' && it.text === '上下文已压缩')
  assert.ok(cp, 'expected CompactedNotice item for CHECKPOINT')
  assert.deepEqual(cp.compact, { pre_tokens: 482775 })

  const summary = stepsToItems(steps, { summaryOnly: true })
  assert.equal(summary.lastText, 'Previous reply.')
  assert.equal(summary.usage.contextTokens, 0)

  assert.equal(transcriptStatus(steps, { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 4 }), 'done')
})

test('post-checkpoint PLANNER_RESPONSE after standalone /compact preserves prior lastText across full, summary and cached prefix runs', () => {
  const AT4 = '2026-11-27T01:15:15Z'
  const AT5 = '2026-11-27T01:15:20Z'
  const AT6 = '2026-11-27T01:16:00Z'
  const baseSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nhi\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Previous reply.', input_tokens: 4000, cache_read_tokens: 475000, output_tokens: 150 },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT2, content: '<USER_REQUEST>\n/compact\n</USER_REQUEST>', client_msg_id: 'cmp-1' },
    { step_index: 3, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: AT3, content: '# Resuming from compaction', input_tokens: 3797, cache_read_tokens: 478978, output_tokens: 6696 },
  ]
  const withPostCompact = [
    ...baseSteps,
    { step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT4, thinking: 'Reviewing summary', content: '', tool_calls: [{ name: 'run_command', args: { CommandLine: 'pwd' } }] },
    { step_index: 5, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: AT4, content: '/tmp/work' },
    { step_index: 6, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT5, content: 'Context compaction completed.', input_tokens: 1200, cache_read_tokens: 15000, output_tokens: 20 },
  ]

  const parsed = stepsToItems(withPostCompact, { turnEnded: true })
  assert.equal(parsed.lastText, 'Previous reply.')
  // The prior turn's turn_duration stays bound to the user message; any post-compact turn_duration omits user_item_id.
  const durations = parsed.items.filter((it) => it.kind === 'turn_duration')
  assert.equal(durations[0].seq, 2)
  assert.ok(durations[0].turn_duration.user_item_id)
  if (durations[1]) assert.equal(durations[1].turn_duration.user_item_id, undefined)

  // Summary-only and incremental summaryState reuse keep the prior lastText.
  const baseSummary = stepsToItems(baseSteps, { summaryOnly: true })
  assert.equal(baseSummary.lastText, 'Previous reply.')
  const incSummary = stepsToItems(withPostCompact, { summaryOnly: true, startIndex: baseSteps.length, summaryState: baseSummary.summaryState })
  assert.equal(incSummary.lastText, 'Previous reply.')

  // Cached prefix reuse preserves compactTurn across step appends.
  const cacheKey = 'compact-post-checkpoint-prefix'
  const cachedBase = stepsToItems(baseSteps, { cacheKey, immutablePrefix: baseSteps.length })
  assert.equal(cachedBase.lastText, 'Previous reply.')
  const cachedExtended = stepsToItems(withPostCompact, { cacheKey, immutablePrefix: withPostCompact.length })
  assert.equal(cachedExtended.lastText, 'Previous reply.')

  // A subsequent real user message (including steered) clears compactTurn and updates lastText normally.
  const nextTurn = [
    ...withPostCompact,
    { step_index: 7, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT6, content: '<USER_REQUEST>\nnext question\n</USER_REQUEST>' },
    { step_index: 8, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT6, content: 'Next real reply.' },
  ]
  assert.equal(stepsToItems(nextTurn).lastText, 'Next real reply.')
  assert.equal(stepsToItems(nextTurn, { summaryOnly: true }).lastText, 'Next real reply.')

  // A CHECKPOINT immediately after a completed reply (without exported /compact USER_INPUT) also preserves lastText.
  const omittedInput = [
    baseSteps[0],
    baseSteps[1],
    { step_index: 2, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: AT3, content: '# Resuming from compaction' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT5, content: 'Context compaction completed.' },
  ]
  assert.equal(stepsToItems(omittedInput).lastText, 'Previous reply.')
  assert.equal(stepsToItems(omittedInput, { summaryOnly: true }).lastText, 'Previous reply.')

  // Mid-turn auto-compaction (no /compact and prior step was mid-work tool execution) still updates lastText.
  const midTurnAuto = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\ndo work\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Checking...', tool_calls: [{ name: 'run_command', args: { CommandLine: 'ls' } }] },
    { step_index: 2, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: AT, content: 'ok' },
    { step_index: 3, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: AT3, content: '# Auto checkpoint' },
    { step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT5, content: 'All done after auto-compact.' },
  ]
  assert.equal(stepsToItems(midTurnAuto).lastText, 'All done after auto-compact.')
  assert.equal(stepsToItems(midTurnAuto, { summaryOnly: true }).lastText, 'All done after auto-compact.')
})

test('sending /compact with CHECKPOINT export does not retry or report No response returned', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-compact-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  const cwd = join(dir, 'work')
  const logsDir = join(agyDir, 'brain', RAW, '.system_generated', 'logs')
  const cacheDir = join(agyDir, 'cache')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(cacheDir, { recursive: true })
  mkdirSync(cwd, { recursive: true })

  const transcriptPath = join(logsDir, 'transcript_full.jsonl')
  const initialSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nhi\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Before compact.', input_tokens: 4000, cache_read_tokens: 246000, output_tokens: 100 },
  ]
  writeFileSync(transcriptPath, initialSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')

  const dbPath = join(agyDir, 'conversation_summaries.db')
  const db = new DatabaseSync(dbPath)
  db.exec('PRAGMA journal_mode = WAL')
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle NUMERIC, killed NUMERIC, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(RAW, 'CASCADE_RUN_STATUS_IDLE', 2, 'Compact Test', JSON.stringify([`file://${cwd}`]), AT)
  db.close()

  writeFileSync(join(cacheDir, 'conversation_metadata.json'), JSON.stringify({
    conversations: { [RAW]: { title: 'Compact Test', workspace: cwd, last_modified: AT } },
  }))

  const callsPath = join(dir, 'acp-calls.jsonl')
  const fakeScriptPath = join(dir, 'fake-agy.mjs')
  const fakeBin = join(dir, 'fake-agy')
  const fakeScript = `import { appendFileSync } from 'node:fs'
import { createInterface } from 'node:readline'
import { DatabaseSync } from 'node:sqlite'

if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
const rl = createInterface({ input: process.stdin })
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  if (msg.method === 'initialize') return send({ id: msg.id, result: { protocolVersion: 1 } })
  if (msg.method === 'session/load') return send({ id: msg.id, result: { currentModeId: 'bypassPermissions' } })
  if (msg.method === 'session/prompt') {
    const text = (msg.params?.prompt || []).map((b) => b.text || '').join('\\n').trim()
    appendFileSync(${JSON.stringify(callsPath)}, JSON.stringify({ text }) + '\\n')
    const compactSteps = [
      { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: ${JSON.stringify(AT2)}, content: '<USER_REQUEST>\\n/compact\\n</USER_REQUEST>' },
      { step_index: 3, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: ${JSON.stringify(AT3)}, content: '# Resuming from compaction', input_tokens: 3000, cache_read_tokens: 247000, output_tokens: 5000 },
    ]
    appendFileSync(${JSON.stringify(transcriptPath)}, compactSteps.map((s) => JSON.stringify(s)).join('\\n') + '\\n')
    const d = new DatabaseSync(${JSON.stringify(dbPath)})
    d.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ? WHERE conversation_id = ?').run(4, ${JSON.stringify(AT3)}, ${JSON.stringify(RAW)})
    d.close()
    return send({ id: msg.id, result: { stopReason: 'end_turn' } })
  }
  send({ id: msg.id, result: {} })
})
`
  writeFileSync(fakeScriptPath, fakeScript)
  writeFileSync(fakeBin, `#!/bin/sh\nexec "${process.execPath}" "${fakeScriptPath}" "$@"\n`)
  chmodSync(fakeBin, 0o755)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home: dir,
    agyDir,
    agyBin: fakeBin,
    socketPath: node.path,
    exportPollMs: 20,
    transient401RetryDelayMs: 20,
    retryMs: 50,
  })
  runtime.start()
  t.after(async () => { await runtime.stop() })

  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === SESSION)
  await until('runtime registered', () => row()?.context_tokens === 250000)
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact' })
  await until('compaction settled', () => row()?.status === 'done' && !row()?.context_tokens)

  // Give retry window a moment to ensure no spurious retry occurs.
  await new Promise((r) => setTimeout(r, 80))
  const sentPrompts = readFileSync(callsPath, 'utf8').trim().split('\n').map((l) => JSON.parse(l))
  assert.equal(sentPrompts.length, 1, `expected exactly 1 /compact prompt, got ${sentPrompts.length}`)
  assert.equal(sentPrompts[0].text, '/compact')

  assert.equal(row().turn_error, undefined)
  assert.equal(row().last_text, 'Before compact.')

  const page = await node.peer.call('session.items', { session_id: SESSION, limit: 20 })
  assert.equal(page.items.some((it) => it.role === 'user' && it.text === '/compact'), false)
  assert.ok(page.items.some((it) => it.role === 'system' && it.kind === 'notice' && it.text === '压缩上下文'))
  const cp = page.items.find((it) => it.role === 'system' && it.kind === 'notice' && it.text === '上下文已压缩')
  assert.ok(cp)
  assert.deepEqual(cp.compact, { pre_tokens: 250000 })
})

async function setupCompactRuntime(t, { summaryStepCount = 2, promptHandler, runtimeOptions, initialEpoch }) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-compact-settle-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  const cwd = join(dir, 'work')
  const logsDir = join(agyDir, 'brain', RAW, '.system_generated', 'logs')
  const cacheDir = join(agyDir, 'cache')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(cacheDir, { recursive: true })
  mkdirSync(cwd, { recursive: true })

  if (initialEpoch) writeFileSync(join(agyDir, 'brain', RAW, '.persona-history-epoch'), initialEpoch)
  const transcriptPath = join(logsDir, 'transcript_full.jsonl')
  const initialSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nhi\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Before compact.', input_tokens: 4000, cache_read_tokens: 246000, output_tokens: 100 },
  ]
  writeFileSync(transcriptPath, initialSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')

  const dbPath = join(agyDir, 'conversation_summaries.db')
  const db = new DatabaseSync(dbPath)
  db.exec('PRAGMA journal_mode = WAL')
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle NUMERIC, killed NUMERIC, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(RAW, 'CASCADE_RUN_STATUS_IDLE', summaryStepCount, 'Compact Test', JSON.stringify([`file://${cwd}`]), AT)
  db.close()

  writeFileSync(join(cacheDir, 'conversation_metadata.json'), JSON.stringify({
    conversations: { [RAW]: { title: 'Compact Test', workspace: cwd, last_modified: AT } },
  }))

  const fakeScriptPath = join(dir, 'fake-agy.mjs')
  const fakeBin = join(dir, 'fake-agy')
  const fakeScript = `import { appendFileSync, existsSync } from 'node:fs'
import { createInterface } from 'node:readline'
import { DatabaseSync } from 'node:sqlite'

if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
const rl = createInterface({ input: process.stdin })
let promptIndex = 0, firstPrompt
const ctx = { rawId: ${JSON.stringify(RAW)}, transcriptPath: ${JSON.stringify(transcriptPath)}, dbPath: ${JSON.stringify(dbPath)}, at2: ${JSON.stringify(AT2)}, at3: ${JSON.stringify(AT3)}, appendFileSync, DatabaseSync,
  waitForRelease: (reply) => {
    const check = setInterval(() => {
      if (!existsSync(ctx.transcriptPath + '.release')) return
      clearInterval(check)
      reply()
    }, 20)
  },
}
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  if (msg.method === 'initialize') return send({ id: msg.id, result: { protocolVersion: 1 } })
  if (msg.method === 'session/load') return send({ id: msg.id, result: { currentModeId: 'bypassPermissions' } })
  if (msg.method === 'session/cancel') {
    appendFileSync(ctx.transcriptPath + '.cancel', msg.params.sessionId + '\\n')
    if (existsSync(ctx.transcriptPath + '.ack-cancel')) ctx.waitForRelease(() => {
      globalThis.compactAnswered = true
      send({ id: firstPrompt, result: { stopReason: 'cancelled' } })
    })
    return
  }
  if (msg.method === 'session/prompt') {
    firstPrompt ??= msg.id
    const idx = promptIndex++
    const text = (msg.params?.prompt || []).map((b) => b.text || '').join('\\n').trim()
    const handle = ${promptHandler.toString()}
    return handle({ msg, idx, text, send, ctx })
  }
  send({ id: msg.id, result: {} })
})
`
  writeFileSync(fakeScriptPath, fakeScript)
  writeFileSync(fakeBin, `#!/bin/sh\nexec "${process.execPath}" "${fakeScriptPath}" "$@"\n`)
  chmodSync(fakeBin, 0o755)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home: dir,
    agyDir,
    agyBin: fakeBin,
    socketPath: node.path,
    exportPollMs: 20,
    transient401RetryDelayMs: 20,
    retryMs: 50,
    ...runtimeOptions,
  })
  runtime.start()
  t.after(async () => { await runtime.stop() })
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === SESSION)
  await until('runtime registered', () => !!row())
  return { node, runtime, row, dbPath, transcriptPath, release: () => writeFileSync(transcriptPath + '.release', '') }
}

test('/compact emits session.compaction.settled on resolve even when summary_behind keeps status unknown', async (t) => {
  const { node, row, release } = await setupCompactRuntime(t, {
    summaryStepCount: 1, // behind step_index 1 so transcriptState stays unknown (summary_behind)
    promptHandler: ({ msg, send, ctx }) => ctx.waitForRelease(() => send({ id: msg.id, result: { stopReason: 'end_turn' } })),
  })
  assert.equal(row().status, 'unknown')
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact' })
  await until('runtime reports the standalone compaction', () => row()?.status === 'working' && row()?.compaction?.state === 'running')
  assert.ok(Date.parse(row().compaction.started_at))
  release()
  await until('compaction settled event emitted', () => node.all('session.compaction.settled').length === 1)
  assert.deepEqual(node.all('session.compaction.settled'), [{ session_id: SESSION }])
  await until('session list reflects summary_behind after compaction', () => row()?.status === 'unknown' && !row()?.compaction)
})

test('/compact emits session.compaction.settled with error on reject and cancellation', async (t) => {
  const { node } = await setupCompactRuntime(t, {
    summaryStepCount: 1,
    promptHandler: ({ msg, idx, send }) => {
      if (idx === 0) return send({ id: msg.id, error: { code: -32000, message: 'upstream compaction failed' } })
      return send({ id: msg.id, result: { stopReason: 'cancelled' } })
    },
  })
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact' })
  await until('rejection settlement emitted', () => node.all('session.compaction.settled').length === 1)
  assert.deepEqual(node.all('session.compaction.settled')[0], {
    session_id: SESSION,
    error: 'upstream compaction failed',
  })

  await node.peer.call('session.send', { session_id: SESSION, text: '/compact focus on tests' })
  await until('cancellation settlement emitted', () => node.all('session.compaction.settled').length === 2)
  assert.deepEqual(node.all('session.compaction.settled')[1], {
    session_id: SESSION,
    error: 'Compaction cancelled',
  })
})

test('non-compact prompts do not emit session.compaction.settled on resolve or reject', async (t) => {
  const { node, row, dbPath } = await setupCompactRuntime(t, {
    summaryStepCount: 2,
    promptHandler: ({ msg, idx, send, ctx }) => {
      if (idx === 0) {
        const steps = [
          { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: ctx.at2, content: '<USER_REQUEST>\nplease run /compact\n</USER_REQUEST>' },
          { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: ctx.at3, content: 'Sure, noted.' },
        ]
        ctx.appendFileSync(ctx.transcriptPath, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
        const d = new ctx.DatabaseSync(ctx.dbPath)
        d.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ? WHERE conversation_id = ?').run(4, ctx.at3, ctx.rawId)
        d.close()
        send({ method: 'session/update', params: { sessionId: msg.params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Sure, noted.' } } } })
        return send({ id: msg.id, result: { stopReason: 'end_turn' } })
      }
      return send({ id: msg.id, error: { code: -32000, message: 'normal prompt failed' } })
    },
  })
  // Hold the same kind of read snapshot as a concurrent session scan.
  // The fake native writer must still be able to finish the normal turn.
  const reader = new DatabaseSync(dbPath, { readOnly: true })
  try {
    reader.exec('BEGIN')
    assert.equal(reader.prepare('SELECT step_count FROM conversation_summaries WHERE conversation_id = ?').get(RAW).step_count, 2)
    await node.peer.call('session.send', { session_id: SESSION, text: 'please run /compact' })
    await until('normal turn settled', () => row()?.status === 'done' && row()?.last_text === 'Sure, noted.')
  } finally {
    reader.close()
  }
  await node.peer.call('session.send', { session_id: SESSION, text: 'trigger error' })
  await until('normal turn error surfaced', () => row()?.turn_error === 'normal prompt failed')
  assert.deepEqual(node.all('session.compaction.settled'), [])
})

// #28400: agy can keep working inside a /compact prompt after it wrote the checkpoint (a restart notice woke the model,
// which then left a background command running), so the prompt stays open. The fake writes the /compact input, then the
// checkpoint once `<transcript>.checkpoint` exists, then that work once `<transcript>.work` exists, and answers the
// /compact prompt only once `<transcript>.release` exists (or right at the checkpoint, with `<transcript>.answer-at-checkpoint`).
// Every later prompt is logged to `<transcript>.prompts` with whether the /compact prompt was still open, and answered at once.
function compactThenKeepWorking({ msg, idx, text, send, ctx }) {
  const at = () => new Date().toISOString()
  const step = (s) => ctx.appendFileSync(ctx.transcriptPath, JSON.stringify({ created_at: at(), ...s }) + '\n')
  const once = (flag, then) => {
    const check = setInterval(() => {
      if (!existsSync(ctx.transcriptPath + flag)) return
      clearInterval(check)
      then()
    }, 20)
  }
  if (idx === 0) {
    globalThis.nextStep = 2
    step({ step_index: globalThis.nextStep++, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: `<USER_REQUEST>\n${text}\n</USER_REQUEST>` })
    if (existsSync(ctx.transcriptPath + '.wake')) step({ step_index: globalThis.nextStep++, type: 'SYSTEM_MESSAGE', source: 'SYSTEM', status: 'DONE', content: 'Background task finished.' })
    once('.checkpoint', () => {
      step({ step_index: globalThis.nextStep++, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', content: '# Resuming from compaction', input_tokens: 3000, cache_read_tokens: 2000, output_tokens: 500 })
      const answer = () => {
        globalThis.compactAnswered = true
        ctx.appendFileSync(ctx.transcriptPath + '.answered', '')
        send({ id: msg.id, result: { stopReason: 'end_turn' } })
      }
      if (existsSync(ctx.transcriptPath + '.ack-cancel')) return
      if (existsSync(ctx.transcriptPath + '.answer-at-checkpoint')) return answer()
      if (existsSync(ctx.transcriptPath + '.wrap-up')) {
        step({ step_index: globalThis.nextStep++, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: '', tool_calls: [{ name: 'run_command', args: { CommandLine: 'pwd' } }] })
        step({ step_index: globalThis.nextStep++, type: 'GENERIC', source: 'MODEL', status: 'DONE', content: '/tmp/work' })
        step({ step_index: globalThis.nextStep++, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Context compacted.' })
        const db = new ctx.DatabaseSync(ctx.dbPath)
        db.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ?').run(globalThis.nextStep, at())
        db.close()
        return once('.release', answer)
      }
      once('.work', () => {
        step({ step_index: globalThis.nextStep++, type: 'SYSTEM_MESSAGE', source: 'SYSTEM', status: 'DONE', content: 'All your background tasks have been stopped due to server restart.' })
        const call = globalThis.nextStep++
        step({ step_index: call, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: '', tool_calls: [{ name: 'run_command', args: { CommandLine: 'sleep 1000' } }] })
        step({ step_index: globalThis.nextStep++, type: 'GENERIC', source: 'MODEL', status: 'RUNNING', content: `Tool is running as a background task with task id: ${ctx.rawId}/task-${call + 1}` })
      })
      once('.release', answer)
    })
    return
  }
  if (existsSync(ctx.transcriptPath + '.ack-cancel')) {
    send({ method: 'session/update', params: { sessionId: msg.params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Noted.' } } } })
  }
  ctx.appendFileSync(ctx.transcriptPath + '.prompts', JSON.stringify({ text, compactOpen: !globalThis.compactAnswered }) + '\n')
  step({ step_index: globalThis.nextStep++, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: `<USER_REQUEST>\n${text}\n</USER_REQUEST>` })
  step({ step_index: globalThis.nextStep++, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Noted.' })
  send({ id: msg.id, result: { stopReason: 'end_turn' } })
}

function compactFlags({ transcriptPath: transcript }) {
  const prompts = () => {
    try {
      return readFileSync(transcript + '.prompts', 'utf8').trim().split('\n').filter(Boolean).map((line) => JSON.parse(line))
    } catch {
      return []
    }
  }
  // The runtime handles the answer within a few polls; wait a little past it for anything its `finally` would emit.
  const answered = async () => {
    await until('the /compact prompt answered', () => existsSync(transcript + '.answered'))
    await new Promise((resolve) => setTimeout(resolve, 200))
  }
  return { flag: (name) => writeFileSync(transcript + name, ''), prompts, answered }
}

for (const params of [{ text: '/compact' }, { text: '/compact keep decisions', compact_only: true },
  { text: '/compact in brief', silent_compaction: true }]) {
  test(`standalone ${params.text} cancels only after a durable checkpoint and keeps the next input`, async t => {
    const initialEpoch = '1234abcd'
    const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking, summaryStepCount: 6, initialEpoch })
    const { node, row, transcriptPath } = setup
    const { flag, prompts } = compactFlags(setup)
    const brain = join(transcriptPath, '../../..')
    const epoch = join(brain, '.persona-history-epoch')
    const marker = join(brain, '.persona-turn-completion')
    writeFileSync(marker, 'obsolete')
    flag('.ack-cancel')
    await node.peer.call('session.send', { session_id: SESSION, ...params })
    await until('compact input', () => readFileSync(transcriptPath, 'utf8').includes('/compact'))
    appendFileSync(transcriptPath, JSON.stringify({ step_index: 3, type: 'CHECKPOINT', status: 'RUNNING' }) + '\n')
    await new Promise(resolve => setTimeout(resolve, 100))
    assert.equal(existsSync(transcriptPath + '.cancel'), false)
    const followUp = { session_id: SESSION, text: 'next', client_msg_id: 'next' }
    if (params.compact_only) assert.equal((await node.peer.call('session.send', followUp)).queued, true)
    flag('.checkpoint')
    await until('native cancellation', () => existsSync(transcriptPath + '.cancel'))
    assert.equal(readFileSync(marker, 'utf8').trim(), '')
    if (!params.compact_only) assert.equal((await node.peer.call('session.send', { ...followUp, steer: true })).queued, true)
    assert.deepEqual(prompts(), [])
    flag('.release')
    await until('next reply', () => row()?.last_text === 'Noted.' && !row()?.compaction)
    assert.deepEqual(prompts(), [{ text: 'next', compactOpen: false }])
    assert.equal(readFileSync(transcriptPath + '.cancel', 'utf8'), RAW + '\n')
    assert.deepEqual(node.all('session.compaction.settled'), [{ session_id: SESSION }])
    assert.equal(row().turn_error, undefined)
    await until('next turn completion', () => readFileSync(marker, 'utf8').includes(':'))
    // An equivalent handoff restores the original nonempty epoch.
    // A divergent handoff rotates it. The durable epoch must agree with
    // the published history in either ordering, even after a second read.
    const page = await node.peer.call('session.items', { session_id: SESSION, limit: 20 })
    const persisted = readFileSync(epoch, 'utf8').trim()
    assert.match(persisted, /^[a-f0-9]{8}$/)
    assert.ok(page.history.endsWith(`:projected:${persisted}`))
    const reread = await node.peer.call('session.items', { session_id: SESSION, limit: 20 })
    assert.equal(reread.history, page.history)
    for (const { items } of [page, reread]) {
      assert.equal(items.filter(item => item.role === 'user' && item.text === 'next').length, 1)
      assert.equal(items.filter(item => item.text === 'Noted.').length, 1)
    }
    assert.equal(page.items.some(item => item.text === '已中断'), false) // i18n-ignore
  })
}

test('a steer before the checkpoint keeps its native prompt open', async t => {
  const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking })
  const { node, transcriptPath } = setup
  const { flag, prompts, answered } = compactFlags(setup)
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact' })
  await node.peer.call('session.send', { session_id: SESSION, text: 'real question', steer: true })
  await until('native steer', () => prompts().length === 1)
  flag('.checkpoint')
  await until('settled', () => node.last('session.compaction.settled'))
  flag('.release')
  await answered()
  assert.equal(existsSync(transcriptPath + '.cancel'), false)
})

test('silent /compact keeps checkpoint, tool work and acknowledgement in one maintenance turn', async (t) => {
  const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking })
  const { node, row } = setup
  const { flag, answered } = compactFlags(setup)
  flag('.wrap-up')
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', silent_compaction: true })
  await until('compaction running', () => row()?.compaction?.state === 'running')
  flag('.checkpoint')
  await until('checkpoint observed', () => node.last('session.compaction.checkpoint') || node.last('session.compaction.settled'))
  assert.deepEqual(node.all('session.compaction.settled'), [])
  assert.deepEqual(node.all('session.compaction.checkpoint'), [{ session_id: SESSION }])
  assert.equal(row().compaction?.state, 'running')
  flag('.release')
  await answered()
  await until('prompt finished', () => !row()?.compaction && row()?.status === 'done')
  assert.deepEqual(node.all('session.compaction.settled'), [{ session_id: SESSION }])
  assert.equal(row().last_text, 'Before compact.')
})

test('a recognized compaction checkpoint logs only the transcript size and the delay since its last write (#35564)', async (t) => {
  const lines = []
  const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking, runtimeOptions: { log: (line) => lines.push(String(line)) } })
  const { node, row, transcriptPath } = setup
  const { flag, answered } = compactFlags(setup)
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', silent_compaction: true })
  await until('compaction running', () => row()?.compaction?.state === 'running')
  flag('.checkpoint')
  await until('checkpoint observed', () => node.last('session.compaction.checkpoint'))
  const seen = lines.filter((line) => line.includes('compaction checkpoint seen'))
  assert.equal(seen.length, 1, lines.join('\n'))
  const [, bytes, ms] = seen[0].match(/^agy compaction checkpoint seen: (\d+) B, (\d+) ms after the last transcript write$/)
  assert.ok(Number(bytes) > 0 && Number(bytes) <= statSync(transcriptPath).size)
  assert.ok(Number(ms) < 3000)
  flag('.release')
  await answered()
  assert.equal(lines.filter((line) => line.includes('compaction checkpoint seen')).length, 1)
})

test('silent /compact settles once when queued input reaches the open prompt after its checkpoint', async (t) => {
  const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking })
  const { node, row } = setup
  const { flag, prompts, answered } = compactFlags(setup)
  flag('.wake')
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', silent_compaction: true })
  await until('compaction running', () => row()?.compaction?.state === 'running')
  flag('.checkpoint')
  await until('checkpoint observed', () => node.last('session.compaction.checkpoint'))
  const queued = await node.peer.call('session.send', { session_id: SESSION, text: 'follow-up' })
  assert.equal(queued.queued, true)
  assert.deepEqual(node.all('session.compaction.settled'), [])
  flag('.work')
  await until('input steered', () => prompts().length === 1 && !row()?.compaction)
  assert.deepEqual(prompts(), [{ text: 'follow-up', compactOpen: true }])
  assert.deepEqual(node.all('session.compaction.settled'), [{ session_id: SESSION }])
  flag('.release')
  await answered()
  assert.equal(node.all('session.compaction.settled').length, 1)
})

test('a /compact turn settles its compaction at the checkpoint while agy keeps the prompt open (#28400)', async (t) => {
  const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking })
  const { node, row } = setup
  const { flag, answered } = compactFlags(setup)
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact keep the open questions' })
  await until('compaction running', () => row()?.compaction?.state === 'running')
  assert.deepEqual(node.all('session.compaction.settled'), [])

  flag('.checkpoint')
  await until('compaction settled at the checkpoint', () => node.all('session.compaction.settled').length === 1)
  assert.deepEqual(node.all('session.compaction.settled'), [{ session_id: SESSION }])
  await until('row stops reporting the compaction', () => !row()?.compaction)

  assert.equal(existsSync(setup.transcriptPath + '.cancel'), false, 'a user question after /compact must still run')
  flag('.work')
  flag('.release')
  await answered()
  assert.equal(node.all('session.compaction.settled').length, 1, 'the finally path must not settle a second time')
})

test("the owner's messages go into a /compact turn agy keeps working in after its checkpoint (#28400)", async (t) => {
  const setup = await setupCompactRuntime(t, {
    promptHandler: compactThenKeepWorking,
    runtimeOptions: { promptInactivityMs: 0, quietSettleMs: 80 },
  })
  const { node, row } = setup
  const { flag, prompts, answered } = compactFlags(setup)
  flag('.wake')
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact' })
  await until('compaction running', () => row()?.compaction?.state === 'running')

  const queued = await node.peer.call('session.send', {
    session_id: SESSION, text: 'sent during the compaction', client_msg_id: 'during-compact',
  })
  assert.equal(queued.queued, true)
  await until('message queued behind the compaction', () => row()?.queued?.length === 1)

  flag('.checkpoint')
  await until('compaction settled', () => node.all('session.compaction.settled').length === 1)
  // Settling alone does not move the queue: a /compact that answers now runs it as its own turn (next test).
  await new Promise((resolve) => setTimeout(resolve, 150))
  assert.deepEqual(row()?.queued, ['sent during the compaction'])
  assert.deepEqual(prompts(), [])

  flag('.work')
  await until('queued message steered into the open prompt', () => prompts().length === 1)
  assert.deepEqual(prompts()[0], { text: 'sent during the compaction', compactOpen: true })
  await until('queue emptied', () => !row()?.queued?.length)

  const later = await node.peer.call('session.send', { session_id: SESSION, text: 'sent while agy keeps working' })
  assert.notEqual(later.queued, true)
  await until('later message steered too', () => prompts().length === 2)
  assert.deepEqual(prompts()[1], { text: 'sent while agy keeps working', compactOpen: true })
  assert.equal(row()?.queued, undefined)

  await until('the later foreground settles while the compaction response is held', () => row()?.status === 'done')
  const page = await node.peer.call('session.items', { session_id: SESSION, limit: 20 })
  const delivered = page.items.find(item => item.client_msg_id === 'during-compact')
  assert.equal(delivered?.text, 'sent during the compaction')
  assert.equal(delivered?.queued, true)

  flag('.release')
  await answered()
  assert.equal(node.all('session.compaction.settled').length, 1)
})

test('a /compact that answers at its checkpoint still runs a queued message as its own turn (#28400)', async (t) => {
  const setup = await setupCompactRuntime(t, { promptHandler: compactThenKeepWorking })
  const { node, row } = setup
  const { flag, prompts } = compactFlags(setup)
  flag('.answer-at-checkpoint')
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact' })
  await until('compaction running', () => row()?.compaction?.state === 'running')
  const queued = await node.peer.call('session.send', { session_id: SESSION, text: 'next turn', client_msg_id: 'after-compact' })
  assert.equal(queued.queued, true)

  flag('.checkpoint')
  await until('queued message ran', () => prompts().length === 1)
  assert.deepEqual(prompts()[0], { text: 'next turn', compactOpen: false })
  assert.deepEqual(node.all('session.compaction.settled'), [{ session_id: SESSION }])
  const page = await node.peer.call('session.items', { session_id: SESSION, limit: 20 })
  const delivered = page.items.find(item => item.client_msg_id === 'after-compact')
  assert.equal(delivered?.text, 'next turn')
  assert.equal(delivered?.queued, undefined)
})

// #14686: silent and live /compact through the rewind fake, and agy's phantom /compact tail.
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))

const initialSteps = [
  { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: 'Inspect context' },
  {
    step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT,
    model: 'gemini-4-neon-high', content: 'Done.',
    input_tokens: 120000, cache_read_tokens: 210000, output_tokens: 450, context_window: 1048576,
  },
]

async function rewindFixture(t, promptPlan, verifyPersonaMcp = false) {
  const home = mkdtempSync(join(tmpdir(), 'agy-compact-'))
  const config = join(home, 'config')
  const assistantDir = join(home, '.persona', 'assistant')
  const logs = join(config, 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(assistantDir, { recursive: true })
  mkdirSync(logs, { recursive: true })
  const transcript = join(logs, 'transcript_full.jsonl')
  writeFileSync(transcript, initialSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({
    lazyService: true,
    status: 'CASCADE_RUN_STATUS_IDLE',
    trajectory: { cascadeId: RAW, steps: [] },
    promptPlan,
    confirmFirstMcp: verifyPersonaMcp,
  }))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', initialSteps.length, 'Main', JSON.stringify([pathToFileURL(assistantDir).href]), new Date().toISOString())
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir: config, agyBin: process.execPath, agyArgs: [FAKE, home, 'acp'],
    personadBin: process.execPath, socketPath: node.path, verifyPersonaMcp, log: () => {},
    transient401RetryDelayMs: 10, exportPollMs: 20,
  })
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === SESSION)
  await until('session listed', () => row()?.context_tokens === 330000)
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const items = () => node.peer.call('session.items', { session_id: SESSION })
  const appendCheckpoint = () => {
    const step = { step_index: 2, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: new Date().toISOString() }
    writeFileSync(transcript, [...initialSteps, step].map((s) => JSON.stringify(s)).join('\n') + '\n')
    db.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ? WHERE conversation_id = ?')
      .run(3, new Date().toISOString(), RAW)
  }
  return { node, row, calls, items, appendCheckpoint, idle: () => runtime.idle() }
}

test('/compact with CHECKPOINT export through the rewind fake resets context_tokens without an empty-response retry', async (t) => {
  const { node, row, calls, items, idle } = await rewindFixture(t, [{ export: true, skipInput: true, checkpoint: true }])
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', assistant: true })
  await until('compaction settled', () => idle() && row()?.context_tokens === undefined)
  const prompts = calls().filter((call) => call.method === 'session/prompt')
  assert.equal(prompts.length, 1)
  assert.deepEqual(prompts[0].params.prompt, [{ type: 'text', text: '/compact' }])
  assert.equal(row().turn_error, undefined)
  const page = await items()
  assert.deepEqual(page.items.at(-1), {
    ...page.items.at(-1), kind: 'notice', role: 'system', text: '上下文已压缩',
  })
  assert.equal(page.items.some((item) => /no response returned/i.test(item.text || '')), false)
})

test('the next turn after compaction confirms Persona MCP again even on the same worker', async (t) => {
  const { node, row, calls, idle } = await rewindFixture(t, [{ export: true, skipInput: true, checkpoint: true }], true)
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', assistant: true })
  await until('compaction settled', () => idle() && row()?.context_tokens === undefined)

  await assert.rejects(node.peer.call('session.send', { session_id: SESSION, text: 'Continue', assistant: true }), {
    code: 'agy_mcp_unavailable',
  })
  const resumes = calls().filter(({ method }) => method === 'session/resume')
  assert.equal(resumes.length, 4)
  assert.equal(new Set(resumes.map(({ worker }) => worker)).size, 1)
  assert.equal(calls().filter(({ method }) => method === 'session/prompt').length, 1)
})

test('silent /compact does not retry, emits no empty-response error, and picks up a delayed CHECKPOINT', async (t) => {
  const { node, row, calls, items, appendCheckpoint, idle } = await rewindFixture(t, [{}])
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', assistant: true })
  await until('silent /compact settled', idle)
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 1)
  assert.equal(row().turn_error, undefined)
  // No phantom unexported /compact user bubble when agy has not exported anything yet.
  assert.equal((await items()).items.some((item) => item.text === '/compact'), false)
  // A delayed CHECKPOINT written after prompt return is picked up by export polling and clears context_tokens.
  appendCheckpoint()
  await until('delayed checkpoint observed', () => row()?.context_tokens === undefined)
  const page = await items()
  assert.equal(page.items.at(-1).kind, 'notice')
  assert.equal(page.items.at(-1).text, '上下文已压缩')
})

test('a genuine ACP error during /compact is still published as turn_error', async (t) => {
  const { node, row, calls, idle } = await rewindFixture(t, [{ error: 'Compaction failed upstream' }])
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', assistant: true })
  await until('compact error published', () => idle() && row()?.turn_error === 'Compaction failed upstream')
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 1)
})

test('bare /compact USER_INPUT keeps the ordinal client_msg_id on its notice and on the next user message', () => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nHello\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Previous reply' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\n/compact\n</USER_REQUEST>' },
    { step_index: 3, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: AT, content: '# Resuming from a compaction' },
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nNext message\n</USER_REQUEST>' },
  ]
  const ordinals = []
  const full = stepsToItems(steps, {
    full: false,
    clientMsgIdFor: (_idx, text, ord) => {
      ordinals.push([ord, text])
      if (ord === 2) return 'manual-compact-1'
      if (ord === 3) return 'next-msg-id'
      return undefined
    },
  })
  assert.equal(full.items.some((item) => item.role === 'user' && item.text === '/compact'), false)
  const notices = full.items.filter((item) => item.kind === 'notice')
  assert.deepEqual(notices.map((n) => ({ role: n.role, text: n.text, client_msg_id: n.client_msg_id })), [
    { role: 'system', text: '压缩上下文', client_msg_id: 'manual-compact-1' },
    { role: 'system', text: '上下文已压缩', client_msg_id: undefined },
  ])
  assert.deepEqual(ordinals, [[1, 'Hello'], [2, '/compact'], [3, 'Next message']])
  assert.equal(full.items.at(-1).client_msg_id, 'next-msg-id')

  const fullBeforeNext = stepsToItems(steps.slice(0, 4), { full: false })
  const summaryBeforeNext = stepsToItems(steps.slice(0, 4), { full: false, summaryOnly: true })
  assert.equal(fullBeforeNext.lastText, 'Previous reply')
  assert.equal(summaryBeforeNext.lastText, 'Previous reply')
})

test('live and exported /compact with USER_INPUT never emits a /compact user bubble', async (t) => {
  const { node, row, items, idle } = await rewindFixture(t, [{ export: true, checkpoint: true }])
  await node.peer.call('session.send', { session_id: SESSION, text: '/compact', assistant: true })
  await until('compaction settled', () => idle() && row()?.context_tokens === undefined)
  const page = await items()
  assert.equal(page.items.some((item) => item.role === 'user' && item.text === '/compact'), false)
  const notices = page.items.filter((item) => item.kind === 'notice').map((item) => item.text)
  assert.deepEqual(notices, ['压缩上下文', '上下文已压缩'])
})

test('cleanUserText strips phantom trailing /compact appended by agy CLI even when middle text is truncated', () => {
  const fullMention = '<USER_REQUEST>\nFix agy /compact handling in PR #14755.\nStatus: CLEAN\n/compact\n</USER_REQUEST>'
  assert.equal(cleanUserText(fullMention), 'Fix agy /compact handling in PR #14755.\nStatus: CLEAN')

  const truncatedMention = '<USER_REQUEST>\nContent of persona-context:///snapshot.txt:\n<persona-context>\nsnapshot\n</persona-context>\nHeader\n<truncated 12684 bytes>\nStatus: CLEAN\n/compact\n</USER_REQUEST>'
  assert.equal(cleanUserText(truncatedMention), 'Header\n<truncated 12684 bytes>\nStatus: CLEAN')

  const attachedImg = '<USER_REQUEST>\nFix /compact\n<attached_images>\n/tmp/a.png\n</attached_images>/compact\n</USER_REQUEST>'
  assert.equal(cleanUserText(attachedImg), 'Fix /compact\n<attached_images>\n/tmp/a.png\n</attached_images>')

  const bareCompact = '<USER_REQUEST>\n/compact\n</USER_REQUEST>'
  assert.equal(cleanUserText(bareCompact), '/compact')

  const genuineEnding = '<USER_REQUEST>\nPlease run this next\n/compact\n</USER_REQUEST>'
  assert.equal(cleanUserText(genuineEnding), 'Please run this next\n/compact')
})
