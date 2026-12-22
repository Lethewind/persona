import assert from 'node:assert/strict'
import { chmod, mkdtemp, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { ApiError, createClient } from '../lib/client.js'
import { defaultConfigPath, loadConfig, parseConfig } from '../lib/config.js'
import { createSecrets, parseRef } from '../lib/secrets.js'

const KEY = 'ark-0123456789abcdef'

test('a key in the config is refused, and the refusal never repeats it', () => {
  const { profiles, problems } = parseConfig({ profiles: [{ id: 'cloud', mode: 'cloud', api_key: KEY }] })
  assert.equal(profiles.length, 0)
  assert.equal(problems.length, 1)
  assert.match(problems[0], /never the key itself/)
  assert.ok(!problems[0].includes(KEY))
  assert.throws(() => parseRef(KEY), (e) => !e.message.includes(KEY))
})

test('cloud defaults to Ark: region host, /api/v3, bearer, beta header; self needs its own address', () => {
  const { profiles, problems } = parseConfig({ profiles: [
    { id: 'cloud', mode: 'cloud', region: 'cn-shanghai', api_key: 'env:ARK_KEY' },
    { id: 'self', mode: 'self', api_key: 'file:~/k' },
    { id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:8080/', api_prefix: 'v1', auth: 'x-api-key', api_key: 'keychain:lab' },
  ] })
  assert.deepEqual(problems.map((p) => p.slice(0, 12)), ['profiles[1]:'])
  const [cloud, lab] = profiles
  assert.equal(cloud.base, 'https://ark.cn-shanghai.volces.com')
  assert.equal(cloud.prefix, '/api/v3')
  assert.equal(cloud.auth, 'bearer')
  assert.equal(cloud.headers['X-Ark-Beta'], 'agentic-2026-06-01')
  assert.equal(cloud.modelHeaderPrefix, 'X-User-Model-Header-')
  assert.equal(lab.base, 'http://127.0.0.1:8080')
  assert.equal(lab.prefix, '/v1')
  assert.equal(lab.auth, 'x-api-key')
})

test('the claude API family has its own defaults', () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'c', mode: 'cloud', api: 'claude', api_key: 'env:K' }] })
  assert.equal(profiles[0].base, 'https://api.anthropic.com')
  assert.equal(profiles[0].auth, 'x-api-key')
  assert.equal(profiles[0].headers['anthropic-beta'], 'managed-agents-2026-04-01')
})

test('plain http off loopback, credentials in the URL or in headers are refused', () => {
  const bad = (p) => parseConfig({ profiles: [{ id: 'x', mode: 'self', api_key: 'env:K', ...p }] }).problems[0]
  assert.match(bad({ base_url: 'http://ma.example.com' }), /in the clear/)
  assert.equal(bad({ base_url: 'http://ma.example.com', allow_http: true }), undefined)
  assert.match(bad({ base_url: 'https://u:p@ma.example.com' }), /no user name/)
  assert.match(bad({ base_url: 'https://ma.example.com', headers: { Authorization: 'Bearer x' } }), /never in headers/)
  assert.match(bad({ base_url: 'https://ma.example.com', model_headers: { Authorization: 'sk-raw' } }), /not a reference/)
})

test('references resolve from the environment, a file, the keychain and extension secrets', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'ma-secrets-'))
  const file = join(dir, 'key')
  await writeFile(file, `${KEY}\n`)
  await chmod(file, 0o644)
  const logs = []
  const calls = []
  const s = createSecrets({
    env: { ARK_KEY: KEY, PERSONA_EXTENSION_SECRETS: JSON.stringify({ api_key: 'from-ext-123' }) },
    platform: 'darwin',
    run: async (bin, args) => { calls.push([bin, ...args]); return 'from-keychain-123\n' },
    log: (m) => logs.push(m),
  })
  assert.equal(await s.resolve('env:ARK_KEY'), KEY)
  assert.equal(await s.resolve(`file:${file}`), KEY)
  assert.match(logs[0], /chmod 600/)
  assert.equal(await s.resolve('keychain:work/ma'), 'from-keychain-123')
  assert.deepEqual(calls[0], ['/usr/bin/security', 'find-generic-password', '-s', 'work', '-a', 'ma', '-w'])
  assert.equal(await s.resolve('extension:api_key'), 'from-ext-123')
  await assert.rejects(s.resolve('env:MISSING'), /not set/)
  assert.ok(logs.every((l) => !l.includes(KEY)))
})

