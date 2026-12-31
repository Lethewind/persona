import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { it } from 'node:test'
import { AgyAcpClient } from '../lib/acp.js'

it('caches the native port for one process and discovers a replacement port', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-port-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  for (const generation of [1, 2]) {
    const server = createServer((req, res) => {
      req.resume()
      res.end(JSON.stringify({ generation }))
    })
    t.after(() => server.close())
    await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
    const file = join(dir, `native-${generation}.log`)
    writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
    client.proc = {}
    client.nativeLogs.set(client.proc, { file })
    assert.deepEqual(await client.nativeRequest('Read', {}), { generation })
    rmSync(file)
    assert.deepEqual(await client.nativeRequest('Read', {}), { generation })
  }
})

it('rejects JSON null and non-object nativeRequest payloads cleanly without uncaught exceptions', async (t) => {
  const unhandled = []
  const onUnhandled = (err) => unhandled.push(err)
  process.on('uncaughtException', onUnhandled)
  process.on('unhandledRejection', onUnhandled)
  t.after(() => {
    process.off('uncaughtException', onUnhandled)
    process.off('unhandledRejection', onUnhandled)
  })

  const dir = mkdtempSync(join(tmpdir(), 'agy-native-null-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  let status = 500
  let payload = 'null'
  const server = createServer((req, res) => {
    req.resume()
    res.writeHead(status, { 'Content-Type': 'application/json' })
    res.end(payload)
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  client.proc = {}
  client.nativeLogs.set(client.proc, { file })

  await assert.rejects(client.nativeRequest('Read', {}), /returned 500/)
  status = 200
  for (const body of ['null', '123', '"ok"', '[]']) {
    payload = body
    await assert.rejects(client.nativeRequest('Read', {}), /non-object JSON payload/)
  }
  assert.deepEqual(unhandled, [])
})

it('returns undefined from nativePort and fails nativeRequest cleanly when native log is missing', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-missing-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'missing-native.log')

  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  client.call = async () => ({ sessions: [] })
  client.proc = {}
  client.nativeLogs.set(client.proc, { file })

  assert.equal(client.nativePort(), undefined)
  await assert.rejects(
    client.nativeRequest('Read', {}),
    /Antigravity did not expose its native conversation service/,
  )

  // If the log appears while startNative initializes the language server, discovery still succeeds.
  const file2 = join(dir, 'delayed-native.log')
  client.proc = {}
  client.nativeLogs.set(client.proc, { file: file2 })
  client.call = async () => {
    writeFileSync(file2, 'random port at 43210 for HTTP\n')
    return { sessions: [] }
  }
  await client.startNative()
  assert.equal(client.nativePort(), 43210)
})

it('generates a fresh per-process CSRF token for agy acp and sends X-Codeium-Csrf-Token on nativeRequest', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-csrf-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  // Fake agy acp script that starts a local HTTP server enforcing ANTIGRAVITY_SERVER_CSRF_TOKEN,
  // matching agy 1.6.0's ConnectRPC authentication behavior.
  const fakeAgy = join(dir, 'fake-agy.mjs')
  const seenTokensFile = join(dir, 'seen-tokens.txt')
  writeFileSync(
    fakeAgy,
    `
import { appendFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'

const logIndex = process.argv.indexOf('--log-file')
const logFile = logIndex >= 0 ? process.argv[logIndex + 1] : ''
const expected = process.env.ANTIGRAVITY_SERVER_CSRF_TOKEN || ''
appendFileSync(${JSON.stringify(seenTokensFile)}, expected + '\\n')

const server = createServer((req, res) => {
  req.resume()
  const got = req.headers['x-codeium-csrf-token']
  res.setHeader('Content-Type', 'application/json')
  if (!got) {
    res.writeHead(401)
    res.end(JSON.stringify({ code: 'unauthenticated', message: 'unauthenticated: missing CSRF token' }))
    return
  }
  if (!expected || got !== expected) {
    res.writeHead(401)
    res.end(JSON.stringify({ code: 'unauthenticated', message: 'unauthenticated: invalid CSRF token' }))
    return
  }
  res.writeHead(200)
  res.end(JSON.stringify({ ok: true, path: req.url }))
})
await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
const port = server.address().port

const rl = createInterface({ input: process.stdin })
rl.on('line', (line) => {
  const msg = JSON.parse(line)
  if (msg.method === 'initialize') {
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { protocolVersion: 1, agentInfo: { name: 'Fake', version: '1.6.0' } } }) + '\\n')
    return
  }
  if (msg.method === 'session/list') {
    if (logFile) appendFileSync(logFile, 'Language server listening on random port at ' + port + ' for HTTP\\n')
    process.stdout.write(JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { sessions: [] } }) + '\\n')
  }
})
`,
  )

  const client = new AgyAcpClient({
    bin: process.execPath,
    args: [fakeAgy, 'acp'],
    // Inherited empty or stale token must be overwritten by a fresh per-child token.
    env: { ANTIGRAVITY_SERVER_CSRF_TOKEN: '' },
  })
  t.after(() => client.stop())

  const first = await client.nativeRequest('RetrieveUserQuotaSummary', { request: { forceRefresh: false } })
  assert.deepEqual(first, { ok: true, path: '/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary' })
  const firstToken = client.nativeLogs.get(client.proc)?.csrfToken
  assert.match(firstToken, /^[0-9a-f]{64}$/)

  // Recycling spawns a new process with a distinct token and authenticates with the new token.
  await client.recycle('test recycle', true)
  const second = await client.nativeRequest('GetCascadeTrajectory', { cascadeId: 'abc' })
  assert.deepEqual(second, { ok: true, path: '/exa.language_server_pb.LanguageServerService/GetCascadeTrajectory' })
  const secondToken = client.nativeLogs.get(client.proc)?.csrfToken
  assert.match(secondToken, /^[0-9a-f]{64}$/)
  assert.notEqual(secondToken, firstToken)
})

it('omits X-Codeium-Csrf-Token when absent and surfaces 401 unauthenticated errors cleanly', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-csrf-neg-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const seenHeaders = []
  const server = createServer((req, res) => {
    req.resume()
    seenHeaders.push(req.headers['x-codeium-csrf-token'])
    res.setHeader('Content-Type', 'application/json')
    if (!req.headers['x-codeium-csrf-token']) {
      res.writeHead(401)
      res.end(JSON.stringify({ code: 'unauthenticated', message: 'unauthenticated: missing CSRF token' }))
      return
    }
    if (req.headers['x-codeium-csrf-token'] !== 'expected-token') {
      res.writeHead(401)
      res.end(JSON.stringify({ code: 'unauthenticated', message: 'unauthenticated: invalid CSRF token' }))
      return
    }
    res.writeHead(200)
    res.end(JSON.stringify({ ok: true }))
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
  const client = new AgyAcpClient()
  client.ensureStarted = async () => {}
  client.proc = {}

  // Without csrfToken on state, no header is sent and 401 unauthenticated surfaces cleanly.
  client.nativeLogs.set(client.proc, { file })
  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => error.code === 'unauthenticated' && /missing CSRF token/.test(error.message),
  )
  assert.equal(seenHeaders[0], undefined)

  // With a mismatched csrfToken, server rejects with invalid CSRF token.
  client.nativeLogs.set(client.proc, { file, csrfToken: 'wrong-token' })
  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => error.code === 'unauthenticated' && /invalid CSRF token/.test(error.message),
  )
  assert.equal(seenHeaders[1], 'wrong-token')

  // With the matching csrfToken, request succeeds.
  client.nativeLogs.set(client.proc, { file, csrfToken: 'expected-token' })
  assert.deepEqual(await client.nativeRequest('RetrieveUserQuotaSummary', {}), { ok: true })
  assert.equal(seenHeaders[2], 'expected-token')
})

