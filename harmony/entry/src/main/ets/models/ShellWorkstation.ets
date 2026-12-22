import { formatCrossPaneComposerSnippet, formatCrossPaneDropChipLabel, mergeDroppedTextIntoDraft } from '../core/DragDropPayload';
import type { CrossPaneDropPayload } from '../core/DragDropPayload';
import { sessionDisplayTitle } from '../core/SessionNaming';
import type { UIContext } from '@kit.ArkUI';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { toastCenter } from './ToastCenter';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { NativeDesktopStatusBar } from '../platform/NativeDesktopStatusBar';
import { NativeFloatWindow } from '../platform/NativeFloatWindow';
import { Haptics } from '../platform/Haptics';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Motion } from '../design/Motion';
import { isTriFoldPostureKind, isWideShell, shouldShowFoldInspector } from '../core/ShellRouteState';
import { canShowPopOutControls } from '../core/MultiWindowState';
import { pickRelaySessionIndex, resolveFoldKeyboardShortcut, resolveFoldLayout, resolveFoldShortcut, widthClassFromBreakpoint } from '../core/FoldPosture';
import { CoverContinuityLedger, resolveFoldTargetKey, resolveHoverFlexLayout } from '../core/HoverFlexContinuity';
import type { HoverFlexLayout } from '../core/HoverFlexContinuity';
import type { FoldAdaptiveLayout, FoldPostureKind } from '../core/FoldPosture';
import {
  applyInspectorDragWidth, applyInspectorOpenForPosture, applyInspectorTabForPosture, canDetachCodePane,
  createDefaultWorkstationLayout, createWorkstationHydrationDirty, deserializeWorkstationLayout,
  hasAnyWorkstationDirty, mergeWorkstationLayoutHydration,
  resolvePreferredInspectorWidth, resolvePreferredMasterWidth,
  serializeWorkstationLayout, solveThreePaneBudget, toggleCodeDetached, toggleInspectorMaximize,
  WORKSTATION_LAYOUT_STORAGE_KEY
} from '../core/WorkstationLayout';
import type { ThreePaneBudget, WorkstationHydrationDirty, WorkstationLayoutState } from '../core/WorkstationLayout';
import { planPostureTransition, reconcileHydrationPlan, TriFoldPostureStabilizer } from '../core/TriFoldCockpit';
import type { PostureTransitionPlan } from '../core/TriFoldCockpit';
import { availableWorkstationPanes, cycleWorkstationPane, resolveGlobalShortcut } from '../core/KeyboardShortcuts';
import type { WorkstationPaneId } from '../core/KeyboardShortcuts';

// Window-scoped services are stable. Read the route and detail owner on demand,
// including when a delayed posture commit runs after navigation has changed.
interface ShellWorkstationHost {
  model: () => ClientModel;
  detailModel: () => ClientModel;
  ui: () => UIContext;
  environment: NativeEnvironment;
  floatWindow: NativeFloatWindow;
  desktopStatusBar: NativeDesktopStatusBar;
  phoneWidth: () => number;
  phoneHeight: () => number;
  narrowFullscreen: () => boolean;
  clearPhoneHeaderHeight: () => void;
  clearNarrowFullscreen: () => void;
  sidebarMounted: () => boolean;
  shownName: () => string;
  openPersona: () => void;
  ensureMainDestination: () => void;
  stackEmpty: () => boolean;
  screenRow: () => ResourceRow | undefined;
  relayRows: () => ResourceRow[];
  openPickedChat: (row: ResourceRow) => void;
  openRow: (row: ResourceRow) => void;
  keyName: (keyCode: number) => string;
  textInputFocused: () => boolean;
  listActive: () => boolean;
  paletteOpen: () => boolean;
  toggleShortcutHud: () => void;
  openQuickPalette: () => void;
  search: () => void;
  startFromPlace: () => void;
  openXiaoYiQuick: () => void;
  dismissTopOverlay: () => boolean;
}

