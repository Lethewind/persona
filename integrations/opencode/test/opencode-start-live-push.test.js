import { test } from 'node:test'
import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeHost } from '../lib/opencode.js'

const T0 = Date.now() - 60_000

function fakeDb() {
  const db = new DatabaseSync(':memory:')
  db.exec(`create table session_v2 (id text primary key, parent_id text, directory text not null, title text, model text,
    revert text, time_created integer not null, time_updated integer not null, time_idle integer, time_busy integer, time_archived integer);
    create table session_message (id text primary key, session_id text not null, type text not null, seq integer not null,
    time_created integer not null, time_updated integer not null, data text not null);`)
  const api = {
    session(id, o = {}) {
      db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
        .run(id, o.parent ?? null, o.directory ?? '/w/app', o.title ?? null, o.model ?? null, o.revert ?? null, o.created ?? T0, o.updated ?? Date.now(), o.archived ?? null)
    },
    message(session, seq, type, data, updated = Date.now()) {
      const id = `msg_${session}_${seq}`
      db.prepare('insert or replace into session_message (id, session_id, type, seq, time_created, time_updated, data) values (?,?,?,?,?,?,?)')
        .run(id, session, type, seq, T0 + seq, updated, JSON.stringify({ time: { created: T0 + seq, ...(data.time ?? {}) }, ...data }))
    },
    user: (s, seq, text) => api.message(s, seq, 'user', { text }),
    assistant: (s, seq, text) => api.message(s, seq, 'assistant', {
      content: [{ type: 'text', text }],
      finish: 'stop',
      time: { completed: T0 + seq + 1 },
      model: { id: 'model-x', providerID: 'prov' },
    }),
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
  return api
}

function fakeCtx(d, directory = '/w/app') {
  const queue = []
  let wake
  const ctx = {
    location: { directory },
    session: {
      create: async () => {
        d.session('ses_fresh_start', { directory })
        return { id: 'ses_fresh_start', title: '' }
      },
      prompt: async () => ({}),
      interrupt: async () => ({}),
      update: async () => ({}),
    },
    permission: { reply: async () => ({}) },
    model: { list: async () => [{ id: 'model-x', providerID: 'prov', limit: { context: 200000 } }] },
    event: {
      async *subscribe({ signal }) {
        while (!signal?.aborted) {
          if (queue.length) { yield queue.shift(); continue }
          await new Promise((r) => { wake = r; signal?.addEventListener('abort', r, { once: true }) })
        }
      },
    },
    emit(type, data, id = `evt_${Math.random()}`) { queue.push({ id, type, data }); wake?.() },
  }
  return ctx
}

test('session.start initializes lastSeq so first-turn items are pushed to watchers instead of swallowed as baseline', async (t) => {
  const n = await startFakeNode(t)
  const d = fakeDb()
  const host = createOpencodeHost(
    { openDb: d.openDb, pid: 4310 },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5 },
  )
  t.after(() => host.stop())

  const ctx = fakeCtx(d)
  host.register(ctx)
  await n.ready

  const { session } = await n.peer.call('session.start', { cwd: '/w/app' })
  assert.equal(session.session_id, 'ses_fresh_start')
  assert.equal(session.rev, 0)

  // Client opens and watches the newly started session at seq 0.
  await n.peer.call('session.watch', { session_id: 'ses_fresh_start', since_seq: 0 })

  // Turn 1 persists both user prompt (seq 1) and assistant reply (seq 2) before the first commit runs.
  d.user('ses_fresh_start', 1, 'hello from start')
  d.assistant('ses_fresh_start', 2, 'reply from turn one')
  ctx.emit('session.execution.succeeded', { sessionID: 'ses_fresh_start' })

  await host.commit('ses_fresh_start')
  await until('first-turn items pushed', () => n.all('session.items').length > 0, 500)

  const pushedItems = n.all('session.items').flatMap((batch) => batch.items)
  assert.deepEqual(
    pushedItems.map((i) => ({ seq: i.seq, role: i.role, text: i.text })),
    [
      { seq: 1, role: 'user', text: 'hello from start' },
      { seq: 2, role: 'assistant', text: 'reply from turn one' },
    ],
  )
})
