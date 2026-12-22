import assert from 'node:assert/strict'
import { test } from 'node:test'
import { applyUpdate, transcript } from '../lib/items.js'

test('tool_call_update resolves tool_name when kind arrives without title', () => {
  const state = transcript()
  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId: 't1' }, false)
  assert.equal(state.items[0].tool_name, 'Tool')

  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 't1',
    kind: 'execute',
    rawInput: { command: 'pwd' },
  }, false)
  assert.equal(state.items[0].tool_name, 'Bash')

  applyUpdate(state, { sessionUpdate: 'tool_call', toolCallId: 't2', title: 'Run shell' }, false)
  assert.equal(state.items[1].tool_name, 'Run shell')
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 't2',
    kind: 'execute',
  }, false)
  assert.equal(state.items[1].tool_name, 'Bash')
})

test('tool_call_update does not clobber existing rawInput with tool output or locations', () => {
  const state = transcript()
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'cmd-1',
    kind: 'execute',
    rawInput: { command: 'echo "$ hello"' },
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'cmd-1',
    status: 'completed',
    content: [{ type: 'text', text: '$ hello' }],
    locations: [{ path: '/tmp/output.txt' }],
  }, false)

  assert.equal(state.items.length, 2)
  assert.deepEqual(state.items[0].tool_input, { command: 'echo "$ hello"' })
  assert.equal(state.items[1].kind, 'tool_result')
  assert.equal(state.items[1].text, '$ hello')

  // When rawInput arrives on an intermediate in_progress update, a subsequent completion update with
  // locations must keep that rawInput intact.
  applyUpdate(state, {
    sessionUpdate: 'tool_call',
    toolCallId: 'cmd-2',
    kind: 'execute',
    rawInput: {},
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'cmd-2',
    status: 'in_progress',
    rawInput: { command: 'ls -la' },
  }, false)
  applyUpdate(state, {
    sessionUpdate: 'tool_call_update',
    toolCallId: 'cmd-2',
    status: 'completed',
    locations: [{ path: '/tmp/work' }],
    rawOutput: 'ok',
  }, false)
  assert.deepEqual(state.items[2].tool_input, { command: 'ls -la' })
})
