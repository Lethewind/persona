import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { execFile, execFileSync } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, readSync, rmSync, truncateSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { clearMediaBudget, decide, inspectImage, installMediaGuard, MEDIA_BUDGET_DEFAULTS, stableNodePath } from '../lib/media-guard.js'

const SCRIPT = fileURLToPath(new URL('../media-guard.mjs', import.meta.url))
// A baseline JPEG: SOI, a quantization table, a frame header, SOS, two bytes of image data, EOI.
const segment = (marker, body) => Buffer.concat([Buffer.from([0xff, marker]), Buffer.from([0, body.length + 2]), body])
const jpeg = Buffer.concat([Buffer.from([0xff, 0xd8]), segment(0xdb, Buffer.alloc(65)), segment(0xc0, Buffer.alloc(9)),
  segment(0xda, Buffer.alloc(8)), Buffer.from([0x12, 0xff, 0x00, 0x34]), Buffer.from([0xff, 0xd9])])
const chunk = (type, data = Buffer.alloc(0)) => Buffer.concat([Buffer.from([0, 0, 0, data.length]), Buffer.from(type), data, Buffer.alloc(4)])
const png = Buffer.concat([Buffer.from('89504e470d0a1a0a', 'hex'), chunk('IHDR', Buffer.alloc(13)), chunk('IDAT', Buffer.alloc(6)), chunk('IEND')])

test('complete pictures and other files pass; cut or damaged pictures are named', () => {
  assert.deepEqual(inspectImage(jpeg), { ok: true, mime: 'image/jpeg' })
  assert.equal(inspectImage(Buffer.concat([jpeg, Buffer.from('vendor trailer')])).ok, true)
  assert.deepEqual(inspectImage(jpeg.subarray(0, jpeg.length - 3)), { ok: false, mime: 'image/jpeg', reason: 'truncated', scan: true })
  assert.deepEqual(inspectImage(jpeg.subarray(0, 40)), { ok: false, mime: 'image/jpeg', reason: 'truncated' })
  assert.deepEqual(inspectImage(png), { ok: true, mime: 'image/png' })
  assert.deepEqual(inspectImage(png.subarray(0, png.length - 12)), { ok: false, mime: 'image/png', reason: 'truncated' })
  assert.equal(inspectImage(Buffer.from('GIF89a......;')).ok, true)
  assert.equal(inspectImage(Buffer.from('GIF89a......')).ok, false)
  const webp = Buffer.concat([Buffer.from('RIFF'), Buffer.from([12, 0, 0, 0]), Buffer.from('WEBPVP8 '), Buffer.alloc(4)])
  assert.equal(inspectImage(webp).ok, true)
  assert.equal(inspectImage(webp.subarray(0, 14)).ok, false)
  assert.deepEqual(inspectImage(Buffer.from('plain text')), { ok: true })
})

test('read_file of a truncated JPEG is refused with a reason and a readable copy; the file is unchanged', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cut = jpeg.subarray(0, jpeg.length - 2)
  const file = join(dir, 'shot.jpg')
  writeFileSync(file, cut)
  const state = join(dir, 'state')
  const answer = decide({ toolCall: { name: 'read_file', args: { Path: file } } }, state)
  assert.equal(answer.decision, 'deny')
  assert.match(answer.reason, /cut short \(truncated\)/)
  assert.match(answer.reason, /kept unchanged/)
  const copy = /readable as a separate copy: (\S+)$/.exec(answer.reason)?.[1]
  assert.ok(copy && copy.startsWith(state))
  assert.deepEqual(readFileSync(copy), Buffer.concat([cut, Buffer.from([0xff, 0xd9])]))
  assert.deepEqual(inspectImage(readFileSync(copy)), { ok: true, mime: 'image/jpeg' })
  assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: copy } } }, state), { decision: 'ask' })
  assert.deepEqual(readFileSync(file), cut)
  // A cut header has no image data to keep: refused without a copy.
  writeFileSync(file, jpeg.subarray(0, 40))
  const header = decide({ toolCall: { args: { Path: file } } }, state)
  assert.equal(header.decision, 'deny')
  assert.doesNotMatch(header.reason, /separate copy/)
})

test('truncated JPEG is still denied when the optional partial copy cannot be written', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cut = jpeg.subarray(0, jpeg.length - 2)
  const file = join(dir, 'shot.jpg')
  writeFileSync(file, cut)
  // A regular file where the state directory would live makes mkdirSync fail with EEXIST/ENOTDIR on every OS.
  const blockedState = join(dir, 'not-a-dir')
  writeFileSync(blockedState, 'blocker')
  const answer = decide({ toolCall: { name: 'read_file', args: { Path: file } } }, blockedState)
  assert.equal(answer.decision, 'deny')
  assert.match(answer.reason, /cut short \(truncated\)/)
  assert.doesNotMatch(answer.reason, /separate copy/)
  assert.deepEqual(readFileSync(file), cut)
})

test('parallel media-guard hooks on the same truncated JPEG all deny without temp-file races', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cut = jpeg.subarray(0, jpeg.length - 2)
  const file = join(dir, 'shot.jpg')
  writeFileSync(file, cut)
  const state = join(dir, 'state')
  const payload = JSON.stringify({ toolCall: { name: 'read_file', args: { Path: file } } })
  const runAsync = () => new Promise((resolve, reject) => {
    const child = execFile(process.execPath, [SCRIPT, '--state', state], (err, stdout) => {
      if (err) reject(err)
      else resolve(JSON.parse(stdout.toString()))
    })
    child.stdin.end(payload)
  })
  const answers = await Promise.all(Array.from({ length: 6 }, runAsync))
  for (const answer of answers) {
    assert.equal(answer.decision, 'deny')
    assert.match(answer.reason, /cut short \(truncated\)/)
  }
  const files = readdirSync(state)
  assert.equal(files.filter((name) => name.endsWith('.tmp')).length, 0)
  assert.equal(files.length, 1)
  assert.ok(files[0].endsWith('.partial.jpg'))
  assert.deepEqual(readFileSync(join(state, files[0])), Buffer.concat([cut, Buffer.from([0xff, 0xd9])]))
})

