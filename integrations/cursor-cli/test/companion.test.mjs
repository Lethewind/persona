import assert from 'node:assert/strict'
import { chmod, appendFile, mkdir, mkdtemp, rm, utimes, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createCursorRuntime } from '../companion.mjs'

const id = '11111111-1111-4111-8111-111111111111'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } }) + '\n'

test('publishes read-only history and delivers new turns through the runtime socket', { timeout: 10000 }, async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-runtime-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const chat = join(root, 'chats', 'workspace', id)
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  await writeFile(transcript, line('user', 'hello from the CLI'))

  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25 })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  assert.equal(node.hello.runtime, 'cursor-cli')
  assert.equal(node.hello.caps.start, false)
  assert.equal(node.hello.caps.send, false)

  const [row] = await until('session inventory', () => node.last('runtime.sessions')?.sessions)
  assert.equal(row.agent, 'cursor')
  assert.equal(row.title, 'hello from the CLI')
  const request = { session_id: row.session_id }
  const history = await node.peer.call('session.items', request)
  assert.equal(history.to_seq, 1)
  assert.deepEqual(history.items.map(item => item.text), ['hello from the CLI'])

  await node.peer.call('session.watch', { ...request, since_seq: 1, history: history.history })
  await appendFile(transcript, line('assistant', 'hello from Cursor'))
  const batch = await until('new reply', () => node.last('session.items'))
  assert.equal(batch.session_id, row.session_id)
  assert.equal(batch.from_seq, 1)
  assert.equal(batch.to_seq, 2)
  assert.equal(batch.history, history.history)
  assert.deepEqual(batch.items.map(item => item.text), ['hello from Cursor'])
})

test('sessions.history lists the full uncapped catalog with window and cursor paging', { timeout: 15000 }, async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-history-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const ids = [
    '33333333-3333-4333-8333-333333333333',
    '44444444-4444-4444-8444-444444444444',
    '55555555-5555-4555-8555-555555555555',
  ]
  // One session is older than the 7-day live window; history must still return it.
  const times = [
    new Date('2026-01-10T10:00:00.000Z'),
    new Date('2026-02-10T10:00:00.000Z'),
    new Date('2026-03-10T10:00:00.000Z'),
  ]
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })
  for (let i = 0; i < ids.length; i++) {
    const id = ids[i]
    const chat = join(root, 'chats', 'workspace', id)
    await mkdir(chat, { recursive: true })
    await writeFile(join(chat, 'store.db'), '')
    await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: times[i].getTime() }))
    const file = join(transcripts, id + '.jsonl')
    await writeFile(file, JSON.stringify({ role: 'user', message: { content: [{ type: 'text', text: `synthetic prompt ${i + 1}` }] } }) + '\n')
    await utimes(file, times[i], times[i])
  }

  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25 })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  assert.equal(node.hello.caps.history, true)

  const wide = { since: '2025-01-01T00:00:00.000Z', until: '2027-01-01T00:00:00.000Z' }
  const page1 = await node.peer.call('sessions.history', { ...wide, limit: 2 })
  assert.equal(page1.complete, true)
  assert.equal(page1.rows.length, 2)
  assert.equal(page1.rows[0].session_id, `cursor-cli-${ids[2]}`) // newest first: March
  assert.equal(page1.rows[1].session_id, `cursor-cli-${ids[1]}`) // February
  assert.ok(typeof page1.next_cursor === 'string' && page1.next_cursor.length > 0)

  const page2 = await node.peer.call('sessions.history', { ...wide, limit: 2, cursor: page1.next_cursor })
  assert.equal(page2.rows.length, 1)
  assert.equal(page2.rows[0].session_id, `cursor-cli-${ids[0]}`) // January, past the live 7-day window
  assert.equal(page2.next_cursor, '')

  const seen = [...page1.rows, ...page2.rows].map(row => row.session_id).sort()
  assert.deepEqual(seen, ids.map(id => `cursor-cli-${id}`).sort())

  const february = await node.peer.call('sessions.history', {
    since: '2026-02-01T00:00:00.000Z', until: '2026-03-01T00:00:00.000Z', limit: 50,
  })
  assert.deepEqual(february.rows.map(row => row.session_id), [`cursor-cli-${ids[1]}`])

  const january = await node.peer.call('sessions.history', {
    since: '2026-01-01T00:00:00.000Z', until: '2026-01-31T00:00:00.000Z', limit: 50,
  })
  assert.deepEqual(january.rows.map(row => row.session_id), [`cursor-cli-${ids[0]}`])
})

