import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { findConfiguredModel, mapModels } from '../lib/models.js'
import { toAgyId } from '../lib/map.js'

const entries = ['medium', 'high', 'low', 'xhigh', 'max'].map((level) => ({ modelId: `gemini-future-${level}`, name: `Gemini Future (${level})` }))
const AUTO_REFUSAL_NOTICE = 'agy 拒绝了 Auto 模式，已改由 Persona 自动批准权限请求'

test('native catalog preserves new IDs, defaults and only advertised thinking variants', () => {
  const models = mapModels([...entries, entries[0], { modelId: 'single', name: 'Single' }], entries[1].name)
  assert.equal(models.length, 6)
  assert.equal(models[1].default, true)
  for (const model of models.slice(0, -1)) {
    assert.deepEqual(model.efforts, ['low', 'medium', 'high', 'xhigh', 'max'])
    assert.equal(model.default_effort, model.id.split('-').at(-1))
  }
  assert.deepEqual(models.at(-1).efforts, [])
  assert.equal(models.at(-1).default_effort, undefined)
})

test('a settings.json label maps to the catalog ID its words spell, never to a guess (#35881)', () => {
  const catalog = mapModels([
    { modelId: 'gemini-4-neon-high', name: 'Gemini Neon (High)' },
    { modelId: 'gemini-4-neon-xhigh', name: 'Gemini Neon (XHigh)' },
    { modelId: 'claude-opus-5-5-low', name: 'Claude Opus 5.5 (Low)' },
    { modelId: 'gemini-pro-orchestrator-neon', name: 'Orchestrator (Neon)' },
  ])
  const id = (value, entries = catalog) => findConfiguredModel(entries, value)?.id
  // agy still resolves the label it saved before its catalog renamed the model.
  assert.equal(id('Gemini 4 Neon (XHigh)'), 'gemini-4-neon-xhigh')
  assert.equal(id('  Claude Opus 5.5 (Low) '), 'claude-opus-5-5-low')
  // An ID or the current display name maps as before, whatever another entry spells.
  assert.equal(id('gemini-4-neon-high'), 'gemini-4-neon-high')
  assert.equal(id('Gemini Neon (XHigh)'), 'gemini-4-neon-xhigh')
  assert.equal(id('Orchestrator (Neon)'), 'gemini-pro-orchestrator-neon')
  // Nothing close enough: a family, a retired label, an empty or non-string value, or a spelling two IDs share.
  for (const value of ['Gemini Neon', 'Gemini 9 Neon (XHigh)', 'gemini', '', '   ', '()', undefined, 42]) {
    assert.equal(id(value), undefined, `${JSON.stringify(value)} must not map`)
  }
  assert.equal(id('Gemini X', [{ id: 'gemini-x' }, { id: 'Gemini-X' }]), undefined)
  assert.equal(id('Gemini Neon', [{ id: 'gemini-4-neon-high', name: 'Gemini Neon' }, { id: 'gemini-4-neon-xhigh', name: 'Gemini Neon' }]), undefined)

  const marked = (configured) => mapModels(catalog, configured).filter((entry) => entry.default).map((entry) => entry.id)
  assert.deepEqual(marked('Gemini 4 Neon (XHigh)'), ['gemini-4-neon-xhigh'])
  assert.deepEqual(marked('Gemini 9 Neon (XHigh)'), [])
  assert.deepEqual(marked(''), [])
})

async function fixture(t, options = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-models-'))
  const catalog = (value) => {
    // The fake agy reads this from its fallback timer, in another process. Never expose a truncated document.
    const file = join(home, 'catalog.json')
    writeFileSync(`${file}.next`, JSON.stringify(value))
    renameSync(`${file}.next`, file)
  }
  catalog(options.initialCatalog ?? { models: entries })
  const agyDir = join(home, 'settings')
  mkdirSync(agyDir)
  const settings = (value) => writeFileSync(join(agyDir, 'settings.json'), JSON.stringify(value))
  settings({ model: entries[1].name, agentMode: 'auto' })
  const bin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  chmodSync(bin, 0o755)
  if (options.modelsTimeoutMs) execFileSync(bin, ['--warm'])
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin: bin, checkTimeoutMs: options.checkTimeoutMs, personadBin: '/missing', socketPath: n.path, log: options.log ?? (() => {}),
    modelsTimeoutMs: options.modelsTimeoutMs, catalogEveryMs: options.catalogEveryMs, catalogTtlMs: options.catalogTtlMs, catalogMaxMs: options.catalogMaxMs,
    catalogIdleMs: options.catalogIdleMs })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await n.ready
  const callsPath = join(home, 'calls.jsonl')
  writeFileSync(callsPath, '')
  const calls = () => readFileSync(callsPath, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const modelsCalls = () => {
    try {
      return readFileSync(join(home, 'models-calls.jsonl'), 'utf8').trim().split('\n').filter(Boolean).map((line) => JSON.parse(line).at)
    } catch {
      return []
    }
  }
  if (options.noStart) return { n, home, catalog, calls, settings, modelsCalls, runtime }
  const { session } = await n.peer.call('session.start', { cwd: home })
  const sessionId = session.session_id
  const row = () => n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === sessionId)
  return { n, home, catalog, settings, sessionId, row, session, calls }
}

function customizeFakeAcp(home, replacements) {
  const original = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  let source = readFileSync(original, 'utf8')
  for (const [from, to] of replacements) {
    assert.ok(source.includes(from), `fake ACP source must contain ${JSON.stringify(from)}`)
    source = source.replace(from, to)
  }
  const fake = join(home, 'fake-acp-custom.mjs')
  writeFileSync(fake, source)
  const bin = join(home, 'agy')
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  chmodSync(bin, 0o755)
}

function assertFallbackAttribution(logs, expected, refreshed = false) {
  const matches = logs.filter((line) => line.includes('falling back to the ACP default model'))
  assert.equal(matches.length, 1)
  const prefix = `agy: unknown settings.json model "${expected.requested_model}"${refreshed ? ' after catalog refresh' : ''}; falling back to the ACP default model`
  assert.ok(matches[0].startsWith(`${prefix}; {`))
  assert.deepEqual(JSON.parse(matches[0].slice(prefix.length + 2)), expected)
}

async function modePermissionFixture(t, controls = {}, startParams = {}) {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: entries, refuseAuto: controls.refuseAuto, settingsModeUpdates: controls.settingsModeUpdates })
  f.settings({ model: entries[1].name, agentMode: controls.agentMode ?? 'default' })
  const { session } = await f.n.peer.call('session.start', { cwd: f.home, ...startParams })
  const sessionId = session.session_id
  const row = () => f.n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === sessionId)
  const answers = () => f.calls().filter((call) => typeof call.id === 'string' && call.id.startsWith('read-permission-') && call.result)
  const items = () => f.n.peer.call('session.items', { session_id: sessionId })
  return { ...f, session, sessionId, row, answers, items }
}

async function pendingPermission(fixture) {
  let answer
  fixture.n.resolve = (interaction) => {
    assert.equal(interaction.kind, 'permission')
    return new Promise((resolve) => { answer = resolve })
  }
  const modes = fixture.n.peer.call('session.modes', { session_id: resumedSession, model: entries[2].modelId })
  await until('the resume permission is pending', () => fixture.n.asked.length === 1 && fixture.calls().some((call) => call.method === 'fake/permission'))
  return {
    modes,
    answered() {
      assert.ok(answer, 'the permission resolver was installed')
      answer({ allow: true })
    },
  }
}

const selected = (optionId) => ({ outcome: { outcome: 'selected', optionId } })

test('catalog discovery and refresh use native CLI data and current settings', async (t) => {
  const { n, catalog, settings } = await fixture(t)
  let result = await n.peer.call('launchers.models', {})
  assert.equal(result.models.find((model) => model.default)?.id, entries[1].modelId)
  catalog({ models: [...entries, { modelId: 'new-native-model', name: 'New Native Model', contextColumn: 'context_window=256k' }] })
  settings({ model: 'new-native-model' })
  result = await n.peer.call('launchers.models', { refresh: true })
  assert.equal(result.models.at(-1).default, true)
  assert.equal(result.models.at(-1).context_window, 256_000)
  assert.equal(result.models[0].context_window, undefined)
  await until('native configuration', () => n.last('runtime.launchers')?.launchers[0].model === 'new-native-model')
  catalog({ error: 'Please sign in' })
  await assert.rejects(n.peer.call('launchers.models', { refresh: true }), /Please sign in/)
})