it('retries cold-start "not logged into Antigravity" races with bounded backoff and skips retries once authed or warm', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-cold-auth-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  let failCount = 2
  let attempts = 0
  const server = createServer((req, res) => {
    req.resume()
    attempts++
    res.setHeader('Content-Type', 'application/json')
    if (failCount > 0) {
      failCount--
      res.writeHead(401)
      res.end(JSON.stringify({ code: 'unauthenticated', message: 'You are not logged into Antigravity.' }))
      return
    }
    res.writeHead(200)
    res.end(JSON.stringify({ ok: true, attempts }))
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
  const client = new AgyAcpClient({ nativeColdAuthBackoffMs: [5, 10, 20], nativeColdAuthWindowMs: 5_000 })
  client.ensureStarted = async () => {}
  client.proc = {}
  client.startedAt = Date.now()
  client.nativeLogs.set(client.proc, { file })

  // Cold-start race: 2 transient "not logged into Antigravity" errors then success on attempt 3.
  const res = await client.nativeRequest('RetrieveUserQuotaSummary', {})
  assert.deepEqual(res, { ok: true, attempts: 3 })
  assert.equal(attempts, 3)

  // Once the process has succeeded at least once, a later "not logged into Antigravity" fails immediately without retry.
  failCount = 5
  attempts = 0
  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => /You are not logged into Antigravity/.test(error.message) && error.coldStartAuth === undefined,
  )
  assert.equal(attempts, 1)

  // Outside the cold-start window on a fresh process, it also fails immediately without retry.
  client.proc = {}
  client.startedAt = Date.now() - 10_000
  client.nativeLogs.set(client.proc, { file })
  attempts = 0
  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => /You are not logged into Antigravity/.test(error.message) && error.coldStartAuth === undefined,
  )
  assert.equal(attempts, 1)

  // When retries are exhausted during cold start, the error is tagged with coldStartAuth = true.
  client.proc = {}
  client.startedAt = Date.now()
  client.nativeLogs.set(client.proc, { file })
  failCount = 10
  attempts = 0
  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => /You are not logged into Antigravity/.test(error.message) && error.coldStartAuth === true,
  )
  assert.equal(attempts, 4, '1 initial attempt + 3 configured backoff retries')
})