@ObservedV2
export class ShellWorkstation {
  private readonly host: ShellWorkstationHost;
  @Trace breakpoint: WidthBreakpoint = WidthBreakpoint.WIDTH_SM;
  @Trace collapsed: boolean = false;
  @Trace private foldInspectorOpen: boolean = false;
  @Trace private foldInspectorUserToggled: boolean = false;
  @Trace foldWorkbenchTab: number = 0;
  @Trace foldWorkbenchTabSignal: number = 0;
  @Trace workstationLayout: WorkstationLayoutState = createDefaultWorkstationLayout();
  @Trace focusedPane: WorkstationPaneId = 'chat';
  @Trace paneFocusRingVisible: boolean = false;
  @Trace listKeyboardCommand: string = '';
  @Trace listKeyboardSeq: number = 0;
  @Trace private foldInspectorCollapsedRail: boolean = false;
  @Trace private committedFoldLayout: FoldAdaptiveLayout | null = null;
  @Trace private committedBpWide: boolean = false;
  private pendingDropTargetKey: string = '';
  private pendingDropSnippet: string = '';
  private pendingDropNotice: string = '';
  private workstationHydrated: boolean = false;
  private workstationHydrating: boolean = false;
  private workstationDirty: WorkstationHydrationDirty = createWorkstationHydrationDirty();
  private lastFoldPosture: FoldPostureKind | '' = '';
  private coverContinuity: CoverContinuityLedger = new CoverContinuityLedger();
  private lastCommittedWide: boolean = false;
  private postureStabilizer: TriFoldPostureStabilizer = new TriFoldPostureStabilizer({
    setTimeout: (fn: () => void, delayMs: number): number => setTimeout(fn, delayMs),
    clearTimeout: (handle: number): void => { clearTimeout(handle); },
    now: (): number => Date.now()
  });
  @Trace private foldWindowWidthVp: number = 0;
  @Trace private foldWindowHeightVp: number = 0;

  constructor(host: ShellWorkstationHost) {
    this.host = host;
  }

  private get model(): ClientModel { return this.host.model(); }
  private get detailModel(): ClientModel { return this.host.detailModel(); }
  private get environment(): NativeEnvironment { return this.host.environment; }
  private get floatWindow(): NativeFloatWindow { return this.host.floatWindow; }
  private get desktopStatusBar(): NativeDesktopStatusBar { return this.host.desktopStatusBar; }
  private get sidebarMounted(): boolean { return this.host.sidebarMounted(); }

  dispose(): void {
    this.postureStabilizer.dispose();
  }

  clearContinuity(): void {
    this.coverContinuity.clear();
  }

  collapseRail(): void {
    this.foldInspectorCollapsedRail = false;
    this.collapsed = true;
  }

  @Computed get foldLayout(): FoldAdaptiveLayout {
    const widthVp = this.foldWindowWidthVp > 0 ? this.foldWindowWidthVp : this.host.phoneWidth();
    const heightVp = this.foldWindowHeightVp > 0 ? this.foldWindowHeightVp : this.host.phoneHeight();
    return resolveFoldLayout({
      widthClass: widthClassFromBreakpoint(Number(this.breakpoint)),
      windowWidthVp: widthVp,
      windowHeightVp: heightVp,
      isFoldable: this.environment.isFoldable,
      foldStatus: this.environment.foldStatus,
      foldDisplayMode: this.environment.foldDisplayMode,
      nativeHoverAvailable: this.environment.nativeHoverAvailable
    });
  }

  get activeFoldLayout(): FoldAdaptiveLayout { return this.committedFoldLayout || this.foldLayout; }
  @Computed get hoverSplit(): HoverFlexLayout {
    if (!this.activeFoldLayout.hoverMode || this.environment.creaseHeightPx <= 0) return resolveHoverFlexLayout({ hoverMode: false, windowHeightVp: 0, creaseTopVp: 0, creaseHeightVp: 0, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0 });
    const heightVp = this.foldWindowHeightVp > 0 ? this.foldWindowHeightVp : this.host.phoneHeight();
    try {
      const ui = this.host.ui();
      return resolveHoverFlexLayout({ hoverMode: true, windowHeightVp: heightVp, creaseTopVp: ui.px2vp(this.environment.creaseTopPx), creaseHeightVp: ui.px2vp(this.environment.creaseHeightPx), keyboardHeightVp: ui.px2vp(this.environment.keyboardHeightPx), safeTopVp: ui.px2vp(this.environment.safeTopPx), safeBottomVp: 0 });
    } catch (_) {
      return resolveHoverFlexLayout({ hoverMode: false, windowHeightVp: 0, creaseTopVp: 0, creaseHeightVp: 0, keyboardHeightVp: 0, safeTopVp: 0, safeBottomVp: 0 });
    }
  }

  wide(): boolean {
    const bpWide = this.committedFoldLayout !== null ? this.committedBpWide : (this.breakpoint === WidthBreakpoint.WIDTH_LG || this.breakpoint === WidthBreakpoint.WIDTH_XL);
    return isWideShell(bpWide, this.activeFoldLayout.navigationMode);
  }

