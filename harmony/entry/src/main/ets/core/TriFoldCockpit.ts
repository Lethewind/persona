/**
 * Pure TypeScript Mate XT tri-fold cockpit transition planner, continuity snapshot helpers,
 * and hinge-bounce stabilizer (Wave 67). Zero ArkUI / `@kit.*` imports; ArkTS-strict compliant.
 */
import { NARROW_STACK_MAX_WIDTH_VP } from './FoldPosture';
import type { FoldAdaptiveLayout, FoldPostureKind } from './FoldPosture';
import {
  hasSavedInspectorOpenForPosture,
  INSPECTOR_TAB_MAX,
  resolveInspectorOpenForPosture,
  resolveInspectorTabForPosture
} from './WorkstationLayout';
import type { WorkstationLayoutState } from './WorkstationLayout';

export const TRI_FOLD_TRANSITION_DEBOUNCE_MS: number = 120;

export interface CockpitContinuitySnapshot {
  readonly selectedKey: string;
  readonly draftText: string;
  readonly scrollAnchorId: string;
  readonly scrollOffsetVp: number;
  readonly inspectorTab: number;
  readonly focusedPane: string;
  readonly posture: FoldPostureKind;
}

export interface PostureTransitionInput {
  readonly previousPosture: FoldPostureKind | '';
  readonly nextLayout: FoldAdaptiveLayout;
  readonly workstation: WorkstationLayoutState;
  readonly oldWide: boolean;
  readonly nextWide: boolean;
  readonly currentInspectorOpen: boolean;
  readonly currentInspectorUserToggled: boolean;
  readonly currentInspectorTab: number;
  readonly currentCollapsed: boolean;
  readonly currentInspectorCollapsedRail: boolean;
  readonly hasProfile: boolean;
  readonly narrowFullscreen: boolean;
}

export interface PostureTransitionPlan {
  readonly nextPosture: FoldPostureKind;
  readonly inspectorOpen: boolean;
  readonly inspectorUserToggled: boolean;
  readonly inspectorTab: number;
  readonly inspectorTabChanged: boolean;
  readonly collapsed: boolean;
  readonly inspectorCollapsedRail: boolean;
  readonly clearNarrowFullscreen: boolean;
  readonly clearPhoneHeaderHeight: boolean;
  /** Contract guarantee: posture transitions never tear down the active conversation or draft. */
  readonly shouldPreserveConversation: boolean;
}

export interface PostureTimerScheduler {
  setTimeout: (fn: () => void, delayMs: number) => number;
  clearTimeout: (handle: number) => void;
  now?: () => number;
}

/** Captures UI continuity state prior to a fold posture transition. */
export function captureCockpitContinuity(
  selectedKey: string,
  draftText: string,
  scrollAnchorId: string,
  scrollOffsetVp: number,
  inspectorTab: number,
  focusedPane: string,
  posture: FoldPostureKind
): CockpitContinuitySnapshot {
  return {
    selectedKey: selectedKey || '',
    draftText: draftText || '',
    scrollAnchorId: scrollAnchorId || '',
    scrollOffsetVp: Number.isFinite(scrollOffsetVp) && scrollOffsetVp >= 0 ? scrollOffsetVp : 0,
    inspectorTab: Number.isFinite(inspectorTab) ? Math.max(0, Math.min(INSPECTOR_TAB_MAX, Math.floor(inspectorTab))) : 0,
    focusedPane: focusedPane || 'chat',
    posture
  };
}

/**
 * Restores a continuity snapshot after a posture change, preserving selection, composer draft,
 * and scroll anchor verbatim while resolving the destination posture's preferred inspector tab.
 */
