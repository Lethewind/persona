import assert from 'node:assert/strict'
import childProcess from 'node:child_process'
import { EventEmitter, once } from 'node:events'
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Duplex, PassThrough } from 'node:stream'
import { test } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import { Peer } from '../../runtime-sdk/index.js'
import { until } from '../../runtime-sdk/testing/fake-node.js'
import { discoverModels, SIGNIN_TIMEOUT } from '../lib/models.js'
import { createAgyRuntime } from '../lib/runtime.js'

function fixture(t, mode = 'good') {
  const directory = mkdtempSync(join(tmpdir(), 'agy-discovery-'))
  t.after(() => rmSync(directory, { recursive: true, force: true }))
  const received = join(directory, 'received.json')
  const control = join(directory, 'mode')
  const started = join(directory, 'started')
  const calls = join(directory, 'calls')
  writeFileSync(control, mode)
  const fake = join(directory, 'models.mjs')
  writeFileSync(fake, `
    import { appendFileSync, readFileSync, writeFileSync, writeSync } from 'node:fs'
    const mode = readFileSync(process.env.DISCOVERY_TEST_CONTROL || ${JSON.stringify(control)}, 'utf8')
    appendFileSync(${JSON.stringify(calls)}, mode + '\\n')
    writeFileSync(${JSON.stringify(received)}, JSON.stringify({
      args: process.argv.slice(2),
      autoUpdate: process.env.AGY_CLI_DISABLE_AUTO_UPDATE,
      marker: process.env.DISCOVERY_TEST_MARKER,
    }))
    switch (mode) {
      case 'silent-exit':
        console.log('partial\\tDo not publish this model')
        process.exitCode = 17
        break
      case 'stderr':
        writeSync(2, 'discard this prefix\\n' + 'x'.repeat(800) + '\\n\\x1b[31mnetwork unavailable\\x1b[0m\\n' + (process.env.GEMINI_API_KEY || ''))
        process.exitCode = 18
        break
      case 'signal':
        process.kill(process.pid, 'SIGTERM')
        break
      case 'overflow':
        process.stderr.write('x'.repeat(1024 * 1024 + 1024))
        break
      case 'hang':
        process.on('SIGTERM', () => {})
        writeSync(2, 'waiting for sign-in service\\n')
        writeFileSync(${JSON.stringify(started)}, String(process.pid))
        setTimeout(() => { process.exitCode = 99 }, 4000)
        break
      case 'empty':
        console.log('No data available')
        break
      case 'recovered':
        console.log('recovered-high\\tRecovered Model')
        break
      default:
        console.log('Fetching available models...')
        console.log('gemini-4-neon-xhigh\\tGemini 4 Neon (XHigh)')
        console.log('gemini-4-neon-medium\\tGemini 4 Neon (Medium)')
        console.log('gemini-4-hydrogen-max\\tGemini 4 Hydrogen (Max)')
        console.log('gemini-4-hydrogen-xhigh\\tGemini 4 Hydrogen (XHigh)')
    }
  `)
  const bin = join(directory, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' "$@"\n`)
  chmodSync(bin, 0o755)
  return {
    bin, directory, started, received: () => JSON.parse(readFileSync(received, 'utf8')),
    mode: (value) => writeFileSync(control, value),
    calls: () => existsSync(calls) ? readFileSync(calls, 'utf8').trim().split('\n') : [],
  }
}

for (const value of [undefined, '1', 'false']) {
  test(`discovery disables child updates without changing caller env (${value ?? 'unset'})`, async (t) => {
    const f = fixture(t)
    const env = { ...process.env, DISCOVERY_TEST_MARKER: 'inherited' }
    delete env.AGY_CLI_DISABLE_AUTO_UPDATE
    if (value !== undefined) env.AGY_CLI_DISABLE_AUTO_UPDATE = value
    const before = { ...env }
    Object.freeze(env)

    const models = await discoverModels(f.bin, { env })

    assert.deepEqual(f.received(), { args: ['models'], autoUpdate: 'true', marker: 'inherited' })
    assert.deepEqual(models, [
      { id: 'gemini-4-neon-xhigh', name: 'Gemini 4 Neon (XHigh)', default: false, efforts: ['medium', 'xhigh'], default_effort: 'xhigh' },
      { id: 'gemini-4-neon-medium', name: 'Gemini 4 Neon (Medium)', default: false, efforts: ['medium', 'xhigh'], default_effort: 'medium' },
      { id: 'gemini-4-hydrogen-max', name: 'Gemini 4 Hydrogen (Max)', default: false, efforts: ['xhigh', 'max'], default_effort: 'max' },
      { id: 'gemini-4-hydrogen-xhigh', name: 'Gemini 4 Hydrogen (XHigh)', default: false, efforts: ['xhigh', 'max'], default_effort: 'xhigh' },
    ])
    assert.deepEqual(env, before)
  })
}

test('discovery leaves process.env unchanged when no env is supplied', async (t) => {
  const f = fixture(t)
  const original = process.env.AGY_CLI_DISABLE_AUTO_UPDATE
  t.after(() => {
    if (original === undefined) delete process.env.AGY_CLI_DISABLE_AUTO_UPDATE
    else process.env.AGY_CLI_DISABLE_AUTO_UPDATE = original
  })
  process.env.AGY_CLI_DISABLE_AUTO_UPDATE = '1'
  const before = { ...process.env }

  await discoverModels(f.bin)

  assert.equal(f.received().autoUpdate, 'true')
  assert.deepEqual({ ...process.env }, before)
})

test('a silent failure reports its exit code even after writing partial stdout', async (t) => {
  const { bin } = fixture(t, 'silent-exit')
  await assert.rejects(discoverModels(bin), /agy models.*exit code 17/)
})

test('an exit failure includes a bounded, single-line stderr excerpt', async (t) => {
  const { bin } = fixture(t, 'stderr')
  const key = 'fixture-gemini-key'
  await assert.rejects(discoverModels(bin, { env: { ...process.env, GEMINI_API_KEY: key } }), (err) => {
    assert.match(err.message, /exit code 18.*stderr:.*network unavailable/)
    assert.doesNotMatch(err.message, /[\r\n\x1b]|discard this prefix|fixture-gemini-key/)
    assert.ok(err.message.length < 300, `diagnostic length: ${err.message.length}`)
    return true
  })
})

test('a process ended by a signal reports the signal', async (t) => {
  const { bin } = fixture(t, 'signal')
  await assert.rejects(discoverModels(bin), /agy models.*signal SIGTERM/)
})

test('exceeding the subprocess output limit is distinct from a sign-in timeout', async (t) => {
  const { bin } = fixture(t, 'overflow')
  await assert.rejects(discoverModels(bin), (err) => {
    assert.equal(err.code, 'ERR_CHILD_PROCESS_STDIO_MAXBUFFER')
    assert.match(err.message, /^agy models failed \(ERR_CHILD_PROCESS_STDIO_MAXBUFFER\)/)
    assert.ok(err.message.length < 300)
    return true
  })
})

test('a Windows-style killed child reports a sign-in timeout', async (t) => {
  const execFile = childProcess.execFile
  childProcess.execFile = (_bin, _args, _options, callback) => {
    callback(Object.assign(new Error('Command failed'), { killed: true, signal: null, code: 1 }))
  }
  syncBuiltinESMExports()
  t.after(() => {
    childProcess.execFile = execFile
    syncBuiltinESMExports()
  })
  const { discoverModels: discover } = await import('../lib/models.js?windows-timeout')
  await assert.rejects(discover('agy'), { code: SIGNIN_TIMEOUT })
})

async function waitForProbeExit(started) {
  const pid = Number(readFileSync(started, 'utf8'))
  await until('probe subprocess exits', () => {
    try {
      process.kill(pid, 0)
      return false
    } catch (err) {
      if (err.code !== 'ESRCH') throw err
      return true
    }
  }, 1000)
}

test('a deadline stops a CLI that ignores SIGTERM and retains stderr', async (t) => {
  const { bin, started } = fixture(t, 'hang')
  await assert.rejects(discoverModels(bin, { timeout: 1000 }), {
    code: SIGNIN_TIMEOUT,
    message: /did not answer within 1 s.*sign-in may have expired.*stderr: waiting for sign-in service/,
  })
  await waitForProbeExit(started)
})

test('caller cancellation is distinct from a sign-in timeout', async (t) => {
  const { bin, started } = fixture(t, 'hang')
  const controller = new AbortController()
  const aborted = assert.rejects(discoverModels(bin, { signal: controller.signal }), { name: 'AbortError' })
  await until('model subprocess started', () => existsSync(started))
  controller.abort()
  await aborted
  await waitForProbeExit(started)
})

function runtimeFixture(t, mode, options = {}) {
  const f = fixture(t, mode)
  const toRuntime = new PassThrough()
  const toNode = new PassThrough()
  const client = Duplex.from({ readable: toRuntime, writable: toNode })
  const server = Duplex.from({ readable: toNode, writable: toRuntime })
  const events = new EventEmitter()
  const hello = once(events, 'hello')
  let advertised = []
  const peer = new Peer(server, {
    onRequest(method) {
      assert.equal(method, 'runtime.hello')
      events.emit('hello')
      return { protocol: 1, hub: false }
    },
    onEvent(event, params) {
      if (event !== 'runtime.launchers') return
      advertised = params.launchers[0].models.map((model) => model.id)
      events.emit(`models:${advertised[0]}`)
    },
  })
  const failures = []
  const runtime = createAgyRuntime({
    home: f.directory, agyDir: f.directory, agyBin: f.bin, personadBin: '/missing', env: { HOME: f.directory },
    connect() {
      queueMicrotask(() => client.emit('connect'))
      return client
    },
    log(message) {
      if (!message.startsWith('agy model discovery error:')) return
      failures.push(message)
      events.emit('failure', message)
    },
    ...options,
  })
  t.after(async () => { await runtime.stop(); peer.close() })
  runtime.start()
  return {
    ...f, hello, failures, events, advertised: () => advertised,
    list: (params = {}) => peer.call('launchers.models', params),
  }
}

test('failed refreshes preserve the last good models and concurrent refreshes share a probe', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 10_000 })
  const f = runtimeFixture(t, 'good', { catalogTtlMs: 100 })
  await f.hello
  const initial = await f.list()
  assert.equal(initial.models.length, 4)

  f.mode('silent-exit')
  t.mock.timers.tick(100)
  assert.deepEqual(await f.list(), initial, 'past the TTL the last good models answer at once')
  await until('the background refresh fails', () => f.failures.length === 1)
  assert.deepEqual(await f.list(), initial, 'a failed background refresh keeps the last good models')
  assert.deepEqual(f.calls(), ['good', 'silent-exit'])
  assert.deepEqual(f.advertised(), initial.models.map((model) => model.id))

  await Promise.all([
    assert.rejects(f.list({ refresh: true }), /exit code 17/),
    assert.rejects(f.list({ refresh: true }), /exit code 17/),
  ])
  assert.deepEqual(f.calls(), ['good', 'silent-exit', 'silent-exit'])
  assert.equal(f.failures.length, 1)

  f.mode('empty')
  await assert.rejects(f.list({ refresh: true }), /returned no models/)
  assert.deepEqual(await f.list(), initial)
  assert.equal(f.failures.length, 2)

  f.mode('recovered')
  const refreshed = await f.list({ refresh: true })
  assert.deepEqual(refreshed.models.map((model) => model.id), ['recovered-high'])
  assert.deepEqual(await f.list(), refreshed)
  f.mode('empty')
  await assert.rejects(f.list({ refresh: true }), /returned no models/)
  assert.equal(f.failures.length, 3, 'a successful probe resets log suppression')
})

