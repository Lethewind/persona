/**
 * Pure TypeScript helpers for scoped SQLite WAL + FTS5 local archive search,
 * query tokenization, snippet extraction, and deterministic ranking.
 * Zero ArkUI or `@kit.*` dependencies so host Node tests can import directly.
 */

export const ARCHIVE_MAX_CONVERSATIONS_PER_HUB = 200;
export const ARCHIVE_MAX_MESSAGES_PER_HUB = 2000;
export const ARCHIVE_MAX_KNOWLEDGE_PER_HUB = 500;
export const ARCHIVE_DEFAULT_SEARCH_LIMIT = 30;

export type ArchiveSearchKind = 'conversation' | 'message' | 'knowledge';

export interface ArchiveScopeParts {
  readonly hubId: string;
  readonly managerId: string;
  readonly epoch: number;
}

export interface ArchiveChatKeyParts {
  readonly kind: string;
  readonly machineId: string;
  readonly sessionId: string;
}

export interface ArchiveSearchCandidate {
  readonly scope: string;
  readonly kind: ArchiveSearchKind;
  readonly refId: string;
  readonly chatKey: string;
  readonly title: string;
  readonly body: string;
  readonly role?: string;
  readonly seq?: number;
  readonly timestamp: number;
}

export interface ArchiveSearchHit extends ArchiveSearchCandidate {
  readonly score: number;
  readonly snippet: string;
  readonly ranges: number[][];
}

export function buildArchiveScope(hubId: string, managerId: string, epoch: number): string {
  const cleanHub = (hubId || '').trim();
  const cleanMgr = (managerId || '').trim();
  const safeEpoch = Number.isFinite(epoch) && epoch >= 0 ? Math.floor(epoch) : 0;
  return JSON.stringify([cleanHub, cleanMgr, safeEpoch]);
}

export function parseArchiveScope(scope: string): ArchiveScopeParts | null {
  if (!scope || scope[0] !== '[') return null;
  try {
    const parsed = JSON.parse(scope) as Object;
    if (!Array.isArray(parsed) || parsed.length !== 3) return null;
    const hubId = typeof parsed[0] === 'string' ? parsed[0] : '';
    const managerId = typeof parsed[1] === 'string' ? parsed[1] : '';
    const epochRaw = typeof parsed[2] === 'number' ? parsed[2] : -1;
    if (!hubId || !Number.isInteger(epochRaw) || epochRaw < 0) return null;
    return { hubId, managerId, epoch: epochRaw };
  } catch (_) {
    return null;
  }
}

export function archiveScopeHubPrefix(hubId: string): string {
  const clean = (hubId || '').trim();
  if (!clean) return '';
  return '[' + JSON.stringify(clean) + ',';
}

export function archiveScopeBelongsToHub(scope: string, hubId: string): boolean {
  const prefix = archiveScopeHubPrefix(hubId);
  if (!prefix || !scope) return false;
  return scope.startsWith(prefix);
}

export function encodeArchiveChatKey(kind: string, machineId: string, sessionId: string): string {
  return JSON.stringify([kind || 'conversation', machineId || '', sessionId || '']);
}

export function decodeArchiveChatKey(chatKey: string): ArchiveChatKeyParts | null {
  if (!chatKey || chatKey[0] !== '[') return null;
  try {
    const parsed = JSON.parse(chatKey) as Object;
    if (!Array.isArray(parsed) || parsed.length !== 3) return null;
    const kind = typeof parsed[0] === 'string' ? parsed[0] : '';
    const machineId = typeof parsed[1] === 'string' ? parsed[1] : '';
    const sessionId = typeof parsed[2] === 'string' ? parsed[2] : '';
    if (!kind || !sessionId) return null;
    return { kind, machineId, sessionId };
  } catch (_) {
    return null;
  }
}

const TOKEN_PATTERN = /[\p{L}\p{N}_]+/gu;
const ASCII_TOKEN_PATTERN = /^[a-z0-9_]+$/;
const MAX_QUERY_TOKENS = 8;

