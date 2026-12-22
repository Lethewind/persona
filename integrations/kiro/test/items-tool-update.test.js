import assert from 'node:assert/strict'
import { test } from 'node:test'
import { applyUpdate, transcript } from '../lib/items.js'

test('tool_call_update preserves rawInput when later updates carry locations or $-prefixed output', () => {
  const state = transcript()

  // Edit tool with rawInput followed by completion carrying locations without rawInput.
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'edit-1',
    kind: 'edit',
    title: 'Edit file',
    rawInput: { file_path: '/repo/app.js', old_str: 'foo', new_str: 'bar' },
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'edit-1',
    status: 'completed',
    locations: [{ path: '/repo/app.js' }],
    content: [{ type: 'text', text: 'Applied edit' }],
  }, false)

  const editUse = state.items.find((i) => i.kind === 'tool_use' && i.tool_use_id === 'edit-1')
  assert.deepEqual(editUse.tool_input, { file_path: '/repo/app.js', old_str: 'foo', new_str: 'bar' })

  // Execute tool with rawInput followed by completion whose stdout begins with "$ ".
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'exec-1',
    kind: 'execute',
    title: 'Run shell',
    rawInput: { command: 'printf "$ output\\n"' },
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'exec-1',
    status: 'completed',
    content: [{ type: 'content', content: { type: 'text', text: '$ output' } }],
  }, false)

  const execUse = state.items.find((i) => i.kind === 'tool_use' && i.tool_use_id === 'exec-1')
  const execResult = state.items.find((i) => i.kind === 'tool_result' && i.tool_use_id === 'exec-1')
  assert.deepEqual(execUse.tool_input, { command: 'printf "$ output\\n"' })
  assert.equal(execResult.text, '$ output')
})

test('tool_call_update does not parse terminal output as command input when input was initially empty', () => {
  const state = transcript()

  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'exec-empty',
    kind: 'execute',
    rawInput: {},
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'exec-empty',
    status: 'completed',
    content: [{ type: 'text', text: '$ not-the-command' }],
  }, false)

  const use = state.items.find((i) => i.kind === 'tool_use' && i.tool_use_id === 'exec-empty')
  assert.deepEqual(use.tool_input, {})
})

test('tool_call_update resolves canonical tool_name when kind arrives without title', () => {
  const state = transcript()

  // Initial tool_call with neither kind nor title -> defaults to 'Tool'.
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'late-kind-1',
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'late-kind-1',
    kind: 'execute',
    rawInput: { command: 'ls' },
  }, false)

  // Initial tool_call with raw title but missing kind -> should upgrade to 'Edit' when kind arrives.
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'late-kind-2',
    title: 'Modifying file',
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'late-kind-2',
    kind: 'edit',
    locations: [{ path: '/repo/index.js' }],
  }, false)

  const use1 = state.items.find((i) => i.kind === 'tool_use' && i.tool_use_id === 'late-kind-1')
  const use2 = state.items.find((i) => i.kind === 'tool_use' && i.tool_use_id === 'late-kind-2')
  assert.equal(use1.tool_name, 'Bash')
  assert.deepEqual(use1.tool_input, { command: 'ls' })
  assert.equal(use2.tool_name, 'Edit')
  assert.deepEqual(use2.tool_input, { file_path: '/repo/index.js' })
})