test('truncated JPEG stays denied for non-string state, missing --state value, directory collision, and self-heals bad partial copies', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cut = jpeg.subarray(0, jpeg.length - 2)
  const wantCopy = Buffer.concat([cut, Buffer.from([0xff, 0xd9])])
  const file = join(dir, 'shot.jpg')
  writeFileSync(file, cut)
  const payload = { toolCall: { name: 'read_file', args: { Path: file } } }
  const copyName = `${createHash('sha256').update(cut).digest('hex').slice(0, 32)}.partial.jpg`

  // (a) Non-string truthy state (as parseArgs({ strict: false }) yields for bare `--state`) must deny, never fail open.
  const boolState = decide(payload, true)
  assert.equal(boolState.decision, 'deny')
  assert.doesNotMatch(boolState.reason, /separate copy/)
  const cliBareFlag = JSON.parse(execFileSync(process.execPath, [SCRIPT, '--state'], {
    input: JSON.stringify(payload),
  }).toString())
  assert.equal(cliBareFlag.decision, 'deny')
  assert.doesNotMatch(cliBareFlag.reason, /separate copy/)

  // (b) Pre-existing directory at the partial copy path must deny without claiming a readable copy or leaving .tmp files.
  const dirState = join(dir, 'dir-collision')
  mkdirSync(join(dirState, copyName), { recursive: true })
  const dirCollision = decide(payload, dirState)
  assert.equal(dirCollision.decision, 'deny')
  assert.doesNotMatch(dirCollision.reason, /separate copy/)
  assert.equal(readdirSync(dirState).filter((name) => name.endsWith('.tmp')).length, 0)

  // (c) Pre-existing 0-byte or truncated partial copy is self-healed to valid cut + EOI bytes.
  const healState = join(dir, 'heal-state')
  mkdirSync(healState, { recursive: true })
  const copyPath = join(healState, copyName)
  for (const stale of [Buffer.alloc(0), cut.subarray(0, 10)]) {
    writeFileSync(copyPath, stale)
    const healed = decide(payload, healState)
    assert.equal(healed.decision, 'deny')
    assert.equal(/readable as a separate copy: (\S+)$/.exec(healed.reason)?.[1], copyPath)
    assert.deepEqual(readFileSync(copyPath), wantCopy)
    assert.equal(readdirSync(healState).filter((name) => name.endsWith('.tmp')).length, 0)
  }
})

test('everything else gets no opinion, and the script never fails closed', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(dir, 'ok.jpg'), jpeg)
  for (const payload of [undefined, {}, { toolCall: { args: {} } }, { toolCall: { args: { Path: join(dir, 'missing.jpg') } } },
    { toolCall: { args: { Path: join(dir, 'ok.jpg') } } }, { toolCall: { args: { Path: dir } } }]) {
    assert.deepEqual(decide(payload, join(dir, 'state')), { decision: 'ask' })
  }
  const run = (input) => JSON.parse(execFileSync(process.execPath, [SCRIPT, '--state', join(dir, 'state')], { input }).toString())
  assert.deepEqual(run('not json'), { decision: 'ask' })
  writeFileSync(join(dir, 'cut.png'), png.subarray(0, 20))
  assert.equal(run(JSON.stringify({ toolCall: { name: 'read_file', args: { Path: join(dir, 'cut.png') } } })).decision, 'deny')
})

test('the plugin is idempotent, outlives its source generation and asks only if its installed script is gone', { skip: process.platform === 'win32' && 'no /bin/sh' }, (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'antigravity-cli')
  mkdirSync(agyDir)
  mkdirSync(join(home, 'config'))
  writeFileSync(join(home, 'config', 'package.json'), '{"type":"commonjs"}\n')
  const sourceRoot = join(home, 'source-generation')
  const source = join(sourceRoot, 'media-guard.mjs')
  mkdirSync(join(sourceRoot, 'lib'), { recursive: true })
  writeFileSync(source, readFileSync(SCRIPT))
  writeFileSync(join(sourceRoot, 'lib', 'media-guard.js'), readFileSync(new URL('../lib/media-guard.js', import.meta.url)))
  const dir = installMediaGuard({ agyDir, script: source })
  assert.equal(dir, join(home, 'config', 'plugins', 'persona-media-guard'))
  assert.equal(JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8')).type, 'module', 'the installed .js helper has an explicit ESM scope even under a CommonJS parent')
  const hooks = JSON.parse(readFileSync(join(dir, 'hooks.json'), 'utf8'))['persona-media-guard'].PreToolUse[0]
  assert.equal(hooks.matcher, 'read_file|view_file')
  const sh = (command, input) => JSON.parse(execFileSync('/bin/sh', ['-c', command], { input }).toString())
  writeFileSync(join(home, 'cut.png'), png.subarray(0, 20))
  const payload = JSON.stringify({ toolCall: { name: 'read_file', args: { Path: join(home, 'cut.png') } } })
  assert.equal(sh(hooks.hooks[0].command, payload).decision, 'deny')
  assert.equal(installMediaGuard({ agyDir, script: source }), dir)
  rmSync(sourceRoot, { recursive: true, force: true })
  assert.equal(sh(hooks.hooks[0].command, payload).decision, 'deny', 'the installed copy does not depend on its source generation')
  rmSync(join(dir, 'media-guard.mjs'))
  assert.deepEqual(sh(hooks.hooks[0].command, payload), { decision: 'ask' })
  assert.ok(existsSync(join(dir, 'plugin.json')))
})

// agy runs a hook through cmd.exe on Windows, which has no /bin/sh: the command there is cmd's own, with each path quoted.
test('on Windows the hook is a cmd.exe command', (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'antigravity-cli')
  mkdirSync(agyDir)
  const node = String.raw`C:\Program Files (x86)\nodejs\node.exe`
  const script = SCRIPT
  const dir = installMediaGuard({ agyDir, script, node, platform: 'win32' })
  const command = JSON.parse(readFileSync(join(dir, 'hooks.json'), 'utf8'))['persona-media-guard'].PreToolUse[0].hooks[0].command
  const ask = 'echo {"decision":"ask"}'
  const installed = join(dir, 'media-guard.mjs')
  const dependency = join(dir, 'lib', 'media-guard.js')
  assert.equal(command, `if exist "${node}" (if exist "${installed}" (if exist "${dependency}" ("${node}" "${installed}" --state "${join(agyDir, 'persona-media-guard')}") else (${ask})) else (${ask})) else (${ask})`)
})

