import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import fs from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { appendFileSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until as untilWithDefault } from '../../runtime-sdk/testing/fake-node.js'
import { readTranscript, readTranscriptAsync } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const until = (description, fn) => untilWithDefault(description, fn, 15_000)

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`

function transcriptPath(directory) {
  return join(directory, 'config/brain', RAW, '.system_generated/logs/transcript_full.jsonl')
}

function writeTranscript(directory, steps) {
  const file = transcriptPath(directory)
  mkdirSync(join(file, '..'), { recursive: true })
  writeFileSync(file, `${steps.map((step) => JSON.stringify(step)).join('\n')}\n`)
}

async function fixture(t) {
  const directory = mkdtempSync(join(tmpdir(), 'agy-history-tip-reset-'))
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  mkdirSync(join(directory, 'config/brain', RAW), { recursive: true })
  const socketPath = process.platform === 'win32'
    ? String.raw`\\.\pipe\agy-history-tip-reset-${randomUUID()}`
    : undefined
  const node = await startFakeNode(t, socketPath ? { path: socketPath } : {})
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [FAKE, directory],
    agyDir: join(directory, 'config'),
    home: directory,
    socketPath: node.path,
    exportPollMs: 40,
    watchPollMs: 40,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    rmSync(directory, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory, assistant: true })
  await node.peer.call('session.watch', { session_id: SESSION })
  await until('session listed', () => node.last('runtime.sessions')?.sessions.some((row) => row.session_id === SESSION))
  const calls = () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const update = (value) => appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify(value)}\n`)
  return { directory, node, runtime, calls, update }
}

const userStep = (index, text, createdAt) => ({
  step_index: index,
  source: 'USER_EXPLICIT',
  type: 'USER_INPUT',
  status: 'DONE',
  content: text,
  ...createdAt ? { created_at: createdAt } : {},
})
const replyStep = (index, text, createdAt) => ({
  step_index: index,
  source: 'MODEL',
  type: 'PLANNER_RESPONSE',
  status: 'DONE',
  content: text,
  ...createdAt ? { created_at: createdAt } : {},
})

async function settleLive(directory, node, calls, update, text, clientMsgId) {
  await node.peer.call('session.send', { session_id: SESSION, text: 'Hello', assistant: true, ...clientMsgId ? { client_msg_id: clientMsgId } : {} })
  await until('prompt started', () => calls().filter((call) => call.method === 'session/prompt').length === 1)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } })
  update({ end: true })
  return until('settled live reply', async () => {
    const page = await node.peer.call('session.items', { session_id: SESSION })
    return page.items.some((item) => item.text === text) ? page : null
  })
}

test('an exported result finishing in place keeps history and pushes only that result', async (t) => {
  const { directory, node } = await fixture(t)
  const call = {
    step_index: 0,
    source: 'MODEL',
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    created_at: '2026-01-01T00:00:00Z',
    tool_calls: [{ name: 'run_command', args: { CommandLine: 'true' } }],
  }
  const running = {
    step_index: 1,
    source: 'MODEL',
    type: 'GENERIC',
    status: 'RUNNING',
    created_at: '2026-01-01T00:00:01Z',
    content: 'Running',
  }
  writeTranscript(directory, [call, running])
  await until('initial running result pushed', () => node.last('session.items')?.items?.some((item) => item.kind === 'tool_result' && item.text === 'Running'))
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const batchCount = node.all('session.items').length

  appendFileSync(transcriptPath(directory), `${JSON.stringify({ ...running, status: 'DONE', content: 'Completed' })}\n`)
  const batch = await until('in-place result update', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.items?.some((item) => item.kind === 'tool_result' && item.text === 'Completed')))

  assert.equal(batch.history, before.history)
  assert.equal(batch.from_seq, before.to_seq)
  assert.equal(batch.to_seq, before.to_seq)
  assert.equal(batch.update, true)
  assert.deepEqual(batch.items.map((item) => [item.seq, item.kind, item.text]), [[2, 'tool_result', 'Completed']])
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, before.history)
  assert.equal(page.items.find((item) => item.kind === 'tool_result')?.text, 'Completed')
})

