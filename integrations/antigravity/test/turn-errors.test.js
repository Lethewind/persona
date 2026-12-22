import assert from 'node:assert/strict'
import { syncBuiltinESMExports } from 'node:module'
import fs, { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { nativeErrorStep, streamedErrorInfo } from '../lib/errors.js'
import { stepsToItems, transcriptState, releaseColdTranscriptCaches } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { readPromptRetries } from '../lib/prompt-notice.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const AT = '2026-01-02T12:00:00Z'
const RESET = '2026-01-03T18:00:00Z'
const MESSAGE = 'Individual quota reached. Resets in 30h.'
const TRANSIENT_401 = 'UNAUTHENTICATED (code 401): Request is missing required authentication credential. Expected OAuth 2 access token, login cookie or other valid authentication credential. See https://developers.google.com/identity/sign-in/web/devconsole-project.'
const input = { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: 'Check the result.' }
const error = {
  type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', metadata: { createdAt: AT },
  errorMessage: { error: {
    userErrorMessage: MESSAGE, errorCode: 429,
    details: JSON.stringify({ error: { details: [{ reason: 'QUOTA_EXHAUSTED', metadata: { quotaResetTimeStamp: RESET } }] } }),
  } },
}

test('two consecutive ten-minute stream errors stall only the affected transcript (#31201)', () => {
  const message = 'API error (attempt 1): request failed: stream idle timeout (10m0s): context deadline exceeded'
  const first = { step_index: 1, type: 'ERROR_MESSAGE', status: 'DONE', error: message }
  const next = { ...input, step_index: 3, content: '/compact' }
  const last = nativeErrorStep({ ...error, errorMessage: { error: { modelErrorMessage: message } } }, 5)
  const failed = { step_index: 4, type: 'PLANNER_RESPONSE', status: 'ERROR' }
  const steps = [input, first, next, failed, last]
  for (const summaryOnly of [true, false]) {
    const { turnError } = stepsToItems(steps, { summaryOnly })
    assert.equal(turnError.turn_error_code, 'context_stalled')
    assert.equal(turnError.turn_error_kind, 'user')
    assert.equal(turnError.turn_error, message)
  }
  const code = steps => stepsToItems(steps).turnError?.turn_error_code
  assert.equal(code([input, last]), undefined)
  assert.equal(code([input, first, first]), undefined)
  assert.equal(code([input, { ...first, error: message.replace('10m0s', '5m0s') }, last]), undefined)
  for (const boundary of [
    { type: 'PLANNER_RESPONSE', status: 'DONE', content: 'Finished.' },
    { type: 'CHECKPOINT' },
    { type: 'ERROR_MESSAGE', error: 'Connection lost' },
  ]) assert.equal(code([input, first, { step_index: 2, ...boundary }, next, last]), undefined)
})

test('native errors preserve structured subscription limits and their actual timestamp', () => {
  const step = nativeErrorStep(error, 1)
  const parsed = stepsToItems([input, step])
  assert.equal(parsed.lastText, '')
  assert.deepEqual(parsed.turnError, {
    turn_error: MESSAGE, turn_error_kind: 'usage_limit', turn_error_resets_at: '2026-01-03T18:00:00.000Z',
    turn_error_code: 'rate_limited', turn_error_after_work: false,
  })
  assert.equal(parsed.items.at(-1).role, 'assistant')
  assert.equal(parsed.items.at(-1).kind, 'text')
  assert.equal(parsed.items.at(-1).text, `API Error: ${MESSAGE}`)
  const existing = stepsToItems([{ ...step, content: 'API Error: 503 unavailable' }])
  assert.equal(existing.items[0].text, 'API Error: 503 unavailable')
  const work = { step_index: 1, type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'run_command' }] }
  assert.equal(stepsToItems([input, work, { ...step, step_index: 2 }]).turnError.turn_error_after_work, true)
  assert.equal(stepsToItems([input, step, { ...input, step_index: 2 }]).turnError, undefined)
})

test('ordinary rate limits and malformed metadata keep their native error without inventing a reset', () => {
  for (const details of [undefined, 'invalid JSON', JSON.stringify({ error: { details: {} } }),
    JSON.stringify({ error: { details: [{ reason: 'QUOTA_EXHAUSTED', metadata: { quotaResetTimeStamp: 'invalid' } }] } })]) {
    const step = nativeErrorStep({ ...error, errorMessage: { error: { userErrorMessage: 'Too many requests', errorCode: 429, details } } }, 0)
    assert.deepEqual(step.turn_error, { turn_error: 'Too many requests', turn_error_code: 'rate_limited' })
  }
  assert.equal(nativeErrorStep({ type: 'CORTEX_STEP_TYPE_USER_INPUT' }, 0), null)
  assert.equal(nativeErrorStep({ type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE' }, 0), null)
  assert.equal(nativeErrorStep({ ...error, status: 'CORTEX_STEP_STATUS_CANCELLED' }, 0), null)
})

// The shape Antigravity records when the model service refuses a picture it cannot decode (a truncated JPEG).
const INVALID_MEDIA_TEXT = 'INVALID_ARGUMENT (code 400): Request contains an invalid argument.'
const invalidMedia = {
  type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE', metadata: { createdAt: AT },
  errorMessage: { error: {
    userErrorMessage: 'Agent execution terminated due to error.', modelErrorMessage: INVALID_MEDIA_TEXT, shortError: INVALID_MEDIA_TEXT,
    errorCode: 400, userErrorNumber: 2011,
    details: JSON.stringify({ error: { code: 400, message: 'Request contains an invalid argument.', status: 'INVALID_ARGUMENT', details: [
      { '@type': 'type.googleapis.com/google.rpc.ErrorInfo', reason: 'INVALID_MEDIA', domain: 'cloudcode-pa.googleapis.com', metadata: { error_number: '2011' } },
    ] } }),
  } },
}

test('a request the service refuses as it is names its cause and is the user\'s to fix', () => {
  const step = nativeErrorStep(invalidMedia, 3)
  assert.deepEqual(step.turn_error, { turn_error: `${INVALID_MEDIA_TEXT} (INVALID_MEDIA)`, turn_error_kind: 'user' })
  assert.equal(stepsToItems([input, step]).items.at(-1).text, `API Error: ${INVALID_MEDIA_TEXT} (INVALID_MEDIA)`)
  const generic = (errorCode, shortError) => nativeErrorStep({ ...invalidMedia, errorMessage: { error: {
    userErrorMessage: 'Agent execution terminated due to error.', shortError, errorCode } } }, 0).turn_error
  // HTTP 503 classifies as transient capacity_unavailable; 401 and 408 stay unclassified for runtime retry.
  assert.deepEqual(generic(503, 'UNAVAILABLE (code 503): overloaded'), {
    turn_error: 'UNAVAILABLE (code 503): overloaded',
    turn_error_kind: 'transient',
    turn_error_code: 'capacity_unavailable',
  })
  assert.deepEqual(generic(401, TRANSIENT_401), { turn_error: TRANSIENT_401 })
  assert.deepEqual(generic(408, 'DEADLINE_EXCEEDED (code 408)'), { turn_error: 'DEADLINE_EXCEEDED (code 408)' })
  assert.deepEqual(generic(400, undefined), { turn_error: 'Agent execution terminated due to error.', turn_error_kind: 'user' })
  // A specific message of the user's own stays as it is.
  assert.deepEqual(nativeErrorStep({ ...invalidMedia, errorMessage: { error: { userErrorMessage: 'Model not available', errorCode: 404 } } }, 0)
    .turn_error, { turn_error: 'Model not available', turn_error_kind: 'user' })
})

// The model service's bare HTTP 400, as Antigravity records it (sanitized from real turns): the generic words, a
// provider error with no details at all, and planned tool calls none of which ran. Nothing names a cause, so it is the
// transient upstream_invalid_argument; anything that does name one keeps the 400 the user's, as above.
test('a bare generic 400 is a transient upstream_invalid_argument and nothing else is', () => {
  const bare = (error, recover) => nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE', metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: 'Agent execution terminated due to error.', modelErrorMessage: INVALID_MEDIA_TEXT,
      shortError: INVALID_MEDIA_TEXT, errorCode: 400, ...error } },
  }, 4, recover)?.turn_error
  const transient = { turn_error: INVALID_MEDIA_TEXT, turn_error_kind: 'transient', turn_error_code: 'upstream_invalid_argument' }
  const realDetails = JSON.stringify({ error: { code: 400, message: 'Request contains an invalid argument.', status: 'INVALID_ARGUMENT' } })
  assert.deepEqual(bare({ details: realDetails }), transient)
  assert.deepEqual(bare({}), transient)
  assert.deepEqual(bare({ details: JSON.stringify({ error: { code: 400, status: 'INVALID_ARGUMENT', details: [] } }) }), transient)
  assert.deepEqual(bare({ details: JSON.stringify({ error: { code: 400, details: [{ '@type': 'type.googleapis.com/google.rpc.BadRequest', fieldViolations: [] }] } }) }), transient)
  assert.deepEqual(bare({ userErrorMessage: undefined, modelErrorMessage: undefined, shortError: 'Request contains an invalid argument.' }),
    { ...transient, turn_error: 'Request contains an invalid argument.' })
  // The planned tool steps cancelled after the refusal are named as not run, only when the caller vouches for them.
  assert.deepEqual(bare({ details: realDetails }, { recover: true, tools: ['run_command', 'call_mcp_tool'] }),
    { ...transient, turn_error: `${INVALID_MEDIA_TEXT} (not run: run_command, call_mcp_tool)` })
  assert.deepEqual(bare({}, { recover: true, tools: [] }), transient)
  assert.deepEqual(bare({}, { tools: ['run_command'] }), transient)
  // Streamed as agy's one-line banner, the same (no details to read there).
  assert.deepEqual(streamedErrorInfo(`\n⚠ ${INVALID_MEDIA_TEXT}\n`), transient)

  const user = (text) => ({ turn_error: text, turn_error_kind: 'user' })
  // A reason or a field violation names the cause: the user's to fix, as before.
  for (const details of [
    [{ reason: 'INVALID_MEDIA' }],
    [{ '@type': 'type.googleapis.com/google.rpc.BadRequest', fieldViolations: [{ field: 'contents[3]', description: 'bad' }] }],
    [{ fieldViolations: {} }],
    ['not an object'],
  ]) {
    const got = bare({ details: JSON.stringify({ error: { code: 400, message: 'Request contains an invalid argument.', details } }) })
    assert.equal(got.turn_error_code, undefined, JSON.stringify(details))
    assert.equal(got.turn_error_kind, 'user', JSON.stringify(details))
  }
  // The provider's own message says more than the generic words.
  assert.deepEqual(bare({ details: JSON.stringify({ error: { code: 400, message: 'The input token count exceeds the maximum.' } }) }),
    user(INVALID_MEDIA_TEXT))
  // Any other words, even on a 400: context, pictures, sign-in, safety, a cancel, another status name.
  for (const text of [
    'INVALID_ARGUMENT (code 400): Request contains an invalid argument. The input token count exceeds the maximum number of tokens allowed.',
    'INVALID_ARGUMENT (code 400): Unable to process input image.',
    'INVALID_ARGUMENT (code 400): Request contains an invalid argument: context window exceeded.',
    'FAILED_PRECONDITION (code 400): Request contains an invalid argument.',
    'INVALID_ARGUMENT (code 400): API key not valid. Please pass a valid API key.',
    'INVALID_ARGUMENT (code 400): Request was cancelled by the user.',
  ]) {
    assert.deepEqual(bare({ shortError: text, modelErrorMessage: text }), user(text), text)
    assert.equal(streamedErrorInfo(`⚠ ${text}`)?.turn_error_code, undefined, text)
  }
  // The generic words on any status other than 400 keep that status's own handling.
  assert.deepEqual(bare({ errorCode: 401, shortError: TRANSIENT_401, modelErrorMessage: TRANSIENT_401 }), { turn_error: TRANSIENT_401 })
  assert.deepEqual(bare({ errorCode: 403 }), user(INVALID_MEDIA_TEXT))
  assert.deepEqual(bare({ errorCode: 429 }), { turn_error: INVALID_MEDIA_TEXT, turn_error_code: 'rate_limited' })
  assert.deepEqual(bare({ errorCode: 500 }), { turn_error: INVALID_MEDIA_TEXT })
  assert.equal(streamedErrorInfo('⚠ INVALID_ARGUMENT (code 403): Request contains an invalid argument.')?.turn_error_code, undefined)
  // A quota refusal keeps its reset; a cancelled step is no error at all; the invalid-media shape above is untouched.
  const quota = JSON.stringify({ error: { details: [{ reason: 'QUOTA_EXHAUSTED', metadata: { quotaResetTimeStamp: RESET } }] } })
  assert.equal(bare({ details: quota }).turn_error_kind, 'usage_limit')
  assert.equal(nativeErrorStep({ ...invalidMedia, status: 'CORTEX_STEP_STATUS_CANCELLED',
    errorMessage: { error: { shortError: INVALID_MEDIA_TEXT, errorCode: 400 } } }, 0), null)
  assert.deepEqual(nativeErrorStep(invalidMedia, 3).turn_error, { turn_error: `${INVALID_MEDIA_TEXT} (INVALID_MEDIA)`, turn_error_kind: 'user' })
})

