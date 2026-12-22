import assert from 'node:assert/strict'
import { mkdtemp, readdir, readFile, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { Peer, SUBPROTOCOL } from '../../runtime-sdk/index.js'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { parseConfig } from '../lib/config.js'
import { createManagedAgentsRuntime } from '../lib/runtime.js'
import { startFakeMA } from '../testing/fake-ma.mjs'

const MODEL_KEY = 'model-secret-abcdef'

async function fixture(t, { ma: maOpts = {}, profile = {}, node: nodeOpts = {} } = {}) {
  const ma = await startFakeMA(maOpts)
  t.after(() => ma.close())
  const node = await startFakeNode(t, { strict: true, ...nodeOpts })
  const config = parseConfig({ profiles: [{ id: 'cloud', name: 'Ark', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY',
    headers: { 'X-Ark-Beta': 'agentic-2026-06-01' }, model_headers: { Authorization: 'env:MODEL_AUTH' },
    start: { agent: 'agent-a', environment_id: 'env-1', label: 'Helper' }, poll_seconds: 1, ...profile }] })
  assert.deepEqual(config.problems, [])
  const logs = []
  const dir = await mkdtemp(join(tmpdir(), 'ma-rt-'))
  const rt = createManagedAgentsRuntime({ config, statePath: join(dir, 'state.json'), env: { MA_KEY: ma.key, MODEL_AUTH: `Bearer ${MODEL_KEY}` },
    log: (m) => logs.push(m), pollScale: 0.05, runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10, answerFirst: 'phone' } })
  await rt.start()
  await node.ready
  t.after(() => rt.stop())
  const rows = () => node.last('runtime.sessions')?.sessions ?? []
  const items = (sid) => node.all('session.items').filter((b) => b.session_id === sid).flatMap((b) => b.items ?? [])
  return { ma, node, rt, logs, rows, items }
}

async function launcherProfiles(t) {
  const mas = await Promise.all([startFakeMA({ list: false }), startFakeMA({ list: false })])
  for (const ma of mas) t.after(() => ma.close())
  assert.notEqual(mas[0].url, mas[1].url)
  const config = parseConfig({ profiles: mas.map((ma, i) => ({
    id: `profile-${i + 1}`, mode: 'self', base_url: ma.url, api_key: `env:MA_${i + 1}_KEY`,
    start: { agent: `agent-${i + 1}`, environment_id: `env-${i + 1}` }, poll_seconds: 1,
  })) })
  assert.deepEqual(config.problems, [])
  const env = Object.fromEntries(mas.map((ma, i) => [`MA_${i + 1}_KEY`, ma.key]))
  const statePath = join(await mkdtemp(join(tmpdir(), 'ma-launcher-')), 'state.json')
  return { mas, config, env, statePath }
}

// The node's end of a daemon connection, with its launcher rewritten by daemons.json.
function dialDaemonNode(url, token) {
  const ws = new WebSocket(url, { protocols: [SUBPROTOCOL], headers: { authorization: `Bearer ${token}` } })
  const handlers = { data: [], close: [], error: [] }
  const socket = {
    setEncoding() {},
    on(ev, fn) { (handlers[ev] ??= []).push(fn) },
    write(s) { ws.send(s.endsWith('\n') ? s.slice(0, -1) : s) },
    destroy() { ws.close() },
  }
  const node = { ws, hello: undefined }
  ws.onmessage = (e) => handlers.data.forEach((fn) => fn(String(e.data) + '\n'))
  ws.onclose = () => handlers.close.forEach((fn) => fn())
  ws.onerror = () => {}
  node.peer = new Peer(socket, {
    prefix: 'n',
    onRequest: async (method, params) => {
      if (method === 'runtime.hello') {
        node.hello = params
        return { protocol: 1, node_version: 'test', hub: true, features: ['prefer_running'] }
      }
      throw new Error(`unexpected ${method}`)
    },
    onEvent: () => {},
  })
  return node
}

test('hello names the runtime and its launcher; sessions are listed grouped by agent', async (t) => {
  const { ma, node, rt, rows } = await fixture(t)
  assert.equal(node.hello.runtime, 'managed-agents')
  assert.equal(node.hello.name, 'Managed Agents')
  assert.deepEqual(node.hello.caps, { ...node.hello.caps, start: true, send: true, interrupt: true })
  assert.deepEqual(node.hello.launchers, [{ name: 'ma-cloud', display_name: 'Helper', agent: 'managed-agents', model: '' }])
  const s = ma.create({ title: 'Quarterly report', agent: 'agent-a' })
  ma.emit(s.id, { type: 'user.message', content: [{ type: 'text', text: 'hello' }] })
  ma.emit(s.id, { type: 'agent.message', content: [{ type: 'text', text: 'Hi there' }] })
  ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
  await rt.refresh()
  const row = await until('listed', () => rows().find((r) => r.session_id === `cloud.${s.id}`))
  assert.equal(row.title, 'Quarterly report')
  assert.equal(row.space_id, 'cloud:agent-a')
  assert.equal(row.space_name, 'Helper')
  assert.equal(row.model, 'model-x')
})

test('reads a conversation page by page, with the key on every request and the model key nowhere but sends', async (t) => {
  const { ma, node, rt } = await fixture(t, { ma: { pageSize: 2 } })
  const s = ma.create({ title: 'Read me' })
  ma.emit(s.id, { type: 'user.message', content: [{ type: 'text', text: 'list files' }] })
  ma.emit(s.id, { type: 'session.status_running' })
  ma.emit(s.id, { type: 'agent.tool_use', name: 'bash', input: { command: 'ls' }, evaluated_permission: 'allow' })
  ma.emit(s.id, { type: 'agent.tool_result', tool_use_id: s.events[2].id, content: [{ type: 'text', text: 'a.txt' }] })
  ma.emit(s.id, { type: 'agent.message', content: [{ type: 'text', text: 'One file: a.txt' }] })
  ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
  await rt.refresh()
  const sid = `cloud.${s.id}`
  const page = await node.peer.call('session.items', { session_id: sid })
  assert.deepEqual(page.items.map((i) => i.kind), ['text', 'tool_use', 'tool_result', 'text'])
  assert.equal(page.history, `ma:${sid}`)
  assert.equal(page.to_seq, 6)
  assert.equal(page.items[1].tool_name, 'Bash')
  const last = await node.peer.call('session.items', { session_id: sid, turns: 1, after_seq: 5 })
  assert.equal(last.to_seq, 6)
  // Three pages of two events each were followed.
  assert.ok(ma.requests.filter((r) => r.path.endsWith('/events') && r.method === 'GET').length >= 3)
  for (const r of ma.requests) {
    assert.equal(r.headers.authorization, `Bearer ${ma.key}`)
    assert.equal(r.headers['x-ark-beta'], 'agentic-2026-06-01')
    assert.equal(r.headers['x-user-model-header-authorization'], undefined, `${r.method} ${r.path} carried the model key`)
  }
})

test('sends a message once per client_msg_id and pushes the reply as it lands', async (t) => {
  const { ma, node, rt, rows, items } = await fixture(t)
  const s = ma.create({ title: 'Chat' })
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('listed', () => rows().find((r) => r.session_id === sid))
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await node.peer.call('session.send', { session_id: sid, text: 'ping', client_msg_id: 'm1' })
  await node.peer.call('session.send', { session_id: sid, text: 'ping', client_msg_id: 'm1' }) // the app retries
  await until('the reply', () => items(sid).some((i) => i.text === 'echo: ping'), 5000)
  const posts = ma.requests.filter((r) => r.method === 'POST' && r.path.endsWith('/events'))
  assert.equal(posts.length, 1)
  assert.deepEqual(JSON.parse(posts[0].body), { events: [{ type: 'user.message', content: [{ type: 'text', text: 'ping' }] }] })
  // BYOK: the model credential rides on the send, under the configured prefix.
  assert.equal(posts[0].headers['x-user-model-header-authorization'], `Bearer ${MODEL_KEY}`)
  await until('done', () => rows().find((r) => r.session_id === sid)?.status === 'done', 5000)
  assert.equal(rows().find((r) => r.session_id === sid).last_text, 'echo: ping')
  // Pushed batches continue each other.
  const batches = node.all('session.items').filter((b) => b.session_id === sid)
  for (let i = 1; i < batches.length; i++) assert.equal(batches[i].from_seq, batches[i - 1].to_seq)
})

test('streams live text while watched', async (t) => {
  let release
  const { ma, node, rt, rows } = await fixture(t, { ma: { agent: async (s, text, api) => {
    api.emit(s.id, { type: 'session.status_running' })
    await new Promise((r) => { release = r })
    api.delta(s.id, 'evt-live', 'Hel')
    api.delta(s.id, 'evt-live', 'lo')
    await new Promise((r) => setTimeout(r, 300))
    api.emit(s.id, { id: 'evt-live', type: 'agent.message', content: [{ type: 'text', text: 'Hello' }] })
    api.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
  } } })
  const s = ma.create()
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('listed', () => rows().find((r) => r.session_id === sid))
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('the stream open', () => ma.streamCount() > 0, 3000)
  await node.peer.call('session.send', { session_id: sid, text: 'hi', client_msg_id: 'm' })
  await until('the agent runs', () => release, 3000)
  release()
  await until('live text', () => node.all('session.delta').some((d) => d.session_id === sid && d.text === 'Hello'), 3000)
  await until('it ends', () => node.all('session.delta').some((d) => d.session_id === sid && d.text === ''), 3000)
})

