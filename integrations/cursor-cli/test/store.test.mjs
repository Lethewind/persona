import assert from 'node:assert/strict'
import { appendFile, mkdir, mkdtemp, realpath, rm, utimes, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { cursorStore } from '../store.mjs'

const cli = '11111111-1111-4111-8111-111111111111'
const editor = '22222222-2222-4222-8222-222222222222'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } })

test('discovers only CLI sessions and reads new records without moving old IDs', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-test-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)
  await store.refresh()
  assert.deepEqual(store.rows(), [])

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  await writeFile(join(transcripts, editor + '.jsonl'), line('user', 'editor only') + '\n')
  const file = join(transcripts, cli, cli + '.jsonl')
  const wrapped = '<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\nCLI prompt\n</user_query>'
  await writeFile(file, line('user', wrapped) + '\n')
  assert.equal(await store.refresh(), true)
  const [row] = store.rows()
  assert.equal(store.rows().length, 1)
  assert.equal(row.title, 'CLI prompt')
  assert.equal(row.cwd, root)
  assert.equal(row.status, 'unknown')
  assert.ok(Number.isSafeInteger(row.rev))
  const params = { session_id: row.session_id, limit: 10 }
  const initial = await store.items(params)
  assert.equal(initial.to_seq, 1)
  assert.deepEqual(initial.items.map(item => item.text), ['CLI prompt'])
  assert.equal(initial.items[0].ts, '2026-12-02T09:47:00.000Z')

  await appendFile(file, line('assistant', 'completed answer'))
  assert.equal(await store.refresh(), true)
  assert.equal((await store.items(params)).to_seq, 1)
  await appendFile(file, '\n')
  await store.refresh()
  const delta = await store.items({ ...params, after_seq: 1 })
  assert.equal(delta.history, initial.history)
  assert.equal(delta.from_seq, 1)
  assert.equal(delta.to_seq, 2)
  assert.deepEqual(delta.items.map(item => item.text), ['completed answer'])
  // A record without any timestamp field now keeps the transcript file's stable mtime instead of omitting ts.
  assert.ok(Number.isFinite(Date.parse(delta.items[0].ts)), 'appended record carries a valid fallback ts')

  await writeFile(file, line('user', 'replacement') + '\n')
  await store.refresh()
  const replaced = await store.items(params)
  assert.notEqual(replaced.history, initial.history)
  assert.equal(replaced.to_seq, 1)
  assert.deepEqual(replaced.items.map(item => item.text), ['replacement'])

  await rm(file)
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
  await assert.rejects(store.items(params), { code: 'not_found' })
})

test('read reflects appended and deleted transcripts between inventory refreshes', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-live-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  const file = join(transcripts, cli, cli + '.jsonl')
  await writeFile(file, line('user', 'first prompt') + '\n')
  assert.equal(await store.refresh(), true)

  const [row] = store.rows()
  const params = { session_id: row.session_id, limit: 10 }
  const first = await store.items(params)
  assert.equal(first.to_seq, 1)
  assert.deepEqual(first.items.map(item => item.text), ['first prompt'])

  // Append a committed record without running store.refresh().
  await appendFile(file, line('assistant', 'live reply') + '\n')
  const second = await store.items(params)
  assert.equal(second.history, first.history)
  assert.equal(second.to_seq, 2)
  assert.deepEqual(second.items.map(item => item.text), ['first prompt', 'live reply'])
  // Subsequent read at the same live revision reuses the cached snapshot object.
  assert.equal(await store.read(row.session_id), await store.read(row.session_id))
  // Background refresh still observes the catalog fileRev change for row metadata.
  assert.equal(await store.refresh(), true)

  // Deleting the transcript before the next refresh immediately rejects with not_found.
  await rm(file)
  await assert.rejects(store.items(params), { code: 'not_found' })
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
})

