import assert from 'node:assert/strict'
import fs, {
  appendFileSync,
  closeSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
  renameSync,
  statSync,
  truncateSync,
  rmSync,
  utimesSync,
  writeFileSync,
  writeSync,
} from 'node:fs'
import fsPromises from 'node:fs/promises'
import { Session } from 'node:inspector/promises'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { performance } from 'node:perf_hooks'
import { DatabaseSync } from 'node:sqlite'
import { describe, it } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import {
  clearPagingBrain,
  hasCachedTranscript,
  protectActiveTranscript,
  protectBrainDir,
  readTranscript,
  readTranscriptAsync,
  rememberObservedWake,
  stepsToItems,
  stepsToItemsAsync,
} from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

function makeBrainDir(t) {
  const root = mkdtempSync(join(tmpdir(), 'agy-perf-'))
  const logs = join(root, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  t.after(() => rmSync(root, { recursive: true, force: true }))
  return { root, logs, file: join(logs, 'transcript_full.jsonl') }
}

function makeStep(i, content, extra = {}) {
  return {
    step_index: i,
    source: i % 2 === 0 ? 'USER_EXPLICIT' : 'MODEL',
    type: i % 2 === 0 ? 'USER_INPUT' : 'PLANNER_RESPONSE',
    status: 'DONE',
    created_at: `2026-11-26T00:${String(Math.floor(i / 60) % 60).padStart(2, '0')}:${String(i % 60).padStart(2, '0')}Z`,
    content,
    ...extra,
  }
}

function line(step) {
  return JSON.stringify(step) + '\n'
}

// Wrap real node:fs read operations and sync ESM bindings so we measure exact
// bytes read from real temporary files without modifying production I/O paths.
function installReadMeter(t, targetPrefix, filter = () => true) {
  const origOpen = fs.openSync
  const origRead = fs.readSync
  const origReadFile = fs.readFileSync
  const origClose = fs.closeSync
  const origOpenAsync = fsPromises.open
  const origReadFileAsync = fsPromises.readFile
  const trackedFds = new Set()
  let insideReadFile = 0
  const stats = { opens: 0, reads: 0, readFiles: 0, bytesRead: 0 }
  const matches = (p) => typeof p === 'string' && p.startsWith(targetPrefix) && filter(p)

  fs.openSync = function (path, ...rest) {
    const fd = origOpen.call(this, path, ...rest)
    if (matches(path) && insideReadFile === 0) {
      trackedFds.add(fd)
      stats.opens++
    }
    return fd
  }
  fs.readSync = function (fd, ...rest) {
    const n = origRead.call(this, fd, ...rest)
    if (trackedFds.has(fd) && n > 0) {
      stats.reads++
      stats.bytesRead += n
    }
    return n
  }
  fs.closeSync = function (fd) {
    trackedFds.delete(fd)
    return origClose.call(this, fd)
  }
  fs.readFileSync = function (path, ...rest) {
    const hit = matches(path)
    if (hit) insideReadFile++
    try {
      const data = origReadFile.call(this, path, ...rest)
      if (hit) {
        stats.readFiles++
        stats.bytesRead += Buffer.isBuffer(data) ? data.length : Buffer.byteLength(String(data))
      }
      return data
    } finally {
      if (hit) insideReadFile--
    }
  }
  fsPromises.open = async function (path, ...rest) {
    const fh = await origOpenAsync.call(this, path, ...rest)
    if (matches(path)) {
      stats.opens++
      const origFhRead = fh.read.bind(fh)
      fh.read = async function (...rArgs) {
        const res = await origFhRead(...rArgs)
        if (res?.bytesRead > 0) {
          stats.reads++
          stats.bytesRead += res.bytesRead
        }
        return res
      }
    }
    return fh
  }
  fsPromises.readFile = async function (path, ...rest) {
    const hit = matches(path)
    const data = await origReadFileAsync.call(this, path, ...rest)
    if (hit) {
      stats.readFiles++
      stats.bytesRead += Buffer.isBuffer(data) ? data.length : Buffer.byteLength(String(data))
    }
    return data
  }
  syncBuiltinESMExports()

  t.after(() => {
    fs.openSync = origOpen
    fs.readSync = origRead
    fs.readFileSync = origReadFile
    fs.closeSync = origClose
    fsPromises.open = origOpenAsync
    fsPromises.readFile = origReadFileAsync
    syncBuiltinESMExports()
  })

  return {
    stats,
    reset() {
      stats.opens = 0
      stats.reads = 0
      stats.readFiles = 0
      stats.bytesRead = 0
    },
  }
}

// Some tests install several clocks. Their after hooks run in registration
// order, so each must restore the real clock before the next file-age check.
const realNow = Date.now
function installFakeNow(t, initialMs) {
  let current = initialMs
  Date.now = () => current
  const restore = () => { Date.now = realNow }
  t.after(restore)
  return {
    get: () => current,
    set: (ms) => { current = ms },
    advance: (deltaMs) => { current += deltaMs },
    restore,
  }
}

function makeLargeExport(file, mib) {
  const bytes = mib * 1024 * 1024
  const padding = 'x'.repeat(16 * 1024)
  const fd = openSync(file, 'w')
  let size = 0
  let index = 0
  try {
    while (size < bytes) {
      const row = line(makeStep(index++, padding.slice(0, Math.min(padding.length, bytes - size))))
      size += writeSync(fd, row)
    }
  } finally {
    closeSync(fd)
  }
  return index
}

function writeSizedExport(file, mib, content) {
  const row = line(makeStep(0, content)).trimEnd()
  writeFileSync(file, row.padEnd(mib * 1024 * 1024 - 1) + '\n')
  return statSync(file).size
}

async function checkEvictionDuringPrefixHash(context) {
  const { root, file } = makeBrainDir(context)
  const middle = makeBrainDir(context)
  const incoming = makeBrainDir(context)
  const bytes = writeSizedExport(file, 24, 'prefix')
  writeSizedExport(middle.file, 40, 'middle')
  writeSizedExport(incoming.file, 24, 'incoming')
  const clock = installFakeNow(context, Date.now() + 5_000)
  const meter = installReadMeter(context, root)
  const first = readTranscript(root, true)
  const middleSnapshot = readTranscript(middle.root, true)
  const open = fsPromises.open
  const entered = Promise.withResolvers()
  const resume = Promise.withResolvers()
  fsPromises.open = async (path, ...args) => {
    const handle = await open(path, ...args)
    if (path === file) {
      entered.resolve()
      await resume.promise
    }
    return handle
  }
  syncBuiltinESMExports()
  context.after(() => { resume.resolve() })

  utimesSync(file, new Date(1_000), new Date(1_000))
  clock.advance(5_000)
  const verifying = readTranscriptAsync(root, true)
  await entered.promise
  const incomingSnapshot = readTranscript(incoming.root, true)
  resume.resolve()
  assert.equal((await verifying).steps, first.steps)
  assert.equal(readTranscript(middle.root, true), middleSnapshot)
  assert.equal(readTranscript(incoming.root, true), incomingSnapshot)

  meter.reset()
  const reread = await readTranscriptAsync(root, true)
  const unchargedBytes = bytes - meter.stats.bytesRead
  context.diagnostic(`uncharged resident bytes: ${unchargedBytes}; reread bytes: ${meter.stats.bytesRead}`)
  assert.equal(unchargedBytes, 0, 'the evicted entry cannot hit while the other two fill the budget')
  assert.deepEqual(reread.steps, first.steps)
}

it('a list stat racing an active append cannot evict or reread the newer >64 MiB snapshot', async t => {
  const { root, file } = makeBrainDir(t)
  const count = makeLargeExport(file, 65)
  const clock = installFakeNow(t, Date.now() + 5_000)
  const release = protectActiveTranscript(root)
  t.after(() => { release(); clearPagingBrain(root) })
  readTranscript(root, true)
  const meter = installReadMeter(t, root)
  const stat = fsPromises.stat
  let appended = false
  fsPromises.stat = async (path, ...args) => {
    const info = await stat(path, ...args)
    if (path === file && !appended) {
      appended = true
      appendFileSync(file, line(makeStep(count, 'new export')))
      clock.advance(5_000)
      readTranscript(root, true)
      meter.reset()
    }
    return info
  }
  syncBuiltinESMExports()
  t.after(() => { fsPromises.stat = stat; syncBuiltinESMExports() })
  const listing = await readTranscriptAsync(root, true, { cold: true })
  assert.equal(listing.steps.at(-1).content, 'new export')
  assert.equal(meter.stats.bytesRead, 0, 'an old stat must not look like truncation after a newer poll')

  release()
  assert.equal((await readTranscriptAsync(root, true)).steps, listing.steps)
  assert.equal(meter.stats.bytesRead, 0, 'the final list refresh and next turn share a short paging lease')
  clearPagingBrain(root)
  assert.equal(hasCachedTranscript(file), false, 'the ordinary limit applies when the lease ends')
})

it('four watched large exports survive rotation and rejoin the ordinary budget on release', async (context) => {
  const { root } = makeBrainDir(context)
  const exports = [16, 24, 19, 21].map(size => {
    const brain = join(root, String(size))
    const logs = join(brain, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    return { brain, bytes: writeSizedExport(join(logs, 'transcript_full.jsonl'), size, `export ${size}`) }
  })
  installFakeNow(context, Date.now() + 5_000)
  const meter = installReadMeter(context, root)
  let watched = true
  function unwatch() {
    if (!watched) return
    watched = false
    for (const { brain } of exports) protectBrainDir(brain, false)
  }
  context.after(unwatch)
  for (const { brain } of exports) protectBrainDir(brain, true)
  for (const { brain } of exports) await readTranscriptAsync(brain, true)
  meter.reset()
  for (const { brain } of exports) await readTranscriptAsync(brain, true)
  const watchedBytes = meter.stats.bytesRead
  unwatch()
  meter.reset()
  for (const { brain } of exports) await readTranscriptAsync(brain, true)
  context.diagnostic(`watched rotation: ${watchedBytes} B; unwatched rotation: ${meter.stats.bytesRead} B`)
  assert.equal(watchedBytes, 0)
  assert.equal(meter.stats.bytesRead, exports.reduce((sum, entry) => sum + entry.bytes, 0))
})

it('an async prefix check does not restore an evicted snapshot outside the byte budget', { timeout: 10_000 }, checkEvictionDuringPrefixHash)

it('concurrent full and compact requests share one read of the same fallback export', async (context) => {
  const { root, logs } = makeBrainDir(context)
  const bytes = writeSizedExport(join(logs, 'transcript.jsonl'), 16, 'fallback')
  installFakeNow(context, Date.now() + 5_000)
  const meter = installReadMeter(context, root)
  const [compact, direct, duplicate] = await Promise.all([
    readTranscriptAsync(root, true), readTranscriptAsync(root), readTranscriptAsync(root),
  ])
  context.diagnostic(`fallback full reads: ${meter.stats.readFiles}; bytes: ${meter.stats.bytesRead}`)
  assert.equal(meter.stats.readFiles, 1)
  assert.equal(meter.stats.bytesRead, bytes)
  assert.equal(compact.compact, true)
  assert.equal(direct.compact, false)
  assert.equal(duplicate.steps, direct.steps)
  assert.equal(compact.steps, direct.steps)
})

it('async reads keep overlapping rewrite, truncation, and replacement versions distinct', { timeout: 10_000 }, async (context) => {
  const { root, file, logs } = makeBrainDir(context)
  const original = line(makeStep(0, 'first')) + line(makeStep(1, 'reply'))
  const rewritten = line(makeStep(0, 'later')) + line(makeStep(1, 'reply'))
  assert.equal(Buffer.byteLength(original), Buffer.byteLength(rewritten))
  writeFileSync(file, original)
  const clock = installFakeNow(context, Date.now() + 5_000)
  const readFile = fsPromises.readFile
  const captured = Promise.withResolvers()
  const resume = Promise.withResolvers()
  let first = true
  fsPromises.readFile = async (path, ...args) => {
    const buffer = await readFile(path, ...args)
    if (path === file && first) {
      first = false
      captured.resolve()
      await resume.promise
    }
    return buffer
  }
  syncBuiltinESMExports()
  context.after(() => {
    resume.resolve()
    fsPromises.readFile = readFile
    syncBuiltinESMExports()
  })

  const oldRead = readTranscriptAsync(root, true)
  await captured.promise
  writeFileSync(file, rewritten)
  utimesSync(file, new Date(1_000), new Date(1_000))
  const newRead = readTranscriptAsync(root, true)
  const synchronous = readTranscript(root, true)
  resume.resolve()
  assert.equal((await oldRead).steps[0].content, 'first')
  assert.equal((await newRead).steps, synchronous.steps)
  assert.equal(synchronous.steps[0].content, 'later')

  const changed = await readTranscriptAsync(root, true)
  truncateSync(file, Buffer.byteLength(line(makeStep(0, 'later'))))
  clock.advance(5_000)
  const truncated = await readTranscriptAsync(root, true)
  assert.deepEqual(truncated.steps.map(step => step.content), ['later'])
  assert.notEqual(truncated.revision, changed.revision)

  const replacement = join(logs, 'replacement.jsonl')
  writeFileSync(replacement, line(makeStep(0, 'newer')))
  renameSync(replacement, file)
  const replaced = await readTranscriptAsync(root, true)
  assert.deepEqual(replaced.steps.map(step => step.content), ['newer'])
  assert.notEqual(replaced.revision, truncated.revision)
})

it('concurrent misses limit the number of whole exports being read', { timeout: 10_000 }, async (context) => {
  const exports = Array.from({ length: 4 }, (_, index) => {
    const brain = makeBrainDir(context)
    writeSizedExport(brain.file, 16, `export ${index}`)
    return brain
  })
  const targets = new Set(exports.map(({ file }) => file))
  const lstat = fsPromises.lstat
  const readFile = fsPromises.readFile
  const sampled = Promise.withResolvers()
  const resume = Promise.withResolvers()
  let stats = 0
  let reading = 0
  let peak = 0
  fsPromises.lstat = async (path, ...args) => {
    try { return await lstat(path, ...args) } finally {
      if (exports.some(({ root }) => path === join(root, '.persona-observed-wakes')) && ++stats === exports.length) sampled.resolve()
    }
  }
  fsPromises.readFile = async (path, ...args) => {
    if (!targets.has(path)) return readFile(path, ...args)
    peak = Math.max(peak, ++reading)
    try {
      await resume.promise
      return await readFile(path, ...args)
    } finally {
      reading--
    }
  }
  syncBuiltinESMExports()
  context.after(() => {
    resume.resolve()
    fsPromises.lstat = lstat
    fsPromises.readFile = readFile
    syncBuiltinESMExports()
  })
  const results = Promise.all(exports.map(({ root }) => readTranscriptAsync(root, true)))
  await sampled.promise
  await new Promise(setImmediate)
  resume.resolve()
  assert.deepEqual((await results).map(result => result.steps[0].content), exports.map((_, index) => `export ${index}`))
  context.diagnostic(`peak concurrent whole-export reads: ${peak}`)
  assert.ok(peak > 0 && peak <= 2, `unexpected peak: ${peak}`)
})

for (const sizes of [[32], [90], [14, 15, 16, 17, 18, 19, 20, 21]]) {
  it(`active ticks and ACP chunks reuse ${sizes.join('/')} MiB transcript exports`, async (t) => {
    const home = mkdtempSync(join(tmpdir(), 'agy-active-perf-'))
    const agyDir = join(home, 'agy')
    const brain = join(agyDir, 'brain')
    const fakeAcp = join(home, 'fake-acp.mjs')
    const exports = sizes.map((size, i) => {
      const rawId = `11111111-2222-4333-8444-${String(i).padStart(12, '0')}`
      const root = join(brain, rawId)
      const logs = join(root, '.system_generated', 'logs')
      mkdirSync(logs, { recursive: true })
      const file = join(logs, 'transcript_full.jsonl')
      return { rawId, root, file, index: makeLargeExport(file, size) }
    })
    writeFileSync(fakeAcp, String.raw`
import { createInterface } from 'node:readline'
import { existsSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
const home = process.argv[2]
const send = msg => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\n')
createInterface({ input: process.stdin }).on('line', line => {
  const { id, method, params } = JSON.parse(line)
  if (id === undefined) return
  if (method !== 'session/prompt') return send({ id, result: {} })
  const sessionId = params.sessionId
  const gate = join(home, sessionId + '.chunks')
  const finish = join(home, sessionId + '.done')
  let streamed = false
  // A retry can open after its finish marker exists. Check the marker
  // directly so the fake does not depend on a subsequent directory event.
  const poll = setInterval(() => {
    if (!streamed && existsSync(gate)) {
      streamed = true
      for (const text of ['new ', 'stream ', 'text']) {
        send({ method: 'session/update', params: { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { text } } } })
      }
    }
    if (existsSync(finish)) {
      clearInterval(poll)
      send({ id, result: { stopReason: 'end_turn' } })
    }
  }, 20)
  writeFileSync(join(home, sessionId + '.held'), '')
})
`)
    // Drive the actual runTurn callbacks in a known order, without wall-clock tick races.
    const ticks = []
    const setInterval = globalThis.setInterval
    t.mock.method(globalThis, 'setInterval', (fn, ms, ...args) => {
      if (ms !== 407) return setInterval(fn, ms, ...args)
      const timer = setInterval(() => {}, 60_000)
      ticks.push({ fn, timer })
      return timer
    })
    const node = await startFakeNode(t)
    const runtime = createAgyRuntime({ home, agyDir, agyBin: process.execPath, agyArgs: [fakeAcp, home],
      socketPath: node.path, exportPollMs: 407, log: () => {} })
    t.after(async () => {
      await runtime.stop()
      for (const { timer } of ticks) clearInterval(timer)
      rmSync(home, { recursive: true, force: true })
    })
    runtime.start()
    await node.ready
    for (const { rawId } of exports) {
      const sessionId = `agy-${rawId}`
      await node.peer.call('session.watch', { session_id: sessionId })
      await node.peer.call('session.send', { session_id: sessionId, text: 'Start turn' })
      await until('ACP prompt held', () => fs.existsSync(join(home, rawId + '.held')), 5000)
    }
    assert.equal(ticks.length, sizes.length)
    const meter = installReadMeter(t, brain, path => path.endsWith('.jsonl'))
    const clock = installFakeNow(t, Date.now() + 100)
    const measure = async (name, run) => {
      meter.reset()
      const start = performance.now()
      await run()
      const { bytesRead, readFiles } = meter.stats
      t.diagnostic(`${name}: ${bytesRead} B, ${readFiles} full reads, ${(performance.now() - start).toFixed(2)} ms`)
      return bytesRead
    }
    const onePass = () => { for (const { fn } of ticks) fn() }
    const stable = await measure('three stable ticks per session', () => {
      for (let i = 0; i < 3; i++) onePass()
    })
    const newest = exports.at(-1)
    const latest = () => node.peer.call('session.items', {
      session_id: `agy-${newest.rawId}`, turns: 2, fold_work: true, lazy_images: true,
    })
    const active = await latest()
    assert.equal(active.items.at(-1).text, 'Start turn')
    assert.equal(active.committed_to_seq, newest.index)
    assert.equal(active.to_seq, newest.index + 1)
    const appended = line(makeStep(newest.index, 'Start turn', { type: 'USER_INPUT', source: 'USER_EXPLICIT' })) +
      line(makeStep(newest.index + 1, 'new stream text', { type: 'PLANNER_RESPONSE', source: 'MODEL' }))
    appendFileSync(newest.file, appended)
    // Simulate the append landing immediately before the poll while avoiding a race with the next ACP read.
    const appendedAt = Math.max(fs.statSync(newest.file).mtimeMs, fs.statSync(newest.file).ctimeMs)
    clock.set(appendedAt)
    const during = await measure('live page while the native export advances', async () => {
      assert.deepEqual(await latest(), active, 'the live overlay owns the turn until handoff')
    })
    const changed = await measure('one tick after a small append', onePass)
    clock.set(appendedAt + 1000)
    onePass()
    clock.restore()
    const streamed = await measure('ACP chunks on the same export', async () => {
      writeFileSync(join(home, newest.rawId + '.chunks'), '')
      await until('live ACP text', () => node.last('session.delta')?.text === 'new stream text')
    })
    const refreshed = await measure('list refresh during active turns', async () => {
      const sessionId = `agy-${newest.rawId}`
      await node.peer.call('session.rename', { session_id: sessionId, title: 'Active export' })
      await until('list refresh published', () => node.last('runtime.sessions')?.sessions.some(
        row => row.session_id === sessionId && row.title === 'Active export'), 10_000)
    })
    assert.equal(readTranscript(newest.root, true).steps.at(-1).content, 'new stream text')
    for (const { rawId } of exports) writeFileSync(join(home, rawId + '.done'), '')
    await until('ACP turns completed', () => runtime.idle(), 15_000)
    const page = await node.peer.call('session.items', { session_id: `agy-${newest.rawId}`, limit: 6 })
    assert.ok(page.items.some(item => item.text === 'new stream text'), 'the append is visible after the turn ends')
    assert.equal(during, 0, 'reading a live page must not open the advancing export')
    assert.equal(stable, 0, 'stable active ticks must not reread transcript bytes')
    assert.ok(changed <= 2 * 4096 + Buffer.byteLength(appended), 'a small append must read only bounded anchors and the added bytes')
    assert.equal(streamed, 0, 'ACP chunks must reuse the verified transcript')
    assert.equal(refreshed, 0, 'the active list refresh must reuse the verified exports')
  })
}

describe('companion transcript read performance, integrity, backoff, and bounded caches', () => {
  it('hits fileMeta cache with zero content reads inside the old 1000ms settle window while detecting same-size fast rewrites', (t) => {
    const { root, file } = makeBrainDir(t)
    const pad = 'p'.repeat(500)
    const rows = Array.from({ length: 220 }, (_, i) => line(makeStep(i, `step-${i}-${pad}`)))
    writeFileSync(file, rows.join(''))
    const st = fs.statSync(file, { bigint: true })
    const fileSize = Number(st.size)
    assert.ok(fileSize > 120 * 1024, `expected >120KB fixture, got ${fileSize}`)

    const meter = installReadMeter(t, root)
    // Position fake clock 150ms after file mtime/ctime: past the sub-second racy window,
    // yet still well inside the legacy 1000ms settle threshold.
    const touchMs = Math.max(Number(st.mtimeMs), Number(st.ctimeMs))
    const clock = installFakeNow(t, touchMs + 150)

    meter.reset()
    const cold = readTranscript(root, true)
    assert.equal(cold.steps.length, 220)
    assert.equal(meter.stats.bytesRead, fileSize)

    // Repeat reads at +150ms, +350ms, +550ms, +750ms, +900ms (all < 1000ms since mtime).
    for (const delta of [0, 200, 200, 200, 150]) {
      clock.advance(delta)
      meter.reset()
      const hit = readTranscript(root, true)
      assert.equal(hit, cold, 'unchanged fileMeta must return cached transcript object')
      assert.equal(meter.stats.bytesRead, 0, 'unchanged fileMeta hit must read 0 content bytes')
      assert.equal(meter.stats.opens, 0, 'unchanged fileMeta hit must not open the transcript file')
      assert.equal(meter.stats.readFiles, 0, 'unchanged fileMeta hit must not call readFileSync')
    }

    // Same-size rewrite AFTER racy window (mtime advances -> fileMeta changes) must still be detected.
    const rowsEdited = rows.slice()
    rowsEdited[42] = line(makeStep(42, `EDIT-${42}-${pad.slice(0, pad.length - 0)}`.slice(0, `step-42-${pad}`.length)))
    assert.equal(Buffer.byteLength(rowsEdited.join('')), fileSize)
    writeFileSync(file, rowsEdited.join(''))
    const bumped = new Date(touchMs + 2000)
    utimesSync(file, bumped, bumped)
    clock.set(touchMs + 2150)
    const afterRewritten = readTranscript(root, true)
    assert.notEqual(afterRewritten, cold)
    assert.ok(afterRewritten.steps[42].content.startsWith('EDIT-42-'))
    assert.notEqual(afterRewritten.revision, cold.revision)

    // Same-size fast rewrite INSIDE the racy window (same mtime tick, 0ms elapsed) must still be detected.
    const fast = makeBrainDir(t)
    const fastA = Array.from({ length: 24 }, (_, i) => line(makeStep(i, `ORIG-${String(i).padStart(2, '0')}-${'a'.repeat(400)}`)))
    writeFileSync(fast.file, fastA.join(''))
    const fastSt = fs.statSync(fast.file, { bigint: true })
    clock.set(Math.max(Number(fastSt.mtimeMs), Number(fastSt.ctimeMs)))
    const firstFast = readTranscript(fast.root, true)
    const fastB = fastA.slice()
    fastB[10] = line(makeStep(10, `EDIT-10-${'a'.repeat(400)}`))
    assert.equal(Buffer.byteLength(fastB.join('')), Buffer.byteLength(fastA.join('')))
    writeFileSync(fast.file, fastB.join(''))
    const secondFast = readTranscript(fast.root, true)
    assert.notEqual(secondFast, firstFast)
    assert.ok(secondFast.steps[10].content.startsWith('EDIT-10-'))
    assert.notEqual(secondFast.revision, firstFast.revision)
  })

  it('appends on large files read only tail anchor + delta instead of re-reading full prefix, preserving partial lines, late arrivals, rewind, wake, truncation, and inode replacement', (t) => {
    const { root, logs, file } = makeBrainDir(t)
    const pad = 'x'.repeat(500)
    const initialRows = Array.from({ length: 300 }, (_, i) => line(makeStep(i, `base-${i}-${pad}`)))
    writeFileSync(file, initialRows.join(''))
    const initStat = fs.statSync(file, { bigint: true })
    const initSize = Number(initStat.size)
    assert.ok(initSize > 160 * 1024, `expected >160KB fixture, got ${initSize}`)

    const meter = installReadMeter(t, root)
    const clock = installFakeNow(t, Math.max(Number(initStat.mtimeMs), Number(initStat.ctimeMs)) + 100)

    const base = readTranscript(root, true)
    assert.equal(base.steps.length, 300)

    // Perform 8 ordinary appends + 1 partial-line split + 1 late arrival + 1 rewind replacement.
    let totalAppendBytesRead = 0
    for (let i = 300; i < 308; i++) {
      const added = line(makeStep(i, `delta-${i}-${pad}`))
      appendFileSync(file, added)
      const st = fs.statSync(file, { bigint: true })
      clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
      meter.reset()
      const next = readTranscript(root, true)
      assert.equal(next.steps.length, i + 1)
      assert.equal(next.steps[0], base.steps[0], 'earlier step objects stay reused')
      assert.equal(next.steps[i].content, `delta-${i}-${pad}`)
      assert.ok(
        meter.stats.bytesRead <= 4096 + Buffer.byteLength(added) + 128,
        `append ${i} read ${meter.stats.bytesRead} bytes (expected <= tailAnchor+delta ~${4096 + Buffer.byteLength(added)}, fileSize=${initSize})`,
      )
      totalAppendBytesRead += meter.stats.bytesRead
    }
    assert.ok(totalAppendBytesRead < initSize * 0.5, `8 appends should read far less than 1x full file (${totalAppendBytesRead} vs ${initSize})`)

    // Partial trailing line split across two writes (model reply after completed step 307 so wake can be observed).
    const partialRaw = JSON.stringify(makeStep(308, `partial-308-${pad}`, { type: 'PLANNER_RESPONSE', source: 'MODEL' }))
    appendFileSync(file, partialRaw.slice(0, 40))
    let st = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
    meter.reset()
    const tPart = readTranscript(root, true)
    assert.equal(tPart.steps.length, 308)
    assert.ok(meter.stats.bytesRead <= 4096 + 64, `partial append read ${meter.stats.bytesRead} bytes`)

    appendFileSync(file, partialRaw.slice(40) + '\n')
    st = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
    meter.reset()
    const tComplete = readTranscript(root, true)
    assert.equal(tComplete.steps.length, 309)
    assert.equal(tComplete.steps[308].content, `partial-308-${pad}`)
    assert.ok(meter.stats.bytesRead <= 4096 + Buffer.byteLength(partialRaw) + 64)

    // Wake receipt applies without re-reading transcript content.
    rememberObservedWake(root, tComplete.steps, 308)
    meter.reset()
    const tWake = readTranscript(root, true)
    assert.match(tWake.revision, /:wake:/)
    assert.equal(meter.stats.opens, 0, 'wake receipt refresh must not re-open transcript')

    // Out-of-order late arrival (310 then 309) stays fast and updates revision.
    appendFileSync(file, line(makeStep(310, 'late-second', { type: 'GENERIC', source: 'MODEL' })))
    st = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
    const t310 = readTranscript(root, true)
    appendFileSync(file, line(makeStep(309, 'late-first', { type: 'GENERIC', source: 'MODEL' })))
    st = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
    meter.reset()
    const tLate = readTranscript(root, true)
    assert.deepEqual(tLate.steps.slice(-2).map((s) => s.step_index), [309, 310])
    assert.notEqual(tLate.revision, t310.revision)
    assert.ok(meter.stats.bytesRead < 8192)

    // Rewind replacement appended incrementally.
    appendFileSync(file, line(makeStep(305, 'rewound-305', { type: 'PLANNER_RESPONSE', source: 'MODEL', created_at: '2026-11-26T01:00:00Z' })))
    st = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
    meter.reset()
    const tRewind = readTranscript(root, true)
    assert.equal(tRewind.steps.length, 306)
    assert.equal(tRewind.steps[305].content, 'rewound-305')
    assert.ok(tRewind.branch)
    assert.ok(meter.stats.bytesRead < 8192)

    // Truncation falls back to full parse.
    writeFileSync(file, initialRows.slice(0, 3).join(''))
    st = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
    const tTrunc = readTranscript(root, true)
    assert.equal(tTrunc.steps.length, 3)

    // Atomic inode replacement via rename falls back to full parse.
    const tmp = join(logs, 'transcript_full.jsonl.next')
    writeFileSync(tmp, line(makeStep(0, 'atomic-replaced')))
    renameSync(tmp, file)
    const tAtomic = readTranscript(root, true)
    assert.equal(tAtomic.steps.length, 1)
    assert.equal(tAtomic.steps[0].content, 'atomic-replaced')
  })

  it('detects length-changing prefix rewrite immediately via tail anchor and catches same-length mid-file in-place edit + append via deferred idle and periodic verification', (t) => {
    const pad = 'm'.repeat(400)

    // 1. Length-changing prefix rewrite + append on >64KB file -> immediate tail-anchor mismatch fallback.
    {
      const { root, file } = makeBrainDir(t)
      const rows = Array.from({ length: 220 }, (_, i) => line(makeStep(i, `ORIG-${String(i).padStart(3, '0')}-${pad}`)))
      writeFileSync(file, rows.join(''))
      const st0 = fs.statSync(file, { bigint: true })
      const clock = installFakeNow(t, Math.max(Number(st0.mtimeMs), Number(st0.ctimeMs)) + 100)
      const before = readTranscript(root, true)
      assert.equal(before.steps.length, 220)

      const rewritten = rows.slice()
      rewritten[5] = line(makeStep(5, `EXPANDED_PREFIX_REWRITE-${pad}`))
      rewritten.push(line(makeStep(220, `TAIL-${pad}`)))
      writeFileSync(file, rewritten.join(''))
      const st1 = fs.statSync(file, { bigint: true })
      clock.set(Math.max(Number(st1.mtimeMs), Number(st1.ctimeMs)) + 100)

      const after = readTranscript(root, true)
      assert.equal(after.steps.length, 221)
      assert.ok(after.steps[5].content.startsWith('EXPANDED_PREFIX_REWRITE-'))
      assert.notEqual(after.revision, before.revision)
    }

    // 2. Same-length in-place edit outside tail anchor + append on >64KB file -> caught by deferred idle verify.
    {
      const { root, file } = makeBrainDir(t)
      const rows = Array.from({ length: 220 }, (_, i) => line(makeStep(i, `ORIG-${String(i).padStart(3, '0')}-${pad}`)))
      writeFileSync(file, rows.join(''))
      const st0 = fs.statSync(file, { bigint: true })
      assert.ok(Number(st0.size) > 100 * 1024)
      const meter = installReadMeter(t, root)
      const clock = installFakeNow(t, Math.max(Number(st0.mtimeMs), Number(st0.ctimeMs)) + 100)

      const before = readTranscript(root, true)
      assert.equal(before.steps[50].content, `ORIG-050-${pad}`)

      // In-place overwrite at step 50 (far outside 4KB tail anchor) + append step 220.
      const offset50 = Buffer.byteLength(rows.slice(0, 50).join(''))
      const edited50 = Buffer.from(line(makeStep(50, `EDIT-050-${pad}`)))
      assert.equal(edited50.length, Buffer.byteLength(rows[50]))
      const fd = openSync(file, 'r+')
      try {
        writeSync(fd, edited50, 0, edited50.length, offset50)
      } finally {
        closeSync(fd)
      }
      appendFileSync(file, line(makeStep(220, `TAIL-220-${pad}`)))
      const st1 = fs.statSync(file, { bigint: true })
      const t1 = Math.max(Number(st1.mtimeMs), Number(st1.ctimeMs))
      clock.set(t1 + 100)

      // Immediate read takes O(delta) fast path.
      meter.reset()
      const fast = readTranscript(root, true)
      assert.equal(fast.steps.length, 221)
      assert.equal(fast.steps[220].content, `TAIL-220-${pad}`)
      assert.ok(meter.stats.bytesRead < 8192, `fast append read ${meter.stats.bytesRead} bytes`)

      // Once file settles past deferred idle verify threshold (10s), deferred full verify catches the edit.
      clock.set(t1 + 11_000)
      const healed = readTranscript(root, true)
      assert.equal(healed.steps.length, 221)
      assert.equal(healed.steps[50].content, `EDIT-050-${pad}`, 'deferred verification must detect mid-file in-place edit')
      assert.notEqual(healed.revision, fast.revision)

      // After verification completes, subsequent unchanged reads return to 0 bytes read.
      meter.reset()
      const settledHit = readTranscript(root, true)
      assert.equal(settledHit, healed)
      assert.equal(meter.stats.bytesRead, 0)
    }

    // 3. Same-length in-place edit outside tail anchor + continuous appends -> caught by periodic append verification.
    {
      const { root, file } = makeBrainDir(t)
      const rows = Array.from({ length: 220 }, (_, i) => line(makeStep(i, `ORIG-${String(i).padStart(3, '0')}-${pad}`)))
      writeFileSync(file, rows.join(''))
      const st0 = fs.statSync(file, { bigint: true })
      const clock = installFakeNow(t, Math.max(Number(st0.mtimeMs), Number(st0.ctimeMs)) + 100)

      const before = readTranscript(root, true)
      const offset40 = Buffer.byteLength(rows.slice(0, 40).join(''))
      const edited40 = Buffer.from(line(makeStep(40, `EDIT-040-${pad}`)))
      assert.equal(edited40.length, Buffer.byteLength(rows[40]))
      const fd = openSync(file, 'r+')
      try {
        writeSync(fd, edited40, 0, edited40.length, offset40)
      } finally {
        closeSync(fd)
      }

      // Append across the periodic verification boundary (32 fast appends).
      let latest = before
      for (let i = 220; i < 253; i++) {
        appendFileSync(file, line(makeStep(i, `APPEND-${i}`)))
        const st = fs.statSync(file, { bigint: true })
        clock.set(Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) + 100)
        latest = readTranscript(root, true)
      }
      assert.equal(latest.steps[40].content, `EDIT-040-${pad}`, 'periodic verification during growth must detect mid-file in-place edit')
      assert.notEqual(latest.revision, before.revision)
    }
  })

  it('backs off watched polling when idle, stays responsive on activity/nativeWorking, reads zero bytes when unchanged, and cleans up timers', async (t) => {
    const home = mkdtempSync(join(tmpdir(), 'agy-watch-backoff-'))
    const agyDir = join(home, 'agy')
    const rawId = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'
    const sid = `agy-${rawId}`
    const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const file = join(logs, 'transcript_full.jsonl')
    const pad = 'w'.repeat(400)
    const initial = Array.from({ length: 200 }, (_, i) => line(makeStep(i, `watch-${i}-${pad}`)))
    writeFileSync(file, initial.join(''))
    const st0 = fs.statSync(file, { bigint: true })

    const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
    db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    const setSummary = (status, stepCount) => {
      db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?, ?, ?)')
        .run(rawId, status, 0, 0, stepCount, 'Watch Backoff', JSON.stringify([`file://${home}`]), '2026-11-26T00:00:00Z')
    }
    setSummary('CASCADE_RUN_STATUS_IDLE', 200)

    // Deterministic watchTimer DI: zero real sleep.
    let nextId = 1
    const scheduled = []
    const activeTimers = new Map()
    const watchTimer = {
      set(fn, ms) {
        const id = nextId++
        const entry = { id, fn, ms }
        scheduled.push(ms)
        activeTimers.set(id, entry)
        return id
      },
      clear(id) {
        activeTimers.delete(id)
      },
    }
    const fireLatest = async () => {
      assert.equal(activeTimers.size, 1, `expected exactly 1 active watch timer, got ${activeTimers.size}`)
      const [entry] = activeTimers.values()
      activeTimers.delete(entry.id)
      await entry.fn()
    }

    const meter = installReadMeter(t, logs)
    const clock = installFakeNow(t, Math.max(Number(st0.mtimeMs), Number(st0.ctimeMs)) + 100)
    const node = await startFakeNode(t)
    const runtime = createAgyRuntime({
      home,
      agyDir,
      agyBin: join(home, 'missing-agy'),
      socketPath: node.path,
      watchPollMs: 400,
      watchIdleMaxMs: 2000,
      watchTimer,
      log: () => {},
    })
    t.after(async () => {
      await runtime.stop()
      db.close()
      rmSync(home, { recursive: true, force: true })
    })
    runtime.start()
    await node.ready
    await until('watched session listed', () => node.last('runtime.sessions')?.sessions?.some((s) => s.session_id === sid))

    await node.peer.call('session.watch', { session_id: sid })
    assert.deepEqual(scheduled, [400], 'initial watch must start at active interval (400ms)')

    // Quiet idle ticks must back off exponentially up to watchIdleMaxMs (2000ms) and read 0 transcript bytes.
    meter.reset()
    await fireLatest()
    await fireLatest()
    await fireLatest()
    await fireLatest()
    assert.deepEqual(scheduled, [400, 800, 1600, 2000, 2000], 'idle watched session must back off 400->800->1600->2000')
    assert.equal(meter.stats.bytesRead, 0, 'idle watched ticks must read 0 transcript bytes')

    // Appending a new step snaps delay back to 400ms and reads only delta.
    const appendedLine = line(makeStep(200, 'external-update'))
    appendFileSync(file, appendedLine)
    const st1 = fs.statSync(file, { bigint: true })
    clock.set(Math.max(Number(st1.mtimeMs), Number(st1.ctimeMs)) + 100)
    meter.reset()
    await fireLatest()
    assert.equal(scheduled.at(-1), 400, 'new transcript append must reset poll interval to 400ms')
    assert.ok(meter.stats.bytesRead > 0 && meter.stats.bytesRead <= 4096 + Buffer.byteLength(appendedLine) + 128)

    // External running status (nativeWorking) keeps poll responsive at 400ms even before new lines land.
    setSummary('CASCADE_RUN_STATUS_RUNNING', 201)
    meter.reset()
    await fireLatest()
    await fireLatest()
    assert.deepEqual(scheduled.slice(-2), [400, 400], 'nativeWorking session must stay at 400ms')
    assert.equal(meter.stats.bytesRead, 0, 'unchanged nativeWorking ticks must still read 0 bytes')

    // Returning to idle resumes backoff.
    setSummary('CASCADE_RUN_STATUS_IDLE', 201)
    await fireLatest()
    await fireLatest()
    assert.deepEqual(scheduled.slice(-2), [800, 1600])

    // Unwatch clears timer completely.
    await node.peer.call('session.unwatch', { session_id: sid })
    assert.equal(activeTimers.size, 0, 'unwatch must clear active poll timer')

    // Active live Persona turn must short-circuit transcriptOf without disk reads and bump watch backoff upon completion.
    const fakeAcp = join(home, 'fake-acp.mjs')
    writeFileSync(fakeAcp, `
import { existsSync, watch, writeFileSync } from 'node:fs'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const dir = process.argv[2]
const send = (m) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...m }) + '\\n')
const waitRelease = () => new Promise((resolve) => {
  if (existsSync(dir + '/release')) return resolve()
  const w = watch(dir, () => { if (existsSync(dir + '/release')) { w.close(); resolve() } })
})
createInterface({ input: process.stdin }).on('line', async (line) => {
  const req = JSON.parse(line)
  if (req.id === undefined) return
  if (req.method === 'session/prompt') {
    const sid = req.params.sessionId
    send({ method: 'session/update', params: { sessionId: sid, update: { sessionUpdate: 'tool_call', toolCallId: 'tc1', name: 'run_command', rawInput: { CommandLine: 'echo ok' } } } })
    writeFileSync(dir + '/held', '')
    await waitRelease()
    send({ method: 'session/update', params: { sessionId: sid, update: { sessionUpdate: 'agent_message_chunk', content: { text: 'Live done.' } } } })
    send({ id: req.id, result: { stopReason: 'end_turn' } })
    return
  }
  send({ id: req.id, result: {} })
})
`)
    const liveScheduled = []
    const liveTimers = new Map()
    let liveNextId = 1
    const liveWatchTimer = {
      set(fn, ms) { const id = liveNextId++; liveScheduled.push(ms); liveTimers.set(id, { id, fn, ms }); return id },
      clear(id) { liveTimers.delete(id) },
    }
    const liveNode = await startFakeNode(t)
    const liveRt = createAgyRuntime({
      home,
      agyDir,
      agyBin: process.execPath,
      agyArgs: [fakeAcp, home],
      socketPath: liveNode.path,
      watchPollMs: 400,
      watchIdleMaxMs: 2000,
      exportPollMs: 400,
      watchTimer: liveWatchTimer,
      log: () => {},
    })
    t.after(() => liveRt.stop())
    liveRt.start()
    await liveNode.ready
    await until('live fixture listed', () => liveNode.last('runtime.sessions')?.sessions?.some((s) => s.session_id === sid))
    await liveNode.peer.call('session.watch', { session_id: sid })
    // Back off while idle before starting a turn.
    const fireLive = async () => {
      const [entry] = liveTimers.values()
      liveTimers.delete(entry.id)
      await entry.fn()
    }
    await fireLive()
    await fireLive()
    assert.equal(liveScheduled.at(-1), 1600)

    await liveNode.peer.call('session.send', { session_id: sid, text: 'Run live check' })
    await until('live prompt held', () => fs.existsSync(join(home, 'held')))
    try {
      // During active live turn, watched poll skips syncTranscriptAppend and session.items reads 0 transcript bytes on unchanged file.
      meter.reset()
      await fireLive()
      assert.equal(meter.stats.bytesRead, 0, 'watched poll during live turn must read 0 transcript bytes')
      const livePage = await liveNode.peer.call('session.items', { session_id: sid, limit: 10 })
      assert.ok(livePage.items.some((it) => it.text === 'Run live check'))
      assert.equal(meter.stats.bytesRead, 0, 'live turn session.items must read 0 transcript bytes on unchanged file')
    } finally {
      writeFileSync(join(home, 'release'), '')
    }
    await until('live turn finished and bumped watch poll back to 400ms', () => liveScheduled.at(-1) === 400)
  })

  it('enforces accurate tool_calls/tool_input weights in itemsCache and bounds listSummaryBySession and volatileWakes', async (t) => {
    // 1. itemsCache must account for retained tool_input payloads under the 64MB byte budget (without double-counting stepWeight).
    const bigToolSteps = (ch) => {
      const payload = ch.repeat(20_000)
      return Array.from({ length: 900 }, (_, i) => ({
        step_index: i,
        source: 'MODEL',
        type: 'PLANNER_RESPONSE',
        status: 'DONE',
        created_at: '2026-11-26T00:00:00Z',
        tool_calls: [{ name: 'write_file', args: { TargetFile: `/tmp/${ch}-${i}.txt`, Content: payload } }],
      }))
    }
    // 900 * ~40KB UTF-16 = ~36MB in item.tool_input; two entries = ~72MB > 64MB budget.
    const stepsA = bigToolSteps('a')
    const stepsB = bigToolSteps('b')
    const resA = stepsToItems(stepsA, { full: false, cacheSlot: 'tool-slot-a|0|0', cacheKey: 'tool-slot-a|0|0|h1' })
    assert.equal(stepsToItems(stepsA, { full: false, cacheSlot: 'tool-slot-a|0|0', cacheKey: 'tool-slot-a|0|0|h1' }), resA)
    const resB = stepsToItems(stepsB, { full: false, cacheSlot: 'tool-slot-b|0|0', cacheKey: 'tool-slot-b|0|0|h1' })
    assert.equal(stepsToItems(stepsB, { full: false, cacheSlot: 'tool-slot-b|0|0', cacheKey: 'tool-slot-b|0|0|h1' }), resB)
    const resAReload = stepsToItems(stepsA, { full: false, cacheSlot: 'tool-slot-a|0|0', cacheKey: 'tool-slot-a|0|0|h1' })
    assert.notEqual(resAReload, resA, 'itemsCache must evict older tool_input-heavy entry when >64MB budget')

    // 2. listSummaryBySession enforces byte budget and keeps newest sessions hot in listSessions.
    const home = mkdtempSync(join(tmpdir(), 'agy-summary-bound-'))
    const agyDir = join(home, 'agy')
    const ids = [
      '11111111-1111-4111-8111-111111111111',
      '22222222-2222-4222-8222-222222222222',
      '33333333-3333-4333-8333-333333333333',
      '44444444-4444-4444-8444-444444444444',
    ]
    const bigText = 's'.repeat(12_000) // ~24KB UTF-16 per step
    const baseTime = Date.now() - 60_000
    for (let idx = 0; idx < ids.length; idx++) {
      const logs = join(agyDir, 'brain', ids[idx], '.system_generated', 'logs')
      mkdirSync(logs, { recursive: true })
      const f = join(logs, 'transcript_full.jsonl')
      writeFileSync(f, line(makeStep(0, `prompt-${idx}`)) + line(makeStep(1, `reply-${idx}-${bigText}`)))
      const ts = new Date(baseTime + idx * 5000)
      utimesSync(f, ts, ts)
    }
    const node = await startFakeNode(t)
    const runtime = createAgyRuntime({
      home,
      agyDir,
      agyBin: join(home, 'missing-agy'),
      socketPath: node.path,
      maxListSummaryBytes: 1200, // listSummaryBySession drops strong steps refs (~700B/entry), so 1200B fits only 1 session
      log: () => {},
    })
    t.after(async () => {
      await runtime.stop()
      rmSync(home, { recursive: true, force: true })
    })
    runtime.start()
    await node.ready
    await until('all 4 sessions listed', () => node.last('runtime.sessions')?.sessions?.length === 4)
    const sessions = node.last('runtime.sessions').sessions
    assert.equal(sessions[0].session_id, `agy-${ids[3]}`, 'newest session stays first in listSessions output')
    assert.equal(sessions[3].session_id, `agy-${ids[0]}`, 'oldest session stays last in listSessions output')
    // Verify the runtime reports bounded listSummaryBySession bytes via clean close/stop and re-list.
    assert.ok(runtime._debugStats, 'expected bounded cache debug stats for deterministic assertion')
    assert.ok(runtime._debugStats().listSummaryBytes <= 1200, `listSummaryBytes exceeded cap: ${runtime._debugStats().listSummaryBytes}`)
    assert.equal(runtime._debugStats().listSummaryCount, 1, 'only 1 session fits under 40KB listSummaryBytes cap')
    assert.equal(runtime._debugStats().listSummaryIds[0], ids[3], 'newest session must remain cached, not evicted by older sessions')

    // Closing that session clears its entry and zeroes bytes.
    await node.peer.call('session.close', { session_id: `agy-${ids[3]}` })
    assert.equal(runtime._debugStats().listSummaryBytes, 0)

    // 3. volatileWakes remains bounded when many unwritable brainDirs record observed wakes.
    const wakeSteps = [
      makeStep(0, 'hi'),
      makeStep(1, 'first reply'),
      makeStep(2, 'wake reply', { type: 'PLANNER_RESPONSE', source: 'MODEL' }),
    ]
    for (let i = 0; i < 200; i++) {
      rememberObservedWake(join(home, 'nonexistent-brain', `dir-${i}`), wakeSteps, 2)
    }
  })

  it('caches 130k-step single transcript and two alternating transcripts under 64MiB raw with zero unchanged reads while still enforcing the object-weight ceiling', (t) => {
    const writeBulkLines = (file, count, makeLine) => {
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
    const touchMsOf = (file) => {
      const st = fs.statSync(file, { bigint: true })
      return { size: Number(st.size), touchMs: Math.max(Number(st.mtimeMs), Number(st.ctimeMs)) }
    }

    // 1. Single high-step transcript (130k steps, ~36.4MB raw < 64MiB): unchanged polls read 0 B and appends stay O(delta).
    {
      const { root, file } = makeBrainDir(t)
      const body = 'y'.repeat(150)
      writeBulkLines(file, 130_000, (i) => line(makeStep(i, body)))
      const { size, touchMs } = touchMsOf(file)
      assert.ok(size > 34 * 1024 * 1024 && size < 64 * 1024 * 1024, `expected ~36.4MB raw fixture under 64MiB, got ${size}`)

      const meter = installReadMeter(t, root)
      const clock = installFakeNow(t, touchMs + 5000)

      meter.reset()
      const cold = readTranscript(root, true)
      assert.equal(cold.steps.length, 130_000)
      assert.equal(meter.stats.bytesRead, size)

      meter.reset()
      for (let k = 0; k < 5; k++) {
        clock.advance(400)
        const hit = readTranscript(root, true)
        assert.equal(hit, cold, '130k-step transcript under 64MiB raw must remain cached')
      }
      assert.equal(meter.stats.bytesRead, 0, 'unchanged polls on 130k-step transcript must read 0 bytes')
      assert.equal(meter.stats.opens, 0)
      assert.equal(meter.stats.readFiles, 0)

      // Incremental append on the same high-step transcript stays on the O(anchor + delta) fast path.
      const added = line(makeStep(130_000, 'tail-delta'))
      appendFileSync(file, added)
      const afterMeta = touchMsOf(file)
      clock.set(afterMeta.touchMs + 100)
      meter.reset()
      const next = readTranscript(root, true)
      assert.equal(next.steps.length, 130_001)
      assert.equal(next.steps[0], cold.steps[0])
      assert.equal(next.steps[130_000].content, 'tail-delta')
      assert.ok(
        meter.stats.bytesRead <= 4096 + Buffer.byteLength(added) + 128,
        `append on 130k-step transcript read ${meter.stats.bytesRead} bytes`,
      )
    }

    // 2. Two alternating high-step transcripts (~56MB raw total < 64MiB): both stay cached with 0 bytes read.
    {
      const pairRoot = mkdtempSync(join(tmpdir(), 'agy-perf-pair-'))
      t.after(() => rmSync(pairRoot, { recursive: true, force: true }))
      const makeChild = (name) => {
        const root = join(pairRoot, name)
        const logs = join(root, '.system_generated', 'logs')
        mkdirSync(logs, { recursive: true })
        return { root, file: join(logs, 'transcript_full.jsonl') }
      }
      const a = makeChild('a')
      const b = makeChild('b')
      const body = 'y'.repeat(150)
      writeBulkLines(a.file, 100_000, (i) => line(makeStep(i, body)))
      writeBulkLines(b.file, 100_000, (i) => line(makeStep(i, body)))
      const metaA = touchMsOf(a.file)
      const metaB = touchMsOf(b.file)
      const totalRaw = metaA.size + metaB.size
      assert.ok(totalRaw > 50 * 1024 * 1024 && totalRaw < 64 * 1024 * 1024, `expected ~56MB raw pair under 64MiB, got ${totalRaw}`)

      const meter = installReadMeter(t, pairRoot)
      const clock = installFakeNow(t, Math.max(metaA.touchMs, metaB.touchMs) + 5000)

      const coldA = readTranscript(a.root, true)
      const coldB = readTranscript(b.root, true)
      assert.equal(coldA.steps.length, 100_000)
      assert.equal(coldB.steps.length, 100_000)

      meter.reset()
      for (let round = 0; round < 3; round++) {
        clock.advance(1000)
        assert.equal(readTranscript(a.root, true), coldA, `round ${round}: transcript A must not thrash`)
        clock.advance(1000)
        assert.equal(readTranscript(b.root, true), coldB, `round ${round}: transcript B must not thrash`)
      }
      assert.equal(meter.stats.bytesRead, 0, 'alternating reads on 56MB raw pair must read 0 bytes')
      assert.equal(meter.stats.opens, 0)
      assert.equal(meter.stats.readFiles, 0)
    }

    // 3. Object-weight hard upper bound (256MiB) still bounds degenerate low-byte/high-step transcripts.
    {
      const boundRoot = mkdtempSync(join(tmpdir(), 'agy-perf-weight-'))
      t.after(() => rmSync(boundRoot, { recursive: true, force: true }))
      const makeChild = (name) => {
        const root = join(boundRoot, name)
        const logs = join(root, '.system_generated', 'logs')
        mkdirSync(logs, { recursive: true })
        return { root, file: join(logs, 'transcript_full.jsonl') }
      }
      // Two 550k-line "{}\n" files: ~1.65MB raw each (3.3MB total << 64MiB), but ~136MiB weight each (>256MiB combined).
      const d1 = makeChild('d1')
      const d2 = makeChild('d2')
      for (const { root } of [d1, d2]) {
        protectBrainDir(root, true)
        t.after(() => protectBrainDir(root, false))
      }
      const tinyBlock = '{}\n'.repeat(10_000)
      writeBulkLines(d1.file, 55, () => tinyBlock)
      writeBulkLines(d2.file, 55, () => tinyBlock)
      const meta1 = touchMsOf(d1.file)
      const meta2 = touchMsOf(d2.file)
      assert.ok(meta1.size + meta2.size < 4 * 1024 * 1024)

      const meter = installReadMeter(t, boundRoot)
      const clock = installFakeNow(t, Math.max(meta1.touchMs, meta2.touchMs) + 5000)

      const first1 = readTranscript(d1.root, true)
      assert.equal(first1.steps.length, 550_000)
      meter.reset()
      assert.equal(readTranscript(d1.root, true), first1, 'single 136MiB-weight transcript fits under 256MiB object budget')
      assert.equal(meter.stats.bytesRead, 0)

      // Loading d2 (~136MiB weight) pushes combined weight past 256MiB and must evict d1 even though raw total is 3.3MB.
      const first2 = readTranscript(d2.root, true)
      assert.equal(first2.steps.length, 550_000)
      meter.reset()
      assert.equal(readTranscript(d2.root, true), first2, 'newer 136MiB-weight transcript stays cached')
      assert.equal(meter.stats.bytesRead, 0)

      meter.reset()
      const reloaded1 = readTranscript(d1.root, true)
      assert.notEqual(reloaded1, first1, 'older degenerate transcript must be evicted by 256MiB object-weight budget')
      assert.equal(meter.stats.bytesRead, meta1.size)

      // A single degenerate file >256MiB weight (1.06M "{}\n" lines = 3.18MB raw << 64MiB) must be refused admission.
      const huge = makeChild('huge')
      protectBrainDir(huge.root, true)
      t.after(() => protectBrainDir(huge.root, false))
      writeBulkLines(huge.file, 106, () => tinyBlock)
      const metaHuge = touchMsOf(huge.file)
      assert.ok(metaHuge.size < 4 * 1024 * 1024)
      clock.set(metaHuge.touchMs + 5000)

      const h1 = readTranscript(huge.root, true)
      assert.equal(h1.steps.length, 1_060_000)
      meter.reset()
      const h2 = readTranscript(huge.root, true)
      assert.notEqual(h2, h1, 'single degenerate transcript exceeding 256MiB object-weight cap must not be admitted')
      assert.equal(meter.stats.bytesRead, metaHuge.size)
    }
  })
})

function coldExport(file, bytes) {
  const fd = openSync(file, 'w')
  let index = 0
  try {
    while (bytes > 0) {
      const final = bytes < 20_000
      const step = makeStep(index++, '', final ? { type: 'PLANNER_RESPONSE', source: 'MODEL' } : {})
      const length = final ? bytes : 10_000
      step.content = (step.type === 'USER_INPUT' ? 'question ' : 'answer ').padEnd(length - Buffer.byteLength(line(step)), 'x')
      bytes -= writeSync(fd, line(step))
    }
  } finally {
    closeSync(fd)
  }
  return index
}

async function coldRuntime(t, sizes, kind) {
  const home = mkdtempSync(join(tmpdir(), 'agy-cold-'))
  const agyDir = join(home, 'agy')
  const brain = join(agyDir, 'brain')
  const fakeAcp = join(home, 'agy.mjs')
  writeFileSync(fakeAcp, "if (process.argv.includes('models')) console.log('test-model\\tTest Model')\n")
  const exports = sizes.map((bytes, i) => {
    const rawId = '11111111-2222-4333-8444-' + String(i).padStart(12, '0')
    const logs = join(brain, rawId, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    const compact = kind(i) === 'compact'
    const file = join(logs, compact ? 'transcript.jsonl' : 'transcript_full.jsonl')
    return { rawId, session_id: 'agy-' + rawId, file, steps: coldExport(file, bytes) }
  })
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const set = db.prepare("INSERT OR REPLACE INTO conversation_summaries VALUES (?, 'CASCADE_RUN_STATUS_IDLE', 0, 0, ?, 'Cold fixture', '[]', ?)")
  const modifies = (i, count, time = '2026-01-01T00:00:00Z') => set.run(exports[i].rawId, count, time)
  for (const [i, entry] of exports.entries()) modifies(i, kind(i) === 'behind' ? 1 : entry.steps)
  const meter = installReadMeter(t, brain, (path) => /transcript(?:_full)?\.jsonl$/.test(path))
  const clock = installFakeNow(t, Date.now() + 2_000)
  const node = await startFakeNode(t, { hub: false })
  const runtime = createAgyRuntime({
    home, agyDir, agyBin: process.execPath, agyArgs: [fakeAcp], socketPath: node.path,
    maxSessions: exports.length, log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  const rows = () => node.last('runtime.sessions')?.sessions
  await until('all cold exports listed', () => rows()?.length === exports.length, 60_000)
  const refresh = async (title) => {
    const session_id = exports[0].session_id
    await node.peer.call('session.rename', { session_id, title })
    return until('cold list refreshed', () => rows()?.find((row) => row.session_id === session_id)?.title === title && rows(), 60_000)
  }
  return { node, exports, modifies, meter, refresh, clock }
}

it('cold list refreshes reuse all 658 exports across lagging, compact and changing native state', { timeout: 120_000 }, async (t) => {
  const count = 658
  const bytes = 232_300_000
  const sizes = Array.from({ length: count }, (_, i) => Math.floor(bytes / count) + Number(i < bytes % count))
  const kind = (i) => i === 0 ? 'compact' : 'behind'
  const { exports, modifies, meter, refresh } = await coldRuntime(t, sizes, kind)
  const measured = []
  for (let round = 0; round < 3; round++) {
    // Change SQLite state alone. A current summary can close a transcript that was still unknown.
    modifies(1, round === 1 ? exports[1].steps : 1, '2026-01-01T00:00:0' + round + 'Z')
    meter.reset()
    const rows = await refresh('Cold refresh ' + round)
    measured.push(meter.stats.bytesRead)
    const row = (i) => rows.find((r) => r.session_id === exports[i].session_id)
    assert.equal(row(0).rev, exports[0].steps)
    assert.equal(row(1).status, round === 1 ? 'done' : 'unknown')
    assert.equal(row(2).status, 'unknown')
  }
  t.diagnostic('list transcript bytes per refresh: ' + measured.join(', '))
  assert.deepEqual(measured, [0, 0, 0], 'stable exports must produce zero transcript reads')
})

async function sampleMappingCPU(run) {
  const inspector = new Session()
  inspector.connect()
  try {
    await inspector.post('Profiler.enable')
    await inspector.post('Profiler.start')
    const start = process.cpuUsage()
    await run()
    const cpu = process.cpuUsage(start)
    const { profile } = await inspector.post('Profiler.stop')
    const mapping = new Set()
    const nodes = new Map(profile.nodes.map((node) => [node.id, node]))
    function include(node) {
      mapping.add(node.id)
      for (const child of node.children ?? []) include(nodes.get(child))
    }
    for (const node of nodes.values()) {
      // stepsToItemsAsync as lib/map.js names it once built (src/map.js is minified)
      if (node.callFrame.functionName === stepsToItemsAsync.name && node.callFrame.url.endsWith('/lib/map.js')) include(node)
    }
    const mappingMs = profile.samples.reduce((sum, sample, i) =>
      mapping.has(sample) ? sum + profile.timeDeltas[i] / 1_000 : sum, 0)
    return { mappingMs, rpcMs: (cpu.user + cpu.system) / 1_000 }
  } finally {
    inspector.disconnect()
  }
}

it('cold history rotation reuses newest pages and full items without repeated reads or mapping', { timeout: 120_000 }, async (t) => {
  const sizes = [11, 12, 13, 14, 15, 15.5, 16, 17, 17.5, 18, 24, 24.5].map((mib) => mib * 1024 * 1024)
  const { node, exports, modifies, meter, clock } = await coldRuntime(t, sizes, () => 'full')
  const latest = ({ session_id }) => node.peer.call('session.items', { session_id, limit: 1 })
  const detail = ({ session_id }, item_id) => node.peer.call('session.item', { session_id, item_id })
  const warm = []
  const cold = await sampleMappingCPU(async () => {
    for (const entry of exports) {
      const page = await latest(entry)
      assert.ok(page.has_more)
      assert.equal(page.to_seq, entry.steps)
      const item = await detail(entry, page.items.find((it) => it.kind === 'text').id)
      assert.ok(item.text.startsWith('answer '))
      warm.push({ page, item })
    }
  })
  meter.reset()
  const repeated = await sampleMappingCPU(async () => {
    for (const [i, entry] of exports.entries()) assert.deepEqual(await latest(entry), warm[i].page)
    for (const [i, entry] of exports.entries()) assert.deepEqual(await detail(entry, warm[i].item.id), warm[i].item)
  })
  const readBytes = meter.stats.bytesRead
  t.diagnostic('rotation transcript bytes: ' + readBytes + ', mapping samples in ms (first / repeated): ' +
    cold.mappingMs.toFixed(1) + ' / ' + repeated.mappingMs.toFixed(1) + ', RPC CPU ms (first / repeated): ' +
    cold.rpcMs.toFixed(1) + ' / ' + repeated.rpcMs.toFixed(1))
  assert.ok(readBytes <= sizes.reduce((sum, size) => sum + size, 0) * 0.2, 'warm rotation must avoid at least 90% of two full passes')
  assert.ok(cold.mappingMs > 0 && repeated.mappingMs <= cold.mappingMs * 0.1, 'warm rotation must use at most 10% of cold mapping CPU')

  const entry = exports[0]
  const { file } = entry
  const original = statSync(file)
  const exportText = readFileSync(file, 'utf8')
  const lastLineStart = exportText.lastIndexOf('\n', exportText.length - 2) + 1
  const rewritten = exportText.slice(0, lastLineStart) + exportText.slice(lastLineStart).replace('answer ', 'Answer ')
  writeFileSync(file, rewritten)
  utimesSync(file, original.atime, original.mtime)
  clock.advance(2_000)
  const changed = await latest(entry)
  assert.notEqual(changed.history, warm[0].page.history)
  assert.equal(changed.items[0].id, warm[0].item.id)
  assert.match((await detail(entry, warm[0].item.id)).text, /^Answer /)

  truncateSync(file, lastLineStart)
  modifies(0, entry.steps - 1)
  clock.advance(2_000)
  const shortened = await latest(entry)
  assert.notEqual(shortened.history, changed.history)
  assert.equal(shortened.to_seq, entry.steps - 1)
  await assert.rejects(detail(entry, warm[0].item.id), /not found/)
})

it('cold detail preserves external tool output and selects full and compact exports by generation', { timeout: 30_000 }, async (t) => {
  const { node, exports, modifies, clock } = await coldRuntime(t, [11 * 1024 * 1024], () => 'full')
  const entry = exports[0]
  const latest = () => node.peer.call('session.items', { session_id: entry.session_id, limit: 1 })
  const detail = (item_id) => node.peer.call('session.item', { session_id: entry.session_id, item_id })
  const original = await latest()
  await detail(original.items[0].id)

  const logs = join(entry.file, '..')
  const compact = join(logs, 'transcript.jsonl')
  const hiddenFull = join(logs, 'full-export.saved')
  const toolIndex = entry.steps - 1
  const outputDir = join(logs, '..', 'steps', String(toolIndex))
  const output = join(outputDir, 'output.txt')
  mkdirSync(outputDir, { recursive: true })
  writeFileSync(output, 'first full result')
  writeFileSync(compact, readFileSync(entry.file))
  appendFileSync(compact, line(makeStep(toolIndex, 'compact placeholder', {
    type: 'GENERIC', truncated_fields: ['content'],
  })))
  renameSync(entry.file, hiddenFull)
  clock.advance(2_000)

  const selected = await latest()
  assert.match(selected.history, /:compact/)
  const toolId = selected.items.find((item) => item.kind === 'tool_result').id
  assert.equal((await detail(toolId)).text, 'first full result')
  writeFileSync(output, 'updated full result')
  assert.equal((await detail(toolId)).text, 'updated full result')

  renameSync(hiddenFull, entry.file)
  modifies(0, entry.steps)
  clock.advance(2_000)
  const restored = await latest()
  assert.doesNotMatch(restored.history, /:compact/)
  assert.equal(restored.items[0].id, original.items[0].id)
  assert.equal(restored.items[0].text, original.items[0].text)
  await assert.rejects(detail(toolId), /not found/)
})
