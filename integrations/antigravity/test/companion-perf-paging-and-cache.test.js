import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import fs, { appendFileSync, mkdirSync, mkdtempSync, openSync, closeSync, rmSync, statSync, utimesSync, writeFileSync, writeSync } from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { page } from '../../runtime-sdk/index.js'
import { coldTailPage, createColdHistoryCache } from '../lib/cold-history.js'

const line = (step) => JSON.stringify(step) + '\n'

function makeStep(index, content, extra = {}) {
  return {
    step_index: index,
    type: 'PLANNER_RESPONSE',
    source: 'MODEL',
    status: 'DONE',
    created_at: `2026-11-20T00:${String(Math.floor(index / 60) % 60).padStart(2, '0')}:${String(index % 60).padStart(2, '0')}.000Z`,
    content,
    ...extra,
  }
}

function writeBulkSteps(file, count, makeLine) {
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

function installTranscriptReadMeter(t, rootDir) {
  const stats = { opens: 0, bytesRead: 0 }
  const watchedFds = new Set()
  const isTarget = (p) => String(p).startsWith(rootDir) && String(p).endsWith('.jsonl')
  const origOpenSync = fs.openSync
  const origCloseSync = fs.closeSync
  const origReadSync = fs.readSync
  const origReadFileSync = fs.readFileSync
  const origPromisesOpen = fs.promises.open
  const origPromisesReadFile = fs.promises.readFile

  fs.openSync = function (p, ...args) {
    const fd = origOpenSync.call(this, p, ...args)
    if (isTarget(p)) {
      stats.opens++
      watchedFds.add(fd)
    }
    return fd
  }
  fs.closeSync = function (fd, ...args) {
    watchedFds.delete(fd)
    return origCloseSync.call(this, fd, ...args)
  }
  fs.readSync = function (fd, ...args) {
    const n = origReadSync.call(this, fd, ...args)
    if (watchedFds.has(fd) && n > 0) stats.bytesRead += n
    return n
  }
  fs.readFileSync = function (p, ...args) {
    const out = origReadFileSync.call(this, p, ...args)
    if (isTarget(p)) {
      stats.opens++
      stats.bytesRead += typeof out === 'string' ? Buffer.byteLength(out) : (out?.byteLength || 0)
    }
    return out
  }
  fs.promises.open = async function (p, ...args) {
    const fh = await origPromisesOpen.call(this, p, ...args)
    if (isTarget(p)) {
      stats.opens++
      const origRead = fh.read.bind(fh)
      fh.read = async (...rargs) => {
        const res = await origRead(...rargs)
        if (res?.bytesRead > 0) stats.bytesRead += res.bytesRead
        return res
      }
    }
    return fh
  }
  fs.promises.readFile = async function (p, ...args) {
    const out = await origPromisesReadFile.call(this, p, ...args)
    if (isTarget(p)) {
      stats.opens++
      stats.bytesRead += typeof out === 'string' ? Buffer.byteLength(out) : (out?.byteLength || 0)
    }
    return out
  }
  syncBuiltinESMExports()
  t.after(() => {
    fs.openSync = origOpenSync
    fs.closeSync = origCloseSync
    fs.readSync = origReadSync
    fs.readFileSync = origReadFileSync
    fs.promises.open = origPromisesOpen
    fs.promises.readFile = origPromisesReadFile
    syncBuiltinESMExports()
  })
  return {
    stats,
    reset() {
      stats.opens = 0
      stats.bytesRead = 0
    },
  }
}

test('coldTailPage and rollingTails serve automated sessions and before_seq > 1 with zero disk reads and exact slide accounting', { timeout: 30_000 }, async (t) => {
  // 1. Unit verification of coldTailPage on automated partial tails (0 prompts and >2000-distant early prompt).
  {
    const cache = createColdHistoryCache()
    const items = [
      { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'early human prompt' },
    ]
    for (let seq = 2; seq <= 2600; seq++) {
      if (seq % 100 === 0) {
        items.push({ id: `${seq}#0`, seq, role: 'user', kind: 'text', wake: true, text: `cron tick ${seq}` })
      } else {
        items.push({ id: `${seq}#0`, seq, role: 'assistant', kind: 'text', text: `auto work ${seq}` })
      }
    }
    const meta = { history: 'h-auto', toSeq: 2600 }
    cache.saveTail('auto1', meta, { items, ...meta })
    const entry = cache.get('auto1')
    assert.equal(entry.complete, false)
    assert.equal(entry.prefixPagePrompts, 1)
    assert.ok(entry.prefixPromptDistance + entry.tail.length > 2000)

    const pTurns = coldTailPage(entry, { turns: 1 })
    assert.ok(pTurns, 'automated session with early prompt beyond 2000 items must hit coldTailPage')
    assert.deepEqual(pTurns, page(items, { turns: 1 }, meta))
    assert.equal(pTurns.has_more, true)
    assert.deepEqual(coldTailPage(entry, { turns: 0.5 }), page(items, { turns: 0.5 }, meta),
      'fractional turns < 1 normalizes consistently to 1 in page() and coldTailPage()')
    assert.deepEqual(coldTailPage(entry, { turns: 1.7 }), page(items, { turns: 1.7 }, meta),
      'fractional turns > 1 normalizes consistently in page() and coldTailPage()')

    const pBeforeLimit = coldTailPage(entry, { before_seq: 2550, limit: 80 })
    assert.ok(pBeforeLimit, 'before_seq > prefixMaxSeq with limit must hit coldTailPage')
    assert.deepEqual(pBeforeLimit, page(items, { before_seq: 2550, limit: 80 }, meta))
    assert.equal(pBeforeLimit.has_more, true)

    const pBeforeTurns = coldTailPage(entry, { before_seq: 2550, turns: 1 })
    assert.ok(pBeforeTurns, 'before_seq > prefixMaxSeq with turns > 0 on automated tail must hit coldTailPage')
    assert.deepEqual(pBeforeTurns, page(items, { before_seq: 2550, turns: 1 }, meta))
    assert.equal(pBeforeTurns.has_more, true)

    assert.equal(coldTailPage(entry, { before_seq: entry.prefixMaxSeq, limit: 80 }), undefined,
      'before_seq <= prefixMaxSeq must fail closed')
  }

  // 2. End-to-end runtime verification with a >10 MiB automated transcript, rollingTails slide, and 0 disk reads.
  const home = mkdtempSync(join(tmpdir(), 'agy-auto-paging-'))
  const agyDir = join(home, 'agy')
  const rawId = '11111111-2222-4333-8444-aaaaaaaaaaa1'
  const brainDir = join(agyDir, 'brain', rawId)
  const logsDir = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const fullFile = join(logsDir, 'transcript_full.jsonl')

  // Build >10 MiB automated session: 1 early human prompt + 2,600 automated steps (with periodic cron/wake prompts).
  const pad = 'x'.repeat(4200)
  const totalSteps = 2601
  writeBulkSteps(fullFile, totalSteps, (i) => {
    if (i === 0) return line(makeStep(0, 'Initial human kickoff', { type: 'USER_INPUT', source: 'USER_EXPLICIT' }))
    if (i % 200 === 0) return line(makeStep(i, `Automated cron wakeup ${i}`, { type: 'USER_INPUT', source: 'SYSTEM' }))
    return line(makeStep(i, `Auto reply ${i}: ${pad}`))
  })
  const fileSize = statSync(fullFile).size
  assert.ok(fileSize > 10 * 1024 * 1024, `expected >10 MiB transcript, got ${fileSize}`)

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(rawId, 'CASCADE_RUN_STATUS_IDLE', totalSteps, 'Auto Session', '[]', '2026-12-01T10:00:00Z')

  await delay(1100)
  const meter = installTranscriptReadMeter(t, join(agyDir, 'brain'))
  const fakeBinAuto = join(home, 'fake-agy.mjs')
  writeFileSync(fakeBinAuto, '#!/usr/bin/env node\nif (process.argv.includes("models")) { console.log("test\\tTest"); process.exit(0) }\nprocess.exit(0)\n', { mode: 0o700 })
  const { createAgyRuntime } = await import('./fast-timing.mjs')
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin: fakeBinAuto, socketPath: node.path, orphanSweep: false, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  await until('auto session listed', () => node.last('runtime.sessions')?.sessions.some((r) => r.session_id === `agy-${rawId}`), 15_000)

  // First items({ turns: 1 }) populates coldHistory and rollingTails.
  const first = await node.peer.call('session.items', { session_id: `agy-${rawId}`, turns: 1 })
  assert.ok(first.items.length > 0 && first.items.length <= 2000)
  assert.equal(first.has_more, true)
  const dbg1 = runtime._debugStats()
  assert.equal(dbg1.rollingTailCount, 1)
  assert.equal(dbg1.rollingTailBytes, dbg1.rollingTailActualBytes, 'rollingTailBytes ledger must match actual entry bytes')

  // Repeated automated turns > 0 and before_seq > 1 queries must read 0 bytes and open 0 files.
  meter.reset()
  for (let round = 0; round < 5; round++) {
    const again = await node.peer.call('session.items', { session_id: `agy-${rawId}`, turns: 1 })
    assert.deepEqual(again, first)
  }
  const older = await node.peer.call('session.items', { session_id: `agy-${rawId}`, before_seq: first.items[0].seq, limit: 80 })
  assert.equal(older.items.length, 80)
  assert.equal(older.has_more, true)
  const olderTurns = await node.peer.call('session.items', { session_id: `agy-${rawId}`, before_seq: first.to_seq - 10, turns: 1 })
  assert.ok(olderTurns.items.length > 0 && olderTurns.has_more === true)
  t.diagnostic(`automated paging (5x turns=1 + 2x before_seq): opens=${meter.stats.opens}, bytesRead=${meter.stats.bytesRead}`)
  assert.equal(meter.stats.opens, 0, 'automated turns>0 and before_seq>1 must hit tail cache with 0 disk opens')
  assert.equal(meter.stats.bytesRead, 0, 'automated turns>0 and before_seq>1 must hit tail cache with 0 bytes read')

  // Append 70 steps (> ROLLING_SLIDE_STEPS = 64) to trigger rollingTails slide and verify delta-only advance + ledger accuracy.
  const extraSteps = Array.from({ length: 70 }, (_, k) =>
    makeStep(totalSteps + k, k === 60 ? 'Automated wake after slide' : `Slide step ${k}: ${'z'.repeat(1500)}`,
      k === 60 ? { type: 'USER_INPUT', source: 'SYSTEM' } : {}),
  )
  appendFileSync(fullFile, extraSteps.map(line).join(''))
  db.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ? WHERE conversation_id = ?')
    .run(totalSteps + 70, '2026-12-01T10:05:00Z', rawId)

  meter.reset()
  const afterSlide = await node.peer.call('session.items', { session_id: `agy-${rawId}`, turns: 1 })
  assert.equal(afterSlide.to_seq, totalSteps + 70)
  assert.equal(afterSlide.has_more, true)
  assert.ok(meter.stats.bytesRead < 512 * 1024, `slide advance must read only delta, read ${meter.stats.bytesRead} B`)
  const dbg2 = runtime._debugStats()
  assert.equal(dbg2.rollingTailBytes, dbg2.rollingTailActualBytes, 'rollingTailBytes ledger stays exact after slide')
  const full = await node.peer.call('session.items', { session_id: `agy-${rawId}`, turns: 1, strict_read: true })
  assert.deepEqual(afterSlide, full, 'the checkpoint prefix and appended steps form one complete newest page')
})

test('protected small-file quota prevents eviction under large-file pressure and huge async reads serialize to concurrency 1 without deadlocking high-priority waiters', { timeout: 30_000 }, async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'agy-quota-huge-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const makeFixture = (name, targetBytes) => {
    const dir = join(root, name)
    const logs = join(dir, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    const pad = 'a'.repeat(1000)
    const count = Math.max(10, Math.ceil(targetBytes / 1120))
    writeBulkSteps(file, count, (i) => line(makeStep(i, `${name}-${i}-${pad}`)))
    return { dir, file, count, size: statSync(file).size }
  }

  // 1. 397 KB small session must survive four 20 MiB (>64 MiB combined) large cold reads with 0 re-reads.
  const small = makeFixture('small-397k', 397 * 1024)
  const larges = [0, 1, 2, 3].map((i) => makeFixture(`large-${i}`, 20 * 1024 * 1024))
  assert.ok(small.size > 350 * 1024 && small.size < 500 * 1024)
  assert.ok(larges.every((f) => f.size > 18 * 1024 * 1024))

  const meter = installTranscriptReadMeter(t, root)
  const { readTranscript, readTranscriptAsync, hasCachedTranscript, releaseColdTranscriptCaches, protectBrainDir, HUGE_TRANSCRIPT_READ_BYTES } = await import('../lib/map.js')

  const smallFirst = readTranscript(small.dir, true)
  assert.equal(hasCachedTranscript(small.file), true)

  for (const lg of larges) {
    readTranscript(lg.dir, true)
  }
  meter.reset()
  const smallAgain = readTranscript(small.dir, true)
  assert.strictEqual(smallAgain, smallFirst, '397 KB session must not be evicted by large-file pressure')
  assert.equal(meter.stats.opens, 0, '397 KB session must have 0 disk opens after large-file pressure')
  assert.equal(meter.stats.bytesRead, 0, '397 KB session must have 0 bytes read after large-file pressure')
  t.diagnostic(`397KB session after 4x20MiB pressure: opens=${meter.stats.opens}, bytesRead=${meter.stats.bytesRead}`)

  // 2. releaseColdTranscriptCaches drops unwatched huge entries while sparing watched/protected entries.
  const hugeA = larges[0]
  const hugeB = larges[1]
  protectBrainDir(hugeB.dir, true)
  t.after(() => protectBrainDir(hugeB.dir, false))
  readTranscript(hugeA.dir, true)
  readTranscript(hugeB.dir, true)
  assert.equal(hasCachedTranscript(hugeA.file), true)
  assert.equal(hasCachedTranscript(hugeB.file), true)
  releaseColdTranscriptCaches(hugeA.dir, HUGE_TRANSCRIPT_READ_BYTES)
  releaseColdTranscriptCaches(hugeB.dir, HUGE_TRANSCRIPT_READ_BYTES)
  assert.equal(hasCachedTranscript(hugeA.file), false, 'unwatched huge entry must be released')
  assert.equal(hasCachedTranscript(hugeB.file), true, 'watched/protected huge entry must be spared')

  // 3. Concurrent async misses on >16 MiB transcripts serialize to peak concurrency 1, including mixed low+high priorities.
  for (const lg of larges) releaseColdTranscriptCaches(lg.dir, 0)
  let inFlightHuge = 0
  let peakHuge = 0
  let hugeReadsObserved = 0, preempted = 0
  const origPromisesOpen = fs.promises.open
  const origPromisesReadFile = fs.promises.readFile
  fs.promises.readFile = async function (p, ...args) {
    const isHugeTarget = larges.some((lg) => String(p) === lg.file)
    if (!isHugeTarget) return origPromisesReadFile.call(this, p, ...args)
    hugeReadsObserved++
    inFlightHuge++
    if (inFlightHuge > peakHuge) peakHuge = inFlightHuge
    try {
      await delay(25)
      return await origPromisesReadFile.call(this, p, ...args)
    } catch (error) {
      // A high-priority foreground read can cancel a lower-priority
      // attempt. Its transparent retry must still return the full export.
      if (args[0]?.signal?.reason?.code === 'preempted') preempted++
      throw error
    } finally {
      inFlightHuge--
    }
  }
  fs.promises.open = async function (p, ...args) {
    const isHugeTarget = larges.some((lg) => String(p) === lg.file)
    const fh = await origPromisesOpen.call(this, p, ...args)
    if (isHugeTarget) {
      hugeReadsObserved++
      inFlightHuge++
      if (inFlightHuge > peakHuge) peakHuge = inFlightHuge
      const origClose = fh.close.bind(fh)
      fh.close = async () => {
        try { return await origClose() } finally { inFlightHuge-- }
      }
    }
    return fh
  }
  syncBuiltinESMExports()
  t.after(() => {
    fs.promises.open = origPromisesOpen
    fs.promises.readFile = origPromisesReadFile
    syncBuiltinESMExports()
  })

  const [r0, r1, r2] = await Promise.all([
    readTranscriptAsync(larges[0].dir, true, { priority: 'low', cold: true }),
    readTranscriptAsync(larges[2].dir, true, { priority: 'high' }),
    readTranscriptAsync(larges[3].dir, true, { priority: 'normal' }),
  ])
  for (const [result, index] of [[r0, 0], [r1, 2], [r2, 3]]) {
    assert.equal(result.steps.length, larges[index].count)
    assert.ok(result.steps.at(-1).content.startsWith(`large-${index}-${larges[index].count - 1}-`))
  }
  t.diagnostic(`concurrent >16MiB async parses: attempts=${hugeReadsObserved}, preempted=${preempted}, peakConcurrency=${peakHuge}`)
  assert.equal(hugeReadsObserved - preempted, 3, 'all three >16 MiB transcripts must be read asynchronously')
  assert.equal(peakHuge, 1, 'concurrent >16 MiB async full parses must be capped to concurrency 1')
})