export function restoreCockpitContinuity(
  snapshot: CockpitContinuitySnapshot,
  workstation: WorkstationLayoutState,
  targetPosture: FoldPostureKind
): CockpitContinuitySnapshot {
  return {
    selectedKey: snapshot.selectedKey,
    draftText: snapshot.draftText,
    scrollAnchorId: snapshot.scrollAnchorId,
    scrollOffsetVp: Number.isFinite(snapshot.scrollOffsetVp) && snapshot.scrollOffsetVp >= 0 ? snapshot.scrollOffsetVp : 0,
    inspectorTab: resolveInspectorTabForPosture(workstation, targetPosture, snapshot.inspectorTab),
    focusedPane: snapshot.focusedPane,
    posture: targetPosture
  };
}

function isTriFoldKind(posture: string): boolean {
  return posture === 'trifold_unfolded' || posture === 'trifold_angled';
}

function sameLayoutMetrics(a: FoldAdaptiveLayout, b: FoldAdaptiveLayout): boolean {
  return a.posture === b.posture &&
    a.navigationMode === b.navigationMode &&
    a.masterWidth === b.masterWidth &&
    a.masterMin === b.masterMin &&
    a.masterMax === b.masterMax &&
    a.detailMin === b.detailMin &&
    a.supportsInspector === b.supportsInspector &&
    a.autoShowInspector === b.autoShowInspector &&
    a.collapseRailForInspector === b.collapseRailForInspector &&
    a.inspectorWidth === b.inspectorWidth &&
    a.hoverMode === b.hoverMode &&
    a.cardColumns === b.cardColumns;
}

/**
 * Computes deterministic pane/inspector/rail state across cold start and every single ↔ dual ↔ triple
 * ↔ angled transition while restoring each destination posture's saved open state & tab.
 */
export function planPostureTransition(input: PostureTransitionInput): PostureTransitionPlan {
  const posture = input.nextLayout.posture;
  let inspectorOpen = input.currentInspectorOpen;
  let inspectorUserToggled = input.currentInspectorUserToggled;
  let inspectorTab = Number.isFinite(input.currentInspectorTab)
    ? Math.max(0, Math.min(INSPECTOR_TAB_MAX, Math.floor(input.currentInspectorTab)))
    : 0;
  let collapsed = input.currentCollapsed;
  let inspectorCollapsedRail = input.currentInspectorCollapsedRail;

  const isColdStart = input.previousPosture === '';
  const postureChanged = !isColdStart && input.previousPosture !== posture;
  if (input.nextLayout.supportsInspector && (isColdStart || postureChanged)) {
    const wasTriFold = isTriFoldKind(input.previousPosture);
    const isNowTriFold = isTriFoldKind(posture);
    const hasSavedOpen = hasSavedInspectorOpenForPosture(input.workstation, posture);
    const defaultOpen = input.nextLayout.autoShowInspector;
    if (hasSavedOpen) {
      inspectorOpen = resolveInspectorOpenForPosture(input.workstation, posture, defaultOpen);
      inspectorUserToggled = true;
    } else if (isColdStart || wasTriFold !== isNowTriFold || !input.currentInspectorUserToggled) {
      inspectorOpen = defaultOpen;
      inspectorUserToggled = false;
    }
    inspectorTab = resolveInspectorTabForPosture(input.workstation, posture, inspectorTab);
  }

  if (!input.nextLayout.supportsInspector) {
    inspectorUserToggled = false;
    inspectorOpen = false;
  }

  const effectiveInspectorVisible = input.nextWide && input.nextLayout.supportsInspector && input.hasProfile &&
    (inspectorUserToggled ? inspectorOpen : (input.nextLayout.autoShowInspector || inspectorOpen));

  const needsInspectorRail = effectiveInspectorVisible && input.nextLayout.collapseRailForInspector;
  if (needsInspectorRail && !collapsed) {
    collapsed = true;
    inspectorCollapsedRail = true;
  } else if (!needsInspectorRail && inspectorCollapsedRail) {
    collapsed = false;
    inspectorCollapsedRail = false;
  }

  if (!input.nextWide && (collapsed || inspectorCollapsedRail)) {
    collapsed = false;
    inspectorCollapsedRail = false;
  }

  return {
    nextPosture: posture,
    inspectorOpen,
    inspectorUserToggled,
    inspectorTab,
    inspectorTabChanged: inspectorTab !== input.currentInspectorTab,
    collapsed,
    inspectorCollapsedRail,
    clearNarrowFullscreen: input.nextWide && input.narrowFullscreen,
    clearPhoneHeaderHeight: input.oldWide && !input.nextWide,
    shouldPreserveConversation: true
  };
}

