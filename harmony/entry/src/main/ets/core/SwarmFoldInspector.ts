/**
 * Pure TypeScript scheduling, target selection, fleet-summary, and testable polling controller
 * helpers for mounting the read-only Live Swarm Board inside `FoldInspectorPanel` (`#34448`, `#34453`, Wave 66).
 * Zero ArkUI / `@kit.*` imports and ArkTS-strict compliant.
 */
import {
  extractSwarmFleetSummary,
  isSwarmCandidateSession,
  summarizeSwarmBoard,
  type SwarmBoardTarget,
  type SwarmBoardView,
  type SwarmFleetEntry,
  type SwarmInfoSummaryView
} from './SwarmBoard';

export const SWARM_POLL_ACTIVE_MS: number = 3000;
export const SWARM_POLL_IDLE_MS: number = 12000;
export const SWARM_POLL_CATCHUP_MS: number = 500;
export const SWARM_POLL_ERROR_BACKOFF_MS: readonly number[] = [5000, 10000, 20000, 30000];
export const SWARM_FLEET_MAX_ENTRIES: number = 6;

export interface SwarmSelectionInput {
  readonly kind: string;
  readonly id: string;
  readonly session: string;
  readonly machine: string;
  readonly data: Record<string, Object>;
}

export interface SwarmPollInput {
  readonly visible: boolean;
  readonly connected: boolean;
  readonly hasTarget: boolean;
  readonly unavailable: boolean;
  readonly forbidden: boolean;
  readonly present: boolean;
  readonly active: boolean;
  readonly errorCode: string;
  readonly recoveryFailed?: boolean;
  readonly consecutiveErrors: number;
  readonly hasMore: boolean;
}

export interface SwarmFleetRowInput {
  readonly key: string;
  readonly machine: string;
  readonly session: string;
  readonly id: string;
  readonly title: string;
  readonly data: Record<string, Object>;
}

export interface SwarmBreakdownLabels {
  readonly working: string;
  readonly waiting: string;
  readonly stopped: string;
}

export interface ActiveFleetSwarmSummary {
  readonly activeCount: number;
  readonly workingCount: number;
  readonly workerCount: number;
}

export interface SwarmPollSnapshot {
  readonly unavailable: boolean;
  readonly forbidden: boolean;
  readonly present: boolean;
  readonly active: boolean;
  readonly errorCode: string;
  readonly recoveryFailed?: boolean;
  readonly consecutiveErrors: number;
  readonly hasMore: boolean;
}

export interface SwarmPollContext {
  readonly ownerEpoch: number;
  readonly ownerScope: string;
  readonly ownerGen: number;
  readonly connected: boolean;
  readonly demo: boolean;
  readonly selection: SwarmSelectionInput | null;
}

export interface SwarmPollScheduler {
  setTimeout: (fn: () => void, delayMs: number) => number;
  clearTimeout: (handle: number) => void;
  now: () => number;
}

export interface SwarmPollAdapter {
  readContext: () => SwarmPollContext;
  isCurrentOwner: (ctx: SwarmPollContext) => boolean;
  refresh: (ctx: SwarmPollContext, target: SwarmBoardTarget, preferIncremental: boolean) => Promise<void>;
  readState: () => SwarmPollSnapshot;
  detach: () => void;
  reset: () => void;
}

function readString(data: Record<string, Object>, key: string): string {
  const val = data[key];
  return typeof val === 'string' ? val.trim() : '';
}

function normalizeSid(session: string | undefined | null, id: string | undefined | null): string {
  return (session || '').trim() || (id || '').trim();
}

function resolveTargetWithSummary(
  input: SwarmSelectionInput | undefined | null,
  summary: SwarmInfoSummaryView | null
): SwarmBoardTarget | null {
  if (!input) return null;
  const sid = normalizeSid(input.session, input.id);
  if (!sid) return null;
  const mid = (input.machine || '').trim();
  if (input.kind === 'conversation') {
    // Assistant conversation endpoints accept an optional machine query param.
    return { mid, sid, assistant: true };
  }
  if (input.kind === 'session') {
    if (!mid) return null;
    if (summary !== null && summary.present) {
      return { mid, sid, assistant: false };
    }
    const agent = readString(input.data, 'agent');
    const agentLabel = readString(input.data, 'agent_label');
    const launcher = readString(input.data, 'launcher');
    const sourceKind = readString(input.data, 'source_kind');
    if (isSwarmCandidateSession(agent, agentLabel, launcher, sourceKind, false)) {
      return { mid, sid, assistant: false };
    }
  }
  return null;
}

