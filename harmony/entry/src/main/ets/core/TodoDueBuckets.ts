/**
 * Pure-TS helpers for hub-provided To-do Due Buckets (`overdue`, `due_today`, `later`),
 * bounded `next_boundary` refresh timing, and older-hub client fallback projection.
 *
 * Intentionally avoids redeclaring generated wire schema types from `TodoBoardWire.ets`.
 */

export const DUE_BOUNDARY_GRACE_MS: number = 1000;
export const DUE_BOUNDARY_RETRY_MS: number = 60000;
export const DUE_BOUNDARY_MAX_TRIES: number = 3;
export const DUE_BOUNDARY_MAX_STEP_MS: number = 6 * 60 * 60 * 1000;

export interface DueBucketGroupInput {
  readonly key: string;
  readonly totalCount: number;
  readonly visibleCount: number;
  readonly todoIds: readonly string[];
}

export interface DueBucketItemMeta {
  readonly id: string;
  readonly hasDue: boolean;
  readonly done: boolean;
  readonly failedStart: boolean;
  readonly someday?: boolean;
  readonly allDay?: boolean;
  readonly dueDayMs?: number;
  readonly dueAtMs: number;
  readonly dueEndMs: number;
}

export interface DueProjectedBucket {
  readonly key: string;
  readonly titleKey: string;
  readonly displayCount: number;
  readonly ids: readonly string[];
}

export interface DueBucketProjectionOutcome {
  readonly buckets: readonly DueProjectedBucket[];
  readonly bucketedIds: readonly string[];
  readonly undatedIds: readonly string[];
  readonly undatedCount: number;
  readonly usedServerBuckets: boolean;
}

export function dueBucketTitleKey(key: string): string {
  if (key === 'overdue') return 'todo_due_group_overdue';
  if (key === 'due_today') return 'todo_due_group_due_today';
  if (key === 'later') return 'todo_due_group_later';
  return key;
}

export function parseDueBoundaryMs(raw: string | undefined): number | undefined {
  const trimmed = (raw || '').trim();
  if (!trimmed) return undefined;
  const ms = Date.parse(trimmed);
  return Number.isFinite(ms) ? ms : undefined;
}

/**
 * Computes the next wait duration (in ms) before refreshing after `boundaryIso`:
 * - > 6h remaining: step by 6h and re-check clock without hammering the hub
 * - 0..6h remaining: wake 1s (`DUE_BOUNDARY_GRACE_MS`) after the boundary
 * - <= 0 remaining: 1s grace on `tried === 0`, then 60s retry up to `DUE_BOUNDARY_MAX_TRIES`, then stop (`undefined`)
 */
export function computeDueBoundaryWaitMs(
  boundaryIso: string | undefined,
  nowMs: number,
  tried: number
): number | undefined {
  const boundaryMs = parseDueBoundaryMs(boundaryIso);
  if (boundaryMs === undefined) return undefined;
  const left = boundaryMs - nowMs;
  if (left > DUE_BOUNDARY_MAX_STEP_MS) return DUE_BOUNDARY_MAX_STEP_MS;
  if (left > 0) return left + DUE_BOUNDARY_GRACE_MS;
  if (tried <= 0) return DUE_BOUNDARY_GRACE_MS;
  if (tried < DUE_BOUNDARY_MAX_TRIES) return DUE_BOUNDARY_RETRY_MS;
  return undefined;
}

/**
 * Joins hub-authored `board.due.groups` against the loaded/filtered rows in exact hub order.
 * Skips unknown bucket keys, empty buckets, duplicate IDs, and invisible IDs.
 * Uses hub `totalCount` when `!narrowed`, otherwise the visible row count.
 */
