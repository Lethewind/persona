import assert from 'node:assert/strict'
import { test } from 'node:test'
import { hasCommandField, shellCommand, stripAssistantContext } from '../lib/assistant.js'
import { addItem, reconcileReplay, transcript } from '../lib/items.js'

test('replayed assistant prompts lose the context and view-error blocks, quoted context stays', () => {
  const sent = '<persona-context>\nSnapshot\n</persona-context>\n<persona-view-errors>\nThe view v1 failed its check.\n</persona-view-errors>\nhello'
  assert.equal(stripAssistantContext(sent), 'hello')
  assert.equal(stripAssistantContext('<persona-view-errors>\nBad\n</persona-view-errors>\n'), '')
  const quoted = '<persona-context source="phone">kept</persona-context> hi'
  assert.equal(stripAssistantContext(quoted), quoted)
  assert.equal(stripAssistantContext(undefined), undefined)
})

test('a shell payload with two different command fields is not inspectable', () => {
  assert.equal(shellCommand({ command: 'echo ok' }), 'echo ok')
  assert.equal(shellCommand({ cmd: 'ls' }), 'ls')
  assert.equal(shellCommand({ command: 'ls', cmd: 'ls' }), 'ls')
  assert.equal(shellCommand({ command: 'echo ok', cmd: 'mail-gate send' }), undefined)
  assert.equal(shellCommand({ command: '  ', cmd: 'ls' }), 'ls')
  assert.equal(shellCommand({}), undefined)
})

test('non-string command/cmd fields mark hasCommandField and fail closed in shellCommand', () => {
  assert.equal(hasCommandField({ command: ['mail-gate', 'send'] }), true)
  assert.equal(shellCommand({ command: ['mail-gate', 'send'] }), undefined)
  assert.equal(hasCommandField({ cmd: { executable: 'mail-gate', args: ['send'] } }), true)
  assert.equal(shellCommand({ cmd: { executable: 'mail-gate', args: ['send'] } }), undefined)
  assert.equal(hasCommandField({ command: 'echo ok', cmd: ['mail-gate', 'send'] }), true)
  assert.equal(shellCommand({ command: 'echo ok', cmd: ['mail-gate', 'send'] }), undefined)
  assert.equal(hasCommandField({ command: null, cmd: undefined }), false)
  assert.equal(hasCommandField({ command: '   ' }), false)
  assert.equal(shellCommand({ command: undefined, cmd: 'ls' }), 'ls')
})

function items(list) {
  const state = transcript()
  for (const item of list) addItem(state, item)
  return state
}

test('an image-only turn\'s client ID is not carried into a later text turn', () => {
  const previous = items([
    { role: 'user', kind: 'image', image: { mime: 'image/png', data: 'AAAA' }, client_msg_id: 'img-only' },
    { role: 'assistant', kind: 'text', text: 'saw it' },
    { role: 'user', kind: 'text', text: 'next' },
    { role: 'assistant', kind: 'text', text: 'ok' },
  ])
  const next = items([
    { role: 'user', kind: 'image', image: { mime: 'image/png', data: 'AAAA' } },
    { role: 'assistant', kind: 'text', text: 'saw it' },
    { role: 'user', kind: 'text', text: 'next' },
    { role: 'assistant', kind: 'text', text: 'ok' },
  ])
  const merged = reconcileReplay(previous, next)
  assert.equal(merged.items.find((item) => item.kind === 'text' && item.role === 'user').client_msg_id, undefined)
})

test('images sent with their text still give the text the message\'s client ID', () => {
  const previous = items([
    { role: 'user', kind: 'image', image: { mime: 'image/png', data: 'AAAA' }, client_msg_id: 'msg-1' },
    { role: 'user', kind: 'text', text: 'look' },
    { role: 'assistant', kind: 'text', text: 'ok' },
  ])
  const next = items([
    { role: 'user', kind: 'image', image: { mime: 'image/png', data: 'AAAA' } },
    { role: 'user', kind: 'text', text: 'look' },
    { role: 'assistant', kind: 'text', text: 'ok' },
  ])
  const merged = reconcileReplay(previous, next)
  assert.equal(merged.items.find((item) => item.kind === 'text' && item.role === 'user').client_msg_id, 'msg-1')
})
