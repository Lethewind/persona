import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const harmonyRoot = path.resolve(__dirname, '..');
const etsRoot = path.join(harmonyRoot, 'entry', 'src', 'main', 'ets');

function readEts(relPath) {
  return fs.readFileSync(path.join(etsRoot, relPath), 'utf8');
}

function extractMethod(source, signatureRegex, label) {
  const match = signatureRegex.exec(source);
  assert.ok(match, `missing method: ${label}`);
  const start = match.index;
  const openBrace = source.indexOf('{', start);
  let depth = 1;
  let quote = '';
  let escape = false;
  let i = openBrace + 1;
  for (; i < source.length && depth > 0; i++) {
    const ch = source[i];
    if (quote) {
      if (escape) escape = false;
      else if (ch === '\\') escape = true;
      else if (ch === quote) quote = '';
    } else if (ch === '"' || ch === "'" || ch === '`') {
      quote = ch;
    } else if (ch === '{') {
      depth++;
    } else if (ch === '}') {
      depth--;
    }
  }
  return source.slice(start, i);
}

const {
  BoundedLruMap,
  CODE_BLOCK_CACHE_LIMIT,
  COMPUTER_STATUS_CACHE_LIMIT,
  DEFAULT_MARKDOWN_DOC_MAX_CHARS,
  DEFAULT_MARKDOWN_DOC_MAX_ENTRIES,
  DEFAULT_RENDER_CACHE_MAX_BYTES,
  DEFAULT_RENDER_RAW_BYTES_MAX_BYTES,
  DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES,
  EXPANDED_ATTACHMENTS_CACHE_LIMIT,
  MESSAGE_METADATA_CACHE_LIMIT,
  clampActivePaneCount,
  planMemoryTrim,
  resolveActivePaneCountForMorph,
  resolveListCachedCount,
  resolveMemoryPressureTier
} = await import('../entry/src/main/ets/core/RuntimeMemoryBudget.ts');

const {
  MarkdownRenderMemoryCache,
  normalizedRenderByteCost,
  renderCacheKey
} = await import('../entry/src/main/ets/core/MarkdownRenderCache.ts');
const { ConversationMarkdownCache, parseMarkdown } = await import('../entry/src/main/ets/core/Markdown.ts');
const { rewriteMathMarkdown } = await import('../entry/src/main/ets/core/MathMarkdown.ts');
const reviewPagesCore = await import('../entry/src/main/ets/core/ReviewMarkdownPages.ts');
const { MAX_REVIEW_ASSETS, parseReviewDetailResponse, rewriteReviewMarkdownAssets } = await import('../entry/src/main/ets/core/ReviewShares.ts');
const { filterCoreTaskSummaries } = await import('../entry/src/main/ets/core/TasksKernel.ts');

test('RuntimeMemoryBudget resolves morph pane counts, pressure tiers, 4x3x2 trim plans, and adaptive cachedCount', () => {
  assert.equal(resolveActivePaneCountForMorph('slab'), 1);
  assert.equal(resolveActivePaneCountForMorph('dual_unfolded'), 2);
  assert.equal(resolveActivePaneCountForMorph('hover_flex'), 2);
  assert.equal(resolveActivePaneCountForMorph('tri_fold'), 3);

  assert.equal(clampActivePaneCount(0), 1);
  assert.equal(clampActivePaneCount(-5), 1);
  assert.equal(clampActivePaneCount(2.9), 2);
  assert.equal(clampActivePaneCount(9), 3);
  assert.equal(clampActivePaneCount(Number.NaN), 1);

  assert.equal(resolveMemoryPressureTier(-1), 'normal');
  assert.equal(resolveMemoryPressureTier(0), 'moderate');
  assert.equal(resolveMemoryPressureTier(1), 'low');
  assert.equal(resolveMemoryPressureTier(2), 'critical');
  assert.equal(resolveMemoryPressureTier(9), 'critical');
  assert.equal(resolveMemoryPressureTier(Number.NaN), 'moderate');
  assert.equal(resolveMemoryPressureTier(Number.POSITIVE_INFINITY), 'moderate');

  assert.equal(DEFAULT_RENDER_CACHE_MAX_BYTES, 48 * 1024 * 1024);
  assert.equal(DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES, 96);
  assert.equal(DEFAULT_RENDER_RAW_BYTES_MAX_BYTES, 16 * 1024 * 1024);
  assert.equal(DEFAULT_MARKDOWN_DOC_MAX_ENTRIES, 32);
  assert.equal(DEFAULT_MARKDOWN_DOC_MAX_CHARS, 128 * 1024);
  assert.equal(MESSAGE_METADATA_CACHE_LIMIT, 1024);
  assert.equal(COMPUTER_STATUS_CACHE_LIMIT, 64);
  assert.equal(EXPANDED_ATTACHMENTS_CACHE_LIMIT, 128);
  assert.equal(CODE_BLOCK_CACHE_LIMIT, 64);

  for (const panes of [1, 2, 3]) {
    for (const chatVisible of [true, false]) {
      const normal = planMemoryTrim(-1, panes, chatVisible);
      const moderate = planMemoryTrim(0, panes, chatVisible);
      const low = planMemoryTrim(1, panes, chatVisible);
      const critical = planMemoryTrim(2, panes, chatVisible);

      assert.equal(normal.tier, 'normal');
      assert.equal(moderate.tier, 'moderate');
      assert.equal(low.tier, 'low');
      assert.equal(critical.tier, 'critical');

      assert.ok(normal.renderCacheTargetBytes > moderate.renderCacheTargetBytes);
      assert.ok(moderate.renderCacheTargetBytes > low.renderCacheTargetBytes);
      assert.equal(critical.renderCacheTargetBytes, 0);

      assert.ok(normal.renderRawBytesMaxEntries > moderate.renderRawBytesMaxEntries);
      assert.ok(moderate.renderRawBytesMaxEntries > low.renderRawBytesMaxEntries);
      assert.equal(critical.renderRawBytesMaxEntries, 0);

      assert.ok(normal.renderRawBytesMaxBytes > moderate.renderRawBytesMaxBytes);
      assert.ok(moderate.renderRawBytesMaxBytes > low.renderRawBytesMaxBytes);
      assert.equal(critical.renderRawBytesMaxBytes, 0);

      assert.ok(normal.markdownDocMaxEntries > moderate.markdownDocMaxEntries);
      assert.ok(moderate.markdownDocMaxEntries > low.markdownDocMaxEntries);
      assert.equal(critical.markdownDocMaxEntries, 0);

      assert.equal(normal.clearComputerStatusCache, false);
      assert.equal(moderate.pruneStaleComputerStatus, true);
      assert.equal(moderate.clearComputerStatusCache, false);
      assert.equal(low.clearComputerStatusCache, true);
      assert.equal(low.pruneInactiveMessageMetadata, true);
      assert.equal(low.clearImagePreviews, !chatVisible);
      assert.equal(low.clearRenderFailures, false);
      assert.equal(low.evictNativeFiles, true);
      assert.equal(low.evictNativeModules, false);

      assert.equal(critical.clearComputerStatusCache, true);
      assert.equal(critical.pruneInactiveMessageMetadata, true);
      assert.equal(critical.clearImagePreviews, !chatVisible);
      assert.equal(critical.clearRenderFailures, true);
      assert.equal(critical.evictNativeFiles, true);
      assert.equal(critical.evictNativeModules, true);
      assert.equal(critical.expandedAttachmentsMaxEntries, chatVisible ? 16 : 0);
    }
  }

  assert.ok(planMemoryTrim(-1, 3, true).renderCacheTargetBytes < planMemoryTrim(-1, 2, true).renderCacheTargetBytes);
  assert.ok(planMemoryTrim(0, 3, true).renderRawBytesMaxEntries < planMemoryTrim(0, 2, true).renderRawBytesMaxEntries);
  assert.ok(planMemoryTrim(1, 3, true).renderRawBytesMaxBytes < planMemoryTrim(1, 2, true).renderRawBytesMaxBytes);

  const roles = ['transcript', 'agents', 'todos', 'core_tasks', 'background_activity', 'inspector'];
  for (const role of roles) {
    for (const panes of [1, 2, 3]) {
      const cNormal = resolveListCachedCount(role, panes, 'normal');
      const cMod = resolveListCachedCount(role, panes, 'moderate');
      const cLow = resolveListCachedCount(role, panes, 'low');
      const cCrit = resolveListCachedCount(role, panes, 'critical');
      assert.ok(cNormal >= cMod && cMod >= cLow && cLow >= cCrit && cCrit >= 1);
      assert.equal(cCrit, 1);
    }
    assert.ok(resolveListCachedCount(role, 1, 'normal') >= resolveListCachedCount(role, 3, 'normal'));
  }
});

