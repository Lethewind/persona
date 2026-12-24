// History listing: driver.listHistory for the Antigravity CLI (`agy`) and the Antigravity
// Desktop companion (`antigravity-desktop`). All fixtures are synthetic temp directories and fake node RPCs;
// no real Antigravity binary, account or conversation is touched.
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { pathToFileURL } from 'node:url'
import { startFakeNode, until as waitUntil } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { createDesktopRuntime } from '../lib/desktop.js'
import { historyMs } from '../lib/history.js'

const DAY = 86_400_000
const NOW = Date.parse('2026-12-06T12:00:00Z')
const iso = (ms) => new Date(ms).toISOString()
// Deterministic synthetic UUIDs of the form the Antigravity readers accept.
const U = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`

function writeTranscript(root, id, ageDays) {
  const logs = join(root, 'brain', id, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript.jsonl')
  const at = NOW - ageDays * DAY
  writeFileSync(file, JSON.stringify({
    step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: iso(at), content: 'synthetic step',
  }) + '\n')
  utimesSync(file, new Date(at), new Date(at))
  return file
}

async function startAgy(t, home, agyDir, extra = {}) {
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir, socketPath: n.path, log: () => {},
    runtime: 'agy', launcher: 'agy', prefix: 'agy-', ...extra,
  })
  t.after(async () => { await runtime.stop() })
  runtime.start()
  await n.ready
  return { n, runtime }
}

async function startDesktop(t, dir, extra = {}) {
  const n = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir, socketPath: n.path, refreshMs: 0, pollMs: 25, workingPollMs: 1000,
    log: () => {}, discover: async () => null, call: async () => ({ trajectorySummaries: {} }), ...extra,
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  return { n, runtime }
}

// ---- agy (Antigravity CLI) ----

test('agy declares caps.history and pages the full disk catalog in the window with real timestamps', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  writeTranscript(agyDir, U(1), 2)    // newest
  writeTranscript(agyDir, U(2), 6)
  writeTranscript(agyDir, U(3), 30)
  writeTranscript(agyDir, U(4), 100)  // beyond the live 7d/80 window
  writeTranscript(agyDir, U(5), -10)  // future row: outside until
  const { n } = await startAgy(t, home, agyDir)
  assert.equal(n.hello.caps?.history, true, 'the hello must advertise caps.history once listHistory exists')

  const page = await n.peer.call('sessions.history', {
    since: iso(NOW - 120 * DAY), until: iso(NOW + DAY), limit: 200,
  })
  assert.deepEqual(page.rows.map((r) => r.session_id), ['agy-' + U(1), 'agy-' + U(2), 'agy-' + U(3), 'agy-' + U(4)],
    'full disk catalog windowed newest-first; the future row is excluded')
  assert.equal(page.complete, true)
  const byId = Object.fromEntries(page.rows.map((r) => [r.session_id, r]))
  assert.equal(byId['agy-' + U(3)].updated_at, iso(NOW - 30 * DAY), 'real transcript mtime survives')
  assert.equal(byId['agy-' + U(4)].updated_at, iso(NOW - 100 * DAY))
  assert.equal(byId['agy-' + U(1)].status, 'offline')
})

test('agy history pages with a cursor and clamps the limit through the shared helper', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-page-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  for (let i = 1; i <= 5; i++) writeTranscript(agyDir, U(10 + i), i) // U11 newest (1d) … U15 oldest (5d)
  const { n } = await startAgy(t, home, agyDir)
  const params = { since: iso(NOW - 30 * DAY), until: iso(NOW), limit: 2 }
  const first = await n.peer.call('sessions.history', params)
  assert.deepEqual(first.rows.map((r) => r.session_id), ['agy-' + U(11), 'agy-' + U(12)])
  assert.ok(first.next_cursor, 'a cursor is returned when more rows exist')
  const second = await n.peer.call('sessions.history', { ...params, cursor: first.next_cursor })
  assert.deepEqual(second.rows.map((r) => r.session_id), ['agy-' + U(13), 'agy-' + U(14)])
  const third = await n.peer.call('sessions.history', { ...params, cursor: second.next_cursor })
  assert.deepEqual(third.rows.map((r) => r.session_id), ['agy-' + U(15)])
  assert.equal(third.next_cursor, '')
})

test('agy history serves every page of one walk from its first scan, and scans again for the next walk', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-walk-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  for (let i = 1; i <= 4; i++) writeTranscript(agyDir, U(i), i)
  const { n } = await startAgy(t, home, agyDir)
  const window = { since: iso(NOW - 60 * DAY), until: iso(NOW + DAY), limit: 2 }
  const ids = (page) => page.rows.map((r) => r.session_id)

  const first = await n.peer.call('sessions.history', window)
  assert.deepEqual(ids(first), ['agy-' + U(1), 'agy-' + U(2)])
  writeTranscript(agyDir, U(5), 5) // only a second scan could see it
  const second = await n.peer.call('sessions.history', { ...window, cursor: first.next_cursor })
  assert.deepEqual(ids(second), ['agy-' + U(3), 'agy-' + U(4)])
  assert.equal(second.next_cursor, '', 'the walk ends where its own scan ends')
  assert.equal(second.complete, true)

  // The finished walk keeps nothing: an old cursor, another window and a new walk each scan the disk.
  const again = await n.peer.call('sessions.history', { ...window, cursor: first.next_cursor, limit: 10 })
  assert.deepEqual(ids(again), ['agy-' + U(3), 'agy-' + U(4), 'agy-' + U(5)])
  const other = await n.peer.call('sessions.history', { ...window, since: iso(NOW - 50 * DAY), cursor: first.next_cursor, limit: 10 })
  assert.deepEqual(ids(other), ['agy-' + U(3), 'agy-' + U(4), 'agy-' + U(5)])
  const fresh = await n.peer.call('sessions.history', { ...window, limit: 10 })
  assert.equal(fresh.rows.length, 5)
})

test('agy history serves the pages the node walks by lowering until from one scan', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-until-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  for (let i = 1; i <= 4; i++) writeTranscript(agyDir, U(i), i)
  const { n } = await startAgy(t, home, agyDir)
  const read = async (until) => (await n.peer.call('sessions.history', { since: iso(NOW - 60 * DAY), until, limit: 2 })).rows.map((r) => r.session_id)

  assert.deepEqual(await read(iso(Date.now() + DAY)), ['agy-' + U(1), 'agy-' + U(2)])
  writeTranscript(agyDir, U(5), 2.5) // only a second scan could see it
  assert.deepEqual(await read(iso(NOW - 2 * DAY)), ['agy-' + U(3), 'agy-' + U(4)], 'a window that ended before the scan')
  assert.deepEqual(await read(iso(NOW - 2 * DAY)), ['agy-' + U(5), 'agy-' + U(3)], 'the walk above reached its end')
  writeTranscript(agyDir, U(6), 0.5)
  assert.deepEqual(await read(iso(Date.now() + DAY)), ['agy-' + U(6), 'agy-' + U(1)], 'a window that reaches past the scan')
})

test('agy history dates conversations that have only metadata, a database or a transcript', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-dates-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(join(agyDir, 'cache'), { recursive: true })
  mkdirSync(join(agyDir, 'conversations'), { recursive: true })
  const at = (days) => new Date(NOW - days * DAY)
  const conversations = {}
  for (const id of [U(1), U(2), U(3)]) conversations[id] = { summary: { Title: 'Kept', UpdatedAt: iso(NOW - 20 * DAY) } }
  writeFileSync(join(agyDir, 'cache', 'conversation_metadata.json'), JSON.stringify({ conversations }))
  const db = join(agyDir, 'conversations', U(2) + '.db')
  writeFileSync(db, '')
  utimesSync(db, at(4), at(4))
  writeTranscript(agyDir, U(3), 2)
  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 60 * DAY), until: iso(NOW + DAY), limit: 10 })
  const row = Object.fromEntries(page.rows.map((r) => [r.session_id, r]))
  assert.equal(row['agy-' + U(1)]?.updated_at, iso(NOW - 20 * DAY), 'metadata only')
  assert.equal(row['agy-' + U(2)]?.updated_at, iso(NOW - 4 * DAY), 'a database written later')
  assert.equal(row['agy-' + U(3)]?.active_at, iso(NOW - 2 * DAY), 'a transcript written later')
})

test('agy history marks Persona-closed/archived and assistant conversations', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-arch-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  const id = U(21)
  writeTranscript(agyDir, id, 3)
  // The runtime's persisted Persona session state (schema enforced by lib/session-state.js).
  const stateDir = join(agyDir, 'brain', id)
  writeFileSync(join(stateDir, '.persona-session.json'), JSON.stringify({
    version: 1, raw_id: id, runtime: 'agy', launcher: 'agy', prefix: 'agy-',
    created_at: NOW - 4 * DAY, cwd: join(home, '.persona', 'assistant'),
    awaiting_first_message: false, assistant: true, deferred: false, closed: true,
  }) + '\n')
  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 30 * DAY), until: iso(NOW + DAY) })
  const row = page.rows.find((r) => r.session_id === 'agy-' + id)
  assert.ok(row, 'the archived conversation is listed by history')
  assert.equal(row.archived, true)
  assert.equal(row.assistant, true)
  assert.equal(row.updated_at, iso(NOW - 3 * DAY), 'transcript mtime is the row time, not the state write')
})

test('agy history reports complete=false when the brain catalog cannot be read', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-fail-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(join(agyDir, 'brain'), 'not a directory') // ENOTDIR on readdir
  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 30 * DAY), until: iso(NOW) })
  assert.equal(page.complete, false, 'a failed catalog scan must not claim a complete window')
  assert.deepEqual(page.rows, [])
})

// ---- antigravity-desktop ----

test('antigravity-desktop declares caps.history and pages the disk catalog with real timestamps', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeTranscript(dir, U(1), 2)
  writeTranscript(dir, U(2), 6)
  writeTranscript(dir, U(3), 30)
  writeTranscript(dir, U(4), 100)
  writeTranscript(dir, U(5), -10)
  const { n } = await startDesktop(t, dir)
  assert.equal(n.hello.caps?.history, true)
  const page = await n.peer.call('sessions.history', {
    since: iso(NOW - 120 * DAY), until: iso(NOW + DAY), limit: 200,
  })
  assert.deepEqual(page.rows.map((r) => r.session_id), ['desktop-agy-' + U(1), 'desktop-agy-' + U(2), 'desktop-agy-' + U(3), 'desktop-agy-' + U(4)])
  assert.equal(page.complete, true)
  const byId = Object.fromEntries(page.rows.map((r) => [r.session_id, r]))
  assert.equal(byId['desktop-agy-' + U(3)].updated_at, iso(NOW - 30 * DAY))
  assert.equal(byId['desktop-agy-' + U(4)].updated_at, iso(NOW - 100 * DAY))
  assert.equal(byId['desktop-agy-' + U(1)].agent_label, 'Antigravity Desktop')
})

test('antigravity-desktop history pages with a cursor', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-page-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  for (let i = 1; i <= 5; i++) writeTranscript(dir, U(30 + i), i)
  const { n } = await startDesktop(t, dir)
  const params = { since: iso(NOW - 30 * DAY), until: iso(NOW), limit: 2 }
  const first = await n.peer.call('sessions.history', params)
  assert.deepEqual(first.rows.map((r) => r.session_id), ['desktop-agy-' + U(31), 'desktop-agy-' + U(32)])
  const second = await n.peer.call('sessions.history', { ...params, cursor: first.next_cursor })
  assert.deepEqual(second.rows.map((r) => r.session_id), ['desktop-agy-' + U(33), 'desktop-agy-' + U(34)])
  const third = await n.peer.call('sessions.history', { ...params, cursor: second.next_cursor })
  assert.deepEqual(third.rows.map((r) => r.session_id), ['desktop-agy-' + U(35)])
})

test('antigravity-desktop history includes hub-archived conversations with archived:true and hub titles', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-arch-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = U(41)
  writeTranscript(dir, id, 3)
  const listCalls = []
  // The fake Desktop returns the archived conversation with its annotation for both the live list's
  // includeArchived:false request (the real API still marks it, which is how listSessions excludes it) and the
  // history scan's includeArchived:true request.
  const conversationCall = async (hub, method, body) => {
    if (method === 'ListConversations') {
      listCalls.push(body?.includeArchived === true)
      return {
        conversations: [{
          id,
          annotations: { archived: true, title: 'Archived desktop chat' },
          state: { runState: 'RUN_STATE_IDLE', updateTime: iso(NOW - 3 * DAY) },
          metadata: { createTime: iso(NOW - 4 * DAY) },
        }],
        nextPageToken: '',
      }
    }
    return {}
  }
  const call = async (hub, method) => method === 'GetAllCascadeTrajectories'
    ? { trajectorySummaries: { [id]: { lastModifiedTime: iso(NOW - 3 * DAY), createdTime: iso(NOW - 4 * DAY) } } }
    : {}
  const { n } = await startDesktop(t, dir, {
    discover: async () => ({ httpPort: 1, csrfToken: 'synthetic-token', dir }),
    conversationCall, call,
  })
  const historyCallsStart = listCalls.length
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 60 * DAY), until: iso(NOW + DAY) })
  const row = page.rows.find((r) => r.session_id === 'desktop-agy-' + id)
  assert.ok(row, 'the hub-archived conversation is listed by history')
  assert.equal(row.archived, true)
  assert.equal(row.title, 'Archived desktop chat')
  assert.equal(page.complete, true)
  // A background live-list refresh can append includeArchived:false after the history scan's request, so
  // assert on the calls made by this history RPC rather than on the final element of the shared call log.
  assert.ok(
    listCalls.slice(historyCallsStart).some((includeArchived) => includeArchived === true),
    `the history enrichment asks ListConversations with includeArchived:true; calls=${JSON.stringify(listCalls)}`,
  )
  // The live list still hides the archived conversation (its existing behavior is unchanged).
  await waitUntil('initial runtime.sessions push', () => n.last('runtime.sessions'), 3000)
  const live = n.last('runtime.sessions')?.sessions ?? []
  assert.ok(!live.some((r) => r.session_id === 'desktop-agy-' + id), 'listSessions keeps excluding archived rows')
})

test('antigravity-desktop history reports complete=false when the brain catalog cannot be read', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-history-fail-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(dir, 'brain'), 'not a directory')
  const { n } = await startDesktop(t, dir)
  const page = await n.peer.call('sessions.history', { since: iso(NOW - 30 * DAY), until: iso(NOW) })
  assert.equal(page.complete, false)
  assert.deepEqual(page.rows, [])
})

test('historyMs rejects Go zero times including the space form V8 mis-parses as 2001 and trims whitespace', () => {
  // The exact value conversation_summaries.db stores for a 0-step session. Raw Date.parse on V8
  // returns 978307200000 (2001-01-01T00:00:00Z); historyMs must treat it as missing.
  for (const zero of [
    '0001-01-01 00:00:00+00:00',
    ' 0001-01-01 00:00:00+00:00',
    '0001-01-01T00:00:00Z',
    '0000-12-31T00:00:00Z',
    '   ',
    '',
  ]) {
    assert.equal(historyMs(zero), 0, `zero/blank timestamp ${JSON.stringify(zero)} must normalize to 0`)
  }
  // A real recent timestamp survives, including surrounding whitespace.
  const real = '2026-12-07T08:00:00.000Z'
  assert.equal(historyMs(real), Date.parse(real))
  assert.equal(historyMs(`  ${real}\n`), Date.parse(real))
  // Date and number inputs keep their existing contract.
  assert.equal(historyMs(new Date(real)), Date.parse(real))
  assert.equal(historyMs(Date.parse(real)), Date.parse(real))
  assert.equal(historyMs(Number.NaN), 0)
})

test('historyMs normalizes pre-epoch, zero, negative, and out-of-range Date and number timestamps to 0', () => {
  for (const bad of [
    new Date('0001-01-01T00:00:00Z'),
    new Date('0000-12-31T00:00:00Z'),
    new Date(0),
    new Date(-1),
    new Date(Number.NaN),
    -62135596800000,
    -1,
    0,
    -0,
    8.64e15 + 1,
    Number.POSITIVE_INFINITY,
    Number.NEGATIVE_INFINITY,
  ]) {
    const got = historyMs(bad)
    assert.equal(Object.is(got, 0), true, `non-positive/invalid timestamp ${String(bad)} must normalize to +0, got ${got}`)
  }
  assert.equal(historyMs(1), 1)
  assert.equal(historyMs(8.64e15), 8.64e15)
  assert.equal(historyMs(new Date(1)), 1)
})

function rawSummaryWithInteractionMode(mode) {
  // field 17 (trajectory_metadata, wire type 2) -> { field 25 (interaction_mode, wire type 0) = mode }
  const inner = Buffer.from([0xc8, 0x01, mode])
  return Buffer.concat([Buffer.from([0x8a, 0x01, inner.length]), inner])
}

test('agy history reports complete=false when conversation_summaries.db is unreadable', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-bad-db-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })
  writeTranscript(agyDir, U(51), 2)
  writeFileSync(join(agyDir, 'conversation_summaries.db'), 'not a valid sqlite database')

  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', {
    since: iso(NOW - 30 * DAY), until: iso(NOW + DAY), limit: 200,
  })
  assert.equal(page.complete, false, 'unreadable conversation_summaries.db must report complete=false')
  assert.deepEqual(page.rows.map((r) => r.session_id), ['agy-' + U(51)])
})

test('agy history filters deleted persona-check probes, unowned internal stubs, and unowned print-mode one-shots', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-history-filters-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const liveCwd = join(home, 'repo')
  const deadProbeCwd = join(home, 'persona-check-deleted')
  const deadOwnedProbeCwd = join(home, 'persona-check-owned-deleted')
  mkdirSync(liveCwd, { recursive: true })
  mkdirSync(join(agyDir, 'cache'), { recursive: true })

  for (const id of [U(52), U(53), U(54), U(55), U(57)]) {
    writeTranscript(agyDir, id, 2)
  }
  writeFileSync(
    join(agyDir, 'brain', U(57), '.persona-session.json'),
    JSON.stringify({
      version: 1,
      raw_id: U(57),
      runtime: 'agy',
      launcher: 'agy',
      prefix: 'agy-',
      created_at: NOW - 2 * DAY,
      cwd: deadOwnedProbeCwd,
      awaiting_first_message: false,
      assistant: false,
      deferred: false,
    }) + '\n',
  )
  writeFileSync(
    join(agyDir, 'cache', 'conversation_metadata.json'),
    JSON.stringify({
      conversations: {
        [U(56)]: { is_internal: true, last_modified_time: iso(NOW - 2 * DAY) },
      },
    }),
  )

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec(`
    CREATE TABLE conversation_summaries (
      conversation_id TEXT PRIMARY KEY,
      status TEXT,
      not_fully_idle INTEGER,
      killed INTEGER,
      step_count INTEGER,
      title TEXT,
      workspace_uris TEXT,
      last_modified_time TEXT,
      raw_summary BLOB
    )
  `)
  const insert = db.prepare(`
    INSERT INTO conversation_summaries
      (conversation_id, status, not_fully_idle, killed, step_count, title, workspace_uris, last_modified_time, raw_summary)
    VALUES (?, 'IDLE', 0, 0, 2, ?, ?, ?, ?)
  `)
  const liveUris = JSON.stringify([pathToFileURL(liveCwd).href])
  const deadProbeUris = JSON.stringify([pathToFileURL(deadProbeCwd).href])
  insert.run(U(52), 'Real chat', liveUris, iso(NOW - 2 * DAY), rawSummaryWithInteractionMode(1))
  insert.run(U(53), 'Probe chat', deadProbeUris, iso(NOW - 2 * DAY), rawSummaryWithInteractionMode(1))
  insert.run(U(54), '', liveUris, iso(NOW - 2 * DAY), rawSummaryWithInteractionMode(2))
  insert.run(U(55), 'Titled print chat', liveUris, iso(NOW - 2 * DAY), rawSummaryWithInteractionMode(2))
  db.close()

  const { n } = await startAgy(t, home, agyDir)
  const page = await n.peer.call('sessions.history', {
    since: iso(NOW - 30 * DAY), until: iso(NOW + DAY), limit: 200,
  })
  assert.equal(page.complete, true)
  assert.deepEqual(
    page.rows.map((r) => r.session_id).sort(),
    ['agy-' + U(52), 'agy-' + U(55)].sort(),
    'only the real interactive chat and titled print chat should appear in history',
  )
})