test('redact takes every resolved value and bearer tokens out of text', async () => {
  const s = createSecrets({ env: { K: KEY } })
  await s.resolve('env:K')
  assert.equal(s.redact(`failed with ${KEY} and Authorization: Bearer abcdefghijkl`), 'failed with <redacted> and Authorization: Bearer <redacted>')
})

test('a value that would break a header is refused', async () => {
  const s = createSecrets({ env: { K: 'a\nb-cdef' } })
  await assert.rejects(s.resolve('env:K'), /line break/)
})

test('redact takes short resolved secrets out of text without corrupting longer matches', async () => {
  const s = createSecrets({ env: { S2: 'xy', S3: 'k12', LONG: 'k12-longer-secret' } })
  await s.resolve('env:S2')
  await s.resolve('env:S3')
  await s.resolve('env:LONG')
  assert.equal(s.redact('echo xy and k12 and k12-longer-secret'), 'echo <redacted> and <redacted> and <redacted>')
  const single = createSecrets({ env: { S1: 'a', S2: 'abc-secret' } })
  await single.resolve('env:S1')
  await single.resolve('env:S2')
  assert.equal(single.redact('token=a ref=abc-secret'), 'token=<redacted> ref=<redacted>')
})

test('defaultConfigPath honors PERSONA_HOME like runtime.sock', async () => {
  const home = await mkdtemp(join(tmpdir(), 'ma-home-'))
  assert.equal(defaultConfigPath(home, {}), join(home, '.persona', 'managed-agents.json'))
  assert.equal(defaultConfigPath(home, { PERSONA_HOME: '/custom/persona' }), join('/custom/persona', 'managed-agents.json'))
  assert.equal(defaultConfigPath(home, { PERSONA_HOME: '~/alt-state' }), join(home, 'alt-state', 'managed-agents.json'))
  const missing = await loadConfig(join(home, 'missing.json'))
  assert.equal(missing.runtime, 'managed-agents')
  assert.equal(missing.name, 'Managed Agents')
  assert.deepEqual(missing.profiles, [])
})

test('network errors preserve err.cause.code and only report timed out on TimeoutError', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val' } })
  const makeErr = (err) => createClient(profiles[0], secrets, { fetch: async () => { throw err } })

  const refused = Object.assign(new TypeError('fetch failed'), { cause: { code: 'ECONNREFUSED' } })
  await assert.rejects(makeErr(refused).listSessions(), (e) => e.code === 'network' && e.message.includes('ECONNREFUSED') && !e.message.includes('timed out'))

  const notFound = Object.assign(new TypeError('fetch failed'), { cause: { code: 'ENOTFOUND' } })
  await assert.rejects(makeErr(notFound).listSessions(), (e) => e.code === 'network' && e.message.includes('ENOTFOUND') && !e.message.includes('timed out'))

  const timeout = new DOMException('aborted', 'TimeoutError')
  await assert.rejects(makeErr(timeout).listSessions(), (e) => e.code === 'network' && e.message.includes('timed out'))

  const plain = new Error('socket hang up')
  await assert.rejects(makeErr(plain).listSessions(), (e) => e.code === 'network' && e.message.includes('socket hang up') && !e.message.includes('timed out'))
})

test('parseConfig validates region, beta, model_header_prefix, and auth-clobbering model_headers', () => {
  const bad = (p) => parseConfig({ profiles: [{ id: 'x', mode: 'cloud', api_key: 'env:K', ...p }] }).problems[0]
  assert.match(bad({ region: 'evil.example:443/path' }) ?? '', /region/)
  assert.match(bad({ region: '-bad' }) ?? '', /region/)
  assert.match(bad({ beta: 'v1\r\nInjected: 1' }) ?? '', /beta/)
  assert.match(bad({ beta: 123 }) ?? '', /beta/)
  assert.match(bad({ model_header_prefix: 'Bad Prefix: ' }) ?? '', /model_header_prefix/)
  assert.match(bad({ api: 'claude', model_headers: { 'X-Api-Key': 'env:BYOK' } }) ?? '', /model_headers/)
  assert.match(bad({ model_header_prefix: '', model_headers: { authorization: 'env:BYOK' } }) ?? '', /model_headers/)
  // Default Ark prefix X-User-Model-Header-Authorization does not collide with Authorization.
  assert.equal(bad({ model_headers: { Authorization: 'env:BYOK' } }), undefined)
})

