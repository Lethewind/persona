/**
 * Pure TypeScript Unified Assistant Search & Runtime Archived Search helpers aligned with
 * `apple/Persona/Views/Assistant/AssistantChatSearch.swift`, `web/src/lib/runtime-search.ts`,
 * `web/src/lib/runtime-session.ts`, and `web/src/lib/archive-source.ts`.
 * Zero ArkUI dependencies so host Node test suites can import directly.
 */

import type { SearchTextPart } from './PhoneSearchExcerpt.ts';
import { phoneSearchExcerpt, searchHitRanges } from './PhoneSearchExcerpt.ts';

export const ASSISTANT_SEARCH_FEATURE = 'assistant_search';
export const RUNTIME_SEARCH_FEATURE = 'sessions_search';
export const ARCHIVE_SEARCH_FEATURE = 'agent_session_archives';
export const ASSISTANT_SEARCH_DEBOUNCE_MS = 200;
export const ASSISTANT_SEARCH_LIMIT = 30;
export const ASSISTANT_FULL_SEARCH_AGENT_CAP = 50;
export const RUNTIME_SEARCH_PAGE_SIZE = 40;
export const ARCHIVE_EXACT_LOOKUP_LIMIT = 50;
export const SHORT_SESSION_PREFIX_MIN = 8;

export type AssistantSearchScope = 'chats' | 'agents' | 'visual';

export interface ArchiveSourceMeta {
  readonly kind: string;
  readonly action?: string;
  readonly client?: string;
  readonly device?: string;
  readonly tool?: string;
  readonly extension?: string;
}

export interface AssistantSearchHit {
  readonly item_id: string;
  readonly seq: number;
  readonly role: string;
  readonly snippet: string;
  readonly ranges: number[][];
}

export interface AssistantSearchResult {
  readonly session_id: string;
  readonly machine_id: string;
  readonly title: string;
  readonly archived: boolean;
  readonly title_match: boolean;
  readonly hits: AssistantSearchHit[];
  readonly archive_source?: ArchiveSourceMeta;
}

export interface AssistantSearchAnswer {
  readonly results: AssistantSearchResult[];
  readonly partial: boolean;
}

export interface RuntimeSearchEvidence {
  readonly role: string;
  readonly before: string;
  readonly match: string;
  readonly after: string;
}

export interface RuntimeSessionSearchItem {
  readonly session_id: string;
  readonly machine_id: string;
  readonly manager: string;
  readonly title: string;
  readonly herdr_tab_name?: string;
  readonly last_text?: string;
  readonly updated_at?: string;
  readonly archived: boolean;
  readonly assistant: boolean;
  readonly is_subagent: boolean;
  readonly cwd?: string;
  readonly branch?: string;
  readonly state?: string;
  readonly score: number;
  readonly side?: string;
  readonly evidence?: RuntimeSearchEvidence;
  readonly archive_source?: ArchiveSourceMeta;
  readonly rawRecord: Record<string, Object>;
}

export interface RuntimeSessionSearchAnswer {
  readonly hits: RuntimeSessionSearchItem[];
  readonly has_more: boolean;
  readonly next_cursor: string;
  readonly revision: string;
  readonly total: number;
}

export interface AssistantSearchSessionInput {
  readonly id: string;
  readonly session_id: string;
  readonly machine_id: string;
  readonly title: string;
  readonly last_text?: string;
  readonly updated_at?: string;
  readonly archived?: boolean;
  readonly archive_source?: ArchiveSourceMeta;
  readonly assistant?: boolean;
  readonly is_subagent?: boolean;
  readonly cwd?: string;
  readonly branch?: string;
  readonly machine_name?: string;
  readonly main?: boolean;
  readonly herdr_tab_name?: string;
  readonly prefer_herdr_tab?: boolean;
  readonly state?: string;
}

export interface AssistantSearchMergedRow<T extends AssistantSearchSessionInput = AssistantSearchSessionInput> {
  readonly session: T;
  readonly hit?: AssistantSearchHit;
}

