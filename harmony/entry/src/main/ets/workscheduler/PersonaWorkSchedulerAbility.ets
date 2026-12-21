import { WorkSchedulerExtensionAbility, workScheduler } from '@kit.BackgroundTasksKit';
import { formBindingData, formProvider } from '@kit.FormKit';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_LAST_BG_REFRESH_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_RECONCILE_FLAG_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  isPermanentFormUpdateError,
  normalizeWidgetFormName,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  reconcileWidgetMeetingAtTime,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject,
  toOverviewWidgetBindingObject,
  updateWidgetCardsBackgroundMeta
} from '../core/WidgetCards';
import type { WidgetCardsSnapshot, WidgetFormName } from '../core/WidgetCards';
import {
  WIDGET_STORE_BG_HEALTH_KEY,
  WORK_SCHEDULER_MAX_MUTATION_SCAN,
  parseWorkSchedulerHealth,
  recordWorkSchedulerOutcome,
  serializeWorkSchedulerHealth,
  shouldSkipBackgroundRefresh
} from '../core/WorkSchedulerPolicy';
import type { WorkSchedulerHealthState } from '../core/WorkSchedulerPolicy';
import { parseWidgetSnapshot } from '../core/WidgetSnapshot';
import { LocalStore } from '../platform/LocalStore';
import { widgetSharedStore } from '../platform/WidgetSharedStore';
import type { WidgetStoreMutation } from '../platform/WidgetSharedStore';

function parseStringArray(raw: string): string[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const out: string[] = [];
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      if (typeof item === 'string' && item.trim().length > 0 && !out.includes(item.trim())) {
        out.push(item.trim());
      }
    }
    return out;
  } catch (_) {
    return [];
  }
}

function parseStringRecord(raw: string): Record<string, string> {
  const out: Record<string, string> = {};
  if (!raw) return out;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return out;
    const rec = parsed as Record<string, Object>;
    const keys = Object.keys(rec);
    for (let i = 0; i < keys.length; i++) {
      const key = keys[i];
      const val = rec[key];
      if (typeof val === 'string' && val.trim().length > 0) {
        out[key] = val.trim();
      }
    }
  } catch (_) {}
  return out;
}

interface MutationScanResult {
  ok: boolean;
  count: number;
  truncated: boolean;
}

interface BackgroundMaintenanceSnapshot {
  skipped: boolean;
  health: WorkSchedulerHealthState;
  legacyRaw: string;
  updatedCards: WidgetCardsSnapshot;
  formIds: string[];
  dims: Record<string, string>;
  names: Record<string, string>;
  needsDelivery: boolean;
}

/**
 * Deferred background `WorkSchedulerExtensionAbility` that refreshes desktop FormKit widget
 * snapshots from multi-process SQLite WAL storage and inspects persisted unsettled mutations
 * (`"state":"unknown"` and crashed in-flight `"state":"pending"` with `"confirmedPending":false`)
 * plus queued widget todo toggles so `EntryAbility` / `ClientModel` reconciles on next resume.
 */
export default class PersonaWorkSchedulerAbility extends WorkSchedulerExtensionAbility {
  private runGeneration: number = 0;

  private isStaleRun(generation: number): boolean {
    return generation !== this.runGeneration;
  }

  onWorkStart(_work: workScheduler.WorkInfo): void {
    const generation = ++this.runGeneration;
    void this.runBackgroundMaintenance(generation);
  }

  onWorkStop(_work: workScheduler.WorkInfo): void {
    ++this.runGeneration;
  }