test('an equivalent handoff keeps history, client IDs and item identities after cache eviction', async (t) => {
  const { directory, node, calls, update } = await fixture(t)
  const live = await settleLive(directory, node, calls, update, 'Final answer', 'msg-handoff')
  const liveUser = live.items.find((item) => item.role === 'user' && item.kind === 'text')
  const liveReply = live.items.find((item) => item.role === 'assistant' && item.kind === 'text')
  const batchCount = node.all('session.items').length

  writeTranscript(directory, [userStep(0, 'Hello', liveUser.ts), replyStep(1, 'Final answer', liveReply.ts)])
  const handoff = await until('watched equivalent handoff', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history === live.history && candidate.update === true && candidate.items?.some((item) => item.id === liveReply.id)))
  assert.notEqual(handoff.from_seq, 0)
  assert.equal(handoff.items.some((item) => item.seq > live.to_seq), false)

  const exported = await node.peer.call('session.items', { session_id: SESSION })
  const visible = (page) => page.items.filter((item) => item.kind === 'text').map((item) => [item.id, item.seq, item.text])
  assert.equal(exported.history, live.history)
  assert.deepEqual(visible(exported), visible(live))
  assert.equal(exported.items.find((item) => item.id === liveUser.id)?.client_msg_id, 'msg-handoff')

  for (let index = 0; index < 260; index++) {
    const brain = join(directory, 'cache-pressure', String(index))
    mkdirSync(join(brain, '.system_generated/logs'), { recursive: true })
    writeFileSync(join(brain, '.system_generated/logs/transcript_full.jsonl'), `${JSON.stringify(replyStep(0, `Other ${index}`, '2026-01-02T00:00:00Z'))}\n`)
    readTranscript(brain, true)
  }
  const reread = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(reread.history, live.history)
  assert.deepEqual(visible(reread), visible(live))
})

test('a handoff with different native timestamps resets instead of inheriting unstable IDs', async (t) => {
  const { directory, node, calls, update } = await fixture(t)
  const live = await settleLive(directory, node, calls, update, 'Timestamped answer')
  const batchCount = node.all('session.items').length

  writeTranscript(directory, [userStep(0, 'Hello'), replyStep(1, 'Timestamped answer')])
  const batch = await until('timestamp mismatch resets', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history && candidate.history !== live.history && candidate.items?.length === 0))
  assert.equal(batch.from_seq, batch.to_seq)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, batch.history)
  assert.equal(page.items.find((item) => item.role === 'assistant' && item.kind === 'text')?.text, 'Timestamped answer')
})

test('a planner revision that removes sub-items resets instead of leaving stale content', async (t) => {
  const { directory, node } = await fixture(t)
  const original = {
    ...replyStep(1, 'Old answer', '2026-01-01T00:00:01Z'),
    thinking: 'Old thought',
  }
  writeTranscript(directory, [userStep(0, 'Question', '2026-01-01T00:00:00Z'), original])
  await until('original planner sub-items pushed', () => node.last('session.items')?.items?.some((item) => item.text === 'Old answer'))
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const batchCount = node.all('session.items').length

  appendFileSync(transcriptPath(directory), `${JSON.stringify({ ...original, thinking: '', content: '' })}\n`)
  const batch = await until('sub-item deletion resets', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history && candidate.history !== before.history && candidate.items?.length === 0))
  assert.equal(batch.from_seq, batch.to_seq)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.items.some((item) => item.text === 'Old answer' || item.text === 'Old thought'), false)
})

test('a late tool-call insertion resets so later tool pairing cannot go stale', async (t) => {
  const { directory, node } = await fixture(t)
  const result = {
    step_index: 2,
    source: 'MODEL',
    type: 'GENERIC',
    status: 'DONE',
    created_at: '2026-01-01T00:00:02Z',
    content: 'Result',
  }
  writeTranscript(directory, [userStep(0, 'Question', '2026-01-01T00:00:00Z'), result])
  await until('unpaired result pushed', () => node.last('session.items')?.items?.some((item) => item.text === 'Result'))
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const batchCount = node.all('session.items').length

  const lateCall = {
    ...replyStep(1, '', '2026-01-01T00:00:01Z'),
    tool_calls: [{ name: 'run_command', args: { CommandLine: 'true' } }],
  }
  appendFileSync(transcriptPath(directory), `${JSON.stringify(lateCall)}\n`)
  const batch = await until('late insertion resets', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history && candidate.history !== before.history && candidate.items?.length === 0))
  assert.equal(batch.from_seq, batch.to_seq)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  const use = page.items.find((item) => item.kind === 'tool_use')
  const paired = page.items.find((item) => item.kind === 'tool_result')
  assert.ok(use)
  assert.equal(paired?.tool_use_id, use.tool_use_id)
})

test('successive result updates do not resend earlier results', async (t) => {
  const { directory, node } = await fixture(t)
  const call = {
    ...replyStep(0, '', '2026-01-01T00:00:00Z'),
    tool_calls: [
      { name: 'run_command', args: { CommandLine: 'first' } },
      { name: 'run_command', args: { CommandLine: 'second' } },
    ],
  }
  const first = {
    step_index: 1,
    source: 'MODEL',
    type: 'GENERIC',
    status: 'RUNNING',
    created_at: '2026-01-01T00:00:01Z',
    content: 'First running',
  }
  const second = {
    step_index: 2,
    source: 'MODEL',
    type: 'GENERIC',
    status: 'RUNNING',
    created_at: '2026-01-01T00:00:02Z',
    content: 'Second running',
  }
  writeTranscript(directory, [call, first, second])
  await until('both running results pushed', () => {
    const texts = node.last('session.items')?.items?.map((item) => item.text) || []
    return texts.includes('First running') && texts.includes('Second running')
  })
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const firstCount = node.all('session.items').length
  appendFileSync(transcriptPath(directory), `${JSON.stringify({ ...first, status: 'DONE', content: 'First done' })}\n`)
  const firstBatch = await until('first result done', () => node.all('session.items').slice(firstCount).find((candidate) =>
    candidate.items?.some((item) => item.text === 'First done')))
  assert.deepEqual(firstBatch.items.map((item) => item.seq), [2])

  const secondCount = node.all('session.items').length
  appendFileSync(transcriptPath(directory), `${JSON.stringify({ ...second, status: 'DONE', content: 'Second done' })}\n`)
  const secondBatch = await until('second result done', () => node.all('session.items').slice(secondCount).find((candidate) =>
    candidate.items?.some((item) => item.text === 'Second done')))
  assert.equal(secondBatch.history, before.history)
  assert.deepEqual(secondBatch.items.map((item) => item.seq), [3])
})