  private wantsFoldInspector(): boolean {
    return shouldShowFoldInspector(this.wide(), this.activeFoldLayout.supportsInspector, !!this.model.profile.id, this.foldInspectorUserToggled, this.foldInspectorOpen, this.activeFoldLayout.autoShowInspector);
  }

  @Computed get cockpitBudget(): ThreePaneBudget {
    const l = this.activeFoldLayout; const p = l.posture;
    const prefInsp = resolvePreferredInspectorWidth(this.workstationLayout, p, l.inspectorWidth);
    const prefMaster = resolvePreferredMasterWidth(this.workstationLayout, p, l.masterWidth);
    return solveThreePaneBudget({ windowWidthVp: this.effectiveWindowWidthVp(), railWidthVp: Tokens.collapsed, preferredMasterWidthVp: prefMaster, masterMinVp: l.masterMin, masterMaxVp: l.masterMax, detailMinVp: l.detailMin, preferredInspectorWidthVp: prefInsp, wantsInspector: this.wantsFoldInspector(), supportsInspector: l.supportsInspector, userCollapsed: this.collapsed && !this.foldInspectorCollapsedRail });
  }

  showFoldInspector(): boolean { return this.cockpitBudget.showInspector; }
  private applyPostureTransitionPlan(plan: PostureTransitionPlan): void {
    this.lastFoldPosture = plan.nextPosture; this.foldInspectorOpen = plan.inspectorOpen; this.model.continuationInspectorOpen = plan.inspectorOpen; this.foldInspectorUserToggled = plan.inspectorUserToggled; this.collapsed = plan.collapsed; this.foldInspectorCollapsedRail = plan.inspectorCollapsedRail;
    if (plan.inspectorTabChanged) { this.foldWorkbenchTab = plan.inspectorTab; this.model.continuationWorkbenchTab = plan.inspectorTab; this.foldWorkbenchTabSignal++; }
    if (plan.clearPhoneHeaderHeight) this.host.clearPhoneHeaderHeight();
    if (plan.clearNarrowFullscreen) this.host.clearNarrowFullscreen();
  }

  reconcileInspectorRailForProfile(): void {
    if (!this.wantsFoldInspector() && this.foldInspectorCollapsedRail) { this.foldInspectorCollapsedRail = false; this.collapsed = false; }
  }

  setFoldInspectorOpen(next: boolean): void {
    const l = this.activeFoldLayout;
    Motion.run(this.host.ui(), Motion.layout(this.environment.reduceMotion), (): void => {
      this.foldInspectorUserToggled = true; this.foldInspectorOpen = next; this.model.continuationInspectorOpen = next;
      if (l.supportsInspector) { this.workstationLayout = applyInspectorOpenForPosture(this.workstationLayout, l.posture, next); if (!this.workstationHydrated) this.workstationDirty.inspectorOpen[l.posture] = true; }
      if (next && l.collapseRailForInspector && !this.collapsed) { this.foldInspectorCollapsedRail = true; this.collapsed = true; }
      else if (!next && this.foldInspectorCollapsedRail) { this.foldInspectorCollapsedRail = false; this.collapsed = false; }
    });
    // Persist user intent after the animated state mutation (deferred until hydration completes).
    if (l.supportsInspector) this.persistWorkstationLayout();
  }

  toggleFoldInspector(): void {
    Haptics.selection();
    this.setFoldInspectorOpen(!this.wantsFoldInspector());
  }

  foldPostureLabel(): string {
    const p = this.activeFoldLayout.posture;
    if (p === 'trifold_unfolded') {
      return this.environment.isFoldable ? tr('fold_posture_trifold') : tr('fold_posture_wide_workbench');
    }
    if (p === 'trifold_angled') return tr('fold_posture_trifold_angled');
    if (p === 'book_half_open') return tr('fold_posture_book');
    if (p === 'dual_unfolded') {
      return this.environment.isFoldable ? tr('fold_posture_dual') : tr('fold_posture_wide_workbench');
    }
    if (p === 'hover_tabletop') return tr('fold_posture_hover');
    return '';
  }

  isTriFoldPosture(): boolean {
    return isTriFoldPostureKind(this.activeFoldLayout.posture);
  }