test('parseRef and createSecrets reject malformed keychain refs, directory/oversized key files, and non-object extension JSON', async () => {
  for (const badRef of ['keychain:work/', 'keychain:/ma', 'keychain:-w', 'keychain:-s/ma', 'keychain:work/-a']) {
    assert.throws(() => parseRef(badRef), (e) => e.code === 'bad_reference', badRef)
  }
  const dir = await mkdtemp(join(tmpdir(), 'ma-bad-secrets-'))
  const big = join(dir, 'big.key')
  await writeFile(big, 'x'.repeat(20_000))
  const s = createSecrets({ env: { PERSONA_EXTENSION_SECRETS: '[]' } })
  await assert.rejects(s.resolve(`file:${dir}`), (e) => e.name === 'SecretError' || e.code === 'secret_unavailable')
  await assert.rejects(s.resolve(`file:${big}`), /16 KB/)
  await assert.rejects(s.resolve('extension:api_key'), /PERSONA_EXTENSION_SECRETS/)
})

test('stream flushes trailing SSE frames without final blank line and maps 401/404 error codes', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val' } })
  const encoder = new TextEncoder()
  const payload = 'data: {"type":"agent.message","text":"你好"}\n'
  const rawBytes = encoder.encode(payload)
  const cut = rawBytes.indexOf(0xe4) + 1 // split inside 3-byte UTF-8 character without trailing \n\n
  const seen = []
  const streamClient = createClient(profiles[0], secrets, {
    fetch: async () => new Response(new ReadableStream({
      start(controller) {
        controller.enqueue(rawBytes.subarray(0, cut))
        controller.enqueue(rawBytes.subarray(cut))
        controller.close()
      },
    }), { status: 200 }),
  })
  await streamClient.stream('s1', (ev) => seen.push(ev))
  assert.deepEqual(seen, [{ type: 'agent.message', text: '你好' }])

  for (const [status, wantCode] of [[401, 'unauthorized'], [404, 'not_found']]) {
    const errClient = createClient(profiles[0], secrets, {
      fetch: async () => new Response('denied', { status }),
    })
    await assert.rejects(errClient.stream('s1', () => {}), (e) => e.status === status && e.code === wantCode)
  }
})

test('request wraps and redacts mid-body res.text() errors as network ApiError and stream cancels non-OK bodies', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val-999' } })
  const midBodyClient = createClient(profiles[0], secrets, {
    fetch: async () => ({
      ok: true,
      status: 200,
      text: async () => { throw new Error('socket reset while carrying secret-val-999') },
    }),
  })
  await assert.rejects(
    midBodyClient.listSessions(),
    (e) => e instanceof ApiError && e.status === 0 && e.code === 'network' && e.message.includes('socket reset') && !e.message.includes('secret-val-999'),
  )

  let cancelled = false
  const nonOkStreamClient = createClient(profiles[0], secrets, {
    fetch: async () => new Response(new ReadableStream({
      start() {},
      cancel() { cancelled = true },
    }), { status: 503 }),
  })
  await assert.rejects(
    nonOkStreamClient.stream('s1', () => {}),
    (e) => e instanceof ApiError && e.status === 503 && e.code === 'http_503',
  )
  assert.equal(cancelled, true, 'non-OK stream response body must be cancelled')
})

test('listAllSessions and listEvents stop on has_more=false and repeated next_page cursors', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val' } })

  // 1. listAllSessions stops immediately when has_more is false even if next_page is echoed, and treats an exact 100-item page with has_more:false as complete.
  let hasMoreFalseCalls = 0
  const hundred = Array.from({ length: 100 }, (_, i) => ({ id: `s-${i}`, status: 'idle' }))
  const c1 = createClient(profiles[0], secrets, {
    fetch: async () => {
      hasMoreFalseCalls++
      return new Response(JSON.stringify({ data: hundred, next_page: 'echoed-end', has_more: false }), { status: 200 })
    },
  })
  const r1 = await c1.listAllSessions()
  assert.equal(hasMoreFalseCalls, 1)
  assert.equal(r1.complete, true)
  assert.equal(r1.sessions.length, 100)

  // 2. listAllSessions detects a repeating next_page cursor without burning maxPages requests.
  let sessionLoopCalls = 0
  const c2 = createClient(profiles[0], secrets, {
    fetch: async () => {
      sessionLoopCalls++
      return new Response(JSON.stringify({ data: [{ id: 's-loop', status: 'idle' }], next_page: 'stuck-cursor' }), { status: 200 })
    },
  })
  const r2 = await c2.listAllSessions({ maxPages: 10 })
  assert.equal(sessionLoopCalls, 2)
  assert.equal(r2.complete, false)
  assert.deepEqual(r2.sessions.map((s) => s.id), ['s-loop'])

  // 3. listEvents detects a repeating next_page cursor instead of fetching maxPages duplicate pages.
  let eventLoopCalls = 0
  const c3 = createClient(profiles[0], secrets, {
    fetch: async () => {
      eventLoopCalls++
      return new Response(JSON.stringify({ data: [{ id: 'ev-1', type: 'agent.message' }], next_page: 'stuck-ev' }), { status: 200 })
    },
  })
  const r3 = await c3.listEvents('s1', { maxPages: 10 })
  assert.equal(eventLoopCalls, 2)
  assert.equal(r3.complete, false)
  assert.equal(r3.events.length, 2)
})

