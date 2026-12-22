import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { EventEmitter, once } from 'node:events'
import { DatabaseSync } from 'node:sqlite'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { chmodSync, mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { parseCompanionArgs } from '../companion.mjs'
import { buildAcpEnv, createOpencodeCompanion } from '../lib/companion.js'

const T0 = Date.now() - 60_000

/** In-memory opencode 1.x SQLite database (`session`, `message`, `part`). */
function fakeV1Db() {
  const db = new DatabaseSync(':memory:')
  db.exec(`
    create table session (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table message (
      id text primary key,
      session_id text not null,
      time_created integer not null,
      time_updated integer not null,
      data text not null
    );
    create table part (
      id text primary key,
      message_id text not null,
      session_id text not null,
      time_created integer not null,
      time_updated integer not null,
      data text not null
    );
  `)
  return {
    db,
    session(id, o = {}) {
      db.prepare('insert into session (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
        .run(id, o.parent ?? null, o.directory ?? '/w/app', o.title ?? 'Existing session', o.model ?? null, o.revert ?? null, o.created ?? T0, o.updated ?? Date.now(), o.archived ?? null)
    },
    message(sessionId, msgId, role, parts, extra = {}) {
      const ts = extra.created ?? Date.now()
      db.prepare('insert into message (id, session_id, time_created, time_updated, data) values (?,?,?,?,?)')
        .run(msgId, sessionId, ts, ts, JSON.stringify({ role, time: { created: ts, ...(role === 'assistant' ? { completed: ts + 1 } : {}) }, ...extra }))
      parts.forEach((p, idx) => {
        db.prepare('insert into part (id, message_id, session_id, time_created, time_updated, data) values (?,?,?,?,?,?)')
          .run(`${msgId}_p${idx}`, msgId, sessionId, ts + idx, ts + idx, JSON.stringify(p))
      })
    },
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
}

/** Fake OpencodeAcpClient driving companion tests deterministically without spawning opencode. */
class FakeAcpClient extends EventEmitter {
  constructor() {
    super()
    this.generation = 1
    this.pid = 0
    this.busy = false
    this.loadedSessions = new Set()
    this.calls = []
    this.nextId = 1
    this.onPermissionRequest = null
    this.onNewSession = null
    this.onPrompt = null
    this.failModeSet = null
    this.sessionState = new Map()
    this.configModels = [
      { value: 'opencode-go/claude-sonnet-4-6', name: 'opencode-go/Claude Sonnet 4.6' },
      { value: 'openai/gpt-5', name: 'openai/GPT-5' },
    ]
  }
  async ensureStarted() {
    this.calls.push(['ensureStarted'])
    if (!this.pid) {
      this.pid = 40000 + this.generation
      this.generation++
    }
    return { agentCapabilities: { loadSession: true, mcpCapabilities: { http: true } } }
  }
  async stopChild() {
    this.calls.push(['stopChild'])
    this.pid = 0
    this.loadedSessions.clear()
  }
  async newSession({ cwd, mcpServers }) {
    this.calls.push(['newSession', { cwd, mcpServers }])
    const sessionId = `ses_acp_${this.nextId++}`
    this.loadedSessions.add(sessionId)
    if (this.onNewSession) await this.onNewSession({ sessionId, cwd, mcpServers })
    return {
      sessionId,
      configOptions: [
        { id: 'mode', category: 'mode', currentValue: 'build', options: [{ value: 'build', name: 'Build' }, { value: 'plan', name: 'Plan' }] },
        { id: 'model', category: 'model', currentValue: 'opencode-go/claude-sonnet-4-6', options: this.configModels },
      ],
    }
  }
  async loadSession({ sessionId, cwd, mcpServers }) {
    this.calls.push(['loadSession', { sessionId, cwd, mcpServers }])
    this.loadedSessions.add(sessionId)
    return {
      configOptions: [
        { id: 'mode', category: 'mode', currentValue: 'build', options: [{ value: 'build', name: 'Build' }, { value: 'plan', name: 'Plan' }] },
        { id: 'model', category: 'model', currentValue: 'opencode-go/claude-sonnet-4-6', options: this.configModels },
      ],
    }
  }
  async resumeSession(params) {
    this.calls.push(['resumeSession', params])
    this.loadedSessions.add(params.sessionId)
    return { configOptions: [
      { id: 'mode', category: 'mode', currentValue: 'build', options: [{ value: 'build' }, { value: 'plan' }] },
      { id: 'model', category: 'model', currentValue: 'opencode-go/claude-sonnet-4-6', options: this.configModels },
    ] }
  }
  async setConfigOption(sessionId, configId, value) {
    this.calls.push(['setConfigOption', { sessionId, configId, value }])
    if (this.failModeSet && configId === 'mode' && value === this.failModeSet) {
      throw new Error('plan mode unavailable')
    }
    const st = this.sessionState.get(sessionId) || { mode: 'build', model: 'opencode-go/claude-sonnet-4-6', variant: 'low' }
    st[configId] = value
    this.sessionState.set(sessionId, st)
    return {
      configOptions: [
        { id: 'mode', category: 'mode', currentValue: st.mode, options: [{ value: 'build', name: 'Build' }, { value: 'plan', name: 'Plan' }] },
        { id: 'model', category: 'model', currentValue: st.model, options: this.configModels },
        { id: 'variant', category: 'reasoning', currentValue: st.variant, options: [{ value: 'low' }, { value: 'high' }] },
      ],
    }
  }
  async prompt(sessionId, promptBlocks) {
    this.calls.push(['prompt', { sessionId, prompt: promptBlocks }])
    if (this.onPrompt) return this.onPrompt(sessionId, promptBlocks, this)
    this.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Hel' } } })
    this.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'lo!' } } })
    return { stopReason: 'end_turn' }
  }
  cancel(sessionId) {
    this.calls.push(['cancel', { sessionId }])
  }
  async closeSession(sessionId) {
    this.calls.push(['closeSession', { sessionId }])
    this.loadedSessions.delete(sessionId)
  }
  async stop() {
    this.loadedSessions.clear()
  }
}

// Legacy feature tests share their expectation log and input controls, but
// each assistant still receives a different ACP object and loaded-session set.
function createTestCompanion(options) {
  const parent = options.acp
  return createOpencodeCompanion({ ...options, assistantAcpFactory: () => {
    const child = new FakeAcpClient()
    child.calls = parent.calls
    for (const key of ['nextId', 'onPrompt', 'onNewSession', 'failModeSet', 'configModels']) {
      Object.defineProperty(child, key, { get: () => parent[key], set: (value) => { parent[key] = value } })
    }
    child.newSession = async (params) => {
      const result = await parent.newSession.call(child, params)
      child.loadedSessions.add(result.sessionId)
      return result
    }
    return child
  } })
}

test('companion advertises launchers/models/assistant without supervision_policy, starts Agent session, streams, handles permissions, modes, rename, close', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  db.session('ses_disk_1', { directory: '/w/old', title: 'Old TUI session' })
  db.message('ses_disk_1', 'm1', 'user', [{ type: 'text', text: 'from tui' }])
  db.message('ses_disk_1', 'm2', 'assistant', [{ type: 'text', text: 'reply from tui' }], { modelID: 'gpt-5', providerID: 'openai' })

  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    model: 'opencode-go/claude-sonnet-4-6',
    openDb: db.openDb,
    acp,
    discoverModels: async () => [
      { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', limit: { context: 200000 }, variants: { low: {}, high: {} } },
      { providerID: 'openai', id: 'gpt-5', name: 'GPT-5', limit: { context: 128000 } },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  assert.equal(n.hello.runtime, 'opencode')
  assert.equal(n.hello.agent, 'opencode')
  assert.equal(n.hello.launcher, 'opencode')
  assert.equal(n.hello.caps.start, true)
  assert.equal(n.hello.caps.models, true)
  assert.equal(n.hello.caps.check, true)
  assert.equal(n.hello.caps.assistant, true)
  assert.equal(n.hello.caps.readonly, true)
  assert.equal(n.hello.caps.model, true)
  assert.ok(!n.hello.caps.supervision_policy, 'must never declare supervision_policy (#11220)')

  // Disk-only sessions are listed as offline so a running opencode serve plugin wins via prefer_running.
  await until('disk session listed', () => n.last('runtime.sessions')?.sessions?.some((s) => s.session_id === 'ses_disk_1'))
  const diskRow = n.last('runtime.sessions').sessions.find((s) => s.session_id === 'ses_disk_1')
  assert.equal(diskRow.status, 'offline')
  assert.equal(diskRow.title, 'Old TUI session')

  // Reading a foreign session returns not_found.
  await assert.rejects(n.peer.call('session.items', { session_id: 'ses_unknown', limit: 1 }), (err) => err.code === 'not_found')

  // Reading a v1 DB session works cleanly.
  const diskItems = await n.peer.call('session.items', { session_id: 'ses_disk_1', limit: 10 })
  assert.deepEqual(diskItems.items.map((i) => i.text), ['from tui', 'reply from tui'])

  // Models RPC returns normalized catalog.
  const cat = await n.peer.call('launchers.models', { refresh: true })
  assert.deepEqual(cat.models.map((m) => m.id), ['opencode-go/claude-sonnet-4-6', 'openai/gpt-5'])
  assert.deepEqual(cat.models[0].efforts, ['low', 'high'])

  // Start a new Agent session with model, prompt, and image; verify permission card + streaming + tool_call.
  n.resolve = () => ({ allow: true })
  acp.onPrompt = async (sessionId, blocks, client) => {
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'plan' } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'tool_call', toolCallId: 'tc_1', kind: 'execute', title: 'bash', rawInput: { command: 'ls' } } })
    const perm = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_1', kind: 'execute', title: 'bash', rawInput: { command: 'ls' } },
      options: [
        { optionId: 'once', kind: 'allow_once', name: 'Allow once' },
        { optionId: 'always', kind: 'allow_always', name: 'Always allow' },
        { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
      ],
    })
    assert.deepEqual(perm, { outcome: { outcome: 'selected', optionId: 'once' } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'tool_call_update', toolCallId: 'tc_1', status: 'completed', content: [{ type: 'content', content: { type: 'text', text: 'file.txt' } }] } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'All good.' } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'usage_update', used: 1500, size: 200000 } })
    return { stopReason: 'end_turn' }
  }

  const started = await n.peer.call('session.start', {
    cwd: '/w/app',
    model: 'openai/gpt-5',
    prompt: 'inspect dir',
    images: [{ mime: 'image/png', data: 'QUFB' }],
    client_msg_id: 'cm_1',
  })
  const sid = started.session.session_id
  assert.equal(started.session.started_by_persona, true)
  assert.equal(started.session.model, 'openai/gpt-5')
  await n.peer.call('session.watch', { session_id: sid, since_seq: 0 })

  await until('turn finished', () => n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === sid)?.status === 'done')
  assert.equal(n.asked.length, 1)
  assert.equal(n.asked[0].tool_name, 'Bash')
  assert.equal(n.asked[0].summary, 'ls')

  const pg = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.deepEqual(pg.items.map((i) => i.kind), ['text', 'image', 'thinking', 'tool_use', 'tool_result', 'text'])
  assert.equal(pg.items[0].client_msg_id, 'cm_1')
  assert.equal(pg.items[5].text, 'All good.')

  // Lazy image lookup works.
  const img = await n.peer.call('session.image', { session_id: sid, item_id: pg.items[1].id })
  assert.deepEqual(img, { mime: 'image/png', data: 'QUFB' })

  // Switch mode/model via session.modes, rename, and close.
  await n.peer.call('session.modes', { session_id: sid, permission_mode: 'plan', model: 'opencode-go/claude-sonnet-4-6' })
  assert.equal(companion.live.get(sid).mode, 'plan')
  assert.equal(companion.live.get(sid).model, 'opencode-go/claude-sonnet-4-6')

  await n.peer.call('session.rename', { session_id: sid, title: 'Renamed chat' })
  assert.equal(companion.live.get(sid).title, 'Renamed chat')

  await n.peer.call('session.close', { session_id: sid })
  assert.equal(companion.live.has(sid), false)
  assert.ok(acp.calls.some((c) => c[0] === 'closeSession' && c[1].sessionId === sid))
})

test('live ACP keeps the last reply when the next segment is a chunked botmux marker', async (t) => {
  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({ socketPath: n.path, openDb: fakeV1Db().openDb, acp, pushDelayMs: 5 })
  t.after(() => companion.stop())
  let streamingPreview
  acp.onPrompt = async (sessionId, blocks, client) => {
    const update = (event) => client.emit('update', { sessionId, update: event })
    const chunk = (text) => update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } })
    chunk('Real words.\nBOTMUX_NOTHING_TO_SEND')
    update({ sessionUpdate: 'tool_call', toolCallId: 'call', kind: 'read', title: 'Read' })
    chunk('BOTMUX_NOTHING_')
    chunk('TO_SEND')
    const before = n.all('runtime.sessions').length
    companion.runtime.sessionsChanged()
    await until('streaming row published', () => n.all('runtime.sessions').length > before)
    streamingPreview = n.last('runtime.sessions').sessions.find(s => s.session_id === sessionId)?.last_text
    return { stopReason: 'end_turn' }
  }
  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'go' })
  const id = session.session_id
  await until('turn finished', () => n.last('runtime.sessions')?.sessions?.find(s => s.session_id === id)?.status === 'done')
  assert.equal(streamingPreview, 'Real words.')
  assert.equal(n.last('runtime.sessions').sessions.find(s => s.session_id === id).last_text, 'Real words.')
  const page = await n.peer.call('session.items', { session_id: id, limit: 20 })
  assert.deepEqual(page.items.filter(i => i.role === 'assistant' && i.kind === 'text').map(i => i.text),
    ['Real words.\nBOTMUX_NOTHING_TO_SEND', 'BOTMUX_NOTHING_TO_SEND'])
})

test('the ACP companion exposes A2A tools and forwards calls from its own Agent session', async (t) => {
  const n = await startFakeNode(t, { tools: [{ name: 'a2a_report', description: 'Report a task result' }] })
  const acp = new FakeAcpClient()
  let endpoint
  acp.onNewSession = ({ mcpServers }) => { [endpoint] = mcpServers }
  const companion = createTestCompanion({ socketPath: n.path, openDb: fakeV1Db().openDb, acp })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/w/app' })
  const headers = { 'Content-Type': 'application/json', ...Object.fromEntries(endpoint.headers.map(({ name, value }) => [name, value])) }
  const mcp = (method, params) => fetch(endpoint.url, {
    method: 'POST', headers, body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params }),
  }).then((res) => res.json())
  assert.deepEqual((await mcp('tools/list', {})).result.tools.map(({ name }) => name), ['a2a_report'])
  const args = { task_id: 'task', message_id: 'report', state: 'completed', text: 'Done' }
  assert.equal((await mcp('tools/call', { name: 'a2a_report', arguments: args })).result.content[0].text, 'a2a_report ran')
  assert.deepEqual(n.toolCalls, [{ name: 'a2a_report', args, session_id: session.session_id }])
})

test('companion assistant mode wires HTTP MCP end-to-end, hides context, enforces memory_dir, plan readonly_unsupported, command gates, and rejects supervision_instructions', async (t) => {
  const n = await startFakeNode(t, {
    tools: [
      { name: 'kb_search', description: 'Search KB', input_schema: { type: 'object', properties: {} } },
      { name: 'mail_send', description: 'Send mail', input_schema: { type: 'object', properties: {} }, shell: ['send-mail'] },
    ],
  })
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  let mcpEndpoint
  acp.onNewSession = async ({ mcpServers }) => {
    mcpEndpoint = mcpServers[0]
    const hdrs = Object.fromEntries(mcpEndpoint.headers.map((h) => [h.name, h.value]))
    // Simulate opencode acp connecting to our HTTP MCP server during session/new (before session.start returns).
    const listRes = await fetch(mcpEndpoint.url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...hdrs },
      body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/list', params: {} }),
    }).then((r) => r.json())
    assert.deepEqual(listRes.result.tools.map((x) => x.name), ['kb_search', 'mail_send'])
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    openDb: db.openDb,
    acp,
    discoverModels: async () => [{ providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' }],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // Supervision instructions must fail closed (#11220).
  await assert.rejects(
    n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true, supervision_instructions: 'supervision' }),
    (err) => err.code === 'assistant_supervision_runtime',
  )

  // Start assistant session.
  const started = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const sid = started.session.session_id
  assert.ok(mcpEndpoint)

  // Now call a Persona MCP tool over the bound route during a turn.
  const hdrs = Object.fromEntries(mcpEndpoint.headers.map((h) => [h.name, h.value]))
  acp.onPrompt = async (sessionId, blocks, client) => {
    assert.match(blocks[0].text, /^<persona-context>\nnow=2026\n<\/persona-context>\n\n帮我查笔记$/)
    const callRes = await fetch(mcpEndpoint.url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...hdrs },
      body: JSON.stringify({ jsonrpc: '2.0', id: 2, method: 'tools/call', params: { name: 'kb_search', arguments: { q: 'plan' } } }),
    }).then((r) => r.json())
    assert.equal(callRes.result.content[0].text, 'kb_search ran')

    // Command gate must be rejected even under bypassPermissions.
    const gated = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_gate', kind: 'execute', title: 'bash', rawInput: { command: 'send-mail --to alice' } },
      options: [
        { optionId: 'once', kind: 'allow_once', name: 'Allow' },
        { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
      ],
    })
    assert.deepEqual(gated, { outcome: { outcome: 'selected', optionId: 'reject' } })
    n.setHub(false)
    await until('hub disconnected during native permission', () => !companion.runtime.hubConnected)
    const disconnected = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_offline', kind: 'execute', title: 'bash', rawInput: { command: 'pwd' } },
      options: [{ optionId: 'once', kind: 'allow_once', name: 'Allow' }, { optionId: 'reject', kind: 'reject_once', name: 'Reject' }],
    })
    assert.deepEqual(disconnected, { outcome: { outcome: 'selected', optionId: 'reject' } })
    n.setHub(true)
    await until('hub reconnected during native permission', () => companion.runtime.hubConnected)

    // Memory write auto-allows without asking phone.
    const mem = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_mem', kind: 'edit', title: 'write', rawInput: { filePath: '/home/u/.persona/assistant/memory/a.md' } },
      options: [
        { optionId: 'once', kind: 'allow_once', name: 'Allow' },
        { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
      ],
    })
    assert.deepEqual(mem, { outcome: { outcome: 'selected', optionId: 'once' } })

    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: '查到了' } } })
    return { stopReason: 'end_turn' }
  }

  await n.peer.call('session.send', {
    session_id: sid,
    text: '帮我查笔记',
    context: 'now=2026',
    assistant: true,
    mode: 'bypassPermissions',
    memory_dir: '/home/u/.persona/assistant/memory',
    client_msg_id: 'cm_asst_1',
  })
  await until('assistant done', () => n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === sid)?.status === 'done')
  assert.equal(n.toolCalls.length, 1)
  assert.equal(n.toolCalls[0].assistant, true)
  assert.equal(n.toolCalls[0].session_id, sid)
  assert.equal(n.asked.length, 0)

  // Context snapshot is hidden from visible items.
  const itemsPage = await n.peer.call('session.items', { session_id: sid, limit: 10 })
  assert.equal(itemsPage.items[0].text, '帮我查笔记')
  assert.equal(itemsPage.items[1].text, '查到了')

  // Failure to enter plan mode surfaces readonly_unsupported.
  acp.failModeSet = 'plan'
  await assert.rejects(
    n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true, mode: 'plan' }),
    (err) => err.code === 'readonly_unsupported',
  )
})

test('companion resumes a disk-only session via ACP session/load and supports interrupt', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  db.session('ses_resume_1', { directory: '/w/app', title: 'Resume me' })
  db.message('ses_resume_1', 'm1', 'user', [{ type: 'text', text: 'first' }])

  const acp = new FakeAcpClient()
  let resolvePrompt
  acp.onPrompt = () => new Promise((r) => { resolvePrompt = r })

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    openDb: db.openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  await n.peer.call('session.send', { session_id: 'ses_resume_1', text: 'continue', client_msg_id: 'cm_r1' })
  await until('loadSession called', () => acp.calls.some((c) => c[0] === 'loadSession' && c[1].sessionId === 'ses_resume_1'))
  await until('prompt started', () => resolvePrompt !== undefined)

  const intrPromise = n.peer.call('session.interrupt', { session_id: 'ses_resume_1' })
  await until('cancel sent', () => acp.calls.some((c) => c[0] === 'cancel' && c[1].sessionId === 'ses_resume_1'))
  resolvePrompt({ stopReason: 'cancelled' })
  const intr = await intrPromise
  assert.equal(intr.settled, true)

  const pg = await n.peer.call('session.items', { session_id: 'ses_resume_1', limit: 10 })
  assert.equal(pg.items.at(-1).text, '已中断')
})

test('parseCompanionArgs honors --bin, --opencode-bin, --name, --display-name, PERSONA_OPENCODE_BIN, OPENCODE_BIN, and rejects unknown flags', () => {
  const fromDocFlags = parseCompanionArgs(
    ['--bin', '/opt/oc', '--name', 'My OC', '--model', 'openai/gpt-5', '--no-assistant'],
    {},
  )
  assert.equal(fromDocFlags.bin, '/opt/oc')
  assert.equal(fromDocFlags.name, 'My OC')
  assert.equal(fromDocFlags.displayName, 'My OC')
  assert.equal(fromDocFlags.model, 'openai/gpt-5')
  assert.equal(fromDocFlags.assistant, false)

  const fromAliases = parseCompanionArgs(['--opencode-bin', '/usr/bin/oc', '--display-name', 'Alias OC'], {})
  assert.equal(fromAliases.bin, '/usr/bin/oc')
  assert.equal(fromAliases.name, 'Alias OC')
  assert.equal(fromAliases.displayName, 'Alias OC')

  const fromEnv = parseCompanionArgs([], { PERSONA_OPENCODE_BIN: '/env/persona-oc', OPENCODE_BIN: '/env/old-oc' })
  assert.equal(fromEnv.bin, '/env/persona-oc')
  const fromLegacyEnv = parseCompanionArgs([], { OPENCODE_BIN: '/env/old-oc' })
  assert.equal(fromLegacyEnv.bin, '/env/old-oc')

  assert.throws(() => parseCompanionArgs(['--unknown-flag', '1'], {}))
  const bounded = parseCompanionArgs(['--assistant-workers', '3', '--assistant-idle-ms', '2500'], {})
  assert.equal(bounded.maxAssistantWorkers, 3)
  assert.equal(bounded.assistantIdleMs, 2500)
  for (const value of ['0', '65', '1.5', 'NaN']) assert.throws(() => parseCompanionArgs(['--assistant-workers', value], {}))
  for (const value of ['0', '-1', 'Infinity']) assert.throws(() => parseCompanionArgs(['--assistant-idle-ms', value], {}))

  const acpEnv = buildAcpEnv({ OPENCODE_PERMISSION: JSON.stringify({ read: 'allow', bash: 'allow' }) })
  assert.deepEqual(JSON.parse(acpEnv.OPENCODE_PERMISSION), { read: 'allow', bash: 'ask', edit: 'ask', write: 'ask' })
  assert.deepEqual(JSON.parse(acpEnv.OPENCODE_CONFIG_CONTENT), { permission: { read: 'allow', bash: 'ask', edit: 'ask', write: 'ask' } },
    'OpenCode 2.x reads permissions only from configuration')
  const inline = buildAcpEnv({ OPENCODE_CONFIG_CONTENT: '{ // user\n "model": "a/b", "permission": { "*": "allow", "bash": "allow" } }' })
  assert.deepEqual(JSON.parse(inline.OPENCODE_CONFIG_CONTENT), { model: 'a/b', permission: { '*': 'allow', bash: 'ask', edit: 'ask', write: 'ask' } })
  assert.deepEqual(JSON.parse(buildAcpEnv({ OPENCODE_CONFIG_CONTENT: '{"permission":"allow"}' }).OPENCODE_CONFIG_CONTENT).permission,
    { '*': 'allow', bash: 'ask', edit: 'ask', write: 'ask' })
  assert.deepEqual(JSON.parse(buildAcpEnv({ OPENCODE_CONFIG_CONTENT: 'not json' }).OPENCODE_CONFIG_CONTENT),
    { permission: { bash: 'ask', edit: 'ask', write: 'ask' } })
})

