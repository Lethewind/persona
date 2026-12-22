import assert from 'node:assert/strict'
import fs, {
  appendFileSync,
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
  rmSync,
  statSync,
  utimesSync,
  writeFileSync,
  writeSync,
} from 'node:fs'
import fsPromises from 'node:fs/promises'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import {
  HUGE_TRANSCRIPT_READ_BYTES,
  hasCachedTranscript,
  protectActiveTranscript,
  readTranscriptAsync,
  releaseColdTranscriptCaches,
  toAgyId,
} from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { createSummaryStateStore } from '../lib/summary-db.js'

const policyFake = fileURLToPath(new URL('./fake-acp-policy.mjs', import.meta.url))
const line = (step) => JSON.stringify(step) + '\n'

const INTERACTIVE = 1
const PRINT = 2

const varint = (n) => {
  const out = []
  for (; n >= 0x80; n = Math.floor(n / 128)) out.push((n % 128) | 0x80)
  return [...out, n]
}
const bytesField = (field, bytes) => [...varint(field * 8 + 2), ...varint(bytes.length), ...bytes]
const varintField = (field, value) => [...varint(field * 8), ...varint(value)]
const utf8 = (s) => [...Buffer.from(s)]

function summaryBlob(mode) {
  const metadata = [
    ...bytesField(7, utf8('file:///work/project')),
    ...(mode === undefined ? [] : varintField(25, mode)),
  ]
  return Uint8Array.from([
    ...bytesField(1, utf8('Prompt')),
    ...varintField(2, 3),
    ...bytesField(17, metadata),
    ...varintField(22, 4),
  ])
}

function makeStep(index, content, extra = {}) {
  return {
    step_index: index,
    type: 'PLANNER_RESPONSE',
    source: 'MODEL',
    status: 'DONE',
    created_at: `2026-12-10T${String(Math.floor(index / 3600) % 24).padStart(2, '0')}:${String(Math.floor(index / 60) % 60).padStart(2, '0')}:${String(index % 60).padStart(2, '0')}Z`,
    content,
    ...extra,
  }
}

function writeBulkLines(file, count, makeLine) {
  const fd = openSync(file, 'w')
  try {
    let buf = ''
    for (let i = 0; i < count; i++) {
      buf += makeLine(i)
      if (buf.length >= 1 << 20) {
        writeSync(fd, buf)
        buf = ''
      }
    }
    if (buf) writeSync(fd, buf)
  } finally {
    closeSync(fd)
  }
}

function writeSummaryDB(agyDir, entries) {
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, raw_summary BLOB)')
    const stmt = db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?, ?)')
    for (const e of entries) {
      stmt.run(
        e.rawId,
        e.status ?? 'CASCADE_RUN_STATUS_IDLE',
        e.stepCount,
        e.title ?? 'Test Session',
        JSON.stringify(e.cwd ? [pathToFileURL(e.cwd).href] : []),
        e.modified ?? new Date().toISOString(),
        e.rawSummary ?? null,
      )
    }
  } finally {
    db.close()
  }
}

function installIoMeter(t, rootDir) {
  const stats = { opens: 0, reads: 0, readFiles: 0, syncReadFiles: 0, syncBytesRead: 0, bytesRead: 0 }
  const trackedFds = new Set()
  let insideReadFile = 0
  const isTarget = (p) => typeof p === 'string' && p.startsWith(rootDir) && /transcript(?:_full)?\.jsonl$/.test(p)

  const origOpenSync = fs.openSync
  const origCloseSync = fs.closeSync
  const origReadSync = fs.readSync
  const origReadFileSync = fs.readFileSync
  const origOpenAsync = fsPromises.open
  const origReadFileAsync = fsPromises.readFile

  fs.openSync = function (p, ...args) {
    const fd = origOpenSync.call(this, p, ...args)
    if (isTarget(p) && insideReadFile === 0) {
      stats.opens++
      trackedFds.add(fd)
    }
    return fd
  }
  fs.closeSync = function (fd, ...args) {
    trackedFds.delete(fd)
    return origCloseSync.call(this, fd, ...args)
  }
  fs.readSync = function (fd, ...args) {
    const n = origReadSync.call(this, fd, ...args)
    if (trackedFds.has(fd) && n > 0) {
      stats.reads++
      stats.bytesRead += n
      stats.syncBytesRead += n
    }
    return n
  }
  fs.readFileSync = function (p, ...args) {
    const hit = isTarget(p)
    if (hit) insideReadFile++
    try {
      const out = origReadFileSync.call(this, p, ...args)
      if (hit) {
        const len = Buffer.isBuffer(out) ? out.length : Buffer.byteLength(String(out))
        stats.readFiles++
        stats.syncReadFiles++
        stats.bytesRead += len
        stats.syncBytesRead += len
      }
      return out
    } finally {
      if (hit) insideReadFile--
    }
  }
  fsPromises.open = async function (p, ...args) {
    const fh = await origOpenAsync.call(this, p, ...args)
    if (isTarget(p)) {
      stats.opens++
      const origRead = fh.read.bind(fh)
      fh.read = async function (...rargs) {
        const res = await origRead(...rargs)
        if (res?.bytesRead > 0) {
          stats.reads++
          stats.bytesRead += res.bytesRead
        }
        return res
      }
    }
    return fh
  }
  fsPromises.readFile = async function (p, ...args) {
    const out = await origReadFileAsync.call(this, p, ...args)
    if (isTarget(p)) {
      stats.readFiles++
      stats.bytesRead += Buffer.isBuffer(out) ? out.length : Buffer.byteLength(String(out))
    }
    return out
  }
  syncBuiltinESMExports()
  t.after(() => {
    fs.openSync = origOpenSync
    fs.closeSync = origCloseSync
    fs.readSync = origReadSync
    fs.readFileSync = origReadFileSync
    fsPromises.open = origOpenAsync
    fsPromises.readFile = origReadFileAsync
    syncBuiltinESMExports()
  })
  const reset = () => {
    stats.opens = 0
    stats.reads = 0
    stats.readFiles = 0
    stats.syncReadFiles = 0
    stats.syncBytesRead = 0
    stats.bytesRead = 0
  }
  return { stats, reset }
}

