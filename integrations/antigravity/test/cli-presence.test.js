import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { argvIsAcp, brainConversations, CLI_WRITE_MS, cliPresence, createPresenceProbe, flockKey, heldFlocks, linuxBrainHolders, terminalAgys } from '../lib/cli-presence.js'
import { AgyAcpClient } from '../lib/acp.js'
import { transcriptState } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

// #13451: a conversation an agy CLI has open in a terminal is that agy's. The companion reads its presence lock without
// taking it, leaves its native history alone, refuses to drive it, and takes its status from the transcript while
// agy's summary lags.

const RAW = '13451000-4444-4555-8666-777777777777'
const SESSION = `agy-${RAW}`
const AT = '2026-01-01T00:00:00Z'

async function untilAsync(what, ok, ms = 5000) {
  const deadline = Date.now() + ms
  while (!(await ok())) {
    if (Date.now() > deadline) throw new Error(`timed out waiting for ${what}`)
    await new Promise((resolve) => setTimeout(resolve, 20))
  }
}

const tableLine = (id, file, kind = 'WRITE', pid = 4242) => {
  const [major, minor, ino] = file.split(':')
  return `${id}: FLOCK  ADVISORY  ${kind} ${pid} ${Number(major).toString(16).padStart(2, '0')}:${Number(minor).toString(16).padStart(2, '0')}:${ino} 0 EOF`
}
const keyOf = (path) => {
  const st = statSync(path, { bigint: true })
  return flockKey(st.dev, st.ino)
}

test('heldFlocks lists exclusive flocks only, and skips waiters, POSIX locks and shared locks', () => {
  const held = heldFlocks([
    '1: FLOCK  ADVISORY  WRITE 1001 fd:01:123 0 EOF',
    '1: -> FLOCK  ADVISORY  WRITE 1002 fd:01:123 0 EOF',
    '2: FLOCK  ADVISORY  READ  1003 fd:01:456 0 EOF',
    '3: POSIX  ADVISORY  WRITE 1004 00:2a:789 0 EOF',
    '4: OFDLCK ADVISORY  WRITE -1 00:2a:790 0 EOF',
    '5: FLOCK  ADVISORY  WRITE 1005 103:0a:18446744073709551615 0 EOF',
    'garbage',
  ].join('\n'))
  assert.deepEqual([...held].sort(), ['253:1:123', '259:10:18446744073709551615'])
})

test('flockKey decodes Linux device numbers the way the kernel lists them', () => {
  assert.equal(flockKey(0xfd01n, 7n), '253:1:7')
  // glibc's encoding of a large device: major 0x123, minor 0x45678
  const dev = (0x45678n & 0xffn) | ((0x123n & 0xfffn) << 8n) | ((0x45678n & ~0xffn) << 12n)
  assert.equal(flockKey(dev, 1n), '291:284280:1')
})

// A /proc to read: processes by pid, each with its command line, its parent and the files it has open.
function fakeProc(dir, procs = []) {
  rmSync(dir, { recursive: true, force: true })
  mkdirSync(dir, { recursive: true })
  for (const { pid, ppid = 1, argv, fds = [] } of procs) {
    mkdirSync(join(dir, String(pid), 'fd'), { recursive: true })
    writeFileSync(join(dir, String(pid), 'cmdline'), argv.join('\0') + '\0')
    writeFileSync(join(dir, String(pid), 'stat'), `${pid} (${argv[0].split('/').at(-1)}) S ${ppid} 1 1 0`)
    fds.forEach((target, i) => symlinkSync(target, join(dir, String(pid), 'fd', String(i + 3))))
  }
}

test('the presence probe reads the lock table and never needs the lock', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const proc = join(dir, 'proc'), table = join(proc, 'locks')
  const lock = join(dir, 'a', 'presence', `${RAW}.lock`), other = join(dir, 'b', 'presence', `${RAW}.lock`)
  const dirs = [join(dir, 'a'), join(dir, 'b')]
  let now = 0
  const probe = createPresenceProbe({ platform: 'linux', procDir: proc, ttlMs: 1000, now: () => now, self: 99 })
  fakeProc(proc)
  assert.equal(probe.state(RAW, dirs), 'missing', 'no presence file')
  mkdirSync(join(dir, 'a', 'presence'), { recursive: true })
  writeFileSync(lock, '')
  assert.equal(probe.state(RAW, dirs), 'free', 'no lock table, and no terminal agy has its brain open')
  writeFileSync(table, tableLine(1, keyOf(lock)) + '\n')
  assert.equal(probe.state(RAW, dirs), 'free', 'one read answers until it expires')
  assert.equal(probe.state(RAW, dirs), 'free')
  now += 1000
  assert.equal(probe.state(RAW, dirs), 'held', 'the CLI holds the lock')
  writeFileSync(table, tableLine(1, keyOf(lock), 'READ') + '\n')
  now += 1000
  assert.equal(probe.state(RAW, dirs), 'free', 'a shared lock is nobody holding it open')
  mkdirSync(join(dir, 'b', 'presence'), { recursive: true })
  writeFileSync(other, '')
  writeFileSync(table, tableLine(1, keyOf(other)) + '\n')
  now += 1000
  assert.equal(probe.state(RAW, dirs), 'held', 'either directory may keep the lock')
  const windows = createPresenceProbe({ platform: 'win32' })
  assert.equal(windows.state(RAW, dirs), 'unprobed', 'Windows sees only the file')
  assert.equal(windows.state(RAW, [join(dir, 'none')]), 'missing')
})