export function tokenizeArchiveQuery(query: string): string[] {
  const normalized = (query || '').trim().toLowerCase();
  if (!normalized) return [];
  const matches = normalized.match(TOKEN_PATTERN);
  if (!matches || matches.length === 0) return [];
  const tokens: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < matches.length; i++) {
    const tok = matches[i];
    if (!tok || seen.has(tok)) continue;
    seen.add(tok);
    tokens.push(tok);
    if (tokens.length >= MAX_QUERY_TOKENS) break;
  }
  return tokens;
}

export function buildFts5MatchQuery(query: string): string {
  const tokens = tokenizeArchiveQuery(query);
  if (tokens.length === 0) return '';
  const terms: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i].replace(/"/g, '""');
    if (ASCII_TOKEN_PATTERN.test(tok)) {
      terms.push('"' + tok + '"*');
    } else {
      terms.push('"' + tok + '"');
    }
  }
  return terms.join(' AND ');
}

export function escapeSqlLikeTerm(term: string): string {
  return (term || '')
    .replace(/\\/g, '\\\\')
    .replace(/%/g, '\\%')
    .replace(/_/g, '\\_');
}

export function buildLikePatterns(query: string): string[] {
  const tokens = tokenizeArchiveQuery(query);
  const patterns: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    patterns.push('%' + escapeSqlLikeTerm(tokens[i]) + '%');
  }
  return patterns;
}

function isHighSurrogate(code: number): boolean {
  return code >= 0xd800 && code <= 0xdbff;
}

function isLowSurrogate(code: number): boolean {
  return code >= 0xdc00 && code <= 0xdfff;
}

interface LowerTextMap {
  readonly lower: string;
  readonly startOffsets: number[];
  readonly endOffsets: number[];
}

function buildLowerTextMap(text: string): LowerTextMap {
  let lower = '';
  const startOffsets: number[] = [];
  const endOffsets: number[] = [];
  for (let i = 0; i < text.length; ) {
    const code = text.charCodeAt(i);
    const step = isHighSurrogate(code) && i + 1 < text.length && isLowSurrogate(text.charCodeAt(i + 1)) ? 2 : 1;
    const origEnd = i + step;
    const low = text.slice(i, origEnd).toLowerCase();
    for (let k = 0; k < low.length; k++) {
      startOffsets.push(i);
      endOffsets.push(origEnd);
    }
    lower += low;
    i = origEnd;
  }
  return { lower, startOffsets, endOffsets };
}

export function archiveHitSearchRanges(text: string, tokens: readonly string[]): number[][] {
  if (!text || tokens.length === 0) return [];
  const mapped = buildLowerTextMap(text);
  const lower = mapped.lower;
  const rawRanges: number[][] = [];
  for (let t = 0; t < tokens.length; t++) {
    const tok = tokens[t].toLowerCase();
    if (!tok) continue;
    let from = 0;
    while (from < lower.length) {
      const idx = lower.indexOf(tok, from);
      if (idx < 0) break;
      const lastIdx = idx + tok.length - 1;
      rawRanges.push([mapped.startOffsets[idx], mapped.endOffsets[lastIdx]]);
      from = idx + tok.length;
    }
  }
  if (rawRanges.length <= 1) return rawRanges;
  rawRanges.sort((a: number[], b: number[]) => (a[0] - b[0]) || (a[1] - b[1]));
  const merged: number[][] = [rawRanges[0]];
  for (let i = 1; i < rawRanges.length; i++) {
    const prev = merged[merged.length - 1];
    const curr = rawRanges[i];
    if (curr[0] <= prev[1]) {
      if (curr[1] > prev[1]) prev[1] = curr[1];
    } else {
      merged.push(curr);
    }
  }
  return merged;
}

export interface ArchiveSnippetResult {
  readonly snippet: string;
  readonly ranges: number[][];
}

