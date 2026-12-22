import assert from 'node:assert/strict'
import { test } from 'node:test'
import { blankItems, modelOptions, parseTranscript, updateItems } from '../lib/map.js'

test('parseTranscript skips null and non-object JSONL records instead of throwing', () => {
  const data = [
    'null',
    '42',
    '"ignored"',
    '[]',
    JSON.stringify({
      method: 'session/update',
      params: { update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'hello' } } },
    }),
    JSON.stringify({
      method: 'session/update',
      params: { update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'world' } } },
    }),
  ].join('\n')

  const state = parseTranscript(data, '2026-12-01T00:00:00.000Z')
  assert.deepEqual(
    state.items.map((i) => [i.role, i.kind, i.text]),
    [
      ['user', 'text', 'hello'],
      ['assistant', 'text', 'world'],
    ],
  )
})

test('modelOptions tolerates malformed catalogs and supports string or null reasoningEfforts', () => {
  assert.deepEqual(modelOptions(null, 'm1'), [])
  assert.deepEqual(modelOptions('not-an-array', 'm1'), [])

  const result = modelOptions([
    null,
    {},
    { modelId: 'm1', name: 'Model 1', _meta: { reasoningEfforts: ['high', null, { value: 'low' }, { id: 'max' }, 'unknown'], reasoningEffort: 'high' } },
    { modelId: 'm2', _meta: { reasoningEfforts: 'invalid' } },
  ], 'm1')

  assert.deepEqual(result, [
    { id: 'm1', name: 'Model 1', default: true, efforts: ['low', 'high', 'max'], default_effort: 'high' },
    { id: 'm2', name: 'm2', default: false, efforts: [], default_effort: undefined },
  ])
})

test('tool_call_update preserves prior _meta, replaces non-object rawInput, and increments rev on updates', () => {
  const state = blankItems()
  updateItems(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'tc-1',
    rawInput: ['not-an-object'],
    _meta: { 'x.ai/tool': { read_only: true } },
  })
  assert.equal(state.items.length, 1)
  assert.equal(state.items[0].tool_name, 'Tool')
  assert.deepEqual(state.items[0].tool_input, {})
  const revAfterCall = state.rev

  updateItems(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-1',
    status: 'in_progress',
    title: 'read_file',
    rawInput: { file_path: '/tmp/example.txt' },
    _meta: undefined,
  })

  assert.equal(state.items[0].tool_name, 'Read')
  assert.deepEqual(state.items[0].tool_input, { file_path: '/tmp/example.txt' })
  assert.ok(state.rev > revAfterCall, 'state.rev must advance when tool_call_update mutates tool_name or tool_input')
  assert.equal(state.tools.get('tc-1')._meta?.['x.ai/tool']?.read_only, true, 'tool_call_update must preserve prior _meta')
})

test('tool_call_update preserves prior rawInput, title, kind, and nested x.ai/tool metadata', () => {
  const state = blankItems()
  updateItems(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'tc-shell',
    title: 'Run shell',
    kind: 'execute',
    rawInput: { command: 'rm -rf /tmp/demo' },
    _meta: { 'x.ai/tool': { name: 'run_terminal_command', read_only: false } },
  })

  // Intermediate progress update with empty/null rawInput, omitted title/kind, and partial x.ai/tool metadata.
  updateItems(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-shell',
    status: 'in_progress',
    title: '',
    kind: undefined,
    rawInput: {},
    _meta: { 'x.ai/tool': { stage: 'running' } },
  })

  const afterEmpty = state.tools.get('tc-shell')
  assert.deepEqual(afterEmpty.rawInput, { command: 'rm -rf /tmp/demo' })
  assert.equal(afterEmpty.title, 'Run shell')
  assert.equal(afterEmpty.kind, 'execute')
  assert.deepEqual(afterEmpty._meta?.['x.ai/tool'], {
    name: 'run_terminal_command',
    read_only: false,
    stage: 'running',
  })

  // Follow-up update with explicit null rawInput and null x.ai/tool must also not wipe prior values.
  updateItems(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'tc-shell',
    status: 'in_progress',
    rawInput: null,
    _meta: { 'x.ai/tool': null },
  })

  const afterNull = state.tools.get('tc-shell')
  assert.deepEqual(afterNull.rawInput, { command: 'rm -rf /tmp/demo' })
  assert.equal(afterNull._meta?.['x.ai/tool']?.name, 'run_terminal_command')
  assert.equal(afterNull._meta?.['x.ai/tool']?.read_only, false)
})
