import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { credentialStampReader, signInIdentity } from '../lib/sign-in.js'

const fake = fileURLToPath(new URL('./fake-acp-profile.mjs', import.meta.url))
const tokenName = 'antigravity-oauth-token'

function tokenAt(dir, token, account = token.split('-')[0]) {
  writeFileSync(join(dir, tokenName), JSON.stringify({ id_token_email: `${account}@example.com`, refresh_token: token }))
}

function summarize(dir, rawId, title) {
  const db = new DatabaseSync(join(dir, 'conversation_summaries.db'))
  try {
    db.exec('CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)')
      .run(rawId, 'CASCADE_RUN_STATUS_IDLE', title, '[]', new Date().toISOString())
  } finally {
    db.close()
  }
}

async function fixture(t, profiles = []) {
  const home = mkdtempSync(join(tmpdir(), 'agy-profiles-'))
  const agyDir = join(home, '.gemini', 'antigravity-cli')
  const resources = ['brain', 'mcp', 'persona-supervision']
  for (const resource of resources) mkdirSync(join(agyDir, resource), { recursive: true })
  const channels = new Map()
  for (const id of profiles) {
    const profileHome = join(home, '.persona', 'agy-profiles', id, 'home')
    const dir = join(profileHome, '.gemini', 'antigravity-cli')
    mkdirSync(dir, { recursive: true })
    for (const resource of resources) symlinkSync(join(agyDir, resource), join(dir, resource), 'dir')
    tokenAt(dir, `${id}-first`)
    channels.set(id, { id: `agy@${id}`, auth_mode: 'oauth', env: {
      HOME: profileHome, PERSONA_AGY_PROFILE: id, AGY_CLI_FORCE_FILE_TOKEN_STORAGE: '1',
      ...(id === 'work' ? { ANTIGRAVITY_CLI_CONFIG_DIR: dir } : {}),
    } })
  }
  const bin = join(home, 'agy')
  const trace = join(home, 'events.jsonl')
  writeFileSync(trace, '')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${trace}' "$@"\n`)
  chmodSync(bin, 0o700)
  const node = await startFakeNode(t, { features: ['usage_windows'] })
  const oldGeminiDir = process.env.ANTIGRAVITY_GEMINI_DIR
  process.env.ANTIGRAVITY_GEMINI_DIR = join(home, 'ambient-gemini')
  const runtime = createAgyRuntime({
    home, agyDir, agyBin: bin, socketPath: node.path, personadBin: '/missing',
    env: { ...process.env, HOME: home }, credentialCheckMs: 0, sharedAcpMax: 6, coldStartGateMs: 0,
    exportPollMs: 20, log: () => {},
  })
  t.after(async () => {
    await runtime.stop()
    if (oldGeminiDir === undefined) delete process.env.ANTIGRAVITY_GEMINI_DIR
    else process.env.ANTIGRAVITY_GEMINI_DIR = oldGeminiDir
    rmSync(home, { recursive: true, force: true })
  })
  runtime.start()
  await node.ready
  const dirOf = id => id === 'native' ? agyDir : join(channels.get(id).env.HOME, '.gemini', 'antigravity-cli')
  const events = (kind, profile) => readFileSync(trace, 'utf8').split('\n').filter(Boolean).map(JSON.parse)
    .filter(event => event.kind === kind && (!profile || event.profile === profile))
  const call = (method, params) => node.peer.call(method, params)
  const start = async id => (await call('session.start', { cwd: home, channel: channels.get(id) })).session.session_id
  return { home, agyDir, channels, dirOf, events, call, start, node, runtime }
}

test('Orchestrator uses the active profile settings and catalog and rechecks them on a warm worker', async t => {
  const { channels, dirOf, events, call, start } = await fixture(t, ['work'])
  const defaults = (id, planner) => writeFileSync(join(dirOf(id), 'settings.json'), JSON.stringify({ orchestrator: { planner } }))
  defaults('native', 'native-model')
  defaults('work', 'work Model')
  const session_id = await start('work')
  const opts = { session_id, channel: channels.get('work'), orchestrator: { planner: 'work-model' } }
  // This ACP omits configOptions. A non-prompting probe cannot prove support.
  assert.equal((await call('launchers.orchestrator.check', opts)).orchestrator_checked, false)
  await call('session.modes', opts)
  defaults('work', 'changed-model')
  const mismatch = { code: 'orchestrator_override_unsupported', data: { delivered: 'none', retryable: false } }
  await assert.rejects(call('session.modes', opts), mismatch)
  await assert.rejects(call('session.modes', { ...opts, orchestrator: { planner: 'native-model' } }), mismatch)
  assert.equal(events('acp').length, 1)
  assert.equal(events('prompt').length, 0)
})