test('HTTP 503 and No capacity errors classify as transient capacity_unavailable without overriding 429 or 4xx', () => {
  const noCapacityMsg = 'API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high'
  const native503 = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    status: 'CORTEX_STEP_STATUS_DONE',
    metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: noCapacityMsg, errorCode: 503 } },
  }, 1)
  assert.deepEqual(native503?.turn_error, {
    turn_error: noCapacityMsg,
    turn_error_kind: 'transient',
    turn_error_code: 'capacity_unavailable',
  })

  // Transport-wrapped 503 / No capacity text classifies even when errorCode is omitted.
  const textOnly = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    status: 'CORTEX_STEP_STATUS_DONE',
    metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: noCapacityMsg } },
  }, 2)
  assert.deepEqual(textOnly?.turn_error, {
    turn_error: noCapacityMsg,
    turn_error_kind: 'transient',
    turn_error_code: 'capacity_unavailable',
  })

  // Streamed 503 UNAVAILABLE banners get the same transient capacity classification.
  assert.deepEqual(streamedErrorInfo('⚠ UNAVAILABLE (code 503): No capacity available for model gemini-4-neon-high'), {
    turn_error: 'UNAVAILABLE (code 503): No capacity available for model gemini-4-neon-high',
    turn_error_kind: 'transient',
    turn_error_code: 'capacity_unavailable',
  })

  // 4xx user errors and 429 rate limits must never be misclassified as capacity_unavailable.
  const badRequest = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    status: 'CORTEX_STEP_STATUS_DONE',
    metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: 'Bad request: no capacity option', errorCode: 400 } },
  }, 3)
  assert.deepEqual(badRequest?.turn_error, {
    turn_error: 'Bad request: no capacity option',
    turn_error_kind: 'user',
  })

  const rateLimited = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    status: 'CORTEX_STEP_STATUS_DONE',
    metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: 'No capacity right now (429)', errorCode: 429 } },
  }, 4)
  assert.deepEqual(rateLimited?.turn_error, {
    turn_error: 'No capacity right now (429)',
    turn_error_code: 'rate_limited',
  })
})

const INTERRUPTED_NOTE = 'The stream was interrupted. Please continue the task you were working on.'

test('stopping a turn drops agy\'s stream-interrupted note in both export and native error paths', () => {
  for (const errorBody of [
    { userErrorMessage: INTERRUPTED_NOTE },
    { modelErrorMessage: INTERRUPTED_NOTE },
    { shortError: INTERRUPTED_NOTE },
    { userErrorMessage: 'Agent execution terminated due to error.', shortError: INTERRUPTED_NOTE },
    { userErrorMessage: 'The stream was interrupted.' },
  ]) {
    assert.equal(nativeErrorStep({
      type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
      status: 'CORTEX_STEP_STATUS_DONE',
      metadata: { createdAt: AT },
      errorMessage: { error: errorBody },
    }, 1), null)
  }

  // Real upstream errors that mention stream interruption keep their error card and turn_error.
  const realUpstream = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    status: 'CORTEX_STEP_STATUS_DONE',
    metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: 'The stream was interrupted: 503 unavailable', errorCode: 503 } },
  }, 1)
  assert.deepEqual(realUpstream?.turn_error, {
    turn_error: 'The stream was interrupted: 503 unavailable',
    turn_error_kind: 'transient',
    turn_error_code: 'capacity_unavailable',
  })

  const interrupted = { step_index: 2, type: 'ERROR_MESSAGE', source: 'SYSTEM', status: 'DONE', created_at: AT, error: INTERRUPTED_NOTE }
  const reply = { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Partial reply.' }
  const stopped = stepsToItems([input, reply, interrupted])
  assert.equal(stopped.toSeq, 3)
  assert.equal(stopped.turnError, undefined)
  assert.equal(stopped.lastText, 'Partial reply.')
  assert.deepEqual(stopped.items.map((item) => [item.role, item.kind, item.text]), [
    ['user', 'text', input.content],
    ['assistant', 'text', 'Partial reply.'],
  ])
  assert.deepEqual(transcriptState([input, reply, interrupted]), { status: 'idle' })

  const blank = stepsToItems([input, { ...reply, content: '\n', thinking: 'Thinking' }, interrupted])
  assert.equal(blank.turnError, undefined)
  assert.deepEqual(blank.items.map((item) => [item.kind, item.text]), [
    ['text', input.content], ['thinking', 'Thinking'], ['notice', '已中断'],
  ])

  // An interrupted note still resets pending tool calls and does not trigger a stray wake notice.
  const afterWake = stepsToItems([
    input,
    reply,
    { step_index: 2, type: 'SYSTEM_MESSAGE', created_at: AT, content: 'background update' },
    { ...interrupted, step_index: 3 },
  ])
  assert.equal(afterWake.items.some((item) => item.wake), false)
  assert.equal(afterWake.turnError, undefined)

  const interruptedTool = stepsToItems([
    input,
    { step_index: 1, type: 'PLANNER_RESPONSE', created_at: AT, tool_calls: [{ name: 'run_command', args: {} }] },
    interrupted,
    { step_index: 3, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: 'Continue' },
    { step_index: 4, type: 'PLANNER_RESPONSE', created_at: AT, tool_calls: [{ name: 'view_file', args: {} }] },
    { step_index: 5, type: 'GENERIC', status: 'DONE', created_at: AT, content: 'file body' },
  ])
  const uses = interruptedTool.items.filter((item) => item.kind === 'tool_use')
  const result = interruptedTool.items.find((item) => item.kind === 'tool_result')
  assert.equal(result.tool_use_id, uses[1].tool_use_id)
  assert.equal(interruptedTool.items.some((item) => item.text?.startsWith('API Error:')), false)
  assert.equal(interruptedTool.turnError, undefined)

  // Real exported errors stay visible.
  const realExported = stepsToItems([
    input,
    { step_index: 1, type: 'ERROR_MESSAGE', source: 'SYSTEM', status: 'DONE', created_at: AT, error: 'The stream was interrupted: 503 unavailable' },
  ])
  assert.equal(realExported.turnError?.turn_error, 'The stream was interrupted: 503 unavailable')
  assert.equal(realExported.items.at(-1).text, 'API Error: The stream was interrupted: 503 unavailable')
})

