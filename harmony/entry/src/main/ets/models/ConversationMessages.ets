import { ConversationFrame, ConversationLine, ConversationTranscriptReading } from './ConversationTranscriptReading';
import { DeviceLookColorSet } from '../core/DeviceLook';
import { ConversationMarkdownCache } from '../core/Markdown';
import type { UIContext } from '@kit.ArkUI';
import { LengthMetrics } from '@kit.ArkUI';
import { i18n } from '@kit.LocalizationKit';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { DeviceLook } from './DeviceLook';
import { AgentEventDisplay, sessionIssueDisplay } from '../core/AgentEvents';
import { transcriptRecord } from '../core/Domain';
import type { JsonObject, TranscriptItem, ToolTurnProjection, WorkInspectionStep } from '../core/Domain';
import { onlyPlanUpdates, planPinned, planPosition } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import { ConversationRevisionLease, restoreAcknowledgedSessionDraft } from '../core/ConversationRevisionLease';
import { SessionRevision, SessionRevisionOutcome } from './SessionRevision';
import type { BranchBannerState, BranchSwitcherState, RewindEligibility, TailDisclosureState } from '../core/RewindEdit';
import { conversationImageEntries, conversationImageKey } from '../core/MessageImageGallery';
import type { MessageImageGalleryEntry } from '../core/MessageImageGallery';
import { offersReplyTranslation, ttsLocaleForTarget } from '../core/ReplyTranslation';
import { replyTranslationStore, ReplyTranslationEntry, ReplyTranslationStore } from './ReplyTranslationStore';
import { AssistantFeedModel, resolveFeedPlan } from './AssistantFeed';
import { directStartFeedIds } from '../core/AssistantDispatch';
import { common } from '@kit.AbilityKit';
import { mergeConversationTimeline, reconcileTimelineRows, TimelineMessage, TimelineEntry, TimelineCard, TimelinePositionIndex } from '../core/ConversationTimeline';
import { ClientModel } from './ClientModel';
import { ChatMessage, Decision, ResourceRow, Wire } from './Wire';
import { EngineStretchesLoader } from './EngineStretches';
import type { ModelChangeCandidateLine, ModelChangePoint, RefusalFallbackMeta } from '../core/EngineSwitch';
import { markModelChanges } from '../core/EngineSwitch';
import { lineSummaryViewKey } from '../core/PinnedProgressModel';
import { contextMeter } from '../core/ModelDisplay';
import { extractFeedViewId, placeCardReplies } from '../core/CardReplyPlace';
import type { CardReplyPlacementItem, CardReplyPlacementPlan, CardReplyTimelineEntry } from '../core/CardReplyPlace';
import { splitSentQuotes } from '../core/SentQuotes';
import type { SentQuotesSplit } from '../core/SentQuotes';
import { codexWaitingComputerName, isCodexWaitingSession } from '../core/CodexWaiting';
import { collectMissingReplyCatalogIds, computeMessageExchangeUsages, fetchCatalogPricesForIds, resolveEffectiveReplyUsage } from './ConversationWave38Support';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import type { ClientViewLease } from './ClientModel';
import { Motion } from '../design/Motion';
import { Haptics } from '../platform/Haptics';
import { shownSessionCloseout, stripCloseoutBlock } from '../core/Closeout';
import { ChildCard, ChildRowInput, PlacementMessage, childCardsOf, placeChildCards } from '../core/ChildCards';
import { parseSessionSubagents, parseSessionWorkflows, shownWorkflows } from '../core/WorkflowCards';
import type { SubagentItem, WorkflowRun } from '../core/WorkflowCards';
import { hidesBotmuxSentinel, isBotmuxSessionData, parseBotmuxExternalTrigger } from '../core/BotmuxPresentation';
import type { BotmuxExternalTrigger } from '../core/BotmuxPresentation';
import { evaluateBubbleFold } from '../core/BubbleFold';
import type { BubbleFoldDecision } from '../core/BubbleFold';
import { isVerifiedStarSource } from '../core/StarredMessages';
import type { StarredSource } from '../core/StarredMessages';
import { StarredStore } from './StarredStore';
import { DiagnosticLineLike, ExchangeReplyUsageLookup, ModelListPrice, ReplyTokenUsage, SessionContextDiagnostic,
  chatTrace, extractSessionContextDiagnostic, findAdjacentUserTurnIndex, findFirstUnreadLineIndex, replyUsageFooterLabel } from '../core/ChatDiagnostics';
import { nativeReadAloud, NativeReadAloudController } from '../platform/NativeReadAloud';

// Long disclosures participate in the transcript's own virtual list. Only nearby batches acquire ArkUI nodes.
const workBatchSize: number = 6;
export const inlineWorkLimit: number = 18;

interface MessageHost {
  workflowsForWork: (work: ToolTurnProjection) => WorkflowRun[];
  subagentsForWork: (work: ToolTurnProjection) => SubagentItem[];
  activityFeed: (visibleFeed: Record<string, Object>[], directStartIds: Set<string>) => Record<string, Object>[];
  displayLines: (styled: ConversationLine[]) => ConversationLine[];
  model: () => ClientModel;
  feed: () => AssistantFeedModel;
  active: () => boolean;
  mounted: () => boolean;
  reading: () => ConversationTranscriptReading;
  environment: () => NativeEnvironment;
  availableWidth: () => number;
  revisions: () => SessionRevision;
  engineStretches: () => EngineStretchesLoader;
  dismissedNextStep: () => string;
  look: () => DeviceLook;
  starred: () => StarredStore;
  readAloud: () => NativeReadAloudController;
  getUIContext: () => UIContext | undefined;
  isAssistantConversationRow: () => boolean;
}

// Row state belongs to the conversation, not a recycled native list item.
@ObservedV2
export class ConversationMessages {
  private readonly host: MessageHost;
  constructor(host: MessageHost) { this.host = host; }

  @Trace private translationStore: ReplyTranslationStore = replyTranslationStore;
  @Trace viewingHistory: boolean = false;
  @Trace branchBanner: BranchBannerState | null = null;
  @Trace branchPartial: boolean = false;
  @Trace branchSwitchers: Record<string, BranchSwitcherState> = {};
  @Trace tailDisclosure: TailDisclosureState | null = null;
  @Trace lines: ConversationLine[] = [];
  @Trace imageGallery: MessageImageGalleryEntry[] = [];
  readonly imageIndices: Map<string, number> = new Map();
  @Trace expanded: string[] = [];
  @Trace unfoldedBubbles: string[] = [];
  @Trace cardReplyPlan: CardReplyPlacementPlan = placeCardReplies([]);
  private quoteSplitCache: WeakMap<ChatMessage, SentQuotesSplit> = new WeakMap<ChatMessage, SentQuotesSplit>();
  private lastBranchMessages: ChatMessage[] = [];
  private lastBranchFeed: Record<string, Object>[] = [];
  private lastBranchBanner: BranchBannerState | null = null;
  private lastBranchSwitchers: Record<string, BranchSwitcherState> = {};
  linesPosVersion: number = 0;
  readonly lineIndexCache: TimelinePositionIndex = new TimelinePositionIndex();
  @Trace replyCostPricesRevision: number = 0;
  readonly replyCostPrices: Map<string, ModelListPrice | null> = new Map();
  private replyCostFetching: Set<string> = new Set();
  private replyUsageLookup: ExchangeReplyUsageLookup | null = null;
  @Trace timeMessageId: string = '';
  @Trace workReady: boolean = false;
  private workTarget: string = '';
  shownPlanReport: string = '';
  private workView: ClientViewLease | undefined;
  @Trace openProcesses: string[] = [];
  @Trace closedSoloGroups: string[] = [];
  private processRevision: number = 0;
  readonly documents: ConversationMarkdownCache = new ConversationMarkdownCache();
  private workBatches: WeakMap<ToolTurnProjection, WorkInspectionStep[][]> = new WeakMap();
  readonly hiddenProcessAnchors: Map<string, string> = new Map();