/**
 * Resolves the Swarm Board endpoint target for the selected inspector row, or returns `null`
 * so non-Swarm sessions never emit unnecessary `/swarm` requests.
 */
export function resolveFoldSwarmTarget(input: SwarmSelectionInput | undefined | null): SwarmBoardTarget | null {
  if (!input) return null;
  const summary = input.kind === 'session' ? extractSwarmFleetSummary(input.data) : null;
  return resolveTargetWithSummary(input, summary);
}

/**
 * Computes the next one-shot poll delay (ms), or `-1` when polling must stay stopped
 * (hidden pane, disconnected, unavailable/forbidden, or confirmed absent board).
 */
export function nextSwarmPollDelayMs(input: SwarmPollInput): number {
  if (!input.visible || !input.connected || !input.hasTarget || input.unavailable || input.forbidden) {
    return -1;
  }
  if (input.errorCode !== '' || input.recoveryFailed === true) {
    const errors = Number.isFinite(input.consecutiveErrors)
      ? Math.max(1, Math.floor(input.consecutiveErrors))
      : 1;
    const idx = Math.min(SWARM_POLL_ERROR_BACKOFF_MS.length - 1, errors - 1);
    return SWARM_POLL_ERROR_BACKOFF_MS[idx];
  }
  if (!input.present) {
    return -1;
  }
  if (input.hasMore) {
    return SWARM_POLL_CATCHUP_MS;
  }
  return input.active ? SWARM_POLL_ACTIVE_MS : SWARM_POLL_IDLE_MS;
}

function compareKeys(a: string, b: string): number {
  if (a === b) return 0;
  return a < b ? -1 : 1;
}

function collectFleetEntriesInternal(rows: readonly SwarmFleetRowInput[]): SwarmFleetEntry[] {
  const entries: SwarmFleetEntry[] = [];
  const seenKeys: Set<string> = new Set<string>();
  for (let i = 0; i < rows.length; i += 1) {
    const row = rows[i];
    const summary = extractSwarmFleetSummary(row.data);
    if (!summary || !summary.present) continue;
    const sid = normalizeSid(row.session, row.id);
    const mid = (row.machine || '').trim();
    if (!sid || !mid) continue;
    const key = (row.key || '').trim() || (mid + ':' + sid);
    if (seenKeys.has(key)) continue;
    seenKeys.add(key);
    entries.push({
      key,
      mid,
      sid,
      title: (row.title || '').trim() || sid,
      swarmTitle: summary.title,
      active: summary.active,
      workingCount: summary.workingCount,
      waitingCount: summary.waitingCount,
      workerCount: summary.workerCount
    });
  }
  entries.sort((a: SwarmFleetEntry, b: SwarmFleetEntry): number => {
    if (a.active !== b.active) return a.active ? -1 : 1;
    if (a.workingCount !== b.workingCount) return b.workingCount - a.workingCount;
    if (a.workerCount !== b.workerCount) return b.workerCount - a.workerCount;
    return compareKeys(a.key, b.key);
  });
  return entries;
}

/** Collects every eligible deduplicated Swarm session across the fleet without applying a display cap. */
export function collectAllFleetSwarmEntries(rows: readonly SwarmFleetRowInput[]): SwarmFleetEntry[] {
  return collectFleetEntriesInternal(rows);
}

/** Collects and deterministically ranks active/present Swarm sessions across the fleet up to `limit`. */
export function collectFleetSwarmEntries(
  rows: readonly SwarmFleetRowInput[],
  limit: number = SWARM_FLEET_MAX_ENTRIES
): SwarmFleetEntry[] {
  const safeLimit = Number.isFinite(limit) ? Math.max(0, Math.floor(limit)) : SWARM_FLEET_MAX_ENTRIES;
  if (safeLimit === 0) return [];
  return collectFleetEntriesInternal(rows).slice(0, safeLimit);
}