test('launcher publication uses model ID rather than display name from settings.json', async (t) => {
  const { n, catalog, settings } = await fixture(t, { noStart: true })
  const models = [
    { modelId: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' },
    { modelId: 'gemini-4-neon-xhigh', name: 'Gemini 4 Neon (XHigh)' },
  ]
  settings({ model: 'Gemini 4 Neon (XHigh)', agentMode: 'default' })
  catalog({ models })
  const result = await n.peer.call('launchers.models', { refresh: true })
  assert.equal(result.models.find((model) => model.default)?.id, 'gemini-4-neon-xhigh')
  await until('launcher publishes model id', () => n.last('runtime.launchers')?.launchers[0].model === 'gemini-4-neon-xhigh')
  for (const event of n.all('runtime.launchers')) {
    assert.notEqual(event.launchers[0]?.model, 'Gemini 4 Neon (XHigh)')
  }
})

test('session controls confirm native state and preserve acknowledged fields on failure', async (t) => {
  const { n, sessionId, row, session } = await fixture(t)
  assert.equal(n.hello.caps.model, true)
  assert.equal(n.hello.caps.models, true)
  assert.equal(session.model, entries[1].modelId)
  assert.equal(session.permission_mode, 'auto')
  assert.equal(session.effort, 'high')
  await until('empty owned session remains listed', () => row()?.status === 'idle')
  await n.peer.call('session.modes', { session_id: sessionId, model: entries[1].modelId, permission_mode: 'auto' })
  await until('native configuration', () => row()?.model === entries[1].modelId && row()?.permission_mode === 'auto')
  await assert.rejects(n.peer.call('session.modes', { session_id: sessionId, model: 'missing' }), /Model unavailable/)
  assert.equal(row().model, entries[1].modelId)
  await n.peer.call('session.modes', { session_id: sessionId, effort: 'low' })
  await until('native configuration', () => row()?.model === entries[2].modelId && row()?.effort === 'low')
  await assert.rejects(n.peer.call('session.modes', { session_id: sessionId, model: entries[1].modelId, effort: 'ultra' }), /Thinking level unavailable/)
  await until('native configuration', () => row()?.model === entries[1].modelId && row()?.effort === 'high')
  await n.peer.call('session.modes', { session_id: sessionId, permission_mode: 'bypassPermissions' })
  await until('native configuration', () => row()?.permission_mode === 'bypassPermissions')
})

test('a model pick or a thought-level switch applies the advertised native variant', async (t) => {
  const { n, sessionId, row, calls } = await fixture(t)
  const advertised = await n.peer.call('launchers.models', {})
  assert.deepEqual(advertised.models.find((model) => model.id === 'gemini-future-xhigh')?.efforts, ['low', 'medium', 'high', 'xhigh', 'max'])
  for (const effort of ['low', 'medium', 'high', 'xhigh', 'max']) {
    const model = `gemini-future-${effort}`
    await n.peer.call('session.modes', { session_id: sessionId, model })
    await until(`ACP selected ${model}`, () => row()?.model === model && row()?.effort === effort)
    assert.equal(calls().filter((call) => call.method === 'session/set_model').at(-1)?.params.modelId, model)
  }
  for (const effort of ['xhigh', 'max', 'medium']) {
    await n.peer.call('session.modes', { session_id: sessionId, effort })
    await until(`ACP selected ${effort}`, () => row()?.model === `gemini-future-${effort}` && row()?.effort === effort)
  }
})

test('uses the ACP session window until the transcript reports its own', async (t) => {
  const { n, home, catalog } = await fixture(t, { noStart: true })
  catalog({ models: entries, windows: { [entries[0].modelId]: 524288, [entries[2].modelId]: 131072 } })
  const { session } = await n.peer.call('session.start', { cwd: home })
  const row = () => n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)
  await until('initial ACP window', () => row()?.context_window === 524288)
  await n.peer.call('session.modes', { session_id: session.session_id, model: entries[2].modelId })
  await until('new model window', () => row()?.context_window === 131072)
  const logs = join(home, 'settings', 'brain', session.session_id.slice(4), '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript.jsonl'), JSON.stringify({ step_index: 0, type: 'PLANNER_RESPONSE',
    model: entries[2].modelId.toUpperCase(), content: 'Done', input_tokens: 8000, context_window: 64000 }) + '\n')
  await n.peer.call('session.rename', { session_id: session.session_id, title: 'Recorded usage' })
  await until('transcript window overrides ACP', () => row()?.context_tokens === 8000 && row()?.context_window === 64000)
})

test('a rejected startup configuration closes the newly created native session', async (t) => {
  const { n, calls } = await fixture(t)
  await assert.rejects(n.peer.call('session.start', { model: 'missing' }), /Model unavailable/)
  assert.equal(calls().filter((call) => call.method === 'session/close').length, 1)
})


test('availability checks use native ACP and deny tools without phone cards', async (t) => {
  const { n, home, catalog, calls } = await fixture(t, { noStart: true })
  catalog({ models: entries, askPermission: true })
  const result = await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK' })
  assert.equal(n.hello.caps.check, true)
  assert.equal(result.ok, true)
  assert.equal(result.answer, 'OK')
  assert.equal(result.model, entries[1].modelId)
  assert.equal(n.asked.length, 0)
  assert.equal(calls().find((call) => call.method === 'session/set_mode')?.params?.modeId, 'default')
  assert.equal(calls().find((call) => call.id === 'check-permission')?.result?.outcome?.outcome, 'cancelled')
  assert.equal(calls().filter((call) => call.method === 'session/close').length, 1)
  assert.equal(n.last('runtime.sessions')?.sessions.length ?? 0, 0)
})

test('availability checks honor explicit params.model (by id and display name) over settings.json default', async (t) => {
  const { n, home, calls } = await fixture(t, { noStart: true })
  const byId = await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK', model: entries[2].modelId })
  assert.equal(byId.ok, true)
  assert.equal(byId.model, entries[2].modelId)
  const byName = await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK', model: entries[3].name })
  assert.equal(byName.ok, true)
  assert.equal(byName.model, entries[3].modelId)
  const blank = await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK', model: '   ' })
  assert.equal(blank.ok, true)
  assert.equal(blank.model, entries[1].modelId)
  assert.deepEqual(
    calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId),
    [entries[2].modelId, entries[3].modelId, entries[1].modelId],
  )
})

test('availability checks reject an unavailable params.model and close the check session instead of probing the default', async (t) => {
  const { n, home, calls } = await fixture(t, { noStart: true })
  await assert.rejects(
    n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK', model: 'missing-model' }),
    /Model unavailable/,
  )
  assert.deepEqual(
    calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId),
    ['missing-model'],
  )
  assert.equal(calls().filter((call) => call.method === 'session/prompt').length, 0)
  assert.equal(calls().filter((call) => call.method === 'session/close').length, 1)
})

// An Antigravity CLI without session/set_mode (#14533): a check needs no mode switch, so it passes; a start that asks
// for a mode other than the default says the CLI is too old, and one that asks for the default starts.
test('availability checks and default-mode starts work on a CLI without session/set_mode', async (t) => {
  const { n, home, catalog, settings, calls } = await fixture(t, { noStart: true })
  catalog({ models: entries, noSetMode: true })
  settings({ model: entries[1].name, agentMode: 'default' })
  const result = await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK' })
  assert.equal(result.ok, true)
  assert.equal(result.answer, 'OK')
  assert.equal(calls().filter((call) => call.method === 'session/close').length, 1)
  await assert.rejects(n.peer.call('session.start', { cwd: home, permission_mode: 'acceptEdits' }), /too old to switch to the "accept-edits" mode.*Please update agy/)
  const { session } = await n.peer.call('session.start', { cwd: home, permission_mode: 'default' })
  assert.ok(session.session_id)
})

