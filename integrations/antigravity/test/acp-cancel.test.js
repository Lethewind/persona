import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { DatabaseSync } from 'node:sqlite'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { RpcError } from '../../runtime-sdk/index.js'
import { MCP_SERVER_NAMES } from '../../runtime-sdk/lib/compat.js'
import { AgyAcpClient } from '../lib/acp.js'
import { toPersonaId } from '../lib/map.js'
import { createAgyRuntime } from './fast-timing.mjs'
import { unknownOutcomeText } from '../lib/work-progress.js'

const FAKE = fileURLToPath(new URL('./fake-acp-cancel.mjs', import.meta.url))
const SESSION = '0c7d2c4e-5b1a-4f3e-9a6d-2f8b1c3d4e5f' // the session the fake agent opens
const SLOW = 15_000 // spawning a node process can be slow on a busy machine

/** A temp dir with the fake's record file; afterwards every fake it started is killed and the dir removed. */
function scratch(t, { autoCleanup = true } = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-cancel-'))
  const record = join(dir, 'record.jsonl')
  writeFileSync(record, '')
  const cleanup = async () => {
    for (const m of received(record)) {
      if (m.started) {
        try {
          process.kill(m.started, 'SIGKILL')
        } catch {}
      }
    }
    await rm(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
  }
  if (autoCleanup) t.after(cleanup)
  return { dir, record, cleanup }
}

/** What the fake agent received, in order. */
function received(record) {
  // The worker may still be appending the final line.
  return readFileSync(record, 'utf8').split('\n').slice(0, -1).filter(Boolean).map((line) => JSON.parse(line))
}

/** The answers to the fake's session/request_permission requests. */
function permissionAnswers(record) {
  return received(record).filter((m) => typeof m.id === 'string' && m.id.startsWith('perm-'))
}

const cancelled = { outcome: { outcome: 'cancelled' } }
const autoContinue = '<persona-context kind="message-source" title="">\n{"kind":"auto-continue"}\n</persona-context>\n'

test('Assistant write boundary reviews native writes before bypass and leaves MCP tools alone', async (t) => {
  const { n, record, start } = await agyRuntime(t, {
    node: { features: ['assistant_write_boundary'] },
    beforeStart(agyDir) {
      writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({
        permissions: { allow: ['command(*)', 'write_file(*)', 'mcp(larkx/*)'], deny: ['external_terminal(*)'] },
      }))
    },
  })
  assert.equal(n.hello.caps.assistant_write_boundary, true)
  const profile = { assistant: true, assistant_write_boundary: true, permission_mode: 'bypassPermissions' }
  const options = [{ kind: 'allow_once', optionId: 'allow' }, { kind: 'reject_once', optionId: 'reject' }]
  const text = (toolCall) => `ask-full ${JSON.stringify({ toolCall, options })}`
  const file = { name: 'write_file', rawInput: { AbsolutePath: '/example/project/code.cc', Content: 'example' } }
  n.resolve = () => ({ allow: false, reason: 'write_boundary', message: 'Delegate the write via agent_send or task_dispatch.' })
  const session_id = await start(text(file), profile)
  await until('blocked file permission reached native ACP', () => permissionAnswers(record).length === 1, SLOW)
  assert.equal(n.asked.length, 1)
  assert.equal(n.asked[0].tool_name, 'Write')
  assert.equal(n.asked[0].tool_input.file_path, '/example/project/code.cc')
  assert.equal(n.asked[0].permission_mode, 'bypassPermissions')
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  const firstStart = received(record).find(message => message.started)
  const setting = JSON.parse(firstStart.argv[firstStart.argv.indexOf('--settings') + 1])
  assert.equal(setting.toolPermission, 'request-review')
  assert.deepEqual(setting.permissions.allow, ['mcp(larkx/*)'])
  assert.ok(setting.permissions.ask.includes('command(*)'))
  assert.ok(setting.permissions.ask.includes('write_file(*)'))
  assert.ok(setting.permissions.deny.includes('external_terminal(*)'))
  const nativeModes = received(record).filter(message => message.method === 'session/set_mode')
  assert.ok(nativeModes.length > 0 && nativeModes.every(message => message.params.modeId === 'default'))
  await n.peer.call('session.interrupt', { session_id })

  async function ask(toolCall, extra = profile) {
    const before = permissionAnswers(record).length
    await n.peer.call('session.send', { session_id, text: text(toolCall), ...extra })
    await until('next native ACP permission answered', () => permissionAnswers(record).length === before + 1, SLOW)
    const answer = permissionAnswers(record).at(-1).result
    await n.peer.call('session.interrupt', { session_id })
    return answer
  }

  const edit = { name: 'edit_file', rawInput: { TargetFile: 'memory/notes.md' } }
  const shell = { name: 'run_command', rawInput: { CommandLine: 'git status' } }
  const plan = { name: 'write_file', rawInput: { TargetFile: '/example/project/plan.md', ArtifactMetadata: { RequestFeedback: true } } }
  n.resolve = () => ({ allow: true })
  for (const tool of [edit, shell, plan]) assert.deepEqual(await ask(tool), { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(n.asked[1].tool_name, 'Edit')
  assert.equal(n.asked[1].tool_input.file_path, 'memory/notes.md')
  assert.equal(n.asked[2].tool_input.command, 'git status')
  assert.equal(n.asked[3].kind, 'plan')
  assert.equal(n.asked[3].tool_name, 'Write')
  assert.equal(n.asked[3].tool_input.file_path, '/example/project/plan.md')

  const mcp = { name: 'mcp_larkx_larkx_send', kind: 'execute', rawInput: { command: 'example', text: 'test' } }
  assert.deepEqual(await ask(mcp), { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(n.asked.length, 4)

  assert.deepEqual(await ask(file, { ...profile, assistant_write_boundary: false }), { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(n.asked.length, 4)
  const lastStart = received(record).findLast(message => message.started)
  assert.notEqual(lastStart.started, firstStart.started)
  assert.equal(lastStart.argv.includes('--settings'), false)
})

test('Hot rollback lets the active Assistant worker bypass its next native file request', async (t) => {
  const { n, record, start } = await agyRuntime(t, { node: { features: ['assistant_write_boundary'] } })
  const profile = {
    assistant: true, assistant_write_boundary: true, assistant_write_generation: 1, permission_mode: 'bypassPermissions',
  }
  const release = join(dirname(record), 'allow-native-permission-request')
  const toolCall = { name: 'write_file', rawInput: { AbsolutePath: '/example/project/code.cc' } }
  const text = `ask-full ${JSON.stringify({ toolCall, waitFile: release, endOnAnswer: true })}`
  // An unexpected round trip must answer so this asserts the actual ACP result.
  n.resolve = () => ({ allow: false, reason: 'write_boundary', message: 'This rollback should not ask for permission.' })
  const session_id = await start(text, profile)
  await until('the protected worker receives the held prompt',
    () => received(record).some(message => message.method === 'session/prompt'), SLOW)
  const workers = () => received(record).filter(message => message.started)
  assert.equal(workers().length, 1)
  assert.ok(workers()[0].argv.includes('--settings'))

  await n.peer.call('session.modes', {
    session_id, assistant: true, assistant_write_boundary: false, assistant_write_generation: 2,
  })
  writeFileSync(release, 'now')
  await until('the old worker receives its permission result', () => permissionAnswers(record).length === 1, SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.deepEqual(n.asked, [])
  assert.equal(workers().length, 1)
})

test('Assistant write boundary refuses a native launch on an older node', async (t) => {
  const { n, record, start } = await agyRuntime(t)
  await assert.rejects(start('hold', { assistant: true, assistant_write_boundary: true }), { code: 'write_boundary' })
  assert.equal(received(record).some(message => message.started), false)
  assert.equal(n.asked.length, 0)
})

test('A queued AGY write uses the newest trusted write profile', async (t) => {
  const { n, record, start } = await agyRuntime(t, { node: { features: ['assistant_write_boundary'] } })
  assert.equal(n.hello.caps.assistant_write_profiles, true)
  const old = { assistant: true, assistant_write_boundary: false, assistant_write_generation: 1 }
  const session_id = await start('hold', { ...old, permission_mode: 'bypassPermissions' })
  await until('the first prompt reaches the worker', () => received(record).some(message => message.method === 'session/prompt'), SLOW)
  const file = { name: 'edit_file', rawInput: { TargetFile: '/example/project/code.cc' } }
  const text = `ask-full ${JSON.stringify({ toolCall: file })}`
  const queued = await n.peer.call('session.send', { session_id, text, ...old })
  assert.equal(queued.queued, true)

  n.resolve = () => ({ allow: false, reason: 'write_boundary', message: 'Delegate the repository write.' })
  await n.peer.call('session.modes', { ...old, session_id, assistant_write_boundary: true, assistant_write_generation: 2 })
  assert.equal(received(record).filter(message => message.started).length, 1, 'a policy receipt alone must not start a process')
  assert.equal((await n.peer.call('session.send', { ...old, session_id, text: 'hold' })).queued, true)
  await n.peer.call('session.queue.send_now', { session_id })
  await until('queued edit was checked by the node', () => permissionAnswers(record).length === 1, SLOW)
  assert.equal(n.asked.length, 1)
  assert.equal(n.asked[0].tool_name, 'Edit')
  assert.equal(n.asked[0].tool_input.file_path, '/example/project/code.cc')
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  assert.equal(received(record).filter(message => message.started).length, 2)
  await n.peer.call('session.interrupt', { session_id })

  await n.peer.call('session.modes', {
    ...old, session_id, assistant_write_boundary: true, assistant_write_blocked: true, assistant_write_generation: 3,
  })
  await assert.rejects(n.peer.call('session.send', { ...old, session_id, text }), { code: 'write_boundary' })
  assert.equal(received(record).filter(message => message.started).length, 2, 'a blocked profile must not fall back to an unconfined worker')
})

test('AGY rewind and fork require the supplied source write profile', async (t) => {
  for (const [method, selection] of [
    ['session.rewind', { restore: 'conversation', target_item_id: '1#0' }],
    ['session.fork', {}],
  ]) {
    await t.test(method, async (t) => {
      const { n, record, start } = await agyRuntime(t, { node: { features: ['assistant_write_boundary'] } })
      const session_id = await start('', { assistant: true })
      const before = received(record).length
      await assert.rejects(n.peer.call(method, {
        ...selection, session_id, assistant: true,
        assistant_write_boundary: true, assistant_write_blocked: true, assistant_write_generation: 1,
      }), { code: 'write_boundary' })
      assert.equal(received(record).length, before, 'the source must not reload without its requested write profile')
    })
  }
})

test('Assistant write denial reaches the model with the blocked path and delegation tools', async (t) => {
  const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_write_boundary'] } })
  const path = '/example/project/code.cc'
  const reason = `Write blocked for ${path}. Delegate through agent_send or task_dispatch.`
  n.resolve = () => ({ allow: false, reason: 'write_boundary', message: reason })
  const request = {
    toolCall: { name: 'edit_file', rawInput: { TargetFile: path } },
    endOnAnswer: true,
    endStopReason: 'cancelled',
    followUps: [{ reply: 'I will delegate this change.' }],
  }
  const session_id = await start(`ask-full ${JSON.stringify(request)}`, {
    assistant: true, assistant_write_boundary: true, permission_mode: 'bypassPermissions',
  })
  const prompts = () => received(record).filter(message => message.method === 'session/prompt')
  await until('delegation guidance delivered after a blocked edit', () => prompts().length === 2 && status(session_id) !== 'working', SLOW)
  assert.deepEqual(permissionAnswers(record).map(answer => answer.result), [cancelled])
  const followUpText = prompts()[1].params.prompt[0].text
  assert.ok(followUpText.startsWith(autoContinue))
  assert.ok(followUpText.includes(reason))
})

test('Assistant sandbox command prefixes the scoped ACP worker', { skip: process.platform === 'win32' }, async (t) => {
  const { n, record, start } = await agyRuntime(t, { node: { features: ['assistant_write_boundary'] } })
  const runtimeTmp = join(dirname(record), 'sandbox-tmp')
  mkdirSync(runtimeTmp)
  const params = {
    assistant: true,
    assistant_write_boundary: true,
    assistant_sandbox: ['/usr/bin/env', `TMPDIR=${runtimeTmp}`, 'PERSONA_ACP_WRAPPER=fixture'],
  }
  await assert.rejects(start('hold', { ...params, assistant_sandbox: ['env'] }), { code: 'write_boundary' })
  assert.equal(received(record).some(message => message.started), false)
  const session_id = await start('hold', params)
  const launched = received(record).find(message => message.started)
  assert.equal(launched.wrapped, true)
  assert.ok(launched.argv[launched.argv.indexOf('--log-file') + 1].startsWith(runtimeTmp))
  await n.peer.call('session.interrupt', { session_id })
})

test('Ordinary Agent bypass stays local when the node supports Assistant write boundary', async (t) => {
  const { n, record, start } = await agyRuntime(t, { node: { features: ['assistant_write_boundary'] } })
  const file = { name: 'edit_file', rawInput: { TargetFile: '/example/project/code.cc' } }
  const session_id = await start(`ask-full ${JSON.stringify({ toolCall: file })}`, { permission_mode: 'bypassPermissions' })
  await until('ordinary Agent edit allowed', () => permissionAnswers(record).length === 1, SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(n.asked.length, 0)
  assert.equal(received(record).find(message => message.started).argv.includes('--settings'), false)
  await n.peer.call('session.interrupt', { session_id })
})

test('cancel is an ACP notification: the running prompt ends with stopReason cancelled', async (t) => {
  const { record } = scratch(t)
  const acp = new AgyAcpClient({ bin: process.execPath, args: [FAKE, '--record', record, 'acp'] })
  t.after(() => acp.stop())
  await acp.ensureStarted()
  const prompt = acp.prompt(SESSION, [{ type: 'text', text: 'hold' }])
  await until('the prompt reaches the agent', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  await acp.cancel(SESSION)
  assert.deepEqual(await prompt, { stopReason: 'cancelled' })
  const cancels = received(record).filter((m) => m.method === 'session/cancel')
  assert.equal(cancels.length, 1)
  assert.equal('id' in cancels[0], false, 'session/cancel carries no id')
  assert.deepEqual(cancels[0].params, { sessionId: SESSION })
})

test('cancel with no agy running starts none and resolves', async (t) => {
  const { record } = scratch(t)
  const acp = new AgyAcpClient({ bin: process.execPath, args: [FAKE, '--record', record, 'acp'] })
  t.after(() => acp.stop())
  await acp.cancel(SESSION)
  assert.equal(acp.proc, null)
  assert.deepEqual(received(record), [], 'no agy process was started')
})

test('ACP leaves a native prompt open for its owner to cancel', async (t) => {
  const { record } = scratch(t)
  const acp = new AgyAcpClient({ bin: process.execPath, args: [FAKE, '--record', record, 'acp'] })
  t.after(() => acp.stop())
  const prompt = acp.prompt(SESSION, [{ type: 'text', text: 'hold' }])
  await until('prompt reached the agent', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  assert.equal(acp.pending.size, 1)
  await acp.cancel(SESSION)
  assert.deepEqual(await prompt, { stopReason: 'cancelled' })
})

/** The agy runtime on a fake node, with an executable fake agy; nobody answers a card on the phone. */
async function agyRuntime(t, options = {}) {
  const { dir, record, cleanup } = scratch(t, { autoCleanup: false })
  const win = process.platform === 'win32'
  const agyBin = join(dir, 'agy')
  if (!win) {
    writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' --record '${record}' "$@"\n`)
    chmodSync(agyBin, 0o755)
  }
  // agy keeps each conversation in brain/<id>: the runtime lists the sessions it finds there.
  const agyDir = join(dir, 'config')
  mkdirSync(join(agyDir, 'brain', SESSION), { recursive: true })
  const n = await startFakeNode(t, options.node)
  n.resolve = () => new Promise(() => {})
  options.beforeStart?.(agyDir)
  const runtime = createAgyRuntime({
    ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, '--record', record, 'acp'] } : { agyBin }),
    agyDir,
    home: dir,
    socketPath: n.path,
    log: () => {},
    ...options.runtime,
  })
  t.after(async () => {
    try {
      await runtime.stop()
    } finally {
      await cleanup()
    }
  })
  runtime.start()
  await n.ready
  const start = async (prompt, params) => {
    const { session } = await n.peer.call('session.start', { cwd: dir, prompt, ...params })
    assert.equal(session.session_id, toPersonaId(SESSION))
    return session.session_id
  }
  const status = (pid) => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)?.status
  // The row lists this reply and the turn is over. Until the runtime has read the fake's last lines, the newest row
  // can still be the turn before or a 'blocked' one from a gate answer, so "not working" alone is not the end.
  const replied = (pid, text) => {
    const row = n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    return row?.last_text === text && row.status !== 'working' && row.status !== 'blocked'
  }
  // A rename pushes the inventory again: the status as the list reads it now.
  const refresh = async (pid) => {
    const before = n.all('runtime.sessions').length
    await n.peer.call('session.rename', { session_id: pid, title: 'Renamed' })
    await until('inventory refreshed', () => n.all('runtime.sessions').length > before, SLOW)
    return status(pid)
  }
  return { n, record, start, status, replied, refresh, idle: () => runtime.idle() }
}

test('queue edits preserve photos and send-now cancels just the active prompt', async (t) => {
  const { n, record, start, idle } = await agyRuntime(t)
  assert.equal(n.hello.caps.queue_edit, true)
  assert.equal(n.hello.caps.queue_send_now, true)
  const session_id = await start('ask', { assistant: true })
  await until('permission card is waiting', () => n.asked.length > 0, SLOW)
  const row = () => n.last('runtime.sessions')?.sessions.find((session) => session.session_id === session_id)
  const send = (text, images) => n.peer.call('session.send', { session_id, text, images, assistant: true })
  const edit = (keep) => n.peer.call('session.queue.edit', { session_id, keep })
  const steer = () => n.peer.call('session.queue.send_now', { session_id })
  await assert.rejects(edit([]), { code: 'nothing_queued' })
  await assert.rejects(steer(), { code: 'nothing_queued' })
  const image = { mime: 'image/png', data: 'aW1hZ2U=' }
  for (const [text, images] of [['drop'], ['', [image]], ['reply']]) {
    assert.deepEqual(await send(text, images), { ok: true, queued: true })
  }
  await until('raw queue is visible', () => row()?.queued?.length === 3, SLOW)
  assert.deepEqual(row().queued, ['drop', '', 'reply'])
  for (const keep of [[3], [-1], [0, 0], [0.5]]) {
    await assert.rejects(edit(keep), { code: 'queue_changed' })
  }
  assert.deepEqual(await edit([2, 1]), { queue: ['drop', '', 'reply'], images: [null, [image], null] })
  await until('edited queue is visible', () => row()?.queued?.length === 2, SLOW)
  assert.deepEqual(row().queued, ['reply', ''])
  assert.deepEqual(await steer(), { sent: true })
  const prompts = () => received(record).filter((message) => message.method === 'session/prompt')
  await until('both follow-ups reach ACP', () => prompts().length === 3, SLOW)
  assert.deepEqual(prompts()[1].params.prompt, [{ type: 'text', text: 'reply' }])
  assert.deepEqual(prompts()[2].params.prompt, [{ type: 'image', mimeType: image.mime, data: image.data }])
  assert.equal(received(record).filter((message) => message.method === 'session/cancel').length, 1)
  assert.deepEqual(permissionAnswers(record)[0]?.result, cancelled)
  await until('popped queue is no longer visible', () => row() && !row().queued, SLOW)
  assert.equal(idle(), false)
  assert.equal((await n.peer.call('session.interrupt', { session_id })).settled, true)
})

for (const failPreparation of [false, true]) {
  test(`send-now goes ahead of a preparing turn and ${failPreparation ? 'reports a successor preparation error' : 'starts the queued prompt, then the one it cut'}`, async (t) => {
    const { n, record, start } = await agyRuntime(t)
    const session_id = await start()
    const gate = Promise.withResolvers()
    const original = AgyAcpClient.prototype.ensureSessionLoaded
    let loads = 0
    t.mock.method(AgyAcpClient.prototype, 'ensureSessionLoaded', async function (...args) {
      loads += 1
      if (loads === 1) await gate.promise
      else if (failPreparation) throw new Error('Queued turn could not load its session')
      return original.apply(this, args)
    })
    const first = n.peer.call('session.send', { session_id, text: 'hold' })
    try {
      await until('first turn preparing', () => loads === 1, SLOW)
      assert.deepEqual(await n.peer.call('session.send', { session_id, text: 'reply' }), { ok: true, queued: true })
      assert.deepEqual(await n.peer.call('session.queue.send_now', { session_id }), { sent: true })
      await until('preparing turn cancelled', () => received(record).some((call) => call.method === 'session/cancel'), SLOW)
    } finally {
      gate.resolve()
      await first
    }

    const row = () => n.last('runtime.sessions')?.sessions.find((session) => session.session_id === session_id)
    const prompts = () => received(record).filter((call) => call.method === 'session/prompt').map((call) => call.params.prompt[0].text)
    if (failPreparation) {
      await until('successor preparation error published', () => row()?.turn_error === 'Queued turn could not load its session', SLOW)
      assert.deepEqual(row().queued, ['reply', 'hold'])
    } else {
      await until('the prompt that was cut before it was written follows', () => prompts().length === 2, SLOW)
    }
    assert.equal(loads, failPreparation ? 2 : 3)
    assert.deepEqual(prompts(), failPreparation ? [] : ['reply', 'hold'])
  })
}

test('requests that wait after a cut go out in their order', async () => {
  const client = new AgyAcpClient({ agyBin: '/usr/bin/false', log() {} })
  const sent = new Map()
  client.notify = () => {}
  client.call = async (_, { sessionId, prompt }) => { sent.set(sessionId, (sent.get(sessionId) ?? '') + prompt) }
  await Promise.all(Array.from({ length: 300 }, async (_, i) => {
    const id = `s${i}`, waits = [], later = ms => new Promise(resolve => setTimeout(resolve, ms)), at = performance.now()
    client.cancel(id)
    if (i % 3 === 0) setTimeout(() => client.cancel(id), i % 50)
    for (const text of ['A', 'B', 'C', 'D']) {
      waits.push(client.prompt(id, text))
      await later((i * 7) % 45)
    }
    await Promise.all(waits)
    assert.equal(sent.get(id), 'ABCD')
    assert.ok(performance.now() - at >= 95)
  }))
  const at = performance.now()
  await client.prompt('never cut', 'A')
  assert.ok(performance.now() - at < 50)
})

test('start with empty image entries opens an idle session without prompting', async (t) => {
  const { n, record, idle } = await agyRuntime(t)
  const { session } = await n.peer.call('session.start', { images: [{ mime: 'image/png' }] })
  assert.equal(session.status, 'idle')
  assert.equal(idle(), true)
  assert.equal(received(record).some((message) => message.method === 'session/prompt'), false)
})

test('a wedged prompt releases its foreground and preserves its ACP process', async (t) => {
  const logs = []
  const { n, record, start } = await agyRuntime(t, { runtime: { foregroundLimitMs: 350, log: (line) => logs.push(line) } })
  const pid = await start('ignore-cancel')
  const row = () => n.last('runtime.sessions')?.sessions.find((session) => session.session_id === pid)
  await until('timeout published', () => row()?.turn_error === unknownOutcomeText(), SLOW)
  assert.notEqual(row().status, 'working')
  await n.peer.call('session.send', { session_id: pid, text: 'reply' })
  await until('next prompt completes', () => row()?.last_text === 'Finished.', SLOW)
  assert.equal(row().turn_error, undefined)
  assert.equal(received(record).filter((m) => m.started).length, 1)
  assert.equal(received(record).some(m => m.method === 'session/cancel'), false)
  assert.equal(logs.some(line => line.includes('replacing the process')), false)
})

test('a wedged prompt preserves background work in a different session of the same ACP', async (t) => {
  const other = '22222222-3333-4444-8555-666666666666'
  const task = other + '/task-1'
  const logs = []
  let transcript
  const { n, record, start, idle } = await agyRuntime(t, {
    beforeStart(agyDir) {
      const logsDir = join(agyDir, 'brain', other, '.system_generated', 'logs')
      mkdirSync(logsDir, { recursive: true })
      transcript = join(logsDir, 'transcript.jsonl')
    },
    runtime: { foregroundLimitMs: 550, log: (line) => logs.push(line) },
  })
  const row = (pid) => n.last('runtime.sessions')?.sessions.find((session) => session.session_id === pid)
  const otherPid = toPersonaId(other)
  await n.peer.call('session.send', { session_id: otherPid, text: 'reply' })
  await until('the other session finishes its foreground reply', () => idle() && row(otherPid)?.last_text === 'Finished.', SLOW)
  const at = new Date().toISOString()
  const steps = [
    { step_index: 0, type: 'PLANNER_RESPONSE', created_at: at, tool_calls: [{ name: 'run_command', args: { CommandLine: 'run checks' } }] },
    { step_index: 1, type: 'GENERIC', status: 'RUNNING', created_at: at,
      content: 'Tool is running as a background task with task id: ' + task },
  ]
  writeFileSync(transcript, steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
  await n.peer.call('session.watch', { session_id: otherPid })
  await until('the shared worker has loaded the other session and its background task', () =>
    idle() && row(otherPid)?.background?.some((entry) => entry.id === task), SLOW)
  const pid = await start('ignore-cancel')
  await until('timeout published', () => row(pid)?.turn_error === unknownOutcomeText(), SLOW)
  assert.equal(row(pid)?.status, 'idle')

  await n.peer.call('session.send', { session_id: otherPid, text: 'reply' })
  await until('the other session can still finish a turn', () =>
    received(record).filter((msg) => msg.method === 'session/prompt' && msg.params.sessionId === other).length === 2, SLOW)
  assert.equal(received(record).filter((msg) => msg.started).length, 1, 'both recovery paths must preserve the shared worker')
  assert.equal(logs.some((line) => line.includes('replacing the process')), false)
  assert.equal(received(record).some((msg) => msg.method === 'session/cancel'), false)
})

test('a wedged prompt leaves the shared worker running while another session has a permission request', async (t) => {
  const other = '22222222-3333-4444-8555-666666666667'
  const { n, record, start } = await agyRuntime(t, {
    beforeStart: (agyDir) => mkdirSync(join(agyDir, 'brain', other), { recursive: true }),
    runtime: { foregroundLimitMs: 550 },
  })
  const otherPid = toPersonaId(other)
  await n.peer.call('session.send', { session_id: otherPid, text: 'ask' })
  await until('another session is waiting for permission', () => n.asked.length === 1, SLOW)
  const pid = await start('ignore-cancel')
  await until('only the stalled prompt reports an error', () => n.last('runtime.sessions')?.sessions.some((session) =>
    session.session_id === pid && session.turn_error === unknownOutcomeText()), SLOW)
  assert.equal(received(record).filter((msg) => msg.started).length, 1)
  assert.equal((await n.peer.call('session.interrupt', { session_id: otherPid })).settled, true)
  await until('the other prompt settles on the original worker', () => n.last('runtime.sessions')?.sessions.some(
    row => row.session_id === otherPid && row.status !== 'blocked' && row.status !== 'working'), SLOW)
  assert.equal(received(record).filter((msg) => msg.started).length, 1)
})

/** agy's own conversation summary for SESSION in agyDir: what nativeWorking reads. */
function nativeSummary(agyDir, status, stepCount) {
  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(SESSION, status, stepCount, '', '[]', new Date().toISOString())
  } finally {
    db.close()
  }
}

// #11108: interrupt answers settled once the running turn has ended, so agent_interrupt need not poll for it.
test('interrupt answers settled once agy ends the cancelled turn', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('hold')
  await until('the prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  await until('the row is working', () => status(pid) === 'working', SLOW)
  const res = await n.peer.call('session.interrupt', { session_id: pid })
  assert.equal(res?.settled, true)
  assert.ok(received(record).some((m) => m.ended === SESSION), 'agy ended the prompt before settled was answered')
  await until('the row is no longer working', () => status(pid) !== 'working', SLOW)
})

test('interrupt does not answer settled when agy never ends the cancelled turn', async (t) => {
  const { n, record, start, status } = await agyRuntime(t, { runtime: { interruptSettleMs: 300 } })
  const pid = await start('ignore-cancel')
  await until('the prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  const res = await n.peer.call('session.interrupt', { session_id: pid })
  assert.notEqual(res?.settled, true)
  assert.ok(received(record).some((m) => m.method === 'session/cancel'), 'the cancel was sent')
  await until('the local wait releases without a native cancel receipt', () => status(pid) !== 'working', SLOW)
  await n.peer.call('session.send', { session_id: pid, text: 'reply' })
  await until('next prompt actually reaches ACP', () => received(record).filter(m => m.method === 'session/prompt').length === 2, SLOW)
  assert.equal(received(record).filter(m => m.method === 'session/cancel').length, 1)
  assert.equal(received(record).filter(m => m.started).length, 1)
})

// A person's Stop is acknowledged once agy takes the cancel; the app must not wait the full interrupt budget for a slow
// turn to unwind, and a programmatic caller keeps that full wait.
test('an interactive interrupt acknowledges a slow cancel without waiting for the full settle', async (t) => {
  const { n, record, start } = await agyRuntime(t, { runtime: { interruptSettleMs: 5_000 } })
  const pid = await start('ignore-cancel')
  await until('the prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  const at = Date.now()
  const res = await n.peer.call('session.interrupt', { session_id: pid, interactive: true })
  const elapsed = Date.now() - at
  assert.notEqual(res?.settled, true, 'the turn has not ended')
  assert.equal(res?.state, 'cancelling')
  assert.ok(elapsed < 3_000, `interactive interrupt took ${elapsed} ms, want the fast window, not the 5 s settle`)
})

test('a programmatic interrupt keeps the full settle wait', async (t) => {
  const { n, record, start } = await agyRuntime(t, { runtime: { interruptSettleMs: 1_200 } })
  const pid = await start('ignore-cancel')
  await until('the prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  const at = Date.now()
  const res = await n.peer.call('session.interrupt', { session_id: pid })
  const elapsed = Date.now() - at
  assert.notEqual(res?.settled, true, 'the turn has not ended')
  assert.equal(res?.state, undefined, 'only a person\'s Stop gets the early acknowledgement')
  assert.ok(elapsed >= 1_000, `programmatic interrupt returned after ${elapsed} ms, want the full settle wait`)
})

// The cancelled turn's remaining steered prompts must be aborted at once, not drained for up to 2 s after the reply
// already ended (interruptSettleMs bounds that drain).
test('interrupt aborts remaining steered prompts instead of draining them', async (t) => {
  const { n, record, start } = await agyRuntime(t, { runtime: { interruptSettleMs: 6_000 } })
  const pid = await start('hold')
  const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
  await until('the first prompt is running', () => prompts().length === 1, SLOW)
  assert.deepEqual(await n.peer.call('session.send', { session_id: pid, text: 'hold', steer: true }), { ok: true })
  await until('the steered prompt is running beside it', () => prompts().length === 2, SLOW)
  const at = Date.now()
  const res = await n.peer.call('session.interrupt', { session_id: pid })
  const elapsed = Date.now() - at
  assert.equal(res?.settled, true)
  assert.ok(elapsed < 1_500, `interrupt took ${elapsed} ms, want no drain of the steered prompt`)
})

// #11108: agy's summary can still say running right after a confirmed cancel; that alone is not work. A new native
// step is.
test('a summary still running after a confirmed cancel does not keep the row working until a new step', async (t) => {
  let agyDir
  const { n, record, start, status, refresh } = await agyRuntime(t, {
    beforeStart: (dir) => { agyDir = dir; nativeSummary(dir, 'CASCADE_RUN_STATUS_RUNNING', 1) },
  })
  const pid = await start('hold')
  await until('the prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  assert.equal((await n.peer.call('session.interrupt', { session_id: pid }))?.settled, true)
  await until('the row is no longer working', () => status(pid) !== undefined && status(pid) !== 'working', SLOW)
  assert.notEqual(await refresh(pid), 'working', 'the stale summary alone does not make it working again')
  nativeSummary(agyDir, 'CASCADE_RUN_STATUS_RUNNING', 2)
  assert.equal(await refresh(pid), 'working', 'a new native step is work again')
})

test('interrupt withdraws the permission card, answers agy cancelled and ends the turn', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('ask')
  await until('the card is on the phone', () => n.asked.length === 1, SLOW)
  assert.equal(n.asked[0].kind, 'permission')
  await n.peer.call('session.interrupt', { session_id: pid })
  await until('the card is withdrawn', () => n.last('interaction.cancel')?.id === n.asked[0].id, SLOW)
  await until('agy hears cancelled', () => permissionAnswers(record).length === 1, SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  const cancels = received(record).filter((m) => m.method === 'session/cancel')
  assert.equal(cancels.length, 1)
  assert.equal('id' in cancels[0], false, 'session/cancel carries no id')
  await until('the turn ends', () => status(pid) === 'done', SLOW)
})

test('close cancels the active turn and withdraws its permission card even without native session/close', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('ask')
  await until('the card is on the phone', () => n.asked.length === 1, SLOW)
  await n.peer.call('session.close', { session_id: pid })
  await until('the card is withdrawn', () => n.last('interaction.cancel')?.id === n.asked[0].id, SLOW)
  await until('the native prompt ended', () => received(record).some((m) => m.ended === SESSION), SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  await until('the session is no longer live', () => status(pid) === undefined, SLOW)
  await assert.rejects(n.peer.call('session.send', { session_id: pid, text: 'Continue' }), /session is closed/)
  const hellos = n.hellos
  const inventories = n.all('runtime.sessions').length
  n.peer.close()
  await until('the runtime reconnects', () => n.hellos > hellos, SLOW)
  await until('the closed inventory is republished', () => n.all('runtime.sessions').length > inventories && n.last('runtime.sessions')?.sessions.length === 0, SLOW)
})

test('close prevents queued prompts from starting after cancellation', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('hold')
  await until('the first prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  await n.peer.call('session.send', { session_id: pid, text: 'Queued' })
  await n.peer.call('session.close', { session_id: pid })
  await until('the native prompt ended', () => received(record).some((m) => m.ended === SESSION), SLOW)
  await until('the session is no longer live', () => status(pid) === undefined, SLOW)
  assert.equal(received(record).filter((m) => m.method === 'session/prompt').length, 1)
})

test('a permission request crossing close is cancelled without a new card', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('ask-on-cancel')
  await until('the prompt is running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  await n.peer.call('session.close', { session_id: pid })
  await until('the native prompt ended', () => received(record).some((m) => m.ended === SESSION), SLOW)
  await until('the session is no longer live', () => status(pid) === undefined, SLOW)
  assert.equal(n.asked.length, 0)
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
})

test('a permission request that crosses the interrupt is answered cancelled without a card', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('ask-on-cancel')
  await until('the prompt reaches the agent', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  await n.peer.call('session.interrupt', { session_id: pid })
  await until('agy hears cancelled', () => permissionAnswers(record).length === 1, SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  await until('the turn ends', () => status(pid) === 'done', SLOW)
  assert.equal(n.asked.length, 0, 'no card went to the phone')
})

test('a card still out when the turn ends is withdrawn and agy hears cancelled', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('ask-then-end')
  await until('agy hears cancelled', () => permissionAnswers(record).length === 1, SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  await until('the card is withdrawn', () => n.last('interaction.cancel'), SLOW)
  for (const ix of n.asked) assert.ok(n.all('interaction.cancel').some((c) => c.id === ix.id), 'every card that went out is taken off')
  await until('the turn ends', () => status(pid) === 'done', SLOW)
})

test('an answered card still selects the matching agy option', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  n.resolve = () => ({ allow: true })
  const pid = await start('ask')
  await until('agy hears the answer', () => permissionAnswers(record).length === 1, SLOW)
  assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'allow' } })
  assert.equal(n.all('interaction.cancel').length, 0, 'an answered card is not withdrawn')
  await n.peer.call('session.interrupt', { session_id: pid })
  await until('the turn ends', () => status(pid) === 'done', SLOW)
})

test('interrupt cancels every queued follow-up without applying its options', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('hold')
  await until('first prompt running', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
  await n.peer.call('session.send', { session_id: pid, text: 'Queued one', model: 'queued-model' })
  await n.peer.call('session.send', { session_id: pid, text: 'Queued two' })
  assert.deepEqual(await n.peer.call('session.interrupt', { session_id: pid }), { ok: true, settled: true })
  await assert.rejects(n.peer.call('session.queue.send_now', { session_id: pid }), { code: 'nothing_queued' })
  await until('queue no longer working', () => status(pid) !== 'working', SLOW)
  assert.equal(received(record).filter((m) => m.method === 'session/prompt').length, 1)
  assert.equal(received(record).some((m) => m.params?.modelId === 'queued-model'), false)
})

// Send now or a queue edit that finds nothing queued means the caller holds a stale list: the runtime publishes its
// list again at once instead of leaving phantom queued rows until some later change (#33727). That list is the one it
// sent last, which it does not send twice unless asked to (#51589), so the line itself shows the push.
test('send-now on an empty queue publishes the session list again', async (t) => {
  const { n, start, replied } = await agyRuntime(t)
  const pid = await start('reply')
  await until('turn settled', () => replied(pid, 'Finished.'), SLOW)
  const lines = () => n.all('runtime.sessions')
  const row = (list) => list.sessions.find((s) => s.session_id === pid)
  // Let the pushes the turn scheduled land: the list sent last is the empty-queue one.
  const settle = async () => {
    let count = lines().length
    for (;;) {
      await delay(500)
      if (lines().length === count) return count
      count = lines().length
    }
  }
  for (const [method, params] of [['session.queue.send_now', {}], ['session.queue.edit', { keep: [] }]]) {
    const settled = await settle()
    assert.equal(row(lines().at(-1)).queued, undefined, 'the list sent last already shows no queue')
    await assert.rejects(n.peer.call(method, { session_id: pid, ...params }), { code: 'nothing_queued' })
    await until(`${method} published the list again`, () => lines().length > settled, 2_000)
    assert.equal(row(lines().at(-1)).queued, undefined)
  }
})

test('permission cards use the runtime, session, kind and tool call key', async (t) => {
  const { n, start } = await agyRuntime(t)
  const pid = await start('ask')
  await until('permission card', () => n.asked.length > 0, SLOW)
  const { interactionId } = await import('../../runtime-sdk/index.js')
  assert.equal(n.asked[0].id, interactionId('agy', pid, 'permission', 'call-1'))
})

test('permission cards normalize canonical tool names before display titles', async (t) => {
  const cases = [
    ['_meta.toolName beats name and a raw-shell title',
      { _meta: { toolName: 'run_command' }, name: 'view_file', kind: 'read', title: 'printf hello', rawInput: { CommandLine: 'printf hello' } },
      'Bash', { command: 'printf hello', description: '' }, 'printf hello'],
    ['name beats a raw-shell title',
      { name: 'run_command', kind: 'execute', title: 'git status --short', rawInput: { command: 'git status --short' } },
      'Bash', { command: 'git status --short', description: '' }, 'git status --short'],
    ['name beats a File title for a write',
      { name: 'write_to_file', kind: 'edit', title: 'File /tmp/result.txt', rawInput: { TargetFile: '/tmp/result.txt', CodeContent: 'new\n' } },
      'Write', { file_path: '/tmp/result.txt', content: 'new\n' }, '/tmp/result.txt'],
    ['execute kind normalizes a raw-shell title',
      { kind: 'execute', title: 'npm test', rawInput: { command: 'npm test' } },
      'Bash', { command: 'npm test', description: '' }, 'npm test'],
    ['edit kind plus Content normalizes a File title to Write',
      { kind: 'edit', title: 'File /tmp/draft.txt', rawInput: { Path: '/tmp/draft.txt', Content: 'draft', Overwrite: true } },
      'Write', { file_path: '/tmp/draft.txt', content: 'draft' }, '/tmp/draft.txt'],
    ['read kind remains Read',
      { kind: 'read', title: 'File /tmp/input.txt', rawInput: { AbsolutePath: '/tmp/input.txt' } },
      'Read', { file_path: '/tmp/input.txt' }, '/tmp/input.txt'],
    ['command evidence cannot be downgraded by read presentation',
      { kind: 'read', title: 'File /tmp/result.txt', rawInput: { CommandLine: 'cat /tmp/result.txt' } },
      'Bash', { command: 'cat /tmp/result.txt', description: '' }, 'cat /tmp/result.txt'],
    ['write evidence cannot be downgraded by read presentation',
      { kind: 'read', title: 'File /tmp/draft.txt', rawInput: { TargetFile: '/tmp/draft.txt', Content: 'new' } },
      'Write', { file_path: '/tmp/draft.txt', content: 'new' }, '/tmp/draft.txt'],
    ['execute kind retains a command supplied only by the title',
      { kind: 'execute', title: 'git diff --check', rawInput: {} },
      'Bash', { command: 'git diff --check', description: '' }, 'git diff --check'],
    ['edit kind retains a path supplied only by a File title',
      { kind: 'edit', title: 'File /tmp/from-title.txt', rawInput: { Content: 'new' } },
      'Write', { file_path: '/tmp/from-title.txt', content: 'new' }, '/tmp/from-title.txt'],
    ['a distinct human title remains readable beside the command',
      { name: 'run_command', kind: 'execute', title: 'Run focused tests', rawInput: { command: 'npm test' } },
      'Bash', { command: 'npm test', description: 'Run focused tests' }, 'npm test'],
    ['Run-prefixed Persona MCP title normalizes to mcp__persona__<tool>',
      { kind: 'other', title: 'Run mcp_persona_19d68ad7_todo_decisions', rawInput: { todo_id: 'todo_1' } },
      'mcp__persona__todo_decisions', { todo_id: 'todo_1' }, 'todo_id: todo_1'],
    ['Run-prefixed proxied persona_call title unwraps target tool',
      { kind: 'other', title: `Run mcp_${MCP_SERVER_NAMES[1]}_19d68ad7_persona_call`, rawInput: { name: 'todo_decisions', arguments: { todo_id: 'todo_2' } } },
      'mcp__persona__todo_decisions', { todo_id: 'todo_2' }, 'todo_id: todo_2'],
  ]
  for (const [name, toolCall, toolName, toolInput, summary] of cases) {
    await t.test(name, async (t) => {
      const { n, start } = await agyRuntime(t)
      await start(`ask-shape ${JSON.stringify(toolCall)}`)
      await until('permission card', () => n.asked.length === 1, SLOW)
      assert.equal(n.asked[0].tool_name, toolName)
      assert.deepEqual(n.asked[0].tool_input, toolInput)
      assert.equal(n.asked[0].summary, summary)
    })
  }
})


test('cancelling before a prompt starts does not poison the next permission request', async (t) => {
  const { n, record, start } = await agyRuntime(t)
  const pid = await start()
  n.resolve = () => ({ allow: true })
  const [, interrupted] = await Promise.all([
    n.peer.call('session.send', { session_id: pid, text: 'hold' }),
    n.peer.call('session.interrupt', { session_id: pid }),
  ])
  assert.equal(interrupted.settled, true)
  assert.equal(received(record).some((call) => call.method === 'session/prompt'), false)
  await n.peer.call('session.send', { session_id: pid, text: 'ask' })
  await until('next permission answered', () => permissionAnswers(record).length > 0, SLOW)
  assert.equal(n.asked.length, 1)
  assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'allow' } })
  await n.peer.call('session.interrupt', { session_id: pid })
})

test('interrupt does not report settled while a later send is running', async (t) => {
  const { n, record, start, status } = await agyRuntime(t)
  const pid = await start('hold')
  await until('first prompt running', () => received(record).some((call) => call.method === 'session/prompt'), SLOW)
  let release, entered = false
  const gate = new Promise((resolve) => { release = resolve })
  const original = AgyAcpClient.prototype.cancel
  const mocked = t.mock.method(AgyAcpClient.prototype, 'cancel', async function (...args) {
    await original.apply(this, args)
    entered = true
    await gate
  })
  const interrupted = n.peer.call('session.interrupt', { session_id: pid })
  try {
    await until('old turn ended during cancel', () => entered && received(record).some((call) => call.ended === SESSION) && status(pid) !== 'working', SLOW)
    await n.peer.call('session.send', { session_id: pid, text: 'hold' })
    await until('later prompt running', () => received(record).filter((call) => call.method === 'session/prompt').length === 2, SLOW)
  } finally {
    release()
    mocked.mock.restore()
  }
  assert.notEqual((await interrupted).settled, true)
  await n.peer.call('session.interrupt', { session_id: pid })
})

test('an uncancelled successor clears cancellation left by a preparing turn', async (t) => {
  const { n, record, start } = await agyRuntime(t)
  const pid = await start()
  n.resolve = () => ({ allow: true })
  let release, entered = false, hold = true
  const gate = new Promise((resolve) => { release = resolve })
  const original = AgyAcpClient.prototype.ensureSessionLoaded
  const mocked = t.mock.method(AgyAcpClient.prototype, 'ensureSessionLoaded', async function (...args) {
    if (hold) {
      hold = false
      entered = true
      await gate
    }
    return original.apply(this, args)
  })
  const first = n.peer.call('session.send', { session_id: pid, text: 'hold' })
  let interrupted
  try {
    await until('first turn preparing', () => entered, SLOW)
    interrupted = n.peer.call('session.interrupt', { session_id: pid })
    await until('preparing turn cancelled', () => received(record).some((call) => call.method === 'session/cancel'), SLOW)
    assert.equal((await n.peer.call('session.send', { session_id: pid, text: 'ask' })).queued, true)
    assert.equal(received(record).some((call) => call.method === 'session/prompt'), false)
  } finally {
    release()
    mocked.mock.restore()
    await first
    await interrupted
  }
  await until('successor permission answered', () => permissionAnswers(record).length === 1, SLOW)
  assert.equal(received(record).filter((call) => call.method === 'session/prompt').length, 1)
  assert.equal(n.asked.length, 1)
  assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'allow' } })
  await n.peer.call('session.interrupt', { session_id: pid })
})

test('permission cards forward always_label, honor always responses, and never select reject options on allow or bypass', async (t) => {
  const fullOptions = [
    { optionId: 'once', name: 'Allow once', kind: 'allow_once' },
    { optionId: 'always', name: 'Always allow run_command', kind: 'allow_always' },
    { optionId: 'reject', name: 'Reject', kind: 'reject_once' },
  ]

  await t.test('allow_always exposes always_label and selects allow_always on { allow: true, always: true }', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: true, always: true })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`)
    await until('permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked[0].always_label, 'Always allow run_command')
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'always' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('allow_once is selected on { allow: true, always: false } when both options exist', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: true, always: false })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`)
    await until('permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked[0].always_label, 'Always allow run_command')
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('blank allow_always name falls back to Always allow', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: true, always: true })
    const opts = [
      { optionId: 'once', name: 'Allow', kind: 'allow_once' },
      { optionId: 'always', name: '   ', kind: 'allow_always' },
    ]
    const pid = await start(`ask-options ${JSON.stringify(opts)}`)
    await until('permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked[0].always_label, 'Always allow')
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'always' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('without allow_always, always_label is omitted and always falls back to allow_once', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: true, always: true })
    const pid = await start('ask')
    await until('permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal('always_label' in n.asked[0], false)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'allow' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('reject-only options cancel on allow instead of picking opts[0]', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: true })
    const rejectOnly = [{ optionId: 'reject', name: 'Reject', kind: 'reject_once' }]
    const pid = await start(`ask-options ${JSON.stringify(rejectOnly)}`)
    await until('permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal('always_label' in n.asked[0], false)
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('bypassPermissions cancels reject-only options without prompting and still selects allow_always when offered', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    const rejectOnly = [{ optionId: 'reject', name: 'Reject', kind: 'reject_once' }]
    const pid = await start(`ask-options ${JSON.stringify(rejectOnly)}`, { permission_mode: 'bypassPermissions' })
    await until('bypass reject-only answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 0)
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
    await n.peer.call('session.interrupt', { session_id: pid })

    await n.peer.call('session.send', { session_id: pid, text: `ask-options ${JSON.stringify(fullOptions)}` })
    await until('bypass allow_always answered', () => permissionAnswers(record).length === 2, SLOW)
    assert.equal(n.asked.length, 0)
    assert.deepEqual(permissionAnswers(record)[1].result, { outcome: { outcome: 'selected', optionId: 'always' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('dismissed or unanswered resolutions cancel instead of selecting reject_once or reject_always', async (t) => {
    const rejectAlwaysOptions = [
      { optionId: 'once', name: 'Allow', kind: 'allow_once' },
      { optionId: 'reject-forever', name: 'Always reject', kind: 'reject_always' },
    ]
    for (const answer of [{ dismiss: true }, undefined]) {
      const { n, record, start } = await agyRuntime(t)
      n.resolve = () => answer
      const pid = await start(`ask-options ${JSON.stringify(rejectAlwaysOptions)}`)
      await until('dismissed permission answered', () => permissionAnswers(record).length === 1, SLOW)
      assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
      await n.peer.call('session.interrupt', { session_id: pid })
    }
  })

  await t.test('a restart/update interruption is an ACP transport error, and a real denial still selects reject_once', async (t) => {
    {
      const { n, record, start } = await agyRuntime(t)
      n.resolve = () => {
        throw new RpcError('outdated external agy companion; update-only connection', 'runtime_conflict')
      }
      const pid = await start('ask')
      const answer = await until('unavailable permission answered', () => permissionAnswers(record)[0], SLOW)
      assert.equal(answer.result, undefined, 'a transport failure must not produce cancelled or a selected option')
      assert.equal(answer.error?.code, -32000)
      assert.match(answer.error?.message || '', /updating the Antigravity runtime/i)
      assert.doesNotMatch(answer.error?.message || '', /denied/i)
      assert.equal(n.asked.length, 1)
      await n.peer.call('session.interrupt', { session_id: pid })
    }
    {
      const { n, record, start } = await agyRuntime(t)
      n.resolve = () => ({ allow: false })
      const pid = await start('ask')
      await until('real denial answered', () => permissionAnswers(record).length === 1, SLOW)
      assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
      assert.equal(permissionAnswers(record)[0].error, undefined)
      await n.peer.call('session.interrupt', { session_id: pid })
    }
  })

  await t.test('explicit deny selects reject_once even when always is set', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: false, always: true })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`)
    await until('denied permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('allow_always without allow_once does not escalate { allow: true, always: false }', async (t) => {
    const alwaysOnly = [
      { optionId: 'always', name: 'Always\n  allow\ttool', kind: 'allow_always' },
      { optionId: 'reject', name: 'Reject', kind: 'reject_once' },
    ]
    const { n, record, start } = await agyRuntime(t)
    n.resolve = () => ({ allow: true, always: false })
    const pid = await start(`ask-options ${JSON.stringify(alwaysOnly)}`)
    await until('single-use allow answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked[0].always_label, 'Always allow tool')
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
    await n.peer.call('session.interrupt', { session_id: pid })

    n.resolve = () => ({ allow: true, always: true })
    await n.peer.call('session.send', { session_id: pid, text: `ask-options ${JSON.stringify(alwaysOnly)}` })
    await until('explicit always allow answered', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record)[1].result, { outcome: { outcome: 'selected', optionId: 'always' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('Assistant sessions omit always_label and never pass allow_always to ACP', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    assert.equal(n.hello.caps.keep_always, true)
    n.resolve = () => ({ allow: true, always: true })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`, { assistant: true })
    await until('assistant permission answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal('always_label' in n.asked[0], false)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })

    // Remembered hub Always grant on a second matching call still selects allow_once, never allow_always.
    n.resolve = () => ({ allow: true, always: true, remembered: true })
    await n.peer.call('session.send', { session_id: pid, text: `ask-options ${JSON.stringify(fullOptions)}`, assistant: true })
    await until('remembered assistant permission answered', () => permissionAnswers(record).length === 2, SLOW)
    assert.equal('always_label' in n.asked[1], false)
    assert.deepEqual(permissionAnswers(record)[1].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })

    // Assistant request lacking allow_once (allow_always-only) cancels without raising a card or selecting allow_always.
    const alwaysOnly = [
      { optionId: 'always', name: 'Always allow', kind: 'allow_always' },
      { optionId: 'reject', name: 'Reject', kind: 'reject_once' },
    ]
    await n.peer.call('session.send', { session_id: pid, text: `ask-options ${JSON.stringify(alwaysOnly)}`, assistant: true })
    await until('assistant allow_always-only cancelled without asking hub', () => permissionAnswers(record).length === 3, SLOW)
    assert.equal(n.asked.length, 2)
    assert.deepEqual(permissionAnswers(record)[2].result, cancelled)
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('Assistant run_command in bypassPermissions routes through rt.ask when node has assistant_command_gate, forwards resolved Cwd, and never selects allow_always', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const olCmd = `ol POST /conversations/c1/messages '{"text":"hello"}'`
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: olCmd, Cwd: 'subdir' } },
      options: fullOptions,
    }
    n.resolve = () => ({ allow: true, always: true })
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('gated assistant bash allowed', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 1)
    assert.equal(n.asked[0].tool_name, 'Bash')
    assert.equal(n.asked[0].tool_input.command, olCmd)
    assert.equal(n.asked[0].permission_mode, 'bypassPermissions')
    assert.equal(n.asked[0].cwd.endsWith('/subdir') || n.asked[0].cwd.endsWith('\\subdir'), true)
    assert.equal('always_label' in n.asked[0], false)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })

    // Explicit gate denial selects reject_once.
    n.resolve = () => ({ allow: false, message: 'denied by gate' })
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(askSpec)}`, assistant: true })
    await until('gated assistant bash denied', () => permissionAnswers(record).length === 2, SLOW)
    assert.equal(n.asked.length, 2)
    assert.deepEqual(permissionAnswers(record)[1].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await n.peer.call('session.interrupt', { session_id: pid })

    // Non-Bash tool in bypassPermissions still bypasses locally and selects allow_once (never allow_always).
    const writeSpec = {
      toolCall: { name: 'write_file', rawInput: { Path: '/tmp/a.txt', Content: 'ok' } },
      options: fullOptions,
    }
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(writeSpec)}`, assistant: true })
    await until('assistant non-Bash bypassed with allow_once', () => permissionAnswers(record).length === 3, SLOW)
    assert.equal(n.asked.length, 2)
    assert.deepEqual(permissionAnswers(record)[2].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })

    // allow_always-only without allow_once cancels instead of leaking native always grant on Assistant bypass.
    const alwaysOnlyWrite = {
      toolCall: { name: 'write_file', rawInput: { Path: '/tmp/b.txt', Content: 'ok' } },
      options: [{ optionId: 'always', name: 'Always allow', kind: 'allow_always' }],
    }
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(alwaysOnlyWrite)}`, assistant: true })
    await until('assistant allow_always-only cancelled', () => permissionAnswers(record).length === 4, SLOW)
    assert.equal(n.asked.length, 2)
    assert.deepEqual(permissionAnswers(record)[3].result, cancelled)
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('Assistant run_command in bypassPermissions on an older node without assistant_command_gate bypasses locally with allow_once only', async (t) => {
    const { n, record, start } = await agyRuntime(t)
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('legacy node assistant bypass answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 0)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('PERSONA_AGY_ASSISTANT_COMMAND_GATE=off answers Assistant run_command in bypassPermissions locally with allow_once only', async (t) => {
    const { n, record, start } = await agyRuntime(t, {
      node: { features: ['prefer_running', 'assistant_command_gate'] },
      runtime: { env: { ...process.env, PERSONA_AGY_ASSISTANT_COMMAND_GATE: 'off' } },
    })
    n.resolve = () => ({ allow: true, always: true })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('switched-off gate assistant bypass answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 0)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('assistantCommandGate: false still asks the node with the session mode outside bypassPermissions', async (t) => {
    const { n, record, start } = await agyRuntime(t, {
      node: { features: ['prefer_running', 'assistant_command_gate'] },
      runtime: { assistantCommandGate: false },
    })
    n.resolve = () => ({ allow: true, always: true })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`, { assistant: true, permission_mode: 'default' })
    await until('default-mode assistant bash asked the node', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 1)
    assert.equal(n.asked[0].tool_name, 'Bash')
    assert.equal(n.asked[0].permission_mode, 'default')
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('non-assistant run_command in bypassPermissions stays local even when node advertises assistant_command_gate', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`, { permission_mode: 'bypassPermissions' })
    await until('non-assistant bypass answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 0)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'always' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('interrupting an Assistant turn while waiting on assistant_command_gate cancels cleanly', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const pid = await start(`ask-options ${JSON.stringify(fullOptions)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('gated assistant card pending', () => n.asked.length === 1, SLOW)
    await n.peer.call('session.interrupt', { session_id: pid })
    await until('gated assistant card cancelled on interrupt', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  })

  await t.test('Assistant run_command over 24KB preserves the full unclipped command for node gate inspection', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const tail = `; lark-cli im +messages-send --chat-id oc_test --text "tail"`
    const longCmd = `echo ${'A'.repeat(26 * 1024)} ${tail}`
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: longCmd, Cwd: '', cwd: 'sub-2' } },
      options: fullOptions,
    }
    n.resolve = () => ({ allow: false, message: 'blocked' })
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('long assistant command denied by gate', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 1)
    assert.equal(n.asked[0].tool_input.command, longCmd)
    assert.equal(n.asked[0].tool_input.command.endsWith(tail), true)
    assert.equal(n.asked[0].cwd.endsWith('/sub-2') || n.asked[0].cwd.endsWith('\\sub-2'), true)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('Assistant run_command in bypassPermissions does not fail open during a brief node disconnect', async (t) => {
    const { n, record, start } = await agyRuntime(t, {
      node: { features: ['prefer_running', 'assistant_command_gate'] },
      runtime: { retryMs: 400 },
    })
    const pid = await start('reply', { assistant: true, permission_mode: 'bypassPermissions' })
    await until('first reply settled', () => received(record).some((m) => m.method === 'session/prompt'), SLOW)
    const triggerFile = `${record}.go`
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"reconnect"}'` } },
      options: fullOptions,
      waitFile: triggerFile,
    }
    let releaseHello
    n.holdHello = new Promise((resolve) => { releaseHello = resolve })
    n.resolve = async () => {
      await n.holdHello
      return { allow: false }
    }
    const prevPeer = n.peer
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(askSpec)}`, assistant: true })
    await until('second prompt reached fake ACP', () => received(record).filter((m) => m.method === 'session/prompt').length === 2, SLOW)
    // Disconnect the node and hold reconnect hello so rt.ready is guaranteed false when ACP asks permission.
    prevPeer.close(new Error('node restart'))
    await until('disconnected from fake node', () => !n.peers.has(prevPeer), SLOW)
    writeFileSync(triggerFile, 'go')
    await until('ACP emitted permission while node disconnected', () => received(record).some((m) => m.askedPermission), SLOW)
    await delay(100)
    assert.equal(permissionAnswers(record).length, 0, 'assistant run_command must not fail open while node is disconnected')
    releaseHello()
    await until('reconnected node received gated ask', () => n.asked.length >= 1, SLOW)
    await until('denied after reconnect', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('non-assistant run_command does not attach per-call cwd onto permission cards', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    n.resolve = () => ({ allow: true })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: 'ls', Cwd: '/tmp' } },
      options: fullOptions,
    }
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`)
    await until('non-assistant bash answered', () => permissionAnswers(record).length === 1, SLOW)
    assert.equal(n.asked.length, 1)
    assert.equal('cwd' in n.asked[0], false)
    await n.peer.call('session.interrupt', { session_id: pid })
  })

  await t.test('detached pending permission holds the turn without executing, cancelling, or recording an error', async (t) => {
    const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"wait"}'` } },
      options: fullOptions,
    }
    n.resolve = (ix) => ({ dismiss: true, pending: true, approval_id: ix.id, message: 'Still waiting for owner.' })
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('pending permission resumes waiting', () => n.asked.length === 2, SLOW)
    assert.equal(permissionAnswers(record).length, 0)
    assert.equal(received(record).some((m) => m.method === 'session/cancel'), false)
    await until('pending card shown blocked', () => status(pid) === 'blocked', SLOW)
    const row = n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    assert.equal(row?.turn_error, undefined)
    assert.equal(received(record).filter((m) => m.method === 'session/prompt').length, 1)
    const items = await n.peer.call('session.items', { session_id: pid })
    assert.equal(items.items.some((it) => it.kind === 'notice' && it.text === '已中断'), false)
    await n.peer.call('session.interrupt', { session_id: pid })
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
  })

  await t.test('detached pending permission consumes a fresh grant before running a queued clarification', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"clarify"}'` } },
      options: fullOptions,
      endOnAnswer: true,
    }
    const pendingGate = Promise.withResolvers()
    n.resolve = () => pendingGate.promise
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('card waiting on hub', () => n.asked.length === 1, SLOW)
    // Owner asks a clarification question while the approval detaches as pending.
    const queued = await n.peer.call('session.send', { session_id: pid, text: 'reply', assistant: true })
    assert.deepEqual(queued, { ok: true, queued: true })
    const approvalGate = Promise.withResolvers()
    const original = n.asked[0]
    n.resolve = ({ id, continue_approval_id, ...call }) => {
      if (id === original.id) return approvalGate.promise
      assert.deepEqual({ ...call, id: original.id }, original)
      assert.equal(continue_approval_id, original.id)
      assert.equal(n.asked.length, 3)
      return { allow: true, approval_id: original.id }
    }
    pendingGate.resolve({ dismiss: true, pending: true, approval_id: original.id, message: 'Owner asked a question.' })
    await until('same approval waits again', () => n.asked.length === 2, SLOW)
    assert.equal(n.asked[0].id, n.asked[1].id)
    assert.equal(permissionAnswers(record).length, 0)
    assert.equal(received(record).some((m) => m.method === 'session/cancel'), false)
    approvalGate.resolve({ dismiss: true, approval_id: original.id, reason: 'detached_approved' })
    await until('ACP permission consumes the grant', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'once' } })
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    await until('queued clarification question runs next', () => prompts().length === 2, SLOW)
    assert.deepEqual(prompts()[1].params.prompt, [{ type: 'text', text: 'reply' }])
    const row = () => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    await until('clarification answer completed', () => row()?.last_text === 'Finished.', SLOW)
    assert.equal(row()?.turn_error, undefined)
  })

  await t.test('supervisor permissions keep allows quiet and deliver the attributed denial once', async (t) => {
    const { n, record, start, replied } = await agyRuntime(t)
    const toolCall = { name: 'run_command', rawInput: { CommandLine: 'pwd' } }
    const reason = 'Use the saved report.'
    const receipt = 'The supervising conversation declined. Feedback: ' + reason
    let calls = 0
    n.resolve = () => ++calls <= 2
      ? { allow: true, answered_by: 'assistant', receipt_message: 'The supervisor allowed this call.' }
      : { allow: false, answered_by: 'assistant', message: reason, reason, receipt_message: receipt }
    const spec = {
      asks: ['first', 'second', 'third'].map(toolCallId => ({ toolCallId, toolCall })),
      options: fullOptions,
      endOnAnswer: true,
      followUps: [{ reply: 'Understood.' }],
    }
    const pid = await start(`ask-full ${JSON.stringify(spec)}`)
    await until('three permissions answered', () => permissionAnswers(record).length === 3, SLOW)
    await until('reviewer feedback received', () => replied(pid, 'Understood.'), SLOW)
    const prompts = received(record).filter(m => m.method === 'session/prompt')
    assert.equal(prompts.length, 2)
    assert.deepEqual(prompts[1].params.prompt, [{ type: 'text', text: autoContinue + '（没有执行）' + receipt }])
    assert.equal(n.last('runtime.sessions')?.sessions.find(s => s.session_id === pid)?.queued, undefined)
  })

  await t.test('explicit deny with owner note delivers refusal follow-up after turn ends while plain denies do not', async (t) => {
    const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"verbose"}'` } },
      options: fullOptions,
      endOnAnswer: true,
    }
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')

    // 1. Explicit deny WITH user-written note sends refusal note as follow-up turn.
    n.resolve = () => ({ allow: false, message: '  Keep it under one line  ' })
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('deny-with-note answered reject_once', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await until('refusal note delivered as follow-up prompt', () => prompts().length === 2, SLOW)
    assert.deepEqual(prompts()[1].params.prompt, [{ type: 'text', text: '（没有执行）Keep it under one line' }])
    // The follow-up turn is held by fake-acp-cancel (default hold mode); verify it never polluted row.queued, then interrupt it.
    const row = () => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    assert.equal(row()?.queued, undefined)
    await n.peer.call('session.interrupt', { session_id: pid })
    await until('follow-up settled after interrupt', () => status(pid) !== 'working', SLOW)

    // 2. Plain deny WITHOUT note does not send an extra turn.
    n.resolve = () => ({ allow: false })
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(askSpec)}`, assistant: true })
    await until('plain deny answered', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record)[1].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await until('plain deny turn ended', () => received(record).filter((m) => m.ended === SESSION).length === 3, SLOW)
    await until('session idle after plain deny', () => status(pid) !== 'working', SLOW)
    assert.equal(prompts().length, 3, 'plain deny without note must not start a follow-up turn')

    // 3. Interrupting a turn that received a deny note drops the pending refusal follow-up.
    const holdAskSpec = { ...askSpec, endOnAnswer: false }
    n.resolve = () => ({ allow: false, message: 'Should be dropped on cancel' })
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(holdAskSpec)}`, assistant: true })
    await until('hold deny answered', () => permissionAnswers(record).length === 3, SLOW)
    await n.peer.call('session.interrupt', { session_id: pid })
    await until('cancelled turn settled', () => status(pid) !== 'working', SLOW)
    assert.equal(prompts().length, 4, 'interrupted turn must drop its queued refusal note')
  })

  await t.test('Assistant gate_rule denial cancels ACP permission and delivers one policy follow-up with the reason', async (t) => {
    const { n, record, start, replied } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: 'cat /proc/1/environ' } },
      options: fullOptions,
      endOnAnswer: true,
      endStopReason: 'cancelled',
      followUps: [{ reply: 'Process environment reads are blocked by policy.' }],
    }
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    const reason = 'Reading /proc/*/environ is forbidden by Persona policy.'
    n.resolve = () => ({ allow: false, message: `  ${reason}  `, reason: 'gate_rule' })

    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('gate_rule answered cancelled', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
    await until('policy follow-up delivered and settled', () => prompts().length === 2 && replied(pid, 'Process environment reads are blocked by policy.'), SLOW)
    const followUpText = prompts()[1].params.prompt[0].text
    assert.ok(followUpText.startsWith(autoContinue))
    assert.match(followUpText, /Persona command policy blocked the command \(not a manual user rejection\)/)
    assert.ok(followUpText.includes(reason), 'follow-up must include the verbatim gate_rule reason')
    const row = n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    assert.equal(row?.queued, undefined)
    assert.equal(row?.turn_error, undefined)
    assert.equal(row?.last_text, 'Process environment reads are blocked by policy.')
    const items = await n.peer.call('session.items', { session_id: pid })
    assert.equal(items.items.filter((it) => it.role === 'user' && it.text === followUpText && !it.client_msg_id).length, 1)
    assert.equal(items.items.some((it) => it.kind === 'notice' && it.text === '已中断'), false)
    assert.equal(items.items.some((it) => it.kind === 'notice' && it.text.includes('Command blocked by Persona policy')), false)
  })

  await t.test('an owner note and gate_rule denial share one tagged follow-up', async (t) => {
    const { n, record, start, replied } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const note = 'Use the saved report instead.'
    const reason = 'Reading process environment variables is blocked.'
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: 'cat report.txt' } },
      options: fullOptions,
      nextAsk: {
        toolCall: { name: 'run_command', rawInput: { CommandLine: 'printenv' } },
        options: fullOptions,
      },
      endOnAnswer: true,
      endStopReason: 'cancelled',
      followUps: [{ reply: 'I will use the saved report.' }],
    }
    let calls = 0
    n.resolve = () => (++calls === 1 ? { allow: false, message: note } : { allow: false, message: reason, reason: 'gate_rule' })
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('mixed refusal follow-up settled', () => replied(pid, 'I will use the saved report.'), SLOW)
    assert.deepEqual(permissionAnswers(record).map(a => a.result), [{ outcome: { outcome: 'selected', optionId: 'reject' } }, cancelled])
    const prompts = received(record).filter(m => m.method === 'session/prompt')
    assert.equal(prompts.length, 2)
    const text = prompts[1].params.prompt[0].text
    assert.ok(text.startsWith(autoContinue + `（没有执行）${note}\n\nPersona command policy blocked the command`))
    assert.ok(text.includes(reason))
  })

  for (const [name, answer, prefix] of [
    ['owner plan feedback stays bare', { approve: false, feedback: 'Revise the second step.' }, ''],
    ['supervisor plan feedback carries provenance', { approve: false, feedback: 'Revise the second step.', answered_by: 'assistant' }, autoContinue],
    ['manager read-only denial carries provenance', { approve: false, feedback: 'Stay in read-only mode.', reason: 'readonly_plan_exit' }, autoContinue],
  ]) {
    await t.test(name, async (t) => {
      const { n, record, start, replied } = await agyRuntime(t)
      n.resolve = () => answer
      const askSpec = {
        toolCall: { name: 'exit_plan_mode', rawInput: { plan: '# Plan\nInspect the report.' } },
        options: fullOptions,
        endOnAnswer: true,
        followUps: [{ reply: 'I will revise the plan.' }],
      }
      const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { permission_mode: 'plan' })
      await until('plan feedback follow-up settled', () => replied(pid, 'I will revise the plan.'), SLOW)
      assert.equal(n.asked[0].kind, 'plan')
      const prompts = received(record).filter(m => m.method === 'session/prompt')
      assert.equal(prompts.length, 2)
      assert.deepEqual(prompts[1].params.prompt, [{ type: 'text', text: prefix + '（没有执行）' + answer.feedback }])
    })
  }

  await t.test('Assistant gate_rule denial caps automatic follow-ups at one per user turn chain and shows a system notice when blocked again with no reply', async (t) => {
    const { n, record, start, status, replied } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const blockedCall = { name: 'run_command', rawInput: { CommandLine: 'env -u LARKSUITE_CLI_PROFILE lark-cli auth status' } }
    const askSpec = {
      toolCall: blockedCall,
      options: fullOptions,
      endOnAnswer: true,
      endStopReason: 'cancelled',
      followUps: [{
        ask: {
          toolCallId: 'call-retry',
          toolCall: blockedCall,
          options: fullOptions,
          endOnAnswer: true,
          endStopReason: 'cancelled',
        },
      }],
    }
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    let calls = 0
    n.resolve = () => (++calls === 1
      ? { allow: false, message: 'Profile override is blocked.', reason: 'gate_rule' }
      : { allow: false, message: 'Repeated profile override is blocked.', reason: 'gate_rule' })

    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('both gate_rule denials cancelled', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record).map((a) => a.result), [cancelled, cancelled])
    await until('follow-up turn ended and session settled idle', () => received(record).filter((m) => m.ended === SESSION).length === 2 && status(pid) !== 'working', SLOW)
    await delay(100)
    assert.equal(prompts().length, 2, 'must not loop beyond one automatic policy follow-up per user turn chain')
    const row = n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    assert.equal(row?.turn_error, undefined)
    const items = await n.peer.call('session.items', { session_id: pid })
    assert.equal(items.items.some((it) => it.kind === 'notice' && it.text === '已中断'), false)
    const policyNotice = items.items.find((it) => it.role === 'system' && it.kind === 'notice' && it.text.includes('Repeated profile override is blocked.'))
    assert.ok(policyNotice, 'second gate_rule block without a reply must surface a visible system notice')
    assert.equal(policyNotice.text, 'Command blocked by Persona policy: Repeated profile override is blocked.')

    // A new user message starts a fresh user turn chain with its own single policy follow-up budget.
    const nextSpec = {
      toolCall: blockedCall,
      options: fullOptions,
      endOnAnswer: true,
      followUps: [{ reply: 'Recovered on the next user turn.' }],
    }
    n.resolve = () => ({ allow: false, message: 'Blocked on next turn.', reason: 'gate_rule' })
    await n.peer.call('session.send', { session_id: pid, text: `ask-full ${JSON.stringify(nextSpec)}`, assistant: true })
    await until('next user turn policy follow-up recovered', () => prompts().length === 4 && replied(pid, 'Recovered on the next user turn.'), SLOW)
    assert.ok(prompts()[3].params.prompt[0].text.includes('Blocked on next turn.'))
    assert.equal(n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)?.last_text, 'Recovered on the next user turn.')
  })

  await t.test('Assistant gate_rule second block omits the fallback notice when the follow-up still produces a reply', async (t) => {
    const { n, record, start, replied } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const blockedCall = { name: 'run_command', rawInput: { CommandLine: 'cat /proc/self/environ' } }
    const askSpec = {
      toolCall: blockedCall,
      options: fullOptions,
      endOnAnswer: true,
      followUps: [{
        ask: {
          toolCallId: 'call-retry-replied',
          toolCall: blockedCall,
          options: fullOptions,
          endOnAnswer: true,
          replyAfterAnswer: 'That command is blocked, so I skipped it.',
        },
      }],
    }
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    n.resolve = () => ({ allow: false, message: 'Environment read blocked.', reason: 'gate_rule' })

    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('follow-up replied after second block', () => received(record).filter((m) => m.ended === SESSION).length === 2 && replied(pid, 'That command is blocked, so I skipped it.'), SLOW)
    assert.equal(prompts().length, 2)
    assert.equal(n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)?.last_text, 'That command is blocked, so I skipped it.')
    const items = await n.peer.call('session.items', { session_id: pid })
    assert.equal(items.items.some((it) => it.kind === 'notice' && it.text.includes('Command blocked by Persona policy')), false)
  })

  await t.test('explicit interrupt during an Assistant gate_rule turn suppresses the policy follow-up', async (t) => {
    const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: 'cat /proc/1/environ' } },
      options: fullOptions,
      endOnAnswer: false,
    }
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    n.resolve = () => ({ allow: false, message: 'Blocked while interrupted.', reason: 'gate_rule' })

    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('gate_rule cancelled permission', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, cancelled)
    await n.peer.call('session.interrupt', { session_id: pid })
    await until('interrupted gate_rule turn settled', () => status(pid) !== 'working', SLOW)
    assert.equal(prompts().length, 1, 'explicit interrupt must drop the pending policy follow-up')
  })

  await t.test('gate_rule recovery stays limited to the Assistant command gate and leaves non-Assistant and non-Bash denials unchanged', async (t) => {
    const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    n.resolve = () => ({ allow: false, message: 'Should not trigger policy follow-up.', reason: 'gate_rule' })

    // 1. Non-Assistant Bash denial keeps reject_once and no follow-up.
    const bashSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: 'cat /proc/1/environ' } },
      options: fullOptions,
      endOnAnswer: true,
    }
    const agentPid = await start(`ask-full ${JSON.stringify(bashSpec)}`)
    await until('non-assistant gate_rule answered reject_once', () => permissionAnswers(record).length === 1, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await until('non-assistant turn settled', () => received(record).filter((m) => m.ended === SESSION).length === 1 && status(agentPid) !== 'working', SLOW)
    assert.equal(prompts().length, 1)

    // 2. Assistant non-Bash tool denial keeps reject_once and no follow-up.
    const writeSpec = {
      toolCall: { name: 'write_file', rawInput: { Path: '/tmp/blocked.txt', Content: 'no' } },
      options: fullOptions,
      endOnAnswer: true,
    }
    await n.peer.call('session.send', { session_id: agentPid, text: `ask-full ${JSON.stringify(writeSpec)}`, assistant: true })
    await until('assistant non-bash gate_rule answered reject_once', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record)[1].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    await until('assistant non-bash turn settled', () => received(record).filter((m) => m.ended === SESSION).length === 2 && status(agentPid) !== 'working', SLOW)
    assert.equal(prompts().length, 2)
  })

  await t.test('explicit interrupt withdraws pending and sibling asks without executing either', async (t) => {
    const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      asks: [
        { toolCallId: 'call-1', toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"first"}'` } } },
        { toolCallId: 'call-2', toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"second"}'` } } },
      ],
      options: fullOptions,
    }
    const first = Promise.withResolvers()
    const second = Promise.withResolvers()
    let seen = 0
    n.resolve = () => (++seen === 1 ? first.promise : second.promise)
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('both sibling cards waiting on hub', () => n.asked.length === 2, SLOW)
    first.resolve({ dismiss: true, pending: true, approval_id: n.asked[0].id, message: 'Waiting on card 1.' })
    await until('pending sibling reattaches', () => n.asked.length === 3, SLOW)
    assert.equal(permissionAnswers(record).length, 0); await n.peer.call('session.interrupt', { session_id: pid })
    await until('both permission asks answered cancelled', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record).map((a) => a.result), [cancelled, cancelled])
    await until('sibling card withdrawn via interaction.cancel', () => n.all('interaction.cancel').some((ev) => ev.id === n.asked[1].id), SLOW)
    await until('turn ended cleanly', () => received(record).some((m) => m.ended === SESSION), SLOW)
    await until('session settled', () => status(pid) !== 'working', SLOW)
    assert.equal(n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)?.turn_error, undefined)
  })

  await t.test('racing non-Bash ask in bypassPermissions is cancelled instead of auto-executing on pendingDetach', async (t) => {
    const { n, record, start, status } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"wait"}'` } },
      options: fullOptions,
      askOnCancel: {
        toolCallId: 'call-race-write',
        toolCall: { name: 'write_file', rawInput: { Path: '/tmp/race.txt', Content: 'must not run' } },
        options: fullOptions,
      },
    }
    n.resolve = (ix) => ({ dismiss: true, pending: true, approval_id: ix.id, message: 'Still waiting.' })
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('pending card reattaches', () => n.asked.length === 2, SLOW)
    await n.peer.call('session.interrupt', { session_id: pid })
    await until('both pending ask and racing write_file answered', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record).map((a) => a.result), [cancelled, cancelled])
    assert.equal(n.asked.length, 2, 'racing write_file must neither auto-execute nor raise a card')
    await until('turn ended cleanly', () => received(record).some((m) => m.ended === SESSION), SLOW)
    await until('session settled', () => status(pid) !== 'working', SLOW)
  })

  await t.test('earlier deny-with-note followed by detached pending drops stale refusal ahead of queued clarification', async (t) => {
    const { n, record, start } = await agyRuntime(t, { node: { features: ['prefer_running', 'assistant_command_gate'] } })
    const askSpec = {
      toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"first"}'` } },
      options: fullOptions,
      nextAsk: {
        toolCallId: 'call-2',
        toolCall: { name: 'run_command', rawInput: { CommandLine: `ol POST /conversations/c1/messages '{"text":"second"}'` } },
        options: fullOptions,
      },
    }
    const secondGate = Promise.withResolvers()
    let calls = 0
    n.resolve = () => {
      calls += 1
      if (calls === 1) return { allow: false, message: 'stale earlier note' }
      return secondGate.promise
    }
    const pid = await start(`ask-full ${JSON.stringify(askSpec)}`, { assistant: true, permission_mode: 'bypassPermissions' })
    await until('second card waiting on hub after first deny-with-note', () => n.asked.length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record)[0].result, { outcome: { outcome: 'selected', optionId: 'reject' } })
    const queued = await n.peer.call('session.send', { session_id: pid, text: 'reply', assistant: true })
    assert.deepEqual(queued, { ok: true, queued: true })
    secondGate.resolve({ dismiss: true, pending: true, approval_id: n.asked[1].id, message: 'Clarifying card 2.' })
    await until('pending second card reattaches', () => n.asked.length === 3, SLOW)
    await n.peer.call('session.queue.send_now', { session_id: pid })
    await until('second card answered cancelled', () => permissionAnswers(record).length === 2, SLOW)
    assert.deepEqual(permissionAnswers(record)[1].result, cancelled)
    const prompts = () => received(record).filter((m) => m.method === 'session/prompt')
    await until('clarification prompt runs immediately next without stale refusal', () => prompts().length === 2, SLOW)
    assert.deepEqual(prompts()[1].params.prompt, [{ type: 'text', text: 'reply' }])
    const row = () => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
    await until('clarification finished cleanly', () => row()?.last_text === 'Finished.', SLOW)
    assert.equal(prompts().length, 2, 'stale refusal note must never fire after pendingDetach')
  })
})

