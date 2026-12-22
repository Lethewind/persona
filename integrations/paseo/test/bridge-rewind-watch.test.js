import assert from 'node:assert/strict'
import { mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import os from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createPaseoBridge } from '../lib/bridge.js'
import { PaseoClient } from '../lib/paseo.js'
import { agentSnapshot, entry, startFakePaseo } from './fake-paseo.js'

const TMP = realpathSync(os.tmpdir())
const PROJECT = { projectKey: 'prj_1', projectName: 'proj', workspaceName: 'main', checkout: { cwd: TMP, isGit: false } }
const FEATURES = ['prefer_running', 'resume_argv', 'handover', 'transcript', 'launchers', 'start_params', 'modes', 'resume']
const PROVIDERS = { 'my-codex': { extends: 'codex' } }
const ENTRIES = [{ provider: 'my-codex', enabled: true, status: 'ready', label: 'My Codex', models: [{ id: 'gpt', label: 'GPT', isDefault: true }] }]

const talk = (n) => Array.from({ length: n }, (_, i) => {
  const seq = i + 1
  return entry(seq, seq % 2 === 1
    ? { type: 'user_message', text: `u${seq}`, messageId: `u${seq}` }
    : { type: 'assistant_message', text: `a${seq}`, messageId: `a${seq}` })
})

async function setup(t) {
  const codex = agentSnapshot({
    provider: 'my-codex', cwd: TMP, title: 'Codex', status: 'idle',
    updatedAt: '2026-11-04T00:00:00.000Z',
    persistence: { provider: 'my-codex', sessionId: 'th-rewind', metadata: { provider: 'codex' } },
  })
  const fake = await startFakePaseo(t, { providers: PROVIDERS, entries: ENTRIES, agents: [{ agent: codex, project: PROJECT }] })
  const node = await startFakeNode(t, { features: FEATURES, strict: true })
  const home = mkdtempSync(join(os.tmpdir(), 'ppaseo-rw-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: `127.0.0.1:${fake.port}` }))
  const paseo = new PaseoClient({ home, retryMin: 30, retryMax: 100, log: () => {} })
  const bridge = createPaseoBridge({ paseo, log: () => {} }, {
    socketPath: node.path, retryMs: 30, pushDelayMs: 5, refreshMs: 0, sweepMs: 0, callWait: 1500,
  })
  bridge.start()
  t.after(() => bridge.stop())
  await node.ready
  const sessionId = `paseo-${codex.id}`
  await until('codex session listed', () => (node.last('runtime.sessions')?.sessions ?? []).some((r) => r.session_id === sessionId))
  return { fake, node, bridge, codex, sessionId, call: (m, p) => node.peer.call(m, p) }
}

test('re-watching with after_seq across a shorter rewound epoch resets watch cursor so new live items are pushed', async (t) => {
  const { fake, node, bridge, codex, sessionId, call } = await setup(t)
  fake.setTimeline(codex.id, talk(20), 'ep1')
  await call('session.watch', { session_id: sessionId, since_seq: 0 })
  await until('timeline subscription active', () => [...fake.subs.values()].some((s) => s.kind === 'timeline' && s.agentIds.includes(codex.id)))

  // Rewind to a shorter timeline in a new epoch (toSeq drops from 20 to 4).
  fake.setTimeline(codex.id, talk(4), 'ep2')
  fake.update(codex.id, { updatedAt: '2026-11-04T00:01:00.000Z' })
  await until('updatedAt observed', () => bridge.state.agents.get(codex.id)?.agent.updatedAt === '2026-11-04T00:01:00.000Z')

  // SDK watch catch-up calls driver.items({ after_seq: 20 }) while the existing bridge watch is still on ep1/last=20.
  await call('session.watch', { session_id: sessionId, since_seq: 20, history: `paseo:${codex.id}:ep1` })
  await until('watch catch-up reported ep2', () =>
    node.all('session.items').some((p) => p.session_id === sessionId && p.history === `paseo:${codex.id}:ep2` && p.to_seq === 4))

  // A new turn lands in ep2 (seqs 5..6, still below the old pre-rewind cursor 20).
  const before = node.all('session.items').length
  fake.setTimeline(codex.id, talk(6), 'ep2')
  fake.update(codex.id, { updatedAt: '2026-11-04T00:02:00.000Z' })
  fake.stream(codex.id, { type: 'turn_completed', provider: 'codex', turnId: 't2' })

  const pushed = await until('new post-rewind items pushed', () => {
    const fresh = node.all('session.items').slice(before).filter((p) => p.session_id === sessionId && p.to_seq === 6)
    return fresh.length ? fresh : null
  })
  const items = pushed.flatMap((p) => p.items)
  assert.deepEqual(items.map((i) => i.seq), [5, 6])
  assert.equal(pushed[0].from_seq, 4)
  assert.equal(pushed.at(-1).history, `paseo:${codex.id}:ep2`)
})

test('direct session.items(after_seq) across an epoch rewind notifies the active watch and pushes later items', async (t) => {
  const { fake, node, bridge, codex, sessionId, call } = await setup(t)
  fake.setTimeline(codex.id, talk(20), 'ep1')
  await call('session.watch', { session_id: sessionId, since_seq: 0 })
  await until('timeline subscription active', () => [...fake.subs.values()].some((s) => s.kind === 'timeline' && s.agentIds.includes(codex.id)))

  // Rewind to ep2 (toSeq=4) and read via direct session.items({ after_seq }) before refresh() runs.
  fake.setTimeline(codex.id, talk(4), 'ep2')
  fake.update(codex.id, { updatedAt: '2026-11-04T00:01:00.000Z' })
  await until('updatedAt observed', () => bridge.state.agents.get(codex.id)?.agent.updatedAt === '2026-11-04T00:01:00.000Z')

  const res = await call('session.items', { session_id: sessionId, after_seq: 20 })
  assert.equal(res.history, `paseo:${codex.id}:ep2`)
  assert.equal(res.to_seq, 4)

  // Active watch must receive the ep2 history replacement notification.
  await until('watch received ep2 history replacement', () =>
    node.all('session.items').some((p) => p.session_id === sessionId && p.history === `paseo:${codex.id}:ep2` && p.to_seq === 4))

  // Subsequent items in ep2 (seqs 5..6) must also be pushed live.
  const before = node.all('session.items').length
  fake.setTimeline(codex.id, talk(6), 'ep2')
  fake.update(codex.id, { updatedAt: '2026-11-04T00:02:00.000Z' })
  fake.stream(codex.id, { type: 'turn_completed', provider: 'codex', turnId: 't2' })

  const pushed = await until('post-rewind items pushed after direct read', () => {
    const fresh = node.all('session.items').slice(before).filter((p) => p.session_id === sessionId && p.to_seq === 6)
    return fresh.length ? fresh : null
  })
  assert.deepEqual(pushed.flatMap((p) => p.items).map((i) => i.seq), [5, 6])
})