export function projectDueBuckets(
  groups: readonly DueBucketGroupInput[],
  knownKeys: readonly string[],
  items: readonly DueBucketItemMeta[],
  narrowed: boolean
): DueBucketProjectionOutcome {
  const known = new Set<string>(knownKeys);
  const byId = new Map<string, DueBucketItemMeta>();
  for (const item of items) {
    if (item.id) byId.set(item.id, item);
  }

  const seen = new Set<string>();
  const buckets: DueProjectedBucket[] = [];
  const bucketedIds: string[] = [];
  const undatedIds: string[] = [];

  for (const group of groups) {
    if (!known.has(group.key)) continue;
    const ids: string[] = [];
    for (const id of group.todoIds) {
      if (!id || seen.has(id)) continue;
      const item = byId.get(id);
      if (!item) continue;
      seen.add(id);
      ids.push(id);
      bucketedIds.push(id);
      if (!item.hasDue && !item.someday && (!item.done || item.failedStart)) {
        undatedIds.push(id);
      }
    }
    if (ids.length === 0) continue;
    const displayCount = !narrowed && Number.isFinite(group.totalCount) && group.totalCount >= ids.length
      ? group.totalCount
      : ids.length;
    buckets.push({
      key: group.key,
      titleKey: dueBucketTitleKey(group.key),
      displayCount,
      ids
    });
  }

  return {
    buckets,
    bucketedIds,
    undatedIds,
    undatedCount: undatedIds.length,
    usedServerBuckets: true
  };
}

/**
 * Deterministic client-side due bucket fallback used only when connecting to an older hub
 * that omits `board.due`. Open items are placed into `overdue`, `due_today`, or `later`
 * (with undated open items appended to `later` and tracked in `undatedIds`).
 */
export function projectFallbackDueBuckets(
  items: readonly DueBucketItemMeta[],
  nowMs: number
): DueBucketProjectionOutcome {
  const nowDate = new Date(nowMs);
  const tomorrowStart = new Date(
    nowDate.getFullYear(),
    nowDate.getMonth(),
    nowDate.getDate() + 1,
    0,
    0,
    0,
    0
  ).getTime();

  const overdue: DueBucketItemMeta[] = [];
  const dueToday: DueBucketItemMeta[] = [];
  const laterDated: DueBucketItemMeta[] = [];
  const laterUndated: DueBucketItemMeta[] = [];

  for (const item of items) {
    if (!item.id || item.someday || (item.done && !item.failedStart)) continue;
    if (!item.hasDue || !Number.isFinite(item.dueEndMs)) {
      laterUndated.push(item);
      continue;
    }
    if (item.dueEndMs <= nowMs) {
      overdue.push(item);
    } else if (Number.isFinite(item.dueAtMs) && item.dueAtMs < tomorrowStart) {
      dueToday.push(item);
    } else {
      laterDated.push(item);
    }
  }

  overdue.sort((a: DueBucketItemMeta, b: DueBucketItemMeta) => b.dueEndMs - a.dueEndMs);
  const compareSoonest = (a: DueBucketItemMeta, b: DueBucketItemMeta): number => {
    const aDay = a.dueDayMs !== undefined && Number.isFinite(a.dueDayMs) ? a.dueDayMs : a.dueAtMs;
    const bDay = b.dueDayMs !== undefined && Number.isFinite(b.dueDayMs) ? b.dueDayMs : b.dueAtMs;
    if (aDay !== bDay) return aDay - bDay;
    const aTimed = a.allDay === true ? 0 : 1;
    const bTimed = b.allDay === true ? 0 : 1;
    if (aTimed !== bTimed) return aTimed - bTimed;
    return a.dueAtMs - b.dueAtMs;
  };
  dueToday.sort(compareSoonest);
  laterDated.sort(compareSoonest);

  const buckets: DueProjectedBucket[] = [];
  const bucketedIds: string[] = [];
  const pushBucket = (key: string, entries: readonly DueBucketItemMeta[]): void => {
    if (entries.length === 0) return;
    const ids = entries.map((entry: DueBucketItemMeta) => entry.id);
    for (const id of ids) bucketedIds.push(id);
    buckets.push({
      key,
      titleKey: dueBucketTitleKey(key),
      displayCount: ids.length,
      ids
    });
  };

  pushBucket('overdue', overdue);
  pushBucket('due_today', dueToday);
  pushBucket('later', laterDated.concat(laterUndated));

  const undatedIds = laterUndated.map((entry: DueBucketItemMeta) => entry.id);
  return {
    buckets,
    bucketedIds,
    undatedIds,
    undatedCount: undatedIds.length,
    usedServerBuckets: false
  };
}

