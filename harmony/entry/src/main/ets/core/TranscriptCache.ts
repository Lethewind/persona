import type { TranscriptSnapshot, TranscriptItem } from './Domain';

// Stay well below the native RDB result-window limit, including four-byte Unicode.
export const TRANSCRIPT_CACHE_BYTES: number = 384 * 1024;
const MAX_ITEMS: number = 256;

export function utf8Bytes(value: string): number {
  let bytes = 0;
  for (let index = 0; index < value.length; index++) {
    const code = value.charCodeAt(index);
    if (code < 0x80) bytes++;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff && index + 1 < value.length &&
      value.charCodeAt(index + 1) >= 0xdc00 && value.charCodeAt(index + 1) <= 0xdfff) { bytes += 4; index++; }
    else bytes += 3;
  }
  return bytes;
}

/**
 * Move the oldest cut forward while it splits a same-seq multi-part group: a retained first item
 * that shares its numeric seq with the dropped item immediately before it would leave a
 * `#part` sibling outside the window, so drop that retained item too. Returns the aligned start.
 * Items without a numeric seq (legacy/test fixtures) are left untouched.
 */
export function alignContiguousTailStart(items: readonly TranscriptItem[], begin: number): number {
  let start = begin;
  while (start > 0 && start < items.length) {
    const currentSeq = items[start].seq;
    const olderSeq = items[start - 1].seq;
    if (typeof currentSeq !== 'number' || typeof olderSeq !== 'number' || currentSeq !== olderSeq) break;
    start++;
  }
  return start;
}

/** Cache a complete suffix only; a partial message must never look like a final answer. */
export function boundedTranscriptCache(snapshot: TranscriptSnapshot): string {
  const all = snapshot.items;
  const items: TranscriptItem[] = [];
  let bytes = 1024;
  // Walk newest -> oldest to find the largest suffix within both budgets.
  let begin = all.length;
  for (let index = all.length - 1; index >= 0 && items.length < MAX_ITEMS; index--) {
    const item = all[index];
    const size = utf8Bytes(JSON.stringify(item)) + 1;
    if (bytes + size > TRANSCRIPT_CACHE_BYTES) break;
    items.push(item); bytes += size;
    begin = index;
  }
  // Never split a same-seq multi-part group (#id part siblings) across the oldest boundary.
  begin = alignContiguousTailStart(all, begin);
  const retained = all.slice(begin);
  const trimmed = begin > 0;
  const cached: TranscriptSnapshot = {
    items: retained,
    covered: retained.length > 0 ? snapshot.covered : 0,
    history: snapshot.history,
    hasMore: trimmed ? true : snapshot.hasMore,
    loadedOnce: retained.length > 0 && snapshot.loadedOnce
  };
  return JSON.stringify(cached);
}