function createHugeTranscript(agyDir, rawId, stepCount = 4200, padChar = 'x') {
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const pad = padChar.repeat(4200)
  writeBulkLines(file, stepCount, (i) =>
    i % 200 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nPrompt ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
      : line(makeStep(i, `Reply ${i} ${pad}`)),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  return file
}

test('listedIncStates stays O(delta) across Task: outputs, real background tasks, subagents, and releases unwatched >16 MiB cache', { timeout: 60_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-inc-bg-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const idA = '10101010-1010-4010-8010-000000000001'
  const idB = '10101010-1010-4010-8010-000000000002'
  const subId = '10101010-1010-4010-8010-000000000099'

  const fileA = createHugeTranscript(agyDir, idA, 4200, 'a')
  const fileB = createHugeTranscript(agyDir, idB, 4200, 'b')
  assert.ok(statSync(fileA).size > HUGE_TRANSCRIPT_READ_BYTES)
  assert.ok(statSync(fileB).size > HUGE_TRANSCRIPT_READ_BYTES)

  const nowIso = () => new Date().toISOString()
  writeSummaryDB(agyDir, [
    { rawId: idA, stepCount: 4200, title: 'Session A', cwd: home, modified: nowIso() },
    { rawId: idB, stepCount: 4200, title: 'Session B', cwd: home, modified: nowIso() },
  ])

  const meter = installIoMeter(t, agyDir)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: join(home, 'missing-agy'),
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  // Initial list seeds listedIncStates for both huge sessions and releases unwatched >16 MiB transcriptCache entries.
  await until('initial sessions pushed', () => {
    const s = node.last('runtime.sessions')?.sessions
    return s?.some((r) => r.session_id === `agy-${idA}`) && s?.some((r) => r.session_id === `agy-${idB}`)
  }, 15_000)
  assert.equal(runtime._debugStats().listedIncCount, 2)
  assert.equal(hasCachedTranscript(fileA), false, 'unwatched >16 MiB session A must release transcriptCache after seeding listedIncStates')
  assert.equal(hasCachedTranscript(fileB), false, 'unwatched >16 MiB session B must release transcriptCache after seeding listedIncStates')

  let renameSeq = 0
  const triggerList = async (check) => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: `agy-${idB}`, title: `Session B #${++renameSeq}` })
    return until('sessions refreshed', () => {
      const msgs = node.all('runtime.sessions')
      if (msgs.length <= before) return null
      const rows = msgs.at(-1).sessions
      return check(rows) ? rows : null
    }, 10_000)
  }

  // Round 1: plain GENERIC tool output containing "Task:" must NOT evict listedIncStates or trigger full reads.
  meter.reset()
  appendFileSync(fileA,
    line(makeStep(4200, '', { type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'view_file', args: { Path: '/tmp/notes.md' } }] })) +
    line({ step_index: 4201, type: 'GENERIC', status: 'DONE', created_at: nowIso(), content: 'Task: verify O(delta) listing without resetting bgSteps' }) +
    line(makeStep(4202, 'Checked notes after Task: line')),
  )
  appendFileSync(fileB,
    line({ step_index: 4200, type: 'GENERIC', status: 'DONE', created_at: nowIso(), content: 'Task: another harmless generic output' }) +
    line(makeStep(4201, 'Session B round 1 done')),
  )
  writeSummaryDB(agyDir, [
    { rawId: idA, stepCount: 4203, title: 'Session A', cwd: home, modified: nowIso() },
    { rawId: idB, stepCount: 4202, title: 'Session B', cwd: home, modified: nowIso() },
  ])
  let rows = await triggerList((rs) =>
    rs.find((r) => r.session_id === `agy-${idA}`)?.last_text?.includes('Checked notes') &&
    rs.find((r) => r.session_id === `agy-${idB}`)?.last_text?.includes('Session B round 1 done'),
  )
  assert.equal(meter.stats.readFiles, 0, 'round 1 must do 0 full readFile calls')
  assert.ok(meter.stats.bytesRead < 256 * 1024, `round 1 must read O(delta), got ${meter.stats.bytesRead} bytes`)
  assert.equal(runtime._debugStats().listedIncCount, 2)

  // Round 2: real run_command background task start + invoke_subagent must fold incrementally in O(delta).
  meter.reset()
  const tStart = nowIso()
  appendFileSync(fileA,
    line(makeStep(4203, '', {
      type: 'PLANNER_RESPONSE',
      created_at: tStart,
      tool_calls: [{ name: 'run_command', args: { CommandLine: 'npm run watch-tests' } }],
    })) +
    line({
      step_index: 4204,
      type: 'GENERIC',
      status: 'RUNNING',
      created_at: tStart,
      content: `Created At: ${tStart}\nTool is running as a background task with task id: ${idA}/task-1\nTask Description: watch tests`,
    }) +
    line(makeStep(4205, '', {
      type: 'PLANNER_RESPONSE',
      created_at: tStart,
      tool_calls: [{ name: 'invoke_subagent', args: { Role: 'Code Reviewer', TypeName: 'research' } }],
    })) +
    line({
      step_index: 4206,
      type: 'GENERIC',
      status: 'RUNNING',
      created_at: tStart,
      content: `Created At: ${tStart}\nTool is running as a background task with task id: ${idA}/task-2\nTask Description: agent ${subId}`,
    }),
  )
  writeSummaryDB(agyDir, [
    { rawId: idA, stepCount: 4207, title: 'Session A', cwd: home, modified: nowIso() },
    { rawId: idB, stepCount: 4202, title: 'Session B', cwd: home, modified: nowIso() },
  ])
  rows = await triggerList((rs) => {
    const a = rs.find((r) => r.session_id === `agy-${idA}`)
    return a?.agy_pane_background?.length === 2
  })
  const rowA2 = rows.find((r) => r.session_id === `agy-${idA}`)
  assert.ok(rowA2.agy_pane_background.some((b) => b.id === `${idA}/task-1` && b.command === 'npm run watch-tests'))
  assert.ok(rowA2.agy_pane_background.some((b) => b.id === `${idA}/task-2` && b.kind === 'agent'))
  assert.equal(meter.stats.readFiles, 0, 'round 2 real bg/subagent must NOT fall back to full readFile')
  assert.ok(meter.stats.bytesRead < 256 * 1024, `round 2 must read O(delta), got ${meter.stats.bytesRead} bytes`)
  assert.equal(runtime._debugStats().listedIncCount, 2)

  // Round 3: SYSTEM_MESSAGE completion of both background tasks + final reply stays O(delta).
  meter.reset()
  const tEnd = new Date(Date.now() + 100).toISOString()
  appendFileSync(fileA,
    line({
      step_index: 4207,
      type: 'SYSTEM_MESSAGE',
      created_at: tEnd,
      content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${tEnd} sender=${idA}/task-1 priority=MESSAGE_PRIORITY_HIGH content=Task id "${idA}/task-1" finished with result: ok\n</SYSTEM_MESSAGE>`,
    }) +
    line({
      step_index: 4208,
      type: 'SYSTEM_MESSAGE',
      created_at: tEnd,
      content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${tEnd} sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent ${subId} has gone idle. This was the subagent's most recent response: LGTM\n</SYSTEM_MESSAGE>`,
    }) +
    line(makeStep(4209, 'All background tasks finished cleanly', { created_at: tEnd })),
  )
  writeSummaryDB(agyDir, [
    { rawId: idA, stepCount: 4210, title: 'Session A', cwd: home, modified: tEnd },
    { rawId: idB, stepCount: 4202, title: 'Session B', cwd: home, modified: nowIso() },
  ])
  rows = await triggerList((rs) => {
    const a = rs.find((r) => r.session_id === `agy-${idA}`)
    return a?.last_text?.includes('All background tasks finished cleanly') && !a?.agy_pane_background?.length
  })
  const rowA3 = rows.find((r) => r.session_id === `agy-${idA}`)
  assert.equal(rowA3.status, 'done')
  assert.equal(meter.stats.readFiles, 0, 'round 3 SYSTEM_MESSAGE must NOT fall back to full readFile')
  assert.ok(meter.stats.bytesRead < 256 * 1024, `round 3 must read O(delta), got ${meter.stats.bytesRead} bytes`)
  assert.equal(runtime._debugStats().listedIncCount, 2)
})

