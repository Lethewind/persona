// Minimal JSON-RPC 2.0 stdio client for `opencode acp`.

import { execFile, spawn } from 'node:child_process'
import { EventEmitter } from 'node:events'
import { stat } from 'node:fs/promises'
import { homedir } from 'node:os'
import { delimiter, isAbsolute, join } from 'node:path'

const DEFAULT_RPC_TIMEOUT_MS = 60_000
const STOP_GRACE_MS = 3_000
const childExited = (child) => !child || child.exitCode != null || child.signalCode != null

const CLI_VERSION_TIMEOUT_MS = 10_000

function withoutListenerFlags(args) {
  const result = []
  for (let index = 0; index < args.length; index++) {
    const arg = args[index]
    if (arg === '-p' || arg === '--port' || arg === '--hostname') { index++; continue }
    if (arg === '--mdns' || arg === '--no-mdns') {
      if (args[index + 1] === 'true' || args[index + 1] === 'false') index++
      continue
    }
    if (/^(?:-p\d+|--(?:port|hostname|(?:no-)?mdns)=)/.test(arg)) continue
    result.push(arg)
  }
  return result
}

// Strip fixed/public listener flags for dedicated workers without mutating args.
export function privateAcpArgs(args = ['acp']) {
  return [...withoutListenerFlags(args), '--port', '0', '--hostname', '127.0.0.1', '--no-mdns']
}

// OpenCode 2.x prints `opencode v2.5.1`; 1.x prints a bare `1.19.6`. Anything else (another program, an
// error) reads as 0 and keeps the 1.x arguments.
export function opencodeCliMajor(output) {
  const text = String(output ?? '').trim()
  const match = /^opencode v(\d+)\.\d+\.\d+/.exec(text) || /^(\d+)\.\d+\.\d+(?:\s|$)/.exec(text)
  return match ? Number(match[1]) : 0
}

// The arguments `opencode acp` accepts. 2.x takes no --cwd and no listener flags: it exits with
// "Unrecognized flag", and each `opencode acp` already runs its own `serve --stdio --port 0` on loopback, so the
// isolation privateAcpArgs asks 1.x for is 2.x's default. The child still starts in the directory.
export function acpArgsFor(args, cwd, major) {
  if (major >= 2) return withoutListenerFlags(args.filter((a, i) => a !== '--cwd' && args[i - 1] !== '--cwd' && !a.startsWith('--cwd=')))
  return args.some((a) => a === '--cwd' || a.startsWith('--cwd=')) ? [...args] : [...args, '--cwd', cwd]
}

async function resolvedBinary(bin, env) {
  const candidates = isAbsolute(bin) || bin.includes('/')
    ? [bin]
    : String(env?.PATH ?? '').split(delimiter).filter(Boolean).map((dir) => join(dir, bin))
  for (const path of candidates) {
    try {
      const info = await stat(path)
      if (info.isFile()) return `${path}\0${info.size}\0${info.mtimeMs}`
    } catch {}
  }
  return ''
}

const runVersion = (bin, env) => new Promise((resolve) => {
  execFile(bin, ['--version'], { env, timeout: CLI_VERSION_TIMEOUT_MS, maxBuffer: 4096 }, (err, stdout) => resolve(err ? '' : stdout))
})

const cliMajors = new Map()

// The CLI's major version, read once per binary file: a replaced or upgraded binary has another size or mtime and
// is read again. A binary that cannot be found or run reads as 0 (1.x arguments, the behavior before 2.x), and is
// not cached so a transient --version timeout or error does not poison subsequent 2.x launches.
export async function opencodeCliMajorOf(bin, env = process.env, run = runVersion) {
  const key = await resolvedBinary(bin, env)
  if (key && cliMajors.has(key)) return cliMajors.get(key)
  const major = opencodeCliMajor(await run(bin, env))
  if (key && major > 0) cliMajors.set(key, major)
  return major
}