test('automatic retries back off to a ceiling and resume their normal cadence after recovery', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: 10_000 })
  const f = runtimeFixture(t, 'silent-exit', { catalogEveryMs: 100, catalogMaxMs: 300 })
  await f.hello
  await assert.rejects(f.list(), /exit code 17/)

  f.mode('stderr')
  t.mock.timers.tick(199)
  await assert.rejects(f.list(), /exit code 17/)
  assert.deepEqual(f.calls(), ['silent-exit'])
  const secondFailure = once(f.events, 'failure')
  t.mock.timers.tick(1)
  assert.match((await secondFailure)[0], /exit code 18/)
  await setImmediate()

  f.mode('recovered')
  t.mock.timers.tick(299)
  await assert.rejects(f.list(), /exit code 18/)
  assert.deepEqual(f.calls(), ['silent-exit', 'stderr'])
  const recovered = once(f.events, 'models:recovered-high')
  t.mock.timers.tick(1)
  await recovered
  await setImmediate()
  assert.deepEqual(f.advertised(), ['recovered-high'])

  f.mode('good')
  t.mock.timers.tick(99)
  assert.deepEqual(f.calls(), ['silent-exit', 'stderr', 'recovered'])
  const good = once(f.events, 'models:gemini-4-neon-xhigh')
  t.mock.timers.tick(1)
  await good
  assert.deepEqual(f.calls(), ['silent-exit', 'stderr', 'recovered', 'good'])
})

