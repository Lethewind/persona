import { realpathSync } from 'node:fs'
import { homedir } from 'node:os'
import { isAbsolute, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createRuntime, light, RpcError } from '../runtime-sdk/index.js'
import { cursorStore } from './store.mjs'
import { cursorCoreReplies } from './herdr-core-reply.mjs'
import { cursorHerdrCoreTerminal } from './herdr-core-terminal.mjs'

export function createCursorRuntime({
  root = process.env.PERSONA_CURSOR_HOME ?? join(homedir(), '.cursor'),
  socketPath,
  pollMs = 3000,
  terminal,
  includeIde = process.env.PERSONA_CURSOR_INCLUDE_IDE === '1',
  recentDays = Number(process.env.PERSONA_CURSOR_RECENT_DAYS) || 7,
  log = message => console.error(message),
} = {}) {
  const store = cursorStore(root, { includeIde })
  const watched = new Map()
  let timer
  let stopped = false
  let coreSessions = new Map()

  async function refreshCoreSessions() {
    if (!terminal) return false
    const next = await terminal.available().catch(() => new Map())
    const changed = next.size !== coreSessions.size || [...next].some(([id, source]) => coreSessions.get(id) !== source)
    coreSessions = next
    return changed
  }

  function rows() {
    const disk = store.rows()
    if (!terminal) return disk
    return disk.map(row => {
      if (row.read_only_reason === 'cursor_ide_read_only') return row
      const source = coreSessions.get(row.session_id)
      if (source) return source === 'native' ? { ...row, status: 'idle' } : row
      return { ...row, capabilities: { read: true, send: false }, read_only_reason: 'cursor_core_not_ready' }
    })
  }

  const rt = createRuntime({
    ...(terminal && { send: cursorCoreReplies(store, terminal) }),
    listSessions: () => rt.recent(rows(), { days: recentDays, pinned: row => watched.has(row.session_id) }),
    // (#24036) Windowed history over the store's FULL catalog. cursorStore.scan enumerates every chat and
    // transcript directory with no 7-day / 80-session bound; rt.history applies the request window, ordering and
    // cursor paging. The pure disk rows are used (not the terminal-enriched rows() wrapper), so herdr-core readiness
    // state never rides along into history. A failed rescan answers from the last catalog with complete:false.
    async listHistory(params) {
      try {
        await store.refresh()
      } catch (err) {
        log(`Cursor CLI history scan failed: ${err?.message ?? err}`)
        return rt.history(store.rows(), params, { complete: false })
      }
      return rt.history(store.rows(), params, { complete: true })
    },
    items: params => store.items(params),
    async item({ session_id, id, item_id }) {
      const { items } = await store.read(session_id)
      const item = items.find(entry => entry.id === (item_id ?? id))
      if (!item) throw new RpcError('Cursor CLI message not found', 'not_found')
      return item
    },
    async cursor(id) {
      const { toSeq, history } = await store.read(id)
      return { to_seq: toSeq, history }
    },
    watchChanged(id, watching) {
      if (watching) {
        // Start reading now, before the next inventory poll can expose a later revision.
        const initial = store.read(id).catch(() => null)
        watched.set(id, { initial, snapshot: null })
      } else {
        watched.delete(id)
      }
    },
  }, { runtime: 'cursor-cli', name: 'Cursor CLI', agent: 'cursor', socketPath, log })

  async function poll() {
    try {
      const [storeChanged, coreChanged] = await Promise.all([
        store.refresh().catch(err => {
          log(`Cursor CLI inventory: ${err.code ?? err.name}`)
          return false
        }),
        refreshCoreSessions(),
      ])
      if (storeChanged || coreChanged) rt.sessionsChanged()
      for (const [id, watch] of watched) {
        try {
          const before = watch.snapshot ?? await watch.initial
          const now = await store.read(id)
          if (watched.get(id) !== watch || stopped) continue
          watch.snapshot = now
          if (!before) {
            if (now.toSeq > 0) rt.append(id, { toSeq: now.toSeq, history: now.history, reset: true })
            continue
          }
          if (before.rev === now.rev) continue
          if (before.history === now.history) {
            rt.append(id, {
              items: now.items.filter(item => item.seq > before.toSeq).map(light),
              fromSeq: before.toSeq, toSeq: now.toSeq, history: now.history,
            })
          } else {
            // A changed history with no covered range tells the client to fetch the replacement.
            rt.append(id, { toSeq: now.toSeq, history: now.history })
          }
        } catch (err) {
          if (err.code !== 'not_found' && err.code !== 'ENOENT') {
            log(`Cursor CLI snapshot: ${err.code ?? err.name}`)
          }
        }
      }
    } catch (err) {
      log(`Cursor CLI inventory: ${err.code ?? err.name}`)
    } finally {
      if (!stopped) timer = setTimeout(poll, pollMs)
    }
  }

  return {
    async start() {
      // An unreadable inventory at startup must not keep the runtime off the socket: listHistory reports the degraded
      // catalog (complete:false) and the poll loop retries the scan.
      await Promise.all([
        store.refresh().catch(err => log(`Cursor CLI initial inventory: ${err?.message ?? err}`)),
        refreshCoreSessions(),
      ])
      if (stopped) return
      rt.start()
      timer = setTimeout(poll, pollMs)
    },
    stop() {
      stopped = true
      clearTimeout(timer)
      rt.stop()
    },
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  const socket = process.env.PERSONA_CURSOR_HERDR_CORE_SOCKET
  if (socket && !isAbsolute(socket)) throw new Error('PERSONA_CURSOR_HERDR_CORE_SOCKET must be an absolute path')
  const runtime = createCursorRuntime({ terminal: socket ? cursorHerdrCoreTerminal(socket) : undefined })
  for (const signal of ['SIGINT', 'SIGTERM']) process.once(signal, () => runtime.stop())
  await runtime.start()
}
