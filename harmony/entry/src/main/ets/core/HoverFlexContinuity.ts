/**
 * Pure TypeScript Mate X7 Hover-Flex tabletop layout, live context priority engine,
 * and outer-screen (cover) <-> dual <-> hover continuity ledger (Wave 68).
 * Zero ArkUI / `@kit.*` imports; ArkTS-strict compliant.
 */

import { resolveHoverSplitGeometry } from './FoldPosture';
import type { FoldPostureKind, HoverSplitGeometry } from './FoldPosture';
import { captureCockpitContinuity, restoreCockpitContinuity } from './TriFoldCockpit';
import type { CockpitContinuitySnapshot } from './TriFoldCockpit';
import type { WorkstationLayoutState } from './WorkstationLayout';

export type HoverDeckDensity = 'compact' | 'standard' | 'spacious';

export interface HoverFlexLayoutInput {
  readonly hoverMode: boolean;
  readonly windowHeightVp: number;
  readonly creaseTopVp: number;
  readonly creaseHeightVp: number;
  readonly keyboardHeightVp: number;
  readonly safeTopVp: number;
  readonly safeBottomVp: number;
}

export interface HoverFlexLayout extends HoverSplitGeometry {
  readonly density: HoverDeckDensity;
  readonly suspendedForKeyboard: boolean;
  readonly effectiveTopInsetVp: number;
  readonly effectiveBottomInsetVp: number;
}

export type HoverFlexMode = 'live_call' | 'recording' | 'approval' | 'swarm' | 'working' | 'idle';

export interface HoverFlexContextInput {
  readonly callActive: boolean;
  readonly callElapsedSeconds: number;
  readonly callTitle: string;
  readonly recordingCount: number;
  readonly recordingTitle: string;
  readonly needsYouCount: number;
  readonly pendingDecisionCount: number;
  readonly workingCount: number;
  readonly swarmCount: number;
  readonly swarmWorkingCount: number;
  readonly swarmWaitingCount: number;
  readonly swarmWorkerCount?: number;
}

export interface HoverFlexContext {
  readonly mode: HoverFlexMode;
  readonly callElapsedText: string;
  readonly callTitle: string;
  readonly recordingCount: number;
  readonly recordingTitle: string;
  readonly swarmCount: number;
  readonly swarmWorkingCount: number;
  readonly swarmWorkerCount: number;
  readonly swarmActiveCount: number;
  readonly queueOverflowCount: number;
}

export interface CoverContinuityRecord {
  readonly ownerScope: string;
  readonly snapshot: CockpitContinuitySnapshot;
  readonly hadActiveSelection: boolean;
  readonly sourcePosture: FoldPostureKind;
  readonly sequence: number;
  readonly capturedAtMs: number;
}

function sanitizeNonNegative(value: number): number {
  return Number.isFinite(value) && value > 0 ? value : 0;
}

function sanitizeCount(value: number): number {
  return Number.isFinite(value) && value > 0 ? Math.floor(value) : 0;
}

function inactiveHoverFlexLayout(suspendedForKeyboard: boolean): HoverFlexLayout {
  return {
    active: false,
    topPaneHeightVp: 0,
    creaseBandVp: 0,
    bottomPaneHeightVp: 0,
    density: 'compact',
    suspendedForKeyboard,
    effectiveTopInsetVp: 0,
    effectiveBottomInsetVp: 0
  };
}

/**
 * Computes safe-area-aware, keyboard-yielding Hover-Flex tabletop split geometry and deck density.
 * Automatically suspends split when an IME is visible so chat, keyboard, and deck never collide.
 */
export function resolveHoverFlexLayout(input: HoverFlexLayoutInput): HoverFlexLayout {
  if (!input.hoverMode) {
    return inactiveHoverFlexLayout(false);
  }
  const kb = sanitizeNonNegative(input.keyboardHeightVp);
  if (kb > 0) {
    return inactiveHoverFlexLayout(true);
  }
  const safeTop = sanitizeNonNegative(input.safeTopVp);
  const safeBottom = sanitizeNonNegative(input.safeBottomVp);
  const base = resolveHoverSplitGeometry(input.windowHeightVp, input.creaseTopVp, input.creaseHeightVp);
  if (!base.active) {
    return inactiveHoverFlexLayout(false);
  }
  const usableTop = base.topPaneHeightVp - safeTop;
  const usableBottom = base.bottomPaneHeightVp - safeBottom;
  if (usableTop < 160 || usableBottom < 120) {
    return inactiveHoverFlexLayout(false);
  }
  const density: HoverDeckDensity = usableBottom >= 260
    ? 'spacious'
    : (usableBottom >= 190 ? 'standard' : 'compact');
  return {
    active: true,
    topPaneHeightVp: base.topPaneHeightVp,
    creaseBandVp: base.creaseBandVp,
    bottomPaneHeightVp: base.bottomPaneHeightVp,
    density,
    suspendedForKeyboard: false,
    effectiveTopInsetVp: safeTop,
    effectiveBottomInsetVp: safeBottom
  };
}