export const PERSONAL_TODOS_FILTER_STORAGE_KEY: string = 'personalTodos.filter';
export const PERSONAL_TODOS_CALENDAR_DAY_STORAGE_KEY: string = 'personalTodos.calendar.day';
export const CORE_TASKS_FILTER_STORAGE_KEY: string = 'tasks.filter';
export const PERSONAL_TODOS_DUE_KEYS: readonly string[] = ['overdue', 'due_today', 'later'];

export interface PersonalTodoSearchable {
  readonly title: string;
  readonly notes?: string;
  readonly section?: string;
  readonly steps?: readonly string[];
}

/** Personal To-dos search (`#25601`): matches trimmed words against title, notes, section, and checklist steps. */
export function matchesPersonalTodoSearch(item: PersonalTodoSearchable, query: string): boolean {
  const needle = (query || '').trim().toLocaleLowerCase();
  if (!needle) return true;
  if ((item.title || '').toLocaleLowerCase().includes(needle)) return true;
  if ((item.notes || '').toLocaleLowerCase().includes(needle)) return true;
  if ((item.section || '').toLocaleLowerCase().includes(needle)) return true;
  if (item.steps) {
    for (const step of item.steps) {
      if ((step || '').toLocaleLowerCase().includes(needle)) return true;
    }
  }
  return false;
}

export interface PersonalDueSectionItem {
  readonly id: string;
}

export interface PersonalDueSectionResult<T extends PersonalDueSectionItem> {
  readonly key: string;
  readonly titleKey: string;
  readonly count: number;
  readonly items: readonly T[];
}

/**
 * Joins hub/module due groups (`overdue`, `due_today`, `later`) onto visible items in exact module order
 * (`#25695` / `#25915`), preserving total counts unless narrowed by search.
 */
export function projectPersonalDueSections<T extends PersonalDueSectionItem>(
  groups: readonly DueBucketGroupInput[],
  shown: readonly T[],
  narrowed: boolean
): PersonalDueSectionResult<T>[] {
  const byId = new Map<string, T>();
  for (const item of shown) {
    if (item.id && !byId.has(item.id)) byId.set(item.id, item);
  }
  const drawn = new Set<string>();
  const out: PersonalDueSectionResult<T>[] = [];
  for (const group of groups) {
    if (!PERSONAL_TODOS_DUE_KEYS.includes(group.key)) continue;
    const items: T[] = [];
    for (const id of group.todoIds) {
      if (!id || drawn.has(id)) continue;
      const item = byId.get(id);
      if (!item) continue;
      drawn.add(id);
      items.push(item);
    }
    if (items.length === 0) continue;
    const count = narrowed
      ? items.length
      : (Number.isFinite(group.totalCount) && group.totalCount >= items.length ? group.totalCount : items.length);
    out.push({
      key: group.key,
      titleKey: dueBucketTitleKey(group.key),
      count,
      items
    });
  }
  return out;
}

export interface ParsedCivilDay {
  readonly year: number;
  readonly month: number;
  readonly day: number;
}

/** Parses `"yyyy-MM-dd"` civil dates (`#25915` reopen-where-it-was). Rejects malformed or rollover dates. */
export function parseStoredCivilDay(raw: string | undefined | null): ParsedCivilDay | undefined {
  const clean = (raw || '').trim();
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(clean);
  if (!match) return undefined;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  if (!Number.isInteger(year) || !Number.isInteger(month) || !Number.isInteger(day) || month < 1 || month > 12 || day < 1 || day > 31) {
    return undefined;
  }
  const check = new Date(year, month - 1, day, 12, 0, 0, 0);
  if (check.getFullYear() !== year || check.getMonth() !== month - 1 || check.getDate() !== day) {
    return undefined;
  }
  return { year, month, day };
}

export function formatStoredCivilDay(dateOrMs: Date | number): string {
  const date = typeof dateOrMs === 'number' ? new Date(dateOrMs) : dateOrMs;
  if (!Number.isFinite(date.getTime())) return '';
  const y = String(date.getFullYear()).padStart(4, '0');
  const m = String(date.getMonth() + 1).padStart(2, '0');
  const d = String(date.getDate()).padStart(2, '0');
  return y + '-' + m + '-' + d;
}

/**
 * Resolves the calendar day anchor when reopening Personal To-dos (`#25915`):
 * returns `openedAtMs` when nothing valid is saved or the saved day is already today;
 * otherwise returns noon local time on the remembered civil day so DST transitions stay stable.
 */
