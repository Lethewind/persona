import assert from 'node:assert/strict'
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createKiroRuntime } from '../lib/runtime.js'

const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function createMockKiroBin(t, stateDir, { exitOnSetModelAttempts = [1] } = {}) {
  const scriptDir = await mkdtemp(join(tmpdir(), 'kiro-start-mock-'))
  t.after(() => removeRoot(scriptDir))
  const mockBin = join(scriptDir, 'mock-kiro.mjs')
  await writeFile(mockBin, `#!/usr/bin/env node
import { randomUUID } from 'node:crypto'
import { readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const state = ${JSON.stringify(stateDir)}
const exitAttempts = new Set(${JSON.stringify(exitOnSetModelAttempts)})
const sessionsFile = join(state, 'sessions.json')
const attemptsFile = join(state, 'set-model-attempts.txt')
const argsLogFile = join(state, 'acp-args.json')

const readJSON = (file, fallback) => {
  try { return JSON.parse(readFileSync(file, 'utf8')) } catch { return fallback }
}

if (process.argv.includes('--list-models')) {
  process.stdout.write(JSON.stringify({
    models: [
      { model_id: 'auto', model_name: 'auto', context_window_tokens: 1000000 },
      { model_id: 'claude-sonnet-4.6', model_name: 'Claude Sonnet 4.6', context_window_tokens: 1000000 },
    ],
    default_model: 'auto',
  }), () => process.exit(0))
} else if (process.argv.includes('--list-sessions')) {
  const list = readJSON(sessionsFile, [])
  const byCwd = new Map()
  for (const s of list) {
    if (!byCwd.has(s.cwd)) byCwd.set(s.cwd, [])
    byCwd.get(s.cwd).push({ sessionId: s.sessionId, title: s.title || 'Test', updatedAt: s.updatedAt, source: 'v2' })
  }
  const groups = [...byCwd.entries()].map(([cwd, sessions]) => ({ cwd, complete: true, sessions }))
  process.stdout.write(JSON.stringify(groups), () => process.exit(0))
} else if (process.argv.includes('acp')) {
  const argsLog = readJSON(argsLogFile, [])
  argsLog.push(process.argv.slice(2))
  writeFileSync(argsLogFile, JSON.stringify(argsLog))
  const write = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
  const modelsInfo = () => ({
    currentModelId: 'auto',
    availableModels: [
      { modelId: 'auto', name: 'auto' },
      { modelId: 'claude-sonnet-4.6', name: 'Claude Sonnet 4.6' },
    ],
  })
  let activeSid = ''
  let activeCwd = ''
  const lines = createInterface({ input: process.stdin, crlfDelay: Infinity })
  for await (const line of lines) {
    const { id, method, params } = JSON.parse(line)
    if (method === 'initialize') {
      write({ id, result: { protocolVersion: 1, agentInfo: { name: 'Mock Kiro' }, agentCapabilities: { loadSession: true, sessionCapabilities: {} } } })
    } else if (method === 'session/new') {
      activeSid = randomUUID()
      activeCwd = params.cwd
      write({ id, result: { sessionId: activeSid, models: modelsInfo() } })
    } else if (method === 'session/load') {
      activeSid = params.sessionId
      activeCwd = params.cwd
      write({ method: 'session/update', params: { sessionId: activeSid, update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'turn 1' } } } })
      write({ method: 'session/update', params: { sessionId: activeSid, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'reply 1' } } } })
      write({ id, result: { models: modelsInfo() } })
    } else if (method === 'session/set_model') {
      let attempt = 0
      try { attempt = Number(readFileSync(attemptsFile, 'utf8')) || 0 } catch {}
      attempt++
      writeFileSync(attemptsFile, String(attempt))
      if (exitAttempts.has(attempt)) {
        process.exit(1)
      }
      write({ id, result: {} })
    } else if (method === 'session/prompt') {
      const list = readJSON(sessionsFile, [])
      if (!list.some((s) => s.sessionId === activeSid)) {
        list.push({ sessionId: activeSid, cwd: activeCwd, title: 'Saved session', updatedAt: new Date().toISOString() })
        writeFileSync(sessionsFile, JSON.stringify(list))
      }
      write({ method: 'session/update', params: { sessionId: activeSid, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'ok' } } } })
      write({ id, result: { stopReason: 'end_turn' } })
    }
  }
  writeFileSync(join(state, 'worker-closed-' + argsLog.length), '')
}
`)
  await chmod(mockBin, 0o755)
  return mockBin
}