test('stream stops dispatching buffered and trailing SSE frames once signal aborts', async () => {
  const { profiles } = parseConfig({ profiles: [{ id: 'lab', mode: 'self', base_url: 'http://127.0.0.1:9999', api_key: 'env:K' }] })
  const secrets = createSecrets({ env: { K: 'secret-val' } })
  const encoder = new TextEncoder()

  // Case A: onEvent aborts signal on the first frame in a multi-frame chunk; subsequent frames must not fire.
  const ac1 = new AbortController()
  const seen1 = []
  const c1 = createClient(profiles[0], secrets, {
    fetch: async () => new Response(new ReadableStream({
      start(controller) {
        controller.enqueue(encoder.encode('data: {"id":"1"}\n\ndata: {"id":"2"}\n\ndata: {"id":"3"}'))
        controller.close()
      },
    }), { status: 200 }),
  })
  await c1.stream('s1', (ev) => {
    seen1.push(ev.id)
    ac1.abort()
  }, { signal: ac1.signal })
  assert.deepEqual(seen1, ['1'])

  // Case B: stream closes cleanly on abort while an unterminated trailing frame is buffered.
  const ac2 = new AbortController()
  const seen2 = []
  const c2 = createClient(profiles[0], secrets, {
    fetch: async (_url, init) => new Response(new ReadableStream({
      start(controller) {
        controller.enqueue(encoder.encode('data: {"id":"trailing-unterminated"}'))
        init?.signal?.addEventListener('abort', () => {
          try { controller.close() } catch {}
        }, { once: true })
        queueMicrotask(() => ac2.abort())
      },
    }), { status: 200 }),
  })
  await c2.stream('s1', (ev) => seen2.push(ev.id), { signal: ac2.signal })
  assert.deepEqual(seen2, [])
})

test('parseConfig replaces flavor default headers case-insensitively and rejects NUL in header values', () => {
  const { profiles, problems } = parseConfig({
    profiles: [
      { id: 'ark-ov', mode: 'cloud', api: 'ark', api_key: 'env:K', headers: { 'x-ark-beta': 'agentic-2026-09-01', 'X-Team': 'a', 'x-team': 'b' } },
      { id: 'claude-ov', mode: 'cloud', api: 'claude', api_key: 'env:K', headers: { 'Anthropic-Beta': 'managed-agents-2026-06-01', 'Anthropic-Version': '2024-01-01' } },
      { id: 'bad-nul', mode: 'cloud', api: 'ark', api_key: 'env:K', headers: { 'X-Custom': 'ok\0bad' } },
    ],
  })
  assert.equal(problems.length, 1)
  assert.match(problems[0], /headers\.X-Custom/)

  const [ark, claude] = profiles
  assert.equal(Object.keys(ark.headers).filter((k) => k.toLowerCase() === 'x-ark-beta').length, 1)
  assert.equal(new Headers(ark.headers).get('x-ark-beta'), 'agentic-2026-09-01')
  assert.equal(Object.keys(ark.headers).filter((k) => k.toLowerCase() === 'x-team').length, 1)
  assert.equal(new Headers(ark.headers).get('x-team'), 'b')

  assert.equal(Object.keys(claude.headers).filter((k) => k.toLowerCase() === 'anthropic-beta').length, 1)
  assert.equal(new Headers(claude.headers).get('anthropic-beta'), 'managed-agents-2026-06-01')
  assert.equal(Object.keys(claude.headers).filter((k) => k.toLowerCase() === 'anthropic-version').length, 1)
  assert.equal(new Headers(claude.headers).get('anthropic-version'), '2024-01-01')
})