  get model(): ClientModel { return this.host.model(); }
  get feed(): AssistantFeedModel { return this.host.feed(); }
  get active(): boolean { return this.host.active(); }
  get mounted(): boolean { return this.host.mounted(); }
  get reading(): ConversationTranscriptReading { return this.host.reading(); }
  get environment(): NativeEnvironment { return this.host.environment(); }
  get availableWidth(): number { return this.host.availableWidth(); }
  get revisions(): SessionRevision { return this.host.revisions(); }
  get engineStretches(): EngineStretchesLoader { return this.host.engineStretches(); }
  get dismissedNextStep(): string { return this.host.dismissedNextStep(); }
  get look(): DeviceLook { return this.host.look(); }
  get starred(): StarredStore { return this.host.starred(); }
  get readAloud(): NativeReadAloudController { return this.host.readAloud(); }
  isAssistantConversationRow(): boolean { return this.host.isAssistantConversationRow(); }

  showWelcome(): boolean {
    return this.model.selected.kind === 'conversation' && this.active && this.model.connected && this.model.transcriptHistoryReady &&
      this.model.itemsAnchored && !this.model.itemsPageError &&
      !this.viewingHistory && this.tailDisclosure === null &&
      !this.model.hasMoreMessages && !this.lines.length && !this.model.error && !this.feed.error;
  }
  private cloneMessageWithText(source: ChatMessage, text: string): ChatMessage {
    const copy = new ChatMessage(source.id, source.role, text);
    copy.recaps = source.recaps; copy.terminalRecap = source.terminalRecap; copy.at = source.at; copy.work = source.work;
    copy.toolCount = source.toolCount; copy.thoughtCount = source.thoughtCount; copy.imageId = source.imageId; copy.imageIds = source.imageIds;
    copy.taskBrief = source.taskBrief; copy.userTextClipped = source.userTextClipped; copy.narration = source.narration; copy.queued = source.queued;
    copy.event = source.event; copy.turnChanges = source.turnChanges; copy.turnDuration = source.turnDuration; copy.turnMilliseconds = source.turnMilliseconds;
    copy.processIds = source.processIds; copy.leadIds = source.leadIds; copy.partialProcess = source.partialProcess; copy.liveSummary = source.liveSummary;
    copy.providerRetry = source.providerRetry; copy.nextStep = source.nextStep; copy.itemId = source.itemId; copy.textLang = source.textLang;
    copy.sourceFingerprint = source.sourceFingerprint; copy.ownerTarget = source.ownerTarget; copy.imagePaths = source.imagePaths; copy.filePaths = source.filePaths;
    copy.running = source.running; copy.failed = source.failed; copy.deliveryState = source.deliveryState; copy.held = source.held;
    copy.localOperation = source.localOperation; copy.localImageCount = source.localImageCount; copy.source = source.source;
    copy.branchGroup = source.branchGroup; copy.beforeCompact = source.beforeCompact; copy.retiredSegment = source.retiredSegment;
    copy.historical = source.historical; copy.raw = source.raw;
    return copy;
  }
  private insertTimelinePlan(lines: ConversationLine[], plan: ConversationPlan): void {
    const card = new ConversationLine('plan:' + this.model.target());
    card.plan = plan;
    card.planPinned = planPinned(lines, plan, this.model.turnWorking());
    const anchor = this.reading.readingPlan === card.id ? lines.findIndex((line: ConversationLine): boolean => line.id === this.reading.beforePlan) : -1;
    lines.splice(anchor >= 0 ? anchor + 1 : planPosition(lines, plan.sourceId, card.planPinned), 0, card);
  }
  syncTimeline(): void {
    this.reading.timelinePending = false;
    const rawFeed: JsonObject[] = this.feed.items.map((item: Record<string, Object>): JsonObject => item as Object as JsonObject);
    const view = this.revisions.branchView(rawFeed);
    const keepBranchWhileLoading = !view.viewing_history && this.revisions.branchLoading && this.lastBranchMessages.length > 0;
    this.viewingHistory = view.viewing_history || keepBranchWhileLoading;
    this.branchBanner = keepBranchWhileLoading ? this.lastBranchBanner : view.banner;
    this.branchPartial = view.partial;
    this.branchSwitchers = keepBranchWhileLoading ? this.lastBranchSwitchers : view.switchers;
    this.tailDisclosure = view.tail_disclosure;

    if (!this.viewingHistory && this.active && this.model.transcriptHistoryReady && this.model.hasMoreMessages) this.model.prefetchOlder();
    let displayMessages: ChatMessage[];
    let displayFeed: Record<string, Object>[];
    if (keepBranchWhileLoading) {
      displayMessages = this.lastBranchMessages;
      displayFeed = this.lastBranchFeed;
    } else if (view.viewing_history) {
      displayMessages = this.model.projectTranscriptItems(view.visible_items, false, true);
      displayFeed = view.visible_feed.map((card: JsonObject): Record<string, Object> => card as Object as Record<string, Object>);
      this.lastBranchMessages = displayMessages;
      this.lastBranchFeed = displayFeed;
      this.lastBranchBanner = view.banner;
      this.lastBranchSwitchers = view.switchers;
    } else {
      this.lastBranchMessages = []; this.lastBranchFeed = []; this.lastBranchBanner = null; this.lastBranchSwitchers = {};
      displayMessages = this.model.messages;
      displayFeed = this.feed.items;
      if ((this.revisions.editState === 'rewinding' || this.revisions.editState === 'sending' || this.revisions.editState === 'send_failed') &&
        this.revisions.editItemId) {
        const editIdx = displayMessages.findIndex((msg: ChatMessage): boolean => msg.itemId === this.revisions.editItemId);
        const editedText = this.revisions.editOptimisticText || this.revisions.editText;
        if (editIdx >= 0) {
          displayMessages = displayMessages.slice(0, editIdx + 1);
          displayMessages[editIdx] = this.cloneMessageWithText(displayMessages[editIdx], editedText);
        } else {
          // Server already pushed the rewound transcript while phase 2 send is still in flight or failed:
          // keep a synthetic tail bubble so Updating / Retry Send stays visible until completed or cancelled.
          const pending = new ChatMessage('edit-pending:' + this.revisions.editItemId, 'user', editedText);
          pending.itemId = this.revisions.editItemId;
          pending.ownerTarget = this.model.target();
          displayMessages = displayMessages.concat([pending]);
        }
      }
      if (this.model.selected.kind === 'session') {
        const stretchProj = this.engineStretches.project(
          this.model.selected.session || this.model.selected.id,
          this.model.transcriptItems(),
          (items: readonly TranscriptItem[], running: boolean, historical: boolean): ChatMessage[] => this.model.projectTranscriptItems(items, running, historical)
        );
        if (stretchProj.messages.length > 0) {
          displayMessages = stretchProj.messages.concat(displayMessages);
        }
      }
    }

    this.imageGallery = conversationImageEntries(displayMessages, this.model.target());
    this.imageIndices.clear();
    this.imageGallery.forEach((entry: MessageImageGalleryEntry, index: number): void => { this.imageIndices.set(entry.key, index); });
    const messages = new Map<string, ChatMessage>(), cards = new Map<string, Record<string, Object>>();
    const inputs: TimelineMessage[] = displayMessages.map((message: ChatMessage): TimelineMessage => {
      messages.set(message.id, message); return { id: message.id, role: message.role, at: message.at };
    });
    const visibleFeed = displayFeed.filter((item: Record<string, Object>): boolean => {
      const kind = Wire.text(item, 'kind');
      return kind !== 'today' &&
        (view.viewing_history || !this.model.feedInBackground(kind, Date.parse(Wire.text(item, 'at'))));
    });
    const planIndex = this.feed.plans as Record<string, Record<string, Object>>;
    const directStartIds = directStartFeedIds(visibleFeed, (item: Record<string, Object>): Record<string, Object> | undefined =>
      resolveFeedPlan(item, planIndex, Wire.text(item, 'conversation', this.feed.conversationId)));
    const activities: TimelineCard[] = this.host.activityFeed(visibleFeed, directStartIds)
      .map((item: Record<string, Object>): TimelineCard => { const id = Wire.text(item, 'id'), stamp = Date.parse(Wire.text(item, 'at')); cards.set(id, item); return { id: id, at: Number.isFinite(stamp) ? stamp : 0 }; });
    const lines = mergeConversationTimeline(inputs, activities).map((entry: TimelineEntry): ConversationLine => new ConversationLine(entry.id, messages.get(entry.messageId), cards.get(entry.cardId)));
    const report = transcriptRecord(this.currentSessionData?.plan);
    this.shownPlanReport = JSON.stringify(report ?? null);
    const plan = view.viewing_history ? undefined : this.model.executionPlan(report);
    if (plan) this.insertTimelinePlan(lines, plan);
    if (!view.viewing_history) this.model.personaQuestions.forEach((request: Decision): void => {
      lines.push(new ConversationLine('persona-question:' + request.id, undefined, undefined, request));
    });
    if ((!plan || this.reading.readingPlan !== 'plan:' + this.model.target()) && this.reading.readingPlan) this.reading.setPlanReading(this.reading.readingPlan, false);
    const baseVisible = lines.filter((line: ConversationLine): boolean =>
      (line.message?.id !== this.dismissedNextStep || !!line.message?.nextStep?.selected) &&
      !onlyPlanUpdates(line.message?.work));
    const rawUsageItems = view.viewing_history ? view.visible_items : this.model.transcriptItems();
    this.replyUsageLookup = computeMessageExchangeUsages(rawUsageItems);
    const styled = this.insertModelChangeDividers(this.virtualWorkLines(this.processLines(baseVisible, plan)));
    this.cardReplyPlan = placeCardReplies(styled.map((line: ConversationLine): CardReplyTimelineEntry => {
      const m = line.message, user = m?.role === 'user';
      return { lineId: line.id, role: m ? m.role : (line.card ? 'card' : ''), messageId: m?.id,
        cardViewId: line.card ? extractFeedViewId(line.card) : undefined,
        cardItemId: m && m.role === 'assistant' && m.itemId ? m.itemId : undefined,
        cardReply: user && m ? this.model.cardReplyFor(m) : undefined,
        inOutbox: m ? !!(m.held || m.failed || m.localOperation || (m.deliveryState && m.deliveryState !== 'done')) : false,
        editing: m ? (this.revisions.editState === 'editing' && !!m.itemId && m.itemId === this.revisions.editItemId) : false,
        hasForward: m ? this.model.sentForwards(m).length > 0 : false,
        hasOtherSource: m ? !!this.model.sentOtherSourceTitle(m) : false,
        hasMedia: m ? (m.imagePaths.length > 0 || m.imageIds.length > 0 || !!m.imageId || m.filePaths.length > 0) : false,
        hasQuotes: user && m ? this.quoteSplit(m).hasQuotes : false };
    }));
    const display = this.host.displayLines(styled);
    for (let i = 0; i < display.length; i++) {
      const line = display[i];
      const attached = this.cardReplyPlan.attachedByCardLineId.get(line.id);
      line.cardReplyAttachedKey = attached ? attached.map((item: CardReplyPlacementItem): string => item.messageId + ':' + item.viewId).join(',') : '';
      const receipt = line.message ? this.cardReplyPlan.receiptByMessageId.get(line.message.id) : undefined;
      line.cardReplyReceiptKey = receipt ? receipt.viewId + ':' + receipt.targetLineId : '';
      line.summaryViewKey = !view.viewing_history && line.card ? lineSummaryViewKey(line.card, this.feed.views, this.feed.conversationId, this.feed.viewBlocks) : '';
    }
    this.reading.markLatest(display);
    this.prefetchReplyCatalogPrices(displayMessages);
    const place = this.reading.readingPlace(), placed = place ? this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', place.id) : -1;
    if (reconcileTimelineRows(this.lines, display, ConversationLine.same)) this.linesPosVersion++;
    const traceKey = this.model.target();
    if (chatTrace.isEnabled(traceKey)) chatTrace.noteLines(traceKey, display.length, this.model.turnWorking());
    this.reading.restoreRelationAnchor();
    this.reading.keepReadingPlace(place, placed);
    this.reading.pinLatest();
    this.reading.followReading();
  }
  private extractRefusalFallbackMeta(line: ConversationLine): RefusalFallbackMeta | undefined {
    const eventItem = line.message?.event;
    if (!eventItem) return undefined;
    const refusal = transcriptRecord(eventItem.model_refusal);
    if (!refusal) return undefined;
    const textField = (key: string): string => {
      const value = refusal[key];
      return typeof value === 'string' ? value : '';
    };
    return {
      originalModel: textField('original_model'),
      fallbackModel: textField('fallback_model'),
      category: textField('category'),
      subtype: textField('subtype'),
      explanation: textField('explanation'),
      text: textField('text')
    };
  }

