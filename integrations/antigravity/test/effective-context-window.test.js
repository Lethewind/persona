import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until as waitUntil } from '../../runtime-sdk/testing/fake-node.js'
import { createDesktopRuntime } from '../lib/desktop.js'
import { createAgyRuntime } from '../lib/runtime.js'
import {
  createSummaryStateStore,
  parseGenMetadataContext,
  resolveEffectiveContextWindow,
} from '../lib/summary-db.js'

const FAKE_ACP = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'

function encodeVarint(n) {
  let v = BigInt(n)
  if (v < 0n) v = BigInt.asUintN(64, v)
  const out = []
  do {
    let b = Number(v & 0x7fn)
    v >>= 7n
    if (v > 0n) b |= 0x80
    out.push(b)
  } while (v > 0n)
  return Buffer.from(out)
}

function pbVarint(field, n) {
  return Buffer.concat([encodeVarint((field << 3) | 0), encodeVarint(n)])
}

function pbBytes(field, payload) {
  const buf = typeof payload === 'string' ? Buffer.from(payload, 'utf8') : Buffer.from(payload)
  return Buffer.concat([encodeVarint((field << 3) | 2), encodeVarint(buf.length), buf])
}

// Mirrors agy's conversations/<uuid>.db gen_metadata.data protobuf layout:
//   field 1 (response) -> field 9 (context_window_usage) -> field 10 (context_window_metadata) -> field 4 (max_context_tokens)
//   field 1 (response) -> field 19 (base model ID)
//   field 3 (request)  -> field 28 (full model ID)
function encodeGenMetadata({ maxContextTokens = 512000, usedTokens = 142000, model = 'gemini-4-neon', requestModel = 'gemini-4-neon-high', includeNegOne = true } = {}) {
  const ctxMetaParts = []
  if (usedTokens > 0) ctxMetaParts.push(pbVarint(1, usedTokens))
  if (maxContextTokens > 0) ctxMetaParts.push(pbVarint(4, maxContextTokens))
  const ctxUsageParts = []
  if (includeNegOne) ctxUsageParts.push(pbVarint(2, -1n))
  ctxUsageParts.push(pbBytes(10, Buffer.concat(ctxMetaParts)))
  const respParts = [pbBytes(9, Buffer.concat(ctxUsageParts))]
  if (model) respParts.push(pbBytes(19, model))
  const top = [pbBytes(1, Buffer.concat(respParts))]
  if (requestModel) top.push(pbBytes(3, pbBytes(28, requestModel)))
  return Buffer.concat(top)
}

function writeConversationDb(agyDir, rawId, rows, { wal = true } = {}) {
  const convDir = join(agyDir, 'conversations')
  mkdirSync(convDir, { recursive: true })
  const dbPath = join(convDir, `${rawId}.db`)
  const db = new DatabaseSync(dbPath)
  try {
    if (wal) db.exec('PRAGMA journal_mode = WAL')
    db.exec('CREATE TABLE IF NOT EXISTS gen_metadata (idx INTEGER PRIMARY KEY, data BLOB, size INTEGER NOT NULL DEFAULT 0)')
    const ins = db.prepare('INSERT OR REPLACE INTO gen_metadata (idx, data, size) VALUES (?, ?, ?)')
    for (const [idx, blob] of rows) ins.run(idx, blob, blob.length)
  } finally {
    db.close()
  }
  return dbPath
}