export function extractArchiveSnippet(
  text: string,
  tokens: readonly string[],
  maxLen: number = 140
): ArchiveSnippetResult {
  const clean = (text || '').replace(/\s+/g, ' ').trim();
  if (!clean) return { snippet: '', ranges: [] };
  const cap = Math.max(40, Math.floor(maxLen));
  if (clean.length <= cap) {
    return {
      snippet: clean,
      ranges: archiveHitSearchRanges(clean, tokens)
    };
  }
  const mapped = buildLowerTextMap(clean);
  const lower = mapped.lower;
  let firstMatch = -1;
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i].toLowerCase();
    if (!tok) continue;
    const idx = lower.indexOf(tok);
    if (idx >= 0) {
      const origIdx = mapped.startOffsets[idx];
      if (firstMatch < 0 || origIdx < firstMatch) {
        firstMatch = origIdx;
      }
    }
  }
  const lead = Math.floor(cap * 0.3);
  let start = firstMatch > lead ? firstMatch - lead : 0;
  let end = start + cap;
  if (end > clean.length) {
    end = clean.length;
    start = Math.max(0, end - cap);
  }
  if (start > 0 && start < clean.length && isLowSurrogate(clean.charCodeAt(start)) && isHighSurrogate(clean.charCodeAt(start - 1))) {
    start++;
  }
  if (end > start && end < clean.length && isLowSurrogate(clean.charCodeAt(end)) && isHighSurrogate(clean.charCodeAt(end - 1))) {
    end--;
  }
  let slice = clean.slice(start, end);
  if (start > 0) slice = '…' + slice;
  if (end < clean.length) slice = slice + '…';
  return {
    snippet: slice,
    ranges: archiveHitSearchRanges(slice, tokens)
  };
}

export function scoreArchiveCandidate(
  title: string,
  body: string,
  tokens: readonly string[],
  timestamp: number,
  nowMs: number = Date.now(),
  kind: ArchiveSearchKind = 'message'
): number {
  if (tokens.length === 0) return 0;
  const lowTitle = (title || '').toLowerCase();
  const lowBody = (body || '').toLowerCase();
  let matchedCount = 0;
  let score = 0;

  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    const inTitle = lowTitle.includes(tok);
    const inBody = lowBody.includes(tok);
    if (!inTitle && !inBody) continue;
    matchedCount++;
    if (inTitle) {
      score += lowTitle === tok ? 60 : lowTitle.startsWith(tok) ? 40 : 28;
    }
    if (inBody) {
      score += 16;
    }
  }

  if (matchedCount === 0) return 0;
  if (matchedCount === tokens.length) {
    score += 25;
  }
  if (kind === 'conversation') score += 6;
  else if (kind === 'knowledge') score += 4;

  if (Number.isFinite(timestamp) && timestamp > 0) {
    const ageDays = Math.max(0, (nowMs - timestamp) / 86400000);
    const recencyBoost = Math.max(0, 10 - Math.min(10, ageDays * 0.5));
    score += recencyBoost;
  }
  return Math.round(score * 100) / 100;
}

export function rankArchiveHits(
  candidates: readonly ArchiveSearchCandidate[],
  query: string,
  limit: number = ARCHIVE_DEFAULT_SEARCH_LIMIT,
  nowMs: number = Date.now()
): ArchiveSearchHit[] {
  const tokens = tokenizeArchiveQuery(query);
  if (tokens.length === 0 || candidates.length === 0) return [];
  const cap = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : ARCHIVE_DEFAULT_SEARCH_LIMIT;
  const deduped = new Map<string, ArchiveSearchHit>();

  for (let i = 0; i < candidates.length; i++) {
    const c = candidates[i];
    const score = scoreArchiveCandidate(c.title, c.body, tokens, c.timestamp, nowMs, c.kind);
    if (score <= 0) continue;
    const excerptSource = c.body || c.title;
    const extracted = extractArchiveSnippet(excerptSource, tokens);
    const dedupKey = JSON.stringify([c.scope, c.kind, c.chatKey, c.refId]);
    const existing = deduped.get(dedupKey);
    if (!existing || score > existing.score || (score === existing.score && c.timestamp > existing.timestamp)) {
      deduped.set(dedupKey, {
        scope: c.scope,
        kind: c.kind,
        refId: c.refId,
        chatKey: c.chatKey,
        title: c.title,
        body: c.body,
        role: c.role,
        seq: c.seq,
        timestamp: c.timestamp,
        score,
        snippet: extracted.snippet,
        ranges: extracted.ranges
      });
    }
  }

  const out = Array.from(deduped.values());
  out.sort((a: ArchiveSearchHit, b: ArchiveSearchHit) => {
    if (b.score !== a.score) return b.score - a.score;
    if (b.timestamp !== a.timestamp) return b.timestamp - a.timestamp;
    return a.refId.localeCompare(b.refId);
  });
  return out.slice(0, cap);
}
