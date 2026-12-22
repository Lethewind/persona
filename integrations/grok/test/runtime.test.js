import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { chmod, mkdir, mkdtemp, readFile, realpath, rm, stat, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createGrokRuntime, isConversationDir } from '../lib/runtime.js'
import { parseTranscript, parseTsMs } from '../lib/map.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const ID = `grok-chat-${RAW}`
const CATALOG = [{ modelId: 'fast-model', name: 'Fast model', _meta: { reasoningEffort: 'high', reasoningEfforts: [{ id: 'low' }, { id: 'high' }, { id: 'xhigh' }] } }]
class FakeAcp extends EventEmitter {
  generation = 1
  calls = []
  prompts = []
  state = { model: 'fast-model', reasoning_effort: 'high' }
  async ready() { return { _meta: { modelState: { currentModelId: this.state.model, availableModels: CATALOG } } } }
  config() { return { models: { currentModelId: this.state.model, availableModels: CATALOG }, configOptions: Object.entries(this.state).map(([id, currentValue]) => ({ id, currentValue })) } }
  async call(method, params, timeout) {
    this.calls.push({ method, params })
    if (method === 'session/new') return { sessionId: RAW, ...this.config() }
    if (method === 'session/load') return this.config()
    if (method === 'session/set_config_option') { assert.equal(typeof params.value, 'string'); this.state[params.configId] = params.value; return this.config() }
    if (method === '_x.ai/session/rename') {
      const file = join(this.grokHome, 'sessions', encodeURIComponent(params.cwd), params.sessionId, 'summary.json')
      const summary = JSON.parse(await readFile(file, 'utf8'))
      // Grok preserves an existing summary on later renames; generated_title is the current manual name.
      await writeFile(file, JSON.stringify({ ...summary, generated_title: params.title, session_summary: summary.session_summary || params.title,
        title_is_manual: true, updated_at: new Date().toISOString() }))
      return { success: true }
    }
    if (method === 'session/prompt') return new Promise((resolve, reject) => {
      const timer = timeout ? setTimeout(() => reject(new Error('Grok session/prompt timed out')), timeout) : null
      this.prompts.push({ params, resolve: (value) => { clearTimeout(timer); resolve(value) }, reject: (error) => { clearTimeout(timer); reject(error) } })
    })
    return {}
  }
  notify(method) { if (method === 'session/cancel') this.prompts.at(-1)?.resolve({ stopReason: 'cancelled' }) }
  update(update) { this.emit('notification', 'session/update', { sessionId: RAW, update }) }
  async stop() { for (const p of this.prompts) p.resolve({ stopReason: 'cancelled' }) }
}

async function fixture(t, opts = {}) {
  const home = await mkdtemp(join(tmpdir(), 'persona-grok-test-'))
  const cwd = join(home, '.persona', 'assistant')
  await mkdir(cwd, { recursive: true })
  const node = await startFakeNode(t, { strict: true, tools: [{ name: 'test_tool', description: 'A harmless test', input_schema: { type: 'object' } }] })
  const acp = new FakeAcp()
  acp.grokHome = join(home, '.grok')
  const runtime = createGrokRuntime({ home, env: {}, grokHome: join(home, '.grok'), socketPath: node.path, acp, model: 'fast-model', effort: 'xhigh', refreshMs: 60_000, ...opts })
  runtime.start()
  await node.ready
  t.after(async () => { await runtime.stop(); await rm(home, { recursive: true, force: true }) })
  const start = () => node.peer.call('session.start', { cwd, assistant: true, permission_mode: 'bypassPermissions' })
  const send = (text, extra = {}) => node.peer.call('session.send', { session_id: ID, text, ...extra })
  const done = async (text = 'Reply') => {
    acp.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } })
    acp.prompts.at(-1).resolve({ stopReason: 'end_turn' })
    await until('turn settled', () => !runtime.sessions.get(ID).running)
  }
  return { home, cwd, node, acp, runtime, start, send, done }
}

async function nativeSummary(f) {
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(f.cwd), RAW)
  const file = join(dir, 'summary.json')
  await mkdir(dir, { recursive: true })
  await writeFile(file, JSON.stringify({ info: { id: RAW, cwd: f.cwd }, generated_title: 'Original title', session_summary: 'An earlier conversation summary',
    current_model_id: 'fast-model', reasoning_effort: 'xhigh', updated_at: new Date().toISOString() }))
  return { dir, file }
}

test('the native process uses the selected Grok home while retaining its login environment', async (t) => {
  const home = await mkdtemp(join(tmpdir(), 'persona-grok-env-'))
  const grokHome = join(home, 'custom-grok')
  const output = join(home, 'child-env.json')
  const script = `
    const { createInterface } = require('node:readline');
    require('node:fs').writeFileSync(process.argv[1], JSON.stringify({
      grokHome: process.env.GROK_HOME, path: process.env.PATH, home: process.env.HOME,
    }), { mode: 0o600 });
    createInterface({ input: process.stdin }).on('line', (line) => {
      const msg = JSON.parse(line);
      if (msg.method === 'initialize') process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: msg.id,
        result: { agentCapabilities: { _meta: { 'x.ai/hooks': { blockingEvents: ['pre_tool_use'] } } } },
      }) + '\\n');
    });
  `
  const runtime = createGrokRuntime({ home, env: {}, grokHome, bin: process.execPath, args: ['-e', script, output] })
  t.after(async () => { await runtime.stop(); await rm(home, { recursive: true, force: true }) })
  await runtime.driver.models()
  const observed = JSON.parse(await readFile(output, 'utf8'))
  assert.equal(observed.grokHome, grokHome)
  assert.equal(observed.path, process.env.PATH)
  assert.equal(observed.home, process.env.HOME)
})

test('session rename advertises support, publishes the native title, and survives scans and rediscovery', async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.rename, true)
  await f.start()
  await f.node.peer.call('session.modes', { session_id: ID, permission_mode: 'plan' })
  const { dir, file } = await nativeSummary(f)
  const transcript = [
    { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Keep this question' } },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Keep this answer' } },
  ].map((update) => JSON.stringify({ method: 'session/update', params: { update } })).join('\n') + '\n'
  await writeFile(join(dir, 'updates.jsonl'), transcript)
  const metadata = await readFile(join(dir, 'persona-runtime.json'), 'utf8')
  assert.equal((await f.runtime.driver.listSessions())[0].title, 'Original title')
  const priorCalls = f.acp.calls.length
  assert.deepEqual(await f.node.peer.call('session.rename', { session_id: ID, title: '  修复后的标题  ' }), { ok: true })
  assert.deepEqual(f.acp.calls.slice(priorCalls), [{ method: '_x.ai/session/rename', params: { sessionId: RAW, title: '修复后的标题', cwd: f.cwd } }])
  await until('renamed title pushed', () => f.node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === ID)?.title === '修复后的标题')
  const summary = JSON.parse(await readFile(file, 'utf8'))
  assert.equal(summary.generated_title, '修复后的标题')
  assert.equal(summary.session_summary, 'An earlier conversation summary')
  assert.equal(summary.title_is_manual, true)
  assert.equal((await f.runtime.driver.listSessions())[0].title, '修复后的标题')
  await f.node.peer.call('session.rename', { session_id: ID, title: '最终标题' })
  const restarted = createGrokRuntime({ home: f.home, env: {}, grokHome: f.acp.grokHome, acp: new FakeAcp() })
  t.after(() => restarted.stop())
  const restored = (await restarted.driver.listSessions())[0]
  assert.equal(restored.session_id, ID)
  assert.equal(restored.title, '最终标题')
  assert.equal(restored.permission_mode, 'plan')
  assert.equal(restored.model, 'fast-model')
  assert.equal(restored.effort, 'xhigh')
  assert.equal(restarted.sessions.get(ID).assistant, true)
  assert.deepEqual((await restarted.driver.items({ session_id: ID })).items.map((i) => i.text), ['Keep this question', 'Keep this answer'])
  assert.equal(await readFile(join(dir, 'updates.jsonl'), 'utf8'), transcript)
  assert.equal(await readFile(join(dir, 'persona-runtime.json'), 'utf8'), metadata)
})

test('renaming during an active prompt does not interrupt or restart the conversation', async (t) => {
  const f = await fixture(t)
  await f.start()
  await nativeSummary(f)
  await f.send('Keep working', { client_msg_id: 'ongoing' })
  await until('prompt starts', () => f.acp.prompts.length === 1)
  const pending = f.acp.prompts[0]
  const notifications = []
  const notify = f.acp.notify.bind(f.acp)
  f.acp.notify = (...args) => { notifications.push(args); return notify(...args) }
  const priorCalls = f.acp.calls.length
  await f.node.peer.call('session.rename', { session_id: ID, title: 'Work in progress' })
  assert.deepEqual(f.acp.calls.slice(priorCalls).map((c) => c.method), ['_x.ai/session/rename'])
  assert.deepEqual(notifications, [])
  assert.equal(f.runtime.sessions.get(ID).running, true)
  assert.equal(f.acp.prompts.length, 1)
  assert.equal(f.acp.prompts[0], pending)
  await until('working renamed title pushed', () => f.node.last('runtime.sessions')?.sessions?.some((s) => s.session_id === ID && s.title === 'Work in progress' && s.status === 'working'))
  await f.done('Still completed normally')
  await f.runtime.sessions.get(ID).tail
  assert.equal((await f.runtime.driver.listSessions())[0].title, 'Work in progress')
  assert.deepEqual(f.runtime.sessions.get(ID).items.map((i) => i.text), ['Keep working', 'Still completed normally'])
})

test('rename rejects invalid titles and unavailable conversations before calling Grok', async (t) => {
  const f = await fixture(t)
  await f.start()
  const priorCalls = f.acp.calls.length
  for (const title of ['', ' \n\t ', null, 42, { title: 'Wrong type' }]) {
    await assert.rejects(f.node.peer.call('session.rename', { session_id: ID, title }), (error) => error.code === 'invalid_params')
  }
  await assert.rejects(f.node.peer.call('session.rename', { session_id: 'grok-chat-00000000-0000-4000-8000-000000000000', title: 'Missing' }), (error) => error.code === 'not_found')
  assert.equal(f.acp.calls.length, priorCalls)
})

test('failed or unacknowledged native rename keeps the old title and native record', async (t) => {
  const f = await fixture(t)
  await f.start()
  const { file } = await nativeSummary(f)
  assert.equal((await f.runtime.driver.listSessions())[0].title, 'Original title')
  const original = await readFile(file, 'utf8')
  const call = f.acp.call.bind(f.acp)
  for (const result of [new Error('Rename unavailable'), {}, { success: false }]) {
    f.acp.call = async (method, ...args) => {
      if (method !== '_x.ai/session/rename') return call(method, ...args)
      if (result instanceof Error) throw result
      return result
    }
    await assert.rejects(f.node.peer.call('session.rename', { session_id: ID, title: 'Do not publish' }), /Rename unavailable|did not rename/)
    assert.equal(f.runtime.sessions.get(ID).title, 'Original title')
    assert.equal((await f.runtime.driver.listSessions())[0].title, 'Original title')
    assert.equal(await readFile(file, 'utf8'), original)
  }
})