export function resolveRememberedCalendarAnchor(savedDay: string | undefined | null, openedAtMs: number): number {
  const parsed = parseStoredCivilDay(savedDay);
  if (!parsed) return openedAtMs;
  const today = new Date(openedAtMs);
  if (today.getFullYear() === parsed.year && today.getMonth() + 1 === parsed.month && today.getDate() === parsed.day) {
    return openedAtMs;
  }
  return new Date(parsed.year, parsed.month - 1, parsed.day, 12, 0, 0, 0).getTime();
}

export function normalizeRememberedTodoFilter(
  raw: string | undefined | null,
  allowed: readonly string[],
  fallback: string
): string {
  const clean = (raw || '').trim();
  return clean && allowed.includes(clean) ? clean : fallback;
}

export function isTodoItemOverdue(
  dueByMs: number,
  isDone: boolean,
  nowMs: number,
  inOverdueBucket: boolean = false
): boolean {
  if (isDone) return false;
  if (inOverdueBucket) return true;
  return Number.isFinite(dueByMs) && dueByMs < nowMs;
}

export interface DueGroupsWireItem {
  readonly id: string;
  readonly due_at?: string;
  readonly due_date?: string;
  readonly open?: boolean;
  readonly done_at?: string;
  readonly someday_until?: string;
}

export interface DueGroupsWireGroup {
  readonly key: 'overdue' | 'due_today' | 'later';
  readonly total_count: number;
  readonly visible_count: number;
  readonly todo_ids: string[];
}

export interface DueGroupsWireOutput {
  readonly groups: DueGroupsWireGroup[];
  readonly next_boundary?: string;
  readonly zone: string;
}

interface ZonedCivilParts {
  readonly year: number;
  readonly month: number;
  readonly day: number;
  readonly hour: number;
  readonly minute: number;
  readonly second: number;
}

const zonedFormatterCache = new Map<string, Intl.DateTimeFormat>();

function getZonedFormatter(timeZone: string): Intl.DateTimeFormat {
  let fmt = zonedFormatterCache.get(timeZone);
  if (!fmt) {
    fmt = new Intl.DateTimeFormat('en-US', {
      timeZone,
      hourCycle: 'h23',
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit'
    });
    zonedFormatterCache.set(timeZone, fmt);
  }
  return fmt;
}

function resolveZoneName(zone?: string): string {
  const trimmed = (zone || '').trim();
  if (!trimmed || trimmed === 'Local') {
    try {
      const localTz = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
      getZonedFormatter(localTz);
      return localTz;
    } catch (_) {
      return 'UTC';
    }
  }
  try {
    getZonedFormatter(trimmed);
    return trimmed;
  } catch (_) {
    return 'UTC';
  }
}

function zonedPartsAt(utcMs: number, timeZone: string): ZonedCivilParts {
  const parts = getZonedFormatter(timeZone).formatToParts(new Date(utcMs));
  let year = 0;
  let month = 1;
  let day = 1;
  let hour = 0;
  let minute = 0;
  let second = 0;
  for (const part of parts) {
    if (part.type === 'year') year = Number(part.value);
    else if (part.type === 'month') month = Number(part.value);
    else if (part.type === 'day') day = Number(part.value);
    else if (part.type === 'hour') hour = Number(part.value) % 24;
    else if (part.type === 'minute') minute = Number(part.value);
    else if (part.type === 'second') second = Number(part.value);
  }
  return { year, month, day, hour, minute, second };
}

function zonedOffsetMinutes(utcMs: number, timeZone: string): number {
  const p = zonedPartsAt(utcMs, timeZone);
  const asUtc = Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second);
  const truncatedUtc = Math.floor(utcMs / 1000) * 1000;
  return Math.round((asUtc - truncatedUtc) / 60000);
}

/** Places the Hub's civil day and clock time in the device calendar grid. */
export function calendarDisplayTime(day: string, dueAt: string, zone: string): number {
  const cell = new Date(day + 'T00:00:00');
  if (!dueAt) return cell.getTime();
  const parsedMs = Date.parse(dueAt);
  if (!Number.isFinite(parsedMs)) return cell.getTime();
  const time = zonedPartsAt(parsedMs, resolveZoneName(zone));
  return cell.setHours(time.hour, time.minute, time.second, 0);
}