  stepFoldRelay(direction: 1 | -1): void {
    const rows = this.host.relayRows();
    const states = rows.map((row: ResourceRow): string => {
      const data = row.data();
      const raw = row.state || Wire.text(data, 'status');
      if (Wire.bool(data, 'needs_you') || raw === 'needs_you' || raw === 'blocked') return 'needs_you';
      if (Wire.bool(data, 'working') || raw === 'working' || raw === 'running') return 'working';
      if (raw === 'done' || raw === 'unread' || Wire.bool(data, 'unread')) return 'unread';
      return 'idle';
    });
    const currentKey = this.detailModel.selected?.key() || this.model.selected?.key() || '';
    const currentIndex = rows.findIndex((row: ResourceRow): boolean => row.key() === currentKey);
    const nextIndex = pickRelaySessionIndex(states, currentIndex, direction);
    if (nextIndex >= 0 && rows[nextIndex]) {
      Haptics.selection();
      this.host.openPickedChat(rows[nextIndex]);
    }
  }

  expandRail(): void {
    Haptics.tap(); const l = this.activeFoldLayout; const p = l.posture;
    const winW = this.effectiveWindowWidthVp();
    const prefM = resolvePreferredMasterWidth(this.workstationLayout, p, l.masterWidth);
    const prefI = resolvePreferredInspectorWidth(this.workstationLayout, p, l.inspectorWidth);
    const withInsp = solveThreePaneBudget({ windowWidthVp: winW, railWidthVp: Tokens.collapsed, preferredMasterWidthVp: prefM, masterMinVp: l.masterMin, masterMaxVp: l.masterMax, detailMinVp: l.detailMin, preferredInspectorWidthVp: prefI, wantsInspector: this.wantsFoldInspector(), supportsInspector: l.supportsInspector, userCollapsed: false });
    const withoutInsp = solveThreePaneBudget({ windowWidthVp: winW, railWidthVp: Tokens.collapsed, preferredMasterWidthVp: prefM, masterMinVp: l.masterMin, masterMaxVp: l.masterMax, detailMinVp: l.detailMin, preferredInspectorWidthVp: prefI, wantsInspector: false, supportsInspector: l.supportsInspector, userCollapsed: false });
    const blockedByInspector = withInsp.collapsedRail && !withoutInsp.collapsedRail;
    let closedInspector = false;
    Motion.run(this.host.ui(), Motion.layout(this.environment.reduceMotion), (): void => {
      this.collapsed = false;
      this.foldInspectorCollapsedRail = false;
      if (blockedByInspector && l.supportsInspector) {
        this.foldInspectorUserToggled = true; this.foldInspectorOpen = false;
        this.workstationLayout = applyInspectorOpenForPosture(this.workstationLayout, p, false);
        if (!this.workstationHydrated) this.workstationDirty.inspectorOpen[p] = true;
        closedInspector = true;
      }
    });
    if (closedInspector) this.persistWorkstationLayout();
  }

  effectiveWindowWidthVp(): number {
    return this.foldWindowWidthVp > 0 ? this.foldWindowWidthVp : this.host.phoneWidth();
  }

  effectiveMasterWidthVp(): number { return this.cockpitBudget.masterWidth; }
  effectiveInspectorWidth(): number {
    return this.cockpitBudget.inspectorWidth;
  }

  canDetachCodeNow(): boolean {
    return canDetachCodePane(
      this.activeFoldLayout.posture,
      widthClassFromBreakpoint(Number(this.breakpoint)),
      this.effectiveWindowWidthVp()
    );
  }

  showDetachedCodePane(): boolean {
    return this.showFoldInspector() &&
      this.canDetachCodeNow() &&
      this.workstationLayout.codeDetached &&
      this.detailModel.selected?.kind === 'session' &&
      !!this.detailModel.selected?.machine;
  }

  private persistWorkstationLayout(): void {
    if (!this.workstationHydrated) {
      if (this.sidebarMounted && !this.workstationHydrating) void this.hydrateWorkstationLayout();
      return;
    }
    this.model.saveView(WORKSTATION_LAYOUT_STORAGE_KEY, serializeWorkstationLayout(this.workstationLayout)).catch((): void => {});
  }

  handleInspectorResize(width: number, commit: boolean): void {
    const l = this.activeFoldLayout;
    this.workstationLayout = applyInspectorDragWidth(this.workstationLayout, l.posture, width, this.effectiveWindowWidthVp(), this.effectiveMasterWidthVp(), l.detailMin);
    if (!this.workstationHydrated) { this.workstationDirty.widths[l.posture] = true; this.workstationDirty.maximized[l.posture] = true; }
    if (commit) this.persistWorkstationLayout();
  }