test('companion enforces raw unclipped command gates, relative AGENTS.md rejection, start model switch without configOptions, default preservation, plan mode across ACP restart, effort switching, acceptEdits, live thinking, and v2 blob + client_msg_id', async (t) => {
  const n = await startFakeNode(t, {
    tools: [
      { name: 'mail_send', description: 'Send mail', input_schema: { type: 'object', properties: {} }, shell: ['send-mail'] },
    ],
  })

  // Build a v2 DB with a historical session, a blob-backed image, and 2 prior user messages.
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
    create table blob (
      hash text primary key,
      data blob not null
    );
    create table blob_ref (
      hash text not null,
      session_id text not null,
      message_id text not null,
      seq integer not null
    );
  `)
  const imgBytes = Buffer.from('fake-png-bytes')
  const imgHash = createHash('sha256').update(imgBytes).digest('hex')
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run('ses_v2_hist', null, '/w/v2', 'V2 Hist', null, null, T0, Date.now(), null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('u1', 'ses_v2_hist', 1, 'user', JSON.stringify({ text: 'first msg', files: [{ mime: 'image/png', uri: `media:${imgHash}` }] }), Date.now())
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('a1', 'ses_v2_hist', 2, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'first reply' }] }), Date.now())
  v2db.prepare('insert into blob (hash, data) values (?,?)').run(imgHash, imgBytes)
  v2db.prepare('insert into blob_ref (hash, session_id, message_id, seq) values (?,?,?,?)').run(imgHash, 'ses_v2_hist', 'u1', 1)

  const acp = new FakeAcpClient()
  let returnEmptyConfigOnNew = false
  const origNew = acp.newSession.bind(acp)
  acp.newSession = async (args) => {
    if (returnEmptyConfigOnNew) {
      acp.calls.push(['newSession', args])
      const sessionId = `ses_acp_${acp.nextId++}`
      acp.loadedSessions.add(sessionId)
      return { sessionId } // No configOptions returned!
    }
    const res = await origNew(args)
    res.configOptions.push({
      id: 'variant',
      category: 'reasoning',
      currentValue: 'low',
      options: [{ value: 'low' }, { value: 'high' }],
    })
    return res
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    // No explicit default model! CLI catalog's first model differs from ACP's currentValue.
    openDb: async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} }),
    acp,
    discoverModels: async () => [
      { providerID: 'openai', id: 'gpt-5', name: 'GPT-5', variants: { low: {}, high: {} } },
      { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', variants: { low: {}, high: {} } },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready
  await n.peer.call('launchers.models', { refresh: true })

  // 1. Blob-backed 2.x image loads in companion.
  const histItems = await n.peer.call('session.items', { session_id: 'ses_v2_hist', limit: 10 })
  const imgItem = histItems.items.find((i) => i.kind === 'image')
  assert.ok(imgItem)
  const blobImg = await n.peer.call('session.image', { session_id: 'ses_v2_hist', item_id: imgItem.id })
  assert.deepEqual(blobImg, { mime: 'image/png', data: imgBytes.toString('base64') })

  // 2. Resumed v2 session initializes userInputCount from DB so client_msg_id attaches to the new message (ordinal 2).
  acp.onPrompt = async (sessionId) => {
    v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
      .run('u2', sessionId, 3, 'user', JSON.stringify({ text: 'second msg' }), Date.now())
    v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
      .run('a2', sessionId, 4, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'second reply' }] }), Date.now())
    return { stopReason: 'end_turn' }
  }
  await n.peer.call('session.send', { session_id: 'ses_v2_hist', text: 'second msg', client_msg_id: 'cm_v2_2' })
  await until('v2 turn done', () => !companion.live.get('ses_v2_hist')?.running)
  const v2After = await n.peer.call('session.items', { session_id: 'ses_v2_hist', limit: 10 })
  const secondUser = v2After.items.find((i) => i.text === 'second msg')
  assert.equal(secondUser?.client_msg_id, 'cm_v2_2')

  // 3. Starting without an explicit default model must NOT override ACP session/new's currentValue with models[0].
  acp.calls.length = 0
  const defStart = await n.peer.call('session.start', { cwd: '/w/app' })
  assert.equal(defStart.session.model, 'opencode-go/claude-sonnet-4-6')
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption' && c[1].configId === 'model').length, 0)

  // 4. Starting with a requested model when session/new returns NO configOptions MUST still call setConfigOption('model', ...).
  returnEmptyConfigOnNew = true
  acp.calls.length = 0
  const explicitStart = await n.peer.call('session.start', { cwd: '/w/app', model: 'openai/gpt-5', effort: 'high' })
  assert.equal(explicitStart.session.model, 'openai/gpt-5')
  assert.equal(explicitStart.session.effort, 'high')
  assert.ok(acp.calls.some((c) => c[0] === 'setConfigOption' && c[1].configId === 'model' && c[1].value === 'openai/gpt-5'))
  assert.ok(acp.calls.some((c) => c[0] === 'setConfigOption' && c[1].configId === 'variant' && c[1].value === 'high'))
  returnEmptyConfigOnNew = false

  // 5. Plan mode survives an ACP child restart (ensureLoaded re-applies mode=plan).
  const planStart = await n.peer.call('session.start', { cwd: '/w/app', permission_mode: 'plan' })
  const planSid = planStart.session.session_id
  assert.equal(companion.live.get(planSid).mode, 'plan')
  acp.generation++
  acp.loadedSessions.clear()
  acp.calls.length = 0
  acp.onPrompt = async () => ({ stopReason: 'end_turn' })
  await n.peer.call('session.send', { session_id: planSid, text: 'check plan' })
  await until('plan turn done', () => !companion.live.get(planSid)?.running)
  assert.equal(companion.live.get(planSid).mode, 'plan')
  assert.ok(acp.calls.some((c) => c[0] === 'setConfigOption' && c[1].sessionId === planSid && c[1].configId === 'mode' && c[1].value === 'plan'))

  // 6. Long 26KB padded command + shell syntax (`send-mail; echo`) + relative AGENTS.md write + acceptEdits + live thinking.
  const asstStart = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const asstSid = asstStart.session.session_id
  await n.peer.call('session.watch', { session_id: asstSid, since_seq: 0 })
  n.asked.length = 0
  n.resolve = () => ({ allow: false })

  acp.onPrompt = async (sessionId, _blocks, client) => {
    // Live thinking streams incrementally.
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'step 1 ' } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'step 2' } } })

    // 26KB padded command ending in `; send-mail` (clipInput would truncate to 12KB) must STILL be rejected under bypassPermissions!
    const longCmd = `echo ${'a'.repeat(26_000)}; "send-mail" --to alice`
    const gated = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_long', kind: 'execute', title: 'bash', rawInput: { command: longCmd } },
      options: [
        { optionId: 'once', kind: 'allow_once', name: 'Allow' },
        { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
      ],
    })
    assert.deepEqual(gated, { outcome: { outcome: 'selected', optionId: 'reject' } })

    // Switch to default mode and check relative `AGENTS.md` is NOT auto-approved as memory write.
    companion.live.get(sessionId).mode = 'default'
    const relAgents = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_agents', kind: 'edit', title: 'write', rawInput: { filePath: 'AGENTS.md' } },
      options: [
        { optionId: 'once', kind: 'allow_once', name: 'Allow' },
        { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
      ],
    })
    assert.equal(n.asked.length, 1, 'relative AGENTS.md must ask phone')
    assert.deepEqual(relAgents, { outcome: { outcome: 'selected', optionId: 'reject' } })

    // acceptEdits auto-approves write/edit without asking phone.
    companion.live.get(sessionId).mode = 'acceptEdits'
    const editOk = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_edit_ok', kind: 'edit', title: 'edit', rawInput: { filePath: '/w/code.js' } },
      options: [
        { optionId: 'once', kind: 'allow_once', name: 'Allow' },
        { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
      ],
    })
    assert.deepEqual(editOk, { outcome: { outcome: 'selected', optionId: 'once' } })
    assert.equal(n.asked.length, 1)

    return { stopReason: 'end_turn' }
  }

  await n.peer.call('session.send', {
    session_id: asstSid,
    text: 'run checks',
    assistant: true,
    mode: 'bypassPermissions',
    memory_dir: '/home/u/.persona/assistant/memory',
  })
  await until('asst checks done', () => !companion.live.get(asstSid)?.running)
  const thoughtItems = (await n.peer.call('session.items', { session_id: asstSid, limit: 10 })).items.filter((i) => i.kind === 'thinking')
  assert.equal(thoughtItems.length, 1)
  assert.equal(thoughtItems[0].text, 'step 1 step 2')
})

test('parseCompanionArgs supports --instance, --no-update, and --parent-stdin with strict validation', () => {
  const parsed = parseCompanionArgs([
    '--socket', '/tmp/runtime.sock',
    '--bin', '/usr/local/bin/opencode',
    '--instance', 'builtin-opencode-42-1',
    '--no-update',
    '--parent-stdin',
  ], {})
  assert.equal(parsed.socketPath, '/tmp/runtime.sock')
  assert.equal(parsed.bin, '/usr/local/bin/opencode')
  assert.equal(parsed.instance, 'builtin-opencode-42-1')
  assert.equal(parsed.noUpdate, true)
  assert.equal(parsed.parentStdin, true)
  assert.equal(parsed.assistant, true)
  assert.throws(() => parseCompanionArgs(['--unknown-flag'], {}))
})

test('companion.mjs with --parent-stdin exits cleanly when parent closes stdin', async () => {
  const script = fileURLToPath(new URL('../companion.mjs', import.meta.url))
  const child = spawn(process.execPath, [
    script,
    '--socket', '/tmp/persona-opencode-nonexistent-test.sock',
    '--bin', '/nonexistent/opencode-test-bin',
    '--instance', 'builtin-opencode-test-1',
    '--no-update',
    '--parent-stdin',
  ], {
    stdio: ['pipe', 'pipe', 'pipe'],
  })
  let stderr = ''
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (chunk) => { stderr += chunk })

  await until('companion started', () => stderr.includes('started opencode ACP companion for Persona'), 5000)
  child.stdin.end()

  const exit = await new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      try { child.kill('SIGKILL') } catch {}
      reject(new Error(`companion did not exit after stdin closed; stderr=${stderr}`))
    }, 5000)
    child.once('exit', (code, signal) => {
      clearTimeout(timer)
      resolve({ code, signal })
    })
  })
  assert.equal(exit.code, 0)
  assert.equal(exit.signal, null)
})

// #12848: Node loads the entry module by its real path while argv[1] keeps a symlink on the way (a symlinked home is
// common on Linux, and the node starts the companion from under ~/.persona), so an entry check comparing the two as given
// skipped main() and the companion exited 0 without a word, once a minute.
test('companion.mjs runs main() when started through a symlinked directory', async (t) => {
  const base = realpathSync(mkdtempSync(join(tmpdir(), 'persona-opencode-link-')))
  const pkg = fileURLToPath(new URL('..', import.meta.url))
  const link = join(base, 'opencode')
  symlinkSync(pkg, link, process.platform === 'win32' ? 'junction' : 'dir')
  const child = spawn(process.execPath, [
    join(link, 'companion.mjs'),
    '--socket', join(base, 'missing', 'runtime.sock'),
    '--bin', '/nonexistent/opencode-test-bin',
    '--instance', 'builtin-opencode-test-link',
    '--no-update',
    '--parent-stdin',
  ], { stdio: ['pipe', 'pipe', 'pipe'] })
  const exited = once(child, 'exit')
  t.after(async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL')
    await exited
    chmodSync(base, 0o700)
    rmSync(base, { recursive: true, force: true })
  })
  let stderr = ''
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (chunk) => { stderr += chunk })

  await until('companion started or exited', () => stderr.includes('started opencode ACP companion for Persona') || child.exitCode !== null, 5000)
  assert.equal(child.exitCode, null, `companion exited (${child.exitCode}) instead of starting; stderr=${JSON.stringify(stderr)}`)
  child.stdin.end()
  const [code] = await exited
  assert.equal(code, 0)
})

test('companion does not spawn opencode acp on startup, stops idle acp child, and reloads on next turn', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createOpencodeCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    instance: 'builtin-opencode-idle-1',
    acpIdleMs: 40,
    openDb: db.openDb,
    acp,
    discoverModels: async () => [{ providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' }],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // Hello carries the configured --instance and never declares supervision_policy.
  assert.equal(n.hello.instance, 'builtin-opencode-idle-1')
  assert.equal(n.hello.caps?.supervision_policy, undefined)

  // Idle startup never spawns opencode acp.
  assert.equal(acp.pid, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'ensureStarted').length, 0)

  // Starting a session spawns acp; once idle, acp.stopChild() reclaims it.
  const started = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'hello' })
  const sid = started.session.session_id
  await until('first turn done', () => !companion.live.get(sid)?.running)
  await until('idle acp child stopped', () => acp.pid === 0 && acp.calls.some((c) => c[0] === 'stopChild'), 2000)

  // Next send transparently restarts acp and reloads the session via session/load.
  acp.calls.length = 0
  await n.peer.call('session.send', { session_id: sid, text: 'follow up' })
  await until('second turn done', () => !companion.live.get(sid)?.running)
  assert.ok(acp.calls.some((c) => c[0] === 'ensureStarted'))
  assert.ok(acp.calls.some((c) => c[0] === 'loadSession' && c[1].sessionId === sid))
  await until('idle acp child stopped again', () => acp.pid === 0 && acp.calls.some((c) => c[0] === 'stopChild'), 2000)
})

test('live ACP tool_call notifications normalize tool_name and tool_input from rawInput and kind', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  acp.onPrompt = async (sessionId, _blocks, client) => {
    client.emit('update', {
      sessionId,
      update: {
        sessionUpdate: 'tool_call',
        toolCallId: 'tc_edit',
        kind: 'edit',
        title: 'Edit src/app.ts',
        rawInput: { filePath: '/w/app/src/app.ts', oldString: 'old', newString: 'new' },
      },
    })
    client.emit('update', {
      sessionId,
      update: {
        sessionUpdate: 'tool_call',
        toolCallId: 'tc_search',
        kind: 'search',
        title: 'Search auth token',
        rawInput: { pattern: 'auth', path: '/w/app' },
      },
    })
    client.emit('update', {
      sessionId,
      update: {
        sessionUpdate: 'tool_call',
        toolCallId: 'tc_fetch',
        kind: 'fetch',
        title: 'Fetch https://example.com',
        rawInput: { url: 'https://example.com', format: 'markdown' },
      },
    })
    return { stopReason: 'end_turn' }
  }
  const companion = createTestCompanion({ socketPath: n.path, openDb: db.openDb, acp })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'edit and search' })
  const sid = started.session.session_id
  await until('turn finished', () => !companion.live.get(sid)?.running)

  const pg = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  const tools = pg.items.filter((i) => i.kind === 'tool_use')
  assert.deepEqual(
    tools.map((i) => [i.tool_name, i.tool_input]),
    [
      ['Edit', { file_path: '/w/app/src/app.ts', old_string: 'old', new_string: 'new' }],
      ['Grep', { pattern: 'auth', path: '/w/app' }],
      ['WebFetch', { url: 'https://example.com', format: 'markdown' }],
    ],
  )
})

test('session.interrupt cancels queued turns on normal sessions, settles immediately, and clears working status', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  let turn1Started
  const turn1Entered = new Promise((r) => { turn1Started = r })
  let finishTurn1
  let finishUnexpectedTurn2
  t.after(() => finishUnexpectedTurn2?.({ stopReason: 'end_turn' }))
  acp.cancel = (sessionId) => {
    acp.calls.push(['cancel', { sessionId }])
    finishTurn1?.({ stopReason: 'cancelled' })
  }
  acp.onPrompt = async (_sessionId, blocks) => {
    const text = blocks.map((b) => b.text).join('')
    if (text === 'first turn') {
      turn1Started()
      return new Promise((r) => { finishTurn1 = r })
    }
    // If a queued second turn executes after interrupt, hold it until the test finishes so it is immediately obvious.
    return new Promise((r) => { finishUnexpectedTurn2 = r })
  }
  const companion = createTestCompanion({ socketPath: n.path, openDb: db.openDb, acp })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'first turn' })
  const sid = started.session.session_id
  await turn1Entered

  // Queue a second message while Turn 1 is still running on a normal (non-assistant) session.
  const queued = await n.peer.call('session.send', { session_id: sid, text: 'queued follow-up' })
  assert.equal(queued.queued, true)
  assert.equal(companion.live.get(sid)?.queued, 1)

  // Interrupt must cancel Turn 1, skip the queued follow-up, settle promptly, and push non-working status.
  const intr = await n.peer.call('session.interrupt', { session_id: sid })
  assert.equal(intr.settled, true)
  assert.equal(companion.live.get(sid)?.running, false)
  assert.equal(companion.live.get(sid)?.queued, 0)

  const prompts = acp.calls.filter((c) => c[0] === 'prompt').map((c) => c[1].prompt.map((b) => b.text).join(''))
  assert.deepEqual(prompts, ['first turn'])

  await until('final pushed session status leaves working', () => {
    const latest = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)
    return latest && latest.status !== 'working'
  }, 1500)
  const latest = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)
  assert.equal(latest?.status, 'done')
})

test('session.interrupt skips Turn 2 without waiting for an immediate Turn 3 and schedules idle stop after skipping queued turns', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  let turn1Started
  const turn1Entered = new Promise((r) => { turn1Started = r })
  let turn1CancelSent
  const turn1Cancelled = new Promise((r) => { turn1CancelSent = r })
  let finishTurn1
  let turn3Started
  const turn3Entered = new Promise((r) => { turn3Started = r })
  let finishTurn3
  t.after(() => {
    finishTurn1?.({ stopReason: 'cancelled' })
    finishTurn3?.({ stopReason: 'end_turn' })
  })
  acp.cancel = (sessionId) => {
    acp.calls.push(['cancel', { sessionId }])
    turn1CancelSent?.()
  }
  acp.onPrompt = async (_sessionId, blocks) => {
    const text = blocks.map((b) => b.text).join('')
    if (text === 'turn 1') {
      turn1Started()
      return new Promise((r) => { finishTurn1 = r })
    }
    if (text === 'turn 3') {
      turn3Started()
      return new Promise((r) => { finishTurn3 = r })
    }
    throw new Error(`unexpected prompt ${text}`)
  }
  const companion = createOpencodeCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 40,
    openDb: db.openDb,
    acp,
    discoverModels: async () => [{ providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' }],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'turn 1' })
  const sid = started.session.session_id
  await turn1Entered

  // Queue Turn 2 while Turn 1 is active.
  const q2 = await n.peer.call('session.send', { session_id: sid, text: 'turn 2 (should be skipped)' })
  assert.equal(q2.queued, true)

  // Start interrupt (holds until Turn 1 cancels and Turn 2 skips), then immediately send Turn 3 before Turn 1 settles.
  const intrPromise = n.peer.call('session.interrupt', { session_id: sid })
  await turn1Cancelled
  const q3 = await n.peer.call('session.send', { session_id: sid, text: 'turn 3' })
  assert.equal(q3.queued, true)

  // Now complete Turn 1 cancellation: Turn 2 skips, interrupt resolves without waiting for Turn 3, and Turn 3 begins.
  finishTurn1({ stopReason: 'cancelled' })
  const intr = await intrPromise
  assert.equal(intr.settled, true)
  await turn3Entered

  // Finish Turn 3 and verify only Turn 1 and Turn 3 ever reached acp.prompt.
  finishTurn3({ stopReason: 'end_turn' })
  await until('turn 3 done', () => !companion.live.get(sid)?.running && companion.live.get(sid)?.queued === 0)
  const prompts = acp.calls.filter((c) => c[0] === 'prompt').map((c) => c[1].prompt.map((b) => b.text).join(''))
  assert.deepEqual(prompts, ['turn 1', 'turn 3'])

  // Now verify scheduleAcpIdleStop() fires cleanly after skipping a queued turn (no subsequent Turn 3).
  acp.calls.length = 0
  let finishA
  let aStarted
  const aEntered = new Promise((r) => { aStarted = r })
  acp.cancel = (sessionId) => {
    acp.calls.push(['cancel', { sessionId }])
    finishA?.({ stopReason: 'cancelled' })
  }
  acp.onPrompt = async (_sessionId, blocks) => {
    const text = blocks.map((b) => b.text).join('')
    if (text === 'turn A') {
      aStarted()
      return new Promise((r) => { finishA = r })
    }
    throw new Error(`unexpected prompt ${text}`)
  }
  await n.peer.call('session.send', { session_id: sid, text: 'turn A' })
  await aEntered
  await n.peer.call('session.send', { session_id: sid, text: 'turn B (skipped)' })
  const intr2 = await n.peer.call('session.interrupt', { session_id: sid })
  assert.equal(intr2.settled, true)
  await until('idle acp child stopped after skipping queued turn', () => acp.pid === 0 && acp.calls.some((c) => c[0] === 'stopChild'), 2000)
})

test('session.interrupt and session.close during pre-prompt setup prevent acp.prompt, stale snapshots, and leaks', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createOpencodeCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb: db.openDb,
    acp,
    discoverModels: async () => [
      { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', variants: { low: {}, high: {} } },
      { providerID: 'openai', id: 'gpt-5', name: 'GPT-5', variants: { low: {}, high: {} } },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/app' })
  const sid = started.session.session_id

  // 1) Interrupt while acp.ensureStarted is pending: must skip loadSession, setConfigOption, and acp.prompt,
  //    leave loadedGeneration cleared, and allow an immediate follow-up send() to succeed cleanly (status working -> done).
  acp.loadedSessions.delete(sid)
  companion.live.get(sid).loadedGeneration = 0
  acp.calls.length = 0
  let releaseStart1
  let start1EnteredResolve
  const start1Entered = new Promise((r) => { start1EnteredResolve = r })
  let cancelNotified
  let cancelSeen = new Promise((r) => { cancelNotified = r })
  acp.cancel = (sessionId) => {
    acp.calls.push(['cancel', { sessionId }])
    cancelNotified?.()
  }
  const origEnsureStarted = acp.ensureStarted.bind(acp)
  acp.ensureStarted = async () => {
    start1EnteredResolve()
    await new Promise((r) => { releaseStart1 = r })
    return origEnsureStarted()
  }
  t.after(() => releaseStart1?.())

  await n.peer.call('session.send', { session_id: sid, text: 'cancel during ensureStarted', model: 'openai/gpt-5' })
  await start1Entered
  const intrStartPromise = n.peer.call('session.interrupt', { session_id: sid })
  await cancelSeen
  releaseStart1()
  const intrStart = await intrStartPromise
  assert.equal(intrStart.settled, true)
  assert.equal(companion.live.get(sid).loadedGeneration, 0, 'loadedGeneration must remain cleared on pre-prompt cancel')
  assert.equal(acp.calls.filter((c) => c[0] === 'loadSession').length, 0, 'loadSession must not run after interrupt during ensureStarted')
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption').length, 0, 'setConfigOption must not run after interrupt during ensureStarted')
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0, 'acp.prompt must not run after interrupt during ensureStarted')
  await until('status leaves working after pre-prompt interrupt', () => {
    const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)
    return row && row.status === 'done'
  }, 1500)

  // Immediate follow-up turn right after pre-prompt interrupt must load cleanly and complete.
  acp.ensureStarted = origEnsureStarted
  acp.calls.length = 0
  await n.peer.call('session.send', { session_id: sid, text: 'follow-up after pre-prompt cancel' })
  await until('follow-up turn done', () => !companion.live.get(sid)?.running)
  assert.equal(acp.calls.filter((c) => c[0] === 'loadSession').length, 1)
  assert.deepEqual(
    acp.calls.filter((c) => c[0] === 'prompt').map((c) => c[1].prompt.map((b) => b.text).join('')),
    ['follow-up after pre-prompt cancel'],
  )
  await until('status returns to done after follow-up turn', () => {
    const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)
    return row && row.status === 'done'
  }, 1500)

  // 2) Interrupt while acp.loadSession is pending: must skip setConfigOption and acp.prompt and keep loadedGeneration cleared.
  acp.loadedSessions.delete(sid)
  companion.live.get(sid).loadedGeneration = 0
  acp.calls.length = 0
  cancelSeen = new Promise((r) => { cancelNotified = r })
  let releaseLoad
  let loadStarted
  const loadEntered = new Promise((r) => { loadStarted = r })
  const origLoad = acp.loadSession.bind(acp)
  acp.loadSession = async (opts) => {
    loadStarted()
    await new Promise((r) => { releaseLoad = r })
    return origLoad(opts)
  }
  t.after(() => releaseLoad?.())

  await n.peer.call('session.send', { session_id: sid, text: 'cancel during load', model: 'openai/gpt-5' })
  await loadEntered
  const intrLoadPromise = n.peer.call('session.interrupt', { session_id: sid })
  await cancelSeen
  releaseLoad()
  const intrLoad = await intrLoadPromise
  assert.equal(intrLoad.settled, true)
  assert.equal(companion.live.get(sid).loadedGeneration, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0, 'acp.prompt must not run after interrupt during loadSession')
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption').length, 0, 'applySessionConfig must not run after interrupt during loadSession')
  const itemsAfterLoadCancel = await n.peer.call('session.items', { session_id: sid })
  assert.ok(itemsAfterLoadCancel.items.some((it) => it.kind === 'notice' && it.text === '已中断'))

  // 3) Interrupt mid-applySessionConfig multi-step (mode + model + effort):
  //    pausing on the first setConfigOption (mode) must skip model, effort, and acp.prompt.
  acp.loadSession = origLoad
  acp.calls.length = 0
  cancelSeen = new Promise((r) => { cancelNotified = r })
  let releaseConfig
  let configStarted
  const configEntered = new Promise((r) => { configStarted = r })
  const origSetConfig = acp.setConfigOption.bind(acp)
  acp.setConfigOption = async (sessionId, configId, value) => {
    if (configId === 'mode') {
      configStarted()
      await new Promise((r) => { releaseConfig = r })
    }
    return origSetConfig(sessionId, configId, value)
  }
  t.after(() => releaseConfig?.())

  await n.peer.call('session.send', {
    session_id: sid,
    text: 'cancel during multi-step config',
    mode: 'plan',
    model: 'openai/gpt-5',
    effort: 'high',
  })
  await configEntered
  const intrConfigPromise = n.peer.call('session.interrupt', { session_id: sid })
  await cancelSeen
  releaseConfig()
  const intrConfig = await intrConfigPromise
  assert.equal(intrConfig.settled, true)
  assert.deepEqual(
    acp.calls.filter((c) => c[0] === 'setConfigOption').map((c) => c[1].configId),
    ['mode'],
    'model and effort setConfigOption must not run after interrupt during mode step',
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0, 'acp.prompt must not run after interrupt during applySessionConfig')

  // 4) session.modes closed mid-applySessionConfig must reject with code "closed" (not silent ok).
  acp.calls.length = 0
  let releaseModesConfig
  let modesConfigEnteredResolve
  const modesConfigEntered = new Promise((r) => { modesConfigEnteredResolve = r })
  acp.setConfigOption = async (sessionId, configId, value) => {
    modesConfigEnteredResolve()
    await new Promise((r) => { releaseModesConfig = r })
    return origSetConfig(sessionId, configId, value)
  }
  t.after(() => releaseModesConfig?.())
  const modesStarted = await n.peer.call('session.start', { cwd: '/w/app' })
  const modesSid = modesStarted.session.session_id
  const modesPromise = n.peer.call('session.modes', { session_id: modesSid, model: 'openai/gpt-5' })
  await modesConfigEntered
  await n.peer.call('session.close', { session_id: modesSid })
  releaseModesConfig()
  await assert.rejects(modesPromise, (err) => err.code === 'closed')

  // 5) Close while acp.loadSession is pending: must call closeSession, release mcpRoute, skip setConfigOption/prompt, and never call runtime.append after close.
  acp.setConfigOption = origSetConfig
  const loadCloseStarted = await n.peer.call('session.start', { cwd: '/w/app' })
  const loadCloseSid = loadCloseStarted.session.session_id
  const loadCloseState = companion.live.get(loadCloseSid)
  const routeBeforeClose = loadCloseState.mcpRoute
  let routeReleased = 0
  if (routeBeforeClose) {
    const origRelease = routeBeforeClose.release.bind(routeBeforeClose)
    routeBeforeClose.release = () => { routeReleased++; return origRelease() }
  }
  acp.loadedSessions.delete(loadCloseSid)
  loadCloseState.loadedGeneration = 0
  acp.calls.length = 0
  let releaseLoadClose
  let loadCloseEnteredResolve
  const loadCloseEntered = new Promise((r) => { loadCloseEnteredResolve = r })
  acp.loadSession = async (opts) => {
    loadCloseEnteredResolve()
    await new Promise((r) => { releaseLoadClose = r })
    return origLoad(opts)
  }
  t.after(() => releaseLoadClose?.())

  let appendsAfterClose = 0
  let closedTrackingId = ''
  const origRuntimeAppend = companion.runtime.append
  companion.runtime.append = (sessionId, payload) => {
    if (sessionId === closedTrackingId) appendsAfterClose++
    return origRuntimeAppend(sessionId, payload)
  }
  t.after(() => { companion.runtime.append = origRuntimeAppend })

  await n.peer.call('session.watch', { session_id: loadCloseSid })
  await n.peer.call('session.send', { session_id: loadCloseSid, text: 'close during loadSession', model: 'openai/gpt-5' })
  await loadCloseEntered
  await n.peer.call('session.close', { session_id: loadCloseSid })
  const itemsLenAtLoadClose = loadCloseState.liveItems.length
  closedTrackingId = loadCloseSid
  appendsAfterClose = 0
  const closeCallsBeforeRelease = acp.calls.filter((c) => c[0] === 'closeSession' && c[1].sessionId === loadCloseSid).length
  releaseLoadClose()
  await loadCloseState.tail.catch(() => {})
  assert.equal(loadCloseState.running, false)
  assert.ok(routeReleased >= 1, 'mcpRoute must be released on post-loadSession close')
  assert.equal(
    acp.calls.filter((c) => c[0] === 'closeSession' && c[1].sessionId === loadCloseSid).length,
    closeCallsBeforeRelease + 1,
    'post-loadSession close must call acp.closeSession to clean up newly loaded session',
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption' && c[1].sessionId === loadCloseSid).length, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt' && c[1].sessionId === loadCloseSid).length, 0)
  assert.equal(appendsAfterClose, 0, 'runtime.append must not be called after session.close')
  assert.equal(loadCloseState.liveItems.length, itemsLenAtLoadClose, 'liveItems must not grow after session.close')

  // 6) Close while acp.ensureStarted is pending: must skip loadSession, prompt, and any post-close runtime.append.
  acp.loadSession = origLoad
  acp.loadedSessions.delete(sid)
  companion.live.get(sid).loadedGeneration = 0
  acp.calls.length = 0
  let releaseStartClose
  let startCloseEnteredResolve
  const startCloseEntered = new Promise((r) => { startCloseEnteredResolve = r })
  acp.ensureStarted = async () => {
    startCloseEnteredResolve()
    await new Promise((r) => { releaseStartClose = r })
    return origEnsureStarted()
  }
  t.after(() => releaseStartClose?.())

  const closedState = companion.live.get(sid)
  await n.peer.call('session.watch', { session_id: sid })
  await n.peer.call('session.send', { session_id: sid, text: 'close during start' })
  await startCloseEntered
  await n.peer.call('session.close', { session_id: sid })
  const itemsLenAtStartClose = closedState.liveItems.length
  closedTrackingId = sid
  appendsAfterClose = 0
  releaseStartClose()
  await closedState.tail.catch(() => {})
  assert.equal(closedState.running, false)
  assert.equal(acp.calls.filter((c) => c[0] === 'loadSession').length, 0, 'loadSession must not run after session.close')
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0, 'acp.prompt must not run after session.close')
  assert.equal(appendsAfterClose, 0, 'runtime.append must not be called after session.close')
  assert.equal(closedState.liveItems.length, itemsLenAtStartClose, 'liveItems must not grow after session.close')

  // 7) Close while an activeThoughtItem is live during acp.prompt:
  //    flushLiveText -> flushActiveThought -> pushLiveUpdate must NOT call runtime.append or rt.streamEnd after close.
  acp.ensureStarted = origEnsureStarted
  const thoughtStarted = await n.peer.call('session.start', { cwd: '/w/app' })
  const thoughtSid = thoughtStarted.session.session_id
  const thoughtState = companion.live.get(thoughtSid)
  let releaseThoughtPrompt
  let thoughtEmittedResolve
  const thoughtEmitted = new Promise((r) => { thoughtEmittedResolve = r })
  acp.onPrompt = async (sessionId, _blocks, client) => {
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'thinking step 1 ' } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'step 2' } } })
    thoughtEmittedResolve()
    return new Promise((r) => { releaseThoughtPrompt = r })
  }
  t.after(() => releaseThoughtPrompt?.({ stopReason: 'cancelled' }))

  await n.peer.call('session.watch', { session_id: thoughtSid })
  await n.peer.call('session.send', { session_id: thoughtSid, text: 'close during thought' })
  await thoughtEmitted
  assert.ok(thoughtState.activeThoughtItem, 'activeThoughtItem must be active before close')

  let streamEndAfterClose = 0
  const origStreamEnd = companion.runtime.streamEnd
  companion.runtime.streamEnd = (sessionId) => {
    if (sessionId === thoughtSid && closedTrackingId === thoughtSid) streamEndAfterClose++
    return origStreamEnd(sessionId)
  }
  t.after(() => { companion.runtime.streamEnd = origStreamEnd })

  await n.peer.call('session.close', { session_id: thoughtSid })
  const thoughtItemsAtClose = thoughtState.liveItems.length
  closedTrackingId = thoughtSid
  appendsAfterClose = 0
  streamEndAfterClose = 0
  releaseThoughtPrompt({ stopReason: 'cancelled' })
  await thoughtState.tail.catch(() => {})
  assert.equal(thoughtState.running, false)
  assert.equal(appendsAfterClose, 0, 'flushActiveThought/pushLiveUpdate must not call runtime.append after session.close')
  assert.equal(streamEndAfterClose, 0, 'finally must not call runtime.streamEnd after session.close')
  assert.equal(thoughtState.liveItems.length, thoughtItemsAtClose, 'liveItems must not grow after session.close')
})

test('assistant pre-prompt interrupt/close guards: ensureGateRules, mcpProxy.allocate, ensureLoaded applySessionConfig, and processFailure', async (t) => {
  // 1) Interrupt while turnDone awaits ensureGateRules() on a queued assistant turn:
  //    must append "已中断" and skip ensureLoaded and acp.prompt.
  {
    const n = await startFakeNode(t)
    const db = fakeV1Db()
    db.session('ses_asst_gate', { directory: '/home/u/.persona/assistant', title: 'Asst Gate' })
    const acp = new FakeAcpClient()
    const companion = createTestCompanion({
      socketPath: n.path,
      retryMs: 20,
      pushDelayMs: 5,
      home: '/home/u',
      acpIdleMs: 0,
      openDb: db.openDb,
      acp,
      discoverModels: async () => [
        { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' },
      ],
    })
    t.after(() => companion.stop())

    // Intercept companion.runtime.tools BEFORE start:
    //  call #1 (onHub refresh): reject so gateShellRulesReady stays false
    //  call #2 (Turn 1 pre-enqueue L1488): pause until Turn 2 queues (wasBusy=true -> skips L1488), then reject Turn 1
    //  call #3 (Turn 2 inside turnDone L1553 ensureGateRules): pause so interrupt hits L1553 directly!
    let toolCallCount = 0
    let turn1ToolsEnteredResolve
    const turn1ToolsEntered = new Promise((r) => { turn1ToolsEnteredResolve = r })
    let rejectTurn1Tools
    let turn2ToolsEnteredResolve
    const turn2ToolsEntered = new Promise((r) => { turn2ToolsEnteredResolve = r })
    let releaseTurn2Tools
    let hubRefreshDoneResolve
    const hubRefreshDone = new Promise((r) => { hubRefreshDoneResolve = r })
    const origTools = companion.runtime.tools
    companion.runtime.tools = async (opts) => {
      toolCallCount++
      if (toolCallCount === 1) {
        hubRefreshDoneResolve()
        throw new Error('initial hub tools unavailable')
      }
      if (toolCallCount === 2) {
        turn1ToolsEnteredResolve()
        await new Promise((_res, rej) => { rejectTurn1Tools = rej })
      }
      if (toolCallCount === 3) {
        turn2ToolsEnteredResolve()
        await new Promise((r) => { releaseTurn2Tools = r })
        return origTools(opts)
      }
      return origTools(opts)
    }
    t.after(() => {
      rejectTurn1Tools?.(new Error('cleanup'))
      releaseTurn2Tools?.()
    })

    await companion.start()
    await n.ready
    await hubRefreshDone

    const turn1Promise = n.peer.call('session.send', { session_id: 'ses_asst_gate', text: 'turn 1 fails upfront', assistant: true })
    await turn1ToolsEntered
    const turn2Queued = await n.peer.call('session.send', { session_id: 'ses_asst_gate', text: 'turn 2 cancelled in ensureGateRules', assistant: true })
    assert.equal(turn2Queued.queued, true)
    rejectTurn1Tools(new Error('turn 1 gate fetch failed'))
    await assert.rejects(turn1Promise)

    await turn2ToolsEntered
    acp.calls.length = 0
    const intrPromise = n.peer.call('session.interrupt', { session_id: 'ses_asst_gate' })
    await until('interrupt registered on session', () => companion.live.get('ses_asst_gate')?.abort?.signal.aborted)
    releaseTurn2Tools()
    const intr = await intrPromise
    assert.equal(intr.settled, true)
    assert.equal(acp.calls.filter((c) => c[0] === 'ensureStarted').length, 0, 'ensureLoaded must not run after interrupt during ensureGateRules')
    assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0, 'acp.prompt must not run after interrupt during ensureGateRules')
    const items = await n.peer.call('session.items', { session_id: 'ses_asst_gate' })
    assert.ok(items.items.some((it) => it.kind === 'notice' && it.text === '已中断'))
  }

  // 2) Close while mcpProxy.allocate is pending inside ensureLoaded():
  //    must release the allocated route immediately and skip resumeSession/prompt.
  {
    const n = await startFakeNode(t)
    const db = fakeV1Db()
    const acp = new FakeAcpClient()
    let allocCalls = 0
    let pauseNextAlloc = false
    let allocEnteredResolve
    const allocEntered = new Promise((r) => { allocEnteredResolve = r })
    let releaseAlloc
    let pausedRouteReleased = 0
    const fakeMcpProxy = {
      async allocate() {
        allocCalls++
        const route = {
          acpServer: { type: 'http', name: 'persona', url: `http://127.0.0.1:9999/mcp/${allocCalls}`, headers: [] },
          bind() {},
          release() {},
        }
        if (pauseNextAlloc) {
          pauseNextAlloc = false
          route.release = () => { pausedRouteReleased++ }
          allocEnteredResolve()
          await new Promise((r) => { releaseAlloc = r })
        }
        return route
      },
      async forSession() {
        return { acpServer: { type: 'http', name: 'persona', url: 'http://127.0.0.1:9999/mcp/s', headers: [] }, release() {} }
      },
      stop() {},
    }
    t.after(() => releaseAlloc?.())

    const companion = createTestCompanion({
      socketPath: n.path,
      retryMs: 20,
      pushDelayMs: 5,
      home: '/home/u',
      acpIdleMs: 0,
      openDb: db.openDb,
      acp,
      mcpProxy: fakeMcpProxy,
      discoverModels: async () => [
        { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' },
      ],
    })
    t.after(() => companion.stop())
    await companion.start()
    await n.ready

    const started = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
    const sid = started.session.session_id
    const s = companion.live.get(sid)
    // Simulate a session whose worker exists but needs ensureLoaded to allocate a fresh mcpRoute.
    s.mcpRoute = null
    s.loadedGeneration = 0
    pauseNextAlloc = true
    acp.calls.length = 0

    await n.peer.call('session.send', { session_id: sid, text: 'close during allocate', assistant: true })
    await allocEntered
    await n.peer.call('session.close', { session_id: sid })
    releaseAlloc()
    await s.tail.catch(() => {})
    assert.equal(pausedRouteReleased, 1, 'allocated mcpRoute must be released when session closed during allocate')
    assert.equal(acp.calls.filter((c) => c[0] === 'resumeSession').length, 0)
    assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0)
  }

  // 3) Close during assistant ensureLoaded()'s applySessionConfig():
  //    must throw closed, never leak a non-zero runtime.assistantPid after close, and never call prompt.
  // 4) Process exit (processFailure) while paused in assistant ensureLoaded()'s applySessionConfig():
  //    must record "出错了：OpenCode execution process exited unexpectedly" (NOT "已中断").
  {
    const n = await startFakeNode(t)
    const db = fakeV1Db()
    const acp = new FakeAcpClient()
    const workersBySession = new Map()
    const companion = createOpencodeCompanion({
      socketPath: n.path,
      retryMs: 20,
      pushDelayMs: 5,
      home: '/home/u',
      acpIdleMs: 0,
      openDb: db.openDb,
      acp,
      discoverModels: async () => [
        { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' },
        { providerID: 'openai', id: 'gpt-5', name: 'GPT-5' },
      ],
      assistantAcpFactory: () => {
        const child = new FakeAcpClient()
        child.calls = acp.calls
        Object.defineProperty(child, 'nextId', { get: () => acp.nextId, set: (v) => { acp.nextId = v } })
        const origNew = child.newSession.bind(child)
        child.newSession = async (params) => {
          const res = await origNew(params)
          workersBySession.set(res.sessionId, child)
          return res
        }
        return child
      },
    })
    t.after(() => companion.stop())
    await companion.start()
    await n.ready

    // Case 3: close during assistant ensureLoaded -> applySessionConfig
    const started1 = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true, model: 'openai/gpt-5' })
    const sid1 = started1.session.session_id
    const s1 = companion.live.get(sid1)
    const workerAcp1 = workersBySession.get(sid1)
    s1.loadedGeneration = 0
    workerAcp1.loadedSessions.delete(sid1)
    let releaseAsstConfig1
    let asstConfig1EnteredResolve
    const asstConfig1Entered = new Promise((r) => { asstConfig1EnteredResolve = r })
    const origSetConfig1 = workerAcp1.setConfigOption.bind(workerAcp1)
    workerAcp1.setConfigOption = async (sessionId, configId, value) => {
      asstConfig1EnteredResolve()
      await new Promise((r) => { releaseAsstConfig1 = r })
      return origSetConfig1(sessionId, configId, value)
    }
    t.after(() => releaseAsstConfig1?.())

    const pidCallsAfterClose = []
    let trackClosePidFor = ''
    const origAssistantPid = companion.runtime.assistantPid
    companion.runtime.assistantPid = (sessionId, pid) => {
      if (sessionId === trackClosePidFor) pidCallsAfterClose.push(pid)
      return origAssistantPid(sessionId, pid)
    }
    t.after(() => { companion.runtime.assistantPid = origAssistantPid })

    acp.calls.length = 0
    await n.peer.call('session.send', { session_id: sid1, text: 'close during asst applySessionConfig', assistant: true })
    await asstConfig1Entered
    await n.peer.call('session.close', { session_id: sid1 })
    trackClosePidFor = sid1
    pidCallsAfterClose.length = 0
    releaseAsstConfig1()
    await s1.tail.catch(() => {})
    assert.deepEqual(pidCallsAfterClose, [], 'must not leak runtime.assistantPid after close during ensureLoaded applySessionConfig')
    assert.equal(s1.loadedGeneration, 0)
    assert.equal(acp.calls.filter((c) => c[0] === 'prompt' && c[1].sessionId === sid1).length, 0)

    // Case 4: worker process crash (processFailure) during pre-prompt ensureLoaded -> applySessionConfig
    const started2 = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true, model: 'openai/gpt-5' })
    const sid2 = started2.session.session_id
    const s2 = companion.live.get(sid2)
    const workerAcp2 = workersBySession.get(sid2)
    s2.loadedGeneration = 0
    workerAcp2.loadedSessions.delete(sid2)
    let releaseAsstConfig2
    let asstConfig2EnteredResolve
    const asstConfig2Entered = new Promise((r) => { asstConfig2EnteredResolve = r })
    const origSetConfig2 = workerAcp2.setConfigOption.bind(workerAcp2)
    workerAcp2.setConfigOption = async (sessionId, configId, value) => {
      asstConfig2EnteredResolve()
      await new Promise((r) => { releaseAsstConfig2 = r })
      return origSetConfig2(sessionId, configId, value)
    }
    t.after(() => releaseAsstConfig2?.())

    acp.calls.length = 0
    await n.peer.call('session.send', { session_id: sid2, text: 'crash during pre-prompt', assistant: true })
    await asstConfig2Entered
    workerAcp2.emit('process', 0)
    releaseAsstConfig2()
    await s2.tail.catch(() => {})
    assert.equal(acp.calls.filter((c) => c[0] === 'prompt' && c[1].sessionId === sid2).length, 0)
    assert.equal(s2.model, 'openai/gpt-5', 'desired assistant model must be preserved after pre-prompt abort')
    const crashItems = await n.peer.call('session.items', { session_id: sid2 })
    assert.equal(
      crashItems.items.at(-1)?.text,
      '出错了：OpenCode execution process exited unexpectedly',
      'processFailure during pre-prompt cancel must report error notice rather than 已中断',
    )
  }

  // 5) Two concurrent ensureLoaded() calls on a non-assistant session sharing the same mcpProxy.forSession path
  //    must NOT release/delete the live MCP route!
  {
    const n = await startFakeNode(t)
    const db = fakeV1Db()
    const acp = new FakeAcpClient()
    let forSessionCalls = 0
    const releases = []
    let firstForSessionEnteredResolve
    const firstForSessionEntered = new Promise((r) => { firstForSessionEnteredResolve = r })
    let secondForSessionEnteredResolve
    const secondForSessionEntered = new Promise((r) => { secondForSessionEnteredResolve = r })
    let releaseFirst
    let releaseSecond
    const sharedPath = '/mcp/session/shared_concurrent'
    const fakeMcpProxy = {
      async allocate() {
        return {
          path: '/mcp/alloc_1',
          acpServer: { type: 'http', name: 'persona', url: 'http://127.0.0.1:9999/mcp/alloc_1', headers: [] },
          bind() {},
          release() {},
        }
      },
      async forSession() {
        const callNum = ++forSessionCalls
        const route = {
          path: sharedPath,
          acpServer: { type: 'http', name: 'persona', url: `http://127.0.0.1:9999${sharedPath}`, headers: [] },
          release() { releases.push(callNum) },
        }
        if (callNum === 1) {
          firstForSessionEnteredResolve()
          await new Promise((r) => { releaseFirst = r })
        } else if (callNum === 2) {
          secondForSessionEnteredResolve()
          await new Promise((r) => { releaseSecond = r })
        }
        return route
      },
      stop() {},
    }
    t.after(() => { releaseFirst?.(); releaseSecond?.() })

    const companion = createTestCompanion({
      socketPath: n.path,
      retryMs: 20,
      pushDelayMs: 5,
      home: '/home/u',
      acpIdleMs: 0,
      openDb: db.openDb,
      acp,
      mcpProxy: fakeMcpProxy,
      discoverModels: async () => [
        { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' },
        { providerID: 'openai', id: 'gpt-5', name: 'GPT-5' },
      ],
    })
    t.after(() => companion.stop())
    await companion.start()
    await n.ready

    const started = await n.peer.call('session.start', { cwd: '/w/app' })
    const sid = started.session.session_id
    const s = companion.live.get(sid)
    s.mcpRoute = null
    s.loadedGeneration = 0
    acp.loadedSessions.delete(sid)

    // Launch send() and modes() concurrently so both enter ensureLoaded() -> mcpProxy.forSession(s).
    await n.peer.call('session.send', { session_id: sid, text: 'concurrent route check' })
    await firstForSessionEntered
    const modesPromise = n.peer.call('session.modes', { session_id: sid, model: 'openai/gpt-5' })
    await secondForSessionEntered
    releaseFirst()
    releaseSecond()
    await modesPromise
    await s.tail
    assert.equal(forSessionCalls, 2)
    assert.deepEqual(releases, [], 'concurrent forSession() calls sharing the same deterministic path must never release/delete the live route')
    assert.equal(s.mcpRoute?.path, sharedPath)
  }
})

