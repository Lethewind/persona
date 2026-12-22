import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { DatabaseSync } from 'node:sqlite'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeCompanion } from '../lib/companion.js'

function emptyV1Db() {
  const db = new DatabaseSync(':memory:')
  db.exec(`
    create table session (id text primary key, parent_id text, directory text not null, title text, model text, revert text, time_created integer not null, time_updated integer not null, time_archived integer);
    create table message (id text primary key, session_id text not null, time_created integer not null, time_updated integer not null, data text not null);
    create table part (id text primary key, message_id text not null, session_id text not null, time_created integer not null, time_updated integer not null, data text not null);
  `)
  return { openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }) }
}

class FakeAcpClient extends EventEmitter {
  constructor() {
    super()
    this.generation = 1
    this.pid = 0
    this.busy = false
    this.loadedSessions = new Set()
    this.nextId = 1
    this.onPermissionRequest = null
    this.onPrompt = null
  }
  async ensureStarted() {
    if (!this.pid) {
      this.pid = 41000 + this.generation
      this.generation++
    }
    return { agentCapabilities: { loadSession: true, mcpCapabilities: { http: true } } }
  }
  async stopChild() { this.pid = 0; this.loadedSessions.clear() }
  async newSession() {
    const sessionId = `ses_tu_${this.nextId++}`
    this.loadedSessions.add(sessionId)
    return {
      sessionId,
      configOptions: [
        { id: 'mode', category: 'mode', currentValue: 'build', options: [{ value: 'build' }, { value: 'plan' }] },
        { id: 'model', category: 'model', currentValue: 'openai/gpt-5', options: [{ value: 'openai/gpt-5', name: 'GPT-5' }] },
      ],
    }
  }
  async prompt(sessionId, blocks) { return this.onPrompt(sessionId, blocks, this) }
  cancel() {}
  async closeSession(sessionId) { this.loadedSessions.delete(sessionId) }
  async stop() { this.loadedSessions.clear() }
}

test('live ACP tool_call_update preserves tool_input on empty rawInput and refines tool_name and normalized input on late kind/rawInput', async (t) => {
  const n = await startFakeNode(t)
  const acp = new FakeAcpClient()
  const companion = createOpencodeCompanion({
    socketPath: n.path,
    retryMs: 20,
    pushDelayMs: 5,
    openDb: emptyV1Db().openDb,
    acp,
    discoverModels: async () => [],
  })
  t.after(() => companion.stop())

  acp.onPrompt = async (sessionId, _blocks, client) => {
    const update = (event) => client.emit('update', { sessionId, update: event })

    // 1. Initial tool_call has full rawInput; completion update sends empty rawInput: {} which must not wipe tool_input.
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_keep_input', kind: 'execute', title: 'bash', rawInput: { command: 'npm test' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_keep_input', status: 'in_progress', rawInput: {} })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_keep_input', status: 'completed', rawInput: [], rawOutput: { output: 'pass' } })

    // 2. Initial tool_call starts as kind='edit' with empty rawInput; later update supplies Write payload (content, no oldString).
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_write_late', kind: 'edit', title: 'Updating file', rawInput: {} })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_write_late', status: 'in_progress', rawInput: { filePath: '/w/app/hello.txt', content: 'hello world' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_write_late', status: 'completed', rawInput: {}, rawOutput: { output: 'wrote file' } })

    // 3. Initial tool_call omits kind and rawInput; later update provides kind='edit' + camelCase edit fields.
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_late_kind', rawInput: {} })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_late_kind', kind: 'edit', rawInput: { filePath: '/w/app/a.js', oldString: 'old', newString: 'new' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_late_kind', status: 'completed', rawOutput: { output: 'edited' } })

    // 4. Initial tool_call has known tool from title; completion summary title must not downgrade tool_name.
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_title_keep', title: 'grep', rawInput: { pattern: 'needle' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_title_keep', status: 'completed', title: 'Found 3 matches', rawOutput: { output: '3 matches' } })

    // 5. WebSearch tool_call followed by late kind='search' must stay WebSearch and preserve query.
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_websearch_late_kind', title: 'WebSearch', rawInput: { query: 'persona runtime contract' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_websearch_late_kind', kind: 'search', status: 'in_progress' })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_websearch_late_kind', status: 'completed', rawInput: {}, rawOutput: { output: 'docs' } })

    // 6. Single-frame or late-input kind='search' with WebSearch title or query-only payload maps to WebSearch.
    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_websearch_late_input', kind: 'search', title: 'WebSearch', rawInput: {} })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_websearch_late_input', rawInput: { query: 'latest release' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_websearch_late_input', status: 'completed', rawOutput: { output: 'v1' } })

    update({ sessionUpdate: 'tool_call', toolCallId: 'tc_websearch_query_kind', kind: 'search', title: 'Searching web', rawInput: { query: 'node 24' } })
    update({ sessionUpdate: 'tool_call_update', toolCallId: 'tc_websearch_query_kind', status: 'completed', rawOutput: { output: 'ok' } })

    update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'All done.' } })
    return { stopReason: 'end_turn' }
  }

  await companion.start()
  await n.ready
  const { session } = await n.peer.call('session.start', { cwd: '/w/app', prompt: 'run tools' })
  const sid = session.session_id
  await until('turn finished', () => n.last('runtime.sessions')?.sessions?.find((s) => s.session_id === sid)?.status === 'done')

  const pg = await n.peer.call('session.items', { session_id: sid, limit: 30 })
  const uses = new Map(pg.items.filter((i) => i.kind === 'tool_use').map((i) => [i.tool_use_id, i]))

  assert.equal(uses.get('tc_keep_input')?.tool_name, 'Bash')
  assert.deepEqual(uses.get('tc_keep_input')?.tool_input, { command: 'npm test' })

  assert.equal(uses.get('tc_write_late')?.tool_name, 'Write')
  assert.deepEqual(uses.get('tc_write_late')?.tool_input, { file_path: '/w/app/hello.txt', content: 'hello world' })

  assert.equal(uses.get('tc_late_kind')?.tool_name, 'Edit')
  assert.deepEqual(uses.get('tc_late_kind')?.tool_input, { file_path: '/w/app/a.js', old_string: 'old', new_string: 'new' })

  assert.equal(uses.get('tc_title_keep')?.tool_name, 'Grep')
  assert.deepEqual(uses.get('tc_title_keep')?.tool_input, { pattern: 'needle' })

  assert.equal(uses.get('tc_websearch_late_kind')?.tool_name, 'WebSearch')
  assert.deepEqual(uses.get('tc_websearch_late_kind')?.tool_input, { query: 'persona runtime contract' })

  assert.equal(uses.get('tc_websearch_late_input')?.tool_name, 'WebSearch')
  assert.deepEqual(uses.get('tc_websearch_late_input')?.tool_input, { query: 'latest release' })

  assert.equal(uses.get('tc_websearch_query_kind')?.tool_name, 'WebSearch')
  assert.deepEqual(uses.get('tc_websearch_query_kind')?.tool_input, { query: 'node 24' })
})