test('an expired catalog answers at once while discovery refreshes it in the background (#35382)', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 10_000 })
  const f = runtimeFixture(t, 'good', { catalogTtlMs: 100, modelsTimeoutMs: 2000 })
  await f.hello
  const initial = await f.list()

  f.mode('hang')
  t.mock.timers.tick(100)
  const begun = performance.now()
  assert.deepEqual(await f.list(), initial)
  assert.ok(performance.now() - begun < 1000, 'the first lookup past the TTL must not wait for agy models')
  await until('the background discovery started', () => existsSync(f.started))
  assert.deepEqual(await f.list(), initial, 'lookups while the refresh runs keep answering the last good models')
  assert.deepEqual(f.calls(), ['good', 'hang'])

  await until('the background discovery times out', () => f.failures.length === 1, 4000)
  assert.deepEqual(await f.list(), initial, 'a failed background refresh keeps the last good models')
  assert.deepEqual(f.calls(), ['good', 'hang'], 'the failure backs off instead of starting another discovery')
  await waitForProbeExit(f.started)
})

test('a failed channel probe serves its own last good catalog', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 10_000 })
  const f = runtimeFixture(t, 'good', { catalogTtlMs: 100 })
  await f.hello
  const native = await f.list()
  const control = join(f.directory, 'channel-mode')
  const channel = { id: 'other', env: { DISCOVERY_TEST_CONTROL: control } }

  writeFileSync(control, 'silent-exit')
  await assert.rejects(f.list({ channel }), /exit code 17/)
  assert.deepEqual(await f.list(), native)

  writeFileSync(control, 'recovered')
  const channelGood = await f.list({ channel, refresh: true })
  assert.deepEqual(channelGood.models.map((model) => model.id), ['recovered-high'])
  t.mock.timers.tick(100)
  writeFileSync(control, 'silent-exit')
  assert.deepEqual(await f.list({ channel }), channelGood)
  assert.deepEqual(f.advertised(), native.models.map((model) => model.id))
})