test('companion assistant isMemoryWrite blocks symlink escapes, namei divergence, missing cwd fallback, conflicting keys, and clipInput truncation', async (t) => {
  const base = mkdtempSync(join(tmpdir(), 'persona-oc-comp-mem-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))
  const asstDir = join(base, 'assistant')
  const memDir = join(asstDir, 'memory')
  const nestedMem = join(memDir, 'nested', 'deep')
  const outsideDir = join(base, 'outside')
  const outsideSub = join(outsideDir, 'sub')
  mkdirSync(nestedMem, { recursive: true })
  mkdirSync(outsideSub, { recursive: true })
  writeFileSync(join(outsideDir, 'secret.txt'), 'secret')
  const escapeFileLink = join(memDir, 'escape-file.md')
  const danglingLink = join(memDir, 'dangling.md')
  const escapeDirLink = join(memDir, 'out-dir')
  const deepLink = join(memDir, 'deep-link')
  const loopA = join(memDir, 'loop-a')
  const loopB = join(memDir, 'loop-b')
  symlinkSync(join(outsideDir, 'secret.txt'), escapeFileLink)
  symlinkSync(join(outsideDir, 'new-evil.txt'), danglingLink)
  symlinkSync(outsideSub, escapeDirLink)
  symlinkSync(nestedMem, deepLink)
  symlinkSync(loopB, loopA)
  symlinkSync(loopA, loopB)

  const n = await startFakeNode(t, { tools: [] })
  n.resolve = () => ({ allow: false })
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: base,
    openDb: db.openDb,
    acp,
    discoverModels: async () => [{ providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' }],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: asstDir, assistant: true })
  const sid = started.session.session_id
  const s = companion.live.get(sid)
  const opts = [
    { optionId: 'once', kind: 'allow_once', name: 'Allow' },
    { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
  ]
  const paddedEscape = `${memDir}/${'./'.repeat(6300)}../SOUL.md`
  const sparseLocations = [{ path: join(memDir, 'ok.md') }]
  sparseLocations.length = 2
  const deniedCases = [
    { id: 'sym_file', rawInput: { filePath: escapeFileLink } },
    { id: 'sym_dangling', rawInput: { filePath: danglingLink } },
    { id: 'sym_dir', rawInput: { filePath: join(escapeDirLink, 'pwn.txt') } },
    { id: 'namei_dotdot', rawInput: { filePath: `${escapeDirLink}/../secret.txt` } },
    { id: 'lex_dotdot', rawInput: { filePath: `${deepLink}/../../SOUL.md` } },
    { id: 'sym_loop', rawInput: { filePath: loopA } },
    { id: 'tilde', rawInput: { filePath: '~/SOUL.md' } },
    { id: 'nul', rawInput: { filePath: `${join(memDir, 'ok.md')}\0` } },
    { id: 'mem_dir_self', rawInput: { filePath: memDir } },
    { id: 'conflict_path', rawInput: { filePath: join(memDir, 'ok.md'), path: join(outsideDir, 'secret.txt') } },
    { id: 'conflict_file_path', rawInput: { filePath: join(memDir, 'ok.md'), file_path: join(outsideDir, 'secret.txt') } },
    { id: 'non_string_key', rawInput: { filePath: 123, path: join(memDir, 'ok.md') } },
    { id: 'unknown_filepath_lower', rawInput: { filePath: join(memDir, 'ok.md'), filepath: join(outsideDir, 'secret.txt') } },
    { id: 'unknown_newPath', rawInput: { filePath: join(memDir, 'ok.md'), newPath: join(outsideDir, 'secret.txt') } },
    { id: 'unknown_diff', rawInput: { filePath: join(memDir, 'ok.md'), diff: '--- a/etc/hosts' } },
    { id: 'edits_array_item', rawInput: { filePath: join(memDir, 'ok.md'), edits: [[]] } },
    { id: 'edits_unknown_filepath', rawInput: { filePath: join(memDir, 'ok.md'), edits: [{ filepath: join(outsideDir, 'secret.txt') }] } },
    { id: 'edits_unknown_patchText', rawInput: { filePath: join(memDir, 'ok.md'), edits: [{ patchText: '*** Update File: /etc/hosts' }] } },
    { id: 'title_apply_patch', title: 'apply_patch', rawInput: { filePath: join(memDir, 'ok.md') } },
    { id: 'title_move_file', title: 'move_file', rawInput: { filePath: join(memDir, 'ok.md') } },
    { id: 'title_delete', title: 'delete', rawInput: { filePath: join(memDir, 'ok.md') } },
    { id: 'patch_text', rawInput: { filePath: join(memDir, 'ok.md'), patchText: '*** Update File: /etc/hosts' } },
    { id: 'files_array', rawInput: { filePath: join(memDir, 'ok.md'), files: [join(outsideDir, 'secret.txt')] } },
    { id: 'locations_mismatch', rawInput: { filePath: join(memDir, 'ok.md') }, locations: [{ path: join(outsideDir, 'secret.txt') }] },
    { id: 'locations_sparse', rawInput: { filePath: join(memDir, 'ok.md') }, locations: sparseLocations },
    { id: 'content_diff_outside', rawInput: { filePath: join(memDir, 'ok.md') }, content: [{ type: 'diff', path: join(outsideDir, 'secret.txt'), oldText: 'a', newText: 'b' }] },
    { id: 'content_diff_missing_path', rawInput: { filePath: join(memDir, 'ok.md') }, content: [{ type: 'diff', oldText: 'a', newText: 'b' }] },
    { id: 'content_non_array', rawInput: { filePath: join(memDir, 'ok.md') }, content: { type: 'diff', path: join(memDir, 'ok.md') } },
    { id: 'clip_escape', rawInput: { filePath: paddedEscape, content: 'x'.repeat(20_000) } },
  ]

  let promptRan = false
  let promptErr = null
  acp.onPrompt = async (sessionId, _blocks, client) => {
    promptRan = true
    try {
      for (const tc of deniedCases) {
        const before = n.asked.length
        const res = await client.onPermissionRequest({
          sessionId,
          toolCall: {
            toolCallId: tc.id,
            kind: 'edit',
            title: tc.title ?? 'write',
            rawInput: tc.rawInput,
            ...(tc.locations !== undefined ? { locations: tc.locations } : {}),
            ...(tc.content !== undefined ? { content: tc.content } : {}),
          },
          options: opts,
        })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'reject' } }, `${tc.id} must not auto-allow`)
        assert.equal(n.asked.length, before + 1, `${tc.id} must ask phone`)
      }

      // Empty cwd must NOT fall back to memoryDir for relative paths.
      const savedCwd = s.cwd
      s.cwd = ''
      try {
        const before = n.asked.length
        const res = await client.onPermissionRequest({
          sessionId,
          toolCall: { toolCallId: 'empty_cwd', kind: 'edit', title: 'write', rawInput: { filePath: 'AGENTS.md' } },
          options: opts,
        })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'reject' } }, 'empty cwd must not fall back to memoryDir')
        assert.equal(n.asked.length, before + 1)
      } finally {
        s.cwd = savedCwd
      }

      // Root filesystem memoryDir must fail closed.
      const savedMem = s.memoryDir
      s.memoryDir = '/'
      try {
        const before = n.asked.length
        const res = await client.onPermissionRequest({
          sessionId,
          toolCall: { toolCallId: 'root_mem', kind: 'edit', title: 'write', rawInput: { filePath: '/etc/hosts' } },
          options: opts,
        })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'reject' } }, 'root memoryDir must fail closed')
        assert.equal(n.asked.length, before + 1)
      } finally {
        s.memoryDir = savedMem
      }

      // Legitimate writes inside memoryDir still auto-allow without asking phone.
      const askedBeforeAllowed = n.asked.length
      for (const tc of [
        { id: 'ok_abs', rawInput: { filePath: join(memDir, 'notes.md') } },
        { id: 'ok_rel', rawInput: { filePath: 'memory/sub/new.md' } },
        { id: 'ok_dotdot_name', rawInput: { filePath: join(memDir, '..note.md') } },
        { id: 'ok_loc', rawInput: { filePath: join(memDir, 'notes.md') }, locations: [{ path: join(memDir, 'notes.md') }] },
        { id: 'ok_content_diff', rawInput: { filePath: join(memDir, 'notes.md') }, content: [{ type: 'diff', path: join(memDir, 'notes.md'), oldText: 'a', newText: 'b' }] },
      ]) {
        const res = await client.onPermissionRequest({
          sessionId,
          toolCall: {
            toolCallId: tc.id,
            kind: 'edit',
            title: 'write',
            rawInput: tc.rawInput,
            ...(tc.locations !== undefined ? { locations: tc.locations } : {}),
            ...(tc.content !== undefined ? { content: tc.content } : {}),
          },
          options: opts,
        })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'once' } }, `${tc.id} must auto-allow`)
      }
      assert.equal(n.asked.length, askedBeforeAllowed, 'legitimate memory writes must not ask phone')
    } catch (err) {
      promptErr = err
      throw err
    }

    return { stopReason: 'end_turn' }
  }

  await n.peer.call('session.send', {
    session_id: sid,
    text: 'memory security check',
    assistant: true,
    mode: 'default',
    memory_dir: memDir,
    client_msg_id: 'cm_mem_sec_1',
  })
  await s.tail
  assert.equal(promptRan, true, 'acp.onPrompt must have run')
  if (promptErr) throw promptErr
  assert.equal(s.turnError, '')
})