test('settledTurns reclaims once native summary catches up, and live.listedExportCache reads O(delta) during a live turn', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-settled-live-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(record, '')

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [policyFake, '--record', record, 'acp'],
    personadBin: '/missing',
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    exportPollMs: 60_000,
    coldStartGateMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd: home })
  const sid = started.session.session_id
  const rawId = toAgyId(sid)
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  writeBulkLines(file, 40, (i) =>
    i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nSeed ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
      : line(makeStep(i, `Seed reply ${i}`)),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  // utimes updates ctime; advance past the racy-stat window deterministically without sleeping.
  const realNow = Date.now
  t.mock.method(Date, 'now', () => realNow() + 5_000)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 40, title: 'Settled Test', cwd: home }])

  // Start a held live turn to verify live.listedExportCache does 0 reads on unchanged version and O(delta) on append.
  const meter = installIoMeter(t, agyDir)
  await node.peer.call('session.send', { session_id: sid, text: 'hold this turn' })
  await until('prompt reached fake acp', () =>
    readFileSync(record, 'utf8').includes('"method":"session/prompt"'), 10_000,
  )

  let renameSeq = 0
  const listOnce = async () => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: sid, title: `Settled Test #${++renameSeq}` })
    return until('sessions list delivered', () => {
      const msgs = node.all('runtime.sessions')
      return msgs.length > before ? msgs.at(-1).sessions : null
    }, 10_000)
  }

  // First list seeds live.listedExportCache.
  await listOnce()
  // Second list with unchanged file must do ZERO disk reads.
  meter.reset()
  await listOnce()
  assert.equal(meter.stats.bytesRead, 0, 'live.listedExportCache hit must do 0 disk reads when version.key unchanged')
  assert.equal(meter.stats.readFiles, 0)

  // Appending to transcript_full.jsonl during the live turn must read only the delta (0 full readFiles).
  meter.reset()
  const bgAt = new Date(Date.now() + 50).toISOString()
  appendFileSync(file,
    line(makeStep(40, '', { type: 'PLANNER_RESPONSE', created_at: bgAt, tool_calls: [{ name: 'run_command', args: { CommandLine: 'echo live-bg' } }] })) +
    line({ step_index: 41, type: 'GENERIC', status: 'RUNNING', created_at: bgAt, content: `Created At: ${bgAt}\nTool is running as a background task with task id: ${rawId}/task-1` }),
  )
  const liveRows = await listOnce()
  const liveRow = liveRows.find((r) => r.session_id === sid)
  assert.ok(liveRow?.background?.some((b) => b.id === `${rawId}/task-1`), 'live delta must fold new bg task')
  assert.equal(meter.stats.readFiles, 0, 'live turn export growth must use delta read, not full readFile')

  // Interrupt held turn, then use a clean session to test settledTurns reclamation once native summary catches up.
  await node.peer.call('session.interrupt', { session_id: sid })
  await until('held turn retired', () => runtime.idle(), 10_000)

  const started2 = await node.peer.call('session.start', { cwd: home })
  const sid2 = started2.session.session_id
  const rawId2 = toAgyId(sid2)
  const logs2 = join(agyDir, 'brain', rawId2, '.system_generated', 'logs')
  mkdirSync(logs2, { recursive: true })
  const file2 = join(logs2, 'transcript_full.jsonl')
  writeBulkLines(file2, 4, (i) =>
    i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nInit ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
      : line(makeStep(i, `Init reply ${i}`)),
  )
  utimesSync(file2, past, past)
  writeSummaryDB(agyDir, [
    { rawId, stepCount: 42, title: 'Live Test', cwd: home },
    { rawId: rawId2, stepCount: 4, title: 'Settled Test 2', cwd: home },
  ])

  await node.peer.call('session.send', { session_id: sid2, text: 'quick done turn' })
  await until('quick turn settled', () => runtime.idle(), 10_000)
  assert.ok(runtime._debugStats().settledTurnCount >= 1, 'settledTurns should hold the just-finished turn while native summary lags')

  // Export the turn's input + reply to transcript_full.jsonl while summary is still behind (stepCount 4).
  appendFileSync(file2,
    line(makeStep(4, '<USER_REQUEST>\nquick done turn\n</USER_REQUEST>', { type: 'USER_INPUT', source: 'USER_EXPLICIT' })) +
    line(makeStep(5, 'ok')),
  )
  await listOnce()
  assert.ok(runtime._debugStats().settledTurnCount >= 1, 'settledTurns must remain while native summary is still behind')

  // Advance native summary past step 5 (and past sid's cancelled turn) -> listSessions must reclaim settledTurns.
  const settledBefore = runtime._debugStats().settledTurnCount
  writeSummaryDB(agyDir, [
    { rawId, stepCount: 42, title: 'Live Test', cwd: home },
    { rawId: rawId2, status: 'CASCADE_RUN_STATUS_IDLE', stepCount: 6, title: 'Settled Test 2', cwd: home },
  ])
  await listOnce()
  assert.equal(runtime._debugStats().settledTurnCount, settledBefore - 1, 'settledTurns must be reclaimed once native summary catches up')
  // Next list seeds listedIncStates for rawId2 now that its settledTurn is reclaimed.
  await listOnce()
  assert.ok(runtime._debugStats().listedIncCount >= 1, 'listedIncStates must be eligible after settledTurns reclamation')
})

test('foreground session.items and session.cursor do not block behind a held background >16 MiB read slot', { timeout: 45_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-fg-bg-iso-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const idBg = '20202020-2020-4020-8020-000000000001'
  const idFg = '20202020-2020-4020-8020-000000000002'

  const fileBg = createHugeTranscript(agyDir, idBg, 4200, 'g')
  const fileFg = createHugeTranscript(agyDir, idFg, 4200, 'f')
  assert.ok(statSync(fileBg).size > HUGE_TRANSCRIPT_READ_BYTES)
  assert.ok(statSync(fileFg).size > HUGE_TRANSCRIPT_READ_BYTES)

  writeSummaryDB(agyDir, [
    { rawId: idBg, stepCount: 4200, title: 'BG Huge', cwd: home },
    { rawId: idFg, stepCount: 4200, title: 'FG Huge', cwd: home },
  ])

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: join(home, 'missing-agy'),
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    maxSessions: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const bgEntered = Promise.withResolvers()
  const bgRelease = Promise.withResolvers()
  let bgFinished = false
  const origReadFile = fsPromises.readFile
  fsPromises.readFile = async function (p, opts, ...rest) {
    if (p === fileBg) {
      bgEntered.resolve()
      const sig = opts && typeof opts === 'object' ? opts.signal : undefined
      await new Promise((resolve, reject) => {
        if (sig?.aborted) return reject(sig.reason ?? Object.assign(new Error('aborted'), { name: 'AbortError' }))
        const onAbort = () => reject(sig.reason ?? Object.assign(new Error('aborted'), { name: 'AbortError' }))
        sig?.addEventListener('abort', onAbort, { once: true })
        bgRelease.promise.then(() => { sig?.removeEventListener('abort', onAbort); resolve() })
      })
    }
    return origReadFile.call(this, p, opts, ...rest)
  }
  syncBuiltinESMExports()
  t.after(() => {
    bgRelease.resolve()
    fsPromises.readFile = origReadFile
    syncBuiltinESMExports()
  })

  // Hold the background (prio=0) huge read slot open on idBg.
  const bgRead = readTranscriptAsync(join(agyDir, 'brain', idBg), true, { priority: 'low' }).finally(() => {
    bgFinished = true
  })

  try {
    await bgEntered.promise

    // While background huge slot is HELD indefinitely, foreground items({ limit: 20 }) and cursor() on idFg MUST complete!
    const fgItems = await node.peer.call('session.items', {
      session_id: `agy-${idFg}`,
      limit: 20,
      lazy_images: true,
    })
    assert.equal(bgFinished, false, 'foreground session.items must complete while background huge read is still held')
    assert.equal(fgItems.items.length, 20)
    assert.equal(fgItems.to_seq, 4200)

    const fgWatch = await node.peer.call('session.watch', { session_id: `agy-${idFg}` })
    assert.equal(bgFinished, false, 'foreground session.watch (cursor) must complete while background huge read is still held')
    assert.equal(fgWatch.ok, true)
  } finally {
    bgRelease.resolve()
  }
  const bgOut = await bgRead
  assert.equal(bgOut.steps.length, 4200)
})

