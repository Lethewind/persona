import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'

const first = 'abc11111-2222-4333-8444-555555555555'
const second = '22222222-3333-4444-8555-666666666666'
const third = '33333333-4444-4555-8666-777777777777'
const row = (id, runState = 'RUN_STATE_IDLE') => ({ id, state: { runState } })
const quiet = { status: 'CASCADE_RUN_STATUS_IDLE' }

async function fixture(t, offline = false) {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-idle-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'conversation_summaries.db')
  const db = new DatabaseSync(file)
  t.after(() => db.close())
  db.exec(`CREATE TABLE conversation_summaries (conversation_id TEXT, status TEXT,
    not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)`)
  const set = (id, status = quiet.status, pending = 0) => {
    db.prepare('DELETE FROM conversation_summaries WHERE conversation_id=?').run(id)
    db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,0,0,'','[]','')").run(id, status, pending)
  }
  set(first)
  const node = await startFakeNode(t)
  const f = {
    hub: offline ? undefined : { dir, httpPort: 12345, pid: 1234 },
    listing: () => ({ conversations: [row(first)] }),
    trajectories: () => ({ trajectorySummaries: { [first]: quiet } }),
    set, file, db, node,
    steps: () => ({ steps: [] }),
    otherCalls: [],
    idle: async () => (await node.peer.call('runtime.check_idle', {})).idle,
    rows: () => node.last('runtime.sessions')?.sessions,
  }
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0, hubCacheMs: 60_000,
    discover: async () => f.hub,
    conversationCall: async (_, method, request) => {
      if (method === 'ListConversations') return f.listing(request)
      if (method === 'CreateConversation') return f.create()
      f.otherCalls.push(method)
      return {}
    },
    call: async (_, method, request) => {
      if (method === 'GetAllCascadeTrajectories') return f.trajectories()
      if (method === 'GetCascadeTrajectorySteps') return f.steps(request)
      f.otherCalls.push(method)
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await until('first Desktop list', () => Array.isArray(f.rows()))
  return f
}

test('Desktop idle probe refuses an offline display list', async t => {
  const f = await fixture(t, true)
  assert.deepEqual(f.rows(), [])
  assert.equal(await f.idle(), false)
})

test('Desktop idle probe checks the full native inventory beyond the visible pages', async t => {
  const f = await fixture(t)
  assert.equal(await f.idle(), true)
  const pages = [
    { conversations: [row(first)], nextPageToken: '1' },
    { conversations: [row(second)], nextPageToken: '2' },
    { conversations: [row(third, 'RUN_STATE_QUEUED')] },
  ]
  const visited = []
  f.listing = ({ pageToken, includeArchived }) => {
    visited.push([pageToken, includeArchived])
    return pages[pageToken || 0]
  }
  assert.equal(await f.idle(), false)
  assert.deepEqual(visited.slice(-3), [[undefined, true], ['1', true], ['2', true]])
  pages[2] = { conversations: [row(third)] }
  assert.equal(await f.idle(), true)
  pages[2].nextPageToken = '1'
  assert.equal(await f.idle(), false)
})

test('Desktop idle probe rejects partial lists and missing or ambiguous native states', async t => {
  const f = await fixture(t)
  const original = f.listing
  for (const listing of [() => { throw new Error('incomplete') }, () => ({}),
    () => ({ conversations: [], complete: 'false' }),
    () => ({ conversations: [], incomplete: 0 }),
    () => ({ conversations: [], nextPageToken: null }),
    () => ({ conversations: [row(first)], nextPageToken: 1 }),
    () => ({ conversations: [row(first)], incomplete: true }),
    () => ({ conversations: [row(first)], hasMore: true }),
    () => ({ conversations: [row(first), row(first)] }),
    () => ({ conversations: [row('broken')] }),
    () => ({ conversations: [row(first, 'RUN_STATE_UNSPECIFIED')] }),
  ]) {
    f.listing = listing
    assert.equal(await f.idle(), false)
  }
  f.listing = original
  for (const trajectories of [() => { throw new Error('unavailable') }, () => ({}),
    () => ({ trajectorySummaries: {}, nextPageToken: 0 }),
    () => ({ trajectorySummaries: {}, truncated: null }),
    () => ({ trajectorySummaries: [] }),
    () => ({ trajectorySummaries: {}, complete: false }),
    () => ({ trajectorySummaries: { [first]: { ...quiet, stepCount: -1 } } }),
    () => ({ trajectorySummaries: { [second]: {} } }),
    () => ({ trajectorySummaries: { [second]: { status: 'CASCADE_RUN_STATUS_RUNNING' } } }),
    () => ({ trajectorySummaries: { [second]: { ...quiet, waitingSteps: [{}] } } }),
  ]) {
    f.trajectories = trajectories
    assert.equal(await f.idle(), false)
  }
})