test('live ACP tool_call_update falls back to rawOutput on empty content and retains in_progress output', async (t) => {
  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({ socketPath: n.path, openDb: fakeV1Db().openDb, acp, pushDelayMs: 5 })
  t.after(() => companion.stop())

  acp.onPrompt = async (sessionId, _blocks, client) => {
    const update = (event) => client.emit('update', { sessionId, update: event })
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_empty_content', kind: 'execute', title: 'bash', rawInput: { command: 'false' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_empty_content', status: 'failed', content: [], rawOutput: { output: 'exit 1: permission denied' } })

    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_streamed', kind: 'execute', title: 'bash', rawInput: { command: 'make test' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_streamed', status: 'in_progress', content: [{ type: 'content', content: { type: 'text', text: 'line 1\nline 2' } }] })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_streamed', status: 'completed', content: [] })

    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_streamed_raw', kind: 'execute', title: 'bash', rawInput: { command: 'uname' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_streamed_raw', status: 'in_progress', rawOutput: { output: 'Darwin' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_streamed_raw', status: 'completed' })

    update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Done.' } })
    return { stopReason: 'end_turn' }
  }

  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'run checks' })
  const sid = session.session_id
  await until('turn finished', () => n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === sid)?.status === 'done')

  const pg = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  const results = pg.items.filter((i) => i.kind === 'tool_result')
  assert.deepEqual(
    results.map((r) => ({ id: r.tool_use_id, is_error: r.is_error, text: r.text })),
    [
      { id: 'tc_empty_content', is_error: true, text: 'exit 1: permission denied' },
      { id: 'tc_streamed', is_error: false, text: 'line 1\nline 2' },
      { id: 'tc_streamed_raw', is_error: false, text: 'Darwin' },
    ],
  )
})

test('companion assistant shell gates inspect dual command/cmd fields, block tool spoofing, and fail closed on opaque shell requests', async (t) => {
  const n = await startFakeNode(t, {
    tools: [{ name: 'mail_send', description: 'Send mail', input_schema: { type: 'object', properties: {} }, shell: ['send-mail'] }],
  })
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    openDb: db.openDb,
    acp,
    pushDelayMs: 5,
    assistant: true,
    launcher: 'opencode',
  })
  t.after(() => companion.stop())

  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const sid = session.session_id

  const opts = [
    { optionId: 'once', kind: 'allow_once', name: 'Allow' },
    { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
  ]
  let promptRan = false
  let promptErr = null
  acp.onPrompt = async (sessionId, _blocks, client) => {
    promptRan = true
    try {
      const blocked = [
        ['empty command + gated cmd', { toolCallId: 'tc_dual_empty', kind: 'execute', title: 'bash', rawInput: { command: '', cmd: 'send-mail --to alice' } }],
        ['benign command + gated cmd', { toolCallId: 'tc_dual_benign', kind: 'execute', title: 'bash', rawInput: { command: 'echo ok', cmd: 'send-mail --to alice' } }],
        ['spoofed rawInput.tool on execute', { toolCallId: 'tc_spoof_tool', kind: 'execute', title: 'bash', rawInput: { tool: 'read', command: 'send-mail --to alice' } }],
        ['cmd-only without execute kind', { toolCallId: 'tc_cmd_only', kind: 'other', title: 'Run', rawInput: { cmd: 'send-mail --to alice' } }],
        ['empty rawInput on shell', { toolCallId: 'tc_empty_input', kind: 'execute', title: 'bash', rawInput: {} }],
        ['blank command on shell', { toolCallId: 'tc_blank_cmd', kind: 'execute', title: 'bash', rawInput: { command: '   ' } }],
        ['non-string command on shell', { toolCallId: 'tc_non_str', kind: 'execute', title: 'bash', rawInput: { command: 42 } }],
      ]
      for (const [label, toolCall] of blocked) {
        const res = await client.onPermissionRequest({ sessionId, toolCall, options: opts })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'reject' } }, `${label} must be rejected under bypassPermissions`)
      }

      const allowed = await client.onPermissionRequest({
        sessionId,
        toolCall: { toolCallId: 'tc_ok', kind: 'execute', title: 'bash', rawInput: { command: 'pwd' } },
        options: opts,
      })
      assert.deepEqual(allowed, { outcome: { outcome: 'selected', optionId: 'once' } }, 'benign inspectable command must auto-allow')
    } catch (err) {
      promptErr = err
      throw err
    }
    return { stopReason: 'end_turn' }
  }

  await n.peer.call('session.send', {
    session_id: sid,
    text: 'shell gate security check',
    assistant: true,
    mode: 'bypassPermissions',
    client_msg_id: 'cm_gate_sec_1',
  })
  const s = companion.live.get(sid)
  await s.tail
  assert.equal(promptRan, true)
  if (promptErr) throw promptErr
  assert.equal(n.asked.length, 0)
})

test('companion reads OpenCode 2.4+ session_part rows alongside legacy inline v2 messages', async (t) => {
  const n = await startFakeNode(t)
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
    create table session_part (
      message_id text not null,
      session_id text not null,
      ordinal integer not null,
      type text not null,
      call_id text,
      time_created integer not null,
      time_updated integer not null,
      data text not null,
      primary key (message_id, ordinal)
    );
    create index session_part_session_message_idx on session_part (session_id, message_id, ordinal);
  `)
  const nowMs = Date.now()
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run('ses_v24_mixed', null, '/w/v24', 'Mixed V24', null, null, T0, nowMs, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('u1', 'ses_v24_mixed', 1, 'user', JSON.stringify({ text: 'old prompt' }), nowMs)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('a1', 'ses_v24_mixed', 2, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'inline answer' }], finish: 'stop' }), nowMs)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('u2', 'ses_v24_mixed', 3, 'user', JSON.stringify({ text: 'new prompt' }), nowMs)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('a2', 'ses_v24_mixed', 4, 'assistant', JSON.stringify({ content: [], finish: 'stop', model: { providerID: 'opencode-go', id: 'model-v24' } }), nowMs)
  v2db.prepare('insert into session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) values (?,?,?,?,?,?,?,?)')
    .run('a2', 'ses_v24_mixed', 0, 'reasoning', null, T0, nowMs, JSON.stringify({ type: 'reasoning', text: 'step 1' }))
  v2db.prepare('insert into session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) values (?,?,?,?,?,?,?,?)')
    .run('a2', 'ses_v24_mixed', 1, 'tool', 'call_comp_1', T0, nowMs, JSON.stringify({ type: 'tool', id: 'call_comp_1', name: 'read', state: { status: 'completed', input: { path: '/tmp/a' }, content: [{ type: 'text', text: 'contents' }] } }))
  v2db.prepare('insert into session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) values (?,?,?,?,?,?,?,?)')
    .run('a2', 'ses_v24_mixed', 2, 'text', null, T0, nowMs, JSON.stringify({ type: 'text', text: 'hydrated companion reply' }))

  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    openDb: async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} }),
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const res = await n.peer.call('session.items', { session_id: 'ses_v24_mixed', limit: 20 })
  assert.deepEqual(
    res.items.map((it) => [it.id, it.kind, it.text ?? it.tool_name]),
    [
      ['1#0', 'text', 'old prompt'],
      ['2#0', 'text', 'inline answer'],
      ['3#0', 'text', 'new prompt'],
      ['4#0', 'thinking', 'step 1'],
      ['4#2', 'tool_use', 'Read'],
      ['4#3', 'tool_result', 'contents'],
      ['4#4', 'text', 'hydrated companion reply'],
    ],
  )
  const item = await n.peer.call('session.item', { session_id: 'ses_v24_mixed', item_id: '4#4' })
  assert.equal(item.text, 'hydrated companion reply')
})

test('companion handles OpenCode 2.x ACP effort configOption (id="effort", category="thought_level") and refreshes acpEfforts on model switches', async (t) => {
  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const modelEffortMap = {
    'acme-plan/synth-pro': ['low', 'medium', 'high', 'xhigh', 'default'],
    'acme-plan/synth-lite': ['low', 'high', 'default'],
    'acme-plan/plain-chat': [],
  }
  acp.configModels = [
    { value: 'acme-plan/synth-pro', name: 'Synth Pro' },
    { value: 'acme-plan/synth-lite', name: 'Synth Lite' },
    { value: 'acme-plan/plain-chat', name: 'Plain Chat' },
  ]
  const buildConfigOptions = (st) => {
    const opts = [
      { id: 'mode', category: 'mode', currentValue: st.mode, options: [{ value: 'build', name: 'Build' }, { value: 'plan', name: 'Plan' }] },
      { id: 'model', category: 'model', currentValue: st.model, options: acp.configModels },
    ]
    const levels = modelEffortMap[st.model] || []
    if (levels.length > 0) {
      opts.push({
        id: 'effort',
        category: 'thought_level',
        type: 'select',
        currentValue: st.effort,
        options: levels.map((value) => ({ value })),
      })
    }
    return opts
  }
  acp.newSession = async ({ cwd, mcpServers }) => {
    acp.calls.push(['newSession', { cwd, mcpServers }])
    const sessionId = `ses_v25_${acp.nextId++}`
    acp.loadedSessions.add(sessionId)
    const st = { mode: 'build', model: 'acme-plan/synth-pro', effort: 'default' }
    acp.sessionState.set(sessionId, st)
    return { sessionId, configOptions: buildConfigOptions(st) }
  }
  acp.setConfigOption = async (sessionId, configId, value) => {
    acp.calls.push(['setConfigOption', { sessionId, configId, value }])
    const st = acp.sessionState.get(sessionId)
    if (configId === 'model') {
      st.model = value
      st.effort = 'default'
    } else if (configId === 'effort') {
      st.effort = value
    } else if (configId === 'mode') {
      st.mode = value
    }
    return { configOptions: buildConfigOptions(st) }
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acp,
    discoverModels: async () => [
      { providerID: 'acme-plan', id: 'synth-pro', name: 'Synth Pro', variants: [{ id: 'low' }, { id: 'medium' }, { id: 'high' }, { id: 'xhigh' }] },
      { providerID: 'acme-plan', id: 'synth-lite', name: 'Synth Lite', variants: [{ id: 'low' }, { id: 'high' }] },
      { providerID: 'acme-plan', id: 'plain-chat', name: 'Plain Chat' },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // 1. Initial session picks up configId="effort", efforts=["low","medium","high","xhigh"], and maps currentValue="default" to empty effort.
  const started = await n.peer.call('session.start', { cwd: '/w/app' })
  const sid = started.session.session_id
  assert.equal(started.session.model, 'acme-plan/synth-pro')
  assert.equal(started.session.effort, undefined)
  assert.deepEqual(started.session.efforts, ['low', 'medium', 'high', 'xhigh'])
  assert.equal(companion.live.get(sid).effortConfigId, 'effort')

  // 2. Setting effort sends configId="effort" (not "variant").
  acp.calls.length = 0
  await n.peer.call('session.modes', { session_id: sid, effort: 'high' })
  assert.deepEqual(
    acp.calls.filter((c) => c[0] === 'setConfigOption').map((c) => [c[1].configId, c[1].value]),
    [['effort', 'high']],
  )
  assert.equal(companion.live.get(sid).effort, 'high')

  // 3. Switching to another reasoning model refreshes acpEfforts and resets effort from ACP's currentValue="default",
  //    so re-selecting "high" on the new model still dispatches setConfigOption("effort", "high").
  acp.calls.length = 0
  await n.peer.call('session.modes', { session_id: sid, model: 'acme-plan/synth-lite' })
  assert.deepEqual(companion.live.get(sid).acpEfforts, ['low', 'high'])
  assert.equal(companion.live.get(sid).effort, '')

  acp.calls.length = 0
  await n.peer.call('session.modes', { session_id: sid, effort: 'high' })
  assert.deepEqual(
    acp.calls.filter((c) => c[0] === 'setConfigOption').map((c) => [c[1].configId, c[1].value]),
    [['effort', 'high']],
  )
  assert.equal(companion.live.get(sid).effort, 'high')

  // 4. Switching to a model with no effort option clears stale acpEfforts and effort.
  await n.peer.call('session.modes', { session_id: sid, model: 'acme-plan/plain-chat' })
  assert.deepEqual(companion.live.get(sid).acpEfforts, [])
  assert.equal(companion.live.get(sid).effort, '')
  await until('plain-chat session published without stale efforts', () => {
    const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)
    return row && row.model === 'acme-plan/plain-chat' && row.efforts === undefined && row.effort === undefined
  })
})

test('companion surfaces OpenCode 2.x background shells on live ACP sessions and keeps offline rows free of running tasks', async (t) => {
  const n = await startFakeNode(t)
  const nowMs = Date.now()
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key, parent_id text, directory text not null, title text, model text,
      revert text, time_created integer not null, time_updated integer not null, time_archived integer
    );
    create table session_message (
      id text primary key, session_id text not null, seq integer not null, type text not null, data text not null, time_updated integer not null
    );
    create table job (
      notification_id text primary key, id text not null, session_id text not null, child_session_id text,
      kind text not null, title text, status text not null, output text, error text, recovery text not null,
      time_created integer not null, time_updated integer not null
    );
  `)
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run('ses_disk_off', null, '/w/off', 'Disk session', null, null, nowMs - 3600_000, nowMs - 60_000, null)
  const insertJob = v2db.prepare('insert into job (notification_id, id, session_id, child_session_id, kind, title, status, output, error, recovery, time_created, time_updated) values (?,?,?,?,?,?,?,?,?,?,?,?)')
  // Offline disk session has both a stale running row and a recent completed row: only background_ended is shown.
  insertJob.run('n_off_run', 'sh_off_run', 'ses_disk_off', null, 'shell', 'Stale running', 'running', null, null, JSON.stringify({ kind: 'shell', command: 'sleep 99' }), nowMs - 600_000, nowMs - 600_000)
  insertJob.run('n_off_done', 'sh_off_done', 'ses_disk_off', null, 'shell', 'Finished check', 'completed', null, null, JSON.stringify({ kind: 'shell', command: 'npm test' }), nowMs - 300_000, nowMs - 120_000)

  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    openDb: async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} }),
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/live' })
  const liveId = started.session.session_id
  insertJob.run('n_live_run', 'sh_live_run', liveId, null, 'shell', 'Live build', 'running', null, null, JSON.stringify({ kind: 'shell', command: 'make build' }), nowMs - 60_000, nowMs - 60_000)
  insertJob.run('n_live_err', 'sh_live_err', liveId, null, 'shell', 'Live lint', 'error', null, null, JSON.stringify({ kind: 'shell', command: 'make lint' }), nowMs - 120_000, nowMs - 30_000)
  companion.runtime.sessionsChanged(0)

  await until('companion reports live background and offline background_ended', () => {
    const list = n.last('runtime.sessions')?.sessions ?? []
    const liveRow = list.find((r) => r.session_id === liveId)
    const offRow = list.find((r) => r.session_id === 'ses_disk_off')
    return liveRow?.background?.length === 1 && liveRow?.background_ended?.length === 1 && offRow?.background_ended?.length === 1
  })
  const list = n.last('runtime.sessions').sessions
  const liveRow = list.find((r) => r.session_id === liveId)
  const offRow = list.find((r) => r.session_id === 'ses_disk_off')
  assert.equal(liveRow.background[0].id, 'sh_live_run')
  assert.equal(liveRow.background[0].kind, 'shell')
  assert.equal(liveRow.background[0].description, 'Live build')
  assert.equal(liveRow.background[0].command, 'make build')
  assert.equal(liveRow.background_ended[0].id, 'sh_live_err')
  assert.equal(liveRow.background_ended[0].status, 'failed')
  assert.equal(offRow.status, 'offline')
  assert.equal(offRow.background, undefined, 'offline disk rows must not claim running background tasks')
  assert.equal(offRow.background_ended[0].id, 'sh_off_done')
  assert.equal(offRow.background_ended[0].status, 'completed')
})