test('workerSessionBusy on an evicted >16 MiB active transcript does 0 sync readFileSync calls and retires cleanly after async refresh', { timeout: 45_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-reap-nosync-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(record, '')

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [policyFake, '--record', record, 'acp'],
    personadBin: '/missing',
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    coldStartGateMs: 0,
    sharedAcpIdleMs: 600_000,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd: home })
  const sid = started.session.session_id
  const rawId = toAgyId(sid)
  const file = createHugeTranscript(agyDir, rawId, 4200, 'r')
  assert.ok(statSync(file).size > HUGE_TRANSCRIPT_READ_BYTES)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 4200, title: 'Huge Loaded Worker', cwd: home }])

  // Ensure the >16 MiB transcript is NOT cached in transcriptCache.
  releaseColdTranscriptCaches(join(agyDir, 'brain', rawId), 0)
  assert.equal(hasCachedTranscript(file), false)

  const meter = installIoMeter(t, agyDir)
  // Trigger binary_update -> reapAssistants() -> acpProtected() -> workerSessionBusy() on the loaded session!
  await node.peer.call('runtime.binary_update', { path: process.execPath })
  assert.equal(meter.stats.syncReadFiles, 0, 'workerSessionBusy must NEVER call readFileSync on uncached >16 MiB transcript')
  assert.equal(meter.stats.syncBytesRead, 0, 'workerSessionBusy must do 0 sync bytes read on uncached >16 MiB transcript')

  // Wait for the deduplicated async refresh to populate workerBgCache, then re-trigger reapAssistants().
  await until('async workerBgRefresh populated without sync reads', () => meter.stats.readFiles >= 1 || meter.stats.opens >= 1, 15_000)
  assert.equal(meter.stats.syncReadFiles, 0)
  assert.equal(meter.stats.syncBytesRead, 0)

  // Now reap again: workerBgCache hits with 0 reads of any kind and retires the stale binary worker!
  await until('stale worker retired after async refresh', async () => {
    await node.peer.call('runtime.binary_update', { path: process.execPath })
    return runtime._debugStats().sharedResidentCount === 0
  }, 15_000)
  assert.equal(meter.stats.syncReadFiles, 0)
  assert.equal(meter.stats.syncBytesRead, 0)
})

test('summaryDb.invalidate(rawId) preserves unrelated cached modes and listSessions skips raw_summary lookups for dormant >listDays rows', { timeout: 30_000 }, async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-summary-db-iso-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // Part A: single-session invalidate(rawId) vs global invalidate().
  {
    const dbPath = join(dir, 'single-invalidate.db')
    const stamp = '2026-12-01T00:00:00Z'
    const conn = new DatabaseSync(dbPath)
    conn.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, raw_summary BLOB)')
    const put = conn.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 1, ?, ?, ?, ?)')
    put.run('s1', 'CASCADE_RUN_STATUS_IDLE', '', '[]', stamp, summaryBlob(PRINT))
    put.run('s2', 'CASCADE_RUN_STATUS_IDLE', '', '[]', stamp, summaryBlob(INTERACTIVE))
    put.run('s3', 'CASCADE_RUN_STATUS_IDLE', '', '[]', stamp, summaryBlob(INTERACTIVE))

    const store = createSummaryStateStore(dbPath)
    t.after(() => { store.close(); conn.close() })
    assert.deepEqual(['s1', 's2', 's3'].map((id) => store.printMode(id, stamp)), [true, false, false])
    assert.equal(store.stats.modeReads, 3)

    // Mutate s1 with identical timestamp and invalidate ONLY s1.
    conn.prepare('UPDATE conversation_summaries SET raw_summary = ? WHERE conversation_id = ?').run(summaryBlob(INTERACTIVE), 's1')
    store.invalidate('s1')
    assert.deepEqual(['s1', 's2', 's3'].map((id) => store.printMode(id, stamp)), [false, false, false])
    assert.equal(store.stats.modeReads, 4, 'invalidate(rawId) must re-read only rawId and keep unrelated modes cached')

    // Global invalidate() still clears all cached modes.
    store.invalidate()
    assert.deepEqual(['s1', 's2', 's3'].map((id) => store.printMode(id, stamp)), [false, false, false])
    assert.equal(store.stats.modeReads, 7)
  }

  // Part B: listSessions skips printMode/raw_summary BLOB lookups on dormant rows older than listDays,
  // while still recording each dormant session's workspace cwd in sessionCwds.
  {
    const home = join(dir, 'home')
    const agyDir = join(home, 'agy')
    const oldWorkspace = join(dir, 'old-dormant-workspace')
    const record = join(dir, 'dormant-requests.jsonl')
    mkdirSync(agyDir, { recursive: true })
    mkdirSync(oldWorkspace, { recursive: true })
    writeFileSync(record, '')
    const recentInteractive = '30303030-3030-4030-8030-000000000001'
    const recentPrint = '30303030-3030-4030-8030-000000000002'
    const oldIds = Array.from({ length: 10 }, (_, i) => `30303030-3030-4030-8030-0000000001${String(i).padStart(2, '0')}`)

    const nowMs = Date.now()
    const recentIso = new Date(nowMs - 60_000).toISOString()
    const oldMs = nowMs - 30 * 24 * 60 * 60 * 1000
    const oldIso = new Date(oldMs).toISOString()

    const writeSmall = (id, mtimeMs) => {
      const logs = join(agyDir, 'brain', id, '.system_generated', 'logs')
      mkdirSync(logs, { recursive: true })
      const f = join(logs, 'transcript_full.jsonl')
      writeFileSync(f, line(makeStep(0, 'hello')))
      const d = new Date(mtimeMs)
      utimesSync(f, d, d)
    }
    writeSmall(recentInteractive, nowMs - 60_000)
    writeSmall(recentPrint, nowMs - 60_000)
    for (const id of oldIds) writeSmall(id, oldMs)

    writeSummaryDB(agyDir, [
      { rawId: recentInteractive, stepCount: 1, title: '', cwd: home, modified: recentIso, rawSummary: summaryBlob(INTERACTIVE) },
      { rawId: recentPrint, stepCount: 1, title: '', cwd: home, modified: recentIso, rawSummary: summaryBlob(PRINT) },
      ...oldIds.map((rawId, idx) => ({
        rawId, stepCount: 1, title: '', cwd: idx === 0 ? oldWorkspace : home, modified: oldIso, rawSummary: summaryBlob(INTERACTIVE),
      })),
    ])

    const node = await startFakeNode(t)
    const runtime = createAgyRuntime({
      agyBin: process.execPath,
      agyArgs: [policyFake, '--record', record, 'acp'],
      personadBin: '/missing',
      agyDir,
      home,
      socketPath: node.path,
      refreshMs: 0,
      coldStartGateMs: 0,
      listDays: 14,
      log: () => {},
    })
    t.after(() => runtime.stop())
    runtime.start()
    await node.ready

    const rows = await until('listed recent sessions', () => {
      const s = node.last('runtime.sessions')?.sessions
      return s?.some((r) => r.session_id === `agy-${recentInteractive}`) ? s : null
    }, 10_000)
    assert.ok(!rows.some((r) => r.session_id === `agy-${recentPrint}`), 'recent print-mode session must still be excluded')
    assert.ok(!rows.some((r) => oldIds.includes(toAgyId(r.session_id))), 'dormant >listDays sessions must be excluded')
    assert.equal(runtime.summaryDb().stats.modeReads, 2,
      `expected only the 2 recent sessions to read raw_summary mode, got ${runtime.summaryDb().stats.modeReads}`)

    // Resuming/configuring the dormant >listDays session must still use its recorded workspace cwd, not home.
    await node.peer.call('session.modes', { session_id: `agy-${oldIds[0]}`, permission_mode: 'plan' })
    const reqs = readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map((l) => JSON.parse(l))
    const resumeReq = reqs.find((r) => (r.method === 'session/resume' || r.method === 'session/load') && r.params?.sessionId === oldIds[0])
    assert.equal(resumeReq?.params?.cwd, oldWorkspace,
      `dormant >listDays session must retain recorded workspace cwd (${oldWorkspace}), got ${resumeReq?.params?.cwd}`)
  }
})

