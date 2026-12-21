import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { phoneDueDate, phoneTodoPlanDate, phoneWhenText } from '../core/PhoneDate';
import { nativeEnvironment, NativeEnvironment } from '../platform/NativeEnvironment';
import { nativeSheetInset } from '../platform/NativeInsets';
import { common } from '@kit.AbilityKit';
import { unifiedDataChannel } from '@kit.ArkData';
import { KeyCode } from '@kit.InputKit';
import { i18n } from '@kit.LocalizationKit';
import { formatCrossPaneComposerSnippet, serializeCrossPaneDrop } from '../core/DragDropPayload';
import {
  clearBatchItems,
  computeBatchEligibility,
  computeTodoClearDue,
  computeTodoRescheduleDueForItem,
  computeTodoRescheduleForDate,
  createBatchSelectionState,
  enterBatchSelection,
  exitBatchSelection,
  isBatchItemSelected,
  reconcileBatchSelection,
  selectAllBatchItems,
  summarizeBatchExecution,
  toggleBatchItem
} from '../core/BatchSelection';
import type { BatchDomainItemMeta, BatchSelectionState, BatchTodoDueTarget, TodoReschedulePreset } from '../core/BatchSelection';
import { calendarSlotInstant, computeDueBoundaryWaitMs, isTodoItemOverdue, parseDueBoundaryMs } from '../core/TodoDueBuckets';
import { BatchSelectionBar } from './BatchSelectionBar';
import type { BatchActionDescriptor } from './BatchSelectionBar';
import { IconActions } from '../design/IconActions';
import { Symbols } from '../design/Symbols';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { Motion } from '../design/Motion';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { Haptics } from '../platform/Haptics';
import { NativeCalendarEvents } from '../platform/NativeCalendarEvents';
import { NeedsYouPulseDot, WorkingArcSpinner } from './StatusMotionMarks';
import { workspaceGridColumns, workspaceGridGutter, workspaceHorizontalPadding } from '../core/WorkspaceGrid';
import { ComposeListItemV2, ContentItemV2, LengthMetrics } from '@kit.ArkUI';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { TodoWorkspace, TodoWorkspaceAgent, TodoWorkspaceGroup, TodoWorkspaceItem, TodoWorkspaceSection,
  TodoWorkspaceSpace, TodoWorkspaceSpaceChoice, TodoCalendarBand, TodoCalendarDrop, type TodoBatchTargetRef, type TodoCalendarDue, type TodoDetachedOwner, todoCalendarDrop, todoDropDue, todoCalendarDays, todoDayKey, todoAgentStateLabel, todoMatchesDue, todoWorkspaceSource, TODO_DUE_FILTERS, TODO_LIST_ORDERS } from '../models/TodoWorkspace';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { TODO_HUB_SECTIONS, todoHubLabel } from '../models/TodoHubView';
import { ResourceRow, Wire } from '../models/Wire';
import { Tokens } from '../design/Tokens';
import { tr, trError } from '../design/Strings';
import { MarkdownText } from './MarkdownText';
import { PhoneTodoDetailForm } from './PhoneTodoDetailForm';
import { PhoneTodoDetailEditor } from '../models/PhoneTodoDetailEditor';
import { markdownVisibleText, parseMarkdown } from '../core/Markdown';
import { composerModelName } from '../models/SessionComposerModes';
import { launchModelName } from '../models/AgentLaunchChoices';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import { detailLines, rowSummary, TodoWaitDetailModel, TodoWaitInput, TodoWaitLabels, TodoWaitRowSummary } from '../core/TodoWaitText';
import { TodoStageBar, TodoStagePill } from './TodoStageBar';
import { TodoDecisionsSection } from './TodoDecisionsSection';
import { RuleSuggestionBar } from './RuleSuggestionBar';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import { decisionContentHash, decisionInputFromRawAsk, supportsSecondOpinion } from '../core/CrossModelReview';
import { isChineseLunarLocale, lunarDayCellLabel, lunarFullDateLine, lunarYearHeading, type LunarCellLabel } from '../core/TodoCalendarLunar';
import { CALENDAR_BACK_EDGE_VP, TODO_CALENDAR_MODES, clampCalendarPinchScale, evaluateCalendarPagerSwipe,
  evaluateCalendarPinchStep, todoCalendarShiftAnchor, todoCalendarUpMode } from '../core/TodoCalendarMath';
import {
  CalendarSystemEvent,
  TODO_CALENDAR_MONTH_STYLES,
  calendarEventsForDay,
  calendarMonthDateRange,
  didCalendarLandingSnapChange
} from '../core/TodoCalendarDayCard';
import { TodoCalendarDayCard } from './TodoCalendarDayCard';
import { TodoCalendarYearView } from './TodoCalendarYearView';
import { TodoKanbanBoard } from './TodoKanbanBoard';
import type { TodoEntityPrefill } from '../core/NlpEntityFallback';
import { NativeNlpEntities } from '../platform/NativeNlpEntities';
import { EdgeFadeScroller } from './EdgeFade';
import { PersonaEmptyState } from './PersonaEmptyState';
import { PersonaSkeleton } from './PersonaSkeleton';
import { CoreTasksView } from './CoreTasksView';
import { TODO_SCOPE_OPTIONS, todoScopeLabelKey } from '../core/TodoScopeFilter';
import type { TodoScopeChoice } from '../core/TodoScopeFilter';
import { CORE_TASKS_SPLIT_TABS, resolveTodoRowSplitSide } from '../core/TasksKernel';
import type { CoreTasksSplitTab } from '../core/TasksKernel';
import {
  isSidebarDerivedNavEnabled,
  parseSidebarDerivedNavEnabled,
  setSidebarDerivedNavEnabled,
  SIDEBAR_DERIVED_NAV_STORAGE_KEY,
  subscribeSidebarDerivedNav
} from '../core/LabsSettings';
import { shouldShowDerivedTodoLineage } from '../core/SidebarNavigation';

interface TodoWindowFrame { left:number; top:number; width:number; height:number; }
interface TodoRescheduleUndoEntry { id: string; manager: string; previous: TodoCalendarDue; }
interface TodoReschedulePlanEntry { id: string; manager: string; target: BatchTodoDueTarget; }

@ObservedV2
class BoundTodoSection {
  readonly identity: string;
  readonly key: string;
  @Trace value: TodoWorkspaceSection;
  @Trace rows: BoundRow<TodoWorkspaceGroup>[] = [];

  constructor(identity: string, key: string, value: TodoWorkspaceSection) {
    this.identity = identity;
    this.key = key;
    this.value = value;
  }
}

@ComponentV2
export struct TodoWorkspacePage {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Param row: ResourceRow | undefined = undefined;
  @Param list: boolean = true;
  @Param phoneList: boolean = false;
  @Param phoneDetail: boolean = false;
  @Param createRevision: number = 0;
  @Param visible: boolean = true;
  @Param keyboardCommand: string = '';
  @Param keyboardSeq: number = 0;
  @Event onOpen: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onOpenResource: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;

  private openDeliverableLink(address: string, explicitManager: string = ''): void {
    const manager: string = explicitManager || this.workspace.selected.manager || this.model.profile.manager;
    if (this.onScopedLink) {
      this.onScopedLink(address, manager);
      return;
    }
    this.onLink(address);
  }
  @Event onCreateAgent: (todo: ResourceRow) => void = (_todo: ResourceRow) => {};
  @Event onBatchHandoffPrompt: (snippet: string, count: number) => void = () => {};
  @Event onTitle: (title: string) => void = (_title: string) => {};
  @Local workspace: TodoWorkspace = new TodoWorkspace();
  @Local private tasksKernelSplitTab: CoreTasksSplitTab = 'core_tasks';
  @Local private coreTaskCreateRevision: number = 0;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private batchSelection: BatchSelectionState = createBatchSelectionState();
  @Local private batchBusy: boolean = false;
  @Local private batchRescheduleOpen: boolean = false;
  @Local private shiftHeld: boolean = false;
  @Local private focusedRowIndex: number = -1;
  private searchInputFocused: boolean = false;
  @Local private refreshing: boolean = false;
  @Local private footerInset: number = 0;
  @Local listWidth: number = 0;
  @Local detailWidth:number=402;
  @Local detailEditor: PhoneTodoDetailEditor = new PhoneTodoDetailEditor();
  private detailPlanKey: string = '';
  private seenNoticeTimer: number = -1;
  @Local sectionBindings: BoundTodoSection[] = [];
  @Local expandedGroups:string[] = [];
  @Local showDone:boolean = false;
  @Local showShelved:boolean = false;
  @Local liftedId:string = '';
  @Local landing:TodoCalendarDrop | undefined = undefined;
  private dragged:TodoWorkspaceItem | undefined;
  private bands:TodoCalendarBand[] = [];
  private calendarScroll:Scroller = new Scroller();
  private dragTimer:number = -1;
  private edge:number = 0;
  @Local private nlpPrefill: TodoEntityPrefill | undefined = undefined;
  private nlpTimer: number = -1;
  private nlpGeneration: number = 0;
  private dragX:number = 0;
  private dragY:number = 0;
  private ignoreClickUntil:number = 0;
  @Local clock:number = Date.now();
  private clockTimer:number = -1;
  private dueBoundaryTimer: number = -1;
  private dueBoundaryTracked: string = '';
  private dueBoundaryTries: number = 0;
  @Local private dueUndatedTotal: number = 0;
  private batchDeleteTimer: number = -1;
  private batchDeletePendingItems: TodoWorkspaceItem[] = [];
  private batchDeleteToastId: number = 0;
  private batchDeleteOwner: TodoDetachedOwner | undefined = undefined;
  private weekStart:number = 1;
  @Local private calendarPanOffset: number = 0;
  @Local private calendarPinchScale: number = 1;
  @Local private calendarYearRefocus: number = 0;
  @Local private dayCardOpen: boolean = false;
  @Local private dayCardDayMs: number = Date.now();
  @Local private dayCardFocusedId: string = '';
  @Local private calendarSystemEvents: CalendarSystemEvent[] = [];
  private calendarEventsSeq: number = 0;
  private calendarContentWidth: number = 0;
  private calendarPanActive: boolean = false;
  private calendarPanStartX: number = 0;
  private calendarPinchCommitted: boolean = false;
  @Local lineageRowBindings: BoundRow<ResourceRow>[] = [];
  @Local relatedTodoBindings: BoundRow<TodoWorkspaceItem>[] = [];
  @Local spaceBindings: BoundRow<TodoWorkspaceSpace>[] = [];
  @Local activeAgentBindings: BoundRow<TodoWorkspaceAgent>[] = [];
  @Local previousAgentBindings: BoundRow<TodoWorkspaceAgent>[] = [];
  @Local previousAgentsOpen: boolean = false;
  @Local private derivedNavEnabled: boolean = isSidebarDerivedNavEnabled();
  private derivedNavUnsub: (() => void) | undefined = undefined;
  private rowBindingOwner: Object | undefined;
  private rowBindingScope: string = '';
  private sectionBindingSequence: number = 0;
  private pageAvailable: boolean = false;
  private lastVisible: boolean = true;
  private workspaceOpening: boolean = false;
  private workspaceInitialized: boolean = false;
  private queuedRefresh: boolean = false;
  private openSerial: number = 0;

  aboutToAppear(): void {
    this.pageAvailable = true;
    this.derivedNavEnabled = isSidebarDerivedNavEnabled();
    this.derivedNavUnsub = subscribeSidebarDerivedNav((enabled: boolean) => {
      if (this.derivedNavEnabled !== enabled) {
        this.derivedNavEnabled = enabled;
        this.syncRowBindings();
      }
    });
    if (this.model.profile?.id && typeof this.model.captureView === 'function') {
      const gen = this.model.connectionGeneration();
      const scope = this.model.scope();
      this.model.captureView(SIDEBAR_DERIVED_NAV_STORAGE_KEY).read().then((raw: string) => {
        if (!this.pageAvailable || !this.model.owns(gen, scope)) return;
        const enabled = parseSidebarDerivedNavEnabled(raw);
        setSidebarDerivedNavEnabled(enabled);
        if (this.derivedNavEnabled !== enabled) {
          this.derivedNavEnabled = enabled;
          this.syncRowBindings();
        }
      }).catch(() => {});
    }
    this.applySplitRouteForRow();
    try { this.weekStart = i18n.System.getFirstDayOfWeek() % 7; } catch (_) {}
    this.clock=Date.now(); this.clockTimer=setInterval(() => { if (this.visible) this.clock=Date.now(); },60000);
    this.lastVisible = this.visible;
    this.previousAgentsOpen = false;
    this.syncRowBindings();
    if (!this.isCoreTasksTabActive()) {
      this.openWorkspace();
    }
    this.reconcileDueBoundaryTimer();
  }
  private setTodoSearchFocused(focused: boolean): void {
    if (this.searchInputFocused === focused) return;
    this.searchInputFocused = focused;
    if (focused) this.env.enterTextInput();
    else this.env.leaveTextInput();
  }

  private clearDueBoundaryTimer(): void {
    if (this.dueBoundaryTimer !== -1) {
      clearTimeout(this.dueBoundaryTimer);
      this.dueBoundaryTimer = -1;
    }
  }

  private dismissBatchDeleteToast(): void {
    if (this.batchDeleteToastId > 0 && toastCenter.current?.id === this.batchDeleteToastId) {
      toastCenter.dismiss();
    }
    this.batchDeleteToastId = 0;
  }

  private cancelBatchDeleteTimer(releasePending: boolean, dismissToast: boolean = true): void {
    if (this.batchDeleteTimer !== -1) {
      clearTimeout(this.batchDeleteTimer);
      this.batchDeleteTimer = -1;
    }
    if (dismissToast) {
      this.dismissBatchDeleteToast();
    }
    this.batchDeleteOwner = undefined;
    if (releasePending && this.batchDeletePendingItems.length > 0) {
      this.workspace.releaseBatchDelete(this.batchDeletePendingItems);
      this.batchDeletePendingItems = [];
    }
  }

  private flushPendingBatchDeletesOnDisappear(): void {
    if (this.batchDeleteTimer === -1 || !this.batchDeletePendingItems.length) {
      this.cancelBatchDeleteTimer(true, true);
      return;
    }
    clearTimeout(this.batchDeleteTimer);
    this.batchDeleteTimer = -1;
    const pending = this.batchDeletePendingItems.slice();
    const owner = this.batchDeleteOwner;
    this.batchDeletePendingItems = [];
    this.batchDeleteOwner = undefined;
    this.dismissBatchDeleteToast();
    if (!owner || !TodoWorkspace.ownsDetachedOwner(owner)) {
      this.workspace.releaseBatchDelete(pending);
      return;
    }
    const refs: TodoBatchTargetRef[] = pending.map((todo: TodoWorkspaceItem): TodoBatchTargetRef => ({
      id: todo.id,
      manager: todo.manager || owner.managerId
    }));
    void TodoWorkspace.commitDetachedBatchDelete(owner, refs).then((result) => {
      if (!result.aborted && TodoWorkspace.ownsDetachedOwner(owner)) {
        this.reportBatchDeleteOutcome(result.deleted, result.failed, result.lastError, result.aborted);
      }
    });
  }

  private reconcileDueBoundaryTimer(): void {
    this.clearDueBoundaryTimer();
    const boundary = (this.workspace.boardDue?.next_boundary || '').trim();
    if (!this.pageAvailable || !this.visible || !this.list || this.isCoreTasksTabActive() ||
      !this.model.connected || !this.dueMode() || !boundary) {
      if (!boundary || !this.dueMode()) {
        this.dueBoundaryTracked = '';
        this.dueBoundaryTries = 0;
      }
      return;
    }
    if (this.dueBoundaryTracked !== boundary) {
      this.dueBoundaryTracked = boundary;
      this.dueBoundaryTries = 0;
    }
    const waitMs = computeDueBoundaryWaitMs(boundary, Date.now(), this.dueBoundaryTries);
    if (waitMs === undefined) return;
    const expectedBoundary = boundary;
    const boundaryMs = parseDueBoundaryMs(expectedBoundary);
    this.dueBoundaryTimer = setTimeout(() => {
      this.dueBoundaryTimer = -1;
      if (!this.pageAvailable || !this.visible || !this.list || this.isCoreTasksTabActive() ||
        !this.model.connected || !this.dueMode()) return;
      if ((this.workspace.boardDue?.next_boundary || '').trim() !== expectedBoundary) {
        this.reconcileDueBoundaryTimer();
        return;
      }
      if (boundaryMs !== undefined && Date.now() < boundaryMs) {
        this.reconcileDueBoundaryTimer();
        return;
      }
      this.dueBoundaryTries++;
      this.clock = Date.now();
      this.refreshWhenReady();
      this.reconcileDueBoundaryTimer();
    }, waitMs);
  }

  aboutToDisappear(): void {
    this.derivedNavUnsub?.();
    this.derivedNavUnsub = undefined;
    this.setTodoSearchFocused(false);
    this.shiftHeld = false;
    clearTimeout(this.seenNoticeTimer);
    if (this.nlpTimer !== -1) { clearTimeout(this.nlpTimer); this.nlpTimer = -1; }
    this.nlpGeneration++;
    this.pageAvailable = false; this.dayCardOpen = false; this.clearDrag();
    clearInterval(this.clockTimer); this.clockTimer=-1;
    this.clearDueBoundaryTimer();
    this.flushPendingBatchDeletesOnDisappear();
    this.openSerial++;
    this.workspaceOpening = false;
    this.workspaceInitialized = false;
    this.queuedRefresh = false;
    if (this.list) this.workspace.close();
    else {
      const serial=this.openSerial;
      this.detailEditor.finish(this.workspace).finally(() => { if (!this.pageAvailable && this.openSerial===serial) this.workspace.close(); });
    }
  }

  private applySplitRouteForRow(): void {
    if (!this.row || !this.row.id || !this.coreTasksSwitcherEnabled()) return;
    const rawData = this.row.data();
    const itemType = Wire.text(rawData, 'item_type').trim();
    const loaded = itemType || this.row.kind === 'task' ? undefined : this.workspace.findLiveItem(this.row.id, this.row.manager);
    const hasAgent = Wire.rows(rawData, 'agents').length > 0;
    const isAgentFlag = Wire.has(rawData, 'is_agent_task') ? Wire.bool(rawData, 'is_agent_task') : undefined;
    const hasWorkFlag = Wire.has(rawData, 'supervision') ||
      Wire.has(rawData, 'brief') ||
      Wire.has(rawData, 'external_run') ||
      !!Wire.text(rawData, 'plan_id').trim() ||
      !!Wire.text(rawData, 'part_of').trim() ||
      !!Wire.text(rawData, 'session_id').trim() ||
      !!Wire.text(rawData, 'worker').trim() ||
      !!Wire.text(rawData, 'agent').trim();
    this.tasksKernelSplitTab = resolveTodoRowSplitSide(
      {
        kind: this.row.kind,
        itemType,
        isAgentTask: isAgentFlag,
        hasActiveAgent: hasAgent,
        hasWorkFlag
      },
      loaded ? loaded.splitSurface() : undefined,
      this.personalTodosEnabled()
    );
  }

  @Monitor('row', 'list') routeChanged(): void {
    this.applySplitRouteForRow();
    this.syncRowBindings();
    this.reconcileWorkspaceSource(true);
  }
  @Monitor('createRevision') createRequested(): void {
    if (!this.phoneList || !this.list || !this.visible) return;
    if (this.isCoreTasksTabActive()) {
      this.coreTaskCreateRevision++;
      return;
    }
    if (this.workspace.calendarOpen) this.calendarCreate();
    else this.workspace.startCreate();
  }

  @Monitor('model.profile') profileChanged(): void {
    this.cancelBatchDeleteTimer(true, true);
    this.batchSelection = exitBatchSelection();
    this.batchRescheduleOpen = false;
    this.shiftHeld = false;
    this.clearDueBoundaryTimer();
    this.dueBoundaryTracked = '';
    this.dueBoundaryTries = 0;
    this.detailEditor.reset(); this.detailPlanKey='';
    this.expandedGroups=[]; this.showDone=false; this.showShelved=false; this.dayCardOpen = false; this.clearDrag();
    this.previousAgentsOpen = false;
    if (this.coreTasksSwitcherEnabled() && !this.personalTodosEnabled()) {
      this.tasksKernelSplitTab = 'core_tasks';
    }
    if (!this.list) this.applySplitRouteForRow();
    this.syncRowBindings();
    this.reconcileWorkspaceSource(true);
  }
  @Monitor('model.connected') connectionChanged(): void {
    if (!this.pageAvailable || this.isCoreTasksTabActive()) return;
    if (this.model.connected) this.refreshWhenReady(true);
    else this.workspace.error = 'offline';
  }
  @Monitor('model.features', 'model.managers', 'model.rosterDefaultId')
  tasksKernelCapabilityChanged(): void {
    if (!this.pageAvailable) return;
    if (this.coreTasksSwitcherEnabled() && !this.personalTodosEnabled() && this.tasksKernelSplitTab !== 'core_tasks') {
      this.tasksKernelSplitTab = 'core_tasks';
    }
    if (!this.list && ((!this.workspaceInitialized && !this.workspaceOpening) ||
      this.workspace.source !== todoWorkspaceSource(this.model, this.row?.manager))) this.applySplitRouteForRow();
    this.reconcileWorkspaceSource();
  }
  @Monitor('visible') visibilityChanged(): void {
    const becameVisible = !this.lastVisible && this.visible;
    this.lastVisible = this.visible;
    if (!this.visible) {
      this.dayCardOpen = false;
      this.clearDrag();
      this.clearDueBoundaryTimer();
      this.workspace.hide();
    }
    if (becameVisible && this.pageAvailable) {
      this.publishTitle();
      this.refreshWhenReady();
      this.clock = Date.now();
      this.dueBoundaryTries = 0;
      this.reconcileDueBoundaryTimer();
    }
  }
  @Monitor('workspace.boardDue', 'workspace.groupBy', 'visible', 'model.connected', 'tasksKernelSplitTab')
  dueBoundaryChanged(): void {
    this.reconcileDueBoundaryTimer();
  }
  @Monitor('model.sessions') sessionsChanged(): void { this.workspace.update(this.model); }
  @Monitor('model.machines') machinesChanged(): void { this.workspace.update(this.model); }
  @Monitor('model.knowledge') projectsChanged(): void { this.workspace.update(this.model); }
  @Monitor('workspace.selected') selectedChanged(): void {
    this.syncRowBindings(); this.publishTitle();
    if (!this.list) {
      this.detailEditor.sync(this.workspace);
      const row=this.workspace.selected, key=JSON.stringify([this.model.scope(),row.manager,row.id]);
      if (row.id && key!==this.detailPlanKey) {
        this.detailPlanKey=key; this.workspace.loadDetailProjects().catch(() => {});
        if (this.phoneDetail && this.visible) this.workspace.markSeen(row,true).catch(() => {});
      }
    }
  }
  @Monitor('workspace.items', 'workspace.search', 'workspace.statusFilter', 'workspace.groupBy', 'workspace.directions', 'workspace.dueFilter','workspace.order','clock',
    'workspace.hubCounts', 'workspace.hubChoice','workspace.seenPreview', 'workspace.boardDue', 'workspace.heldDeleteKeys',
    'workspace.projects', 'workspace.sessions', 'workspace.machines', 'workspace.scopeFilter') rowsChanged(): void { this.syncRowBindings(); }

  @Monitor('workspace.calendarOpen', 'workspace.calendarAnchor', 'workspace.calendarMode', 'workspace.calendarShowSystemEvents', 'visible')
  calendarEventsTrigger(): void {
    this.refreshSystemCalendarEvents();
  }

  @Monitor('workspace.calendarOpen', 'workspace.calendarMode', 'workspace.calendarMonthStyle')
  calendarViewModeChanged(): void {
    if (!this.workspace.calendarOpen || this.workspace.calendarMode !== 'month' || this.workspace.calendarMonthStyle === 'list') {
      this.dayCardOpen = false;
    }
  }

  private refreshSystemCalendarEvents(): void {
    if (!this.workspace.calendarOpen || !this.workspace.calendarShowSystemEvents || !this.visible) {
      if (this.calendarSystemEvents.length) this.calendarSystemEvents = [];
      return;
    }
    let context: common.Context | undefined;
    try { context = this.getUIContext().getHostContext() as common.Context; } catch (_) { context = undefined; }
    if (!context) { this.calendarSystemEvents = []; return; }
    const seq = ++this.calendarEventsSeq;
    const range = calendarMonthDateRange(this.workspace.calendarAnchor, this.weekStart);
    NativeCalendarEvents.readEvents(context, range.startMs, range.endMs).then((events: CalendarSystemEvent[]) => {
      if (seq === this.calendarEventsSeq) {
        this.calendarSystemEvents = events;
      }
    }).catch(() => {
      if (seq === this.calendarEventsSeq) {
        this.calendarSystemEvents = [];
      }
    });
  }

  private async toggleSystemCalendarEvents(): Promise<void> {
    Haptics.selection();
    if (this.workspace.calendarShowSystemEvents) {
      this.workspace.setCalendarShowSystemEvents(false);
      this.calendarSystemEvents = [];
      return;
    }
    let context: common.Context | undefined;
    try { context = this.getUIContext().getHostContext() as common.Context; } catch (_) { context = undefined; }
    const granted = await NativeCalendarEvents.requestReadPermission(context);
    if (granted) {
      this.workspace.setCalendarShowSystemEvents(true);
      this.refreshSystemCalendarEvents();
    } else {
      toastCenter.info(tr('todo_calendar_system_events_permission'));
    }
  }

  private openWorkspace(): void {
    const serial = ++this.openSerial;
    this.workspaceOpening = true;
    this.workspaceInitialized = false;
    this.queuedRefresh = false;
    this.workspace.open(this.model, this.row, this.list, this.weekStart).catch(() => undefined).finally(() => {
      if (serial !== this.openSerial) return;
      this.workspaceOpening = false;
      this.workspaceInitialized = true;
      if (this.queuedRefresh && this.pageAvailable && this.visible) {
        this.queuedRefresh = false;
        this.workspace.refresh().catch(() => undefined);
      }
    });
  }