/** Summarizes active Swarm sessions strictly over `entry.active === true` rows. */
export function summarizeActiveFleetSwarms(entries: readonly SwarmFleetEntry[]): ActiveFleetSwarmSummary {
  let activeCount = 0;
  let workingCount = 0;
  let workerCount = 0;
  for (let i = 0; i < entries.length; i += 1) {
    const entry = entries[i];
    if (entry.active !== true) continue;
    activeCount += 1;
    workingCount += entry.workingCount;
    workerCount += entry.workerCount;
  }
  return { activeCount, workingCount, workerCount };
}

/** Builds a concise localized breakdown of working/waiting/stopped Swarm workers (omits zeros). */
export function swarmMemberBreakdownText(board: SwarmBoardView, labels: SwarmBreakdownLabels): string {
  const counts = summarizeSwarmBoard(board);
  const parts: string[] = [];
  if (counts.workingCount > 0) parts.push(String(counts.workingCount) + ' ' + labels.working);
  if (counts.waitingCount > 0) parts.push(String(counts.waitingCount) + ' ' + labels.waiting);
  if (counts.stoppedCount > 0) parts.push(String(counts.stoppedCount) + ' ' + labels.stopped);
  return parts.join(' · ');
}

/** Stable hard-identity key: changes only on owner, connection, demo, eligibility, or selected session change. */
export function swarmSelectionIdentityKey(
  ownerScope: string,
  ownerGen: number,
  connected: boolean,
  input: SwarmSelectionInput | undefined | null,
  demo: boolean = false,
  ownerEpoch: number = 0
): string {
  if (!input) {
    return JSON.stringify([ownerEpoch, ownerScope, ownerGen, connected, demo, false, '', '', '']);
  }
  const summary = extractSwarmFleetSummary(input.data);
  const isCandidate = resolveTargetWithSummary(input, summary) !== null;
  return JSON.stringify([
    ownerEpoch,
    ownerScope,
    ownerGen,
    connected,
    demo,
    isCandidate,
    input.kind,
    (input.machine || '').trim(),
    normalizeSid(input.session, input.id)
  ]);
}

/** Summary discovery and mutable activity key for coalesced same-target refresh decisions. */
export function swarmSelectionActivityKey(input: SwarmSelectionInput | undefined | null): string {
  if (!input) {
    return JSON.stringify([false, '', 0, 0, 0, false]);
  }
  const summary = extractSwarmFleetSummary(input.data);
  const workersRaw = input.data['swarm_workers'];
  const workersLen = Array.isArray(workersRaw) ? workersRaw.length : 0;
  const summaryPresent = summary !== null && summary.present;
  return JSON.stringify([
    summaryPresent,
    summary ? summary.swarmId : '',
    summary ? summary.workingCount : 0,
    summary ? summary.workerCount : 0,
    workersLen,
    summary ? summary.active : false
  ]);
}

/** Produces a combined change-detection digest (identity + summary presence + activity). */
export function swarmSelectionDigest(
  ownerScope: string,
  ownerGen: number,
  connected: boolean,
  input: SwarmSelectionInput | undefined | null,
  demo: boolean = false,
  ownerEpoch: number = 0
): string {
  return swarmSelectionIdentityKey(ownerScope, ownerGen, connected, input, demo, ownerEpoch) +
    '|' + swarmSelectionActivityKey(input);
}

interface ResolvedPollContext {
  readonly ctx: SwarmPollContext;
  readonly summaryPresent: boolean;
  readonly target: SwarmBoardTarget | null;
  readonly identityKey: string;
  readonly activityKey: string;
  readonly targetKey: string;
}

/**
 * Coordinates bounded one-shot polling for `FoldInspectorPanel` while keeping hard identity
 * replacements distinct from coalesced same-target metadata updates and retry backoff deadlines.
 */
