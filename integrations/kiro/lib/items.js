import { appToolName, clipInput, snippet } from '../../runtime-sdk/index.js'
import { stripAssistantContext } from './assistant.js'

const tools = { execute: 'Bash', terminal: 'Bash', read: 'Read', edit: 'Edit', write: 'Write',
  patch: 'Edit', search: 'Grep', web_extract: 'WebFetch', todo: 'TodoWrite' }

export const toolName = (update) => appToolName(update.kind ?? update.title ?? 'Tool', tools)

// eventTs parses a persisted event time in the shapes runtimes write: epoch seconds (a bare
// number or numeric string under 1e11), epoch milliseconds, or an RFC 3339 string. It returns
// an ISO string or undefined when the value is absent or cannot name a real instant.
export function eventTs(value) {
  if (value === null || value === undefined || value === '') return undefined
  let ms
  if (typeof value === 'number') {
    ms = Number.isFinite(value) ? (Math.abs(value) < 1e11 ? value * 1000 : value) : NaN
  } else if (typeof value === 'string' && /^\d+(\.\d+)?$/.test(value.trim())) {
    const num = Number(value.trim())
    ms = Math.abs(num) < 1e11 ? num * 1000 : num
  } else {
    ms = Date.parse(value)
  }
  if (!Number.isFinite(ms) || Math.abs(ms) > 8.64e15) return undefined
  return new Date(ms).toISOString()
}

// updateTs reads the time a replayed ACP update was persisted at. ACP session/update payloads
// do not standardize a timestamp, but Kiro and compatible agents may carry one on the update
// or on the JSON-RPC notification envelope; every common field is accepted. When none exists the
// caller's replay state falls back to the session catalog time (state.fallbackTs), never to the
// moment the history is being replayed.
function updateTs(update, envelope) {
  return eventTs(update?.timestamp) ?? eventTs(update?.createdAt) ?? eventTs(update?.created_at)
    ?? eventTs(update?.time) ?? eventTs(update?.ts) ?? eventTs(update?._meta?.timestamp)
    ?? eventTs(envelope?.timestamp) ?? eventTs(envelope?.time) ?? eventTs(envelope?.createdAt)
}

export function transcript() {
  return { items: [], segment: null, activeTools: new Map(), lastText: '', fallbackTs: undefined, stripContext: false }
}

export function addItem(state, item) {
  const seq = state.items.length + 1
  // An explicit item.ts (a real event time or a copied item) wins. A replay state carries
  // fallbackTs, the session's persisted catalog time, so historical items keep a stable real
  // timestamp instead of being stamped with the replay's read time. A live state has no
  // fallback and the observation moment is the honest default. The spread below may carry a
  // raw RFC 3339 string without fractional seconds, so canonicalize the final stamp.
  const fallback = Number.isFinite(state?.fallbackTs)
    ? new Date(state.fallbackTs).toISOString()
    : new Date().toISOString()
  const value = { ...item, id: `${seq}#0`, seq }
  value.ts = eventTs(value.ts) ?? fallback
  state.items.push(value)
  if (item.role === 'user' && item.kind === 'text') state.lastText = snippet(item.text)
  if (item.role === 'assistant' && item.kind === 'text') state.lastText = snippet(item.text)
  return value
}

export function flush(state) {
  if (!state.segment) return
  const { role, kind, text, ts } = state.segment
  state.segment = null
  addItem(state, { role, kind, text, ...(ts ? { ts } : {}) })
}

export function restoreFailures(state, failures) {
  if (!failures.length) return state
  const users = state.items.flatMap((item, index) => isUserText(item) ? [index] : [])
  const restored = transcript()
  restored.fallbackTs = state.fallbackTs
  restored.stripContext = state.stripContext
  const copy = ({ id, seq, ...item }) => addItem(restored, item)
  let copied = 0
  for (const failure of failures) {
    const begin = users[failure.userIndex] ?? state.items.length
    // A failed turn may start with image items, which carry no text; compare the native
    // input with the failure's first user text. A failure without user text (an image-only
    // turn) was not classified as saved and is appended as it was.
    const input = failure.items.find(isUserText)
    // Classify the failed input on its first reload, before a retry of the same text
    // can occupy the same native position.
    failure.persisted ??= Boolean(input) && state.items[begin]?.text === input.text
    const end = failure.persisted ? (users[failure.userIndex + 1] ?? state.items.length) : begin
    state.items.slice(copied, begin).forEach(copy)
    if (failure.persisted && begin < end) {
      const user = copy(state.items[begin])
      // The client message ID may sit on the turn's leading image item.
      const original = failure.items.find((item) => item.client_msg_id)
      if (original?.client_msg_id) user.client_msg_id = original.client_msg_id
      state.items.slice(begin + 1, end).forEach(copy)
      copy(failure.items.at(-1))
    } else {
      failure.items.forEach(copy)
    }
    copied = end
  }
  state.items.slice(copied).forEach(copy)
  restored.fallbackTs = undefined
  return restored
}

