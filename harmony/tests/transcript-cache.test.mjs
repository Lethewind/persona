import test from 'node:test';
import assert from 'node:assert/strict';
import { boundedTranscriptCache, TRANSCRIPT_CACHE_BYTES, utf8Bytes, alignContiguousTailStart } from '../entry/src/main/ets/core/TranscriptCache.ts';

const snapshot = items => ({items, covered: 600, history: 'test-history', hasMore: false, loadedOnce: true});
const item = (id, text) => ({id, kind: 'text', role: 'assistant', text});

test('ordinary cached history preserves every item and continuity field', () => {
  const original = snapshot([item('one', 'Hello'), item('two', '世界🌍')]);
  assert.deepEqual(JSON.parse(boundedTranscriptCache(original)), original);
});
test('large multilingual histories retain a bounded complete suffix with older paging available', () => {
  const items = Array.from({length: 500}, (_, i) => item(String(i), '世界🌍'.repeat(1000)));
  const encoded = boundedTranscriptCache(snapshot(items)), saved = JSON.parse(encoded);
  assert.ok(Buffer.byteLength(encoded) <= TRANSCRIPT_CACHE_BYTES);
  assert.ok(saved.items.length > 0 && saved.items.length < items.length);
  assert.deepEqual(saved.items, items.slice(-saved.items.length));
  assert.equal(saved.hasMore, true);
  assert.equal(saved.covered, 600);
});
test('an oversized latest answer is never replaced by an older answer or a truncated result', () => {
  const saved = JSON.parse(boundedTranscriptCache(snapshot([item('old', 'outdated'), item('latest', 'x'.repeat(TRANSCRIPT_CACHE_BYTES))])));
  assert.deepEqual(saved.items, []);
  assert.equal(saved.covered, 0);
  assert.equal(saved.loadedOnce, false);
  assert.equal(saved.hasMore, true);
});
test('cache bounds include escaped JSON and UTF-8 surrogate pairs', () => {
  for (const value of ['ASCII', '中文', '🌍', '\ud800', '"\\\n']) assert.equal(utf8Bytes(value), Buffer.byteLength(value));
  const encoded = boundedTranscriptCache(snapshot(Array.from({length: 400}, (_, i) => item(String(i), '\n"\\🌍'.repeat(200)))));
  assert.ok(Buffer.byteLength(encoded) <= TRANSCRIPT_CACHE_BYTES);
  assert.ok(JSON.parse(encoded).items.length <= 256);
});

test('the oldest cut never splits a same-seq multi-part group and still forces hasMore', () => {
  // alignContiguousTailStart advances past a retained item whose seq equals the dropped sibling.
  const parts = [
    { id: '0#0', seq: 0 }, { id: '1#0', seq: 1 }, { id: '1#1', seq: 1 },
    { id: '2#0', seq: 2 }, { id: '3#0', seq: 3 },
  ];
  assert.equal(alignContiguousTailStart(parts, 2), 3); // cut at 2 splits seq 1 -> advance to 3
  assert.equal(alignContiguousTailStart(parts, 3), 3); // boundary already at seq 2
  // Missing numeric seq is left alone (legacy fixtures).
  assert.equal(alignContiguousTailStart([{ id: 'a' }, { id: 'b' }], 1), 1);

  // End-to-end invariant over paired-seq histories that force trimming.
  const manyParts = Array.from({ length: 300 }, (_, i) => ({
    id: i + '#0', seq: Math.floor(i / 2), kind: 'text', role: 'assistant', text: 'x'.repeat(900),
  }));
  const saved = JSON.parse(boundedTranscriptCache(snapshot(manyParts)));
  assert.ok(saved.items.length > 0 && saved.items.length < manyParts.length);
  assert.equal(saved.hasMore, true);
  const firstIndex = manyParts.findIndex(i => i.id === saved.items[0].id);
  if (firstIndex > 0) assert.notEqual(manyParts[firstIndex - 1].seq, saved.items[0].seq);
});
