// A new agy sign-in reaches every resident agy acp process: agy keeps the account a process read at startup and writes it
// back at its hourly refresh, so a process started before the sign-in has to go (#10368, #17860).
import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { legacyDaemonBinOption } from '../lib/compat.js'
import { credentialStampReader, keychainStamp } from '../lib/sign-in.js'

const MODELS = [{ modelId: 'gemini-flash-high', name: 'Gemini Flash (High)' }]
const QUOTA = /Individual quota reached/
const WAIT = 8000

async function fixture(t, { tokenFile = true, quota, runtimeOptions = {}, initialToken } = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-account-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const agyDir = join(home, 'settings')
  mkdirSync(agyDir)
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({ model: 'Gemini Flash (High)' }))
  const account = (value) => writeFileSync(join(home, 'account.json'), JSON.stringify({ models: MODELS, ...value }))
  let generation = 0
  // A sign-in rewrites the CLI's account; where the CLI keeps it in a token file, that file changes too. The file only
  // stands for the credential: nothing reads what is in it.
  const writeToken = (text) => writeFileSync(join(agyDir, 'antigravity-oauth-token'), text)
  const signIn = (id, extra = {}, tokenText) => {
    account({ id, ...extra })
    if (tokenFile) writeToken(tokenText ?? `test sign-in ${++generation}`)
  }
  signIn('first', quota ? { quota } : {}, initialToken)
  const bin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-stale.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  chmodSync(bin, 0o755)
  const n = await startFakeNode(t)
  const logs = []
  const runtime = createAgyRuntime({
    home, agyDir, agyBin: bin, personadBin: join(home, 'no-personad'), [legacyDaemonBinOption]: join(home, 'no-personad'),
    stateHome: join(home, '.persona'), socketPath: n.path, log: (m) => logs.push(m),
    // Idle retirement stays out of the way; a short assistant idle time only makes the reaper look often.
    sharedAcpIdleMs: 600_000, assistantAcpIdleMs: 200, credentialCheckMs: 50,
    ...runtimeOptions,
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  const calls = () => existsSync(join(home, 'calls.jsonl'))
    ? readFileSync(join(home, 'calls.jsonl'), 'utf8').trim().split('\n').map((line) => JSON.parse(line)) : []
  const processes = () => [...new Set(calls().map((call) => call.pid))]
  const alive = (pid) => {
    try {
      process.kill(pid, 0)
      return true
    } catch {
      return false
    }
  }
  const hold = (on, tag = '') => {
    const file = join(home, tag ? `hold-${tag}` : 'hold')
    return on ? writeFileSync(file, '') : rmSync(file, { force: true })
  }
  const row = (id) => n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === id)
  const start = async (promptOrOpts = 'Work') => {
    const params = typeof promptOrOpts === 'string'
      ? { cwd: home, prompt: promptOrOpts }
      : { cwd: home, ...promptOrOpts }
    return (await n.peer.call('session.start', params)).session.session_id
  }
  const send = (id, text, extra = {}) => n.peer.call('session.send', { session_id: id, text, ...extra })
  const replied = (id, text) => until(`the reply ${text}`, () => row(id)?.last_text === text && row(id).status !== 'working', WAIT)
  const failedWithQuota = (id) => until('the quota error', () => QUOTA.test(row(id)?.turn_error || ''), WAIT)
  return { n, home, agyDir, runtime, logs, calls, processes, alive, hold, row, start, send, replied, failedWithQuota, signIn, writeToken, account }
}

test('a sign-in made while agy acp runs replaces the idle process, and the next turn runs on the new account', async (t) => {
  const f = await fixture(t)
  const id = await f.start()
  await f.replied(id, 'OK (first)')
  const [old] = f.processes()

  f.signIn('second')
  // Gone before it could refresh its token and write the first account back.
  await until('the old agy acp process to exit', () => !f.alive(old), WAIT)
  assert.ok(f.logs.some((line) => /replacing the process \(the Antigravity CLI signed in again\)/.test(line)))

  await f.send(id, 'Again')
  await f.replied(id, 'OK (second)')
  assert.equal(f.processes().length, 2)
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/cancel'), [])
})

test('a sign-in during a running turn waits for the turn to end, then replaces the process', async (t) => {
  const f = await fixture(t)
  f.hold(true)
  const id = await f.start()
  await until('the running turn', () => f.calls().some((call) => call.method === 'session/prompt'), WAIT)
  const [old] = f.processes()

  f.signIn('second')
  await until('the sign-in change to be seen', () => f.logs.some((line) => /agy sign-in changed under 1 running agy acp process/.test(line)), WAIT)
  assert.equal(f.alive(old), true, 'the running turn keeps its process')
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/cancel'), [])

  f.hold(false)
  await f.replied(id, 'OK (first)')
  await until('the old agy acp process to exit', () => !f.alive(old), WAIT)
  assert.deepEqual(f.logs.filter((line) => /prompt error/.test(line)), [])
  await f.send(id, 'Again')
  await f.replied(id, 'OK (second)')
})

test('a visible sign-in change after quota exhaustion still replaces the old worker', async (t) => {
  const f = await fixture(t, { quota: 'exhausted' })
  const id = await f.start()
  await f.failedWithQuota(id)
  f.signIn('second')
  const [old] = f.processes()
  await until('the old agy acp process to exit', () => !f.alive(old), WAIT)
  assert.ok(f.logs.some((line) => /replacing the process \(the Antigravity CLI signed in again\)/.test(line)))

  await f.send(id, 'Again')
  await f.replied(id, 'OK (second)')
  assert.equal(f.processes().length, 2)
})

test('quota alone never replaces a worker even when a credential stamp is unavailable', async (t) => {
  const f = await fixture(t, { tokenFile: false, quota: 'exhausted' })
  const id = await f.start({})
  await f.send(id, '/compact', { silent_compaction: true })
  const result = await until('silent compact result', () => f.n.last('session.compaction.settled'), WAIT)
  assert.equal(result.session_id, id)
  assert.match(result.error, QUOTA)
  const [old] = f.processes()

  for (const text of ['Again', 'And again']) {
    await f.send(id, text)
    await until(`the quota error after ${text}`, () => f.calls().filter((call) => call.method === 'session/prompt').length === (text === 'Again' ? 2 : 3), WAIT)
    await until('the turn to settle', () => f.row(id)?.status !== 'working', WAIT)
  }
  assert.deepEqual(f.processes(), [old])
  assert.equal(f.alive(old), true)
  assert.deepEqual(f.logs.filter((line) => /replacing the process/.test(line)), [])
})

test('the sign-in stamp follows who the token file belongs to, not each rewrite of it', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-stamp-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const read = credentialStampReader({ agyDir: dir })
  const token = (email, refresh, access) => JSON.stringify({ token: { access_token: access, refresh_token: refresh, expires_in: 3599 }, id_token_email: email })
  assert.equal(await read(), 'none')
  writeFileSync(join(dir, 'antigravity-oauth-token'), token('me@example.com', 'refresh-1', 'access-1'))
  const first = await read()
  assert.match(first, /^account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  assert.doesNotMatch(first, /me@example|refresh-1|access-1/, 'the stamp never holds the token in the clear')
  // The hourly refresh: a new access token for the same account.
  writeFileSync(join(dir, 'antigravity-oauth-token'), token('me@example.com', 'refresh-1', 'access-2'))
  assert.equal(await read(), first)
  writeFileSync(join(dir, 'antigravity-oauth-token'), token('other@example.com', 'refresh-2', 'access-3'))
  assert.notEqual(await read(), first)
  // A token that does not parse still changes the stamp when its content changes.
  writeFileSync(join(dir, 'antigravity-oauth-token'), 'one')
  const opaque = await read()
  assert.match(opaque, /^content:[0-9a-f]{16}$/)
  writeFileSync(join(dir, 'antigravity-oauth-token'), 'second')
  assert.notEqual(await read(), opaque)
})

