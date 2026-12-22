import assert from 'node:assert/strict'
import { mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import os from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createPaseoBridge } from '../lib/bridge.js'
import { PaseoClient } from '../lib/paseo.js'
import { agentSnapshot, startFakePaseo } from './fake-paseo.js'

const TMP = realpathSync(os.tmpdir())
const PROJECT = { projectKey: 'prj_m', projectName: 'proj', workspaceName: 'main', checkout: { cwd: TMP, isGit: false } }
const FEATURES = ['prefer_running', 'resume_argv', 'handover', 'transcript', 'launchers', 'start_params', 'modes', 'resume']
const PROVIDERS = { 'my-claude': { extends: 'claude' } }
const ENTRIES = [{
  provider: 'my-claude',
  enabled: true,
  status: 'ready',
  label: 'My Claude',
  models: [
    {
      id: 'claude-sonnet-4',
      label: 'Sonnet 4',
      isDefault: true,
      thinkingOptions: [{ id: 'low' }, { id: 'high' }],
    },
    {
      id: 'claude-opus-5',
      label: 'Opus 5',
      aliases: ['opus'],
      thinkingOptions: [{ id: 'low' }, { id: 'xhigh' }, { id: 'max' }],
    },
  ],
}]

async function setup(t) {
  const agent = agentSnapshot({
    provider: 'my-claude',
    cwd: TMP,
    title: 'Claude',
    status: 'idle',
    model: 'claude-sonnet-4',
    currentModeId: 'default',
    availableModes: [{ id: 'default', label: 'Default' }, { id: 'plan', label: 'Plan' }],
    persistence: { provider: 'my-claude', sessionId: '11111111-1111-4111-8111-111111111111', metadata: { provider: 'claude' } },
  })
  const fake = await startFakePaseo(t, { providers: PROVIDERS, entries: ENTRIES, agents: [{ agent, project: PROJECT }] })
  const node = await startFakeNode(t, { features: FEATURES, strict: true })
  const home = mkdtempSync(join(os.tmpdir(), 'ppaseo-modes-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: `127.0.0.1:${fake.port}` }))
  const paseo = new PaseoClient({ home, retryMin: 30, retryMax: 100, log: () => {} })
  const bridge = createPaseoBridge({ paseo, log: () => {} }, {
    socketPath: node.path, retryMs: 30, pushDelayMs: 5, refreshMs: 0, sweepMs: 0, callWait: 1500,
  })
  bridge.start()
  t.after(() => bridge.stop())
  await node.ready
  const sessionId = '11111111-1111-4111-8111-111111111111'
  await until('claude session listed', () => (node.last('runtime.sessions')?.sessions ?? []).some((r) => r.session_id === sessionId))
  return { fake, sessionId, call: (m, p) => node.peer.call(m, p) }
}

test('session.modes validates permission_mode and effort before sending any Paseo mutation RPC', async (t) => {
  const { fake, sessionId, call } = await setup(t)

  await assert.rejects(
    call('session.modes', { session_id: sessionId, model: 'claude-opus-5', effort: 'high' }),
    (err) => err.code === 'bad_request',
  )
  await assert.rejects(
    call('session.modes', { session_id: sessionId, model: 'claude-opus-5', permission_mode: 'acceptEdits' }),
    (err) => err.code === 'bad_request',
  )
  await assert.rejects(
    call('session.modes', { session_id: sessionId, permission_mode: 'plan', effort: 'max' }),
    (err) => err.code === 'bad_request',
  )

  assert.deepEqual(fake.requestsOf('set_agent_model_request'), [], 'rejected modes() must not mutate model')
  assert.deepEqual(fake.requestsOf('set_agent_mode_request'), [], 'rejected modes() must not mutate mode')
  assert.deepEqual(fake.requestsOf('set_agent_thinking_request'), [], 'rejected modes() must not mutate effort')
})

test('session.modes validates effort against the aliased model thinkingOptions instead of falling back to default model', async (t) => {
  const { fake, sessionId, call } = await setup(t)

  // 'opus' is an alias for claude-opus-5, which does NOT offer 'high' (default claude-sonnet-4 does).
  await assert.rejects(
    call('session.modes', { session_id: sessionId, model: 'opus', effort: 'high' }),
    (err) => err.code === 'bad_request',
  )
  assert.deepEqual(fake.requestsOf('set_agent_model_request'), [])

  // 'opus' DOES offer 'xhigh' (default claude-sonnet-4 does not).
  await call('session.modes', { session_id: sessionId, model: 'opus', effort: 'xhigh' })
  assert.equal(fake.requestsOf('set_agent_model_request').length, 1)
  assert.equal(fake.requestsOf('set_agent_model_request')[0].modelId, 'opus')
  assert.equal(fake.requestsOf('set_agent_thinking_request').length, 1)
  assert.equal(fake.requestsOf('set_agent_thinking_request')[0].thinkingOptionId, 'xhigh')
})
