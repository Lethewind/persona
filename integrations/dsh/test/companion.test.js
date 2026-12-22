import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createWakeCommand } from '../companion.mjs'
import { createDshFiles } from '../lib/files.js'

function isAlive(pid) {
  try {
    process.kill(pid, 0)
    return true
  } catch {
    return false
  }
}

test('timed-out --wake command ignoring SIGTERM escalates to SIGKILL and settles instead of wedging', {
  skip: process.platform === 'win32',
  timeout: 10_000,
}, async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'dsh-wake-timeout-'))
  const pidFile = join(dir, 'stubborn.pid')

  t.after(async () => {
    try {
      const pid = Number((await readFile(pidFile, 'utf8')).trim())
      if (pid > 0) process.kill(-pid, 'SIGKILL')
    } catch {}
    await rm(dir, { recursive: true, force: true })
  })

  const wake = createWakeCommand(
    `trap '' TERM; echo $$ > ${JSON.stringify(pidFile)}; while :; do sleep 1; done`,
    { timeoutMs: 200, killGraceMs: 100 },
  )

  const rejected = assert.rejects(wake(), /timed out/)
  let pid = 0
  await until('stubborn wake process started', async () => {
    try {
      pid = Number((await readFile(pidFile, 'utf8')).trim())
      return pid > 0
    } catch {
      return false
    }
  }, 5_000)

  await rejected
  await until('stubborn wake process killed via SIGKILL', () => !isAlive(pid), 5_000)
})

test('normal --wake exit 0 resolves without killing a backgrounded daemon and nonzero exit rejects', {
  skip: process.platform === 'win32',
  timeout: 10_000,
}, async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'dsh-wake-ok-'))
  const bgPidFile = join(dir, 'bg.pid')

  let bgPid = 0
  t.after(async () => {
    if (bgPid > 0) {
      try { process.kill(bgPid, 'SIGKILL') } catch {}
    }
    await rm(dir, { recursive: true, force: true })
  })

  const okWake = createWakeCommand(
    `sleep 60 >/dev/null 2>&1 & echo $! > ${JSON.stringify(bgPidFile)}`,
    { timeoutMs: 5_000, killGraceMs: 100 },
  )
  await assert.doesNotReject(okWake())
  await until('backgrounded process started', async () => {
    try {
      bgPid = Number((await readFile(bgPidFile, 'utf8')).trim())
      return bgPid > 0
    } catch {
      return false
    }
  }, 5_000)
  assert.equal(isAlive(bgPid), true, 'normal exit 0 must leave backgrounded daemon alive')

  const failWake = createWakeCommand('exit 7', { timeoutMs: 5_000, killGraceMs: 100 })
  await assert.rejects(failWake(), /exited 7/)
})

test('createDshFiles recovers and retries waking after a --wake command times out', {
  skip: process.platform === 'win32',
  timeout: 10_000,
}, async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'dsh-wake-retry-'))
  const countFile = join(dir, 'attempts.txt')
  t.after(() => rm(dir, { recursive: true, force: true }))

  const n = await startFakeNode(t)
  const sessions = new Map([['s1', { header: { id: 's1', version: 4, createdAt: 1000, cwd: '/w/app' }, at: Date.now() }]])
  const cmd = `printf x >> ${JSON.stringify(countFile)}; if [ "$(wc -c < ${JSON.stringify(countFile)})" -eq 1 ]; then trap '' TERM; while :; do sleep 1; done; fi`
  const rt = createDshFiles({
    persistence: {
      async list() {
        return [...sessions.values()].map((x) => ({ header: x.header, location: { kind: 'jsonl', path: `/store/${x.header.id}` } }))
      },
      async open() { throw new Error('not needed') },
    },
    readJson: () => undefined,
    mtime: (p) => sessions.get(p.replace('/store/', ''))?.at,
    wake: createWakeCommand(cmd, { timeoutMs: 200, killGraceMs: 100 }),
  }, { home: dir, socketPath: n.path, pushDelayMs: 5, retryMs: 20, diskEveryMs: 0 })
  t.after(() => rt.stop())
  rt.start()
  await n.ready
  await until('listed', () => n.last('runtime.sessions'))

  // First send triggers attempt 1 (traps SIGTERM and times out -> SIGKILLed -> waking lock released).
  await assert.rejects(
    n.peer.call('session.send', { session_id: 's1', text: 'first', client_msg_id: 'w1' }),
    (err) => err.code === 'handover' && err.data?.delivered === 'none',
  )
  // Second send retries attempt 2 (succeeds immediately instead of hanging on a wedged waking promise).
  await assert.rejects(
    n.peer.call('session.send', { session_id: 's1', text: 'second', client_msg_id: 'w2' }),
    (err) => err.code === 'handover' && err.data?.delivered === 'none',
  )
  assert.equal((await readFile(countFile, 'utf8')).length, 2, 'second send must retry waking after first timed out')
})
