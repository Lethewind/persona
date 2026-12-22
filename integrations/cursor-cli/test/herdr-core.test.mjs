import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { Peer, RpcError } from '../../runtime-sdk/index.js'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createCursorRuntime } from '../companion.mjs'
import { cursorCoreLabel, cursorHerdrCoreTerminal } from '../herdr-core-terminal.mjs'

const id = '11111111-1111-4111-8111-111111111111'
const otherId = '22222222-2222-4222-8222-222222222222'
const line = text => JSON.stringify({ role: 'user', message: { content: [{ type: 'text', text }] } }) + '\n'
const cursor = {
  address: 't1', state: 'live', created_ms: 100, pid: 200, keep: false,
  foreground: { name: 'node', argv: ['/bin/cursor-agent'], pid: 200, cwd: '/work/project' },
  status: { app: 'cursor', state: 'idle' }, labels: {},
}
const readyScreen = {
  how: 'screen',
  text: 'Assistant output\n\n → Add a follow-up\nAgent (shift+tab to cycle)\n',
}

async function fixture(t) {
  const root = await mkdtemp(join(tmpdir(), 'pcc-'))
  const path = process.platform === 'win32'
    ? `\\\\.\\pipe\\pcc-${randomBytes(6).toString('hex')}`
    : join(root, 'h.sock')
  const current = structuredClone(cursor)
  const terminals = [current]
  const sends = []
  let onGet = params => terminals.find(terminal => terminal.address === params.terminal)
  let onSend = async () => {}
  let screen = readyScreen
  let canCancel = true
  const server = createServer(socket => new Peer(socket, {
    async onRequest(method, params) {
      switch (method) {
      case 'terminal.list': return { terminals }
      case 'terminal.get': return onGet(params)
      case 'terminal.read':
        assert.equal(params.lines, 0)
        return screen
      case 'rpc.discover':
        return { methods: [{ name: 'terminal.send', errors: canCancel ? [{ data: { kind: 'cancelled' } }] : [] }] }
      case 'terminal.label':
        for (const [key, value] of Object.entries(params.labels)) {
          if (value) current.labels[key] = value
          else delete current.labels[key]
        }
        return current
      case 'terminal.send':
        sends.push(params)
        return onSend(params, socket)
      default: throw new Error(`Unexpected Core request ${method}`)
      }
    },
  }))
  server.listen(path)
  await once(server, 'listening')
  t.after(async () => {
    await new Promise(resolve => server.close(resolve))
    await rm(root, { recursive: true, force: true })
  })
  return {
    root, path, current, terminals, sends,
    setGet: fn => { onGet = fn },
    setSend: fn => { onSend = fn },
    setScreen: value => { screen = value },
    setCanCancel: value => { canCancel = value },
  }
}

async function runHook(path, event, nativeId) {
  const script = fileURLToPath(new URL('../herdr-core-hook.mjs', import.meta.url))
  const child = spawn(process.execPath, [script], {
    env: { ...process.env, PERSONA_CURSOR_HERDR_CORE_SOCKET: path, HC_TERMINAL_ID: 't1' },
    stdio: ['pipe', 'ignore', 'inherit'],
  })
  child.stdin.end(JSON.stringify({ hook_event_name: event, conversation_id: nativeId }))
  assert.deepEqual(await once(child, 'exit'), [0, null])
}

test('registers the exact live Core terminal and confirms the send in its transcript', { timeout: 15_000 }, async t => {
  const f = await fixture(t)
  const chat = join(f.root, 'chats', 'workspace', id)
  const transcripts = join(f.root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: f.root, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  const original = line('original prompt')
  await writeFile(transcript, original + JSON.stringify({ type: 'turn_ended', status: 'error' }) + '\n')
  f.setSend(async ({ text }) => writeFile(transcript, original +
    line(`<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\n${text}\n</user_query>`)))
  const terminal = cursorHerdrCoreTerminal(f.path)
  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root: f.root, socketPath: node.path, pollMs: 20, terminal })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions[0]
  await until('unbound session is read-only', () => row()?.capabilities?.send === false)
  const request = { session_id: row().session_id, text: 'follow up from Persona', client_msg_id: 'core-1' }
  await assert.rejects(node.peer.call('session.send', request), {
    code: 'cursor_terminal_unavailable', data: { delivered: 'none' },
  })

  await runHook(f.path, 'sessionStart', id)
  assert.equal(f.current.labels[cursorCoreLabel], `${id}:100:200`)
  await until('bound and idle session can send', () => row()?.status === 'idle' && !row().read_only_reason)
  await node.peer.call('session.send', request)
  f.current.status = { app: 'cursor', state: 'blocked', kind: 'question' }
  await until('blocked session is read-only', () => row()?.capabilities?.send === false)
  await node.peer.call('session.send', request)
  assert.deepEqual(f.sends, [{ terminal: 't1', text: request.text, if: 'idle' }])
  const items = await node.peer.call('session.items', { session_id: request.session_id })
  assert.deepEqual(items.items.map(item => item.text), ['original prompt', request.text])

  await runHook(f.path, 'sessionEnd', otherId)
  assert.equal(f.current.labels[cursorCoreLabel], `${id}:100:200`)
  await runHook(f.path, 'sessionEnd', id)
  await until('ended binding is read-only', () => row()?.capabilities?.send === false)
})

