/**
 * Pure TypeScript scope-fenced dual-window synchronization hub for `DetachedWindowPage.ets`
 * and `NativeFloatWindow.ets` (Wave 69). Zero ArkUI / `@kit.*` imports; ArkTS-strict compliant.
 */

import {
  formatCrossPaneComposerSnippet,
  MAX_DROP_TEXT_CHARS,
  mergeDroppedTextIntoDraft,
  sanitizeDropText
} from './DragDropPayload';
import type { CrossPaneDropPayload } from './DragDropPayload';

export const MAX_PENDING_CROSS_WINDOW_DROPS: number = 16;

export interface DetachedSyncEnvelope {
  readonly ownerScope: string;
  readonly hubId: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly codeTab: number;
  readonly swarmCount: number;
  readonly swarmWorking: number;
  readonly swarmWorkers: number;
  readonly revision: number;
  readonly updatedAtMs: number;
}

export interface CrossWindowDropEnvelope {
  readonly ownerScope: string;
  readonly hubId: string;
  readonly targetMachine: string;
  readonly targetSession: string;
  readonly payload: CrossPaneDropPayload;
  readonly dropSeq: number;
  readonly enqueuedAtMs: number;
}

export type DetachedReconcileAction = 'close' | 'follow' | 'keep';

export interface DetachedReconcileResult {
  readonly action: DetachedReconcileAction;
  readonly targetMachineId: string;
  readonly targetSessionId: string;
  readonly targetTitle: string;
  readonly targetTab: number;
}

function cleanText(raw: string | undefined | null): string {
  return typeof raw === 'string' ? raw.trim() : '';
}

function cleanCount(raw: number): number {
  return Number.isFinite(raw) && raw > 0 ? Math.floor(raw) : 0;
}

function cleanTab(raw: number): number {
  return Number.isFinite(raw) && raw >= 0 ? Math.floor(raw) : 0;
}

function cloneDropPayload(p: CrossPaneDropPayload): CrossPaneDropPayload {
  if (p.kind === 'inbox_item') {
    return { kind: 'inbox_item', id: p.id, title: p.title, source: p.source, preview: p.preview, manager: p.manager };
  }
  if (p.kind === 'todo_item') {
    return { kind: 'todo_item', id: p.id, title: p.title, status: p.status, dueLabel: p.dueLabel, notes: p.notes, manager: p.manager };
  }
  if (p.kind === 'meeting_item') {
    return { kind: 'meeting_item', id: p.id, title: p.title, whenLabel: p.whenLabel, summary: p.summary, manager: p.manager };
  }
  if (p.kind === 'agent_session') {
    return { kind: 'agent_session', machine: p.machine, session: p.session, title: p.title, status: p.status, manager: p.manager };
  }
  if (p.kind === 'swarm_worker') {
    return { kind: 'swarm_worker', machine: p.machine, session: p.session, workerName: p.workerName, role: p.role, state: p.state };
  }
  return { kind: 'code_file', path: p.path, name: p.name, directory: p.directory, cwd: p.cwd };
}

export function mergeCrossWindowDropsIntoDraft(
  draft: string,
  drops: readonly CrossWindowDropEnvelope[],
  maxLen: number
): string {
  let next = draft;
  for (let i = 0; i < drops.length; i++) {
    next = mergeDroppedTextIntoDraft(next, formatCrossPaneComposerSnippet(drops[i].payload), maxLen);
  }
  return next;
}

export function canPublishMainSelection(
  connected: boolean,
  demo: boolean,
  profileId: string,
  isChat: boolean,
  machine: string,
  sessionOrId: string
): boolean {
  return (connected || demo) &&
    cleanText(profileId).length > 0 &&
    isChat &&
    cleanText(machine).length > 0 &&
    cleanText(sessionOrId).length > 0;
}

export interface CrossWindowDraftDrainResult {
  readonly nextDraft: string;
  readonly mergedCount: number;
  // Total items not merged cleanly: drops held back for later plus an oversized item cut to fit an empty draft.
  readonly truncatedCount: number;
  // Stable key identifying the leading deferred/truncated drop so callers notify the user once per head item.
  readonly overflowKey: string;
}

const MAX_TRACKED_OVERFLOW_TARGETS: number = 32;

/**
 * Tracks notified overflow drop keys independently per conversation target so switching
 * between chats never clears or overwrites another chat's notification dedup state.
 */