export class SwarmFoldPollController {
  private readonly adapter: SwarmPollAdapter;
  private readonly scheduler: SwarmPollScheduler;
  private mounted: boolean = false;
  private visible: boolean = false;
  private timer: number = -1;
  private token: number = 0;
  private inFlight: boolean = false;
  private pendingMetadataRefresh: boolean = false;
  private pendingPresenceDiscovery: boolean = false;
  private lastIdentityKey: string = '';
  private lastActivityKey: string = '';
  private lastTargetKey: string = '';
  private lastSummaryPresent: boolean = false;
  private confirmedAbsent: boolean = false;
  private terminalStopped: boolean = false;
  private needsInitialLoad: boolean = true;
  private retryNotBeforeMs: number = 0;
  private rejectionStreak: number = 0;

  constructor(adapter: SwarmPollAdapter, scheduler: SwarmPollScheduler) {
    this.adapter = adapter;
    this.scheduler = scheduler;
  }

  private clearTimer(): void {
    if (this.timer !== -1) {
      this.scheduler.clearTimeout(this.timer);
      this.timer = -1;
    }
  }

  private invalidateInFlight(): void {
    this.clearTimer();
    this.token += 1;
    this.inFlight = false;
  }

  private targetIdentityOf(ctx: SwarmPollContext, target: SwarmBoardTarget | null): string {
    if (!target) return '';
    return JSON.stringify([ctx.ownerEpoch, ctx.ownerScope, ctx.ownerGen, ctx.demo, target.assistant ? 'a' : 's', target.mid, target.sid]);
  }

  private readResolvedContext(): ResolvedPollContext {
    const ctx = this.adapter.readContext();
    const summary = ctx.selection ? extractSwarmFleetSummary(ctx.selection.data) : null;
    const summaryPresent = summary !== null && summary.present;
    const target = resolveTargetWithSummary(ctx.selection, summary);
    return {
      ctx,
      summaryPresent,
      target,
      identityKey: swarmSelectionIdentityKey(ctx.ownerScope, ctx.ownerGen, ctx.connected, ctx.selection, ctx.demo, ctx.ownerEpoch),
      activityKey: swarmSelectionActivityKey(ctx.selection),
      targetKey: this.targetIdentityOf(ctx, target)
    };
  }

  private resetForHardChange(resolved: ResolvedPollContext): void {
    this.lastIdentityKey = resolved.identityKey;
    this.lastActivityKey = resolved.activityKey;
    this.lastTargetKey = resolved.targetKey;
    this.lastSummaryPresent = resolved.summaryPresent;
    this.confirmedAbsent = false;
    this.terminalStopped = false;
    this.needsInitialLoad = true;
    this.pendingMetadataRefresh = false;
    this.pendingPresenceDiscovery = false;
    this.retryNotBeforeMs = 0;
    this.rejectionStreak = 0;
    this.invalidateInFlight();
    this.adapter.reset();
  }

  mount(visible: boolean): void {
    this.mounted = true;
    this.visible = visible;
    const resolved = this.readResolvedContext();
    this.lastIdentityKey = resolved.identityKey;
    this.lastActivityKey = resolved.activityKey;
    this.lastSummaryPresent = resolved.summaryPresent;
    this.lastTargetKey = resolved.targetKey;
    this.confirmedAbsent = false;
    this.terminalStopped = false;
    this.needsInitialLoad = true;
    this.pendingMetadataRefresh = false;
    this.pendingPresenceDiscovery = false;
    this.retryNotBeforeMs = 0;
    this.rejectionStreak = 0;
    if (this.visible) {
      this.startRefresh(resolved.ctx, resolved.target, false);
    }
  }

  setVisible(visible: boolean): void {
    this.visible = visible;
    if (!this.mounted) return;
    if (!visible) {
      this.invalidateInFlight();
      this.pendingMetadataRefresh = false;
      this.pendingPresenceDiscovery = false;
      this.adapter.detach();
      return;
    }
    const resolved = this.readResolvedContext();
    if (!resolved.ctx.connected || !resolved.target) {
      this.resetForHardChange(resolved);
      this.lastTargetKey = '';
      return;
    }
    const targetChanged = resolved.targetKey !== this.lastTargetKey || resolved.identityKey !== this.lastIdentityKey;
    if (targetChanged) {
      this.resetForHardChange(resolved);
      this.startRefresh(resolved.ctx, resolved.target, false);
      return;
    }
    this.lastSummaryPresent = resolved.summaryPresent;
    this.lastActivityKey = resolved.activityKey;
    if (this.terminalStopped) {
      return;
    }
    const now = this.scheduler.now();
    if (this.retryNotBeforeMs > now) {
      this.scheduleAt(this.retryNotBeforeMs - now, !this.needsInitialLoad);
      return;
    }
    this.startRefresh(resolved.ctx, resolved.target, !this.needsInitialLoad);
  }

