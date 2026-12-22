// An agy acp process can keep the model list it had when the account's plan lapsed or the CLI signed out (#10368).
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

const model = (id, name) => ({ modelId: id, name })
const LAPSED = [model('gemini-flash-medium', 'Gemini Flash (Medium)'), model('gemini-flash-high', 'Gemini Flash (High)')]
const FULL = [...LAPSED, model('gemini-carbon-medium', 'Gemini Carbon (Medium)'), model('gemini-carbon-high', 'Gemini Carbon (High)')]
const CARBON = 'gemini-carbon-high'
const CARBON_NAME = 'Gemini Carbon (High)'
const CURRENT_MODEL = 'gemini-flash-high'
const NEON_ID = 'gemini-4-neon-xhigh'
const NEON_NAME = 'Gemini Neon (XHigh)'
const OLD_NEON_NAME = 'Gemini 4 Neon (XHigh)'
const RETIRED_NAME = 'Gemini 9 Retired (XHigh)'
const NEON_CATALOG = [model(CURRENT_MODEL, 'Gemini Flash (High)'), model(NEON_ID, NEON_NAME)]

async function fixture(t, models, configured = CARBON_NAME, options = {}) {
  const { holdDiscovery: startDiscoveryHeld, modelsFail, waitForCatalog = true, ...runtimeOptions } = options
  const home = mkdtempSync(join(tmpdir(), 'agy-stale-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const account = (value) => writeFileSync(join(home, 'account.json'), JSON.stringify(value))
  account({ models })
  const agyDir = join(home, 'settings')
  mkdirSync(agyDir)
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({ model: configured }))
  const bin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-stale.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\n[ "$1" = fixture-ready ] && exit 0\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  chmodSync(bin, 0o755)
  // Some hosts inspect a newly-created executable on first launch. Pay
  // that cost before the timeout exercise without preloading a catalog.
  if (startDiscoveryHeld && runtimeOptions.modelsTimeoutMs) execFileSync(bin, ['fixture-ready'])
  if (startDiscoveryHeld) writeFileSync(join(home, 'models-hold'), '')
  if (modelsFail) writeFileSync(join(home, 'models-fail'), modelsFail)
  const n = await startFakeNode(t)
  const logs = []
  const runtime = createAgyRuntime({ home, agyDir, agyBin: bin, personadBin: join(home, 'no-personad'), jarvisdBin: join(home, 'no-personad'), stateHome: join(home, '.persona'), socketPath: n.path, catalogIdleMs: 50, log: (m) => logs.push(m), ...runtimeOptions })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  const calls = () => existsSync(join(home, 'calls.jsonl'))
    ? readFileSync(join(home, 'calls.jsonl'), 'utf8').trim().split('\n').map((line) => JSON.parse(line)) : []
  const processes = () => [...new Set(calls().map((call) => call.pid))]
  const published = () => n.last('runtime.launchers')?.launchers[0].models.map((entry) => entry.id) || []
  const launcherModel = () => n.last('runtime.launchers')?.launchers[0].model
  const hold = (on) => on ? writeFileSync(join(home, 'hold'), '') : rmSync(join(home, 'hold'), { force: true })
  const check = (model) => n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK', ...(model ? { model } : {}) })
  const holdDiscovery = (on) => on ? writeFileSync(join(home, 'models-hold'), '') : rmSync(join(home, 'models-hold'), { force: true })
  const discoveries = () => existsSync(join(home, 'discoveries')) ? readFileSync(join(home, 'discoveries'), 'utf8').trim().split('\n').length : 0
  if (waitForCatalog) await until('the first discovery', () => published().length === models.length)
  return { n, home, agyDir, account, calls, processes, published, launcherModel, hold, check, logs, holdDiscovery, discoveries }
}

/** Start a session whose turn stays running until `end()`, which checks that nothing cancelled or failed it. */
async function runningTurn({ n, home, calls, hold, logs }) {
  hold(true)
  const { session } = await n.peer.call('session.start', { cwd: home, model: 'gemini-flash-high', prompt: 'Work' })
  await until('the running turn', () => calls().some((call) => call.method === 'session/prompt'))
  const row = () => n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)
  return async () => {
    hold(false)
    await until('the turn to end', () => row() && row().status !== 'working')
    const raw = session.session_id.replace(/^agy-/, '')
    assert.deepEqual(calls().filter((call) => call.method === 'session/cancel' && call.params.sessionId === raw), [])
    assert.deepEqual(logs.filter((line) => /prompt error|replacing/.test(line)), [])
  }
}

test('after the plan is renewed, a model agy models lists again starts on a replaced agy acp process', async (t) => {
  // The process-recovery cases below pass this formerly implicit settings value explicitly: an unresolvable
  // implicit default now falls back, while an explicit override must still drive the strict recovery path.
  const f = await fixture(t, LAPSED)
  // Not on the lapsed plan: it fails once, as before, and the process stays.
  await assert.rejects(f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME }), /Unknown model ID: Gemini Carbon \(High\)/)
  assert.equal(f.processes().length, 1)

  f.account({ models: FULL }) // renewed: the CLI lists Carbon again, the running agy acp keeps the lapsed list
  const { session } = await f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME })
  assert.equal(session.model, CARBON)
  assert.equal(f.processes().length, 2)
  const [, fresh] = f.processes()
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_model').map((call) => [call.pid === fresh, call.params.modelId]),
    [[false, 'Gemini Carbon (High)'], [false, 'Gemini Carbon (High)'], [true, CARBON]])
  // The session the old process refused is closed, not left behind.
  assert.equal(f.calls().filter((call) => call.method === 'session/close' && call.pid !== fresh).length, 2)
  assert.deepEqual(f.published(), FULL.map((entry) => entry.modelId))

  const result = await f.check()
  assert.equal(result.ok, true)
  assert.equal(result.model, CARBON)
  assert.equal(f.processes().length, 2)
})

