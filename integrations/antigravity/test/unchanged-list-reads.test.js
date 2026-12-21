import assert from 'node:assert/strict'
import fs, { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'

// A session list reads nothing once its files stay unchanged: not the transcripts, agy's settings and cache indexes,
// Persona's markers in each conversation folder or the folder list. A changed file is read again on the next list.

const DONE = 'aaaaaaaa-1111-4111-8111-111111111111'
const FAILED = 'bbbbbbbb-2222-4222-8222-222222222222'
const UNKNOWN = 'cccccccc-3333-4333-8333-333333333333'
const EXTERNAL = 'dddddddd-4444-4444-8444-444444444444'
const ADDED = 'eeeeeeee-5555-4555-8555-555555555555'
const SETTLED_MS = 1100 // past the one-second window in which a rewrite can keep a file's times and size
const line = (step) => JSON.stringify(step) + '\n'

const FAKE_AGY = `#!/usr/bin/env node
import { writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const logFile = process.argv[process.argv.indexOf('--log-file') + 1]
const server = createServer(async (request, response) => {
  const chunks = []
  for await (const chunk of request) chunks.push(chunk)
  const params = chunks.length ? JSON.parse(Buffer.concat(chunks).toString() || '{}') : {}
  const method = request.url.split('/').at(-1)
  if (method === 'GetCascadeTrajectory') return response.end(JSON.stringify({ trajectory: { cascadeId: params.cascadeId, steps: [] } }))
  if (method === 'GetCascadeTrajectorySteps') return response.end(JSON.stringify({ steps: [] }))
  response.end('{}')
})
await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
writeFileSync(logFile, 'Language server listening on random port at ' + server.address().port + ' for HTTP\\n')
createInterface({ input: process.stdin }).on('line', (text) => {
  const request = JSON.parse(text)
  if (request.id !== undefined) process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: request.id, result: {} }) + '\\n')
})
`

function writeTranscript(agyDir, id, steps) {
  const logs = join(agyDir, 'brain', id, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  writeFileSync(file, steps.map(line).join(''))
  const old = new Date(Date.now() - 120_000)
  utimesSync(file, old, old)
  return file
}

function exchange(index, answer) {
  return [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-11-25T00:00:00.000Z', content: `question ${index}` },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-11-25T00:00:01.000Z', content: answer + ' ' + 'y'.repeat(20_000) },
  ]
}

// Counts every read of a file's content or of a folder under root, by path.
function countReads(t, root) {
  const reads = []
  let on = false
  const wrap = (target, name) => {
    const original = target[name]
    target[name] = function (path, ...args) {
      // The rename used to trigger a list opens its title marker write-only.
      // A read or read/write open still counts, including the very same path.
      const writeOnly = (name === 'openSync' || name === 'open') &&
        typeof args[0] === 'number' && (args[0] & fs.constants.O_WRONLY) !== 0
      if (on && !writeOnly && String(path).startsWith(root)) reads.push(`${name} ${String(path).slice(root.length)}`)
      return original.call(this, path, ...args)
    }
    t.after(() => { target[name] = original })
  }
  for (const name of ['readFileSync', 'openSync', 'readdirSync', 'createReadStream']) wrap(fs, name)
  for (const name of ['readFile', 'open', 'readdir']) wrap(fs.promises, name)
  syncBuiltinESMExports()
  t.after(() => syncBuiltinESMExports())
  return {
    start() { reads.length = 0; on = true },
    stop() { on = false; return [...reads] },
  }
}

async function setupList(t) {
  const home = mkdtempSync(join(tmpdir(), 'agy-unchanged-list-'))
  const agyDir = join(home, 'config')
  writeTranscript(agyDir, DONE, exchange(0, 'done'))
  writeTranscript(agyDir, FAILED, [...exchange(1, 'partial'),
    { step_index: 2, type: 'ERROR_MESSAGE', status: 'DONE', created_at: '2026-11-25T00:00:02.000Z', content: 'model unavailable' }])
  writeTranscript(agyDir, UNKNOWN, exchange(2, 'unknown'))
  writeTranscript(agyDir, EXTERNAL, exchange(3, 'external'))
  writeFileSync(join(agyDir, 'brain', DONE, '.persona-permission-mode'), 'acceptEdits')
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const row = db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
  row.run(DONE, 'CASCADE_RUN_STATUS_IDLE', 2, 'Done', '[]', '2026-11-25T00:00:01Z')
  row.run(FAILED, 'CASCADE_RUN_STATUS_IDLE', 3, 'Failed', '[]', '2026-11-25T00:00:02Z')
  // Leave UNKNOWN out of conversation_summaries so it stays `unknown` (no_summary), exercising both the
  // completion-marker check and the conversation_metadata.json title fallback without triggering quiet-unspecified done.
  row.run(EXTERNAL, 'CASCADE_RUN_STATUS_IDLE', 2, 'External', '[]', '2026-11-25T00:00:01Z')
  const cache = join(agyDir, 'cache')
  mkdirSync(cache, { recursive: true })
  const writeMetadata = (title) => writeFileSync(join(cache, 'conversation_metadata.json'), JSON.stringify({
    conversations: Object.fromEntries([DONE, FAILED, UNKNOWN, EXTERNAL].map((id) =>
      [id, { summary: { Title: id === UNKNOWN ? title : 'Cached', UpdatedAt: '2026-11-25T00:00:01Z' }, padding: 'z'.repeat(4096) }])),
  }))
  writeMetadata('Cached title')
  writeFileSync(join(cache, 'last_conversations.json'), JSON.stringify({ [home]: DONE }))
  const writeSettings = (agentMode) => writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({ agentMode, padding: 'p'.repeat(2048) }))
  writeSettings('default')
  const script = join(home, 'fake-agy.mjs')
  writeFileSync(script, FAKE_AGY)

  const reads = countReads(t, agyDir)
  const { createAgyRuntime } = await import('../lib/runtime.js')
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin: process.execPath, agyArgs: [script], socketPath: node.path, listDays: 3650, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    try { db.close() } catch {}
    rmSync(home, { recursive: true, force: true })
  })
  await delay(SETTLED_MS)
  runtime.start()
  await node.ready
  await until('first list', () => node.last('runtime.sessions')?.sessions.length === 4, 15_000)
  let renames = 0
  const list = async () => {
    const before = node.all('runtime.sessions').length
    const session = node.last('runtime.sessions').sessions.find((row) => row.session_id.endsWith(EXTERNAL))
    await node.peer.call('session.rename', { session_id: session.session_id, title: `External ${++renames}` })
    await until('list pushed', () => node.all('runtime.sessions').length > before, 15_000)
    return new Map(node.last('runtime.sessions').sessions.map((row) => [row.session_id.slice(-36), row]))
  }
  return { agyDir, reads, list, writeMetadata, writeSettings, summaryStats: () => ({ ...runtime.summaryDb().stats }) }
}