test('does not send to an ambiguous, changed, blocked or unreported terminal', { timeout: 10_000 }, async t => {
  const f = await fixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  await runHook(f.path, 'beforeSubmitPrompt', id)
  const target = await terminal.find(id)
  const neverSubmitted = () => assert.fail('Input must not be submitted')
  f.terminals.push({ ...f.current, address: 't2' })
  await assert.rejects(terminal.find(id), { code: 'cursor_terminal_ambiguous' })
  assert.equal((await terminal.available()).size, 0)
  f.terminals.pop()
  f.current.status = null
  await assert.rejects(terminal.send(target, 'hello', neverSubmitted), { code: 'cursor_terminal_blocked' })
  assert.equal((await terminal.available()).size, 0)
  f.current.status = { app: 'cursor', state: 'blocked', kind: 'question' }
  await assert.rejects(terminal.send(target, 'hello', neverSubmitted), { code: 'cursor_terminal_blocked' })
  f.current.status = { app: 'cursor', state: 'idle' }
  await assert.rejects(terminal.send(target, '/resume', neverSubmitted), { code: 'unsupported' })
  f.current.foreground.pid++
  await assert.rejects(terminal.send(target, 'hello', neverSubmitted), { code: 'cursor_terminal_changed' })
  assert.equal(f.sends.length, 0)
})

test('Core can refuse a send after the last readiness check', async t => {
  const f = await fixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  await runHook(f.path, 'sessionStart', id)
  const target = await terminal.find(id)
  f.setSend(async () => { throw new RpcError('no longer idle', 'core', { kind: 'status_mismatch' }) })
  await assert.rejects(terminal.send(target, 'hello', () => {}), {
    code: 'cursor_terminal_blocked', data: { delivered: 'none' },
  })
})

test('accepts a reported Cursor title only with a visible empty composer and cancellable Core', async t => {
  const f = await fixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  f.current.status = null
  f.current.title = 'My Cursor session - ✅ Ready'
  await runHook(f.path, 'sessionStart', id)
  const target = await terminal.find(id)
  assert.equal((await terminal.available()).get('cursor-cli-' + id), 'composer')
  f.setScreen({ how: 'screen', text: 'Assistant output\n → Plan, search, build anything\n▀▀▀▀▀\nGrok 4.6 High Fast · 6.6%\n/work/project · main\n' })
  await terminal.send(target, 'follow up', () => {})
  assert.deepEqual(f.sends, [{ terminal: 't1', text: 'follow up' }])
  const neverSubmitted = () => assert.fail('Input must not be submitted')
  for (const screen of [
    { ...readyScreen, text: '→ my unfinished local draft\nAgent (shift+tab to cycle)\n' },
    { ...readyScreen, text: readyScreen.text + 'Answer questions (Enter to select/next, Esc to skip)\n' },
    { ...readyScreen, text: readyScreen.text + 'Approve command? (y/n)\n' },
    { ...readyScreen, text: '┌─ follow-ups ───\n│ ○ pending follow-up │\n' + readyScreen.text },
    { ...readyScreen, text: readyScreen.text + 'Composer 2.5\n/work/another-project\n' },
    { ...readyScreen, how: 'history' },
  ]) {
    f.setScreen(screen)
    await assert.rejects(terminal.send(target, 'no', neverSubmitted), { code: 'cursor_terminal_blocked' })
  }
  f.setScreen(readyScreen)
  f.current.title = 'My Cursor session - 🔐 Waiting for confirmation'
  await assert.rejects(terminal.send(target, 'no', neverSubmitted), { code: 'cursor_terminal_blocked' })
  f.current.title = 'My Cursor session - Ready'
  f.current.status = { app: 'cursor', state: 'blocked' }
  await assert.rejects(terminal.send(target, 'no', neverSubmitted), { code: 'cursor_terminal_blocked' })
  f.current.status = null
  f.setCanCancel(false)
  await assert.rejects(terminal.send(target, 'no', neverSubmitted), { code: 'cursor_terminal_blocked' })
  assert.equal((await terminal.available()).size, 0)
  assert.equal(f.sends.length, 1)
})