test('a lockless terminal agy holds the conversation by its brain directory, and an unreadable scan holds it too (#23231)', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-brain-'))
  t.after(() => { chmodSync(join(dir, 'proc'), 0o755); rmSync(dir, { recursive: true, force: true }) })
  const proc = join(dir, 'proc'), brain = join(dir, 'a', 'brain', RAW)
  mkdirSync(join(dir, 'a', 'presence'), { recursive: true })
  mkdirSync(brain, { recursive: true })
  writeFileSync(join(dir, 'a', 'presence', `${RAW}.lock`), '')
  writeFileSync(join(proc + '-locks'), '')
  let now = 0
  const probe = createPresenceProbe({ platform: 'linux', procDir: proc, procLocks: proc + '-locks', ttlMs: 1000, now: () => now, self: 50 })
  const ask = () => { now += 1000; return probe.state(RAW, [join(dir, 'a')]) }
  fakeProc(proc, [{ pid: 50, argv: ['node', 'companion.mjs'] }, { pid: 51, ppid: 50, argv: ['/usr/bin/agy', 'acp'], fds: [brain] }])
  assert.equal(ask(), 'free', "the companion's own agy acp does not count")
  fakeProc(proc, [{ pid: 50, argv: ['node', 'companion.mjs'] }, { pid: 52, ppid: 50, argv: ['/usr/bin/agy', '--resume', RAW], fds: [brain] }])
  assert.equal(ask(), 'free', "nor an agy under the companion's own process")
  fakeProc(proc, [{ pid: 60, argv: ['/usr/bin/vim', 'x'], fds: [brain] }])
  assert.equal(ask(), 'free', 'nor anything that is not agy')
  fakeProc(proc, [{ pid: 70, ppid: 7, argv: ['/opt/agy/bin/agy', '--resume', RAW], fds: [brain + '/'] }])
  assert.equal(ask(), 'held', 'a terminal agy with the brain open, and no lock')
  fakeProc(proc, [{ pid: 71, argv: ['node', '/opt/agy/agy.js'], fds: [join(dir, 'a', 'brain', '00000000-0000-4000-8000-000000000000')] }])
  assert.equal(ask(), 'free', 'another conversation')
  fakeProc(proc, [{ pid: 72, argv: ['/usr/bin/agy'] }])
  chmodSync(join(proc, '72', 'fd'), 0)
  assert.equal(ask(), 'unknown', "an agy whose descriptors cannot be read: taken for open")
  chmodSync(join(proc, '72', 'fd'), 0o755)
  chmodSync(proc, 0)
  assert.equal(ask(), 'unknown', 'no process list')
  chmodSync(proc, 0o755)
  assert.equal(cliPresence('unknown', 0, 10 * CLI_WRITE_MS, false).open, true, 'what cannot be told is open')
})

test('linuxBrainHolders, terminalAgys and argvIsAcp follow the node', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-scan-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const brain = (id) => join(dir, 'brain', id)
  const other = '00000000-0000-4000-8000-000000000000'
  fakeProc(join(dir, 'proc'), [
    { pid: 10, argv: ['agy'], fds: [brain(RAW), brain(other), join(dir, 'brain', RAW, 'file.txt')] },
    { pid: 11, argv: ['agy-real'], fds: [brain(RAW)] },
    { pid: 12, argv: ['agy', '--settings', '/x', 'acp'], fds: [brain(RAW)] },
  ])
  assert.deepEqual(Object.fromEntries(linuxBrainHolders(join(dir, 'proc'), 1)), { [RAW]: [10, 11], [other]: [10] })
  assert.equal(linuxBrainHolders(join(dir, 'missing'), 1), null)
  for (const [argv, acp] of [
    [['agy', 'acp'], true], [['agy', '--settings', 'x', 'acp'], true], [['agy', '--settings=x', 'acp'], true],
    [['agy', '-c', 'acp'], true], [['agy', '--', 'acp'], true], [['agy'], false], [['agy', '--resume', 'acp'], false],
    [['agy', '--unknown', 'acp'], false], [['agy', 'chat'], false],
  ]) assert.equal(argvIsAcp(argv), acp, argv.join(' '))
  const procs = new Map([[5, { pid: 5, ppid: 1, argv: ['node'] }], [6, { pid: 6, ppid: 5, argv: ['sh'] }], [7, { pid: 7, ppid: 6, argv: ['agy'] }], [8, { pid: 8, ppid: 1, argv: ['agy'] }]])
  assert.deepEqual(terminalAgys(procs, 5).map((p) => p.pid), [8], 'what runs under the companion is its own')
  assert.deepEqual(terminalAgys(procs, 5, '/opt/bin/my-agy').map((p) => p.pid), [8])
})

