// Local Assistant runtimes rebuild this layer independently of transcript history.
// Never follow a note symlink, wait for a FIFO, or read an unbounded index.
import { closeSync, constants, fstatSync, lstatSync, openSync, readSync, realpathSync } from 'node:fs'
import { basename, dirname, isAbsolute, join, resolve } from 'node:path'

export function memoryDirectory(dir) {
  if (typeof dir !== 'string' || !isAbsolute(dir) || resolve(dir) !== dir || dirname(dir) === dir || /[\0\r\n]/.test(dir)) return ''
  try {
    for (let path = dir; dirname(path) !== path; path = dirname(path)) {
      // Standard macOS aliases may precede both the home and temporary directories.
      if (process.platform === 'darwin' && (path === '/tmp' || path === '/var')) break
      const stat = lstatSync(path, { throwIfNoEntry: false })
      if (stat && !stat.isDirectory()) return ''
    }
    return dir
  } catch { return '' }
}

// Match the exact tool path. Normalizing it first can hide traversal through a symlink.
export function isMemoryNote(dir, path) {
  if (typeof path !== 'string' || !memoryDirectory(dir)) return false
  const name = basename(path)
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,100}\.md$/.test(name) || path !== join(dir, name)) return false
  try {
    const note = lstatSync(path, { throwIfNoEntry: false })
    // The first write may create both the note and its directory. memoryDirectory
    // already checked every existing ancestor, including the directory itself.
    return !note || (note.isFile() && note.nlink === 1 && realpathSync(path) === join(realpathSync(dir), name))
  } catch { return false }
}

function readIndex(dir, budget) {
  const path = join(dir, 'MEMORY.md')
  let fd
  try {
    const file = lstatSync(path)
    if (!file.isFile() || file.nlink !== 1) return ''
    fd = openSync(path, constants.O_RDONLY | (constants.O_NOFOLLOW || 0) | (constants.O_NONBLOCK || 0))
    const opened = fstatSync(fd)
    if (!opened.isFile() || opened.dev !== file.dev || opened.ino !== file.ino) return ''
    const bytes = Buffer.alloc(budget + 1)
    const n = readSync(fd, bytes)
    // Escape context delimiters before applying the final UTF-8 byte limit.
    const decoder = new TextDecoder('utf-8', { fatal: true })
    const text = decoder.decode(bytes.subarray(0, n), { stream: n > budget }).replaceAll('<', '&lt;')
    return new TextDecoder().decode(Buffer.from(text).subarray(0, budget), { stream: true })
  } catch { return '' }
  finally { if (fd !== undefined) closeSync(fd) }
}

export function memoryPrompt(dir, instructions, limit = 24000) {
  if (!memoryDirectory(dir)) return ''
  // Sessions recorded before standing_memory only have a directory.
  const header = typeof instructions === 'string' && instructions ? instructions : '## Shared memory\n' + join(dir, 'MEMORY.md')
  const prefix = header + '\n\n<memory-index>\n'
  const suffix = '\n</memory-index>'
  const budget = limit - Buffer.byteLength(prefix + suffix)
  if (budget < 1) return ''
  return prefix + readIndex(dir, budget) + suffix
}