test('cached native models still require an available proxy during discovery backoff', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 10_000 })
  let available = true
  const nativeProxy = {
    check() {
      if (!available) throw new Error('The configured native AGY proxy is unavailable.')
    },
    command: (bin, args, env) => ({ bin, args, env }),
  }
  const f = runtimeFixture(t, 'good', { catalogTtlMs: 100, nativeProxy })
  await f.hello
  const initial = await f.list()

  f.mode('silent-exit')
  t.mock.timers.tick(100)
  assert.deepEqual(await f.list(), initial)
  await until('the background refresh fails', () => f.failures.length === 1)

  available = false
  await assert.rejects(f.list(), /configured native AGY proxy is unavailable/)
  available = true
  assert.deepEqual(await f.list(), initial)
  assert.deepEqual(f.calls(), ['good', 'silent-exit'])
})

test('a long Google sign-in stderr preserves sign-in detection across tail truncation', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-signin-stderr-'))
  t.after(() => rmSync(directory, { recursive: true, force: true }))
  const script = join(directory, 'models.mjs')
  const url = `https://accounts.google.com/o/oauth2/v2/auth?client_id=${'a'.repeat(160)}&continue=https://developers.google.com/gemini-code-assist/auth/auth_success_gemini&sarp=1&scc=1&flowName=GlifWebSignIn`
  writeFileSync(script, `process.stderr.write(${JSON.stringify(`Please sign in at ${url}\n`)}); process.exit(1)\n`)
  const bin = join(directory, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${script}' "$@"\n`)
  chmodSync(bin, 0o755)

  await assert.rejects(discoverModels(bin), (err) => {
    assert.equal(err.authRequired, true)
    assert.match(err.message, /agy models failed \(exit code 1\): sign-in required; stderr: …/)
    assert.match(err.message, /flowName=GlifWebSignIn/)
    return true
  })
})