test('two lists of unchanged files read nothing from disk', { timeout: 60_000 }, async (t) => {
  const { reads, list, summaryStats } = await setupList(t)
  const primed = await list()
  assert.deepEqual([DONE, FAILED, UNKNOWN, EXTERNAL].map((id) => primed.get(id)?.status), ['done', 'idle', 'unknown', 'done'])
  assert.equal(primed.get(DONE).permission_mode, 'acceptEdits')
  assert.equal(primed.get(UNKNOWN).title, 'Cached title')

  const before = summaryStats()
  reads.start()
  const first = await list()
  const second = await list()
  assert.deepEqual(reads.stop(), [], 'an unchanged list reads no transcript, marker, settings, cache index or folder list')
  const after = summaryStats()
  assert.equal(after.opens - before.opens, 0, 'the summary database stays open')
  assert.equal(after.fullScans - before.fullScans, 0, 'and its rows are not scanned again')
  for (const rows of [first, second]) {
    assert.deepEqual([...rows.keys()].sort(), [...primed.keys()].sort())
    for (const [id, row] of rows) {
      assert.equal(row.status, primed.get(id).status)
      assert.equal(row.permission_mode, primed.get(id).permission_mode)
    }
  }
})

test('a changed file is read on the next list, once, and only it', { timeout: 60_000 }, async (t) => {
  const { agyDir, reads, list, writeMetadata, writeSettings } = await setupList(t)
  await list()

  writeSettings('plan')
  writeMetadata('Renamed in agy')
  writeFileSync(join(agyDir, 'brain', FAILED, '.persona-permission-mode'), 'bypassPermissions')
  writeTranscript(agyDir, ADDED, exchange(4, 'added'))
  await delay(SETTLED_MS)
  reads.start()
  const changed = await list()
  const read = reads.stop()
  assert.equal(changed.get(UNKNOWN).title, 'Renamed in agy')
  assert.equal(changed.get(EXTERNAL).permission_mode, 'plan', 'settings.json applies to sessions without a mode of their own')
  assert.equal(changed.get(FAILED).permission_mode, 'bypassPermissions')
  assert.equal(changed.get(DONE).permission_mode, 'acceptEdits')
  assert.ok(changed.has(ADDED), 'a new conversation folder is listed')
  const count = (suffix) => read.filter((entry) => entry.endsWith(suffix)).length
  assert.equal(count('/settings.json'), 1, 'settings.json is read once per change, not once per session')
  assert.equal(count('/cache/conversation_metadata.json'), 1)
  assert.equal(count(`/brain/${FAILED}/.persona-permission-mode`), 1)
  assert.equal(count('/brain'), 1)
  assert.equal(read.filter((entry) => entry.includes('/brain/') && !entry.includes(ADDED) && entry.endsWith('.jsonl')).length, 0,
    'unchanged transcripts are not read again')

  reads.start()
  await list()
  assert.deepEqual(reads.stop(), [], 'the files read for the change are reused by the next list')
})