  private reconcileWorkspaceSource(reopen: boolean = false): void {
    if (!this.pageAvailable) return;
    const hasWorkspace = this.workspaceInitialized || this.workspaceOpening;
    const changed = this.workspace.source !== todoWorkspaceSource(this.model, this.row?.manager);
    if (hasWorkspace && changed) {
      this.cancelBatchDeleteTimer(true);
      this.batchSelection = exitBatchSelection();
      this.dayCardOpen = false;
      this.clearDrag();
      this.detailEditor.reset();
    }
    if (this.isCoreTasksTabActive()) {
      if (hasWorkspace && (changed || reopen)) {
        this.openSerial++;
        this.workspaceInitialized = false;
        this.workspaceOpening = false;
        this.queuedRefresh = false;
        this.workspace.close();
      }
    } else if (!hasWorkspace || changed || reopen) {
      this.openWorkspace();
    }
  }

  @Monitor('workspace.seenUndo','workspace.saving') seenNoticeChanged():void {
    clearTimeout(this.seenNoticeTimer);
    const notice=this.workspace.seenUndo;
    if (notice && !this.workspace.saving) this.seenNoticeTimer=setTimeout(()=>{
      if (this.workspace.seenUndo===notice) this.workspace.seenUndo=undefined;
    }, 6000);
  }

  private refreshWhenReady(retryOpening: boolean = false): void {
    if (!this.pageAvailable || !this.visible || this.isCoreTasksTabActive()) return;
    if (this.workspaceOpening) {
      // The initial open loads the workspace and detail target. A connection retry
      // still needs a fresh read once that open has rebound its owner.
      if (this.workspaceInitialized || retryOpening) this.queuedRefresh = true;
      return;
    }
    if (this.workspaceInitialized) this.workspace.refresh().catch(() => undefined);
  }

  private coreTasksSwitcherEnabled(): boolean {
    return todoWorkspaceSource(this.model, this.row?.manager) !== 'legacy';
  }

  private personalTodosEnabled(): boolean {
    return todoWorkspaceSource(this.model, this.row?.manager) === 'personal_todos';
  }

  private isCoreTasksTabActive(): boolean {
    if (!this.coreTasksSwitcherEnabled()) return false;
    if (!this.personalTodosEnabled()) {
      return this.list || (!!this.row && !!this.row.id);
    }
    if (this.list) return this.tasksKernelSplitTab === 'core_tasks';
    return !!this.row && !!this.row.id && this.tasksKernelSplitTab === 'core_tasks';
  }

  private selectKernelSplitTab(tab: CoreTasksSplitTab): void {
    if (tab === 'personal_todos' && !this.personalTodosEnabled()) return;
    if (this.tasksKernelSplitTab === tab) return;
    Haptics.selection();
    this.tasksKernelSplitTab = tab;
    if (tab === 'personal_todos' && !this.workspaceInitialized && !this.workspaceOpening) {
      this.openWorkspace();
    }
  }

  private publishTitle(): void {
    const row = this.row, selected = this.workspace.selected;
    if (this.list || !row || !selected.id || this.workspace.targetGone || row.id !== selected.id) return;
    const manager = row.manager || this.model.profile.manager;
    if (selected.manager && selected.manager !== manager) return;
    this.onTitle(selected.title);
  }

  private syncRowBindings(): void {
    const scope = JSON.stringify([this.model.scope(), this.model.profile.id, this.model.profile.manager,
      this.row?.key() || 'list', this.list ? 'list' : 'detail']);
    const sameOwnerScope = this.rowBindingOwner === this.model && this.rowBindingScope === scope;
    const previous = sameOwnerScope ? this.sectionBindings : [];
    const available = new Map<string, BoundTodoSection[]>();
    previous.forEach((binding: BoundTodoSection) => {
      const bindings = available.get(binding.identity) || [];
      bindings.push(binding);
      available.set(binding.identity, bindings);
    });
    const occurrences = new Map<string, number>(), next: BoundTodoSection[] = [];
    this.workspace.sections(this.clock,this.weekStart).forEach((section: TodoWorkspaceSection) => {
      const occurrence = occurrences.get(section.key) || 0;
      occurrences.set(section.key, occurrence + 1);
      const identity = JSON.stringify([section.key, occurrence]);
      const matches = available.get(identity);
      const existing = matches && matches.length ? matches.shift() : undefined;
      let binding: BoundTodoSection;
      if (existing) {
        binding = existing;
        binding.value = section;
        binding.rows = reconcileBoundRows(binding.rows, section.rows, (group: TodoWorkspaceGroup) => group.key,
          this.model, this.model, scope, scope);
      } else {
        this.sectionBindingSequence++;
        binding = new BoundTodoSection(identity, 'todo-section-binding.' + String(this.sectionBindingSequence), section);
        binding.rows = reconcileBoundRows([], section.rows, (group: TodoWorkspaceGroup) => group.key,
          undefined, this.model, '', scope);
      }
      next.push(binding);
    });
    this.sectionBindings = next;
    this.dueUndatedTotal = this.dueMode() && next.length > 0
      ? this.workspace.dueUndatedCount(this.clock, this.weekStart)
      : 0;
    const current = this.workspace.selected;
    const showLineage = shouldShowDerivedTodoLineage(this.derivedNavEnabled, !!current.id);
    this.lineageRowBindings = reconcileBoundRows(this.lineageRowBindings, showLineage ? this.workspace.lineageResources(current, true) : [],
      (resource: ResourceRow) => resource.key(), this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.relatedTodoBindings = reconcileBoundRows(this.relatedTodoBindings, current.id ? this.workspace.relatedTodos(current) : [],
      (todo: TodoWorkspaceItem) => JSON.stringify([todo.manager, todo.id]),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.spaceBindings = reconcileBoundRows(this.spaceBindings, current.id ? current.spaces : [],
      (space: TodoWorkspaceSpace) => JSON.stringify([space.machineId, space.space]),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.activeAgentBindings = reconcileBoundRows(this.activeAgentBindings, current.id ? current.activeAgents() : [],
      (agent: TodoWorkspaceAgent) => JSON.stringify([agent.machineId, agent.sessionId]),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.previousAgentBindings = reconcileBoundRows(this.previousAgentBindings, current.id ? current.previousAgents() : [],
      (agent: TodoWorkspaceAgent) => JSON.stringify([agent.machineId, agent.sessionId]),
      this.rowBindingOwner, this.model, this.rowBindingScope, scope);
    this.rowBindingOwner = this.model;
    this.rowBindingScope = scope;
    if (this.batchSelection.active) {
      this.batchSelection = reconcileBatchSelection(this.batchSelection, this.visibleTodoIds());
    }
  }

  private statusOptions(): SelectOption[] {
    const options: SelectOption[] = [{ value: tr('all') }];
    this.todoStatusKeys().slice(1).forEach((state: string) => options.push({ value: tr('todo_state_' + state) }));
    return options;
  }
  private todoStatusKeys(): string[] {
    return this.workspace.usesPersonalTodos() ? ['all', 'not_started', 'done']
      : ['all', 'needs_you', 'checking', 'working', 'followup', 'not_started', 'done'];
  }
  private statusIndex(): number {
    const index = this.todoStatusKeys().indexOf(this.workspace.statusFilter);
    return index < 0 ? 0 : index;
  }
  private hubMode(): boolean { return this.workspace.effectiveGroup() === 'hub'; }
  private dueMode(): boolean { return this.workspace.effectiveGroup() === 'due'; }
  private groupKeys(): string[] {
    const keys: string[] = [];
    if (this.workspace.hubCounts) keys.push('hub');
    keys.push('status');
    if (this.workspace.hasDueBuckets()) keys.push('due');
    if (!this.workspace.usesPersonalTodos()) keys.push('direction', 'project', 'thread');
    return keys;
  }
  private groupLabelKey(key: string): string {
    if (key === 'hub') return 'flow_todo_hub';
    if (key === 'due') return 'todo_group_due';
    return 'todo_group_' + key;
  }
  private groupOptions(): SelectOption[] {
    return this.groupKeys().map((key: string): SelectOption => ({ value: tr(this.groupLabelKey(key)) }));
  }
  private groupIndex(): number { return this.groupKeys().indexOf(this.workspace.effectiveGroup()); }
  private sessionKey(row: ResourceRow): string { return JSON.stringify([row.manager, row.machine, row.session || row.id]); }
  private choiceKey(choice: TodoWorkspaceSpaceChoice): string { return JSON.stringify([choice.machineId, choice.space]); }
  private selectedSession(): ResourceRow | undefined {
    return this.workspace.candidateSessions().find((row: ResourceRow) => this.sessionKey(row) === this.workspace.selectedAgentKey);
  }
  private selectedSpace(): TodoWorkspaceSpaceChoice | undefined {
    return this.workspace.spaceChoices().find((choice: TodoWorkspaceSpaceChoice) => this.choiceKey(choice) === this.workspace.selectedSpaceKey);
  }
  private selectSession(index: number): void {
    const row = this.workspace.candidateSessions()[index];
    if (row) this.workspace.selectedAgentKey = this.sessionKey(row);
  }
  private selectSpace(index: number): void {
    const choice = this.workspace.spaceChoices()[index];
    if (choice) this.workspace.selectedSpaceKey = this.choiceKey(choice);
  }
  private sessionOptions(): SelectOption[] {
    return this.workspace.candidateSessions().map((row: ResourceRow): SelectOption => ({ value: (row.title || row.id) + ' · ' + this.workspace.machineName(row.machine) }));
  }
  private spaceOptions(): SelectOption[] {
    return this.workspace.spaceChoices().map((choice: TodoWorkspaceSpaceChoice): SelectOption => ({ value: choice.label }));
  }
  private targetCurrent(todo: TodoWorkspaceItem, generation: number, scope: string): boolean {
    return this.model.owns(generation, scope) && this.workspace.isSelected(todo);
  }
  private todoSubtitle(group: TodoWorkspaceGroup, includeState: boolean = false): string {
    const relatedCount = group.related().length;
    const state = tr('todo_state_' + group.state);
    const visibleState = includeState || this.workspace.effectiveGroup() !== 'status' ? state : '';
    const related = relatedCount > 0 ? tr('todo_related') + ' ' + String(relatedCount) : '';
    return [visibleState, related].filter((value: string) => !!value).join(' · ');
  }
  private sectionTitle(section: TodoWorkspaceSection): string {
    if (this.workspace.effectiveGroup() === 'status' || this.hubMode() || this.dueMode() ||
      ['todo_unsorted', 'todo_no_thread', 'todo_direction_uncategorized', 'phone_todo_section_done'].includes(section.title))
      return tr(section.title);
    return section.title;
  }

  private todoWaitLabels(): TodoWaitLabels {
    return {
      kindPersonReply: tr('todo_wait_kind_person_reply'),
      kindMergeReview: tr('todo_wait_kind_merge_review'),
      kindPrMerge: tr('todo_wait_kind_pr_merge'),
      kindExternalEvent: tr('todo_wait_kind_external_event'),
      kindDate: tr('todo_wait_kind_date'),
      kindTodoHandoff: tr('todo_wait_kind_todo_handoff'),
      kindAgent: tr('todo_wait_kind_agent'),
      kindUsageLimit: tr('todo_wait_kind_usage_limit'),
      kindComputerOffline: tr('todo_wait_kind_computer_offline'),
      kindScheduledReport: tr('todo_wait_kind_scheduled_report'),
      kindParked: tr('todo_wait_kind_parked'),
      kindUnknown: tr('waiting'),
      blockerReviewRequired: tr('todo_wait_blocker_review_required'),
      blockerChangesRequested: tr('todo_wait_blocker_changes_requested'),
      blockerChecksPending: tr('todo_wait_blocker_checks_pending'),
      blockerChecksFailing: tr('todo_wait_blocker_checks_failing'),
      blockerConflicts: tr('todo_wait_blocker_conflicts'),
      usageLimitTarget: tr('todo_wait_usage_limit_target'),
      waitingToMergeTarget: tr('todo_wait_waiting_to_merge_target'),
      waitingOnTarget: tr('todo_wait_waiting_on_target'),
      backAt: tr('todo_wait_back_at'),
      wakesAt: tr('todo_wait_wakes_at'),
      checkInDue: tr('todo_wait_check_in_due'),
      untilAt: tr('todo_wait_until_at'),
      sinceAt: tr('todo_wait_since_at')
    };
  }

  private waitInput(todo: TodoWorkspaceItem): TodoWaitInput | undefined {
    const w = todo.wait;
    if (!w) return undefined;
    return {
      kind: w.kind,
      waiting_on: w.waiting_on,
      reason: w.reason,
      wake_condition: w.wake_condition,
      wake_at: w.wake_at,
      until: w.until,
      since: w.since,
      url: w.url,
      handoff_todo_id: w.handoff_todo_id,
      contact: w.contact,
      pr_blockers: w.pr_blockers,
      step: w.step,
      unknownKind: todo.waitUnknownKind || undefined
    };
  }

  private waitRowSummary(todo: TodoWorkspaceItem): TodoWaitRowSummary | undefined {
    const input = this.waitInput(todo);
    return input ? rowSummary(input, this.clock, this.todoWaitLabels(), this.dateLocale()) : undefined;
  }

  private waitDetailModel(todo: TodoWorkspaceItem): TodoWaitDetailModel | undefined {
    const input = this.waitInput(todo);
    return input ? detailLines(input, this.clock, this.todoWaitLabels(), this.dateLocale()) : undefined;
  }

  private listCompact(): boolean {
    return nativeEnvironment.isCompactSlab || Tokens.isCompactWidth(this.listWidth);
  }
  private detailCompact(): boolean {
    return nativeEnvironment.isCompactSlab || Tokens.isCompactWidth(this.detailWidth);
  }

  @Builder todoWaitLine(todo: TodoWorkspaceItem) {
    if (this.waitRowSummary(todo)) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph($r('sys.symbol.clock'))
          .fontSize(Tokens.cappedFontVp('label', nativeEnvironment.fontScale, this.listCompact()))
          .fontColor([this.waitRowSummary(todo)!.isDue ? Colors.working : Colors.secondary])
          .accessibilityLevel('no')
        Column({ space: Tokens.spaceXxs }) {
          Text(this.waitRowSummary(todo)!.lead)
            .fontSize(Tokens.typeSize('caption', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', nativeEnvironment.fontScale, this.listCompact()))
            .fontColor(Colors.ink)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          if (this.waitRowSummary(todo)!.timing) {
            Text(this.waitRowSummary(todo)!.timing!)
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', nativeEnvironment.fontScale, this.listCompact()))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(this.waitRowSummary(todo)!.isDue ? Colors.working : Colors.secondary)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
        }
        .alignItems(HorizontalAlign.Start)
        .layoutWeight(1)
      }
      .width('100%')
      .alignItems(VerticalAlign.Top)
      .id('todo.wait.line.' + todo.id)
    }
  }

  @Builder waitFactRow(label: string, value: string, overdue: boolean = false) {
    Column({ space: Tokens.spaceXxs }) {
      Text(label)
        .fontSize(Tokens.typeSize('label', this.detailCompact()))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.secondary)
      Text(value)
        .fontSize(Tokens.typeSize('secondary', this.detailCompact()))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(overdue ? Colors.working : Colors.ink)
        .copyOption(CopyOptions.LocalDevice)
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
  }

  @Builder todoWaitSection(todo: TodoWorkspaceItem) {
    if (this.waitDetailModel(todo)) {
      Column({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceS }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph($r('sys.symbol.clock'))
              .fontSize(Tokens.cappedFontVp('caption', nativeEnvironment.fontScale, this.detailCompact()))
              .fontColor([Colors.secondary])
              .accessibilityLevel('no')
            Text(tr('todo_wait_heading'))
              .fontSize(Tokens.typeSize('caption', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
          }
          .layoutWeight(1)
          PersonaStatusPill({
            tone: this.waitDetailModel(todo)!.untilIsDue ? 'working' : 'neutral',
            label: this.waitDetailModel(todo)!.kindTitle
          })
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        if (this.waitDetailModel(todo)!.step) {
          Text(tr('todo_wait_from_step').replace('{step}', this.waitDetailModel(todo)!.step!))
            .fontSize(Tokens.typeSize('caption', this.detailCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
        }

        if (this.waitDetailModel(todo)!.waitingOn) {
          if (this.waitDetailModel(todo)!.handoffTodoID) {
            Column({ space: Tokens.spaceXxs }) {
              Text(tr('todo_wait_waiting_on'))
                .fontSize(Tokens.typeSize('label', this.detailCompact()))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontColor(Colors.secondary)
              Button(this.waitDetailModel(todo)!.waitingOn!, { type: ButtonType.Normal })
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .fontSize(Tokens.typeSize('secondary', this.detailCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.link)
                .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                .padding(0)
                .onClick(() => {
                  const target = new ResourceRow(this.waitDetailModel(todo)!.handoffTodoID!, this.waitDetailModel(todo)!.waitingOn!, 'todo');
                  target.manager = todo.manager;
                  this.onOpenResource(target);
                })
                .id('todo.wait.handoff.' + this.waitDetailModel(todo)!.handoffTodoID!)
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
          } else {
            this.waitFactRow(tr('todo_wait_waiting_on'), this.waitDetailModel(todo)!.waitingOn!)
          }
        }

        if (this.waitDetailModel(todo)!.blockers.length > 0) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('todo_wait_blocked_by'))
              .fontSize(Tokens.typeSize('label', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.secondary)
            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceSm) } }) {
              ForEach(this.waitDetailModel(todo)!.blockers, (blocker: string) => {
                PersonaStatusPill({ tone: 'working', label: blocker })
              }, (blocker: string) => blocker)
            }
            .width('100%')
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }

        if (this.waitDetailModel(todo)!.reason) {
          this.waitFactRow(tr('todo_wait_details'), this.waitDetailModel(todo)!.reason!)
        }

        if (this.waitDetailModel(todo)!.wakeCondition) {
          this.waitFactRow(tr('todo_wait_wakes_when'), this.waitDetailModel(todo)!.wakeCondition!)
        }

        if (this.waitDetailModel(todo)!.wakeAtText) {
          this.waitFactRow(tr('todo_wait_scheduled_wake'), this.waitDetailModel(todo)!.wakeAtText!)
        }

        if (this.waitDetailModel(todo)!.untilText) {
          this.waitFactRow(
            tr(this.waitDetailModel(todo)!.untilIsDue ? 'todo_wait_check_in_due_label' : 'todo_wait_until_label'),
            this.waitDetailModel(todo)!.untilText!,
            this.waitDetailModel(todo)!.untilIsDue
          )
        }

        if (this.waitDetailModel(todo)!.contact) {
          Column({ space: Tokens.spaceXs }) {
            Text(
              [
                tr('todo_wait_sent_via').replace('{channel}', this.waitDetailModel(todo)!.contact!.channel),
                this.waitDetailModel(todo)!.contact!.sender || '',
                this.waitDetailModel(todo)!.contact!.sentAtText || ''
              ].filter((part: string) => !!part).join(' · ')
            )
              .fontSize(Tokens.typeSize('label', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
            if (this.waitDetailModel(todo)!.contact!.request) {
              Text(this.waitDetailModel(todo)!.contact!.request!)
                .fontSize(Tokens.typeSize('caption', this.detailCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .copyOption(CopyOptions.LocalDevice)
            }
            if (this.waitDetailModel(todo)!.contact!.url) {
              Button(tr('todo_wait_open_message'), { type: ButtonType.Capsule })
                .constraintSize({ minWidth: Tokens.controlBar, minHeight: 32 })
                .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.surface)
                .fontColor(Colors.link)
                .fontSize(Tokens.typeSize('label', this.detailCompact()))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .onClick(() => this.onLink(this.waitDetailModel(todo)!.contact!.url!))
                .id('todo.wait.contact')
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceS)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
        }

        if (this.waitDetailModel(todo)!.sourceURL) {
          Button(tr(this.waitDetailModel(todo)!.isPR ? 'todo_wait_view_pr' : 'todo_wait_open_source'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: 32 })
            .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.link)
            .fontSize(Tokens.typeSize('caption', this.detailCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .onClick(() => this.onLink(this.waitDetailModel(todo)!.sourceURL!))
            .id('todo.wait.source')
        }

        if (this.waitDetailModel(todo)!.sinceText) {
          Text(tr('todo_wait_waiting_since').replace('{time}', this.waitDetailModel(todo)!.sinceText!))
            .fontSize(Tokens.typeSize('label', this.detailCompact()))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
        }
      }
      .alignItems(HorizontalAlign.Start)
      .width('100%')
      .padding(Tokens.spaceL)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(nativeEnvironment.dark), radius: PhoneStyle.cardRadius })
      .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark))
      .id('todo.wait.section')
    }
  }
  private completionLabel(): string {
    return tr(this.workspace.selected.isDone() && !this.workspace.selected.startError ? 'reopen' : 'todo_complete');
  }
  private detailEmptyKey(): string {
    return this.workspace.loading ? 'loading' : this.workspace.error || 'todo_gone';
  }
  private changeCompletion(): void {
    const todo = this.workspace.selected;
    if (!this.workspace.isSelected(todo)) return;
    if (todo.isDone() && !todo.startError) { Haptics.tap(); this.workspace.setDone(todo, false).catch(() => undefined); }
    else this.confirmDone(todo);
  }
  private openProject(): void {
    const resource = this.workspace.projectResource(this.workspace.selected);
    if (resource) this.onOpenResource(resource);
  }
  private openThread(): void {
    const resource = this.workspace.threadResource(this.workspace.selected);
    if (resource) this.onOpenResource(resource);
  }
  private openSource(): void {
    const resource = this.workspace.sourceResource(this.workspace.selected);
    if (resource) this.onOpenResource(resource);
  }

  private confirmDone(todo: TodoWorkspaceItem): void {
    const agents = todo.activeAgents().map((agent: TodoWorkspaceAgent) => (agent.title || tr('agent')) + ' · ' + this.workspace.machineName(agent.machineId));
    const message = todo.title + (agents.length ? '\n' + agents.join('\n') : '');
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = todo.id;
    this.getUIContext().showAlertDialog({ title: tr('todo_complete'), message: message,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('todo_complete'), action: () => {
        if (!this.model.owns(generation, scope) || !this.workspace.isSelected(todo) || this.workspace.selected.id !== target) return;
        Haptics.success();
        this.workspace.setDone(todo, true).catch(() => undefined);
      } } });
  }

  private confirmDelete(todo: TodoWorkspaceItem): void {
    const target = todo.id, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const agents = todo.activeAgents().map((agent: TodoWorkspaceAgent) => (agent.title || tr('agent')) + ' · ' + this.workspace.machineName(agent.machineId));
    const message = todo.title + (agents.length ? '\n' + agents.join('\n') : '');
    this.getUIContext().showAlertDialog({ title: tr('delete'), message: message,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('delete'), action: () => {
        if (!this.model.owns(generation, scope) || !this.workspace.isSelected(todo) || this.workspace.selected.id !== target) return;
        this.workspace.remove(todo).then((removed: boolean) => { if (removed) this.workspace.selected = new TodoWorkspaceItem(); }).catch(() => undefined);
      } } });
  }

  private confirmLinkAgent(todo: TodoWorkspaceItem): void {
    const session = this.selectedSession();
    if (!session) return;
    const machine = this.workspace.machineName(session.machine);
    const current = Wire.object(session.data(), 'todo');
    const previous = Wire.text(current, 'title');
    const message = todo.title + '\n' + (session.title || tr('agent')) + ' · ' + machine +
      (previous ? '\n' + tr('todo_move_from') + ': ' + previous : '');
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), key = this.sessionKey(session);
    this.getUIContext().showAlertDialog({ title: tr('todo_link_agent'), message: message,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('todo_link_agent'), action: () => {
        if (!this.targetCurrent(todo, generation, scope) || this.sessionKey(session) !== key ||
          !this.workspace.candidateSessions(todo).some((row: ResourceRow) => this.sessionKey(row) === key)) return;
        this.workspace.linkAgent(todo, session).catch(() => undefined);
      } } });
  }

  private confirmUnlinkAgent(todo: TodoWorkspaceItem, agent: TodoWorkspaceAgent): void {
    const target = todo.id, identity = JSON.stringify([agent.machineId, agent.sessionId]);
    const currentAgent = todo.agents.find((item: TodoWorkspaceAgent) => JSON.stringify([item.machineId, item.sessionId]) === identity);
    if (!currentAgent || !currentAgent.isActive()) return;
    const machine = this.workspace.machineName(currentAgent.machineId);
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.getUIContext().showAlertDialog({ title: tr('todo_unlink_agent'),
      message: todo.title + '\n' + (currentAgent.title || tr('agent')) + ' · ' + machine,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('todo_unlink_agent'), action: () => {
        const selected = this.workspace.selected;
        const latest = selected.agents.find((item: TodoWorkspaceAgent) => JSON.stringify([item.machineId, item.sessionId]) === identity);
        if (this.targetCurrent(todo, generation, scope) && selected.id === target && latest?.isActive())
          this.workspace.unlinkAgent(selected, latest).catch(() => undefined);
      } } });
  }

  private confirmLinkSpace(todo: TodoWorkspaceItem): void {
    const choice = this.selectedSpace();
    if (!choice) return;
    const target = todo.id, key = this.choiceKey(choice), generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.getUIContext().showAlertDialog({ title: tr('todo_link_project'), message: todo.title + '\n' + choice.label,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('todo_link_project'), action: () => {
        if (!this.targetCurrent(todo, generation, scope) || this.workspace.selected.id !== target || this.choiceKey(choice) !== key ||
          !this.workspace.spaceChoices(todo).some((item: TodoWorkspaceSpaceChoice) => this.choiceKey(item) === key)) return;
        this.workspace.linkSpace(todo, choice).catch(() => undefined);
      } } });
  }