test('a rendered-equivalent user wrapper survives the handoff', async (t) => {
  const { directory, node, calls, update } = await fixture(t)
  const live = await settleLive(directory, node, calls, update, 'Wrapped answer')
  const liveUser = live.items.find((item) => item.role === 'user' && item.kind === 'text')
  const liveReply = live.items.find((item) => item.role === 'assistant' && item.kind === 'text')
  const batchCount = node.all('session.items').length
  const wrapped = { ...userStep(0, 'ignored', liveUser.ts), content: '<USER_REQUEST>\nHello\n</USER_REQUEST>' }
  writeTranscript(directory, [wrapped, replyStep(1, 'Wrapped answer', liveReply.ts)])
  const handoff = await until('wrapped handoff reaches the watcher', () => node.all('session.items').slice(batchCount)
    .find((candidate) => candidate.history === live.history && candidate.update === true && candidate.items?.some((item) => item.id === liveReply.id)))
  assert.notEqual(handoff.from_seq, 0)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, live.history)
  assert.equal(page.items.find((item) => item.id === liveUser.id)?.text, 'Hello')
})

async function exportedBranch(t, withTimestamps) {
  const { directory, node, calls, update } = await fixture(t)
  writeTranscript(directory, [
    userStep(0, 'Base question', '2026-01-01T00:00:00Z'),
    replyStep(1, 'Base answer', '2026-01-01T00:00:01Z'),
  ])
  appendFileSync(transcriptPath(directory), `${JSON.stringify(replyStep(1, 'Base replacement', '2026-01-01T00:00:02Z'))}\n`)
  await until('branch history established', () => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === SESSION)?.last_text === 'Base replacement')
  const live = await settleLive(directory, node, calls, update, 'Branch answer')
  const liveUser = live.items.findLast((item) => item.role === 'user' && item.kind === 'text')
  const liveReply = live.items.find((item) => item.role === 'assistant' && item.text === 'Branch answer')
  const batchCount = node.all('session.items').length
  appendFileSync(transcriptPath(directory), `${JSON.stringify(userStep(2, 'Hello', withTimestamps ? liveUser.ts : undefined))}\n${JSON.stringify(replyStep(3, 'Branch answer', withTimestamps ? liveReply.ts : undefined))}\n`)
  return { node, live, liveReply, batchCount }
}

test('an equivalent branched export keeps live identities and sends only the changed tail', async (t) => {
  const { node, live, liveReply, batchCount } = await exportedBranch(t, true)
  const batch = await until('branched native handoff', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history === live.history && candidate.update && candidate.items?.some((item) => item.id === liveReply.id)))
  assert.ok(batch.items.every((item) => item.seq > 2), 'unchanged committed steps leaked into the update')
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, live.history)
  assert.equal(page.committed_to_seq, undefined)
  const visible = (p) => p.items.filter(item => item.kind === 'text').map(item => [item.id, item.text])
  assert.deepEqual(visible(page), visible(live))
  assert.deepEqual(visible(page).map(item => item[1]), ['Base question', 'Base replacement', 'Hello', 'Branch answer'])
})

test('a branched export without identity timestamps still resets', async (t) => {
  const { node, live, batchCount } = await exportedBranch(t, false)
  const batch = await until('missing native timestamp resets', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history && candidate.history !== live.history && candidate.items?.length === 0))
  assert.equal(batch.from_seq, batch.to_seq)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, batch.history)
  const texts = page.items.filter((item) => item.kind === 'text').map((item) => item.text)
  assert.deepEqual(texts, ['Base question', 'Base replacement', 'Hello', 'Branch answer'])
})