  private async countStaleUnknownMutations(generation: number): Promise<MutationScanResult> {
    const local = new LocalStore();
    try {
      await local.open(this.context);
      if (this.isStaleRun(generation)) {
        return { ok: false, count: 0, truncated: false };
      }
      const unknownKeys = await local.keys('mutations:', '"state":"unknown"');
      if (this.isStaleRun(generation)) {
        return { ok: false, count: 0, truncated: false };
      }
      const pendingKeys = await local.keys('mutations:', '"state":"pending"');
      const unsettled = new Set<string>();
      // Single SHARED budget across unknown + pending keys (never 256 + 256 = 512).
      let remaining = WORK_SCHEDULER_MAX_MUTATION_SCAN;
      let truncated = false;
      for (let i = 0; i < unknownKeys.length; i++) {
        if (this.isStaleRun(generation)) {
          return { ok: false, count: unsettled.size, truncated: truncated };
        }
        if (remaining <= 0) {
          truncated = true;
          break;
        }
        remaining--;
        unsettled.add(unknownKeys[i]);
      }
      // Crashed in-flight pending writes (`confirmedPending: false`) transition to 'unknown' on restore.
      for (let i = 0; i < pendingKeys.length; i++) {
        if (this.isStaleRun(generation)) {
          return { ok: false, count: unsettled.size, truncated: truncated };
        }
        const key = pendingKeys[i];
        if (unsettled.has(key)) continue;
        if (remaining <= 0) {
          truncated = true;
          break;
        }
        remaining--;
        try {
          const raw = await local.get(key);
          if (raw && raw.includes('"confirmedPending":false')) {
            unsettled.add(key);
          }
        } catch (_) {
          return { ok: false, count: unsettled.size, truncated: true };
        }
      }
      return { ok: true, count: unsettled.size, truncated: truncated };
    } catch (_) {
      return { ok: false, count: 0, truncated: false };
    } finally {
      try {
        await local.close();
      } catch (_) {}
    }
  }

  private async recordFailureBestEffort(generation: number, nowMs: number, reason: string): Promise<void> {
    if (this.isStaleRun(generation)) return;
    try {
      await widgetSharedStore.update<void>(
        this.context,
        [WIDGET_STORE_BG_HEALTH_KEY],
        (current: Record<string, string>): WidgetStoreMutation<void> => {
          if (this.isStaleRun(generation)) {
            return { writes: {}, result: undefined };
          }
          const latest = parseWorkSchedulerHealth(current[WIDGET_STORE_BG_HEALTH_KEY] || '');
          const next = recordWorkSchedulerOutcome(latest, {
            nowMs: nowMs,
            ok: false,
            refreshedForms: 0,
            reason: reason,
            pendingDelivery: true
          });
          const writes: Record<string, string> = {};
          writes[WIDGET_STORE_BG_HEALTH_KEY] = serializeWorkSchedulerHealth(next);
          return { writes: writes, result: undefined };
        },
        WIDGET_STORE_NAME
      );
    } catch (_) {}
  }

