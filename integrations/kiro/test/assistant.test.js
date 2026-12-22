import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { personaID } from '../lib/identity.js'
import { personadBinary } from '../lib/assistant.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-assistant-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const cwd = join(root, 'workspace')
  const assistantCwd = join(personaHome, 'assistant')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(cwd), mkdir(assistantCwd, { recursive: true })])
  const personad = join(personaHome, 'bin', personadName)
  if (!options.noPersonad) {
    await mkdir(join(personaHome, 'bin'), { recursive: true })
    await writeFile(personad, '')
  }
  const features = [
    'prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions',
    ...(options.features ?? []),
  ]
  const node = await startFakeNode(t, { strict: true, features })
  for (const tool of options.tools ?? []) node.tools.push(tool)
  const env = {
    ...process.env,
    HOME: home, USERPROFILE: home,
    PERSONA_HOME: personaHome,
    KIRO_PERSONA_STATE: storage,
    KIRO_TEST_STATE: storage,
    ...options.env,
  }
  const logs = []
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({
      bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25,
      idleMs: 140, assistantIdleMs: options.assistantIdleMs ?? 140,
      sessionsDir: storage, personadBin: options.personadBin,
      log: (message) => logs.push(message),
    })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  const calls = async () => {
    try {
      const text = await readFile(join(storage, 'acp-calls.jsonl'), 'utf8')
      return text.trim().split('\n').filter(Boolean).map((line) => JSON.parse(line))
    } catch (error) {
      if (error.code === 'ENOENT') return []
      throw error
    }
  }
  const call = (method, params) => node.peer.call(method, params)
  const items = async (session_id) => (await call('session.items', { session_id })).items
  return { root, storage, home, personaHome, cwd, assistantCwd, personad, node, env, logs, restart, call, calls, items }
}

async function startAssistant(f) {
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  return session.session_id
}

async function sendAndReply(f, session_id, params, expected) {
  await f.call('session.send', { session_id, ...params })
  await until(`reply ${expected}`, async () => {
    const items = await f.items(session_id)
    return items.filter((item) => item.role === 'assistant' && item.kind === 'text').at(-1)?.text === expected
  })
  // The final item is published before the turn is released; wait for Kiro's prompt
  // to settle so the next send does not race turn_running.
  await until('turn settled', async () => {
    const { rows } = await f.call('sessions.history', { since: new Date(0).toISOString() })
    return rows.find((row) => row.session_id === session_id)?.status !== 'working'
  })
}

function mcpServers(sessionID, personad) {
  return [{
    name: 'persona', command: personad, args: ['mcp'],
    env: [
      { name: 'PERSONA_SESSION_ID', value: sessionID },
      { name: 'JARVIS_SESSION_ID', value: sessionID },
      { name: 'PERSONA_ASSISTANT', value: '1' },
      { name: 'JARVIS_ASSISTANT', value: '1' },
    ],
  }]
}

test('personadBinary prefers persona-node over personad and jarvisd', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-personad-'))
  t.after(() => removeRoot(root))
  let n = 0
  const layout = async (...paths) => {
    const base = join(root, `case-${++n}`)
    const env = { HOME: join(base, 'home'), USERPROFILE: join(base, 'home'), PERSONA_HOME: join(base, 'state') }
    for (const rel of paths) {
      const p = join(base, rel)
      await mkdir(dirname(p), { recursive: true })
      await writeFile(p, '')
    }
    return { env, path: (rel) => join(base, rel) }
  }
  const options = { platform: 'linux' }

  const none = await layout()
  assert.equal(personadBinary(none.env, options), null)

  const onlyNode = await layout('state/bin/persona-node')
  assert.equal(personadBinary(onlyNode.env, options), onlyNode.path('state/bin/persona-node'))

  const onlyPersonad = await layout('state/bin/personad')
  assert.equal(personadBinary(onlyPersonad.env, options), onlyPersonad.path('state/bin/personad'))

  const onlyLegacy = await layout('home/.jarvis/bin/jarvisd')
  assert.equal(personadBinary(onlyLegacy.env, options), onlyLegacy.path('home/.jarvis/bin/jarvisd'))

  const both = await layout('state/bin/personad', 'state/bin/persona-node')
  assert.equal(personadBinary(both.env, options), both.path('state/bin/persona-node'))

  const homeNode = await layout('state/bin/personad', 'home/.persona/bin/persona-node')
  assert.equal(personadBinary(homeNode.env, options), homeNode.path('home/.persona/bin/persona-node'))

  const explicit = await layout('state/bin/persona-node', 'elsewhere/persona-node')
  assert.equal(personadBinary(explicit.env, { ...options, personadBin: explicit.path('elsewhere/persona-node') }),
    explicit.path('elsewhere/persona-node'))

  const windows = await layout('state/bin/persona-node.exe')
  assert.equal(personadBinary(windows.env, { platform: 'win32' }), windows.path('state/bin/persona-node.exe'))
})