test('full reparses preserve unchanged revision metadata and reset instead of restamping after eviction', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-revision-reparse-'))
  t.after(() => rmSync(directory, { recursive: true, force: true }))
  const brain = join(directory, 'brain')
  const file = join(brain, '.system_generated/logs/transcript_full.jsonl')
  mkdirSync(join(file, '..'), { recursive: true })
  const planner = replyStep(2, 'Planner v1', '2026-01-01T00:00:02Z')
  const filler = { step_index: 1, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: '2026-01-01T00:00:01Z', content: 'Earlier result' }
  const first = { step_index: 3, source: 'MODEL', type: 'GENERIC', status: 'RUNNING', created_at: '2026-01-01T00:00:03Z', content: 'First running' }
  const second = { step_index: 4, source: 'MODEL', type: 'GENERIC', status: 'RUNNING', created_at: '2026-01-01T00:00:04Z', content: 'Second running' }
  writeFileSync(file, `${[replyStep(0, 'Opening', '2026-01-01T00:00:00Z'), filler, planner].map((step) => JSON.stringify(step)).join('\n')}\n`)
  readTranscript(brain, true)
  appendFileSync(file, `${JSON.stringify({ ...planner, content: 'Planner v2' })}\n`)
  const unsafe = readTranscript(brain, true)
  assert.deepEqual(unsafe.updates, {})
  appendFileSync(file, `${JSON.stringify(first)}\n`)
  readTranscript(brain, true)
  appendFileSync(file, `${JSON.stringify({ ...first, status: 'DONE', content: 'First done' })}\n`)
  readTranscript(brain, true)
  appendFileSync(file, `${JSON.stringify(second)}\n`)
  readTranscript(brain, true)
  appendFileSync(file, `${JSON.stringify({ ...second, status: 'DONE', content: 'Second done' })}\n`)
  const beforePressure = readTranscript(brain, true)
  const versions = Object.values(beforePressure.updates)
  assert.equal(versions.length, 2)
  assert.ok(versions[0] < versions[1], `expected ordered per-seq versions, got ${JSON.stringify(beforePressure.updates)}`)

  const pressure = (count, prefix) => {
    for (let index = 0; index < count; index++) {
      const other = join(directory, prefix, String(index))
      mkdirSync(join(other, '.system_generated/logs'), { recursive: true })
      writeFileSync(join(other, '.system_generated/logs/transcript_full.jsonl'), `${JSON.stringify(replyStep(0, `${prefix}-${index}`, '2026-01-02T00:00:00Z'))}\n`)
      readTranscript(other, true)
    }
  }
  pressure(140, 'cache-only')
  const unchanged = readTranscript(brain, true)
  assert.equal(unchanged.generation, beforePressure.generation)
  assert.equal(unchanged.updateVersion, beforePressure.updateVersion)
  assert.deepEqual(unchanged.updates, beforePressure.updates)

  pressure(260, 'cold-reparse')
  appendFileSync(file, `${JSON.stringify({ ...second, status: 'DONE', content: 'Second done again' })}\n`)
  const cold = readTranscript(brain, true)
  assert.notEqual(cold.generation, beforePressure.generation)
  assert.ok(cold.updateVersion > beforePressure.updateVersion, 'a cold full reparse must not regress the version watermark')
  assert.deepEqual(cold.updates, {})
})

test('a compact-to-full transition and later pure appends never get stuck below a version watermark', async (t) => {
  const { directory, node } = await fixture(t)
  const compact = join(directory, 'config/brain', RAW, '.system_generated/logs/transcript.jsonl')
  mkdirSync(join(compact, '..'), { recursive: true })
  const call = {
    ...replyStep(0, '', '2026-01-01T00:00:00Z'),
    tool_calls: [{ name: 'run_command', args: { CommandLine: 'true' } }],
  }
  const running = { step_index: 1, source: 'MODEL', type: 'GENERIC', status: 'RUNNING', created_at: '2026-01-01T00:00:01Z', content: 'Running' }
  writeFileSync(compact, `${JSON.stringify(call)}\n${JSON.stringify(running)}\n`)
  await until('compact baseline listed', () => {
    const row = node.last('runtime.sessions')?.sessions.find((candidate) => candidate.session_id === SESSION)
    return row?.rev === 2
  })
  appendFileSync(compact, `${JSON.stringify({ ...running, status: 'DONE', content: 'Compact done' })}\n`)
  await until('compact completion pushed', () => node.last('session.items')?.items?.some((item) => item.text === 'Compact done'))
  const batchCount = node.all('session.items').length

  writeTranscript(directory, [call, running, { ...running, status: 'DONE', content: 'Compact done' }, replyStep(2, 'Full reply', '2026-01-01T00:00:02Z')])
  const reset = await until('full target resets the compact window', () => node.all('session.items').slice(batchCount)
    .find((candidate) => candidate.items?.length === 0 && candidate.from_seq === 3 && candidate.to_seq === 3))
  const fullPage = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(fullPage.history, reset.history)
  assert.equal(fullPage.items.find((item) => item.text === 'Full reply')?.seq, 3)

  const appendCount = node.all('session.items').length
  appendFileSync(transcriptPath(directory), `${JSON.stringify(replyStep(3, 'Later reply', '2026-01-01T00:00:03Z'))}\n`)
  const appended = await until('pure append after full target', () => node.all('session.items').slice(appendCount)
    .find((candidate) => candidate.items?.some((item) => item.text === 'Later reply')))
  assert.equal(appended.history, reset.history)
  assert.equal(appended.from_seq, 3)
  assert.equal(appended.to_seq, 4)
})