test('companion reconciles stale background shells on ACP exit, restart, and dead PIDs while preserving live long-running shells', async (t) => {
  const n = await startFakeNode(t)
  const h = 60 * 60 * 1000
  let clock = Date.parse('2026-12-16T12:00:00.000Z')
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key, parent_id text, directory text not null, title text, model text,
      revert text, time_created integer not null, time_updated integer not null, time_archived integer
    );
    create table session_message (
      id text primary key, session_id text not null, seq integer not null, type text not null, data text not null, time_updated integer not null
    );
    create table session_part (
      message_id text not null, session_id text not null, ordinal integer not null, type text not null,
      data text not null, primary key (message_id, ordinal)
    );
    create table job (
      notification_id text primary key, id text not null, session_id text not null, child_session_id text,
      kind text not null, title text, status text not null, output text, error text, recovery text not null,
      time_created integer not null, time_updated integer not null
    );
  `)
  const insertJob = v2db.prepare('insert or replace into job (notification_id, id, session_id, child_session_id, kind, title, status, output, error, recovery, time_created, time_updated) values (?,?,?,?,?,?,?,?,?,?,?,?)')
  const insertPart = v2db.prepare('insert or replace into session_part (message_id, session_id, ordinal, type, data) values (?,?,?,?,?)')

  const alivePids = new Set([5101, 5103])
  const acp = new FakeAcpClient()
  const origStart = acp.ensureStarted.bind(acp)
  acp.ensureStarted = async () => {
    const wasStopped = !acp.pid
    const res = await origStart()
    if (wasStopped) acp.startedAt = clock
    return res
  }
  const origStop = acp.stopChild.bind(acp)
  acp.stopChild = async () => {
    await origStop()
    acp.startedAt = 0
    acp.emit('process', 0)
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    now: () => clock,
    openDb: async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} }),
    acp,
    isPidAlive: (pid) => alivePids.has(pid),
    probePtyPipes: async () => ({ available: false, complete: false, liveDaemons: 0, pipes: new Map() }),
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/live' })
  const liveId = started.session.session_id
  const startClock = clock

  // 1. Advance clock 6 hours: a long-running shell started after ACP launch with an alive PID stays running;
  // a sibling shell in the same session whose OS PID died (ESRCH) is filtered out.
  insertJob.run('n_long', 'sh_long', liveId, null, 'shell', 'Long Gradle build', 'running', null, null, JSON.stringify({ kind: 'shell', sessionID: liveId, shellID: 'sh_long', command: './gradlew assemble' }), startClock + 10_000, startClock + 10_000)
  insertPart.run('m1', liveId, 0, 'tool', JSON.stringify({ type: 'tool', name: 'shell', state: { status: 'completed', metadata: { shellID: 'sh_long', status: 'running', pid: 5101 } } }))
  insertJob.run('n_dead', 'sh_dead', liveId, null, 'shell', 'Dead child', 'running', null, null, JSON.stringify({ kind: 'shell', sessionID: liveId, shellID: 'sh_dead', command: 'sleep 60' }), startClock + 20_000, startClock + 20_000)
  insertPart.run('m1', liveId, 1, 'tool', JSON.stringify({ type: 'tool', name: 'shell', state: { status: 'completed', metadata: { shellID: 'sh_dead', status: 'running', pid: 5102 } } }))
  insertJob.run('n_done', 'sh_done', liveId, null, 'shell', 'Finished lint', 'completed', null, null, JSON.stringify({ kind: 'shell', sessionID: liveId, shellID: 'sh_done', command: 'npm run lint' }), startClock + 5_000, startClock + 15_000)
  clock = startClock + 6 * h
  companion.runtime.sessionsChanged(0)

  await until('6h live job preserved and dead PID filtered', () => {
    const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === liveId)
    return row?.background?.length === 1 && row.background[0].id === 'sh_long' && row?.background_ended?.length === 1
  })

  // 2. When the shared ACP child exits (idle stop or crash -> pid = 0), stale running rows clear immediately
  // even if the OS reused PID 5101, while background_ended remains intact.
  await acp.stopChild()
  await until('ACP stop clears stale background immediately', () => {
    const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === liveId)
    return row && row.background === undefined && row.background_ended?.length === 1
  })

  // 3. After ACP respawns later (startedAt = clock), pre-restart job sh_long stays filtered out even with
  // reused PID 5101, while a fresh job started after respawn is reported.
  clock += 60_000
  await acp.ensureStarted()
  insertJob.run('n_fresh', 'sh_fresh', liveId, null, 'shell', 'Post-restart test', 'running', null, null, JSON.stringify({ kind: 'shell', sessionID: liveId, shellID: 'sh_fresh', command: 'npm test' }), clock + 1000, clock + 1000)
  insertPart.run('m2', liveId, 0, 'tool', JSON.stringify({ type: 'tool', name: 'shell', state: { status: 'completed', metadata: { shellID: 'sh_fresh', status: 'running', pid: 5103 } } }))
  clock += 10_000
  companion.runtime.sessionsChanged(0)

  await until('only post-restart running shell is surfaced', () => {
    const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === liveId)
    return row?.background?.length === 1 && row.background[0].id === 'sh_fresh'
  })

  // 4. Dedicated assistant session worker: live worker surfaces running shell, retiring/exiting worker clears it.
  let asstWorker
  const n2 = await startFakeNode(t)
  const asstCompanion = createOpencodeCompanion({
    socketPath: n2.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    now: () => clock,
    openDb: async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} }),
    acp: new FakeAcpClient(),
    assistantAcpFactory: () => {
      asstWorker = new FakeAcpClient()
      const origWStart = asstWorker.ensureStarted.bind(asstWorker)
      asstWorker.ensureStarted = async () => {
        const wasStopped = !asstWorker.pid
        const res = await origWStart()
        if (wasStopped) asstWorker.startedAt = clock
        return res
      }
      const origWStop = asstWorker.stopChild.bind(asstWorker)
      asstWorker.stopChild = async () => {
        await origWStop()
        asstWorker.startedAt = 0
        asstWorker.emit('process', 0)
      }
      return asstWorker
    },
    isPidAlive: (pid) => alivePids.has(pid),
    probePtyPipes: async () => ({ available: false, complete: false, liveDaemons: 0, pipes: new Map() }),
    discoverModels: async () => [],
  })
  t.after(() => asstCompanion.stop())
  await asstCompanion.start()
  await n2.ready
  const asstStarted = await n2.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const asstId = asstStarted.session.session_id
  insertJob.run('n_asst_run', 'sh_asst_run', asstId, null, 'shell', 'Assistant job', 'running', null, null, JSON.stringify({ kind: 'shell', sessionID: asstId, shellID: 'sh_asst_run', command: 'make report' }), clock + 1000, clock + 1000)
  insertPart.run('m_asst', asstId, 0, 'tool', JSON.stringify({ type: 'tool', name: 'shell', state: { status: 'completed', metadata: { shellID: 'sh_asst_run', status: 'running', pid: 5103 } } }))
  asstCompanion.runtime.sessionsChanged(0)
  await until('assistant live worker surfaces running background shell', () => {
    const row = n2.last('runtime.sessions')?.sessions?.find((r) => r.session_id === asstId)
    return row?.background?.length === 1 && row.background[0].id === 'sh_asst_run'
  })
  await asstWorker.stopChild()
  await until('assistant worker exit clears stale background shell', () => {
    const row = n2.last('runtime.sessions')?.sessions?.find((r) => r.session_id === asstId)
    return row && row.background === undefined
  })
})

test('live user turns with images share a single seq across text and image parts', async (t) => {
  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb: fakeV1Db().openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())

  let promptEnteredResolve
  let releasePrompt
  const armPrompt = (replyText) => {
    const entered = new Promise((r) => { promptEnteredResolve = r })
    acp.onPrompt = async (sessionId, _blocks, client) => {
      promptEnteredResolve()
      await new Promise((r) => { releasePrompt = r })
      client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: replyText } } })
      return { stopReason: 'end_turn' }
    }
    return entered
  }
  t.after(() => releasePrompt?.())

  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/app' })
  const sid = started.session.session_id
  await n.peer.call('session.watch', { session_id: sid, since_seq: 0 })

  const itemPushes = () => n.all('session.items').filter((p) => p.session_id === sid)

  // 1) Text + single image: share seq 1 with ids 1#0 and 1#1, pushed together in one snapshot; assistant gets seq 2.
  let entered = armPrompt('reply 1')
  const pushesBefore1 = itemPushes().length
  await n.peer.call('session.send', {
    session_id: sid,
    text: 'check this image',
    images: [{ mime: 'image/png', data: 'QUFB' }],
    client_msg_id: 'cm_img_1',
  })
  await entered
  await until('text + single image snapshot pushed', () => itemPushes().length > pushesBefore1)
  const push1 = itemPushes().at(-1)
  assert.equal(push1.from_seq, 0)
  assert.equal(push1.to_seq, 1)
  assert.deepEqual(
    push1.items.map((it) => ({ id: it.id, seq: it.seq, role: it.role, kind: it.kind })),
    [
      { id: '1#0', seq: 1, role: 'user', kind: 'text' },
      { id: '1#1', seq: 1, role: 'user', kind: 'image' },
    ],
  )
  assert.equal(push1.items[0].client_msg_id, 'cm_img_1')
  assert.deepEqual(push1.items[1].image, { mime: 'image/png', data: '', lazy: true })
  assert.deepEqual(
    await n.peer.call('session.image', { session_id: sid, item_id: '1#1' }),
    { mime: 'image/png', data: 'QUFB' },
  )

  const pushesBeforeReply1 = itemPushes().length
  releasePrompt()
  await until('assistant reply 1 pushed', () => itemPushes().length > pushesBeforeReply1)
  const reply1 = itemPushes().at(-1)
  assert.equal(reply1.from_seq, 1)
  assert.equal(reply1.to_seq, 2)
  assert.deepEqual(
    reply1.items.map((it) => ({ id: it.id, seq: it.seq, role: it.role, kind: it.kind, text: it.text })),
    [{ id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'reply 1' }],
  )
  await until('turn 1 settled', () => !companion.live.get(sid).running)

  // 2) Text + multiple images: share seq 3 with ids 3#0, 3#1, 3#2; assistant gets seq 4.
  entered = armPrompt('reply 2')
  const pushesBefore2 = itemPushes().length
  await n.peer.call('session.send', {
    session_id: sid,
    text: 'compare both',
    images: [
      { mime: 'image/png', data: 'SU1HMQ==' },
      { mime: 'image/jpeg', data: 'SU1HMg==' },
    ],
    client_msg_id: 'cm_img_2',
  })
  await entered
  await until('text + multi image snapshot pushed', () => itemPushes().length > pushesBefore2)
  const push2 = itemPushes().at(-1)
  assert.equal(push2.from_seq, 2)
  assert.equal(push2.to_seq, 3)
  assert.deepEqual(
    push2.items.map((it) => ({ id: it.id, seq: it.seq, role: it.role, kind: it.kind })),
    [
      { id: '3#0', seq: 3, role: 'user', kind: 'text' },
      { id: '3#1', seq: 3, role: 'user', kind: 'image' },
      { id: '3#2', seq: 3, role: 'user', kind: 'image' },
    ],
  )
  assert.equal(push2.items[0].client_msg_id, 'cm_img_2')
  assert.deepEqual(
    await n.peer.call('session.image', { session_id: sid, item_id: '3#1' }),
    { mime: 'image/png', data: 'SU1HMQ==' },
  )
  assert.deepEqual(
    await n.peer.call('session.image', { session_id: sid, item_id: '3#2' }),
    { mime: 'image/jpeg', data: 'SU1HMg==' },
  )

  const pushesBeforeReply2 = itemPushes().length
  releasePrompt()
  await until('assistant reply 2 pushed', () => itemPushes().length > pushesBeforeReply2)
  const reply2 = itemPushes().at(-1)
  assert.equal(reply2.from_seq, 3)
  assert.equal(reply2.to_seq, 4)
  assert.equal(reply2.items[0].id, '4#0')
  assert.equal(reply2.items[0].seq, 4)
  await until('turn 2 settled', () => !companion.live.get(sid).running)

  // 3) Image-only (single image, no text): uses seq 5 and id 5#1 (aligned with map.js / imageOf); assistant gets seq 6.
  entered = armPrompt('reply 3')
  const pushesBefore3 = itemPushes().length
  await n.peer.call('session.send', {
    session_id: sid,
    text: '',
    images: [{ mime: 'image/webp', data: 'U09MTw==' }],
  })
  await entered
  await until('image-only single snapshot pushed', () => itemPushes().length > pushesBefore3)
  const push3 = itemPushes().at(-1)
  assert.equal(push3.from_seq, 4)
  assert.equal(push3.to_seq, 5)
  assert.deepEqual(
    push3.items.map((it) => ({ id: it.id, seq: it.seq, role: it.role, kind: it.kind })),
    [{ id: '5#1', seq: 5, role: 'user', kind: 'image' }],
  )
  assert.deepEqual(
    await n.peer.call('session.image', { session_id: sid, item_id: '5#1' }),
    { mime: 'image/webp', data: 'U09MTw==' },
  )

  const pushesBeforeReply3 = itemPushes().length
  releasePrompt()
  await until('assistant reply 3 pushed', () => itemPushes().length > pushesBeforeReply3)
  const reply3 = itemPushes().at(-1)
  assert.equal(reply3.from_seq, 5)
  assert.equal(reply3.to_seq, 6)
  assert.equal(reply3.items[0].id, '6#0')
  await until('turn 3 settled', () => !companion.live.get(sid).running)

  // 4) Image-only (multiple images, omitted text): share seq 7 with ids 7#1 and 7#2; assistant gets seq 8.
  entered = armPrompt('reply 4')
  const pushesBefore4 = itemPushes().length
  await n.peer.call('session.send', {
    session_id: sid,
    images: [
      { mime: 'image/png', data: 'T05F' },
      { mime: 'image/gif', data: 'VFdP' },
    ],
  })
  await entered
  await until('image-only multi snapshot pushed', () => itemPushes().length > pushesBefore4)
  const push4 = itemPushes().at(-1)
  assert.equal(push4.from_seq, 6)
  assert.equal(push4.to_seq, 7)
  assert.deepEqual(
    push4.items.map((it) => ({ id: it.id, seq: it.seq, role: it.role, kind: it.kind })),
    [
      { id: '7#1', seq: 7, role: 'user', kind: 'image' },
      { id: '7#2', seq: 7, role: 'user', kind: 'image' },
    ],
  )
  assert.deepEqual(
    await n.peer.call('session.image', { session_id: sid, item_id: '7#1' }),
    { mime: 'image/png', data: 'T05F' },
  )
  assert.deepEqual(
    await n.peer.call('session.image', { session_id: sid, item_id: '7#2' }),
    { mime: 'image/gif', data: 'VFdP' },
  )

  const pushesBeforeReply4 = itemPushes().length
  releasePrompt()
  await until('assistant reply 4 pushed', () => itemPushes().length > pushesBeforeReply4)
  const reply4 = itemPushes().at(-1)
  assert.equal(reply4.from_seq, 7)
  assert.equal(reply4.to_seq, 8)
  assert.equal(reply4.items[0].id, '8#0')
  await until('turn 4 settled', () => !companion.live.get(sid).running)

  // Full session.items page preserves shared seqs, lazy placeholders, and exact to_seq.
  const pg = await n.peer.call('session.items', { session_id: sid, limit: 30 })
  assert.equal(pg.to_seq, 8)
  assert.deepEqual(
    pg.items.map((it) => [it.id, it.seq, it.role, it.kind]),
    [
      ['1#0', 1, 'user', 'text'],
      ['1#1', 1, 'user', 'image'],
      ['2#0', 2, 'assistant', 'text'],
      ['3#0', 3, 'user', 'text'],
      ['3#1', 3, 'user', 'image'],
      ['3#2', 3, 'user', 'image'],
      ['4#0', 4, 'assistant', 'text'],
      ['5#1', 5, 'user', 'image'],
      ['6#0', 6, 'assistant', 'text'],
      ['7#1', 7, 'user', 'image'],
      ['7#2', 7, 'user', 'image'],
      ['8#0', 8, 'assistant', 'text'],
    ],
  )
})

test('launchers.check runs an isolated ACP probe with default or explicit model, cancels permissions, and leaves no session residue', async (t) => {
  const n = await startFakeNode(t)
  const db = fakeV1Db()
  db.session('ses_existing', { directory: '/w/app', title: 'Existing session' })
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb: db.openDb,
    acp,
    discoverModels: async () => [
      { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' },
      { providerID: 'openai', id: 'gpt-5', name: 'GPT-5' },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  assert.equal(n.hello.caps.check, true)
  await until('existing disk session listed', () => n.last('runtime.sessions')?.sessions?.some((s) => s.session_id === 'ses_existing'))
  const pushesBefore = n.all('runtime.sessions').length

  // 1) Default model probe: denies any tool permission without asking the phone, returns answer, and hides probe from DB/live/history.
  let permissionReply
  const probeIds = []
  acp.onNewSession = async ({ sessionId, cwd }) => {
    probeIds.push(sessionId)
    // Simulate opencode persisting the probe session into opencode.db.
    db.session(sessionId, { directory: cwd, title: 'Probe session' })
  }
  acp.onPrompt = async (sessionId, _blocks, client) => {
    permissionReply = await client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_probe', kind: 'execute', title: 'bash', rawInput: { command: 'pwd' } },
      options: [{ optionId: 'once', kind: 'allow_once', name: 'Allow' }],
    })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: '  CHECK_' } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'OK  ' } } })
    return { stopReason: 'end_turn' }
  }

  const defCheck = await n.peer.call('launchers.check', { cwd: '/tmp/persona-check-1', prompt: 'Reply CHECK_OK' })
  assert.equal(defCheck.ok, true)
  assert.equal(defCheck.agent, 'opencode')
  assert.equal(defCheck.model, 'opencode-go/claude-sonnet-4-6')
  assert.equal(defCheck.answer, 'CHECK_OK')
  assert.equal(typeof defCheck.millis, 'number')
  assert.ok(defCheck.millis >= 0)
  assert.deepEqual(permissionReply, { outcome: { outcome: 'cancelled' } })
  assert.equal(n.asked.length, 0)
  assert.equal(companion.live.size, 0)
  assert.equal(acp.loadedSessions.size, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'newSession')[0][1].mcpServers.length, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption').length, 0)
  assert.deepEqual(acp.calls.filter((c) => c[0] === 'closeSession').map((c) => c[1].sessionId), [probeIds[0]])
  assert.equal(n.all('runtime.sessions').length, pushesBefore, 'launchers.check must not trigger sessionsChanged pushes')

  // 2) Explicit model probe: switches model via ACP and cleans up cleanly.
  acp.calls.length = 0
  const explicitCheck = await n.peer.call('launchers.check', {
    launcher: 'opencode',
    cwd: '/tmp/persona-check-2',
    prompt: 'Reply CHECK_OK',
    model: 'openai/gpt-5',
  })
  assert.equal(explicitCheck.ok, true)
  assert.equal(explicitCheck.model, 'openai/gpt-5')
  assert.equal(explicitCheck.answer, 'CHECK_OK')
  assert.deepEqual(
    acp.calls.filter((c) => c[0] === 'setConfigOption').map((c) => [c[1].configId, c[1].value]),
    [['model', 'openai/gpt-5']],
  )
  assert.deepEqual(acp.calls.filter((c) => c[0] === 'closeSession').map((c) => c[1].sessionId), [probeIds[1]])
  assert.equal(companion.live.size, 0)
  assert.equal(acp.loadedSessions.size, 0)

  // Probe sessions must not pollute runtime.sessions or sessions.history even if persisted in opencode.db.
  await companion.runtime.pushNow()
  const listedIds = (n.last('runtime.sessions')?.sessions ?? []).map((s) => s.session_id)
  assert.deepEqual(listedIds, ['ses_existing'])
  const hist = await n.peer.call('sessions.history', {
    since: new Date(0).toISOString(),
    until: new Date(Date.now() + 60_000).toISOString(),
    limit: 20,
  })
  assert.deepEqual(hist.rows.map((s) => s.session_id), ['ses_existing'])
})

test('launchers.check honors configured default model and rejects cleanly on bad params, missing model, ACP failure, and timeout', async (t) => {
  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    model: 'openai/gpt-5',
    acpIdleMs: 0,
    openDb: fakeV1Db().openDb,
    acp,
    discoverModels: async () => [
      { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6' },
      { providerID: 'openai', id: 'gpt-5', name: 'GPT-5' },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // 1) Missing required params reject with bad_request before touching ACP.
  await assert.rejects(n.peer.call('launchers.check', { prompt: 'Reply OK' }), (err) => err.code === 'bad_request')
  await assert.rejects(n.peer.call('launchers.check', { cwd: '/tmp/probe' }), (err) => err.code === 'bad_request')
  assert.equal(acp.calls.length, 0)

  // 2) Default check applies configured explicit default model when ACP default differs.
  const configuredDefault = await n.peer.call('launchers.check', { cwd: '/tmp/probe-default', prompt: 'Reply OK' })
  assert.equal(configuredDefault.ok, true)
  assert.equal(configuredDefault.model, 'openai/gpt-5')
  assert.deepEqual(
    acp.calls.filter((c) => c[0] === 'setConfigOption').map((c) => [c[1].configId, c[1].value]),
    [['model', 'openai/gpt-5']],
  )

  // 3) Unknown bare model rejects with bad_request without creating a probe session.
  acp.calls.length = 0
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: '/tmp/probe-bad', prompt: 'Reply OK', model: 'missing-model' }),
    (err) => err.code === 'bad_request',
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'newSession').length, 0)

  // 4) Unavailable qualified model rejects and closes the temporary probe session without prompting.
  acp.calls.length = 0
  const origSetConfig = acp.setConfigOption.bind(acp)
  acp.setConfigOption = async (sessionId, configId, value) => {
    if (configId === 'model' && value === 'openai/unavailable') {
      throw new Error('Model unavailable: openai/unavailable')
    }
    return origSetConfig(sessionId, configId, value)
  }
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: '/tmp/probe-unavail', prompt: 'Reply OK', model: 'openai/unavailable' }),
    /Model unavailable/,
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'closeSession').length, 1)
  assert.equal(companion.live.size, 0)
  acp.setConfigOption = origSetConfig

  // 5) ACP prompt error rejects and cancels + closes the probe session.
  acp.calls.length = 0
  acp.onPrompt = async () => {
    throw new Error('Provider unavailable')
  }
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: '/tmp/probe-err', prompt: 'Reply OK' }),
    /Provider unavailable/,
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'cancel').length, 1)
  assert.equal(acp.calls.filter((c) => c[0] === 'closeSession').length, 1)
  assert.equal(companion.live.size, 0)

  // 6) Empty answer or non-end_turn stopReason rejects and closes the probe session.
  acp.calls.length = 0
  acp.onPrompt = async () => ({ stopReason: 'end_turn' })
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: '/tmp/probe-empty', prompt: 'Reply OK' }),
    /returned no answer/,
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'closeSession').length, 1)

  acp.calls.length = 0
  acp.onPrompt = async (sessionId, _blocks, client) => {
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'partial' } } })
    return { stopReason: 'cancelled' }
  }
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: '/tmp/probe-stop', prompt: 'Reply OK' }),
    /ended with cancelled/,
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'closeSession').length, 1)

  // 7) Timeout rejects with code "timeout", cancels the prompt, and closes the probe session.
  acp.calls.length = 0
  let releaseHungPrompt
  acp.onPrompt = () => new Promise((resolvePrompt) => { releaseHungPrompt = resolvePrompt })
  t.after(() => releaseHungPrompt?.({ stopReason: 'cancelled' }))
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: '/tmp/probe-timeout', prompt: 'Reply OK', timeout_ms: 40 }),
    (err) => err.code === 'timeout' && /timed out/i.test(err.message),
  )
  assert.equal(acp.calls.filter((c) => c[0] === 'cancel').length, 1)
  assert.equal(acp.calls.filter((c) => c[0] === 'closeSession').length, 1)
  assert.equal(companion.live.size, 0)
  assert.equal(acp.loadedSessions.size, 0)
})

test('companion gracefully falls back when ACP effort/variant is unsupported via metadata or RPC error, keeps explicit modes strict, and never swallows real failures', async (t) => {
  const n = await startFakeNode(t)
  const logs = []
  const acp = new FakeAcpClient()
  const modelEffortMap = {
    'acme-plan/synth-lite': ['low', 'high'],
    'acme-plan/plain-chat': [],
  }
  acp.configModels = [
    { value: 'acme-plan/synth-lite', name: 'Synth Lite' },
    { value: 'acme-plan/plain-chat', name: 'Plain Chat' },
  ]
  const buildConfigOptions = (st) => {
    const opts = [
      { id: 'mode', category: 'mode', currentValue: st.mode, options: [{ value: 'build', name: 'Build' }, { value: 'plan', name: 'Plan' }] },
      { id: 'model', category: 'model', currentValue: st.model, options: acp.configModels },
    ]
    const levels = modelEffortMap[st.model] || []
    if (levels.length > 0) {
      opts.push({
        id: 'effort',
        category: 'thought_level',
        currentValue: st.effort,
        options: levels.map((value) => ({ value })),
      })
    }
    return opts
  }
  let omitConfigOptions = false
  let effortError = null
  acp.newSession = async ({ cwd, mcpServers }) => {
    acp.calls.push(['newSession', { cwd, mcpServers }])
    const sessionId = `ses_eff_${acp.nextId++}`
    acp.loadedSessions.add(sessionId)
    const st = { mode: 'build', model: 'acme-plan/plain-chat', effort: '' }
    acp.sessionState.set(sessionId, st)
    return omitConfigOptions ? { sessionId } : { sessionId, configOptions: buildConfigOptions(st) }
  }
  acp.setConfigOption = async (sessionId, configId, value) => {
    acp.calls.push(['setConfigOption', { sessionId, configId, value }])
    if (configId === 'variant' || configId === 'effort') {
      if (effortError) throw effortError
    }
    const st = acp.sessionState.get(sessionId) || { mode: 'build', model: 'acme-plan/plain-chat', effort: '' }
    if (configId === 'model') {
      st.model = value
      st.effort = modelEffortMap[value]?.includes('low') ? 'low' : ''
    } else if (configId === 'mode') {
      st.mode = value
    } else if (configId === 'effort' || configId === 'variant') {
      st.effort = value
    }
    acp.sessionState.set(sessionId, st)
    return omitConfigOptions ? {} : { configOptions: buildConfigOptions(st) }
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb: fakeV1Db().openDb,
    acp,
    log: (msg) => logs.push(msg),
    discoverModels: async () => [
      { providerID: 'acme-plan', id: 'synth-lite', name: 'Synth Lite', variants: [{ id: 'low' }, { id: 'high' }] },
      { providerID: 'acme-plan', id: 'plain-chat', name: 'Plain Chat' },
    ],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // 1) Metadata-based skip on start: model without variant/effort option skips setConfigOption and completes prompt cleanly.
  acp.calls.length = 0
  logs.length = 0
  const plainStart = await n.peer.call('session.start', {
    cwd: '/w/app',
    model: 'acme-plan/plain-chat',
    effort: 'high',
    prompt: 'hello plain',
  })
  const plainSid = plainStart.session.session_id
  await until('plain start turn settled', () => !companion.live.get(plainSid)?.running)
  assert.equal(plainStart.session.effort, undefined)
  assert.equal(companion.live.get(plainSid).turnError, '')
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption' && (c[1].configId === 'variant' || c[1].configId === 'effort')).length, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 1)
  assert.ok(logs.some((m) => m.includes('skipping unsupported effort "high"')))

  // 2) Explicit standalone session.modes({ effort }) on a non-reasoning model rejects cleanly with code "unsupported".
  await assert.rejects(
    n.peer.call('session.modes', { session_id: plainSid, effort: 'high' }),
    (err) => err.code === 'unsupported',
  )

  // 3) Combined session.modes({ model, effort }) switches to a reasoning model, then back to a non-reasoning model gracefully.
  acp.calls.length = 0
  await n.peer.call('session.modes', { session_id: plainSid, model: 'acme-plan/synth-lite', effort: 'high' })
  assert.equal(companion.live.get(plainSid).model, 'acme-plan/synth-lite')
  assert.equal(companion.live.get(plainSid).effort, 'high')
  assert.equal(companion.live.get(plainSid).effortConfigId, 'effort')

  // 4) Send with an unsupported effort level ("xhigh" not in ["low","high"]) skips setting, preserves actual supported effort ("high"), and delivers the prompt.
  acp.calls.length = 0
  logs.length = 0
  await n.peer.call('session.send', { session_id: plainSid, text: 'keep going', effort: 'xhigh' })
  await until('send with unsupported effort settled', () => !companion.live.get(plainSid)?.running)
  assert.equal(companion.live.get(plainSid).effort, 'high')
  assert.equal(companion.live.get(plainSid).turnError, '')
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption').length, 0)
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 1)
  assert.ok(logs.some((m) => m.includes('skipping unsupported effort "xhigh"')))

  // Standalone session.modes({ effort: 'xhigh' }) on synth-lite rejects with code "unsupported".
  await assert.rejects(
    n.peer.call('session.modes', { session_id: plainSid, effort: 'xhigh' }),
    (err) => err.code === 'unsupported',
  )

  // Combined session.modes({ model: 'plain-chat', effort: 'high' }) clears stale effortConfigId/acpEfforts/effort without failing.
  acp.calls.length = 0
  await n.peer.call('session.modes', { session_id: plainSid, model: 'acme-plan/plain-chat', effort: 'high' })
  assert.equal(companion.live.get(plainSid).model, 'acme-plan/plain-chat')
  assert.equal(companion.live.get(plainSid).effortConfigId, '')
  assert.deepEqual(companion.live.get(plainSid).acpEfforts, [])
  assert.equal(companion.live.get(plainSid).effort, '')

  // 5) ACP RPC unsupported error fallback when configOptions were omitted (unknown metadata): start & send degrade gracefully; standalone modes rejects "unsupported".
  omitConfigOptions = true
  acp.calls.length = 0
  logs.length = 0
  effortError = Object.assign(new Error('Unknown config option: variant'), { code: -32602 })
  const rpcFallbackStart = await n.peer.call('session.start', {
    cwd: '/w/app',
    effort: 'high',
    prompt: 'hello unknown meta',
  })
  const fallbackSid = rpcFallbackStart.session.session_id
  await until('rpc fallback start turn settled', () => !companion.live.get(fallbackSid)?.running)
  assert.equal(companion.live.get(fallbackSid).effort, '')
  assert.equal(companion.live.get(fallbackSid).turnError, '')
  assert.equal(acp.calls.filter((c) => c[0] === 'setConfigOption' && c[1].configId === 'variant').length, 1)
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 1)
  assert.ok(logs.some((m) => m.includes('unsupported via ACP "variant"')))

  // Standalone session.modes({ effort }) still rejects with "unsupported" when ACP returns -32602 for variant.
  await assert.rejects(
    n.peer.call('session.modes', { session_id: fallbackSid, effort: 'medium' }),
    (err) => err.code === 'unsupported',
  )

  // Message-based unsupported error (without -32602) also degrades cleanly on send.
  effortError = new Error('Config option "variant" is not supported for this model')
  acp.calls.length = 0
  await n.peer.call('session.send', { session_id: fallbackSid, text: 'second turn', effort: 'medium' })
  await until('rpc fallback send turn settled', () => !companion.live.get(fallbackSid)?.running)
  assert.equal(companion.live.get(fallbackSid).turnError, '')
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 1)

  // 6) Negative tests: real ACP/process/timeout/permission/session errors must NEVER be swallowed on start, send, or modes.
  for (const realErr of [
    new Error('opencode acp session/set_config_option timed out after 60000ms'),
    new Error('opencode acp exited (exit code 1)'),
    new Error('Permission denied'),
    Object.assign(new Error('Invalid params: session not found'), { code: -32602 }),
    Object.assign(new Error('Internal error'), { code: -32603 }),
  ]) {
    effortError = realErr
    await assert.rejects(
      n.peer.call('session.start', { cwd: '/w/app', effort: 'high' }),
      (err) => err.code === 'opencode' && err.message.includes(realErr.message),
      `start must propagate real error: ${realErr.message}`,
    )
    await assert.rejects(
      n.peer.call('session.modes', { session_id: fallbackSid, effort: 'high' }),
      (err) => err.code === 'opencode' && err.message.includes(realErr.message),
      `modes must propagate real error: ${realErr.message}`,
    )
  }

  // Real error during send surfaces in turnError and does not deliver prompt.
  effortError = new Error('opencode acp session/set_config_option timed out after 60000ms')
  acp.calls.length = 0
  await n.peer.call('session.send', { session_id: fallbackSid, text: 'must fail', effort: 'high' })
  await until('real send error settled', () => !companion.live.get(fallbackSid)?.running)
  assert.match(companion.live.get(fallbackSid).turnError, /timed out/)
  assert.equal(acp.calls.filter((c) => c[0] === 'prompt').length, 0)
})

test('multi-turn OpenCode v2 SQLite companion keeps history stable, toSeq monotonic past sparse DB seq, streaming intact, and images/client_msg_id working', async (t) => {
  const n = await startFakeNode(t)
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
    create table session_part (
      message_id text not null,
      session_id text not null,
      ordinal integer not null,
      type text not null,
      call_id text,
      time_created integer not null,
      time_updated integer not null,
      data text not null,
      primary key (message_id, ordinal)
    );
  `)
  const insertSession = v2db.prepare(
    'insert or ignore into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)',
  )
  const insertMessage = v2db.prepare(
    'insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)',
  )
  const insertPart = v2db.prepare(
    'insert into session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data) values (?,?,?,?,?,?,?,?)',
  )

  const acp = new FakeAcpClient()
  acp.onNewSession = ({ sessionId, cwd }) => {
    insertSession.run(sessionId, null, cwd, 'V2 Live Chat', null, null, T0, Date.now(), null)
  }

  let turnIdx = 0
  const dbTargets = [
    { userSeq: 12, asstSeq: 40, reply: 'reply one' },
    { userSeq: 85, asstSeq: 120, reply: 'reply two' },
    { userSeq: 190, asstSeq: 260, reply: 'reply three' },
  ]
  acp.onPrompt = async (sessionId, blocks, client) => {
    const spec = dbTargets[turnIdx++]
    const userText = blocks.find((b) => b.type === 'text')?.text ?? ''
    const ts = Date.now()
    // Emit live tool + streaming chunks as OpenCode ACP does.
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: `think ${turnIdx}` } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'tool_call', toolCallId: `tc_${turnIdx}`, kind: 'read', title: 'read', rawInput: { path: `/w/file${turnIdx}.js` } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'tool_call_update', toolCallId: `tc_${turnIdx}`, status: 'completed', content: [{ type: 'content', content: { type: 'text', text: `ok ${turnIdx}` } }] } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: spec.reply.slice(0, 5) } } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: spec.reply.slice(5) } } })
    await until(`turn ${turnIdx} delta delivered`, () => n.all('session.delta').some((d) => d.session_id === sessionId && d.text === spec.reply))

    // Persist sparse v2 SQLite rows where internal events advance dbData.toSeq 3-4x faster than liveSeq
    // and hydrated session_part rows make dbData.items.length >= s.liveItems.length.
    insertMessage.run(`sys_${turnIdx}_a`, sessionId, spec.userSeq - 5, 'system', JSON.stringify({ note: 'step' }), ts)
    insertMessage.run(`u_${turnIdx}`, sessionId, spec.userSeq, 'user', JSON.stringify({ text: userText }), ts)
    insertMessage.run(`sys_${turnIdx}_b`, sessionId, spec.asstSeq - 5, 'synthetic', JSON.stringify({ note: 'model' }), ts)
    insertMessage.run(`a_${turnIdx}`, sessionId, spec.asstSeq, 'assistant', JSON.stringify({ content: [], finish: 'stop' }), ts)
    insertPart.run(`a_${turnIdx}`, sessionId, 0, 'reasoning', null, ts, ts, JSON.stringify({ type: 'reasoning', text: `think ${turnIdx}` }))
    insertPart.run(`a_${turnIdx}`, sessionId, 1, 'tool', `tc_${turnIdx}`, ts, ts, JSON.stringify({ type: 'tool', id: `tc_${turnIdx}`, name: 'read', state: { status: 'completed', input: { path: `/w/file${turnIdx}.js` }, content: [{ type: 'text', text: `ok ${turnIdx}` }] } }))
    insertPart.run(`a_${turnIdx}`, sessionId, 2, 'text', null, ts, ts, JSON.stringify({ type: 'text', text: spec.reply }))
    return { stopReason: 'end_turn' }
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb: async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} }),
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const started = await n.peer.call('session.start', { cwd: '/w/app' })
  const sid = started.session.session_id
  const initialPage = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  const stableHistory = initialPage.history
  assert.match(stableHistory, new RegExp(`^opencode:${sid}:live:[0-9a-f]{8}$`))
  assert.equal(initialPage.to_seq, 0)

  await n.peer.call('session.watch', { session_id: sid, since_seq: 0, history: stableHistory })

  const itemPushes = () => n.all('session.items').filter((p) => p.session_id === sid)
  const deltas = () => n.all('session.delta').filter((p) => p.session_id === sid)

  const seenToSeqs = [0]
  const seenRevs = [started.session.rev]
  const sendSpecs = [
    { text: 'first question', images: [{ mime: 'image/png', data: 'SU1HMQ==' }], client_msg_id: 'cm_t1' },
    { text: 'second question', images: [{ mime: 'image/jpeg', data: 'SU1HMg==' }], client_msg_id: 'cm_t2' },
    { text: 'third question', images: [], client_msg_id: 'cm_t3' },
  ]

  for (let i = 0; i < sendSpecs.length; i++) {
    const spec = sendSpecs[i]
    const pushesBefore = itemPushes().length
    await n.peer.call('session.send', {
      session_id: sid,
      text: spec.text,
      images: spec.images,
      client_msg_id: spec.client_msg_id,
    })
    await until(`turn ${i + 1} settled`, () => !companion.live.get(sid)?.running && companion.live.get(sid)?.queued === 0)
    await until(`turn ${i + 1} push delivered`, () => itemPushes().length > pushesBefore)

    const pg = await n.peer.call('session.items', { session_id: sid, limit: 100 })
    assert.equal(pg.history, stableHistory, `turn ${i + 1}: session.items history must never ping-pong`)
    assert.ok(pg.to_seq > seenToSeqs.at(-1), `turn ${i + 1}: to_seq ${pg.to_seq} must strictly advance past ${seenToSeqs.at(-1)}`)
    if (i > 0) {
      // Starting turn i+1 must advance past the prior turn's persisted DB toSeq.
      const prevDbToSeq = dbTargets[i - 1].asstSeq
      const curUserItem = pg.items.find((it) => it.role === 'user' && it.kind === 'text' && it.text === spec.text)
      assert.ok(curUserItem && curUserItem.seq > prevDbToSeq, `turn ${i + 1}: user seq ${curUserItem?.seq} must exceed prior DB toSeq ${prevDbToSeq}`)
    }
    seenToSeqs.push(pg.to_seq)

    await until(`turn ${i + 1} row rev published`, () => {
      const row = n.last('runtime.sessions')?.sessions?.find((r) => r.session_id === sid)
      return row && row.status === 'done' && row.rev >= pg.to_seq
    })
    const row = n.last('runtime.sessions').sessions.find((r) => r.session_id === sid)
    assert.ok(row.rev >= seenRevs.at(-1), `turn ${i + 1}: liveRow.rev ${row.rev} must not regress below ${seenRevs.at(-1)}`)
    seenRevs.push(row.rev)
  }

  // Every real-time session.items push stayed on the same history with monotonic, gap-free from_seq -> to_seq continuity.
  const pushes = itemPushes()
  assert.ok(pushes.length >= 3)
  let prevTo = 0
  for (const push of pushes) {
    assert.equal(push.history, stableHistory, 'all rt.append pushes must share the same stable history')
    if (push.from_seq !== undefined) {
      assert.equal(push.from_seq, prevTo, `rt.append from_seq ${push.from_seq} must continue previous to_seq ${prevTo}`)
    }
    assert.ok(push.to_seq >= prevTo, `rt.append to_seq ${push.to_seq} must never regress below ${prevTo}`)
    prevTo = push.to_seq
  }

  // Streaming deltas arrived across all three turns without losing final reply text.
  const allDeltas = deltas().map((d) => d.text)
  assert.ok(allDeltas.includes('reply one'))
  assert.ok(allDeltas.includes('reply two'))
  assert.ok(allDeltas.includes('reply three'))

  // Final transcript preserves strict chronological order, shared text+image user seq, client_msg_id, and lazy image fetches.
  const finalPage = await n.peer.call('session.items', { session_id: sid, limit: 100 })
  const textTranscript = finalPage.items
    .filter((it) => it.kind === 'text')
    .map((it) => `${it.role}:${it.text}`)
  assert.deepEqual(textTranscript, [
    'user:first question',
    'assistant:reply one',
    'user:second question',
    'assistant:reply two',
    'user:third question',
    'assistant:reply three',
  ])
  for (let i = 1; i < finalPage.items.length; i++) {
    assert.ok(finalPage.items[i].seq >= finalPage.items[i - 1].seq, 'items must be non-decreasing by seq')
  }

  // Turn 1 and Turn 2 text + image items share their user seq and remain fetchable via session.image across turns.
  const u1Text = finalPage.items.find((it) => it.role === 'user' && it.kind === 'text' && it.text === 'first question')
  const u1Img = finalPage.items.find((it) => it.role === 'user' && it.kind === 'image' && it.seq === u1Text.seq)
  assert.equal(u1Text.client_msg_id, 'cm_t1')
  assert.equal(u1Img?.id, `${u1Text.seq}#1`)
  assert.deepEqual(await n.peer.call('session.image', { session_id: sid, item_id: u1Img.id }), { mime: 'image/png', data: 'SU1HMQ==' })

  const u2Text = finalPage.items.find((it) => it.role === 'user' && it.kind === 'text' && it.text === 'second question')
  const u2Img = finalPage.items.find((it) => it.role === 'user' && it.kind === 'image' && it.seq === u2Text.seq)
  assert.equal(u2Text.client_msg_id, 'cm_t2')
  assert.equal(u2Img?.id, `${u2Text.seq}#1`)
  assert.deepEqual(await n.peer.call('session.image', { session_id: sid, item_id: u2Img.id }), { mime: 'image/jpeg', data: 'SU1HMg==' })

  const u3Text = finalPage.items.find((it) => it.role === 'user' && it.kind === 'text' && it.text === 'third question')
  assert.equal(u3Text.client_msg_id, 'cm_t3')
})

