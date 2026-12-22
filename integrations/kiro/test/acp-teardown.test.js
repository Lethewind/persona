import assert from 'node:assert/strict'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { KiroAcp } from '../lib/acp.js'

const ACP_SCRIPT = `
import { createInterface } from 'node:readline'
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...v }) + '\\n')
createInterface({ input: process.stdin }).on('line', (line) => {
  const v = JSON.parse(line)
  if (v.method === 'initialize') {
    send({
      id: v.id,
      result: {
        protocolVersion: 1,
        agentCapabilities: { loadSession: true },
      },
    })
  } else if (v.method === 'exit_now') {
    send({ id: v.id, result: {} })
    process.exit(0)
  } else if (v.id !== undefined) {
    send({ id: v.id, result: { echoed: v.method } })
  }
})
`

async function startWorker(t, opts = {}) {
  const dir = await mkdtemp(join(tmpdir(), 'kiro-acp-teardown-'))
  const script = join(dir, 'fake-acp.mjs')
  await writeFile(script, ACP_SCRIPT)
  const worker = new KiroAcp({ bin: script, args: [], cwd: dir, env: process.env, ...opts })
  t.after(async () => {
    try {
      await Promise.race([worker.stop(), new Promise((r) => setTimeout(r, 200).unref())])
    } catch {}
    try {
      if (worker.child.pid) {
        if (worker.processGroup) process.kill(-worker.child.pid, 'SIGKILL')
        else worker.child.kill('SIGKILL')
      }
    } catch {}
    worker.child.stdin?.destroy()
    worker.child.stdout?.destroy()
    worker.child.stderr?.destroy()
    await rm(dir, { recursive: true, force: true })
  })
  await worker.initialize()
  return worker
}

test('KiroAcp.call rejects unserializable params without tearing down the live worker', async (t) => {
  const worker = await startWorker(t)
  await assert.rejects(worker.call('bad', { n: 1n }, 5_000), TypeError)
  assert.equal(worker.closed, false, 'serialization error must not close the worker')
  assert.equal(worker.writable, true, 'worker must stay writable after serialization error')
  const pong = await worker.call('ping', {}, 5_000)
  assert.deepEqual(pong, { echoed: 'ping' })
})

test('KiroAcp.terminate still terminates the child when stdin.end throws', async (t) => {
  const worker = await startWorker(t)
  worker.child.stdin.end = () => { throw new Error('stdin end failed') }
  await worker.stop()
  assert.equal(worker.closed, true)
  assert.ok(worker.child.exitCode !== null || worker.child.signalCode !== null)
})

test('KiroAcp exit handler unrefs drainTimer, skips it when already closed, and catches SIGKILL errors', async (t) => {
  // 1. Unref drainTimer on normal exit and absorb EPERM from process-group SIGKILL.
  const drainTimers = []
  const origSetTimeout = globalThis.setTimeout
  t.mock.method(globalThis, 'setTimeout', (fn, ms, ...args) => {
    const handle = origSetTimeout(fn, ms, ...args)
    if (ms === 1_000) drainTimers.push(handle)
    return handle
  })
  t.after(() => { for (const h of drainTimers) clearTimeout(h) })

  const worker = await startWorker(t)
  worker.processGroup = true
  worker.signal = () => { throw Object.assign(new Error('EPERM'), { code: 'EPERM' }) }

  const origExit = worker.child.listeners('exit')[0]
  assert.ok(origExit, 'expected exit listener')
  // Trigger exit directly so an unguarded EPERM throw is caught as an assertion failure
  // instead of escaping as an uncaught exception.
  assert.doesNotThrow(() => worker.child.emit('exit', 0, null), 'exit listener must absorb SIGKILL errors')
  assert.equal(drainTimers.length, 1, 'drainTimer scheduled once on exit before close')
  assert.equal(drainTimers[0].hasRef(), false, 'drainTimer must be unrefed')
  // Stop cleanly via close so drained settles.
  worker.child.emit('close', 0, null)
  await worker.drained

  // 2. If closed before exit fires, no drainTimer may be scheduled.
  drainTimers.length = 0
  const worker2 = await startWorker(t)
  worker2.child.emit('close', 0, null)
  assert.equal(worker2.closed, true)
  worker2.child.emit('exit', 0, null)
  assert.equal(drainTimers.length, 0, 'exit after disconnect must not leak a drainTimer')
})
