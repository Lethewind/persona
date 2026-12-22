import { test } from 'node:test'
import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { EventEmitter, once } from 'node:events'
import { mkdtempSync, rmSync } from 'node:fs'
import { createServer, connect } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Peer, RpcError } from '../lib/wire.js'

// The part of a socket Peer uses: 'data' strings in, what it writes recorded.
function fakeSocket() {
  const s = new EventEmitter()
  s.written = []
  s.destroyed = false
  s.setEncoding = () => {}
  s.write = (line) => { s.written.push(line); return true }
  s.destroy = () => { s.destroyed = true }
  return s
}

// Both ends of a real connection, over a Windows named pipe or a Unix socket.
async function socketPair(t) {
  const dir = process.platform === 'win32' ? null : mkdtempSync(join(tmpdir(), 'persona-wire-'))
  const endpoint = dir ? join(dir, 'wire.sock') : String.raw`\\.\pipe\persona-wire-${randomUUID()}`
  const server = createServer()
  await new Promise((resolve) => server.listen(endpoint, resolve))
  const accepted = once(server, 'connection')
  const client = connect(endpoint)
  const [[served]] = await Promise.all([accepted, once(client, 'connect')])
  t.after(() => {
    client.destroy()
    served.destroy()
    server.close()
    if (dir) rmSync(dir, { recursive: true, force: true })
  })
  return [served, client]
}

// How many characters String.prototype.indexOf looks at while searching for '\n' during fn().
function newlineScan(t, fn) {
  const indexOf = String.prototype.indexOf
  let scanned = 0
  String.prototype.indexOf = function (search, from) {
    const i = indexOf.call(this, search, from)
    if (search === '\n') scanned += (i < 0 ? this.length : i + 1) - Math.max(0, Math.trunc(from) || 0)
    return i
  }
  t.after(() => { String.prototype.indexOf = indexOf })
  try {
    fn()
  } finally {
    String.prototype.indexOf = indexOf
  }
  return scanned
}

const eventLine = (params) => JSON.stringify({ event: 'e', params })

test('a null JSON line is ignored and a following event is still dispatched', () => {
  const sock = fakeSocket()
  const events = []
  const peer = new Peer(sock, { onEvent: (event, params) => events.push([event, params]) })
  assert.doesNotThrow(() => {
    sock.emit('data', 'null\n' + JSON.stringify({ event: 'ready', params: { ok: true } }) + '\n')
  })
  assert.deepEqual(events, [['ready', { ok: true }]])
  assert.equal(peer.closed, false)
  assert.equal(sock.destroyed, false)
})

test('a 32 MiB line in 64 KiB chunks is dispatched once, looking at each character about once', (t) => {
  const sock = fakeSocket()
  const got = []
  new Peer(sock, { onEvent: (event, params) => got.push(params.data.length) })
  const size = 32 * 1024 * 1024
  const line = eventLine({ data: 'a'.repeat(size) }) + '\n'
  const scanned = newlineScan(t, () => {
    for (let i = 0; i < line.length; i += 64 * 1024) sock.emit('data', line.slice(i, i + 64 * 1024))
  })
  assert.deepEqual(got, [size])
  // Searching the whole partial line again on every chunk looks at about n²/2/65536 characters: 256 times the line.
  assert.ok(scanned <= 2 * line.length, `looked at ${scanned} characters for a line of ${line.length}`)
})

test('lines are cut wherever the chunks end, blank lines are skipped, and reading stops once the peer is closed', () => {
  const text = [1, 2, 3, 4, 5].map((n) => eventLine({ n })).join('\n\n  \n') + '\n'
  for (const size of [1, 3, 64, text.length]) {
    const sock = fakeSocket()
    const seen = []
    const peer = new Peer(sock, {
      onEvent: (event, params) => {
        seen.push(params.n)
        if (params.n === 4) peer.close(new Error('enough'))
      },
    })
    for (let i = 0; i < text.length; i += size) sock.emit('data', text.slice(i, i + size))
    assert.deepEqual(seen, [1, 2, 3, 4], `chunks of ${size}`)
    assert.equal(sock.destroyed, true)
  }
})