/** Converts a selected cell and clock slot to an instant in the calendar's zone. */
export function calendarSlotInstant(day: number, minute: number, second: number, zone: string = ''): string {
  const date = new Date(day);
  if (!zone || zone === 'Local') {
    date.setHours(0, minute, second, 0);
    return date.toISOString();
  }
  const tz = resolveZoneName(zone);
  const wall = Date.UTC(date.getFullYear(), date.getMonth(), date.getDate(), 0, minute, second);
  const first = wall - zonedOffsetMinutes(wall, tz) * 60000;
  const corrected = wall - zonedOffsetMinutes(first, tz) * 60000;
  const matches = corrected + zonedOffsetMinutes(corrected, tz) * 60000 === wall;
  // A skipped clock slot advances by the size of the daylight-saving gap.
  return new Date(matches ? corrected : Math.max(first, corrected)).toISOString();
}

function zonedMidnightUtcMs(year: number, month: number, day: number, timeZone: string): number {
  const approx = Date.UTC(year, month - 1, day, 0, 0, 0);
  const first = approx - zonedOffsetMinutes(approx, timeZone) * 60000;
  const second = approx - zonedOffsetMinutes(first, timeZone) * 60000;
  const isTargetMidnight = (ms: number): boolean => {
    const p = zonedPartsAt(ms, timeZone);
    return p.year === year && p.month === month && p.day === day && p.hour === 0 && p.minute === 0 && p.second === 0;
  };
  const earlier = approx - zonedOffsetMinutes(second - 2 * 3600000, timeZone) * 60000;
  if (isTargetMidnight(earlier) && earlier <= second) return earlier;
  if (isTargetMidnight(second)) return second;
  if (isTargetMidnight(first)) return first;
  const targetOrd = civilDayNumber(year, month, day);
  const ordOf = (ms: number): number => {
    const p = zonedPartsAt(ms, timeZone);
    return civilDayNumber(p.year, p.month, p.day);
  };
  const hi = Math.max(first, second);
  if (ordOf(hi) === targetOrd && ordOf(hi - 1000) < targetOrd) return hi;
  let lo = hi - 2 * 3600000;
  let right = hi + 2 * 3600000;
  while (lo + 1000 < right) {
    const mid = Math.floor((lo + right) / 2000) * 1000;
    if (ordOf(mid) < targetOrd) lo = mid;
    else right = mid;
  }
  return right;
}

function civilDayNumber(year: number, month: number, day: number): number {
  return Math.floor(Date.UTC(year, month - 1, day) / 86400000);
}

function formatZonedRfc3339(utcMs: number, timeZone: string): string {
  const p = zonedPartsAt(utcMs, timeZone);
  const pad2 = (n: number): string => String(n).padStart(2, '0');
  const datePart = String(p.year).padStart(4, '0') + '-' + pad2(p.month) + '-' + pad2(p.day);
  const timePart = pad2(p.hour) + ':' + pad2(p.minute) + ':' + pad2(p.second);
  const offsetMin = zonedOffsetMinutes(utcMs, timeZone);
  if (offsetMin === 0) return datePart + 'T' + timePart + 'Z';
  const sign = offsetMin >= 0 ? '+' : '-';
  const abs = Math.abs(offsetMin);
  return datePart + 'T' + timePart + sign + pad2(Math.floor(abs / 60)) + ':' + pad2(abs % 60);
}

interface ComputedDueEntry {
  readonly idx: number;
  readonly id: string;
  readonly atMs: number | undefined;
  readonly dayOrd: number | undefined;
  readonly dayStartMs: number | undefined;
  readonly allDay: boolean;
}

/**
 * Exact client-side implementation of hub `duegroups` / Personal To-dos `due` bucketing
 * (`spec/fixtures/due-groups/cases.json`) across UTC, Local, and IANA time zones.
 */