test('the assistant launcher is named for people and says only the Agent launcher it was set up for', async (t) => {
  const plain = await fixture(t)
  assert.deepEqual(plain.node.hello.launchers, [{ name: 'grok-chat', agent: 'grok', display_name: 'Grok', model: 'fast-model' }])
  const f = await fixture(t, { displayName: 'Grok assistant', assistantFor: 'grok' })
  assert.deepEqual(f.node.hello.launchers, [{ name: 'grok-chat', agent: 'grok', display_name: 'Grok assistant', assistant_for: 'grok', model: 'fast-model' }])
  await f.start()
  const changed = await until('launchers with models', () => f.node.all('runtime.launchers').at(-1)?.launchers?.[0]?.models)
  assert.equal(f.node.last('runtime.launchers').launchers[0].assistant_for, 'grok')
  assert.equal(f.node.last('runtime.launchers').launchers[0].display_name, 'Grok assistant')
  assert.ok(changed.some((m) => m.id === 'fast-model'))
  for (const assistantFor of ['bad name!', 'grok-chat']) assert.throws(() => createGrokRuntime({ acp: new FakeAcp(), assistantFor }), /assistant-for/)
})

test('assistant startup selects exact model/effort and forwards context, images and scoped tools', async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.assistant, true)
  assert.equal(f.node.hello.launcher, 'grok-chat')
  const { session } = await f.start()
  assert.equal(session.model, 'fast-model')
  assert.equal(session.effort, 'xhigh')
  assert.deepEqual(f.acp.calls.find((c) => c.method === 'session/set_config_option').params, { sessionId: RAW, configId: 'reasoning_effort', value: 'xhigh' })
  const servers = f.acp.calls.find((c) => c.method === 'session/load').params.mcpServers
  assert.equal(servers.length, 1)
  assert.equal(servers[0].name, 'persona')
  const response = await fetch(servers[0].url, { method: 'POST', headers: Object.fromEntries(servers[0].headers.map((h) => [h.name, h.value])),
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'test_tool', arguments: { a: 1 } } }) })
  assert.equal((await response.json()).result.content[0].text, 'test_tool ran')
  assert.deepEqual(f.node.toolCalls[0], { name: 'test_tool', args: { a: 1 }, session_id: ID, assistant: true })
  const unauthorized = await fetch(servers[0].url, { method: 'POST', body: '{}' })
  assert.equal(unauthorized.status, 401)
  await f.send('Hello', { client_msg_id: 'msg-1', context: '<persona-context>private snapshot</persona-context>', images: [{ data: 'aGVsbG8=', media_type: 'image/png' }] })
  await until('prompt sent', () => f.acp.prompts.length)
  assert.equal(f.acp.prompts[0].params.prompt[0].text, '<persona-context>private snapshot</persona-context>\n\nHello')
  assert.deepEqual(f.acp.prompts[0].params.prompt[1], { type: 'image', data: 'aGVsbG8=', mimeType: 'image/png' })
  assert.equal(f.runtime.sessions.get(ID).items[0].text, 'Hello')
  assert.equal(f.runtime.sessions.get(ID).items[0].client_msg_id, 'msg-1')
  const imagePage = await f.node.peer.call('session.items', { session_id: ID })
  const picture = imagePage.items.find((i) => i.kind === 'image')
  assert.equal(picture.image.lazy, true)
  assert.equal(picture.image.data, '')
  const image = await f.node.peer.call('session.image', { session_id: ID, item_id: picture.id })
  assert.deepEqual(image, { mime: 'image/png', data: 'aGVsbG8=' })
  await f.done()
})

test('tool boundaries reset streaming text; continuations keep the same session and deduplicate sends', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.node.peer.call('session.watch', { session_id: ID })
  await f.send('First', { client_msg_id: 'one' })
  await f.send('First', { client_msg_id: 'one' })
  await until('first prompt', () => f.acp.prompts.length === 1)
  f.acp.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Preparing' } })
  await until('first stream', () => f.node.last('session.delta')?.text === 'Preparing')
  f.acp.update({ sessionUpdate: 'tool_call', toolCallId: 't1', title: 'read_file', rawInput: { path: '/example' } })
  f.acp.update({ sessionUpdate: 'tool_call_update', toolCallId: 't1', status: 'completed', content: [{ type: 'content', content: { type: 'text', text: 'file' } }] })
  await f.done('Complete')
  const texts = f.runtime.sessions.get(ID).items.filter((i) => i.role === 'assistant' && i.kind === 'text').map((i) => i.text)
  assert.deepEqual(texts, ['Preparing', 'Complete'])
  await f.send('Second', { client_msg_id: 'two' })
  await until('second prompt', () => f.acp.prompts.length === 2)
  assert.equal(f.acp.prompts[1].params.sessionId, RAW)
  await f.done('Second reply')
  assert.equal(f.acp.calls.filter((c) => c.method === 'session/new').length, 1)
})

test('interrupt cancels the active turn, drops queued turns, and allows a later retry', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('First')
  await until('first prompt', () => f.acp.prompts.length === 1)
  assert.equal((await f.send('Second', { client_msg_id: 'queued' })).queued, true)
  assert.equal((await f.node.peer.call('session.interrupt', { session_id: ID })).settled, true)
  assert.equal(f.acp.prompts.length, 1)
  assert.equal(f.runtime.sessions.get(ID).queued, 0)
  // The SDK's transport dedup preserves accepted delivery; a user retry carries a fresh id.
  await f.send('Second', { client_msg_id: 'retry' })
  await until('retry starts', () => f.acp.prompts.length === 2)
  await f.done()
})

test('tool hooks enforce read-only and gate shell commands even in bypass mode', async (t) => {
  const f = await fixture(t)
  f.node.tools.push({ name: 'mail_send', shell: ['mail-gate', '/skills/mail.sh'] })
  await f.start()
  await f.send('Read only', { mode: 'plan' })
  await until('prompt starts', () => f.acp.prompts.length)
  const hook = (toolName, toolInput) => f.acp.request('_x.ai/hooks/run', { sessionId: RAW, toolName, toolInput, toolUseId: toolName })
  assert.equal((await hook('write_file', { path: '/tmp/write' })).decision, 'deny')
  assert.deepEqual(await hook('read_file', { path: '/tmp/read' }), {})
  await f.node.peer.call('session.modes', { session_id: ID, permission_mode: 'bypassPermissions' })
  assert.equal((await hook('run_terminal_command', { command: 'mail-gate send' })).decision, 'deny')
  assert.deepEqual(await hook('run_terminal_command', { command: 'printf allowed' }), {})
  await f.done()
})

test('default mode asks on the phone and interrupt withdraws a pending permission', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('Ask', { mode: 'default' })
  await until('prompt starts', () => f.acp.prompts.length)
  f.node.resolve = () => new Promise(() => {})
  const pending = f.acp.request('_x.ai/hooks/run', { sessionId: RAW, toolName: 'run_terminal_command', toolInput: { command: 'echo test' }, toolUseId: 'tool1' })
  await until('permission shown', () => f.node.asked.length === 1)
  await f.node.peer.call('session.interrupt', { session_id: ID })
  assert.equal((await pending).decision, 'deny')
  assert.ok(f.node.all('interaction.cancel').length > 0)
})

test('native transcript reload keeps failures and discovers a continued assistant chat', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('Fail this request')
  await until('prompt starts', () => f.acp.prompts.length)
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(f.cwd), RAW)
  await mkdir(dir, { recursive: true })
  const data = JSON.stringify({ method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: '<persona-context>private</persona-context>\n\nFail this request' } } } }) + '\n'
  await writeFile(join(dir, 'updates.jsonl'), data)
  await writeFile(join(dir, 'summary.json'), JSON.stringify({ info: { id: RAW, cwd: f.cwd }, current_model_id: 'fast-model', reasoning_effort: 'xhigh', updated_at: new Date().toISOString() }))
  f.acp.prompts[0].reject(new Error('Provider unavailable'))
  await until('failure retained', () => f.runtime.sessions.get(ID).items.some((i) => i.text === 'API Error: Provider unavailable'))
  const read = await f.node.peer.call('session.items', { session_id: ID })
  assert.equal(read.items.at(-1).text, 'API Error: Provider unavailable')
  assert.equal(read.items[0].text, 'Fail this request')
  f.runtime.sessions.clear()
  const list = await f.runtime.driver.listSessions()
  assert.equal(list[0].session_id, ID)
  assert.equal(list[0].model, 'fast-model')
  assert.equal(list[0].turn_error, 'API Error: Provider unavailable')
  assert.equal((await f.node.peer.call('session.items', { session_id: ID })).items.at(-1).text, 'API Error: Provider unavailable')
  const metaPath = join(dir, 'persona-runtime.json')
  assert.equal((await stat(metaPath)).mode & 0o777, 0o600)
  const metaText = await readFile(metaPath, 'utf8')
  assert.ok(!metaText.includes('Fail this request'), 'metadata must not store the prompt')
  await f.send('Continue')
  await until('continuation prompt', () => f.acp.prompts.length === 2)
  assert.equal(f.acp.calls.filter((c) => c.method === 'session/new').length, 1)
  await f.done()
})

test('botmux sentinel chunks keep the previous reply preview and the original transcript', () => {
  const marker = 'BOTMUX_NOTHING_TO_SEND'
  const text = (value) => ({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: value } })
  const transcript = (updates) => parseTranscript(updates.map((update) =>
    JSON.stringify({ method: 'session/update', params: { update } })).join('\n'))
  const updates = [text('Notes\n' + marker + '\nready'), { sessionUpdate: 'tool_call', toolCallId: 'read', title: 'read_file' }]
  assert.equal(transcript(updates).lastText, 'Notes ready')
  const parsed = transcript([...updates, text('BOTMUX_NOTHING_'), text('TO_SEND')])
  assert.equal(parsed.lastText, 'Notes ready')
  assert.equal(parsed.items.at(-1).text, marker)
  assert.equal(transcript([text('BOTMUX_'), text('NOTHING_TO_SEND')]).lastText, '')
})

test('native transcript separates intermediate text, tools and final answer', () => {
  const updates = [
    { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: '<persona-context>hidden</persona-context>Question' } },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Looking' } },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: ' now' } },
    { sessionUpdate: 'tool_call', toolCallId: 't', title: 'read_file' },
    { sessionUpdate: 'tool_call_update', toolCallId: 't', status: 'completed', content: [{ type: 'content', content: { type: 'text', text: 'Read' } }] },
    { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Answer' } },
  ]
  const parsed = parseTranscript(updates.map((update) => JSON.stringify({ method: 'session/update', params: { update } })).join('\n'))
  assert.deepEqual(parsed.items.map((i) => i.text), ['Question', 'Looking now', undefined, 'Read', 'Answer'])
  assert.equal(parsed.lastText, 'Answer')
})