test('cmd.exe runs the Windows hook and answers "ask" once its script or Node.js is gone', { skip: process.platform !== 'win32' && 'needs cmd.exe' }, (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy media guard ('))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'antigravity-cli')
  mkdirSync(agyDir)
  const hook = (script, node) => JSON.parse(readFileSync(join(installMediaGuard({ agyDir, script, node }), 'hooks.json'), 'utf8'))['persona-media-guard'].PreToolUse[0].hooks[0].command
  // As written, and wrapped in the quotes cmd /c strips: both are how a caller may pass it.
  const cmd = (command, input) => [command, `"${command}"`].map((line) =>
    JSON.parse(execFileSync('cmd.exe', ['/d', '/c', line], { input, windowsVerbatimArguments: true }).toString()))
  writeFileSync(join(home, 'cut.png'), png.subarray(0, 20))
  const payload = JSON.stringify({ toolCall: { name: 'read_file', args: { Path: join(home, 'cut.png') } } })
  for (const answer of cmd(hook(SCRIPT), payload)) assert.equal(answer.decision, 'deny')
  const installed = join(home, 'config', 'plugins', 'persona-media-guard', 'media-guard.mjs')
  const missingScript = hook(SCRIPT)
  rmSync(installed)
  for (const answer of cmd(missingScript, payload)) assert.deepEqual(answer, { decision: 'ask' })
  // Node.js moved (an upgrade, a reinstall): cmd would say "is not recognized" and print no JSON.
  for (const answer of cmd(hook(SCRIPT, join(home, 'old node (x86)', 'node.exe')), payload)) assert.deepEqual(answer, { decision: 'ask' })
})

test('Cellar Node.js is replaced by an executable stable Homebrew or PATH binary', { skip: process.platform === 'win32' && 'Homebrew paths' }, (t) => {
  const cellar = '/opt/homebrew/Cellar/node/26.1.0/bin/node'
  assert.equal(stableNodePath(cellar, '', (p) => p === '/opt/homebrew/bin/node'), '/opt/homebrew/bin/node')
  assert.equal(stableNodePath(cellar, '', (p) => p === '/usr/local/bin/node'), '/usr/local/bin/node')
  assert.equal(stableNodePath(cellar, '/opt/homebrew/Cellar/node/old/bin:/usr/bin', (p) => p.includes('/Cellar/') || p === '/usr/bin/node'), '/usr/bin/node')
  assert.equal(stableNodePath(cellar, '/usr/bin', (p) => p === '/usr/bin/node'), '/usr/bin/node')
  assert.throws(() => stableNodePath(cellar, '', () => false), /no stable Node.js/)
  const home = mkdtempSync(join(tmpdir(), 'agy-media-guard-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const dir = installMediaGuard({ agyDir: join(home, 'antigravity-cli'), script: SCRIPT, node: cellar })
  const command = JSON.parse(readFileSync(join(dir, 'hooks.json'), 'utf8'))['persona-media-guard'].PreToolUse[0].hooks[0].command
  assert.ok(command.includes(stableNodePath(cellar)) && !command.includes('/Cellar/'))
})

test('readSmall loops across short readSync calls so valid images are not falsely denied (#28767)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-short-read-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const jpgFile = join(dir, 'intact.jpg')
  const pngFile = join(dir, 'intact.png')
  const cutFile = join(dir, 'cut.jpg')
  writeFileSync(jpgFile, jpeg)
  writeFileSync(pngFile, png)
  writeFileSync(cutFile, jpeg.subarray(0, jpeg.length - 3))
  const state = join(dir, 'state')

  const makeChunkedRead = (maxChunk) => {
    let calls = 0
    const fn = (fd, buf, off, len, pos) => {
      calls++
      return readSync(fd, buf, off, Math.min(len, maxChunk), pos)
    }
    return { fn, count: () => calls }
  }

  const jpgRead = makeChunkedRead(16)
  assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: jpgFile } } }, state, jpgRead.fn), { decision: 'ask' })
  assert.ok(jpgRead.count() > 1, 'intact JPEG must be read across multiple short reads')

  const pngRead = makeChunkedRead(16)
  assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: pngFile } } }, state, pngRead.fn), { decision: 'ask' })
  assert.ok(pngRead.count() > 1, 'intact PNG must be read across multiple short reads')

  const cutRead = makeChunkedRead(16)
  const denied = decide({ toolCall: { name: 'read_file', args: { Path: cutFile } } }, state, cutRead.fn)
  assert.equal(denied.decision, 'deny')
  assert.ok(cutRead.count() > 1, 'truncated JPEG must still read to EOF before denying')

  let eofCalls = 0
  const earlyEof = (fd, buf, off, len, pos) => (++eofCalls === 1 ? readSync(fd, buf, off, Math.min(len, 16), pos) : 0)
  const shrunk = decide({ toolCall: { name: 'read_file', args: { Path: jpgFile } } }, state, earlyEof)
  assert.equal(shrunk.decision, 'deny')
  assert.equal(eofCalls, 2, 'early EOF must stop looping and deny incomplete bytes')
})

test('readSmall reads only the 12-byte magic header for non-image files without full-file reads', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-non-image-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')

  const trackRead = (maxChunk = Infinity) => {
    let calls = 0
    let totalBytes = 0
    let maxLen = 0
    const reads = []
    const fn = (fd, buf, off, len, pos) => {
      calls++
      maxLen = Math.max(maxLen, len)
      reads.push({ off, len, pos })
      const n = readSync(fd, buf, off, Math.min(len, maxChunk), pos)
      totalBytes += n
      return n
    }
    return { fn, stats: () => ({ calls, totalBytes, maxLen, reads }) }
  }

  // Simulated 16 MiB log file: only the 12-byte header is read, never the full 16 MiB body.
  const bigLog = join(dir, 'big.log')
  writeFileSync(bigLog, '2026-12-13 log header line\n')
  truncateSync(bigLog, 16 << 20)
  const bigSpy = trackRead()
  assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: bigLog } } }, state, bigSpy.fn), { decision: 'ask' })
  assert.deepEqual(bigSpy.stats(), {
    calls: 1,
    totalBytes: 12,
    maxLen: 12,
    reads: [{ off: 0, len: 12, pos: 0 }],
  })

  // Non-WebP RIFF file (WAV) shares the first 4 bytes but differs at bytes 8..11: still stops at 12 bytes.
  const wavFile = join(dir, 'clip.wav')
  const wav = Buffer.concat([Buffer.from('RIFF'), Buffer.from([0xf4, 0xff, 0, 0]), Buffer.from('WAVEfmt '), Buffer.alloc(65520)])
  writeFileSync(wavFile, wav)
  const wavSpy = trackRead()
  assert.deepEqual(decide({ toolCall: { name: 'view_file', args: { file_path: wavFile } } }, state, wavSpy.fn), { decision: 'ask' })
  assert.equal(wavSpy.stats().calls, 1)
  assert.equal(wavSpy.stats().totalBytes, 12)
  assert.equal(wavSpy.stats().maxLen, 12)

  // Non-image file smaller than 12 bytes reads only its exact byte length.
  const tinyFile = join(dir, 'tiny.txt')
  writeFileSync(tinyFile, 'plain')
  const tinySpy = trackRead()
  assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: tinyFile } } }, state, tinySpy.fn), { decision: 'ask' })
  assert.deepEqual(tinySpy.stats(), {
    calls: 1,
    totalBytes: 5,
    maxLen: 5,
    reads: [{ off: 0, len: 5, pos: 0 }],
  })

  // Short-read loop on a 4 KiB text file stops as soon as the 12-byte magic header is read.
  const textFile = join(dir, 'notes.md')
  writeFileSync(textFile, '# Heading\n' + 'a'.repeat(4096))
  const shortSpy = trackRead(4)
  assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: textFile } } }, state, shortSpy.fn), { decision: 'ask' })
  assert.equal(shortSpy.stats().calls, 3)
  assert.equal(shortSpy.stats().totalBytes, 12)
  assert.equal(shortSpy.stats().maxLen, 12)
})

