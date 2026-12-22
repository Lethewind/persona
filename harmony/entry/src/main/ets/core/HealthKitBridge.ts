/**
 * Pure-TS bridge models, payload converters, and localization key helpers for Huawei Health Service Kit sync.
 */

export type HealthKitSyncState = 'unavailable' | 'unauthorized' | 'ready' | 'syncing' | 'error';

export interface HealthKitDailySummaryInput {
  date?: string;
  steps?: number;
  calories?: number;
  activeMinutes?: number;
  workoutCount?: number;
  waterMl?: number;
  proteinGrams?: number;
  updatedAt?: number;
}

export interface HealthKitDailySummary {
  date: string;
  steps: number;
  calories: number;
  activeMinutes: number;
  workoutCount: number;
  waterMl: number;
  proteinGrams: number;
  updatedAt: number;
}

export interface HealthKitWaterPayload {
  kind: 'water';
  amountMl: number;
  at: string;
}

export interface HealthKitProteinPayload {
  kind: 'protein';
  amountGrams: number;
  at: string;
}

export interface HealthKitWorkoutPayload {
  sportType: number;
  durationMin: number;
  calories: number;
  startedAt: string;
  endedAt: string;
}

export const MAX_DAILY_STEPS: number = 250_000;
export const MAX_DAILY_CALORIES_KCAL: number = 25_000;
export const MAX_DAILY_ACTIVE_MINUTES: number = 1_440;
export const MAX_DAILY_WORKOUT_COUNT: number = 50;
export const MAX_DAILY_WATER_ML: number = 20_000;
export const MAX_DAILY_PROTEIN_GRAMS: number = 1_000;
export const MAX_DAILY_DISTANCE_METERS: number = 250_000;
export const MAX_WORKOUT_DURATION_MS: number = 24 * 60 * 60 * 1000;
export const MAX_WATCHED_SAMPLES_PER_TYPE: number = 512;

export interface HealthDailyActivitySampleDelta {
  steps: number;
  distanceMeters: number;
  caloriesKcal: number;
  hasValidMetric: boolean;
}

export interface HealthSyncCursor {
  id: string;
  endMs: number;
}

export interface HealthWatchedSampleLike extends HealthSyncCursor {
  json: Record<string, Object>;
}

export function compareHealthCursor(a: HealthSyncCursor, b: HealthSyncCursor): number {
  if (a.endMs !== b.endMs) return a.endMs - b.endMs;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Select an oldest-first page without moving the committed cursor. The ID breaks ties
 * when a page boundary splits multiple samples at the same millisecond. A caller
 * reconciling a retention window can also supply its known IDs for late arrivals. */
export function nextHealthSyncBatch<T extends HealthSyncCursor>(
  samples: readonly T[],
  cursor: HealthSyncCursor,
  throughMs: number,
  limit: number = MAX_WATCHED_SAMPLES_PER_TYPE,
  retainedIds?: Set<string>
): T[] {
  if (!Number.isSafeInteger(throughMs) || !Number.isSafeInteger(cursor.endMs) || cursor.endMs < 0 ||
    typeof cursor.id !== 'string' || throughMs < cursor.endMs || !Number.isSafeInteger(limit) || limit < 1) return [];
  const byId = new Map<string, T>();
  for (const sample of samples) {
    if (!sample || !Number.isSafeInteger(sample.endMs) || sample.endMs <= 0 || sample.endMs > throughMs ||
      typeof sample.id !== 'string' || !sample.id || sample.id.trim() !== sample.id ||
      sample.id === cursor.id || (retainedIds ? retainedIds.has(sample.id) : compareHealthCursor(sample, cursor) <= 0)) continue;
    const prior = byId.get(sample.id);
    if (!prior || prior.endMs < sample.endMs) byId.set(sample.id, sample);
  }
  const ordered = Array.from(byId.values());
  ordered.sort((a: T, b: T): number => {
    // A replay of an over-capacity window must not starve forward progress.
    const aLate = compareHealthCursor(a, cursor) <= 0;
    const bLate = compareHealthCursor(b, cursor) <= 0;
    if (aLate !== bLate) return aLate ? 1 : -1;
    return aLate ? compareHealthCursor(b, a) : compareHealthCursor(a, b);
  });
  return ordered.slice(0, Math.min(limit, MAX_WATCHED_SAMPLES_PER_TYPE));
}

function clampNonNegative(value: number | undefined, max: number = Number.MAX_SAFE_INTEGER): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) return 0;
  return Math.min(max, value);
}

function clampNonNegativeInt(value: number | undefined, max: number = Number.MAX_SAFE_INTEGER): number {
  return Math.floor(clampNonNegative(value, max));
}

