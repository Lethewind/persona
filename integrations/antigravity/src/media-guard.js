import { createHash, randomBytes } from 'node:crypto'
import {
  accessSync,
  closeSync,
  constants,
  existsSync,
  fstatSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { delimiter, dirname, join, resolve } from 'node:path'

const GUARD_PLUGIN = 'persona-media-guard'
const PASS = { decision: 'ask' }
const PNG = '\x89PNG\r\n\x1a\n'
const MAX_READ_BYTES = 64 << 20
const MEDIA_BUDGET_DEFAULTS = { maxImages: 8, maxBytes: 6 << 20 }
const CONV_ID_RE = /^[a-z0-9_-]{8,80}$/i
const BRAIN_UUID_RE = /[/\\]brain[/\\]([\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12})[/\\]/i
const MAX_TRANSCRIPT_SCAN_BYTES = 2 << 20
const TRANSCRIPT_CHUNK_BYTES = 64 << 10
const MAX_EPOCH_LINE_BYTES = 256 << 10
const BATCH_DENY_WINDOW_MS = 2_000
const BUDGET_RE = /^(\d+) (\d+)(?: (-|[ucs]o?\d+(?::[0-9a-f]{8})?)(?: (\d+))?)?$/
const LOCK_STALE_MS = 5_000
const LOCK_WAIT_MS = 150
const SLEEP_BUF = new Int32Array(new SharedArrayBuffer(4))

export function stableNodePath(node, path = process.env.PATH || '', executable = (candidate) => {
  try { accessSync(candidate, constants.X_OK); return statSync(candidate).isFile() } catch { return false }
}) {
  if (!node.includes('/Cellar/')) return node
  // Keep the symlink path: resolving it would pin the hook to a Homebrew version again.
  const candidates = ['/opt/homebrew/bin/node', '/usr/local/bin/node',
    ...path.split(delimiter).filter(Boolean).map((dir) => resolve(dir, 'node'))]
  const stable = candidates.find((candidate) => !candidate.includes('/Cellar/') && executable(candidate))
  if (!stable) throw new Error('no stable Node.js binary found outside Homebrew Cellar')
  return stable
}

const bad = (mime, scan) => ({ ok: false, mime, reason: 'truncated', ...(scan ? { scan } : {}) })
const hasCopy = (p, n) => { try { const s = lstatSync(p); return s.isFile() && s.size === n } catch { return false } }
const at = (b, i, s) => b.subarray(i, i + s.length).toString('latin1') === s
const isImage = (b) => (b[0] === 255 && b[1] === 216 && b[2] === 255) || at(b, 0, PNG) || at(b, 0, 'GIF87a') || at(b, 0, 'GIF89a') || (at(b, 0, 'RIFF') && at(b, 8, 'WEBP'))
const QT_ATOMS = ['moov', 'mdat', 'wide', 'free', 'skip', 'pnot']
const isInlineMedia = (b, path) =>
  (b.length >= 8 && at(b, 4, 'ftyp')) ||
  (b.length >= 8 && /\.(?:mov|qt)$/i.test(path) && QT_ATOMS.some((t) => at(b, 4, t))) ||
  (b.length >= 4 && b[0] === 0x1a && b[1] === 0x45 && b[2] === 0xdf && b[3] === 0xa3) ||
  (b.length >= 12 && at(b, 0, 'RIFF') && (at(b, 8, 'AVI ') || at(b, 8, 'WAVE'))) ||
  (b.length >= 4 && at(b, 0, 'FLV\x01')) ||
  (b.length >= 8 && b[0] === 0x30 && b[1] === 0x26 && b[2] === 0xb2 && b[3] === 0x75 && b[4] === 0x8e && b[5] === 0x66 && b[6] === 0xcf && b[7] === 0x11) ||
  (b.length >= 4 && at(b, 0, 'OggS')) ||
  (b.length >= 4 && at(b, 0, 'fLaC')) ||
  (b.length >= 12 && at(b, 0, 'FORM') && (at(b, 8, 'AIFF') || at(b, 8, 'AIFC'))) ||
  (b.length >= 4 && ((at(b, 0, 'ID3') && b[3] >= 2 && b[3] <= 4) || (b[0] === 0xff && (b[1] & 0xe0) === 0xe0 && /\.(?:mp3|aac)$/i.test(path)))) ||
  (b.length >= 4 && b[0] === 0 && b[1] === 0 && b[2] === 1 && (b[3] === 0xba || b[3] === 0xb3)) ||
  (b.length >= 5 && at(b, 0, '%PDF-')) ||
  (b.length >= 4 && (at(b, 0, 'II*\x00') || at(b, 0, 'MM\x00*'))) ||
  (b.length >= 10 && at(b, 0, 'BM') && b[6] === 0 && b[7] === 0 && b[8] === 0 && b[9] === 0 && /\.bmp$/i.test(path))

function readRange(fd, buf, off, end, read, pos = 0) {
  while (off < end) {
    const n = read(fd, buf, off, end - off, pos + off)
    if (n <= 0) break
    off += n
  }
  return off
}

function inspectImage(buf) {
  if (buf[0] === 255 && buf[1] === 216 && buf[2] === 255) {
    for (let i = 2; i + 4 <= buf.length;) {
      const m = buf[i + 1]
      if (buf[i] !== 255) return { ok: false, mime: 'image/jpeg', reason: 'corrupt' }
      if (m === 255 || m === 1 || (m >= 208 && m <= 215)) { i += m === 255 ? 1 : 2; continue }
      if (m === 217) break
      const end = i + 2 + buf.readUInt16BE(i + 2)
      if (end > buf.length) return bad('image/jpeg')
      if (m === 218) return buf.indexOf(Buffer.from([255, 217]), end) < 0 ? bad('image/jpeg', end < buf.length) : { ok: true, mime: 'image/jpeg' }
      i = end
    }
    return buf.length >= 4 && buf.readUInt16BE(buf.length - 2) === 65497 ? { ok: true, mime: 'image/jpeg' } : bad('image/jpeg')
  }
  if (at(buf, 0, PNG)) {
    for (let i = 8; i + 12 <= buf.length;) {
      const type = buf.subarray(i + 4, i + 8).toString('latin1')
      i += 12 + buf.readUInt32BE(i)
      if (i <= buf.length && type === 'IEND') return { ok: true, mime: 'image/png' }
    }
    return bad('image/png')
  }
  if (at(buf, 0, 'GIF87a') || at(buf, 0, 'GIF89a')) {
    let end = buf.length
    while (end > 0 && buf[end - 1] === 0) end--
    return buf[end - 1] === 59 ? { ok: true, mime: 'image/gif' } : bad('image/gif')
  }
  return at(buf, 0, 'RIFF') && at(buf, 8, 'WEBP')
    ? (8 + buf.readUInt32LE(4) <= buf.length ? { ok: true, mime: 'image/webp' } : bad('image/webp'))
    : { ok: true }
}

function readMediaFile(path, read, maxBytes) {
  const fd = openSync(path, 'r')
  try {
    const st = fstatSync(fd)
    const { size } = st
    if (!st.isFile() || !size) return
    const headLen = Math.min(size, 12)
    const head = Buffer.alloc(headLen)
    const headOff = readRange(fd, head, 0, headLen, read)
    const h = head.subarray(0, headOff)
    const image = isImage(h)
    if (!image && !isInlineMedia(h, path)) return
    if (!image || size > Math.min(MAX_READ_BYTES, maxBytes)) return { image, size }
    if (headOff < headLen || size === headLen) return { image, size, buf: h }
    const buf = Buffer.alloc(size)
    head.copy(buf)
    return { image, size, buf: buf.subarray(0, readRange(fd, buf, headOff, size, read)) }
  } finally {
    closeSync(fd)
  }
}

function posInt(value, fallback) {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : fallback
}

function conversationKey(payload, env) {
  const transcript = payload?.transcriptPath || payload?.transcript_path
  for (const id of [payload?.conversationId, payload?.conversation_id, payload?.cascadeId, payload?.sessionId,
    payload?.session_id, typeof transcript === 'string' && BRAIN_UUID_RE.exec(transcript)?.[1], env?.ANTIGRAVITY_CONVERSATION_ID]) {
    if (typeof id === 'string' && CONV_ID_RE.test(id.trim())) return id.trim().toLowerCase()
  }
}

function transcriptPathFor(payload, state, key) {
  const explicit = payload?.transcriptPath || payload?.transcript_path
  if (typeof explicit === 'string' && explicit) return explicit
  if (typeof state === 'string' && state && key && dirname(state) !== state) {
    return join(dirname(state), 'brain', key, '.system_generated', 'logs', 'transcript.jsonl')
  }
}

const WINDOW_MEDIA_OPTIONS = ['VideoOptions', 'AudioOptions', 'DocumentOptions']
const hasWindowOptions = (args) => WINDOW_MEDIA_OPTIONS.some((k) => {
  const v = args[k]
  return Boolean(v) && typeof v === 'object' && !Array.isArray(v)
})

function stepEpoch(line, lineOff) {
  if (!line || (!line.includes('USER_INPUT') && !line.includes('CHECKPOINT') && !line.includes('SYSTEM_MESSAGE'))) return null
  let step
  try { step = JSON.parse(line) } catch { return null }
  if (!step || typeof step !== 'object') return null
  const type = typeof step.type === 'string' ? step.type.trim() : ''
  const isCompact = type === 'CHECKPOINT' || type === 'CORTEX_STEP_TYPE_CHECKPOINT'
  const src = typeof step.source === 'string' ? step.source.trim() : ''
  const isUser = (type === 'USER_INPUT' || type === 'CORTEX_STEP_TYPE_USER_INPUT') &&
    (!src || src === 'USER_EXPLICIT' || src === 'CORTEX_STEP_SOURCE_USER_EXPLICIT')
  const isSystem = (type === 'SYSTEM_MESSAGE' || type === 'CORTEX_STEP_TYPE_SYSTEM_MESSAGE') &&
    (!src || src === 'SYSTEM' || src === 'CORTEX_STEP_SOURCE_SYSTEM')
  if (!isCompact && !isUser && !isSystem) return null
  const posKey = Number.isInteger(step.step_index) && step.step_index >= 0 ? step.step_index : `o${lineOff}`
  const at = typeof step.created_at === 'string' ? step.created_at.trim() : ''
  const prefix = isCompact ? 'c' : isSystem ? 's' : 'u'
  return `${prefix}${posKey}${at ? `:${createHash('sha256').update(at).digest('hex').slice(0, 8)}` : ''}`
}

function readTurnEpoch(file) {
  if (!file) return null
  let fd
  try {
    fd = openSync(file, 'r')
    const st = fstatSync(fd)
    if (!st.isFile() || !st.size) return null
    const minPos = Math.max(0, st.size - MAX_TRANSCRIPT_SCAN_BYTES)
    let end = st.size
    let carry = Buffer.alloc(0)
    let skipLong = false
    while (end > minPos) {
      const start = Math.max(minPos, end - TRANSCRIPT_CHUNK_BYTES)
      const len = end - start
      const chunk = Buffer.allocUnsafe(len)
      if (readRange(fd, chunk, 0, len, readSync, start) < len) return null
      let lineEnd = len
      for (;;) {
        const nl = chunk.lastIndexOf(10, lineEnd - 1)
        if (nl < 0) {
          if (skipLong) break
          const slice = chunk.subarray(0, lineEnd)
          const piece = carry.length ? Buffer.concat([slice, carry]) : slice
          if (piece.length > MAX_EPOCH_LINE_BYTES) {
            carry = Buffer.alloc(0)
            skipLong = true
          } else if (start === 0) {
            const ep = stepEpoch(piece.toString('utf8').trim(), 0)
            if (ep) return ep
          } else {
            carry = piece
          }
          break
        }
        const lineStart = nl + 1
        if (!skipLong && (lineEnd > lineStart || carry.length)) {
          const slice = chunk.subarray(lineStart, lineEnd)
          const rawLine = carry.length ? Buffer.concat([slice, carry]) : slice
          if (rawLine.length <= MAX_EPOCH_LINE_BYTES) {
            const ep = stepEpoch(rawLine.toString('utf8').trim(), start + lineStart)
            if (ep) return ep
          }
        }
        carry = Buffer.alloc(0)
        skipLong = false
        lineEnd = nl
        if (lineEnd === 0) break
      }
      end = start
    }
    return null
  } catch {
    return null
  } finally {
    if (fd !== undefined) closeSync(fd)
  }
}

function withBudgetLock(state, key, fn) {
  const file = join(state, `${key}.budget`)
  const lockPath = file + '.lock'
  const deadline = Date.now() + LOCK_WAIT_MS
  for (;;) {
    try {
      closeSync(openSync(lockPath, 'wx', 0o600))
      break
    } catch (err) {
      if (err?.code !== 'EEXIST' || Date.now() >= deadline) throw err
      const lock = statSync(lockPath, { throwIfNoEntry: false })
      if (!lock) continue
      if (Date.now() - lock.mtimeMs > LOCK_STALE_MS) { rmSync(lockPath, { force: true }); continue }
      Atomics.wait(SLEEP_BUF, 0, 0, 5)
    }
  }
  try {
    return fn(file)
  } finally {
    rmSync(lockPath, { force: true })
  }
}

function atomic(file, data) {
  const tmp = `${file}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`
  try {
    writeFileSync(tmp, data, { mode: 0o600 })
    renameSync(tmp, file)
  } finally {
    rmSync(tmp, { force: true })
  }
}

function formatBudgetDenial(path, { image, size }, count, bytes, { maxImages, maxBytes }, sameBatch) {
  const unit = image ? 'images' : 'files'
  const remCount = Math.max(0, maxImages - count)
  const remBytes = Math.max(0, maxBytes - bytes)
  const core = `${path} (${size} bytes) exceeds the ${image ? 'image' : 'inline media'} payload budget (${count}/${maxImages} ${unit}, ${bytes}/${maxBytes} bytes; remaining ${unit}: ${remCount}, remaining bytes: ${remBytes}, file bytes: ${size}).`
  const guidance = sameBatch
    ? 'Same-batch limit already reported.'
    : remCount === 0
      ? `Limit reached for this turn; read a contact sheet or remaining ${unit} in a new turn or a subagent.`
      : image
        ? `Use a smaller contact sheet (within ${remBytes} bytes) or a subagent.`
        : 'Use windowed options (VideoOptions/AudioOptions/DocumentOptions) or a subagent.'
  return { decision: 'deny', reason: `${core} ${guidance}` }
}

function writeBudget(file, count, bytes, epoch, deniedAt) {
  atomic(file, deniedAt > 0
    ? `${count} ${bytes} ${epoch || '-'} ${deniedAt}\n`
    : `${count} ${bytes}${epoch ? ` ${epoch}` : ''}\n`)
}

function checkMediaBudget(path, media, state, key, limits, epoch, now) {
  if (media.size > limits.maxBytes) return formatBudgetDenial(path, media, 0, 0, limits, false)
  if (!key || !state) return PASS
  try {
    mkdirSync(state, { recursive: true, mode: 0o700 })
    return withBudgetLock(state, key, file => {
      const used = statSync(file, { throwIfNoEntry: false }) ? readFileSync(file, 'utf8').trim() : '0 0'
      const m = BUDGET_RE.exec(used)
      if (!m) throw new Error()
      let count = Number(m[1])
      let bytes = Number(m[2])
      let storedEpoch = m[3] && m[3] !== '-' ? m[3] : ''
      let deniedAt = m[4] ? Number(m[4]) : 0
      if (epoch && epoch !== storedEpoch) {
        count = 0
        bytes = 0
        storedEpoch = epoch
        deniedAt = 0
      }
      if (count >= limits.maxImages || bytes + media.size > limits.maxBytes) {
        const sameBatch = deniedAt > 0 && now >= deniedAt && now - deniedAt < BATCH_DENY_WINDOW_MS
        if (!sameBatch) writeBudget(file, count, bytes, storedEpoch, now)
        return formatBudgetDenial(path, media, count, bytes, limits, sameBatch)
      }
      writeBudget(file, count + 1, bytes + media.size, storedEpoch, 0)
      return PASS
    })
  } catch {
    return { decision: 'deny', reason: 'Media budget unavailable. Try again later.' }
  }
}

function clearMediaBudget(state, conversationId) {
  try {
    const key = conversationKey({ conversationId })
    if (state && key) withBudgetLock(state, key, file => rmSync(file, { force: true }))
  } catch {}
}

function decide(payload, state, read = readSync, opts) {
  try {
    const args = payload?.toolCall?.args || {}
    const path = ['Path', 'AbsolutePath', 'path', 'file_path'].map((k) => args[k]).find((v) => typeof v === 'string' && v)
    const env = opts?.env ?? process.env
    const limits = {
      maxImages: posInt(opts?.maxImages ?? env?.PERSONA_AGY_MEDIA_MAX_IMAGES, MEDIA_BUDGET_DEFAULTS.maxImages),
      maxBytes: posInt(opts?.maxBytes ?? env?.PERSONA_AGY_MEDIA_MAX_BYTES, MEDIA_BUDGET_DEFAULTS.maxBytes),
    }
    const media = path && readMediaFile(path, read, limits.maxBytes)
    if (!media) return PASS
    if (!media.image && hasWindowOptions(args)) return PASS
    const { buf } = media
    const found = buf && inspectImage(buf)
    if (!found || found.ok) {
      const key = conversationKey(payload, env)
      const epoch = key && state && media.size <= limits.maxBytes
        ? readTurnEpoch(transcriptPathFor(payload, state, key))
        : null
      return checkMediaBudget(path, media, state, key, limits, epoch, opts?.now ?? Date.now())
    }
    let reason = `${path} is a ${found.mime} picture that is ${found.reason === 'truncated' ? 'cut short (truncated)' : 'damaged'}. File kept unchanged. Tell the user and skip it.`
    if (found.scan && typeof state === 'string' && state) {
      try {
        const copy = join(state, `${createHash('sha256').update(buf).digest('hex').slice(0, 32)}.partial.jpg`)
        const want = buf.length + 2
        if (!hasCopy(copy, want)) {
          mkdirSync(state, { recursive: true, mode: 0o700 })
          atomic(copy, Buffer.concat([buf, Buffer.from([255, 217])]))
        }
        if (hasCopy(copy, want)) reason += ` Partial image readable as a separate copy: ${copy}`
      } catch {}
    }
    return { decision: 'deny', reason }
  } catch {
    return PASS
  }
}

function installMediaGuard({ agyDir, script, node = process.execPath, platform = process.platform, log = () => {} }) {
  try {
    node = stableNodePath(node)
    const dir = join(dirname(agyDir), 'config', 'plugins', GUARD_PLUGIN)
    const state = join(agyDir, GUARD_PLUGIN)
    const installed = join(dir, 'media-guard.mjs')
    const dependency = join(dir, 'lib', 'media-guard.js')
    const q = (s) => `'${String(s).replace(/'/g, "'\\''")}'`
    const w = (s) => `"${s}"`
    const run = `if [ -r ${q(installed)} ] && [ -r ${q(dependency)} ] && [ -x ${q(node)} ]; then exec ${q(node)} ${q(installed)} --state ${q(state)}; else cat >/dev/null 2>&1; printf '%s\\n' '{"decision":"ask"}'; fi`
    const ask = 'echo {"decision":"ask"}'
    const command = platform === 'win32'
      ? `if exist ${w(node)} (if exist ${w(installed)} (if exist ${w(dependency)} (${w(node)} ${w(installed)} --state ${w(state)}) else (${ask})) else (${ask})) else (${ask})`
      : `/bin/sh -c ${q(run)}`
    const hooks = { PreToolUse: [{ matcher: 'read_file|view_file', hooks: [{ type: 'command', command, timeout: 10 }] }] }
    mkdirSync(dir, { recursive: true, mode: 0o700 })
    mkdirSync(join(dir, 'lib'), { recursive: true, mode: 0o700 })
    const source = readFileSync(script)
    const library = readFileSync(join(dirname(script), 'lib', 'media-guard.js'))
    if (!existsSync(installed) || !readFileSync(installed).equals(source)) atomic(installed, source)
    if (!existsSync(dependency) || !readFileSync(dependency).equals(library)) atomic(dependency, library)
    for (const [name, value] of [['package.json', { type: 'module' }], ['plugin.json', { name: GUARD_PLUGIN }], ['hooks.json', { [GUARD_PLUGIN]: hooks }]]) {
      const file = join(dir, name)
      const text = JSON.stringify(value, null, 2) + '\n'
      if (!existsSync(file) || readFileSync(file, 'utf8') !== text) atomic(file, text)
    }
    return dir
  } catch (err) {
    log(`media guard: ${err.message}`)
    return ''
  }
}

export { clearMediaBudget, decide, GUARD_PLUGIN, inspectImage, installMediaGuard, MEDIA_BUDGET_DEFAULTS }