test('the later async revision wins even when both flights share one predecessor', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-async-revisions-'))
  const brain = join(directory, 'brain')
  const file = join(brain, '.system_generated/logs/transcript_full.jsonl')
  mkdirSync(join(file, '..'), { recursive: true })
  const call = { ...replyStep(0, '', '2026-01-01T00:00:00Z'), tool_calls: [{ name: 'run_command', args: { CommandLine: 'true' } }] }
  const running = { step_index: 1, source: 'MODEL', type: 'GENERIC', status: 'RUNNING', created_at: '2026-01-01T00:00:01Z', content: 'Running' }
  writeFileSync(file, `${JSON.stringify(call)}\n${JSON.stringify(running)}\n`)
  await readTranscriptAsync(brain, true)

  const originalOpen = fs.promises.open
  const starts = []
  const releases = []
  let aStarted
  let bStarted
  const aRead = new Promise((resolve) => { aStarted = resolve })
  const bRead = new Promise((resolve) => { bStarted = resolve })
  let flight = 0
  fs.promises.open = async function (path, ...args) {
    const handle = await originalOpen.call(this, path, ...args)
    if (String(path) !== file || flight >= 2) return handle
    const mine = flight++
    const originalRead = handle.read
    let reads = 0
    handle.read = async (...readArgs) => {
      const result = await originalRead.apply(handle, readArgs)
      reads++
      if (reads === 2) {
        const ready = mine === 0 ? aStarted : bStarted
        ready()
        await new Promise((resolve) => { releases[mine] = resolve })
      }
      return result
    }
    starts.push(mine)
    return handle
  }
  syncBuiltinESMExports()
  t.after(() => {
    for (const release of releases) release?.()
    fs.promises.open = originalOpen
    syncBuiltinESMExports()
    rmSync(directory, { recursive: true, force: true })
  })

  appendFileSync(file, `${JSON.stringify({ ...running, status: 'DONE', content: 'First done' })}\n`)
  const flightA = readTranscriptAsync(brain, true)
  await aRead
  appendFileSync(file, `${JSON.stringify({ ...running, status: 'DONE', content: 'Final done' })}\n`)
  const flightB = readTranscriptAsync(brain, true)
  await bRead
  releases[0]()
  const a = await flightA
  releases[1]()
  const b = await flightB

  assert.equal(a.steps.at(-1).content, 'First done')
  assert.equal(b.steps.at(-1).content, 'Final done')
  assert.ok(b.updateVersion > a.updateVersion, `later flight version ${b.updateVersion} must exceed ${a.updateVersion}`)
  assert.ok(b.updates[2] > a.updates[2], 'the later result carries a newer per-seq version')
  const final = readTranscript(brain, true)
  assert.equal(final.steps.at(-1).content, 'Final done')
  assert.equal(final.updateVersion, b.updateVersion)
  assert.deepEqual(starts, [0, 1])
})

test('read serials follow invocation order even when stat completion is reversed', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-stat-reorder-'))
  const brain = join(directory, 'brain')
  const file = join(brain, '.system_generated/logs/transcript_full.jsonl')
  mkdirSync(join(file, '..'), { recursive: true })
  const running = { step_index: 0, source: 'MODEL', type: 'GENERIC', status: 'RUNNING', created_at: '2026-01-01T00:00:00Z', content: 'Running' }
  writeFileSync(file, `${JSON.stringify(running)}\n`)
  await readTranscriptAsync(brain, true)

  const originalStat = fs.promises.stat
  let releaseA
  let markA
  const aStarted = new Promise((resolve) => { markA = resolve })
  let stats = 0
  fs.promises.stat = async function (path, ...args) {
    if (String(path) === file && stats++ === 0) {
      markA()
      await new Promise((resolve) => { releaseA = resolve })
    }
    return originalStat.call(this, path, ...args)
  }
  syncBuiltinESMExports()
  t.after(() => {
    releaseA?.()
    fs.promises.stat = originalStat
    syncBuiltinESMExports()
    rmSync(directory, { recursive: true, force: true })
  })

  appendFileSync(file, `${JSON.stringify({ ...running, status: 'DONE', content: 'First done' })}\n`)
  const flightA = readTranscriptAsync(brain, true)
  await aStarted
  appendFileSync(file, `${JSON.stringify({ ...running, status: 'DONE', content: 'Final done' })}\n`)
  const b = await readTranscriptAsync(brain, true)
  appendFileSync(file, `${JSON.stringify({ ...running, status: 'DONE', content: 'Latest on disk' })}\n`)
  releaseA()
  const a = await flightA

  assert.equal(b.steps.at(-1).content, 'Final done')
  assert.equal(a.steps.at(-1).content, 'Latest on disk')
  assert.ok(a.updateVersion < b.updateVersion, `the earlier invocation must keep the earlier serial: ${a.updateVersion} vs ${b.updateVersion}`)
})