test('macOS asks lsof and ps off the hot path, and an idle CLI that holds the lock stays open (#18988)', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-mac-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const lock = join(dir, 'presence', `${RAW}.lock`)
  mkdirSync(join(dir, 'presence'), { recursive: true })
  mkdirSync(join(dir, 'brain', RAW), { recursive: true })
  let lsof = { code: 0, stdout: 'p300\nf5\n' }, ps = { code: 0, stdout: '  300   1 /usr/local/bin/agy --resume x\n  400 300 /bin/sh\n' }
  const asked = []
  const run = async (file, args) => {
    asked.push([file, ...args])
    const answer = file.endsWith('lsof') ? lsof : ps
    if (answer instanceof Error) throw answer
    return answer
  }
  let now = 0, changes = 0
  const probe = createPresenceProbe({ platform: 'darwin', run, ttlMs: 1000, now: () => now, self: 999, onChange: () => changes++ })
  assert.equal(probe.state(RAW, [dir]), 'missing', 'no presence file: nothing to ask')
  assert.equal(asked.length, 0)
  writeFileSync(lock, '')
  assert.equal(probe.state(RAW, [dir]), 'unknown', 'until lsof answers, taken for open')
  await until('the background answer', () => asked.length === 2)
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(probe.state(RAW, [dir]), 'held')
  assert.deepEqual(asked[0], ['/usr/sbin/lsof', '-n', '-P', '-F', 'p', '+D', join(dir, 'brain', RAW), '--', lock],
    'the lock, and everything in or under the brain directory (+D)')
  // The CLI has been idle for far longer than a minute: it still holds the conversation.
  assert.equal(cliPresence(probe.state(RAW, [dir]), 1, 100 * CLI_WRITE_MS, false).open, true)
  lsof = { code: 1, stdout: '' }
  assert.equal(await probe.fresh(RAW, [dir]), 'free', 'nobody has it open: lsof exits 1')
  assert.equal(changes, 1, 'a changed answer is told')
  lsof = { code: 0, stdout: 'p400\n' }
  assert.equal(await probe.fresh(RAW, [dir]), 'free', 'what has it open is not agy')
  ps = { code: 0, stdout: '  400   1 /usr/local/bin/agy acp\n' }
  assert.equal(await probe.fresh(RAW, [dir]), 'free', 'an agy acp')
  ps = { code: 0, stdout: '  400 999 /usr/local/bin/agy\n' }
  assert.equal(await probe.fresh(RAW, [dir]), 'free', "an agy of the companion's own")
  lsof = { code: 2, stdout: '' }
  assert.equal(await probe.fresh(RAW, [dir]), 'unknown', 'lsof failed')
  lsof = new Error('timed out')
  assert.equal(await probe.fresh(RAW, [dir]), 'unknown', 'lsof did not answer')
  lsof = { code: 0, stdout: 'p400\n' }, ps = { code: 1, stdout: '' }
  assert.equal(await probe.fresh(RAW, [dir]), 'unknown', 'ps failed')
  ps = { code: 0, stdout: '  400   1 agy\n' }
  assert.equal(await probe.fresh(RAW, [dir]), 'held')
  now += 1000
  lsof = { code: 1, stdout: '' }
  assert.equal(probe.state(RAW, [dir]), 'held', 'a held answer holds until the next one comes')
})

test('the presence probe sees a real flock and its release', { skip: process.platform !== 'linux' }, async (t) => {
  if (spawnSync('flock', ['--version']).status !== 0) return t.skip('no flock(1) here')
  try { readFileSync('/proc/locks') } catch { return t.skip('/proc/locks unreadable') }
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-real-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  mkdirSync(join(dir, 'presence'))
  const lock = join(dir, 'presence', `${RAW}.lock`)
  writeFileSync(lock, '')
  // The kernel's lock table, and no processes: the host's own agys are not this test's.
  fakeProc(join(dir, 'proc'))
  const probe = createPresenceProbe({ platform: 'linux', procDir: join(dir, 'proc'), procLocks: '/proc/locks' })
  const state = () => probe.fresh(RAW, [dir])
  assert.equal(await state(), 'free')
  // flock(1) hands its descriptor to sleep: the whole group goes, or the lock stays.
  const holder = spawn('flock', ['-x', lock, 'sleep', '30'], { stdio: 'ignore', detached: true })
  const release = () => { try { process.kill(-holder.pid, 'SIGKILL') } catch {} }
  t.after(release)
  await untilAsync('the holder takes the lock', async () => await state() === 'held')
  release()
  await untilAsync('the lock is released', async () => await state() === 'free')
})

