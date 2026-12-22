// Persona's model providers in pi (docs/integrations/pi.md, #8194): in-scope providers from Settings › Model
// providers asked of node.sock (`launcher.pi` with launch.key) and registered via pi.registerProvider() in memory.
// User configuration wins: provider ids in models.json, default models in settings, or CLI model flags stay theirs.

import { readFileSync } from 'node:fs'
import { createConnection } from 'node:net'
import { homedir } from 'node:os'
import { dirname, join } from 'node:path'
import { socketDir } from '../../runtime-sdk/lib/identity.js'

/** The node's local socket and the launch key beside it. */
export function nodeSocketPath(env = process.env) {
  return join(socketDir(homedir(), env), 'node.sock')
}

function readLaunchKey(socket) {
  try {
    const k = readFileSync(join(dirname(socket), 'launch.key'), 'utf8').trim()
    return /^[0-9a-f]{64}$/i.test(k) ? k : ''
  } catch {
    return ''
  }
}

/**
 * Ask the node for the providers (one request, one JSON line back). null when there is nothing to ask (no node, no
 * launch key this process can read: a sandbox that hides the data directory) or the node refused; never throws.
 */
export function askPersonaProviders({ socket = nodeSocketPath(), timeoutMs = 30000, log = () => {} } = {}) {
  const key = readLaunchKey(socket)
  if (!key) return Promise.resolve(null)
  return new Promise((resolve) => {
    let buf = ''
    let done = false
    const parseAnswer = (line) => {
      if (!line) return null
      let answer = null
      try { answer = JSON.parse(line) } catch {}
      if (answer?.error) { log(`persona providers: ${answer.error}`); return null }
      return Array.isArray(answer?.providers) ? answer : null
    }
    const finish = (v) => {
      if (done) return
      done = true
      clearTimeout(timer)
      conn?.destroy()
      resolve(v)
    }
    let conn
    try {
      conn = createConnection(socket)
    } catch {
      resolve(null)
      return
    }
    conn.setEncoding('utf8')
    const timer = setTimeout(() => { log('persona providers: the node did not answer in time'); finish(null) }, timeoutMs)
    timer.unref?.()
    conn.on('error', () => finish(null))
    conn.on('end', () => finish(parseAnswer(buf.trim())))
    conn.on('close', () => finish(parseAnswer(buf.trim())))
    conn.on('connect', () => {
      try {
        conn.write(JSON.stringify({ kind: 'launcher.pi', launch_key: key }) + '\n')
      } catch {
        finish(null)
      }
    })
    conn.on('data', (chunk) => {
      buf += chunk
      const nl = buf.indexOf('\n')
      if (nl < 0) return
      finish(parseAnswer(buf.slice(0, nl)))
    })
  })
}

function readJSON(path) {
  try { return JSON.parse(readFileSync(path, 'utf8')) } catch { return undefined }
}

/** pi's agent directory (PI_CODING_AGENT_DIR, else ~/.pi/agent). */
export function piAgentDir(env = process.env) {
  const dir = typeof env.PI_CODING_AGENT_DIR === 'string' ? env.PI_CODING_AGENT_DIR.trim() : ''
  if (dir === '~') return homedir()
  if (dir.startsWith('~/') || dir.startsWith('~\\')) {
    return join(homedir(), ...dir.slice(2).split(/[\\/]+/).filter(Boolean))
  }
  return dir || join(homedir(), '.pi', 'agent')
}

function settingsNameDefaultModel(s) {
  return !!(s && typeof s === 'object' && !Array.isArray(s) && (s.defaultProvider || s.defaultModel))
}

/**
 * What the user configured in pi themselves: the provider ids of their models.json (only the ids are read) and
 * whether their settings (global or the project's) name a default model or provider.
 */
export function userPiConfig({ agentDir = piAgentDir(), cwd = process.cwd() } = {}) {
  const models = readJSON(join(agentDir, 'models.json'))
  const providers = new Set(models?.providers && typeof models.providers === 'object' && !Array.isArray(models.providers) ? Object.keys(models.providers) : [])
  const defaultModel = settingsNameDefaultModel(readJSON(join(agentDir, 'settings.json'))) || settingsNameDefaultModel(readJSON(join(cwd, '.pi', 'settings.json')))
  return { providers, defaultModel }
}

/** The command line picks the model itself. */
export function argvPicksModel(argv = process.argv) {
  for (const a of argv) {
    if (a === '--') return false
    if (['-m', '--model', '--provider', '--models'].includes(a) || /^(?:-m|--(?:model|provider|models))=/.test(a)) return true
  }
  return false
}

