/**
 * Pure-TS policy helpers for HarmonyOS `WorkSchedulerExtensionAbility` (Wave 76).
 * Self-contained (zero relative or `@kit.` imports) so host Node tests and child-process
 * extensions can load it directly.
 */

export const WORK_SCHEDULER_MIN_CYCLE_MS: number = 20 * 60 * 1000;
export const WORK_SCHEDULER_DEFAULT_CYCLE_MS: number = 30 * 60 * 1000;
export const WORK_SCHEDULER_MAX_CYCLE_MS: number = 6 * 60 * 60 * 1000;
export const WORK_SCHEDULER_COOLDOWN_MS: number = 10 * 60 * 1000;
export const WORK_SCHEDULER_MAX_MUTATION_SCAN: number = 256;
export const WORK_SCHEDULER_MAX_FAILURE_STREAK: number = 8;
export const WIDGET_STORE_BG_HEALTH_KEY: string = 'work_bg_health';
export const WIDGET_REFRESH_WORK_ID: number = 2901;
export const WORK_SCHEDULER_ABILITY_NAME: string = 'PersonaWorkSchedulerAbility';
// Leave room for teardown before the platform's two-minute execution limit.
export const WORK_SCHEDULER_DEADLINE_MS: number = 90_000;

export function isWidgetRefreshWork(workId: number, abilityName: string): boolean {
  return workId === WIDGET_REFRESH_WORK_ID && abilityName === WORK_SCHEDULER_ABILITY_NAME;
}

export interface WorkRefreshConstraints {
  chargingOnly: boolean;
  wifiOnly: boolean;
  idleOnly: boolean;
}

export function workRefreshConstraints(lowBattery: boolean, hasPendingWork: boolean): WorkRefreshConstraints {
  // Time-sensitive deliveries may run before deep idle, but never lift the power/network gates.
  return { chargingOnly: lowBattery, wifiOnly: lowBattery, idleOnly: !hasPendingWork };
}

export interface WorkSchedulerHealthState {
  lastRunAt: number;
  lastSuccessAt: number;
  lastSkippedAt: number;
  consecutiveFailures: number;
  lastRefreshedForms: number;
  lastReason: string;
  pendingDelivery?: boolean;
  scanTruncated?: boolean;
}

export interface AdaptiveCycleInput {
  baseCycleMs?: number;
  consecutiveFailures?: number;
  lowBattery?: boolean;
  hasPendingWork?: boolean;
}

export interface BackgroundSkipInput {
  lastSuccessAt: number;
  nowMs: number;
  minCooldownMs?: number;
  force?: boolean;
  hasPendingToggles?: boolean;
  hasPendingReconcile?: boolean;
  meetingNeedsRollover?: boolean;
  pendingDelivery?: boolean;
}

export interface BackgroundOutcomeInput {
  nowMs: number;
  ok: boolean;
  skipped?: boolean;
  refreshedForms?: number;
  reason?: string;
  pendingDelivery?: boolean;
  scanTruncated?: boolean;
}

function safeNonNegativeInt(value: Object | number | undefined, fallback: number = 0): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  return Math.max(0, Math.floor(value));
}

function sanitizeReason(raw: Object | string | undefined, fallback: string = ''): string {
  if (typeof raw !== 'string') return fallback;
  let cleaned = '';
  for (let i = 0; i < raw.length && cleaned.length < 64; i++) {
    const code = raw.charCodeAt(i);
    if (code >= 0x20 && code !== 0x7f) {
      cleaned += raw.charAt(i);
    }
  }
  return cleaned.trim() || fallback;
}

export function defaultWorkSchedulerHealth(): WorkSchedulerHealthState {
  return {
    lastRunAt: 0,
    lastSuccessAt: 0,
    lastSkippedAt: 0,
    consecutiveFailures: 0,
    lastRefreshedForms: 0,
    lastReason: '',
    pendingDelivery: false,
    scanTruncated: false
  };
}

/**
 * Computes an adaptive periodic cycle clamped to `[20m, 6h]`:
 * - When `hasPendingWork && consecutiveFailures === 0 && !lowBattery`, accelerates to `20m`.
 * - Exponentially backs off on `consecutiveFailures` (up to `2^3 = 8x`).
 * - Doubles (minimum `60m`) under `lowBattery`.
 */
export function computeAdaptiveWorkCycleMs(input: AdaptiveCycleInput = {}): number {
  const baseRaw = typeof input.baseCycleMs === 'number' && Number.isFinite(input.baseCycleMs)
    ? Math.floor(input.baseCycleMs)
    : WORK_SCHEDULER_DEFAULT_CYCLE_MS;
  let cycle = Math.max(WORK_SCHEDULER_MIN_CYCLE_MS, Math.min(WORK_SCHEDULER_MAX_CYCLE_MS, baseRaw));
  const failures = Math.min(
    WORK_SCHEDULER_MAX_FAILURE_STREAK,
    safeNonNegativeInt(input.consecutiveFailures, 0)
  );
  const lowBattery = input.lowBattery === true;
  const hasPendingWork = input.hasPendingWork === true;

  if (hasPendingWork && failures === 0 && !lowBattery) {
    cycle = WORK_SCHEDULER_MIN_CYCLE_MS;
  } else if (failures > 0) {
    const exp = Math.min(3, failures);
    cycle = cycle * Math.pow(2, exp);
  }
  if (lowBattery) {
    cycle = Math.max(60 * 60 * 1000, cycle * 2);
  }
  return Math.max(WORK_SCHEDULER_MIN_CYCLE_MS, Math.min(WORK_SCHEDULER_MAX_CYCLE_MS, Math.floor(cycle)));
}