  onSelectionChanged(): void {
    if (!this.mounted) return;
    const resolved = this.readResolvedContext();
    const hardChange = resolved.identityKey !== this.lastIdentityKey || resolved.targetKey !== this.lastTargetKey;
    const becamePresent = !this.lastSummaryPresent && resolved.summaryPresent;
    const activityChange = resolved.activityKey !== this.lastActivityKey;

    if (hardChange) {
      this.resetForHardChange(resolved);
      if (this.visible && resolved.ctx.connected && resolved.target) {
        this.startRefresh(resolved.ctx, resolved.target, false);
      }
      return;
    }

    this.lastActivityKey = resolved.activityKey;
    this.lastSummaryPresent = resolved.summaryPresent;
    if (!activityChange || !this.visible || !resolved.ctx.connected || !resolved.target) {
      return;
    }
    if (this.terminalStopped) {
      return;
    }
    const now = this.scheduler.now();
    if (this.inFlight) {
      this.pendingMetadataRefresh = true;
      if (becamePresent) {
        this.pendingPresenceDiscovery = true;
      }
      return;
    }
    if (this.confirmedAbsent) {
      if (!becamePresent) {
        return;
      }
      if (this.retryNotBeforeMs > now) {
        this.pendingPresenceDiscovery = true;
        return;
      }
      this.confirmedAbsent = false;
      this.pendingPresenceDiscovery = false;
      this.clearTimer();
      this.scheduleAt(SWARM_POLL_CATCHUP_MS, !this.needsInitialLoad);
      return;
    }
    if (this.retryNotBeforeMs > now) {
      this.pendingMetadataRefresh = true;
      if (becamePresent) {
        this.pendingPresenceDiscovery = true;
      }
      return;
    }
    this.pendingMetadataRefresh = true;
    if (this.timer === -1) {
      this.scheduleAt(SWARM_POLL_CATCHUP_MS, !this.needsInitialLoad);
    }
  }

  dispose(): void {
    this.mounted = false;
    this.visible = false;
    this.pendingMetadataRefresh = false;
    this.pendingPresenceDiscovery = false;
    this.confirmedAbsent = false;
    this.terminalStopped = false;
    this.needsInitialLoad = true;
    this.retryNotBeforeMs = 0;
    this.rejectionStreak = 0;
    this.invalidateInFlight();
    this.adapter.reset();
  }

  private scheduleAt(delayMs: number, preferIncremental: boolean): void {
    this.clearTimer();
    const token = this.token;
    this.timer = this.scheduler.setTimeout(() => {
      this.timer = -1;
      if (!this.mounted || !this.visible || token !== this.token) return;
      if (this.terminalStopped) return;
      const resolved = this.readResolvedContext();
      if (!resolved.ctx.connected || !resolved.target) {
        this.resetForHardChange(resolved);
        return;
      }
      if (resolved.identityKey !== this.lastIdentityKey || resolved.targetKey !== this.lastTargetKey) {
        this.resetForHardChange(resolved);
        this.startRefresh(resolved.ctx, resolved.target, false);
        return;
      }
      this.startRefresh(resolved.ctx, resolved.target, preferIncremental);
    }, delayMs);
  }