it('cancels cold-start auth retry backoff immediately when the caller signal aborts', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-cold-auth-abort-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  let attempts = 0
  const ac = new AbortController()
  const server = createServer((req, res) => {
    req.resume()
    attempts++
    res.writeHead(401, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({ code: 'unauthenticated', message: 'You are not logged into Antigravity.' }))
    setTimeout(() => ac.abort(), 10)
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
  const client = new AgyAcpClient({ nativeColdAuthBackoffMs: [5_000], nativeColdAuthWindowMs: 10_000 })
  client.ensureStarted = async () => {}
  client.proc = {}
  client.startedAt = Date.now()
  client.nativeLogs.set(client.proc, { file })

  const t0 = Date.now()
  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}, { signal: ac.signal }),
    (error) => error.name === 'AbortError' || error.code === 'cancelled',
  )
  assert.equal(attempts, 1)
  assert.ok(Date.now() - t0 < 1_000, 'abort must not wait for the 5s backoff timer')
})

it('never retries write RPCs and matches real Windows internal token-source errors only on read-only methods', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-cold-auth-scope-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  let attempts = 0
  let status = 500
  let body = {
    code: 'internal',
    message: 'internal: failed to get load code assist response: error getting token source: You are not logged into Antigravity.',
  }
  const server = createServer((req, res) => {
    req.resume()
    attempts++
    if (attempts >= 2 && req.url.endsWith('/RetrieveUserQuotaSummary') && status === 500 && body.message.includes('token source')) {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ ok: true, attempts }))
      return
    }
    res.writeHead(status, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify(body))
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)

  // Write methods (ForkConversation, RevertToCascadeStep) must NEVER retry even during cold start
  // or when retryColdStartAuth: true is explicitly passed.
  for (const [writeMethod, callOpts] of [
    ['ForkConversation', undefined],
    ['ForkConversation', { retryColdStartAuth: true }],
    ['RevertToCascadeStep', undefined],
  ]) {
    const client = new AgyAcpClient({ nativeColdAuthBackoffMs: [5, 10], nativeColdAuthWindowMs: 3_000 })
    client.ensureStarted = async () => {}
    client.proc = {}
    client.startedAt = Date.now()
    client.nativeLogs.set(client.proc, { file })
    attempts = 0
    await assert.rejects(
      client.nativeRequest(writeMethod, {}, callOpts),
      (error) => /You are not logged into Antigravity/.test(error.message) && error.coldStartAuth === undefined,
    )
    assert.equal(attempts, 1, `${writeMethod} must not be retried`)
  }

  // Real Windows HTTP 500 internal token-source error retries on RetrieveUserQuotaSummary and recovers.
  const quotaClient = new AgyAcpClient({ nativeColdAuthBackoffMs: [5, 10], nativeColdAuthWindowMs: 3_000 })
  quotaClient.ensureStarted = async () => {}
  quotaClient.proc = {}
  quotaClient.startedAt = Date.now()
  quotaClient.nativeLogs.set(quotaClient.proc, { file })
  attempts = 0
  assert.deepEqual(await quotaClient.nativeRequest('RetrieveUserQuotaSummary', {}), { ok: true, attempts: 2 })

  // Unrelated HTTP 400 or unrelated internal errors must NOT retry.
  const badClient = new AgyAcpClient({ nativeColdAuthBackoffMs: [5, 10], nativeColdAuthWindowMs: 3_000 })
  badClient.ensureStarted = async () => {}
  badClient.proc = {}
  badClient.startedAt = Date.now()
  badClient.nativeLogs.set(badClient.proc, { file })
  status = 400
  body = { code: 'invalid_argument', message: 'You are not logged into Antigravity.' }
  attempts = 0
  await assert.rejects(
    badClient.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => error.coldStartAuth === undefined,
  )
  assert.equal(attempts, 1, 'HTTP 400 invalid_argument must not be treated as cold-start auth race')
})

