// Authority is supplied through an isolated worker's configuration or ACP
// systemPrompt, never through user text or shared workspace instructions.
import { execFile } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import { mkdir, mkdtemp, writeFile, readFile, readlink, realpath, rm, readdir, lstat, rename } from 'node:fs/promises'
import { join, relative, resolve, isAbsolute, dirname, basename, sep } from 'node:path'
import { promisify } from 'node:util'
import { RpcError } from '../../runtime-sdk/index.js'
import { OpencodeAcpClient, privateAcpArgs, opencodeCliMajorOf } from './acp.js'
import { stripJsonc } from './models.js'

export const VERIFIED_POLICY_VERSIONS = new Set(['1.19.6', '2.5.1'])
const runFile = promisify(execFile)
const MAX_POLICY_BYTES = 128 * 1024
const OWNER_KIND = 'persona-opencode-policy'
const NATIVES_KIND = 'persona-opencode-natives'
const NATIVES_FILE = 'natives.json'
const MAX_NATIVES = 64

// The fingerprint of the policy text a native session was created with ('' included). 2.x keeps that text in the
// session's system prompt, so the conversation runs on it until it moves to another native session.
export function policyFingerprint(text) {
  return createHash('sha256').update(typeof text === 'string' ? text : '').digest('hex')
}
const EMPTY_FINGERPRINT = policyFingerprint('')
const refusal = () => new RpcError('OpenCode could not apply isolated follow-up instructions. Nothing was sent.', 'assistant_supervision_runtime')
const isObject = (value) => value !== null && typeof value === 'object' && !Array.isArray(value)
const contained = (parent, path) => { const rel = relative(parent, path); return rel === '' || (rel !== '..' && !rel.startsWith(`..${sep}`) && !rel.startsWith('../') && !isAbsolute(rel)) }
const MAX_SYMLINK_HOPS = 40

// `opencode --version` prints a bare `1.19.6` on 1.x and `opencode v2.5.1` on 2.x; ACP initialize reports the bare
// number on both. Anything else (a suffix, another program, an error) is no version and never matches the allowlist.
export function policyVersion(output) {
  const match = /^(?:opencode v)?(\d+\.\d+\.\d+)$/.exec(String(output ?? '').trim())
  return match ? match[1] : ''
}

// 1.x `debug config` prints the resolved configuration. 2.x prints its configuration sources instead: one
// `document` per file and one without a path for OPENCODE_CONFIG_CONTENT. The inline document is the one this store
// writes, so it must be the only one, carry the policy file and the inherited inline instructions, and no other
// source may name a different `persona` MCP server that could replace the conversation's own route.
// 2.x migrates the `mcp.<name>` map it is given to `mcp.servers.<name>` when it reads configuration.
export function personaServer(mcp) {
  if (!isObject(mcp)) return undefined
  return isObject(mcp.servers) ? mcp.servers.persona : mcp.persona
}

export function effectiveConfig(output, route) {
  if (!Array.isArray(output)) return output
  if (!output.every(isObject)) throw refusal()
  const documents = output.filter((source) => source.type === 'document')
  const inline = documents.filter((source) => source.path === undefined)
  if (inline.length !== 1 || !isObject(inline[0].info)) throw refusal()
  for (const source of documents) {
    if (source === inline[0] || !route) continue
    const persona = personaServer(source.info?.mcp)
    if (persona !== undefined && persona?.url !== route.remoteConfig.url) throw refusal()
  }
  return inline[0].info
}

async function canonicalPath(target, hops = 0) {
  if (hops > MAX_SYMLINK_HOPS) throw refusal()
  const resolved = resolve(target)
  try {
    return await realpath(resolved)
  } catch (error) {
    if (error.code === 'ELOOP') throw refusal()
    if (error.code !== 'ENOENT') throw error
  }
  const parent = dirname(resolved)
  if (parent === resolved) return resolved
  const canonicalParent = await canonicalPath(parent, hops)
  const candidate = join(canonicalParent, basename(resolved))
  try {
    const info = await lstat(candidate)
    if (info.isSymbolicLink()) {
      const linkTarget = await readlink(candidate)
      return canonicalPath(resolve(canonicalParent, linkTarget), hops + 1)
    }
  } catch (error) {
    if (error.code !== 'ENOENT') throw error
  }
  return candidate
}