test('header-first reading preserves short-read loops, tiny image denial, partial JPEG copy, and header EOF handling', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-img-head-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')

  const makeChunked = (maxChunk = Infinity) => {
    let calls = 0
    let totalBytes = 0
    const fn = (fd, buf, off, len, pos) => {
      calls++
      const n = readSync(fd, buf, off, Math.min(len, maxChunk), pos)
      totalBytes += n
      return n
    }
    return { fn, stats: () => ({ calls, totalBytes }) }
  }

  const webp = Buffer.concat([Buffer.from('RIFF'), Buffer.from([12, 0, 0, 0]), Buffer.from('WEBPVP8 '), Buffer.alloc(4)])
  const gif = Buffer.from('GIF89a......;')
  for (const [name, data] of [['ok.jpg', jpeg], ['ok.png', png], ['ok.gif', gif], ['ok.webp', webp]]) {
    const file = join(dir, name)
    writeFileSync(file, data)
    const spy = makeChunked(4)
    assert.deepEqual(decide({ toolCall: { name: 'read_file', args: { Path: file } } }, state, spy.fn), { decision: 'ask' })
    assert.equal(spy.stats().totalBytes, data.length, `${name} must read every byte across short header+body reads`)
    assert.ok(spy.stats().calls > 3, `${name} must loop across 4-byte short reads`)
  }

  // Truncated JPEG with 4-byte short reads still produces the identical .partial.jpg copy.
  const cutJpg = jpeg.subarray(0, jpeg.length - 3)
  const cutJpgFile = join(dir, 'cut.jpg')
  writeFileSync(cutJpgFile, cutJpg)
  const cutJpgSpy = makeChunked(4)
  const cutJpgRes = decide({ toolCall: { name: 'read_file', args: { Path: cutJpgFile } } }, state, cutJpgSpy.fn)
  assert.equal(cutJpgRes.decision, 'deny')
  assert.equal(cutJpgSpy.stats().totalBytes, cutJpg.length)
  const copy = /readable as a separate copy: (\S+)$/.exec(cutJpgRes.reason)?.[1]
  assert.ok(copy)
  assert.deepEqual(readFileSync(copy), Buffer.concat([cutJpg, Buffer.from([0xff, 0xd9])]))

  // Truncated WebP across 4-byte short reads is still denied.
  const cutWebp = webp.subarray(0, 14)
  const cutWebpFile = join(dir, 'cut.webp')
  writeFileSync(cutWebpFile, cutWebp)
  const cutWebpSpy = makeChunked(4)
  assert.equal(decide({ toolCall: { name: 'read_file', args: { Path: cutWebpFile } } }, state, cutWebpSpy.fn).decision, 'deny')
  assert.equal(cutWebpSpy.stats().totalBytes, cutWebp.length)

  // Tiny truncated images <= 12 bytes are still denied without a second read.
  for (const [name, data] of [
    ['tiny.jpg', Buffer.from([0xff, 0xd8, 0xff])],
    ['tiny.png', png.subarray(0, 8)],
    ['tiny.gif', Buffer.from('GIF89a')],
    ['tiny.webp', webp.subarray(0, 12)],
  ]) {
    const file = join(dir, name)
    writeFileSync(file, data)
    const spy = makeChunked()
    const res = decide({ toolCall: { name: 'read_file', args: { Path: file } } }, state, spy.fn)
    assert.equal(res.decision, 'deny', `${name} must still be denied`)
    assert.equal(spy.stats().calls, 1)
    assert.equal(spy.stats().totalBytes, data.length)
  }

  // Early EOF during the 12-byte header read stops looping and denies incomplete image bytes.
  const jpgFile = join(dir, 'eof-in-head.jpg')
  writeFileSync(jpgFile, jpeg)
  let eofCalls = 0
  const headerEof = (fd, buf, off, len, pos) => (++eofCalls === 1 ? readSync(fd, buf, off, Math.min(len, 5), pos) : 0)
  const denied = decide({ toolCall: { name: 'read_file', args: { Path: jpgFile } } }, state, headerEof)
  assert.equal(denied.decision, 'deny')
  assert.equal(eofCalls, 2)
})

test('cumulative per-conversation image budget enforces count and byte caps, isolates sessions, and resets via clearMediaBudget (#31201)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-budget-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const convA = '11111111-2222-4333-8444-555555555555'
  const convB = 'aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee'
  const imgFile = join(dir, 'photo.jpg')
  writeFileSync(imgFile, jpeg)
  const cutFile = join(dir, 'cut.jpg')
  writeFileSync(cutFile, jpeg.subarray(0, jpeg.length - 3))

  // Corrupt/truncated images deny without consuming the conversation budget.
  const cutRes = decide({ conversationId: convA, toolCall: { name: 'read_file', args: { Path: cutFile } } }, state, undefined, { maxImages: 2, maxBytes: 1024 })
  assert.equal(cutRes.decision, 'deny')
  assert.match(cutRes.reason, /truncated/)

  // Valid reads count against maxImages; the (maxImages + 1)-th read is denied with actionable guidance.
  for (let i = 0; i < 2; i++) {
    assert.deepEqual(
      decide({ conversationId: convA, toolCall: { name: 'read_file', args: { Path: imgFile } } }, state, undefined, { maxImages: 2, maxBytes: 1024 }),
      { decision: 'ask' },
    )
  }
  const overCount = decide({ conversationId: convA, toolCall: { name: 'read_file', args: { Path: imgFile } } }, state, undefined, { maxImages: 2, maxBytes: 1024 })
  assert.equal(overCount.decision, 'deny')
  assert.match(overCount.reason, /image payload budget \(2\/2 images/)
  assert.match(overCount.reason, /subagent|contact sheet|fresh context/)

  // A different conversation keeps its own fresh budget.
  assert.deepEqual(
    decide({ conversationId: convB, toolCall: { name: 'read_file', args: { Path: imgFile } } }, state, undefined, { maxImages: 2, maxBytes: 1024 }),
    { decision: 'ask' },
  )

  // Clearing the budget (e.g. after compaction or rewind) allows reads again.
  clearMediaBudget(state, convA)
  assert.deepEqual(
    decide({ conversationId: convA, toolCall: { name: 'read_file', args: { Path: imgFile } } }, state, undefined, { maxImages: 2, maxBytes: 1024 }),
    { decision: 'ask' },
  )

  // Cumulative byte budget blocks images that push total bytes over maxBytes without mutating recorded total.
  const bigJpg = Buffer.concat([jpeg.subarray(0, jpeg.length - 2), Buffer.alloc(600, 0x11), Buffer.from([0xff, 0xd9])])
  const bigFile = join(dir, 'big.jpg')
  writeFileSync(bigFile, bigJpg)
  let inspected = 0
  const overBytes = decide({ conversationId: convA, toolCall: { name: 'read_file', args: { Path: bigFile } } }, state,
    (...args) => { const n = readSync(...args); inspected += n; return n }, { maxImages: 8, maxBytes: 500 })
  assert.equal(inspected, 12, 'an image larger than the entire budget needs only a header check')
  assert.equal(overBytes.decision, 'deny')
  assert.match(overBytes.reason, /image payload budget/)

  // Transcript path UUID and env ANTIGRAVITY_CONVERSATION_ID fallbacks both scope the budget.
  const convC = '22222222-3333-4444-8555-666666666666'
  const tPath = join(dir, 'brain', convC, '.system_generated', 'logs', 'transcript.jsonl')
  assert.deepEqual(
    decide({ transcriptPath: tPath, toolCall: { name: 'read_file', args: { Path: imgFile } } }, state, undefined, { maxImages: 1, maxBytes: 1024 }),
    { decision: 'ask' },
  )
  assert.equal(
    decide({ toolCall: { name: 'read_file', args: { Path: imgFile } } }, state, undefined, {
      maxImages: 1, maxBytes: 1024, env: { ANTIGRAVITY_CONVERSATION_ID: convC },
    }).decision,
    'deny',
  )

  // Giant > 64 MiB image file is denied via budget without reading the entire file.
  const hugeImg = join(dir, 'huge.jpg')
  writeFileSync(hugeImg, jpeg)
  truncateSync(hugeImg, (65 << 20))
  const hugeRes = decide({ conversationId: convB, toolCall: { name: 'read_file', args: { Path: hugeImg } } }, state)
  assert.equal(hugeRes.decision, 'deny')
  assert.match(hugeRes.reason, /image payload budget/)
  assert.equal(MEDIA_BUDGET_DEFAULTS.maxImages, 8)
  assert.equal(MEDIA_BUDGET_DEFAULTS.maxBytes, 6 << 20)
})

