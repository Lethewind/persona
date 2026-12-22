import { common } from '@kit.AbilityKit';
import type { BusinessError } from '@kit.BasicServicesKit';
import { workScheduler } from '@kit.BackgroundTasksKit';
import {
  WIDGET_STORE_LAST_BG_REFRESH_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_RECONCILE_FLAG_KEY
} from '../core/WidgetCards';
import {
  WIDGET_STORE_BG_HEALTH_KEY,
  WIDGET_REFRESH_WORK_ID,
  WORK_SCHEDULER_ABILITY_NAME,
  WORK_SCHEDULER_DEFAULT_CYCLE_MS,
  WORK_SCHEDULER_MIN_CYCLE_MS,
  computeAdaptiveWorkCycleMs,
  defaultWorkSchedulerHealth,
  isWidgetRefreshWork,
  parseWorkSchedulerHealth,
  workRefreshConstraints
} from '../core/WorkSchedulerPolicy';
import type { WorkSchedulerHealthState } from '../core/WorkSchedulerPolicy';
import { widgetSharedStore } from './WidgetSharedStore';

export { WIDGET_REFRESH_WORK_ID, WORK_SCHEDULER_ABILITY_NAME };
export const MIN_WORK_SCHEDULER_CYCLE_MS: number = WORK_SCHEDULER_MIN_CYCLE_MS;
export const DEFAULT_WORK_SCHEDULER_CYCLE_MS: number = WORK_SCHEDULER_DEFAULT_CYCLE_MS;
const WORK_NOT_FOUND_ERROR_CODE: number = 9700004;

export interface ScheduleRefreshOptions {
  consecutiveFailures?: number;
  lowBattery?: boolean;
  hasPendingWork?: boolean;
  batteryOkayOnly?: boolean;
  storageOkayOnly?: boolean;
}

export interface ReconcileResumeFlag {
  pendingCount: number;
  flaggedAt: number;
  reason: string;
}

function resolveBundleName(context: common.Context | undefined): string {
  try {
    const name = context?.applicationInfo?.name;
    if (typeof name === 'string' && name.trim().length > 0) {
      return name.trim();
    }
  } catch (_) {}
  return 'com.example.persona.harmony';
}

function parseReconcileFlag(raw: string): ReconcileResumeFlag | undefined {
  if (!raw || !raw.trim()) return undefined;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
    const rec = parsed as Record<string, Object>;
    const pendingCount = typeof rec['pendingCount'] === 'number' && Number.isFinite(rec['pendingCount'])
      ? Math.max(0, Math.floor(rec['pendingCount']))
      : 0;
    const flaggedAt = typeof rec['flaggedAt'] === 'number' && Number.isFinite(rec['flaggedAt'])
      ? Math.max(0, Math.floor(rec['flaggedAt']))
      : 0;
    const reason = typeof rec['reason'] === 'string' ? rec['reason'] : 'work_scheduler';
    return {
      pendingCount: pendingCount,
      flaggedAt: flaggedAt,
      reason: reason
    };
  } catch (_) {
    return undefined;
  }
}

export function isWorkSchedulerSupported(): boolean {
  try {
    return canIUse('SystemCapability.ResourceSchedule.WorkScheduler');
  } catch (_) {
    return false;
  }
}