export function supportsSystemPrompt(capabilities) {
  // ACP: {} advertises append; mode only lists additional delivery modes.
  return isObject(capabilities?.sessionCapabilities?.systemPrompt)
}

export function policyEnvironment(env, file, route) {
  const content = env.OPENCODE_CONFIG_CONTENT
  const config = content ? JSON.parse(stripJsonc(content)) : {}
  if (!isObject(config) || config.instructions !== undefined && (!Array.isArray(config.instructions) || config.instructions.some((p) => typeof p !== 'string'))) throw refusal()
  if (file) config.instructions = [...new Set([...(config.instructions ?? []), file])]
  if (route) {
    if (config.mcp !== undefined && !isObject(config.mcp)) throw refusal()
    config.mcp = { ...config.mcp, persona: route.remoteConfig }
  }
  return { ...env, OPENCODE_CONFIG_CONTENT: JSON.stringify(config) }
}

export function createSupervisionStore({ home, bin, env, directory, run = runFile, acpFactory = (options) => new OpencodeAcpClient({ ...options, args: privateAcpArgs(), cliMajor: () => opencodeCliMajorOf(options.bin, options.env) }) }) {
  const root = resolve(directory || join(home, '.local', 'state', 'persona', 'opencode-supervision'))
  let ready = null
  // The checked engine's major version: 2.x reads configuration without its shared background service.
  let major = 0
  let rootReady
  const owned = new Set()
  async function ensureRoot() {
    if (!rootReady) {
      const attempt = (async () => {
        const persona = resolve(home, '.persona')
        if (contained(persona, root)) throw refusal()
        // Resolve existing ancestors and symlinks (including dangling targets) before creating anything:
        // a symlink from home or the configured root must not create a directory in shared Persona data.
        if (contained(await canonicalPath(persona), await canonicalPath(root))) throw refusal()
        await mkdir(root, { recursive: true, mode: 0o700 })
        const actualPersona = await canonicalPath(persona)
        const actualRoot = await realpath(root)
        if (contained(actualPersona, actualRoot)) throw refusal()
      })()
      rootReady = attempt
      try {
        await attempt
      } catch (error) {
        if (rootReady === attempt) rootReady = undefined
        throw error
      }
    }
    return rootReady
  }
  async function create(text) {
    if (typeof text !== 'string' || Buffer.byteLength(text) > MAX_POLICY_BYTES) throw refusal()
    if (!text) return null
    await ensureRoot()
    const dir = await mkdtemp(join(root, 'session-'))
    owned.add(dir)
    const file = join(dir, 'policy.md')
    try {
      // Cleanup metadata never supplies tool identity or execution authority.
      await writeFile(join(dir, 'owner.json'), JSON.stringify({ kind: OWNER_KIND, version: 1, pid: process.pid, sessionId: '' }), { mode: 0o600, flag: 'wx' })
      await writeFile(file, text, { mode: 0o600, flag: 'wx' })
      return { dir, file, text }
    } catch (error) { await remove({ dir }); throw error }
  }
  async function remove(record) {
    if (!record || !owned.has(record.dir)) return
    await rm(record.dir, { recursive: true, force: true })
    owned.delete(record.dir)
  }
  async function bind(record, sessionId) {
    if (!record) return
    if (!owned.has(record.dir) || typeof sessionId !== 'string' || !sessionId || sessionId.length > 1024) throw refusal()
    const pending = join(record.dir, 'owner.next')
    await writeFile(pending, JSON.stringify({ kind: OWNER_KIND, version: 1, pid: process.pid, sessionId }), { mode: 0o600, flag: 'wx' })
    await rename(pending, join(record.dir, 'owner.json'))
  }
  async function records() {
    // Do not create a policy directory merely to close an ordinary disk chat.
    let entries
    try {
      const persona = resolve(home, '.persona')
      if (contained(persona, root) || contained(await canonicalPath(persona), await canonicalPath(root))) throw refusal()
      entries = await readdir(root, { withFileTypes: true })
    } catch (error) { if (error.code === 'ENOENT') return []; throw error }
    const result = []
    for (const entry of entries) {
      if (!entry.isDirectory() || !/^session-[A-Za-z0-9]{6}$/.test(entry.name)) continue
      const dir = join(root, entry.name)
      try {
        const marker = join(dir, 'owner.json'), info = await lstat(marker)
        if (!info.isFile() || info.isSymbolicLink() || info.size > 4096) continue
        const owner = JSON.parse(await readFile(marker, 'utf8'))
        if (isObject(owner) && owner.kind === OWNER_KIND && owner.version === 1 && Number.isInteger(owner.pid) && owner.pid > 0 && owner.pid <= 2147483647 && typeof owner.sessionId === 'string' && owner.sessionId.length <= 1024) result.push({ dir, owner })
      } catch (error) { if (error.code !== 'ENOENT' && !(error instanceof SyntaxError)) throw error }
    }
    return result
  }
  async function removeForSession(sessionId, keep) {
    for (const record of await records()) {
      if (record.owner.sessionId !== sessionId || record.dir === keep?.dir) continue
      await rm(record.dir, { recursive: true, force: true })
      owned.delete(record.dir)
    }
  }
  async function collectStale() {
    for (const record of await records()) {
      if (owned.has(record.dir)) continue
      let alive = true
      try { process.kill(record.owner.pid, 0) } catch (error) { alive = error.code !== 'ESRCH' }
      if (!alive) {
        await rm(record.dir, { recursive: true, force: true })
      }
    }
  }
  // Which native OpenCode session a conversation runs on after policy rotations, and the fingerprint of the policy
  // that session was created with. The conversation keeps its first native id as its Persona id; `chain` lists every
  // native session it has used, oldest first, so its transcript and listing can join them. A conversation with no
  // entry runs on its own id and on no policy (2.x advertised no policy channel before rotation existed). Written
  // atomically under the private root, never under ~/.persona.
  let natives = new Map()
  let nativesQueue = Promise.resolve()
  const serializeNatives = (fn) => {
    const run = nativesQueue.catch(() => {}).then(fn)
    nativesQueue = run.catch(() => {})
    return run
  }
  const validNative = (value) => typeof value === 'string' && value.length > 0 && value.length <= 1024
  function loadNatives() {
    return serializeNatives(async () => {
      let text
      try {
        const persona = resolve(home, '.persona')
        if (contained(persona, root) || contained(await canonicalPath(persona), await canonicalPath(root))) throw refusal()
        const file = join(root, NATIVES_FILE), info = await lstat(file)
        if (!info.isFile() || info.isSymbolicLink() || info.size > 4 * 1024 * 1024) throw refusal()
        text = await readFile(file, 'utf8')
      } catch (error) { if (error.code === 'ENOENT') { natives = new Map(); return } throw error }
      const data = JSON.parse(text)
      if (!isObject(data) || data.kind !== NATIVES_KIND || data.version !== 1 || !isObject(data.sessions)) throw refusal()
      const next = new Map()
      for (const [id, entry] of Object.entries(data.sessions)) {
        if (!validNative(id) || !isObject(entry) || !Array.isArray(entry.chain) || entry.chain[0] !== id || !entry.chain.every(validNative) ||
          !entry.chain.includes(entry.current) || typeof entry.policy !== 'string' || !/^[0-9a-f]{64}$/.test(entry.policy)) throw refusal()
        next.set(id, { chain: [...entry.chain], current: entry.current, policy: entry.policy })
      }
      natives = next
    })
  }
  async function saveNatives(next) {
    await ensureRoot()
    const sessions = Object.fromEntries([...next].map(([id, entry]) => [id, entry]))
    const pending = join(root, `${NATIVES_FILE}.${process.pid}.${randomUUID()}`)
    await writeFile(pending, JSON.stringify({ kind: NATIVES_KIND, version: 1, sessions }), { mode: 0o600, flag: 'wx' })
    try { await rename(pending, join(root, NATIVES_FILE)) } catch (error) { await rm(pending, { force: true }); throw error }
    natives = next
  }
  function nativeOf(id) { return natives.get(id)?.current || id }
  function snapshotOf(id) { return natives.get(id)?.policy ?? EMPTY_FINGERPRINT }
  function chainOf(id) { return natives.get(id)?.chain ?? [id] }
  // Native sessions that belong to another conversation's chain: listed under that conversation, never on their own.
  function absorbed() {
    const out = new Map()
    for (const [id, entry] of natives) for (const native of entry.chain) if (native !== id) out.set(native, id)
    return out
  }
  function setNative(id, native, policy) {
    if (!validNative(id) || !validNative(native) || typeof policy !== 'string' || !/^[0-9a-f]{64}$/.test(policy)) {
      return Promise.reject(refusal())
    }
    return serializeNatives(async () => {
      const before = natives.get(id) ?? { chain: [id], current: id }
      if (!before.chain.includes(native) && before.chain.length >= MAX_NATIVES) throw refusal()
      const chain = before.chain.includes(native) ? before.chain : [...before.chain, native]
      const next = new Map(natives)
      if (chain.length === 1 && native === id && policy === EMPTY_FINGERPRINT) next.delete(id)
      else next.set(id, { chain, current: native, policy })
      await saveNatives(next)
    })
  }
  async function verify(record, route) {
    if (!record || await readFile(record.file, 'utf8') !== record.text) throw refusal()
    const workerEnv = policyEnvironment(env, record.file, route)
    const args = major >= 2 ? ['debug', 'config', '--standalone'] : ['debug', 'config']
    const { stdout } = await run(bin, args, { env: workerEnv, cwd: home, timeout: 30_000, maxBuffer: 4 * 1024 * 1024 })
    const config = effectiveConfig(JSON.parse(stdout), route)
    if (!isObject(config)) throw refusal()
    if (!Array.isArray(config.instructions) || !config.instructions.includes(record.file)) throw refusal()
    const prior = env.OPENCODE_CONFIG_CONTENT ? JSON.parse(stripJsonc(env.OPENCODE_CONFIG_CONTENT)).instructions ?? [] : []
    if (prior.some((file) => !config.instructions.includes(file))) throw refusal()
    if (route && (personaServer(config.mcp)?.url !== route.remoteConfig.url)) throw refusal()
    return workerEnv
  }
  return {
    get ready() { return ready },
    create,
    bind,
    remove,
    removeForSession,
    collectStale,
    verify,
    loadNatives,
    nativeOf,
    snapshotOf,
    chainOf,
    absorbed,
    setNative,
    async check(record) {
      if (record && await readFile(record.file, 'utf8') !== record.text) throw refusal()
    },
    async probe() {
      ready = null
      let record, client
      try {
        await collectStale()
        const { stdout } = await run(bin, ['--version'], { env, cwd: home, timeout: 10_000, maxBuffer: 4096 })
        const version = policyVersion(stdout)
        if (!VERIFIED_POLICY_VERSIONS.has(version)) return null
        major = Number(version.split('.')[0])
        record = await create(`Persona isolated instruction probe ${randomUUID()}`)
        const probeEnv = await verify(record)
        client = acpFactory({ bin, cwd: home, env: probeEnv, processGroup: true })
        const initialized = await client.ensureStarted(15_000)
        if (initialized.agentInfo?.version !== version) throw refusal()
        // 2.x captures config instructions when a session is created: a later change reaches the model only as a
        // user-role notice, so a changed policy starts a new native session instead (companion.js rotateNative).
        const channel = supportsSystemPrompt(initialized.capabilities) ? 'append' : major >= 2 ? 'rotate' : 'config'
        await loadNatives()
        ready = { version, channel }
      } catch {
        // Never log config stdout/stderr: it can contain user provider settings.
        ready = null
      } finally {
        try { await client?.stop() } catch { ready = null }
        try { await remove(record) } catch { ready = null }
      }
      return ready
    },
    async stop() {
      ready = null
      await Promise.all([...owned].map((dir) => remove({ dir })))
    },
  }
}