  async runBackgroundMaintenance(expectedGeneration?: number): Promise<number> {
    const generation = expectedGeneration !== undefined ? expectedGeneration : ++this.runGeneration;
    if (this.isStaleRun(generation)) return 0;
    const nowMs = Date.now();
    let refreshedForms = 0;
    let transientFailures = 0;
    let permanentFailures = 0;
    try {
      const scanResult = await this.countStaleUnknownMutations(generation);
      if (this.isStaleRun(generation)) return 0;
      const unknownMutationsCount = scanResult.count;

      const readKeys: string[] = [
        WIDGET_STORE_SNAPSHOT_KEY,
        WIDGET_STORE_CARDS_KEY,
        WIDGET_STORE_PENDING_TOGGLES_KEY,
        WIDGET_STORE_FORM_IDS_KEY,
        WIDGET_STORE_FORM_DIMS_KEY,
        WIDGET_STORE_FORM_NAMES_KEY,
        WIDGET_STORE_BG_HEALTH_KEY
      ];

      const prepared = await widgetSharedStore.update<BackgroundMaintenanceSnapshot>(
        this.context,
        readKeys,
        (current: Record<string, string>): WidgetStoreMutation<BackgroundMaintenanceSnapshot> => {
          // Transaction-level generation check prevents queued stale runs from writing (Astra P2-R2-01).
          if (this.isStaleRun(generation)) {
            return {
              writes: {},
              result: {
                skipped: true,
                health: parseWorkSchedulerHealth(current[WIDGET_STORE_BG_HEALTH_KEY] || ''),
                legacyRaw: '',
                updatedCards: parseWidgetCardsSnapshot(current[WIDGET_STORE_CARDS_KEY] || ''),
                formIds: [],
                dims: {},
                names: {},
                needsDelivery: false
              }
            };
          }
          const cardsSnapshot = parseWidgetCardsSnapshot(current[WIDGET_STORE_CARDS_KEY] || '');
          const pendingToggles = parsePendingTodoToggles(current[WIDGET_STORE_PENDING_TOGGLES_KEY] || '');
          const prevHealth = parseWorkSchedulerHealth(current[WIDGET_STORE_BG_HEALTH_KEY] || '');
          const rolledCards = reconcileWidgetMeetingAtTime(cardsSnapshot, nowMs);
          // Occurrence-aware rollover detection (Astra P2-R2-04).
          const meetingNeedsRollover = rolledCards !== cardsSnapshot && (
            rolledCards.nextMeetingPhase !== cardsSnapshot.nextMeetingPhase ||
            rolledCards.nextMeetingId !== cardsSnapshot.nextMeetingId ||
            rolledCards.nextMeetingStartsAtMs !== cardsSnapshot.nextMeetingStartsAtMs ||
            rolledCards.nextMeetingEndsAtMs !== cardsSnapshot.nextMeetingEndsAtMs ||
            rolledCards.nextMeetingRedacted !== cardsSnapshot.nextMeetingRedacted
          );
          // Conservative reconciliation on truncated scans (Astra P1-R2-03).
          const reconcileTotal = scanResult.truncated
            ? Math.max(1, unknownMutationsCount + pendingToggles.length)
            : (unknownMutationsCount + pendingToggles.length);
          const needsDelivery = meetingNeedsRollover || reconcileTotal > 0 || prevHealth.pendingDelivery === true;
          const skip = shouldSkipBackgroundRefresh({
            lastSuccessAt: prevHealth.lastSuccessAt,
            nowMs: nowMs,
            hasPendingToggles: pendingToggles.length > 0,
            hasPendingReconcile: reconcileTotal > 0 || scanResult.truncated,
            meetingNeedsRollover: meetingNeedsRollover,
            pendingDelivery: prevHealth.pendingDelivery === true
          });

          if (skip && scanResult.ok && !scanResult.truncated) {
            const skippedHealth = recordWorkSchedulerOutcome(prevHealth, {
              nowMs: nowMs,
              ok: true,
              skipped: true,
              reason: 'cooldown_skip',
              scanTruncated: scanResult.truncated
            });
            const skipWrites: Record<string, string> = {};
            skipWrites[WIDGET_STORE_BG_HEALTH_KEY] = serializeWorkSchedulerHealth(skippedHealth);
            return {
              writes: skipWrites,
              result: {
                skipped: true,
                health: skippedHealth,
                legacyRaw: '',
                updatedCards: rolledCards,
                formIds: [],
                dims: {},
                names: {},
                needsDelivery: false
              }
            };
          }

          const updatedCards: WidgetCardsSnapshot = updateWidgetCardsBackgroundMeta(
            rolledCards,
            pendingToggles.length,
            reconcileTotal,
            nowMs
          );

          const writes: Record<string, string> = {};
          writes[WIDGET_STORE_CARDS_KEY] = serializeWidgetCardsSnapshot(updatedCards);
          writes[WIDGET_STORE_LAST_BG_REFRESH_KEY] = String(nowMs);
          if (reconcileTotal > 0) {
            writes[WIDGET_STORE_RECONCILE_FLAG_KEY] = JSON.stringify({
              pendingCount: reconcileTotal,
              flaggedAt: nowMs,
              reason: scanResult.truncated
                ? 'scan_truncated'
                : unknownMutationsCount > 0
                  ? 'unknown_mutations'
                  : 'pending_widget_toggles'
            });
          }
          if (needsDelivery) {
            const markPending: WorkSchedulerHealthState = {
              lastRunAt: prevHealth.lastRunAt,
              lastSuccessAt: prevHealth.lastSuccessAt,
              lastSkippedAt: prevHealth.lastSkippedAt,
              consecutiveFailures: prevHealth.consecutiveFailures,
              lastRefreshedForms: prevHealth.lastRefreshedForms,
              lastReason: prevHealth.lastReason,
              pendingDelivery: true,
              scanTruncated: scanResult.truncated
            };
            writes[WIDGET_STORE_BG_HEALTH_KEY] = serializeWorkSchedulerHealth(markPending);
          }

          return {
            writes: writes,
            result: {
              skipped: false,
              health: prevHealth,
              legacyRaw: current[WIDGET_STORE_SNAPSHOT_KEY] || '',
              updatedCards: updatedCards,
              formIds: parseStringArray(current[WIDGET_STORE_FORM_IDS_KEY] || ''),
              dims: parseStringRecord(current[WIDGET_STORE_FORM_DIMS_KEY] || ''),
              names: parseStringRecord(current[WIDGET_STORE_FORM_NAMES_KEY] || ''),
              needsDelivery: needsDelivery
            }
          };
        },
        WIDGET_STORE_NAME
      );

      if (this.isStaleRun(generation) || prepared.skipped) return 0;

      const legacySnapshot = parseWidgetSnapshot(prepared.legacyRaw);
      const staleIds: string[] = [];

      for (let i = 0; i < prepared.formIds.length; i++) {
        if (this.isStaleRun(generation)) break;
        const formId = prepared.formIds[i];
        const dim = prepared.dims[formId] || '2*4';
        const formName: WidgetFormName = normalizeWidgetFormName(prepared.names[formId]);
        try {
          const payload = formName === 'PersonaWidgetCard'
            ? toOverviewWidgetBindingObject(legacySnapshot, prepared.updatedCards, dim, nowMs)
            : toCardFormBindingObject(formName, prepared.updatedCards, dim, nowMs);
          const binding = formBindingData.createFormBindingData(payload);
          await formProvider.updateForm(formId, binding);
          refreshedForms++;
        } catch (err) {
          // Prune ONLY permanent FormKit error codes (16501001 non-existent, 16501003 not owned).
          if (isPermanentFormUpdateError(err as Object)) {
            permanentFailures++;
            staleIds.push(formId);
          } else {
            transientFailures++;
          }
        }
      }

      if (!this.isStaleRun(generation)) {
        const eligibleCount = prepared.formIds.length - permanentFailures;
        const runOk = scanResult.ok && transientFailures === 0 && (eligibleCount <= 0 || refreshedForms > 0);
        const reason = !scanResult.ok
          ? 'scan_failed'
          : transientFailures > 0
            ? (refreshedForms > 0 ? 'partial_forms_failed' : 'forms_update_failed')
            : 'ok';
        const finalReadKeys: string[] = staleIds.length > 0
          ? [WIDGET_STORE_BG_HEALTH_KEY, WIDGET_STORE_FORM_IDS_KEY, WIDGET_STORE_FORM_DIMS_KEY, WIDGET_STORE_FORM_NAMES_KEY]
          : [WIDGET_STORE_BG_HEALTH_KEY];
        await widgetSharedStore.update<void>(
          this.context,
          finalReadKeys,
          (current: Record<string, string>): WidgetStoreMutation<void> => {
            if (this.isStaleRun(generation)) {
              return { writes: {}, result: undefined };
            }
            // Re-read latest health inside the transaction so concurrent updates/resets are never clobbered (Astra P2-08).
            const latestHealth = parseWorkSchedulerHealth(current[WIDGET_STORE_BG_HEALTH_KEY] || '');
            const nextHealth = recordWorkSchedulerOutcome(latestHealth, {
              nowMs: nowMs,
              ok: runOk,
              refreshedForms: refreshedForms,
              reason: reason,
              pendingDelivery: transientFailures > 0 || !scanResult.ok,
              scanTruncated: scanResult.truncated
            });
            const writes: Record<string, string> = {};
            writes[WIDGET_STORE_BG_HEALTH_KEY] = serializeWorkSchedulerHealth(nextHealth);
            if (staleIds.length > 0) {
              const curIds = parseStringArray(current[WIDGET_STORE_FORM_IDS_KEY] || '');
              const curDims = parseStringRecord(current[WIDGET_STORE_FORM_DIMS_KEY] || '');
              const curNames = parseStringRecord(current[WIDGET_STORE_FORM_NAMES_KEY] || '');
              const remaining = curIds.filter((id: string) => !staleIds.includes(id));
              const nextDims: Record<string, string> = {};
              const nextNames: Record<string, string> = {};
              const dimKeys = Object.keys(curDims);
              for (let i = 0; i < dimKeys.length; i++) {
                const key = dimKeys[i];
                if (!staleIds.includes(key)) nextDims[key] = curDims[key];
              }
              const nameKeys = Object.keys(curNames);
              for (let i = 0; i < nameKeys.length; i++) {
                const key = nameKeys[i];
                if (!staleIds.includes(key)) nextNames[key] = curNames[key];
              }
              writes[WIDGET_STORE_FORM_IDS_KEY] = JSON.stringify(remaining);
              writes[WIDGET_STORE_FORM_DIMS_KEY] = JSON.stringify(nextDims);
              writes[WIDGET_STORE_FORM_NAMES_KEY] = JSON.stringify(nextNames);
            }
            return { writes: writes, result: undefined };
          },
          WIDGET_STORE_NAME
        );
      }
    } catch (_) {
      if (!this.isStaleRun(generation)) {
        await this.recordFailureBestEffort(generation, nowMs, 'prepare_failed');
      }
    }
    return refreshedForms;
  }
}