test('a tool confirmation becomes a permission card; allow and deny go back as tool confirmations', async (t) => {
  let answered = []
  const { ma, node, rt, rows, items } = await fixture(t, { ma: {
    agent: async (s, text, api) => {
      api.emit(s.id, { type: 'session.status_running' })
      const call = api.emit(s.id, { type: 'agent.tool_use', name: 'bash', input: { command: `rm ${text}` }, evaluated_permission: 'ask' })
      api.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'requires_action', event_ids: [call.id] } })
    },
    onAnswer: async (s, ev, api) => {
      answered.push(ev)
      api.emit(s.id, { type: 'session.status_running' })
      api.emit(s.id, { type: 'agent.tool_result', tool_use_id: ev.tool_use_id, content: [{ type: 'text', text: ev.result === 'allow' ? 'removed' : 'denied' }], is_error: ev.result !== 'allow' })
      api.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
    },
  } })
  node.resolve = (ix) => (ix.tool_input.command === 'rm a' ? { allow: true } : { allow: false, message: 'keep it' })
  const s = ma.create()
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('listed', () => rows().find((r) => r.session_id === sid))
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await node.peer.call('session.send', { session_id: sid, text: 'a', client_msg_id: 'a' })
  await until('allowed', () => answered.length === 1, 5000)
  const card = node.asked[0]
  assert.equal(card.kind, 'permission')
  assert.equal(card.session_id, sid)
  assert.equal(card.tool_name, 'Bash')
  assert.equal(card.summary, 'rm a')
  assert.deepEqual({ ...answered[0], session_thread_id: undefined }, { type: 'user.tool_confirmation', tool_use_id: card.tool_use_id, result: 'allow', session_thread_id: undefined })
  await until('done', () => rows().find((r) => r.session_id === sid)?.status === 'done', 5000)
  await node.peer.call('session.send', { session_id: sid, text: 'b', client_msg_id: 'b' })
  await until('denied', () => answered.length === 2, 5000)
  assert.equal(answered[1].result, 'deny')
  assert.equal(answered[1].deny_message, 'keep it')
  await until('the result', () => items(sid).some((i) => i.kind === 'tool_result' && i.text === 'denied'), 5000)
  assert.equal(node.asked.length, 2, 'each call is asked once')
})

test('AskQuestion and ExitPlanMode become question and plan cards answered with custom tool results', async (t) => {
  const results = []
  const { ma, node, rt, rows } = await fixture(t, { ma: {
    agent: async (s, text, api) => {
      api.emit(s.id, { type: 'session.status_running' })
      const call = text === 'q'
        ? api.emit(s.id, { type: 'agent.custom_tool_use', name: 'AskQuestion', input: { questions: [{ question: 'Which city?', header: 'City', options: [{ label: 'Paris' }, { label: 'Rome' }] }] } })
        : api.emit(s.id, { type: 'agent.custom_tool_use', name: 'ExitPlanMode', input: { title: 'Trip', plan: '1. Book\n2. Go' } })
      api.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'requires_action', event_ids: [call.id] } })
    },
    onAnswer: async (s, ev, api) => {
      results.push(ev)
      api.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
    },
  } })
  node.resolve = (ix) => (ix.kind === 'question' ? { answers: { 'Which city?': 'Rome' } } : { approve: true, mode: 'acceptEdits' })
  const s = ma.create()
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('listed', () => rows().find((r) => r.session_id === sid))
  await node.peer.call('session.send', { session_id: sid, text: 'q', client_msg_id: 'q' })
  await until('answered', () => results.length === 1, 5000)
  assert.equal(node.asked[0].kind, 'question')
  assert.equal(node.asked[0].questions[0].question, 'Which city?')
  assert.deepEqual(JSON.parse(results[0].content[0].text), { answers: { 'Which city?': 'Rome' } })
  await until('done', () => rows().find((r) => r.session_id === sid)?.status === 'done', 5000)
  await node.peer.call('session.send', { session_id: sid, text: 'p', client_msg_id: 'p' })
  await until('approved', () => results.length === 2, 5000)
  assert.equal(node.asked[1].kind, 'plan')
  assert.match(node.asked[1].plan, /1\. Book/)
  assert.equal(JSON.parse(results[1].content[0].text).decision, 'approved')
})

test('a card answered elsewhere is withdrawn from the phone', async (t) => {
  const { ma, node, rt, rows } = await fixture(t)
  let asked
  node.resolve = () => new Promise((r) => { asked = r })
  const s = ma.create()
  const call = ma.emit(s.id, { type: 'agent.tool_use', name: 'bash', input: { command: 'deploy' }, evaluated_permission: 'ask' })
  ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'requires_action', event_ids: [call.id] } })
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('blocked', () => rows().find((r) => r.session_id === sid)?.status === 'blocked', 5000)
  await until('asked', () => asked, 3000)
  ma.emit(s.id, { type: 'user.tool_confirmation', tool_use_id: call.id, result: 'allow' })
  ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
  await until('withdrawn', () => node.events.some((e) => e.event === 'interaction.cancel'), 5000)
  asked({ dismiss: true })
})

test('a terminated session withdraws pending cards and reports offline instead of blocked', async (t) => {
  const { ma, node, rt, rows } = await fixture(t)
  let asked
  node.resolve = () => new Promise((r) => { asked = r })
  const s = ma.create()
  const call = ma.emit(s.id, { type: 'agent.tool_use', name: 'bash', input: { command: 'deploy' }, evaluated_permission: 'ask' })
  ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'requires_action', event_ids: [call.id] } })
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('blocked', () => rows().find((r) => r.session_id === sid)?.status === 'blocked', 5000)
  await until('asked', () => asked, 3000)
  ma.emit(s.id, { type: 'session.status_terminated' })
  await until('withdrawn', () => node.events.some((e) => e.event === 'interaction.cancel'), 5000)
  await until('offline', () => rows().find((r) => r.session_id === sid)?.status === 'offline', 5000)
  asked({ dismiss: true })
})

test('starts a session from the launcher, with its first message, and keeps listing it without a list route', async (t) => {
  const { ma, node, rt, rows, items } = await fixture(t, { ma: { list: false } })
  const { session } = await node.peer.call('session.start', { launcher: 'ma-cloud', cwd: '/tmp', prompt: 'plan a trip', client_msg_id: 'first' })
  assert.match(session.session_id, /^cloud\.sesn-/)
  const created = ma.requests.find((r) => r.method === 'POST' && r.path === '/api/v3/sessions')
  assert.deepEqual(JSON.parse(created.body), { agent: 'agent-a', environment_id: 'env-1', title: 'plan a trip' })
  await node.peer.call('session.watch', { session_id: session.session_id, since_seq: 0 })
  await until('the reply', () => items(session.session_id).some((i) => i.text === 'echo: plan a trip'), 5000)
  await rt.refresh()
  await until('still listed', () => rows().some((r) => r.session_id === session.session_id && r.started_by_persona), 3000)
})

test('an unknown launcher creates no session and sends no prompt to either endpoint', async (t) => {
  const { mas, config, env, statePath } = await launcherProfiles(t)
  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({ config, env, statePath, pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 } })
  t.after(() => rt.stop())
  await rt.start()
  await node.ready
  const err = await node.peer.call('session.start', { launcher: 'stale-launcher', cwd: '/tmp', prompt: 'must not be routed', client_msg_id: 'unknown' })
    .then(() => undefined, (e) => e)
  assert.deepEqual(mas.map((ma) => ma.requests.filter((r) => r.method === 'POST').map((r) => r.path)), [[], []])
  assert.equal(err?.code, 'launcher_missing')
  for (const ma of mas) assert.equal(ma.sessions.size, 0)
})

test('a daemon alias still starts the first profile and sends its prompt only there', async (t) => {
  const { mas, config, env, statePath } = await launcherProfiles(t)
  const token = 'test-daemon-token'
  const rt = createManagedAgentsRuntime({ config, env, statePath, pollScale: 0.05,
    runtimeOptions: { listen: { port: 0, token }, pushDelayMs: 10 } })
  t.after(() => rt.stop())
  const addr = await rt.start()
  const node = dialDaemonNode(`ws://127.0.0.1:${addr.port}/persona/runtime`, token)
  t.after(() => node.ws.close())
  await until('daemon hello', () => node.hello)
  const { session } = await node.peer.call('session.start', { launcher: 'daemon-alias', cwd: '/tmp', prompt: 'daemon prompt', client_msg_id: 'daemon' })
  assert.match(session.session_id, /^profile-1\.sesn-/)
  assert.equal(mas[0].sessions.size, 1)
  const created = mas[0].requests.find((r) => r.method === 'POST' && r.path === '/api/v3/sessions')
  assert.deepEqual(JSON.parse(created.body), { agent: 'agent-1', environment_id: 'env-1', title: 'daemon prompt' })
  const sent = mas[0].requests.find((r) => r.method === 'POST' && r.path.endsWith('/events'))
  assert.deepEqual(JSON.parse(sent.body), { events: [{ type: 'user.message', content: [{ type: 'text', text: 'daemon prompt' }] }] })
  assert.equal(mas[1].sessions.size, 0)
  assert.deepEqual(mas[1].requests.filter((r) => r.method === 'POST'), [])
})

test('interrupt sends user.interrupt and settles once the turn ended', async (t) => {
  const { ma, node, rt, rows } = await fixture(t, { ma: { agent: async (s, text, api) => api.emit(s.id, { type: 'session.status_running' }) } })
  const s = ma.create()
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('listed', () => rows().find((r) => r.session_id === sid))
  await node.peer.call('session.send', { session_id: sid, text: 'long job', client_msg_id: 'x' })
  await until('working', () => rows().find((r) => r.session_id === sid)?.status === 'working', 5000)
  const res = await node.peer.call('session.interrupt', { session_id: sid })
  assert.deepEqual(res, { ok: true, settled: true })
  assert.ok(ma.requests.some((r) => r.method === 'POST' && JSON.parse(r.body || '{}').events?.[0]?.type === 'user.interrupt'))
})

test('a session the server does not have is not_found and leaves nothing behind', async (t) => {
  const { node, rt } = await fixture(t)
  const err = await node.peer.call('session.items', { session_id: 'cloud.sesn-missing' }).then(() => undefined, (e) => e)
  assert.equal(err?.code, 'not_found')
  assert.equal(rt.sessions.has('cloud.sesn-missing'), false)
})