export class OpencodeAcpClient extends EventEmitter {
  constructor(options = {}) {
    super()
    this.bin = options.bin || 'opencode'
    this.args = Array.isArray(options.args) ? options.args : ['acp']
    this.cwd = options.cwd || homedir()
    this.env = options.env || process.env
    this.log = options.log || (() => {})
    this._spawn = options.spawn || spawn
    this._now = options.now || Date.now
    this.processGroup = options.processGroup === true && process.platform !== 'win32'
    this.onPermissionRequest = options.onPermissionRequest || (async () => ({ outcome: { outcome: 'cancelled' } }))
    // Optional `() => Promise<major>`: without it the 1.x arguments are used, as before.
    this.cliMajor = typeof options.cliMajor === 'function' ? options.cliMajor : null
    this.stopSeq = 0
    this.proc = null
    this.startedAt = 0
    this.pending = new Map() // id -> { resolve, reject, timer }
    this.loadedSessions = new Set()
    this.generation = 0
    this.nextId = 1
    this.buf = ''
    this.starting = null
    this.capabilities = null
    this.agentInfo = null
    this.stopped = false
  }

  get pid() {
    return this.proc?.pid ?? 0
  }

  get busy() {
    return Boolean(this.starting) || this.pending.size > 0
  }

  async ensureStarted(timeoutMs = DEFAULT_RPC_TIMEOUT_MS) {
    if (this.stopped) throw new Error('opencode ACP client stopped')
    if (!childExited(this.proc) && !this.proc.killed && this.capabilities) {
      return { capabilities: this.capabilities, agentInfo: this.agentInfo }
    }
    if (this.starting) return this.starting
    const starting = this._start(timeoutMs).finally(() => {
      if (this.starting === starting) this.starting = null
    })
    this.starting = starting
    return starting
  }

  async _start(timeoutMs) {
    let major = 0
    if (this.cliMajor) {
      const seq = this.stopSeq
      try { major = Number(await this.cliMajor()) || 0 } catch { major = 0 }
      if (this.stopped || seq !== this.stopSeq) throw new Error('opencode acp stopped')
    }
    const args = acpArgsFor(this.args, this.cwd, major)
    const child = this._spawn(this.bin, args, {
      cwd: this.cwd,
      env: this.env,
      stdio: ['pipe', 'pipe', 'pipe'],
      ...(this.processGroup ? { detached: true } : {}),
    })
    this.proc = child
    this.startedAt = this._now()
    this.generation++
    this.loadedSessions.clear()
    this.buf = ''
    this.capabilities = null
    this.agentInfo = null
    this.emit('process', child.pid ?? 0)

    const onPipeErr = (stream, retire) => (err) => {
      const msg = `opencode acp ${stream} error: ${err?.message ?? err}`
      this.log(msg)
      if (retire) this._retireProc(child, new Error(msg))
    }
    child.stdin?.on('error', onPipeErr('stdin', true))
    child.stdout?.on('error', onPipeErr('stdout', true))
    child.stdout?.setEncoding('utf8')
    child.stdout?.on('data', (chunk) => { if (this.proc === child) this._onStdout(chunk) })
    child.stderr?.on('error', onPipeErr('stderr', false))
    child.stderr?.setEncoding('utf8')
    child.stderr?.on('data', (chunk) => {
      for (const line of String(chunk).split(/\r?\n/)) {
        const trimmed = line.trim()
        if (trimmed) this.log(`opencode acp stderr: ${trimmed}`)
      }
    })
    child.on('error', (err) => {
      if (this.proc === child) {
        this._failAll(new Error(`opencode acp failed: ${err.message}`))
        this._clearProc()
      }
    })
    child.on('exit', (code, signal) => {
      // A native launcher may have spawned a server beneath itself. A crashed
      // group leader must not leave that server driving the retired session.
      if (this.processGroup && child.pid > 1) {
        try { process.kill(-child.pid, 'SIGKILL') } catch {}
      }
      const reason = signal ? `signal ${signal}` : `exit code ${code}`
      if (this.proc === child) {
        this._failAll(new Error(`opencode acp exited (${reason})`))
        this._clearProc()
      }
    })

    let init
    try {
      init = await this._callRaw('initialize', {
        protocolVersion: 1,
        clientCapabilities: {},
        clientInfo: { name: 'persona', version: '0.1.0' },
      }, timeoutMs)
    } catch (err) {
      if (this.proc === child) this._clearProc()
      this._terminateChild(child)
      throw err
    }
    if (this.stopped || this.proc !== child) {
      this._terminateChild(child)
      throw new Error('opencode acp stopped')
    }
    this.capabilities = init?.agentCapabilities || {}
    this.agentInfo = init?.agentInfo || null
    return { capabilities: this.capabilities, agentInfo: this.agentInfo }
  }