test('a running turn keeps its agy acp process: the start fails as before until the turn ends', async (t) => {
  const f = await fixture(t, LAPSED)
  const end = await runningTurn(f)
  f.account({ models: FULL })
  await assert.rejects(f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME }), /Unknown model ID/)
  await assert.rejects(f.check(CARBON_NAME), /Unknown model ID/)
  assert.equal(f.processes().length, 1)

  await end()
  const { session } = await f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME })
  assert.equal(session.model, CARBON)
  assert.equal(f.processes().length, 2)
})

test('a model a fresh agy acp process also refuses fails as before, after one replacement', async (t) => {
  const f = await fixture(t, FULL)
  f.account({ models: FULL, rejects: [CARBON] })
  await assert.rejects(f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME }), new RegExp(`Unknown model ID: ${CARBON}`))
  assert.equal(f.processes().length, 2)
  assert.equal(f.calls().filter((call) => call.method === 'session/set_model').length, 2)

  // The same catalog and the same process: no replacement loop.
  await assert.rejects(f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME }), /Unknown model ID/)
  await assert.rejects(f.check(CARBON_NAME), /Unknown model ID/)
  assert.equal(f.processes().length, 2)
  assert.equal(f.calls().filter((call) => call.method === 'session/set_model').length, 4)
})

test('a session result from an agy acp process older than the discovery does not shrink the catalog', async (t) => {
  const f = await fixture(t, LAPSED, 'Gemini Flash (High)')
  await f.n.peer.call('session.start', { cwd: f.home })
  f.account({ models: FULL })
  const refreshed = await f.n.peer.call('launchers.models', { refresh: true })
  assert.equal(refreshed.models.length, FULL.length)
  const before = f.n.all('runtime.launchers').length

  // Both run on the process that still has the lapsed list, and both succeed: Flash is on either plan.
  await f.n.peer.call('session.start', { cwd: f.home, model: 'gemini-flash-medium' })
  assert.equal((await f.check()).ok, true)
  assert.equal(f.processes().length, 1)
  for (const launchers of f.n.all('runtime.launchers').slice(before)) assert.equal(launchers.launchers[0].models.length, FULL.length)
  assert.equal((await f.n.peer.call('launchers.models', {})).models.length, FULL.length)
})

test('after the CLI signs in again, its signed-out agy acp process is replaced', async (t) => {
  const f = await fixture(t, FULL)
  assert.equal((await f.check()).ok, true)
  f.account({ error: 'Please sign in' })
  await assert.rejects(f.n.peer.call('launchers.models', { refresh: true }), /Please sign in/)
  await assert.rejects(f.check(), /Please sign in/)

  f.account({ models: FULL })
  await f.n.peer.call('launchers.models', { refresh: true })
  await until('the replacement', () => f.logs.some((line) => /replacing the process \(the Antigravity CLI signed in again\)/.test(line)))
  assert.equal((await f.check()).ok, true)
  assert.equal(f.processes().length, 2)
})

test('an agy models timeout is not a sign-out: the next discovery keeps the agy acp process', async (t) => {
  const f = await fixture(t, FULL, undefined, { modelsTimeoutMs: 2000 })
  assert.equal((await f.check()).ok, true)
  f.holdDiscovery(true)
  // models-hold keeps `agy models` waiting until released, so the 2 s limit always runs out first.
  await assert.rejects(f.n.peer.call('launchers.models', { refresh: true }), /did not answer within/)
  f.holdDiscovery(false)
  await f.n.peer.call('launchers.models', { refresh: true })
  assert.equal((await f.check()).ok, true)
  assert.equal(f.processes().length, 1)
  assert.deepEqual(f.logs.filter((line) => /replacing the process/.test(line)), [])
})

test('a sign-in seen during a running turn replaces the process only after the turn ends', async (t) => {
  const f = await fixture(t, FULL)
  const end = await runningTurn(f)
  f.account({ error: 'Please sign in' })
  const before = f.discoveries()
  // While the turn runs, a refresh serves the cached catalog and starts no agy models: another agy process can revive
  // the running conversation and cancel its queued tool steps (agy 1.5.19).
  assert.equal((await f.n.peer.call('launchers.models', { refresh: true })).models.length, FULL.length)
  await assert.rejects(f.check(), /Please sign in/)
  assert.equal(f.discoveries(), before)
  assert.equal(f.processes().length, 1)

  await end()
  // Once the turn is idle the deferred discovery runs and finds the CLI signed out.
  await until('the deferred discovery', () => f.discoveries() === before + 1)
  await until('the failed discovery', () => f.logs.some((line) => /agy model discovery error: .*Please sign in/.test(line)))
  f.account({ models: FULL })
  await f.n.peer.call('launchers.models', { refresh: true })
  await until('the replacement', () => f.logs.some((line) => /replacing the process \(the Antigravity CLI signed in again\)/.test(line)))
  assert.equal((await f.check()).ok, true)
  assert.equal(f.processes().length, 2)
})

test('a model change on an existing session resumes it on the replaced agy acp process', async (t) => {
  const f = await fixture(t, LAPSED, 'Gemini Flash (High)')
  const { session } = await f.n.peer.call('session.start', { cwd: f.home })
  f.account({ models: FULL })
  await f.n.peer.call('session.modes', { session_id: session.session_id, model: CARBON })
  const [old, fresh] = f.processes()
  const raw = session.session_id.replace(/^agy-/, '')
  assert.deepEqual(f.calls().filter((call) => call.params?.sessionId === raw && /set_model|resume/.test(call.method))
    .map((call) => [call.pid === fresh ? 'fresh' : call.pid === old ? 'old' : '?', call.method, call.params.modelId]),
  [['old', 'session/set_model', 'gemini-flash-high'], ['old', 'session/set_model', CARBON],
    ['fresh', 'session/resume', undefined], ['fresh', 'session/set_model', CARBON]])
  await until('the new model', () => f.n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)?.model === CARBON)
})

