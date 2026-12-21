import {
  askHasExecutionOffer,
  computePlanStartReadiness,
  ExecutionPermissionChoice,
  isOwnerConfirmablePreview,
  ownerConfirmModeForRow,
  parseExecutionPermission,
  parsePlanPermissionReview,
  permissionBlockedReasonKey,
  permissionDescriptionKey,
  permissionModeKey,
  permissionSourceKey,
  previewToOffer,
  previewToWireObject,
  resolveExecutionChoice,
  TaskPermissionPreview
} from '../core/ExecutionPermission';
import { directUserRequest, interactionIsDelegated, interactionPermissionSubject } from '../models/InteractionDecision';
import { IconActions } from '../design/IconActions';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { Symbols } from '../design/Symbols';
import { AgentDecisionQueue, AgentDecisionCard } from '../models/AgentDecisionQueue';
import { InteractionDecisionForm } from './InteractionDecisionForm';
import { OutboundSenderPicker } from './OutboundSenderPicker';
import { RuleSuggestionBar } from './RuleSuggestionBar';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import {
  decisionContentHash,
  decisionInputFromRawAsk,
  draftTasksFromRawPlanTasks,
  planContentHash,
  supportsSecondOpinion
} from '../core/CrossModelReview';
import type { SecondOpinionDraftTask } from '../core/CrossModelReview';
import { util } from '@kit.ArkTS';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { nativeSheetInset } from '../platform/NativeInsets';
import { TaskTrayStartActions } from './TaskTrayStartActions';
import { TaskStartFailureSheet } from './TaskStartFailureSheet';
import { TaskStartRecovery } from '../models/TaskStartRecovery';
import { AssistantViewCard } from './AssistantViewCard';
import { AssistantBriefCard } from './AssistantBriefCard';
import { CardDetailsFormat, CardDetailsSheet } from './CardDetailsSheet';
import { CardLinksView } from './CardLinksView';
import { parseRolePipelineStageKind } from '../models/TaskCoreWire';
import { Disclosure, DisclosureChevron } from './Disclosure';
import { VerifyDrawerSheet } from './VerifyDrawerSheet';
import {
  acceptanceRecheckDetailKey,
  acceptanceRecheckReasonKey,
  parseAcceptanceRecheck
} from '../core/AcceptVerifications';
import {
  parsePrerequisitePlanTaskRaw,
  parsePrerequisiteTodoRaw,
  resolveHandoffPrerequisites,
  type HandoffPrerequisiteCopy,
  type PrerequisitePlanTaskInput,
  type PrerequisiteTodoInput
} from '../core/HandoffPrerequisites';
import type { CardDeliverableLink } from '../core/CardLinks';
import { extractBriefRowDeliverables } from '../core/CardLinks';
import type {
  BlockedDecisionControlState,
  CardActionState,
  DecisionCardActions,
  ReplyDraftCardActions,
  WriteBackCardActions
} from '../core/CardActions';
import {
  DecisionEvidenceRetryTracker,
  changedDecisionEvidenceUrls,
  decisionEvidenceShotsKey
} from '../core/DecisionEvidenceState';
import {
  blockedDecisionChoice,
  classifyRecordedDelivery,
  foldCardText,
  outwardSafeMarkdown,
  resolveBlockedDecisionControls,
  resolveBlockedDecisionRound,
  resolveDecisionCardActions,
  resolveReplyDraftCardActions,
  resolveWriteBackCardActions
} from '../core/CardActions';
import { assistantCardResource } from '../models/AssistantCardLinks';
import { ComposeListItemV2, ContentItemV2, OperateItemV2, OperateCheckV2, LengthMetrics } from '@kit.ArkUI';
import { image } from '@kit.ImageKit';
import {
  FoldRunningTaskResult,
  PlanSettledCoveredTask,
  PlanSettledSummary,
  RowStepsChecklistItem,
  RowStepsChecklistStatus,
  RowStepsCountLabels,
  RowStepsModel,
  RowStepsSubtask,
  StartFailureLineStrings,
  SupersededCopyStrings,
  SupersededInfo,
  SupersededTarget,
  UnstartedHandoffMeta,
  VisualEvidenceScreenshot,
  buildTodoRowSteps,
  extractVisualEvidenceScreenshots,
  fileBaseName,
  findSupersededFailedStartTargets,
  foldRunningTaskIds,
  formatRowStepsLine,
  isFreshFinishedTodo,
  parseDecisionProse,
  parseTodoUrlId,
  resolvePlanUnstartedMeta,
  resolveSupersededSummary,
  shouldClampDecisionText,
  startFailureCardLine,
  startFailureRowLine,
  summarizeSettledPlan
} from '../core/AssistantCardText';
import { ClientModel } from '../models/ClientModel';
import { deviceFeatures } from '../models/DeviceFeatures';
import { AssistantFeedModel, PlanEditTask, resolveFeedPlan } from '../models/AssistantFeed';
import type { DispatchLink } from '../core/AssistantDispatch';
import { decodeDirectStartReceipt, decodePlanDispatchBinding, dispatchBindingLabel, receiptDispatchLink } from '../core/AssistantDispatch';
import { NavigationContext } from '../models/NavigationContext';
import { DecisionPager, orderedDecisions } from '../models/DecisionPager';
import { Decision, ResourceRow, Wire } from '../models/Wire';
import { MarkdownText } from './MarkdownText';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import {
  generateClientUuidV4,
  PinnedProgressView,
  projectCarryoverTask,
  resolveTranscriptSummaryView,
  selectPinnedTopView,
  shouldSendSummaryOpened,
  SUMMARY_BORDER_MEDIUM,
  summaryEntryCount,
  summaryEnvelopeItem,
  summaryTrayHeaderText,
  summaryTrayTitle
} from '../core/PinnedProgressModel';
import type { ProgressCardActionSpec } from '../core/PinnedProgressModel';
import { PinnedProgressActionStrip, SummaryLine } from './PinnedProgressCard';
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
import { projectAssistantReceipt, AssistantReceiptProjection, AssistantReceiptCriterion } from '../models/AssistantReceipt';
import { fastTextHash } from '../core/StreamMarkdown';
import {
  NeedsYouTimePart,
  NeedsYouTimeStrings,
  NeedsYouTimeTone,
  formatNeedsYouTimeLine,
  interactionNeedsYouTime,
  sessionNeedsYouTime,
  todoAskNeedsYouTime
} from '../core/NeedsYouTime';

// The Hub accepts bypassPermissions for writable task plans; read-only tasks
// are locked to plan mode and cannot be upgraded from this editor.
const PLAN_PERMISSIONS: string[] = ['bypassPermissions'];

class TaskQuestionRow {
  readonly todoId:string;
  readonly title:string;
  readonly agent:ResourceRow;
  readonly card:AgentDecisionCard;
  readonly at:number;
  constructor(todoId:string,title:string,agent:ResourceRow,card:AgentDecisionCard,at:number) {
    this.todoId=todoId; this.title=title; this.agent=agent; this.card=card; this.at=at;
  }
}

interface DirectStartPresentation {
  readonly title: string;
  readonly binding: string;
  readonly state: string;
  readonly status: string;
  readonly destination?: ResourceRow;
}

@ComponentV2
struct DispatchBindingLine {
  @Require @Param binding: string;
  @Param compact: boolean = false;