test('terminal tool_call_update retains output streamed in earlier updates', () => {
  const updates = [
    { sessionUpdate: 'tool_call', toolCallId: 't1', title: 'read_file' },
    { sessionUpdate: 'tool_call_update', toolCallId: 't1', status: 'in_progress', content: [{ type: 'content', content: { type: 'text', text: 'Streamed text' } }] },
    { sessionUpdate: 'tool_call_update', toolCallId: 't1', status: 'completed' },
    { sessionUpdate: 'tool_call', toolCallId: 't2', title: 'run_terminal_command' },
    { sessionUpdate: 'tool_call_update', toolCallId: 't2', status: 'in_progress', rawOutput: 'exit 1: permission denied' },
    { sessionUpdate: 'tool_call_update', toolCallId: 't2', status: 'failed', content: [] },
  ]
  const parsed = parseTranscript(updates.map((update) => JSON.stringify({ method: 'session/update', params: { update } })).join('\n'))
  const results = parsed.items.filter((i) => i.kind === 'tool_result')
  assert.deepEqual(results.map((r) => ({ id: r.tool_use_id, text: r.text, is_error: r.is_error })), [
    { id: 't1', text: 'Streamed text', is_error: false },
    { id: 't2', text: 'exit 1: permission denied', is_error: true },
  ])
})

test('unsupported reasoning effort fails without claiming the setting applied', async (t) => {
  const f = await fixture(t)
  await f.start()
  await assert.rejects(f.node.peer.call('session.modes', { session_id: ID, effort: 'ultra' }), /does not offer/)
  assert.equal(f.runtime.sessions.get(ID).effort, 'xhigh')
})

test('runtime close stops the Agent and closes the native session', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.node.peer.call('session.close', { session_id: ID })
  assert.ok(f.acp.calls.some((c) => c.method === 'session/close' && c.params.sessionId === RAW))
  assert.deepEqual(await f.runtime.driver.listSessions(), [])
  await assert.rejects(f.send('After close'), /closed/)
})

test('bypass permissions still sends native choice questions to the phone', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('Choose')
  await until('prompt starts', () => f.acp.prompts.length)
  f.node.resolve = (ix) => ({ answers: { [ix.questions[0].question]: 'Second option' } })
  const answer = await f.acp.request('session/request_permission', { sessionId: RAW, toolCall: { toolCallId: 'choice', title: 'Which option?' },
    options: [{ kind: 'allow_once', optionId: 'first', name: 'First option' }, { kind: 'allow_once', optionId: 'second', name: 'Second option' }] })
  assert.equal(f.node.asked[0].kind, 'question')
  assert.deepEqual(answer, { outcome: { outcome: 'selected', optionId: 'second' } })
  await f.done()
})

test('plan mode also refuses native write approvals without a prior hook', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('Plan only', { mode: 'plan' })
  await until('prompt starts', () => f.acp.prompts.length)
  f.node.resolve = () => ({ allow: true })
  const answer = await f.acp.request('session/request_permission', { sessionId: RAW,
    toolCall: { toolCallId: 'write', title: 'write_file', rawInput: { path: '/tmp/no-write' } }, options: [{ kind: 'allow_once', optionId: 'yes' }] })
  assert.deepEqual(answer, { outcome: { outcome: 'cancelled' } })
  assert.equal(f.node.asked.length, 0)
  await f.done()
})

test('plan mode keeps reading another session with a2a_read and refuses sending', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('Plan only', { mode: 'plan' })
  await until('prompt starts', () => f.acp.prompts.length)
  const [server] = f.acp.calls.find((c) => c.method === 'session/load').params.mcpServers
  const call = async (name) => (await (await fetch(server.url, { method: 'POST', headers: Object.fromEntries(server.headers.map((h) => [h.name, h.value])),
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: { machine_id: 'box', session_id: 'other' } } }) })).json()).result
  assert.deepEqual(await call('a2a_read'), { content: [{ type: 'text', text: 'a2a_read ran' }], isError: false })
  assert.equal((await call('a2a_send')).isError, true)
  assert.deepEqual(f.node.toolCalls.map((c) => c.name), ['a2a_read'])
  await f.done()
})

test('plan mode survives rediscovery even when new chats default to bypass', async (t) => {
  const f = await fixture(t, { mode: 'bypassPermissions' })
  await f.start()
  await f.node.peer.call('session.modes', { session_id: ID, permission_mode: 'plan' })
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(f.cwd), RAW)
  await writeFile(join(dir, 'summary.json'), JSON.stringify({ info: { id: RAW, cwd: f.cwd }, updated_at: new Date().toISOString() }))
  f.runtime.sessions.clear()
  const rows = await f.runtime.driver.listSessions()
  assert.equal(rows[0].permission_mode, 'plan')
})

test('assistant and health directories of each manager are rediscovered', async (t) => {
  const f = await fixture(t)
  for (const name of ['assistant', 'health', 'assistant-m-abcdef12', 'health-m-abcdef12']) {
    const cwd = join(f.home, '.persona', name)
    assert.equal(isConversationDir(cwd, f.home, {}), true)
    const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(cwd), RAW)
    await mkdir(dir, { recursive: true })
    await writeFile(join(dir, 'summary.json'), JSON.stringify({ info: { id: RAW, cwd }, updated_at: new Date().toISOString() }))
    f.runtime.sessions.clear()
    assert.equal((await f.runtime.driver.listSessions()).some((s) => s.cwd === cwd), true)
    await rm(dir, { recursive: true })
  }
  for (const name of ['assistant-bin', 'assistant-m-', 'assistant-m-nothex', 'health-other']) assert.equal(isConversationDir(join(f.home, '.persona', name), f.home, {}), false)
})

test('missing setting acknowledgements cannot inherit the requested model and effort', async (t) => {
  const f = await fixture(t)
  f.acp.config = () => ({ models: { availableModels: CATALOG } })
  await assert.rejects(f.start(), /did not apply the selected model/)
  assert.equal(f.runtime.sessions.get(ID).model, '')
  assert.equal(f.runtime.sessions.get(ID).effort, '')
})

test('manual check runs an isolated acknowledged model with no tools, and removes only its native record', async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.check, true)
  const cwd = join(f.home, 'temporary-probe')
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(cwd), RAW)
  const sibling = join(dirname(dir), 'another-session')
  await mkdir(dir, { recursive: true })
  await mkdir(sibling)
  await writeFile(join(dir, 'updates.jsonl'), 'probe')
  const pending = f.node.peer.call('launchers.check', { launcher: 'grok-chat', cwd, prompt: 'Reply OK' })
  await until('check prompt', () => f.acp.prompts.length === 1)
  assert.deepEqual(f.acp.calls.find((c) => c.method === 'session/new').params.mcpServers, [])
  assert.deepEqual(f.acp.prompts[0].params.prompt, [{ type: 'text', text: 'Reply OK' }])
  assert.equal(f.acp.state.reasoning_effort, 'xhigh')
  assert.equal(f.runtime.sessions.size, 0)
  assert.equal((await f.acp.request('_x.ai/hooks/run', { sessionId: RAW, toolName: 'write_file' })).decision, 'deny')
  f.acp.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'OK' } })
  f.acp.prompts[0].resolve({ stopReason: 'end_turn' })
  const result = await pending
  assert.equal(result.ok, true)
  assert.equal(result.model, 'fast-model')
  assert.equal(result.answer, 'OK')
  assert.ok(f.acp.calls.some((c) => c.method === 'session/close'))
  await assert.rejects(stat(dir), { code: 'ENOENT' })
  assert.ok((await stat(sibling)).isDirectory())
})

test('manual check times out and closes its native session without publishing a successful result', async (t) => {
  const f = await fixture(t, { checkTimeoutMs: 20 })
  const result = await f.node.peer.call('launchers.check', { cwd: join(f.home, 'probe'), prompt: 'Reply OK' })
  assert.equal(result.ok, false)
  assert.match(result.error, /timed out/)
  assert.ok(f.acp.calls.some((c) => c.method === 'session/close'))
  assert.deepEqual(await f.runtime.driver.listSessions(), [])
})

async function terminalSession(f, { cwd = join(f.home, 'code', 'project'), raw = RAW, updated = new Date().toISOString(), text = 'Hello from the terminal', sessionKind } = {}) {
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(cwd), raw)
  await mkdir(dir, { recursive: true })
  await writeFile(join(dir, 'summary.json'), JSON.stringify({ info: { id: raw, cwd }, generated_title: 'Terminal work', current_model_id: 'fast-model', updated_at: updated, session_kind: sessionKind }))
  await writeFile(join(dir, 'updates.jsonl'), JSON.stringify({ method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text } } } }) + '\n')
  return { cwd, dir }
}
const holdInTerminal = (f, raw = RAW, pid = process.pid) =>
  writeFile(join(f.home, '.grok', 'active_sessions.json'), JSON.stringify([{ session_id: raw, pid, cwd: '/', opened_at: new Date().toISOString() }]))
const terminalExits = (f) => writeFile(join(f.home, '.grok', 'active_sessions.json'), '[]')
// A conversation found while a terminal held it: listed, and remembered as the terminal's after it exits.
async function terminalConversation(f, opts) {
  const session = await terminalSession(f, opts)
  await holdInTerminal(f, opts?.raw)
  await f.runtime.driver.listSessions()
  await terminalExits(f)
  return session
}
const restartedRuntime = (t, f) => {
  const runtime = createGrokRuntime({ home: f.home, env: {}, grokHome: f.acp.grokHome, acp: new FakeAcp() })
  t.after(() => runtime.stop())
  return runtime
}

test('conversations started in a terminal are listed outside the assistant directories, not as the assistant', async (t) => {
  const f = await fixture(t)
  const { cwd, dir } = await terminalSession(f)
  await holdInTerminal(f)
  const rows = await f.runtime.driver.listSessions()
  assert.equal(rows.length, 1)
  assert.equal(rows[0].session_id, ID)
  assert.equal(rows[0].cwd, cwd)
  assert.equal(rows[0].space_name, 'project')
  assert.equal(rows[0].title, 'Terminal work')
  assert.equal(f.runtime.sessions.get(ID).assistant, false)
  assert.equal((await f.node.peer.call('session.items', { session_id: ID })).items[0].text, 'Hello from the terminal')
  // Grok's registry forgets the conversation once the terminal exits; the companion's metadata remembers whose it is.
  const meta = join(dir, 'persona-runtime.json')
  assert.deepEqual(JSON.parse(await readFile(meta, 'utf8')), { version: 1, session_id: RAW, assistant: false, terminal: true })
  assert.equal((await stat(meta)).mode & 0o777, 0o600)
  await terminalExits(f)
  assert.deepEqual((await f.runtime.driver.listSessions()).map((r) => r.session_id), [ID])
  const restarted = restartedRuntime(t, f)
  const restored = await restarted.driver.listSessions()
  assert.deepEqual(restored.map((r) => [r.session_id, r.title]), [[ID, 'Terminal work']])
  assert.equal(restarted.sessions.get(ID).assistant, false)
  assert.deepEqual(f.acp.calls, [])
})