test('a turn that starts during the discovery for a refused model keeps its agy acp process', async (t) => {
  const f = await fixture(t, LAPSED)
  await f.n.peer.call('session.start', { cwd: f.home, model: 'gemini-flash-high' })
  f.account({ models: FULL })
  f.holdDiscovery(true)
  const refused = f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME })
  await until('the forced discovery', () => f.discoveries() === 2)
  const end = await runningTurn(f)
  f.holdDiscovery(false)
  await assert.rejects(refused, /Unknown model ID/)
  assert.equal(f.processes().length, 1)

  await end()
  const { session } = await f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME })
  assert.equal(session.model, CARBON)
  assert.equal(f.processes().length, 2)
})

test('a call between two agy acp requests keeps its process when an overlapping call would replace it', async (t) => {
  const f = await fixture(t, LAPSED)
  await f.n.peer.call('session.start', { cwd: f.home, model: 'gemini-flash-high' })
  f.account({ models: FULL })
  // An idle conversation whose failed last step the export omits: reading it asks the native service, no ACP request.
  const raw = '22222222-3333-4444-8555-666666666666'
  const logs = join(f.agyDir, 'brain', raw, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), `${JSON.stringify({ step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT',
    status: 'DONE', created_at: '2026-01-02T12:00:00Z', content: 'Check the result.' })}\n`)
  writeFileSync(join(f.home, 'native.json'), JSON.stringify([{ type: 'CORTEX_STEP_TYPE_USER_INPUT' }, { type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    metadata: { createdAt: '2026-01-02T12:00:01Z' }, errorMessage: { error: { userErrorMessage: 'Provider unavailable', errorCode: 503 } } }]))
  writeFileSync(join(f.home, 'native-hold'), '')
  const db = new DatabaseSync(join(f.agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?)')
    .run(raw, 'CASCADE_RUN_STATUS_IDLE', 'Native read', JSON.stringify([`file://${f.home}`]), new Date().toISOString())
  db.close()
  const page = f.n.peer.call('session.items', { session_id: `agy-${raw}` })
  await until('the native read', () => existsSync(join(f.home, 'native.jsonl')))

  await assert.rejects(f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME }), /Unknown model ID/)
  assert.equal(f.processes().length, 1)
  rmSync(join(f.home, 'native-hold'))
  assert.equal((await page).items.at(-1).text, 'API Error: Provider unavailable')
  assert.deepEqual(f.logs.filter((line) => /native turn error|replacing/.test(line)), [])

  const { session } = await f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME })
  assert.equal(session.model, CARBON)
  assert.equal(f.processes().length, 2)
})

test('a call that arrives while agy acp is being replaced waits for the old process to exit', async (t) => {
  const f = await fixture(t, LAPSED)
  f.account({ models: LAPSED, slowExit: true })
  await f.n.peer.call('session.start', { cwd: f.home, model: 'gemini-flash-high' })
  f.account({ models: FULL })
  f.holdDiscovery(true)
  const renewed = f.n.peer.call('session.start', { cwd: f.home, model: CARBON_NAME })
  await until('the forced discovery', () => f.discoveries() === 2)
  f.holdDiscovery(false)
  await until('the replacement', () => f.logs.some((line) => /replacing the process/.test(line)))
  assert.equal((await f.check()).ok, true)
  assert.equal((await renewed).session.model, CARBON)
  assert.equal(f.processes().length, 2)
  assert.equal(existsSync(join(f.home, 'overlaps')), false)
})

test('an agy acp process whose start directory was deleted is replaced at the next start once no turn runs on it (#32251)', async (t) => {
  const f = await fixture(t, FULL)
  const launchDir = (pid) => dirname(readFileSync(join(f.home, 'log-files'), 'utf8').trim().split('\n')
    .map((line) => line.split('\t')).find(([p]) => Number(p) === pid)[1])
  await runningTurn(f)
  const [first] = f.processes()
  rmSync(launchDir(first), { recursive: true, force: true })

  // The running turn keeps the process: this start runs on it too, and nothing is cancelled.
  const { session } = await f.n.peer.call('session.start', { cwd: f.home })
  assert.deepEqual(f.processes(), [first])
  f.hold(false)
  const rows = () => f.n.last('runtime.sessions')?.sessions || []
  await until('both turns to end', () => rows().some((row) => row.session_id === session.session_id) &&
    rows().every((row) => row.status !== 'working'))
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/cancel'), [])
  assert.deepEqual(f.logs.filter((line) => /prompt error/.test(line)), [])

  await f.n.peer.call('session.start', { cwd: f.home })
  assert.equal(f.processes().length, 2)
  const fresh = f.processes()[1]
  assert.equal(f.calls().filter((call) => call.method === 'session/new').at(-1).pid, fresh)
  assert.ok(existsSync(launchDir(fresh)))
  assert.ok(f.logs.some((line) => /replacing the process \(its temporary start directory was deleted\)/.test(line)))
})

