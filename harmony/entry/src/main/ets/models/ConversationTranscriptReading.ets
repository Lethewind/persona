import { UIContext, FrameCallback, LengthMetrics } from '@kit.ArkUI';
import { bindContinuationReader, retryContinuationScroll } from '../core/ContinuationState';
import type { AgentReadingHeader } from './AgentReadingHeader';
import { isQuestionAnswerUnread, questionEntryKey } from '../core/QuestionReads';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import type { TranscriptItem, WorkInspectionStep } from '../core/Domain';
import type { ConversationPlan } from '../core/ConversationPlan';
import { AssistantFeedModel } from './AssistantFeed';
import { TimelinePositionIndex } from '../core/ConversationTimeline';
import { ClientModel } from './ClientModel';
import { ChatMessage, Decision } from './Wire';
import type { ModelChangePoint } from '../core/EngineSwitch';
import { Tokens } from '../design/Tokens';
import type { ClientViewLease } from './ClientModel';
import { historyRetryMs, TranscriptPaginationGuard } from '../core/TranscriptPaginationGuard';
import type { ReconnectEpochFence } from '../core/ReconnectEpochFence';
import { DirectionReadingCoordinator, DirectionReadingMemory, measuredReadingBoundary, readingAnchorIndex, readingSizeClassChanges } from '../core/ConversationReading';
import type { ReadingAnchor, ReadingBoundary, RelatedReadingPosition } from '../core/ConversationReading';
import { Motion } from '../design/Motion';
import type { ConversationRecapItem } from './Wire';

export class ConversationFrame extends FrameCallback {
  private action: () => void;
  constructor(action: () => void) { super(); this.action = action; }
  onFrame(_time: number): void { this.action(); }
}

interface ReadingTailPosition {
  index: number;
  id: string;
  scale: number;
  fromViewportBottom: number;
  rowHeight: number;
  distance: number;
  count: number;
  lastId: string;
}

interface MeasuredReadingRow {
  line: ConversationLine;
  height: number;
  atNewest?: number;
  count?: number;
  tail?: ConversationLine;
}

interface ReadingFrameOrigin {
  scale: number;
  width: number;
  epoch: number;
  rows: Map<number, MeasuredReadingRow>;
}

export class ConversationLine {
  workBatch?: WorkInspectionStep[];
  continuation: boolean = false;
  joinsNext: boolean = false;
  id: string;
  readingId: string;
  message: ChatMessage | undefined;
  card: Record<string, Object> | undefined;
  decision: Decision | undefined;
  plan?: ConversationPlan;
  /** The plan stays under the newest content because the owner wrote after it (planPinned). */
  planPinned: boolean = false;
  processReply?: ChatMessage;
  modelChange?: ModelChangePoint;
  cardReplyAttachedKey: string = '';
  cardReplyReceiptKey: string = '';
  summaryViewKey: string = '';
  static same(a: ConversationLine, b: ConversationLine): boolean {
    return a.workBatch === b.workBatch && a.joinsNext === b.joinsNext && a.message === b.message && a.card === b.card && a.decision === b.decision && a.plan === b.plan && a.planPinned === b.planPinned &&
      a.processReply === b.processReply && a.hasProcess === b.hasProcess && a.soleProcessGroup === b.soleProcessGroup && a.modelChange === b.modelChange &&
      a.cardReplyAttachedKey === b.cardReplyAttachedKey && a.cardReplyReceiptKey === b.cardReplyReceiptKey && a.summaryViewKey === b.summaryViewKey;
  }
  hasProcess: boolean = false;
  soleProcessGroup: boolean = false;
  constructor(id: string, message?: ChatMessage, card?: Record<string, Object>, decision?: Decision) {
    this.id = id; this.readingId = message ? 'message:' + (message.itemId || message.id) : id; this.message = message; this.card = card; this.decision = decision;
  }
}

interface TranscriptHost {
  model: () => ClientModel;
  feed: () => AssistantFeedModel;
  feedKey: () => string;
  active: () => boolean;
  mounted: () => boolean;
  environment: () => NativeEnvironment;
  lines: () => ConversationLine[];
  linesPosVersion: () => number;
  lineIndexCache: () => TimelinePositionIndex;
  hiddenProcessAnchors: () => Map<string, string>;
  readingHeader: () => AgentReadingHeader | undefined;
  headerOwner: () => string;
  searchHitId: () => string;
  decisionTool: () => string | undefined;
  fieldFocused: () => boolean;
  draftEditorOpen: () => boolean;
  searchPresented: () => boolean;
  actionsVisible: () => boolean;
  photoOpen: () => boolean;
  availableWidth: () => number;
  assistantDockVisible: () => boolean;
  latestDiameter: () => number;
  getUIContext: () => UIContext;
  showWelcome: () => boolean;
  admission: () => boolean;
  canReflowManualHistory: () => boolean;
  syncTimeline: () => void;
  takeReturnAnchor: () => RelatedReadingPosition | undefined;
  resetReadingUI: (position: RelatedReadingPosition | undefined, epoch: number, key: string) => void;
  stopEditing: () => void;
}

// One reader per conversation host, not per List mount. Read live owner state
// at callback time so navigation and user motion can retire queued work.
@ObservedV2
export class ConversationTranscriptReading {
  private readonly host: TranscriptHost;
  readonly latestBottom: number = Tokens.page;
  constructor(host: TranscriptHost) { this.host = host; }
  private relationAnchor: ReadingAnchor | undefined;
  private relationLoading: boolean = false;
  readingPlan: string = '';
  beforePlan: string = '';
  readonly scroller: Scroller = new Scroller();
  private readingLease: ClientViewLease | undefined;
  readingKey: string = '';
  readingEpoch: number = 0;
  readingRestoring: boolean = true;
  private readingAnchorReady: boolean = false;
  private readingFetching: boolean = false;
  @Trace readingLoading: boolean = false;
  readingMotion: number = 0;
  // A pending send yields to a new gesture, not to momentum left over from an earlier one.
  sendAnchorMotion: number = 0;
  private typeChange: number = 0;
  private tailPosition: ReadingTailPosition | undefined;
  private measuredRows: Map<number, MeasuredReadingRow> = new Map();
  private measuredScale: number = -1;
  private measuredWidth: number = -1;
  private precedingRows: Map<number, MeasuredReadingRow> = new Map();
  private precedingScale: number = -1;
  private lastReadingFrame: ReadingFrameOrigin | undefined;
  private priorReadingFrame: ReadingFrameOrigin | undefined;
  scrollingByHand: boolean = false;
  private lastDragSample: number = 0;
  lastManualAnchor: ReadingAnchor | undefined = undefined;
  manuallyReading: boolean = false;
  selectedReadingLine: string = '';
  readingMenuLine: string = '';
  private readingCursors: Set<string> = new Set();
  @Trace readingFailed: boolean = false;
  inspectingWork: boolean = false;
  inspectionRevision: number = 0;
  @Trace firstVisibleIndex: number = 0;
  lastVisibleIndex: number = -1;
  searchedHit: string = '';
  failedHit: string = '';
  seekingHit: string = '';
  searchHighlightTimer: number = -1;
  @Trace highlightedLine: string = '';
  private anchor: ReadingAnchor = { id: '', offset: 0, atEnd: true };
  resumeHistory?: () => void;
  timelinePending: boolean = false;
  private autoPageCursor: number = -1;
  private autoPageHistory?: string;
  private autoEarlierBudget?: TranscriptPaginationGuard;
  private get earlierPages(): TranscriptPaginationGuard {
    if (!this.autoEarlierBudget) this.autoEarlierBudget = new TranscriptPaginationGuard();
    return this.autoEarlierBudget;
  }
  private get readFence(): ReconnectEpochFence | undefined {
    if (!this.model.connected || this.model.demo) return undefined;
    return this.model.repo?.().transport.reconnectFence;
  }
  private revealOlder: boolean = false;
  @Trace earlierFailed: boolean = false;
  private earlierFailedAt: number = 0;
  userScrolling: boolean = false;
  private followEpoch: number = -1;
  private tailMarker: string = '';
  @Trace unseenLatest: boolean = false;
  private readingGuard: DirectionReadingCoordinator = new DirectionReadingCoordinator();
  @Trace atEnd: boolean = true;
  @Trace jumpAvailable: boolean = false;
  @Trace transcriptHeight: number = 0;
  private lastKeyboardHeightPx: number = 0;