test('three batches of valid JPEGs share the byte limit across read_file and view_file (#31201)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-image-batches-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'photo.jpg')
  const conversationId = '11111111-2222-4333-8444-555555555555'
  const read = name => decide({ conversationId, toolCall: { name, args: { Path: file } } }, dir, undefined, { env: {} })
  const photo = size => writeFileSync(file, Buffer.concat([jpeg.subarray(0, -2), Buffer.alloc(size - jpeg.length), jpeg.subarray(-2)]))
  photo(900 * 1024)
  const batch = (n, name) => Array.from({ length: n }, () => read(name).decision)
  assert.deepEqual(batch(3, 'read_file'), ['ask', 'ask', 'ask'])
  assert.deepEqual(batch(5, 'view_file'), ['ask', 'ask', 'ask', 'deny', 'deny'])
  assert.deepEqual(batch(6, 'read_file'), Array(6).fill('deny'))
  // Six full-size images fit. Rejected reads leave exactly enough room for the smaller seventh.
  photo(MEDIA_BUDGET_DEFAULTS.maxBytes - 6 * 900 * 1024)
  assert.equal(read('read_file').decision, 'ask')
  photo(jpeg.length)
  assert.equal(read('read_file').decision, 'deny')
})

test('a busy budget never admits an uncounted image or loses the current reservation (#31201)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-image-lock-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'photo.jpg')
  writeFileSync(file, jpeg)
  const conversationId = '11111111-2222-4333-8444-555555555555'
  const lock = join(dir, conversationId + '.budget.lock')
  writeFileSync(lock, '')
  const read = () => decide({ conversationId, toolCall: { name: 'read_file', args: { Path: file } } }, dir, undefined, { maxImages: 1 })
  assert.equal(read().decision, 'deny')
  assert.ok(existsSync(lock))
  rmSync(lock)
  assert.equal(read().decision, 'ask')
  assert.equal(read().decision, 'deny')
})

test('an unreadable reservation cannot reset the image budget (#31201)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-image-budget-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'photo.jpg')
  const conversationId = '11111111-2222-4333-8444-555555555555'
  const budget = join(dir, conversationId + '.budget')
  writeFileSync(file, jpeg)
  writeFileSync(budget, '2 ')
  const read = () => decide({ conversationId, toolCall: { name: 'read_file', args: { Path: file } } }, dir)
  assert.equal(read().decision, 'deny')
  assert.equal(readFileSync(budget, 'utf8'), '2 ')
  clearMediaBudget(dir, conversationId)
  assert.equal(read().decision, 'ask')
})

test('parallel media-guard hooks serialize per-conversation image budget enforcement without races (#31201)', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-parallel-budget-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const conv = '33333333-4444-4555-8666-777777777777'
  const file = join(dir, 'shot.jpg')
  writeFileSync(file, jpeg)
  const payload = JSON.stringify({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: file } } })
  const runAsync = () => new Promise((resolve, reject) => {
    const child = execFile(process.execPath, [SCRIPT, '--state', state], {
      env: { ...process.env, PERSONA_AGY_MEDIA_MAX_IMAGES: '3', PERSONA_AGY_MEDIA_MAX_BYTES: String(1 << 20) },
    }, (err, stdout) => {
      if (err) reject(err)
      else resolve(JSON.parse(stdout.toString()))
    })
    child.stdin.end(payload)
  })
  const answers = await Promise.all(Array.from({ length: 6 }, runAsync))
  assert.equal(answers.filter((a) => a.decision === 'ask').length, 3)
  assert.equal(answers.filter((a) => a.decision === 'deny').length, 3)
  const leftovers = readdirSync(state).filter((name) => name.endsWith('.tmp') || name.endsWith('.lock'))
  assert.deepEqual(leftovers, [])
})

test('mixed video, audio, PDF, and image reads share one cumulative inline media budget below 24 MiB (#32515)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-mixed-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const conv = '44444444-5555-4666-8777-888888888888'

  // Synthetic QuickTime .mov (ftypqt), legacy .mov (wide atom), MP4 (ftypisom), WebM, PDF, WAV, and a .ts code file.
  const movFtyp = join(dir, 'clip1.mov')
  writeFileSync(movFtyp, Buffer.concat([Buffer.from([0x00, 0x00, 0x00, 0x14, 0x66, 0x74, 0x79, 0x70, 0x71, 0x74, 0x20, 0x20]), Buffer.alloc(3_000_000)]))
  const movLegacy = join(dir, 'clip2.mov')
  writeFileSync(movLegacy, Buffer.concat([Buffer.from([0x00, 0x00, 0x00, 0x08, 0x77, 0x69, 0x64, 0x65, 0x00, 0x00, 0x00, 0x08]), Buffer.alloc(3_500_000)]))
  const mp4 = join(dir, 'demo.mp4')
  writeFileSync(mp4, Buffer.concat([Buffer.from([0x00, 0x00, 0x00, 0x18, 0x66, 0x74, 0x79, 0x70, 0x69, 0x73, 0x6f, 0x6d]), Buffer.alloc(1_000_000)]))
  const webm = join(dir, 'screen.webm')
  writeFileSync(webm, Buffer.concat([Buffer.from([0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81, 0x01, 0x42, 0xf7, 0x81]), Buffer.alloc(1_000_000)]))
  const pdf = join(dir, 'spec.pdf')
  writeFileSync(pdf, Buffer.concat([Buffer.from('%PDF-1.7\n%\xe2\xe3\xcf\xd3'), Buffer.alloc(1_000_000)]))
  const preview = join(dir, 'preview.jpg')
  writeFileSync(preview, Buffer.concat([jpeg.subarray(0, jpeg.length - 2), Buffer.alloc(400_000, 0x22), Buffer.from([0xff, 0xd9])]))
  const tsCode = join(dir, 'index.ts')
  writeFileSync(tsCode, 'export const answer = 42\n')

  // TypeScript .ts files are never mistaken for MPEG-TS video.
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: tsCode } } }, state), { decision: 'ask' })

  // Non-image inline media reads only the 12-byte header, never the whole multi-megabyte video.
  for (const [label, target] of [['mov', movFtyp], ['mp4', mp4], ['pdf', pdf]]) {
    let calls = 0
    let totalBytes = 0
    let maxLen = 0
    const spyRead = (fd, buf, off, len, pos) => {
      calls++
      maxLen = Math.max(maxLen, len)
      const n = readSync(fd, buf, off, len, pos)
      totalBytes += n
      return n
    }
    const res = decide({ conversationId: `55555555-6666-4777-8888-${label.padEnd(12, '0')}`, toolCall: { name: 'read_file', args: { Path: target } } }, state, spyRead)
    assert.deepEqual(res, { decision: 'ask' }, label)
    assert.deepEqual({ calls, totalBytes, maxLen }, { calls: 1, totalBytes: 12, maxLen: 12 }, label)
  }

  // Default cumulative budget (6 MiB, well below Antigravity's 24 MiB limit):
  // Reading a ~3 MiB QuickTime .mov + ~1 MiB MP4 + ~0.4 MiB JPEG succeeds (~4.4 MiB),
  // then a ~3.5 MiB legacy .mov pushes total past 6 MiB and is denied BEFORE crossing 24 MiB.
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: movFtyp } } }, state), { decision: 'ask' })
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'view_file', args: { AbsolutePath: mp4 } } }, state), { decision: 'ask' })
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: preview } } }, state), { decision: 'ask' })
  const blockedVideo = decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: movLegacy } } }, state)
  assert.equal(blockedVideo.decision, 'deny')
  assert.match(blockedVideo.reason, /inline media payload budget/)
  assert.match(blockedVideo.reason, /24 MiB|ffprobe|ffmpeg|subagent/)

  // A subsequent image that fits the remaining budget (~1.6 MiB left) is still allowed, proving the denied video did not charge the budget.
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: preview } } }, state), { decision: 'ask' })

  // A WebM + PDF reading past the remaining budget is also denied.
  const blockedPdf = decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: pdf } } }, state, undefined, { maxBytes: 5 << 20 })
  assert.equal(blockedPdf.decision, 'deny')
  assert.match(blockedPdf.reason, /inline media payload budget/)

  // Single oversized video (> default 6 MiB budget, e.g. 9 MiB QuickTime .mov) is denied even when conversationId is absent.
  const giantMov = join(dir, 'giant.mov')
  writeFileSync(giantMov, Buffer.from([0x00, 0x00, 0x00, 0x14, 0x66, 0x74, 0x79, 0x70, 0x71, 0x74, 0x20, 0x20]))
  truncateSync(giantMov, 9 << 20)
  const deniedWithoutConv = decide({ toolCall: { name: 'read_file', args: { Path: giantMov } } }, state)
  assert.equal(deniedWithoutConv.decision, 'deny')
  assert.match(deniedWithoutConv.reason, /inline media payload budget/)

  // Clearing the budget allows reading WebM in the same conversation again.
  clearMediaBudget(state, conv)
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: webm } } }, state), { decision: 'ask' })
})