test('BoundedLruMap enforces LRU, prototype safety, consistent eviction counts (F10), and re-entrancy safety (F03, F06)', () => {
  const evicted = [];
  const lru = new BoundedLruMap(3, (k, v) => {
    evicted.push(`${k}:${v}`);
    if (k === 'throw-me') throw new Error('boom');
  });

  lru.set('a', 1);
  lru.set('b', 2);
  lru.set('c', 3);
  assert.equal(lru.get('a'), 1);
  assert.equal(lru.peek('b'), 2);
  lru.set('c', 30);
  assert.equal(lru.evictedCount, 0);
  lru.set('d', 4);
  assert.equal(lru.has('b'), false);
  assert.deepEqual(evicted, ['b:2']);
  assert.equal(lru.evictedCount, 1);

  // Exception inside onEvict must not break eviction or state integrity
  lru.set('throw-me', 99); // evicts 'a', leaving ['c', 'd', 'throw-me']
  assert.equal(lru.trimToCapacity(2), 1);
  assert.equal(lru.size, 2);
  assert.ok(lru.has('throw-me'));
  assert.equal(lru.clear(), 2);
  assert.equal(lru.size, 0);
  assert.ok(evicted.includes('throw-me:99'));

  // F10: clear() / trimToCapacity(0) must increment evictedCount identically with and without onEvict
  const noCb = new BoundedLruMap(2);
  const withCb = new BoundedLruMap(2, () => {});
  noCb.set('x', 1);
  withCb.set('x', 1);
  assert.equal(noCb.trimToCapacity(0), 1);
  assert.equal(withCb.trimToCapacity(0), 1);
  assert.equal(noCb.evictedCount, withCb.evictedCount);
  assert.equal(noCb.evictedCount, 1);

  // F06: re-entrant sibling delete during pruneWhere/pruneNotIn must never emit undefined or miscount
  const pruneEvents = [];
  const pruner = new BoundedLruMap(4, (k, v) => {
    pruneEvents.push([k, v]);
    if (k === 'a') pruner.delete('b');
  });
  pruner.set('a', 1);
  pruner.set('b', 2);
  assert.equal(pruner.pruneWhere(() => true), 2);
  assert.equal(pruner.evictedCount, 2);
  assert.deepEqual(pruneEvents, [['a', 1], ['b', 2]]);

  const pruneNotEvents = [];
  const pruner2 = new BoundedLruMap(4, (k, v) => {
    pruneNotEvents.push([k, v]);
    if (k === 'k1') pruner2.delete('k2');
  });
  pruner2.set('k1', 10);
  pruner2.set('k2', 20);
  pruner2.set('keep', 30);
  assert.equal(pruner2.pruneNotIn(new Set(['keep'])), 2);
  assert.deepEqual(pruneNotEvents, [['k1', 10], ['k2', 20]]);
  assert.equal(pruner2.size, 1);

  // Predicate mutating the map during pruneWhere must remain safe
  const mutPred = new BoundedLruMap(4);
  mutPred.set('p1', 1);
  mutPred.set('p2', 2);
  assert.equal(mutPred.pruneWhere((_v, k) => {
    if (k === 'p1') mutPred.delete('p2');
    return true;
  }), 1);
  assert.equal(mutPred.size, 0);
  assert.equal(mutPred.evictedCount, 1);

  // R2-F02: pruneWhere must NOT delete a replacement value that never satisfied the predicate
  const selfReplace = new BoundedLruMap(4);
  selfReplace.set('a', 1);
  selfReplace.set('b', 2);
  assert.equal(selfReplace.pruneWhere((v, k) => {
    if (k === 'a') selfReplace.set('a', 100);
    return v < 10;
  }), 1);
  assert.equal(selfReplace.get('a'), 100);
  assert.equal(selfReplace.has('b'), false);

  const sibReplaceEvents = [];
  const sibReplace = new BoundedLruMap(4, (k, v) => sibReplaceEvents.push([k, v]));
  sibReplace.set('a', 1);
  sibReplace.set('b', 2);
  assert.equal(sibReplace.pruneWhere((v, k) => {
    if (k === 'b') sibReplace.set('a', 100);
    return v < 10;
  }), 1);
  assert.equal(sibReplace.get('a'), 100);
  assert.equal(sibReplace.has('b'), false);
  assert.deepEqual(sibReplaceEvents, [['b', 2]]);

  // Re-entrant callback inserting a different key, calling clear(), trimToCapacity(), and throwing
  let throwOnce = true;
  const reentNotes = [];
  const reent = new BoundedLruMap(2, (k, v) => {
    reentNotes.push([k, v]);
    if (throwOnce) {
      throwOnce = false;
      reent.set('other', 9);
      reent.trimToCapacity(1);
      throw new Error('after-mutate');
    }
  });
  reent.set('e1', 1);
  reent.set('e2', 2);
  reent.set('e3', 3);
  assert.ok(reent.size <= 2);
  // Subsequent notifications must still fire after callback threw
  reent.clear();
  assert.ok(reentNotes.length >= 2);

  // Prototype keys & bad capacities
  for (const badCap of [0, -1, Number.NaN]) {
    const z = new BoundedLruMap(badCap);
    assert.equal(z.capacity, 0);
    z.set('x', 1);
    assert.equal(z.size, 0);
  }
  const proto = new BoundedLruMap(4);
  proto.set('__proto__', 'p');
  proto.set('constructor', 'c');
  proto.set('toString', 't');
  assert.equal(proto.get('__proto__'), 'p');
  assert.equal(proto.get('constructor'), 'c');
  assert.equal(proto.get('toString'), 't');

  // Deterministic 2,500-entry stress (no wall-clock threshold - F11)
  const stress = new BoundedLruMap(256);
  for (let i = 0; i < 2500; i++) {
    stress.set(`k-${i}`, i);
    if (i % 3 === 0) stress.get(`k-${Math.max(0, i - 10)}`);
  }
  assert.equal(stress.size, 256);
  assert.equal(stress.evictedCount, 2500 - 256);

  // F03: subprocess-guarded non-termination regression test for reinserting onEvict
  const budgetUrl = new URL('../entry/src/main/ets/core/RuntimeMemoryBudget.ts', import.meta.url).href;
  const script = `
    import { BoundedLruMap } from ${JSON.stringify(budgetUrl)};
    let c;
    c = new BoundedLruMap(1, (k, v) => { c.set(k, v); });
    c.set('a', 1);
    c.set('b', 2);
    let t;
    t = new BoundedLruMap(2, (k, v) => { t.set(k, v); });
    t.set('x', 1);
    t.set('y', 2);
    t.trimToCapacity(1);
    console.log('TERMINATED');
  `;
  const out = execFileSync(process.execPath, ['--input-type=module', '-e', script], {
    timeout: 5000,
    encoding: 'utf8'
  });
  assert.match(out, /TERMINATED/);
});