  private get model(): ClientModel { return this.host.model(); }
  private get feed(): AssistantFeedModel { return this.host.feed(); }
  private get feedKey(): string { return this.host.feedKey(); }
  private get active(): boolean { return this.host.active(); }
  private get mounted(): boolean { return this.host.mounted(); }
  private get environment(): NativeEnvironment { return this.host.environment(); }
  private get lines(): ConversationLine[] { return this.host.lines(); }
  private get linesPosVersion(): number { return this.host.linesPosVersion(); }
  private get lineIndexCache(): TimelinePositionIndex { return this.host.lineIndexCache(); }
  private get hiddenProcessAnchors(): Map<string, string> { return this.host.hiddenProcessAnchors(); }
  private get readingHeader(): AgentReadingHeader | undefined { return this.host.readingHeader(); }
  private get headerOwner(): string { return this.host.headerOwner(); }
  private get searchHitId(): string { return this.host.searchHitId(); }
  private get decisionTool(): string | undefined { return this.host.decisionTool(); }
  private get fieldFocused(): boolean { return this.host.fieldFocused(); }
  private get draftEditorOpen(): boolean { return this.host.draftEditorOpen(); }
  private get searchPresented(): boolean { return this.host.searchPresented(); }
  private get actionsVisible(): boolean { return this.host.actionsVisible(); }
  private get photoOpen(): boolean { return this.host.photoOpen(); }
  private get availableWidth(): number { return this.host.availableWidth(); }
  private get assistantDockVisible(): boolean { return this.host.assistantDockVisible(); }
  private get latestDiameter(): number { return this.host.latestDiameter(); }
  private getUIContext(): UIContext { return this.host.getUIContext(); }
  private showWelcome(): boolean { return this.host.showWelcome(); }
  private admission(): boolean { return this.host.admission(); }
  private canReflowManualHistory(): boolean { return this.host.canReflowManualHistory(); }
  private syncTimeline(): void { this.host.syncTimeline(); }
  private takeReturnAnchor(): RelatedReadingPosition | undefined { return this.host.takeReturnAnchor(); }
  private resetReadingUI(position: RelatedReadingPosition | undefined, epoch: number, key: string): void {
    this.host.resetReadingUI(position, epoch, key);
  }
  private stopEditing(): void { this.host.stopEditing(); }