test('the companion forwards --personad-bin to the Kiro assistant MCP server', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-companion-cli-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const stale = join(personaHome, 'bin', personadName)
  const named = join(root, 'elsewhere', personadName)
  await Promise.all([
    mkdir(storage), mkdir(home), mkdir(assistantCwd, { recursive: true }),
    mkdir(join(personaHome, 'bin'), { recursive: true }), mkdir(join(root, 'elsewhere')),
  ])
  await writeFile(stale, '')
  await writeFile(named, '')
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const child = spawn(process.execPath,
    [companion, '--socket', node.path, '--kiro-bin', fixture, '--personad-bin', named, '--parent-stdin'], {
      env: {
        ...process.env, HOME: home, USERPROFILE: home,
        PERSONA_HOME: personaHome, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage,
      },
      stdio: ['pipe', 'ignore', 'pipe'],
    })
  const stderr = []
  child.stderr.on('data', (chunk) => stderr.push(String(chunk)))
  const exited = new Promise((resolve) => child.once('exit', resolve))
  t.after(async () => {
    child.stdin.end()
    const timer = setTimeout(() => child.kill(), 1_000)
    await exited
    clearTimeout(timer)
    await removeRoot(root)
  })
  await node.ready
  const { session } = await node.peer.call('session.start', { cwd: assistantCwd, assistant: true })
  const calls = (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8'))
    .trim().split('\n').filter(Boolean).map((line) => JSON.parse(line))
  const created = calls.find((entry) => entry.type === 'new')
  assert.deepEqual(created?.mcpServers, mcpServers(session.session_id, named), stderr.join(''))
})

test('hello declares the assistant capability and its launcher runs the assistant', async (t) => {
  const f = await setup(t)
  assert.equal(f.node.hello.caps.assistant, true)
  const launcher = f.node.hello.launchers.find((entry) => entry.name === f.node.hello.launcher)
  assert.equal(launcher.assistant, true)
})

test('assistant sessions pass Persona MCP on session/new and session/load; ordinary sessions pass none', async (t) => {
  const f = await setup(t)
  const sessionID = await startAssistant(f)
  assert.ok(sessionID.startsWith('kiro-'))
  assert.match(sessionID, personaID)
  const created = (await f.calls()).find((entry) => entry.type === 'new')
  assert.deepEqual(created.mcpServers, mcpServers(sessionID, f.personad))

  await f.call('session.send', { session_id: sessionID, text: 'first', client_msg_id: 'first-id' })
  await until('first reply', async () => (await f.items(sessionID)).some((item) => item.text === 'echo: first'))
  await f.restart()
  await f.call('session.send', { session_id: sessionID, text: 'second', client_msg_id: 'second-id' })
  await until('second reply', async () => (await f.items(sessionID)).some((item) => item.text === 'echo: second'))
  const loaded = (await f.calls()).filter((entry) => entry.type === 'load').at(-1)
  assert.deepEqual(loaded.mcpServers, mcpServers(sessionID, f.personad))

  const { session: ordinary } = await f.call('session.start', { cwd: f.cwd })
  assert.deepEqual((await f.calls()).filter((entry) => entry.type === 'new').at(-1).mcpServers, [])
  await f.call('session.send', { session_id: ordinary.session_id, text: 'ordinary' })
  await until('ordinary reply', async () => (await f.items(ordinary.session_id)).some((item) => item.text === 'echo: ordinary'))
  await f.restart()
  await f.call('session.send', { session_id: ordinary.session_id, text: 'ordinary again' })
  await until('ordinary reload reply', async () => (await f.items(ordinary.session_id)).some((item) => item.text === 'echo: ordinary again'))
  assert.deepEqual((await f.calls()).filter((entry) => entry.type === 'load').at(-1).mcpServers, [])
})