test('cliPresence: open while held or while that cannot be told; on Windows only while another process writes', () => {
  const now = 10 * CLI_WRITE_MS
  assert.equal(cliPresence('missing', now, now, false), undefined)
  assert.deepEqual(cliPresence('held', now - 1000, now, false), { state: 'held', open: true, writing: true, settled: false, quietAt: now - 1000 + CLI_WRITE_MS })
  assert.deepEqual(cliPresence('held', now - CLI_WRITE_MS, now, false), { state: 'held', open: true, writing: false, settled: true, quietAt: 0 })
  assert.equal(cliPresence('held', now - 1000, now, true).writing, false, 'the companion\'s own write is no CLI at work')
  assert.equal(cliPresence('unknown', now - 1000, now, false).open, true)
  assert.equal(cliPresence('unknown', now - 1000, now, true).open, true, 'what cannot be told stays open, whoever wrote')
  assert.equal(cliPresence('unknown', now - CLI_WRITE_MS, now, false).open, true, 'and stays open once quiet (#18988)')
  assert.equal(cliPresence('unprobed', now - 1000, now, false).open, true)
  assert.equal(cliPresence('unprobed', now - 1000, now, true).open, false)
  assert.equal(cliPresence('unprobed', now - CLI_WRITE_MS, now, false).open, false)
  assert.deepEqual(cliPresence('free', now - 1000, now, false), { state: 'free', open: false, writing: false, settled: true, quietAt: 0 })
})

const reply = [
  { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Question', status: 'DONE', created_at: AT },
  { step_index: 1, type: 'PLANNER_RESPONSE', content: 'Answer', status: 'DONE', created_at: AT },
]
const toolOpen = [...reply,
  { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Again', status: 'DONE', created_at: AT },
  { step_index: 3, type: 'RUN_COMMAND', status: 'RUNNING', created_at: AT }]

test('a lagging summary takes its status from the transcript of a conversation a CLI opened', () => {
  const behind = { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 1 }
  const writing = { writing: true, settled: false }, settled = { writing: false, settled: true }, neither = { writing: false, settled: false }
  assert.deepEqual(transcriptState(reply, behind), { status: 'unknown', reason: 'summary_behind' }, 'no CLI: as before')
  assert.deepEqual(transcriptState(reply, behind, { cli: () => undefined }), { status: 'unknown', reason: 'summary_behind' })
  assert.deepEqual(transcriptState(reply, behind, { cli: () => writing }), { status: 'working' })
  assert.deepEqual(transcriptState(toolOpen, behind, { cli: () => writing }), { status: 'working' })
  assert.deepEqual(transcriptState(reply, behind, { cli: () => settled }), { status: 'done' })
  assert.deepEqual(transcriptState(toolOpen, behind, { cli: () => settled }), { status: 'unknown', reason: 'summary_behind' }, 'an open tool call never reads done')
  assert.deepEqual(transcriptState(reply, behind, { cli: () => neither }), { status: 'unknown', reason: 'summary_behind' })
  const empty = { status: '', step_count: 1 }
  assert.deepEqual(transcriptState(reply, empty, { cli: () => writing }), { status: 'working' }, 'agy empties the run state of what it does not run')
  assert.deepEqual(transcriptState(reply, empty, { cli: () => settled }), { status: 'done' })
  const strange = { status: 'CASCADE_RUN_STATUS_SOMETHING_NEW', step_count: 1 }
  let asked = 0
  assert.deepEqual(transcriptState(reply, strange, { cli: () => (asked++, writing) }), { status: 'unknown', reason: 'summary_not_idle' })
  assert.equal(asked, 0, 'a status agy sets that the companion does not know stays unknown')
  const caughtUp = { status: 'CASCADE_RUN_STATUS_IDLE', step_count: 2 }
  assert.deepEqual(transcriptState(reply, caughtUp, { cli: () => (asked++, writing) }), { status: 'done' })
  assert.equal(asked, 0, 'the lock is read only while the summary lags')
})

const FAKE_ACP = `
import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const dir = process.argv[2]
const logFile = process.argv[process.argv.indexOf('--log-file') + 1]
const record = (entry) => appendFileSync(dir + '/calls.jsonl', JSON.stringify({ worker: process.pid, ...entry }) + '\\n')
const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
const server = createServer(async (req, res) => {
  const method = req.method === 'POST' && req.url.split('/').at(-1)
  const chunks = []
  for await (const chunk of req) chunks.push(chunk)
  const params = JSON.parse(Buffer.concat(chunks).toString() || '{}')
  record({ method, params })
  const state = JSON.parse(readFileSync(dir + '/trajectory.json', 'utf8'))
  if (method === 'GetCascadeTrajectorySteps') {
    writeFileSync(dir + '/steps-asked', '')
    while (state.blockSteps && !existsSync(dir + '/release-steps')) await new Promise((r) => setTimeout(r, 10))
    return res.end(JSON.stringify({ steps: state.trajectory.steps.slice(params.stepOffset ?? 0) }))
  }
  if (method !== 'GetCascadeTrajectory') return res.writeHead(404).end(JSON.stringify({ message: 'Unknown method' }))
  writeFileSync(dir + '/trajectory-asked', '')
  while (state.blockTrajectory && !existsSync(dir + '/release-trajectory')) await new Promise((r) => setTimeout(r, 10))
  res.end(JSON.stringify(state))
})
await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
writeFileSync(logFile, 'Language server listening on random port at ' + server.address().port + ' for HTTP\\n')
createInterface({ input: process.stdin }).on('line', (line) => {
  const req = JSON.parse(line)
  record(req)
  if (req.id !== undefined) send({ id: req.id, result: {} })
}).on('close', () => server.close(() => process.exit(0)))
`

const toNative = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})
const steps = [...reply,
  { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Second', status: 'DONE', created_at: AT },
  { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Second answer', status: 'DONE', created_at: AT }]

async function fixture(t, { presence = 'held', transcriptSteps = steps, stepCount = 2, nativeSteps = steps.slice(0, 2).map(toNative), blockTrajectory = false, blockSteps = false, runtimeOptions = {} } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-cli-open-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const transcript = join(logs, 'transcript_full.jsonl')
  writeFileSync(transcript, transcriptSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({ status: 'CASCADE_RUN_STATUS_IDLE', trajectory: { cascadeId: RAW, steps: nativeSteps }, blockTrajectory, blockSteps }))
  writeFileSync(join(home, 'fake-acp.mjs'), FAKE_ACP)
  // A /proc of the fixture's own: its lock table and, for a lockless terminal agy, that agy's descriptors.
  const lock = join(config, 'presence', `${RAW}.lock`), proc = join(home, 'proc'), table = join(proc, 'locks')
  const setPresence = (state) => {
    fakeProc(proc, state === 'lockless' ? [{ pid: 4343, argv: ['/usr/local/bin/agy', '--resume', RAW], fds: [join(config, 'brain', RAW)] }] : [])
    if (state === 'missing') return rmSync(lock, { force: true })
    mkdirSync(join(config, 'presence'), { recursive: true })
    writeFileSync(lock, '')
    if (state === 'unknown') rmSync(proc, { recursive: true, force: true }) // neither the lock table nor the processes
    else writeFileSync(table, state === 'held' ? tableLine(1, keyOf(lock)) + '\n' : '')
  }
  setPresence(presence)
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  // The summary stops where the second turn began, behind the transcript (#13451).
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(RAW, 'CASCADE_RUN_STATUS_IDLE', stepCount, 'CLI fixture', JSON.stringify([`file://${home}`]), '2026-01-01T00:00:10Z')
  const setStepCount = (count) => db.prepare('UPDATE conversation_summaries SET step_count = ?, last_modified_time = ? WHERE conversation_id = ?').run(count, '2026-01-01T00:00:20Z', RAW)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    home, agyDir: config, agyBin: process.execPath, agyArgs: [join(home, 'fake-acp.mjs'), home], socketPath: node.path, log: () => {},
    presencePlatform: 'linux', procDir: proc, ...runtimeOptions,
  })
  t.after(async () => {
    await runtime.stop()
    db.close()
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  await until('session listed', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === SESSION), 15_000)
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const refresh = async (title) => {
    const before = node.all('runtime.sessions').length
    await node.peer.call('session.rename', { session_id: SESSION, title })
    return until('list pushed after the rename', () => node.all('runtime.sessions').length > before && row()?.title === title && row(), 15_000)
  }
  return { home, transcript, node, runtime, calls, row, refresh, setPresence, setStepCount }
}

const driving = (method) => (call) => call.method === method && (call.params?.sessionId === RAW || call.params?.cascadeId === RAW)

test('a conversation open in the agy CLI reads working while the CLI writes, then done once it went quiet', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { refresh, calls } = await fixture(t)
  assert.equal((await refresh('Writing')).status, 'working')
  now += CLI_WRITE_MS + 1000
  assert.equal((await refresh('Quiet')).status, 'done', 'a complete reply nobody wrote for a minute')
  now += 30_000
  await refresh('After the cut-check grace')
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'no native cut check on the CLI\'s conversation')
  assert.ok(!calls().some(driving('session/resume')) && !calls().some(driving('session/load')), 'the companion never resumes it')
})

