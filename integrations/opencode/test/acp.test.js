import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { PassThrough } from 'node:stream'
import { mkdtempSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { OpencodeAcpClient, acpArgsFor, opencodeCliMajor, opencodeCliMajorOf, privateAcpArgs } from '../lib/acp.js'

function makeFakeChild() {
  const child = new EventEmitter()
  child.pid = Math.floor(Math.random() * 10000) + 1000
  child.exitCode = null
  child.killed = false
  child.stdin = new PassThrough()
  child.stdout = new PassThrough()
  child.stderr = new PassThrough()
  child.written = []
  const origWrite = child.stdin.write.bind(child.stdin)
  child.stdin.write = (chunk, ...rest) => {
    child.written.push(String(chunk))
    return origWrite(chunk, ...rest)
  }
  child.kills = []
  child.kill = (sig) => {
    child.kills.push(sig)
    child.killed = true
    if (child.exitCode === null) {
      child.exitCode = 1
      queueMicrotask(() => child.emit('exit', 1, sig || null))
    }
    return true
  }
  return child
}

test('OpencodeAcpClient drops stale permission replies across process exit/restart without unhandled rejection', async () => {
  const children = []
  let resolvePerm
  const client = new OpencodeAcpClient({
    spawn: () => {
      const c = makeFakeChild()
      children.push(c)
      // Auto-answer initialize
      c.stdin.on('data', (buf) => {
        for (const line of String(buf).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'initialize') {
            c.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
          }
        }
      })
      return c
    },
    onPermissionRequest: () => new Promise((r) => { resolvePerm = r }),
  })

  await client.ensureStarted()
  const child1 = children[0]

  // Child 1 sends a permission request; while pending, child 1 exits and child 2 starts.
  child1.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: 99, method: 'session/request_permission', params: { sessionId: 's1' } })}\n`)
  await new Promise((r) => setTimeout(r, 10))
  assert.ok(resolvePerm, 'permission handler called')

  child1.exitCode = 1
  child1.stdin.destroy()
  child1.emit('exit', 1, null)

  await client.ensureStarted()
  const child2 = children[1]
  const child2WritesBefore = child2.written.length
  // A late exit/error/stdout from the old generation cannot clear or poison
  // the replacement, including an in-flight request on that replacement.
  const pending = client._callRaw('session/new', { cwd: '/w' }, 500)
  const request = JSON.parse(child2.written.at(-1))
  child1.emit('exit', 1, null)
  child1.emit('error', new Error('late old error'))
  child1.stdout.write(JSON.stringify({ id: request.id, result: { sessionId: 'forged' } }) + '\n')
  assert.equal(client.proc, child2)
  child2.stdout.write(JSON.stringify({ id: request.id, result: { sessionId: 'new-owner' } }) + '\n')
  assert.equal((await pending).sessionId, 'new-owner')

  // Resolving the old permission request must NOT throw unhandled rejection and must NOT write to child2!
  resolvePerm({ outcome: { outcome: 'selected', optionId: 'once' } })
  await new Promise((r) => setTimeout(r, 20))
  assert.equal(child2.written.length, child2WritesBefore + 1, 'only the replacement request is written, never the stale permission reply')

  await client.stop()
})

test('OpencodeAcpClient handles stdin EPIPE error without crashing and cleans up orphan child on initialize timeout', async () => {
  const children = []
  let answerInit = true
  const client = new OpencodeAcpClient({
    spawn: () => {
      const c = makeFakeChild()
      children.push(c)
      c.stdin.on('data', (buf) => {
        for (const line of String(buf).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'initialize' && answerInit) {
            c.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
          }
        }
      })
      return c
    },
  })

  // 1. Initialize timeout must terminate child and clear this.proc.
  answerInit = false
  await assert.rejects(client.ensureStarted(50), /timed out/)
  assert.equal(children.length, 1)
  assert.ok(children[0].kills.includes('SIGTERM'), 'orphan child killed on initialize failure')
  assert.equal(client.proc, null)

  // 2. Subsequent start succeeds; stdin EPIPE fails pending RPC without uncaught error.
  answerInit = true
  await client.ensureStarted(500)
  const child2 = children[1]
  const pendingRpc = client.call('session/new', { cwd: '/w' }, 5000)
  await new Promise((r) => setTimeout(r, 10))
  child2.stdin.emit('error', Object.assign(new Error('write EPIPE'), { code: 'EPIPE' }))
  await assert.rejects(pendingRpc, /stdin error.*EPIPE/)
  assert.equal(client.proc, null)
  assert.ok(child2.kills.includes('SIGTERM'))

  await client.stop()
})

test('privateAcpArgs strips short -p port flags and --no-mdns= forms', () => {
  const input = ['acp', '-p', '4096', '-p8080', '--no-mdns=false', '--mdns=true', '--model', 'x']
  const copy = [...input]
  assert.deepEqual(privateAcpArgs(input), [
    'acp', '--model', 'x', '--port', '0', '--hostname', '127.0.0.1', '--no-mdns',
  ])
  assert.deepEqual(input, copy)
})

test('OpencodeAcpClient preserves --cwd= flag and settles stopChild immediately after signal exit', async () => {
  const spawned = []
  const client = new OpencodeAcpClient({
    cwd: '/fallback/cwd',
    args: ['acp', '--cwd=/explicit/cwd'],
    spawn: (bin, args) => {
      const c = makeFakeChild()
      c.signalCode = null
      spawned.push({ bin, args, child: c })
      c.stdin.on('data', (buf) => {
        for (const line of String(buf).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'initialize') {
            c.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
          }
        }
      })
      return c
    },
  })

  await client.ensureStarted()
  assert.deepEqual(spawned[0].args, ['acp', '--cwd=/explicit/cwd'])

  const sigChild = makeFakeChild()
  sigChild.exitCode = null
  sigChild.signalCode = 'SIGTERM'
  sigChild.kill = (sig) => { sigChild.kills.push(sig); return false }
  client.proc = sigChild
  const t0 = Date.now()
  await client.stopChild()
  assert.ok(Date.now() - t0 < 500, 'stopChild must not wait STOP_GRACE_MS for an already signal-exited child')
  assert.deepEqual(sigChild.kills, [])
})

test('OpencodeAcpClient.prompt aborts before sending session/prompt if signal aborts during ensureStarted', async () => {
  let child
  let finishInit
  let initReceivedResolve
  const initReceived = new Promise((r) => { initReceivedResolve = r })
  const client = new OpencodeAcpClient({
    spawn: () => {
      child = makeFakeChild()
      child.stdin.on('data', (buf) => {
        for (const line of String(buf).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'initialize') {
            initReceivedResolve()
            finishInit = () => child.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
          }
        }
      })
      return child
    },
  })

  const ac = new AbortController()
  const promptPromise = client.prompt('ses_abort', [{ type: 'text', text: 'do not send' }], 0, ac.signal)
  await initReceived
  ac.abort()
  finishInit()
  await assert.rejects(promptPromise, (err) => err.name === 'AbortError')
  const methods = child.written
    .flatMap((chunk) => chunk.split('\n').filter(Boolean))
    .map((line) => JSON.parse(line).method)
  assert.deepEqual(methods, ['initialize'], 'session/prompt must never be written once signal is aborted')
  await client.stop()

  // Already-aborted signal before call() must not even spawn a child process.
  let spawnedCount = 0
  const freshClient = new OpencodeAcpClient({
    spawn: () => {
      spawnedCount++
      return makeFakeChild()
    },
  })
  const preAborted = new AbortController()
  preAborted.abort()
  await assert.rejects(
    freshClient.prompt('ses_pre_abort', [{ type: 'text', text: 'nope' }], 0, preAborted.signal),
    (err) => err.name === 'AbortError',
  )
  assert.equal(spawnedCount, 0, 'pre-aborted signal must not spawn a child process')
})

test('OpencodeAcpClient._start() rejects and preserves clean state when stop() or stopChild()+restart races initialize reply', async () => {
  // Case 1: stop() synchronously after initialize stdout arrives must reject ensureStarted() and keep capabilities/agentInfo null.
  let child1
  let replyChild1
  let child1InitSeen
  const child1InitReady = new Promise((r) => { child1InitSeen = r })
  const client1 = new OpencodeAcpClient({
    spawn: () => {
      child1 = makeFakeChild()
      child1.stdin.on('data', (buf) => {
        for (const line of String(buf).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'initialize') {
            replyChild1 = () => child1.stdout.write(`${JSON.stringify({
              jsonrpc: '2.0',
              id: msg.id,
              result: { agentCapabilities: { loadSession: true }, agentInfo: { name: 'opencode', version: '1.0.0' } },
            })}\n`)
            child1InitSeen()
          }
        }
      })
      return child1
    },
  })

  const start1 = client1.ensureStarted()
  await child1InitReady
  // Deliver initialize reply synchronously, then stop() before _start()'s await continuation runs.
  replyChild1()
  const stop1 = client1.stop()
  await assert.rejects(start1, /stopped/)
  await stop1
  assert.equal(client1.capabilities, null, 'stopped client must not retain stale capabilities')
  assert.equal(client1.agentInfo, null, 'stopped client must not retain stale agentInfo')

  // Case 2: stopChild() + immediate restart while child1 initialize is resolving must spawn child2 cleanly without clobbering state.
  const children = []
  let replyFirst
  let firstInitSeen
  const firstInitReady = new Promise((r) => { firstInitSeen = r })
  const client2 = new OpencodeAcpClient({
    spawn: () => {
      const idx = children.length
      const c = makeFakeChild()
      children.push(c)
      c.stdin.on('data', (buf) => {
        for (const line of String(buf).split('\n').filter(Boolean)) {
          const msg = JSON.parse(line)
          if (msg.method === 'initialize') {
            if (idx === 0) {
              replyFirst = () => c.stdout.write(`${JSON.stringify({
                jsonrpc: '2.0',
                id: msg.id,
                result: { agentCapabilities: { stale: true }, agentInfo: { version: 'old-v1' } },
              })}\n`)
              firstInitSeen()
            } else {
              c.stdout.write(`${JSON.stringify({
                jsonrpc: '2.0',
                id: msg.id,
                result: { agentCapabilities: { fresh: true }, agentInfo: { version: 'new-v2' } },
              })}\n`)
            }
          }
        }
      })
      return c
    },
  })

  const firstStart = client2.ensureStarted()
  await firstInitReady
  replyFirst()
  const stopChildPromise = client2.stopChild()
  const secondStart = client2.ensureStarted()
  await assert.rejects(firstStart, /stopped/)
  await stopChildPromise
  const secondResult = await secondStart
  assert.equal(children.length, 2, 'restart after stopChild() must spawn a new child rather than reusing dying startup promise')
  assert.deepEqual(secondResult.capabilities, { fresh: true })
  assert.deepEqual(secondResult.agentInfo, { version: 'new-v2' })
  assert.deepEqual(client2.capabilities, { fresh: true })
  assert.deepEqual(client2.agentInfo, { version: 'new-v2' })
  await client2.stop()
})

test('sync stdin.write throw retires broken child and fails other pending calls fast', async () => {
  const child = makeFakeChild()
  const logs = []
  child.stdin.on('data', (buf) => {
    for (const line of String(buf).split('\n').filter(Boolean)) {
      const msg = JSON.parse(line)
      if (msg.method === 'initialize') {
        child.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
      }
    }
  })
  const client = new OpencodeAcpClient({ spawn: () => child, log: (m) => logs.push(m) })
  await client.ensureStarted()

  const inFlight = client._callRaw('session/prompt', { sessionId: 's1' }, 5_000)
  child.stdin.write = () => { throw new Error('broken pipe in write') }

  await assert.rejects(client._callRaw('session/list', {}, 5_000), /broken pipe in write/)
  await assert.rejects(inFlight, /broken pipe in write/)
  assert.equal(client.proc, null, 'sync stdin.write throw must clear this.proc')
  assert.ok(child.kills.includes('SIGTERM'), 'sync stdin.write throw must terminate the broken child')
  assert.ok(logs.some((l) => l.includes('broken pipe in write')))
  await client.stop()
})

test('stdout and stderr error events do not crash and stdout error retires the child', async () => {
  const child = makeFakeChild()
  const logs = []
  child.stdin.on('data', (buf) => {
    for (const line of String(buf).split('\n').filter(Boolean)) {
      const msg = JSON.parse(line)
      if (msg.method === 'initialize') {
        child.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
      }
    }
  })
  const client = new OpencodeAcpClient({ spawn: () => child, log: (m) => logs.push(m) })
  await client.ensureStarted()

  // stderr error logs without crashing or killing a healthy child.
  assert.doesNotThrow(() => child.stderr.emit('error', new Error('stderr reset')))
  assert.equal(client.proc, child)
  assert.ok(logs.some((l) => l.includes('stderr reset')))

  // stdout error fails pending calls, clears proc, and terminates the child without crashing.
  const inFlight = client._callRaw('session/prompt', { sessionId: 's1' }, 5_000)
  assert.doesNotThrow(() => child.stdout.emit('error', new Error('stdout reset')))
  await assert.rejects(inFlight, /stdout reset/)
  assert.equal(client.proc, null)
  assert.ok(child.kills.includes('SIGTERM'))
  await client.stop()
})


function answeringSpawn(spawned) {
  return (bin, args) => {
    const c = makeFakeChild()
    spawned.push({ bin, args })
    c.stdin.on('data', (buf) => {
      for (const line of String(buf).split('\n').filter(Boolean)) {
        const msg = JSON.parse(line)
        if (msg.method === 'initialize') {
          c.stdout.write(`${JSON.stringify({ jsonrpc: '2.0', id: msg.id, result: { agentCapabilities: {} } })}\n`)
        }
      }
    })
    return c
  }
}

test('opencodeCliMajor reads 1.x and 2.x version output and nothing else', () => {
  assert.equal(opencodeCliMajor('opencode v2.5.1\n'), 2)
  assert.equal(opencodeCliMajor('opencode v10.0.0'), 10)
  assert.equal(opencodeCliMajor('1.19.6\n'), 1)
  assert.equal(opencodeCliMajor('v24.18.0\n'), 0, 'another program (node) keeps the 1.x arguments')
  assert.equal(opencodeCliMajor(''), 0)
  assert.equal(opencodeCliMajor(undefined), 0)
})

test('acpArgsFor drops --cwd and listener flags on 2.x and keeps 1.x arguments', () => {
  const worker = privateAcpArgs(['acp'])
  assert.deepEqual(acpArgsFor(worker, '/w', 2), ['acp'])
  assert.deepEqual(acpArgsFor(['acp', '--cwd', '/x', '--cwd=/y', '-p8080', '--model', 'm'], '/w', 2), ['acp', '--model', 'm'])
  assert.deepEqual(acpArgsFor(worker, '/w', 1), [...worker, '--cwd', '/w'])
  assert.deepEqual(acpArgsFor(['acp'], '/w', 0), ['acp', '--cwd', '/w'])
  assert.deepEqual(acpArgsFor(['acp', '--cwd=/y'], '/w', 1), ['acp', '--cwd=/y'])
})

test('OpencodeAcpClient starts a 2.x worker without --cwd or listener flags', async () => {
  const spawned = []
  const client = new OpencodeAcpClient({ cwd: '/w', args: privateAcpArgs(['acp']), cliMajor: async () => 2, spawn: answeringSpawn(spawned) })
  await client.ensureStarted()
  assert.deepEqual(spawned[0].args, ['acp'])
  await client.stop()
})

test('OpencodeAcpClient keeps 1.x arguments when the version is 1, unknown or unreadable', async () => {
  for (const cliMajor of [async () => 1, undefined, async () => { throw new Error('ENOENT') }]) {
    const spawned = []
    const client = new OpencodeAcpClient({ cwd: '/w', cliMajor, spawn: answeringSpawn(spawned) })
    await client.ensureStarted()
    assert.deepEqual(spawned[0].args, ['acp', '--cwd', '/w'])
    await client.stop()
  }
})

test('OpencodeAcpClient spawns nothing when stopped while reading the version', async () => {
  const spawned = []
  let release
  const client = new OpencodeAcpClient({ cliMajor: () => new Promise((r) => { release = r }), spawn: answeringSpawn(spawned) })
  const starting = client.ensureStarted()
  await new Promise((r) => setImmediate(r))
  await client.stopChild()
  release(2)
  await assert.rejects(starting, /stopped/)
  assert.equal(spawned.length, 0)
  await client.stop()
})

test('opencodeCliMajorOf reads a binary once and again after it changes', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'oc-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const bin = join(dir, 'opencode')
  writeFileSync(bin, 'v1')
  const outputs = ['1.19.6\n', 'opencode v2.5.1\n']
  let runs = 0
  const run = async () => outputs[Math.min(runs++, outputs.length - 1)]
  assert.equal(await opencodeCliMajorOf(bin, {}, run), 1)
  assert.equal(await opencodeCliMajorOf(bin, {}, run), 1)
  assert.equal(runs, 1, 'the same binary is read once')
  writeFileSync(bin, 'v2 binary')
  utimesSync(bin, new Date(), new Date(Date.now() + 5_000))
  assert.equal(await opencodeCliMajorOf(bin, {}, run), 2)
  assert.equal(runs, 2, 'an upgraded binary is read again')
  assert.equal(await opencodeCliMajorOf('opencode', { PATH: dir }, run), 2, 'a bare name resolves through PATH')
  assert.equal(runs, 2)
  assert.equal(await opencodeCliMajorOf(join(dir, 'missing'), {}, async () => { runs++; return '' }), 0)
  assert.equal(await opencodeCliMajorOf(join(dir, 'missing'), {}, async () => { runs++; return '' }), 0)
  assert.equal(runs, 4, 'a binary that cannot be found is not cached')
})

test('opencodeCliMajorOf does not cache transient --version failures as major 0', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'oc-cli-retry-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const bin = join(dir, 'opencode')
  writeFileSync(bin, 'v2 binary')
  const outputs = ['', 'opencode v2.5.1\n']
  let runs = 0
  const run = async () => outputs[Math.min(runs++, outputs.length - 1)]
  assert.equal(await opencodeCliMajorOf(bin, {}, run), 0)
  assert.equal(await opencodeCliMajorOf(bin, {}, run), 2, 'must re-probe after transient failure')
  assert.equal(await opencodeCliMajorOf(bin, {}, run), 2, 'detected positive major version is cached')
  assert.equal(runs, 2)
})

test('OpencodeAcpClient.stopChild settles promptly on failed spawn and when child.kill returns false', async () => {
  // Case 1: failed spawn (pid === undefined): must neither call child.kill (which can signal pid 0) nor hang.
  const noPidChild = makeFakeChild()
  noPidChild.pid = undefined
  noPidChild.kill = (sig) => { noPidChild.kills.push(sig); return false }
  const client = new OpencodeAcpClient({ spawn: () => noPidChild })
  client.proc = noPidChild
  const stopNoPid = await Promise.race([
    client.stopChild().then(() => 'stopped'),
    new Promise((r) => setTimeout(() => r('hung'), 200)),
  ])
  assert.equal(stopNoPid, 'stopped', 'stopChild() must not hang when spawn failed with no pid')
  assert.deepEqual(noPidChild.kills, [], 'stopChild() must not invoke kill() on a child with no pid')
  client._terminateChild(noPidChild)
  assert.deepEqual(noPidChild.kills, [], '_terminateChild() must not invoke kill() on a child with no pid')

  // Case 2: child.kill returns false without throwing (ESRCH / already-gone process).
  const staleChild = makeFakeChild()
  staleChild.kill = (sig) => { staleChild.kills.push(sig); return false }
  client.proc = staleChild
  const stopStale = await Promise.race([
    client.stopChild().then(() => 'stopped'),
    new Promise((r) => setTimeout(() => r('hung'), 200)),
  ])
  assert.equal(stopStale, 'stopped', 'stopChild() must settle immediately when kill() returns false')
  assert.deepEqual(staleChild.kills, ['SIGTERM'])
  assert.equal(staleChild.listenerCount('exit'), 0, 'exit listener must be cleaned up')
  assert.equal(staleChild.listenerCount('error'), 0, 'error listener must be cleaned up')

  // Case 3: child emits error instead of exit after SIGTERM is sent.
  const errChild = makeFakeChild()
  errChild.kill = (sig) => {
    errChild.kills.push(sig)
    queueMicrotask(() => errChild.emit('error', new Error('spawn EACCES')))
    return true
  }
  client.proc = errChild
  const stopErr = await Promise.race([
    client.stopChild().then(() => 'stopped'),
    new Promise((r) => setTimeout(() => r('hung'), 200)),
  ])
  assert.equal(stopErr, 'stopped', 'stopChild() must settle if child emits error instead of exit')
  assert.equal(errChild.listenerCount('exit'), 0, 'exit listener must be cleaned up after error')
  assert.equal(errChild.listenerCount('error'), 0, 'error listener must be cleaned up after error')
})