test('cold-resumed v2 session preserves DB history on rename/modes, transitions once on send with delayed flush and queued turns, serves old+new images, handles external revert, and rotates live epoch across restart', async (t) => {
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
    create table blob (
      hash text primary key,
      data blob not null
    );
    create table blob_ref (
      hash text not null,
      session_id text not null,
      message_id text not null,
      seq integer not null
    );
  `)
  const oldImgBytes = Buffer.from('historical-png-bytes')
  const oldImgHash = createHash('sha256').update(oldImgBytes).digest('hex')
  const sid = 'ses_v2_long_hist'
  const ts0 = Date.now() - 10_000
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run(sid, null, '/w/project', 'Long V2 Session', null, null, ts0, ts0, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('hist_u1', sid, 100, 'user', JSON.stringify({ text: 'earlier question', files: [{ mime: 'image/png', uri: `media:${oldImgHash}` }] }), ts0)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('hist_a1', sid, 350, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'earlier answer' }], finish: 'stop' }), ts0)
  v2db.prepare('insert into blob (hash, data) values (?,?)').run(oldImgHash, oldImgBytes)
  v2db.prepare('insert into blob_ref (hash, session_id, message_id, seq) values (?,?,?,?)').run(oldImgHash, sid, 'hist_u1', 100)

  const openDb = async () => ({ all: (sql, ...p) => v2db.prepare(sql).all(...p), close() {} })

  const n1 = await startFakeNode(t)
  const acp1 = new FakeAcpClient()
  const companion1 = createTestCompanion({
    socketPath: n1.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb,
    acp: acp1,
    discoverModels: async () => [{ providerID: 'openai', id: 'gpt-5', name: 'GPT-5' }],
  })
  let stopped1 = false
  const stop1 = async () => {
    if (!stopped1) {
      stopped1 = true
      await companion1.stop()
    }
  }
  t.after(stop1)
  await companion1.start()
  await n1.ready

  // 1) Metadata-only operations (rename / modes) on a disk session do NOT flip history to :live.
  const beforeMeta = await n1.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.equal(beforeMeta.history, `opencode:${sid}`)
  assert.equal(beforeMeta.to_seq, 350)

  await n1.peer.call('session.rename', { session_id: sid, title: 'Renamed Long V2' })
  await n1.peer.call('session.modes', { session_id: sid, model: 'openai/gpt-5' })
  const afterMeta = await n1.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.equal(afterMeta.history, `opencode:${sid}`)
  assert.equal(afterMeta.to_seq, 350)

  // 2) First send transitions once into a stable :live:<epoch> starting above DB toSeq (351),
  //    even when SQLite flushes asynchronously after the turn ends.
  await n1.peer.call('session.watch', { session_id: sid, since_seq: 350, history: `opencode:${sid}` })
  acp1.onPrompt = async (sessionId, _blocks, client) => {
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'live reply 1' } } })
    return { stopReason: 'end_turn' }
  }
  await n1.peer.call('session.send', {
    session_id: sid,
    text: 'new turn 1',
    images: [{ mime: 'image/webp', data: 'TkVXX0lNRw==' }],
    client_msg_id: 'cm_resumed_1',
  })
  await until('resumed turn 1 settled', () => !companion1.live.get(sid)?.running)

  const afterTurn1PreFlush = await n1.peer.call('session.items', { session_id: sid, limit: 20 })
  const liveHistory1 = afterTurn1PreFlush.history
  assert.match(liveHistory1, new RegExp(`^opencode:${sid}:live:[0-9a-f]{8}$`))
  assert.equal(afterTurn1PreFlush.to_seq, 352)

  // Simulate delayed SQLite flush landing after the turn became idle (advancing DB toSeq to 420).
  const ts1 = Date.now()
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('u_delayed', sid, 380, 'user', JSON.stringify({ text: 'new turn 1' }), ts1)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('a_delayed', sid, 420, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'live reply 1' }], finish: 'stop' }), ts1)

  // Idle read after delayed flush MUST keep the same live history and to_seq (no ping-pong to DB).
  const afterDelayedFlush = await n1.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.equal(afterDelayedFlush.history, liveHistory1)
  assert.equal(afterDelayedFlush.to_seq, 352)

  // 3) Both historical DB blob image (100#1) and newly sent live image (351#1) resolve cleanly.
  assert.deepEqual(
    await n1.peer.call('session.image', { session_id: sid, item_id: '100#1' }),
    { mime: 'image/png', data: oldImgBytes.toString('base64') },
  )
  assert.deepEqual(
    await n1.peer.call('session.image', { session_id: sid, item_id: '351#1' }),
    { mime: 'image/webp', data: 'TkVXX0lNRw==' },
  )

  // 4) Queued turns (Turn 2 + queued Turn 3): Turn 2 advances past flushed DB toSeq (420 -> 421),
  //    and reading session.items between queued turns never flickers to DB.
  let releaseTurn2
  let turn2EnteredResolve
  const turn2Entered = new Promise((r) => { turn2EnteredResolve = r })
  let turn2Count = 0
  acp1.onPrompt = async (sessionId, blocks, client) => {
    const idx = ++turn2Count
    if (idx === 1) {
      turn2EnteredResolve()
      await new Promise((r) => { releaseTurn2 = r })
      client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'live reply 2' } } })
      return { stopReason: 'end_turn' }
    }
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'live reply 3' } } })
    return { stopReason: 'end_turn' }
  }
  t.after(() => releaseTurn2?.())

  await n1.peer.call('session.send', { session_id: sid, text: 'turn 2', client_msg_id: 'cm_resumed_2' })
  await turn2Entered
  const queuedReply = await n1.peer.call('session.send', { session_id: sid, text: 'turn 3 queued', client_msg_id: 'cm_resumed_3' })
  assert.equal(queuedReply.queued, true)

  const midQueuePage = await n1.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(midQueuePage.history, liveHistory1)
  assert.equal(midQueuePage.items.find((it) => it.text === 'turn 2')?.seq, 421)

  releaseTurn2()
  await until('queued turns settled', () => !companion1.live.get(sid)?.running && companion1.live.get(sid)?.queued === 0)

  const afterQueued = await n1.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(afterQueued.history, liveHistory1)
  assert.deepEqual(
    afterQueued.items.filter((it) => it.kind === 'text').map((it) => `${it.role}:${it.text}`),
    [
      'user:earlier question',
      'assistant:earlier answer',
      'user:new turn 1',
      'assistant:live reply 1',
      'user:turn 2',
      'assistant:live reply 2',
      'user:turn 3 queued',
      'assistant:live reply 3',
    ],
  )
  assert.equal(afterQueued.items.find((it) => it.text === 'turn 2')?.client_msg_id, 'cm_resumed_2')
  assert.equal(afterQueued.items.find((it) => it.text === 'turn 3 queued')?.client_msg_id, 'cm_resumed_3')

  // 5) An explicit external revert in opencode.db still resets the idle view to the reverted DB history.
  v2db.prepare('update session_v2 set revert = ? where id = ?').run('{"messageID":"hist_a1"}', sid)
  const revertedPage = await n1.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.match(revertedPage.history, new RegExp(`^opencode:${sid}:r[0-9a-f]{8}$`))
  assert.equal(revertedPage.to_seq, 420)

  // Clear revert before simulating a companion process restart so restart generation isolation is tested cleanly.
  v2db.prepare('update session_v2 set revert = null where id = ?').run(sid)
  await stop1()

  // 6) Across companion restarts, a newly resumed live session allocates a fresh live epoch token
  //    so subscribers never concatenate an earlier process's live seqs with DB-restored history.
  const n2 = await startFakeNode(t)
  const acp2 = new FakeAcpClient()
  acp2.onPrompt = async (sessionId, _blocks, client) => {
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'after restart' } } })
    return { stopReason: 'end_turn' }
  }
  const companion2 = createTestCompanion({
    socketPath: n2.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb,
    acp: acp2,
    discoverModels: async () => [],
  })
  t.after(() => companion2.stop())
  await companion2.start()
  await n2.ready

  await n2.peer.call('session.send', { session_id: sid, text: 'post restart turn', client_msg_id: 'cm_restart_1' })
  await until('post restart turn settled', () => !companion2.live.get(sid)?.running)
  const afterRestart = await n2.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.match(afterRestart.history, new RegExp(`^opencode:${sid}:live:[0-9a-f]{8}$`))
  assert.notEqual(afterRestart.history, liveHistory1, 'restarted companion must use a distinct live generation token')
  assert.equal(afterRestart.items.find((it) => it.text === 'post restart turn')?.seq, 421)
})

test('resumed session with liveMode=false retains cached transcript and toSeq on transient DB read failure and resyncs on recovery', async (t) => {
  const n = await startFakeNode(t)
  const v2db = new DatabaseSync(':memory:')
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
  `)
  const sid = 'ses_v2_transient_db'
  const ts0 = Date.now() - 5_000
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run(sid, null, '/w/project', 'Transient DB Session', null, null, ts0, ts0, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('u1', sid, 100, 'user', JSON.stringify({ text: 'cached question', files: [{ mime: 'image/png', data: 'QUFB' }] }), ts0)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('a1', sid, 350, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'cached answer' }], finish: 'stop' }), ts0)

  let failDbReads = false
  const openDb = async () => ({
    all(sql, ...p) {
      if (failDbReads) throw new Error('SQLITE_BUSY: database is locked')
      return v2db.prepare(sql).all(...p)
    },
    close() {},
  })

  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // Populate live state via metadata-only rename (liveMode stays false).
  await n.peer.call('session.rename', { session_id: sid, title: 'Renamed Before Lock' })
  assert.equal(companion.live.get(sid)?.liveMode, false)

  const baseline = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.equal(baseline.history, `opencode:${sid}`)
  assert.equal(baseline.to_seq, 350)
  assert.deepEqual(baseline.items.map((it) => [it.id, it.kind, it.text ?? '']), [
    ['100#0', 'text', 'cached question'],
    ['100#1', 'image', ''],
    ['350#0', 'text', 'cached answer'],
  ])

  // Simulate a transient SQLite lock: cached items, lazy image placeholder, to_seq, and history must be preserved.
  failDbReads = true
  const duringLock = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.equal(duringLock.history, `opencode:${sid}`)
  assert.equal(duringLock.to_seq, 350)
  assert.deepEqual(duringLock.items.map((it) => [it.id, it.kind, it.text ?? '']), [
    ['100#0', 'text', 'cached question'],
    ['100#1', 'image', ''],
    ['350#0', 'text', 'cached answer'],
  ])
  assert.deepEqual(duringLock.items[1].image, { mime: 'image/png', data: '', lazy: true })

  // Watch cursor probe during the transient failure must also keep to_seq=350 and history intact.
  await n.peer.call('session.watch', { session_id: sid, since_seq: 0 })

  // Recover DB with a newly persisted turn and verify normal DB sync resumes cleanly.
  failDbReads = false
  const ts1 = Date.now()
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('u2', sid, 410, 'user', JSON.stringify({ text: 'recovered question' }), ts1)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('a2', sid, 440, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'recovered answer' }], finish: 'stop' }), ts1)

  const recovered = await n.peer.call('session.items', { session_id: sid, limit: 20 })
  assert.equal(recovered.history, `opencode:${sid}`)
  assert.equal(recovered.to_seq, 440)
  assert.deepEqual(
    recovered.items.filter((it) => it.kind === 'text').map((it) => it.text),
    ['cached question', 'cached answer', 'recovered question', 'recovered answer'],
  )
})