export class OverflowToastTracker {
  private notifiedByTarget: Map<string, string> = new Map();

  shouldNotify(
    scope: string,
    hubId: string,
    machine: string,
    session: string,
    overflowKey: string,
    notifyOnFull: boolean
  ): boolean {
    const targetKey = JSON.stringify([cleanText(scope), cleanText(hubId), cleanText(machine), cleanText(session)]);
    if (!overflowKey) {
      this.notifiedByTarget.delete(targetKey);
      return false;
    }
    if (this.notifiedByTarget.get(targetKey) === overflowKey) {
      return false;
    }
    if (!notifyOnFull) {
      return false;
    }
    if (this.notifiedByTarget.has(targetKey)) {
      this.notifiedByTarget.delete(targetKey);
    }
    this.notifiedByTarget.set(targetKey, overflowKey);
    while (this.notifiedByTarget.size > MAX_TRACKED_OVERFLOW_TARGETS) {
      const oldest = this.notifiedByTarget.keys().next().value;
      if (oldest === undefined) break;
      this.notifiedByTarget.delete(oldest);
    }
    return true;
  }

  clear(): void {
    this.notifiedByTarget.clear();
  }
}

export interface SubWindowIdentity {
  readonly hubId: string;
  readonly scope: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly openedAtMs: number;
}

export function matchesSubWindowIdentity(
  live: SubWindowIdentity | undefined,
  expected: SubWindowIdentity
): boolean {
  if (!live || expected.openedAtMs <= 0) return false;
  return live.hubId === expected.hubId &&
    live.scope === expected.scope &&
    live.machineId === expected.machineId &&
    live.sessionId === expected.sessionId &&
    live.openedAtMs === expected.openedAtMs;
}

export async function runReconcileScopeLifecycle<T>(
  hub: DetachedWindowSyncHub,
  nextPrimaryScope: string,
  nextHubId: string,
  connectedOrDemo: boolean,
  targetsToClose: readonly T[],
  onSyncUpdated: (env: DetachedSyncEnvelope | null) => void,
  isTargetStillStale: (target: T) => boolean,
  closeTarget: (target: T) => Promise<void>,
  isEpochCurrent: () => boolean
): Promise<void> {
  const cleanScope = cleanText(nextPrimaryScope);
  const cleanHub = cleanText(nextHubId);
  const active = hub.currentEnvelope;
  if (!connectedOrDemo) {
    // Clear both the disconnected scope and disconnected hub so a prior-scope envelope
    // on the same disconnected hub cannot survive, while unrelated live hubs keep their state.
    if (!cleanScope && !cleanHub) {
      hub.clearAll();
    } else {
      if (cleanScope) hub.clearForScope(cleanScope);
      if (cleanHub) hub.clearForHub(cleanHub);
    }
    onSyncUpdated(hub.currentEnvelope);
  } else if (active !== null && (active.ownerScope !== cleanScope || active.hubId !== cleanHub)) {
    // Connected primary-owner switch (Index.ets scopeChanged): replace the single main-window
    // sync envelope for the newly active primary owner; non-matching subwindows close below.
    hub.clearAll();
    onSyncUpdated(null);
  }
  for (let i = 0; i < targetsToClose.length; i++) {
    if (!isEpochCurrent()) return;
    const target = targetsToClose[i];
    if (!isTargetStillStale(target)) continue;
    await closeTarget(target);
  }
}

export async function runForgetProfileLifecycle<T>(
  hub: DetachedWindowSyncHub,
  hubId: string,
  targetsToClose: readonly T[],
  shouldCloseFloat: boolean,
  onSyncAndOwnersCleared: () => void,
  isTargetStillOwned: (target: T) => boolean,
  closeTarget: (target: T) => Promise<void>,
  isFloatStillOwned: () => boolean,
  closeFloat: () => Promise<void>
): Promise<void> {
  const cleanHub = cleanText(hubId);
  if (!cleanHub) return;
  // Invalidate sync state and owner map synchronously before any async window teardown.
  hub.clearForHub(cleanHub);
  onSyncAndOwnersCleared();
  // Do NOT gate mandatory profile teardown on a shared reconcile epoch; verify ownership per target instead.
  for (let i = 0; i < targetsToClose.length; i++) {
    const target = targetsToClose[i];
    if (isTargetStillOwned(target)) {
      await closeTarget(target);
    }
  }
  if (shouldCloseFloat && isFloatStillOwned()) {
    await closeFloat();
  }
}