test('an Unknown model ID alongside a signed-out agy models failure surfaces the sign-in error', async (t) => {
  const f = await fixture(t, FULL)
  const longSignInUrl = `Please sign in: https://accounts.google.com/v3/signin/${'x'.repeat(180)}&continue=https://developers.google.com/gemini-code-assist/auth/auth_success_gemini&sarp=1&scc=1&flowName=GlifWebSignIn`
  // Active worker does not list CARBON, while `agy models --refresh` fails with a long Google sign-in URL.
  // Re-reading account.json on session/new would immediately return 'Please sign in' from the fake acp, so simulate
  // a live ACP that still only rejects CARBON while `agy models` fails with the long sign-in URL.
  const modelsErr = join(f.home, 'account.json')
  writeFileSync(modelsErr, JSON.stringify({ models: FULL, rejects: [CARBON], error: longSignInUrl }))
  // Keep fake ACP rejecting CARBON on session/set_model without triggering the fake ACP's blanket signedOut gate:
  // only `models` needs the sign-in error for this regression, so override the CLI script cleanly.
  const fake = join(f.home, 'fake-split.mjs')
  const originalFake = fileURLToPath(new URL('./fake-acp-stale.mjs', import.meta.url))
  writeFileSync(fake, `
    import { readFileSync } from 'node:fs'
    if (process.argv[3] === 'models') {
      const cfg = JSON.parse(readFileSync(${JSON.stringify(modelsErr)}, 'utf8'))
      if (cfg.error) { console.error(cfg.error); process.exit(1) }
    }
    await import(${JSON.stringify(originalFake)})
  `)
  const bin = join(f.home, 'agy-split')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${f.home}' "$@"\n`)
  chmodSync(bin, 0o755)
  const n = await startFakeNode(t)
  const logs = []
  writeFileSync(modelsErr, JSON.stringify({ models: FULL }))
  const runtime = createAgyRuntime({ home: f.home, agyDir: f.agyDir, agyBin: bin, personadBin: join(f.home, 'no-personad'), jarvisdBin: join(f.home, 'no-personad'), stateHome: join(f.home, '.persona2'), socketPath: n.path, catalogIdleMs: 50, log: (m) => logs.push(m) })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  await until('split discovery', () => (n.last('runtime.launchers')?.launchers[0].models.length || 0) === FULL.length)

  // Now simulate `agy` ACP rejecting set_model (with `account.json` error cleared during ACP handshake but active for models).
  writeFileSync(modelsErr, JSON.stringify({ models: FULL, rejects: [CARBON] }))
  const fakeModelsFail = join(f.home, 'fail-models')
  writeFileSync(fake, `
    import { existsSync, readFileSync } from 'node:fs'
    if (process.argv[3] === 'models' && existsSync(${JSON.stringify(fakeModelsFail)})) {
      console.error(${JSON.stringify(longSignInUrl)})
      process.exit(1)
    }
    await import(${JSON.stringify(originalFake)})
  `)
  writeFileSync(fakeModelsFail, '1')
  await assert.rejects(n.peer.call('session.start', { cwd: f.home }), /sign-in required/i)
  assert.ok(logs.some((line) => /agy model discovery error: .*sign-in required/.test(line)))
})

test('an implicit settings label agy still accepts starts on the catalog ID it spells (#35881)', async (t) => {
  // agy 1.6.1 resolves its older label "Gemini 4 Neon (XHigh)" to the model the catalog now names "Gemini Neon (XHigh)".
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME)
  const setModels = () => f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId)

  const { session } = await f.n.peer.call('session.start', { cwd: f.home })
  assert.equal(session.model, NEON_ID)
  assert.deepEqual(setModels(), [NEON_ID], 'agy gets the model ID, never the settings label')
  assert.equal(f.launcherModel(), NEON_ID)
  assert.deepEqual((await f.n.peer.call('launchers.models', {})).models.filter((entry) => entry.default).map((entry) => entry.id), [NEON_ID])

  const check = await f.check()
  assert.equal(check.ok, true)
  assert.equal(check.model, NEON_ID)
  assert.ok(setModels().every((value) => value === NEON_ID))
  assert.deepEqual(f.logs.filter((line) => /unknown settings\.json model/.test(line)), [])
})

test('an unresolved implicit settings display name falls back to the ACP current model', async (t) => {
  const f = await fixture(t, NEON_CATALOG, RETIRED_NAME)
  const setModels = () => f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId)

  const { session } = await f.n.peer.call('session.start', { cwd: f.home })
  assert.equal(session.model, CURRENT_MODEL)
  assert.deepEqual(setModels(), [], 'the stale display name must not be sent when the catalog is known')
  assert.ok(f.logs.some((line) => /unknown settings\.json model "Gemini 9 Retired \(XHigh\)"/.test(line)))
  assert.equal(f.launcherModel(), undefined)

  const check = await f.check()
  assert.equal(check.ok, true)
  assert.equal(check.model, CURRENT_MODEL)
  assert.deepEqual(setModels(), [])
})

test('valid settings model IDs and current display names still apply', async (t) => {
  for (const [label, configured] of [['ID', NEON_ID], ['current display name', NEON_NAME]]) {
    await t.test(label, async (t) => {
      const f = await fixture(t, NEON_CATALOG, configured)
      const { session } = await f.n.peer.call('session.start', { cwd: f.home })
      assert.equal(session.model, NEON_ID)
      assert.ok(f.calls().filter((call) => call.method === 'session/set_model').some((call) => call.params.modelId === NEON_ID))
      assert.equal(f.launcherModel(), NEON_ID)
    })
  }
})

test('an explicitly supplied unknown model still fails instead of falling back', async (t) => {
  const f = await fixture(t, NEON_CATALOG, NEON_ID)
  await assert.rejects(
    f.n.peer.call('session.start', { cwd: f.home, model: OLD_NEON_NAME }),
    /Unknown model ID: Gemini 4 Neon \(XHigh\)/,
  )
  await assert.rejects(f.check(OLD_NEON_NAME), /Unknown model ID/)
  assert.deepEqual(f.logs.filter((line) => /unknown settings\.json model/.test(line)), [])
})

// A settings.json value reaches session/set_model only as an ID the catalog lists: while the catalog is cold nothing is
// sent, whatever the value looks like, and after the refresh only a resolved ID is.
const COLD_SETTINGS = [
  ['a label agy still accepts', OLD_NEON_NAME, NEON_ID, false],
  ['a label nothing spells', RETIRED_NAME, CURRENT_MODEL, true],
  ['a single-word unknown label', 'RetiredModel', CURRENT_MODEL, true],
  ['a mixed-case spelling of an ID', 'Gemini-4-Neon-XHigh', NEON_ID, false],
  ['a retired model ID', 'gemini-9-retired-xhigh', CURRENT_MODEL, true],
]

test('a cold catalog resolves the implicit settings label after a refresh instead of sending it (#35881)', async (t) => {
  for (const [label, configured, model, warned] of COLD_SETTINGS) {
    await t.test(label, async (t) => {
      const f = await fixture(t, NEON_CATALOG, configured, { waitForCatalog: false, holdDiscovery: true })
      // Keep currentModelId visible while withholding availableModels, so startup cannot resolve the name early.
      f.account({ models: NEON_CATALOG, omitAvailableModels: true })
      const setModels = () => f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId)

      const starting = f.n.peer.call('session.start', { cwd: f.home })
      await until('the cold session', () => f.calls().some((call) => call.method === 'session/new'))
      await new Promise((resolve) => setTimeout(resolve, 200))
      assert.deepEqual(setModels(), [], 'nothing is sent while the catalog is still unknown')
      f.holdDiscovery(false)

      const { session } = await starting
      assert.equal(session.model, model)
      assert.deepEqual(setModels(), warned ? [] : [model], 'agy never gets the settings label')
      assert.equal(f.logs.some((line) => /unknown settings\.json model .* after catalog refresh/.test(line)), warned)
    })
  }
})

