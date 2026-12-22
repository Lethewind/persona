import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { PaseoClient } from '../lib/paseo.js'

function fakeWs() {
  const ws = new EventEmitter()
  ws.sent = []
  ws.closedWith = []
  ws.local = false
  ws.sendResult = true
  ws.send = (text) => {
    ws.sent.push(text)
    return ws.sendResult
  }
  ws.close = (code, reason) => {
    ws.local = true
    ws.closedWith.push({ code, reason })
    ws.emit('close', code, reason)
  }
  return ws
}

function fakeHome(t) {
  const home = mkdtempSync(join(tmpdir(), 'ppaseo-client-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: '127.0.0.1:7001' }))
  return home
}

test('a stale dial settling after stop and restart is closed without disrupting the active connection', async (t) => {
  const home = fakeHome(t)
  const dials = []
  const client = new PaseoClient({
    home,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: () => new Promise((resolve) => dials.push(resolve)),
  })
  t.after(() => client.stop())

  let disconnects = 0
  client.on('disconnected', () => { disconnects++ })

  client.start()
  assert.equal(dials.length, 1)
  client.stop()
  client.start()
  assert.equal(dials.length, 2)

  const fresh = fakeWs()
  const stale = fakeWs()
  dials[1](fresh)
  await new Promise((r) => setImmediate(r))
  fresh.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's2' } },
  }))
  assert.equal(client.connected, true)

  const pending = client.request('ping_request', {}, { timeoutMs: 5000 })
  const reqId = JSON.parse(fresh.sent.at(-1)).message.requestId

  // Late dial from before stop/start settles now; it must be closed and ignored.
  dials[0](stale)
  await new Promise((r) => setImmediate(r))
  assert.equal(stale.closedWith.length, 1)
  assert.equal(client.connected, true)
  assert.equal(disconnects, 0)

  // The active connection's pending request still resolves normally.
  fresh.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'ping_response', payload: { requestId: reqId, ok: true } },
  }))
  assert.deepEqual(await pending, { requestId: reqId, ok: true })
})

test('request rejects immediately when ws.send returns false and guards duplicate requestIds', async (t) => {
  const home = fakeHome(t)
  const ws = fakeWs()
  const client = new PaseoClient({
    home,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => ws,
  })
  t.after(() => client.stop())

  const ready = new Promise((resolve) => client.once('connected', resolve))
  client.start()
  await new Promise((r) => setImmediate(r))
  ws.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's1' } },
  }))
  await ready

  // Duplicate in-flight requestId must reject without stranding the original request.
  const first = client.request('perm_request', {}, { requestId: 'dup-1', timeoutMs: 5000 })
  await assert.rejects(
    client.request('perm_request', {}, { requestId: 'dup-1', timeoutMs: 5000 }),
    (err) => err.code === 'duplicate_request_id',
  )
  ws.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'perm_response', payload: { requestId: 'dup-1', ok: true } },
  }))
  assert.deepEqual(await first, { requestId: 'dup-1', ok: true })

  // Failed ws.send() must reject immediately instead of waiting for timeoutMs.
  ws.sendResult = false
  await assert.rejects(
    client.request('fail_send_request', {}, { timeoutMs: 50 }),
    (err) => err.code === 'disconnected',
  )
  assert.equal(client.pending.size, 0)
})