  _signal(child, signal) {
    if (!child || !(child.pid > 0)) return false
    // Only assistant clients opt into a new process group. This never targets
    // a user's existing server or the ordinary shared Agent process tree.
    if (this.processGroup && child.pid > 1) {
      try { process.kill(-child.pid, signal); return true } catch {}
    }
    return child.kill(signal) !== false
  }

  _terminateChild(child) {
    if (childExited(child) || !(child?.pid > 0)) return
    try { if (!this._signal(child, 'SIGTERM')) return } catch { return }
    const killTimer = setTimeout(() => {
      if (!childExited(child)) {
        try { this._signal(child, 'SIGKILL') } catch {}
      }
    }, STOP_GRACE_MS)
    killTimer.unref?.()
    child.once('exit', () => clearTimeout(killTimer))
  }

  _retireProc(child, err) {
    if (!child || this.proc !== child) return
    this._failAll(err)
    this._clearProc()
    this._terminateChild(child)
  }

  _clearProc() {
    this.proc = null
    this.startedAt = 0
    this.loadedSessions.clear()
    this.capabilities = null
    this.agentInfo = null
    this.emit('process', 0)
  }

  _failAll(err) {
    for (const [id, entry] of this.pending) {
      clearTimeout(entry.timer)
      this.pending.delete(id)
      entry.reject(err)
    }
  }

  _onStdout(chunk) {
    this.buf += chunk
    let nl
    while ((nl = this.buf.indexOf('\n')) >= 0) {
      const line = this.buf.slice(0, nl).trim()
      this.buf = this.buf.slice(nl + 1)
      if (!line) continue
      let msg
      try {
        msg = JSON.parse(line)
      } catch {
        this.log(`opencode acp non-json: ${line.slice(0, 200)}`)
        continue
      }
      this._handleMessage(msg)
    }
  }

  _handleMessage(msg) {
    if (msg.id !== undefined && msg.method === undefined) {
      const entry = this.pending.get(msg.id)
      if (!entry) return
      clearTimeout(entry.timer)
      this.pending.delete(msg.id)
      if (msg.error) {
        const err = new Error(msg.error.message || JSON.stringify(msg.error))
        err.code = msg.error.code
        err.data = msg.error.data
        entry.reject(err)
      } else {
        entry.resolve(msg.result)
      }
      return
    }
    if (msg.id !== undefined && typeof msg.method === 'string') {
      const expectedProc = this.proc
      const expectedGen = this.generation
      void this._handleServerRequest(msg, expectedProc, expectedGen).catch((err) => {
        this.log(`opencode acp server request failed: ${err?.message ?? err}`)
      })
      return
    }
    if (typeof msg.method === 'string') {
      if (msg.method === 'session/update') this.emit('update', msg.params)
      this.emit('notification', msg.method, msg.params)
    }
  }

  _safeWriteFor(expectedProc, expectedGen, obj) {
    if (!expectedProc || this.proc !== expectedProc || this.generation !== expectedGen) {
      return false
    }
    try {
      this._write(obj)
      return true
    } catch (err) {
      this.log(`opencode acp write dropped: ${err?.message ?? err}`)
      return false
    }
  }

  async _handleServerRequest(msg, expectedProc = this.proc, expectedGen = this.generation) {
    try {
      let result
      if (msg.method === 'session/request_permission') {
        result = await this.onPermissionRequest(msg.params)
      } else {
        this._safeWriteFor(expectedProc, expectedGen, {
          jsonrpc: '2.0',
          id: msg.id,
          error: { code: -32601, message: `Method not found: ${msg.method}` },
        })
        return
      }
      this._safeWriteFor(expectedProc, expectedGen, {
        jsonrpc: '2.0',
        id: msg.id,
        result: result ?? { outcome: { outcome: 'cancelled' } },
      })
    } catch (err) {
      this._safeWriteFor(expectedProc, expectedGen, {
        jsonrpc: '2.0',
        id: msg.id,
        error: { code: -32000, message: err?.message ?? String(err) },
      })
    }
  }

  _write(obj) {
    const child = this.proc
    if (!child?.stdin || child.stdin.destroyed || !child.stdin.writable) {
      throw new Error('opencode acp stdin is closed')
    }
    try {
      child.stdin.write(`${JSON.stringify(obj)}\n`)
    } catch (err) {
      this.log(`opencode acp stdin write failed: ${err?.message ?? err}`)
      this._retireProc(child, err)
      throw err
    }
  }