test('a long refresh-token expiry stderr preserves sign-in detection across tail truncation', async (t) => {
  const directory = mkdtempSync(join(tmpdir(), 'agy-signin-refresh-stderr-'))
  t.after(() => rmSync(directory, { recursive: true, force: true }))
  const script = join(directory, 'models.mjs')
  const detail = `invalid refresh token: ${'x'.repeat(220)}`
  writeFileSync(script, `process.stderr.write(${JSON.stringify(`${detail}\n`)}); process.exit(1)\n`)
  const bin = join(directory, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${script}' "$@"\n`)
  chmodSync(bin, 0o755)

  await assert.rejects(discoverModels(bin), (err) => {
    assert.equal(err.authRequired, true)
    assert.match(err.message, /agy models failed \(exit code 1\): sign-in required; stderr: …/)
    return true
  })
})

function acpFallbackFixture(t, { modelsMode = 'eligibility', acpModels = [{ modelId: 'gemini-4-neon-xhigh', name: 'Gemini 4 Neon (XHigh)' }, { modelId: 'gemini-4-hydrogen-high', name: 'Gemini 4 Hydrogen (High)' }], ...options } = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-acp-fallback-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const control = join(dir, 'mode')
  writeFileSync(control, modelsMode)
  const fake = join(dir, 'agy.mjs')
  writeFileSync(fake, `
    import { readFileSync } from 'node:fs'
    import { createInterface } from 'node:readline'
    const args = process.argv.slice(2)
    if (args[0] === 'models') {
      const mode = readFileSync(${JSON.stringify(control)}, 'utf8')
      if (mode === 'eligibility') {
        console.error('Error: Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently available in your location.')
        process.exit(1)
      }
      if (mode === 'eof') {
        console.error('EOF')
        process.exit(1)
      }
      if (mode === 'signed-out') {
        console.error('Please sign in to continue')
        process.exit(1)
      }
      if (mode === 'auth-required') {
        console.error('Authentication required')
        process.exit(1)
      }
      if (mode === 'unauthenticated') {
        console.error('401 UNAUTHENTICATED')
        process.exit(1)
      }
      if (mode === 'unauthenticated-long') {
        console.error('401 UNAUTHENTICATED: ' + 'x'.repeat(220))
        process.exit(1)
      }
      if (mode === 'recovered') {
        console.log('recovered-high\\tRecovered Model')
        process.exit(0)
      }
      console.log('gemini-4-neon-xhigh\\tGemini 4 Neon (XHigh)')
      process.exit(0)
    }
    if (args[0] === 'acp') {
      const rl = createInterface({ input: process.stdin })
      const send = (msg) => process.stdout.write(JSON.stringify(msg) + '\\n')
      rl.on('line', (line) => {
        const req = JSON.parse(line)
        if (req.method === 'initialize') {
          send({ jsonrpc: '2.0', id: req.id, result: { protocolVersion: 1, agentInfo: { name: 'agy', version: '1.6.1' }, authMethods: [{ id: 'oauth-personal' }] } })
        } else if (req.method === 'session/new') {
          send({ jsonrpc: '2.0', id: req.id, result: { sessionId: '11111111-2222-3333-4444-555555555555', models: { currentModelId: 'gemini-4-neon-xhigh', availableModels: ${JSON.stringify(acpModels)} } } })
        } else if (req.method === 'session/list') {
          send({ jsonrpc: '2.0', id: req.id, result: { sessions: [] } })
        } else {
          send({ jsonrpc: '2.0', id: req.id, result: {} })
        }
      })
    }
  `)
  const bin = join(dir, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' "$@"\n`)
  chmodSync(bin, 0o755)
  const toRuntime = new PassThrough()
  const toNode = new PassThrough()
  const client = Duplex.from({ readable: toRuntime, writable: toNode })
  const server = Duplex.from({ readable: toNode, writable: toRuntime })
  const events = new EventEmitter()
  const hello = once(events, 'hello')
  const peer = new Peer(server, {
    onRequest(method) {
      assert.equal(method, 'runtime.hello')
      events.emit('hello')
      return { protocol: 1, hub: false }
    },
    onEvent() {},
  })
  const runtime = createAgyRuntime({
    home: dir, agyDir: dir, agyBin: bin, personadBin: '/missing', env: { HOME: dir },
    connect() {
      queueMicrotask(() => client.emit('connect'))
      return client
    },
    log() {},
    ...options,
  })
  t.after(async () => { await runtime.stop(); peer.close() })
  runtime.start()
  return {
    dir, hello, peer, runtime,
    mode: (v) => writeFileSync(control, v),
    list: (params = {}) => peer.call('launchers.models', params),
  }
}

test('eligibility failure falls back to live ACP worker models on normal and refresh calls', { timeout: 5000 }, async (t) => {
  const f = acpFallbackFixture(t, { modelsMode: 'eligibility' })
  await f.hello
  const started = await f.peer.call('session.start', { cwd: f.dir })
  assert.ok(started.session.session_id)

  const normal = await f.list()
  assert.deepEqual(normal.models.map((m) => m.id), ['gemini-4-neon-xhigh', 'gemini-4-hydrogen-high'])

  const refreshed = await f.list({ refresh: true })
  assert.deepEqual(refreshed.models.map((m) => m.id), ['gemini-4-neon-xhigh', 'gemini-4-hydrogen-high'])

  f.mode('eof')
  const eofRefreshed = await f.list({ refresh: true })
  assert.deepEqual(eofRefreshed.models.map((m) => m.id), ['gemini-4-neon-xhigh', 'gemini-4-hydrogen-high'])
})

test('eligibility failure during backoff falls back to live ACP worker models even when catalog is empty', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['Date'], now: 10_000 })
  const f = acpFallbackFixture(t, { modelsMode: 'eligibility', catalogEveryMs: 1000, catalogMaxMs: 60_000 })
  await f.hello
  await assert.rejects(f.list(), /Eligibility check failed/)

  const acp = f.runtime._debugAcp()
  acp.ready = true
  acp.proc = { pid: 12345 }
  acp.availableModels = [{ modelId: 'gemini-4-neon-xhigh', name: 'Gemini 4 Neon (XHigh)' }]
  t.after(() => { acp.ready = false; acp.proc = null; acp.availableModels = null })

  const duringBackoff = await f.list()
  assert.deepEqual(duringBackoff.models.map((m) => m.id), ['gemini-4-neon-xhigh'])

  const refreshed = await f.list({ refresh: true })
  assert.deepEqual(refreshed.models.map((m) => m.id), ['gemini-4-neon-xhigh'])
})

test('signed-out failure still rejects even when a live ACP worker has availableModels', { timeout: 5000 }, async (t) => {
  const f = acpFallbackFixture(t, { modelsMode: 'signed-out' })
  await f.hello
  await f.peer.call('session.start', { cwd: f.dir })

  await assert.rejects(f.list({ refresh: true }), /Please sign in/)
})