// A native session another program opened through ACP, as Grok records it: no session kind, no companion metadata, and
// never in the active-session registry.
async function acpSession(f, { cwd, raw, title, events = [], updates = [] }) {
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(cwd), raw)
  await mkdir(dir, { recursive: true })
  await writeFile(join(dir, 'summary.json'), JSON.stringify({ info: { id: raw, cwd }, session_summary: title || '', ...(title ? { generated_title: title } : {}),
    current_model_id: 'fast-model', num_messages: updates.length, updated_at: new Date().toISOString() }))
  await writeFile(join(dir, 'events.jsonl'), events.map((e) => JSON.stringify(e) + '\n').join(''))
  await writeFile(join(dir, 'updates.jsonl'), updates.map((update) => JSON.stringify({ method: 'session/update', params: { sessionId: raw, update } }) + '\n').join(''))
  return dir
}
const said = (sessionUpdate, text) => ({ sessionUpdate, content: { type: 'text', text } })
const paseoTools = { type: 'mcp_server_starting', server_name: 'paseo', transport: 'http', target: 'http://127.0.0.1:6767/mcp/agents?callerAgentId=agent-1' }
const OTHERS = { orca: '22222222-0000-4000-8000-000000000001', paseo: '22222222-0000-4000-8000-000000000002',
  naming: '22222222-0000-4000-8000-000000000003', unprompted: '22222222-0000-4000-8000-000000000004' }
// What Orca and Paseo leave on a computer: an Orca chat (an automation's daily run, listed by the Orca engine), a Paseo
// agent (listed by the Paseo bridge while Paseo has it), Paseo naming that agent's workspace branch in a one-turn helper
// call nobody lists, and a session a client opened to read the models and never prompted.
const otherPrograms = async (f, automation, workspace) => [
  await acpSession(f, { cwd: automation, raw: OTHERS.orca, title: 'Daily update report', updates: [said('user_message_chunk', 'Run the daily update'), said('agent_message_chunk', 'Updated')] }),
  await acpSession(f, { cwd: workspace, raw: OTHERS.paseo, title: 'Sync the menu', events: [paseoTools], updates: [said('user_message_chunk', 'Sync the menu'), said('agent_message_chunk', 'Synced')] }),
  await acpSession(f, { cwd: workspace, raw: OTHERS.naming, events: [paseoTools], updates: [said('user_message_chunk', 'Generate a title and a git branch name for a coding agent from the user prompt.'),
    said('agent_message_chunk', '{"title":"Sync the menu","branch":"sync-menu"}')] }),
  await acpSession(f, { cwd: workspace, raw: OTHERS.unprompted }),
]

test('sessions other programs opened through ACP are left to them: Orca chats, Paseo agents, helper calls, unprompted ones', async (t) => {
  const f = await fixture(t)
  const dirs = await otherPrograms(f, join(f.home, '.config', 'updates'), join(f.home, 'projects', 'menu'))
  // An entry a process that is gone left in the registry does not make one a terminal's.
  await holdInTerminal(f, OTHERS.orca, 2 ** 22 + 12345)
  assert.deepEqual(await f.runtime.driver.listSessions(), [])
  assert.equal(f.runtime.sessions.size, 0)
  // Nor do later turns, and nothing is written into the other programs' sessions.
  await writeFile(join(dirs[0], 'updates.jsonl'), JSON.stringify({ method: 'session/update', params: { update: said('agent_message_chunk', 'Another reply') } }) + '\n', { flag: 'a' })
  assert.deepEqual(await f.runtime.driver.listSessions(), [])
  for (const dir of dirs) await assert.rejects(stat(join(dir, 'persona-runtime.json')), { code: 'ENOENT' })
  assert.deepEqual(await restartedRuntime(t, f).driver.listSessions(), [])
  await until('empty list published', () => f.node.last('runtime.sessions')?.sessions?.length === 0)
  assert.deepEqual(f.acp.calls, [])
})

test('one row per conversation: the companion keeps its own and terminals\' conversations across restarts, beside other programs\' sessions', async (t) => {
  const f = await fixture(t)
  const worktree = join(f.home, 'code', 'worktree')
  const terminal = { cwd: join(f.home, 'code', 'project'), raw: '33333333-0000-4000-8000-000000000001' }
  await otherPrograms(f, join(f.home, '.config', 'updates'), worktree)
  // An Agent the companion started through its launcher, in a folder other programs use too, and an assistant chat.
  await f.node.peer.call('session.start', { cwd: worktree })
  const own = join(f.home, '.grok', 'sessions', encodeURIComponent(worktree), RAW)
  await writeFile(join(own, 'summary.json'), JSON.stringify({ info: { id: RAW, cwd: worktree }, generated_title: 'Fix the build', current_model_id: 'fast-model', updated_at: new Date().toISOString() }))
  const assistantRaw = '44444444-0000-4000-8000-000000000001'
  await acpSession(f, { cwd: f.cwd, raw: assistantRaw, title: 'Plan my week', updates: [said('user_message_chunk', 'Plan my week')] })
  await terminalConversation(f, terminal)
  const expected = [[ID, 'Fix the build'], [`grok-chat-${assistantRaw}`, 'Plan my week'], [`grok-chat-${terminal.raw}`, 'Terminal work']]
  const rows = (list) => list.map((r) => [r.session_id, r.title]).sort()
  assert.deepEqual(rows(await f.runtime.driver.listSessions()), expected.sort())
  const restarted = restartedRuntime(t, f)
  assert.deepEqual(rows(await restarted.driver.listSessions()), expected.sort())
  assert.equal(restarted.sessions.get(ID).assistant, false)
  assert.equal(restarted.sessions.get(`grok-chat-${assistantRaw}`).assistant, true)
  assert.equal(restarted.sessions.get(`grok-chat-${terminal.raw}`).assistant, false)
})

test('headless and subagent runs are not discovered outside assistant directories', async (t) => {
  for (const sessionKind of ['headless', 'subagent']) await t.test(sessionKind, async (t) => {
    const f = await fixture(t)
    for (const cwd of [join(f.home, 'paseo-insight-recap'), join(f.home, 'code', 'worktree')]) {
      const { dir } = await terminalSession(f, { cwd, sessionKind })
      await holdInTerminal(f)
      assert.deepEqual(await f.runtime.driver.listSessions(), [])
      assert.equal(f.runtime.sessions.size, 0)
      assert.ok((await stat(join(dir, 'summary.json'))).isFile())
      await assert.rejects(stat(join(dir, 'persona-runtime.json')), { code: 'ENOENT' })
      await rm(dir, { recursive: true })
    }
    assert.deepEqual(f.acp.calls, [])
  })
})

test('deleted native sessions leave the next list and notify the node without ACP close', async (t) => {
  for (const missing of ['summary', 'session', 'cwd group', 'sessions root']) await t.test(missing, async (t) => {
    const f = await fixture(t)
    // Drain the startup publication so this test cannot pass merely because that push discovers the new native session.
    await until('initial sessions published', () => f.node.last('runtime.sessions')?.sessions?.length === 0)
    const { dir } = await terminalConversation(f)
    assert.equal((await f.runtime.driver.listSessions())[0].status, 'done')
    await until('terminal row published', () => f.node.last('runtime.sessions')?.sessions?.some((s) => s.session_id === ID))
    const path = missing === 'summary' ? join(dir, 'summary.json') : missing === 'session' ? dir : missing === 'cwd group' ? dirname(dir) : dirname(dirname(dir))
    await rm(path, { recursive: true })
    assert.deepEqual(await f.runtime.driver.listSessions(), [])
    assert.equal(f.runtime.sessions.has(ID), false)
    await until('removed row published', () => f.node.last('runtime.sessions')?.sessions?.length === 0)
    assert.deepEqual(f.acp.calls, [])
  })
})

test('queued and running conversations survive missing summaries until their turns settle', async (t) => {
  const f = await fixture(t)
  const { dir } = await terminalConversation(f)
  const s = f.runtime.sessions.get(ID)
  let release
  s.tail = new Promise((resolve) => { release = resolve })
  try {
    await f.send('Continue after the native summary disappears')
    assert.equal(s.running, false)
    assert.equal(s.queued, 1)
    await rm(join(dir, 'summary.json'))
    assert.equal((await f.runtime.driver.listSessions())[0].status, 'working')
    release()
    await until('continued prompt starts', () => f.acp.prompts.length === 1)
    assert.equal(s.running, true)
    assert.equal(s.queued, 0)
    assert.equal((await f.runtime.driver.listSessions())[0].status, 'working')
    f.acp.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Finished normally' } })
    f.acp.prompts[0].resolve({ stopReason: 'end_turn' })
    await s.tail
    assert.deepEqual(await f.runtime.driver.listSessions(), [])
    assert.equal(f.acp.calls.some((c) => c.method === 'session/close'), false)
  } finally { release() }
})

test('a terminal-held conversation stays listed after its native directory disappears', async (t) => {
  const f = await fixture(t)
  const { dir } = await terminalSession(f)
  await holdInTerminal(f)
  await f.runtime.driver.listSessions()
  await rm(dir, { recursive: true })
  assert.equal((await f.runtime.driver.listSessions())[0].session_id, ID)
  await assert.rejects(f.send('Still held'), /open in a terminal/)
  await writeFile(join(f.home, '.grok', 'active_sessions.json'), '[]')
  assert.deepEqual(await f.runtime.driver.listSessions(), [])
  assert.deepEqual(f.acp.calls, [])
})

test('assistant conversations are retained regardless of session kind or missing native files', async (t) => {
  for (const sessionKind of [undefined, 'headless', 'subagent']) await t.test(sessionKind || 'unmarked', async (t) => {
    const f = await fixture(t)
    const { dir } = await terminalSession(f, { cwd: f.cwd, sessionKind })
    assert.equal((await f.runtime.driver.listSessions())[0].session_id, ID)
    assert.equal(f.runtime.sessions.get(ID).assistant, true)
    await rm(dir, { recursive: true })
    assert.equal((await f.runtime.driver.listSessions())[0].session_id, ID)
    assert.deepEqual(f.acp.calls, [])
  })
})

test('assistant ownership from metadata protects a rediscovered conversation outside assistant directories', async (t) => {
  const f = await fixture(t)
  const { dir } = await terminalSession(f)
  await writeFile(join(dir, 'persona-runtime.json'), JSON.stringify({ version: 1, session_id: RAW, assistant: true }))
  await f.runtime.driver.listSessions()
  assert.equal(f.runtime.sessions.get(ID).assistant, true)
  await rm(dir, { recursive: true })
  assert.equal((await f.runtime.driver.listSessions())[0].session_id, ID)
})