/**
 * Coordinates live main-window selection, Swarm pulse counts, and bounded cross-window drop
 * handoffs with strict `(ownerScope, hubId)` fencing, separate envelope/drop counters, and
 * a monotonic `syncVersion` that never rolls backward.
 */
export class DetachedWindowSyncHub {
  private activeEnvelope: DetachedSyncEnvelope | null = null;
  private pendingDrops: CrossWindowDropEnvelope[] = [];
  private wasCleared: boolean = false;
  private nextEnvelopeRev: number = 1;
  private nextDropSeq: number = 1;
  private nextSyncVersion: number = 1;

  get revision(): number {
    return this.nextEnvelopeRev - 1;
  }

  get syncVersion(): number {
    return this.nextSyncVersion - 1;
  }

  get currentEnvelope(): DetachedSyncEnvelope | null {
    return this.activeEnvelope;
  }

  get pendingDropCount(): number {
    return this.pendingDrops.length;
  }

  getEnvelope(scope: string, hubId: string): DetachedSyncEnvelope | null {
    const cleanScope = cleanText(scope);
    const cleanHub = cleanText(hubId);
    if (!cleanScope || !cleanHub || this.activeEnvelope === null) return null;
    if (this.activeEnvelope.ownerScope !== cleanScope || this.activeEnvelope.hubId !== cleanHub) {
      return null;
    }
    return this.activeEnvelope;
  }

  publishMainSelection(
    scope: string,
    hubId: string,
    machineId: string,
    sessionId: string,
    title: string,
    codeTab: number,
    nowMs: number = 0
  ): DetachedSyncEnvelope | null {
    const cleanScope = cleanText(scope);
    const cleanHub = cleanText(hubId);
    const cleanMachine = cleanText(machineId);
    const cleanSession = cleanText(sessionId);
    const cleanTitle = cleanText(title);
    const nextTab = cleanTab(codeTab);
    if (!cleanScope || !cleanHub || !cleanMachine || !cleanSession) return null;
    const prev = this.activeEnvelope;
    const sameOwner = prev !== null && prev.ownerScope === cleanScope && prev.hubId === cleanHub;
    if (
      sameOwner &&
      prev !== null &&
      prev.machineId === cleanMachine &&
      prev.sessionId === cleanSession &&
      prev.title === cleanTitle &&
      prev.codeTab === nextTab
    ) {
      return prev;
    }
    if (!sameOwner && prev !== null) {
      this.pendingDrops = this.pendingDrops.filter(
        (item: CrossWindowDropEnvelope) => item.ownerScope === cleanScope && item.hubId === cleanHub
      );
    }
    this.wasCleared = false;
    const env: DetachedSyncEnvelope = {
      ownerScope: cleanScope,
      hubId: cleanHub,
      machineId: cleanMachine,
      sessionId: cleanSession,
      title: cleanTitle,
      codeTab: nextTab,
      swarmCount: sameOwner && prev !== null ? prev.swarmCount : 0,
      swarmWorking: sameOwner && prev !== null ? prev.swarmWorking : 0,
      swarmWorkers: sameOwner && prev !== null ? prev.swarmWorkers : 0,
      revision: this.nextEnvelopeRev++,
      updatedAtMs: cleanCount(nowMs)
    };
    this.nextSyncVersion++;
    this.activeEnvelope = env;
    return env;
  }

  publishSwarmTelemetry(
    scope: string,
    hubId: string,
    activeCount: number,
    workingCount: number,
    workerCount: number,
    nowMs: number = 0
  ): DetachedSyncEnvelope | null {
    const cleanScope = cleanText(scope);
    const cleanHub = cleanText(hubId);
    if (!cleanScope || !cleanHub) return null;
    const prev = this.activeEnvelope;
    // Do NOT allow stray telemetry to claim ownership before a main selection is published.
    if (prev === null || prev.ownerScope !== cleanScope || prev.hubId !== cleanHub) {
      return null;
    }
    const nextActive = cleanCount(activeCount);
    const nextWorking = cleanCount(workingCount);
    const nextWorkers = cleanCount(workerCount);
    if (
      prev.swarmCount === nextActive &&
      prev.swarmWorking === nextWorking &&
      prev.swarmWorkers === nextWorkers
    ) {
      return prev;
    }
    const env: DetachedSyncEnvelope = {
      ownerScope: cleanScope,
      hubId: cleanHub,
      machineId: prev.machineId,
      sessionId: prev.sessionId,
      title: prev.title,
      codeTab: prev.codeTab,
      swarmCount: nextActive,
      swarmWorking: nextWorking,
      swarmWorkers: nextWorkers,
      revision: this.nextEnvelopeRev++,
      updatedAtMs: cleanCount(nowMs)
    };
    this.nextSyncVersion++;
    this.activeEnvelope = env;
    return env;
  }