export function isValidHealthCalendarDate(dateStr: string | undefined | null): boolean {
  if (typeof dateStr !== 'string') return false;
  const trimmed = dateStr.trim();
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(trimmed);
  if (!match) return false;
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  if (!Number.isInteger(year) || year < 1970 || year > 2200) return false;
  if (!Number.isInteger(month) || month < 1 || month > 12) return false;
  if (!Number.isInteger(day) || day < 1 || day > 31) return false;
  const check = new Date(Date.UTC(year, month - 1, day));
  return check.getUTCFullYear() === year &&
    (check.getUTCMonth() + 1) === month &&
    check.getUTCDate() === day;
}

export function isDemoHealthScope(scope: string | undefined | null): boolean {
  const clean = typeof scope === 'string' ? scope.trim().toLowerCase() : '';
  return clean === 'demo' || clean.startsWith('demo:') || clean.startsWith('demo/');
}

export function sanitizeHealthScopeKey(scope: string | undefined | null): string {
  if (typeof scope !== 'string') return 'default';
  const cleaned = scope.replace(/[\u0000-\u001f\u007f]/g, '').trim();
  if (!cleaned) return 'default';
  return cleaned.slice(0, 128);
}

/**
 * Clock-skew safe refresh staleness check: recovers cleanly if `nowMs < lastRefreshMs`.
 */
export function utf8HealthByteLength(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff) {
      if (i + 1 < text.length) {
        const next = text.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          bytes += 4;
          i++;
          continue;
        }
      }
      bytes += 3;
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

export function isHealthSnapshotRefreshDue(
  lastRefreshMs: number,
  nowMs: number,
  refreshIntervalMs: number
): boolean {
  const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now();
  const safeLast = Number.isFinite(lastRefreshMs) && lastRefreshMs > 0 ? lastRefreshMs : 0;
  const safeInterval = Number.isFinite(refreshIntervalMs) && refreshIntervalMs > 0 ? refreshIntervalMs : 0;
  if (safeLast <= 0) return true;
  if (safeNow < safeLast) return true;
  return (safeNow - safeLast) >= safeInterval;
}

/**
 * Normalizes a single Huawei Health `dailyActivities` sample point, rejecting negative/NaN
 * fields and converting small calories (`cal`) to `kcal`.
 */
export function normalizeDailyActivitySample(fields: Record<string, Object> | undefined | null): HealthDailyActivitySampleDelta {
  if (!fields || typeof fields !== 'object' || Array.isArray(fields)) {
    return { steps: 0, distanceMeters: 0, caloriesKcal: 0, hasValidMetric: false };
  }
  const stepRaw = fields['step'];
  const distRaw = fields['distance'];
  const calRaw = fields['calorie'];
  let steps = 0;
  let distanceMeters = 0;
  let caloriesKcal = 0;
  let hasValidMetric = false;
  if (typeof stepRaw === 'number' && Number.isFinite(stepRaw) && stepRaw >= 0) {
    steps = Math.round(Math.min(MAX_DAILY_STEPS, stepRaw));
    hasValidMetric = true;
  }
  if (typeof distRaw === 'number' && Number.isFinite(distRaw) && distRaw >= 0) {
    distanceMeters = Math.round(Math.min(MAX_DAILY_DISTANCE_METERS, distRaw) * 10) / 10;
    hasValidMetric = true;
  }
  if (typeof calRaw === 'number' && Number.isFinite(calRaw) && calRaw >= 0) {
    caloriesKcal = Math.round(Math.min(MAX_DAILY_CALORIES_KCAL, calRaw / 1000) * 10) / 10;
    hasValidMetric = true;
  }
  return {
    steps: steps,
    distanceMeters: distanceMeters,
    caloriesKcal: caloriesKcal,
    hasValidMetric: hasValidMetric
  };
}

/**
 * Deduplicates watched wearable samples by non-empty `id` (keeping the latest `endMs`),
 * sorts chronologically by `endMs`, and retains the newest `maxCount` records.
 */
export function dedupeAndSortWatchedSamples<T extends HealthWatchedSampleLike>(
  samples: readonly T[],
  maxCount: number = MAX_WATCHED_SAMPLES_PER_TYPE
): T[] {
  const cap = Math.max(1, Math.floor(maxCount));
  const byId = new Map<string, T>();
  const anonymous: T[] = [];
  for (let i = 0; i < samples.length; i++) {
    const item = samples[i];
    if (!item || !Number.isFinite(item.endMs)) continue;
    const id = typeof item.id === 'string' ? item.id.trim() : '';
    if (!id) {
      anonymous.push(item);
      continue;
    }
    const prev = byId.get(id);
    if (!prev || item.endMs >= prev.endMs) {
      byId.set(id, item);
    }
  }
  const merged: T[] = Array.from(byId.values()).concat(anonymous);
  merged.sort((a: T, b: T): number => {
    if (a.endMs !== b.endMs) return a.endMs - b.endMs;
    const aId = typeof a.id === 'string' ? a.id : '';
    const bId = typeof b.id === 'string' ? b.id : '';
    return aId < bId ? -1 : aId > bId ? 1 : 0;
  });
  return merged.length > cap ? merged.slice(merged.length - cap) : merged;
}