  handleInspectorMaximizeToggle(): void {
    const l = this.activeFoldLayout;
    const result = toggleInspectorMaximize(this.workstationLayout, l.posture, this.effectiveInspectorWidth(), this.effectiveWindowWidthVp(), this.effectiveMasterWidthVp(), l.detailMin);
    Motion.run(this.host.ui(), Motion.layout(this.environment.reduceMotion), (): void => {
      this.workstationLayout = result.state;
      if (!this.workstationHydrated) { this.workstationDirty.widths[l.posture] = true; this.workstationDirty.maximized[l.posture] = true; this.workstationDirty.restores[l.posture] = true; }
    });
    this.persistWorkstationLayout();
  }

  handleCodeDetachToggle(): void {
    Motion.run(this.host.ui(), Motion.layout(this.environment.reduceMotion), (): void => {
      this.workstationLayout = toggleCodeDetached(this.workstationLayout, this.canDetachCodeNow());
      if (!this.workstationHydrated) this.workstationDirty.codeDetached = true;
    });
    this.desktopStatusBar.setCodeDetached(this.workstationLayout.codeDetached || this.floatWindow.codeSubWindowOpen);
    this.persistWorkstationLayout();
  }

  canPopOutWindowNow(): boolean {
    return !this.environment.isCompactSlab &&
      canShowPopOutControls(this.wide(), this.floatWindow.isPCOrTablet(), this.effectiveWindowWidthVp()) &&
      this.floatWindow.hasWindowStage();
  }

  canFloatPulseNow(): boolean {
    return !this.environment.isCompactSlab &&
      canShowPopOutControls(this.wide(), this.floatWindow.isPCOrTablet(), this.effectiveWindowWidthVp()) &&
      this.floatWindow.floatViewSupported;
  }

  async togglePopOutWindow(kind: 'code' | 'terminal' | 'screen', explicitRow?: ResourceRow): Promise<void> {
    const row = kind === 'screen'
      ? (explicitRow || this.host.screenRow())
      : (explicitRow || (this.detailModel.selected?.kind === 'session' && this.detailModel.selected?.machine ? this.detailModel.selected : undefined));
    if (!row) return;
    const owner = this.model.directoryOwnerFor(row) || this.detailModel;
    await this.floatWindow.toggleSubWindow({
      kind: kind,
      owner: owner,
      row: row,
      primaryScope: this.model.scope(),
      primaryHubId: this.model.profile?.id || '',
      windowWidthVp: this.effectiveWindowWidthVp()
    });
    if (kind === 'code') {
      this.desktopStatusBar.setCodeDetached(this.floatWindow.codeSubWindowOpen || this.workstationLayout.codeDetached);
    }
  }

  async toggleFloatPulseWindow(): Promise<void> {
    const opened = await this.floatWindow.toggleFloatPulse({
      hubId: this.model.profile?.id || (this.model.demo ? 'demo' : ''),
      scope: this.model.scope(),
      connected: this.model.connected || this.model.demo,
      needsYou: this.floatWindow.pulseNeedsYou,
      working: this.floatWindow.pulseWorking,
      unread: this.floatWindow.pulseUnread,
      topPendingTitle: this.floatWindow.pulseTopTitle,
      topPendingManager: this.floatWindow.pulseTopManager,
      topPendingMachine: this.floatWindow.pulseTopMachine,
      topPendingSession: this.floatWindow.pulseTopSession
    });
    if (!opened && this.floatWindow.lastErrorCode) {
      if (this.floatWindow.lastErrorCode === 'float_unsupported') {
        toastCenter.info(tr('workstation_float_unsupported'));
      } else if (this.floatWindow.lastErrorCode === 'float_permission_denied') {
        toastCenter.error(tr('workstation_float_permission_denied'));
      } else {
        toastCenter.error(tr('workstation_float_failed'));
      }
    }
  }