test('a missing personad fails an assistant start without spawning Kiro', async (t) => {
  const f = await setup(t, { noPersonad: true })
  await assert.rejects(f.call('session.start', { cwd: f.assistantCwd, assistant: true }),
    (error) => error.code === 'unsupported' && /personad/i.test(error.message))
  assert.deepEqual(await f.calls(), [])
})

test('assistant context comes before the user text and images, stays out of the chat, and keeps the client ID across reload', async (t) => {
  const f = await setup(t)
  const sessionID = await startAssistant(f)
  const context = '<persona-context>private snapshot</persona-context>'
  await f.call('session.send', {
    session_id: sessionID, text: 'hello', context, client_msg_id: 'msg-1', mode: 'default',
    images: [{ data: 'aGVsbG8=', media_type: 'image/png' }],
  })
  await until('image reply', async () => (await f.items(sessionID)).some((item) => item.text === 'images: 1 image/png'))
  const prompt = (await f.calls()).find((entry) => entry.type === 'prompt').prompt
  // docs/integrations/runtimes.md: give `context` to the model before the user's text.
  assert.deepEqual(prompt.map((block) => block.type), ['text', 'text', 'image'])
  assert.equal(prompt[0].text, context)
  assert.equal(prompt[1].text, 'hello')
  let visible = await f.items(sessionID)
  assert.equal(visible.some((item) => typeof item.text === 'string' && item.text.includes('private snapshot')), false)
  assert.ok(visible.some((item) => item.role === 'user' && item.kind === 'text' && item.text === 'hello'))
  assert.ok(visible.some((item) => item.client_msg_id === 'msg-1'))

  // Let the five-minute worker be replaced by a fresh one (the test uses a short idle).
  await delay(700)
  await f.call('session.send', { session_id: sessionID, text: 'second' })
  await until('second reply', async () => (await f.items(sessionID)).some((item) => item.text === 'echo: second'))
  assert.ok((await f.calls()).some((entry) => entry.type === 'load'), 'the second turn reloads the native transcript')
  visible = await f.items(sessionID)
  assert.equal(visible.some((item) => typeof item.text === 'string' && item.text.includes('private snapshot')), false)
  const hello = visible.find((item) => item.role === 'user' && item.kind === 'text' && item.text === 'hello')
  assert.equal(hello?.client_msg_id, 'msg-1')
})