test('a missing transcript still resets an older watched window', async (t) => {
  const { directory, node } = await fixture(t)
  writeTranscript(directory, [userStep(0, 'Question', '2026-01-01T00:00:00Z'), replyStep(1, 'Visible answer', '2026-01-01T00:00:01Z')])
  await until('initial answer visible', () => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === SESSION)?.rev === 2)
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const batchCount = node.all('session.items').length
  rmSync(transcriptPath(directory))
  const batch = await until('missing transcript resets', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history && candidate.history !== before.history && candidate.items?.length === 0 && candidate.from_seq === 0 && candidate.to_seq === 0))
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, batch.history)
  assert.deepEqual(page.items, [])
})

test('a delayed older miss cannot seed the missing state after content recovery', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-delayed-miss-'))
  const brain = join(directory, 'brain')
  const file = join(brain, '.system_generated/logs/transcript_full.jsonl')
  mkdirSync(join(file, '..'), { recursive: true })
  writeFileSync(file, `${JSON.stringify(replyStep(0, 'Initial content', '2026-01-01T00:00:00Z'))}\n`)
  await readTranscriptAsync(brain, true)
  rmSync(file)
  await readTranscriptAsync(brain, true)

  const originalStat = fs.promises.stat
  let releaseA
  let markA
  const aStarted = new Promise((resolve) => { markA = resolve })
  let stats = 0
  fs.promises.stat = async function (path, ...args) {
    if (String(path) === file && stats++ === 0) {
      markA()
      await new Promise((resolve) => { releaseA = resolve })
    }
    return originalStat.call(this, path, ...args)
  }
  syncBuiltinESMExports()
  t.after(() => {
    releaseA?.()
    fs.promises.stat = originalStat
    syncBuiltinESMExports()
    rmSync(directory, { recursive: true, force: true })
  })

  const flightA = readTranscriptAsync(brain, true)
  await aStarted
  writeFileSync(file, `${JSON.stringify(replyStep(0, 'Recovered content', '2026-01-01T00:00:01Z'))}\n`)
  const recovered = await readTranscriptAsync(brain, true)
  rmSync(file)
  releaseA()
  const stale = await flightA
  assert.ok(stale.updateVersion < recovered.updateVersion)

  const fresh = await readTranscriptAsync(brain, true)
  assert.ok(fresh.updateVersion > recovered.updateVersion)
  assert.notEqual(fresh.generation, recovered.generation)
  const repeated = await readTranscriptAsync(brain, true)
  assert.equal(repeated.generation, fresh.generation)
  assert.equal(repeated.updateVersion, fresh.updateVersion)
})

test('a zero-byte transcript does not become content-bearing when it disappears', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-zero-transcript-'))
  const brain = join(directory, 'brain')
  const file = join(brain, '.system_generated/logs/transcript_full.jsonl')
  mkdirSync(join(file, '..'), { recursive: true })
  t.after(() => rmSync(directory, { recursive: true, force: true }))
  writeFileSync(file, '')
  assert.equal(readTranscript(brain, true).generation, '')
  rmSync(file)
  assert.equal(readTranscript(brain, true).generation, '')
})

test('missing-generation identity survives pressure from other missing targets', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-missing-pressure-'))
  const brain = join(directory, 'brain')
  const file = join(brain, '.system_generated/logs/transcript_full.jsonl')
  mkdirSync(join(file, '..'), { recursive: true })
  t.after(() => rmSync(directory, { recursive: true, force: true }))
  writeFileSync(file, `${JSON.stringify(replyStep(0, 'Known content', '2026-01-01T00:00:00Z'))}\n`)
  readTranscript(brain, true)
  rmSync(file)
  const missing = readTranscript(brain, true)
  assert.notEqual(missing.generation, '')
  for (let index = 0; index < 300; index++) readTranscript(join(directory, 'other', String(index)), true)
  const repeated = readTranscript(brain, true)
  assert.equal(repeated.generation, missing.generation)
  assert.equal(repeated.updateVersion, missing.updateVersion)
})

test('a real branch rewrite emits an empty tip reset instead of replaying all items', async (t) => {
  const { directory, node } = await fixture(t)
  const initial = [
    userStep(0, 'Question', '2026-01-01T00:00:00Z'),
    replyStep(1, 'First answer', '2026-01-01T00:00:01Z'),
  ]
  writeTranscript(directory, initial)
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const batchCount = node.all('session.items').length

  appendFileSync(transcriptPath(directory), `${JSON.stringify(replyStep(1, 'Replacement answer', '2026-01-01T00:00:02Z'))}\n`)
  const batch = await until('branch reset', () => node.all('session.items').slice(batchCount).find((candidate) =>
    candidate.history && candidate.history !== before.history))

  assert.deepEqual(batch.items, [])
  assert.equal(batch.to_seq, 2)
  assert.equal(batch.from_seq, batch.to_seq)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, batch.history)
  assert.equal(page.items.find((item) => item.role === 'assistant' && item.kind === 'text')?.text, 'Replacement answer')
})