test('the keychain identity reads the secret only when the item dates change, and ignores a same-account refresh', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-keychain-id-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const calls = join(dir, 'calls')
  const state = join(dir, 'state')
  const program = join(dir, 'security')
  // The fake item: line 1 of state is its mdat, line 2 its stored value.
  writeFileSync(program, [
    '#!/bin/sh',
    `echo "$@" >> '${calls}'`,
    `mdat=$(sed -n 1p '${state}'); value=$(sed -n 2p '${state}')`,
    'case "$*" in *" -w") printf "%s\\n" "$value" ;;',
    '*) echo "    \\"cdat\\"<timedate>=0x00  \\"20261112163904Z\\\\000\\""; echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\"" ;; esac',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)
  const keyring = (email, refresh, access) => 'go-keyring-base64:' + Buffer.from(JSON.stringify({ token: { access_token: access, refresh_token: refresh }, id_token_email: email })).toString('base64')
  const item = (mdat, value) => writeFileSync(state, `${mdat}\n${value}\n`)
  const secretReads = () => readFileSync(calls, 'utf8').trim().split('\n').filter((line) => line.endsWith(' -w')).length
  const read = credentialStampReader({ agyDir: dir, keychain: true, platform: 'darwin', security: { program } })

  item('20261202055253Z', keyring('me@example.com', 'refresh-1', 'access-1'))
  const first = await read()
  assert.match(first, /^account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  assert.equal(await read(), first)
  assert.equal(secretReads(), 1, 'unchanged dates do not read the secret again')

  item('20261202065253Z', keyring('me@example.com', 'refresh-1', 'access-2'))
  assert.equal(await read(), first, 'the hourly refresh is not a new sign-in')
  assert.equal(secretReads(), 2)

  item('20261202070000Z', keyring('other@example.com', 'refresh-2', 'access-3'))
  assert.notEqual(await read(), first, 'another account is')
})

test('unreadable keychain secret falls back to cdat only so hourly mdat refreshes do not flap, while preserving sign-out and new cdat transitions', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-keychain-cdat-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const calls = join(dir, 'calls')
  const state = join(dir, 'state')
  const program = join(dir, 'security')
  writeFileSync(program, [
    '#!/bin/sh',
    `echo "$@" >> '${calls}'`,
    `mode=$(sed -n 1p '${state}')`,
    `cdat=$(sed -n 2p '${state}')`,
    `mdat=$(sed -n 3p '${state}')`,
    'if [ "$mode" = "none" ]; then exit 44; fi',
    'case "$*" in',
    '  *" -w") exit 1 ;;',
    '  *) [ -n "$cdat" ] && echo "    \\"cdat\\"<timedate>=0x00  \\"${cdat}\\\\000\\""; echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\"" ;;',
    'esac',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)
  const setState = (mode, cdat, mdat) => writeFileSync(state, `${mode}\n${cdat}\n${mdat}\n`)
  const secretReads = () => readFileSync(calls, 'utf8').trim().split('\n').filter((line) => line.endsWith(' -w')).length
  const read = credentialStampReader({ agyDir: dir, keychain: true, platform: 'darwin', security: { program } })

  setState('present', '20261112163904Z', '20261202055253Z')
  const first = await read()
  assert.equal(first, 'keychain:cdat:20261112163904Z')
  assert.equal(await read(), first)
  assert.equal(secretReads(), 1, 'unchanged dates reuse cdat fallback without re-running security -w')

  // Hourly access-token refresh changes mdat while cdat stays constant -> stamp stays identical.
  setState('present', '20261112163904Z', '20261202065253Z')
  assert.equal(await read(), first)
  setState('present', '20261112163904Z', '20261202075253Z')
  assert.equal(await read(), first)
  assert.equal(secretReads(), 3)

  // Sign-out (exit 44) transitions cleanly to none.
  setState('none', '', '')
  assert.equal(await read(), 'none')

  // Re-signing in with a newly created item (new cdat) changes the stamp.
  setState('present', '20261203120000Z', '20261203120000Z')
  const second = await read()
  assert.equal(second, 'keychain:cdat:20261203120000Z')
  assert.notEqual(second, first)

  // Missing cdat falls back to full dates stamp without crashing.
  setState('present', '', '20261203130000Z')
  assert.equal(await read(), 'keychain::20261203130000Z')
})

test('the keychain stamp is the item dates from security, never its secret', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-keychain-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const args = join(dir, 'args')
  const unifiedSessionPath = join(dir, 'no-unified-session')
  const security = (body) => {
    const program = join(dir, 'security')
    writeFileSync(program, `#!/bin/sh\necho "$@" >> '${args}'\n${body}\n`)
    chmodSync(program, 0o755)
    return { program, unifiedSessionPath }
  }
  const item = [
    'keychain: "/Users/me/Library/Keychains/login.keychain-db"',
    'class: "genp"',
    'attributes:',
    '    "acct"<blob>="antigravity"',
    '    "cdat"<timedate>=0x32303236313131323136333930345A00  "20261112163904Z\\000"',
    '    "mdat"<timedate>=0x32303236313132383130353334305A00  "20261128105340Z\\000"',
    '    "svce"<blob>="gemini"',
  ].map((line) => `echo '${line}'`).join('\n')
  assert.equal(await keychainStamp(security(item)), 'keychain:20261112163904Z:20261128105340Z')
  assert.equal(await keychainStamp(security('exit 44')), 'keychain:none')
  assert.equal(await keychainStamp(security('exit 1')), null, 'a failed read is unknown, not a sign-in change')
  assert.deepEqual(readFileSync(args, 'utf8').trim().split('\n'), [
    'find-generic-password -s gemini -a antigravity',
    'find-generic-password -s gemini -a antigravity',
    'find-generic-password -s gemini -a antigravity-unified',
    'find-generic-password -s gemini -a antigravity',
  ])
  const unread = await credentialStampReader({ agyDir: dir, keychain: true, platform: 'darwin', security: security('exit 1') })()
  assert.equal(unread, null)
})

const oauthJson = (email, refresh, access) => JSON.stringify({
  token: { access_token: access, refresh_token: refresh, expires_in: 3599 },
  id_token_email: email,
})

test('cross-account switch replaces idle old-account process immediately and force-replaces busy process after signInGraceMs', async (t) => {
  const f = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 180,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })
  const idleDir = join(f.home, 'dir-idle')
  const busyDir = join(f.home, 'dir-busy')
  mkdirSync(idleDir)
  mkdirSync(busyDir)

  const idleId = await f.start({ cwd: idleDir, prompt: 'Quick' })
  await f.replied(idleId, 'OK (first)')
  const [idlePid] = f.processes()

  f.hold(true, 'first')
  const busyId = await f.start({ cwd: busyDir, prompt: 'Long' })
  await until('busy prompt running on second worker', () => f.processes().length === 2 && f.calls().some((c) => c.method === 'session/prompt' && c.pid !== idlePid), WAIT)
  const busyPid = f.processes().find((pid) => pid !== idlePid)
  assert.equal(f.alive(idlePid), true)
  assert.equal(f.alive(busyPid), true)

  f.signIn('second', {}, oauthJson('beta@example.com', 'refresh-beta', 'access-b1'))
  await until('idle old-account worker exits promptly', () => !f.alive(idlePid), WAIT)
  await until('busy old-account worker force-replaced after grace', () => !f.alive(busyPid), WAIT)
  await until('aborted busy turn settles cleanly with stopped error', () => {
    const r = f.row(busyId)
    return r && r.status !== 'working' && r.turn_error === 'the Antigravity CLI signed in again' && r.turn_error_kind === 'stopped'
  }, WAIT)
  await until('runtime returns to idle with zero leaked workers', () => f.runtime.idle() && f.runtime._debugStats().sharedResidentCount === 0, WAIT)

  f.hold(false, 'first')
  await f.send(busyId, 'Continue on new account')
  await f.replied(busyId, 'OK (second)')
  assert.equal(f.processes().length, 3)
  assert.equal(f.runtime._debugStats().clientCount, 2)
})

test('busy assistant worker on old account is force-replaced after signInGraceMs and next turn runs on new account', async (t) => {
  const f = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 120,
      assistantAcpIdleMs: 600_000,
    },
  })
  f.hold(true, 'first')
  const id = await f.start({ assistant: true, prompt: 'Long assistant work' })
  await until('assistant prompt running', () => f.calls().some((c) => c.method === 'session/prompt'), WAIT)
  const [oldPid] = f.processes()
  assert.equal(f.alive(oldPid), true)

  f.signIn('second', {}, oauthJson('beta@example.com', 'refresh-beta', 'access-b1'))
  await until('busy assistant worker force-replaced after grace', () => !f.alive(oldPid), WAIT)
  await until('assistant turn settled cleanly', () => f.row(id)?.status !== 'working' && f.row(id)?.turn_error_kind === 'stopped', WAIT)
  await until('no leaked assistant workers remain', () => f.runtime.idle() && f.runtime._debugStats().clientCount === 1, WAIT)

  f.hold(false, 'first')
  await f.send(id, 'Resume assistant', { assistant: true })
  await f.replied(id, 'OK (second)')
  assert.equal(f.processes().length, 2)
})