test('interrupt refuses with turn_over_background when only background work remains, and still cancels an active turn', async (t) => {
  let agyDir = ''
  const { n, record, start, status, refresh } = await agyRuntime(t, { beforeStart: (dir) => { agyDir = dir } })
  const pid = await start('reply')
  await n.peer.call('session.watch', { session_id: pid })
  await until('initial reply finished', () => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)?.last_text === 'Finished.', SLOW)

  const logsDir = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  const startedAt = new Date().toISOString()
  writeFileSync(join(logsDir, 'transcript.jsonl'), [
    JSON.stringify({ step_index: 0, type: 'USER_INPUT', created_at: startedAt, content: 'reply' }),
    JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', created_at: startedAt, tool_calls: [{ name: 'run_command', args: { CommandLine: '"sleep 60"' } }] }),
    JSON.stringify({ step_index: 2, type: 'GENERIC', status: 'RUNNING', created_at: startedAt,
      content: `Created At: ${startedAt}\nTool is running as a background task with task id: ${SESSION}/task-1\nTask Description: Watch build` }),
  ].join('\n') + '\n')
  await refresh(pid)

  await until('background task appears on runtime session row', () =>
    n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)?.background?.length === 1, SLOW)

  await assert.rejects(
    n.peer.call('session.interrupt', { session_id: pid }),
    (err) => err?.code === 'turn_over_background' && err?.data?.delivered === 'none',
  )

  // Starting a real foreground turn again allows interrupt to cancel normally.
  await n.peer.call('session.send', { session_id: pid, text: 'hold' })
  await until('foreground prompt is active', () => received(record).filter((m) => m.method === 'session/prompt').length === 2, SLOW)
  const res = await n.peer.call('session.interrupt', { session_id: pid })
  assert.equal(res?.settled, true)
  // The row still reports the cancelled Persona turn as working until its turn-end push lands.
  // Wait for that stale row to leave working first, so the later working wait can only be satisfied
  // by a list that read the native RUNNING summary below.
  await until('the cancelled turn has left the row', () => status(pid) !== undefined && status(pid) !== 'working', SLOW)

  // A native foreground turn (outside Persona's activeTurns/queuedTurns/autonomousTurns) with
  // background work still running is cancelled rather than refused as turn_over_background.
  nativeSummary(agyDir, 'CASCADE_RUN_STATUS_RUNNING', 2)
  await n.peer.call('session.rename', { session_id: pid, title: 'Renamed' })
  // A push can still come from a list that started before the summary write; wait for the working row itself.
  await until('native summary reports a working foreground turn', () => status(pid) === 'working', SLOW)
  const cancelCountBeforeNativeInterrupt = received(record).filter((m) => m.method === 'session/cancel').length
  const nativeInterrupt = await n.peer.call('session.interrupt', { session_id: pid })
  assert.equal(nativeInterrupt?.settled, true)
  await until('the native foreground turn receives a session/cancel', () =>
    received(record).filter((m) => m.method === 'session/cancel').length > cancelCountBeforeNativeInterrupt, SLOW)
})

