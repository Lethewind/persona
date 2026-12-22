import assert from 'node:assert/strict'
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createKiroRuntime } from '../lib/runtime.js'

const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function createMockKiroBin(t, stateDir) {
  const scriptDir = await mkdtemp(join(tmpdir(), 'kiro-perm-mock-'))
  t.after(() => removeRoot(scriptDir))
  const mockBin = join(scriptDir, 'mock-kiro.mjs')
  await writeFile(mockBin, `#!/usr/bin/env node
import { randomUUID } from 'node:crypto'
import { writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const state = ${JSON.stringify(stateDir)}
if (process.argv.includes('--list-models')) {
  process.stdout.write(JSON.stringify({ models: [{ model_id: 'auto', model_name: 'auto', context_window_tokens: 1000000 }], default_model: 'auto' }), () => process.exit(0))
} else if (process.argv.includes('--list-sessions')) {
  process.stdout.write('[]', () => process.exit(0))
} else if (process.argv.includes('acp')) {
  const write = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
  const sid = randomUUID()
  let promptId = null
  const lines = createInterface({ input: process.stdin, crlfDelay: Infinity })
  for await (const line of lines) {
    const { id, method, params, result } = JSON.parse(line)
    if (method === 'initialize') {
      write({ id, result: { protocolVersion: 1, agentInfo: { name: 'Mock Kiro' }, agentCapabilities: { loadSession: true, sessionCapabilities: {} } } })
    } else if (method === 'session/new') {
      write({ id, result: { sessionId: sid, models: { currentModelId: 'auto', availableModels: [{ modelId: 'auto', name: 'auto' }] } } })
    } else if (method === 'session/prompt') {
      promptId = id
      write({ method: 'session/update', params: { sessionId: sid, update: { sessionUpdate: 'tool_call', toolCallId: 'tool-1', title: 'Run command', kind: 'execute', rawInput: { command: 'printf hi' } } } })
      write({ id: 'perm-1', method: 'session/request_permission', params: { sessionId: sid, toolCall: { toolCallId: 'tool-1', title: 'Run command', rawInput: { command: 'printf hi' } }, options: [{ kind: 'allow_once', optionId: 'once' }, { kind: 'reject_once', optionId: 'deny' }] } })
      await writeFile(join(state, 'perm-sent'), '')
    } else if (method === 'session/cancel') {
      await writeFile(join(state, 'cancel-seen'), '')
    } else if (id === 'perm-1') {
      await writeFile(join(state, 'perm-result.json'), JSON.stringify(result))
      if (promptId !== null) {
        write({ id: promptId, result: { stopReason: 'cancelled' } })
        promptId = null
      }
    }
  }
}
`)
  await chmod(mockBin, 0o755)
  return mockBin
}

test('permission returns cancelled when turn is interrupted while awaiting shellGatesReady', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-interrupt-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const stateDir = join(root, 'mock-state')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(assistantCwd, { recursive: true }), mkdir(stateDir)])
  await mkdir(join(personaHome, 'bin'), { recursive: true })
  await writeFile(join(personaHome, 'bin', personadName), '')

  const mockBin = await createMockKiroBin(t, stateDir)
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
      PERSONA_HOME: personaHome,
      KIRO_PERSONA_STATE: storage,
      KIRO_TEST_STATE: storage,
    },
    retryMs: 20,
    scanMs: 25,
    idleMs: 140,
    assistantIdleMs: 140,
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

  let releaseTools
  let toolsEntered = false
  const toolsGate = new Promise((resolve) => { releaseTools = resolve })
  const origOnRequest = node.peer.onRequest
  node.peer.onRequest = async (method, params, signal) => {
    if (method === 'mcp.tools') {
      toolsEntered = true
      await toolsGate
    }
    return origOnRequest(method, params, signal)
  }

  try {
    node.setHub(true)
    await until('shellGatesReady requested mcp.tools', () => toolsEntered)

    const { session } = await node.peer.call('session.start', { cwd: assistantCwd, assistant: true })
    await node.peer.call('session.send', {
      session_id: session.session_id,
      text: 'run something',
      mode: 'bypassPermissions',
    })

    // Wait for Kiro's permission request to be dispatched before interrupting the turn.
    await until('permission request sent', async () => {
      try {
        await readFile(join(stateDir, 'perm-sent'))
        return true
      } catch {
        return false
      }
    })
    await new Promise((resolve) => setTimeout(resolve, 30))
    const interrupting = node.peer.call('session.interrupt', { session_id: session.session_id })
    await until('session/cancel reached worker', async () => {
      try {
        await readFile(join(stateDir, 'cancel-seen'))
        return true
      } catch {
        return false
      }
    })

    releaseTools()
    await interrupting
  } finally {
    releaseTools()
  }

  const permResult = JSON.parse(await readFile(join(stateDir, 'perm-result.json'), 'utf8'))
  assert.deepEqual(permResult, { outcome: { outcome: 'cancelled' } })
})