test('native and two profile OAuth channels keep concurrent sessions, catalogs, quotas, and indexes isolated', async t => {
  const { home, channels, dirOf, events, call, start, node, runtime } = await fixture(t, ['work', 'alt'])
  const profiles = ['native', 'work', 'alt']
  for (const id of ['work', 'alt']) {
    for (const resource of ['mcp', 'persona-supervision']) {
      writeFileSync(join(dirOf(id), resource, id), id)
      assert.equal(readFileSync(join(dirOf('native'), resource, id), 'utf8'), id)
    }
  }
  const ids = await Promise.all(profiles.map(start))
  const rawIds = ids.map(id => id.slice('agy-'.length))
  const pids = profiles.map(id => events('acp', id)[0].pid)
  assert.equal(new Set(pids).size, profiles.length)
  for (const id of ['work', 'alt']) {
    const launch = events('acp', id)[0]
    assert.equal(launch.home, channels.get(id).env.HOME)
    assert.equal(launch.dir, dirOf(id))
    assert.equal(launch.storage, '1')
    assert.equal(launch.geminiDir, undefined)
  }
  const catalogs = await Promise.all(profiles.map(id => call('launchers.models', { channel: channels.get(id), refresh: true })))
  assert.deepEqual(catalogs.map(catalog => catalog.models.map(model => model.id)), profiles.map(id => [`${id}-model`]))

  const hold = join(home, 'release-alt')
  const send = (id, text, channel) => call('session.send', { session_id: id, text, channel })
  const sends = ids.map((id, index) => send(id, index === 2 ? `hold:${hold}` : `turn-${profiles[index]}`))
  await Promise.all(profiles.map((profile, index) => until(`${profile} prompts its worker`, () =>
    events('prompt', profile).some(event => event.pid === pids[index] && event.sessionId === rawIds[index]))))
  await Promise.all(sends.slice(0, 2))
  await until('work exports its reply', () => events('reply', 'work').some(event => event.text === 'turn-work'))
  assert.equal(events('reply', 'alt').length, 0)

  tokenAt(dirOf('work'), 'work-rotated')
  await runtime._checkCredentials(true)
  await send(ids[1], 'after-rotation')
  const rotated = await until('work runs on a replacement', () => events('reply', 'work').find(event => event.text === 'after-rotation'))
  assert.notEqual(rotated.pid, pids[1])
  assert.equal(rotated.token, 'work-rotated')
  assert.equal(events('reply', 'alt').length, 0)
  writeFileSync(hold, '')
  await sends[2]
  const altReply = await until('alt finishes on its original worker', () => events('reply', 'alt')[0])
  assert.equal(altReply.pid, pids[2])
  assert.equal(altReply.token, 'alt-first')
  await send(ids[0], 'native-still-live')
  assert.equal((await until('native is still live', () => events('reply', 'native').find(event => event.text === 'native-still-live'))).pid, pids[0])
  assert.deepEqual(profiles.map(id => events('acp', id).length), [1, 2, 1])

  for (const dir of profiles.map(dirOf)) {
    const log = join(dir, 'brain', rawIds[1], '.system_generated', 'logs', 'transcript_full.jsonl')
    assert.match(readFileSync(log, 'utf8'), /work:after-rotation/)
    assert.ok(existsSync(join(dir, 'brain', rawIds[2], '.persona-session.json')))
  }
  for (const [index, id] of profiles.entries()) summarize(dirOf(id), rawIds[index], `${id} title`)
  summarize(dirOf('alt'), rawIds[1], 'wrong account title')
  assert.deepEqual(rawIds.map(id => runtime.summaryDb(id).get(id)?.title), profiles.map(id => `${id} title`))
  assert.equal(runtime.summaryDb().get(rawIds[1]), undefined)
  const history = await call('sessions.history', { since: '2000-01-01T00:00:00Z', limit: 20 })
  assert.deepEqual(ids.map(id => history.rows.find(row => row.session_id === id)?.title), profiles.map(id => `${id} title`))
  await assert.rejects(send(ids[1], 'wrong profile', channels.get('alt')), /different channel/)

  const checks = await Promise.all(['work', 'alt'].map(id => call('launchers.check', {
    cwd: home, channel: channels.get(id), prompt: 'probe', refresh_quota: true,
  })))
  assert.deepEqual(checks.map(result => result.ok), [true, true], JSON.stringify(checks))
  assert.deepEqual(checks.map(result => result.quota_refreshed), [true, true])
  assert.equal(events('quota', 'work').find(event => event.method === 'RetrieveUserQuotaSummary').pid, rotated.pid)
  assert.equal(events('quota', 'alt').find(event => event.method === 'RetrieveUserQuotaSummary').pid, pids[2])
  await until('native quota report', () => node.last('usage.windows')?.account_label === 'native@example.com')
  assert.ok(node.all('usage.windows').every(report => report.account_label === 'native@example.com'))
})