  _callRaw(method, params, timeoutMs = DEFAULT_RPC_TIMEOUT_MS) {
    return new Promise((resolve, reject) => {
      const id = this.nextId++
      let timer
      if (timeoutMs > 0) {
        timer = setTimeout(() => {
          this.pending.delete(id)
          reject(new Error(`opencode acp ${method} timed out after ${timeoutMs}ms`))
        }, timeoutMs)
      }
      this.pending.set(id, { resolve, reject, timer })
      try {
        this._write({ jsonrpc: '2.0', id, method, params })
      } catch (err) {
        clearTimeout(timer)
        this.pending.delete(id)
        reject(err)
      }
    })
  }

  async call(method, params, timeoutMs = DEFAULT_RPC_TIMEOUT_MS, signal) {
    if (signal?.aborted) {
      const err = new Error('opencode acp call aborted')
      err.name = 'AbortError'
      throw err
    }
    await this.ensureStarted()
    if (signal?.aborted) {
      const err = new Error('opencode acp call aborted')
      err.name = 'AbortError'
      throw err
    }
    return this._callRaw(method, params, timeoutMs)
  }

  notify(method, params) {
    if (childExited(this.proc) || this.proc.killed) return false
    try {
      this._write({ jsonrpc: '2.0', method, params })
      return true
    } catch {
      return false
    }
  }

  async newSession({ cwd, mcpServers = [], systemPrompt }, timeoutMs = DEFAULT_RPC_TIMEOUT_MS) {
    const servers = Array.isArray(mcpServers) ? mcpServers : []
    const res = await this.call('session/new', { cwd, mcpServers: servers, ...(systemPrompt === undefined ? {} : { systemPrompt }) }, timeoutMs)
    if (res?.sessionId) this.loadedSessions.add(res.sessionId)
    return res
  }

  async loadSession({ sessionId, cwd, mcpServers = [] }, timeoutMs = DEFAULT_RPC_TIMEOUT_MS) {
    const servers = Array.isArray(mcpServers) ? mcpServers : []
    const res = await this.call('session/load', { sessionId, cwd, mcpServers: servers }, timeoutMs)
    this.loadedSessions.add(sessionId)
    return res
  }

  async resumeSession({ sessionId, cwd, mcpServers = [], systemPrompt }, timeoutMs = DEFAULT_RPC_TIMEOUT_MS) {
    // resume reconnects without replaying the transcript as session/update.
    const servers = Array.isArray(mcpServers) ? mcpServers : []
    const res = await this.call('session/resume', { sessionId, cwd, mcpServers: servers, ...(systemPrompt === undefined ? {} : { systemPrompt }) }, timeoutMs)
    this.loadedSessions.add(sessionId)
    return res
  }

  async setConfigOption(sessionId, configId, value, timeoutMs = DEFAULT_RPC_TIMEOUT_MS) {
    return this.call('session/set_config_option', { sessionId, configId, value }, timeoutMs)
  }

  async prompt(sessionId, prompt, timeoutMs = 0, signal) {
    return this.call('session/prompt', { sessionId, prompt }, timeoutMs, signal)
  }

  cancel(sessionId) {
    return this.notify('session/cancel', { sessionId })
  }

  async closeSession(sessionId, timeoutMs = 5_000) {
    this.loadedSessions.delete(sessionId)
    if (childExited(this.proc) || this.proc.killed) return
    try {
      await this._callRaw('session/close', { sessionId }, timeoutMs)
    } catch {
      // best effort cleanup
    }
  }

  async stopChild() {
    const child = this.proc
    this.starting = null
    this.stopSeq++
    this._failAll(new Error('opencode acp stopped'))
    if (!child) return
    this._clearProc()
    if (childExited(child) || !(child.pid > 0)) return
    await new Promise((resolve) => {
      let settled = false
      let killTimer
      const done = () => {
        if (settled) return
        settled = true
        clearTimeout(killTimer)
        child.off?.('exit', done)
        child.off?.('error', done)
        resolve()
      }
      child.once('exit', done)
      child.once('error', done)
      killTimer = setTimeout(() => {
        if (childExited(child)) { done(); return }
        try { if (!this._signal(child, 'SIGKILL')) done() } catch { done() }
      }, STOP_GRACE_MS)
      killTimer.unref?.()
      try { if (!this._signal(child, 'SIGTERM')) done() } catch { done() }
    })
  }

  async stop() {
    this.stopped = true
    await this.stopChild()
  }
}
