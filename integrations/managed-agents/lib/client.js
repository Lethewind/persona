// The Managed Agents REST API, as far as this runtime uses it (docs/integrations/managed-agents.md "Mapping"):
// sessions (list, get, create), a session's event log (list, send, stream). One client per profile; every request
// carries the profile's key in its auth header, and the model credentials (BYOK Direct providers) go only on event
// POSTs. Nothing here logs; errors are redacted before they leave.

const TIMEOUT_MS = 30_000
const networkDetail = (err) => err?.cause?.code ?? (err?.name === 'TimeoutError' ? 'timed out' : err?.message ?? String(err))
const httpErrorCode = (status) => (status === 401 ? 'unauthorized' : status === 404 ? 'not_found' : `http_${status}`)

export class ApiError extends Error {
  constructor(message, status, code) {
    super(message)
    this.status = status
    this.code = code
  }
}

/** @param {object} profile a parsed profile (config.js); @param {object} secrets createSecrets(). */
export function createClient(profile, secrets, { fetch: doFetch = globalThis.fetch } = {}) {
  const url = (path, query) => {
    const u = new URL(profile.base + profile.prefix + path)
    for (const [k, v] of Object.entries(query ?? {})) {
      if (v === undefined || v === null || v === '') continue
      for (const one of Array.isArray(v) ? v : [v]) u.searchParams.append(k, String(one))
    }
    return u
  }

  function setHeader(target, name, value) {
    const lower = name.toLowerCase()
    for (const existing of Object.keys(target)) {
      if (existing.toLowerCase() === lower) delete target[existing]
    }
    target[name] = value
  }

  async function headers(extra = {}, { model = false } = {}) {
    const key = await secrets.resolve(profile.apiKey, `${profile.id}.api_key`)
    const h = {}
    for (const [k, v] of Object.entries(profile.headers ?? {})) setHeader(h, k, v)
    for (const [k, v] of Object.entries(extra)) setHeader(h, k, v)
    if (profile.auth === 'bearer') setHeader(h, 'Authorization', `Bearer ${key}`)
    else setHeader(h, 'x-api-key', key)
    if (model) {
      for (const [name, ref] of Object.entries(profile.modelHeaders)) {
        setHeader(h, profile.modelHeaderPrefix + name, await secrets.resolve(ref, `${profile.id}.model_headers.${name}`))
      }
    }
    return h
  }

  async function request(method, path, { query, body, model = false, signal } = {}) {
    const h = await headers(body === undefined ? { Accept: 'application/json' } : { Accept: 'application/json', 'Content-Type': 'application/json' }, { model })
    let res
    let text
    try {
      res = await doFetch(url(path, query), {
        method,
        headers: h,
        body: body === undefined ? undefined : JSON.stringify(body),
        redirect: 'error', // a redirect would carry the key to another address
        signal: signal ? AbortSignal.any([signal, AbortSignal.timeout(TIMEOUT_MS)]) : AbortSignal.timeout(TIMEOUT_MS),
      })
      text = await res.text()
    } catch (err) {
      throw new ApiError(secrets.redact(`${profile.id}: ${method} ${path}: ${networkDetail(err)}`), 0, 'network')
    }
    let json
    try {
      json = text ? JSON.parse(text) : {}
    } catch {
      json = undefined
    }
    if (!res.ok) {
      if (res.status === 401 || res.status === 403) secrets.forget()
      const msg = json?.error?.message ?? json?.message ?? json?.ResponseMetadata?.Error?.Message ?? text.slice(0, 200)
      const code = json?.error?.code ?? json?.error?.type ?? httpErrorCode(res.status)
      throw new ApiError(secrets.redact(`${profile.id}: ${method} ${path}: ${res.status} ${msg}`), res.status, code)
    }
    if (json === undefined) throw new ApiError(`${profile.id}: ${method} ${path}: the answer is not JSON`, res.status, 'bad_answer')
    return json
  }

  return {
    profile,
    /** One page of the newest sessions (data-plane list; the route is configurable since not every server has it). */
    async listSessions({ limit = profile.listLimit, signal } = {}) {
      const body = await request('GET', profile.listPath, { query: { limit, order: 'desc', project_name: profile.project }, signal })
      return listOf(body).map(sessionOf).filter(Boolean)
    },
    /**
     * Every session the list route can page through, newest first, following the same next_page convention as the
     * event log. Bounded by maxPages so a misbehaving server cannot loop; complete is false when the bound stopped
     * the walk or the server gave no end marker on a full page (the catalog may hold older sessions).
     */
    async listAllSessions({ maxPages = 20, signal } = {}) {
      const out = []
      const seen = new Set()
      const seenPages = new Set()
      let page
      let complete = true
      for (let i = 0; i < maxPages; i++) {
        const body = await request('GET', profile.listPath, {
          query: { limit: 100, order: 'desc', project_name: profile.project, page }, signal,
        })
        const metas = listOf(body).map(sessionOf).filter(Boolean)
        for (const meta of metas) {
          if (seen.has(meta.id)) continue // a cursor that loops must not duplicate the catalog
          seen.add(meta.id)
          out.push(meta)
        }
        page = body.next_page ?? body.NextPage
        if (!page || body.has_more === false) {
          // A full page without a cursor (and without has_more: false) may still hide older rows on servers that page by offset only.
          if (!page && body.has_more !== false && metas.length >= 100) complete = false
          return { sessions: out, complete }
        }
        const cursor = String(page)
        if (seenPages.has(cursor)) return { sessions: out, complete: false }
        seenPages.add(cursor)
        if (metas.length === 0) return { sessions: out, complete: true }
      }
      return { sessions: out, complete: false }
    },
    async getSession(id, { signal } = {}) {
      return sessionOf(await request('GET', `/sessions/${encodeURIComponent(id)}`, { signal }))
    },
    async createSession({ agent, environmentId, title, body }, { signal } = {}) {
      const req = { ...(body ?? {}), agent }
      if (environmentId) req.environment_id = environmentId
      if (profile.project && req.project_name === undefined) req.project_name = profile.project
      if (title) req.title = title
      return sessionOf(await request('POST', '/sessions', { body: req, signal }))
    },
    /**
     * Events after `after` (an event id, or none for the start), oldest first, following next_page. The server's
     * `after` filter is not relied on (docs: it may return earlier events), so callers dedupe by id; `maxPages` bounds it.
     */
    async listEvents(id, { after, maxPages = 50, signal } = {}) {
      const out = []
      const seenPages = new Set()
      let page
      for (let i = 0; i < maxPages; i++) {
        const body = await request('GET', `/sessions/${encodeURIComponent(id)}/events`, { query: { order: 'asc', limit: 100, after: page ? undefined : after, page }, signal })
        out.push(...listOf(body))
        page = body.next_page ?? body.NextPage
        if (!page || (body.has_more === false)) return { events: out, complete: true }
        const cursor = String(page)
        if (seenPages.has(cursor)) return { events: out, complete: false }
        seenPages.add(cursor)
      }
      return { events: out, complete: false }
    },
    /** Sends events one per request (servers take one at a time; the order is kept, the batch is not atomic). */
    async sendEvents(id, events, { signal } = {}) {
      const sent = []
      for (const ev of events) {
        const model = ev.type !== 'user.interrupt'
        const body = await request('POST', `/sessions/${encodeURIComponent(id)}/events`, { body: { events: [ev] }, model, signal })
        sent.push(...listOf(body))
      }
      return sent
    },
    /**
     * Opens the session's event stream (server-sent events) with live deltas for replies and thinking, and calls
     * onEvent with each JSON frame until the stream ends or `signal` aborts. Resolves when it ends.
     */
    async stream(id, onEvent, { signal } = {}) {
      const h = await headers({ Accept: 'text/event-stream' })
      let res
      try {
        res = await doFetch(url(`/sessions/${encodeURIComponent(id)}/events/stream`, { event_deltas: ['agent.message', 'agent.thinking'] }), { headers: h, redirect: 'error', signal })
      } catch (err) {
        if (signal?.aborted) return
        throw new ApiError(secrets.redact(`${profile.id}: stream: ${networkDetail(err)}`), 0, 'network')
      }
      if (!res.ok || !res.body) {
        if (res.status === 401 || res.status === 403) secrets.forget()
        await res.body?.cancel().catch(() => {})
        throw new ApiError(`${profile.id}: stream: ${res.status}`, res.status, httpErrorCode(res.status))
      }
      const dispatchFrame = (frame) => {
        if (signal?.aborted) return
        const data = frame.split(/\r?\n/).filter((l) => l.startsWith('data:')).map((l) => l.slice(5).replace(/^ /, '')).join('\n')
        if (!data || data === '[DONE]') return
        try {
          onEvent(JSON.parse(data))
        } catch {}
      }
      const decoder = new TextDecoder()
      let buf = ''
      try {
        for await (const chunk of res.body) {
          if (signal?.aborted) break
          buf += decoder.decode(chunk, { stream: true })
          let cut
          while (!signal?.aborted && (cut = buf.search(/\r?\n\r?\n/)) >= 0) {
            const frame = buf.slice(0, cut)
            buf = buf.slice(cut).replace(/^\r?\n\r?\n/, '')
            dispatchFrame(frame)
          }
          if (signal?.aborted) break
        }
        if (signal?.aborted) return
        buf += decoder.decode()
        let cut
        while (!signal?.aborted && (cut = buf.search(/\r?\n\r?\n/)) >= 0) {
          const frame = buf.slice(0, cut)
          buf = buf.slice(cut).replace(/^\r?\n\r?\n/, '')
          dispatchFrame(frame)
        }
        if (!signal?.aborted && buf.trim() !== '') dispatchFrame(buf)
      } catch (err) {
        if (!signal?.aborted) throw new ApiError(secrets.redact(`${profile.id}: stream: ${networkDetail(err)}`), 0, 'network')
      }
    },
  }
}

