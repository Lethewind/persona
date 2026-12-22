import { existsSync, lstatSync, readlinkSync } from 'node:fs'
import { homedir } from 'node:os'
import { dirname, isAbsolute, join, parse, relative, resolve, sep } from 'node:path'
import { legacyEnvName, stripSnapshotBlocks } from '../../runtime-sdk/lib/compat.js'
import { isAssistantDir, stateDir } from '../../runtime-sdk/lib/identity.js'

const READ_ONLY_KINDS = new Set(['read', 'search', 'web_extract', 'fetch', 'think'])
const WRITE_KINDS = new Set(['edit', 'write', 'patch'])
const SHELL_KINDS = new Set(['execute', 'terminal'])
const MEMORY_PATH_KEYS = ['file_path', 'path', 'target_file', 'filePath']
const MEMORY_DENY_KEYS = ['files', 'paths', 'patch', 'patchText', 'patch_text', 'diff', 'locations', 'edits']
const PATH_SEG_RE = sep === '\\' ? /[\\/]+/ : /\/+/
const badWinPath = (p) => sep === '\\' && (/^[A-Za-z]:(?![\\/])/.test(p) || /^[/\\](?![/\\])/.test(p))
const hasTildePrefix = (p) => p === '~' || /^~[^/\\]*[/\\]/.test(p)

// The Persona context and view-error blocks the node adds to an assistant message are not
// part of the conversation the user typed. A context quoted from the phone carries
// attributes and stays visible (the shared runtime-sdk rule).
export function stripAssistantContext(text) {
  // The runtime trims user text before sending, so trimming what remains after the
  // blocks restores the text the user actually typed.
  return typeof text === 'string' ? stripSnapshotBlocks(text).trim() : text
}

export function userHome(env = process.env) {
  return env.USERPROFILE || env.HOME || homedir()
}

// The node's assistant and health directories, including manager-scoped conversations.
export function isAssistantCwd(cwd, env = process.env) {
  return isAssistantDir(cwd, userHome(env), env)
}

// The node's program, discovered the way the daemon binary is: an explicit option, then
// Persona's state root and the legacy locations, preferring persona-node over the
// legacy personad and jarvisd names (#14582, #35857). Null means the assistant cannot start.
export function personadBinary(env = process.env, options = {}) {
  const exe = (options.platform || process.platform) === 'win32' ? '.exe' : ''
  const home = userHome(env)
  const root = stateDir(home, env)
  const candidates = [
    options.personadBin,
    join(root, 'bin', 'persona-node' + exe),
    join(home, '.persona', 'bin', 'persona-node' + exe),
    join(root, 'bin', 'personad' + exe),
    join(root, 'bin', 'jarvisd' + exe),
    join(home, '.persona', 'bin', 'personad' + exe),
    join(home, '.jarvis', 'bin', 'jarvisd' + exe),
  ]
  return candidates.find((candidate) => typeof candidate === 'string' && candidate && existsSync(candidate)) || null
}

// `personad mcp` runs in Kiro's own process tree, as the node verifies before trusting its
// assistant tools. Both the current and legacy environment names are supplied.
export function assistantMcpServers(sessionID, binary) {
  const env = []
  for (const [name, value] of [['PERSONA_SESSION_ID', sessionID], ['PERSONA_ASSISTANT', '1']]) {
    env.push({ name, value }, { name: legacyEnvName(name), value })
  }
  return [{ name: 'persona', command: binary, args: ['mcp'], env }]
}

export function isReadOnlyKind(kind) {
  return READ_ONLY_KINDS.has(kind)
}

export function isWriteKind(kind) {
  return WRITE_KINDS.has(kind)
}

export function isShellKind(kind) {
  return SHELL_KINDS.has(kind)
}

function objectInput(value) {
  return value && typeof value === 'object' && !Array.isArray(value) ? value : undefined
}

const COMMAND_KEYS = ['command', 'cmd']

function presentCommandValues(input) {
  const map = objectInput(input)
  if (!map) return []
  return COMMAND_KEYS
    .filter((key) => Object.prototype.hasOwnProperty.call(map, key) && map[key] !== undefined && map[key] !== null)
    .map((key) => map[key])
    .filter((value) => typeof value !== 'string' || value.trim().length > 0)
}

// Two different commands or any non-string command payload (such as an argv array
// or object) cannot be inspected: neither is checked against the gates nor auto-approved.
export function shellCommand(input) {
  const values = presentCommandValues(input)
  if (values.some((value) => typeof value !== 'string')) return undefined
  return new Set(values).size === 1 ? values[0] : undefined
}

export function hasCommandField(input) {
  return presentCommandValues(input).length > 0
}

function realPath(p, base = '', st = { hops: 0 }) {
  if (typeof p !== 'string' || !p || p.includes('\0') || badWinPath(p)) return null
  let cur
  if (isAbsolute(p)) {
    cur = parse(p).root
    p = p.slice(cur.length)
  } else {
    if (!base) return null
    cur = base
  }
  for (const seg of p.split(PATH_SEG_RE)) {
    if (!seg || seg === '.') continue
    if (seg === '..') {
      cur = dirname(cur)
      continue
    }
    const next = join(cur, seg)
    let isLink = false
    try {
      isLink = lstatSync(next).isSymbolicLink()
    } catch (err) {
      if (err?.code !== 'ENOENT' && err?.code !== 'ENOTDIR') return null
    }
    if (isLink) {
      if (++st.hops > 40) return null
      let target
      try {
        target = readlinkSync(next)
      } catch {
        return null
      }
      cur = realPath(target, cur, st)
      if (!cur) return null
    } else {
      cur = next
    }
  }
  return cur
}

function isInside(root, p) {
  if (!p) return false
  const rel = relative(root, p)
  return rel !== '' && rel !== '..' && !rel.startsWith(`..${sep}`) && !rel.startsWith('../') && !isAbsolute(rel)
}

// A write whose every path field resolves inside the assistant memory directory.
// Component-wise symlink resolution plus the lexical check refuse `..` and link escapes.
// A patch, diff or path list can name other files, so a write carrying one is never a
// memory write (the opencode companion's rule).
export function isMemoryWrite(kind, input, memoryDir, cwd) {
  if (!WRITE_KINDS.has(kind) || !memoryDir) return false
  const value = objectInput(input)
  if (!value || MEMORY_DENY_KEYS.some((key) => value[key] !== undefined)) return false
  const files = []
  for (const key of MEMORY_PATH_KEYS) {
    if (!Object.prototype.hasOwnProperty.call(value, key) || value[key] === undefined) continue
    if (typeof value[key] !== 'string' || !value[key]) return false
    files.push(value[key])
  }
  if (files.length === 0) return false
  if (typeof memoryDir !== 'string' || memoryDir.includes('\0') || hasTildePrefix(memoryDir) ||
      !isAbsolute(memoryDir) || badWinPath(memoryDir)) return false
  const root = realPath(memoryDir)
  if (!root || root === dirname(root)) return false
  return files.every((file) => {
    if (file.includes('\0') || hasTildePrefix(file) || badWinPath(file)) return false
    let keyed
    let lexical
    if (isAbsolute(file)) {
      keyed = realPath(file)
      lexical = realPath(resolve(file))
    } else {
      if (typeof cwd !== 'string' || !cwd || cwd.includes('\0') || !isAbsolute(cwd) || badWinPath(cwd)) return false
      const base = realPath(cwd)
      if (!base) return false
      keyed = realPath(file, base)
      lexical = realPath(resolve(cwd, file))
    }
    return isInside(root, keyed) && isInside(root, lexical)
  })
}