  enqueueCrossWindowDrop(
    scope: string,
    hubId: string,
    payload: CrossPaneDropPayload,
    nowMs: number = 0,
    targetMachine: string = '',
    targetSession: string = ''
  ): CrossWindowDropEnvelope | null {
    const cleanScope = cleanText(scope);
    const cleanHub = cleanText(hubId);
    if (!cleanScope || !cleanHub || !payload) return null;
    const prev = this.activeEnvelope;
    if (prev === null || prev.ownerScope !== cleanScope || prev.hubId !== cleanHub) {
      return null;
    }
    const rawMachine = cleanText(targetMachine);
    const rawSession = cleanText(targetSession);
    if ((rawMachine.length > 0) !== (rawSession.length > 0)) {
      return null;
    }
    const boundMachine = rawMachine.length > 0 ? rawMachine : prev.machineId;
    const boundSession = rawSession.length > 0 ? rawSession : prev.sessionId;
    const record: CrossWindowDropEnvelope = {
      ownerScope: cleanScope,
      hubId: cleanHub,
      targetMachine: boundMachine,
      targetSession: boundSession,
      payload: cloneDropPayload(payload),
      dropSeq: this.nextDropSeq++,
      enqueuedAtMs: cleanCount(nowMs)
    };
    this.nextSyncVersion++;
    this.pendingDrops.push(record);
    while (this.pendingDrops.length > MAX_PENDING_CROSS_WINDOW_DROPS) {
      this.pendingDrops.shift();
    }
    return record;
  }

  drainPendingDrops(
    scope: string,
    hubId: string,
    targetMachine?: string,
    targetSession?: string
  ): CrossWindowDropEnvelope[] {
    const cleanScope = cleanText(scope);
    const cleanHub = cleanText(hubId);
    if (!cleanScope || !cleanHub || this.pendingDrops.length === 0) return [];
    const ownerLevelDrain = targetMachine === undefined && targetSession === undefined;
    const wantMachine = cleanText(targetMachine);
    const wantSession = cleanText(targetSession);
    if (!ownerLevelDrain && (!wantMachine || !wantSession)) return [];
    const matched: CrossWindowDropEnvelope[] = [];
    const remaining: CrossWindowDropEnvelope[] = [];
    for (let i = 0; i < this.pendingDrops.length; i++) {
      const item = this.pendingDrops[i];
      const ownerOk = item.ownerScope === cleanScope && item.hubId === cleanHub;
      const targetOk = ownerLevelDrain || (item.targetMachine === wantMachine && item.targetSession === wantSession);
      if (ownerOk && targetOk) {
        matched.push(item);
      } else {
        remaining.push(item);
      }
    }
    this.pendingDrops = remaining;
    return matched;
  }

