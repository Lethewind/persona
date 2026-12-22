import { common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { healthStore } from '@kit.HealthServiceKit';
import {
  MAX_DAILY_ACTIVE_MINUTES,
  MAX_DAILY_CALORIES_KCAL,
  MAX_DAILY_DISTANCE_METERS,
  MAX_DAILY_STEPS,
  MAX_DAILY_WORKOUT_COUNT,
  MAX_WATCHED_SAMPLES_PER_TYPE,
  buildHealthKitDailySummary,
  compareHealthCursor,
  dedupeAndSortWatchedSamples,
  isDemoHealthScope,
  isHealthSnapshotRefreshDue,
  nextHealthSyncBatch,
  normalizeDailyActivitySample,
  sanitizeHealthScopeKey,
  utf8HealthByteLength
} from '../core/HealthKitBridge';
import type { HealthKitDailySummary, HealthKitSyncState, HealthSyncCursor } from '../core/HealthKitBridge';
import type { HealthSummarySnapshot } from '../core/PhoneToolsCatalog';
import { HEALTH_SNAPSHOT_REFRESH_MS, HEALTH_WATCH_WINDOW_DAYS, formatDayKey } from '../core/PhoneToolsCatalog';

const HEALTH_SYNC_PREFS: string = 'persona_health_kit_sync';
const OPT_IN_PREFIX: string = 'opt_in:';
const AUTO_WORKOUT_REPORTS_PREFIX: string = 'auto_workout_reports:';
const SNAPSHOT_SUMMARY_PREFIX: string = 'health:snapshot:';
const WATCHED_TYPES_PREFIX: string = 'health:watch:types:';
const WATCHED_SAMPLE_PREFIX: string = 'health:watch:snapshot:';
const HEALTH_SNAPSHOT_MAX_BYTES: number = 256 * 1024;
const DAILY_PAGE_SIZE: number = 512;
const DAILY_PAGE_LIMIT: number = 8;
const DAILY_MAX_PAGES: number = 32;

interface DailyBatch {
  samples: healthStore.SamplePoint[];
  throughMs: number;
}

export interface HealthSnapshotBacking {
  get: (key: string) => Promise<string>;
  put: (key: string, value: string) => Promise<void>;
  remove: (key: string) => Promise<void>;
}

interface DailyRefresh {
  context: common.Context;
  nowMs: number;
  throughMs: number;
  deletionGen: number;
  refreshGen: number;
  preReadAsOfMs?: number;
  preReadWriteRev: number;
}

interface DailySnapshot extends HealthSummarySnapshot {
  // Ordinary phone tool reads can cover just one metric; they do not move this cursor.
  dailyThroughMs?: number;
  dailyPartial?: boolean;
}

export interface HealthWatchedSampleRecord extends HealthSyncCursor {
  json: Record<string, Object>;
}

export interface HealthWatchedTypeSnapshot {
  asOfMs: number;
  type: string;
  samples: HealthWatchedSampleRecord[];
  cursor?: HealthSyncCursor;
}

export interface HealthSyncResult {
  state: HealthKitSyncState;
  summary: HealthKitDailySummary | undefined;
}

function normalizeScope(scope: string): string {
  return sanitizeHealthScopeKey(scope);
}

function summaryKeyFor(scope: string): string {
  return SNAPSHOT_SUMMARY_PREFIX + normalizeScope(scope) + ':summary';
}

function watchedTypesKeyFor(scope: string): string {
  return WATCHED_TYPES_PREFIX + normalizeScope(scope);
}

function watchedSampleKeyFor(scope: string, typeName: string): string {
  return WATCHED_SAMPLE_PREFIX + normalizeScope(scope) + ':' + typeName;
}

function mergeSummarySnapshots(
  existing: HealthSummarySnapshot | undefined,
  incoming: HealthSummarySnapshot,
  repairClockSkew: boolean = false
): DailySnapshot {
  const mergedRows: Record<string, Record<string, Object>> = {};
  const metricSet: Set<string> = new Set<string>();
  const existingAsOf = existing && typeof existing.asOfMs === 'number' && Number.isFinite(existing.asOfMs)
    ? existing.asOfMs
    : 0;
  const incomingAsOf = typeof incoming.asOfMs === 'number' && Number.isFinite(incoming.asOfMs)
    ? incoming.asOfMs
    : 0;
  const incomingIsOlder = !repairClockSkew && existing !== undefined && incomingAsOf > 0 && existingAsOf > 0 && incomingAsOf < existingAsOf;
  if (existing && existing.rows) {
    for (const m of existing.metrics || []) metricSet.add(m);
    for (const day of Object.keys(existing.rows)) {
      const src = existing.rows[day];
      if (!src) continue;
      const copy: Record<string, Object> = {};
      for (const k of Object.keys(src)) copy[k] = src[k];
      mergedRows[day] = copy;
    }
  }
  for (const m of incoming.metrics || []) metricSet.add(m);
  for (const day of Object.keys(incoming.rows || {})) {
    const src = incoming.rows[day];
    if (!src) continue;
    let dst = mergedRows[day];
    if (!dst) {
      dst = {};
      mergedRows[day] = dst;
    }
    for (const k of Object.keys(src)) {
      if (incomingIsOlder && dst[k] !== undefined) continue;
      dst[k] = src[k];
    }
  }
  // Enforce bounded RDB payload ceiling (<= 256 KiB UTF-8 bytes) by pruning oldest days first.
  const days = Object.keys(mergedRows).sort();
  let keptStart = Math.max(0, days.length - 90);
  const buildBounded = (startIdx: number): DailySnapshot => {
    const trimmedRows: Record<string, Record<string, Object>> = {};
    for (let i = startIdx; i < days.length; i++) {
      trimmedRows[days[i]] = mergedRows[days[i]];
    }
    return {
      asOfMs: repairClockSkew ? incomingAsOf : Math.max(existingAsOf, incomingAsOf),
      windowDays: Math.max(existing?.windowDays || 0, incoming.windowDays),
      metrics: Array.from(metricSet),
      rows: trimmedRows
    };
  };
  let candidate = buildBounded(keptStart);
  while (utf8HealthByteLength(JSON.stringify(candidate)) > HEALTH_SNAPSHOT_MAX_BYTES && keptStart < days.length - 1) {
    keptStart++;
    candidate = buildBounded(keptStart);
  }
  return candidate;
}

function mergeWatchedPage(
  previous: HealthWatchedTypeSnapshot | undefined,
  incoming: HealthWatchedTypeSnapshot
): HealthWatchedTypeSnapshot | undefined {
  if (previous && previous.asOfMs > incoming.asOfMs) return undefined;
  const retained = previous ? dedupeAndSortWatchedSamples(previous.samples) : [];
  const origin: HealthSyncCursor = { endMs: 0, id: '' };
  const cursor: HealthSyncCursor = previous?.cursor || retained[retained.length - 1] || origin;
  const earliest = incoming.asOfMs - HEALTH_WATCH_WINDOW_DAYS * 86400000;
  const history = retained.filter((item: HealthWatchedSampleRecord): boolean => item.endMs >= earliest);
  const known = new Set<string>();
  for (const item of history) known.add(item.id);
  const candidates = incoming.samples.filter((item: HealthWatchedSampleRecord): boolean =>
    !!item && item.endMs >= earliest && !!item.json && typeof item.json === 'object' && !Array.isArray(item.json));
  const page = nextHealthSyncBatch(candidates, cursor, incoming.asOfMs, MAX_WATCHED_SAMPLES_PER_TYPE, known);
  const result: HealthWatchedTypeSnapshot = { asOfMs: incoming.asOfMs, type: incoming.type, samples: [] };
  let highWater: HealthSyncCursor = { id: cursor.id, endMs: cursor.endMs };
  let bytes = utf8HealthByteLength(JSON.stringify(result));
  // Charge forward records first, oldest first. A late upload can fill space in
  // history, but must never evict a newer record or move the cursor backward.
  const late: HealthWatchedSampleRecord[] = [];
  for (const item of page) {
    if (compareHealthCursor(item, cursor) <= 0) {
      late.push(item);
      continue;
    }
    const next: HealthSyncCursor = { endMs: item.endMs, id: item.id };
    const cost = utf8HealthByteLength(JSON.stringify(item)) + 1;
    if (bytes + cost + utf8HealthByteLength(JSON.stringify(next)) + 10 > HEALTH_SNAPSHOT_MAX_BYTES) {
      if (result.samples.length > 0) break;
      continue;
    }
    result.samples.push(item);
    highWater = next;
    bytes += cost;
  }
  if (highWater.id) {
    result.cursor = highWater;
    bytes += utf8HealthByteLength(JSON.stringify(highWater)) + 10; // ,"cursor":
  }
  let changed = result.samples.length > 0 || history.length !== retained.length;
  const older = dedupeAndSortWatchedSamples(history.concat(late), history.length + late.length);
  const kept: HealthWatchedSampleRecord[] = [];
  for (let i = older.length - 1; i >= 0 && kept.length + result.samples.length < MAX_WATCHED_SAMPLES_PER_TYPE; i--) {
    const item = older[i];
    const cost = utf8HealthByteLength(JSON.stringify(item)) + 1;
    if (bytes + cost > HEALTH_SNAPSHOT_MAX_BYTES) continue;
    kept.push(item);
    if (!known.has(item.id)) changed = true;
    bytes += cost;
  }
  if (!changed) return undefined;
  result.samples = kept.reverse().concat(result.samples);
  return result;
}

class NativeHealthSyncController {
  private initializedContext: common.Context | undefined;
  private lastSnapshotRefreshByScope: Map<string, number> = new Map();
  private lastRefusedReadByScope: Map<string, number> = new Map();
  private scopeWriteQueues: Map<string, Promise<void>> = new Map();
  private scopeDeletionGen: Map<string, number> = new Map();
  private scopeRefreshGen: Map<string, number> = new Map();
  private scopeWriteRev: Map<string, number> = new Map();

  private currentDeletionGen(normScope: string): number {
    return this.scopeDeletionGen.get(normScope) || 0;
  }

  private currentRefreshGen(normScope: string): number {
    return this.scopeRefreshGen.get(normScope) || 0;
  }

  private currentWriteRev(normScope: string): number {
    return this.scopeWriteRev.get(normScope) || 0;
  }

  private runSerializedForScope<T>(scope: string, task: () => Promise<T>): Promise<T> {
    const normScope = normalizeScope(scope);
    const prev = this.scopeWriteQueues.get(normScope) || Promise.resolve();
    const next = prev.then(task, task);
    const tail = next.then((): void => {}, (): void => {});
    this.scopeWriteQueues.set(normScope, tail);
    // Prune settled queue tail only if it is still the active tail (Astra P3-R2-01).
    tail.then((): void => {
      if (this.scopeWriteQueues.get(normScope) === tail) {
        this.scopeWriteQueues.delete(normScope);
      }
    });
    return next;
  }

  isCapable(): boolean {
    try {
      return canIUse('SystemCapability.Health.HealthStore') || canIUse('SystemCapability.Health.HealthService');
    } catch (_) {
      return false;
    }
  }

  private prefKey(scope: string): string {
    return OPT_IN_PREFIX + normalizeScope(scope);
  }

  private workoutReportsKey(scope: string): string {
    return AUTO_WORKOUT_REPORTS_PREFIX + normalizeScope(scope);
  }

  async isOptedIn(context: common.Context | undefined, scope: string): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      const val = await store.get(this.prefKey(scope), false);
      return val === true;
    } catch (_) {
      return false;
    }
  }

  async setOptIn(context: common.Context | undefined, scope: string, enabled: boolean): Promise<boolean> {
    if (!context || !scope) return false;
    const normScope = normalizeScope(scope);
    this.scopeRefreshGen.set(normScope, this.currentRefreshGen(normScope) + 1);
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      await store.put(this.prefKey(scope), enabled);
      await store.flush();
      if (enabled) this.lastRefusedReadByScope.delete(normScope);
      return true;
    } catch (_) {
      return false;
    }
  }

  async isAutoWorkoutReportsEnabled(context: common.Context | undefined, scope: string): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      const val = await store.get(this.workoutReportsKey(scope), false);
      return val === true;
    } catch (_) {
      return false;
    }
  }

  async setAutoWorkoutReportsEnabled(context: common.Context | undefined, scope: string, enabled: boolean): Promise<boolean> {
    if (!context || !scope) return false;
    try {
      const store = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      await store.put(this.workoutReportsKey(scope), enabled);
      await store.flush();
      return true;
    } catch (_) {
      return false;
    }
  }

  // ---------- Locked-Phone Snapshot & Watch Cache (LocalStore-backed, scoped & bounded) ----------

  private async writeBacking(backing: HealthSnapshotBacking | undefined, key: string, value: string): Promise<boolean> {
    if (!backing || utf8HealthByteLength(value) > HEALTH_SNAPSHOT_MAX_BYTES) return false;
    try {
      await backing.put(key, value);
      return true;
    } catch (_) {
      return false;
    }
  }

  private async removeBacking(backing: HealthSnapshotBacking | undefined, key: string): Promise<void> {
    if (backing) {
      try { await backing.remove(key); } catch (_) { }
    }
  }

  resetMemoryCache(): void {
    this.lastSnapshotRefreshByScope.clear();
    this.lastRefusedReadByScope.clear();
    // Do NOT clear scopeWriteQueues so in-flight writes never detach from serialization (Astra P1-R2-04).
  }

  async saveSummarySnapshot(
    backing: HealthSnapshotBacking | undefined,
    snapshot: HealthSummarySnapshot,
    scope: string = 'default',
    refresh?: DailyRefresh
  ): Promise<boolean> {
    if (!backing || isDemoHealthScope(scope) || !Number.isSafeInteger(snapshot.asOfMs) || snapshot.asOfMs <= 0) return false;
    const normScope = normalizeScope(scope);
    const capturedGen = refresh?.deletionGen ?? this.currentDeletionGen(normScope);
    const current = (): boolean => this.currentDeletionGen(normScope) === capturedGen &&
      (!refresh || this.currentRefreshGen(normScope) === refresh.refreshGen);
    return await this.runSerializedForScope<boolean>(normScope, async (): Promise<boolean> => {
      if (!current()) return false;
      let existing: DailySnapshot | undefined;
      try {
        existing = await this.readSummary(backing, normScope);
      } catch (_) {
        return false; // A failed read is not proof of an empty store.
      }
      if (!current()) return false;
      // Only the wall clock can establish skew. A dense page may end at an
      // earlier midnight even when a newer phone-tool snapshot is valid.
      const repair = refresh !== undefined && existing !== undefined &&
        this.currentWriteRev(normScope) === refresh.preReadWriteRev &&
        existing.asOfMs === refresh.preReadAsOfMs && existing.asOfMs > refresh.nowMs;
      const merged: DailySnapshot = mergeSummarySnapshots(existing, snapshot, repair);
      merged.dailyThroughMs = existing?.dailyThroughMs;
      merged.dailyPartial = existing?.dailyPartial;
      if (refresh) {
        merged.dailyThroughMs = refresh.throughMs;
        merged.dailyPartial = refresh.throughMs < refresh.nowMs;
      }
      const key = summaryKeyFor(normScope);
      if (!await this.writeBacking(backing, key, JSON.stringify(merged))) return false;
      // The OS can revoke access without a local opt-out or generation change.
      const granted = !refresh || await this.checkStatus(refresh.context) === 'ready';
      if (!granted && refresh && current()) this.lastRefusedReadByScope.set(normScope, refresh.nowMs);
      if (!granted || !current()) {
        // We still own the per-scope queue: no newer writer can be overwritten here.
        // An opt-out or forget may have arrived while the durable put was pending.
        if (this.currentDeletionGen(normScope) !== capturedGen || !existing ||
          !await this.writeBacking(backing, key, JSON.stringify(existing))) {
          await this.removeBacking(backing, key);
        }
        return false;
      }
      this.scopeWriteRev.set(normScope, this.currentWriteRev(normScope) + 1);
      if (refresh && merged.dailyThroughMs !== undefined) {
        this.lastSnapshotRefreshByScope.set(normScope, merged.dailyThroughMs);
      }
      return true;
    });
  }

  private async readSummary(backing: HealthSnapshotBacking, scope: string): Promise<DailySnapshot | undefined> {
    const raw = await backing.get(summaryKeyFor(scope));
    if (!raw) return undefined;
    const parsed = JSON.parse(raw) as DailySnapshot;
    if (!parsed || !Number.isSafeInteger(parsed.asOfMs) || !parsed.rows || typeof parsed.rows !== 'object' ||
      Array.isArray(parsed.rows) || !Array.isArray(parsed.metrics)) throw new Error('invalid_health_summary');
    return parsed;
  }

  async loadSummarySnapshot(
    backing: HealthSnapshotBacking | undefined,
    scope: string = 'default'
  ): Promise<HealthSummarySnapshot | undefined> {
    if (!backing || isDemoHealthScope(scope)) return undefined;
    try {
      return await this.readSummary(backing, scope);
    } catch (_) {
      return undefined;
    }
  }

  async saveWatchedTypes(
    backing: HealthSnapshotBacking | undefined,
    types: string[],
    scope: string = 'default'
  ): Promise<void> {
    if (isDemoHealthScope(scope)) return;
    const normScope = normalizeScope(scope);
    const capturedGen = this.currentDeletionGen(normScope);
    await this.runSerializedForScope<void>(normScope, async (): Promise<void> => {
      if (this.currentDeletionGen(normScope) !== capturedGen) return;
      await this.writeBacking(backing, watchedTypesKeyFor(normScope), JSON.stringify(types));
    });
  }

  async loadWatchedTypes(
    backing: HealthSnapshotBacking | undefined,
    scope: string = 'default'
  ): Promise<string[]> {
    if (!backing || isDemoHealthScope(scope)) return [];
    try {
      const raw = await backing.get(watchedTypesKeyFor(scope));
      if (!raw) return [];
      const parsed = JSON.parse(raw) as Object;
      if (!Array.isArray(parsed)) return [];
      return (parsed as Object[]).filter((item: Object) => typeof item === 'string') as string[];
    } catch (_) {
      return [];
    }
  }

  private async readWatched(
    backing: HealthSnapshotBacking,
    typeName: string,
    scope: string
  ): Promise<HealthWatchedTypeSnapshot | undefined> {
    const raw = await backing.get(watchedSampleKeyFor(scope, typeName));
    if (!raw) return undefined;
    const parsed = JSON.parse(raw) as HealthWatchedTypeSnapshot;
    if (!parsed || parsed.type !== typeName || !Number.isSafeInteger(parsed.asOfMs) || !Array.isArray(parsed.samples)) {
      throw new Error('invalid_health_watch');
    }
    const cursor = parsed.cursor;
    if (!cursor || typeof cursor.id !== 'string' || cursor.id.length === 0 ||
      !Number.isSafeInteger(cursor.endMs) || cursor.endMs < 0 || cursor.endMs > parsed.asOfMs) {
      parsed.cursor = undefined;
    }
    return parsed;
  }

  async saveWatchedSampleSnapshot(
    backing: HealthSnapshotBacking | undefined,
    typeName: string,
    snapshot: HealthWatchedTypeSnapshot,
    scope: string = 'default'
  ): Promise<boolean> {
    if (!backing || isDemoHealthScope(scope) || !typeName || typeName !== snapshot.type ||
      !Number.isSafeInteger(snapshot.asOfMs) || snapshot.asOfMs <= 0) return false;
    const normScope = normalizeScope(scope);
    const capturedGen = this.currentDeletionGen(normScope);
    return await this.runSerializedForScope<boolean>(normScope, async (): Promise<boolean> => {
      if (this.currentDeletionGen(normScope) !== capturedGen) return false;
      try {
        const previous = await this.readWatched(backing, typeName, normScope);
        if (this.currentDeletionGen(normScope) !== capturedGen) return false;
        const page = mergeWatchedPage(previous, snapshot);
        if (!page) return false;
        // The samples and cursor are a single LocalStore row: neither can commit without the other.
        const key = watchedSampleKeyFor(normScope, typeName);
        if (!await this.writeBacking(backing, key, JSON.stringify(page))) return false;
        if (this.currentDeletionGen(normScope) !== capturedGen) {
          await this.removeBacking(backing, key);
          return false;
        }
        return true;
      } catch (_) {
        return false;
      }
    });
  }

  async loadWatchedSampleSnapshot(
    backing: HealthSnapshotBacking | undefined,
    typeName: string,
    scope: string = 'default'
  ): Promise<HealthWatchedTypeSnapshot | undefined> {
    if (!backing || isDemoHealthScope(scope)) return undefined;
    try {
      return await this.readWatched(backing, typeName, scope);
    } catch (_) {
      return undefined;
    }
  }

  async removeWatchedSampleSnapshot(
    backing: HealthSnapshotBacking | undefined,
    typeName: string,
    scope: string = 'default'
  ): Promise<void> {
    const normScope = normalizeScope(scope);
    await this.runSerializedForScope<void>(normScope, async (): Promise<void> => {
      await this.removeBacking(backing, watchedSampleKeyFor(normScope, typeName));
    });
  }

  async clearScopeData(
    backing: HealthSnapshotBacking | undefined,
    scope: string
  ): Promise<void> {
    const normScope = normalizeScope(scope);
    // Synchronously fence any in-flight save/refresh captured prior to deletion (Astra P1-R2-04).
    this.scopeDeletionGen.set(normScope, this.currentDeletionGen(normScope) + 1);
    await this.runSerializedForScope<void>(normScope, async (): Promise<void> => {
      const watched = await this.loadWatchedTypes(backing, normScope);
      for (let i = 0; i < watched.length; i++) {
        await this.removeBacking(backing, watchedSampleKeyFor(normScope, watched[i]));
      }
      await this.removeBacking(backing, watchedTypesKeyFor(normScope));
      await this.removeBacking(backing, summaryKeyFor(normScope));
      this.lastSnapshotRefreshByScope.delete(normScope);
      this.lastRefusedReadByScope.delete(normScope);
    });
  }

  private async readDailyPoints(
    dailyType: healthStore.DataType,
    startTime: number,
    endTime: number,
    current: () => boolean,
    cursor: number = 0
  ): Promise<DailyBatch> {
    const empty: DailyBatch = { samples: [], throughMs: 0 };
    const seen = new Map<string, healthStore.SamplePoint>();
    let latestStart = startTime;
    let ordered = true;
    for (let page = 0; page <= DAILY_MAX_PAGES; page++) {
      if (!current()) return empty;
      const request: healthStore.SamplePointReadRequest = {
        startTime: startTime, endTime: endTime, samplePointDataType: dailyType,
        count: DAILY_PAGE_SIZE, offset: page * DAILY_PAGE_SIZE
      };
      let points: healthStore.SamplePoint[];
      try {
        points = await healthStore.readData(request);
      } catch (_) {
        throw new Error('health_read_failed');
      }
      if (!current()) return empty;
      if (!Array.isArray(points) || points.length > DAILY_PAGE_SIZE) break;
      // The SDK defaults to ascending order. Probe after a full page to distinguish
      // exact EOF. On dense histories commit only complete local days and resume
      // at the first uncommitted midnight, never in the middle of a day's total.
      if (page >= DAILY_PAGE_LIMIT && points.length > 0 && ordered) {
        const first = points[0]?.startTime;
        if (Number.isSafeInteger(first) && first >= latestStart && first <= endTime) {
          const boundary = new Date(first);
          boundary.setHours(0, 0, 0, 0);
          const through = boundary.getTime();
          const complete = Array.from(seen.values()).filter((point: healthStore.SamplePoint): boolean =>
            point.startTime < through);
          if (through > cursor && complete.length > 0) return { samples: complete, throughMs: through };
        }
      }
      if (page === DAILY_MAX_PAGES && points.length > 0) {
        // A dense lookback must not consume the entire budget for new data.
        // Retry once without the overlap and never publish a truncated day.
        if (cursor > startTime && current()) {
          const midnight = new Date(cursor);
          midnight.setHours(0, 0, 0, 0);
          if (midnight.getTime() > startTime) {
            return this.readDailyPoints(dailyType, midnight.getTime(), endTime, current);
          }
        }
        break;
      }
      for (const point of points) {
        if (!point || !normalizeDailyActivitySample(point.fields as Record<string, Object>).hasValidMetric) continue;
        const start = point.startTime ?? endTime;
        const end = point.endTime ?? start;
        if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start < startTime || start <= 0 ||
          end < start || end > endTime) continue;
        if (start < latestStart) ordered = false;
        latestStart = Math.max(start, latestStart);
        const id = `${point.dataSourceId || ''}:${start}:${end}`;
        const prior = seen.get(id);
        if (!prior || point.modifiedTime > prior.modifiedTime) seen.set(id, point);
      }
      if (points.length < DAILY_PAGE_SIZE) return { samples: Array.from(seen.values()), throughMs: endTime };
    }
    // Do not mark a partial day's totals as complete.
    throw new Error('health_page_limit');
  }

  async refreshLockedSnapshotIfStale(
    context: common.Context | undefined,
    backing: HealthSnapshotBacking | undefined,
    nowMs: number = Date.now(),
    scope: string = 'default'
  ): Promise<boolean> {
    if (!context || !backing || !this.isCapable() || isDemoHealthScope(scope) ||
      !Number.isSafeInteger(nowMs) || nowMs <= 0) return false;
    const normScope = normalizeScope(scope);
    const capturedGen = this.currentDeletionGen(normScope);
    const lastMs = this.lastSnapshotRefreshByScope.get(normScope) || 0;
    const refusedMs = this.lastRefusedReadByScope.get(normScope) || 0;
    if (!isHealthSnapshotRefreshDue(lastMs, nowMs, HEALTH_SNAPSHOT_REFRESH_MS) ||
      !isHealthSnapshotRefreshDue(refusedMs, nowMs, HEALTH_SNAPSHOT_REFRESH_MS)) return false;
    const refreshGen = this.currentRefreshGen(normScope) + 1;
    this.scopeRefreshGen.set(normScope, refreshGen);
    const current = (): boolean => this.currentDeletionGen(normScope) === capturedGen &&
      this.currentRefreshGen(normScope) === refreshGen;
    try {
      const preReadWriteRev = this.currentWriteRev(normScope);
      const preReadExisting = await this.readSummary(backing, normScope);
      const preReadAsOfMs = preReadExisting?.asOfMs;
      const cursor = preReadExisting?.dailyThroughMs || 0;
      if (!current() || !isHealthSnapshotRefreshDue(cursor, nowMs, HEALTH_SNAPSHOT_REFRESH_MS)) return false;
      // Locked phone tools also work independently of workspace sync, but an explicit opt-out wins.
      const prefs = await preferences.getPreferences(context, HEALTH_SYNC_PREFS);
      if (await prefs.get(this.prefKey(normScope), true) !== true || !current()) return false;
      const status = await this.checkStatus(context);
      if (!current()) return false;
      if (status !== 'ready') {
        this.lastRefusedReadByScope.set(normScope, nowMs);
        return false;
      }
      const dailyType = healthStore.samplePointHelper.dailyActivities.DATA_TYPE;
      if (!dailyType) return false;
      const startDate = new Date(nowMs);
      startDate.setDate(startDate.getDate() - 89);
      startDate.setHours(0, 0, 0, 0);
      const resume = Number.isSafeInteger(cursor) && cursor > startDate.getTime() && cursor <= nowMs ? cursor : 0;
      if (resume) {
        // A partial batch resumes exactly at its first unread midnight. For
        // normal refreshes also rebuild yesterday for late wearable uploads.
        const from = new Date(resume);
        from.setHours(0, 0, 0, 0);
        if (!preReadExisting?.dailyPartial) from.setDate(from.getDate() - 1);
        startDate.setTime(Math.max(startDate.getTime(), from.getTime()));
      }
      const batch = await this.readDailyPoints(dailyType, Math.max(1, startDate.getTime()), nowMs, current, resume);
      const samples = batch.samples;
      if (!current()) return false;
      if (await this.checkStatus(context) !== 'ready' || samples.length === 0) {
        if (current()) this.lastRefusedReadByScope.set(normScope, nowMs);
        return false;
      }
      if (!current()) return false;
      const rows: Record<string, Record<string, Object>> = {};
      for (const point of samples) {
        const delta = normalizeDailyActivitySample(point.fields as Record<string, Object>);
        if (!delta.hasValidMetric) continue;
        const day = formatDayKey(point.startTime || nowMs);
        let row = rows[day];
        if (!row) {
          row = {};
          rows[day] = row;
        }
        const prevSteps = typeof row['steps'] === 'number' ? (row['steps'] as number) : 0;
        const prevDist = typeof row['distance'] === 'number' ? (row['distance'] as number) : 0;
        const prevEnergy = typeof row['active_energy'] === 'number' ? (row['active_energy'] as number) : 0;
        row['steps'] = Math.min(MAX_DAILY_STEPS, prevSteps + delta.steps);
        row['distance'] = Math.round(Math.min(MAX_DAILY_DISTANCE_METERS, prevDist + delta.distanceMeters) * 10) / 10;
        row['active_energy'] = Math.round(Math.min(MAX_DAILY_CALORIES_KCAL, prevEnergy + delta.caloriesKcal) * 10) / 10;
      }
      if (!current()) return false;
      return await this.saveSummarySnapshot(backing, {
        asOfMs: batch.throughMs,
        windowDays: 90,
        metrics: ['steps', 'distance', 'active_energy'],
        rows: rows
      }, normScope, {
        context: context, nowMs: nowMs, throughMs: batch.throughMs, deletionGen: capturedGen,
        refreshGen: refreshGen, preReadAsOfMs: preReadAsOfMs, preReadWriteRev: preReadWriteRev
      });
    } catch (_) {
      // HealthServiceKit can throw on revocation rather than returning empty grants.
      if (current()) this.lastRefusedReadByScope.set(normScope, nowMs);
      return false;
    }
  }

  private hasDailyAccess(response: healthStore.AuthorizationResponse): boolean {
    const dailyType = healthStore.samplePointHelper.dailyActivities.DATA_TYPE;
    return !!dailyType && Array.isArray(response?.readDataTypes) &&
      response.readDataTypes.some((type: healthStore.DataType): boolean => type.id === dailyType.id);
  }

  private authRequest(): healthStore.AuthorizationRequest | undefined {
    try {
      const dailyType = healthStore.samplePointHelper.dailyActivities.DATA_TYPE;
      const workoutType = healthStore.exerciseSequenceHelper.DATA_TYPE;
      const readTypes: healthStore.DataType[] = [];
      if (dailyType && typeof dailyType.id === 'number') readTypes.push(dailyType);
      if (workoutType && typeof workoutType.id === 'number') readTypes.push(workoutType);
      if (readTypes.length === 0) return undefined;
      return { readDataTypes: readTypes, writeDataTypes: [] };
    } catch (_) {
      return undefined;
    }
  }

  async ensureInitialized(context: common.Context): Promise<boolean> {
    if (!this.isCapable()) return false;
    try {
      if (this.initializedContext !== context && typeof healthStore.init === 'function') {
        await healthStore.init(context);
        this.initializedContext = context;
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  async checkStatus(context: common.Context | undefined): Promise<HealthKitSyncState> {
    if (!context || !this.isCapable()) return 'unavailable';
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return 'unavailable';
      const request = this.authRequest();
      if (!request) return 'unavailable';
      const response = await healthStore.getAuthorizations(request);
      return this.hasDailyAccess(response) ? 'ready' : 'unauthorized';
    } catch (_) {
      return 'unavailable';
    }
  }

  async requestAuthorization(context: common.UIAbilityContext | undefined): Promise<HealthKitSyncState> {
    if (!context || !this.isCapable()) return 'unavailable';
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return 'unavailable';
      const request = this.authRequest();
      if (!request) return 'unavailable';
      const response = await healthStore.requestAuthorizations(context, request);
      return this.hasDailyAccess(response) ? 'ready' : 'unauthorized';
    } catch (_) {
      return 'unavailable';
    }
  }

  async syncDailySummary(
    context: common.UIAbilityContext | undefined,
    waterMl: number = 0,
    proteinGrams: number = 0,
    isDemo: boolean = false
  ): Promise<HealthSyncResult> {
    if (!context || !this.isCapable() || isDemo) {
      return { state: 'unavailable', summary: undefined };
    }
    try {
      // Only the explicit enable action requests access. A sync never reopens a permission dialog.
      const request = this.authRequest();
      if (!request || !await this.ensureInitialized(context)) return { state: 'unavailable', summary: undefined };
      const grants = await healthStore.getAuthorizations(request);
      if (!this.hasDailyAccess(grants)) return { state: 'unauthorized', summary: undefined };
      const workoutType = healthStore.exerciseSequenceHelper.DATA_TYPE;
      const canReadWorkouts = !!workoutType && grants.readDataTypes.some(
        (type: healthStore.DataType): boolean => type.id === workoutType.id);
      const dailyType = healthStore.samplePointHelper.dailyActivities.DATA_TYPE;
      if (!dailyType) return { state: 'unavailable', summary: undefined };

      const now = Date.now();
      const startOfDay = new Date(now);
      startOfDay.setHours(0, 0, 0, 0);
      const startTime = startOfDay.getTime();

      let steps = 0;
      let caloriesKcal = 0;
      let workoutCount = 0;
      let activeMinutes = 0;

      const batch = await this.readDailyPoints(dailyType, startTime, now, (): boolean => true);
      const samples = batch.samples;
      for (const point of samples) {
        const delta = normalizeDailyActivitySample(point.fields as Record<string, Object>);
        if (!delta.hasValidMetric) continue;
        steps = Math.min(MAX_DAILY_STEPS, steps + delta.steps);
        caloriesKcal = Math.min(MAX_DAILY_CALORIES_KCAL, caloriesKcal + delta.caloriesKcal);
      }

      if (canReadWorkouts) {
        try {
          const workoutReq: healthStore.ExerciseSequenceReadRequest = {
            startTime: startTime, endTime: now, exerciseType: null, count: MAX_DAILY_WORKOUT_COUNT
          };
          const workouts = await healthStore.readData(workoutReq);
          const seen = new Set<string>();
          for (const item of workouts.slice(0, MAX_DAILY_WORKOUT_COUNT)) {
            if (!Number.isSafeInteger(item.startTime) || !Number.isSafeInteger(item.endTime) ||
              item.startTime < startTime || item.endTime < item.startTime || item.endTime > now) continue;
            const id = `${item.startTime}:${item.endTime}:${item.exerciseType}`;
            if (seen.has(id)) continue;
            seen.add(id);
            const dur = typeof item.duration === 'number' && Number.isFinite(item.duration) && item.duration > 0
              ? item.duration
              : item.endTime - item.startTime;
            activeMinutes = Math.min(MAX_DAILY_ACTIVE_MINUTES, activeMinutes + Math.round(dur / 60000));
          }
          workoutCount = seen.size;
        } catch (_) {}
      }
      const finalGrants = await healthStore.getAuthorizations(request);
      if (!this.hasDailyAccess(finalGrants)) return { state: 'unauthorized', summary: undefined };
      if (canReadWorkouts && !finalGrants.readDataTypes.some((type: healthStore.DataType): boolean => type.id === workoutType.id)) {
        workoutCount = 0;
        activeMinutes = 0;
      }

      return {
        state: 'ready',
        summary: buildHealthKitDailySummary({
          steps: steps,
          calories: caloriesKcal,
          activeMinutes: activeMinutes,
          workoutCount: workoutCount,
          waterMl: waterMl,
          proteinGrams: proteinGrams,
          updatedAt: now
        })
      };
    } catch (_) {
      return { state: 'unavailable', summary: undefined };
    }
  }

  async saveDailySample(context: common.Context | undefined, sample: healthStore.SamplePoint): Promise<boolean> {
    if (!context || !this.isCapable()) return false;
    try {
      const ok = await this.ensureInitialized(context);
      if (!ok) return false;
      await healthStore.saveData(sample);
      return true;
    } catch (_) {
      return false;
    }
  }
}

export const nativeHealthSync = new NativeHealthSyncController();
