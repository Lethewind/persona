import { createConnection } from 'node:net'
import { homedir } from 'node:os'
import { basename } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { Peer, RpcError } from '../runtime-sdk/index.js'
import { cursorSessionId } from './store.mjs'

export const cursorCoreLabel = 'persona.cursor.session'
const cursorPrograms = new Set(['agent', 'cursor-agent', 'cursor-agent-normal', 'cursor-agent-sea'])
const localTerminal = /^t[0-9a-z]+$/
const readyTitle = / - (?:✅ )?Ready$/u
const emptyPrompt = /^→\s+(?:Plan, search, build anything|Add a follow-up(?: — \/plan to review and build)?)$/u
const composerMode = /^(?:(?:Agent|Ask|Plan|Debug) \(shift\+tab to cycle\)|\? for shortcuts)$/u
const composerModel = /^(?:Auto|Composer|Claude|GPT|Codex|Gemini|Grok)(?:[\w .+()/-])*(?: · (?:MAX|\d+(?:\.\d+)?%|\d+ files? edited))*$/iu

function refused(message, code) {
  return new RpcError(message, code, { delivered: 'none' })
}

export function cursorCoreClient(socketPath) {
  return async function call(method, params = {}, timeoutMs = 2000, signal) {
    const peer = new Peer(createConnection(socketPath), { prefix: 'persona-cursor-core-' })
    try {
      return await peer.call(method, params, { timeoutMs, signal })
    } finally {
      peer.close()
    }
  }
}

export function cursorCoreForeground(terminal) {
  const foreground = terminal?.foreground
  return terminal?.state === 'live' && typeof terminal.address === 'string' && localTerminal.test(terminal.address) &&
    Number.isSafeInteger(terminal.created_ms) && terminal.created_ms > 0 &&
    Number.isSafeInteger(foreground?.pid) && foreground.pid > 0 &&
    foreground.pid === terminal.pid && !terminal.keep &&
    [foreground.name, foreground.argv?.[0]].some(value => typeof value === 'string' && cursorPrograms.has(basename(value)))
}

export function cursorCoreBinding(terminal, nativeId) {
  return `${nativeId}:${terminal.created_ms}:${terminal.foreground.pid}`
}

function boundTo(terminal, nativeId) {
  return cursorCoreForeground(terminal) && terminal.labels?.[cursorCoreLabel] === cursorCoreBinding(terminal, nativeId)
}

function reportsIdle(terminal) {
  return terminal.status?.state === 'idle' && ['cursor', 'cursor-agent'].includes(terminal.status.app)
}

function hasEmptyComposer(view, cwd) {
  if (view?.how !== 'screen' || typeof view.text !== 'string') return false
  const lines = view.text.split('\n').map(line => line.trim()).filter(Boolean)
  if (lines.some(line => /^┌─ follow-ups ─+$/u.test(line))) return false
  const prompt = lines.findLastIndex(line => emptyPrompt.test(line))
  if (prompt < 0 || lines.length - prompt > 5) return false
  const footer = lines.slice(prompt + 1).filter(line => !/^[▀─━]+$/u.test(line))
  if (footer[0] && composerMode.test(footer[0])) footer.shift()
  if (!footer.length) return true
  if (footer.length !== 2 || !composerModel.test(footer[0]) || typeof cwd !== 'string' || !cwd.startsWith('/')) return false
  const home = homedir()
  const shownCwd = cwd === home || cwd.startsWith(home + '/') ? '~' + cwd.slice(home.length) : cwd
  return [shownCwd, cwd].some(path => footer[1] === path || footer[1].startsWith(path + ' · '))
}

function stillOwns(terminal, target) {
  return terminal?.address === target.address && terminal.created_ms === target.createdMs &&
    boundTo(terminal, target.nativeId) && terminal.foreground.pid === target.pid
}