  private insertModelChangeDividers(lines: ConversationLine[]): ConversationLine[] {
    if (lines.length < 1) return lines;
    const candidates: ModelChangeCandidateLine[] = lines.map((line: ConversationLine): ModelChangeCandidateLine => ({
      id: line.id,
      role: line.message ? line.message.role : (line.card ? 'card' : line.decision ? 'decision' : ''),
      startsExchange: !!line.processReply || line.message?.role === 'work' || !!line.message?.engineSwitch,
      inFoldedRound: false,
      isSupervisionOrRecap: !!line.decision || line.message?.role === 'recap' || !!line.card,
      isUserNoticeOrImages: line.message?.role === 'user' && !line.message.text && (line.message.imagePaths.length > 0 || !!line.message.imageId),
      replyModel: line.message?.role === 'assistant' ? line.message.replyModel : '',
      replySeq: line.message?.role === 'assistant' ? line.message.replySeq : 0,
      refusalFallback: this.model.selected.kind === 'conversation' ? this.extractRefusalFallbackMeta(line) : undefined
    }));
    if (this.model.selected.kind === 'session') {
      for (let i = 0; i < lines.length; i++) {
        const meta = this.extractRefusalFallbackMeta(lines[i]);
        if (meta) candidates[i].refusalFallback = meta;
      }
    }
    // Ordinary switches are attributed to the next reply, never to a separate timeline row.
    const marks = markModelChanges(candidates).filter((point: ModelChangePoint): boolean => !!point.hasRefusal);
    if (!marks.length) return lines;
    const mergedNoticeIds = new Set<string>();
    for (let m = 0; m < marks.length; m++) {
      if (marks[m].mergedNoticeLineId) mergedNoticeIds.add(marks[m].mergedNoticeLineId!);
    }
    const out: ConversationLine[] = [];
    let markIdx = 0;
    for (let i = 0; i < lines.length; i++) {
      while (markIdx < marks.length && marks[markIdx].before && marks[markIdx].lineIndex === i) {
        const mc = new ConversationLine(marks[markIdx].id);
        mc.modelChange = marks[markIdx];
        out.push(mc);
        markIdx++;
      }
      if (!mergedNoticeIds.has(lines[i].id)) {
        out.push(lines[i]);
      }
      while (markIdx < marks.length && !marks[markIdx].before && marks[markIdx].lineIndex === i) {
        const mc = new ConversationLine(marks[markIdx].id);
        mc.modelChange = marks[markIdx];
        out.push(mc);
        markIdx++;
      }
    }
    return out;
  }
  private virtualWorkLines(lines: ConversationLine[]): ConversationLine[] {
    const result: ConversationLine[] = [];
    for (const header of lines) {
      result.push(header);
      const message = header.message, work = message?.work;
      if (!message || !work || work.inspectionSteps.length <= inlineWorkLimit) continue;
      const open = header.soleProcessGroup ? !this.closedSoloGroups.includes(message.id) : this.expanded.includes(message.id);
      if (!open) continue;
      let batches = this.workBatches.get(work);
      if (!batches) {
        const rows = work.inspectionSteps;
        batches = [];
        for (let i = 0; i < rows.length; i += workBatchSize) batches.push(rows.slice(i, i + workBatchSize));
        this.workBatches.set(work, batches);
      }
      header.workBatch = batches[0]; header.joinsNext = batches.length > 1;
      for (let i = 1; i < batches.length; i++) {
        const batch = batches[i];
        const id = 'work-batch:' + JSON.stringify([header.readingId, batch[0].kind, batch[0].id]);
        const line = new ConversationLine(id, message);
        line.readingId = id; line.workBatch = batch; line.continuation = true; line.joinsNext = i + 1 < batches.length;
        result.push(line);
      }
    }
    return result;
  }
  private processLines(lines: ConversationLine[], plan?: ConversationPlan): ConversationLine[] {
    const owners = new Map<string, ChatMessage>(), leads = new Map<string, ChatMessage>();
    for (const line of lines) {
      const reply = line.message;
      if (reply?.processIds) {
        for (const id of reply.processIds) owners.set(id, reply);
        for (const id of reply.leadIds ?? []) leads.set(id, reply);
      }
    }
    this.hiddenProcessAnchors.clear();
    const counts = new Map<string, number>(), visibleProcess = new Set<string>();
    for (const line of lines) {
      const owner = line.message && owners.get(line.message.id);
      if (!owner) continue;
      visibleProcess.add(owner.itemId);
      if (line.message?.work) counts.set(owner.itemId, (counts.get(owner.itemId) ?? 0) + 1);
    }
    const planOwner = plan?.sourceId ? this.model.messages.find((m: ChatMessage): boolean =>
      !!m.work?.inspectionSteps.some((step: WorkInspectionStep): boolean => step.id === plan.sourceId)) : undefined;
    const shown = new Set<string>(), hidden = new Set<string>(), result: ConversationLine[] = [];
    const addHeader = (reply: ChatMessage): void => {
      if (shown.has(reply.itemId)) return;
      const header = new ConversationLine('process:' + reply.itemId);
      header.processReply = reply; result.push(header); shown.add(reply.itemId);
    };
    for (const line of lines) {
      const lead = line.message && leads.get(line.message.id);
      if (lead && visibleProcess.has(lead.itemId)) addHeader(lead);
      // A pinned plan has left its update, so it neither folds nor hides with the process of that turn.
      const owner = owners.get(line.message?.id || (line.plan && !line.planPinned ? planOwner?.id || '' : ''));
      if (owner) {
        const key = owner.itemId;
        if (line.plan && !visibleProcess.has(key) && !(owner.partialProcess && this.model.hasMoreMessages)) continue;
        if (owner.leadIds?.length) addHeader(owner);
        if (!this.openProcesses.includes(key)) {
          hidden.add(key); this.hiddenProcessAnchors.set(line.readingId, 'process:' + key);
          if (line.plan && this.reading.readingPlan === line.id) this.reading.setPlanReading(line.id, false);
          continue;
        }
        addHeader(owner);
        line.soleProcessGroup = !!line.message?.work && counts.get(key) === 1;
      }
      const reply = line.message;
      if (reply && (hidden.has(reply.itemId) || (reply.partialProcess && this.model.hasMoreMessages))) addHeader(reply);
      line.hasProcess = !!reply && shown.has(reply.itemId);
      result.push(line);
    }
    return result;
  }
  toggleProcess(reply: ChatMessage): void {
    if (!this.active || reply.ownerTarget !== this.model.target()) return;
    const opening = !this.openProcesses.includes(reply.itemId);
    const revision = ++this.processRevision, epoch = this.reading.readingEpoch, motion = this.reading.readingMotion;
    const headerId = 'process:' + reply.itemId;
    const nativeIndex = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', headerId) + this.reading.readingPrefix();
    let offset: number = Number.NaN;
    try { offset = this.reading.scroller.getItemRect(nativeIndex).y; } catch (_) {}
    this.reading.holdWorkReading((): void => {
      if (opening) {
        this.reading.atEnd = false;
        this.openProcesses = this.openProcesses.concat([reply.itemId]);
      } else this.openProcesses = this.openProcesses.filter((id: string): boolean => id !== reply.itemId);
      this.syncTimeline();
    });
    if (!opening) return;
    const isOpen = (): boolean => this.mounted && this.active && epoch === this.reading.readingEpoch && this.openProcesses.includes(reply.itemId);
    void this.model.expandTurnProcess(reply, isOpen).then((): void => {
      if (!isOpen()) return;
      const restore = new ConversationFrame((): void => {
        if (!isOpen() || this.processRevision !== revision || this.reading.readingMotion !== motion || !Number.isFinite(offset)) return;
        const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', headerId);
        if (index < 0) return;
        try {
          const nativeIndex = this.reading.readingPrefix() + index, rect = this.reading.scroller.getItemRect(nativeIndex);
          if (!rect.height || Math.abs(rect.y - offset) > Tokens.hairline) {
            this.reading.scroller.scrollToIndex(nativeIndex, false, ScrollAlign.START, {extraOffset:LengthMetrics.vp(-offset)});
          }
        } catch (_) { /* The native list may have detached after expansion. */ }
      });
      try { this.host.getUIContext()?.postFrameCallback(restore); } catch (_) { /* The view has detached. */ }
    });
  }
  processLabel(reply: ChatMessage): string {
    const ms = reply.turnMilliseconds;
    if (ms === undefined || !Number.isFinite(ms) || ms < 0) return tr('turn_process');
    const sec = Math.floor(ms / 1000), min = Math.floor(sec / 60);
    const key = min >= 60 ? 'turn_elapsed_hours' : min ? 'turn_elapsed_minutes' : ms > 0 && ms < 1000 ? 'turn_elapsed_short' : 'turn_elapsed_seconds';
    return tr(key).replace('{h}', String(Math.floor(min / 60))).replace('{m}', String(min % 60)).replace('{s}', String(sec % 60));
  }
  async syncWork(): Promise<void> {
    const target = this.model.target();
    if (this.workTarget === target && this.workView?.valid()) return;
    const lease = this.model.captureView('work:' + target);
    this.workTarget = target; this.workView = lease; this.workReady = false; this.expanded = [];
    try {
      const value = await lease.read();
      if (value && this.workView === lease && lease.valid()) this.expanded = Wire.strings(Wire.parse(value), 'expanded');
    } catch (_) { /* Unreadable preferences start folded. */ }
    if (this.workView === lease && lease.valid()) this.workReady = true;
  }
  private toggleWork(message: ChatMessage): void {
    const lease = this.workView, id = message.id;
    if (!this.active || !this.workReady || !lease?.valid() || message.ownerTarget !== this.model.target() || this.workTarget !== message.ownerTarget) return;
    this.expanded = this.expanded.includes(id) ? this.expanded.filter((value: string): boolean => value !== id) : this.expanded.concat([id]);
    lease.write(JSON.stringify(Wire.payload(['expanded'], [this.expanded]))).catch((): void => {
      if (this.workView === lease && lease.valid()) this.model.error = 'cache_unavailable';
    });
    if (this.expanded.includes(id)) this.model.expandWork(message);
  }
  retireWork(): void {
    this.workView = undefined;
    this.workTarget = '';
  }