test('interrupt does not mistake an unloaded external transcript for live background work', async (t) => {
  const { n, record } = await agyRuntime(t, {
    beforeStart(agyDir) {
      nativeSummary(agyDir, 'CASCADE_RUN_STATUS_IDLE', 3)
      const logsDir = join(agyDir, 'brain', SESSION, '.system_generated', 'logs')
      mkdirSync(logsDir, { recursive: true })
      writeFileSync(join(logsDir, 'transcript.jsonl'), [
        { step_index: 0, type: 'USER_INPUT', content: 'Start the monitor' },
        { step_index: 1, type: 'GENERIC', status: 'RUNNING',
          content: `Tool is running as a background task with task id: ${SESSION}/task-1\nTask Description: Watch build` },
        { step_index: 2, type: 'PLANNER_RESPONSE', status: 'DONE', content: 'The monitor is running.' },
      ].map((step) => JSON.stringify(step)).join('\n') + '\n')
    },
  })
  const session_id = toPersonaId(SESSION)
  const row = await until('external transcript appears in inventory', () =>
    n.last('runtime.sessions')?.sessions.find((row) => row.session_id === session_id), SLOW)
  assert.equal(row.agy_native, true)
  assert.equal(row.agy_acp_active, false)
  assert.equal(row.agy_pane_background?.length, 1)
  assert.equal(row.background, undefined)

  await n.peer.call('session.interrupt', { session_id })
  assert.ok(!received(record).some((event) => event.started || event.method === 'session/cancel'))
})