test('a profile may refresh credentials but cannot resume a previous account on the same channel', async t => {
  const { call, channels, dirOf, events, start, runtime } = await fixture(t, ['work'])
  const channel = channels.get('work')
  const identity = () => signInIdentity(readFileSync(join(dirOf('work'), tokenName), 'utf8'))
  const currentRev = () => `0123456789ab:email:${identity().split(':')[1]}`
  channel.rev = `0123456789ab:${identity()}`
  const id = await start('work')
  const send = channel => call('session.send', { session_id: id, text: 'continue', channel })
  tokenAt(dirOf('work'), 'work-reissued')
  await runtime._checkCredentials(true)
  channel.rev = currentRev()
  await send(channel)
  await until('same account replies after refresh', () => events('reply', 'work').length === 1)
  tokenAt(dirOf('work'), 'other-account')
  await runtime._checkCredentials(true)
  await assert.rejects(send(channel), /different account/)
  await assert.rejects(send(), /different account/)
  channel.rev = currentRev()
  await assert.rejects(send(channel), /different account/)
  const fresh = await start('work')
  assert.notEqual(id, fresh)
  await assert.rejects(send(channel), /different account/)
  assert.equal(events('prompt', 'work').length, 1)
})

test('draining a removed profile stops its active worker and leaves other profiles usable', async t => {
  const { call, channels, events, start, home } = await fixture(t, ['work', 'alt'])
  const [work, alt] = await Promise.all([start('work'), start('alt')])
  const send = (id, text) => call('session.send', { session_id: id, text })
  const current = send(work, `hold:${join(home, 'held')}`).catch(() => {})
  await until('work prompt active', () => events('prompt', 'work').length)
  const pid = events('acp', 'work')[0].pid
  await assert.rejects(call('runtime.profile_drain', { id: 'native' }), /Invalid/)
  assert.deepEqual(await call('runtime.profile_drain', { id: channels.get('work').id }), { drained: true })
  await current
  assert.throws(() => process.kill(pid, 0), { code: 'ESRCH' })
  await assert.rejects(start('work'), /disabled/)
  await send(alt, 'unaffected')
  await until('other worker still running', () => events('reply', 'alt').length)
  assert.equal(events('acp', 'alt').length, 1)
})

test('OAuth recovery failure pauses only its profile channel', async t => {
  const { dirOf, events, start } = await fixture(t, ['work', 'alt'])
  for (const id of ['work', 'alt']) writeFileSync(join(dirOf(id), 'auth-required'), '')
  writeFileSync(join(dirOf('work'), 'auth-fails'), '')
  await assert.rejects(start('work'), /sign in|authentication/i)
  const alt = await start('alt')
  assert.ok(alt.startsWith('agy-'))
  await assert.rejects(start('work'), /sign in|authentication/i)
  assert.deepEqual(events('authenticate').map(event => [event.profile, event.method]), [
    ['work', 'oauth-personal'], ['alt', 'oauth-personal'],
  ])
})

test('file-only credential reader skips the macOS security command', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-no-keychain-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const calls = join(dir, 'security-calls')
  const program = join(dir, 'security')
  writeFileSync(program, `#!/bin/sh\nprintf called >> '${calls}'\nprintf 'mdat="fixture"\\n'\n`, { mode: 0o700 })
  const options = { agyDir: dir, platform: 'darwin', security: { program }, env: { AGY_CLI_FORCE_FILE_TOKEN_STORAGE: '0' } }
  tokenAt(dir, 'file-only')
  assert.notEqual(await credentialStampReader({ ...options, keychain: false })(), 'none')
  assert.equal(existsSync(calls), false)
  await credentialStampReader({ ...options, keychain: true })()
  assert.equal(existsSync(calls), true)
})

test('with zero profiles native OAuth retains its unforced environment and catalog', async t => {
  const { call, dirOf, events, start } = await fixture(t)
  const id = await start('native')
  assert.ok(id.startsWith('agy-'))
  assert.equal(events('acp')[0].dir, dirOf('native'))
  assert.equal(events('acp')[0].storage, undefined)
  const { models } = await call('launchers.models', { refresh: true })
  assert.deepEqual(models.map(model => model.id), ['native-model'])
  assert.equal(events('acp').length, 1)
})