test('send, fork, rewind and mode changes are refused while the CLI has the conversation open', { timeout: 30_000 }, async (t) => {
  const { node, calls, setPresence } = await fixture(t)
  const refused = (error) => error.code === 'agy_in_terminal' && error.data?.delivered === 'none'
  await assert.rejects(node.peer.call('session.send', { session_id: SESSION, text: 'Hello' }), refused)
  await assert.rejects(node.peer.call('session.fork', { session_id: SESSION, at_item_id: '' }), refused)
  await assert.rejects(node.peer.call('session.rewind', { session_id: SESSION, prompt: 'Second', occurrence: 1, prompts_after: 0, restore: 'conversation' }), refused)
  await assert.rejects(node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }), refused)
  assert.ok(!calls().some(driving('session/prompt')) && !calls().some(driving('session/resume')), 'nothing reached agy')
  setPresence('free')
  const error = await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }).then(() => undefined, (err) => err)
  assert.notEqual(error?.code, 'agy_in_terminal', 'once the CLI closed it, the call goes through')
})

test('a presence file whose holders cannot be read counts as open: working while written, done once quiet, never driven', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { node, refresh, calls } = await fixture(t, { presence: 'unknown' })
  assert.equal((await refresh('Writing, unread lock')).status, 'working')
  await assert.rejects(node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }), (error) => error.code === 'agy_in_terminal')
  now += CLI_WRITE_MS + 1000
  assert.equal((await refresh('Quiet, unread lock')).status, 'done')
  await assert.rejects(node.peer.call('session.send', { session_id: SESSION, text: 'Hello' }), (error) => error.code === 'agy_in_terminal',
    'still refused once quiet: an idle CLI may hold it (#18988)')
  now += 30_000
  await refresh('After the grace, unread lock')
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'a presence file whose lock cannot be read keeps native reads away')
})