test('eligibility failure without live ACP worker or catalog still rejects cleanly', { timeout: 5000 }, async (t) => {
  const f = acpFallbackFixture(t, { modelsMode: 'eligibility' })
  await f.hello

  await assert.rejects(f.list(), /Eligibility check failed/)
  await assert.rejects(f.list({ refresh: true }), /Eligibility check failed/)
})

test('ACP fallback still enforces required native proxy check', { timeout: 5000 }, async (t) => {
  let available = true
  const nativeProxy = {
    check() {
      if (!available) throw new Error('The configured native AGY proxy is unavailable.')
    },
    command: (bin, args, env) => ({ bin, args, env }),
  }
  const f = acpFallbackFixture(t, { modelsMode: 'eligibility', nativeProxy })
  await f.hello
  await f.peer.call('session.start', { cwd: f.dir })
  available = false
  await assert.rejects(f.list({ refresh: true }), /configured native AGY proxy is unavailable/)
  available = true
  const recovered = await f.list({ refresh: true })
  assert.deepEqual(recovered.models.map((m) => m.id), ['gemini-4-neon-xhigh', 'gemini-4-hydrogen-high'])
})

test('latched sign-out and auth errors never fall back to a live ACP worker', { timeout: 5000 }, async (t) => {
  const f = acpFallbackFixture(t, { modelsMode: 'auth-required' })
  await f.hello
  await f.peer.call('session.start', { cwd: f.dir })

  await assert.rejects(f.list({ refresh: true }), /Authentication required/)
  f.mode('unauthenticated')
  await assert.rejects(f.list({ refresh: true }), /401 UNAUTHENTICATED/)
  f.mode('eof')
  await assert.rejects(f.list({ refresh: true }), /EOF/, 'a later EOF must not mask a latched sign-out')
})

test('ACP fallback revalidates worker after async proxy check and ignores invalid/superseded workers', { timeout: 5000 }, async (t) => {
  let onCheck = () => {}
  const nativeProxy = {
    async check() { await onCheck() },
    command: (bin, args, env) => ({ bin, args, env }),
  }
  const f = acpFallbackFixture(t, { modelsMode: 'eligibility', nativeProxy })
  await f.hello
  await f.peer.call('session.start', { cwd: f.dir })
  const acp = f.runtime._debugAcp()
  const orig = acp.availableModels
  const origGen = acp.binaryGen
  const origSpec = acp.channelSpec

  // Invalid entries without id must not produce an empty catalog.
  acp.availableModels = [{ name: 'missing id' }]
  await assert.rejects(f.list({ refresh: true }), /Eligibility check failed/)
  acp.availableModels = orig

  // Superseded binary generation must not be used.
  acp.binaryGen = origGen - 1
  await assert.rejects(f.list({ refresh: true }), /Eligibility check failed/)
  acp.binaryGen = origGen

  // Spoofed non-native channelSpec must not be used.
  acp.channelSpec = { ...origSpec, env: { PERSONA_AGY_MODEL_PROVIDER: 'gemini' } }
  await assert.rejects(f.list({ refresh: true }), /Eligibility check failed/)
  acp.channelSpec = origSpec

  // Worker invalidated during the fallback's proxy check (2nd check; 1st is inside discoverModels).
  let checks = 0
  onCheck = () => { if (++checks === 2) { acp.availableModels = null; acp.ready = false } }
  await assert.rejects(f.list({ refresh: true }), /Eligibility check failed/)
  assert.equal(checks, 2)
  acp.availableModels = orig
  acp.ready = true
  onCheck = () => {}

  // Worker pending sign-in replacement (acp.troubled) must not be used.
  acp.troubled = acp.sequence
  await assert.rejects(f.list({ refresh: true }), /Eligibility check failed/)
  acp.troubled = undefined
})

test('truncated 401 UNAUTHENTICATED and ACP-only cache after sign-out never mask sign-out', { timeout: 5000 }, async (t) => {
  const f = acpFallbackFixture(t, { modelsMode: 'eligibility' })
  await f.hello
  await f.peer.call('session.start', { cwd: f.dir })
  // Populate ACP-only catalog (state.at stays unset).
  assert.equal((await f.list()).models.length, 2)

  f.mode('unauthenticated-long')
  await assert.rejects(f.list({ refresh: true }), /sign-in required/i)
  f.mode('eof')
  await assert.rejects(f.list({ refresh: true }), /EOF/, 'EOF after truncated 401 must not fall back')
  await assert.rejects(f.list(), /EOF|sign-in/i, 'ACP-only cache must not be reused after latched sign-out')
})