export function cursorHerdrCoreTerminal(socketPath) {
  const call = cursorCoreClient(socketPath)

  async function listed() {
    try {
      const { terminals } = await call('terminal.list')
      if (!Array.isArray(terminals)) throw new Error('Missing terminal list')
      return terminals.filter(terminal => terminal?.state === 'live' &&
        typeof terminal.address === 'string' && localTerminal.test(terminal.address))
    } catch {
      throw refused('Persona could not check Cursor ownership in Herdr Core', 'cursor_terminal_unavailable')
    }
  }

  async function get(address, signal, { allowGone = false } = {}) {
    try {
      return await call('terminal.get', { terminal: address }, undefined, signal)
    } catch (error) {
      if (allowGone && (error?.data?.kind === 'not_found' || error?.data?.kind === 'finished')) {
        return null
      }
      throw refused('Persona could not recheck the Cursor terminal', 'cursor_terminal_unavailable')
    }
  }

  async function canCancelSend() {
    const { methods } = await call('rpc.discover')
    return Array.isArray(methods) && methods.some(method => method.name === 'terminal.send' &&
      method.errors?.some(error => error.data?.kind === 'cancelled'))
  }

  function usesTitle(terminal) {
    return !terminal.status && !terminal.reported && readyTitle.test(terminal.title ?? '')
  }

  async function inspectComposer(target, current, signal) {
    if (!usesTitle(current)) return false
    const view = await call('terminal.read', { terminal: target.address, lines: 0 }, undefined, signal)
    if (!hasEmptyComposer(view, current.foreground.cwd)) return false
    const after = await get(target.address, signal)
    return stillOwns(after, target) && usesTitle(after) &&
      after.title === current.title && after.foreground.cwd === current.foreground.cwd
  }

  async function sendFromComposer(target, title, text, submitted) {
    const controller = new AbortController()
    const signal = controller.signal
    async function watch() {
      try {
        while (!signal.aborted) {
          await delay(100, undefined, { signal })
          const current = await get(target.address, signal)
          if (!stillOwns(current, target) || current.title !== title ||
              !await inspectComposer(target, current, signal)) break
        }
      } catch {
        // A missing snapshot is also a reason to stop a pending write.
      }
      controller.abort()
    }

    submitted()
    const watching = watch()
    try {
      // A short deadline prevents Core from waiting out a local draft and
      // submitting later. Closing the dedicated socket cancels a queued send.
      await call('terminal.send', { terminal: target.address, text }, 4500, signal)
    } catch (error) {
      if (!signal.aborted && error.code !== 'timeout') throw error
      // The guard may notice Cursor's own response just after submission.
      // Let the original transcript decide whether it received the message.
    } finally {
      controller.abort()
      await watching
    }
  }

  return {
    async available() {
      const bySession = new Map()
      for (const terminal of await listed()) {
        const label = terminal.labels?.[cursorCoreLabel]
        if (typeof label !== 'string') continue
        const [nativeId] = label.split(':', 1)
        const id = cursorSessionId(nativeId)
        if (!id) continue
        let list = bySession.get(id)
        if (!list) {
          list = []
          bySession.set(id, list)
        }
        list.push({ terminal, nativeId })
      }
      let cancellation
      const checked = await Promise.allSettled([...bySession.entries()]
        .map(async ([id, candidates]) => {
          const verified = []
          for (const { terminal, nativeId } of candidates) {
            const current = await get(terminal.address, undefined, { allowGone: true })
            if (current?.address === terminal.address && current.created_ms === terminal.created_ms &&
                boundTo(current, nativeId)) {
              verified.push({ current, nativeId })
            }
          }
          if (verified.length !== 1) return null
          const { current, nativeId } = verified[0]
          if (reportsIdle(current)) return [id, 'native']
          if (!usesTitle(current) || !(await (cancellation ??= canCancelSend()))) return null
          const target = { address: current.address, nativeId, createdMs: current.created_ms, pid: current.foreground.pid }
          return await inspectComposer(target, current) ? [id, 'composer'] : null
        }))
      return new Map(checked.flatMap(result => result.status === 'fulfilled' && result.value ? [result.value] : []))
    },

    async find(nativeId) {
      if (!cursorSessionId(nativeId)) return undefined
      const matches = (await listed()).filter(terminal => {
        const label = terminal.labels?.[cursorCoreLabel]
        return typeof label === 'string' && label.startsWith(`${nativeId}:`)
      })
      if (!matches.length) return undefined
      const checked = await Promise.all(matches.map(async ({ address, created_ms: createdMs }) => {
        const current = await get(address, undefined, { allowGone: true })
        return current?.address === address && current.created_ms === createdMs && boundTo(current, nativeId)
          ? { address, nativeId, createdMs, pid: current.foreground.pid }
          : null
      }))
      const bound = checked.filter(Boolean)
      if (bound.length > 1) {
        throw refused('More than one Herdr Core terminal reports this Cursor session', 'cursor_terminal_ambiguous')
      }
      if (!bound.length) {
        throw refused('This terminal has changed Cursor sessions', 'cursor_terminal_changed')
      }
      return bound[0]
    },

    async send(target, text, submitted) {
      // The Core input gate can wait for a local draft. Ask Core itself to
      // enforce the same idle guard at the point it actually submits.
      const current = await get(target.address)
      if (!stillOwns(current, target)) {
        throw refused('This terminal has changed Cursor sessions', 'cursor_terminal_changed')
      }
      if (/^\s*[!/&]/u.test(text) || /[\p{Cc}]/u.test(text.replace(/[\r\n\t]/g, ''))) {
        throw refused('This Cursor terminal accepts chat text only', 'unsupported')
      }
      const native = reportsIdle(current)
      if (!native && (!usesTitle(current) || !await canCancelSend() || !await inspectComposer(target, current))) {
        throw refused('Cursor is not at an empty chat prompt in Herdr Core', 'cursor_terminal_blocked')
      }
      try {
        if (native) {
          submitted()
          await call('terminal.send', { terminal: target.address, text, if: 'idle' }, 20_000)
        } else {
          await sendFromComposer(target, current.title, text, submitted)
        }
      } catch (error) {
        if (['blocked', 'status_mismatch', 'not_found', 'finished'].includes(error.data?.kind)) {
          throw refused('Herdr Core stopped the send because Cursor was no longer ready', 'cursor_terminal_blocked')
        }
        throw error
      }
      return text
    },
  }
}