export interface HydrationCurrentState {
  readonly inspectorOpen: boolean;
  readonly inspectorUserToggled: boolean;
  readonly inspectorTab: number;
  readonly collapsed: boolean;
  readonly inspectorCollapsedRail: boolean;
}

/**
 * Reconciles a hydrated posture transition plan with any local inspector open/tab mutations
 * recorded before async storage loading completed.
 */
export function reconcileHydrationPlan(
  plan: PostureTransitionPlan,
  openDirty: boolean,
  tabDirty: boolean,
  current: HydrationCurrentState
): PostureTransitionPlan {
  if (openDirty) {
    return {
      nextPosture: plan.nextPosture,
      inspectorOpen: current.inspectorOpen,
      inspectorUserToggled: current.inspectorUserToggled,
      inspectorTab: tabDirty ? current.inspectorTab : plan.inspectorTab,
      inspectorTabChanged: !tabDirty && plan.inspectorTabChanged,
      collapsed: current.collapsed,
      inspectorCollapsedRail: current.inspectorCollapsedRail,
      clearNarrowFullscreen: false,
      clearPhoneHeaderHeight: false,
      shouldPreserveConversation: true
    };
  }
  if (tabDirty) {
    return {
      nextPosture: plan.nextPosture,
      inspectorOpen: plan.inspectorOpen,
      inspectorUserToggled: plan.inspectorUserToggled,
      inspectorTab: current.inspectorTab,
      inspectorTabChanged: false,
      collapsed: plan.collapsed,
      inspectorCollapsedRail: plan.inspectorCollapsedRail,
      clearNarrowFullscreen: plan.clearNarrowFullscreen,
      clearPhoneHeaderHeight: plan.clearPhoneHeaderHeight,
      shouldPreserveConversation: true
    };
  }
  return plan;
}

/**
 * Stabilizes rapid hinge-bounce transitions during unfold gestures:
 * overflow-critical shrinks (narrow windows / unsupported inspector) commit immediately,
 * same-posture metric updates commit immediately while canceling any stale flip timer,
 * and lateral multi-pane posture oscillations debounce within `debounceMs`.
 * `dispose()` is terminal.
 */
export class TriFoldPostureStabilizer {
  private readonly scheduler: PostureTimerScheduler;
  private readonly debounceMs: number;
  private readonly maxWaitMs: number;
  private timer: number = 0;
  private timerActive: boolean = false;
  private pendingStartMs: number | null = null;
  private disposed: boolean = false;
  private committedLayout: FoldAdaptiveLayout | null = null;
  private committedWide: boolean | null = null;
  private pendingLayout: FoldAdaptiveLayout | null = null;
  private pendingWide: boolean | null = null;
  private pendingApply: ((layout: FoldAdaptiveLayout) => void) | null = null;

  constructor(
    scheduler: PostureTimerScheduler,
    debounceMs: number = TRI_FOLD_TRANSITION_DEBOUNCE_MS,
    maxWaitMs?: number
  ) {
    this.scheduler = scheduler;
    this.debounceMs = Number.isFinite(debounceMs) && debounceMs >= 0
      ? Math.floor(debounceMs)
      : TRI_FOLD_TRANSITION_DEBOUNCE_MS;
    const defaultMaxWait = this.debounceMs * 3;
    this.maxWaitMs = typeof maxWaitMs === 'number' && Number.isFinite(maxWaitMs) && maxWaitMs >= this.debounceMs
      ? Math.floor(maxWaitMs)
      : defaultMaxWait;
  }

  private nowMs(): number | null {
    return typeof this.scheduler.now === 'function' ? this.scheduler.now() : null;
  }