/**
 * Formats live-call elapsed seconds as `mm:ss` (clamping invalid or negative values to `00:00`).
 */
export function formatHoverCallElapsed(seconds: number): string {
  const whole = sanitizeCount(seconds);
  const mins = Math.floor(whole / 60);
  const secs = whole % 60;
  const mm = mins < 10 ? '0' + String(mins) : String(mins);
  const ss = secs < 10 ? '0' + String(secs) : String(secs);
  return mm + ':' + ss;
}

/**
 * Resolves the highest-priority read-only tabletop status mode across active calls, recordings,
 * pending approvals, active Swarm teams, and running agent sessions.
 */
export function resolveHoverFlexContext(input: HoverFlexContextInput): HoverFlexContext {
  const recordingCount = sanitizeCount(input.recordingCount);
  const needsYouCount = sanitizeCount(input.needsYouCount);
  const pendingDecisionCount = sanitizeCount(input.pendingDecisionCount);
  const workingCount = sanitizeCount(input.workingCount);
  const swarmCount = sanitizeCount(input.swarmCount);
  const swarmWorkingCount = sanitizeCount(input.swarmWorkingCount);
  const swarmWaitingCount = sanitizeCount(input.swarmWaitingCount);
  const swarmActiveCount = swarmWorkingCount + swarmWaitingCount;
  const swarmWorkerCount = input.swarmWorkerCount !== undefined
    ? sanitizeCount(input.swarmWorkerCount)
    : swarmActiveCount;
  const queueOverflowCount = Math.max(0, pendingDecisionCount - 1);

  let mode: HoverFlexMode = 'idle';
  if (input.callActive) mode = 'live_call';
  else if (recordingCount > 0) mode = 'recording';
  else if (needsYouCount > 0 || pendingDecisionCount > 0) mode = 'approval';
  else if (swarmActiveCount > 0 || swarmCount > 0) mode = 'swarm';
  else if (workingCount > 0) mode = 'working';

  return {
    mode,
    callElapsedText: formatHoverCallElapsed(input.callElapsedSeconds),
    callTitle: (input.callTitle || '').trim(),
    recordingCount,
    recordingTitle: (input.recordingTitle || '').trim(),
    swarmCount,
    swarmWorkingCount,
    swarmWorkerCount,
    swarmActiveCount,
    queueOverflowCount
  };
}

/**
 * Scope-fenced continuity ledger preserving selected chat, draft, scroll anchor, and workbench tab
 * across Mate X7 cover <-> dual-unfolded <-> hover-tabletop transitions.
 */
export class CoverContinuityLedger {
  private entry: CoverContinuityRecord | null = null;
  private nextSeq: number = 1;

  capture(
    ownerScope: string,
    selectedKey: string,
    draftText: string,
    scrollAnchorId: string,
    scrollOffsetVp: number,
    inspectorTab: number,
    focusedPane: string,
    posture: FoldPostureKind,
    nowMs: number = 0
  ): CoverContinuityRecord | null {
    const scope = (ownerScope || '').trim();
    if (!scope) return null;
    const cleanKey = (selectedKey || '').trim();
    const record: CoverContinuityRecord = {
      ownerScope: scope,
      snapshot: captureCockpitContinuity(cleanKey, draftText, scrollAnchorId, scrollOffsetVp, inspectorTab, focusedPane, posture),
      hadActiveSelection: cleanKey.length > 0,
      sourcePosture: posture,
      sequence: this.nextSeq++,
      capturedAtMs: Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : 0
    };
    this.entry = record;
    return record;
  }

  peek(ownerScope: string): CoverContinuityRecord | null {
    const scope = (ownerScope || '').trim();
    if (!scope || this.entry === null || this.entry.ownerScope !== scope) {
      return null;
    }
    return this.entry;
  }

  restore(
    ownerScope: string,
    targetPosture: FoldPostureKind,
    workstation: WorkstationLayoutState
  ): CoverContinuityRecord | null {
    const current = this.peek(ownerScope);
    if (current === null) return null;
    return {
      ownerScope: current.ownerScope,
      snapshot: restoreCockpitContinuity(current.snapshot, workstation, targetPosture),
      hadActiveSelection: current.hadActiveSelection,
      sourcePosture: current.sourcePosture,
      sequence: current.sequence,
      capturedAtMs: current.capturedAtMs
    };
  }

  clear(): void {
    this.entry = null;
  }
}

/**
 * Selects the session key to keep focused when unfolding from cover to wide dual/hover posture:
 * prefers the preserved continuity key, then the current selection, then the first candidate.
 */
export function resolveFoldTargetKey(
  candidateKeys: readonly string[],
  currentSelectedKey: string,
  preservedKey: string
): string {
  if (!Array.isArray(candidateKeys) || candidateKeys.length === 0) return '';
  const preserved = (preservedKey || '').trim();
  if (preserved && candidateKeys.includes(preserved)) return preserved;
  const current = (currentSelectedKey || '').trim();
  if (current && candidateKeys.includes(current)) return current;
  const first = (candidateKeys[0] || '').trim();
  return first;
}