  drainFittingDropsForDraft(
    scope: string,
    hubId: string,
    targetMachine: string,
    targetSession: string,
    currentDraft: string,
    maxLen: number
  ): CrossWindowDraftDrainResult {
    const cleanScope = cleanText(scope);
    const cleanHub = cleanText(hubId);
    const wantMachine = cleanText(targetMachine);
    const wantSession = cleanText(targetSession);
    const limit = Number.isFinite(maxLen) && maxLen > 0 ? Math.floor(maxLen) : 0;
    let nextDraft = currentDraft;
    if (!cleanScope || !cleanHub || !wantMachine || !wantSession || this.pendingDrops.length === 0) {
      return { nextDraft, mergedCount: 0, truncatedCount: 0, overflowKey: '' };
    }
    let mergedCount = 0;
    let truncatedCount = 0;
    let overflowKey = '';
    let targetFull = false;
    const remaining: CrossWindowDropEnvelope[] = [];
    for (let i = 0; i < this.pendingDrops.length; i++) {
      const item = this.pendingDrops[i];
      const matches = item.ownerScope === cleanScope &&
        item.hubId === cleanHub &&
        item.targetMachine === wantMachine &&
        item.targetSession === wantSession;
      if (!matches) {
        remaining.push(item);
        continue;
      }
      if (targetFull) {
        remaining.push(item);
        truncatedCount++;
        continue;
      }
      const cleanDrop = sanitizeDropText(formatCrossPaneComposerSnippet(item.payload), MAX_DROP_TEXT_CHARS).trim();
      if (!cleanDrop) continue;
      const needsGap = nextDraft.length > 0 && !/\s$/.test(nextDraft);
      const combinedLen = nextDraft.length + (needsGap ? 1 : 0) + cleanDrop.length;
      if (combinedLen <= limit) {
        nextDraft = mergeDroppedTextIntoDraft(nextDraft, cleanDrop, limit);
        mergedCount++;
      } else if (nextDraft.length === 0 && limit > 0) {
        nextDraft = cleanDrop.slice(0, limit);
        mergedCount++;
        truncatedCount++;
        overflowKey = JSON.stringify([cleanScope, cleanHub, wantMachine, wantSession, 'cut', item.dropSeq]);
        targetFull = true;
      } else {
        remaining.push(item);
        truncatedCount++;
        overflowKey = JSON.stringify([cleanScope, cleanHub, wantMachine, wantSession, 'hold', item.dropSeq]);
        targetFull = true;
      }
    }
    this.pendingDrops = remaining;
    return { nextDraft, mergedCount, truncatedCount, overflowKey };
  }

  reconcileDetachedTarget(
    windowScope: string,
    windowHubId: string,
    windowMachineId: string,
    windowSessionId: string,
    followMainSelection: boolean
  ): DetachedReconcileResult {
    const wScope = cleanText(windowScope);
    const wHub = cleanText(windowHubId);
    const wMachine = cleanText(windowMachineId);
    const wSession = cleanText(windowSessionId);
    if (!wScope || !wHub) {
      return { action: 'close', targetMachineId: '', targetSessionId: '', targetTitle: '', targetTab: 0 };
    }
    const active = this.activeEnvelope;
    if (active === null) {
      if (this.wasCleared) {
        return { action: 'close', targetMachineId: '', targetSessionId: '', targetTitle: '', targetTab: 0 };
      }
      return { action: 'keep', targetMachineId: wMachine, targetSessionId: wSession, targetTitle: '', targetTab: 0 };
    }
    if (active.ownerScope !== wScope || active.hubId !== wHub) {
      return { action: 'close', targetMachineId: '', targetSessionId: '', targetTitle: '', targetTab: 0 };
    }
    const sameSession = active.machineId === wMachine && active.sessionId === wSession;
    if (followMainSelection && active.machineId && active.sessionId && !sameSession) {
      return {
        action: 'follow',
        targetMachineId: active.machineId,
        targetSessionId: active.sessionId,
        targetTitle: active.title,
        targetTab: active.codeTab
      };
    }
    return {
      action: 'keep',
      targetMachineId: wMachine,
      targetSessionId: wSession,
      targetTitle: sameSession ? active.title : '',
      targetTab: sameSession ? active.codeTab : 0
    };
  }

  clearForScope(scope: string): void {
    const cleanScope = cleanText(scope);
    if (!cleanScope) return;
    if (this.activeEnvelope !== null && this.activeEnvelope.ownerScope === cleanScope) {
      this.activeEnvelope = null;
      this.wasCleared = true;
      this.nextSyncVersion++;
    }
    this.pendingDrops = this.pendingDrops.filter((item: CrossWindowDropEnvelope) => item.ownerScope !== cleanScope);
  }

  clearForHub(hubId: string): void {
    const cleanHub = cleanText(hubId);
    if (!cleanHub) return;
    if (this.activeEnvelope !== null && this.activeEnvelope.hubId === cleanHub) {
      this.activeEnvelope = null;
      this.wasCleared = true;
      this.nextSyncVersion++;
    }
    this.pendingDrops = this.pendingDrops.filter((item: CrossWindowDropEnvelope) => item.hubId !== cleanHub);
  }

  clearAll(): void {
    this.activeEnvelope = null;
    this.pendingDrops = [];
    this.wasCleared = true;
    this.nextSyncVersion++;
  }
}