  private clearTimer(): void {
    if (this.timerActive) {
      this.timerActive = false;
      this.scheduler.clearTimeout(this.timer);
    }
  }

  private commitNow(
    nextLayout: FoldAdaptiveLayout,
    nextWide: boolean | null,
    onCommit: (layout: FoldAdaptiveLayout) => void
  ): void {
    this.clearTimer();
    this.pendingStartMs = null;
    this.pendingLayout = null;
    this.pendingWide = null;
    this.pendingApply = null;
    this.committedLayout = nextLayout;
    this.committedWide = nextWide;
    onCommit(nextLayout);
  }

  submit(
    nextLayout: FoldAdaptiveLayout,
    windowWidthVp: number,
    onCommit: (layout: FoldAdaptiveLayout) => void,
    effectiveWide?: boolean
  ): boolean {
    if (this.disposed) return false;
    const committed = this.committedLayout;
    const nextWide: boolean | null = typeof effectiveWide === 'boolean' ? effectiveWide : null;
    const sameWide = nextWide === null || nextWide === this.committedWide;
    // Deduplicate identical committed layout AND wide classification BEFORE immediate-shrink checks
    // so repeated cover measurements and bounce-backs emit zero spurious commits while breakpoint-only
    // changes still commit.
    if (committed !== null && sameLayoutMetrics(committed, nextLayout) && sameWide) {
      this.clearTimer();
      this.pendingStartMs = null;
      this.pendingLayout = null;
      this.pendingWide = null;
      this.pendingApply = null;
      return false;
    }
    const isImmediateShrink = committed === null ||
      !nextLayout.supportsInspector ||
      (Number.isFinite(windowWidthVp) && windowWidthVp > 0 && windowWidthVp < NARROW_STACK_MAX_WIDTH_VP) ||
      (!nextLayout.autoShowInspector && committed.autoShowInspector);
    if (isImmediateShrink || this.debounceMs === 0) {
      this.commitNow(nextLayout, nextWide, onCommit);
      return true;
    }
    if (nextLayout.posture === committed.posture) {
      this.commitNow(nextLayout, nextWide, onCommit);
      return true;
    }
    const now = this.nowMs();
    if (now !== null && this.pendingStartMs !== null && now - this.pendingStartMs >= this.maxWaitMs) {
      this.commitNow(nextLayout, nextWide, onCommit);
      return true;
    }
    if (now !== null && this.pendingStartMs === null) {
      this.pendingStartMs = now;
    }
    const delayMs = (now !== null && this.pendingStartMs !== null)
      ? Math.max(0, Math.min(this.debounceMs, this.maxWaitMs - (now - this.pendingStartMs)))
      : this.debounceMs;
    this.clearTimer();
    this.pendingLayout = nextLayout;
    this.pendingWide = nextWide;
    this.pendingApply = onCommit;
    this.timerActive = true;
    this.timer = this.scheduler.setTimeout(() => {
      this.timerActive = false;
      this.pendingStartMs = null;
      if (this.disposed) return;
      const layout = this.pendingLayout;
      const wide = this.pendingWide;
      const apply = this.pendingApply;
      this.pendingLayout = null;
      this.pendingWide = null;
      this.pendingApply = null;
      if (layout && apply) {
        this.committedLayout = layout;
        this.committedWide = wide;
        apply(layout);
      }
    }, delayMs);
    return false;
  }

  flush(): void {
    if (this.disposed) return;
    this.clearTimer();
    this.pendingStartMs = null;
    const layout = this.pendingLayout;
    const wide = this.pendingWide;
    const apply = this.pendingApply;
    this.pendingLayout = null;
    this.pendingWide = null;
    this.pendingApply = null;
    if (layout && apply) {
      this.committedLayout = layout;
      this.committedWide = wide;
      apply(layout);
    }
  }

  dispose(): void {
    this.disposed = true;
    this.clearTimer();
    this.pendingStartMs = null;
    this.pendingLayout = null;
    this.pendingWide = null;
    this.pendingApply = null;
  }
}