test('identical transcript bytes returning after a miss advance the watermark and heal the watcher', async (t) => {
  const { directory, node } = await fixture(t)
  const brain = join(directory, 'config/brain', RAW)
  const file = transcriptPath(directory)
  const held = `${file}.held`
  writeTranscript(directory, [userStep(0, 'Question', '2026-01-01T00:00:00Z'), replyStep(1, 'Restored answer', '2026-01-01T00:00:01Z')])
  await until('initial content visible before restore', () => node.last('runtime.sessions')?.sessions.find((row) => row.session_id === SESSION)?.rev === 2)
  const before = await node.peer.call('session.items', { session_id: SESSION })
  const originalBytes = readFileSync(file)
  const originalStat = statSync(file)
  const missingCount = node.all('session.items').length

  renameSync(file, held)
  await until('missing content resets before identical restore', () => node.all('session.items').slice(missingCount).find((candidate) =>
    candidate.history && candidate.history !== before.history && candidate.items?.length === 0 && candidate.from_seq === 0 && candidate.to_seq === 0))
  const missingRead = readTranscript(brain, true)
  assert.deepEqual(missingRead.steps, [])
  assert.ok(missingRead.updateVersion > 0)

  const restoreCount = node.all('session.items').length
  renameSync(held, file)
  assert.deepEqual(readFileSync(file), originalBytes)
  const restoredStat = statSync(file)
  assert.equal(restoredStat.ino, originalStat.ino)
  assert.equal(restoredStat.size, originalStat.size)
  assert.equal(restoredStat.mtimeMs, originalStat.mtimeMs)

  const restored = await until('identical bytes restore a tip reset', () => node.all('session.items').slice(restoreCount).find((candidate) =>
    candidate.history === before.history && candidate.items?.length === 0 && candidate.from_seq === before.to_seq && candidate.to_seq === before.to_seq))
  assert.equal(restored.from_seq, restored.to_seq)
  const finalRead = readTranscript(brain, true)
  assert.ok(finalRead.updateVersion > missingRead.updateVersion, `restored version ${finalRead.updateVersion} must exceed missing version ${missingRead.updateVersion}`)
  assert.notEqual(finalRead.generation, missingRead.generation)
  assert.equal(finalRead.steps.at(-1).content, 'Restored answer')
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, before.history)
  assert.deepEqual(page.items.filter((item) => item.kind === 'text').map((item) => item.text), ['Question', 'Restored answer'])
})

test('rejected equivalent handoff and same-history revision retry after rewatch', { timeout: 20_000 }, async (t) => {
  const { directory, node, runtime, calls, update } = await fixture(t)
  const live = await settleLive(directory, node, calls, update, 'Rejected handoff', 'msg-rejected-handoff')
  const liveUser = live.items.find((item) => item.role === 'user' && item.kind === 'text')
  const liveReply = live.items.find((item) => item.role === 'assistant' && item.kind === 'text')

  await node.peer.call('session.unwatch', { session_id: SESSION })
  writeTranscript(directory, [userStep(0, 'Hello', liveUser.ts), replyStep(1, 'Rejected handoff', liveReply.ts)])
  const rejectedHandoffs = node.all('session.items').length
  await runtime.pollAppend(RAW)
  assert.equal(node.all('session.items').length, rejectedHandoffs)

  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 0 })
  const handoff = await until('accepted equivalent handoff retries after rejection', () => node.all('session.items').slice(rejectedHandoffs)
    .find((candidate) => candidate.history === live.history && candidate.update === true && candidate.items?.some((item) => item.id === liveReply.id)))
  assert.notEqual(handoff.from_seq, 0)

  const call = {
    ...replyStep(2, '', '2026-01-02T00:00:00Z'),
    tool_calls: [{ name: 'run_command', args: { CommandLine: 'true' } }],
  }
  const running = {
    step_index: 3,
    source: 'MODEL',
    type: 'GENERIC',
    status: 'RUNNING',
    created_at: '2026-01-02T00:00:01Z',
    content: 'Revision running',
  }
  appendFileSync(transcriptPath(directory), `${JSON.stringify(call)}\n${JSON.stringify(running)}\n`)
  await until('revision baseline pushed', () => node.last('session.items')?.items?.some((item) => item.text === 'Revision running'))
  const beforeRevision = await node.peer.call('session.items', { session_id: SESSION })

  await node.peer.call('session.unwatch', { session_id: SESSION })
  appendFileSync(transcriptPath(directory), `${JSON.stringify({ ...running, status: 'DONE', content: 'Revision complete' })}\n`)
  const rejectedRevisions = node.all('session.items').length
  await runtime.pollAppend(RAW)
  assert.equal(node.all('session.items').length, rejectedRevisions)

  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 0 })
  const revision = await until('accepted same-history revision retries after rejection', () => node.all('session.items').slice(rejectedRevisions)
    .find((candidate) => candidate.update === true && candidate.items?.some((item) => item.text === 'Revision complete')))
  assert.equal(revision.history, beforeRevision.history)
  assert.equal(revision.from_seq, beforeRevision.to_seq)
  assert.equal(revision.to_seq, beforeRevision.to_seq)
  assert.deepEqual(revision.items.map((item) => [item.seq, item.text]), [[4, 'Revision complete']])
})

