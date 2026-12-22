import { appToolName } from '../../runtime-sdk/index.js'
import { assistantPreview } from '../../runtime-sdk/lib/assistant-preview.js'
import { stripSnapshotBlocks } from '../../runtime-sdk/lib/compat.js'

const NAMES = { run_terminal_command: 'Bash', read_file: 'Read', write_file: 'Write', edit_file: 'Edit', list_directory: 'LS', search_files: 'Grep', web_search: 'WebSearch', web_fetch: 'WebFetch' }
export const toolName = (name) => appToolName(name, NAMES)
export const visibleText = (text) => stripSnapshotBlocks(String(text || '')).trim()
export const contentText = (content) => Array.isArray(content)
  ? content.map((b) => (b?.type === 'content' ? b.content?.text || '' : b?.text || '')).filter(Boolean).join('\n')
  : ''

// parseTsMs reads a persisted timestamp in the shapes Grok records carry: epoch seconds or milliseconds (number or
// numeric string) and RFC 3339 / Date-parseable strings. It returns NaN when the value is absent or unusable.
export function parseTsMs(value) {
  if (typeof value === 'number' && Number.isFinite(value)) {
    return Math.abs(value) < 1e11 ? value * 1000 : value
  }
  if (typeof value === 'string' && value.trim()) {
    const trimmed = value.trim()
    if (/^-?\d+(\.\d+)?$/.test(trimmed)) {
      const num = Number(trimmed)
      return Math.abs(num) < 1e11 ? num * 1000 : num
    }
    const ms = Date.parse(trimmed)
    return Number.isFinite(ms) ? ms : NaN
  }
  return NaN
}

function stableIso(ms) {
  return Number.isFinite(ms) && Math.abs(ms) <= 8.64e15 ? new Date(ms).toISOString() : undefined
}

// eventTsMs finds the timestamp a persisted session/update record carries, in priority order: the JSON-RPC envelope
// and the update itself may each carry one (Grok's own transcript wraps ACP notifications). Live ACP chunks usually
// carry none; replay falls back to the transcript file's stable mtime instead of the read moment.
function eventTsMs(record, update) {
  const candidates = [
    record?.timestamp, record?.time, record?.created_at, record?.createdAt,
    record?.params?.timestamp, record?.params?.time, record?.params?.created_at,
    update?.timestamp, update?.created_at, update?.createdAt, update?.time,
    update?._meta?.timestamp, update?._meta?.created_at, update?._meta?.createdAt,
  ]
  for (const candidate of candidates) {
    const ms = parseTsMs(candidate)
    if (Number.isFinite(ms)) return ms
  }
  return NaN
}

export function addItem(state, item) {
  const seq = state.items.length + 1
  const { ts: itemTs, ...rest } = item ?? {}
  // An explicit persisted timestamp wins; live items (and synthetic notices) stamp the observation moment.
  const ts = stableIso(parseTsMs(itemTs)) ?? new Date().toISOString()
  const value = { id: `${seq}#0`, seq, ...rest, ts }
  state.items.push(value)
  state.rev++
  return value
}

const plainObject = (v) => Boolean(v && typeof v === 'object' && !Array.isArray(v))