test('availability checks switch to the default mode only where the CLI lists one', async (t) => {
  const { n, home, catalog, calls } = await fixture(t, { noStart: true })
  catalog({ models: entries, availableModes: [{ id: 'accept-edits' }, { id: 'plan' }] })
  assert.equal((await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK' })).ok, true)
  assert.equal(calls().filter((call) => call.method === 'session/set_mode').length, 0)
  catalog({ models: entries, availableModes: [{ id: 'default' }, { id: 'plan' }] })
  assert.equal((await n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK' })).ok, true)
  assert.deepEqual(calls().filter((call) => call.method === 'session/set_mode').map((call) => call.params.modeId), ['default'])
})

test('failed availability inference closes the check session and propagates the native error', async (t) => {
  const { n, home, catalog, calls } = await fixture(t, { noStart: true })
  catalog({ models: entries, promptError: 'Provider unavailable' })
  await assert.rejects(n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK' }), /Provider unavailable/)
  assert.equal(calls().filter((call) => call.method === 'session/close').length, 1)
})

test('an availability timeout cancels its prompt and closes the session', async (t) => {
  // Warm the ACP process before measuring the prompt timeout.
  const { n, home, catalog, calls } = await fixture(t, { checkTimeoutMs: 200 })
  catalog({ models: entries, holdPrompt: true })
  await assert.rejects(n.peer.call('launchers.check', { cwd: home, prompt: 'Reply with OK' }), /timed out/)
  assert.equal(calls().filter((call) => call.method === 'session/cancel').length, 1)
  assert.equal(calls().filter((call) => call.method === 'session/close').length, 1)
})


for (const model of [entries[1].name, entries[1].modelId]) {
  test(`new sessions apply the configured default ${model}`, async (t) => {
    const { n, home, settings, calls } = await fixture(t, { noStart: true })
    settings({ model })
    const result = await n.peer.call('session.start', { cwd: home })
    assert.equal(result.session.model, entries[1].modelId)
    assert.equal(calls().find((call) => call.method === 'session/set_model')?.params?.modelId, entries[1].modelId)
  })
}

test('an explicit caller model overrides the configured default', async (t) => {
  const { n, home } = await fixture(t, { noStart: true })
  const result = await n.peer.call('session.start', { cwd: home, model: entries[2].modelId })
  assert.equal(result.session.model, entries[2].modelId)
  assert.equal(result.session.effort, 'low')
})

test('an unknown initial settings model logs ACP default fallback attribution', async (t) => {
  const logs = []
  const requested = 'missing-settings-model'
  const { n, home, settings } = await fixture(t, { noStart: true, log: (line) => logs.push(line) })
  settings({ model: requested, agentMode: 'default' })
  const { session } = await n.peer.call('session.start', { cwd: home })
  assertFallbackAttribution(logs, {
    conversation_id: session.session_id,
    channel_id: 'native',
    requested_model: requested,
    actual_model: 'gemini-future',
    reason: 'not_in_catalog',
  })
})

test('an unresolved settings model after refresh logs ACP default fallback attribution', async (t) => {
  const logs = []
  const requested = 'missing-after-refresh'
  const sessionId = 'agy-11111111-2222-3333-4444-555555555555'
  const { n, home, catalog, settings, modelsCalls } = await fixture(t, { noStart: true, log: (line) => logs.push(line) })
  await until('startup catalog is ready', () => modelsCalls().length === 1 && n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  // Older ACP can omit both the current model and configuration on resume.
  customizeFakeAcp(home, [
    ['availableModels: settings().models', 'availableModels: []'],
    ['currentModelId: model', 'currentModelId: undefined'],
  ])
  settings({ model: requested, agentMode: 'default' })
  catalog({ models: entries, omitResumeConfig: true })
  await n.peer.call('session.modes', { session_id: sessionId, effort: 'low' })
  assertFallbackAttribution(logs, {
    conversation_id: sessionId,
    channel_id: 'native',
    requested_model: requested,
    actual_model: 'unknown',
    reason: 'unresolved_after_refresh',
  }, true)
})

test('a settings model rejected after refresh logs ACP default fallback attribution', async (t) => {
  const logs = []
  const { n, home, catalog, settings, calls, modelsCalls } = await fixture(t, { noStart: true, log: (line) => logs.push(line) })
  await until('startup catalog is ready', () => modelsCalls().length === 1 && n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  customizeFakeAcp(home, [
    ['availableModels: settings().models', 'availableModels: []'],
    [
      'if (!settings().models.some((entry) => entry.modelId === params.modelId))',
      'if (params.modelId === settings().rejectSetModel || !settings().models.some((entry) => entry.modelId === params.modelId))',
    ],
    [
      "error = { code: -32602, message: 'Model unavailable' }",
      "error = { code: -32602, message: params.modelId === settings().rejectSetModel ? 'Unknown model' : 'Model unavailable' }",
    ],
  ])
  settings({ model: entries[1].name, agentMode: 'default' })
  catalog({ models: entries, rejectSetModel: entries[1].modelId })
  const { session } = await n.peer.call('session.start', { cwd: home })
  assert.deepEqual(calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId), [entries[1].modelId])
  assertFallbackAttribution(logs, {
    conversation_id: session.session_id,
    channel_id: 'native',
    requested_model: entries[1].name,
    actual_model: 'gemini-future',
    reason: 'rejected_after_refresh',
  }, true)
})

test('changing permissions alone does not apply the configured model', async (t) => {
  const { n, calls } = await fixture(t, { noStart: true })
  await n.peer.call('session.modes', { session_id: 'agy-11111111-2222-3333-4444-555555555555', permission_mode: 'default' })
  assert.equal(calls().filter((call) => call.method === 'session/set_model').length, 0)
})

const resumedSession = 'agy-11111111-2222-3333-4444-555555555555'

test('history stays passive and the first resumed prompt applies the native default', async (t) => {
  const { n, home, calls } = await fixture(t, { noStart: true })
  mkdirSync(join(home, 'settings', 'brain', resumedSession.slice(4)), { recursive: true })
  await n.peer.call('session.items', { session_id: resumedSession })
  assert.deepEqual(calls(), [])

  await n.peer.call('session.send', { session_id: resumedSession, text: 'Continue' })
  await until('resumed prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  const requests = calls().filter((call) => call.method?.startsWith('session/'))
  assert.deepEqual(requests.map(({ method }) => method), ['session/resume', 'session/set_model', 'session/prompt'])
  assert.equal(requests[1].params.modelId, entries[1].modelId)
})

test('a model explicitly picked for a resumed send wins over the default', async (t) => {
  const { n, calls } = await fixture(t, { noStart: true })
  await n.peer.call('session.send', { session_id: resumedSession, text: 'Continue', model: entries[2].modelId })
  await until('resumed prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  assert.deepEqual(calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId), [entries[2].modelId])
})

test('a model selected with session modes survives the next send on the same connection', async (t) => {
  const { n, calls } = await fixture(t, { noStart: true })
  await n.peer.call('session.modes', { session_id: resumedSession, model: entries[2].modelId })
  await n.peer.call('session.send', { session_id: resumedSession, text: 'Continue' })
  await until('resumed prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  assert.deepEqual(calls().filter((call) => call.method === 'session/set_model').map((call) => call.params.modelId), [entries[2].modelId])
})

test('a resumed prompt with no configured model keeps the ACP model', async (t) => {
  const { n, calls, settings } = await fixture(t, { noStart: true })
  settings({})
  await n.peer.call('session.send', { session_id: resumedSession, text: 'Continue' })
  await until('resumed prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  assert.equal(calls().some((call) => call.method === 'session/set_model'), false)
})

test('a native turn already in progress does not receive an automatic model change', async (t) => {
  const { n, home, calls } = await fixture(t, { noStart: true })
  const db = new DatabaseSync(join(home, 'settings', 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare("INSERT INTO conversation_summaries VALUES (?, ?, 1, 0, 0, '', '[]', '')")
    .run(resumedSession.slice(4), 'CASCADE_RUN_STATUS_RUNNING')
  db.close()

  await n.peer.call('session.send', { session_id: resumedSession, text: 'Continue' })
  await until('resumed prompt sent', () => calls().some((call) => call.method === 'session/prompt'))
  assert.equal(calls().some((call) => call.method === 'session/set_model'), false)
})

test('refused auto automatically approves git status, rg and an MCP read without phone cards', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: true }, { assistant: true, permission_mode: 'auto', prompt: 'ask-read-permissions' })
  await until('all three read permissions are answered', () => f.answers().length === 3)
  await until('the task turn ends', () => f.row()?.status === 'done')
  assert.deepEqual({
    mode: f.row()?.permission_mode ?? 'default',
    cards: f.n.asked.map((interaction) => interaction.tool_name),
    answers: f.answers().map((answer) => ({ id: answer.id, result: answer.result })).sort((a, b) => a.id.localeCompare(b.id)),
  }, {
    mode: 'bypassPermissions',
    cards: [],
    // An Assistant session answers once and never with allow_always (#16220), so no native grant outlives the command gate.
    answers: [
      { id: 'read-permission-git-status', result: selected('allow') },
      { id: 'read-permission-mcp', result: selected('allow') },
      { id: 'read-permission-rg', result: selected('allow') },
    ],
  })
})

test('refused auto publishes the applied Persona mode and exactly one fallback notice', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: true }, { assistant: true, permission_mode: 'auto' })
  // Starting a task can apply its requested mode again; the session still gets only one notice.
  await f.n.peer.call('session.modes', { session_id: f.sessionId, permission_mode: 'auto' })
  const page = await f.items()
  const notices = page.items.filter((item) => item.kind === 'notice')
  assert.deepEqual({ mode: f.session.permission_mode, notices: notices.map((item) => item.text) }, {
    mode: 'bypassPermissions',
    notices: [AUTO_REFUSAL_NOTICE],
  })
  assert.equal(notices[0]?.role, 'system')
})

test('a settings-derived session follows agentMode changes without a companion restart', async (t) => {
  const f = await modePermissionFixture(t, { agentMode: 'default', refuseAuto: true, settingsModeUpdates: true })
  f.settings({ model: entries[1].name, agentMode: 'auto' })
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the permission after the settings change is answered', () => f.answers().length === 1)
  await until('the turn after the settings change ends', () => f.row()?.status === 'done')
  assert.deepEqual({
    mode: f.row()?.permission_mode ?? 'default',
    cards: f.n.asked.length,
    answer: f.answers()[0].result,
  }, { mode: 'bypassPermissions', cards: 0, answer: selected('always') })
})

test('an explicit session mode remains authoritative over agy settings changes', async (t) => {
  const f = await modePermissionFixture(t, { agentMode: 'default', refuseAuto: true, settingsModeUpdates: true }, { permission_mode: 'plan' })
  f.n.resolve = () => ({ allow: true })
  f.settings({ model: entries[1].name, agentMode: 'auto' })
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the explicitly planned permission is answered', () => f.answers().length === 1)
  await until('the explicit-mode turn ends', () => f.row()?.status === 'done')
  assert.deepEqual({
    mode: f.row()?.permission_mode ?? 'default',
    cards: f.n.asked.length,
    answer: f.answers()[0].result,
  }, { mode: 'plan', cards: 1, answer: selected('allow') })
})

for (const [permissionMode, nativeMode] of [['default', 'default'], ['plan', 'plan'], ['acceptEdits', 'accept-edits']]) {
  test(`explicit ${permissionMode} keeps forwarding permission requests as phone cards`, async (t) => {
    const f = await modePermissionFixture(t, { refuseAuto: true }, { permission_mode: permissionMode })
    f.n.resolve = () => ({ allow: true })
    await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
    await until('the phone answer reaches agy', () => f.answers().length === 1)
    await until('the asking-mode turn ends', () => f.row()?.status === 'done')
    assert.equal(f.n.asked.length, 1)
    assert.equal(f.n.asked[0].kind, 'permission')
    assert.deepEqual(f.answers()[0].result, selected('allow'))
    assert.equal(f.calls().filter((call) => call.method === 'session/set_mode').at(-1)?.params?.modeId, nativeMode)
  })
}

test('accepted native auto remains auto and is not broadened to bypass', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: false }, { permission_mode: 'auto' })
  assert.equal(f.session.permission_mode, 'auto')
  f.n.resolve = () => ({ allow: true })
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('native auto forwards its permission request', () => f.answers().length === 1)
  await until('the native-auto turn ends', () => f.row()?.status === 'done')
  assert.equal(f.row()?.permission_mode, 'auto')
  assert.equal(f.n.asked.length, 1)
  assert.deepEqual(f.answers()[0].result, selected('allow'))
  assert.deepEqual(f.calls().filter((call) => call.method === 'session/set_mode').map((call) => call.params.modeId), ['auto'])
  assert.equal((await f.items()).items.some((item) => item.kind === 'notice' && item.text === AUTO_REFUSAL_NOTICE), false)
})

test('a newer explicit asking mode wins over an in-flight auto fallback', async (t) => {
  // Start already refused so the initial auto fallback settles deterministically. A repeated identical
  // session.modes(auto) is otherwise deduplicated by the applied-mode cache, and the cache is only cleared by
  // the fake's trailing config echo whose ordering races the set_mode completion.
  const f = await modePermissionFixture(t, { refuseAuto: true }, { permission_mode: 'auto' })
  const fallbackCallsBefore = f.calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length
  f.catalog({ models: entries, refuseAuto: true, holdFallback: true })
  const autoChange = f.n.peer.call('session.modes', { session_id: f.sessionId, permission_mode: 'auto' })
  await until('the refused-auto fallback starts', () => f.calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length > fallbackCallsBefore)
  const planChange = f.n.peer.call('session.modes', { session_id: f.sessionId, permission_mode: 'plan' })
  const deadline = Date.now() + 250
  await until('the explicit plan is sent or the fallback can finish', () => f.calls().some((call) => call.method === 'session/set_mode' && call.params?.modeId === 'plan') || Date.now() > deadline, 500)
  f.catalog({ models: entries, refuseAuto: true, holdFallback: true, releaseFallback: true })
  await Promise.all([autoChange, planChange])
  f.n.resolve = () => ({ allow: true })
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the permission after the explicit change is answered', () => f.answers().length === 1)
  await until('the explicit-mode turn ends', () => f.row()?.status === 'done')
  assert.equal(f.row()?.permission_mode, 'plan')
  assert.equal(f.n.asked.length, 1)
  assert.deepEqual(f.answers()[0].result, selected('allow'))
  assert.equal(f.calls().filter((call) => call.method === 'session/set_mode').at(-1)?.params?.modeId, 'plan')
})

test('interrupt cancels a permission that is waiting for the auto fallback', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: false }, { permission_mode: 'auto' })
  f.catalog({ models: entries, refuseAutoOnPrompt: true, holdFallback: true })
  const sending = f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the refused-auto fallback starts', () => f.calls().some((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits'), 10_000)
  await until('the permission reaches the runtime', () => f.calls().some((call) => call.method === 'fake/permission'), 10_000)
  await new Promise((resolve) => setImmediate(resolve))
  const interrupting = f.n.peer.call('session.interrupt', { session_id: f.sessionId })
  await until('interrupt reaches agy', () => f.calls().some((call) => call.method === 'session/cancel'))
  f.catalog({ models: entries, refuseAutoOnPrompt: true, holdFallback: true, releaseFallback: true })
  await Promise.all([sending, interrupting])
  await until('the fallback settles the interrupted permission', () => f.answers().length === 1)
  assert.deepEqual(f.answers()[0].result, { outcome: { outcome: 'cancelled' } })
})