it('does not send an extra request when crossing the cold-start window boundary and preserves coldStartAuth', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-cold-auth-window-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  let attempts = 0
  const server = createServer((req, res) => {
    req.resume()
    attempts++
    res.writeHead(500, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({
      code: 'internal',
      message: 'internal: failed to get load code assist response: error getting token source: You are not logged into Antigravity.',
    }))
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  const file = join(dir, 'native.log')
  writeFileSync(file, `random port at ${server.address().port} for HTTP\n`)
  // Cold-start window expires during the first backoff sleep (remaining ~55ms < backoff 400ms).
  const client = new AgyAcpClient({ nativeColdAuthBackoffMs: [400, 400], nativeColdAuthWindowMs: 60 })
  client.ensureStarted = async () => {}
  client.proc = {}
  client.startedAt = Date.now()
  client.nativeLogs.set(client.proc, { file })

  await assert.rejects(
    client.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => /You are not logged into Antigravity/.test(error.message) && error.coldStartAuth === true,
  )
  assert.equal(attempts, 1, 'must not issue another request after waking up past coldAuthDeadline')
})

it('wakes early on OAuth authenticated log signal and bounds genuinely signed-out default latency', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-native-cold-auth-bounds-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  let attempts = 0
  let succeedOnAttempt = 999
  const server = createServer((req, res) => {
    req.resume()
    attempts++
    if (attempts >= succeedOnAttempt) {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ ok: true, attempts }))
      return
    }
    res.writeHead(500, { 'Content-Type': 'application/json' })
    res.end(JSON.stringify({
      code: 'internal',
      message: 'internal: failed to get load code assist response: error getting token source: You are not logged into Antigravity.',
    }))
  })
  t.after(() => server.close())
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))

  // 1. Early wakeup when native.log records "OAuth: authenticated successfully" during a long backoff.
  const wakeFile = join(dir, 'native-wake.log')
  writeFileSync(wakeFile, `random port at ${server.address().port} for HTTP\n`)
  const wakeClient = new AgyAcpClient({ nativeColdAuthBackoffMs: [2_000], nativeColdAuthWindowMs: 3_000 })
  wakeClient.ensureStarted = async () => {}
  wakeClient.proc = {}
  wakeClient.startedAt = Date.now()
  wakeClient.nativeLogs.set(wakeClient.proc, { file: wakeFile })
  attempts = 0
  succeedOnAttempt = 2
  setTimeout(() => writeFileSync(wakeFile, `random port at ${server.address().port} for HTTP\nOAuth: authenticated successfully\n`), 20)
  const wakeStart = Date.now()
  const wakeRes = await wakeClient.nativeRequest('RetrieveUserQuotaSummary', {})
  assert.deepEqual(wakeRes, { ok: true, attempts: 2 })
  assert.ok(Date.now() - wakeStart < 500, 'should wake early on OAuth log signal instead of waiting 2s')

  // 2. Genuinely signed-out session with default settings caps attempts (<=4) and total delay (~250ms).
  const outFile = join(dir, 'native-out.log')
  writeFileSync(outFile, `random port at ${server.address().port} for HTTP\n`)
  const outClient = new AgyAcpClient()
  outClient.ensureStarted = async () => {}
  outClient.proc = {}
  outClient.startedAt = Date.now()
  outClient.nativeLogs.set(outClient.proc, { file: outFile })
  attempts = 0
  succeedOnAttempt = 999
  const outStart = Date.now()
  await assert.rejects(
    outClient.nativeRequest('RetrieveUserQuotaSummary', {}),
    (error) => /You are not logged into Antigravity/.test(error.message) && error.coldStartAuth === true,
  )
  const elapsed = Date.now() - outStart
  assert.equal(attempts, 4, 'default cold-start retry sends at most 1 initial + 3 retries')
  assert.ok(elapsed < 1_000, `genuinely signed-out cold start should fail fast, took ${elapsed}ms`)
})