test('sessions.history degrades to complete:false when the catalog scan is denied', { timeout: 10000 }, async t => {
  if (typeof process.getuid === 'function' && process.getuid() === 0) {
    t.skip('directory permission denial is not enforceable when running as root')
    return
  }
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-histfail-'))
  const chats = join(root, 'chats')
  await mkdir(chats, { recursive: true })
  await chmod(chats, 0o000)
  t.after(async () => {
    await chmod(chats, 0o755).catch(() => {})
    await rm(root, { recursive: true, force: true })
  })

  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25 })
  t.after(() => runtime.stop())
  await runtime.start() // the initial inventory failure is logged, not fatal
  await node.ready

  const result = await node.peer.call('sessions.history', {
    since: '2025-01-01T00:00:00.000Z', until: '2027-01-01T00:00:00.000Z', limit: 50,
  })
  assert.equal(result.complete, false)
  assert.deepEqual(result.rows, [])
})

test('poll keeps delivering watched appends and core readiness updates when store.refresh fails', { timeout: 10000 }, async t => {
  if (typeof process.getuid === 'function' && process.getuid() === 0) {
    t.skip('directory permission denial is not enforceable when running as root')
    return
  }
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-pollfail-'))
  const chats = join(root, 'chats')
  const chat = join(chats, 'workspace', id)
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  await writeFile(transcript, line('user', 'initial prompt'))
  t.after(async () => {
    await chmod(chats, 0o755).catch(() => {})
    await rm(root, { recursive: true, force: true })
  })

  let coreReady = false
  const terminal = {
    async available() {
      return coreReady ? new Map([['cursor-cli-' + id, 'native']]) : new Map()
    },
  }
  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25, terminal, log: () => {} })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const row = () => node.last('runtime.sessions')?.sessions?.[0]
  await until('initial read-only row', () => row()?.read_only_reason === 'cursor_core_not_ready')
  const sessionId = row().session_id
  const initial = await node.peer.call('session.items', { session_id: sessionId })
  await node.peer.call('session.watch', { session_id: sessionId, since_seq: initial.to_seq, history: initial.history })

  // Break inventory scanning while keeping the transcript file readable and flipping Herdr Core readiness.
  await chmod(chats, 0o000)
  coreReady = true
  await appendFile(transcript, line('assistant', 'reply during degraded inventory'))

  await until('core readiness update published despite refresh error', () => row()?.status === 'idle' && !row().read_only_reason, 3000)
  const batch = await until('watched append delivered despite refresh error', () => node.last('session.items'), 3000)
  assert.equal(batch.session_id, sessionId)
  assert.equal(batch.from_seq, 1)
  assert.equal(batch.to_seq, 2)
  assert.deepEqual(batch.items.map(item => item.text), ['reply during degraded inventory'])
})

test('poll emits a replacement sync when watch initial read fails and a later poll recovers', { timeout: 10000 }, async t => {
  if (typeof process.getuid === 'function' && process.getuid() === 0) {
    t.skip('file permission denial is not enforceable when running as root')
    return
  }
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-watchrecover-'))
  const chat = join(root, 'chats', 'workspace', id)
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  await writeFile(transcript, line('user', 'first turn'))
  t.after(async () => {
    await chmod(transcript, 0o644).catch(() => {})
    await rm(root, { recursive: true, force: true })
  })

  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25 })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const [row] = await until('session inventory', () => node.last('runtime.sessions')?.sessions)
  const initial = await node.peer.call('session.items', { session_id: row.session_id })

  // Make the transcript transiently unreadable before session.watch so watch.initial resolves to null.
  await chmod(transcript, 0o000)
  await node.peer.call('session.watch', { session_id: row.session_id, since_seq: initial.to_seq, history: initial.history })

  // Restore read permissions and append a new message: the recovering poll must notify the watcher.
  await chmod(transcript, 0o644)
  await appendFile(transcript, line('assistant', 'recovered reply'))

  const batch = await until('recovery replacement notification', () => node.last('session.items'), 3000)
  assert.equal(batch.session_id, row.session_id)
  assert.equal(batch.to_seq, 2)
  assert.equal(batch.from_seq, undefined)
  assert.equal(batch.history, initial.history)
})

test('poll keeps a watched session subscribed across transient transcript replacement', { timeout: 10000 }, async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-watchreplace-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const chat = join(root, 'chats', 'workspace', id)
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  await writeFile(transcript, line('user', 'before replace'))

  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25 })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready

  const [row] = await until('session inventory', () => node.last('runtime.sessions')?.sessions)
  const initial = await node.peer.call('session.items', { session_id: row.session_id })
  await node.peer.call('session.watch', { session_id: row.session_id, since_seq: initial.to_seq, history: initial.history })

  // Remove the transcript briefly to simulate an unlink-before-recreate rewrite or path move.
  await rm(transcript)
  await until('transient disappearance observed by poll', () => node.last('runtime.sessions')?.sessions?.length === 0, 2000)

  // Recreate the transcript with a new turn: the existing watch must resume delivering updates.
  await writeFile(transcript, line('user', 'before replace') + line('assistant', 'after replace'))

  const batch = await until('post-replacement watch update', () => node.last('session.items'), 1500)
  assert.equal(batch.session_id, row.session_id)
  assert.equal(batch.to_seq, 2)
})