async function setupRuntime(t, { exitOnSetModelAttempts, scanMs = 5000, idleMs = 5000 } = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-start-disc-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const cwd = join(root, 'work')
  const stateDir = join(root, 'mock-state')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(cwd), mkdir(stateDir)])

  const mockBin = await createMockKiroBin(t, stateDir, { exitOnSetModelAttempts })
  const node = await startFakeNode(t, {
    strict: true,
    hub: false,
    features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'],
  })
  const runtime = createKiroRuntime({
    bin: mockBin,
    socketPath: node.path,
    env: {
      ...process.env,
      HOME: home,
      USERPROFILE: home,
      KIRO_PERSONA_STATE: storage,
    },
    retryMs: 20,
    scanMs,
    idleMs,
    sessionsDir: storage,
    log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await node.ready
  await until('hello completed', () => node.last('runtime.sessions'))
  return { node, cwd, stateDir }
}

test('session.start without prompt rejects when ACP exits during session/set_model instead of returning a bricked session', async (t) => {
  const { node, cwd } = await setupRuntime(t, { exitOnSetModelAttempts: [1] })

  await assert.rejects(
    node.peer.call('session.start', { cwd, model: 'claude-sonnet-4.6' }),
    /disconnected during startup/,
  )
  assert.deepEqual(node.last('runtime.sessions').sessions, [])
})

test('session.start with prompt rejects as startup disconnect without publishing a ghost session when ACP exits during session/set_model', async (t) => {
  const { node, cwd } = await setupRuntime(t, { exitOnSetModelAttempts: [1] })

  await assert.rejects(
    node.peer.call('session.start', { cwd, model: 'claude-sonnet-4.6', prompt: 'hello' }),
    (err) => {
      assert.match(err.message, /disconnected during startup/)
      assert.notEqual(err.code, 'not_found')
      return true
    },
  )
  assert.deepEqual(node.last('runtime.sessions').sessions, [])
})

test('loaded() rejects and preserves chosen effort when reload worker exits during model restore', async (t) => {
  const { node, cwd, stateDir } = await setupRuntime(t, {
    exitOnSetModelAttempts: [2],
    scanMs: 30,
    idleMs: 60,
  })

  const { session } = await node.peer.call('session.start', {
    cwd,
    model: 'claude-sonnet-4.6',
    effort: 'high',
    prompt: 'turn 1',
  })
  assert.equal(session.model, 'claude-sonnet-4.6')
  assert.equal(session.effort, 'high')

  // Wait for turn 1 to settle, be discovered as persisted by scan(), and let worker #1 idle out.
  await until('turn 1 settled and persisted', () => {
    const row = node.last('runtime.sessions')?.sessions.find((r) => r.session_id === session.session_id)
    return row && row.status === 'done' && row.title === 'Saved session'
  })
  await until('worker #1 idled out', async () => {
    try {
      await readFile(join(stateDir, 'worker-closed-1'))
      return true
    } catch {
      return false
    }
  })

  // Second send spawns worker #2, which exits during session/set_model inside loaded().
  await assert.rejects(
    node.peer.call('session.send', { session_id: session.session_id, text: 'turn 2' }),
    (err) => err.code === 'not_delivered' || /disconnected/i.test(err.message),
  )

  // Retry on worker #3 must still carry the user's chosen effort (not wiped to '' against auto).
  await node.peer.call('session.send', { session_id: session.session_id, text: 'turn 2 retry' })
  await until('turn 2 retry settled', () => {
    const row = node.last('runtime.sessions')?.sessions.find((r) => r.session_id === session.session_id)
    return row && row.status === 'done' && row.rev >= 4
  })

  const finalRow = node.last('runtime.sessions').sessions.find((r) => r.session_id === session.session_id)
  assert.equal(finalRow.model, 'claude-sonnet-4.6')
  assert.equal(finalRow.effort, 'high')

  const argsLog = JSON.parse(await readFile(join(stateDir, 'acp-args.json'), 'utf8'))
  assert.equal(argsLog.length, 3, `expected 3 worker spawns, got ${argsLog.length}`)
  assert.ok(argsLog[2].includes('high'), `worker #3 lost --effort high: ${JSON.stringify(argsLog[2])}`)
})