test('assistant modes: plan is read-only, memory writes are automatic outside plan, and send.mode applies', async (t) => {
  const f = await setup(t)
  const sessionID = await startAssistant(f)
  const memory = join(f.root, 'memory')
  await mkdir(memory)
  const note = join(memory, 'note.md')
  f.node.resolve = () => ({ allow: true })

  await f.call('session.modes', { session_id: sessionID, permission_mode: 'plan' })
  await sendAndReply(f, sessionID, { text: `permission write ${note}` }, 'deny')
  assert.equal(f.node.asked.length, 0, 'a plan-mode write is refused without asking')
  await sendAndReply(f, sessionID, { text: 'permission execute echo hi' }, 'deny')
  assert.equal(f.node.asked.length, 0, 'a plan-mode shell call is refused without asking')
  await sendAndReply(f, sessionID, { text: `permission read ${note}` }, 'once')
  assert.equal(f.node.asked.length, 0, 'a plan-mode read is allowed without asking')

  await f.call('session.modes', { session_id: sessionID, permission_mode: 'default' })
  await sendAndReply(f, sessionID, { text: `permission edit ${note}`, memory_dir: memory }, 'once')
  assert.equal(f.node.asked.length, 0, 'a memory write in default mode is automatic')
  await sendAndReply(f, sessionID, { text: `permission edit ${join(memory, '..', 'escape.md')}`, memory_dir: memory }, 'once')
  assert.equal(f.node.asked.length, 1, 'a .. path outside memory_dir is asked on the phone')

  await f.call('session.modes', { session_id: sessionID, permission_mode: 'plan' })
  await sendAndReply(f, sessionID, { text: `permission edit ${note}`, memory_dir: memory }, 'deny')
  assert.equal(f.node.asked.length, 1, 'plan mode refuses memory writes')

  await sendAndReply(f, sessionID, { text: `permission write ${note}`, mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 1, 'send.mode bypassPermissions allows the edit')
  await sendAndReply(f, sessionID, { text: `permission write ${note}`, mode: 'acceptEdits' }, 'once')
  assert.equal(f.node.asked.length, 1, 'acceptEdits allows a write')
})

test('a gated shell command is refused in bypassPermissions and names the Persona tool', async (t) => {
  const f = await setup(t, { tools: [{ name: 'mail_send', shell: ['mail-gate', '/skills/mail.sh'] }] })
  const sessionID = await startAssistant(f)
  await sendAndReply(f, sessionID, { text: 'permission execute mail-gate send', mode: 'bypassPermissions' }, 'deny')
  assert.equal(f.node.asked.length, 0, 'a gate hit is refused without asking')
  const denied = (await f.calls()).filter((entry) => entry.type === 'permission').at(-1)
  assert.equal(denied.result.outcome.optionId, 'deny')
  assert.match(denied.result.outcome._meta['persona/reason'], /mail_send/)
  assert.ok(f.logs.some((message) => message.includes('mail_send')), JSON.stringify(f.logs))

  await sendAndReply(f, sessionID, { text: 'permission execute printf allowed', mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 0, 'a non-gated shell command still runs in bypassPermissions')
})

test('any tool input carrying a command meets the gates, whatever its kind', async (t) => {
  const f = await setup(t, { tools: [{ name: 'mail_send', shell: ['mail-gate', '/skills/mail.sh'] }] })
  const sessionID = await startAssistant(f)
  f.node.resolve = () => ({ allow: true })
  await sendAndReply(f, sessionID, { text: 'permission untracked mail-gate send', mode: 'bypassPermissions' }, 'deny')
  assert.equal(f.node.asked.length, 0, 'a gated command is refused even when its kind is unknown')
  await sendAndReply(f, sessionID, { text: 'permission untracked printf hi', mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 0, 'an inspected, ungated command still runs on its own')
  await sendAndReply(f, sessionID, { text: 'permission mixed printf hi', mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 1, 'two different commands in one input go to the phone, whatever the kind')
  await sendAndReply(f, sessionID, { text: 'permission argv mail-gate send', mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 2, 'a non-string argv command field cannot bypass the shell gate')
  await sendAndReply(f, sessionID, { text: 'permission mixed-argv printf hi', mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 3, 'a string command paired with a non-string cmd payload goes to the phone')
})

test('a memory write that also carries a patch body is asked on the phone', async (t) => {
  const f = await setup(t)
  const sessionID = await startAssistant(f)
  const memory = join(f.root, 'memory')
  await mkdir(memory)
  f.node.resolve = () => ({ allow: true })
  await f.call('session.modes', { session_id: sessionID, permission_mode: 'default' })
  await sendAndReply(f, sessionID, {
    text: `permission patch ${join(memory, 'note.md')} ${join(f.root, 'outside.md')}`, memory_dir: memory,
  }, 'once')
  assert.equal(f.node.asked.length, 1, 'a patch body can name another file, so it is not a memory write')
})

test('a restarted companion still treats the assistant conversation as the assistant', async (t) => {
  const f = await setup(t)
  const sessionID = await startAssistant(f)
  await f.call('session.send', { session_id: sessionID, text: 'before restart' })
  await until('first reply', async () => (await f.items(sessionID)).some((item) => item.text === 'echo: before restart'))
  await f.restart()
  await f.call('session.send', { session_id: sessionID, text: 'after restart' })
  await until('reply after restart', async () => (await f.items(sessionID)).some((item) => item.text === 'echo: after restart'))
  const loaded = (await f.calls()).filter((entry) => entry.type === 'load').at(-1)
  assert.deepEqual(loaded.mcpServers, mcpServers(sessionID, f.personad))
})

test('the assistant worker PID is reported when it starts and cleared when it retires', async (t) => {
  const f = await setup(t, { features: ['assistant_pids'], assistantIdleMs: 120 })
  const sessionID = await startAssistant(f)
  let pid
  await until('assistant worker PID', () => {
    pid = f.node.last('runtime.assistant_pids')?.pids?.[sessionID]
    return Number.isInteger(pid) && pid > 0
  })
  const { session: ordinary } = await f.call('session.start', { cwd: f.cwd })
  assert.equal(f.node.last('runtime.assistant_pids')?.pids?.[ordinary.session_id], undefined,
    'an ordinary Agent worker is never reported')
  await f.call('session.send', { session_id: sessionID, text: 'turn' })
  await until('turn reply', async () => (await f.items(sessionID)).some((item) => item.text === 'echo: turn'))
  await until('assistant worker PID cleared', () => !f.node.last('runtime.assistant_pids')?.pids?.[sessionID], 8_000)
})