test('connect recovers and reconnects when dialed websocket is already closed before listeners attach', async (t) => {
  const home = fakeHome(t)
  const dead = fakeWs()
  dead.closed = true
  dead.code = 1006
  dead.reason = ''
  dead.sendResult = false
  dead.close = () => {} // mirrors WsClient.close() no-op once closed

  const fresh = fakeWs()
  let attempt = 0
  const client = new PaseoClient({
    home,
    retryMin: 15,
    retryMax: 30,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => {
      attempt++
      if (attempt === 1) return dead
      setImmediate(() => {
        fresh.emit('message', JSON.stringify({
          type: 'session',
          message: { type: 'status', payload: { status: 'server_info', serverId: 's-recovered' } },
        }))
      })
      return fresh
    },
  })
  t.after(() => client.stop())

  const connected = new Promise((resolve) => client.once('connected', resolve))
  client.start()

  let timer
  const outcome = await Promise.race([
    connected.then((info) => ({ ok: true, info })),
    new Promise((resolve) => {
      timer = setTimeout(() => resolve({ ok: false }), 250)
      timer.unref?.()
    }),
  ])
  clearTimeout(timer)

  assert.equal(outcome.ok, true, 'PaseoClient should reconnect after dialing an already-closed WebSocket')
  assert.equal(attempt, 2)
  assert.equal(outcome.info.serverId, 's-recovered')
})

test('connect tears down and reconnects immediately when sending hello returns false', async (t) => {
  const home = fakeHome(t)
  const broken = fakeWs()
  broken.closed = false
  broken.sendResult = false
  let closeCalls = 0
  broken.close = () => { closeCalls++ } // simulate half-closed socket where close() does not emit synchronously

  const fresh = fakeWs()
  let attempt = 0
  const client = new PaseoClient({
    home,
    retryMin: 15,
    retryMax: 30,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => {
      attempt++
      if (attempt === 1) return broken
      setImmediate(() => {
        fresh.emit('message', JSON.stringify({
          type: 'session',
          message: { type: 'status', payload: { status: 'server_info', serverId: 's-after-hello-fail' } },
        }))
      })
      return fresh
    },
  })
  t.after(() => client.stop())

  const connected = new Promise((resolve) => client.once('connected', resolve))
  client.start()

  let timer
  const outcome = await Promise.race([
    connected.then((info) => ({ ok: true, info })),
    new Promise((resolve) => {
      timer = setTimeout(() => resolve({ ok: false }), 250)
      timer.unref?.()
    }),
  ])
  clearTimeout(timer)

  assert.equal(outcome.ok, true, 'PaseoClient should reconnect immediately when ws.send(hello) returns false')
  assert.equal(attempt, 2)
  assert.equal(closeCalls, 1)
  assert.equal(outcome.info.serverId, 's-after-hello-fail')
})

test('connect and stop clear stale lastError so subsequent reconnect failures are reported and logged', async (t) => {
  const home = fakeHome(t)
  const logs = []
  let attempt = 0
  let resolveDone
  const done = new Promise((resolve) => { resolveDone = resolve })
  const client = new PaseoClient({
    home,
    retryMin: 10,
    retryMax: 20,
    pingEvery: 60_000,
    silentFor: 120_000,
    log: (msg) => { logs.push(msg) },
    dial: async () => {
      attempt++
      const ws = fakeWs()
      if (attempt === 1) {
        setImmediate(() => {
          ws.emit('message', JSON.stringify({ type: 'hello.rejected', reason: 'invalid_token' }))
          ws.emit('close', 4401, 'invalid_token')
        })
      } else if (attempt === 2) {
        setImmediate(() => {
          ws.emit('close', 1006, '')
        })
      } else if (attempt === 3) {
        setImmediate(() => {
          ws.emit('close', 4003, 'password_changed')
          resolveDone()
        })
      }
      return ws
    },
  })
  t.after(() => client.stop())

  client.start()
  let timer
  await Promise.race([
    done,
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('timed out waiting for reconnect attempts')), 500)
      timer.unref?.()
    }),
  ]).finally(() => clearTimeout(timer))

  assert.equal(attempt, 3)
  assert.equal(client.lastError, 'Paseo refused the connection (4003 password_changed)')
  assert.deepEqual(logs, [
    'paseo: Paseo refused the connection (invalid_token); trying again',
    'paseo: the connection to Paseo dropped (1006); trying again',
    'paseo: Paseo refused the connection (4003 password_changed); trying again',
  ])

  client.stop()
  assert.equal(client.lastError, '')
})