export function buildWidgetRefreshWorkInfo(
  context: common.Context | undefined,
  cycleMs: number = DEFAULT_WORK_SCHEDULER_CYCLE_MS,
  options?: ScheduleRefreshOptions
): workScheduler.WorkInfo | undefined {
  const safeCycle = computeAdaptiveWorkCycleMs({
    baseCycleMs: cycleMs,
    consecutiveFailures: options?.consecutiveFailures,
    lowBattery: options?.lowBattery,
    hasPendingWork: options?.hasPendingWork
  });
  // Production cold starts have no battery reading. Defer non-urgent maintenance
  // to charging Wi-Fi by default; pending deliveries still require battery OK.
  const pending = options?.hasPendingWork === true;
  const conserve = options?.lowBattery ?? !pending;
  const constraints = workRefreshConstraints(conserve, pending);
  const info: workScheduler.WorkInfo = {
    workId: WIDGET_REFRESH_WORK_ID,
    bundleName: resolveBundleName(context),
    abilityName: WORK_SCHEDULER_ABILITY_NAME,
    isRepeat: true,
    isPersisted: true,
    repeatCycleTime: safeCycle
  };
  // A missing SDK enum must not turn deferred maintenance into an unrestricted job.
  try {
    const network = constraints.wifiOnly ? workScheduler.NetworkType.NETWORK_TYPE_WIFI :
      workScheduler.NetworkType.NETWORK_TYPE_ANY;
    if (!Number.isInteger(network)) return undefined;
    info.networkType = network;
    if (constraints.chargingOnly) {
      const charger = workScheduler.ChargingType.CHARGING_PLUGGED_ANY;
      if (!Number.isInteger(charger)) return undefined;
      info.isCharging = true;
      info.chargerType = charger;
    }
  } catch (_) {
    return undefined;
  }
  if (constraints.idleOnly) {
    info.isDeepIdle = true;
    info.idleWaitTime = 60_000;
  }
  if (options?.batteryOkayOnly !== false) {
    try {
      info.batteryStatus = workScheduler.BatteryStatus.BATTERY_STATUS_OKAY;
    } catch (_) {}
  }
  if (options?.storageOkayOnly !== false) {
    try {
      info.storageRequest = workScheduler.StorageRequest.STORAGE_LEVEL_OKAY;
    } catch (_) {}
  }
  return info;
}

function sameRefreshSchedule(a: workScheduler.WorkInfo, b: workScheduler.WorkInfo): boolean {
  return a.repeatCycleTime === b.repeatCycleTime && a.isRepeat === b.isRepeat && a.isPersisted === b.isPersisted &&
    a.networkType === b.networkType && a.batteryStatus === b.batteryStatus && a.storageRequest === b.storageRequest &&
    (a.isCharging === true) === (b.isCharging === true) && (!b.isCharging || a.chargerType === b.chargerType) &&
    (a.isDeepIdle === true) === (b.isDeepIdle === true) && (!b.isDeepIdle || a.idleWaitTime === b.idleWaitTime);
}

/**
 * Guarded wrapper around `@kit.BackgroundTasksKit` `workScheduler` for periodic widget
 * snapshot refresh and stale `'unknown'` mutation flagging across background suspensions.
 * Persists flags via multi-process-safe SQLite WAL (`widgetSharedStore`).
 */
export class NativeWorkSchedulerController {
  private registered?: workScheduler.WorkInfo;
  private scheduleGeneration: number = 0;

  get isScheduled(): boolean {
    return this.registered !== undefined;
  }

  // A persisted ID can outlive this controller. Never replace or cancel a foreign registration.
  private async refreshRegistration(context: common.Context, gen: number): Promise<boolean> {
    try {
      let work: workScheduler.WorkInfo;
      if (typeof workScheduler.obtainAllWorks === 'function') {
        const works = await workScheduler.obtainAllWorks();
        if (gen !== this.scheduleGeneration) return false;
        this.registered = undefined;
        const matching = works.filter((job: workScheduler.WorkInfo): boolean => job.workId === WIDGET_REFRESH_WORK_ID);
        if (matching.length === 0) return true;
        if (matching.length !== 1) return false;
        work = matching[0];
      } else {
        // Without inventory, getWorkStatus must either return our owned job or throw the SDK's
        // definitive work-not-found code (9700004) to prove the ID is free.
        if (typeof workScheduler.getWorkStatus !== 'function') {
          this.registered = undefined;
          return false;
        }
        try {
          work = await workScheduler.getWorkStatus(WIDGET_REFRESH_WORK_ID);
        } catch (err) {
          if (gen === this.scheduleGeneration) this.registered = undefined;
          return gen === this.scheduleGeneration && (err as BusinessError)?.code === WORK_NOT_FOUND_ERROR_CODE;
        }
        if (gen !== this.scheduleGeneration) return false;
        this.registered = undefined;
      }
      if (!work || work.bundleName !== resolveBundleName(context) ||
        !isWidgetRefreshWork(work.workId, work.abilityName)) return false;
      this.registered = work;
      return true;
    } catch (_) {
      if (gen === this.scheduleGeneration) this.registered = undefined;
      return false;
    }
  }

  async schedulePeriodicRefresh(
    context: common.Context,
    cycleMs: number = DEFAULT_WORK_SCHEDULER_CYCLE_MS,
    options?: ScheduleRefreshOptions
  ): Promise<boolean> {
    if (!isWorkSchedulerSupported()) return false;
    const gen = ++this.scheduleGeneration;
    const owned = await this.refreshRegistration(context, gen);
    return owned && gen === this.scheduleGeneration && this.installRefresh(context, cycleMs, options);
  }