/** The OS can keep firing an older periodic request until the next foreground reschedule. */
export function shouldBackOffWork(state: WorkSchedulerHealthState, nowMs: number): boolean {
  const last = safeNonNegativeInt(state.lastRunAt);
  const failures = safeNonNegativeInt(state.consecutiveFailures);
  if (!last || !failures || !Number.isFinite(nowMs) || nowMs < last) return false;
  return nowMs - last < computeAdaptiveWorkCycleMs({ consecutiveFailures: failures });
}

/**
 * Returns true when a redundant background FormKit refresh can be skipped cleanly.
 * Clock-skew safe: if `nowMs < lastSuccessAt`, never skips.
 */
export function shouldSkipBackgroundRefresh(input: BackgroundSkipInput): boolean {
  if (input.force === true) return false;
  if (input.hasPendingToggles === true) return false;
  if (input.hasPendingReconcile === true) return false;
  if (input.meetingNeedsRollover === true) return false;
  if (input.pendingDelivery === true) return false;
  const lastSuccessAt = safeNonNegativeInt(input.lastSuccessAt, 0);
  const nowMs = safeNonNegativeInt(input.nowMs, 0);
  if (lastSuccessAt <= 0 || nowMs <= 0) return false;
  if (nowMs < lastSuccessAt) return false;
  const cooldown = typeof input.minCooldownMs === 'number' && Number.isFinite(input.minCooldownMs)
    ? Math.max(0, Math.floor(input.minCooldownMs))
    : WORK_SCHEDULER_COOLDOWN_MS;
  return (nowMs - lastSuccessAt) < cooldown;
}

export function parseWorkSchedulerHealth(raw: string | undefined | null): WorkSchedulerHealthState {
  if (typeof raw !== 'string' || !raw.trim()) return defaultWorkSchedulerHealth();
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return defaultWorkSchedulerHealth();
    }
    const rec = parsed as Record<string, Object>;
    return {
      lastRunAt: safeNonNegativeInt(rec['lastRunAt'], 0),
      lastSuccessAt: safeNonNegativeInt(rec['lastSuccessAt'], 0),
      lastSkippedAt: safeNonNegativeInt(rec['lastSkippedAt'], 0),
      consecutiveFailures: Math.min(
        WORK_SCHEDULER_MAX_FAILURE_STREAK,
        safeNonNegativeInt(rec['consecutiveFailures'], 0)
      ),
      lastRefreshedForms: safeNonNegativeInt(rec['lastRefreshedForms'], 0),
      lastReason: sanitizeReason(rec['lastReason'], ''),
      pendingDelivery: rec['pendingDelivery'] === true,
      scanTruncated: rec['scanTruncated'] === true
    };
  } catch (_) {
    return defaultWorkSchedulerHealth();
  }
}

export function serializeWorkSchedulerHealth(state: WorkSchedulerHealthState): string {
  return JSON.stringify({
    lastRunAt: safeNonNegativeInt(state.lastRunAt, 0),
    lastSuccessAt: safeNonNegativeInt(state.lastSuccessAt, 0),
    lastSkippedAt: safeNonNegativeInt(state.lastSkippedAt, 0),
    consecutiveFailures: Math.min(
      WORK_SCHEDULER_MAX_FAILURE_STREAK,
      safeNonNegativeInt(state.consecutiveFailures, 0)
    ),
    lastRefreshedForms: safeNonNegativeInt(state.lastRefreshedForms, 0),
    lastReason: sanitizeReason(state.lastReason, ''),
    pendingDelivery: state.pendingDelivery === true,
    scanTruncated: state.scanTruncated === true
  });
}

export function recordWorkSchedulerOutcome(
  prev: WorkSchedulerHealthState,
  outcome: BackgroundOutcomeInput
): WorkSchedulerHealthState {
  const nowMs = safeNonNegativeInt(outcome.nowMs, Date.now());
  const reason = sanitizeReason(outcome.reason, outcome.skipped ? 'cooldown_skip' : outcome.ok ? 'ok' : 'error');
  const pendingDelivery = outcome.pendingDelivery !== undefined ? outcome.pendingDelivery === true : prev.pendingDelivery === true;
  const scanTruncated = outcome.scanTruncated !== undefined ? outcome.scanTruncated === true : prev.scanTruncated === true;
  if (outcome.skipped === true) {
    return {
      lastRunAt: prev.lastRunAt,
      lastSuccessAt: prev.lastSuccessAt,
      lastSkippedAt: nowMs,
      consecutiveFailures: prev.consecutiveFailures,
      lastRefreshedForms: prev.lastRefreshedForms,
      lastReason: reason,
      pendingDelivery: pendingDelivery,
      scanTruncated: scanTruncated
    };
  }
  if (outcome.ok) {
    return {
      lastRunAt: nowMs,
      lastSuccessAt: nowMs,
      lastSkippedAt: prev.lastSkippedAt,
      consecutiveFailures: 0,
      lastRefreshedForms: safeNonNegativeInt(outcome.refreshedForms, 0),
      lastReason: reason,
      pendingDelivery: outcome.pendingDelivery === true,
      scanTruncated: scanTruncated
    };
  }
  return {
    lastRunAt: nowMs,
    lastSuccessAt: prev.lastSuccessAt,
    lastSkippedAt: prev.lastSkippedAt,
    consecutiveFailures: Math.min(WORK_SCHEDULER_MAX_FAILURE_STREAK, prev.consecutiveFailures + 1),
    lastRefreshedForms: safeNonNegativeInt(outcome.refreshedForms, 0),
    lastReason: reason,
    pendingDelivery: pendingDelivery,
    scanTruncated: scanTruncated
  };
}