test('a watched poll skips another conversation\'s summary change and reads its own', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-own-poll-'))
  const agyDir = join(home, 'config')
  const transcript = writeTranscript(agyDir, DONE, exchange(0, 'done'))
  writeTranscript(agyDir, EXTERNAL, exchange(1, 'other'))
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('PRAGMA journal_mode = WAL')
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const row = db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
  row.run(DONE, 'CASCADE_RUN_STATUS_IDLE', 2, 'Watched', '[]', '2026-11-25T00:00:01Z')
  row.run(EXTERNAL, 'CASCADE_RUN_STATUS_IDLE', 2, 'Other', '[]', '2026-11-25T00:00:01Z')
  const touch = (id) => db.prepare('UPDATE conversation_summaries SET step_count = step_count + 1, last_modified_time = ? WHERE conversation_id = ?')
    .run(new Date().toISOString(), id)
  const reads = countReads(t, transcript)
  const { readTranscript } = await import('../lib/map.js')
  const { createAgyRuntime } = await import('../lib/runtime.js')
  const runtime = createAgyRuntime({ home, agyDir, log: () => {}, socketPath: join(home, 'none.sock') })
  t.after(async () => {
    await runtime.stop().catch(() => {})
    try { db.close() } catch {}
    rmSync(home, { recursive: true, force: true })
  })
  // Push the watched transcript out of the full-transcript cache, so that a poll that does not skip reads it.
  const evict = () => {
    for (let index = 0; index < 140; index++) {
      const dir = join(home, `evict-${index}`)
      const logs = join(dir, '.system_generated', 'logs')
      mkdirSync(logs, { recursive: true })
      writeFileSync(join(logs, 'transcript_full.jsonl'), line({ step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', content: `evict ${index}` }))
      readTranscript(dir, true)
    }
  }
  const stats = runtime.appendPollStats

  runtime.pollAppend(DONE)
  runtime.pollAppend(DONE)
  assert.equal(stats.skips, 1, 'an unchanged watched conversation skips its poll')

  touch(EXTERNAL)
  evict()
  reads.start()
  runtime.pollAppend(DONE)
  assert.deepEqual(reads.stop(), [], 'another conversation\'s summary change does not reread this one')
  assert.equal(stats.skips, 2)

  touch(DONE)
  reads.start()
  runtime.pollAppend(DONE)
  assert.ok(reads.stop().length > 0, 'its own summary change reads it again')
  assert.equal(stats.skips, 2)
  runtime.pollAppend(DONE)
  assert.equal(stats.skips, 3)

  writeFileSync(join(agyDir, 'brain', DONE, '.persona-turn-completion'), 'idle:0')
  runtime.pollAppend(DONE)
  assert.equal(stats.skips, 3, 'a new completion marker is checked again')
})