test('an explicit asking mode is reapplied after native settings change it', async (t) => {
  const f = await modePermissionFixture(t, { agentMode: 'default', refuseAuto: false, settingsModeUpdates: true }, { permission_mode: 'plan' })
  f.n.resolve = () => ({ allow: true })
  f.settings({ model: entries[1].name, agentMode: 'auto' })
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the native settings update applies', () => f.answers().length === 1)
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the next turn restores the explicit mode', () => f.answers().length === 2)
  assert.equal(f.calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'plan').length, 2)
  assert.equal(f.row()?.permission_mode, 'plan')
  assert.equal(f.n.asked.length, 2)
})

test('a delayed default after auto acknowledgement still uses the fallback', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: true, autoThenDefault: true }, { permission_mode: 'auto' })
  await until('the delayed refusal finishes', () => f.row()?.permission_mode === 'bypassPermissions')
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-read-permission' })
  await until('the delayed-fallback permission is answered', () => f.answers().length === 1)
  assert.equal(f.n.asked.length, 0)
  assert.deepEqual(f.answers()[0].result, selected('always'))
  const notices = (await f.items()).items.filter((item) => item.kind === 'notice' && item.text === AUTO_REFUSAL_NOTICE)
  assert.equal(notices.length, 1)
})

test('auto-mode refusal notice shifts projected seq without misaligning item usage or model', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: true }, { assistant: true, permission_mode: 'auto' })
  const rawId = f.sessionId.replace(/^agy-/, '')
  const logs = join(f.home, 'settings', 'brain', rawId, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const at = '2026-11-21T10:00:00Z'
  const rawSteps = [
    { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Run check' },
    {
      step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at,
      model: 'claude-opus-5-5-high', thinking: 'Checking', content: 'Running tool',
      input_tokens: 1200, cache_read_tokens: 48800, cache_write_tokens: 300, output_tokens: 180,
      tool_calls: [{ name: 'run_command', args: { CommandLine: 'echo ok' } }],
    },
    { step_index: 2, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: at, content: 'ok' },
    {
      step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at,
      model: 'claude-opus-5-5-high', content: 'Done.',
      input_tokens: 500, cache_read_tokens: 51000, output_tokens: 70,
    },
    { step_index: 4, source: 'MODEL', type: 'GENERIC', status: 'RUNNING', created_at: at, content: 'Later running' },
  ]
  await f.n.peer.call('session.watch', { session_id: f.sessionId })
  writeFileSync(join(logs, 'transcript_full.jsonl'), rawSteps.map((s) => JSON.stringify(s)).join('\n') + '\n')
  f.runtime.pollAppend(rawId)
  await until('initial native transcript pushed', () => f.n.last('session.items')?.to_seq === 6)

  const page = await f.items()
  assert.equal(page.items[0].kind, 'notice')
  assert.equal(page.items[0].text, AUTO_REFUSAL_NOTICE)
  assert.equal(page.items[0].seq, 1)
  assert.equal(page.items[0].usage, undefined)
  assert.equal(page.items[0].model, undefined)

  // Raw step 1 shifted to projected seq 3; raw step 3 shifted to projected seq 5.
  const step1Items = page.items.filter((item) => item.seq === 3)
  assert.equal(step1Items.length, 3)
  const wantStep1Usage = [{ model: 'claude-opus-5-5-high', in: 1200, out: 180, cache_read: 48800, cache_write: 300 }]
  assert.deepEqual(step1Items[0].usage, wantStep1Usage)
  assert.equal(step1Items[1].usage, undefined)
  assert.equal(step1Items[2].usage, undefined)
  assert.deepEqual(step1Items.map((item) => item.model), ['claude-opus-5-5-high', 'claude-opus-5-5-high', 'claude-opus-5-5-high'])

  const step3Item = page.items.find((item) => item.seq === 5)
  assert.equal(step3Item.text, 'Done.')
  assert.equal(step3Item.model, 'claude-opus-5-5-high')
  assert.deepEqual(step3Item.usage, [{ model: 'claude-opus-5-5-high', in: 500, out: 70, cache_read: 51000 }])

  // session.item returns exact projected usage on #0 and omits it on secondary #1.
  const primary = await f.n.peer.call('session.item', { session_id: f.sessionId, item_id: step1Items[0].id })
  assert.deepEqual(primary.usage, wantStep1Usage)
  assert.equal(primary.model, 'claude-opus-5-5-high')
  const secondary = await f.n.peer.call('session.item', { session_id: f.sessionId, item_id: step1Items[1].id })
  assert.equal(secondary.usage, undefined)
  assert.equal(secondary.model, 'claude-opus-5-5-high')

  const batchCount = f.n.all('session.items').length
  appendFileSync(join(logs, 'transcript_full.jsonl'), JSON.stringify({ ...rawSteps[4], status: 'DONE', content: 'Updated output' }) + '\n')
  const batch = await until('mode-notice-shifted result update', () => f.n.all('session.items').slice(batchCount)
    .find((candidate) => candidate.items?.some((item) => item.text === 'Updated output')))
  const updated = batch.items.find((item) => item.text === 'Updated output')
  assert.equal(updated.kind, 'tool_result')
  assert.equal(updated.seq, 6, 'raw GENERIC seq 5 becomes projected seq 6 after the mode notice')
  assert.equal(batch.history, page.history)
  assert.equal(batch.update, true)
})

// #11106: an expired sign-in makes agy models hang rather than fail. The timeout says what to do about it.
test('a discovery that times out reports an expired sign-in', async (t) => {
  // Startup and the explicit lookup may share a flight. Both need the stalled catalog.
  const { n, catalog } = await fixture(t, { noStart: true, modelsTimeoutMs: 300, initialCatalog: { hang: true } })
  await assert.rejects(n.peer.call('launchers.models', { refresh: true }), /sign-in may have expired\. Run agy once/)
  catalog({ models: entries })
  const result = await n.peer.call('launchers.models', { refresh: true })
  assert.equal(result.models.length, entries.length)
})