test('MarkdownRenderMemoryCache enforces finite normalized costs (F02), hard cap (F04), empty keys (F07), and active jobs', () => {
  assert.equal(normalizedRenderByteCost(Number.NaN), 0);
  assert.equal(normalizedRenderByteCost(Number.POSITIVE_INFINITY), 0);
  assert.equal(normalizedRenderByteCost(Number.NEGATIVE_INFINITY), 0);
  assert.equal(normalizedRenderByteCost(0), 1);
  assert.equal(normalizedRenderByteCost(-5), 1);
  assert.equal(normalizedRenderByteCost(12.2), 13);

  const mem = new MarkdownRenderMemoryCache(300, 4);
  assert.equal(mem.maxByteBudget(), 300);

  const e1 = { key: 'k1', kind: 'inlineMath', widthVp: 10, heightVp: 10, byteCost: 120 };
  const e2 = { key: 'k2', kind: 'inlineMath', widthVp: 10, heightVp: 10, byteCost: 120 };
  const e3 = { key: 'k3', kind: 'displayMath', widthVp: 10, heightVp: 10, byteCost: 120 };

  assert.deepEqual(mem.storeSuccessChecked(e1), { admitted: true, evictedKeys: [] });
  assert.deepEqual(mem.storeSuccessChecked(e2), { admitted: true, evictedKeys: [] });
  assert.equal(mem.getCached('k1')?.key, 'k1');
  assert.equal(mem.peekCached('k2')?.key, 'k2'); // peek must NOT promote k2
  assert.deepEqual(mem.storeSuccessChecked(e3), { admitted: true, evictedKeys: ['k2'] });
  assert.equal(mem.byteSize(), 240);
  assert.equal(mem.entryCount(), 2);

  // F02: NaN, Infinity, -Infinity rejected without poisoning byteSize or evicting valid entries
  for (const badCost of [Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY]) {
    const res = mem.storeSuccessChecked({ key: 'bad', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: badCost });
    assert.deepEqual(res, { admitted: false, evictedKeys: [] });
    assert.equal(mem.byteSize(), 240);
    assert.equal(Number.isFinite(mem.byteSize()), true);
  }

  // F04: exact-budget admission & budget+1 rejection preserving existing entries
  const exact = new MarkdownRenderMemoryCache(300, 2);
  exact.storeSuccessChecked(e1);
  assert.deepEqual(
    exact.storeSuccessChecked({ key: 'too-big', kind: 'mermaid', widthVp: 10, heightVp: 10, byteCost: 301 }),
    { admitted: false, evictedKeys: [] }
  );
  assert.equal(exact.entryCount(), 1);
  assert.equal(exact.byteSize(), 120);
  // Replacing existing key with oversized entry removes stale key & returns it in evictedKeys
  assert.deepEqual(
    exact.storeSuccessChecked({ key: 'k1', kind: 'mermaid', widthVp: 10, heightVp: 10, byteCost: 301 }),
    { admitted: false, evictedKeys: ['k1'] }
  );
  assert.equal(exact.entryCount(), 0);
  assert.equal(exact.byteSize(), 0);
  assert.deepEqual(
    exact.storeSuccessChecked({ key: 'exact', kind: 'mermaid', widthVp: 10, heightVp: 10, byteCost: 300 }),
    { admitted: true, evictedKeys: [] }
  );
  assert.equal(exact.byteSize(), 300);

  // Replacing existing key with NaN removes stale entry & preserves finite byteSize
  assert.deepEqual(
    mem.storeSuccessChecked({ key: 'k1', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: Number.NaN }),
    { admitted: false, evictedKeys: ['k1'] }
  );
  assert.equal(mem.byteSize(), 120);
  // Subsequent valid insert + positive trim still work
  assert.deepEqual(mem.storeSuccessChecked({ key: 'k4', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 100 }), { admitted: true, evictedKeys: [] });
  assert.deepEqual(mem.trimToBytes(100), ['k3']);
  assert.equal(mem.byteSize(), 100);

  // F07: empty-string key '' must evict cleanly on capacity pressure AND trimToBytes(0)
  const emptyKeyCache = new MarkdownRenderMemoryCache(100, 4);
  assert.deepEqual(emptyKeyCache.storeSuccessChecked({ key: '', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 80 }), { admitted: true, evictedKeys: [] });
  assert.deepEqual(emptyKeyCache.storeSuccessChecked({ key: 'next', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 80 }), { admitted: true, evictedKeys: [''] });
  assert.equal(emptyKeyCache.entryCount(), 1);
  assert.deepEqual(emptyKeyCache.storeSuccessChecked({ key: '', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 10 }), { admitted: true, evictedKeys: [] });
  assert.deepEqual(emptyKeyCache.trimToBytes(0).sort(), ['', 'next']);
  assert.equal(emptyKeyCache.entryCount(), 0);
  assert.equal(emptyKeyCache.byteSize(), 0);

  // Active & queued jobs survive trimToBytes(0) and clearFailures()
  mem.enqueue({ key: 'job-a', kind: 'mermaid', source: 'graph TD; A-->B;', dark: false, points: 14 }, 'w1');
  mem.enqueue({ key: 'job-b', kind: 'inlineMath', source: 'x^2', dark: false, points: 14 }, 'w2');
  assert.equal(mem.nextPending()?.key, 'job-a');
  mem.storeFailure('bad-1', 'syntax_error');
  assert.deepEqual(mem.trimToBytes(0), ['k4']);
  assert.equal(mem.isDrawing(), true);
  assert.equal(mem.pendingCount(), 1);
  assert.equal(mem.clearFailures(), 1);
  assert.equal(mem.failureCount(), 0);

  // External mutation of entry.byteCost must not break accounting
  const mutEntry = { key: 'mut', kind: 'inlineMath', widthVp: 1, heightVp: 1, byteCost: 50 };
  exact.storeSuccessChecked(mutEntry);
  mutEntry.byteCost = Number.NaN;
  exact.trimToBytes(0);
  assert.equal(exact.byteSize(), 0);
  assert.equal(Number.isFinite(exact.byteSize()), true);
});

test('ConversationMarkdownCache enforces cacheKey admission boundary (F01), trimToBudget, clear, and deterministic stress', () => {
  const cache = new ConversationMarkdownCache();
  cache.parse('keep me', false);
  const existingChars = cache.characterCount();
  assert.ok(existingChars > 0);

  // F01: exact 128*1024 with extractSlots=true must NOT throw or evict existing entries
  const atLimit = 'x'.repeat(128 * 1024);
  const blocksAtLimit = cache.parse(atLimit, true);
  assert.ok(blocksAtLimit.length >= 1);
  assert.equal(cache.entryCount(), 1);
  assert.equal(cache.characterCount(), existingChars);

  // Exact 128*1024 on empty cache with extractSlots=true must NOT throw
  const emptyCache = new ConversationMarkdownCache();
  assert.ok(emptyCache.parse(atLimit, true).length >= 1);
  assert.equal(emptyCache.entryCount(), 0);
  assert.equal(emptyCache.characterCount(), 0);

  // 128*1024 - 1 with extractSlots=true fits exact key budget
  const minusOne = 'y'.repeat(128 * 1024 - 1);
  emptyCache.parse(minusOne, true);
  assert.equal(emptyCache.entryCount(), 1);
  assert.equal(emptyCache.characterCount(), 128 * 1024);

  // Exact 128*1024 with extractSlots=false fits exact key budget
  emptyCache.parse(atLimit, false);
  assert.equal(emptyCache.entryCount(), 1);
  assert.equal(emptyCache.characterCount(), 128 * 1024);

  // Deterministic 2,000-message stress (no wall-clock threshold - F11)
  for (let i = 0; i < 2000; i++) {
    const blocks = cache.parse(`Msg ${i}: **hello** \`code_${i % 20}\``);
    assert.ok(blocks.length >= 1);
    if (i % 250 === 0) {
      cache.trimToBudget(8, 16 * 1024);
      assert.ok(cache.entryCount() <= 8);
    }
  }
  assert.ok(cache.entryCount() <= 32);
  assert.ok(cache.characterCount() <= 128 * 1024);
  assert.ok(cache.clear() > 0);
  assert.equal(cache.entryCount(), 0);
  assert.equal(cache.characterCount(), 0);
});