test('closes a pending composer send when Cursor switches chats', { timeout: 3000 }, async t => {
  const f = await fixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  f.current.status = null
  f.current.title = 'Original - Ready'
  await runHook(f.path, 'sessionStart', id)
  const target = await terminal.find(id)
  let cancelled = false
  f.setSend(async (_, socket) => {
    f.current.labels[cursorCoreLabel] = `${otherId}:100:200`
    f.current.title = 'Another chat - Ready'
    await once(socket, 'close')
    cancelled = true
  })
  // A queued request was issued. The companion checks the original
  // transcript before deciding whether it can acknowledge delivery.
  assert.equal(await terminal.send(target, 'do not submit', () => {}), 'do not submit')
  await until('dedicated send connection was closed', () => cancelled)
})

test('ignores stale unbound terminal labels when another terminal holds the live Cursor session', async t => {
  const f = await fixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  await runHook(f.path, 'sessionStart', id)

  // Stale terminal returned to zsh after an earlier Cursor process exited without running sessionEnd.
  f.terminals.push({
    address: 't2', state: 'live', created_ms: 50, pid: 300, keep: false,
    foreground: { name: 'zsh', argv: ['/bin/zsh'], pid: 300, cwd: '/work/project' },
    status: null,
    labels: { [cursorCoreLabel]: `${id}:50:299` },
  })

  assert.equal((await terminal.available()).get('cursor-cli-' + id), 'native')
  assert.deepEqual(await terminal.find(id), { address: 't1', nativeId: id, createdMs: 100, pid: 200 })

  // Two genuinely bound live Cursor terminals must still be treated as ambiguous.
  f.terminals.push({
    ...structuredClone(f.current),
    address: 't3',
    created_ms: 150,
    pid: 250,
    foreground: { name: 'node', argv: ['/bin/cursor-agent'], pid: 250, cwd: '/work/project' },
    labels: { [cursorCoreLabel]: `${id}:150:250` },
  })
  assert.equal((await terminal.available()).size, 0)
  await assert.rejects(terminal.find(id), { code: 'cursor_terminal_ambiguous' })
})

test('ignores a terminal that vanishes between terminal.list and terminal.get while failing closed on other errors', async t => {
  const f = await fixture(t)
  const terminal = cursorHerdrCoreTerminal(f.path)
  await runHook(f.path, 'sessionStart', id)

  // Place a closing terminal ahead of the live one in terminal.list.
  f.terminals.unshift({
    address: 't0', state: 'live', created_ms: 50, pid: 300, keep: false,
    foreground: { name: 'node', argv: ['/bin/cursor-agent'], pid: 300, cwd: '/work/project' },
    status: { app: 'cursor', state: 'idle' },
    labels: { [cursorCoreLabel]: `${id}:50:300` },
  })

  for (const kind of ['not_found', 'finished']) {
    f.setGet(params => {
      if (params.terminal === 't0') throw new RpcError('terminal gone', 'core', { kind })
      return f.terminals.find(entry => entry.address === params.terminal)
    })
    assert.equal((await terminal.available()).get('cursor-cli-' + id), 'native', `available() ignores ${kind} candidate`)
    assert.deepEqual(
      await terminal.find(id),
      { address: 't1', nativeId: id, createdMs: 100, pid: 200 },
      `find() ignores ${kind} candidate and returns live terminal`,
    )
  }

  // Non-gone RPC errors must still fail closed rather than assuming the other terminal is unbound.
  f.setGet(params => {
    if (params.terminal === 't0') throw new RpcError('temporary Core failure', 'core', { kind: 'internal' })
    return f.terminals.find(entry => entry.address === params.terminal)
  })
  assert.equal((await terminal.available()).size, 0)
  await assert.rejects(terminal.find(id), { code: 'cursor_terminal_unavailable' })
})