test('a line longer than maxLine closes the connection, however it is cut', async () => {
  const text = eventLine({ s: 'short' }) + '\n' + eventLine({ s: 'y'.repeat(100) })
  for (const size of [4, text.length]) {
    const sock = fakeSocket()
    const seen = []
    const peer = new Peer(sock, { maxLine: 64, onEvent: (event, params) => seen.push(params.s) })
    for (let i = 0; i < text.length; i += size) sock.emit('data', text.slice(i, i + size))
    assert.deepEqual(seen, ['short'], `chunks of ${size}`)
    assert.equal(peer.closed, true)
    assert.equal((await peer.done).message, 'line too long')
    assert.equal(sock.destroyed, true)
  }
})

test('a character whose bytes arrive in two socket reads is read whole', async (t) => {
  const [served, client] = await socketPair(t)
  let deliver
  const delivered = new Promise((resolve) => { deliver = resolve })
  new Peer(served, { onEvent: (event, params) => deliver(params.s) })
  const bytes = Buffer.from(eventLine({ s: 'a\u{1F600}b' }) + '\n')
  const cut = bytes.indexOf(0xf0) + 2 // inside the emoji's four bytes
  const firstRead = once(served, 'data')
  client.write(bytes.subarray(0, cut))
  const [first] = await firstRead
  assert.ok(!first.includes('\u{1F600}'), 'the first read ends before the emoji')
  client.write(bytes.subarray(cut))
  assert.equal(await delivered, 'a\u{1F600}b')
})

test('an answer that cannot be encoded reaches the caller as an error, and the connection keeps working', async (t) => {
  const unhandled = []
  const onUnhandled = (err) => unhandled.push(err)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => process.off('unhandledRejection', onUnhandled))
  const [served, client] = await socketPair(t)
  new Peer(served, {
    onRequest: async (method) => {
      if (method === 'size') return { n: 1n }
      if (method === 'fail') throw Object.assign(new Error('refused'), { code: 'nope', data: { n: 1n } })
      return { ok: true }
    },
  })
  const caller = new Peer(client, { prefix: 'n' })
  for (const method of ['size', 'fail']) {
    await assert.rejects(caller.call(method, {}, { timeoutMs: 5000 }), (err) => {
      assert.ok(err instanceof RpcError, `${method}: ${err}`)
      assert.equal(err.code, 'internal')
      assert.match(err.message, /^the answer could not be encoded: .*BigInt/)
      return true
    })
  }
  assert.deepEqual(await caller.call('ok', {}, { timeoutMs: 5000 }), { ok: true })
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(unhandled, [])
})

test('call() with params that cannot be encoded rejects at once and leaves nothing pending', async () => {
  const sock = fakeSocket()
  const peer = new Peer(sock)
  const cycle = {}
  cycle.self = cycle
  for (const params of [{ n: 1n }, cycle]) {
    await assert.rejects(peer.call('session.send', params), (err) => {
      assert.ok(err instanceof RpcError, String(err))
      assert.equal(err.code, 'internal')
      assert.match(err.message, /^session\.send: the params could not be encoded: /)
      return true
    })
  }
  assert.equal(peer.pending.size, 0)
  assert.deepEqual(sock.written, [])
  const answered = peer.call('session.send', { text: 'hi' })
  const { id } = JSON.parse(sock.written[0])
  sock.emit('data', JSON.stringify({ id, result: 'sent' }) + '\n')
  assert.equal(await answered, 'sent')
  assert.equal(peer.pending.size, 0)
})