  private installRefresh(context: common.Context, cycleMs: number, options?: ScheduleRefreshOptions): boolean {
    try {
      const next = buildWidgetRefreshWorkInfo(context, cycleMs, options);
      if (!next) return false;
      const previous = this.registered;
      if (previous) {
        if (previous.bundleName !== next.bundleName) return false;
        if (sameRefreshSchedule(previous, next)) return true;
        workScheduler.stopWork(previous, true);
        this.registered = undefined;
      }
      try {
        workScheduler.startWork(next);
        this.registered = next;
        return true;
      } catch (_) {
        // Preserve the existing periodic job if the system rejects a replacement.
        if (previous) {
          workScheduler.startWork(previous);
          this.registered = previous;
        }
        return false;
      }
    } catch (_) {
      return false;
    }
  }

  /**
   * Reads persisted scheduler health & pending work state before scheduling so production
   * background/cold-start calls automatically apply failure backoff and pending acceleration.
   * Fenced by `scheduleGeneration` so concurrent `cancelPeriodicRefresh()` cannot be resurrected.
   */
  async scheduleAdaptiveRefresh(
    context: common.Context,
    options?: ScheduleRefreshOptions
  ): Promise<boolean> {
    const gen = ++this.scheduleGeneration;
    const health = await this.readBackgroundHealth(context);
    if (gen !== this.scheduleGeneration) return false;
    let hasPendingWork = options?.hasPendingWork === true || health.pendingDelivery === true;
    if (!hasPendingWork) {
      try {
        const flagRaw = await widgetSharedStore.get(context, WIDGET_STORE_RECONCILE_FLAG_KEY, WIDGET_STORE_NAME);
        if (gen !== this.scheduleGeneration) return false;
        const flag = parseReconcileFlag(flagRaw);
        if (flag && flag.pendingCount > 0) hasPendingWork = true;
        if (!hasPendingWork) {
          const togglesRaw = await widgetSharedStore.get(context, WIDGET_STORE_PENDING_TOGGLES_KEY, WIDGET_STORE_NAME);
          if (gen !== this.scheduleGeneration) return false;
          if (togglesRaw && togglesRaw.trim().length > 2 && togglesRaw.trim() !== '[]') {
            hasPendingWork = true;
          }
        }
      } catch (_) {}
    }
    if (gen !== this.scheduleGeneration || !isWorkSchedulerSupported()) return false;
    const owned = await this.refreshRegistration(context, gen);
    if (!owned || gen !== this.scheduleGeneration) return false;
    return this.installRefresh(context, DEFAULT_WORK_SCHEDULER_CYCLE_MS, {
      consecutiveFailures: options?.consecutiveFailures !== undefined
        ? options.consecutiveFailures
        : health.consecutiveFailures,
      lowBattery: options?.lowBattery,
      hasPendingWork: hasPendingWork,
      batteryOkayOnly: options?.batteryOkayOnly,
      storageOkayOnly: options?.storageOkayOnly
    });
  }

  async cancelPeriodicRefresh(context: common.Context): Promise<boolean> {
    const gen = ++this.scheduleGeneration;
    if (!isWorkSchedulerSupported()) return false;
    const owned = await this.refreshRegistration(context, gen);
    if (!owned || gen !== this.scheduleGeneration) return false;
    const previous = this.registered;
    if (!previous) return true;
    if (previous.bundleName !== resolveBundleName(context)) return false;
    try {
      workScheduler.stopWork(previous, true);
      this.registered = undefined;
      return true;
    } catch (_) {
      return false;
    }
  }

  async flagReconcileNeededOnResume(
    context: common.Context,
    pendingCount: number,
    reason: string = 'work_scheduler'
  ): Promise<void> {
    const safeCount = Number.isFinite(pendingCount) ? Math.max(0, Math.floor(pendingCount)) : 0;
    try {
      const payload: ReconcileResumeFlag = {
        pendingCount: safeCount,
        flaggedAt: Date.now(),
        reason: reason
      };
      const writes: Record<string, string> = {};
      writes[WIDGET_STORE_RECONCILE_FLAG_KEY] = JSON.stringify(payload);
      writes[WIDGET_STORE_LAST_BG_REFRESH_KEY] = String(payload.flaggedAt);
      await widgetSharedStore.putMany(context, writes, WIDGET_STORE_NAME);
    } catch (_) {}
  }

