import type { SessionModelFacts } from '../core/ModelDisplay';
import { sessionModelFacts } from '../core/ModelDisplay';
import { WorkspacePlacementTabs } from './WorkspacePlacementTabs';
import { LengthMetrics } from '@kit.ArkUI';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Motion } from '../design/Motion';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import type { PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { MachineAlert, MachineReading, formatGpuSummaryText, machineAlerts, machineConcern, machineGpus, machineKey, machineOnline, machinePercent, osFamily } from '../models/MachineDashboard';
import type { MachineGpuReading, MachineProblem } from '../models/MachineDashboard';
import { MachineAlertChips } from './MachineOpsSections';
import { MachineLimitSheet } from './MachineLimitSheet';
import { QuotaAccountLabel } from './MachineSubscriptionCards';
import { formatUsageAccountUse, SubscriptionAccount, SubscriptionWindow, usageProviderTitle } from '../models/MachineSubscriptionUsage';
import type { UsageAccountUseLine } from '../models/MachineSubscriptionUsage';
import { SessionWorkspace } from '../models/SessionWorkspace';
import { ResourceRow, Wire } from '../models/Wire';
import { sessionDisplayTitle } from '../core/SessionNaming';
import type { FoldPostureKind } from '../core/FoldPosture';
import { resolveFoldWorkspaceTarget } from '../core/WorkerWorkspaceSync';
import {
  clampInspectorWidth,
  classifyInspectorDetent,
  computeInspectorWidthBounds,
  detectCrossedInspectorDetent,
  findNearestInspectorDetent,
  INSPECTOR_SPLITTER_HIT_VP,
  snapInspectorWidthOnRelease
} from '../core/WorkstationLayout';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { NativeLiveView, nativeLiveView } from '../platform/NativeLiveView';
import { NativeFloatWindow, nativeFloatWindow } from '../platform/NativeFloatWindow';
import { Haptics } from '../platform/Haptics';
import { SessionTools } from './SessionTools';
import { SwarmBoardPanel } from './SwarmBoardPanel';
import { SwarmBoardModel } from '../models/SwarmBoardModel';
import type { SwarmBoardTarget } from '../core/SwarmBoard';
import {
  collectAllFleetSwarmEntries,
  summarizeActiveFleetSwarms,
  SwarmFoldPollController,
  swarmSelectionDigest
} from '../core/SwarmFoldInspector';
import type {
  SwarmFleetRowInput,
  SwarmPollContext,
  SwarmPollSnapshot,
  SwarmSelectionInput
} from '../core/SwarmFoldInspector';
import { NeedsYouPulseDot, WorkingArcSpinner } from './StatusMotionMarks';
import { PersonaEmptyState } from './PersonaEmptyState';
import { PersonaSkeleton } from './PersonaSkeleton';

interface FleetPulseCounts {
  needsYou: number;
  working: number;
  unread: number;
  total: number;
}

interface MachineSessionSummary {
  needsYou: number;
  working: number;
}

/**
 * HarmonyOS foldable & tri-fold right-side 3-tab Live Workbench panel (`Pulse` | `Code` | `Machines`).
 * Automatically mounts as the 3rd column on Mate XT / Mate XT 2 tri-fold & MatePad XL displays,
 * and can be toggled on Mate X7 unfolded dual-screen displays.
 */
@ComponentV2
export struct FoldInspectorPanel {
  @Require @Param model: ClientModel;
  @Param detailModel: ClientModel | undefined = undefined;
  @Param panelWidth: number = 288;
  @Param postureLabel: string = '';
  @Param postureKind: FoldPostureKind = 'dual_unfolded';
  @Param windowWidthVp: number = 0;
  @Param masterWidthVp: number = 288;
  @Param detailMinVp: number = 320;
  @Param isMaximized: boolean = false;
  @Param canDetachCode: boolean = false;
  @Param codeDetached: boolean = false;
  @Param canPopOutWindow: boolean = false;
  @Param canFloatPulse: boolean = false;
  @Param floatPulseActive: boolean = false;
  @Param codeWindowPoppedOut: boolean = false;
  @Param screenWindowPoppedOut: boolean = false;
  @Param screenWindowMachineId: string = '';
  @Param showShortcutHints: boolean = false;
  @Param paneFocused: boolean = false;
  @Param isTriFold: boolean = false;
  @Param initialTab: number = 0;
  @Param tabSignal: number = 0;
  @Param pendingInterruptKey: string = '';
  @Event onClose: () => void = () => {};
  @Event onOpenTools: () => void = () => {};
  @Event onOpenToolsTab: (tab: number) => void = (_tab: number) => {
    this.onOpenTools();
  };
  @Event onOpenSession: (row: ResourceRow) => void = () => {};
  @Event onStepRelay: (direction: 1 | -1) => void = () => {};
  @Event onInterruptSession: (row: ResourceRow) => void = () => {};
  @Event onOpenXiaoYi: () => void = () => {};
  @Event onOpenTokenUsage: () => void = () => {};
  @Event onOpenLink: (address: string) => void = () => {};
  @Event onResizeWidth: (width: number, commit: boolean) => void = () => {};
  @Event onToggleMaximize: () => void = () => {};
  @Event onToggleCodeDetach: () => void = () => {};
  @Event onPopOutCodeWindow: () => void = () => {};
  @Event onPopOutScreenWindow: (machine?: ResourceRow) => void = (_machine?: ResourceRow) => {};
  @Event onOpenStorageMap: (machine: ResourceRow) => void = (_machine: ResourceRow) => {};
  @Event onToggleFloatPulse: () => void = () => {};
  @Event onOpenShortcutsHud: () => void = () => {};
  @Event onFocusPane: () => void = () => {};
  @Event onTabChanged: (tab: number) => void = (_tab: number) => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private liveView: NativeLiveView = nativeLiveView;
  @Local private floatWindow: NativeFloatWindow = nativeFloatWindow;
  @Local private rootWidth: number = 0;
  @Local private rootTopVp: number = -1;
  @Local private workbenchTab: number = 0;
  @Local private embeddedToolsTab: number = 0;
  @Local private embeddedWorkspace: SessionWorkspace | undefined = undefined;
  @Local private machineReadings: Map<string, MachineReading> = new Map();
  @Local private usageAccounts: SubscriptionAccount[] = [];
  @Local private telemetryLoading: boolean = false;
  @Local private splitterDragging: boolean = false;
  @Local private liveDragWidth: number = 0;
  private dragStartWidth: number = 288;
  private lastDragWidth: number = 288;
  private followedWorkerKey: string = '';
  private lastNonEmptyWorkerKey: string = '';
  private pendingWorkerReconcile: boolean = false;
  private pendingWorkerReset: boolean = false;
  private explicitToolsTabChosen: boolean = false;
  private boundWorkspaceKey: string = '';
  @Local private pressedActionId: string = '';
  @Local private limitSheetOpen: boolean = false;
  @Local private limitSheetMachineKey: string = '';
  @Local private limitSheetMachineName: string = '';
  @Local private limitSheetKind: 'processes' | 'open_files' = 'processes';
  @Local private limitSheetFallback: MachineProblem | undefined = undefined;
  private telemetryRevision: number = 0;
  @Local private swarmModel: SwarmBoardModel = new SwarmBoardModel();
  @Local private swarmOwnerEpoch: number = 1;
  private swarmController: SwarmFoldPollController | undefined = undefined;

  @Monitor('model', 'detailModel')
  swarmOwnerChanged(): void {
    this.swarmOwnerEpoch += 1;
  }

  private swarmSelectionFromOwner(owner: ClientModel): SwarmSelectionInput | null {
    const row = owner.selected;
    if (!row || !((row.id || '').trim() || (row.session || '').trim())) return null;
    return { kind: row.kind, id: row.id, session: row.session, machine: row.machine, data: row.data() };
  }

  private ensureSwarmController(): SwarmFoldPollController {
    if (!this.swarmController) {
      this.swarmController = new SwarmFoldPollController({
        readContext: (): SwarmPollContext => {
          const owner = this.activeOwner();
          return {
            ownerEpoch: this.swarmOwnerEpoch,
            ownerScope: owner.scope(),
            ownerGen: owner.connectionGeneration(),
            connected: owner.connected,
            demo: owner.demo,
            selection: this.swarmSelectionFromOwner(owner)
          };
        },
        isCurrentOwner: (ctx: SwarmPollContext): boolean => {
          const owner = this.activeOwner();
          return this.swarmOwnerEpoch === ctx.ownerEpoch && owner.owns(ctx.ownerGen, ctx.ownerScope);
        },
        refresh: async (ctx: SwarmPollContext, target: SwarmBoardTarget, preferIncremental: boolean): Promise<void> => {
          const owner = this.activeOwner();
          if (this.swarmOwnerEpoch !== ctx.ownerEpoch || !owner.owns(ctx.ownerGen, ctx.ownerScope)) return;
          await this.swarmModel.refreshBoard(owner, target, preferIncremental, 200, ctx.demo);
        },
        readState: (): SwarmPollSnapshot => ({
          unavailable: this.swarmModel.unavailable,
          forbidden: this.swarmModel.forbidden,
          present: !!(this.swarmModel.board && this.swarmModel.board.present),
          active: !!(this.swarmModel.board && this.swarmModel.board.active),
          errorCode: this.swarmModel.errorCode,
          recoveryFailed: this.swarmModel.recoveryFailed,
          consecutiveErrors: this.swarmModel.consecutiveErrors,
          hasMore: this.swarmModel.hasPendingCatchup
        }),
        detach: (): void => {
          this.swarmModel.detach();
        },
        reset: (): void => {
          this.swarmModel.reset();
        }
      }, {
        setTimeout: (fn: () => void, delayMs: number): number => setTimeout(fn, delayMs),
        clearTimeout: (handle: number): void => {
          clearTimeout(handle);
        },
        now: (): number => Date.now()
      });
    }
    return this.swarmController;
  }

  aboutToAppear(): void {
    this.workbenchTab = Math.max(0, Math.min(2, this.initialTab));
    this.followedWorkerKey = this.followedSelectionKey;
    if (this.followedWorkerKey) this.lastNonEmptyWorkerKey = this.followedWorkerKey;
    this.ensureSwarmController().mount(this.workbenchTab === 0);
    if (this.workbenchTab === 2) {
      this.refreshMachinesTelemetry();
    }
    this.publishFleetSwarmPulse();
  }

  aboutToDisappear(): void {
    if (this.swarmController) {
      this.swarmController.dispose();
    } else {
      this.swarmModel.reset();
    }
    const owner = this.activeOwner();
    const activeEnv = this.floatWindow.syncHub.currentEnvelope;
    if (
      owner.profile.id &&
      activeEnv !== null &&
      activeEnv.ownerScope === owner.scope() &&
      activeEnv.hubId === owner.profile.id
    ) {
      this.floatWindow.publishSwarmPulse(owner.scope(), owner.profile.id, 0, 0, 0);
    }
  }

  @Computed get swarmSelectionKey(): string {
    const owner = this.activeOwner();
    return swarmSelectionDigest(
      owner.scope(),
      owner.connectionGeneration(),
      owner.connected,
      this.swarmSelectionFromOwner(owner),
      owner.demo,
      this.swarmOwnerEpoch
    );
  }

  @Monitor('swarmSelectionKey')
  swarmSelectionChanged(): void {
    if (this.swarmController) {
      this.swarmController.onSelectionChanged();
    }
  }

  @Computed private get activeFleetSwarmText(): string {
    const rows = this.activeFleetSessions();
    const entries = collectAllFleetSwarmEntries(rows.map((row: ResourceRow): SwarmFleetRowInput => ({
      key: row.key(),
      machine: row.machine,
      session: row.session,
      id: row.id,
      title: this.displaySessionTitle(row),
      data: row.data()
    })));
    const summary = summarizeActiveFleetSwarms(entries);
    if (summary.activeCount === 0) return '';
    return tr('swarm_fleet_active_tally')
      .replace(/\{count\}/g, String(summary.activeCount))
      .replace(/\{working\}/g, String(summary.workingCount))
      .replace(/\{total\}/g, String(summary.workerCount));
  }

  @Monitor('activeFleetSwarmText', 'floatWindow.syncRevision')
  publishFleetSwarmPulse(): void {
    const owner = this.activeOwner();
    if (!owner.profile.id || this.floatWindow.syncHub.currentEnvelope === null) return;
    const rows = this.activeFleetSessions();
    const entries = collectAllFleetSwarmEntries(rows.map((row: ResourceRow): SwarmFleetRowInput => ({
      key: row.key(), machine: row.machine, session: row.session, id: row.id, title: this.displaySessionTitle(row), data: row.data()
    })));
    const summary = summarizeActiveFleetSwarms(entries);
    this.floatWindow.publishSwarmPulse(owner.scope(), owner.profile.id, summary.activeCount, summary.workingCount, summary.workerCount);
  }

  @Monitor('tabSignal', 'initialTab')
  externalTabChanged(): void {
    const clamped = Math.max(0, Math.min(2, this.initialTab));
    if (this.workbenchTab !== clamped) {
      this.workbenchTab = clamped;
    }
  }

  @Monitor('workbenchTab')
  workbenchTabChanged(): void {
    this.onTabChanged(this.workbenchTab);
    if (this.swarmController) {
      this.swarmController.setVisible(this.workbenchTab === 0);
    }
    if (this.workbenchTab === 1 && this.pendingWorkerReconcile) {
      this.applyWorkerWorkspaceSync();
    } else if (this.workbenchTab === 2) {
      this.refreshMachinesTelemetry();
    }
  }

  @Monitor('isTriFold')
  sidebarLayoutChanged(): void {
    if (this.workbenchTab === 1 && this.followedWorkerKey && !this.explicitToolsTabChosen) {
      this.applyWorkerWorkspaceSync();
    }
  }

  @Computed get followedSelectionKey(): string {
    const owner = this.activeOwner();
    const row = owner.selected;
    if (!row || !row.id) return '';
    const workerId = Wire.text(row.data(), 'active_worker_session_id');
    return JSON.stringify([owner.scope(), row.key(), workerId]);
  }

  @Monitor('followedSelectionKey')
  followedSelectionChanged(): void {
    const nextKey = this.followedSelectionKey;
    if (nextKey === this.followedWorkerKey) return;
    const switchedWorker = !!this.lastNonEmptyWorkerKey && !!nextKey && this.lastNonEmptyWorkerKey !== nextKey;
    this.followedWorkerKey = nextKey;
    if (nextKey) this.lastNonEmptyWorkerKey = nextKey;
    this.explicitToolsTabChosen = false;
    this.boundWorkspaceKey = '';
    if (!nextKey) {
      this.pendingWorkerReconcile = false;
      return;
    }
    if (this.workbenchTab === 1 && this.embeddedWorkspace) {
      this.applyWorkerWorkspaceSync(switchedWorker);
    } else {
      this.pendingWorkerReconcile = true;
      this.pendingWorkerReset = this.pendingWorkerReset || switchedWorker;
    }
  }

  private applyWorkerWorkspaceSync(resetOnSwitch: boolean = false): void {
    const owner = this.activeOwner();
    const row = owner.selected;
    const ws = this.embeddedWorkspace;
    if (!ws || !row || !row.id) return;
    const shouldReset = resetOnSwitch || this.pendingWorkerReset;
    const targetKey = this.followedSelectionKey;
    if (this.boundWorkspaceKey !== targetKey) {
      ws.bind(owner);
      this.boundWorkspaceKey = targetKey;
    }
    const hasActiveWorker = row.kind === 'session' || !!Wire.text(row.data(), 'active_worker_session_id');
    const currentTab = this.embeddedToolsTab === 2 ? 'terminal' : 'files';
    const resolved = resolveFoldWorkspaceTarget({
      isPersonaChat: row.kind === 'conversation',
      sidebarShowsTasks: this.isTriFold,
      hasActiveWorker,
      explicitTab: this.explicitToolsTabChosen ? currentTab : undefined,
      rememberedTab: shouldReset ? undefined : currentTab
    });
    this.pendingWorkerReconcile = false;
    this.pendingWorkerReset = false;
    if (this.explicitToolsTabChosen) {
      ws.selectTab(this.embeddedToolsTab);
    } else if (resolved.workbenchTab === 0 && row.kind === 'conversation') {
      this.workbenchTab = 0;
      if (shouldReset) {
        this.embeddedToolsTab = 0;
        ws.selectTab(0);
      }
    } else if (resolved.toolsTab !== undefined) {
      this.embeddedToolsTab = resolved.toolsTab;
      ws.selectTab(resolved.toolsTab);
    } else if (shouldReset) {
      this.embeddedToolsTab = 0;
      ws.selectTab(0);
    }
  }

  @Monitor('model', 'model.connected', 'model.profile')
  connectionStateChanged(): void {
    this.telemetryRevision++;
    this.telemetryLoading = false;
    this.usageAccounts = [];
    if (!this.model.profile.id) {
      this.machineReadings = new Map();
      return;
    }
    if (this.workbenchTab === 2 && this.model.connected) {
      this.refreshMachinesTelemetry();
    }
  }

  private activeOwner(): ClientModel {
    return this.detailModel || this.model;
  }

  private selectedSession(): ResourceRow | undefined {
    const owner = this.activeOwner();
    return owner.selected && owner.selected.id ? owner.selected : undefined;
  }

  private sessionData(): Record<string, Object> {
    const row = this.selectedSession();
    return row ? row.data() : {};
  }

  private normalizedRowState(row: ResourceRow): string {
    const data = row.data();
    const raw = row.state || Wire.text(data, 'status');
    if (Wire.bool(data, 'needs_you') || raw === 'needs_you' || raw === 'blocked') return 'needs_you';
    if (Wire.bool(data, 'working') || raw === 'working' || raw === 'running') return 'working';
    if (raw === 'done' || raw === 'unread' || Wire.bool(data, 'unread')) return 'unread';
    return 'idle';
  }

  private canInterruptRow(row: ResourceRow): boolean {
    if (this.normalizedRowState(row) !== 'working') return false;
    const owner = this.model.directoryOwnerFor(row) || this.activeOwner();
    return owner.canInterruptSession(row);
  }

  private sessionState(): string {
    const row = this.selectedSession();
    return row ? this.normalizedRowState(row) : 'idle';
  }

  private stateLabelKey(state: string): string {
    if (state === 'needs_you') return 'needs_you';
    if (state === 'working') return 'working';
    if (state === 'unread') return 'agent_group_unread';
    return 'idle';
  }

  private stateTint(state: string): ResourceColor {
    if (state === 'needs_you') return Colors.needs;
    if (state === 'working') return Colors.working;
    if (state === 'unread') return Colors.unread;
    return Colors.secondary;
  }

  private stateTone(state: string): PersonaStatusTone {
    if (state === 'needs_you') return 'needs';
    if (state === 'working') return 'working';
    if (state === 'unread') return 'unread';
    return 'neutral';
  }

  private activeFleetSessions(): ResourceRow[] {
    const rows = this.model.directoryReady && this.model.directorySessions.length
      ? this.model.directorySessions
      : this.model.sessions;
    return rows.filter((row: ResourceRow) => {
      if (row.kind !== 'session') return false;
      const data = row.data();
      return !Wire.bool(data, 'archived') && !Wire.bool(data, 'assistant') && !Wire.bool(data, 'hidden_by_directory');
    });
  }

  private fleetCounts(): FleetPulseCounts {
    const rows = this.activeFleetSessions();
    if (!rows.length) {
      return {
        needsYou: this.liveView.currentState.needsYou,
        working: this.liveView.currentState.working,
        unread: this.liveView.currentState.unread,
        total: this.liveView.currentState.needsYou + this.liveView.currentState.working + this.liveView.currentState.unread
      };
    }
    let needsYou = 0;
    let working = 0;
    let unread = 0;
    for (const row of rows) {
      const state = this.normalizedRowState(row);
      if (state === 'needs_you') needsYou++;
      else if (state === 'working') working++;
      else if (state === 'unread') unread++;
    }
    return { needsYou: needsYou, working: working, unread: unread, total: rows.length };
  }

  private prioritizedSessions(): ResourceRow[] {
    const rank = (row: ResourceRow): number => {
      const state = this.normalizedRowState(row);
      if (state === 'needs_you') return 0;
      if (state === 'unread') return 1;
      if (state === 'working') return 2;
      return 3;
    };
    return this.activeFleetSessions()
      .slice()
      .sort((a: ResourceRow, b: ResourceRow) => rank(a) - rank(b))
      .slice(0, 6);
  }

  private urgentSession(): ResourceRow | undefined {
    return this.activeFleetSessions().find((row: ResourceRow) => this.normalizedRowState(row) === 'needs_you');
  }

  private displaySessionTitle(row: ResourceRow, fallback: string = tr('agent_untitled')): string {
    const preferTab = this.model.directoryOwnerFor(row)?.useHerdrTabName ?? this.activeOwner().useHerdrTabName;
    return sessionDisplayTitle(row.title, row.data(), preferTab) || fallback;
  }

  private machineRows(): ResourceRow[] {
    return this.model.directoryReady && this.model.directoryMachines.length
      ? this.model.directoryMachines
      : this.model.machines;
  }

  private machineSummary(machine: ResourceRow): MachineSessionSummary {
    let needsYou = 0;
    let working = 0;
    for (const session of this.activeFleetSessions()) {
      if (session.machine !== machine.id) continue;
      if (machine.group && session.group && session.group !== machine.group) continue;
      if (machine.manager && session.manager && session.manager !== machine.manager) continue;
      const state = this.normalizedRowState(session);
      if (state === 'needs_you') needsYou++;
      else if (state === 'working') working++;
    }
    return { needsYou: needsYou, working: working };
  }

  private async refreshMachinesTelemetry(): Promise<void> {
    const root = this.model;
    if (!root.profile.id) return;
    const rev = ++this.telemetryRevision;
    const owners = root.directoryOwners().filter((owner: ClientModel) => owner.connected);
    if (!owners.length) return;
    this.telemetryLoading = true;
    const nextReadings = new Map<string, MachineReading>(this.machineReadings);
    const nextAccounts: SubscriptionAccount[] = [];
    const now = Date.now();
    try {
      await Promise.all(owners.map(async (owner: ClientModel): Promise<void> => {
        const epoch = owner.connectionGeneration();
        const scope = owner.scope();
        try {
          const metricsResp = await owner.repo().call('/api/v1/metrics');
          if (rev === this.telemetryRevision && owner.owns(epoch, scope) && Array.isArray(metricsResp['machines'])) {
            for (const info of Wire.rows(metricsResp, 'machines')) {
              const id = Wire.text(info, 'machine_id');
              if (id) {
                nextReadings.set(machineKey(owner.profile.id, owner.profile.manager, id), new MachineReading(info));
              }
            }
          }
        } catch (_) { /* Metrics endpoint is optional per Hub. */ }

        try {
          const usageResp = await owner.repo().call('/api/v1/usage/windows');
          if (rev === this.telemetryRevision && owner.owns(epoch, scope) && Array.isArray(usageResp['accounts'])) {
            for (const row of Wire.rows(usageResp, 'accounts')) {
              const account = new SubscriptionAccount(row, owner.profile.id);
              if (account.visible(now)) nextAccounts.push(account);
            }
          }
        } catch (_) { /* Usage windows endpoint is optional per Hub. */ }
      }));
      if (rev !== this.telemetryRevision) return;
      this.machineReadings = nextReadings;
      if (nextAccounts.length > 0 || owners.length > 0) {
        this.usageAccounts = nextAccounts;
      }
    } finally {
      if (rev === this.telemetryRevision) {
        this.telemetryLoading = false;
      }
    }
  }

  private formatLoadSummary(machine: ResourceRow): string {
    const key = machineKey(machine.group, machine.manager, machine.id);
    const reading = this.machineReadings.get(key);
    if (!reading) return '';
    const sys = Object.keys(reading.system).length ? reading.system : Wire.object(machine.data(), 'system');
    const cores = Wire.number(sys, 'cores');
    const loadVal = Wire.number(reading.latest, 'load', -1);
    if (loadVal < 0) return '';
    const loadText = loadVal.toFixed(loadVal >= 10 ? 1 : 2);
    if (cores > 0) {
      const per = loadVal / cores;
      const perText = per.toFixed(per >= 10 ? 1 : 2);
      return tr('machine_load') + ' ' + loadText + ' · ' + tr('machine_load_per_core').replace('{per}', perText);
    }
    return tr('machine_load') + ' ' + loadText;
  }

  private effectivePanelWidth(): number {
    return this.rootWidth > 0 ? this.rootWidth : this.panelWidth;
  }

  @Computed get isCompactPane(): boolean {
    return this.env.isCompactSlab || Tokens.isCompactWidth(this.effectivePanelWidth());
  }

  private useCompactChipGrid(): boolean {
    return this.effectivePanelWidth() < 316 || this.env.fontScale >= 1.3;
  }

  private headerTopInset(): number {
    if (!this.env.isFullScreen || this.env.safeTopPx <= 0 || this.rootTopVp < 0) {
      return Tokens.spaceM;
    }
    try {
      const safeTopVp = this.getUIContext().px2vp(this.env.safeTopPx);
      if (Number.isFinite(safeTopVp) && safeTopVp > this.rootTopVp + 1) {
        return Math.max(Tokens.spaceM, Math.ceil(safeTopVp - this.rootTopVp) + Tokens.spaceXs);
      }
    } catch (_) {}
    return Tokens.spaceM;
  }

  private machineCpuPercent(machine: ResourceRow): number {
    const key = machineKey(machine.group, machine.manager, machine.id);
    const reading = this.machineReadings.get(key);
    if (!reading) return -1;
    const cpu = Wire.number(reading.latest, 'cpu', -1);
    return cpu >= 0 && Number.isFinite(cpu) ? Math.max(0, Math.min(100, cpu)) : -1;
  }

  private machineLoadPerCore(machine: ResourceRow): number {
    const key = machineKey(machine.group, machine.manager, machine.id);
    const reading = this.machineReadings.get(key);
    if (!reading) return -1;
    const sys = Object.keys(reading.system).length ? reading.system : Wire.object(machine.data(), 'system');
    const cores = Wire.number(sys, 'cores');
    const loadVal = Wire.number(reading.latest, 'load', -1);
    if (cores <= 0 || loadVal < 0 || !Number.isFinite(loadVal)) return -1;
    return loadVal / cores;
  }

  private telemetryGaugeTint(percent: number, warnAt: number, dangerAt: number): ResourceColor {
    if (percent >= dangerAt) return Colors.danger;
    if (percent >= warnAt) return Colors.working;
    return Colors.positive;
  }

  private machineGpuList(machine: ResourceRow): MachineGpuReading[] {
    if (!machineOnline(machine)) return [];
    const key = machineKey(machine.group, machine.manager, machine.id);
    return machineGpus(this.machineReadings.get(key));
  }

  private machineAlertsFor(machine: ResourceRow): MachineAlert[] {
    if (!machineOnline(machine)) return [];
    const key = machineKey(machine.group, machine.manager, machine.id);
    const reading = this.machineReadings.get(key);
    const sys = reading && Object.keys(reading.system).length ? reading.system : Wire.object(machine.data(), 'system');
    return machineAlerts(reading, sys);
  }

  private orderedMachineRows(): ResourceRow[] {
    return this.machineRows().slice().sort((a: ResourceRow, b: ResourceRow): number => {
      const aAlerts = this.machineAlertsFor(a);
      const bAlerts = this.machineAlertsFor(b);
      const aKey = machineKey(a.group, a.manager, a.id);
      const bKey = machineKey(b.group, b.manager, b.id);
      const aPriority = machineConcern(a.data(), machineOnline(a), aAlerts, this.machineSummary(a).needsYou, this.machineReadings.get(aKey)?.latest);
      const bPriority = machineConcern(b.data(), machineOnline(b), bAlerts, this.machineSummary(b).needsYou, this.machineReadings.get(bKey)?.latest);
      return aPriority - bPriority;
    });
  }

  private openLimitSheetFor(machine: ResourceRow, alert: MachineAlert): void {
    if (!alert.problem || (alert.kind !== 'processes' && alert.kind !== 'open_files')) return;
    this.limitSheetMachineKey = machineKey(machine.group, machine.manager, machine.id);
    this.limitSheetMachineName = machine.title || machine.id || tr('machine');
    this.limitSheetKind = alert.kind === 'open_files' ? 'open_files' : 'processes';
    this.limitSheetFallback = alert.problem;
    this.limitSheetOpen = true;
  }

  private liveLimitSample(): Record<string, Object> | undefined {
    return this.machineReadings.get(this.limitSheetMachineKey)?.latest;
  }

  @Builder limitSheetBuilder() {
    if (this.limitSheetFallback) {
      MachineLimitSheet({
        machineName: this.limitSheetMachineName,
        kind: this.limitSheetKind,
        fallbackProblem: this.limitSheetFallback,
        liveSample: this.liveLimitSample(),
        onClose: () => { this.limitSheetOpen = false; }
      })
    }
  }

  private machineCardKey(machine: ResourceRow): string {
    const key = machineKey(machine.group, machine.manager, machine.id);
    const reading = this.machineReadings.get(key);
    const alerts = this.machineAlertsFor(machine);
    const alertSig = alerts.map((a: MachineAlert): string =>
      a.kind + ':' + String(a.severity) + ':' +
      (a.problem ? String(a.problem.used) + '/' + String(a.problem.limit) + ':' + a.problem.culprit : '')
    ).join('|');
    const summary = this.machineSummary(machine);
    const cpu = reading ? String(Wire.number(reading.latest, 'cpu', -1)) : '-';
    const load = reading ? String(Wire.number(reading.latest, 'load', -1)) : '-';
    const gpus = this.machineGpuList(machine).map((g: MachineGpuReading): string =>
      String(g.index) + ':' + String(g.utilizationPercent) + ':' + String(g.memoryUsedBytes) + ':' + String(g.tempC)
    ).join(',');
    return machine.key() + ':' + machine.raw + ':' + String(summary.needsYou) + ':' + String(summary.working) +
      ':' + cpu + ':' + load + ':' + alertSig + ':' + gpus;
  }

  private machineHardwareCaption(machine: ResourceRow): string {
    const key = machineKey(machine.group, machine.manager, machine.id);
    const reading = this.machineReadings.get(key);
    const rawSystem = Wire.object(machine.data(), 'system');
    const sys = reading && Object.keys(reading.system).length ? reading.system : rawSystem;
    const osLabel = Wire.text(sys, 'name') || Wire.text(machine.data(), 'os') || osFamily(sys, Wire.text(machine.data(), 'os'));
    const cores = Wire.number(sys, 'cores');
    const cpuVal = reading ? Wire.number(reading.latest, 'cpu', -1) : -1;
    return [osLabel, cores > 0 ? String(cores) + 'c' : '', cpuVal >= 0 ? 'CPU ' + machinePercent(cpuVal) : ''].filter((v: string) => !!v).join(' · ');
  }

  @Builder statusMark(state: string) {
    if (state === 'working') {
      WorkingArcSpinner({ diameter: 14, tint: Colors.working, surface: Color.Transparent, showCoreDot: true })
    } else if (state === 'needs_you') {
      NeedsYouPulseDot({ dotSize: 8, tint: Colors.needs, surface: Colors.surface, bordered: false })
    } else if (state === 'unread') {
      Circle().width(8).height(8).fill(Colors.unread)
    } else {
      Circle().width(8).height(8).fill(Colors.tertiary)
    }
  }

  @Computed get modelFacts(): SessionModelFacts {
    return sessionModelFacts(this.sessionData(), {}, tr);
  }

  @Builder modelInfo(label: string, value: string) {
    Column({ space: Tokens.spaceXs }) {
      Text(label).fontSize(Tokens.typeSize('label', this.isCompactPane))
        .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
      Text(value).fontSize(Tokens.typeSize('label', this.isCompactPane)).fontFamily('monospace')
        .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
        .wordBreak(WordBreak.BREAK_ALL).fontColor(Colors.ink)
    }.alignItems(HorizontalAlign.Start).width('100%')
  }

  @Builder metaRow(label: string, value: string, mono: boolean = false, startEllipsis: boolean = false) {
    if (value) {
      Row({ space: Tokens.spaceS }) {
        Text(label)
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(value)
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontFamily(mono ? 'monospace' : 'sans-serif')
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .textAlign(TextAlign.End)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .ellipsisMode(startEllipsis ? EllipsisMode.START : EllipsisMode.CENTER)
          .layoutWeight(1)
      }.width('100%').padding({ top: 3, bottom: 3 })
    }
  }

  @Builder toolChip(labelKey: string, tab: number, identity: string, symbol?: Resource) {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        if (symbol) {
          SymbolGlyph(symbol)
            .fontSize('15vp')
            .fontColor([Colors.link])
        } else {
          Text('›_')
            .fontSize('12vp')
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontFamily('monospace')
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.link)
            .constraintSize({ minHeight: 15 })
            .textAlign(TextAlign.Center)
        }
        Text(tr(labelKey))
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.link)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .width('100%')
      .justifyContent(FlexAlign.Center)
      .alignItems(HorizontalAlign.Center)
      .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: this.useCompactChipGrid() ? Tokens.controlTouch : 52 })
    .padding(0)
    .backgroundColor(Colors.needsWash)
    .borderRadius(Tokens.radiusControl)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusControl })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .scale(ButtonStyles.springScale(this.pressedActionId === identity))
    .animation(Motion.release(this.env.reduceMotion))
    .onTouch((event: TouchEvent) => {
      ButtonStyles.handlePressTouch(event, (pressed: boolean) => {
        this.pressedActionId = pressed ? identity : '';
      });
    })
    .accessibilityText(tr(labelKey))
    .bindTips(tr(labelKey))
    .onClick(() => {
      Haptics.tap();
      if (this.isTriFold) {
        this.explicitToolsTabChosen = true;
        this.embeddedToolsTab = tab;
        this.workbenchTab = 1;
        this.embeddedWorkspace?.selectTab(tab);
      } else {
        this.onOpenToolsTab(tab);
      }
    })
    .id(identity)
  }

  @Builder pulseCounterTile(count: number, labelKey: string, tint: ResourceColor, identity: string) {
    Column({ space: 3 }) {
      Row({ space: 5 }) {
        Circle().width(Tokens.spaceSm).height(Tokens.spaceSm).fill(tint)
        Text(String(count))
          .fontSize(Tokens.typeSize('metricCompact', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('metricCompact'))
          .maxFontScale(Tokens.typeMaxScale('metricCompact'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Bold)
          .fontColor(count > 0 ? Colors.ink : Colors.secondary)
          .maxLines(1)
      }
      Text(tr(labelKey))
        .fontSize(Tokens.typeSize('label', this.isCompactPane))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .layoutWeight(1)
    .alignItems(HorizontalAlign.Center)
    .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .backgroundColor(count > 0 && tint === Colors.needs ? Colors.needsWash : Colors.control)
    .borderRadius(Tokens.radiusControl)
    .accessibilityGroup(true)
    .accessibilityText(tr(labelKey) + ' ' + String(count))
    .id(identity)
  }

  @Builder workbenchSegment(labelKey: string, index: number, identity: string) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceXs }) {
        Text(tr(labelKey))
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(this.workbenchTab === index ? FontWeight.Bold : FontWeight.Medium)
          .fontColor(this.workbenchTab === index ? Colors.ink : Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        if (this.showShortcutHints && !this.isCompactPane) {
          Text('⌘' + String(index + 1))
            .fontSize(Tokens.cappedFontVp('badge', this.env.fontScale, this.isCompactPane))
            .fontFamily('monospace')
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(this.workbenchTab === index ? Colors.link : Colors.tertiary)
            .padding({ left: 4, right: 4, top: 1, bottom: 1 })
            .backgroundColor(this.workbenchTab === index ? Colors.selection : Colors.control)
            .borderRadius(Tokens.radiusBadge)
            .maxLines(1)
            .id(identity + '.shortcut')
        }
      }
      .justifyContent(FlexAlign.Center)
      .alignItems(VerticalAlign.Center)
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: 32 })
    .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 6, bottom: 6 })
    .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
    .backgroundColor(this.workbenchTab === index ? Colors.surface : Color.Transparent)
    .geometryTransition(this.workbenchTab === index ? Motion.geometryId('fold.workbench.tabs', 'active', this.env.reduceMotion) : '')
    .borderRadius(Tokens.radiusControl - 1)
    .shadow(this.workbenchTab === index ? PhoneStyle.cardElevation(this.env.dark) : { radius: 0, color: Color.Transparent })
    .accessibilitySelected(this.workbenchTab === index)
    .onClick(() => {
      if (this.workbenchTab !== index) {
        Haptics.selection();
        Motion.run(this.getUIContext(), Motion.state(this.env.reduceMotion), () => {
          this.workbenchTab = index;
        });
      }
    })
    .id(identity)
  }

  @Builder urgentNeedsYouCard(row: ResourceRow) {
    Row({ space: Tokens.spaceM }) {
      NeedsYouPulseDot({ dotSize: 9, tint: Colors.needs, surface: Colors.surface, bordered: false })
      Column({ space: Tokens.spaceXxs }) {
        Text(this.displaySessionTitle(row))
          .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text([this.model.machineName(row.machine) || row.machine, tr('needs_you')].filter((v: string) => !!v).join(' · '))
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.needs)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)

      Button(tr('fold_urgent_review'), { type: ButtonType.Capsule })
        .constraintSize({ minHeight: 28 })
        .padding({ left: 10, right: 10, top: 5, bottom: 5 })
        .responseRegion({ x: -4, y: -8, width: '100%', height: Tokens.controlBar })
        .fontSize(Tokens.typeSize('label', this.isCompactPane))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
        .fontWeight(FontWeight.Medium)
        .backgroundColor(Colors.action)
        .fontColor(Colors.onAction)
        .scale(ButtonStyles.springScale(this.pressedActionId === 'fold.inspector.urgent.review'))
        .animation(Motion.release(this.env.reduceMotion))
        .onTouch((event: TouchEvent) => {
          ButtonStyles.handlePressTouch(event, (pressed: boolean) => {
            this.pressedActionId = pressed ? 'fold.inspector.urgent.review' : '';
          });
        })
        .onClick(() => {
          Haptics.selection();
          this.onOpenSession(row);
        })
        .id('fold.inspector.urgent.review')
    }
    .width('100%')
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceM, bottom: Tokens.spaceM })
    .backgroundColor(Colors.needsWash)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .id('fold.inspector.urgent')
  }

  @Builder relayBar() {
    Row({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceSm }) {
        Circle()
          .width(7)
          .height(7)
          .fill(this.fleetCounts().needsYou > 0 ? Colors.needs : this.fleetCounts().unread > 0 ? Colors.unread : this.fleetCounts().working > 0 ? Colors.working : Colors.positive)
        Text(
          (this.fleetCounts().needsYou + this.fleetCounts().unread) > 0
            ? tr('fold_relay_queue').replace('{count}', String(this.fleetCounts().needsYou + this.fleetCounts().unread))
            : tr('fold_relay_clear')
        )
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(600)
          .fontColor((this.fleetCounts().needsYou + this.fleetCounts().unread) > 0 ? Colors.ink : Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }.layoutWeight(1).alignItems(VerticalAlign.Center)

      Button({ type: ButtonType.Capsule }) {
        SymbolGlyph(Symbols.collapse).fontSize('12vp').fontColor([Colors.ink])
      }
      .width(32)
      .height(28)
      .padding(0)
      .responseRegion(ButtonStyles.touchRegion(32))
      .backgroundColor(Colors.control)
      .enabled((this.fleetCounts().needsYou + this.fleetCounts().unread + this.fleetCounts().working) > 0)
      .scale(ButtonStyles.springScale(this.pressedActionId === 'fold.relay.prev'))
      .animation(Motion.release(this.env.reduceMotion))
      .onTouch((event: TouchEvent) => {
        ButtonStyles.handlePressTouch(event, (pressed: boolean) => {
          this.pressedActionId = pressed ? 'fold.relay.prev' : '';
        });
      })
      .accessibilityText(tr('fold_relay_prev'))
      .bindTips(tr('fold_relay_prev'))
      .onClick(() => {
        Haptics.selection();
        this.onStepRelay(-1);
      })
      .id('fold.relay.prev')

      Button({ type: ButtonType.Capsule }) {
        Row({ space: Tokens.spaceXs }) {
          Text(tr('fold_relay_next'))
            .fontSize(Tokens.typeSize('label', this.isCompactPane))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor((this.fleetCounts().needsYou + this.fleetCounts().unread + this.fleetCounts().working) > 0 ? Colors.link : Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          SymbolGlyph(Symbols.expand)
            .fontSize('11vp')
            .fontColor([(this.fleetCounts().needsYou + this.fleetCounts().unread + this.fleetCounts().working) > 0 ? Colors.link : Colors.secondary])
        }
      }
      .constraintSize({ minHeight: 28 })
      .padding({ left: 10, right: 9, top: 5, bottom: 5 })
      .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
      .backgroundColor((this.fleetCounts().needsYou + this.fleetCounts().unread) > 0 ? Colors.needsWash : Colors.control)
      .enabled((this.fleetCounts().needsYou + this.fleetCounts().unread + this.fleetCounts().working) > 0)
      .scale(ButtonStyles.springScale(this.pressedActionId === 'fold.relay.next'))
      .animation(Motion.release(this.env.reduceMotion))
      .onTouch((event: TouchEvent) => {
        ButtonStyles.handlePressTouch(event, (pressed: boolean) => {
          this.pressedActionId = pressed ? 'fold.relay.next' : '';
        });
      })
      .accessibilityText(tr('fold_relay_next'))
      .bindTips(tr('fold_relay_next'))
      .onClick(() => {
        Haptics.selection();
        this.onStepRelay(1);
      })
      .id('fold.relay.next')
    }
    .width('100%')
    .padding({ left: Tokens.spaceM, right: 10, top: 10, bottom: 10 })
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .id('fold.relay.bar')
  }

  @Builder fleetPulseCard() {
    Column({ space: 10 }) {
      Row({ space: Tokens.spaceS }) {
        Text(tr('fold_inspector_fleet'))
          .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Bold)
          .fontColor(Colors.ink)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        if (this.canFloatPulse && !this.isCompactPane) {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph($r('sys.symbol.arrow_up_left_and_arrow_down_right'))
                .fontSize('11vp')
                .fontColor([this.floatPulseActive ? Colors.onAction : Colors.link])
              Text(tr(this.floatPulseActive ? 'workstation_float_pulse_stop' : 'workstation_float_pulse'))
                .fontSize(Tokens.typeSize('label', this.isCompactPane))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.floatPulseActive ? Colors.onAction : Colors.link)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
          }
          .constraintSize({ minHeight: 32 })
          .padding({ left: 9, right: 9, top: 5, bottom: 5 })
          .responseRegion(ButtonStyles.barTouchRegion(32))
          .backgroundColor(this.floatPulseActive ? Colors.action : Colors.needsWash)
          .accessibilityText(tr(this.floatPulseActive ? 'workstation_float_pulse_stop' : 'workstation_float_pulse'))
          .bindTips(tr(this.floatPulseActive ? 'workstation_float_pulse_stop' : 'workstation_float_pulse'))
          .onClick(() => {
            Haptics.selection();
            this.onToggleFloatPulse();
          })
          .id('fold.inspector.float_pulse')
        }
        if (this.fleetCounts().total > 0) {
          PersonaStatusPill({ tone: 'neutral', label: String(this.fleetCounts().total) })
        }
      }.width('100%')

      Row({ space: Tokens.spaceSm }) {
        this.pulseCounterTile(this.fleetCounts().needsYou, 'needs_you', Colors.needs, 'fold.inspector.count.needs')
        this.pulseCounterTile(this.fleetCounts().working, 'working', Colors.working, 'fold.inspector.count.working')
        this.pulseCounterTile(this.fleetCounts().unread, 'agent_group_unread', Colors.unread, 'fold.inspector.count.unread')
      }.width('100%')

      if (this.fleetCounts().needsYou === 0 && this.fleetCounts().working === 0 && this.fleetCounts().unread === 0) {
        Row({ space: Tokens.spaceSm }) {
          SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.positive])
          Text(tr('live_view_all_caught_up'))
            .fontSize(Tokens.typeSize('label', this.isCompactPane))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }.width('100%').padding({ left: Tokens.spaceXxs, right: Tokens.spaceXxs })
      }

      if (this.activeFleetSwarmText !== '') {
        Row({ space: Tokens.spaceSm }) {
          Circle().width(7).height(7).fill(Colors.working)
          Text(this.activeFleetSwarmText)
            .fontSize(Tokens.typeSize('label', this.isCompactPane))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.link)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }
        .width('100%')
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.accentWell)
        .accessibilityGroup(true)
        .id('fold.inspector.fleet_swarm_summary')
      }

      if (this.prioritizedSessions().length > 0) {
        Column({ space: Tokens.spaceSm }) {
          ForEach(this.prioritizedSessions(), (row: ResourceRow) => {
            Row({ space: Tokens.spaceSm }) {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.spaceS }) {
                  this.statusMark(this.normalizedRowState(row))
                  Column({ space: Tokens.spaceXxs }) {
                    Text(this.displaySessionTitle(row))
                      .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontWeight(600)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                    Text([
                      this.model.machineName(row.machine) || row.machine,
                      tr(this.stateLabelKey(this.normalizedRowState(row)))
                    ].filter((part: string) => !!part).join(' · '))
                      .fontSize(Tokens.typeSize('label', this.isCompactPane))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontColor(Colors.secondary)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                  }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                  SymbolGlyph(Symbols.expand).fontSize('11vp').fontColor([Colors.tertiary])
                }.width('100%').padding({ left: 10, right: 10, top: Tokens.spaceS, bottom: Tokens.spaceS })
              }
              .layoutWeight(1)
              .padding(0)
              .backgroundColor(this.activeOwner().selected.key() === row.key() ? Colors.needsWash : Colors.control)
              .borderRadius(Tokens.radiusControl)
              .border({
                width: this.activeOwner().selected.key() === row.key() ? 1 : 0,
                color: this.activeOwner().selected.key() === row.key() ? Colors.link : Color.Transparent,
                radius: Tokens.radiusControl
              })
              .animation(Motion.state(this.env.reduceMotion))
              .onClick(() => {
                Haptics.selection();
                this.onOpenSession(row);
              })
              .id('fold.inspector.session.' + row.id)

              if (this.canInterruptRow(row)) {
                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph(Symbols.stop).fontSize('10vp').fontColor([Colors.danger])
                }
                .width(30)
                .height(30)
                .padding(0)
                .responseRegion(ButtonStyles.touchRegion(30))
                .backgroundColor(Colors.dangerWash)
                .enabled(this.pendingInterruptKey !== row.key())
                .accessibilityText(tr('fold_interrupt_agent'))
                .bindTips(tr('fold_interrupt_agent'))
                .onClick(() => {
                  Haptics.warning();
                  this.onInterruptSession(row);
                })
                .id('fold.inspector.interrupt.' + row.id)
              }
            }.width('100%').alignItems(VerticalAlign.Center)
          }, (row: ResourceRow) => row.key() + ':' + this.normalizedRowState(row) + ':' + this.displaySessionTitle(row))
        }.width('100%')
      }
    }
    .width('100%')
    .padding(14)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
  }

  @Builder xiaoYiChip() {
    Button({ type: ButtonType.Normal }) {
      Column({ space: Tokens.spaceXs }) {
        SymbolGlyph(Symbols.persona)
          .fontSize('15vp')
          .fontColor([Colors.ai])
        Text(tr('phone_xiaoyi'))
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ai)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
      }
      .width('100%')
      .justifyContent(FlexAlign.Center)
      .alignItems(HorizontalAlign.Center)
      .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.spaceSm, bottom: Tokens.spaceSm })
    }
    .layoutWeight(1)
    .constraintSize({ minHeight: this.useCompactChipGrid() ? Tokens.controlTouch : 52 })
    .padding(0)
    .backgroundColor(Colors.aiWash)
    .borderRadius(Tokens.radiusControl)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusControl })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .accessibilityText(tr('phone_xiaoyi'))
    .bindTips(tr('phone_xiaoyi'))
    .onClick(() => {
      Haptics.tap();
      this.onOpenXiaoYi();
    })
    .id('fold.inspector.tools.xiaoyi')
  }

  @Builder tokenUsageQuickCard() {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceM }) {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph(Symbols.health)
            .fontSize('16vp')
            .fontColor([Colors.link])
        }
        .width(32)
        .height(32)
        .borderRadius(Tokens.radiusControl)
        .backgroundColor(Colors.needsWash)
        .flexShrink(0)

        Column({ space: Tokens.spaceXxs }) {
          Text(tr('token_usage_title'))
            .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(600)
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          Text(tr('token_usage_quick_subtitle'))
            .fontSize(Tokens.typeSize('label', this.isCompactPane))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        SymbolGlyph(Symbols.expand)
          .fontSize('12vp')
          .fontColor([Colors.tertiary])
      }
      .width('100%')
      .padding(14)
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .shadow(PhoneStyle.cardElevation(this.env.dark))
    .scale(ButtonStyles.springScale(this.pressedActionId === 'fold.workbench.token_usage'))
    .animation(Motion.release(this.env.reduceMotion))
    .onTouch((event: TouchEvent) => {
      ButtonStyles.handlePressTouch(event, (pressed: boolean) => {
        this.pressedActionId = pressed ? 'fold.workbench.token_usage' : '';
      });
    })
    .onClick(() => {
      Haptics.tap();
      this.onOpenTokenUsage();
    })
    .id('fold.workbench.token_usage')
  }

  @Builder pulseTabContent() {
    Scroll() {
      Column({ space: Tokens.spaceM }) {
        if (this.urgentSession()) {
          this.urgentNeedsYouCard(this.urgentSession()!)
        }
        this.relayBar()
        if (this.selectedSession()) {
          Column({ space: Tokens.spaceS }) {
            Row({ space: Tokens.spaceS }) {
              this.statusMark(this.sessionState())
              Text(this.displaySessionTitle(this.selectedSession()!, tr('main_chat')))
                .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.ink)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
              PersonaStatusPill({
                tone: this.stateTone(this.sessionState()),
                label: tr(this.stateLabelKey(this.sessionState()))
              })
            }.width('100%').alignItems(VerticalAlign.Center)
            Divider().strokeWidth(Tokens.divider).color(Colors.divider)
            this.metaRow(tr('machine'), this.activeOwner().machineName(this.selectedSession()!.machine) || this.selectedSession()!.machine)
            if (this.modelFacts.picked) this.modelInfo(tr('rm_reply_model_picked'), this.modelFacts.picked)
            if (this.modelFacts.launcher) this.metaRow(tr('launcher'), this.modelFacts.launcher)
            if (this.modelFacts.answered) this.modelInfo(tr('rm_reply_model_answered'), this.modelFacts.answered)
            if (this.modelFacts.effort) this.metaRow(tr('phone_session_effort'), this.modelFacts.effort)
            if (this.modelFacts.window) this.metaRow(tr('rm_window'), this.modelFacts.window)
            this.metaRow(tr('branch'), Wire.text(this.sessionData(), 'git_branch'), true)
            this.metaRow(tr('phone_session_folder'), Wire.text(this.sessionData(), 'cwd'), true, true)
            if (this.selectedSession()!.kind === 'session' && this.selectedSession()!.machine) {
              Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ top: 2, bottom: 2 })
              Column() {
                if (this.useCompactChipGrid()) {
                  Column({ space: 8 }) {
                    Row({ space: 8 }) {
                      this.toolChip('files', 0, 'fold.inspector.tools.files', Symbols.folder)
                      this.toolChip('git', 1, 'fold.inspector.tools.git', $r('sys.symbol.arrow_triangle_merge'))
                    }.width('100%')
                    Row({ space: 8 }) {
                      this.toolChip('terminal', 2, 'fold.inspector.tools.terminal')
                      this.xiaoYiChip()
                    }.width('100%')
                  }.width('100%')
                } else {
                  Row({ space: 6 }) {
                    this.toolChip('files', 0, 'fold.inspector.tools.files', Symbols.folder)
                    this.toolChip('git', 1, 'fold.inspector.tools.git', $r('sys.symbol.arrow_triangle_merge'))
                    this.toolChip('terminal', 2, 'fold.inspector.tools.terminal')
                    this.xiaoYiChip()
                  }.width('100%')
                }
              }.width('100%').id('fold.inspector.workspace')
            }
          }
          .width('100%')
          .padding(14)
          .backgroundColor(Colors.surface)
          .borderRadius(Tokens.radiusCard)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        if (this.swarmModel.hasVisibleBoard) {
          SwarmBoardPanel({
            swarmModel: this.swarmModel,
            compact: this.isCompactPane,
            triFoldExpanded: this.isTriFold
          })
        }
        this.fleetPulseCard()
        this.tokenUsageQuickCard()
      }.width('100%').padding({ left: Tokens.spaceM, right: Tokens.spaceM, bottom: Tokens.spaceXl })
    }.width('100%').layoutWeight(1).scrollBar(BarState.Off)
  }

  @Builder codeTabContent() {
    if (this.selectedSession()?.kind === 'session' && this.selectedSession()?.machine) {
      Column({ space: Tokens.spaceSm }) {
        Flex({
          wrap: FlexWrap.Wrap,
          justifyContent: FlexAlign.SpaceBetween,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          WorkspacePlacementTabs({
            model: this.activeOwner(), formFactor: 'regular', selectedTab: this.embeddedToolsTab, compact: this.isCompactPane,
            onSelect: (tab: number) => {
              this.explicitToolsTabChosen = true;
              this.embeddedToolsTab = tab;
              this.embeddedWorkspace?.selectTab(tab);
            }
          })
          Row({ space: Tokens.spaceSm }) {
            if (this.canDetachCode) {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.arrow_left_arrow_right'))
                    .fontSize('11vp')
                    .fontColor([this.codeDetached ? Colors.onAction : Colors.link])
                  Text(tr(this.codeDetached ? 'workstation_dock_code' : 'workstation_detach_code'))
                    .fontSize(Tokens.typeSize('label', this.isCompactPane))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(this.codeDetached ? Colors.onAction : Colors.link)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }
              }
              .constraintSize({ minHeight: 28 })
              .padding({ left: 9, right: 9, top: 5, bottom: 5 })
              .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
              .backgroundColor(this.codeDetached ? Colors.action : Colors.needsWash)
              .accessibilityText(tr(this.codeDetached ? 'workstation_dock_code' : 'workstation_detach_code'))
              .bindTips(tr(this.codeDetached ? 'workstation_dock_code' : 'workstation_detach_code'))
              .onClick(() => {
                Haptics.selection();
                this.onToggleCodeDetach();
              })
              .id('fold.workbench.code.detach')
            }
            if (this.canPopOutWindow && !this.isCompactPane) {
              Button({ type: ButtonType.Capsule }) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.arrow_up_left_and_arrow_down_right'))
                    .fontSize('11vp')
                    .fontColor([this.codeWindowPoppedOut ? Colors.onAction : Colors.link])
                  Text(tr(this.codeWindowPoppedOut ? 'workstation_dock_window' : 'workstation_pop_out_window'))
                    .fontSize(Tokens.typeSize('label', this.isCompactPane))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(this.codeWindowPoppedOut ? Colors.onAction : Colors.link)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }
              }
              .constraintSize({ minHeight: 32 })
              .padding({ left: 9, right: 9, top: 5, bottom: 5 })
              .responseRegion(ButtonStyles.barTouchRegion(32))
              .backgroundColor(this.codeWindowPoppedOut ? Colors.action : Colors.needsWash)
              .accessibilityText(tr(this.codeWindowPoppedOut ? 'workstation_dock_window' : 'workstation_pop_out_code_title'))
              .bindTips(tr(this.codeWindowPoppedOut ? 'workstation_dock_window' : 'workstation_pop_out_code_title'))
              .onClick(() => {
                Haptics.selection();
                this.onPopOutCodeWindow();
              })
              .id('fold.workbench.code.popout')
            }
            Button({ type: ButtonType.Capsule }) {
              Row({ space: Tokens.spaceXs }) {
                Text(tr('fold_workbench_expand_tools'))
                  .fontSize(Tokens.typeSize('label', this.isCompactPane))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.link)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                SymbolGlyph(Symbols.expand).fontSize('10vp').fontColor([Colors.link])
              }
            }
            .constraintSize({ minHeight: 28 })
            .padding({ left: 9, right: 9, top: 5, bottom: 5 })
            .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
            .backgroundColor(Colors.control)
            .onClick(() => {
              Haptics.tap();
              this.onOpenToolsTab(this.embeddedToolsTab);
            })
            .id('fold.workbench.expand')
          }
        }.width('100%').padding({ left: Tokens.spaceM, right: Tokens.spaceM })

        if (this.canDetachCode && this.codeDetached) {
          Column({ space: Tokens.spaceM }) {
            SymbolGlyph($r('sys.symbol.arrow_left_arrow_right'))
              .fontSize('26vp')
              .fontColor([Colors.link])
            Text(tr('workstation_code_detached_banner'))
              .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .textAlign(TextAlign.Center)
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            Button(tr('workstation_dock_code'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
              .fontSize(Tokens.typeSize('buttonSecondary', this.isCompactPane))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontWeight(FontWeight.Medium)
              .backgroundColor(Colors.needsWash)
              .fontColor(Colors.link)
              .onClick(() => {
                Haptics.selection();
                this.onToggleCodeDetach();
              })
              .id('fold.workbench.code.dock')
          }
          .width('100%')
          .layoutWeight(1)
          .justifyContent(FlexAlign.Center)
          .alignItems(HorizontalAlign.Center)
          .backgroundColor(Colors.surface)
          .borderRadius({ topLeft: Tokens.radiusCard, topRight: Tokens.radiusCard })
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: { topLeft: Tokens.radiusCard, topRight: Tokens.radiusCard } })
          .id('fold.workbench.code.detached_notice')
        } else {
          Column() {
            SessionTools({
              model: this.activeOwner(), placementFormFactor: 'regular',
              initialTab: this.embeddedToolsTab,
              surfaceVisible: this.workbenchTab === 1,
              compactHeader: true,
              onWorkspaceReady: (ws: SessionWorkspace | undefined) => {
                this.embeddedWorkspace = ws;
                if (ws) {
                  this.boundWorkspaceKey = this.followedSelectionKey;
                  if (!this.followedWorkerKey) {
                    this.followedWorkerKey = this.followedSelectionKey;
                    if (this.followedWorkerKey) this.lastNonEmptyWorkerKey = this.followedWorkerKey;
                  }
                  if (this.pendingWorkerReconcile && this.workbenchTab === 1) {
                    this.applyWorkerWorkspaceSync();
                  } else {
                    ws.selectTab(this.embeddedToolsTab);
                  }
                }
              },
              onOpenLink: (address: string) => this.onOpenLink(address)
            })
          }
          .width('100%')
          .layoutWeight(1)
          .clip(true)
          .backgroundColor(Colors.surface)
          .borderRadius({ topLeft: Tokens.radiusCard, topRight: Tokens.radiusCard })
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: { topLeft: Tokens.radiusCard, topRight: Tokens.radiusCard } })
        }
      }.width('100%').layoutWeight(1)
    } else {
      Column({ space: 10 }) {
        SymbolGlyph(Symbols.folder).fontSize('28vp').fontColor([Colors.tertiary])
        Text(tr('fold_workbench_pick_session'))
          .fontSize(Tokens.typeSize('caption', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .textAlign(TextAlign.Center)
          .padding({ left: Tokens.spaceXl, right: Tokens.spaceXl })
      }
      .width('100%')
      .layoutWeight(1)
      .justifyContent(FlexAlign.Center)
      .alignItems(HorizontalAlign.Center)
      .id('fold.workbench.code.empty')
    }
  }

  @Builder machineTelemetryGauge(label: string, valueText: string, percent: number, tint: ResourceColor, identity: string) {
    Column({ space: 3 }) {
      Row({ space: Tokens.spaceSm }) {
        Text(label)
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .layoutWeight(1)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(valueText)
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontFamily('monospace')
          .fontWeight(600)
          .fontColor(tint)
          .maxLines(1)
      }.width('100%')
      Stack({ alignContent: Alignment.Start }) {
        Row().width('100%').height(6).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.divider)
        Row()
          .width(String(Math.max(0, Math.min(100, percent))) + '%')
          .height(6)
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(tint)
      }.width('100%').height(6).clip(true)
    }.width('100%').id(identity)
  }

  @Builder usageWindowRow(w: SubscriptionWindow) {
    Column({ space: 3 }) {
      Row({ space: Tokens.spaceSm }) {
        Text(w.label || (w.minutes === 300 ? '5h' : w.minutes === 10080 ? '7d' : 'Window'))
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .layoutWeight(1)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Text(String(Math.round(Math.max(0, Math.min(100, w.percent)))) + '%')
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(600)
          .fontColor(w.percent >= 80 ? Colors.working : Colors.ink)
          .maxLines(1)
      }.width('100%')
      Stack({ alignContent: Alignment.Start }) {
        Row().width('100%').height(6).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.divider)
        Row()
          .width(String(Math.max(0, Math.min(100, w.percent))) + '%')
          .height(6)
          .borderRadius(Tokens.radiusCapsule)
          .backgroundColor(w.percent >= 80 ? Colors.working : Colors.link)
      }.width('100%').height(6).clip(true)
    }.width('100%')
  }

  @Builder machinesTabContent() {
    Scroll() {
      Column({ space: Tokens.spaceM }) {
        Column({ space: 10 }) {
          Row({ space: Tokens.spaceS }) {
            Text(tr('machines'))
              .fontSize(Tokens.typeSize('secondary', this.isCompactPane))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.ink)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
            if (this.telemetryLoading && this.machineRows().length > 0) {
              WorkingArcSpinner({ diameter: 14, tint: Colors.link, surface: Color.Transparent, showCoreDot: false })
            }
          }.width('100%')

          if (this.telemetryLoading && !this.machineRows().length) {
            PersonaSkeleton({ variant: 'metric_card', rows: 2, compact: true, identity: 'fold.inspector.machines.skeleton' })
          } else if (!this.machineRows().length) {
            PersonaEmptyState({
              symbol: Symbols.machine,
              title: tr('craft_empty_machines_title'),
              message: tr('craft_empty_machines_hint'),
              actionLabel: tr('refresh'),
              compact: true,
              identity: 'fold.inspector.machines.empty',
              onAction: () => { this.refreshMachinesTelemetry(); }
            })
          } else {
            Column({ space: Tokens.spaceS }) {
              ForEach(this.orderedMachineRows(), (machine: ResourceRow) => {
                Column({ space: Tokens.spaceXs }) {
                  Row({ space: Tokens.spaceS }) {
                    Circle()
                      .width(Tokens.spaceS)
                      .height(Tokens.spaceS)
                      .fill(machineOnline(machine) ? Colors.positive : Colors.tertiary)
                    Text(machine.title || machine.id)
                      .fontSize(Tokens.typeSize('caption', this.isCompactPane))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontWeight(600)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .layoutWeight(1)
                    if (this.machineSummary(machine).needsYou > 0) {
                      PersonaStatusPill({
                        tone: 'needs',
                        label: String(this.machineSummary(machine).needsYou) + ' ' + tr('needs_you')
                      })
                    } else if (this.machineSummary(machine).working > 0) {
                      PersonaStatusPill({
                        tone: 'working',
                        label: String(this.machineSummary(machine).working) + ' ' + tr('working')
                      })
                    }
                    if (this.canPopOutWindow && !this.isCompactPane && machineOnline(machine)) {
                      Button({ type: ButtonType.Capsule }) {
                        SymbolGlyph($r('sys.symbol.arrow_up_left_and_arrow_down_right'))
                          .fontSize('11vp')
                          .fontColor([this.screenWindowPoppedOut && this.screenWindowMachineId === machine.id ? Colors.onAction : Colors.link])
                      }
                      .constraintSize({ minWidth: 32, minHeight: 32 })
                      .padding({ left: 8, right: 8 })
                      .responseRegion(ButtonStyles.touchRegion(32))
                      .backgroundColor(this.screenWindowPoppedOut && this.screenWindowMachineId === machine.id ? Colors.action : Colors.needsWash)
                      .accessibilityText(tr(this.screenWindowPoppedOut && this.screenWindowMachineId === machine.id ? 'workstation_dock_window' : 'workstation_pop_out_screen_title'))
                      .bindTips(tr(this.screenWindowPoppedOut && this.screenWindowMachineId === machine.id ? 'workstation_dock_window' : 'workstation_pop_out_screen_title'))
                      .onClick(() => {
                        Haptics.selection();
                        this.onPopOutScreenWindow(machine);
                      })
                      .id('fold.workbench.machine.popout.' + machine.id)
                    }
                  }.width('100%').alignItems(VerticalAlign.Center)

                  if (this.machineHardwareCaption(machine)) {
                    Text(this.machineHardwareCaption(machine))
                      .fontSize(Tokens.typeSize('label', this.isCompactPane))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontFeature(Tokens.tabularNumerals)
                      .fontColor(Colors.secondary)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .width('100%')
                  }
                  if (this.machineAlertsFor(machine).length > 0) {
                    MachineAlertChips({
                      alerts: this.machineAlertsFor(machine),
                      compact: this.isCompactPane,
                      machineId: machine.id,
                      hasStorageMap: true,
                      onSelectLimit: (a: MachineAlert) => this.openLimitSheetFor(machine, a),
                      onSelectDisk: () => this.onOpenStorageMap(machine)
                    })
                  }
                  if (this.formatLoadSummary(machine)) {
                    Text(this.formatLoadSummary(machine))
                      .fontSize(Tokens.typeSize('label', this.isCompactPane))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontFeature(Tokens.tabularNumerals)
                      .fontFamily('monospace')
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .width('100%')
                  }
                  if (this.machineCpuPercent(machine) >= 0 || this.machineLoadPerCore(machine) >= 0) {
                    Column({ space: Tokens.spaceSm }) {
                      Text(tr('machine_cpu_load'))
                        .fontSize(Tokens.typeSize('label', this.isCompactPane))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.secondary)
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                      if (this.machineCpuPercent(machine) >= 0) {
                        this.machineTelemetryGauge(
                          'CPU',
                          machinePercent(this.machineCpuPercent(machine)),
                          this.machineCpuPercent(machine),
                          this.telemetryGaugeTint(this.machineCpuPercent(machine), 75, 90),
                          'fold.workbench.machine.cpu.' + machine.id
                        )
                      }
                      if (this.machineLoadPerCore(machine) >= 0) {
                        this.machineTelemetryGauge(
                          tr('machine_load'),
                          tr('machine_load_per_core').replace('{per}', this.machineLoadPerCore(machine).toFixed(this.machineLoadPerCore(machine) >= 10 ? 1 : 2)),
                          Math.min(100, this.machineLoadPerCore(machine) * 100),
                          this.telemetryGaugeTint(this.machineLoadPerCore(machine) * 100, 75, 100),
                          'fold.workbench.machine.load.' + machine.id
                        )
                      }
                    }
                    .width('100%')
                    .alignItems(HorizontalAlign.Start)
                    .padding({ top: Tokens.spaceXs })
                  }
                  if (this.machineGpuList(machine).length > 0) {
                    Column({ space: Tokens.spaceXs }) {
                      ForEach(this.machineGpuList(machine), (gpu: MachineGpuReading) => {
                        this.machineTelemetryGauge(
                          gpu.name,
                          formatGpuSummaryText(gpu) || '—',
                          gpu.utilizationPercent >= 0 ? gpu.utilizationPercent : Math.max(0, gpu.memoryPercent),
                          this.telemetryGaugeTint(gpu.utilizationPercent >= 0 ? gpu.utilizationPercent : Math.max(0, gpu.memoryPercent), 75, 90),
                          'fold.workbench.machine.gpu.' + machine.id + '.' + String(gpu.index)
                        )
                      }, (gpu: MachineGpuReading) => String(gpu.index) + ':' + gpu.name + ':' + String(gpu.utilizationPercent) + ':' + String(gpu.memoryUsedBytes) + ':' + String(gpu.memoryTotalBytes) + ':' + String(gpu.tempC))
                    }
                    .width('100%')
                    .alignItems(HorizontalAlign.Start)
                    .padding({ top: Tokens.spaceXs })
                  }
                }
                .width('100%')
                .padding(10)
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusControl)
                .id('fold.workbench.machine.' + machine.id)
              }, (machine: ResourceRow) => this.machineCardKey(machine))
            }.width('100%')
          }
        }
        .width('100%')
        .padding(14)
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.radiusCard)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
        .shadow(PhoneStyle.cardElevation(this.env.dark))

        if (this.usageAccounts.length > 0) {
          Column({ space: 10 }) {
            ForEach(this.usageAccounts, (account: SubscriptionAccount) => {
              Column({ space: Tokens.spaceSm }) {
                Row({ space: Tokens.spaceSm }) {
                  Text(account.title || usageProviderTitle(account.provider, 'AI'))
                    .fontSize(Tokens.typeSize('caption', this.isCompactPane))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(FontWeight.Bold)
                    .fontColor(Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .layoutWeight(1)
                  if (account.plan) {
                    PersonaStatusPill({ tone: 'neutral', label: account.plan })
                  }
                }.width('100%')
                if (account.accountLabel) QuotaAccountLabel({ label: account.accountLabel, compact: this.isCompactPane })
                this.usageUseBadge(this.usageUseLine(account))
                ForEach(account.liveWindows(Date.now()).slice(0, 2), (w: SubscriptionWindow) => {
                  this.usageWindowRow(w)
                }, (w: SubscriptionWindow) => w.label + ':' + String(w.minutes) + ':' + String(w.percent))
              }
              .width('100%')
              .padding(10)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .id('fold.workbench.usage.' + account.provider)
            }, (account: SubscriptionAccount) => account.id + ':' + account.snapshot)
          }
          .width('100%')
          .padding(14)
          .backgroundColor(Colors.surface)
          .borderRadius(Tokens.radiusCard)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
        }
        this.tokenUsageQuickCard()
      }.width('100%').padding({ left: Tokens.spaceM, right: Tokens.spaceM, bottom: Tokens.spaceXl })
    }.width('100%').layoutWeight(1).scrollBar(BarState.Off)
  }

  private splitterDetentLabel(widthVp: number): string {
    const kind = classifyInspectorDetent(widthVp);
    if (kind === 'compact') return tr('workstation_detent_compact') + ' · ' + String(Math.round(widthVp));
    if (kind === 'balanced') return tr('workstation_detent_balanced') + ' · ' + String(Math.round(widthVp));
    if (kind === 'code_focus') return tr('workstation_detent_code') + ' · ' + String(Math.round(widthVp));
    return String(Math.round(widthVp)) + 'vp';
  }

  @Builder splitterHandle() {
    Stack({ alignContent: Alignment.Center }) {
      Divider()
        .vertical(true)
        .strokeWidth(this.splitterDragging ? 2 : Tokens.divider)
        .color(this.splitterDragging ? Colors.link : Colors.divider)
        .height('100%')

      Row()
        .width(this.splitterDragging ? 4 : 3)
        .height(this.splitterDragging ? 52 : 36)
        .borderRadius(Tokens.radiusCapsule)
        .backgroundColor(this.splitterDragging ? Colors.link : Colors.tertiary)
        .opacity(this.splitterDragging ? 1 : 0.72)
        .animation(Motion.press(this.env.reduceMotion))
        .id('fold.inspector.splitter.grabber')
    }
    .width(INSPECTOR_SPLITTER_HIT_VP)
    .height('100%')
    .backgroundColor(this.splitterDragging ? Colors.selection : Color.Transparent)
    .accessibilityText(tr('workstation_splitter_label'))
    .accessibilityDescription(tr(this.isMaximized ? 'workstation_restore_pane' : 'workstation_maximize_pane'))
    .gesture(
      GestureGroup(
        GestureMode.Parallel,
        PanGesture({ fingers: 1, direction: PanDirection.Horizontal, distance: 2 })
          .onActionStart(() => {
            this.dragStartWidth = this.panelWidth;
            this.lastDragWidth = this.panelWidth;
            this.liveDragWidth = this.panelWidth;
            this.splitterDragging = true;
            Haptics.tap();
          })
          .onActionUpdate((event: GestureEvent) => {
            const bounds = computeInspectorWidthBounds(this.windowWidthVp, this.masterWidthVp, this.detailMinVp);
            const candidate = this.dragStartWidth - event.offsetX;
            const next = clampInspectorWidth(candidate, this.windowWidthVp, this.masterWidthVp, this.detailMinVp);
            if (detectCrossedInspectorDetent(this.lastDragWidth, next, bounds) !== null) {
              Haptics.tick();
            }
            this.lastDragWidth = next;
            this.liveDragWidth = next;
            this.onResizeWidth(next, false);
          })
          .onActionEnd(() => {
            const snapped = snapInspectorWidthOnRelease(
              this.lastDragWidth,
              this.windowWidthVp,
              this.masterWidthVp,
              this.detailMinVp
            );
            if (Math.abs(snapped - this.dragStartWidth) >= 2 &&
              (Math.abs(snapped - this.lastDragWidth) >= 2 || findNearestInspectorDetent(snapped, 0) !== null)) {
              Haptics.selection();
            }
            this.splitterDragging = false;
            this.liveDragWidth = 0;
            this.onResizeWidth(snapped, true);
          })
          .onActionCancel(() => {
            const snapped = snapInspectorWidthOnRelease(
              this.lastDragWidth,
              this.windowWidthVp,
              this.masterWidthVp,
              this.detailMinVp
            );
            this.splitterDragging = false;
            this.liveDragWidth = 0;
            this.onResizeWidth(snapped, true);
          }),
        TapGesture({ count: 2 })
          .onAction(() => {
            Haptics.selection();
            this.onToggleMaximize();
          })
      )
    )
    .id('fold.inspector.splitter')
  }

  @Builder
  usageUseBadge(line: UsageAccountUseLine | null) {
    if (line !== null) {
      Row({ space: 6 }) {
        Circle().width(6).height(6).fill(
          line.state === 'active'
            ? Colors.positive
            : (line.state === 'cooling' ? Colors.working : Colors.tertiary)
        )
        Text(line.text)
          .fontSize(Tokens.typeSize('label', this.isCompactPane))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
      }.width('100%').accessibilityGroup(true)
        .accessibilityText(line.text)
    }
  }

  private usageUseLine(account: SubscriptionAccount): UsageAccountUseLine | null {
    const provider = account.provider;
    let count = 0;
    for (let i = 0; i < this.usageAccounts.length; i += 1) {
      if (this.usageAccounts[i].provider === provider && this.usageAccounts[i].use !== null) {
        count += 1;
      }
    }
    const now = Date.now();
    return formatUsageAccountUse(
      account.use,
      count,
      now,
      (resetMs: number) => {
        const mins = Math.max(1, Math.ceil((resetMs - now) / 60000));
        return mins < 60
          ? tr('sub_usage_reset_mins').replace('{1}', String(mins))
          : tr('sub_usage_reset_hours').replace('{1}', String(Math.ceil(mins / 60)));
      },
      {
        active: tr('wave61_usage_use_active'),
        activeCooling: tr('wave61_usage_use_active_cooling'),
        standby: tr('wave61_usage_use_standby'),
        cooling: tr('wave61_usage_use_cooling')
      }
    );
  }

  build() {
    Row() {
      this.splitterHandle()
      Column({ space: 10 }) {
        if (this.paneFocused) {
          Row()
            .width('100%')
            .height(2)
            .backgroundColor(Colors.link)
            .accessibilityText(tr('workstation_pane_workbench'))
            .id('fold.inspector.focus_ring')
        }
        Row({ space: Tokens.spaceS }) {
          Column({ space: 5 }) {
            Text(tr('fold_inspector_title'))
              .fontSize(Tokens.typeSize('navTitle', this.isCompactPane))
              .minFontScale(Tokens.typeMinScale('navTitle'))
              .maxFontScale(Tokens.typeMaxScale('navTitle'))
              .fontWeight(FontWeight.Bold)
              .fontColor(Colors.ink)
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
            if (this.splitterDragging && this.liveDragWidth > 0) {
              PersonaStatusPill({
                tone: 'needs',
                label: this.splitterDetentLabel(this.liveDragWidth),
                identity: 'fold.inspector.detent_readout'
              })
            } else if (this.postureLabel) {
              Row() {
                PersonaStatusPill({
                  tone: 'teal',
                  label: this.postureLabel,
                  symbol: Symbols.apps
                })
              }.id('fold.inspector.posture')
            }
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          if (this.showShortcutHints) {
            Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
              Text('⌘/')
                .fontSize(Tokens.cappedFontVp('label', this.env.fontScale, this.isCompactPane))
                .fontFamily('monospace')
                .fontFeature(Tokens.tabularNumerals)
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .maxLines(1)
            }
            .constraintSize({ minHeight: Tokens.controlCompact })
            .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
            .responseRegion(ButtonStyles.barTouchRegion(Tokens.controlCompact))
            .backgroundColor(Colors.control)
            .accessibilityText(tr('workstation_shortcuts_title'))
            .bindTips(tr('workstation_shortcuts_title'))
            .onClick(() => {
              Haptics.tap();
              this.onOpenShortcutsHud();
            })
            .id('fold.inspector.shortcuts')
          }
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph($r('sys.symbol.xmark')).fontSize('14vp').fontColor([Colors.secondary])
          }
          .width(Tokens.controlCompact)
          .height(Tokens.controlCompact)
          .padding(0)
          .responseRegion(ButtonStyles.touchRegion(Tokens.controlCompact))
          .backgroundColor(Colors.control)
          .accessibilityText(tr('close'))
          .bindTips(tr('close'))
          .onClick(() => {
            Haptics.tap();
            this.onClose();
          })
          .id('fold.inspector.close')
        }.width('100%').padding({ left: Tokens.spaceS, right: 14, top: this.headerTopInset(), bottom: 0 }).alignItems(VerticalAlign.Top)

        Row({ space: 3 }) {
          this.workbenchSegment('fold_workbench_pulse', 0, 'fold.workbench.tab.pulse')
          this.workbenchSegment('fold_workbench_code', 1, 'fold.workbench.tab.code')
          this.workbenchSegment('fold_workbench_machines', 2, 'fold.workbench.tab.machines')
        }
        .width('calc(100% - 24vp)')
        .padding(3)
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .id('fold.workbench.tabs')

        if (this.workbenchTab === 0) {
          this.pulseTabContent()
        } else if (this.workbenchTab === 1) {
          this.codeTabContent()
        } else {
          this.machinesTabContent()
        }
      }.height('100%').layoutWeight(1).backgroundColor(Colors.grouped)
        .onClick(() => this.onFocusPane())
      Column() {}.width(0).height(0)
        .bindSheet($$this.limitSheetOpen, this.limitSheetBuilder(), {
          height: SheetSize.LARGE,
          showClose: false,
          dragBar: true,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => { this.limitSheetOpen = false; }
        })
    }
    .width(this.panelWidth)
    .height('100%')
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.rootWidth) > 1) {
        this.rootWidth = w;
      }
      const topY = Number(area.globalPosition.y);
      if (Number.isFinite(topY) && topY >= 0 && Math.abs(topY - this.rootTopVp) > 0.5) {
        this.rootTopVp = topY;
      }
    })
    .transition(Motion.slideFade(this.env.reduceMotion, 0))
    .id('fold.inspector.panel')
  }
}