test('listSessions incremental brainCandidateCache eliminates sync statSync storm on 520 cold dirs while detecting new and updated sessions', { timeout: 60_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-cold-dirs-'))
  const agyDir = join(home, 'agy')
  const brain = join(agyDir, 'brain')
  mkdirSync(brain, { recursive: true })
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const insert = db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')

  const oldDate = new Date(Date.now() - 48 * 60 * 60 * 1000)
  const oldIso = oldDate.toISOString()
  const nowIso = new Date().toISOString()
  const coldIds = []
  // Batch all 521 fixture inserts in one SQLite transaction so contended CI disks do not fsync 521 times.
  db.exec('BEGIN')
  for (let i = 0; i < 520; i++) {
    const id = `22222222-3333-4444-8555-${String(i).padStart(12, '0')}`
    coldIds.push(id)
    const dir = join(brain, id)
    const logs = join(dir, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    writeFileSync(file, line(makeStep(0, `cold-${i}`)))
    utimesSync(file, oldDate, oldDate)
    utimesSync(dir, oldDate, oldDate)
    insert.run(id, 'CASCADE_RUN_STATUS_IDLE', 1, `Cold ${i}`, '[]', oldIso)
  }
  const hotId = '22222222-3333-4444-8555-ffffffffffff'
  const hotLogs = join(brain, hotId, '.system_generated', 'logs')
  mkdirSync(hotLogs, { recursive: true })
  writeFileSync(join(hotLogs, 'transcript_full.jsonl'), line(makeStep(0, 'hot-reply')))
  insert.run(hotId, 'CASCADE_RUN_STATUS_IDLE', 1, 'Hot Session', '[]', nowIso)
  db.exec('COMMIT')

  const coldIdSet = new Set(coldIds)
  let coldStatSyncs = 0
  let totalBrainStatSyncs = 0
  let stattedColdIds = new Set()
  const origStatSync = fs.statSync
  fs.statSync = function (p, ...args) {
    const s = String(p)
    if (s.startsWith(brain + '/')) {
      totalBrainStatSyncs++
      const rel = s.slice(brain.length + 1)
      const id = rel.split('/')[0]
      if (coldIdSet.has(id)) {
        coldStatSyncs++
        stattedColdIds.add(id)
      }
    }
    return origStatSync.call(this, p, ...args)
  }
  syncBuiltinESMExports()
  t.after(() => {
    fs.statSync = origStatSync
    syncBuiltinESMExports()
  })

  const fakeBin = join(home, 'fake-agy.mjs')
  writeFileSync(fakeBin, '#!/usr/bin/env node\nif (process.argv.includes("models")) { console.log("test\\tTest"); process.exit(0) }\nprocess.exit(0)\n', { mode: 0o700 })
  const { createAgyRuntime } = await import('./fast-timing.mjs')
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home,
    agyDir,
    agyBin: fakeBin,
    socketPath: node.path,
    maxSessions: 5,
    listDays: 14,
    brainReconcileMs: 60_000,
    orphanSweep: false,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  await until('hot session listed', () => node.last('runtime.sessions')?.sessions.some((r) => r.session_id === `agy-${hotId}`), 15_000)

  const initialColdStats = coldStatSyncs
  const chosenColdIds = new Set(
    node.last('runtime.sessions').sessions
      .map((r) => r.session_id.slice('agy-'.length))
      .filter((id) => coldIdSet.has(id)),
  )
  assert.ok(initialColdStats >= 520, `initial reconcile should stat cold dirs once (got ${initialColdStats})`)
  assert.ok(runtime._debugStats().brainCandidateCacheCount >= 521)

  const refreshHot = async (title) => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: `agy-${hotId}`, title })
    await until(`refreshed ${title}`, () => node.all('runtime.sessions').length > before, 10_000)
  }

  // Subsequent list refreshes must perform 0 statSync calls on all 516 unchosen cold dirs (>98% overall reduction).
  coldStatSyncs = 0
  totalBrainStatSyncs = 0
  stattedColdIds = new Set()
  await refreshHot('Hot 1')
  await refreshHot('Hot 2')
  await refreshHot('Hot 3')
  const unchosenStatted = [...stattedColdIds].filter((id) => !chosenColdIds.has(id))
  t.diagnostic(`520 cold dirs statSync: initial=${initialColdStats}, across 3 subsequent refreshes=${coldStatSyncs} (per refresh=${(coldStatSyncs / 3).toFixed(1)}, unchosen cold dirs statted=${unchosenStatted.length}/${520 - chosenColdIds.size})`)
  assert.equal(unchosenStatted.length, 0, 'all 516 unchosen cold (>24h) brain dirs must have 0 statSync calls across refreshes')
  assert.ok(coldStatSyncs <= chosenColdIds.size * 2 * 3, `only the ${chosenColdIds.size} chosen sidebar rows may be statted in readListedTranscript (got ${coldStatSyncs})`)

  // Adding a brand-new brain dir must be discovered immediately on the next refresh.
  const brandNewId = '22222222-3333-4444-8555-eeeeeeeeeeee'
  const newLogs = join(brain, brandNewId, '.system_generated', 'logs')
  mkdirSync(newLogs, { recursive: true })
  writeFileSync(join(newLogs, 'transcript_full.jsonl'), line(makeStep(0, 'brand-new-reply')))
  insert.run(brandNewId, 'CASCADE_RUN_STATUS_IDLE', 1, 'Brand New', '[]', new Date(Date.now() + 1000).toISOString())
  await refreshHot('Hot 4')
  assert.ok(node.last('runtime.sessions').sessions.some((r) => r.session_id === `agy-${brandNewId}`),
    'new brain dir must be discovered immediately')

  // Updating a cold session's summary timestamp must re-stat and surface it immediately.
  const awakened = coldIds[0]
  writeFileSync(join(brain, awakened, '.system_generated', 'logs', 'transcript_full.jsonl'),
    line(makeStep(0, 'cold-0')) + line(makeStep(1, 'awakened-reply')))
  insert.run(awakened, 'CASCADE_RUN_STATUS_IDLE', 2, 'Awakened Cold', '[]', new Date(Date.now() + 2000).toISOString())
  await refreshHot('Hot 5')
  const awakenedRow = node.last('runtime.sessions').sessions.find((r) => r.session_id === `agy-${awakened}`)
  assert.ok(awakenedRow, 'awakened cold session must surface immediately when summary updates')
  assert.equal(awakenedRow.last_text, 'awakened-reply')
})