test('a cut check whose transcript changed while the snapshot was taken installs no cut, and closes its session', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { home, node, transcript, refresh, calls } = await fixture(t, { presence: 'missing', blockTrajectory: true })
  now += 20_001
  await refresh('Lagging')
  now += 20_001
  await refresh('Still lagging')
  await until('the native snapshot is asked for', () => calls().some(driving('GetCascadeTrajectory')), 10_000)
  // Another agy appends while the snapshot is in flight. The snapshot, taken before, holds the two steps the summary
  // counted, a prefix of the transcript the check began with: without the recheck that read as a rewind to two steps.
  const third = { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Third', status: 'DONE', created_at: AT }
  appendFileSync(transcript, JSON.stringify(third) + '\n')
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify({ status: 'CASCADE_RUN_STATUS_IDLE', trajectory: { cascadeId: RAW, steps: [...steps, third].map(toNative) } }))
  writeFileSync(join(home, 'release-trajectory'), '')
  await until('the inspect-only session is closed', () => calls().some(driving('session/close')), 10_000)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.doesNotMatch(page.history, /:cut:/, 'no cut hides the newer steps')
  assert.ok(page.items.some((item) => item.text === 'Second answer'))
})

test('an inspect-only cut check that finds a rewind still closes the session it resumed', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { node, refresh, calls } = await fixture(t, { presence: 'missing' })
  now += 20_001
  await refresh('Lagging')
  now += 20_001
  await refresh('Still lagging')
  await until('the check resumed the session', () => calls().some(driving('session/resume')), 10_000)
  await until('and closed it again', () => calls().some(driving('session/close')), 10_000)
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.match(page.history, /:cut:2$/, 'the check itself still works')
})

test('no native cut check or tail read while the CLI holds the conversation, though its status stays unknown', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  // The CLI is quiet, and its last step is a tool call that has not finished: nothing says done, so the row stays
  // unknown (summary_behind), the state that starts a native cut check after 20 seconds for anyone else's conversation.
  const { node, refresh, calls, setPresence } = await fixture(t, { transcriptSteps: toolOpen })
  now += CLI_WRITE_MS + 1000
  assert.equal((await refresh('Lagging')).status, 'unknown')
  now += 20_001
  await refresh('Still lagging')
  now += 20_001
  await refresh('Still lagging after the grace')
  await node.peer.call('session.items', { session_id: SESSION })
  await new Promise((resolve) => setTimeout(resolve, 300))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'no cut check')
  assert.ok(!calls().some(driving('session/resume')), 'no resume into the companion\'s agy')
  // Once the CLI closed it, the same conversation is checked as any other.
  setPresence('free')
  now += 20_001
  await refresh('Closed')
  now += 20_001
  await refresh('Closed, after the grace')
  await until('the check runs once the CLI closed the conversation', () => calls().some(driving('GetCascadeTrajectory')), 10_000)
})

for (const presence of ['held', 'free']) {
  test(`a native tail read for steps agy counted past the export ${presence === 'held' ? 'waits while the CLI holds the conversation' : 'runs once the CLI closed it'}`, { timeout: 30_000 }, async (t) => {
    let now = Date.now()
    t.mock.method(Date, 'now', () => now)
    // agy's summary counts four steps, the export has two: the companion would read the missing tail from agy. Files
    // written in the last minute keep native reads away for anyone (externalNativeReadUnsafe), so the clock moves past it.
    const { node, calls } = await fixture(t, { presence, transcriptSteps: reply, stepCount: 4, nativeSteps: steps.map(toNative) })
    now += CLI_WRITE_MS + 1000
    await node.peer.call('session.items', { session_id: SESSION })
    if (presence === 'free') return until('the tail is read', () => calls().some(driving('GetCascadeTrajectorySteps')), 10_000)
    await new Promise((resolve) => setTimeout(resolve, 300))
    assert.ok(!calls().some(driving('GetCascadeTrajectorySteps')), 'no native tail read')
  })
}

test('a lockless terminal agy keeps its conversation: refused, and no native reads (#23231)', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const { node, refresh, calls, setPresence } = await fixture(t, { presence: 'lockless', transcriptSteps: toolOpen })
  now += CLI_WRITE_MS + 1000
  await assert.rejects(node.peer.call('session.send', { session_id: SESSION, text: 'Hello' }), (error) => error.code === 'agy_in_terminal')
  await assert.rejects(node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }), (error) => error.code === 'agy_in_terminal')
  assert.equal((await refresh('Lockless')).status, 'unknown')
  now += 20_001
  await refresh('Lockless, lagging')
  now += 20_001
  await refresh('Lockless, after the grace')
  await new Promise((resolve) => setTimeout(resolve, 300))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')) && !calls().some(driving('session/resume')), 'no cut check')
  setPresence('free')
  const error = await node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }).then(() => undefined, (err) => err)
  assert.notEqual(error?.code, 'agy_in_terminal', 'once that agy let go, the call goes through')
})