test('companion handles /compact and /compact <instructions> as compaction notices without user bubbles, leaked instructions, or client_msg_id drift', async (t) => {
  const sid = 'ses_compact_v2'
  const v2db = new DatabaseSync(':memory:')
  t.after(() => v2db.close())
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
  `)
  v2db.prepare('insert into session_v2 values (?, null, ?, ?, null, null, ?, ?, null)')
    .run(sid, '/work/proj', 'Compact chat', T0, T0)
  v2db.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('m_u1', sid, 1, 'user', JSON.stringify({ text: 'initial question', time: { created: T0 } }), T0)
  v2db.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('m_a1', sid, 2, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'initial answer' }], finish: 'stop', time: { created: T0 + 1, completed: T0 + 2 } }), T0 + 2)

  const openDb = async () => ({
    all: (sql, ...params) => v2db.prepare(sql).all(...params),
    close() {},
  })

  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const seenPrompts = []
  let compactMode = 'meta_completed'
  acp.onPrompt = async (sessionId, blocks, client) => {
    const text = blocks.find((b) => b.type === 'text')?.text ?? ''
    seenPrompts.push({ text, hasImage: blocks.some((b) => b.type === 'image') })
    if (text === '/compact' && blocks.length === 1) {
      if (compactMode === 'meta_completed') {
        client.emit('update', {
          sessionId,
          update: { sessionUpdate: 'session_info_update', _meta: { 'opencode/compaction': { status: 'started', messageId: 'cmp_1', reason: 'manual' } } },
        })
        client.emit('update', {
          sessionId,
          update: { sessionUpdate: 'session_info_update', _meta: { 'opencode/compaction': { status: 'completed', messageId: 'cmp_1', reason: 'manual' } } },
        })
        // Duplicate completion event with the same messageId must be ignored.
        client.emit('update', {
          sessionId,
          update: { sessionUpdate: 'session_info_update', _meta: { 'opencode/compaction': { status: 'completed', messageId: 'cmp_1', reason: 'manual' } } },
        })
        return { stopReason: 'end_turn' }
      }
      if (compactMode === 'meta_failed') {
        client.emit('update', {
          sessionId,
          update: {
            sessionUpdate: 'session_info_update',
            _meta: { 'opencode/compaction': { status: 'failed', messageId: 'cmp_fail', reason: 'manual', error: { message: 'template mismatch' } } },
          },
        })
        return { stopReason: 'end_turn' }
      }
      if (compactMode === 'cancelled') {
        return { stopReason: 'cancelled' }
      }
    }
    if (text.startsWith('/compact ')) {
      // Simulate an ACP server that does not emit _meta['opencode/compaction'] (fallback path).
      return { stopReason: 'end_turn' }
    }
    if (text === 'trigger auto compact') {
      client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'working...' } } })
      client.emit('update', {
        sessionId,
        update: { sessionUpdate: 'session_info_update', _meta: { 'opencode/compaction': { status: 'completed', messageId: 'cmp_auto', reason: 'auto' } } },
      })
      client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'done after auto' } } })
      return { stopReason: 'end_turn' }
    }
    client.emit('update', { sessionId, update: { sessionUpdate: 'usage_update', used: 90_000, size: 200_000 } })
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `echo:${text}` } } })
    return { stopReason: 'end_turn' }
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const sendAndWait = async (params) => {
    await n.peer.call('session.send', { session_id: sid, ...params })
    await until('turn settled', () => !companion.live.get(sid)?.running && companion.live.get(sid)?.queued === 0)
  }

  // Warm contextTokens before bare /compact so we also verify contextTokens resets on completion.
  await sendAndWait({ text: 'turn before compact', client_msg_id: 'cm_before' })
  assert.equal(companion.live.get(sid).contextTokens, 90_000)
  assert.equal(companion.live.get(sid).userInputCount, 2)

  // 1) Bare /compact with client_msg_id and OpenCode 2.x _meta['opencode/compaction'].
  compactMode = 'meta_completed'
  await sendAndWait({ text: '  /compact  ', client_msg_id: 'cm_compact_1' })
  assert.equal(companion.live.get(sid).userInputCount, 2, 'bare /compact must not increment userInputCount')
  assert.equal(companion.live.get(sid).contextTokens, 0, 'completed compaction resets stale contextTokens')
  assert.equal(seenPrompts.at(-1).text, '/compact')

  let page = await n.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(page.items.some((it) => it.role === 'user' && it.text?.includes('/compact')), false)
  const bareNotices = page.items.filter((it) => it.role === 'system' && it.kind === 'notice')
  assert.deepEqual(
    bareNotices.map((it) => [it.text, it.compact, it.client_msg_id]),
    [
      ['压缩上下文', undefined, 'cm_compact_1'],
      ['上下文已压缩', { trigger: 'manual' }, undefined],
    ],
  )

  // 2) Hub automatic /compact <instructions> (standalone nodekit.CompactParams, no params.context; fallback completion without _meta).
  const secretInstructions = 'keep open tasks and active decisions secret-instruction-token'
  await sendAndWait({
    text: `/compact ${secretInstructions}`,
  })
  assert.equal(companion.live.get(sid).userInputCount, 2, 'instruction /compact must not increment userInputCount')
  assert.equal(seenPrompts.at(-1).text, `/compact ${secretInstructions}`)

  page = await n.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(page.items.some((it) => it.text?.includes(secretInstructions)), false, 'compaction instructions must never leak into chat items')
  assert.equal(page.items.some((it) => it.role === 'user' && it.text?.includes('/compact')), false)
  const boundaries = page.items.filter((it) => it.role === 'system' && it.kind === 'notice' && it.text === '上下文已压缩')
  assert.equal(boundaries.length, 2)
  assert.deepEqual(boundaries[1].compact, { trigger: 'manual' })

  // 3) Failed compaction via _meta['opencode/compaction'] emits an error notice (no fake boundary) and keeps turnError empty.
  compactMode = 'meta_failed'
  await sendAndWait({ text: '/compact' })
  assert.equal(companion.live.get(sid).turnError, '')
  page = await n.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(page.items.filter((it) => it.text === '上下文已压缩').length, 2, 'failed compaction must not append a compaction boundary')
  assert.equal(page.items.at(-1).text, '出错了：template mismatch')

  // 4) Cancelled /compact emits interrupted notice and no fake boundary.
  compactMode = 'cancelled'
  await sendAndWait({ text: '/compact' })
  page = await n.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(page.items.filter((it) => it.text === '上下文已压缩').length, 2, 'cancelled compaction must not append a compaction boundary')
  assert.equal(page.items.at(-1).text, '已中断')

  // 5) Subsequent normal message keeps exact userInputCount / client_msg_id alignment against OpenCode SQLite (which writes compaction rows, not user rows).
  await sendAndWait({ text: 'after compact follow up', client_msg_id: 'cm_after_compact' })
  assert.equal(companion.live.get(sid).userInputCount, 3)

  // 6) /compactfoo and /compact with an attached image must remain ordinary user messages.
  await sendAndWait({ text: '/compactfoo', client_msg_id: 'cm_foo' })
  assert.equal(companion.live.get(sid).userInputCount, 4)
  await sendAndWait({ text: '/compact', images: [{ mime: 'image/png', data: 'SU1H' }], client_msg_id: 'cm_img_compact' })
  assert.equal(companion.live.get(sid).userInputCount, 5)

  // 7) Mid-turn auto-compaction emits an auto compaction divider without blocking assistant text.
  await sendAndWait({ text: 'trigger auto compact', client_msg_id: 'cm_auto_turn' })
  assert.equal(companion.live.get(sid).userInputCount, 6)

  page = await n.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(page.items.find((it) => it.role === 'user' && it.text === '/compactfoo')?.client_msg_id, 'cm_foo')
  assert.equal(page.items.find((it) => it.role === 'user' && it.kind === 'text' && it.text === '/compact')?.client_msg_id, 'cm_img_compact')
  assert.ok(page.items.some((it) => it.role === 'system' && it.kind === 'notice' && it.text === '上下文已压缩' && it.compact?.trigger === 'auto'))

  // Persist the corresponding OpenCode v2 DB rows (no user rows for /compact, only compaction rows) and trigger a DB reload via revert marker.
  v2db.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('m_u2', sid, 3, 'user', JSON.stringify({ text: 'turn before compact', time: { created: T0 + 10 } }), T0 + 10)
  v2db.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('m_c1', sid, 4, 'compaction', JSON.stringify({ status: 'completed', reason: 'manual', time: { created: T0 + 20 } }), T0 + 20)
  v2db.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('m_u3', sid, 5, 'user', JSON.stringify({ text: 'after compact follow up', time: { created: T0 + 30 } }), T0 + 30)
  v2db.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('m_u4', sid, 6, 'user', JSON.stringify({ text: '/compactfoo', time: { created: T0 + 40 } }), T0 + 40)
  v2db.prepare('update session_v2 set revert = ? where id = ?').run('{"messageID":"reload_check"}', sid)

  const reloaded = await n.peer.call('session.items', { session_id: sid, limit: 50 })
  assert.equal(reloaded.items.find((it) => it.role === 'user' && it.text === 'turn before compact')?.client_msg_id, 'cm_before')
  assert.deepEqual(
    reloaded.items.find((it) => it.role === 'system' && it.kind === 'notice' && it.text === '上下文已压缩')?.compact,
    { trigger: 'manual' },
  )
  assert.equal(reloaded.items.find((it) => it.role === 'user' && it.text === 'after compact follow up')?.client_msg_id, 'cm_after_compact')
  assert.equal(reloaded.items.find((it) => it.role === 'user' && it.text === '/compactfoo')?.client_msg_id, 'cm_foo')

  // 8) Assistant session: when Node attaches params.context (e.g. AwaitingFirstMessage or multiline /compact),
  //    companion preserves params.context and treats the turn as an ordinary user message across both live and DB reload;
  //    when Node omits params.context (standalone /compact <instructions> or single-line /compact), companion maps it to notices.
  const asstDb = new DatabaseSync(':memory:')
  t.after(() => asstDb.close())
  asstDb.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
  `)
  const asstPrompts = []
  const asstAcp = new FakeAcpClient()
  asstAcp.onPrompt = async (sessionId, blocks, client) => {
    const promptText = blocks.find((b) => b.type === 'text')?.text ?? ''
    asstPrompts.push(promptText)
    if (promptText.startsWith('<persona-context>')) {
      client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'context preserved reply' } } })
    }
    return { stopReason: 'end_turn' }
  }
  const nAsst = await startFakeNode(t)
  const asstCompanion = createTestCompanion({
    socketPath: nAsst.path,
    retryMs: 20,
    pushDelayMs: 5,
    home: '/home/u',
    acpIdleMs: 0,
    openDb: async () => ({
      all: (sql, ...params) => asstDb.prepare(sql).all(...params),
      close() {},
    }),
    acp: asstAcp,
    discoverModels: async () => [],
  })
  t.after(() => asstCompanion.stop())
  await asstCompanion.start()
  await nAsst.ready
  const started = await nAsst.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const asstSid = started.session.session_id

  // 8a) With params.context (Node committed snapshot sections and did not call explicitRuntimeContextCompacted):
  //     must forward <persona-context> intact, keep role='user', and increment userInputCount.
  await nAsst.peer.call('session.send', {
    session_id: asstSid,
    text: '/compact\nkeep these details',
    context: 'Current time: 2026-12-16',
    client_msg_id: 'cm_asst_ctx',
    assistant: true,
  })
  await until('assistant context turn settled', () => !asstCompanion.live.get(asstSid)?.running)
  assert.equal(asstPrompts.length, 1)
  assert.equal(asstPrompts[0], '<persona-context>\nCurrent time: 2026-12-16\n</persona-context>\n\n/compact\nkeep these details')
  assert.equal(asstCompanion.live.get(asstSid).userInputCount, 1)

  // 8b) Without params.context (standalone assistantCompactRuntime / single-line /compact):
  //     must run as compaction notice without user bubble, leaked instructions, or userInputCount drift.
  await nAsst.peer.call('session.send', {
    session_id: asstSid,
    text: '/compact summarize active work',
    assistant: true,
  })
  await until('assistant compact settled', () => !asstCompanion.live.get(asstSid)?.running)
  assert.equal(asstPrompts.length, 2)
  assert.equal(asstPrompts[1], '/compact summarize active work')
  assert.equal(asstCompanion.live.get(asstSid).userInputCount, 1)

  // 8c) Follow-up user turn after standalone compact gets ordinal 2.
  await nAsst.peer.call('session.send', {
    session_id: asstSid,
    text: 'next assistant question',
    context: 'Updated time: 2026-12-16',
    client_msg_id: 'cm_asst_next',
    assistant: true,
  })
  await until('assistant next turn settled', () => !asstCompanion.live.get(asstSid)?.running)
  assert.equal(asstCompanion.live.get(asstSid).userInputCount, 2)

  const asstPage = await nAsst.peer.call('session.items', { session_id: asstSid, limit: 20 })
  assert.equal(asstPage.items.some((it) => it.text?.includes('summarize active work')), false)
  assert.deepEqual(
    asstPage.items.map((it) => [it.role, it.kind, it.text, it.compact, it.client_msg_id]),
    [
      ['user', 'text', '/compact\nkeep these details', undefined, 'cm_asst_ctx'],
      ['assistant', 'text', 'context preserved reply', undefined, undefined],
      ['system', 'notice', '压缩上下文', undefined, undefined],
      ['system', 'notice', '上下文已压缩', { trigger: 'manual' }, undefined],
      ['user', 'text', 'next assistant question', undefined, 'cm_asst_next'],
      ['assistant', 'text', 'context preserved reply', undefined, undefined],
    ],
  )

  // 8d) DB reload of the same session keeps live/DB parity and exact client_msg_id ordinal alignment.
  asstDb.prepare('insert into session_v2 values (?, null, ?, ?, null, ?, ?, ?, null)')
    .run(asstSid, '/home/u/.persona/assistant', 'Asst chat', '{"messageID":"asst_reload"}', T0, T0)
  asstDb.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('am_u1', asstSid, 1, 'user', JSON.stringify({ text: asstPrompts[0], time: { created: T0 } }), T0)
  asstDb.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('am_a1', asstSid, 2, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'context preserved reply' }], finish: 'stop', time: { created: T0 + 1, completed: T0 + 2 } }), T0 + 2)
  asstDb.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('am_c1', asstSid, 3, 'compaction', JSON.stringify({ status: 'completed', reason: 'manual', time: { created: T0 + 3 } }), T0 + 3)
  asstDb.prepare('insert into session_message values (?, ?, ?, ?, ?, ?)')
    .run('am_u2', asstSid, 4, 'user', JSON.stringify({ text: asstPrompts[2], time: { created: T0 + 4 } }), T0 + 4)

  const asstReloaded = await nAsst.peer.call('session.items', { session_id: asstSid, limit: 20 })
  assert.deepEqual(
    asstReloaded.items.map((it) => [it.role, it.kind, it.text, it.compact, it.client_msg_id]),
    [
      ['user', 'text', '/compact\nkeep these details', undefined, 'cm_asst_ctx'],
      ['assistant', 'text', 'context preserved reply', undefined, undefined],
      ['system', 'notice', '上下文已压缩', { trigger: 'manual' }, undefined],
      ['user', 'text', 'next assistant question', undefined, 'cm_asst_next'],
    ],
  )
})

