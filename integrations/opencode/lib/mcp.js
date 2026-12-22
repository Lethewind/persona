// Loopback HTTP MCP proxy owned by the opencode runtime: exposes Persona MCP tools per session without passing hub credentials.

import { randomBytes, randomUUID, timingSafeEqual } from 'node:crypto'
import { createServer } from 'node:http'

const MAX_BODY_BYTES = 2 * 1024 * 1024

export { shellWordsRe, extractShellGates, matchShellGate } from '../../runtime-sdk/lib/shell-gates.js'

export function createMcpProxy({ tools, call, log = () => {} }) {
  const token = randomBytes(32).toString('hex')
  const expectedAuth = Buffer.from(`Bearer ${token}`)
  const routes = new Map() // pathname -> binding object
  let starting
  let abortStarting
  let closed = false

  const server = createServer(async (req, res) => {
    const supplied = Buffer.from(String(req.headers.authorization || ''))
    if (supplied.length !== expectedAuth.length || !timingSafeEqual(supplied, expectedAuth)) {
      res.writeHead(401).end()
      return
    }
    const pathname = (req.url || '').split('?')[0]
    const binding = routes.get(pathname)
    if (!binding) {
      res.writeHead(404).end()
      return
    }
    if (req.method === 'DELETE') {
      res.writeHead(204).end()
      return
    }
    if (req.method === 'GET') {
      // Streamable HTTP MCP clients may probe GET for SSE; 405 tells them this endpoint is POST-only.
      res.writeHead(405, { Allow: 'POST, DELETE' }).end()
      return
    }
    if (req.method !== 'POST') {
      res.writeHead(405, { Allow: 'POST, DELETE' }).end()
      return
    }
    let size = 0
    const chunks = []
    let reqId
    try {
      for await (const chunk of req) {
        size += chunk.length
        if (size > MAX_BODY_BYTES) {
          res.writeHead(413).end()
          req.destroy()
          return
        }
        chunks.push(chunk)
      }
      if (closed || routes.get(pathname) !== binding) {
        res.writeHead(404).end()
        return
      }
      let msg
      try {
        msg = JSON.parse(Buffer.concat(chunks).toString('utf8'))
      } catch {
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
          jsonrpc: '2.0',
          id: null,
          error: { code: -32700, message: 'Parse error' },
        }))
        return
      }
      if (!msg || typeof msg !== 'object' || Array.isArray(msg)) {
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
          jsonrpc: '2.0',
          id: null,
          error: { code: -32600, message: 'Invalid Request' },
        }))
        return
      }
      if (msg.id === undefined) {
        res.writeHead(202).end()
        return
      }
      reqId = msg.id
      let result
      if (msg.method === 'initialize') {
        result = {
          protocolVersion: '2024-11-05',
          capabilities: { tools: {} },
          serverInfo: { name: 'persona', version: '0.1.0' },
        }
      } else if (msg.method === 'ping') {
        result = {}
      } else if (msg.method === 'tools/list') {
        const list = await tools(binding)
        result = {
          tools: (Array.isArray(list) ? list : []).map((t) => ({
            name: t.name,
            description: t.description || t.name,
            inputSchema: t.input_schema && typeof t.input_schema === 'object' ? t.input_schema : { type: 'object', properties: {} },
          })),
        }
      } else if (msg.method === 'tools/call') {
        const name = typeof msg.params?.name === 'string' ? msg.params.name : ''
        const rawArgs = msg.params?.arguments
        const args = rawArgs && typeof rawArgs === 'object' && !Array.isArray(rawArgs) ? rawArgs : {}
        const value = await call(binding, name, args)
        result = {
          content: (Array.isArray(value?.content) ? value.content : []).map((b) => (
            b?.type === 'image'
              ? { type: 'image', data: b.data, mimeType: b.mimeType || b.mime_type || 'image/png' }
              : b
          )),
          isError: Boolean(value?.is_error),
        }
      } else {
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
          jsonrpc: '2.0',
          id: msg.id,
          error: { code: -32601, message: 'Method not found' },
        }))
        return
      }
      res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
        jsonrpc: '2.0',
        id: msg.id,
        result,
      }))
    } catch (err) {
      log(`persona: opencode mcp request failed: ${err?.message ?? err}`)
      if (!res.headersSent) {
        if (reqId !== undefined) {
          res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({
            jsonrpc: '2.0',
            id: reqId,
            error: { code: -32603, message: 'Persona tool request failed' },
          }))
        } else {
          res.writeHead(500, { 'Content-Type': 'application/json' }).end(JSON.stringify({ error: 'Persona tool request failed' }))
        }
      } else {
        res.end()
      }
    }
  })

  async function ensureListening() {
    if (closed) throw new Error('MCP proxy closed')
    starting ??= new Promise((resolve, reject) => {
      let settled = false
      const settle = (fn, value) => {
        if (settled) return
        settled = true
        abortStarting = undefined
        fn(value)
      }
      const onError = (err) => {
        server.off('listening', onListening)
        if (!settled) starting = undefined
        settle(reject, closed ? new Error('MCP proxy closed') : err)
      }
      const onListening = () => {
        server.off('error', onError)
        server.unref?.()
        if (closed) {
          try { server.closeAllConnections?.() } catch {}
          try { server.close() } catch {}
          settle(reject, new Error('MCP proxy closed'))
          return
        }
        settle(resolve)
      }
      abortStarting = () => {
        starting = undefined
        settle(reject, new Error('MCP proxy closed'))
      }
      server.once('error', onError)
      server.once('listening', onListening)
      server.listen(0, '127.0.0.1')
    })
    await starting
    if (closed) throw new Error('MCP proxy closed')
    const addr = server.address()
    if (!addr || typeof addr === 'string') throw new Error('MCP proxy closed')
    return addr.port
  }

  function makeEndpoint(port, pathname) {
    return {
      url: `http://127.0.0.1:${port}${pathname}`,
      headers: [{ name: 'Authorization', value: `Bearer ${token}` }],
      headersObject: { Authorization: `Bearer ${token}` },
    }
  }

  return {
    async allocate(initial = {}) {
      const port = await ensureListening()
      const pathname = `/mcp/${randomUUID()}`
      const binding = { ...initial, session: initial.session ?? null }
      routes.set(pathname, binding)
      const ep = makeEndpoint(port, pathname)
      return {
        ...ep,
        path: pathname,
        acpServer: { type: 'http', name: 'persona', url: ep.url, headers: ep.headers },
        remoteConfig: { type: 'remote', url: ep.url, headers: ep.headersObject },
        bind(session) {
          binding.session = session
          if (session?.id) binding.sessionId = session.id
          if (typeof session?.assistant === 'boolean') binding.assistant = session.assistant
        },
        release() {
          if (routes.get(pathname) === binding) routes.delete(pathname)
        },
      }
    },

    async forSession(session) {
      const port = await ensureListening()
      const key = encodeURIComponent(String(session?.id || randomUUID()))
      const pathname = `/mcp/session/${key}`
      const binding = { session, sessionId: session?.id || '', assistant: Boolean(session?.assistant) }
      routes.set(pathname, binding)
      const ep = makeEndpoint(port, pathname)
      return {
        ...ep,
        path: pathname,
        acpServer: { type: 'http', name: 'persona', url: ep.url, headers: ep.headers },
        remoteConfig: { type: 'remote', url: ep.url, headers: ep.headersObject },
        release() {
          if (routes.get(pathname) === binding) routes.delete(pathname)
        },
      }
    },

    stop() {
      closed = true
      routes.clear()
      abortStarting?.()
      try { server.closeAllConnections?.() } catch {}
      try { server.close() } catch {}
    },
  }
}