test('session.image loads an unloaded session and cleans up missing session stubs', async (t) => {
  const { ma, node, rt } = await fixture(t, { ma: { list: false } })
  const s = ma.create({ title: 'Screenshot' })
  ma.emit(s.id, {
    type: 'user.message',
    content: [
      { type: 'image', source: { type: 'base64', media_type: 'image/png', data: 'aGVsbG8=' } },
      { type: 'text', text: 'check this' },
    ],
  })
  const sid = `cloud.${s.id}`
  assert.equal(rt.sessions.has(sid), false)
  const img = await node.peer.call('session.image', { session_id: sid, item_id: '1#0' })
  assert.deepEqual(img, { mime: 'image/png', data: 'aGVsbG8=' })

  const missing = await node.peer.call('session.image', { session_id: 'cloud.sesn-missing', item_id: '1#0' }).then(() => undefined, (e) => e)
  assert.equal(missing?.code, 'not_found')
  assert.equal(rt.sessions.has('cloud.sesn-missing'), false)
})

test('a wrong key is reported without the key, and nothing is listed', async (t) => {
  const ma = await startFakeMA({ key: 'right-key-123456' })
  t.after(() => ma.close())
  const node = await startFakeNode(t)
  const config = parseConfig({ profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY' }] })
  const logs = []
  const rt = createManagedAgentsRuntime({ config, statePath: join(await mkdtemp(join(tmpdir(), 'ma-')), 's.json'), env: { MA_KEY: 'wrong-key-abcdef' },
    log: (m) => logs.push(m), pollScale: 0.05, runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 } })
  ma.create()
  await rt.start()
  t.after(() => rt.stop())
  await node.ready
  await until('a warning', () => logs.some((l) => /401/.test(l)), 3000)
  assert.ok(logs.every((l) => !l.includes('wrong-key-abcdef') && !l.includes('right-key-123456')), logs.join('\n'))
  assert.deepEqual(node.last('runtime.sessions')?.sessions ?? [], [])
})

test('start reconciles warm-container idle sessions with bounded concurrency before first push and falls back to created_at', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  // Keep the recovered event timestamp inside the SDK's rolling recent window; the session metadata stays older,
  // so the test still proves the event's created_at wins without depending on the wall-clock date it runs.
  const createdAt = new Date(Date.now() - 60_000).toISOString()
  const createdIds = []
  for (let i = 0; i < 8; i++) {
    const s = ma.create({ title: `Warm ${i}` })
    ma.emit(s.id, { type: 'user.message', content: [{ type: 'text', text: `hi ${i}` }] })
    ma.emit(s.id, { type: 'agent.message', content: [{ type: 'text', text: `done ${i}` }] })
    const idle = ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
    if (i === 0) {
      delete idle.processed_at
      idle.created_at = createdAt
      s.updated_at = '2026-11-20T00:00:00.000Z'
    }
    // Ark keeps status: "running" while the container stays warm after end_turn.
    s.status = 'running'
    createdIds.push(s.id)
  }

  let inFlight = 0
  let maxInFlight = 0
  const trackedFetch = async (url, init) => {
    const isEvents = String(url).includes('/events')
    if (isEvents) {
      inFlight++
      maxInFlight = Math.max(maxInFlight, inFlight)
      await new Promise((r) => setTimeout(r, 25))
    }
    try {
      return await fetch(url, init)
    } finally {
      if (isEvents) inFlight--
    }
  }

  const node = await startFakeNode(t, { strict: true })
  const config = parseConfig({ profiles: [{ id: 'ark', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60 }] })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(await mkdtemp(join(tmpdir(), 'ma-warm-')), 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: trackedFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready
  const firstPush = await until('first sessions push', () => node.all('runtime.sessions')[0])
  assert.equal(firstPush.sessions.length, 8)
  for (const id of createdIds) {
    const row = firstPush.sessions.find((r) => r.session_id === `ark.${id}`)
    assert.ok(row, `missing ${id}`)
    assert.equal(row.status, 'done', `warm-container session ${id} should be done on first push`)
  }
  const firstRow = firstPush.sessions.find((r) => r.session_id === `ark.${createdIds[0]}`)
  assert.equal(firstRow.updated_at, createdAt)
  assert.ok(maxInFlight >= 2 && maxInFlight <= 4, `expected bounded /events concurrency <= 4, got ${maxInFlight}`)
})

test('file-backed runtime and name reach runtime.hello and reconnect on reload', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-ident-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeCfg = (runtime, name, launcher) => writeFile(configPath, JSON.stringify({
    runtime,
    name,
    profiles: [{ id: 'ark', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', start: { agent: 'agent-a', launcher }, poll_seconds: 10 }],
  }), { mode: 0o600 })
  await writeCfg('ma-alpha', 'Alpha Agents', 'ma-alpha-start')

  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    pollScale: 0.01,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready
  assert.equal(node.hello.runtime, 'ma-alpha')
  assert.equal(node.hello.name, 'Alpha Agents')
  assert.equal(node.hello.launcher, 'ma-alpha-start')
  assert.deepEqual(node.hello.launchers, [{ name: 'ma-alpha-start', display_name: 'ark', agent: 'ma-alpha', model: '' }])

  const hellosBefore = node.hellos
  await writeCfg('ma-beta', 'Beta Agents', 'ma-beta-start')
  await until('reconnect under new identity', () => node.hellos > hellosBefore && node.hello?.runtime === 'ma-beta', 3000)
  assert.equal(node.hello.name, 'Beta Agents')
  assert.equal(node.hello.launcher, 'ma-beta-start')
  assert.deepEqual(node.hello.launchers, [{ name: 'ma-beta-start', display_name: 'ark', agent: 'ma-beta', model: '' }])

  // A second companion with its own file-backed runtime and name connects alongside without colliding.
  const configPath2 = join(dir, 'managed-agents-2.json')
  await writeFile(configPath2, JSON.stringify({
    runtime: 'ma-second',
    name: 'Second Agents',
    profiles: [{ id: 'ark2', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 10 }],
  }), { mode: 0o600 })
  const rt2 = createManagedAgentsRuntime({
    configPath: configPath2,
    statePath: join(dir, 'state-2.json'),
    env: { MA_KEY: ma.key },
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt2.start()
  t.after(() => rt2.stop())
  await until('second companion connects with distinct identity', () => node.hello?.runtime === 'ma-second', 3000)
  assert.equal(node.hello.name, 'Second Agents')
  assert.equal(node.peers.size, 2)
})

test('interrupt does not settle while waiting on requires_action or when sync fails on an unloaded session', async (t) => {
  // Case 1: waiting on requires_action, server delays ending turn until released
  let endTurn
  const { ma, node, rt, rows } = await fixture(t, { ma: {
    onInterrupt: async (s, ev, api) => {
      await new Promise((r) => { endTurn = r })
      api.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'end_turn' } })
    },
  } })
  let resolveCard
  node.resolve = () => new Promise((r) => { resolveCard = r })
  const s = ma.create()
  const call = ma.emit(s.id, { type: 'agent.tool_use', name: 'bash', input: { command: 'rm -rf tmp' }, evaluated_permission: 'ask' })
  ma.emit(s.id, { type: 'session.status_idle', stop_reason: { type: 'requires_action', event_ids: [call.id] } })
  await rt.refresh()
  const sid = `cloud.${s.id}`
  await until('blocked', () => rows().find((r) => r.session_id === sid)?.status === 'blocked', 3000)
  await until('card open', () => resolveCard, 3000)

  // Interrupt while paused on requires_action: card withdraws once log records user.interrupt,
  // but interrupt must NOT settle until end_turn arrives.
  const interruptPromise = node.peer.call('session.interrupt', { session_id: sid })
  await until('interrupt reached server', () => endTurn, 3000)
  await until('card withdrawn by reconcileAsks', () => node.events.some((e) => e.event === 'interaction.cancel'), 3000)
  let settledEarly = false
  interruptPromise.then(() => { settledEarly = true })
  await new Promise((r) => setTimeout(r, 80))
  assert.equal(settledEarly, false, 'interrupt must not report settled while logStatus is still waiting')
  endTurn()
  const settledRes = await interruptPromise
  assert.deepEqual(settledRes, { ok: true, settled: true })
  resolveCard({ dismiss: true })

  // Case 2: waiting session where server never ends the turn -> returns { ok: true } without settled
  const { ma: ma2, node: node2, rt: rt2, rows: rows2 } = await fixture(t, { ma: {
    onInterrupt: async () => {},
  } })
  const s2 = ma2.create()
  const call2 = ma2.emit(s2.id, { type: 'agent.tool_use', name: 'bash', input: { command: 'ls' }, evaluated_permission: 'ask' })
  ma2.emit(s2.id, { type: 'session.status_idle', stop_reason: { type: 'requires_action', event_ids: [call2.id] } })
  await rt2.refresh()
  const sid2 = `cloud.${s2.id}`
  await until('blocked 2', () => rows2().find((r) => r.session_id === sid2)?.status === 'blocked', 3000)
  const unsettledWaiting = await node2.peer.call('session.interrupt', { session_id: sid2 })
  assert.deepEqual(unsettledWaiting, { ok: true })

  // Case 3: unloaded session whose GET /events fails -> must not settle on unknown
  const ma3 = await startFakeMA({ onInterrupt: async () => {} })
  t.after(() => ma3.close())
  const s3 = ma3.create()
  const node3 = await startFakeNode(t, { strict: true })
  const config3 = parseConfig({ profiles: [{ id: 'cloud', mode: 'self', base_url: ma3.url, api_key: 'env:MA_KEY', list: { enabled: false }, poll_seconds: 60 }] })
  const failingEventsFetch = async (url, init) => {
    if ((init?.method ?? 'GET') === 'GET' && String(url).includes('/events')) {
      return new Response(JSON.stringify({ error: { message: 'boom' } }), { status: 500, headers: { 'Content-Type': 'application/json' } })
    }
    return fetch(url, init)
  }
  const rt3 = createManagedAgentsRuntime({
    config: config3,
    statePath: join(await mkdtemp(join(tmpdir(), 'ma-unk-')), 'state.json'),
    env: { MA_KEY: ma3.key },
    fetch: failingEventsFetch,
    pollScale: 0.02,
    runtimeOptions: { socketPath: node3.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt3.start()
  t.after(() => rt3.stop())
  await node3.ready
  const unsettledUnknown = await node3.peer.call('session.interrupt', { session_id: `cloud.${s3.id}` })
  assert.deepEqual(unsettledUnknown, { ok: true })
})

test('each profile polls at its own poll_seconds without 3s clamp and re-arms on config reload', async (t) => {
  const fastMa = await startFakeMA()
  const slowMa = await startFakeMA()
  t.after(() => fastMa.close())
  t.after(() => slowMa.close())
  const fastS = fastMa.create({ title: 'Fast' })
  fastMa.emit(fastS.id, { type: 'session.status_running' })
  const slowS = slowMa.create({ title: 'Slow' })
  slowMa.emit(slowS.id, { type: 'session.status_running' })

  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-poll-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeCfg = (slowSeconds) => writeFile(configPath, JSON.stringify({
    profiles: [
      { id: 'fast', mode: 'self', base_url: fastMa.url, api_key: 'env:FAST_KEY', poll_seconds: 1 },
      { id: 'slow', mode: 'self', base_url: slowMa.url, api_key: 'env:SLOW_KEY', poll_seconds: slowSeconds },
    ],
  }), { mode: 0o600 })
  await writeCfg(20)

  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { FAST_KEY: fastMa.key, SLOW_KEY: slowMa.key },
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const eventsCount = (ma) => ma.requests.filter((r) => r.method === 'GET' && r.path.endsWith('/events')).length
  const fastStart = eventsCount(fastMa)
  const slowStart = eventsCount(slowMa)

  // Wait 350ms: fast (50ms) polls several times; slow (20s * 0.05 = 1000ms) must NOT be clamped to 3s (150ms) or fast's rate.
  await new Promise((r) => setTimeout(r, 350))
  const fastDelta = eventsCount(fastMa) - fastStart
  const slowDelta = eventsCount(slowMa) - slowStart
  assert.ok(fastDelta >= 3, `expected fast profile to poll >= 3 times, got ${fastDelta}`)
  assert.equal(slowDelta, 0, `expected slow profile (20s) not to poll in 350ms, got ${slowDelta}`)

  // Reload config changing slow profile to 1s (50ms) and verify timer re-arms.
  const slowBeforeReload = eventsCount(slowMa)
  await writeCfg(1)
  await until('slow profile polls after reload', () => eventsCount(slowMa) - slowBeforeReload >= 2, 2000)
})

test('inline config without statePath falls back to default state path under PERSONA_HOME and keeps reload a no-op', async (t) => {
  const ma = await startFakeMA({ list: false })
  t.after(() => ma.close())
  const node = await startFakeNode(t, { strict: true })
  const personaHome = await mkdtemp(join(tmpdir(), 'ma-default-state-'))
  // Put a different config at $PERSONA_HOME/managed-agents.json to prove reload stays a no-op for inline o.config.
  await writeFile(join(personaHome, 'managed-agents.json'), JSON.stringify({
    runtime: 'from-file-ignored',
    profiles: [],
  }), { mode: 0o600 })

  const config = parseConfig({
    profiles: [{
      id: 'cloud',
      mode: 'self',
      base_url: ma.url,
      api_key: 'env:MA_KEY',
      start: { agent: 'agent-a', environment_id: 'env-1' },
      poll_seconds: 1,
    }],
  })
  assert.deepEqual(config.problems, [])

  // Constructing with inline config and no statePath (or env) must not throw TypeError from dirname(undefined).
  assert.doesNotThrow(() => createManagedAgentsRuntime({ config }))

  const rt = createManagedAgentsRuntime({
    config,
    env: { PERSONA_HOME: personaHome, MA_KEY: ma.key },
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  await rt.reload()
  assert.equal(node.hello.runtime, 'managed-agents')
  assert.equal(rt.profiles.has('cloud'), true)

  const { session } = await node.peer.call('session.start', { launcher: 'ma-cloud', cwd: '/tmp', prompt: 'hello', client_msg_id: 'default-state' })
  const stateFile = join(personaHome, 'managed-agents-state.json')
  const saved = await until('default state file persisted', async () => {
    try {
      return JSON.parse(await readFile(stateFile, 'utf8'))
    } catch {
      return undefined
    }
  }, 3000)
  assert.deepEqual(saved, { started: [{ profile: 'cloud', id: session.session_id.slice('cloud.'.length) }] })
})

test('malformed session ids and 404 send or interrupt calls return not_found without leaking stubs', async (t) => {
  const { ma, node, rt } = await fixture(t, { ma: { list: false } })
  const reqBefore = ma.requests.length
  for (const bad of [undefined, 123, 'cloud.', 'cloud.a/b']) {
    const err = await node.peer.call('session.items', { session_id: bad }).then(() => undefined, (e) => e)
    assert.equal(err?.code, 'not_found', `expected not_found for ${String(bad)}, got ${err?.code}: ${err?.message}`)
  }
  assert.equal(ma.requests.length, reqBefore, 'malformed session ids must not hit the server')
  assert.equal(rt.sessions.size, 0)

  const sendErr = await node.peer.call('session.send', { session_id: 'cloud.sesn-missing', text: 'hello', client_msg_id: 'm-missing' }).then(() => undefined, (e) => e)
  assert.equal(sendErr?.code, 'not_found')
  assert.equal(rt.sessions.has('cloud.sesn-missing'), false)

  const intErr = await node.peer.call('session.interrupt', { session_id: 'cloud.sesn-missing-2' }).then(() => undefined, (e) => e)
  assert.equal(intErr?.code, 'not_found')
  assert.equal(rt.sessions.has('cloud.sesn-missing-2'), false)
})

test('concurrent session.start calls persist all started sessions without .tmp rename races', async (t) => {
  const ma = await startFakeMA({ list: false })
  t.after(() => ma.close())
  const node = await startFakeNode(t, { strict: true })
  const config = parseConfig({
    profiles: [{
      id: 'cloud',
      mode: 'self',
      base_url: ma.url,
      api_key: 'env:MA_KEY',
      start: { agent: 'agent-a', environment_id: 'env-1' },
      poll_seconds: 60,
    }],
  })
  const dir = await mkdtemp(join(tmpdir(), 'ma-concurrent-state-'))
  const stateFile = join(dir, 'state.json')
  const logs = []
  const rt = createManagedAgentsRuntime({
    config,
    statePath: stateFile,
    env: { MA_KEY: ma.key },
    log: (m) => logs.push(m),
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const started = await Promise.all(
    Array.from({ length: 6 }, (_, i) =>
      node.peer.call('session.start', { launcher: 'ma-cloud', cwd: '/tmp', prompt: `job ${i}`, client_msg_id: `conc-${i}` }),
    ),
  )
  const expectedIds = started.map((r) => r.session.session_id.slice('cloud.'.length)).sort()
  const saved = await until('all 6 started sessions persisted', async () => {
    try {
      const parsed = JSON.parse(await readFile(stateFile, 'utf8'))
      return parsed.started?.length === 6 ? parsed : undefined
    } catch {
      return undefined
    }
  }, 3000)
  assert.deepEqual(saved.started.map((x) => x.id).sort(), expectedIds)
  assert.deepEqual(logs.filter((l) => l.startsWith('state:')), [])
  assert.deepEqual(await readdir(dir), ['state.json'])
})

test('watching a 404 session aborts its SSE stream instead of leaking an orphaned stream', async (t) => {
  const ma = await startFakeMA({ list: false })
  t.after(() => ma.close())
  const node = await startFakeNode(t, { strict: true })
  let streamSignal
  const customFetch = async (url, init) => {
    if (String(url).includes('/events/stream')) {
      streamSignal = init?.signal
      return new Response(new ReadableStream({
        start(controller) {
          init?.signal?.addEventListener('abort', () => {
            try { controller.close() } catch {}
          }, { once: true })
        },
      }), { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    return fetch(url, init)
  }
  const config = parseConfig({ profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60 }] })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(await mkdtemp(join(tmpdir(), 'ma-404-stream-')), 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  await node.peer.call('session.watch', { session_id: 'cloud.sesn-ghost', since_seq: 0 })
  await until('stream opened and 404 dropped session', () => streamSignal && !rt.sessions.has('cloud.sesn-ghost'), 3000)
  assert.equal(streamSignal.aborted, true, '404 cleanup must abort the session SSE stream')
})

test('unwatching or stopping cancels stream reconnect backoff immediately without leaking timers', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Stream backoff' })
  const node = await startFakeNode(t, { strict: true })

  const activeBackoffs = new Set()
  const realSetTimeout = globalThis.setTimeout
  const realClearTimeout = globalThis.clearTimeout
  let backoffsCreated = 0
  let trackBackoffs = false
  globalThis.setTimeout = (fn, ms, ...args) => {
    const handle = realSetTimeout(() => {
      activeBackoffs.delete(handle)
      fn(...args)
    }, ms)
    if (trackBackoffs && (ms === 1000 || ms === 2000)) {
      backoffsCreated++
      activeBackoffs.add(handle)
    }
    return handle
  }
  globalThis.clearTimeout = (handle) => {
    activeBackoffs.delete(handle)
    return realClearTimeout(handle)
  }
  t.after(() => {
    globalThis.setTimeout = realSetTimeout
    globalThis.clearTimeout = realClearTimeout
  })

  let failStream = true
  let openStreamSignal
  const customFetch = async (url, init) => {
    if (String(url).includes('/events/stream')) {
      if (failStream) return new Response('unavailable', { status: 500 })
      openStreamSignal = init?.signal
      return new Response(new ReadableStream({
        start(controller) {
          init?.signal?.addEventListener('abort', () => {
            try { controller.close() } catch {}
          }, { once: true })
        },
      }), { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    return fetch(url, init)
  }
  const config = parseConfig({ profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60 }] })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(await mkdtemp(join(tmpdir(), 'ma-backoff-')), 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready
  trackBackoffs = true

  const sid = `cloud.${s.id}`
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('backoff timer armed', () => activeBackoffs.size > 0, 3000)
  await node.peer.call('session.unwatch', { session_id: sid })
  assert.equal(activeBackoffs.size, 0, 'unwatching must clear active reconnect backoff timers')

  failStream = false
  const createdBeforeStop = backoffsCreated
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('live stream opened', () => Boolean(openStreamSignal), 3000)
  await rt.stop()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(backoffsCreated, createdBeforeStop, 'stopping an open stream must not schedule a fresh reconnect backoff')
  assert.equal(activeBackoffs.size, 0)
})

test('an in-flight sync that settles after profile removal does not append items for the dropped session', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Dropping' })
  ma.emit(s.id, { type: 'session.status_running' })
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-drop-race-'))
  const configPath = join(dir, 'managed-agents.json')
  await writeFile(configPath, JSON.stringify({
    profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60, stream: false }],
  }), { mode: 0o600 })

  let gateNextEvents = false
  let releaseEvents
  let eventsInFlight = false
  const customFetch = async (url, init) => {
    if (gateNextEvents && (init?.method ?? 'GET') === 'GET' && String(url).includes('/events?')) {
      gateNextEvents = false
      eventsInFlight = true
      await new Promise((resolve) => { releaseEvents = resolve })
    }
    return fetch(url, init)
  }

  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 0 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const sid = `cloud.${s.id}`
  await until('initial session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 3000)
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  const dropped = rt.sessions.get(sid)
  await dropped.chain
  assert.equal(dropped.items.length, 0)
  const itemsBeforeDrop = node.all('session.items').filter((b) => b.session_id === sid).length
  ma.emit(s.id, { type: 'agent.message', content: [{ type: 'text', text: 'late after drop' }] })
  gateNextEvents = true
  const pollPromise = rt.poll()
  await until('poll GET /events in flight', () => eventsInFlight, 3000)

  await writeFile(configPath, JSON.stringify({ profiles: [] }), { mode: 0o600 })
  await rt.reload()
  assert.equal(rt.sessions.has(sid), false)

  releaseEvents()
  await pollPromise
  await node.peer.call('session.items', { session_id: sid }).catch(() => {})
  assert.equal(dropped.items.length, 0, 'dropped session must not ingest stale sync events after reload')
  const itemsAfterDrop = node.all('session.items').filter((b) => b.session_id === sid).length
  assert.equal(itemsAfterDrop, itemsBeforeDrop, 'dropped session must not push stale session.items after reload')
})

test('config reload reconciles watched SSE streams across header updates and stream toggles', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Reload streams' })
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-reload-stream-'))
  const configPath = join(dir, 'managed-agents.json')

  const writeProfile = (extra) => writeFile(configPath, JSON.stringify({
    profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60, ...extra }],
  }), { mode: 0o600 })

  const streams = []
  const customFetch = async (url, init) => {
    if (String(url).includes('/events/stream')) {
      const entry = { url: String(url), headers: init?.headers ?? {}, signal: init?.signal }
      streams.push(entry)
      return new Response(new ReadableStream({
        start(controller) {
          init?.signal?.addEventListener('abort', () => {
            try { controller.close() } catch {}
          }, { once: true })
        },
      }), { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    return fetch(url, init)
  }

  await writeProfile({ headers: { 'X-Rev': 'v1' }, stream: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const sid = `cloud.${s.id}`
  await until('session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 3000)
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('initial SSE stream opened', () => streams.length === 1, 3000)
  assert.equal(streams[0].headers['X-Rev'], 'v1')
  assert.equal(streams[0].signal.aborted, false)

  // Updating profile headers must abort the old stream and reconnect with the new headers.
  await writeProfile({ headers: { 'X-Rev': 'v2' }, stream: true })
  await rt.reload()
  assert.equal(streams[0].signal.aborted, true, 'config reload must abort the stale SSE stream')
  await until('reconnected SSE stream opened with v2 headers', () => streams.length === 2, 3000)
  assert.equal(streams[1].headers['X-Rev'], 'v2')
  assert.equal(streams[1].signal.aborted, false)

  // Disabling stream in config must abort the active SSE stream without opening a replacement.
  await writeProfile({ headers: { 'X-Rev': 'v2' }, stream: false })
  await rt.reload()
  assert.equal(streams[1].signal.aborted, true, 'disabling stream must abort the active SSE stream')
  for (let i = 0; i < 5; i++) await Promise.resolve()
  assert.equal(streams.length, 2, 'disabling stream must not open another SSE stream')

  // Re-enabling stream in config must immediately open an SSE stream for already-watched sessions.
  await writeProfile({ headers: { 'X-Rev': 'v3' }, stream: true })
  await rt.reload()
  await until('re-enabled SSE stream opened with v3 headers', () => streams.length === 3, 3000)
  assert.equal(streams[2].headers['X-Rev'], 'v3')
  assert.equal(streams[2].signal.aborted, false)
})

test('stop aborts interrupt settle-poll wait immediately without leaking its timer', async (t) => {
  const ma = await startFakeMA({ autoIdleOnInterrupt: false })
  t.after(() => ma.close())
  const s = ma.create({ title: 'Interrupt stop' })
  ma.emit(s.id, { type: 'session.status_running' })
  const node = await startFakeNode(t, { strict: true })

  const waitTimers = []
  const origSetTimeout = globalThis.setTimeout
  const origClearTimeout = globalThis.clearTimeout
  const WAIT_MS = 2500 // 500 * pollScale(5)
  t.mock.method(globalThis, 'setTimeout', (fn, ms, ...args) => {
    const handle = origSetTimeout(fn, ms, ...args)
    if (ms === WAIT_MS) waitTimers.push({ handle, cleared: false })
    return handle
  })
  t.mock.method(globalThis, 'clearTimeout', (handle) => {
    const entry = waitTimers.find((e) => e.handle === handle)
    if (entry) entry.cleared = true
    return origClearTimeout(handle)
  })

  const config = parseConfig({ profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60, stream: false }] })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(await mkdtemp(join(tmpdir(), 'ma-intr-stop-')), 'state.json'),
    env: { MA_KEY: ma.key },
    pollScale: 5,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const sid = `cloud.${s.id}`
  const intr = node.peer.call('session.interrupt', { session_id: sid }).catch(() => {})
  await until('interrupt settle wait timer armed', () => waitTimers.length === 1, 3000)
  await rt.stop()
  await intr
  assert.equal(waitTimers[0].cleared, true, 'stop() must abort and clear interrupt settle-poll timer immediately')
})

// --- sessions.history -------------------------------------------------------------

const HISTORY_SINCE = '2019-01-01T00:00:00.000Z'
const HISTORY_UNTIL = '2030-01-01T00:00:00.000Z'

async function historyCall(node, params) {
  return node.peer.call('sessions.history', { since: HISTORY_SINCE, until: HISTORY_UNTIL, limit: 200, ...params })
}

// Pins a fake session's persisted timestamps so history assertions never depend on the wall clock.
function pinSession(ma, s, updatedAt, createdAt = updatedAt) {
  s.updated_at = updatedAt
  s.created_at = createdAt
  return s
}

test('sessions.history declares caps.history and returns the full catalog with real timestamps', async (t) => {
  const { ma, node } = await fixture(t)
  assert.equal(node.hello.caps.history, true, 'the driver.listHistory method must declare caps.history')

  const recent = ma.create({ title: 'Recent report' })
  const oldA = pinSession(ma, ma.create({ title: 'Old plan' }), '2020-01-15T08:30:00.000Z', '2020-01-15T08:00:00.000Z')
  const oldB = pinSession(ma, ma.create({ title: 'Older notes' }), '2021-06-02T10:15:00.000Z', '2021-06-02T09:00:00.000Z')

  const res = await historyCall(node)
  assert.equal(res.complete, true)
  const ids = res.rows.map((r) => r.session_id).sort()
  assert.deepEqual(ids, [`cloud.${oldA.id}`, `cloud.${oldB.id}`, `cloud.${recent.id}`].sort())

  const byId = new Map(res.rows.map((r) => [r.session_id, r]))
  const rowA = byId.get(`cloud.${oldA.id}`)
  assert.equal(rowA.updated_at, '2020-01-15T08:30:00.000Z', 'history must keep the persisted update time, not replay now()')
  assert.equal(rowA.active_at, '2020-01-15T08:30:00.000Z')
  assert.equal(rowA.started_at, '2020-01-15T08:00:00.000Z')
  assert.ok(Date.parse(rowA.active_at) < Date.now() - 30 * 24 * 3600 * 1000)
  // Newest first by the persisted time.
  assert.deepEqual(res.rows.map((r) => r.session_id), [`cloud.${recent.id}`, `cloud.${oldB.id}`, `cloud.${oldA.id}`])
})

test('sessions.history honors the since window and pages with the SDK cursor', async (t) => {
  const { ma, node } = await fixture(t)
  const stamps = ['2026-01-10T12:00:00.000Z', '2026-02-10T12:00:00.000Z', '2026-03-10T12:00:00.000Z',
    '2026-04-10T12:00:00.000Z', '2026-05-10T12:00:00.000Z']
  const sessions = stamps.map((stamp, i) => pinSession(ma, ma.create({ title: `Month ${i + 1}` }), stamp))
  const expectedIds = sessions.map((s) => `cloud.${s.id}`)

  // A window starting in June excludes the pinned January-May catalog rows deterministically.
  const windowed = await historyCall(node, { since: '2026-06-01T00:00:00.000Z' })
  assert.equal(windowed.rows.length, 0, 'fixed older catalog rows must fall outside the June window')

  // Cursor paging at two rows per page walks the whole catalog exactly once, newest first.
  const first = await historyCall(node, { limit: 2 })
  assert.equal(first.rows.length, 2)
  assert.ok(first.next_cursor, 'a full page must carry a cursor')
  assert.deepEqual(first.rows.map((r) => r.session_id), [expectedIds[4], expectedIds[3]])

  const second = await historyCall(node, { limit: 2, cursor: first.next_cursor })
  assert.equal(second.rows.length, 2)
  assert.deepEqual(second.rows.map((r) => r.session_id), [expectedIds[2], expectedIds[1]])
  assert.ok(second.next_cursor)

  const third = await historyCall(node, { limit: 2, cursor: second.next_cursor })
  assert.equal(third.rows.length, 1)
  assert.deepEqual(third.rows.map((r) => r.session_id), [expectedIds[0]])
  assert.equal(third.next_cursor, '', 'the last page has no cursor')

  const seen = [...first.rows, ...second.rows, ...third.rows].map((r) => r.session_id).sort()
  assert.deepEqual(seen, [...expectedIds].sort())
})

test('sessions.history walks a paged upstream list and reports complete', async (t) => {
  const { ma, node } = await fixture(t, { ma: { listPageSize: 2 } })
  const stamps = ['2026-01-10T12:00:00.000Z', '2026-02-10T12:00:00.000Z', '2026-03-10T12:00:00.000Z',
    '2026-04-10T12:00:00.000Z', '2026-05-10T12:00:00.000Z']
  const sessions = stamps.map((stamp, i) => pinSession(ma, ma.create({ title: `Paged ${i + 1}` }), stamp))

  const res = await historyCall(node, { limit: 200 })
  assert.equal(res.complete, true, 'following next_page through the catalog is a complete enumeration')
  assert.equal(res.rows.length, 5)
  const listGets = ma.requests.filter((r) => r.method === 'GET' && r.path === '/api/v3/sessions')
  assert.ok(listGets.length >= 3, `expected paged list requests, got ${listGets.length}`)
  assert.ok(listGets.some((r) => r.query.page === '1'), 'the second list page must carry page=1')
  assert.ok(listGets.some((r) => r.query.page === '2'), 'the third list page must carry page=2')
  assert.deepEqual(res.rows.map((r) => r.session_id).sort(), sessions.map((s) => `cloud.${s.id}`).sort())
})

test('sessions.history falls back to the cached catalog and reports incomplete when the list route is absent', async (t) => {
  const { ma, node, rt } = await fixture(t, { ma: { list: false } })
  const s = ma.create({ title: 'Known only via cache' })
  const oldAt = '2021-03-04T05:06:07.000Z'
  rt.profiles.get('cloud').rows.set(s.id, {
    id: s.id, title: 'Known only via cache', status: 'terminated', agentId: 'agent-a', agentName: 'Helper',
    model: '', updatedAt: oldAt, createdAt: '2021-03-04T05:00:00.000Z', archived: false,
  })

  const res = await historyCall(node)
  assert.equal(res.complete, false, 'an absent list route cannot prove the whole history was enumerated')
  const row = res.rows.find((r) => r.session_id === `cloud.${s.id}`)
  assert.ok(row, 'the maintained catalog row must still be served')
  assert.equal(row.active_at, oldAt, 'fallback rows keep their persisted timestamp')
  assert.equal(rt.profiles.get('cloud').listUnsupported, true, 'the 404 list route is remembered')
  assert.ok(ma.requests.some((r) => r.method === 'GET' && r.path === '/api/v3/sessions'))
})

test('sessions.history keeps archived rows flagged and applies the configured agent allowlist', async (t) => {
  const { ma, node } = await fixture(t, { profile: { agents: ['agent-a'] } })
  const kept = pinSession(ma, ma.create({ title: 'Current agent', agent: 'agent-a' }), '2026-05-01T10:00:00.000Z')
  const archived = pinSession(ma, ma.create({ title: 'Archived agent', agent: 'agent-a' }), '2026-04-01T10:00:00.000Z')
  archived.archived_at = '2026-04-02T00:00:00.000Z'
  const other = pinSession(ma, ma.create({ title: 'Other agent', agent: 'agent-b' }), '2026-03-01T10:00:00.000Z')

  const res = await historyCall(node)
  const ids = res.rows.map((r) => r.session_id)
  assert.ok(ids.includes(`cloud.${kept.id}`))
  assert.ok(ids.includes(`cloud.${archived.id}`), 'archived sessions stay in history (the live list hides them)')
  assert.ok(!ids.includes(`cloud.${other.id}`), 'the configured agent allowlist still scopes history rows')
  const archivedRow = res.rows.find((r) => r.session_id === `cloud.${archived.id}`)
  assert.equal(archivedRow.archived, true)
  assert.equal(archivedRow.active_at, '2026-04-01T10:00:00.000Z')
})

test('sessions.history invalidates cache on session.start and config reload', async (t) => {
  const ma1 = await startFakeMA()
  const ma2 = await startFakeMA()
  t.after(() => ma1.close())
  t.after(() => ma2.close())
  const s1 = pinSession(ma1, ma1.create({ title: 'First server' }), '2026-05-01T10:00:00.000Z')
  const s2 = pinSession(ma2, ma2.create({ title: 'Second server' }), '2026-05-02T10:00:00.000Z')

  const dir = await mkdtemp(join(tmpdir(), 'ma-hist-reload-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeProfile = (url, key) => writeFile(configPath, JSON.stringify({
    profiles: [{
      id: 'cloud',
      mode: 'self',
      base_url: url,
      api_key: `env:${key}`,
      start: { agent: 'agent-a', environment_id: 'env-1', label: 'Helper' },
      poll_seconds: 60,
      stream: false,
    }],
  }), { mode: 0o600 })
  await writeProfile(ma1.url, 'MA1_KEY')

  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA1_KEY: ma1.key, MA2_KEY: ma2.key },
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  // Warm historyCatalogs on ma1.
  const first = await historyCall(node)
  assert.deepEqual(first.rows.map((r) => r.session_id), [`cloud.${s1.id}`])

  // Starting a new session must immediately appear in sessions.history without waiting for cache TTL.
  const { session: created } = await node.peer.call('session.start', { launcher: 'ma-cloud', cwd: '/tmp', prompt: 'hello', client_msg_id: 'hist-start-1' })
  const afterStart = await historyCall(node)
  assert.ok(afterStart.rows.some((r) => r.session_id === created.session_id), 'newly started session must invalidate historyCatalogs')

  // Reloading profile config to ma2 must immediately serve ma2's catalog instead of ma1's cached entries.
  await writeProfile(ma2.url, 'MA2_KEY')
  await rt.reload()
  const afterReload = await historyCall(node)
  assert.deepEqual(afterReload.rows.map((r) => r.session_id), [`cloud.${s2.id}`])
})

test('sessions.history deduplicates extra sessions, reports incomplete on getSession failure, and uses newer loaded event timestamps', async (t) => {
  const ma = await startFakeMA({ list: true })
  t.after(() => ma.close())
  const listed = pinSession(ma, ma.create({ title: 'Stale summary session' }), '2025-01-01T00:00:00.000Z')
  ma.emit(listed.id, { type: 'agent.message', processed_at: '2026-06-15T12:00:00.000Z', content: [{ type: 'text', text: 'recent reply' }] })
  listed.updated_at = '2025-01-01T00:00:00.000Z'

  const extraOnly = pinSession(ma, ma.create({ title: 'Extra only session' }), '2026-05-10T00:00:00.000Z')
  let failExtraGet = false
  let extraGetCalls = 0
  const customFetch = async (url, init) => {
    const u = String(url)
    if (u.endsWith('/api/v3/sessions') || u.includes('/api/v3/sessions?')) {
      const res = await fetch(url, init)
      const json = await res.json()
      // Omit extraOnly from list output so it is fetched via extraIds.
      json.data = (json.data ?? []).filter((m) => m.id !== extraOnly.id)
      return new Response(JSON.stringify(json), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }
    if (u.endsWith(`/api/v3/sessions/${extraOnly.id}`)) extraGetCalls++
    if (failExtraGet && u.endsWith('/api/v3/sessions/sesn-failing')) {
      return new Response(JSON.stringify({ error: { code: 'InternalError', message: 'boom' } }), { status: 500, headers: { 'Content-Type': 'application/json' } })
    }
    return fetch(url, init)
  }

  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-hist-dedupe-'))
  const statePath = join(dir, 'state.json')
  // Seed started with extraOnly so extraOnly appears in both profile.sessions and started.
  await writeFile(statePath, JSON.stringify({ started: [{ profile: 'cloud', id: extraOnly.id }] }))
  const config = parseConfig({
    profiles: [{
      id: 'cloud',
      mode: 'self',
      base_url: ma.url,
      api_key: 'env:MA_KEY',
      sessions: [extraOnly.id, extraOnly.id, 'sesn-failing'],
      poll_seconds: 60,
      stream: false,
    }],
  })
  const rt = createManagedAgentsRuntime({
    config,
    statePath,
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  // Load events for `listed` so s.events holds the newer 2026-06-15 event while meta.updatedAt stays stale at 2025-01-01.
  await node.peer.call('session.items', { session_id: `cloud.${listed.id}` })

  extraGetCalls = 0
  failExtraGet = true
  const res = await historyCall(node)
  assert.equal(res.complete, false, 'non-404 getSession failure for an extra session must report complete:false')
  const extraRows = res.rows.filter((r) => r.session_id === `cloud.${extraOnly.id}`)
  assert.equal(extraRows.length, 1, 'an extra session present in both profile.sessions and started must appear once')
  assert.equal(extraGetCalls, 1, 'duplicate extra session ids must be fetched only once')

  const juneWindow = await historyCall(node, { since: '2026-06-01T00:00:00.000Z' })
  const listedRow = juneWindow.rows.find((r) => r.session_id === `cloud.${listed.id}`)
  assert.ok(listedRow, 'loaded session with a newer event timestamp must not be dropped by stale meta.updatedAt')
  assert.equal(listedRow.active_at, '2026-06-15T12:00:00.000Z')
})

test('config reload drops cached rows, sessions, and streams when a profile base_url changes', async (t) => {
  const ma1 = await startFakeMA({ list: true })
  const ma2 = await startFakeMA({ list: true })
  t.after(() => ma1.close())
  t.after(() => ma2.close())

  // Both servers assign the same first session id (e.g. sesn-1) with distinct transcripts.
  const s1 = ma1.create({ title: 'Endpoint 1 session' })
  ma1.emit(s1.id, { type: 'agent.message', content: [{ type: 'text', text: 'Reply from endpoint 1' }] })
  const s2 = ma2.create({ title: 'Endpoint 2 session' })
  ma2.emit(s2.id, { type: 'agent.message', content: [{ type: 'text', text: 'Reply from endpoint 2' }] })
  assert.equal(s1.id, s2.id)

  let failMa2List = true
  const customFetch = async (url, init) => {
    const u = String(url)
    if (failMa2List && u.startsWith(ma2.url) && u.includes('/api/v3/sessions') && !u.includes('/events')) {
      return new Response(JSON.stringify({ error: { code: 'InternalError', message: 'ma2 list down' } }), {
        status: 500,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    return fetch(url, init)
  }

  const dir = await mkdtemp(join(tmpdir(), 'ma-endpoint-reload-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeProfile = (url, key) => writeFile(configPath, JSON.stringify({
    profiles: [{
      id: 'cloud',
      mode: 'self',
      base_url: url,
      api_key: `env:${key}`,
      poll_seconds: 60,
      stream: false,
    }],
  }), { mode: 0o600 })
  await writeProfile(ma1.url, 'MA1_KEY')

  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA1_KEY: ma1.key, MA2_KEY: ma2.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const key = `cloud.${s1.id}`
  const items1 = await node.peer.call('session.items', { session_id: key })
  assert.deepEqual(items1.items.map((i) => i.text), ['Reply from endpoint 1'])
  assert.equal(rt.profiles.get('cloud')?.rows.get(s1.id)?.title, 'Endpoint 1 session')

  // Switch the profile's base_url from ma1 to ma2 (same api_prefix /api/v3).
  await writeProfile(ma2.url, 'MA2_KEY')
  await rt.reload()
  await rt.refresh()

  // Old endpoint's rows must not survive into ma2 even when ma2's list call fails.
  assert.equal(rt.profiles.get('cloud')?.rows.size, 0, 'changing base_url must discard cached rows from the previous endpoint')
  assert.equal(rt.sessions.has(key), false, 'changing base_url must drop cached session state from the previous endpoint')

  // Reading the same session id now fetches ma2's transcript cleanly instead of serving ma1's cache.
  failMa2List = false
  await rt.refresh()
  const items2 = await node.peer.call('session.items', { session_id: key })
  assert.deepEqual(items2.items.map((i) => i.text), ['Reply from endpoint 2'])
})

test('session.start fails cleanly without crashing or polluting state if profile is removed or repointed mid-createSession', async (t) => {
  const ma1 = await startFakeMA({ list: false })
  const ma2 = await startFakeMA({ list: false })
  t.after(() => ma1.close())
  t.after(() => ma2.close())

  let createArrived
  let releaseCreate
  const resetCreateGate = () => {
    const arrived = new Promise((r) => { createArrived = r })
    const gate = new Promise((r) => { releaseCreate = r })
    return { arrived, gate }
  }
  let currentGate = resetCreateGate()

  const customFetch = async (url, init) => {
    const u = String(url)
    if (init?.method === 'POST' && u.endsWith('/api/v3/sessions')) {
      const { gate } = currentGate
      createArrived()
      await gate
    }
    return fetch(url, init)
  }

  const dir = await mkdtemp(join(tmpdir(), 'ma-start-reload-'))
  const configPath = join(dir, 'managed-agents.json')
  const statePath = join(dir, 'state.json')
  const writeProfiles = (profiles) => writeFile(configPath, JSON.stringify({ profiles }), { mode: 0o600 })
  const profileFor = (ma, keyName) => ({
    id: 'cloud',
    mode: 'self',
    base_url: ma.url,
    api_key: `env:${keyName}`,
    start: { agent: 'agent-a', environment_id: 'env-1', label: 'Helper' },
    poll_seconds: 60,
    stream: false,
  })
  await writeProfiles([profileFor(ma1, 'MA1_KEY')])

  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath,
    env: { MA1_KEY: ma1.key, MA2_KEY: ma2.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  // Case 1: profile repointed to ma2 while createSession() is in flight on ma1.
  const repointCall = node.peer.call('session.start', {
    launcher: 'ma-cloud', cwd: '/tmp', prompt: 'must not leak to ma2', client_msg_id: 'repoint-1',
  }).then(() => undefined, (err) => err)
  await currentGate.arrived
  await writeProfiles([profileFor(ma2, 'MA2_KEY')])
  await rt.reload()
  releaseCreate()

  const repointErr = await repointCall
  assert.equal(repointErr?.code, 'start_failed', `expected start_failed when endpoint changed mid-start, got ${repointErr?.code}: ${repointErr?.message}`)
  assert.equal(ma2.requests.filter((r) => r.method === 'POST' && r.path.endsWith('/events')).length, 0, 'prompt must never be sent to the repointed endpoint')
  assert.equal(rt.profiles.get('cloud')?.rows.size, 0, 'repointed profile must not record old endpoint rows')
  assert.equal(rt.sessions.size, 0, 'repointed profile must not create a session stub bound to the new client')

  // Case 2: profile removed completely while createSession() is in flight on ma2.
  currentGate = resetCreateGate()
  const removeCall = node.peer.call('session.start', {
    launcher: 'ma-cloud', cwd: '/tmp', prompt: 'profile removed', client_msg_id: 'remove-1',
  }).then(() => undefined, (err) => err)
  await currentGate.arrived
  await writeProfiles([])
  await rt.reload()
  releaseCreate()

  const removeErr = await removeCall
  assert.equal(removeErr?.code, 'start_failed', `expected start_failed instead of crash when profile is removed mid-start, got ${removeErr?.code}: ${removeErr?.message}`)
  assert.equal(rt.sessions.size, 0)
  const saved = await readFile(statePath, 'utf8').then((raw) => JSON.parse(raw), () => ({ started: [] }))
  assert.deepEqual(saved.started, [], 'failed starts after profile removal/repoint must not persist into state.json')
})

test('refreshList skips extra getSession requests when a profile is removed while listSessions is in flight', async (t) => {
  const ma = await startFakeMA({ list: true })
  t.after(() => ma.close())
  const extra = ma.create({ title: 'Extra session' })

  let listArrived
  let releaseList
  let gateActive = false
  const listGate = new Promise((r) => { releaseList = r })
  const arrived = new Promise((r) => { listArrived = r })
  let extraGets = 0

  const customFetch = async (url, init) => {
    const u = String(url)
    if (gateActive && (!init?.method || init.method === 'GET') && (u.endsWith('/api/v3/sessions') || u.includes('/api/v3/sessions?'))) {
      gateActive = false
      listArrived()
      await listGate
      return new Response(JSON.stringify({ data: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }
    if (u.endsWith(`/api/v3/sessions/${extra.id}`)) extraGets++
    return fetch(url, init)
  }

  const dir = await mkdtemp(join(tmpdir(), 'ma-refresh-reload-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeProfiles = (profiles) => writeFile(configPath, JSON.stringify({ profiles }), { mode: 0o600 })
  await writeProfiles([{
    id: 'cloud',
    mode: 'self',
    base_url: ma.url,
    api_key: 'env:MA_KEY',
    sessions: [extra.id],
    poll_seconds: 60,
    stream: false,
  }])

  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  extraGets = 0
  gateActive = true
  const refreshPromise = rt.refresh()
  await arrived
  await writeProfiles([])
  await rt.reload()
  releaseList()
  await refreshPromise

  assert.equal(extraGets, 0, 'refreshList must not continue fetching extra sessions for a profile removed during listSessions')
})

test('unwatching or reloading config clears buffered SSE deltas so restarted streams do not duplicate live text', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Delta reset stream' })
  ma.emit(s.id, { type: 'session.status_running' })
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-delta-reset-'))
  const configPath = join(dir, 'managed-agents.json')

  const writeCfg = ({ name = 'Managed Agents A', rev = 'v1', stream = true } = {}) => writeFile(configPath, JSON.stringify({
    name,
    profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', headers: { 'X-Rev': rev }, poll_seconds: 60, stream }],
  }), { mode: 0o600 })

  const streams = []
  const customFetch = async (url, init) => {
    if (String(url).includes('/events/stream')) {
      let pushFrame
      let closeStream
      const body = new ReadableStream({
        start(controller) {
          pushFrame = (obj) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(obj)}\n\n`))
          closeStream = () => { try { controller.close() } catch {} }
          init?.signal?.addEventListener('abort', closeStream, { once: true })
        },
      })
      streams.push({ signal: init?.signal, pushFrame, closeStream })
      return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    return fetch(url, init)
  }

  await writeCfg()
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const sid = `cloud.${s.id}`
  await until('session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 3000)
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('initial SSE stream opened', () => streams.length === 1, 3000)
  streams[0].pushFrame({ type: 'event_delta', event_id: 'ev-1', delta: { text: 'Hello ' } })
  const sess = rt.sessions.get(sid)
  await until('initial delta emitted', () => node.all('session.delta').some((d) => d.session_id === sid && d.text === 'Hello '), 3000)

  // Case 1: unwatch + re-watch must clear s.deltas so a fresh stream replaying ev-1 does not produce "Hello Hello world".
  await node.peer.call('session.unwatch', { session_id: sid })
  assert.equal(sess.deltas.size, 0, 'unwatching must clear buffered SSE deltas')

  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('second SSE stream opened', () => streams.length === 2, 3000)
  streams[1].pushFrame({ type: 'event_delta', event_id: 'ev-1', delta: { text: 'Hello world' } })
  await until('second stream delta emitted', () => node.all('session.delta').at(-1)?.text === 'Hello world', 3000)

  // Case 2: config reload restarting the SSE stream (header update) must also clear buffered deltas.
  await writeCfg({ rev: 'v2' })
  await rt.reload()
  assert.equal(sess.deltas.size, 0, 'restarting SSE stream on config reload must clear buffered deltas')
  await until('third SSE stream opened', () => streams.length === 3, 3000)
  streams[2].pushFrame({ type: 'event_delta', event_id: 'ev-1', delta: { text: 'Hello again' } })
  await until('third stream delta emitted', () => node.all('session.delta').at(-1)?.text === 'Hello again', 3000)

  // Case 3: identity reload (stopping/replacing rt) must leave buffered deltas cleared.
  await writeCfg({ name: 'Managed Agents B', rev: 'v2' })
  await rt.reload()
  assert.equal(sess.deltas.size, 0, 'identity reload must clear buffered streaming deltas')
})

test('thinking and empty deltas do not keep s.deltas non-empty or block streamEnd when reply lands', async (t) => {
  const ma = await startFakeMA()
  t.after(() => ma.close())
  const s = ma.create({ title: 'Thinking delta stream' })
  ma.emit(s.id, { type: 'session.status_running' })
  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-think-delta-'))

  const streams = []
  const customFetch = async (url, init) => {
    if (String(url).includes('/events/stream')) {
      let pushFrame
      let closeStream
      const body = new ReadableStream({
        start(controller) {
          pushFrame = (obj) => controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(obj)}\n\n`))
          closeStream = () => { try { controller.close() } catch {} }
          init?.signal?.addEventListener('abort', closeStream, { once: true })
        },
      })
      streams.push({ pushFrame, closeStream })
      return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    return fetch(url, init)
  }

  const config = parseConfig({ profiles: [{ id: 'cloud', mode: 'self', base_url: ma.url, api_key: 'env:MA_KEY', poll_seconds: 60, stream: true }] })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const sid = `cloud.${s.id}`
  await until('session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 3000)
  await node.peer.call('session.watch', { session_id: sid, since_seq: 0 })
  await until('SSE stream opened', () => streams.length === 1, 3000)

  // Thinking delta and empty delta must not pollute s.deltas.
  streams[0].pushFrame({ type: 'event_delta', event_id: 'think-1', event_type: 'agent.thinking', delta: { type: 'thinking', text: 'pondering' } })
  streams[0].pushFrame({ type: 'event_delta', event_id: 'msg-1', delta: { text: '' } })
  streams[0].pushFrame({ type: 'event_delta', event_id: 'msg-1', delta: { text: 'Answer' } })
  await until('reply delta emitted', () => node.all('session.delta').some((d) => d.session_id === sid && d.text === 'Answer'), 3000)

  const sess = rt.sessions.get(sid)
  assert.equal(sess.deltas.has('think-1'), false, 'thinking delta must not be stored in s.deltas')

  // Emit agent.message while session stays working (no status_idle): streamEnd ('') must fire immediately.
  ma.emit(s.id, { id: 'msg-1', type: 'agent.message', content: [{ type: 'text', text: 'Answer' }] })
  streams[0].pushFrame({ id: 'msg-1', type: 'agent.message' })
  await until('streamEnd emitted after reply landed', () => node.all('session.delta').some((d) => d.session_id === sid && d.text === ''), 3000)
  assert.equal(sess.deltas.size, 0)
})

test('listHistory drops stale profile rows and skips extra getSession calls when profile is removed mid-fetch', async (t) => {
  const ma = await startFakeMA({ list: true })
  t.after(() => ma.close())
  const listed = ma.create({ title: 'Listed session' })
  const extra = ma.create({ title: 'Extra session' })

  let listArrived
  let releaseList
  let gateActive = false
  const listGate = new Promise((r) => { releaseList = r })
  const arrived = new Promise((r) => { listArrived = r })
  let extraGets = 0

  const customFetch = async (url, init) => {
    const u = String(url)
    if (gateActive && (!init?.method || init.method === 'GET') && (u.endsWith('/api/v3/sessions') || u.includes('/api/v3/sessions?'))) {
      gateActive = false
      listArrived()
      await listGate
      return new Response(JSON.stringify({ data: [{ id: listed.id, title: 'Listed session', updated_at: new Date().toISOString() }], has_more: false }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    if (u.endsWith(`/api/v3/sessions/${extra.id}`)) extraGets++
    return fetch(url, init)
  }

  const dir = await mkdtemp(join(tmpdir(), 'ma-history-reload-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeProfiles = (profiles) => writeFile(configPath, JSON.stringify({ profiles }), { mode: 0o600 })
  await writeProfiles([{
    id: 'cloud',
    mode: 'self',
    base_url: ma.url,
    api_key: 'env:MA_KEY',
    sessions: [extra.id],
    poll_seconds: 60,
    stream: false,
  }])

  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  extraGets = 0
  gateActive = true
  const historyPromise = node.peer.call('sessions.history', { since: new Date(Date.now() - 86_400_000).toISOString() })
  await arrived
  await writeProfiles([])
  await rt.reload()
  releaseList()
  const res = await historyPromise

  assert.equal(extraGets, 0, 'listHistory must not fetch extra sessions for a removed profile')
  assert.deepEqual(res.rows, [], 'listHistory must not return rows from a profile removed mid-fetch')
})

test('interrupt exits settle-poll immediately when config reload drops the session', async (t) => {
  const ma = await startFakeMA({
    // Keep session running on interrupt so the settle loop would otherwise spin for 10s * pollScale.
    onInterrupt: () => {},
  })
  t.after(() => ma.close())
  const s = ma.create({ title: 'Dropped during interrupt' })
  ma.emit(s.id, { type: 'session.status_running' })

  const dir = await mkdtemp(join(tmpdir(), 'ma-interrupt-drop-'))
  const configPath = join(dir, 'managed-agents.json')
  const writeProfiles = (profiles) => writeFile(configPath, JSON.stringify({ profiles }), { mode: 0o600 })
  await writeProfiles([{
    id: 'cloud',
    mode: 'self',
    base_url: ma.url,
    api_key: 'env:MA_KEY',
    poll_seconds: 60,
    stream: false,
  }])

  let interruptSent
  const interruptHit = new Promise((r) => { interruptSent = r })
  const customFetch = async (url, init) => {
    const res = await fetch(url, init)
    if (init?.method === 'POST' && String(url).endsWith('/events') && String(init.body).includes('user.interrupt')) {
      interruptSent()
    }
    return res
  }

  const node = await startFakeNode(t, { strict: true })
  const rt = createManagedAgentsRuntime({
    configPath,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.5, // settle loop would spin 5,000ms without drop wakeup
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  const sid = `cloud.${s.id}`
  await until('session listed', () => node.last('runtime.sessions')?.sessions?.some((r) => r.session_id === sid), 3000)

  const startedAt = Date.now()
  const interruptPromise = node.peer.call('session.interrupt', { session_id: sid })
  await interruptHit
  await writeProfiles([])
  await rt.reload()
  const result = await interruptPromise
  const elapsed = Date.now() - startedAt

  assert.equal(result.ok, true)
  assert.equal(result.settled, undefined)
  assert.ok(elapsed < 1000, `interrupt should exit immediately after dropSession, took ${elapsed}ms`)
})

test('sessions.history does not cache transient listAllSessions or extra getSession failures', async (t) => {
  const ma = await startFakeMA({ list: true })
  t.after(() => ma.close())
  const listed = pinSession(ma, ma.create({ title: 'Listed history session' }), '2026-05-01T00:00:00.000Z')
  const extraOnly = pinSession(ma, ma.create({ title: 'Extra history session' }), '2026-05-02T00:00:00.000Z')

  let failList = false
  let failExtra = false
  let listCalls = 0
  let extraCalls = 0
  const customFetch = async (url, init) => {
    const u = String(url)
    if ((!init?.method || init.method === 'GET') && (u.endsWith('/api/v3/sessions') || u.includes('/api/v3/sessions?'))) {
      listCalls++
      if (failList) {
        return new Response(JSON.stringify({ error: { code: 'ServiceUnavailable', message: 'temporary outage' } }), {
          status: 503,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      const res = await fetch(url, init)
      const json = await res.json()
      json.data = (json.data ?? []).filter((m) => m.id !== extraOnly.id)
      return new Response(JSON.stringify(json), { status: 200, headers: { 'Content-Type': 'application/json' } })
    }
    if (u.endsWith(`/api/v3/sessions/${extraOnly.id}`)) {
      extraCalls++
      if (failExtra) {
        return new Response(JSON.stringify({ error: { code: 'InternalError', message: 'temporary error' } }), {
          status: 500,
          headers: { 'Content-Type': 'application/json' },
        })
      }
    }
    return fetch(url, init)
  }

  const node = await startFakeNode(t, { strict: true })
  const dir = await mkdtemp(join(tmpdir(), 'ma-hist-retry-'))
  const config = parseConfig({
    profiles: [{
      id: 'cloud',
      mode: 'self',
      base_url: ma.url,
      api_key: 'env:MA_KEY',
      sessions: [extraOnly.id],
      poll_seconds: 60,
      stream: false,
    }],
  })
  const rt = createManagedAgentsRuntime({
    config,
    statePath: join(dir, 'state.json'),
    env: { MA_KEY: ma.key },
    fetch: customFetch,
    pollScale: 0.05,
    runtimeOptions: { socketPath: node.path, retryMs: 50, pushDelayMs: 10 },
  })
  await rt.start()
  t.after(() => rt.stop())
  await node.ready

  listCalls = 0
  extraCalls = 0

  // 1. Transient listAllSessions 503 must report incomplete and must not cache.
  failList = true
  const firstFail = await historyCall(node)
  assert.equal(firstFail.complete, false)
  assert.equal(listCalls, 1)

  // 2. Immediate retry hits the server again; a transient extra getSession 500 must also not cache.
  failList = false
  failExtra = true
  const secondFail = await historyCall(node)
  assert.equal(secondFail.complete, false)
  assert.equal(listCalls, 2, 'retry after transient listAllSessions failure must re-query list route')
  assert.equal(extraCalls, 1)

  // 3. Immediate retry after extra getSession recovers must return complete: true with both sessions.
  failExtra = false
  const recovered = await historyCall(node)
  assert.equal(recovered.complete, true, 'retry after transient extra getSession failure must re-query and succeed')
  assert.equal(listCalls, 3)
  assert.equal(extraCalls, 2)
  assert.ok(recovered.rows.some((r) => r.session_id === `cloud.${listed.id}`))
  assert.ok(recovered.rows.some((r) => r.session_id === `cloud.${extraOnly.id}`))

  // 4. Successful result IS cached for the TTL window.
  const cached = await historyCall(node)
  assert.equal(cached.complete, true)
  assert.equal(listCalls, 3, 'successful catalog should remain cached within TTL')
})