  toggleWorkGroup(line: ConversationLine): void {
    const message = line.message!;
    if (!line.soleProcessGroup) { this.toggleWork(message); return; }
    if (this.closedSoloGroups.includes(message.id)) {
      this.closedSoloGroups = this.closedSoloGroups.filter((id: string): boolean => id !== message.id);
      void this.model.expandWork(message);
    } else this.closedSoloGroups = this.closedSoloGroups.concat([message.id]);
  }

  @Computed get bubbleColors(): DeviceLookColorSet {
    const palette = this.look.palette(this.model.style);
    return this.environment.dark ? palette.dark : palette.light;
  }
  @Computed get bubbleMaximum(): number {
    return Math.max(Tokens.touch, Math.min(this.availableWidth, Tokens.readingMax) - Tokens.page * 2 - Tokens.touch);
  }
  messageMaximum(message: ChatMessage): number {
    const hasAttachments = message.imagePaths.length > 0 || message.imageIds.length > 0 || !!message.imageId || message.filePaths.length > 0;
    return this.bubbleMaximum + (hasAttachments ? Tokens.touch - Tokens.section : 0);
  }
  @Computed get markdownWorkspace(): string {
    const row = this.model.selected;
    return row.machine ? row.path || Wire.text(row.data(), 'cwd') : '';
  }