test('startLive preserves matching rollingTails so immediate live session.items serves via liveTailPage with 0 disk reads', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-carry-tail-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(record, '')

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [policyFake, '--record', record, 'acp'],
    personadBin: '/missing',
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    exportPollMs: 60_000,
    coldStartGateMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd: home })
  const sid = started.session.session_id
  const rawId = toAgyId(sid)
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  writeBulkLines(file, 400, (i) =>
    i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nTurn ${i / 2}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
      : line(makeStep(i, `Answer ${Math.floor(i / 2)}`)),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  // utimes also advances ctime. Seed a settled tail so the concurrent session-list
  // refresh does not have to revalidate the prefix during the measured live read.
  const realNow = Date.now
  t.mock.method(Date, 'now', () => realNow() + 5_000)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 400, title: 'Carry Tail', cwd: home }])

  // Seed rollingTails (with endState) via an initial items read before starting a live turn.
  const pre = await node.peer.call('session.items', { session_id: sid, limit: 20, lazy_images: true })
  assert.equal(pre.to_seq, 400)
  assert.equal(runtime._debugStats().rollingTailCount, 1)

  // Start a held live turn: startLive() must preserve the matching rollingTail into a live tail entry immediately.
  await node.peer.call('session.send', { session_id: sid, text: 'hold carried tail check', client_msg_id: 'c-live-1' })
  await until('prompt reached fake acp', () =>
    readFileSync(record, 'utf8').includes('"method":"session/prompt"'), 10_000,
  )
  assert.equal(runtime._debugStats().rollingTailCount, 1, 'startLive must preserve matching rollingTail immediately')

  // Immediately query session.items({ limit: 20 }) while live: must serve from carried liveTailPage with 0 disk I/O!
  const meter = installIoMeter(t, agyDir)
  const livePage = await node.peer.call('session.items', { session_id: sid, limit: 20, lazy_images: true })
  assert.equal(meter.stats.opens, 0, 'carried liveTailPage must do 0 file opens')
  assert.equal(meter.stats.readFiles, 0, 'carried liveTailPage must do 0 readFile calls')
  assert.equal(meter.stats.bytesRead, 0, 'carried liveTailPage must read 0 bytes from disk')
  assert.equal(livePage.committed_to_seq, 400)
  assert.equal(livePage.to_seq, 401)
  const liveUser = livePage.items.find((it) => it.seq === 401 && it.role === 'user')
  assert.equal(liveUser?.text, 'hold carried tail check')
  assert.equal(liveUser?.client_msg_id, 'c-live-1')
  assert.ok(livePage.items.some((it) => it.kind === 'turn_duration' && it.seq === 400),
    'previous turn duration must still be emitted via carried endState')

  await node.peer.call('session.interrupt', { session_id: sid })
  await until('turn interrupted', () => runtime.idle(), 10_000)
})