  /**
   * Peeks the background reconcile flag WITHOUT clearing it so callers can wait until
   * `client.ready && client.connected` before actually running `reconcileWrites()`.
   */
  async peekReconcileNeededOnResume(context: common.Context): Promise<ReconcileResumeFlag | undefined> {
    try {
      const raw = await widgetSharedStore.get(context, WIDGET_STORE_RECONCILE_FLAG_KEY, WIDGET_STORE_NAME);
      return parseReconcileFlag(raw);
    } catch (_) {
      return undefined;
    }
  }

  async clearReconcileNeededOnResume(context: common.Context): Promise<void> {
    try {
      const writes: Record<string, string> = {};
      writes[WIDGET_STORE_RECONCILE_FLAG_KEY] = '';
      await widgetSharedStore.putMany(context, writes, WIDGET_STORE_NAME);
    } catch (_) {}
  }

  async consumeReconcileNeededOnResume(context: common.Context): Promise<ReconcileResumeFlag | undefined> {
    try {
      return await widgetSharedStore.update<ReconcileResumeFlag | undefined>(
        context,
        [WIDGET_STORE_RECONCILE_FLAG_KEY],
        (current: Record<string, string>) => {
          const flag = parseReconcileFlag(current[WIDGET_STORE_RECONCILE_FLAG_KEY] || '');
          const writes: Record<string, string> = {};
          if (flag) {
            writes[WIDGET_STORE_RECONCILE_FLAG_KEY] = '';
          }
          return { writes: writes, result: flag };
        },
        WIDGET_STORE_NAME
      );
    } catch (_) {
      return undefined;
    }
  }

  async readBackgroundHealth(context: common.Context): Promise<WorkSchedulerHealthState> {
    try {
      const raw = await widgetSharedStore.get(context, WIDGET_STORE_BG_HEALTH_KEY, WIDGET_STORE_NAME);
      return parseWorkSchedulerHealth(raw);
    } catch (_) {
      return defaultWorkSchedulerHealth();
    }
  }

  async clearBackgroundHealth(context: common.Context): Promise<void> {
    try {
      const writes: Record<string, string> = {};
      writes[WIDGET_STORE_BG_HEALTH_KEY] = '';
      await widgetSharedStore.putMany(context, writes, WIDGET_STORE_NAME);
    } catch (_) {}
  }

  /**
   * Cancels WorkScheduler & clears reconcile flag ONLY when forgetting the active or last
   * remaining paired Hub (`shouldCancel === true`). Forgetting an inactive secondary Hub
   * leaves background widget refresh intact for the active Hub.
   */
  async clearOnForget(
    _hubId: string,
    context: common.Context,
    shouldCancel: boolean = true
  ): Promise<void> {
    if (!shouldCancel) return;
    const cancellation = this.cancelPeriodicRefresh(context);
    const gen = this.scheduleGeneration;
    await cancellation;
    if (gen !== this.scheduleGeneration) return;
    try {
      const writes: Record<string, string> = {};
      writes[WIDGET_STORE_RECONCILE_FLAG_KEY] = '';
      writes[WIDGET_STORE_BG_HEALTH_KEY] = '';
      writes[WIDGET_STORE_LAST_BG_REFRESH_KEY] = '';
      if (typeof workScheduler.obtainAllWorks !== 'function') {
        await widgetSharedStore.putMany(context, writes, WIDGET_STORE_NAME);
        return;
      }
      // Recheck after the shared store's transaction queue, not just at submission.
      await widgetSharedStore.update<boolean>(context, [], () => {
        const empty: Record<string, string> = {};
        const current = gen === this.scheduleGeneration;
        return { writes: current ? writes : empty, result: current };
      }, WIDGET_STORE_NAME);
    } catch (_) {}
  }
}

export const nativeWorkScheduler: NativeWorkSchedulerController = new NativeWorkSchedulerController();

export function cancelWorkSchedulerOnForget(
  hubId: string,
  context: common.Context,
  shouldCancel: boolean = true
): Promise<void> {
  return nativeWorkScheduler.clearOnForget(hubId, context, shouldCancel);
}