/** One provider of the node's answer as pi's registerProvider takes it. */
export function providerConfig(p) {
  return {
    name: p.name,
    baseUrl: p.base_url,
    apiKey: p.api_key,
    api: p.api,
    ...(p.auth_header ? { authHeader: true } : {}),
    ...(p.headers && Object.keys(p.headers).length ? { headers: p.headers } : {}),
    models: (p.models || []).map((m) => ({
      id: m.id,
      name: m.name || m.id,
      reasoning: !!m.reasoning,
      input: m.input?.length ? m.input : ['text'],
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      contextWindow: m.context_window || 200000,
      maxTokens: m.max_tokens || 32000,
    })),
  }
}

const EFFORTS = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']

/**
 * Register what answer has in pi, the user's own providers left alone. Returns the ids registered.
 */
export function registerPersonaProviders(pi, answer, user, log = () => {}) {
  const ids = []
  for (const p of Array.isArray(answer?.providers) ? answer.providers : []) {
    if (typeof p?.id !== 'string' || !p.id || !p.api_key || !Array.isArray(p.models) || p.models.length === 0) continue
    if (user.providers.has(p.id)) {
      log(`persona providers: ${p.id} is in your models.json; yours is used`)
      continue
    }
    try {
      pi.registerProvider(p.id, providerConfig(p))
      ids.push(p.id)
    } catch (e) {
      log(`persona providers: ${p.id} failed to register: ${e?.message || e}`)
    }
  }
  for (const s of Array.isArray(answer?.skipped) ? answer.skipped : []) {
    if (s && typeof s === 'object') log(`persona providers: ${s.launcher} not offered: ${s.error}`)
  }
  return ids
}

/** The session already has a conversation (resumed, forked): its model is its own. */
function sessionHasHistory(ctx) {
  try {
    return (ctx.sessionManager?.getEntries?.() || []).some((e) => e.type === 'message' || e.type === 'model_change')
  } catch {
    return false
  }
}

function sessionProjectHasDefault(ctx) {
  let cwd = ''
  try { cwd = ctx?.sessionManager?.getCwd?.() || '' } catch {}
  if (typeof cwd !== 'string' || !cwd.trim()) return false
  return settingsNameDefaultModel(readJSON(join(cwd, '.pi', 'settings.json')))
}

/**
 * At a new session's start: Persona's Agents model when the user picked none (settings, command line) and pi has no
 * usable model of the user's own selected. Returns whether it switched.
 */
export async function applyPersonaDefault(pi, ctx, answer, registered, { user, argv = process.argv } = {}) {
  const def = answer?.default
  if (!def || !registered.includes(def.provider) || user.defaultModel || sessionProjectHasDefault(ctx) || argvPicksModel(argv) || sessionHasHistory(ctx)) return false
  const current = ctx.model
  if (current && !String(current.provider || '').startsWith('persona-')) {
    let own = false
    try { own = !!ctx.modelRegistry?.hasConfiguredAuth?.(current) } catch {}
    if (own) return false // the user's own provider, signed in: theirs
  }
  if (current?.provider === def.provider && current?.id === def.model) {
    const currentEffort = pi.getThinkingLevel?.() ?? ctx.thinkingLevel
    if (EFFORTS.includes(def.effort) && currentEffort !== def.effort && typeof pi.setThinkingLevel === 'function') {
      try {
        pi.setThinkingLevel(def.effort)
        return true
      } catch {}
    }
    return false
  }
  const model = ctx.modelRegistry?.find?.(def.provider, def.model)
  if (!model) return false
  const ok = await pi.setModel(model)
  if (ok && EFFORTS.includes(def.effort)) {
    try { pi.setThinkingLevel(def.effort) } catch {}
  }
  return !!ok
}

/**
 * The whole of it for one pi extension load: ask, register, and pick the default when a session starts.
 */
export async function usePersonaProviders(pi, { ask = askPersonaProviders, user = userPiConfig(), argv = process.argv, log = () => {} } = {}) {
  let answer = null
  try { answer = await ask({ log }) } catch {}
  if (!answer) return []
  const registered = registerPersonaProviders(pi, answer, user, log)
  if (registered.length && answer.default) {
    pi.on('session_start', async (event, ctx) => {
      if (event?.reason && !['startup', 'new'].includes(event.reason)) return
      try { await applyPersonaDefault(pi, ctx, answer, registered, { user, argv }) } catch (e) { log(`persona providers: ${e?.message || e}`) }
    })
  }
  return registered
}
