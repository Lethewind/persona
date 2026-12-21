import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`

// session.send answers with the send's marks on its way to agy, in ms after the companion had it: the turn began, the
// worker was free, agy's process ran, the conversation was loaded, and ready when it answered, in that order (the
// sign-in check only when the turn had no worker yet). The node places them on its span of the send (#36136).
test('session.send answers with the marks of its way to agy', { timeout: 20_000 }, async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-send-timing-'))
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  const win = process.platform === 'win32'
  const binary = join(directory, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(directory, 'config/brain', RAW), { recursive: true })
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, directory, 'acp'] } : { agyBin: binary }),
    agyDir: join(directory, 'config'),
    home: directory,
    socketPath: node.path,
    exportPollMs: 40,
    watchPollMs: 40,
    log: () => {},
  })
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory })
  await until('session listed', () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION))
  const prompts = () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean)
    .map(JSON.parse).filter((r) => r.method === 'session/prompt').length

  const reply = await node.peer.call('session.send', { session_id: SESSION, text: 'first', client_msg_id: 'cmid-timing-1' })
  const { ok, timing, ...rest } = reply
  assert.equal(ok, true)
  assert.deepEqual(rest, {})
  const order = ['turn', 'credentials', 'worker', 'process', 'session', 'ready'].filter((key) => key in timing)
  assert.deepEqual(Object.keys(timing).sort(), [...order].sort(), `only the marks (${Object.keys(timing)})`)
  for (const key of ['turn', 'worker', 'process', 'session', 'ready']) assert.ok(key in timing, key)
  for (let i = 1; i < order.length; i++) {
    assert.ok(timing[order[i - 1]] <= timing[order[i]], `${order[i - 1]} ${timing[order[i - 1]]} after ${order[i]} ${timing[order[i]]}`)
  }
  assert.ok(Number.isInteger(timing.turn) && timing.turn >= 0)
  await until('prompt written', () => prompts() === 1, 15_000)
  // a send queued behind the running turn is answered at once, before its way to agy: no marks
  assert.deepEqual(await node.peer.call('session.send', { session_id: SESSION, text: 'second', client_msg_id: 'cmid-timing-2' }),
    { ok: true, queued: true })
  appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify({ end: true })}\n`)
})