test('Verification Required replaces only the agy acp process that reported it', async (t) => {
  const f = await fixture(t, { tokenFile: false, runtimeOptions: { assistantAcpIdleMs: 600_000 } })
  const asst = await f.start({ assistant: true, prompt: 'Assistant work' })
  await f.replied(asst, 'OK (first)')
  const [idle] = f.processes()

  f.account({ id: 'second', quota: 'verify' })
  const id = await f.start()
  await until('the verification error', () => /Verification Required/.test(f.row(id)?.turn_error || ''), WAIT)
  const failed = f.processes().find((pid) => pid !== idle)
  await until('the failed agy acp process to exit', () => !f.alive(failed), WAIT)
  assert.ok(f.logs.some((line) => /replacing the process \(agy reported a sign-in error\)/.test(line)))
  assert.equal(f.alive(idle), true, 'the idle assistant process keeps running')
})

test('a Verification Required that keeps coming back replaces the process only once per accountRecycleMs', async (t) => {
  const f = await fixture(t, { tokenFile: false, quota: 'verify' })
  const id = await f.start()
  await until('the verification error', () => /Verification Required/.test(f.row(id)?.turn_error || ''), WAIT)
  const [old] = f.processes()
  await until('the first replacement', () => !f.alive(old), WAIT)

  for (const text of ['Again', 'And again']) {
    await f.send(id, text)
    await until(`the verification error after ${text}`, () => f.calls().filter((call) => call.method === 'session/prompt').length === (text === 'Again' ? 2 : 3), WAIT)
    await until('the turn to settle', () => f.row(id)?.status !== 'working', WAIT)
  }
  assert.equal(f.processes().length, 2, 'the fresh process on the same account stays')
  assert.equal(f.logs.filter((line) => /replacing the process/.test(line)).length, 1)
})

test('new start and new turn during sign-in grace window use fresh new-account worker instead of stale old-account worker', async (t) => {
  const f = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 2500,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })
  const existingId = await f.start({ cwd: f.home, prompt: 'First' })
  await f.replied(existingId, 'OK (first)')
  const [oldPid] = f.processes()

  f.hold(true, 'first')
  const busyId = await f.start({ cwd: f.home, prompt: 'Hold on old account' })
  await until('second prompt holding on old worker', () => f.calls().filter((c) => c.method === 'session/prompt' && c.pid === oldPid).length === 2, WAIT)

  f.signIn('second', {}, oauthJson('beta@example.com', 'refresh-beta', 'access-b1'))
  await until('sign-in change detected', () => f.logs.some((line) => /agy sign-in changed under 1 running agy acp process/.test(line)), WAIT)
  assert.equal(f.alive(oldPid), true, 'old worker is still inside its grace window')

  // Both an existing idle session in the same cwd and a brand-new session must bypass the stale worker.
  await f.send(existingId, 'Run on new account while old drains')
  await f.replied(existingId, 'OK (second)')
  const freshId = await f.start({ cwd: f.home, prompt: 'Fresh session during grace' })
  await f.replied(freshId, 'OK (second)')
  const freshPids = f.calls()
    .filter((c) => c.method === 'session/prompt' && c.pid !== oldPid)
    .map((c) => c.pid)
  assert.ok(freshPids.length >= 2, 'new turns ran on fresh account-B worker')
  assert.equal(f.alive(oldPid), true, 'old worker stayed alive while grace window had not elapsed')

  f.hold(false, 'first')
  await f.replied(busyId, 'OK (first)')
  await until('old worker exits cleanly once its turn finishes', () => !f.alive(oldPid), WAIT)
})

test('same-account hourly access-token refresh triggers zero replacements and leaves busy processes untouched', async (t) => {
  const f = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 80,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })
  const idleDir = join(f.home, 'same-idle')
  const busyDir = join(f.home, 'same-busy')
  mkdirSync(idleDir)
  mkdirSync(busyDir)

  const idleId = await f.start({ cwd: idleDir, prompt: 'Idle' })
  await f.replied(idleId, 'OK (first)')
  const [idlePid] = f.processes()

  f.hold(true, 'first')
  const busyId = await f.start({ cwd: busyDir, prompt: 'Busy' })
  await until('busy worker running', () => f.processes().length === 2, WAIT)
  const busyPid = f.processes().find((pid) => pid !== idlePid)

  f.writeToken(oauthJson('alpha@example.com', 'refresh-alpha', 'access-2'))
  await new Promise((r) => setTimeout(r, 120))
  f.writeToken(oauthJson('alpha@example.com', 'refresh-alpha', 'access-3'))
  await new Promise((r) => setTimeout(r, 180))

  assert.equal(f.alive(idlePid), true, 'idle process stays alive across same-account refresh')
  assert.equal(f.alive(busyPid), true, 'busy process stays alive across same-account refresh')
  assert.deepEqual(f.logs.filter((line) => /sign-in changed|replacing the process/.test(line)), [])

  f.hold(false, 'first')
  await f.replied(busyId, 'OK (first)')
})

test('stale-process token reversion back to retired account preserves healthy new-account processes and kills remaining old process', async (t) => {
  const tokenA1 = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenA2 = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a2')
  const tokenB1 = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA1,
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 4000,
      reversionGuardMs: 200,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })

  f.hold(true, 'first')
  const oldId = await f.start({ cwd: f.home, prompt: 'Held on account A' })
  await until('old account-A prompt holding', () => f.calls().some((c) => c.method === 'session/prompt'), WAIT)
  const [oldPid] = f.processes()

  f.signIn('second', {}, tokenB1)
  await until('switch to B observed', () => f.logs.some((line) => /agy sign-in changed under 1 running agy acp process/.test(line)), WAIT)

  const newId = await f.start({ cwd: f.home, prompt: 'Work on account B' })
  await f.replied(newId, 'OK (second)')
  const newPid = f.processes().find((pid) => pid !== oldPid)
  assert.ok(newPid && f.alive(newPid))
  assert.equal(f.alive(oldPid), true)

  // Simulate old account-A process refreshing its access token and overwriting the token file back to A!
  f.account({ id: 'first' })
  f.writeToken(tokenA2)

  await until('reversion warning logged', () => f.logs.some((line) => /agy sign-in reverted to retired stamp [0-9a-f]{8}/.test(line)), WAIT)
  await until('remaining old account-A process force-terminated immediately on reversion', () => !f.alive(oldPid), WAIT)
  assert.equal(f.alive(newPid), true, 'healthy account-B process must NOT be killed')

  // Wait past reversionGuardMs while the unchanged poisoned A token remains on disk: account-B process must stay preserved.
  await new Promise((r) => setTimeout(r, 320))
  assert.equal(f.alive(newPid), true, 'healthy account-B process stays alive even past guard window while poisoned token stays unchanged')
  assert.equal(f.logs.filter((line) => /agy sign-in reverted to retired stamp/.test(line)).length, 1, 'reversion warning is not spammed')
  for (const line of f.logs) {
    assert.doesNotMatch(line, /alpha@example|beta@example|refresh-alpha|refresh-beta|access-a|access-b/, 'logs never contain plaintext emails or tokens')
  }

  await f.send(newId, 'Still on B')
  await f.replied(newId, 'OK (second)')
  assert.equal(f.processes().length, 2, 'follow-up turn reused preserved healthy account-B worker')
  assert.ok(f.row(oldId)?.status !== 'working')
})