  updateBreakpoint(): void {
    const ui = this.host.ui();
    this.breakpoint = ui.getWindowWidthBreakpoint();
    const candidateBpWide = this.breakpoint === WidthBreakpoint.WIDTH_LG || this.breakpoint === WidthBreakpoint.WIDTH_XL;
    if (this.environment.windowWidthPx > 0) this.foldWindowWidthVp = ui.px2vp(this.environment.windowWidthPx);
    if (this.environment.windowHeightPx > 0) this.foldWindowHeightVp = ui.px2vp(this.environment.windowHeightPx);
    this.environment.syncPosture(this.foldWindowWidthVp || this.host.phoneWidth(), this.foldWindowHeightVp || this.host.phoneHeight(), Number(this.breakpoint));
    const candidate = this.foldLayout;
    hilog.info(0x0000, 'PersonaLayout', 'widthBreakpoint=%{public}s posture=%{public}s wide=%{public}s',
      String(this.breakpoint), candidate.posture, String(isWideShell(candidateBpWide, candidate.navigationMode)));
    this.postureStabilizer.submit(candidate, this.effectiveWindowWidthVp(), (nextLayout: FoldAdaptiveLayout): void => {
      const prevWide = this.lastCommittedWide; const nextWide = isWideShell(candidateBpWide, nextLayout.navigationMode);
      const captured = this.lastFoldPosture && this.lastFoldPosture !== nextLayout.posture
        ? this.coverContinuity.capture(this.model.scope(), this.detailModel.selected?.key() || this.model.selected?.key() || '', this.detailModel.draft || '', '', 0, this.foldWorkbenchTab, this.focusedPane, this.lastFoldPosture)
        : null;
      this.committedFoldLayout = nextLayout; this.committedBpWide = candidateBpWide; this.lastCommittedWide = nextWide;
      const plan = planPostureTransition({ previousPosture: this.lastFoldPosture, nextLayout, workstation: this.workstationLayout, oldWide: prevWide, nextWide, currentInspectorOpen: this.foldInspectorOpen, currentInspectorUserToggled: this.foldInspectorUserToggled, currentInspectorTab: this.foldWorkbenchTab, currentCollapsed: this.collapsed, currentInspectorCollapsedRail: this.foldInspectorCollapsedRail, hasProfile: !!this.model.profile.id, narrowFullscreen: this.host.narrowFullscreen() });
      this.applyPostureTransitionPlan(plan);
      if (prevWide !== nextWide && nextWide && this.model.section === 1 && this.host.stackEmpty() && this.model.sessions.length) {
        const restored = captured !== null ? this.coverContinuity.restore(this.model.scope(), nextLayout.posture, this.workstationLayout) : null;
        const pickKey = resolveFoldTargetKey(this.model.sessions.map((row: ResourceRow): string => row.key()), this.model.selected.key(), restored ? restored.snapshot.selectedKey : '');
        this.host.openRow(this.model.sessions.find((row: ResourceRow): boolean => row.key() === pickKey) || this.model.sessions[0]);
      }
    }, candidateBpWide);
  }

  async hydrateWorkstationLayout(): Promise<void> {
    if (this.workstationHydrated || this.workstationHydrating) return;
    this.workstationHydrating = true; let raw = '';
    try { raw = await this.model.loadView(WORKSTATION_LAYOUT_STORAGE_KEY); } catch (_) { this.workstationHydrating = false; return; }
    this.workstationHydrating = false; if (!this.sidebarMounted) return;
    const wasDirty = hasAnyWorkstationDirty(this.workstationDirty); const l = this.activeFoldLayout;
    const openDirty = !!this.workstationDirty.inspectorOpen[l.posture]; const tabDirty = !!this.workstationDirty.inspectorTabs[l.posture];
    if (raw) this.workstationLayout = mergeWorkstationLayoutHydration(deserializeWorkstationLayout(raw), this.workstationLayout, this.workstationDirty);
    this.workstationHydrated = true; if (wasDirty) this.persistWorkstationLayout();
    if (raw && l.supportsInspector && (!openDirty || !tabDirty)) {
      const nextWide = this.wide();
      const plan = planPostureTransition({ previousPosture: '', nextLayout: l, workstation: this.workstationLayout, oldWide: nextWide, nextWide, currentInspectorOpen: this.foldInspectorOpen, currentInspectorUserToggled: openDirty ? this.foldInspectorUserToggled : false, currentInspectorTab: this.foldWorkbenchTab, currentCollapsed: this.collapsed, currentInspectorCollapsedRail: this.foldInspectorCollapsedRail, hasProfile: !!this.model.profile.id, narrowFullscreen: this.host.narrowFullscreen() });
      this.lastCommittedWide = nextWide;
      this.applyPostureTransitionPlan(reconcileHydrationPlan(plan, openDirty, tabDirty, { inspectorOpen: this.foldInspectorOpen, inspectorUserToggled: this.foldInspectorUserToggled, inspectorTab: this.foldWorkbenchTab, collapsed: this.collapsed, inspectorCollapsedRail: this.foldInspectorCollapsedRail }));
    }
  }