test('item timestamps follow the real-record chain and fall back to the file mtime', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-ts-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))

  const dir = join(root, 'projects', 'project', 'agent-transcripts', cli)
  await mkdir(dir, { recursive: true })
  const file = join(dir, cli + '.jsonl')
  const fixedMtime = new Date('2026-03-04T05:06:07.000Z')
  const records = [
    { role: 'user', timestamp: '2026-01-02T03:04:05.000Z', message: { content: [{ type: 'text', text: 'iso timestamp wins' }] } },
    { role: 'assistant', ts: 1704164645, message: { content: [{ type: 'text', text: 'seconds timestamp' }] } },
    { role: 'user', created_at: '2026-05-06T07:08:09.000Z', message: { content: [{ type: 'text', text: 'created at fallback' }] } },
    { role: 'assistant', message: { content: [{ type: 'text', text: 'no timestamp fields' }] } },
  ]
  await writeFile(file, records.map(record => JSON.stringify(record)).join('\n') + '\n')
  await utimes(file, fixedMtime, fixedMtime)
  assert.equal(await store.refresh(), true)

  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 50 })
  assert.equal(page.items.length, 4)
  assert.equal(page.items[0].ts, '2026-01-02T03:04:05.000Z')
  assert.equal(page.items[1].ts, new Date(1704164645 * 1000).toISOString())
  assert.equal(page.items[2].ts, '2026-05-06T07:08:09.000Z')
  // The record with no persisted time uses the transcript file's stable mtime, never the read clock.
  assert.equal(page.items[3].ts, fixedMtime.toISOString())
  for (const item of page.items) assert.ok(Number.isFinite(Date.parse(item.ts)), `item ${item.id} has a valid ts`)
})

test('the <timestamp> prompt envelope supplies ts when the record has none', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-envelope-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', editor)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))

  const dir = join(root, 'projects', 'project', 'agent-transcripts', editor)
  await mkdir(dir, { recursive: true })
  const file = join(dir, editor + '.jsonl')
  const wrapped = '<timestamp>Thursday, Jan 15, 2026, 10:30 AM (UTC+0)</timestamp>\n<user_query>\nenvelope time\n</user_query>'
  await writeFile(file, JSON.stringify({ role: 'user', message: { content: [{ type: 'text', text: wrapped }] } }) + '\n')
  await store.refresh()

  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 10 })
  assert.deepEqual(page.items.map(item => item.text), ['envelope time'])
  assert.equal(page.items[0].ts, '2026-01-15T10:30:00.000Z')
})

test('opt-in includeIde lists editor transcripts read-only without changing default behavior', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-ide-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(transcripts, editor + '.jsonl'), line('user', 'IDE chat') + '\n')

  const defaultStore = cursorStore(root)
  await defaultStore.refresh()
  assert.deepEqual(defaultStore.rows(), [])

  const ideStore = cursorStore(root, { includeIde: true })
  await ideStore.refresh()
  const rows = ideStore.rows()
  assert.equal(rows.length, 1)
  assert.equal(rows[0].title, 'IDE chat')
  assert.deepEqual(rows[0].capabilities, { read: true, send: false })
  assert.equal(rows[0].read_only_reason, 'cursor_ide_read_only')
})

test('resolveProjectCwd backtracks past greedy sibling prefixes and falls back to transcriptCwd on unresolved slugs', {
  skip: process.platform === 'win32',
}, async t => {
  const root = await realpath(await mkdtemp(join(tmpdir(), 'persona-cursor-cwd-')))
  t.after(() => rm(root, { recursive: true, force: true }))

  // Case 1: both <root>/foo-bar and <root>/foo/bar-baz exist.
  const wrongSibling = join(root, 'foo-bar')
  const nestedTarget = join(root, 'foo', 'bar-baz')
  const actualWorkspace = join(root, 'actual-workspace')
  await Promise.all([
    mkdir(wrongSibling, { recursive: true }),
    mkdir(nestedTarget, { recursive: true }),
    mkdir(actualWorkspace, { recursive: true }),
  ])

  const nestedSlug = nestedTarget.slice(1).replace(/[/. _]/g, '-')
  const staleSlug = join(root, 'deleted-repo').slice(1).replace(/[/. _]/g, '-')
  const nestedDir = join(root, 'projects', nestedSlug, 'agent-transcripts')
  const staleDir = join(root, 'projects', staleSlug, 'agent-transcripts')
  await Promise.all([mkdir(nestedDir, { recursive: true }), mkdir(staleDir, { recursive: true })])

  await writeFile(join(nestedDir, cli + '.jsonl'), line('user', 'nested project chat') + '\n')
  await writeFile(
    join(staleDir, editor + '.jsonl'),
    line('user', `Workspace Path: ${actualWorkspace}\nhello from moved repo`) + '\n',
  )

  const store = cursorStore(root, { includeIde: true })
  await store.refresh()
  const byId = Object.fromEntries(store.rows().map(row => [row.session_id, row]))

  assert.equal(
    byId['cursor-cli-' + cli]?.cwd,
    nestedTarget,
    'must backtrack past foo-bar sibling to resolve foo/bar-baz',
  )
  assert.equal(
    byId['cursor-cli-' + editor]?.cwd,
    actualWorkspace,
    'must not return partial ancestor directory when suffix is missing, allowing transcriptCwd fallback',
  )
})