test('a cold availability check and a cold resume send only a resolved settings model (#35881)', async (t) => {
  for (const [label, configured, model, warned] of COLD_SETTINGS.slice(2)) {
    await t.test(`check: ${label}`, async (t) => {
      const f = await fixture(t, NEON_CATALOG, configured, { waitForCatalog: false, holdDiscovery: true })
      f.account({ models: NEON_CATALOG, omitAvailableModels: true })
      const setModels = () => f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId)

      const checking = f.check()
      await until('the cold check session', () => f.calls().some((call) => call.method === 'session/new'))
      await new Promise((resolve) => setTimeout(resolve, 200))
      assert.deepEqual(setModels(), [], 'nothing is sent while the catalog is still unknown')
      f.holdDiscovery(false)

      const result = await checking
      assert.equal(result.ok, true)
      assert.equal(result.model, model)
      assert.deepEqual(setModels(), warned ? [] : [model])
    })
    await t.test(`resume: ${label}`, async (t) => {
      const f = await fixture(t, NEON_CATALOG, configured, { waitForCatalog: false, holdDiscovery: true })
      f.account({ models: NEON_CATALOG, omitAvailableModels: true })
      const setModels = () => f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId)
      const raw = '11111111-2222-4333-8444-555555555555'
      mkdirSync(join(f.agyDir, 'brain', raw), { recursive: true })

      const sending = f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: 'hello' })
      await until('the cold resume', () => f.calls().some((call) => call.method === 'session/resume' || call.method === 'session/load'))
      await new Promise((resolve) => setTimeout(resolve, 200))
      assert.deepEqual(setModels(), [], 'nothing is sent while the catalog is still unknown')
      f.holdDiscovery(false)

      await sending
      await until('the resumed prompt', () => f.calls().some((call) => call.method === 'session/prompt'))
      assert.deepEqual(setModels(), warned ? [] : [model])
    })
  }
})

test('a cold effort-only mode change derives the model only from the resolved settings ID (#35881)', async (t) => {
  for (const [label, configured, model] of [
    ['a label agy still accepts', OLD_NEON_NAME, NEON_ID],
    ['a mixed-case spelling of an ID', 'Gemini-4-Neon-XHigh', NEON_ID],
    ['a single-word unknown label', 'RetiredModel', undefined],
    ['a retired model ID', 'gemini-9-retired-xhigh', undefined],
  ]) {
    await t.test(label, async (t) => {
      const f = await fixture(t, NEON_CATALOG, configured, { waitForCatalog: false, holdDiscovery: true })
      // The resumed session reports no model of its own, so an effort-only change falls back to settings.json, and the
      // effort switch reports another model, which exercises the rollback to the remembered model.
      f.account({ models: NEON_CATALOG, omitSessionModels: true, configModel: 'gemini-flash-low' })
      const setModels = () => f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId)
      const raw = '22222222-3333-4444-8555-666666666666'
      mkdirSync(join(f.agyDir, 'brain', raw), { recursive: true })

      const changing = f.n.peer.call('session.modes', { session_id: `agy-${raw}`, effort: 'low' })
      await until('the cold resume', () => f.calls().some((call) => call.method === 'session/resume' || call.method === 'session/load'))
      await new Promise((resolve) => setTimeout(resolve, 200))
      assert.deepEqual(setModels(), [], 'nothing is sent while the catalog is still unknown')
      f.holdDiscovery(false)

      await changing
      if (model) {
        assert.ok(setModels().length > 0 && setModels().every((value) => value === model), `only ${model} is sent: ${JSON.stringify(setModels())}`)
      } else {
        assert.deepEqual(setModels(), [], 'no settings-derived model is sent')
        assert.ok(f.logs.some((line) => /unknown settings\.json model .* after catalog refresh/.test(line)))
      }
    })
  }
})

test('cold starts honour the catalog retry backoff instead of rediscovering on every start (#35881)', async (t) => {
  const f = await fixture(t, NEON_CATALOG, RETIRED_NAME, { waitForCatalog: false, modelsFail: 'temporary network glitch' })
  f.account({ models: NEON_CATALOG, omitAvailableModels: true })
  await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /agy model discovery error/.test(line)))
  const failed = f.discoveries()

  for (let i = 0; i < 3; i++) {
    const { session } = await f.n.peer.call('session.start', { cwd: f.home })
    assert.equal(session.model, CURRENT_MODEL)
  }
  assert.equal(f.discoveries(), failed, 'no start runs agy models again before the retry time')
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_model'), [])
  assert.ok(f.logs.some((line) => /unknown settings\.json model .* after catalog refresh/.test(line)))
})

test('an effort-only mode change never rolls back to a settings model the refreshed catalog dropped (#35881)', async (t) => {
  // The catalog still lists the configured model when the change starts; ACP refuses it and a refresh drops it.
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME)
  f.account({ models: [model(CURRENT_MODEL, 'Gemini Flash (High)')], omitSessionModels: true, configModel: 'gemini-flash-low', rejects: [NEON_ID] })
  const raw = '33333333-4444-4555-8666-777777777771'
  mkdirSync(join(f.agyDir, 'brain', raw), { recursive: true })

  await f.n.peer.call('session.modes', { session_id: `agy-${raw}`, effort: 'low' })
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId), [NEON_ID],
    'only the one attempt the stale catalog allowed, no rollback to the dropped model')
  assert.ok(f.logs.some((line) => /unknown settings\.json model .* after catalog refresh/.test(line)))
})