  build() {
    Text(this.binding)
      .fontSize(Tokens.typeSize('secondary', this.compact))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary).width('100%')
  }
}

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
  @Local private measuredDockHeight: number = 0;
  @Local private pagerHeight: number = 28;
  @Local private dragHeight: number = -1;
  private dragStart: number = 0;
  @Local private dragCard: string = '';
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
  @Local editorInset: number = 0;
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
  @Local private decisionImagePixels: Record<string, image.PixelMap> = {};
  @Local private decisionImageFailed: Record<string, boolean> = {};
  @Local private decisionImageAttempt: Record<string, number> = {};
  @Local private enlargedImageOpen: boolean = false;
  @Local private enlargedImageTitle: string = '';
  @Local private enlargedImageCaption: string = '';
  @Local private enlargedImageUrl: string = '';
  @Local private enlargedImageKey: string = '';
  private decisionImageOrder: string[] = [];
  private decisionImagesUnmounted: boolean = false;
  private decisionImagesGeneration: number = 0;
  private loadingDecisionImageKeys: Set<string> = new Set<string>();
  private loadingDecisionImageTokens: Map<string, number> = new Map<string, number>();
  private decisionEvidenceTracker: DecisionEvidenceRetryTracker = new DecisionEvidenceRetryTracker();
  private decisionShotsKeys: Map<string, string> = new Map<string, string>();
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
    const questions:TaskQuestionRow[]=[];
    if (!this.dockOnly || !this.active || !this.feed.todosReady || this.feed.owner!==this.model.profile.manager) return questions;
    const tasks=this.feed.todos.filter((todo:Record<string,Object>) =>
      Wire.text(todo,'origin')===this.feed.conversationId && Wire.text(todo,'manager',this.feed.owner)===this.feed.owner);
    tasks.sort((a:Record<string,Object>,b:Record<string,Object>) =>
      (Date.parse(Wire.text(b,'created_at')) || 0) - (Date.parse(Wire.text(a,'created_at')) || 0));
    for (const todo of tasks) {
      const todoId=Wire.text(todo,'id');
      if (!todoId) continue;
      // Each supervising task gets its own turn in the queue. Repeated links inside one task do not.
      const seen=new Set<string>();
      for (const agent of Wire.rows(todo,'agents')) {
        if (Wire.text(agent,'released_at') || Wire.text(agent,'dismissed_at')) continue;
        const machine=Wire.text(agent,'machine_id'), session=Wire.text(agent,'session_id');
        const row=this.model.sessions.find((candidate:ResourceRow) => candidate.manager===this.feed.owner &&
          (!candidate.group || candidate.group===this.model.profile.id) && candidate.machine===machine && (candidate.session || candidate.id)===session);
        if (!row) continue;
        for (const card of this.requests.forSession(this.model,row)) {
          if (seen.has(card.key) || card.owner!==this.model) continue;
          seen.add(card.key);
          questions.push(new TaskQuestionRow(todoId,Wire.text(todo,'title'),row,card,card.since));
        }
      }
    }
    return questions.sort((a:TaskQuestionRow,b:TaskQuestionRow) => a.at-b.at);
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
  private supervised(request: Decision): TaskQuestionRow | undefined {
    // A conversation's own request uses the conversation's admission and answer path.
    if (this.model.pendingDecisions.some((own:Decision) => own.id === request.id) || this.model.decision?.id === request.id) return undefined;
    return this.taskQuestions.find((row:TaskQuestionRow) => row.card.request.id === request.id && row.card.request.raw === request.raw);
  }
  private decisionVisible(request: Decision, scope: string): boolean {
    return this.active && this.model.connected && this.subscribedOwner === scope && this.trayScope() === scope &&
      this.shownDecisions.some((shown:Decision) => shown.id === request.id && shown.raw === request.raw && shown.machine === request.machine && shown.session === request.session);
  }
  private decisionAdmission(request: Decision): () => boolean {
    const scope = this.trayScope();
    return ():boolean => this.decisionVisible(request, scope);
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
      this.enlargedImageOpen = false;
      this.releaseDecisionImages();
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
    if (row.kind==='session') this.onOpenSession(row); else this.onOpenTodo(row);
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
  private boardSectionTitle(bucket: string): string {
    return tr(bucket==='needs' ? 'needs_you' : bucket==='working' ? 'working' : bucket==='failed' ? 'tray_did_not_start' :
      bucket==='done' ? 'done' : bucket==='unread' ? 'agent_task_state_unread' : 'todo_state_followup');
  }
  private needsYouTimeStrings(): NeedsYouTimeStrings {
    return {
      justNow: tr('agent_time_just_now'),
      minutesAgo: tr('needs_time_minutes_ago'),
      hoursAgo: tr('needs_time_hours_ago'),
      askedPrefix: tr('needs_time_asked'),
      dueAt: tr('needs_time_due'),
      leftUnderMin: tr('needs_time_left_under_min'),
      leftSpan: tr('needs_time_left_span'),
      justOverdue: tr('needs_time_just_overdue'),
      overdueSpan: tr('needs_time_overdue_span'),
      stillWaiting: tr('needs_time_still_waiting'),
      unitMinutes: tr('needs_time_unit_minutes'),
      unitHours: tr('needs_time_unit_hours'),
      unitDays: tr('needs_time_unit_days')
    };
  }
  private needsTimeInfo(entry: TaskTrayRow): NeedsYouTimePart {
    if (entry.bucket !== 'needs' && entry.status !== 'needs_you') {
      const empty: NeedsYouTimePart = { text: '', tone: 'normal' };
      return empty;
    }
    let model = entry.kind === 'todo' ? todoAskNeedsYouTime(entry.data) : undefined;
    if (model && entry.kind === 'todo' && this.blockedChoiceFor(entry.data)) {
      model = { since: model.since, asked: model.asked, deadline: undefined, holds: true };
    }
    if (!model && entry.kind === 'question') {
      const card = this.requests.cards.find((c: AgentDecisionCard) => c.request.id === entry.id);
      if (card) model = interactionNeedsYouTime(Wire.parse(card.request.raw));
    }
    if (!model && entry.kind === 'agent') model = sessionNeedsYouTime(entry.data);
    if (!model && entry.kind === 'plan') {
      const created = Wire.text(entry.data, 'created_at');
      if (created) model = { since: created, asked: false, holds: false };
    }
    if (!model && entry.kind === 'message') {
      const at = Wire.text(entry.data, 'at');
      if (at) model = { since: at, asked: false, holds: false };
    }
    return formatNeedsYouTimeLine(model, this.needsTimeNow, this.needsYouTimeStrings());
  }
  private needsTimeTint(tone: NeedsYouTimeTone): ResourceColor {
    if (tone === 'overdue') return Colors.danger;
    if (tone === 'soon') return Colors.working;
    return Colors.secondary;
  }
  private todoIsHeldDelivery(todo: Record<string, Object>): boolean {
    const delivery = Wire.object(todo, 'delivery');
    const done = !!Wire.text(todo, 'done_at') || Wire.bool(todo, 'done');
    return !done && Wire.text(delivery, 'unblock') === 'user' && ['pr', 'merged', 'off'].includes(Wire.text(delivery, 'state'));
  }

  private startFailureStrings(): StartFailureLineStrings {
    return {
      connectionLost: tr('w42b2_fail_cause_connection_lost'),
      offline: tr('w42b2_fail_cause_offline'),
      timedOut: tr('w42b2_fail_cause_timed_out'),
      notAllowed: tr('w42b2_fail_cause_not_allowed'),
      needsUpdate: tr('w42b2_fail_cause_needs_update'),
      didnTStart: tr('w42b2_plan_unstarted_failed'),
      didnTStartReason: tr('w42b2_plan_failed_reason'),
      didnTStartDetails: tr('w42b2_plan_failed_details')
    };
  }

  private supersededCopyStrings(): SupersededCopyStrings {
    return {
      coveredByTitle: tr('w42b2_covered_by_title'),
      coveredByOther: tr('w42b2_covered_by_other')
    };
  }

  private rowStepsCountLabels(): RowStepsCountLabels {
    return {
      stepFormat: tr('w42b2_row_step_count'),
      subtasksFormat: tr('w42b2_row_subtask_count')
    };
  }

  private allFeedTodos(): Record<string, Object>[] {
    return this.feed.directoryTodos.length > 0 ? this.feed.directoryTodos : this.feed.todos;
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

  private decisionReceipt(todo: Record<string, Object>): string {
    if (this.blockedChoiceFor(todo)) return '';
    const key = this.feed.decisionRoundKey(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
    const outcome = this.feed.decisionOutcome(key);
    const reply = this.feed.decisionReplyState(key);
    if (outcome === 'pending' || reply === 'pending') return 'pending';
    if (outcome === 'recorded' || reply === 'recorded') return 'recorded';
    if (['accepted', 'handled', 'already_handled', 'dismissed'].includes(outcome) || reply === 'done') return 'done';
    return '';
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
    const allTodos = this.allFeedTodos();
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

  private rowStepsStatusOf(todoObj: Object): string {
    const td = todoObj as Record<string, Object>;
    if (Wire.text(td, 'start_error')) return 'failed';
    if (Wire.text(td, 'done_at') || Wire.bool(td, 'done')) return 'done';
    const agents = Wire.rows(td, 'agents').filter((a: Record<string, Object>) =>
      !Wire.text(a, 'released_at') && !Wire.text(a, 'dismissed_at')
    );
    for (let i = 0; i < agents.length; i++) {
      const a = agents[i];
      const m = Wire.text(a, 'machine_id');
      const sid = Wire.text(a, 'session_id');
      const sess = this.model.sessions.find((s: ResourceRow) =>
        s.manager === this.feed.owner &&
        (!s.group || s.group === this.model.profile.id) &&
        s.machine === m && (s.session || s.id) === sid
      );
      if (!sess || Wire.text(a, 'start_error')) continue;
      if (sess.state === 'needs_you') return 'needs_you';
      if (sess.state === 'working') return 'working';
      if (sess.state === 'waiting') return 'waiting';
      if (sess.state === 'unread') return 'unread';
    }
    return 'not_started';
  }

  private leadSessionDataForTodo(todo: Record<string, Object>): Record<string, Object> | undefined {
    const agents = Wire.rows(todo, 'agents').filter((a: Record<string, Object>) =>
      !Wire.text(a, 'released_at') && !Wire.text(a, 'dismissed_at')
    );
    for (let i = 0; i < agents.length; i++) {
      const a = agents[i];
      const m = Wire.text(a, 'machine_id');
      const sid = Wire.text(a, 'session_id');
      const sess = this.model.sessions.find((s: ResourceRow) =>
        s.manager === this.feed.owner &&
        (!s.group || s.group === this.model.profile.id) &&
        s.machine === m && (s.session || s.id) === sid
      );
      if (sess) return sess.data();
    }
    return undefined;
  }

  private rowStepsFor(entry: TaskTrayRow): RowStepsModel | undefined {
    if (entry.kind !== 'todo' || entry.bucket !== 'progress') return undefined;
    return buildTodoRowSteps({
      todo: entry.data,
      todos: this.allFeedTodos(),
      leadSession: this.leadSessionDataForTodo(entry.data),
      statusOf: (td: Object): string => this.rowStepsStatusOf(td),
      usageLimit: entry.status === 'usage_limit',
      labels: this.rowStepsCountLabels()
    });
  }

  private checklistStatusWord(status: RowStepsChecklistStatus): string {
    switch (status) {
      case 'done': return tr('w42b2_step_done');
      case 'in_progress': return tr('w42b2_step_in_progress');
      case 'skipped': return tr('w42b2_step_skipped');
      case 'failed': return tr('w42b2_step_failed');
      default: return tr('w42b2_step_pending');
    }
  }

  private subtaskStateLabel(state: string): string {
    if (state === 'needs_you') return tr('needs_you');
    if (state === 'failed') return tr('failed');
    if (state === 'done') return tr('done');
    if (state === 'interrupted' || state === 'usage_limit') return this.stateLabel(state);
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
      this.onOpenTodo(row);
    }
  }

  private supersededTargetsMap(): Map<string, SupersededTarget> {
    const todos = this.allFeedTodos();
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
    const allTodos = this.allFeedTodos();
    return resolveSupersededSummary({
      view: view || null,
      superseded: Boolean(target),
      target,
      titleOf: (id: string): string | undefined => {
        const hit = allTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === id);
        return hit ? Wire.text(hit, 'title') : undefined;
      },
      copy: this.supersededCopyStrings()
    });
  }

  private settledPlanSummary(item: Record<string, Object>): PlanSettledSummary {
    const planObj = this.plan(item);
    const taskCount = this.planTasks(item).length;
    const startedFormat = taskCount === 1 ? tr('assistant_feed_plan_started') + ' · 1' : tr('assistant_feed_plan_started') + ' · {count}';
    return summarizeSettledPlan({
      plan: planObj,
      todos: this.allFeedTodos(),
      views: this.feed.views,
      copy: {
        startedTasksFormat: startedFormat,
        coveredCountFormat: tr('w42b2_plan_covered_count'),
        coveredByTitle: tr('w42b2_covered_by_title'),
        coveredByOther: tr('w42b2_covered_by_other'),
        skippedText: tr('w42b2_plan_skipped')
      }
    });
  }

  private openCoveringTodoTarget(todoId: string = '', todoTitle: string = '', todoUrl: string = ''): void {
    const cleanId = (todoId || parseTodoUrlId(todoUrl)).trim();
    if (cleanId) {
      const row = this.feed.openCoveringTodo(cleanId, todoTitle);
      if (row) {
        this.trayOpen = false;
        this.boardOpen = false;
        this.onOpenTodo(row);
        return;
      }
    }
    if (todoUrl) {
      this.onLink(todoUrl);
    }
  }

  private decisionMachineId(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const from = Wire.object(ask, 'from');
    const fromMid = Wire.text(from, 'machine_id') || Wire.text(from, 'machine');
    if (fromMid) return fromMid;
    const agents = Wire.rows(todo, 'agents');
    for (let i = 0; i < agents.length; i++) {
      const m = Wire.text(agents[i], 'machine_id');
      if (m) return m;
    }
    return this.model.selected.machine || '';
  }

  private releaseDecisionImages(): void {
    const entries = Object.values(this.decisionImagePixels);
    for (let i = 0; i < entries.length; i++) {
      try { entries[i].release(); } catch (_) {}
    }
    this.decisionImagePixels = {};
    this.decisionImageOrder = [];
    this.decisionImageFailed = {};
    this.decisionImageAttempt = {};
    this.decisionImagesGeneration++;
    this.loadingDecisionImageKeys.clear();
    this.loadingDecisionImageTokens.clear();
    this.decisionEvidenceTracker.clearScope();
    this.decisionShotsKeys.clear();
    this.enlargedImageKey = '';
    this.enlargedImageUrl = '';
    this.enlargedImageOpen = false;
  }

  private markDecisionImageFailed(cacheKey: string, scope: string): void {
    if (this.decisionImagesUnmounted || !this.active || this.trayScope() !== scope) return;
    const failNext: Record<string, boolean> = {};
    Object.keys(this.decisionImageFailed).forEach((k: string) => { failNext[k] = this.decisionImageFailed[k]; });
    failNext[cacheKey] = true;
    this.decisionImageFailed = failNext;
  }

  private isDecisionImageRequestCurrent(cacheKey: string, scope: string, loadGen: number, reqToken: number): boolean {
    return !this.decisionImagesUnmounted &&
      this.active &&
      this.trayScope() === scope &&
      this.decisionImagesGeneration === loadGen &&
      this.loadingDecisionImageTokens.get(cacheKey) === reqToken;
  }

  private retireDecisionImageBaseKey(scope: string, baseKey: string): void {
    this.decisionEvidenceTracker.resetForManualRetry(scope, baseKey);
    const keyPrefix = baseKey + '#';
    const dropLoading: string[] = [];
    this.loadingDecisionImageKeys.forEach((k: string) => {
      if (k.startsWith(keyPrefix)) dropLoading.push(k);
    });
    for (let i = 0; i < dropLoading.length; i++) {
      this.loadingDecisionImageKeys.delete(dropLoading[i]);
      this.loadingDecisionImageTokens.delete(dropLoading[i]);
    }
    const dropPixels: image.PixelMap[] = [];
    const nextPixels: Record<string, image.PixelMap> = {};
    let droppedPixel = false;
    Object.keys(this.decisionImagePixels).forEach((k: string) => {
      if (k.startsWith(keyPrefix)) {
        dropPixels.push(this.decisionImagePixels[k]);
        droppedPixel = true;
      } else {
        nextPixels[k] = this.decisionImagePixels[k];
      }
    });
    if (droppedPixel) {
      this.decisionImagePixels = nextPixels;
      this.decisionImageOrder = this.decisionImageOrder.filter((k: string) => !k.startsWith(keyPrefix));
      if (this.enlargedImageKey.startsWith(keyPrefix)) this.enlargedImageKey = '';
      for (let i = 0; i < dropPixels.length; i++) {
        try { dropPixels[i].release(); } catch (_) {}
      }
    }
    const nextFail: Record<string, boolean> = {};
    let droppedFail = false;
    Object.keys(this.decisionImageFailed).forEach((k: string) => {
      if (k.startsWith(keyPrefix)) {
        droppedFail = true;
      } else {
        nextFail[k] = this.decisionImageFailed[k];
      }
    });
    if (droppedFail) this.decisionImageFailed = nextFail;
    if (this.decisionImageAttempt[baseKey] !== undefined) {
      const nextAttempt: Record<string, number> = {};
      Object.keys(this.decisionImageAttempt).forEach((k: string) => {
        if (k !== baseKey) nextAttempt[k] = this.decisionImageAttempt[k];
      });
      this.decisionImageAttempt = nextAttempt;
    }
  }

  private async decodeDecisionImageBytes(
    cacheKey: string,
    bytes: ArrayBuffer,
    scope: string,
    loadGen: number,
    reqToken: number
  ): Promise<void> {
    if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) return;
    if (!bytes || bytes.byteLength === 0) {
      this.markDecisionImageFailed(cacheKey, scope);
      return;
    }
    const source = image.createImageSource(bytes);
    let pixels: image.PixelMap | undefined = undefined;
    try {
      const info = await source.getImageInfo();
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) return;
      const w = info.size.width;
      const h = info.size.height;
      if (!(w > 0 && h > 0) || w * h > 40000000) throw new Error('preview_unavailable');
      const factor = Math.min(1, 2048 / Math.max(w, h));
      pixels = await source.createPixelMap({
        desiredSize: { width: Math.max(1, Math.round(w * factor)), height: Math.max(1, Math.round(h * factor)) }
      });
      if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
        try { pixels.release(); } catch (_) {}
        pixels = undefined;
        return;
      }
      const nextOrder = this.decisionImageOrder.filter((k: string) => k !== cacheKey);
      nextOrder.push(cacheKey);
      const evictedKeys = new Set<string>();
      while (nextOrder.length > 24) {
        const evictIdx = nextOrder.findIndex((k: string) => k !== cacheKey && k !== this.enlargedImageKey);
        if (evictIdx < 0) break;
        evictedKeys.add(nextOrder.splice(evictIdx, 1)[0]);
      }
      const next: Record<string, image.PixelMap> = {};
      const evicted: image.PixelMap[] = [];
      const prev = this.decisionImagePixels[cacheKey];
      Object.keys(this.decisionImagePixels).forEach((k: string) => {
        if (k === cacheKey) return;
        if (evictedKeys.has(k)) {
          evicted.push(this.decisionImagePixels[k]);
        } else {
          next[k] = this.decisionImagePixels[k];
        }
      });
      next[cacheKey] = pixels;
      pixels = undefined;
      this.decisionImageOrder = nextOrder;
      this.decisionImagePixels = next;
      if (prev) {
        try { prev.release(); } catch (_) {}
      }
      for (let i = 0; i < evicted.length; i++) {
        try { evicted[i].release(); } catch (_) {}
      }
      if (this.decisionImageFailed[cacheKey]) {
        const cleanFail: Record<string, boolean> = {};
        Object.keys(this.decisionImageFailed).forEach((k: string) => {
          if (k !== cacheKey) cleanFail[k] = this.decisionImageFailed[k];
        });
        this.decisionImageFailed = cleanFail;
      }
    } catch (_) {
      if (pixels) {
        try { pixels.release(); } catch (_) {}
        pixels = undefined;
      }
      this.markDecisionImageFailed(cacheKey, scope);
    } finally {
      try { await source.release(); } catch (_) {}
    }
  }

  private ensureVisualShotLoaded(todoId: string, shot: VisualEvidenceScreenshot): void {
    if (!shot.imageUrl || this.decisionImagesUnmounted) return;
    const baseKey = 'vs:' + todoId + ':' + shot.imageUrl;
    const scope = this.trayScope();
    const attempt = this.decisionImageAttempt[baseKey] || 0;
    const cacheKey = baseKey + '#' + String(attempt);
    if (this.decisionImagePixels[cacheKey] || this.loadingDecisionImageKeys.has(cacheKey)) return;
    if (!this.decisionEvidenceTracker.shouldFetch(scope, baseKey)) return;
    if (this.decisionImageFailed[cacheKey]) {
      const cleanFail: Record<string, boolean> = {};
      Object.keys(this.decisionImageFailed).forEach((k: string) => {
        if (k !== cacheKey) cleanFail[k] = this.decisionImageFailed[k];
      });
      this.decisionImageFailed = cleanFail;
    }
    const loadGen = this.decisionImagesGeneration;
    const reqToken = this.decisionEvidenceTracker.markLoading(scope, baseKey);
    this.loadingDecisionImageKeys.add(cacheKey);
    this.loadingDecisionImageTokens.set(cacheKey, reqToken);
    void this.feed.fetchDecisionVisualImageResult(todoId, shot.imageUrl).then(async (res) => {
      if (this.decisionImagesUnmounted || !this.active || this.trayScope() !== scope || this.decisionImagesGeneration !== loadGen) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (res.bytes) {
        await this.decodeDecisionImageBytes(cacheKey, res.bytes, scope, loadGen, reqToken);
        if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
          this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
          return;
        }
        if (this.decisionImagePixels[cacheKey]) {
          this.decisionEvidenceTracker.markLoaded(scope, baseKey, reqToken);
        } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, true, Date.now(), reqToken)) {
          this.markDecisionImageFailed(cacheKey, scope);
        }
      } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, res.status, res.permanent, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope);
      }
    }).catch(() => {
      if (this.decisionImagesUnmounted || !this.active || this.trayScope() !== scope || this.decisionImagesGeneration !== loadGen) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, false, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope);
      }
    }).finally(() => {
      if (this.loadingDecisionImageTokens.get(cacheKey) === reqToken) {
        this.loadingDecisionImageTokens.delete(cacheKey);
        this.loadingDecisionImageKeys.delete(cacheKey);
      }
    });
  }

  private ensureInlineImageLoaded(todoId: string, machineId: string, filePath: string): void {
    if (!machineId || !filePath || this.decisionImagesUnmounted) return;
    const baseKey = 'in:' + todoId + ':' + machineId + ':' + filePath;
    const scope = this.trayScope();
    const attempt = this.decisionImageAttempt[baseKey] || 0;
    const cacheKey = baseKey + '#' + String(attempt);
    if (this.decisionImagePixels[cacheKey] || this.loadingDecisionImageKeys.has(cacheKey)) return;
    if (!this.decisionEvidenceTracker.shouldFetch(scope, baseKey)) return;
    if (this.decisionImageFailed[cacheKey]) {
      const cleanFail: Record<string, boolean> = {};
      Object.keys(this.decisionImageFailed).forEach((k: string) => {
        if (k !== cacheKey) cleanFail[k] = this.decisionImageFailed[k];
      });
      this.decisionImageFailed = cleanFail;
    }
    const loadGen = this.decisionImagesGeneration;
    const reqToken = this.decisionEvidenceTracker.markLoading(scope, baseKey);
    this.loadingDecisionImageKeys.add(cacheKey);
    this.loadingDecisionImageTokens.set(cacheKey, reqToken);
    void this.feed.fetchDecisionMachineImageResult(machineId, filePath).then(async (res) => {
      if (this.decisionImagesUnmounted || !this.active || this.trayScope() !== scope || this.decisionImagesGeneration !== loadGen) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (res.bytes) {
        await this.decodeDecisionImageBytes(cacheKey, res.bytes, scope, loadGen, reqToken);
        if (!this.isDecisionImageRequestCurrent(cacheKey, scope, loadGen, reqToken)) {
          this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
          return;
        }
        if (this.decisionImagePixels[cacheKey]) {
          this.decisionEvidenceTracker.markLoaded(scope, baseKey, reqToken);
        } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, true, Date.now(), reqToken)) {
          this.markDecisionImageFailed(cacheKey, scope);
        }
      } else if (this.decisionEvidenceTracker.markFailed(scope, baseKey, res.status, res.permanent, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope);
      }
    }).catch(() => {
      if (this.decisionImagesUnmounted || !this.active || this.trayScope() !== scope || this.decisionImagesGeneration !== loadGen) {
        this.decisionEvidenceTracker.cancelLoading(scope, baseKey, reqToken);
        return;
      }
      if (this.decisionEvidenceTracker.markFailed(scope, baseKey, 0, false, Date.now(), reqToken)) {
        this.markDecisionImageFailed(cacheKey, scope);
      }
    }).finally(() => {
      if (this.loadingDecisionImageTokens.get(cacheKey) === reqToken) {
        this.loadingDecisionImageTokens.delete(cacheKey);
        this.loadingDecisionImageKeys.delete(cacheKey);
      }
    });
  }

  private prefetchDecisionImages(todo: Record<string, Object>): void {
    const todoId = Wire.text(todo, 'id');
    if (!todoId || !this.active || this.decisionImagesUnmounted) return;
    const shots = this.visualScreenshotsFor(todoId, todo);
    const scope = this.trayScope();
    const scopeKey = scope + ':' + todoId;
    const nextShotsKey = decisionEvidenceShotsKey(shots);
    const prevShotsKey = this.decisionShotsKeys.get(scopeKey);
    if (prevShotsKey !== nextShotsKey) {
      if (prevShotsKey !== undefined) {
        const changedUrls = changedDecisionEvidenceUrls(prevShotsKey, nextShotsKey);
        for (let i = 0; i < changedUrls.length; i++) {
          this.retireDecisionImageBaseKey(scope, 'vs:' + todoId + ':' + changedUrls[i]);
        }
      }
      this.decisionShotsKeys.delete(scopeKey);
      this.decisionShotsKeys.set(scopeKey, nextShotsKey);
      while (this.decisionShotsKeys.size > 128) {
        const dropKeys: string[] = [];
        this.decisionShotsKeys.forEach((_val: string, k: string) => {
          if (dropKeys.length === 0) dropKeys.push(k);
        });
        if (dropKeys.length === 0) break;
        this.decisionShotsKeys.delete(dropKeys[0]);
      }
    }
    for (let i = 0; i < shots.length; i++) {
      if (shots[i].hasFetchableImage && shots[i].imageUrl) {
        this.ensureVisualShotLoaded(todoId, shots[i]);
      }
    }
    const mid = this.decisionMachineId(todo);
    if (mid) {
      const paths = this.decisionInlineImagePaths(todo);
      for (let i = 0; i < paths.length; i++) {
        this.ensureInlineImageLoaded(todoId, mid, paths[i]);
      }
    }
  }

  @Monitor('trayOpen', 'expandedEntry', 'feed.todos', 'feed.directoryTodos', 'active')
  syncExpandedTodoImages(): void {
    if (!this.active || !this.trayOpen || !this.expandedEntry.startsWith('todo:') || this.decisionImagesUnmounted) return;
    const row = this.trayRows.find((r: TaskTrayRow) => r.key() === this.expandedEntry && r.kind === 'todo');
    if (row) {
      this.prefetchDecisionImages(row.data);
    }
  }

  private retryDecisionImage(baseKey: string): void {
    const prevAttempt = this.decisionImageAttempt[baseKey] || 0;
    const prevCacheKey = baseKey + '#' + String(prevAttempt);
    this.loadingDecisionImageKeys.delete(prevCacheKey);
    this.loadingDecisionImageTokens.delete(prevCacheKey);
    this.decisionEvidenceTracker.resetForManualRetry(this.trayScope(), baseKey);
    const prevPixel = this.decisionImagePixels[prevCacheKey];
    if (prevPixel) {
      const nextPixels: Record<string, image.PixelMap> = {};
      Object.keys(this.decisionImagePixels).forEach((k: string) => {
        if (k !== prevCacheKey) nextPixels[k] = this.decisionImagePixels[k];
      });
      this.decisionImagePixels = nextPixels;
      this.decisionImageOrder = this.decisionImageOrder.filter((k: string) => k !== prevCacheKey);
      if (this.enlargedImageKey === prevCacheKey) this.enlargedImageKey = '';
      try { prevPixel.release(); } catch (_) {}
    }
    if (this.decisionImageFailed[prevCacheKey]) {
      const cleanFail: Record<string, boolean> = {};
      Object.keys(this.decisionImageFailed).forEach((k: string) => {
        if (k !== prevCacheKey) cleanFail[k] = this.decisionImageFailed[k];
      });
      this.decisionImageFailed = cleanFail;
    }
    const next: Record<string, number> = {};
    Object.keys(this.decisionImageAttempt).forEach((k: string) => { next[k] = this.decisionImageAttempt[k]; });
    next[baseKey] = prevAttempt + 1;
    this.decisionImageAttempt = next;
  }

  private openEnlargedDecisionImage(title: string, caption: string, cacheKey: string, url: string = ''): void {
    const hasPixel = Boolean(cacheKey && this.decisionImagePixels[cacheKey]);
    if (!hasPixel && !url) return;
    Haptics.selection();
    this.enlargedImageTitle = title;
    this.enlargedImageCaption = caption;
    this.enlargedImageKey = hasPixel ? cacheKey : '';
    this.enlargedImageUrl = url;
    this.enlargedImageOpen = true;
  }

  private todoDecisionHeadline(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const kept = this.blockedChoiceFor(todo);
    if (kept) {
      return tr('w42b2_ask_blocked_kept').replace('{option}', kept);
    }
    const key = this.feed.decisionRoundKey(Wire.text(todo, 'id'), Wire.text(ask, 'asked_at'));
    if (this.feed.decisionBlocker(key)?.recorded) {
      return tr('w42b2_recorded_refused_short');
    }
    return Wire.text(ask, 'headline') || Wire.text(ask, 'verdict') || Wire.text(ask, 'question');
  }

  private todoIsUserCheck(todo: Record<string, Object>): boolean {
    const sup = Wire.object(todo, 'supervision');
    const ask = Wire.object(todo, 'ask');
    const outcome = Wire.text(ask, 'outcome');
    const opts = Wire.rows(ask, 'options');
    return Wire.text(sup, 'state') === 'user_check' && !Wire.text(ask, 'question') && opts.length === 0 && (!outcome || outcome !== 'decide');
  }

  private todoDecisionOptions(todo: Record<string, Object>): Record<string, Object>[] {
    const ask = Wire.object(todo, 'ask');
    return Wire.rows(ask, 'options').filter((opt: Record<string, Object>) => !!Wire.text(opt, 'label').trim());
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

  private fixedResponseDetail(code: string): string {
    if (code === 'decide_yourself') return tr('card_action_fixed_decide_yourself_detail');
    if (code === 'not_what_i_asked') return tr('card_action_fixed_not_asked_detail');
    if (code === 'explain_first') return tr('card_action_fixed_explain_first_detail');
    return '';
  }

  private decisionActionsFor(todo: Record<string, Object>, inTray: boolean): DecisionCardActions {
    const ask = Wire.object(todo, 'ask');
    const review = Wire.object(todo, 'decision_review');
    const opts = this.todoDecisionOptions(todo);
    const askedAt = Wire.text(ask, 'asked_at');
    const reviewAt = Wire.text(review, 'review_at');
    const dismissalId = Wire.text(review, 'dismissal_id');
    const sameRoundDismissed = !!dismissalId && (!askedAt || reviewAt === askedAt);
    const isVerify = this.todoIsUserCheck(todo);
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

  private todoVerifyRow(todo: Record<string, Object>): Record<string, Object> {
    const ask = Wire.object(todo, 'ask');
    const sup = Wire.object(todo, 'supervision');
    const latest = Wire.object(sup, 'latest_review');
    const artifacts = Wire.rows(todo, 'artifacts');
    return Wire.payload(
      ['id', 'title', 'verdict', 'detail', 'asked_at', 'recommend', 'outcome', 'artifacts'],
      [
        Wire.text(todo, 'id'),
        Wire.text(todo, 'title'),
        Wire.text(ask, 'summary') || Wire.text(latest, 'summary') || Wire.text(ask, 'verdict'),
        Wire.text(ask, 'detail') || Wire.text(latest, 'note'),
        Wire.text(ask, 'asked_at'),
        Wire.text(ask, 'recommend'),
        Wire.text(ask, 'outcome'),
        artifacts
      ]
    );
  }

  private todoReturnCriteria(todo: Record<string, Object>): Record<string, string>[] {
    const sup = Wire.object(todo, 'supervision');
    const criteria = Wire.rows(sup, 'criteria');
    const out: Record<string, string>[] = [];
    for (let i = 0; i < criteria.length; i++) {
      const c = Wire.text(criteria[i], 'criterion').trim();
      const rev = Wire.text(criteria[i], 'revision').trim();
      if (c && rev) {
        const rec: Record<string, string> = {};
        rec['criterion'] = c;
        rec['revision'] = rev;
        out.push(rec);
      }
    }
    return out;
  }

  private isTrayRowExpandableInPlace(entry: TaskTrayRow): boolean {
    return ((entry.bucket === 'needs' || entry.bucket === 'verify') && entry.kind === 'todo' && entry.status !== 'failed') ||
      (entry.bucket === 'progress' && entry.kind === 'todo' && Boolean(this.rowStepsFor(entry)?.opens)) ||
      entry.kind === 'message' ||
      entry.kind === 'plan';
  }

  private todoIsDecisionInteractive(todo: Record<string, Object>): boolean {
    if (this.todoIsUserCheck(todo)) return false;
    const ask = Wire.object(todo, 'ask');
    const opts = this.todoDecisionOptions(todo);
    const fixed = this.todoFixedResponses(todo);
    const blocked = resolveBlockedDecisionRound(Wire.text(ask, 'delivery'), Wire.text(ask, 'chosen')).blocked || Boolean(this.blockedChoiceFor(todo));
    return opts.length > 0 ||
      Wire.text(ask, 'outcome') === 'decide' ||
      fixed.length > 0 ||
      blocked ||
      (!!Wire.text(ask, 'asked_at') && !!this.decisionActionsFor(todo, true).writeOther);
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
    this.trayVerifyDrawerRow = matchedRow || this.todoVerifyRow(todo);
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

  private rowNote(entry: TaskTrayRow): string {
    if (entry.kind === 'todo') {
      const superseded = this.supersededInfoForTodo(entry.data, entry.id);
      if (superseded) return superseded.text;
      if (entry.status === 'failed') {
        const rawErr = Wire.text(entry.data, 'start_error') || entry.note;
        return startFailureRowLine(rawErr, this.startFailureStrings());
      }
      if (this.todoIsHeldDelivery(entry.data) && entry.note) {
        return entry.note;
      }
      const headline = this.todoDecisionHeadline(entry.data);
      if (headline) return headline;
      if (entry.bucket === 'progress') {
        const detail = entry.waitingForOwner ? tr('tray_waiting_answer') : entry.note;
        const stepsLine = formatRowStepsLine(this.rowStepsFor(entry), detail);
        if (stepsLine) return stepsLine;
      }
    }
    return entry.waitingForOwner ? tr('tray_waiting_answer') : entry.note;
  }
  private trayDetail(entry: TaskTrayRow): string {
    const state=entry.kind==='message' ? tr('tray_draft_reply') : entry.status==='needs_you' ? tr('needs_you') : this.rowState(entry);
    return state+(entry.agentCount>1 ? ' · '+tr('project_agent_count').replace('{count}',String(entry.agentCount)) : '');
  }
  private trayHeight(): number {
    const ratioCap = this.dockRoom > 0 ? Math.round(this.dockRoom * 0.7) : 520;
    const cap = this.expandedEntry || this.trayBucket === 'summary'
      ? Math.max(380, Math.min(620, ratioCap))
      : Math.max(280, Math.min(460, Math.round((this.dockRoom || 520) * 0.55)));
    const actions = this.pinnedTrayPlan ? this.planActionsHeight || 56 : 0;
    const available = Math.max(actions ? 0 : 48,this.dockRoom-this.composerHeight-this.actionBarHeight-70-actions);
    return Math.min(cap,available,this.trayContentHeight || 54);
  }
  @Local private expandedEntry:string='';
  @Computed get pinnedTrayPlan(): TaskTrayRow | undefined {
    if (!this.active || !this.trayOpen || this.trayBucket!=='needs' ||
      this.trayOwner!==this.trayScope() || !this.expandedEntry.startsWith('plan:')) return undefined;
    return this.trayRows.find((row: TaskTrayRow) => row.kind==='plan' && row.bucket==='needs' &&
      row.key()===this.expandedEntry && this.feed.planState(row.id)==='open');
  }
  private alignOpenedTrayPlan(entry:TaskTrayRow, area:Area): void {
    if (!this.planScrollKey || this.planScrollKey!==entry.key() || this.pinnedTrayPlan?.id!==entry.id) return;
    const top=Number(area.position.y);
    if (!Number.isFinite(top) || Number(area.height)<=0) return;
    // The row is a child of the scrolling content. Its layout position already includes prior rows and group headings.
    this.planScrollKey='';
    this.trayScroller.scrollTo({xOffset:0,yOffset:Math.max(0,top)});
  }
  private trayPlanAction(entry:TaskTrayRow, owner:string, action:string): void {
    const visible=this.pinnedTrayPlan;
    if (!visible || owner!==this.trayOwner || visible.id!==entry.id ||
      Wire.text(visible.data,'conversation')!==Wire.text(entry.data,'conversation')) return;
    if (action==='edit' && this.feed.planCanEdit(entry.id)) this.feed.editPlan(entry.id);
    if (action==='start' && this.feed.planCanStart(entry.id) && Wire.rows(entry.data,'tasks').length) {
      if (this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview()) {
        this.startReviewedPlan(entry.id, entry.data);
      } else {
        this.feed.startPlan(entry.id,this.feed.rememberPlan(entry.id),undefined,JSON.stringify(entry.data));
      }
    }
    if (action==='dismiss' && this.feed.planCanDismiss(entry.id)) this.feed.dismissPlan(entry.id,JSON.stringify(entry.data));
  }
  private startReviewedPlan(pid: string, planData: Record<string, Object>): void {
    if (this.feed.planPermissionLoading[pid] === true || !!this.feed.planPermissionErrors[pid]) return;
    const review = this.planReviewFor(pid);
    if (!review) return;
    const tasks = Wire.rows(planData, 'tasks');
    if (tasks.length === 0) return;
    const readiness = computePlanStartReadiness(review, tasks.length, this.feed.planOwnerConfirmedFor(pid));
    if (readiness.allBlocked) return;
    const snapshot = review.permissions.map((entry: TaskPermissionPreview) => previewToWireObject(entry));
    const edits = this.feed.planPermissionTaskEdits(pid);
    const readyOnly = readiness.readyCount > 0 && readiness.blockedCount > 0;
    void this.feed.startPlan(pid, this.feed.rememberPlan(pid), edits, JSON.stringify(planData), snapshot, readyOnly, readiness.confirmedIndices);
  }
  private trayPlanAllBlocked(entry: TaskTrayRow): boolean {
    if (!(this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview())) return false;
    const review = this.planReviewFor(entry.id);
    if (review === null) return false;
    return computePlanStartReadiness(review, Wire.rows(entry.data, 'tasks').length, this.feed.planOwnerConfirmedFor(entry.id)).allBlocked;
  }
  private trayPlanCanStart(entry: TaskTrayRow): boolean {
    const tasks = Wire.rows(entry.data, 'tasks');
    if (!this.feed.planCanStart(entry.id) || tasks.length === 0) return false;
    if (!(this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview())) return true;
    if (this.feed.planPermissionLoading[entry.id] === true || !!this.feed.planPermissionErrors[entry.id]) return false;
    const review = this.planReviewFor(entry.id);
    if (review === null) return false;
    return !computePlanStartReadiness(review, tasks.length, this.feed.planOwnerConfirmedFor(entry.id)).allBlocked;
  }
  private trayPlanStartLabel(entry: TaskTrayRow): string {
    const tasks = Wire.rows(entry.data, 'tasks');
    if (this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview()) {
      const review = this.planReviewFor(entry.id);
      if (review !== null) {
        const readiness = computePlanStartReadiness(review, tasks.length, this.feed.planOwnerConfirmedFor(entry.id));
        if (readiness.readyCount > 0 && readiness.blockedCount > 0) {
          return tr('perm_start_ready_only').replace('{n}', String(readiness.readyCount));
        }
      }
    }
    if (this.feed.planHasDeferredTasks(entry.id)) {
      const deferredCount = tasks.filter((t: Record<string, Object>) =>
        t['permission_deferred'] === true && !Wire.text(t, 'todo_id').trim()
      ).length;
      return tr('perm_resume_button').replace('{n}', String(deferredCount));
    }
    return tasks.length > 1 ? tr('tray_plan_start_many').replace('{count}', String(tasks.length)) : tr('tray_plan_start');
  }
  private rowState(entry:TaskTrayRow):string {
    if (entry.kind==='plan' || entry.kind==='message') return tr('assistant_feed_'+entry.kind);
    if (entry.status==='failed') return tr('failed');
    if (entry.status==='interrupted' || entry.status==='usage_limit') return this.stateLabel(entry.status);
    if (entry.status==='unread') return tr('todo_state_checking');
    if (entry.status==='waiting') return tr('todo_state_working');
    return tr('todo_state_'+entry.status);
  }
  private trayGroupTitle(id:string):string {
    return this.model.conversations.find((r:ResourceRow) => r.id===id && r.manager===this.feed.owner && (!r.group || r.group===this.model.profile.id))?.title || tr('chat_tray_other');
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
        this.prefetchDecisionImages(actual.data);
      }
      return;
    }
    this.trayOpen=false;
    if (actual.kind === 'question') {
      const at = this.decisionIds.indexOf(actual.id);
      if (at >= 0) { this.decisionPager?.show(); this.decisionPager?.select(this.decisionIds, at); }
    }
    if (actual.resource && actual.kind==='todo') this.onOpenTodo(actual.resource);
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
  private trayColor(bucket: string): ResourceColor {
    if (bucket === 'needs') return Colors.needs;
    if (bucket === 'verify') return Colors.link;
    if (bucket === 'review') return Colors.ai;
    if (bucket === 'parked') return Colors.secondary;
    if (bucket === 'done') return Colors.positive;
    return Colors.working;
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

  private editorReady: boolean = false;
  private editorNodeId: string = 'assistant.editor.' + util.generateRandomUUID();
  @Monitor('environment.safeBottomPx') editorBoundaryChanged(): void { this.measureEditor(); }
  private measureEditor(): void {
    if (!this.editorReady) return;
    const value = nativeSheetInset(this.getUIContext(), this.editorNodeId, this.environment.safeBottomPx);
    if (Math.abs(value - this.editorInset) > 0.1) this.editorInset = value;
  }
  @Local receiptView: AssistantReceiptProjection = projectAssistantReceipt({}, {}, false);
  @Local receiptViewStamp: string = '';
  @Local private needsTimeNow: number = Date.now();
  private needsTickTimer: number = -1;
  aboutToAppear(): void {
    this.decisionImagesUnmounted = false;
    this.updateReceiptView();
    this.syncRequests();
    this.needsTimeNow = Date.now();
    this.needsTickTimer = setInterval(() => { this.needsTimeNow = Date.now(); }, 60000);
  }
  aboutToDisappear():void {
    if (this.needsTickTimer !== -1) { clearInterval(this.needsTickTimer); this.needsTickTimer = -1; }
    this.decisionImagesUnmounted = true;
    this.setWaveTrayInputFocus(false);
    this.releaseDecisionImages();
    this.hideFailure(); if (this.dockOnly) this.onDockVisibility(false); this.offRequests?.(); this.offRequests=undefined; this.requests.clear(); this.subscribedOwner=''; this.requestModel=undefined;
  }
  @Monitor('item', 'feed.items', 'feed.todos', 'feed.todosReady', 'feed.todoError', 'feed.busyKeys', 'feed.uncertainKeys', 'model.sessions', 'model.machines', 'model.unresolvedWrites', 'model.selected', 'model.profile', 'model.pendingDecisions', 'model.decision', 'model.connected')
  receiptFactsChanged(): void { this.updateReceiptView(); }
  private updateReceiptView(): void {
    if (!this.item || Wire.text(this.item, 'kind') !== 'receipt') return;
    const projection = this.receiptProjection(this.item), todo = Wire.text(this.item, 'ref');
    this.receiptView = projection;
    const task = this.receiptTodo(this.item), agents = Wire.rows(task, 'agents');
    const sessions = this.model.sessions.filter((row: ResourceRow) => agents.some((agent: Record<string, Object>) => Wire.text(agent, 'machine_id') === row.machine && Wire.text(agent, 'session_id') === (row.session || row.id)))
      .map((row: ResourceRow) => [row.key(), row.title, row.machine, this.model.machineName(row.machine)]);
    this.receiptViewStamp = JSON.stringify([Wire.text(this.item, 'id'), todo, projection, this.feed.todosReady, Wire.text(task, 'id'), agents, sessions, this.feed.busyKeys.includes('todo:' + todo)]);
  }


  private stateLabel(state: string): string {
    const known: string[] = ['not_started', 'working', 'waiting', 'needs_you', 'interrupted', 'usage_limit', 'unread', 'followup', 'done', 'failed', 'cancelled', 'accepted'];
    return tr(known.includes(state) ? 'assistant_feed_state_' + state : 'assistant_feed_state_unknown');
  }

  private machineLabel(id: string): string { return id ? this.model.machineName(id) || id : ''; }

  private planId(item: Record<string, Object>): string {
    return Wire.text(item,'ref') || (Array.isArray(item['tasks']) && Wire.text(item,'state') ? Wire.text(item,'id') : '');
  }
  private plan(item: Record<string, Object>): Record<string, Object> {
    const id = this.planId(item);
    if (!id) return {};
    if (Array.isArray(item['tasks']) && Wire.text(item, 'state')) {
      return Wire.record(this.feed.plans[id] || item);
    }
    const plans = this.feed.plans as Record<string, Record<string, Object>>;
    const snapshot = resolveFeedPlan(item, plans, Wire.text(item, 'conversation', this.feed.conversationId));
    return snapshot && Wire.text(snapshot, 'id') === id ? snapshot : {};
  }
  private planTasks(item: Record<string, Object>): Record<string, Object>[] { return Wire.rows(this.plan(item), 'tasks'); }
  private planState(item: Record<string, Object>): string { return Wire.text(this.plan(item), 'state', 'unknown'); }
  private planReceiptAt(item: Record<string, Object>): string {
    return Wire.text(item, 'at') || Wire.text(this.plan(item), 'created_at');
  }
  private dispatchTodo(id: string): Record<string, Object> {
    return this.allFeedTodos().find((todo: Record<string, Object>) => Wire.text(todo, 'id') === id) || {};
  }
  private dispatchSession(link: DispatchLink | undefined): ResourceRow | undefined {
    if (!link) return undefined;
    return this.model.sessions.find((row: ResourceRow): boolean => row.machine === link.machineId &&
      (row.session || row.id) === link.sessionId && (!row.group || row.group === this.model.profile.id) &&
      (!row.manager || row.manager === this.feed.owner));
  }
  private planDispatchLabel(task: Record<string, Object>, at: string): string {
    if (!at || Wire.bool(task, 'skipped') || Object.keys(Wire.object(task, 'covered_by')).length > 0) return '';
    const todo = this.dispatchTodo(Wire.text(task, 'todo_id'));
    const link = receiptDispatchLink(todo, at);
    return dispatchBindingLabel(decodePlanDispatchBinding(task), this.model.collaborationRolesEnabled,
      link, this.dispatchSession(link)?.readData(), this.model.collaborationRoleCatalog);
  }
  private planDispatchLines(item: Record<string, Object>): string[] {
    if (this.planState(item) !== 'started') return [];
    const tasks = this.planTasks(item);
    const at = this.planReceiptAt(item);
    const lines: string[] = [];
    for (const task of tasks) {
      const binding = this.planDispatchLabel(task, at);
      if (binding) lines.push(tasks.length === 1 ? binding : Wire.text(task, 'title', tr('assistant_feed_task')) + ' · ' + binding);
    }
    return lines;
  }
  @Computed get displayedPlanDispatchLines(): string[] {
    return this.item ? this.planDispatchLines(this.item) : [];
  }
  private planIsPending(item: Record<string, Object>): boolean {
    return this.feed.planIsPendingStart(this.planId(item));
  }
  private planReviewFor(pid: string) {
    const raw = this.feed.planPermissionPreview(pid);
    return Object.keys(raw).length > 0 ? parsePlanPermissionReview(raw) : null;
  }
  private planDeferredCount(item: Record<string, Object>): number {
    return this.planTasks(item).filter((t: Record<string, Object>) =>
      t['permission_deferred'] === true && !Wire.text(t, 'todo_id').trim()
    ).length;
  }
  private planPipelineSummary(task: Record<string, Object>): string {
    const rp = Wire.object(task, 'role_pipeline');
    if (!Wire.bool(rp, 'enabled')) return '';
    const stages = Wire.rows(rp, 'stages');
    if (stages.length > 0) {
      const parts: string[] = [];
      for (let i = 0; i < stages.length; i++) {
        const s = stages[i];
        const rawKind = Wire.text(s, 'kind').trim().toLowerCase();
        const role = Wire.text(s, 'role').trim();
        if (rawKind) {
          const parsed = parseRolePipelineStageKind(rawKind);
          if (typeof parsed === 'string') {
            parts.push(tr('workflow_kind_' + parsed));
          } else if (role) {
            parts.push(role);
          } else if (parsed.unknown) {
            parts.push(parsed.unknown);
          }
        } else if (role) {
          parts.push(role);
        }
      }
      if (parts.length > 0) return parts.join(' › ');
    }
    return [tr('workflow_kind_investigate'), tr('workflow_kind_implement'), tr('workflow_kind_review')].join(' › ');
  }

  private planTaskPreview(item: Record<string, Object>, index: number): TaskPermissionPreview | null {
    const pid = this.planId(item);
    const review = this.planReviewFor(pid);
    if (!review || index < 0 || index >= review.permissions.length) return null;
    const p = review.permissions[index];
    if (!p.revision && !p.reason && !p.effective) return null;
    return p;
  }
  private planTaskExecChoice(item: Record<string, Object>, index: number): ExecutionPermissionChoice | null {
    const p = this.planTaskPreview(item, index);
    if (!p) return null;
    return resolveExecutionChoice(previewToOffer(p), this.machineLabel(p.machine), '');
  }
  private planReadinessFor(item: Record<string, Object>) {
    const pid = this.planId(item);
    const review = this.planReviewFor(pid);
    return computePlanStartReadiness(review, this.planTasks(item).length, this.feed.planOwnerConfirmedFor(pid));
  }
  private planTaskOwnerConfirmed(item: Record<string, Object>, index: number): boolean {
    const p = this.planTaskPreview(item, index);
    if (!p || !isOwnerConfirmablePreview(p)) return false;
    return this.feed.planOwnerConfirmedFor(this.planId(item))[String(index)] === p.revision;
  }
  private planTaskConfirmModeLabel(item: Record<string, Object>, index: number): string {
    const p = this.planTaskPreview(item, index);
    if (!p) return '';
    const rawMode = ownerConfirmModeForRow(p);
    const key = permissionModeKey(rawMode);
    return key ? tr(key) : rawMode;
  }
  private planTaskMachineText(item: Record<string, Object>, index: number): string {
    const p = this.planTaskPreview(item, index);
    const machine = p ? (p.machine || '') : '';
    return this.machineLabel(machine) || machine || tr('assistant_feed_machine');
  }
  private canConfirmPlanTask(item: Record<string, Object>): boolean {
    const pid = this.planId(item);
    return this.feed.planCanStart(pid) && this.feed.planPermissionLoading[pid] !== true && !this.feed.planPermissionErrors[pid];
  }
  private confirm(item: Record<string, Object>, index: number): void {
    const p = this.planTaskPreview(item, index);
    if (!p || !isOwnerConfirmablePreview(p) || !this.canConfirmPlanTask(item)) return;
    const pid = this.planId(item);
    this.feed.setPlanOwnerConfirmed(pid, index, p.revision);
    if (this.planTasks(item).length === 1) {
      this.startReviewedPlan(pid, this.plan(item));
    }
  }
  private cancel(item: Record<string, Object>, index: number): void {
    const pid = this.planId(item);
    if (this.feed.planBusy(pid)) return;
    this.feed.setPlanOwnerConfirmed(pid, index, '');
  }
  private planReadyCount(item: Record<string, Object>): number {
    return this.planReadinessFor(item).readyCount;
  }
  private planBlockedCount(item: Record<string, Object>): number {
    return this.planReadinessFor(item).blockedCount;
  }
  private planAllBlocked(item: Record<string, Object>): boolean {
    return this.feed.supportsPlanPermissionPreview() && this.planReviewFor(this.planId(item)) !== null &&
      this.planReadinessFor(item).allBlocked;
  }
  private planStartButtonLabel(item: Record<string, Object>): string {
    const ready = this.planReadyCount(item);
    const blocked = this.planBlockedCount(item);
    if (this.feed.supportsPlanPermissionPreview() && this.planReviewFor(this.planId(item)) !== null && ready > 0 && blocked > 0) {
      return tr('perm_start_ready_only').replace('{n}', String(ready));
    }
    if (this.feed.planHasDeferredTasks(this.planId(item))) {
      return tr('perm_resume_button').replace('{n}', String(this.planDeferredCount(item)));
    }
    return tr('assistant_feed_start');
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
  private planCardDraftTasks(item: Record<string, Object>): SecondOpinionDraftTask[] {
    return draftTasksFromRawPlanTasks(this.planTasks(item));
  }
  private planEditDraftTasks(): SecondOpinionDraftTask[] {
    return this.feed.editTasks.map((task: PlanEditTask): SecondOpinionDraftTask => ({
      title: task.title,
      prompt: task.prompt,
      machine: task.machine,
      cwd: task.cwd,
      launcher: task.launcher,
      model: task.model,
      effort: task.effort,
      permission: task.permission,
      readonly: task.readonly
    }));
  }
  private todoHasNeedsUserDecision(todo: Record<string, Object>): boolean {
    if (Wire.text(todo, 'done_at') || Wire.text(todo, 'cancelled_at')) return false;
    const ask = Wire.object(todo, 'ask');
    if (Object.keys(ask).length === 0) return false;
    return Wire.text(ask, 'verdict') === 'needs_user' ||
      !!Wire.text(ask, 'question') ||
      !!Wire.text(ask, 'headline');
  }
  private decisionHashFor(todoId: string, title: string, ask: Record<string, Object>, fallbackAskedAt: string = ''): string {
    return decisionContentHash(decisionInputFromRawAsk(todoId, title, ask, fallbackAskedAt));
  }
  private reviewDecisionTodoId(item: Record<string, Object>): string {
    return Wire.text(this.itemBody(item), 'todo_id') || Wire.text(item, 'ref');
  }
  private reviewHasTodoAsk(item: Record<string, Object>): boolean {
    const todoId = this.reviewDecisionTodoId(item);
    if (!todoId) return false;
    return Object.keys(Wire.object(this.feed.todo(todoId), 'ask')).length > 0;
  }
  private reviewDecisionAsk(item: Record<string, Object>): Record<string, Object> {
    const todoId = this.reviewDecisionTodoId(item);
    const todo = todoId ? this.feed.todo(todoId) : Wire.payload([], []);
    const ask = Wire.object(todo, 'ask');
    return Object.keys(ask).length > 0 ? ask : Wire.payload([], []);
  }
  private reviewDecisionTitle(item: Record<string, Object>): string {
    const todoId = this.reviewDecisionTodoId(item);
    const todo = todoId ? this.feed.todo(todoId) : Wire.payload([], []);
    return Wire.text(todo, 'title') || Wire.text(this.itemBody(item), 'title');
  }
  private reviewDecisionManager(item: Record<string, Object>): string {
    const todoId = this.reviewDecisionTodoId(item);
    const todo = todoId ? this.feed.todo(todoId) : Wire.payload([], []);
    return Wire.text(todo, 'manager') || this.feed.owner;
  }
  private planSummaryTitle(item: Record<string, Object>): string {
    const tasks = this.planTasks(item);
    return tasks.length > 0 ? Wire.text(tasks[0], 'title', tr('assistant_feed_plan_unavailable')) : tr('assistant_feed_plan_unavailable');
  }
  private planSummaryMore(item: Record<string, Object>): string {
    const count = this.planTasks(item).length;
    return count > 1 ? tr('assistant_detail_more_tasks') + ' ' + String(count - 1) : '';
  }
  private taskBrief(task: Record<string, Object>): Record<string, Object> { return Wire.object(task, 'brief'); }
  private taskGoal(task: Record<string, Object>): string {
    return Wire.text(this.taskBrief(task), 'goal') || Wire.text(task, 'goal');
  }
  private taskOutOfBounds(task: Record<string, Object>): string[] {
    const values = Wire.strings(this.taskBrief(task), 'out_of_bounds');
    return values.length ? values : Wire.strings(task, 'out_of_bounds');
  }
  private taskDoneWhen(task: Record<string, Object>): string[] {
    const brief = this.taskBrief(task);
    if (Wire.has(brief, 'criteria')) return Wire.strings(brief, 'criteria');
    const values = Wire.strings(brief, 'done_when');
    return values.length ? values : Wire.strings(task, 'done_when');
  }
  private taskBriefSource(task: Record<string, Object>): string[] {
    const brief = this.taskBrief(task), request = Wire.object(brief, 'request');
    return [Wire.text(request, 'text'), Wire.text(brief, 'handover'), Wire.text(brief, 'reason')]
      .filter((value: string) => !!value.trim());
  }
  private itemBody(item: Record<string, Object>): Record<string, Object> { return Wire.object(item, 'body'); }
  private reportText(item: Record<string, Object>): string {
    const body = this.itemBody(item);
    return Wire.text(body, 'detail', Wire.text(body, 'text', Wire.text(body, 'summary')));
  }
  private todoId(card: Record<string, Object>): string { return Wire.text(card, 'todo_id'); }
  private taskTodo(card: Record<string, Object>): Record<string, Object> { return this.feed.todo(this.todoId(card)); }
  private activeAgents(card: Record<string, Object>): Record<string, Object>[] {
    return Wire.rows(this.taskTodo(card), 'agents').filter((agent: Record<string, Object>) =>
      !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at'));
  }
  private todoAgents(todoId: string): Record<string, Object>[] {
    return this.activeAgents(Wire.payload(['todo_id'], [todoId]));
  }
  private openTodo(id: string): void {
    const row = this.feed.openTodo(id);
    if (row) { this.trayOpen = false; this.onOpenTodo(row); }
  }
  private openAgentSession(todoId: string, agent: Record<string, Object>): void {
    const row = this.feed.openAgent(todoId, agent);
    if (row) { this.trayOpen = false; this.onOpenSession(row); }
  }
  private agentTitle(todoId: string, agent: Record<string, Object>): string {
    const row = this.feed.openAgent(todoId, agent);
    return row ? row.title || row.session : Wire.text(agent, 'agent');
  }
  private agentMachine(todoId: string, agent: Record<string, Object>): string {
    const row = this.feed.openAgent(todoId, agent);
    return row ? this.machineLabel(row.machine) : '';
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

  @Builder moreDotsGlyph(tint: ResourceColor) {
    Row({ space: 3.5 }) {
      ForEach([0, 1, 2], (_dot: number) => {
        Circle().width(4).height(4).fill(tint)
      }, (dot: number) => String(dot))
    }.accessibilityLevel('no')
  }

  @Builder planSummary(item: Record<string, Object>) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.inset }) {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph(Symbols.document).fontSize('18vp').fontColor([Colors.ai])
        }
          .width(34).height(34).borderRadius(Tokens.radiusControl)
          .backgroundColor(Colors.aiWash)
        Column({ space: Tokens.fine }) {
          Text(tr('assistant_feed_plan'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.ai).width('100%')
          Text(
            this.planState(item) === 'started' &&
              this.settledPlanSummary(item).dispatchedCount === 0 &&
              this.settledPlanSummary(item).coveredTasks.length > 0
              ? this.settledPlanSummary(item).headerText
              : this.planSummaryTitle(item)
          )
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
          if (this.planTasks(item).length > 1) Text(this.planSummaryMore(item))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary).width('100%')
          ForEach(this.displayedPlanDispatchLines, (line: string) => {
            DispatchBindingLine({ binding: line, compact: this.environment.isCompactSlab })
          }, (line: string, index: number) => String(index) + ':' + line)
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        SymbolGlyph(Symbols.expand).fontSize(Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab)).fontColor([Colors.secondary])
      }.width('100%').alignItems(VerticalAlign.Center)
    }.buttonStyle(ButtonStyleMode.NORMAL).backgroundColor(Colors.styleCard || Colors.sheetBackground).borderRadius(Tokens.card)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.card })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .padding(Tokens.page).width('100%').constraintSize({ minHeight: Tokens.touch }).enabled(this.active)
      .onClick(() => { Haptics.tap(); this.openDetail(item); })
      .id('assistant.detail.plan.' + Wire.text(item, 'id')).accessibilityText(
        [tr('assistant_detail_view_plan'), this.planSummaryTitle(item), this.planSummaryMore(item), ...this.displayedPlanDispatchLines]
          .filter((line: string): boolean => !!line).join(' · '))
  }

  @Builder planMenu(item: Record<string, Object>) {
    Menu() {
      MenuItem({ content: tr('assistant_detail_dismiss_plan') })
        .enabled(this.feed.planCanDismiss(this.planId(item)))
        .onClick(() => this.feed.dismissPlan(this.planId(item), JSON.stringify(this.plan(item))))
    }
  }

  @Builder planCard(item: Record<string, Object>, actionsPinned:boolean = false) {
    Column({ space: Tokens.page }) {
      if (!Object.keys(this.plan(item)).length) {
        Text(tr('assistant_feed_plan_unavailable'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor($r('sys.color.font_secondary'))
      } else {
        if (!this.feed.planIsFresh(this.planId(item))) {
          if (this.feed.planLoading(this.planId(item))) LoadingProgress().width(Tokens.touch).height(Tokens.touch)
          else Row({ space: Tokens.gap }) {
            Text(tr(this.feed.planActionError(this.planId(item)) || this.feed.error || 'assistant_detail_plan_refresh'))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).layoutWeight(1)
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.feed.refreshPlan(this.planId(item)))
          }.width('100%')
        }
        Row({ space: Tokens.gap }) {
          if (!this.detailOnly) Text(tr('assistant_feed_plan'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Medium).layoutWeight(1)
          else Blank().layoutWeight(1)
          Text(tr('assistant_feed_plan_' + (['open', 'started', 'dismissed'].includes(this.planState(item)) ? this.planState(item) : 'unknown')))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
        }.width('100%')
        ForEach(this.planTasks(item), (task: Record<string, Object>, index: number) => {
          this.plannedTask(item, task, index, this.planState(item) === 'started' ? this.planReceiptAt(item) : '')
        }, (task: Record<string, Object>, index: number) => this.planTaskKey(task, index) + ':' + this.planState(item) + ':' +
          this.planTaskPrerequisiteText(item, task, this.planState(item) === 'started' ? this.planReceiptAt(item) : ''))
        if (this.planState(item) === 'started') {
          this.planSettledSection(item)
        }
        if (this.planIsPending(item)) {
          if (this.feed.supportsPlanPermissionPreview() && !Object.keys(this.feed.planPermissionPreview(this.planId(item))).length &&
            !this.feed.planPermissionLoading[this.planId(item)] && !this.feed.planPermissionErrors[this.planId(item)]) {
            Button(tr('perm_preview_retry'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => { void this.feed.previewPlanPermissions(this.planId(item)); })
              .id('assistant.plan.perm.load')
          }
          if (this.feed.planPermissionLoading[this.planId(item)]) {
            Row({ space: Tokens.gap }) {
              LoadingProgress().width(Tokens.touch).height(Tokens.touch)
              Text(tr('perm_preview_checking'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.width('100%')
          } else if (this.feed.planPermissionChanged[this.planId(item)]) {
            Row({ space: Tokens.gap }) {
              Text(tr('perm_changed_notice'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.needs).layoutWeight(1)
              Button(tr('perm_preview_retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .onClick(() => { void this.feed.previewPlanPermissions(this.planId(item)); })
            }.width('100%').id('assistant.plan.perm.changed')
          } else if (this.feed.planPermissionErrors[this.planId(item)]) {
            Row({ space: Tokens.gap }) {
              Text(tr('perm_preview_failed'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.needs).layoutWeight(1)
              Button(tr('perm_preview_retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .onClick(() => { void this.feed.previewPlanPermissions(this.planId(item)); })
            }.width('100%').id('assistant.plan.perm.error')
          }
          if (this.feed.planHasDeferredTasks(this.planId(item))) {
            Text(tr('perm_deferred_heading').replace('{n}', String(this.planDeferredCount(item))))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needs).width('100%')
          }
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('assistant_feed_remember') }),
            operateItemV2: new OperateItemV2({ checkbox: new OperateCheckV2({ isCheck: this.feed.rememberPlan(this.planId(item)),
              accessibilityText: tr('assistant_feed_remember'), onChange: (_checked: boolean) => this.feed.toggleRememberPlan(this.planId(item)) }) }) })
          if (!actionsPinned) Row({ space: Tokens.inset }) {
            Button({ type: ButtonType.Circle }) { SymbolGlyph(Symbols.edit).fontSize(Tokens.symbolFont).fontColor([Colors.link]) }
              .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('edit')).enabled(this.feed.planCanEdit(this.planId(item)))
              .onClick(() => this.feed.editPlan(this.planId(item))).id('assistant.plan.edit')
            Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.link) }
              .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('more')).enabled(this.feed.planCanDismiss(this.planId(item)))
              .bindMenu(this.planMenu(item)).id('assistant.plan.more')
            Blank().layoutWeight(1)
            if (this.planAllBlocked(item)) {
              Text(tr('perm_all_blocked'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger).flexShrink(1)
            }
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_start')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_start', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(this.planStartButtonLabel(item)).bindTips(this.planStartButtonLabel(item)).id('assistant.plan.start')
              .enabled(this.feed.planCanStart(this.planId(item)) && this.planTasks(item).length > 0 && !this.planAllBlocked(item) &&
                !this.feed.planPermissionLoading[this.planId(item)] &&
                (!this.feed.supportsPlanPermissionPreview() || this.planReviewFor(this.planId(item)) !== null))
              .onClick(() => {
                const pid = this.planId(item);
                const review = this.planReviewFor(pid);
                if (this.feed.supportsPlanPermissionPreview() && review) {
                  const snapshot = review.permissions.map((p) => previewToWireObject(p));
                  const edits = this.feed.planPermissionTaskEdits(pid);
                  const readiness = this.planReadinessFor(item);
                  const readyOnly = readiness.readyCount > 0 && readiness.blockedCount > 0;
                  void this.feed.startPlan(pid, this.feed.rememberPlan(pid), edits, JSON.stringify(this.plan(item)), snapshot, readyOnly, readiness.confirmedIndices);
                } else {
                  void this.feed.startPlan(pid, this.feed.rememberPlan(pid), undefined, JSON.stringify(this.plan(item)));
                }
              })
          }.width('100%')
          if (Object.keys(Wire.object(this.plan(item), 'suggestion')).length > 0) {
            RuleSuggestionBar({
              model: this.model,
              rawSuggestion: Wire.object(this.plan(item), 'suggestion'),
              cardKey: 'plan|' + this.planId(item),
              manager: this.feed.owner,
              onSettled: () => { this.feed.refreshPlan(this.planId(item)); }
            })
          }
          if (supportsSecondOpinion(this.model.features) && this.planId(item)) {
            SecondOpinionPanel({
              model: this.model,
              kind: 'plan',
              planId: this.planId(item),
              planTasks: this.planCardDraftTasks(item),
              sendDraftTasks: false,
              currentHash: planContentHash(this.planId(item), this.planCardDraftTasks(item)),
              manager: this.feed.owner,
              readOnly: !this.active || !this.model.canApprove(),
              idPrefix: 'assistant.plan.second_opinion.' + this.planId(item)
            })
          }
        }
        if (this.feed.planActionError(this.planId(item)) && this.feed.planIsFresh(this.planId(item))) Row({ space: Tokens.gap }) {
          Text(this.feed.planActionMessage(this.planId(item)) || tr(this.feed.planActionError(this.planId(item))))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.needs).layoutWeight(1)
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
              .onClick(() => this.feed.refreshPlan(this.planId(item))).accessibilityText(tr('refresh'))
          }
        }.width('100%')
      }
    }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
      .backgroundColor(Colors.canvas)
  }

  private planTaskKey(task: Record<string, Object>, index: number): string {
    return String(index) + ':' + Wire.text(task, 'id') + ':' + fastTextHash([
      Wire.text(task, 'title'),
      Wire.text(task, 'machine'),
      Wire.text(task, 'cwd'),
      String(Wire.bool(task, 'readonly')),
      Wire.text(task, 'permission'),
      Wire.text(task, 'why'),
      this.taskGoal(task),
      this.taskOutOfBounds(task).join('\u001f'),
      this.taskDoneWhen(task).join('\u001f'),
      this.taskBriefSource(task).join('\u001f'),
      Wire.text(task, 'launcher'),
      Wire.text(task, 'todo_id'),
      JSON.stringify(task['prerequisites']),
      JSON.stringify(task['after']),
      JSON.stringify(task['resolved']),
      JSON.stringify(task['dispatch']),
      Wire.text(task, 'prompt'),
      Wire.text(task, 'error')
    ].join('\u001e'));
  }

  private planTaskPrerequisiteText(item: Record<string, Object>, task: Record<string, Object>, receiptAt: string): string {
    if (!receiptAt || Wire.bool(task, 'skipped') || Object.keys(Wire.object(task, 'covered_by')).length > 0) return '';
    const todoId = Wire.text(task, 'todo_id');
    const todoRaw: Record<string, Object> = todoId ? this.dispatchTodo(todoId) : Wire.payload([], []);
    if (Object.keys(todoRaw).length > 0) {
      if (receiptDispatchLink(todoRaw, receiptAt)) return '';
      const agents = Wire.rows(todoRaw, 'agents');
      for (const agent of agents) {
        if (Wire.text(agent, 'machine_id') && Wire.text(agent, 'session_id') && !Wire.text(agent, 'start_error')) return '';
      }
    }
    const siblings: PrerequisitePlanTaskInput[] = [];
    for (const row of this.planTasks(item)) {
      const parsed = parsePrerequisitePlanTaskRaw(row);
      if (parsed) siblings.push(parsed);
    }
    const loadedTodos: PrerequisiteTodoInput[] = [];
    for (const row of this.allFeedTodos()) {
      const parsed = parsePrerequisiteTodoRaw(row);
      if (parsed) loadedTodos.push(parsed);
    }
    const copy: HandoffPrerequisiteCopy = {
      waitingStatus: tr('activity_waiting_prerequisites'),
      waitingForTemplate: tr('activity_waiting_for_prerequisites'),
      waitingForMoreTemplate: tr('activity_waiting_for_prerequisites_more'),
      listSeparator: tr('activity_list_separator')
    };
    const result = resolveHandoffPrerequisites(
      parsePrerequisiteTodoRaw(todoRaw),
      parsePrerequisitePlanTaskRaw(task),
      siblings,
      loadedTodos,
      copy
    );
    if (!result.waiting) return '';
    return result.detailLine ? result.statusText + ' · ' + result.detailLine : result.statusText;
  }

  @Builder plannedTask(item: Record<string, Object>, task: Record<string, Object>, index: number, receiptAt: string) {
    Column({ space: Tokens.page }) {
      Text((index + 1).toString() + '. ' + Wire.text(task, 'title', tr('assistant_feed_task')))
        .fontSize(Tokens.typeSize('pageTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('pageTitle'))
        .maxFontScale(Tokens.typeMaxScale('pageTitle'))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
      if (this.planDispatchLabel(task, receiptAt)) {
        DispatchBindingLine({ binding: this.planDispatchLabel(task, receiptAt), compact: this.environment.isCompactSlab })
      }
      if (this.planTaskPrerequisiteText(item, task, receiptAt)) {
        Text(this.planTaskPrerequisiteText(item, task, receiptAt))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
          .id('assistant.plan.task.prerequisites.' + String(index))
      }
      Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
        if (Wire.text(task, 'machine')) Text(this.machineLabel(Wire.text(task, 'machine')))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
        if (Wire.text(task, 'cwd')) Text(Wire.text(task, 'cwd'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
        if (Wire.bool(task, 'readonly')) Text(tr('read_only'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
        else if (Wire.text(task, 'permission')) Text(tr('assistant_feed_permission_' + Wire.text(task, 'permission')))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
      }.width('100%')
      if (!Wire.bool(task, 'readonly') && this.planPipelineSummary(task)) {
        Text(this.planPipelineSummary(task))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('assistant.plan.task.pipeline.' + String(index))
      }
      if (Wire.text(task, 'why')) Text(Wire.text(task, 'why'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary')).width('100%')
      if (this.planTaskExecChoice(item, index)) {
        Column({ space: Tokens.spaceXxs }) {
          if (this.planTaskExecChoice(item, index)!.roleLabel) {
            Text(tr('perm_role_label') + ' · ' + this.planTaskExecChoice(item, index)!.roleLabel)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }
          if (this.planTaskExecChoice(item, index)!.runtimeLine) {
            Text(tr('perm_runtime_label') + ' · ' + this.planTaskExecChoice(item, index)!.runtimeLine)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }
          if (this.planTaskExecChoice(item, index)!.workspace) {
            Text(tr('perm_workspace_label') + ' · ' + this.planTaskExecChoice(item, index)!.workspace)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }
          Text(tr('perm_tool_permission') + ' ' + (permissionModeKey(this.planTaskExecChoice(item, index)!.selectedMode) ? tr(permissionModeKey(this.planTaskExecChoice(item, index)!.selectedMode)) : this.planTaskExecChoice(item, index)!.selectedMode))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.planTaskExecChoice(item, index)!.isBlocked && !this.planTaskOwnerConfirmed(item, index) ? Colors.danger : Colors.ink)
            .width('100%')
          if (isOwnerConfirmablePreview(this.planTaskPreview(item, index))) {
            if (this.planTaskOwnerConfirmed(item, index)) {
              Row({ space: Tokens.spaceS }) {
                Text(tr('perm_unverified_confirmed_status').replace('{mode}', this.planTaskConfirmModeLabel(item, index)))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary).layoutWeight(1)
                Button(tr('undo'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL })
                  .id('plan.task.permission.confirm.undo')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.feed.planBusy(this.planId(item)))
                  .onClick(() => this.cancel(item, index))
              }.width('100%').alignItems(VerticalAlign.Center)
            } else {
              Column({ space: Tokens.spaceXs }) {
                Text(tr('perm_reason_unverified').replace('{machine}', this.planTaskMachineText(item, index)))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger).width('100%')
                Text(tr('perm_unverified_confirm_note'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary).width('100%')
                Button(tr('perm_unverified_confirm_action').replace('{mode}', this.planTaskConfirmModeLabel(item, index)), {
                  type: ButtonType.Capsule,
                  buttonStyle: ButtonStyleMode.EMPHASIZED
                })
                  .id('plan.task.permission.confirm')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(this.canConfirmPlanTask(item))
                  .onClick(() => this.confirm(item, index))
              }.width('100%').alignItems(HorizontalAlign.Start)
            }
          } else if (this.planTaskExecChoice(item, index)!.isBlocked && permissionBlockedReasonKey(this.planTaskExecChoice(item, index)!.reason)) {
            Text((this.planTaskExecChoice(item, index)!.reason || '').trim() === 'unverified'
              ? tr('perm_reason_unverified').replace('{machine}', this.planTaskMachineText(item, index))
              : tr(permissionBlockedReasonKey(this.planTaskExecChoice(item, index)!.reason)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger).width('100%')
          }
          if (this.planTaskExecChoice(item, index)!.canAdjust) {
            Row({ space: Tokens.spaceXs }) {
              ForEach(this.planTaskExecChoice(item, index)!.allowedModes, (m: string) => {
                Button(permissionModeKey(m) ? tr(permissionModeKey(m)) : m, {
                  type: ButtonType.Capsule,
                  buttonStyle: this.planTaskExecChoice(item, index)!.selectedMode === m ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL
                })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .onClick(() => {
                    const eff = this.planTaskExecChoice(item, index)!.effectiveMode;
                    this.feed.setPlanPermissionOverride(this.planId(item), index, m === eff ? '' : m);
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
        }.width('100%').padding(Tokens.spaceS).backgroundColor(Colors.surface).borderRadius(Tokens.radiusControl)
      }
      if (this.taskGoal(task) || this.taskOutOfBounds(task).length || this.taskDoneWhen(task).length || this.taskBriefSource(task).length)
        Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      if (this.taskGoal(task)) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_goal'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ai).width('100%')
        Text(this.taskGoal(task))
          .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.taskOutOfBounds(task).length > 0) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_out_of_bounds'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
        ForEach(this.taskOutOfBounds(task), (value: string, valueIndex: number) =>
          Text(value)
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%'), (_value: string, valueIndex: number) => String(valueIndex))
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.taskDoneWhen(task).length > 0) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_done_when'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
        ForEach(this.taskDoneWhen(task), (value: string, valueIndex: number) =>
          Text(value)
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%'), (_value: string, valueIndex: number) => String(valueIndex))
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.taskBriefSource(task).length > 0) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_brief'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
        ForEach(this.taskBriefSource(task), (value: string, valueIndex: number) =>
          Text(value)
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%'), (_value: string, valueIndex: number) => String(valueIndex))
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (Wire.text(task, 'prompt') && (this.taskGoal(task) || this.taskOutOfBounds(task).length || this.taskDoneWhen(task).length || this.taskBriefSource(task).length))
        Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      if (Wire.text(task, 'prompt')) MarkdownText({ text: Wire.text(task, 'prompt'), onLink: (address: string) => this.onLink(address) })
      this.plannedTaskStatusSection(this.plannedTaskSettledNotice(task), task, index)
    }.width('100%').alignItems(HorizontalAlign.Start).padding({ top: Tokens.gap, bottom: Tokens.gap })
  }

  @Builder plannedTaskStatusSection(notice: UnstartedHandoffMeta, task: Record<string, Object>, index: number) {
    if (notice.kind === 'covered') {
      Row({ space: Tokens.spaceS }) {
        Text(notice.text)
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .layoutWeight(1)
        if (this.plannedTaskCoveredTargetId(task) || Wire.text(Wire.object(task, 'covered_by'), 'todo_url')) {
          Button(tr('w42b2_plan_view_task'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.touch })
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.link)
            .onClick(() => {
              const cov = Wire.object(task, 'covered_by');
              this.openCoveringTodoTarget(
                this.plannedTaskCoveredTargetId(task),
                Wire.text(cov, 'todo_title'),
                Wire.text(cov, 'todo_url')
              );
            })
            .id('assistant.plan.task.view_covering.' + String(index))
        }
      }.width('100%').alignItems(VerticalAlign.Center)
    } else if (notice.kind === 'closed_early' || notice.kind === 'gone' || notice.kind === 'placement_wait') {
      Text(
        notice.kind === 'closed_early'
          ? tr('activity_closed')
          : notice.kind === 'gone'
            ? tr('activity_task_gone')
            : notice.text
      )
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
        .width('100%')
        .id('assistant.plan.task.settled.' + String(index))
    } else if (notice.kind === 'failed' || Wire.text(task, 'error')) {
      Text(
        notice.kind === 'failed' && notice.text
          ? notice.text
          : startFailureCardLine(
              Wire.text(task, 'error'),
              Boolean(Wire.text(task, 'todo_id')),
              this.startFailureStrings()
            )
      )
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.danger)
        .width('100%')
        .id('assistant.plan.task.failure.' + String(index))
    }
  }

  private plannedTaskCoveredTargetId(task: Record<string, Object>): string {
    const cov = Wire.object(task, 'covered_by');
    const covId = Wire.text(cov, 'todo_id') || parseTodoUrlId(Wire.text(cov, 'todo_url'));
    if (covId) return covId;
    const tid = Wire.text(task, 'todo_id');
    if (!tid) return '';
    const sup = this.supersededInfoForTodo({}, tid);
    return sup?.todoId || '';
  }

  private plannedTaskSettledNotice(task: Record<string, Object>): UnstartedHandoffMeta {
    const tid = Wire.text(task, 'todo_id');
    const allTodos = this.allFeedTodos();
    const todo = tid ? allTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === tid) : undefined;
    const targets = this.supersededTargetsMap();
    return resolvePlanUnstartedMeta({
      task,
      todo: todo || null,
      view: (tid && this.feed.views[tid]) ? this.feed.views[tid] : null,
      supersededTarget: tid ? (targets.get(tid) || null) : null,
      titleOf: (id: string): string | undefined => {
        const hit = allTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === id);
        return hit ? Wire.text(hit, 'title') : undefined;
      },
      hasLoadedTodos: allTodos.length > 0,
      skippedText: tr('w42b2_plan_skipped'),
      supersededCopy: this.supersededCopyStrings(),
      failureStrings: this.startFailureStrings()
    });
  }

  private settledPlanCoveredTasks(item: Record<string, Object>): PlanSettledCoveredTask[] {
    return [...this.settledPlanSummary(item).coveredTasks];
  }

  private stepsSubtasks(steps: RowStepsModel): RowStepsSubtask[] {
    return [...steps.subtasks];
  }

  private stepsChecklist(steps: RowStepsModel): RowStepsChecklistItem[] {
    return [...steps.checklist];
  }

  @Builder planSettledSection(item: Record<string, Object>) {
    Column({ space: Tokens.spaceXs }) {
      Text(this.settledPlanSummary(item).headerText)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary)
        .width('100%')
        .id('assistant.plan.settled.summary.' + this.planId(item))
      ForEach(this.settledPlanCoveredTasks(item), (cov: PlanSettledCoveredTask, idx: number) => {
        Row({ space: Tokens.spaceS }) {
          Column({ space: 2 }) {
            if (cov.taskTitle) {
              Text(cov.taskTitle)
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            Text(cov.text)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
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
        }.width('100%').alignItems(VerticalAlign.Center)
      }, (cov: PlanSettledCoveredTask, idx: number) => String(idx) + ':' + cov.taskTitle + ':' + cov.text)
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  private sessionProgress(todoId: string, agent: Record<string, Object>): string {
    const row = this.feed.openAgent(todoId, agent);
    if (!row) return '';
    const detail: string[] = [];
    const place = [this.machineLabel(row.machine), row.path].filter((value: string) => !!value).join(' · ');
    if (place) detail.push(place);
    if (row.detail) detail.push(row.detail);
    const plan = Wire.object(row.data(), 'plan');
    const total = Wire.number(plan, 'total'), done = Wire.number(plan, 'done');
    if (total > 0 && done >= 0) detail.push(tr('assistant_feed_progress') + ' ' + String(done) + '/' + String(total));
    return detail.join(' · ');
  }

  @Builder agentRow(todoId: string, agent: Record<string, Object>) {
    if (this.feed.openAgent(todoId, agent)) {
      ComposeListItemV2({ contentItemV2: new ContentItemV2({
        primaryText: this.agentTitle(todoId, agent),
        secondaryText: this.sessionProgress(todoId, agent) || Wire.text(agent, 'agent') || this.agentMachine(todoId, agent)
      }) }).onClick(() => this.openAgentSession(todoId, agent)).accessibilityText(tr('assistant_feed_open_agent'))
    }
  }

  @Builder taskMark(entry: TaskTrayRow) {
    Stack({alignContent:Alignment.Center}) {
      if (entry.kind==='message') {
        SymbolGlyph(Wire.text(Wire.object(entry.data,'body'),'source')==='mail' ? $r('sys.symbol.envelope') : Symbols.persona)
          .fontSize(Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab)).fontColor([Colors.link])
      } else {
        Circle().width(9).height(9).fill(this.trayColor(entry.bucket))
      }
    }.width(14).accessibilityLevel('no')
  }

  @Builder trayDecisionMenu(todo: Record<string, Object>, actions: DecisionCardActions) {
    Menu() {
      if (actions.later || actions.dismiss) {
        MenuItemGroup({ header: tr('card_action_put_it_aside') }) {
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
      if (!actions.isBlockedRound && !this.blockedChoiceFor(todo) &&
        (actions.askInMain || this.todoFixedResponses(todo).length > 0)) {
        MenuItemGroup({ header: tr('card_action_answer_another_way') }) {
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
    }
  }

  private decisionAskText(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    return Wire.text(ask, 'verdict') || Wire.text(ask, 'question') || Wire.text(ask, 'headline');
  }

  private decisionSourceText(todo: Record<string, Object>): string {
    const ask = Wire.object(todo, 'ask');
    const from = Wire.object(ask, 'from');
    return Wire.text(from, 'message');
  }

  private decisionProseText(todo: Record<string, Object>, rawText: string): string {
    return parseDecisionProse(rawText, this.decisionSourceText(todo)).text;
  }

  private decisionInlineImagePaths(todo: Record<string, Object>): string[] {
    const ask = Wire.object(todo, 'ask');
    const combined = [
      this.decisionAskText(todo),
      Wire.text(ask, 'detail'),
      Wire.text(ask, 'background'),
      this.decisionSourceText(todo)
    ].filter((part: string) => part.length > 0).join('\n');
    return parseDecisionProse(combined, this.decisionSourceText(todo)).imagePaths as string[];
  }

  private visualScreenshotsFor(todoId: string, todo: Record<string, Object>): VisualEvidenceScreenshot[] {
    const ask = Wire.object(todo, 'ask');
    return extractVisualEvidenceScreenshots(ask, todoId, tr('w42b2_image_label'));
  }

  private visualShotCacheKey(todoId: string, shot: VisualEvidenceScreenshot): string {
    const attempt = this.decisionImageAttempt['vs:' + todoId + ':' + shot.imageUrl] || 0;
    return 'vs:' + todoId + ':' + shot.imageUrl + '#' + String(attempt);
  }

  private visualShotPixel(todoId: string, shot: VisualEvidenceScreenshot): image.PixelMap | undefined {
    return this.decisionImagePixels[this.visualShotCacheKey(todoId, shot)];
  }

  private visualShotFailed(todoId: string, shot: VisualEvidenceScreenshot): boolean {
    if (!shot.imageUrl || shot.previewUrl) return false;
    return Boolean(this.decisionImageFailed[this.visualShotCacheKey(todoId, shot)]);
  }

  private inlineImageCacheKey(todoId: string, machineId: string, filePath: string): string {
    const attemptKey = 'in:' + todoId + ':' + machineId + ':' + filePath;
    const attempt = this.decisionImageAttempt[attemptKey] || 0;
    return attemptKey + '#' + String(attempt);
  }

  private inlineImagePixel(todoId: string, machineId: string, filePath: string): image.PixelMap | undefined {
    return this.decisionImagePixels[this.inlineImageCacheKey(todoId, machineId, filePath)];
  }

  private inlineImageFailed(todoId: string, machineId: string, filePath: string): boolean {
    return Boolean(this.decisionImageFailed[this.inlineImageCacheKey(todoId, machineId, filePath)]);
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

  @Builder decisionVisualEvidenceSection(todoId: string, todo: Record<string, Object>) {
    if (this.visualScreenshotsFor(todoId, todo).length > 0) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('w42b2_images_section').replace('{count}', String(this.visualScreenshotsFor(todoId, todo).length)))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .width('100%')
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Start,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
        }) {
          ForEach(this.visualScreenshotsFor(todoId, todo), (shot: VisualEvidenceScreenshot) => {
            Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
              Column({ space: Tokens.fine }) {
                if (this.visualShotPixel(todoId, shot)) {
                  Image(this.visualShotPixel(todoId, shot)!)
                    .width(152)
                    .height(96)
                    .objectFit(ImageFit.Contain)
                    .borderRadius(Tokens.radiusControl)
                    .backgroundColor(Colors.subtle)
                } else if (shot.previewUrl) {
                  Image(shot.previewUrl)
                    .width(152)
                    .height(96)
                    .objectFit(ImageFit.Contain)
                    .borderRadius(Tokens.radiusControl)
                    .backgroundColor(Colors.subtle)
                } else if (this.visualShotFailed(todoId, shot)) {
                  Row({ space: Tokens.spaceXs }) {
                    SymbolGlyph(IconActions.symbol('retry')).fontSize('14vp').fontColor([Colors.link])
                    Text(tr('w42b2_image_retry'))
                      .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.link)
                  }
                  .width(152)
                  .height(96)
                  .justifyContent(FlexAlign.Center)
                  .backgroundColor(Colors.subtle)
                  .borderRadius(Tokens.radiusControl)
                } else if (shot.hasFetchableImage) {
                  Column() {
                    LoadingProgress().width(20).height(20).color(Colors.activity)
                  }
                  .width(152)
                  .height(96)
                  .justifyContent(FlexAlign.Center)
                  .backgroundColor(Colors.subtle)
                  .borderRadius(Tokens.radiusControl)
                }
                Text(shot.label)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .width(152)
                if (shot.caption) {
                  Text(shot.caption)
                    .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontColor(Colors.secondary)
                    .maxLines(2)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .width(152)
                }
              }.alignItems(HorizontalAlign.Start)
            }
            .padding(0)
            .backgroundColor(Color.Transparent)
            .constraintSize({ minHeight: Tokens.touch })
            .accessibilityText(tr('w42b2_image_open').replace('{name}', shot.label))
            .onClick(() => {
              if (this.visualShotFailed(todoId, shot)) {
                this.retryDecisionImage('vs:' + todoId + ':' + shot.imageUrl);
                this.ensureVisualShotLoaded(todoId, shot);
                return;
              }
              this.openEnlargedDecisionImage(
                shot.label,
                shot.caption,
                this.visualShotCacheKey(todoId, shot),
                shot.previewUrl
              );
            })
            .id('tray.decision.visual.' + todoId + '.' + shot.id)
          }, (shot: VisualEvidenceScreenshot) => todoId + ':' + shot.id + ':' + shot.imageUrl + ':' + shot.previewUrl)
        }.width('100%')
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .onAppear(() => this.prefetchDecisionImages(todo))
      .id('tray.decision.visual_evidence.' + todoId)
    }
  }

  @Builder decisionInlineImagesSection(todoId: string, todo: Record<string, Object>) {
    if (this.decisionMachineId(todo) && this.decisionInlineImagePaths(todo).length > 0) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Start,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
      }) {
        ForEach(this.decisionInlineImagePaths(todo), (filePath: string, idx: number) => {
          Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
            if (this.inlineImagePixel(todoId, this.decisionMachineId(todo), filePath)) {
              Image(this.inlineImagePixel(todoId, this.decisionMachineId(todo), filePath)!)
                .constraintSize({ maxWidth: '100%', maxHeight: 160 })
                .objectFit(ImageFit.Contain)
                .borderRadius(Tokens.radiusControl)
            } else if (this.inlineImageFailed(todoId, this.decisionMachineId(todo), filePath)) {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph(IconActions.symbol('retry')).fontSize('14vp').fontColor([Colors.link])
                Text(tr('w42b2_image_retry') + ' · ' + fileBaseName(filePath))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.link)
              }
              .padding(Tokens.spaceS)
              .backgroundColor(Colors.subtle)
              .borderRadius(Tokens.radiusControl)
            } else {
              Row({ space: Tokens.spaceXs }) {
                LoadingProgress().width(16).height(16).color(Colors.activity)
                Text(fileBaseName(filePath))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
              .padding(Tokens.spaceS)
              .backgroundColor(Colors.subtle)
              .borderRadius(Tokens.radiusControl)
            }
          }
          .padding(0)
          .backgroundColor(Color.Transparent)
          .constraintSize({ minHeight: Tokens.touch })
          .accessibilityText(tr('w42b2_image_open').replace('{name}', fileBaseName(filePath)))
          .onClick(() => {
            const mid = this.decisionMachineId(todo);
            if (this.inlineImageFailed(todoId, mid, filePath)) {
              this.retryDecisionImage('in:' + todoId + ':' + mid + ':' + filePath);
              this.ensureInlineImageLoaded(todoId, mid, filePath);
              return;
            }
            this.openEnlargedDecisionImage(
              fileBaseName(filePath),
              '',
              this.inlineImageCacheKey(todoId, mid, filePath),
              ''
            );
          })
          .id('tray.decision.inline_img.' + todoId + '.' + String(idx))
        }, (filePath: string, idx: number) => String(idx) + ':' + filePath)
      }.width('100%').onAppear(() => this.prefetchDecisionImages(todo))
    }
  }

  @Builder trayProgressStepsBody(entry: TaskTrayRow, steps: RowStepsModel) {
    Column({ space: Tokens.spaceXxs }) {
      ForEach(this.stepsSubtasks(steps), (sub: RowStepsSubtask) => {
        Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
          Row({ space: Tokens.spaceS }) {
            if (sub.state === 'done') {
              SymbolGlyph($r('sys.symbol.checkmark_circle_fill'))
                .fontSize('14vp')
                .fontColor([Colors.positive])
                .accessibilityLevel('no')
            } else {
              Circle()
                .width(7)
                .height(7)
                .fill(sub.state === 'needs_you' ? Colors.needsMark : sub.state === 'failed' ? Colors.danger : Colors.workingMark)
                .accessibilityLevel('no')
            }
            Text(sub.title)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(sub.state === 'done' ? Colors.secondary : Colors.ink)
              .decoration({ type: sub.state === 'done' ? TextDecorationType.LineThrough : TextDecorationType.None })
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
            Text(this.subtaskStateLabel(sub.state))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          }
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
        }
        .width('100%')
        .padding({ left: 22, right: 12 })
        .backgroundColor(Color.Transparent)
        .accessibilityText(
          tr('w42b2_open_subtask_a11y')
            .replace('{title}', sub.title)
            .replace('{state}', this.subtaskStateLabel(sub.state))
        )
        .onClick(() => {
          Haptics.tap();
          this.openSubtaskById(sub.id);
        })
        .id('action-tray.step.' + sub.id)
      }, (sub: RowStepsSubtask) => sub.id + ':' + sub.state + ':' + sub.title)

      ForEach(this.stepsChecklist(steps), (item: RowStepsChecklistItem, idx: number) => {
        Row({ space: Tokens.spaceS }) {
          if (item.status === 'done') {
            SymbolGlyph($r('sys.symbol.checkmark_circle_fill'))
              .fontSize('14vp')
              .fontColor([Colors.positive])
              .accessibilityLevel('no')
          } else if (item.status === 'failed') {
            SymbolGlyph($r('sys.symbol.exclamationmark_circle_fill'))
              .fontSize('14vp')
              .fontColor([Colors.danger])
              .accessibilityLevel('no')
          } else {
            Circle()
              .width(7)
              .height(7)
              .fill(item.status === 'in_progress' ? Colors.workingMark : Colors.tertiary)
              .accessibilityLevel('no')
          }
          Text(item.text)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(
              item.status === 'failed'
                ? Colors.danger
                : item.status === 'in_progress'
                  ? Colors.ink
                  : Colors.secondary
            )
            .decoration({
              type: (item.status === 'done' || item.status === 'skipped')
                ? TextDecorationType.LineThrough
                : TextDecorationType.None
            })
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (item.status === 'failed' || item.status === 'skipped') {
            Text(this.checklistStatusWord(item.status))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          }
        }
        .width('100%')
        .padding({ left: 22, right: 12, top: 4, bottom: 4 })
        .accessibilityGroup(true)
        .accessibilityText(item.text + ' · ' + this.checklistStatusWord(item.status))
        .id('action-tray.plan-step.' + entry.id + '.' + String(idx))
      }, (item: RowStepsChecklistItem, idx: number) => String(idx) + ':' + item.status + ':' + item.text)

      if (steps.original) {
        Row({ space: Tokens.spaceXs }) {
          Text(tr('w42b2_row_original'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.tertiary)
          Text(steps.original)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }
        .width('100%')
        .padding({ left: 34, right: 12, top: 4, bottom: 4 })
        .accessibilityGroup(true)
        .id('action-tray.original.' + entry.id)
      }

      if (entry.resource) {
        Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
          Row({ space: Tokens.spaceXxs }) {
            Text(tr('card_action_open_task'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
            DisclosureChevron({ open: false, tint: Colors.secondary, chevronSize: '11vp' })
          }
        }
        .constraintSize({ minHeight: Tokens.touch })
        .padding({ left: 34, right: 12 })
        .backgroundColor(Color.Transparent)
        .accessibilityText(tr('card_action_open_task') + ' ' + entry.title)
        .onClick(() => {
          this.trayOpen = false;
          this.onOpenTodo(entry.resource!);
        })
        .id('action-tray.open-task.' + entry.id)
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding({ top: 2, bottom: 8 })
    .id('action-tray.row-steps.' + entry.id)
  }

  @Builder enlargedImageSheetBuilder() {
    Column({ space: 0 }) {
      Row({ space: Tokens.spaceS }) {
        Text(this.enlargedImageTitle || tr('image'))
          .fontSize(Tokens.typeSize('navTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .layoutWeight(1)
        Button(tr('close'), { type: ButtonType.Capsule })
          .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .constraintSize({ minHeight: Tokens.touch })
          .onClick(() => { this.enlargedImageOpen = false; })
          .id('tray.decision.image_viewer.close')
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceS })

      if (this.enlargedImageCaption) {
        Text(this.enlargedImageCaption)
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.spaceS })
      }

      Column() {
        if (this.enlargedImageKey && this.decisionImagePixels[this.enlargedImageKey]) {
          Image(this.decisionImagePixels[this.enlargedImageKey]!)
            .width('100%')
            .height('100%')
            .objectFit(ImageFit.Contain)
        } else if (this.enlargedImageUrl) {
          Image(this.enlargedImageUrl)
            .width('100%')
            .height('100%')
            .objectFit(ImageFit.Contain)
        }
      }
      .width('100%')
      .layoutWeight(1)
      .padding(Tokens.page)
      .backgroundColor(Colors.canvas)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('tray.decision.image_viewer')
  }

  @Builder trayTodoDecisionBody(entry: TaskTrayRow, todo: Record<string, Object>) {
    Column({ space: Tokens.spaceS }) {
      if (this.feed.isDecisionPutAside(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          justifyContent: FlexAlign.SpaceBetween,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          Text(tr('card_action_later'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          Button(tr('card_action_undo'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.secondaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .onClick(() => {
              this.feed.restoreDecisionAsideLater(Wire.text(todo, 'id'), Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
            })
            .id('tray.decision.restore.' + entry.id)
        }.width('100%')
      } else if (this.decisionReceipt(todo) === 'pending') {
        Text(tr('card_action_recorded_pending'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .width('100%')
          .id('tray.decision.pending.' + entry.id)
      } else if (this.decisionReceipt(todo) === 'recorded') {
        Text(tr('card_action_recorded_supervisor'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('tray.decision.outcome.' + entry.id)
      } else if (this.decisionReceipt(todo) === 'done') {
        Text(tr('card_action_answer_recorded'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('tray.decision.outcome.' + entry.id)
      } else {
        if (this.decisionAskText(todo)) {
          Text(this.decisionProseText(todo, this.decisionAskText(todo)))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor(Colors.ink)
            .maxLines(shouldClampDecisionText(this.decisionProseText(todo, this.decisionAskText(todo)), false) ? 30 : 200)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .id('tray.decision.question.' + entry.id)
        }
        if (Wire.text(Wire.object(todo, 'ask'), 'detail')) {
          Text(this.decisionProseText(todo, Wire.text(Wire.object(todo, 'ask'), 'detail')))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale, this.environment.isCompactSlab))
            .fontColor(Colors.secondary)
            .maxLines(shouldClampDecisionText(this.decisionProseText(todo, Wire.text(Wire.object(todo, 'ask'), 'detail')), false) ? 30 : 200)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .id('tray.decision.detail.' + entry.id)
        }
        if (Wire.text(Wire.object(todo, 'ask'), 'follow_up')) {
          Text(this.decisionProseText(todo, Wire.text(Wire.object(todo, 'ask'), 'follow_up')))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
            .padding(Tokens.spaceS)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .id('tray.decision.follow_up.' + entry.id)
        }
        this.decisionVisualEvidenceSection(entry.id, todo)
        this.decisionInlineImagesSection(entry.id, todo)
        if (!this.blockedChoiceFor(todo) && this.feed.decisionBlocker(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
          Column({ space: Tokens.spaceXxs }) {
            Text(tr('w42b2_recorded_refused_short'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needs)
              .width('100%')
          }
          .width('100%')
          .padding(Tokens.spaceS)
          .backgroundColor(Colors.needsWash)
          .borderRadius(Tokens.radiusControl)
          .id('tray.decision.blocker.' + entry.id)
        }
        if (this.blockedChoiceFor(todo)) {
          Column({ space: Tokens.spaceXs }) {
            Column({ space: Tokens.spaceXxs }) {
              Text(tr('w42b2_ask_blocked_kept').replace('{option}', this.blockedChoiceFor(todo)))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.needs)
                .width('100%')
              if (this.feed.decisionBlocker(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))?.dialog) {
                Text(this.feed.decisionBlocker(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))!.dialog)
                  .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontColor(Colors.needs)
                  .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.spaceS)
            .backgroundColor(Colors.needsWash)
            .borderRadius(Tokens.radiusControl)
            .id('tray.decision.blocked_banner.' + entry.id)
            Text(tr('w42b2_dismiss_blocked_detail').replace('{option}', this.blockedChoiceFor(todo)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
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
              Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.secondary) }
                .attributeModifier(ButtonStyles.chrome)
                .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
                .accessibilityText(tr('more'))
                .bindMenu(this.trayDecisionMenu(todo, this.decisionActionsFor(todo, true)))
                .id('tray.decision.more.' + entry.id)
            }.width('100%')
          }.width('100%').alignItems(HorizontalAlign.Start)
        } else {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            ForEach(this.todoDecisionOptions(todo), (opt: Record<string, Object>, idx: number) => {
              Button(
                this.feed.isDecisionArmed(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')), idx)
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
                  const roundKey = this.feed.decisionRoundKey(entry.id, Wire.text(ask, 'asked_at'));
                  const exec = this.optionExecChoice(opt);
                  if (this.feed.armDecisionOption(roundKey, idx)) {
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
              Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.secondary) }
                .attributeModifier(ButtonStyles.chrome)
                .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
                .accessibilityText(tr('more'))
                .bindMenu(this.trayDecisionMenu(todo, this.decisionActionsFor(todo, true)))
                .id('tray.decision.more.' + entry.id)
            }
          }.width('100%')

          if (this.decisionActionsFor(todo, true).writeOther &&
            this.feed.isDecisionReplyOpen(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
            Column({ space: Tokens.spaceXs }) {
              TextInput({
                text: this.feed.decisionReplyDraft(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))),
                placeholder: tr('card_action_reply_placeholder')
              })
                .width('100%')
                .constraintSize({ minHeight: Tokens.touch })
                .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .backgroundColor(Colors.subtle)
                .borderRadius(Tokens.radiusControl)
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .enabled(this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'sending')
                .onFocus(() => this.setWaveTrayInputFocus(true))
                .onBlur(() => this.setWaveTrayInputFocus(false))
                .onChange((val: string) => {
                  const key = this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
                  this.feed.setDecisionReplyDraft(key, val);
                })
                .id('tray.decision.reply_input.' + entry.id)

              if (this.feed.decisionReplyState(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'unsure') {
                Text(tr('card_action_reply_unsure'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.needsMark)
                  .width('100%')
                  .id('tray.decision.reply_unsure.' + entry.id)
              } else if (this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
                Text(
                  this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'card_action_recorded_refused'
                    ? tr('card_action_recorded_refused')
                    : this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))
                )
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(
                    this.feed.decisionReplyError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'card_action_recorded_refused'
                      ? Colors.secondary
                      : Colors.danger
                  )
                  .width('100%')
              }

              Flex({
                wrap: FlexWrap.Wrap,
                justifyContent: FlexAlign.End,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
              }) {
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
              }.width('100%')
            }.width('100%').alignItems(HorizontalAlign.Start)
          }
        }
        if (this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
          Text(this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  private todoAcceptanceRecheckHeadline(todo: Record<string, Object>): string {
    const recheck = parseAcceptanceRecheck(todo);
    if (!recheck) return tr('brief_row_recheck_loading');
    return tr('brief_row_recheck_returned').replace('{reason}', tr(acceptanceRecheckReasonKey(recheck.reason)));
  }

  private todoAcceptanceRecheckWaiting(entry: TaskTrayRow, todo: Record<string, Object>): boolean {
    if (parseAcceptanceRecheck(todo)) return true;
    const key = this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
    return this.feed.decisionOutcome(key) === 'recheck_waiting';
  }

  @Builder trayTodoVerifyBody(entry: TaskTrayRow, todo: Record<string, Object>) {
    Column({ space: Tokens.spaceS }) {
      if (this.todoAcceptanceRecheckWaiting(entry, todo)) {
        Column({ space: Tokens.spaceXs }) {
          Text(this.todoAcceptanceRecheckHeadline(todo))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .width('100%')
          if (parseAcceptanceRecheck(todo)) {
            Text(tr(acceptanceRecheckDetailKey(parseAcceptanceRecheck(todo)!.queued)))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
        }
        .width('100%')
        .padding(Tokens.spaceS)
        .backgroundColor(Colors.subtle)
        .borderRadius(Tokens.radiusControl)
        .id('tray.verify.recheck.' + entry.id)
      }
      if (this.todoVerifyRow(todo)['verdict']) {
        Text(foldCardText(Wire.text(this.todoVerifyRow(todo), 'verdict'), { maxLines: 3 }).text)
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .maxLines(3)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('tray.verify.summary.' + entry.id)
      }
      if (extractBriefRowDeliverables(this.todoVerifyRow(todo), entry.id).length > 0) {
        CardLinksView({
          links: extractBriefRowDeliverables(this.todoVerifyRow(todo), entry.id),
          todoId: entry.id,
          idPrefix: 'tray.verify.link.' + entry.id,
          compact: true,
          onLink: (address: string) => this.onLink(address)
        })
      }
      if (['returned', 'pending', 'already'].includes(
        this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))
      )) {
        Text(tr(
          this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'pending'
            ? 'card_action_verify_returned_delivering'
            : this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'already'
              ? 'brief_row_already'
              : 'card_action_verify_returned'
        ))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else if (this.feed.isVerifyReturnOpen(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
        Column({ space: Tokens.spaceXs }) {
          if (this.todoReturnCriteria(todo).length > 1) {
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              ForEach(this.todoReturnCriteria(todo), (opt: Record<string, string>) => {
                Button(opt['criterion'], { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.touch })
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .backgroundColor(
                    this.feed.selectedVerifyReturnCriterion(
                      this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')),
                      this.todoReturnCriteria(todo)[0]['criterion']
                    ) === opt['criterion']
                      ? Colors.action
                      : Colors.control
                  )
                  .fontColor(
                    this.feed.selectedVerifyReturnCriterion(
                      this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')),
                      this.todoReturnCriteria(todo)[0]['criterion']
                    ) === opt['criterion']
                      ? Colors.onAction
                      : Colors.ink
                  )
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .accessibilityText(opt['criterion'])
                  .enabled(this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
                  .onClick(() => {
                    const key = this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
                    this.feed.selectVerifyReturnCriterion(key, opt['criterion']);
                  })
                  .id('tray.verify.criterion.' + entry.id + '.' + opt['criterion'])
              }, (opt: Record<string, string>, idx: number) => String(idx) + ':' + (opt['criterion'] || ''))
            }.width('100%')
          }
          TextArea({
            text: this.feed.verifyReturnDraft(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))),
            placeholder: tr('card_action_verify_return_placeholder')
          })
            .width('100%')
            .constraintSize({ minHeight: 68 })
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .padding(Tokens.spaceS)
            .enabled(this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy')
            .onFocus(() => this.setWaveTrayInputFocus(true))
            .onBlur(() => this.setWaveTrayInputFocus(false))
            .onChange((v: string) => {
              const key = this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'));
              this.feed.setVerifyReturnDraft(key, v);
            })
            .id('tray.verify.return_input.' + entry.id)
          if (this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'stale') {
            Text(tr('card_action_verify_stale'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needsMark)
              .width('100%')
          } else if (this.feed.verifyReturnState(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'failed') {
            Text(
              this.feed.verifyReturnError(this.feed.verifyReturnKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) ||
              tr('failed')
            )
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
              .width('100%')
          }
          Flex({
            wrap: FlexWrap.Wrap,
            justifyContent: FlexAlign.End,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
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
                const criteria = this.todoReturnCriteria(todo);
                const selectedName = this.feed.selectedVerifyReturnCriterion(key, criteria.length > 0 ? criteria[0]['criterion'] : '');
                const picked = criteria.find((c: Record<string, string>) => c['criterion'] === selectedName) || (criteria.length > 0 ? criteria[0] : undefined);
                void this.feed.submitVerifyReturn(
                  entry.id,
                  askAt,
                  picked ? picked['criterion'] : '',
                  picked ? picked['revision'] : '',
                  Wire.text(todo, 'origin') || this.feed.conversationId,
                  this.feed.verifyReturnDraft(key),
                  tr('card_action_verify_returned')
                );
              })
              .id('tray.verify.return_submit.' + entry.id)
          }.width('100%')
        }.width('100%').alignItems(HorizontalAlign.Start)
      } else if (this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'pending') {
        Text(tr('card_action_recorded_pending'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else if (this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) === 'recorded') {
        Text(tr('card_action_recorded_supervisor'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else if (['accepted', 'handled', 'already_handled'].includes(
        this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))
      )) {
        Text(tr('card_action_answer_recorded'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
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
              const criteria = this.todoReturnCriteria(todo);
              this.feed.openVerifyReturn(key, criteria.length > 0 ? criteria[0]['criterion'] : '');
            })
            .id('tray.verify.return.' + entry.id)
          if (!askHasExecutionOffer(Wire.object(todo, 'ask'))) Button(tr('card_action_verify_pass'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primaryFor(this.environment.isCompactSlab))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .accessibilityText(tr('card_action_verify_pass') + ' ' + entry.title)
            .enabled(
              !this.todoAcceptanceRecheckWaiting(entry, todo) &&
              this.feed.decisionOutcome(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))) !== 'busy'
            )
            .onClick(() => {
              const ask = Wire.object(todo, 'ask');
              void this.feed.answerTodoDecision(entry.id, Wire.text(ask, 'asked_at'), '');
            })
            .id('tray.verify.pass.' + entry.id)
        }.width('100%')
        if (this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at')))) {
          Text(this.feed.decisionError(this.feed.decisionRoundKey(entry.id, Wire.text(Wire.object(todo, 'ask'), 'asked_at'))))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder trayTodoExpanded(entry: TaskTrayRow) {
    Column({ space: Tokens.spaceS }) {
      if (entry.status === 'failed' && entry.resource) {
        TaskTrayStartActions({
          model: this.model,
          feed: this.feed,
          row: entry.resource!,
          visible: (): boolean => this.trayOpen && this.active && this.trayScope() === this.trayOwner
        })
      }
      if (this.todoIsDecisionInteractive(entry.data)) {
        this.trayTodoDecisionBody(entry, entry.data)
      } else if (this.todoIsUserCheck(entry.data)) {
        this.trayTodoVerifyBody(entry, entry.data)
      } else if (entry.note && entry.note !== this.rowNote(entry)) {
        Text(entry.note)
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
      if (this.todoHasNeedsUserDecision(entry.data) && supportsSecondOpinion(this.model.features)) {
        SecondOpinionPanel({
          model: this.model,
          kind: 'decision',
          todoId: entry.id,
          decisionTitle: entry.title || Wire.text(entry.data, 'title'),
          decisionAsk: Wire.object(entry.data, 'ask'),
          askedAt: Wire.text(Wire.object(entry.data, 'ask'), 'asked_at'),
          currentHash: this.decisionHashFor(
            entry.id,
            entry.title || Wire.text(entry.data, 'title'),
            Wire.object(entry.data, 'ask'),
            Wire.text(Wire.object(entry.data, 'ask'), 'asked_at')
          ),
          manager: Wire.text(entry.data, 'manager') || this.feed.owner,
          readOnly: !this.active || !this.model.canApprove(),
          idPrefix: 'assistant.tray.second_opinion.' + entry.id
        })
      }
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
      }) {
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
      }.width('100%')
    }
    .width('100%')
    .padding({ left: 34, right: 12, top: 4, bottom: 10 })
    .alignItems(HorizontalAlign.Start)
    .id('action-tray.todo-expanded.' + entry.id)
  }

  @Builder taskRow(entry: TaskTrayRow) {
    Column() {
      Button({type:ButtonType.Normal}) {
        Row({space:8}) {
          this.taskMark(entry)
          Column({space:2}) {
            Row({space:8}) {
              Text(entry.title || this.rowState(entry))
                .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontColor(Colors.ink)
                .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
              Text(this.trayDetail(entry))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(this.trayColor(entry.bucket)).maxLines(1)
            }.width('100%')
            if (this.rowNote(entry)) Text(this.rowNote(entry))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).textAlign(TextAlign.Start).width('100%').maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
            if (this.needsTimeInfo(entry).text) {
              Text(this.needsTimeInfo(entry).text)
                .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(this.needsTimeTint(this.needsTimeInfo(entry).tone))
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
                .id('chat.tasks.time.' + entry.kind + '.' + entry.id)
            }
          }.alignItems(HorizontalAlign.Start).layoutWeight(1)
          if (this.isTrayRowExpandableInPlace(entry)) {
            DisclosureChevron({
              open: this.expandedEntry === entry.key(),
              tint: Colors.tertiary,
              chevronSize: '12vp'
            })
          } else {
            SymbolGlyph(Symbols.expand).fontSize('11vp').fontColor([Colors.tertiary]).accessibilityLevel('no')
          }
        }.width('100%').padding({left:12,right:12,top:7,bottom:7}).constraintSize({minHeight:this.rowNote(entry) ? 54 : 40})
      }.width('100%').padding(0).backgroundColor(Color.Transparent)
        .id('chat.tasks.'+entry.kind+'.'+entry.id).accessibilityText([entry.title,this.trayDetail(entry),this.rowNote(entry)].filter((v:string) => !!v).join('、'))
        .onClick(() => { Haptics.tap(); this.activateTray(entry); })
      if (this.expandedEntry === entry.key() && entry.kind === 'todo' && (entry.bucket === 'needs' || entry.bucket === 'verify')) this.trayTodoExpanded(entry)
      if (this.expandedEntry === entry.key() && entry.kind === 'todo' && entry.bucket === 'progress' && this.rowStepsFor(entry)?.opens) this.trayProgressStepsBody(entry, this.rowStepsFor(entry)!)
      if (this.expandedEntry===entry.key() && entry.kind==='message') this.message(entry.data)
      if (this.expandedEntry===entry.key() && entry.kind==='plan') this.planCard(entry.data,this.pinnedTrayPlan?.id===entry.id)
    }.width('100%').alignItems(HorizontalAlign.Start)
      .onAreaChange((_before:Area,area:Area) => this.alignOpenedTrayPlan(entry,area))
  }

  @Builder boardMark(row:TaskTrayRow) {
    Stack({alignContent:Alignment.Center}) {
      if (row.bucket==='failed' || row.bucket==='done' || row.bucket==='unread') {
        SymbolGlyph(row.bucket==='failed' ? $r('sys.symbol.exclamationmark_circle_fill') : $r('sys.symbol.checkmark_circle_fill'))
          .fontSize('13vp').fontColor([row.bucket==='failed' ? Colors.danger : row.bucket==='done' ? Colors.secondary : Colors.positive])
      } else {
        Circle().width(9).height(9).fill(row.bucket==='needs' ? Colors.needsMark : row.bucket==='working' ? Colors.workingMark : Colors.tertiary)
      }
    }.width(16).accessibilityLevel('no')
  }

  private boardBucketsOrder(): string[] {
    if (this.boardBucketFilter === 'progress' && this.boardRows.some((row: TaskTrayRow) => row.bucket === 'working')) {
      return ['working'];
    }
    return ['needs', 'working', 'unread', 'followup', 'done', 'failed'];
  }

  @Builder taskBoard() {
    Column() {
      Row().width(36).height(5).borderRadius(Tokens.radiusCapsule).backgroundColor(Colors.tertiary).margin({top:5,bottom:6}).accessibilityLevel('no')
      Stack({alignContent:Alignment.Center}) {
        Text(tr('task'))
          .fontSize(Tokens.typeSize('navTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('navTitle'))
          .maxFontScale(Tokens.typeMaxScale('navTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
        Row() {
          Button({type:ButtonType.Circle}) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('16vp').fontColor([Colors.ink]) }
            .width(36).height(36).responseRegion(ButtonStyles.touchRegion(36)).backgroundColor(Colors.sheetControl).accessibilityText(tr('close')).onClick(() => this.boardOpen=false).id('tasks-board-close')
          Blank()
        }.width('100%')
      }.width('100%').constraintSize({minHeight:56}).padding({left:20,right:20,top:8,bottom:8})
      if (!this.boardRows.length) {
        Blank()
        Text(tr('tray_empty_tasks'))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink)
        Text(tr('tray_empty_tasks_detail'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).textAlign(TextAlign.Center).padding(12)
        Blank()
      } else {
        Scroll() {
          Column({space:18}) {
            ForEach(this.boardBucketsOrder(),(bucket:string) => {
              if (this.boardRows.some((row:TaskTrayRow) => row.bucket===bucket)) {
                Column() {
                  Text(this.boardSectionTitle(bucket)+' · '+this.boardRows.filter((row:TaskTrayRow) => row.bucket===bucket).length)
                    .fontSize(Tokens.typeSize('sectionHeader', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('sectionHeader'))
                    .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontWeight(FontWeight.Medium).fontColor(Colors.secondary)
                    .padding({left:20,top:12,bottom:10}).constraintSize({minHeight:40}).id('tasks-board.section.'+bucket)
                  Column() {
                    ForEach(this.boardRows.filter((row:TaskTrayRow) => row.bucket===bucket),(row:TaskTrayRow,index:number) => {
                      if (index>0) Divider().strokeWidth(0.5).color(Colors.divider).margin({left:48})
                      Button({type:ButtonType.Normal}) {
                        Row({space:12}) {
                          this.boardMark(row)
                          Column({space:2}) {
                            Text(row.title).fontColor(Colors.ink)
                              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('bodyUi'))
                              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                              .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                            Row({space:5}) {
                              if (row.kind==='agent') SymbolGlyph(Symbols.agents).fontSize('13vp').fontColor([Colors.secondary])
                              Text(row.note).fontColor(Colors.secondary)
                                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                                .minFontScale(Tokens.typeMinScale('caption'))
                                .maxFontScale(Tokens.typeMaxScale('caption'))
                                .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
                            }.constraintSize({minHeight:14})
                            if (this.needsTimeInfo(row).text) {
                              Text(this.needsTimeInfo(row).text)
                                .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
                                .minFontScale(Tokens.typeMinScale('label'))
                                .maxFontScale(Tokens.typeMaxScale('label'))
                                .fontFeature(Tokens.tabularNumerals)
                                .fontColor(this.needsTimeTint(this.needsTimeInfo(row).tone))
                                .maxLines(1)
                                .textOverflow({ overflow: TextOverflow.Ellipsis })
                            }
                          }.alignItems(HorizontalAlign.Start).layoutWeight(1)
                          SymbolGlyph(Symbols.expand).fontSize('11vp').fontColor([Colors.tertiary])
                        }.width('100%').padding({left:20,right:20,top:14,bottom:14}).constraintSize({minHeight:row.note ? 67.5 : 66})
                      }.width('100%').padding(0).backgroundColor(Color.Transparent).onClick(() => this.openBoardRow(row)).id('tasks-board.'+row.kind+'.'+row.id)
                    },(row:TaskTrayRow,index:number) => String(index) + ':' + row.key() + ':' + row.title + ':' + row.note + ':' + row.status)
                  }.width('100%').backgroundColor(Colors.sheetCard).borderRadius(Tokens.radiusCard).clip(true)
                }.width('100%').alignItems(HorizontalAlign.Start)
              }
            },(bucket:string) => bucket)
          }.width('100%').padding({left:16,right:16,bottom:24})
        }.layoutWeight(1).width('100%').align(Alignment.Top)
      }
    }.width('100%').height('100%').backgroundColor(Colors.sheetBackground).id('tasks-board')
  }

  @Builder pinnedPlanActions(entry:TaskTrayRow, owner:string) {
    Column() {
      Divider().strokeWidth(Tokens.hairline).color(Colors.divider).padding({left:12,right:12})
      if (this.trayPlanAllBlocked(entry)) {
        Text(tr('perm_all_blocked'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
          .padding({ left: 16, right: 16, top: 6 })
      }
      Flex({wrap:FlexWrap.Wrap,alignItems:ItemAlign.Center,alignContent:FlexAlign.Center,space:{main:LengthMetrics.vp(8),cross:LengthMetrics.vp(8)}}) {
        Button(this.trayPlanStartLabel(entry))
          .attributeModifier(ButtonStyles.primary).flexGrow(1).flexShrink(0).id('tray.plan.start')
          .enabled(this.trayPlanCanStart(entry))
          .onClick(() => this.trayPlanAction(entry,owner,'start'))
        Row({space:8}) {
          Button(tr('tray_plan_edit')).attributeModifier(ButtonStyles.secondary).id('tray.plan.edit')
            .enabled(this.feed.planCanEdit(entry.id)).onClick(() => this.trayPlanAction(entry,owner,'edit'))
          Button(tr('tray_plan_dismiss')).attributeModifier(ButtonStyles.secondary).id('assistant.plan.dismiss')
            .enabled(this.feed.planCanDismiss(entry.id)).onClick(() => this.trayPlanAction(entry,owner,'dismiss'))
        }.flexShrink(0)
      }.width('100%').padding({left:16,right:16,top:8,bottom:8})
    }.width('100%').id('action-tray.plan-actions').onAreaChange((_before:Area,area:Area) => {
      const measured=Number(area.height);
      if (measured>0 && Math.abs(measured-this.planActionsHeight)>.5) this.planActionsHeight=measured;
    })
  }
  @Builder trayList() {
    Column() {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(4) }
      }) {
        Text(
          this.trayBucket === 'summary'
            ? summaryTrayHeaderText(
                summaryTrayTitle(this.summaryProgressView(), tr('summary_entry_title')),
                summaryEntryCount(this.summaryProgressView())
              )
            : this.trayTitleHasCount(this.trayBucket)
              ? tr('card_action_section_count')
                  .replace('{title}', this.trayLabel(this.trayBucket))
                  .replace('{count}', String(this.trayCount(this.trayBucket)))
              : this.trayLabel(this.trayBucket)
        )
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.secondary)
          .flexGrow(1)
          .flexShrink(1)
          .id('action-tray.title')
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
                .fontColor([Colors.tertiary])
                .accessibilityLevel('no')
            }
            .padding({ left: Tokens.spaceS, right: Tokens.spaceXs })
          }.constraintSize({ minWidth: Tokens.touch, minHeight: Tokens.touch }).padding(0).backgroundColor(Color.Transparent)
            .accessibilityText(tr('card_action_all_tasks'))
            .onClick(() => { this.trayOpen=false; this.boardOpen=true; }).id('action-tray.board')
        }
        Button({type:ButtonType.Circle}) { SymbolGlyph($r('sys.symbol.xmark')).fontSize('15vp').fontColor([Colors.secondary]) }
          .width(44).height(44).padding(0).backgroundColor(Color.Transparent).accessibilityText(tr('close')).onClick(() => this.trayOpen=false).id('action-tray.close')
      }.width('100%').padding({left:12}).constraintSize({minHeight:44})
      Scroll(this.trayScroller) {
        Column() {
          if (this.trayBucket === 'summary') {
            if (this.summaryProgressView()) {
              Column({ space: Tokens.spaceS }) {
                if (this.summaryProgressView()!.status) {
                  Text(this.summaryProgressView()!.status)
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .width('100%')
                    .padding({ left: 12, right: 12, top: 2 })
                    .id('action-tray.summary-status')
                }
                PinnedProgressActionStrip({
                  view: this.summaryProgressView()!,
                  onTriggerAction: (spec: ProgressCardActionSpec): void => {
                    void this.runProgressStripAction(this.summaryProgressView()!, spec);
                  }
                })
                AssistantViewCard({
                  model: this.model,
                  feed: this.feed,
                  item: summaryEnvelopeItem(this.summaryProgressView()!),
                  cardKey: this.summaryProgressView()!.id,
                  active: this.active && this.trayOpen && this.trayBucket === 'summary',
                  showTitle: false,
                  stripLeadingStatus: true,
                  onLink: (address: string): void => this.onLink(address),
                  onOpenResource: (address: string): void => this.openCardResource(address)
                })
              }
              .width('100%')
              .padding({ left: 8, right: 8, bottom: 8 })
              .alignItems(HorizontalAlign.Start)
              .id('action-tray.summary-card')
            } else {
              Text(tr('summary_empty'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .padding(16)
                .id('action-tray.empty')
            }
          } else {
            ForEach(this.visibleTrayRows(this.trayBucket),(row:TaskTrayRow) => {
              if (row.groupHeading) Text(this.trayGroupTitle(row.groupHeading))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium).fontColor(Colors.secondary).textAlign(TextAlign.Start)
                .padding({left:12,top:6,bottom:2}).width('100%').constraintSize({minHeight:24}).id('chat.tasks.group.'+row.groupHeading)
              this.taskRow(row)
            },(row:TaskTrayRow) => row.key() + ':' + row.title + ':' + row.status + ':' + row.note + ':' + row.groupHeading + ':' + String(row.agentCount) + ':' + String(row.waitingForOwner))
            if (!this.visibleTrayRows(this.trayBucket).length) Text(this.trayEmptyText(this.trayBucket))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).padding(16)
            if (this.feed.todoError) Text(tr(this.feed.todoError))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger)
          }
        }.width('100%').onAreaChange((_old:Area,area:Area) => {this.trayContentHeight=Number(area.height);})
      }.width('100%').height(this.trayHeight()).align(Alignment.TopStart).scrollBar(BarState.Auto).id('action-tray.rows')
      if (this.pinnedTrayPlan) this.pinnedPlanActions(this.pinnedTrayPlan!,this.trayOwner)
    }.width('100%').alignItems(HorizontalAlign.Start).padding({bottom:4}).margin({bottom:16})
      .backgroundColor(Colors.styleID === 'glass' ? Colors.glassSurface : Colors.surface)
      .backgroundBlurStyle(Colors.styleID === 'glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.environment.dark),radius:Tokens.radiusSheetCard})
      .borderRadius(Tokens.radiusSheetCard)
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
      .transition(Motion.slideFade(this.environment.reduceMotion, 8))
      .id('chat.tasks.tray')
  }

  private metric(points:number):number {
    return points*Math.min(67/51,Math.max(1,this.environment.fontScale));
  }
  private measuredMainPlanRoom():number {
    if (this.mainDockSpace<0 || this.shownDecisions[0]?.kind!=='plan') return 0;
    // The action strip sits below the card. Using its rendered bottom here made
    // its line limit follow the preceding layout when the outer scroll viewport resized.
    const below = this.actionBarHeight + Tokens.page + 2 * Tokens.fine;
    const free = Math.max(44,this.mainDockSpace-below-Tokens.gap-(Tokens.gap+1));
    if (this.dockRoom < 680) {
      if (this.environment && this.environment.fontScale >= 1.30) return free;
      return Math.min(free, Math.min(Math.round(this.dockRoom * 0.44), Math.max(180, free - 156)));
    }
    return Math.min(free,Math.max(this.dockRoom/2,free-72));
  }
  private dockHeightLimit():number {
    // The navigation bar sits outside this pane. Leave the other footer controls, list floor,
    // and a strip of conversation visible as the keyboard and the real window change size.
    const rest=Math.max(0,this.composerHeight)+this.actionBarHeight+20+Tokens.gap*3;
    const free=Math.max(44,this.dockRoom-rest-Tokens.gap-1);
    const compactCap = this.dockRoom < 680
      ? ((this.environment && this.environment.fontScale >= 1.30) ? free : Math.min(Math.round(this.dockRoom * 0.44), Math.max(180, free - 156)))
      : Math.max(this.dockRoom / 2, free - 72);
    const fallback=this.environment.keyboardHeightPx>0 ? free : Math.min(free,compactCap);
    if (this.environment.keyboardHeightPx>0) return fallback;
    if (deviceFeatures.boundTo(this.model) && deviceFeatures.voiceActive) return Math.min(free,Math.max(44,this.dockRoom/2));
    const tallest=this.tallestDock(), shortest=Math.min(150,tallest);
    if (this.dragCard===this.shownDecisions[0]?.id && this.dragHeight>=0) return Math.max(shortest,Math.min(tallest,this.dragHeight));
    const share=this.model.questionCardHeightShare;
    return share<0 ? this.measuredMainPlanRoom() || fallback : shortest+share*(tallest-shortest);
  }
  private tallestDock():number {
    const rest=Math.max(0,this.composerHeight)+this.actionBarHeight+20+Tokens.gap*3;
    return Math.max(44,this.dockRoom-rest-Tokens.gap-1-24);
  }
  private resizeCard(request:Decision,progress:string,delta:number):void {
    if (this.shownDecisions[0]?.id!==request.id || this.environment.keyboardHeightPx>0) return;
    if (progress==='toggle') {
      this.model.setQuestionCardHeight(this.model.questionCardHeightShare===1 ? -1 : 1).catch(() => {});
      return;
    }
    const top=this.tallestDock(),low=Math.min(150,top),span=top-low;
    if (progress==='up' || progress==='down') {
      const choice=this.model.questionCardHeightShare>=0 ? this.model.questionCardHeightShare :
        span>0 ? (Math.max(low,Math.min(top,this.measuredDockHeight))-low)/span : 1;
      this.model.setQuestionCardHeight(Math.max(0,Math.min(1,choice+(progress==='up' ? .25 : -.25)))).catch(() => {});
      return;
    }
    if (progress==='begin') { this.dragStart=this.measuredDockHeight;this.dragCard=request.id; }
    if (this.dragCard!==request.id) return;
    if (progress==='cancel') { this.dragCard='';this.dragHeight=-1;return; }
    this.dragHeight=Math.max(low,Math.min(top,this.dragStart-delta));
    if (progress==='end') {
      const chosen=span>0 ? (this.dragHeight-low)/span : 1;
      this.model.setQuestionCardHeight(chosen).catch(() => {});this.dragCard='';this.dragHeight=-1;
    }
  }
  @Computed get dockCardLimit():number {
    return Math.max(44,this.dockHeightLimit()-(this.decisionIds.length>1 ? this.pagerHeight+4 : 0));
  }
  private canMoveDecision(next:boolean):boolean {
    return next ? this.decisionPager!.position(this.decisionIds)<this.decisionIds.length-1 : this.decisionPager!.position(this.decisionIds)>0;
  }
  @Builder decisionArrow(next:boolean) {
    Button({type:ButtonType.Normal}) {
      Stack() {
        PhoneOutlineIcon({name:'decisionChevron',color:this.canMoveDecision(next) ? Colors.ink :
          (Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.decision_pager_disabled') : Colors.secondary)})
          .rotate({angle:next ? -90 : 90}).scale({x:Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(13)),
            y:Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(13))})
      }.width(this.metric(28)).height(this.metric(28))
        .backgroundColor(Colors.systemControls && Colors.styleID==='glass' ? $r('app.color.decision_header_chip') : Colors.control)
        .borderRadius(this.metric(28)/2)
    }.width(this.metric(44)).height(this.metric(44)-16).padding(0).backgroundColor(Color.Transparent)
      .responseRegion({x:0,y:-8,width:this.metric(44),height:this.metric(44)}).accessibilityText(tr(next ? 'decision_next' : 'decision_previous'))
      .enabled(this.canMoveDecision(next))
      .onClick(() => this.moveDecision(next ? 1 : -1)).id(next ? 'chat.decisions.next' : 'chat.decisions.previous')
  }
  @Builder decisionNavigation() {
    Row({space:8}) {
      Text(String(this.decisionPager!.position(this.decisionIds)+1)+' / '+String(this.decisionIds.length))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary).id('chat.decisions.position')
      Blank().layoutWeight(1)
      this.decisionArrow(false)
      this.decisionArrow(true)
    }.width('100%').padding({left:4,right:4}).onAreaChange((_before:Area,area:Area):void => {
      const h=Number(area.height);if (h>0 && Math.abs(h-this.pagerHeight)>0.5) this.pagerHeight=h;
    })
  }
  @Builder questionCard(request:Decision, row:TaskQuestionRow | undefined, scope:string) {
    Column() {
      InteractionDecisionForm({model:this.model,request:request,taskAgent:row?.agent,taskCard:row?.card,taskQueue:row ? this.requests : undefined,
        docked:true, dockSource:row?.title || '', draft:this.decisionPager?.draft(request), draftSession:this.trayScope(),
        resizeDock:this.environment.keyboardHeightPx===0 && this.dockRoom>0 && !(deviceFeatures.boundTo(this.model) && deviceFeatures.voiceActive), onDockResize:(phase:string,delta:number):void => this.resizeCard(request,phase,delta),
        heightLimit:this.dockCardLimit,admission:this.decisionAdmission(request),
        onDockFold:() => this.decisionPager?.fold(this.decisionIds), onLater:() => this.decisionPager?.fold(this.decisionIds),
        onViewTask:() => { if (row) this.openQuestionSource(row,scope); },
        onLink:(address:string) => { if (this.decisionVisible(request,scope)) this.onLink(address); },
        onScopedLink:(address:string, manager:string) => {
          if (!this.decisionVisible(request,scope)) return;
          if (this.onScopedLink) this.onScopedLink(address, manager || row?.card?.manager || this.feed.owner);
          else this.onLink(address);
        }})
    }.width('100%').id('chat.tasks.question.'+request.id)
      .onAreaChange((_before:Area,area:Area):void => {
        const h=Number(area.height)+(this.decisionIds.length>1 ? this.pagerHeight+4 : 0);
        if (h>0 && Math.abs(this.measuredDockHeight-h)>0.5) this.measuredDockHeight=h;
      }).parallelGesture(PanGesture({fingers:1,direction:PanDirection.Horizontal,distance:24}).onActionEnd((event:GestureEvent) => {
        if (Math.abs(event.offsetX)>66 && Math.abs(event.offsetX)>2*Math.abs(event.offsetY)) this.moveDecision(event.offsetX<0 ? 1 : -1);
      }))
  }
  private trayDotColor(bucket: string): ResourceColor {
    if (bucket === 'needs') return Colors.needsMark;
    if (bucket === 'verify') return Colors.link;
    if (bucket === 'review') return Colors.ai;
    if (bucket === 'parked') return Colors.secondary;
    if (bucket === 'done') return Colors.positive;
    return Colors.workingMark;
  }
  private trayCountBadgeShown(bucket: string): boolean {
    if (bucket === 'progress') return this.trayProjection.running.fromServer || !this.model.supportsAssistantTray();
    return true;
  }
  private trayTitleHasCount(bucket: string): boolean {
    return this.trayCountBadgeShown(bucket);
  }
  private trayEmptyText(bucket: string): string {
    if (bucket === 'verify') return tr('chat_tray_empty_verify');
    if (bucket === 'parked') return tr('chat_tray_empty_parked');
    if (bucket === 'review') return tr('chat_tray_empty_review');
    return tr('empty');
  }
  private async runProgressStripAction(view: PinnedProgressView, spec: ProgressCardActionSpec): Promise<void> {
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
          action: () => {
            presentation.performPageAction(found.key, spec.id, found.page, true).catch(() => {});
          }
        }
      });
      return;
    }
    await presentation.performPageAction(found.key, spec.id, found.page, false).catch(() => {});
  }
  private trayCount(bucket: string): number {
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
  @Builder decisionEntry() {
    Button({type:ButtonType.Capsule}) {
      Row({space:6}) {
        Circle().width(7.5).height(7.5).fill(this.shownDecisions.length ? Colors.onAction : Colors.needsMark).accessibilityLevel('no')
        Text(tr('decision_to_decide'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.shownDecisions.length ? Colors.onAction : Colors.ink)
        Text(String(this.decisionIds.length))
          .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Bold)
          .fontColor(this.shownDecisions.length ? Colors.onAction : Colors.needs)
          .padding({left:6,right:6,top:1,bottom:1}).borderRadius(Tokens.radiusCapsule)
          .backgroundColor(this.shownDecisions.length ? Colors.onActionWash : Colors.accentWell)
        SymbolGlyph(this.shownDecisions.length ? Symbols.down : Symbols.up).fontSize('11vp').fontColor([this.shownDecisions.length ? Colors.onAction : Colors.needs])
        if (this.decisionPager!.arrived(this.decisionIds)>0) Text('+'+String(this.decisionPager!.arrived(this.decisionIds)))
          .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('badge'))
          .maxFontScale(Tokens.typeMaxScale('badge'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(FontWeight.Medium).fontColor(this.shownDecisions.length ? Colors.onAction : Colors.needs)
      }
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
      Row({ space: 6 }) {
        Circle()
          .width(7.5)
          .height(7.5)
          .fill(this.summaryEntryIsSelected() ? Colors.onAction : (this.summaryEntryCountValue() !== null ? Colors.ai : Colors.secondary))
          .opacity(this.summaryEntryIsSelected() || this.summaryEntryCountValue() !== null ? 1 : 0.45)
          .accessibilityLevel('no')
        Text(tr('summary_entry_title'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.summaryEntryIsSelected()
            ? Colors.onAction
            : (this.summaryEntryCountValue() !== null || this.summaryEntryNeedsLook() ? Colors.ink : Colors.secondary))
        if (this.summaryEntryCountValue() !== null) {
          Text(String(this.summaryEntryCountValue()!))
            .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge'))
            .maxFontScale(Tokens.typeMaxScale('badge'))
            .fontFeature(Tokens.tabularNumerals)
            .fontWeight(FontWeight.Bold)
            .fontColor(this.summaryEntryIsSelected() ? Colors.onAction : Colors.ai)
            .padding({ left: 6, right: 6, top: 1, bottom: 1 })
            .borderRadius(Tokens.radiusCapsule)
            .backgroundColor(this.summaryEntryIsSelected() ? Colors.onActionWash : Colors.pressOverlay)
        }
        if (this.summaryEntryNeedsLook()) {
          Circle()
            .width(6)
            .height(6)
            .fill(this.summaryEntryIsSelected() ? Colors.onAction : Colors.link)
            .accessibilityLevel('no')
            .id('chat.tasks.summary.new')
        }
      }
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
      if (this.trayOpen) this.trayList()
      if (this.shownDecisions.length && this.decisionIds.length > 1) this.decisionNavigation()
      ForEach(this.shownDecisions,(request:Decision) => {
        this.questionCard(request,this.supervised(request),this.trayScope())
      },(request:Decision) => this.trayScope() + ':' + request.id + ':' + request.revision + ':' + request.status + ':' + fastTextHash(request.raw))
      Stack({ alignContent: Alignment.End }) {
        Scroll() {
          Row({space:8}) {
            if (this.decisionPager && this.decisionIds.length) this.decisionEntry()
            ForEach(['needs','progress','verify','parked','review','done'],(bucket:string) => {
              if (bucket==='needs' || bucket==='progress' || this.trayBucket===bucket && this.trayOpen || this.trayRows.some((r:TaskTrayRow) => r.bucket===bucket)) Button({type:ButtonType.Capsule}) {
                Row({space:6}) {
                  Circle()
                    .width(7.5)
                    .height(7.5)
                    .fill(this.trayOpen && this.trayBucket===bucket ? Colors.onAction : this.trayDotColor(bucket))
                    .opacity(this.trayOpen && this.trayBucket===bucket || this.trayCount(bucket) > 0 ? 1 : 0.45)
                    .accessibilityLevel('no')
                  Text(this.trayLabel(bucket))
                    .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(this.trayOpen && this.trayBucket===bucket ? Colors.onAction : this.trayCount(bucket) > 0 ? Colors.ink : Colors.secondary)
                  if (this.trayCountBadgeShown(bucket)) Text(String(this.trayCount(bucket)))
                    .fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('badge'))
                    .maxFontScale(Tokens.typeMaxScale('badge'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontWeight(FontWeight.Bold)
                    .fontColor(this.trayOpen && this.trayBucket===bucket ? Colors.onAction : this.trayCount(bucket) > 0 ? this.trayColor(bucket) : Colors.secondary)
                    .padding({left:6,right:6,top:1,bottom:1}).borderRadius(Tokens.radiusCapsule)
                    .backgroundColor(this.trayOpen && this.trayBucket===bucket
                      ? Colors.onActionWash
                      : this.trayCount(bucket) > 0 && bucket === 'needs'
                        ? Colors.accentWell
                        : Colors.pressOverlay)
                }
              }.constraintSize({minHeight:32}).padding({left:11,right:9,top:5,bottom:5})
                .backgroundColor(this.trayOpen && this.trayBucket===bucket ? Colors.action : (Colors.styleCard || Colors.sheetBackground))
                .border({
                  width: PhoneStyle.surfaceEdgeWidth(0.5),
                  color: PhoneStyle.cardBorder(this.environment.dark),
                  radius: Tokens.radiusCapsule
                })
                .shadow(PhoneStyle.cardElevation(this.environment.dark))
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
          }.padding({ top: 2, bottom: 3, right: 20 })
        }.scrollable(ScrollDirection.Horizontal).scrollBar(BarState.Off).width('100%').align(Alignment.Start)
          .padding({left:4,right:4})
          .onAreaChange((_before:Area,area:Area):void => {
            const h=Number(area.height);if (h>0 && Math.abs(h-this.actionBarHeight)>0.5) this.actionBarHeight=h;
          })
        Row()
          .width(24)
          .height(this.actionBarHeight)
          .linearGradient({
            direction: GradientDirection.Right,
            colors: [
              [Colors.canvasFogStart, 0],
              [Colors.canvas, 1]
            ]
          })
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id('chat.tasks.edge_fade')
      }.width('100%').margin({top:this.shownDecisions.length ? Tokens.page : 0})
    }.width('100%').alignItems(HorizontalAlign.Start).padding({top:3,bottom:Tokens.fine})
  }

  private receiptTodo(item: Record<string, Object>): Record<string, Object> { return this.feed.todo(Wire.text(item, 'ref')); }

  private receiptProjection(item: Record<string, Object>): AssistantReceiptProjection {
    const todoId = Wire.text(item, 'ref'), todo = this.receiptTodo(item);
    return projectAssistantReceipt(item, todo, this.feed.todosReady, this.feed.receiptLeadAgent(todoId),
      this.feed.canRetryReceipt(Wire.text(item, 'id'), todoId), this.feed.canContinueReceipt(Wire.text(item, 'id'), todoId), this.model.canApprove());
  }

  @Builder receiptSummary(item: Record<string, Object>) {
    ForEach([this.receiptViewStamp], (_stamp: string) => { this.receiptSummaryContent(item, this.receiptView) }, (stamp: string) => stamp)
  }

  private receiptTone(projection: AssistantReceiptProjection): ResourceColor {
    if (projection.outcome === 'done') return Colors.positive;
    if (projection.outcome === 'failed') return Colors.danger;
    return Colors.secondary;
  }

  @Builder receiptSummaryContent(item: Record<string, Object>, projection: AssistantReceiptProjection) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: Tokens.inset }) {
        SymbolGlyph(projection.outcome === 'done' ? Symbols.check : Symbols.document).fontSize(Tokens.symbolFont)
          .fontColor([this.receiptTone(projection)])
        Column({ space: Tokens.fine }) {
          Row({ space: Tokens.gap }) {
            Text(projection.title || tr('assistant_feed_receipt'))
              .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium).fontColor(Colors.ink).layoutWeight(1)
            Text(tr('assistant_detail_receipt_' + projection.outcome))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(this.receiptTone(projection))
          }.width('100%')
          if (projection.summary) Text(projection.summary)
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.secondary).width('100%').maxLines(3)
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        SymbolGlyph(Symbols.expand).fontSize(Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab)).fontColor([Colors.secondary])
      }.width('100%')
    }.buttonStyle(ButtonStyleMode.NORMAL).backgroundColor(Colors.styleCard || Colors.sheetBackground).borderRadius(Tokens.card)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.card })
      .shadow(PhoneStyle.cardElevation(this.environment.dark))
      .padding(Tokens.page).width('100%').enabled(this.active).onClick(() => { Haptics.tap(); this.openDetail(item); })
      .id('assistant.detail.receipt.' + Wire.text(item, 'id')).accessibilityText(tr('assistant_detail_view_receipt') + ' ' + projection.title + ' ' + tr('assistant_detail_receipt_' + projection.outcome) + ' ' + projection.summary)
  }

  @Builder receiptCriteriaRow(criterion: AssistantReceiptCriterion) {
    Column({ space: Tokens.fine }) {
      Row({ space: Tokens.gap }) {
        Text(criterion.criterion)
          .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .layoutWeight(1)
        Text(tr('assistant_detail_criterion_' + criterion.state))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(criterion.state === 'met' ? Colors.positive : Colors.secondary)
      }.width('100%')
      if (criterion.evidence) Text(criterion.evidence)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (criterion.change) Text(criterion.change)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({ top: Tokens.gap, bottom: Tokens.gap })
  }

  @Builder receipt(item: Record<string, Object>) {
    ForEach([this.receiptViewStamp], (_stamp: string) => { this.receiptContent(item, this.receiptView, Wire.text(item, 'ref'), this.receiptTodo(item)) }, (stamp: string) => stamp)
  }

  @Builder receiptContent(item: Record<string, Object>, projection: AssistantReceiptProjection, todoId: string,
    todo: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(projection.title || tr('assistant_feed_receipt'))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium).width('100%')
      Text(tr('assistant_detail_receipt_' + projection.outcome))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(projection.outcome === 'done' ? Colors.positive : Colors.secondary)
      if (projection.continued) Text(tr('assistant_detail_continued'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (projection.modelServiceInterruption) Text(tr('assistant_detail_model_service_interruption'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (projection.summary) MarkdownText({ text: projection.summary, onLink: (address: string) => this.onLink(address) })
      if (projection.error && projection.error !== projection.summary) Text(projection.error)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (projection.pullRequest) MarkdownText({ text: projection.pullRequest, onLink: (address: string) => this.onLink(address) })
      if (projection.criteria.length > 0) {
        Text(tr('assistant_detail_criteria'))
          .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium).width('100%')
        Text(tr('assistant_detail_criteria_met') + ' ' + String(projection.metCount) + ' / ' + String(projection.criteria.length))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary).width('100%')
        ForEach(projection.criteria, (criterion: AssistantReceiptCriterion) => this.receiptCriteriaRow(criterion),
          (criterion: AssistantReceiptCriterion) => criterion.criterion + ':' + criterion.state + ':' + criterion.evidence + ':' + criterion.change)
      }
      if (projection.criteriaMore > 0) Text(tr('assistant_detail_criteria_more') + ' ' + String(projection.criteriaMore))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary).width('100%')
      if (this.feed.todoError) {
        Text(tr(this.feed.todoError))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.feed.refresh())
      }
      if (this.feed.error) Row({ space: Tokens.gap }) {
        Text(tr(this.feed.error))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.needs).layoutWeight(1)
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick(() =>
          this.feed.locateItem(Wire.text(item, 'id'), 'receipt'))
      }.width('100%')
      if (projection.recovery) {
        Button({ type: ButtonType.Circle }) { if (IconActions.busy('assistant_detail_' + projection.recovery)) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.onAction); else SymbolGlyph(IconActions.symbol('assistant_detail_' + projection.recovery)).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_detail_' + projection.recovery, true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('assistant_detail_' + projection.recovery)).bindTips(tr('assistant_detail_' + projection.recovery))
          .enabled(projection.recovery === 'retry' ? this.feed.canRetryReceipt(Wire.text(item, 'id'), todoId) :
            this.feed.canContinueReceipt(Wire.text(item, 'id'), todoId))
          .onClick(() => this.feed.retryReceipt(Wire.text(item, 'id'), todoId, projection.recovery))
          .id('assistant.detail.recovery.' + Wire.text(item, 'id'))
      }
      if (todoId && Object.keys(todo).length > 0) {
        ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('assistant_detail_open_task') }) })
          .onClick(() => this.openTodo(todoId)).accessibilityText(tr('assistant_detail_open_task'))
        ForEach(this.todoAgents(todoId), (agent: Record<string, Object>) => this.agentRow(todoId, agent),
          (agent: Record<string, Object>) => Wire.text(agent, 'machine_id') + '/' + Wire.text(agent, 'session_id'))
      }
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor(Colors.grouped)
  }

  @Builder answered(item: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(tr('assistant_feed_answered'))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
      if (Wire.text(this.itemBody(item), 'summary')) Text(Wire.text(this.itemBody(item), 'summary'))
        .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
      if (Wire.rows(this.itemBody(item), 'items').length === 0) {
        if (Wire.text(this.itemBody(item), 'question')) Text(Wire.text(this.itemBody(item), 'question'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        if (Wire.text(this.itemBody(item), 'answer')) Text(Wire.text(this.itemBody(item), 'answer'))
          .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
      }
      ForEach(Wire.rows(this.itemBody(item), 'items'), (entry: Record<string, Object>, index: number) => {
        Column({ space: Tokens.fine }) {
          if (Wire.text(entry, 'question')) Text(Wire.text(entry, 'question'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
          if (Wire.text(entry, 'answer')) Text(Wire.text(entry, 'answer'))
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        }.width('100%').alignItems(HorizontalAlign.Start)
      }, (_entry: Record<string, Object>, index: number) => String(index))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor($r('sys.color.comp_background_tertiary'))
  }

  private messageIsWriteBack(item: Record<string, Object>): boolean {
    const body = this.itemBody(item);
    return Wire.text(item, 'kind') === 'write_back' || Wire.text(body, 'kind') === 'write_back' || Wire.has(body, 'offers');
  }

  private messageReplyActions(item: Record<string, Object>): ReplyDraftCardActions {
    const body = this.itemBody(item);
    return resolveReplyDraftCardActions({ card: body['card'] });
  }

  private messageWriteBackActions(item: Record<string, Object>): WriteBackCardActions {
    const body = this.itemBody(item);
    const offerKind = Wire.text(body, 'offer_kind') || Wire.text(Wire.object(body, 'offers'), 'kind');
    return resolveWriteBackCardActions({
      card: body['card'],
      offers: body['offers'],
      kind: offerKind,
      handback: Wire.bool(body, 'handback')
    });
  }

  private messageAsideLater(item: Record<string, Object>): boolean {
    if (this.messageIsWriteBack(item)) return !!this.messageWriteBackActions(item).later;
    return !!this.messageReplyActions(item).later;
  }

  private messageAsideDismiss(item: Record<string, Object>): CardActionState | undefined {
    if (this.messageIsWriteBack(item)) return this.messageWriteBackActions(item).dismiss;
    return this.messageReplyActions(item).dismiss;
  }

  private messageCanEdit(item: Record<string, Object>): boolean {
    if (!this.messageIsWriteBack(item)) return true;
    return this.messageWriteBackActions(item).canEdit;
  }

  private formatFeedMarkdown(text: string, outward: boolean): string {
    if (!text || !outward) return text;
    return outwardSafeMarkdown(text, (host: string): string =>
      tr('card_action_outward_picture').replace('{host}', host)
    );
  }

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

  @Builder review(item: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(Wire.text(this.itemBody(item), 'title', tr('assistant_feed_review')))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
      Text(tr('assistant_feed_review_' + Wire.text(this.itemBody(item), 'verdict', 'unknown')))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
      if (Wire.text(this.itemBody(item), 'note')) {
        MarkdownText({
          text: foldCardText(this.formatFeedMarkdown(Wire.text(this.itemBody(item), 'note'), Wire.bool(this.itemBody(item), 'outward_write')), { maxLines: 6 }).text,
          onLink: (address: string) => this.onLink(address)
        })
        if (foldCardText(Wire.text(this.itemBody(item), 'note'), { maxLines: 6 }).truncated || Wire.text(this.itemBody(item), 'note').length > 320) {
          Disclosure({
            open: false,
            kind: 'details',
            label: tr('disclosure_details'),
            viewId: 'assistant.review.details.' + Wire.text(item, 'id'),
            onToggle: () => {
              this.openFeedCardDetails(
                Wire.text(this.itemBody(item), 'title', tr('assistant_feed_review')),
                Wire.text(this.itemBody(item), 'note'),
                'markdown',
                Wire.bool(this.itemBody(item), 'outward_write'),
                this.itemBody(item)
              );
            }
          })
        }
      }
      ForEach(Wire.rows(this.itemBody(item), 'checks'), (check: Record<string, Object>, index: number) => {
        Row({ space: Tokens.gap }) {
          Text(Wire.text(check, 'criterion'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .layoutWeight(1)
          Text(tr('assistant_feed_check_' + (Wire.bool(check, 'met') ? 'met' : 'not_met')))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
        }.width('100%')
      }, (_check: Record<string, Object>, index: number) => String(index))
      if (Wire.text(this.itemBody(item), 'verdict') === 'needs_user' &&
        supportsSecondOpinion(this.model.features) &&
        this.reviewDecisionTodoId(item)) {
        SecondOpinionPanel({
          model: this.model,
          kind: 'decision',
          todoId: this.reviewDecisionTodoId(item),
          decisionTitle: this.reviewDecisionTitle(item),
          decisionAsk: this.reviewDecisionAsk(item),
          askedAt: this.reviewHasTodoAsk(item) ? Wire.text(this.reviewDecisionAsk(item), 'asked_at') : '',
          currentHash: this.reviewHasTodoAsk(item)
            ? this.decisionHashFor(
                this.reviewDecisionTodoId(item),
                this.reviewDecisionTitle(item),
                this.reviewDecisionAsk(item),
                Wire.text(this.reviewDecisionAsk(item), 'asked_at')
              )
            : '',
          manager: this.reviewDecisionManager(item),
          readOnly: !this.active || !this.model.canApprove(),
          idPrefix: 'assistant.review.second_opinion.' + this.reviewDecisionTodoId(item)
        })
      }
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor($r('sys.color.comp_background_tertiary'))
  }

  @Builder routed(item: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(Wire.text(this.itemBody(item), 'from') === 'assistant' ? tr('assistant_feed_persona_message') : tr('assistant_feed_task_message'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
      if (Wire.text(this.itemBody(item), 'text')) MarkdownText({ text: Wire.text(this.itemBody(item), 'text'), onLink: (address: string) => this.onLink(address) })
      if (Wire.bool(this.itemBody(item), 'interrupted')) Text(tr('assistant_feed_interrupted'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor($r('sys.color.comp_background_tertiary'))
  }

  @Builder report(item: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(tr('assistant_feed_report'))
        .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
      if (this.reportText(item)) {
        MarkdownText({
          text: foldCardText(this.formatFeedMarkdown(this.reportText(item), Wire.bool(this.itemBody(item), 'outward_write')), { maxLines: 6 }).text,
          onLink: (address: string) => this.onLink(address)
        })
        if (foldCardText(this.reportText(item), { maxLines: 6 }).truncated || this.reportText(item).length > 320) {
          Disclosure({
            open: false,
            kind: 'details',
            label: tr('disclosure_details'),
            viewId: 'assistant.report.details.' + Wire.text(item, 'id'),
            onToggle: () => {
              this.openFeedCardDetails(
                tr('assistant_feed_report'),
                this.reportText(item),
                'markdown',
                Wire.bool(this.itemBody(item), 'outward_write'),
                this.itemBody(item)
              );
            }
          })
        }
      }
      else Text(tr('assistant_feed_report_unavailable'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor($r('sys.color.comp_background_tertiary'))
  }

  @Builder message(item: Record<string, Object>) {
    if (this.feed.isWriteBackAside(this.messageId(item))) {
      Button({ type: ButtonType.Capsule }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.inbox).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
          Text(tr('card_action_write_back_aside') + ' · ' + tr('card_action_undo'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      .constraintSize({ minHeight: Tokens.touch })
      .backgroundColor(Colors.control)
      .onClick(() => {
        Haptics.tap();
        this.feed.restoreWriteBackAsideLater(this.messageId(item));
      })
      .id('assistant.message.aside_pill.' + this.messageId(item))
    } else {
      Column({ space: Tokens.gap }) {
        Text([Wire.text(this.itemBody(item), 'sender'), Wire.text(this.itemBody(item), 'chat')].filter((value: string) => !!value).join(' · ') || tr('assistant_feed_message'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).width('100%')
        if (Wire.text(this.itemBody(item), 'text')) {
          MarkdownText({
            text: foldCardText(this.formatFeedMarkdown(Wire.text(this.itemBody(item), 'text'), Wire.bool(this.itemBody(item), 'outward_write')), { maxLines: 5 }).text,
            onLink: (address: string) => this.onLink(address)
          })
          if (foldCardText(Wire.text(this.itemBody(item), 'text'), { maxLines: 5 }).truncated || Wire.text(this.itemBody(item), 'text').length > 280) {
            Disclosure({
              open: false,
              kind: 'details',
              label: tr('disclosure_details'),
              viewId: 'assistant.message.details.' + this.messageId(item),
              onToggle: () => {
                this.openFeedCardDetails(
                  [Wire.text(this.itemBody(item), 'sender'), Wire.text(this.itemBody(item), 'chat')].filter((value: string) => !!value).join(' · ') || tr('assistant_feed_message'),
                  Wire.text(this.itemBody(item), 'text'),
                  'markdown',
                  Wire.bool(this.itemBody(item), 'outward_write'),
                  this.itemBody(item)
                );
              }
            })
          }
        }
        if (this.messageTodoId(item) && Object.keys(this.messageTodo(item)).length > 0) {
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: Wire.text(this.messageTodo(item), 'title'),
            secondaryText: this.stateLabel(this.todoState(this.messageTodoId(item))) }) }).onClick(() => this.openMessageTodo(item))
        }
        Text(tr('assistant_feed_message_' + this.messageState(item)))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        if (this.messageState(item) === 'sent') {
          Text(Wire.text(this.itemBody(item), 'sent', Wire.text(this.itemBody(item), 'draft')))
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%')
        } else if (this.messageCanEdit(item)) {
          TextArea({ text: this.feed.messageDraft(item), placeholder: tr('assistant_feed_draft') })
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .height(Tokens.inputExpanded).enabled(this.messageState(item) === 'open' && !this.feed.busyKeys.includes('message:' + this.messageId(item)))
            .onFocus(() => this.setWaveTrayInputFocus(true))
            .onBlur(() => this.setWaveTrayInputFocus(false))
            .onChange((value: string) => this.feed.setMessageDraft(this.messageId(item), value)).id('assistant-feed.draft.' + this.messageId(item))
        } else if (this.feed.messageDraft(item)) {
          Text(this.feed.messageDraft(item))
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontColor(Colors.ink)
            .width('100%')
        }
        if (this.messageState(item) === 'open') {
          if (this.feed.messageSenderState(item).hasOptions || this.feed.messageSenderState(item).loading || this.feed.messageSenderState(item).loadFailed) {
            OutboundSenderPicker({
              state: this.feed.messageSenderState(item),
              forApproval: false,
              disabled: this.feed.busyKeys.includes('message:' + this.messageId(item)),
              compact: this.environment.isCompactSlab,
              canRetry: true,
              identityPrefix: 'assistant.message.sender.' + this.messageId(item),
              onSelect: (key: string) => this.feed.selectMessageSender(this.messageId(item), key),
              onRetry: () => { void this.feed.loadMessageSenders(item, true); }
            })
          }
          Row({ space: Tokens.gap }) {
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_send')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_send', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('assistant_feed_send')).bindTips(tr('assistant_feed_send')).enabled(this.feed.messageCanSend(item)).onClick(() => this.confirmSend(item))
            if (this.messageAsideLater(item) || this.messageAsideDismiss(item)) {
              Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.secondary) }
                .attributeModifier(ButtonStyles.chrome)
                .responseRegion(ButtonStyles.touchRegion(Tokens.chrome))
                .accessibilityText(tr('more'))
                .bindMenu(this.messageAsideMenu(item))
                .id('assistant-feed.more.' + this.messageId(item))
            }
          }.width('100%')
        } else if (this.messageState(item) === 'pending') {
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick(() => this.feed.refresh())
        } else if (this.messageState(item) === 'dismissed' && this.feed.messageCanUndo(item)) {
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_undo_dismiss')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_undo_dismiss', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('assistant_feed_undo_dismiss')).bindTips(tr('assistant_feed_undo_dismiss')).onClick(() => this.feed.undoDismissMessage(this.messageId(item)))
        }
        if (Wire.text(this.itemBody(item), 'filed_at')) Text(tr('assistant_feed_filed_elsewhere'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        if (Wire.text(item, 'ref')) Button({ type: ButtonType.Normal }) { Row({ space: Tokens.inset }) {
          Text(tr('assistant_feed_open_inbox'))
            .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink).layoutWeight(1)
          SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary])
        }.width('100%').constraintSize({ minHeight: Tokens.touch }) }.buttonStyle(ButtonStyleMode.TEXTUAL).backgroundColor(Color.Transparent).width('100%').padding({ left: Tokens.page, right: Tokens.page }).onClick(() => this.openInbox(item))
      }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
        .backgroundColor($r('sys.color.comp_background_tertiary'))
    }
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

  @Builder unsupported(item: Record<string, Object>) {
    Column({ space: Tokens.gap }) {
      Text(tr('assistant_feed_unsupported_activity'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
    }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.page)
      .backgroundColor($r('sys.color.comp_background_tertiary'))
  }

  @Computed get directStartReceipt(): DirectStartPresentation | undefined {
    return this.directStartPresentation(this.item);
  }

  private directStartPresentation(item: Record<string, Object> | undefined): DirectStartPresentation | undefined {
    if (!item) return undefined;
    const receipt = decodeDirectStartReceipt(item);
    if (!receipt) return undefined;
    const todoId = receipt.todoId;
    const todo = this.dispatchTodo(todoId);
    const link = receiptDispatchLink(todo, Wire.text(item, 'at'));
    const session = this.dispatchSession(link);
    const binding = dispatchBindingLabel(receipt.binding, this.model.collaborationRolesEnabled, link, session?.readData(),
      this.model.collaborationRoleCatalog);
    const card = this.feed.taskCards.find((row: Record<string, Object>): boolean => Wire.text(row, 'todo_id') === todoId);
    const state = card ? Wire.text(card, 'state') : '';
    const status = state && state !== 'not_started' && state !== 'unknown' ? this.stateLabel(state)
      : link ? '' : tr('activity_starting');
    return {
      title: Wire.text(todo, 'title') || tr('assistant_feed_task'),
      binding, state, status,
      destination: session || this.feed.openTodo(todoId)
    };
  }

  private openDirectStart(): void {
    if (!this.active) return;
    const destination = this.directStartPresentation(this.item)?.destination;
    if (!destination) return;
    if (destination.kind === 'session') this.onOpenSession(destination);
    else this.onOpenTodo(destination);
  }

  @Builder directStartCard(item: Record<string, Object>) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.spaceS }) {
        SymbolGlyph(Symbols.agent)
          .fontSize(Tokens.symbolFont).fontColor([Colors.secondary]).accessibilityLevel('no')
        Column({ space: Tokens.fine }) {
          Text(this.directStartReceipt?.title || '')
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
          if (this.directStartReceipt?.binding) {
            DispatchBindingLine({ binding: this.directStartReceipt!.binding, compact: this.environment.isCompactSlab })
          }
          if (this.directStartReceipt?.status) Text(this.directStartReceipt!.status)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.directStartReceipt?.state === 'failed' ? Colors.danger : Colors.secondary).width('100%')
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
        if (this.directStartReceipt?.destination) SymbolGlyph(Symbols.expand)
          .fontSize(Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab))
          .fontColor([Colors.secondary]).accessibilityLevel('no')
      }.width('100%').padding(Tokens.inset).alignItems(VerticalAlign.Center)
    }
      .width('100%').padding(0).constraintSize({ minHeight: Tokens.touch })
      .backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(Tokens.hairline), color: PhoneStyle.cardBorder(this.environment.dark), radius: Tokens.radiusCard })
      .enabled(this.active && !!this.directStartReceipt?.destination)
      .accessibilityText([this.directStartReceipt?.title, this.directStartReceipt?.binding, this.directStartReceipt?.status]
        .filter((line: string | undefined): boolean => !!line).join(' · '))
      .onClick(() => this.openDirectStart()).id('assistant.dispatch.task.' + Wire.text(item, 'id'))
  }

  private carryoverTodos(): readonly Record<string, Object>[] {
    return this.feed.directoryTodos.length > 0 ? this.feed.directoryTodos : this.feed.todos;
  }

  private carryoverSupersededInfo(item: Record<string, Object>): SupersededInfo | undefined {
    const summary = projectCarryoverTask(item, this.carryoverTodos());
    if (!summary.todoId) return undefined;
    return this.supersededInfoForTodo({}, summary.todoId);
  }

  private carryoverStatusLabel(item: Record<string, Object>): string {
    const sup = this.carryoverSupersededInfo(item);
    if (sup) return sup.text;
    const status = projectCarryoverTask(item, this.carryoverTodos()).status;
    return tr(
      status === 'done'
        ? 'carryover_handover_status_done'
        : status === 'failed'
          ? 'carryover_handover_status_failed'
          : status === 'needs_you'
            ? 'carryover_handover_status_waiting'
            : status === 'working'
              ? 'carryover_handover_status_running'
              : 'carryover_handover_status_starting'
    );
  }

  private carryoverStatusColor(item: Record<string, Object>): ResourceColor {
    if (this.carryoverSupersededInfo(item)) return Colors.secondary;
    const status = projectCarryoverTask(item, this.carryoverTodos()).status;
    return status === 'failed'
      ? Colors.danger
      : status === 'needs_you'
        ? Colors.needs
        : Colors.secondary;
  }

  @Builder taskCarryover(item: Record<string, Object>) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Row({ space: Tokens.spaceS }) {
        Stack({ alignContent: Alignment.Center }) {
          SymbolGlyph($r('sys.symbol.arrowshape_turn_up_right'))
            .fontSize('14vp')
            .fontColor([Colors.secondary])
            .accessibilityLevel('no')
        }
        .width(28)
        .height(28)
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)

        Column({ space: 2 }) {
          Text(projectCarryoverTask(item, this.carryoverTodos()).title || tr('carryover_handover_title'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
          Row({ space: Tokens.spaceXs }) {
            Text(tr('carryover_handover_title'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.tertiary)
              .maxLines(1)
            Text('·')
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.tertiary)
            Text(this.carryoverStatusLabel(item))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(this.carryoverStatusColor(item))
              .maxLines(1)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
          }
        }
        .layoutWeight(1)
        .alignItems(HorizontalAlign.Start)

        SymbolGlyph($r('sys.symbol.arrow_up_right'))
          .fontSize('13vp')
          .fontColor([Colors.secondary])
          .accessibilityLevel('no')
      }
      .width('100%')
      .padding(Tokens.inset)
      .alignItems(VerticalAlign.Center)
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
    .enabled(!!projectCarryoverTask(item, this.carryoverTodos()).todoId || Boolean(this.carryoverSupersededInfo(item)?.todoId))
    .accessibilityText(
      (projectCarryoverTask(item, this.carryoverTodos()).title || tr('carryover_handover_title')) + ' · ' + tr('carryover_handover_title')
    )
    .onClick(() => {
      const sup = this.carryoverSupersededInfo(item);
      if (sup?.todoId) {
        this.openCoveringTodoTarget(sup.todoId, sup.todoTitle || '');
        return;
      }
      const summary = projectCarryoverTask(item, this.carryoverTodos());
      if (summary.machineId && summary.sessionId) {
        const listed = this.model.sessions.find((row: ResourceRow) =>
          row.machine === summary.machineId && (row.session || row.id) === summary.sessionId
        );
        if (listed) {
          this.onOpenSession(listed);
          return;
        }
      }
      if (summary.todoId) {
        const todoRow = this.feed.openTodo(summary.todoId);
        if (todoRow) this.onOpenTodo(todoRow);
      }
    })
    .id('assistant.carryover.task.' + Wire.text(item, 'id'))
  }

  private transcriptSummaryView(item: Record<string, Object>): PinnedProgressView | null {
    if (this.detailOnly) return null;
    return resolveTranscriptSummaryView(item, this.feed.views, this.feed.conversationId, this.feed.viewBlocks);
  }

  @Builder activity(item: Record<string, Object>) {
    if (Wire.text(item, 'kind') === 'view') {
      if (this.transcriptSummaryView(item) !== null) {
        SummaryLine({
          view: this.transcriptSummaryView(item)!,
          onOpenSummary: (): void => { this.feed.requestSummaryTray(this.feed.conversationId); }
        })
      } else {
        AssistantViewCard({ model: this.model, feed: this.feed, item: item, cardKey: this.cardKey(item), active: this.active, onLink: (address: string) => this.onLink(address), onOpenResource: (address: string) => this.openCardResource(address) })
      }
    }
    else if (Wire.text(item, 'kind') === 'task') {
      if (this.directStartReceipt) this.directStartCard(item)
      else this.taskCarryover(item)
    }
    else if (Wire.text(item, 'kind') === 'plan') { if (this.detailOnly) this.planCard(item); else this.planSummary(item) }
    else if (Wire.text(item, 'kind') === 'receipt') { if (this.detailOnly) this.receipt(item); else this.receiptSummary(item) }
    else if (Wire.text(item,'kind')==='brief' || Wire.text(item,'kind')==='today') AssistantBriefCard({model:this.model,feed:this.feed,item:item,active:this.active,onOpenTriage:() => this.onOpenTriage(),onOpen:(row:ResourceRow) => this.onOpenResource(row),onOpenRunningTray:() => this.openTodayRunningTray(),onPreparePrompt:(promptText:string) => this.prepareTodayPrompt(promptText),onLink:(address:string) => { if (address.startsWith('persona://') && assistantCardResource(address, this.model.profile.id, this.feed.owner, this.model.sessions.concat(this.model.conversations))) this.openCardResource(address); else if (this.onScopedLink) this.onScopedLink(address, this.feed.owner); else this.onLink(address); }})
    else if (Wire.text(item, 'kind') === 'answered') this.answered(item)
    else if (Wire.text(item, 'kind') === 'review') this.review(item)
    else if (Wire.text(item, 'kind') === 'routed') this.routed(item)
    else if (Wire.text(item, 'kind') === 'report') this.report(item)
    else if (Wire.text(item, 'kind') === 'message' || Wire.text(item, 'kind') === 'write_back') this.message(item)
    else this.unsupported(item)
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

  private planEditMachineIds(): string[] {
    const ids = this.model.machines.filter((row: ResourceRow) => Wire.text(row.data(), 'trust') !== 'pending' &&
      !Wire.bool(row.data(), 'pending') && !Wire.bool(row.data(), 'pending_confirm')).map((row: ResourceRow) => row.id).filter((id: string) => !!id);
    return ids;
  }

  @Builder editTask(task: PlanEditTask, index: number, ids: string[]) {
    Column({ space: Tokens.gap }) {
      if (this.feed.editTasks.length > 1) Text(tr('assistant_feed_task') + ' ' + String(index + 1))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor($r('sys.color.font_secondary'))
      TextInput({ text: task.title, placeholder: tr('title') })
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => this.feed.updateEditTask(index, 'title', value))
      if (ids.length > 0) {
        if (!ids.includes(task.machine)) Text(this.machineLabel(task.machine))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        Select(ids.map((id: string): SelectOption => ({ value: this.machineLabel(id) })))
          .value(ids.includes(task.machine) ? this.machineLabel(task.machine) : '').onSelect((choice: number) => {
            if (choice >= 0 && choice < ids.length) this.feed.updateEditTask(index, 'machine', ids[choice]);
          })
      } else {
        TextInput({ text: task.machine, placeholder: tr('assistant_feed_machine') })
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onChange((value: string) => this.feed.updateEditTask(index, 'machine', value))
      }
      TextInput({ text: task.cwd, placeholder: tr('assistant_feed_folder') })
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => this.feed.updateEditTask(index, 'cwd', value))
      if (task.readonly) Text(tr('read_only'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
      else Select(PLAN_PERMISSIONS.map((mode: string): SelectOption => ({ value: tr('assistant_feed_permission_' + mode) })))
        .value(tr('assistant_feed_permission_' + task.permission)).onSelect((choice: number) => {
          if (choice >= 0 && choice < PLAN_PERMISSIONS.length) this.feed.updateEditTask(index, 'permission', PLAN_PERMISSIONS[choice]);
        })
      TextArea({ text: task.prompt, placeholder: tr('assistant_feed_prompt') })
        .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .height(Tokens.inputExpanded)
        .onChange((value: string) => this.feed.updateEditTask(index, 'prompt', value))
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder planEditor() {
    Column({ space: Tokens.page }) {
      Scroll() {
        Column({ space: Tokens.section }) {
          ForEach(this.feed.editTasks, (task: PlanEditTask, index: number) => this.editTask(task, index, this.planEditMachineIds()),
            (_task: PlanEditTask, index: number) => String(index))
          if (supportsSecondOpinion(this.model.features) && this.feed.editingPlanId) {
            SecondOpinionPanel({
              model: this.model,
              kind: 'plan',
              planId: this.feed.editingPlanId,
              planTasks: this.planEditDraftTasks(),
              sendDraftTasks: true,
              currentHash: planContentHash(this.feed.editingPlanId, this.planEditDraftTasks()),
              manager: this.feed.owner,
              readOnly: !this.active || !this.model.canApprove(),
              idPrefix: 'assistant.plan_editor.second_opinion.' + this.feed.editingPlanId
            })
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }.layoutWeight(1).width('100%').align(Alignment.TopStart)
      if (this.feed.error) Text(tr(this.feed.error))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger'))
      Row({ space: Tokens.gap }) {
        Blank().layoutWeight(1)
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('assistant_feed_start')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('assistant_feed_start', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('assistant_feed_start')).bindTips(tr('assistant_feed_start')).id('assistant.plan.editor.start')
          .enabled(this.feed.planCanStart(this.feed.editingPlanId) && this.feed.editTasks.every((task: PlanEditTask) =>
            task.title.trim().length > 0 && task.prompt.trim().length > 0 && task.machine.trim().length > 0 && task.cwd.trim().length > 0 &&
            (task.readonly || task.permission === 'bypassPermissions')))
          .onClick(() => this.feed.startEditedPlan())
      }.width('100%')
    }.width('100%').height('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.page, bottom: this.editorInset + Tokens.page }).alignItems(HorizontalAlign.Start)
      .id(this.editorNodeId).onAreaChange(() => this.measureEditor())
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
            onAppear: () => { this.editorReady = true; this.measureEditor(); }, onDisappear: () => this.editorReady = false,
            onWillDismiss: () => this.feed.cancelPlanEdit()
          })
      } else if (this.item) {
        if (this.detailOnly) {
          Column() { this.activity(this.item) }.width('100%')
            .bindSheet($$this.feed.editing, this.planEditor(), {
              title: { title: tr('assistant_feed_edit_plan') }, height: SheetSize.LARGE, showClose: true,
              onAppear: () => { this.editorReady = true; this.measureEditor(); }, onDisappear: () => this.editorReady = false,
            onWillDismiss: () => this.feed.cancelPlanEdit()
            })
        } else this.activity(this.item)
      }
      Column().width(0).height(0).bindSheet($$this.boardOpen,this.taskBoard(),{height:'97.4%',preferType:SheetType.BOTTOM,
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
      Column().width(0).height(0).bindSheet($$this.enlargedImageOpen, this.enlargedImageSheetBuilder(), {
        height: SheetSize.LARGE,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.enlargedImageOpen = false;
          this.enlargedImageKey = '';
          this.enlargedImageUrl = '';
        }
      })
    }.width('100%')
  }
}