test('post-exit stale-process reversion inside reversionGuardMs still preserves healthy new-account process', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 60_000,
      signInGraceMs: 4000,
      reversionGuardMs: 2000,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })

  f.hold(true, 'first')
  const oldId = await f.start({ cwd: f.home, prompt: 'Held on A' })
  await until('old process prompt running', () => f.calls().some((c) => c.method === 'session/prompt'), WAIT)
  const [oldPid] = f.processes()

  f.signIn('second', {}, tokenB)
  await f.runtime._checkCredentials(true)
  await until('switch to B observed', () => f.logs.some((line) => /agy sign-in changed under 1 running agy acp process/.test(line)), WAIT)

  const newId = await f.start({ cwd: f.home, prompt: 'On B' })
  await f.replied(newId, 'OK (second)')
  const newPid = f.processes().find((pid) => pid !== oldPid)
  assert.equal(f.alive(newPid), true)

  // Simulate oldPid writing A back to disk right before exiting, before any post-exit check sees clean B.
  f.account({ id: 'first' })
  f.writeToken(oauthJson('alpha@example.com', 'refresh-alpha', 'access-a2'))
  f.hold(false, 'first')
  await f.replied(oldId, 'OK (first)')
  await until('old process exited after its late write', () => !f.alive(oldPid), WAIT)

  await f.runtime._checkCredentials(true)
  await until('post-exit reversion warning logged', () => f.logs.some((line) => /agy sign-in reverted to retired stamp/.test(line)), WAIT)
  assert.equal(f.alive(newPid), true, 'healthy account-B process preserved across post-exit reversion race')

  await f.send(newId, 'Still B')
  await f.replied(newId, 'OK (second)')
  assert.equal(f.processes().length, 2)
})

test('genuine intentional switch back A -> B -> A works when old-A exited before switch and after reversionGuardMs expires', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')

  // Case 1: old-A already exited cleanly before A -> B; immediate B -> A switch works even with long reversionGuardMs.
  const f1 = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      sharedAcpIdleMs: 120,
      credentialCheckMs: 30,
      reversionGuardMs: 5_000,
      assistantAcpIdleMs: 600_000,
    },
  })
  const id1 = await f1.start({ cwd: f1.home, prompt: 'On A' })
  await f1.replied(id1, 'OK (first)')
  const [pidA1] = f1.processes()
  await until('old A exits idle before switch', () => !f1.alive(pidA1), WAIT)

  f1.signIn('second', {}, tokenB)
  await f1.send(id1, 'On B')
  await f1.replied(id1, 'OK (second)')
  const pidB1 = f1.processes().find((pid) => pid !== pidA1)
  // B ran as its own process. It may already have idled out: sharedAcpIdleMs is 120 ms here so that old A exits
  // before the switch, and a slow runner can pass that between the reply and this line.
  assert.ok(pidB1, 'the B turn ran in a new agy process')

  f1.signIn('first', {}, tokenA)
  await until('intentional B -> A switch replaces B immediately when no A was alive during A -> B', () => !f1.alive(pidB1), WAIT)
  await f1.send(id1, 'Back on A')
  await f1.replied(id1, 'OK (first)')

  // Case 2: old-A was alive during A -> B, exited cleanly without reverting, and reversionGuardMs expired -> intentional B -> A works.
  const f2 = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      sharedAcpIdleMs: 600_000,
      credentialCheckMs: 30,
      signInGraceMs: 200,
      reversionGuardMs: 160,
      assistantAcpIdleMs: 600_000,
    },
  })
  const id2 = await f2.start({ cwd: f2.home, prompt: 'On A' })
  await f2.replied(id2, 'OK (first)')
  const [pidA2] = f2.processes()

  f2.signIn('second', {}, tokenB)
  await until('old A exits cleanly', () => !f2.alive(pidA2), WAIT)
  await f2.send(id2, 'On B')
  await f2.replied(id2, 'OK (second)')
  const pidB2 = f2.processes().find((pid) => pid !== pidA2)

  // Wait past reversionGuardMs with clean B on disk.
  await new Promise((r) => setTimeout(r, 240))
  f2.signIn('first', {}, tokenA)
  await until('intentional B -> A switch works once reversionGuardMs elapsed', () => !f2.alive(pidB2), WAIT)
  await f2.send(id2, 'Back on A after guard')
  await f2.replied(id2, 'OK (first)')
})