test('MarkdownRenderQueue guards stale entries (F05), oversized/NaN completions (F02/F04), empty keys (F07), and trim waiters', async () => {
  const trimListeners = [];
  const mockEnv = { activePaneCount: 1 };
  const diskFiles = new Map();
  const ioStats = { openSync: 0, readSync: 0, writeSync: 0, encodeToStringSync: 0, throwOnEncode: false };
  globalThis.__wave78DiskFiles = diskFiles;
  globalThis.__wave78IoStats = ioStats;
  const stubs = {
    '@kit.AbilityKit': 'export const common = {}; export const AbilityConstant = { MemoryLevel: { MEMORY_LEVEL_MODERATE: 0, MEMORY_LEVEL_LOW: 1, MEMORY_LEVEL_CRITICAL: 2 } };',
    '@kit.CoreFileKit': `
      export const fileIo = {
        OpenMode: { READ_ONLY: 0, CREATE: 1, WRITE_ONLY: 2, TRUNC: 4 },
        accessSync(p) { return globalThis.__wave78DiskFiles.has(p); },
        mkdirSync() {},
        openSync(p, mode = 0) {
          globalThis.__wave78IoStats.openSync++;
          const files = globalThis.__wave78DiskFiles;
          if (!files.has(p)) {
            if (!(mode & 1)) throw new Error('no-disk');
            files.set(p, new Uint8Array(0));
          }
          return { fd: p };
        },
        readSync(fd, buf) {
          globalThis.__wave78IoStats.readSync++;
          const data = globalThis.__wave78DiskFiles.get(fd);
          if (!(data instanceof Uint8Array)) return 0;
          new Uint8Array(buf).set(data);
          return data.byteLength;
        },
        closeSync() {},
        writeSync() { globalThis.__wave78IoStats.writeSync++; },
        statSync(p) {
          const data = globalThis.__wave78DiskFiles.get(p);
          if (data instanceof Uint8Array) return { size: data.byteLength };
          if (data && typeof data === 'object' && typeof data.size === 'number') return { size: data.size };
          throw new Error('no-disk');
        },
        readTextSync(p) {
          const data = globalThis.__wave78DiskFiles.get(p);
          return typeof data === 'string' ? data : '{}';
        }
      };
    `,
    // Real functional Base64 stub so F05 stale-entry decode path and R3-F01 encode failures are exercised
    '@kit.ArkTS': `
      export const util = {
        Base64Helper: class {
          encodeToStringSync(arr) {
            globalThis.__wave78IoStats.encodeToStringSync++;
            if (globalThis.__wave78IoStats.throwOnEncode) throw new Error('oom_encode');
            return Buffer.from(arr).toString('base64');
          }
          decodeSync(str) { return new Uint8Array(Buffer.from(str, 'base64')); }
        }
      };
    `,
    '@kit.ImageKit': 'export const image = { createImageSource() { throw new Error("no-image"); } };'
  };

  globalThis.__wave78TrimListeners = trimListeners;
  globalThis.__wave78MockEnv = mockEnv;

  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (Object.prototype.hasOwnProperty.call(stubs, specifier)) {
        return { url: `data:text/javascript,${encodeURIComponent(stubs[specifier])}`, shortCircuit: true };
      }
      if (specifier === './NativeMemoryOptimizer' && context.parentURL?.endsWith('/MarkdownRenderQueue.ets')) {
        return {
          url: `data:text/javascript,${encodeURIComponent('export const nativeMemoryOptimizer = { addTrimListener(fn) { globalThis.__wave78TrimListeners.push(fn); return () => {}; } };')}`,
          shortCircuit: true
        };
      }
      if (specifier === './NativeEnvironment' && context.parentURL?.endsWith('/MarkdownRenderQueue.ets')) {
        return {
          url: `data:text/javascript,${encodeURIComponent('export const nativeEnvironment = globalThis.__wave78MockEnv;')}`,
          shortCircuit: true
        };
      }
      if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
        const base = new URL(specifier, context.parentURL);
        if (fs.existsSync(base)) return { url: base.href, shortCircuit: true };
        const tsUrl = new URL(specifier + '.ts', context.parentURL);
        if (fs.existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
        const etsUrl = new URL(specifier + '.ets', context.parentURL);
        if (fs.existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
      }
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url.startsWith('file:') && url.endsWith('.ets')) {
        const source = stripTypeScriptTypes(fs.readFileSync(fileURLToPath(url), 'utf8'));
        return { format: 'module', shortCircuit: true, source };
      }
      return nextLoad(url, context);
    }
  });

  try {
    const mod = await import('../entry/src/main/ets/platform/MarkdownRenderQueue.ets');
    const { MarkdownRenderQueue, markdownRenderQueue } = mod;
    assert.ok(markdownRenderQueue instanceof MarkdownRenderQueue);
    assert.equal(trimListeners.length, 1);

    const q = new MarkdownRenderQueue();
    let resolveExec;
    q.registerExecutor(() => new Promise((resolve) => { resolveExec = resolve; }));

    const runRender = async (kind, source, widthVp, heightVp, pngBytes, keyOverride, svgMarkup) => {
      const p = q.render(kind, source, false, 14);
      await new Promise((r) => setTimeout(r, 0));
      resolveExec({
        key: keyOverride ?? renderCacheKey(kind, source, false, 14),
        kind,
        widthVp,
        heightVp,
        pngBytes,
        svgMarkup
      });
      return p;
    };

    const fiveMb = new ArrayBuffer(5 * 1024 * 1024);
    const completed = [];
    for (let i = 0; i < 4; i++) {
      completed.push(await runRender('mermaid', `graph TD; A${i}-->B${i};`, 100, 100, fiveMb.slice(0)));
    }
    // R2-F01: 4 x (5 MiB PNG -> ~13.33 MiB UTF-16 Base64) = ~53.3 MiB > 48 MiB primary cap!
    // Primary cache must evict entry 0 and stay <= 48 MiB in decoded+encoded cost.
    assert.ok(q.cacheByteSize() <= DEFAULT_RENDER_CACHE_MAX_BYTES, `cacheByteSize=${q.cacheByteSize()} exceeded 48 MiB`);
    assert.ok(q.cacheByteSize() >= 39 * 1024 * 1024, `expected encoded Base64 to be charged, got ${q.cacheByteSize()}`);
    assert.equal(q.rawByteSize(), 15 * 1024 * 1024);
    assert.ok(q.bytesForEntry(completed[1]));

    // R2-F01: small dimensions (10x10) with large PNG or large SVG must charge encoded payload
    const qEnc = new MarkdownRenderQueue();
    let resolveEnc;
    qEnc.registerExecutor(() => new Promise((resolve) => { resolveEnc = resolve; }));
    const pSmallPng = qEnc.render('mermaid', 'small-dim-big-png', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    resolveEnc({ key: renderCacheKey('mermaid', 'small-dim-big-png', false, 14), kind: 'mermaid', widthVp: 10, heightVp: 10, pngBytes: fiveMb.slice(0) });
    await pSmallPng;
    assert.ok(qEnc.cacheByteSize() >= 13 * 1024 * 1024);
    const pBigSvg = qEnc.render('inlineMath', 'big-svg', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    resolveEnc({ key: renderCacheKey('inlineMath', 'big-svg', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, svgMarkup: 'S'.repeat(10_000_000) });
    await pBigSvg;
    assert.ok(qEnc.cacheByteSize() >= 32 * 1024 * 1024, `expected >= 32 MiB combined encoded cost, got ${qEnc.cacheByteSize()}`);
    // Positive-tier trims must shrink cache even when dimensions are only 10x10
    qEnc.trimMemory(0, 1);
    assert.ok(qEnc.cacheByteSize() <= 24 * 1024 * 1024);
    qEnc.trimMemory(1, 1);
    assert.ok(qEnc.cacheByteSize() <= 12 * 1024 * 1024);

    // R2-F01 + Reviewer B P2 #1: readDiskCache rejects oversized entry (2048x2048 -> 64 MiB > 48 MiB) and returns undefined
    const qDisk = new MarkdownRenderQueue();
    qDisk.setCacheDir('/mock-cache');
    const okKey = renderCacheKey('inlineMath', 'disk-ok', false, 14);
    const okPng = new Uint8Array(1024).fill(7);
    diskFiles.set(`/mock-cache/markdown-render/${okKey}.png`, okPng);
    diskFiles.set(`/mock-cache/markdown-render/${okKey}.json`, JSON.stringify({ widthVp: 10, heightVp: 10 }));
    const diskOk = qDisk.readDiskCache(okKey, 'inlineMath');
    assert.ok(diskOk);
    assert.ok(qDisk.cacheByteSize() > 1600, 'disk entry must charge both decoded + encoded Base64 bytes');
    assert.equal(qDisk.rawByteSize(), 1024);
    const cacheBeforeReject = qDisk.cacheByteSize();
    const bigKey = renderCacheKey('mermaid', 'disk-huge', false, 14);
    diskFiles.set(`/mock-cache/markdown-render/${bigKey}.png`, new Uint8Array(512).fill(9));
    diskFiles.set(`/mock-cache/markdown-render/${bigKey}.json`, JSON.stringify({ widthVp: 2048, heightVp: 2048 }));
    // R3-F02: decoded-oversized disk entry must reject BEFORE openSync/readSync/encodeToStringSync
    ioStats.openSync = 0; ioStats.readSync = 0; ioStats.encodeToStringSync = 0;
    const diskHuge = qDisk.readDiskCache(bigKey, 'mermaid');
    assert.equal(diskHuge, undefined, 'readDiskCache must return undefined when rejected by preflight');
    assert.equal(ioStats.openSync, 0);
    assert.equal(ioStats.readSync, 0);
    assert.equal(ioStats.encodeToStringSync, 0);
    assert.equal(qDisk.cacheByteSize(), cacheBeforeReject);
    assert.equal(qDisk.rawByteSize(), 1024);

    // R3-F02: decoded fits (1024x1024 = 16 MiB), projected Base64 pushes combined > 48 MiB (14 MiB PNG -> ~37.33 MiB UTF-16 Base64 -> ~53.33 MiB)
    const encOverKey = renderCacheKey('mermaid', 'disk-enc-over', false, 14);
    diskFiles.set(`/mock-cache/markdown-render/${encOverKey}.png`, { size: 14 * 1024 * 1024 });
    diskFiles.set(`/mock-cache/markdown-render/${encOverKey}.json`, JSON.stringify({ widthVp: 1024, heightVp: 1024 }));
    ioStats.openSync = 0; ioStats.readSync = 0; ioStats.encodeToStringSync = 0;
    assert.equal(qDisk.readDiskCache(encOverKey, 'mermaid'), undefined);
    assert.equal(ioStats.openSync, 0);
    assert.equal(ioStats.readSync, 0);
    assert.equal(ioStats.encodeToStringSync, 0);
    assert.equal(qDisk.cacheByteSize(), cacheBeforeReject);
    assert.equal(qDisk.rawByteSize(), 1024);

    // R3-F01: Base64 encoding failure must fail closed on both disk and executor completion paths (transient/retryable)
    ioStats.throwOnEncode = true;
    const encFailDiskKey = renderCacheKey('inlineMath', 'disk-enc-fail', false, 14);
    diskFiles.set(`/mock-cache/markdown-render/${encFailDiskKey}.png`, new Uint8Array(256).fill(3));
    diskFiles.set(`/mock-cache/markdown-render/${encFailDiskKey}.json`, JSON.stringify({ widthVp: 10, heightVp: 10 }));
    assert.equal(qDisk.readDiskCache(encFailDiskKey, 'inlineMath'), undefined);
    assert.equal(qDisk.cacheByteSize(), cacheBeforeReject);
    assert.equal(qDisk.rawByteSize(), 1024);

    const qEncFail = new MarkdownRenderQueue();
    const encResolvers = [];
    qEncFail.registerExecutor(() => new Promise((resolve) => { encResolvers.push(resolve); }));
    ioStats.throwOnEncode = false;
    const pExisting = qEncFail.render('inlineMath', 'existing-ok', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    encResolvers.shift()({ key: renderCacheKey('inlineMath', 'existing-ok', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new Uint8Array([1, 2, 3]).buffer });
    await pExisting;
    const existingCacheBytes = qEncFail.cacheByteSize();
    const existingRawBytes = qEncFail.rawByteSize();

    ioStats.throwOnEncode = true;
    const pEncA = qEncFail.render('inlineMath', 'enc-a', false, 14);
    const pEncB = qEncFail.render('inlineMath', 'enc-b', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    encResolvers.shift()({ key: renderCacheKey('inlineMath', 'enc-a', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new Uint8Array([4, 5, 6]).buffer });
    await assert.rejects(pEncA, /render_encode_failed/);
    assert.equal(qEncFail.cached('inlineMath', 'enc-a', false, 14), undefined);
    assert.equal(qEncFail.cacheByteSize(), existingCacheBytes);
    assert.equal(qEncFail.rawByteSize(), existingRawBytes);
    ioStats.throwOnEncode = false;
    await new Promise((r) => setTimeout(r, 0));
    encResolvers.shift()({ key: renderCacheKey('inlineMath', 'enc-b', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new Uint8Array([7, 8]).buffer });
    assert.equal((await pEncB).widthVp, 10);
    // Retry enc-a after transient failure succeeds cleanly
    const pEncARetry = qEncFail.render('inlineMath', 'enc-a', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    encResolvers.shift()({ key: renderCacheKey('inlineMath', 'enc-a', false, 14), kind: 'inlineMath', widthVp: 12, heightVp: 12, pngBytes: new Uint8Array([4, 5, 6]).buffer });
    assert.equal((await pEncARetry).widthVp, 12);

    // R4-F01: Empty PNG / missing payload fail-closed matrix (all 5 cases)
    const qPayload = new MarkdownRenderQueue();
    qPayload.setCacheDir('/mock-cache');
    const payResolvers = [];
    qPayload.registerExecutor(() => new Promise((resolve) => { payResolvers.push(resolve); }));
    const pPayExisting = qPayload.render('inlineMath', 'pay-existing', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    payResolvers.shift()({ key: renderCacheKey('inlineMath', 'pay-existing', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new Uint8Array([1, 2]).buffer });
    await pPayExisting;
    const payCacheBefore = qPayload.cacheByteSize();
    const payRawBefore = qPayload.rawByteSize();

    // Case 1: Empty PNG, no SVG -> transient rejection, no cache admission, no disk write
    ioStats.writeSync = 0;
    const pEmptyNoSvg = qPayload.render('inlineMath', 'empty-no-svg', false, 14);
    const pAfterEmpty = qPayload.render('inlineMath', 'after-empty', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    payResolvers.shift()({ key: renderCacheKey('inlineMath', 'empty-no-svg', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new ArrayBuffer(0) });
    await assert.rejects(pEmptyNoSvg, /render_encode_failed/);
    assert.equal(qPayload.cached('inlineMath', 'empty-no-svg', false, 14), undefined);
    assert.equal(ioStats.writeSync, 0);
    assert.equal(qPayload.cacheByteSize(), payCacheBefore);
    assert.equal(qPayload.rawByteSize(), payRawBefore);
    // Case 5: Valid queued job immediately after empty-buffer failure executes normally
    await new Promise((r) => setTimeout(r, 0));
    payResolvers.shift()({ key: renderCacheKey('inlineMath', 'after-empty', false, 14), kind: 'inlineMath', widthVp: 11, heightVp: 11, pngBytes: new Uint8Array([3, 4]).buffer });
    assert.equal((await pAfterEmpty).widthVp, 11);
    const payCacheAfterQueued = qPayload.cacheByteSize();
    const payRawAfterQueued = qPayload.rawByteSize();

    // Case 2: Missing PNG and missing SVG -> transient rejection, no cache admission, no disk write
    ioStats.writeSync = 0;
    const pMissingAll = qPayload.render('inlineMath', 'missing-all', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    payResolvers.shift()({ key: renderCacheKey('inlineMath', 'missing-all', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, svgMarkup: '' });
    await assert.rejects(pMissingAll, /render_encode_failed/);
    assert.equal(qPayload.cached('inlineMath', 'missing-all', false, 14), undefined);
    assert.equal(ioStats.writeSync, 0);
    assert.equal(qPayload.cacheByteSize(), payCacheAfterQueued);
    assert.equal(qPayload.rawByteSize(), payRawAfterQueued);

    // Case 3: Empty PNG with valid SVG -> SVG success, no PNG disk path or write
    ioStats.writeSync = 0;
    const pEmptyWithSvg = qPayload.render('inlineMath', 'empty-with-svg', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    payResolvers.shift()({ key: renderCacheKey('inlineMath', 'empty-with-svg', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new ArrayBuffer(0), svgMarkup: '<svg/>' });
    const svgEntry = await pEmptyWithSvg;
    assert.equal(svgEntry.svgMarkup, '<svg/>');
    assert.equal(svgEntry.diskPath, undefined);
    assert.equal(svgEntry.pngBase64, undefined);
    assert.equal(ioStats.writeSync, 0);
    assert.equal(qPayload.rawByteSize(), payRawAfterQueued);

    // Case 4: Valid PNG retry after empty-buffer failure succeeds cleanly
    const pEmptyRetry = qPayload.render('inlineMath', 'empty-no-svg', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    payResolvers.shift()({ key: renderCacheKey('inlineMath', 'empty-no-svg', false, 14), kind: 'inlineMath', widthVp: 14, heightVp: 14, pngBytes: new Uint8Array([5, 6, 7]).buffer });
    assert.equal((await pEmptyRetry).widthVp, 14);
    assert.ok(ioStats.writeSync > 0, 'valid admitted PNG must exercise the disk write path');

    // R2-F03: mismatched executor key or kind must reject A cleanly, NOT poison B, and advance queue to B
    const qMis = new MarkdownRenderQueue();
    const dispatchedKeys = [];
    const resolvers = [];
    qMis.registerExecutor((spec) => {
      dispatchedKeys.push(spec.key);
      return new Promise((resolve) => { resolvers.push(resolve); });
    });
    const keyA = renderCacheKey('inlineMath', 'job-a', false, 14);
    const keyB = renderCacheKey('inlineMath', 'job-b', false, 14);
    const pA = qMis.render('inlineMath', 'job-a', false, 14);
    const pB = qMis.render('inlineMath', 'job-b', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(dispatchedKeys, [keyA]);
    resolvers[0]({ key: keyB, kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: new Uint8Array([1, 2]).buffer });
    await assert.rejects(pA, /render_result_mismatch/);
    assert.equal(qMis.cached('inlineMath', 'job-b', false, 14), undefined);
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(dispatchedKeys, [keyA, keyB]);
    resolvers[1]({ key: keyB, kind: 'inlineMath', widthVp: 20, heightVp: 12, pngBytes: new Uint8Array([3, 4, 5]).buffer });
    const doneB = await pB;
    assert.equal(doneB.key, keyB);
    assert.equal(doneB.widthVp, 20);
    // Mismatched kind also rejects and abandons cleanly
    const pKind = qMis.render('mermaid', 'job-kind', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    resolvers[2]({ key: renderCacheKey('mermaid', 'job-kind', false, 14), kind: 'inlineMath', widthVp: 10, heightVp: 10 });
    await assert.rejects(pKind, /render_result_mismatch/);

    // F04/F02: Oversized (2048x2048 -> 64 MiB > 48 MiB) and NaN completions deliver waiters without evicting valid entries or retaining orphan buffers
    const cacheBytesBefore = q.cacheByteSize();
    const rawBytesBefore = q.rawByteSize();
    const huge = await runRender('mermaid', 'graph TD; HUGE-->END;', 2048, 2048, new ArrayBuffer(1024));
    assert.equal(huge.widthVp, 2048);
    assert.equal(q.cacheByteSize(), cacheBytesBefore);
    assert.equal(q.rawByteSize(), rawBytesBefore);
    assert.equal(q.bytesForEntry(huge)?.byteLength, 1024);
    assert.equal(q.rawByteSize(), rawBytesBefore);

    const badDim = await runRender('inlineMath', 'bad-dim', Number.NaN, 10, new ArrayBuffer(512));
    assert.ok(Number.isNaN(badDim.widthVp));
    assert.equal(q.cacheByteSize(), cacheBytesBefore);
    assert.equal(q.rawByteSize(), rawBytesBefore);

    // Start an in-flight render job BEFORE critical trim
    const inflight = q.render('inlineMath', 'a+b=c', false, 14);
    await new Promise((r) => setTimeout(r, 0));

    assert.equal(q.trimMemory(0, 3).tier, 'moderate');
    assert.ok(q.rawByteSize() <= 6 * 1024 * 1024);
    assert.equal(q.trimMemory(1, 3).tier, 'low');
    assert.ok(q.rawByteSize() <= 2 * 1024 * 1024);
    assert.equal(q.trimMemory(2, 3).tier, 'critical');
    assert.equal(q.rawByteSize(), 0);
    assert.equal(q.cacheByteSize(), 0);

    // F05: calling bytesForEntry on stale retained entry MUST decode cleanly without repopulating rawBytes
    const staleBytes = q.bytesForEntry(completed[1]);
    assert.equal(staleBytes?.byteLength, 5 * 1024 * 1024);
    assert.equal(q.rawByteSize(), 0);

    // Waiter survives critical trim
    resolveExec({
      key: renderCacheKey('inlineMath', 'a+b=c', false, 14),
      kind: 'inlineMath',
      widthVp: 20,
      heightVp: 16,
      pngBytes: new Uint8Array([1, 2, 3, 4]).buffer
    });
    const done = await inflight;
    assert.equal(done.kind, 'inlineMath');

    // F07: empty-string key inside rawBytes evicts cleanly on cap overflow and trimMemory(2)
    const q2 = new MarkdownRenderQueue();
    q2.rememberRawBytes('', new Uint8Array([9, 8, 7]).buffer);
    assert.equal(q2.rawByteSize(), 3);
    q2.trimMemory(2, 1);
    assert.equal(q2.rawByteSize(), 0);
    // Overflow eviction when oldest key in rawBytes is ''
    q2.rememberRawBytes('', new Uint8Array(10 * 1024 * 1024).buffer);
    q2.rememberRawBytes('second', new Uint8Array(10 * 1024 * 1024).buffer);
    assert.equal(q2.rawByteSize(), 10 * 1024 * 1024);

    // F05: stale older entry instance must not read or overwrite newer entry's buffer for the same key
    const q3 = new MarkdownRenderQueue();
    let resolveExec3;
    q3.registerExecutor(() => new Promise((resolve) => { resolveExec3 = resolve; }));
    const oldBuf = new Uint8Array([11, 22]).buffer;
    const newBuf = new Uint8Array([33, 44, 55, 66]).buffer;
    const firstKey = renderCacheKey('inlineMath', 'same-key', false, 14);
    const pOld = q3.render('inlineMath', 'same-key', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    resolveExec3({ key: firstKey, kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: oldBuf });
    const oldEntry = await pOld;
    q3.trimMemory(2, 1);
    const pNew = q3.render('inlineMath', 'same-key', false, 14);
    await new Promise((r) => setTimeout(r, 0));
    resolveExec3({ key: firstKey, kind: 'inlineMath', widthVp: 10, heightVp: 10, pngBytes: newBuf });
    const newEntry = await pNew;
    assert.equal(q3.bytesForEntry(oldEntry)?.byteLength, 2);
    assert.equal(q3.bytesForEntry(newEntry)?.byteLength, 4);
    assert.equal(q3.rawByteSize(), 4);

    mockEnv.activePaneCount = 3;
    trimListeners[0](2);
  } finally {
    hooks.deregister();
    delete globalThis.__wave78TrimListeners;
    delete globalThis.__wave78MockEnv;
    delete globalThis.__wave78DiskFiles;
    delete globalThis.__wave78IoStats;
  }
});

test('Behavioral ArkUI lifecycles: ReviewDocument listener, MarkdownText recycle/reuse, CoreTasks displayedTasks, Conversation onMemoryTrim (F09)', () => {
  // 1. ReviewDocument: appear / double-appear / trim / disappear / reappear
  const reviewSrc = readEts('components/ReviewDocument.ets');
  const activeListeners = [];
  const reviewScope = {
    ...reviewPagesCore,
    rewriteMathMarkdown,
    MAX_REVIEW_ASSETS,
    rewriteReviewMarkdownAssets,
    ConversationMarkdownCache,
    planMemoryTrim,
    nativeEnvironment: { activePaneCount: 1 },
    nativeMemoryOptimizer: {
      addTrimListener(fn) {
        activeListeners.push(fn);
        return () => {
          const idx = activeListeners.indexOf(fn);
          if (idx >= 0) activeListeners.splice(idx, 1);
        };
      }
    }
  };
  const reviewCls = reviewSrc
    .slice(reviewSrc.indexOf('export struct ReviewDocument'), reviewSrc.indexOf('  @Builder'))
    .replace('export struct ReviewDocument', 'class ReviewDocument')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+|@Monitor\([^)]*\)\s*/g, '') + '}';
  const ReviewDoc = new Function(...Object.keys(reviewScope), `return ${stripTypeScriptTypes(reviewCls, { mode: 'transform' })}`)(...Object.values(reviewScope));
  const doc = Object.assign(new ReviewDoc(), {
    detail: parseReviewDetailResponse({ review: { id: 'r1', markdown: '# Title\n\nBody text' }, assets: [] }),
    onLink: () => {}
  });
  doc.aboutToAppear();
  assert.equal(activeListeners.length, 1);
  doc.aboutToAppear();
  assert.equal(activeListeners.length, 1, 'double aboutToAppear must not double-register');
  assert.ok(doc.documents.entryCount() >= 1);
  activeListeners[0](2);
  assert.equal(doc.documents.entryCount(), 0);
  doc.aboutToDisappear();
  assert.equal(activeListeners.length, 0);
  doc.aboutToAppear();
  assert.equal(activeListeners.length, 1);
  doc.aboutToDisappear();
  assert.equal(activeListeners.length, 0);

  // 2. MarkdownText: recycle clears caches + cancels inline math; reuse with identical & different text rebuilds shortFileLabels
  const mdTextSrc = readEts('components/MarkdownText.ets');
  const mdMethods = [
    extractMethod(mdTextSrc, /  releaseTranslationAttachment\(\): void|  private releaseTranslationAttachment\(\): void/, 'releaseTranslationAttachment'),
    extractMethod(mdTextSrc, /  private syncTranslationAttachment\(\): void/, 'syncTranslationAttachment'),
    extractMethod(mdTextSrc, /  aboutToAppear\(\): void/, 'aboutToAppear'),
    extractMethod(mdTextSrc, /  aboutToReuse\(\): void/, 'aboutToReuse'),
    extractMethod(mdTextSrc, /  aboutToRecycle\(\): void/, 'aboutToRecycle'),
    extractMethod(mdTextSrc, /  aboutToDisappear\(\): void/, 'aboutToDisappear'),
    extractMethod(mdTextSrc, /  private codeMetrics\(/, 'codeMetrics'),
    extractMethod(mdTextSrc, /  private refreshShortFileLabels\(/, 'refreshShortFileLabels'),
    extractMethod(mdTextSrc, /  private parseBlocks\(/, 'parseBlocks')
  ].join('\n');
  const mdCls = stripTypeScriptTypes(`class MdHarness { ${mdMethods} }`, { mode: 'transform' });
  const MdHarness = new Function(
    'rewriteMathMarkdown', 'parseMarkdown', 'collectMessageShortFileLabels', 'reconcileBoundRows', 'trimCodeForCopy', 'countCodeLines',
    `return ${mdCls}`
  )(
    (s) => s,
    parseMarkdown,
    (blocks) => new Map([['file.ts', `${blocks.length}`]]),
    (_prev, next) => next.map((value, i) => ({ key: String(i), value })),
    (s) => s.trim(),
    (s) => s.split('\n').length
  );
  let cancelledCount = 0;
  let releasedPixels = 0;
  const md = Object.assign(new MdHarness(), {
    disposed: false,
    text: 'See [file.ts](file:///tmp/file.ts)',
    original: '',
    extractTranslationSlots: false,
    ownMessage: false,
    compact: false,
    streaming: false,
    workspaceRoot: '/tmp',
    documents: new ConversationMarkdownCache(),
    blocks: [],
    shortFileLabels: new Map(),
    shortFileRevision: 0,
    codeMetricsCache: new BoundedLruMap(CODE_BLOCK_CACHE_LIMIT),
    codeRunsCache: new BoundedLruMap(CODE_BLOCK_CACHE_LIMIT),
    inlineMathPending: new Map([['m1', { cancel() { cancelledCount++; } }]]),
    inlineMathSlots: new Map([['m1', { pixelMap: { release() { releasedPixels++; } } }]]),
    wrappedCodeKeys: ['c1'],
    copiedCodeKey: 'c1',
    pressedCodeKey: 'c1',
    copyResetTimer: -1,
    prevText: '',
    prevExtractSlots: false,
    clearSelectionSafely() {},
    prefetchInlineMath() {},
    releaseInlineMath() {
      this.inlineMathPending.forEach((h) => h.cancel());
      this.inlineMathPending.clear();
      this.inlineMathSlots.forEach((s) => s.pixelMap.release());
      this.inlineMathSlots.clear();
    }
  });
  md.aboutToAppear();
  assert.equal(md.shortFileLabels.size, 1);
  assert.equal(md.shortFileRevision, 1);
  md.codeMetrics('console.log(1);');
  md.codeRunsCache.set('k', ['run']);
  md.aboutToRecycle();
  assert.equal(cancelledCount, 1);
  assert.equal(releasedPixels, 1);
  assert.equal(md.codeMetricsCache.size, 0);
  assert.equal(md.codeRunsCache.size, 0);
  assert.equal(md.shortFileLabels.size, 0);
  assert.equal(md.prevText, '');
  // Reuse with IDENTICAL text must rebuild shortFileLabels
  md.aboutToReuse();
  assert.equal(md.shortFileLabels.size, 1);
  assert.equal(md.shortFileRevision, 2);
  // Reuse with DIFFERENT text must rebuild shortFileLabels
  md.text = 'Line 1\n\nLine 2';
  md.aboutToReuse();
  assert.equal(md.shortFileLabels.get('file.ts'), '2');
  assert.equal(md.shortFileRevision, 3);
  md.aboutToDisappear();
  assert.equal(md.shortFileLabels.size, 0);

  // 3. CoreTasksView: displayedTasks & visibleTasks stay consistent across search/filter/loadedHubQuery/searchRefused
  const coreTasksSrc = readEts('components/CoreTasksView.ets');
  const ctMethods = [
    extractMethod(coreTasksSrc, /  private activeSearchWords\(\): string/, 'activeSearchWords'),
    extractMethod(coreTasksSrc, /get displayedTasks\(\): TasksKernelItemSummary\[\]/, 'displayedTasks'),
    extractMethod(coreTasksSrc, /  private visibleTasks\(\): TasksKernelItemSummary\[\]/, 'visibleTasks')
  ].join('\n');
  const CtHarness = new Function(
    'filterCoreTaskSummaries',
    `return ${stripTypeScriptTypes(`class CtHarness { ${ctMethods} }`, { mode: 'transform' })}`
  )(filterCoreTaskSummaries);
  const ct = Object.assign(new CtHarness(), {
    query: '  alpha  ',
    loadedHubQuery: '',
    searchRefused: false,
    filter: 'active',
    tasks: [
      { id: 't1', manager: 'm1', title: 'Alpha task', phase: 'active', updated_at: '1' },
      { id: 't2', manager: 'm1', title: 'Beta task', phase: 'active', updated_at: '2' }
    ]
  });
  assert.deepEqual(ct.displayedTasks.map((t) => t.id), ['t1']);
  assert.deepEqual(ct.visibleTasks().map((t) => t.id), ['t1']);
  // When loadedHubQuery matches and not refused, hub already filtered -> return both
  ct.loadedHubQuery = 'alpha';
  assert.deepEqual(ct.displayedTasks.map((t) => t.id), ['t1', 't2']);
  // When search is refused, fall back to local filtering
  ct.searchRefused = true;
  assert.deepEqual(ct.displayedTasks.map((t) => t.id), ['t1']);

  // 4. Conversation: onMemoryTrim applies active/inactive and foreground-recovery budgets
  const convSrc = readEts('components/Conversation.ets');
  const trimMethod = extractMethod(convSrc, /onMemoryTrim\(\): void/, 'onMemoryTrim');
  const ConvHarness = new Function(`return ${stripTypeScriptTypes(`class ConvHarness { ${trimMethod} }`, { mode: 'transform' })}`)();
  const docCache = new ConversationMarkdownCache();
  for (let i = 0; i < 20; i++) docCache.parse(`doc ${i}`);
  let lastLevel = 0;
  const conv = Object.assign(new ConvHarness(), {
    messages: { documents: docCache },
    environment: { activePaneCount: 1 },
    active: true,
    model: {
      trimDocumentCache(cache, panes, chatVisible) {
        const plan = planMemoryTrim(lastLevel, panes, chatVisible);
        return cache.trimToBudget(plan.markdownDocMaxEntries, plan.markdownDocMaxChars);
      }
    }
  });
  conv.onMemoryTrim();
  assert.equal(docCache.entryCount(), 16);
  lastLevel = 1;
  conv.active = false;
  conv.onMemoryTrim();
  assert.equal(docCache.entryCount(), 8);
  lastLevel = 2;
  conv.onMemoryTrim();
  assert.equal(docCache.entryCount(), 0);
  // After foreground recovery (lastLevel = -1), normal budget retains up to 32
  lastLevel = -1;
  for (let i = 0; i < 20; i++) docCache.parse(`after ${i}`);
  conv.onMemoryTrim();
  assert.equal(docCache.entryCount(), 20);

  // R2-F04: CoreTasksView taskRow(row: RepeatItem) rebinds in-place when Repeat mutates row.item
  assert.ok(coreTasksSrc.includes('@Builder taskRow(row: RepeatItem<TasksKernelItemSummary>)'));
  assert.ok(coreTasksSrc.includes('this.taskRow(row)'));
  assert.equal(coreTasksSrc.includes('this.taskRow(row.item)'), false);
  const taskRowStart = coreTasksSrc.indexOf('@Builder taskRow(row: RepeatItem<TasksKernelItemSummary>)');
  const taskRowSlice = coreTasksSrc.slice(taskRowStart, coreTasksSrc.indexOf('@Builder listPane()', taskRowStart));
  const clickExpr = taskRowSlice.match(/\.onClick\((\(\) => \{[\s\S]*?\})\)\s*\.id\(/)?.[1];
  const idExpr = taskRowSlice.match(/\.id\(('core_tasks\.row\.' \+ row\.item\.id)\)/)?.[1];
  assert.ok(clickExpr && idExpr, 'taskRow onClick and id expressions must be extractable');
  const taskA = { id: 'task-a', manager: 'm1', title: 'Alpha', phase: 'active', updated_at: '1' };
  const taskB = { id: 'task-b', manager: 'm1', title: 'Beta', phase: 'active', updated_at: '2' };
  let openedTask = undefined;
  const repeatBox = { item: taskA, index: 0 };
  const taskSelf = {
    boardPlacement: { visibility: new Map([['core/tasks.open-detail', 'pinned']]) },
    openTask: (t) => { openedTask = t; }
  };
  const onClickFn = new Function('row', `return (${clickExpr});`).call(taskSelf, repeatBox).bind(taskSelf);
  const evalId = () => new Function('row', `return (${idExpr});`)(repeatBox);
  assert.equal(evalId(), 'core_tasks.row.task-a');
  // Simulate ArkUI V2 Repeat reusing the same node & closure by mutating row.item in-place
  repeatBox.item = taskB;
  onClickFn();
  assert.equal(openedTask, taskB, 'recycled taskRow click handler must open taskB, not stale taskA');
  assert.equal(evalId(), 'core_tasks.row.task-b');

  // Guard checks that remain structurally important (R2-F04 / Reviewer B P2 #2)
  const bgActSrc = readEts('components/PhoneBackgroundActivity.ets');
  const indexSrc = readEts('pages/Index.ets');
  assert.ok(bgActSrc.includes('if (this.unifiedSummary && this.unifiedSummary.total > 0) {\n            ListItem() {\n              this.unifiedSummaryRow()\n            }\n          }'));
  assert.ok(bgActSrc.includes('if (this.standaloneServerFolds.length > 0) {\n            ListItem() {\n              this.standaloneServerFoldRows()\n            }\n          }'));
  assert.ok(bgActSrc.includes(".template('review',"));
  assert.ok(bgActSrc.includes(".template('round',"));
  assert.ok(bgActSrc.includes(".template('audit',"));
  assert.ok(bgActSrc.includes('.templateId('));
  assert.ok(bgActSrc.includes('reusable: false'));
  assert.ok(bgActSrc.includes('.edgeEffect(EdgeEffect.Spring, { alwaysEnabled: true })'));
  assert.equal(bgActSrc.includes('this.viewport'), false);
  assert.ok(readEts('entryability/EntryAbility.ets').includes('ClientModel.registerActivePaneCountProvider('));
  assert.ok(convSrc.trimEnd().split('\n').length < 6500);
  assert.ok(indexSrc.trimEnd().split('\n').length < 6800);
});
