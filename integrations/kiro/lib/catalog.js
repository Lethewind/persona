import { execFile } from 'node:child_process'
import { isAbsolute, resolve } from 'node:path'
import { promisify } from 'node:util'
import { launch } from './acp.js'
import { nativeID } from './identity.js'

const run = promisify(execFile)
const EXTENDED_PREFIX = '\\\\?\\'

// `kiro-cli chat --list-models` does not report which reasoning levels each model
// accepts. These follow https://kiro.dev/docs/models/effort; models not listed
// (auto, Haiku, Grok, Kimi, Amazon Ergo and so on) take no effort flag.
const FIVE_LEVELS = Object.freeze(['low', 'medium', 'high', 'xhigh', 'max'])
const FOUR_LEVELS = Object.freeze(['low', 'medium', 'high', 'max'])
const MODEL_EFFORTS = new Map([
  ['claude-opus-5.5', FIVE_LEVELS],
  ['claude-opus-5', FIVE_LEVELS],
  ['claude-opus-4.8', FIVE_LEVELS],
  ['claude-opus-4.7', FIVE_LEVELS],
  ['claude-sonnet-5.5', FIVE_LEVELS],
  ['claude-sonnet-5', FIVE_LEVELS],
  ['claude-opus-4.6', FOUR_LEVELS],
  ['claude-sonnet-4.6', FOUR_LEVELS],
  ['gpt-5.6-terra', FIVE_LEVELS],
  ['gpt-5.6-sol', FIVE_LEVELS],
  ['gpt-5.6-luna', FIVE_LEVELS],
])

export function effortsFor(modelId) {
  return typeof modelId === 'string' ? MODEL_EFFORTS.get(modelId.trim()) : undefined
}

export function normalizeCwd(raw) {
  let value = raw
  if (value.startsWith(EXTENDED_PREFIX)) value = value.slice(EXTENDED_PREFIX.length)
  if (value.startsWith('UNC\\')) value = '\\\\' + value.slice(4)
  return resolve(value)
}

// Kiro exposes saved sessions only through its CLI, not ACP: `session/list` is
// unsupported. Only v2 transcripts have a verified ACP `session/load` replay.
export async function listNativeSessions({ bin, env, timeout = 20_000 }) {
  const { command, args } = launch(bin, ['chat', '--list-sessions', '--all-cwds', '--format', 'json'])
  let stdout
  try {
    ({ stdout } = await run(command, args, { env, timeout, windowsHide: true, maxBuffer: 16 * 1024 * 1024 }))
  } catch {
    throw new Error('Kiro CLI could not list sessions')
  }
  let groups
  try {
    groups = JSON.parse(stdout)
  } catch {
    throw new Error('Kiro returned an invalid session list')
  }
  if (!Array.isArray(groups)) throw new Error('Kiro returned an invalid session list')
  const sessions = []
  let complete = true
  let skipped = 0
  for (const group of groups) {
    if (group?.complete !== true) complete = false
    if (typeof group?.cwd !== 'string' || !Array.isArray(group.sessions)) continue
    const cwd = normalizeCwd(group.cwd)
    if (!isAbsolute(cwd)) continue
    for (const info of group.sessions) {
      if (info?.source !== 'v2') {
        skipped++
        continue
      }
      if (typeof info.sessionId !== 'string' || !nativeID.test(info.sessionId)) continue
      sessions.push({
        sessionId: info.sessionId, cwd,
        title: typeof info.title === 'string' ? info.title : '',
        updatedAt: info.updatedAt, source: info.source,
      })
    }
  }
  return { sessions, complete, skipped }
}

// `kiro-cli chat --list-models` is the only CLI surface that reports selectable
// models. A default such as `auto` is often absent from the list itself.
export async function listModels({ bin, env, timeout = 20_000 }) {
  const { command, args } = launch(bin, ['chat', '--list-models', '--format', 'json'])
  let stdout
  try {
    ({ stdout } = await run(command, args, { env, timeout, windowsHide: true, maxBuffer: 16 * 1024 * 1024 }))
  } catch {
    throw new Error('Kiro CLI could not list models')
  }
  let data
  try {
    data = JSON.parse(stdout)
  } catch {
    throw new Error('Kiro returned an invalid model list')
  }
  if (!Array.isArray(data?.models)) throw new Error('Kiro returned an invalid model list')
  const models = []
  for (const model of data.models) {
    if (typeof model?.model_id !== 'string' || !model.model_id) continue
    const efforts = effortsFor(model.model_id)
    const window = model.context_window_tokens
    models.push({
      id: model.model_id,
      name: typeof model.model_name === 'string' && model.model_name ? model.model_name : model.model_id,
      default: model.model_id === data.default_model,
      ...(efforts ? { efforts: [...efforts] } : {}),
      ...(typeof window === 'number' && Number.isFinite(window) && window > 0 ? { context_window: window } : {}),
    })
  }
  if (typeof data.default_model === 'string' && data.default_model &&
      !models.some((model) => model.id === data.default_model)) {
    const efforts = effortsFor(data.default_model)
    models.unshift({
      id: data.default_model, name: data.default_model, default: true,
      ...(efforts ? { efforts: [...efforts] } : {}),
    })
  }
  return models
}