test('live.listedExportCache aligns windowBaseBg/Meta when cached transcript has a trailing uncommitted step', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-live-uncommitted-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(record, '')

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [policyFake, '--record', record, 'acp'],
    personadBin: '/missing',
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    exportPollMs: 60_000,
    coldStartGateMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd: home })
  const sid = started.session.session_id
  const rawId = toAgyId(sid)
  const subId = '40404040-4040-4040-8040-000000000099'
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const t0 = new Date().toISOString()

  // Step 39 (the final base step) is a PLANNER_RESPONSE invoking a subagent targeted at step 40.
  // If windowBaseBg is misaligned on step 39 after an uncommitted trailing step, step 39 gets folded
  // twice, causing a fake planner-slot collision on step 40 and losing kind='agent'.
  writeBulkLines(file, 40, (i) => {
    if (i === 39) {
      return line(makeStep(39, '', {
        type: 'PLANNER_RESPONSE',
        created_at: t0,
        tool_calls: [{ name: 'invoke_subagent', args: { Role: 'Worker', TypeName: 'research' } }],
      }))
    }
    return i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nSeed ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
      : line(makeStep(i, `Seed reply ${i}`))
  })
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  const realNow = Date.now
  t.mock.method(Date, 'now', () => realNow() + 5_000)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 40, title: 'Uncommitted Alignment', cwd: home }])

  await node.peer.call('session.send', { session_id: sid, text: 'hold uncommitted test' })
  await until('prompt reached fake acp', () =>
    readFileSync(record, 'utf8').includes('"method":"session/prompt"'), 10_000,
  )

  let renameSeq = 0
  const listOnce = async () => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: sid, title: `Align #${++renameSeq}` })
    return until('sessions list delivered', () => {
      const msgs = node.all('runtime.sessions')
      return msgs.length > before ? msgs.at(-1).sessions : null
    }, 10_000)
  }

  // Seed live.listedExportCache (baseStepCount = 40).
  await listOnce()

  // Append committed step 40 (GENERIC subagent start) + uncommitted trailing step 41 (NO trailing newline!).
  const t1 = new Date(Date.now() + 50).toISOString()
  appendFileSync(file,
    line({
      step_index: 40,
      type: 'GENERIC',
      status: 'RUNNING',
      created_at: t1,
      content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-1\nTask Description: agent ${subId}`,
    }) +
    JSON.stringify(makeStep(41, 'partial trailing step without newline', { created_at: t1 })),
  )
  // Populate transcriptCache so readListedTranscript enters the hasCachedTranscript && aligned branch.
  await readTranscriptAsync(brainDir, true)
  assert.equal(hasCachedTranscript(file), true)
  let rows = await listOnce()
  let row = rows.find((r) => r.session_id === sid)
  assert.equal(row?.background?.find((b) => b.id === `${rawId}/task-1`)?.kind, 'agent')

  // Evict transcriptCache via LRU pressure (129 active-tier entries), then finish step 41 with newline + step 42
  // so the next list takes the readTranscriptDeltaAsync path.
  const evictDirs = []
  for (let i = 0; i < 129 && hasCachedTranscript(file); i++) {
    const d = join(home, 'evict', `b-${i}`)
    const l = join(d, '.system_generated', 'logs')
    mkdirSync(l, { recursive: true })
    writeFileSync(join(l, 'transcript_full.jsonl'), line(makeStep(0, `e${i}`)))
    const rel = protectActiveTranscript(d)
    await readTranscriptAsync(d, true)
    evictDirs.push({ d, rel })
  }
  for (const { d, rel } of evictDirs) {
    rel()
    releaseColdTranscriptCaches(d, 0)
  }
  assert.equal(hasCachedTranscript(file), false)
  const meter = installIoMeter(t, agyDir)
  appendFileSync(file, '\n' + line(makeStep(42, 'step after newline', { created_at: t1 })))

  rows = await listOnce()
  row = rows.find((r) => r.session_id === sid)
  assert.equal(meter.stats.readFiles, 0, 'delta read after cache eviction must not fall back to full readFile')
  assert.equal(row?.background?.find((b) => b.id === `${rawId}/task-1`)?.kind, 'agent',
    'step 39 must not be double-folded into a fake planner collision on step 40')

  await node.peer.call('session.interrupt', { session_id: sid })
  await until('turn interrupted', () => runtime.idle(), 10_000)
})

test('workerSessionBusy populates workerBgCache when diskProjection is null and recomputes expired timer in O(bgSteps)', { timeout: 45_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-reap-nullproj-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const record = join(home, 'requests.jsonl')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(record, '')

  // The shared wait helper also uses Date.now for its deadlines.
  const now = Date.now
  let offset = 0
  t.mock.method(Date, 'now', () => now() + offset)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [policyFake, '--record', record, 'acp'],
    personadBin: '/missing',
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    exportPollMs: 60_000, // An export poll can independently read the transcript and warm the cache.
    coldStartGateMs: 0,
    sharedAcpIdleMs: 600_000,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd: home })
  const sid = started.session.session_id
  const rawId = toAgyId(sid)
  const brainDir = join(agyDir, 'brain', rawId)
  const file = createHugeTranscript(agyDir, rawId, 4198, 'w')
  const timerStartIso = new Date(Date.now()).toISOString()
  // Append a one-shot 10s schedule timer (deadline + 60s grace = start + 70_000).
  appendFileSync(file,
    line(makeStep(4198, '', {
      type: 'PLANNER_RESPONSE',
      created_at: timerStartIso,
      tool_calls: [{ name: 'schedule', args: { DurationSeconds: 10, Prompt: 'ping' } }],
    })) +
    line({
      step_index: 4199,
      type: 'GENERIC',
      status: 'RUNNING',
      created_at: timerStartIso,
      content: `Created At: ${timerStartIso}\nTool is running as a background task with task id: ${rawId}/task-1\nTask Description: Timer: 10s`,
    }),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  assert.ok(statSync(file).size > HUGE_TRANSCRIPT_READ_BYTES)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 4200, title: 'Null Proj Timer', cwd: home, modified: timerStartIso }])

  // Complete a quick turn without exporting to disk so unexportedTurns is active -> diskProjection(rawId, pid) === null!
  await node.peer.call('session.send', { session_id: sid, text: 'quick unexported turn' })
  await until('quick turn settled', () => runtime.idle(), 10_000)

  // Let the session list publish the turn before measuring worker-only reads.
  await until('turn listed with background timer', () =>
    node.last('runtime.sessions')?.sessions.some((row) =>
      row.session_id === sid && row.last_text === 'ok' && row.background?.length === 1), 10_000)

  // Evict transcriptCache so workerSessionBusy sees an uncached >16 MiB file with diskProjection === null.
  releaseColdTranscriptCaches(brainDir, 0)
  assert.equal(hasCachedTranscript(file), false)

  const meter = installIoMeter(t, agyDir)
  await node.peer.call('runtime.binary_update', { path: process.execPath })
  assert.equal(meter.stats.syncReadFiles, 0)
  assert.equal(meter.stats.syncBytesRead, 0)

  // Wait for the single async refresh to populate workerBgCache (and release >16 MiB transcriptCache).
  await until('async refresh read huge transcript once', () => meter.stats.readFiles >= 1, 15_000)
  await until('unwatched huge cache released after workerBgCache populated', () => !hasCachedTranscript(file), 10_000)
  assert.equal(meter.stats.syncReadFiles, 0)

  // Second reap before timer expiry must hit workerBgCache with 0 disk reads and keep worker protected.
  meter.reset()
  await node.peer.call('runtime.binary_update', { path: process.execPath })
  assert.equal(meter.stats.readFiles, 0, 'workerBgCache must hit even when diskProjection is null')
  assert.equal(meter.stats.opens, 0)
  assert.equal(runtime._debugStats().sharedResidentCount, 1, 'active timer must protect worker before expiry')

  // Advance clock past timer deadline + grace (70s) without sleeping; workerBgCache must recompute
  // from compact bgSteps with 0 disk reads and retire the stale worker cleanly.
  offset += 80_000
  meter.reset()
  await until('worker retired after timer expiry without disk re-reads', async () => {
    await node.peer.call('runtime.binary_update', { path: process.execPath })
    return runtime._debugStats().sharedResidentCount === 0
  }, 15_000)
  assert.equal(meter.stats.readFiles, 0, 'expired workerBgCache timer must recompute in O(bgSteps) with 0 full reads')
  assert.equal(meter.stats.opens, 0)
  assert.equal(meter.stats.syncReadFiles, 0)
})

test('maybeReclaimSettledTurn preserves unpersisted settledTurns on intermediate GENERIC step until final step flushes', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-settled-persist-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  mkdirSync(agyDir, { recursive: true })

  // Minimal fake ACP emitting a 2-tool-call turn with no text reply (settled.kind === "idle", toolResults === 2)
  // and flushing only the first GENERIC step before returning end_turn.
  const fakeScript = join(home, 'fake-tool-acp.mjs')
  writeFileSync(fakeScript, `
import { appendFileSync } from 'node:fs'
import { randomUUID } from 'node:crypto'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
const agyDir = process.env.ANTIGRAVITY_CLI_CONFIG_DIR
const send = (o) => process.stdout.write(JSON.stringify(o) + '\\n')
const rl = createInterface({ input: process.stdin, crlfDelay: Infinity })
rl.on('line', (raw) => {
  if (!raw.trim()) return
  const { id, method, params } = JSON.parse(raw)
  if (method === 'initialize') return send({ jsonrpc: '2.0', id, result: { protocolVersion: 1, agentInfo: { name: 'fake', version: '1.5.12' }, agentCapabilities: {} } })
  if (method === 'session/new') return send({ jsonrpc: '2.0', id, result: { sessionId: randomUUID(), models: { currentModelId: 'm1', availableModels: [{ modelId: 'm1', name: 'M1' }] } } })
  if (method === 'session/resume' || method === 'session/set_model' || method === 'session/set_mode' || method === 'session/close') return send({ jsonrpc: '2.0', id, result: {} })
  if (method === 'session/prompt') {
    const sid = params.sessionId
    const t = new Date().toISOString()
    for (const tc of ['tc-1', 'tc-2']) {
      send({ jsonrpc: '2.0', method: 'session/update', params: { sessionId: sid, update: { sessionUpdate: 'tool_call', toolCallId: tc, title: 'run_command', rawInput: { CommandLine: 'true' } } } })
      send({ jsonrpc: '2.0', method: 'session/update', params: { sessionId: sid, update: { sessionUpdate: 'tool_call_update', toolCallId: tc, status: 'completed', content: [{ type: 'content', content: { type: 'text', text: 'ok' } }] } } })
    }
    const file = join(agyDir, 'brain', sid, '.system_generated', 'logs', 'transcript_full.jsonl')
    appendFileSync(file,
      JSON.stringify({ step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t, content: '<USER_REQUEST>\\nrun two tools\\n</USER_REQUEST>' }) + '\\n' +
      JSON.stringify({ step_index: 5, type: 'GENERIC', status: 'DONE', created_at: t, content: 'tool 1 done' }) + '\\n'
    )
    return send({ jsonrpc: '2.0', id, result: { stopReason: 'end_turn' } })
  }
})
`)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: process.execPath,
    agyArgs: [fakeScript],
    personadBin: '/missing',
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    coldStartGateMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const started = await node.peer.call('session.start', { cwd: home })
  const sid = started.session.session_id
  const rawId = toAgyId(sid)
  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  writeBulkLines(file, 4, (i) =>
    i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nInit ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
      : line(makeStep(i, `Init reply ${i}`)),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  const realNow = Date.now
  t.mock.method(Date, 'now', () => realNow() + 5_000)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 6, title: 'Settled Intermediate', cwd: home }])

  let renameSeq = 0
  const listOnce = async () => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: sid, title: `Intermediate #${++renameSeq}` })
    return until('sessions list delivered', () => {
      const msgs = node.all('runtime.sessions')
      return msgs.length > before ? msgs.at(-1).sessions : null
    }, 10_000)
  }

  // Run the 2-tool turn: only step 4 (USER_INPUT) + step 5 (1st GENERIC) are on disk so far,
  // while summary DB already reports IDLE with stepCount 6 (> last.index 5).
  await node.peer.call('session.send', { session_id: sid, text: 'run two tools' })
  await until('tool turn finished', () => runtime.idle(), 10_000)
  assert.equal(runtime._debugStats().settledTurnCount, 1)

  // Listing now sees state.status==='idle' and native.step_count(6) > last.index(5), but settled.persistedKey
  // is still empty (only 1 of 2 GENERIC steps on disk): settledTurns MUST NOT be prematurely reclaimed!
  await listOnce()
  assert.equal(runtime._debugStats().settledTurnCount, 1, 'must not reclaim unpersisted settled turn while final step is missing')
  // Repeat on cache-hit path as well.
  await listOnce()
  assert.equal(runtime._debugStats().settledTurnCount, 1, 'cache-hit path must also keep unpersisted settled turn')

  // Now the 2nd GENERIC step (step 6) flushes while summary DB still lags at stepCount 6 (summary_behind).
  appendFileSync(file, line({ step_index: 6, type: 'GENERIC', status: 'DONE', created_at: new Date().toISOString(), content: 'tool 2 done' }))
  const rowsBehind = await listOnce()
  assert.equal(rowsBehind.find((r) => r.session_id === sid)?.status, 'idle',
    'preserved settledTurns must resolve status to idle when final step flushes while summary lags')
  const marker = readFileSync(join(brainDir, '.persona-turn-completion'), 'utf8').trim()
  assert.ok(marker.startsWith('idle:'), `expected persisted idle turn completion marker, got ${marker}`)

  // Once native summary advances past step 6 (stepCount 7), settledTurns reclaims cleanly (even on cache hit).
  writeSummaryDB(agyDir, [{ rawId, status: 'CASCADE_RUN_STATUS_IDLE', stepCount: 7, title: 'Settled Intermediate', cwd: home }])
  await listOnce()
  assert.equal(runtime._debugStats().settledTurnCount, 0, 'persisted settledTurn must reclaim once summary catches up')
})