test('a newline-terminated line longer than maxLine closes the peer without dispatching it', async () => {
  const short = eventLine({ s: 'short' }) + '\n'
  const huge = eventLine({ s: 'y'.repeat(100) }) + '\n'
  for (const chunks of [[short + huge], [short, huge.slice(0, 40), huge.slice(40)]]) {
    const sock = fakeSocket()
    const seen = []
    const peer = new Peer(sock, { maxLine: 64, onEvent: (_event, params) => seen.push(params.s) })
    for (const chunk of chunks) sock.emit('data', chunk)
    assert.deepEqual(seen, ['short'])
    assert.equal(peer.closed, true)
    assert.equal((await peer.done).message, 'line too long')
    assert.equal(sock.destroyed, true)
  }
})

test('call() rejects and clears pending state when socket.write throws synchronously', async () => {
  const sock = fakeSocket()
  sock.write = () => { throw new Error('broken pipe') }
  const peer = new Peer(sock)
  await assert.rejects(peer.call('session.send', { text: 'hi' }, { timeoutMs: 5000 }), (err) => {
    assert.ok(err instanceof RpcError)
    assert.equal(err.code, 'closed')
    assert.match(err.message, /broken pipe/)
    return true
  })
  assert.equal(peer.pending.size, 0)
})

test('rpc.cancel aborts an in-flight request signal on the callee when caller times out', async (t) => {
  const [served, client] = await socketPair(t)
  let abortedReason
  let sawAbort
  const aborted = new Promise((resolve) => { sawAbort = resolve })
  new Peer(served, {
    onRequest: async (_method, _params, signal) => {
      await new Promise((resolve, reject) => {
        signal.addEventListener('abort', () => {
          abortedReason = signal.reason
          sawAbort()
          reject(signal.reason)
        }, { once: true })
      })
    },
  })
  const caller = new Peer(client, { prefix: 'n', cancels: ['session.start'] })
  await assert.rejects(caller.call('session.start', { cwd: '/tmp' }, { timeoutMs: 40 }), (err) => {
    assert.ok(err instanceof RpcError)
    assert.equal(err.code, 'timeout')
    return true
  })
  await aborted
  assert.ok(abortedReason instanceof RpcError)
  assert.equal(abortedReason.code, 'cancelled')
})

test('call() clamps timeoutMs to 32-bit signed max without overflowing and still rejects if sendCancel throws', async () => {
  const warnings = []
  const onWarning = (w) => warnings.push(w)
  process.on('warning', onWarning)
  try {
    // 1. Huge timeoutMs (> 2^31 - 1) must not overflow into a 1ms timeout or emit TimeoutOverflowWarning.
    const sock1 = fakeSocket()
    const peer1 = new Peer(sock1, { cancels: ['session.start'] })
    const p1 = peer1.call('session.start', {}, { timeoutMs: 1e12 })
    await new Promise((resolve) => setTimeout(resolve, 25))
    assert.equal(peer1.pending.size, 1)
    const { id } = JSON.parse(sock1.written[0])
    sock1.emit('data', JSON.stringify({ id, result: 'ok' }) + '\n')
    assert.equal(await p1, 'ok')
    assert.equal(warnings.filter((w) => w.name === 'TimeoutOverflowWarning').length, 0)

    // 2. Pre-aborted signal must not emit an orphan rpc.cancel before the request was written.
    const sockPre = fakeSocket()
    const peerPre = new Peer(sockPre, { cancels: ['session.start'] })
    const acPre = new AbortController()
    acPre.abort(new Error('already-aborted'))
    await assert.rejects(peerPre.call('session.start', {}, { signal: acPre.signal }), /already-aborted/)
    assert.deepEqual(sockPre.written, [])

    // 3. If socket.write throws synchronously during sendCancel on abort or timeout, the Promise still rejects cleanly.
    for (const mode of ['abort', 'timeout']) {
      const sock2 = fakeSocket()
      let writes = 0
      const origWrite = sock2.write.bind(sock2)
      sock2.write = (line) => {
        writes++
        if (writes === 1) return origWrite(line)
        throw new Error('EPIPE on rpc.cancel')
      }
      const peer2 = new Peer(sock2, { cancels: ['session.start'] })
      if (mode === 'abort') {
        const ac = new AbortController()
        const p2 = peer2.call('session.start', {}, { timeoutMs: 5000, signal: ac.signal })
        ac.abort(new Error('abort-with-broken-cancel'))
        await assert.rejects(p2, /abort-with-broken-cancel/)
      } else {
        const keep = setInterval(() => {}, 100)
        try {
          const p2 = peer2.call('session.start', {}, { timeoutMs: 25 })
          await assert.rejects(p2, (err) => err instanceof RpcError && err.code === 'timeout')
        } finally {
          clearInterval(keep)
        }
      }
      assert.equal(peer2.pending.size, 0)
    }
  } finally {
    process.off('warning', onWarning)
  }
})