export function isUserText(item) {
  return item.role === 'user' && item.kind === 'text'
}

// Kiro's own credit line reads "Credits: turn 0.50 · session 1.00".
export function creditNotice(credit, total) {
  const session = Number.isFinite(total) ? ` · session ${total.toFixed(2)}` : ''
  return `Credits: turn ${credit.toFixed(2)}${session}`
}

// ACP replay carries no credit notices, but the session file records every user turn's
// metering_usage. Put each turn's notice back where a live turn ended it: before the next
// turn, ahead of the images replay puts before its user text. A saved turn count that does
// not match the native transcript inserts nothing.
export function insertCreditNotices(state, turns) {
  if (!Array.isArray(turns)) return null
  const users = state.items.flatMap((item, index) => isUserText(item) ? [index] : [])
  if (turns.length !== users.length) return false
  const notices = new Map()
  let total = 0
  turns.forEach((credit, index) => {
    if (typeof credit !== 'number' || !Number.isFinite(credit) || credit <= 0) return
    total += credit
    let at = index + 1 < users.length ? users[index + 1] : state.items.length
    // Replay holds images only as user items, each before its own user text.
    while (state.items[at - 1]?.kind === 'image') at--
    notices.set(at, creditNotice(credit, total))
  })
  if (notices.size === 0) return true
  const restored = transcript()
  restored.fallbackTs = state.fallbackTs
  restored.stripContext = state.stripContext
  for (let index = 0; index <= state.items.length; index++) {
    const text = notices.get(index)
    if (text) {
      const ts = state.items[index - 1]?.ts
      addItem(restored, { role: 'system', kind: 'notice', text, ...(ts ? { ts } : {}) })
    }
    if (index === state.items.length) break
    const { id, seq, ...item } = state.items[index]
    addItem(restored, item)
  }
  state.items = restored.items
  state.lastText = restored.lastText
  return true
}

export function reconcileReplay(previous, next) {
  // Replay ends once reconciled into live session content; clear fallbackTs so
  // subsequent live prompts and replies stamp the current observation time.
  if (next) next.fallbackTs = undefined
  if (!previous) return next
  const oldInputs = previous.items.filter(isUserText)
  const newInputs = next.items.filter(isUserText)
  // A message's client ID sits on its leading user item, which may be an image when
  // text and images were sent together. Carry it to the replay's matching user text.
  const oldIds = []
  let pending
  for (const item of previous.items) {
    // The ID spans only one message's contiguous images and text.
    if (item.role !== 'user' || (item.kind !== 'image' && !isUserText(item))) {
      pending = undefined
      continue
    }
    if (item.client_msg_id) pending = item.client_msg_id
    if (isUserText(item)) {
      oldIds.push(item.client_msg_id || pending)
      pending = undefined
    }
  }
  // ACP replay does not carry Persona's client IDs. Keep them on the matching
  // input prefix, without attaching an old ID to a different native turn.
  for (let i = 0; i < Math.min(oldInputs.length, newInputs.length); i++) {
    if (oldInputs[i].text !== newInputs[i].text) break
    if (newInputs[i].client_msg_id) continue
    const id = oldInputs[i].client_msg_id || oldIds[i]
    if (id) newInputs[i].client_msg_id = id
  }
  const comparable = (list) => list.map(({ id, seq, ts, ...value }) => value)
  return JSON.stringify(comparable(previous.items)) === JSON.stringify(comparable(next.items)) ? previous : next
}

function chunk(state, update, role, kind, envelope) {
  if (update.content?.type !== 'text' || !update.content.text) return
  const message = update.messageId
  if (state.segment?.kind !== kind || state.segment?.role !== role || state.segment?.message !== message) {
    flush(state)
    // A streamed message's stamp is its first chunk's persisted time; later chunks append text.
    state.segment = { role, kind, message, text: '', ts: updateTs(update, envelope) }
  }
  state.segment.text += update.content.text
}