test('slimBgSystem preserves boundary-straddling endNotice and late <SYSTEM_MESSAGE> headers, and foldBgSteps matches planner slot collisions', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-bg-edge-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const rawId = '50505050-5050-4050-8050-000000000001'
  const subLive = '50505050-5050-4050-8050-000000000011'
  const subCol1 = '50505050-5050-4050-8050-000000000021'
  const subCol2 = '50505050-5050-4050-8050-000000000022'

  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const t0 = new Date().toISOString()
  writeBulkLines(file, 4, (i) =>
    i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nStart ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: t0 }))
      : line(makeStep(i, `Reply ${i}`, { created_at: t0 })),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 4, title: 'BG Edge', cwd: home, modified: t0 }])

  const meter = installIoMeter(t, agyDir)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: join(home, 'missing-agy'),
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  await until('initial listedIncState seeded', () =>
    node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === `agy-${rawId}`) &&
    runtime._debugStats().listedIncCount === 1,
  10_000)
  // Evict transcriptCache so Parts 1-3 strictly run through advanceListedIncAsync -> foldBgSteps -> slimBg*!
  releaseColdTranscriptCaches(brainDir, 0)
  assert.equal(hasCachedTranscript(file), false)

  let renameSeq = 0
  const triggerList = async (check) => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: `agy-${rawId}`, title: `BG Edge #${++renameSeq}` })
    return until('sessions refreshed', () => {
      const msgs = node.all('runtime.sessions')
      if (msgs.length <= before) return null
      const rows = msgs.at(-1).sessions
      return check(rows) ? rows : null
    }, 10_000)
  }

  // Part 1: start 2 shell background tasks + 1 subagent, plus BOTH directions of non-tracked planner slot collisions,
  // plus a >16 KiB manage_task(status) output (testing slimBgGeneric & slimBgToolCall memory bounds).
  meter.reset()
  const t1 = new Date(Date.now() + 100).toISOString()
  appendFileSync(file,
    line(makeStep(4, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'run_command', args: { CommandLine: 'sleep 10' } }] })) +
    line({ step_index: 5, type: 'GENERIC', status: 'RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-1` }) +
    line(makeStep(6, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'run_command', args: { CommandLine: 'sleep 20' } }] })) +
    line({ step_index: 7, type: 'GENERIC', status: 'RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-2` }) +
    line(makeStep(8, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'invoke_subagent', args: { Role: 'Live Sub', TypeName: 'research' } }] })) +
    line({ step_index: 9, type: 'GENERIC', status: 'RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-3\nTask Description: agent ${subLive}` }) +
    // Collision Direction 1: non-tracked planner at step 10 targets 11 & 12; invoke_subagent planner at step 11 collides on 12!
    line(makeStep(10, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'read_file' }, { name: 'read_file' }] })) +
    line(makeStep(11, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'invoke_subagent', args: { Role: 'Col1', TypeName: 'research' } }] })) +
    line({ step_index: 12, type: 'GENERIC', status: 'RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-4\nTask Description: agent ${subCol1}` }) +
    // Collision Direction 2: tracked planner at step 13 targets 14 (read_file) & 15 (invoke_subagent); non-tracked planner at step 14 collides on 15!
    line(makeStep(13, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'read_file' }, { name: 'invoke_subagent', args: { Role: 'Col2', TypeName: 'research' } }] })) +
    line(makeStep(14, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'read_file' }] })) +
    line({ step_index: 15, type: 'GENERIC', status: 'RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-5\nTask Description: agent ${subCol2}` }) +
    // Large (>20 KiB) manage_task(status) output keeping task-1 alive and exercising slimBgGeneric truncation.
    line(makeStep(16, '', { type: 'PLANNER_RESPONSE', created_at: t1, tool_calls: [{ name: 'manage_task', args: { Action: 'status', TaskId: 'task-1' } }] })) +
    line({ step_index: 17, type: 'GENERIC', status: 'DONE', created_at: t1, content: `Created At: ${t1}\nCompleted At: ${t1}\nOutput:\nTask: task-1\nStatus: RUNNING\nLogs:\n${'L'.repeat(20_000)}` }),
  )
  writeSummaryDB(agyDir, [{ rawId, stepCount: 18, title: 'BG Edge', cwd: home, modified: t1 }])

  let rows = await triggerList((rs) => rs.find((r) => r.session_id === `agy-${rawId}`)?.agy_pane_background?.length === 5)
  let bg = rows.find((r) => r.session_id === `agy-${rawId}`).agy_pane_background
  assert.equal(meter.stats.readFiles, 0, 'incremental bg folding must not fall back to full read')
  assert.equal(bg.find((b) => b.id === `${rawId}/task-3`)?.kind, 'agent', 'non-colliding invoke_subagent must be kind=agent')
  assert.equal(bg.find((b) => b.id === `${rawId}/task-4`)?.kind, 'shell', 'non-tracked->tracked slot collision must match extractBackground (kind=shell)')
  assert.equal(bg.find((b) => b.id === `${rawId}/task-5`)?.kind, 'shell', 'tracked->non-tracked slot collision must match extractBackground (kind=shell)')

  // Part 2: >5000-char SYSTEM_MESSAGE with endNotice straddling index 1024 AND <SYSTEM_MESSAGE> + [Message] after index 1500!
  const t2 = new Date(Date.now() + 200).toISOString()
  const noticeStr = `Task id "${rawId}/task-1" finished`
  // Place noticeStr starting at index 1015 (bounded by spaces) so it straddles the 1024 head cut!
  const prefix = 'P'.repeat(1014) + ' ' + noticeStr + ' '
  const gap = 'G'.repeat(1600 - prefix.length)
  const lateMsg = `<SYSTEM_MESSAGE>\n[Message] timestamp=${t2} sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent ${subLive} has gone idle.\n${'Z'.repeat(3500)}\n</SYSTEM_MESSAGE>`
  const hugeSys1 = prefix + gap + lateMsg
  assert.ok(hugeSys1.length > 5000)

  appendFileSync(file, line({ step_index: 18, type: 'SYSTEM_MESSAGE', created_at: t2, content: hugeSys1 }))
  writeSummaryDB(agyDir, [{ rawId, stepCount: 19, title: 'BG Edge', cwd: home, modified: t2 }])
  rows = await triggerList((rs) => rs.find((r) => r.session_id === `agy-${rawId}`)?.agy_pane_background?.length === 3)
  bg = rows.find((r) => r.session_id === `agy-${rawId}`).agy_pane_background
  assert.ok(!bg.some((b) => b.id === `${rawId}/task-1`), 'endNotice straddling index 1024 must finish task-1')
  assert.ok(!bg.some((b) => b.id === `${rawId}/task-3`), 'late <SYSTEM_MESSAGE> + [Message] after index 1500 must idle subLive')
  assert.ok(bg.some((b) => b.id === `${rawId}/task-2`), 'unrelated task-2 must remain running')

  // Part 3: >5000-char SYSTEM_MESSAGE with <SYSTEM_MESSAGE> server restart notice after index 1500 (no [Message] header).
  const t3 = new Date(Date.now() + 300).toISOString()
  const hugeSys2 = 'R'.repeat(1600) + '<SYSTEM_MESSAGE>All your background tasks have been stopped due to server restart.\n' + 'Q'.repeat(3500) + '</SYSTEM_MESSAGE>'
  appendFileSync(file, line({ step_index: 19, type: 'SYSTEM_MESSAGE', created_at: t3, content: hugeSys2 }))
  writeSummaryDB(agyDir, [{ rawId, stepCount: 20, title: 'BG Edge', cwd: home, modified: t3 }])
  rows = await triggerList((rs) => !rs.find((r) => r.session_id === `agy-${rawId}`)?.agy_pane_background?.length)
  assert.equal(meter.stats.readFiles, 0)
  assert.equal(hasCachedTranscript(file), false, 'Parts 1-3 must stay purely on listedIncStates without full reload')
  assert.equal(rows.find((r) => r.session_id === `agy-${rawId}`)?.agy_pane_background, undefined,
    'late <SYSTEM_MESSAGE> server restart notice must stop all remaining tasks')
})