test('transient zero-byte truncation during transcript rewrite preserves cached history instead of blanking', { timeout: 20_000 }, async (t) => {
  const { directory, node } = await fixture(t)
  const brainDir = join(directory, 'config/brain', RAW)
  writeTranscript(directory, [
    userStep(0, 'Hello before rewrite', '2026-01-01T00:00:00Z'),
    replyStep(1, 'Answer before rewrite', '2026-01-01T00:00:01Z'),
  ])
  const before = await node.peer.call('session.items', { session_id: SESSION })
  assert.deepEqual(before.items.filter((i) => i.kind === 'text').map((i) => i.text), ['Hello before rewrite', 'Answer before rewrite'])

  // Truncate to 0 bytes (simulating O_TRUNC mid-rewrite window): both sync and async reads must preserve cached steps.
  writeFileSync(transcriptPath(directory), '')
  const syncRead = readTranscript(brainDir, true)
  const asyncRead = await readTranscriptAsync(brainDir, true)
  assert.equal(syncRead.steps.length, 2, 'sync read must keep cached steps across transient 0-byte truncation')
  assert.equal(asyncRead.steps.length, 2, 'async read must keep cached steps across transient 0-byte truncation')

  const during = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(during.history, before.history)
  assert.deepEqual(during.items.filter((i) => i.kind === 'text').map((i) => i.text), ['Hello before rewrite', 'Answer before rewrite'])

  // Once the rewrite finishes with an extra turn, reads pick up the full updated transcript cleanly.
  writeTranscript(directory, [
    userStep(0, 'Hello before rewrite', '2026-01-01T00:00:00Z'),
    replyStep(1, 'Answer before rewrite', '2026-01-01T00:00:01Z'),
    userStep(2, 'Second question', '2026-01-01T00:00:02Z'),
  ])
  const after = await node.peer.call('session.items', { session_id: SESSION })
  assert.deepEqual(after.items.filter((i) => i.kind === 'text').map((i) => i.text), ['Hello before rewrite', 'Answer before rewrite', 'Second question'])
})

test('cancelling a turn after partial streaming preserves streamed text until export catches up', { timeout: 20_000 }, async (t) => {
  const { directory, node, calls, update } = await fixture(t)
  await node.peer.call('session.send', { session_id: SESSION, text: 'Stream then cancel', assistant: true, client_msg_id: 'cmsg-cancel-partial' })
  await until('prompt reached ACP', () => calls().filter((c) => c.method === 'session/prompt').length === 1)
  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Partial streamed answer' } })
  await until('partial delta arrived', () => node.all('session.delta').some((d) => String(d?.text || '').includes('Partial streamed answer')))

  const interrupting = node.peer.call('session.interrupt', { session_id: SESSION })
  update({ end: true })
  await interrupting
  await until('turn settled after interrupt', () => node.last('runtime.sessions')?.sessions.find((r) => r.session_id === SESSION)?.status !== 'working')

  // Even before transcript_full.jsonl has exported, items must retain the user prompt and partial reply instead of going blank.
  const page = await node.peer.call('session.items', { session_id: SESSION })
  const texts = page.items.filter((i) => i.kind === 'text').map((i) => i.text)
  assert.ok(texts.includes('Stream then cancel'), `expected user input retained, got ${JSON.stringify(texts)}`)
  assert.ok(texts.includes('Partial streamed answer'), `expected partial reply retained, got ${JSON.stringify(texts)}`)
})

test('rewriting committed usage during handoff invalidates the range and retains the revised metadata', async (t) => {
  const { directory, node, calls, update } = await fixture(t)
  const question = userStep(0, 'Base question', '2026-01-01T00:00:00Z')
  const reply = replyStep(1, 'Base answer', '2026-01-01T00:00:01Z')
  writeTranscript(directory, [question, reply])
  await until('base history established', () => node.last('runtime.sessions')?.sessions.find(row => row.session_id === SESSION)?.last_text === 'Base answer')
  const live = await settleLive(directory, node, calls, update, 'Next answer')
  const liveUser = live.items.findLast(item => item.role === 'user' && item.kind === 'text')
  const liveReply = live.items.find(item => item.text === 'Next answer')
  const start = node.all('session.items').length
  writeTranscript(directory, [
    question, { ...reply, model: 'test-model', usage: { input_tokens: 14, output_tokens: 6 } },
    userStep(2, 'Hello', liveUser.ts), replyStep(3, 'Next answer', liveReply.ts),
  ])
  const reset = await until('rewritten prefix reset', () => node.all('session.items').slice(start)
    .find(b => b.history && b.history !== live.history && b.items?.length === 0))
  assert.equal(reset.from_seq, reset.to_seq)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.equal(page.history, reset.history)
  assert.ok(page.items.some(i => i.seq === 2 && i.usage))
  assert.deepEqual(page.items.filter(i => i.kind === 'text').map(i => i.text), ['Base question', 'Base answer', 'Hello', 'Next answer'])
})