test('runtime ignores an omitted native stream-interrupted note without emitting turn_error', async (t) => {
  const { row, items } = await fixture(t, {
    nativeError: {
      type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
      status: 'CORTEX_STEP_STATUS_DONE',
      metadata: { createdAt: AT },
      errorMessage: { error: { userErrorMessage: INTERRUPTED_NOTE } },
    },
  })
  const page = await items()
  assert.equal(page.items.some((item) => item.text?.startsWith('API Error:')), false)
  assert.equal(row().turn_error, undefined)
})

async function fixture(t, options = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-turn-error-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  const transcript = join(logs, 'transcript_full.jsonl')
  const write = (steps) => writeFileSync(transcript, steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
  write([input])
  writeFileSync(join(home, 'calls.jsonl'), '')
  const nativeFile = join(home, 'trajectory.json')
  const snapshot = {
    lazyService: true,
    holdErrors: options.holdErrors,
    status: 'CASCADE_RUN_STATUS_IDLE',
    trajectory: { cascadeId: RAW, steps: [
      { type: 'CORTEX_STEP_TYPE_USER_INPUT', metadata: { source: 'CORTEX_STEP_SOURCE_USER_EXPLICIT' }, userInput: { items: [{ text: input.content }] } },
      ...Array.from({ length: options.padding || 0 }, () => ({ type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE' })),
      ...(options.rpcError ? [] : [options.nativeError || error]),
    ] },
    promptError: options.rpcError,
    promptPlan: options.promptPlan,
    promptQueue: options.promptQueue,
    resumePlan: options.resumePlan,
    stepsRequireLoad: options.stepsRequireLoad,
    stepsUnavailable: options.stepsUnavailable,
    stepsTimeout: options.stepsTimeout,
    stepsNotFoundUnlessLoaded: options.stepsNotFoundUnlessLoaded,
    stepsNotFoundAlways: options.stepsNotFoundAlways,
    rejectAutoMode: options.rejectAutoMode,
    resumeError: options.resumeError,
  }
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', options.initialCount ?? snapshot.trajectory.steps.length, 'Error example', JSON.stringify([`file://${home}`]), new Date().toISOString())
  const state = (count) => db.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ? WHERE conversation_id = ?').run(count, new Date().toISOString(), RAW)
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)
  const node = await startFakeNode(t)
  const runtimeOptions = { home, agyDir: config, agyBin: binary, personadBin: binary, socketPath: node.path, log: () => {},
    transient401RetryDelayMs: options.retryDelay ?? 10, exportPollMs: options.exportPollMs ?? 20, nativeErrorRetryMs: options.nativeErrorRetryMs,
    // Functional assertions need the fake ACP process to start and return its
    // native result. The foreground latency tests set their own short budgets.
    nativeErrorWaitMs: options.nativeErrorWaitMs ?? 10_000 }
  let runtime = createAgyRuntime(runtimeOptions)
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === SESSION)
  await until('session listed', row)
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const items = () => node.peer.call('session.items', { session_id: SESSION })
  let refreshes = 0
  const refresh = async () => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: SESSION, title: `Refreshed ${++refreshes}` })
    await until('inventory refreshed', () => node.all('runtime.sessions').length > before)
  }
  const restart = async () => {
    await runtime.stop()
    const before = node.all('runtime.sessions').length
    runtime = createAgyRuntime(runtimeOptions)
    runtime.start()
    await until('restarted inventory', () => node.all('runtime.sessions').length > before)
  }
  return { node, row, calls, items, write, state, refresh, restart, transcript, nativeFile, brainDir: join(config, 'brain', RAW), idle: () => runtime.idle(), pollAppend: (id) => runtime.pollAppend(id) }
}

for (const exported of [false, true]) {
  test(`retries one transient 401 ${exported ? 'recorded in the transcript' : 'returned by ACP'} without duplicating the user message`, async (t) => {
    const { node, row, calls, items, idle } = await fixture(t, { initialCount: 1, promptPlan: [
      { error: TRANSIENT_401, export: exported, undatedStep: exported }, { reply: 'Finished.', export: exported },
    ] })
    const send = (text, client_msg_id) => node.peer.call('session.send', { session_id: SESSION, text, client_msg_id })
    await send('Continue.', 'request-1')
    await until('retry succeeds', () => row()?.last_text === 'Finished.' && idle())
    assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 2)
    assert.equal(row().turn_error, undefined)
    const page = await items()
    const users = page.items.filter((item) => item.role === 'user')
    assert.deepEqual(users.map((item) => item.text), [input.content, 'Continue.'])
    assert.equal(users.at(-1).client_msg_id, 'request-1')
    assert.equal(page.items.some((item) => item.text?.includes('UNAUTHENTICATED')), false)
    if (exported) {
      await send('Continue.', 'request-2')
      await until('next send settles', idle)
      assert.equal((await items()).items.filter((item) => item.text === 'Continue.').length, 2)
    }
  })
}