test('foldBgSteps normalizes default_api: tool names, preserves CORTEX_STEP_TYPE_SYSTEM_MESSAGE, and ignores failed PLANNER_RESPONSE', { timeout: 30_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-bg-fold-cortex-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'agy')
  const rawId = '50505050-5050-4050-8050-000000000002'

  const brainDir = join(agyDir, 'brain', rawId)
  const logs = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const t0 = new Date().toISOString()
  writeBulkLines(file, 4, (i) =>
    i % 2 === 0
      ? line(makeStep(i, `<USER_REQUEST>\nStart ${i}\n</USER_REQUEST>`, { type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: t0 }))
      : line(makeStep(i, `Reply ${i}`, { created_at: t0 })),
  )
  const past = new Date(Date.now() - 10_000)
  utimesSync(file, past, past)
  writeSummaryDB(agyDir, [{ rawId, stepCount: 4, title: 'Fold Cortex', cwd: home, modified: t0 }])

  const meter = installIoMeter(t, agyDir)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: join(home, 'missing-agy'),
    agyDir,
    home,
    socketPath: node.path,
    refreshMs: 0,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  await until('initial listedIncState seeded', () =>
    node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === `agy-${rawId}`) &&
    runtime._debugStats().listedIncCount === 1,
  10_000)
  releaseColdTranscriptCaches(brainDir, 0)
  assert.equal(hasCachedTranscript(file), false)

  let renameSeq = 0
  const triggerList = async (check) => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: `agy-${rawId}`, title: `Fold Cortex #${++renameSeq}` })
    return until('sessions refreshed', () => {
      const msgs = node.all('runtime.sessions')
      if (msgs.length <= before) return null
      const rows = msgs.at(-1).sessions
      return check(rows) ? rows : null
    }, 10_000)
  }

  meter.reset()
  const t1 = new Date(Date.now() + 100).toISOString()
  const t2 = new Date(Date.now() + 200).toISOString()
  appendFileSync(file,
    line(makeStep(4, '', {
      type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: t1,
      tool_calls: [
        { name: 'default_api:run_command', args: { CommandLine: 'echo folded' } },
        { name: 'default_api:schedule', args: { DurationSeconds: 3600, TimerCondition: 'any' } },
        { name: 'default_api:run_workflow', args: {} },
      ],
    })) +
    line({ step_index: 5, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-1` }) +
    line({ step_index: 6, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-2\nTask Description: Timer: 1h` }) +
    line({ step_index: 7, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_RUNNING', created_at: t1, content: `Created At: ${t1}\nTool is running as a background task with task id: ${rawId}/task-3` }) +
    // Failed planners with manage_task(kill) must be ignored by foldBgSteps instead of stripped of status/error and emitted live.
    line(makeStep(8, '', {
      type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_ERROR', created_at: t2,
      tool_calls: [{ name: 'default_api:manage_task', args: { Action: 'kill', TaskId: 'task-1' } }],
    })) +
    line(makeStep(9, '', {
      type: 'PLANNER_RESPONSE', status: 'DONE', error: 'quota exceeded', created_at: t2,
      tool_calls: [{ name: 'default_api:manage_task', args: { Action: 'kill', TaskId: 'task-1' } }],
    })) +
    // Prefixed manage_task(status) completes task-3 through the folded path.
    line(makeStep(10, '', {
      type: 'PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', created_at: t2,
      tool_calls: [{ name: 'default_api:manage_task', args: { Action: 'status', TaskId: 'task-3' } }],
    })) +
    line({ step_index: 11, type: 'GENERIC', status: 'CORTEX_STEP_STATUS_DONE', created_at: t2, content: `Created At: ${t2}\nCompleted At: ${t2}\nTask: ${rawId}/task-3\nStatus: CORTEX_STEP_STATUS_DONE\n` }),
  )
  writeSummaryDB(agyDir, [{ rawId, stepCount: 12, title: 'Fold Cortex', cwd: home, modified: t2 }])

  let rows = await triggerList((rs) => rs.find((r) => r.session_id === `agy-${rawId}`)?.title === `Fold Cortex #${renameSeq}`)
  let row = rows.find((r) => r.session_id === `agy-${rawId}`)
  let bg = row?.agy_pane_background ?? []
  assert.equal(meter.stats.readFiles, 0, 'must stay on incremental foldBgSteps path')
  assert.equal(bg.length, 2, `want task-1 and task-2 running (task-3 completed, failed kills ignored), got ${JSON.stringify(bg)}`)
  assert.equal(bg.find((b) => b.id === `${rawId}/task-1`)?.command, 'echo folded', 'default_api:run_command must retain command through foldBgSteps')
  assert.equal(bg.find((b) => b.id === `${rawId}/task-2`)?.kind, 'monitor', 'default_api:schedule must keep kind=monitor through foldBgSteps')
  assert.equal(row?.background_ended?.find((b) => b.id === `${rawId}/task-3`)?.kind, 'workflow', 'default_api:run_workflow must keep kind=workflow through foldBgSteps')

  // CORTEX_STEP_TYPE_SYSTEM_MESSAGE must reconcile task-1 completion and server restart through foldBgSteps.
  const t3 = new Date(Date.now() + 300).toISOString()
  appendFileSync(file,
    line({ step_index: 12, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', created_at: t3, content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${t3} sender=${rawId}/task-1 priority=MESSAGE_PRIORITY_HIGH content=Task id "${rawId}/task-1" finished with result: ok\n</SYSTEM_MESSAGE>` }) +
    line({ step_index: 13, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', created_at: t3, content: `<SYSTEM_MESSAGE>\n[Message] timestamp=${t3} sender=system priority=MESSAGE_PRIORITY_HIGH content=All your background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>` }),
  )
  writeSummaryDB(agyDir, [{ rawId, stepCount: 14, title: 'Fold Cortex', cwd: home, modified: t3 }])

  rows = await triggerList((rs) => rs.find((r) => r.session_id === `agy-${rawId}`)?.title === `Fold Cortex #${renameSeq}`)
  row = rows.find((r) => r.session_id === `agy-${rawId}`)
  assert.equal(meter.stats.readFiles, 0)
  assert.equal(hasCachedTranscript(file), false)
  assert.equal(row?.agy_pane_background, undefined, 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE notices must finish remaining tasks through foldBgSteps')
})
