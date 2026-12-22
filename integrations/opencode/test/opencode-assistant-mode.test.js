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
  return {
    session(id, o = {}) {
      db.prepare('insert into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
        .run(id, o.parent ?? null, o.directory ?? '/home/u/.persona/assistant', o.title ?? null, o.model ?? null, o.revert ?? null, o.created ?? T0, o.updated ?? Date.now(), o.archived ?? null)
    },
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
}

function fakeCtx(directory = '/home/u/.persona/assistant') {
  const queue = []
  let wake
  const ctx = {
    location: { directory },
    calls: [],
    session: {},
    permission: {},
    mcp: { add: async () => ({}) },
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
  for (const [ns, names] of [['session', ['prompt', 'interrupt', 'update', 'switchAgent']], ['permission', ['reply']]]) {
    for (const name of names) ctx[ns][name] = async (args) => { ctx.calls.push([`${ns}.${name}`, args]); return {} }
  }
  return ctx
}

test('assistant session.send leaving plan mode switches OpenCode agent back to build', async (t) => {
  const n = await startFakeNode(t, { tools: [] })
  const d = fakeDb()
  const cwd = '/home/u/.persona/assistant'
  d.session('ses_plan_leave', { directory: cwd })
  const host = createOpencodeHost(
    { openDb: d.openDb, pid: 4301 },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'local' },
  )
  t.after(() => host.stop())

  const ctx = fakeCtx(cwd)
  host.register(ctx)
  await n.ready

  host.assistants.set('ses_plan_leave', { cwd, mode: 'plan', memoryDir: `${cwd}/memory`, activeAt: Date.now() })

  await n.peer.call('session.send', {
    session_id: 'ses_plan_leave',
    text: 'proceed with edits',
    assistant: true,
    mode: 'default',
  })

  assert.deepEqual(
    ctx.calls.filter((c) => c[0] === 'session.switchAgent'),
    [['session.switchAgent', { sessionID: 'ses_plan_leave', agent: 'build' }]],
    'leaving plan mode via session.send must switch OpenCode agent back to build',
  )
  assert.equal(host.assistants.get('ses_plan_leave')?.mode, 'default')
})

test('assistant session.send does not mutate cached mode when validation or switchAgent fails', async (t) => {
  const n = await startFakeNode(t, { tools: [] })
  const d = fakeDb()
  const cwd = '/home/u/.persona/assistant'
  const memDir = `${cwd}/memory`
  d.session('ses_fail_to_plan', { directory: cwd })
  d.session('ses_fail_leave_plan', { directory: cwd })
  const host = createOpencodeHost(
    { openDb: d.openDb, pid: 4302 },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'local' },
  )
  t.after(() => host.stop())

  const ctx = fakeCtx(cwd)
  ctx.session.switchAgent = async (args) => {
    ctx.calls.push(['session.switchAgent', args])
    throw new Error('switchAgent unavailable')
  }
  host.register(ctx)
  await n.ready

  host.assistants.set('ses_fail_to_plan', { cwd, mode: 'default', memoryDir: memDir, activeAt: Date.now() })
  host.assistants.set('ses_fail_leave_plan', { cwd, mode: 'plan', memoryDir: memDir, activeAt: Date.now() })

  // 1. Invalid mode must reject without overwriting assistant mode.
  await assert.rejects(
    n.peer.call('session.send', {
      session_id: 'ses_fail_to_plan',
      text: 'bad mode',
      assistant: true,
      mode: 'notAValidMode',
    }),
    (err) => err.code === 'bad_request',
  )
  assert.equal(host.assistants.get('ses_fail_to_plan')?.mode, 'default')

  // 2. Failed switchAgent into plan mode must keep mode as default so memory writes still auto-allow.
  await assert.rejects(
    n.peer.call('session.send', {
      session_id: 'ses_fail_to_plan',
      text: 'try plan',
      assistant: true,
      mode: 'plan',
    }),
    (err) => err.code === 'readonly_unsupported',
  )
  assert.equal(host.assistants.get('ses_fail_to_plan')?.mode, 'default')

  ctx.emit('permission.asked', {
    id: 'perm_mem_write',
    sessionID: 'ses_fail_to_plan',
    action: 'write',
    resources: [`${memDir}/note.md`],
  })
  await until('memory write auto-allowed', () => ctx.calls.some((c) => c[0] === 'permission.reply' && c[1].requestID === 'perm_mem_write'))
  assert.equal(ctx.calls.find((c) => c[0] === 'permission.reply' && c[1].requestID === 'perm_mem_write')[1].decision, 'once')

  // 3. Failed switchAgent out of plan mode must keep mode as plan so writes remain rejected.
  await assert.rejects(
    n.peer.call('session.send', {
      session_id: 'ses_fail_leave_plan',
      text: 'try bypass',
      assistant: true,
      mode: 'bypassPermissions',
    }),
    /switchAgent unavailable/,
  )
  assert.equal(host.assistants.get('ses_fail_leave_plan')?.mode, 'plan')

  ctx.emit('permission.asked', {
    id: 'perm_plan_write',
    sessionID: 'ses_fail_leave_plan',
    action: 'write',
    resources: [`${cwd}/outside.txt`],
  })
  await until('plan write rejected', () => ctx.calls.some((c) => c[0] === 'permission.reply' && c[1].requestID === 'perm_plan_write'))
  assert.equal(ctx.calls.find((c) => c[0] === 'permission.reply' && c[1].requestID === 'perm_plan_write')[1].decision, 'reject')
})