export interface AssistantSearchScheduleContext {
  readonly query: string;
  readonly scope: AssistantSearchScope;
  readonly connected: boolean;
  readonly supportsRemote: boolean;
  readonly hubKey: string;
  readonly fetcher: (query: string) => Promise<AssistantSearchAnswer>;
  readonly onResult: (query: string, answer: AssistantSearchAnswer | undefined, failed: boolean) => void;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function cleanString(value: Object | undefined): string {
  return typeof value === 'string' ? value.trim() : '';
}

function rawString(value: Object | undefined): string {
  return typeof value === 'string' ? value : '';
}

function sessionTimestamp(item: AssistantSearchSessionInput): number {
  const ms = Date.parse(item.updated_at || '');
  return Number.isFinite(ms) ? ms : 0;
}

function sessionKeyOf(item: AssistantSearchSessionInput): string {
  return (item.session_id || item.id || '').trim();
}

export function parseArchiveSource(value: Object | undefined | null): ArchiveSourceMeta | undefined {
  const rec = asRecord(value);
  const kind = cleanString(rec['kind']);
  if (!kind) return undefined;
  return {
    kind,
    action: cleanString(rec['action']) || undefined,
    client: cleanString(rec['client']) || undefined,
    device: cleanString(rec['device']) || undefined,
    tool: cleanString(rec['tool']) || undefined,
    extension: cleanString(rec['extension']) || undefined
  };
}

export function archiveSourceTranslationSpec(src: ArchiveSourceMeta | undefined): { key: string; param?: string } {
  if (!src || !src.kind) return { key: '' };
  const whereParts: string[] = [];
  if (src.client) {
    const low = src.client.toLowerCase();
    if (low === 'web') whereParts.push('Web');
    else if (low === 'harmony' || low === 'harmony-app') whereParts.push('HarmonyOS');
    else if (low === 'ios' || low === 'ios-app') whereParts.push('iOS');
    else if (low === 'macos' || low === 'macos-app') whereParts.push('macOS');
    else if (low === 'android' || low === 'android-app') whereParts.push('Android');
    else whereParts.push(src.client);
  }
  if (src.device) whereParts.push(src.device);
  const where = whereParts.join(' · ');

  if (src.kind === 'user') {
    if (src.action === 'archive_close') {
      return where ? { key: 'archive_source_user_close_at', param: where } : { key: 'archive_source_user_close' };
    }
    if (src.action === 'force_archive') {
      return where ? { key: 'archive_source_user_force_at', param: where } : { key: 'archive_source_user_force' };
    }
    return where ? { key: 'archive_source_user_at', param: where } : { key: 'archive_source_user' };
  }
  if (src.kind === 'space_close') {
    return where ? { key: 'archive_source_space_close_at', param: where } : { key: 'archive_source_space_close' };
  }
  if (src.kind === 'assistant') {
    return src.tool ? { key: 'archive_source_assistant_tool', param: src.tool } : { key: 'archive_source_assistant' };
  }
  if (src.kind === 'idle_api') {
    if (src.extension) return { key: 'archive_source_idle_extension', param: src.extension };
    return where ? { key: 'archive_source_idle_at', param: where } : { key: 'archive_source_idle' };
  }
  if (src.kind === 'auto_closed') return { key: 'archive_source_auto_closed' };
  if (src.kind === 'task_retired') return { key: 'archive_source_task_retired' };
  if (src.kind === 'auto_active') return { key: 'archive_source_auto_active' };
  return { key: '' };
}

const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function isShortArchivedSessionPrefix(sessionId: string): boolean {
  return sessionId.length >= SHORT_SESSION_PREFIX_MIN && !UUID_PATTERN.test(sessionId) && !sessionId.includes('/');
}

export function runtimeSessionExactLookupPath(
  machineId: string,
  sessionId: string,
  includeArchived: boolean
): string {
  const query =
    'summary=0&limit=' +
    String(ARCHIVE_EXACT_LOOKUP_LIMIT) +
    '&machine_id=' +
    encodeURIComponent(machineId) +
    '&session_id=' +
    encodeURIComponent(sessionId) +
    (includeArchived ? '&include_archived=1' : '');
  return '/api/v1/sessions?' + query;
}

export function runtimeAgentSearchPath(
  query: string,
  limit: number = RUNTIME_SEARCH_PAGE_SIZE,
  includeArchived: boolean = true,
  cursor?: string,
  manager?: string
): string {
  const q = (query || '').trim();
  const safeLimit = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : RUNTIME_SEARCH_PAGE_SIZE;
  let path = '/api/v1/sessions?search=' + encodeURIComponent(q) + '&summary=1&roots=1&limit=' + String(safeLimit);
  if (includeArchived) path += '&include_archived=1';
  if (cursor) path += '&cursor=' + encodeURIComponent(cursor);
  if (manager) path += '&manager=' + encodeURIComponent(manager);
  return path;
}

export function assistantSearchPath(
  query: string,
  limit: number = ASSISTANT_SEARCH_LIMIT,
  includeArchived: boolean = false
): string {
  const q = (query || '').trim();
  const safeLimit = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : ASSISTANT_SEARCH_LIMIT;
  return '/api/v1/assistant/search?q=' + encodeURIComponent(q) + '&limit=' + String(safeLimit) +
    (includeArchived ? '&include_archived=1' : '');
}

const EVIDENCE_ROLES = new Set<string>(['user', 'agent', 'error', 'title']);

export function parseRuntimeSessionSearchAnswer(raw: Record<string, Object>): RuntimeSessionSearchAnswer | undefined {
  if (!Array.isArray(raw['sessions']) || raw['search_hits'] === undefined) return undefined;
  const rawSessions = raw['sessions'] as Object[];
  if (rawSessions.length > RUNTIME_SEARCH_PAGE_SIZE) return undefined;
  const searchHits = asRecord(raw['search_hits']);
  if (!searchHits || typeof raw['has_more'] !== 'boolean' || typeof raw['revision'] !== 'string' || !raw['revision']) {
    return undefined;
  }
  const totalRaw = raw['total'];
  if (typeof totalRaw !== 'number' || !Number.isSafeInteger(totalRaw) || (totalRaw as number) < rawSessions.length) {
    return undefined;
  }
  const hasMore = raw['has_more'] as boolean;
  const nextCursor = typeof raw['next_cursor'] === 'string' ? (raw['next_cursor'] as string) : '';
  if (hasMore && (!nextCursor || rawSessions.length === 0)) return undefined;

  const seen = new Set<string>();
  const hits: RuntimeSessionSearchItem[] = [];
  for (const item of rawSessions) {
    const rec = asRecord(item);
    const machineId = cleanString(rec['machine_id'] ?? rec['machine']);
    const sessionId = cleanString(rec['session_id'] ?? rec['id']);
    if (!machineId || !sessionId || rec['assistant'] === true) return undefined;
    const identity = machineId + '/' + sessionId;
    const match = asRecord(searchHits[identity]);
    const score = typeof match['score'] === 'number' ? (match['score'] as number) : 0;
    if (seen.has(identity) || !Object.keys(match).length || !Number.isFinite(score) || score <= 0 || score > 200) {
      return undefined;
    }
    seen.add(identity);
    let evidence: RuntimeSearchEvidence | undefined = undefined;
    if (match['evidence'] !== undefined) {
      const ev = asRecord(match['evidence']);
      const role = cleanString(ev['role']);
      const before = rawString(ev['before']);
      const matchText = rawString(ev['match']);
      const after = rawString(ev['after']);
      if (!EVIDENCE_ROLES.has(role) || before.length > 512 || matchText.length > 2048 || after.length > 512) {
        return undefined;
      }
      evidence = { role, before, match: matchText, after };
    }
    const side = typeof match['hit_session_id'] === 'string' ? (match['hit_session_id'] as string) : undefined;
    hits.push({
      session_id: sessionId,
      machine_id: machineId,
      manager: cleanString(rec['manager'] ?? rec['manager_id']),
      title: rawString(rec['title']),
      herdr_tab_name: rawString(rec['herdr_tab_name']) || undefined,
      last_text: rawString(rec['last_text']) || undefined,
      updated_at: rawString(rec['updated_at'] ?? rec['last_at']) || undefined,
      archived: rec['archived'] === true,
      assistant: rec['assistant'] === true,
      is_subagent: rec['is_subagent'] === true,
      cwd: rawString(rec['cwd']) || undefined,
      branch: rawString(rec['git_branch'] ?? rec['branch']) || undefined,
      state: cleanString(rec['status'] ?? rec['state']) || undefined,
      score,
      side,
      evidence,
      archive_source: parseArchiveSource(rec['archive_source']),
      rawRecord: rec
    });
  }
  if (Object.keys(searchHits).some((key: string) => !seen.has(key))) {
    return undefined;
  }
  return {
    hits,
    has_more: hasMore,
    next_cursor: nextCursor,
    revision: raw['revision'] as string,
    total: totalRaw as number
  };
}

export function parseAssistantSearchAnswer(raw: Record<string, Object>): AssistantSearchAnswer {
  const rawResults = Array.isArray(raw['results']) ? (raw['results'] as Object[]) : [];
  const results: AssistantSearchResult[] = [];
  for (const item of rawResults) {
    const rec = asRecord(item);
    const sessionId = cleanString(rec['session_id']);
    const machineId = cleanString(rec['machine_id']);
    if (!sessionId || !machineId) continue;
    const rawHits = Array.isArray(rec['hits']) ? (rec['hits'] as Object[]) : [];
    const hits: AssistantSearchHit[] = [];
    for (const h of rawHits) {
      const hitRec = asRecord(h);
      const itemId = cleanString(hitRec['item_id']);
      const snippet = rawString(hitRec['snippet']);
      if (!itemId && !snippet) continue;
      const seqRaw = hitRec['seq'];
      const seq = typeof seqRaw === 'number' && Number.isFinite(seqRaw) ? Math.floor(seqRaw) : 0;
      hits.push({
        item_id: itemId,
        seq,
        role: cleanString(hitRec['role']),
        snippet,
        ranges: searchHitRanges(hitRec['ranges'])
      });
    }
    results.push({
      session_id: sessionId,
      machine_id: machineId,
      title: rawString(rec['title']),
      archived: rec['archived'] === true,
      title_match: rec['title_match'] === true,
      hits,
      archive_source: parseArchiveSource(rec['archive_source'])
    });
  }
  return {
    results,
    partial: raw['partial'] === true
  };
}

export function localAssistantChatMatches<T extends AssistantSearchSessionInput>(
  conversations: readonly T[],
  query: string
): T[] {
  const words = (query || '').trim().toLowerCase().split(/\s+/).filter((w: string) => !!w);
  const filtered = conversations.filter((item: T) => {
    if (item.archived) return false;
    if (words.length === 0) return true;
    const haystack = [item.title || '', item.last_text || ''].join(' ').toLowerCase();
    return words.every((word: string) => haystack.includes(word));
  });
  return filtered.slice().sort((a: T, b: T) => sessionTimestamp(b) - sessionTimestamp(a));
}

export function localAgentSearchMatches<T extends AssistantSearchSessionInput>(
  sessions: readonly T[],
  query: string,
  limit: number = ASSISTANT_FULL_SEARCH_AGENT_CAP
): T[] {
  const words = (query || '').trim().toLowerCase().split(/\s+/).filter((w: string) => !!w);
  const filtered = sessions.filter((item: T) => {
    if (item.assistant || item.is_subagent || item.archived) return false;
    if (words.length === 0) return true;
    const haystack = [
      item.title || '',
      item.herdr_tab_name || '',
      item.last_text || '',
      item.cwd || '',
      item.branch || '',
      item.machine_name || '',
      item.machine_id || ''
    ].join(' ').toLowerCase();
    return words.every((word: string) => haystack.includes(word));
  });
  return filtered
    .slice()
    .sort((a: T, b: T) => sessionTimestamp(b) - sessionTimestamp(a))
    .slice(0, Math.max(1, limit));
}

/**
 * Ports `AssistantSearchMerge.rows(local:answer:known:)`:
 * manager results first (each with its newest hit unless `title_match`),
 * followed by local matches not already returned.
 */
export function mergeAssistantSearchRows<T extends AssistantSearchSessionInput>(
  local: readonly T[],
  answer: AssistantSearchAnswer | undefined,
  known: readonly T[]
): AssistantSearchMergedRow<T>[] {
  if (!answer) {
    return local.map((session: T): AssistantSearchMergedRow<T> => ({ session }));
  }
  const byMachineAndId = new Map<string, T>();
  const byId = new Map<string, T>();
  for (const item of known) {
    const sid = sessionKeyOf(item);
    if (!sid) continue;
    const machineKey = (item.machine_id || '') + '|' + sid;
    if (!byMachineAndId.has(machineKey)) byMachineAndId.set(machineKey, item);
    if (!byId.has(sid)) byId.set(sid, item);
  }

  const seenKeys = new Set<string>();
  const rows: AssistantSearchMergedRow<T>[] = [];
  for (const res of answer.results) {
    let matched = byMachineAndId.get(res.machine_id + '|' + res.session_id);
    if (!matched) {
      const fallback = byId.get(res.session_id);
      if (fallback && (!res.machine_id || !fallback.machine_id || fallback.machine_id === res.machine_id)) {
        matched = fallback;
      }
    }
    if (!matched) continue;
    const rowKey = (matched.machine_id || res.machine_id) + '|' + sessionKeyOf(matched);
    if (seenKeys.has(rowKey)) continue;
    seenKeys.add(rowKey);
    const hit = res.title_match ? undefined : res.hits[0];
    rows.push({ session: matched, hit });
  }
  for (const item of local) {
    const rowKey = (item.machine_id || '') + '|' + sessionKeyOf(item);
    if (seenKeys.has(rowKey)) continue;
    seenKeys.add(rowKey);
    rows.push({ session: item });
  }
  return rows;
}

export function assistantSearchLead(fontScale: number): number {
  if (fontScale <= 1) return 8;
  if (fontScale <= 21 / 17) return 5;
  return 2;
}

export interface FormattedSearchSnippet {
  readonly text: string;
  readonly ranges: number[][];
}

/**
 * Strips Markdown formatting syntax (`**`, `__`, `*`, `` ` ``, leading `#+ `) character-by-character
 * using a `rawIndex -> cleanIndex` index map so `[start, end)` highlight ranges align accurately
 * with the clean plain text.
 */
export function formatSearchSnippet(
  snippet: string,
  ranges: readonly number[][]
): FormattedSearchSnippet {
  const raw = typeof snippet === 'string' ? snippet : '';
  const n = raw.length;
  const rawToClean: number[] = new Array<number>(n + 1);
  let clean = '';
  let i = 0;

  while (i < n) {
    rawToClean[i] = clean.length;
    if (i === 0 || raw[i - 1] === '\n') {
      const heading = /^#{1,6}[ \t]+/.exec(raw.slice(i));
      if (heading) {
        const len = heading[0].length;
        for (let k = 0; k < len; k++) {
          rawToClean[i + k] = clean.length;
        }
        i += len;
        continue;
      }
    }
    if ((raw[i] === '*' && i + 1 < n && raw[i + 1] === '*') || (raw[i] === '_' && i + 1 < n && raw[i + 1] === '_')) {
      rawToClean[i] = clean.length;
      rawToClean[i + 1] = clean.length;
      i += 2;
      continue;
    }
    if (raw[i] === '*' || raw[i] === '`') {
      rawToClean[i] = clean.length;
      i += 1;
      continue;
    }
    clean += raw[i];
    i += 1;
  }
  rawToClean[n] = clean.length;

  const mapped: number[][] = [];
  if (Array.isArray(ranges)) {
    for (const pair of ranges) {
      if (!Array.isArray(pair) || pair.length !== 2) continue;
      const rawStart = pair[0];
      const rawEnd = pair[1];
      if (!Number.isSafeInteger(rawStart) || !Number.isSafeInteger(rawEnd)) continue;
      const s = Math.max(0, Math.min(n, rawStart));
      const e = Math.max(0, Math.min(n, rawEnd));
      if (s >= e) continue;
      const cleanStart = rawToClean[s];
      const cleanEnd = rawToClean[e];
      if (cleanStart < cleanEnd) {
        mapped.push([cleanStart, cleanEnd]);
      }
    }
  }

  return { text: clean, ranges: mapped };
}

export function assistantSearchSnippetParts(
  snippet: string,
  ranges: readonly number[][],
  fontScale: number = 1
): SearchTextPart[] {
  const formatted = formatSearchSnippet(snippet, ranges);
  return phoneSearchExcerpt(formatted.text, formatted.ranges, fontScale);
}

/**
 * Debounced, sequence-guarded coordinator for `GET /api/v1/assistant/search`.
 * Caches hubs returning 404 so older hubs stay on local matching without repeated errors.
 */
export class AssistantSearchDebouncer {
  private sequence: number = 0;
  private timer: number = -1;
  private answeredQuery: string = '';
  private answeredHubKey: string = '';
  private currentAnswer: AssistantSearchAnswer | undefined = undefined;
  private unsupportedHubs: Set<string> = new Set<string>();
  private readonly delayMs: number;