test('summary_behind avoids done/unknown oscillation during cutChecks and skips db.invalidate() when point() is still behind', { timeout: 20_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-behind-stable-'))
  const agyDir = join(home, 'agy')
  const rawId = '33333333-4444-4555-8666-777777777771'
  const sid = `agy-${rawId}`
  const brainDir = join(agyDir, 'brain', rawId)
  const logsDir = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })

  const t1 = '2026-12-01T10:00:00Z'
  const t2 = '2026-12-01T10:01:00Z'
  const t3 = '2026-12-01T10:02:00Z'
  const fullFile = join(logsDir, 'transcript_full.jsonl')
  writeFileSync(fullFile, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'A1', input_tokens: 50000, output_tokens: 100 },
  ].map(line).join(''))

  const dbPath = join(agyDir, 'conversation_summaries.db')
  const db = new DatabaseSync(dbPath)
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const upsert = (fields) => db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?, ?, ?)')
    .run(rawId, fields.status ?? 'CASCADE_RUN_STATUS_IDLE', fields.not_fully_idle ?? 0, fields.killed ?? 0,
      fields.step_count ?? 2, fields.title ?? 'Behind Test', '[]', fields.last_modified_time ?? t1)
  upsert({ step_count: 2, last_modified_time: t1 })

  const fakeBin = join(home, 'fake-agy.mjs')
  writeFileSync(fakeBin, '#!/usr/bin/env node\nif (process.argv.includes("models")) { console.log("test\\tTest"); process.exit(0) }\nprocess.exit(0)\n', { mode: 0o700 })
  const { createAgyRuntime } = await import('./fast-timing.mjs')
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home,
    agyDir,
    agyBin: fakeBin,
    socketPath: node.path,
    summaryBehindGraceMs: 2500,
    summaryBehindRetryMs: 40,
    orphanSweep: false,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  const rowOf = () => node.last('runtime.sessions')?.sessions.find((r) => r.session_id === sid)
  await until('baseline listed done', () => rowOf()?.status === 'done' && rowOf()?.context_tokens === 50000)

  // Spy on summaryDb().invalidate()
  const store = runtime.summaryDb()
  let invalidations = 0
  const origInvalidate = store.invalidate.bind(store)
  store.invalidate = () => {
    invalidations++
    return origInvalidate()
  }

  // Enter summary_behind: append a new completed turn (step 3 >= step_count 2) while DB still lags.
  rmSync(fullFile)
  writeFileSync(join(logsDir, 'transcript.jsonl'), [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'A1' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: 'Q2' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t2, content: 'A2' },
  ].map(line).join(''))
  // Write a valid .persona-turn-completion marker confirming step 3 ("A2") is done.
  const firstItems = await node.peer.call('session.items', { session_id: sid })
  const history = String(firstItems.history).replace(/:projected:[0-9a-f]{8}$/, '')
  writeFileSync(join(brainDir, '.persona-turn-completion'), createHash('sha256').update(`${history}|3|A2`).digest('hex'))

  const beforeRename = node.all('runtime.sessions').length
  await node.peer.call('session.rename', { session_id: sid, title: 'Lagging Behind' })
  await until('entered summary_behind with timer armed', () =>
    node.all('runtime.sessions').length > beforeRename && runtime._debugStats().summaryLagTimerCount === 1)
  assert.equal(rowOf().status, 'done')

  // Mutate DB last_modified_time while keeping step_count STILL behind (2 <= 3, IDLE):
  // scheduleSummaryBehindRetry's db.point() must NOT invalidate the whole DB cache or push a spurious sessions update.
  invalidations = 0
  const pushesBefore = node.all('runtime.sessions').length
  const stBefore = statSync(dbPath)
  upsert({ step_count: 2, last_modified_time: t2 })
  utimesSync(dbPath, stBefore.atime, stBefore.mtime)
  await delay(180)
  assert.equal(invalidations, 0, 'still-behind idle db.point() change must not call db.invalidate()')
  assert.equal(node.all('runtime.sessions').length, pushesBefore, 'still-behind idle db.point() change must not trigger spurious runtime.sessions push')

  // Now advance step_count to 4 (> lagMaxStep 3) in the same mtime tick -> must invalidate once and refresh cleanly.
  writeFileSync(fullFile, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'A1', input_tokens: 50000, output_tokens: 100 },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: 'Q2' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t2, content: 'A2', input_tokens: 70000, output_tokens: 150 },
  ].map(line).join(''))
  upsert({ step_count: 4, last_modified_time: t3 })
  utimesSync(dbPath, stBefore.atime, stBefore.mtime)

  await until('catch-up invalidates and refreshes context_tokens', () =>
    rowOf()?.status === 'done' && rowOf()?.context_tokens === 70000 && runtime._debugStats().summaryLagTimerCount === 0, 5_000)
  assert.ok(invalidations >= 1, 'genuine step_count catch-up must invalidate summary cache')
  t.diagnostic(`summary_behind still-behind invalidations=0, catch-up invalidations=${invalidations}`)
})