  private confirmUnlinkSpace(todo: TodoWorkspaceItem, space: TodoWorkspaceSpace): void {
    const identity = JSON.stringify([space.machineId, space.space]);
    const currentSpace = todo.spaces.find((item: TodoWorkspaceSpace) => JSON.stringify([item.machineId, item.space]) === identity);
    if (!currentSpace) return;
    const target = todo.id, generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.getUIContext().showAlertDialog({ title: tr('todo_remove_project'), message: todo.title + '\n' +
      currentSpace.space + ' · ' + this.workspace.machineName(currentSpace.machineId),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('todo_remove_project'), action: () => {
        const selected = this.workspace.selected;
        const latest = selected.spaces.find((item: TodoWorkspaceSpace) => JSON.stringify([item.machineId, item.space]) === identity);
        if (this.targetCurrent(todo, generation, scope) && selected.id === target && latest)
          this.workspace.unlinkSpace(selected, latest).catch(() => undefined);
      } } });
  }

  @Builder advancedMenu() {
    Menu() {
      MenuItem({ content: tr('agent_new_session') }).enabled(!this.workspace.saving && !this.workspace.targetGone)
        .onClick(() => this.onCreateAgent(this.workspace.todoResource(this.workspace.selected)))
    }
  }
  @Builder todoMenu(todo: TodoWorkspaceItem) {
    Menu() {
      if (this.workspace.usesPersonalTodos() && !todo.scheduleOnly) {
        if (!todo.isDone()) {
          MenuItem({ content: tr(todo.isSomeday(this.clock) ? 'personal_todos_move_active' : 'personal_todos_move_someday') })
            .enabled(this.workspace.detailEditable() && !this.workspace.saving)
            .onClick(() => this.workspace.markPersonalTodo(todo, todo.isSomeday() ? 'active' : 'someday'))
        }
        if (todo.isDone() || todo.isSomeday(this.clock)) {
          MenuItem({ content: tr('personal_todos_restore') })
            .enabled(this.workspace.detailEditable() && !this.workspace.saving)
            .onClick(() => this.workspace.markPersonalTodo(todo, 'restored'))
        }
      }
      if (!todo.scheduleOnly) {
        MenuItem({ content: tr('delete') }).enabled(!this.workspace.targetGone && !this.workspace.saving)
          .onClick(() => this.confirmDelete(todo))
      }
    }
  }

  private openCoreTask(id: string, manager: string, title: string): void {
    const row = ResourceRow.from(Wire.payload(['id', 'title', 'manager', 'item_type'], [id, title, manager, 'task']), 'todo');
    row.group = this.model.profile.id;
    this.onOpenResource(row);
  }

  private async handOffTodo(todo: TodoWorkspaceItem, listRow: boolean): Promise<void> {
    if (!this.workspace.usesPersonalTodos()) {
      this.onCreateAgent(this.workspace.todoResource(todo));
      return;
    }
    const task = await this.workspace.delegateToCoreTask(todo, listRow);
    if (!this.pageAvailable || !this.visible) return;
    if (task) {
      Haptics.success();
      this.openCoreTask(task.id, task.manager, todo.title);
    } else if (listRow && this.workspace.error) {
      toastCenter.error(trError(this.workspace.error));
    }
  }

  private dueTitle(todo:TodoWorkspaceItem):string {
    if (!Number.isFinite(todo.due)) return '';
    const day = phoneDueDate(todo.due, this.clock, this.dateLocale(), !!todo.dueAt && Number.isFinite(Date.parse(todo.dueAt)));
    return (!todo.isDone() && todo.dueBy < this.clock ? tr('flow_todo_overdue') + ' · ' : '') + day;
  }
  private todoColumns(): number {
    return workspaceGridColumns(this.listWidth, nativeEnvironment.fontScale, 2);
  }
  private todoSidePadding(): number {
    return workspaceHorizontalPadding(this.listWidth);
  }
  private confirmListDelete(todo: TodoWorkspaceItem): void {
    const target = todo.id, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const agents = todo.activeAgents().map((agent: TodoWorkspaceAgent) => (agent.title || tr('agent')) + ' · ' + this.workspace.machineName(agent.machineId));
    const message = todo.title + (agents.length ? '\n' + agents.join('\n') : '');
    this.getUIContext().showAlertDialog({ title: tr('delete'), message: message,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('delete'), action: () => {
        if (!this.model.owns(generation, scope) || !this.workspace.items.some((item: TodoWorkspaceItem) => item.id === target && item.manager === todo.manager)) return;
        this.workspace.remove(todo, true).catch(() => undefined);
      } } });
  }

  @Builder todoSwipeStart(todo: TodoWorkspaceItem) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.spaceXs }) {
        SymbolGlyph(this.completionShown(todo) ? $r('sys.symbol.arrow_counterclockwise') : Symbols.check)
          .fontSize('18vp').fontColor([Color.White])
        Text(tr(this.completionShown(todo) ? 'reopen' : 'todo_complete'))
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium).fontColor(Color.White)
      }.padding({ left: Tokens.spaceL, right: Tokens.spaceL }).height('100%').alignItems(VerticalAlign.Center)
    }
    .backgroundColor(Colors.swipePositiveBg)
    .height('100%')
    .constraintSize({ minWidth: 80 })
    .borderRadius(PhoneStyle.cardRadius)
    .enabled(this.model.connected && !this.workspace.saving)
    .onClick(() => this.setRowDone(todo))
  }

  @Builder todoSwipeEnd(todo: TodoWorkspaceItem) {
    if (this.completionShown(todo)) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph($r('sys.symbol.trash')).fontSize('18vp').fontColor([Color.White])
          Text(tr('delete'))
            .fontSize(Tokens.typeSize('caption', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium).fontColor(Color.White)
        }.padding({ left: Tokens.spaceL, right: Tokens.spaceL }).height('100%').alignItems(VerticalAlign.Center)
      }
      .backgroundColor(Colors.swipeDangerBg)
      .height('100%')
      .constraintSize({ minWidth: 80 })
      .borderRadius(PhoneStyle.cardRadius)
      .enabled(this.model.connected && !this.workspace.saving)
      .onClick(() => { Haptics.tap(); this.confirmListDelete(todo); })
    } else {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph($r('sys.symbol.paperplane')).fontSize('18vp').fontColor([Colors.onAction])
          Text(tr(this.workspace.usesPersonalTodos() ? 'personal_todos_delegate' : 'todo_detail_hand_to_agent'))
            .fontSize(Tokens.typeSize('caption', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.onAction)
        }.padding({ left: Tokens.spaceL, right: Tokens.spaceL }).height('100%').alignItems(VerticalAlign.Center)
      }
      .backgroundColor(Colors.action)
      .height('100%')
      .constraintSize({ minWidth: 88 })
      .borderRadius(PhoneStyle.cardRadius)
      .enabled(this.model.connected && !this.workspace.saving)
      .onClick(() => { Haptics.tap(); void this.handOffTodo(todo, true); })
    }
  }

  private setRowDone(todo:TodoWorkspaceItem):void {
    const completing = !todo.isDone() || !!todo.startError;
    if (completing) Haptics.success(); else Haptics.tap();
    Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => {
      this.workspace.setDone(todo,completing,true).catch(() => undefined);
    });
  }
  private dueFilterLabel(key:string):string { return tr(key === 'all' ? 'all' : 'flow_todo_'+key); }
  private toggleGroup(key:string):void {
    this.expandedGroups=this.expandedGroups.includes(key) ? this.expandedGroups.filter((k:string) => k !== key) : this.expandedGroups.concat([key]);
  }
  private completionShown(todo:TodoWorkspaceItem):boolean { return todo.isDone() && !todo.startError; }
  private rowClosed(todo: TodoWorkspaceItem): boolean {
    return this.hubMode() && todo.hubView ? todo.hubView.phase === 'done' : this.completionShown(todo);
  }
  private rowLine(group: TodoWorkspaceGroup): string {
    if (!this.hubMode()) {
      const context = group.phone;
      if (context.summaryKind === 'failure') return tr('phone_todo_start_failure').replace('{reason}', context.summary);
      if (context.summaryKind === 'empty') return tr('phone_todo_not_handed');
      return context.summaryKind === 'session' ? markdownVisibleText(parseMarkdown(context.summary)) : context.summary;
    }
    const line = group.lead.hubView?.line || '';
    if (line) return line;
    return group.state === 'todo' || group.state === 'someday' ? group.lead.notes : tr(todoHubLabel(group.state));
  }
  private rowStatus(group: TodoWorkspaceGroup): string {
    if (group.lead.startError) return tr('phone_todo_did_not_start');
    return tr(['needs_you', 'working'].includes(group.state) ? group.state : 'todo_state_' + group.state);
  }
  private leadMetadata(group: TodoWorkspaceGroup): string {
    const context = group.phone, lead = context.lead;
    if (!lead) return context.activeAgents ? (context.activeAgents === 1 ? tr('project_agent_count_one') : tr('project_agent_count').replace('{count}', String(context.activeAgents))) : '';
    const data = lead.data(), model = Wire.text(data, 'model').trim().replace(/\[[^\]]*\]$/, '');
    const bare = model.split('/').pop() || model;
    const effort = Wire.text(data, 'effort');
    const effortName = effort === 'xhigh' ? tr('phone_session_extra_high') :
      ['auto', 'low', 'medium', 'high', 'max'].includes(effort) ? tr(effort) : effort;
    return [this.workspace.machineName(lead.machine, group.lead.manager),
      launchModelName(bare, composerModelName(bare)), effortName].filter((value: string) => !!value).join(' · ');
  }
  private rowLineColor(group: TodoWorkspaceGroup): ResourceColor {
    if (this.hubMode()) return group.state === 'needs_you' ? Colors.link : Colors.secondary;
    if (group.phone.summaryKind === 'failure') return Colors.danger;
    return group.phone.summaryKind === 'session' && group.phone.urgentState === 'needs_you' ? Colors.needs : Colors.secondary;
  }
  private visibleLeadTodos(): TodoWorkspaceItem[] {
    const out: TodoWorkspaceItem[] = [];
    for (const section of this.sectionBindings) {
      if (!this.sectionOpen(section.value)) continue;
      for (const row of section.rows) {
        if (row.value.lead && row.value.lead.id) out.push(row.value.lead);
      }
    }
    return out;
  }

  private visibleTodoIds(): string[] {
    return this.visibleLeadTodos().map((todo: TodoWorkspaceItem) => todo.id);
  }

  private focusedTodoId(): string {
    const rows = this.visibleLeadTodos();
    if (this.focusedRowIndex < 0 || this.focusedRowIndex >= rows.length) return '';
    return rows[this.focusedRowIndex].id;
  }

  private toggleTodoBatchMode(): void {
    Haptics.selection();
    if (this.batchSelection.active) {
      this.batchSelection = exitBatchSelection();
      this.batchRescheduleOpen = false;
      this.shiftHeld = false;
    } else {
      this.batchSelection = enterBatchSelection();
    }
  }

  private shiftFromClick(event?: ClickEvent): boolean {
    let fromClick = false;
    try {
      fromClick = event?.getModifierKeyState ? (event.getModifierKeyState(['Shift']) === true) : false;
    } catch (_) {
      fromClick = false;
    }
    return fromClick || this.shiftHeld;
  }

  private toggleTodoSelected(id: string, event?: ClickEvent): void {
    Haptics.selection();
    this.batchSelection = toggleBatchItem(this.batchSelection, id, this.visibleTodoIds(), this.shiftFromClick(event));
  }

  private startTodoRowDrag(event: DragEvent, todo: TodoWorkspaceItem): DragItemInfo {
    const plain = new unifiedDataChannel.PlainText();
    plain.textContent = serializeCrossPaneDrop({
      kind: 'todo_item',
      id: todo.id,
      title: todo.title,
      status: todo.isDone() ? 'done' : this.workspace.state(todo),
      dueLabel: Number.isFinite(todo.due) ? this.dueTitle(todo) : undefined,
      notes: todo.notes || undefined,
      manager: todo.manager || this.model.profile.manager
    });
    event.setData(new unifiedDataChannel.UnifiedData(plain));
    Haptics.tick();
    return {};
  }

  private todoBatchActions(): BatchActionDescriptor[] {
    const rows = this.visibleLeadTodos();
    const meta: BatchDomainItemMeta[] = rows.map((todo: TodoWorkspaceItem): BatchDomainItemMeta => ({
      id: todo.id,
      done: this.completionShown(todo),
      hasDue: this.workspace.hasDueValue(todo),
      canReschedule: this.model.connected && !this.workspace.saving && this.workspace.canMove(todo),
      canClearDue: this.model.connected && !this.workspace.saving && this.workspace.canMove(todo) && this.workspace.hasDueValue(todo),
      canDelete: this.model.connected && !this.workspace.saving && this.workspace.canDelete(todo),
      canHandoff: !this.completionShown(todo)
    }));
    const eligibility = computeBatchEligibility('todos', this.batchSelection.selectedIds, meta);
    return [
      {
        id: 'complete',
        label: tr('batch_action_done'),
        symbol: Symbols.check,
        enabled: eligibility.canMarkDone && this.model.connected,
        primary: true
      },
      {
        id: 'reopen',
        label: tr('batch_action_reopen'),
        symbol: $r('sys.symbol.arrow_counterclockwise'),
        enabled: eligibility.canReopen && this.model.connected
      },
      {
        id: 'reschedule',
        label: tr('batch_action_reschedule'),
        symbol: Symbols.calendar,
        enabled: eligibility.canReschedule && this.model.connected
      },
      {
        id: 'handoff',
        label: tr('batch_action_handoff'),
        symbol: $r('sys.symbol.paperplane'),
        enabled: eligibility.canHandoff && (!this.workspace.usesPersonalTodos() || this.batchSelection.selectedIds.length === 1)
      },
      {
        id: 'delete',
        label: tr('batch_action_delete'),
        symbol: $r('sys.symbol.trash'),
        enabled: eligibility.canDelete && this.model.connected,
        destructive: true
      }
    ];
  }

  private todoCanClearDue(): boolean {
    return this.model.connected && this.selectedTodoItems().some((todo: TodoWorkspaceItem) =>
      this.workspace.canMove(todo) && this.workspace.hasDueValue(todo)
    );
  }

  private selectedTodoItems(): TodoWorkspaceItem[] {
    const picked = new Set<string>(this.batchSelection.selectedIds);
    return this.visibleLeadTodos().filter((todo: TodoWorkspaceItem) => picked.has(todo.id));
  }

  private async runTodoBatchDone(done: boolean): Promise<void> {
    const targets = this.selectedTodoItems().filter((todo: TodoWorkspaceItem) => this.completionShown(todo) !== done);
    if (!targets.length || this.batchBusy) return;
    this.batchBusy = true;
    let updated = 0;
    try {
      for (const todo of targets) {
        const ok = await this.workspace.setDone(todo, done, true);
        if (ok) updated++;
      }
      if (updated > 0) {
        Haptics.success();
        toastCenter.success(tr('batch_toast_todos_updated').replace('{count}', String(updated)));
        this.batchSelection = exitBatchSelection();
        this.batchRescheduleOpen = false;
        this.shiftHeld = false;
        if (this.workspace.hasDueBuckets() && this.pageAvailable && this.visible) {
          void this.workspace.refresh().catch(() => undefined);
        }
      }
    } finally {
      this.batchBusy = false;
    }
  }

  private todoMatchesDueTarget(todo: TodoWorkspaceItem, target: BatchTodoDueTarget): boolean {
    if (target.clear) return !todo.dueAt && !todo.dueDate;
    if (target.at) return !!todo.dueAt && Date.parse(todo.dueAt) === Date.parse(target.at);
    return !todo.dueAt && todo.dueDate === target.day;
  }

  private async applyTodoBatchDueTargets(
    targets: readonly TodoWorkspaceItem[],
    resolveTarget: (todo: TodoWorkspaceItem) => BatchTodoDueTarget,
    isClear: boolean
  ): Promise<void> {
    if (!targets.length || this.batchBusy) return;
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const manager = this.workspace.ownerManagerId();
    const planned: TodoReschedulePlanEntry[] = [];
    for (const todo of targets) {
      const target = resolveTarget(todo);
      if (!this.todoMatchesDueTarget(todo, target)) {
        const planEntry: TodoReschedulePlanEntry = {
          id: todo.id,
          manager: todo.manager || manager,
          target
        };
        planned.push(planEntry);
      }
    }
    if (!planned.length) {
      this.batchRescheduleOpen = false;
      this.batchSelection = exitBatchSelection();
      this.shiftHeld = false;
      return;
    }

    this.batchBusy = true;
    const applied: TodoRescheduleUndoEntry[] = [];
    const failedIds: string[] = [];
    let lastError = '';
    try {
      for (const entry of planned) {
        if (!this.pageAvailable || !this.model.owns(generation, scope)) return;
        const live = this.workspace.findLiveItem(entry.id, entry.manager);
        if (!live) {
          failedIds.push(entry.id);
          lastError = 'todo_gone';
          continue;
        }
        const previous: TodoCalendarDue = {
          at: live.dueAt,
          day: live.dueDate,
          clear: !live.dueAt && !live.dueDate
        };
        const ok = await this.workspace.reschedule(live, {
          at: entry.target.at,
          day: entry.target.day,
          clear: entry.target.clear
        });
        if (!this.pageAvailable || !this.model.owns(generation, scope)) return;
        if (ok) {
          applied.push({
            id: entry.id,
            manager: entry.manager,
            previous
          });
        } else {
          failedIds.push(entry.id);
          if (this.workspace.error) lastError = this.workspace.error;
        }
      }
      if (!this.pageAvailable || !this.model.owns(generation, scope)) return;
      this.batchRescheduleOpen = false;
      const summary = summarizeBatchExecution(applied.length, failedIds.length);
      if (summary.kind === 'all_succeeded') {
        Haptics.success();
        const msg = (isClear ? tr('todo_batch_rescheduled_cleared_toast') : tr('batch_toast_todos_rescheduled'))
          .replace('{count}', String(summary.succeeded));
        const undoSnapshot = applied.slice();
        toastCenter.success(msg, tr('ks_undo'), () => {
          void this.undoTodoBatchReschedule(undoSnapshot, generation, scope);
        });
        this.batchSelection = exitBatchSelection();
        this.shiftHeld = false;
        if (this.workspace.hasDueBuckets() && this.pageAvailable && this.visible) {
          void this.workspace.refresh().catch(() => undefined);
        }
      } else if (summary.kind === 'partial') {
        Haptics.warning();
        const undoSnapshot = applied.slice();
        toastCenter.error(
          tr('todo_batch_rescheduled_partial_toast')
            .replace('{done}', String(summary.succeeded))
            .replace('{total}', String(summary.total))
            .replace('{failed}', String(summary.failed)),
          tr('ks_undo'),
          () => {
            void this.undoTodoBatchReschedule(undoSnapshot, generation, scope);
          }
        );
        this.batchSelection = selectAllBatchItems(failedIds);
        this.shiftHeld = false;
        if (this.workspace.hasDueBuckets() && this.pageAvailable && this.visible) {
          void this.workspace.refresh().catch(() => undefined);
        }
      } else if (summary.kind === 'all_failed') {
        Haptics.warning();
        const detail = lastError ? trError(lastError) : '';
        toastCenter.error(detail && detail !== tr('failed') ? detail : tr('todo_batch_rescheduled_failed_toast'));
      }
    } finally {
      this.batchBusy = false;
    }
  }

  private async undoTodoBatchReschedule(
    entries: readonly TodoRescheduleUndoEntry[],
    generation: number,
    scope: string
  ): Promise<void> {
    if (!entries.length || this.batchBusy || !this.pageAvailable || !this.model.owns(generation, scope)) return;
    this.batchBusy = true;
    let restored = 0;
    try {
      for (const entry of entries) {
        if (!this.pageAvailable || !this.model.owns(generation, scope)) break;
        const ok = await this.workspace.rescheduleById(entry.id, entry.manager, entry.previous, true);
        if (ok) restored++;
      }
      if (restored > 0 && this.pageAvailable && this.model.owns(generation, scope) &&
        this.workspace.hasDueBuckets() && this.visible) {
        Haptics.selection();
        void this.workspace.refresh().catch(() => undefined);
      } else if (restored > 0) {
        Haptics.selection();
      }
    } finally {
      this.batchBusy = false;
    }
  }

  private async runTodoBatchReschedule(preset: TodoReschedulePreset): Promise<void> {
    const targets = this.selectedTodoItems().filter((todo: TodoWorkspaceItem) => this.workspace.canMove(todo));
    await this.applyTodoBatchDueTargets(
      targets,
      (todo: TodoWorkspaceItem): BatchTodoDueTarget => computeTodoRescheduleDueForItem(preset, todo.dueAt),
      false
    );
  }

  private async runTodoBatchRescheduleDate(value: Date): Promise<void> {
    const targets = this.selectedTodoItems().filter((todo: TodoWorkspaceItem) => this.workspace.canMove(todo));
    await this.applyTodoBatchDueTargets(
      targets,
      (todo: TodoWorkspaceItem): BatchTodoDueTarget => computeTodoRescheduleForDate(value, todo.dueAt),
      false
    );
  }

  private async runTodoBatchClearDue(): Promise<void> {
    const targets = this.selectedTodoItems().filter((todo: TodoWorkspaceItem) =>
      this.workspace.canMove(todo) && this.workspace.hasDueValue(todo)
    );
    await this.applyTodoBatchDueTargets(
      targets,
      (_todo: TodoWorkspaceItem): BatchTodoDueTarget => computeTodoClearDue(),
      true
    );
  }

  private openTodoBatchDatePicker(): void {
    if (this.batchBusy) return;
    Haptics.tap();
    const current = new Date(this.clock);
    this.getUIContext().showDatePickerDialog({
      selected: current,
      start: new Date(1900, 0, 1),
      end: new Date(2100, 11, 31),
      onDateAccept: (value: Date): void => {
        void this.runTodoBatchRescheduleDate(value);
      }
    });
  }

  private confirmTodoBatchDelete(): void {
    const targets = this.selectedTodoItems().filter((todo: TodoWorkspaceItem) => this.workspace.canDelete(todo));
    if (!targets.length || this.batchBusy) return;
    this.batchRescheduleOpen = false;
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const manager = this.workspace.ownerManagerId();
    const targetRefs: TodoBatchTargetRef[] = targets.map((todo: TodoWorkspaceItem): TodoBatchTargetRef => ({
      id: todo.id,
      manager: todo.manager || manager
    }));
    this.getUIContext().showAlertDialog({
      title: tr('todo_batch_delete_confirm_title').replace('{count}', String(targets.length)),
      message: tr('todo_batch_delete_confirm_message'),
      autoCancel: true,
      alignment: DialogAlignment.Center,
      primaryButton: {
        value: tr('cancel'),
        action: () => {}
      },
      secondaryButton: {
        value: tr('delete'),
        fontColor: Colors.danger,
        action: () => {
          if (!this.pageAvailable || !this.model.owns(generation, scope)) return;
          const liveTargets: TodoWorkspaceItem[] = [];
          for (const ref of targetRefs) {
            const live = this.workspace.findLiveItem(ref.id, ref.manager);
            if (live && this.workspace.canDelete(live)) {
              liveTargets.push(live);
            }
          }
          if (!liveTargets.length) return;
          this.stageTodoBatchDelete(liveTargets, generation, scope);
        }
      }
    });
  }

  private stageTodoBatchDelete(targets: readonly TodoWorkspaceItem[], generation: number, scope: string): void {
    if (!targets.length || !this.pageAvailable || !this.model.owns(generation, scope)) return;
    if (this.batchDeleteTimer !== -1 && this.batchDeletePendingItems.length > 0) {
      const prior = this.batchDeletePendingItems.slice();
      const priorOwner = this.batchDeleteOwner;
      this.cancelBatchDeleteTimer(false, true);
      if (priorOwner && TodoWorkspace.ownsDetachedOwner(priorOwner)) {
        void this.executeCommittedBatchDelete(prior, priorOwner.rootGeneration, priorOwner.rootScope);
      } else {
        this.workspace.releaseBatchDelete(prior);
      }
    }
    this.batchSelection = exitBatchSelection();
    this.batchRescheduleOpen = false;
    this.shiftHeld = false;

    const owner = this.workspace.captureBatchOwner();
    if (!owner) return;
    const batch = targets.slice();
    this.batchDeletePendingItems = batch;
    this.batchDeleteOwner = owner;
    this.workspace.holdBatchDelete(batch);
    Haptics.warning();
    toastCenter.success(
      tr('todo_batch_deleted_toast').replace('{count}', String(batch.length)),
      tr('ks_undo'),
      () => {
        if (this.batchDeletePendingItems === batch) {
          this.cancelBatchDeleteTimer(true, false);
        } else {
          this.workspace.releaseBatchDelete(batch);
        }
        this.batchDeleteToastId = 0;
        Haptics.selection();
      }
    );
    this.batchDeleteToastId = toastCenter.current?.id || 0;
    this.batchDeleteTimer = setTimeout(() => {
      this.batchDeleteTimer = -1;
      if (this.batchDeletePendingItems === batch) {
        this.batchDeletePendingItems = [];
        this.batchDeleteOwner = undefined;
        this.batchDeleteToastId = 0;
        if (this.pageAvailable && this.model.owns(generation, scope)) {
          void this.executeCommittedBatchDelete(batch, generation, scope);
        } else {
          this.workspace.releaseBatchDelete(batch);
        }
      }
    }, 5200);
  }

  private reportBatchDeleteOutcome(deleted: number, failed: number, lastError: string, aborted: boolean): void {
    const summary = summarizeBatchExecution(deleted, failed);
    if (summary.kind === 'partial') {
      Haptics.warning();
      toastCenter.error(
        tr('todo_batch_delete_partial_toast')
          .replace('{done}', String(summary.succeeded))
          .replace('{total}', String(summary.total))
          .replace('{failed}', String(summary.failed))
      );
      if (this.pageAvailable && this.workspace.hasDueBuckets() && this.visible) {
        void this.workspace.refresh().catch(() => undefined);
      }
    } else if (summary.kind === 'all_failed' && !aborted) {
      Haptics.warning();
      const detail = lastError ? trError(lastError) : '';
      toastCenter.error(detail && detail !== tr('failed')
        ? detail
        : tr('todo_batch_delete_failed_toast').replace('{count}', String(summary.failed)));
    } else if (summary.kind === 'all_succeeded' && this.pageAvailable && this.workspace.hasDueBuckets() && this.visible) {
      void this.workspace.refresh().catch(() => undefined);
    }
  }

  private async executeCommittedBatchDelete(
    targets: readonly TodoWorkspaceItem[],
    generation: number,
    scope: string
  ): Promise<void> {
    if (!targets.length) return;
    if (!this.pageAvailable || !this.model.owns(generation, scope)) {
      this.workspace.releaseBatchDelete(targets);
      return;
    }
    const result = await this.workspace.commitBatchDelete(targets);
    if (!this.pageAvailable || !this.model.owns(generation, scope)) return;
    this.reportBatchDeleteOutcome(result.deleted, result.failed, result.lastError, result.aborted);
  }

  private handleTodoBatchAction(actionId: string): void {
    if (actionId === 'complete') {
      this.batchRescheduleOpen = false;
      void this.runTodoBatchDone(true);
    } else if (actionId === 'reopen') {
      this.batchRescheduleOpen = false;
      void this.runTodoBatchDone(false);
    } else if (actionId === 'reschedule') {
      this.batchRescheduleOpen = !this.batchRescheduleOpen;
    } else if (actionId === 'delete') {
      this.confirmTodoBatchDelete();
    } else if (actionId === 'handoff') {
      const picked = this.selectedTodoItems().filter((todo: TodoWorkspaceItem) => !this.completionShown(todo));
      this.batchRescheduleOpen = false;
      if (picked.length === 1) {
        this.batchSelection = exitBatchSelection();
        this.shiftHeld = false;
        void this.handOffTodo(picked[0], true);
      } else if (picked.length > 1 && !this.workspace.usesPersonalTodos()) {
        const snippets = picked.map((todo: TodoWorkspaceItem) => formatCrossPaneComposerSnippet({
          kind: 'todo_item',
          id: todo.id,
          title: todo.title,
          status: this.workspace.state(todo),
          dueLabel: Number.isFinite(todo.due) ? this.dueTitle(todo) : undefined,
          notes: todo.notes || undefined,
          manager: todo.manager
        }));
        this.batchSelection = exitBatchSelection();
        this.shiftHeld = false;
        Haptics.success();
        this.onBatchHandoffPrompt(snippets.join('\n\n'), picked.length);
      }
    }
  }

  private todoSectionKey(section: BoundTodoSection): string {
    const selectedInSection = this.batchSelection.active
      ? section.rows.filter((b: BoundRow<TodoWorkspaceGroup>) => isBatchItemSelected(this.batchSelection, b.value.lead.id)).length
      : 0;
    const focusId = this.focusedTodoId();
    const hasFocus = !!focusId && section.rows.some((b: BoundRow<TodoWorkspaceGroup>) => b.value.lead.id === focusId);
    return section.key + ':' + (this.batchSelection.active ? 's' : 'n') + ':' + String(selectedInSection) + ':' + (hasFocus ? focusId : '0');
  }

  @Monitor('keyboardSeq')
  onTodoKeyboardCommand(): void {
    if (!this.visible || !this.list || !this.keyboardCommand) return;
    const rows = this.visibleLeadTodos();
    if (this.keyboardCommand === 'next' && rows.length > 0) {
      this.focusedRowIndex = (this.focusedRowIndex + 1) % rows.length;
      Haptics.tick();
    } else if (this.keyboardCommand === 'prev' && rows.length > 0) {
      this.focusedRowIndex = this.focusedRowIndex <= 0 ? rows.length - 1 : this.focusedRowIndex - 1;
      Haptics.tick();
    } else if (this.keyboardCommand === 'done' && this.focusedRowIndex >= 0 && rows[this.focusedRowIndex]) {
      this.setRowDone(rows[this.focusedRowIndex]);
    } else if (this.keyboardCommand === 'primary' && this.focusedRowIndex >= 0 && rows[this.focusedRowIndex]) {
      Haptics.selection();
      this.onOpenResource(this.workspace.todoResource(rows[this.focusedRowIndex]));
    } else if (this.keyboardCommand === 'select_all' && rows.length > 0) {
      Haptics.selection();
      this.batchSelection = selectAllBatchItems(this.visibleTodoIds());
    } else if (this.keyboardCommand === 'search') {
      try { this.getUIContext().getFocusController().requestFocus('todos.search'); } catch (_) {}
    } else if (this.keyboardCommand === 'escape' && this.batchSelection.active) {
      this.batchSelection = exitBatchSelection();
      this.batchRescheduleOpen = false;
      this.shiftHeld = false;
    }
  }

  private handleTodoListKey(event: KeyEvent): void {
    if (event.keyCode === KeyCode.KEYCODE_SHIFT_LEFT || event.keyCode === KeyCode.KEYCODE_SHIFT_RIGHT) {
      this.shiftHeld = event.type === KeyType.Down;
      return;
    }
    if (event.type !== KeyType.Down) return;
    let ctrlOrMeta = event.metaKey > 0;
    if (!ctrlOrMeta) {
      try {
        ctrlOrMeta = event.getModifierKeyState ? (event.getModifierKeyState(['Ctrl']) === true) : false;
      } catch (_) {
        ctrlOrMeta = false;
      }
    }
    if (ctrlOrMeta && event.keyCode === KeyCode.KEYCODE_A && !this.env.hasActiveTextInput && !this.searchInputFocused) {
      this.batchSelection = selectAllBatchItems(this.visibleTodoIds());
      Haptics.selection();
      event.stopPropagation();
    } else if (event.keyCode === KeyCode.KEYCODE_ESCAPE && this.batchSelection.active) {
      this.batchSelection = exitBatchSelection();
      this.batchRescheduleOpen = false;
      this.shiftHeld = false;
      event.stopPropagation();
    }
  }

  @Builder batchRescheduleStrip() {
    if (this.batchSelection.active && this.batchRescheduleOpen) {
      Flex({
        wrap: FlexWrap.Wrap,
        justifyContent: FlexAlign.Center,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
        Button(tr('batch_reschedule_today'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.sheetControl)
          .fontColor(Colors.ink)
          .enabled(!this.batchBusy)
          .onClick(() => { void this.runTodoBatchReschedule('today'); })
          .id('todos.batch.reschedule.today')
        Button(tr('batch_reschedule_tomorrow'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.sheetControl)
          .fontColor(Colors.ink)
          .enabled(!this.batchBusy)
          .onClick(() => { void this.runTodoBatchReschedule('tomorrow'); })
          .id('todos.batch.reschedule.tomorrow')
        Button(tr('batch_reschedule_next_week'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.sheetControl)
          .fontColor(Colors.ink)
          .enabled(!this.batchBusy)
          .onClick(() => { void this.runTodoBatchReschedule('next_week'); })
          .id('todos.batch.reschedule.next_week')
        Button(tr('batch_reschedule_pick_date'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.sheetControl)
          .fontColor(Colors.link)
          .enabled(!this.batchBusy)
          .onClick(() => { this.openTodoBatchDatePicker(); })
          .id('todos.batch.reschedule.pick_date')
        Button(tr('batch_reschedule_no_date'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .backgroundColor(Colors.sheetControl)
          .fontColor(this.todoCanClearDue() && !this.batchBusy ? Colors.ink : Colors.tertiary)
          .enabled(!this.batchBusy && this.todoCanClearDue())
          .onClick(() => { void this.runTodoBatchClearDue(); })
          .id('todos.batch.reschedule.no_date')
      }
      .constraintSize({ maxWidth: 640 })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
      .backgroundColor(Colors.elevatedGlass)
      .backgroundBlurStyle(BlurStyle.COMPONENT_THICK)
      .borderRadius(Tokens.radiusPanel)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.floatingBorder(nativeEnvironment.dark), radius: Tokens.radiusPanel })
      .shadow(PhoneStyle.floatingElevation(nativeEnvironment.dark))
      .id('todos.batch.reschedule.strip')
    }
  }

  @Builder rowMenu(todo:TodoWorkspaceItem) {
    Menu() {
      if (this.hubMode()) MenuItem({ content: tr('open') }).onClick(() => this.onOpenResource(this.workspace.todoResource(todo)))
      else {
        MenuItem({content:tr(this.completionShown(todo) ? 'reopen' : 'todo_complete')}).enabled(this.model.connected && !this.workspace.saving)
          .onClick(() => this.setRowDone(todo))
        MenuItem({content:tr('edit')}).onClick(() => this.workspace.beginEdit(todo))
      }
      MenuItem({ content: tr('batch_select_row') })
        .onClick(() => {
          Haptics.selection();
          if (!this.batchSelection.active) this.batchSelection = enterBatchSelection(todo.id);
          else this.toggleTodoSelected(todo.id);
        })
        .id('todos.ctx.select')
    }
  }
  @Builder metadata(todo:TodoWorkspaceItem, overdueBucket:boolean=false) {
    if (Number.isFinite(todo.due) || !!todo.priority) Row({space:6}) {
      if (Number.isFinite(todo.due)) {
        SymbolGlyph(Symbols.calendar).fontSize('12vp').fontColor([isTodoItemOverdue(todo.dueBy, todo.isDone(), this.clock, overdueBucket) ? Colors.danger : Colors.secondary])
        Text(this.dueTitle(todo)).fontSize(Tokens.typeSize('label', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontFeature(Tokens.tabularNumerals)
          .fontColor(isTodoItemOverdue(todo.dueBy, todo.isDone(), this.clock, overdueBucket) ? Colors.danger : Colors.secondary)
      }
      if (todo.priority) Text(tr(['low','medium','high'].includes(todo.priority) ? todo.priority : 'flow_todo_priority') +
        (!['low','medium','high'].includes(todo.priority) ? ' · ' + todo.priority : ''))
        .fontSize(Tokens.typeSize('label', this.listCompact())).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(todo.priority === 'high' ? Colors.needs : Colors.secondary).padding({left:5,right:5,top:1,bottom:1}).backgroundColor(Colors.control).borderRadius(Tokens.radiusBadge)
    }.width('100%')
  }
  private since(todo:TodoWorkspaceItem):string {
    return phoneWhenText(todo.updatedAt || todo.createdAt, this.clock, this.dateLocale());
  }
  private phoneMeasure(regular:number, largest:number):number {
    return PhoneStyle.formSize(regular,largest,nativeEnvironment.fontScale);
  }
  private phonePlanDue(todo:TodoWorkspaceItem):string {
    const date=phoneTodoPlanDate(todo.due,this.clock,this.dateLocale(),Number.isFinite(Date.parse(todo.dueAt)));
    return tr(!todo.isDone() && todo.dueBy<this.clock ? 'phone_todo_was_due' : 'phone_todo_due_on').replace('{date}',date);
  }
  private activeReminder(todo:TodoWorkspaceItem):number {
    const record=todo.data();
    return !todo.isDone() && !Wire.text(record,'reminded_at') ? Date.parse(Wire.text(record,'remind_at')) : Number.NaN;
  }
  @Builder phonePlan(binding:BoundRow<TodoWorkspaceGroup>, overdueBucket:boolean=false) {
    if (Number.isFinite(binding.value.lead.due) || (!binding.value.lead.isDone() && binding.value.lead.priority==='high') || Number.isFinite(this.activeReminder(binding.value.lead))) {
      Row({space:6}) {
        if (!binding.value.lead.isDone() && binding.value.lead.priority==='high') SymbolGlyph($r('sys.symbol.flag_fill'))
          .fontSize(Tokens.cappedFontVp('caption', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.needs]).accessibilityText(tr('phone_todo_high_priority'))
        if (Number.isFinite(binding.value.lead.due)) Row({space:4}) {
          SymbolGlyph(Symbols.calendar).fontSize(Tokens.cappedFontVp('caption', nativeEnvironment.fontScale, this.listCompact())).width(this.phoneMeasure(16,23.3))
            .fontColor([isTodoItemOverdue(binding.value.lead.dueBy, binding.value.lead.isDone(), this.clock, overdueBucket) ? Colors.danger : Colors.secondary]).accessibilityLevel('no')
          Text(this.phonePlanDue(binding.value.lead)).fontSize(Tokens.typeSize('caption', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontFeature(Tokens.tabularNumerals)
            .lineHeight(this.phoneMeasure(15.7,23.4)+'vp')
            .letterSpacing(this.phoneMeasure(0,-0.29)+'vp')
            .fontColor(isTodoItemOverdue(binding.value.lead.dueBy, binding.value.lead.isDone(), this.clock, overdueBucket) ? Colors.danger : Colors.secondary).maxLines(2).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
        }.alignItems(VerticalAlign.Top).layoutWeight(1)
        if (Number.isFinite(this.activeReminder(binding.value.lead))) SymbolGlyph($r('sys.symbol.bell')).fontSize(Tokens.cappedFontVp('caption', nativeEnvironment.fontScale, this.listCompact()))
          .fontColor([Colors.secondary]).accessibilityText(tr('phone_todo_remind_at').replace('{date}',phoneTodoPlanDate(this.activeReminder(binding.value.lead),this.clock,this.dateLocale(),true)))
      }.width('100%').alignItems(VerticalAlign.Top)
    }
  }
  private phoneStateInk(state:string):ResourceColor {
    if (state==='needs_you') return Colors.needs;
    if (state==='working' || state==='waiting') return Colors.working;
    return state==='unread' ? Colors.unread : $r('app.color.project_card_secondary');
  }
  private phoneDotInk(state:string):ResourceColor {
    if (state==='needs_you') return Colors.needsMark;
    if (state==='working') return Colors.workingMark;
    return state==='unread' ? Colors.unreadMark : $r('app.color.project_card_secondary');
  }
  private phoneReviewInk(tone:string):ResourceColor {
    if (tone==='caution') return $r('app.color.persona_dock_warning');
    if (tone==='danger') return Colors.danger;
    return tone==='positive' ? Colors.positive : $r('app.color.project_card_secondary');
  }
  private phoneReviewCaption(group:TodoWorkspaceGroup):string {
    const review=group.phone, label=tr(review.reviewKey).replace('{round}',String(review.reviewRound));
    return review.reviewCount ? label+' · '+review.reviewCount : label;
  }
  private openLeadAt(binding:BoundRow<TodoWorkspaceGroup>, event:ClickEvent):void {
    if (this.phoneList && !this.hubMode() && binding.value.members.length>1) {
      const disclosure=this.windowFrame('todos.related.'+binding.value.lead.id);
      if (disclosure && event.windowX>=disclosure.left && event.windowX<disclosure.left+disclosure.width &&
        event.windowY>=disclosure.top && event.windowY<disclosure.top+disclosure.height) return;
    }
    this.openTodoAt(binding.value.lead,binding.value.phone.canFileSeen,event);
  }
  private openTodoAt(todo:TodoWorkspaceItem,hasSeen:boolean,event:ClickEvent):void {
    if (hasSeen && this.phoneList && !this.hubMode() && this.workspace.supportsSeen()) {
      const chip=this.windowFrame('todos.seen.'+todo.id);
      // The status line clips a child's hit test at its own height. Its surrounding row receives the vertical outset.
      if (chip && event.windowX>=chip.left && event.windowX<=chip.left+chip.width &&
        event.windowY>=chip.top-16 && event.windowY<=chip.top+chip.height+16) {
        this.workspace.markSeen(todo);
        return;
      }
    }
    this.onOpenResource(this.workspace.todoResource(todo));
  }
  @Builder phoneStatusWords(binding:BoundRow<TodoWorkspaceGroup>) {
    Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) } }) {
        if (binding.value.phone.urgentState==='working') {
          WorkingArcSpinner({diameter:12,tint:Colors.workingMark,surface:Color.Transparent,showCoreDot:true})
            .accessibilityText(tr('agent_task_state_working'))
        } else if (binding.value.phone.urgentState==='needs_you') {
          NeedsYouPulseDot({dotSize:7,tint:Colors.needsMark,surface:Colors.surface,bordered:false})
            .accessibilityText(tr('agent_task_state_needs_you'))
        } else {
          Stack() {
            Circle().width(7).height(7).fill(this.phoneDotInk(binding.value.phone.urgentState))
              .opacity(binding.value.phone.urgentState==='offline' ? 0.3 : ['needs_you','working','unread'].includes(binding.value.phone.urgentState) ? 1 : 0.55)
          }.width(7).height(7).clip(false)
            .accessibilityText(tr('agent_task_state_'+(binding.value.phone.urgentState || (binding.value.phone.taskState==='done' ? 'idle' : 'unknown'))))
        }
        Text(tr(binding.value.phone.statusKey)).fontSize(Tokens.typeSize('label', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label')).fontWeight(600).maxLines(1)
          .lineHeight(this.phoneMeasure(14.3,21.7)+'vp').fontColor(this.phoneStateInk(binding.value.phone.shownState)).id('todos.status.'+binding.value.lead.id)
        if (binding.value.phone.showAgentMetadata && binding.value.phone.activeAgents && this.leadMetadata(binding.value)) Text('· ' + this.leadMetadata(binding.value))
          .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(this.phoneMeasure(15.7,23.4)+'vp').fontColor(Colors.secondary).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
        if (binding.value.phone.showAgentMetadata && binding.value.phone.lead && binding.value.phone.activeAgents>1) Text('+'+String(binding.value.phone.activeAgents-1))
          .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .lineHeight(this.phoneMeasure(15.7,23.4)+'vp').fontColor(Colors.secondary).maxLines(1)
        if (binding.value.phone.reviewKey) Text(this.phoneReviewCaption(binding.value))
          .fontSize(Tokens.typeSize('badge', this.listCompact())).minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals).fontWeight(FontWeight.Medium)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
          .fontColor(this.phoneReviewInk(binding.value.phone.reviewTone))
          .padding({left:Tokens.spaceS,right:Tokens.spaceS,top:Tokens.spaceXxs+1,bottom:Tokens.spaceXxs+1})
          .backgroundColor(binding.value.phone.reviewTone==='caution' ? $r('app.color.todo_review_caution_fill') :
            binding.value.phone.reviewTone==='positive' ? $r('app.color.todo_review_positive_fill') :
              binding.value.phone.reviewTone==='danger' ? $r('app.color.todo_review_danger_fill') : $r('app.color.todo_review_neutral_fill'))
          .borderRadius(Tokens.radiusCapsule).id('todos.review.'+binding.value.lead.id)
        TodoStagePill({
          stage: binding.value.lead.stage,
          stageKind: binding.value.lead.stageKind,
          done: this.rowClosed(binding.value.lead),
          identity: 'todos.stage.' + binding.value.lead.id
        })
      }.constraintSize({maxWidth:'100%'})
  }
  @Builder seenChip(current:()=>TodoWorkspaceItem) {
    Stack() {
      Button({type:ButtonType.Normal}) {
        Row({space:4}) {
          SymbolGlyph($r('sys.symbol.checkmark_circle')).fontSize(this.phoneMeasure(13,19.5)+'vp')
            .width(this.phoneMeasure(14,21.3)).height(this.phoneMeasure(14.3,21.7)).fontColor([Colors.interfaceAccent]).accessibilityLevel('no')
          Text(tr('phone_todo_got_it')).fontSize(Tokens.typeSize('label', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
            .lineHeight(this.phoneMeasure(14.3,21.7)+'vp').fontColor(Colors.interfaceAccent).maxLines(1)
        }
      }.height(this.phoneMeasure(14.3,21.7)).padding({left:6,right:6}).clip(false).backgroundColor(Color.Transparent)
        .responseRegion({x:0,y:-16,width:'100%',height:this.phoneMeasure(14.3,21.7)+32})
        .accessibilityText(tr(current().kind==='concern' && !current().isDone() ? 'phone_todo_seen_open_a11y' : 'phone_todo_seen_check_a11y').replace('{title}',current().title))
        .enabled(!this.workspace.saving).onClick(()=>{ Haptics.success(); this.workspace.markSeen(current()); }).id('todos.seen.'+current().id)
    }.height(this.phoneMeasure(16.3,23.7)).backgroundColor(Colors.accentWell).borderRadius(Tokens.radiusCapsule).margin({top:-1,bottom:-1})
  }
  @Builder phoneRelatedLabel(count:number, parts:string[]) {
    Text() {
      Span(parts[0])
      if (parts.length>1) {
        // The system UI face uses tabular digits. The installed Noto Sans face
        // supplies proportional advances for the count without changing the words.
        Span(String(count)).fontFamily('Noto Sans')
        Span(parts.slice(1).join('{count}'))
      }
    }.fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontWeight(FontWeight.Medium)
      .fontFeature(Tokens.proportionalNumerals)
      .fontColor(Colors.secondary).maxLines(1)
  }
  @Builder phoneRowWords(binding:BoundRow<TodoWorkspaceGroup>, overdueBucket:boolean=false) {
    Column({space:4}) {
      Flex({direction:FlexDirection.Row,alignItems:ItemAlign.Baseline,space:{main:LengthMetrics.vp(5)}}) {
        Text(binding.value.lead.title).fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(600)
          .lineHeight(Tokens.typeLineHeightVp('cardTitle', nativeEnvironment.fontScale, this.listCompact())).fontColor(this.rowClosed(binding.value.lead) ? Colors.secondary : Colors.ink)
          .decoration({type:this.rowClosed(binding.value.lead) ? TextDecorationType.LineThrough : TextDecorationType.None})
          .layoutWeight(1).maxLines(nativeEnvironment.fontScale >= 1.3 ? 3 : 2).textOverflow({overflow:TextOverflow.Ellipsis})
        if (this.since(binding.value.lead)) Text(this.since(binding.value.lead))
          .fontSize(Tokens.typeSize('label', this.listCompact())).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .lineHeight(Tokens.typeLineHeightVp('label', nativeEnvironment.fontScale, this.listCompact())).fontColor(Colors.secondary).flexShrink(0).maxLines(1)
      }.width('100%')
      if (binding.value.phone.canFileSeen && this.workspace.supportsSeen()) {
        Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{cross:LengthMetrics.vp(4)}}) {
          this.phoneStatusWords(binding)
          Row() { this.seenChip(():TodoWorkspaceItem=>binding.value.lead) }.justifyContent(FlexAlign.End).padding({left:4}).flexGrow(1)
        }.width('100%')
      } else {
        Row() { this.phoneStatusWords(binding) }.width('100%')
      }
      this.phonePlan(binding, overdueBucket)
      this.todoWaitLine(binding.value.lead)
      if (this.rowLine(binding.value)) Text(this.rowLine(binding.value))
        .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
        .lineHeight(this.phoneMeasure(15.7,23.4)+'vp').fontColor(this.rowLineColor(binding.value))
        .maxLines(['notes','empty'].includes(binding.value.phone.summaryKind) ? 1 : 2).textOverflow({overflow:TextOverflow.Ellipsis})
      if (binding.value.members.length>1) Button({type:ButtonType.Normal}) {
        Row({space:4}) {
          SymbolGlyph(this.expandedGroups.includes(binding.value.key) ? Symbols.down : Symbols.expand)
            .fontSize(this.phoneMeasure(12,18)+'vp').width(this.phoneMeasure(9,13)).fontColor([Colors.secondary])
            .accessibilityLevel('no')
          this.phoneRelatedLabel(binding.value.members.length-1,tr('phone_todo_related_count').split('{count}'))
        }
      }.constraintSize({minHeight:this.phoneMeasure(44,57.7)}).padding(0).backgroundColor(Color.Transparent)
        .accessibilityText(tr('phone_todo_related_count').replace('{count}',String(binding.value.members.length-1)))
        .accessibilityDescription(tr(this.expandedGroups.includes(binding.value.key) ? 'control_expanded' : 'control_collapsed'))
        .onClick(() => this.toggleGroup(binding.value.key)).id('todos.related.'+binding.value.lead.id)
    }.alignItems(HorizontalAlign.Start).padding({top:4,bottom:4}).layoutWeight(1)
  }
  @Builder todoRow(binding:BoundRow<TodoWorkspaceGroup>, section:BoundTodoSection) {
    ListItem() {
      Column() {
        Row({space:this.phoneList && !this.hubMode() ? 12 : 7}) {
          if (this.batchSelection.active) {
            Stack() {
              Circle()
                .width(22)
                .height(22)
                .fill(isBatchItemSelected(this.batchSelection, binding.value.lead.id) ? Colors.action : Color.Transparent)
                .stroke(isBatchItemSelected(this.batchSelection, binding.value.lead.id) ? Colors.action : Colors.secondary)
                .strokeWidth(1.5)
              if (isBatchItemSelected(this.batchSelection, binding.value.lead.id)) {
                SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.onAction])
              }
            }
            .width(38)
            .height(44)
            .flexShrink(0)
            .onClick((event: ClickEvent) => this.toggleTodoSelected(binding.value.lead.id, event))
            .id('todos.row.check.' + binding.value.lead.id)
          } else if (this.hubMode()) {
            Column() {
              if (this.rowClosed(binding.value.lead)) SymbolGlyph(Symbols.check).fontSize('17vp').fontColor([Colors.positive])
              else if (binding.value.state === 'working') WorkingArcSpinner({diameter:14,tint:Colors.workingMark,surface:Color.Transparent,showCoreDot:true})
              else if (binding.value.state === 'needs_you') NeedsYouPulseDot({dotSize:9,tint:Colors.needsMark,surface:Colors.surface,bordered:false})
              else Circle().width(9).height(9).fill(binding.value.state === 'just_finished' ? Colors.positive : Colors.secondary)
            }.width(38).height(44).justifyContent(FlexAlign.Center)
          } else Button({type:ButtonType.Normal}) {
            Stack() {
              if (this.completionShown(binding.value.lead)) SymbolGlyph(Symbols.check).fontSize('13vp').fontColor([Color.White])
                .symbolEffect(new BounceSymbolEffect(EffectScope.WHOLE, EffectDirection.UP), !this.env.reduceMotion)
            }
              .width(this.phoneList ? this.phoneMeasure(22.7,28.7) : 21).aspectRatio(1).borderRadius(Tokens.radiusCapsule)
              .border({width:1.4,color:this.completionShown(binding.value.lead) ? Colors.positive : Colors.secondary,radius:Tokens.radiusCapsule})
              .backgroundColor(this.completionShown(binding.value.lead) ? Colors.positive : Color.Transparent)
              .animation(Motion.state(nativeEnvironment.reduceMotion))
          }.width(this.phoneList ? this.phoneMeasure(44,57.7) : 44).aspectRatio(1).padding(0).backgroundColor(Color.Transparent).enabled(this.model.connected && !this.workspace.saving)
            .accessibilityText(tr(this.completionShown(binding.value.lead) ? 'reopen' : 'todo_complete') + ' · ' + binding.value.lead.title)
            .onClick(() => this.setRowDone(binding.value.lead)).id('todos.toggle.'+binding.value.lead.id)
          Row({space:this.phoneList && !this.hubMode() ? this.phoneMeasure(10,12) : 7}) {
            if (this.phoneList && !this.hubMode()) this.phoneRowWords(binding, section.value.key === 'overdue')
            else Column({space:4}) {
              Row({space:5}) {
                Text(binding.value.lead.title).fontSize(Tokens.typeSize('cardTitle', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .lineHeight(Tokens.typeLineHeightVp('cardTitle', nativeEnvironment.fontScale, this.listCompact())).fontWeight(FontWeight.Medium).layoutWeight(1)
                  .fontColor(this.rowClosed(binding.value.lead) ? Colors.secondary : Colors.ink)
                  .decoration({type:this.rowClosed(binding.value.lead) ? TextDecorationType.LineThrough : TextDecorationType.None}).maxLines(nativeEnvironment.fontScale >= 1.3 ? 3 : 2)
                if (nativeEnvironment.fontScale<1.5 && this.since(binding.value.lead))
                  Text(this.since(binding.value.lead)).fontSize(Tokens.typeSize('badge', this.listCompact()))
                    .minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
              }.width('100%').alignItems(VerticalAlign.Top)
              if (!this.hubMode()) Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(4),cross:LengthMetrics.vp(2)}}) {
                if (binding.value.phone.urgentState === 'working') {
                  WorkingArcSpinner({diameter:11,tint:Colors.workingMark,surface:Color.Transparent,showCoreDot:true})
                    .accessibilityText(tr('working'))
                } else if (binding.value.phone.urgentState === 'needs_you') {
                  NeedsYouPulseDot({dotSize:6,tint:Colors.needsMark,surface:Colors.surface,bordered:false})
                    .accessibilityText(tr('needs_you'))
                } else {
                  Circle().width(6).height(6).fill(Colors.secondary)
                    .accessibilityText(tr(binding.value.phone.urgentState || (binding.value.state === 'done' ? 'idle' : 'unknown')))
                }
                Text(this.rowStatus(binding.value)).fontSize(Tokens.typeSize('label', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(binding.value.lead.startError ? Colors.secondary : binding.value.state==='needs_you' ? Colors.needs : Colors.secondary)
                if (binding.value.phone.activeAgents) Text(this.leadMetadata(binding.value))
                  .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
                  .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
                if (binding.value.phone.lead && binding.value.phone.activeAgents > 1) Text('+' + String(binding.value.phone.activeAgents-1))
                  .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
              }.width('100%')
              this.metadata(binding.value.lead, section.value.key === 'overdue')
              this.todoWaitLine(binding.value.lead)
              if (this.rowLine(binding.value)) Text(this.rowLine(binding.value))
                .fontSize(Tokens.typeSize(this.hubMode() ? 'secondary' : 'caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale(this.hubMode() ? 'secondary' : 'caption'))
                .maxFontScale(Tokens.typeMaxScale(this.hubMode() ? 'secondary' : 'caption'))
                .fontColor(this.rowLineColor(binding.value)).maxLines(!this.hubMode() && ['notes','empty'].includes(binding.value.phone.summaryKind) ? 1 : 2)
                .textOverflow({overflow:TextOverflow.Ellipsis})
            }.alignItems(HorizontalAlign.Start).layoutWeight(1)
            SymbolGlyph(Symbols.expand).fontSize((this.phoneList && !this.hubMode() ? this.phoneMeasure(12,16) : 12)+'vp').fontColor([Colors.secondary])
              .width(this.phoneList && !this.hubMode() ? this.phoneMeasure(12,16) : undefined)
          }.layoutWeight(1).constraintSize({minHeight:44}).accessibilityGroup(!(this.phoneList && !this.hubMode() &&
            (binding.value.members.length>1 || binding.value.phone.canFileSeen && this.workspace.supportsSeen())))
            .onClick((event:ClickEvent) => {
              if (this.batchSelection.active) {
                this.toggleTodoSelected(binding.value.lead.id, event);
                return;
              }
              this.openLeadAt(binding,event);
            })
            .bindContextMenu(this.rowMenu(binding.value.lead),ResponseType.LongPress).id('todos.open.'+binding.value.lead.id)
        }.width('100%').alignItems(this.phoneList && !this.hubMode() ? VerticalAlign.Top : VerticalAlign.Center)
          .padding(this.phoneList && !this.hubMode() ? {left:20,right:20,top:15,bottom:15} : {left:8,right:14,top:10,bottom:10})
        if (binding.value.members.length > 1) {
          if (!this.phoneList || this.hubMode()) {
            Divider().strokeWidth(0.5).color(Colors.divider).margin({left:54})
            Row({space:6}) {
              SymbolGlyph(this.expandedGroups.includes(binding.value.key) ? Symbols.down : Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
              Text(tr('todo_related') + ' · ' + String(binding.value.members.length-1)).fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.link)
            }.constraintSize({minHeight:42}).width('100%').padding({left:57}).accessibilityGroup(true).onClick(() => this.toggleGroup(binding.value.key))
              .id('todos.related.'+binding.value.lead.id)
          }
          if (this.expandedGroups.includes(binding.value.key)) ForEach(binding.value.related(),(todo:TodoWorkspaceItem) => {
            Row({space:8}) {
              Text(todo.title).fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.ink).layoutWeight(1).maxLines(2)
              if (this.phoneList && !this.hubMode() && this.workspace.showsSeenOnMember(todo)) this.seenChip(():TodoWorkspaceItem=>this.workspace.items.find((item:TodoWorkspaceItem):boolean=>item.id===todo.id && item.manager===todo.manager) || todo)
              SymbolGlyph(Symbols.expand).fontSize('12vp').fontColor([Colors.secondary])
            }.constraintSize({minHeight:44}).width('100%').padding({left:57,right:this.phoneList && !this.hubMode() ? 20 : 14})
              .accessibilityGroup(!(this.phoneList && !this.hubMode() && this.workspace.showsSeenOnMember(todo)))
              .onClick((event:ClickEvent) => this.openTodoAt(todo,this.workspace.showsSeenOnMember(todo),event)).id('todos.member.'+todo.id)
          },(todo:TodoWorkspaceItem) => todo.id + ':' + todo.title)
        }
        if (this.todoColumns() === 1 && this.phoneList && !this.hubMode() && section.rows[section.rows.length-1]!==binding) Divider().strokeWidth(0.5).color(Colors.divider).margin({left:20})
      }.width('100%').backgroundColor(
        isBatchItemSelected(this.batchSelection, binding.value.lead.id)
          ? Colors.selection
          : this.focusedTodoId() === binding.value.lead.id
            ? Colors.needsWash
            : Colors.surface
      ).borderRadius(this.todoColumns() === 1 && this.phoneList && !this.hubMode() ?
        {topLeft:section.rows[0]===binding ? PhoneStyle.cardRadius : 0,topRight:section.rows[0]===binding ? PhoneStyle.cardRadius : 0,
          bottomLeft:section.rows[section.rows.length-1]===binding ? PhoneStyle.cardRadius : 0,bottomRight:section.rows[section.rows.length-1]===binding ? PhoneStyle.cardRadius : 0} : PhoneStyle.cardRadius)
        .border(
          isBatchItemSelected(this.batchSelection, binding.value.lead.id) || this.focusedTodoId() === binding.value.lead.id
            ? { width: 1.5, color: Colors.link, radius: PhoneStyle.cardRadius }
            : this.todoColumns() === 1 && this.phoneList && !this.hubMode() ?
              {width:{left:PhoneStyle.surfaceEdgeWidth(0.5),right:PhoneStyle.surfaceEdgeWidth(0.5),
                top:section.rows[0]===binding ? PhoneStyle.surfaceEdgeWidth(0.5) : 0,
                bottom:section.rows[section.rows.length-1]===binding ? PhoneStyle.surfaceEdgeWidth(0.5) : 0},
                color:PhoneStyle.cardBorder(nativeEnvironment.dark)} :
              {width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(nativeEnvironment.dark),radius:PhoneStyle.cardRadius}
        )
        .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark))
    }.draggable(!this.batchSelection.active)
      .onDragStart((event: DragEvent): DragItemInfo => this.startTodoRowDrag(event, binding.value.lead))
      .swipeAction(!this.hubMode() && !this.batchSelection.active ? {
      start: {
        builder: () => this.todoSwipeStart(binding.value.lead),
        actionAreaDistance: 56,
        onEnterActionArea: () => Haptics.selection(),
        onAction: () => { if (this.model.connected && !this.workspace.saving) this.setRowDone(binding.value.lead); }
      },
      end: {
        builder: () => this.todoSwipeEnd(binding.value.lead),
        actionAreaDistance: 56,
        onEnterActionArea: () => Haptics.selection(),
        onAction: () => {
          if (!this.model.connected || this.workspace.saving) return;
          if (this.completionShown(binding.value.lead)) { Haptics.tap(); this.confirmListDelete(binding.value.lead); }
          else { Haptics.tap(); void this.handOffTodo(binding.value.lead, true); }
        }
      },
      edgeEffect: SwipeEdgeEffect.Spring
    } : undefined).id('todo.'+binding.value.lead.manager+'.'+binding.value.lead.id)
  }
  private sectionOpen(section:TodoWorkspaceSection):boolean {
    if (this.hubMode()) return !this.foldable(section) || !!this.workspace.search.trim() || this.workspace.hubUnfolded.includes(section.key);
    if (!this.foldable(section) || this.workspace.search.trim()) return true;
    return section.key==='shelved' ? this.showShelved : this.showDone || this.workspace.statusFilter==='done';
  }
  private foldable(section: TodoWorkspaceSection): boolean {
    if (!this.hubMode()) return (this.workspace.effectiveGroup()==='status' || this.dueMode()) && (section.key==='done' || section.key==='shelved');
    return section.key === 'someday' || section.key === TODO_HUB_SECTIONS[1] || (section.key === 'done' && this.workspace.hubChoice !== 'done');
  }
  private sectionCount(binding: BoundTodoSection): number {
    if (this.dueMode() && binding.value.displayCount >= 0) return binding.value.displayCount;
    if (this.hubMode() && binding.value.key === 'needs_you') return this.workspace.hubCounts?.needsYou || 0;
    return binding.rows.reduce((n: number, r: BoundRow<TodoWorkspaceGroup>) => n + r.value.members.length, 0);
  }
  private sectionTint(key:string):ResourceColor {
    if (key==='overdue') return Colors.danger;
    if (key==='needs_you') return Colors.needs;
    if (key==='working' || key==='waiting') return Colors.working;
    if (key==='just_done' || key==='just_finished' || key==='check') return Colors.unread;
    return key==='pr' ? Colors.link : Colors.secondary;
  }
  @Builder sectionHeader(binding:BoundTodoSection) {
    if (!this.hubMode() || !this.workspace.hubCalm()) Row({space:6}) {
      Text(this.sectionTitle(binding.value))
        .fontSize(Tokens.typeSize('sectionHeader', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('sectionHeader'))
        .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
        .fontWeight(600)
        .fontColor(binding.value.key === 'overdue' ? Colors.danger : (this.phoneList && !this.hubMode() ? Colors.secondary : Colors.ink))
      Text(String(this.sectionCount(binding)))
        .fontSize(Tokens.typeSize('caption', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(this.sectionTint(binding.value.key)).padding({left:this.phoneList && !this.hubMode() ? 5 : 0,right:this.phoneList && !this.hubMode() ? 5 : 0})
        .backgroundColor(this.phoneList && !this.hubMode() ? Colors.control : Color.Transparent).borderRadius(Tokens.radiusBadge)
      Blank().layoutWeight(1)
      if (this.foldable(binding.value)) SymbolGlyph(this.sectionOpen(binding.value) ? Symbols.down : Symbols.expand)
        .fontSize(Tokens.cappedFontVp('label', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.secondary])
    }.width('100%').constraintSize({minHeight:this.phoneList && !this.hubMode() ? this.phoneMeasure(38.3,45.7) : 40}).padding({left:this.phoneList && !this.hubMode() ? 20 : 5,right:this.phoneList && !this.hubMode() ? 20 : (this.workspace.effectiveGroup() === 'direction' ? 14 : 8)}).accessibilityGroup(true)
      .onClick(() => {
        if (!this.foldable(binding.value)) return;
        Haptics.tap();
        Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => {
          if (this.hubMode()) this.workspace.toggleHubFold(binding.value.key);
          else if (binding.value.key==='shelved') this.showShelved=!this.showShelved;
          else this.showDone = !this.showDone;
        });
      })
      .id('todos.section.'+binding.value.key)
  }
  @Builder hubChoiceBar() {
    EdgeFadeScroller({ fadeColor: Colors.grouped, identity: 'todos.hub.choices' }) {
      Row({ space: 5 }) {
        ForEach(this.workspace.hubCounts?.choices(this.workspace.hubChoice) || [], (key: string) => {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: 5 }) {
              Text(tr(todoHubLabel(key)))
                .fontSize(Tokens.typeSize('secondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(this.workspace.hubChoice === key ? Colors.onAction : Colors.ink)
              if (['needs_you','in_progress','todo'].includes(key) && this.workspace.hubCounts?.choiceCount(key))
                Text(String(this.workspace.hubCounts?.choiceCount(key) || 0))
                  .fontSize(Tokens.typeSize('label', this.listCompact()))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontWeight(FontWeight.Bold)
                  .fontColor(this.workspace.hubChoice === key ? Colors.onAction : key === 'needs_you' ? Colors.needs : Colors.secondary)
            }
          }.constraintSize({ minHeight: 34 }).padding({ left: 10, right: 10 }).backgroundColor(this.workspace.hubChoice === key ? Colors.action : Colors.surface)
            .responseRegion({ x: 0, y: -5, width: '100%', height: Tokens.controlBar })
            .animation(Motion.state(nativeEnvironment.reduceMotion))
            .accessibilitySelected(this.workspace.hubChoice === key).onClick(() => {
              Haptics.selection();
              Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => { this.workspace.setHubChoice(key); });
            }).id('todos.hub.choice.' + key)
        }, (key: string) => key + '/' + String(this.workspace.hubCounts?.choiceCount(key) || 0))
      }.padding({ left: this.todoSidePadding(), right: this.todoSidePadding() })
    }
  }
  @Builder listFilters() {
    Menu() {
      MenuItemGroup({ header: tr('todo_group_by') }) {
        ForEach(this.groupKeys(), (key: string) => {
          MenuItem({ content: tr(this.groupLabelKey(key)) }).selected(this.workspace.effectiveGroup() === key).selectIcon(true)
            .onClick(() => { Haptics.selection(); this.workspace.setGroupBy(key); }).id('todos.group.' + key)
        }, (key: string) => key)
      }
      MenuItemGroup({header:tr('flow_todo_due')}) {
        ForEach(TODO_DUE_FILTERS,(key:string) => {
          MenuItem({content:this.dueFilterLabel(key)}).selected(this.workspace.dueFilter === key).selectIcon(true)
            .onClick(() => { Haptics.selection(); this.workspace.setDueFilter(key); }).id('todos.due.'+key)
        },(key:string) => key)
      }
      MenuItemGroup({header:tr('flow_todo_order')}) {
        ForEach(TODO_LIST_ORDERS,(key:string) => {
          MenuItem({content:tr(this.hubMode() && key === 'recent' ? 'flow_todo_suggested' : 'flow_todo_'+key)}).selected(this.workspace.order === key).selectIcon(true)
            .onClick(() => { Haptics.selection(); this.workspace.setOrder(key); }).id('todos.sort.'+key)
        },(key:string) => key)
      }
      if (!this.hubMode()) MenuItemGroup({ header: tr('todo_filter_status') }) {
        ForEach(this.statusOptions(), (option: SelectOption, index: number) => {
          MenuItem({ content: option.value }).selected(this.statusIndex() === index).selectIcon(true)
            .onClick(() => { Haptics.selection(); this.workspace.setStatusFilter(this.todoStatusKeys()[index]); })
        }, (option: SelectOption) => String(option.value))
      }
    }.width(Tokens.popupWidth)
  }

  @Computed get hiddenWaitingCount(): number { return this.workspace.hiddenWaiting(this.clock,this.weekStart); }

  @Builder modePicker() {
    Row() {
      ForEach(this.workspace.availableViewModes(),(mode:string) => {
        Button({type:ButtonType.Capsule}) {
          Text(tr(mode==='list' ? 'phone_todo_list' : mode==='board' ? 'kanban_mode_board' : 'calendar'))
            .fontSize(Tokens.typeSize('secondary', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.navigationTextMaxScale)
            .fontWeight(this.workspace.viewMode===mode ? FontWeight.Bold : FontWeight.Normal).fontColor(Colors.ink)
        }.constraintSize({minHeight:32}).padding({left:9,right:9,top:3,bottom:3})
          .backgroundColor(this.workspace.viewMode===mode ? Colors.surface : Color.Transparent)
          .geometryTransition(this.workspace.viewMode===mode ? Motion.geometryId('todos.mode', 'active', nativeEnvironment.reduceMotion) : '')
          .animation(Motion.state(nativeEnvironment.reduceMotion))
          .accessibilitySelected(this.workspace.viewMode===mode).enabled(this.workspace.calendarReady)
          .onClick(() => {
            Haptics.selection();
            if (mode !== 'calendar' || this.workspace.calendarMode !== 'month') this.dayCardOpen = false;
            Motion.run(this.getUIContext(), Motion.state(nativeEnvironment.reduceMotion), () => {
              this.workspace.setViewMode(mode);
            });
          }).id('todos.mode.'+mode)
      },(mode:string) => mode)
    }.borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.control).padding(2)
  }
  private dateLocale():string {
    return this.model.language && this.model.language!=='default' ? this.model.language : i18n.getSystemLanguage();
  }
  private agendaItems(day:number):TodoWorkspaceItem[] {
    const key=todoDayKey(new Date(day));
    return this.workspace.calendarRows().filter((item:TodoWorkspaceItem) => Number.isFinite(item.due) && todoDayKey(new Date(item.due))===key)
      .sort((a:TodoWorkspaceItem,b:TodoWorkspaceItem) => Number(!!a.dueAt)-Number(!!b.dueAt) || a.due-b.due || Number(a.isDone())-Number(b.isDone()) || a.title.localeCompare(b.title));
  }
  private moveCalendar(delta:number):void {
    this.workspace.setCalendar(true,this.workspace.calendarMode,todoCalendarShiftAnchor(this.workspace.calendarMode,this.workspace.calendarAnchor,delta));
  }
  private calendarUpMode():string | undefined {
    return todoCalendarUpMode(this.workspace.calendarMode);
  }
  private calendarPeriodLabel():string {
    const date=new Date(this.workspace.calendarAnchor);
    if (this.workspace.calendarMode==='year') return String(date.getFullYear());
    if (this.workspace.calendarMode==='month') {
      try { return date.toLocaleDateString(this.dateLocale(),{year:'numeric',month:'long'}); } catch (_) {}
    }
    return date.toLocaleDateString(this.dateLocale());
  }
  private calendarLunarHeader():string {
    const locale=this.dateLocale();
    if (!isChineseLunarLocale(locale)) return '';
    const date=new Date(this.workspace.calendarAnchor);
    if (this.workspace.calendarMode==='year') return lunarYearHeading(date.getFullYear(),locale);
    return lunarFullDateLine(date.getFullYear(),date.getMonth()+1,date.getDate(),locale);
  }
  private resetCalendarToday():void {
    Haptics.selection();
    this.workspace.setCalendar(true,this.workspace.calendarMode,Date.now());
    if (this.workspace.calendarMode==='year') this.calendarYearRefocus++;
  }
  private isTodayDay(dayMs:number):boolean {
    return todoDayKey(new Date(dayMs))===todoDayKey(new Date(this.clock));
  }
  private lunarDayLabel(dayMs:number):LunarCellLabel | undefined {
    const date=new Date(dayMs);
    return lunarDayCellLabel(date.getFullYear(),date.getMonth()+1,date.getDate(),this.dateLocale());
  }
  @Builder lunarDaySubLabel(label:LunarCellLabel | undefined) {
    if (label) {
      Text(label.text)
        .fontSize(Tokens.typeSize('label', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(label.kind==='month' ? FontWeight.Bold : FontWeight.Normal)
        .fontColor(label.kind==='festival' || label.isStatutoryHoliday ? Colors.danger
          : label.kind==='solarTerm' ? Colors.link
          : label.kind==='month' ? Colors.ink : Colors.secondary)
        .maxLines(1)
        .textOverflow({overflow:TextOverflow.Ellipsis})
    }
  }
  private calendarCreate(hour:number = -1,day:number=this.workspace.calendarAnchor):void {
    if (Date.now()<this.ignoreClickUntil) return;
    const date=new Date(day);
    if (hour<0) this.workspace.startCreate(todoDayKey(date));
    else if (!this.workspace.usesPersonalTodos() || this.workspace.calendarTimeZone) {
      this.workspace.startCreate('', calendarSlotInstant(day, hour * 60, 0, this.workspace.calendarTimeZone));
    }
  }
  private windowFrame(id:string):TodoWindowFrame|undefined {
    try {
      const context=this.getUIContext(),r=context.getComponentUtils().getRectangleById(id);
      if (r.size.width<=0 || r.size.height<=0) return undefined;
      return {left:context.px2vp(r.windowOffset.x),top:context.px2vp(r.windowOffset.y),
        width:context.px2vp(r.size.width),height:context.px2vp(r.size.height)};
    } catch (_) { return undefined; }
  }
  private bounds(id:string,days:number[],hour:number):TodoCalendarBand|undefined {
    const frame=this.windowFrame(id);
    return frame ? {left:frame.left,top:frame.top,width:frame.width,height:frame.height,days:days,hour:hour} : undefined;
  }

  private measureDropBands():void {
    const mode=this.workspace.calendarMode,days=todoCalendarDays(mode,this.workspace.calendarAnchor,this.weekStart);
    const result:TodoCalendarBand[]=[];
    if (mode==='month') {
      days.forEach((day:number) => {
        const r=this.bounds('todos.calendar.day.'+todoDayKey(new Date(day)),[day],-2);
        if (r) result.push(r);
      });
    } else {
      const header=this.bounds('todos.calendar.allday.slots',days,-1);
      if (header) result.push(header);
      for (let hour=0;hour<24;hour++) {
        const r=this.bounds('todos.calendar.slots.'+String(hour),days,hour);
        if (r) result.push(r);
      }
    }
    this.bands=result;
  }

  private clearDrag():void {
    if (this.dragged) this.ignoreClickUntil=Date.now()+350;
    this.dragged=undefined; this.liftedId=''; this.landing=undefined; this.bands=[];
    this.edge=0; clearInterval(this.dragTimer); this.dragTimer=-1;
  }

  private lift(item:TodoWorkspaceItem):void {
    this.clearDrag();
    if (!this.visible || !this.workspace.canMove(item)) return;
    this.dragged=item; this.liftedId=item.id; this.measureDropBands();
  }

  private moveFinger(event:GestureEvent):void {
    if (!this.dragged || !event.fingerList.length) return;
    const finger=event.fingerList[0];
    this.dragX=finger.globalX; this.dragY=finger.globalY;
    this.updateLanding();
  }

  private updateLanding():void {
    const rect=this.bounds('todos.calendar.scroll',[],-1),x=this.dragX,y=this.dragY;
    const inside=!!rect && x>=rect.left && x<rect.left+rect.width && y>=rect.top && y<rect.top+rect.height;
    const prev=this.landing;
    const next=inside ? todoCalendarDrop(this.bands,x,y) : undefined;
    if (didCalendarLandingSnapChange(prev?.day,prev?.minute,next?.day,next?.minute)) {
      Haptics.tick();
    }
    this.landing=next;
    this.edge=!rect || !inside ? 0 : y<rect.top+26 ? -1 : y>rect.top+rect.height-26 ? 1 : 0;
    if (!this.edge || this.dragTimer!==-1) return;
    this.dragTimer=setInterval(()=>{
      if (!this.dragged || !this.edge) { clearInterval(this.dragTimer); this.dragTimer=-1; return; }
      this.calendarScroll.scrollBy(0,7*this.edge); this.measureDropBands();
      const scrollPrev=this.landing;
      const scrollNext=todoCalendarDrop(this.bands,this.dragX,this.dragY);
      if (didCalendarLandingSnapChange(scrollPrev?.day,scrollPrev?.minute,scrollNext?.day,scrollNext?.minute)) {
        Haptics.tick();
      }
      this.landing=scrollNext;
    },30);
  }

  private release(event:GestureEvent):void {
    if (!this.dragged) return;
    this.moveFinger(event);
    const item=this.dragged,drop=this.landing;
    this.clearDrag();
    if (drop && this.visible && this.pageAvailable) this.workspace.reschedule(item,todoDropDue(item,drop,this.workspace.calendarTimeZone));
  }

  private selectedDrop(day:number,hour:number):boolean {
    const drop=this.landing;
    return !!drop && drop.day===day && (hour===-2 || hour===-1 && drop.minute===-1 || hour>=0 && Math.floor(drop.minute/60)===hour);
  }

  private calendarMonthKey(): string {
    const d = new Date(this.workspace.calendarAnchor);
    return String(d.getFullYear()) + '-' + String(d.getMonth() + 1);
  }
  private openDay(day:number):void {
    if (Date.now()>=this.ignoreClickUntil) {
      Haptics.selection();
      if (this.workspace.calendarMode === 'month') {
        if (this.workspace.calendarMonthStyle === 'list') {
          this.dayCardOpen = false;
          this.workspace.setCalendar(true, 'month', day);
        } else {
          // Tapping another month day while DayCard is open updates it in place without closing/reopening flicker.
          this.dayCardFocusedId = '';
          this.dayCardDayMs = day;
          this.dayCardOpen = true;
          this.workspace.setCalendar(true, 'month', day);
        }
        return;
      }
      Motion.run(this.getUIContext(), Motion.sharedElement(nativeEnvironment.reduceMotion), () => {
        this.workspace.setCalendar(true,'day',day);
      });
    }
  }

  private openMonthLine(day:number, item:TodoWorkspaceItem):void {
    if (this.dragged || Date.now()<this.ignoreClickUntil) return;
    Haptics.selection();
    this.dayCardFocusedId = item.id;
    this.dayCardDayMs = day;
    this.dayCardOpen = true;
    this.workspace.setCalendar(true, 'month', day);
  }

  private dayEvents(day:number): CalendarSystemEvent[] {
    if (!this.workspace.calendarShowSystemEvents || !this.calendarSystemEvents.length) return [];
    return calendarEventsForDay(this.calendarSystemEvents, day);
  }

  private moveNotice():string {
    const item=this.workspace.movedItem();
    if (!item || !Number.isFinite(item.due)) return '';
    const date=new Date(item.due);
    return tr('phone_calendar_moved').replace('{due}',item.dueAt ? date.toLocaleString(this.dateLocale()) : date.toLocaleDateString(this.dateLocale()));
  }

  @Builder calendarItem(item:TodoWorkspaceItem,condensed:boolean=false,monthDay:number=0) {
    Button({type:ButtonType.Normal}) {
      Row({space:condensed ? 2 : 6}) {
        if (!condensed) Circle().width(7).height(7).fill(item.isDone() ? Colors.secondary : Colors.link)
        Text(item.title).fontSize(Tokens.typeSize(condensed ? 'badge' : 'secondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale(condensed ? 'badge' : 'secondary'))
          .maxFontScale(Tokens.typeMaxScale(condensed ? 'badge' : 'secondary'))
          .fontColor(Colors.ink).layoutWeight(1).maxLines(condensed ? 1 : 2).textOverflow({overflow:TextOverflow.Ellipsis})
      }.width('100%')
    }.width('100%').constraintSize({minHeight:condensed ? 23 : 38}).padding({left:condensed ? 2 : 8,right:condensed ? 2 : 8,top:2,bottom:2})
      .backgroundColor(Colors.selection).opacity(this.liftedId===item.id ? 0.5 : 1)
      .accessibilityText(item.title).onClick(() => {
        if (this.dragged || Date.now()<this.ignoreClickUntil) return;
        if (monthDay > 0 && this.workspace.calendarMode === 'month') this.openMonthLine(monthDay, item);
        else this.onOpenResource(this.workspace.todoResource(item));
      })
      .onTouch((event:TouchEvent)=>{
        if (event.type===TouchType.Cancel) this.clearDrag();
        else if (event.type===TouchType.Up && this.dragged) {
          const item=this.dragged;
          setTimeout(()=>{ if (this.dragged===item) this.clearDrag(); },30);
        }
      })
      .priorityGesture(GestureGroup(GestureMode.Sequence,
        LongPressGesture({repeat:false,duration:400}).onAction(()=>this.lift(item)),
        PanGesture({direction:PanDirection.All,distance:4}).onActionUpdate((ev:GestureEvent)=>this.moveFinger(ev))
          .onActionEnd((ev:GestureEvent)=>this.release(ev)).onActionCancel(()=>this.clearDrag())
      ).onCancel(()=>this.clearDrag())).id('todos.calendar.item.'+item.id)
  }

  @Builder calendarSystemEventChip(ev: CalendarSystemEvent, condensed: boolean = false) {
    Row({ space: condensed ? 3 : 6 }) {
      Circle().width(condensed ? 5 : 7).height(condensed ? 5 : 7).fill(Colors.teal)
      Text(ev.title)
        .fontSize(Tokens.typeSize(condensed ? 'badge' : 'secondary', this.listCompact()))
        .minFontScale(Tokens.typeMinScale(condensed ? 'badge' : 'secondary'))
        .maxFontScale(Tokens.typeMaxScale(condensed ? 'badge' : 'secondary'))
        .fontColor(Colors.ink)
        .layoutWeight(1)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .width('100%')
    .constraintSize({ minHeight: condensed ? 20 : Tokens.controlBar })
    .responseRegion(condensed
      ? { x: 0, y: -12, width: '100%', height: Tokens.controlBar }
      : { x: 0, y: 0, width: '100%', height: Tokens.controlBar })
    .padding({ left: condensed ? 2 : 8, right: condensed ? 2 : 8, top: 2, bottom: 2 })
    .backgroundColor(Colors.tealWash)
    .borderRadius(Tokens.radiusBadge)
    .onClick(() => {
      Haptics.selection();
      toastCenter.info([ev.title, ev.calendarName, tr('todo_calendar_system_event_readonly')].filter((v: string) => !!v).join(' · '));
    })
    .id('todos.calendar.system_event.' + ev.id)
  }

  @Builder calendarMonthListSection() {
    Column({ space: Tokens.spaceS }) {
      Divider().strokeWidth(Tokens.divider).color(Colors.divider)
      Row({ space: Tokens.spaceS }) {
        Text(new Date(this.workspace.calendarAnchor).toLocaleDateString(this.dateLocale(), { weekday: 'short', month: 'short', day: 'numeric' }))
          .fontSize(Tokens.typeSize('sectionHeader', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('sectionHeader'))
          .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .layoutWeight(1)
        Button(tr('todo_calendar_show_day'), { type: ButtonType.Capsule })
          .constraintSize({ minHeight: 32 })
          .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .fontColor(Colors.link)
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .onClick(() => {
            Haptics.selection();
            this.workspace.setCalendar(true, 'day', this.workspace.calendarAnchor);
          })
          .id('todos.calendar.month_list.show_day')
      }
      .width('100%')
      .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })

      if (!this.agendaItems(this.workspace.calendarAnchor).length && !this.dayEvents(this.workspace.calendarAnchor).length) {
        Text(tr('todo_calendar_day_empty'))
          .fontSize(Tokens.typeSize('secondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .padding({ top: Tokens.spaceM, bottom: Tokens.spaceM })
      } else {
        ForEach(this.agendaItems(this.workspace.calendarAnchor), (item: TodoWorkspaceItem) => {
          Row({ space: Tokens.spaceS }) {
            Button({ type: ButtonType.Normal }) {
              Stack() {
                if (item.isDone() && !item.startError) SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.onAction])
              }
                .width(20).height(20).borderRadius(Tokens.radiusCapsule)
                .border({ width: 1.4, color: item.isDone() ? Colors.positive : Colors.secondary, radius: Tokens.radiusCapsule })
                .backgroundColor(item.isDone() ? Colors.positive : Color.Transparent)
            }
              .width(Tokens.controlBar).height(Tokens.controlBar).padding(0).backgroundColor(Color.Transparent)
              .accessibilityText(tr(item.isDone() ? 'reopen' : 'todo_complete') + ' · ' + item.title)
              .enabled(this.model.connected && !this.workspace.saving && !item.scheduleOnly)
              .onClick(() => { void this.toggleCalendarListTodoDone(item); })
              .id('todos.calendar.month_list.tick.' + item.id)

            Row() { this.calendarItem(item, false) }.layoutWeight(1)
          }
          .width('100%')
        }, (item: TodoWorkspaceItem) => [
          'ml',
          item.id,
          item.title,
          String(item.isDone()),
          item.startError,
          this.workspace.state(item),
          item.dueAt,
          item.dueDate,
          this.liftedId === item.id ? '1' : '0',
          item.updatedAt
        ].join('|'))

        ForEach(this.dayEvents(this.workspace.calendarAnchor), (ev: CalendarSystemEvent) => {
          this.calendarSystemEventChip(ev, false)
        }, (ev: CalendarSystemEvent) => ['mlev', ev.id, ev.title, ev.calendarName, String(ev.startMs)].join('|'))
      }
    }
    .width('100%')
    .padding({ top: Tokens.spaceS, bottom: Tokens.spaceM })
    .id('todos.calendar.month.list')
  }

  private async toggleCalendarListTodoDone(item: TodoWorkspaceItem): Promise<void> {
    const nextDone = !item.isDone() || !!item.startError;
    if (nextDone) Haptics.success(); else Haptics.tap();
    const ok = await this.workspace.setDone(item, nextDone, true);
    if (!ok) return;
    const msg = tr(nextDone ? 'todo_toggled_done_toast' : 'todo_toggled_open_toast').replace('{title}', item.title);
    toastCenter.success(msg, tr('ks_undo'), () => {
      const latest = this.workspace.items.find((row: TodoWorkspaceItem) => row.id === item.id && row.manager === item.manager) || item;
      void this.workspace.setDone(latest, !nextDone, true);
    });
  }

  @Computed get calendarWeekDays():number[] {
    return todoCalendarDays('week',this.workspace.calendarAnchor,this.weekStart);
  }
  @Computed get calendarPageDays():number[] {
    return todoCalendarDays(this.workspace.calendarMode,this.workspace.calendarAnchor,this.weekStart);
  }
  @Builder calendarStrip(month:boolean=false) {
    Flex({wrap:FlexWrap.Wrap}) {
      ForEach(month ? this.calendarPageDays : this.calendarWeekDays,(day:number) => {
        Column({space:2}) {
          if (!month) Text(new Date(day).toLocaleDateString(this.dateLocale(),{weekday:'short'}))
            .fontSize(Tokens.typeSize('badge', this.listCompact())).minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge')).fontColor(Colors.secondary)
          Stack() {
            if (this.isTodayDay(day)) Circle().width(26).height(26).fill(Colors.danger)
            Text(String(new Date(day).getDate()))
              .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(this.isTodayDay(day) ? FontWeight.Bold : FontWeight.Normal)
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(this.isTodayDay(day) ? Colors.onAction : Colors.ink)
          }.width(26).height(26)
          if (month && this.workspace.calendarMonthStyle === 'stacked') {
            this.lunarDaySubLabel(this.lunarDayLabel(day))
            ForEach(this.agendaItems(day).slice(0,3),(item:TodoWorkspaceItem)=>{ this.calendarItem(item,true,day) },(item:TodoWorkspaceItem)=>[item.id,item.title,String(item.isDone()),item.startError,item.dueAt,item.dueDate,this.liftedId===item.id ? '1' : '0',item.updatedAt].join('|'))
            if (this.agendaItems(day).length < 3 && this.dayEvents(day).length > 0) {
              ForEach(this.dayEvents(day).slice(0, Math.max(0, 3 - this.agendaItems(day).length)), (ev: CalendarSystemEvent) => {
                this.calendarSystemEventChip(ev, true)
              }, (ev: CalendarSystemEvent) => [ev.id, ev.title, ev.calendarName, String(ev.startMs)].join('|'))
            }
            if (this.agendaItems(day).length + this.dayEvents(day).length > 3) Text('+'+String(this.agendaItems(day).length + this.dayEvents(day).length - 3))
              .fontSize(Tokens.typeSize('badge', this.listCompact())).minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge'))
              .fontFeature(Tokens.tabularNumerals).fontColor(Colors.link)
          } else if (month) {
            this.lunarDaySubLabel(this.lunarDayLabel(day))
            if (this.agendaItems(day).length || this.dayEvents(day).length) {
              Row({ space: 2 }) {
                ForEach(this.agendaItems(day).slice(0, 3), (item: TodoWorkspaceItem) => {
                  Circle().width(4).height(4).fill(item.isDone() ? Colors.secondary : Colors.link)
                }, (item: TodoWorkspaceItem) => [
                  'dot',
                  item.id,
                  String(item.isDone()),
                  item.startError,
                  item.dueAt,
                  item.dueDate,
                  item.updatedAt
                ].join('|'))
                if (this.dayEvents(day).length > 0) {
                  Circle().width(4).height(4).fill(Colors.teal)
                }
              }
            }
          } else {
            this.lunarDaySubLabel(this.lunarDayLabel(day))
            if (this.agendaItems(day).length || this.dayEvents(day).length) Circle().width(4).height(4).fill(this.agendaItems(day).length ? Colors.link : Colors.teal)
          }
        }.width('14.28%').constraintSize({minHeight:month ? (this.workspace.calendarMonthStyle === 'stacked' ? 70 : 52) : 46}).padding(2).borderRadius(Tokens.radiusBadge)
          .backgroundColor(this.selectedDrop(day,-2) || todoDayKey(new Date(day))===todoDayKey(new Date(this.workspace.calendarAnchor)) ? Colors.selection : Color.Transparent)
          .geometryTransition(Motion.geometryId('todo.cal.day', todoDayKey(new Date(day)), nativeEnvironment.reduceMotion))
          .onClick(()=>this.openDay(day)).accessibilityText(new Date(day).toLocaleDateString(this.dateLocale()))
          .id('todos.calendar.day.'+todoDayKey(new Date(day)))
      },(day:number)=>String(day))
    }.width('100%').backgroundColor(Colors.surface).borderRadius(Tokens.radiusControl)
  }

  @Builder calendarTimeline() {
    ForEach(Array.from({length:25},(_:Object,i:number)=>i-1),(hour:number) => {
      Row({space:3}) {
        Text(hour<0 ? tr('phone_calendar_all_day') : String(hour).padStart(2,'0')+':00').constraintSize({minWidth:48})
          .fontSize(Tokens.typeSize('badge', this.listCompact())).minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary)
        Row() {
          ForEach(this.calendarPageDays,(day:number)=>{
            Column({space:2}) {
              ForEach(this.agendaItems(day).filter((item:TodoWorkspaceItem)=>hour<0 ? !item.dueAt : !!item.dueAt && new Date(item.due).getHours()===hour),
                (item:TodoWorkspaceItem)=>{ this.calendarItem(item,this.calendarPageDays.length>1) },(item:TodoWorkspaceItem)=>[item.id,item.title,String(item.isDone()),item.startError,item.dueAt,item.dueDate,this.liftedId===item.id ? '1' : '0',item.updatedAt].join('|'))
              ForEach(this.dayEvents(day).filter((ev:CalendarSystemEvent)=>hour<0 ? ev.allDay : !ev.allDay && new Date(ev.startMs).getHours()===hour),
                (ev:CalendarSystemEvent)=>{ this.calendarSystemEventChip(ev, this.calendarPageDays.length>1) }, (ev:CalendarSystemEvent)=>[ev.id, ev.title, ev.calendarName, String(ev.startMs)].join('|'))
            }.layoutWeight(1).constraintSize({minHeight:hour<0 ? 30 : 48}).backgroundColor(this.selectedDrop(day,hour) ? Colors.selection : Color.Transparent)
              .onClick(()=>this.calendarCreate(hour,day))
              .id('todos.calendar.slot.'+todoDayKey(new Date(day))+'.'+String(hour))
          },(day:number)=>String(day))
        }.layoutWeight(1).alignItems(VerticalAlign.Top).id(hour<0 ? 'todos.calendar.allday.slots' : 'todos.calendar.slots.'+String(hour))
      }.width('100%').alignItems(VerticalAlign.Top).id(hour<0 ? 'todos.calendar.allday' : 'todos.calendar.hour.'+String(hour))
      Divider().strokeWidth(0.5).color(Colors.divider)
    },(hour:number)=>String(hour))
  }
  @Builder scopeMenu() {
    Menu() {
      MenuItemGroup({ header: tr('todo_scope_label') }) {
        ForEach(TODO_SCOPE_OPTIONS.slice(), (scope: TodoScopeChoice) => {
          MenuItem({ content: tr(todoScopeLabelKey(scope)) })
            .selected(this.workspace.scopeFilter === scope)
            .selectIcon(true)
            .onClick(() => {
              Haptics.selection();
              this.workspace.setScopeFilter(scope);
            })
            .id('todos.scope.' + scope)
        }, (scope: TodoScopeChoice) => scope)
      }
    }
    .width(Tokens.popupWidth)
  }

  @Builder scopeButton() {
    Button({ type: ButtonType.Capsule }) {
      Row({ space: Tokens.spaceXs }) {
        Text(tr(todoScopeLabelKey(this.workspace.scopeFilter)))
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(this.workspace.scopeFilter === 'all' ? FontWeight.Medium : FontWeight.Bold)
          .fontColor(this.workspace.scopeFilter === 'all' ? Colors.link : Colors.onAction)
          .maxLines(1)
        SymbolGlyph(Symbols.down)
          .fontSize('10vp')
          .fontColor([this.workspace.scopeFilter === 'all' ? Colors.secondary : Colors.onAction])
          .accessibilityLevel('no')
      }
    }
    .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
    .backgroundColor(this.workspace.scopeFilter === 'all' ? Colors.control : Colors.action)
    .accessibilityText(tr('todo_scope_label') + ' · ' + tr(todoScopeLabelKey(this.workspace.scopeFilter)))
    .bindMenu(this.scopeMenu)
    .id('todos.scope')
  }

  @Builder scopeRecoveryBanner() {
    if (this.workspace.outOfScopeTodoTitle && this.workspace.scopeFilter !== 'all') {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph($r('sys.symbol.info_circle'))
          .fontSize('16vp')
          .fontColor([Colors.link])
          .accessibilityLevel('no')
        Text(
          tr('todo_scope_added_outside')
            .replace('{title}', this.workspace.outOfScopeTodoTitle)
            .replace('{scope}', tr(todoScopeLabelKey(this.workspace.scopeFilter)))
        )
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.ink)
          .layoutWeight(1)
          .maxLines(2)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
        Button(tr('todo_scope_show_all'), { type: ButtonType.Capsule })
          .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.action)
          .fontColor(Colors.onAction)
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .onClick(() => {
            Haptics.selection();
            this.workspace.setScopeFilter('all');
          })
          .id('todos.scope.show_all')
        Button({ type: ButtonType.Circle }) {
          SymbolGlyph($r('sys.symbol.xmark')).fontSize('12vp').fontColor([Colors.secondary])
        }
          .width(Tokens.controlBar)
          .height(Tokens.controlBar)
          .backgroundColor(Color.Transparent)
          .accessibilityText(tr('close'))
          .onClick(() => {
            Haptics.selection();
            this.workspace.dismissOutOfScopeBanner();
          })
          .id('todos.scope.banner_dismiss')
      }
      .width('100%')
      .padding({ left: Tokens.spaceM, right: Tokens.spaceXs, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      .backgroundColor(Colors.surface)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(nativeEnvironment.dark), radius: Tokens.radiusCard })
      .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark))
      .alignItems(VerticalAlign.Center)
      .id('todos.scope.recovery_banner')
    }
  }

  @Builder kernelSplitSwitcher() {
    Row({ space: Tokens.spaceXs }) {
      ForEach(CORE_TASKS_SPLIT_TABS.slice(), (tab: CoreTasksSplitTab) => {
        Button({ type: ButtonType.Capsule }) {
          Text(tr(tab === 'core_tasks' ? 'core_tasks_tab_tasks' : 'core_tasks_personal_tab_label'))
            .fontSize(Tokens.typeSize('secondary', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.navigationTextMaxScale)
            .fontWeight(this.tasksKernelSplitTab === tab ? FontWeight.Bold : FontWeight.Medium)
            .fontColor(this.tasksKernelSplitTab === tab ? Colors.onAction : Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(this.tasksKernelSplitTab === tab ? Colors.action : Colors.surface)
        .accessibilitySelected(this.tasksKernelSplitTab === tab)
        .onClick(() => { this.selectKernelSplitTab(tab); })
        .id('todos.kernel.tab.' + tab)
      }, (tab: CoreTasksSplitTab) => tab)
    }
    .padding(Tokens.spaceXs)
    .backgroundColor(Colors.control)
    .borderRadius(Tokens.radiusCapsule)
    .id('todos.kernel.switcher')
  }

  @Builder calendarContent() {
    Column({space:7}) {
      Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(5),cross:LengthMetrics.vp(5)}}) {
        this.modePicker()
        if (!this.workspace.usesPersonalTodos()) this.scopeButton()
        Blank().flexGrow(1)
        ForEach(TODO_CALENDAR_MODES,(mode:string) => {
          Button(tr('phone_calendar_'+mode),{type:ButtonType.Capsule}).constraintSize({minHeight:32})
            .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.navigationTextMaxScale).fontColor(this.workspace.calendarMode===mode ? Colors.link : Colors.secondary)
            .padding({left:6,right:6}).backgroundColor(this.workspace.calendarMode===mode ? Colors.selection : Color.Transparent)
            .responseRegion({x:0,y:-6,width:'100%',height:Tokens.controlBar})
            .accessibilitySelected(this.workspace.calendarMode===mode).onClick(() => {
              Haptics.selection();
              if (mode !== 'month') this.dayCardOpen = false;
              Motion.run(this.getUIContext(), Motion.sharedElement(nativeEnvironment.reduceMotion), () => {
                this.workspace.setCalendar(true,mode);
              });
            }).id('todos.calendar.mode.'+mode)
        },(mode:string) => mode)
      }.width('100%')
      if (this.workspace.calendarMode === 'month' || this.workspace.calendarShowSystemEvents) {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) } }) {
          if (this.workspace.calendarMode === 'month') {
            ForEach(TODO_CALENDAR_MONTH_STYLES.slice(), (style: string) => {
              Button(tr('todo_calendar_style_' + style), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: 30 })
                .responseRegion({ x: 0, y: -7, width: '100%', height: Tokens.controlBar })
                .padding({ left: 10, right: 10 })
                .fontSize(Tokens.typeSize('caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.workspace.calendarMonthStyle === style ? Colors.onAction : Colors.secondary)
                .backgroundColor(this.workspace.calendarMonthStyle === style ? Colors.action : Colors.control)
                .onClick(() => {
                  Haptics.selection();
                  if (style === 'list') this.dayCardOpen = false;
                  this.workspace.setCalendarMonthStyle(style);
                })
                .id('todos.calendar.month_style.' + style)
            }, (style: string) => style)
          }
          Blank().flexGrow(1)
          Button({ type: ButtonType.Capsule }) {
            Row({ space: 4 }) {
              Circle().width(6).height(6).fill(this.workspace.calendarShowSystemEvents ? Colors.onAction : Colors.teal)
              Text(tr('todo_calendar_system_events_enable'))
                .fontSize(Tokens.typeSize('caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.workspace.calendarShowSystemEvents ? Colors.onAction : Colors.secondary)
            }
          }
            .constraintSize({ minHeight: 30 })
            .responseRegion({ x: 0, y: -7, width: '100%', height: Tokens.controlBar })
            .padding({ left: 10, right: 10 })
            .backgroundColor(this.workspace.calendarShowSystemEvents ? Colors.teal : Colors.control)
            .onClick(() => { void this.toggleSystemCalendarEvents(); })
            .id('todos.calendar.system_events.toggle')
        }
        .width('100%')
      }
      if (this.calendarUpMode()) Row() {
        Button({type:ButtonType.Capsule}) {
          Row({space:Tokens.spaceXs}) {
            SymbolGlyph(Symbols.collapse).fontSize(Tokens.cappedFontVp('caption', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.link]).accessibilityLevel('no')
            Text(tr('phone_calendar_up').replace('{period}',tr('phone_calendar_'+this.calendarUpMode()!)))
              .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.navigationTextMaxScale).fontColor(Colors.link).maxLines(1)
          }
        }.constraintSize({minHeight:32}).padding({left:10,right:10}).backgroundColor(Colors.control)
          .responseRegion({x:0,y:-6,width:'100%',height:Tokens.controlBar})
          .onClick(() => {
            const up=this.calendarUpMode();
            if (up) {
              Haptics.selection();
              if (up !== 'month') this.dayCardOpen = false;
              Motion.run(this.getUIContext(), Motion.sharedElement(nativeEnvironment.reduceMotion), () => {
                this.workspace.setCalendar(true,up);
              });
            }
          }).id('todos.calendar.up')
      }.width('100%')
      Row({space:5}) {
        Button({type:ButtonType.Circle}) { SymbolGlyph(Symbols.collapse).fontSize('16vp').fontColor([Colors.link]) }
          .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('phone_calendar_prev')).onClick(() => { Haptics.selection(); this.moveCalendar(-1); }).id('todos.calendar.prev')
        Button({buttonStyle:ButtonStyleMode.TEXTUAL}) {
          Column({space:2}) {
            Text(this.calendarPeriodLabel())
              .fontSize(Tokens.typeSize('buttonPrimary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary')).fontFeature(Tokens.tabularNumerals).fontColor(Colors.ink)
              .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
            if (this.calendarLunarHeader()) {
              Text(this.calendarLunarHeader())
                .fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
                .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).id('todos.calendar.lunar.header')
            }
          }
        }.layoutWeight(1).constraintSize({minHeight:Tokens.controlBar})
          .accessibilityText(tr('flow_todo_today')).onClick(() => this.resetCalendarToday()).id('todos.calendar.today')
        Button({type:ButtonType.Circle}) { SymbolGlyph(Symbols.expand).fontSize('16vp').fontColor([Colors.link]) }
          .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('phone_calendar_next')).onClick(() => { Haptics.selection(); this.moveCalendar(1); }).id('todos.calendar.next')
        if (!this.phoneList) Button({type:ButtonType.Circle}) { SymbolGlyph(Symbols.plus).fontSize('18vp').fontColor([Colors.link]) }
          .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('add')).onClick(() => { Haptics.impactMedium(); this.calendarCreate(); }).id('todos.calendar.add')
      }.width('100%')
      if (this.workspace.error) Text(tr(this.workspace.error)).fontSize(Tokens.typeSize('secondary', this.listCompact()))
        .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.danger).id('todos.calendar.error')
      this.scopeRecoveryBanner()
      if (this.workspace.undoTodo) Row({space:8}) {
        Text(this.moveNotice()).fontSize(Tokens.typeSize('secondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.ink).layoutWeight(1)
        Button(tr('ks_undo'),{buttonStyle:ButtonStyleMode.TEXTUAL}).fontColor(Colors.link)
          .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .onClick(()=>this.workspace.undoCalendarMove()).id('todos.calendar.undo')
      }.width('100%')
      Column() {
        if (this.workspace.calendarMode==='year') {
          TodoCalendarYearView({
            anchor: this.workspace.calendarAnchor,
            items: this.workspace.calendarRows(),
            clock: this.clock,
            weekStart: this.weekStart,
            locale: this.dateLocale(),
            compact: this.listCompact(),
            refocusRevision: this.calendarYearRefocus,
            onSelectMonth: (monthStartMs:number) => {
              Haptics.selection();
              Motion.run(this.getUIContext(), Motion.sharedElement(nativeEnvironment.reduceMotion), () => {
                this.workspace.setCalendar(true,'month',monthStartMs);
              });
            }
          }).layoutWeight(1).width('100%')
        } else {
          if (this.workspace.calendarMode!=='month') this.calendarStrip()
          Scroll(this.calendarScroll) { Column() {
            if (this.workspace.calendarMode==='month') Column() {
              this.calendarStrip(true)
              if (this.workspace.calendarMonthStyle === 'list') this.calendarMonthListSection()
            }.width('100%')
              .geometryTransition(Motion.geometryId('todo.cal.month', this.calendarMonthKey(), nativeEnvironment.reduceMotion))
            else this.calendarTimeline()
            Button({buttonStyle:ButtonStyleMode.TEXTUAL}) {
              Text(tr('flow_todo_no_due')+' '+String(this.workspace.noDueCount()))
                .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontFeature(Tokens.tabularNumerals).fontColor(Colors.link)
            }.onClick(() => { this.dayCardOpen = false; this.workspace.setCalendar(false); })
          }.width('100%').alignItems(HorizontalAlign.Start) }.layoutWeight(1).width('100%').enableScrollInteraction(!this.liftedId).id('todos.calendar.scroll')
        }
      }.layoutWeight(1).width('100%').clip(true)
        .translate({x:this.calendarPanOffset})
        .scale({x:this.calendarPinchScale,y:this.calendarPinchScale})
        .animation(this.calendarPanActive ? undefined : Motion.layout(nativeEnvironment.reduceMotion))
        .onAreaChange((_:Area,area:Area)=>{this.calendarContentWidth=Number(area.width);})
        .parallelGesture(GestureGroup(GestureMode.Parallel,
          PinchGesture({fingers:2})
            .onActionStart(() => { this.calendarPinchCommitted = false; })
            .onActionUpdate((ev:GestureEvent) => {
              if (this.liftedId) return;
              this.calendarPinchScale = nativeEnvironment.reduceMotion ? 1 : clampCalendarPinchScale(ev.scale);
              if (!this.calendarPinchCommitted) {
                const next = evaluateCalendarPinchStep(this.workspace.calendarMode, ev.scale);
                if (next) {
                  this.calendarPinchCommitted = true;
                  if (next !== 'month') this.dayCardOpen = false;
                  Haptics.tick();
                  Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => {
                    this.workspace.setCalendar(true, next);
                    this.calendarPinchScale = 1;
                  });
                }
              }
            })
            .onActionEnd(() => {
              this.calendarPinchCommitted = false;
              Motion.run(this.getUIContext(), Motion.release(nativeEnvironment.reduceMotion), () => { this.calendarPinchScale = 1; });
            })
            .onActionCancel(() => {
              this.calendarPinchCommitted = false;
              Motion.run(this.getUIContext(), Motion.release(nativeEnvironment.reduceMotion), () => { this.calendarPinchScale = 1; });
            }),
          PanGesture({direction:PanDirection.Horizontal,distance:12})
            .onActionStart((ev:GestureEvent) => {
              if (this.liftedId || this.workspace.calendarMode==='year' || !ev.fingerList.length) {
                this.calendarPanActive = false;
                return;
              }
              const startX = ev.fingerList[0].globalX;
              if (startX <= CALENDAR_BACK_EDGE_VP) {
                this.calendarPanActive = false;
                return;
              }
              this.calendarPanStartX = startX;
              this.calendarPanActive = true;
            })
            .onActionUpdate((ev:GestureEvent) => {
              if (!this.calendarPanActive || this.liftedId || this.workspace.calendarMode==='year') {
                this.calendarPanOffset = 0;
                return;
              }
              if (Math.abs(ev.offsetY) > Math.abs(ev.offsetX) && Math.abs(this.calendarPanOffset) < 4) {
                this.calendarPanActive = false;
                this.calendarPanOffset = 0;
                return;
              }
              this.calendarPanOffset = nativeEnvironment.reduceMotion ? 0 : ev.offsetX;
            })
            .onActionEnd((ev:GestureEvent) => {
              if (!this.calendarPanActive) { this.calendarPanOffset = 0; return; }
              this.calendarPanActive = false;
              const step = evaluateCalendarPagerSwipe({
                startX: this.calendarPanStartX,
                offsetX: ev.offsetX,
                offsetY: ev.offsetY,
                velocityX: ev.velocityX,
                width: this.calendarContentWidth > 0 ? this.calendarContentWidth : 360,
                disabled: !!this.liftedId || this.workspace.calendarMode==='year'
              });
              if (step !== 0) {
                Haptics.tick();
                this.moveCalendar(step);
              }
              Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => { this.calendarPanOffset = 0; });
            })
            .onActionCancel(() => {
              this.calendarPanActive = false;
              Motion.run(this.getUIContext(), Motion.release(nativeEnvironment.reduceMotion), () => { this.calendarPanOffset = 0; });
            })
        ))
    }.width('100%').height('100%').padding({left:16,right:16,top:7,bottom:8}).backgroundColor(Colors.grouped).id('todos.calendar')
  }
  @Builder groupMenu() {
    Menu() {
      ForEach(this.groupKeys(),(key:string) => {
        MenuItem({content:tr(this.groupLabelKey(key))}).selected(this.workspace.effectiveGroup()===key).selectIcon(true)
          .onClick(() => { Haptics.selection(); this.workspace.setGroupBy(key); }).id('todos.group.'+key)
      },(key:string) => key)
    }
  }
  private filterCountLabel(key:string):string {
    const count = this.workspace.dueFilterCount(key, this.clock, this.weekStart);
    return tr('phone_todo_filter_count').replace('{count}',String(count));
  }
  @Builder phoneFilters() {
    Menu() {
      MenuItemGroup({header:tr('phone_todo_show')}) {
        ForEach(TODO_DUE_FILTERS,(key:string) => {
          MenuItem({content:this.dueFilterLabel(key),labelInfo:this.filterCountLabel(key)}).selected(this.workspace.dueFilter===key).selectIcon(true)
            .onClick(() => { Haptics.selection(); this.workspace.setDueFilter(key); }).id('todos.due.'+key)
        },(key:string) => key)
      }
      MenuItemGroup({header:tr('phone_todo_sort_by')}) {
        ForEach(TODO_LIST_ORDERS,(key:string) => {
          MenuItem({content:tr('flow_todo_'+key)}).selected(this.workspace.order===key).selectIcon(true)
            .onClick(() => { Haptics.selection(); this.workspace.setOrder(key); }).id('todos.sort.'+key)
        },(key:string) => key)
      }
      if (this.workspace.statusFilter!=='all') MenuItem({content:tr('all')+' · '+tr('todo_filter_status')})
        .onClick(()=>{ Haptics.selection(); this.workspace.setStatusFilter('all'); })
    }.width(Tokens.popupWidth)
  }
  @Builder filterMark() {
    Stack() {
      Circle().width(this.phoneMeasure(23,29)).height(this.phoneMeasure(23,29))
        .fill(this.workspace.dueFilter==='all' && this.workspace.order==='recent' ? Color.Transparent :
          Colors.systemControls ? $r('app.color.phone_filter_mark_fill') : Colors.action)
        .stroke(this.workspace.dueFilter==='all' && this.workspace.order==='recent' ? Colors.link :
          Colors.systemControls ? $r('app.color.phone_filter_mark_fill') : Colors.action).strokeWidth(this.phoneMeasure(1.8,2.3))
      Column({space:this.phoneMeasure(2.1,2.5)}) {
        ForEach([12,8,4],(length:number) => {
          Row().width(this.phoneMeasure(length,length*1.3)).height(this.phoneMeasure(1.6,2.1)).borderRadius(Tokens.radiusCapsule)
            .backgroundColor(this.workspace.dueFilter==='all' && this.workspace.order==='recent' ? Colors.link :
              Colors.systemControls ? $r('app.color.phone_filter_mark_ink') : Colors.onAction)
        },(length:number) => String(length))
      }
    }.accessibilityLevel('no')
  }
  @Builder phoneListControls() {
    Flex({
      wrap: FlexWrap.Wrap,
      alignItems: ItemAlign.Center,
      alignContent: FlexAlign.Center,
      space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) }
    }) {
      Row() {
        ForEach(this.workspace.availableViewModes(),(mode:string) => {
          Button({type:ButtonType.Capsule}) {
            Text(tr(mode==='list' ? 'phone_todo_list' : mode==='board' ? 'kanban_mode_board' : 'calendar'))
              .fontSize(Tokens.typeSize('caption', this.listCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.navigationTextMaxScale)
              .fontColor(this.workspace.viewMode===mode && Colors.systemControls ? $r('app.color.phone_filter_segment_ink') : Colors.ink)
              .fontWeight(this.workspace.viewMode===mode ? 600 : FontWeight.Normal).maxLines(1)
          }.constraintSize({minHeight:27}).padding({left:8,right:8}).backgroundColor(this.workspace.viewMode===mode ?
            Colors.systemControls ? $r('app.color.phone_filter_segment_fill') : Colors.surface : Color.Transparent)
            .geometryTransition(this.workspace.viewMode===mode ? Motion.geometryId('todos.mode', 'active', nativeEnvironment.reduceMotion) : '')
            .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
            .animation(Motion.state(nativeEnvironment.reduceMotion))
            .accessibilitySelected(this.workspace.viewMode===mode).enabled(this.workspace.calendarReady).onClick(() => {
              Haptics.selection();
              if (mode !== 'calendar' || this.workspace.calendarMode !== 'month') this.dayCardOpen = false;
              Motion.run(this.getUIContext(), Motion.state(nativeEnvironment.reduceMotion), () => {
                this.workspace.setViewMode(mode);
              });
            }).id('todos.mode.'+mode)
        },(mode:string) => mode)
      }.constraintSize({minHeight:31}).padding(2).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.control)
      Button({type:ButtonType.Normal}) {
        Row({space:Tokens.spaceXs}) {
          if (this.workspace.effectiveGroup()==='status') SymbolGlyph($r('sys.symbol.list_checkmark'))
            .fontSize(Tokens.cappedFontVp('secondary', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.link]).accessibilityLevel('no')
          else if (this.workspace.effectiveGroup()==='due') SymbolGlyph(Symbols.calendar)
            .fontSize(Tokens.cappedFontVp('secondary', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.link]).accessibilityLevel('no')
          else SymbolGlyph(this.workspace.effectiveGroup()==='direction' ? $r('sys.symbol.pin') : Symbols.folder)
            .fontSize(Tokens.cappedFontVp('secondary', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.link]).accessibilityLevel('no')
          Text(this.groupOptions()[Math.max(0,this.groupIndex())].value)
            .fontSize(Tokens.typeSize('secondary', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
        }
      }.padding({left:Tokens.spaceSm,right:Tokens.spaceSm}).constraintSize({minWidth:Tokens.controlBar,minHeight:Tokens.controlBar}).borderRadius(Tokens.radiusCapsule)
        .backgroundColor(Color.Transparent).accessibilityText(tr('todo_group_by')+' · '+this.groupOptions()[Math.max(0,this.groupIndex())].value)
        .bindMenu(this.groupMenu).id('todos.group')
      if (!this.workspace.usesPersonalTodos()) this.scopeButton()
      if (this.workspace.dueFilter!=='all') Button({type:ButtonType.Capsule}) {
        Row({space:4}) {
          Text('×').fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.onAction).accessibilityLevel('no')
          Text(this.dueFilterLabel(this.workspace.dueFilter)).fontSize(Tokens.typeSize('caption', this.listCompact())).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontWeight(FontWeight.Medium)
            .fontColor(Colors.onAction).maxLines(1)
        }
      }.padding({left:9,right:9}).constraintSize({minWidth:this.phoneMeasure(70,66.7),minHeight:this.phoneMeasure(30,37.3)})
        .backgroundColor(Colors.action).accessibilitySelected(true).accessibilityText(tr('phone_todo_clear_filter').replace('{filter}',this.dueFilterLabel(this.workspace.dueFilter)))
        .onClick(()=>this.workspace.setDueFilter('all')).id('todos.due.clear')
      Button({ type: ButtonType.Capsule }) {
        Text(tr(this.batchSelection.active ? 'done' : 'batch_select_toggle'))
          .fontSize(Tokens.typeSize('caption', this.listCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.batchSelection.active ? Colors.onAction : Colors.link)
          .maxLines(1)
      }
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
      .backgroundColor(this.batchSelection.active ? Colors.action : Colors.control)
      .accessibilityText(tr('batch_select_toggle'))
      .onClick(() => this.toggleTodoBatchMode())
      .id('todos.toolbar.select')
      Button({type:ButtonType.Circle}) { this.filterMark() }
        .width(this.phoneMeasure(44,57.7)).aspectRatio(1).padding(0).backgroundColor(Color.Transparent)
        .accessibilityText(tr('phone_todo_filter_sort')+' · '+this.dueFilterLabel(this.workspace.dueFilter)+' · '+tr('flow_todo_'+this.workspace.order))
        .bindMenu(this.phoneFilters).id('todos.filters')
    }.width('100%').padding({left:16,right:16,top:8,bottom:4})
    Column() {
      Row({space:8}) {
        SymbolGlyph($r('sys.symbol.magnifyingglass')).fontSize(Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.listCompact()))
          .width(this.phoneMeasure(18,25)).fontColor([Colors.secondary]).accessibilityLevel('no')
        TextInput({text:this.workspace.search,placeholder:tr('todo_search')})
          .fontSize(Tokens.typeSize('bodyUi', this.listCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).placeholderColor(Colors.tertiary).placeholderFont({size:Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.listCompact())})
          .backgroundColor(Color.Transparent).padding(0).constraintSize({minHeight:this.phoneMeasure(22,28)}).layoutWeight(1).enterKeyType(EnterKeyType.Search)
          .onFocus(() => this.setTodoSearchFocused(true))
          .onBlur(() => this.setTodoSearchFocused(false))
          .onChange((value:string) => this.workspace.setSearch(value)).id('todos.search')
        if (this.workspace.search) Button({type:ButtonType.Circle}) {
          SymbolGlyph($r('sys.symbol.xmark_circle_fill')).fontSize(Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.secondary])
        }.width(this.phoneMeasure(24,30)).aspectRatio(1).padding(0).backgroundColor(Color.Transparent).accessibilityText(tr('clear'))
          .onClick(()=>this.workspace.setSearch('')).id('todos.search.clear')
      }.width('100%').constraintSize({minHeight:this.phoneMeasure(40,52.7)}).padding({left:12,right:12}).backgroundColor(Colors.control).borderRadius(Tokens.radiusCapsule)
        .onClick(() => { try { this.getUIContext().getFocusController().requestFocus('todos.search'); } catch (_) {} })
      if (this.hiddenWaitingCount) Row({space:8}) {
        SymbolGlyph($r('sys.symbol.exclamationmark_message')).fontSize(Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.listCompact()))
          .fontColor([$r('app.color.todo_notice_mark')]).accessibilityLevel('no')
        Column({space:4}) {
          Text(tr('phone_todo_list_hidden').replace('{count}',String(this.hiddenWaitingCount)).replace('{filter}',this.dueFilterLabel(this.workspace.dueFilter)))
            .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals).lineHeight(this.phoneMeasure(18,25.3)+'vp').fontColor(Colors.secondary).width('100%')
          Button({type:ButtonType.Normal}) {
            Text(tr('phone_todo_show_all')).fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(this.phoneMeasure(18,25.3)+'vp').fontColor(Colors.link)
          }.padding(0).backgroundColor(Color.Transparent).alignSelf(ItemAlign.Start).onClick(()=>this.workspace.setDueFilter('all')).id('todos.due.show_all')
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
      }.width('100%').padding({left:12,right:12,top:8,bottom:8}).alignItems(VerticalAlign.Top).margin({top:this.phoneMeasure(10.3,8)})
        .backgroundColor($r('app.color.todo_notice_fill'))
        .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(nativeEnvironment.dark),radius:Tokens.radiusCard})
        .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark)).id('todos.due.hidden')
      if (this.workspace.outOfScopeTodoTitle && this.workspace.scopeFilter !== 'all') {
        Column() {
          this.scopeRecoveryBanner()
        }.width('100%').margin({ top: Tokens.spaceS })
      }
    }.width('100%').padding({left:this.todoSidePadding(),right:this.todoSidePadding(),top:this.phoneMeasure(10,8),bottom:this.hiddenWaitingCount ? 8 : this.phoneMeasure(10.3,8)})
  }
  @Builder listContent() {
    Stack({ alignContent: Alignment.Bottom }) {
    Column() {
      if (this.phoneList && !this.hubMode()) this.phoneListControls()
      else Column() {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceSm), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
        this.modePicker()
        Button({type:ButtonType.Capsule}) {
          Row({space:5}) {
            Text(this.groupOptions()[Math.max(0,this.groupIndex())].value)
              .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.ink)
              .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
            SymbolGlyph(Symbols.down).fontSize('10vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          }
        }.padding({left:12,right:12}).constraintSize({minHeight:Tokens.controlBar}).backgroundColor(Colors.surface).bindMenu(this.listFilters).id('todos.group')
        if (!this.workspace.usesPersonalTodos()) this.scopeButton()
        if (this.workspace.dueFilter !== 'all') Button(this.dueFilterLabel(this.workspace.dueFilter) + ' ×', {type:ButtonType.Capsule})
          .fontColor(Colors.onAction).backgroundColor(Colors.action)
          .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .constraintSize({minHeight:Tokens.controlBar}).padding({left:12,right:12})
          .onClick(() => this.workspace.setDueFilter('all')).id('todos.due.clear')
        Button({ type: ButtonType.Capsule }) {
          Text(tr(this.batchSelection.active ? 'done' : 'batch_select_toggle'))
            .fontSize(Tokens.typeSize('caption', this.listCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.batchSelection.active ? Colors.onAction : Colors.link)
            .maxLines(1)
        }
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(this.batchSelection.active ? Colors.action : Colors.surface)
        .accessibilityText(tr('batch_select_toggle'))
        .onClick(() => this.toggleTodoBatchMode())
        .id('todos.toolbar.select')
        Badge({ count: (!this.hubMode() && this.workspace.statusFilter !== 'all' ? 1 : 0) + (this.workspace.effectiveGroup() !== 'status' ? 1 : 0) + (this.workspace.dueFilter !== 'all' ? 1 : 0) + (this.workspace.order !== 'recent' ? 1 : 0),
          style: { color: Colors.onAction, badgeColor: Colors.action, borderWidth: 0, borderColor: Color.Transparent, badgeSize: 17, fontSize: '11vp' } }) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.filter).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }
          .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('todo_filter_status') + ' · ' + this.statusOptions()[this.statusIndex()].value + ' · ' + this.groupOptions()[Math.max(0, this.groupIndex())].value)
          .bindMenu(this.listFilters).id('todos.filters')
        }
        if (!this.phoneList) Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.plus).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }.attributeModifier(ButtonStyles.chrome).accessibilityText(tr('add')).onClick(() => { Haptics.impactMedium(); this.workspace.startCreate(); }).id('todos.add')
      }.width('100%').padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.inset, bottom: Tokens.gap })
      Search({value:this.workspace.search,placeholder:tr('todo_search')})
        .textFont({size:Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.listCompact())})
        .placeholderFont({size:Tokens.cappedFontVp('bodyUi', nativeEnvironment.fontScale, this.listCompact())})
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi')).width('100%').constraintSize({minHeight:Math.max(40,Math.ceil(24*Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(17)))+8)})
        .padding({left:Tokens.page,right:Tokens.page})
        .onFocus(() => this.setTodoSearchFocused(true))
        .onBlur(() => this.setTodoSearchFocused(false))
        .onChange((value:string) => this.workspace.setSearch(value)).id('todos.search')
      if (this.hiddenWaitingCount) Column({space:4}) {
        Row({space:8}) {
          SymbolGlyph(Symbols.inbox).fontSize('16vp').fontColor([Colors.needs])
          Text(tr('phone_todo_waiting_hidden').replace('{count}',String(this.hiddenWaitingCount))
            .replace('{filter}',this.dueFilterLabel(this.workspace.dueFilter)))
            .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals).fontColor(Colors.ink).layoutWeight(1)
        }.width('100%')
        Button(tr('project_show_all'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.link)
          .alignSelf(ItemAlign.Start).constraintSize({minHeight:Math.max(36,Math.ceil(22*Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(17)))+8)}).padding({left:6,right:6}).onClick(() => this.workspace.setDueFilter('all')).id('todos.due.show_all')
      }.width('100%').padding({left:13,right:10,top:6,bottom:6}).constraintSize({minHeight:44})
        .backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard).margin({top:6}).id('todos.due.hidden')
      if (this.workspace.outOfScopeTodoTitle && this.workspace.scopeFilter !== 'all') {
        Column() {
          this.scopeRecoveryBanner()
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS })
      }
      }.width('100%')
      if (this.hubMode() && !this.workspace.hubCalm() && !this.workspace.search.trim()) this.hubChoiceBar()
      if (this.workspace.error) Text(tr(this.workspace.error))
        .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset).width('100%')
      Refresh({ refreshing: $$this.refreshing }) {
      List({space:this.todoColumns() > 1 ? 10 : (this.phoneList && !this.hubMode() ? 6 : 8)}) {
        if (this.workspace.loading && !this.refreshing && !this.workspace.items.length) ListItemGroup() {
          ListItem() {
            PersonaSkeleton({ variant: 'list_row', rows: 4, identity: 'todos.skeleton' })
          }
        }
        ForEach(this.sectionBindings, (section: BoundTodoSection) => {
          ListItemGroup({ header: () => this.sectionHeader(section), space: this.todoColumns() > 1 ? 10 : 0 }) {
            if (this.sectionOpen(section.value)) {
              if (this.batchSelection.active) {
                ForEach(section.rows, (binding: BoundRow<TodoWorkspaceGroup>) => this.todoRow(binding, section),
                  (binding: BoundRow<TodoWorkspaceGroup>) => binding.key + ':sel:' + (isBatchItemSelected(this.batchSelection, binding.value.lead.id) ? '1' : '0') + ':' + (this.focusedTodoId() === binding.value.lead.id ? 'f' : '0'))
              } else {
                ForEach(section.rows, (binding: BoundRow<TodoWorkspaceGroup>) => this.todoRow(binding,section),
                  (binding: BoundRow<TodoWorkspaceGroup>) => binding.key)
              }
            }
          }.id(section.key)
        }, (section: BoundTodoSection) => this.todoSectionKey(section))
        if (this.dueMode() && this.dueUndatedTotal > 0) ListItemGroup() {
          ListItem() {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph(Symbols.calendar)
                .fontSize('12vp')
                .fontColor([Colors.secondary])
                .accessibilityLevel('no')
              Text(tr('todo_due_undated_footer').replace('{count}', String(this.dueUndatedTotal)))
                .fontSize(Tokens.typeSize('caption', this.listCompact()))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .fontFeature(Tokens.tabularNumerals)
            }
            .width('100%')
            .padding({ left: this.phoneList ? 20 : 8, right: 8, top: Tokens.spaceSm, bottom: Tokens.spaceS })
            .id('todos.due.undated_footer')
          }
        }
        if (!this.sectionBindings.length && !this.workspace.loading) ListItemGroup() {
          ListItem() {
            PersonaEmptyState({
              symbol: this.workspace.search ? Symbols.search : $r('sys.symbol.list_checkmark'),
              title: this.workspace.search ? tr('craft_empty_search_title') : tr('craft_empty_todos_title'),
              message: this.workspace.search ? tr('craft_empty_search_hint') : tr('craft_empty_todos_hint'),
              actionLabel: this.workspace.search
                ? tr('craft_empty_clear_search')
                : (this.workspace.scopeFilter !== 'all' && this.workspace.items.length > 0 ? tr('todo_scope_show_all') : tr('refresh')),
              identity: 'todos.empty',
              onAction: () => {
                if (this.workspace.search) {
                  this.workspace.setSearch('');
                } else if (this.workspace.scopeFilter !== 'all' && this.workspace.items.length > 0) {
                  this.workspace.setScopeFilter('all');
                } else {
                  void this.workspace.refresh();
                }
              }
            })
          }
        }
      }.cachedCount(this.model.listCachedCount('todos', this.env.activePaneCount)).lanes(this.todoColumns(), workspaceGridGutter(this.todoColumns()))
        .width('100%').height('100%').padding({ left: this.todoSidePadding(), right: this.todoSidePadding(), bottom: this.batchSelection.active ? 156 : Tokens.inset })
      }.layoutWeight(1).width('100%').onRefreshing(() => {
        this.refreshing = true;
        this.workspace.refresh().finally(() => { this.refreshing = false; });
      })
    }.width('100%').height('100%').backgroundColor(Colors.grouped)
      .onAreaChange((_:Area,area:Area)=>{ const w=Number(area.width); if (Number.isFinite(w) && w>0 && Math.abs(w-this.listWidth)>0.5) this.listWidth=w; })
      .onBlur(() => { this.shiftHeld = false; })
      .onKeyEvent((event: KeyEvent) => this.handleTodoListKey(event))

    if (this.batchSelection.active) {
      Column({ space: Tokens.spaceS }) {
        this.batchRescheduleStrip()
        BatchSelectionBar({
          selectedCount: this.batchSelection.selectedIds.length,
          totalCount: this.visibleTodoIds().length,
          busy: this.batchBusy || this.workspace.saving,
          actions: this.todoBatchActions(),
          barIdentity: 'todos.batch.bar',
          onSelectAll: () => { this.batchSelection = selectAllBatchItems(this.visibleTodoIds()); },
          onClearAll: () => { this.batchSelection = clearBatchItems(this.batchSelection); },
          onCancel: () => { this.batchSelection = exitBatchSelection(); this.batchRescheduleOpen = false; this.shiftHeld = false; },
          onAction: (actionId: string) => { this.handleTodoBatchAction(actionId); }
        })
      }
      .width('100%')
      .padding({ left: this.todoSidePadding(), right: this.todoSidePadding(), bottom: Tokens.spaceM })
      .alignItems(HorizontalAlign.Center)
    }
    }.width('100%').height('100%')
  }

  @Builder agentRow(binding: BoundRow<TodoWorkspaceAgent>) {
    if (binding.value.isActive()) {
      ListItem() { this.agentContent(binding) }.onClick(() => this.onOpen(this.workspace.agentSession(binding.value)))
        .bindContextMenu(this.agentMenu(binding), ResponseType.LongPress)
        .id('todo.agent.' + binding.value.machineId + '.' + binding.value.sessionId)
    } else {
      ListItem() { this.agentContent(binding) }.onClick(() => this.onOpen(this.workspace.agentSession(binding.value)))
        .id('todo.agent.' + binding.value.machineId + '.' + binding.value.sessionId)
    }
  }

  @Builder agentContent(binding: BoundRow<TodoWorkspaceAgent>) {
    ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title || tr('agent'),
      secondaryText: this.workspace.machineName(binding.value.machineId) + ' · ' +
        tr(todoAgentStateLabel(this.workspace.agentState(binding.value))) }) })
  }

  @Builder agentMenu(binding: BoundRow<TodoWorkspaceAgent>) {
    Menu() { MenuItem({ content: tr('todo_unlink_agent') }).enabled(!this.workspace.targetGone)
      .onClick(() => this.confirmUnlinkAgent(this.workspace.selected, binding.value)) }
  }

  @Builder spaceRow(binding: BoundRow<TodoWorkspaceSpace>) {
    ListItem() {
      ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.space,
        secondaryText: this.workspace.machineName(binding.value.machineId) }) })
    }.bindContextMenu(this.spaceMenu(binding), ResponseType.LongPress)
      .id('todo.space.' + binding.value.machineId + '.' + binding.value.space)
  }

  @Builder spaceMenu(binding: BoundRow<TodoWorkspaceSpace>) {
    Menu() { MenuItem({ content: tr('todo_remove_project') }).enabled(!this.workspace.targetGone)
      .onClick(() => this.confirmUnlinkSpace(this.workspace.selected, binding.value)) }
  }

  private detailState():string {
    const todo=this.workspace.selected;
    if (this.hubMode()) return tr(todoHubLabel(this.workspace.hubSection(todo,this.clock)));
    if (todo.startError) return tr('phone_todo_did_not_start');
    const state=this.workspace.state(todo);
    return tr(['needs_you','working'].includes(state) ? state : 'todo_state_'+state);
  }
  private detailStatusLine():string {
    const todo=this.workspace.selected,line=this.hubMode() ? todo.hubView?.line || '' : '';
    return line && ![todo.notes,todo.startError,todo.doneReason].includes(line) ? line : '';
  }

  @Monitor('env.safeBottomPx') safeBottomChanged(): void {
    this.measureFooter();
  }

  private measureFooter(): void {
    const next = nativeSheetInset(this.getUIContext(), 'todo.detail.footer', this.env.safeBottomPx);
    if (Math.abs(next - this.footerInset) > 0.5) {
      this.footerInset = next;
    }
  }

  private detailFooterHeight():number { return PhoneStyle.formSize(46,60.3,nativeEnvironment.fontScale); }
  private detailBottomReserve(): number {
    const footerSpan = this.stackFooter()
      ? this.detailFooterHeight() * 2 + 32
      : this.detailFooterHeight() + 28;
    return footerSpan + 32 + this.footerInset;
  }
  private detailFooterFogHeight(): number {
    const footerSpan = this.stackFooter() ? this.detailFooterHeight() * 2 : this.detailFooterHeight();
    return footerSpan + 26 + this.footerInset;
  }
  private footerWords(handoff:boolean):string {
    if (handoff) return tr(this.workspace.usesPersonalTodos() ? 'personal_todos_delegate' : 'todo_detail_hand_to_agent');
    return tr(this.workspace.selected.isDone() && !this.workspace.selected.startError ? 'reopen' : 'todo_detail_done');
  }
  private stackFooter():boolean {
    if (this.workspace.selected.isDone() || this.workspace.selected.scheduleOnly) return false;
    const ui=this.getUIContext(), available=(Math.min(680,this.detailWidth)-42)/2;
    return [this.footerWords(true),this.footerWords(false)].some((text:string) =>
      ui.px2vp(ui.getMeasureUtils().measureText({textContent:text,fontSize:Tokens.cappedFontVp('buttonSecondary', nativeEnvironment.fontScale, this.detailCompact()),fontWeight:600}))+38>available);
  }

  @Builder detailFooterAction(handoff:boolean) {
    Button({type:ButtonType.Capsule}) {
      Row({space:5}) {
        SymbolGlyph(handoff ? $r('sys.symbol.paperplane') : this.workspace.selected.isDone() ? $r('sys.symbol.arrow_counterclockwise') : Symbols.check)
          .fontSize(Tokens.cappedFontVp('buttonSecondary', nativeEnvironment.fontScale, this.detailCompact()))
          .fontColor([handoff && !this.workspace.hasActiveSubtasks(this.workspace.selected) ? Colors.onAction : Colors.ink])
        Text(this.footerWords(handoff))
          .fontSize(Tokens.typeSize('buttonSecondary', this.detailCompact()))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .fontWeight(600)
          .fontColor(handoff && !this.workspace.hasActiveSubtasks(this.workspace.selected) ? Colors.onAction : Colors.ink).maxLines(1)
          .textOverflow({overflow:TextOverflow.Ellipsis})
      }.justifyContent(FlexAlign.Center).width('100%')
    }.width('100%').constraintSize({minHeight:this.detailFooterHeight()}).padding({left:10,right:10}).backgroundColor(handoff && !this.workspace.hasActiveSubtasks(this.workspace.selected) ? Colors.action : Colors.surface)
      .border({width:handoff && !this.workspace.hasActiveSubtasks(this.workspace.selected) ? 0 : PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(nativeEnvironment.dark),radius:this.detailFooterHeight()/2})
      .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark)).enabled(this.workspace.detailEditable() && !this.workspace.saving)
      .onClick(() => { Haptics.impactMedium(); if (handoff) void this.handOffTodo(this.workspace.selected, false); else this.changeCompletion(); })
      .id(handoff ? 'todo.handToAgent' : 'todo.toggleDone')
  }

  @Builder detailFooter() {
    if (this.workspace.selected.scheduleOnly) Row() {
      Button(tr('card_action_open_task'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.primary)
        .constraintSize({ minHeight: this.detailFooterHeight() })
        .width('100%')
        .enabled(!this.workspace.saving)
        .onClick(() => {
          const item = this.workspace.selected;
          if (this.workspace.isSelected(item)) this.openCoreTask(item.id, item.manager, item.title);
        })
    }.width('100%').constraintSize({maxWidth:680}).padding({left:16,right:16,bottom:14+this.footerInset})
      .onAreaChange((_before: Area, _after: Area): void => this.measureFooter()).id('todo.detail.footer')
    else if (this.stackFooter()) Column({space:8}) {
      this.detailFooterAction(true)
      this.detailFooterAction(false)
    }.width('100%').constraintSize({maxWidth:680}).padding({left:16,right:16,bottom:14+this.footerInset})
      .onAreaChange((_before: Area, _after: Area): void => this.measureFooter()).id('todo.detail.footer')
    else Row({space:10}) {
      if (!this.workspace.selected.isDone()) Row() { this.detailFooterAction(true) }.layoutWeight(1)
      Row() { this.detailFooterAction(false) }.layoutWeight(1)
    }.width('100%').constraintSize({maxWidth:680}).padding({left:16,right:16,bottom:14+this.footerInset})
      .onAreaChange((_before: Area, _after: Area): void => this.measureFooter()).id('todo.detail.footer')
  }

  private ownerDecisionHash(todo: TodoWorkspaceItem): string {
    return decisionContentHash(decisionInputFromRawAsk(todo.id, todo.title, todo.ask, todo.askAskedAt()));
  }

  @Builder ownerDecisionSection(todo: TodoWorkspaceItem) {
    Column({ space: Tokens.spaceS }) {
      Text(tr('second_opinion_owner_decision_section'))
        .fontSize(Tokens.typeSize('sectionHeader', this.detailCompact()))
        .minFontScale(Tokens.typeMinScale('sectionHeader'))
        .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
        .fontWeight(600)
        .fontColor(Colors.needs)
        .width('100%')

      if (todo.askHeadline() || todo.askQuestion()) {
        Text(todo.askHeadline() || todo.askQuestion())
          .fontSize(Tokens.typeSize('cardTitle', this.detailCompact()))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .width('100%')
      }

      if (todo.askQuestion() && todo.askHeadline() && todo.askQuestion() !== todo.askHeadline()) {
        Text(todo.askQuestion())
          .fontSize(Tokens.typeSize('secondary', this.detailCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .width('100%')
      }

      if (todo.askDetail()) {
        Text(todo.askDetail())
          .fontSize(Tokens.typeSize('secondary', this.detailCompact()))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .width('100%')
      }

      if (todo.askWhyOwner()) {
        Text(tr('second_opinion_why_owner_label').replace('{text}', todo.askWhyOwner()))
          .fontSize(Tokens.typeSize('caption', this.detailCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }

      if (todo.askCostOfWaiting()) {
        Text(tr('second_opinion_cost_of_waiting_label').replace('{text}', todo.askCostOfWaiting()))
          .fontSize(Tokens.typeSize('caption', this.detailCompact()))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }

      if (supportsSecondOpinion(this.model.features)) {
        SecondOpinionPanel({
          model: this.model,
          kind: 'decision',
          todoId: todo.id,
          decisionTitle: todo.title,
          decisionAsk: todo.ask,
          askedAt: todo.askAskedAt(),
          currentHash: this.ownerDecisionHash(todo),
          manager: todo.manager,
          readOnly: !this.workspace.detailEditable(),
          idPrefix: 'todo.detail.second_opinion.' + todo.id
        })
      }
    }
    .alignItems(HorizontalAlign.Start)
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(nativeEnvironment.dark), radius: PhoneStyle.cardRadius })
    .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark))
    .id('todo.detail.owner_decision')
  }

  @Builder detailContent() {
    Stack({alignContent:Alignment.Bottom}) {
      Scroll() {
        if (this.workspace.selected.id) Column({ space: Tokens.page }) {
          PhoneTodoDetailForm({workspace:this.workspace, editor:this.detailEditor,locale:this.dateLocale(),now:this.clock,
            status:this.detailState(), statusLine:this.detailStatusLine(),statusMenu:():void=>this.todoMenu(this.workspace.selected),tone:Colors.link,
            onOpenSubtask:(child:TodoWorkspaceItem)=>{ this.onOpenResource(this.workspace.todoResource(child)); },
            onLink:(address:string)=>{ this.openDeliverableLink(address); }})
          TodoStageBar({
            stage: this.workspace.selected.stage,
            stageKind: this.workspace.selected.stageKind,
            done: this.workspace.selected.isDone()
          })
          this.todoWaitSection(this.workspace.selected)
          if (this.workspace.selected.hasOpenOwnerDecision()) {
            this.ownerDecisionSection(this.workspace.selected)
          }
          if (Object.keys(Wire.object(this.workspace.selected.ask, 'suggestion')).length > 0) {
            RuleSuggestionBar({
              model: this.model,
              rawSuggestion: Wire.object(this.workspace.selected.ask, 'suggestion'),
              cardKey: 'todo|' + this.workspace.selected.id + '|' + Wire.text(this.workspace.selected.ask, 'asked_at'),
              manager: this.workspace.selected.manager,
              onSettled: () => { this.workspace.refresh().catch(() => undefined); }
            })
          }
          Column({space:6}) {
            Row() {
              Text(tr('todo_detail_notes')).fontSize(Tokens.typeSize('sectionHeader', this.detailCompact()))
                .minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader'))
                .fontWeight(600).fontColor(Colors.secondary).layoutWeight(1)
              Button({type:ButtonType.Circle}) { SymbolGlyph(Symbols.edit).fontSize('16vp').fontColor([Colors.link]) }
                .padding(0).width(28).height(28).responseRegion(ButtonStyles.touchRegion(28))
                .backgroundColor(Color.Transparent).accessibilityText(tr('edit')).id('todo.notes.edit')
                .enabled(!this.workspace.selected.scheduleOnly && this.workspace.detailEditable() && !this.workspace.saving)
                .onClick(() => this.workspace.beginEdit(this.workspace.selected))
            }.width('100%')
            if (this.workspace.selected.notes) MarkdownText({text:this.workspace.selected.notes,chatReply:true,onLink:(address:string) => this.onLink(address)})
            else Text(tr('todo_detail_empty_notes')).fontSize(Tokens.typeSize('secondary', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary)
          }.alignItems(HorizontalAlign.Start).width('100%').padding(16).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.cardBorder(nativeEnvironment.dark),radius:PhoneStyle.cardRadius})
            .shadow(PhoneStyle.cardElevation(nativeEnvironment.dark))
          if (this.workspace.usesPersonalTodos()) {
            if (!this.workspace.selected.scheduleOnly) {
              Button({ type: ButtonType.Circle }) {
                Image($r('sys.media.ohos_ic_public_more')).width(Tokens.symbol).height(Tokens.symbol).fillColor(Colors.link)
              }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('more')).bindTips(tr('more'))
                .enabled(!this.workspace.saving && !this.workspace.targetGone)
                .bindMenu(this.todoMenu(this.workspace.selected))
            }
          } else {
            TodoDecisionsSection({
              model: this.model,
              todo: this.workspace.selected,
              editable: this.workspace.detailEditable() && !this.workspace.saving,
              onChanged: () => { this.workspace.refresh().catch(() => undefined); },
              onLink: (address: string) => { this.openDeliverableLink(address); }
            })
          }
          if (this.workspace.selected.project) {
            Row() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: this.workspace.projectTitle(this.workspace.selected) }) }) }
              .onClick(() => this.openProject())
          }
          if (this.workspace.threadTitle(this.workspace.selected)) {
            Row() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: this.workspace.threadTitle(this.workspace.selected) }) }) }
              .onClick(() => this.openThread())
          }
          if (shouldShowDerivedTodoLineage(this.derivedNavEnabled, !!this.workspace.sourceResource(this.workspace.selected))) {
            Row() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('todo_source_conversation') }) }) }
              .onClick(() => this.openSource())
          }
          ForEach(this.lineageRowBindings, (binding: BoundRow<ResourceRow>) => {
            Row() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title || tr('todo_related') }) }) }
              .onClick(() => this.onOpenResource(binding.value))
          }, (binding: BoundRow<ResourceRow>) => binding.key)
          ForEach(this.relatedTodoBindings, (binding: BoundRow<TodoWorkspaceItem>) => {
            Row() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: binding.value.title }) }) }
              .onClick(() => this.onOpenResource(this.workspace.todoResource(binding.value)))
          }, (binding: BoundRow<TodoWorkspaceItem>) => binding.key)

          if (this.spaceBindings.length) {
            Text(tr('todo_projects')).fontSize(Tokens.typeSize('sectionHeader', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader')).fontWeight(600).width('100%')
            List() { ForEach(this.spaceBindings, (binding: BoundRow<TodoWorkspaceSpace>) => this.spaceRow(binding),
              (binding: BoundRow<TodoWorkspaceSpace>) => binding.key) }.height(Math.min(300, Tokens.touch * this.spaceBindings.length))
          }

          if (this.activeAgentBindings.length || this.previousAgentBindings.length || !this.workspace.selected.isDone() && this.workspace.candidateSessions().length)
            Text(tr('todo_agents')).fontSize(Tokens.typeSize('sectionHeader', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('sectionHeader')).maxFontScale(Tokens.typeMaxScale('sectionHeader')).fontWeight(600).width('100%')
          ForEach(this.activeAgentBindings, (binding: BoundRow<TodoWorkspaceAgent>) => this.agentRow(binding),
            (binding: BoundRow<TodoWorkspaceAgent>) => binding.key)
          if (this.previousAgentBindings.length) {
            Row() { ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('todo_previously_involved') }) }) }
              .onClick(() => { this.previousAgentsOpen = !this.previousAgentsOpen; })
            if (this.previousAgentsOpen) {
              ForEach(this.previousAgentBindings, (binding: BoundRow<TodoWorkspaceAgent>) => this.agentRow(binding),
                (binding: BoundRow<TodoWorkspaceAgent>) => binding.key)
            }
          }

          if (!this.workspace.usesPersonalTodos() && !this.workspace.selected.isDone()) {
            if (this.workspace.candidateSessions().length) {
              Select(this.sessionOptions()).attributeModifier(SelectStyles.inline).selected(Math.max(0, this.workspace.candidateSessions().findIndex((row: ResourceRow) => this.sessionKey(row) === this.workspace.selectedAgentKey)))
                .value(this.selectedSession()?.title || tr('todo_choose_agent'))
                .onSelect((index: number) => this.selectSession(index))
                .accessibilityText(tr('todo_choose_agent')).width('100%')
              Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('todo_link_agent')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('todo_link_agent', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('todo_link_agent')).bindTips(tr('todo_link_agent')).enabled(!!this.selectedSession() && !this.workspace.saving && !this.workspace.targetGone)
                .onClick(() => this.confirmLinkAgent(this.workspace.selected))
            }
            Button({ type: ButtonType.Circle }) { Image($r('sys.media.ohos_ic_public_more')).width(Tokens.symbol).height(Tokens.symbol).fillColor(Colors.link) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('more')).bindTips(tr('more')).bindMenu(this.advancedMenu)
              .enabled(!this.workspace.saving && !this.workspace.targetGone)
            if (this.workspace.spaceChoices().length) {
              Select(this.spaceOptions()).attributeModifier(SelectStyles.inline).selected(Math.max(0, this.workspace.spaceChoices().findIndex((item: TodoWorkspaceSpaceChoice) => this.choiceKey(item) === this.workspace.selectedSpaceKey)))
                .value(this.selectedSpace()?.label || tr('todo_choose_project'))
                .onSelect((index: number) => this.selectSpace(index))
                .accessibilityText(tr('todo_choose_project')).width('100%')
              Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('todo_link_project')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('todo_link_project', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('todo_link_project')).bindTips(tr('todo_link_project')).enabled(!!this.selectedSpace() && !this.workspace.saving && !this.workspace.targetGone)
                .onClick(() => this.confirmLinkSpace(this.workspace.selected))
            }
          }
          if (this.workspace.error) Text(tr(this.workspace.error))
            .fontSize(Tokens.typeSize('secondary', this.detailCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('app.color.persona_danger')).width('100%')
        }.alignItems(HorizontalAlign.Start).padding({left:16,right:16,top:16,bottom:this.detailBottomReserve()}).width('100%')
        else Text(tr(this.detailEmptyKey()))
          .fontSize(Tokens.typeSize('secondary', this.detailCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .padding(Tokens.page).width('100%')
      }.align(Alignment.TopStart).height('100%').width('100%')
      if (this.workspace.selected.id) {
        Row()
          .width('100%')
          .height(this.detailFooterFogHeight())
          .linearGradient({
            direction: GradientDirection.Bottom,
            colors: [
              [Colors.groupedTransparent, 0],
              [Colors.grouped, 0.48],
              [Colors.grouped, 1]
            ]
          })
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id('todo.detail.footer_fog')
        this.detailFooter()
      }
    }.width('100%').height('100%').backgroundColor(Colors.grouped)
      .onAreaChange((_:Area,area:Area)=>{this.detailWidth=Number(area.width);})
  }

  private clearNlpPrefill(): void {
    if (this.nlpTimer !== -1) {
      clearTimeout(this.nlpTimer);
      this.nlpTimer = -1;
    }
    this.nlpGeneration++;
    this.nlpPrefill = undefined;
  }

  @Monitor('workspace.editorOpen', 'workspace.selected')
  private editorSelectionChanged(): void {
    if (!this.workspace.editorOpen || this.workspace.selected.id) {
      this.clearNlpPrefill();
    }
  }

  private scheduleNlpExtraction(title: string): void {
    if (this.nlpTimer !== -1) {
      clearTimeout(this.nlpTimer);
      this.nlpTimer = -1;
    }
    if (this.workspace.selected.id || !this.workspace.editorOpen || title.trim().length < 3) {
      this.nlpPrefill = undefined;
      return;
    }
    const gen = ++this.nlpGeneration;
    this.nlpTimer = setTimeout(() => {
      this.nlpTimer = -1;
      NativeNlpEntities.extractTodoPrefill(title).then((prefill: TodoEntityPrefill) => {
        if (gen !== this.nlpGeneration || !this.workspace.editorOpen || this.workspace.selected.id) return;
        this.nlpPrefill = (prefill.dueDate || prefill.dueAt || prefill.location) ? prefill : undefined;
      }).catch(() => {
        if (gen === this.nlpGeneration) this.nlpPrefill = undefined;
      });
    }, 250);
  }

  @Builder editor() {
    Column({ space: Tokens.page }) {
      if (!this.workspace.selected.id && Number.isFinite(this.workspace.selected.due))
        Text(tr('flow_todo_due')+' · '+this.dueTitle(this.workspace.selected))
          .fontSize(Tokens.typeSize('secondary', this.detailCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals).fontColor(Colors.secondary).width('100%').id('todos.calendar.create_due')
      TextInput({ text: this.workspace.titleDraft, placeholder: tr('title') })
        .fontSize(Tokens.typeSize('bodyUi', this.detailCompact())).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => {
          this.workspace.setTitleDraft(value);
          this.scheduleNlpExtraction(value);
        })
        .id('todos.title')
      if (!this.workspace.selected.id && this.nlpPrefill && (this.nlpPrefill.dueDate || this.nlpPrefill.dueAt || this.nlpPrefill.location)) {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          if (this.nlpPrefill.dueAt || this.nlpPrefill.dueDate) {
            Text(tr('nlp_detected_due').replace('{value}', this.nlpPrefill.dueAt ? this.nlpPrefill.dueAt.slice(0, 16).replace('T', ' ') : this.nlpPrefill.dueDate))
              .fontSize(Tokens.typeSize('caption', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.link)
              .padding({ left: 10, right: 10, top: 6, bottom: 6 })
              .margin({ right: Tokens.spaceS, bottom: 4 })
              .backgroundColor(Colors.selection)
              .borderRadius(Tokens.radiusCapsule)
              .id('todos.nlp.due')
          }
          if (this.nlpPrefill.location) {
            Text(tr('nlp_detected_location').replace('{value}', this.nlpPrefill.location))
              .fontSize(Tokens.typeSize('caption', this.detailCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.ink)
              .padding({ left: 10, right: 10, top: 6, bottom: 6 })
              .margin({ right: Tokens.spaceS, bottom: 4 })
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusCapsule)
              .id('todos.nlp.location')
          }
          Button(tr('nlp_apply_prefill'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: 14, right: 14 })
            .margin({ bottom: 4 })
            .fontSize(Tokens.typeSize('caption', this.detailCompact()))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.onAction)
            .backgroundColor(Colors.action)
            .onClick(() => {
              const found = this.nlpPrefill;
              if (!found) return;
              Haptics.tap();
              this.workspace.applyNlpPrefill(found.dueDate, found.dueAt, found.location, tr('nlp_location_note_prefix'));
              this.nlpPrefill = undefined;
            })
            .id('todos.nlp.apply')
        }
        .width('100%')
      }
      TextArea({ text: this.workspace.notesDraft, placeholder: tr('todo_notes') })
        .fontSize(Tokens.typeSize('bodyReading', this.detailCompact())).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .onChange((value: string) => this.workspace.setNotesDraft(value))
        .constraintSize({ minHeight: Tokens.inputExpanded }).id('todos.notes')
      if (this.workspace.error) Text(tr(this.workspace.error))
        .fontSize(Tokens.typeSize('secondary', this.detailCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).width('100%')
      Row({ space: Tokens.gap }) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('save')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('save', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('save')).bindTips(tr('save'))
          .enabled(!this.workspace.saving && !this.workspace.targetGone && !!this.workspace.titleDraft.trim())
          .onClick(() => { Haptics.impactMedium(); this.workspace.save().catch(() => undefined); }).id('todos.save')
      }.width('100%').justifyContent(FlexAlign.End)
    }.padding(Tokens.page).width('100%')
  }

  @Builder dayCardSheet() {
    TodoCalendarDayCard({
      workspace: this.workspace,
      model: this.model,
      dayMs: this.dayCardDayMs,
      locale: this.dateLocale(),
      clock: this.clock,
      systemEvents: this.calendarSystemEvents,
      focusedId: this.dayCardFocusedId,
      onShowDay: (dayMs: number) => {
        this.dayCardOpen = false;
        this.workspace.setCalendar(true, 'day', dayMs);
      },
      onClose: () => {
        this.dayCardOpen = false;
      },
      onOpenAgent: (agentRow: ResourceRow) => {
        this.dayCardOpen = false;
        this.onOpen(agentRow);
      },
      onOpenFullDetail: (todo: TodoWorkspaceItem) => {
        this.dayCardOpen = false;
        this.onOpenResource(this.workspace.todoResource(todo));
      },
      onLink: (address: string) => {
        this.dayCardOpen = false;
        this.openDeliverableLink(address);
      }
    })
  }

  build() {
    Stack() {
      Column() {
        if (this.list && this.coreTasksSwitcherEnabled() && this.personalTodosEnabled()) {
          Row({ space: Tokens.spaceS }) {
            this.kernelSplitSwitcher()
          }
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceXs })
          .justifyContent(FlexAlign.Center)
        }
        if (this.isCoreTasksTabActive()) {
          CoreTasksView({
            model: this.model, placementFormFactor: this.placementFormFactor,
            visible: this.visible,
            createRevision: this.coreTaskCreateRevision,
            initialTaskId: this.row?.id || '',
            initialTaskManager: this.row?.manager || '',
            directDetailOnly: !this.list,
            onTitle: (title: string) => {
              if (!this.list && title) {
                this.onTitle(title);
              }
            },
            onFallbackPersonal: () => {
              if (this.personalTodosEnabled() && !this.list && this.row && this.row.kind !== 'task' && Wire.text(this.row.data(), 'item_type').trim().toLowerCase() !== 'task') {
                this.tasksKernelSplitTab = 'personal_todos';
                if (this.pageAvailable && !this.workspaceInitialized && !this.workspaceOpening) {
                  this.openWorkspace();
                }
              }
            },
            onLink: (address: string) => { this.onLink(address); },
            onScopedLink: (address: string, manager: string) => { this.openDeliverableLink(address, manager); },
            onHandOffNewAgent: (taskRow: ResourceRow) => { this.onCreateAgent(taskRow); }
          }).layoutWeight(1)
        } else if (this.list && this.workspace.viewMode === 'board') {
          Column({ space: 0 }) {
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              this.modePicker()
              this.scopeButton()
            }
            .width('100%')
            .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS })
            if (this.workspace.outOfScopeTodoTitle && this.workspace.scopeFilter !== 'all') {
              Column() {
                this.scopeRecoveryBanner()
              }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs })
            }
            TodoKanbanBoard({
              workspace: this.workspace,
              onOpenTodo: (todo: TodoWorkspaceItem) => {
                this.onOpenResource(this.workspace.todoResource(todo));
              }
            }).layoutWeight(1)
          }
          .width('100%')
          .layoutWeight(1)
        }
        else if (this.list && this.workspace.calendarOpen) Column() { this.calendarContent() }.layoutWeight(1).width('100%')
        else if (this.list && this.phoneList) Stack({alignContent:Alignment.Bottom}) {
          this.listContent()
          if (this.workspace.seenUndo) Row({space:12}) {
            SymbolGlyph(Symbols.check).fontSize(Tokens.cappedFontVp('secondary', nativeEnvironment.fontScale, this.listCompact())).fontColor([Colors.positive]).accessibilityLevel('no')
            Text(tr(this.workspace.seenUndo.otherOpen ? 'phone_todo_seen_open' : 'phone_todo_seen_check'))
              .fontSize(Tokens.typeSize('secondary', this.listCompact())).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink).flexShrink(1)
            Button(tr('ks_undo'),{buttonStyle:ButtonStyleMode.TEXTUAL}).padding({left:8,right:8})
              .fontSize(Tokens.typeSize('buttonSecondary', this.listCompact())).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link).onClick(()=>this.workspace.undoSeen()).id('todos.seen.undo')
          }.padding({left:16,right:8}).constraintSize({minHeight:Tokens.controlBar,maxWidth:'94%'}).margin({bottom:12})
            .backgroundColor(Colors.surface).borderRadius(Tokens.radiusSheetCard).shadow(ShadowStyle.OUTER_DEFAULT_SM).id('todos.seen.notice')
        }.width('100%').layoutWeight(1)
        else if (this.list) Column() { this.listContent() }.layoutWeight(1).width('100%')
        else Column() { this.detailContent() }.layoutWeight(1).width('100%')
      }.width('100%').height('100%')
        .bindSheet($$this.workspace.editorOpen, this.editor(), { title: { title: tr(this.workspace.selected.id ? 'edit' : 'create') }, height: SheetSize.LARGE, showClose: true })

      Column().width(0).height(0)
        .bindSheet($$this.dayCardOpen, this.dayCardSheet(), {
          detents: [SheetSize.MEDIUM, SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          enableOutsideInteractive: true,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => { this.dayCardOpen = false; }
        })
    }.width('100%').height('100%')
  }
}
