import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { stepsToItems, toPersonaId, transcriptStateEvidence } from '../lib/map.js'

const SESSION = '0c7d2c4e-5b1a-4f3e-9a6d-2f8b1c3d4e5f'
const SLOW = 15_000

test('stepsToItems and transcriptStateEvidence fold trailing generation errors after silent supervision_finish', () => {
  const steps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-21T11:20:03Z', content: 'supervision ping' },
    {
      step_index: 1,
      type: 'PLANNER_RESPONSE',
      status: 'DONE',
      created_at: '2026-12-21T11:20:04Z',
      model: 'gemini-4-neon-medium',
      tool_calls: [{ name: 'mcp_persona_supervision_finish', args: { summary: 'All clear.', visibility: 'silent' } }],
    },
    {
      step_index: 2,
      type: 'GENERIC',
      status: 'DONE',
      created_at: '2026-12-21T11:20:08Z',
      content: 'Created At: 2026-12-21T19:20:08+08:00\nCompleted At: 2026-12-21T19:20:09+08:00\n{"level":"triage","summary":"All clear.","visibility":"silent"}',
    },
    {
      step_index: 3,
      type: 'PLANNER_RESPONSE',
      status: 'ERROR',
      error: 'response encountered a generation error',
      created_at: '2026-12-21T11:20:09Z',
      thinking: 'Confirming completion.',
    },
    {
      step_index: 4,
      type: 'PLANNER_RESPONSE',
      status: 'ERROR',
      error: 'response encountered a generation error',
      created_at: '2026-12-21T11:20:45Z',
      thinking: 'Finalizing.',
    },
  ]

  const mapped = stepsToItems(steps)
  assert.equal(mapped.turnError, undefined)
  assert.equal(mapped.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error')), false)

  const evidence = transcriptStateEvidence(steps)
  assert.equal(evidence.last?.failed, false)
})

test('stepsToItems preserves generation errors on ordinary or promoted turns', () => {
  const ordinary = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-21T11:20:03Z', content: 'hello' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'ERROR', error: 'response encountered a generation error', created_at: '2026-12-21T11:20:09Z' },
  ]
  const ordinaryMapped = stepsToItems(ordinary)
  assert.equal(ordinaryMapped.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(ordinaryMapped.items.some((it) => typeof it.text === 'string' && it.text.includes('API Error: response encountered a generation error')), true)
  assert.equal(transcriptStateEvidence(ordinary).last?.failed, true)

  const promoted = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', created_at: '2026-12-21T11:20:03Z', content: 'supervision ping' },
    {
      step_index: 1,
      type: 'PLANNER_RESPONSE',
      status: 'DONE',
      created_at: '2026-12-21T11:20:04Z',
      tool_calls: [{ name: 'mcp_persona_supervision_finish', args: { summary: 'Visible.', visibility: 'silent' } }],
    },
    {
      step_index: 2,
      type: 'GENERIC',
      status: 'DONE',
      created_at: '2026-12-21T11:20:08Z',
      content: '{"ok":true,"noop":true,"downgraded":true,"visibility":"user","level":"user"}',
    },
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'ERROR', error: 'response encountered a generation error', created_at: '2026-12-21T11:20:09Z' },
  ]
  const promotedMapped = stepsToItems(promoted)
  assert.equal(promotedMapped.turnError?.turn_error, 'response encountered a generation error')
  assert.equal(transcriptStateEvidence(promoted).last?.failed, true)
})