test('summary_behind with confirmed .persona-turn-completion never flickers to unknown while cutChecks is in flight', { timeout: 20_000 }, async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-cutcheck-done-'))
  const agyDir = join(home, 'agy')
  const rawId = '44444444-5555-4666-8777-888888888881'
  const sid = `agy-${rawId}`
  const brainDir = join(agyDir, 'brain', rawId)
  const logsDir = join(brainDir, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })

  const ts = '2026-12-01T10:00:00Z'
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: ts, content: 'Q1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: ts, content: 'A1' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: ts, content: 'Q2' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: ts, content: 'A2' },
  ]
  writeFileSync(join(logsDir, 'transcript_full.jsonl'), steps.map(line).join(''))

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(rawId, 'CASCADE_RUN_STATUS_IDLE', 4, 'CutCheck Done', '[]', ts)

  const gateFile = join(home, 'release-cutcheck')
  const startedFile = join(home, 'cutcheck-started')
  const fakeScript = join(home, 'fake-agy-cut.mjs')
  writeFileSync(fakeScript, `
import { existsSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const logFile = process.argv[process.argv.indexOf('--log-file') + 1]
const send = (m) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...m }) + '\\n')
const server = createServer(async (req, res) => {
  for await (const _ of req) {}
  if (req.url.endsWith('/GetCascadeTrajectory')) {
    writeFileSync(${JSON.stringify(startedFile)}, '1')
    while (!existsSync(${JSON.stringify(gateFile)})) await new Promise((r) => setTimeout(r, 15))
    res.end(JSON.stringify({ status: 'CASCADE_RUN_STATUS_IDLE', trajectory: { cascadeId: ${JSON.stringify(rawId)}, steps: [] } }))
    return
  }
  res.writeHead(404).end('{}')
})
await new Promise((r) => server.listen(0, '127.0.0.1', r))
writeFileSync(logFile, 'Language server listening on random port at ' + server.address().port + ' for HTTP\\n')
createInterface({ input: process.stdin }).on('line', (l) => {
  const req = JSON.parse(l)
  if (req.id !== undefined) send({ id: req.id, result: {} })
})
`)

  const { createAgyRuntime } = await import('./fast-timing.mjs')
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home,
    agyDir,
    agyBin: process.execPath,
    agyArgs: [fakeScript],
    socketPath: node.path,
    cutWaitMs: 0,
    orphanSweep: false,
    log: () => {},
  })
  t.after(async () => {
    writeFileSync(gateFile, '1')
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  const rowOf = () => node.last('runtime.sessions')?.sessions.find((r) => r.session_id === sid)
  await until('baseline done listed', () => rowOf()?.status === 'done', 10_000)

  // Write confirmed .persona-turn-completion marker for step 3 ("A2"), then drop summary step_count to 2 (summary_behind).
  const initialItems = await node.peer.call('session.items', { session_id: sid, limit: 10 })
  const history = String(initialItems.history).replace(/:projected:[0-9a-f]{8}$/, '')
  writeFileSync(join(brainDir, '.persona-turn-completion'), createHash('sha256').update(`${history}|3|A2`).digest('hex'))
  db.prepare('UPDATE conversation_summaries SET step_count = 2 WHERE conversation_id = ?').run(rawId)

  // Trigger maybeReconcileNativeCut (cutChecks in flight) via session.items while GetCascadeTrajectory is held open.
  await node.peer.call('session.items', { session_id: sid, limit: 10 })
  await until('GetCascadeTrajectory in flight', () => fs.existsSync(startedFile), 10_000)

  // Refresh listSessions() while cutChecks.has(rawId) is true: status MUST stay 'done' (no oscillation to 'unknown').
  const before = node.all('runtime.sessions').length
  await node.peer.call('session.rename', { session_id: sid, title: 'During CutCheck' })
  await until('list refreshed during cutCheck', () => node.all('runtime.sessions').length > before)
  assert.equal(rowOf().status, 'done', 'confirmed .persona-turn-completion must stay done while cutChecks is in flight')

  writeFileSync(gateFile, '1')
  await delay(100)
  const allStatuses = node.all('runtime.sessions')
    .map((ev) => ev.sessions.find((s) => s.session_id === sid)?.status)
    .filter(Boolean)
  assert.equal(allStatuses.includes('unknown'), false, `must never oscillate to unknown: ${JSON.stringify(allStatuses)}`)
})