test('media budget resets on new USER_INPUT turn, CHECKPOINT compaction, and rewind while enforcing per-turn caps (#35445)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-turn-reset-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  const state = join(agyDir, 'persona-media-guard')
  const conv = '66666666-7777-4888-9999-aaaaaaaaaaaa'
  const logsDir = join(agyDir, 'brain', conv, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const transcript = join(logsDir, 'transcript.jsonl')
  const writeSteps = (steps) => writeFileSync(transcript, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')

  const makeJpg = (size) => Buffer.concat([jpeg.subarray(0, -2), Buffer.alloc(Math.max(0, size - jpeg.length), 0x33), jpeg.subarray(-2)])
  const small14k = join(dir, 'tiny-14k.jpg')
  writeFileSync(small14k, makeJpg(14 * 1024))
  const medium = join(dir, 'medium.jpg')
  writeFileSync(medium, makeJpg(1024 * 1024))
  const env = { PERSONA_AGY_MEDIA_MAX_IMAGES: '8', PERSONA_AGY_MEDIA_MAX_BYTES: String(6 << 20) }
  const read = (path, extra = {}, now = 1_000_000) =>
    decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: path } }, ...extra }, state, undefined, { env, now })

  // Turn 1: hit the default 8-image cap; even a 14 KB image is rejected with exact remaining/file stats.
  const turn1 = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-19T01:00:00Z', content: 'turn 1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-19T01:00:01Z' },
  ]
  writeSteps(turn1)
  for (let i = 0; i < 8; i++) assert.deepEqual(read(small14k, { transcriptPath: transcript }, 1_000_000), { decision: 'ask' })
  const firstDeny = read(small14k, { transcriptPath: transcript }, 1_000_100)
  assert.equal(firstDeny.decision, 'deny')
  assert.match(firstDeny.reason, /8\/8 images/)
  assert.match(firstDeny.reason, /remaining images: 0/)
  assert.match(firstDeny.reason, /remaining bytes: \d+/)
  assert.match(firstDeny.reason, new RegExp(`file bytes: ${14 * 1024}`))
  assert.match(firstDeny.reason, /contact sheet/)
  assert.match(firstDeny.reason, /subagent/)

  // Same-batch sibling denial inside 2s window keeps exact stats and avoids repeating boilerplate.
  const siblingDeny = read(small14k, { transcriptPath: transcript }, 1_000_500)
  assert.equal(siblingDeny.decision, 'deny')
  assert.match(siblingDeny.reason, /image payload budget/)
  assert.match(siblingDeny.reason, /remaining images: 0/)
  assert.match(siblingDeny.reason, /remaining bytes: \d+/)
  assert.match(siblingDeny.reason, new RegExp(`file bytes: ${14 * 1024}`))
  assert.match(siblingDeny.reason, /Same-batch limit already reported\./)

  // After the 2s batch window expires, full guidance is emitted again.
  const laterDeny = read(small14k, { transcriptPath: transcript }, 1_003_000)
  assert.equal(laterDeny.decision, 'deny')
  assert.match(laterDeny.reason, /Limit reached for this turn; read a contact sheet or remaining images in a new turn or a subagent\./)

  // GENERIC output mentioning USER_INPUT / CHECKPOINT and SYSTEM USER_INPUT must NOT reset the budget.
  writeSteps([
    ...turn1,
    { step_index: 2, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: '2026-12-19T01:01:00Z', content: '{"type":"USER_INPUT","step_index":99} CHECKPOINT' },
    { step_index: 3, type: 'USER_INPUT', source: 'SYSTEM', status: 'DONE', created_at: '2026-12-19T01:01:01Z', content: 'wake' },
  ])
  assert.equal(read(small14k, { transcriptPath: transcript }, 1_004_000).decision, 'deny')

  // Turn 2 (omitting transcriptPath to verify state-sibling brain/ fallback): fresh quota admits 14 KB immediately.
  const turn2 = [
    ...turn1,
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-19T02:00:00Z', content: 'turn 2' },
  ]
  writeSteps(turn2)
  assert.deepEqual(read(small14k, {}, 2_000_000), { decision: 'ask' })
  // Fill remaining byte cap in turn 2 (already used 14 KB, so 6 * 1 MiB would exceed 6 MiB).
  for (let i = 0; i < 5; i++) assert.deepEqual(read(medium, {}, 2_000_000), { decision: 'ask' })
  const byteDeny = read(medium, {}, 2_000_100)
  assert.equal(byteDeny.decision, 'deny')
  assert.match(byteDeny.reason, /remaining images: 2/)
  assert.match(byteDeny.reason, new RegExp(`remaining bytes: ${(6 << 20) - 14 * 1024 - 5 * 1024 * 1024}`))
  assert.match(byteDeny.reason, new RegExp(`file bytes: ${1024 * 1024}`))

  // Context compaction CHECKPOINT resets the budget; RUNNING -> DONE at same step_index/created_at does not double-reset.
  writeSteps([
    ...turn2,
    { step_index: 5, type: 'CHECKPOINT', source: 'SYSTEM', status: 'RUNNING', created_at: '2026-12-19T02:30:00Z' },
  ])
  const envOne = { PERSONA_AGY_MEDIA_MAX_IMAGES: '1', PERSONA_AGY_MEDIA_MAX_BYTES: String(6 << 20) }
  assert.deepEqual(
    decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: small14k } } }, state, undefined, { env: envOne, now: 3_000_000 }),
    { decision: 'ask' },
  )
  writeSteps([
    ...turn2,
    { step_index: 5, type: 'CHECKPOINT', source: 'SYSTEM', status: 'DONE', created_at: '2026-12-19T02:30:00Z', content: '# Resuming' },
  ])
  assert.equal(
    decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: small14k } } }, state, undefined, { env: envOne, now: 3_000_100 }).decision,
    'deny',
  )

  // CORTEX_STEP_TYPE_USER_INPUT / CORTEX_STEP_SOURCE_USER_EXPLICIT also resets.
  writeSteps([
    ...turn2,
    { step_index: 6, type: 'CORTEX_STEP_TYPE_USER_INPUT', source: 'CORTEX_STEP_SOURCE_USER_EXPLICIT', status: 'DONE', created_at: '2026-12-19T03:00:00Z' },
  ])
  assert.deepEqual(
    decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: small14k } } }, state, undefined, { env: envOne, now: 4_000_000 }),
    { decision: 'ask' },
  )

  // Rewind to an earlier step_index or same step_index with a new created_at resets.
  writeSteps([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-19T03:30:00Z' },
  ])
  assert.deepEqual(
    decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: small14k } } }, state, undefined, { env: envOne, now: 4_500_000 }),
    { decision: 'ask' },
  )

  // Legacy epoch-less `<count> <bytes>` file at the old cap resets once a transcript turn marker is present.
  const budgetFile = join(state, `${conv}.budget`)
  writeFileSync(budgetFile, `8 ${6 << 20}\n`)
  assert.deepEqual(read(small14k, { transcriptPath: transcript }, 5_000_000), { decision: 'ask' })
})