function toolText(update) {
  if (!Array.isArray(update?.content)) return ''
  return update.content
    .map((entry) => {
      const text = entry?.content?.text ?? entry?.text
      return typeof text === 'string' ? text : ''
    })
    .filter(Boolean)
    .join('\n')
}

function hasRawInput(update) {
  return Boolean(update?.rawInput && typeof update.rawInput === 'object' && !Array.isArray(update.rawInput) &&
    Object.keys(update.rawInput).length)
}

export function toolInput(update) {
  if (hasRawInput(update)) {
    return clipInput(update.rawInput)
  }
  const text = toolText(update)
  if (update.kind === 'execute' && text.startsWith('$ ')) return clipInput({ command: text.slice(2) })
  const path = update.locations?.[0]?.path
  return path ? { file_path: path } : {}
}

export function applyUpdate(state, update, replay, envelope) {
  switch (update.sessionUpdate) {
    case 'user_message_chunk':
      if (replay) {
        if (update.content?.type === 'image') {
          flush(state)
          const ts = updateTs(update, envelope)
          addItem(state, { role: 'user', kind: 'image',
            image: { mime: update.content.mimeType || 'image/png', data: update.content.data || '' },
            ...(ts ? { ts } : {}) })
        } else {
          // Kiro replays the whole assistant prompt, so the node's private context block
          // arrives as part of the user message. It stays out of the chat; a user turn that
          // held nothing else is dropped entirely. Ordinary Agent sessions keep their text.
          if (state.stripContext) {
            const text = stripAssistantContext(update.content?.text)
            if (typeof text !== 'string' || !text.trim()) break
            chunk(state, { ...update, content: { ...update.content, text } }, 'user', 'text', envelope)
          } else {
            chunk(state, update, 'user', 'text', envelope)
          }
        }
      }
      break
    case 'agent_message_chunk':
      chunk(state, update, 'assistant', 'text', envelope)
      break
    case 'agent_thought_chunk':
      chunk(state, update, 'assistant', 'thinking', envelope)
      break
    case 'tool_call': {
      flush(state)
      const ts = updateTs(update, envelope)
      const item = addItem(state, { role: 'assistant', kind: 'tool_use', tool_use_id: update.toolCallId,
        tool_name: toolName(update), tool_input: toolInput(update), ...(ts ? { ts } : {}) })
      state.activeTools.set(update.toolCallId, {
        item, kind: update.kind, title: update.title, hasRawInput: hasRawInput(update),
        content: undefined, rawOutput: undefined,
      })
      break
    }
    case 'tool_call_update': {
      const tracked = state.activeTools.get(update.toolCallId)
      if (!tracked) break
      const eventTsValue = updateTs(update, envelope)
      const kindUpdated = typeof update.kind === 'string' && update.kind.length > 0
      if (kindUpdated) tracked.kind = update.kind
      if (update.title !== undefined) tracked.title = update.title
      if (kindUpdated || (update.title !== undefined && tracked.item.tool_name === 'Tool')) {
        tracked.item.tool_name = toolName({ kind: tracked.kind, title: tracked.title })
      }
      if (hasRawInput(update)) {
        tracked.item.tool_input = clipInput(update.rawInput)
        tracked.hasRawInput = true
      } else if (!tracked.hasRawInput && !Object.keys(tracked.item.tool_input).length) {
        const terminal = ['completed', 'failed'].includes(update.status)
        const nextInput = terminal
          ? (update.locations?.[0]?.path ? { file_path: update.locations[0].path } : {})
          : toolInput({ ...update, kind: tracked.kind })
        if (Object.keys(nextInput).length) tracked.item.tool_input = nextInput
      }
      if (toolText(update)) tracked.content = update.content
      if (update.rawOutput !== undefined && update.rawOutput !== null && update.rawOutput !== '') {
        tracked.rawOutput = update.rawOutput
      }
      if (!['completed', 'failed'].includes(update.status)) break
      state.activeTools.delete(update.toolCallId)
      flush(state)
      const text = toolText({ content: tracked.content })
      const raw = tracked.rawOutput
      const fallback = raw == null
        ? ''
        : typeof raw === 'string'
          ? raw
          : typeof raw === 'object' && typeof raw.output === 'string'
            ? raw.output
            : JSON.stringify(raw)
      addItem(state, { role: 'user', kind: 'tool_result', tool_use_id: update.toolCallId,
        text: text || fallback, is_error: update.status === 'failed', ...(eventTsValue ? { ts: eventTsValue } : {}) })
      break
    }
  }
}