test('Desktop idle probe checks native activity outside the visible list and rereads after a change', async t => {
  const f = await fixture(t)
  assert.equal(await f.idle(), true)
  f.set(second, quiet.status, 1)
  assert.equal(await f.idle(), false)
  f.set(second, 'CASCADE_RUN_STATUS_RUNNING')
  assert.equal(await f.idle(), false)
  f.set(second, '')
  assert.equal(await f.idle(), false)
  f.set(second)
  assert.equal(await f.idle(), true)
  rmSync(f.file)
  assert.equal(await f.idle(), false)
  writeFileSync(f.file, 'invalid database')
  assert.equal(await f.idle(), false)
})

test('Desktop idle probe refuses a replaced or vanished host even with a cached display connection', async t => {
  const f = await fixture(t)
  assert.equal(await f.idle(), true)
  const initial = f.hub
  f.trajectories = () => {
    f.hub = { ...initial, pid: initial.pid + 1 }
    return { trajectorySummaries: { [first]: quiet } }
  }
  assert.equal(await f.idle(), false)
  f.hub = undefined
  assert.equal(await f.idle(), false)
})

test('Desktop idle probe accepts an explicitly empty healthy inventory', async t => {
  const f = await fixture(t)
  f.db.exec('DELETE FROM conversation_summaries')
  f.listing = () => ({ conversations: [] })
  f.trajectories = () => ({ trajectorySummaries: {} })
  assert.equal(await f.idle(), true)
})

test('Desktop idle probe does not publish, prompt or rehydrate to check native steps', async t => {
  const f = await fixture(t)
  const before = f.rows()
  f.otherCalls.length = 0
  f.trajectories = () => ({ trajectorySummaries: { [second]: { ...quiet, stepCount: 1 } } })
  const requests = []
  const step = { stepIndex: 0, status: 'DONE', type: 'GENERIC' }
  f.steps = req => {
    requests.push(req)
    return { steps: req.stepOffset ? [] : [step] }
  }
  assert.equal(await f.idle(), true)
  assert.ok(requests.length && requests.every(r => r.disableRehydration === true))
  for (const status of ['RUNNING', 'WAITING', 'UNKNOWN']) {
    step.status = status
    assert.equal(await f.idle(), false)
  }
  step.status = 'DONE'
  step.stepIndex = 1
  assert.equal(await f.idle(), false)
  f.steps = () => ({ steps: [] })
  assert.equal(await f.idle(), false)
  assert.deepEqual(f.otherCalls, [])
  assert.equal(f.rows(), before)
})

test('Desktop idle probe rejects an in-flight conversation start', async t => {
  const f = await fixture(t)
  const entered = Promise.withResolvers()
  const release = Promise.withResolvers()
  f.create = () => {
    entered.resolve()
    return release.promise
  }
  const start = f.node.peer.call('session.start', { prompt: 'test' })
  try {
    await entered.promise
    assert.equal(await f.idle(), false)
  } finally {
    release.resolve({ conversation: row(second) })
    await start
  }
})

test('Desktop idle probe rejects a regressed count and duplicate native rows', async t => {
  const f = await fixture(t)
  f.db.exec('UPDATE conversation_summaries SET step_count=2')
  f.trajectories = () => ({ trajectorySummaries: { [first.toUpperCase()]: { ...quiet, stepCount: 0 } } })
  assert.equal(await f.idle(), false)
  f.db.exec('UPDATE conversation_summaries SET step_count=0')
  assert.equal(await f.idle(), true)
  f.db.exec('INSERT INTO conversation_summaries SELECT * FROM conversation_summaries')
  assert.equal(await f.idle(), false)
})