const FAKE_SCRIPT = `
import { appendFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

const args = process.argv.slice(2)
const record = args[args.indexOf('--record') + 1]
const log = (obj) => appendFileSync(record, JSON.stringify(obj) + '\\n')
const send = (obj) => process.stdout.write(JSON.stringify(obj) + '\\n')
const SESSION = '${SESSION}'
let activePromptId = null

log({ started: process.pid })

const rl = createInterface({ input: process.stdin })
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  log(msg)
  if (msg.method === 'initialize') {
    send({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: 1, agentCapabilities: { loadSession: true } } })
    return
  }
  if (msg.method === 'session/new' || msg.method === 'session/load') {
    send({ jsonrpc: '2.0', id: msg.id, result: { sessionId: SESSION } })
    return
  }
  if (msg.method === 'session/set_mode' || msg.method === 'session/set_model' || msg.method === 'session/set_config_option') {
    send({ jsonrpc: '2.0', id: msg.id, result: {} })
    return
  }
  if (msg.method === 'session/cancel') {
    if (activePromptId !== null) {
      const id = activePromptId
      activePromptId = null
      send({ jsonrpc: '2.0', id, result: { stopReason: 'cancelled' } })
    }
    return
  }
  if (msg.method === 'session/prompt') {
    const text = (msg.params?.prompt || []).map((b) => b.text || '').join('')
    if (text.includes('SILENT_FINISH')) {
      activePromptId = msg.id
      send({
        jsonrpc: '2.0',
        method: 'session/update',
        params: {
          sessionId: SESSION,
          update: {
            sessionUpdate: 'tool_call',
            toolCallId: 'tc-sf-1',
            name: 'mcp_persona_supervision_finish',
            status: 'in_progress',
            rawInput: { visibility: 'silent', summary: 'Checked quietly.' },
          },
        },
      })
      setTimeout(() => {
        send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: {
            sessionId: SESSION,
            update: {
              sessionUpdate: 'tool_call_update',
              toolCallId: 'tc-sf-1',
              status: 'completed',
              content: [{ type: 'content', content: { type: 'text', text: '{"level":"triage","summary":"Checked quietly.","visibility":"silent"}' } }],
            },
          },
        })
      }, 20)
      return
    }
    if (text.includes('PARALLEL_TOOLS')) {
      activePromptId = msg.id
      send({
        jsonrpc: '2.0',
        method: 'session/update',
        params: {
          sessionId: SESSION,
          update: {
            sessionUpdate: 'tool_call',
            toolCallId: 'tc-work-1',
            name: 'mcp_persona_agent_send',
            status: 'in_progress',
            rawInput: { text: 'continue' },
          },
        },
      })
      send({
        jsonrpc: '2.0',
        method: 'session/update',
        params: {
          sessionId: SESSION,
          update: {
            sessionUpdate: 'tool_call',
            toolCallId: 'tc-sf-2',
            name: 'mcp_persona_supervision_finish',
            status: 'in_progress',
            rawInput: { visibility: 'silent', summary: 'Sent.' },
          },
        },
      })
      setTimeout(() => {
        send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: {
            sessionId: SESSION,
            update: {
              sessionUpdate: 'tool_call_update',
              toolCallId: 'tc-sf-2',
              status: 'completed',
              content: [{ type: 'content', content: { type: 'text', text: '{"level":"triage","summary":"Sent.","visibility":"silent"}' } }],
            },
          },
        })
      }, 20)
      setTimeout(() => {
        send({
          jsonrpc: '2.0',
          method: 'session/update',
          params: {
            sessionId: SESSION,
            update: {
              sessionUpdate: 'tool_call_update',
              toolCallId: 'tc-work-1',
              status: 'completed',
              content: [{ type: 'content', content: { type: 'text', text: 'Sent ok.' } }],
            },
          },
        })
      }, 120)
      return
    }
    send({
      jsonrpc: '2.0',
      method: 'session/update',
      params: {
        sessionId: SESSION,
        update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Next turn reply.' } },
      },
    })
    send({ jsonrpc: '2.0', id: msg.id, result: { stopReason: 'end_turn' } })
  }
})
`

test('AGY runtime short-circuits after silent supervision_finish and accepts the next prompt cleanly', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-silent-sc-'))
  const record = join(dir, 'record.jsonl')
  const fakePath = join(dir, 'fake-acp.mjs')
  const agyBin = join(dir, 'agy')
  const agyDir = join(dir, 'config')
  writeFileSync(record, '')
  writeFileSync(fakePath, FAKE_SCRIPT)
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fakePath}' --record '${record}' "$@"\n`)
  chmodSync(agyBin, 0o755)
  mkdirSync(join(agyDir, 'brain', SESSION), { recursive: true })
  const received = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
  t.after(() => {
    for (const m of received()) {
      if (m.started) {
        try { process.kill(m.started, 'SIGKILL') } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })

  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ agyBin, agyDir, home: dir, socketPath: n.path, log: () => {} })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready

  const { session } = await n.peer.call('session.start', { cwd: dir, prompt: 'SILENT_FINISH', assistant: true })
  const pid = session.session_id
  assert.equal(pid, toPersonaId(SESSION))

  await until('session/cancel sent after silent supervision_finish', () => received().some((m) => m.method === 'session/cancel'), SLOW)
  await until('runtime settled idle after short-circuit', () => runtime.idle(), SLOW)

  const row = n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
  assert.equal(row?.turn_error || '', '')

  // Follow-up message must execute cleanly without stale cancel or dirty queue state.
  await n.peer.call('session.send', { session_id: pid, text: 'NEXT_TURN', assistant: true })
  await until('follow-up prompt settled cleanly', () => {
    const prompts = received().filter((m) => m.method === 'session/prompt')
    return prompts.length === 2 && runtime.idle()
  }, SLOW)

  // Parallel tool calls: cancel must wait until the sibling tool completes.
  const cancelsBefore = received().filter((m) => m.method === 'session/cancel').length
  await n.peer.call('session.send', { session_id: pid, text: 'PARALLEL_TOOLS', assistant: true })
  await until('parallel silent turn short-circuited after sibling finished', () => {
    return received().filter((m) => m.method === 'session/cancel').length === cancelsBefore + 1 && runtime.idle()
  }, SLOW)
})