  desktopDetachCodeTriggered(): void {
    if (!this.model.profile.id || !this.model.ready) return;
    if (this.canPopOutWindowNow() && this.detailModel.selected?.kind === 'session' && this.detailModel.selected?.machine) {
      void this.togglePopOutWindow('code');
      return;
    }
    if (this.canDetachCodeNow()) {
      this.handleCodeDetachToggle();
    }
  }

  handleDropPayloadOnAgent(row: ResourceRow, payload: CrossPaneDropPayload): void {
    const snippet = formatCrossPaneComposerSnippet(payload);
    if (!snippet) return;
    const title = formatCrossPaneDropChipLabel(payload);
    const agentLabel = sessionDisplayTitle(row.title, row.data(), this.model.useHerdrTabName) || tr('agent_untitled');
    this.pendingDropTargetKey = row.key();
    this.pendingDropSnippet = snippet;
    this.pendingDropNotice = tr('dnd_dropped_agent_toast')
      .replace('{agent}', agentLabel)
      .replace('{title}', title);
    this.host.openPickedChat(row);
    this.flushPendingDropSnippet();
  }
  handleBatchHandoffPrompt(snippet: string, count: number): void {
    if (!snippet.trim()) return;
    const notice = tr('batch_toast_handoff_ready').replace('{count}', String(count));
    const viewingChatNow = this.detailModel.isChat() && !this.detailModel.draftLoading && this.detailModel.canCompose() &&
      this.wide() && this.host.shownName() !== 'resources';
    if (viewingChatNow) {
      this.detailModel.updateDraft(mergeDroppedTextIntoDraft(this.detailModel.draft, snippet, Tokens.maxMessage));
      toastCenter.success(notice);
      return;
    }
    this.pendingDropTargetKey = '*';
    this.pendingDropSnippet = snippet;
    this.pendingDropNotice = notice;
    this.host.openPersona();
    if (this.host.shownName() === 'resources' || this.host.stackEmpty()) {
      this.host.ensureMainDestination();
    }
    this.flushPendingDropSnippet();
  }
  flushPendingDropSnippet(): void {
    if (!this.pendingDropSnippet || !this.detailModel.isChat() || this.detailModel.draftLoading || !this.detailModel.canCompose()) return;
    const targetKey = this.detailModel.selected?.key() || '';
    if (this.pendingDropTargetKey !== '*' && this.pendingDropTargetKey !== targetKey) return;
    const snippet = this.pendingDropSnippet;
    const notice = this.pendingDropNotice;
    this.clearPendingDrop();
    this.detailModel.updateDraft(mergeDroppedTextIntoDraft(this.detailModel.draft, snippet, Tokens.maxMessage));
    if (notice) toastCenter.success(notice);
  }

  clearPendingDrop(): void {
    this.pendingDropTargetKey = '';
    this.pendingDropSnippet = '';
    this.pendingDropNotice = '';
  }

  private cycleFocusedWorkstationPane(direction: 1 | -1): void {
    const panes = availableWorkstationPanes(this.wide(), this.showFoldInspector());
    const next = cycleWorkstationPane(this.focusedPane, direction, panes);
    this.focusedPane = next;
    this.paneFocusRingVisible = this.wide();
    Haptics.tick();
    if (next === 'chat') {
      try { this.host.ui().getFocusController().requestFocus('chat.input'); } catch (_) {}
    } else if (next === 'workbench') {
      try { this.host.ui().getFocusController().requestFocus('fold.workbench.tab.pulse'); } catch (_) {}
    } else if (next === 'master') {
      try { this.host.ui().getFocusController().requestFocus('shell.peer'); } catch (_) {}
    }
  }

  private dispatchActiveListShortcut(command: string): void {
    this.listKeyboardCommand = command;
    this.listKeyboardSeq++;
  }

  private isCtrlOrMetaPressed(event: KeyEvent): boolean {
    if (event.metaKey > 0) return true;
    try {
      if (event.getModifierKeyState && event.getModifierKeyState(['Ctrl'])) return true;
    } catch (_) {}
    return false;
  }

  private isShiftPressed(event: KeyEvent): boolean {
    try {
      if (event.getModifierKeyState && event.getModifierKeyState(['Shift'])) return true;
    } catch (_) {}
    return false;
  }

  private isAltPressed(event: KeyEvent): boolean {
    try {
      if (event.getModifierKeyState && event.getModifierKeyState(['Alt'])) return true;
    } catch (_) {}
    return false;
  }