test('a newly started conversation is retained before its native summary is written', async (t) => {
  const f = await fixture(t)
  await f.node.peer.call('session.start', { cwd: join(f.home, 'code', 'worktree') })
  assert.equal(f.runtime.sessions.get(ID).assistant, false)
  assert.equal((await f.runtime.driver.listSessions())[0].session_id, ID)
})

test('an unreadable summary is not treated as a deleted native session', async (t) => {
  const f = await fixture(t)
  const { dir } = await terminalConversation(f)
  await writeFile(join(dir, 'summary.json'), '{')
  assert.equal((await f.runtime.driver.listSessions())[0].session_id, ID)
  assert.deepEqual(f.acp.calls, [])
})

test('old terminal conversations are left out unless a terminal still holds them', async (t) => {
  const f = await fixture(t)
  const monthAgo = new Date(Date.now() - 30 * 24 * 60 * 60 * 1000).toISOString()
  await terminalSession(f, { updated: monthAgo })
  assert.equal((await f.runtime.driver.listSessions()).length, 0)
  await holdInTerminal(f)
  assert.equal((await f.runtime.driver.listSessions()).length, 1)
  // One remembered as a terminal's and untouched for a month is not even read by a restarted companion ...
  await terminalExits(f)
  const restarted = restartedRuntime(t, f)
  assert.deepEqual(await restarted.driver.listSessions(), [])
  assert.equal(restarted.sessions.has(ID), false)
  // ... until a terminal holds it again.
  await holdInTerminal(f)
  assert.deepEqual((await restarted.driver.listSessions()).map((r) => r.session_id), [ID])
})

test('a terminal conversation whose metadata could not be written is remembered on a later scan', async (t) => {
  if (process.getuid?.() === 0) return t.skip('root ignores folder permissions')
  const f = await fixture(t)
  const { dir } = await terminalSession(f)
  await holdInTerminal(f)
  await chmod(dir, 0o500)
  t.after(() => chmod(dir, 0o700).catch(() => {}))
  assert.deepEqual((await f.runtime.driver.listSessions()).map((r) => r.session_id), [ID])
  await assert.rejects(stat(join(dir, 'persona-runtime.json')), { code: 'ENOENT' })
  // Writable again after the terminal exited: the next scan records it, and a restarted companion still lists it.
  await chmod(dir, 0o700)
  await terminalExits(f)
  assert.deepEqual((await f.runtime.driver.listSessions()).map((r) => r.session_id), [ID])
  assert.equal(JSON.parse(await readFile(join(dir, 'persona-runtime.json'), 'utf8')).terminal, true)
  assert.deepEqual((await restartedRuntime(t, f).driver.listSessions()).map((r) => r.session_id), [ID])
})

test('a conversation open in a terminal is read-only until that terminal exits, then continues through ACP', async (t) => {
  const f = await fixture(t)
  await terminalSession(f)
  await holdInTerminal(f)
  await f.runtime.driver.listSessions()
  for (const call of [() => f.send('From the phone'), () => f.node.peer.call('session.rename', { session_id: ID, title: 'New' }),
    () => f.node.peer.call('session.modes', { session_id: ID, permission_mode: 'plan' })]) {
    await assert.rejects(call(), /open in a terminal/)
  }
  assert.equal(f.acp.calls.some((c) => c.method === 'session/load'), false)
  // A process that no longer runs holds nothing.
  await holdInTerminal(f, RAW, 2 ** 22 + 12345)
  await f.send('From the phone')
  await until('continuation prompt', () => f.acp.prompts.length === 1)
  assert.equal(f.acp.calls.find((c) => c.method === 'session/load').params.cwd, join(f.home, 'code', 'project'))
  await f.done()
})