test('parseGenMetadataContext extracts max_context_tokens and models, including 10-byte negative varints and response-only rows', () => {
  const full = encodeGenMetadata({ maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' })
  assert.deepEqual(parseGenMetadataContext(full), {
    maxContextTokens: 512000,
    model: 'gemini-4-neon',
    requestModel: 'gemini-4-neon-high',
  })

  // Some turns omit field 3 (request) and only carry field 1 (response) with base model ID.
  const responseOnly = encodeGenMetadata({ maxContextTokens: 512000, model: 'gemini-helium', requestModel: '' })
  assert.deepEqual(parseGenMetadataContext(responseOnly), {
    maxContextTokens: 512000,
    model: 'gemini-helium',
    requestModel: '',
  })

  // Malformed, truncated, empty, or out-of-range values return undefined cleanly.
  assert.equal(parseGenMetadataContext(undefined), undefined)
  assert.equal(parseGenMetadataContext(Buffer.alloc(0)), undefined)
  assert.equal(parseGenMetadataContext(Buffer.from([0xff, 0xff, 0xff])), undefined)
  assert.equal(parseGenMetadataContext(encodeGenMetadata({ maxContextTokens: 100 })), undefined)
})

test('resolveEffectiveContextWindow clamps mismatched ACP catalog limits, protects model switches, and stays upstream-compatible', () => {
  const neonMeta = { maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' }

  // Active Neon session: ACP reports nominal 1,048,576, backend gen_metadata enforces 512,000.
  assert.equal(resolveEffectiveContextWindow(1048576, neonMeta, 'gemini-4-neon-high', 'gemini-4-neon-high'), 512000)

  // Effort change within the same model family still matches.
  assert.equal(resolveEffectiveContextWindow(1048576, neonMeta, 'gemini-4-neon-xhigh', 'gemini-4-neon-high'), 512000)

  // Model switched to Claude before Claude has generated a turn: stale Gemini metadata must NOT clamp Claude 1M.
  assert.equal(resolveEffectiveContextWindow(1000000, neonMeta, 'claude-opus-5-5-high', 'gemini-4-neon-high'), 1000000)

  // Orchestrator matches against the answering model in transcript usage.
  assert.equal(resolveEffectiveContextWindow(1048576, neonMeta, 'gemini-pro-orchestrator-neon', 'gemini-4-neon-high'), 512000)

  // Offline session with no ACP reported window adopts the recorded effective window.
  assert.equal(resolveEffectiveContextWindow(0, neonMeta, undefined, 'gemini-4-neon-high'), 512000)

  // Upstream compatibility: when agy fixes #2506 (ACP reports 512,000) or raises effective capacity to 1M.
  assert.equal(resolveEffectiveContextWindow(512000, neonMeta, 'gemini-4-neon-high', 'gemini-4-neon-high'), 512000)
  const expandedMeta = { maxContextTokens: 1048576, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' }
  assert.equal(resolveEffectiveContextWindow(1048576, expandedMeta, 'gemini-4-neon-high', 'gemini-4-neon-high'), 1048576)

  // Schema drift / missing metadata falls back seamlessly to ACP reported window.
  assert.equal(resolveEffectiveContextWindow(1048576, undefined, 'gemini-4-neon-high', 'gemini-4-neon-high'), 1048576)
})

test('SummaryStateStore.contextMeta reads latest gen_metadata, caches across polls, tracks WAL updates, and rejects symlinks / non-UUIDs', () => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-ctx-meta-'))
  try {
    const dbPath = writeConversationDb(dir, RAW, [
      [1, encodeGenMetadata({ maxContextTokens: 256000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-medium' })],
      [2, encodeGenMetadata({ maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' })],
    ])
    const store = createSummaryStateStore(join(dir, 'conversation_summaries.db'))
    try {
      const first = store.contextMeta(RAW)
      assert.deepEqual(first, { maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' })
      assert.equal(store.stats.contextReads, 1)

      // Repeated lookups on unchanged (.db, .db-wal) hit cache with zero SQLite opens.
      assert.equal(store.contextMeta(RAW), first)
      assert.equal(store.stats.contextReads, 1)

      // A WAL write adds a newer gen_metadata row (e.g. switched to Claude 1M) and invalidates cache.
      const writer = new DatabaseSync(dbPath)
      try {
        writer.exec('PRAGMA journal_mode = WAL')
        const claudeBlob = encodeGenMetadata({ maxContextTokens: 1000000, model: 'claude-opus-5-5', requestModel: 'claude-opus-5-5-high' })
        writer.prepare('INSERT INTO gen_metadata (idx, data, size) VALUES (?, ?, ?)').run(3, claudeBlob, claudeBlob.length)
        const updated = store.contextMeta(RAW)
        assert.deepEqual(updated, { maxContextTokens: 1000000, model: 'claude-opus-5-5', requestModel: 'claude-opus-5-5-high' })
        assert.equal(store.stats.contextReads, 2)
      } finally {
        writer.close()
      }

      // Non-UUID / path traversal inputs are rejected immediately.
      assert.equal(store.contextMeta('../escape'), undefined)
      assert.equal(store.contextMeta('not-a-uuid'), undefined)

      // Symlinked DB files are never opened.
      const linkId = '22222222-3333-4444-8555-666666666666'
      symlinkSync(dbPath, join(dir, 'conversations', `${linkId}.db`))
      assert.equal(store.contextMeta(linkId), undefined)

      // Missing gen_metadata table is cached for the file stamp so polls do not keep reopening.
      const emptyId = '33333333-4444-4555-8666-777777777777'
      const emptyDb = new DatabaseSync(join(dir, 'conversations', `${emptyId}.db`))
      emptyDb.exec('CREATE TABLE other (id INTEGER PRIMARY KEY)')
      emptyDb.close()
      const readsBefore = store.stats.contextReads
      assert.equal(store.contextMeta(emptyId), undefined)
      assert.equal(store.stats.contextReads, readsBefore + 1)
      assert.equal(store.contextMeta(emptyId), undefined)
      assert.equal(store.stats.contextReads, readsBefore + 1)

      // invalidate(rawId) forces a fresh read.
      store.invalidate(RAW)
      const readsBeforeInv = store.stats.contextReads
      assert.equal(store.contextMeta(RAW)?.maxContextTokens, 1000000)
      assert.equal(store.stats.contextReads, readsBeforeInv + 1)
    } finally {
      store.close()
    }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('CLI runtime applies effective 512K window from gen_metadata when ACP reports nominal 1M and respects model switches', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-rt-eff-ctx-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const logsDir = join(dir, 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 1,
    source: 'MODEL',
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    created_at: new Date().toISOString(),
    content: 'Done.',
    model: 'gemini-4-neon-high',
    input_tokens: 140000,
    cache_read_tokens: 20000,
    output_tokens: 200,
  }) + '\n')
  writeConversationDb(dir, RAW, [
    [1, encodeGenMetadata({ maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' })],
  ])

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyDir: dir,
    socketPath: node.path,
    home: dir,
    refreshMs: 0,
    watchPollMs: 50,
  })
  t.after(() => runtime.stop())
  await runtime.start()

  await waitUntil('offline session listed with effective 512K window', () => {
    const row = node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === `agy-${RAW}`)
    return row?.context_window === 512000 ? row : null
  })
  const offlineRow = node.last('runtime.sessions').sessions.find((s) => s.session_id === `agy-${RAW}`)
  assert.equal(offlineRow.context_tokens, 160000)
  assert.equal(offlineRow.context_window, 512000)
})

test('CLI runtime clamps live ACP usage_update 1048576 to 512000 on Gemini and un-clamps to 1000000 after switching to Claude', { timeout: 30_000 }, async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-live-eff-ctx-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const updatesPath = join(dir, 'updates.jsonl')
  writeFileSync(updatesPath, '')
  writeFileSync(join(dir, 'calls.jsonl'), '')
  const binary = join(dir, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE_ACP}' '${dir}' "$@"\n`)
  chmodSync(binary, 0o700)

  const agyDir = join(dir, 'config')
  const logsDir = join(agyDir, 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 1,
    source: 'MODEL',
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    created_at: new Date().toISOString(),
    content: 'Initial reply.',
    model: 'gemini-4-neon-high',
    input_tokens: 140000,
    cache_read_tokens: 10000,
    output_tokens: 200,
  }) + '\n')
  writeConversationDb(agyDir, RAW, [
    [1, encodeGenMetadata({ maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' })],
  ])

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    agyBin: binary,
    agyDir,
    home: dir,
    socketPath: node.path,
    exportPollMs: 40,
    log: () => {},
  })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  await node.peer.call('session.start', { cwd: dir, model: 'gemini-4-neon-high' })
  // ACP emits the nominal 1,048,576 catalog limit (google-antigravity/antigravity-cli#2506).
  appendFileSync(updatesPath, JSON.stringify({ sessionUpdate: 'usage_update', used: 150000, size: 1048576 }) + '\n')

  await waitUntil('live session clamps nominal 1048576 to effective 512000', () => {
    const row = node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === `agy-${RAW}`)
    return row?.agy_acp_active && row.context_window === 512000 ? row : null
  })

  // Switching to Claude 5.5 emits usage_update.size = 1000000 before Claude writes a gen_metadata row;
  // stale Gemini gen_metadata must NOT clamp Claude down to 512000.
  await node.peer.call('session.modes', { session_id: `agy-${RAW}`, model: 'claude-opus-5-5-high' })
  appendFileSync(updatesPath, JSON.stringify({ sessionUpdate: 'usage_update', used: 150000, size: 1000000 }) + '\n')

  await waitUntil('switched Claude session reports 1000000 without stale Gemini clamp', () => {
    const row = node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === `agy-${RAW}`)
    return row?.model === 'claude-opus-5-5-high' && row.context_window === 1000000 ? row : null
  })
})

test('Desktop runtime applies effective 512K window from local conversations/<id>.db when transcript omits context_window', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'desktop-agy-eff-ctx-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const logsDir = join(dir, 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logsDir, { recursive: true })
  writeFileSync(join(logsDir, 'transcript.jsonl'), JSON.stringify({
    step_index: 1,
    source: 'MODEL',
    type: 'PLANNER_RESPONSE',
    status: 'DONE',
    created_at: new Date().toISOString(),
    content: 'Desktop answer.',
    model: 'gemini-4-neon-high',
    input_tokens: 100000,
    cache_read_tokens: 50000,
    output_tokens: 150,
  }) + '\n')
  writeConversationDb(dir, RAW, [
    [1, encodeGenMetadata({ maxContextTokens: 512000, model: 'gemini-4-neon', requestModel: 'gemini-4-neon-high' })],
  ])

  const node = await startFakeNode(t)
  const runtime = createDesktopRuntime({
    dir,
    socketPath: node.path,
    refreshMs: 0,
    workingPollMs: 50,
    pollMs: 50,
    discover: async () => ({}),
    call: async (_, method) => {
      if (method === 'GetAllCascadeTrajectories') {
        return {
          trajectorySummaries: {
            [RAW]: {
              trajectoryId: 'traj-1',
              lastModifiedTime: new Date().toISOString(),
              status: 'CASCADE_RUN_STATUS_IDLE',
            },
          },
        }
      }
      return {}
    },
  })
  t.after(() => runtime.stop())
  await runtime.start()

  await waitUntil('desktop session listed with effective 512K window', () => {
    const row = node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === `desktop-agy-${RAW}`)
    return row?.context_window === 512000 ? row : null
  })
  const row = node.last('runtime.sessions').sessions.find((s) => s.session_id === `desktop-agy-${RAW}`)
  assert.equal(row.context_tokens, 150000)
  assert.equal(row.context_window, 512000)
})