  constructor(delayMs: number = ASSISTANT_SEARCH_DEBOUNCE_MS) {
    this.delayMs = delayMs;
  }

  answerFor(query: string, hubKey?: string): AssistantSearchAnswer | undefined {
    const q = (query || '').trim();
    if (!q || q !== this.answeredQuery) return undefined;
    if (hubKey !== undefined && hubKey !== this.answeredHubKey) return undefined;
    return this.currentAnswer;
  }

  isUnsupported(hubKey: string): boolean {
    return !!hubKey && this.unsupportedHubs.has(hubKey);
  }

  clearUnsupported(hubKey?: string): void {
    if (hubKey) this.unsupportedHubs.delete(hubKey);
    else this.unsupportedHubs.clear();
  }

  cancel(): void {
    this.sequence++;
    if (this.timer !== -1) {
      clearTimeout(this.timer);
      this.timer = -1;
    }
    this.answeredQuery = '';
    this.answeredHubKey = '';
    this.currentAnswer = undefined;
  }

  schedule(ctx: AssistantSearchScheduleContext): boolean {
    if (this.timer !== -1) {
      clearTimeout(this.timer);
      this.timer = -1;
    }
    this.sequence++;
    const token = this.sequence;
    const q = (ctx.query || '').trim();
    if (ctx.hubKey !== this.answeredHubKey) {
      this.answeredQuery = '';
      this.answeredHubKey = '';
      this.currentAnswer = undefined;
    }
    if (!q || ctx.scope !== 'chats' || !ctx.connected || !ctx.supportsRemote || this.isUnsupported(ctx.hubKey)) {
      this.answeredQuery = '';
      this.answeredHubKey = '';
      this.currentAnswer = undefined;
      ctx.onResult(q, undefined, false);
      return false;
    }
    this.timer = setTimeout(() => {
      this.timer = -1;
      if (token !== this.sequence) return;
      Promise.resolve().then(() => ctx.fetcher(q)).then((answer: AssistantSearchAnswer) => {
        if (token !== this.sequence) return;
        this.answeredQuery = q;
        this.answeredHubKey = ctx.hubKey;
        this.currentAnswer = answer;
        ctx.onResult(q, answer, false);
      }).catch((error: Object) => {
        if (token !== this.sequence) return;
        this.answeredQuery = '';
        this.answeredHubKey = '';
        this.currentAnswer = undefined;
        const rec = asRecord(error);
        const status = typeof rec['status'] === 'number' ? Number(rec['status']) : 0;
        const code = typeof rec['code'] === 'string' ? String(rec['code']) : '';
        const message = typeof rec['message'] === 'string' ? String(rec['message']) : '';
        if (
          status === 404 ||
          code === 'not_found' ||
          code === 'unsupported_feature' ||
          code === 'unsupported' ||
          message === 'not_found' ||
          message === 'unsupported_feature' ||
          message === 'unsupported'
        ) {
          if (ctx.hubKey) this.unsupportedHubs.add(ctx.hubKey);
          ctx.onResult(q, undefined, false);
          return;
        }
        ctx.onResult(q, undefined, true);
      });
    }, this.delayMs) as Object as number;
    return true;
  }
}