test('a watched terminal conversation receives the turns the terminal appends', async (t) => {
  const f = await fixture(t)
  const { dir } = await terminalSession(f)
  await holdInTerminal(f)
  await f.runtime.driver.listSessions()
  await f.node.peer.call('session.watch', { session_id: ID })
  const more = JSON.stringify({ method: 'session/update', params: { update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Terminal answer' } } } }) + '\n'
  await writeFile(join(dir, 'updates.jsonl'), (await readFile(join(dir, 'updates.jsonl'), 'utf8')) + more)
  await f.runtime.driver.listSessions()
  await until('terminal answer pushed', () => f.node.events.some((e) => e.event === 'session.items' && e.params.session_id === ID &&
    e.params.items.some((i) => i.text === 'Terminal answer')))
})

test('closed conversations persist in persona-runtime.json and stay closed across companion restarts', async (t) => {
  const f = await fixture(t)
  await f.start()
  const { dir } = await nativeSummary(f)
  assert.equal((await f.runtime.driver.listSessions()).length, 1)

  await f.node.peer.call('session.close', { session_id: ID })
  assert.deepEqual(await f.runtime.driver.listSessions(), [])
  const meta = JSON.parse(await readFile(join(dir, 'persona-runtime.json'), 'utf8'))
  assert.equal(meta.closed, true)

  const restarted = createGrokRuntime({ home: f.home, env: {}, grokHome: f.acp.grokHome, acp: new FakeAcp() })
  t.after(() => restarted.stop())
  assert.deepEqual(await restarted.driver.listSessions(), [])
  await assert.rejects(restarted.driver.send({ session_id: ID, text: 'Reopen?' }), (err) => err.code === 'closed')
  await assert.rejects(restarted.driver.modes({ session_id: ID, permission_mode: 'plan' }), (err) => err.code === 'closed')
  await assert.rejects(restarted.driver.rename({ session_id: ID, title: 'Renamed after close' }), (err) => err.code === 'closed')
})

test('concurrent session/load calls coalesce into one load and keep replay notifications isolated', async (t) => {
  const f = await fixture(t)
  await terminalConversation(f)
  const pendingLoads = []
  const baseCall = f.acp.call.bind(f.acp)
  f.acp.call = async (method, params, timeout) => {
    if (method !== 'session/load') return baseCall(method, params, timeout)
    f.acp.calls.push({ method, params })
    await new Promise((resolve) => pendingLoads.push(resolve))
    f.acp.update({ sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Hello from the terminal' } })
    f.acp.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Replayed reply' } })
    return f.acp.config()
  }
  const modesCall = f.runtime.driver.modes({ session_id: ID, permission_mode: 'plan' })
  const sendCall = f.runtime.driver.send({ session_id: ID, text: 'Follow up', client_msg_id: 'concurrent-send' })
  await until('session/load entered', () => pendingLoads.length >= 1)
  // Flush microtasks so both callers have reached loaded(s) before the native load resolves.
  for (let i = 0; i < 10; i++) await Promise.resolve()
  for (const resolve of pendingLoads.splice(0)) resolve()
  await Promise.all([modesCall, sendCall])
  await until('follow-up prompt dispatched', () => f.acp.prompts.length === 1)
  assert.equal(f.acp.calls.filter((c) => c.method === 'session/load').length, 1)
  await f.done('Fresh reply')
  const items = f.runtime.sessions.get(ID).items
  assert.deepEqual(
    items.filter((i) => i.kind === 'text').map((i) => [i.role, i.text]),
    [['user', 'Hello from the terminal'], ['user', 'Follow up'], ['assistant', 'Fresh reply']],
  )
})

test('closing a conversation revokes its MCP endpoint and MCP rejects non-object JSON-RPC payloads', async (t) => {
  const f = await fixture(t)
  await f.start()
  const [server] = f.acp.calls.find((c) => c.method === 'session/load').params.mcpServers
  const headers = Object.fromEntries(server.headers.map((h) => [h.name, h.value]))
  for (const invalidBody of ['null', '[]', '123', '"hello"']) {
    const bad = await fetch(server.url, { method: 'POST', headers, body: invalidBody })
    assert.equal(bad.status, 200)
    assert.equal((await bad.json()).error?.code, -32600)
  }
  await f.node.peer.call('session.close', { session_id: ID })
  const afterClose = await fetch(server.url, {
    method: 'POST',
    headers,
    body: JSON.stringify({ jsonrpc: '2.0', id: 2, method: 'tools/call', params: { name: 'test_tool', arguments: {} } }),
  })
  assert.equal(afterClose.status, 404)
  assert.equal(f.node.toolCalls.length, 0)
})

test('quiet completed tool updates emit empty text, tolerate malformed content, and backfill tool_use metadata', () => {
  const updates = [
    { sessionUpdate: 'tool_call', toolCallId: 'quiet-undef', rawInput: {} },
    {
      sessionUpdate: 'tool_call_update',
      toolCallId: 'quiet-undef',
      status: 'completed',
      _meta: { 'x.ai/tool': { name: 'write_file' } },
      rawInput: { path: '/tmp/a.txt' },
      content: [null, { type: 'text', text: '' }],
    },
    { sessionUpdate: 'tool_call', toolCallId: 'quiet-null', title: 'run_terminal_command' },
    { sessionUpdate: 'tool_call_update', toolCallId: 'quiet-null', status: 'completed', content: 'not-an-array', rawOutput: null },
  ]
  const parsed = parseTranscript(updates.map((update) => JSON.stringify({ method: 'session/update', params: { update } })).join('\n'))
  const uses = parsed.items.filter((i) => i.kind === 'tool_use')
  const results = parsed.items.filter((i) => i.kind === 'tool_result')
  assert.equal(uses[0].tool_name, 'Write')
  assert.deepEqual(uses[0].tool_input, { path: '/tmp/a.txt' })
  assert.deepEqual(results.map((r) => r.text), ['', ''])
})

test('concurrent send retries during session/load deduplicate and retry cleanly after a load failure', async (t) => {
  const f = await fixture(t)
  await nativeSummary(f)
  await f.runtime.driver.listSessions()
  const origCall = f.acp.call.bind(f.acp)
  let loadAction = 'gate'
  let releaseLoad
  let loadStarted = false
  f.acp.call = async (method, params, timeout) => {
    if (method === 'session/load') {
      if (loadAction === 'fail') throw new Error('transient load failure')
      if (loadAction === 'gate') {
        loadStarted = true
        await new Promise((resolve) => { releaseLoad = resolve })
      }
    }
    return origCall(method, params, timeout)
  }

  // Failed load must not poison client_msg_id for a later retry.
  loadAction = 'fail'
  await assert.rejects(f.runtime.driver.send({ session_id: ID, text: 'Retry after fail', client_msg_id: 'dup-load' }), /transient load failure/)

  // Two concurrent retries arriving while session/load is in flight must dispatch only one prompt.
  loadAction = 'gate'
  const p1 = f.runtime.driver.send({ session_id: ID, text: 'Retry once', client_msg_id: 'dup-load' })
  const p2 = f.runtime.driver.send({ session_id: ID, text: 'Retry once', client_msg_id: 'dup-load' })
  await until('session/load in flight', () => loadStarted)
  releaseLoad()
  await Promise.all([p1, p2])
  await until('prompt dispatched', () => f.acp.prompts.length === 1)
  assert.equal(f.runtime.sessions.get(ID).queued, 0, 'duplicate retry during load must not queue a second turn')
  await f.done('Single reply')
  assert.equal(f.acp.prompts.length, 1)
})

test('a send awaiting session/load when session.close finishes does not prompt the closed session', async (t) => {
  const f = await fixture(t)
  await nativeSummary(f)
  await f.runtime.driver.listSessions()
  const origCall = f.acp.call.bind(f.acp)
  let releaseLoad
  let loadStarted = false
  f.acp.call = async (method, params, timeout) => {
    if (method === 'session/load') {
      loadStarted = true
      await new Promise((resolve) => { releaseLoad = resolve })
    }
    return origCall(method, params, timeout)
  }

  const pendingSend = f.runtime.driver.send({ session_id: ID, text: 'After close', client_msg_id: 'late-send' })
  await until('session/load in flight', () => loadStarted)
  await f.node.peer.call('session.close', { session_id: ID })
  releaseLoad()
  await assert.rejects(pendingSend, (err) => err.code === 'closed')
  assert.equal(f.acp.prompts.length, 0)
})

test('allowing a read-only hook without toolUseId never auto-approves a permission request missing toolCallId', async (t) => {
  const f = await fixture(t)
  await f.start()
  await f.send('Check permissions', { mode: 'default' })
  await until('prompt starts', () => f.acp.prompts.length === 1)
  f.node.resolve = async () => ({ allow: false })

  assert.deepEqual(
    await f.acp.request('_x.ai/hooks/run', { sessionId: RAW, toolName: 'read_file', toolInput: { path: '/tmp/a' } }),
    {},
  )
  const permission = await f.acp.request('session/request_permission', {
    sessionId: RAW,
    toolCall: { title: 'run_terminal_command', rawInput: { command: 'rm -rf /tmp/x' } },
    options: [{ kind: 'allow_once', optionId: 'yes' }],
  })
  assert.equal(f.node.asked.length, 1, 'permission request without toolCallId must still prompt the user')
  assert.deepEqual(permission, { outcome: { outcome: 'cancelled' } })
  await f.done()
})

test('memory_dir auto-approval blocks symlink escapes, kernel/lexical divergence, apply_patch, and multi-path bypasses', async (t) => {
  const f = await fixture(t)
  const realHome = await realpath(f.home)
  const memReal = join(f.cwd, 'memory-real')
  const memAlias = join(f.cwd, 'memory-link')
  const outside = join(realHome, 'outside')
  const outsideSub = join(outside, 'sub')
  await mkdir(memReal, { recursive: true })
  await mkdir(outsideSub, { recursive: true })
  await writeFile(join(outside, 'secret.txt'), 'keep')
  await symlink(memReal, memAlias)
  await symlink(join(outside, 'secret.txt'), join(memReal, 'escape-file.md'))
  await symlink(outsideSub, join(memReal, 'escape-dir'))
  await symlink(join(outside, 'new-secret.txt'), join(memReal, 'dangling-file.md'))
  await symlink(join(outside, 'missing-dir'), join(memReal, 'dangling-dir'))

  await f.start()
  await f.send('Write memory', { mode: 'default', memory_dir: memAlias })
  await until('prompt starts', () => f.acp.prompts.length === 1)
  f.node.resolve = async () => ({ allow: false })

  let hookSeq = 0
  const runHook = (toolName, toolInput) => f.acp.request('_x.ai/hooks/run', {
    sessionId: RAW,
    toolName,
    toolInput,
    toolUseId: `mem-${++hookSeq}`,
  })

  // Every escape vector must fail closed and ask the user (denied by fixture resolver).
  const blocked = [
    ['existing file symlink', 'write_file', { file_path: join(memAlias, 'escape-file.md') }],
    ['symlinked directory', 'write_file', { file_path: join(memAlias, 'escape-dir', 'pwn.txt') }],
    ['dangling file symlink', 'write_file', { file_path: join(memAlias, 'dangling-file.md') }],
    ['dangling directory symlink', 'write_file', { file_path: join(memAlias, 'dangling-dir', 'pwn.txt') }],
    ['kernel namei vs lexical resolve divergence', 'write_file', { file_path: `${memAlias}/escape-dir/../secret.txt` }],
    ['apply_patch multi-file bypass', 'apply_patch', { file_path: join(memAlias, 'notes.md'), patch: `*** Update File: ${join(outside, 'secret.txt')}` }],
    ['multi-path shadowing via path', 'write_file', { file_path: join(memAlias, 'notes.md'), path: join(outside, 'secret.txt') }],
    ['multi-path shadowing via target_file', 'edit_file', { file_path: join(memAlias, 'notes.md'), target_file: join(outside, 'secret.txt') }],
    ['multi-path shadowing via filePath', 'write_file', { file_path: join(memAlias, 'notes.md'), filePath: join(outside, 'secret.txt') }],
    ['memoryDir itself', 'write_file', { file_path: memAlias }],
    ['NUL byte in path', 'write_file', { file_path: `${join(memAlias, 'notes.md')}\0.txt` }],
  ]

  let expectedAsked = 0
  for (const [label, toolName, toolInput] of blocked) {
    const res = await runHook(toolName, toolInput)
    expectedAsked++
    assert.equal(res.decision, 'deny', `${label} must be denied when user declines`)
    assert.equal(f.node.asked.length, expectedAsked, `${label} must prompt the user instead of auto-approving`)
  }
  await f.done()

  // Root or relative memory_dir, and tilde paths when cwd === memoryDir, must fail closed.
  for (const [label, memDir, filePath] of [
    ['root memory_dir', '/', join(memReal, 'notes.md')],
    ['relative memory_dir', 'memory-link', join(memReal, 'notes.md')],
    ['tilde prefix when cwd === memoryDir', f.cwd, '~/escape.md'],
  ]) {
    const wantPrompts = f.acp.prompts.length + 1
    await f.send(`Check ${label}`, { mode: 'default', memory_dir: memDir })
    await until(`prompt starts for ${label}`, () => f.acp.prompts.length === wantPrompts)
    const before = f.node.asked.length
    const res = await runHook('write_file', { file_path: filePath })
    assert.equal(res.decision, 'deny', `${label} must fail closed`)
    assert.equal(f.node.asked.length, before + 1, `${label} must prompt the user`)
    await f.done()
  }
})

test('memory_dir auto-approval allows real writes via canonical realpath or relative cwd path inside symlinked memory_dir', async (t) => {
  const f = await fixture(t)
  const memReal = join(f.cwd, 'memory-real')
  const memAlias = join(f.cwd, 'memory-link')
  await mkdir(memReal, { recursive: true })
  await symlink(memReal, memAlias)

  await f.start()
  await f.send('Write memory', { mode: 'default', memory_dir: memAlias })
  await until('prompt starts', () => f.acp.prompts.length === 1)
  f.node.resolve = async () => ({ allow: false })

  assert.deepEqual(
    await f.acp.request('_x.ai/hooks/run', { sessionId: RAW, toolName: 'write_file', toolInput: { file_path: join(await realpath(memReal), 'notes.md') }, toolUseId: 'ok-real' }),
    {},
  )
  assert.deepEqual(
    await f.acp.request('_x.ai/hooks/run', { sessionId: RAW, toolName: 'edit_file', toolInput: { path: 'memory-link/notes.md' }, toolUseId: 'ok-rel' }),
    {},
  )
  assert.equal(f.node.asked.length, 0, 'legitimate writes inside memoryDir must auto-approve without asking')
  await f.done()
})

test('shell gates block quoted, cmd-field, and uninspectable commands across hooks and permission requests', async (t) => {
  const f = await fixture(t)
  f.node.tools.push({ name: 'mail_send', shell: ['mail-gate', '/skills/mail.sh'] })
  await f.start()
  await f.send('Run gated shell commands', { mode: 'bypassPermissions' })
  await until('prompt starts', () => f.acp.prompts.length === 1)

  let seq = 0
  const hook = (toolName, toolInput) => f.acp.request('_x.ai/hooks/run', {
    sessionId: RAW,
    toolName,
    toolInput,
    toolUseId: `gate-${++seq}`,
  })

  const blockedInputs = [
    ['double-quoted split', { command: 'mail""-gate send' }],
    ['backslash escape', { command: 'mail\\-gate send' }],
    ['ANSI-C escape', { command: "$'mail\\x2dgate' send" }],
    ['nested sh -c', { command: "sh -c 'mail\"\"-gate send'" }],
    ['command substitution', { command: 'echo $(mail""-gate send)' }],
    ['cmd field only', { cmd: 'mail-gate send' }],
    ['dual-key command + cmd', { command: 'echo ok', cmd: 'mail-gate send' }],
    ['missing command on shell tool', {}],
    ['blank command on shell tool', { command: '   ' }],
    ['non-string command on shell tool', { command: 42 }],
  ]
  for (const [label, toolInput] of blockedInputs) {
    const res = await hook('run_terminal_command', toolInput)
    assert.equal(res.decision, 'deny', `hook must deny ${label}`)
  }

  // Non-matching shell substring must not trigger a false positive.
  assert.deepEqual(await hook('run_terminal_command', { command: 'echo my-mail-gate-helper' }), {})

  // session/request_permission must also enforce shell gates without auto-approving or prompting.
  f.node.resolve = async () => ({ allow: true })
  const permCases = [
    ['direct gated command', { toolCallId: 'p1', title: 'run_terminal_command', rawInput: { command: 'mail-gate send' } }],
    ['quoted gated command', { toolCallId: 'p2', title: 'run_terminal_command', rawInput: { command: 'mail""-gate send' } }],
    ['cmd field', { toolCallId: 'p3', title: 'run_terminal_command', rawInput: { command: 'echo ok', cmd: 'mail-gate send' } }],
    ['empty execute command', { toolCallId: 'p4', kind: 'execute', title: 'Execute', rawInput: {} }],
  ]
  for (const [label, toolCall] of permCases) {
    const res = await f.acp.request('session/request_permission', {
      sessionId: RAW,
      toolCall,
      options: [{ kind: 'allow_once', optionId: 'yes' }],
    })
    assert.deepEqual(res, { outcome: { outcome: 'cancelled' } }, `permission request must deny ${label}`)
  }

  // Also check rawInput recorded in a prior tool_call update when request_permission omits rawInput.
  f.acp.update({ sessionUpdate: 'tool_call', toolCallId: 'p5', title: 'run_terminal_command', rawInput: { command: 'mail""-gate send' } })
  const fromPrior = await f.acp.request('session/request_permission', {
    sessionId: RAW,
    toolCall: { toolCallId: 'p5', title: 'run_terminal_command' },
    options: [{ kind: 'allow_once', optionId: 'yes' }],
  })
  assert.deepEqual(fromPrior, { outcome: { outcome: 'cancelled' } }, 'permission request must check stored tool_call rawInput')
  assert.equal(f.node.asked.length, 0, 'blocked shell gates must never prompt the phone')

  // Benign shell permission request still auto-approves in bypassPermissions.
  const allowed = await f.acp.request('session/request_permission', {
    sessionId: RAW,
    toolCall: { toolCallId: 'p6', title: 'run_terminal_command', rawInput: { command: 'echo my-mail-gate-helper' } },
    options: [{ kind: 'allow_once', optionId: 'yes' }],
  })
  assert.deepEqual(allowed, { outcome: { outcome: 'selected', optionId: 'yes' } })
  await f.done()
})

test('failed overlapping scan clears rescanning so subsequent scans recover', async (t) => {
  const f = await fixture(t)
  const grokDir = join(f.home, '.grok')
  const sessionsPath = join(grokDir, 'sessions')
  await mkdir(grokDir, { recursive: true })
  await writeFile(sessionsPath, 'not-a-directory')

  // Two overlapping scans while the sessions root cannot be read as a directory.
  const first = f.runtime.driver.listSessions()
  const second = f.runtime.driver.listSessions()
  await assert.rejects(first, { code: 'ENOTDIR' })
  await assert.rejects(second, { code: 'ENOTDIR' })

  // Restore a valid sessions directory with a discoverable assistant session.
  await rm(sessionsPath)
  await nativeSummary(f)

  // Overlapping scans after recovery must both succeed instead of returning the stale rejection.
  const third = f.runtime.driver.listSessions()
  const fourth = f.runtime.driver.listSessions()
  const [rows3, rows4] = await Promise.all([third, fourth])
  assert.equal(rows3.some((r) => r.session_id === ID), true)
  assert.equal(rows4.some((r) => r.session_id === ID), true)
})

// ---- #24036: uncapped listHistory and persisted timestamp fidelity ----

const HISTORY_UUIDS = {
  oldTerminal: 'aaaaaaaa-0000-4000-8000-000000000001',
  assistantA: 'aaaaaaaa-0000-4000-8000-000000000002',
  assistantB: 'aaaaaaaa-0000-4000-8000-000000000003',
  assistantC: 'aaaaaaaa-0000-4000-8000-000000000004',
  headless: 'aaaaaaaa-0000-4000-8000-000000000005',
  subagent: 'aaaaaaaa-0000-4000-8000-000000000006',
  otherProgram: 'aaaaaaaa-0000-4000-8000-000000000007',
}

async function writeHistorySession(f, { raw, cwd, updatedAt, kind, title = 'History session' }) {
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(cwd), raw)
  await mkdir(dir, { recursive: true })
  await writeFile(join(dir, 'summary.json'), JSON.stringify({
    info: { id: raw, cwd }, generated_title: title, current_model_id: 'fast-model',
    reasoning_effort: 'high', updated_at: updatedAt, ...(kind ? { session_kind: kind } : {}),
  }))
  return dir
}

const historyWindow = () => ({
  since: new Date(Date.now() - 60 * 24 * 3600 * 1000).toISOString(),
  until: new Date(Date.now() + 24 * 3600 * 1000).toISOString(),
})

test('listHistory declares caps.history and returns a 30-day-old terminal session with real timestamps', async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.history, true)
  const oldAt = new Date(Date.now() - 30 * 24 * 3600 * 1000).toISOString()
  const cwd = join(f.home, 'code', 'old-project')
  await writeHistorySession(f, { raw: HISTORY_UUIDS.oldTerminal, cwd, updatedAt: oldAt, title: 'Old terminal work' })
  await holdInTerminal(f, HISTORY_UUIDS.oldTerminal)

  const res = await f.runtime.driver.listHistory({ ...historyWindow(), limit: 200 })
  assert.equal(res.complete, true)
  const row = res.rows.find((r) => r.session_id === `grok-chat-${HISTORY_UUIDS.oldTerminal}`)
  assert.ok(row, 'the 30-day-old terminal session is enumerated without the 7-day live cap')
  assert.equal(row.title, 'Old terminal work')
  assert.equal(row.updated_at, oldAt)
  assert.equal(row.active_at, oldAt)
  assert.equal(row.agent, 'grok')
  assert.equal(row.agent_label, 'Grok')
  assert.equal(row.cwd, cwd)
  assert.equal(row.space_id, cwd)
  assert.equal(row.space_name, 'old-project')
  assert.equal(row.model, 'fast-model')
  assert.equal(row.effort, 'high')
  assert.equal(row.archived, undefined)
})

test('listHistory keeps grok-owned rows and excludes other programs and headless/subagent records', async (t) => {
  const f = await fixture(t)
  const assistantCwd = f.cwd
  const projectCwd = join(f.home, 'projects', 'menu')
  const oldAt = new Date(Date.now() - 12 * 24 * 3600 * 1000).toISOString()
  // An assistant-directory conversation needs neither registry entry nor companion metadata.
  await writeHistorySession(f, { raw: HISTORY_UUIDS.assistantA, cwd: assistantCwd, updatedAt: oldAt, title: 'Assistant chat' })
  // Background run kinds are excluded even when the terminal registry holds the pid.
  await writeHistorySession(f, { raw: HISTORY_UUIDS.headless, cwd: projectCwd, updatedAt: oldAt, kind: 'headless', title: 'Headless run' })
  await holdInTerminal(f, HISTORY_UUIDS.headless)
  await writeHistorySession(f, { raw: HISTORY_UUIDS.subagent, cwd: projectCwd, updatedAt: oldAt, kind: 'subagent', title: 'Subagent thread' })
  await holdInTerminal(f, HISTORY_UUIDS.subagent)
  // A session another ACP program opened: no metadata, not an assistant directory, not in the registry.
  await writeHistorySession(f, { raw: HISTORY_UUIDS.otherProgram, cwd: projectCwd, updatedAt: oldAt, title: 'Other program chat' })

  const res = await f.runtime.driver.listHistory({ ...historyWindow(), limit: 200 })
  assert.deepEqual(res.rows.map((r) => r.session_id).sort(), [`grok-chat-${HISTORY_UUIDS.assistantA}`])
})

test('listHistory pages the full catalog with the shared cursor and stable newest-first order', async (t) => {
  const f = await fixture(t)
  const window = historyWindow()
  const raws = [HISTORY_UUIDS.assistantA, HISTORY_UUIDS.assistantB, HISTORY_UUIDS.assistantC,
    'aaaaaaaa-0000-4000-8000-000000000008', 'aaaaaaaa-0000-4000-8000-000000000009']
  const base = Date.now() - 5 * 24 * 3600 * 1000
  await Promise.all(raws.map((raw, i) =>
    writeHistorySession(f, { raw, cwd: f.cwd, updatedAt: new Date(base + i * 3600 * 1000).toISOString(), title: `Assistant chat ${i + 1}` })))

  const collected = []
  let cursor
  let pages = 0
  do {
    const page = await f.runtime.driver.listHistory({ ...window, limit: 2, ...(cursor ? { cursor } : {}) })
    pages += 1
    collected.push(...page.rows)
    cursor = page.next_cursor
    assert.ok(pages <= 10, 'pagination must terminate')
  } while (cursor)

  assert.equal(pages, 3) // 5 rows at limit 2: 2 + 2 + 1
  assert.equal(collected.length, 5)
  assert.equal(new Set(collected.map((r) => r.session_id)).size, 5, 'pages must not repeat or skip rows')
  const times = collected.map((r) => Date.parse(r.active_at))
  assert.deepEqual(times, [...times].sort((a, b) => b - a), 'rows stay newest first across pages')
  assert.equal(collected[0].session_id, `grok-chat-${raws.at(-1)}`, 'the newest row is first')
})

test('listHistory degrades to in-memory rows with complete:false when the catalog root is unreadable', async (t) => {
  const f = await fixture(t)
  const sessionsPath = join(f.home, '.grok', 'sessions')
  await mkdir(join(f.home, '.grok'), { recursive: true })
  await writeFile(sessionsPath, 'not-a-directory')
  const res = await f.runtime.driver.listHistory({ ...historyWindow(), limit: 200 })
  assert.equal(res.complete, false)
  assert.deepEqual(res.rows, [])
})

test('parseTsMs accepts epoch seconds, milliseconds and ISO strings', () => {
  assert.equal(parseTsMs(1767323045), 1767323045000)
  assert.equal(parseTsMs(1767323045000), 1767323045000)
  assert.equal(parseTsMs('1767323045'), 1767323045000)
  assert.equal(parseTsMs('1767323045000'), 1767323045000)
  assert.equal(parseTsMs('2026-01-02T03:04:05.000Z'), Date.parse('2026-01-02T03:04:05.000Z'))
  assert.ok(Number.isNaN(parseTsMs('not-a-time')))
  assert.ok(Number.isNaN(parseTsMs(undefined)))
  assert.ok(Number.isNaN(parseTsMs(null)))
})

test('parseTranscript preserves persisted event timestamps and uses the stable file fallback', () => {
  const eventAt = '2026-01-02T03:04:05.000Z'
  const records = [
    JSON.stringify({ timestamp: eventAt, method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Persisted question' } } } }),
    JSON.stringify({ method: 'session/update', params: { update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Persisted answer' }, timestamp: 1767323045000 } } }),
    JSON.stringify({ method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Fallback question' } } } }),
  ].join('\n')
  const parsed = parseTranscript(records, 1767200000000)
  assert.equal(parsed.items[0].text, 'Persisted question')
  assert.equal(parsed.items[0].ts, eventAt)
  assert.equal(parsed.items[1].text, 'Persisted answer')
  assert.equal(parsed.items[1].ts, new Date(1767323045000).toISOString())
  assert.equal(parsed.items[2].text, 'Fallback question')
  assert.equal(parsed.items[2].ts, new Date(1767200000000).toISOString())
  for (const item of parsed.items) assert.ok(Number.isFinite(Date.parse(item.ts)), 'every replayed item has a valid timestamp')
})

test('session items from a rediscovered transcript carry the persisted event timestamp', async (t) => {
  const f = await fixture(t)
  const raw = HISTORY_UUIDS.oldTerminal
  const cwd = join(f.home, 'code', 'timestamped-project')
  const dir = await writeHistorySession(f, { raw, cwd, updatedAt: new Date(Date.now() - 2 * 24 * 3600 * 1000).toISOString(), title: 'Timestamped terminal chat' })
  const eventAt = '2026-01-02T03:04:05.000Z'
  await writeFile(join(dir, 'updates.jsonl'),
    JSON.stringify({ timestamp: eventAt, method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'Old persisted question' } } } }) + '\n')
  await holdInTerminal(f, raw)
  await f.runtime.driver.listSessions() // scan discovers the terminal session and replays its transcript
  const page = await f.node.peer.call('session.items', { session_id: `grok-chat-${raw}` })
  assert.equal(page.items[0].text, 'Old persisted question')
  assert.equal(page.items[0].ts, eventAt)
})

test('queued turn reloads the session on a restarted ACP process before applying settings or prompting', async (t) => {
  const f = await fixture(t)
  await f.start()
  const origReady = f.acp.ready.bind(f.acp)
  const origCall = f.acp.call.bind(f.acp)
  let crashed = false
  const callGenerations = []
  f.acp.ready = async () => {
    if (crashed) {
      crashed = false
      f.acp.generation++
    }
    return origReady()
  }
  f.acp.call = async (method, params, timeout) => {
    await f.acp.ready()
    callGenerations.push({ method, generation: f.acp.generation, params })
    return origCall(method, params, timeout)
  }

  await f.send('First turn', { client_msg_id: 'turn-1' })
  await until('first prompt starts', () => f.acp.prompts.length === 1)
  const queued = await f.send('Second turn', { client_msg_id: 'turn-2', effort: 'low' })
  assert.equal(queued.queued, true)

  // Write Turn 1's transcript so readTranscript() runs during Turn 2's reload without clobbering Turn 2's user echo.
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(f.cwd), RAW)
  await mkdir(dir, { recursive: true })
  await writeFile(
    join(dir, 'updates.jsonl'),
    JSON.stringify({ method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'First turn' } } } }) + '\n',
  )

  // Simulate the ACP child exiting mid-turn (GrokAcp.lost rejects pending RPCs and emits 'gone').
  crashed = true
  const exitErr = new Error('Grok exited (SIGTERM)')
  f.acp.prompts[0].reject(exitErr)
  f.acp.emit('gone', exitErr)

  await until('second prompt starts on successor ACP process', () => f.acp.prompts.length === 2)
  const gen2Calls = callGenerations.filter((c) => c.generation === 2)
  assert.equal(gen2Calls[0]?.method, 'session/load', 'successor ACP process must receive session/load before config/prompt')
  assert.equal(gen2Calls[0]?.params?.sessionId, RAW)
  assert.equal(gen2Calls[0]?.params?.mcpServers?.length, 1)
  assert.ok(gen2Calls[0]?.params?._meta?.['x.ai/hooks'])
  assert.deepEqual(
    gen2Calls.map((c) => c.method),
    ['session/load', 'session/set_config_option', 'session/prompt'],
  )
  assert.ok(
    f.runtime.sessions.get(ID).items.some((i) => i.role === 'user' && i.text === 'Second turn'),
    'queued turn user message must remain visible after reload',
  )
  await f.done('Recovered reply')
  await f.runtime.sessions.get(ID).tail
  assert.equal(f.runtime.sessions.get(ID).lastText, 'Recovered reply')
})

test('ACP gone clears loaded generation so terminal ownership is detected before the next restart', async (t) => {
  const f = await fixture(t)
  await f.start()
  f.acp.emit('gone', new Error('Grok exited (SIGTERM)'))
  await holdInTerminal(f, RAW)
  await assert.rejects(f.send('While held in terminal'), (err) => err.code === 'terminal_open')
})

test('listHistory preserves fresher live updated_at over stale disk active_at and fresher disk summary over stale memory', async (t) => {
  const f = await fixture(t)
  const tenDaysAgo = new Date(Date.now() - 10 * 24 * 3600 * 1000).toISOString()
  const fiveMinAgo = new Date(Date.now() - 5 * 60 * 1000).toISOString()
  const idA = `grok-chat-${HISTORY_UUIDS.assistantA}`
  const idB = `grok-chat-${HISTORY_UUIDS.assistantB}`

  await writeHistorySession(f, { raw: HISTORY_UUIDS.assistantA, cwd: f.cwd, updatedAt: tenDaysAgo, title: 'Resumed live chat' })
  await writeHistorySession(f, { raw: HISTORY_UUIDS.assistantB, cwd: f.cwd, updatedAt: tenDaysAgo, title: 'Disk-advanced chat' })
  await f.runtime.driver.listSessions()

  // Continue assistantA live without rewriting its older summary.json on disk.
  await f.runtime.driver.send({ session_id: idA, text: 'Resume this older thread', client_msg_id: 'hist-live-1' })
  await until('resumed prompt started', () => f.acp.prompts.length === 1)
  f.acp.prompts[0].resolve({ stopReason: 'end_turn' })
  await f.runtime.sessions.get(idA).tail

  // Advance assistantB on disk more recently than the in-memory copy without re-scanning.
  await writeHistorySession(f, { raw: HISTORY_UUIDS.assistantB, cwd: f.cwd, updatedAt: fiveMinAgo, title: 'Disk-advanced chat' })

  const recent = await f.runtime.driver.listHistory({
    since: new Date(Date.now() - 3600 * 1000).toISOString(),
    until: new Date(Date.now() + 3600 * 1000).toISOString(),
    limit: 200,
  })
  assert.deepEqual(
    recent.rows.map((r) => r.session_id),
    [idA, idB],
    'live-updated session must stay in recent history window ahead of older disk-updated session',
  )
  const rowA = recent.rows[0]
  assert.equal(rowA.active_at, rowA.updated_at)
  assert.ok(Date.parse(rowA.active_at) > Date.parse(fiveMinAgo), 'fresher live timestamp must not be shadowed by stale disk active_at')

  const rowB = recent.rows[1]
  assert.equal(rowB.active_at, fiveMinAgo)
  assert.equal(rowB.updated_at, fiveMinAgo, 'fresher disk summary timestamp must also advance merged updated_at')
})

test('stop() aborts active turns, drops queued turns, and drains metadata writes without persisting synthetic failures', async (t) => {
  const f = await fixture(t)
  // Mirror real GrokAcp.stop(), which rejects pending RPCs and subsequent calls with a stop error.
  let acpStopped = false
  const origReady = f.acp.ready.bind(f.acp)
  const origCall = f.acp.call.bind(f.acp)
  f.acp.ready = async () => {
    if (acpStopped) throw new Error('Grok runtime is stopped')
    return origReady()
  }
  f.acp.call = async (method, params, timeout) => {
    if (acpStopped) throw new Error('Grok runtime is stopped')
    return origCall(method, params, timeout)
  }
  f.acp.stop = async () => {
    acpStopped = true
    for (const p of f.acp.prompts.splice(0)) p.reject(new Error('Grok runtime stopped'))
  }

  await f.start()
  await f.send('Active turn')
  await until('active prompt dispatched', () => f.acp.prompts.length === 1)
  const queued = await f.send('Queued turn')
  assert.equal(queued.queued, true)

  await f.runtime.stop()

  const s = f.runtime.sessions.get(ID)
  assert.equal(s.running, false)
  assert.equal(s.queued, 0)
  assert.equal(s.failure, null, 'stopping cleanly must not record a synthetic failure on the active turn')
  assert.equal(f.acp.calls.filter((c) => c.method === 'session/prompt').length, 1, 'queued turns must not start after stop()')
  const dir = join(f.home, '.grok', 'sessions', encodeURIComponent(f.cwd), RAW)
  const meta = JSON.parse(await readFile(join(dir, 'persona-runtime.json'), 'utf8'))
  assert.equal(meta.failure, undefined, 'stop() must not persist a synthetic shutdown failure to persona-runtime.json')
})

test('session.start forwards image-only initial prompts and permission prompts fall back to stored tool details', async (t) => {
  const f = await fixture(t)
  await f.node.peer.call('session.start', {
    cwd: f.cwd,
    assistant: true,
    permission_mode: 'default',
    prompt: '',
    images: [{ data: 'aGVsbG8=', mime: 'image/png' }],
    client_msg_id: 'start-img-only',
  })
  await until('image-only start prompt sent', () => f.acp.prompts.length === 1)
  assert.deepEqual(
    f.acp.prompts[0].params.prompt.find((b) => b.type === 'image'),
    { type: 'image', data: 'aGVsbG8=', mimeType: 'image/png' },
  )

  // Grok ACP emits tool details in tool_call and may omit title/rawInput on session/request_permission.
  f.acp.update({
    sessionUpdate: 'tool_call',
    toolCallId: 'perm-stored',
    _meta: { 'x.ai/tool': { name: 'run_terminal_command' } },
    title: 'Run command',
    rawInput: { command: 'ls -la /tmp' },
  })
  f.node.resolve = () => ({ allow: true })
  const perm = await f.acp.request('session/request_permission', {
    sessionId: RAW,
    toolCall: { toolCallId: 'perm-stored' },
    options: [{ kind: 'allow_once', optionId: 'yes' }],
  })
  assert.deepEqual(perm, { outcome: { outcome: 'selected', optionId: 'yes' } })
  assert.equal(f.node.asked.length, 1)
  assert.equal(f.node.asked[0].tool_name, 'Bash')
  assert.deepEqual(f.node.asked[0].tool_input, { command: 'ls -la /tmp' })
  await f.done()
})

test('watch/cursor, item, image, modes, and send discover on-disk conversations lazily without a prior listSessions scan', async (t) => {
  const logs = []
  const f = await fixture(t, { log: (m) => logs.push(m) })
  const { dir } = await nativeSummary(f)
  const transcript = [
    { method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'hello from disk' } } } },
    { method: 'session/update', params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'image', mimeType: 'image/png', data: 'aGVsbG8=' } } } },
  ].map((line) => JSON.stringify(line)).join('\n') + '\n'
  await writeFile(join(dir, 'updates.jsonl'), transcript)

  // Each RPC must independently discover the on-disk session when the in-memory map is cold.
  f.runtime.sessions.clear()
  await f.node.peer.call('session.watch', { session_id: ID, since_seq: 0 })
  assert.equal(f.runtime.sessions.has(ID), true, 'session.watch cursor lookup must discover on-disk session')
  assert.equal(logs.some((m) => m.includes('catch up')), false, `unexpected watch catch-up error: ${logs.join('; ')}`)
  await f.node.peer.call('session.unwatch', { session_id: ID })

  f.runtime.sessions.clear()
  const it = await f.node.peer.call('session.item', { session_id: ID, item_id: '1#0' })
  assert.equal(it.text, 'hello from disk')

  f.runtime.sessions.clear()
  const img = await f.node.peer.call('session.image', { session_id: ID, item_id: '2#0' })
  assert.equal(img.mime, 'image/png')
  assert.equal(img.data, 'aGVsbG8=')

  f.runtime.sessions.clear()
  await f.node.peer.call('session.modes', { session_id: ID, permission_mode: 'acceptEdits' })
  assert.equal(f.runtime.sessions.get(ID)?.mode, 'acceptEdits')

  f.runtime.sessions.clear()
  await f.send('follow up after restart')
  await until('lazy-discovered send prompt dispatched', () => f.acp.prompts.length === 1)
  assert.equal(f.acp.prompts[0].params.sessionId, RAW)
  await f.done()

  await assert.rejects(
    f.node.peer.call('session.send', { session_id: 'grok-chat-00000000-0000-4000-8000-000000000000', text: 'missing' }),
    /unavailable|not_found/,
  )
})