test('Desktop idle probe compares both native inventories again after reading steps', async t => {
  const f = await fixture(t)
  const listing = f.listing, trajectories = f.trajectories
  f.steps = () => {
    f.listing = () => ({ conversations: [row(first), row(second, 'RUN_STATE_RUNNING')] })
    return { steps: [] }
  }
  assert.equal(await f.idle(), false)
  f.listing = listing
  f.steps = () => {
    f.trajectories = () => ({ trajectorySummaries: { [first]: { ...quiet, lastModifiedTime: '2026-12-01' } } })
    return { steps: [] }
  }
  assert.equal(await f.idle(), false)
  f.trajectories = trajectories
  f.steps = () => ({ steps: [] })
  assert.equal(await f.idle(), true)
})

test('Desktop drops in-flight HTTP reads on cancellation or an expired idle deadline', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-deadline-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const db = new DatabaseSync(join(dir, 'conversation_summaries.db'))
  db.exec(`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT,
    not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)`)
  db.close()
  const node = await startFakeNode(t)
  let block, opens = 0, closed = 0, emptyBody = false, emptyReplies = 0
  const server = createServer((req, res) => {
    req.resume()
    const method = req.url.split('/').pop()
    if (method === block) {
      opens++
      res.on('close', () => { closed++ })
      return
    }
    res.setHeader('Content-Type', 'application/json')
    if (emptyBody && method === 'GetCascadeTrajectorySteps') {
      emptyReplies++
      return res.end()
    }
    if (emptyBody && method === 'GetAllCascadeTrajectories') {
      return res.end(JSON.stringify({ trajectorySummaries: { [first]: { ...quiet, stepCount: 0 } } }))
    }
    res.end(JSON.stringify(method === 'ListConversations' ? { conversations: [] } : { trajectorySummaries: {} }))
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => { server.closeAllConnections(); server.close() })
  const hub = { pid: process.pid, dir, httpPort: server.address().port, csrfToken: 'fixture' }
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0, discover: async () => hub,
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await until('first empty list', () => Array.isArray(node.last('runtime.sessions')?.sessions))
  const controller = new AbortController()
  block = 'ListConversations'
  const checking = node.peer.call('runtime.check_idle', {}, { signal: controller.signal, cancel: true })
  await until('blocked HTTP request', () => opens === 1)
  controller.abort()
  await assert.rejects(checking)
  await until('cancelled HTTP request closed', () => closed === 1)
  block = 'GetAllCascadeTrajectories'
  const result = await node.peer.call('runtime.check_idle', {}, { timeoutMs: 4000 })
  assert.equal(result.idle, false)
  await until('timed out HTTP request closed', () => closed === 2)
  assert.equal(opens, 2)
  block = undefined
  emptyBody = true
  for (let round = 0; round < 2; round++) {
    assert.equal((await node.peer.call('runtime.check_idle', {})).idle, true)
  }
  assert.equal(emptyReplies, 2)
})

test('Desktop idle probe accepts bare empty step pages only with zero steps or after a complete scan', async t => {
  const f = await fixture(t)
  const done = { stepIndex: 0, type: 'GENERIC', status: 'DONE' }
  f.steps = () => ({})
  // This trajectory uses the database's explicit zero. The next uses the RPC's.
  assert.equal(await f.idle(), true)
  f.trajectories = () => ({ trajectorySummaries: { [second]: { ...quiet, stepCount: 0 } } })
  assert.equal(await f.idle(), true)
  f.trajectories = () => ({ trajectorySummaries: { [second]: quiet } })
  assert.equal(await f.idle(), false)

  const inventory = n => () => ({ trajectorySummaries: { [second]: { ...quiet, stepCount: n } } })
  f.trajectories = inventory(1)
  assert.equal(await f.idle(), false)
  const offsets = []
  f.steps = ({ stepOffset }) => {
    offsets.push(stepOffset)
    return stepOffset ? {} : { steps: [done] }
  }
  assert.equal(await f.idle(), true)
  assert.deepEqual(offsets, [0, 1])
  f.trajectories = () => ({ trajectorySummaries: { [second]: quiet } })
  assert.equal(await f.idle(), false)
  f.trajectories = inventory(2)
  assert.equal(await f.idle(), false)

  for (const invalid of [null, [], { steps: null }, { incomplete: true }, { nextPageToken: 'next' }, { other: [] }]) {
    f.trajectories = inventory(0)
    f.steps = () => invalid
    assert.equal(await f.idle(), false)
    f.trajectories = inventory(1)
    f.steps = ({ stepOffset }) => stepOffset ? invalid : { steps: [done] }
    assert.equal(await f.idle(), false)
  }
})