test('turn epoch tail scan handles chunk boundaries, skips oversized GENERIC lines, and does not reset mid-turn (#35445)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-tail-scan-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const conv = '77777777-8888-4999-aaaa-bbbbbbbbbbbb'
  const transcript = join(dir, 'transcript.jsonl')
  const img = join(dir, 'shot.jpg')
  writeFileSync(img, jpeg)
  const opts = { maxImages: 1, maxBytes: 1024, now: 1_000_000 }

  // A >64 KiB + >256 KiB single GENERIC line after USER_INPUT still finds the USER_INPUT behind it,
  // and does not falsely reset on subsequent reads.
  const u1 = JSON.stringify({ step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-19T04:00:00Z' })
  const bigGeneric = JSON.stringify({ step_index: 2, type: 'GENERIC', status: 'DONE', content: 'x'.repeat(300 * 1024) })
  const pad = JSON.stringify({ step_index: 3, type: 'GENERIC', status: 'DONE', content: 'y'.repeat(70 * 1024) })
  writeFileSync(transcript, `${u1}\n${bigGeneric}\n${pad}\n`)
  assert.deepEqual(decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: img } } }, state, undefined, opts), { decision: 'ask' })
  assert.equal(decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: img } } }, state, undefined, opts).decision, 'deny')

  // If >2 MiB of GENERIC output pushes USER_INPUT out of the tail scan window, keep the current budget instead of resetting mid-turn.
  const hugeLines = Array.from({ length: 40 }, (_, i) => JSON.stringify({ step_index: 4 + i, type: 'GENERIC', status: 'DONE', content: 'z'.repeat(60 * 1024) })).join('\n')
  writeFileSync(transcript, `${u1}\n${hugeLines}\n`)
  assert.equal(decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: img } } }, state, undefined, opts).decision, 'deny')

  // As soon as a new CHECKPOINT arrives at the tail, budget resets immediately.
  const cp = JSON.stringify({ step_index: 44, type: 'CORTEX_STEP_TYPE_CHECKPOINT', status: 'DONE', created_at: '2026-12-19T04:10:00Z' })
  writeFileSync(transcript, `${u1}\n${hugeLines}\n${cp}\n`)
  assert.deepEqual(decide({ conversationId: conv, transcriptPath: transcript, toolCall: { name: 'read_file', args: { Path: img } } }, state, undefined, opts), { decision: 'ask' })
})

test('subagent SYSTEM_MESSAGE wakeups reset the per-turn media budget (#36806)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-sysmsg-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  const state = join(agyDir, 'persona-media-guard')
  const conv = '88888888-9999-4aaa-bbbb-cccccccccccc'
  const logsDir = join(agyDir, 'brain', conv, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const transcript = join(logsDir, 'transcript.jsonl')
  const writeSteps = (steps) => writeFileSync(transcript, steps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  const img = join(dir, 'shot.jpg')
  writeFileSync(img, jpeg)
  const opts = { maxImages: 3, maxBytes: 6 << 20, env: {} }
  const read = (now = 1_000_000, extra = {}) =>
    decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: img } }, ...extra }, state, undefined, { ...opts, now })

  // Turn 1: initial subagent prompt delivered as SYSTEM_MESSAGE.
  const t1 = [{ step_index: 0, type: 'SYSTEM_MESSAGE', source: 'SYSTEM', status: 'DONE', created_at: '2026-12-21T10:00:00Z', content: '<SYSTEM_MESSAGE>\n[Message] sender=parent content=verify boards\n</SYSTEM_MESSAGE>' }]
  writeSteps(t1)
  for (let i = 0; i < 3; i++) assert.deepEqual(read(1_000_000), { decision: 'ask' })
  assert.equal(read(1_000_100).decision, 'deny')

  // Same step_index + created_at update (e.g. RUNNING -> DONE) and non-system / GENERIC lookalikes must NOT reset.
  writeSteps([
    ...t1,
    { step_index: 1, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: '2026-12-21T10:01:00Z', content: '{"type":"SYSTEM_MESSAGE","step_index":99}' },
    { step_index: 2, type: 'SYSTEM_MESSAGE', source: 'MODEL', status: 'DONE', created_at: '2026-12-21T10:01:01Z', content: 'not a wake' },
    { step_index: 3, type: 'USER_INPUT', source: 'SYSTEM', status: 'DONE', created_at: '2026-12-21T10:01:02Z', content: 'still ignored' },
  ])
  assert.equal(read(1_003_000).decision, 'deny')

  // Turn 2: send_message wakeup recorded as SYSTEM_MESSAGE resets the count (including from state-sibling brain/ fallback).
  const t2 = [
    ...t1,
    { step_index: 4, type: 'SYSTEM_MESSAGE', source: 'SYSTEM', status: 'RUNNING', created_at: '2026-12-21T10:05:00Z', content: '<SYSTEM_MESSAGE>\n[Message] sender=parent content=second round\n</SYSTEM_MESSAGE>' },
  ]
  writeSteps(t2)
  assert.deepEqual(read(2_000_000), { decision: 'ask' })
  // RUNNING -> DONE at the same step_index/created_at keeps the same epoch (does not double-reset).
  writeSteps([...t2.slice(0, -1), { ...t2[t2.length - 1], status: 'DONE' }])
  assert.deepEqual(read(2_000_100), { decision: 'ask' })
  assert.deepEqual(read(2_000_200), { decision: 'ask' })
  assert.equal(read(2_000_300).decision, 'deny')

  // Turn 3: CORTEX_STEP_TYPE_SYSTEM_MESSAGE / CORTEX_STEP_SOURCE_SYSTEM and legacy `-` placeholder budget reset cleanly.
  writeFileSync(join(state, `${conv}.budget`), '8 4678335 - 1797840921723\n')
  writeSteps([
    ...t2,
    { step_index: 8, type: 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE', source: 'CORTEX_STEP_SOURCE_SYSTEM', status: 'DONE', created_at: '2026-12-21T10:10:00Z' },
  ])
  assert.deepEqual(read(3_000_000, { transcriptPath: transcript }), { decision: 'ask' })
  // Epoch prefix 's' parses cleanly on subsequent reads in the same turn.
  assert.match(readFileSync(join(state, `${conv}.budget`), 'utf8'), /^1 \d+ s8:[0-9a-f]{8}\n$/)
  assert.deepEqual(read(3_000_100, { transcriptPath: transcript }), { decision: 'ask' })

  // Turn 4: SYSTEM_MESSAGE with omitted source also resets.
  writeSteps([
    ...t2,
    { step_index: 12, type: 'SYSTEM_MESSAGE', created_at: '2026-12-21T10:15:00Z', content: 'wake without source' },
  ])
  assert.deepEqual(read(4_000_000, { transcriptPath: transcript }), { decision: 'ask' })
})