test('on darwin, an active valid token file ignores idle or unreadable macOS Keychain items and falls back when file is absent or empty', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-darwin-coexist-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const calls = join(dir, 'security-calls')
  const state = join(dir, 'keychain-state')
  const program = join(dir, 'security')
  writeFileSync(program, [
    '#!/bin/sh',
    `echo "$@" >> '${calls}'`,
    `mode=$(sed -n 1p '${state}')`,
    `mdat=$(sed -n 2p '${state}')`,
    `value=$(sed -n 3p '${state}')`,
    'if [ "$mode" = "fail" ]; then exit 1; fi',
    'case "$*" in',
    '  *" -w") if [ "$mode" = "no-secret" ]; then exit 1; fi; printf "%s\\n" "$value" ;;',
    '  *) echo "    \\"cdat\\"<timedate>=0x00  \\"20261112163904Z\\\\000\\""; echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\"" ;;',
    'esac',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)
  const setKeychain = (mode, mdat, value = '') => writeFileSync(state, `${mode}\n${mdat}\n${value}\n`)
  const securityCalls = () => existsSync(calls) ? readFileSync(calls, 'utf8').trim().split('\n').filter(Boolean).length : 0
  const keyring = (email, refresh, access) => 'go-keyring-base64:' + Buffer.from(oauthJson(email, refresh, access)).toString('base64')
  const tokenPath = join(dir, 'antigravity-oauth-token')

  const read = credentialStampReader({ agyDir: dir, keychain: true, platform: 'darwin', security: { program }, env: {} })

  // Valid token file active: Keychain changes, unreadable -w, and security failure must all be ignored.
  writeFileSync(tokenPath, oauthJson('file-user@example.com', 'refresh-file-1', 'access-1'))
  setKeychain('ok', '20261202055253Z', keyring('kc-user@example.com', 'refresh-kc-1', 'access-kc-1'))
  const first = await read()
  assert.match(first, /^account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  assert.equal(securityCalls(), 0, 'security CLI is not even called when valid token file is active')

  // Keychain mutates hourly or fails completely -> stamp stays identical.
  setKeychain('no-secret', '20261202065253Z', '')
  assert.equal(await read(), first)
  setKeychain('fail', '20261202075253Z', '')
  assert.equal(await read(), first)
  // Same-account file refresh keeps stamp identical; cross-account file switch changes stamp.
  writeFileSync(tokenPath, oauthJson('file-user@example.com', 'refresh-file-1', 'access-2'))
  assert.equal(await read(), first)
  writeFileSync(tokenPath, oauthJson('file-user-2@example.com', 'refresh-file-2', 'access-3'))
  const second = await read()
  assert.notEqual(second, first)
  assert.equal(securityCalls(), 0)

  // Empty or truncated/corrupted JSON token file falls back to Keychain in auto mode.
  writeFileSync(tokenPath, '{}')
  setKeychain('ok', '20261202080000Z', keyring('kc-user@example.com', 'refresh-kc-1', 'access-kc-1'))
  const emptyFallback = await read()
  assert.match(emptyFallback, /^content:[0-9a-f]{16} account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  assert.ok(securityCalls() > 0)

  writeFileSync(tokenPath, '{truncated-json')
  const corruptFallback = await read()
  assert.match(corruptFallback, /^content:[0-9a-f]{16} account:[0-9a-f]{16}:[0-9a-f]{16}$/)

  // Absent token file tracks Keychain normally (and returns null when security fails).
  rmSync(tokenPath)
  const kcFirst = await read()
  assert.match(kcFirst, /^account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  setKeychain('ok', '20261202090000Z', keyring('kc-other@example.com', 'refresh-kc-2', 'access-kc-2'))
  const kcSecond = await read()
  assert.notEqual(kcSecond, kcFirst)
  setKeychain('fail', '20261202100000Z', '')
  assert.equal(await read(), null)

  // Explicit AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1 stays on file storage even when file is absent, empty, or corrupted, and Keychain fails.
  const callsBeforeForce = securityCalls()
  const readForced = credentialStampReader({
    agyDir: dir, keychain: true, platform: 'darwin', security: { program },
    env: { AGY_CLI_FORCE_FILE_TOKEN_STORAGE: '1' },
  })
  assert.equal(await readForced(), 'none')
  writeFileSync(tokenPath, '{}')
  assert.match(await readForced(), /^content:[0-9a-f]{16}$/)
  writeFileSync(tokenPath, '{truncated-json')
  assert.match(await readForced(), /^content:[0-9a-f]{16}$/)
  assert.equal(securityCalls(), callsBeforeForce, 'explicit FORCE_FILE=1 never invokes security CLI')

  // Explicit AGY_CLI_FORCE_FILE_TOKEN_STORAGE=0 respects opt-out, tracks Keychain canonical identity, and ignores stray token file changes.
  writeFileSync(tokenPath, oauthJson('file-user@example.com', 'refresh-file-1', 'access-1'))
  setKeychain('ok', '20261202110000Z', keyring('kc-other@example.com', 'refresh-kc-2', 'access-kc-2'))
  const readOptOut = credentialStampReader({
    agyDir: dir, keychain: true, platform: 'darwin', security: { program },
    env: { AGY_CLI_FORCE_FILE_TOKEN_STORAGE: '0' },
  })
  const optOutStamp = await readOptOut()
  assert.equal(optOutStamp, kcSecond)
  assert.notEqual(optOutStamp, first)
  writeFileSync(tokenPath, oauthJson('kc-other@example.com', 'refresh-kc-2', 'access-stray'))
  assert.equal(await readOptOut(), optOutStamp, 'mode=off ignores stray same-account file writes')
  writeFileSync(tokenPath, oauthJson('other-stray@example.com', 'refresh-stray', 'access-stray-2'))
  assert.equal(await readOptOut(), optOutStamp, 'mode=off ignores stray different-account file writes')
  rmSync(tokenPath)
  assert.equal(await readOptOut(), optOutStamp, 'mode=off ignores stray file deletions')
})

test('same-account transition across token file and macOS Keychain keeps canonical stamp and zero agy acp replacements, while cross-account or full sign-out replaces', async (t) => {
  const scratch = mkdtempSync(join(tmpdir(), 'agy-canonical-rt-'))
  t.after(() => rmSync(scratch, { recursive: true, force: true }))
  const state = join(scratch, 'kc-state')
  const program = join(scratch, 'security')
  writeFileSync(program, [
    '#!/bin/sh',
    `mode=$(sed -n 1p '${state}')`,
    `mdat=$(sed -n 2p '${state}')`,
    `value=$(sed -n 3p '${state}')`,
    'if [ "$mode" = "none" ]; then exit 44; fi',
    'case "$*" in',
    '  *" -w") printf "%s\\n" "$value" ;;',
    '  *) echo "    \\"cdat\\"<timedate>=0x00  \\"20261112163904Z\\\\000\\""; echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\"" ;;',
    'esac',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)
  const setKeychain = (mode, mdat, value = '') => writeFileSync(state, `${mode}\n${mdat}\n${value}\n`)
  const keyring = (email, refresh, access) => 'go-keyring-base64:' + Buffer.from(oauthJson(email, refresh, access)).toString('base64')

  // 1. Direct reader check: coexist -> delete file -> recreate file for same account produces identical canonical stamp.
  const unitDir = join(scratch, 'unit-agy')
  mkdirSync(unitDir)
  const unitTokenPath = join(unitDir, 'antigravity-oauth-token')
  const read = credentialStampReader({ agyDir: unitDir, keychain: true, platform: 'darwin', security: { program }, env: {} })
  writeFileSync(unitTokenPath, oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1'))
  setKeychain('ok', '20261202050000Z', keyring('alpha@example.com', 'refresh-alpha', 'access-a2'))
  const sCoexist = await read()
  assert.match(sCoexist, /^account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  rmSync(unitTokenPath)
  const sKeychainOnly = await read()
  assert.equal(sKeychainOnly, sCoexist, 'deleting token file when Keychain holds same account keeps canonical stamp')
  writeFileSync(unitTokenPath, oauthJson('alpha@example.com', 'refresh-alpha', 'access-a3'))
  const sRecreated = await read()
  assert.equal(sRecreated, sCoexist, 'recreating token file for same account keeps canonical stamp')

  // 2. Runtime check: coexist -> delete file -> recreate file triggers zero replacements/kills.
  setKeychain('ok', '20261202050000Z', keyring('alpha@example.com', 'refresh-alpha', 'access-a2'))
  let stampReader
  const f = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 120,
      assistantAcpIdleMs: 600_000,
      readCredentialStamp: () => stampReader(),
    },
  })
  const tokenPath = join(f.agyDir, 'antigravity-oauth-token')
  stampReader = credentialStampReader({ agyDir: f.agyDir, keychain: true, platform: 'darwin', security: { program }, env: {} })

  const id = await f.start({ cwd: f.home, prompt: 'Initial on alpha' })
  await f.replied(id, 'OK (first)')
  const [pidA] = f.processes()

  rmSync(tokenPath)
  await f.runtime._checkCredentials(true)
  await new Promise((r) => setTimeout(r, 90))
  writeFileSync(tokenPath, oauthJson('alpha@example.com', 'refresh-alpha', 'access-a3'))
  await f.runtime._checkCredentials(true)
  await new Promise((r) => setTimeout(r, 90))

  assert.equal(f.alive(pidA), true, 'same-account file delete/recreate must not replace agy acp')
  assert.deepEqual(f.logs.filter((line) => /sign-in changed|replacing the process/.test(line)), [])

  // 3. File deleted while Keychain holds a different account B -> stamp changes immediately and replaces agy acp.
  f.account({ id: 'second' })
  setKeychain('ok', '20261202060000Z', keyring('beta@example.com', 'refresh-beta', 'access-b1'))
  rmSync(tokenPath)
  await f.runtime._checkCredentials(true)
  await until('old alpha worker exits after switching to Keychain beta', () => !f.alive(pidA), WAIT)

  await f.send(id, 'Now on beta')
  await f.replied(id, 'OK (second)')
  const pidB = f.processes().find((pid) => pid !== pidA)
  assert.ok(pidB && f.alive(pidB))

  // 4. Signing out both file (absent) and Keychain (exit 44) transitions cleanly to none and replaces agy acp.
  setKeychain('none', '', '')
  assert.equal(await stampReader(), 'none')
  await f.runtime._checkCredentials(true)
  await until('beta worker exits after full sign-out', () => !f.alive(pidB), WAIT)
})

test('runtime on darwin with valid token file ignores stale Keychain changes without restarting agy acp', async (t) => {
  const scratch = mkdtempSync(join(tmpdir(), 'agy-darwin-rt-'))
  t.after(() => rmSync(scratch, { recursive: true, force: true }))
  const state = join(scratch, 'kc-state')
  const program = join(scratch, 'security')
  writeFileSync(program, [
    '#!/bin/sh',
    `mdat=$(sed -n 1p '${state}')`,
    'case "$*" in *" -w") exit 1 ;; *) echo "    \\"cdat\\"<timedate>=0x00  \\"20261112163904Z\\\\000\\""; echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\"" ;; esac',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)
  writeFileSync(state, '20261202050000Z\n')

  let agyDirRef
  let stampReader
  const f = await fixture(t, {
    initialToken: oauthJson('file-user@example.com', 'refresh-file-1', 'access-1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      assistantAcpIdleMs: 600_000,
      readCredentialStamp: () => stampReader(),
    },
  })
  agyDirRef = f.agyDir
  stampReader = credentialStampReader({ agyDir: agyDirRef, keychain: true, platform: 'darwin', security: { program }, env: {} })

  const id = await f.start({ cwd: f.home, prompt: 'Initial' })
  await f.replied(id, 'OK (first)')
  const [pid] = f.processes()

  // Simulate hourly Keychain mdat changes while -w is unreadable (LaunchAgent scenario).
  writeFileSync(state, '20261202060000Z\n')
  await new Promise((r) => setTimeout(r, 120))
  writeFileSync(state, '20261202070000Z\n')
  await new Promise((r) => setTimeout(r, 120))

  assert.equal(f.alive(pid), true, 'running process must NOT restart on idle Keychain mdat changes')
  assert.deepEqual(f.logs.filter((line) => /sign-in changed|replacing the process/.test(line)), [])
})

test('new shared and assistant workers spawned right after switch inside a long credentialCheckMs window are stamped on the new account', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 60_000,
      signInGraceMs: 200,
      sharedAcpMax: 6,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })
  const dirA = join(f.home, 'dir-a')
  const dirB = join(f.home, 'dir-b')
  mkdirSync(dirA)
  mkdirSync(dirB)

  const idA = await f.start({ cwd: dirA, prompt: 'Start on A' })
  await f.replied(idA, 'OK (first)')
  const [pidA] = f.processes()

  // Switch credentials on disk while the 60s poll window has not elapsed, then immediately spawn both a shared and an assistant worker on B.
  f.signIn('second', {}, tokenB)
  const idSharedB = await f.start({ cwd: dirB, prompt: 'Shared on B' })
  await f.replied(idSharedB, 'OK (second)')
  const idAsstB = await f.start({ assistant: true, prompt: 'Assistant on B' })
  await f.replied(idAsstB, 'OK (second)')

  const pids = f.processes()
  assert.equal(pids.length, 3)
  const pidSharedB = f.calls().find((c) => c.method === 'session/prompt' && c.pid !== pidA)?.pid
  const pidAsstB = pids.find((pid) => pid !== pidA && pid !== pidSharedB)
  assert.ok(pidSharedB && pidAsstB)

  // Forced credential check must retire ONLY pidA and keep both healthy account-B workers alive.
  await f.runtime._checkCredentials(true)
  await until('old account-A worker exits', () => !f.alive(pidA), WAIT)
  assert.equal(f.alive(pidSharedB), true, 'new shared account-B worker must not be misclassified as account A')
  assert.equal(f.alive(pidAsstB), true, 'new assistant account-B worker must not be misclassified as account A')

  await f.send(idSharedB, 'Follow up shared B')
  await f.replied(idSharedB, 'OK (second)')
  await f.send(idAsstB, 'Follow up assistant B', { assistant: true })
  await f.replied(idAsstB, 'OK (second)')
  assert.equal(f.processes().length, 3, 'both account-B workers stayed resident and reused their PIDs')
})

test('recovering from poisoned reversion replaces only the poisoned worker and promotes healthy target-account workers in place', async (t) => {
  const tokenA1 = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenA2 = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a2')
  const tokenB1 = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const tokenB2 = oauthJson('beta@example.com', 'refresh-beta', 'access-b2')
  const f = await fixture(t, {
    initialToken: tokenA1,
    runtimeOptions: {
      credentialCheckMs: 60_000,
      signInGraceMs: 4000,
      reversionGuardMs: 60_000,
      sharedAcpMax: 6,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })
  const dirA = join(f.home, 'dir-old-a')
  const dirB = join(f.home, 'dir-extra-b')
  const dirPoison = join(f.home, 'dir-poison')
  mkdirSync(dirA)
  mkdirSync(dirB)
  mkdirSync(dirPoison)

  f.hold(true, 'first')
  const oldId = await f.start({ cwd: dirA, prompt: 'Held A' })
  await until('old account-A worker running', () => f.calls().some((c) => c.method === 'session/prompt'), WAIT)
  const [oldPid] = f.processes()

  f.signIn('second', {}, tokenB1)
  await f.runtime._checkCredentials(true)
  await until('switch to B logged', () => f.logs.some((line) => /agy sign-in changed under 1 running agy acp process/.test(line)), WAIT)

  // Spawn two healthy account-B shared workers: one on defaultCwd (home) and one on an extra directory.
  const defaultBId = await f.start({ cwd: f.home, prompt: 'Default B' })
  await f.replied(defaultBId, 'OK (second)')
  const defaultBPid = f.processes().find((pid) => pid !== oldPid)

  const extraBId = await f.start({ cwd: dirB, prompt: 'Extra B' })
  await f.replied(extraBId, 'OK (second)')
  const extraBPid = f.processes().find((pid) => pid !== oldPid && pid !== defaultBPid)
  assert.ok(defaultBPid && extraBPid)

  // Old worker reverts disk to A -> reversion guard kills oldPid while preserving both healthy B workers.
  f.account({ id: 'first' })
  f.writeToken(tokenA2)
  await f.runtime._checkCredentials(true)
  await until('old worker killed on reversion', () => !f.alive(oldPid), WAIT)
  assert.equal(f.alive(defaultBPid), true)
  assert.equal(f.alive(extraBPid), true)

  // While disk is poisoned with A, a new worker starts in dirPoison and picks up A.
  f.hold(false, 'first')
  const poisonId = await f.start({ cwd: dirPoison, prompt: 'Poisoned A' })
  await f.replied(poisonId, 'OK (first)')
  const poisonPid = f.processes().find((pid) => ![oldPid, defaultBPid, extraBPid].includes(pid))
  assert.ok(poisonPid && f.alive(poisonPid))

  // Disk recovers back to B -> only poisonPid is replaced; both healthy B workers are promoted in place!
  f.signIn('second', {}, tokenB2)
  await f.runtime._checkCredentials(true)
  await until('poisoned worker exits on recovery to B', () => !f.alive(poisonPid), WAIT)
  assert.equal(f.alive(defaultBPid), true, 'healthy default account-B worker must stay alive')
  assert.equal(f.alive(extraBPid), true, 'healthy extra account-B worker must stay alive')

  const procsBeforeFollowUp = f.processes().length
  await f.send(defaultBId, 'Follow up default B')
  await f.replied(defaultBId, 'OK (second)')
  await f.send(extraBId, 'Follow up extra B')
  await f.replied(extraBId, 'OK (second)')
  const brandNewDefaultId = await f.start({ cwd: f.home, prompt: 'New session on promoted default B' })
  await f.replied(brandNewDefaultId, 'OK (second)')
  assert.equal(f.processes().length, procsBeforeFollowUp, 'promoted healthy B workers handled existing and new turns with zero respawns')

  await f.send(poisonId, 'Recover poisoned session onto B')
  await f.replied(poisonId, 'OK (second)')
  assert.equal(f.processes().length, procsBeforeFollowUp + 1)
  assert.ok(f.row(oldId)?.status !== 'working')
})

test('sign-in change detected only under an old assistant worker does not kill healthy shared workers', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 60_000,
      signInGraceMs: 200,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })

  const asstId = await f.start({ assistant: true, prompt: 'Assistant on A' })
  await f.replied(asstId, 'OK (first)')
  const [asstPid] = f.processes()

  // Switch credentials on disk, then spawn a healthy shared worker on B before credential check runs.
  f.signIn('second', {}, tokenB)
  const sharedId = await f.start({ cwd: f.home, prompt: 'Shared on B' })
  await f.replied(sharedId, 'OK (second)')
  const sharedPid = f.processes().find((pid) => pid !== asstPid)
  assert.ok(sharedPid && f.alive(sharedPid))

  await f.runtime._checkCredentials(true)
  await until('old assistant worker exits', () => !f.alive(asstPid), WAIT)
  assert.equal(f.alive(sharedPid), true, 'healthy shared worker must remain alive when only an assistant worker changed sign-in')

  await f.send(sharedId, 'Follow up shared B')
  await f.replied(sharedId, 'OK (second)')
  assert.equal(f.processes().length, 2, 'shared worker reused its PID with zero bump or respawn')
})