test('a cold start re-probes a catalog whose last discovery failed on sign-in or timed out (#35881)', async (t) => {
  for (const [label, options, failed, recover] of [
    ['sign-in', { modelsFail: 'Please sign in' }, /agy model discovery error/, (f) => rmSync(join(f.home, 'models-fail'), { force: true })],
    ['timeout', { holdDiscovery: true, modelsTimeoutMs: 250 }, /did not answer within/i, (f) => f.holdDiscovery(false)],
  ]) {
    await t.test(label, async (t) => {
      const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, ...options })
      f.account({ models: NEON_CATALOG, omitAvailableModels: true })
      await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => failed.test(line)))
      recover(f) // the user signs in, or agy answers again, well inside the retry backoff

      const { session } = await f.n.peer.call('session.start', { cwd: f.home })
      assert.equal(session.model, NEON_ID)
      assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId), [NEON_ID])
    })
  }
})

test('a sign-in change lifts the catalog backoff with no agy acp running (#35881)', async (t) => {
  let stamp = 'signed-out'
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, modelsFail: 'Please sign in', readCredentialStamp: async () => stamp })
  await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /agy model discovery error/.test(line)))
  rmSync(join(f.home, 'models-fail'), { force: true })
  await assert.rejects(f.n.peer.call('launchers.models', {}), /sign in/i, 'an unchanged sign-in keeps the backoff')
  assert.equal(f.discoveries(), 1)

  stamp = 'signed-in'
  const result = await f.n.peer.call('launchers.models', {})
  assert.deepEqual(result.models.map((entry) => entry.id), NEON_CATALOG.map((entry) => entry.modelId))
  assert.equal(f.discoveries(), 2)
})

test('a sign-in completed while a failing discovery runs lifts its backoff (#35881)', async (t) => {
  for (const [label, options, failed] of [
    ['timeout', { holdDiscovery: true, modelsTimeoutMs: 400 }, /did not answer within/i],
    ['slow sign-in failure', { holdDiscovery: true, modelsFail: 'Please sign in' }, /Please sign in/],
  ]) {
    await t.test(label, async (t) => {
      let stamp = 'none'
      const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, readCredentialStamp: async () => stamp, ...options })
      await until('the first discovery', () => f.discoveries() >= 1)
      stamp = 'signed-in' // the user signs in while that discovery still runs
      if (!options.modelsTimeoutMs) f.holdDiscovery(false)
      await until('the failed first discovery', () => f.logs.some((line) => failed.test(line)))
      f.holdDiscovery(false)
      rmSync(join(f.home, 'models-fail'), { force: true })

      const result = await f.n.peer.call('launchers.models', {})
      assert.deepEqual(result.models.map((entry) => entry.id), NEON_CATALOG.map((entry) => entry.modelId))
      assert.equal(f.discoveries(), 2)
    })
  }
})

test('concurrent lookups after a sign-in change keep the backoff a failed retry just set (#35881)', async (t) => {
  let stamp = 'signed-out', reads = 0, releaseSecond
  const second = new Promise((resolve) => { releaseSecond = resolve })
  // Read 1 is the first discovery's own; reads 2 and 3 are the two lookups', and the second one waits.
  const readCredentialStamp = async () => (++reads === 3 && await second, stamp)
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, modelsFail: 'Please sign in', readCredentialStamp })
  await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /Please sign in/.test(line)))
  stamp = 'signed-in'
  writeFileSync(join(f.home, 'models-fail'), 'temporary network glitch')

  const first = f.n.peer.call('launchers.models', {}).catch((error) => error)
  const later = f.n.peer.call('launchers.models', {}).catch((error) => error)
  await until('the retry failing', () => f.discoveries() >= 2 && f.logs.some((line) => /temporary network glitch/.test(line)))
  assert.match((await first).message, /temporary network glitch/)
  releaseSecond()
  assert.match((await later).message, /temporary network glitch/)
  assert.equal(f.discoveries(), 2, 'the second lookup does not clear the new backoff and run agy models again')
})

test('a waiting lookup can still use the same catalog after a concurrent refresh timeout', async (t) => {
  let pause, release
  const stamp = 'account:alpha'
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, {
    modelsTimeoutMs: 1200,
    readCredentialStamp: async () => {
      const pending = pause
      pause = undefined
      if (pending) await pending
      return stamp
    },
  })
  pause = new Promise(resolve => { release = resolve })
  const lookup = params => f.n.peer.call('launchers.models', params)
  const waiting = lookup({}).catch(error => error)
  try {
    await until('lookup awaiting its sign-in snapshot', () => !pause)
    f.holdDiscovery(true)
    await assert.rejects(lookup({ refresh: true }), /did not answer within/i)
  } finally {
    f.holdDiscovery(false)
    release()
  }
  const result = await waiting
  assert.ifError(result instanceof Error ? result : undefined)
  assert.deepEqual(result.models.map(m => m.id), NEON_CATALOG.map(m => m.modelId))
  assert.equal(f.discoveries(), 2, 'the waiting lookup must not retry discovery')
})