test('on macOS a CLI idle for over a minute that holds the lock is still refused, and its native history left alone (#18988)', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const asked = []
  const presenceProbe = createPresenceProbe({
    platform: 'darwin', self: process.pid,
    run: async (file, args) => (asked.push(file), file.endsWith('lsof') ? { code: 0, stdout: 'p777\n' } : { code: 0, stdout: '  777   1 /usr/local/bin/agy\n' }),
  })
  const { node, refresh, calls } = await fixture(t, { presence: 'free', transcriptSteps: toolOpen, runtimeOptions: { presenceProbe } })
  now += 10 * CLI_WRITE_MS
  await assert.rejects(node.peer.call('session.send', { session_id: SESSION, text: 'Hello' }), (error) => error.code === 'agy_in_terminal')
  await assert.rejects(node.peer.call('session.fork', { session_id: SESSION, at_item_id: '' }), (error) => error.code === 'agy_in_terminal')
  assert.ok(asked.some((file) => file.endsWith('lsof')), 'lsof was asked')
  now += 20_001
  await refresh('Idle on a Mac')
  now += 20_001
  await refresh('Idle on a Mac, after the grace')
  await new Promise((resolve) => setTimeout(resolve, 300))
  assert.ok(!calls().some(driving('GetCascadeTrajectory')), 'no cut check on the idle CLI\'s conversation')
})

test('an inspect-only session stays open until its last reader is done (#51469)', () => {
  const closes = []
  const acp = Object.create(AgyAcpClient.prototype)
  Object.assign(acp, { proc: {}, closed: false, loadedSessions: new Map([[RAW, { inspectOnly: true, loadedAt: 1 }]]), sessionInFlight: new Map(),
    _rawCall: (method, params) => (closes.push([method, params.sessionId]), Promise.resolve({})) })
  const proc = acp.proc
  const cut = acp.holdInspect(RAW), tail = acp.holdInspect(RAW)
  assert.equal(acp.evictInspectOnlySession(RAW, proc), false, 'the cut check is done, but the tail read still reads')
  cut()
  cut()
  assert.deepEqual(closes, [], 'a release twice counts once')
  assert.ok(acp.loadedSessions.has(RAW))
  tail()
  assert.deepEqual(closes, [['session/close', RAW]], 'the last reader closes it')
  assert.ok(!acp.loadedSessions.has(RAW))
  // Nobody asked to evict: the last release closes nothing.
  acp.loadedSessions.set(RAW, { inspectOnly: true, loadedAt: 1 })
  acp.holdInspect(RAW)()
  assert.equal(closes.length, 1)
  // A process that was replaced meanwhile is not the one the eviction was for.
  const release = acp.holdInspect(RAW)
  acp.evictInspectOnlySession(RAW, proc)
  acp.proc = {}
  release()
  assert.equal(closes.length, 1)
  assert.ok(acp.loadedSessions.has(RAW))
})

test('a tail read that overlaps a cut check on the same inspect-only session is not closed under (#51469)', { timeout: 30_000 }, async (t) => {
  let now = Date.now()
  t.mock.method(Date, 'now', () => now)
  const six = [...steps,
    { step_index: 4, type: 'USER_INPUT', source: 'USER_EXPLICIT', content: 'Third', status: 'DONE', created_at: AT },
    { step_index: 5, type: 'PLANNER_RESPONSE', content: 'Third answer', status: 'DONE', created_at: AT }]
  const { home, node, refresh, calls, setStepCount } = await fixture(t, { presence: 'missing', nativeSteps: six.map(toNative), blockTrajectory: true, blockSteps: true })
  now += CLI_WRITE_MS + 1000
  await refresh('Lagging')
  now += 20_001
  await refresh('Still lagging')
  await until('the cut check resumed the session and asks for the snapshot', () => calls().some(driving('GetCascadeTrajectory')), 10_000)
  // agy now counts two steps past the export: a page read asks for that tail, on the session the cut check loaded.
  setStepCount(6)
  const page = node.peer.call('session.items', { session_id: SESSION }).catch(() => {})
  await until('the tail read is asked for', () => calls().some(driving('GetCascadeTrajectorySteps')), 10_000)
  writeFileSync(join(home, 'release-trajectory'), '')
  await new Promise((resolve) => setTimeout(resolve, 500))
  assert.ok(!calls().some(driving('session/close')), 'the cut check ended while the tail read still reads: no session/close yet')
  writeFileSync(join(home, 'release-steps'), '')
  await page
  await until('the last reader closes the session', () => calls().some(driving('session/close')), 10_000)
})