test('AgyAcpClient.stop(err) preserves closeError and setup-phase force-replace sets stopped error and staleWorkingAt', async (t) => {
  // Direct unit check on AgyAcpClient.closeError preservation across closed guards and repeated stop().
  const client = new AgyAcpClient({ bin: 'agy' })
  const signInErr = Object.assign(new Error('the Antigravity CLI signed in again'), { signInReplaced: true })
  await client.stop(signInErr)
  await client.stop(new Error('later stop'))
  await assert.rejects(() => client.ensureStarted(), (err) => err === signInErr && err.signInReplaced === true)
  assert.throws(() => client._send({ jsonrpc: '2.0', method: 'ping' }), (err) => err === signInErr && err.signInReplaced === true)

  // Runtime setup-phase check: queued turn blocked in runSetup (session/set_mode) while native summary DB reports RUNNING.
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 120,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })

  f.hold(true, 'first')
  const id = await f.start({ cwd: f.home, prompt: 'Turn 1' })
  await until('turn 1 running', () => f.calls().some((c) => c.method === 'session/prompt'), WAIT)
  const [oldPid] = f.processes()
  const rawId = id.replace(/^agy-/, '')

  // Queue Turn 2 with a mode override so runSetup invokes session/set_mode, then hold setup and release Turn 1.
  await f.send(id, 'Queued Turn 2', { mode: 'plan' })
  f.hold(true, 'setup')
  f.hold(false, 'first')
  await until('queued turn blocked in session/set_mode', () => f.calls().some((c) => c.method === 'session/set_mode' && c.params?.modeId === 'plan'), WAIT)

  // Write a stale CASCADE_RUN_STATUS_RUNNING row to conversation_summaries.db to prove staleWorkingAt masks it after setup-phase replacement.
  const db = new DatabaseSync(join(f.agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
    .run(rawId, 'CASCADE_RUN_STATUS_RUNNING', 3, '', '[]', new Date().toISOString())
  db.close()

  f.signIn('second', {}, tokenB)
  await until('old worker killed during setup phase', () => !f.alive(oldPid), WAIT)
  await until('setup-phase failure settles with stopped kind and masks stale native working state', () => {
    const r = f.row(id)
    return r && r.status !== 'working' && r.turn_error === 'the Antigravity CLI signed in again' && r.turn_error_kind === 'stopped'
  }, WAIT)
  f.hold(false, 'setup')
})