test('windowed VideoOptions, AudioOptions, and DocumentOptions reads bypass raw file size cap while keeping raw and image guards intact (#36806)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-window-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const conv = '99999999-aaaa-4bbb-cccc-dddddddddddd'
  const mp4 = join(dir, 'recording.mp4')
  writeFileSync(mp4, Buffer.from([0x00, 0x00, 0x00, 0x18, 0x66, 0x74, 0x79, 0x70, 0x69, 0x73, 0x6f, 0x6d]))
  truncateSync(mp4, 29_103_903)
  const wav = join(dir, 'audio.wav')
  writeFileSync(wav, Buffer.concat([Buffer.from('RIFF'), Buffer.from([0xf4, 0xff, 0, 0]), Buffer.from('WAVEfmt ')]))
  truncateSync(wav, 12 << 20)
  const pdf = join(dir, 'slides.pdf')
  writeFileSync(pdf, Buffer.from('%PDF-1.7\n%\xe2\xe3\xcf\xd3'))
  truncateSync(pdf, 15 << 20)
  const bigJpg = join(dir, 'huge.jpg')
  writeFileSync(bigJpg, jpeg)
  truncateSync(bigJpg, 9 << 20)
  const cutJpg = join(dir, 'cut.jpg')
  writeFileSync(cutJpg, jpeg.subarray(0, jpeg.length - 3))
  const smallJpg = join(dir, 'thumb.jpg')
  writeFileSync(smallJpg, jpeg)

  // Sampled MP4 (29.1 MB) with VideoOptions passes at 0/8 and reads only the 12-byte magic header.
  let headerBytes = 0
  const spyRead = (fd, buf, off, len, pos) => {
    const n = readSync(fd, buf, off, len, pos)
    headerBytes += n
    return n
  }
  assert.deepEqual(decide({
    conversationId: conv,
    toolCall: { name: 'read_file', args: { Path: mp4, VideoOptions: { StartTime: 0, EndTime: 60000, FPS: 0.5 } } },
  }, state, spyRead), { decision: 'ask' })
  assert.equal(headerBytes, 12)
  assert.equal(existsSync(join(state, `${conv}.budget`)), false)

  // Empty VideoOptions, AudioOptions, and DocumentOptions also bypass raw disk fstat size checks.
  for (const args of [
    { Path: mp4, VideoOptions: {} },
    { Path: wav, AudioOptions: { StartTime: 0, EndTime: 300000 } },
    { Path: pdf, DocumentOptions: { StartPage: 1, EndPage: 10, ContentLayers: ['page_text'] } },
  ]) {
    assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args } }, state), { decision: 'ask' })
  }

  // Raw reads without options or with null/array/primitive options remain blocked against 6 MiB.
  for (const extra of [{}, { VideoOptions: null }, { VideoOptions: [] }, { VideoOptions: 'bad' }]) {
    const denied = decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: mp4, ...extra } } }, state)
    assert.equal(denied.decision, 'deny')
    assert.match(denied.reason, /windowed options \(VideoOptions\/AudioOptions\/DocumentOptions\)/)
  }

  // Inline images can never bypass size or truncation checks by attaching VideoOptions.
  assert.equal(decide({
    conversationId: conv,
    toolCall: { name: 'read_file', args: { Path: bigJpg, VideoOptions: {} } },
  }, state).decision, 'deny')
  assert.match(decide({
    conversationId: conv,
    toolCall: { name: 'read_file', args: { Path: cutJpg, VideoOptions: {} } },
  }, state).reason, /truncated/)

  // Windowed media reads do not consume image count/byte slots from an active turn budget.
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: smallJpg } } }, state), { decision: 'ask' })
  assert.deepEqual(decide({
    conversationId: conv,
    toolCall: { name: 'read_file', args: { Path: mp4, VideoOptions: { FPS: 0.2 } } },
  }, state), { decision: 'ask' })
  assert.match(readFileSync(join(state, `${conv}.budget`), 'utf8'), new RegExp(`^1 ${jpeg.length}\\n$`))
})

test('denial guidance distinguishes 8/8 count cap from byte cap so contact sheets do not deadlock (#36806)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-media-guard-guidance-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const conv = 'aaaaaaaa-1111-4222-8333-444444444444'
  const makeJpg = (size) => Buffer.concat([jpeg.subarray(0, -2), Buffer.alloc(Math.max(0, size - jpeg.length), 0x44), jpeg.subarray(-2)])
  const sheet = join(dir, 'sheet.jpg')
  writeFileSync(sheet, makeJpg(200 * 1024))
  const big = join(dir, 'big.jpg')
  writeFileSync(big, makeJpg(1024 * 1024))
  const opts = { maxImages: 2, maxBytes: 1224 * 1024, env: {} }

  // Byte-limit hit while image slots remain: guidance states exact remaining bytes and a fitting contact sheet passes.
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: big } } }, state, undefined, { ...opts, now: 1_000_000 }), { decision: 'ask' })
  const byteDeny = decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: big } } }, state, undefined, { ...opts, now: 1_000_100 })
  assert.equal(byteDeny.decision, 'deny')
  assert.match(byteDeny.reason, /remaining images: 1/)
  assert.match(byteDeny.reason, new RegExp(`Use a smaller contact sheet \\(within ${200 * 1024} bytes\\) or a subagent\\.`))
  assert.deepEqual(decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: sheet } } }, state, undefined, { ...opts, now: 1_000_200 }), { decision: 'ask' })

  // Count-limit hit (2/2): guidance explicitly directs retries to a new turn or subagent instead of same-turn contact sheet.
  const countDeny = decide({ conversationId: conv, toolCall: { name: 'read_file', args: { Path: sheet } } }, state, undefined, { ...opts, now: 1_003_000 })
  assert.equal(countDeny.decision, 'deny')
  assert.match(countDeny.reason, /2\/2 images/)
  assert.match(countDeny.reason, /Limit reached for this turn; read a contact sheet or remaining images in a new turn or a subagent\./)
  assert.doesNotMatch(countDeny.reason, /Use a contact sheet or a subagent\./)
})