export function updateItems(state, update, { replay = false, ts } = {}) {
  if (!update) return
  const type = update.sessionUpdate
  // A replay line's resolved persisted time is attached to every item that line creates.
  const stamped = (item) => (ts ? { ...item, ts } : item)
  if (type === 'user_message_chunk' && update.content?.type === 'image') {
    if (!replay && state.echo) return
    state.segment = null
    addItem(state, stamped({ role: 'user', kind: 'image', image: { mime: update.content.mimeType || 'image/png', data: update.content.data || '' } }))
    return
  }
  if (type === 'agent_message_chunk' || type === 'agent_thought_chunk' || type === 'user_message_chunk') {
    const role = type === 'user_message_chunk' ? 'user' : 'assistant'
    const kind = type === 'agent_thought_chunk' ? 'thinking' : 'text'
    const text = update.content?.type === 'text' ? update.content.text || '' : ''
    if (!text) return
    if (role === 'user') {
      // The live prompt is echoed locally for client_msg_id. Native replay remains the source after a reconnect.
      if (!replay && state.echo && visibleText(text) === state.echo.text) return
      state.segment = null
      addItem(state, stamped({ role, kind, text: visibleText(text) }))
      state.lastText = ''
      return
    }
    if (state.segment?.role === role && state.segment.kind === kind) { state.segment.text += text; state.rev++ }
    else {
      // A control line can arrive in several chunks. Restore the preview before this segment once it is complete.
      state.previewBeforeSegment = state.lastText
      state.segment = addItem(state, stamped({ role, kind, text }))
    }
    if (kind === 'text') state.lastText = assistantPreview(state.segment.text) ?? state.previewBeforeSegment
    return
  }
  if (type === 'tool_call') {
    state.segment = null
    const name = update._meta?.['x.ai/tool']?.name || update.title || 'Tool'
    const input = plainObject(update.rawInput) ? update.rawInput : {}
    state.tools.set(update.toolCallId, update)
    addItem(state, stamped({ role: 'assistant', kind: 'tool_use', tool_use_id: update.toolCallId, tool_name: toolName(name), tool_input: input }))
  } else if (type === 'tool_call_update') {
    state.segment = null
    const prev = state.tools.get(update.toolCallId) || {}
    const prevMeta = plainObject(prev._meta) ? prev._meta : undefined
    const nextMeta = plainObject(update._meta) ? update._meta : undefined
    const prevToolMeta = plainObject(prevMeta?.['x.ai/tool']) ? prevMeta['x.ai/tool'] : undefined
    const nextToolMeta = plainObject(nextMeta?.['x.ai/tool']) ? nextMeta['x.ai/tool'] : undefined
    const mergedToolMeta = prevToolMeta && nextToolMeta
      ? { ...prevToolMeta, ...nextToolMeta }
      : (nextToolMeta ?? prevToolMeta)
    const mergedMeta = prevMeta && nextMeta
      ? { ...prevMeta, ...nextMeta, ...(mergedToolMeta !== undefined ? { 'x.ai/tool': mergedToolMeta } : {}) }
      : (nextMeta ?? prevMeta)
    const hasNextInput = plainObject(update.rawInput) && Object.keys(update.rawInput).length > 0
    const prevInput = plainObject(prev.rawInput) && Object.keys(prev.rawInput).length > 0 ? prev.rawInput : undefined
    const tool = {
      ...prev,
      ...update,
      ...(mergedMeta !== undefined ? { _meta: mergedMeta } : {}),
      title: update.title || prev.title,
      kind: update.kind ?? prev.kind,
      rawInput: hasNextInput ? update.rawInput : (prevInput ?? update.rawInput),
      content: Array.isArray(update.content) && update.content.length ? update.content : (prev.content ?? update.content),
      rawOutput: update.rawOutput !== undefined ? update.rawOutput : prev.rawOutput,
    }
    state.tools.set(update.toolCallId, tool)
    const useItem = state.items.findLast((i) => i.kind === 'tool_use' && i.tool_use_id === update.toolCallId)
    if (useItem) {
      const resolvedName = tool._meta?.['x.ai/tool']?.name || tool.title
      if (resolvedName && useItem.tool_name === 'Tool') {
        useItem.tool_name = toolName(resolvedName)
        state.rev++
      }
      if (plainObject(update.rawInput) &&
          Object.keys(update.rawInput).length && (!useItem.tool_input || !Object.keys(useItem.tool_input).length)) {
        useItem.tool_input = update.rawInput
        state.rev++
      }
    }
    if (['completed', 'failed'].includes(update.status) && !state.results.has(update.toolCallId)) {
      state.results.add(update.toolCallId)
      const raw = tool.rawOutput
      const fallback = raw == null
        ? ''
        : typeof raw === 'string'
          ? raw
          : typeof raw === 'object' && typeof raw.output === 'string'
            ? raw.output
            : JSON.stringify(raw)
      addItem(state, stamped({ role: 'user', kind: 'tool_result', tool_use_id: update.toolCallId,
        text: contentText(tool.content) || fallback,
        is_error: update.status === 'failed' }))
    }
  }
}

export function blankItems() { return { items: [], tools: new Map(), results: new Set(), rev: 0, segment: null, lastText: '' } }

// parseTranscript replays a persisted updates.jsonl. fallbackMs is the transcript file's stable mtime (or the
// session summary's updated_at) used for records that carry no timestamp of their own; it is never the read clock.
export function parseTranscript(data, fallbackMs) {
  const state = blankItems()
  const fallback = stableIso(parseTsMs(fallbackMs))
  for (const line of data.split('\n')) {
    let record
    try { record = JSON.parse(line) } catch { continue }
    if (!plainObject(record)) continue
    if (record.method === 'session/update') {
      const ts = stableIso(eventTsMs(record, record.params?.update)) ?? fallback
      updateItems(state, record.params?.update, { replay: true, ...(ts ? { ts } : {}) })
    }
  }
  return state
}

export function modelOptions(models, selected) {
  const order = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']
  return (Array.isArray(models) ? models : [])
    .filter((m) => plainObject(m) && typeof m.modelId === 'string' && m.modelId)
    .map((m) => {
      const rawEfforts = Array.isArray(m._meta?.reasoningEfforts) ? m._meta.reasoningEfforts : []
      const levels = rawEfforts
        .map((e) => (typeof e === 'string' ? e : e?.id || e?.value))
        .filter((e) => order.includes(e))
      return { id: m.modelId, name: m.name || m.modelId, default: m.modelId === selected,
        efforts: order.filter((e) => levels.includes(e)), default_effort: m._meta?.reasoningEffort }
    })
}