test('force-replace during transient-401 retryPrompt backoff aborts immediately without re-prompting closed client', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 120,
      transient401RetryDelayMs: 5_000,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })

  writeFileSync(join(f.home, 'transient-401'), '')
  const startedAt = Date.now()
  const id = await f.start({ cwd: f.home, prompt: 'Hits transient 401' })
  await until('first prompt hits transient 401', () => f.calls().filter((c) => c.method === 'session/prompt').length === 1, WAIT)
  const [oldPid] = f.processes()

  // Switch accounts while retryPrompt is sleeping in its 5s backoff window.
  f.signIn('second', {}, tokenB)
  await until('old worker exits well before 5s retry delay', () => !f.alive(oldPid), WAIT)
  await until('turn settles cleanly with stopped error', () => {
    const r = f.row(id)
    return r && r.status !== 'working' && r.turn_error === 'the Antigravity CLI signed in again' && r.turn_error_kind === 'stopped'
  }, WAIT)
  assert.ok(Date.now() - startedAt < 3000, 'retryPrompt backoff aborted promptly instead of waiting 5s')
  assert.equal(f.calls().filter((c) => c.method === 'session/prompt' && c.pid === oldPid).length, 1, 'never re-called session/prompt on closed worker')
  rmSync(join(f.home, 'transient-401'), { force: true })
})

test('force-replacing an unbound assistant worker stuck in openSession cleans up clients without leaking', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 30,
      signInGraceMs: 120,
      assistantAcpIdleMs: 600_000,
    },
  })

  f.hold(true, 'new')
  const pendingStart = f.start({ assistant: true, prompt: 'Stuck in session/new' })
  await until('unbound assistant blocked in session/new', () => f.calls().some((c) => c.method === 'session/new'), WAIT)
  const [oldPid] = f.processes()
  assert.equal(f.runtime._debugStats().clientCount, 2)

  f.signIn('second', {}, tokenB)
  await assert.rejects(pendingStart, /the Antigravity CLI signed in again/)
  await until('unbound assistant worker exits', () => !f.alive(oldPid), WAIT)
  await until('no leaked client remains after unbound assistant force-replace', () => f.runtime.idle() && f.runtime._debugStats().clientCount === 1, WAIT)
  f.hold(false, 'new')
})

test('intentional switch back B -> A succeeds immediately after a clean check confirms B past old-process exit even with long reversionGuardMs', async (t) => {
  const tokenA = oauthJson('alpha@example.com', 'refresh-alpha', 'access-a1')
  const tokenB = oauthJson('beta@example.com', 'refresh-beta', 'access-b1')
  const f = await fixture(t, {
    initialToken: tokenA,
    runtimeOptions: {
      credentialCheckMs: 60_000,
      signInGraceMs: 200,
      reversionGuardMs: 60_000,
      sharedAcpMax: 4,
      coldStartGateMs: 0,
      assistantAcpIdleMs: 600_000,
    },
  })

  const id = await f.start({ cwd: f.home, prompt: 'On A' })
  await f.replied(id, 'OK (first)')
  const [pidA] = f.processes()

  f.signIn('second', {}, tokenB)
  await f.runtime._checkCredentials(true)
  await until('old A exits cleanly', () => !f.alive(pidA), WAIT)

  await f.send(id, 'On B')
  await f.replied(id, 'OK (second)')
  const pidB = f.processes().find((pid) => pid !== pidA)
  assert.equal(f.alive(pidB), true)

  // One clean credential check started after oldA drained clears the retired guard for A.
  await new Promise((r) => setTimeout(r, 10))
  await f.runtime._checkCredentials(true)

  // Immediate intentional switch back B -> A must work right away despite reversionGuardMs=60s.
  f.signIn('first', {}, tokenA)
  await f.runtime._checkCredentials(true)
  await until('intentional B -> A switch replaces B immediately', () => !f.alive(pidB), WAIT)
  await f.send(id, 'Back on A')
  await f.replied(id, 'OK (first)')
})

test('transient keychain secret failure with unchanged cdat preserves resolved account identity and retries after cooldown', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-keychain-flap-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const state = join(dir, 'state')
  const calls = join(dir, 'calls')
  const program = join(dir, 'security')
  writeFileSync(program, [
    '#!/bin/sh',
    `mode=$(sed -n 1p '${state}')`,
    `cdat=$(sed -n 2p '${state}')`,
    `mdat=$(sed -n 3p '${state}')`,
    `value=$(sed -n 4p '${state}')`,
    'if [ "$mode" = "none" ]; then exit 44; fi',
    'case "$*" in',
    `  *" -w") echo x >> '${calls}'; if [ "$mode" = "unreadable" ]; then exit 1; fi; printf "%s\\n" "$value" ;;`,
    '  *) echo "    \\"cdat\\"<timedate>=0x00  \\"${cdat}\\\\000\\""; echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\"" ;;',
    'esac',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)
  const keyring = (email, refresh, access) =>
    'go-keyring-base64:' + Buffer.from(oauthJson(email, refresh, access)).toString('base64')
  const setState = (mode, cdat, mdat, value = '') =>
    writeFileSync(state, `${mode}\n${cdat}\n${mdat}\n${value}\n`)
  const secretReads = () => (existsSync(calls) ? readFileSync(calls, 'utf8').trim().split('\n').filter(Boolean).length : 0)

  let nowMs = 1_000_000
  const read = credentialStampReader({
    agyDir: dir,
    keychain: true,
    platform: 'darwin',
    security: { program },
    retryDelayMs: 60_000,
    now: () => nowMs,
  })
  setState('readable', '20261210072229Z', '20261217043033Z', keyring('me@example.com', 'rt-a', 'at-1'))
  const first = await read()
  assert.match(first, /^account:[0-9a-f]{16}:[0-9a-f]{16}$/)
  assert.equal(secretReads(), 1)

  // Keychain briefly locked (-w exits 1) on an mdat change with unchanged cdat: preserves first without spamming -w inside cooldown.
  setState('unreadable', '20261210072229Z', '20261217053033Z', '')
  assert.equal(await read(), first)
  assert.equal(secretReads(), 2)
  nowMs += 15_000
  assert.equal(await read(), first)
  assert.equal(secretReads(), 2, 'poll inside cooldown skips repeated -w')

  // Concurrent account switch hidden by that transient failure is picked up once retryDelayMs elapses without waiting for another mdat write.
  setState('readable', '20261210072229Z', '20261217053033Z', keyring('other@example.com', 'rt-b', 'at-2'))
  nowMs += 45_000
  const switched = await read()
  assert.notEqual(switched, first)
  assert.equal(secretReads(), 3)

  // Recreated item (new cdat) with unreadable -w still falls back to new cdat; sign-out yields none.
  setState('unreadable', '20261218010000Z', '20261218010000Z', '')
  assert.equal(await read(), 'keychain:cdat:20261218010000Z')
  setState('none', '', '', '')
  assert.equal(await read(), 'none')
})

test('default signInGraceMs is 10 minutes (bounded up to 24h) so active turns are not aborted after 5s', async (t) => {
  const f = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-1'),
    runtimeOptions: { credentialCheckMs: 30, assistantAcpIdleMs: 600_000 },
  })
  f.hold(true, 'first')
  const id = await f.start({ cwd: f.home, prompt: 'Keep running' })
  await until('running turn on old account', () => f.calls().some((c) => c.method === 'session/prompt'), WAIT)
  const [oldPid] = f.processes()

  f.signIn('second', {}, oauthJson('beta@example.com', 'refresh-beta', 'access-b1'))
  await until('default grace logged as 600000ms', () =>
    f.logs.some((line) => /agy sign-in changed under 1 running agy acp process; replacing it \(grace 600000ms\)/.test(line)), WAIT)
  assert.equal(f.alive(oldPid), true)
  f.hold(false, 'first')
  await f.replied(id, 'OK (first)')
  await until('old worker exits cleanly once turn finishes', () => !f.alive(oldPid), WAIT)

  const custom = await fixture(t, {
    initialToken: oauthJson('alpha@example.com', 'refresh-alpha', 'access-1'),
    runtimeOptions: {
      credentialCheckMs: 30,
      assistantAcpIdleMs: 600_000,
      env: { ...process.env, PERSONA_AGY_SIGNIN_GRACE_MS: '120000' },
    },
  })
  custom.hold(true, 'first')
  const customId = await custom.start({ cwd: custom.home, prompt: 'Respects >60s env' })
  await until('custom turn running', () => custom.calls().some((c) => c.method === 'session/prompt'), WAIT)
  custom.signIn('second', {}, oauthJson('beta@example.com', 'refresh-beta', 'access-b1'))
  await until('env grace > 60s honored', () =>
    custom.logs.some((line) => /replacing it \(grace 120000ms\)/.test(line)), WAIT)
  custom.hold(false, 'first')
  await custom.replied(customId, 'OK (first)')
})

