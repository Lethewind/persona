import {
  askHasExecutionOffer,
  BlockedOfferGuidanceItem,
  collectBlockedOfferGuidance,
  ExecutionPermissionChoice,
  parseExecutionPermission,
  permissionModeKey,
  resolveExecutionChoice
} from '../core/ExecutionPermission';
import {
  directUserRequest,
  interactionIsDelegated,
  interactionPermissionSubject
} from '../models/InteractionDecision';
import { IconActions } from '../design/IconActions';
import { Symbols } from '../design/Symbols';
import { AgentDecisionQueue, AgentDecisionCard } from '../models/AgentDecisionQueue';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { TaskStartFailureSheet } from './TaskStartFailureSheet';
import { TaskStartRecovery } from '../models/TaskStartRecovery';
import { AssistantViewCard } from './AssistantViewCard';
import { AssistantBriefCard } from './AssistantBriefCard';
import { CardDetailsFormat, CardDetailsSheet } from './CardDetailsSheet';
import { VerifyDrawerSheet } from './VerifyDrawerSheet';
import type { BlockedDecisionControlState, CardActionState, DecisionCardActions } from '../core/CardActions';
import {
  blockedDecisionChoice,
  resolveBlockedDecisionControls,
  resolveBlockedDecisionRound,
  resolveDecisionCardActions
} from '../core/CardActions';
import { sharedMinuteTicker } from '../core/SharedMinuteTicker';
import { assistantCardResource } from '../models/AssistantCardLinks';
import { ComposeListItemV2, ContentItemV2, LengthMetrics } from '@kit.ArkUI';
import {
  FoldRunningTaskResult,
  PlanSettledCoveredTask,
  RowStepsModel,
  RowStepsSubtask,
  SupersededInfo,
  SupersededTarget,
  UnstartedHandoffMeta,
  VisualEvidenceScreenshot,
  fileBaseName,
  findSupersededFailedStartTargets,
  foldRunningTaskIds,
  isFreshFinishedTodo,
  parseTodoUrlId,
  resolveSupersededSummary
} from '../core/AssistantCardText';
import { ClientModel } from '../models/ClientModel';
import { AssistantFeedModel, PlanEditTask } from '../models/AssistantFeed';
import { NavigationContext } from '../models/NavigationContext';
import { DecisionPager, orderedDecisions } from '../models/DecisionPager';
import { Decision, ResourceRow, Wire } from '../models/Wire';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import {
  generateClientUuidV4,
  PinnedProgressView,
  resolveTranscriptSummaryView,
  selectPinnedTopView,
  shouldSendSummaryOpened,
  SUMMARY_BORDER_MEDIUM,
  summaryEntryCount,
  summaryEnvelopeItem
} from '../core/PinnedProgressModel';
import type { CarryoverTaskSummary, ProgressCardActionSpec } from '../core/PinnedProgressModel';
import { SummaryLine } from './PinnedProgressCard';
import type { ExtensionUIPageActionSlot } from '../core/ExtensionViewTree';
import { AssistantViewModel } from '../models/AssistantView';
import {
  AcceptVerificationItem,
  acceptAllItems,
  acceptVerificationErrorKey,
  isAcceptAllEligibleCount,
  summarizeAcceptVerificationCounts,
  VerificationCandidate
} from '../core/AcceptVerifications';
import { Haptics } from '../platform/Haptics';
import { toastCenter } from '../models/ToastCenter';
import type { ConversationTray } from '../models/ConversationTrayWire';
import {
  acceptConversationTray,
  assistantBoardRows,
  needsTrayCount,
  parseConversationTray,
  projectTrayWithServerEntries,
  TaskTrayRow,
  TrayEntryBucketResult,
  TrayRequest,
  TraySnapshotProjection,
  TraySyncDecision,
  TraySyncSnapshot
} from '../models/AssistantTrays';
import { ButtonStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { AssistantReceiptProjection } from '../models/AssistantReceipt';
import { NeedsYouTimePart } from '../core/NeedsYouTime';
import {
  AssistantPlanCard,
  AssistantPlanEditor,
  allFeedTodos,
  assistantPlanId,
  moreDotsGlyph,
  outlineOpenTaskContent,
  PlanSummaryView,
  planSubtaskContent,
  planSummaryContent,
  planExecutionChoice,
  supersededCopyStrings,
  trayOutlineSteps
} from './AssistantPlanCard';
import { AssistantTaskBoard, boardRowContent } from './AssistantTaskBoard';
import {
  AssistantTrayDecisionMenu,
  AssistantTrayImageViewer,
  AssistantTrayPanel,
  TrayDecisionImages,
  todoIsUserCheck,
  todoAcceptanceRecheckWaiting,
  todoVerifyRow,
  todoDecisionOptions,
  todoIsHeldDelivery,
  inlineImageContent,
  needsTimeTint,
  trayColor,
  trayTimeInfo,
  trayRowContent,
  visualShotContent
} from './AssistantTrayPanel';
import {
  AssistantActivityCards, AssistantApprovalCard, DirectStartPresentation, TaskQuestionRow,
  asidePillContent, decisionArrow, decisionEntry, directStartCard, directStartPresentation, feedStateLabel,
  messageAsideDismiss, messageAsideLater, receiptAgentContent, receiptAgents, receiptSummaryContent,
  resolveConversationTaskTarget, resolveTrayEntryTarget, summaryEntryContent, taskCarryover, taskQuestionRows
} from './AssistantApprovalCard';
import type { ProgressAgentMeta } from '../core/ProgressAgentMeta';
import { formatDirectStartA11y, formatTrayRowA11y, resolveTrayRowAgentMeta } from './HandoffAgentVisuals';

@ComponentV2
export struct AssistantCards {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Param item: Record<string, Object> | undefined = undefined;
  @Param dockOnly: boolean = false;
  @Param decisionPager: DecisionPager | undefined = undefined;
  @Param dockRoom: number = 400;
  @Param composerHeight: number = 0;
  @Param mainDockSpace:number = -1;
  @Event onDockVisibility:(shown:boolean)=>void = (_shown:boolean)=>{};
  @Local private actionBarHeight: number = 28;
  @Local private actionBarViewportWidth: number = 0;
  @Local private actionBarContentWidth: number = 0;
  @Local private actionBarScrollX: number = 0;
  private readonly actionBarScroller: Scroller = new Scroller();
  @Param detailOnly: boolean = false;
  @Param active: boolean = false;
  @Event onOpenResource: (row: ResourceRow) => void = () => {};
  @Event onOpenSession: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onOpenTodo: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onOpenTriage: () => void = () => {};
  @Event onOpenInbox: (row: ResourceRow) => void = (_row: ResourceRow) => {};
  @Event onOpenCard: (itemId: string, kind: string) => void = (_itemId: string, _kind: string) => {};
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;

  @Local environment: NativeEnvironment = nativeEnvironment;
  @Local trayOpen: boolean = false;
  @Local boardOpen: boolean = false;
  @Local private failureOpen:boolean=false;
  @Local private recovery:TaskStartRecovery=new TaskStartRecovery();
  private showFailureAfterBoard:boolean=false;
  private failureRow:ResourceRow|undefined;
  @Local trayContentHeight: number = 0;
  @Local trayBucket: string = '';
  @Local private pressedTrayChip: string = '';
  private trayOwner: string = '';
  private readonly trayScroller: Scroller = new Scroller();
  private planScrollKey: string = '';
  private lastHandledSummaryRequestSeq: number = 0;
  @Local private planActionsHeight: number = 0;
  @Local private markDoneArmedId: string = '';
  @Local private cardDetailsOpen: boolean = false;
  @Local private cardDetailsTitle: string = '';
  @Local private cardDetailsBody: string = '';
  @Local private cardDetailsFormat: CardDetailsFormat = 'text';
  @Local private cardDetailsOutward: boolean = false;
  @Local private cardDetailsRaw: string = '';
  @Local private trayVerifyDrawerOpen: boolean = false;
  @Local private trayVerifyDrawerItem: Record<string, Object> | undefined = undefined;
  @Local private trayVerifyDrawerRow: Record<string, Object> | undefined = undefined;
  @Local private boardBucketFilter: string = '';
  @Local private waveTrayInputFocused: boolean = false;
  private keptServerTray: TraySyncSnapshot | undefined = undefined;
  private keptServerTrayScope: string = '';
  @Local private images: TrayDecisionImages = new TrayDecisionImages(
    (): AssistantFeedModel => this.feed, (): string => this.model.selected.machine || '',
    (): string => this.trayScope(), (): boolean => this.active);
  private cachedSupersededTodos: readonly Record<string, Object>[] | undefined = undefined;
  private cachedSupersededViews: Record<string, Object> | undefined = undefined;
  private cachedSupersededAt: number = 0;
  private cachedSupersededMap: Map<string, SupersededTarget> = new Map<string, SupersededTarget>();

  private setWaveTrayInputFocus(focused: boolean): void {
    if (focused === this.waveTrayInputFocused) return;
    this.waveTrayInputFocused = focused;
    if (focused) nativeEnvironment.enterTextInput();
    else nativeEnvironment.leaveTextInput();
  }
  @Local private requests: AgentDecisionQueue = new AgentDecisionQueue();
  private offRequests: (() => void) | undefined;
  private subscribedOwner: string = '';
  private requestModel: ClientModel | undefined;
  private syncRequests():void {
    const key=this.dockOnly && this.active && this.model.connected && this.feed.conversationId && this.model.selected.kind==='conversation' ? this.trayScope() : '';
    if (key) this.decisionPager?.bind(key);
    if (key===this.subscribedOwner && (!key || this.requestModel===this.model)) return;
    this.offRequests?.(); this.offRequests=undefined; this.requests.clear(); this.subscribedOwner=key; this.requestModel=this.model;
    if (!key) return;
    this.requests.reload(this.model,this.model);
    this.offRequests=this.model.observeEvents((event:string) => {
      if (this.subscribedOwner!==key || !this.active || event.length>2*1024*1024) return;
      const frame=Wire.parse(event), type=Wire.text(frame,'type');
      if (['interaction','interactions','interaction_resolved'].includes(type)) this.requests.reload(this.model,this.model);
    });
  }

  @Computed get taskQuestions():TaskQuestionRow[] {
    return this.dockOnly && this.active ? taskQuestionRows(this.feed, this.model, this.requests) : [];
  }

  @Computed get decisionPages(): Decision[] {
    if (!this.dockOnly || !this.active || !this.decisionPager) return [];
    const own = this.model.pendingDecisions.length ? this.model.pendingDecisions : this.model.decision ? [this.model.decision] : [];
    return orderedDecisions(own, this.taskQuestions.map((row:TaskQuestionRow) => row.card.request));
  }
  @Computed get decisionIds(): string[] { return this.decisionPages.map((request:Decision) => request.id); }
  @Computed get visibleDock(): boolean { return this.shownDecisions.length>0; }
  @Monitor('visibleDock') dockVisibilityChanged():void { if (this.dockOnly) this.onDockVisibility(this.visibleDock); }
  @Computed get shownDecisions(): Decision[] {
    const pager = this.decisionPager;
    if (!pager || this.trayOpen || pager.collapsed(this.decisionIds)) return [];
    const current = this.decisionPages[pager.position(this.decisionIds)];
    return current ? [current] : [];
  }
  @Monitor('decisionIds', 'requests.snapshotComplete', 'feed.todosReady') decisionListChanged(): void {
    if (this.dockOnly && this.active && this.subscribedOwner === this.trayScope() && this.feed.todosReady && this.requests.snapshotComplete) {
      this.decisionPager?.reconcile(this.decisionIds);
    }
  }
  private supervised(request: Decision | undefined): TaskQuestionRow | undefined {
    if (!request) return undefined;
    // A conversation's own request uses the conversation's admission and answer path.
    if (this.model.pendingDecisions.some((own:Decision) => own.id === request.id) || this.model.decision?.id === request.id) return undefined;
    return this.taskQuestions.find((row:TaskQuestionRow) => row.card.request.id === request.id && row.card.request.raw === request.raw);
  }
  private decisionVisible(request: Decision, scope: string): boolean {
    return this.active && this.model.connected && this.subscribedOwner === scope && this.trayScope() === scope &&
      this.shownDecisions.some((shown:Decision) => shown.id === request.id && shown.raw === request.raw && shown.machine === request.machine && shown.session === request.session);
  }
  private openQuestionSource(row: TaskQuestionRow, scope: string): void {
    if (!this.decisionVisible(row.card.request, scope)) return;
    const copy = NavigationContext.rowFrom(JSON.stringify(row.agent));
    const envelope = Wire.parse(row.card.request.raw), inner = Wire.object(envelope, 'interaction');
    const data = copy.data();
    data['navigation_decision_tool'] = Wire.text(inner,'tool_use_id',Wire.text(envelope,'tool_use_id'));
    copy.raw = JSON.stringify(data);
    this.onOpenSession(copy);
  }
  private toggleDecisions(): void {
    const pager = this.decisionPager;
    if (!pager || !this.decisionIds.length) return;
    if (this.trayOpen || pager.collapsed(this.decisionIds)) { this.trayOpen = false; pager.show(); }
    else pager.fold(this.decisionIds);
  }
  private moveDecision(offset: number): void {
    const pager = this.decisionPager;
    if (pager && this.shownDecisions.length) pager.select(this.decisionIds, pager.position(this.decisionIds) + offset);
  }
  private trayScope(): string { return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.model.target()]); }
  @Monitor('active', 'model.selected', 'model.profile', 'model.connected', 'feed.conversationId')
  trayOwnerChanged(): void {
    if (!this.active || this.trayOwner !== this.trayScope()) {
      this.trayOpen = false;
      this.boardOpen = false;
      this.boardBucketFilter = '';
      this.trayVerifyDrawerOpen = false;
      this.trayVerifyDrawerItem = undefined;
      this.trayVerifyDrawerRow = undefined;
      this.cardDetailsOpen = false;
      this.images.enlargedImageOpen = false;
      this.images.releaseDecisionImages();
      this.markDoneArmedId = '';
      this.expandedEntry = '';
      this.setWaveTrayInputFocus(false);
      this.hideFailure();
    }
    if (!this.active || this.trayScope() !== this.keptServerTrayScope) {
      this.keptServerTray = undefined;
      this.keptServerTrayScope = this.active ? this.trayScope() : '';
    }
    this.syncRequests();
  }
  @Monitor('feed.serverTrayRevision', 'feed.serverTraySnapshot', 'feed.conversationId', 'model.profile')
  onServerTrayChanged(): void {
    const scope = this.trayScope();
    if (!this.active || scope !== this.keptServerTrayScope) {
      this.keptServerTray = undefined;
      this.keptServerTrayScope = this.active ? scope : '';
    }
    if (!this.feed.serverTraySnapshot) {
      this.keptServerTray = undefined;
      return;
    }
    const raw = this.feed.serverTraySnapshot.tray as Object | undefined;
    const parsed = parseConversationTray(raw);
    const decision: TraySyncDecision = acceptConversationTray(this.keptServerTray, parsed);
    if (decision.accepted && decision.snapshot) {
      this.keptServerTray = decision.snapshot;
    }
  }
  private summaryProgressView(): PinnedProgressView | null {
    return selectPinnedTopView(this.feed.views, this.feed.conversationId, this.feed.viewBlocks);
  }
  private hasSummaryEntry(): boolean {
    return this.summaryProgressView() !== null;
  }
  private notifySummaryOpened(bucket: string): void {
    if (bucket !== 'summary') return;
    const view = this.summaryProgressView();
    if (!shouldSendSummaryOpened(view)) return;
    void this.feed.markPinnedCardOpened(view!.id, generateClientUuidV4());
  }
  @Monitor('feed.summaryTrayRequestSeq')
  summaryTrayRequested(): void {
    if (!this.dockOnly || !this.active || !this.decisionPager) return;
    const seq = this.feed.summaryTrayRequestSeq;
    if (seq <= 0 || seq === this.lastHandledSummaryRequestSeq) return;
    if (this.feed.summaryTrayRequestConversation && this.feed.summaryTrayRequestConversation !== this.feed.conversationId) return;
    if (!this.hasSummaryEntry()) return;
    this.lastHandledSummaryRequestSeq = seq;
    this.planScrollKey = '';
    this.trayContentHeight = 0;
    this.trayBucket = 'summary';
    this.trayOwner = this.trayScope();
    this.expandedEntry = '';
    this.trayOpen = true;
    this.notifySummaryOpened('summary');
  }
  private openTray(bucket: string): void {
    if (!this.active) return;
    this.planScrollKey='';
    if (this.trayOpen && this.trayBucket===bucket) { this.trayOpen=false; return; }
    this.trayContentHeight=0; this.trayBucket=bucket; this.trayOwner=this.trayScope(); this.expandedEntry=''; this.trayOpen=true;
    this.notifySummaryOpened(bucket);
  }
  private trayRequests(manager:string):TrayRequest[] {
    return this.requests.cards.filter((c:AgentDecisionCard) => c.owner===this.model && c.manager===manager)
      .map((c:AgentDecisionCard) => new TrayRequest(c.machine,c.session,c.request.id,
        c.request.kind==='permission' ? interactionPermissionSubject(c.request) : c.preview,c.since,directUserRequest(c.request),interactionIsDelegated(c.request)));
  }
  private resolvedServerTray(): ConversationTray | undefined {
    void this.feed.serverTrayRevision;
    if (!this.feed.serverTraySnapshot) {
      this.keptServerTray = undefined;
      return undefined;
    }
    const baseSnapshot = this.keptServerTrayScope === this.trayScope() ? this.keptServerTray : undefined;
    const raw = this.feed.serverTraySnapshot.tray as Object | undefined;
    const parsed = parseConversationTray(raw);
    const decision: TraySyncDecision = acceptConversationTray(baseSnapshot, parsed);
    return decision.accepted ? decision.snapshot?.tray : baseSnapshot?.tray;
  }
  private trayProjectionActive(): boolean {
    return this.dockOnly && this.active && this.feed.todosReady && this.feed.owner === this.model.profile.manager;
  }
  private emptyTrayBucket(): TrayEntryBucketResult {
    return { n: 0, rows: [], shelved: [], more: 0, fromServer: false };
  }
  @Computed get trayProjection(): TraySnapshotProjection {
    if (!this.trayProjectionActive()) {
      const empty = this.emptyTrayBucket();
      return { source: 'fallback', epoch: '', rev: -1, asOf: 0, needsRows: [], running: empty, verify: empty, parked: empty, review: empty, finished: empty, rows: [] };
    }
    const serverTray: ConversationTray | undefined = this.resolvedServerTray();
    const manager = this.feed.owner, session = this.feed.conversationId;
    const main = !this.model.mainMachineId || this.model.mainMachineId === this.model.selected.machine ? this.model.mainId : '';
    const requests = this.trayRequests(manager);
    const openFeed = this.feed.items.filter((i: Record<string, Object>) => Wire.text(i, 'kind') !== 'message' || this.feed.messageState(i) === 'open');
    return projectTrayWithServerEntries(serverTray, this.feed.directoryTodos, this.model.sessions,
      openFeed, this.feed.plans, requests, manager, this.model.profile.id, session, main, Date.now());
  }
  @Computed get trayRows(): TaskTrayRow[] {
    if (!this.trayProjectionActive()) return [];
    const manager = this.feed.owner, session = this.feed.conversationId;
    const main = !this.model.mainMachineId || this.model.mainMachineId === this.model.selected.machine ? this.model.mainId : '';
    const requests = this.trayRequests(manager);
    const rows = this.trayProjection.rows.slice();
    for (const req of requests) {
      if (req.machine !== this.model.selected.machine || req.session !== session || session === main && !req.direct) continue;
      rows.unshift(new TaskTrayRow('question', req.id, 'needs', 'needs_you', req.title, '', {}));
    }
    return rows;
  }
  @Computed get boardRows(): TaskTrayRow[] {
    if (!this.boardOpen || !this.active || this.trayScope()!==this.trayOwner) return [];
    const main=!this.model.mainMachineId || this.model.mainMachineId===this.model.selected.machine ? this.model.mainId : '';
    const manager=this.model.profile.manager;
    return assistantBoardRows(this.feed.directoryTodos,this.model.sessions,manager,this.model.profile.id,this.feed.conversationId,main,{
      requests:this.trayRequests(manager), plans:this.feed.plans, machineName:(id:string):string=>this.model.machineName(id),
      orphanedLine:(reason:string):string=>[tr('tray_orphaned'),['error','offline','closed'].includes(reason) ? tr('tray_orphaned_'+reason) : '']
        .filter((part:string)=>!!part).join(' · ') });
  }
  private openConversationTask(todoRow: ResourceRow | undefined, todoData?: Record<string, Object>): void {
    const target = resolveConversationTaskTarget(this.model, this.feed, todoRow, todoData);
    if (!target) return;
    if (target.kind === 'session') this.onOpenSession(target);
    else this.onOpenTodo(target);
  }
  private openBoardRow(entry: TaskTrayRow): void {
    if (!this.boardOpen || this.trayScope()!==this.trayOwner) return;
    const actual=this.boardRows.find((value:TaskTrayRow) => value.key()===entry.key()), row=actual?.resource;
    if (!actual) return;
    if (actual.kind==='todo' && actual.status==='failed') {
      const sup = this.supersededInfoForTodo(actual.data, actual.id);
      if (sup?.todoId) {
        this.openCoveringTodoTarget(sup.todoId, sup.todoTitle || '');
        return;
      }
      if (row && this.openFailedTask(row,true)) return;
    }
    if (!row) return;
    this.boardOpen=false;
    if (row.kind==='session') this.onOpenSession(row); else this.openConversationTask(row, actual.data);
  }
  private openFailedTask(row:ResourceRow, board:boolean):boolean {
    const scope=this.trayScope(), id=row.id;
    this.failureRow=row; this.showFailureAfterBoard=board;
    if (!board) this.failureOpen=true;
    this.recovery.open(this.model,this.feed,row,()=>this.active && this.trayScope()===scope && this.failureRow?.id===id &&
      (this.showFailureAfterBoard || this.failureOpen));
    if (!this.recovery.id) { this.hideFailure(); return false; }
    if (board) this.boardOpen=false; else this.trayOpen=false;
    return true;
  }
  @Monitor('feed.todos','feed.plans','model.sessions','recovery.state','recovery.busy') failureStarted():void {
    if (!this.failureOpen || this.recovery.state!=='starting' || !this.failureRow || !this.active || this.trayScope()!==this.trayOwner) return;
    const todo=this.feed.todo(this.failureRow.id);
    if (Wire.text(todo,'origin')!==this.feed.conversationId || Wire.text(todo,'manager',this.feed.owner)!==this.feed.owner) return;
    const agents=Wire.rows(todo,'agents').filter((a:Record<string,Object>)=>!Wire.text(a,'released_at') && !Wire.text(a,'dismissed_at'));
    for (const agent of agents) {
      const session=this.model.sessions.find((row:ResourceRow)=>row.manager===this.feed.owner && (!row.group || row.group===this.model.profile.id) &&
        row.machine===Wire.text(agent,'machine_id') && (row.session||row.id)===Wire.text(agent,'session_id'));
      if (session) { this.hideFailure(); this.onOpenSession(session); return; }
    }
    this.recovery.observeNextAttempt();
  }
  private hideFailure():void {
    this.showFailureAfterBoard=false;this.failureOpen=false;this.failureRow=undefined;this.recovery.close();
  }
  private boardClosed():void {
    this.boardOpen=false;
    this.boardBucketFilter = '';
    if (this.showFailureAfterBoard && this.active && this.trayScope()===this.trayOwner) {
      this.failureOpen=true; this.showFailureAfterBoard=false;
    }
  }
  @Builder failureDetail() {
    TaskStartFailureSheet({recovery:this.recovery,onClose:()=>this.hideFailure(),onEdit:()=>{
      const row=this.failureRow;
      if(row && this.active && this.trayScope()===this.trayOwner) { this.hideFailure();this.onOpenTodo(row); }
    }})
  }

  private needsTimeInfo(entry: TaskTrayRow): NeedsYouTimePart {
    return trayTimeInfo(entry, this.needsTimeNow, this.requests,
      (todo: Record<string, Object>): string => this.blockedChoiceFor(todo));
  }

  private todoIsHeldDelivery(todo: Record<string, Object>): boolean {
    return todoIsHeldDelivery(todo);
  }

  private blockedChoiceFor(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const askedAt = Wire.text(ask, 'asked_at');
    const key = this.feed.decisionRoundKey(Wire.text(todo, 'id'), askedAt);
    const blocker = this.feed.decisionBlocker(key);
    const rawChoice = blockedDecisionChoice(ask, blocker, askedAt);
    if (!rawChoice) return '';
    return this.todoFixedResponses(todo).includes(rawChoice)
      ? this.fixedResponseLabel(rawChoice)
      : rawChoice;
  }

  private blockedControlsFor(entryId: string, todo: Record<string, Object>): BlockedDecisionControlState {
    const ask = Wire.object(todo, 'ask');
    const roundKey = this.feed.decisionRoundKey(entryId, Wire.text(ask, 'asked_at'));
    const dismissAction = this.decisionActionsFor(todo, true).dismiss;
    return resolveBlockedDecisionControls({
      blocked: true,
      canApprove: this.model.canApprove(),
      busy: this.feed.decisionOutcome(roundKey) === 'busy',
      sending: this.feed.decisionReplyState(roundKey) === 'sending',
      hasDismiss: Boolean(dismissAction),
      dismissDisabled: dismissAction?.disabled === true,
      hasTerminal: this.hasBlockedTerminalTarget(todo)
    });
  }

  // Canonical atomic handler name required by native_host_guard.py (matches Web #34432 DecisionRow.tsx).
  private dismiss(entryId: string, todo: Record<string, Object>): void {
    const controls = this.blockedControlsFor(entryId, todo);
    if (!this.model.canApprove() || !controls.canDismiss) return;
    const todoId = Wire.text(todo, 'id') || entryId;
    const askedAt = Wire.text(Wire.object(todo, 'ask'), 'asked_at');
    if (!todoId || !askedAt) return;
    // Empty askId targets the blocked round; blockedRound=true records supervisor handoff.
    void this.feed.dismissTodoDecision(todoId, askedAt, '', true).catch(() => {});
  }

  private async resendBlockedDecision(todo: Record<string, Object>): Promise<boolean> {
    const id = Wire.text(todo, 'id');
    const ask = Wire.object(todo, 'ask');
    const askedAt = Wire.text(ask, 'asked_at');
    const key = this.feed.decisionRoundKey(id, askedAt);
    if (!this.model.canApprove() || !id || !askedAt ||
        this.feed.decisionOutcome(key) === 'busy' || this.feed.decisionReplyState(key) === 'sending') return false;
    // The manager accepts only its recorded option once the round is marked blocked.
    const kept = resolveBlockedDecisionRound(Wire.text(ask, 'delivery'), Wire.text(ask, 'chosen'));
    if (kept.blocked) return this.feed.answerTodoDecision(id, askedAt, kept.chosen);
    const blocker = this.feed.decisionBlocker(key);
    if (!blocker?.recorded || !blocker.choice) return false;
    if (blocker.customReply) {
      const askId = blocker.askId || Wire.text(ask, 'id') || Wire.text(ask, 'ask_id');
      const origin = blocker.origin || Wire.text(todo, 'origin') || this.feed.conversationId;
      return this.feed.sendTodoDecisionWords(id, askedAt, askId, origin, blocker.choice);
    }
    if (blocker.fixedResponse) return this.feed.answerTodoDecision(id, askedAt, '', blocker.fixedResponse, blocker.choice);
    return this.feed.answerTodoDecision(id, askedAt, blocker.choice);
  }

  private runningFoldedResult(): FoldRunningTaskResult {
    const progressIds: string[] = [];
    const byId = new Map<string, Record<string, Object>>();
    const allTodos = allFeedTodos(this.feed);
    for (let i = 0; i < allTodos.length; i++) {
      const td = allTodos[i];
      const tid = Wire.text(td, 'id');
      if (tid) byId.set(tid, td);
    }
    for (let i = 0; i < this.trayRows.length; i++) {
      const r = this.trayRows[i];
      if (r.bucket === 'progress' && r.kind === 'todo' && r.id) {
        progressIds.push(r.id);
        if (!byId.has(r.id)) byId.set(r.id, r.data);
      }
    }
    return foldRunningTaskIds(progressIds, (id: string) => {
      const row = byId.get(id);
      return row ? Wire.text(row, 'part_of') : undefined;
    });
  }

  private visibleTrayRows(bucket: string): TaskTrayRow[] {
    const filtered = this.trayRows.filter((row: TaskTrayRow) => row.bucket === bucket);
    if (bucket !== 'progress' || filtered.length <= 1) return filtered;
    const folded = this.runningFoldedResult();
    return filtered.filter((row: TaskTrayRow) => row.kind !== 'todo' || folded.visibleRootIds.has(row.id));
  }

  private rowStepsFor(entry: TaskTrayRow): RowStepsModel | undefined {
    return trayOutlineSteps(this.model, this.feed, entry);
  }

  private subtaskStateLabel(state: string): string {
    if (state === 'needs_you') return tr('needs_you');
    if (state === 'failed') return tr('failed');
    if (state === 'done') return tr('done');
    if (state === 'interrupted' || state === 'usage_limit') return feedStateLabel(state);
    if (state === 'unread') return tr('todo_state_checking');
    if (state === 'waiting') return tr('todo_state_working');
    if (state === 'working') return tr('todo_state_working');
    if (state === 'not_started' || state === 'followup') return tr('w42b2_step_pending');
    return this.rowState(new TaskTrayRow('todo', '', 'progress', state, '', '', {}));
  }

  private openSubtaskById(subtaskId: string): void {
    const cleanId = (subtaskId || '').trim();
    if (!cleanId) return;
    const row = this.feed.openCoveringTodo(cleanId) || this.feed.openTodo(cleanId);
    if (row) {
      this.trayOpen = false;
      this.openConversationTask(row);
    }
  }

  private supersededTargetsMap(): Map<string, SupersededTarget> {
    const todos = allFeedTodos(this.feed);
    if (!todos.length) {
      this.cachedSupersededTodos = todos;
      this.cachedSupersededViews = this.feed.views;
      this.cachedSupersededMap = new Map<string, SupersededTarget>();
      return this.cachedSupersededMap;
    }
    const now = Date.now();
    if (
      this.cachedSupersededTodos === todos &&
      this.cachedSupersededViews === this.feed.views &&
      Math.abs(now - this.cachedSupersededAt) < 1000
    ) {
      return this.cachedSupersededMap;
    }
    this.cachedSupersededTodos = todos;
    this.cachedSupersededViews = this.feed.views;
    this.cachedSupersededAt = now;
    this.cachedSupersededMap = findSupersededFailedStartTargets(todos, this.feed.views, now);
    return this.cachedSupersededMap;
  }

  private supersededInfoForTodo(todo: Record<string, Object>, todoId: string): SupersededInfo | undefined {
    const view = todoId ? this.feed.views[todoId] : undefined;
    const targets = this.supersededTargetsMap();
    const target = todoId ? (targets.get(todoId) || null) : null;
    const allTodos = allFeedTodos(this.feed);
    return resolveSupersededSummary({
      view: view || null,
      superseded: Boolean(target),
      target,
      titleOf: (id: string): string | undefined => {
        const hit = allTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === id);
        return hit ? Wire.text(hit, 'title') : undefined;
      },
      copy: supersededCopyStrings()
    });
  }

  private openCoveringTodoTarget(todoId: string = '', todoTitle: string = '', todoUrl: string = ''): void {
    const cleanId = (todoId || parseTodoUrlId(todoUrl)).trim();
    if (cleanId) {
      const row = this.feed.openCoveringTodo(cleanId, todoTitle);
      if (row) {
        this.trayOpen = false;
        this.boardOpen = false;
        this.openConversationTask(row);
        return;
      }
    }
    if (todoUrl) {
      this.onLink(todoUrl);
    }
  }

  @Monitor('trayOpen', 'expandedEntry', 'feed.todos', 'feed.directoryTodos', 'active')
  syncExpandedTodoImages(): void {
    if (!this.active || !this.trayOpen || !this.expandedEntry.startsWith('todo:') || this.images.decisionImagesUnmounted) return;
    const row = this.trayRows.find((r: TaskTrayRow) => r.key() === this.expandedEntry && r.kind === 'todo');
    if (row) {
      this.images.prefetchDecisionImages(row.data);
    }
  }

  private todoFixedResponses(todo: Record<string, Object>): string[] {
    const ask = Wire.object(todo, 'ask');
    return Array.isArray(ask['responses']) ? Wire.strings(ask, 'responses') : Wire.strings(ask, 'fixed_responses');
  }

  private fixedResponseLabel(code: string): string {
    if (code === 'decide_yourself') return tr('card_action_fixed_decide_yourself');
    if (code === 'not_what_i_asked') return tr('card_action_fixed_not_asked');
    if (code === 'explain_first') return tr('card_action_fixed_explain_first');
    return code;
  }

  private decisionActionsFor(todo: Record<string, Object>, inTray: boolean): DecisionCardActions {
    const ask = Wire.object(todo, 'ask');
    const review = Wire.object(todo, 'decision_review');
    const opts = todoDecisionOptions(todo);
    const askedAt = Wire.text(ask, 'asked_at');
    const reviewAt = Wire.text(review, 'review_at');
    const dismissalId = Wire.text(review, 'dismissal_id');
    const sameRoundDismissed = !!dismissalId && (!askedAt || reviewAt === askedAt);
    const isVerify = todoIsUserCheck(todo);
    const hasAsk = !!Wire.text(ask, 'asked_at') || !!Wire.text(ask, 'verdict') || opts.length > 0;
    const roundKey = this.feed.decisionRoundKey(Wire.text(todo, 'id'), askedAt);
    const blocker = this.feed.decisionBlocker(roundKey);
    const blockerSameRound = Boolean(blocker?.recorded && (!blocker.round || !askedAt || blocker.round === askedAt));
    return resolveDecisionCardActions({
      card: ask['card'],
      inTray,
      offeredBefore: true,
      hasOptions: opts.length >= 2,
      hasDecisionReview: !!reviewAt,
      dismissalId,
      sameRoundDismissed,
      isVerification: isVerify,
      isWithoutAsk: !hasAsk,
      expired: false,
      done: !!Wire.text(todo, 'done_at') || Wire.bool(todo, 'done'),
      canApprove: this.model.canApprove(),
      delivery: Wire.text(ask, 'delivery'),
      chosen: Wire.text(ask, 'chosen'),
      blockerRecorded: blockerSameRound,
      blockerChoice: blocker?.choice || ''
    });
  }

  private openAssistantMainChat(todo: Record<string, Object>): void {
    const targetId = this.model.mainId || this.feed.conversationId;
    if (!targetId) return;
    const conv = this.model.conversations.find((r: ResourceRow) =>
      r.id === targetId && r.manager === this.feed.owner
    );
    this.trayOpen = false;
    if (conv) {
      this.onOpenResource(conv);
      return;
    }
    const row = new ResourceRow(targetId, tr('main_chat'), 'conversation');
    row.manager = this.feed.owner;
    row.group = this.model.profile.id;
    const title = Wire.text(todo, 'title');
    if (title) row.detail = title;
    this.onOpenResource(row);
  }

  private openTrayVerifySheet(todo: Record<string, Object>): void {
    Haptics.selection();
    const todoId = Wire.text(todo, 'id');
    const askedAt = Wire.text(Wire.object(todo, 'ask'), 'asked_at');
    let matchedItem: Record<string, Object> | undefined = undefined;
    let matchedRow: Record<string, Object> | undefined = undefined;
    for (const item of this.feed.items) {
      if (Wire.text(item, 'kind') !== 'brief') continue;
      const body = Wire.object(item, 'body');
      const found = Wire.rows(body, 'accept').find((row: Record<string, Object>) =>
        Wire.text(row, 'id') === todoId && (!askedAt || Wire.text(row, 'asked_at') === askedAt)
      );
      if (found) {
        matchedItem = item;
        matchedRow = found;
        break;
      }
    }
    this.trayVerifyDrawerRow = matchedRow || todoVerifyRow(todo);
    this.trayVerifyDrawerItem = matchedItem || Wire.payload(['id', 'conversation', 'manager'], [
      todoId,
      Wire.text(todo, 'origin') || this.feed.conversationId,
      Wire.text(todo, 'manager') || this.feed.owner
    ]);
    this.trayVerifyDrawerOpen = true;
  }

  private openFeedCardDetails(title: string, body: string, format: CardDetailsFormat, outward: boolean, raw: Object): void {
    Haptics.selection();
    this.cardDetailsTitle = title || tr('disclosure_details');
    this.cardDetailsBody = body;
    this.cardDetailsFormat = format;
    this.cardDetailsOutward = outward;
    try {
      this.cardDetailsRaw = JSON.stringify(raw, null, 2);
    } catch (_) {
      this.cardDetailsRaw = '';
    }
    this.cardDetailsOpen = true;
  }

  private markDoneButtonText(todo: Record<string, Object>): string {
    const id = Wire.text(todo, 'id');
    if (this.markDoneArmedId !== id) return tr('card_action_mark_done');
    const state = Wire.text(Wire.object(todo, 'delivery'), 'state');
    return state === 'pr' ? tr('card_action_close_without_shipping') : tr('card_action_confirm_mark_done');
  }

  private tapTrayMarkDone(todo: Record<string, Object>): void {
    const id = Wire.text(todo, 'id');
    const title = Wire.text(todo, 'title');
    if (!id) return;
    if (this.markDoneArmedId !== id) {
      Haptics.tap();
      this.markDoneArmedId = id;
      return;
    }
    this.markDoneArmedId = '';
    void this.feed.setTodoDoneFromTray(id, true).then((ok: boolean) => {
      if (ok) {
        Haptics.success();
        toastCenter.show(
          tr('card_action_marked_done_toast').replace('{title}', title),
          'success',
          tr('card_action_undo'),
          () => {
            void this.feed.setTodoDoneFromTray(id, false).then((reopened: boolean) => {
              if (reopened) toastCenter.success(tr('card_action_reopened_toast'));
            });
          }
        );
      }
    });
  }

  private trayHeight(): number {
    const ratioCap = this.dockRoom > 0 ? Math.round(this.dockRoom * 0.7) : 520;
    const cap = this.expandedEntry || this.trayBucket === 'summary'
      ? Math.max(380, Math.min(620, ratioCap))
      : Math.max(280, Math.min(460, Math.round((this.dockRoom || 520) * 0.55)));
    if (this.pinnedTrayPlan) {
      // An open tray hides the decision pager. Match maxControlsHeight before
      // reserving any chrome; only the keyboard-resized pane is full height.
      const share = this.environment.keyboardHeightPx > 0 ? 1 : 0.8;
      const dockLimit = Math.floor(this.dockRoom * share);
      const fixed = this.composerHeight + this.actionBarHeight + (this.planActionsHeight || 56);
      return Math.max(0, Math.min(cap, dockLimit - fixed));
    }
    const available = Math.max(48, this.dockRoom - this.composerHeight - this.actionBarHeight - 70);
    return Math.min(cap, available, this.trayContentHeight || 54);
  }
  @Local private expandedEntry:string='';
  @Computed get pinnedTrayPlan(): TaskTrayRow | undefined {
    if (!this.active || !this.trayOpen || this.trayBucket!=='needs' ||
      this.trayOwner!==this.trayScope() || !this.expandedEntry.startsWith('plan:')) return undefined;
    return this.trayRows.find((row: TaskTrayRow) => row.kind==='plan' && row.bucket==='needs' &&
      row.key()===this.expandedEntry && this.feed.planIsPendingStart(row.id));
  }
  private alignOpenedTrayPlan(entry:TaskTrayRow, area:Area): void {
    if (!this.planScrollKey || this.planScrollKey!==entry.key() || this.pinnedTrayPlan?.id!==entry.id) return;
    const top=Number(area.position.y);
    if (!Number.isFinite(top) || Number(area.height)<=0) return;
    // The row is a child of the scrolling content. Its layout position already includes prior rows and group headings.
    this.planScrollKey='';
    this.trayScroller.scrollTo({xOffset:0,yOffset:Math.max(0,top)});
  }
  private rowState(entry:TaskTrayRow):string {
    if (entry.kind==='plan' || entry.kind==='message') return tr('assistant_feed_'+entry.kind);
    if (entry.status==='failed') return tr('failed');
    if (entry.status==='interrupted' || entry.status==='usage_limit') return feedStateLabel(entry.status);
    if (entry.status==='unread') return tr('todo_state_checking');
    if (entry.status==='waiting') return tr('todo_state_working');
    return tr('todo_state_'+entry.status);
  }

  private activateTray(entry:TaskTrayRow):void {
    if (!this.active || !this.trayOpen || this.trayScope()!==this.trayOwner) return;
    const actual=this.trayRows.find((r:TaskTrayRow) => r.key()===entry.key());
    if (!actual) return;
    if (actual.kind==='todo' && actual.status==='failed') {
      const sup = this.supersededInfoForTodo(actual.data, actual.id);
      if (sup?.todoId) {
        this.openCoveringTodoTarget(sup.todoId, sup.todoTitle || '');
        return;
      }
      if (actual.resource && this.openFailedTask(actual.resource,false)) return;
    }
    if (actual.kind==='message' || actual.kind==='plan' ||
      (actual.kind === 'todo' && (actual.bucket === 'needs' || actual.bucket === 'verify')) ||
      (actual.kind === 'todo' && actual.bucket === 'progress' && Boolean(this.rowStepsFor(actual)?.opens))) {
      this.expandedEntry=this.expandedEntry===actual.key() ? '' : actual.key();
      this.markDoneArmedId = '';
      this.planScrollKey=this.expandedEntry && actual.kind==='plan' ? actual.key() : '';
      if (this.expandedEntry && actual.kind==='plan') {
        const id=this.planId(actual.data);
        if (!this.feed.planIsFresh(id) && !this.feed.planLoading(id)) this.feed.refreshPlan(id);
      } else if (this.expandedEntry && actual.kind === 'todo') {
        this.images.prefetchDecisionImages(actual.data);
      }
      return;
    }
    this.trayOpen=false;
    if (actual.kind === 'question') {
      const at = this.decisionIds.indexOf(actual.id);
      if (at >= 0) { this.decisionPager?.show(); this.decisionPager?.select(this.decisionIds, at); }
    }
    if (actual.resource && actual.kind==='todo') this.openConversationTask(actual.resource, actual.data);
    if (actual.resource && actual.kind==='agent') this.onOpenSession(actual.resource);
  }
  private trayLabel(bucket: string): string {
    if (bucket === 'needs') return tr('chat_tray_needs');
    if (bucket === 'verify') return tr('chat_tray_verify');
    if (bucket === 'parked') return tr('chat_tray_parked');
    if (bucket === 'review') return tr('chat_tray_review');
    if (bucket === 'done') return tr('done');
    return tr('chat_tray_progress');
  }

  private acceptAllCandidates(): AcceptVerificationItem[] {
    if (!this.model.mainId || this.feed.conversationId !== this.model.mainId) return [];
    const candidates: VerificationCandidate[] = [];
    for (const row of this.trayRows) {
      if ((row.bucket !== 'needs' && row.bucket !== 'verify') || row.kind !== 'todo') continue;
      const agents = Wire.rows(row.data, 'agents').filter((a: Record<string, Object>) =>
        !Wire.text(a, 'released_at') && !Wire.text(a, 'dismissed_at')
      );
      const asks = this.requests.cards.filter((c: AgentDecisionCard) => {
        if (interactionIsDelegated(c.request)) return false;
        const raw = Wire.parse(c.request.raw);
        if (Wire.text(Wire.object(raw, 'todo'), 'id') === row.id || Wire.text(raw, 'todo_id') === row.id) {
          return true;
        }
        return agents.some((a: Record<string, Object>) =>
          Wire.text(a, 'machine_id') === c.machine && Wire.text(a, 'session_id') === c.session
        );
      }).length;
      candidates.push({ todo: row.data, asks: asks });
    }
    return acceptAllItems(candidates);
  }

  private promptAcceptAll(items: AcceptVerificationItem[]): void {
    if (!this.active || !items.length || this.feed.acceptingVerifications) return;
    Haptics.tap();
    const count = items.length;
    const scope = this.trayScope();
    const titleKey = count === 1 ? 'accept_all_title_one' : 'accept_all_title_other';
    this.getUIContext().showAlertDialog({
      title: tr(titleKey).replace('{count}', String(count)),
      message: tr('accept_all_message'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('accept_all_confirm'),
        action: () => {
          if (!this.active || this.trayScope() !== scope) return;
          void this.executeAcceptAll(items);
        }
      }
    });
  }

  private async executeAcceptAll(items: AcceptVerificationItem[]): Promise<void> {
    const scope = this.trayScope();
    try {
      const reply = await this.feed.acceptVerifications(items);
      if (!reply || !this.active || this.trayScope() !== scope) return;
      const summary = summarizeAcceptVerificationCounts(
        reply.accepted,
        reply.handled,
        reply.skipped,
        reply.failed,
        reply.detailCode || ''
      );
      if (summary.kind === 'success') {
        Haptics.success();
        toastCenter.success(tr(summary.messageKey).replace('{count}', String(summary.acceptedCount)));
      } else if (summary.kind === 'partial') {
        Haptics.warning();
        toastCenter.info(
          tr(summary.messageKey)
            .replace('{count}', String(summary.acceptedCount))
            .replace('{left}', String(summary.leftCount))
        );
      } else {
        Haptics.error();
        toastCenter.error(tr(summary.messageKey));
      }
    } catch (error) {
      if (!this.active || this.trayScope() !== scope) return;
      Haptics.error();
      const rec = error as Object as Record<string, Object>;
      const status = typeof rec['status'] === 'number' ? rec['status'] as number : 0;
      const code = typeof rec['code'] === 'string' ? rec['code'] as string : '';
      toastCenter.error(tr(acceptVerificationErrorKey(status, code)));
    }
  }

  @Local private editorReady: boolean = false;
  @Local private needsTimeNow: number = Date.now();
  private stopNeedsTicker: (() => void) | undefined = undefined;
  aboutToAppear(): void {
    this.images.decisionImagesUnmounted = false;
    this.syncRequests();
    if (this.dockOnly) this.onDockVisibility(this.visibleDock);
    this.needsTimeNow = Date.now();
    this.stopNeedsTicker?.();
    this.stopNeedsTicker = sharedMinuteTicker.subscribe((nowMs: number): void => {
      this.needsTimeNow = nowMs;
    });
  }
  aboutToDisappear():void {
    this.stopNeedsTicker?.();
    this.stopNeedsTicker = undefined;
    this.images.decisionImagesUnmounted = true;
    this.setWaveTrayInputFocus(false);
    this.images.releaseDecisionImages();
    this.hideFailure(); if (this.dockOnly) this.onDockVisibility(false); this.offRequests?.(); this.offRequests=undefined; this.requests.clear(); this.subscribedOwner=''; this.requestModel=undefined;
  }

  private machineLabel(id: string): string { return id ? this.model.machineName(id) || id : ''; }

  private planId(item: Record<string, Object>): string {
    return assistantPlanId(item);
  }
  private optionExecChoice(opt: Record<string, Object>): ExecutionPermissionChoice | null {
    const offer = parseExecutionPermission(Wire.object(opt, 'execution_permission'));
    if (!offer) return null;
    return resolveExecutionChoice(offer, this.machineLabel(offer.machine), '');
  }
  private optionExecBlocked(opt: Record<string, Object>): boolean {
    const c = this.optionExecChoice(opt);
    return c !== null && c.isBlocked;
  }

  private itemBody(item: Record<string, Object>): Record<string, Object> { return Wire.object(item, 'body'); }
  private openTodo(id: string): void {
    const row = this.feed.openTodo(id);
    if (row) { this.trayOpen = false; this.openConversationTask(row); }
  }
  private openAgentSession(todoId: string, agent: Record<string, Object>): void {
    const row = this.feed.openAgent(todoId, agent);
    if (row) { this.trayOpen = false; this.onOpenSession(row); }
  }
  private messageId(item: Record<string, Object>): string { return Wire.text(item, 'id'); }
  private messageState(item: Record<string, Object>): string { return this.feed.messageState(item); }
  private messageTodoId(item: Record<string, Object>): string { return Wire.text(this.itemBody(item), 'todo_id'); }
  private messageTodo(item: Record<string, Object>): Record<string, Object> { return this.feed.todo(this.messageTodoId(item)); }
  private openMessageTodo(item: Record<string, Object>): void { this.openTodo(this.messageTodoId(item)); }

  private openDetail(item: Record<string, Object>): void {
    const id = Wire.text(item, 'id'), kind = Wire.text(item, 'kind');
    if (this.active && id && ['plan', 'receipt'].includes(kind)) this.onOpenCard(id, kind);
  }

  // Navigation and plan writes belong to the feed host. The card supplies live presentation values.
  @Builder planDetailButton(item: () => Record<string, Object>, summary: () => PlanSummaryView) {
    Button({ type: ButtonType.Normal }) {
      planSummaryContent(summary, this.environment)
    }.buttonStyle(ButtonStyleMode.NORMAL).backgroundColor(Colors.styleCard || Colors.sheetBackground).borderRadius(Tokens.card)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.card })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .padding(Tokens.page).width('100%').constraintSize({ minHeight: Tokens.touch }).enabled(this.active)
      .onClick(() => { Haptics.tap(); this.openDetail(item()); })
      .id('assistant.detail.plan.' + Wire.text(item(), 'id')).accessibilityText(summary().accessibilityText)
  }

  private planIsPending(item: Record<string, Object>): boolean {
    return this.feed.planIsPendingStart(this.planId(item));
  }

  @Builder planEditButton(item: Record<string, Object>) {
    if (this.planIsPending(item)) {
      Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.edit).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }
        .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('edit')).enabled(this.feed.planCanEdit(this.planId(item)))
        .onClick(() => this.feed.editPlan(this.planId(item))).id('assistant.plan.edit')
    }
  }

  @Builder planStartButton(item: Record<string, Object>, label: () => string, enabled: () => boolean, startPlan: (id: string) => void) {
    if (this.planIsPending(item)) {
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_start')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_start', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(label()).bindTips(label()).id('assistant.plan.start')
        .enabled(enabled()).onClick(() => startPlan(this.planId(item)))
    }
  }

  @Builder planOverlapAction(item: Record<string, Object>) {
    if (this.feed.planActionTodoId(this.planId(item))) {
      Button(tr('assistant_detail_open_task'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.TEXTUAL })
        .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .fontColor(Colors.link)
        .onClick(() => this.openTodo(this.feed.planActionTodoId(this.planId(item))))
        .id('assistant.plan.overlap.open')
    } else {
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).enabled(!this.feed.planLoading(this.planId(item)))
        .onClick(() => this.feed.refreshPlan(this.planId(item)))
    }
  }

  private planTaskExecChoice(item: Record<string, Object>, index: number): ExecutionPermissionChoice | null {
    return planExecutionChoice(this.model, this.feed, item, index);
  }

  @Builder planPermissionModes(item: Record<string, Object>, index: number) {
    if (this.planTaskExecChoice(item, index)) {
      if (this.planTaskExecChoice(item, index)!.canAdjust) {
        Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
          ForEach(this.planTaskExecChoice(item, index)!.allowedModes, (m: string) => {
            Button(permissionModeKey(m) ? tr(permissionModeKey(m)) : m, {
              type: ButtonType.Capsule,
              buttonStyle: this.planTaskExecChoice(item, index)!.selectedMode === m ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL
            })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => {
                const choice = this.planTaskExecChoice(item, index);
                if (choice) this.feed.setPlanPermissionOverride(this.planId(item), index, m === choice.effectiveMode ? '' : m);
              })
          }, (m: string) => m)
        }.width('100%')
      } else if (this.planTaskExecChoice(item, index)!.isBlocked && this.planTaskExecChoice(item, index)!.canFallbackToDefault) {
        Button(tr('perm_use_default_once'), { type: ButtonType.Capsule })
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .onClick(() => this.feed.setPlanPermissionOverride(this.planId(item), index, 'default'))
      }
    }
  }

  private plannedTaskCoveredTargetId(task: Record<string, Object>): string {
    const cov = Wire.object(task, 'covered_by');
    const covId = Wire.text(cov, 'todo_id') || parseTodoUrlId(Wire.text(cov, 'todo_url'));
    if (covId) return covId;
    const tid = Wire.text(task, 'todo_id');
    if (!tid) return '';
    return this.supersededInfoForTodo({}, tid)?.todoId || '';
  }

  @Builder planCoveredTaskButton(notice: UnstartedHandoffMeta, task: Record<string, Object>, index: number) {
    if (notice.kind === 'covered') {
      if (this.plannedTaskCoveredTargetId(task) || Wire.text(Wire.object(task, 'covered_by'), 'todo_url')) {
        Button(tr('w42b2_plan_view_task'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
          .constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
          .onClick(() => {
            const cov = Wire.object(task, 'covered_by');
            this.openCoveringTodoTarget(this.plannedTaskCoveredTargetId(task), Wire.text(cov, 'todo_title'), Wire.text(cov, 'todo_url'));
          })
          .id('assistant.plan.task.view_covering.' + String(index))
      }
    }
  }

  @Builder planSettledTaskButton(item: Record<string, Object>, cov: PlanSettledCoveredTask, idx: number) {
    if (cov.todoId || cov.todoUrl) {
      Button(tr('w42b2_plan_view_task'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
        .constraintSize({ minHeight: Tokens.touch })
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.link)
        .onClick(() => this.openCoveringTodoTarget(cov.todoId || '', cov.todoTitle || '', cov.todoUrl || ''))
        .id('assistant.plan.settled.view.' + this.planId(item) + '.' + String(idx))
    }
  }

  @Builder renderPlan(item: () => Record<string, Object>, summary: boolean, actionsPinned: boolean) {
    AssistantPlanCard({
      model: this.model, feed: this.feed, item: item(), active: this.active, detailOnly: this.detailOnly,
      summary: summary, actionsPinned: actionsPinned,
      detailButton: (current: () => Record<string, Object>, view: () => PlanSummaryView): void => this.planDetailButton(current, view),
      editButton: (current: Record<string, Object>): void => this.planEditButton(current),
      startButton: (current: Record<string, Object>, label: () => string, enabled: () => boolean, startPlan: (id: string) => void): void =>
        this.planStartButton(current, label, enabled, startPlan),
      overlapAction: (current: Record<string, Object>): void => this.planOverlapAction(current),
      permissionModes: (current: Record<string, Object>, index: number): void => this.planPermissionModes(current, index),
      coveredTaskButton: (notice: UnstartedHandoffMeta, task: Record<string, Object>, index: number): void =>
        this.planCoveredTaskButton(notice, task, index),
      settledTaskButton: (current: Record<string, Object>, cov: PlanSettledCoveredTask, idx: number): void =>
        this.planSettledTaskButton(current, cov, idx),
      onLink: (address: string) => this.onLink(address),
      supersededTargetsMap: (): Map<string, SupersededTarget> => this.supersededTargetsMap()
    })
  }

  @Builder agentRow(todoId: string, agent: Record<string, Object>) {
    if (this.feed.openAgent(todoId, agent)) {
      ComposeListItemV2({ contentItemV2: receiptAgentContent(this.model, this.feed.openAgent(todoId, agent), agent) })
        .onClick(() => this.openAgentSession(todoId, agent)).accessibilityText(tr('assistant_feed_open_agent'))
    }
  }

  @Builder decisionAsideItems(todo: Record<string, Object>, actions: DecisionCardActions) {
    if (actions.later || actions.dismiss) {
      if (actions.later) {
        MenuItem({ content: tr('card_action_later') })
          .onClick(() => {
            this.feed.putDecisionAsideLater(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
            if (this.expandedEntry === 'todo:' + Wire.text(todo, 'id')) this.expandedEntry = '';
          })
      }
      if (actions.dismiss) {
        MenuItem({ content: tr('card_action_dismiss') })
          .enabled(!actions.dismiss.disabled && this.feed.decisionOutcome(
            this.feed.decisionRoundKey(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'))
          ) !== 'busy')
          .onClick(() => {
            if (actions.dismiss && actions.dismiss.disabled) return;
            const ask = Wire.object(todo, 'ask');
            void this.feed.dismissTodoDecision(
              Wire.text(todo, 'id'),
              Wire.text(ask, 'asked_at'),
              '',
              actions.isBlockedRound || Boolean(this.blockedChoiceFor(todo))
            );
          })
      }
    }
  }

  @Builder decisionResponseItems(todo: Record<string, Object>, actions: DecisionCardActions) {
    if (!actions.isBlockedRound && !this.blockedChoiceFor(todo) &&
      (actions.askInMain || this.todoFixedResponses(todo).length > 0)) {
      if (actions.askInMain) {
        MenuItem({ content: tr('card_action_ask_in_main') })
          .onClick(() => this.openAssistantMainChat(todo))
      }
      ForEach(this.todoFixedResponses(todo), (code: string) => {
        MenuItem({ content: this.fixedResponseLabel(code) })
          .onClick(() => {
            void this.feed.answerTodoDecision(
              Wire.text(todo, 'id'),
              Wire.text(Wire.object(todo, 'ask'), 'asked_at'),
              '',
              code,
              this.fixedResponseLabel(code)
            );
          })
      }, (code: string) => code)
    }
  }

  @Builder decisionMenuContent(todo: Record<string, Object>, actions: DecisionCardActions) {
    AssistantTrayDecisionMenu({
      actions: actions,
      showResponses: !actions.isBlockedRound && !this.blockedChoiceFor(todo) &&
        (Boolean(actions.askInMain) || this.todoFixedResponses(todo).length > 0),
      asideItems: (): void => this.decisionAsideItems(todo, actions),
      responseItems: (): void => this.decisionResponseItems(todo, actions)
    })
  }

  private blockedTerminalTarget(todo: Record<string, Object>): string[] | undefined {
    const ask = Wire.object(todo, 'ask');
    const key = this.feed.decisionRoundKey(Wire.text(todo, 'id'), Wire.text(ask, 'asked_at'));
    const blocker = this.feed.decisionBlocker(key);
    if (blocker?.mid && blocker?.sid) {
      return [blocker.mid, blocker.sid];
    }
    const from = Wire.object(ask, 'from');
    const fromMid = Wire.text(from, 'machine_id') || Wire.text(from, 'machine');
    const fromSid = Wire.text(from, 'session_id') || Wire.text(from, 'session');
    if (fromMid && fromSid) {
      return [fromMid, fromSid];
    }
    const agents = Wire.rows(todo, 'agents');
    for (let i = 0; i < agents.length; i++) {
      const agent = agents[i];
      if (Wire.text(agent, 'released_at') || Wire.text(agent, 'dismissed_at')) continue;
      const mid = Wire.text(agent, 'machine_id');
      const sid = Wire.text(agent, 'session_id');
      if (mid && sid) return [mid, sid];
    }
    for (let i = 0; i < agents.length; i++) {
      const mid = Wire.text(agents[i], 'machine_id');
      const sid = Wire.text(agents[i], 'session_id');
      if (mid && sid) return [mid, sid];
    }
    return undefined;
  }

  private openBlockedTerminal(todo: Record<string, Object>): void {
    const target = this.blockedTerminalTarget(todo);
    if (!target) return;
    const mid = target[0];
    const sid = target[1];
    const listed = this.model.sessions.find((row: ResourceRow) =>
      row.machine === mid && (row.session || row.id) === sid
    );
    this.trayOpen = false;
    if (listed) {
      this.onOpenSession(listed);
      return;
    }
    const row = new ResourceRow(sid, sid, 'session');
    row.machine = mid;
    row.session = sid;
    row.manager = this.feed.owner;
    this.onOpenSession(row);
  }

  private hasBlockedTerminalTarget(todo: Record<string, Object>): boolean {
    return Boolean(this.blockedTerminalTarget(todo));
  }

  private visualScreenshotsFor(todoId: string, todo: Record<string, Object>): VisualEvidenceScreenshot[] {
    return this.images.visualScreenshotsFor(todoId, todo);
  }
  private decisionMachineId(todo: Record<string, Object>): string {
    return this.images.decisionMachineId(todo);
  }
  private decisionInlineImagePaths(todo: Record<string, Object>): string[] {
    return this.images.decisionInlineImagePaths(todo);
  }

  @Builder visualShotButton(todoId: string, todo: Record<string, Object>, shot: VisualEvidenceScreenshot) {
    if (this.visualScreenshotsFor(todoId, todo).length > 0) {
      Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
        visualShotContent(this.images, todoId, shot, this.environment)
      }
      .padding(0)
      .backgroundColor(Color.Transparent)
      .constraintSize({ minHeight: Tokens.touch })
      .accessibilityText(tr('w42b2_image_open').replace('{name}', shot.label))
      .onClick(() => {
        if (this.images.visualShotFailed(todoId, shot)) {
          this.images.retryVisualShot(todoId, shot);
        } else {
          this.images.previewVisualShot(todoId, shot);
        }
      })
      .id('tray.decision.visual.' + todoId + '.' + shot.id)
    }
  }

  @Builder inlineImageButton(todoId: string, todo: Record<string, Object>, filePath: string, idx: number) {
    if (this.decisionMachineId(todo) && this.decisionInlineImagePaths(todo).length > 0) {
      Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
        inlineImageContent(this.images, todoId, todo, filePath, this.environment)
      }
      .padding(0)
      .backgroundColor(Color.Transparent)
      .constraintSize({ minHeight: Tokens.touch })
      .accessibilityText(tr('w42b2_image_open').replace('{name}', fileBaseName(filePath)))
      .onClick(() => {
        const mid = this.decisionMachineId(todo);
        if (this.images.inlineImageFailed(todoId, mid, filePath)) {
          this.images.retryInlineImage(todoId, mid, filePath);
        } else {
          this.images.previewInlineImage(todoId, mid, filePath);
        }
      })
      .id('tray.decision.inline_img.' + todoId + '.' + String(idx))
    }
  }

  @Builder imageCloseButton() {
    Button(tr('close'), { type: ButtonType.Capsule })
      .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .constraintSize({ minHeight: Tokens.touch })
      .onClick(() => { this.images.enlargedImageOpen = false; })
      .id('tray.decision.image_viewer.close')
  }

  @Builder renderTrayImage() {
    AssistantTrayImageViewer({ images: this.images, closeButton: (): void => this.imageCloseButton() })
  }

  @Builder traySubtaskButton(sub: RowStepsSubtask) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      planSubtaskContent(sub, this.subtaskStateLabel(sub.state), this.environment)
    }
      .width('100%').padding({ left: this.trayRows.some((r: TaskTrayRow): boolean => r.key() === this.expandedEntry && !!resolveTrayRowAgentMeta(this.model, this.feed, r, this.needsTimeNow, this.environment.isCompactSlab)) ? 36 : 22, right: 12 }).backgroundColor(Color.Transparent)
      .accessibilityText(tr('w42b2_open_subtask_a11y').replace('{title}', sub.title)
        .replace('{state}', this.subtaskStateLabel(sub.state)))
      .onClick(() => { Haptics.tap(); this.openSubtaskById(sub.id); })
      .id('action-tray.step.' + sub.id)
  }

  @Builder trayOpenTaskButton(entry: TaskTrayRow) {
    if (entry.resource) {
      Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
        outlineOpenTaskContent(this.environment)
      }
        .constraintSize({ minHeight: Tokens.touch }).padding({ left: resolveTrayRowAgentMeta(this.model, this.feed, entry, this.needsTimeNow, this.environment.isCompactSlab) ? 56 : 42, right: Tokens.page }).backgroundColor(Color.Transparent)
        .accessibilityText(tr('card_action_open_task') + ' ' + entry.title)
        .onClick(() => { this.trayOpen = false; this.onOpenTodo(entry.resource!); })
        .id('action-tray.open-task.' + entry.id)
    }
  }

  @Builder restoreButton(entry: TaskTrayRow, todo: Record<string, Object>) {
    if (this.feed.isDecisionPutAside(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) {
      Button(tr('card_action_undo'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .onClick(() => {
          this.feed.restoreDecisionAsideLater(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
        })
        .id('tray.decision.restore.' + entry.id)
    }
  }

  @Builder blockedButtons(entry: TaskTrayRow, todo: Record<string, Object>) {
    if (this.blockedChoiceFor(todo)) {
      Button(tr('w42b2_ask_blocked_resend'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
        .constraintSize({ minHeight: Tokens.touch })
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .enabled(this.blockedControlsFor(entry.id, todo).canResend)
        .onClick(() => { void this.resendBlockedDecision(todo); })
        .accessibilityText(tr('w44c_resend_answer').replace('{answer}', this.blockedChoiceFor(todo)))
        .id('tray.decision.blocked_resend.' + entry.id)
      if (this.blockedControlsFor(entry.id, todo).showInlineDismiss) {
        Button(tr('card_action_dismiss'), { type: ButtonType.Capsule })
          .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
          .constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .enabled(this.blockedControlsFor(entry.id, todo).canDismiss)
          .onClick(() => this.dismiss(entry.id, todo))
          .accessibilityText(tr('card_action_dismiss') + ': ' + this.blockedChoiceFor(todo))
          .id('tray.decision.blocked_dismiss.' + entry.id)
      }
      if (this.hasBlockedTerminalTarget(todo)) {
        Button(tr('screen_view_terminal'), { type: ButtonType.Capsule })
          .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
          .constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .onClick(() => this.openBlockedTerminal(todo))
          .id('tray.decision.blocked_terminal.' + entry.id)
      }
      Button({ type: ButtonType.Circle }) { moreDotsGlyph(Colors.secondary) }
        .attributeModifier(ButtonStyles.chrome)
        .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
        .accessibilityText(tr('more'))
        .bindMenu(this.decisionMenuContent(todo, this.decisionActionsFor(todo, true)))
        .id('tray.decision.more.' + entry.id)
    }
  }

  @Builder decisionButtons(entry: TaskTrayRow, todo: Record<string, Object>, confirmationKey: string) {
    ForEach(todoDecisionOptions(todo), (opt: Record<string, Object>, idx: number) => {
      Button(
        this.feed.isDecisionArmed(confirmationKey, idx)
          ? tr('confirm') + ': ' + Wire.text(opt, 'label')
          : Wire.text(opt, 'label'),
        { type: ButtonType.Capsule }
      )
        .attributeModifier(idx === 0 ? ButtonStyles.primaryFor(this.environment.isCompactSlab) : ButtonStyles.secondaryFor(this.environment.isCompactSlab))
        .constraintSize({ minHeight: Tokens.touch })
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .enabled(this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy' && !this.optionExecBlocked(opt))
        .onClick(() => {
          const ask = Wire.object(todo, 'ask');
          const exec = this.optionExecChoice(opt);
          if (this.feed.armDecisionOption(confirmationKey, idx)) {
            void this.feed.answerTodoDecision(
              entry.id,
              Wire.text(ask, 'asked_at'),
              Wire.text(opt, 'label'),
              '',
              '',
              exec ? exec.selectedMode : '',
              exec ? exec.revision : ''
            );
          }
        })
        .id('tray.decision.option.' + String(idx) + '.' + entry.id)
    }, (opt: Record<string, Object>, idx: number) => String(idx) + ':' + Wire.text(opt, 'label'))

    ForEach(collectBlockedOfferGuidance(todoDecisionOptions(todo), (machine: string): string => this.machineLabel(machine), tr), (note: BlockedOfferGuidanceItem) => {
      Column({ space: Tokens.spaceXxs }) {
        Text(note.why)
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(note.unverified ? Colors.working : Colors.danger).wordBreak(WordBreak.BREAK_WORD).width('100%')
        if (note.next) {
          Text(note.next)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary).wordBreak(WordBreak.BREAK_WORD).width('100%')
        }
      }.width('100%').alignItems(HorizontalAlign.Start)
    }, (note: BlockedOfferGuidanceItem) => note.key)

    if (this.decisionActionsFor(todo, true).writeOther &&
      !this.feed.isDecisionReplyOpen(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
      Button(tr('card_action_other'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
        .constraintSize({ minHeight: Tokens.touch })
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .accessibilityText(tr('card_action_other_a11y').replace('{title}', entry.title))
        .onClick(() => {
          Haptics.tap();
          const key = this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
          this.feed.openDecisionReply(key);
        })
        .id('tray.decision.other.' + entry.id)
    }

    if (this.decisionActionsFor(todo, true).later || this.decisionActionsFor(todo, true).dismiss ||
      this.decisionActionsFor(todo, true).askInMain || this.todoFixedResponses(todo).length > 0) {
      Button({ type: ButtonType.Circle }) { moreDotsGlyph(Colors.secondary) }
        .attributeModifier(ButtonStyles.chrome)
        .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
        .accessibilityText(tr('more'))
        .bindMenu(this.decisionMenuContent(todo, this.decisionActionsFor(todo, true)))
        .id('tray.decision.more.' + entry.id)
    }
  }

  @Builder replyButtons(entry: TaskTrayRow, todo: Record<string, Object>) {
    if (this.decisionActionsFor(todo, true).writeOther &&
      this.feed.isDecisionReplyOpen(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
      Button(tr('cancel'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .accessibilityText(tr('cancel'))
        .enabled(this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'sending')
        .onClick(() => {
          const key = this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
          this.feed.closeDecisionReply(key);
        })
        .id('tray.decision.reply_cancel.' + entry.id)
      if (this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'unsure') {
        Button(tr('card_action_reply_check'), { type: ButtonType.Capsule })
          .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .accessibilityText(tr('card_action_reply_check'))
          .onClick(() => {
            const key = this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
            void this.feed.refreshDecisionReplyStatus(key);
          })
          .id('tray.decision.reply_check.' + entry.id)
      }
      Button(
        tr(
          this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'sending'
            ? 'card_action_reply_sending'
            : 'card_action_reply_send'
        ),
        { type: ButtonType.Capsule }
      )
        .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .accessibilityText(tr('card_action_reply_send'))
        .enabled(
          !!this.feed.decisionReplyDraft(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))).trim() &&
          !['sending', 'unsure'].includes(this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))))
        )
        .onClick(() => {
          const ask = Wire.object(todo, 'ask');
          const askId = Wire.text(ask, 'id') || Wire.text(ask, 'ask_id');
          const key = this.feed.decisionRoundKey(entry.id, Wire.text(ask, 'asked_at'));
          void this.feed.sendTodoDecisionWords(
            entry.id,
            Wire.text(ask, 'asked_at'),
            askId,
            Wire.text(todo, 'origin') || this.feed.conversationId,
            this.feed.decisionReplyDraft(key)
          );
        })
        .id('tray.decision.reply_send.' + entry.id)
    }
  }

  // The per-criterion review trigger was retired with the server route (#34278): criterion rows
  // remain visible as read-only acceptance evidence in the verify drawer. Whole-task return is
  // the only write path and carries the round's asked_at.

  @Builder returnButtons(entry: TaskTrayRow, todo: Record<string, Object>) {
    if (this.feed.isVerifyReturnOpen(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
      Button(tr('cancel'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .accessibilityText(tr('cancel'))
        .enabled(this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
        .onClick(() => {
          const key = this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
          this.feed.cancelVerifyReturn(key);
        })
        .id('tray.verify.return_cancel.' + entry.id)
      Button(tr('card_action_verify_return_submit'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .accessibilityText(tr('card_action_verify_return_submit'))
        .enabled(this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
        .onClick(() => {
          const askAt = Wire.text(Wire.object(todo, 'ask'), 'asked_at');
          const key = this.feed.verifyReturnKey(entry.id, askAt);
          // Per-criterion review is retired; submit the whole-task round return only.
          void this.feed.submitVerifyReturn(
            entry.id,
            askAt,
            Wire.text(todo, 'origin') || this.feed.conversationId,
            this.feed.verifyReturnDraft(key),
            tr('card_action_verify_returned')
          );
        })
        .id('tray.verify.return_submit.' + entry.id)
    }
  }

  @Builder verifyButtons(entry: TaskTrayRow, todo: Record<string, Object>) {
    Button(tr('verify_drawer_open_action'), { type: ButtonType.Capsule })
      .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .accessibilityText(tr('verify_drawer_open_action') + ' ' + entry.title)
      .enabled(this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
      .onClick(() => this.openTrayVerifySheet(todo))
      .id('tray.verify.details.' + entry.id)
    Button(tr('card_action_verify_return'), { type: ButtonType.Capsule })
      .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .accessibilityText(tr('card_action_verify_return') + ' ' + entry.title)
      .enabled(this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
      .onClick(() => {
        const askAt = Wire.text(Wire.object(todo, 'ask'), 'asked_at');
        const key = this.feed.verifyReturnKey(entry.id, askAt);
        this.feed.openVerifyReturn(key);
      })
      .id('tray.verify.return.' + entry.id)
    if (!askHasExecutionOffer(Wire.object(todo, 'ask'))) Button(tr('card_action_verify_pass'), { type: ButtonType.Capsule })
      .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .accessibilityText(tr('card_action_verify_pass') + ' ' + entry.title)
      .enabled(
        !todoAcceptanceRecheckWaiting(this.feed, entry, todo) &&
        this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy'
      )
      .onClick(() => {
        const ask = Wire.object(todo, 'ask');
        void this.feed.answerTodoDecision(entry.id, Wire.text(ask, 'asked_at'), '');
      })
      .id('tray.verify.pass.' + entry.id)
  }

  @Builder expandedTaskButtons(entry: TaskTrayRow) {
    if (this.todoIsHeldDelivery(entry.data)) {
      Button(this.markDoneButtonText(entry.data), { type: ButtonType.Capsule })
        .attributeModifier(
          this.markDoneArmedId === entry.id
            ? ButtonStyles.primaryFor(this.environment.isCompactSlab)
            : ButtonStyles.secondaryFor(this.environment.isCompactSlab)
        )
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .onClick(() => this.tapTrayMarkDone(entry.data))
        .id(this.markDoneArmedId === entry.id ? 'action-tray.mark-done.confirm' : 'action-tray.mark-done')
    }
    if (entry.resource) {
      Button(tr('card_action_open_task'), { type: ButtonType.Capsule })
        .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .onClick(() => {
          this.trayOpen = false;
          this.onOpenTodo(entry.resource!);
        })
        .id('action-tray.open-task.' + entry.id)
    }
  }

  @Builder headerButtons() {
    if ((this.trayBucket === 'needs' || this.trayBucket === 'verify') && isAcceptAllEligibleCount(this.acceptAllCandidates().length)) {
      Button({ type: ButtonType.Capsule }) {
        if (this.feed.acceptingVerifications) {
          LoadingProgress().width(16).height(16).color(Colors.onAction)
        } else {
          Text(tr('accept_all_button').replace('{count}', String(this.acceptAllCandidates().length)))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.onAction)
            .maxLines(1)
        }
      }
        .constraintSize({ minHeight: 32 })
        .responseRegion({ x: 0, y: -6, width: '100%', height: Tokens.controlBar })
        .padding({ left: 10, right: 10 })
        .backgroundColor(Colors.action)
        .enabled(!this.feed.acceptingVerifications && this.model.connected)
        .onClick(() => { this.promptAcceptAll(this.acceptAllCandidates()); })
        .id('tray-accept-all')
    }
    if (this.trayBucket !== 'summary') {
      Button({type:ButtonType.Normal}) {
        Row({ space: Tokens.spaceXxs }) {
          Text(tr('card_action_all_tasks'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .maxLines(1)
          SymbolGlyph(Symbols.expand)
            .fontSize('11vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
        }
        .padding({ left: Tokens.spaceS, right: Tokens.spaceXs })
      }.constraintSize({ minWidth: Tokens.touch, minHeight: Tokens.touch }).padding(0).backgroundColor(Color.Transparent)
        .accessibilityText(tr('card_action_all_tasks'))
        .onClick(() => { this.trayOpen=false; this.boardOpen=true; }).id('action-tray.board')
    }
    Button({type:ButtonType.Circle}) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('15vp').fontColor([Colors.secondary]) }
      .width(44).height(44).padding(0).backgroundColor(Color.Transparent).accessibilityText(tr('close')).onClick(() => this.trayOpen=false).id('action-tray.close')
  }

  @Builder trayRowButton(entry: TaskTrayRow, detail: () => string, note: () => string, expandable: () => boolean) {
    Button({type:ButtonType.Normal}) {
      trayRowContent(entry, this.environment, (): string => this.rowState(entry), detail, note,
        (): NeedsYouTimePart => this.needsTimeInfo(entry), expandable, (): boolean => this.expandedEntry === entry.key(),
        (): ProgressAgentMeta | undefined => resolveTrayRowAgentMeta(this.model, this.feed, entry, this.needsTimeNow, this.environment.isCompactSlab))
    }.width('100%').padding(0).backgroundColor(Color.Transparent)
      .id('chat.tasks.'+entry.kind+'.'+entry.id).accessibilityText(formatTrayRowA11y(entry, detail(), note(), resolveTrayRowAgentMeta(this.model, this.feed, entry, this.needsTimeNow, this.environment.isCompactSlab)))
      .onClick(() => { Haptics.tap(); this.activateTray(entry); })
  }

  @Builder boardCloseButton() {
    Button({type:ButtonType.Circle}) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('16vp').fontColor([Colors.ink]) }
      .width(36).height(36).responseRegion(ButtonStyles.touchRegion(36)).backgroundColor(Colors.sheetControl).accessibilityText(tr('close')).onClick(() => this.boardOpen=false).id('tasks-board-close')
  }

  @Builder boardRowButton(bucket: string, row: TaskTrayRow) {
    if (this.boardRows.some((row: TaskTrayRow) => row.bucket === bucket)) {
      Button({type:ButtonType.Normal}) {
        boardRowContent(row, this.environment, (): NeedsYouTimePart => this.needsTimeInfo(row), needsTimeTint)
      }.width('100%').padding(0).backgroundColor(Color.Transparent).onClick(() => this.openBoardRow(row)).id('tasks-board.'+row.kind+'.'+row.id)
    }
  }

  @Builder renderTaskBoard() {
    AssistantTaskBoard({
      boardRows: this.boardRows, boardBucketFilter: this.boardBucketFilter,
      timeKey: (row: TaskTrayRow): string => {
        const time = this.needsTimeInfo(row);
        return time.text ? ':' + time.tone + ':' + time.text : '';
      },
      closeButton: (): void => this.boardCloseButton(),
      rowButton: (bucket: string, row: TaskTrayRow): void => this.boardRowButton(bucket, row)
    })
  }

  @Builder trayPlanButtons(entry: TaskTrayRow, label: () => string, enabled: () => boolean, trayPlanAction: (kind: string) => void) {
    Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(8),cross:LengthMetrics.vp(8)}}) {
      Button(label())
        .attributeModifier(ButtonStyles.primary).flexGrow(1).flexShrink(0).id('tray.plan.start')
        .enabled(enabled())
        .onClick(() => trayPlanAction('start'))
      Row({space:8}) {
        Button(tr('tray_plan_edit')).attributeModifier(ButtonStyles.secondary).id('tray.plan.edit')
          .enabled(this.feed.planCanEdit(entry.id)).onClick(() => trayPlanAction('edit'))
        Button(tr('tray_plan_dismiss')).attributeModifier(ButtonStyles.secondary).id('assistant.plan.dismiss')
          .enabled(this.feed.planCanDismiss(entry.id)).onClick(() => trayPlanAction('dismiss'))
      }.flexShrink(0)
    }.width('100%').padding({left:16,right:16,top:8,bottom:8})
  }

  @Builder pinnedPlanActions(entry: TaskTrayRow, owner: string) {
    AssistantPlanCard({
      model: this.model, feed: this.feed, item: entry.data, footerEntry: entry, trayOwner: owner,
      trayButtons: (current: TaskTrayRow, label: () => string, enabled: () => boolean, action: (kind: string) => void): void =>
        this.trayPlanButtons(current, label, enabled, action),
      currentPinnedPlan: (scope: string): TaskTrayRow | undefined => scope === this.trayOwner ? this.pinnedTrayPlan : undefined,
      onFooterHeight: (height: number) => {
        if (height > 0 && Math.abs(height - this.planActionsHeight) > 0.5) this.planActionsHeight = height;
      }
    })
  }
  @Builder renderTrayPanel() {
    AssistantTrayPanel({
      model: this.model, feed: this.feed, images: this.images,
      visibleRows: this.visibleTrayRows(this.trayBucket), trayScroller: this.trayScroller,
      active: this.active, trayOpen: this.trayOpen, trayOwner: this.trayOwner, trayBucket: this.trayBucket,
      expandedEntry: this.expandedEntry, pinnedTrayPlan: this.pinnedTrayPlan, panelHeight: this.trayHeight(),
      showTitleCount: this.trayTitleHasCount(this.trayBucket), bucketCount: this.trayCount(this.trayBucket),
      bucketLabel: this.trayLabel(this.trayBucket),
      visualShotButton: (todoId: string, todo: Record<string, Object>, shot: VisualEvidenceScreenshot): void =>
        this.visualShotButton(todoId, todo, shot),
      inlineImageButton: (todoId: string, todo: Record<string, Object>, filePath: string, idx: number): void =>
        this.inlineImageButton(todoId, todo, filePath, idx),
      restoreButton: (entry: TaskTrayRow, todo: Record<string, Object>): void => this.restoreButton(entry, todo),
      blockedButtons: (entry: TaskTrayRow, todo: Record<string, Object>): void => this.blockedButtons(entry, todo),
      decisionButtons: (entry: TaskTrayRow, todo: Record<string, Object>, confirmationKey: string): void =>
        this.decisionButtons(entry, todo, confirmationKey),
      replyButtons: (entry: TaskTrayRow, todo: Record<string, Object>): void => this.replyButtons(entry, todo),
      returnButtons: (entry: TaskTrayRow, todo: Record<string, Object>): void => this.returnButtons(entry, todo),
      verifyButtons: (entry: TaskTrayRow, todo: Record<string, Object>): void => this.verifyButtons(entry, todo),
      expandedTaskButtons: (entry: TaskTrayRow): void => this.expandedTaskButtons(resolveTrayEntryTarget(this.model, this.feed, entry)),
      headerButtons: (): void => this.headerButtons(),
      traySubtaskButton: (sub: RowStepsSubtask): void => this.traySubtaskButton(sub),
      trayOpenTaskButton: (entry: TaskTrayRow): void => this.trayOpenTaskButton(resolveTrayEntryTarget(this.model, this.feed, entry)),
      rowButton: (entry: TaskTrayRow, detail: () => string, note: () => string, expandable: () => boolean): void =>
        this.trayRowButton(entry, detail, note, expandable),
      message: (item: Record<string, Object>): void => this.renderActivity((): Record<string, Object> =>
        this.trayRows.find((row: TaskTrayRow): boolean => row.kind === 'message' && row.id === Wire.text(item, 'id'))?.data || item, true),
      renderPlan: (item: Record<string, Object>, summary: boolean, pinned: boolean): void =>
        this.renderPlan((): Record<string, Object> =>
          this.trayRows.find((row: TaskTrayRow): boolean => row.kind === 'plan' && row.id === Wire.text(item, 'id'))?.data || item, summary, pinned),
      pinnedPlanActions: (entry: TaskTrayRow, owner: string): void => this.pinnedPlanActions(entry, owner),
      trayIsCurrent: (owner: string): boolean => this.trayOpen && this.active && this.trayOwner === owner && this.trayScope() === owner,
      onContentHeight: (height: number): void => { this.trayContentHeight = height; },
      onLink: (address: string): void => this.onLink(address),
      summaryProgressView: (): PinnedProgressView | null => this.summaryProgressView(),
      runProgressStripAction: (view: PinnedProgressView, spec: ProgressCardActionSpec, current: () => boolean): void => {
        void this.runProgressStripAction(view, spec, current);
      },
      openCardResource: (address: string): void => this.openCardResource(address),
      setWaveTrayInputFocus: (focused: boolean): void => this.setWaveTrayInputFocus(focused),
      alignOpenedTrayPlan: (entry: TaskTrayRow, area: Area): void => this.alignOpenedTrayPlan(entry, area),
      rowStepsFor: (entry: TaskTrayRow): RowStepsModel | undefined => this.rowStepsFor(entry),
      rowState: (entry: TaskTrayRow): string => this.rowState(entry),
      supersededInfoForTodo: (todo: Record<string, Object>, todoId: string): SupersededInfo | undefined =>
        this.supersededInfoForTodo(todo, todoId),
      canWriteOther: (todo: Record<string, Object>): boolean => !!this.decisionActionsFor(todo, true).writeOther,
      blockedChoiceFor: (todo: Record<string, Object>): string => this.blockedChoiceFor(todo),
      todoFixedResponses: (todo: Record<string, Object>): string[] => this.todoFixedResponses(todo)
    })
  }

  private metric(points:number):number {
    return points*Math.min(67/51,Math.max(1,this.environment.fontScale));
  }
  private adjustDockHeight(up: boolean, low: number, span: number, measured: number): void {
    const choice = this.model.questionCardHeightShare >= 0 ? this.model.questionCardHeightShare :
      span > 0 ? (Math.max(low, Math.min(low + span, measured)) - low) / span : 1;
    this.model.setQuestionCardHeight(Math.max(0, Math.min(1, choice + (up ? .25 : -.25)))).catch((): void => {});
  }
  private canMoveDecision(next:boolean):boolean {
    return next ? this.decisionPager!.position(this.decisionIds)<this.decisionIds.length-1 : this.decisionPager!.position(this.decisionIds)>0;
  }
  @Builder decisionArrowButton(next:boolean) {
    Button({type:ButtonType.Normal}) {
      decisionArrow(next, (forward: boolean): boolean => this.canMoveDecision(forward),
        (points: number): number => this.metric(points), this.environment)
    }.width(this.metric(44)).height(this.metric(44)-16).padding(0).backgroundColor(Color.Transparent)
      .responseRegion({x:0,y:-8,width:this.metric(44),height:this.metric(44)}).accessibilityText(tr(next ? 'decision_next' : 'decision_previous'))
      .enabled(this.canMoveDecision(next))
      .onClick(() => this.moveDecision(next ? 1 : -1)).id(next ? 'chat.decisions.next' : 'chat.decisions.previous')
  }

  private syncActionBarScroll(): void {
    try {
      const x = Math.max(0, Number(this.actionBarScroller.currentOffset()?.xOffset || 0));
      if (Number.isFinite(x) && Math.abs(x - this.actionBarScrollX) > 0.5) {
        this.actionBarScrollX = x;
      }
    } catch (_) {
      // Unattached scroller before initial mount.
    }
  }

  private actionBarHasOverflow(): boolean {
    return this.actionBarViewportWidth > 0 &&
      this.actionBarContentWidth - (Tokens.spaceXl + Tokens.gap) - this.actionBarScrollX > this.actionBarViewportWidth + 1;
  }

  private trayCountBadgeShown(bucket: string): boolean {
    if (bucket === 'progress') return this.trayProjection.running.fromServer || !this.model.supportsAssistantTray();
    return true;
  }
  private trayTitleHasCount(bucket: string): boolean {
    return this.trayCountBadgeShown(bucket);
  }

  private async runProgressStripAction(view: PinnedProgressView, spec: ProgressCardActionSpec, current: () => boolean): Promise<void> {
    const item = summaryEnvelopeItem(view);
    const presentation = AssistantViewModel.acquire(this.model, this.feed, item, view.id, this.active && this.trayOpen);
    if (!presentation) return;
    const slots: ExtensionUIPageActionSlot[] = presentation.allActionSlots();
    const found: ExtensionUIPageActionSlot | undefined = slots.find((slot: ExtensionUIPageActionSlot) => Wire.text(slot.action, 'id') === spec.id);
    if (!found) return;
    const confirmText = spec.confirm || Wire.text(found.action, 'confirm');
    if (confirmText) {
      this.getUIContext().showAlertDialog({
        title: confirmText,
        message: spec.title || tr('progress_undo_action'),
        primaryButton: { value: tr('cancel'), action: () => {} },
        secondaryButton: {
          value: tr('confirm'),
          action: (): void => {
            if (!current()) return;
            presentation.performPageAction(found.key, spec.id, found.page, true).catch((): void => {});
          }
        }
      });
      return;
    }
    await presentation.performPageAction(found.key, spec.id, found.page, false).catch(() => {});
  }
  private trayCount(bucket: string): number {
    if (bucket === 'needs') return needsTrayCount(this.trayRows);
    if (bucket === 'progress' && this.trayProjection.running.fromServer) return this.trayProjection.running.n;
    if (bucket === 'verify' && this.trayProjection.verify.fromServer) return this.trayProjection.verify.n;
    if (bucket === 'parked' && this.trayProjection.parked.fromServer) return this.trayProjection.parked.n;
    if (bucket === 'review' && this.trayProjection.review.fromServer) return this.trayProjection.review.n;
    if (bucket === 'done') {
      if (this.trayProjection.finished.fromServer) return this.trayProjection.finished.n;
      return this.trayRows.filter((r: TaskTrayRow) =>
        r.bucket === 'done' && (r.kind !== 'todo' || isFreshFinishedTodo(r.data, r.at))
      ).length;
    }
    return this.trayRows.filter((r: TaskTrayRow) => r.bucket === bucket).length;
  }
  @Builder decisionEntryButton() {
    Button({type:ButtonType.Capsule}) {
      decisionEntry((): boolean => this.shownDecisions.length > 0, (): number => this.decisionIds.length,
        (): number => this.decisionPager!.arrived(this.decisionIds), this.environment)
    }.constraintSize({minHeight:32}).padding({left:11,right:11,top:5,bottom:5})
      .fontColor(this.shownDecisions.length ? Colors.onAction : Colors.ink)
      .backgroundColor(this.shownDecisions.length ? Colors.action : (Colors.styleCard || Colors.sheetBackground))
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.environment.dark),
        radius: Tokens.radiusCapsule
      })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .scale({
        x: this.pressedTrayChip === 'decisions' ? MotionTokens.pressScale : 1,
        y: this.pressedTrayChip === 'decisions' ? MotionTokens.pressScale : 1
      })
      .animation(Motion.release(this.environment.reduceMotion))
      .onTouch((event: TouchEvent) => {
        if (event.type === TouchType.Down) this.pressedTrayChip = 'decisions';
        else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
          if (this.pressedTrayChip === 'decisions') this.pressedTrayChip = '';
        }
      })
      .responseRegion({x:0,y:-6,width:'100%',height:44}).accessibilitySelected(this.shownDecisions.length>0)
      .accessibilityText(tr('decision_to_decide')+' '+String(this.decisionIds.length))
      .onClick(() => { Haptics.tap(); this.toggleDecisions(); }).id('chat.decisions.toggle')
  }
  private summaryEntryIsSelected(): boolean {
    return this.trayOpen && this.trayBucket === 'summary';
  }
  private summaryEntryCountValue(): number | null {
    return summaryEntryCount(this.summaryProgressView());
  }
  private summaryEntryNeedsLook(): boolean {
    return !!(this.summaryProgressView()?.needsLook);
  }
  private summaryEntryAccessibility(): string {
    const count = this.summaryEntryCountValue();
    const isNew = this.summaryEntryNeedsLook();
    return [tr('summary_entry_title'), count !== null ? String(count) : '', isNew ? tr('summary_entry_new') : '']
      .filter((part: string) => !!part)
      .join(' · ');
  }
  @Builder summaryEntry() {
    Button({ type: ButtonType.Capsule }) {
      summaryEntryContent(this.environment, (): boolean => this.summaryEntryIsSelected(),
        (): number | null => this.summaryEntryCountValue(), (): boolean => this.summaryEntryNeedsLook())
    }
      .constraintSize({ minHeight: 32 })
      .padding({ left: 11, right: 9, top: 5, bottom: 5 })
      .backgroundColor(this.summaryEntryIsSelected() ? Colors.action : (Colors.styleCard || Colors.sheetBackground))
      .border({
        width: this.summaryEntryNeedsLook() ? SUMMARY_BORDER_MEDIUM : PhoneStyle.surfaceEdgeWidth(0.5),
        color: this.summaryEntryNeedsLook() ? Colors.ai : PhoneStyle.cardBorder(this.environment.dark),
        radius: Tokens.radiusCapsule
      })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .scale({
        x: this.pressedTrayChip === 'summary' ? MotionTokens.pressScale : 1,
        y: this.pressedTrayChip === 'summary' ? MotionTokens.pressScale : 1
      })
      .animation(Motion.release(this.environment.reduceMotion))
      .onTouch((event: TouchEvent) => {
        if (event.type === TouchType.Down) this.pressedTrayChip = 'summary';
        else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
          if (this.pressedTrayChip === 'summary') this.pressedTrayChip = '';
        }
      })
      .responseRegion({ x: 0, y: -6, width: '100%', height: 44 })
      .accessibilitySelected(this.summaryEntryIsSelected())
      .accessibilityText(this.summaryEntryAccessibility())
      .onClick(() => { Haptics.tap(); this.openTray('summary'); })
      .id('chat.tasks.summary')
  }
  @Builder taskDock() {
    Column({space:Tokens.fine}) {
      if (this.trayOpen) this.renderTrayPanel()
      if (this.decisionPager && this.shownDecisions.length) {
        AssistantApprovalCard({
          model: this.model, requests: this.requests, decisionPager: this.decisionPager,
          decisionIds: this.decisionIds, shownDecisions: this.shownDecisions, scope: this.trayScope(),
          supervised: this.supervised(this.shownDecisions[0]), actionBarHeight: this.actionBarHeight,
          dockRoom: this.dockRoom, composerHeight: this.composerHeight, mainDockSpace: this.mainDockSpace,
          arrowButton: (next: boolean): void => this.decisionArrowButton(next),
          adjustHeight: (up: boolean, low: number, span: number, measured: number): void =>
            this.adjustDockHeight(up, low, span, measured),
          moveDecision: (offset: number): void => this.moveDecision(offset),
          decisionVisible: (request: Decision, scope: string): boolean => this.decisionVisible(request, scope),
          openQuestionSource: (row: TaskQuestionRow, scope: string): void => this.openQuestionSource(row, scope),
          onLink: (address: string): void => this.onLink(address),
          onScopedLink: (address: string, manager: string): void => {
            if (this.onScopedLink) this.onScopedLink(address, manager || this.feed.owner);
            else this.onLink(address);
          }
        })
      }
      Stack({ alignContent: Alignment.End }) {
        Scroll(this.actionBarScroller) {
          // Keep the leading inset and reserve a full gap beyond the trailing fade; compact pill spacing so en-US buckets fit without clipping.
          Row({space:6}) {
            if (this.decisionPager && this.decisionIds.length) this.decisionEntryButton()
            ForEach(['needs','progress','verify','parked','review','done'],(bucket:string) => {
              if (bucket==='needs' || bucket==='progress' || this.trayBucket===bucket && this.trayOpen || this.trayRows.some((r:TaskTrayRow) => r.bucket===bucket)) Button({type:ButtonType.Capsule}) {
                Row({space:5}) {
                  Text(this.trayLabel(bucket))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(this.trayOpen && this.trayBucket===bucket ? 600 : FontWeight.Medium)
                    .fontColor(this.trayOpen && this.trayBucket===bucket ? Colors.onAction : this.trayCount(bucket) > 0 ? Colors.ink : Colors.secondary)
                  if (this.trayCountBadgeShown(bucket) && this.trayCount(bucket) > 0) Text(String(this.trayCount(bucket)))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontWeight(600)
                    .fontColor(this.trayOpen && this.trayBucket===bucket ? Colors.onAction : bucket === 'needs' ? Colors.needsMark : Colors.secondary)
                }
              }.constraintSize({minHeight:32}).flexShrink(0).padding({left:12,right:12,top:5,bottom:5})
                .backgroundColor(this.trayOpen && this.trayBucket===bucket ? Colors.action : Colors.control)
                .border({
                  width: this.trayOpen && this.trayBucket===bucket ? 0 : PhoneStyle.surfaceEdgeWidth(0.5),
                  color: this.trayOpen && this.trayBucket===bucket ? Color.Transparent : PhoneStyle.cardBorder(this.environment.dark),
                  radius: Tokens.radiusCapsule
                })
                .shadow(this.trayOpen && this.trayBucket===bucket ? PhoneStyle.cardElevation(this.environment.dark) : { radius: 0, color: Color.Transparent })
                .scale({
                  x: this.pressedTrayChip === bucket ? MotionTokens.pressScale : 1,
                  y: this.pressedTrayChip === bucket ? MotionTokens.pressScale : 1
                })
                .animation(Motion.release(this.environment.reduceMotion))
                .onTouch((event: TouchEvent) => {
                  if (event.type === TouchType.Down) this.pressedTrayChip = bucket;
                  else if (event.type === TouchType.Up || event.type === TouchType.Cancel) {
                    if (this.pressedTrayChip === bucket) this.pressedTrayChip = '';
                  }
                })
                .responseRegion({x:0,y:-6,width:'100%',height:44}).accessibilitySelected(this.trayOpen && this.trayBucket===bucket)
                .accessibilityText(this.trayCountBadgeShown(bucket) ? this.trayLabel(bucket)+'、'+String(this.trayCount(bucket)) : this.trayLabel(bucket))
                .onClick(() => { Haptics.tap(); this.openTray(bucket); }).id('chat.tasks.'+bucket)
            },(bucket:string) => bucket)
            if (this.hasSummaryEntry()) this.summaryEntry()
          }.onSizeChange((_before: SizeOptions, size: SizeOptions): void => {
            const w = Number(size.width);
            if (Number.isFinite(w) && w > 0 && Math.abs(w - this.actionBarContentWidth) > 0.5) {
              this.actionBarContentWidth = w;
              this.syncActionBarScroll();
            }
          }).padding({ left: Tokens.fine, right: Tokens.spaceXl + Tokens.gap, top: 2, bottom: 3 })
        }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).width('100%').align(Alignment.Start)
          .onDidScroll((): void => this.syncActionBarScroll())
          .onAreaChange((_before:Area,area:Area):void => {
            const w = Number(area.width);
            if (Number.isFinite(w) && w > 0 && Math.abs(w - this.actionBarViewportWidth) > 0.5) {
              this.actionBarViewportWidth = w;
              this.syncActionBarScroll();
            }
            const h=Number(area.height);if (h>0 && Math.abs(h-this.actionBarHeight)>0.5) this.actionBarHeight=h;
          })
        Row()
          .width(36)
          .height(this.actionBarHeight)
          .linearGradient({
            direction: GradientDirection.Right,
            colors: [
              [Colors.canvasFogStart, 0],
              [Colors.canvas, 1]
            ]
          })
          .opacity(!Colors.stylePage && this.actionBarHasOverflow() ? 1 : 0)
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id('chat.tasks.edge_fade')
      }.width('100%').margin({top:this.shownDecisions.length ? Tokens.page : 0})
    }.width('100%').alignItems(HorizontalAlign.Start).padding({top:3,bottom:Tokens.fine})
  }

  @Builder receiptButton(item: Record<string, Object>, projection: AssistantReceiptProjection) {
    Button({ type: ButtonType.Normal }) {
      receiptSummaryContent(projection, this.environment)
    }.buttonStyle(ButtonStyleMode.NORMAL).backgroundColor(Colors.styleCard || Colors.sheetBackground).borderRadius(Tokens.card)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.card })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .padding(Tokens.page).width('100%').enabled(this.active).onClick(() => { Haptics.tap(); this.openDetail(item); })
      .id('assistant.detail.receipt.' + Wire.text(item, 'id')).accessibilityText(tr('assistant_detail_view_receipt') + ' ' + projection.title + ' ' + tr('assistant_detail_receipt_' + projection.outcome) + ' ' + projection.summary)
  }

  @Builder receiptActions(item: Record<string, Object>, projection: AssistantReceiptProjection, todoId: string,
    todo: Record<string, Object>) {
    if (this.feed.todoError) {
      Text(tr(this.feed.todoError))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick((): void => { void this.feed.refresh(); })
    }
    if (this.feed.error) Row({ space: Tokens.gap }) {
      Text(tr(this.feed.error))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.needs).layoutWeight(1)
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick((): void => {
          void this.feed.locateItem(Wire.text(item, 'id'), 'receipt');
        })
    }.width('100%')
    if (projection.recovery) {
      Button({ type: ButtonType.Circle }) { if (IconActions.busy('assistant_detail_' + projection.recovery)) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.onAction); else SymbolGlyph(IconActions.symbol('assistant_detail_' + projection.recovery)).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_detail_' + projection.recovery, true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('assistant_detail_' + projection.recovery)).bindTips(tr('assistant_detail_' + projection.recovery))
        .enabled(projection.recovery === 'retry' ? this.feed.canRetryReceipt(Wire.text(item, 'id'), todoId) :
          this.feed.canContinueReceipt(Wire.text(item, 'id'), todoId))
        .onClick((): void => { void this.feed.retryReceipt(Wire.text(item, 'id'), todoId, projection.recovery); })
        .id('assistant.detail.recovery.' + Wire.text(item, 'id'))
    }
    if (todoId && Object.keys(todo).length > 0) {
      ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('assistant_detail_open_task') }) })
        .onClick(() => this.openTodo(todoId)).accessibilityText(tr('assistant_detail_open_task'))
      ForEach(receiptAgents(this.feed.todo(todoId)), (agent: Record<string, Object>): void => this.agentRow(todoId, agent),
        (agent: Record<string, Object>): string => Wire.text(agent, 'machine_id') + '/' + Wire.text(agent, 'session_id'))
    }
  }

  private messageAsideLater(item: Record<string, Object>): boolean { return messageAsideLater(item); }
  private messageAsideDismiss(item: Record<string, Object>): CardActionState | undefined { return messageAsideDismiss(item); }

  @Builder messageAsideMenu(item: Record<string, Object>) {
    Menu() {
      if (this.messageAsideLater(item) || this.messageAsideDismiss(item)) {
        MenuItemGroup({ header: tr('card_action_put_it_aside') }) {
          if (this.messageAsideLater(item)) {
            MenuItem({ content: tr('card_action_later') })
              .onClick(() => {
                Haptics.tap();
                this.feed.putWriteBackAsideLater(this.messageId(item));
              })
          }
          if (this.messageAsideDismiss(item)) {
            MenuItem({ content: tr('card_action_dismiss') })
              .enabled(!this.messageAsideDismiss(item)!.disabled && this.feed.messageCanDismiss(item))
              .onClick(() => {
                if (this.messageAsideDismiss(item)!.disabled) return;
                void this.feed.dismissMessage(this.messageId(item));
              })
          }
        }
      }
    }
  }

  @Builder cardDetailsSheetBuilder() {
    CardDetailsSheet({
      title: this.cardDetailsTitle || tr('disclosure_details'),
      bodyText: this.cardDetailsBody,
      bodyFormat: this.cardDetailsFormat,
      outwardWrite: this.cardDetailsOutward,
      rawLabel: tr('disclosure_original'),
      rawText: this.cardDetailsRaw,
      onLink: (address: string) => this.onLink(address),
      onClose: () => { this.cardDetailsOpen = false; }
    })
  }

  @Builder trayVerifySheetBuilder() {
    if (this.trayVerifyDrawerRow && this.trayVerifyDrawerItem) {
      VerifyDrawerSheet({
        model: this.model,
        feed: this.feed,
        item: this.trayVerifyDrawerItem!,
        row: this.trayVerifyDrawerRow!,
        active: this.active && this.model.connected,
        showsOpen: true,
        onLink: (address: string) => this.onLink(address),
        onOpen: () => {
          const id = Wire.text(this.trayVerifyDrawerRow!, 'id');
          const todo = id ? this.feed.openTodo(id) : undefined;
          if (todo) this.onOpenTodo(todo);
        },
        onClose: () => { this.trayVerifyDrawerOpen = false; }
      })
    }
  }

  @Builder asideButton(item: Record<string, Object>) {
    if (this.feed.isWriteBackAside(this.messageId(item))) {
      Button({ type: ButtonType.Capsule }) {
        asidePillContent(this.environment)
      }
      .constraintSize({ minHeight: Tokens.touch })
      .backgroundColor(Colors.control)
      .onClick(() => {
        Haptics.tap();
        this.feed.restoreWriteBackAsideLater(this.messageId(item));
      })
      .id('assistant.message.aside_pill.' + this.messageId(item))
    }
  }

  @Builder messageTask(item: Record<string, Object>) {
    if (this.messageTodoId(item) && Object.keys(this.messageTodo(item)).length > 0) {
      ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(this.messageTodo(item), 'title'),
        secondaryText: feedStateLabel(this.todoState(this.messageTodoId(item))) }) }).onClick(() => this.openMessageTodo(item))
    }
  }

  @Builder messageActions(item: Record<string, Object>) {
    if (this.messageState(item) === 'open') {
      Row({ space: Tokens.gap }) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_send')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_send', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('assistant_feed_send')).bindTips(tr('assistant_feed_send')).enabled(this.feed.messageCanSend(item)).onClick(() => this.confirmSend(item))
        if (this.messageAsideLater(item) || this.messageAsideDismiss(item)) {
          Button({ type: ButtonType.Circle }) { moreDotsGlyph(Colors.secondary) }
            .attributeModifier(ButtonStyles.chrome)
            .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
            .accessibilityText(tr('more'))
            .bindMenu(this.messageAsideMenu(item))
            .id('assistant-feed.more.' + this.messageId(item))
        }
      }.width('100%')
    } else if (this.messageState(item) === 'pending') {
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick((): void => { void this.feed.refresh(); })
    } else if (this.messageState(item) === 'dismissed' && this.feed.messageCanUndo(item)) {
      Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_undo_dismiss')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_undo_dismiss', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('assistant_feed_undo_dismiss')).bindTips(tr('assistant_feed_undo_dismiss')).onClick((): void => { void this.feed.undoDismissMessage(this.messageId(item)); })
    }
  }

  @Builder inboxButton(item: Record<string, Object>) {
    if (Wire.text(item, 'ref')) Button({ type: ButtonType.Normal }) { Row({ space: Tokens.inset }) {
      Text(tr('assistant_feed_open_inbox'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).layoutWeight(1)
      SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
    }.width('100%').constraintSize({ minHeight: Tokens.touch }) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).width('100%').padding({ left: Tokens.page, right: Tokens.page }).onClick(() => this.openInbox(item))
  }

  private todoState(todoId: string): string {
    const card = this.feed.taskCardsForConversation().find((value: Record<string, Object>) => Wire.text(value, 'todo_id') === todoId);
    return card ? Wire.text(card, 'state', 'unknown') : 'unknown';
  }

  private confirmSend(item: Record<string, Object>): void {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body'), draft = this.feed.messageDraft(item);
    const senderState = this.feed.messageSenderState(item);
    if (!this.feed.messageCanSend(item) || !senderState.canSend) return;
    const senderLine = senderState.effectiveSelected ? tr('outbound_send_as') + ': ' + senderState.effectiveSelected.label : '';
    const destination = [Wire.text(body, 'source'), Wire.text(body, 'sender'), Wire.text(body, 'chat')].filter((value: string) => !!value).join(' · ');
    const details = [destination, senderLine, Wire.text(body, 'text'), draft].filter((value: string) => !!value).join('\n\n');
    this.getUIContext().showAlertDialog({ title: tr('assistant_feed_confirm_send'), message: details,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('assistant_feed_send'), action: () => this.feed.sendMessage(id, draft) } });
  }

  private openInbox(item: Record<string, Object>): void {
    const body = Wire.object(item, 'body'), id = Wire.text(item, 'ref');
    if (!id || !this.feed.owner) return;
    const row = new ResourceRow(id, Wire.text(body, 'sender', Wire.text(body, 'chat', id)), 'inbox');
    row.manager = this.feed.owner; row.raw = JSON.stringify(body);
    this.onOpenInbox(row);
  }

  private openCardResource(address: string): void {
    if (!this.active) return;
    const row = assistantCardResource(address, this.model.profile.id, this.feed.owner, this.model.sessions.concat(this.model.conversations));
    if (!row) { this.model.error = 'assistant_view_invalid_target'; return; }
    if (!row.title) row.title = tr(row.kind === 'todo' ? 'todos' : row.kind === 'knowledge' ? 'knowledge' : row.kind === 'conversation' ? 'main_chat' : 'agents');
    this.onOpenResource(row);
  }
  private cardKey(item: Record<string, Object>): string { return Wire.text(item, 'ref', Wire.text(Wire.object(this.itemBody(item), 'view'), 'id')); }

  private openDirectStart(): void {
    if (!this.active) return;
    const destination = directStartPresentation(this.model, this.feed, this.item)?.destination;
    if (!destination) return;
    if (destination.kind === 'session') this.onOpenSession(destination);
    else this.onOpenTodo(destination);
  }

  @Builder directButton(item: Record<string, Object>, receipt: () => DirectStartPresentation | undefined) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      directStartCard(receipt, this.environment)
    }
      .width('100%').padding(0).constraintSize({ minHeight: Tokens.touch })
      .backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(Tokens.hairline), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.radiusCard })
      .enabled(this.active && !!receipt()?.destination)
      .accessibilityText(formatDirectStartA11y(receipt()?.title, receipt()?.binding, receipt()?.status, receipt()?.meta))
      .onClick((): void => this.openDirectStart()).id('assistant.dispatch.task.' + Wire.text(item, 'id'))
  }

  @Builder carryoverButton(item: Record<string, Object>, current: () => CarryoverTaskSummary,
    superseded: () => SupersededInfo | undefined, label: () => string, color: () => ResourceColor) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      taskCarryover(current, label, color, this.environment)
    }
    .width('100%')
    .padding(0)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({
      width: PhoneStyle.surfaceEdgeWidth(0.5),
      color: PhoneStyle.cardBorder(this.environment.dark),
      radius: Tokens.radiusCard
    })
    .constraintSize({ minHeight: Tokens.touch })
    .enabled(!!current().todoId || Boolean(superseded()?.todoId))
    .accessibilityText(
      (current().title || tr('carryover_handover_title')) + ' · ' + tr('carryover_handover_title')
    )
    .onClick(() => {
      const sup = superseded();
      if (sup?.todoId) {
        this.openCoveringTodoTarget(sup.todoId, sup.todoTitle || '');
        return;
      }
      const summary = current();
      if (summary.machineId && summary.sessionId) {
        const listed = this.model.sessions.find((row: ResourceRow): boolean =>
          row.machine === summary.machineId && (row.session || row.id) === summary.sessionId
        );
        if (listed) {
          this.onOpenSession(listed);
          return;
        }
      }
      if (summary.todoId) {
        const todoRow = this.feed.openTodo(summary.todoId);
        if (todoRow) this.openConversationTask(todoRow);
      }
    })
    .id('assistant.carryover.task.' + Wire.text(item, 'id'))
  }

  private transcriptSummaryView(item: Record<string, Object>): PinnedProgressView | null {
    if (this.detailOnly) return null;
    return resolveTranscriptSummaryView(item, this.feed.views, this.feed.conversationId, this.feed.viewBlocks);
  }

  @Builder renderActivity(current: () => Record<string, Object>, trayMessage: boolean) {
    AssistantActivityCards({
      model: this.model, feed: this.feed, item: current(), active: this.active, detailOnly: this.detailOnly, trayMessage: trayMessage,
      receiptButton: (item: Record<string, Object>, projection: AssistantReceiptProjection): void => this.receiptButton(item, projection),
      receiptActions: (item: Record<string, Object>, projection: AssistantReceiptProjection, id: string, todo: Record<string, Object>): void =>
        this.receiptActions(item, projection, id, todo),
      asideButton: (item: Record<string, Object>): void => this.asideButton(item),
      messageTask: (item: Record<string, Object>): void => this.messageTask(item),
      messageActions: (item: Record<string, Object>): void => this.messageActions(item),
      inboxButton: (item: Record<string, Object>): void => this.inboxButton(item),
      directButton: (item: Record<string, Object>, receipt: () => DirectStartPresentation | undefined): void => this.directButton(item, receipt),
      carryoverButton: (item: Record<string, Object>, summary: () => CarryoverTaskSummary, superseded: () => SupersededInfo | undefined,
        label: () => string, color: () => ResourceColor): void => this.carryoverButton(item, summary, superseded, label, color),
      onLink: (address: string): void => this.onLink(address),
      setWaveTrayInputFocus: (focused: boolean): void => this.setWaveTrayInputFocus(focused),
      openFeedCardDetails: (title: string, body: string, format: CardDetailsFormat, outward: boolean, raw: Object): void =>
        this.openFeedCardDetails(title, body, format, outward, raw),
      supersededInfoForTodo: (todo: Record<string, Object>, id: string): SupersededInfo | undefined => this.supersededInfoForTodo(todo, id)
    })
  }

  @Builder activity() {
    if (Wire.text(this.item!, 'kind') === 'view') {
      if (this.transcriptSummaryView(this.item!) !== null) {
        SummaryLine({
          view: this.transcriptSummaryView(this.item!)!,
          onOpenSummary: (): void => { this.feed.requestSummaryTray(this.feed.conversationId); }
        })
      } else {
        AssistantViewCard({ model: this.model, feed: this.feed, item: this.item!, cardKey: this.cardKey(this.item!), active: this.active, onLink: (address: string): void => this.onLink(address), onOpenResource: (address: string): void => this.openCardResource(address) })
      }
    }
    else if (Wire.text(this.item!, 'kind') === 'plan') {
      if (this.detailOnly) this.renderPlan((): Record<string, Object> => this.item!, false, false)
      else this.renderPlan((): Record<string, Object> => this.item!, true, false)
    }
    else if (Wire.text(this.item!,'kind')==='brief' || Wire.text(this.item!,'kind')==='today') AssistantBriefCard({model:this.model,feed:this.feed,item:this.item!,active:this.active,onOpenTriage:():void => this.onOpenTriage(),onOpen:(row:ResourceRow):void => this.onOpenResource(row),onOpenRunningTray:():void => this.openTodayRunningTray(),onPreparePrompt:(promptText:string):void => this.prepareTodayPrompt(promptText),onLink:(address:string):void => { if (address.startsWith('persona://') && assistantCardResource(address, this.model.profile.id, this.feed.owner, this.model.sessions.concat(this.model.conversations))) this.openCardResource(address); else if (this.onScopedLink) this.onScopedLink(address, this.feed.owner); else this.onLink(address); }})
    else this.renderActivity((): Record<string, Object> => this.item!, false)
  }

  private openTodayRunningTray(): void {
    if (!this.active) return;
    this.trayOwner = this.trayScope();
    if (this.dockOnly) {
      this.trayBucket = 'progress';
      this.trayOpen = true;
    } else {
      this.boardBucketFilter = 'progress';
      this.boardOpen = true;
    }
  }

  private prepareTodayPrompt(promptText: string): void {
    if (!this.active || !promptText) return;
    const existing = this.model.draft.trim();
    const nextDraft = !existing ? promptText : (existing.includes(promptText) ? this.model.draft : this.model.draft.trimEnd() + '\n\n' + promptText);
    this.model.updateDraft(nextDraft);
    toastCenter.info(tr('card_action_draft_prepared'));
  }

  @Builder startEditedPlanButton() {
    Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_start')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_start', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('assistant_feed_start')).bindTips(tr('assistant_feed_start')).id('assistant.plan.editor.start')
      .enabled(this.feed.planCanStart(this.feed.editingPlanId) && this.feed.editTasks.every((task: PlanEditTask) =>
        task.title.trim().length > 0 && task.prompt.trim().length > 0 && task.machine.trim().length > 0 && task.cwd.trim().length > 0 &&
        (task.readonly || task.permission === 'bypassPermissions')))
      .onClick(() => this.feed.startEditedPlan())
  }

  @Builder planEditor() {
    AssistantPlanEditor({
      model: this.model, feed: this.feed, active: this.active, editorReady: this.editorReady,
      startEditedPlanButton: (): void => this.startEditedPlanButton(),
      onMachineChoice: (index: number, ids: string[], choice: number) => {
        if (choice >= 0 && choice < ids.length) this.feed.updateEditTask(index, 'machine', ids[choice]);
      },
      onPermissionChoice: (index: number, modes: string[], choice: number) => {
        if (choice >= 0 && choice < modes.length) this.feed.updateEditTask(index, 'permission', modes[choice]);
      }
    })
  }

  build() {
    Column({ space: 0 }) {
      if (this.dockOnly) {
        Column() {
          this.taskDock()
          Column().width(0).height(0).bindSheet($$this.trayVerifyDrawerOpen, this.trayVerifySheetBuilder(), {
            height: SheetSize.LARGE,
            showClose: false,
            dragBar: true,
            backgroundColor: Colors.sheetBackground,
            onDisappear: () => { this.trayVerifyDrawerOpen = false; }
          })
        }.width('100%')
          .bindSheet($$this.feed.editing, this.planEditor(), {
            title: { title: tr('assistant_feed_edit_plan') }, height: SheetSize.LARGE, showClose: true,
            onAppear: () => { this.editorReady = true; }, onDisappear: () => this.editorReady = false,
            onWillDismiss: () => this.feed.cancelPlanEdit()
          })
      } else if (this.item) {
        if (this.detailOnly) {
          Column() { this.activity() }.width('100%').alignItems(HorizontalAlign.Start)
            .bindSheet($$this.feed.editing, this.planEditor(), {
              title: { title: tr('assistant_feed_edit_plan') }, height: SheetSize.LARGE, showClose: true,
              onAppear: () => { this.editorReady = true; }, onDisappear: () => this.editorReady = false,
            onWillDismiss: () => this.feed.cancelPlanEdit()
            })
        } else Column() { this.activity() }.width('100%').alignItems(HorizontalAlign.Start)
      }
      Column().width(0).height(0).bindSheet($$this.boardOpen,this.renderTaskBoard(),{height:'97.4%',preferType:SheetType.BOTTOM,
        dragBar:false,showClose:false,onDisappear:()=>this.boardClosed()})
      Column().width(0).height(0).bindSheet($$this.failureOpen,this.failureDetail(),{height:'97.4%',detents:['60%','97.4%'],detentSelection:'97.4%',
        preferType:SheetType.BOTTOM,dragBar:false,showClose:false,onDisappear:()=>this.hideFailure()})
      Column().width(0).height(0).bindSheet($$this.cardDetailsOpen, this.cardDetailsSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => { this.cardDetailsOpen = false; }
      })
      Column().width(0).height(0).bindSheet($$this.images.enlargedImageOpen, this.renderTrayImage(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.images.enlargedImageOpen = false;
          this.images.enlargedImageKey = '';
          this.images.enlargedImageUrl = '';
        }
      })
    }.width('100%')
  }
}