function listOf(body) {
  for (const k of ['data', 'Items', 'items', 'sessions', 'events', 'Result']) if (Array.isArray(body?.[k])) return body[k]
  return Array.isArray(body) ? body : []
}

const pick = (o, ...keys) => {
  for (const k of keys) if (o?.[k] !== undefined && o[k] !== null) return o[k]
  return undefined
}

/** A session in one shape, whichever casing the server answers in (data plane snake_case, control plane PascalCase). */
export function sessionOf(raw) {
  const s = raw?.session ?? raw?.Result ?? raw
  const id = pick(s, 'id', 'Id', 'session_id')
  if (typeof id !== 'string' || id === '') return undefined
  const agent = pick(s, 'agent', 'Agent')
  const agentObj = agent && typeof agent === 'object' ? agent : undefined
  const model = pick(agentObj, 'model', 'Model')
  return {
    id,
    title: pick(s, 'title', 'Title') ?? '',
    status: String(pick(s, 'status', 'Status') ?? '').toLowerCase(),
    agentId: (typeof agent === 'string' ? agent : pick(agentObj, 'id', 'Id')) ?? pick(s, 'agent_id', 'AgentId') ?? '',
    agentName: pick(agentObj, 'name', 'Name') ?? '',
    model: (typeof model === 'string' ? model : pick(model, 'id', 'Id')) ?? '',
    updatedAt: pick(s, 'updated_at', 'UpdateTime', 'updatedAt') ?? pick(s, 'created_at', 'CreateTime') ?? '',
    createdAt: pick(s, 'created_at', 'CreateTime') ?? '',
    archived: Boolean(pick(s, 'archived_at', 'ArchivedAt')),
  }
}