  persistFoldWorkbenchTab(tab: number): void {
    const l = this.activeFoldLayout; this.foldWorkbenchTab = tab; this.model.continuationWorkbenchTab = tab;
    if (l.supportsInspector) { this.workstationLayout = applyInspectorTabForPosture(this.workstationLayout, l.posture, tab); if (!this.workstationHydrated) this.workstationDirty.inspectorTabs[l.posture] = true; this.persistWorkstationLayout(); }
  }

  switchFoldWorkbenchTab(tab: number): void {
    Haptics.selection(); if (!this.showFoldInspector()) this.setFoldInspectorOpen(true);
    this.persistFoldWorkbenchTab(tab); this.model.continuationWorkbenchTab = tab; this.foldWorkbenchTabSignal++;
  }

  handleFoldKeyEvent(event: KeyEvent): void {
    if (event.type !== KeyType.Down || !this.model.profile.id) return;
    const keyName = this.host.keyName(event.keyCode);
    const ctrlOrMeta = this.isCtrlOrMetaPressed(event);
    const shift = this.isShiftPressed(event);
    const alt = this.isAltPressed(event);
    const supportsInspector = this.wide() && this.activeFoldLayout.supportsInspector;
    const legacyAction = resolveFoldShortcut(keyName, ctrlOrMeta, supportsInspector);
    const foldAction = resolveFoldKeyboardShortcut(keyName, ctrlOrMeta, supportsInspector);
    const textInputFocused = this.host.textInputFocused();
    const globalAction = resolveGlobalShortcut({
      key: keyName,
      ctrlOrMeta: ctrlOrMeta,
      shift: shift,
      alt: alt,
      supportsInspector: supportsInspector,
      textInputFocused: textInputFocused,
      paletteOpen: this.host.paletteOpen(),
      listActive: this.host.listActive()
    });
    const action = globalAction !== 'none' ? globalAction : foldAction;
    if (action === 'none' && legacyAction === 'none') return;
    if (action === 'toggle_shortcut_hud') {
      this.host.toggleShortcutHud();
      event.stopPropagation();
    } else if (action === 'cycle_pane_next' || action === 'cycle_pane_prev') {
      if (this.wide()) {
        this.cycleFocusedWorkstationPane(action === 'cycle_pane_next' ? 1 : -1);
        event.stopPropagation();
      }
    } else if (action === 'list_next') {
      this.dispatchActiveListShortcut('next');
      event.stopPropagation();
    } else if (action === 'list_prev') {
      this.dispatchActiveListShortcut('prev');
      event.stopPropagation();
    } else if (action === 'list_done') {
      this.dispatchActiveListShortcut('done');
      event.stopPropagation();
    } else if (action === 'list_primary') {
      this.dispatchActiveListShortcut('primary');
      event.stopPropagation();
    } else if (action === 'list_select_all') {
      this.dispatchActiveListShortcut('select_all');
      event.stopPropagation();
    } else if (action === 'local_search') {
      this.dispatchActiveListShortcut('search');
      event.stopPropagation();
    } else if (action === 'open_palette') {
      this.host.openQuickPalette();
      event.stopPropagation();
    } else if (action === 'search') {
      Haptics.selection();
      this.host.search();
      event.stopPropagation();
    } else if (action === 'new_chat') {
      Haptics.tap();
      this.host.startFromPlace();
      event.stopPropagation();
    } else if (action === 'toggle_inspector') {
      this.toggleFoldInspector();
      event.stopPropagation();
    } else if (action === 'workbench_pulse') {
      this.switchFoldWorkbenchTab(0);
      event.stopPropagation();
    } else if (action === 'workbench_code') {
      this.switchFoldWorkbenchTab(1);
      event.stopPropagation();
    } else if (action === 'workbench_machines') {
      this.switchFoldWorkbenchTab(2);
      event.stopPropagation();
    } else if (action === 'open_xiaoyi') {
      Haptics.tap();
      this.host.openXiaoYiQuick();
      event.stopPropagation();
    } else if (action === 'next_unread') {
      this.stepFoldRelay(1);
      event.stopPropagation();
    } else if (action === 'prev_unread') {
      this.stepFoldRelay(-1);
      event.stopPropagation();
    } else if (action === 'dismiss') {
      if (this.host.dismissTopOverlay()) {
        event.stopPropagation();
      } else if (this.host.listActive()) {
        this.dispatchActiveListShortcut('escape');
      }
    }
  }
}