test('sync socket.write throw in call() closes peer, fails sibling pending calls, and aborts running handlers', async () => {
  const sock = fakeSocket()
  let writes = 0
  const origWrite = sock.write.bind(sock)
  sock.write = (line) => {
    writes++
    if (writes === 1) return origWrite(line)
    throw new Error('broken pipe')
  }
  let abortedReason
  const peer = new Peer(sock, {
    onRequest: (_method, _params, signal) => new Promise((_resolve, reject) => {
      signal.addEventListener('abort', () => {
        abortedReason = signal.reason
        reject(signal.reason)
      }, { once: true })
    }),
  })
  // Start an in-flight incoming request so peer.running is populated.
  sock.emit('data', JSON.stringify({ id: 'r1', method: 'slow.op', params: {} }) + '\n')
  const sibling = peer.call('session.first', {}, { timeoutMs: 10_000 })
  const failing = peer.call('session.second', {}, { timeoutMs: 10_000 })

  await assert.rejects(failing, (err) => err instanceof RpcError && err.code === 'closed' && /broken pipe/.test(err.message))
  await assert.rejects(sibling, (err) => err instanceof RpcError && err.code === 'closed' && /broken pipe/.test(err.message))
  assert.equal(peer.closed, true)
  assert.equal(sock.destroyed, true)
  assert.equal(peer.pending.size, 0)
  assert.equal(peer.running.size, 0)
  assert.ok(abortedReason instanceof RpcError && abortedReason.code === 'closed')
  assert.match((await peer.done).message, /broken pipe/)
})

test('sync socket.write throw in handle() closes peer without unhandledRejection', async (t) => {
  const unhandled = []
  const onUnhandled = (err) => unhandled.push(err)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => process.off('unhandledRejection', onUnhandled))

  const sock = fakeSocket()
  sock.write = () => { throw new Error('EPIPE on reply') }
  const peer = new Peer(sock, { onRequest: async () => ({ ok: true }) })
  sock.emit('data', JSON.stringify({ id: 'h1', method: 'ping', params: {} }) + '\n')

  const err = await peer.done
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(peer.closed, true)
  assert.equal(sock.destroyed, true)
  assert.match(err.message, /EPIPE on reply/)
  assert.deepEqual(unhandled, [])
})

test('sync socket.write throw in notify() returns false and closes peer', async () => {
  const sock = fakeSocket()
  sock.write = () => { throw new Error('EPIPE on notify') }
  const peer = new Peer(sock)
  assert.equal(peer.notify('session.update', { ok: true }), false)
  assert.equal(peer.closed, true)
  assert.equal(sock.destroyed, true)
  assert.match((await peer.done).message, /EPIPE on notify/)
})