test('failed discovery does not trigger recycleForModel worker replacement', { timeout: 5000 }, async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-recycle-strict-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const fake = join(dir, 'agy.mjs')
  const pids = join(dir, 'pids')
  const modelCalls = join(dir, 'model-calls')
  writeFileSync(fake, `
    import { appendFileSync } from 'node:fs'
    import { createInterface } from 'node:readline'
    const args = process.argv.slice(2)
    if (args[0] === 'models') {
      appendFileSync(${JSON.stringify(modelCalls)}, '1\\n')
      console.error('Error: Eligibility check failed: Your current account is not eligible for Antigravity, because it is not currently available in your location.')
      process.exit(1)
    }
    if (args[0] === 'acp') {
      appendFileSync(${JSON.stringify(pids)}, process.pid + '\\n')
      const rl = createInterface({ input: process.stdin })
      const send = (msg) => process.stdout.write(JSON.stringify(msg) + '\\n')
      rl.on('line', (line) => {
        const req = JSON.parse(line)
        if (req.method === 'initialize') {
          send({ jsonrpc: '2.0', id: req.id, result: { protocolVersion: 1, agentInfo: { name: 'agy', version: '1.6.1' }, authMethods: [{ id: 'oauth-personal' }] } })
        } else if (req.method === 'session/new') {
          send({ jsonrpc: '2.0', id: req.id, result: { sessionId: '11111111-2222-3333-4444-555555555555', models: { currentModelId: 'gemini-4-neon-xhigh', availableModels: [{ modelId: 'gemini-4-neon-xhigh', name: 'Gemini 4 Neon (XHigh)' }] } } })
        } else if (req.method === 'session/set_model') {
          send({ jsonrpc: '2.0', id: req.id, error: { code: -32000, message: 'Unknown model ID: ' + req.params.modelId } })
        } else if (req.method === 'session/list') {
          send({ jsonrpc: '2.0', id: req.id, result: { sessions: [] } })
        } else {
          send({ jsonrpc: '2.0', id: req.id, result: {} })
        }
      })
    }
  `)
  const bin = join(dir, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' "$@"\n`)
  chmodSync(bin, 0o755)
  const toRuntime = new PassThrough()
  const toNode = new PassThrough()
  const client = Duplex.from({ readable: toRuntime, writable: toNode })
  const server = Duplex.from({ readable: toNode, writable: toRuntime })
  const events = new EventEmitter()
  const hello = once(events, 'hello')
  const peer = new Peer(server, {
    onRequest(method) {
      assert.equal(method, 'runtime.hello')
      events.emit('hello')
      return { protocol: 1, hub: false }
    },
    onEvent() {},
  })
  const runtime = createAgyRuntime({
    home: dir, agyDir: dir, agyBin: bin, personadBin: '/missing', env: { HOME: dir },
    connect() {
      queueMicrotask(() => client.emit('connect'))
      return client
    },
    log() {},
  })
  t.after(async () => { await runtime.stop(); peer.close() })
  runtime.start()
  await hello
  await assert.rejects(peer.call('launchers.models', {}), /Eligibility check failed/)
  const callsBeforeBusy = readFileSync(modelCalls, 'utf8').trim().split('\n').length
  const other = mkdtempSync(join(tmpdir(), 'agy-recycle-other-'))
  t.after(() => rmSync(other, { recursive: true, force: true }))
  // Keep the idle default worker holding a permission request (separate from the cwd: other worker)
  // so target acpBusy(target, 1) stays false while global turnsBusy() is true.
  const idleDefault = runtime._debugAcp()
  idleDefault.permissionRequests = 1
  t.after(() => { idleDefault.permissionRequests = 0 })
  await assert.rejects(peer.call('session.start', { cwd: other, model: 'gemini-4-neon-xhigh' }), /Unknown model ID/)
  const spawned = readFileSync(pids, 'utf8').trim().split('\n')
  assert.equal(spawned.length, 1, 'deferred ACP-only catalog must not trigger recycleForModel replacement')
  const callsAfterBusy = existsSync(modelCalls) ? readFileSync(modelCalls, 'utf8').trim().split('\n').length : 0
  assert.equal(callsAfterBusy, callsBeforeBusy, 'strict discovery must defer agy models while turnsBusy() is true')

  // Even once global turnsBusy() clears, strict discovery refuses ACP fallback and does not replace the worker.
  idleDefault.permissionRequests = 0
  await assert.rejects(peer.call('session.start', { cwd: other, model: 'gemini-4-neon-xhigh' }), /Unknown model ID/)
  assert.equal(readFileSync(pids, 'utf8').trim().split('\n').length, 1, 'strict discovery fallback failure must not replace the ACP worker')
  const callsAfterIdle = existsSync(modelCalls) ? readFileSync(modelCalls, 'utf8').trim().split('\n').length : 0
  assert.ok(callsAfterIdle > callsAfterBusy, 'idle strict discovery must run agy models once turnsBusy() clears')
})