test('an empty Antigravity completion retries the same prompt once and displays one user message', async (t) => {
  const { node, calls, items, row, idle, brainDir } = await fixture(t, { initialCount: 1, promptPlan: [
    { export: true, thinking: 'Thinking', reply: '\n' },
    { export: true, reply: 'Here is the answer.' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Please answer.', client_msg_id: 'empty-retry' })
  await until('retried answer published', idle)
  const prompts = calls().filter((call) => call.method === 'session/prompt')
  assert.equal(prompts.length, 2)
  assert.deepEqual(prompts[1].params, prompts[0].params)
  const page = await items()
  const messages = page.items.filter((item) => item.kind === 'text')
  assert.deepEqual(messages.map((item) => item.text), [input.content, 'Please answer.', 'Here is the answer.'])
  assert.equal(messages[1].client_msg_id, 'empty-retry')
  assert.equal(row().turn_error, undefined)
  const markers = readPromptRetries(brainDir)
  assert.ok(markers.some((marker) => marker.text === 'Please answer.' && Number.isFinite(marker.endedAt)),
    `automatic retry marker was not persisted: ${JSON.stringify(markers)}`)
})

test('a second empty completion publishes a retryable turn error', async (t) => {
  const { node, row, calls, items, idle } = await fixture(t, { initialCount: 1, promptPlan: [
    { export: true, thinking: 'Thinking', reply: '\n' },
    { export: true, thinking: 'Still thinking', reply: '  \t' },
    { export: true, reply: 'Next answer.' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Please answer.' })
  await until('empty-response failure published', () => idle() && row()?.turn_error)
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 2)
  assert.match(row().turn_error, /no response returned.*try again/i)
  assert.equal(row().turn_error_after_work, false)
  const page = (await items()).items
  assert.equal(page.filter((item) => item.text === 'Please answer.').length, 1)
  const notice = page.find((item) => item.kind === 'notice' && /no response returned.*try again/i.test(item.text))
  assert.ok(notice)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Next request.' })
  await until('successor settled', () => idle() && row()?.last_text === 'Next answer.')
  assert.equal(row().turn_error, undefined)
  assert.ok((await items()).items.some((item) => item.id === notice.id && item.text === notice.text))
})

test('a blank cancelled turn is recorded before its queued successor and does not retry', async (t) => {
  const { node, row, calls, items, idle } = await fixture(t, { initialCount: 1, promptPlan: [
    { export: true, reply: '\n', thinking: 'Thinking', holdForCancel: true },
    { export: true, reply: 'New answer.' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Interrupted request.' })
  await until('first prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  assert.equal((await node.peer.call('session.send', { session_id: SESSION, text: 'New request.', mode: 'plan' })).queued, true)
  await node.peer.call('session.queue.send_now', { session_id: SESSION })
  await until('successor settled', idle)
  const methods = calls().filter((call) => ['session/prompt', 'session/cancel'].includes(call.method))
  assert.deepEqual(methods.map((call) => call.method), ['session/prompt', 'session/cancel', 'session/prompt'])
  assert.equal(row().turn_error, undefined)
  const page = await items()
  const interrupted = page.items.findIndex((item) => item.kind === 'notice' && item.text === '已中断')
  assert.ok(interrupted > page.items.findIndex((item) => item.text === 'Interrupted request.'))
  assert.ok(interrupted < page.items.findIndex((item) => item.text === 'New request.'))
  assert.equal(page.items.filter((item) => item.kind !== 'turn_duration').at(-1).text, 'New answer.')
  assert.equal(page.items.at(-1).kind, 'turn_duration')
})

test('a blank ACP cancelled result never starts a retry', async (t) => {
  const { node, row, calls, items, idle } = await fixture(t, { initialCount: 1, promptPlan: [
    { export: true, thinking: 'Thinking', reply: '\n', stopReason: 'cancelled' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Please answer.' })
  await until('cancelled turn settled', idle)
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 1)
  assert.equal(row().turn_error, undefined)
  assert.equal((await items()).items.filter((item) => item.kind === 'notice' && item.text === '已中断').length, 1)
})

test('active ticks reuse the same export after a prior turn recorded a cancellation notice', async (t) => {
  const ticks = []
  const interval = globalThis.setInterval
  t.mock.method(globalThis, 'setInterval', (fn, ms, ...args) => {
    if (ms !== 407) return interval(fn, ms, ...args)
    ticks.push(fn)
    return interval(() => {}, 60_000)
  })
  const { node, items, calls, idle } = await fixture(t, { initialCount: 1, exportPollMs: 407, promptPlan: [
    { export: true, thinking: 'Thinking', reply: '\n', stopReason: 'cancelled' },
    { reply: '\n', holdForCancel: true },
  ] })
  const send = (text) => node.peer.call('session.send', { session_id: SESSION, text })
  await send('Cancelled request.')
  await until('cancelled turn settled', idle)
  assert.equal((await items()).items.filter(item => item.text === '已中断').length, 1)
  await send('Next request.')
  await until('next prompt held', () => calls().filter(call => call.method === 'session/prompt').length === 2)
  const tick = ticks.at(-1)
  tick()
  const query = { session_id: SESSION, turns: 2, lazy_images: true }
  const live = await node.peer.call('session.items', query)
  assert.equal(live.items.at(-1).text, 'Next request.')
  assert.equal(live.items.filter(item => item.kind === 'notice').length, 1)
  assert.deepEqual(live, await node.peer.call('session.items', { ...query, strict_read: true }))

  // Count projection passes over the real exported steps. Other item and ACP arrays are outside this meter.
  let projections = 0
  const map = Array.prototype.map
  try {
    Array.prototype.map = function (fn, self) {
      if (this[0]?.content === input.content && this[1]?.content === 'Cancelled request.') projections++
      return map.call(this, fn, self)
    }
    tick()
    tick()
  } finally {
    Array.prototype.map = map
  }
  assert.equal(projections, 0, 'unchanged native steps must not reapply the historical notice on every active tick')
})

for (const [name, plan] of [
  ['an exported silent supervision finish', {
    reply: '\n', calls: [{ name: 'mcp_persona_supervision_finish', args: { visibility: 'silent' } }],
  }],
  ['an answer in the export without a live text update', { reply: 'Already answered.', exportOnly: true }],
]) {
  test(`does not retry ${name}`, async (t) => {
    const { node, row, calls, idle } = await fixture(t, { initialCount: 1, promptPlan: [{ ...plan, export: true }] })
    await node.peer.call('session.send', { session_id: SESSION, text: 'Please check.' })
    await until('turn settled', idle)
    assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 1)
    assert.equal(row().turn_error, undefined)
  })
}

test('a plan-mode 401 retries despite a previous reply flushing and whole-second export timestamps', async (t) => {
  const prior = { prompt: 'Earlier request.', reply: 'Earlier reply.' }
  const { node, calls, items, row, idle } = await fixture(t, { initialCount: 1, promptPlan: [
    { reply: prior.reply },
    { error: TRANSIENT_401, export: true, planMode: true, wholeSeconds: true, flushReply: prior },
    { reply: 'Finished.', export: true, planMode: true, wholeSeconds: true },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: prior.prompt })
  await until('previous turn settles without native export', () => row()?.last_text === prior.reply && idle())
  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.', client_msg_id: 'plan-retry' })
  await until('plan retry settles', () => row()?.last_text === 'Finished.' && idle())
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 3)
  const page = await items()
  const visible = page.items.filter((item) => item.kind !== 'turn_duration')
  assert.deepEqual(visible.map((item) => item.text), [input.content, prior.prompt, prior.reply, '/plan Continue.', 'Finished.'])
  assert.equal(visible[3].client_msg_id, 'plan-retry')
  assert.equal(page.items.at(-1).kind, 'turn_duration')
})

for (const [reason, plan, attempts, retryDelay] of [
  ['revoked login', [{ error: `${TRANSIENT_401}; invalid_grant` }], 1],
  ['non-adjacent expired refresh token', [{ error: `${TRANSIENT_401}; refresh_token for this account has expired` }], 1],
  ['revoked account credential', [{ error: `${TRANSIENT_401}; revoked the account login credential` }], 1],
  ['explicit sign-in request', [{ error: `${TRANSIENT_401} Please sign in.` }], 1],
  ['assistant text', [{ error: TRANSIENT_401, reply: 'Partial answer' }], 1],
  ['tool work', [{ error: TRANSIENT_401, tool: true }], 1],
  ['tool work received during the delay', [{ error: TRANSIENT_401, lateTool: 30 }], 1, 250],
  ['a second transient failure', [{ error: TRANSIENT_401 }, { error: TRANSIENT_401 }], 2],
]) {
  test(`does not retry after ${reason}`, async (t) => {
    const { node, row, calls } = await fixture(t, { initialCount: 1, promptPlan: plan, retryDelay })
    await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
    await until('failure published', () => row()?.turn_error?.startsWith(TRANSIENT_401))
    assert.equal(calls().filter((call) => call.method === 'session/prompt').length, attempts)
  })
}

test('interrupt aborts the transient 401 delay and settles the turn', async (t) => {
  const { node, row, calls, idle } = await fixture(t, { initialCount: 1, retryDelay: 60_000,
    promptPlan: [{ error: TRANSIENT_401 }, { reply: 'Next.' }] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
  await until('first prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  assert.equal((await node.peer.call('session.interrupt', { session_id: SESSION })).settled, true)
  assert.equal(idle(), true)
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 1)
  await node.peer.call('session.send', { session_id: SESSION, text: 'Try again.' })
  await until('next send completes', () => row()?.last_text === 'Next.')
})

for (const assistant of [false, true]) {
  test(`assistant sends use assistant MCP after ${assistant ? 'assistant' : 'ordinary'} modes`, async (t) => {
    const { node, calls } = await fixture(t, { initialCount: 1 })
    const modes = (flags = {}) => node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'default', ...flags })
    const resumes = () => calls().filter((call) => call.method === 'session/resume').map((call) => call.params.mcpServers[0])
    const assistantMcp = (server) => server.env.some(({ name, value }) => name === 'PERSONA_ASSISTANT' && value === '1')
    await modes({ assistant })
    await modes()
    assert.deepEqual(resumes().map(assistantMcp), [assistant])
    await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.', assistant: true })
    await modes()
    assert.deepEqual(resumes().map(assistantMcp), assistant ? [true] : [false, true])
    const loads = calls().filter((call) => call.method === 'session/resume')
    if (!assistant) {
      assert.notEqual(loads[0].worker, loads[1].worker)
      const closed = calls().find((call) => call.method === 'session/close')
      assert.equal(closed?.worker, loads[0].worker)
    }
    assert.match(resumes().at(-1).args[0], /mcp-proxy\.mjs$/)
  })
}

test('runtime recovers an omitted native error through a cached bounded tail without resuming the session', async (t) => {
  const { row, calls, items, refresh, restart, transcript } = await fixture(t)
  const original = readFileSync(transcript)
  const page = await items()
  assert.match(page.history, /:full:api-errors(?:$|:)/)
  assert.equal(page.to_seq, 2)
  assert.equal(page.items.at(-1).text, `API Error: ${MESSAGE}`)
  await until('quota fields published', () => row()?.turn_error_kind === 'usage_limit')
  assert.equal(row().turn_error_resets_at, '2026-01-03T18:00:00.000Z')
  await Promise.all([items(), items(), items()])
  await refresh()
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 1)
  assert.deepEqual(calls().find((call) => call.method === 'GetCascadeTrajectorySteps').params, { cascadeId: RAW, stepOffset: 1, disableRehydration: true })
  assert.equal(calls().filter((call) => call.method === 'session/list').length, 1)
  assert.equal(calls().some((call) => ['session/resume', 'session/prompt'].includes(call.method)), false)
  assert.deepEqual(readFileSync(transcript), original)
  await restart()
  assert.equal((await items()).items.at(-1).text, `API Error: ${MESSAGE}`)
  await until('quota recovered after restart', () => row()?.turn_error === MESSAGE)
})

test('an omitted invalid-media failure reaches the session row as the user\'s to fix, not a Continue', async (t) => {
  const { row, items, calls } = await fixture(t, { nativeError: invalidMedia })
  assert.equal((await items()).items.at(-1).text, `API Error: ${INVALID_MEDIA_TEXT} (INVALID_MEDIA)`)
  await until('invalid media published', () => row()?.turn_error_kind === 'user')
  assert.equal(row().turn_error, `${INVALID_MEDIA_TEXT} (INVALID_MEDIA)`)
  assert.equal(row().turn_error_code, undefined)
  assert.equal(calls().some((call) => ['session/resume', 'session/prompt'].includes(call.method)), false)
})

test('new user input and successful response clear the old native failure', async (t) => {
  const { row, items, write, state, refresh } = await fixture(t)
  await items()
  await until('initial error', () => row()?.turn_error === MESSAGE)
  write([input, { ...input, step_index: 2, created_at: '2026-01-02T12:01:00Z', content: 'Continue.' },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-01-02T12:01:01Z', content: 'Finished.' }])
  state(4)
  await refresh()
  assert.equal(row().turn_error, undefined)
  assert.equal(row().last_text, 'Finished.')
  assert.equal((await items()).items.some((item) => item.kind === 'notice'), false)
})

test('native recovery reads only the final eight steps of a large export gap', async (t) => {
  const { calls, items } = await fixture(t, { padding: 20 })
  const page = await items()
  assert.equal(page.to_seq, 22)
  assert.equal(page.items.at(-1).text, `API Error: ${MESSAGE}`)
  assert.equal(calls().find((call) => call.method === 'GetCascadeTrajectorySteps').params.stepOffset, 14)
})

test('omitted errors of a conversation this process never loaded return at their own positions', async (t) => {
  const { row, calls, items, write, state, nativeFile } = await fixture(t, { stepsRequireLoad: true })
  const again = { ...input, step_index: 2, created_at: '2026-01-02T12:01:00Z', content: 'Try again.' }
  write([input, again])
  const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
  const [nativeInput] = snapshot.trajectory.steps
  snapshot.trajectory.steps = [nativeInput, error, nativeInput, error]
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  state(4)
  const page = await items()
  assert.deepEqual(page.items.map((item) => [item.seq, item.text]),
    [[1, input.content], [2, `API Error: ${MESSAGE}`], [3, again.content], [4, `API Error: ${MESSAGE}`]])
  assert.doesNotMatch(page.history, /:native-errors/, 'transient native-error probes must not change the history token')
  await until('last error published', () => row()?.turn_error === MESSAGE)
  const reads = calls().filter((call) => call.method === 'GetCascadeTrajectorySteps')
  assert.deepEqual(reads.map((call) => call.params.stepOffset), [1, 1])
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 1)
  await items()
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 2)
})

test('a failed native read shows a turn error and is retried at most twice', async (t) => {
  const { row, calls, items } = await fixture(t, { stepsUnavailable: true, nativeErrorRetryMs: 0 })
  const failure = 'Persona could not read this turn\'s result from Antigravity.'
  const page = await items()
  assert.deepEqual(page.items.map((item) => [item.seq, item.text]), [[1, input.content], [2, `API Error: ${failure}`]])
  await until('failure published', () => row()?.turn_error === failure)
  for (let i = 0; i < 4; i++) await items()
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 3)
})

for (const recovered of [true, false]) {
  test(`a native read that fails and then ${recovered ? 'finds the error replaces' : 'finds no error drops'} the failure without rotating history`, async (t) => {
    const { row, items, nativeFile } = await fixture(t, { stepsUnavailable: true, nativeErrorRetryMs: 0,
      nativeError: recovered ? error : { type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE' } })
    const failure = 'Persona could not read this turn\'s result from Antigravity.'
    const failed = await items()
    assert.equal(failed.items.at(-1).text, `API Error: ${failure}`)
    await until('failure published', () => row()?.turn_error === failure)
    const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
    delete snapshot.stepsUnavailable
    writeFileSync(nativeFile, JSON.stringify(snapshot))
    const page = await items()
    assert.equal(page.history, failed.history, 'transient native probe recovery must keep the structural history token')
    assert.deepEqual(page.items.map((item) => [item.seq, item.text]),
      recovered ? [[1, input.content], [2, `API Error: ${MESSAGE}`]] : [[1, input.content]])
    await until('row updated', () => row()?.turn_error === (recovered ? MESSAGE : undefined))
  })
}

test('a watched transient native failure disappearing pushes a tip reset with unchanged history', async (t) => {
  const { node, items, nativeFile } = await fixture(t, { stepsUnavailable: true, nativeErrorRetryMs: 0,
    nativeError: { type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE' } })
  await node.peer.call('session.watch', { session_id: SESSION })
  const failure = 'Persona could not read this turn\'s result from Antigravity.'
  const failed = await items()
  assert.equal(failed.items.at(-1).text, `API Error: ${failure}`)
  const errorPush = await until('watched failure pushed', () => node.all('session.items').find((candidate) =>
    candidate.items?.some((item) => item.text === `API Error: ${failure}`)))
  assert.equal(errorPush.to_seq, 2)
  const batchCount = node.all('session.items').length

  const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
  delete snapshot.stepsUnavailable
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  const page = await items()
  assert.deepEqual(page.items.map((item) => item.text), [input.content])
  assert.equal(page.history, failed.history, 'dropping a transient native failure must not rotate history')

  // The failure placeholder at seq 2 disappeared, lowering to_seq with unchanged history: the
  // meta-dirty removal must still force a watched push so a client drops the stale error.
  const removal = await until('watched failure removal pushed', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.to_seq === 1 && candidate.from_seq === 1 && candidate.items?.length === 0))
  assert.equal(removal.history, failed.history)
})

test('a pending meta-dirty removal is honored by the rolling-tail append calculation', async (t) => {
  const { node, items, nativeFile } = await fixture(t, { stepsUnavailable: true, nativeErrorRetryMs: 0,
    nativeError: { type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE' } })
  const failure = 'Persona could not read this turn\'s result from Antigravity.'
  await node.peer.call('session.watch', { session_id: SESSION })
  const failed = await items()
  assert.equal(failed.items.at(-1).text, `API Error: ${failure}`)
  const errorPush = await until('watched failure pushed', () => node.all('session.items').find((candidate) =>
    candidate.items?.some((item) => item.text === `API Error: ${failure}`)))
  assert.equal(errorPush.to_seq, 2)
  assert.equal(failed.history, errorPush.history)

  // While the session is not watched, drop the transient failure: the synchronous append cannot
  // deliver, so the meta-dirty removal stays pending. A later read seeds the rolling tail.
  await node.peer.call('session.unwatch', { session_id: SESSION })
  const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
  delete snapshot.stepsUnavailable
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  const page = await items()
  assert.deepEqual(page.items.map((item) => item.text), [input.content])
  assert.equal(page.history, failed.history, 'dropping a transient native failure must not rotate history')

  // Watching again must let the rolling-tail append path honor the pending meta-dirty removal
  // (the placeholder at seq 2 disappeared, lowering to_seq with unchanged history).
  const batchCount = node.all('session.items').length
  await node.peer.call('session.watch', { session_id: SESSION })
  const removal = await until('rolling tail pushed the meta-dirty removal', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.to_seq === 1 && candidate.from_seq === 1 && candidate.items?.length === 0))
  assert.equal(removal.history, failed.history)
})

test('a shrinking tail with a pending in-place meta update never emits a non-reset batch with from_seq past to_seq', async (t) => {
  const { node, items, nativeFile, state, refresh, pollAppend } = await fixture(t, { initialCount: 3, rejectAutoMode: true })
  // Two omitted native errors (steps 1 and 2) while the export has only the user step.
  const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
  snapshot.trajectory.steps.push(error)
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  await node.peer.call('session.watch', { session_id: SESSION })
  const errors = await items()
  assert.deepEqual(errors.items.map((item) => [item.seq, item.text]),
    [[1, input.content], [2, `API Error: ${MESSAGE}`], [3, `API Error: ${MESSAGE}`]])
  await until('watched native errors pushed', () => node.all('session.items').find((candidate) =>
    candidate.to_seq === 3 && candidate.items?.some((item) => item.text === `API Error: ${MESSAGE}`)))

  // Drop the native error steps (history unchanged) while the session is unwatched.
  await node.peer.call('session.unwatch', { session_id: SESSION })
  state(1)
  await refresh()

  // Requesting auto mode inserts a transient auto-refusal notice (in-place meta dirty) at seq 2.
  // The session is unwatched, so the pending meta-dirty set is not cleared yet.
  await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'auto' })
  const notice = await items()
  assert.ok(notice.items.some((item) => item.kind === 'notice'))
  assert.equal(notice.history, errors.history, 'the auto-refusal notice must not rotate history')

  await node.peer.call('session.watch', { session_id: SESSION })
  const batchCount = node.all('session.items').length
  // Poll the synchronous append path with to_seq (2) below lastPushedSeq (3), unchanged history and an
  // in-place meta-dirty seq. A non-reset batch with from_seq past to_seq would carry a stale cursor.
  pollAppend(RAW)
  await node.peer.call('session.watch', { session_id: SESSION })
  const malformed = node.all('session.items').slice(batchCount).filter((candidate) =>
    typeof candidate.from_seq === 'number' && typeof candidate.to_seq === 'number' && candidate.from_seq > candidate.to_seq)
  assert.deepEqual(malformed, [])
})

test('rewinding a failed turn removes its recovered error', async (t) => {
  const { node, row, items } = await fixture(t)
  await items()
  await until('initial error', () => row()?.turn_error === MESSAGE)
  await node.peer.call('session.rewind', { session_id: SESSION, prompt: input.content, occurrence: 1, prompts_after: 0, restore: 'conversation' })
  assert.deepEqual((await items()).items, [])
  await until('rewound inventory', () => row()?.turn_error === undefined)
})

test('a rejected ACP prompt publishes its failure through the normal session row', async (t) => {
  const { node, row, write, state, refresh } = await fixture(t, { rpcError: 'Upstream connection closed' })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
  await until('RPC failure published', () => row()?.turn_error === 'Upstream connection closed')
  assert.notEqual(row().status, 'working')
  write([input, { ...input, step_index: 1, created_at: '2026-01-02T12:01:00Z', content: 'Another request.' }])
  state(2)
  await refresh()
  assert.equal(row().turn_error, undefined)
})

const STREAMED = 'FAILED_PRECONDITION (code 400): The request is not supported here.'

test('only agy\'s one-line streamed error shape reads as an error', () => {
  assert.deepEqual(streamedErrorInfo(`\n⚠ ${STREAMED}\n`), { turn_error: STREAMED, turn_error_kind: 'user' })
  assert.deepEqual(streamedErrorInfo('⚠ RESOURCE_EXHAUSTED (code 429): Slow down.'),
    { turn_error: 'RESOURCE_EXHAUSTED (code 429): Slow down.', turn_error_code: 'rate_limited' })
  assert.deepEqual(streamedErrorInfo('\n⚠ Verification Required\n'),
    { turn_error: 'Verification Required', turn_error_kind: 'user' })
  assert.deepEqual(streamedErrorInfo('⚠️ Verification Required: Complete check.'),
    { turn_error: 'Verification Required: Complete check.', turn_error_kind: 'user' })
  const verifyNative = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    errorMessage: { error: { userErrorMessage: '⚠ Verification Required' } },
  }, 1)
  assert.deepEqual(verifyNative?.turn_error, {
    turn_error: '⚠ Verification Required',
    turn_error_kind: 'user',
  })
  for (const text of [
    `Done.\n⚠ ${STREAMED}`, `⚠ ${STREAMED}\nMore text.`, '⚠ Careful: this deletes files.', STREAMED, '⚠ failed (code 400): x',
    'Done.\n⚠ Verification Required', '⚠ Verification Required\nExtra line.', 'Verification Required',
  ])
    assert.equal(streamedErrorInfo(text), null, text)
})

test('a streamed Verification Required error after tool activity is classified user and settles idle', async (t) => {
  const { node, row, items, idle, calls } = await fixture(t, { initialCount: 1, promptQueue: [
    {
      export: true,
      streamOnly: true,
      toolStart: true,
      calls: [{ name: 'run_command', args: { cmd: 'ls' } }],
      toolOutput: 'ok',
      reply: '\n⚠ Verification Required\n',
    },
    { export: true, reply: 'Recovered.' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Run task.' })
  await until('streamed verification error published', () => idle() && row()?.turn_error)
  assert.equal(row().turn_error, 'Verification Required')
  assert.equal(row().turn_error_kind, 'user')
  assert.equal(row().turn_error_after_work, true)
  assert.equal(row().status, 'idle')
  const page = (await items()).items
  assert.equal(page.some((item) => item.role === 'assistant' && item.text?.includes('⚠')), false)
  const notice = page.find((item) => item.kind === 'notice' && item.text === 'API Error: Verification Required')
  assert.ok(notice)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
  await until('successor settled', () => idle() && row()?.last_text === 'Recovered.')
  assert.equal(row().turn_error, undefined)
  const workerIds = new Set(calls().filter((c) => c.method === 'session/prompt').map((c) => c.worker))
  assert.equal(workerIds.size, 2, 'accountTrouble should rotate the stale ACP worker after Verification Required')
})

test('persisted prompt failure notice survives restart and stays at the turn tail after tool calls', async (t) => {
  const { node, row, items, idle, restart, brainDir } = await fixture(t, { initialCount: 1, promptQueue: [
    {
      export: true,
      streamOnly: true,
      toolStart: true,
      calls: [{ name: 'run_command', args: { CommandLine: 'ls' } }],
      toolOutput: 'ok',
      reply: '\n⚠ Verification Required\n',
    },
    { export: true, reply: 'Recovered.' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Run task.' })
  await until('failure settled', () => idle() && row()?.turn_error === 'Verification Required')
  const receipt = join(brainDir, '.persona-prompt-notices')
  assert.equal(existsSync(receipt), true, 'prompt notice receipt persisted in brainDir')
  assert.equal(statSync(receipt).mode & 0o777, 0o600)
  const before = (await items()).items
  const beforeNotice = before.find((item) => item.kind === 'notice' && item.text === 'API Error: Verification Required')
  const beforeResult = before.findIndex((item) => item.kind === 'tool_result')
  assert.ok(beforeNotice && beforeResult >= 0 && before.indexOf(beforeNotice) > beforeResult, 'notice follows the tool result')

  await restart()
  const restarted = (await items()).items
  const afterNotice = restarted.find((item) => item.id === beforeNotice.id)
  assert.ok(afterNotice, 'persisted notice is read again after a companion restart')
  assert.equal(afterNotice.text, 'API Error: Verification Required')
  assert.ok(restarted.indexOf(afterNotice) > restarted.findIndex((item) => item.kind === 'tool_result'))
  await until('restarted failure row', () => row()?.turn_error === 'Verification Required')

  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
  await until('successor settled', () => idle() && row()?.last_text === 'Recovered.')
  const page = (await items()).items
  const oldNotice = page.find((item) => item.id === beforeNotice.id)
  const nextUser = page.findIndex((item) => item.role === 'user' && item.kind === 'text' && item.text === 'Continue.')
  assert.ok(oldNotice && nextUser > page.indexOf(oldNotice), 'old turn notice stays before the next user input')
  assert.ok(page.indexOf(oldNotice) > page.findIndex((item) => item.kind === 'tool_result'))
  assert.equal(page.at(-1).kind, 'turn_duration')
})

test('mid-turn SYSTEM_MESSAGE keeps prompt_notice turnError and idle state consistent', () => {
  const errNotice = { text: 'API Error: Verification Required', ts: AT, error: { turn_error: 'Verification Required', turn_error_kind: 'user' } }
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Run check', prompt_notice: errNotice },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', tool_calls: [{ name: 'bash', args: {} }] },
    { step_index: 2, type: 'SYSTEM_MESSAGE', content: 'Background job finished.' },
    { step_index: 3, type: 'GENERIC', status: 'DONE', content: 'ok' },
  ]
  const behindSummary = { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 1 }
  assert.deepEqual(transcriptState(steps, behindSummary), { status: 'idle' })
  assert.deepEqual(stepsToItems(steps).turnError, { turn_error: 'Verification Required', turn_error_kind: 'user', turn_error_after_work: true })

  const afterWake = [
    ...steps,
    { step_index: 4, type: 'PERSONA_AUTONOMOUS_WAKE', content: 'wake' },
    { step_index: 5, type: 'PLANNER_RESPONSE', status: 'DONE', content: 'Wake answer.' },
  ]
  assert.deepEqual(transcriptState(afterWake, { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 6 }), { status: 'done' })
})

test('an API error agy streams as text is the turn error, settles idle and stays in history', async (t) => {
  // agy exports the input but not the error, and leaves its summary behind the export (#14628).
  const { node, row, items, idle } = await fixture(t, { initialCount: 1, promptPlan: [
    { export: true, streamOnly: true, reply: `\n⚠ ${STREAMED}\n` },
    { export: true, reply: 'Next answer.' },
  ] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Please answer.' })
  await until('streamed error published', () => idle() && row()?.turn_error)
  assert.equal(row().turn_error, STREAMED)
  assert.equal(row().turn_error_kind, 'user')
  assert.equal(row().status, 'idle')
  const page = (await items()).items
  assert.equal(page.some((item) => item.role === 'assistant' && item.text?.includes('⚠')), false)
  const notice = page.find((item) => item.kind === 'notice' && item.text === `API Error: ${STREAMED}`)
  assert.ok(notice)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Next request.' })
  await until('successor settled', () => idle() && row()?.last_text === 'Next answer.')
  assert.equal(row().turn_error, undefined)
  assert.ok((await items()).items.some((item) => item.id === notice.id && item.text === notice.text))
})

test('a reply that only mentions an error after other words stays a reply', async (t) => {
  const reply = `The last run said: ⚠ ${STREAMED}`
  const { node, row, idle } = await fixture(t, { initialCount: 1, promptPlan: [{ export: true, reply }] })
  await node.peer.call('session.send', { session_id: SESSION, text: 'What happened?' })
  await until('reply published', () => idle() && row()?.last_text === reply)
  assert.equal(row().turn_error, undefined)
})

test('an attached picture that is cut short is not sent; the words and complete pictures are', async (t) => {
  const { node, calls } = await fixture(t)
  const seg = (marker, body) => Buffer.concat([Buffer.from([0xff, marker, 0, body.length + 2]), body])
  const jpeg = Buffer.concat([Buffer.from([0xff, 0xd8]), seg(0xdb, Buffer.alloc(65)), seg(0xc0, Buffer.alloc(9)),
    seg(0xda, Buffer.alloc(8)), Buffer.from([0x12, 0x34, 0xff, 0xd9])])
  const whole = jpeg.toString('base64')
  const cut = jpeg.subarray(0, jpeg.length - 2).toString('base64')
  await node.peer.call('session.send', { session_id: SESSION, text: 'Look at these.', images: [
    { media_type: 'image/jpeg', data: whole }, { media_type: 'image/jpeg', data: cut }] })
  await until('prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  const blocks = calls().find((call) => call.method === 'session/prompt').params.prompt
  assert.deepEqual(blocks.filter((b) => b.type === 'image').map((b) => b.data), [whole])
  assert.match(blocks.filter((b) => b.type === 'text').map((b) => b.text).join('\n'), /Look at these\./)
  assert.match(blocks.at(-1).text, /1 attached picture was incomplete or damaged and not sent/)
})

test('listing idle sessions does not start native error probes', async (t) => {
  const { calls, refresh } = await fixture(t)
  await refresh()
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 0)
})

test('a pending native error probe does not hold a completed prompt active', async (t) => {
  const { node, row, calls, items, state, refresh, nativeFile } = await fixture(t, { holdErrors: true, initialCount: 1 })
  const release = () => {
    const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
    snapshot.holdErrors = false
    writeFileSync(nativeFile, JSON.stringify(snapshot))
  }
  state(2)
  await node.peer.call('session.send', { session_id: SESSION, text: 'Continue.' })
  await until('completion probes the native tail', () => calls().some((call) => call.method === 'GetCascadeTrajectorySteps'))
  try {
    await refresh()
    assert.notEqual(row().status, 'working', 'native error reads must not hold a completed prompt active')
  } finally {
    release()
  }
  await items()
})

for (const wait of [0, 60]) {
  test(`a changed AGY export is read with ${wait ? 'an expired shared probe' : 'a zero wait'}`, { timeout: 10_000 }, async (t) => {
    const { calls, items, write, transcript, brainDir, nativeFile } = await fixture(t, { holdErrors: true, nativeErrorWaitMs: wait })
    const probes = () => calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length
    const readFile = fs.promises.readFile
    let advanced = false
    try {
      if (wait) {
        await items()
        await until('the first probe is still running', () => probes() === 1)
      }
      releaseColdTranscriptCaches(brainDir, 0)
      // Simulate an export update just after the reader captured
      // the old bytes. The pending native response cannot reveal this change.
      fs.promises.readFile = async function (file, ...args) {
        const bytes = await readFile.call(this, file, ...args)
        if (!advanced && String(file) === transcript) {
          advanced = true
          write([input, { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-01-02T12:00:05Z', content: 'Newly exported answer' }])
        }
        return bytes
      }
      syncBuiltinESMExports()
      const page = await items()
      assert.ok(advanced, 'the initial transcript read was intercepted')
      assert.ok(page.items.some((item) => item.text === 'Newly exported answer'), 'the first page must include the fresh export')
      await until('one probe shared by both snapshots', () => probes() > 0)
      assert.equal(probes(), 1)
    } finally {
      fs.promises.readFile = readFile
      syncBuiltinESMExports()
      const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
      snapshot.holdErrors = false
      writeFileSync(nativeFile, JSON.stringify(snapshot))
    }
  })
}

for (const held of [false, true]) {
  test(`prepareTranscript refreshes the exported transcript after a native error probe ${held ? 'times out' : 'finishes'}`, { timeout: 10_000 }, async (t) => {
    const { calls, items, write, state, nativeFile } = await fixture(t, { holdErrors: true, nativeErrorWaitMs: 1_500 })
    const release = () => {
      const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
      snapshot.holdErrors = false
      writeFileSync(nativeFile, JSON.stringify(snapshot))
    }
    let page
    const pending = items()
    await until('native error probe started', () => calls().some((call) => call.method === 'GetCascadeTrajectorySteps'))
    try {
      write([
        input,
        { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-01-02T12:00:05Z', content: 'Fresh reply during error probe' },
      ])
      state(2)
      // Hold the fake RPC open until the bounded page returns. Releasing it
      // first would let the normal completion path hide a stale timeout page.
      if (held) page = await pending
    } finally {
      release()
    }
    page ??= await pending
    assert.ok(
      page.items.some((item) => item.text === 'Fresh reply during error probe'),
      'session.items must include steps written while awaiting errFlight',
    )
  })
}

test('native read reloads via session/resume when GetCascadeTrajectorySteps returns 404 not_found for an unloaded session', async (t) => {
  const { row, calls, items } = await fixture(t, { stepsNotFoundUnlessLoaded: true, nativeErrorRetryMs: 0 })
  const page = await items()
  assert.deepEqual(page.items.map((item) => [item.seq, item.text]), [[1, input.content], [2, `API Error: ${MESSAGE}`]])
  await until('recovered native error published', () => row()?.turn_error === MESSAGE)
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 1)
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 2)
})

test('permanent trajectory not_found after reload stops retrying immediately and omits API Error prefix', async (t) => {
  const { row, calls, items } = await fixture(t, { stepsNotFoundAlways: true, nativeErrorRetryMs: 0 })
  const failure = 'Antigravity no longer has this turn\'s history. Start a new conversation if you cannot continue.'
  const page = await items()
  assert.deepEqual(page.items.map((item) => [item.seq, item.text]), [[1, input.content], [2, failure]])
  await until('permanent failure published', () => row()?.turn_error === failure)
  assert.equal(row().turn_error_kind, 'user')
  for (let i = 0; i < 4; i++) await items()
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 1)
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 2)
})

test('unreadable session on reload during native read stops retrying immediately and omits API Error prefix', async (t) => {
  const { row, calls, items } = await fixture(t, {
    stepsNotFoundUnlessLoaded: true,
    resumeError: `Failed to read session ${RAW}; retry, or load it with session/load`,
    nativeErrorRetryMs: 0,
  })
  const failure = 'Antigravity no longer has this turn\'s history. Start a new conversation if you cannot continue.'
  const page = await items()
  assert.deepEqual(page.items.map((item) => [item.seq, item.text]), [[1, input.content], [2, failure]])
  await until('permanent reload failure published', () => row()?.turn_error === failure)
  assert.equal(row().turn_error_kind, 'user')
  for (let i = 0; i < 4; i++) await items()
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 1)
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 1)
})

test('local native read timeout uses a distinct non-API timeout message and still retries up to twice', async (t) => {
  const { row, calls, items, nativeFile } = await fixture(t, { stepsTimeout: true, nativeErrorRetryMs: 0 })
  const timeoutText = 'Timed out reading this turn\'s result from Antigravity.'
  const page = await items()
  assert.deepEqual(page.items.map((item) => [item.seq, item.text]), [[1, input.content], [2, timeoutText]])
  await until('timeout notice published', () => row()?.turn_error === timeoutText)
  assert.equal(row().turn_error_kind, undefined)
  // Second attempt still times out; third attempt recovers once timeout clears.
  await items()
  assert.equal(calls().filter((call) => call.method === 'GetCascadeTrajectorySteps').length, 2)
  const snapshot = JSON.parse(readFileSync(nativeFile, 'utf8'))
  delete snapshot.stepsTimeout
  writeFileSync(nativeFile, JSON.stringify(snapshot))
  const recovered = await items()
  assert.deepEqual(recovered.items.map((item) => [item.seq, item.text]), [[1, input.content], [2, `API Error: ${MESSAGE}`]])
  await until('recovered after timeout', () => row()?.turn_error === MESSAGE)
})

test('session.send fails with not_found session_unreadable when reload still fails to read the session', async (t) => {
  const unreadable = `Failed to read session ${RAW}; retry, or load it with session/load`
  const { node, calls } = await fixture(t, {
    initialCount: 1,
    resumePlan: [{ error: unreadable }, { error: unreadable }],
  })
  await assert.rejects(
    node.peer.call('session.send', { session_id: SESSION, text: 'Hello?' }),
    (err) => err.code === 'not_found' && err.data?.delivered === 'none' && err.data?.reason === 'session_unreadable' && err.message === unreadable,
  )
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 2)
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 0)
})

test('session.send succeeds when the first resume fails to read the session and the reload recovers', async (t) => {
  const unreadable = `Failed to read session ${RAW}; retry, or load it with session/load`
  const { node, row, calls, idle } = await fixture(t, {
    initialCount: 1,
    resumePlan: [{ error: unreadable }, {}],
    promptPlan: [{ reply: 'Recovered.' }],
  })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Hello?' })
  await until('recovered reply published', () => row()?.last_text === 'Recovered.' && idle())
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 2)
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 1)
})

const MEDIA_BUDGET_TEXT = 'resolving message[261] media: mediaresolve: request inline media budget exceeded: request media exceeds limit 25165824'

test('inline media budget exceeded errors classify as non-transient user media_budget_exceeded and preserve completed tool outputs (#32515)', () => {
  // Native error step without HTTP 400 still classifies as user / media_budget_exceeded.
  const nativeStep = nativeErrorStep({
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    status: 'CORTEX_STEP_STATUS_DONE',
    metadata: { createdAt: AT },
    errorMessage: { error: { userErrorMessage: MEDIA_BUDGET_TEXT } },
  }, 4)
  assert.deepEqual(nativeStep?.turn_error, {
    turn_error: MEDIA_BUDGET_TEXT,
    turn_error_kind: 'user',
    turn_error_code: 'media_budget_exceeded',
  })

  // Streamed banner without HTTP 400 also classifies cleanly.
  assert.deepEqual(streamedErrorInfo(`\n⚠ ${MEDIA_BUDGET_TEXT}\n`), {
    turn_error: MEDIA_BUDGET_TEXT,
    turn_error_kind: 'user',
    turn_error_code: 'media_budget_exceeded',
  })

  // Exported transcript with completed tool call + result before ERROR_MESSAGE preserves tool_use & tool_result
  // and marks turn_error_after_work: true.
  const exported = stepsToItems([
    input,
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, tool_calls: [{ name: 'run_command', args: { CommandLine: 'ffprobe clip.mov' } }] },
    { step_index: 2, type: 'GENERIC', status: 'DONE', created_at: AT, content: 'duration=12.4s codec=h264' },
    { step_index: 3, type: 'ERROR_MESSAGE', source: 'SYSTEM', status: 'DONE', created_at: AT, error: MEDIA_BUDGET_TEXT },
  ])
  assert.deepEqual(exported.turnError, {
    turn_error: MEDIA_BUDGET_TEXT,
    turn_error_kind: 'user',
    turn_error_code: 'media_budget_exceeded',
    turn_error_after_work: true,
  })
  assert.equal(exported.items.some((item) => item.kind === 'tool_use' && item.tool_name === 'Bash'), true)
  assert.equal(exported.items.some((item) => item.kind === 'tool_result' && item.text.includes('duration=12.4s')), true)
  assert.equal(exported.items.at(-1).text, `API Error: ${MEDIA_BUDGET_TEXT}`)
})

test('runtime preserves completed live tool outputs when session/prompt fails with inline media budget exceeded (#32515)', async (t) => {
  const { node, row, items, idle } = await fixture(t, {
    initialCount: 1,
    promptPlan: [{ toolStart: true, error: MEDIA_BUDGET_TEXT }],
  })
  await node.peer.call('session.send', { session_id: SESSION, text: 'Inspect the video metadata.' })
  await until('media budget turn error published', () => row()?.turn_error_code === 'media_budget_exceeded' && idle())
  assert.equal(row().turn_error, MEDIA_BUDGET_TEXT)
  assert.equal(row().turn_error_kind, 'user')
  assert.equal(row().turn_error_code, 'media_budget_exceeded')
  assert.equal(row().turn_error_after_work, true)

  const page = await items()
  assert.equal(page.items.some((item) => item.role === 'user' && item.text === 'Inspect the video metadata.'), true)
  assert.equal(page.items.some((item) => item.kind === 'tool_use' && item.tool_name === 'Bash'), true)
  assert.equal(page.items.some((item) => item.kind === 'tool_result'), true)
})

test('an execution failure prefers a specific native cause and recognises a standalone warning', () => {
  const generic = 'Agent execution terminated due to error.'
  const specific = 'No capacity available'
  const error = { errorCode: 503, userErrorMessage: generic, shortError: generic, modelErrorMessage: specific }
  const step = nativeErrorStep({ type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', errorMessage: { error } }, 8)
  assert.equal(step.turn_error.turn_error, specific)
  assert.equal(step.turn_error.turn_error_code, 'capacity_unavailable')
  for (const prefix of ['⚠ ', '⚠️ ']) {
    assert.deepEqual(streamedErrorInfo(prefix + generic), { turn_error: generic, turn_error_kind: 'user' })
    assert.equal(streamedErrorInfo('The log says ' + prefix + generic), null)
    assert.equal(streamedErrorInfo(prefix + generic + '\nNext steps'), null)
  }
  assert.equal(streamedErrorInfo(generic), null)
})

test('unexpected agy acp exit (code=2) preserves turn_error across late USER_INPUT export and resolves unknown states to idle', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-crash-error-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  const transcript = join(logs, 'transcript_full.jsonl')
  const writeSteps = (steps) => writeFileSync(transcript, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  writeSteps([input])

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
  // No conversation_summaries.db exists (no_summary): crashed session must still resolve to idle with turn_error.
  const runtime = createAgyRuntime({ home, agyDir: config, agyBin: binary, personadBin: binary, socketPath: node.path, log: () => {} })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === SESSION)
  await until('session listed', row)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Crash on this prompt', client_msg_id: 'crash-msg-1' })
  await until('crash error published in idle state', () => runtime.idle() && row()?.turn_error === 'agy acp exited (2)')
  assert.equal(row().status, 'idle', 'crashed session with no_summary must resolve to idle, not unknown')
  assert.equal(row().turn_error_kind, 'transient')

  // Simulate the crashed turn's own USER_INPUT finishing export after catch ran, alongside a behind summary DB.
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  t.after(() => db.close())
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', 1, 'Crash error example', JSON.stringify([`file://${home}`]), new Date().toISOString())
  const crashedInput = {
    step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: new Date().toISOString(), content: 'Crash on this prompt',
  }
  writeSteps([input, crashedInput])

  const beforeLate = node.all('runtime.sessions').length
  await node.peer.call('session.rename', { session_id: SESSION, title: 'After late USER_INPUT export' })
  await until('refreshed after late export', () => node.all('runtime.sessions').length > beforeLate && row()?.title === 'After late USER_INPUT export')
  assert.equal(row().status, 'idle', 'crashed session with summary_behind must stay idle, not unknown')
  assert.equal(row().turn_error, 'agy acp exited (2)', 'late export of the crashed turn USER_INPUT must not evict turn_error')
  assert.equal(row().turn_error_kind, 'transient')

  // A genuinely newer unrelated user input still clears the stale prompt failure.
  writeSteps([input, crashedInput, {
    step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: new Date(Date.now() + 2000).toISOString(), content: 'Unrelated newer prompt',
  }])
  db.prepare('UPDATE conversation_summaries SET step_count = 3 WHERE conversation_id = ?').run(RAW)
  const beforeNewer = node.all('runtime.sessions').length
  await node.peer.call('session.rename', { session_id: SESSION, title: 'After newer prompt' })
  await until('refreshed after newer input', () => node.all('runtime.sessions').length > beforeNewer && row()?.title === 'After newer prompt')
  assert.equal(row().turn_error, undefined)
})