// #11106: discoveries that keep timing out back off, doubling the wait; one that answers brings the usual pace back.
test('periodic discovery backs off while it keeps timing out', { timeout: 30_000 }, async (t) => {
  const { n, catalog, modelsCalls } = await fixture(t, { noStart: true, modelsTimeoutMs: 250, catalogEveryMs: 1000, catalogMaxMs: 10_000 })
  await until('startup discovery finishes', () => modelsCalls().length === 1 && n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  catalog({ hang: true })
  await until('four periodic discoveries', () => modelsCalls().length >= 5, 20_000)
  const at = modelsCalls()
  // at[0] is the start's own discovery; each periodic one that times out doubles the next wait (1s, 2s, 4s, 8s).
  const gaps = [at[2] - at[1], at[3] - at[2], at[4] - at[3]]
  assert.ok(gaps[1] > gaps[0] * 1.4 && gaps[2] > gaps[1] * 1.4, `gaps grow: ${gaps.join(', ')}`)
  catalog({ models: entries })
  const before = modelsCalls().length
  await until('a discovery answers', () => modelsCalls().length > before, 20_000)
  await until('the usual pace again', () => modelsCalls().length >= before + 2, 20_000)
  const after = modelsCalls()
  assert.ok(after.at(-1) - after.at(-2) < 1500, `back to every 1000 ms: ${after.at(-1) - after.at(-2)} ms`)
})

test('default runtime discovers models once at startup and refreshes on demand without periodic background polling', async (t) => {
  const { n, modelsCalls } = await fixture(t, { noStart: true, catalogTtlMs: 200 })
  await until('startup discovery finishes', () => modelsCalls().length === 1 && n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  await n.peer.call('launchers.models', {})
  assert.equal(modelsCalls().length, 1, 'cached catalog reused within TTL')
  await new Promise((resolve) => setTimeout(resolve, 320))
  assert.equal(modelsCalls().length, 1, 'no periodic background polling runs while idle')
  await n.peer.call('launchers.models', {})
  await until('expired TTL refreshes on demand, in the background', () => modelsCalls().length === 2)
})

test('the companion entry leaves catalog discovery on demand (#18722)', () => {
  const source = readFileSync(new URL('../companion.mjs', import.meta.url), 'utf8')
  const call = /\bcreateAgyRuntime\s*\(\s*\{/.exec(source)
  assert.ok(call, 'The companion must call createAgyRuntime with an options object')

  const start = source.indexOf('(', call.index) + 1
  let end = start
  let depth = 1
  for (; end < source.length && depth > 0; end++) {
    if (source[end] === '(') depth++
    else if (source[end] === ')') depth--
  }
  assert.equal(depth, 0, 'The createAgyRuntime call must have a matching closing parenthesis')

  const args = source.slice(start, end - 1)
  for (const [, interval] of args.matchAll(/[,{]\s*(?:catalogEveryMs|'catalogEveryMs'|"catalogEveryMs")\s*:\s*([^,}]*)/g)) {
    assert.equal(interval.trim(), '0', 'Periodic catalog refresh must stay disabled in the production companion. ' +
      'Each refresh cold-starts agy and signs in again. Picker refreshes and on-demand lookups after TTL expiry are sufficient.')
  }
})

test('timed catalog refresh waits for a pending permission before discovery', { timeout: 10_000 }, async (t) => {
  const f = await fixture(t, { noStart: true, catalogEveryMs: 1000, catalogIdleMs: 10 })
  await until('startup discovery finishes', () => f.modelsCalls().length === 1 && f.n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  f.catalog({ models: entries, askPermissionOnResume: true })
  const permission = await pendingPermission(f)
  const before = f.modelsCalls().length
  await new Promise((resolve) => setTimeout(resolve, 1100))
  assert.equal(f.modelsCalls().length, before, 'timed refresh must not start agy models while a permission is pending')
  permission.answered()
  await permission.modes
  await until('one refresh after the permission is answered', () => f.modelsCalls().length === before + 1)
})

test('on-demand catalog refresh waits for a pending permission before discovery', async (t) => {
  const f = await fixture(t, { noStart: true, catalogIdleMs: 10 })
  await until('startup discovery finishes', () => f.modelsCalls().length === 1 && f.n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  f.catalog({ models: entries, askPermissionOnResume: true })
  const permission = await pendingPermission(f)
  const before = f.modelsCalls().length
  const result = await f.n.peer.call('launchers.models', { refresh: true })
  assert.equal(result.models.length, entries.length)
  assert.equal(f.modelsCalls().length, before, 'on-demand refresh must answer from cache while a permission is pending')
  permission.answered()
  await permission.modes
  await until('one coalesced refresh after the permission is answered', () => f.modelsCalls().length === before + 1)
})

test('periodic discovery publishes a changed catalog while idle, before the cached list expires', async (t) => {
  const { n, catalog, settings } = await fixture(t, { noStart: true, catalogEveryMs: 300, catalogTtlMs: 60_000 })
  const published = () => n.last('runtime.launchers')?.launchers[0].models
  await until('startup catalog', () => published()?.length === entries.length)
  catalog({ models: [{ modelId: 'new-native-model', name: 'New Native Model' }] })
  settings({ model: 'new-native-model' })
  await until('refreshed catalog', () => published()?.[0]?.id === 'new-native-model')
  const { models } = await n.peer.call('launchers.models', {})
  assert.deepEqual(models.map((model) => [model.id, model.default]), [['new-native-model', true]])
})

test('on-demand discovery serves cached models after a sign-in timeout while explicit refresh retries immediately', async (t) => {
  const logs = []
  const { n, catalog, modelsCalls } = await fixture(t, { noStart: true, modelsTimeoutMs: 250, catalogTtlMs: 500, catalogMaxMs: 10_000, log: (line) => logs.push(line) })
  await until('startup discovery finishes', () => modelsCalls().length === 1 && n.last('runtime.launchers')?.launchers[0].models.length === entries.length)
  const saved = await n.peer.call('launchers.models', {})
  catalog({ hang: true })
  await new Promise((resolve) => setTimeout(resolve, 550))
  assert.deepEqual(await n.peer.call('launchers.models', {}), saved)
  await until('the background discovery times out', () => logs.some((line) => line.startsWith('agy model discovery error:')))
  assert.equal(modelsCalls().length, 2)

  catalog({ models: entries })
  assert.deepEqual(await n.peer.call('launchers.models', {}), saved)
  assert.equal(modelsCalls().length, 2, 'unforced lookup during backoff window does not spawn agy models')

  const refreshed = await n.peer.call('launchers.models', { refresh: true })
  assert.equal(refreshed.models.length, entries.length)
  assert.equal(modelsCalls().length, 3, 'explicit refresh bypasses backoff and clears it')
  const cached = await n.peer.call('launchers.models', {})
  assert.equal(cached.models.length, entries.length)
  assert.equal(modelsCalls().length, 3)
})

test('explicit bypassPermissions auto-approves Bash, file edits and writes without settings.json', async (t) => {
  const f = await modePermissionFixture(t, { refuseAuto: false }, { permission_mode: 'bypassPermissions' })
  rmSync(join(f.home, 'settings', 'settings.json'), { force: true })
  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-mixed-permissions' })
  await until('all mixed permissions are answered', () => f.answers().length === 3)
  await until('the mixed-permission turn ends', () => f.row()?.status === 'done')
  assert.deepEqual({
    mode: f.row()?.permission_mode ?? 'default',
    cards: f.n.asked.length,
    answers: f.answers().map((answer) => ({ id: answer.id, result: answer.result })).sort((a, b) => a.id.localeCompare(b.id)),
  }, {
    mode: 'bypassPermissions',
    cards: 0,
    answers: [
      { id: 'read-permission-bash', result: selected('always') },
      { id: 'read-permission-edit', result: selected('once') },
      { id: 'read-permission-write', result: selected('always-write') },
    ],
  })
})

test('explicit bypassPermissions survives companion restart via brain dir persistence and reapplies accept-edits on resume', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-bypass-restart-'))
  const agyDir = join(home, 'settings')
  mkdirSync(join(agyDir, 'brain', '11111111-2222-3333-4444-555555555555'), { recursive: true })
  writeFileSync(join(home, 'catalog.json'), JSON.stringify({ models: entries, resetModeOnResume: true }))
  const bin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  chmodSync(bin, 0o755)
  t.after(() => rmSync(home, { recursive: true, force: true }))

  const n1 = await startFakeNode(t)
  const rt1 = createAgyRuntime({ home, agyDir, agyBin: bin, personadBin: '/missing', socketPath: n1.path, log: () => {} })
  rt1.start()
  await n1.ready
  const { session } = await n1.peer.call('session.start', { cwd: home, permission_mode: 'bypassPermissions' })
  assert.equal(session.permission_mode, 'bypassPermissions')
  await rt1.stop()

  // New companion process starts with empty in-memory sessionModes and no settings.json.
  const n2 = await startFakeNode(t)
  const rt2 = createAgyRuntime({ home, agyDir, agyBin: bin, personadBin: '/missing', socketPath: n2.path, log: () => {} })
  t.after(async () => { await rt2.stop() })
  rt2.start()
  await n2.ready
  await n2.peer.call('session.send', { session_id: session.session_id, text: 'ask-read-permissions' })
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
  const answers = () => calls().filter((call) => typeof call.id === 'string' && call.id.startsWith('read-permission-') && call.result)
  await until('resumed session auto-approves all permissions after companion restart', () => answers().length === 3)
  const row = () => n2.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)
  await until('resumed turn finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

test('deferred bypassPermissions start reapplies accept-edits after session/resume resets native mode', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-deferred-bypass-'))
  const agyDir = join(home, 'settings')
  mkdirSync(agyDir, { recursive: true })
  writeFileSync(join(home, 'catalog.json'), JSON.stringify({ models: entries, resetModeOnResume: true }))
  const bin = join(home, 'agy')
  const personadBin = join(home, 'personad')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  writeFileSync(personadBin, '#!/bin/sh\nexit 0\n')
  chmodSync(bin, 0o755)
  chmodSync(personadBin, 0o755)
  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin: bin, personadBin, socketPath: n.path, log: () => {} })
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  runtime.start()
  await n.ready
  const { session } = await n.peer.call('session.start', {
    cwd: home, prompt: 'ask-read-permissions', defer_mcp: true, permission_mode: 'bypassPermissions',
  })
  assert.equal(session.starting, true)
  assert.equal(session.permission_mode, 'bypassPermissions')
  await n.peer.call('session.send', { session_id: session.session_id, text: 'ask-read-permissions' })
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
  const answers = () => calls().filter((call) => typeof call.id === 'string' && call.id.startsWith('read-permission-') && call.result)
  await until('deferred bypass turn auto-approves permissions', () => answers().length === 3)
  const row = () => n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)
  await until('deferred bypass turn finishes', () => row()?.status === 'done')
  assert.equal(n.asked.length, 0)
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(calls().filter((call) => call.method === 'session/resume').length, 1)
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

async function restartedBypassFixture(t, afterRestartCatalog = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-bypass-shadow-'))
  const agyDir = join(home, 'settings')
  const rawId = '11111111-2222-3333-4444-555555555555'
  mkdirSync(join(agyDir, 'brain', rawId), { recursive: true })
  const writeCatalog = (value) => {
    const file = join(home, 'catalog.json')
    writeFileSync(`${file}.next`, JSON.stringify(value))
    renameSync(`${file}.next`, file)
  }
  writeCatalog({ models: entries, resetModeOnResume: true })
  const bin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(bin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`)
  chmodSync(bin, 0o755)
  t.after(() => rmSync(home, { recursive: true, force: true }))

  const n1 = await startFakeNode(t)
  const rt1 = createAgyRuntime({ home, agyDir, agyBin: bin, personadBin: '/missing', socketPath: n1.path, log: () => {} })
  rt1.start()
  await n1.ready
  const { session } = await n1.peer.call('session.start', { cwd: home, permission_mode: 'bypassPermissions' })
  assert.equal(session.permission_mode, 'bypassPermissions')
  assert.equal(readFileSync(join(agyDir, 'brain', rawId, '.persona-permission-mode'), 'utf8').trim(), 'bypassPermissions')
  await rt1.stop()

  writeCatalog({ models: entries, resetModeOnResume: true, ...afterRestartCatalog })
  const n2 = await startFakeNode(t)
  const rt2 = createAgyRuntime({ home, agyDir, agyBin: bin, personadBin: '/missing', socketPath: n2.path, log: () => {} })
  t.after(async () => { await rt2.stop() })
  rt2.start()
  await n2.ready
  await n2.peer.call('launchers.models', {})
  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
  const answers = () => calls().filter((call) => typeof call.id === 'string' && call.id.startsWith('read-permission-') && call.result)
  const row = () => n2.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)
  return { n2, sessionId: session.session_id, calls, answers, row }
}

test('config_option_update with thought_level and mode before resume response does not shadow persisted bypassPermissions (#16290)', async (t) => {
  const { n2, sessionId, calls, answers, row } = await restartedBypassFixture(t, {
    configUpdateOnResume: true, askPermissionOnResume: true,
  })
  // session.modes loads the session without pre-hydrating sessionModes via listSessions;
  // fake agy emits config_option_update and requests a permission before session/resume returns.
  await n2.peer.call('session.modes', { session_id: sessionId })
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always')])

  await n2.peer.call('session.send', { session_id: sessionId, text: 'ask-read-permissions' })
  await until('resumed session auto-approves all permissions after config_option_update', () => answers().length === 4)
  await until('resumed turn finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always'), selected('always'), selected('always'), selected('always')])
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(row()?.effort, 'medium')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

test('config_option_update with thought_level only (no mode) does not shadow persisted bypassPermissions (#16290)', async (t) => {
  const { n2, sessionId, calls, answers, row } = await restartedBypassFixture(t, {
    configUpdateOnResume: 'effortOnly', omitResumeModes: true, omitResumeConfig: true, askPermissionOnResume: true,
  })
  await n2.peer.call('session.modes', { session_id: sessionId })
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always')])

  await n2.peer.call('session.send', { session_id: sessionId, text: 'ask-read-permissions' })
  await until('resumed session auto-approves all permissions after effort-only config update', () => answers().length === 4)
  await until('resumed turn finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always'), selected('always'), selected('always'), selected('always')])
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(row()?.effort, 'medium')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

test('config_option_update without thought_level or mode does not shadow persisted bypassPermissions (#16290)', async (t) => {
  const { n2, sessionId, calls, answers, row } = await restartedBypassFixture(t, {
    configUpdateOnResume: 'modelOnly', omitResumeModes: true, omitResumeConfig: true, askPermissionOnResume: true,
  })
  await n2.peer.call('session.modes', { session_id: sessionId })
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always')])

  await n2.peer.call('session.send', { session_id: sessionId, text: 'ask-read-permissions' })
  await until('resumed session auto-approves all permissions after model-only config update', () => answers().length === 4)
  await until('resumed turn finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

test('switching model via session.modes after restart does not shadow persisted bypassPermissions (#16290)', async (t) => {
  const { n2, sessionId, calls, answers, row } = await restartedBypassFixture(t, {
    omitResumeModes: true, omitResumeConfig: true, omitSetModelConfigUpdate: true,
  })
  await n2.peer.call('session.modes', { session_id: sessionId, model: entries[2].modelId })

  await n2.peer.call('session.send', { session_id: sessionId, text: 'ask-read-permissions' })
  await until('turn after model switch auto-approves all permissions', () => answers().length === 3)
  await until('turn after model switch finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always'), selected('always'), selected('always')])
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(row()?.model, entries[2].modelId)
  assert.equal(row()?.effort, 'low')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

test('switching effort via session.modes after restart does not shadow persisted bypassPermissions (#16290)', async (t) => {
  const { n2, sessionId, calls, answers, row } = await restartedBypassFixture(t, {
    omitResumeModes: true, omitResumeConfig: true,
  })
  await n2.peer.call('session.modes', { session_id: sessionId, effort: 'xhigh' })

  await n2.peer.call('session.send', { session_id: sessionId, text: 'ask-read-permissions' })
  await until('turn after effort switch auto-approves all permissions', () => answers().length === 3)
  await until('turn after effort switch finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always'), selected('always'), selected('always')])
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(row()?.effort, 'xhigh')
  assert.equal(row()?.model, 'gemini-future-xhigh')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

test('loadSession configOptions without modes during session.modes model switch preserves persisted bypassPermissions (#16290)', async (t) => {
  const { n2, sessionId, calls, answers, row } = await restartedBypassFixture(t, { omitResumeModes: true })
  await n2.peer.call('session.modes', { session_id: sessionId, model: entries[0].modelId })

  await n2.peer.call('session.send', { session_id: sessionId, text: 'ask-read-permissions' })
  await until('turn after resume configOptions + model switch auto-approves all permissions', () => answers().length === 3)
  await until('turn finishes', () => row()?.status === 'done')
  assert.equal(n2.asked.length, 0)
  assert.deepEqual(answers().map((a) => a.result), [selected('always'), selected('always'), selected('always')])
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.equal(row()?.model, entries[0].modelId)
  assert.equal(row()?.effort, 'medium')
  assert.equal(calls().filter((call) => call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length, 2)
})

const NO_AUTO_MODES = ['default', 'acceptEdits', 'plan', 'bypassPermissions']

test('agy 1.5.18 omitting auto from availableModes and rejecting session/set_mode(auto) degrades cleanly to bypassPermissions (#17239)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({
    models: entries,
    availableModes: [{ id: 'default' }, { id: 'accept-edits' }, { id: 'plan' }],
    rejectAuto: true,
  })
  f.settings({ model: entries[1].name, agentMode: 'default' })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    assistant: true,
    permission_mode: 'auto',
    prompt: 'ask-read-permissions',
  })
  const row = () => f.n.last('runtime.sessions')?.sessions.find((entry) => entry.session_id === session.session_id)
  const answers = () => f.calls().filter((call) => typeof call.id === 'string' && call.id.startsWith('read-permission-') && call.result)
  await until('all three read permissions are answered', () => answers().length === 3)
  await until('the task turn ends', () => row()?.status === 'done')
  assert.equal(session.permission_mode, 'bypassPermissions')
  assert.deepEqual(session.capabilities?.permission_modes, NO_AUTO_MODES)
  assert.equal(row()?.permission_mode, 'bypassPermissions')
  assert.deepEqual(row()?.capabilities?.permission_modes, NO_AUTO_MODES)
  assert.deepEqual(f.n.last('runtime.launchers')?.launchers[0]?.permission_modes, NO_AUTO_MODES)
  assert.equal(f.n.asked.length, 0)
  // Skipping the doomed session/set_mode("auto") when availableModes omits it prevents spurious -32602 errors.
  assert.equal(f.calls().some((call) => call.method === 'session/set_mode' && call.params?.modeId === 'auto'), false)
  const page = await f.n.peer.call('session.items', { session_id: session.session_id })
  const notices = page.items.filter((item) => item.kind === 'notice').map((item) => item.text)
  assert.deepEqual(notices, [AUTO_REFUSAL_NOTICE])
})

test('JSON-RPC -32602 auto mode refusal without availableModes degrades cleanly on session.start and session.modes (#17239)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: entries, rejectAuto: true })
  f.settings({ model: entries[1].name, agentMode: 'default' })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    assistant: true,
    permission_mode: 'auto',
  })
  assert.equal(session.permission_mode, 'bypassPermissions')
  assert.deepEqual(session.capabilities?.permission_modes, NO_AUTO_MODES)
  await until('launcher advertises restricted permission_modes', () =>
    JSON.stringify(f.n.last('runtime.launchers')?.launchers[0]?.permission_modes) === JSON.stringify(NO_AUTO_MODES))
  const switched = await f.n.peer.call('session.modes', {
    session_id: session.session_id,
    permission_mode: 'auto',
    assistant: true,
  })
  assert.equal(switched?.permission_mode, 'bypassPermissions')
  const page = await f.n.peer.call('session.items', { session_id: session.session_id })
  const notices = page.items.filter((item) => item.kind === 'notice').map((item) => item.text)
  assert.deepEqual(notices, [AUTO_REFUSAL_NOTICE])
})

test('launchers.check observing availableModes without auto advertises restricted permission_modes (#17239)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({
    models: entries,
    availableModes: [{ id: 'default' }, { id: 'accept-edits' }, { id: 'plan' }],
  })
  const checked = await f.n.peer.call('launchers.check', { cwd: f.home, prompt: 'Reply with OK' })
  assert.equal(checked.ok, true)
  await until('launcher advertises restricted permission_modes after check', () =>
    JSON.stringify(f.n.last('runtime.launchers')?.launchers[0]?.permission_modes) === JSON.stringify(NO_AUTO_MODES))
})

test('older agy without session/set_mode (-32601) still rejects auto instead of swallowing modeUnsupported (#17239)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: entries, noSetMode: true })
  f.settings({ model: entries[1].name, agentMode: 'default' })
  await assert.rejects(
    f.n.peer.call('session.start', { cwd: f.home, permission_mode: 'auto' }),
    /too old to switch to the "auto" mode.*Please update agy/,
  )
})

const orchEntries = [
  { modelId: 'gemini-4-neon-medium', name: 'Gemini 4 Neon (Medium)' },
  { modelId: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' },
  { modelId: 'gemini-4-neon-xhigh', name: 'Gemini 4 Neon (XHigh)' },
  { modelId: 'gemini-4-carbon-high', name: 'Gemini 4 Carbon (High)' },
  { modelId: 'gemini-4-argon-xhigh', name: 'Gemini 4 Argon (XHigh)' },
  { modelId: 'gemini-4-hydrogen-medium', name: 'Gemini 4 Hydrogen (Medium)' },
  { modelId: 'gemini-4-hydrogen-high', name: 'Gemini 4 Hydrogen (High)' },
  { modelId: 'gemini-pro-orchestrator-neon', name: 'Orchestrator (Neon)' },
  { modelId: 'gemini-pro-orchestrator', name: 'Orchestrator (Carbon)' },
  { modelId: 'gemini-pro-orchestrator-argon', name: 'Orchestrator (Argon)' },
]

test('mapModels marks Orchestrator models with empty efforts and family default planner/executor (#18756)', () => {
  const mapped = mapModels(orchEntries)
  const neon = mapped.find((m) => m.id === 'gemini-pro-orchestrator-neon')
  const carbon = mapped.find((m) => m.id === 'gemini-pro-orchestrator')
  const argon = mapped.find((m) => m.id === 'gemini-pro-orchestrator-argon')
  assert.deepEqual(neon?.efforts, [])
  assert.equal(neon?.default_effort, undefined)
  assert.deepEqual(neon?.orchestrator, {
    default_planner: 'gemini-4-neon-high',
    default_executor: 'gemini-4-hydrogen-high',
  })
  assert.deepEqual(carbon?.orchestrator, {
    default_planner: 'gemini-4-carbon-high',
    default_executor: 'gemini-4-hydrogen-high',
  })
  assert.deepEqual(argon?.orchestrator, {
    default_planner: 'gemini-4-argon-xhigh',
    default_executor: 'gemini-4-hydrogen-high',
  })
})

test('session.start accepts Orchestrator model without orchestrator override and skips thought_level (#18756)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({ model: 'Gemini 4 Neon (High)', agentMode: 'default' })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-pro-orchestrator-neon',
    effort: 'high',
  })
  assert.equal(session.model, 'gemini-pro-orchestrator-neon')
  assert.equal(session.effort, undefined)
  assert.equal(
    f.calls().some((c) => c.method === 'session/set_config_option' && c.params?.configId === 'thought_level'),
    false,
  )
})

test('session.start succeeds when orchestrator matches settings.json by ID or display name (#18756)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({
    model: 'Gemini 4 Neon (High)',
    agentMode: 'default',
    orchestrator: {
      planner: 'Gemini 4 Neon (XHigh)',
      executor: 'Gemini 4 Hydrogen (Medium)',
    },
  })
  const first = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-pro-orchestrator-neon',
    orchestrator: { planner: 'gemini-4-neon-xhigh', executor: 'gemini-4-hydrogen-medium' },
  })
  assert.equal(first.session.model, 'gemini-pro-orchestrator-neon')

  const second = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-pro-orchestrator-neon',
    orchestrator: { planner: 'Gemini 4 Neon (XHigh)', executor: 'Gemini 4 Hydrogen (Medium)' },
  })
  assert.equal(second.session.model, 'gemini-pro-orchestrator-neon')
})

test('session.start fails closed on mismatched ACP orchestrator override and closes aborted session (#18756)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({
    model: 'Gemini 4 Neon (High)',
    agentMode: 'default',
    orchestrator: { planner: 'Gemini 4 Neon (High)', executor: 'Gemini 4 Hydrogen (High)' },
  })
  await assert.rejects(
    f.n.peer.call('session.start', {
      cwd: f.home,
      model: 'gemini-pro-orchestrator-neon',
      orchestrator: { planner: 'gemini-4-neon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported' && /ACP does not support per-session Orchestrator/.test(err.message),
  )
  assert.equal(f.calls().some((c) => c.method === 'session/close'), true)
  assert.equal(f.n.last('runtime.sessions')?.sessions?.length ?? 0, 0)
})

test('a resumed send reports an unsupported Orchestrator override before sending the prompt', async (t) => {
  const f = await fixture(t, { noStart: true, initialCatalog: { models: orchEntries } })
  f.settings({ model: 'Orchestrator (Neon)', orchestrator: { planner: 'Gemini 4 Neon (High)' } })
  const turn = { session_id: resumedSession, client_msg_id: 'follow-up', text: 'Continue', model: 'gemini-pro-orchestrator-neon' }
  await assert.rejects(
    f.n.peer.call('session.send', { ...turn, orchestrator: { planner: 'gemini-4-neon-xhigh' } }),
    (err) => err.code === 'orchestrator_override_unsupported' &&
      err.data?.delivered === 'none' && err.data.retryable === false,
  )
  const prompts = () => f.calls().filter((call) => call.method === 'session/prompt')
  assert.equal(prompts().length, 0)
  await f.n.peer.call('session.send', { ...turn, orchestrator: { planner: 'gemini-4-neon-high' } })
  await until('one corrected prompt sent', () => prompts().length === 1)
})

test('session.modes rolls back model and persisted .persona-model when ACP orchestrator override is unsupported (#18756)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({
    model: 'Gemini 4 Neon (High)',
    agentMode: 'default',
    orchestrator: { planner: 'Gemini 4 Neon (High)', executor: 'Gemini 4 Hydrogen (High)' },
  })
  const rawId = '11111111-2222-3333-4444-555555555555'
  mkdirSync(join(f.home, 'settings', 'brain', rawId), { recursive: true })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-4-neon-medium',
  })
  const modelFile = join(f.home, 'settings', 'brain', session.session_id.replace(/^agy-/, ''), '.persona-model')
  assert.equal(readFileSync(modelFile, 'utf8').trim(), 'gemini-4-neon-medium')

  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: session.session_id,
      model: 'gemini-pro-orchestrator-neon',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'rolled back model published in runtime.sessions',
    () => f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === session.session_id)?.model === 'gemini-4-neon-medium',
  )
  assert.equal(readFileSync(modelFile, 'utf8').trim(), 'gemini-4-neon-medium')
  const setModels = f.calls().filter((c) => c.method === 'session/set_model').map((c) => c.params?.modelId)
  assert.equal(setModels.at(-1), 'gemini-4-neon-medium')
})

test('recursive orchestrator planner or executor model fails closed with invalid_orchestrator_model (#18756)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({ model: 'Gemini 4 Neon (High)', agentMode: 'default' })
  await assert.rejects(
    f.n.peer.call('session.start', {
      cwd: f.home,
      model: 'gemini-pro-orchestrator-neon',
      orchestrator: { planner: 'gemini-pro-orchestrator-neon' },
    }),
    (err) => err?.code === 'invalid_orchestrator_model' && /cannot be an Orchestrator model/.test(err.message),
  )
  await assert.rejects(
    f.n.peer.call('session.start', {
      cwd: f.home,
      model: 'gemini-pro-orchestrator-neon',
      orchestrator: { executor: 'Orchestrator (Carbon)' },
    }),
    (err) => err?.code === 'invalid_orchestrator_model' && /cannot be an Orchestrator model/.test(err.message),
  )
})

test('session.modes rolls back permission_mode on ACP and disk when orchestrator override fails (#27068)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({
    model: 'Gemini 4 Neon (High)',
    agentMode: 'default',
    orchestrator: { planner: 'Gemini 4 Neon (High)', executor: 'Gemini 4 Hydrogen (High)' },
  })
  const rawId = '11111111-2222-3333-4444-555555555555'
  const brainDir = join(f.home, 'settings', 'brain', rawId)
  mkdirSync(brainDir, { recursive: true })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-4-neon-medium',
  })
  const modeFile = join(brainDir, '.persona-permission-mode')

  // Combined model + permission_mode + mismatched orchestrator: both model and mode must roll back on ACP and disk.
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: session.session_id,
      model: 'gemini-pro-orchestrator-neon',
      permission_mode: 'plan',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'rolled back model and mode published in runtime.sessions',
    () => {
      const row = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === session.session_id)
      return row?.model === 'gemini-4-neon-medium' && (row?.permission_mode ?? 'default') === 'default'
    },
  )
  const setModesAfterCombined = f.calls().filter((c) => c.method === 'session/set_mode').map((c) => c.params?.modeId)
  assert.equal(setModesAfterCombined.at(-1), 'default', 'ACP mode must be rolled back to default')
  assert.equal(readFileSync(modeFile, 'utf8').trim(), '', 'unpersisted prior mode must clear .persona-permission-mode on rollback')

  // Mode-only change + mismatched orchestrator (no model change): mode must still roll back on ACP and disk.
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: session.session_id,
      permission_mode: 'plan',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'mode-only rollback published in runtime.sessions',
    () => (f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === session.session_id)?.permission_mode ?? 'default') === 'default',
  )
  const setModesAfterModeOnly = f.calls().filter((c) => c.method === 'session/set_mode').map((c) => c.params?.modeId)
  assert.equal(setModesAfterModeOnly.at(-1), 'default', 'ACP mode must roll back even without a model change')
  assert.equal(readFileSync(modeFile, 'utf8').trim(), '', 'mode-only rollback must clear .persona-permission-mode')

  // Explicit persisted prior mode (acceptEdits) must be restored both on ACP and in .persona-permission-mode.
  await f.n.peer.call('session.modes', { session_id: session.session_id, permission_mode: 'acceptEdits' })
  assert.equal(readFileSync(modeFile, 'utf8').trim(), 'acceptEdits')
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: session.session_id,
      model: 'gemini-pro-orchestrator-neon',
      permission_mode: 'plan',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'explicit acceptEdits restored in runtime.sessions',
    () => {
      const row = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === session.session_id)
      return row?.model === 'gemini-4-neon-medium' && row?.permission_mode === 'acceptEdits'
    },
  )
  const setModesAfterExplicit = f.calls().filter((c) => c.method === 'session/set_mode').map((c) => c.params?.modeId)
  assert.equal(setModesAfterExplicit.at(-1), 'accept-edits', 'ACP mode must roll back to accept-edits')
  assert.equal(readFileSync(modeFile, 'utf8').trim(), 'acceptEdits', 'explicit prior mode must be restored in .persona-permission-mode')
})

test('session.modes re-applies prior non-default effort on ACP when orchestrator rollback restores an unsuffixed model (#27068)', async (t) => {
  const f = await fixture(t, { noStart: true })
  const unsuffixedEntries = [
    ...orchEntries,
    { modelId: 'gemini-4-unsuffixed', name: 'Gemini 4 Unsuffixed' },
  ]
  f.catalog({
    models: unsuffixedEntries,
    effortFallback: { low: 'gemini-4-unsuffixed', high: 'gemini-4-unsuffixed' },
  })
  f.settings({
    model: 'Gemini 4 Unsuffixed',
    agentMode: 'default',
    orchestrator: { planner: 'Gemini 4 Neon (High)', executor: 'Gemini 4 Hydrogen (High)' },
  })
  const rawId = '11111111-2222-3333-4444-555555555555'
  mkdirSync(join(f.home, 'settings', 'brain', rawId), { recursive: true })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-4-unsuffixed',
    effort: 'low',
  })
  const effortCallsBefore = f.calls().filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'thought_level').length
  assert.equal(effortCallsBefore, 1)

  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: session.session_id,
      model: 'gemini-pro-orchestrator-neon',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  const effortCallsAfter = f.calls().filter((c) => c.method === 'session/set_config_option' && c.params?.configId === 'thought_level')
  assert.equal(effortCallsAfter.length, 2, 'rollback must re-apply prior thought_level on ACP')
  assert.equal(effortCallsAfter.at(-1)?.params?.value, 'low')
  await until(
    'rolled back model and effort published',
    () => {
      const row = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === session.session_id)
      return row?.model === 'gemini-4-unsuffixed' && row?.effort === 'low'
    },
  )
})

test('session.modes keeps live ACP model persisted when orchestrator rollback set_model fails (#27068)', async (t) => {
  const f = await fixture(t, { noStart: true })
  f.catalog({ models: orchEntries })
  f.settings({
    model: 'Gemini 4 Neon (High)',
    agentMode: 'default',
    orchestrator: { planner: 'Gemini 4 Neon (High)', executor: 'Gemini 4 Hydrogen (High)' },
  })
  const rawId = '11111111-2222-3333-4444-555555555555'
  const brainDir = join(f.home, 'settings', 'brain', rawId)
  mkdirSync(brainDir, { recursive: true })
  const { session } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-4-neon-medium',
  })
  const modelFile = join(brainDir, '.persona-model')
  assert.equal(readFileSync(modelFile, 'utf8').trim(), 'gemini-4-neon-medium')

  // Drop the prior model from the fake ACP so rolling back session/set_model fails.
  f.catalog({ models: orchEntries.filter((entry) => entry.modelId !== 'gemini-4-neon-medium') })

  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: session.session_id,
      model: 'gemini-pro-orchestrator-neon',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  // Because ACP stayed on gemini-pro-orchestrator-neon, .persona-model must remain consistent with ACP.
  assert.equal(readFileSync(modelFile, 'utf8').trim(), 'gemini-pro-orchestrator-neon')
  await until(
    'live ACP model remains published when rollback fails',
    () => f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === session.session_id)?.model === 'gemini-pro-orchestrator-neon',
  )
})

test('session.modes clears stale effort on orchestrator rollback when prior model had no effort (#27538)', async (t) => {
  const f = await fixture(t, { noStart: true })
  const entries = [
    ...orchEntries,
    { modelId: 'gemini-4-unsuffixed', name: 'Gemini 4 Unsuffixed' },
    { modelId: 'gemini-4-plain', name: 'Gemini 4 Plain' },
  ]
  f.catalog({
    models: entries,
    effortFallback: { low: 'gemini-4-unsuffixed', high: 'gemini-4-unsuffixed' },
  })
  f.settings({
    model: 'Gemini Pro Orchestrator (Neon)',
    agentMode: 'default',
    orchestrator: { planner: 'Gemini 4 Neon (High)', executor: 'Gemini 4 Hydrogen (High)' },
  })

  // 1. Orchestrator prior model (no effort): switching to model+effort with rejected orchestrator must clear effort on rollback.
  const { session: orchSession } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-pro-orchestrator-neon',
  })
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: orchSession.session_id,
      model: 'gemini-4-unsuffixed',
      effort: 'low',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'orchestrator model restored without stale effort',
    () => {
      const row = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === orchSession.session_id)
      return row?.model === 'gemini-pro-orchestrator-neon'
    },
  )
  const orchRow = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === orchSession.session_id)
  assert.equal(orchRow?.effort, undefined, 'rollback to orchestrator model must clear stale effort')

  // 2. Plain prior model (no default_effort, no prior effort): switching to a suffixed model with rejected orchestrator must clear effort introduced by the failed call.
  const { session: plainSession } = await f.n.peer.call('session.start', {
    cwd: f.home,
    model: 'gemini-4-plain',
  })
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: plainSession.session_id,
      model: 'gemini-4-neon-high',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'plain model restored after orchestrator rollback',
    () => {
      const row = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === plainSession.session_id)
      return row?.model === 'gemini-4-plain'
    },
  )
  const plainRow = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === plainSession.session_id)
  assert.equal(plainRow?.effort, undefined, 'rollback to plain model with no prior effort must clear stale effort')

  // 3. Effort-only change on a model with no prior effort + rejected orchestrator must also clear stale effort.
  await assert.rejects(
    f.n.peer.call('session.modes', {
      session_id: plainSession.session_id,
      effort: 'low',
      orchestrator: { planner: 'gemini-4-argon-xhigh', executor: 'gemini-4-hydrogen-high' },
    }),
    (err) => err?.code === 'orchestrator_override_unsupported',
  )
  await until(
    'effort-only rollback clears stale effort on plain model',
    () => {
      const row = f.n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === plainSession.session_id)
      return row?.model === 'gemini-4-plain' && row?.effort === undefined
    },
  )
})

test('same-value current_mode_update during set_mode confirms the request instead of downgrading bypassPermissions', async (t) => {
  const f = await modePermissionFixture(t, {}, { permission_mode: 'acceptEdits' })
  const rawId = toAgyId(f.sessionId)
  const brain = join(f.home, 'settings', 'brain', rawId)
  const modeFile = join(brain, '.persona-permission-mode')
  const sessionFile = join(brain, '.persona-session.json')

  // The first explicit request is stored in mode_info; the brain directory now exists for mode-file writes.
  assert.equal(JSON.parse(readFileSync(sessionFile, 'utf8')).mode_info.requestedMode, 'acceptEdits')
  f.catalog({ models: entries, modeUpdateBeforeResponse: { mode: 'same', times: 1 } })
  await f.n.peer.call('session.modes', { session_id: f.sessionId, permission_mode: 'bypassPermissions' })
  await until('bypassPermissions row after the same-value echo', () => f.row()?.permission_mode === 'bypassPermissions')
  await until('observed bypassPermissions mode after the same-value echo', () => f.row()?.observed_mode === 'bypassPermissions')

  const info = JSON.parse(readFileSync(sessionFile, 'utf8')).mode_info
  assert.equal(info.mode, 'bypassPermissions')
  assert.equal(info.requestedMode, 'bypassPermissions')
  assert.equal(readFileSync(modeFile, 'utf8').trim(), 'bypassPermissions')

  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-mixed-permissions' })
  await until('all mixed permissions are auto-approved after the echo', () => f.answers().length === 3)
  await until('the mixed-permission turn ends', () => f.row()?.status === 'done')
  assert.equal(f.n.asked.length, 0, 'a confirmed bypassPermissions session must not raise permission cards')
})

test('different-value current_mode_update during set_mode keeps the native state and the requested bypass for the next pass', async (t) => {
  const f = await modePermissionFixture(t, {}, { permission_mode: 'acceptEdits' })
  const rawId = toAgyId(f.sessionId)
  const brain = join(f.home, 'settings', 'brain', rawId)
  const modeFile = join(brain, '.persona-permission-mode')
  const sessionFile = join(brain, '.persona-session.json')

  f.catalog({ models: entries, modeUpdateBeforeResponse: { mode: 'default', times: 1 } })
  await f.n.peer.call('session.modes', { session_id: f.sessionId, permission_mode: 'bypassPermissions' })
  const info = JSON.parse(readFileSync(sessionFile, 'utf8')).mode_info
  assert.equal(info.nativeMode, 'default', 'the differing native update must remain visible')
  assert.equal(info.mode, 'default', 'set_mode completion must not erase the native drift')
  assert.equal(info.requestedMode, 'bypassPermissions', 'the new explicit request must survive the drift')
  assert.equal(readFileSync(modeFile, 'utf8').trim(), 'bypassPermissions')
  await until('the observed native drift is visible on the runtime row', () => f.row()?.observed_mode === 'default')
  assert.equal(f.row()?.permission_mode, 'bypassPermissions', 'the requested mode stays separate from the observed mode')

  await f.n.peer.call('session.send', { session_id: f.sessionId, text: 'ask-mixed-permissions' })
  await until('the next options pass reapplies accept-edits before the prompt', () => {
    const calls = f.calls()
    const promptAt = calls.findIndex((call) => call.method === 'session/prompt')
    return promptAt >= 0 && calls.slice(0, promptAt).filter((call) =>
      call.method === 'session/set_mode' && call.params?.modeId === 'accept-edits').length >= 3
  })
  await until('all mixed permissions are auto-approved after the retry', () => f.answers().length === 3)
  await until('the retry turn ends', () => f.row()?.status === 'done')
  assert.equal(f.row()?.permission_mode, 'bypassPermissions')
  assert.equal(readFileSync(modeFile, 'utf8').trim(), 'bypassPermissions')
  assert.equal(f.n.asked.length, 0)
})