  private startRefresh(ctx: SwarmPollContext, target: SwarmBoardTarget | null, preferIncremental: boolean): void {
    this.clearTimer();
    if (!this.mounted || !this.visible) return;
    if (!ctx.connected || !target) {
      this.inFlight = false;
      this.needsInitialLoad = true;
      this.adapter.reset();
      return;
    }
    this.token += 1;
    const token = this.token;
    this.inFlight = true;
    this.needsInitialLoad = false;
    this.pendingMetadataRefresh = false;
    this.pendingPresenceDiscovery = false;
    void this.adapter.refresh(ctx, target, preferIncremental).then(() => {
      if (!this.mounted || !this.visible || token !== this.token) return;
      this.inFlight = false;
      const latest = this.readResolvedContext();
      if (!latest.ctx.connected) {
        this.resetForHardChange(latest);
        return;
      }
      if (latest.identityKey !== this.lastIdentityKey || latest.targetKey !== this.lastTargetKey) {
        this.resetForHardChange(latest);
        if (latest.target) {
          this.startRefresh(latest.ctx, latest.target, false);
        }
        return;
      }
      if (!this.adapter.isCurrentOwner(ctx)) return;
      const state = this.adapter.readState();
      const retryableError = state.errorCode !== '' || state.recoveryFailed === true;
      if (!retryableError) {
        this.rejectionStreak = 0;
      }
      if (state.unavailable || state.forbidden) {
        this.clearTimer();
        this.terminalStopped = true;
        this.confirmedAbsent = false;
        this.pendingMetadataRefresh = false;
        this.pendingPresenceDiscovery = false;
        this.retryNotBeforeMs = 0;
        return;
      }
      if (!retryableError && !state.present) {
        this.confirmedAbsent = true;
        this.terminalStopped = false;
        this.retryNotBeforeMs = 0;
        this.pendingMetadataRefresh = false;
        if (this.pendingPresenceDiscovery && latest.summaryPresent && latest.target) {
          this.pendingPresenceDiscovery = false;
          this.confirmedAbsent = false;
          this.scheduleAt(SWARM_POLL_CATCHUP_MS, true);
        } else {
          this.pendingPresenceDiscovery = false;
        }
        return;
      }
      this.confirmedAbsent = false;
      this.terminalStopped = false;
      const delay = nextSwarmPollDelayMs({
        visible: true,
        connected: latest.ctx.connected,
        hasTarget: true,
        unavailable: state.unavailable,
        forbidden: state.forbidden,
        present: state.present,
        active: state.active,
        errorCode: state.errorCode,
        recoveryFailed: state.recoveryFailed,
        consecutiveErrors: state.consecutiveErrors,
        hasMore: state.hasMore
      });
      if (retryableError && delay > 0) {
        this.retryNotBeforeMs = this.scheduler.now() + delay;
        this.scheduleAt(delay, true);
        return;
      }
      this.retryNotBeforeMs = 0;
      if (this.pendingMetadataRefresh) {
        this.pendingMetadataRefresh = false;
        this.pendingPresenceDiscovery = false;
        // Coalesce follow-up refresh within 500ms (never dropped when delay === 0).
        this.scheduleAt(delay > 0 ? Math.min(delay, SWARM_POLL_CATCHUP_MS) : SWARM_POLL_CATCHUP_MS, true);
        return;
      }
      this.pendingPresenceDiscovery = false;
      if (delay > 0) {
        this.scheduleAt(delay, true);
      }
    }).catch(() => {
      if (!this.mounted || !this.visible || token !== this.token) return;
      this.inFlight = false;
      const latest = this.readResolvedContext();
      if (!latest.ctx.connected) {
        this.resetForHardChange(latest);
        return;
      }
      if (latest.identityKey !== this.lastIdentityKey || latest.targetKey !== this.lastTargetKey) {
        this.resetForHardChange(latest);
        if (latest.target) {
          this.startRefresh(latest.ctx, latest.target, false);
        }
        return;
      }
      if (!this.adapter.isCurrentOwner(ctx)) return;
      this.confirmedAbsent = false;
      this.rejectionStreak += 1;
      const delay = nextSwarmPollDelayMs({
        visible: true,
        connected: latest.ctx.connected,
        hasTarget: true,
        unavailable: false,
        forbidden: false,
        present: false,
        active: false,
        errorCode: 'swarm_load_failed',
        consecutiveErrors: this.rejectionStreak,
        hasMore: false
      });
      if (delay > 0) {
        this.retryNotBeforeMs = this.scheduler.now() + delay;
        this.scheduleAt(delay, true);
      }
    });
  }
}
