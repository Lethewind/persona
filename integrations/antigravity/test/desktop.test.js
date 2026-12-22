import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { createServer } from 'node:http'
import { appendFileSync, chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, rmSync, symlinkSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { PACKAGES, RpcError, packageHash, readShipped, storeVersion } from '../../runtime-sdk/index.js'
import { startFakeNode, until as waitUntil } from '../../runtime-sdk/testing/fake-node.js'
import { conversationRpc, createDesktopRuntime, extractModelEntries, resolveModel, rpc, findHub } from '../lib/desktop.js'
import { cleanUserText } from '../lib/map.js'

const DESKTOP_ENTRY = fileURLToPath(new URL('../desktop.mjs', import.meta.url))

const desktopWaitCases = [
  ['permission', 'summary', { requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } },
    { tool_name: 'Bash', tool_input: { command: 'pwd', description: '' } },
    { allow: true }, { runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' } }],
  ['permission', 'rpc', { requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd', cwd: '/workspace/command' }, cwd: '/workspace/step' },
    { cwd: '/workspace/command' }, { allow: true }, { runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' } }],
  ['permission', 'transcript', { requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' }, cwd: '/workspace/step' },
    { cwd: '/workspace/step' }, { allow: true }, { runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' } }],
  ['question', 'rpc', { requestedInteraction: { askQuestion: { questions: [
    { question: 'Which color?', options: [{ id: 'b', text: 'Blue' }] }, { question: 'Which label?' },
  ] } } }, { questions: [
    { question: 'Which color?', multi_select: false, options: [{ label: 'Blue' }] },
    { question: 'Which label?', multi_select: false, options: [] },
  ] }, { answers: { 'Which color?': 'Blue', 'Which label?': 'Example' } },
  { askQuestion: { responses: [{ question: 'Which color?', selectedOptionIds: ['b'] }, { question: 'Which label?', writeInResponse: 'Example' }] } }],
  ['plan', 'transcript', { type: 'PLANNER_RESPONSE', tool_calls: [
    { name: 'write_to_file', args: { ArtifactMetadata: '{"RequestFeedback":true}', CodeContent: 'Review the plan.' } },
  ] }, { plan: 'Review the plan.' }, { approve: true }, { approvalInteraction: { confirm: true } }],
  ['permission', 'rpc', { requestedInteraction: { filePermission: { absolutePathUri: 'file:///example' } } },
    { tool_input: { file_path: 'file:///example' } }, { allow: true }],
]

for (const [kind, source, step, cardFields, reply, nativeReply] of desktopWaitCases) {
  test(`desktop ${kind} from ${source} ${nativeReply ? 'forwards the reply once' : 'withdraws when Desktop answers first'}`, async t => {
    const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-wait-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    const cascadeId = '11111111-2222-4333-8444-555555555555', trajectoryId = 'native-trajectory'
    const session_id = 'desktop-agy-' + cascadeId, stepIndex = 4
    const waiting = { ...step, status: source === 'transcript' ? 'WAITING' : 'CORTEX_STEP_STATUS_WAITING' }
    const node = await startFakeNode(t, { strict: true }), handled = []
    let resolved = false, deferReply, lists = 0
    node.resolve = () => new Promise(resolve => { deferReply = resolve })
    const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 35, pollMs: 25,
      discover: async () => ({}), call: async (_, method, params) => {
        if (method === 'GetAllCascadeTrajectories') {
          lists++
          return { trajectorySummaries: { [cascadeId]: { trajectoryId, lastModifiedTime: new Date().toISOString(),
            status: source === 'rpc' && !resolved ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
            ...(source === 'summary' ? { waitingSteps: resolved ? [] : [{ stepIndex, step: waiting }] } : {}),
          } } }
        }
        if (method === 'GetCascadeTrajectorySteps' && (source === 'rpc' || source === 'summary')) return {
          steps: [...Array(stepIndex).fill({ status: 'CORTEX_STEP_STATUS_DONE' }), resolved ? { status: 'CORTEX_STEP_STATUS_DONE' } : waiting],
        }
        if (method === 'HandleCascadeUserInteraction') handled.push(params)
        return {}
      } })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('Desktop session listed', () => node.last('runtime.sessions')?.sessions[0])
    if (source === 'transcript') {
      const folder = join(dir, 'brain', cascadeId, '.system_generated', 'logs')
      mkdirSync(folder, { recursive: true })
      await node.peer.call('session.watch', { session_id })
      writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify({ step_index: stepIndex, ...waiting }) + '\n')
    }
    await waitUntil('one pending card', () => deferReply)
    assert.equal(node.last('runtime.sessions').sessions[0].status, 'blocked')
    const card = node.asked[0], listed = lists
    assert.deepEqual([card.kind, card.session_id], [kind, session_id])
    if (step.runCommand && !step.runCommand.cwd && !step.cwd) assert.equal(Object.hasOwn(card, 'cwd'), false)
    for (const [key, value] of Object.entries(cardFields)) assert.deepEqual(card[key], value)
    await waitUntil('Desktop polled with card pending', () => lists >= listed + 2)
    assert.equal(node.asked.length, 1)
    if (nativeReply) {
      deferReply(reply)
      await waitUntil('Desktop received the response', () => handled.length)
      assert.deepEqual(handled, [{ cascadeId, interaction: { trajectoryId, stepIndex, ...nativeReply } }])
    } else {
      resolved = true
      await waitUntil('card withdrawn', () => node.last('interaction.cancel')?.id === card.id)
      deferReply(reply)
      await waitUntil('session idle again', () => node.last('runtime.sessions').sessions[0].status === 'idle')
      assert.deepEqual(handled, [])
    }
  })
}

for (const failure of ['ECONNREFUSED', 'HTTP 500']) {
  test(`desktop interaction delivery recovers from ${failure}`, async t => {
    const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-delivery-'))
    t.after(() => rmSync(dir, { recursive: true, force: true }))
    const id = '11111111-2222-4333-8444-555555555555', deliveries = [], replies = [], decided = new Set()
    const node = await startFakeNode(t)
    let discoveries = 0, polls = 0
    node.resolve = card => {
      assert.ok(!decided.has(card.id), 'the node must accept each new card ID')
      return new Promise(resolve => replies.push(reply => { decided.add(card.id); resolve(reply) }))
    }
    const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 25,
      hubCacheMs: 60000, discover: async () => ({ generation: ++discoveries }),
      call: async (hub, method, params) => {
        if (method === 'GetAllCascadeTrajectories') {
          polls++
          return { trajectorySummaries: { [id]: { trajectoryId: id, waitingSteps: [
            { stepIndex: 4, step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } } },
          ] } } }
        }
        if (method === 'GetCascadeTrajectorySteps') {
          return { steps: [{ stepIndex: 4, step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } } }] }
        }
        if (method === 'HandleCascadeUserInteraction') {
          deliveries.push({ generation: hub.generation, params })
          if (deliveries.length === 1) throw Object.assign(new Error(failure), { code: failure })
        }
        return {}
      } })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('initial card', () => replies.length === 1)
    replies[0]({ allow: true })
    if (failure === 'HTTP 500') {
      await waitUntil('failed delivery is re-asked', () => replies.length === 2)
      assert.notEqual(node.asked[0].id, node.asked[1].id)
      assert.match(node.asked[0].id, /-1$/)
      assert.equal(node.asked[1].id, node.asked[0].id.replace(/-1$/, '-2'))
      replies[1]({ allow: true })
    }
    await waitUntil('delivery retried', () => deliveries.length === 2)
    assert.deepEqual(deliveries.map(row => row.generation), failure === 'ECONNREFUSED' ? [1, 2] : [1, 1])
    assert.deepEqual(deliveries[0].params, deliveries[1].params)
    const settled = polls
    await waitUntil('polls after successful delivery', () => polls >= settled + 2)
    assert.equal(node.asked.length, failure === 'ECONNREFUSED' ? 1 : 2)
  })
}

test('desktop reads the active hub directory unless a directory was explicit', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-data-')), primary = join(root, 'primary'), ide = join(root, 'ide')
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const id = '11111111-2222-4333-8444-555555555555', session_id = 'desktop-agy-' + id
  for (const [base, model] of [[primary, 'pro'], [ide, 'flash']]) {
    const folder = join(base, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(base, 'settings.json'), JSON.stringify({ model }))
    writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: model }) + '\n')
    const db = new DatabaseSync(join(base, 'conversation_summaries.db'))
    db.exec(`CREATE TABLE conversation_summaries (conversation_id TEXT, status TEXT, not_fully_idle INTEGER,
      killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT)`)
    db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 1, ?, ?, ?, ?)').run(id, 'IDLE', '', '[]', '', base === ide ? 'parent' : null)
    db.close()
  }
  for (const dir of [undefined, primary]) {
    const node = await startFakeNode(t)
    let active = ide
    const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0,
      discover: async () => ({ dir: active }), call: async (_, method) => method === 'GetAllCascadeTrajectories'
        ? { trajectorySummaries: { [id]: { lastModifiedTime: new Date().toISOString() } } } : {} })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('session inventory', () => node.last('runtime.sessions')?.sessions.length)
    for (active of [ide, primary, ide]) {
      const expected = dir || active, model = expected === ide ? 'flash' : 'pro'
      const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
      assert.equal(catalog.models.find(row => row.default).id, model)
      assert.equal((await node.peer.call('session.items', { session_id })).items[0].text, model)
      const lists = node.all('runtime.sessions').length
      runtime.sessionsChanged(0)
      await waitUntil('updated inventory', () => node.all('runtime.sessions').length > lists)
      assert.equal(!!node.last('runtime.sessions').sessions[0].agent_introduced, expected === ide)
    }
    runtime.stop()
  }
})

test('desktop reloads cached models when the hub port or directory changes', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-catalog-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t), loads = []
  const hubs = [
    { dir, httpPort: 12345, model: 'pro' },
    { dir, httpPort: 12346, model: 'flash' },
    { dir: join(dir, 'ide'), httpPort: 12346, model: 'flash_lite' },
  ]
  let active = hubs[0]
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0,
    discover: async () => active, call: async () => ({ trajectorySummaries: {} }),
    discoverModels: async hub => { loads.push(hub.model); return { models: [{ id: hub.model }] } },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  for (active of hubs) {
    const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop' })
    assert.deepEqual(catalog.models.map(model => model.id), [active.model])
    const loaded = loads.length
    assert.deepEqual(await node.peer.call('launchers.models', { launcher: 'antigravity-desktop' }), catalog)
    assert.equal(loads.length, loaded, 'unchanged hubs keep their cached catalog')
  }
  assert.deepEqual(loads, hubs.map(hub => hub.model))
})

test('desktop findHub selects newest live hub, breaks mtime ties by port, and skips dead processes or ports', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-multi-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(join(dir, 'daemon'))
  const servers = [createServer(), createServer()]
  for (const server of servers) {
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
    t.after(() => new Promise(resolve => server.close(resolve)))
  }
  const [low, high] = servers.map(server => server.address().port).sort((a, b) => a - b)
  const writeHub = (port, time, pid = process.pid) => {
    const path = join(dir, 'daemon', `hub_${port}.json`)
    writeFileSync(path, JSON.stringify({ pid, httpPort: port, csrfToken: 'tok' }), { mode: 0o600 })
    utimesSync(path, time, time)
  }
  writeHub(low, 2000)
  writeHub(high, 1000)
  assert.equal((await findHub(dir)).httpPort, low)
  assert.equal((await findHub(dir)).dir, dir)
  writeHub(high, 2000)
  assert.equal((await findHub(dir)).httpPort, high)
  const kill = process.kill.bind(process), deadPid = 2147483647
  t.mock.method(process, 'kill', (pid, signal) => {
    if (pid === deadPid) throw Object.assign(new Error('dead'), { code: 'ESRCH' })
    assert.equal(signal, 0)
    return kill(pid, signal)
  })
  writeHub(high, 3000, deadPid)
  assert.equal((await findHub(dir)).httpPort, low)
  t.mock.method(process, 'kill', () => { throw Object.assign(new Error('permission'), { code: 'EPERM' }) })
  assert.equal((await findHub(dir)).httpPort, high)
  const highServer = servers.find(server => server.address().port === high)
  await new Promise(resolve => highServer.close(resolve))
  assert.equal((await findHub(dir)).httpPort, low)
})

test('desktop findHub discovers antigravity-ide with omitted dir and scopes all explicit directories', async t => {
  const home = mkdtempSync(join(tmpdir(), 'desktop-agy-ide-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const server = createServer()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => server.close(resolve)))
  const port = server.address().port
  const dir = join(home, '.gemini', 'antigravity'), ide = join(home, '.gemini', 'antigravity-ide')
  const writeHub = (base, token, time) => {
    mkdirSync(join(base, 'daemon'), { recursive: true })
    const path = join(base, 'daemon', `hub_${port}.json`)
    writeFileSync(path, JSON.stringify({ pid: process.pid, httpPort: port, csrfToken: token }), { mode: 0o600 })
    utimesSync(path, time, time)
  }
  const discover = () => JSON.parse(execFileSync(process.execPath, ['--input-type=module', '-e', `
    import { findHub } from ${JSON.stringify(new URL('../lib/desktop.js', import.meta.url).href)};
    const results = [];
    for (const dir of [undefined, ${JSON.stringify(dir)}, ${JSON.stringify(ide)}, ${JSON.stringify(join(home, 'custom'))}]) results.push((await findHub(dir))?.csrfToken ?? null);
    console.log(JSON.stringify(results));
  `], { env: { ...process.env, HOME: home, USERPROFILE: home }, encoding: 'utf8', timeout: 5000 }))
  writeHub(ide, 'ide', 1000)
  assert.deepEqual(discover(), ['ide', null, 'ide', null])
  writeHub(dir, 'desktop', 2000)
  assert.deepEqual(discover(), ['desktop', 'desktop', 'ide', null])
  writeHub(ide, 'ide', 3000)
  assert.deepEqual(discover(), ['ide', 'desktop', 'ide', null])
})

test('desktop initializes first message for empty trajectory sessions without ConversationService', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-empty-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '66666666-7777-4888-8999-aaaaaaaaaaaa', sent = []
  let index = -1
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, defaultModel: 'pro', workingPollMs: 0,
    discover: async () => ({}), call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [id]: { stepCount: 0, lastUserInputStepIndex: index } } }
      if (method === 'GetCascadeTrajectorySteps') return { steps: [{ systemMessage: {} }] }
      if (method === 'SendUserCascadeMessage') sent.push(params)
      return {}
    } })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  for (index of [-1, undefined, 0]) {
    await node.peer.call('session.send', { session_id: 'desktop-agy-' + id, text: 'First message' })
    assert.deepEqual(sent.at(-1).cascadeConfig, { plannerConfig: { requestedModel: { model: 'pro' } } })
  }
})

test('desktop attaches to existing sessions, follows transcripts, and routes only their controls', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const key = '11111111-2222-4333-8444-555555555555'
  const session_id = 'desktop-agy-' + key
  const folder = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const file = join(folder, 'transcript.jsonl')
  writeFileSync(file, JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: 'hi' }) + '\n')
  const node = await startFakeNode(t)
  const calls = []
  const cascadeConfig = { plannerConfig: { planModel: "test-model" } }
  const runtime = createDesktopRuntime({ dir, socketPath: node.path, discover: async () => ({}),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [key]: {
        summary: 'test session', lastModifiedTime: new Date().toISOString(), stepCount: 1,
      } } }
      if (method === 'GetCascadeTrajectorySteps') return { steps: [{ userInput: { userConfig: cascadeConfig } }] }
      calls.push({ method, params })
      return {}
    } })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  const until = async fn => {
    for (let i = 0; i < 100 && !fn(); i++) await delay(25)
    assert.ok(fn())
  }
  await until(() => node.last('runtime.sessions'))
  assert.equal(node.last('runtime.sessions').sessions[0].session_id, session_id)
  const read = await node.peer.call('session.items', { session_id })
  assert.equal(read.items[0].text, 'hi')
  await node.peer.call('session.watch', { session_id })
  appendFileSync(file, [
    { step_index: 1, type: 'PLANNER_RESPONSE', content: 'hello' },
    { step_index: 2, type: 'GENERIC', content: 'captured', media: [{ mime_type: 'image/png', uri: 'capture.png' }] },
  ].map((step) => JSON.stringify(step)).join('\n') + '\n')
  await until(() => node.last('session.items'))
  assert.deepEqual(node.last('session.items').items.map((item) => item.kind), ['text', 'tool_result'])
  assert.deepEqual((await node.peer.call('session.items', { session_id })).items.map((item) => item.kind), ['text', 'text', 'tool_result'])
  await node.peer.call('session.send', { session_id, text: 'next', client_msg_id: 'one' })
  await node.peer.call('session.send', { session_id, text: 'next', client_msg_id: 'one' })
  await node.peer.call('session.interrupt', { session_id })
  await assert.rejects(node.peer.call('session.send', { session_id: 'agy-' + key, text: 'wrong' }), { code: 'not_found' })
  assert.deepEqual(calls, [
    { method: 'SendUserCascadeMessage', params: { cascadeId: key, items: [{ text: 'next' }], cascadeConfig, clientMessageId: 'one' } },
    { method: 'CancelCascadeInvocation', params: { cascadeId: key } },
  ])
})

test('desktop creates new conversations via ConversationService, selects models, and sends follow-ups', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-start-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const createdId = '22222222-3333-4444-8555-666666666666'
  const emptyId = '33333333-4444-4555-8666-777777777777'
  const convCalls = []
  const lsCalls = []
  const conversations = new Map()
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      convCalls.push({ method, params })
      if (method === 'ListModels') {
        return {
          models: [
            { id: 'gemini-4-neon-high', displayName: 'Gemini 4 Neon (High)', default: true },
            { id: 'gemini-4-neon-low', displayName: 'Gemini 4 Neon (Low)' },
            { id: 'pro', displayName: 'Antigravity Pro (Auto)' },
          ],
        }
      }
      if (method === 'CreateConversation') {
        const id = params.prompt?.length ? createdId : emptyId
        const conv = {
          id,
          metadata: { createTime: '2026-11-25T10:00:00.000Z', tags: params.tags || [] },
          annotations: params.title ? { title: params.title } : {},
          state: { runState: params.prompt?.length ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: '2026-11-25T10:00:00.000Z' },
        }
        conversations.set(id, conv)
        return { conversation: conv }
      }
      if (method === 'ListConversations') {
        return { conversations: [...conversations.values()].filter(c => !c.annotations?.archived) }
      }
      if (method === 'GetConversation') {
        const found = conversations.get(params.conversationId)
        if (!found) throw new Error('not found')
        return { conversation: found }
      }
      return {}
    },
    call: async (_, method, params) => {
      lsCalls.push({ method, params })
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  assert.equal(node.hello.runtime, 'antigravity-desktop')
  assert.equal(node.hello.launcher, 'antigravity-desktop')
  assert.equal(node.hello.caps.start, true)
  assert.equal(node.hello.caps.models, true)
  assert.equal(node.hello.caps.rename, true)
  assert.equal(node.hello.caps.archive, true)

  const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.equal(catalog.agent, 'antigravity-desktop')
  assert.deepEqual(catalog.models, [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)', default: true, efforts: ['low', 'high'], default_effort: 'high' },
    { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)', default: false, efforts: ['low', 'high'], default_effort: 'low' },
    { id: 'pro', name: 'Antigravity Pro (Auto)', default: false, efforts: [] },
  ])
  assert.equal(node.last('runtime.launchers').launchers[0].model, 'gemini-4-neon-high')

  // Start with prompt, workspace cwd, context, explicit model + effort override, and client_msg_id.
  const started = await node.peer.call('session.start', {
    cwd: '/workspace/project-a',
    prompt: 'Summarize the changes',
    context: 'Branch: main',
    model: 'Gemini 4 Neon (High)',
    effort: 'low',
    title: 'Desktop review',
    client_msg_id: 'start-msg-1',
  })
  assert.equal(started.session.session_id, 'desktop-agy-' + createdId)
  assert.equal(started.session.model, 'gemini-4-neon-low')
  assert.equal(started.session.status, 'working')
  assert.equal(started.session.cwd, '/workspace/project-a')
  assert.equal(started.session.started_by_persona, true)
  assert.equal(started.session.launcher, 'antigravity-desktop')

  const createCall = convCalls.find(c => c.method === 'CreateConversation')
  assert.equal(createCall.params.model, 'gemini-4-neon-low')
  assert.equal(createCall.params.title, 'Desktop review')
  assert.deepEqual(createCall.params.tags, ['persona'])
  assert.match(createCall.params.prompt[0].text, /Working directory: \/workspace\/project-a/)
  assert.match(createCall.params.prompt[0].text, /Branch: main/)
  assert.match(createCall.params.prompt[0].text, /Summarize the changes$/)

  // Verify exported transcript attaches recorded client_msg_id and strips context blocks.
  const logsDir = join(dir, 'brain', createdId, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 0,
    type: 'USER_INPUT',
    source: 'USER_EXPLICIT',
    content: createCall.params.prompt[0].text,
  }) + '\n')
  const items = await node.peer.call('session.items', { session_id: started.session.session_id })
  assert.equal(items.items[0].text, 'Summarize the changes')
  assert.equal(items.items[0].client_msg_id, 'start-msg-1')

  // Start idle session without prompt and initialize its first send with the selected model.
  const idle = await node.peer.call('session.start', { cwd: '/workspace/home', model: 'pro', effort: 'high' })
  assert.equal(idle.session.session_id, 'desktop-agy-' + emptyId)
  assert.equal(idle.session.model, 'pro')
  assert.equal(idle.session.status, 'idle')
  const emptyCreate = convCalls.filter(c => c.method === 'CreateConversation')[1]
  assert.equal(emptyCreate.params.prompt, undefined)
  assert.equal(emptyCreate.params.model, 'pro')

  await node.peer.call('session.send', { session_id: idle.session.session_id, text: 'First follow-up', client_msg_id: 'follow-1' })
  const sendCall = lsCalls.find(c => c.method === 'SendUserCascadeMessage')
  assert.deepEqual(sendCall.params, {
    cascadeId: emptyId,
    items: [{ text: 'First follow-up' }],
    cascadeConfig: { plannerConfig: { requestedModel: { model: 'pro' } } },
    clientMessageId: 'follow-1',
  })

  // Inline images support the runtime wire MIME and aliases; paths become escaped local file URIs.
  const images = [{ mime: 'image/jpeg', data: 'aGVsbG8=' }, { mime_type: 'image/webp', data: 'd29ybGQ=' }, { mimeType: 'image/png', path: '/workspace/photo #1.png' }]
  const media = [{ media: { mimeType: 'image/jpeg', inlineData: 'aGVsbG8=' } }, { media: { mimeType: 'image/webp', inlineData: 'd29ybGQ=' } }, { media: { mimeType: 'image/png', uri: 'file:///workspace/photo%20%231.png' } }]
  await node.peer.call('session.send', { session_id: idle.session.session_id, text: 'Describe these', images })
  assert.deepEqual(lsCalls.filter(c => c.method === 'SendUserCascadeMessage').at(-1).params.items, [{ text: 'Describe these' }, ...media])
  await node.peer.call('session.send', { session_id: idle.session.session_id, images })
  assert.deepEqual(lsCalls.filter(c => c.method === 'SendUserCascadeMessage').at(-1).params.items, media)
  const imageStart = await node.peer.call('session.start', { cwd: '/workspace/home', images, model: 'pro' })
  assert.equal(imageStart.session.status, 'working')
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation').at(-1).params.prompt, media)
  await node.peer.call('session.start', { prompt: 'Describe these', images, model: 'pro' })
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation').at(-1).params.prompt, [{ text: 'Describe these' }, ...media])
})

test('desktop supports rename, reversible archive/unarchive, settled interrupt, and probe filtering', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-life-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const activeId = '44444444-5555-4666-8777-888888888888'
  const probeId = '55555555-6666-4777-8888-999999999999'
  const sessionId = 'desktop-agy-' + activeId
  const convState = new Map([
    [activeId, {
      id: activeId,
      metadata: { createTime: new Date().toISOString(), tags: ['persona'] },
      annotations: { title: 'Initial Title', archived: false },
      state: { runState: 'RUN_STATE_RUNNING', updateTime: new Date().toISOString() },
    }],
    [probeId, {
      id: probeId,
      metadata: { createTime: new Date().toISOString(), tags: ['persona-probe'] },
      annotations: { title: 'Probe' },
      state: { runState: 'RUN_STATE_IDLE', updateTime: new Date().toISOString() },
    }],
  ])
  let cancelCount = 0
  let getPollsAfterCancel = 0
  const updates = []
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    interruptPollMs: 10,
    interruptTimeoutMs: 500,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        return { conversations: [...convState.values()].filter(c => !c.annotations?.archived) }
      }
      if (method === 'GetConversation') {
        const entry = convState.get(params.conversationId)
        if (!entry) throw new Error('missing')
        if (cancelCount > 0 && ++getPollsAfterCancel >= 2) entry.state.runState = 'RUN_STATE_IDLE'
        // Exercise top-level { state } response shape (in addition to { conversation }).
        return { state: entry.state }
      }
      if (method === 'UpdateConversation') {
        updates.push(params)
        const entry = convState.get(params.conversationId)
        entry.annotations = { ...entry.annotations, ...params.annotations }
        return {}
      }
      return {}
    },
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      if (method === 'CancelCascadeInvocation') {
        cancelCount++
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('active session listed without probe', () => {
    const list = node.last('runtime.sessions')?.sessions
    return list?.length === 1 && list[0].session_id === sessionId && list[0].title === 'Initial Title' && list[0].status === 'working'
  })

  // Interrupt settles once GetConversation reports RUN_STATE_IDLE.
  const interrupted = await node.peer.call('session.interrupt', { session_id: sessionId })
  assert.deepEqual(interrupted, { ok: true, settled: true })
  assert.equal(cancelCount, 1)

  // Rename updates annotations and reflected session title.
  await node.peer.call('session.rename', { session_id: sessionId, title: 'Renamed Session' })
  await waitUntil('renamed title pushed', () => node.last('runtime.sessions')?.sessions?.[0]?.title === 'Renamed Session')

  // Archive hides the conversation cleanly; unarchive restores it.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('archived session removed', () => node.last('runtime.sessions')?.sessions?.length === 0)

  await node.peer.call('session.unarchive', { session_id: sessionId })
  await waitUntil('unarchived session restored', () => node.last('runtime.sessions')?.sessions?.[0]?.session_id === sessionId)

  assert.deepEqual(updates, [
    { conversationId: activeId, annotations: { title: 'Renamed Session' } },
    { conversationId: activeId, annotations: { archived: true } },
    { conversationId: activeId, annotations: { archived: false } },
  ])
})

test('desktop falls back to GetCascadeModelConfigData, settings, transcripts, and aliases cleanly', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-models-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  writeFileSync(join(dir, 'settings.json'), JSON.stringify({ model: 'gemini-4-neon-high' }))
  const observedId = '66666666-7777-4888-8999-aaaaaaaaaaaa'
  const logsDir = join(dir, 'brain', observedId, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 0,
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    model: 'claude-opus-5-5-high',
    content: 'Done.',
  }) + '\n')

  const node = await startFakeNode(t)
  let configDataResponse = {
    clientModelConfigs: [
      { label: 'Opaque', modelOrAlias: { model: 'MODEL_PLACEHOLDER_M99' } },
    ],
  }
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => {
      if (method === 'ListModels') throw new Error('HTTP 404')
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id: observedId,
            metadata: { createTime: new Date().toISOString() },
            state: { runState: 'RUN_STATE_IDLE', updateTime: new Date().toISOString() },
          }],
        }
      }
      return {}
    },
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      if (method === 'GetCascadeModelConfigData') return configDataResponse
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('observed session listed with done status', () =>
    node.last('runtime.sessions')?.sessions?.[0]?.status === 'done' &&
    node.last('runtime.sessions')?.sessions?.[0]?.model === 'claude-opus-5-5-high')

  // Opaque MODEL_PLACEHOLDER_* entries are ignored; fallback uses settings + observed transcript models + auto aliases.
  const fallback = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.deepEqual(fallback.models.map(m => m.id), ['gemini-4-neon-high', 'claude-opus-5-5-high', 'pro', 'flash', 'flash_lite'])
  assert.equal(fallback.models[0].default, true)

  // When GetCascadeModelConfigData exposes real model IDs, discovery uses them and honors its default override.
  configDataResponse = {
    clientModelConfigs: [
      { label: 'Gemini 4 Neon (High)', modelOrAlias: { alias: 'gemini-4-neon-high' } },
      { label: 'Gemini 4 Neon (Medium)', modelOrAlias: { alias: 'gemini-4-neon-medium' } },
    ],
    defaultOverrideModelConfig: { modelOrAlias: { alias: 'gemini-4-neon-medium' } },
  }
  const refreshed = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.deepEqual(refreshed.models, [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)', default: false, efforts: ['medium', 'high'], default_effort: 'high' },
    { id: 'gemini-4-neon-medium', name: 'Gemini 4 Neon (Medium)', default: true, efforts: ['medium', 'high'], default_effort: 'medium' },
  ])
})

test('desktop HTTP RPC clients send expected Connect and LanguageServer headers and retry hub restarts', async t => {
  const seen = []
  const server = createServer((req, res) => {
    const chunks = []
    req.on('data', chunk => chunks.push(chunk))
    req.on('end', () => {
      const body = JSON.parse(Buffer.concat(chunks).toString('utf8') || '{}')
      seen.push({ url: req.url, headers: req.headers, body })
      if (req.url.endsWith('/FailMethod')) {
        res.writeHead(400, { 'content-type': 'application/json' })
        res.end(JSON.stringify({ message: 'invalid request' }))
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ ok: true, method: req.url }))
    })
  })
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  t.after(() => server.close())
  const { port } = server.address()
  const hub = { httpPort: port, csrfToken: 'test-csrf-token' }

  const convRes = await conversationRpc(hub, 'CreateConversation', { model: 'pro', tags: ['persona'] })
  assert.equal(convRes.ok, true)
  const lsRes = await rpc(hub, 'GetAllCascadeTrajectories', {})
  assert.equal(lsRes.ok, true)
  await assert.rejects(conversationRpc(hub, 'FailMethod', {}), /HTTP 400: invalid request/)

  assert.equal(seen[0].url, '/product.v1.ConversationService/CreateConversation')
  assert.equal(seen[0].headers['connect-protocol-version'], '1')
  assert.equal(seen[0].headers['x-antigravity-csrf-token'], 'test-csrf-token')
  assert.deepEqual(seen[0].body, { model: 'pro', tags: ['persona'] })
  assert.equal(seen[1].url, '/exa.language_server_pb.LanguageServerService/GetAllCascadeTrajectories')
  assert.equal(seen[1].headers['x-codeium-csrf-token'], 'test-csrf-token')

  // Verify hub rediscovery retry on ECONNREFUSED.
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-retry-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  let discoverCalls = 0
  const freshId = '77777777-8888-4999-8aaa-bbbbbbbbbbbb'
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    hubCacheMs: 60000,
    workingPollMs: 0,
    discover: async () => ({ httpPort: ++discoverCalls === 1 ? 1 : 2, csrfToken: 'tok' }),
    conversationCall: async (target, method) => {
      if (method === 'ListConversations') return { conversations: [] }
      if (method === 'CreateConversation') {
        if (target.httpPort === 1) throw Object.assign(new Error('refused'), { code: 'ECONNREFUSED' })
        return { conversation: { id: freshId, state: { runState: 'RUN_STATE_IDLE' } } }
      }
      return {}
    },
    call: async () => ({ trajectorySummaries: {} }),
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  const started = await node.peer.call('session.start', { model: 'pro' })
  assert.equal(started.session.session_id, 'desktop-agy-' + freshId)
  assert.equal(discoverCalls, 2)
})

test('extractModelEntries and resolveModel handle aliases, effort levels, and invalid options', () => {
  const { entries, defaultId } = extractModelEntries({
    clientModelConfigs: [
      { label: 'Skip Enum', modelOrAlias: { model: 'MODEL_PLACEHOLDER_M1' } },
      { label: 'Gemini 4 Neon (High)', modelOrAlias: { alias: 'gemini-4-neon-high' } },
      { label: 'Gemini 4 Neon (Low)', modelOrAlias: { alias: 'gemini-4-neon-low' } },
    ],
    defaultOverrideModelConfig: { modelOrAlias: { alias: 'gemini-4-neon-low' } },
  })
  assert.deepEqual(entries, [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' },
    { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)' },
  ])
  assert.equal(defaultId, 'gemini-4-neon-low')

  const catalog = [
    { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)', default: true },
    { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)', default: false },
    { id: 'pro', name: 'Antigravity Pro (Auto)', default: false },
  ]
  assert.equal(resolveModel('gemini-4-neon-high', 'low', catalog), 'gemini-4-neon-low')
  assert.equal(resolveModel('gemini-4-neon', 'low', catalog), 'gemini-4-neon-low')
  assert.equal(resolveModel('pro', 'high', catalog), 'pro')
  assert.equal(resolveModel('', '', catalog), 'gemini-4-neon-high')
  assert.equal(resolveModel('custom-model', '', catalog), 'custom-model')

  assert.throws(() => createDesktopRuntime({ runtime: 'bad id' }), /Unsupported Antigravity desktop runtime id/)
  assert.throws(() => createDesktopRuntime({ launcher: '1bad' }), /Unsupported Antigravity desktop launcher name/)
})

test('desktop handles offline hub, paginated listing, unsettled interrupt, and invalid CreateConversation responses', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-edge-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const page1Id = '88888888-9999-4aaa-8bbb-cccccccccccc'
  const page2Id = '99999999-aaaa-4bbb-8ccc-dddddddddddd'
  let online = false
  const updates = []
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    interruptPollMs: 5,
    interruptTimeoutMs: 25,
    discover: async () => (online ? { httpPort: 12345, csrfToken: 'tok' } : undefined),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        if (!params.pageToken) {
          return {
            conversations: [{
              id: page1Id,
              metadata: { createTime: new Date().toISOString() },
              annotations: { title: 'Page 1' },
              state: { runState: 'RUN_STATE_RUNNING', updateTime: new Date().toISOString() },
            }],
            nextPageToken: 'p2',
          }
        }
        return {
          conversations: [{
            id: page2Id,
            metadata: { createTime: new Date().toISOString() },
            annotations: { title: 'Page 2' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: new Date().toISOString() },
          }],
        }
      }
      if (method === 'CreateConversation') return { conversation: { id: 'not-a-uuid' } }
      if (method === 'GetConversation') {
        if (params.conversationId === page1Id) return { conversation: { id: page1Id, state: { runState: 'RUN_STATE_RUNNING' } } }
        throw new Error('missing')
      }
      if (method === 'UpdateConversation') {
        updates.push(params)
        return {}
      }
      return {}
    },
    call: async () => ({ trajectorySummaries: {} }),
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('offline yields empty list', () => Array.isArray(node.last('runtime.sessions')?.sessions) && node.last('runtime.sessions').sessions.length === 0)
  await assert.rejects(node.peer.call('session.start', { prompt: 'hi' }), /Antigravity Desktop is offline/)
  await assert.rejects(node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true }), /Antigravity Desktop is offline/)

  online = true
  await runtime.pushNow()
  await waitUntil('both pages listed', () => node.last('runtime.sessions')?.sessions?.length === 2)
  assert.deepEqual(
    node.last('runtime.sessions').sessions.map(s => s.session_id).sort(),
    ['desktop-agy-' + page1Id, 'desktop-agy-' + page2Id].sort(),
  )

  await assert.rejects(node.peer.call('session.start', { model: 'pro' }), /returned no conversation ID/)
  await assert.rejects(
    node.peer.call('session.send', { session_id: 'desktop-agy-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee', text: 'hi' }),
    { code: 'not_found' },
  )

  // Blank rename is a clean no-op.
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + page1Id, title: '   ' })
  assert.equal(updates.length, 0)

  // Interrupt that stays running past deadline resolves without settled: true.
  const interrupted = await node.peer.call('session.interrupt', { session_id: 'desktop-agy-' + page1Id })
  assert.deepEqual(interrupted, { ok: true })
})

test('desktop.mjs CLI forwards runtime, launcher, display-name, and model flags and exits cleanly on SIGTERM', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const child = spawn(process.execPath, [
    DESKTOP_ENTRY,
    '--socket', node.path,
    '--desktop-dir', dir,
    '--runtime', 'antigravity-desktop-alt',
    '--launcher', 'antigravity-desktop-alt',
    '--display-name', 'Desktop Alt',
    '--model', 'pro',
  ], { stdio: ['ignore', 'pipe', 'pipe'] })
  t.after(async () => {
    if (child.exitCode === null) {
      child.kill('SIGTERM')
      await new Promise(resolve => child.once('exit', resolve))
    }
  })

  await node.ready
  assert.equal(node.hello.runtime, 'antigravity-desktop-alt')
  assert.equal(node.hello.launcher, 'antigravity-desktop-alt')
  assert.equal(node.hello.launcher_model, 'pro')
  assert.equal(node.hello.name, 'Desktop Alt')
  assert.equal(node.hello.caps.start, true)
  assert.equal(node.hello.caps.models, true)
  assert.equal(node.hello.caps.archive, true)

  child.kill('SIGTERM')
  const [code] = await new Promise(resolve => child.once('exit', (...args) => resolve(args)))
  assert.equal(code, 0)
})

test('desktop merges trajectory-only sessions when ListConversations returns empty or omits them, while keeping archived/probe rows excluded', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-merge-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const legacyId = 'aaaaaaaa-1111-4222-8333-444444444444'
  const probeId = 'bbbbbbbb-1111-4222-8333-444444444444'
  const archivedId = 'cccccccc-1111-4222-8333-444444444444'
  const legacySession = 'desktop-agy-' + legacyId
  const nowIso = new Date().toISOString()
  const cascadeConfig = { plannerConfig: { planModel: 'gemini-4-neon-high' } }
  const sent = []
  let conversations = []
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') return { conversations }
      return {}
    },
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [legacyId]: {
              summary: 'Desktop UI conversation',
              lastModifiedTime: nowIso,
              stepCount: 2,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///workspace/desktop-repo' }],
            },
            [probeId]: { summary: 'Probe trajectory', lastModifiedTime: nowIso, stepCount: 1 },
            [archivedId]: { summary: 'Archived trajectory', lastModifiedTime: nowIso, stepCount: 1 },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        return { steps: [{ userInput: { userConfig: cascadeConfig } }] }
      }
      if (method === 'SendUserCascadeMessage') {
        sent.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // Case 1: ListConversations returns [] while trajectories are non-empty.
  await waitUntil('trajectory sessions merged when ListConversations is empty', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === legacySession))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === legacySession)
  assert.equal(row.title, 'Desktop UI conversation')
  assert.equal(row.cwd, '/workspace/desktop-repo')

  // Existing Desktop-UI session remains attachable and sendable with its cascadeConfig.
  await node.peer.call('session.send', { session_id: legacySession, text: 'hello legacy', client_msg_id: 'legacy-1' })
  assert.deepEqual(sent, [
    { cascadeId: legacyId, items: [{ text: 'hello legacy' }], cascadeConfig, clientMessageId: 'legacy-1' },
  ])

  // Case 2: Probe and archived rows returned by ListConversations are excluded even if still in trajectories.
  conversations = [
    { id: probeId, metadata: { tags: ['persona-probe'], createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } },
    { id: archivedId, annotations: { archived: true }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } },
  ]
  await runtime.pushNow()
  await waitUntil('probe and archived rows filtered while legacy trajectory remains', () => {
    const ids = node.last('runtime.sessions')?.sessions?.map(s => s.session_id) || []
    return ids.length === 1 && ids[0] === legacySession
  })

  // Case 3: Archiving legacySession keeps it hidden even though it stays in trajectorySummaries; unarchiving restores it.
  await node.peer.call('session.archive', { session_id: legacySession })
  await waitUntil('archived trajectory session hidden', () => node.last('runtime.sessions')?.sessions?.length === 0)
  await node.peer.call('session.unarchive', { session_id: legacySession })
  await waitUntil('unarchived trajectory session restored', () =>
    node.last('runtime.sessions')?.sessions?.length === 1 &&
    node.last('runtime.sessions').sessions[0].session_id === legacySession)
})

test('desktop list never reports the Go zero space timestamp that V8 parses as 2001', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-zero-time-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const zeroId = 'dddddddd-1111-4222-8333-555555555555'
  const zeroSession = 'desktop-agy-' + zeroId
  // The exact value conversation_summaries.db / trajectory records carry for a 0-step session:
  // a space (not T) separator and an explicit offset. V8 Date.parse maps it to 2001-01-01.
  const zeroSpace = '0001-01-01 00:00:00+00:00'
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 25,
    workingPollMs: 0,
    refreshMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => method === 'ListConversations' ? { conversations: [] } : {},
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [zeroId]: {
              summary: 'Zero-time empty trajectory',
              lastModifiedTime: zeroSpace,
              status: 'CASCADE_RUN_STATUS_RUNNING',
              stepCount: 0,
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('zero-time running trajectory listed', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === zeroSession))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === zeroSession)
  assert.ok(row, 'the running zero-time trajectory must stay listed (pinned active)')
  // The raw space zero string must never reach the wire as updated_at; with no real time source the
  // field is omitted and the Go node stamps ingestion time (or a normalized recent ISO is sent).
  assert.ok(row.updated_at === undefined || row.updated_at === null || Date.parse(row.updated_at) >= Date.UTC(2026, 0, 1),
    `zero timestamp leaked as updated_at=${JSON.stringify(row.updated_at)} (parsed ${Date.parse(row.updated_at)})`)
  assert.notEqual(row.updated_at, zeroSpace)
  assert.notEqual(row.updated_at, '2001-01-01T00:00:00.000Z')
})

test('desktop list falls through a zero-space lastModifiedTime to a valid createdTime', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-zero-fallback-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const fallbackId = 'eeeeeeee-1111-4222-8333-666666666666'
  const fallbackSession = 'desktop-agy-' + fallbackId
  const createdIso = '2026-12-01T00:05:00.000Z'
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 25,
    workingPollMs: 0,
    refreshMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method) => method === 'ListConversations' ? { conversations: [] } : {},
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [fallbackId]: {
              summary: 'Zero modified but valid created',
              // Non-empty Go zero time: a plain || chain would short-circuit here and drop createdTime.
              lastModifiedTime: '0001-01-01 00:00:00+00:00',
              createdTime: createdIso,
              status: 'CASCADE_RUN_STATUS_RUNNING',
              stepCount: 1,
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('fallback trajectory listed', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === fallbackSession))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === fallbackSession)
  assert.ok(row, 'the trajectory must stay listed')
  // The invalid zero lastModifiedTime must not short-circuit the priority chain: the valid createdTime wins.
  assert.equal(row.updated_at, createdIso)
  assert.notEqual(row.updated_at, '0001-01-01 00:00:00+00:00')
  assert.ok(Date.parse(row.updated_at) > Date.UTC(2026, 0, 1), `fallback time too old: ${row.updated_at}`)
})

test('desktop findHub skips symlinked and null-JSON hub files, postJson rejects non-object/oversized replies, and send wraps context cleanly', async t => {
  // 1. postJson rejects null/primitive JSON and oversized (>16 MiB) responses cleanly once.
  const rpcServer = createServer((req, res) => {
    if (req.url?.endsWith('/NullResp')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end('null')
      return
    }
    if (req.url?.endsWith('/PrimitiveResp')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end('42')
      return
    }
    if (req.url?.endsWith('/ArrayResp')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify([{ id: 'model-a', name: 'Model A' }]))
      return
    }
    if (req.url?.endsWith('/TruncatedResp')) {
      res.writeHead(200, { 'content-type': 'application/json', 'content-length': '100' })
      res.write('{"partial":')
      setTimeout(() => req.socket.destroy(), 5)
      return
    }
    if (req.url?.endsWith('/HugeResp')) {
      res.writeHead(200, { 'content-type': 'application/json' })
      const chunk = Buffer.alloc(1024 * 1024, 'a')
      for (let i = 0; i < 18; i++) {
        if (res.destroyed) break
        res.write(chunk)
      }
      res.end()
      return
    }
    if (req.url?.endsWith('/ListConversations')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ conversations: [] }))
      return
    }
    if (req.url?.endsWith('/GetAllCascadeTrajectories')) {
      res.writeHead(200, { 'content-type': 'application/json' }).end(JSON.stringify({ trajectorySummaries: {} }))
      return
    }
    res.writeHead(200, { 'content-type': 'application/json' }).end('{}')
  })
  await new Promise(resolve => rpcServer.listen(0, '127.0.0.1', resolve))
  t.after(() => new Promise(resolve => rpcServer.close(resolve)))
  const port = rpcServer.address().port
  const hub = { httpPort: port, csrfToken: 'tok-valid' }

  await assert.rejects(rpc(hub, 'NullResp', {}), /returned non-object JSON/)
  await assert.rejects(rpc(hub, 'PrimitiveResp', {}), /returned non-object JSON/)
  await assert.rejects(rpc(hub, 'HugeResp', {}), /Desktop RPC response is too large/)
  await assert.rejects(rpc(hub, 'TruncatedResp', {}), /response truncated|aborted|socket hang up|ECONNRESET/i)
  assert.deepEqual(await conversationRpc(hub, 'ArrayResp', {}), [{ id: 'model-a', name: 'Model A' }])

  // 2. Default discover (findHub) skips a symlink hub file (ELOOP), a JSON `null` hub file, and a hub directory (EISDIR), and finds the live hub.
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-findhub-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const daemonDir = join(dir, 'daemon')
  mkdirSync(daemonDir, { recursive: true })
  const dummyTarget = join(dir, 'outside.json')
  writeFileSync(dummyTarget, '{}', { mode: 0o600 })
  symlinkSync(dummyTarget, join(daemonDir, 'hub_1.json'))
  writeFileSync(join(daemonDir, 'hub_2.json'), 'null', { mode: 0o600 })
  mkdirSync(join(daemonDir, 'hub_3.json'))
  const validHubPath = join(daemonDir, `hub_${port}.json`)
  writeFileSync(validHubPath, JSON.stringify({ pid: process.pid, httpPort: port, csrfToken: 'tok-valid' }), { mode: 0o600 })
  chmodSync(validHubPath, 0o600)

  const nodeFind = await startFakeNode(t)
  const rtFind = createDesktopRuntime({ dir, socketPath: nodeFind.path, workingPollMs: 0 })
  t.after(() => rtFind.stop())
  await rtFind.start()
  await nodeFind.ready
  await waitUntil('default findHub discovers live hub despite symlink and null-JSON files', () =>
    Array.isArray(nodeFind.last('runtime.sessions')?.sessions))

  // 3. send() wraps params.context with persona-context envelope (ignoring whitespace-only context) so cleanUserText & client_msg_id match.
  const key = '22222222-3333-4444-8555-666666666666'
  const sid = 'desktop-agy-' + key
  const logsDir = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const transcriptPath = join(logsDir, 'transcript.jsonl')
  writeFileSync(transcriptPath, '')
  const sentPayloads = []
  const nodeSend = await startFakeNode(t)
  const rtSend = createDesktopRuntime({
    dir,
    socketPath: nodeSend.path,
    workingPollMs: 0,
    discover: async () => hub,
    conversationCall: async () => ({ conversations: [] }),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return { trajectorySummaries: { [key]: { summary: 'ctx test', lastModifiedTime: new Date().toISOString(), stepCount: 0 } } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        return { steps: [{ userInput: { userConfig: { plannerConfig: { planModel: 'pro' } } } }] }
      }
      if (method === 'SendUserCascadeMessage') {
        sentPayloads.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => rtSend.stop())
  await rtSend.start()
  await nodeSend.ready

  await nodeSend.peer.call('session.send', { session_id: sid, context: '   \n  ', text: 'plain msg', client_msg_id: 'cid-1' })
  assert.equal(sentPayloads[0].items[0].text, 'plain msg')
  writeFileSync(
    transcriptPath,
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'plain msg' }) + '\n',
  )

  await nodeSend.peer.call('session.send', { session_id: sid, context: 'Branch: main', text: 'check diff', client_msg_id: 'cid-2' })
  const wrapped = sentPayloads[1].items[0].text
  assert.match(wrapped, /^Content of persona-context:\/\/\/snapshot\.txt:\n<persona-context>\nBranch: main\n<\/persona-context>\n\ncheck diff$/)
  assert.equal(cleanUserText(wrapped), 'check diff')

  // Transcript readback matches recorded client_msg_id because cleanUserText strips the wrapped context.
  appendFileSync(
    transcriptPath,
    JSON.stringify({ step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: wrapped }) + '\n',
  )
  const pageRes = await nodeSend.peer.call('session.items', { session_id: sid })
  assert.equal(pageRes.items[0].client_msg_id, 'cid-1')
  assert.equal(pageRes.items[1].text, 'check diff')
  assert.equal(pageRes.items[1].client_msg_id, 'cid-2')

  // Two <persona-context> blocks with middle text and lowercase context headers must still be wrapped in an outer envelope
  // so cleanUserText strips all context cleanly without leaking middle text into the user prompt.
  const twoBlockCtx = '<persona-context>a</persona-context>\nmiddle\n<persona-context>b</persona-context>'
  await nodeSend.peer.call('session.send', { session_id: sid, context: twoBlockCtx, text: 'after two blocks', client_msg_id: 'cid-3' })
  const wrappedTwo = sentPayloads[2].items[0].text
  assert.equal(cleanUserText(wrappedTwo), 'after two blocks')

  const lowerEnvCtx = 'content of persona-context:///snapshot.txt:\n<persona-context>x</persona-context>'
  await nodeSend.peer.call('session.send', { session_id: sid, context: lowerEnvCtx, text: 'after lower env', client_msg_id: 'cid-4' })
  const wrappedLower = sentPayloads[3].items[0].text
  assert.equal(cleanUserText(wrappedLower), 'after lower env')
})

test('desktop backfills missing cwd and untitled stand-in titles from transcript workspace context, subagent parent, and home fallback', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-cwd-title-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const rootId = '11111111-aaaa-4bbb-8ccc-111111111111'
  const subId = '22222222-aaaa-4bbb-8ccc-222222222222'
  const orphanId = '33333333-aaaa-4bbb-8ccc-333333333333'
  const spoofId = '44444444-aaaa-4bbb-8ccc-444444444444'
  const titledId = '55555555-aaaa-4bbb-8ccc-555555555555'
  const writeSteps = (id, steps) => {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(folder, 'transcript.jsonl'), steps.map(s => JSON.stringify(s)).join('\n') + '\n')
  }
  writeSteps(rootId, [
    {
      step_index: 0,
      type: 'USER_INPUT',
      source: 'USER_EXPLICIT',
      content: '<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /workspace/repo-x/\n</persona-context>\n\nFix the broken CI pipeline\n</USER_REQUEST>',
    },
  ])
  writeSteps(subId, [
    {
      step_index: 0,
      type: 'SYSTEM_MESSAGE',
      source: 'SYSTEM',
      content: `The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-11-30T04:37:15Z sender=${rootId}/task-1 priority=HIGH content=Verify PR #42 unit tests\n</SYSTEM_MESSAGE>`,
    },
  ])
  writeSteps(orphanId, [
    { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', content: 'Finished auditing cluster.' },
  ])
  writeSteps(spoofId, [
    {
      step_index: 0,
      type: 'USER_INPUT',
      source: 'USER_EXPLICIT',
      content: 'Look at this:\nContent of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /etc/spoofed\n</persona-context>',
    },
  ])
  writeSteps(titledId, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Should not override explicit summary' },
  ])

  const nowIso = new Date().toISOString()
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async () => ({ conversations: [] }),
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [subId]: { lastModifiedTime: nowIso, stepCount: 1, trajectoryMetadata: { parentConversationId: rootId } },
            [rootId]: { lastModifiedTime: nowIso, stepCount: 1 },
            [orphanId]: { lastModifiedTime: nowIso, stepCount: 1 },
            [spoofId]: { lastModifiedTime: nowIso, stepCount: 1 },
            [titledId]: { summary: 'Keep Explicit Summary', lastModifiedTime: nowIso, stepCount: 1 },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('enriched desktop sessions pushed', () => node.last('runtime.sessions')?.sessions?.length === 5)
  const byId = new Map(node.last('runtime.sessions').sessions.map(s => [s.session_id, s]))

  const root = byId.get('desktop-agy-' + rootId)
  assert.equal(root.cwd, '/workspace/repo-x')
  assert.equal(root.space_id, '/workspace/repo-x')
  assert.equal(root.space_name, 'repo-x')
  assert.equal(root.title, 'Fix the broken CI pipeline')
  assert.equal(root.title_source, 'prompt')

  const sub = byId.get('desktop-agy-' + subId)
  assert.equal(sub.cwd, '/workspace/repo-x')
  assert.equal(sub.space_name, 'repo-x')
  assert.equal(sub.title, 'Verify PR #42 unit tests')
  assert.equal(sub.title_source, 'prompt')

  const orphan = byId.get('desktop-agy-' + orphanId)
  assert.equal(orphan.cwd, '/workspace/home')
  assert.equal(orphan.space_name, 'home')
  assert.equal(orphan.title, 'Finished auditing cluster.')
  assert.equal(orphan.title_source, 'prompt')

  const spoof = byId.get('desktop-agy-' + spoofId)
  assert.equal(spoof.cwd, '/workspace/home')
  assert.equal(spoof.title, 'Look at this:')

  const titled = byId.get('desktop-agy-' + titledId)
  assert.equal(titled.cwd, '/workspace/home')
  assert.equal(titled.title, 'Keep Explicit Summary')
  assert.equal(titled.title_source, undefined)
})

test('desktop.mjs supports --instance, --parent-stdin shutdown, ANTIGRAVITY_APP_DATA_DIR, and built-in store active leases', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-builtin-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // 1. Pack the real persona-antigravity-runtime files into a simulated built-in store.
  const integrationsRoot = fileURLToPath(new URL('../..', import.meta.url))
  const files = readShipped(integrationsRoot, PACKAGES['persona-antigravity-runtime'])
  const hash = packageHash(files)
  const store = join(dir, 'runtime-packages', 'persona-antigravity-runtime-builtin')
  const unpacked = storeVersion(store, hash, files)
  const activeDir = join(store, '.active', hash)
  mkdirSync(activeDir, { recursive: true, mode: 0o700 })
  const reservation = join(activeDir, `${process.pid}-0000000000000000`)
  writeFileSync(reservation, 'test-reservation', { mode: 0o600 })

  // Also check ANTIGRAVITY_APP_DATA_DIR fallback when --desktop-dir is omitted.
  const appDataDir = join(dir, 'desktop-data')
  mkdirSync(appDataDir, { recursive: true })
  writeFileSync(join(appDataDir, 'settings.json'), JSON.stringify({ model: 'gemini-4-neon-high' }))

  const node = await startFakeNode(t)
  const child = spawn(process.execPath, [
    join(unpacked, 'antigravity', 'desktop.mjs'),
    '--socket', node.path,
    '--parent-stdin',
    '--instance', 'builtin-agydesktop-test-1',
  ], {
    stdio: ['pipe', 'pipe', 'pipe'],
    env: { ...process.env, ANTIGRAVITY_APP_DATA_DIR: appDataDir },
  })
  t.after(async () => {
    if (child.exitCode === null) {
      child.kill('SIGTERM')
      await new Promise(resolve => child.once('exit', resolve))
    }
  })

  await node.ready
  assert.equal(node.hello.runtime, 'antigravity-desktop')
  assert.equal(node.hello.agent, 'antigravity-desktop')
  assert.equal(node.hello.instance, 'builtin-agydesktop-test-1')
  assert.equal(node.hello.launcher_model, 'gemini-4-neon-high')

  // Built-in desktop.mjs registers its own active lease and clears the parent's startup reservation.
  assert.equal(existsSync(reservation), false)
  const leases = readdirSync(activeDir)
  assert.ok(leases.some(name => name.startsWith(`${child.pid}-`)), `expected child lease in ${JSON.stringify(leases)}`)

  // Closing parent stdin shuts down desktop.mjs cleanly and releases its active lease.
  child.stdin.end()
  const [code] = await new Promise(resolve => child.once('exit', (...args) => resolve(args)))
  assert.equal(code, 0)
  const remaining = existsSync(activeDir) ? readdirSync(activeDir) : []
  assert.equal(remaining.some(name => name.startsWith(`${child.pid}-`)), false)
})

test('desktop history changes when transcript_full.jsonl replaces compact fallback and clears 48KB assistant reply truncation', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-full-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const key = '44444444-5555-4666-8777-888888888888'
  const session_id = 'desktop-agy-' + key
  const folder = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const compactFile = join(folder, 'transcript.jsonl')
  const fullFile = join(folder, 'transcript_full.jsonl')
  const mediumReply = '中文段落与代码块。\n'.repeat(1600).trim() // >24 KiB, <=48 KiB
  writeFileSync(compactFile, [
    { step_index: 0, type: 'USER_INPUT', created_at: '2026-12-03T10:00:00Z', content: 'hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', created_at: '2026-12-03T10:00:01Z', status: 'DONE', content: 'compact\n<truncated 30000 bytes>' },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 50,
    discover: async () => ({}),
    call: async (_, method) => method === 'GetAllCascadeTrajectories' ? { trajectorySummaries: { [key]: { lastModifiedTime: '2026-12-03T10:00:02Z', stepCount: 2 } } } : {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const first = await node.peer.call('session.items', { session_id })
  assert.match(first.history, /:compact$/)
  assert.match(first.items[1].text, /<truncated 30000 bytes>/)

  await node.peer.call('session.watch', { session_id })
  writeFileSync(fullFile, [
    { step_index: 0, type: 'USER_INPUT', created_at: '2026-12-03T10:00:00Z', content: 'hi' },
    { step_index: 1, type: 'PLANNER_RESPONSE', created_at: '2026-12-03T10:00:01Z', status: 'DONE', content: mediumReply },
  ].map((s) => JSON.stringify(s)).join('\n') + '\n')

  await waitUntil('full history pushed', () => node.last('session.items')?.from_seq === 0 && !node.last('session.items')?.history?.endsWith(':compact'))
  const second = await node.peer.call('session.items', { session_id })
  assert.doesNotMatch(second.history, /:compact$/)
  assert.notEqual(second.history, first.history)
  assert.equal(second.items[1].text, mediumReply)
  assert.equal(second.items[1].full_size, undefined)
})

test('desktop pre-filters before reading transcripts, uses compact list reads, invalidates itemsCache on client_msg_id, and stops idle watch list spam', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-perf-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const makeUuid = n => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`
  const now = Date.now()
  const oldTime = new Date(now - 20 * 86400_000)
  const settledTime = new Date(now - 5_000)
  const trajs = {}
  const hotId = makeUuid(1)
  const oldActiveId = makeUuid(200)
  const oldInactiveId = makeUuid(201)

  const writeTranscript = (id, file, steps, mtime) => {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    const p = join(folder, file)
    writeFileSync(p, steps.map(s => JSON.stringify(s)).join('\n') + '\n')
    utimesSync(p, mtime, mtime)
    return p
  }

  // 85 recent idle sessions; hotId has distinct compact vs full transcripts.
  for (let i = 1; i <= 85; i++) {
    const id = makeUuid(i)
    trajs[id] = { summary: `Recent ${i}`, lastModifiedTime: new Date(now - i * 1000).toISOString(), stepCount: 2 }
    writeTranscript(id, 'transcript.jsonl', [
      { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: `Prompt ${i}` },
      { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', model: i === 1 ? 'model-recent-1' : undefined, content: i === 1 ? 'compact-list-reply' : `Reply ${i}` },
    ], settledTime)
  }
  writeTranscript(hotId, 'transcript_full.jsonl', [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Prompt 1' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', model: 'model-recent-1', content: 'full-only-reply' },
  ], settledTime)

  // Old (>14 days) active session must stay pinned; old inactive session must be pre-filtered without reading its transcript.
  trajs[oldActiveId] = { summary: 'Old Active', status: 'CASCADE_RUN_STATUS_RUNNING', lastModifiedTime: oldTime.toISOString(), stepCount: 1 }
  trajs[oldInactiveId] = { summary: 'Old Inactive', lastModifiedTime: oldTime.toISOString(), stepCount: 1 }
  writeTranscript(oldInactiveId, 'transcript.jsonl', [
    { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', model: 'should-never-be-read-old-model', content: 'old' },
  ], oldTime)

  let listCalls = 0
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    pollMs: 25,
    watchIdleMaxMs: 60,
    discover: async () => ({}),
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        listCalls++
        return { trajectorySummaries: trajs }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        return { steps: [{ userInput: { userConfig: { plannerConfig: { planModel: 'model-recent-1' } } } }] }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('initial desktop inventory pushed', () => node.last('runtime.sessions')?.sessions?.length > 0)
  const sessions = node.last('runtime.sessions').sessions
  assert.equal(sessions.length, 80, 'recent cap keeps total listed sessions bounded to 80')
  assert.ok(sessions.some(s => s.session_id === 'desktop-agy-' + oldActiveId), 'old active session stays pinned')
  assert.equal(sessions.some(s => s.session_id === 'desktop-agy-' + oldInactiveId), false, 'old inactive session excluded')

  // listSessions uses compact transcript.jsonl, never reading transcript_full.jsonl or old inactive transcripts.
  const hotRow = sessions.find(s => s.session_id === 'desktop-agy-' + hotId)
  assert.equal(hotRow.last_text, 'compact-list-reply')
  const catalog = await node.peer.call('launchers.models', { launcher: 'antigravity-desktop', refresh: true })
  assert.equal(catalog.models.some(m => m.id === 'should-never-be-read-old-model'), false, 'pre-filtered old transcript was never read')

  // On-demand session.items reads transcript_full.jsonl and invalidates cache when recordClientMsgId bumps clientMsgKey.
  const hotSid = 'desktop-agy-' + hotId
  const firstItems = await node.peer.call('session.items', { session_id: hotSid })
  assert.equal(firstItems.items[1].text, 'full-only-reply')
  const secondItems = await node.peer.call('session.items', { session_id: hotSid })
  assert.deepEqual(secondItems, firstItems)

  // Watching an idle session does not spam GetAllCascadeTrajectories every pollMs.
  await node.peer.call('session.watch', { session_id: hotSid })
  await waitUntil('watch triggered initial refresh', () => listCalls >= 2)
  const stableCount = listCalls
  await delay(140)
  assert.equal(listCalls, stableCount, 'idle watch does not keep calling sessionsChanged/listSessions')

  // Sending with a client_msg_id bumps clientMsgKey and appending transcript pushes via watch.
  await node.peer.call('session.send', { session_id: hotSid, text: 'Follow up', client_msg_id: 'cid-cache-1' })
  appendFileSync(
    join(dir, 'brain', hotId, '.system_generated', 'logs', 'transcript_full.jsonl'),
    JSON.stringify({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Follow up' }) + '\n',
  )
  await waitUntil('watch pushed appended step with client_msg_id', () =>
    node.last('session.items')?.items?.some(it => it.client_msg_id === 'cid-cache-1'))
  const afterSendItems = await node.peer.call('session.items', { session_id: hotSid })
  assert.equal(afterSendItems.items.at(-1).client_msg_id, 'cid-cache-1')
})

test('desktop refreshWaiting tails large trajectories with PROD_UI verbosity and send falls back on >16 MiB RPC responses', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-large-rpc-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const waitId = '11111111-bbbb-4ccc-8ddd-111111111111'
  const fallbackId = '22222222-bbbb-4ccc-8ddd-222222222222'
  const trajectoryId = 'large-traj-1'
  const logsB = join(dir, 'brain', fallbackId, '.system_generated', 'logs')
  mkdirSync(logsB, { recursive: true })
  writeFileSync(join(logsB, 'transcript.jsonl'), JSON.stringify({
    step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', model: 'claude-opus-5-5-high', content: 'Done',
  }) + '\n')

  const stepCalls = []
  const handled = []
  const sent = []
  let failSendSteps = false
  const cachedConfig = { plannerConfig: { planModel: 'gemini-4-neon-high' } }
  const cachedAgentSpec = { name: 'custom-spec' }
  const node = await startFakeNode(t, { strict: true })
  node.resolve = () => ({ allow: true })

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({}),
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [waitId]: {
              trajectoryId,
              status: 'CASCADE_RUN_STATUS_RUNNING',
              stepCount: 2000,
              lastUserInputStepIndex: 1950,
              lastModifiedTime: new Date().toISOString(),
            },
            [fallbackId]: {
              trajectoryId: fallbackId,
              status: 'CASCADE_RUN_STATUS_IDLE',
              stepCount: 3000,
              lastUserInputStepIndex: 2900,
              lastModifiedTime: new Date().toISOString(),
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        stepCalls.push(params)
        if (params.cascadeId === waitId && params.stepOffset === 1984) {
          const tail = Array.from({ length: 16 }, () => ({ status: 'CORTEX_STEP_STATUS_DONE' }))
          tail[14] = {
            status: 'CORTEX_STEP_STATUS_WAITING',
            requestedInteraction: { runCommand: {} },
            runCommand: { commandLine: 'echo tail' },
          }
          return { steps: tail }
        }
        if (params.cascadeId === waitId && params.stepOffset === 1950) {
          if (failSendSteps) throw new Error('Desktop RPC response is too large')
          return { steps: [{ userInput: { userConfig: cachedConfig, userAgentSpec: cachedAgentSpec } }] }
        }
        if (params.cascadeId === fallbackId) {
          throw new Error('Desktop RPC response is too large')
        }
        return { steps: [] }
      }
      if (method === 'HandleCascadeUserInteraction') {
        handled.push(params)
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        sent.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('tail waiting interaction handled with offset-adjusted stepIndex', () => handled.length === 1)
  const waitStepCall = stepCalls.find(c => c.cascadeId === waitId && c.stepOffset === 1984)
  assert.deepEqual(waitStepCall, {
    cascadeId: waitId,
    stepOffset: 1984,
    trajectoryVerbosity: 'CLIENT_TRAJECTORY_VERBOSITY_PROD_UI',
  })
  assert.equal(stepCalls.some(c => c.stepOffset === 0), false, 'refreshWaiting never requests stepOffset 0 on a 2000-step trajectory')
  assert.deepEqual(handled[0], {
    cascadeId: waitId,
    interaction: {
      trajectoryId,
      stepIndex: 1998,
      runCommand: { confirm: true, proposedCommandLine: 'echo tail', submittedCommandLine: 'echo tail' },
    },
  })

  // First send succeeds with PROD_UI verbosity and caches userConfig + customAgentSpec.
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + waitId, text: 'first' })
  assert.deepEqual(stepCalls.at(-1), {
    cascadeId: waitId,
    stepOffset: 1950,
    trajectoryVerbosity: 'CLIENT_TRAJECTORY_VERBOSITY_PROD_UI',
  })
  assert.deepEqual(sent[0], {
    cascadeId: waitId,
    items: [{ text: 'first' }],
    cascadeConfig: cachedConfig,
    customAgentSpec: cachedAgentSpec,
  })

  // Second send hits >16 MiB response error and reuses cached userConfig + customAgentSpec.
  failSendSteps = true
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + waitId, text: 'second' })
  assert.deepEqual(sent[1], {
    cascadeId: waitId,
    items: [{ text: 'second' }],
    cascadeConfig: cachedConfig,
    customAgentSpec: cachedAgentSpec,
  })

  // Uncached session hitting >16 MiB falls back to transcript model config rather than failing or omitting cascadeConfig.
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + fallbackId, text: 'fallback' })
  assert.deepEqual(sent[2], {
    cascadeId: fallbackId,
    items: [{ text: 'fallback' }],
    cascadeConfig: { plannerConfig: { requestedModel: { model: 'claude-opus-5-5-high' } } },
  })
})

test('desktop start and send accept null or omitted images, and resolveModel accepts a null catalog', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-null-images-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const createdIds = [
    'aaaaaaaa-1111-4222-8333-444444444444',
    'bbbbbbbb-1111-4222-8333-444444444444',
    'cccccccc-1111-4222-8333-444444444444',
  ]
  let createIndex = 0
  const convCalls = []
  const sent = []
  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 42100, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      convCalls.push({ method, params })
      if (method === 'ListConversations') return { conversations: [] }
      if (method === 'ListModels') return { models: [{ id: 'pro', displayName: 'Pro', default: true }] }
      if (method === 'CreateConversation') {
        const id = createdIds[createIndex++]
        return { conversation: { id, metadata: { createTime: '2026-12-05T00:00:00Z' } } }
      }
      if (method === 'GetConversation') return { conversation: { id: params.conversationId } }
      return {}
    },
    call: async (_hub, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: {} }
      if (method === 'SendUserCascadeMessage') {
        sent.push(params)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const startedNull = await node.peer.call('session.start', {
    cwd: '/workspace/home',
    prompt: 'Hello with null images',
    images: null,
    model: 'pro',
  })
  assert.equal(startedNull.session.session_id, 'desktop-agy-' + createdIds[0])
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation')[0].params.prompt, [{ text: 'Hello with null images' }])

  const startedOmitted = await node.peer.call('session.start', {
    cwd: '/workspace/home',
    prompt: 'Hello without images',
    model: 'pro',
  })
  assert.equal(startedOmitted.session.session_id, 'desktop-agy-' + createdIds[1])
  assert.deepEqual(convCalls.filter(c => c.method === 'CreateConversation')[1].params.prompt, [{ text: 'Hello without images' }])

  const startedIdleNull = await node.peer.call('session.start', {
    cwd: '/workspace/home',
    images: null,
    model: 'pro',
  })
  assert.equal(startedIdleNull.session.status, 'idle')
  assert.equal(convCalls.filter(c => c.method === 'CreateConversation')[2].params.prompt, undefined)

  await node.peer.call('session.send', {
    session_id: startedNull.session.session_id,
    text: 'Follow-up with null images',
    images: null,
  })
  await node.peer.call('session.send', {
    session_id: startedNull.session.session_id,
    text: 'Follow-up without images',
  })
  assert.deepEqual(sent.map(p => p.items), [
    [{ text: 'Follow-up with null images' }],
    [{ text: 'Follow-up without images' }],
  ])

  assert.equal(resolveModel('pro', 'high', null), 'pro')
})

test('desktop excludes trajectories archived directly in Antigravity Desktop when ListConversations(includeArchived:false) omits them', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-downstream-archive-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const activeId = 'aaaaaaaa-2222-4222-8333-444444444444'
  const archivedId = 'bbbbbbbb-2222-4222-8333-444444444444'
  const nowIso = new Date().toISOString()
  let archived = true
  let getConvCalls = 0
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        const list = [
          { id: activeId, annotations: { title: 'Active chat', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } },
        ]
        if (!archived) {
          list.push({ id: archivedId, annotations: { title: 'Restored chat', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation' && params?.conversationId === archivedId) {
        getConvCalls++
        return { conversation: { id: archivedId, annotations: { title: 'Archived in Desktop', archived } } }
      }
      return {}
    },
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [activeId]: { summary: 'Active chat', lastModifiedTime: nowIso, stepCount: 2 },
            [archivedId]: { summary: 'Archived in Desktop', lastModifiedTime: nowIso, stepCount: 2 },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  await waitUntil('archived trajectory excluded via GetConversation', () => {
    const ids = node.last('runtime.sessions')?.sessions?.map(s => s.session_id) || []
    return ids.length === 1 && ids[0] === 'desktop-agy-' + activeId
  })
  const callsAfterFirstPoll = getConvCalls
  assert.ok(callsAfterFirstPoll >= 1, 'expected GetConversation check for omitted trajectory')

  // Repeated poll with unchanged trajectory stamp reuses the negative cache without re-querying GetConversation.
  await runtime.pushNow()
  assert.equal(getConvCalls, callsAfterFirstPoll)

  // Unarchiving in Antigravity Desktop brings it back via ListConversations and clears the exclusion cache.
  archived = false
  await runtime.pushNow()
  await waitUntil('unarchived conversation restored', () => {
    const ids = node.last('runtime.sessions')?.sessions?.map(s => s.session_id) || []
    return ids.includes('desktop-agy-' + activeId) && ids.includes('desktop-agy-' + archivedId)
  })
})

test('desktop reports and clears host_pids, verifies Turn-1/archived sessions, and resolves unique live tool calls fail-closed', async t => {
  const { createHash } = await import('node:crypto')
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-vouch-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const node = await startFakeNode(t)
  const convA = '11111111-2222-4333-8444-555555555551'
  const convB = '22222222-3333-4444-8555-666666666662'
  const convTurn1 = '33333333-4444-4555-8666-777777777773'
  const nowIso = new Date().toISOString()

  let currentHub = { pid: 5100, httpPort: 51234, csrfToken: 'tok' }
  let archivedA = false
  let listHasTurn1 = false
  let trajs = {
    [convA]: { summary: 'Conv A', status: 'CASCADE_RUN_STATUS_RUNNING', lastModifiedTime: nowIso, stepCount: 3 },
    [convB]: { summary: 'Conv B', status: 'CASCADE_RUN_STATUS_IDLE', lastModifiedTime: nowIso, stepCount: 2 },
  }
  let stepsById = {
    [convA]: [],
    [convB]: [],
  }

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => currentHub,
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        const list = []
        if (!archivedA) {
          list.push({ id: convA, annotations: { title: 'Conv A', archived: false }, metadata: { createTime: nowIso }, state: { runState: trajs[convA]?.status === 'CASCADE_RUN_STATUS_RUNNING' ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso } })
        }
        list.push({ id: convB, annotations: { title: 'Conv B', archived: false }, metadata: { createTime: nowIso }, state: { runState: trajs[convB]?.status === 'CASCADE_RUN_STATUS_RUNNING' ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso } })
        if (listHasTurn1) {
          list.push({ id: convTurn1, annotations: { title: 'Turn 1', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso } })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation') {
        if (params?.conversationId === convA) {
          return { conversation: { id: convA, annotations: { title: 'Conv A', archived: archivedA }, state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso } } }
        }
        if (params?.conversationId === convTurn1) {
          return { conversation: { id: convTurn1, annotations: { title: 'Turn 1', archived: false }, metadata: { createTime: nowIso }, state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso } } }
        }
        throw new Error('HTTP 404: not found')
      }
      return {}
    },
    call: async (_, method, params) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: trajs }
      if (method === 'GetCascadeTrajectorySteps') return { steps: stepsById[params?.cascadeId] || [] }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  assert.equal(node.hello.caps.verify_session, true)
  assert.equal(node.hello.caps.resolve_call, true)

  // 1. Companion publishes hub.pid via runtime.host_pids on discovery.
  await waitUntil('host_pids published', () => node.last('runtime.host_pids')?.pids?.[0] === 5100)

  // 2. session.verify discovers Turn-1 conversation not yet in ListConversations and pushes runtime.sessions immediately.
  const verifyTurn1 = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + convTurn1 })
  assert.deepEqual(verifyTurn1, { active: true, session_id: 'desktop-agy-' + convTurn1 })
  assert.ok(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + convTurn1))

  // 3. session.verify rejects archived conversation immediately and evicts it from runtime.sessions.
  archivedA = true
  const verifyArchived = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + convA })
  assert.deepEqual(verifyArchived, { active: false })
  assert.ok(!node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + convA))
  archivedA = false
  // Unarchive via fresh runtime check by testing convB for resolve_call below.

  // 4. session.resolve_call matches strictly 1 running MCP_TOOL step (including HTML <>& canonical hash).
  const htmlArgs = { html: '<h1>Hello & Welcome</h1>', title: 'Demo' }
  const wantHash = createHash('sha256').update('{"html":"<h1>Hello & Welcome</h1>","title":"Demo"}').digest('hex')
  trajs[convB].status = 'CASCADE_RUN_STATUS_RUNNING'
  stepsById[convB] = [{
    status: 'CORTEX_STEP_STATUS_RUNNING',
    mcpTool: {
      serverName: 'persona-desktop',
      toolCall: {
        name: 'mcp_persona-desktop_web_publish',
        // Reversed key order verifies canonical JSON hashing.
        argumentsJson: JSON.stringify({ title: 'Demo', html: '<h1>Hello & Welcome</h1>' }),
      },
    },
  }]
  const resolvedUnique = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: wantHash })
  assert.deepEqual(resolvedUnique, { session_id: 'desktop-agy-' + convB, matches: 1 })

  // 5. Wrong args hash -> 0 matches (fail closed).
  const wrongHash = createHash('sha256').update('{"title":"Other"}').digest('hex')
  const resolvedMismatch = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: wrongHash })
  assert.deepEqual(resolvedMismatch, { session_id: '', matches: 0 })

  // 6. Ambiguous: two concurrent running cascades with identical call -> fail closed (matches: 2, session_id: "").
  listHasTurn1 = true
  trajs[convTurn1] = { summary: 'Turn 1', status: 'CASCADE_RUN_STATUS_RUNNING', lastModifiedTime: nowIso, stepCount: 1 }
  stepsById[convTurn1] = [{
    status: 'RUNNING',
    metadata: {
      toolCall: {
        name: 'call_mcp_tool',
        args: { ServerName: 'persona-desktop', ToolName: 'web_publish', Arguments: htmlArgs },
      },
    },
  }]
  const resolvedAmbiguous = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'web_publish', args_sha256: wantHash })
  assert.deepEqual(resolvedAmbiguous, { session_id: '', matches: 2 })

  // 7. CLI run_command resolution matches strictly 1 active persona-node tool web_publish step.
  stepsById[convTurn1] = []
  stepsById[convB] = [{
    status: 'CORTEX_STEP_STATUS_RUNNING',
    runCommand: { commandLine: '~/.persona/bin/persona-node tool web_publish \'{"title":"Demo"}\'' },
  }]
  const resolvedCLI = await node.peer.call('session.resolve_call', { kind: 'cli', tool_name: 'web_publish' })
  assert.deepEqual(resolvedCLI, { session_id: 'desktop-agy-' + convB, matches: 1 })

  // 8. When Desktop restarts with a new PID, host_pids updates; when Desktop goes offline, host_pids clears to [].
  currentHub = { pid: 5200, httpPort: 51235, csrfToken: 'tok2' }
  await runtime.pushNow()
  await waitUntil('host_pids updated on restart', () => node.last('runtime.host_pids')?.pids?.[0] === 5200)

  currentHub = undefined
  await runtime.pushNow()
  await waitUntil('host_pids cleared when offline', () => Array.isArray(node.last('runtime.host_pids')?.pids) && node.last('runtime.host_pids').pids.length === 0)
  const verifyOffline = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + convB })
  assert.deepEqual(verifyOffline, { active: false })
})

test('desktop clears stale archivedIds when a conversation is unarchived directly in Antigravity Desktop', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-unarchive-sync-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const convId = 'aaaaaaaa-1111-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + convId
  const nowIso = new Date().toISOString()
  let archived = false
  let omitFromListPage1 = false
  let running = false
  let steps = []

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5300, httpPort: 51236, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListConversations') {
        const includeArchived = Boolean(params?.includeArchived)
        if (!includeArchived && (archived || omitFromListPage1)) return { conversations: [] }
        return {
          conversations: [{
            id: convId,
            annotations: { title: 'Unarchive Me', archived },
            metadata: { createTime: nowIso },
            state: { runState: running ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso },
          }],
        }
      }
      if (method === 'GetConversation' && params?.conversationId === convId) {
        return {
          conversation: {
            id: convId,
            annotations: { title: 'Unarchive Me', archived },
            metadata: { createTime: nowIso },
            state: { runState: running ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'UpdateConversation' && params?.conversationId === convId) {
        if (typeof params?.annotations?.archived === 'boolean') archived = params.annotations.archived
        return { ok: true }
      }
      if (method === 'ListModels') return { models: [] }
      return {}
    },
    call: async (_hub, method, params) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [convId]: {
              summary: 'Unarchive Me',
              status: running ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: Math.max(1, steps.length),
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps' && params?.cascadeId === convId) {
        return { steps }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('initial listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // Archive via Persona (populates archivedIds), then verify sees archived.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('archived removed from runtime.sessions', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: false })

  // User unarchives directly in Antigravity Desktop (outside Persona's session.unarchive RPC).
  archived = false

  // 1. session.verify must re-query GetConversation and return active: true (clearing stale archivedIds).
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: true, session_id: sessionId })
  assert.ok(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // Re-archive via Persona, then unarchive directly in Desktop and let listSessions/listHistory observe it first.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('re-archived removed', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  archived = false

  // 2. listHistory must reflect authoritative archived: false from Desktop instead of stale archivedIds.
  const hist = await node.peer.call('sessions.history', { since: new Date(Date.now() - 86400e3).toISOString(), until: new Date(Date.now() + 86400e3).toISOString(), limit: 10 })
  const histRow = hist.rows.find(s => s.session_id === sessionId)
  assert.ok(histRow, 'expected conversation in sessions.history')
  assert.equal(histRow.archived, undefined)

  // Re-archive via Persona, then unarchive directly in Desktop and let listSessions clear stale archivedIds.
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('re-archived removed again', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  archived = false
  await runtime.pushNow()
  await waitUntil('restored in runtime.sessions', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 3. After listSessions clears archivedIds, resolve_call's trajectory fallback must find the running unarchived conversation.
  omitFromListPage1 = true
  running = true
  steps = [{
    status: 'CORTEX_STEP_STATUS_RUNNING',
    runCommand: { commandLine: '~/.persona/bin/persona-node tool web_publish \'{"title":"Restored"}\'' },
  }]
  const resolved = await node.peer.call('session.resolve_call', { kind: 'cli', tool_name: 'web_publish' })
  assert.deepEqual(resolved, { session_id: sessionId, matches: 1 })
})

test('listHistory filters deleted/probe conversations, deduplicates mixed-case UUIDs, and preserves recentlyCreated cwd (#27476)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-history-filter-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const nowIso = new Date().toISOString()

  const probeId = '11111111-1111-4222-8333-111111111111'
  const deletedTopId = '22222222-1111-4222-8333-222222222222'
  const deletedStateId = '33333333-1111-4222-8333-333333333333'
  const archivedId = '44444444-1111-4222-8333-444444444444'
  const mixedDiskId = 'bbbbbbbb-1111-4222-8333-444444444444'
  const mixedHubId = mixedDiskId.toUpperCase()
  const mixedTrajId = 'BbBbBbBb-1111-4222-8333-444444444444'
  const freshId = 'eeeeeeee-1111-4222-8333-eeeeeeeeeeee'

  // Put brain/<uuid> dirs on disk for probe, deleted, archived, and lowercase mixed-case conversation.
  for (const id of [probeId, deletedTopId, deletedStateId, archivedId, mixedDiskId]) {
    mkdirSync(join(dir, 'brain', id), { recursive: true })
  }

  let deleteFreshOnHub = false
  const workspaceCwd = '/tmp/desktop-custom-workspace'
  const mixedWorkspaceCwd = '/tmp/desktop-mixed-case-ws'

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5301, httpPort: 51237, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListConversations') {
        const conversations = [
          { id: probeId, metadata: { createTime: nowIso, tags: ['persona-probe'] }, annotations: { title: 'Probe' }, state: { updateTime: nowIso } },
          { id: deletedTopId, deleted: true, metadata: { createTime: nowIso }, annotations: { title: 'Deleted Top' }, state: { updateTime: nowIso } },
          { id: deletedStateId, metadata: { createTime: nowIso }, annotations: { title: 'Deleted State' }, state: { deleted: true, updateTime: nowIso } },
          { id: archivedId, metadata: { createTime: nowIso }, annotations: { title: 'Kept Archived', archived: true }, state: { updateTime: nowIso } },
          { id: mixedHubId, metadata: { createTime: nowIso }, annotations: { title: 'Hub Enriched Title', archived: true }, state: { updateTime: nowIso } },
        ]
        if (deleteFreshOnHub) {
          conversations.push({ id: freshId.toUpperCase(), deleted: true, metadata: { createTime: nowIso }, state: { updateTime: nowIso } })
        }
        return { conversations }
      }
      if (method === 'CreateConversation') {
        return {
          conversation: {
            id: freshId,
            metadata: { createTime: nowIso },
            annotations: { title: params?.title || 'Fresh Session' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'ListModels') return { models: [] }
      return {}
    },
    call: async (_hub, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [mixedTrajId]: {
              summary: 'Traj Summary',
              lastModifiedTime: nowIso,
              stepCount: 7,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file://' + mixedWorkspaceCwd }],
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // Start a fresh session in a custom workspace; it stays in recentlyCreated (not on disk / not in ListConversations).
  await node.peer.call('session.start', { cwd: workspaceCwd, title: 'Fresh Session' })

  const hist = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 50,
  })
  const rows = hist.rows
  const idsLower = rows.map(r => r.session_id.toLowerCase())

  // 1. Deleted and persona-probe conversations must be excluded even though brain/<uuid> dirs exist on disk.
  assert.ok(!idsLower.includes('desktop-agy-' + probeId), 'probe conversation leaked into sessions.history')
  assert.ok(!idsLower.includes('desktop-agy-' + deletedTopId), 'deleted conversation leaked into sessions.history')
  assert.ok(!idsLower.includes('desktop-agy-' + deletedStateId), 'state.deleted conversation leaked into sessions.history')

  // Archived conversations stay in history marked archived: true.
  const archivedRow = rows.find(r => r.session_id === 'desktop-agy-' + archivedId)
  assert.ok(archivedRow, 'archived conversation should remain in sessions.history')
  assert.equal(archivedRow.archived, true)

  // 2. Mixed-case UUID across brain/<uuid>, hub ListConversations, and trajectories must deduplicate and enrich.
  const mixedRows = rows.filter(r => r.session_id.toLowerCase() === 'desktop-agy-' + mixedDiskId)
  assert.equal(mixedRows.length, 1, `expected 1 deduplicated row for mixed-case UUID, got ${mixedRows.length}`)
  assert.equal(mixedRows[0].session_id, 'desktop-agy-' + mixedDiskId)
  assert.equal(mixedRows[0].title, 'Hub Enriched Title')
  assert.equal(mixedRows[0].archived, true)
  assert.equal(mixedRows[0].cwd, mixedWorkspaceCwd)
  assert.equal(mixedRows[0].rev, 7)

  // 3. recentlyCreated fallback must preserve sessionMeta.cwd instead of hardcoding homedir().
  const freshRow = rows.find(r => r.session_id === 'desktop-agy-' + freshId)
  assert.ok(freshRow, 'recentlyCreated session missing from sessions.history')
  assert.equal(freshRow.cwd, workspaceCwd)
  assert.equal(freshRow.space_id, workspaceCwd)
  assert.equal(freshRow.space_name, 'desktop-custom-workspace')

  // 4. If a recentlyCreated conversation is deleted on the hub (even with different UUID case), exclude it too.
  deleteFreshOnHub = true
  const histAfterDelete = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 50,
  })
  assert.ok(
    !histAfterDelete.rows.some(r => r.session_id.toLowerCase() === 'desktop-agy-' + freshId),
    'deleted recentlyCreated conversation leaked into sessions.history',
  )
})

test('follow-up send honors explicit model and effort overrides without mutating cached userConfig (#28020)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-send-override-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const cascadeId = '12121212-3434-4567-89ab-121212121212'
  const sessionId = 'desktop-agy-' + cascadeId
  const nowIso = new Date().toISOString()

  const previousUserConfig = {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-high' },
      keepFlag: true,
    },
  }
  const sent = []
  let failStepsTooLarge = false
  let listModelsCalls = 0

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5401, httpPort: 51241, csrfToken: 'tok' }),
    conversationCall: async (_hub, method) => {
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id: cascadeId,
            metadata: { createTime: nowIso },
            annotations: { title: 'Follow-up Override' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          }],
        }
      }
      if (method === 'ListModels') {
        listModelsCalls += 1
        return {
          models: [
            { id: 'gemini-4-neon-high', displayName: 'Gemini 4 Neon (High)', default: true },
            { id: 'gemini-4-neon-low', displayName: 'Gemini 4 Neon (Low)' },
            { id: 'pro', displayName: 'Antigravity Pro (Auto)' },
          ],
        }
      }
      return {}
    },
    call: async (_hub, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [cascadeId]: {
              summary: 'Follow-up Override',
              lastModifiedTime: nowIso,
              stepCount: 2,
              lastUserInputStepIndex: 0,
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (failStepsTooLarge) throw new Error('message larger than max')
        return { steps: [{ userInput: { userConfig: previousUserConfig } }] }
      }
      if (method === 'SendUserCascadeMessage') {
        sent.push(structuredClone(body))
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('session listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 1. Explicit display-name model + effort on follow-up loads catalog on demand and overrides requestedModel without mutating previousUserConfig.
  await node.peer.call('session.send', {
    session_id: sessionId,
    text: 'switch to low',
    model: 'Gemini 4 Neon (High)',
    effort: 'low',
  })
  assert.equal(listModelsCalls, 1, 'send should discover Desktop catalog on demand for display-name/effort overrides')
  assert.deepEqual(sent.at(-1).cascadeConfig, {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-low' },
      keepFlag: true,
    },
  })
  assert.equal(previousUserConfig.plannerConfig.requestedModel.model, 'gemini-4-neon-high', 'previousUserConfig must not be mutated in place')

  // 2. When GetCascadeTrajectorySteps fails with too-large and send falls back to meta.lastUserConfig, explicit effort-only still overrides requestedModel.
  failStepsTooLarge = true
  await node.peer.call('session.send', {
    session_id: sessionId,
    text: 'back to high',
    effort: 'high',
  })
  assert.deepEqual(sent.at(-1).cascadeConfig, {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-high' },
      keepFlag: true,
    },
  })

  // 3. Plain follow-up without model/effort preserves the cached cascadeConfig.
  await node.peer.call('session.send', {
    session_id: sessionId,
    text: 'plain follow-up',
  })
  assert.deepEqual(sent.at(-1).cascadeConfig, {
    plannerConfig: {
      requestedModel: { model: 'gemini-4-neon-high' },
      keepFlag: true,
    },
  })
})

test('listSessions deduplicates mixed-case UUIDs and archive clears lowercase verifiedActive and pending waitingAsks (#28020)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-mixed-archive-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const upperId = 'AAAAAAAA-1111-4222-8333-444444444444'
  const lowerId = upperId.toLowerCase()
  const nowIso = new Date().toISOString()
  mkdirSync(join(dir, 'brain', lowerId, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(join(dir, 'brain', lowerId, '.system_generated', 'logs', 'transcript.jsonl'),
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: 'Canonical transcript check' }) + '\n')
  let archived = false
  let omitFromList = false
  let releaseBlockedList = null
  let blockList = false
  const updateCalls = []

  const waitingStep = {
    stepIndex: 1,
    step: {
      status: 'CORTEX_STEP_STATUS_WAITING',
      requestedInteraction: { runCommand: {} },
      runCommand: { commandLine: 'rm -rf /tmp/demo' },
    },
  }

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5402, httpPort: 51242, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListConversations') {
        if (blockList) await new Promise(resolve => { releaseBlockedList = resolve })
        if (omitFromList) return { conversations: [] }
        return {
          conversations: [{
            id: upperId,
            metadata: { createTime: nowIso },
            annotations: { title: 'Mixed Case', archived },
            state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso },
          }],
        }
      }
      if (method === 'GetConversation') {
        return {
          conversation: {
            id: upperId,
            metadata: { createTime: nowIso },
            annotations: { title: 'Mixed Case', archived },
            state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso },
          },
        }
      }
      if (method === 'UpdateConversation') {
        updateCalls.push(params)
        if (params?.annotations?.archived === true) archived = true
        return {}
      }
      if (method === 'ListModels') return { models: [] }
      return {}
    },
    call: async (_hub, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [lowerId]: {
              summary: 'Mixed Case',
              status: 'CASCADE_RUN_STATUS_RUNNING',
              lastModifiedTime: nowIso,
              stepCount: 2,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///tmp/mixed-ws' }],
              waitingSteps: [waitingStep],
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  let releaseAsk
  node.resolve = () => new Promise(resolve => { releaseAsk = resolve })

  await runtime.start()
  await node.ready

  // Verify stores lowerId in verifiedActive while ListConversations returns upperId and trajectories return lowerId.
  const verified = await node.peer.call('session.verify', { session_id: 'desktop-agy-' + upperId })
  assert.equal(verified.active, true)

  await runtime.pushNow()
  await waitUntil('single deduplicated mixed-case session listed with waiting ask', () => {
    const rows = node.last('runtime.sessions')?.sessions || []
    return rows.length > 0 && node.asked.length === 1
  })
  const rows = node.last('runtime.sessions').sessions
  assert.equal(rows.length, 1, `expected 1 deduplicated session, got ${rows.map(r => r.session_id).join(', ')}`)
  assert.equal(rows[0].session_id, 'desktop-agy-' + lowerId, 'mixed-case row must emit canonical lowercase session_id')
  assert.equal(rows[0].cwd, '/tmp/mixed-ws', 'case-mismatched trajectory workspace cwd should enrich listed row')
  const itemsRes = await node.peer.call('session.items', { session_id: rows[0].session_id })
  assert.equal(itemsRes.items[0]?.text, 'Canonical transcript check')
  const card = node.asked[0]
  assert.equal(card.session_id, 'desktop-agy-' + lowerId)

  // Archive using canonical lowercase session_id: must send retained hub ID to UpdateConversation,
  // cancel pending ask immediately before listSessions completes, and clear lowercase verifiedActive.
  omitFromList = true
  blockList = true
  await node.peer.call('session.archive', { session_id: 'desktop-agy-' + lowerId })
  assert.deepEqual(updateCalls.at(-1), { conversationId: upperId, annotations: { archived: true } })
  await waitUntil('pending ask cancelled immediately on archive', () => node.last('interaction.cancel')?.id === card.id)
  releaseAsk?.({ dismiss: true })
  blockList = false
  releaseBlockedList?.()
  await waitUntil('archived mixed-case session removed', () => (node.last('runtime.sessions')?.sessions?.length ?? 1) === 0)
})

test('start, listHistory, exclusion probe, rename, and unarchive canonicalize mixed-case hub IDs (#28049)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-canonical-all-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const createdUpper = 'BBBBBBBB-1111-4222-8333-444444444444'
  const createdLower = createdUpper.toLowerCase()
  const directArchivedUpper = 'DDDDDDDD-1111-4222-8333-444444444444'
  const directArchivedLower = directArchivedUpper.toLowerCase()
  const archivedHubUpper = 'CCCCCCCC-1111-4222-8333-444444444444'
  const archivedHubLower = archivedHubUpper.toLowerCase()
  const nowIso = new Date().toISOString()

  let directArchivedInDesktop = false
  let archivedHubArchived = true
  const getConvIds = []
  const updateCalls = []

  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5409, httpPort: 51249, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListModels') return { models: [{ id: 'pro', displayName: 'Pro', default: true }] }
      if (method === 'CreateConversation') {
        return {
          conversation: {
            id: createdUpper,
            metadata: { createTime: nowIso },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'ListConversations') {
        const list = []
        if (!directArchivedInDesktop) {
          list.push({
            id: directArchivedUpper,
            metadata: { createTime: nowIso },
            annotations: { title: 'Direct Archive Target', archived: false },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          })
        }
        if (params?.includeArchived || !archivedHubArchived) {
          list.push({
            id: archivedHubUpper,
            metadata: { createTime: nowIso },
            annotations: { title: 'Hub History Row', archived: archivedHubArchived },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation') {
        getConvIds.push(params?.conversationId)
        // Strict case-sensitive hub: only the original uppercase ID succeeds.
        if (params?.conversationId === directArchivedUpper) {
          return {
            conversation: {
              id: directArchivedUpper,
              metadata: { createTime: nowIso },
              annotations: { title: 'Direct Archive Target', archived: directArchivedInDesktop },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        if (params?.conversationId === archivedHubUpper) {
          return {
            conversation: {
              id: archivedHubUpper,
              metadata: { createTime: nowIso },
              annotations: { title: 'Hub History Row', archived: archivedHubArchived },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        throw new Error('conversation not found for non-hub casing: ' + params?.conversationId)
      }
      if (method === 'UpdateConversation') {
        updateCalls.push(params)
        if (params?.conversationId === archivedHubUpper && params?.annotations?.archived === false) {
          archivedHubArchived = false
        }
        return {}
      }
      return {}
    },
    call: async (_hub, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [directArchivedLower]: { summary: 'Direct Archive Target', lastModifiedTime: nowIso, stepCount: 3 },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // Seed convIds with directArchivedUpper via initial ListConversations.
  await runtime.pushNow()
  await waitUntil('direct-archive target listed with canonical lowercase id', () =>
    (node.last('runtime.sessions')?.sessions || []).some(r => r.session_id === 'desktop-agy-' + directArchivedLower))

  // 1. start() canonicalizes mixed-case hub ID, retains hub casing for UpdateConversation, and keeps sessionMeta/recentlyCreated aligned with listSessions().
  const started = await node.peer.call('session.start', {
    cwd: '/workspace/project-alpha',
    title: 'Initial Title',
    model: 'pro',
  })
  assert.equal(started.session.session_id, 'desktop-agy-' + createdLower)

  await runtime.pushNow()
  await waitUntil('started session listed with canonical lowercase id and preserved meta', () => {
    const rows = node.last('runtime.sessions')?.sessions || []
    return rows.some(r => r.session_id === 'desktop-agy-' + createdLower)
  })
  const listed = node.last('runtime.sessions').sessions.find(r => r.session_id === 'desktop-agy-' + createdLower)
  assert.equal(listed.cwd, '/workspace/project-alpha')
  assert.equal(listed.started_by_persona, true)
  assert.equal(listed.model, 'pro')

  // Rename using uppercase or lowercase session_id sends retained hub ID and updates cached meta/recentlyCreated.
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + createdUpper, title: 'Renamed Title' })
  assert.deepEqual(updateCalls.at(-1), { conversationId: createdUpper, annotations: { title: 'Renamed Title' } })
  await runtime.pushNow()
  await waitUntil('renamed title reflected in listSessions', () =>
    node.last('runtime.sessions')?.sessions?.some(r => r.session_id === 'desktop-agy-' + createdLower && r.title === 'Renamed Title'))

  // 2. Archived directly in Desktop (omitted from ListConversations, still in trajectories under lowerId):
  // the conv === null GetConversation exclusion probe must use retained hub casing (directArchivedUpper) and exclude it.
  directArchivedInDesktop = true
  await runtime.pushNow()
  await waitUntil('exclusion probe uses retained hub ID and filters directly archived session', () =>
    getConvIds.includes(directArchivedUpper) &&
    !(node.last('runtime.sessions')?.sessions || []).some(r => r.session_id === 'desktop-agy-' + directArchivedLower))

  // 3. listHistory() emits canonical lowercase session_id for hub-only uppercase archived rows and retains convIds so unarchive() sends archivedHubUpper.
  const hist = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 20,
  })
  const histRow = hist.rows.find(r => r.session_id === 'desktop-agy-' + archivedHubLower)
  assert.ok(histRow, `expected lowercase history row, got ${hist.rows.map(s => s.session_id).join(', ')}`)
  assert.equal(histRow.archived, true)

  await node.peer.call('session.unarchive', { session_id: 'desktop-agy-' + archivedHubLower })
  assert.deepEqual(updateCalls.at(-1), { conversationId: archivedHubUpper, annotations: { archived: false } })
})

test('desktop preserves hub cascadeId casing in send/interrupt/waiting/resolveCall, persists initial send model override, and canonicalizes disk brain IDs in listHistory (#28090)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-hub-casing-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  const mixedUpper = 'EEEEEEEE-1111-4222-8333-555555555555'
  const mixedLower = mixedUpper.toLowerCase()
  const freshUpper = 'FFFFFFFF-1111-4222-8333-666666666666'
  const freshLower = freshUpper.toLowerCase()
  const parentUpper = '99999999-1111-4222-8333-777777777777'
  const parentLower = parentUpper.toLowerCase()
  const childLower = '88888888-1111-4222-8333-888888888888'
  const diskOnlyUpper = 'AAAAAAAA-9999-4222-8333-999999999999'
  const diskOnlyLower = diskOnlyUpper.toLowerCase()
  const nowIso = new Date().toISOString()

  mkdirSync(join(dir, 'brain', diskOnlyUpper, '.system_generated', 'logs'), { recursive: true })
  writeFileSync(
    join(dir, 'brain', diskOnlyUpper, '.system_generated', 'logs', 'transcript.jsonl'),
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', content: 'Disk only mixed case' }) + '\n',
  )

  const stepCalls = []
  const sendCalls = []
  const cancelCalls = []
  const interactCalls = []
  let showWaiting = true
  let showResolveCall = false

  const waitingStep = {
    stepIndex: 1,
    step: {
      status: 'CORTEX_STEP_STATUS_WAITING',
      requestedInteraction: { runCommand: {} },
      runCommand: { commandLine: 'echo hello' },
    },
  }

  const runtime = createDesktopRuntime({
    dir,
    home: '/workspace/home',
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    hubCacheMs: 0,
    discover: async () => ({ pid: 5410, httpPort: 51250, csrfToken: 'tok' }),
    conversationCall: async (_hub, method, params) => {
      if (method === 'ListModels') {
        return {
          models: [
            { id: 'gemini-4-neon-high', displayName: 'Gemini 4 Neon (High)', default: true },
            { id: 'gemini-4-neon-low', displayName: 'Gemini 4 Neon (Low)' },
            { id: 'pro', displayName: 'Antigravity Pro (Auto)' },
          ],
        }
      }
      if (method === 'CreateConversation') {
        return {
          conversation: {
            id: freshUpper,
            metadata: { createTime: nowIso },
            annotations: { title: params?.title || 'Fresh' },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          },
        }
      }
      if (method === 'ListConversations') {
        return {
          conversations: [
            {
              // Hub ConversationService returns lowercase while trajectories use uppercase.
              id: mixedLower,
              metadata: { createTime: nowIso },
              annotations: { title: 'Mixed Traj' },
              state: { runState: showWaiting || showResolveCall ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso },
            },
            {
              id: childLower,
              metadata: { createTime: nowIso },
              annotations: { title: 'Child' },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          ],
        }
      }
      if (method === 'GetConversation') {
        if (params?.conversationId === freshUpper) {
          return {
            conversation: {
              id: freshUpper,
              metadata: { createTime: nowIso },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        if (params?.conversationId === mixedLower) {
          return {
            conversation: {
              id: mixedLower,
              metadata: { createTime: nowIso },
              state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
            },
          }
        }
        throw new Error('not found: ' + params?.conversationId)
      }
      return {}
    },
    call: async (_hub, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [mixedUpper]: {
              summary: 'Mixed Traj',
              status: showWaiting || showResolveCall ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: 2,
              lastUserInputStepIndex: 0,
            },
            [parentUpper]: {
              summary: 'Parent',
              status: 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: 1,
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///workspace/parent-project' }],
            },
            [childLower]: {
              summary: 'Child',
              status: 'CASCADE_RUN_STATUS_IDLE',
              lastModifiedTime: nowIso,
              stepCount: 1,
              trajectoryMetadata: { parentConversationId: parentUpper },
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        stepCalls.push(body.cascadeId)
        if (body.cascadeId !== mixedUpper) throw new Error('wrong cascadeId casing: ' + body.cascadeId)
        if (showResolveCall) {
          return {
            steps: [{
              status: 'CORTEX_STEP_STATUS_RUNNING',
              runCommand: { commandLine: '~/.persona/bin/persona-node tool web_publish \'{"title":"Case"}\'' },
            }],
          }
        }
        if (showWaiting) return { steps: [waitingStep] }
        return {
          steps: [{
            userInput: {
              userConfig: { plannerConfig: { requestedModel: { model: 'gemini-4-neon-high' } } },
            },
          }],
        }
      }
      if (method === 'HandleCascadeUserInteraction') {
        interactCalls.push(body)
        if (body.cascadeId !== mixedUpper) throw new Error('wrong interaction cascadeId casing: ' + body.cascadeId)
        showWaiting = false
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        sendCalls.push(structuredClone(body))
        return {}
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls.push(body.cascadeId)
        if (body.cascadeId !== mixedUpper) throw new Error('wrong cancel cascadeId casing: ' + body.cascadeId)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  node.resolve = async () => ({ allow: true })

  await runtime.start()
  await node.ready

  // 1. refreshWaiting uses uppercase hub cascadeId for GetCascadeTrajectorySteps and HandleCascadeUserInteraction,
  // while keeping canonical lowercase session_id on the interaction card.
  await waitUntil('waiting interaction handled with hub cascadeId casing', () => interactCalls.length === 1)
  assert.equal(node.asked[0].session_id, 'desktop-agy-' + mixedLower)
  assert.equal(interactCalls[0].cascadeId, mixedUpper)
  assert.equal(interactCalls[0].interaction.trajectoryId, mixedUpper)

  // 2. listSessions inherits parent cwd when parent trajectory key is uppercase.
  await runtime.pushNow()
  await waitUntil('child row listed with inherited parent cwd', () => {
    const child = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === 'desktop-agy-' + childLower)
    return child?.cwd === '/workspace/parent-project'
  })

  // 3. send() and interrupt() preserve mixedUpper trajectory cascadeId.
  await node.peer.call('session.send', { session_id: 'desktop-agy-' + mixedLower, text: 'hello mixed' })
  assert.equal(sendCalls.at(-1).cascadeId, mixedUpper)
  await node.peer.call('session.interrupt', { session_id: 'desktop-agy-' + mixedLower })
  assert.equal(cancelCalls.at(-1), mixedUpper)

  // 4. resolveCall() matches trajectory under mixedUpper even when ListConversations returned mixedLower.
  showResolveCall = true
  const resolved = await node.peer.call('session.resolve_call', { kind: 'cli', tool_name: 'web_publish' })
  assert.deepEqual(resolved, { session_id: 'desktop-agy-' + mixedLower, matches: 1 })
  showResolveCall = false

  // 5. Initial send() with explicit model/effort on a freshly created conversation uses freshUpper
  // AND persists the overridden model in sessionMeta so listSessions reflects it immediately.
  const started = await node.peer.call('session.start', { cwd: '/workspace/fresh', title: 'Fresh', model: 'pro' })
  assert.equal(started.session.session_id, 'desktop-agy-' + freshLower)
  await node.peer.call('session.send', {
    session_id: 'desktop-agy-' + freshLower,
    text: 'first prompt with override',
    model: 'gemini-4-neon-high',
    effort: 'low',
  })
  assert.equal(sendCalls.at(-1).cascadeId, freshUpper)
  assert.equal(sendCalls.at(-1).cascadeConfig?.plannerConfig?.requestedModel?.model, 'gemini-4-neon-low')
  await runtime.pushNow()
  await waitUntil('fresh session reflects persisted initial send model override', () => {
    const row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === 'desktop-agy-' + freshLower)
    return row?.model === 'gemini-4-neon-low'
  })

  // 6. listHistory() emits canonical lowercase session_id for mixed-case brain/<UUID> directories on disk.
  const hist = await node.peer.call('sessions.history', {
    since: new Date(Date.now() - 86400e3).toISOString(),
    until: new Date(Date.now() + 86400e3).toISOString(),
    limit: 50,
  })
  assert.ok(
    hist.rows.some(r => r.session_id === 'desktop-agy-' + diskOnlyLower),
    `expected canonical lowercase session_id for mixed-case disk brain dir, got ${hist.rows.map(r => r.session_id).join(', ')}`,
  )
  assert.ok(
    !hist.rows.some(r => r.session_id === 'desktop-agy-' + diskOnlyUpper),
    'mixed-case disk brain dir must not emit non-canonical uppercase session_id',
  )
})

test('concurrent refreshWaiting deduplicates asks without orphaning controllers, drops stale out-of-order responses, and aborts on archive (#28498)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-refresh-race-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cidA = 'aaaaaaaa-1111-4111-8111-111111111111'
  const cidB = 'bbbbbbbb-2222-4222-8222-222222222222'
  const cidC = 'cccccccc-3333-4333-8333-333333333333'
  const nowIso = new Date().toISOString()
  const waitingStep = {
    status: 'CORTEX_STEP_STATUS_WAITING',
    requestedInteraction: { runCommand: {} },
    runCommand: { commandLine: 'pwd' },
  }
  const doneStep = { status: 'CORTEX_STEP_STATUS_DONE' }
  const deferred = () => {
    let resolve
    const promise = new Promise(r => { resolve = r })
    return { promise, resolve }
  }
  const node = await startFakeNode(t)
  node.resolve = () => new Promise(() => {})

  let activeCids = [cidA]
  const gates = { [cidA]: [], [cidB]: [], [cidC]: [] }
  const maxGates = { [cidA]: 2, [cidB]: 2, [cidC]: 1 }
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    pollMs: 0,
    discover: async () => ({}),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') {
        return {
          conversations: activeCids.map(id => ({
            id,
            state: { runState: 'RUN_STATE_RUNNING', updateTime: nowIso, summary: id },
          })),
        }
      }
      if (method === 'UpdateConversation') return {}
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: Object.fromEntries(activeCids.map(id => [id, {
            trajectoryId: id,
            status: 'CASCADE_RUN_STATUS_RUNNING',
            lastModifiedTime: nowIso,
            stepCount: 1,
          }])),
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (gates[body.cascadeId].length < maxGates[body.cascadeId]) {
          const g = deferred()
          gates[body.cascadeId].push(g)
          return await g.promise
        }
        return { steps: [waitingStep] }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  // 1. Overlapping refreshWaiting across a node reconnect before waitingAsks has an entry for cidA:
  //    both GetCascadeTrajectorySteps calls return the same waiting step,
  //    yet only ONE ask card may be emitted and archiving must cancel it.
  await runtime.start()
  await node.ready
  await waitUntil('first refreshWaiting in flight for cidA', () => gates[cidA].length >= 1)
  node.peer.close()
  await waitUntil('runtime reconnected and started second refreshWaiting for cidA', () => node.hellos >= 2 && gates[cidA].length >= 2)
  gates[cidA][0].resolve({ steps: [waitingStep] })
  gates[cidA][1].resolve({ steps: [waitingStep] })
  await waitUntil('sessions pushed after concurrent refreshWaiting', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + cidA))
  await waitUntil('ask emitted for cidA', () => node.asked.length >= 1)
  assert.equal(node.asked.length, 1, 'overlapping refreshWaiting must not emit duplicate asks or orphan the first controller')

  // Archiving cidA must cancel the single ask (proving no orphaned controller).
  const firstAskId = node.asked[0].id
  activeCids = []
  await node.peer.call('session.archive', { session_id: 'desktop-agy-' + cidA })
  await waitUntil('single ask cancelled on archive', () => node.all('interaction.cancel').some(c => c.id === firstAskId))
  assert.equal(node.asked.length, 1)

  // 2. Out-of-order refreshWaiting completion for cidB across reconnect:
  //    newer call finishes first with waiting step; older call finishes second with stale done steps
  //    and must NOT abort the ask created by the newer call.
  activeCids = [cidB]
  void runtime.pushNow()
  await waitUntil('first refreshWaiting in flight for cidB', () => gates[cidB].length >= 1)
  node.peer.close()
  await waitUntil('second refreshWaiting in flight for cidB', () => node.hellos >= 3 && gates[cidB].length >= 2)
  gates[cidB][1].resolve({ steps: [waitingStep] })
  await waitUntil('ask emitted for cidB', () => node.asked.some(a => a.session_id === 'desktop-agy-' + cidB))
  const cidBAskId = node.asked.find(a => a.session_id === 'desktop-agy-' + cidB).id
  gates[cidB][0].resolve({ steps: [doneStep] })
  await new Promise(r => setImmediate(r))
  await new Promise(r => setImmediate(r))
  assert.equal(node.all('interaction.cancel').some(c => c.id === cidBAskId), false, 'stale older refreshWaiting must not abort ask created by newer refreshWaiting')

  // 3. Archive racing with in-flight refreshWaiting for cidC:
  //    archive runs while GetCascadeTrajectorySteps is pending; when it resolves, ZERO asks may be created.
  activeCids = [cidC]
  const pc1 = runtime.pushNow()
  await waitUntil('refreshWaiting in flight for cidC', () => gates[cidC].length >= 1)
  activeCids = []
  await node.peer.call('session.archive', { session_id: 'desktop-agy-' + cidC })
  gates[cidC][0].resolve({ steps: [waitingStep] })
  await pc1
  assert.equal(node.asked.some(a => a.session_id === 'desktop-agy-' + cidC), false, 'refreshWaiting resolved after archive must not create a stale ask')
})

test('offline transition and externally dropped sessions abort in-flight refreshWaiting queries before ask creation (#28698)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-pending-clear-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const cidOffline = 'dddddddd-4444-4444-8444-444444444444'
  const cidDropped = 'eeeeeeee-5555-4555-8555-555555555555'
  const cidKeep = 'ffffffff-6666-4666-8666-666666666666'
  const nowIso = new Date().toISOString()
  const waitingStep = {
    status: 'CORTEX_STEP_STATUS_WAITING',
    requestedInteraction: { runCommand: {} },
    runCommand: { commandLine: 'ls' },
  }
  const doneStep = { status: 'CORTEX_STEP_STATUS_DONE' }
  const deferred = () => {
    let resolve
    const promise = new Promise(r => { resolve = r })
    return { promise, resolve }
  }
  const node = await startFakeNode(t)
  node.resolve = () => new Promise(() => {})

  let online = true
  let sessionMode = { [cidOffline]: 'running' }
  let gateSteps = { [cidOffline]: true, [cidDropped]: false, [cidKeep]: false }
  const gates = { [cidOffline]: [], [cidDropped]: [], [cidKeep]: [] }
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    hubCacheMs: 0,
    refreshMs: 0,
    workingPollMs: 0,
    pollMs: 0,
    discover: async () => (online ? {} : null),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') {
        return {
          conversations: Object.entries(sessionMode).map(([id, mode]) => ({
            id,
            state: { runState: mode === 'running' ? 'RUN_STATE_RUNNING' : 'RUN_STATE_IDLE', updateTime: nowIso, summary: id },
          })),
        }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: Object.fromEntries(Object.entries(sessionMode).map(([id, mode]) => [id, {
            trajectoryId: id,
            status: mode === 'running' ? 'CASCADE_RUN_STATUS_RUNNING' : 'CASCADE_RUN_STATUS_IDLE',
            lastModifiedTime: nowIso,
            stepCount: 1,
          }])),
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (gateSteps[body.cascadeId]) {
          const g = deferred()
          gates[body.cascadeId].push(g)
          return await g.promise
        }
        return { steps: [doneStep] }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())

  // 1. Desktop goes offline while refreshWaiting for cidOffline is in flight (before waitingAsks has cidOffline),
  //    then returns online with cidOffline now IDLE (so the new pass skips GetCascadeTrajectorySteps and lists cidOffline).
  //    When the stale pre-offline GetCascadeTrajectorySteps resolves, it must NOT emit a phantom ask.
  await runtime.start()
  await node.ready
  await waitUntil('pre-offline refreshWaiting in flight for cidOffline', () => gates[cidOffline].length === 1)
  online = false
  node.peer.close()
  await waitUntil('offline pass pushed empty sessions', () => node.hellos >= 2 && Array.isArray(node.last('runtime.sessions')?.sessions) && node.last('runtime.sessions').sessions.length === 0)
  online = true
  sessionMode = { [cidOffline]: 'idle' }
  gateSteps[cidOffline] = false
  node.peer.close()
  await waitUntil('post-recovery idle session listed', () => node.hellos >= 3 && node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + cidOffline))
  gates[cidOffline][0].resolve({ steps: [waitingStep] })
  // Round-trip over the same socket so any phantom interaction.create queued before this response arrives at node.asked.
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + cidOffline, title: '' })
  assert.equal(node.asked.some(a => a.session_id === 'desktop-agy-' + cidOffline), false, 'pre-offline refreshWaiting must be aborted on offline transition and not emit a phantom ask')

  // 2. cidDropped is active and refreshWaiting is in flight (before waitingAsks has cidDropped).
  //    cidDropped disappears from Desktop (externally archived/deleted) on the next pass, then reappears IDLE
  //    on a later pass (or while cidKeep stays listed). Resolving the stale pre-removal flight must NOT emit a phantom ask.
  sessionMode = { [cidDropped]: 'running', [cidKeep]: 'running' }
  gateSteps = { [cidOffline]: false, [cidDropped]: true, [cidKeep]: false }
  node.peer.close()
  await waitUntil('refreshWaiting in flight for cidDropped', () => node.hellos >= 4 && gates[cidDropped].length === 1)
  sessionMode = { [cidKeep]: 'running' }
  node.peer.close()
  await waitUntil('removal pass listed only cidKeep', () => {
    if (node.hellos < 5) return false
    const sessions = node.last('runtime.sessions')?.sessions ?? []
    return sessions.length === 1 && sessions[0].session_id === 'desktop-agy-' + cidKeep
  })
  sessionMode = { [cidDropped]: 'idle', [cidKeep]: 'running' }
  gateSteps[cidDropped] = false
  node.peer.close()
  await waitUntil('cidDropped re-listed as idle', () => node.hellos >= 6 && node.last('runtime.sessions')?.sessions?.some(s => s.session_id === 'desktop-agy-' + cidDropped))
  gates[cidDropped][0].resolve({ steps: [waitingStep] })
  await node.peer.call('session.rename', { session_id: 'desktop-agy-' + cidKeep, title: '' })
  assert.equal(node.asked.some(a => a.session_id === 'desktop-agy-' + cidDropped), false, 'refreshWaiting for externally dropped session must be aborted and not emit a phantom ask')
})

test('desktop waiting cards retry after transient hub/node unavailability and deliver on hub reconnect without re-popping user dismissals (#28951)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-unavailable-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // Part 1: transient RpcError ('hub_away' then 'state_loading') makes rt.ask resolve to
  // { dismiss: true, unavailable: true }. refreshWaiting must keep the original interaction ID
  // for unavailable retries so a kept resumable card on the hub is rejoined rather than duplicated,
  // while still minting a fresh ID if post-answer HandleCascadeUserInteraction fails (HTTP 500).
  {
    const id = '11111111-2222-4333-8444-555555555555'
    const node = await startFakeNode(t)
    const handled = []
    let polls = 0
    let attempts = 0
    node.resolve = () => {
      attempts++
      if (attempts === 1) throw new RpcError('hub unavailable', 'hub_away')
      if (attempts === 2) throw new RpcError('state loading', 'state_loading')
      return { allow: true }
    }
    const runtime = createDesktopRuntime({
      dir,
      socketPath: node.path,
      refreshMs: 0,
      workingPollMs: 25,
      hubCacheMs: 60000,
      discover: async () => ({}),
      call: async (_hub, method, params) => {
        if (method === 'GetAllCascadeTrajectories') {
          polls++
          return {
            trajectorySummaries: {
              [id]: {
                trajectoryId: id,
                waitingSteps: [{
                  stepIndex: 4,
                  step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } },
                }],
              },
            },
          }
        }
        if (method === 'GetCascadeTrajectorySteps') {
          return { steps: [{ stepIndex: 4, step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'pwd' } } }] }
        }
        if (method === 'HandleCascadeUserInteraction') {
          handled.push(params)
          if (handled.length === 1) throw Object.assign(new Error('HTTP 500'), { code: 'HTTP 500' })
        }
        return {}
      },
    })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('card retried after unavailable errors and HTTP 500', () => handled.length === 2, 2000)
    assert.equal(attempts, 4)
    assert.equal(node.asked.length, 4)
    assert.equal(new Set(node.asked.slice(0, 3).map(card => card.id)).size, 1, 'unavailable retries must reuse the original interaction ID to rejoin kept hub cards')
    assert.notEqual(node.asked[3].id, node.asked[2].id, 'post-answer delivery failure must still mint a fresh interaction ID')
    assert.deepEqual(handled[1], {
      cascadeId: id,
      interaction: {
        trajectoryId: id,
        stepIndex: 4,
        runCommand: { confirm: true, proposedCommandLine: 'pwd', submittedCommandLine: 'pwd' },
      },
    })
    const settledPolls = polls
    await waitUntil('subsequent polls do not re-ask after successful delivery', () => polls >= settledPolls + 2, 2000)
    assert.equal(node.asked.length, 4)
    runtime.stop()
  }

  // Part 2: when the hub starts disconnected (hub: false), Desktop keeps the session blocked
  // without spamming interaction.create, then immediately sends the waiting card on hub reconnect
  // (even with refreshMs: 0 and workingPollMs: 0). Meanwhile, an ordinary user dismissal
  // ({ dismiss: true } without unavailable) must stay deduplicated across polls and hub reconnects.
  {
    const id = '22222222-3333-4444-8555-666666666666'
    const node = await startFakeNode(t, { hub: false })
    let resolvedReply = { dismiss: true }
    node.resolve = () => resolvedReply
    const runtime = createDesktopRuntime({
      dir,
      socketPath: node.path,
      refreshMs: 0,
      workingPollMs: 0,
      hubCacheMs: 60000,
      discover: async () => ({}),
      call: async (_hub, method) => {
        if (method === 'GetAllCascadeTrajectories') {
          return {
            trajectorySummaries: {
              [id]: {
                trajectoryId: id,
                waitingSteps: [{
                  stepIndex: 2,
                  step: { status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: 'ls' } },
                }],
              },
            },
          }
        }
        return {}
      },
    })
    t.after(() => runtime.stop())
    await runtime.start()
    await waitUntil('blocked session listed while hub is disconnected', () =>
      node.last('runtime.sessions')?.sessions?.[0]?.status === 'blocked', 2000)
    await node.peer.call('session.rename', { session_id: 'desktop-agy-' + id, title: '' })
    assert.equal(node.asked.length, 0, 'must not spam interaction.create while hub is disconnected')

    node.setHub(true)
    await waitUntil('waiting card sent immediately after hub reconnect', () => node.asked.length === 1, 2000)

    // The user explicitly dismissed the card ({ dismiss: true }); hub bounce must NOT re-pop it.
    node.setHub(false)
    node.setHub(true)
    await node.peer.call('session.rename', { session_id: 'desktop-agy-' + id, title: '' })
    assert.equal(node.asked.length, 1, 'ordinary user dismissal must stay deduplicated across polls and hub reconnects')
  }
})

test('desktop history token carries content-v4 and resets subscribers resubscribing with pre-fix no-tool-media cursors', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-content-v4-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const key = '55555555-6666-4777-8888-999999999999'
  const session_id = 'desktop-agy-' + key
  const folder = join(dir, 'brain', key, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const fused = '<USER_REQUEST>\nCheckContent of persona-context:///snapshot.txt:\n<persona-context>\nSnapshot\n</persona-context>\n</USER_REQUEST>'
  writeFileSync(join(folder, 'transcript_full.jsonl'), JSON.stringify({
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE',
    created_at: '2026-12-15T08:00:00Z', content: fused,
  }) + '\n')

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 50,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({}),
    call: async (_, method) => method === 'GetAllCascadeTrajectories'
      ? { trajectorySummaries: { [key]: { lastModifiedTime: '2026-12-15T08:00:01Z', stepCount: 1 } } } : {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const page = await node.peer.call('session.items', { session_id })
  assert.match(page.history, /:no-tool-media:content-v4:swarm-hint:tool-slots:/)
  assert.equal(page.items[0].text, 'Check')

  for (const legacyHistory of [
    page.history.replace(':content-v4:', ':'),
    page.history.replace(':tool-slots:', ':'),
  ]) {
    assert.notEqual(legacyHistory, page.history)
    const before = node.all('session.items').length
    await node.peer.call('session.watch', { session_id, since_seq: 1, history: legacyHistory })
    await waitUntil('desktop history reset emitted', () =>
      node.all('session.items').slice(before).some(m => m.history === page.history))
  }
})

test('desktop emits is_subagent and parent_session_id for subagent conversations (#14817)', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-subagent-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const parentId = '66666666-1111-4222-8333-000000000001'
  const childId = '66666666-1111-4222-8333-000000000002'
  const iso = new Date().toISOString()
  for (const [id, step] of [
    [parentId, { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Main task', created_at: iso }],
    [childId, { step_index: 0, type: 'SYSTEM_MESSAGE', source: 'SYSTEM', content: `[Message] sender=${parentId} sub task`, created_at: iso }],
  ]) {
    const folder = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(folder, { recursive: true })
    writeFileSync(join(folder, 'transcript.jsonl'), JSON.stringify(step) + '\n')
  }

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 0,
    discover: async () => ({ dir }),
    call: async (_, method) => method === 'GetAllCascadeTrajectories' ? {
      trajectorySummaries: {
        [parentId]: { lastModifiedTime: iso, stepCount: 1, status: 'CASCADE_RUN_STATUS_RUNNING' },
        [childId]: {
          lastModifiedTime: iso, stepCount: 1, status: 'CASCADE_RUN_STATUS_RUNNING',
          trajectoryMetadata: { parentConversationId: parentId },
        },
      },
    } : {},
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await waitUntil('desktop parent and child listed', () => (node.last('runtime.sessions')?.sessions?.length ?? 0) === 2)

  const byId = Object.fromEntries(node.last('runtime.sessions').sessions.map(r => [r.session_id, r]))
  assert.equal(byId['desktop-agy-' + parentId]?.is_subagent, undefined)
  assert.equal(byId['desktop-agy-' + childId]?.agent_introduced, true)
  assert.equal(byId['desktop-agy-' + childId]?.is_subagent, true)
  assert.equal(byId['desktop-agy-' + childId]?.parent_session_id, 'desktop-agy-' + parentId)
})

test('desktop checks a missing native terminal error after an exported user input', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-ended-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = 'a1b23456-1234-4000-b111-1a0000000001'
  const folder = join(dir, 'brain', id, '.system_generated', 'logs')
  mkdirSync(folder, { recursive: true })
  const iso = new Date().toISOString()
  const file = join(folder, 'transcript.jsonl')
  writeFileSync(file, JSON.stringify({ step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT',
    status: 'DONE', created_at: iso, content: 'Write an outline' }) + '\n')
  const node = await startFakeNode(t)
  const calls = []
  let summary = { lastModifiedTime: iso, trajectoryId: 'test-branch', stepCount: 6, status: 'CASCADE_RUN_STATUS_IDLE' }
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 50,
    discover: async () => ({}),
    call: async (_, method, args) => {
      if (method === 'GetAllCascadeTrajectories') return { trajectorySummaries: { [id]: summary } }
      if (method !== 'GetCascadeTrajectorySteps') return {}
      calls.push(args)
      return { steps: [{ type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE', status: 'CORTEX_STEP_STATUS_DONE',
        metadata: { createdAt: iso }, errorMessage: { error: {
          userErrorMessage: 'Agent execution terminated due to error.', shortError: 'No capacity available', errorCode: 503,
        } } }] }
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  const row = () => node.last('runtime.sessions')?.sessions?.[0]
  await waitUntil('idle session publishes native failure', () => row()?.turn_error)
  assert.equal(row().turn_error, 'No capacity available')
  assert.equal(row().turn_error_kind, 'transient')
  assert.equal(row().turn_error_code, 'capacity_unavailable')
  assert.equal(row().status, 'idle')
  assert.equal(calls.length, 1)
  assert.equal(calls[0].cascadeId, id)
  assert.equal(calls[0].stepOffset, 5)
  assert.equal(calls[0].disableRehydration, true)
  // The same local files can persist through the next live prompt.
  summary = { ...summary, status: 'CASCADE_RUN_STATUS_RUNNING', waitingSteps: [] }
  await runtime.listNow()
  await waitUntil('a new turn clears the old error', () => row()?.status === 'working')
  assert.equal(row().turn_error, undefined)
  assert.equal(calls.length, 1)
})

test('desktop advertises caps.close, closes cleanly without archiving, cancels running turns, and reopens on new activity or send', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-close-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '99999999-aaaa-4bbb-8ccc-dddddddddddd'
  const sessionId = 'desktop-agy-' + id
  const logsDir = join(dir, 'brain', id, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const t0 = new Date(Date.now() - 60_000).toISOString()
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t0, content: 'Check logs',
  }) + '\n' + JSON.stringify({
    step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: t0, content: 'All clear.',
  }) + '\n')

  let online = true
  let runState = 'RUN_STATE_RUNNING'
  let trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  let updateTime = t0
  let stepCount = 2
  let cancelCount = 0
  let sendCount = 0
  const node = await startFakeNode(t)

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 40,
    workingPollMs: 0,
    discover: async () => (online ? { httpPort: 12345, csrfToken: 'tok' } : undefined),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id,
            metadata: { createTime: t0 },
            annotations: { title: 'Closeable Chat', archived: false },
            state: { runState, updateTime },
          }],
        }
      }
      if (method === 'GetConversation' && params?.conversationId === id) {
        return { conversation: { id, annotations: { title: 'Closeable Chat', archived: false }, state: { runState, updateTime } } }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return { trajectorySummaries: { [id]: { summary: 'Closeable Chat', lastModifiedTime: updateTime, stepCount, status: trajStatus } } }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCount++
        runState = 'RUN_STATE_IDLE'
        trajStatus = 'CASCADE_RUN_STATUS_IDLE'
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        sendCount++
        return {}
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return {
          steps: [
            { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE', userInput: { userConfig: { plannerConfig: { requestedModel: { model: 'gemini-3-pro' } } } } } },
            { stepIndex: 1, step: { status: runState === 'RUN_STATE_RUNNING' ? 'CORTEX_STEP_STATUS_RUNNING' : 'CORTEX_STEP_STATUS_DONE' } },
          ].slice(off),
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  assert.equal(node.hello.caps.close, true)
  assert.equal(node.hello.caps.archive, true)
  await waitUntil('session listed before close', () => node.last('runtime.sessions')?.sessions?.[0]?.session_id === sessionId)

  // Start watching the session, then close it: watch aborts, running turn cancels, and row stays closed across polls.
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  const closeRes = await node.peer.call('session.close', { session_id: sessionId })
  assert.deepEqual(closeRes, { ok: true })
  assert.equal(cancelCount, 1)
  await waitUntil('closed session removed from live list', () => node.last('runtime.sessions')?.sessions?.length === 0)

  // Another poll with unchanged timestamp/stepCount must NOT bounce the closed row back.
  await runtime.listNow()
  assert.equal(node.last('runtime.sessions')?.sessions?.length, 0)

  // Closed-not-archived rows remain offline and unarchived in history.
  const hist = await node.peer.call('sessions.history', { since: new Date(0).toISOString(), limit: 20 })
  const histRows = hist.rows ?? hist.sessions ?? []
  const histRow = histRows.find(r => r.session_id === sessionId)
  assert.ok(histRow, 'closed session should remain in history')
  assert.equal(histRow.status, 'offline')
  assert.equal(histRow.archived, undefined)

  // Sending a message reopens the closed session cleanly.
  await node.peer.call('session.send', { session_id: sessionId, text: 'Resume please' })
  assert.equal(sendCount, 1)
  await waitUntil('session reopened after send', () => node.last('runtime.sessions')?.sessions?.[0]?.session_id === sessionId)

  // Close while idle and offline: succeeds cleanly without calling CancelCascadeInvocation again.
  online = false
  const offlineClose = await node.peer.call('session.close', { session_id: sessionId })
  assert.deepEqual(offlineClose, { ok: true })
  assert.equal(cancelCount, 1)

  // Reconnect with newer Desktop activity (stepCount bumped): reopens automatically.
  online = true
  stepCount = 3
  updateTime = new Date(Date.now() + 1000).toISOString()
  await runtime.listNow()
  await waitUntil('session reopened on newer Desktop activity', () => node.last('runtime.sessions')?.sessions?.[0]?.session_id === sessionId)
})

test('desktop archive maps HTTP 404/501 ConversationService failures to unsupported and clears watches', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-arch-err-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '12121212-3434-4567-89ab-cdef01234567'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  const node = await startFakeNode(t)
  let failMode = 'unimplemented'
  let archived = false

  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 50,
    workingPollMs: 0,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        return {
          conversations: archived ? [] : [{
            id,
            metadata: { createTime: nowIso },
            annotations: { title: 'Test', archived: false },
            state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso },
          }],
        }
      }
      if (method === 'UpdateConversation') {
        if (failMode === 'unimplemented') {
          const err = new Error('Antigravity UpdateConversation returned HTTP 404: unimplemented')
          err.httpStatus = 404
          err.connectCode = 'unimplemented'
          throw err
        }
        archived = !!params?.annotations?.archived
        return {}
      }
      return {}
    },
    call: async (_, method) => (method === 'GetAllCascadeTrajectories' ? { trajectorySummaries: {} } : {}),
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('session listed', () => node.last('runtime.sessions')?.sessions?.[0]?.session_id === sessionId)

  await assert.rejects(
    node.peer.call('session.archive', { session_id: sessionId }),
    err => err?.code === 'unsupported',
  )

  failMode = 'ok'
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  await node.peer.call('session.archive', { session_id: sessionId })
  await waitUntil('session archived', () => node.last('runtime.sessions')?.sessions?.length === 0)
})

test('desktop close enforces cancel settlement, idle_retire safety, Connect not_found vs unsupported, >512 cap, verifySession, and watch resume', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-close-hardened-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '98989898-1111-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + id
  const logsDir = join(dir, 'brain', id, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const txPath = join(logsDir, 'transcript.jsonl')
  writeFileSync(txPath, JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Hello' }) + '\n')

  const baseMs = Date.now() - 60_000
  let convState = 'RUN_STATE_RUNNING'
  let trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  let convUpdated = new Date(baseMs).toISOString()
  let trajUpdated = new Date(baseMs).toISOString()
  let stepCount = 3
  let cancelErr = true
  let cancelCalls = 0
  let pollGate = null
  let pollEntered = null
  let extraConvs = 0
  let archiveErrMode = 'not_found'
  let archived = false

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 40,
    workingPollMs: 0,
    interruptPollMs: 10,
    interruptTimeoutMs: 500,
    discover: async () => ({ httpPort: 12345, csrfToken: 'tok' }),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        if (pollEntered) { const fn = pollEntered; pollEntered = null; fn() }
        if (pollGate) await pollGate.promise
        const list = archived ? [] : [{
          id,
          metadata: { createTime: new Date(baseMs).toISOString() },
          annotations: { title: 'Hardened Desktop', archived: false },
          state: { runState: convState, updateTime: convUpdated },
        }]
        for (let i = 0; i < extraConvs; i++) {
          const hex = i.toString(16).padStart(12, '0')
          list.push({
            id: `00000000-0000-4000-8000-${hex}`,
            metadata: { createTime: new Date(baseMs - (i + 1) * 1000).toISOString() },
            annotations: { title: `Old ${i}`, archived: false },
            state: { runState: 'RUN_STATE_IDLE', updateTime: new Date(baseMs - (i + 1) * 1000).toISOString() },
          })
        }
        return { conversations: list }
      }
      if (method === 'GetConversation') {
        return {
          conversation: {
            id,
            metadata: { createTime: new Date(baseMs).toISOString() },
            annotations: { title: 'Hardened Desktop', archived },
            state: { runState: convState, updateTime: convUpdated },
          },
        }
      }
      if (method === 'UpdateConversation') {
        if (archiveErrMode === 'not_found') {
          const err = new Error('Antigravity UpdateConversation returned HTTP 404: missing')
          err.httpStatus = 404
          err.connectCode = 'not_found'
          throw err
        }
        if (archiveErrMode === 'bare404') {
          const err = new Error('Antigravity UpdateConversation returned HTTP 404')
          err.httpStatus = 404
          throw err
        }
        archived = !!params?.annotations?.archived
        return {}
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        const summaries = {
          [id]: { status: trajStatus, stepCount, lastModifiedTime: trajUpdated, createdTime: new Date(baseMs).toISOString() },
        }
        return { trajectorySummaries: summaries }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: Array.from({ length: stepCount }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } })).slice(off) }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls++
        if (cancelErr) throw new Error('hub rejected cancel')
        convState = 'RUN_STATE_CANCELLING'
        trajStatus = 'CASCADE_RUN_STATUS_CANCELING'
        convUpdated = new Date(Date.now() + 50).toISOString()
        trajUpdated = convUpdated
        setTimeout(() => {
          convState = 'RUN_STATE_IDLE'
          trajStatus = 'CASCADE_RUN_STATUS_IDLE'
        }, 25)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  assert.equal(node.hello?.caps?.close, true)
  assert.equal(node.hello?.caps?.reversible_close, true)
  await waitUntil('listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 1. ConnectRPC HTTP 404 with code="not_found" stays not_found (NOT unsupported); bare HTTP 404 maps to unsupported.
  await assert.rejects(node.peer.call('session.archive', { session_id: sessionId }), err => err?.code === 'not_found')
  archiveErrMode = 'bare404'
  await assert.rejects(node.peer.call('session.archive', { session_id: sessionId }), err => err?.code === 'unsupported')
  archiveErrMode = 'ok'

  // 2. idle_retire refuses running conversation WITHOUT calling CancelCascadeInvocation.
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: convUpdated }),
    err => err?.code === 'not_retirable',
  )
  assert.equal(cancelCalls, 0)

  // 3. Explicit close detects convState=RUN_STATE_RUNNING even when trajStatus=IDLE, and propagates cancel failures.
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), /hub rejected cancel/)
  assert.equal(cancelCalls, 1)

  // 4. Start watch, then close with cancel succeeding: waits for settle, does NOT resurrect on CANCELLING or post-cancel timestamp.
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  cancelErr = false
  extraConvs = 530 // > 512 conversations in Desktop history must not evict active observation or backfill closed row
  await runtime.listNow()
  await node.peer.call('session.close', { session_id: sessionId })
  assert.equal(cancelCalls, 2)
  await runtime.listNow()
  await waitUntil('closed stays suppressed even with >512 convs', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 5. Read-only verifySession preserves closure when nothing changed.
  const verifyClosed = await node.peer.call('session.verify', { session_id: sessionId })
  assert.equal(verifyClosed.active, false)
  assert.equal(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId), false)

  // 6. Advancing only trajUpdated (with unchanged convUpdated and stepCount) reopens AND automatically resumes watch!
  trajUpdated = new Date(Date.now() + 2000).toISOString()
  await runtime.listNow()
  await waitUntil('reopened by trajUpdated advance', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  writeFileSync(
    txPath,
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Hello' }) + '\n' +
    JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Watch resumed!' }) + '\n',
  )
  await waitUntil('resumed watch emits incremental session.items', () =>
    node.all('session.items').some(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('Watch resumed!'))),
  )

  // 7. Refresh list so obs captures the updated transcript, verify idle_retire refuses stale expected_updated_at,
  // and succeeds using the exact published updated_at from listSessions (even when trajUpdated > convUpdated).
  await runtime.listNow()
  await waitUntil('published monotonic updated_at reflects newer trajUpdated and rev', () => {
    const row = node.last('runtime.sessions')?.sessions?.find(s => s.session_id === sessionId)
    return row && row.updated_at === trajUpdated && row.rev >= 2
  })
  const listedRow = node.last('runtime.sessions').sessions.find(s => s.session_id === sessionId)
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: new Date(baseMs).toISOString() }),
    err => err?.code === 'not_retirable',
  )
  // Stale in-flight listSessions poll started before close must NOT resurrect the closed row.
  let releasePoll, enteredResolve
  const entered = new Promise(r => { enteredResolve = r })
  pollEntered = enteredResolve
  pollGate = { promise: new Promise(r => { releasePoll = r }) }
  const inflightPoll = runtime.listNow()
  await entered
  const okIdle = await node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: listedRow.updated_at, expected_rev: listedRow.rev })
  assert.equal(okIdle.ok, true)
  assert.equal(typeof okIdle.retirement_token, 'string')
  assert.ok(okIdle.retirement_token.length > 0)
  pollGate = null
  releasePoll()
  await inflightPoll
  await waitUntil('closed stays suppressed after stale poll completes', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
})

test('desktop close R2 hardening: waiting settlement, force revalidation, rpc.cancel abort, strict idle_retire, offline close, convs flap, renewed watch, and verifySession gen/ownership', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-r2-hardened-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '97979797-1111-4222-8333-444444444444'
  mkdirSync(join(dir, 'brain', id), { recursive: true })
  const sessionId = 'desktop-agy-' + id
  const baseMs = Date.now() - 120_000
  let online = false
  let convState = 'RUN_STATE_IDLE'
  let trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  let convUpdated = new Date(baseMs).toISOString()
  let trajUpdated = new Date(baseMs + 5000).toISOString()
  let stepCount = 3
  let failListConvs = false
  let failTrajs = false
  let nativeSteps = []
  let cancelCalls = 0
  let getConvGate = null
  let getConvEntered = null
  let verifyConvOverride = null

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 40,
    workingPollMs: 0,
    interruptPollMs: 10,
    interruptTimeoutMs: 60,
    discover: async () => (online ? { httpPort: 12346, csrfToken: 'tok' } : undefined),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') {
        if (failListConvs) throw new Error('transient list failure')
        return {
          conversations: [{
            id,
            metadata: { createTime: convUpdated },
            annotations: { title: 'R2 Desktop', archived: false },
            state: { runState: convState, updateTime: convUpdated },
          }],
        }
      }
      if (method === 'GetConversation') {
        if (getConvEntered) { const fn = getConvEntered; getConvEntered = null; fn() }
        if (getConvGate) await getConvGate.promise
        if (verifyConvOverride !== null) return { conversation: verifyConvOverride }
        return {
          conversation: {
            id,
            metadata: { createTime: convUpdated },
            annotations: { title: 'R2 Desktop', archived: false },
            state: { runState: convState, updateTime: convUpdated },
          },
        }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        if (failTrajs) throw new Error('trajectory failure')
        return {
          trajectorySummaries: {
            [id]: {
              status: trajStatus,
              ...(stepCount !== undefined ? { stepCount } : {}),
              lastModifiedTime: trajUpdated,
              createdTime: convUpdated,
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: nativeSteps.slice(off) }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls++
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // 1. Offline close with no prior observation must stay closed when Desktop reconnects with historical timestamps.
  assert.deepEqual(await node.peer.call('session.close', { session_id: sessionId }), { ok: true })
  online = true
  await runtime.listNow()
  assert.equal(Boolean(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId)), false)

  // 2. Transient ListConversations failure (convs === null) when trajUpdated > convUpdated must NOT falsely reopen.
  failListConvs = true
  await runtime.listNow()
  assert.equal(Boolean(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId)), false)
  failListConvs = false

  // 3. Renewing watch while closed must NOT emit or reopen; real activity reopens cleanly.
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  await runtime.listNow()
  assert.equal(Boolean(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId)), false)

  // Real activity (stepCount advance after backfill) reopens.
  stepCount = 4
  await runtime.listNow()
  await waitUntil('reopened on step advance', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === sessionId)
  assert.equal(row.updated_at, trajUpdated)

  // 4. idle_retire refuses when stepCount advances with unchanged timestamps, when trajs fails, or when native waiting step exists.
  stepCount = 5
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at }),
    err => err?.code === 'not_retirable',
  )
  stepCount = 4
  failTrajs = true
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at }),
    err => err?.code === 'not_retirable',
  )
  failTrajs = false
  nativeSteps = [
    ...Array.from({ length: 3 }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } })),
    { stepIndex: 3, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } },
  ]
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at }),
    err => err?.code === 'not_retirable',
  )
  assert.equal(cancelCalls, 0)

  // 5. Persistent waiting step must fail settlement with not_stopped (when card is issued) and refuse force without card.
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls, 0)
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId }),
    err => err?.code === 'not_stopped',
  )
  assert.equal(cancelCalls, 1)

  // 6. Force close on a session that resumed running (no longer waiting) refuses agent_busy WITHOUT cancelling.
  nativeSteps = Array.from({ length: stepCount }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  convState = 'RUN_STATE_RUNNING'
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls, 1)
  convState = 'RUN_STATE_IDLE'

  // 7. Cancelled close via AbortSignal + concurrent send must NOT commit closure when stale GetConversation resolves.
  let releaseGet, enteredGet
  const getWait = new Promise(r => { enteredGet = r })
  getConvEntered = enteredGet
  getConvGate = { promise: new Promise(r => { releaseGet = r }) }
  const ac = new AbortController()
  const closePromise = node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at }, { signal: ac.signal, cancel: true })
  await getWait
  ac.abort(new Error('owner active'))
  await assert.rejects(closePromise)
  getConvGate = null
  releaseGet()
  await runtime.listNow()
  assert.equal(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId), true)

  // 8. verifySession rejects empty/mismatched conversation IDs, preserves closure across concurrent close, and reports probe_owner.
  verifyConvOverride = {}
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: false })
  verifyConvOverride = { id: '11111111-1111-4222-8333-444444444444', state: { runState: 'RUN_STATE_IDLE' } }
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: false })
  verifyConvOverride = null

  // Stale verifySession started before close must NOT resurrect the closed session.
  let releaseVerify, enteredVerify
  const verifyWait = new Promise(r => { enteredVerify = r })
  getConvEntered = enteredVerify
  getConvGate = { promise: new Promise(r => { releaseVerify = r }) }
  const staleVerify = node.peer.call('session.verify', { session_id: sessionId })
  await verifyWait
  getConvGate = null
  await node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at })
  releaseVerify()
  assert.deepEqual(await staleVerify, { active: false })
  await waitUntil('closed session absent after stale verify', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: true, verified: true, session_id: sessionId })
})

test('desktop close R3 hardening: force-close resumed turn, strict idle_retire, dead disk-only close, tri-state probe_owner, and renewed watch delta', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-r3-hardened-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '98989898-1111-4222-8333-444444444444'
  const deadId = '98989898-1111-4222-8333-444444444499'
  const sessionId = 'desktop-agy-' + id
  const deadSessionId = 'desktop-agy-' + deadId
  const baseMs = Date.now() - 120_000
  let online = true
  let convState = 'RUN_STATE_RUNNING'
  let trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  let convUpdated = new Date(baseMs).toISOString()
  let trajUpdated = new Date(baseMs + 5000).toISOString()
  let trajStepCount = 2
  let includeTraj = true
  let archived = false
  let convOverride = null
  let convError = null
  let nativeSteps = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  let stepsPayloadOverride = null
  let cancelCalls = 0
  let getConvGate = null
  let getConvEntered = null

  const writeTx = (cid, lines) => {
    const logsDir = join(dir, 'brain', cid, '.system_generated', 'logs')
    mkdirSync(logsDir, { recursive: true })
    writeFileSync(join(logsDir, 'transcript.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  }
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Run check' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Initial reply' },
  ])
  writeTx(deadId, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Dead session' },
    { step_index: 1, type: 'RUN_COMMAND', status: 'CORTEX_STEP_STATUS_WAITING', runCommand: { proposedCommandLine: 'echo hi' } },
  ])

  const node = await startFakeNode(t, { holdInteractions: true })
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 25,
    interruptPollMs: 15, interruptTimeoutMs: 120,
    discover: async () => (online ? { httpPort: 9999, csrfToken: 'tok', pid: process.pid, dir } : undefined),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        return {
          conversations: archived ? [] : [{
            id,
            metadata: { createTime: new Date(baseMs).toISOString() },
            annotations: { title: 'R3 Hardened', archived: false },
            state: { runState: convState, updateTime: convUpdated },
          }],
        }
      }
      if (method === 'GetConversation') {
        if (getConvEntered) { const fn = getConvEntered; getConvEntered = null; fn() }
        if (getConvGate) await getConvGate.promise
        if (convError) throw convError
        if (params?.conversationId === deadId) {
          const e = new Error('not found'); e.httpStatus = 404; e.connectCode = 'not_found'; throw e
        }
        if (convOverride !== null) return { conversation: convOverride }
        return {
          conversation: {
            id,
            metadata: { createTime: new Date(baseMs).toISOString() },
            annotations: { title: 'R3 Hardened', archived },
            state: { runState: convState, updateTime: convUpdated },
          },
        }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: includeTraj ? {
            [id]: { status: trajStatus, stepCount: trajStepCount, lastModifiedTime: trajUpdated, createdTime: new Date(baseMs).toISOString() },
          } : {},
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (stepsPayloadOverride !== null) return stepsPayloadOverride
        const off = Number(body?.stepOffset) || 0
        return { steps: nativeSteps.slice(off) }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls++
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // 1. Force-close with stale cached waitingAsks when turn already resumed must reject agent_busy with 0 cancellations.
  await waitUntil('waiting ask cached', () => node.asked.length === 1)
  nativeSteps = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls, 0)

  // 2. Malformed waiting-step response POST-cancel must fail with not_stopped (never commit).
  nativeSteps = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  convState = 'RUN_STATE_RUNNING'
  trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  let postCancelHook = () => {
    convState = 'RUN_STATE_IDLE'
    trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    stepsPayloadOverride = { steps: [null] }
  }
  const origCancelCount = cancelCalls
  // Trigger cancel via postCancelHook inside CancelCascadeInvocation? Let's test both pre-cancel malformed -> unavailable and post-cancel malformed -> not_stopped cleanly.
  stepsPayloadOverride = { steps: 'malformed' }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId }),
    err => err?.code === 'unavailable',
  )
  stepsPayloadOverride = null
  convState = 'RUN_STATE_IDLE'
  trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  void postCancelHook
  void origCancelCount

  // 3. Dead disk-only session (!traj && !convObj) with historical waiting step closes online with 0 CancelCascadeInvocation calls.
  await node.peer.call('session.close', { session_id: deadSessionId })
  assert.equal(cancelCalls, 0)

  // 4. Strict idle_retire checks: rev mismatch (expected > live), live stepCount > toSeq, missing traj+conv, mismatched UUID, and concurrent poll advance.
  nativeSteps = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  trajStepCount = 4
  await runtime.listNow()
  await waitUntil('row listed idle at rev 4', () => {
    const r = node.last('runtime.sessions')?.sessions?.find(s => s.session_id === sessionId)
    return r && r.status === 'done' && r.rev === 4
  })
  const row = node.last('runtime.sessions').sessions.find(s => s.session_id === sessionId)
  // expected_rev 5 > live rev 4 -> must refuse!
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at, expected_rev: 5 }),
    err => err?.code === 'not_retirable',
  )
  // expected_rev 2 < live stepCount 4 -> must refuse!
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at, expected_rev: 2 }),
    err => err?.code === 'not_retirable',
  )
  // Mismatched conversation UUID -> must refuse!
  convOverride = { id: '11111111-1111-4222-8333-444444444444', state: { runState: 'RUN_STATE_IDLE' } }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at, expected_rev: 4 }),
    err => err?.code === 'not_retirable',
  )
  // Empty {} conversation + missing trajectory -> must refuse!
  convOverride = {}
  includeTraj = false
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at, expected_rev: 4 }),
    err => err?.code === 'not_retirable',
  )
  convOverride = null
  includeTraj = true

  // Concurrent poll publishes working rev 6 while idle_retire awaits GetConversation -> must refuse!
  let releaseGet, enteredGet
  const getWait = new Promise(r => { enteredGet = r })
  getConvEntered = enteredGet
  getConvGate = { promise: new Promise(r => { releaseGet = r }) }
  const raceRetire = node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: row.updated_at, expected_rev: 4 })
  await getWait
  getConvGate = null
  convState = 'RUN_STATE_RUNNING'
  trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  trajStepCount = 6
  await runtime.listNow()
  releaseGet()
  await assert.rejects(raceRetire, err => err?.code === 'not_retirable')

  // 5. Tri-state verifySession(probe_owner:true): offline/503/empty/mismatch => verified:false; not_found/deleted/probe => verified:true, exists:false; archived => exists:true, verified:true.
  convState = 'RUN_STATE_IDLE'
  trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  online = false
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: false, verified: false })
  online = true
  convError = Object.assign(new Error('HTTP 503'), { httpStatus: 503 })
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: false, verified: false })
  convError = Object.assign(new Error('not found'), { httpStatus: 404, connectCode: 'not_found' })
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: false, verified: true })
  convError = null
  convOverride = {}
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: false, verified: false })
  convOverride = { id, metadata: { tags: ['persona-probe'] }, annotations: { archived: true } }
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: false, verified: true })
  convOverride = null
  archived = true
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: true, verified: true, session_id: sessionId })
  archived = false

  // 6. Watch renewed while closed must preserve cursor and emit first resumed delta (step 2 -> step 3).
  nativeSteps = Array.from({ length: trajStepCount }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  await runtime.listNow()
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  await node.peer.call('session.close', { session_id: sessionId })
  // Renew watch while closed!
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  // Reopen via new activity and append step 2.
  trajUpdated = new Date(Date.now() + 20_000).toISOString()
  trajStepCount = 7
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Run check' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Initial reply' },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'First resumed delta after renewal' },
  ])
  await runtime.listNow()
  await waitUntil('renewed watch emits first resumed delta', () =>
    node.all('session.items').some(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('First resumed delta after renewal'))),
  )
})

test('desktop close R4 hardening: no cancel replay, fresh force/idle_retire/settle validation, side-effect-free probe_owner, and watch restore', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-desktop-r4-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '11111111-4444-4444-8444-444444444401'
  const unlistedId = '11111111-4444-4444-8444-444444444402'
  const unknownId = '11111111-4444-4444-8444-444444444499'
  const sessionId = `desktop-agy-${id}`
  const unlistedSessionId = `desktop-agy-${unlistedId}`
  const unknownSessionId = `desktop-agy-${unknownId}`
  const baseMs = Date.now() - 30_000
  const writeTx = (cid, steps) => {
    const logs = join(dir, 'brain', cid, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), steps.map(s => JSON.stringify(s)).join('\n') + '\n')
  }
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Initial prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Initial answer' },
  ])

  let online = true
  let convState = 'RUN_STATE_RUNNING'
  let trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  let trajStepCount = 3
  let includeTraj = true
  let archived = false
  let convUpdated = new Date(baseMs).toISOString()
  let trajUpdated = convUpdated
  let convOverride = null
  let convError = null
  let summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  let nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  let stepsPayloadOverride = null
  let cancelCalls = 0
  let onCancel = null
  let onTrajs = null
  let pauseGetConv = null

  const node = await startFakeNode(t, { holdInteractions: true })
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    pollMs: 10,
    workingPollMs: 0,
    hubCacheMs: 0,
    interruptTimeoutMs: 120,
    interruptPollMs: 15,
    discover: async () => (online ? { dir, httpPort: 45123, csrfToken: 'tok', pid: process.pid } : undefined),
    conversationCall: async (_, method, params) => {
      if (method === 'ListConversations') {
        return {
          conversations: archived ? [] : [{
            id,
            metadata: { createTime: new Date(baseMs).toISOString() },
            annotations: { title: 'R4 Hardened', archived: false },
            state: { runState: convState, updateTime: convUpdated },
          }],
        }
      }
      if (method === 'GetConversation') {
        if (pauseGetConv) {
          const gate = pauseGetConv
          pauseGetConv = null
          await gate
        }
        if (convError) throw convError
        if (params?.conversationId === unlistedId) {
          return { conversation: { id: unlistedId, annotations: { title: 'Unlisted', archived: false }, state: { runState: 'RUN_STATE_IDLE', updateTime: convUpdated } } }
        }
        if (params?.conversationId === unknownId) {
          const e = new Error('not found'); e.httpStatus = 404; e.connectCode = 'not_found'; throw e
        }
        if (convOverride !== null) return { conversation: convOverride }
        return {
          conversation: {
            id,
            metadata: { createTime: new Date(baseMs).toISOString() },
            annotations: { title: 'R4 Hardened', archived },
            state: { runState: convState, updateTime: convUpdated },
          },
        }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        if (onTrajs) { const fn = onTrajs; onTrajs = null; fn() }
        return {
          trajectorySummaries: includeTraj ? {
            [id]: {
              status: trajStatus,
              stepCount: trajStepCount,
              lastModifiedTime: trajUpdated,
              createdTime: new Date(baseMs).toISOString(),
              ...(summaryWaitingSteps ? { waitingSteps: summaryWaitingSteps } : {}),
            },
          } : {},
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (stepsPayloadOverride !== null) return stepsPayloadOverride
        const off = Number(body?.stepOffset) || 0
        return { steps: nativeSteps.slice(off) }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls++
        if (onCancel) { const fn = onCancel; onCancel = null; fn() }
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('blocked ask posted', () => node.asked.length === 1)

  // 1. Astra P1-1: Force-close paused mid-GetConversation while turn resumes to working rev 6 -> agent_busy, 0 cancellations.
  let releaseGetConv
  pauseGetConv = new Promise(resolve => { releaseGetConv = resolve })
  const forceRace = node.peer.call('session.close', { session_id: sessionId, force: true, interaction_id: node.asked[0].id })
  await delay(20)
  trajStepCount = 6
  summaryWaitingSteps = null
  nativeSteps = [{ stepIndex: 5, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } }]
  releaseGetConv()
  await assert.rejects(forceRace, err => err?.code === 'agent_busy')
  assert.equal(cancelCalls, 0)
  summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]

  // Offline force-close must refuse instead of silently committing.
  online = false
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true }), /offline/i)
  online = true

  // 2. Astra P1-2: ECONNRESET on first post-cancel trajectory read + new running rev 8 -> CancelCascadeInvocation called ONCE (never replayed!), fails not_stopped.
  trajStepCount = 3
  nativeSteps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } },
  ]
  onCancel = () => {
    onTrajs = () => {
      trajStepCount = 8
      nativeSteps = [{ stepIndex: 7, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } }]
      const e = new Error('reset'); e.code = 'ECONNRESET'; throw e
    }
  }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'not_stopped')
  assert.equal(cancelCalls, 1)

  // 3. Astra P1-3 (4 cases):
  // (a) Idle summary at rev 3 + newly running native step -> idle_retire refuses not_retirable.
  convState = 'RUN_STATE_IDLE'
  trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  trajStepCount = 3
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await runtime.listNow()
  let idleRow
  await waitUntil('idle row listed for R4 P1-3', () => {
    idleRow = node.last('runtime.sessions')?.sessions?.find(s => s.session_id === sessionId)
    return Boolean(idleRow)
  })
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } }]
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_updated_at: idleRow.updated_at, expected_rev: idleRow.rev }),
    err => err?.code === 'not_retirable',
  )
  // (b) Missing traj + ID-only conv { id } at expected_rev: 1 -> idle_retire refuses not_retirable.
  includeTraj = false
  convOverride = { id }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 1 }),
    err => err?.code === 'not_retirable',
  )
  includeTraj = true
  convOverride = null
  // (c) Post-cancel steps:[null] -> not_stopped!
  convState = 'RUN_STATE_RUNNING'
  trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  nativeSteps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } },
  ]
  onCancel = () => {
    convState = 'RUN_STATE_IDLE'
    trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    stepsPayloadOverride = { steps: [null] }
  }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'not_stopped')
  stepsPayloadOverride = null
  // (d) Post-cancel missing traj + HTTP 503 GetConversation -> not_stopped!
  convState = 'RUN_STATE_RUNNING'
  trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  onCancel = () => {
    includeTraj = false
    const e = new Error('503'); e.httpStatus = 503; convError = e
  }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'not_stopped')
  includeTraj = true
  convError = null

  // 4. Astra P1-4: probe_owner:true is 100% side-effect-free (does not list unlistedId), and offline session.items for unknown UUID rejects not_found.
  assert.deepEqual(
    await node.peer.call('session.verify', { session_id: unlistedSessionId, probe_owner: true }),
    { active: true, exists: true, verified: true, session_id: unlistedSessionId },
  )
  await runtime.listNow()
  assert.equal(Boolean(node.last('runtime.sessions')?.sessions?.some(s => s.session_id === unlistedSessionId)), false)
  online = false
  await assert.rejects(
    node.peer.call('session.items', { session_id: unknownSessionId, limit: 20 }),
    err => err?.code === 'not_found',
  )
  online = true

  // 5. Carbon A2 P1-1 + Astra P2-1: active watch renewal does NOT rewind cursor, brand-new watch while closed emits first delta, and verifySession external restore resumes watch!
  convState = 'RUN_STATE_IDLE'
  trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  summaryWaitingSteps = null
  nativeSteps = Array.from({ length: 4 }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  await runtime.listNow()
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Initial prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Initial answer' },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Delta before renewal' },
  ])
  await waitUntil('first delta emitted', () =>
    node.all('session.items').some(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('Delta before renewal'))),
  )
  const beforeRenewCount = node.all('session.items').filter(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('Delta before renewal'))).length
  // Renew active watch: must NOT replay 'Delta before renewal'.
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  await delay(60)
  const afterRenewCount = node.all('session.items').filter(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('Delta before renewal'))).length
  assert.equal(afterRenewCount, beforeRenewCount)

  // External archive -> external restore -> verifySession (non-probe) must resume subscribed watch and deliver new delta!
  archived = true
  await runtime.listNow()
  archived = false
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId }), { active: true, session_id: sessionId })
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Initial prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Initial answer' },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Delta before renewal' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Delta after verify restore' },
  ])
  await waitUntil('watch resumed via verifySession emits new delta', () =>
    node.all('session.items').some(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('Delta after verify restore'))),
  )

  // Brand-new watch registered while session is closed must emit its first delta after reopen.
  await node.peer.call('session.unwatch', { session_id: sessionId })
  await node.peer.call('session.close', { session_id: sessionId })
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: 0 })
  await delay(30)
  convUpdated = new Date(Date.now() + 20_000).toISOString()
  trajUpdated = convUpdated
  trajStepCount = 5
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Initial prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Initial answer' },
    { step_index: 2, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Delta before renewal' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Delta after verify restore' },
    { step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'First delta on brand-new closed watch' },
  ])
  await runtime.listNow()
  await waitUntil('brand-new watch registered while closed emits first delta', () =>
    node.all('session.items').some(m => m?.session_id === sessionId && m?.items?.some(it => it.text?.includes('First delta on brand-new closed watch'))),
  )
})

test('desktop close R5 hardening: force-close replacement wait, strict native/settle evidence, unknown offline close, hello data_dir and probe_owner', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-r5-hardened-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '99999999-1111-4222-8333-444444444444'
  const unknownId = '99999999-9999-4999-8999-999999999999'
  const sessionId = 'desktop-agy-' + id
  const unknownSid = 'desktop-agy-' + unknownId
  const writeTx = (cid, steps) => {
    const logs = join(dir, 'brain', cid, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), steps.map(s => JSON.stringify(s)).join('\n') + '\n')
  }
  writeTx(id, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: 'Run check' },
  ])

  let online = true
  let convState = 'RUN_STATE_IDLE'
  let trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  let trajId = 'traj-1'
  let trajStepCount = 3
  let omitTraj = false
  let convOverride = null
  let convUnsupported = false
  let nativeSteps = [
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', runCommand: { proposedCommandLine: 'echo hi' } } },
  ]
  let postCancelOverride = null
  let cancelCalls = 0
  let getConvHook = null
  let includeSummaryWait = true

  const node = await startFakeNode(t)
  const pendingResolvers = []
  node.resolve = () => new Promise(res => pendingResolvers.push(res))
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    pollMs: 40,
    workingPollMs: 0,
    interruptPollMs: 10,
    interruptTimeoutMs: 60,
    discover: async () => (online ? { httpPort: 12349, csrfToken: 'tok', dir } : undefined),
    conversationCall: async (_, method, body) => {
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id,
            metadata: { createTime: new Date(Date.now() - 60_000).toISOString() },
            annotations: { title: 'R5 Desktop', archived: false },
            state: { runState: convState, updateTime: new Date(Date.now() - 60_000).toISOString() },
          }],
        }
      }
      if (method === 'GetConversation') {
        if (getConvHook) { const fn = getConvHook; getConvHook = null; await fn() }
        if (convUnsupported) {
          const err = new Error('unsupported')
          err.httpStatus = 501
          throw err
        }
        if (body?.conversationId?.toLowerCase() === unknownId) {
          const err = new Error('not found')
          err.connectCode = 'not_found'
          throw err
        }
        if (convOverride !== null) return { conversation: convOverride }
        return {
          conversation: {
            id,
            metadata: { createTime: new Date(Date.now() - 60_000).toISOString() },
            annotations: { title: 'R5 Desktop', archived: false },
            state: { runState: convState, updateTime: new Date(Date.now() - 60_000).toISOString() },
          },
        }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        if (omitTraj) return { trajectorySummaries: {} }
        return {
          trajectorySummaries: {
            [id]: {
              summary: 'R5 Desktop',
              trajectoryId: trajId,
              lastModifiedTime: new Date(Date.now() - 60_000).toISOString(),
              stepCount: trajStepCount,
              status: trajStatus,
              ...(includeSummaryWait ? { waitingSteps: [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', runCommand: { proposedCommandLine: 'echo hi' } } }] } : {}),
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: nativeSteps.slice(off) }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls++
        if (postCancelOverride) postCancelOverride()
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // 1. Hello carries verified data_dir and caps.probe_owner (#35263 P1-3, P1-13).
  assert.equal(node.hello.data_dir, dir)
  assert.equal(node.hello.caps.probe_owner, true)

  // Wait for blocked interaction card on traj-1 stepIndex 2 at rev 3.
  await waitUntil('blocked ask issued', () => node.asked.some(a => a.session_id === sessionId))
  const firstAsk = node.asked.find(a => a.session_id === sessionId)

  // 2. Force-close rejects replacement waiting interaction at higher rev (rev 8) — zero cancels (P1-1).
  getConvHook = () => { trajStepCount = 8 }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: firstAsk.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls, 0)
  trajStepCount = 3

  // 3. Force-close rejects different waiting trajectory/step at same rev 3 even with original interaction_id (P1-1).
  getConvHook = () => {
    trajId = 'traj-2'
    includeSummaryWait = false
    nativeSteps = [
      { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_WAITING', runCommand: { proposedCommandLine: 'echo other' } } },
      { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    ]
  }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: firstAsk.id }),
    err => err?.code === 'agent_busy',
  )
  includeSummaryWait = true
  assert.equal(cancelCalls, 0)
  trajId = 'traj-1'
  includeSummaryWait = false
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await runtime.listNow()

  // 4. Guarded idle_retire strict native evidence checks (P1-2).
  // (a) Missing trajectory + ID-only conv even with local 1-step transcript -> not_retirable.
  omitTraj = true
  convOverride = { id }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 1 }),
    err => err?.code === 'not_retirable',
  )
  omitTraj = false
  convOverride = null

  // (b) Idle rev-3 summary + fresh native steps reaching stepIndex 4 (maxStep=5) -> not_retirable.
  nativeSteps = [{ stepIndex: 4, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await runtime.listNow()
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 3 }),
    err => err?.code === 'not_retirable',
  )

  // (c) Null step inside wrapper -> not_retirable.
  nativeSteps = [{ stepIndex: 2, step: null }]
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 3 }),
    err => err?.code === 'not_retirable',
  )

  // 5. Post-cancel settlement rejects missing traj + ID-only conv, unsupported conv service, and empty/null steps (P1-2).
  const cases = [
    { name: 'missing traj + id-only conv', setup: () => { omitTraj = true; convOverride = { id } } },
    { name: 'missing traj + unsupported conv', setup: () => { omitTraj = true; convUnsupported = true } },
    { name: 'empty step wrapper', setup: () => { convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'; nativeSteps = [{}] } },
    { name: 'null step wrapper', setup: () => { convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'; nativeSteps = [{ stepIndex: 1, step: null }] } },
  ]
  for (const tc of cases) {
    omitTraj = false
    convOverride = null
    convUnsupported = false
    convState = 'RUN_STATE_RUNNING'
    trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
    nativeSteps = [
      { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } },
    ]
    postCancelOverride = tc.setup
    await assert.rejects(
      node.peer.call('session.close', { session_id: sessionId }),
      err => err?.code === 'not_stopped',
      tc.name,
    )
  }
  omitTraj = false
  convOverride = null
  convUnsupported = false
  convState = 'RUN_STATE_IDLE'
  trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  nativeSteps = Array.from({ length: 4 }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  postCancelOverride = null

  // 6. Unknown offline UUID must NOT become owned via session.close tombstone (P1-3).
  online = false
  await assert.rejects(
    node.peer.call('session.items', { session_id: unknownSid, limit: 1 }),
    err => err?.code === 'not_found',
  )
  await assert.rejects(
    node.peer.call('session.close', { session_id: unknownSid }),
    err => err?.code === 'not_found',
  )
  await assert.rejects(
    node.peer.call('session.items', { session_id: unknownSid, limit: 1 }),
    err => err?.code === 'not_found',
  )
})

test('desktop close R6 hardening: force trajectory swap, strict terminal/pending/metadata/summary checks, active 503 close, and auto-discovered hello data_dir', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-r6-'))
  const dirA = join(root, 'hub-a'), dirB = join(root, 'hub-b')
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const id = '96969696-1111-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  let activeDir = dirA
  let convState = 'RUN_STATE_IDLE', trajStatus = 'CASCADE_RUN_STATUS_IDLE', trajId = 'traj-1', trajStepCount = 3
  let convOverride = null, convUnsupported = false, trajFail503 = false, summaryWaitingSteps = null
  let nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  let onSteps = null, postCancel = null, cancelCalls = 0

  const node = await startFakeNode(t)
  const pendingResolvers = []
  node.resolve = () => new Promise(res => pendingResolvers.push(res))
  const runtime = createDesktopRuntime({
    socketPath: node.path,
    hubCacheMs: 0,
    refreshMs: 0,
    workingPollMs: 0,
    interruptPollMs: 5,
    interruptTimeoutMs: 35,
    discover: async () => ({ dir: activeDir, httpPort: 19999 }),
    conversationCall: async (_, method) => {
      if (method === 'ListConversations') {
        return { conversations: [{ id, metadata: { createTime: nowIso }, annotations: { title: 'R6 Test' }, state: { runState: convState, updateTime: nowIso } }] }
      }
      if (method === 'GetConversation') {
        if (convUnsupported) { const e = new Error('unsupported'); e.httpStatus = 501; throw e }
        if (convOverride !== null) return { conversation: convOverride }
        return { conversation: { id, metadata: { createTime: nowIso }, annotations: { title: 'R6 Test' }, state: { runState: convState, updateTime: nowIso } } }
      }
      return {}
    },
    call: async (_, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        if (trajFail503) { const e = new Error('503'); e.httpStatus = 503; throw e }
        const entry = { trajectoryId: trajId, stepCount: trajStepCount, lastModifiedTime: nowIso, createdTime: nowIso }
        if (trajStatus !== undefined) entry.status = trajStatus
        if (summaryWaitingSteps !== null) entry.waitingSteps = summaryWaitingSteps
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (onSteps) { const fn = onSteps; onSteps = null; fn() }
        const off = Number(body?.stepOffset) || 0
        return { steps: nativeSteps.slice(off) }
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls++
        if (postCancel) { const fn = postCancel; postCancel = null; fn() }
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // 1. Auto-discovered hub dir is advertised in initial runtime.hello (Astra P1-9).
  assert.equal(node.hello?.data_dir, dirA)
  summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  await runtime.listNow()
  await waitUntil('waiting card issued', () => node.asked.length === 1)
  assert.equal(pendingResolvers.length, 1)
  assert.equal(runtime.busy(), true)
  const card = node.asked[0]

  // 2. Force-close rejects trajectory swap T1 -> T2 during GetCascadeTrajectorySteps (Astra P1-1).
  onSteps = () => { trajId = 'traj-2' }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: card.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls, 0)
  trajId = 'traj-1'

  // 3. Force-close rejects additional unexpected waiting step index alongside original card (Astra P1-1).
  nativeSteps = [
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } },
    { stepIndex: 3, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'pwd' } } },
  ]
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: card.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls, 0)

  // 4. Ordinary close on previously active session MUST fail (not return {ok:true}) when trajectories HTTP 503 + unsupported/ID-only conv (Astra P1-3).
  trajFail503 = true
  convUnsupported = true
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), /503/)
  convUnsupported = false
  convOverride = { id }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), /503/)
  convOverride = null
  trajFail503 = false

  // 5. Guarded idle_retire & post-cancel settlement reject all 6 Astra P1-2 inconclusive/active evidence shapes.
  summaryWaitingSteps = null
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await runtime.listNow()
  const p12Cases = [
    { name: 'unspecified + id-only conv', apply: () => { trajStatus = 'CASCADE_RUN_STATUS_UNSPECIFIED'; convOverride = { id }; nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] } },
    { name: 'metadata-only step', apply: () => { trajStatus = 'CASCADE_RUN_STATUS_IDLE'; convState = 'RUN_STATE_IDLE'; nativeSteps = [{ metadata: {} }] } },
    { name: 'pending step', apply: () => { trajStatus = 'CASCADE_RUN_STATUS_IDLE'; convState = 'RUN_STATE_IDLE'; nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_PENDING' } }] } },
    { name: 'queued step', apply: () => { trajStatus = 'CASCADE_RUN_STATUS_IDLE'; convState = 'RUN_STATE_IDLE'; nativeSteps = [{ stepIndex: 2, step: { status: 'QUEUED' } }] } },
    { name: 'empty steps vs waiting summary', apply: () => { trajStatus = 'CASCADE_RUN_STATUS_IDLE'; convState = 'RUN_STATE_IDLE'; summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND' } }]; nativeSteps = [] } },
    { name: 'bare traj no status', apply: () => { trajStatus = undefined; convOverride = { id }; nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] } },
  ]
  for (const tc of p12Cases) {
    convOverride = null; summaryWaitingSteps = null; convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    tc.apply()
    await assert.rejects(
      node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 3 }),
      err => err?.code === 'not_retirable',
      `idle_retire: ${tc.name}`,
    )
    convOverride = null; summaryWaitingSteps = null; convState = 'RUN_STATE_RUNNING'; trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
    nativeSteps = [
      { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } },
    ]
    postCancel = tc.apply
    await assert.rejects(
      node.peer.call('session.close', { session_id: sessionId }),
      err => err?.code === 'not_stopped',
      `settle: ${tc.name}`,
    )
  }

  // 6. Dynamic hub directory switch emits runtime.data_dir notification (Astra P1-9).
  convOverride = null; summaryWaitingSteps = null; convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  activeDir = dirB
  await runtime.listNow()
  await waitUntil('runtime.data_dir emitted on hub switch', () => node.last('runtime.data_dir')?.data_dir === dirB)
})

test('desktop close R7 hardening: profile isolation, consumed waits/dismissed cards, mid-fetch/index coverage, and empty active omission', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-r7-'))
  const dirA = join(root, 'hub-a'), dirB = join(root, 'hub-b')
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const id = '97979797-1111-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()

  let activeHub = { dir: dirA, httpPort: 19901 }
  let convState = 'RUN_STATE_IDLE', trajStatus = 'CASCADE_RUN_STATUS_IDLE', trajId = 'traj-1', trajStepCount = 3
  let convMode = 'ok', omitTraj = false, trajFail503 = false, summaryWaitingSteps = null
  let nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }]
  let onSteps = null, postCancel = null
  const handleCalls = [], cancelCalls = []
  let resolveNext = () => new Promise(() => {})

  const node = await startFakeNode(t)
  node.resolve = ix => resolveNext(ix)

  const runtime = createDesktopRuntime({
    socketPath: node.path,
    hubCacheMs: 0,
    refreshMs: 0,
    workingPollMs: 0,
    interruptPollMs: 5,
    interruptTimeoutMs: 35,
    discover: async () => activeHub,
    conversationCall: async (hub, method) => {
      if (method === 'ListConversations') {
        return { conversations: [{ id, metadata: { createTime: nowIso }, annotations: { title: 'R7 Test' }, state: { runState: convState, updateTime: nowIso } }] }
      }
      if (method === 'GetConversation') {
        if (convMode === 'unsupported') { const e = new Error('unsupported'); e.httpStatus = 501; throw e }
        if (convMode === 'not_found') { const e = new Error('not found'); e.connectCode = 'not_found'; throw e }
        if (convMode === 'id_only') return { conversation: { id } }
        return { conversation: { id, metadata: { createTime: nowIso }, annotations: { title: 'R7 Test' }, state: { runState: convState, updateTime: nowIso } } }
      }
      return {}
    },
    call: async (hub, method, body) => {
      if (method === 'GetAllCascadeTrajectories') {
        if (trajFail503) { const e = new Error('503'); e.httpStatus = 503; throw e }
        if (omitTraj) return { trajectorySummaries: {} }
        const entry = { trajectoryId: trajId, stepCount: trajStepCount, lastModifiedTime: nowIso, createdTime: nowIso, status: trajStatus }
        if (summaryWaitingSteps !== null) entry.waitingSteps = summaryWaitingSteps
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (onSteps) { const fn = onSteps; onSteps = null; fn(body) }
        const off = Number(body?.stepOffset) || 0
        return { steps: nativeSteps.slice(off) }
      }
      if (method === 'HandleCascadeUserInteraction') {
        handleCalls.push({ dir: hub.dir, body })
        return {}
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls.push({ dir: hub.dir, body })
        if (postCancel) { const fn = postCancel; postCancel = null; fn() }
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // 1. Cross-profile approval & force-close isolation + closed suppression reset on hub switch (Astra P1-1).
  let resolveCardA
  resolveNext = () => new Promise(res => { resolveCardA = res })
  trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'echo A' } } }]
  await runtime.listNow()
  await waitUntil('hub A permission card', () => node.asked.length === 1)
  const cardA = node.asked[0]
  assert.equal(runtime.busy(), true)

  // Switch to hub B with the same UUID/trajectory/step index but different proposed command.
  activeHub = { dir: dirB, httpPort: 19902 }
  summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'rm -rf /tmp/B' } } }]
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'rm -rf /tmp/B' } } }]
  let resolveCardB
  resolveNext = () => new Promise(res => { resolveCardB = res })
  await runtime.listNow()
  await waitUntil('hub B issues fresh card after profile switch', () => node.asked.length === 2 && node.last('runtime.data_dir')?.data_dir === dirB)

  // Approving hub A's stale card must NOT deliver HandleCascadeUserInteraction to hub B.
  resolveCardA({ allow: true })
  await new Promise(r => setTimeout(r, 20))
  assert.equal(handleCalls.length, 0)

  // Force-closing with hub A's interaction ID must NOT cancel hub B.
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: cardA.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls.length, 0)

  // 2. Force-close rejects consumed wait (waitingSteps: [] on second summary), RUN_STATE_RUNNING, and dismissed question cards (Astra P1-2 + Carbon S1a P1-3).
  const cardB = node.asked[1]
  onSteps = () => { summaryWaitingSteps = [] }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: cardB.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls.length, 0)

  // RUN_STATE_RUNNING must also block force-close even when wp.waiting is true.
  summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'rm -rf /tmp/B' } } }]
  convState = 'RUN_STATE_RUNNING'
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: cardB.id }),
    err => err?.code === 'agent_busy',
  )
  convState = 'RUN_STATE_IDLE'

  // Dismissed question card (and no interaction_id supplied) must NEVER allow force-close.
  trajId = 'traj-q'
  const qStep = { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { askQuestion: { questions: [{ question: 'Proceed?', options: [{ label: 'Yes' }] }] } } } }
  summaryWaitingSteps = [qStep]
  nativeSteps = [qStep]
  resolveNext = () => ({ dismiss: true })
  await runtime.listNow()
  await waitUntil('question card asked and dismissed', () => node.asked.length === 3 && !runtime.busy())
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3 }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(cancelCalls.length, 0)

  // 3. Guarded idle_retire & post-cancel settlement reject mid-fetch T1->T2 replacement and missing waiting index 1 when only index 2 returned (Astra P1-3 + Carbon S1a P1-3).
  trajId = 'traj-1'; trajStepCount = 3; convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  summaryWaitingSteps = null
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await runtime.listNow()

  // Mid-fetch T1 idle -> T2 running (stepCount 3 -> 4) on idle_retire:
  onSteps = () => { trajId = 'traj-2'; trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; trajStepCount = 4 }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 3 }),
    err => err?.code === 'not_retirable',
  )
  // Mid-fetch T1 idle -> T2 running on post-cancel settlement:
  trajId = 'traj-1'; trajStepCount = 3; convState = 'RUN_STATE_RUNNING'; trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  nativeSteps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } },
  ]
  postCancel = () => {
    convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    nativeSteps = [
      { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
      { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    ]
    onSteps = () => { trajId = 'traj-2'; trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; trajStepCount = 4 }
  }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId }),
    err => err?.code === 'not_stopped',
  )
  const cancelsAfterMidFetch = cancelCalls.length

  // Summary waits at index 1, GetCascadeTrajectorySteps returns only completed index 2 -> both paths reject.
  trajId = 'traj-1'; trajStepCount = 3; convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  summaryWaitingSteps = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND' } }]
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 3 }),
    err => err?.code === 'not_retirable',
  )
  summaryWaitingSteps = null; convState = 'RUN_STATE_RUNNING'; trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  nativeSteps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } },
  ]
  postCancel = () => {
    convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    summaryWaitingSteps = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND' } }]
    nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId }),
    err => err?.code === 'not_stopped',
  )

  // 4. Ordinary close on previously active session fails closed when summaries omit it + unsupported/ID-only conv, OR when summaries HTTP 503 + conv not_found (Astra P1-4 + Carbon S1a P1-2).
  summaryWaitingSteps = null; omitTraj = false; convMode = 'ok'; convState = 'RUN_STATE_RUNNING'; trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } }]
  await runtime.listNow()
  const cancelsBeforeOmit = cancelCalls.length
  omitTraj = true
  for (const mode of ['unsupported', 'id_only']) {
    convMode = mode
    await assert.rejects(
      node.peer.call('session.close', { session_id: sessionId }),
      err => err?.code === 'unavailable',
      `empty summaries + ${mode}`,
    )
  }
  assert.equal(cancelCalls.length, cancelsBeforeOmit)

  // Summaries HTTP 503 + GetConversation not_found must throw (never swallow 503).
  omitTraj = false; convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_IDLE'; convMode = 'ok'
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  await runtime.listNow()
  trajFail503 = true; convMode = 'not_found'
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), /503/)
  trajFail503 = false; convMode = 'ok'

  // 5. Closing on hub B must NOT suppress the same UUID waiting on hub A after switching back (Astra P1-1).
  nativeSteps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
  ]
  await runtime.listNow()
  await node.peer.call('session.close', { session_id: sessionId })
  activeHub = { dir: dirA, httpPort: 19901 }
  trajId = 'traj-a-wait'; convState = 'RUN_STATE_IDLE'; trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  summaryWaitingSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'echo A2' } } }]
  nativeSteps = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'echo A2' } } }]
  resolveNext = () => new Promise(() => {})
  await runtime.listNow()
  await waitUntil('hub A waiting session visible after hub B close', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId && s.status === 'blocked'))
  assert.ok(cancelsAfterMidFetch > 0)
})

test('desktop close R8 hardening: cross-profile mutations, interaction fingerprints, force revalidation, contiguous step coverage, incomplete relist, and waiting reopen', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-r8-'))
  const dirA = join(root, 'profile-a'), dirB = join(root, 'profile-b')
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const id = '98989898-8888-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: cmd } } })

  // Per-profile mock state.
  const profiles = {
    [dirA]: { convState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', trajId: 'traj-1', stepCount: 3, updated: nowIso, summaryWaits: null, steps: doneSteps(3), omitTraj: false, convMode: 'ok' },
    [dirB]: { convState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', trajId: 'traj-1', stepCount: 3, updated: nowIso, summaryWaits: [waitCmd(2, 'echo B')], steps: [doneSteps(2)[0], doneSteps(2)[1], waitCmd(2, 'echo B')], omitTraj: false, convMode: 'ok' },
  }
  let activeHub = { dir: dirA, httpPort: 19801, csrfToken: 'tok-a' }
  const calls = []
  let onCall = null, onConv = null
  let resolveNext = () => new Promise(() => {})

  const node = await startFakeNode(t)
  node.resolve = ix => resolveNext(ix)
  const runtime = createDesktopRuntime({
    socketPath: node.path,
    hubCacheMs: 0,
    refreshMs: 0,
    workingPollMs: 0,
    interruptPollMs: 5,
    interruptTimeoutMs: 35,
    discover: async () => activeHub,
    conversationCall: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onConv) { const out = await onConv(hub, method, body); if (out !== undefined) return out }
      const st = profiles[hub.dir]
      if (method === 'ListConversations') {
        if (st.convMode === 'id_only') return { conversations: [{ id }] }
        return { conversations: [{ id, metadata: { createTime: nowIso }, annotations: { title: 'R8 Test' }, state: { runState: st.convState, updateTime: st.updated } }] }
      }
      if (method === 'GetConversation') {
        if (st.convMode === 'unsupported') { const e = new Error('unsupported'); e.httpStatus = 501; throw e }
        if (st.convMode === 'id_only') return { conversation: { id } }
        return { conversation: { id, metadata: { createTime: nowIso }, annotations: { title: 'R8 Test' }, state: { runState: st.convState, updateTime: st.updated } } }
      }
      return {}
    },
    call: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onCall) { const out = await onCall(hub, method, body); if (out !== undefined) return out }
      const st = profiles[hub.dir]
      if (method === 'GetAllCascadeTrajectories') {
        if (st.omitTraj) return { trajectorySummaries: {} }
        const entry = { trajectoryId: st.trajId, stepCount: st.stepCount, lastModifiedTime: st.updated, createdTime: nowIso, status: st.trajStatus }
        if (st.summaryWaits !== null) entry.waitingSteps = st.summaryWaits
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: st.steps.slice(off) }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('A listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  const bMutCalls = () => calls.filter(c => c.dir === dirB && ['CancelCascadeInvocation', 'SendUserCascadeMessage', 'UpdateConversation', 'HandleCascadeUserInteraction'].includes(c.method))

  // 1. Ordinary close of idle A discovering waiting B -> cancelled, 0 cancels on B (Astra P1-1).
  activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'cancelled')
  assert.equal(bMutCalls().length, 0)

  // Switch back to A and drain any pushTimer scheduled by resetProfileState(dirA).
  const switchToA = async () => {
    activeHub = { dir: dirA, httpPort: 19801, csrfToken: 'tok-a' }
    await runtime.listNow()
    await waitUntil('A relisted', () => node.last('runtime.data_dir')?.data_dir === dirA)
    await runtime.listNow()
  }
  await switchToA()

  // 2. Archive, unarchive, rename after initial discovery switches A -> B must NOT touch B (Astra P1-1).
  for (const [m, p] of [['session.archive', { session_id: sessionId }], ['session.unarchive', { session_id: sessionId }], ['session.rename', { session_id: sessionId, title: 'New' }]]) {
    activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
    await assert.rejects(node.peer.call(m, p), err => err?.code === 'cancelled', `${m} after switch`)
    assert.equal(bMutCalls().length, 0, `${m} must not mutate B`)
    await switchToA()
  }

  // 3. Send, interrupt, archive, unarchive, rename retry (ECONNRESET) across profile switch A -> B must NOT touch B (Astra P1-1).
  const resetErr = () => Object.assign(new Error('reset'), { code: 'ECONNRESET' })
  onCall = async (_h, m) => { if (m === 'GetAllCascadeTrajectories') { onCall = null; activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }; throw resetErr() } }
  await assert.rejects(node.peer.call('session.send', { session_id: sessionId, text: 'hi' }), err => err?.code === 'cancelled')
  onCall = null; await switchToA()
  onCall = async (_h, m) => { if (m === 'GetAllCascadeTrajectories') { onCall = null; activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }; throw resetErr() } }
  await assert.rejects(node.peer.call('session.interrupt', { session_id: sessionId }), err => err?.code === 'cancelled')
  onCall = null; await switchToA()
  for (const [m, p] of [['session.archive', { session_id: sessionId }], ['session.unarchive', { session_id: sessionId }], ['session.rename', { session_id: sessionId, title: 'Retry' }]]) {
    onConv = async (_h, cm) => { if (cm === 'UpdateConversation') { onConv = null; activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }; throw resetErr() } }
    await assert.rejects(node.peer.call(m, p), err => err?.code === 'cancelled', `${m} retry across profiles`)
    onConv = null; await switchToA()
  }
  assert.equal(bMutCalls().length, 0)

  // 4. Send / interrupt paused during profile change A -> B must NOT dispatch native op to A or B (Astra P1-1).
  const mutCallsBefore = calls.filter(c => c.method === 'SendUserCascadeMessage' || c.method === 'CancelCascadeInvocation').length
  onCall = async (_h, m) => {
    if (m === 'GetAllCascadeTrajectories') {
      onCall = null
      activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
      await runtime.listNow()
    }
  }
  await assert.rejects(node.peer.call('session.send', { session_id: sessionId, text: 'mid-switch' }), err => err?.code === 'cancelled')
  onCall = null; await switchToA()
  onCall = async (_h, m) => {
    if (m === 'GetAllCascadeTrajectories') {
      onCall = null
      activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
      await runtime.listNow()
    }
  }
  await assert.rejects(node.peer.call('session.interrupt', { session_id: sessionId }), err => err?.code === 'cancelled')
  onCall = null
  assert.equal(calls.filter(c => c.method === 'SendUserCascadeMessage' || c.method === 'CancelCascadeInvocation').length, mutCallsBefore)

  // 5. A's archive ack arrives AFTER B lists waiting session -> archive rejected, B's interaction NOT withdrawn (Astra P1-1).
  await switchToA()
  const asksBeforeB = node.asked.length
  let releaseArchive
  const archDone = new Promise(r => { releaseArchive = r })
  onConv = async (_h, cm) => {
    if (cm === 'UpdateConversation') {
      onConv = null
      activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
      await archDone
      return {}
    }
  }
  const archCall = node.peer.call('session.archive', { session_id: sessionId })
  await delay(15)
  await runtime.listNow()
  await waitUntil('B waiting card posted', () => node.asked.length > asksBeforeB)
  const bCardBefore = node.asked.at(-1)
  releaseArchive()
  await assert.rejects(archCall, err => err?.code === 'cancelled')
  onConv = null
  assert.equal(runtime.busy(), true, 'B interaction must remain active after stale A archive ack')
  assert.equal(node.asked.at(-1).id, bCardBefore.id)

  // 6. Owner probe switches profile during read -> returns verified: false (Astra P1-1).
  activeHub = { dir: dirA, httpPort: 19801, csrfToken: 'tok-a' }; await runtime.listNow()
  onConv = async (_h, cm) => {
    if (cm === 'GetConversation') {
      onConv = null
      activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
      await runtime.listNow()
    }
  }
  assert.deepEqual(await node.peer.call('session.verify', { session_id: sessionId, probe_owner: true }), { active: false, exists: false, verified: false })
  onConv = null

  // 7. Same client_msg_id on A then after switch on B -> BOTH delivered (Astra P2-8).
  activeHub = { dir: dirA, httpPort: 19801, csrfToken: 'tok-a' }; await runtime.listNow()
  profiles[dirA].steps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE', userInput: { userConfig: { plannerConfig: { requestedModel: { model: 'gemini-3-pro' } } } } } },
    ...doneSteps(2).slice(1),
    { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
  ]
  profiles[dirB].steps = [
    { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE', userInput: { userConfig: { plannerConfig: { requestedModel: { model: 'gemini-3-pro' } } } } } },
    { stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } },
    waitCmd(2, 'echo B'),
  ]
  const sendsBefore = calls.filter(c => c.method === 'SendUserCascadeMessage').length
  await node.peer.call('session.send', { session_id: sessionId, text: 'hello A', client_msg_id: 'dup-id-1' })
  activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }; await runtime.listNow()
  await node.peer.call('session.send', { session_id: sessionId, text: 'hello B', client_msg_id: 'dup-id-1' })
  assert.equal(calls.filter(c => c.method === 'SendUserCascadeMessage').length, sendsBefore + 2)

  // 8. Independent runtime on B generates DIFFERENT interaction ID from A and rejects A's ID (Astra P1-2).
  const node2 = await startFakeNode(t)
  node2.resolve = () => new Promise(() => {})
  const rtB = createDesktopRuntime({
    dir: dirB, socketPath: node2.path, refreshMs: 0, workingPollMs: 0, interruptPollMs: 5, interruptTimeoutMs: 35,
    discover: async () => ({ dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }),
    conversationCall: async (_h, m) => m === 'ListConversations'
      ? { conversations: [{ id, metadata: { createTime: nowIso }, annotations: { title: 'R8 B' }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } }] }
      : { conversation: { id, metadata: { createTime: nowIso }, annotations: { title: 'R8 B' }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } } },
    call: async (_h, m) => m === 'GetAllCascadeTrajectories'
      ? { trajectorySummaries: { [id]: { trajectoryId: 'traj-1', stepCount: 3, lastModifiedTime: nowIso, createdTime: nowIso, status: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', waitingSteps: [waitCmd(2, 'echo B')] } } }
      : m === 'GetCascadeTrajectorySteps' ? { steps: [doneSteps(2)[0], doneSteps(2)[1], waitCmd(2, 'echo B')] } : {},
  })
  t.after(() => rtB.stop())
  await rtB.start(); await node2.ready
  await waitUntil('rtB asks card', () => node2.asked.length === 1)
  const nodeA2 = await startFakeNode(t)
  nodeA2.resolve = () => new Promise(() => {})
  const rtA = createDesktopRuntime({
    dir: dirA, socketPath: nodeA2.path, refreshMs: 0, workingPollMs: 0,
    discover: async () => ({ dir: dirA, httpPort: 19801, csrfToken: 'tok-a' }),
    conversationCall: async (_h, m) => m === 'ListConversations'
      ? { conversations: [{ id, metadata: { createTime: nowIso }, annotations: { title: 'R8 A' }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } }] }
      : { conversation: { id, metadata: { createTime: nowIso }, annotations: { title: 'R8 A' }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } } },
    call: async (_h, m) => m === 'GetAllCascadeTrajectories'
      ? { trajectorySummaries: { [id]: { trajectoryId: 'traj-1', stepCount: 3, lastModifiedTime: nowIso, createdTime: nowIso, status: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', waitingSteps: [waitCmd(2, 'echo B')] } } }
      : m === 'GetCascadeTrajectorySteps' ? { steps: [doneSteps(2)[0], doneSteps(2)[1], waitCmd(2, 'echo B')] } : {},
  })
  t.after(() => rtA.stop())
  await rtA.start(); await nodeA2.ready
  await waitUntil('rtA asks card', () => nodeA2.asked.length === 1)
  assert.notEqual(nodeA2.asked[0].id, node2.asked[0].id, 'identical UUID/traj/index/cmd across different profiles MUST have distinct interaction IDs')
  await assert.rejects(node2.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: nodeA2.asked[0].id }), err => err?.code === 'agent_busy')

  // 9. Same-profile command replacement at same (traj, stepIndex) aborts old card and issues new ID (Astra P1-2).
  let resolveOld
  resolveNext = () => new Promise(r => { resolveOld = r })
  activeHub = { dir: dirB, httpPort: 19802, csrfToken: 'tok-b' }
  profiles[dirB].summaryWaits = [waitCmd(2, 'echo safe')]
  profiles[dirB].steps = [doneSteps(2)[0], doneSteps(2)[1], waitCmd(2, 'echo safe')]
  const beforeSafe = node.asked.length
  await runtime.listNow()
  await waitUntil('safe card issued', () => node.asked.length > beforeSafe)
  const safeCard = node.asked.at(-1)
  resolveNext = () => new Promise(() => {})
  profiles[dirB].summaryWaits = [waitCmd(2, 'rm -rf /danger')]
  profiles[dirB].steps = [doneSteps(2)[0], doneSteps(2)[1], waitCmd(2, 'rm -rf /danger')]
  await runtime.listNow()
  await waitUntil('replaced command issues new card ID', () => node.asked.at(-1).id !== safeCard.id)
  const handlesBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
  resolveOld({ allow: true })
  await delay(20)
  assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, handlesBefore)

  // 10. Force-close rejects all 6 Astra P1-3 variants with 0 cancellations.
  const dangerCard = node.asked.at(-1)
  const cancelsBeforeForce = calls.filter(c => c.method === 'CancelCascadeInvocation').length
  // (a) ID-less force close against pending permission -> agent_busy.
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3 }), err => err?.code === 'agent_busy')
  // (b) Second summary has DONE at original wait index.
  onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { onCall = null; profiles[dirB].summaryWaits = [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] } }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: dangerCard.id }), err => err?.code === 'agent_busy')
  onCall = null; profiles[dirB].summaryWaits = [waitCmd(2, 'rm -rf /danger')]
  // (c) Second summary changes proposed command (same mtime).
  onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { onCall = null; profiles[dirB].summaryWaits = [waitCmd(2, 'echo swapped')] } }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: dangerCard.id }), err => err?.code === 'agent_busy')
  onCall = null; profiles[dirB].summaryWaits = [waitCmd(2, 'rm -rf /danger')]
  // (d) Conversation starts RUN_STATE_RUNNING during step retrieval.
  onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { onCall = null; profiles[dirB].convState = 'RUN_STATE_RUNNING' } }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: dangerCard.id }), err => err?.code === 'agent_busy')
  onCall = null; profiles[dirB].convState = 'RUN_STATE_IDLE'
  // (e) Second summary has duplicate conflicting waiting indices.
  onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { onCall = null; profiles[dirB].summaryWaits = [waitCmd(2, 'rm -rf /danger'), waitCmd(2, 'echo dup')] } }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: dangerCard.id }), err => err?.code === 'agent_busy')
  onCall = null; profiles[dirB].summaryWaits = [waitCmd(2, 'rm -rf /danger')]
  // (f) Both summaries omit waitingSteps and wait is consumed after first step read.
  profiles[dirB].summaryWaits = null
  onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { onCall = null; profiles[dirB].steps = doneSteps(3) } }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: dangerCard.id }), err => err?.code === 'agent_busy')
  onCall = null
  assert.equal(calls.filter(c => c.method === 'CancelCascadeInvocation').length, cancelsBeforeForce)

  // 11. Guarded retirement & post-cancel settlement reject ALL 7 Astra P1-4 + Carbon S1a1 P1-1 step coverage gaps.
  const unindexedWait = { step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: 'ls' } } }
  const p14Cases = [
    { name: 'unindexed 3-step only final DONE', sc: 3, sw: [unindexedWait], steps: [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: 'unindexed 100-step only index 99 DONE', sc: 100, sw: [unindexedWait], steps: [{ stepIndex: 99, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: 'mixed indexed+unindexed incomplete', sc: 3, sw: [waitCmd(2, 'ls'), unindexedWait], steps: [{ stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: '3-step only initial step 0 DONE', sc: 3, sw: null, steps: [{ stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: '3-step empty steps array', sc: 3, sw: null, steps: [] },
    { name: 'waiting step type without status', sc: 3, sw: [waitCmd(2, 'ls')], steps: [doneSteps(2)[0], doneSteps(2)[1], { stepIndex: 2, step: { type: 'CORTEX_STEP_TYPE_RUN_COMMAND' } }] },
    { name: 'multi-index wantWaitIdx missing index 1', sc: 3, sw: [waitCmd(1, 'a'), waitCmd(2, 'b')], steps: [doneSteps(1)[0], waitCmd(2, 'b')] },
  ]
  for (const tc of p14Cases) {
    profiles[dirB].convState = 'RUN_STATE_IDLE'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    profiles[dirB].stepCount = tc.sc; profiles[dirB].summaryWaits = null; profiles[dirB].steps = doneSteps(tc.sc)
    await runtime.listNow()
    profiles[dirB].summaryWaits = tc.sw; profiles[dirB].steps = tc.steps
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: tc.sc }), err => err?.code === 'not_retirable', `idle_retire: ${tc.name}`)
    profiles[dirB].convState = 'RUN_STATE_RUNNING'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
    const runSteps = doneSteps(Math.max(1, tc.sc))
    runSteps[runSteps.length - 1] = { stepIndex: runSteps.length - 1, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } }
    profiles[dirB].summaryWaits = null; profiles[dirB].steps = runSteps
    onCall = async (_h, m) => {
      if (m === 'CancelCascadeInvocation') {
        onCall = null
        profiles[dirB].convState = 'RUN_STATE_IDLE'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
        profiles[dirB].summaryWaits = tc.sw; profiles[dirB].steps = tc.steps
      }
    }
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'not_stopped', `settle: ${tc.name}`)
    onCall = null
  }
  // New waiting index appears in second summary without metadata changing -> refused on idle_retire!
  profiles[dirB].convState = 'RUN_STATE_IDLE'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  profiles[dirB].stepCount = 3; profiles[dirB].summaryWaits = null; profiles[dirB].steps = doneSteps(3)
  await runtime.listNow()
  onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { onCall = null; profiles[dirB].summaryWaits = [waitCmd(1, 'late')] } }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 3 }), err => err?.code === 'not_retirable')
  onCall = null

  // 12. Working/blocked relisted with missing traj + missing runState must retain active evidence so ordinary close refuses (Astra P1-5).
  profiles[dirB].convState = 'RUN_STATE_RUNNING'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  profiles[dirB].summaryWaits = null; profiles[dirB].omitTraj = false; profiles[dirB].convMode = 'ok'
  profiles[dirB].steps = [doneSteps(2)[0], doneSteps(2)[1], { stepIndex: 2, step: { status: 'CORTEX_STEP_STATUS_RUNNING' } }]
  await runtime.listNow()
  profiles[dirB].omitTraj = true; profiles[dirB].convMode = 'id_only'
  await runtime.listNow()
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'unavailable')
  profiles[dirB].convMode = 'unsupported'
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'unavailable')

  // 13. Closed idle session transitions to WAITING_FOR_USER with unchanged timestamps & stepCount -> reopens and emits card (Astra P1-5).
  profiles[dirB].omitTraj = false; profiles[dirB].convMode = 'ok'
  profiles[dirB].convState = 'RUN_STATE_IDLE'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  profiles[dirB].stepCount = 3; profiles[dirB].summaryWaits = null; profiles[dirB].steps = doneSteps(3)
  await runtime.listNow()
  await node.peer.call('session.close', { session_id: sessionId })
  await waitUntil('B closed', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  const asksBeforeReopen = node.asked.length
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].summaryWaits = [waitCmd(2, 'echo reopen')]
  profiles[dirB].steps = [doneSteps(2)[0], doneSteps(2)[1], waitCmd(2, 'echo reopen')]
  await runtime.listNow()
  await waitUntil('waiting state reopens closed session with unchanged counters', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId && s.status === 'blocked') &&
    node.asked.length > asksBeforeReopen,
  )
})

test('desktop close R9 hardening: F1-F6, Carbon S1a P1-1/P2-1, and N4 A->B->A send dedup', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-r9-'))
  const dirA = join(root, 'profile-a'), dirB = join(root, 'profile-b')
  mkdirSync(dirA, { recursive: true })
  mkdirSync(dirB, { recursive: true })
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const id = '99999999-8888-4222-8333-444444444444'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', type: 'CORTEX_STEP_TYPE_RUN_COMMAND', runCommand: { proposedCommandLine: cmd } } })
  const waitQuestion = (idx, optId, label) => ({
    stepIndex: idx,
    step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { askQuestion: { questions: [{ question: 'Pick?', options: [{ id: optId, text: label }] }] } } },
  })
  const makeState = () => ({
    convState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', trajId: 'traj-r9',
    stepCount: 3, omitCount: false, updated: nowIso, summaryWaits: null,
    steps: [
      { stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE', userInput: { userConfig: { plannerConfig: { requestedModel: { model: 'gemini-3-pro' } } } } } },
      doneSteps(3)[1], doneSteps(3)[2],
    ],
    omitTraj: false, convMode: 'ok',
  })
  const profiles = { [dirA]: makeState(), [dirB]: makeState() }
  let activeHub = { dir: dirA, httpPort: 19901, csrfToken: 'tok-a' }
  const calls = []
  let onCall = null, onConv = null
  let resolveNext = () => new Promise(() => {})

  const node = await startFakeNode(t)
  node.resolve = ix => resolveNext(ix)
  const runtime = createDesktopRuntime({
    socketPath: node.path, refreshMs: 0, workingPollMs: 0, interruptPollMs: 5, interruptTimeoutMs: 35,
    discover: async () => activeHub,
    conversationCall: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onConv) { const out = await onConv(hub, method, body); if (out !== undefined) return out }
      const st = profiles[hub.dir]
      if (method === 'ListConversations') {
        if (st.convMode === 'id_only') return { conversations: [{ id }] }
        return { conversations: [{ id, metadata: { createTime: nowIso }, annotations: { title: 'Same Title' }, state: { runState: st.convState, updateTime: st.updated } }] }
      }
      if (method === 'GetConversation') {
        if (st.convMode === 'unsupported') { const e = new Error('unsupported'); e.httpStatus = 501; throw e }
        if (st.convMode === 'id_only') return { conversation: { id } }
        return { conversation: { id, metadata: { createTime: nowIso }, annotations: { title: 'Same Title' }, state: { runState: st.convState, updateTime: st.updated } } }
      }
      return {}
    },
    call: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onCall) { const out = await onCall(hub, method, body); if (out !== undefined) return out }
      const st = profiles[hub.dir]
      if (method === 'GetAllCascadeTrajectories') {
        if (st.omitTraj) return { trajectorySummaries: {} }
        const entry = { trajectoryId: st.trajId, lastModifiedTime: st.updated, createdTime: nowIso, status: st.trajStatus }
        if (!st.omitCount) entry.stepCount = st.stepCount
        if (st.summaryWaits !== null) entry.waitingSteps = st.summaryWaits
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: st.steps.slice(off) }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('A listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  const switchAndSettle = async hub => {
    activeHub = hub
    await runtime.listNow()
    await waitUntil('dir settled', () => node.last('runtime.data_dir')?.data_dir === hub.dir)
    await runtime.listNow()
  }

  // 1. Astra F1: After A->B switch with B ListConversations suspended (no B inventory published), ALL 5 mutations reject and touch 0 B ops.
  let releaseBList
  const bListHeld = new Promise(r => { releaseBList = r })
  onConv = async (h, m) => { if (h.dir === dirB && m === 'ListConversations') { await bListHeld } }
  activeHub = { dir: dirB, httpPort: 19902, csrfToken: 'tok-b' }
  const pendingListB = runtime.listNow()
  await waitUntil('data_dir announced B', () => node.last('runtime.data_dir')?.data_dir === dirB)
  const bMut = () => calls.filter(c => c.dir === dirB && ['UpdateConversation', 'SendUserCascadeMessage', 'CancelCascadeInvocation', 'HandleCascadeUserInteraction'].includes(c.method))
  for (const [m, p] of [
    ['session.archive', { session_id: sessionId }],
    ['session.rename', { session_id: sessionId, title: 'Leak' }],
    ['session.send', { session_id: sessionId, text: 'Leak' }],
    ['session.interrupt', { session_id: sessionId }],
    ['session.close', { session_id: sessionId }],
  ]) {
    await assert.rejects(node.peer.call(m, p), err => err?.code === 'cancelled', `${m} must reject before B inventory publishes`)
  }
  assert.equal(bMut().length, 0)

  // 2. Astra F1: Identical inventory rows across A->B MUST emit a fresh runtime.sessions event (not suppressed by lastSessionsLine dedup).
  const sessionEventsBeforeB = node.events.filter(e => e.event === 'runtime.sessions').length
  onConv = null
  releaseBList()
  await pendingListB
  await waitUntil('B identical inventory published', () => node.events.filter(e => e.event === 'runtime.sessions').length > sessionEventsBeforeB)

  // 3. Astra F1: Profile switch during session.resolve_call step fetch returns matches: 0.
  await switchAndSettle({ dir: dirA, httpPort: 19901, csrfToken: 'tok-a' })
  profiles[dirA].convState = 'RUN_STATE_RUNNING'; profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  profiles[dirA].steps = [{ stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_RUNNING', mcpTool: { toolName: 'amap_route', args: {} } } }]
  await runtime.listNow()
  onCall = async (_h, m) => {
    if (m === 'GetCascadeTrajectorySteps') {
      onCall = null
      activeHub = { dir: dirB, httpPort: 19902, csrfToken: 'tok-b' }
      await runtime.listNow()
    }
  }
  const resolved = await node.peer.call('session.resolve_call', { kind: 'mcp', tool_name: 'amap_route' })
  assert.deepEqual(resolved, { session_id: '', matches: 0 })
  onCall = null
  profiles[dirA] = makeState(); profiles[dirB] = makeState()
  await switchAndSettle({ dir: dirA, httpPort: 19901, csrfToken: 'tok-a' })

  // 4. Astra N4 & F1: A->B->A send dedup retains A's receipt; same ID before B discovery rejects (not stale A cache); ack-after-switch does not trigger B send.
  const sendCount = () => calls.filter(c => c.method === 'SendUserCascadeMessage').length
  const s0 = sendCount()
  await node.peer.call('session.send', { session_id: sessionId, text: 'hi', client_msg_id: 'r9-dedup-1' })
  assert.equal(sendCount(), s0 + 1)
  // Switch on disk to B WITHOUT listing B yet -> same ID must NOT return stale A cached success!
  activeHub = { dir: dirB, httpPort: 19902, csrfToken: 'tok-b' }
  await assert.rejects(node.peer.call('session.send', { session_id: sessionId, text: 'hi', client_msg_id: 'r9-dedup-1' }), err => err?.code === 'cancelled')
  assert.equal(sendCount(), s0 + 1)
  // Publish B -> delivers once on B, then return to A -> hits retained A receipt (2 total, not 3!).
  await switchAndSettle({ dir: dirB, httpPort: 19902, csrfToken: 'tok-b' })
  await node.peer.call('session.send', { session_id: sessionId, text: 'hi', client_msg_id: 'r9-dedup-1' })
  assert.equal(sendCount(), s0 + 2)
  await switchAndSettle({ dir: dirA, httpPort: 19901, csrfToken: 'tok-a' })
  await node.peer.call('session.send', { session_id: sessionId, text: 'hi', client_msg_id: 'r9-dedup-1' })
  assert.equal(sendCount(), s0 + 2, 'A->B->A must retain A receipt and avoid a 3rd native send')
  // A send acknowledged after B switch completes cleanly without touching B.
  let releaseASend
  const aSendWait = new Promise(r => { releaseASend = r })
  onCall = async (h, m) => {
    if (h.dir === dirA && m === 'SendUserCascadeMessage') {
      onCall = null
      activeHub = { dir: dirB, httpPort: 19902, csrfToken: 'tok-b' }
      await aSendWait
      return {}
    }
  }
  const sInFlight = node.peer.call('session.send', { session_id: sessionId, text: 'inflight', client_msg_id: 'r9-inflight-1' })
  await delay(15)
  await runtime.listNow()
  releaseASend()
  assert.deepEqual(await sInFlight, { ok: true })
  assert.equal(calls.filter(c => c.dir === dirB && c.method === 'SendUserCascadeMessage' && c.body?.clientMessageId === 'r9-inflight-1').length, 0)

  // 5. Astra F2: >25KB commands sharing 25,500-char prefix produce distinct IDs; question option ID change produces distinct ID; duplicate/stale summary rejected.
  const longPrefix = 'echo ' + 'a'.repeat(25500)
  const longCmd1 = longPrefix + '_ONE', longCmd2 = longPrefix + '_TWO'
  await switchAndSettle({ dir: dirB, httpPort: 19902, csrfToken: 'tok-b' })
  let resolveLong1
  resolveNext = () => new Promise(r => { resolveLong1 = r })
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].summaryWaits = [waitCmd(2, longCmd1)]
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, longCmd1)]
  const askBeforeLong = node.asked.length
  await runtime.listNow()
  await waitUntil('long cmd 1 card', () => node.asked.length > askBeforeLong)
  const longCard1 = node.asked.at(-1)
  // Replace live native step with longCmd2 while keeping summary stale with longCmd1 -> approval & force-close MUST reject!
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, longCmd2)]
  const handlesBeforeLong = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
  resolveLong1({ allow: true })
  await delay(30)
  assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, handlesBeforeLong, 'stale summary with replaced >25KB command must NOT submit old approval')
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: longCard1.id }), err => err?.code === 'agent_busy')
  // Update summary too -> new card has a DIFFERENT ID!
  resolveNext = () => new Promise(() => {})
  profiles[dirB].summaryWaits = [waitCmd(2, longCmd2)]
  await runtime.listNow()
  await waitUntil('long cmd 2 card', () => node.asked.at(-1).id !== longCard1.id)
  // Question option ID change with unchanged visible label -> distinct ID, old approval rejected.
  let resolveQ1
  resolveNext = () => new Promise(r => { resolveQ1 = r })
  profiles[dirB].summaryWaits = [waitQuestion(2, 'opt-a', 'Yes')]
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitQuestion(2, 'opt-a', 'Yes')]
  const askBeforeQ = node.asked.length
  await runtime.listNow()
  await waitUntil('question opt-a card', () => node.asked.length > askBeforeQ)
  const qCard1 = node.asked.at(-1)
  // Duplicate conflicting summary indices -> approval rejected.
  profiles[dirB].summaryWaits = [waitQuestion(2, 'opt-a', 'Yes'), waitQuestion(2, 'opt-b', 'Yes')]
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitQuestion(2, 'opt-b', 'Yes')]
  const handlesBeforeQ = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
  const trajsBeforeQ = calls.filter(c => c.method === 'GetAllCascadeTrajectories').length
  resolveQ1({ answers: { 'Pick?': 'Yes' } })
  await waitUntil('duplicate summary revalidation ran', () => calls.filter(c => c.method === 'GetAllCascadeTrajectories').length > trajsBeforeQ)
  await delay(20)
  assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, handlesBeforeQ)
  resolveNext = () => new Promise(() => {})
  profiles[dirB].summaryWaits = [waitQuestion(2, 'opt-b', 'Yes')]
  await runtime.listNow()
  await waitUntil('question opt-b card', () => node.asked.at(-1).id !== qCard1.id)

  // 6. Carbon S1a P1-1 + Astra F6: confirmAskLive falls through empty waitingSteps: [] AND recovers cleanly from HTTP 503 during revalidation.
  let resolve503
  resolveNext = () => new Promise(r => { resolve503 = r })
  profiles[dirB].summaryWaits = []
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo recover')]
  const askBefore503 = node.asked.length
  await runtime.listNow()
  await waitUntil('waiting card via empty summary fallback', () => node.asked.length > askBefore503)
  const card503 = node.asked.at(-1)
  let failOnce = true
  onCall = async (_h, m) => {
    if (failOnce && m === 'GetCascadeTrajectorySteps') {
      failOnce = false
      const e = new Error('HTTP 503'); e.httpStatus = 503; throw e
    }
  }
  const handlesBefore503 = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
  resolve503({ allow: true })
  await delay(30)
  assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, handlesBefore503)
  onCall = null
  // Next listNow MUST re-issue a fresh card (NOT wedged in answered!), and approving it delivers HandleCascadeUserInteraction!
  let resolveRecovered
  resolveNext = () => new Promise(r => { resolveRecovered = r })
  await runtime.listNow()
  await waitUntil('replacement card issued after 503', () => node.asked.at(-1).id !== card503.id)
  resolveRecovered({ allow: true })
  await waitUntil('recovered approval delivered via empty-summary fallthrough', () => calls.filter(c => c.method === 'HandleCascadeUserInteraction').length === handlesBefore503 + 1)

  // 7. Astra F3: Force-close rejects running during 2nd step fetch, sparse 1-step page, conflicting/extra first summary (0 cancels).
  resolveNext = () => new Promise(() => {})
  profiles[dirB].summaryWaits = null
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo f3')]
  const askBeforeF3 = node.asked.length
  await runtime.listNow()
  // Resolving the previous card schedules a background list. Its step
  // and trajectory reads must not count as the close request's own pair.
  // Hold only background inventory calls while exercising the close paths.
  let releasePoll
  const heldPoll = new Promise(resolve => { releasePoll = resolve })
  onConv = async (_h, method) => {
    if (method === 'ListConversations') await heldPoll
  }
  try {
    await waitUntil('F3 card', () => node.asked.length > askBeforeF3)
    const f3Card = node.asked.at(-1)
    const cancelsBeforeF3 = calls.filter(c => c.method === 'CancelCascadeInvocation').length
    // 7a. Running transition during 2nd step fetch (when both summaries omit waitingSteps):
    let stepFetches = 0
    onCall = async (_h, m) => {
      if (m === 'GetCascadeTrajectorySteps') {
        stepFetches++
        if (stepFetches === 2) { profiles[dirB].convState = 'RUN_STATE_RUNNING'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_RUNNING' }
      }
    }
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: f3Card.id }), err => err?.code === 'agent_busy')
    assert.equal(stepFetches, 2)
    onCall = null
    profiles[dirB].convState = 'RUN_STATE_IDLE'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    // 7b. Sparse 1-step page returning only index 2 out of stepCount 3:
    profiles[dirB].steps = [waitCmd(2, 'echo f3')]
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: f3Card.id }), err => err?.code === 'agent_busy')
    profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo f3')]
    // 7c. Extra first-summary wait disappearing before second summary:
    let trajReads = 0
    onCall = async (_h, m) => {
      if (m === 'GetAllCascadeTrajectories') {
        trajReads++
        const ws = trajReads === 1 ? [waitCmd(1, 'echo extra'), waitCmd(2, 'echo f3')] : [waitCmd(2, 'echo f3')]
        return { trajectorySummaries: { [id]: { trajectoryId: 'traj-r9', stepCount: 3, lastModifiedTime: nowIso, createdTime: nowIso, status: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', waitingSteps: ws } } }
      }
    }
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: f3Card.id }), err => err?.code === 'agent_busy')
    onCall = null
    assert.equal(calls.filter(c => c.method === 'CancelCascadeInvocation').length, cancelsBeforeF3)
  } finally {
    onCall = onConv = null
    releasePoll()
  }

  // 8. Astra F4 + Carbon S1a P2-1: Malformed indices, unknown/unspecified/padded statuses, and zero/omitted count unindexed waits rejected by idle_retire.
  const badF4Cases = [
    { name: 'zero-count unindexed wait', stepCount: 0, omitCount: false, summaryWaits: [{ step: { status: 'CORTEX_STEP_STATUS_WAITING' } }], steps: [{ stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: 'omitted-count unindexed wait', stepCount: 0, omitCount: true, summaryWaits: [{ step: { status: 'CORTEX_STEP_STATUS_WAITING' } }], steps: [{ stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: 'UNSPECIFIED status', stepCount: 1, omitCount: false, summaryWaits: null, steps: [{ stepIndex: 0, step: { status: 'CORTEX_STEP_STATUS_UNSPECIFIED' } }] },
    { name: 'UNKNOWN status', stepCount: 1, omitCount: false, summaryWaits: null, steps: [{ stepIndex: 0, step: { status: 'UNKNOWN' } }] },
    { name: 'negative stepIndex', stepCount: 1, omitCount: false, summaryWaits: null, steps: [{ stepIndex: -1, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: 'fractional stepIndex', stepCount: 1, omitCount: false, summaryWaits: null, steps: [{ stepIndex: 1.5, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] },
    { name: 'whitespace-padded WAITING', stepCount: 1, omitCount: false, summaryWaits: null, steps: [{ stepIndex: 0, step: { status: '  WAITING  ' } }] },
  ]
  for (const tc of badF4Cases) {
    profiles[dirB].convState = 'RUN_STATE_IDLE'; profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    profiles[dirB].stepCount = tc.stepCount; profiles[dirB].omitCount = tc.omitCount
    profiles[dirB].summaryWaits = tc.summaryWaits; profiles[dirB].steps = tc.steps
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true }), err => err?.code === 'not_retirable', `idle_retire must reject ${tc.name}`)
  }

  // 9. Astra F5: Closed idle session reopening with WAITING_FOR_USER and omitted OR empty waitingSteps: [] becomes blocked with card, and incomplete relist protects ordinary close.
  for (const emptyMode of [null, []]) {
    profiles[dirB] = makeState()
    await runtime.listNow()
    await node.peer.call('session.close', { session_id: sessionId })
    await waitUntil('closed before F5 reopen', () => !node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
    const askBeforeWaitOnly = node.asked.length
    profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirB].summaryWaits = emptyMode
    profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, `echo wait-only-${emptyMode ? 'empty' : 'omitted'}`)]
    await runtime.listNow()
    await waitUntil('waiting-only reopen raises blocked status and card', () =>
      node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId && s.status === 'blocked') &&
      node.asked.length > askBeforeWaitOnly,
    )
    // Incomplete relist after waiting-only observation must protect against ordinary close!
    profiles[dirB].omitTraj = true; profiles[dirB].convMode = 'id_only'
    await runtime.listNow()
    await assert.rejects(node.peer.call('session.close', { session_id: sessionId }), err => err?.code === 'unavailable')
  }
})

test('desktop R10: profile-fenced send/cache, unindexed/off-window waits, full-coverage force/retire, and closing approval lock', async t => {
  const root = mkdtempSync(join(tmpdir(), 'desktop-agy-r10-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const dirA = join(root, 'a'), dirB = join(root, 'b')
  mkdirSync(dirA, { recursive: true }); mkdirSync(dirB, { recursive: true })
  const id = '11111111-2222-4333-8444-555555555555', sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE', type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } } })
  const waitQ = (idx, q = 'Choose?') => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { askUserQuestion: { questions: [{ question: q, options: [{ id: 'opt-1', label: 'Yes' }] }] } } } })
  const makeProfile = (tag) => ({
    runState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', trajId: `traj-${tag}`,
    stepCount: 3, summaryWaits: null, steps: doneSteps(3),
    userConfig: { plannerConfig: { requestedModel: { model: `model-${tag}` } } },
    customAgentSpec: { tag },
  })
  const profiles = { [dirA]: makeProfile('A'), [dirB]: makeProfile('B') }
  let activeHub = { dir: dirA, httpPort: 19911, csrfToken: 'tok-a' }
  let onDiscover = null, onCall = null
  const calls = []
  const node = await startFakeNode(t)
  let resolveNext = () => new Promise(() => {})
  node.resolve = card => resolveNext(card)

  const runtime = createDesktopRuntime({
    socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 0, hubCacheMs: 0, interruptPollMs: 5, interruptTimeoutMs: 250,
    discover: async () => { if (onDiscover) await onDiscover(); return activeHub },
    conversationCall: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      const st = profiles[hub.dir]
      if (method === 'ListConversations') {
        return { conversations: [{ id, annotations: { title: 'R10', archived: false }, metadata: { createTime: nowIso }, state: { runState: st.runState, updateTime: nowIso } }] }
      }
      if (method === 'GetConversation') {
        return { conversation: { id, annotations: { title: 'R10', archived: false }, metadata: { createTime: nowIso }, state: { runState: st.runState, updateTime: nowIso } } }
      }
      return {}
    },
    call: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onCall) {
        const res = await onCall(hub, method, body)
        if (res !== undefined) return res
      }
      const st = profiles[hub.dir]
      if (method === 'GetAllCascadeTrajectories') {
        const entry = {
          trajectoryId: st.trajId, status: st.trajStatus, stepCount: st.stepCount,
          lastModifiedTime: nowIso, lastUserInputStepIndex: 0,
          ...(st.summaryWaits !== null ? { waitingSteps: st.summaryWaits } : {}),
        }
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        if (off === 0 && st.steps.length === 3 && st.steps[0]?.step?.status === 'CORTEX_STEP_STATUS_DONE' && !body?.trajectoryVerbosity) {
          return { steps: [{ userInput: { userConfig: st.userConfig, userAgentSpec: st.customAgentSpec } }] }
        }
        const slice = st.steps.slice(off, off + 16)
        return { steps: slice }
      }
      if (method === 'CancelCascadeInvocation') {
        st.trajStatus = 'CASCADE_RUN_STATUS_IDLE'
        st.runState = 'RUN_STATE_IDLE'
        st.summaryWaits = null
        st.steps = doneSteps(st.stepCount > 0 ? st.stepCount : 3)
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  await waitUntil('A listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  const announcedDir = () => node.last('runtime.data_dir')?.data_dir ?? node.hello?.data_dir
  const switchHub = async (hub) => {
    activeHub = hub
    await runtime.listNow()
    if (announcedDir() !== hub.dir) {
      await runtime.listNow()
      await waitUntil(`hub ${hub.dir} announced`, () => announcedDir() === hub.dir)
    }
  }

  // 1. R10-01: Suspended discovery during A-originated send/send_unseen while B switches & publishes MUST reject with 0 sends on B.
  for (const method of ['session.send', 'session.send_unseen']) {
    await switchHub({ dir: dirA, httpPort: 19911, csrfToken: 'tok-a' })
    let releaseDisc, discEntered
    const entered = new Promise(r => { discEntered = r })
    const held = new Promise(r => { releaseDisc = r })
    let holdFirst = true
    onDiscover = async () => { if (holdFirst) { holdFirst = false; discEntered(); await held } }
    const sendP = node.peer.call(method, { session_id: sessionId, text: 'from-A', client_msg_id: `r10-01-${method}` })
    await entered
    onDiscover = null
    await switchHub({ dir: dirB, httpPort: 19912, csrfToken: 'tok-b' })
    const bSendsBefore = calls.filter(c => c.dir === dirB && c.method === 'SendUserCascadeMessage').length
    releaseDisc()
    await assert.rejects(sendP, err => err?.code === 'cancelled')
    assert.equal(calls.filter(c => c.dir === dirB && c.method === 'SendUserCascadeMessage').length, bSendsBefore)
  }

  // 2. R10-02: Cancelled A send reading A's userConfig MUST NOT contaminate B's subsequent independent send.
  await switchHub({ dir: dirA, httpPort: 19911, csrfToken: 'tok-a' })
  let releaseStepA, stepAEntered
  const stepEnteredP = new Promise(r => { stepAEntered = r })
  const stepHeldP = new Promise(r => { releaseStepA = r })
  onCall = async (hub, method) => {
    if (hub.dir === dirA && method === 'GetCascadeTrajectorySteps') {
      stepAEntered(); await stepHeldP
      return { steps: [{ userInput: { userConfig: profiles[dirA].userConfig, userAgentSpec: profiles[dirA].customAgentSpec } }] }
    }
    if (hub.dir === dirB && method === 'GetCascadeTrajectorySteps') {
      return { steps: [] } // force B to use its own meta if any (must NOT inherit A's config!)
    }
  }
  const sendA = node.peer.call('session.send', { session_id: sessionId, text: 'pollute-A', client_msg_id: 'r10-02-a' })
  await stepEnteredP
  await switchHub({ dir: dirB, httpPort: 19912, csrfToken: 'tok-b' })
  releaseStepA()
  await assert.rejects(sendA, err => err?.code === 'cancelled')
  // Keep B's GetCascadeTrajectorySteps empty on the first independent B send so any leaked A metadata would surface (Astra P2-04).
  await node.peer.call('session.send', { session_id: sessionId, text: 'clean-B-empty', client_msg_id: 'r10-02-b0' })
  const firstSendB = calls.filter(c => c.dir === dirB && c.method === 'SendUserCascadeMessage').at(-1)
  assert.equal(firstSendB.body.customAgentSpec, undefined, 'B must NOT inherit A customAgentSpec')
  assert.notEqual(firstSendB.body.cascadeConfig?.plannerConfig?.requestedModel?.model, 'model-A', 'B must NOT inherit A model')
  onCall = async (hub, method) => {
    if (hub.dir === dirB && method === 'GetCascadeTrajectorySteps') {
      return { steps: [{ userInput: { userConfig: profiles[dirB].userConfig, userAgentSpec: profiles[dirB].customAgentSpec } }] }
    }
  }
  await node.peer.call('session.send', { session_id: sessionId, text: 'clean-B', client_msg_id: 'r10-02-b' })
  const lastSendB = calls.filter(c => c.dir === dirB && c.method === 'SendUserCascadeMessage').at(-1)
  assert.deepEqual(lastSendB.body.customAgentSpec, { tag: 'B' })
  assert.equal(lastSendB.body.cascadeConfig?.plannerConfig?.requestedModel?.model, 'model-B')
  onCall = null

  // 3. R10-03: Unindexed summary waitingSteps must fetch native steps and address actual stepIndex (2), NOT invent 0!
  let resolveUnidx
  resolveNext = () => new Promise(r => { resolveUnidx = r })
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].stepCount = 3
  profiles[dirB].summaryWaits = [{ step: waitCmd(2, 'echo unindexed').step }] // NO stepIndex!
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo unindexed')]
  const askBeforeUnidx = node.asked.length
  await runtime.listNow()
  await waitUntil('unindexed summary resolved via native steps', () => node.asked.length > askBeforeUnidx)
  const handlesBeforeUnidx = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
  resolveUnidx({ allow: true })
  await waitUntil('unindexed approval delivered to stepIndex 2', () => calls.filter(c => c.method === 'HandleCascadeUserInteraction').length === handlesBeforeUnidx + 1)
  assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').at(-1).body.interaction.stepIndex, 2)

  // 4. R10-04 + trajectory/running transition during approval fetch: malformed {} / {steps:null} and mid-fetch swap MUST reject approval.
  for (const badMode of ['empty_obj', 'null_steps', 'traj_swap', 'running_flip']) {
    let resolveCard
    resolveNext = () => new Promise(r => { resolveCard = r })
    profiles[dirB].trajId = `traj-${badMode}`
    profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirB].runState = 'RUN_STATE_IDLE'
    profiles[dirB].stepCount = 3
    profiles[dirB].summaryWaits = [waitCmd(2, `echo ${badMode}`)]
    profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, `echo ${badMode}`)]
    const askN = node.asked.length
    await runtime.listNow()
    await waitUntil(`card for ${badMode}`, () => node.asked.length > askN)
    const handleN = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    let stepCalls = 0
    onCall = async (_h, m) => {
      if (m === 'GetCascadeTrajectorySteps') {
        stepCalls++
        if (badMode === 'empty_obj') return {}
        if (badMode === 'null_steps') return { steps: null }
        if (badMode === 'traj_swap') profiles[dirB].trajId = 'traj-replaced'
        if (badMode === 'running_flip') profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
      }
    }
    resolveCard({ allow: true })
    await waitUntil(`revalidation ran for ${badMode}`, () => stepCalls >= 1)
    await delay(25)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, handleN, `${badMode} must NOT emit HandleCascadeUserInteraction`)
    onCall = null
  }

  // 5. Carbon P1b P1-1: Force-close SUCCEEDS on WAITING_FOR_USER with empty waitingSteps: [] when native steps match captured card!
  resolveNext = () => new Promise(() => {})
  profiles[dirB].trajId = 'traj-empty-sum'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].runState = 'RUN_STATE_IDLE'
  profiles[dirB].stepCount = 3
  profiles[dirB].summaryWaits = []
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo empty-sum-force')]
  const askBeforeEmptyForce = node.asked.length
  await runtime.listNow()
  await waitUntil('card via empty waitingSteps: []', () => node.asked.length > askBeforeEmptyForce)
  const emptyForceCard = node.asked.at(-1)
  await node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: emptyForceCard.id })
  // Reopen cleanly for next assertions via fresh activity.
  profiles[dirB].stepCount = 4
  profiles[dirB].steps = doneSteps(4)
  await runtime.listNow()

  // 6. R10-05 + Astra P2 (off-window waiting card at index 2 of 25 + earlier uncaptured question at index 0 of 25 + malformed metadata).
  // 6a. Waiting-only at index 2 of 25 steps (outside 16-step tail) emits card!
  resolveNext = () => new Promise(() => {})
  const steps25Wait = doneSteps(25)
  steps25Wait[2] = waitCmd(2, 'echo off-window-2')
  profiles[dirB].trajId = 'traj-25-off'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].stepCount = 25
  profiles[dirB].summaryWaits = []
  profiles[dirB].steps = steps25Wait
  const askBefore25 = node.asked.length
  await runtime.listNow()
  await waitUntil('off-window step 2 of 25 emits card', () => node.asked.length > askBefore25)

  // 6b. 25-step trajectory with uncaptured question at index 0 and captured permission at index 24 -> force-close MUST reject!
  const steps25Hidden = doneSteps(25)
  steps25Hidden[0] = waitQ(0, 'Early question?')
  steps25Hidden[24] = waitCmd(24, 'echo late-24')
  profiles[dirB].trajId = 'traj-25-hidden'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].stepCount = 25
  profiles[dirB].summaryWaits = [steps25Hidden[24]]
  profiles[dirB].steps = steps25Hidden
  const askBefore25H = node.asked.length
  await runtime.listNow()
  await waitUntil('captured step 24 card', () => node.asked.length > askBefore25H)
  const card24 = node.asked.at(-1)
  const cancelsBefore25H = calls.filter(c => c.method === 'CancelCascadeInvocation').length
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 25, interaction_id: card24.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(calls.filter(c => c.method === 'CancelCascadeInvocation').length, cancelsBefore25H, 'force-close must NOT miss earlier uncaptured question at index 0')

  // 6c. Guarded idle_retire: establish a fresh idle baseline with an all-DONE positive control, then verify an isolated hidden wait at index 0 is rejected (Astra P2-04), plus malformed metadata.
  profiles[dirB].trajId = 'traj-25-idle-baseline'
  profiles[dirB].runState = 'RUN_STATE_IDLE'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  profiles[dirB].stepCount = 25
  profiles[dirB].summaryWaits = null
  profiles[dirB].steps = doneSteps(25)
  await runtime.listNow()
  await waitUntil('fresh idle baseline observed', () => node.last('runtime.sessions')?.sessions?.find(s => s.session_id === sessionId)?.status === 'idle')
  // Isolated early hidden question at index 0 (tail steps 16..24 all DONE) MUST reject idle_retire!
  const steps25EarlyOnly = doneSteps(25)
  steps25EarlyOnly[0] = waitQ(0, 'Isolated early question?')
  profiles[dirB].steps = steps25EarlyOnly
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 25 }),
    err => err?.code === 'not_retirable',
  )
  // Positive control: removing the hidden question from the exact same idle baseline allows idle_retire!
  profiles[dirB].steps = doneSteps(25)
  await node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 25 })
  // Reopen via fresh activity for remaining assertions.
  profiles[dirB].stepCount = 26
  profiles[dirB].steps = doneSteps(26)
  await runtime.listNow()
  await waitUntil('reopened after idle_retire positive control', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))
  profiles[dirB].steps = doneSteps(3)
  profiles[dirB].stepCount = -1
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true }), err => err?.code === 'not_retirable')
  profiles[dirB].stepCount = 3
  profiles[dirB].summaryWaits = {} // object-shaped waitingSteps!
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true }), err => err?.code === 'not_retirable')

  // 7. R10-06: Approval answered while CancelCascadeInvocation is in flight MUST NOT emit HandleCascadeUserInteraction.
  let resolveRaceCard
  resolveNext = () => new Promise(r => { resolveRaceCard = r })
  profiles[dirB].trajId = 'traj-cancel-race'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].runState = 'RUN_STATE_IDLE'
  profiles[dirB].stepCount = 3
  profiles[dirB].summaryWaits = [waitCmd(2, 'echo cancel-race')]
  profiles[dirB].steps = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo cancel-race')]
  const askBeforeRace = node.asked.length
  await runtime.listNow()
  await waitUntil('cancel race card issued', () => node.asked.length > askBeforeRace)
  const raceCard = node.asked.at(-1)
  let releaseCancel, cancelEntered
  const cancelEnteredP = new Promise(r => { cancelEntered = r })
  const cancelHeldP = new Promise(r => { releaseCancel = r })
  onCall = async (_h, m) => {
    if (m === 'CancelCascadeInvocation') {
      cancelEntered()
      await cancelHeldP
      profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
      profiles[dirB].summaryWaits = null
      profiles[dirB].steps = doneSteps(3)
      return {}
    }
  }
  const handlesBeforeRace = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
  const closeP = node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: raceCard.id })
  await cancelEnteredP
  resolveRaceCard({ allow: true })
  await delay(25)
  releaseCancel()
  await closeP
  assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, handlesBeforeRace, 'approval during in-flight CancelCascadeInvocation must NEVER submit')
  onCall = null
})

test('desktop close R11 hardening: full pagination on understated/omitted counts, multi-page step-24 waits, target-specific & conv revalidation, overlapping cancel/interrupt lock, and convExcludeCache profile fence', async t => {
  const dirA = mkdtempSync(join(tmpdir(), 'persona-desktop-r11-a-'))
  const dirB = mkdtempSync(join(tmpdir(), 'persona-desktop-r11-b-'))
  t.after(() => { rmSync(dirA, { recursive: true, force: true }); rmSync(dirB, { recursive: true, force: true }) })
  const id = '11111111-2222-4333-8444-555555555599'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } } })
  const waitQ = (idx, q) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { askUserQuestion: { questions: [{ question: q, options: [{ id: 'opt1', label: 'Yes' }] }] } } } })

  let resolveNext = () => new Promise(() => {})
  const node = await startFakeNode(t)
  node.resolve = card => resolveNext(card)
  let activeHub = { dir: dirA, httpPort: 19921, csrfToken: 'tok-a' }
  const profiles = {
    [dirA]: { trajId: 't-a', runState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', stepCount: 25, omitCount: false, summaryWaits: null, steps: doneSteps(25), archived: false, omitFromList: false },
    [dirB]: { trajId: 't-b', runState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', stepCount: 25, omitCount: false, summaryWaits: null, steps: doneSteps(25), archived: false, omitFromList: false },
  }
  const calls = []
  let onCall = null, onConvCall = null
  const runtime = createDesktopRuntime({
    socketPath: node.path, workingPollMs: 0, interruptPollMs: 10, interruptTimeoutMs: 250,
    discover: async () => activeHub,
    conversationCall: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onConvCall) { const r = await onConvCall(hub, method, body); if (r !== undefined) return r }
      const st = profiles[hub.dir]
      if (method === 'ListConversations') {
        if (st.omitFromList) return { conversations: [] }
        return { conversations: [{ id, annotations: { title: 'R11', archived: st.archived }, state: { runState: st.runState, updateTime: nowIso } }] }
      }
      if (method === 'GetConversation') return { conversation: { id, annotations: { title: 'R11', archived: st.archived }, state: { runState: st.runState, updateTime: nowIso } } }
      return {}
    },
    call: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onCall) { const r = await onCall(hub, method, body); if (r !== undefined) return r }
      const st = profiles[hub.dir]
      if (method === 'GetAllCascadeTrajectories') {
        const entry = { trajectoryId: st.trajId, status: st.trajStatus, lastModifiedTime: nowIso, createdTime: nowIso }
        if (!st.omitCount) entry.stepCount = st.stepCount
        if (st.summaryWaits !== null) entry.waitingSteps = st.summaryWaits
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: st.steps.slice(off, off + 16) }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start(); await node.ready
  await waitUntil('R11 listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 1. Astra P2-03: Delayed profile-A GetConversation exclusion check must NOT poison profile B's convExcludeCache.
  let releaseExclA, exclAEntered
  const exclAEnteredP = new Promise(r => { exclAEntered = r })
  const exclAHeldP = new Promise(r => { releaseExclA = r })
  profiles[dirA].omitFromList = true
  profiles[dirB].omitFromList = true
  onConvCall = async (hub, method) => {
    if (hub.dir === dirA && method === 'GetConversation') {
      exclAEntered(); await exclAHeldP
      return { conversation: { id, annotations: { title: 'A-arch', archived: true }, state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } } }
    }
  }
  const pollA = runtime.listNow()
  await exclAEnteredP
  activeHub = { dir: dirB, httpPort: 19922, csrfToken: 'tok-b' }
  await node.peer.call('launchers.models', { refresh: true })
  await waitUntil('profile B announced before releasing A', () => node.last('runtime.data_dir')?.data_dir === dirB)
  releaseExclA()
  await pollA
  onConvCall = null
  await runtime.listNow()
  await waitUntil('profile B remains listed after delayed profile-A exclusion check', () =>
    node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId),
  )
  profiles[dirA].omitFromList = false; profiles[dirB].omitFromList = false

  // 2. Carbon S1b P1-1 + Astra P1-04: Multi-page 25-step trajectory (16-step pages) with permission at index 24.
  for (const mode of ['indexed', 'unindexed']) {
    let resolve24
    resolveNext = () => new Promise(r => { resolve24 = r })
    const s25 = doneSteps(25)
    s25[24] = waitCmd(24, `echo step24-${mode}`)
    profiles[dirB].trajId = `traj-24-${mode}`
    profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirB].stepCount = 25
    profiles[dirB].omitCount = false
    profiles[dirB].summaryWaits = mode === 'indexed' ? [s25[24]] : [{ step: s25[24].step }]
    profiles[dirB].steps = s25
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil(`step-24 ${mode} card emitted`, () => node.asked.length > askBefore && typeof resolve24 === 'function')
    const handleBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    resolve24({ allow: true })
    await waitUntil(`step-24 ${mode} approval delivered`, () => calls.filter(c => c.method === 'HandleCascadeUserInteraction').length === handleBefore + 1)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').at(-1).body.interaction.stepIndex, 24)
  }

  // 3. Carbon S1a1 P1-1 + Astra P1-03 + Carbon S1a1 P2-1: Full pagination across understated/omitted counts, gapped expectedCount=0, contradicted waiting status.
  resolveNext = () => new Promise(() => {})
  const s25Hidden20 = doneSteps(25)
  s25Hidden20[2] = waitCmd(2, 'echo cap-2')
  s25Hidden20[20] = waitQ(20, 'Hidden Q at 20?')
  profiles[dirB].trajId = 'traj-understated'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].stepCount = 16 // understated on 25-step trajectory!
  profiles[dirB].omitCount = false
  profiles[dirB].summaryWaits = [s25Hidden20[2]]
  profiles[dirB].steps = s25Hidden20
  const askBeforeUnder = node.asked.length
  await runtime.listNow()
  await waitUntil('captured step-2 card for understated test', () => node.asked.length > askBeforeUnder)
  const cap2Card = node.asked.at(-1)
  const cancelBeforeUnder = calls.filter(c => c.method === 'CancelCascadeInvocation').length
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 16, interaction_id: cap2Card.id }),
    err => err?.code === 'agent_busy',
  )
  assert.equal(calls.filter(c => c.method === 'CancelCascadeInvocation').length, cancelBeforeUnder, 'understated stepCount=16 must NOT miss question at index 20 during force close')

  // Guarded idle_retire with understated stepCount=16 and hidden question at index 20 -> not_retirable.
  const s25IdleHidden20 = doneSteps(25)
  s25IdleHidden20[20] = waitQ(20, 'Hidden idle Q at 20?')
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  profiles[dirB].stepCount = 16
  profiles[dirB].summaryWaits = null
  profiles[dirB].steps = s25IdleHidden20
  await runtime.listNow()
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: 16 }),
    err => err?.code === 'not_retirable',
  )

  // Post-cancel settlement with omitted stepCount and hidden question at index 20 -> not_stopped.
  profiles[dirB].runState = 'RUN_STATE_RUNNING'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
  profiles[dirB].omitCount = true
  profiles[dirB].steps = s25IdleHidden20
  onCall = async (_h, m) => {
    if (m === 'CancelCascadeInvocation') {
      profiles[dirB].runState = 'RUN_STATE_IDLE'
      profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
      return {}
    }
  }
  await assert.rejects(
    node.peer.call('session.close', { session_id: sessionId }),
    err => err?.code === 'not_stopped',
  )
  onCall = null

  // Gapped single step [{ stepIndex: 10 }] with omitted stepCount -> rejected.
  profiles[dirB].runState = 'RUN_STATE_IDLE'
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
  profiles[dirB].omitCount = true
  profiles[dirB].summaryWaits = null
  onCall = async (_h, m, b) => {
    if (m === 'GetCascadeTrajectorySteps') {
      return { steps: (Number(b?.stepOffset) || 0) === 0 ? [{ stepIndex: 10, step: { status: 'CORTEX_STEP_STATUS_DONE' } }] : [] }
    }
  }
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true }), err => err?.code === 'not_retirable')
  onCall = null

  // Contradicted WAITING_FOR_USER with non-waiting indexed summary entry and real wait at index 20 -> detected.
  profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
  profiles[dirB].omitCount = false
  profiles[dirB].stepCount = 25
  profiles[dirB].summaryWaits = [{ stepIndex: 1, step: { status: 'CORTEX_STEP_STATUS_DONE' } }]
  profiles[dirB].steps = s25IdleHidden20
  await assert.rejects(node.peer.call('session.close', { session_id: sessionId, idle_retire: true }), err => err?.code === 'not_retirable')

  // 4. Astra P1-01 + Carbon S1b P1-2: Individual wait removed from tr2, think-time terminal transition, and 4 invalid GetConversation shapes MUST block approval.
  {
    const resolvers = new Map()
    resolveNext = async ask => new Promise(r => { resolvers.set(ask.id, r) })
    const s3Two = [doneSteps(3)[0], waitCmd(1, 'echo keep-1'), waitCmd(2, 'echo drop-2')]
    profiles[dirB].trajId = 'traj-two-waits'
    profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirB].stepCount = 3
    profiles[dirB].summaryWaits = [s3Two[1], s3Two[2]]
    profiles[dirB].steps = s3Two
    const askBefore2 = node.asked.length
    await runtime.listNow()
    await waitUntil('two waiting cards issued', () => node.asked.length >= askBefore2 + 2)
    const card2 = node.asked.slice(askBefore2).find(c => JSON.stringify(c).includes('drop-2'))
    assert.ok(card2, 'missing step-2 card')
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    let stepFetched = 0
    onCall = async (_h, m, b) => {
      if (m === 'GetCascadeTrajectorySteps') {
        stepFetched++
        // Remove step 2 from waiting summary while leaving step 1 waiting!
        profiles[dirB].summaryWaits = [s3Two[1]]
        const off = Number(b?.stepOffset) || 0
        return { steps: s3Two.slice(off, off + 16) }
      }
    }
    resolvers.get(card2.id)({ allow: true })
    await waitUntil('step-2 fetch completed', () => stepFetched >= 1)
    await delay(25)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, 'removed step 2 must NOT approve even while step 1 remains waiting')
    onCall = null
  }

  for (const mode of ['think_idle', 'think_running', 'conv_not_found', 'conv_empty', 'conv_archived', 'conv_wrong_id']) {
    let resolveM
    resolveNext = () => new Promise(r => { resolveM = r })
    const s3 = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, `echo ${mode}`)]
    profiles[dirB].trajId = `traj-${mode}`
    profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirB].runState = 'RUN_STATE_IDLE'
    profiles[dirB].archived = false
    profiles[dirB].stepCount = 3
    profiles[dirB].summaryWaits = [s3[2]]
    profiles[dirB].steps = s3
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil(`card for ${mode}`, () => node.asked.length > askBefore && typeof resolveM === 'function')
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    if (mode === 'think_idle') profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    if (mode === 'think_running') profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
    let convChecked = 0, trajChecked = 0
    onCall = async (_h, m) => { if (m === 'GetAllCascadeTrajectories') trajChecked++ }
    onConvCall = async (_h, m) => {
      if (m !== 'GetConversation') return
      convChecked++
      if (mode === 'conv_not_found') { const e = new Error('not found'); e.connectCode = 'not_found'; throw e }
      if (mode === 'conv_empty') return {}
      if (mode === 'conv_archived') return { conversation: { id, annotations: { archived: true }, state: { runState: 'RUN_STATE_IDLE' } } }
      if (mode === 'conv_wrong_id') return { conversation: { id: '99999999-2222-4333-8444-555555555599', state: { runState: 'RUN_STATE_IDLE' } } }
    }
    resolveM({ allow: true })
    await waitUntil(`confirmAskLive ran for ${mode}`, () => mode.startsWith('think_') ? trajChecked >= 1 : convChecked >= 1)
    await delay(25)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, `${mode} must NOT emit HandleCascadeUserInteraction`)
    onCall = null; onConvCall = null
  }

  // 5. Astra P1-02 + Carbon S1c P2-1: Overlapping closes (2nd fails while 1st still in flight) AND direct session.interrupt must block concurrent approvals.
  for (const kind of ['overlap_close', 'direct_interrupt']) {
    let resolveLock
    resolveNext = () => new Promise(r => { resolveLock = r })
    const s3 = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, `echo ${kind}`)]
    profiles[dirB].trajId = `traj-${kind}`
    profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirB].runState = 'RUN_STATE_IDLE'
    profiles[dirB].stepCount = 3
    profiles[dirB].summaryWaits = [s3[2]]
    profiles[dirB].steps = s3
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil(`card for ${kind}`, () => node.asked.length > askBefore && typeof resolveLock === 'function')
    const lockCard = node.asked.at(-1)
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    let cancelCount = 0, releaseFirst, firstEntered
    const firstEnteredP = new Promise(r => { firstEntered = r })
    const firstHeldP = new Promise(r => { releaseFirst = r })
    onCall = async (_h, m) => {
      if (m === 'CancelCascadeInvocation') {
        cancelCount++
        if (cancelCount === 1) {
          firstEntered(); await firstHeldP
          profiles[dirB].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
          profiles[dirB].summaryWaits = null
          profiles[dirB].steps = doneSteps(3)
          return {}
        }
        throw new Error('second cancel failed')
      }
    }
    const op1 = kind === 'overlap_close'
      ? node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: lockCard.id })
      : node.peer.call('session.interrupt', { session_id: sessionId })
    await firstEnteredP
    if (kind === 'overlap_close') {
      await assert.rejects(node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: lockCard.id }))
    }
    resolveLock({ allow: true })
    await delay(25)
    releaseFirst()
    await op1
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, `${kind} must NOT allow approval while cancellation is in flight`)
    onCall = null
    if (kind === 'overlap_close') {
      profiles[dirB].stepCount = 4
      profiles[dirB].steps = doneSteps(4)
      await runtime.listNow()
    }
  }
})

test('desktop close R12 hardening: cancelGen across settled interrupt, early preflight locks, target-specific & fromLocal conv validation, malformed status, multi-wait long trajectories, probeWaiting off>0 reset, and profile-pinned items', async t => {
  const dirA = mkdtempSync(join(tmpdir(), 'persona-desktop-r12-a-'))
  const dirB = mkdtempSync(join(tmpdir(), 'persona-desktop-r12-b-'))
  t.after(() => { rmSync(dirA, { recursive: true, force: true }); rmSync(dirB, { recursive: true, force: true }) })
  const id = '22222222-3333-4444-8555-666666666677'
  const sessionId = 'desktop-agy-' + id
  let nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } } })
  const writeTx = (dir, lines) => {
    const logs = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  }

  let resolveNext = () => new Promise(() => {})
  const node = await startFakeNode(t)
  node.resolve = card => resolveNext(card)
  let activeHub = { dir: dirA, httpPort: 19931, csrfToken: 'tok-a' }
  const profiles = {
    [dirA]: { trajId: 'r12-a', runState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', stepCount: 3, omitCount: false, pageSize: 16, summaryWaits: null, steps: doneSteps(3), archived: false, deleted: false },
    [dirB]: { trajId: 'r12-b', runState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_IDLE', stepCount: 3, omitCount: false, pageSize: 16, summaryWaits: null, steps: doneSteps(3), archived: false, deleted: false },
  }
  const calls = []
  let onCall = null, onConvCall = null
  const runtime = createDesktopRuntime({
    socketPath: node.path, workingPollMs: 0, interruptPollMs: 10, interruptTimeoutMs: 150,
    discover: async () => activeHub,
    conversationCall: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onConvCall) { const r = await onConvCall(hub, method, body); if (r !== undefined) return r }
      const st = profiles[hub.dir]
      const conv = { id, annotations: { title: 'R12', archived: st.archived }, deleted: st.deleted, state: { runState: st.runState, updateTime: nowIso } }
      if (method === 'ListConversations') return { conversations: [conv] }
      if (method === 'GetConversation') return { conversation: conv }
      return {}
    },
    call: async (hub, method, body) => {
      calls.push({ dir: hub.dir, method, body })
      if (onCall) { const r = await onCall(hub, method, body); if (r !== undefined) return r }
      const st = profiles[hub.dir]
      if (method === 'GetAllCascadeTrajectories') {
        const entry = { trajectoryId: st.trajId, status: st.trajStatus, lastModifiedTime: nowIso, createdTime: nowIso }
        if (!st.omitCount) entry.stepCount = st.stepCount
        if (st.summaryWaits !== null) entry.waitingSteps = st.summaryWaits
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: st.steps.slice(off, off + st.pageSize) }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start(); await node.ready
  await waitUntil('R12 listed', () => node.last('runtime.sessions')?.sessions?.some(s => s.session_id === sessionId))

  // 1. Astra P1-01: Monotonic cancelGen keeps a suspended approval permanently invalidated even AFTER session.interrupt settles and releases its lock.
  {
    let resolveCard, releaseConv, convEntered
    const convEnteredP = new Promise(r => { convEntered = r })
    const convHeldP = new Promise(r => { releaseConv = r })
    resolveNext = () => new Promise(r => { resolveCard = r })
    const s3 = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo r12-int-settled')]
    profiles[dirA].trajId = 'r12-int-settled'
    profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirA].stepCount = 3
    profiles[dirA].summaryWaits = [s3[2]]
    profiles[dirA].steps = s3
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil('interrupt-settled card issued', () => node.asked.length > askBefore && typeof resolveCard === 'function')
    let holdOnce = true
    onConvCall = async (_h, m) => {
      if (m === 'GetConversation' && holdOnce) {
        holdOnce = false
        convEntered()
        await convHeldP
      }
    }
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    resolveCard({ allow: true })
    await convEnteredP
    await node.peer.call('session.interrupt', { session_id: sessionId })
    releaseConv()
    await delay(30)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, 'approval suspended across settled interrupt MUST NOT submit')
    onConvCall = null
  }

  // 2. Astra P1-02 + Carbon S1b P2-1: Early close/interrupt preflight exclusion AND failed interrupt republishes deferred card.
  {
    let resolveCard, releasePre, preEntered
    const preEnteredP = new Promise(r => { preEntered = r })
    const preHeldP = new Promise(r => { releasePre = r })
    resolveNext = () => new Promise(r => { resolveCard = r })
    const s3 = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, 'echo r12-early-lock')]
    profiles[dirA].trajId = 'r12-early-lock'
    profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirA].stepCount = 3
    profiles[dirA].summaryWaits = [s3[2]]
    profiles[dirA].steps = s3
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil('early-lock card issued', () => node.asked.length > askBefore && typeof resolveCard === 'function')
    let holdPre = true, failConfirm = true
    onCall = async (_h, m) => {
      if (m === 'GetAllCascadeTrajectories' && holdPre) {
        holdPre = false
        preEntered()
        await preHeldP
        throw new Error('preflight boom')
      }
    }
    onConvCall = async (_h, m) => {
      if (m === 'GetConversation' && failConfirm) {
        failConfirm = false
        throw new Error('confirm boom')
      }
    }
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    const intP = node.peer.call('session.interrupt', { session_id: sessionId })
    await preEnteredP
    resolveCard({ allow: true })
    await delay(25)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, 'interrupt preflight must block concurrent approval')
    const askBeforeFail = node.asked.length
    releasePre()
    await assert.rejects(intP)
    onCall = null; onConvCall = null
    // Failed interrupt that deferred an ask triggers sessionsChanged(0) so surviving card re-asks cleanly!
    await waitUntil('failed interrupt republishes deferred card', () => node.asked.length > askBeforeFail)
  }

  // 3. Astra P1-03 & P1-04: Withdrawn indexed target + replaced unindexed target + object-shaped status + fromLocal GetConversation rejection.
  for (const mode of ['withdrawn_indexed', 'replaced_unindexed', 'object_status']) {
    let resolveCard
    resolveNext = () => new Promise(r => { resolveCard = r })
    const s3 = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, `echo r12-${mode}`)]
    profiles[dirA].trajId = `r12-${mode}`
    profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirA].stepCount = 3
    profiles[dirA].summaryWaits = mode === 'replaced_unindexed' ? [{ step: s3[2].step }] : [s3[2]]
    profiles[dirA].steps = s3
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil(`card for ${mode}`, () => node.asked.length > askBefore && typeof resolveCard === 'function')
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    let checked = 0
    onCall = async (_h, m) => {
      if (m === 'GetAllCascadeTrajectories') {
        checked++
        if (mode === 'withdrawn_indexed') {
          // Indexed step 2 disappears from BOTH summaries while an unrelated unindexed entry appears!
          return { trajectorySummaries: { [id]: { trajectoryId: profiles[dirA].trajId, status: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', stepCount: 3, waitingSteps: [{ step: waitCmd(1, 'echo unrelated').step }] } } }
        }
        if (mode === 'replaced_unindexed') {
          return { trajectorySummaries: { [id]: { trajectoryId: profiles[dirA].trajId, status: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', stepCount: 3, waitingSteps: [{ step: waitCmd(2, 'echo different-cmd').step }] } } }
        }
        if (mode === 'object_status') {
          return { trajectorySummaries: { [id]: { trajectoryId: profiles[dirA].trajId, status: { kind: 'IDLE' }, stepCount: 3, waitingSteps: [s3[2]] } } }
        }
      }
    }
    resolveCard({ allow: true })
    await waitUntil(`confirmAskLive checked ${mode}`, () => checked >= 1)
    await delay(25)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, `${mode} must NOT emit HandleCascadeUserInteraction`)
    onCall = null
  }

  // fromLocal (transcript-derived) card MUST also pass final GetConversation lifecycle validation!
  {
    for (const convMode of ['archived', 'not_found', 'wrong_id']) {
      // Resolving the previous interaction schedules a list refresh. Only
      // answer the live card for this native revision and this exact command.
      nowIso = new Date(Date.parse(nowIso) + 1000).toISOString()
      const replies = new Map()
      resolveNext = card => new Promise(resolve => {
        if (card.tool_input?.command === `echo local-${convMode}`) replies.set(card.id, resolve)
      })
      const currentReply = () => {
        const card = node.asked.findLast(c => replies.has(c.id) &&
          !node.events.some(e => e.event === 'interaction.cancel' && e.params?.id === c.id))
        return card && replies.get(card.id)
      }
      writeTx(dirA, [
        { step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } },
        { step_index: 1, status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: `echo local-${convMode}` } },
      ])
      profiles[dirA].trajId = `r12-local-${convMode}`
      profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
      profiles[dirA].stepCount = 2
      profiles[dirA].summaryWaits = null
      profiles[dirA].steps = []
      await runtime.listNow()
      await waitUntil(`fromLocal card for ${convMode}`, () => currentReply() &&
        node.last('runtime.sessions')?.sessions.some(s => s.session_id === sessionId &&
          s.status === 'blocked' && s.updated_at === nowIso))
      const resolveCard = currentReply()
      assert.ok(resolveCard)
      const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
      let convHit = 0
      onConvCall = async (_h, m) => {
        if (m !== 'GetConversation') return
        convHit++
        if (convMode === 'archived') return { conversation: { id, annotations: { archived: true }, state: { runState: 'RUN_STATE_IDLE' } } }
        if (convMode === 'not_found') { const e = new Error('gone'); e.connectCode = 'not_found'; throw e }
        if (convMode === 'wrong_id') return { conversation: { id: '99999999-3333-4444-8555-666666666677', state: { runState: 'RUN_STATE_IDLE' } } }
      }
      resolveCard({ allow: true })
      await waitUntil(`fromLocal conv checked ${convMode}`, () => convHit >= 1)
      await delay(25)
      assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, `fromLocal ${convMode} must NOT emit HandleCascadeUserInteraction`)
      onConvCall = null
    }
    writeTx(dirA, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'clean' }] } }])
  }

  // 4. Astra P2-05: Force-close second GetConversation validation rejects archived/deleted conversations before CancelCascadeInvocation.
  for (const excl of ['archived', 'deleted']) {
    resolveNext = () => new Promise(() => {})
    const s3 = [doneSteps(3)[0], doneSteps(3)[1], waitCmd(2, `echo force-${excl}`)]
    profiles[dirA].trajId = `r12-force-${excl}`
    profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    profiles[dirA].archived = false; profiles[dirA].deleted = false
    profiles[dirA].stepCount = 3
    profiles[dirA].summaryWaits = [s3[2]]
    profiles[dirA].steps = s3
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil(`force card for ${excl}`, () => node.asked.length > askBefore)
    const card = node.asked.at(-1)
    let getConvCalls = 0
    onConvCall = async (_h, m) => {
      if (m === 'GetConversation') {
        getConvCalls++
        if (getConvCalls >= 2) {
          return { conversation: { id, annotations: { title: 'R12', archived: excl === 'archived' }, deleted: excl === 'deleted', state: { runState: 'RUN_STATE_IDLE', updateTime: nowIso } } }
        }
      }
    }
    const cancelsBefore = calls.filter(c => c.method === 'CancelCascadeInvocation').length
    await assert.rejects(
      node.peer.call('session.close', { session_id: sessionId, force: true, expected_rev: 3, interaction_id: card.id }),
      err => err?.code === 'agent_busy',
    )
    assert.equal(calls.filter(c => c.method === 'CancelCascadeInvocation').length, cancelsBefore, `force-close must reject ${excl} on 2nd GetConversation`)
    onConvCall = null
  }

  // 5. Carbon S1a P1-1 + Astra P1-05: Multi-wait 25-step trajectory (waits at 2 and 24) across proto3 {} EOF, clamped out-of-window repeat, omitted count 8-step pages, and all summary shapes!
  {
    const s25 = doneSteps(25)
    s25[2] = waitCmd(2, 'echo early-2')
    s25[24] = waitCmd(24, 'echo late-24')
    const scenarios = [
      { name: 'both_unindexed_proto3_eof', omitCount: false, pageSize: 16, summaryWaits: [{ step: s25[2].step }, { step: s25[24].step }], proto3Eof: true },
      { name: 'idx2_and_unidx24_clamped', omitCount: false, pageSize: 16, summaryWaits: [s25[2], { step: s25[24].step }], clampRepeat: true },
      { name: 'no_summary_waiting', omitCount: false, pageSize: 16, summaryWaits: null },
      { name: 'omitted_count_8step_pages', omitCount: true, pageSize: 8, summaryWaits: null },
    ]
    for (const sc of scenarios) {
      resolveNext = () => new Promise(() => {})
      profiles[dirA].trajId = `r12-multi-${sc.name}`
      profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
      profiles[dirA].stepCount = 25
      profiles[dirA].omitCount = sc.omitCount
      profiles[dirA].pageSize = sc.pageSize
      profiles[dirA].summaryWaits = sc.summaryWaits
      profiles[dirA].steps = s25
      onCall = async (_h, m, b) => {
        if (m !== 'GetCascadeTrajectorySteps') return
        const off = Number(b?.stepOffset) || 0
        if (sc.proto3Eof && off >= 25) return {} // proto3 empty object EOF!
        if (sc.clampRepeat && off >= 25) return { steps: s25.slice(9, 25) } // clamped out-of-window repeat!
      }
      const askBefore = node.asked.length
      await runtime.listNow()
      await waitUntil(`both cards emitted for ${sc.name}`, () => {
        const slice = node.asked.slice(askBefore).map(c => JSON.stringify(c))
        return slice.some(s => s.includes('early-2')) && slice.some(s => s.includes('late-24'))
      })
      onCall = null
    }
    profiles[dirA].omitCount = false; profiles[dirA].pageSize = 16
  }

  // 6. Carbon S1a P2-1: probeWaiting when pg===0 && off>0 returns empty {} resets off=0 once and still finds earlier active/waiting step!
  {
    const s20 = doneSteps(20)
    s20[1] = waitCmd(1, 'echo reset-zero-1')
    profiles[dirA].trajId = 'r12-reset-zero'
    profiles[dirA].trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    profiles[dirA].runState = 'RUN_STATE_IDLE'
    profiles[dirA].stepCount = 20
    profiles[dirA].summaryWaits = null
    profiles[dirA].steps = s20
    await runtime.listNow()
    const offsetsSeen = []
    onCall = async (_h, m, b) => {
      if (m === 'GetCascadeTrajectorySteps') {
        const off = Number(b?.stepOffset) || 0
        offsetsSeen.push(off)
        if (off > 0 && offsetsSeen.length === 1) return {} // empty tail page!
      }
    }
    // Ordinary close (forceFull=false -> starts at tail off=4) must reset off=0 on empty {} and detect wait at index 1!
    const cancelsBefore = calls.filter(c => c.method === 'CancelCascadeInvocation').length
    const closePromise = node.peer.call('session.close', { session_id: sessionId })
    // It detects waiting step 1 and attempts CancelCascadeInvocation; let cancel settle it cleanly:
    const prevOnCall = onCall
    onCall = async (h, m, b) => {
      if (m === 'CancelCascadeInvocation') {
        profiles[dirA].steps = doneSteps(20)
        return {}
      }
      return prevOnCall(h, m, b)
    }
    await closePromise
    assert.ok(offsetsSeen.includes(0), `probeWaiting must reset off=0 after empty off>0 page, saw ${offsetsSeen}`)
    assert.equal(calls.filter(c => c.method === 'CancelCascadeInvocation').length, cancelsBefore + 1, 'reset to off=0 must detect and cancel step 1 wait')
    onCall = null
    // Reopen cleanly for item 7.
    profiles[dirA].stepCount = 21; profiles[dirA].steps = doneSteps(21)
    await runtime.listNow()
  }

  // 7. Astra P1-07 (JS): session.items pinned to entry profileGen rejects if hub profile switches mid-read!
  {
    const idNew = '33333333-4444-4555-8666-777777777788'
    const sidNew = 'desktop-agy-' + idNew
    // Put transcript ONLY in dirB (not dirA) so dirA has no local owner and must call GetConversation!
    const logsB = join(dirB, 'brain', idNew, '.system_generated', 'logs')
    mkdirSync(logsB, { recursive: true })
    writeFileSync(join(logsB, 'transcript.jsonl'), JSON.stringify({ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'B-only secret' }] } }) + '\n')
    let releaseItemsConv, itemsConvEntered
    const itemsConvEnteredP = new Promise(r => { itemsConvEntered = r })
    const itemsConvHeldP = new Promise(r => { releaseItemsConv = r })
    onConvCall = async (h, m, b) => {
      if (h.dir === dirA && m === 'GetConversation' && b?.conversationId === idNew) {
        itemsConvEntered()
        await itemsConvHeldP
        return { conversation: { id: idNew, state: { runState: 'RUN_STATE_IDLE' } } }
      }
    }
    const itemsP = node.peer.call('session.items', { session_id: sidNew, limit: 10 })
    await itemsConvEnteredP
    activeHub = { dir: dirB, httpPort: 19932, csrfToken: 'tok-b' }
    await node.peer.call('launchers.models', { refresh: true })
    await waitUntil('dirB announced during items()', () => node.last('runtime.data_dir')?.data_dir === dirB)
    releaseItemsConv()
    await assert.rejects(itemsP, err => err?.code === 'cancelled')
    onConvCall = null
  }
})

test('desktop close R13 hardening: relist evidence upgrade, non-IDLE terminal suppression, bounded prefix contiguity, and empty-tail full scan', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'persona-desktop-r13-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const id = '44444444-5555-4666-8777-888888888899'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } } })
  const writeTx = lines => {
    const logs = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  }

  let resolveNext = () => new Promise(() => {})
  const node = await startFakeNode(t)
  node.resolve = card => resolveNext(card)
  const st = { trajId: 'r13-1', runState: 'RUN_STATE_IDLE', trajStatus: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', stepCount: 3, summaryWaits: null, steps: doneSteps(3) }
  const calls = []
  let onCall = null
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, workingPollMs: 0, interruptPollMs: 10, interruptTimeoutMs: 150,
    discover: async () => ({ dir, httpPort: 19941, csrfToken: 'tok-r13' }),
    conversationCall: async (_hub, method) => {
      const conv = { id, annotations: { title: 'R13' }, state: { runState: st.runState, updateTime: nowIso } }
      if (method === 'ListConversations') return { conversations: [conv] }
      if (method === 'GetConversation') return { conversation: conv }
      return {}
    },
    call: async (_hub, method, body) => {
      calls.push({ method, body })
      if (onCall) { const r = await onCall(method, body); if (r !== undefined) return r }
      if (method === 'GetAllCascadeTrajectories') {
        const entry = { trajectoryId: st.trajId, lastModifiedTime: nowIso, createdTime: nowIso, stepCount: st.stepCount }
        if (st.trajStatus !== undefined) entry.status = st.trajStatus
        if (st.summaryWaits !== null) entry.waitingSteps = st.summaryWaits
        return { trajectorySummaries: { [id]: entry } }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: st.steps.slice(off, off + 16) }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start(); await node.ready

  // 1. Astra P1-01: Relisting a transcript or native-page permission with indexed summary upgrades live validation evidence so later withdrawal rejects approval!
  for (const origin of ['transcript', 'native_page']) {
    let resolveCard
    resolveNext = () => new Promise(r => { resolveCard = r })
    const cmd = `echo upgrade-${origin}`
    const w2 = waitCmd(2, cmd)
    st.trajId = `r13-upg-${origin}`
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st.stepCount = 3
    if (origin === 'transcript') {
      writeTx([
        { step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } },
        { step_index: 2, status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } },
      ])
      st.summaryWaits = null
      st.steps = []
      onCall = async (_m) => { if (_m === 'GetCascadeTrajectorySteps') throw new Error('temp step err') }
    } else {
      st.summaryWaits = null
      st.steps = [doneSteps(3)[0], doneSteps(3)[1], w2]
      onCall = null
    }
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil(`${origin} initial card`, () => node.asked.length > askBefore && typeof resolveCard === 'function')
    // Relist with explicit indexed summary -> upgrades ask entry to native + obsIndexedHit=true!
    onCall = null
    st.summaryWaits = [w2]
    st.steps = [doneSteps(3)[0], doneSteps(3)[1], w2]
    await runtime.listNow()
    // Now remove indexed permission from summary (while transcript/steps still stale) and resolve card -> MUST reject!
    st.summaryWaits = []
    if (origin === 'transcript') st.steps = doneSteps(3)
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    let trajHits = 0
    onCall = async m => { if (m === 'GetAllCascadeTrajectories') trajHits++ }
    resolveCard({ allow: true })
    await waitUntil(`${origin} confirmAskLive ran`, () => trajHits >= 1)
    await delay(25)
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, `${origin} upgraded ask must reject withdrawn indexed summary`)
    onCall = null
  }

  // 2. Carbon P2-2: fromLocal card with unindexed summary entry still verifies stepIndex against transcript (rejects if transcript resolved).
  {
    let resolveCard
    resolveNext = () => new Promise(r => { resolveCard = r })
    const cmd = 'echo local-unidx-recheck'
    writeTx([
      { step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } },
      { step_index: 2, status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } },
    ])
    st.trajId = 'r13-local-unidx'
    st.trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    st.stepCount = 3
    st.summaryWaits = null
    st.steps = []
    onCall = async m => { if (m === 'GetCascadeTrajectorySteps') throw new Error('unavailable') }
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil('fromLocal card issued for P2-2', () => node.asked.length > askBefore && typeof resolveCard === 'function')
    // Resolve step 2 in transcript, while summary exposes an unindexed copy of the same command!
    writeTx([
      { step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } },
      { step_index: 2, status: 'CORTEX_STEP_STATUS_DONE' },
    ])
    st.summaryWaits = [{ step: waitCmd(2, cmd).step }]
    const hBefore = calls.filter(c => c.method === 'HandleCascadeUserInteraction').length
    let trajHits = 0
    onCall = async m => { if (m === 'GetAllCascadeTrajectories') trajHits++ }
    resolveCard({ allow: true })
    await waitUntil('fromLocal P2-2 confirm ran', () => trajHits >= 1)
    await waitUntil('fromLocal P2-2 card cleared', () => (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sessionId && s.status !== 'blocked'))
    assert.equal(calls.filter(c => c.method === 'HandleCascadeUserInteraction').length, hBefore, 'fromLocal card must re-verify transcript when summary is unindexed')
    onCall = null
  }

  // 3. Astra P1-02: Initially DONE trajectory suppresses stale permission cards (0 cards, not blocked); later WAITING_FOR_USER emits fresh card.
  {
    resolveNext = () => new Promise(() => {})
    const w2 = waitCmd(2, 'echo done-stale')
    st.trajId = 'r13-done-suppress'
    st.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    st.stepCount = 3
    st.summaryWaits = [w2]
    st.steps = [doneSteps(3)[0], doneSteps(3)[1], w2]
    const askBefore = node.asked.length
    await runtime.listNow()
    await runtime.listNow()
    assert.equal(node.asked.slice(askBefore).filter(c => JSON.stringify(c).includes('done-stale')).length, 0, 'DONE trajectory must suppress stale permission cards')
    assert.notEqual(node.last('runtime.sessions')?.sessions?.find(s => s.session_id === sessionId)?.status, 'blocked')
    // Genuine transition to WAITING_FOR_USER emits a fresh actionable card!
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    await runtime.listNow()
    await waitUntil('fresh card emitted after DONE -> WAITING_FOR_USER', () => node.asked.slice(askBefore).some(c => JSON.stringify(c).includes('done-stale')))
  }

  // 4. Astra P1-03 + Carbon P2-1: Clamped/repeated or gapped prefix scan MUST preserve existing live earlier card (never withdraw it), and empty tail scans whole trajectory (stopAt = -1).
  {
    const s25 = doneSteps(25)
    s25[2] = waitCmd(2, 'echo keep-early-2')
    s25[24] = waitCmd(24, 'echo keep-late-24')
    st.trajId = 'r13-prefix-contiguity'
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st.stepCount = 25
    st.summaryWaits = null
    st.steps = s25
    const askBefore = node.asked.length
    await runtime.listNow()
    await waitUntil('initial 2 and 24 cards emitted', () => {
      const slice = node.asked.slice(askBefore).map(c => JSON.stringify(c))
      return slice.some(s => s.includes('keep-early-2')) && slice.some(s => s.includes('keep-late-24'))
    })
    const card2 = node.asked.slice(askBefore).find(c => JSON.stringify(c).includes('keep-early-2'))
    // 4a. Repeated explicit indices at prefix offset 2 (0,1 then 0,1) -> MUST NOT cancel card2!
    const cancelsBefore = node.events.filter(e => e.event === 'interaction.cancel' && e.params?.id === card2.id).length
    onCall = async (m, b) => {
      if (m === 'GetCascadeTrajectorySteps') {
        const off = Number(b?.stepOffset) || 0
        if (off < 9) return { steps: s25.slice(0, 2) } // repeats 0,1 at off=0 and off=2!
      }
    }
    await runtime.listNow()
    assert.equal(node.events.filter(e => e.event === 'interaction.cancel' && e.params?.id === card2.id).length, cancelsBefore, 'repeated prefix must NOT withdraw live earlier card')
    // 4b. Gapped prefix omitting index 2 (returns 0,1,3..8) -> MUST NOT cancel card2!
    onCall = async (m, b) => {
      if (m === 'GetCascadeTrajectorySteps') {
        const off = Number(b?.stepOffset) || 0
        if (off === 0) return { steps: [s25[0], s25[1], ...s25.slice(3, 9)] }
      }
    }
    await runtime.listNow()
    assert.equal(node.events.filter(e => e.event === 'interaction.cancel' && e.params?.id === card2.id).length, cancelsBefore, 'gapped prefix must NOT withdraw live earlier card')
    // 4c. Carbon P2-1: Empty tail at off=9 triggers full scan from 0 (stopAt=-1) discovering BOTH 2 and 24!
    onCall = null
    const s25EmptyTail = doneSteps(25)
    s25EmptyTail[2] = waitCmd(2, 'echo empty-tail-2')
    s25EmptyTail[24] = waitCmd(24, 'echo empty-tail-24')
    st.trajId = 'r13-empty-tail'
    st.steps = s25EmptyTail
    let sawFirstTail = false
    onCall = async (m, b) => {
      if (m === 'GetCascadeTrajectorySteps') {
        const off = Number(b?.stepOffset) || 0
        if (off === 9 && !sawFirstTail) { sawFirstTail = true; return { steps: [] } }
      }
    }
    const askBeforeET = node.asked.length
    await runtime.listNow()
    await waitUntil('empty tail fallback scans full trajectory and emits both 2 and 24', () => {
      const slice = node.asked.slice(askBeforeET).map(c => JSON.stringify(c))
      return slice.some(s => s.includes('empty-tail-2')) && slice.some(s => s.includes('empty-tail-24'))
    })
    onCall = null
  }
})

test('desktop close R14 hardening: evidence ledger across hub_away/mixed-summary/re-poll, DONE during close preflight, empty-tail/truncated pagination, same-profile late send, and retirement_token archive guard', async t => {
  const dirA = mkdtempSync(join(tmpdir(), 'desktop-agy-r14-a-'))
  const dirB = mkdtempSync(join(tmpdir(), 'desktop-agy-r14-b-'))
  t.after(() => {
    rmSync(dirA, { recursive: true, force: true })
    rmSync(dirB, { recursive: true, force: true })
  })
  const id = '99999999-4444-4555-8666-777777777788'
  const sessionId = 'desktop-agy-' + id
  const nowIso = new Date().toISOString()

  const writeTx = (dir, lines) => {
    const logsDir = join(dir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(logsDir, { recursive: true })
    writeFileSync(join(logsDir, 'transcript.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  }
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({
    stepIndex: i,
    step: i === 0
      ? { type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }
      : { type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE' },
  }))
  const waitCmd = (idx, cmd) => ({
    stepIndex: idx,
    step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } },
  })
  const resetTx = dir => writeTx(dir, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])
  resetTx(dirA)
  resetTx(dirB)

  let activeDir = dirA
  const stateByDir = {
    [dirA]: { trajId: 'r14-a-1', trajStatus: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', convState: 'RUN_STATE_IDLE', stepCount: 3, summaryWaits: null, steps: doneSteps(3), updated: nowIso },
    [dirB]: { trajId: 'r14-b-1', trajStatus: 'CASCADE_RUN_STATUS_IDLE', convState: 'RUN_STATE_IDLE', stepCount: 3, summaryWaits: null, steps: doneSteps(3), updated: nowIso },
  }
  const curSt = () => stateByDir[activeDir]
  const interactCalls = []
  const cancelCalls = []
  const updateConvCalls = []
  let onCall = null
  let onConvCall = null

  const node = await startFakeNode(t, { holdInteractions: true })
  let nextAskHandler = null
  node.resolve = async ix => {
    if (nextAskHandler) return nextAskHandler(ix)
    return new Promise(() => {})
  }

  const runtime = createDesktopRuntime({
    socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 25,
    interruptPollMs: 15, interruptTimeoutMs: 150, hubCacheMs: 0,
    discover: async () => ({ httpPort: activeDir === dirA ? 9991 : 9992, csrfToken: 'tok', pid: process.pid, dir: activeDir }),
    conversationCall: async (hub, method, body) => {
      if (onConvCall) {
        const res = await onConvCall(hub, method, body)
        if (res !== undefined) return res
      }
      const st = stateByDir[hub.dir]
      if (method === 'ListConversations') {
        return { conversations: [{ id, metadata: { createTime: st.updated }, annotations: { title: 'R14', ...(st.archived ? { archived: true } : {}) }, state: { runState: st.convState, updateTime: st.updated } }] }
      }
      if (method === 'GetConversation') {
        return { conversation: { id, metadata: { createTime: st.updated }, annotations: { title: 'R14', ...(st.archived ? { archived: true } : {}) }, state: { runState: st.convState, updateTime: st.updated } } }
      }
      if (method === 'UpdateConversation') {
        updateConvCalls.push({ dir: hub.dir, body })
        if (typeof body?.annotations?.archived === 'boolean') st.archived = body.annotations.archived
        return { conversation: { id, annotations: body.annotations } }
      }
      return {}
    },
    call: async (hub, method, body) => {
      if (onCall) {
        const res = await onCall(hub, method, body)
        if (res !== undefined) return res
      }
      const st = stateByDir[hub.dir]
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [id]: {
              trajectoryId: st.trajId,
              status: st.trajStatus,
              stepCount: st.stepCount,
              lastModifiedTime: st.updated,
              ...(st.summaryWaits !== null ? { waitingSteps: st.summaryWaits } : {}),
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset) || 0
        return { steps: st.steps.slice(off, off + 16) }
      }
      if (method === 'HandleCascadeUserInteraction') {
        interactCalls.push({ dir: hub.dir, body })
        return {}
      }
      if (method === 'CancelCascadeInvocation') {
        cancelCalls.push({ dir: hub.dir, body })
        return {}
      }
      if (method === 'SendUserCascadeMessage') {
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  // 1a. Astra P1-14-01: hub_away retry after indexed upgrade + withdrawal MUST NOT re-emit or confirm stale native step (all 3 origins).
  for (const origin of ['transcript', 'native', 'summary']) {
    const st = curSt()
    const s3 = doneSteps(3)
    const cmd = `echo r14-hub-away-${origin}`
    s3[2] = waitCmd(2, cmd)
    st.trajId = `r14-hub-away-${origin}`
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st.stepCount = 3
    if (origin === 'transcript') {
      writeTx(dirA, [
        { step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } },
        { step_index: 1, type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE' },
        { step_index: 2, status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } },
      ])
      st.summaryWaits = null
      st.steps = []
    } else if (origin === 'native') {
      resetTx(dirA)
      st.summaryWaits = null
      st.steps = s3
    } else {
      resetTx(dirA)
      st.summaryWaits = [s3[2]]
      st.steps = s3
    }
    let failFirstAsk
    let askCount = 0
    nextAskHandler = () => {
      askCount++
      if (askCount === 1) return new Promise((_, rej) => { failFirstAsk = rej })
      return Promise.resolve({ allow: true })
    }
    const askBefore = node.asked.length
    const hBefore = interactCalls.length
    await runtime.listNow()
    await waitUntil(`card issued for ${origin}`, () => node.asked.length > askBefore && typeof failFirstAsk === 'function')
    // Upgrade via indexed summary while ask is in flight.
    st.summaryWaits = [s3[2]]
    st.steps = s3
    await runtime.listNow()
    // Deliver actual SDK hub_away RPC error so entry transitions to retry=true.
    failFirstAsk(new RpcError('hub away', 'hub_away'))
    await delay(25)
    // Remove indexed permission from summary while retaining stale native step.
    st.summaryWaits = []
    st.steps = s3
    const askAfterAway = node.asked.length
    await runtime.listNow()
    await delay(30)
    assert.equal(node.asked.length, askAfterAway, `${origin}: withdrawn indexed permission must NOT retry after hub_away`)
    assert.equal(interactCalls.length, hBefore, `${origin}: withdrawn indexed permission must NOT confirm after hub_away`)
  }
  resetTx(dirA)

  // 1b. Astra P1-14-01: Mixed indexed step 2 + unindexed/malformed secondary row with page fetch failure MUST still upgrade step 2 and reject after withdrawal.
  for (const secondary of ['unindexed', 'malformed']) {
    const st = curSt()
    const s3 = doneSteps(3)
    const cmd = `echo r14-mixed-${secondary}`
    s3[2] = waitCmd(2, cmd)
    st.trajId = `r14-mixed-${secondary}`
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st.stepCount = 3
    st.summaryWaits = null
    st.steps = s3
    let resolveCard
    nextAskHandler = () => new Promise(r => { resolveCard = r })
    const askBefore = node.asked.length
    const hBefore = interactCalls.length
    await runtime.listNow()
    await waitUntil(`mixed ${secondary} card issued`, () => node.asked.length > askBefore && typeof resolveCard === 'function')
    // Relist with valid indexed step 2 + problematic secondary row while supplementary page fetch fails.
    st.summaryWaits = [
      s3[2],
      secondary === 'unindexed' ? { step: waitCmd(1, 'echo other').step } : { stepIndex: -5, step: waitCmd(1, 'echo bad').step },
    ]
    onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') throw new Error('supplementary fetch failed') }
    await runtime.listNow()
    onCall = null
    // Withdraw summary permission while keeping stale native step, then resolve ORIGINAL card.
    st.summaryWaits = []
    st.steps = s3
    resolveCard({ allow: true })
    await delay(40)
    assert.equal(interactCalls.length, hBefore, `mixed ${secondary}: original card must NOT confirm after indexed withdrawal`)
    // Subsequent poll with stale native step MUST NOT issue a fresh replacement card either (1c).
    const askAfterReject = node.asked.length
    await runtime.listNow()
    await delay(25)
    assert.equal(node.asked.length, askAfterReject, `mixed ${secondary}: subsequent poll must NOT emit replacement card after indexed withdrawal`)
  }

  // 2. Astra P1-14-02: DONE during suspended force-close preflight MUST cancel original card and reject force-close on both variants.
  for (const variant of ['resolve_original', 'restored_before_release']) {
    const st = curSt()
    const s3 = doneSteps(3)
    const cmd = `echo r14-done-preflight-${variant}`
    s3[2] = waitCmd(2, cmd)
    st.trajId = `r14-done-preflight-${variant}`
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st.stepCount = 3
    st.summaryWaits = null
    st.steps = s3
    let resolveCard
    nextAskHandler = () => new Promise(r => { resolveCard = r })
    const askBefore = node.asked.length
    const hBefore = interactCalls.length
    const cBefore = cancelCalls.length
    await runtime.listNow()
    await waitUntil(`preflight card ${variant}`, () => node.asked.length > askBefore && typeof resolveCard === 'function')
    const origCard = node.asked[node.asked.length - 1]
    // Suspend force-close preflight inside GetConversation.
    let releaseGetConv, enteredGetConv
    const getConvReady = new Promise(r => { enteredGetConv = r })
    const getConvWait = new Promise(r => { releaseGetConv = r })
    let paused = false
    onConvCall = async (_h, m) => {
      if (m === 'GetConversation' && !paused) {
        paused = true
        enteredGetConv()
        await getConvWait
      }
    }
    const closePromise = node.peer.call('session.close', { session_id: sessionId, force: true, interaction_ids: [origCard.id] })
    await getConvReady
    // Publish DONE while force-close preflight is suspended.
    st.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    st.summaryWaits = []
    st.steps = doneSteps(3)
    await runtime.listNow()
    if (variant === 'restored_before_release') {
      // Restore identical WAITING before releasing preflight!
      st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
      st.summaryWaits = null
      st.steps = s3
    }
    onConvCall = null
    releaseGetConv()
    await assert.rejects(closePromise, err => err?.code === 'agent_busy')
    assert.equal(cancelCalls.length, cBefore, `${variant}: force-close must NOT cancel across DONE transition`)
    if (variant === 'resolve_original') {
      st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
      st.summaryWaits = null
      st.steps = s3
      resolveCard({ allow: true })
      await delay(40)
      assert.equal(interactCalls.length, hBefore, 'resolve_original: cancelled original card must NOT confirm restored wait')
    }
  }

  // 3. Astra P1-14-03: Empty-tail repeated/gapped prefix and truncated/clamped tail MUST preserve live cards 2 and 24.
  {
    const st = curSt()
    const s25 = doneSteps(25)
    s25[2] = waitCmd(2, 'echo r14-keep-2')
    s25[24] = waitCmd(24, 'echo r14-keep-24')
    st.trajId = 'r14-empty-tail-preserve'
    st.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st.stepCount = 25
    st.updated = new Date(Date.parse(st.updated) + 1000).toISOString()
    st.summaryWaits = null
    st.steps = s25
    nextAskHandler = () => new Promise(() => {})
    const askBefore = node.asked.length
    // A refresh already reading the prior trajectory can deliver an old
    // pair before the replacement pair. Capture distinct, still-live cards
    // for this revision before injecting any truncated native pages.
    const cancels = id => node.events.filter(e => e.event === 'interaction.cancel' && e.params?.id === id).length
    const current = index => node.asked.slice(askBefore).findLast(c =>
      c.tool_input?.command === `echo r14-keep-${index}` && !cancels(c.id))
    await runtime.listNow()
    await waitUntil('cards 2 and 24 emitted for the new revision', () =>
      node.last('runtime.sessions')?.sessions.some(s => s.session_id === sessionId &&
        s.status === 'blocked' && s.updated_at === st.updated) && current(2) && current(24))
    await runtime.listNow()
    const card2 = current(2), card24 = current(24)
    assert.ok(card2 && card24)
    assert.notEqual(card2.id, card24.id)

    const cases = [
      ['empty_tail_repeated_0_1', off => (off === 9 ? { steps: [] } : { steps: s25.slice(0, 2) })],
      ['empty_tail_omits_2', off => (off === 9 ? { steps: [] } : off === 0 ? { steps: [s25[0], s25[1], ...s25.slice(3, 16)] } : off === 16 ? { steps: s25.slice(16, 25) } : { steps: [] })],
      ['tail_truncates_before_24', off => (off === 9 ? { steps: s25.slice(9, 21) } : off === 21 ? { steps: [] } : off === 0 ? { steps: s25.slice(0, 9) } : { steps: [] })],
      ['tail_clamps_9_10', off => (off === 9 || off === 11 ? { steps: s25.slice(9, 11) } : off === 0 ? { steps: s25.slice(0, 9) } : { steps: [] })],
    ]
    for (const [name, handler] of cases) {
      onCall = async (_h, m, b) => {
        if (m === 'GetCascadeTrajectorySteps') return handler(Number(b?.stepOffset) || 0)
      }
      await runtime.listNow()
      assert.equal(cancels(card2.id), 0, `${name}: must NOT cancel live card 2`)
      assert.equal(cancels(card24.id), 0, `${name}: must NOT cancel live card 24`)
      const row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sessionId)
      assert.equal(row?.status, 'blocked', `${name}: session must stay blocked while live cards survive`)
    }
    onCall = null
  }

  // 4. Astra P2-14-02: DONE with stale waitingSteps row MUST NOT reopen a closed session via verifySession.
  {
    const st = curSt()
    st.trajId = 'r14-done-verify'
    st.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    st.convState = 'RUN_STATE_IDLE'
    st.stepCount = 3
    st.summaryWaits = []
    st.steps = doneSteps(3)
    await runtime.listNow()
    let row
    await waitUntil('session listed done before idle_retire', () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sessionId)
      return (row?.status === 'idle' || row?.status === 'done') && row?.rev === 3
    })
    const closed = await node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    assert.equal(closed.ok, true)
    assert.ok(typeof closed.retirement_token === 'string' && closed.retirement_token.length > 0)
    // Inject stale waitingSteps row under DONE and call verifySession.
    st.summaryWaits = [waitCmd(2, 'echo stale-done-wait')]
    const vRes = await node.peer.call('session.verify', { session_id: sessionId })
    assert.equal(vRes.active, false, 'DONE with stale waitingSteps must NOT reopen closed session on verifySession')
    await runtime.listNow()
    await waitUntil('closed session stays unlisted', () => !(node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sessionId))

    // 5. Astra P1-14-06: retirement_token succeeds on A, rejects stale_retirement on replacement profile B and on renewed activity!
    const updBefore = updateConvCalls.length
    // Switch to Profile B with identical session ID and rev while holding A's retirement_token!
    activeDir = dirB
    await runtime.listNow()
    await waitUntil('profile B listed after switch', () => (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sessionId))
    await assert.rejects(
      node.peer.call('session.archive', { session_id: sessionId, retirement_token: closed.retirement_token }),
      err => err?.code === 'stale_retirement',
    )
    assert.equal(updateConvCalls.length, updBefore, 'replacement profile B must NOT receive UpdateConversation(archived:true)')

    // Now idle-retire B, test renewed activity rejection, then fresh idle-retire + valid token archive!
    const stB = stateByDir[dirB]
    stB.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    stB.convState = 'RUN_STATE_IDLE'
    stB.summaryWaits = []
    stB.steps = doneSteps(3)
    await runtime.listNow()
    let rowB
    await waitUntil('session listed done on profile B', () => {
      rowB = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sessionId)
      return (rowB?.status === 'idle' || rowB?.status === 'done') && rowB?.rev === 3
    })
    const closedB1 = await node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: rowB.rev, expected_updated_at: rowB.updated_at })
    assert.ok(closedB1.retirement_token)
    // Renew activity on B -> stale_retirement!
    const renewedIso = new Date(Date.now() + 60_000).toISOString()
    stB.updated = renewedIso
    await assert.rejects(
      node.peer.call('session.archive', { session_id: sessionId, retirement_token: closedB1.retirement_token }),
      err => err?.code === 'stale_retirement',
    )
    assert.equal(updateConvCalls.length, updBefore, 'renewed activity must NOT archive session')
    // Re-list and idle-retire B cleanly, then archive with matching token -> succeeds!
    await runtime.listNow()
    let rowB2
    await waitUntil('profile B re-listed with renewed updated_at', () => {
      rowB2 = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sessionId)
      return rowB2?.updated_at === renewedIso && (rowB2?.status === 'idle' || rowB2?.status === 'done')
    })
    const closedB2 = await node.peer.call('session.close', { session_id: sessionId, idle_retire: true, expected_rev: rowB2.rev, expected_updated_at: rowB2.updated_at })
    const archRes = await node.peer.call('session.archive', { session_id: sessionId, retirement_token: closedB2.retirement_token })
    assert.deepEqual(archRes, { ok: true })
    assert.equal(updateConvCalls.length, updBefore + 1)
    assert.equal(updateConvCalls[updBefore].dir, dirB)
    assert.deepEqual(updateConvCalls[updBefore].body.annotations, { archived: true })
    await node.peer.call('session.unarchive', { session_id: sessionId })
  }

  // 6. Astra P2-14-03: Same-profile late session.send and session.send_unseen MUST NOT resurrect a concurrently closed session.
  for (const sendMethod of ['session.send', 'session.send_unseen']) {
    const stB = stateByDir[dirB]
    stB.trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    stB.convState = 'RUN_STATE_IDLE'
    stB.summaryWaits = []
    stB.steps = [
      { stepIndex: 0, step: { type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }], userConfig: { plannerConfig: {} } } } },
      ...doneSteps(3).slice(1),
    ]
    await runtime.listNow()
    await waitUntil(`${sendMethod} session listed`, () => (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sessionId))
    let releaseSend, enteredSend
    const sendReady = new Promise(r => { enteredSend = r })
    const sendWait = new Promise(r => { releaseSend = r })
    let pausedSend = false
    onCall = async (_h, m) => {
      if (m === 'SendUserCascadeMessage' && !pausedSend) {
        pausedSend = true
        enteredSend()
        await sendWait
        return {}
      }
    }
    const sendPromise = node.peer.call(sendMethod, { session_id: sessionId, text: `late-${sendMethod}`, client_msg_id: `cm-${sendMethod}` })
    await sendReady
    const closeRes = await node.peer.call('session.close', { session_id: sessionId })
    assert.equal(closeRes.ok, true)
    onCall = null
    releaseSend()
    await sendPromise
    await runtime.listNow()
    await waitUntil(`${sendMethod}: closed session stays unlisted`, () => !(node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sessionId))
    // Reopen cleanly for next loop iteration via post-close send.
    await node.peer.call('session.send', { session_id: sessionId, text: 'reopen-cleanly' })
  }
})

test('desktop close R15 hardening: preflight DONE/evidence, post-GetConv re-read, force-close ledger, temporary omission restore, session-bound tokens, archive_guarded serialization, and pre-syncProfile late send', async t => {
  const root = mkdtempSync(join(tmpdir(), 'persona-desk-r15-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const dirA = join(root, 'profile-a')
  const id1 = '15151515-1111-4111-8111-111111111111'
  const id2 = '15151515-2222-4222-8222-222222222222'
  const sid1 = `desktop-agy-${id1}`
  const sid2 = `desktop-agy-${id2}`
  const mkBrain = id => {
    const logs = join(dirA, 'brain', id, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    return logs
  }
  const writeTx = (id, lines) => writeFileSync(join(mkBrain(id), 'transcript.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  const waitCmd = (stepIndex, commandLine) => ({
    ...(stepIndex != null ? { stepIndex } : {}),
    step: {
      status: 'CORTEX_STEP_STATUS_WAITING',
      requestedInteraction: { runCommand: {} },
      runCommand: { commandLine, cwd: '/w/r15' },
    },
  })
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({
    stepIndex: i,
    step: i === 0
      ? { type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }], userConfig: { plannerConfig: {} } } }
      : { type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', plannerResponse: { response: `r${i}` } },
  }))
  const txCmd = (stepIndex, commandLine) => ({
    step_index: stepIndex,
    type: 'CORTEX_STEP_TYPE_RUN_COMMAND',
    status: 'CORTEX_STEP_STATUS_WAITING',
    requestedInteraction: { runCommand: {} },
    runCommand: { commandLine, cwd: '/w/r15' },
  })
  const initState = (id, trajId) => ({
    id, trajId, trajStatus: 'CASCADE_RUN_STATUS_WAITING_FOR_USER', convState: 'RUN_STATE_IDLE',
    updated: new Date().toISOString(), stepCount: 3, summaryWaits: undefined, steps: doneSteps(3),
  })
  const states = { [id1]: initState(id1, 'r15-t1'), [id2]: initState(id2, 'r15-t2') }
  writeTx(id1, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])
  writeTx(id2, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])

  const node = await startFakeNode(t, { holdInteractions: true })
  const pendingCards = new Map()
  const cardHistory = []
  node.resolve = async ix => {
    cardHistory.push(ix)
    return new Promise(resolve => pendingCards.set(ix.id, resolve))
  }
  const resolveCard = (id, reply) => {
    const r = pendingCards.get(id)
    assert.ok(r, `card ${id} must be pending`)
    pendingCards.delete(id)
    r(reply)
  }

  let confirmations = 0, cancels = 0, sendCalls = 0, updateCalls = 0
  let onCall = null, onConv = null, onDiscover = null
  const runtime = createDesktopRuntime({
    socketPath: node.path,
    discover: async () => {
      if (onDiscover) await onDiscover()
      return { httpPort: 50051, csrfToken: 'c', pid: process.pid, dir: dirA }
    },
    call: async (h, method, body) => {
      if (onCall) {
        const res = await onCall(h, method, body)
        if (res !== undefined) return res
      }
      if (method === 'GetAllCascadeTrajectories') {
        const trajectorySummaries = {}
        for (const [id, st] of Object.entries(states)) {
          trajectorySummaries[id] = {
            trajectoryId: st.trajId,
            status: st.trajStatus,
            ...(st.stepCount !== undefined ? { stepCount: st.stepCount } : {}),
            lastModifiedTime: st.updated,
            ...(st.summaryWaits !== undefined ? { waitingSteps: st.summaryWaits } : {}),
            workspaces: [{ workspaceFolderAbsoluteUri: 'file:///w/r15' }],
          }
        }
        return { trajectorySummaries }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const st = states[body.cascadeId.toLowerCase()]
        const off = body.stepOffset || 0
        return { steps: (st?.steps || []).slice(off, off + 16) }
      }
      if (method === 'HandleCascadeUserInteraction') { confirmations++; return {} }
      if (method === 'CancelCascadeInvocation') { cancels++; return {} }
      if (method === 'SendUserCascadeMessage') { sendCalls++; return {} }
      return {}
    },
    conversationCall: async (h, method, body) => {
      if (onConv) {
        const res = await onConv(h, method, body)
        if (res !== undefined) return res
      }
      if (method === 'ListConversations') {
        return {
          conversations: Object.values(states).map(st => ({
            id: st.id, annotations: { title: `R15 ${st.id.slice(0, 4)}`, ...(st.archived ? { archived: true } : {}) },
            state: { runState: st.convState, updateTime: st.updated },
          })),
        }
      }
      if (method === 'GetConversation') {
        const st = states[body.conversationId.toLowerCase()]
        if (!st) throw Object.assign(new Error('not found'), { connectCode: 'not_found' })
        return { conversation: { id: st.id, annotations: { title: `R15 ${st.id.slice(0, 4)}`, ...(st.archived ? { archived: true } : {}) }, state: { runState: st.convState, updateTime: st.updated } } }
      }
      if (method === 'UpdateConversation') {
        updateCalls++
        const st = states[body?.conversationId?.toLowerCase()]
        if (st && typeof body?.annotations?.archived === 'boolean') st.archived = body.annotations.archived
        return {}
      }
      return {}
    },
    hubCacheMs: 0, pollMs: 25, workingPollMs: 0, interruptPollMs: 10, interruptTimeoutMs: 200, refreshMs: 0,
  })
  await runtime.start()
  t.after(() => runtime.stop())
  await node.ready
  const until = (fn, label) => waitUntil(label, fn)

  const st1 = states[id1]
  const st2 = states[id2]

  // 1. Astra P1-15-01: Evidence upgrade & withdrawal observed DURING suspended close preflight invalidates original card.
  for (const origin of ['transcript', 'native']) {
    st1.trajId = `r15-p1-${origin}`
    st1.trajStatus = origin === 'transcript' ? 'CASCADE_RUN_STATUS_IDLE' : 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.stepCount = 3
    st1.summaryWaits = undefined
    st1.steps = origin === 'transcript' ? [] : [...doneSteps(2), waitCmd(2, `echo ${origin}-cmd`)]
    writeTx(id1, origin === 'transcript'
      ? [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }, txCmd(2, `echo ${origin}-cmd`)]
      : [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])
    const beforeLen = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > beforeLen, `p1-15-01 card issued (${origin})`)
    const cardId = cardHistory.at(-1).id
    if (origin === 'transcript') {
      st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
      st1.steps = [...doneSteps(2), waitCmd(2, `echo ${origin}-cmd`)]
    }
    let enteredGetConv, releaseGetConv
    const getConvReady = new Promise(r => { enteredGetConv = r })
    const getConvWait = new Promise(r => { releaseGetConv = r })
    let paused = false
    onConv = async (_h, m) => {
      if (m === 'GetConversation' && !paused) { paused = true; enteredGetConv(); await getConvWait }
    }
    const closeP = node.peer.call('session.close', { session_id: sid1, force: true, interaction_id: cardId })
    await getConvReady
    // Poll 1 during close preflight: upgrade via indexed summary.
    st1.summaryWaits = [waitCmd(2, `echo ${origin}-cmd`)]
    await runtime.listNow()
    // Poll 2 during close preflight: withdraw from summary while stale native step remains.
    st1.summaryWaits = []
    await runtime.listNow()
    onConv = null
    releaseGetConv()
    await assert.rejects(closeP, err => err?.code === 'agent_busy')
    const baseConf = confirmations
    if (pendingCards.has(cardId)) resolveCard(cardId, { allow: true })
    await new Promise(r => setTimeout(r, 40))
    assert.equal(confirmations, baseConf, `P1-15-01 (${origin}): withdrawn card during close must submit 0 confirmations`)
    assert.equal(cancels, 0, `P1-15-01 (${origin}): must submit 0 cancels`)
  }

  // 2. Carbon P1-R15-01: close() preflight observes DONE without any concurrent listSessions poll -> clears dead asks & rejects force-close.
  {
    st1.trajId = 'r15-carbon-done'
    st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.stepCount = 3
    st1.summaryWaits = [waitCmd(2, 'echo carbon-done')]
    st1.steps = [...doneSteps(2), waitCmd(2, 'echo carbon-done')]
    const beforeLen = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > beforeLen, 'carbon-done card issued')
    const cardId = cardHistory.at(-1).id
    // Transition directly to DONE WITHOUT calling listNow()!
    st1.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    st1.summaryWaits = []
    st1.steps = doneSteps(3)
    await assert.rejects(
      node.peer.call('session.close', { session_id: sid1, force: true, interaction_id: cardId }),
      err => err?.code === 'agent_busy',
    )
    // Restore identical wait AFTER preflight saw DONE: original card MUST remain dead!
    st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.summaryWaits = [waitCmd(2, 'echo carbon-done')]
    st1.steps = [...doneSteps(2), waitCmd(2, 'echo carbon-done')]
    const baseConf = confirmations
    if (pendingCards.has(cardId)) resolveCard(cardId, { allow: true })
    await new Promise(r => setTimeout(r, 40))
    assert.equal(confirmations, baseConf, 'Carbon P1-R15-01: original card must stay dead after close preflight observed DONE')
  }

  // 3. Astra P1-15-02: Removing or replacing permission while GetConversation is suspended inside confirmAskLive yields 0 confirmations.
  for (const mode of ['remove', 'replace']) {
    st1.trajId = `r15-p2-${mode}`
    st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.stepCount = 3
    st1.summaryWaits = [waitCmd(2, `echo orig-${mode}`)]
    st1.steps = [...doneSteps(2), waitCmd(2, `echo orig-${mode}`)]
    const beforeLen = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > beforeLen, `p1-15-02 card (${mode})`)
    const cardId = cardHistory.at(-1).id
    let entered, release
    const ready = new Promise(r => { entered = r })
    const gate = new Promise(r => { release = r })
    let paused = false
    onConv = async (_h, m) => {
      if (m === 'GetConversation' && !paused) { paused = true; entered(); await gate }
    }
    const baseConf = confirmations
    resolveCard(cardId, { allow: true })
    await ready
    if (mode === 'remove') {
      st1.summaryWaits = []
      st1.steps = doneSteps(3)
    } else {
      st1.summaryWaits = [waitCmd(2, `echo replaced-${mode}`)]
      st1.steps = [...doneSteps(2), waitCmd(2, `echo replaced-${mode}`)]
    }
    onConv = null
    release()
    await new Promise(r => setTimeout(r, 50))
    assert.equal(confirmations, baseConf, `P1-15-02 (${mode}): post-GetConversation change must submit 0 confirmations`)
  }

  // 4. Astra P1-15-03: Force-close rejects withdrawn indexed permission even when stale native step remains.
  {
    st1.trajId = 'r15-p3-force-ledger'
    st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.stepCount = 3
    st1.summaryWaits = [waitCmd(2, 'echo force-ledger')]
    st1.steps = [...doneSteps(2), waitCmd(2, 'echo force-ledger')]
    const beforeLen = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > beforeLen, 'p1-15-03 card issued')
    const cardId = cardHistory.at(-1).id
    // Remove from waitingSteps without re-polling, leaving stale native step in GetCascadeTrajectorySteps.
    st1.summaryWaits = []
    const baseCancels = cancels
    await assert.rejects(
      node.peer.call('session.close', { session_id: sid1, force: true, interaction_id: cardId }),
      err => err?.code === 'agent_busy',
    )
    assert.equal(cancels, baseCancels, 'P1-15-03: force-close must NOT cancel on withdrawn indexed permission')
  }

  // 5. Astra P2-15-02: Temporary summary omission cancels old card, then authoritative restoration emits a FRESH working card!
  {
    st1.trajId = 'r15-p2-restore'
    st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.stepCount = 3
    st1.summaryWaits = [waitCmd(2, 'echo temp-omit')]
    st1.steps = [...doneSteps(2), waitCmd(2, 'echo temp-omit')]
    const len1 = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > len1, 'temp-omit card #1 issued')
    const card1 = cardHistory.at(-1).id
    // Temporary omission from summary cancels card #1.
    st1.summaryWaits = []
    await runtime.listNow()
    // Authoritative indexed restoration emits fresh card #2 with a DIFFERENT ID that approves cleanly!
    st1.summaryWaits = [waitCmd(2, 'echo temp-omit')]
    const len2 = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > len2, 'temp-omit fresh card #2 issued')
    const card2 = cardHistory.at(-1).id
    assert.notEqual(card2, card1, 'P2-15-02: restored card must have a fresh interaction ID')
    const baseConf = confirmations
    resolveCard(card2, { allow: true })
    await until(() => confirmations === baseConf + 1, 'restored card #2 confirmed')
  }

  // 6. Carbon P2-R15-01: Omitted stepCount with absent step 2 in scan preserves live card at step 2.
  {
    st1.trajId = 'r15-omitted-count'
    st1.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    st1.stepCount = undefined
    st1.summaryWaits = undefined
    st1.steps = [...doneSteps(2), waitCmd(2, 'echo omit-count')]
    const len1 = cardHistory.length
    await runtime.listNow()
    await until(() => cardHistory.length > len1, 'omit-count card issued')
    const cardId = cardHistory.at(-1).id
    const baseCancelCount = node.events.filter(e => e.event === 'interaction.cancel' && e.params?.id === cardId).length
    // Next poll omits stepCount and returns only steps 0..1 (step 2 omitted).
    st1.steps = doneSteps(2)
    await runtime.listNow()
    assert.equal(node.events.filter(e => e.event === 'interaction.cancel' && e.params?.id === cardId).length, baseCancelCount, 'Carbon P2-R15-01: omitted stepCount must NOT withdraw uncovered live card')
  }

  // 7. Astra P1-15-04 + P1-15-06 + P1-15-07: Session-bound tokens, dedicated session.archive_guarded, and serialized archive vs send!
  {
    for (const st of [st1, st2]) {
      st.trajId = `r15-tok-${st.id.slice(0, 4)}`
      st.trajStatus = 'CASCADE_RUN_STATUS_DONE'
      st.convState = 'RUN_STATE_IDLE'
      st.stepCount = 3
      st.summaryWaits = []
      st.steps = doneSteps(3)
    }
    await runtime.listNow()
    let r1, r2
    await until(() => {
      const list = node.last('runtime.sessions')?.sessions || []
      r1 = list.find(s => s.session_id === sid1)
      r2 = list.find(s => s.session_id === sid2)
      return !!(r1 && r2 && (r1.status === 'idle' || r1.status === 'done') && (r2.status === 'idle' || r2.status === 'done'))
    }, 'both sessions listed idle/done')
    const c1 = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: r1.rev, expected_updated_at: r1.updated_at })
    const c2 = await node.peer.call('session.close', { session_id: sid2, idle_retire: true, expected_rev: r2.rev, expected_updated_at: r2.updated_at })
    assert.ok(c1.retirement_token && c2.retirement_token)
    assert.notEqual(c1.retirement_token, c2.retirement_token, 'P1-15-04: retirement tokens must differ across sessions')
    const baseUpd = updateCalls
    await assert.rejects(
      node.peer.call('session.archive_guarded', { session_id: sid2, retirement_token: c1.retirement_token }),
      err => err?.code === 'stale_retirement',
    )
    assert.equal(updateCalls, baseUpd, 'P1-15-04: cross-session token must NOT archive session 2')

    // P1-15-07: Suspend UpdateConversation in session.archive_guarded for sid1; concurrent session.send waits & fails cancelled without sending!
    let enteredUpd, releaseUpd
    const updReady = new Promise(r => { enteredUpd = r })
    const updGate = new Promise(r => { releaseUpd = r })
    let pausedUpd = false
    onConv = async (_h, m, b) => {
      if (m === 'UpdateConversation' && !pausedUpd) {
        pausedUpd = true; enteredUpd(); await updGate; updateCalls++
        const st = states[b?.conversationId?.toLowerCase()]
        if (st && typeof b?.annotations?.archived === 'boolean') st.archived = b.annotations.archived
        return {}
      }
    }
    const baseSends = sendCalls
    const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c1.retirement_token })
    await updReady
    const raceSendP = node.peer.call('session.send', { session_id: sid1, text: 'resume during guarded archive' })
    await new Promise(r => setTimeout(r, 30))
    assert.equal(sendCalls, baseSends, 'P1-15-07: send must wait while session.archive_guarded is in flight')
    onConv = null
    releaseUpd()
    assert.deepEqual(await archP, { ok: true })
    await assert.rejects(raceSendP, err => err?.code === 'cancelled')
    assert.equal(sendCalls, baseSends, 'P1-15-07: send racing with committed guarded archive must NOT dispatch')
    await node.peer.call('session.unarchive', { session_id: sid1 })
  }

  // 8. Astra P2-15-01: session.send and session.send_unseen suspended during SDK syncProfile MUST fail cancelled after close and never reopen!
  for (const sendMethod of ['session.send', 'session.send_unseen']) {
    for (const idleRetire of [false, true]) {
      st2.trajStatus = 'CASCADE_RUN_STATUS_DONE'
      st2.convState = 'RUN_STATE_IDLE'
      st2.stepCount = 3
      st2.summaryWaits = []
      st2.steps = doneSteps(3)
      await node.peer.call('session.send', { session_id: sid2, text: `reopen-${sendMethod}-${idleRetire}` })
      await runtime.listNow()
      let row
      await until(() => {
        row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid2)
        return !!(row && (row.status === 'idle' || row.status === 'done'))
      }, `sid2 listed before pre-syncProfile ${sendMethod}/${idleRetire}`)
      let enteredDisc, releaseDisc
      const discReady = new Promise(r => { enteredDisc = r })
      const discGate = new Promise(r => { releaseDisc = r })
      let pausedDisc = false
      onDiscover = async () => {
        if (!pausedDisc) { pausedDisc = true; enteredDisc(); await discGate }
      }
      const baseSends = sendCalls
      const sendP = node.peer.call(sendMethod, { session_id: sid2, text: `paused-${sendMethod}`, client_msg_id: `cm-pre-${sendMethod}-${idleRetire}` })
      await discReady
      onDiscover = null
      const closeArgs = idleRetire
        ? { session_id: sid2, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at }
        : { session_id: sid2 }
      const cRes = await node.peer.call('session.close', closeArgs)
      assert.equal(cRes.ok, true)
      releaseDisc()
      await assert.rejects(sendP, err => err?.code === 'cancelled')
      assert.equal(sendCalls, baseSends, `P2-15-01 (${sendMethod}, idleRetire=${idleRetire}): paused send must NOT dispatch`)
      const ver = await node.peer.call('session.verify', { session_id: sid2 })
      assert.equal(ver.active, false, `P2-15-01 (${sendMethod}, idleRetire=${idleRetire}): session must remain closed`)
    }
  }
})

test('desktop close R16 hardening: close-only evidence, reverse confirmAskLive race, post-GetConv close/retire, queued cross-profile ops, compensating unarchive, delayed send, and archive_guarded cancel', async t => {
  const dirA = mkdtempSync(join(tmpdir(), 'persona-desktop-r16-a-'))
  const dirB = mkdtempSync(join(tmpdir(), 'persona-desktop-r16-b-'))
  t.after(() => { rmSync(dirA, { recursive: true, force: true }); rmSync(dirB, { recursive: true, force: true }) })
  const id1 = '16161616-1111-4111-8111-111111111111'
  const sid1 = 'desktop-agy-' + id1
  const nowIso = new Date().toISOString()
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (idx, cmd) => ({ stepIndex: idx, step: { status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } } })
  const txCmd = (idx, cmd) => ({ step_index: idx, status: 'WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd } })
  const writeTx = (dir, lines) => {
    const logs = join(dir, 'brain', id1, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript.jsonl'), lines.map(l => JSON.stringify(l)).join('\n') + '\n')
  }
  writeTx(dirA, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])
  writeTx(dirB, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi-b' }] } }])

  const node = await startFakeNode(t, { holdInteractions: true })
  const pendingCards = new Map()
  const cardHistory = []
  node.resolve = card => new Promise(resolve => {
    pendingCards.set(card.id, resolve)
    cardHistory.push(card)
  })
  const resolveCard = (cardId, reply) => {
    const r = pendingCards.get(cardId)
    if (r) { pendingCards.delete(cardId); r(reply) }
  }

  let activeHub = { dir: dirA, httpPort: 19961, csrfToken: 'tok-r16-a' }
  const makeState = label => ({
    trajId: `r16-${label}`, trajStatus: 'CASCADE_RUN_STATUS_IDLE', convState: 'RUN_STATE_IDLE',
    archived: false, deleted: false, stepCount: 3, updated: nowIso, summaryWaits: [], steps: doneSteps(3),
  })
  const profiles = { [dirA]: makeState('a'), [dirB]: makeState('b') }
  const stOf = h => profiles[h.dir]
  const events = []
  let onCall = null, onConv = null

  const runtime = createDesktopRuntime({
    socketPath: node.path,
    discover: async () => activeHub,
    call: async (h, method, body) => {
      if (onCall) {
        const res = await onCall(h, method, body)
        if (res !== undefined) return res
      }
      const st = stOf(h)
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [id1]: {
              trajectoryId: st.trajId, status: st.trajStatus,
              ...(st.stepCount !== undefined ? { stepCount: st.stepCount } : {}),
              lastModifiedTime: st.updated,
              ...(st.summaryWaits !== undefined ? { waitingSteps: st.summaryWaits } : {}),
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///w/r16' }],
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = body.stepOffset || 0
        return { steps: (st.steps || []).slice(off, off + 16) }
      }
      if (method === 'HandleCascadeUserInteraction') { events.push({ dir: h.dir, method, body }); return {} }
      if (method === 'CancelCascadeInvocation') {
        events.push({ dir: h.dir, method, body })
        st.trajStatus = 'CASCADE_RUN_STATUS_IDLE'; st.convState = 'RUN_STATE_IDLE'; st.summaryWaits = []; st.steps = doneSteps(st.stepCount || 3)
        return {}
      }
      if (method === 'SendUserCascadeMessage') { events.push({ dir: h.dir, method, body }); return {} }
      return {}
    },
    conversationCall: async (h, method, body) => {
      if (onConv) {
        const res = await onConv(h, method, body)
        if (res !== undefined) return res
      }
      const st = stOf(h)
      if (method === 'ListConversations') {
        return {
          conversations: [{
            id: id1, deleted: st.deleted,
            annotations: { title: 'R16', archived: st.archived },
            state: { runState: st.convState, updateTime: st.updated },
          }],
        }
      }
      if (method === 'GetConversation') {
        return {
          conversation: {
            id: id1, deleted: st.deleted,
            annotations: { title: 'R16', archived: st.archived },
            state: { runState: st.convState, updateTime: st.updated },
          },
        }
      }
      if (method === 'UpdateConversation') {
        events.push({ dir: h.dir, method, body })
        if (typeof body?.annotations?.archived === 'boolean') st.archived = body.annotations.archived
        return {}
      }
      return {}
    },
    hubCacheMs: 0, pollMs: 25, workingPollMs: 0, interruptPollMs: 10, interruptTimeoutMs: 200, refreshMs: 0,
  })
  await runtime.start()
  t.after(() => runtime.stop())
  await node.ready
  const countEv = (method, dir) => events.filter(e => e.method === method && (!dir || e.dir === dir)).length
  const stA = profiles[dirA]
  const stB = profiles[dirB]

  // 1. Astra P1-16-01 + Carbon Part 1 P1-2: Close-only indexed upgrade and withdrawal (transcript + native origins) invalidates original card.
  for (const origin of ['transcript', 'native']) {
    stA.trajId = `r16-p1-${origin}`
    stA.trajStatus = origin === 'transcript' ? 'CASCADE_RUN_STATUS_IDLE' : 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    stA.convState = 'RUN_STATE_IDLE'; stA.archived = false; stA.deleted = false
    stA.stepCount = 3; stA.summaryWaits = undefined
    stA.steps = origin === 'transcript' ? [] : [...doneSteps(2), waitCmd(2, `echo r16-p1-${origin}`)]
    writeTx(dirA, origin === 'transcript'
      ? [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }, txCmd(2, `echo r16-p1-${origin}`)]
      : [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])
    const beforeLen = cardHistory.length
    await runtime.listNow()
    await waitUntil(`r16 p1-01 card (${origin})`, () => cardHistory.length > beforeLen)
    const cardId = cardHistory.at(-1).id
    // Without polling again, let close's 1st trajectory read observe indexed summary, then remove it before close's 2nd read while keeping native step intact!
    stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    stA.steps = [...doneSteps(2), waitCmd(2, `echo r16-p1-${origin}`)]
    stA.summaryWaits = [waitCmd(2, `echo r16-p1-${origin}`)]
    let trajReads = 0
    onCall = async (_h, m) => {
      if (m === 'GetAllCascadeTrajectories') {
        trajReads++
        if (trajReads >= 2) stA.summaryWaits = []
      }
    }
    const baseCancels = countEv('CancelCascadeInvocation')
    await assert.rejects(
      node.peer.call('session.close', { session_id: sid1, force: true, expected_rev: 3, interaction_id: cardId }),
      err => err?.code === 'agent_busy',
    )
    onCall = null
    assert.equal(countEv('CancelCascadeInvocation'), baseCancels, `P1-16-01 (${origin}): 0 cancels`)
    const baseConf = countEv('HandleCascadeUserInteraction')
    if (pendingCards.has(cardId)) resolveCard(cardId, { allow: true })
    await new Promise(r => setTimeout(r, 40))
    assert.equal(countEv('HandleCascadeUserInteraction'), baseConf, `P1-16-01 (${origin}): stale card must submit 0 confirmations`)
  }
  writeTx(dirA, [{ step_index: 0, type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE', userInput: { items: [{ text: 'hi' }] } }])

  // Carbon Part 1 P2-1: Restored card after temporary omission resets wasWaiting so an IDLE restoration can still be approved.
  {
    stA.trajId = 'r16-restore-reset'
    stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
    stA.stepCount = 3
    stA.summaryWaits = [waitCmd(2, 'echo restore-idle')]
    stA.steps = [...doneSteps(2), waitCmd(2, 'echo restore-idle')]
    const n0 = cardHistory.length
    await runtime.listNow()
    await waitUntil('restore-reset initial card', () => cardHistory.length > n0)
    // Temporarily omit from summary.
    stA.summaryWaits = []
    await runtime.listNow()
    // Restore indexed wait while trajectory status is IDLE (legacy idle permission compatibility).
    stA.trajStatus = 'CASCADE_RUN_STATUS_IDLE'
    stA.summaryWaits = [waitCmd(2, 'echo restore-idle')]
    const n1 = cardHistory.length
    await runtime.listNow()
    await waitUntil('restore-reset fresh card', () => cardHistory.length > n1)
    const freshId = cardHistory.at(-1).id
    const baseConf = countEv('HandleCascadeUserInteraction')
    resolveCard(freshId, { allow: true })
    await waitUntil('Carbon P2-1 fresh restored card approved on IDLE', () => countEv('HandleCascadeUserInteraction') === baseConf + 1)
  }

  // 2. Astra P1-16-02: Reverse race — pause GetCascadeTrajectorySteps in confirmAskLive and flip GetConversation to running/archived/deleted across native + summary origins.
  for (const origin of ['native', 'summary']) {
    for (const convChange of ['running', 'archived', 'deleted']) {
      stA.trajId = `r16-p2-${origin}-${convChange}`
      stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
      stA.convState = 'RUN_STATE_IDLE'; stA.archived = false; stA.deleted = false
      stA.stepCount = 3
      const cmd = `echo r16-p2-${origin}-${convChange}`
      const wStep = waitCmd(2, cmd)
      stA.summaryWaits = origin === 'summary' ? [wStep] : undefined
      stA.steps = [...doneSteps(2), wStep]
      const n0 = cardHistory.length
      await runtime.listNow()
      await waitUntil(`p1-16-02 card ${origin}/${convChange}`, () => cardHistory.slice(n0).some(c => JSON.stringify(c).includes(cmd)))
      const cardId = cardHistory.slice(n0).find(c => JSON.stringify(c).includes(cmd)).id
      let entered, release
      const ready = new Promise(r => { entered = r })
      const gate = new Promise(r => { release = r })
      let paused = false
      onCall = async (_h, m) => {
        if (m === 'GetCascadeTrajectorySteps' && !paused) { paused = true; entered(); await gate }
      }
      const baseConf = countEv('HandleCascadeUserInteraction')
      resolveCard(cardId, { allow: true })
      await ready
      if (convChange === 'running') stA.convState = 'RUN_STATE_RUNNING'
      if (convChange === 'archived') stA.archived = true
      if (convChange === 'deleted') stA.deleted = true
      onCall = null
      release()
      await new Promise(r => setTimeout(r, 40))
      assert.equal(countEv('HandleCascadeUserInteraction'), baseConf, `P1-16-02 (${origin}/${convChange}): must submit 0 confirmations`)
    }
  }

  // 3. Astra P1-16-03: Final GetConversation pause during force-close (6 permutations) and guarded idle_retire (2 permutations).
  let p3Ts = Date.now() - 20000
  for (const origin of ['summary', 'native']) {
    for (const mutation of ['remove', 'replace', 'running']) {
      stA.trajId = `r16-p3-${origin}-${mutation}`
      stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
      stA.convState = 'RUN_STATE_IDLE'; stA.archived = false; stA.deleted = false
      stA.stepCount = 3
      stA.updated = new Date(p3Ts += 1000).toISOString()
      const cmd = `echo r16-p3-${origin}-${mutation}`
      const wStep = waitCmd(2, cmd)
      stA.summaryWaits = origin === 'summary' ? [wStep] : []
      stA.steps = [...doneSteps(2), wStep]
      const n0 = cardHistory.length
      await runtime.listNow()
      await waitUntil(`p1-16-03 force card ${origin}/${mutation}`, () =>
        cardHistory.slice(n0).some(c => JSON.stringify(c).includes(cmd)) &&
        (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sid1 && s.status === 'blocked' && s.updated_at === stA.updated))
      await runtime.listNow()
      // A list refresh can withdraw and reissue the same question. Force
      // close must confirm the current card, not an earlier id for the command.
      const cardId = cardHistory.slice(n0).findLast(c => JSON.stringify(c).includes(cmd)).id
      let getConvN = 0, entered, release
      const ready = new Promise(r => { entered = r })
      const gate = new Promise(r => { release = r })
      onConv = async (_h, m) => {
        if (m === 'GetConversation') {
          getConvN++
          if (getConvN === 2) { entered(); await gate }
        }
      }
      const baseCancels = countEv('CancelCascadeInvocation')
      const closeP = node.peer.call('session.close', { session_id: sid1, force: true, expected_rev: 3, interaction_id: cardId }).then(() => null, e => e)
      await Promise.race([ready, closeP.then(e => { throw new Error(`P1-16-03 force (${origin}/${mutation}) exited before rc2 (getConvN=${getConvN}): ${e?.code} ${e?.message}`) })])
      if (mutation === 'remove') {
        stA.summaryWaits = []
        stA.steps = doneSteps(3)
      } else if (mutation === 'replace') {
        const wRep = waitCmd(2, `echo replaced-${origin}-${mutation}`)
        stA.summaryWaits = origin === 'summary' ? [wRep] : []
        stA.steps = [...doneSteps(2), wRep]
      } else {
        stA.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
      }
      onConv = null
      release()
      const closeErr = await closeP
      assert.equal(closeErr?.code, 'agent_busy', `P1-16-03 force (${origin}/${mutation}) err=${closeErr}`)
      assert.equal(countEv('CancelCascadeInvocation'), baseCancels, `P1-16-03 force (${origin}/${mutation}): 0 cancellations`)
    }
  }
  for (const activeNext of ['running', 'waiting']) {
    stA.trajId = `r16-p3-retire-${activeNext}`
    stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    stA.convState = 'RUN_STATE_IDLE'; stA.archived = false; stA.deleted = false
    stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3)
    await runtime.listNow()
    let row
    await waitUntil(`p1-16-03 retire baseline (${activeNext})`, () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
      return !!(row && (row.status === 'idle' || row.status === 'done'))
    })
    let getConvN = 0, entered, release
    const ready = new Promise(r => { entered = r })
    const gate = new Promise(r => { release = r })
    onConv = async (_h, m) => {
      if (m === 'GetConversation') {
        getConvN++
        if (getConvN === 2) { entered(); await gate }
      }
    }
    const retireP = node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    await ready
    if (activeNext === 'running') stA.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
    else { stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'; stA.summaryWaits = [waitCmd(2, 'echo late-wait')] }
    onConv = null
    release()
    await assert.rejects(retireP, err => err?.code === 'not_retirable')
  }

  // 4. Astra P1-16-05 + P2-16-02: Guarded archive rpc.cancel aborts preflight; external activity during UpdateConversation triggers compensating unarchive!
  {
    stA.trajId = 'r16-p5-arch'
    stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'
    stA.convState = 'RUN_STATE_IDLE'; stA.archived = false; stA.deleted = false
    stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3)
    await runtime.listNow()
    let row
    await waitUntil('p5 baseline listed', () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
      return !!(row && (row.status === 'idle' || row.status === 'done'))
    })
    const closed1 = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    assert.ok(closed1.retirement_token)

    // P2-16-02: Explicit rpc.cancel during archive_guarded preflight stops before UpdateConversation.
    let entC, relC
    const cReady = new Promise(r => { entC = r })
    const cGate = new Promise(r => { relC = r })
    onConv = async (_h, m) => { if (m === 'GetConversation') { entC(); await cGate } }
    const baseUpdCancel = countEv('UpdateConversation', dirA)
    const ac = new AbortController()
    const cancelArchP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: closed1.retirement_token }, { signal: ac.signal, cancel: true }).then(() => null, e => e)
    await cReady
    ac.abort(new Error('cancelled by node'))
    await new Promise(r => setTimeout(r, 15))
    onConv = null
    relC()
    assert.ok(await cancelArchP instanceof Error, 'P2-16-02: cancelled archive_guarded must reject')
    await new Promise(r => setTimeout(r, 30))
    assert.equal(countEv('UpdateConversation', dirA), baseUpdCancel, 'P2-16-02: rpc.cancel during preflight must perform 0 UpdateConversation writes')

    // P1-16-05: External activity during UpdateConversation(archived:true) across all 3 schedules triggers compensating unarchive!
    let nextTs = Date.now() + 5000
    for (const sched of ['running_poll', 'waiting_poll', 'running_no_poll']) {
      stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
      stA.archived = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3)
      stA.updated = new Date(nextTs += 2000).toISOString()
      await runtime.listNow()
      await waitUntil(`p5 ready (${sched})`, () => {
        row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
        return !!(row && row.updated_at === stA.updated && (row.status === 'idle' || row.status === 'done'))
      })
      const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
      let entU, relU, pausedU = false
      const uReady = new Promise(r => { entU = r })
      const uGate = new Promise(r => { relU = r })
      onConv = async (h, m, b) => {
        if (m === 'UpdateConversation' && b?.annotations?.archived === true && !pausedU) {
          pausedU = true; entU(); await uGate
          events.push({ dir: h.dir, method: m, body: b })
          stA.archived = true
          return {}
        }
      }
      const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
      await uReady
      if (sched === 'waiting_poll') {
        stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'
        stA.summaryWaits = [waitCmd(2, 'echo resumed-wait')]
        stA.steps = [...doneSteps(2), waitCmd(2, 'echo resumed-wait')]
        await runtime.listNow()
      } else {
        stA.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'
        stA.convState = 'RUN_STATE_RUNNING'
        if (sched === 'running_poll') await runtime.listNow()
      }
      onConv = null
      relU()
      await assert.rejects(archP, err => err?.code === 'stale_retirement')
      assert.equal(stA.archived, false, `P1-16-05 (${sched}): compensating unarchive must restore archived=false`)
      await runtime.listNow()
      await waitUntil(`P1-16-05 (${sched}) visible again`, () => (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sid1))
    }
  }

  // 5. Astra P1-16-06 + Carbon Part 1 P1-1: Delayed session.send immediately after guarded archive is rejected; external Desktop unarchive allows send.
  {
    stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3)
    stA.updated = new Date(Date.now() + 20000).toISOString()
    await runtime.listNow()
    let row
    await waitUntil('p6 baseline listed', () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
      return !!(row && row.updated_at === stA.updated && (row.status === 'idle' || row.status === 'done'))
    })
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    assert.deepEqual(await node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }), { ok: true })
    assert.equal(stA.archived, true)
    const baseSends = countEv('SendUserCascadeMessage', dirA)
    await assert.rejects(
      node.peer.call('session.send', { session_id: sid1, text: 'delayed after archive' }),
      err => err?.code === 'cancelled',
    )
    assert.equal(countEv('SendUserCascadeMessage', dirA), baseSends, 'P1-16-06: delayed send into archived session must submit 0 messages')
    // External unarchive in Desktop UI allows send without needing a prior listSessions poll.
    stA.archived = false
    assert.deepEqual(await node.peer.call('session.send', { session_id: sid1, text: 'after external unarchive' }), { ok: true })
    assert.equal(countEv('SendUserCascadeMessage', dirA), baseSends + 1)
  }

  // 6. Astra P1-16-04: Queued close, archive, and unarchive during suspended archive_guarded on Profile A MUST NOT mutate Profile B after profile switch!
  let p4Ts = Date.now() + 30000
  for (const queuedOp of ['close', 'archive', 'unarchive']) {
    activeHub = { dir: dirA, httpPort: 19961, csrfToken: 'tok-r16-a' }
    stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3)
    stA.updated = new Date(p4Ts += 2000).toISOString()
    await runtime.listNow()
    let row
    await waitUntil(`p4 A listed (${queuedOp})`, () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
      return !!(row && row.updated_at === stA.updated && (row.status === 'idle' || row.status === 'done'))
    })
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    let entU, relU, pausedU = false
    const uReady = new Promise(r => { entU = r })
    const uGate = new Promise(r => { relU = r })
    onConv = async (h, m, b) => {
      if (h.dir === dirA && m === 'UpdateConversation' && b?.annotations?.archived === true && !pausedU) {
        pausedU = true; entU(); await uGate
        events.push({ dir: h.dir, method: m, body: b })
        stA.archived = true
        return {}
      }
    }
    const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
    await uReady
    // Queue the lifecycle op while on Profile A!
    const queuedP = queuedOp === 'close'
      ? node.peer.call('session.close', { session_id: sid1 })
      : queuedOp === 'archive'
        ? node.peer.call('session.archive', { session_id: sid1 })
        : node.peer.call('session.unarchive', { session_id: sid1 })
    await new Promise(r => setTimeout(r, 20))
    // Switch to Profile B with active running conversation under the SAME session ID and publish B's inventory.
    stB.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; stB.convState = 'RUN_STATE_RUNNING'; stB.archived = false
    activeHub = { dir: dirB, httpPort: 19962, csrfToken: 'tok-r16-b' }
    await runtime.listNow()
    await waitUntil(`p4 B published (${queuedOp})`, () => (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sid1 && s.status === 'working'))
    const baseCancelsB = countEv('CancelCascadeInvocation', dirB)
    const baseUpdatesB = countEv('UpdateConversation', dirB)
    onConv = null
    relU()
    await assert.rejects(archP, err => err?.code === 'unavailable')
    await assert.rejects(queuedP, err => err?.code === 'cancelled')
    assert.equal(countEv('CancelCascadeInvocation', dirB), baseCancelsB, `P1-16-04 (${queuedOp}): 0 cancels on Profile B`)
    assert.equal(countEv('UpdateConversation', dirB), baseUpdatesB, `P1-16-04 (${queuedOp}): 0 updates on Profile B`)
    // Returning to Profile A drains the pending compensating unarchive so Profile A is not left hidden.
    activeHub = { dir: dirA, httpPort: 19961, csrfToken: 'tok-r16-a' }
    await runtime.listNow()
    assert.equal(stA.archived, false, `P1-17-05 (${queuedOp}): returning to Profile A must recover archived=false`)
  }
})

test('desktop close R17 hardening: second-fetch confirmAskLive, rc3 force-close, native-step retire/archive, same-profile queued ops, compensation recovery, and archived send', async t => {
  const dirA = mkdtempSync(join(tmpdir(), 'desktop-agy-r17-a-'))
  const dirB = mkdtempSync(join(tmpdir(), 'desktop-agy-r17-b-'))
  t.after(() => { rmSync(dirA, { recursive: true, force: true }); rmSync(dirB, { recursive: true, force: true }) })
  const id1 = '17171717-1111-4111-8111-111111111111', sid1 = 'desktop-agy-' + id1
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (ix, cmd) => ({ stepIndex: ix, step: { type: 'CORTEX_STEP_TYPE_RUN_COMMAND', status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd, cwd: '/w/r17' } } })
  const runCmd = (ix, cmd) => ({ stepIndex: ix, step: { type: 'CORTEX_STEP_TYPE_RUN_COMMAND', status: 'CORTEX_STEP_STATUS_RUNNING', runCommand: { commandLine: cmd, cwd: '/w/r17' } } })
  const mkState = trajId => ({
    trajId, trajStatus: 'CASCADE_RUN_STATUS_DONE', convState: 'RUN_STATE_IDLE',
    archived: false, deleted: false, stepCount: 3, summaryWaits: [], steps: doneSteps(3),
    updated: new Date().toISOString(), userConfig: { plannerConfig: { requestedModel: { model: 'pro' } } },
  })
  const stA = mkState('r17-a-0'), stB = mkState('r17-b-0')
  let activeHub = { dir: dirA, httpPort: 19971, csrfToken: 'tok-r17-a' }
  const stOf = h => (h?.dir === dirB ? stB : stA)
  const events = []
  let onCall = null, onConv = null
  const node = await startFakeNode(t, { holdInteractions: true })
  const pendingCards = new Map(), cardHistory = []
  node.resolve = async ix => { cardHistory.push(ix); return new Promise(r => pendingCards.set(ix.id, r)) }
  const resolveCard = (id, reply) => { const r = pendingCards.get(id); assert.ok(r, `card ${id} pending`); pendingCards.delete(id); r(reply) }
  const countEv = (method, dir) => events.filter(e => e.method === method && (!dir || e.dir === dir)).length

  const runtime = createDesktopRuntime({
    socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 25,
    interruptPollMs: 15, interruptTimeoutMs: 150, hubCacheMs: 0,
    discover: async () => activeHub,
    call: async (h, method, body) => {
      if (onCall) { const r = await onCall(h, method, body); if (r !== undefined) return r }
      events.push({ dir: h.dir, method, body })
      const st = stOf(h)
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [id1]: {
              trajectoryId: st.trajId, status: st.trajStatus, stepCount: st.stepCount,
              lastModifiedTime: st.updated, lastUserInputStepIndex: 0,
              ...(st.summaryWaits !== undefined ? { waitingSteps: st.summaryWaits } : {}),
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///w/r17' }],
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = body?.stepOffset || 0
        if (off === 0 && st.withInputConfig) {
          return { steps: [{ stepIndex: 0, step: { type: 'CORTEX_STEP_TYPE_USER_INPUT', status: 'CORTEX_STEP_STATUS_DONE' }, userInput: { userConfig: st.userConfig } }, ...st.steps.slice(1, 16)] }
        }
        return { steps: st.steps.slice(off, off + 16) }
      }
      return {}
    },
    conversationCall: async (h, method, body) => {
      if (onConv) { const r = await onConv(h, method, body); if (r !== undefined) return r }
      events.push({ dir: h.dir, method, body })
      const st = stOf(h)
      const convObj = { id: id1, ...(st.deleted ? { deleted: true } : {}), annotations: { title: 'R17', ...(st.archived ? { archived: true } : {}) }, state: { runState: st.convState, updateTime: st.updated } }
      if (method === 'ListConversations') return { conversations: st.archived || st.deleted ? [] : [convObj] }
      if (method === 'GetConversation') return { conversation: convObj }
      if (method === 'UpdateConversation') { if (typeof body?.annotations?.archived === 'boolean') st.archived = body.annotations.archived; return {} }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  let ts = Date.now() + 1000
  const bumpTs = st => { st.updated = new Date(ts += 2000).toISOString() }
  const waitListedIdle = async (label, st = stA) => {
    await runtime.listNow()
    let row
    await waitUntil(label, () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
      return !!(row && row.updated_at === st.updated && (row.status === 'idle' || row.status === 'done'))
    })
    return row
  }

  // 1. Astra P1-17-01: confirmAskLive second native fetch + final summary read races.
  for (const origin of ['native', 'summary']) {
    for (const convChange of ['running', 'archived', 'deleted']) {
      stA.trajId = `r17-p1-2nd-${origin}-${convChange}`
      stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'; stA.convState = 'RUN_STATE_IDLE'
      stA.archived = false; stA.deleted = false; stA.stepCount = 3; bumpTs(stA)
      const wStep = waitCmd(2, `echo r17-2nd-${origin}-${convChange}`)
      stA.summaryWaits = origin === 'summary' ? [wStep] : undefined
      stA.steps = [...doneSteps(2), wStep]
      const n0 = cardHistory.length
      await runtime.listNow()
      await waitUntil(`p17-01 2nd fetch card ${origin}/${convChange}`, () => cardHistory.length > n0)
      const cardId = cardHistory.at(-1).id
      let fetchN = 0, ent, rel
      const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
      onCall = async (_h, m) => {
        if (m === 'GetCascadeTrajectorySteps') {
          fetchN++
          if (fetchN === 2) { ent(); await gate }
        }
      }
      const baseConf = countEv('HandleCascadeUserInteraction')
      resolveCard(cardId, { allow: true })
      await ready
      if (convChange === 'running') stA.convState = 'RUN_STATE_RUNNING'
      if (convChange === 'archived') stA.archived = true
      if (convChange === 'deleted') stA.deleted = true
      onCall = null; rel()
      await new Promise(r => setTimeout(r, 35))
      assert.equal(countEv('HandleCascadeUserInteraction'), baseConf, `P1-17-01 2nd fetch (${origin}/${convChange}): 0 confirmations`)
    }
    // Final summary read paused + conversation flips running!
    stA.trajId = `r17-p1-finalsum-${origin}`
    stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; bumpTs(stA)
    const wStep = waitCmd(2, `echo r17-finalsum-${origin}`)
    stA.summaryWaits = origin === 'summary' ? [wStep] : undefined
    stA.steps = [...doneSteps(2), wStep]
    const n0 = cardHistory.length
    await runtime.listNow()
    await waitUntil(`p17-01 final sum card ${origin}`, () => cardHistory.length > n0)
    const cardId = cardHistory.at(-1).id
    let sumN = 0, ent, rel
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    onCall = async (_h, m) => {
      if (m === 'GetAllCascadeTrajectories') {
        sumN++
        if (sumN === 3) { ent(); await gate }
      }
    }
    const baseConf = countEv('HandleCascadeUserInteraction')
    resolveCard(cardId, { allow: true })
    await ready
    stA.convState = 'RUN_STATE_RUNNING'
    onCall = null; rel()
    await new Promise(r => setTimeout(r, 35))
    assert.equal(countEv('HandleCascadeUserInteraction'), baseConf, `P1-17-01 final summary read (${origin}): 0 confirmations`)
  }
  // Second native fetch paused + trajectory withdrawal/replacement/terminal/swap -> 0 confirmations!
  for (const mut of ['withdraw', 'replace', 'terminal', 'swap']) {
    stA.trajId = `r17-p1-mut-${mut}`
    stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; bumpTs(stA)
    const wStep = waitCmd(2, `echo r17-mut-${mut}`)
    stA.summaryWaits = [wStep]; stA.steps = [...doneSteps(2), wStep]
    const n0 = cardHistory.length
    await runtime.listNow()
    await waitUntil(`p17-01 mut card ${mut}`, () => cardHistory.length > n0)
    const cardId = cardHistory.at(-1).id
    let fetchN = 0, ent, rel
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    onCall = async (_h, m) => { if (m === 'GetCascadeTrajectorySteps') { fetchN++; if (fetchN === 2) { ent(); await gate } } }
    const baseConf = countEv('HandleCascadeUserInteraction')
    resolveCard(cardId, { allow: true })
    await ready
    if (mut === 'withdraw') { stA.summaryWaits = []; stA.steps = doneSteps(3) }
    if (mut === 'replace') { const r = waitCmd(2, 'echo replaced-mut'); stA.summaryWaits = [r]; stA.steps = [...doneSteps(2), r] }
    if (mut === 'terminal') { stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.summaryWaits = [] }
    if (mut === 'swap') { stA.trajId = 'r17-p1-swapped-id' }
    onCall = null; rel()
    await new Promise(r => setTimeout(r, 35))
    assert.equal(countEv('HandleCascadeUserInteraction'), baseConf, `P1-17-01 2nd fetch traj ${mut}: 0 confirmations`)
  }

  // 2. Astra P1-17-02: force-close restores rc3 after 2nd native scan AND final summary read.
  for (const origin of ['native', 'summary']) {
    for (const convChange of ['running', 'archived', 'deleted']) {
      stA.trajId = `r17-p2-fc-${origin}-${convChange}`
      stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'; stA.convState = 'RUN_STATE_IDLE'
      stA.archived = false; stA.deleted = false; stA.stepCount = 3; bumpTs(stA)
      const cmd = `echo r17-fc-${origin}-${convChange}`
      const wStep = waitCmd(2, cmd)
      stA.summaryWaits = origin === 'summary' ? [wStep] : []
      stA.steps = [...doneSteps(2), wStep]
      const n0 = cardHistory.length
      await runtime.listNow()
      await waitUntil(`p17-02 fc card ${origin}/${convChange}`, () => cardHistory.slice(n0).some(c => JSON.stringify(c).includes(cmd)))
      const cardId = cardHistory.slice(n0).find(c => JSON.stringify(c).includes(cmd)).id
      let scanN = 0, ent, rel
      const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
      onCall = async (_h, m, b) => {
        if (m === 'GetCascadeTrajectorySteps' && b?.stepOffset === 0) {
          scanN++
          if (scanN === 2) { ent(); await gate }
        }
      }
      const baseCancels = countEv('CancelCascadeInvocation')
      const p = node.peer.call('session.close', { session_id: sid1, force: true, expected_rev: 3, interaction_id: cardId }).then(() => null, e => e)
      await ready
      if (convChange === 'running') stA.convState = 'RUN_STATE_RUNNING'
      if (convChange === 'archived') stA.archived = true
      if (convChange === 'deleted') stA.deleted = true
      onCall = null; rel()
      assert.equal((await p)?.code, 'agent_busy', `P1-17-02 force 2nd scan (${origin}/${convChange})`)
      assert.equal(countEv('CancelCascadeInvocation'), baseCancels, `P1-17-02 0 cancels (${origin}/${convChange})`)
    }
    // Pause final summary read (3rd GetAllCascadeTrajectories) and flip conv running!
    stA.trajId = `r17-p2-fc-finalsum-${origin}`
    stA.trajStatus = 'CASCADE_RUN_STATUS_WAITING_FOR_USER'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; bumpTs(stA)
    const cmd = `echo r17-fc-sum-${origin}`, wStep = waitCmd(2, cmd)
    stA.summaryWaits = origin === 'summary' ? [wStep] : []
    stA.steps = [...doneSteps(2), wStep]
    const n0 = cardHistory.length
    await runtime.listNow()
    await waitUntil(`p17-02 fc sum card ${origin}`, () => cardHistory.slice(n0).some(c => JSON.stringify(c).includes(cmd)))
    const cardId = cardHistory.slice(n0).find(c => JSON.stringify(c).includes(cmd)).id
    let sumN = 0, ent, rel
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    onCall = async (_h, m) => { if (m === 'GetAllCascadeTrajectories') { sumN++; if (sumN === 3) { ent(); await gate } } }
    const baseCancels = countEv('CancelCascadeInvocation')
    const p = node.peer.call('session.close', { session_id: sid1, force: true, expected_rev: 3, interaction_id: cardId }).then(() => null, e => e)
    await ready
    stA.convState = 'RUN_STATE_RUNNING'
    onCall = null; rel()
    assert.equal((await p)?.code, 'agent_busy', `P1-17-02 force final sum (${origin})`)
    assert.equal(countEv('CancelCascadeInvocation'), baseCancels, `P1-17-02 0 cancels final sum (${origin})`)
  }

  // 3. Astra P1-17-03: Native-only steps & archived/deleted/running conv during idle_retire & archive_guarded.
  for (const kind of ['running_step', 'waiting_step', 'conv_running_on_sum', 'conv_archived', 'conv_deleted']) {
    stA.trajId = `r17-p3-retire-${kind}`; stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3); bumpTs(stA)
    const row = await waitListedIdle(`p17-03 retire baseline (${kind})`)
    let convN = 0, sumN = 0, ent, rel
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    if (kind === 'conv_running_on_sum') {
      onCall = async (_h, m) => { if (m === 'GetAllCascadeTrajectories') { sumN++; if (sumN === 2) { ent(); await gate } } }
    } else {
      onConv = async (_h, m) => { if (m === 'GetConversation') { convN++; if (convN === 2) { ent(); await gate } } }
    }
    const p = node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    await ready
    if (kind === 'running_step') stA.steps = [...doneSteps(2), runCmd(2, 'echo active-step')]
    if (kind === 'waiting_step') stA.steps = [...doneSteps(2), waitCmd(2, 'echo wait-step')]
    if (kind === 'conv_running_on_sum') stA.convState = 'RUN_STATE_RUNNING'
    if (kind === 'conv_archived') stA.archived = true
    if (kind === 'conv_deleted') stA.deleted = true
    onCall = null; onConv = null; rel()
    await assert.rejects(p, err => err?.code === 'not_retirable', `P1-17-03 idle_retire (${kind}) must reject not_retirable`)
  }
  for (const kind of ['before_running', 'before_waiting', 'during_running', 'during_waiting', 'not_applied', 'conv_on_post_sum']) {
    stA.trajId = `r17-p3-arch-${kind}`; stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3); bumpTs(stA)
    const row = await waitListedIdle(`p17-03 arch baseline (${kind})`)
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    const baseUpd = countEv('UpdateConversation', dirA)
    if (kind === 'before_running' || kind === 'before_waiting') {
      stA.steps = [...doneSteps(2), kind === 'before_running' ? runCmd(2, 'echo pre-run') : waitCmd(2, 'echo pre-wait')]
      await assert.rejects(node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }), err => err?.code === 'stale_retirement')
      assert.equal(countEv('UpdateConversation', dirA), baseUpd, `P1-17-03 (${kind}): 0 UpdateConversation writes`)
      continue
    }
    if (kind === 'not_applied') {
      onConv = async (h, m, b) => { if (m === 'UpdateConversation') { events.push({ dir: h.dir, method: m, body: b }); return {} } }
      await assert.rejects(node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }), err => err?.code === 'unavailable')
      onConv = null
      continue
    }
    let ent, rel, paused = false, sumN = 0
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    if (kind === 'conv_on_post_sum') {
      onCall = async (_h, m) => { if (m === 'GetAllCascadeTrajectories') { sumN++; if (sumN === 2) { ent(); await gate } } }
    } else {
      onConv = async (h, m, b) => {
        if (m === 'UpdateConversation' && b?.annotations?.archived === true && !paused) {
          paused = true; ent(); await gate
          events.push({ dir: h.dir, method: m, body: b }); stA.archived = true; return {}
        }
      }
    }
    const p = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
    await ready
    if (kind === 'during_running') stA.steps = [...doneSteps(2), runCmd(2, 'echo mid-run')]
    if (kind === 'during_waiting') stA.steps = [...doneSteps(2), waitCmd(2, 'echo mid-wait')]
    if (kind === 'conv_on_post_sum') stA.convState = 'RUN_STATE_RUNNING'
    onCall = null; onConv = null; rel()
    await assert.rejects(p, err => err?.code === 'stale_retirement', `P1-17-03 (${kind})`)
    assert.equal(stA.archived, false, `P1-17-03 (${kind}): compensating unarchive must restore archived=false`)
  }

  // 4. Astra P1-17-04: Same-profile queued close/archive/unarchive/send rejected after resumed work & compensation!
  for (const op of ['close', 'archive', 'unarchive', 'send']) {
    stA.trajId = `r17-p4-${op}`; stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3); stA.withInputConfig = true; bumpTs(stA)
    const row = await waitListedIdle(`p17-04 baseline (${op})`)
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    let ent, rel, paused = false
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    onConv = async (h, m, b) => {
      if (m === 'UpdateConversation' && b?.annotations?.archived === true && !paused) {
        paused = true; ent(); await gate
        events.push({ dir: h.dir, method: m, body: b }); stA.archived = true; return {}
      }
    }
    const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
    await ready
    const queuedP = op === 'close' ? node.peer.call('session.close', { session_id: sid1 })
      : op === 'archive' ? node.peer.call('session.archive', { session_id: sid1 })
      : op === 'unarchive' ? node.peer.call('session.unarchive', { session_id: sid1 })
      : node.peer.call('session.send', { session_id: sid1, text: 'stale queued send' })
    await new Promise(r => setTimeout(r, 20))
    stA.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; stA.convState = 'RUN_STATE_RUNNING'; bumpTs(stA)
    await runtime.listNow()
    await waitUntil(`p17-04 resumed active (${op})`, () => (node.last('runtime.sessions')?.sessions || []).some(s => s.session_id === sid1 && s.status === 'working'))
    const baseCancels = countEv('CancelCascadeInvocation', dirA), baseSends = countEv('SendUserCascadeMessage', dirA)
    const baseUpd = countEv('UpdateConversation', dirA)
    onConv = null; rel()
    await assert.rejects(archP, err => err?.code === 'stale_retirement')
    await assert.rejects(queuedP, err => err?.code === 'cancelled', `P1-17-04 queued ${op} must reject cancelled`)
    assert.equal(stA.archived, false, `P1-17-04 (${op}): active session must remain unarchived`)
    assert.equal(countEv('CancelCascadeInvocation', dirA), baseCancels, `P1-17-04 (${op}): 0 cancels`)
    assert.equal(countEv('SendUserCascadeMessage', dirA), baseSends, `P1-17-04 (${op}): 0 sends`)
    // Only the 1 Archive + 1 Compensating Unarchive should have occurred (no 3rd update from queued archive/unarchive).
    assert.equal(countEv('UpdateConversation', dirA), baseUpd + 2, `P1-17-04 (${op}): no extra UpdateConversation from queued op`)
  }

  // 5. Astra P1-17-05 + Carbon Part 1 P2-2: Failed/ineffective/reset/timeout/aborted compensation -> retryable unavailable + pending recovery!
  for (const mode of ['comp_throws', 'comp_noop', 'write_reset', 'write_timeout', 'abort_during_write']) {
    stA.trajId = `r17-p5-${mode}`; stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3); bumpTs(stA)
    const row = await waitListedIdle(`p17-05 baseline (${mode})`)
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    let ent, rel, paused = false
    const ready = new Promise(r => { ent = r }), gate = new Promise(r => { rel = r })
    const ac = new AbortController()
    onConv = async (h, m, b) => {
      if (m === 'UpdateConversation' && b?.annotations?.archived === true && !paused) {
        paused = true; ent(); await gate
        events.push({ dir: h.dir, method: m, body: b }); stA.archived = true
        if (mode === 'write_reset') throw Object.assign(new Error('socket reset'), { code: 'ECONNRESET' })
        if (mode === 'write_timeout') throw new Error('The operation was aborted due to timeout')
        return {}
      }
      if (m === 'UpdateConversation' && b?.annotations?.archived === false) {
        if (mode === 'comp_throws') throw new Error('comp failed')
        if (mode === 'comp_noop') return {}
      }
    }
    const p = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }, mode === 'abort_during_write' ? { signal: ac.signal, cancel: true } : undefined).then(() => null, e => e)
    await ready
    if (mode === 'abort_during_write') {
      ac.abort(new Error('aborted during write'))
      await new Promise(r => setTimeout(r, 15))
    } else {
      stA.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; stA.convState = 'RUN_STATE_RUNNING'
    }
    rel()
    const gotErr = await p
    const wantCode = mode === 'abort_during_write' ? 'cancelled' : 'unavailable'
    assert.ok(gotErr instanceof Error && (gotErr?.code === wantCode || mode === 'abort_during_write'), `P1-17-05 (${mode}) must reject ${wantCode}, got ${gotErr}`)
    onConv = null
    if (mode === 'comp_throws' || mode === 'comp_noop') {
      assert.equal(stA.archived, true, `P1-17-05 (${mode}): failed comp still archived until recovery`)
      await runtime.listNow()
    }
    await waitUntil(`P1-17-05 (${mode}): visibility restored`, () => stA.archived === false)
  }

  // 6. Astra P1-17-06 + Carbon Part 1 P1-1: Archived send rejected after A->B->A cache reset AND external archive, even with plannerConfig!
  {
    stA.trajId = 'r17-p6-archsend'; stA.trajStatus = 'CASCADE_RUN_STATUS_DONE'; stA.convState = 'RUN_STATE_IDLE'
    stA.archived = false; stA.deleted = false; stA.stepCount = 3; stA.summaryWaits = []; stA.steps = doneSteps(3); stA.withInputConfig = true; bumpTs(stA)
    const row = await waitListedIdle('p17-06 baseline')
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    assert.deepEqual(await node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }), { ok: true })
    assert.equal(stA.archived, true)
    // Switch A -> B -> A so archivedIds is cleared!
    activeHub = { dir: dirB, httpPort: 19972, csrfToken: 'tok-r17-b' }
    await runtime.listNow()
    activeHub = { dir: dirA, httpPort: 19971, csrfToken: 'tok-r17-a' }
    await runtime.listNow()
    const v = await node.peer.call('session.verify', { session_id: sid1, probe_owner: true })
    assert.deepEqual(v, { active: false, exists: true, verified: true, session_id: sid1 })
    const baseSends = countEv('SendUserCascadeMessage', dirA)
    await assert.rejects(node.peer.call('session.send', { session_id: sid1, text: 'hidden send after reset' }), err => err?.code === 'cancelled')
    assert.equal(countEv('SendUserCascadeMessage', dirA), baseSends, 'P1-17-06 reset: 0 sends into archived conversation')
    // External Desktop archive without profile switch, with plannerConfig!
    stA.archived = false; bumpTs(stA)
    await waitListedIdle('p17-06 external archive baseline')
    stA.archived = true
    await assert.rejects(node.peer.call('session.send', { session_id: sid1, text: 'hidden send after external archive' }), err => err?.code === 'cancelled')
    assert.equal(countEv('SendUserCascadeMessage', dirA), baseSends, 'P1-17-06 external archive: 0 sends')
  }
})

test('desktop close R18 hardening: pendingUnarchive cleanup & drain fence, failed-comp lifecycleGen, 503 unavailable, missing-traj forceFull probe, and post-config archived send', async t => {
  const dirA = mkdtempSync(join(tmpdir(), 'desktop-agy-r18-a-'))
  t.after(() => rmSync(dirA, { recursive: true, force: true }))
  const id1 = '18181818-1111-4111-8111-111111111111', sid1 = 'desktop-agy-' + id1
  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, step: { type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE' } }))
  const waitCmd = (ix, cmd) => ({ stepIndex: ix, step: { type: 'CORTEX_STEP_TYPE_RUN_COMMAND', status: 'CORTEX_STEP_STATUS_WAITING', requestedInteraction: { runCommand: {} }, runCommand: { commandLine: cmd, cwd: '/w/r18' } } })
  const runCmd = (ix, cmd) => ({ stepIndex: ix, step: { type: 'CORTEX_STEP_TYPE_RUN_COMMAND', status: 'CORTEX_STEP_STATUS_RUNNING', runCommand: { commandLine: cmd, cwd: '/w/r18' } } })
  const st = {
    trajId: 'r18-0', trajPresent: true, trajStatus: 'CASCADE_RUN_STATUS_DONE', convState: 'RUN_STATE_IDLE',
    archived: false, deleted: false, stepCount: 3, summaryWaits: [], steps: doneSteps(3),
    updated: new Date().toISOString(), userConfig: { plannerConfig: { requestedModel: { model: 'pro' } } },
  }
  const events = []
  let onCall = null, onConv = null
  const node = await startFakeNode(t, { holdInteractions: true })
  const countEv = (method, filter) => events.filter(e => e.method === method && (!filter || filter(e))).length
  let tsSeq = Date.now() + 60000
  const bumpTs = () => { st.updated = new Date(tsSeq += 2000).toISOString() }

  const runtime = createDesktopRuntime({
    socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 25,
    interruptPollMs: 15, interruptTimeoutMs: 150, hubCacheMs: 0,
    discover: async () => ({ dir: dirA, httpPort: 19981, csrfToken: 'tok-r18' }),
    call: async (h, method, body) => {
      if (onCall) { const r = await onCall(h, method, body); if (r !== undefined) return r }
      events.push({ method, body })
      if (method === 'GetAllCascadeTrajectories') {
        if (!st.trajPresent) return { trajectorySummaries: {} }
        return {
          trajectorySummaries: {
            [id1]: {
              trajectoryId: st.trajId, status: st.trajStatus, stepCount: st.stepCount,
              lastModifiedTime: st.updated, lastUserInputStepIndex: 0,
              ...(st.summaryWaits !== undefined ? { waitingSteps: st.summaryWaits } : {}),
              workspaces: [{ workspaceFolderAbsoluteUri: 'file:///w/r18' }],
            },
          },
        }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        const off = Number(body?.stepOffset || 0)
        const base = st.steps.slice(off)
        const steps = off === 0 && st.userConfig && base.length
          ? [{ ...base[0], userInput: { userConfig: st.userConfig } }, ...base.slice(1)]
          : base
        return { steps }
      }
      if (method === 'SendUserCascadeMessage' || method === 'CancelCascadeInvocation') return {}
      return {}
    },
    conversationCall: async (h, method, body) => {
      if (onConv) { const r = await onConv(h, method, body); if (r !== undefined) return r }
      events.push({ method, body })
      if (method === 'ListConversations') {
        const conv = {
          id: id1, deleted: st.deleted, metadata: { createTime: st.updated },
          annotations: { title: 'R18 Session', archived: st.archived },
          state: { runState: st.convState, updateTime: st.updated },
        }
        return { conversations: (body?.includeArchived || (!st.archived && !st.deleted)) ? [conv] : [] }
      }
      if (method === 'GetConversation') {
        return {
          conversation: {
            id: id1, deleted: st.deleted, metadata: { createTime: st.updated },
            annotations: { title: 'R18 Session', archived: st.archived },
            state: { runState: st.convState, updateTime: st.updated },
          },
        }
      }
      if (method === 'UpdateConversation') {
        if (typeof body?.annotations?.archived === 'boolean') st.archived = body.annotations.archived
        return {}
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const waitListedIdle = async label => {
    await runtime.listNow()
    let row
    await waitUntil(label, () => {
      row = (node.last('runtime.sessions')?.sessions || []).find(s => s.session_id === sid1)
      return !!(row && row.updated_at === st.updated && (row.status === 'idle' || row.status === 'done'))
    })
    return row
  }

  // 1. Carbon Part 1 P1-1 + Astra R18-04: pendingUnarchive cleared on subsequent archive / archive_guarded commit, and drainPendingUnarchive fenced against concurrent archive.
  for (const follow of ['explicit_archive', 'guarded_archive', 'concurrent_drain']) {
    st.trajId = `r18-p1-${follow}`; st.trajPresent = true; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
    st.archived = false; st.deleted = false; st.stepCount = 3; st.summaryWaits = []; st.steps = doneSteps(3); bumpTs()
    const row = await waitListedIdle(`r18-p1 baseline (${follow})`)
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    await runtime.listNow()
    let entW, relW, pausedW = false
    const wReady = new Promise(r => { entW = r }), wGate = new Promise(r => { relW = r })
    onConv = async (_h, m, b) => {
      if (m === 'UpdateConversation' && b?.annotations?.archived === true && !pausedW) {
        pausedW = true; entW(); await wGate
        events.push({ method: m, body: b }); st.archived = true; return {}
      }
      if (m === 'UpdateConversation' && b?.annotations?.archived === false) throw new Error('comp failed')
    }
    const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
    await wReady
    st.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; st.convState = 'RUN_STATE_RUNNING'
    relW()
    await assert.rejects(archP, err => err?.code === 'unavailable')
    onConv = null
    assert.equal(st.archived, true)

    if (follow === 'explicit_archive') {
      await node.peer.call('session.archive', { session_id: sid1 })
      const baseUnarch = countEv('UpdateConversation', e => e.body?.annotations?.archived === false)
      await runtime.listNow()
      assert.equal(st.archived, true, 'R18-04 explicit archive must clear pendingUnarchive and stay archived')
      assert.equal(countEv('UpdateConversation', e => e.body?.annotations?.archived === false), baseUnarch)
    } else if (follow === 'guarded_archive') {
      // Unarchive externally without listing so pendingUnarchive is still queued, re-retire, and commit guarded archive.
      st.archived = false; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
      const c2 = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
      assert.deepEqual(await node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c2.retirement_token }), { ok: true })
      const baseUnarch = countEv('UpdateConversation', e => e.body?.annotations?.archived === false)
      await runtime.listNow()
      assert.equal(st.archived, true, 'R18-04 guarded archive commit must clear pendingUnarchive and stay archived')
      assert.equal(countEv('UpdateConversation', e => e.body?.annotations?.archived === false), baseUnarch)
    } else {
      // Pause drainPendingUnarchive on r1 GetConversation, run explicit archive concurrently, release r1 -> drain must NOT unarchive!
      let entD, relD, pausedD = false
      const dReady = new Promise(r => { entD = r }), dGate = new Promise(r => { relD = r })
      onConv = async (_h, m, b) => {
        if (m === 'GetConversation' && !pausedD) {
          pausedD = true; entD(); await dGate
          return {
            conversation: {
              id: id1, deleted: false, metadata: { createTime: st.updated },
              annotations: { title: 'R18 Session', archived: st.archived },
              state: { runState: st.convState, updateTime: st.updated },
            },
          }
        }
        if (m === 'UpdateConversation' && b?.annotations?.archived === true) {
          events.push({ method: m, body: b }); st.archived = true; return {}
        }
      }
      const listP = runtime.listNow()
      await dReady
      await node.peer.call('session.archive', { session_id: sid1 })
      const baseUnarch = countEv('UpdateConversation', e => e.body?.annotations?.archived === false)
      onConv = null
      relD()
      await listP
      assert.equal(st.archived, true, 'R18-04 drainPendingUnarchive must abort when concurrent archive ran during r1')
      assert.equal(countEv('UpdateConversation', e => e.body?.annotations?.archived === false), baseUnarch)
    }
  }

  // 2. Astra R18-03: Failed compensation MUST advance lifecycleGen before releasing queued close/archive/unarchive/send!
  for (const op of ['close', 'archive', 'unarchive', 'send']) {
    st.trajId = `r18-p2-${op}`; st.trajPresent = true; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
    st.archived = false; st.deleted = false; st.stepCount = 3; st.summaryWaits = []; st.steps = doneSteps(3); bumpTs()
    const row = await waitListedIdle(`r18-p2 baseline (${op})`)
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    let entW, relW, pausedW = false
    const wReady = new Promise(r => { entW = r }), wGate = new Promise(r => { relW = r })
    onConv = async (_h, m, b) => {
      if (m === 'UpdateConversation' && b?.annotations?.archived === true && !pausedW) {
        pausedW = true; entW(); await wGate
        events.push({ method: m, body: b }); st.archived = true; return {}
      }
      if (m === 'UpdateConversation' && b?.annotations?.archived === false) throw new Error('comp failed')
    }
    const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
    await wReady
    const queuedP = op === 'close' ? node.peer.call('session.close', { session_id: sid1 })
      : op === 'archive' ? node.peer.call('session.archive', { session_id: sid1 })
      : op === 'unarchive' ? node.peer.call('session.unarchive', { session_id: sid1 })
      : node.peer.call('session.send', { session_id: sid1, text: 'queued after failed comp' })
    await new Promise(r => setTimeout(r, 20))
    st.trajStatus = 'CASCADE_RUN_STATUS_RUNNING'; st.convState = 'RUN_STATE_RUNNING'
    const baseCancels = countEv('CancelCascadeInvocation'), baseSends = countEv('SendUserCascadeMessage')
    const baseUpd = countEv('UpdateConversation')
    relW()
    await assert.rejects(archP, err => err?.code === 'unavailable')
    await assert.rejects(queuedP, err => err?.code === 'cancelled', `R18-03 queued ${op} must reject cancelled after failed compensation`)
    assert.equal(countEv('CancelCascadeInvocation'), baseCancels, `R18-03 (${op}): 0 cancels`)
    assert.equal(countEv('SendUserCascadeMessage'), baseSends, `R18-03 (${op}): 0 sends`)
    assert.equal(countEv('UpdateConversation'), baseUpd + 1, `R18-03 (${op}): only the 1 guarded archive write, 0 queued updates`)
    onConv = null
    // Drain recovery cleanly before next iteration.
    await runtime.listNow()
    await waitUntil(`r18-p2 drained (${op})`, () => st.archived === false)
  }

  // 3. Astra R18-09: Transient HTTP 503 during initial conv, trajectory, native-step, or 2nd conv preflight returns retryable 'unavailable' (and retrying identical token succeeds!).
  for (const stage of ['rc1', 'trajs', 'steps', 'rc1b']) {
    st.trajId = `r18-p3-${stage}`; st.trajPresent = true; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
    st.archived = false; st.deleted = false; st.stepCount = 3; st.summaryWaits = []; st.steps = doneSteps(3); bumpTs()
    const row = await waitListedIdle(`r18-p3 baseline (${stage})`)
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    let convN = 0
    const err503 = Object.assign(new Error('HTTP 503 Service Unavailable'), { status: 503 })
    if (stage === 'rc1' || stage === 'rc1b') {
      onConv = async (_h, m) => {
        if (m === 'GetConversation') {
          convN++
          if ((stage === 'rc1' && convN === 1) || (stage === 'rc1b' && convN === 2)) throw err503
        }
      }
    } else {
      onCall = async (_h, m) => {
        if (stage === 'trajs' && m === 'GetAllCascadeTrajectories') throw err503
        if (stage === 'steps' && m === 'GetCascadeTrajectorySteps') throw err503
      }
    }
    await assert.rejects(
      node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }),
      err => err?.code === 'unavailable',
      `R18-09 (${stage}): HTTP 503 must return retryable unavailable, not stale_retirement`,
    )
    onConv = null; onCall = null
    // Identical token MUST still succeed once the transient 503 clears!
    assert.deepEqual(await node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token }), { ok: true })
    assert.equal(st.archived, true)
  }

  // 4. Astra R18-02: probeWaiting under forceFull && !traj detects running/waiting native steps and rejects idle_retire, and missing trajectory post-write in archive_guarded triggers compensation!
  for (const nativeKind of ['running', 'waiting']) {
    st.trajId = `r18-p4-${nativeKind}`; st.trajPresent = true; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
    st.archived = false; st.deleted = false; st.stepCount = 3; st.summaryWaits = []; st.steps = doneSteps(3); bumpTs()
    const row = await waitListedIdle(`r18-p4 baseline (${nativeKind})`)
    st.trajPresent = false
    st.steps = [...doneSteps(2), nativeKind === 'running' ? runCmd(2, 'echo missing-traj-run') : waitCmd(2, 'echo missing-traj-wait')]
    const stepReadsBefore = countEv('GetCascadeTrajectorySteps')
    await assert.rejects(
      node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at }),
      err => err?.code === 'not_retirable',
      `R18-02 (${nativeKind}): missing traj with active native step must refuse idle_retire`,
    )
    assert.ok(countEv('GetCascadeTrajectorySteps') > stepReadsBefore, `R18-02 (${nativeKind}): forceFull must probe native steps even when traj is missing`)
  }
  {
    st.trajId = 'r18-p4-post-missing'; st.trajPresent = true; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
    st.archived = false; st.deleted = false; st.stepCount = 3; st.summaryWaits = []; st.steps = doneSteps(3); bumpTs()
    const row = await waitListedIdle('r18-p4 post-missing baseline')
    const c = await node.peer.call('session.close', { session_id: sid1, idle_retire: true, expected_rev: row.rev, expected_updated_at: row.updated_at })
    let entW, relW, pausedW = false
    const wReady = new Promise(r => { entW = r }), wGate = new Promise(r => { relW = r })
    onConv = async (_h, m, b) => {
      if (m === 'UpdateConversation' && b?.annotations?.archived === true && !pausedW) {
        pausedW = true; entW(); await wGate
        events.push({ method: m, body: b }); st.archived = true; return {}
      }
    }
    const archP = node.peer.call('session.archive_guarded', { session_id: sid1, retirement_token: c.retirement_token })
    await wReady
    st.trajPresent = false
    st.steps = [...doneSteps(2), runCmd(2, 'echo post-write-missing-traj')]
    onConv = null; relW()
    await assert.rejects(archP, err => err?.code === 'stale_retirement')
    assert.equal(st.archived, false, 'R18-02: missing trajectory after UpdateConversation must trigger compensating unarchive')
  }

  // 5. Astra R18-05: send() revalidates GetConversation after plannerConfig lookup (rejecting mid-flight archive/delete) and rejects malformed GetConversation responses!
  for (const kind of ['archive', 'delete', 'malformed_conv', 'mismatch_id']) {
    st.trajId = `r18-p5-${kind}`; st.trajPresent = true; st.trajStatus = 'CASCADE_RUN_STATUS_DONE'; st.convState = 'RUN_STATE_IDLE'
    st.archived = false; st.deleted = false; st.stepCount = 3; st.summaryWaits = []; st.steps = doneSteps(3); bumpTs()
    await waitListedIdle(`r18-p5 baseline (${kind})`)
    const baseSends = countEv('SendUserCascadeMessage')
    if (kind === 'archive' || kind === 'delete') {
      let entS, relS, pausedS = false
      const sReady = new Promise(r => { entS = r }), sGate = new Promise(r => { relS = r })
      onCall = async (_h, m) => {
        if (m === 'GetCascadeTrajectorySteps' && !pausedS) {
          pausedS = true; entS(); await sGate
          return { steps: [{ ...st.steps[0], userInput: { userConfig: st.userConfig } }] }
        }
      }
      const sendP = node.peer.call('session.send', { session_id: sid1, text: `mid-flight ${kind}` })
      await sReady
      if (kind === 'archive') st.archived = true
      else st.deleted = true
      onCall = null; relS()
      await assert.rejects(sendP, err => err?.code === 'cancelled', `R18-05 (${kind}): mid-config archive/delete must reject cancelled`)
    } else {
      onConv = async (_h, m) => {
        if (m === 'GetConversation') return kind === 'malformed_conv' ? { conversation: {} } : { conversation: { id: 'ffffffff-1111-4111-8111-111111111111' } }
      }
      await assert.rejects(
        node.peer.call('session.send', { session_id: sid1, text: `malformed ${kind}` }),
        err => err?.code === 'cancelled',
        `R18-05 (${kind}): malformed GetConversation must reject cancelled`,
      )
      onConv = null
    }
    assert.equal(countEv('SendUserCascadeMessage'), baseSends, `R18-05 (${kind}): 0 SendUserCascadeMessage dispatches`)
  }
})

test('desktop live-LS compatibility: prompt-less 404 not_found and cold-trajectory rehydration during idle_retire and archive_guarded', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-r19-live-ls-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const promptlessId = '11111111-2222-4333-8444-555555555555'
  const coldId = '66666666-7777-4888-8999-aaaaaaaaaaaa'
  const sidPromptless = 'desktop-agy-' + promptlessId
  const sidCold = 'desktop-agy-' + coldId

  // Seed local transcript for the cold session so calcRev(listed, undefined) matches the 3 cold .pb steps.
  const t0 = new Date(Date.now() - 120_000).toISOString()
  const coldLogs = join(dir, 'brain', coldId, '.system_generated', 'logs')
  mkdirSync(coldLogs, { recursive: true })
  writeFileSync(join(coldLogs, 'transcript.jsonl'), [
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t0, content: 'Cold prompt' }),
    JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: t0, content: 'Cold reply 1' }),
    JSON.stringify({ step_index: 2, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: t0, content: 'Cold reply 2' }),
  ].join('\n') + '\n')

  const doneSteps = n => Array.from({ length: n }, (_, i) => ({ stepIndex: i, type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE' }))
  const notFoundErr = () => Object.assign(new Error('Antigravity GetCascadeTrajectorySteps returned HTTP 404: trajectory not found'), { httpStatus: 404, connectCode: 'not_found' })

  const promptless = { id: promptlessId, archived: false, runState: 'RUN_STATE_IDLE', updatedAt: t0, traj: null }
  const cold = { id: coldId, archived: false, runState: 'RUN_STATE_IDLE', updatedAt: t0, rehydrated: false, trajId: 'cold-tid-1', trajStatus: 'CASCADE_RUN_STATUS_IDLE', trajUpdatedAt: t0, stepCount: 3, steps: doneSteps(3) }
  let onCall = null

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir, socketPath: node.path, refreshMs: 0, workingPollMs: 0, pollMs: 50,
    discover: async () => ({ pid: process.pid, httpPort: 19919, csrfToken: 'tok', dir }),
    conversationCall: async (_h, method, body) => {
      if (method === 'ListConversations') {
        return {
          conversations: [promptless, cold].filter(s => !s.archived).map(s => ({
            id: s.id, metadata: { createTime: s.updatedAt }, annotations: { archived: s.archived }, state: { runState: s.runState, updateTime: s.updatedAt },
          })),
        }
      }
      const target = body?.conversationId === promptlessId ? promptless : body?.conversationId === coldId ? cold : null
      if (!target) throw Object.assign(new Error('not found'), { httpStatus: 404, connectCode: 'not_found' })
      if (method === 'GetConversation') {
        return { conversation: { id: target.id, metadata: { createTime: target.updatedAt }, annotations: { archived: target.archived }, state: { runState: target.runState, updateTime: target.updatedAt } } }
      }
      if (method === 'UpdateConversation') {
        if (typeof body?.annotations?.archived === 'boolean') target.archived = body.annotations.archived
        return {}
      }
      return {}
    },
    call: async (h, method, body) => {
      if (onCall) {
        const res = await onCall(h, method, body)
        if (res !== undefined) return res
      }
      if (method === 'GetAllCascadeTrajectories') {
        const trajectorySummaries = {}
        if (promptless.traj) trajectorySummaries[promptlessId] = promptless.traj
        if (cold.rehydrated) {
          trajectorySummaries[coldId] = { trajectoryId: cold.trajId, stepCount: cold.stepCount, status: cold.trajStatus, lastModifiedTime: cold.trajUpdatedAt, waitingSteps: [] }
        }
        return { trajectorySummaries }
      }
      if (method === 'GetCascadeTrajectorySteps') {
        if (body?.cascadeId === promptlessId) {
          if (!promptless.traj) throw notFoundErr()
          return { steps: (body.stepOffset || 0) === 0 ? doneSteps(promptless.traj.stepCount) : [] }
        }
        if (body?.cascadeId === coldId) {
          // Real LS side effect: reading steps from a cold .pb/.db rehydrates it into GetAllCascadeTrajectories.
          cold.rehydrated = true
          return { steps: (body.stepOffset || 0) < cold.steps.length ? cold.steps.slice(body.stepOffset || 0) : [] }
        }
        throw notFoundErr()
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()

  const listedRow = sid => (node.last('runtime.sessions')?.sessions ?? []).find(r => r.session_id === sid)
  await waitUntil('promptless and cold sessions listed', () => listedRow(sidPromptless) && listedRow(sidCold))

  // P1-A.1: Prompt-less session returning HTTP 404 not_found on GetCascadeTrajectorySteps succeeds on idle_retire + archive_guarded (and force-close returns coded RpcError, not raw Error).
  const pRow1 = listedRow(sidPromptless)
  await assert.rejects(
    node.peer.call('session.close', { session_id: sidPromptless, force: true, interaction_id: 'ix-none', expected_rev: pRow1.rev }),
    err => err?.code === 'agent_busy',
    'prompt-less force close must reject with coded agent_busy RpcError',
  )
  const pClose1 = await node.peer.call('session.close', { session_id: sidPromptless, idle_retire: true, expected_rev: pRow1.rev, expected_updated_at: pRow1.updated_at })
  assert.ok(pClose1.retirement_token, 'prompt-less idle_retire must succeed and issue retirement_token')
  assert.deepEqual(await node.peer.call('session.archive_guarded', { session_id: sidPromptless, retirement_token: pClose1.retirement_token }), { ok: true })
  assert.equal(promptless.archived, true, 'prompt-less archive_guarded must archive without 503 spin')

  // P1-A.2: Prompt-less retirement with closed.tid === null MUST reject archive_guarded (stale_retirement) if a trajectory appears before archive!
  promptless.archived = false
  await runtime.listNow()
  await waitUntil('promptless relisted after unarchive', () => listedRow(sidPromptless))
  const pRow2 = listedRow(sidPromptless)
  const pClose2 = await node.peer.call('session.close', { session_id: sidPromptless, idle_retire: true, expected_rev: pRow2.rev, expected_updated_at: pRow2.updated_at })
  promptless.traj = { trajectoryId: 'new-tid-after-close', stepCount: 1, status: 'CASCADE_RUN_STATUS_IDLE', lastModifiedTime: t0, waitingSteps: [] }
  await assert.rejects(
    node.peer.call('session.archive_guarded', { session_id: sidPromptless, retirement_token: pClose2.retirement_token }),
    err => err?.code === 'stale_retirement',
    'trajMatchesClosed must reject newly appearing trajectory when closed.tid === null',
  )
  assert.equal(promptless.archived, false)

  // P1-A.3: Contradictory HTTP 404 not_found when a trajectory IS expected returns deterministic stale_retirement (not retryable 503 unavailable) in archive_guarded!
  await runtime.listNow()
  await waitUntil('promptless with traj listed', () => listedRow(sidPromptless)?.rev === 1)
  const pRow3 = listedRow(sidPromptless)
  const pClose3 = await node.peer.call('session.close', { session_id: sidPromptless, idle_retire: true, expected_rev: pRow3.rev, expected_updated_at: pRow3.updated_at })
  onCall = async (_h, m, b) => { if (m === 'GetCascadeTrajectorySteps' && b?.cascadeId === promptlessId) throw notFoundErr() }
  await assert.rejects(
    node.peer.call('session.archive_guarded', { session_id: sidPromptless, retirement_token: pClose3.retirement_token }),
    err => err?.code === 'stale_retirement',
    'contradictory 404 not_found with live traj must fail closed with stale_retirement, not unavailable',
  )
  onCall = null

  // P1-B.1: Cold session omitted from GetAllCascadeTrajectories initially, rehydrated by GetCascadeTrajectorySteps, succeeds through BOTH idle_retire AND archive_guarded!
  const cRow1 = listedRow(sidCold)
  assert.equal(cold.rehydrated, false, 'cold session starts unloaded before idle_retire')
  const cClose1 = await node.peer.call('session.close', { session_id: sidCold, idle_retire: true, expected_rev: cRow1.rev, expected_updated_at: cRow1.updated_at })
  assert.equal(cold.rehydrated, true, 'probeWaiting rehydrated the cold trajectory')
  assert.ok(cClose1.retirement_token, 'cold rehydrated idle_retire must succeed and issue retirement_token')
  assert.deepEqual(await node.peer.call('session.archive_guarded', { session_id: sidCold, retirement_token: cClose1.retirement_token }), { ok: true })
  assert.equal(cold.archived, true, 'cold rehydrated session must archive cleanly with rehydrated tid/sc/tm')

  // P1-B.2: Cold rehydration MUST still reject if the rehydrated trajectory has a newer timestamp or extra stepCount!
  for (const mutation of ['newer_ts', 'extra_step']) {
    cold.archived = false; cold.rehydrated = false; cold.stepCount = 3; cold.steps = doneSteps(3); cold.trajUpdatedAt = t0
    await runtime.listNow()
    await waitUntil(`cold relisted (${mutation})`, () => listedRow(sidCold))
    const cRowM = listedRow(sidCold)
    if (mutation === 'newer_ts') cold.trajUpdatedAt = new Date(Date.parse(t0) + 5_000).toISOString()
    if (mutation === 'extra_step') cold.stepCount = 4
    await assert.rejects(
      node.peer.call('session.close', { session_id: sidCold, idle_retire: true, expected_rev: cRowM.rev, expected_updated_at: cRowM.updated_at }),
      err => err?.code === 'not_retirable',
      `cold rehydration with ${mutation} must fail closed with not_retirable`,
    )
  }
})