export function computeDueGroups(
  items: readonly DueGroupsWireItem[],
  nowMs: number,
  zone: string = 'UTC'
): DueGroupsWireOutput {
  const tz = resolveZoneName(zone);
  const outZone = zone === 'Local' ? tz : (!zone ? 'UTC' : tz);
  const nowParts = zonedPartsAt(nowMs, tz);
  const todayOrd = civilDayNumber(nowParts.year, nowParts.month, nowParts.day);

  const overdue: ComputedDueEntry[] = [];
  const dueToday: ComputedDueEntry[] = [];
  const later: ComputedDueEntry[] = [];
  let nextBoundaryMs: number | undefined = undefined;
  const noteBoundary = (candidateMs: number | undefined): void => {
    if (candidateMs === undefined || !Number.isFinite(candidateMs)) return;
    if (nextBoundaryMs === undefined || candidateMs < nextBoundaryMs) {
      nextBoundaryMs = candidateMs;
    }
  };

  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    if (item.open === false || item.done_at) continue;
    const somedayMs = item.someday_until ? Date.parse(item.someday_until) : Number.NaN;
    if (Number.isFinite(somedayMs) && somedayMs > nowMs) continue;

    let atMs: number | undefined = undefined;
    let dayOrd: number | undefined = undefined;
    let dayStartMs: number | undefined = undefined;
    let allDay = false;

    if (item.due_at) {
      const parsedAt = Date.parse(item.due_at);
      if (Number.isFinite(parsedAt)) {
        atMs = parsedAt;
        const p = zonedPartsAt(parsedAt, tz);
        dayOrd = civilDayNumber(p.year, p.month, p.day);
        dayStartMs = zonedMidnightUtcMs(p.year, p.month, p.day, tz);
      }
    } else if (item.due_date) {
      const parsedDay = parseStoredCivilDay(item.due_date);
      if (parsedDay) {
        allDay = true;
        dayOrd = civilDayNumber(parsedDay.year, parsedDay.month, parsedDay.day);
        dayStartMs = zonedMidnightUtcMs(parsedDay.year, parsedDay.month, parsedDay.day, tz);
        const nextDay = new Date(Date.UTC(parsedDay.year, parsedDay.month - 1, parsedDay.day + 1));
        atMs = zonedMidnightUtcMs(nextDay.getUTCFullYear(), nextDay.getUTCMonth() + 1, nextDay.getUTCDate(), tz);
      }
    }

    const entry: ComputedDueEntry = { idx: i, id: item.id, atMs, dayOrd, dayStartMs, allDay };
    if (atMs !== undefined && nowMs >= atMs) {
      overdue.push(entry);
    } else if (atMs !== undefined && dayOrd === todayOrd) {
      dueToday.push(entry);
      noteBoundary(atMs);
    } else {
      later.push(entry);
      if (dayStartMs !== undefined) {
        noteBoundary(dayStartMs);
      }
    }
  }

  overdue.sort((a: ComputedDueEntry, b: ComputedDueEntry) => (b.atMs! - a.atMs!) || (a.idx - b.idx));
  const compareSoonestEntry = (a: ComputedDueEntry, b: ComputedDueEntry): number => {
    const aHasDay = a.dayOrd !== undefined;
    const bHasDay = b.dayOrd !== undefined;
    if (aHasDay !== bHasDay) return aHasDay ? -1 : 1;
    if (aHasDay && bHasDay && a.dayOrd !== b.dayOrd) return a.dayOrd! - b.dayOrd!;
    const aTimed = a.allDay ? 0 : 1;
    const bTimed = b.allDay ? 0 : 1;
    if (aTimed !== bTimed) return aTimed - bTimed;
    const aAt = a.atMs ?? 0;
    const bAt = b.atMs ?? 0;
    if (aAt !== bAt) return aAt - bAt;
    return a.idx - b.idx;
  };
  dueToday.sort(compareSoonestEntry);
  later.sort(compareSoonestEntry);

  const makeGroup = (key: 'overdue' | 'due_today' | 'later', list: readonly ComputedDueEntry[]): DueGroupsWireGroup => ({
    key,
    total_count: list.length,
    visible_count: list.length,
    todo_ids: list.map((e: ComputedDueEntry) => e.id)
  });

  const groups: DueGroupsWireGroup[] = [
    makeGroup('overdue', overdue),
    makeGroup('due_today', dueToday),
    makeGroup('later', later)
  ];

  if (nextBoundaryMs !== undefined) {
    return {
      groups,
      next_boundary: formatZonedRfc3339(nextBoundaryMs, tz),
      zone: outZone
    };
  }
  return {
    groups,
    zone: outZone
  };
}