export function formatHealthKitDate(timestampMs: number): string {
  const safeMs = Number.isFinite(timestampMs) && timestampMs > 0 ? timestampMs : Date.now();
  const d = new Date(safeMs);
  const y = String(d.getUTCFullYear());
  const m = String(d.getUTCMonth() + 1).padStart(2, '0');
  const day = String(d.getUTCDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

export function buildHealthKitDailySummary(input: HealthKitDailySummaryInput): HealthKitDailySummary {
  const updatedAt = clampNonNegativeInt(input.updatedAt);
  const dateRaw = isValidHealthCalendarDate(input.date)
    ? (input.date as string).trim()
    : formatHealthKitDate(updatedAt || Date.now());
  return {
    date: dateRaw,
    steps: clampNonNegativeInt(input.steps, MAX_DAILY_STEPS),
    calories: Math.round(clampNonNegative(input.calories, MAX_DAILY_CALORIES_KCAL)),
    activeMinutes: clampNonNegativeInt(input.activeMinutes, MAX_DAILY_ACTIVE_MINUTES),
    workoutCount: clampNonNegativeInt(input.workoutCount, MAX_DAILY_WORKOUT_COUNT),
    waterMl: Math.round(clampNonNegative(input.waterMl, MAX_DAILY_WATER_ML)),
    proteinGrams: Math.round(clampNonNegative(input.proteinGrams, MAX_DAILY_PROTEIN_GRAMS) * 10) / 10,
    updatedAt: updatedAt
  };
}

export function toHealthKitWaterPayload(amountMl: number, atMs: number = Date.now()): HealthKitWaterPayload | undefined {
  if (typeof amountMl !== 'number' || !Number.isFinite(amountMl) || amountMl < 1 || amountMl > 5000) {
    return undefined;
  }
  const safeMs = Number.isFinite(atMs) && atMs > 0 ? atMs : Date.now();
  return {
    kind: 'water',
    amountMl: Math.round(amountMl),
    at: new Date(safeMs).toISOString()
  };
}

export function toHealthKitProteinPayload(amountGrams: number, atMs: number = Date.now()): HealthKitProteinPayload | undefined {
  if (typeof amountGrams !== 'number' || !Number.isFinite(amountGrams) || amountGrams < 0.1 || amountGrams > 500) {
    return undefined;
  }
  const safeMs = Number.isFinite(atMs) && atMs > 0 ? atMs : Date.now();
  return {
    kind: 'protein',
    amountGrams: Math.round(amountGrams * 10) / 10,
    at: new Date(safeMs).toISOString()
  };
}

export function toHealthKitWorkoutPayload(
  sportType: number,
  durationMs: number,
  calories: number,
  startedMs: number,
  endedMs: number
): HealthKitWorkoutPayload | undefined {
  if (!Number.isFinite(sportType) || sportType < 0) return undefined;
  if (!Number.isFinite(startedMs) || startedMs <= 0 || !Number.isFinite(endedMs) || endedMs < startedMs) {
    return undefined;
  }
  const hasExplicitDuration = Number.isFinite(durationMs) && durationMs > 0;
  const rawSpanMs = endedMs - startedMs;
  if (!hasExplicitDuration && rawSpanMs > MAX_WORKOUT_DURATION_MS) {
    return undefined;
  }
  const effectiveDurationMs = Math.min(MAX_WORKOUT_DURATION_MS, hasExplicitDuration ? durationMs : rawSpanMs);
  return {
    sportType: Math.floor(sportType),
    durationMin: Math.min(MAX_DAILY_ACTIVE_MINUTES, Math.max(1, Math.round(effectiveDurationMs / 60000))),
    calories: Math.round(clampNonNegative(calories, MAX_DAILY_CALORIES_KCAL)),
    startedAt: new Date(startedMs).toISOString(),
    endedAt: new Date(endedMs).toISOString()
  };
}

export function healthKitStatusStringKey(state: HealthKitSyncState): string {
  if (state === 'ready') return 'health_kit_sync_status_ready';
  if (state === 'syncing') return 'health_kit_sync_status_syncing';
  if (state === 'unauthorized') return 'health_kit_sync_status_unauthorized';
  if (state === 'error') return 'health_kit_sync_status_error';
  return 'health_kit_sync_status_unavailable';
}