test('positive fractional timeouts expire and cancel while zero keeps waiting', async (t) => {
  const sock = fakeSocket()
  const peer = new Peer(sock, { cancels: ['demo'] })
  t.after(() => peer.close())
  for (const timeoutMs of [Number.MIN_VALUE, 0.5, 0.999]) {
    const outcome = peer.call('demo', {}, { timeoutMs }).catch(error => error)
    const { id } = JSON.parse(sock.written.at(-1))
    let timer
    const watchdog = new Promise(resolve => { timer = setTimeout(() => resolve(null), 1000) })
    const error = await Promise.race([outcome, watchdog])
    clearTimeout(timer)
    assert.equal(error?.code, 'timeout')
    assert.equal(peer.pending.size, 0)
    assert.deepEqual(JSON.parse(sock.written.at(-1)), { event: 'rpc.cancel', params: { id } })
  }
  const before = sock.written.length
  const result = peer.call('demo', {}, { timeoutMs: 0 })
  const { id } = JSON.parse(sock.written.at(-1))
  await new Promise(resolve => setTimeout(resolve, 25))
  assert.equal(peer.pending.size, 1)
  assert.equal(sock.written.length, before + 1)
  sock.emit('data', JSON.stringify({ id, result: 'ok' }) + '\n')
  assert.equal(await result, 'ok')
  assert.equal(peer.pending.size, 0)
})

test('oversized handler replies return an internal RpcError instead of killing the peer connection', async (t) => {
  const [served, client] = await socketPair(t)
  const server = new Peer(served, {
    maxLine: 256,
    onRequest: async (method) => {
      if (method === 'big.result') return { data: 'x'.repeat(512) }
      if (method === 'big.error') throw new RpcError('e'.repeat(512), 'bad')
      return { ok: true }
    },
  })
  const caller = new Peer(client, { prefix: 'n', maxLine: 256 })
  t.after(() => {
    server.close()
    caller.close()
  })

  for (const method of ['big.result', 'big.error']) {
    await assert.rejects(caller.call(method, {}, { timeoutMs: 2000 }), (err) => {
      assert.ok(err instanceof RpcError, `${method}: ${err}`)
      assert.equal(err.code, 'internal')
      assert.match(err.message, /outgoing frame exceeds 256 bytes/)
      return true
    })
  }
  assert.equal(server.closed, false)
  assert.equal(caller.closed, false)
  assert.deepEqual(await caller.call('ok', {}, { timeoutMs: 2000 }), { ok: true })
})

test('oversized outbound call() and notify() reject locally without closing the healthy connection', async (t) => {
  const [served, client] = await socketPair(t)
  const server = new Peer(served, {
    maxLine: 256,
    onRequest: async (_method, params) => ({ echo: params.data }),
  })
  const caller = new Peer(client, { prefix: 'n', maxLine: 256 })
  t.after(() => {
    server.close()
    caller.close()
  })

  await assert.rejects(caller.call('echo', { data: 'a'.repeat(512) }, { timeoutMs: 2000 }), (err) => {
    assert.ok(err instanceof RpcError, String(err))
    assert.equal(err.code, 'internal')
    assert.match(err.message, /^echo: outgoing frame exceeds 256 bytes/)
    return true
  })
  assert.equal(caller.pending.size, 0)
  assert.equal(caller.notify('e', { data: 'b'.repeat(512) }), false)
  assert.equal(caller.notify('e', { n: 1n }), false)
  assert.equal(server.closed, false)
  assert.equal(caller.closed, false)
  assert.deepEqual(await caller.call('echo', { data: 'alive' }, { timeoutMs: 2000 }), { echo: 'alive' })
})

test('inbound maxLine is enforced in UTF-8 bytes, not UTF-16 code units', async () => {
  // 30 3-byte UTF-8 characters fit under 64 UTF-16 code units (length 61) but take 121 UTF-8 bytes.
  const multibyte = eventLine({ s: '\u4e2d'.repeat(30) }) + '\n'
  assert.ok(multibyte.length <= 64)
  assert.ok(Buffer.byteLength(multibyte, 'utf8') > 64)

  for (const chunks of [[multibyte], [multibyte.slice(0, 20), multibyte.slice(20)]]) {
    const sock = fakeSocket()
    const seen = []
    const peer = new Peer(sock, { maxLine: 64, onEvent: (_event, params) => seen.push(params.s) })
    for (const chunk of chunks) sock.emit('data', chunk)
    assert.deepEqual(seen, [])
    assert.equal(peer.closed, true)
    assert.equal((await peer.done).message, 'line too long')
    assert.equal(sock.destroyed, true)
  }
})
