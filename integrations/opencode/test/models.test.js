import { test } from 'node:test'
import assert from 'node:assert/strict'
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  buildLauncher,
  discoverCliModels,
  extractEfforts,
  normalizeModels,
  parseAcpEffortOptions,
  parseAcpModelOptions,
  parseApiModels,
  parseCliModels,
  qualifyModelId,
  readConfiguredModel,
  resolveModel,
  splitModelId,
  stripJsonc,
} from '../lib/models.js'

test('stripJsonc and readConfiguredModel handle comments, trailing commas, and URLs inside strings', () => {
  const dir = mkdtempSync(join(tmpdir(), 'oc-models-'))
  try {
    const raw = `{
      // line comment
      "model": "opencode-go/claude-sonnet-4-6",
      /* block comment */
      "provider": { "url": "https://example.test//keep", },
    }`
    const parsed = JSON.parse(stripJsonc(raw))
    assert.equal(parsed.model, 'opencode-go/claude-sonnet-4-6')
    assert.equal(parsed.provider.url, 'https://example.test//keep')

    writeFileSync(join(dir, 'opencode.jsonc'), raw)
    assert.equal(readConfiguredModel({ configDir: dir }), 'opencode-go/claude-sonnet-4-6')
    assert.equal(readConfiguredModel({ configDir: join(dir, 'missing') }), '')

    const withCommaBracesInStrings = `{
      "pattern": "\\",}",
      "items": "[a, b,]",
      "model": "opencode-go/claude-sonnet-4-6", // trailing comma before comment
    }`
    const parsedStrings = JSON.parse(stripJsonc(withCommaBracesInStrings))
    assert.equal(parsedStrings.pattern, '",}')
    assert.equal(parsedStrings.items, '[a, b,]')
    assert.equal(parsedStrings.model, 'opencode-go/claude-sonnet-4-6')
    writeFileSync(join(dir, 'opencode.jsonc'), withCommaBracesInStrings)
    assert.equal(readConfiguredModel({ configDir: dir }), 'opencode-go/claude-sonnet-4-6')
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('parseCliModels parses both `opencode models --verbose` JSON blocks and plain lines', () => {
  const verbose = [
    'opencode-go/claude-sonnet-4-6',
    '{',
    '  "id": "claude-sonnet-4-6",',
    '  "providerID": "opencode-go",',
    '  "name": "Claude Sonnet 4.6",',
    '  "status": "active",',
    '  "limit": { "context": 200000, "output": 64000 },',
    '  "variants": { "high": {}, "low": {}, "xhigh": {}, "weird": {} }',
    '}',
    'openrouter/anthropic/claude-3.7-sonnet',
    '',
    'openai/gpt-5',
  ].join('\n')

  const raw = parseCliModels(verbose)
  assert.equal(raw.length, 3)
  assert.equal(raw[0].providerID, 'opencode-go')
  assert.equal(raw[0].id, 'claude-sonnet-4-6')
  assert.equal(raw[0].limit.context, 200000)
  assert.deepEqual(extractEfforts(raw[0].variants), ['low', 'high', 'xhigh'])
  assert.deepEqual(extractEfforts([{ id: 'MAX' }, 'medium', 'unknown']), ['medium', 'max'])
  assert.equal(raw[1].providerID, 'openrouter')
  assert.equal(raw[1].id, 'anthropic/claude-3.7-sonnet')
  assert.equal(raw[2].providerID, 'openai')
  assert.equal(raw[2].id, 'gpt-5')
})

test('parseAcpModelOptions extracts model options and current default', () => {
  const parsed = parseAcpModelOptions([
    { id: 'mode', category: 'mode', currentValue: 'build', options: [{ value: 'build', name: 'Build' }] },
    {
      id: 'model',
      category: 'model',
      currentValue: 'opencode-go/gpt-5',
      options: [
        { value: 'opencode-go/gpt-5', name: 'opencode-go/GPT-5' },
        { value: 'anthropic/claude-sonnet-4-6', name: 'Claude Sonnet' },
      ],
    },
  ])
  assert.equal(parsed.currentModel, 'opencode-go/gpt-5')
  assert.deepEqual(parsed.models.map((m) => m.qualifiedId), ['opencode-go/gpt-5', 'anthropic/claude-sonnet-4-6'])
})

test('normalizeModels deduplicates, marks default first, puts deprecated last, builds windows, and caps at 200', () => {
  const raw = [
    { providerID: 'prov', id: 'old', name: 'Old', status: 'deprecated', limit: { context: 8000 } },
    { providerID: 'prov', id: 'disabled', name: 'Off', enabled: false },
    { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Claude Sonnet 4.6', limit: { context: 200000 }, variants: ['high', 'low'] },
    { providerID: 'opencode-go', id: 'claude-sonnet-4-6', name: 'Duplicate' },
    { providerID: 'openrouter', id: 'deepseek/deepseek-r1', name: 'DeepSeek R1', limit: { context: 128000 } },
  ]
  const res = normalizeModels(raw, 'opencode-go/claude-sonnet-4-6')
  assert.equal(res.defaultModel, 'opencode-go/claude-sonnet-4-6')
  assert.deepEqual(res.models.map((m) => m.id), [
    'opencode-go/claude-sonnet-4-6',
    'openrouter/deepseek/deepseek-r1',
    'prov/old',
  ])
  assert.equal(res.models[0].default, true)
  assert.deepEqual(res.models[0].efforts, ['low', 'high'])
  assert.equal(res.windows.get('opencode-go\0claude-sonnet-4-6'), 200000)
  assert.equal(res.windows.get('opencode-go/claude-sonnet-4-6'), 200000)
  assert.equal(res.windows.get('claude-sonnet-4-6'), 200000)

  const big = Array.from({ length: 250 }, (_, i) => ({ providerID: 'p', id: `m${i}` }))
  assert.equal(normalizeModels(big).models.length, 200)
})

test('resolveModel handles provider/model, nested slashes, provider:model, bare matches, and rejects unknown bare IDs', () => {
  const catalog = [
    { id: 'opencode-go/claude-sonnet-4-6', name: 'opencode-go/Claude Sonnet 4.6', default: true },
    { id: 'openrouter/anthropic/claude-3.7-sonnet', name: 'openrouter/Claude 3.7' },
    { id: 'openai/gpt-5', name: 'openai/GPT-5' },
  ]
  assert.equal(resolveModel('', catalog), null)
  assert.deepEqual(resolveModel('opencode-go/claude-sonnet-4-6', catalog), {
    id: 'opencode-go/claude-sonnet-4-6',
    providerID: 'opencode-go',
    modelID: 'claude-sonnet-4-6',
  })
  assert.deepEqual(resolveModel('opencode-go:claude-sonnet-4-6', catalog), {
    id: 'opencode-go/claude-sonnet-4-6',
    providerID: 'opencode-go',
    modelID: 'claude-sonnet-4-6',
  })
  assert.deepEqual(resolveModel('openrouter/anthropic/claude-3.7-sonnet', catalog), {
    id: 'openrouter/anthropic/claude-3.7-sonnet',
    providerID: 'openrouter',
    modelID: 'anthropic/claude-3.7-sonnet',
  })
  assert.deepEqual(resolveModel('openrouter:anthropic/claude-3.7-sonnet', catalog), {
    id: 'openrouter/anthropic/claude-3.7-sonnet',
    providerID: 'openrouter',
    modelID: 'anthropic/claude-3.7-sonnet',
  })
  assert.deepEqual(resolveModel('gpt-5', catalog), {
    id: 'openai/gpt-5',
    providerID: 'openai',
    modelID: 'gpt-5',
  })
  // Explicit provider/model not in catalog is passed through.
  assert.deepEqual(resolveModel('opencode-go/new-model', catalog), {
    id: 'opencode-go/new-model',
    providerID: 'opencode-go',
    modelID: 'new-model',
  })
  assert.throws(() => resolveModel('nonexistent-bare-model', catalog), (err) => err.code === 'bad_request')
  assert.equal(qualifyModelId('p', 'p/m'), 'p/m')
  assert.deepEqual(splitModelId('p:m'), { providerID: 'p', modelID: 'm' })
})

test('buildLauncher populates name, display_name, agent, model, and models', () => {
  const models = [{ id: 'opencode-go/gpt-5', name: 'opencode-go/GPT-5', default: true }]
  assert.deepEqual(buildLauncher({ name: 'opencode', displayName: 'OpenCode', models }), {
    name: 'opencode',
    display_name: 'OpenCode',
    agent: 'opencode',
    model: 'opencode-go/gpt-5',
    models,
  })
})

test('resolveModel matches bare IDs containing colons or slashes and rejects ambiguous bare IDs across providers', () => {
  const catalog = [
    { id: 'ollama/llama3:8b', name: 'ollama/Llama 3 8B' },
    { id: 'openrouter/anthropic/claude-x', name: 'openrouter/Claude X' },
    { id: 'openai/gpt-5', name: 'openai/GPT-5', default: true },
    { id: 'openrouter/gpt-5', name: 'openrouter/GPT-5' },
  ]
  assert.deepEqual(resolveModel('llama3:8b', catalog), {
    id: 'ollama/llama3:8b',
    providerID: 'ollama',
    modelID: 'llama3:8b',
  })
  assert.deepEqual(resolveModel('anthropic/claude-x', catalog), {
    id: 'openrouter/anthropic/claude-x',
    providerID: 'openrouter',
    modelID: 'anthropic/claude-x',
  })
  assert.throws(
    () => resolveModel('gpt-5', catalog),
    (err) => err.code === 'bad_request' && err.message.includes('openai/gpt-5') && err.message.includes('openrouter/gpt-5'),
  )
  // Unknown colon-bearing string with non-provider prefix is rejected rather than turned into a bogus provider.
  assert.throws(
    () => resolveModel('unknown-tag:8b', catalog),
    (err) => err.code === 'bad_request',
  )
})

test('parseAcpEffortOptions extracts variant/reasoning_effort/thought_level options and normalizeModels separates explicitDefault', () => {
  const parsed = parseAcpEffortOptions([
    { id: 'mode', category: 'mode', currentValue: 'build', options: [] },
    {
      id: 'variant',
      category: 'reasoning',
      currentValue: 'high',
      options: [{ value: 'low' }, { value: 'high' }, { value: 'custom' }],
    },
  ])
  assert.deepEqual(parsed, { configId: 'variant', currentEffort: 'high', efforts: ['low', 'high'] })

  const noDefault = normalizeModels([{ providerID: 'p', id: 'm1' }, { providerID: 'p', id: 'm2' }])
  assert.equal(noDefault.explicitDefault, '')
  assert.equal(noDefault.defaultModel, 'p/m1')
})

test('normalizeModels marks at most one default model, ignores non-finite context limits, and preserves primary bare context windows', () => {
  const res = normalizeModels([
    { providerID: 'legacy', id: 'gpt-5', status: 'deprecated', limit: { context: 8000 } },
    { providerID: 'openai', id: 'gpt-5', status: 'active', limit: { context: 400000 } },
    { providerID: 'openrouter', id: 'gpt-5', status: 'active', limit: { context: 128000 } },
    { providerID: 'tail', id: 'gpt-5-mini', status: 'active', limit: { context: 200000 } },
    { providerID: 'old-tail', id: 'gpt-5-mini', status: 'deprecated', limit: { context: 4096 } },
    { providerID: 'broken', id: 'inf', limit: { context: Number.POSITIVE_INFINITY } },
  ], 'gpt-5')

  assert.deepEqual(res.models.filter((m) => m.default).map((m) => m.id), ['openai/gpt-5'])
  assert.equal(res.defaultModel, 'openai/gpt-5')
  assert.equal(res.explicitDefault, 'openai/gpt-5')
  assert.equal(res.windows.get('gpt-5'), 400000)
  assert.equal(res.windows.get('gpt-5-mini'), 200000)
  assert.equal(res.windows.has('broken/inf'), false)
  assert.equal(res.windows.has('inf'), false)
})

test('buildLauncher treats null models as an empty catalog', () => {
  const launcher = buildLauncher({ models: null, defaultModel: 'openai/gpt-5' })
  assert.deepEqual(launcher.models, [])
  assert.equal(launcher.model, 'openai/gpt-5')
})

test('parseApiModels parses { data: [...] } and top-level arrays, supports modelID/id/providerID, and drops settings/apiKey', () => {
  const envelope = JSON.stringify({
    location: { path: '/tmp/workspace', secretHint: 'should-not-leak' },
    data: [
      {
        id: 'acme-plan/synth-pro',
        providerID: 'acme-plan',
        modelID: 'synth-pro',
        name: 'Synth Pro',
        status: 'active',
        enabled: true,
        limit: { context: 1_000_000, output: 65_536, extra: 'drop-me' },
        variants: [
          { id: 'low', settings: { budget: 1024, apiKey: 'dummy-variant-secret-1' } },
          { id: 'medium', settings: { budget: 4096 } },
          { id: 'high' },
          { id: 'xhigh', settings: { apiKey: 'dummy-variant-secret-2' } },
        ],
        settings: { apiKey: 'dummy-model-secret-value', headers: { Authorization: 'Bearer dummy' } },
      },
      {
        providerID: 'acme-plan',
        modelID: 'synth-lite',
        variants: { low: { apiKey: 'dummy-obj-secret' }, high: {} },
        settings: { apiKey: 'dummy-secret-lite' },
      },
      {
        id: 'router-x/vendor-a/nova-1',
        name: 'Nova 1',
        variants: ['medium', 'max'],
      },
    ],
  })

  const parsedEnvelope = parseApiModels(envelope)
  assert.equal(parsedEnvelope.length, 3)
  assert.deepEqual(parsedEnvelope[0], {
    providerID: 'acme-plan',
    id: 'synth-pro',
    name: 'Synth Pro',
    status: 'active',
    enabled: true,
    limit: { context: 1_000_000, output: 65_536 },
    variants: [{ id: 'low' }, { id: 'medium' }, { id: 'high' }, { id: 'xhigh' }],
  })
  assert.deepEqual(parsedEnvelope[1], {
    providerID: 'acme-plan',
    id: 'synth-lite',
    name: 'synth-lite',
    variants: { low: {}, high: {} },
  })
  assert.deepEqual(parsedEnvelope[2], {
    providerID: 'router-x',
    id: 'vendor-a/nova-1',
    name: 'Nova 1',
    variants: ['medium', 'max'],
  })

  const serialized = JSON.stringify(parsedEnvelope)
  assert.equal(serialized.includes('settings'), false)
  assert.equal(serialized.includes('apiKey'), false)
  assert.equal(serialized.includes('dummy-'), false)
  assert.equal(serialized.includes('should-not-leak'), false)

  const normalized = normalizeModels(parsedEnvelope)
  assert.deepEqual(normalized.models.map((m) => ({ id: m.id, efforts: m.efforts })), [
    { id: 'acme-plan/synth-pro', efforts: ['low', 'medium', 'high', 'xhigh'] },
    { id: 'acme-plan/synth-lite', efforts: ['low', 'high'] },
    { id: 'router-x/vendor-a/nova-1', efforts: ['medium', 'max'] },
  ])
  assert.equal(normalized.windows.get('acme-plan/synth-pro'), 1_000_000)

  const arrayPayload = JSON.stringify([
    {
      id: 'cloud-a/reasoner-2',
      modelID: 'reasoner-2',
      name: 'Reasoner 2',
      limit: { context: 256_000 },
      variants: [{ id: 'low' }, { id: 'high' }],
      settings: { apiKey: 'dummy-array-secret' },
    },
  ])
  const parsedArray = parseApiModels(arrayPayload)
  assert.equal(parsedArray.length, 1)
  assert.equal(parsedArray[0].providerID, 'cloud-a')
  assert.equal(parsedArray[0].id, 'reasoner-2')
  assert.equal(JSON.stringify(parsedArray).includes('dummy-array-secret'), false)
  assert.deepEqual(parseApiModels('not json'), [])
})

test('parseAcpEffortOptions matches OpenCode 2.x id="effort" and category="thought_level" with default currentValue', () => {
  const parsed = parseAcpEffortOptions([
    { id: 'mode', category: 'mode', currentValue: 'build', options: [] },
    {
      id: 'effort',
      category: 'thought_level',
      type: 'select',
      currentValue: 'default',
      options: [
        { value: 'low' },
        { value: 'medium' },
        { value: 'high' },
        { value: 'xhigh' },
        { value: 'default' },
      ],
    },
  ])
  assert.deepEqual(parsed, {
    configId: 'effort',
    currentEffort: '',
    efforts: ['low', 'medium', 'high', 'xhigh'],
  })

  // Matches by id='effort' alone or category='thought_level' alone while preserving 1.x compatibility.
  assert.deepEqual(
    parseAcpEffortOptions([{ id: 'effort', category: 'other', currentValue: 'medium', options: [{ value: 'low' }, { value: 'medium' }] }]),
    { configId: 'effort', currentEffort: 'medium', efforts: ['low', 'medium'] },
  )
  assert.deepEqual(
    parseAcpEffortOptions([{ id: 'custom_level', category: 'thought_level', currentValue: 'xhigh', options: [{ value: 'high' }, { value: 'xhigh' }] }]),
    { configId: 'custom_level', currentEffort: 'xhigh', efforts: ['high', 'xhigh'] },
  )
})

test('discoverCliModels follows --verbose -> api model.list -> plain models fallback chain', { skip: process.platform === 'win32' }, async () => {
  const dir = mkdtempSync(join(tmpdir(), 'oc-discover-'))
  const logFile = join(dir, 'calls.log')
  const script = join(dir, 'fake-opencode.mjs')
  const wrapper = join(dir, 'fake-opencode')

  writeFileSync(script, `
import { appendFileSync } from 'node:fs'
const args = process.argv.slice(2)
appendFileSync(process.env.CALL_LOG, args.join(' ') + '\\n')
const mode = process.env.TEST_MODE
if (args[0] === 'models' && args[1] === '--verbose') {
  if (mode === 'verbose_ok') {
    process.stdout.write([
      'acme/v1-model',
      JSON.stringify({ id: 'v1-model', providerID: 'acme', name: 'V1 Model', limit: { context: 128000 }, variants: { low: {}, high: {} } }),
    ].join('\\n') + '\\n')
    process.exit(0)
  }
  if (mode === 'verbose_plain_then_api_ok' || mode === 'verbose_plain_then_api_fail') {
    process.stdout.write('acme/plain-only\\n')
    process.exit(0)
  }
  process.stderr.write('Unrecognized flag: --verbose in command opencode models\\n')
  process.exit(1)
}
if (args[0] === 'api' && args[1] === 'model.list') {
  if (mode === 'v2_api_ok' || mode === 'verbose_plain_then_api_ok') {
    process.stdout.write(JSON.stringify({
      location: { dir: '/tmp/work' },
      data: [{
        id: 'acme-plan/synth-pro',
        providerID: 'acme-plan',
        modelID: 'synth-pro',
        name: 'Synth Pro',
        limit: { context: 500000, output: 32000 },
        variants: [{ id: 'low', settings: { apiKey: 'dummy-nested-secret' } }, { id: 'medium' }, { id: 'high' }, { id: 'xhigh' }],
        settings: { apiKey: 'dummy-top-secret' },
      }],
    }))
    process.exit(0)
  }
  process.stderr.write('daemon unavailable\\n')
  process.exit(1)
}
if (args[0] === 'models' && args.length === 1) {
  process.stdout.write('acme-plan/fallback-plain\\n')
  process.exit(0)
}
process.exit(2)
`)
  writeFileSync(wrapper, `#!/bin/sh\nexec "${process.execPath}" "${script}" "$@"\n`)
  chmodSync(wrapper, 0o755)

  const readCalls = () => readFileSync(logFile, 'utf8').trim().split('\n').filter(Boolean)
  const resetLog = () => writeFileSync(logFile, '')

  try {
    // 1. 1.x `--verbose` with structured metadata succeeds in one call.
    resetLog()
    const v1 = await discoverCliModels({ bin: wrapper, env: { ...process.env, CALL_LOG: logFile, TEST_MODE: 'verbose_ok' } })
    assert.deepEqual(readCalls(), ['models --verbose'])
    assert.equal(v1.length, 1)
    assert.deepEqual(extractEfforts(v1[0].variants), ['low', 'high'])

    // 2. 2.x `--verbose` unrecognized flag -> falls back to `api model.list` and drops secrets.
    resetLog()
    const v2 = await discoverCliModels({ bin: wrapper, env: { ...process.env, CALL_LOG: logFile, TEST_MODE: 'v2_api_ok' } })
    assert.deepEqual(readCalls(), ['models --verbose', 'api model.list'])
    assert.equal(v2.length, 1)
    assert.equal(v2[0].providerID, 'acme-plan')
    assert.equal(v2[0].id, 'synth-pro')
    assert.equal(v2[0].limit.context, 500000)
    assert.deepEqual(extractEfforts(v2[0].variants), ['low', 'medium', 'high', 'xhigh'])
    assert.equal(JSON.stringify(v2).includes('apiKey'), false)
    assert.equal(JSON.stringify(v2).includes('settings'), false)

    // 3. `--verbose` returns plain IDs without metadata -> upgrades via `api model.list`.
    resetLog()
    const upgraded = await discoverCliModels({ bin: wrapper, env: { ...process.env, CALL_LOG: logFile, TEST_MODE: 'verbose_plain_then_api_ok' } })
    assert.deepEqual(readCalls(), ['models --verbose', 'api model.list'])
    assert.equal(upgraded[0].id, 'synth-pro')

    // 4. `--verbose` returns plain IDs and `api model.list` fails -> preserves plain models.
    resetLog()
    const keptPlain = await discoverCliModels({ bin: wrapper, env: { ...process.env, CALL_LOG: logFile, TEST_MODE: 'verbose_plain_then_api_fail' } })
    assert.deepEqual(readCalls(), ['models --verbose', 'api model.list'])
    assert.deepEqual(keptPlain, [{ providerID: 'acme', id: 'plain-only', name: 'plain-only' }])

    // 5. Both `--verbose` and `api model.list` fail -> gracefully degrades to plain `models`.
    resetLog()
    const plain = await discoverCliModels({ bin: wrapper, env: { ...process.env, CALL_LOG: logFile, TEST_MODE: 'both_fail' } })
    assert.deepEqual(readCalls(), ['models --verbose', 'api model.list', 'models'])
    assert.deepEqual(plain, [{ providerID: 'acme-plan', id: 'fallback-plain', name: 'fallback-plain' }])
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('normalizeModels splits colon- and slash-qualified IDs without duplicating providers and populates windows and default matching', () => {
  const res = normalizeModels([
    { id: 'openai:gpt-5', name: 'GPT-5', limit: { context: 400000 } },
    { id: 'anthropic/claude-sonnet-4-6', name: 'Claude Sonnet 4.6', limit: { context: 200000 } },
    { providerID: 'google', id: 'google:gemini-2.5-pro', name: 'Gemini 2.5 Pro', limit: { context: 1000000 } },
    { providerID: 'ollama', id: 'llama3:8b', name: 'Llama 3 8B', limit: { context: 8192 } },
  ], 'claude-sonnet-4-6')

  assert.deepEqual(res.models.map((m) => m.id), [
    'anthropic/claude-sonnet-4-6',
    'openai/gpt-5',
    'google/gemini-2.5-pro',
    'ollama/llama3:8b',
  ])
  assert.equal(res.models[0].default, true)
  assert.equal(res.defaultModel, 'anthropic/claude-sonnet-4-6')
  assert.equal(res.explicitDefault, 'anthropic/claude-sonnet-4-6')

  assert.equal(res.windows.get('openai\0gpt-5'), 400000)
  assert.equal(res.windows.get('openai/gpt-5'), 400000)
  assert.equal(res.windows.get('gpt-5'), 400000)
  assert.equal(res.windows.get('anthropic\0claude-sonnet-4-6'), 200000)
  assert.equal(res.windows.get('claude-sonnet-4-6'), 200000)
  assert.equal(res.windows.get('google\0gemini-2.5-pro'), 1000000)
  assert.equal(res.windows.get('ollama\0llama3:8b'), 8192)
})

test('normalizeModels prefers qualified item id over splitting bare colon/slash modelID', () => {
  const res = normalizeModels([
    { id: 'ollama/llama3:8b', modelID: 'llama3:8b', name: 'Llama 3 8B', limit: { context: 8192 } },
    { id: 'openrouter/anthropic/claude-x', modelID: 'anthropic/claude-x', name: 'Claude X', limit: { context: 200000 } },
    { id: 'ollama:qwen2.5:14b', modelID: 'qwen2.5:14b', name: 'Qwen 2.5 14B', limit: { context: 32768 } },
    { id: 'llama3.2:3b', modelID: 'ollama/llama3.2:3b', name: 'Llama 3.2 3B', limit: { context: 8192 } },
  ], 'ollama/llama3:8b')

  assert.deepEqual(res.models.map((m) => m.id), [
    'ollama/llama3:8b',
    'openrouter/anthropic/claude-x',
    'ollama/qwen2.5:14b',
    'ollama/llama3.2:3b',
  ])
  assert.equal(res.models[0].default, true)
  assert.equal(res.defaultModel, 'ollama/llama3:8b')
  assert.equal(res.windows.get('ollama\0llama3:8b'), 8192)
  assert.equal(res.windows.get('llama3:8b'), 8192)
  assert.equal(res.windows.get('openrouter\0anthropic/claude-x'), 200000)
  assert.equal(res.windows.get('anthropic/claude-x'), 200000)
  assert.equal(res.windows.get('ollama\0qwen2.5:14b'), 32768)
  assert.equal(res.windows.get('ollama\0llama3.2:3b'), 8192)
})