  @Computed get currentSessionData(): JsonObject | undefined {
    if (this.model.selected.kind !== 'session') return undefined;
    const row = this.model.sessions.find((item: ResourceRow): boolean => item.machine === this.model.selected.machine &&
      (item.session || item.id) === (this.model.selected.session || this.model.selected.id)) || this.model.selected;
    return row.data() as Object as JsonObject;
  }
  @Computed get sessionWorkflows(): WorkflowRun[] {
    return parseSessionWorkflows(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get visibleHeaderWorkflows(): WorkflowRun[] {
    return shownWorkflows(this.sessionWorkflows);
  }
  // The child sessions folded under this one (core/ChildCards.ts): rows read only when the session list changes, placed per exchange.
  @Computed get childCardRows(): ChildCard[] {
    const selected = this.model.selected, sid = selected.session || selected.id;
    if (selected.kind !== 'session') return [];
    const rows = this.model.sessions.filter((r: ResourceRow): boolean => r.raw.includes(sid))
      .map((r: ResourceRow): ChildRowInput => ({
        machine: r.machine, session: r.session || r.id, title: r.title, state: r.state, data: r.data()
      }));
    const agents = new Set<string>(this.sessionSubagents.map((a: SubagentItem): string => a.session_id));
    return childCardsOf(rows, selected.machine, sid, agents);
  }
  @Computed get childCardPlaces(): Map<string, ChildCard[]> {
    const rows = this.childCardRows.length ? this.model.messages.map((m: ChatMessage): PlacementMessage =>
      ({ id: m.id, role: m.role, at: m.at })) : [];
    return placeChildCards(rows, this.childCardRows, !this.model.hasMoreMessages);
  }
  @Computed get sessionSubagents(): SubagentItem[] {
    return parseSessionSubagents(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get showsCloseoutCard(): boolean {
    if (this.model.selected.kind !== 'session' || this.model.turnWorking()) return false;
    return !!shownSessionCloseout(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get lastAssistantLineId(): string {
    for (let i = this.lines.length - 1; i >= 0; i--) {
      const candidate = this.lines[i]?.message;
      if (!candidate) continue;
      if (candidate.role === 'user' || candidate.event?.supervision_user === true) break;
      if (candidate.role === 'assistant' && !candidate.narration) return candidate.id;
    }
    return '';
  }
  @Computed get isBotmuxSession(): boolean {
    if (this.model.selected.kind !== 'session') return false;
    return isBotmuxSessionData(this.currentSessionData as Object as Record<string, Object> | undefined) ||
      this.model.messages.some((m: ChatMessage): boolean => !!m.botmux);
  }
  @Computed get botmuxExternalTrigger(): BotmuxExternalTrigger | undefined {
    return parseBotmuxExternalTrigger(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  workflowsForWork(work: ToolTurnProjection): WorkflowRun[] { return this.host.workflowsForWork(work); }
  subagentsForWork(work: ToolTurnProjection): SubagentItem[] { return this.host.subagentsForWork(work); }
  @Computed get sessionIssue(): AgentEventDisplay | undefined {
    if (!this.currentSessionData) return undefined;
    return sessionIssueDisplay(this.currentSessionData, tr);
  }
  @Computed get issueEchoId(): string {
    const issue = this.sessionIssue;
    if (!issue) return '';
    const last = this.model.messages.filter((m: ChatMessage): boolean => m.role === 'assistant' || m.role === 'user' || m.event?.kind === 'provider_error').pop();
    if (!last || last.role === 'user') return '';
    const text = last.event?.kind === 'provider_error' ? last.event.text : last.text;
    if (!text) return '';
    if (text.trim() === issue.body.trim()) return last.id;
    // The Hub prefixes the recorded Codex failure but stores the unprefixed session error.
    return last.event?.kind === 'provider_error' && text.trim().replace(/^API Error:\s*/i, '') === issue.body.trim()
      ? last.id : '';
  }
  @Computed get replySession(): JsonObject | undefined {
    if (this.viewingHistory || !this.model.connected) return undefined;
    return this.model.revisionSessionRow().data() as Object as JsonObject;
  }

  private liveSelectedRow(): ResourceRow | undefined {
    const selected = this.model.selected;
    if (!selected || !selected.id) return undefined;
    const targetSession = selected.session || selected.id;
    const pool = selected.kind === 'conversation' ? this.model.conversations : this.model.sessions;
    const matched = pool.find((row: ResourceRow): boolean =>
      (row.session || row.id) === targetSession &&
      (!selected.machine || row.machine === selected.machine) &&
      (!selected.manager || row.manager === selected.manager)
    );
    return matched || selected;
  }

  @Computed get sessionDiagnostics(): SessionContextDiagnostic | null {
    const source = this.liveSelectedRow();
    if (!source || Wire.bool(source.data(), 'usage_unknown')) return null;
    const result = extractSessionContextDiagnostic(source.data());
    // The composer already owns the context meter. Preserve cache diagnostics without repeating its counts.
    if (!result || this.viewingHistory) return result;
    return result.cacheHitPercent !== null || result.cacheExpired ? result : null;
  }

  sessionDiagnosticText(): string {
    const data = this.sessionDiagnostics;
    if (!data) return '';
    const context = this.viewingHistory ? contextMeter(data.contextTokens, data.contextWindow, tr) : '';
    const cache = data.cacheHitPercent !== null ? tr('context_cache_hit').replace('{rate}', String(data.cacheHitPercent)) :
      (data.cacheExpired ? tr('context_cache_expired') : '');
    return [context, cache].filter((part: string): boolean => !!part).join(' · ');
  }

  private diagnosticLines(): DiagnosticLineLike[] {
    return this.lines.map((line: ConversationLine): DiagnosticLineLike => ({
      id: line.id,
      role: line.message?.role || '',
      at: line.message?.at || 0,
      unread: line.message?.unread === true
    }));
  }
  @Computed get firstUnreadLineId(): string {
    const source = this.liveSelectedRow();
    const seenAtStr = source ? Wire.text(source.data(), 'seen_at') : '';
    const seenAtMs = seenAtStr ? Date.parse(seenAtStr) : 0;
    const idx = findFirstUnreadLineIndex(this.diagnosticLines(), Number.isFinite(seenAtMs) ? seenAtMs : 0);
    return idx >= 0 && idx < this.lines.length ? this.lines[idx].id : '';
  }

  @Computed get userTurnCount(): number {
    let count = 0;
    for (const line of this.lines) {
      if (line.message?.role === 'user') count++;
    }
    return count;
  }

  jumpToUserTurn(direction: -1 | 1): void {
    const anchor = Math.max(0, this.reading.firstVisibleIndex - this.reading.readingPrefix());
    const idx = findAdjacentUserTurnIndex(this.diagnosticLines(), anchor, direction);
    if (idx < 0) return;
    Haptics.tap();
    try {
      this.reading.atEnd = false;
      this.reading.scroller.scrollToIndex(this.reading.readingPrefix() + idx, !this.environment.reduceMotion, ScrollAlign.START);
    } catch (_) {}
  }
  isCodexWaiting(): boolean {
    if (this.model.selected.kind !== 'session') return false;
    const row = this.liveSelectedRow() ?? this.model.selected;
    return isCodexWaitingSession(row.data(), row.state);
  }
  codexWaitingComputer(): string {
    return codexWaitingComputerName(this.model.machineName(this.model.selected.machine), tr('codex_waiting_computer_fallback'));
  }
  @Trace revisionResult: string = '';
  @Trace revisionCacheError: string = '';
  private revisionKey: string = '';
  private revisionVersion: number = -1;
  private revisionContextKey: string = '';
  revisionVisibilityRevision: number = 0;
  private revisionMenuLease: ConversationRevisionLease | undefined = undefined;
  syncRevision(): void {
    if (!this.active || !this.model.connected || !this.model.isChat()) {
      if (this.revisionContextKey) this.invalidateRevisionMenuContext();
      this.revisionContextKey = '';
      this.revisions.hide(); this.revisionKey = ''; return;
    }
    const key = JSON.stringify([this.model.connectionGeneration(), this.model.scope(), this.model.target()]);
    if (key !== this.revisionContextKey) {
      this.revisionContextKey = key;
      this.invalidateRevisionMenuContext();
    }
    if (key !== this.revisionKey) {
      this.revisionKey = key; this.revisionResult = ''; this.revisionCacheError = '';
      this.revisions.open(this.model, this.model.selected, this.model.transcriptItems(), true, this.model.transcriptHistory(), this.model.tailBranches);
      this.revisionVersion = this.model.transcriptVersion;
    } else if (this.revisionVersion !== this.model.transcriptVersion) {
      this.revisions.updateItems(this.model.transcriptItems(), this.model.transcriptHistory(), this.model.tailBranches);
      this.revisionVersion = this.model.transcriptVersion;
    }
  }
  async submitInPlaceEdit(): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const ok = await this.revisions.submitEdit();
    if (ok && this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target) {
      Haptics.success();
      owner.loadChat(owner.selected).catch((): void => {});
    }
  }
  async retryInPlaceEditSend(): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const ok = await this.revisions.retryEditSend();
    if (ok && this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target) {
      Haptics.success();
      owner.loadChat(owner.selected).catch((): void => {});
    }
  }
  retireRevision(): void {
    this.invalidateRevisionMenuContext();
    this.revisionContextKey = '';
    this.revisions.hide();
    this.revisionKey = '';
  }
  private invalidateRevisionMenuContext(): void { this.revisionVisibilityRevision++; this.revisionMenuLease = undefined; }
  captureRevisionMenuLease(message: ChatMessage): void {
    this.revisionMenuLease = undefined;
    const id = message.itemId, target = this.model.target(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    if (!id || message.ownerTarget !== target || !this.active || !this.model.connected || !this.model.isChat() ||
      !this.model.owns(generation, scope) || !this.revisions.isCurrent()) return;
    const fingerprint = this.revisions.fingerprint(id);
    if (!fingerprint || (!this.revisions.canFork(id) && !this.revisions.canRewind(id))) return;
    this.revisionMenuLease = new ConversationRevisionLease(this.model, generation, scope, target, this.revisionVisibilityRevision,
      id, fingerprint, message.ownerTarget);
  }
  revisionOwnerCurrent(lease: ConversationRevisionLease, message: ChatMessage): boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const currentSession = this.revisions.isCurrent() && this.model.owns(lease.generation, lease.scope);
    return lease.owns(this.model, this.active, this.model.connected, this.model.demo, generation, scope, target,
      this.revisionVisibilityRevision, message.itemId, message.ownerTarget, currentSession);
  }
  revisionLeaseCurrent(lease: ConversationRevisionLease, message: ChatMessage): boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const currentSession = this.revisions.isCurrent() && this.model.owns(lease.generation, lease.scope);
    return lease.matches(this.model, this.active, this.model.connected, this.model.demo, generation, scope, target,
      this.revisionVisibilityRevision, message.itemId, this.revisions.fingerprint(lease.itemId), message.ownerTarget, currentSession);
  }
  takeRevisionMenuLease(message: ChatMessage): ConversationRevisionLease | undefined {
    const lease = this.revisionMenuLease;
    this.revisionMenuLease = undefined;
    return lease && this.revisionLeaseCurrent(lease, message) ? lease : undefined;
  }
  async restoreRevisionDraft(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    await restoreAcknowledgedSessionDraft(this.model, outcome, (): boolean => this.revisionOwnerCurrent(lease, message), (): void => {
      this.revisionCacheError = 'cache_unavailable';
    });
  }
  async finishRewindDraftConfirmation(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    if (this.revisionOwnerCurrent(lease, message)) await this.restoreRevisionDraft(outcome, lease, message);
    if (this.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch((): void => {});
  }

  messageEligibility(message: ChatMessage): RewindEligibility {
    const empty: RewindEligibility = {
      showEditAction: false,
      actionLabel: 'none',
      canEditInPlace: false,
      canRewind: false,
      canRewindCode: false,
      blockReason: null,
      confirmNotice: null,
    };
    if (this.viewingHistory || message.historical || message.role !== 'user' || !message.itemId ||
      message.ownerTarget !== this.model.target() || message.held || message.failed ||
      (message.localOperation && message.deliveryState !== 'done')) {
      return empty;
    }
    return this.revisions.eligibility(message.itemId);
  }
  switcherForMessage(message: ChatMessage): BranchSwitcherState | undefined {
    const key = message.itemId || message.id;
    return key ? this.branchSwitchers[key] : undefined;
  }
  inlineEditNoticeText(): string {
    const isAssistant = this.revisions.editConfirmNotice === 'assistant_baseline' ||
      this.isAssistantConversationRow();
    const count = this.revisions.editTurnsAfter;
    const baseKey = isAssistant
      ? (count > 0 ? 'edit_notice_assistant_turns' : 'edit_notice_assistant_single')
      : (count > 0 ? 'edit_notice_agent_turns' : 'edit_notice_agent_single');
    let text = tr(baseKey).replace('{count}', String(count));
    if (this.revisions.editHiddenBackgroundTurns > 0) {
      text += ' ' + tr('edit_notice_hidden_turns').replace('{count}', String(this.revisions.editHiddenBackgroundTurns));
    }
    return text;
  }
  starSourceFor(message: ChatMessage): StarredSource | undefined {
    const row = this.model.selected;
    const machine = row.machine;
    const session = row.session || row.id;
    const itemId = message.itemId || message.id;
    if (!machine || !session || !itemId || message.ownerTarget !== this.model.target()) return undefined;
    if (message.role !== 'user' && message.role !== 'assistant') return undefined;
    if (message.held || message.failed || (message.localOperation && message.deliveryState !== 'done')) return undefined;
    const conversation = row.kind === 'conversation' ? 'assistant' : 'agent';
    const source: StarredSource = {
      machine_id: machine,
      session_id: session,
      item_id: itemId,
      conversation: conversation,
      source_fingerprint: message.sourceFingerprint || undefined
    };
    return isVerifiedStarSource(source) ? source : undefined;
  }
  canStarMessage(message: ChatMessage): boolean {
    if (!this.active || !this.model.connected || !this.model.isChat()) return false;
    if (!this.starred.canWriteFor(this.model)) return false;
    if (!message.text.trim()) return false;
    return this.starSourceFor(message) !== undefined;
  }
  isMessageStarred(message: ChatMessage): boolean {
    void this.starred.indexRevision;
    const source = this.starSourceFor(message);
    if (!source) return false;
    return this.starred.isStarred(this.model, source);
  }
  isStarPending(message: ChatMessage): boolean {
    void this.starred.pendingRevision;
    const source = this.starSourceFor(message);
    if (!source) return false;
    return this.starred.isPending(this.model, source);
  }
  isTranslationCandidate(message: ChatMessage): boolean {
    return message.role === 'assistant' && !message.narration && !!message.text.trim() &&
      !this.isStreamingMessage(message) && message.ownerTarget === this.model.target();
  }
  translationEntry(message: ChatMessage): ReplyTranslationEntry | undefined {
    if (!this.isTranslationCandidate(message)) return undefined;
    return this.translationStore.entryFor(
      this.model.scope(),
      message.id,
      message.text,
      this.model.replyTranslationTarget(),
      this.viewingHistory || message.historical
    );
  }
  offersInlineTranslateButton(message: ChatMessage): boolean {
    if (!this.isTranslationCandidate(message)) return false;
    const entry = this.translationEntry(message);
    if (entry && (entry.shown || entry.running || !!entry.error)) return true;
    return offersReplyTranslation(message.textLang, this.model.replyTranslationTarget());
  }
  renderedMessageText(message: ChatMessage): string {
    const entry = this.translationEntry(message);
    if (entry && entry.visible) {
      return entry.inPlace ? entry.translatedMarkdown() : entry.bilingualMarkdown();
    }
    if (this.showsCloseoutCard && message.role === 'assistant' && !message.narration && message.id === this.lastAssistantLineId) {
      return stripCloseoutBlock(message.text);
    }
    return message.text;
  }
  extractsTranslationSlots(message: ChatMessage): boolean {
    const entry = this.translationEntry(message);
    return !!(entry && entry.visible && !entry.inPlace);
  }
  copyTextForMessage(message: ChatMessage): string {
    const entry = this.translationEntry(message);
    if (entry && entry.visible) return entry.copiedText();
    return message.text;
  }
  toggleMessageTranslation(message: ChatMessage): void {
    if (!this.isTranslationCandidate(message)) return;
    Haptics.tap();
    this.model.toggleReplyTranslation(
      message.id,
      message.text,
      this.viewingHistory || message.historical
    );
  }
  retryMessageTranslation(message: ChatMessage): void {
    if (!this.isTranslationCandidate(message)) return;
    Haptics.tap();
    this.model.retryReplyTranslation(
      message.id,
      message.text,
      this.viewingHistory || message.historical
    );
  }
  private readAloudTranslationArticleId(message: ChatMessage): string {
    return (message.itemId || message.id) + ':tr';
  }
  isReadingTranslation(message: ChatMessage): boolean {
    return this.readAloud.active && this.readAloud.activeArticleId === this.readAloudTranslationArticleId(message);
  }
  readAloudTranslation(message: ChatMessage): void {
    const entry = this.translationEntry(message);
    if (!entry || !entry.hasSpeakableText) return;
    const articleId = this.readAloudTranslationArticleId(message);
    if (this.readAloud.active && this.readAloud.activeArticleId === articleId) {
      void this.readAloud.stop();
      return;
    }
    const text = entry.speakableText();
    if (!text.trim()) return;
    Haptics.tap();
    const locale = ttsLocaleForTarget(entry.target, text);
    void this.readAloudText(text, this.model.selected.title || tr('persona'), articleId, locale);
  }
  async readAloudText(text: string, title: string, articleId: string, preferredLocale?: string): Promise<void> {
    let ctx: common.Context | undefined;
    try {
      const ui = this.host.getUIContext();
      if (!ui) return;
      ctx = ui.getHostContext() as common.Context | undefined;
    } catch (_) { return; }
    await nativeReadAloud.speak(ctx, text, title, articleId, preferredLocale);
  }
  timeHint(message: ChatMessage): string {
    if (message.role !== 'user' || !(message.at > 0)) return '';
    return tr(this.timeMessageId === message.id ? 'chat_hide_sent_time' : 'chat_show_sent_time');
  }
  displayLanguage(): string | undefined {
    if (this.model.language !== 'default') return this.model.language;
    try { return i18n.System.getSystemLanguage() || undefined; } catch (_) { return undefined; }
  }
  toggleMessageTime(message: ChatMessage): void {
    if (!this.active || !this.timeHint(message) || (message.ownerTarget && message.ownerTarget !== this.model.target())) return;
    this.reading.holdWorkReading((): void => { this.timeMessageId = this.timeMessageId === message.id ? '' : message.id; });
  }
  isStreamingMessage(message: ChatMessage): boolean {
    if (!this.active || message.role !== 'assistant' || !this.lines.length) return false;
    const working = this.model.assistantReplyWorking() || this.model.canStop();
    if (!working) return false;
    for (let i = this.lines.length - 1; i >= 0; i--) {
      const candidate = this.lines[i].message;
      if (candidate && candidate.role === 'assistant') return candidate.id === message.id;
    }
    return false;
  }
  private userBubbleFold(message: ChatMessage, maxBubbleWidth: number): BubbleFoldDecision {
    const typed = this.quoteSplit(message).rest;
    if (message.role !== 'user' || !typed) return { foldable: false, estimatedLines: 1, foldedText: typed };
    return evaluateBubbleFold(typed, maxBubbleWidth, this.environment.fontScale);
  }
  quoteSplit(message: ChatMessage): SentQuotesSplit {
    if (message.role !== 'user') return { hasQuotes: false, onlyQuotes: false, quotes: [], rest: message.text };
    let cached = this.quoteSplitCache.get(message);
    if (!cached) { cached = splitSentQuotes(message.text); this.quoteSplitCache.set(message, cached); }
    return cached;
  }
  cardReplyAttached(lineId: string): readonly CardReplyPlacementItem[] { return this.cardReplyPlan.attachedByCardLineId.get(lineId) || []; }
  cardReplyReceipt(messageId: string): CardReplyPlacementItem | undefined { return this.cardReplyPlan.receiptByMessageId.get(messageId); }
  toggleBubbleFold(id: string): void {
    Haptics.tap();
    const next = this.unfoldedBubbles.includes(id)
      ? this.unfoldedBubbles.filter((entry: string): boolean => entry !== id)
      : this.unfoldedBubbles.concat([id]);
    try {
      Motion.run(this.host.getUIContext(), Motion.layout(this.environment.reduceMotion), (): void => { this.unfoldedBubbles = next; });
    } catch (_) { this.unfoldedBubbles = next; }
  }
  isUserMessageFoldable(message: ChatMessage): boolean {
    return message.role === 'user' && this.userBubbleFold(message, this.messageMaximum(message)).foldable;
  }
  renderedUserMessageText(message: ChatMessage): string {
    const typed = this.quoteSplit(message).rest;
    if (message.role !== 'user' || !typed) return typed;
    const fold = this.userBubbleFold(message, this.messageMaximum(message));
    return !fold.foldable || this.unfoldedBubbles.includes(message.id) ? typed : fold.foldedText;
  }

  effectiveReplyUsage(message: ChatMessage): ReplyTokenUsage | null {
    return resolveEffectiveReplyUsage(message, this.replyUsageLookup);
  }

  private prefetchReplyCatalogPrices(messages: readonly ChatMessage[]): void {
    if (!this.active || !this.model.connected || this.model.demo) return;
    const missing = collectMissingReplyCatalogIds(messages, this.replyCostPrices, this.replyCostFetching, this.replyUsageLookup);
    if (missing.length > 0) void this.fetchCatalogPrices(missing);
  }

  async fetchCatalogPrices(ids: string[]): Promise<void> {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    await fetchCatalogPricesForIds(
      owner,
      ids,
      this.replyCostPrices,
      this.replyCostFetching,
      (): boolean => this.mounted && this.model === owner && owner.owns(generation, scope),
      (): void => { this.replyCostPricesRevision++; }
    );
  }

  replyUsagePillLabel(message: ChatMessage): string {
    void this.replyCostPricesRevision;
    const usage = this.effectiveReplyUsage(message);
    if (!usage) return '';
    return replyUsageFooterLabel(usage, this.isAssistantConversationRow(), tr, this.replyCostPrices, message.replyModel);
  }

  imageKey(message: ChatMessage, kind: string, source: string, index: number = 0): string {
    return conversationImageKey(message.ownerTarget, message.id, kind, source, index);
  }
  imageIndex(message: ChatMessage, kind: string, source: string, index: number = 0): number {
    return this.imageIndices.get(this.imageKey(message, kind, source, index)) ?? -1;
  }
  showsBubble(message: ChatMessage): boolean {
    if (this.bodyKind(message) !== 'text') return false;
    if (message.role === 'user' && this.quoteSplit(message).onlyQuotes) return false;
    return message.role === 'assistant' || message.text.length > 0 || this.cardReplyPlan.outboxBadgeMessageIds.has(message.id);
  }

  bodyKind(message: ChatMessage): 'receipt' | 'activity' | 'editing' | 'hidden' | 'decoded' | 'text' {
    if (message.role === 'user' && this.cardReplyReceipt(message.id)) return 'receipt';
    if (message.role === 'live_activity') return 'activity';
    if (this.revisions.editState === 'editing' && !this.viewingHistory && message.role === 'user' &&
      message.itemId && message.itemId === this.revisions.editItemId) return 'editing';
    if (hidesBotmuxSentinel(message.text, message.role, this.model.botmuxDisplayMode)) return 'hidden';
    if (this.model.botmuxDisplayMode === 'decode' && message.botmux) return 'decoded';
    if (message.taskBrief || message.id === this.issueEchoId) return 'hidden';
    const visible = message.role === 'assistant' ? this.renderedMessageText(message).trim().length > 0 :
      message.text.length > 0 || this.cardReplyPlan.outboxBadgeMessageIds.has(message.id) ||
        this.model.sideRequestFor(message)?.isSideRequest === true;
    return visible ? 'text' : 'hidden';
  }
}