test('ACP-only replacement catalog never reuses prior CLI timestamp after sign-out or concurrent proxy check', { timeout: 5000 }, async (t) => {
  let holdCheck = null
  const nativeProxy = {
    async check() { if (holdCheck) await holdCheck },
    command: (bin, args, env) => ({ bin, args, env }),
  }
  const f = acpFallbackFixture(t, { modelsMode: 'good', nativeProxy })
  await f.hello
  assert.deepEqual((await f.list()).models.map((m) => m.id), ['gemini-4-neon-xhigh'])

  // Start a session whose ACP worker advertises a different model; make discovery fail eligibility so ACP replaces catalog.
  await f.peer.call('session.start', { cwd: f.dir })
  f.mode('eligibility')
  const replaced = await f.list({ refresh: true })
  assert.deepEqual(replaced.models.map((m) => m.id), ['gemini-4-neon-xhigh', 'gemini-4-hydrogen-high'])

  // Sign out while an unforced lookup is suspended inside proxy.check(); the resumed lookup must reject.
  let releaseCheck
  holdCheck = new Promise((r) => { releaseCheck = r })
  const pending = f.list()
  await new Promise((r) => setTimeout(r, 30))
  holdCheck = null
  f.mode('unauthenticated-long')
  await assert.rejects(f.list({ refresh: true }), /sign-in required/i)
  releaseCheck()
  await assert.rejects(pending, /sign-in required/i)
  await assert.rejects(f.list(), /sign-in required/i, 'ACP-only replacement catalog must not reuse prior CLI timestamp after sign-out')
})

test('unforced models() invalidates cached catalog when credential stamp switches before any worker exists', { timeout: 5000 }, async (t) => {
  let stamp = 'account:alpha'
  const f = acpFallbackFixture(t, {
    modelsMode: 'good',
    readCredentialStamp: async () => stamp,
  })
  await f.hello
  assert.deepEqual((await f.list()).models.map((m) => m.id), ['gemini-4-neon-xhigh'])

  // Switch account stamp with no running ACP workers and change CLI catalog to account B's models.
  stamp = 'account:beta'
  f.mode('recovered')
  const switched = await f.list()
  assert.deepEqual(switched.models.map((m) => m.id), ['recovered-high'], 'unforced models() must not return prior account catalog after stamp switch')

  // Even when a live ACP worker was spawned under account B, switching to account C with eligibility failure
  // must not leak account B's ACP worker catalog to account C.
  await f.peer.call('session.start', { cwd: f.dir })
  stamp = 'account:gamma'
  f.mode('eligibility')
  await assert.rejects(f.list(), /Eligibility check failed/, 'old-account ACP worker must not answer for switched account')
})

test('account switch during fallback proxy check or after unavailable stamp never leaks prior models', { timeout: 5000 }, async (t) => {
  let stamp = null
  let holdCheck = null
  const nativeProxy = {
    async check() { if (holdCheck) await holdCheck },
    command: (bin, args, env) => ({ bin, args, env }),
  }
  const f = acpFallbackFixture(t, {
    modelsMode: 'good',
    nativeProxy,
    readCredentialStamp: async () => stamp,
  })
  await f.hello
  // Catalog discovered while stamp is unavailable (null) must be invalidated once a known account stamp appears.
  assert.deepEqual((await f.list()).models.map((m) => m.id), ['gemini-4-neon-xhigh'])
  stamp = 'account:alpha'
  f.mode('recovered')
  assert.deepEqual((await f.list()).models.map((m) => m.id), ['recovered-high'])

  // Start ACP worker on account:alpha, then trigger eligibility fallback paused inside proxy.check() and switch to account:beta.
  await f.peer.call('session.start', { cwd: f.dir })
  f.mode('eligibility')
  let releaseCheck
  holdCheck = new Promise((r) => { releaseCheck = r })
  const pending = f.list({ refresh: true })
  await new Promise((r) => setTimeout(r, 150))
  stamp = 'account:beta'
  holdCheck = null
  releaseCheck()
  await assert.rejects(pending, /Eligibility check failed/, 'switching account during fallback proxy.check() must not return prior account ACP models')

  // Temporary unavailable stamp (null), a second 401 on "none", or unreadable keychain:cdat: must NOT clear signedOut for same account.
  stamp = 'account:alpha'
  f.mode('unauthenticated')
  await assert.rejects(f.list({ refresh: true }), /401|sign-in/i)
  stamp = 'none'
  f.mode('unauthenticated')
  await assert.rejects(f.list({ refresh: true }), /401|sign-in/i)
  stamp = 'keychain:cdat:20261201000000Z'
  f.mode('eof')
  await assert.rejects(f.list(), /EOF/)
  stamp = 'account:alpha'
  await assert.rejects(f.list(), /EOF|sign-in/i, 'none 401 or unreadable keychain date stamp must not clear signedOut for same account')
})