test('lookups waiting on their sign-in check never lift a backoff another lookup renewed (#35881)', async (t) => {
  const signedOut = async (t, readCredentialStamp) => {
    const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, modelsFail: 'Please sign in', readCredentialStamp })
    await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /Please sign in/.test(line)))
    return f
  }
  const lookup = (f, params = {}) => f.n.peer.call('launchers.models', params).catch((error) => error)

  await t.test('one lookup while others keep failing', async (t) => {
    let stamp = 's0', hold = null, held = 0
    const f = await signedOut(t, async () => (hold && (held++, await hold.promise), stamp))
    let release
    hold = { promise: new Promise((resolve) => { release = resolve }) }
    stamp = 's1'
    const waiting = lookup(f)
    await until('the lookup checking the sign-in', () => held === 1)
    hold = null
    await lookup(f, { refresh: true }) // another lookup retries meanwhile and fails again
    stamp = 's2'
    release()
    assert.match((await waiting).message, /Please sign in/)
    assert.equal(held, 1)
    assert.equal(f.discoveries(), 2, 'the waiting lookup keeps the renewed backoff instead of checking and retrying again')
  })

  await t.test('a wave of lookups under a flipping sign-in', async (t) => {
    // Read 1 is the first discovery's own; reads 2 to 4 are the three lookups', held; later reads flip between accounts.
    let reads = 0
    const gates = []
    const f = await signedOut(t, async () => {
      const read = ++reads
      if (read === 1) return 'acct-a'
      if (read <= 4) return await new Promise((resolve) => { gates.push(() => resolve('acct-b')) })
      return read % 2 ? 'acct-a' : 'acct-b'
    })
    const wave = [lookup(f), lookup(f), lookup(f)]
    await until('three lookups checking the sign-in', () => gates.length === 3)
    for (const [i, open] of gates.entries()) {
      open()
      assert.match((await wave[i]).message, /Please sign in/)
    }
    assert.equal(f.discoveries(), 2, 'one retry for the whole wave')
    assert.equal(reads, 4, 'each waiting lookup uses its one sign-in snapshot for the retry decision')
  })

  await t.test('two lookups with the sign-in flipping back', async (t) => {
    let reads = 0, releaseSecond
    const second = new Promise((resolve) => { releaseSecond = resolve })
    const stamps = { 1: 'acct-a', 2: 'acct-b', 4: 'acct-a' }
    const f = await signedOut(t, async () => {
      const read = ++reads
      if (read === 3) await second
      return stamps[read] ?? 'acct-b'
    })
    const first = lookup(f), later = lookup(f)
    await until('the retry failing', () => f.discoveries() >= 2)
    assert.match((await first).message, /Please sign in/)
    releaseSecond()
    assert.match((await later).message, /Please sign in/)
    assert.equal(f.discoveries(), 2)
  })
})

test('a channel switched to an API key keeps a sign-in failure\'s backoff without reading the sign-in (#35881)', async (t) => {
  let reads = 0
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, modelsFail: 'Please sign in', readCredentialStamp: async () => (reads++, 'signed-out') })
  await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /Please sign in/.test(line)))
  writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({ model: OLD_NEON_NAME, modelProvider: 'gemini' }))
  const before = reads

  await assert.rejects(f.n.peer.call('launchers.models', {}), /Please sign in/)
  assert.equal(reads, before, 'no sign-in stamp is read for an API-key channel')
  assert.equal(f.discoveries(), 1)
})

test('a failed availability check never reports an unresolved settings value as its model (#35881)', async (t) => {
  const f = await fixture(t, NEON_CATALOG, OLD_NEON_NAME, { waitForCatalog: false, modelsFail: 'Please sign in' })
  f.account({ models: NEON_CATALOG, omitAvailableModels: true })
  await until('the failed first discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /agy model discovery error/.test(line)))

  const result = await f.n.peer.call('launchers.check', { cwd: f.home, prompt: 'Reply with OK', refresh_quota: true })
  assert.equal(result.ok, false)
  assert.notEqual(result.model, OLD_NEON_NAME)
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_model'), [])
})

test('launcher publication hides an unresolved ID-like settings value once the catalog is known', async (t) => {
  const f = await fixture(t, NEON_CATALOG, 'retired-model-id')
  assert.equal(f.launcherModel(), undefined)
  const result = await f.n.peer.call('launchers.models', {})
  assert.equal(result.models.some((entry) => entry.default), false)
})

function writeRecordedTranscript(agyDir, rawId, modelValue, extraSteps = []) {
  const logs = join(agyDir, 'brain', rawId, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const baseSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-21T02:00:00Z', content: 'Work on task' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-21T02:00:05Z', model: modelValue, input_tokens: 1000, cache_read_tokens: 200000, output_tokens: 100, content: 'Done.' },
    ...extraSteps,
  ]
  const body = `${baseSteps.map((s) => JSON.stringify(s)).join('\n')}\n`
  writeFileSync(join(logs, 'transcript.jsonl'), body)
  writeFileSync(join(logs, 'transcript_full.jsonl'), body)
}