test('small-file 16 MiB quota never causes 128-entry count lockout or tier inversion in transcriptCache, itemsCache, or weight updates', { timeout: 30_000 }, async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'agy-cache-lockout-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const makeFixture = (name, targetBytes, stepPadLen = 1000) => {
    const dir = join(root, name)
    const logs = join(dir, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    const pad = 'm'.repeat(stepPadLen)
    const count = Math.max(2, Math.ceil(targetBytes / (stepPadLen + 120)))
    writeBulkSteps(file, count, (i) => line(makeStep(i, `${name}-${i}-${pad}`)))
    return { dir, file, size: statSync(file).size }
  }

  const {
    readTranscript,
    hasCachedTranscript,
    protectBrainDir,
    stepsToItems,
    lookupCachedItem,
    releaseColdTranscriptCaches,
  } = await import('../lib/map.js')

  // (a) 128 cold small sessions (~50 KiB each, ~6.4 MiB total <= 16 MiB) fill MAX_CACHED_TRANSCRIPTS & MAX_ITEMS_CACHE.
  const coldSmalls = []
  for (let i = 0; i < 128; i++) {
    const fx = makeFixture(`small-${i}`, 50 * 1024, 900)
    coldSmalls.push(fx)
    const tr = readTranscript(fx.dir, true)
    stepsToItems(tr.steps, {
      brainDir: fx.dir,
      full: false,
      includeMedia: false,
      cacheSlot: `${fx.dir}|0|0`,
      cacheKey: `${fx.dir}|0|0|h${i}`,
    })
  }
  t.after(() => {
    for (const fx of coldSmalls) releaseColdTranscriptCaches(fx.dir, 0)
  })

  // Incoming watched (tier 3) >8 MiB session MUST enter both transcriptCache and itemsCache without 128-count lockout.
  const watchedLarge = makeFixture('watched-large-10m', 10 * 1024 * 1024, 4000)
  await delay(40) // outside the 25ms sub-second racy verification window
  protectBrainDir(watchedLarge.dir, true)
  t.after(() => {
    protectBrainDir(watchedLarge.dir, false)
    releaseColdTranscriptCaches(watchedLarge.dir, 0)
  })
  const meter = installTranscriptReadMeter(t, root)
  const watchedTr = readTranscript(watchedLarge.dir, true)
  assert.equal(hasCachedTranscript(watchedLarge.file), true, 'watched large transcript must not be locked out by 128 cold small entries')
  meter.reset()
  assert.strictEqual(readTranscript(watchedLarge.dir, true), watchedTr, 're-reading watched large transcript must hit cache')
  assert.equal(meter.stats.bytesRead, 0)

  const watchedKey = `${watchedLarge.dir}|0|0|h-watched`
  const watchedMapped = stepsToItems(watchedTr.steps, {
    brainDir: watchedLarge.dir,
    full: false,
    includeMedia: false,
    cacheSlot: `${watchedLarge.dir}|0|0`,
    cacheKey: watchedKey,
  })
  const firstId = watchedMapped.items[0].id
  assert.ok(
    lookupCachedItem(watchedKey, watchedTr.steps, firstId, watchedTr.steps.length, false),
    'watched large itemsCache snapshot must not be locked out by 128 cold small entries',
  )

  // Incoming ordinary (tier 1) >8 MiB session must ALSO enter cache when bytes/weight fit and only count === 128.
  const ordinaryLarge = makeFixture('ordinary-large-10m', 10 * 1024 * 1024, 4000)
  t.after(() => releaseColdTranscriptCaches(ordinaryLarge.dir, 0))
  readTranscript(ordinaryLarge.dir, true)
  assert.equal(hasCachedTranscript(ordinaryLarge.file), true, 'ordinary large transcript must evict 1 oldest small entry when only count is full')

  // (b) 15 MiB of cold small itemsCache entries (<= 16 MiB quota) must NEVER block a ~52 MiB watched (tier 3) itemsCache snapshot (15 + 52 > 64 MiB cap).
  for (const fx of coldSmalls) releaseColdTranscriptCaches(fx.dir, 0)
  releaseColdTranscriptCaches(ordinaryLarge.dir, 0)
  protectBrainDir(watchedLarge.dir, false)
  releaseColdTranscriptCaches(watchedLarge.dir, 0)

  const fifteenMiBCold = []
  for (let i = 0; i < 15; i++) {
    const dir = join(root, `cold-1m-${i}`)
    mkdirSync(dir, { recursive: true })
    fifteenMiBCold.push(dir)
    const steps = Array.from({ length: 120 }, (_, j) => makeStep(j, 'c'.repeat(4200)))
    stepsToItems(steps, {
      brainDir: dir,
      full: false,
      includeMedia: false,
      cacheSlot: `${dir}|0|0`,
      cacheKey: `${dir}|0|0|c${i}`,
    })
  }
  t.after(() => {
    for (const dir of fifteenMiBCold) releaseColdTranscriptCaches(dir, 0)
  })

  const watched52Dir = join(root, 'watched-52m-items')
  mkdirSync(watched52Dir, { recursive: true })
  protectBrainDir(watched52Dir, true)
  t.after(() => {
    protectBrainDir(watched52Dir, false)
    releaseColdTranscriptCaches(watched52Dir, 0)
  })
  // ~52 MiB itemsCache weight (each step item text ~26 KiB JS weight * ~1000 steps ≈ 52 MiB UTF-16 bytes, <= 64 MiB protected cap).
  const watched52Steps = Array.from({ length: 1000 }, (_, j) => makeStep(j, 'w'.repeat(26_000)))
  const watched52Key = `${watched52Dir}|0|0|w52`
  const watched52Mapped = stepsToItems(watched52Steps, {
    brainDir: watched52Dir,
    full: false,
    includeMedia: false,
    cacheSlot: `${watched52Dir}|0|0`,
    cacheKey: watched52Key,
  })
  assert.ok(
    lookupCachedItem(watched52Key, watched52Steps, watched52Mapped.items[0].id, watched52Steps.length, false),
    '52 MiB watched itemsCache snapshot must evict 15 MiB cold small entries rather than suffering tier inversion',
  )

  // (c) updateTranscriptCacheWeight on a growing watched (tier 3) >8 MiB transcript must evict cold small entries
  // instead of evicting itself or another watched entry when total weight crosses 256 MiB.
  const coldWeightSmalls = []
  for (let i = 0; i < 12; i++) {
    const dir = join(root, `cw-small-${i}`)
    const logs = join(dir, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    // ~1.0 MiB raw (<= 2 MiB small), ~3.5 MiB weight each -> ~12 MiB raw / ~42 MiB weight (<= 16 MiB / 48 MiB quota).
    writeBulkSteps(file, 12_000, (j) => `{"step_index":${j},"type":"GENERIC","content":"${'s'.repeat(40)}"}\n`)
    coldWeightSmalls.push({ dir, file })
    readTranscript(dir, true)
  }
  t.after(() => {
    for (const fx of coldWeightSmalls) releaseColdTranscriptCaches(fx.dir, 0)
  })
  const makeWatchedHeavy = (name, stepsCount) => {
    const dir = join(root, name)
    const logs = join(dir, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    writeBulkSteps(file, stepsCount, (j) => `{"step_index":${j},"c":"1234567890"}\n`)
    protectBrainDir(dir, true)
    t.after(() => {
      protectBrainDir(dir, false)
      releaseColdTranscriptCaches(dir, 0)
    })
    return { dir, file }
  }
  // ~10.5 MiB raw (> 8 MiB large), ~105 MiB weight each; combined ~210 MiB + 42 MiB cold smalls = ~252 MiB (< 256 MiB).
  const wHeavy1 = makeWatchedHeavy('w-heavy-1', 350_000)
  const wHeavy2 = makeWatchedHeavy('w-heavy-2', 350_000)
  readTranscript(wHeavy1.dir, true)
  readTranscript(wHeavy2.dir, true)
  assert.equal(hasCachedTranscript(wHeavy1.file), true)
  assert.equal(hasCachedTranscript(wHeavy2.file), true)
  // Appending 25k steps (~7.5 MiB weight) pushes total weight past 256 MiB via updateTranscriptCacheWeight.
  const appendChunk = Array.from({ length: 25_000 }, (_, k) => `{"step_index":${350_000 + k},"c":"1234567890"}\n`).join('')
  appendFileSync(wHeavy2.file, appendChunk)
  readTranscript(wHeavy2.dir, true)
  assert.equal(hasCachedTranscript(wHeavy2.file), true, 'growing watched >8 MiB transcript must not self-evict in updateTranscriptCacheWeight')
  assert.equal(hasCachedTranscript(wHeavy1.file), true, 'growing watched >8 MiB transcript must evict cold small entries before touching sibling watched entries')
  t.diagnostic('128-entry count lockout, 15 MiB cold vs 52 MiB watched itemsCache, and updateTranscriptCacheWeight tier-inversion checks passed')
})