test('macOS keychain probes antigravity-unified and legacy antigravity with unified-session marker priority matching Go', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-keychain-unified-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const home = join(dir, 'home')
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const accountsDir = join(dir, 'accounts')
  mkdirSync(agyDir, { recursive: true })
  mkdirSync(accountsDir, { recursive: true })
  const callsFile = join(dir, 'calls')
  const program = join(dir, 'security')
  writeFileSync(program, [
    '#!/bin/sh',
    `echo "$@" >> '${callsFile}'`,
    'acct=""',
    'secret=0',
    'while [ $# -gt 0 ]; do',
    '  case "$1" in',
    '    -a) acct="$2"; shift 2 ;;',
    '    -w) secret=1; shift ;;',
    '    *) shift ;;',
    '  esac',
    'done',
    `file='${accountsDir}/'"$acct"`,
    '[ -f "$file" ] || exit 44',
    'mode=$(sed -n 1p "$file")',
    'cdat=$(sed -n 2p "$file")',
    'mdat=$(sed -n 3p "$file")',
    'val=$(sed -n 4p "$file")',
    'case "$mode" in',
    '  missing) exit 44 ;;',
    '  error) exit 1 ;;',
    'esac',
    'if [ "$secret" -eq 1 ]; then',
    '  case "$mode" in',
    '    unreadable) exit 1 ;;',
    '    secret-missing) exit 44 ;;',
    '  esac',
    '  printf "%s\\n" "$val"',
    '  exit 0',
    'fi',
    'echo "    \\"acct\\"<blob>=\\"${acct}\\""',
    '[ -n "$cdat" ] && echo "    \\"cdat\\"<timedate>=0x00  \\"${cdat}\\\\000\\""',
    'echo "    \\"mdat\\"<timedate>=0x00  \\"${mdat}\\\\000\\""',
  ].join('\n') + '\n')
  chmodSync(program, 0o755)

  const keyring = (email, refresh, access) =>
    'go-keyring-base64:' + Buffer.from(oauthJson(email, refresh, access)).toString('base64')
  const setAcct = (acct, mode, cdat = '', mdat = '', val = '') => {
    const file = join(accountsDir, acct)
    if (!mode) {
      rmSync(file, { force: true })
      return
    }
    writeFileSync(file, `${mode}\n${cdat}\n${mdat}\n${val}\n`)
  }
  const markerPath = join(home, '.gemini', 'antigravity-unified-session')
  const setMarker = (present) => {
    if (present) writeFileSync(markerPath, '')
    else rmSync(markerPath, { force: true })
  }
  const clearCalls = () => rmSync(callsFile, { force: true })
  const readCalls = () => (existsSync(callsFile) ? readFileSync(callsFile, 'utf8').trim().split('\n').filter(Boolean) : [])

  const unifiedToken = keyring('unified@example.com', 'rt-unified', 'at-u1')
  const legacyToken = keyring('legacy@example.com', 'rt-legacy', 'at-l1')
  // Matches server/internal/node/agentexec/agy/account_test.go for identical Go/TS identities.
  const wantUnified = 'account:0874dfa7001863c8:c9ea13ed7e57649b'
  const wantLegacy = 'account:2aa1d6a92ecb8130:0e451d3f4a2269b2'

  const makeReader = () =>
    credentialStampReader({ agyDir, keychain: true, platform: 'darwin', security: { program }, env: { HOME: home } })

  // 1. Unified-only with marker: probes antigravity-unified directly.
  setMarker(true)
  setAcct('antigravity-unified', 'ok', '20261224010000Z', '20261224010000Z', unifiedToken)
  setAcct('antigravity', '')
  clearCalls()
  assert.equal(await makeReader()(), wantUnified)
  assert.deepEqual(readCalls(), [
    'find-generic-password -s gemini -a antigravity-unified',
    'find-generic-password -s gemini -a antigravity-unified -w',
  ])
  assert.equal(await keychainStamp({ program, unifiedSessionPath: markerPath }), 'keychain:20261224010000Z:20261224010000Z')

  // 2. Unified-only without marker: probes legacy (44), then falls back to antigravity-unified.
  setMarker(false)
  clearCalls()
  assert.equal(await makeReader()(), wantUnified)
  assert.deepEqual(readCalls(), [
    'find-generic-password -s gemini -a antigravity',
    'find-generic-password -s gemini -a antigravity-unified',
    'find-generic-password -s gemini -a antigravity-unified -w',
  ])
  assert.equal(await keychainStamp({ program, unifiedSessionPath: markerPath }), 'keychain:20261224010000Z:20261224010000Z')

  // 3. Legacy-only without marker: probes antigravity directly.
  setAcct('antigravity-unified', '')
  setAcct('antigravity', 'ok', '20261224010000Z', '20261224010000Z', legacyToken)
  clearCalls()
  assert.equal(await makeReader()(), wantLegacy)
  assert.deepEqual(readCalls(), [
    'find-generic-password -s gemini -a antigravity',
    'find-generic-password -s gemini -a antigravity -w',
  ])

  // 4. Legacy-only with marker: probes unified (44), then falls back to antigravity.
  setMarker(true)
  clearCalls()
  assert.equal(await makeReader()(), wantLegacy)
  assert.deepEqual(readCalls(), [
    'find-generic-password -s gemini -a antigravity-unified',
    'find-generic-password -s gemini -a antigravity',
    'find-generic-password -s gemini -a antigravity -w',
  ])

  // 5. Both items coexist with identical cdat/mdat: marker selects unified; removing marker switches immediately to legacy.
  const sharedReader = makeReader()
  setAcct('antigravity-unified', 'ok', '20261224020000Z', '20261224020000Z', unifiedToken)
  setAcct('antigravity', 'ok', '20261224020000Z', '20261224020000Z', legacyToken)
  setMarker(true)
  assert.equal(await sharedReader(), wantUnified)
  setMarker(false)
  assert.equal(await sharedReader(), wantLegacy)

  // 6. Both missing (exit 44 on both): returns none / keychain:none regardless of marker.
  setAcct('antigravity-unified', '')
  setAcct('antigravity', '')
  for (const marker of [false, true]) {
    setMarker(marker)
    clearCalls()
    assert.equal(await sharedReader(), 'none')
    assert.equal(readCalls().length, 2)
    assert.equal(await keychainStamp({ program, unifiedSessionPath: markerPath }), 'keychain:none')
  }

  // 7. Non-44 error on first candidate or fallback candidate returns null, never none.
  setMarker(true)
  setAcct('antigravity-unified', 'error')
  setAcct('antigravity', '')
  assert.equal(await sharedReader(), null)
  assert.equal(await keychainStamp({ program, unifiedSessionPath: markerPath }), null)
  setAcct('antigravity-unified', 'missing')
  setAcct('antigravity', 'error')
  assert.equal(await sharedReader(), null)
  assert.equal(await keychainStamp({ program, unifiedSessionPath: markerPath }), null)

  // 8. Secret disappears (44) between dates and -w while alternate still exists: returns null, never none.
  setAcct('antigravity-unified', 'secret-missing', '20261224040000Z', '20261224040000Z')
  setAcct('antigravity', 'ok', '20261224010000Z', '20261224010000Z', legacyToken)
  assert.equal(await sharedReader(), null)

  // 9. Secret disappears (44) and alternate is also missing (44): returns none.
  setAcct('antigravity', 'missing')
  assert.equal(await sharedReader(), 'none')
})