test('refresh reports changed when meta.json finishes writing or updates without modifying the transcript', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-meta-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const workA = join(root, 'work-a')
  const workB = join(root, 'work-b')
  const chat = join(root, 'chats', 'workspace', cli)
  const transcriptDir = join(root, 'projects', 'project', 'agent-transcripts', cli)
  await Promise.all([
    mkdir(workA, { recursive: true }),
    mkdir(workB, { recursive: true }),
    mkdir(chat, { recursive: true }),
    mkdir(transcriptDir, { recursive: true }),
  ])
  await writeFile(join(chat, 'store.db'), '')
  // Simulate Cursor replacing meta.json mid-write while the transcript already exists.
  await writeFile(join(chat, 'meta.json'), '{"cwd":')
  await writeFile(join(transcriptDir, cli + '.jsonl'), line('user', 'cli session') + '\n')

  const store = cursorStore(root, { includeIde: true })
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows()[0]?.read_only_reason, 'cursor_ide_read_only')

  // Once meta.json finishes writing, refresh() must report changed even though the transcript fileRev did not change.
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: workA, hasConversation: true, createdAtMs: 1_700_000_000_000 }))
  assert.equal(await store.refresh(), true, 'transition from cursor_ide_read_only to writable CLI session must mark catalog changed')
  assert.equal(store.rows()[0]?.read_only_reason, undefined)
  assert.equal(store.rows()[0]?.cwd, workA)
  assert.equal(store.rows()[0]?.started_at, new Date(1_700_000_000_000).toISOString())

  // An unchanged rescan must still report false.
  assert.equal(await store.refresh(), false)

  // Updating meta.json metadata (cwd) without touching the transcript must also report changed.
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: workB, hasConversation: true, createdAtMs: 1_700_000_000_000 }))
  assert.equal(await store.refresh(), true, 'updated meta.json cwd must mark catalog changed')
  assert.equal(store.rows()[0]?.cwd, workB)
})

test('includeIde projects assistant tool_use blocks with proto.Item tool_name, tool_input, and tool_use_id', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-tools-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })
  const records = [
    { role: 'user', message: { content: [{ type: 'text', text: 'check app.ts' }] } },
    {
      role: 'assistant',
      timestamp: '2026-04-01T12:00:00.000Z',
      message: {
        content: [
          { type: 'tool_use', id: 'toolu_read_1', name: 'read', input: { file_path: '/work/app.ts' } },
          { type: 'tool_use', name: 'bash', input: ['not-a-plain-object'] },
          { type: 'text', text: 'looks good' },
        ],
      },
    },
  ]
  await writeFile(join(transcripts, editor + '.jsonl'), records.map(r => JSON.stringify(r)).join('\n') + '\n')

  const store = cursorStore(root, { includeIde: true })
  await store.refresh()
  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 20 })
  const toolItems = page.items.filter(item => item.kind === 'tool_use')

  assert.equal(toolItems.length, 2)
  assert.equal(toolItems[0].tool_name, 'Read')
  assert.deepEqual(toolItems[0].tool_input, { file_path: '/work/app.ts' })
  assert.equal(toolItems[0].tool_use_id, 'toolu_read_1')
  assert.equal('name' in toolItems[0], false)
  assert.equal('input' in toolItems[0], false)

  assert.equal(toolItems[1].tool_name, 'Bash')
  assert.equal(toolItems[1].tool_input, undefined)
  assert.equal(toolItems[1].tool_use_id, undefined)
  assert.equal('name' in toolItems[1], false)
  assert.equal('input' in toolItems[1], false)
})