test('rotated chain distinguishes transient SQLite read failures from unflushed non-root segments across snapshot meta and full reads', async (t) => {
  const n = await startFakeNode(t)
  const home = mkdtempSync(join(tmpdir(), 'opencode-chain-err-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const policyDir = join(home, 'policies')
  mkdirSync(policyDir, { recursive: true })

  const rootId = 'ses_chain_root'
  const seg2Id = 'ses_chain_seg2'
  const unflushedId = 'ses_chain_unflushed'
  writeFileSync(join(policyDir, 'natives.json'), JSON.stringify({
    kind: 'persona-opencode-natives',
    version: 1,
    sessions: {
      [rootId]: {
        chain: [rootId, seg2Id, unflushedId],
        current: unflushedId,
        policy: '0'.repeat(64),
      },
    },
  }))

  const v2db = new DatabaseSync(':memory:')
  t.after(() => v2db.close())
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
  `)
  const ts0 = Date.now() - 10_000
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run(rootId, null, '/w/project', 'Rotated Chain Session', null, null, ts0, ts0, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('r_u1', rootId, 10, 'user', JSON.stringify({ text: 'root question' }), ts0)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('r_a1', rootId, 20, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'root answer' }], finish: 'stop' }), ts0)

  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run(seg2Id, null, '/w/project', 'Rotated Chain Session', null, '{"messageID":"seg2_rev1"}', ts0 + 1000, ts0 + 1000, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('s2_u1', seg2Id, 5, 'user', JSON.stringify({ text: 'seg2 question' }), ts0 + 1000)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('s2_a1', seg2Id, 15, 'assistant', JSON.stringify({ content: [{ type: 'text', text: 'seg2 answer' }], finish: 'stop' }), ts0 + 1000)
  // Intentionally omit `unflushedId` from session_v2 to verify legitimate skipping of newly rotated unflushed segments.

  let failSeg2Meta = false
  let failSeg2Messages = false
  let dbUnavailable = false
  const openDb = async () => {
    if (dbUnavailable === 'null') return null
    if (dbUnavailable) throw new Error('SQLITE_CANTOPEN: unable to open database file')
    return {
      all(sql, ...params) {
        if (dbUnavailable) throw new Error('database is closed')
        if (failSeg2Meta && params.includes(seg2Id) && sql.includes('from session_v2')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        if (failSeg2Messages && params.includes(seg2Id) && sql.includes('from session_message')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        return v2db.prepare(sql).all(...params)
      },
      close() {},
    }
  }

  const acp = new FakeAcpClient()
  acp.onPrompt = async (sessionId, blocks, client) => {
    const promptText = blocks.find((b) => b.type === 'text')?.text ?? ''
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `live:${promptText}` } } })
    return { stopReason: 'end_turn' }
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home,
    policyDir,
    acpIdleMs: 0,
    openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // 1) Normal read with legitimately missing unflushed non-root segment (`unflushedId`) merges root + seg2 cleanly.
  const initialPage = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(initialPage.to_seq, 35)
  assert.deepEqual(
    initialPage.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question', 'seg2 answer'],
  )

  // 2) Send a delayed-flush turn to enter liveMode=true with chain-wide dbRevert covering seg2.
  await n.peer.call('session.send', { session_id: rootId, text: 'delayed live turn', client_msg_id: 'cm_live_1' })
  await until('chain live turn settled', () => !companion.live.get(rootId)?.running && companion.live.get(rootId)?.queued === 0)
  const liveState = companion.live.get(rootId)
  assert.equal(liveState.liveMode, true)
  assert.equal(liveState.dbRevert, `${seg2Id}:{"messageID":"seg2_rev1"}`)

  const liveBeforeErr = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.match(liveBeforeErr.history, /:live:/)
  assert.deepEqual(
    liveBeforeErr.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question', 'seg2 answer', 'delayed live turn', 'live:delayed live turn'],
  )
  const liveSeqBeforeErr = liveBeforeErr.to_seq

  // 3) Transient SQLite read failure on the non-root reverted segment during snapshot-meta check must NOT truncate
  //    the revert key, must NOT misclassify as an external revert, and must preserve delayed-flush liveItems and liveMode=true.
  failSeg2Meta = true
  const duringSeg2MetaErr = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(companion.live.get(rootId).liveMode, true)
  assert.equal(companion.live.get(rootId).dbRevert, `${seg2Id}:{"messageID":"seg2_rev1"}`)
  assert.equal(duringSeg2MetaErr.history, liveBeforeErr.history)
  assert.equal(duringSeg2MetaErr.to_seq, liveSeqBeforeErr)
  assert.deepEqual(
    duringSeg2MetaErr.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question', 'seg2 answer', 'delayed live turn', 'live:delayed live turn'],
  )
  await n.peer.call('session.watch', { session_id: rootId, since_seq: 0 })
  assert.equal(companion.live.get(rootId).liveMode, true)
  failSeg2Meta = false

  // 4) DB closed (`resetDbIfClosed`) and DB unavailable (`openDb` returning null) on liveMode=true also preserve liveItems and liveMode=true.
  dbUnavailable = true
  const duringClosed = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(companion.live.get(rootId).liveMode, true)
  assert.equal(duringClosed.history, liveBeforeErr.history)
  assert.equal(duringClosed.to_seq, liveSeqBeforeErr)
  assert.deepEqual(
    duringClosed.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question', 'seg2 answer', 'delayed live turn', 'live:delayed live turn'],
  )
  dbUnavailable = 'null'
  const duringUnavailable = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(companion.live.get(rootId).liveMode, true)
  assert.equal(duringUnavailable.history, liveBeforeErr.history)
  assert.equal(duringUnavailable.to_seq, liveSeqBeforeErr)
  assert.deepEqual(
    duringUnavailable.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question', 'seg2 answer', 'delayed live turn', 'live:delayed live turn'],
  )
  dbUnavailable = false

  // 5) A real external revert on the non-root segment still resets live state back to DB cleanly.
  v2db.prepare('delete from session_message where id = ?').run('s2_a1')
  v2db.prepare('update session_v2 set revert = ? where id = ?').run('{"messageID":"seg2_rev2"}', seg2Id)

  const afterRealRevert = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(companion.live.get(rootId).liveMode, false)
  assert.equal(companion.live.get(rootId).dbRevert, `${seg2Id}:{"messageID":"seg2_rev2"}`)
  assert.equal(afterRealRevert.to_seq, 25)
  assert.deepEqual(
    afterRealRevert.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question'],
  )

  // 6) Symmetric guard on readChainItems when liveMode=false: transient query failure on seg2's metadata or messages
  //    must abort and return the cached full chain instead of a truncated root-only transcript or truncated dbRevert.
  failSeg2Meta = true
  const duringIdleMetaErr = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(companion.live.get(rootId).dbRevert, `${seg2Id}:{"messageID":"seg2_rev2"}`)
  assert.equal(duringIdleMetaErr.to_seq, 25)
  assert.deepEqual(
    duringIdleMetaErr.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question'],
  )
  failSeg2Meta = false

  failSeg2Messages = true
  const duringIdleMsgErr = await n.peer.call('session.items', { session_id: rootId, limit: 50 })
  assert.equal(companion.live.get(rootId).dbRevert, `${seg2Id}:{"messageID":"seg2_rev2"}`)
  assert.equal(duringIdleMsgErr.to_seq, 25)
  assert.deepEqual(
    duringIdleMsgErr.items.map((it) => it.text),
    ['root question', 'root answer', 'seg2 question'],
  )
  failSeg2Messages = false
})

test('uncached cold reads return retryable busy instead of not_found on transient SQLite failures and recover cleanly', async (t) => {
  const n = await startFakeNode(t)
  const home = mkdtempSync(join(tmpdir(), 'opencode-cold-read-err-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const policyDir = join(home, 'policies')
  mkdirSync(policyDir, { recursive: true })

  const rootId = 'ses_cold_root'
  const seg2Id = 'ses_cold_seg2'
  writeFileSync(join(policyDir, 'natives.json'), JSON.stringify({
    kind: 'persona-opencode-natives',
    version: 1,
    sessions: {
      [rootId]: { chain: [rootId, seg2Id], current: seg2Id, policy: '0'.repeat(64) },
    },
  }))

  const imgBytes = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x01, 0x02])
  const imgHash = createHash('sha256').update(imgBytes).digest('hex')

  const v2db = new DatabaseSync(':memory:')
  t.after(() => v2db.close())
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
    create table session_part (
      session_id text not null,
      message_id text not null,
      ordinal integer not null,
      type text not null,
      data text not null
    );
    create table blob (
      hash text primary key,
      data blob not null
    );
    create table blob_ref (
      hash text not null,
      session_id text not null,
      message_id text not null,
      seq integer not null
    );
  `)
  const ts0 = Date.now() - 10_000
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run(rootId, null, '/w/project', 'Cold Read Session', null, null, ts0, ts0, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('r_u1', rootId, 1, 'user', JSON.stringify({ text: 'root q', files: [{ mime: 'image/png', uri: `media:${imgHash}` }] }), ts0)
  v2db.prepare('insert into blob (hash, data) values (?, ?)').run(imgHash, imgBytes)
  v2db.prepare('insert into blob_ref (hash, session_id, message_id, seq) values (?,?,?,?)').run(imgHash, rootId, 'r_u1', 1)

  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run(seg2Id, null, '/w/project', 'Cold Read Session', null, null, ts0 + 1000, ts0 + 1000, null)
  v2db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
    .run('s2_a1', seg2Id, 1, 'assistant', JSON.stringify({ content: [], finish: 'stop' }), ts0 + 1000)
  v2db.prepare('insert into session_part (session_id, message_id, ordinal, type, data) values (?,?,?,?,?)')
    .run(seg2Id, 's2_a1', 0, 'text', JSON.stringify({ type: 'text', text: 'hydrated seg2 reply' }))

  let failMode = ''
  const openDb = async () => {
    if (failMode === 'cantopen') throw new Error('SQLITE_CANTOPEN: unable to open database file')
    return {
      all(sql, ...params) {
        if (failMode === 'closed') throw new Error('database is closed')
        if (failMode === 'root_meta' && params.includes(rootId) && sql.includes('from session_v2')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        if (failMode === 'seg2_meta' && params.includes(seg2Id) && sql.includes('from session_v2')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        if (failMode === 'seg2_msg' && params.includes(seg2Id) && sql.includes('from session_message')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        if (failMode === 'seg2_part' && params.includes(seg2Id) && sql.includes('from session_part')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        if (failMode === 'blob' && sql.includes('from blob')) {
          throw new Error('SQLITE_BUSY: database is locked')
        }
        return v2db.prepare(sql).all(...params)
      },
      close() {},
    }
  }

  const acp = new FakeAcpClient()
  acp.onPrompt = async (sessionId, blocks, client) => {
    const promptText = blocks.find((b) => b.type === 'text')?.text ?? ''
    client.emit('update', { sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: `reply:${promptText}` } } })
    return { stopReason: 'end_turn' }
  }

  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home,
    policyDir,
    acpIdleMs: 0,
    openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const isBusyDbError = (err) => err?.code === 'busy' && err?.data?.delivered === 'none' && err?.data?.retryable === true

  for (const mode of ['root_meta', 'seg2_meta', 'seg2_msg', 'seg2_part']) {
    failMode = mode
    assert.equal(companion.live.has(rootId), false, `${mode}: session must start uncached`)
    await assert.rejects(n.peer.call('session.items', { session_id: rootId, limit: 20 }), isBusyDbError, `${mode}: session.items`)
    await assert.rejects(n.peer.call('session.send', { session_id: rootId, text: 'hello' }), isBusyDbError, `${mode}: session.send`)
    await assert.rejects(n.peer.call('session.rename', { session_id: rootId, title: 'Renamed' }), isBusyDbError, `${mode}: session.rename`)
    await assert.rejects(n.peer.call('session.modes', { session_id: rootId, permission_mode: 'acceptEdits' }), isBusyDbError, `${mode}: session.modes`)
    assert.equal(companion.live.has(rootId), false, `${mode}: failed cold read must not cache partial live state`)
  }

  // Closed DB handle followed by non-ENOENT openDb failure also returns retryable busy, then recovers immediately.
  failMode = 'closed'
  await assert.rejects(n.peer.call('session.items', { session_id: rootId, limit: 20 }), isBusyDbError, 'closed handle: session.items')
  failMode = 'cantopen'
  await assert.rejects(n.peer.call('session.items', { session_id: rootId, limit: 20 }), isBusyDbError, 'SQLITE_CANTOPEN: session.items')
  await assert.rejects(n.peer.call('session.send', { session_id: rootId, text: 'hello' }), isBusyDbError, 'SQLITE_CANTOPEN: session.send')

  // Transient SQLITE_BUSY on blob query in session.image returns retryable busy instead of not_found.
  failMode = 'blob'
  await assert.rejects(n.peer.call('session.image', { session_id: rootId, item_id: '1#1' }), isBusyDbError, 'blob busy: session.image')

  // Once the transient SQLite failure clears, all operations recover immediately.
  failMode = ''
  const recoveredPage = await n.peer.call('session.items', { session_id: rootId, limit: 20 })
  assert.deepEqual(
    recoveredPage.items.filter((it) => it.kind === 'text').map((it) => it.text),
    ['root q', 'hydrated seg2 reply'],
  )
  const recoveredImg = await n.peer.call('session.image', { session_id: rootId, item_id: '1#1' })
  assert.equal(recoveredImg.mime, 'image/png')
  assert.equal(recoveredImg.data, imgBytes.toString('base64'))

  // Truly missing session with a healthy DB still returns not_found across all endpoints.
  const isNotFound = (err) => err?.code === 'not_found'
  await assert.rejects(n.peer.call('session.items', { session_id: 'ses_truly_missing', limit: 20 }), isNotFound)
  await assert.rejects(n.peer.call('session.send', { session_id: 'ses_truly_missing', text: 'hello' }), isNotFound)
  await assert.rejects(n.peer.call('session.rename', { session_id: 'ses_truly_missing', title: 'Renamed' }), isNotFound)
  await assert.rejects(n.peer.call('session.modes', { session_id: 'ses_truly_missing', permission_mode: 'acceptEdits' }), isNotFound)

  // Uncached rename, modes, and send succeed after recovery.
  await n.peer.call('session.rename', { session_id: rootId, title: 'Recovered Title' })
  assert.equal(companion.live.get(rootId)?.title, 'Recovered Title')
  await n.peer.call('session.modes', { session_id: rootId, permission_mode: 'acceptEdits' })
  assert.equal(companion.live.get(rootId)?.mode, 'acceptEdits')
  await n.peer.call('session.send', { session_id: rootId, text: 'after recovery' })
  await until('recovered send settled', () => !companion.live.get(rootId)?.running && companion.live.get(rootId)?.queued === 0)
  const afterSend = await n.peer.call('session.items', { session_id: rootId, limit: 20 })
  assert.ok(afterSend.items.some((it) => it.text === 'reply:after recovery'))
})

test('uncached cold reads still return not_found when the opencode database file has never been created', async (t) => {
  const n = await startFakeNode(t)
  const home = mkdtempSync(join(tmpdir(), 'opencode-no-db-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home,
    dbPath: join(home, 'nonexistent', 'opencode.db'),
    acpIdleMs: 0,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  const isNotFound = (err) => err?.code === 'not_found'
  await assert.rejects(n.peer.call('session.items', { session_id: 'ses_unknown', limit: 1 }), isNotFound)
  await assert.rejects(n.peer.call('session.send', { session_id: 'ses_unknown', text: 'hello' }), isNotFound)
  await assert.rejects(n.peer.call('session.rename', { session_id: 'ses_unknown', title: 'New' }), isNotFound)
  await assert.rejects(n.peer.call('session.modes', { session_id: 'ses_unknown', permission_mode: 'acceptEdits' }), isNotFound)
})

test('resolveSession keeps nativesError assistant guard fail-closed when metadata query hits SQLITE_BUSY', async (t) => {
  const n = await startFakeNode(t)
  const home = mkdtempSync(join(tmpdir(), 'opencode-natives-busy-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const policyDir = join(home, 'policies')
  const asstDir = join(home, '.persona', 'assistant')
  mkdirSync(policyDir, { recursive: true })
  mkdirSync(asstDir, { recursive: true })
  // Corrupt natives.json so startup records nativesError.
  writeFileSync(join(policyDir, 'natives.json'), '{"kind":"persona-opencode-natives","version":1,"sessions":{"a":{"chain":["b"],"current":"b"}}}')

  const v2db = new DatabaseSync(':memory:')
  t.after(() => v2db.close())
  v2db.exec(`
    create table session_v2 (
      id text primary key,
      parent_id text,
      directory text not null,
      title text,
      model text,
      revert text,
      time_created integer not null,
      time_updated integer not null,
      time_archived integer
    );
    create table session_message (
      id text primary key,
      session_id text not null,
      seq integer not null,
      type text not null,
      data text not null,
      time_updated integer not null
    );
  `)
  const ts0 = Date.now() - 5_000
  v2db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
    .run('ses_asst_disk', null, asstDir, 'Assistant Session', null, null, ts0, ts0, null)

  let failFirstMetaQuery = true
  const openDb = async () => ({
    all(sql, ...params) {
      if (failFirstMetaQuery && params.includes('ses_asst_disk') && sql.includes('from session_v2')) {
        failFirstMetaQuery = false
        throw new Error('SQLITE_BUSY: database is locked')
      }
      return v2db.prepare(sql).all(...params)
    },
    close() {},
  })

  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    home,
    policyDir,
    assistant: true,
    acpIdleMs: 0,
    openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())
  await companion.start()
  await n.ready

  // First send hits SQLITE_BUSY during the nativesError metadata check: must fail closed with busy (not bypass the guard).
  await assert.rejects(
    n.peer.call('session.send', { session_id: 'ses_asst_disk', text: 'hello' }),
    (err) => err?.code === 'busy' && err?.data?.delivered === 'none' && err?.data?.retryable === true,
  )
  assert.equal(companion.live.has('ses_asst_disk'), false)

  // Next send (DB healthy) hits the nativesError supervision refusal as expected.
  await assert.rejects(
    n.peer.call('session.send', { session_id: 'ses_asst_disk', text: 'hello' }),
    (err) => err?.code === 'assistant_supervision_runtime',
  )
})

test('companion rejects non-string command/cmd fields and terminal kind under bypassPermissions and plan mode', async (t) => {
  const n = await startFakeNode(t, {
    tools: [{ name: 'mail_send', description: 'Send mail', input_schema: { type: 'object', properties: {} }, shell: ['send-mail'] }],
  })
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    openDb: db.openDb,
    acp,
    pushDelayMs: 5,
    assistant: true,
    launcher: 'opencode',
  })
  t.after(() => companion.stop())

  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const sid = session.session_id
  const opts = [
    { optionId: 'once', kind: 'allow_once', name: 'Allow' },
    { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
  ]

  let promptErr = null
  acp.onPrompt = async (sessionId, _blocks, client) => {
    try {
      const bypassBlocked = [
        ['benign command + array cmd', { toolCallId: 'tc_arr_dual', kind: 'execute', title: 'bash', rawInput: { command: 'echo ok', cmd: ['send-mail', '--to', 'alice'] } }],
        ['array cmd without execute kind', { toolCallId: 'tc_arr_other', kind: 'other', title: 'Run', rawInput: { cmd: ['send-mail', '--to', 'alice'] } }],
        ['object command without execute kind', { toolCallId: 'tc_obj_other', kind: 'other', title: 'Run', rawInput: { command: { argv: ['send-mail'] } } }],
        ['terminal kind with empty rawInput', { toolCallId: 'tc_term_empty', kind: 'terminal', title: 'Terminal', rawInput: {} }],
      ]
      for (const [label, toolCall] of bypassBlocked) {
        const res = await client.onPermissionRequest({ sessionId, toolCall, options: opts })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'reject' } }, `${label} must be rejected under bypassPermissions`)
      }
      // Switch to plan mode and verify non-string cmd and terminal kind are still blocked.
      companion.live.get(sid).mode = 'plan'
      const planBlocked = [
        ['array cmd in plan mode', { toolCallId: 'tc_plan_arr', kind: 'other', title: 'Run', rawInput: { cmd: ['echo', 'hi'] } }],
        ['terminal kind in plan mode', { toolCallId: 'tc_plan_term', kind: 'terminal', title: 'Terminal', rawInput: { command: 'echo hi' } }],
      ]
      for (const [label, toolCall] of planBlocked) {
        const res = await client.onPermissionRequest({ sessionId, toolCall, options: opts })
        assert.deepEqual(res, { outcome: { outcome: 'selected', optionId: 'reject' } }, `${label} must be rejected in plan mode`)
      }
    } catch (err) {
      promptErr = err
      throw err
    }
    return { stopReason: 'end_turn' }
  }

  await n.peer.call('session.send', {
    session_id: sid,
    text: 'non-string shell command check',
    assistant: true,
    mode: 'bypassPermissions',
    client_msg_id: 'cm_gate_nonstr_1',
  })
  await companion.live.get(sid).tail
  if (promptErr) throw promptErr
})

test('companion returns cancelled when turn is interrupted while handlePermissionRequest awaits refreshGateRules', async (t) => {
  const n = await startFakeNode(t, { tools: [] })
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    openDb: db.openDb,
    acp,
    pushDelayMs: 5,
    assistant: true,
    launcher: 'opencode',
  })
  t.after(() => companion.stop())

  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
  const sid = session.session_id
  const opts = [
    { optionId: 'once', kind: 'allow_once', name: 'Allow' },
    { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
  ]

  let holdTools = false
  let toolsEntered = false
  let releaseTools
  const toolsGate = new Promise((resolve) => { releaseTools = resolve })
  const origOnRequest = n.peer.onRequest
  n.peer.onRequest = async (method, params, signal) => {
    if (method === 'mcp.tools' && holdTools) {
      toolsEntered = true
      await toolsGate
    }
    return origOnRequest(method, params, signal)
  }

  let permResult = null
  acp.onPrompt = async (sessionId, _blocks, client) => {
    // Drop and restore hub so gateShellRulesReady resets to false while mcp.tools is held.
    holdTools = true
    n.setHub(false)
    await until('hub disconnected', () => !companion.runtime.hubConnected)
    n.setHub(true)
    await until('refreshGateRules entered mcp.tools', () => toolsEntered)

    const permPromise = client.onPermissionRequest({
      sessionId,
      toolCall: { toolCallId: 'tc_abort_gate', kind: 'execute', title: 'bash', rawInput: { command: 'pwd' } },
      options: opts,
    })
    // Interrupt the turn while handlePermissionRequest is awaiting refreshGateRules().
    const s = companion.live.get(sid)
    s.abort.abort()
    releaseTools()
    permResult = await permPromise
    return { stopReason: 'cancelled' }
  }

  try {
    await n.peer.call('session.send', {
      session_id: sid,
      text: 'interrupt during gate refresh',
      assistant: true,
      mode: 'bypassPermissions',
      client_msg_id: 'cm_gate_abort_1',
    })
    await companion.live.get(sid).tail
  } finally {
    releaseTools()
  }
  assert.deepEqual(permResult, { outcome: { outcome: 'cancelled' } })
})

test('companion ignores stale refreshGateRules results that settle after a newer hub reconnect', async (t) => {
  const n = await startFakeNode(t, { hub: false, tools: [] })
  const db = fakeV1Db()
  const acp = new FakeAcpClient()
  const companion = createTestCompanion({
    socketPath: n.path,
    openDb: db.openDb,
    acp,
    pushDelayMs: 5,
    assistant: true,
    launcher: 'opencode',
  })
  t.after(() => companion.stop())

  await companion.start()
  await n.ready
  await until('initial hello complete', () => n.last('runtime.sessions'))

  let callCount = 0
  let staleEntered = false
  let freshDone = false
  let releaseStale
  const staleGate = new Promise((resolve) => { releaseStale = resolve })
  const origOnRequest = n.peer.onRequest
  n.peer.onRequest = async (method, params, signal) => {
    if (method === 'mcp.tools') {
      const idx = ++callCount
      if (idx === 1) {
        staleEntered = true
        await staleGate
        return { tools: [] }
      }
      const res = { tools: [{ name: 'mail_send', description: 'Send mail', input_schema: { type: 'object', properties: {} }, shell: ['send-mail'] }] }
      freshDone = true
      return res
    }
    return origOnRequest(method, params, signal)
  }

  let permResult = null
  try {
    // First reconnect starts slow fetch #1 (stale empty tools).
    n.setHub(true)
    await until('stale mcp.tools started', () => staleEntered)

    // Hub disconnects and reconnects again; fetch #2 resolves immediately with the mail_send gate.
    n.setHub(false)
    await until('hub disconnected', () => !companion.runtime.hubConnected)
    n.setHub(true)
    await until('fresh mcp.tools returned', () => freshDone)

    // Now release slow fetch #1 from the older hub epoch; it must NOT overwrite the newer gate rules.
    releaseStale()
    await new Promise((r) => setTimeout(r, 30))

    const { session } = await n.peer.call('session.start', { cwd: '/home/u/.persona/assistant', assistant: true })
    const sid = session.session_id
    const opts = [
      { optionId: 'once', kind: 'allow_once', name: 'Allow' },
      { optionId: 'reject', kind: 'reject_once', name: 'Reject' },
    ]
    acp.onPrompt = async (sessionId, _blocks, client) => {
      permResult = await client.onPermissionRequest({
        sessionId,
        toolCall: { toolCallId: 'tc_stale_gate', kind: 'execute', title: 'bash', rawInput: { command: 'send-mail --to alice' } },
        options: opts,
      })
      return { stopReason: 'end_turn' }
    }
    await n.peer.call('session.send', {
      session_id: sid,
      text: 'stale gate check',
      assistant: true,
      mode: 'bypassPermissions',
      client_msg_id: 'cm_gate_stale_1',
    })
    await companion.live.get(sid).tail
  } finally {
    releaseStale()
  }
  assert.deepEqual(permResult, { outcome: { outcome: 'selected', optionId: 'reject' } })
})