test('a driving call asks afresh: a CLI that opened the conversation a moment ago is not missed for a cached answer', { timeout: 30_000 }, async (t) => {
  let holder = ''
  const presenceProbe = createPresenceProbe({
    platform: 'darwin', self: process.pid, ttlMs: 60_000,
    run: async (file) => file.endsWith('lsof') ? (holder ? { code: 0, stdout: `p${holder}\n` } : { code: 1, stdout: '' }) : { code: 0, stdout: '  777   1 /usr/local/bin/agy\n' },
  })
  const { node, home } = await fixture(t, { presence: 'free', runtimeOptions: { presenceProbe } })
  const dirs = [join(home, 'config')]
  assert.equal(await presenceProbe.fresh(RAW, dirs), 'free')
  assert.equal(presenceProbe.state(RAW, dirs), 'free', 'the free answer is kept for a minute')
  holder = '777' // a terminal agy opens the conversation
  await assert.rejects(node.peer.call('session.modes', { session_id: SESSION, permission_mode: 'plan' }), (error) => error.code === 'agy_in_terminal')
})

test('a fresh answer is a promise only where it must be asked for, so a send that needs none does not yield', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-sync-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  fakeProc(join(dir, 'proc'))
  const isPromise = (value) => typeof value?.then === 'function'
  const linux = createPresenceProbe({ platform: 'linux', procDir: join(dir, 'proc'), self: 1 })
  const mac = createPresenceProbe({ platform: 'darwin', self: 1, run: async () => ({ code: 1, stdout: '' }) })
  const windows = createPresenceProbe({ platform: 'win32' })
  for (const probe of [linux, mac, windows]) assert.equal(probe.fresh(RAW, [dir]), 'missing', 'no presence file: decided at once')
  mkdirSync(join(dir, 'presence'))
  writeFileSync(join(dir, 'presence', `${RAW}.lock`), '')
  assert.ok(!isPromise(linux.fresh(RAW, [dir])), 'Linux reads at once')
  assert.ok(!isPromise(windows.fresh(RAW, [dir])), 'Windows sees the file at once')
  assert.ok(isPromise(mac.fresh(RAW, [dir])), 'macOS asks lsof')
})

test('a terminal agy that holds only a file under brain/<id> holds the conversation', (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-under-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const brain = join(dir, 'a', 'brain', RAW)
  mkdirSync(join(brain, '.system_generated', 'logs'), { recursive: true })
  mkdirSync(join(dir, 'a', 'presence'), { recursive: true })
  writeFileSync(join(dir, 'a', 'presence', `${RAW}.lock`), '')
  const transcript = join(brain, '.system_generated', 'logs', 'transcript.jsonl')
  writeFileSync(transcript, '')
  assert.deepEqual([...brainConversations([brain, brain + '/', transcript, join(brain, 'notes.md')])], [RAW])
  assert.deepEqual([...brainConversations([`${brain}x`, join(dir, 'brainy', RAW), join(dir, 'a', 'brain')])], [], 'nothing else')
  fakeProc(join(dir, 'proc'), [{ pid: 80, argv: ['/usr/local/bin/agy'], fds: [transcript] }])
  writeFileSync(join(dir, 'proc', 'locks'), '')
  const probe = createPresenceProbe({ platform: 'linux', procDir: join(dir, 'proc'), self: 1 })
  assert.equal(probe.state(RAW, [join(dir, 'a')]), 'held', 'Linux: only its transcript is open')
})

test('a presence file that cannot be read keeps the conversation open on every system (docs/lessons/agents.md)', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-presence-unreadable-'))
  // The profile's root keeps a presence file nobody can stat; agy's own root keeps a readable one.
  const readable = join(dir, 'a'), hidden = join(dir, 'b')
  mkdirSync(join(readable, 'presence'), { recursive: true })
  writeFileSync(join(readable, 'presence', `${RAW}.lock`), '')
  mkdirSync(join(hidden, 'presence'), { recursive: true })
  writeFileSync(join(hidden, 'presence', `${RAW}.lock`), '')
  chmodSync(join(hidden, 'presence'), 0)
  t.after(() => { chmodSync(join(hidden, 'presence'), 0o755); rmSync(dir, { recursive: true, force: true }) })
  try { statSync(join(hidden, 'presence', `${RAW}.lock`)); return t.skip('this user can read anything (root)') } catch {}
  const dirs = [readable, hidden]
  fakeProc(join(dir, 'proc'))
  writeFileSync(join(dir, 'proc', 'locks'), '')
  const linux = createPresenceProbe({ platform: 'linux', procDir: join(dir, 'proc'), self: 1 })
  assert.equal(linux.state(RAW, dirs), 'unknown', 'Linux: no lock held and no agy has the brain, but one presence file is unreadable')
  assert.equal(linux.state(RAW, [readable]), 'free', 'with only the readable root it is free')
  const windows = createPresenceProbe({ platform: 'win32' })
  assert.equal(windows.state(RAW, dirs), 'unknown', 'Windows: one file seen and one unreadable')
  assert.equal(cliPresence(windows.state(RAW, dirs), 1, 10 * CLI_WRITE_MS, false).open, true, 'open however quiet')
  assert.equal(windows.state(RAW, [readable]), 'unprobed')
  const mac = createPresenceProbe({ platform: 'darwin', self: 1, run: async () => ({ code: 1, stdout: '' }) })
  assert.equal(await mac.fresh(RAW, dirs), 'unknown', 'macOS: nobody holds the readable one, the other cannot be read')
})