test('resuming or compacting a CLI session preserves its transcript model even without a default catalog or settings model (#36645)', async (t) => {
  await t.test('failed default discovery restores recorded model from ACP availableModels and does not write .persona-model', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, modelsFail: 'Please sign in' })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    await until('failed default discovery', () => f.discoveries() >= 1 && f.logs.some((line) => /agy model discovery error/.test(line)))
    const raw = 'aaaaaaaa-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, NEON_ID)

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    const sessionCalls = f.calls().filter((call) => call.params?.sessionId === raw && /^session\/(resume|load|set_model|prompt)$/.test(call.method))
    assert.deepEqual(sessionCalls.map((call) => [call.method, call.params?.modelId]), [
      ['session/resume', undefined],
      ['session/set_model', NEON_ID],
      ['session/prompt', undefined],
    ])
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)
  })

  await t.test('cold catalog with omitted availableModels still restores syntactic transcript model ID before /compact', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, holdDiscovery: true })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    f.account({ models: NEON_CATALOG, omitAvailableModels: true })
    const raw = 'bbbbbbbb-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, NEON_ID)

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [NEON_ID],
    )
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)
  })

  await t.test('recorded transcript model wins over a different settings.json default model', async (t) => {
    const f = await fixture(t, NEON_CATALOG, CURRENT_MODEL, { waitForCatalog: false, holdDiscovery: true })
    f.account({ models: NEON_CATALOG, omitAvailableModels: true })
    const raw = 'cccccccc-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, NEON_ID)

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [NEON_ID],
    )
  })

  await t.test('older display label recorded in transcript resolves to catalog ID through ACP availableModels', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, modelsFail: 'Please sign in' })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    await until('failed default discovery', () => f.discoveries() >= 1)
    const raw = 'dddddddd-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, OLD_NEON_NAME)

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: 'Continue' })
    await until('resumed prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [NEON_ID],
    )
  })

  await t.test('retired transcript model is not sent when ACP availableModels is known', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, modelsFail: 'Please sign in' })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    await until('failed default discovery', () => f.discoveries() >= 1)
    const raw = 'eeeeeeee-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, 'gemini-9-retired-xhigh')

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw), [])
  })

  await t.test('a prior permission-only session.modes load does not shadow the transcript model on the next send', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, modelsFail: 'Please sign in' })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    await until('failed default discovery', () => f.discoveries() >= 1)
    const raw = 'ffffffff-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, NEON_ID)

    await f.n.peer.call('session.modes', { session_id: `agy-${raw}`, permission_mode: 'acceptEdits' })
    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [NEON_ID],
    )
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)
  })

  await t.test('later interactive CLI model switch after silent /compact is respected on reload', async (t) => {
    const f = await fixture(t, FULL, '', { waitForCatalog: false, modelsFail: 'Please sign in', sharedAcpIdleMs: 60 })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    await until('failed default discovery', () => f.discoveries() >= 1)
    const raw = '12121212-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, CARBON)

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('first compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    await until('first compact settles', () => f.n.last('runtime.sessions')?.sessions.find((s) => s.session_id === `agy-${raw}`)?.status !== 'working')
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)

    // Wait for idle ACP worker to exit, then simulate the user switching models in interactive CLI.
    await until('idle worker exited', () => f.logs.some((line) => /agy acp exited .*reason=idle/.test(line)), 5000)
    const switchedModel = 'gemini-carbon-medium'
    writeRecordedTranscript(f.agyDir, raw, CARBON, [
      { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-21T02:10:00Z', content: 'Continue on medium' },
      { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: '2026-12-21T02:10:05Z', model: switchedModel, input_tokens: 1000, output_tokens: 100, content: 'Switched.' },
    ])

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true })
    await until('second compact prompt sent', () => f.calls().filter((call) => call.method === 'session/prompt' && call.params?.sessionId === raw).length >= 2)
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [CARBON, switchedModel],
    )
  })

  await t.test('non-default channel resumes and restores transcript model without relying on default catalog', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, modelsFail: 'Please sign in' })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    await until('failed default discovery', () => f.discoveries() >= 1)
    const raw = '34343434-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, NEON_ID)
    const channel = { id: 'managed-gemini', launcher: 'agy-gemini', auth_mode: 'api_key', rev: 1, env: { GEMINI_API_KEY: 'test-key' } }

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: '/compact', compact_only: true, silent: true, channel })
    await until('managed compact prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [NEON_ID],
    )
  })

  await t.test('transcript restore with previous effort does not persist .persona-model', async (t) => {
    const f = await fixture(t, NEON_CATALOG, '', { waitForCatalog: false, modelsFail: 'Please sign in', sharedAcpIdleMs: 60 })
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    f.account({ models: NEON_CATALOG, omitAvailableModels: true })
    await until('failed default discovery', () => f.discoveries() >= 1)
    const { session } = await f.n.peer.call('session.start', { cwd: f.home })
    const raw = session.session_id.replace(/^agy-/, '')
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)

    // Record a transcript model (with effort suffix) while keeping .persona-model absent, then let the idle worker exit.
    await until('initial idle worker exited', () => f.logs.some((line) => /agy acp exited .*reason=idle/.test(line)), 5000)
    writeRecordedTranscript(f.agyDir, raw, NEON_ID)

    // First send restores NEON_ID from transcript, records effort='xhigh' from suffix, and does not write .persona-model.
    await f.n.peer.call('session.send', { session_id: session.session_id, text: 'first' })
    await until('first prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    await until('first turn settles', () => f.n.last('runtime.sessions')?.sessions.find((s) => s.session_id === session.session_id)?.status !== 'working')
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)

    // After a second idle exit, reload passes both transcript_model=true and previous effort='xhigh' through thought_level.
    const idleCount = f.logs.filter((line) => /agy acp exited .*reason=idle/.test(line)).length
    await until('second idle worker exited', () => f.logs.filter((line) => /agy acp exited .*reason=idle/.test(line)).length > idleCount, 5000)
    await f.n.peer.call('session.send', { session_id: session.session_id, text: 'second' })
    await until('second prompt sent', () => f.calls().filter((call) => call.method === 'session/prompt' && call.params?.sessionId === raw).length >= 2)
    assert.ok(
      f.calls().some((call) => call.method === 'session/set_config_option' && call.params?.sessionId === raw && call.params?.configId === 'thought_level' && call.params?.value === 'xhigh'),
      'expected thought_level set_config_option during cold-catalog effort restore',
    )
    assert.equal(existsSync(join(f.agyDir, 'brain', raw, '.persona-model')), false)
  })

  await t.test('non-default channel effort restore uses active channel catalog instead of default catalog variants', async (t) => {
    const f = await fixture(t, FULL, '')
    writeFileSync(join(f.agyDir, 'settings.json'), JSON.stringify({}))
    const channelModel = 'gemini-carbon-medium'
    // The default catalog holds gemini-carbon-high, while the managed channel defaults to CURRENT_MODEL and only also advertises gemini-carbon-medium.
    f.account({ models: [model(CURRENT_MODEL, 'Gemini Flash (High)'), model(channelModel, 'Gemini Carbon (Medium)')] })
    const raw = '78787878-1111-4222-8333-444444444444'
    writeRecordedTranscript(f.agyDir, raw, channelModel)
    const channel = { id: 'managed-gemini', launcher: 'agy-gemini', auth_mode: 'api_key', rev: 1, env: { GEMINI_API_KEY: 'test-key' } }

    await f.n.peer.call('session.send', { session_id: `agy-${raw}`, text: 'continue', effort: 'high', channel })
    await until('managed prompt sent', () => f.calls().some((call) => call.method === 'session/prompt' && call.params?.sessionId === raw))
    assert.deepEqual(
      f.calls().filter((call) => call.method === 'session/set_model' && call.params?.sessionId === raw).map((call) => call.params.modelId),
      [channelModel],
    )
    assert.ok(
      f.calls().some((call) => call.method === 'session/set_config_option' && call.params?.sessionId === raw && call.params?.configId === 'thought_level' && call.params?.value === 'high'),
      'expected thought_level to be applied via active channel rather than rewritten via default catalog',
    )
  })
})