  private hitScope(): string {
    return JSON.stringify([this.model.scope(),this.model.connectionGeneration(),this.model.target(),this.searchHitId,this.decisionTool]);
  }
  private findSearchLine(hit:string): number {
    const direct = this.lines.findIndex((line:ConversationLine): boolean => !!line.message &&
      (line.message.id === hit || line.message.itemId === hit || (line.message.role === 'recap' && line.message.recaps.some((recap: ConversationRecapItem): boolean => recap.id === hit))));
    if (direct >= 0) return direct;
    return this.lines.findIndex((line:ConversationLine): boolean => {
      return line.message?.work?.events.some((item: TranscriptItem): boolean => item.id === hit) === true;
    });
  }
  clearSearchHighlight(): void {
    if (this.searchHighlightTimer !== -1) clearTimeout(this.searchHighlightTimer);
    this.searchHighlightTimer = -1; this.highlightedLine = '';
  }
  private async seekSearchHit(key:string): Promise<void> {
    if (this.seekingHit === key || this.failedHit === key) return;
    const owner = this.model, source = this.decisionTool, epoch = this.readingEpoch, motion = this.readingMotion;
    let hit = this.searchHitId;
    const fence = this.readFence, ticket = fence?.capture();
    const current = (): boolean => this.active && this.model === owner && this.seekingHit === key &&
      (!ticket || fence?.current(ticket) === true) &&
      epoch === this.readingEpoch && this.hitScope() === key && this.readingMotion === motion;
    // A failed page is not the end of history. Layout callbacks must wait for Retry.
    const fail = (): void => {
      if (current()) { this.failedHit = key; this.readingFailed = true; }
    };
    this.failedHit = ''; this.seekingHit = key;
    try {
      for (let page = 0; page <= 6 && current(); page++) {
        if (source !== undefined) hit = owner.decisionSourceMessage(source);
        const index = hit ? this.findSearchLine(hit) : -1;
        if (index >= 0) {
          const line = this.lines[index];
          this.lastManualAnchor = undefined;
          this.readingRestoring = false; this.readingFailed = false; this.searchedHit = key;
          this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
            if (!this.active || this.model !== owner || epoch !== this.readingEpoch || this.hitScope() !== key ||
              this.readingMotion !== motion || (ticket && !fence?.current(ticket))) return;
            const visible = this.findSearchLine(hit);
            if (visible < 0) return;
            this.clearSearchHighlight(); this.readingRestoring = false; this.atEnd = false;
            this.scroller.scrollToIndex(visible + this.readingPrefix(), false, ScrollAlign.CENTER);
            this.highlightedLine = line.id;
            this.searchHighlightTimer = setTimeout((): void => { this.highlightedLine = ''; this.searchHighlightTimer = -1; }, 2600);
          }));
          return;
        }
        if (source === '' || page === 6 || !owner.hasMoreMessages) break;
        if (!owner.connected || !await owner.loadOlder()) {
          fail();
          return;
        }
        if (current()) this.syncTimeline();
      }
      if (!current()) return;
      this.searchedHit = key;
      if (source !== undefined) {
        this.lastManualAnchor = undefined; this.readingFailed = false;
        this.scroller.scrollEdge(Edge.Bottom); this.atEnd = true; this.readingRestoring = false;
      } else if (this.readingRestoring) this.scheduleReading();
    } catch (_) {
      fail();
    } finally {
      if (this.seekingHit === key && epoch === this.readingEpoch) this.seekingHit = '';
    }
  }
  // The feed notice and Load more rows are always in the list, empty when unused. A notice or the control coming and
  // going would otherwise shift every row index, and the list keeps indices, not content (docs/lessons/harmony.md).
  readingPrefix(): number {
    return (this.model.selected.kind === 'conversation' ? 1 : 0) + 2;
  }
  private releaseContinuation?: () => void;
  private bindContinuation(key: string): void {
    const model = this.model;
    const row = model.selected;
    if (row.kind !== 'session' && row.kind !== 'conversation') return;
    const current = (): boolean => this.active && this.mounted && this.model === model && this.readingKey === key &&
      key === JSON.stringify([model.scope(), model.target()]);
    this.releaseContinuation = bindContinuationReader({
      target: { profileScope: model.demo ? 'demo' : model.profile.id, managerId: model.demo ? '' : model.profile.manager,
        demoMode: model.demo, routeKind: row.kind, machineId: row.machine, sessionId: row.session || row.id },
      read: (): ReadingAnchor | undefined => {
        if (!current() || this.readingRestoring) return undefined;
        if (this.atEnd) return { id: '', offset: 0, atEnd: true };
        const anchor = this.visibleReadingAnchor();
        if (anchor) anchor.clearFloorSeq = DirectionReadingCoordinator.parseClearFloor(model.selected.data()['clear_floor_seq']);
        return anchor;
      },
      restore: (anchor: ReadingAnchor): boolean => {
        if (!current()) return false;
        const floor = DirectionReadingCoordinator.parseClearFloor(model.selected.data()['clear_floor_seq']);
        if (floor && !anchor.atEnd && anchor.clearFloorSeq !== floor) return true;
        // Invalidate the in-flight local lease read. A user drag can still cancel this restore.
        this.readingEpoch++;
        this.autoPageCursor = -1; this.autoEarlierBudget?.reset();
        this.readingFetching = false; this.readingFailed = false; this.readingCursors.clear();
        this.readingLoading = false; this.revealOlder = false; this.seekingHit = '';
        this.relationAnchor = undefined; this.relationLoading = false;
        this.anchor = anchor; this.atEnd = anchor.atEnd; this.lastManualAnchor = anchor.atEnd ? undefined : anchor;
        this.readingAnchorReady = true; this.readingRestoring = true; this.scheduleReading();
        return true;
      }
    });
  }
  saveReading(): void {
    this.releaseContinuation?.();
    this.releaseContinuation = undefined;
    const lease = this.readingLease;
    if (!this.readingRestoring) this.readingGuard.save(this.lastManualAnchor || this.anchor, (p: string): void => {
      if (lease?.valid()) lease.write(p).catch((): void => {});
    });
  }
  syncReading(): void {
    const key = JSON.stringify([this.model.scope(), this.model.target()]);
    if (!this.active) return;
    if (this.readingKey === key) {
      if (this.mounted && this.releaseContinuation) retryContinuationScroll();
      return;
    }
    this.saveReading();
    this.manuallyReading = false; this.selectedReadingLine = ''; this.lastManualAnchor = undefined;
    if (this.resumeHistory) this.releaseHistoryRendering();
    const epoch = ++this.readingEpoch;
    this.readingKey = key; this.failedHit = '';
    this.inspectionRevision++; this.inspectingWork = false; this.readingPlan = ''; this.beforePlan = '';
    this.followEpoch = -1; this.userScrolling = false; this.scrollingByHand = false; this.unseenLatest = false; this.tailMarker = '';
    const position = this.takeReturnAnchor();
    this.relationAnchor = position;
    this.relationLoading = false;
    this.autoPageCursor = -1; this.autoEarlierBudget?.reset(); this.earlierFailed = false; this.readingLoading = false; this.revealOlder = false;
    this.atEnd = true; this.jumpAvailable = false; this.firstVisibleIndex = 0; this.lastVisibleIndex = 0;
    this.resetReadingUI(position, epoch, key);
    this.readingLease = undefined; this.readingCursors.clear(); this.readingFetching = false;
    this.readingAnchorReady = true; this.readingFailed = false; this.readingRestoring = false; this.readingGuard.reset();
    if (this.model.selected.kind === 'conversation') {
      const start = this.readingGuard.begin(key, DirectionReadingMemory.key(this.model.scope(), this.model.profile.manager || '', this.model.target()), !!(this.searchHitId || this.decisionTool !== undefined), DirectionReadingCoordinator.parseClearFloor(this.model.selected.data()['clear_floor_seq']), this.model.transcriptHistory());
      if (start.remembered) { this.anchor = start.remembered; this.atEnd = start.remembered.atEnd; if (start.remembered.id && !start.remembered.atEnd) this.lastManualAnchor = start.remembered; } else if (start.cancelled) { this.anchor = { id: '', offset: 0, atEnd: true }; this.lastManualAnchor = undefined; this.atEnd = true; }
      const lease = this.model.captureView('reading:' + this.model.target());
      this.readingLease = lease; this.readingCursors.clear(); this.readingFetching = false; this.readingRestoring = true; this.readingAnchorReady = false; this.readingFailed = false;
      lease.read().then((value: string): void => {
        if (epoch !== this.readingEpoch || key !== this.readingKey || !this.readingRestoring || !lease.valid()) return;
        const loaded = this.readingGuard.applyLoaded(key, value, start.remembered, DirectionReadingCoordinator.parseClearFloor(this.model.selected.data()['clear_floor_seq']), this.model.transcriptHistory(), start.hasMemory);
        this.anchor = loaded.anchor; this.atEnd = loaded.anchor.atEnd; this.readingAnchorReady = true; this.lastManualAnchor = loaded.anchor.id && !loaded.anchor.atEnd ? loaded.anchor : undefined; this.scheduleReading();
      }).catch((): void => {
        if (epoch !== this.readingEpoch || key !== this.readingKey || !this.readingRestoring || !lease.valid()) return;
        this.readingFailed = true;
        if (this.searchHitId || this.decisionTool !== undefined) this.scheduleReading();
      });
    } else if (this.searchHitId || this.decisionTool !== undefined) this.scheduleReading();
    else if (this.relationAnchor) this.atEnd = false;
    else this.followReading();
    if (this.model.demo || this.model.profile?.id) this.bindContinuation(key);
  }
  retryReading(): void {
    this.autoEarlierBudget?.reset();
    this.autoPageCursor = -1;
    this.failedHit = '';
    if (!this.readingAnchorReady) { this.readingKey = ''; this.syncReading(); }
    else { this.readingCursors.clear(); this.readingFailed = false; this.scheduleReading(); }
  }
  scheduleReading(): void {
    const epoch = this.readingEpoch;
    this.getUIContext().postFrameCallback(new ConversationFrame((): void => { if (epoch === this.readingEpoch && this.active) this.restoreReading(); }));
  }
  private async restoreReading(): Promise<void> {
    if (this.active && (this.searchHitId || this.decisionTool !== undefined) && this.searchedHit !== this.hitScope()) {
      if ((this.readingAnchorReady || this.readingFailed) && this.model.transcriptHistoryReady) await this.seekSearchHit(this.hitScope());
      return;
    }
    if (!this.active || !this.readingRestoring || !this.readingAnchorReady || this.readingFetching || this.readingFailed) return;
    if (this.model.selected.kind === 'conversation' && this.feedKey && !this.feed.hasLoaded && !this.feed.feedUnavailable) return;
    if (this.showWelcome()) { this.scroller.scrollEdge(Edge.Top); this.readingRestoring = false; return; }
    if (this.anchor.atEnd || !this.anchor.id) { this.scroller.scrollEdge(Edge.Bottom); this.readingRestoring = false; return; }
    const index = readingAnchorIndex(this.lines.map((line: ConversationLine): string => line.readingId), this.anchor);
    if (index >= 0) {
      this.scroller.scrollToIndex(index + this.readingPrefix(), false, ScrollAlign.START, { extraOffset: LengthMetrics.vp(-this.anchor.offset) });
      this.atEnd = false; this.readingRestoring = false; return;
    }
    if (!this.model.hasMoreMessages && !this.feed.nextCursor) {
      if (!this.model.transcriptHistoryReady || !this.model.connected || this.feed.error) return;
      if (this.lines.length > 0) { this.scroller.scrollToIndex(this.readingPrefix(), false, ScrollAlign.START); this.readingRestoring = false; this.atEnd = false; }
      return;
    }
    const cursor = this.feed.nextCursor;
    if (cursor) {
      if (this.readingCursors.has(cursor)) { this.readingFailed = true; return; }
      this.readingCursors.add(cursor);
    }
    const epoch = this.readingEpoch, before = this.readingProgress();
    const owner = this.model, history = owner.transcriptHistory(), pages = this.earlierPages;
    const page = pages.begin(JSON.stringify([owner.scope(), owner.target(), history]),
      owner.hasMoreMessages ? owner.oldestTranscriptSeq : 0, false, !!cursor);
    if (!page) { this.readingFailed = true; return; }
    const prior = new Set<string>(page.readItems ? owner.messages.map((message: ChatMessage): string => message.itemId) : []);
    const fence = this.readFence, ticket = fence?.capture();
    this.readingFetching = true;
    try {
      const results = await Promise.all([page.readItems ? owner.loadOlder() : Promise.resolve(true),
        cursor ? this.feed.loadMore() : Promise.resolve(true)]);
      if (epoch !== this.readingEpoch || !this.active || !this.readingRestoring || (ticket && !fence?.current(ticket))) return;
      if (this.model !== owner || owner.transcriptHistory() !== history) return;
      const after = this.readingProgress();
      const stalled = results[0] && !pages.finish(page, owner.oldestTranscriptSeq,
        page.readItems && this.addedOlderMessage(page.before, prior), owner.hasMoreMessages);
      // The guard parks stalled items, but the feed page that just landed (or a follow-up feed page) may hold the anchor.
      const feedProgressed = !!cursor && results[1] && this.feed.nextCursor !== cursor;
      if ((stalled && !feedProgressed) || before === after || results.some((ok: boolean): boolean => !ok)) this.readingFailed = true;
    } finally {
      pages.cancel(page);
      if (epoch === this.readingEpoch) {
        this.readingFetching = false;
        if (!this.readingFailed && (!ticket || fence?.current(ticket))) this.scheduleReading();
      }
    }
  }
  restoreRelationAnchor(): void {
    const anchor = this.relationAnchor;
    if (!anchor || !this.active || this.relationLoading || this.model.chatHistoryLoading) return;
    const epoch = this.readingEpoch;
    this.atEnd = false;
    const fence = this.readFence, ticket = fence?.capture();
    const current = (): boolean => this.active && epoch === this.readingEpoch && this.relationAnchor === anchor &&
      (!ticket || fence?.current(ticket) === true);
    const visibleId = this.hiddenProcessAnchors.get(anchor.id) || anchor.id;
    const found = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', visibleId) >= 0;
    if (!found && !this.model.transcriptHistoryReady) return;
    if (!found && this.model.connected && this.model.hasMoreMessages) {
      const before = this.model.oldestTranscriptSeq;
      this.relationLoading = true;
      this.model.loadOlder().then((ok: boolean): void => {
        if (!current()) return;
        if (!ok || before === this.model.oldestTranscriptSeq) this.jumpToLatest();
      }).finally((): void => {
        if (epoch !== this.readingEpoch) return;
        this.relationLoading = false;
        if (current()) this.syncTimeline();
      });
      return;
    }
    if (!found) { this.jumpToLatest(); return; }
    this.relationLoading = true;
    this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
      if (epoch !== this.readingEpoch) return;
      if (!current()) { this.relationLoading = false; return; }
      const targetId = this.hiddenProcessAnchors.get(anchor.id) || anchor.id;
      const target = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', targetId);
      if (target < 0) { this.relationLoading = false; this.restoreRelationAnchor(); return; }
      const wantedY = targetId === anchor.id ? anchor.offset : 0;
      this.scroller.scrollToIndex(target + this.readingPrefix(), false, ScrollAlign.START,
        {extraOffset:LengthMetrics.vp(targetId === anchor.id ? -anchor.offset : 0)});
      // Virtual rows before the target can still have estimated heights at scrollToIndex.
      // Once it is laid out, correct its measured position without overriding a new gesture.
      this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
        if (epoch !== this.readingEpoch) return;
        this.relationLoading = false;
        if (!current()) return;
        this.relationAnchor = undefined;
        const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', targetId);
        if (index < 0) return;
        try {
          const rect = this.scroller.getItemRect(index + this.readingPrefix());
          const delta = rect.y - wantedY;
          if (rect.height > 0 && Number.isFinite(delta) && Math.abs(delta) > 0.5) this.scroller.scrollBy(0, delta);
        } catch (_) { /* The list may have detached before the layout callback. */ }
      }));
    }));
  }
  private readingProgress(): string { return JSON.stringify([this.model.transcriptItems().map((item: TranscriptItem): string => item.id), this.model.hasMoreMessages, this.feed.nextCursor]); }
  // Projection is current even when the native List is held still during a drag.
  // An append at the live end or a held bubble is not an older visible row.
  private addedOlderMessage(before: number, prior: Set<string>): boolean {
    const older = new Set<string>();
    for (const item of this.model.transcriptItems()) {
      if (item.seq >= before) break;
      if (!prior.has(item.id)) older.add(item.id);
    }
    return this.model.messages.some((message: ChatMessage): boolean => !message.held && older.has(message.itemId));
  }
  visibleReadingAnchor(): ReadingAnchor | undefined {
    const prefix = this.readingPrefix(), index = Math.max(prefix, this.firstVisibleIndex), line = this.lines[index - prefix];
    if (!line) return undefined;
    try {
      const rect = this.scroller.getItemRect(index);
      if (Number.isFinite(rect.y) && Number.isFinite(rect.height) && rect.height > 0) return { id: line.readingId, offset: rect.y, atEnd: false };
    } catch (_) {}
    return undefined;
  }
  async loadEarlier(manual: boolean = true): Promise<void> {
    if (!this.active || !this.model.connected) return;
    if (this.readingLoading) { if (manual) this.revealOlder = true; return; }
    const anchor = this.visibleReadingAnchor(), known = new Set<string>(this.lines.map((line: ConversationLine): string => line.readingId));
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const epoch = this.readingEpoch, key = this.readingKey, motion = this.readingMotion;
    const fence = this.readFence, ticket = fence?.capture(), pages = this.earlierPages;
    const history = owner.transcriptHistory();
    this.autoPageHistory = history;
    const pageKey = JSON.stringify([scope, target, history]);
    const current = (): boolean => this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target &&
      this.readingEpoch === epoch && this.readingKey === key && owner.transcriptHistory() === history &&
      (!ticket || fence?.current(ticket) === true);
    const valid = (): boolean => current() && this.readingMotion === motion;
    if (manual) pages?.reset();
    this.atEnd = false; this.readingLoading = true; this.revealOlder = manual;
    try {
      let boundary = 0, explicit = manual;
      do {
        const before = owner.oldestTranscriptSeq, cursor = this.feed.nextCursor;
        const readItems = owner.hasMoreMessages;
        const page = pages?.begin(pageKey, readItems ? before : 0, explicit, !!cursor);
        // The visible cursor can be zero when every loaded row was withdrawn.
        // An explicit tap can still ask the reducer for its own cursor once.
        const fetchItems = readItems && (!pages || !!page?.readItems || (explicit && before === 0));
        if (!fetchItems && (!cursor || (pages && !page))) break;
        this.earlierFailed = false;
        const prior = new Set<string>(page?.readItems ? owner.messages.map((message: ChatMessage): string => message.itemId) : []);
        let results: boolean[];
        try {
          results = await Promise.all([fetchItems ? owner.loadOlder() : Promise.resolve(true),
            cursor ? this.feed.loadMore() : Promise.resolve(true)]);
        } catch (error) {
          if (page) pages.cancel(page);
          throw error as Error;
        }
        if (!current()) {
          if (epoch === this.readingEpoch) this.autoPageCursor = -1;
          if (page) pages.cancel(page);
          return;
        }
        const stalled = page !== undefined && results[0] && !pages.finish(page, owner.oldestTranscriptSeq,
          page.readItems && this.addedOlderMessage(before, prior), owner.hasMoreMessages);
        if (page && !results[0]) pages.cancel(page);
        if (!valid()) return;
        // Keep momentum: publish above the reading anchor when the gesture settles.
        if (this.userScrolling && !this.revealOlder) this.timelinePending = true;
        else { this.syncTimeline(); boundary = this.lines.findIndex((line: ConversationLine): boolean => known.has(line.readingId)); }
        const unchanged = owner.oldestTranscriptSeq === before && this.feed.nextCursor === cursor;
        this.earlierFailed = results.some((ok: boolean): boolean => !ok) || stalled ||
          (unchanged && boundary === 0 && (owner.hasMoreMessages || !!this.feed.nextCursor));
        if (this.earlierFailed) this.earlierFailedAt = Date.now();
        if (boundary !== 0 || !this.revealOlder || this.earlierFailed || (fetchItems && before === 0)) break;
        // Only the first request was a tap; crossing additional folded pages is automatic.
        explicit = false;
      } while (owner.hasMoreMessages || this.feed.nextCursor);
      if (!valid()) return;
      const reveal = this.revealOlder && boundary > 0;
      let destination: ReadingAnchor | undefined = anchor;
      if (reveal) {
        let index = boundary - 1;
        for (let i = index; i >= 0; i--) {
          if (this.lines[i].message?.role === 'user') { index = i; break; }
        }
        destination = { id:this.lines[index].readingId, offset:0, atEnd:false };
      }
      if (destination && (reveal || !this.userScrolling)) {
        const focus = destination;
        this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
          if (!valid()) return;
          const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', focus.id);
          if (index < 0) return;
          this.scroller.scrollToIndex(index + this.readingPrefix(), false, ScrollAlign.START, { extraOffset:LengthMetrics.vp(-focus.offset) });
        }));
      }
    } finally { if (epoch === this.readingEpoch) { this.readingLoading = false; this.revealOlder = false; } }
  }
  private recordReading(start: number): void {
    if (!this.active || this.readingRestoring) return;
    // Native offsets can temporarily lag a growing dock. Only input or navigation detaches the tail.
    this.updateJumpAvailability();
    const prefix = this.readingPrefix(), index = Math.max(prefix, start), line = this.lines[index - prefix];
    if (!line) return;
    try {
      const rectangle = this.scroller.getItemRect(index);
      this.anchor = { id: line.readingId, offset: rectangle.y, atEnd: this.atEnd };
      if (this.scrollingByHand) this.lastManualAnchor = this.atEnd ? undefined : { id: line.readingId, offset: rectangle.y, atEnd: false };
    } catch (_) {}
  }
  startScroll(): void { this.sendAnchorMotion++; }
  private trackScrollMotion(offset: number, source: ScrollSource): void {
    if (!offset || source === ScrollSource.SCROLLER || source === ScrollSource.SCROLLER_ANIMATION || source === ScrollSource.EDGE_EFFECT) return;
    if (offset < 0 || (source !== ScrollSource.FLING && source !== ScrollSource.SCROLL_BAR_FLING)) this.sendAnchorMotion++;
    if (source === ScrollSource.DRAG && (this.fieldFocused || (this.environment?.keyboardHeightPx || 0) > 0) && !this.draftEditorOpen) {
      this.stopEditing();
    }
    if (this.readingHeader && this.headerOwner && this.active && !this.readingRestoring && this.admission()) {
      const drag=source===ScrollSource.DRAG || source===ScrollSource.SCROLL_BAR || source===ScrollSource.OTHER_USER_INPUT;
      if (drag || source===ScrollSource.FLING || source===ScrollSource.SCROLL_BAR_FLING)
        this.readingHeader.scroll(this.headerOwner,offset,!drag);
    }
    if (!this.scrollingByHand) this.cancelReadingRestore();
    this.readingMotion++; this.scrollingByHand = true;
  }
  // Neither a delayed saved position nor an already queued search may undo a gesture or send.
  private cancelReadingRestore(): void {
    this.readingRestoring = false;
    this.readingAnchorReady = true;
    this.readingFailed = false; this.failedHit = '';
    if (this.searchHitId || this.decisionTool !== undefined) this.searchedHit = this.hitScope();
  }
  sampleDragAnchor(): void {
    if (!this.scrollingByHand) return;
    const now = Date.now();
    if (now - this.lastDragSample < 100) return;
    this.lastDragSample = now;
    this.recordReading(this.firstVisibleIndex);
  }

  private finishReadingMotion(): void {
    if (!this.scrollingByHand) return;
    this.scrollingByHand = false;
    if (!this.active || this.readingRestoring) return;
    // The disappearing composer can resize the list during navigation. Persist the last position the reader chose.
    this.lastManualAnchor = this.scroller.isAtEnd() ? undefined : this.visibleReadingAnchor();
    this.manuallyReading = this.lastManualAnchor !== undefined;
    if (this.readingHeader && this.headerOwner && this.admission()) {
      let near=this.scroller.isAtEnd();
      const last=this.readingPrefix()+this.lines.length-1;
      if (!near && last>=0 && this.lastVisibleIndex>=last) {
        try {
          const row=this.scroller.getItemRect(last);
          near=row.height>0 && row.y+row.height+this.transcriptEndInset()-this.transcriptHeight<40;
        } catch (_) {}
      }
      this.readingHeader.settle(this.headerOwner,near);
    }
  }
  private keepSelectedReadingVisible(next: number, change: number): boolean {
    const selected = this.selectedReadingLine, owner = this.model;
    if (!selected || !this.active || !this.mounted || !this.admission() || owner.selected.kind !== 'session' ||
      !owner.isForegroundChat() || this.readingRestoring || this.fieldFocused || this.draftEditorOpen || this.searchPresented ||
      this.actionsVisible || this.environment.keyboardHeightPx || this.transcriptHeight <= 0) return false;
    const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', selected);
    if (index < 0) return false;
    const listIndex = this.readingPrefix()+index;
    let before: RectResult;
    try { before = this.scroller.getItemRect(listIndex); } catch (_) { return false; }
    const top = Math.max(0,before.y), bottom = Math.min(this.transcriptHeight,before.y+before.height);
    if (before.height <= 0 || bottom <= top) return false;
    const focus = (top+bottom)/2, fraction = (focus-before.y)/before.height;
    const generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target(), motion = this.readingMotion;
    const valid = (): boolean => this.active && this.mounted && this.admission() && this.typeChange === change && this.readingMotion === motion &&
      this.environment.fontScale === next && this.model === owner && owner.owns(generation,scope) && owner.target() === target &&
      this.lines[index]?.id === selected && (!this.selectedReadingLine || this.selectedReadingLine === selected) &&
      !this.fieldFocused && !this.draftEditorOpen && !this.searchPresented && !this.actionsVisible && !this.environment.keyboardHeightPx;
    const context = this.getUIContext(), observer = context.getUIObserver();
    const afterLayout = (): void => {
      observer.off('didLayout',afterLayout);
      if (!valid()) return;
      const realign = (): void => {
        if (!valid()) return;
        const row = this.scroller.getItemRect(this.readingPrefix()+index);
        if (row.height <= 0) return;
        const point = row.y+fraction*row.height;
        if (point < 0 || point > this.transcriptHeight) this.scroller.scrollBy(0,point-Math.min(focus,this.transcriptHeight));
      };
      const row = this.scroller.getItemRect(this.readingPrefix()+index);
      if (row.height <= 0) {
        this.scroller.scrollToIndex(this.readingPrefix()+index,false,ScrollAlign.START,{ extraOffset:LengthMetrics.vp(-top) });
      }
      context.postFrameCallback(new ConversationFrame(realign));
    };
    observer.on('didLayout',afterLayout);
    return true;
  }
  // The dock (including task and queue rows) is a sibling, so the List viewport
  // already excludes its full measured height. Keep a stable lane inside that
  // viewport; changing the inset when the arrow appears would move the reader.
  transcriptEndInset(): number {
    if (!this.lines.length) return 0;
    return Math.max(this.dockInset(), this.latestBottom + this.latestDiameter + Tokens.gap);
  }
  private dockInset(): number {
    if (this.model.selected.kind === 'session') return 44;
    // On iPhone the newest briefing card rests 40 pt above the pinned decision dock.
    // Keep that space in the scrolling list so older messages can still reach the dock.
    const phoneDock = this.assistantDockVisible && this.availableWidth > 0 && this.availableWidth < 600;
    return this.model.selected.kind === 'conversation' && phoneDock ? 32 + Tokens.gap : 0;
  }
  private sampleVisibleReadingRows(): void {
    if (!this.active || this.model.selected.kind !== 'session' || this.transcriptHeight <= 0 || !this.lines.length) return;
    const scale = this.environment.fontScale, width = this.availableWidth;
    if (width !== this.measuredWidth) {
      this.measuredRows.clear(); this.precedingRows.clear();
      this.measuredScale = scale; this.measuredWidth = width; this.precedingScale = -1;
    } else if (scale !== this.measuredScale) {
      const previous = this.measuredRows;
      this.measuredRows = scale === this.precedingScale ? this.precedingRows : new Map<number, MeasuredReadingRow>();
      this.precedingRows = previous; this.precedingScale = this.measuredScale; this.measuredScale = scale;
    }
    const prefix = this.readingPrefix();
    const first = Math.max(0,this.firstVisibleIndex-prefix), last = Math.min(this.lines.length-1,this.lastVisibleIndex-prefix);
    const keepAhead = Math.max(32,(last-first+1)*4);
    this.measuredRows.forEach((_v: MeasuredReadingRow, index: number): void => {
      if (index < first || index > last+keepAhead) this.measuredRows.delete(index);
    });
    try {
      const count = this.lines.length, tail = this.lines[count-1], end = this.scroller.getItemRect(prefix+count-1);
      const aligned = end.height > 0 && Math.abs(end.y+end.height+this.transcriptEndInset()-this.transcriptHeight) < 0.67;
      for (let index = first; index <= last; index++) {
        const rect = this.scroller.getItemRect(prefix+index);
        if (rect.height <= 0) continue;
        const line = this.lines[index], previous = this.measuredRows.get(index);
        const retained = previous?.line === line && previous.tail === tail && previous.count === count &&
          Math.abs(previous.height-rect.height) < 0.67 ? previous.atNewest : undefined;
        this.measuredRows.set(index,{ line: line, height: rect.height, count: count, tail: tail,
          atNewest: aligned ? rect.y-this.transcriptHeight : retained });
      }
    } catch (_) { /* A row may leave the measured native viewport before the callback. */ }
  }
  private captureReadingFrame(scale: number, distance: number): void {
    if (this.measuredScale !== scale || this.measuredWidth !== this.availableWidth) return;
    const count = this.lines.length, prefix = this.readingPrefix(), rows = new Map<number,MeasuredReadingRow>();
    const first = Math.max(0,this.firstVisibleIndex-prefix), last = Math.min(count-1,this.lastVisibleIndex-prefix);
    try {
      for (let index = first; index <= last; index++) {
        const rect = this.scroller.getItemRect(prefix+index);
        if (rect.height > 0) rows.set(index,{ line:this.lines[index], height:rect.height, count:count,
          tail:this.lines[count-1], atNewest:rect.y-this.transcriptHeight-distance });
      }
    } catch (_) { return; }
    if (!rows.size) return;
    if (this.lastReadingFrame?.scale !== scale) this.priorReadingFrame = this.lastReadingFrame;
    this.lastReadingFrame = { scale:scale,width:this.availableWidth,epoch:this.readingEpoch,rows:rows };
  }
  private readingFrameForSize(scale: number): ReadingFrameOrigin | undefined {
    if (this.lastReadingFrame?.scale === scale) return this.lastReadingFrame;
    return this.priorReadingFrame?.scale === scale ? this.priorReadingFrame : undefined;
  }
  private measuredDistanceFromNewest(scale: number, reference?: ReadingFrameOrigin): number | undefined {
    if (reference ? reference.scale !== scale || reference.width !== this.availableWidth || reference.epoch !== this.readingEpoch :
      this.measuredScale !== scale || this.measuredWidth !== this.availableWidth) return undefined;
    const count = this.lines.length, prefix = this.readingPrefix();
    const first = Math.max(0,this.firstVisibleIndex-prefix), last = Math.min(count-1,this.lastVisibleIndex-prefix);
    const rows = reference ? reference.rows : this.measuredRows;
    let distance: number | undefined;
    try {
      for (let index = first; index <= last; index++) {
        const saved = rows.get(index);
        if (saved?.atNewest === undefined || saved.line !== this.lines[index] || saved.count !== count || saved.tail !== this.lines[count-1]) continue;
        const rect = this.scroller.getItemRect(prefix+index);
        if (rect.height <= 0 || Math.abs(rect.height-saved.height) >= 0.67) continue;
        const measured = Math.max(0,rect.y-this.transcriptHeight-saved.atNewest);
        if (distance !== undefined && Math.abs(measured-distance) > 0.67) return undefined;
        distance = measured;
      }
    } catch (_) { return undefined; }
    return distance;
  }
  private readingBoundary(scale: number, requested: number = -1, reference?: ReadingFrameOrigin): ReadingBoundary | undefined {
    if (this.measuredScale !== scale || this.measuredWidth !== this.availableWidth) return undefined;
    const prefix = this.readingPrefix(), last = Math.min(this.lines.length-1,this.lastVisibleIndex-prefix);
    if (last < 0) return undefined;
    try {
      if (requested === this.lines.length) {
        const physical = (reference ? this.measuredDistanceFromNewest(scale,reference) : undefined) ?? this.measuredDistanceFromNewest(scale);
        if (physical !== undefined) return { nextIndex: requested, fromBottom: physical-this.transcriptEndInset() };
      }
      if (requested >= 0 && requested < this.lines.length) {
        const destination = this.scroller.getItemRect(prefix+requested);
        if (destination.height > 0) return { nextIndex: requested, fromBottom: destination.y-this.transcriptHeight };
        if (requested <= last) return undefined;
      }
      const rect = this.scroller.getItemRect(prefix+last);
      if (rect.height <= 0) return undefined;
      return measuredReadingBoundary(last,rect.y+rect.height,this.transcriptHeight,Tokens.gap,this.lines.length,
        (index: number): number => {
          const row = this.measuredRows.get(index);
          return row && row.line === this.lines[index] ? row.height : 0;
        },requested);
    } catch (_) { return undefined; }
  }
  private distanceFromTranscriptEnd(scale: number): number {
    if (this.transcriptHeight <= 0 || !this.lines.length) return -1;
    try {
      const end = this.scroller.getItemRect(this.readingPrefix()+this.lines.length-1);
      if (end.height > 0 && Number.isFinite(end.y)) {
        return Math.max(0,end.y+end.height+this.transcriptEndInset()-this.transcriptHeight);
      }
      const physical = this.measuredDistanceFromNewest(scale);
      if (physical !== undefined) return physical;
      const prior = this.tailPosition;
      if (prior && prior.scale === scale && prior.count === this.lines.length && this.lines[prior.count-1]?.readingId === prior.lastId &&
        this.lines[prior.index]?.readingId === prior.id) {
        const row = this.scroller.getItemRect(this.readingPrefix()+prior.index);
        if (row.height > 0 && Math.abs(row.height-prior.rowHeight) < 0.5) {
          return Math.max(0,prior.distance + row.y-this.transcriptHeight-prior.fromViewportBottom);
        }
      }
      // contentSize excludes the content end inset. The offset and the native viewport are both in vp.
      const distance = this.scroller.contentSize().height + this.transcriptEndInset() -
        this.scroller.currentOffset().yOffset - this.transcriptHeight;
      return Number.isFinite(distance) ? Math.max(0,distance) : -1;
    } catch (_) { return -1; }
  }
  private rememberTailPosition(known: number = -1): void {
    this.sampleVisibleReadingRows();
    if (!this.active || this.readingRestoring || this.model.selected.kind !== 'session' || !this.lines.length ||
      this.transcriptHeight <= 0 || known < 0 && !this.scrollingByHand && !this.atEnd) return;
    try {
      const scale = this.environment.fontScale;
      const distance = known >= 0 ? known : this.distanceFromTranscriptEnd(scale);
      if (distance < 0) return;
      const prefix = this.readingPrefix(), index = Math.min(this.lines.length-1,Math.max(0,Math.floor((this.firstVisibleIndex+this.lastVisibleIndex)/2)-prefix));
      const row = this.scroller.getItemRect(prefix+index);
      if (row.height > 0) this.tailPosition = { index:index,id:this.lines[index].readingId,scale:scale,
        fromViewportBottom:row.y-this.transcriptHeight,rowHeight:row.height,distance:distance,
        count:this.lines.length,lastId:this.lines[this.lines.length-1].readingId };
    } catch (_) { /* A row can leave the measured area before the scroll callback runs. */ }
  }
  private settleReadingBoundary(index: number, expected: number, scale: number, current: () => boolean, reference?: ReadingFrameOrigin): void {
    let previous = NaN, stable = 0, frames = 0, corrections = 0;
    const inspect = (): void => {
      if (!current()) return;
      this.sampleVisibleReadingRows();
      const measured = this.readingBoundary(scale,index,reference);
      const position = measured ? measured.fromBottom : NaN;
      stable = Math.abs(position-previous) < 0.35 ? stable+1 : 0;
      previous = position; frames++;
      if (frames < 10 && stable < 2) {
        this.getUIContext().postFrameCallback(new ConversationFrame(inspect)); return;
      }
      // An estimated native scroll offset can already equal the request while real rows still lie elsewhere.
      // A correction uses only the measured row geometry for this width, type size and transcript.
      if (measured && Math.abs(position-expected) > 0.67 && corrections < 2) {
        this.scroller.scrollBy(0,position-expected); corrections++; previous = NaN; stable = 0; frames = 0;
        this.getUIContext().postFrameCallback(new ConversationFrame(inspect)); return;
      }
      this.lastManualAnchor = this.visibleReadingAnchor() || this.lastManualAnchor;
      if (index === this.lines.length) this.rememberTailPosition(Math.max(0,(measured ? position : expected)+this.transcriptEndInset()));
    };
    this.getUIContext().postFrameCallback(new ConversationFrame(inspect));
  }
  reflowReadingSize(before: number, next: number): void {
    const change = ++this.typeChange;
    if (before === next || this.keepSelectedReadingVisible(next,change) || !this.canReflowManualHistory()) return;
    const crossesClass = readingSizeClassChanges(before, next);
    const range = crossesClass ? undefined : this.readingBoundary(before);
    const boundary = range && range.nextIndex < this.lines.length ? range : undefined;
    const oldFrame = this.readingFrameForSize(before);
    const observed = !crossesClass && !boundary && oldFrame ? this.measuredDistanceFromNewest(before,oldFrame) : undefined;
    const distance = crossesClass || boundary ? 0 : observed ??
      (range ? Math.max(0,range.fromBottom+this.transcriptEndInset()) : this.distanceFromTranscriptEnd(before));
    if (distance < 0) return;
    const reference = this.readingFrameForSize(next);
    // Preserve the measured positions before the type change. After returning to a size, native estimates for
    // off-screen row heights may still be stale even while these same visible rows are correctly placed.
    if (observed !== undefined || range?.nextIndex === this.lines.length) this.captureReadingFrame(before,distance);
    const epoch = this.readingEpoch, motion = this.readingMotion, target = this.model.target();
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const count = this.lines.length, last = this.lines[count-1];
    const current = (): boolean => change === this.typeChange && this.readingEpoch === epoch &&
      this.readingMotion === motion && this.environment.fontScale === next && this.model.owns(generation,scope) &&
      this.model.target() === target && this.lines.length === count && this.lines[count-1] === last &&
      this.canReflowManualHistory();
    const observer = this.getUIContext().getUIObserver();
    const afterLayout = (): void => {
      observer.off('didLayout', afterLayout);
      if (!current()) return;
      if (crossesClass) { this.jumpToLatest(); return; }
      let previousExtent = -1, previousViewport = -1, stableFrames = 0, remaining = 12;
      const afterResize = (): void => {
        if (!current()) return;
        const extent = this.scroller.contentSize().height, viewport = this.transcriptHeight;
        stableFrames = Math.abs(extent-previousExtent) < 0.1 && Math.abs(viewport-previousViewport) < 0.1 ? stableFrames+1 : 0;
        previousExtent = extent; previousViewport = viewport;
        if (stableFrames < 2 && --remaining > 0) {
          this.getUIContext().postFrameCallback(new ConversationFrame(afterResize));
          return;
        }
        // The inverted iPhone transcript keeps the distance from its newest row within a size class.
        // Native end alignment recalculates the off-screen tail without materializing an entire long history.
        if (boundary) {
          this.tailPosition = undefined;
          this.scroller.scrollToIndex(this.readingPrefix()+boundary.nextIndex,false,ScrollAlign.START,
            { extraOffset:LengthMetrics.vp(-(viewport+boundary.fromBottom)) });
        } else {
          this.scroller.scrollToIndex(this.readingPrefix()+count-1,false,ScrollAlign.END,{ extraOffset:LengthMetrics.vp(-distance) });
        }
        this.settleReadingBoundary(boundary ? boundary.nextIndex : count,
          boundary ? boundary.fromBottom : distance-this.transcriptEndInset(),next,current,reference);
      };
      this.getUIContext().postFrameCallback(new ConversationFrame(afterResize));
    };
    observer.on('didLayout', afterLayout);
  }
  private approachHistory(start: number): void {
    if (start < this.firstVisibleIndex) this.pageHistory(start);
  }
  /** At the top, a pull reads the next page even when the list did not move; a failed page is read again. */
  pullHistory(offset: number): void {
    // onWillScroll also calls this for anchor restoration. Only userScroll has
    // the native source, so this callback can request a page but never re-arm.
    if (offset < 0 && this.firstVisibleIndex < this.readingPrefix()) this.pageHistory(this.firstVisibleIndex, true);
  }
  reachedEarliest(): void {
    if (this.userScrolling) this.pageHistory(this.firstVisibleIndex, true);
  }
  /** Read the next older page as the reader nears the top. Each page is read once, unless its read failed. */
  private pageHistory(start: number, atTop: boolean = false): void {
    const cursor = this.model.oldestTranscriptSeq;
    const history = this.model.transcriptHistory?.();
    if (this.autoPageHistory !== history) {
      this.autoPageHistory = history;
      this.autoPageCursor = -1;
      this.autoEarlierBudget?.reset();
    }
    const retry = this.earlierFailed && Date.now() - this.earlierFailedAt >= historyRetryMs;
    if (this.model.selected.kind !== 'session' || !this.userScrolling || this.atEnd ||
      this.readingLoading || !this.model.hasMoreMessages || cursor <= 0 || (this.autoPageCursor === cursor && !retry) ||
      start > this.readingPrefix() + 5 || (!atTop && this.autoEarlierBudget && !this.autoEarlierBudget.allowAutoFill())) return;
    this.autoPageCursor = cursor;
    void this.loadEarlier(false);
  }
  keyboardHeightChanged(): void {
    const next = this.environment.keyboardHeightPx;
    const prev = this.lastKeyboardHeightPx;
    this.lastKeyboardHeightPx = next;
    if (next === prev || !this.active || this.readingRestoring || this.showWelcome()) return;
    if (next > 0 && this.atEnd) {
      this.atEnd = true;
      this.anchor.atEnd = true;
      const epoch = this.readingEpoch, motion = this.readingMotion;
      this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
        if (!this.active || this.readingEpoch !== epoch || this.readingRestoring || this.showWelcome()) return;
        if (this.atEnd && this.readingMotion === motion) {
          Motion.run(this.getUIContext(), Motion.keyboard(this.environment), (): void => {
            this.scroller.scrollEdge(Edge.Bottom);
          });
        }
      }));
    }
  }
  dockHeightChanged(): void {
    if (!this.readingRestoring && this.atEnd && this.active && !this.showWelcome()) this.followReading();
  }
  transcriptViewportChanged(height:number):void {
    if (!Number.isFinite(height) || height <= 0 || Math.abs(height-this.transcriptHeight) < 0.1) return;
    this.transcriptHeight = height;
    if (this.active && !this.readingRestoring) this.timelinePositionChanged();
  }
  private updateJumpAvailability(): void {
    if (this.atEnd || !this.lines.length || this.transcriptHeight <= 0) {
      this.jumpAvailable = false;
      return;
    }
    const index = this.readingPrefix() + this.lines.length - 1;
    if (this.lastVisibleIndex < index) {
      this.jumpAvailable = this.lastVisibleIndex >= 0;
      return;
    }
    // A visible last row can be taller than the viewport. iPhone allows a 100pt
    // glance above the latest reply before the arrow appears.
    try {
      const last = this.scroller.getItemRect(index);
      this.jumpAvailable = last.height > 0 && last.y + last.height - this.transcriptHeight > 100;
    } catch (_) { /* The row can leave the viewport between the index and geometry callbacks. */ }
  }
  visibleRangeChanged(start: number, end: number): void {
    this.trackHistoryRendering(end);
    this.approachHistory(start);
    this.lastVisibleIndex = end;
    this.firstVisibleIndex = start;
    this.markVisibleQuestionsInViewport(start, end);
    if (!this.scrollingByHand) { this.recordReading(start); this.rememberTailPosition(); }
  }
  userScroll(offset: number, source: ScrollSource): void {
    if (!offset || ![ScrollSource.DRAG, ScrollSource.FLING, ScrollSource.OTHER_USER_INPUT,
      ScrollSource.SCROLL_BAR, ScrollSource.SCROLL_BAR_FLING].includes(source)) return;
    const newGesture = !this.scrollingByHand;
    this.trackScrollMotion(offset, source);
    this.userScrolling = true;
    this.relationAnchor = undefined;
    if (offset < 0) this.atEnd = false;
    const direct = source === ScrollSource.DRAG || source === ScrollSource.SCROLL_BAR || source === ScrollSource.OTHER_USER_INPUT;
    if (direct && newGesture && !this.readingLoading) {
      this.autoEarlierBudget?.observeUserScroll(offset);
      if (offset < 0 && !this.earlierFailed) this.autoPageCursor = -1;
    }
    if (!this.atEnd && !this.resumeHistory) this.trackHistoryRendering(this.lastVisibleIndex);
  }
  reachedLatest(): void {
    if (!this.active || this.relationAnchor || this.photoOpen || !this.scroller.isAtEnd()) return;
    this.atEnd = true; this.unseenLatest = false; this.jumpAvailable = false;
  }
  jumpToLatest(): void {
    this.cancelReadingRestore();
    this.relationAnchor = undefined;
    if (this.readingHeader && this.headerOwner) this.readingHeader.overlay(this.headerOwner,'jump',false);
    this.sendAnchorMotion++;
    this.readingMotion++; this.inspectionRevision++; this.inspectingWork = false; this.userScrolling = false;
    this.tailPosition = undefined; this.scrollingByHand = false; this.lastManualAnchor = undefined; this.jumpAvailable = false;
    if (this.anchor) this.anchor.atEnd = true;
    this.followEpoch = -1;
    this.atEnd = true; this.unseenLatest = false;
    if (this.resumeHistory) this.releaseHistoryRendering();
    if (this.timelinePending) this.syncTimeline();
    if (this.readingPlan) this.setPlanReading(this.readingPlan, false);
    try { this.scroller.scrollEdge(Edge.Bottom); } catch (_) { /* The first send can precede List attachment. */ }
    this.followReading();
  }
  releaseHistoryRendering(): void {
    const resume = this.resumeHistory;
    this.resumeHistory = undefined;
    resume?.();
  }
  private trackHistoryRendering(last: number): void {
    const hold = this.active && this.userScrolling && !this.atEnd &&
      this.model.selected.kind === 'session' && (this.scrollingByHand || last < this.readingPrefix() + this.lines.length - 1);
    if (hold && !this.resumeHistory) this.resumeHistory = this.model.holdHistoryRendering();
    else if (!hold && this.resumeHistory) this.releaseHistoryRendering();
  }
  finishScroll(): void {
    if (this.userScrolling) this.reachedLatest();
    if (this.scrollingByHand) {
      this.recordReading(this.firstVisibleIndex);
      this.rememberTailPosition();
    }
    this.lastDragSample = 0;
    this.finishReadingMotion();
    this.userScrolling = false;
    if (this.resumeHistory) this.releaseHistoryRendering();
    if (this.timelinePending) this.syncTimeline();
    this.tailLayoutChanged();
  }
  private tailLayoutChanged(): void {
    if (this.active && this.atEnd && !this.userScrolling && !this.scroller.isAtEnd()) this.followReading();
  }
  timelinePositionChanged(): void {
    if (this.readingRestoring || this.searchHitId && this.searchedHit !== this.hitScope()) { this.scheduleReading(); return; }
    if (!this.active || this.showWelcome()) return;
    const epoch = this.readingEpoch, motion = this.readingMotion, follow = this.atEnd;
    this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
      if (!this.active || this.readingEpoch !== epoch || this.readingRestoring || this.showWelcome()) return;
      if (follow && this.atEnd && this.readingMotion === motion && !this.userScrolling && !this.inspectingWork &&
        !this.relationAnchor && !this.photoOpen) this.scroller.scrollEdge(Edge.Bottom);
      else this.updateJumpAvailability();
    }));
  }
  holdWorkReading(change: () => void): void {
    const anchor = this.active ? this.visibleReadingAnchor() : undefined;
    if (!anchor) { change(); return; }
    const epoch = this.readingEpoch, motion = this.readingMotion, ticket = ++this.inspectionRevision;
    this.inspectingWork = true;
    change();
    this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
      if (ticket !== this.inspectionRevision) return;
      this.inspectingWork = false;
      if (!this.active || epoch !== this.readingEpoch || motion !== this.readingMotion) return;
      const visibleId = this.hiddenProcessAnchors.get(anchor.id) || anchor.id;
      const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', visibleId);
      if (index < 0) return;
      const nativeIndex = this.readingPrefix() + index;
      try {
        const rect = this.scroller.getItemRect(nativeIndex);
        if (!rect.height || Math.abs(rect.y - anchor.offset) > Tokens.hairline) {
          this.scroller.scrollToIndex(nativeIndex, false, ScrollAlign.START, { extraOffset: LengthMetrics.vp(-anchor.offset) });
        }
      } catch (_) { /* The destination can disappear between measuring the row and the layout callback. */ }
    }));
  }
  followReading(): void {
    if (this.relationAnchor || !this.active || !this.atEnd || this.userScrolling || this.inspectingWork || this.photoOpen || this.followEpoch === this.readingEpoch) return;
    const epoch = this.readingEpoch, inspection = this.inspectionRevision, motion = this.readingMotion;
    this.followEpoch = epoch;
    this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
      if (this.followEpoch === epoch) this.followEpoch = -1;
      if (epoch === this.readingEpoch && motion === this.readingMotion && !this.relationAnchor &&
        inspection === this.inspectionRevision && !this.inspectingWork && !this.userScrolling && !this.photoOpen && this.active && this.atEnd) this.scroller.scrollEdge(Edge.Bottom);
    }));
  }
  /** The row the reader is on, unless the view follows the latest. Work disclosure and a linked-chat return keep their own anchors. */
  readingPlace(): ReadingAnchor | undefined {
    return this.active && !this.atEnd && !this.inspectingWork && !this.relationAnchor ? this.visibleReadingAnchor() : undefined;
  }
  /** Rows added or removed above the reader leave that row where it was, in the same layout pass. */
  keepReadingPlace(place: ReadingAnchor | undefined, before: number): void {
    if (!place) return;
    const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', place.id);
    if (index < 0 || index === before) return;
    try {
      this.scroller.scrollToIndex(this.readingPrefix() + index, false, ScrollAlign.START, { extraOffset: LengthMetrics.vp(-place.offset) });
    } catch (_) { /* A list that is not laid out yet has no place to keep. */ }
  }
  /** While the view follows the latest, the next layout starts at the end; the frame callback then settles measured rows. */
  pinLatest(): void {
    if (!this.active || !this.atEnd || this.userScrolling || this.inspectingWork || this.photoOpen || !this.lines.length) return;
    try { this.scroller.scrollEdge(Edge.Bottom); } catch (_) { /* A list that is not laid out yet starts at its end. */ }
  }
  historyLabel(): string {
    return !this.model.connected ? 'offline' : this.readingLoading ? 'loading' : this.earlierFailed ? 'chat_history_failed' : 'load_more';
  }
  markLatest(lines: ConversationLine[]): void {
    const m = this.model.messages[this.model.messages.length - 1], last = lines[lines.length - 1];
    const work = m?.work, steps = work?.inspectionSteps;
    const step = steps?.length ? steps[steps.length - 1] : undefined;
    const result = step?.kind === 'tool' ? step.result : undefined;
    const text = m?.text || '';
    const marker = last ? JSON.stringify([last.id, last.plan?.current, last.plan?.done, last.decision?.status, m?.id,
      text.length, text.slice(-128), m?.liveSummary, m?.deliveryState, m?.failed, m?.turnDuration,
      work?.toolCount, work?.unresolvedToolCount, work?.thoughtCount, step?.id, result?.id, result?.text?.length]) : '';
    if (this.tailMarker && marker && marker !== this.tailMarker && (!this.atEnd || this.photoOpen)) this.unseenLatest = true;
    this.tailMarker = marker;
  }
  setPlanReading(id: string, open: boolean): void {
    if (!open && id !== this.readingPlan) return;
    this.readingPlan = open ? id : '';
    const index = open ? this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', id) : -1;
    this.beforePlan = index > 0 ? this.lines[index - 1].id : '';
  }
  private markVisibleQuestionsInViewport(start: number, end: number): void {
    if (!this.active || !this.model.isChat()) return;
    const prefix = this.readingPrefix();
    const firstIdx = Math.max(0, start - prefix);
    const lastIdx = Math.min(this.lines.length - 1, end - prefix);
    if (lastIdx < firstIdx || !this.lines.length) return;
    const reads = this.model.questionReadsFor(this.model.selected);
    const toMark: string[] = [];
    for (let i = 0; i <= lastIdx && i < this.lines.length; i++) {
      const msg = this.lines[i]?.message;
      if (!msg || msg.role !== 'user') continue;
      // Scan forward across intermediate process/work/plan lines until the next user turn
      // to find this question's assistant reply line and check whether it entered the viewport.
      let firstReplyIdx = -1;
      let replyMsg: ChatMessage | undefined = undefined;
      for (let j = i + 1; j < this.lines.length; j++) {
        const candidateMsg = this.lines[j]?.message;
        if (candidateMsg?.role === 'user') break;
        if (candidateMsg?.role === 'assistant') {
          if (firstReplyIdx < 0) firstReplyIdx = j;
          if (!candidateMsg.narration) {
            firstReplyIdx = j;
            replyMsg = candidateMsg;
            break;
          }
          if (!replyMsg) replyMsg = candidateMsg;
        }
      }
      if (firstReplyIdx < firstIdx || firstReplyIdx > lastIdx || !replyMsg) continue;
      const key = questionEntryKey(msg.itemId || msg.id);
      if (key && isQuestionAnswerUnread(key, replyMsg.at, reads) && !toMark.includes(key)) {
        toMark.push(key);
      }
    }
    if (toMark.length > 0) {
      void this.model.markQuestionAnswersRead(toMark, this.model.selected);
    }
  }
}
