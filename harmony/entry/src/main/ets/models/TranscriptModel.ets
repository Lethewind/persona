import { decisionSourceItem } from './InteractionHistory';
import type { LiveToolCall } from '../core/Domain';
import type { TranscriptItem, TranscriptBatch, TranscriptSnapshot } from '../core/Domain';
import { TranscriptReducer, TranscriptSync, currentTurnStartedAt, transcriptExchanges } from '../core/Domain';
import { CoreContinuityDriver } from '../core/CoreContinuityDriver';
import type { ContinuityCoreFactory, ContinuityState } from '../core/CoreContinuityDriver';
import type { Request } from '../core/rustcore/WireTypes';
import { ConversationPlanReplay, samePlanSummary } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import type { TailBranchSummary } from '../core/RewindEdit';
import { parseTailBranches } from '../core/RewindEdit';
import { HubRepository, segment } from './HubRepository';
import { ResourceRow, Wire } from './Wire';
import { LocalStore } from '../platform/LocalStore';
import { boundedTranscriptCache } from '../core/TranscriptCache';
import {
  BoundedFeedMemoryCache,
  MAX_CACHED_CATCHUP_PAGES,
  feedMemoryCacheFor,
  validateCachedDeltaBatch
} from '../core/FeedCacheSync';
import { chatTrace, SnapshotIndexCache } from '../core/ChatDiagnostics';
import { DELTA_PACER_WINDOW_MS, DeltaPacer } from '../core/DeltaPacer';
import {
  BackgroundFoldSessionCache,
  backgroundFoldRangeQuery,
  isServerBackgroundFold,
  type ExpandedBackgroundFold,
} from '../core/UnifiedBackgroundFold';
import type { ItemsLoadFailure } from '../core/ItemsLoadRecovery';
import {
  classifyItemsError,
  FALLBACK_ITEMS_FAILURE,
  ITEMS_AUTO_RETRY_DELAYS_MS,
  itemsAutoRetryDelayMs
} from '../core/ItemsLoadRecovery';

export interface TranscriptLoadState {
  readonly anchored: boolean;
  readonly partial: boolean;
  readonly pageError: ItemsLoadFailure | null;
  readonly retrying: boolean;
  readonly autoRetryPending: boolean;
}

export interface TranscriptModelOptions {
  readonly onLoadState?: (state: TranscriptLoadState) => void;
  readonly autoRetry?: boolean;
  readonly retryDelaysMs?: readonly number[];
  readonly continuityCoreFactory?: ContinuityCoreFactory | null;
  /**
   * Default folded mode requests server background folds (`fold_background=1`) on list reads.
   * Incremental `after_seq`, range expansion and export/full-log reads never send it. Defaults
   * to true; an older hub simply ignores the unknown query parameter.
   */
  readonly backgroundFold?: boolean;
}

// One full provider snapshot. The Hub transport's own connection state is tracked separately.
class ToolActivityFrame {
  calls: LiveToolCall[] = [];
  summary: string = '';
  thinking: boolean = false;
  active: boolean = false;
  retryCount: string = '';
  compacting: boolean = false;

  static read(data: Record<string, Object>): ToolActivityFrame {
    const frame = new ToolActivityFrame(), seen = new Set<string>();
    for (const record of Wire.rows(data, 'tools')) {
      const id = Wire.text(record, 'id'), name = Wire.text(record, 'name');
      if (id && name && !seen.has(id)) {
        seen.add(id); frame.calls.push({id, name});
      }
    }
    frame.summary = typeof data['summary'] === 'string' ? Wire.text(data, 'summary').trim() : '';
    frame.thinking = data['thinking'] === true; frame.active = data['active'] === true; frame.compacting = data['compacting'] === true;
    const attempt = data['retry_attempt'], max = data['retry_max'];
    if (typeof attempt === 'number' && typeof max === 'number' && Number.isSafeInteger(attempt) &&
        Number.isSafeInteger(max) && attempt > 0 && max >= attempt) frame.retryCount = String(attempt) + '/' + String(max);
    return frame;
  }
  hasActivity(): boolean { return !!(this.calls.length || this.summary || this.thinking || this.active || this.retryCount || this.compacting); }
  same(other: ToolActivityFrame): boolean {
    return this.summary === other.summary && this.thinking === other.thinking && this.active === other.active &&
      this.retryCount === other.retryCount && this.compacting === other.compacting && this.calls.length === other.calls.length &&
      this.calls.every((tool, i) => tool.id === other.calls[i].id && tool.name === other.calls[i].name);
  }
}

interface OlderPage {
  ownerEpoch: number;
  ownerGen: number;
  before: number;
  request: Promise<Record<string, Object>>;
  turnStartedAt?: number;
}

interface BatchTraceSnapshot {
  count: number;
  history: string | null;
  resets: number;
}

interface EffectWaiter {
  readonly epoch: number;
  readonly gen: number;
  attached: boolean;
  readonly promise: Promise<void>;
  resolve: () => void;
  reject: (error: Error) => void;
}

// A visible conversation owns its subscription, paging and continuity state.
export class TranscriptModel {
  /** Optional off-thread snapshot packer (bound to `packTranscriptSnapshot` in `EntryAbility`). */
  static snapshotPacker: ((snapshot: TranscriptSnapshot) => Promise<string>) | undefined = undefined;
  decisionSource(toolUseId: string): string { return decisionSourceItem(this.currentItems(), toolUseId); }
  history(): string { return this.currentHistory() || ''; }
  tailBranches(): readonly TailBranchSummary[] { return this.latestTailBranches; }
  readonly reducer: TranscriptReducer = new TranscriptReducer();
  private sync: TranscriptSync = new TranscriptSync(this.reducer);
  private readonly driver: CoreContinuityDriver;
  private unanchoredReducer: TranscriptReducer | null = null;
  private pendingHistory: string | null = null;
  private pendingAuthoritativeHistory: string | null = null;
  private historyEpoch: number = 0;
  private latestTailBranches: TailBranchSummary[] = [];
  private active: boolean = true;
  private historyReady: boolean = false;
  private fillRunning: boolean = false;
  private deferringCatchupPersist: boolean = false;
  private catchupPages: number = 0;
  private pendingAuthoritativeReplace: boolean = false;
  private fillOpId: number = 0;
  private bufferedOlder?: OlderPage;
  private warmedBefore: number = -1;
  private mergingOlder?: Promise<void>;
  private mergingEpoch: number = -1;
  private receiveChain: Promise<void> = Promise.resolve();
  private readonly pendingOlderWaiters: EffectWaiter[] = [];
  private readonly activeFoldWaiters: Map<string, EffectWaiter> = new Map<string, EffectWaiter>();
  private readonly activeRangeOps: Map<string, Promise<void>> = new Map<string, Promise<void>>();
  private refreshing: boolean = false;
  private opening: boolean = false;
  private lastVerifiedHistory: number = 0;
  // A directory notification is a fallback for quiet/legacy sessions. Live batches and explicit reads remain immediate.
  canDeferDirectoryRead(): boolean {
    return this.opening || this.refreshing || this.lastVerifiedHistory > 0 && Date.now() - this.lastVerifiedHistory < 15000;
  }
  private refreshAgain: boolean = false;
  private fillRequested: boolean = false;
  private pendingFetches: Promise<void> = Promise.resolve();
  private static readonly PERSIST_THROTTLE_MS: number = 30000;
  private persistTimer: number = -1;
  private persistDirty: boolean = false;
  private lastPersistAt: number = 0;
  private lastPersistedPayload: string = '';
  private persistSequence: number = 0;
  private pendingPersist: Promise<void> = Promise.resolve();
  private readonly liveSubscription: boolean;
  private historyReaders: number = 0;
  private pendingItems: boolean = false;
  private pendingTools: boolean = false;
  private pendingPreview: boolean = false;
  private publishedVersion: number = -1;
  private cachedStamp: string = '';
  get readingHistory(): boolean { return this.historyReaders > 0; }
  private publishedItems: readonly TranscriptItem[] = [];
  private liveText: string = '';
  private toolActivity: ToolActivityFrame = new ToolActivityFrame();
  private paneThinking: boolean = false;
  private paneCompacting: boolean = false;
  get historyKey(): string { return this.currentHistory() || ''; }
  /**
   * Monotonic history-replacement generation. Bumped in `observeHistory` whenever the node reports
   * a new transcript `history` (which can reuse session/seq/fold ids). UI caches keyed by fold id
   * invalidate on this same boundary, matching the model's own background-fold cache clear.
   */
  get historyGeneration(): number { return this.historyEpoch; }
  get continuityMode(): 'rustcore' | 'fallback' { return this.driver.mode; }
  get continuityDriver(): CoreContinuityDriver { return this.driver; }
  get liveTools(): readonly LiveToolCall[] { return this.toolActivity.calls; }
  get liveSummary(): string { return this.toolActivity.summary; }
  get liveThinking(): boolean { return this.toolActivity.thinking || this.paneThinking; }
  get liveCompacting(): boolean { return this.paneCompacting || this.toolActivity.compacting; }
  get liveActive(): boolean { return this.toolActivity.active; }
  get liveRetryCount(): string { return this.toolActivity.retryCount; }
  private readonly toolsChanged: () => void;
  private liveThrough: number = 0;
  private liveEndTimer: number = -1;
  private deltaTimer: number = -1;
  private readonly pacer: DeltaPacer = new DeltaPacer(DELTA_PACER_WINDOW_MS);
  private readonly row: ResourceRow;
  private readonly repository: HubRepository;
  private readonly local: LocalStore;
  private readonly key: string;
  private readonly publish: (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean) => void;
  private readonly failure: (error: Error) => void;
  private readonly preview: (text: string) => void;
  private readonly onLoadState?: (state: TranscriptLoadState) => void;
  private readonly autoRetryEnabled: boolean;
  private readonly retryDelaysMs: readonly number[];
  private _anchored: boolean = false;
  private rewritingAnchoredHistory: boolean = false;
  private _partial: boolean = false;
  private _pageError: ItemsLoadFailure | null = null;
  private _retrying: boolean = false;
  private _autoRetryPending: boolean = false;
  private autoRetryAttempts: number = 0;
  private autoRetryTimer: number = -1;
  private traceResets: number = 0;
  private readonly foldItemsCache: SnapshotIndexCache<TranscriptItem> = new SnapshotIndexCache<TranscriptItem>();
  // Default folded list reads ask the hub for server background folds (#35466). A temporary full-log
  // read disables it; incremental/range reads never use it. Unknown param is ignored by old hubs.
  private backgroundFoldEnabled: boolean = true;
  // Session-memory-only expansion cache for scope="background" placeholders (never persisted).
  private readonly backgroundFoldCache: BackgroundFoldSessionCache = new BackgroundFoldSessionCache();
  private readonly backgroundFoldOps: Map<string, Promise<ExpandedBackgroundFold>> = new Map();

  get anchored(): boolean { return this._anchored; }
  get partial(): boolean { return this._partial; }
  get pageError(): ItemsLoadFailure | null { return this._pageError; }
  get retrying(): boolean { return this._retrying; }
  get autoRetryPending(): boolean { return this._autoRetryPending; }
  get hasPendingAutoRetryTimer(): boolean { return this.autoRetryTimer !== -1; }

  constructor(row: ResourceRow, repository: HubRepository, local: LocalStore, key: string,
    publish: (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean) => void, failure: (error: Error) => void,
    preview: (text: string) => void = (_text: string): void => {}, toolsChanged: () => void = (): void => {},
    liveSubscription: boolean = true, options?: TranscriptModelOptions) {
    this.row = row; this.repository = repository; this.local = local; this.key = key; this.publish = publish; this.failure = failure; this.preview = preview; this.toolsChanged = toolsChanged;
    this.liveSubscription = liveSubscription;
    this.onLoadState = options?.onLoadState;
    this.autoRetryEnabled = options?.autoRetry ?? true;
    this.retryDelaysMs = options?.retryDelaysMs ?? ITEMS_AUTO_RETRY_DELAYS_MS;
    this.backgroundFoldEnabled = options?.backgroundFold ?? true;
    const chatScope = row.machine + '/' + (row.session || row.id);
    this.driver = new CoreContinuityDriver(chatScope, {
      clientFactory: options?.continuityCoreFactory,
      fallbackReducer: this.reducer,
      fallbackSync: this.sync,
      callbacks: {
        onStateChanged: (_state: ContinuityState, _opsCount: number): void => {
          this.handleDriverStateChanged();
        },
        onEffect: (request: Request, foldId: string | null): void => {
          this.handleDriverEffect(request, foldId);
        },
        onRejected: (_reason: string): void => {
          this.settlePendingEffectWaiters();
        }
      }
    });
  }
  private effectiveHistory(): string | null {
    return this.pendingHistory ?? this.currentHistory();
  }
  private createEffectWaiter(epoch: number, gen: number): EffectWaiter {
    let resolveFn: () => void = () => {};
    let rejectFn: (error: Error) => void = (_error: Error) => {};
    const promise = new Promise<void>((resolve: () => void, reject: (error: Error) => void) => {
      resolveFn = resolve;
      rejectFn = reject;
    });
    return { epoch, gen, attached: false, promise, resolve: resolveFn, reject: rejectFn };
  }
  private settlePendingEffectWaiters(): void {
    while (this.pendingOlderWaiters.length > 0) {
      const waiter = this.pendingOlderWaiters.shift();
      if (waiter) waiter.resolve();
    }
    this.activeFoldWaiters.forEach((waiter: EffectWaiter) => {
      waiter.resolve();
    });
    this.activeFoldWaiters.clear();
    this.activeRangeOps.clear();
  }
  private enqueueRustReceive(task: () => Promise<void>): Promise<void> {
    const next = this.receiveChain.then(task);
    this.receiveChain = next.catch(() => {});
    return next;
  }
  private currentItems(): readonly TranscriptItem[] {
    return this.unanchoredReducer ? this.unanchoredReducer.items : this.driver.items;
  }
  private currentHistory(): string | null {
    return this.unanchoredReducer ? this.unanchoredReducer.history : this.driver.history;
  }
  private currentCovered(): number {
    return this.unanchoredReducer ? this.unanchoredReducer.covered : this.driver.covered;
  }
  private currentHasMore(): boolean | null {
    return this.unanchoredReducer ? this.unanchoredReducer.hasMore : this.driver.hasMore;
  }
  private currentLoadedOnce(): boolean {
    return this.unanchoredReducer ? this.unanchoredReducer.loadedOnce : this.driver.loadedOnce;
  }
  private currentFirstSeq(): number | null {
    return this.unanchoredReducer ? this.unanchoredReducer.firstSeq : this.driver.firstSeq;
  }
  private currentContentVersion(): number {
    return this.unanchoredReducer ? this.unanchoredReducer.contentVersion : this.driver.contentVersion;
  }
  private currentSnapshot(): TranscriptSnapshot {
    return this.unanchoredReducer ? this.unanchoredReducer.snapshot() : this.driver.snapshot();
  }
  private ensureUnanchoredOverlay(): TranscriptReducer {
    if (!this.unanchoredReducer) {
      const overlay = new TranscriptReducer();
      overlay.restore(this.driver.snapshot());
      this.unanchoredReducer = overlay;
    }
    return this.unanchoredReducer;
  }
  private clearUnanchoredOverlay(): void {
    this.unanchoredReducer = null;
  }
  private handleDriverStateChanged(): void {
    if (this.pendingHistory !== null && this.driver.history === this.pendingHistory) {
      this.pendingHistory = null;
    }
  }
  loadState(): TranscriptLoadState {
    return {
      anchored: this._anchored,
      partial: this._partial,
      pageError: this._pageError,
      retrying: this._retrying,
      autoRetryPending: this._autoRetryPending
    };
  }
  private emitLoadState(): void {
    if (this.onLoadState) this.onLoadState(this.loadState());
  }
  private clearAutoRetryTimer(): void {
    if (this.autoRetryTimer !== -1) {
      clearTimeout(this.autoRetryTimer);
      this.autoRetryTimer = -1;
    }
  }
  private markAuthoritativeAnchored(): void {
    this.clearAutoRetryTimer();
    this.clearUnanchoredOverlay();
    this._anchored = true;
    this.rewritingAnchoredHistory = false;
    this._partial = false;
    this._pageError = null;
    this._autoRetryPending = false;
    this.autoRetryAttempts = 0;
    this.emitLoadState();
  }
  private scheduleAutoRetry(): void {
    if (!this.active || !this.autoRetryEnabled || (this._anchored && !this._partial)) {
      this.clearAutoRetryTimer();
      this._autoRetryPending = false;
      this.emitLoadState();
      return;
    }
    if (this._pageError && !this._pageError.retryable) {
      this.clearAutoRetryTimer();
      this._autoRetryPending = false;
      this.emitLoadState();
      return;
    }
    if (this.autoRetryTimer !== -1) return;
    const delay = itemsAutoRetryDelayMs(this.autoRetryAttempts, this.retryDelaysMs);
    if (delay === null) {
      this._autoRetryPending = false;
      this.emitLoadState();
      return;
    }
    const epoch = this.historyEpoch;
    const gen = this.driver.generation;
    this._autoRetryPending = true;
    this.emitLoadState();
    this.autoRetryTimer = setTimeout(() => {
      this.autoRetryTimer = -1;
      if (!this.active || !this.currentRead(epoch, gen) || (this._anchored && !this._partial)) {
        this._autoRetryPending = false;
        this.emitLoadState();
        return;
      }
      this.autoRetryAttempts++;
      this._autoRetryPending = false;
      this.emitLoadState();
      void this.latest();
    }, delay);
  }
  pauseAutoRetry(): void {
    this.clearAutoRetryTimer();
    if (this._autoRetryPending) {
      this._autoRetryPending = false;
      this.emitLoadState();
    }
  }
  async retryNow(): Promise<void> {
    if (!this.active) return;
    this.clearAutoRetryTimer();
    this.autoRetryAttempts = 0;
    this._autoRetryPending = false;
    this._retrying = true;
    this.emitLoadState();
    try {
      await this.latest();
    } finally {
      if (this.active) {
        this._retrying = false;
        this.emitLoadState();
      }
    }
  }
  async onSocketReconnected(): Promise<void> {
    if (!this.active) return;
    if (this.liveSubscription) {
      await this.driver.reconnect(this._anchored);
    }
    if (!this.active) return;
    if (!this._anchored && (!this._pageError || this._pageError.retryable)) {
      this.clearAutoRetryTimer();
      this.autoRetryAttempts = 0;
      this._autoRetryPending = false;
      this.emitLoadState();
      await this.latest();
    }
  }
  // A historical viewport can finish a gesture without rebuilding its live tail.
  // The reducer continues accepting every event. Explicit history reads still publish immediately.
  holdHistoryRendering(): () => void {
    this.historyReaders++;
    let released = false;
    return (): void => {
      if (released) return;
      released = true; this.historyReaders--;
      if (!this.active || this.historyReaders > 0) return;
      const items = this.pendingItems, tools = this.pendingTools, preview = this.pendingPreview;
      this.pendingItems = false; this.pendingTools = false; this.pendingPreview = false;
      if (preview) this.preview(this.liveText);
      if (items) this.emit();
      else if (tools) this.toolsChanged();
    };
  }
  private notifyPreview(): void {
    if (this.historyReaders > 0) this.pendingPreview = true;
    else this.preview(this.liveText);
  }
  private replaceLiveTools(frame: ToolActivityFrame, paneThinking: boolean, paneCompacting: boolean = false): void {
    if (paneThinking === this.paneThinking && paneCompacting === this.paneCompacting && frame.same(this.toolActivity)) return;
    this.toolActivity = frame; this.paneThinking = paneThinking; this.paneCompacting = paneCompacting;
    this.notifyToolDisplay();
  }
  private notifyToolDisplay(): void {
    if (this.historyReaders > 0) this.pendingTools = true;
    else this.toolsChanged();
  }
  clearLive(): void {
    this.clearPreview();
    this.replaceLiveTools(new ToolActivityFrame(), false);
  }
  private deltaPacerKey(): string {
    return this.key + ':' + this.row.machine + ':' + (this.row.session || this.row.id);
  }
  private clearDeltaTimer(): void {
    if (this.deltaTimer !== -1) {
      clearTimeout(this.deltaTimer);
      this.deltaTimer = -1;
    }
  }
  private pendingOrLiveText(): string {
    return this.pacer.pendingText(this.deltaPacerKey()) ?? this.liveText;
  }
  private commitPreview(text: string): void {
    if (!this.active) return;
    if (this.previewLandedForText(text)) {
      this.clearPreview();
      return;
    }
    if (text === this.liveText) return;
    this.liveText = text;
    this.notifyPreview();
  }
  private commitDuePreview(): void {
    if (!this.active) return;
    const dueText = this.pacer.due(this.deltaPacerKey());
    if (dueText !== undefined) this.commitPreview(dueText);
  }
  private flushBufferedPreview(): void {
    this.clearDeltaTimer();
    const trailing = this.pacer.flush(this.deltaPacerKey());
    if (trailing !== undefined && this.active) this.commitPreview(trailing);
  }
  clearPreview(): void {
    this.clearDeltaTimer();
    this.pacer.reset(this.deltaPacerKey());
    if (this.liveEndTimer !== -1) clearTimeout(this.liveEndTimer);
    this.liveEndTimer = -1;
    if (this.liveText) { this.liveText = ''; this.notifyPreview(); }
  }
  private receivePreview(text: string): void {
    if (!this.active) return;
    if (!text) {
      // Flush any trailing coalesced characters immediately when the turn/delta stream ends,
      // and keep them visible briefly until the durable transcript item lands.
      this.flushBufferedPreview();
      if (this.liveText && this.liveEndTimer === -1) this.liveEndTimer = setTimeout(() => this.clearPreview(), 2500);
      return;
    }
    if (this.liveEndTimer !== -1) clearTimeout(this.liveEndTimer);
    this.liveEndTimer = -1;
    const key = this.deltaPacerKey();
    const pending = this.pacer.pendingText(key);
    if (pending !== undefined ? pending === text : text === this.liveText) return;
    this.liveThrough = this.currentCovered();
    if (this.previewLandedForText(text)) {
      this.clearPreview();
      return;
    }
    const decision = this.pacer.offer(key, text);
    if (decision.kind === 'draw') {
      this.clearDeltaTimer();
      this.commitPreview(decision.text);
    } else if (decision.kind === 'later' && this.deltaTimer === -1) {
      this.deltaTimer = setTimeout(() => {
        this.deltaTimer = -1;
        this.commitDuePreview();
      }, decision.waitMs);
    }
  }
  private previewLanded(): boolean {
    const activeText = this.pendingOrLiveText();
    return this.previewLandedForText(activeText);
  }
  private previewLandedForText(candidate: string): boolean {
    const items = this.publishedItems;
    const text = candidate.trim();
    if (!text) return false;
    let passedEnd = false;
    for (let i = items.length - 1; i >= 0; i--) {
      const item = items[i];
      if (item.kind === 'turn_duration') {
        if (item.seq > this.liveThrough) return true;
        if (passedEnd) return false;
        passedEnd = true; continue;
      }
      if (item.wake || (item.role === 'user' && item.kind === 'text' && !item.queued)) {
        return item.seq > this.liveThrough;
      }
      if (item.role !== 'assistant' || item.kind !== 'text') continue;
      const saved = (item.text || '').trim();
      if (!saved) continue;
      if (saved.startsWith(text)) return true;
      const cut = saved.lastIndexOf('\n…');
      if (item.full_size && cut > 0 && text.startsWith(saved.slice(0, cut))) return true;
      return this.row.kind === 'conversation' && item.seq > this.liveThrough;
    }
    return false;
  }
  private path(query: string): string {
    return '/api/v1/sessions/' + segment(this.row.machine) + '/' + segment(this.row.session || this.row.id) + '/items?' + query;
  }
  /**
   * `fold_background=1` is only for default-folded list reads (latest page and before_seq pages).
   * It is intentionally absent from after_seq increments, from_seq..through_seq range expansion
   * (which carries fold_work=1) and from export/full-log reads. Older hubs ignore unknown params.
   */
  private backgroundFoldParam(): string {
    return this.backgroundFoldEnabled ? '&fold_background=1' : '';
  }
  /** Temporarily switch list reads to the full-log shape (e.g. an explicit full transcript view). */
  setBackgroundFoldEnabled(enabled: boolean): void {
    this.backgroundFoldEnabled = enabled;
  }
  getBackgroundFoldExpansion(foldId: string): ExpandedBackgroundFold | undefined {
    return this.backgroundFoldCache.get(foldId);
  }
  private observeHistory(history?: string | null): boolean {
    const current = this.effectiveHistory();
    if (!history || history === current) return false;
    if (current) {
      this.clearLive();
      this.traceResets++;
    }
    this.pendingHistory = history;
    this.pendingAuthoritativeHistory = null;
    this.publishedVersion = -1; this.cachedStamp = ''; this.publishedItems = []; this.bufferedOlder = undefined; this.warmedBefore = -1;
    this.backgroundFoldCache.clear(); this.backgroundFoldOps.clear();
    this.unanchoredReducer = null;
    this.historyEpoch++;
    this.fillOpId++;
    this.settlePendingEffectWaiters();
    this.sync = new TranscriptSync(this.reducer);
    this.latestTailBranches = [];
    this.fillRunning = false;
    this.deferringCatchupPersist = false;
    this.catchupPages = 0;
    this.pendingAuthoritativeReplace = false;
    this.fillRequested = false;
    this.historyReady = false;
    this._anchored = false;
    this.rewritingAnchoredHistory = false;
    this._partial = false;
    this.clearAutoRetryTimer();
    this._autoRetryPending = false;
    this.autoRetryAttempts = 0;
    return true;
  }
  private observeTailBranches(data: Record<string, Object>, authoritative: boolean): void {
    if (Wire.has(data, 'tail_branches')) {
      const branches = parseTailBranches(data['tail_branches']);
      if (branches.length !== this.latestTailBranches.length ||
        (branches.length > 0 && JSON.stringify(branches) !== JSON.stringify(this.latestTailBranches))) {
        this.latestTailBranches = branches;
      }
    } else if (authoritative && this.latestTailBranches.length > 0) this.latestTailBranches = [];
  }
  private currentRead(epoch: number, gen: number): boolean {
    return this.active && epoch === this.historyEpoch && gen === this.driver.generation;
  }
  private memoryCache(): BoundedFeedMemoryCache {
    return feedMemoryCacheFor(this.local as Object);
  }
  private async cursorWasReplaced(batch: TranscriptBatch): Promise<boolean> {
    const current = this.effectiveHistory();
    if (!current || !batch.history || batch.history === current) return false;
    if (!this.observeHistory(batch.history)) return false;
    // The cursor named a position in the old file. Clear its cache before attempting the replacement read.
    this.memoryCache().delete(this.key);
    this.clearUnanchoredOverlay();
    await this.driver.resetToHistory(batch.history ?? null);
    this.pendingHistory = null;
    this.emit(true, true);
    return true;
  }
  private batch(data: Record<string, Object>): TranscriptBatch {
    // Presence matters: an older server omitted sequencing and has_more rather than returning zero/false.
    const canonical: Record<string, Object> = {};
    canonical['items'] = Wire.rows(data, 'items');
    if (Wire.has(data, 'history')) canonical['history'] = Wire.text(data, 'history');
    if (Wire.has(data, 'from_seq')) canonical['fromSeq'] = Wire.number(data, 'from_seq');
    if (Wire.has(data, 'to_seq')) canonical['toSeq'] = Wire.number(data, 'to_seq');
    if (Wire.has(data, 'committed_to_seq')) canonical['committedToSeq'] = Wire.number(data, 'committed_to_seq');
    if (Wire.has(data, 'backlog')) canonical['backlog'] = Wire.bool(data, 'backlog');
    if (Wire.has(data, 'has_more')) canonical['hasMore'] = Wire.bool(data, 'has_more');
    if (Wire.has(data, 'more_after')) canonical['moreAfter'] = Wire.bool(data, 'more_after');
    if (Wire.has(data, 'fallback')) canonical['fallback'] = Wire.bool(data, 'fallback');
    return canonical as Object as TranscriptBatch;
  }
  async open(): Promise<void> {
    this.opening = true;
    try {
      const epoch = this.historyEpoch;
      const gen = this.driver.generation;
      const memCached = this.memoryCache().get(this.key);
      const cached = memCached ? memCached : await this.local.get('transcript:' + this.key);
      if (!this.active) return;
      if (cached && this.currentRead(epoch, gen)) {
        try {
          const snapshot = JSON.parse(cached) as TranscriptSnapshot;
          this.observeHistory(snapshot.history);
          await this.driver.openChat(snapshot);
          this.pendingHistory = null;
          this.lastPersistedPayload = cached;
          this.emit();
        } catch (_) {
          this.memoryCache().delete(this.key);
        }
      } else if (this.currentRead(epoch, gen)) {
        await this.driver.openChat(null);
      }
      if (!this.active) return;
      if (this.liveSubscription) await this.driver.reconnect(this._anchored);
      await this.latest();
    } finally { this.opening = false; }
  }
  async latest(): Promise<void> {
    if (!this.active) return;
    let release: () => void = () => {};
    this.pendingFetches = new Promise<void>(resolve => { release = resolve; });
    if (this.refreshing) { this.refreshAgain = true; release(); return; }
    this.refreshing = true;
    let epoch = this.historyEpoch;
    const gen = this.driver.generation;
    const coveredBefore = this.driver.covered;
    const historyBefore = this.effectiveHistory();
    try {
      // Keep commentary in chronological order. A legacy work fold can contain several public paragraphs.
      const data = await this.repository.call(this.path('limit=80&lazy_images=1' + this.backgroundFoldParam()));
      if (!this.active || gen !== this.driver.generation) return;
      // An unscoped latest page can still be current if a push established the same history in the meantime.
      if (epoch !== this.historyEpoch && Wire.text(data, 'history') !== this.effectiveHistory()) { this.refreshAgain = true; return; }
      const batch = this.batch(data);
      if (batch.fallback === true) {
        // Degraded fallback page: display items without anchoring, without clearing pageError,
        // without locking loadEarlier (`hasMore`), and without writing to local disk cache.
        const overlay = this.ensureUnanchoredOverlay();
        overlay.mergeUnanchored(batch.items, batch.hasMore ?? null);
        this._partial = true;
        this._pageError = this._pageError ?? FALLBACK_ITEMS_FAILURE;
        this.emit(false);
        this.emitLoadState();
        this.scheduleAutoRetry();
        return;
      }
      const hadUnanchoredGapBefore = this.hasUnanchoredItemsAfter(batch.history ?? null, batch.toSeq ?? null);
      this.clearUnanchoredOverlay();
      this.observeHistory(batch.history);
      this.observeTailBranches(data, true);
      epoch = this.historyEpoch;
      const shouldReplaceAuthoritative = this.pendingAuthoritativeReplace ||
        (!!historyBefore && batch.history === historyBefore && typeof batch.toSeq === 'number' && batch.toSeq < coveredBefore);
      if (shouldReplaceAuthoritative) {
        this.pendingAuthoritativeReplace = false;
        this.memoryCache().delete(this.key);
        await this.driver.resetToHistory(batch.history ?? null);
        if (!this.currentRead(epoch, gen)) return;
      }
      await this.driver.latest(batch);
      if (this.currentRead(epoch, gen)) {
        this.pendingHistory = null;
        const hadUnanchoredGapDuring = this.hasUnanchoredItemsAfter(batch.history ?? null, batch.toSeq ?? null);
        if (hadUnanchoredGapBefore || hadUnanchoredGapDuring) this.fillRequested = true;
        this.lastVerifiedHistory = Date.now();
        this.historyReady = Wire.has(data, 'has_more');
        if (!this.fillRunning) this.catchupPages = 0;
        this.markAuthoritativeAnchored();
        this.emit();
      }
    } catch (error) {
      if (this.currentRead(epoch, gen)) {
        const classified = classifyItemsError(error as Object);
        this._pageError = classified;
        if (!classified.retryable) {
          this.clearAutoRetryTimer();
          this._autoRetryPending = false;
        }
        this.emitLoadState();
        this.failure(error as Error);
        if (classified.retryable) {
          this.scheduleAutoRetry();
        }
        chatTrace.noteReadFailure(this.key, this._anchored ? 'reload' : 'items', error as Object,
          this.currentCovered(), this._autoRetryPending);
      } else {
        this.refreshAgain = this.active;
      }
    } finally {
      this.refreshing = false;
      // A push may overtake this latest page. Resume its fill only once anchored.
      if (this.currentRead(epoch, gen) && !this.fillRunning && this._anchored) {
        if (this.driver.behind || this.fillRequested || this.driver.hasItemsPastCovered()) {
          this.fillRequested = false;
          this.driver.continueFill().catch((error: Error) => { if (this.currentRead(epoch, gen)) this.failure(error); });
        }
      }
      if (this.refreshAgain && this.active) { this.refreshAgain = false; void this.latest(); }
      release();
    }
  }
  private hasUnanchoredItemsAfter(history: string | null, toSeq: number | null): boolean {
    if (!this.unanchoredReducer) return false;
    if (history && this.unanchoredReducer.history && this.unanchoredReducer.history !== history) return false;
    const baseline = toSeq ?? this.driver.covered;
    return this.unanchoredReducer.items.some((item: TranscriptItem) => item.seq > baseline);
  }
  private clearLiveToolsIfTurnEnded(items: readonly TranscriptItem[], backlog: boolean, previouslyCovered: number): void {
    if ((this.toolActivity.hasActivity() || this.paneThinking || this.paneCompacting) && !backlog &&
        items.some((item: TranscriptItem) => item.kind === 'turn_duration' && item.seq > previouslyCovered)) {
      const turns = transcriptExchanges(this.currentItems());
      const tail = turns[turns.length - 1];
      if (tail?.some((item: TranscriptItem) => item.kind === 'turn_duration' && item.seq > previouslyCovered)) {
        this.replaceLiveTools(new ToolActivityFrame(), false);
      }
    }
  }
  private noteBatchTrace(kind: string, before: BatchTraceSnapshot | undefined): void {
    if (!before || !chatTrace.isEnabled(this.key)) return;
    const afterCount = this.currentItems().length;
    if (this.traceResets !== before.resets || (before.count > 0 && afterCount === 0)) {
      chatTrace.noteStoreEmptied(this.key, kind, before.count, afterCount, before.resets,
        this.traceResets, this.currentHistory() !== before.history);
    }
  }
  receive(data: Record<string, Object>): void {
    if (!this.active || Wire.text(data, 'machine_id') !== this.row.machine || Wire.text(data, 'session_id') !== (this.row.session || this.row.id)) return;
    const msgType = Wire.text(data, 'type');
    if (msgType === 'error') {
      if (chatTrace.isEnabled(this.key)) chatTrace.noteHubErrorFrame(this.key, this.currentItems().length, this._anchored);
      return;
    }
    if (msgType === 'live_tools') {
      if (!Array.isArray(data['tools'])) return;
      const frame = ToolActivityFrame.read(data);
      this.replaceLiveTools(frame, this.paneThinking && frame.hasActivity(), this.paneCompacting && frame.hasActivity());
      return;
    }
    if (msgType === 'live') {
      const pane = Wire.object(data, 'live');
      this.replaceLiveTools(this.toolActivity, pane['thinking'] === true, /^compact/i.test(Wire.text(pane, 'verb')));
      return;
    }
    if (msgType === 'delta') {
      if (typeof data['text'] === 'string') this.receivePreview(Wire.text(data, 'text'));
      return;
    }
    const batch = this.batch(data), previouslyCovered = this.currentCovered();
    if (batch.fallback === true) {
      const overlay = this.ensureUnanchoredOverlay();
      overlay.mergeUnanchored(batch.items, batch.hasMore ?? null);
      this._partial = true;
      this._pageError = this._pageError ?? FALLBACK_ITEMS_FAILURE;
      if (this.historyReaders > 0) this.pendingItems = true;
      else this.emit(false);
      this.emitLoadState();
      this.scheduleAutoRetry();
      return;
    }
    const isReplace = msgType === 'items_replace';
    const authoritativeReplay = isReplace || ((batch.backlog === true || batch.fromSeq === 0) && batch.moreAfter !== true);
    const followsInFlightReplay = !authoritativeReplay && !this._anchored &&
      this.pendingAuthoritativeHistory !== null &&
      batch.history === this.pendingAuthoritativeHistory;
    if (!this._anchored && !authoritativeReplay && !followsInFlightReplay) {
      // Unanchored incremental WS push (whether cold or over cached history): display items without
      // clearing pageError, without stopping auto-retry, without advancing covered/loadedOnce,
      // without triggering fetch_after gap fill, and without disk persistence.
      const overlay = this.ensureUnanchoredOverlay();
      overlay.mergeUnanchored(batch.items);
      if (this.historyReaders > 0) this.pendingItems = true;
      else this.emit(false);
      return;
    }
    const before: BatchTraceSnapshot | undefined = chatTrace.isEnabled(this.key)
      ? { count: this.currentItems().length, history: this.currentHistory(), resets: this.traceResets } : undefined;
    this.clearUnanchoredOverlay();
    const wasAnchored = this._anchored;
    const rewritten = this.observeHistory(batch.history);
    if (authoritativeReplay) {
      this.pendingAuthoritativeHistory = batch.history || this.effectiveHistory();
    }
    if (rewritten) this.historyReady = batch.fromSeq === 0 || (batch.backlog === true && batch.hasMore !== undefined);
    if (wasAnchored && rewritten && batch.fromSeq === 0 && batch.moreAfter === true) {
      this.rewritingAnchoredHistory = true;
    }
    this.observeTailBranches(data, isReplace);
    const epoch = this.historyEpoch;
    const gen = this.driver.generation;
    if (isReplace) {
      this.bufferedOlder = undefined; this.warmedBefore = -1;
      const done = this.driver.reloaded(batch.items, batch.history || null, batch.toSeq || null, batch.hasMore === true);
      if (this.driver.usesRustCore) {
        void this.enqueueRustReceive(async (): Promise<void> => {
          await done;
          if (!this.currentRead(epoch, gen)) return;
          this.pendingHistory = null;
          this.pendingAuthoritativeHistory = null;
          if (this.hasUnanchoredItemsAfter(batch.history || null, batch.toSeq ?? null)) {
            this.fillRequested = true;
          }
          this.markAuthoritativeAnchored();
          this.noteBatchTrace('replace', before);
          this.clearLiveToolsIfTurnEnded(batch.items, batch.backlog === true, previouslyCovered);
          this.emit(true);
          if (this.fillRequested && !this.fillRunning) {
            this.fillRequested = false;
            this.driver.continueFill().catch((error: Error) => { if (this.currentRead(epoch, gen)) this.failure(error); });
          }
        }).catch((error: Error) => { if (this.currentRead(epoch, gen)) this.failure(error); });
      } else {
        this.pendingHistory = null;
        this.pendingAuthoritativeHistory = null;
        this.markAuthoritativeAnchored();
        this.noteBatchTrace('replace', before);
        this.clearLiveToolsIfTurnEnded(batch.items, batch.backlog === true, previouslyCovered);
        this.emit(true);
      }
      return;
    }
    if (rewritten) {
      void this.driver.fillFailed();
      void this.driver.olderFailed();
    }
    const pushedDone = this.driver.pushed(batch);
    if (this.driver.usesRustCore) {
      void this.enqueueRustReceive(async (): Promise<void> => {
        await pushedDone;
        if (!this.currentRead(epoch, gen)) return;
        this.pendingHistory = null;
        if (this.driver.hasItemsPastCovered()) this.fillRequested = true;
        if (authoritativeReplay && !this.fillRunning && !this.driver.hasItemsPastCovered() && !this.rewritingAnchoredHistory) {
          this.pendingAuthoritativeHistory = null;
          this.markAuthoritativeAnchored();
        }
        this.noteBatchTrace('after', before);
        this.clearLiveToolsIfTurnEnded(batch.items, batch.backlog === true, previouslyCovered);
        if (this.historyReaders > 0 && !rewritten) this.pendingItems = true;
        else this.emit(rewritten);
      }).catch((error: Error) => { if (this.currentRead(epoch, gen)) this.failure(error); });
    } else {
      this.pendingHistory = null;
      if (this.driver.hasItemsPastCovered()) this.fillRequested = true;
      if (authoritativeReplay && !this.fillRunning && !this.driver.hasItemsPastCovered() && !this.rewritingAnchoredHistory) {
        this.pendingAuthoritativeHistory = null;
        this.markAuthoritativeAnchored();
      }
      this.noteBatchTrace('after', before);
      this.clearLiveToolsIfTurnEnded(batch.items, batch.backlog === true, previouslyCovered);
      if (this.historyReaders > 0 && !rewritten) this.pendingItems = true;
      else this.emit(rewritten);
    }
  }
  /** Recover a summary-only plan without unfolding work or moving the chat's history cursor. */
  async readPlanDetails(wanted: ConversationPlan, stillOpen: () => boolean): Promise<ConversationPlan | undefined> {
    const epoch = this.historyEpoch, gen = this.driver.generation, replay = new ConversationPlanReplay();
    const current = (): boolean => this.currentRead(epoch, gen) && stillOpen();
    let history = this.currentHistory(), cursor = 0;
    while (current()) {
      const data = await this.repository.call(this.path('after_seq=' + cursor + '&lazy_images=1'));
      if (!current()) return undefined;
      const batch = this.batch(data);
      if (history && batch.history && history !== batch.history) return undefined;
      if (batch.history) history = batch.history;
      if (typeof batch.fromSeq === 'number' && batch.fromSeq !== cursor) return undefined;
      replay.accept(batch.items.filter((item: TranscriptItem) => item.seq > cursor));
      if (!batch.moreAfter) {
        if (batch.hasMore) return undefined;
        const plan = replay.view();
        if (!plan?.complete) return undefined;
        // An aggregate can reach the phone before its final items. Never label a stale list as complete.
        if (!wanted.sourceId && !samePlanSummary(wanted.done, wanted.total, wanted.current, plan.steps)) return undefined;
        return plan;
      }
      const last = batch.items[batch.items.length - 1];
      const next = batch.toSeq ?? last?.seq;
      if (typeof next !== 'number' || next <= cursor) return undefined;
      cursor = next;
    }
    return undefined;
  }
  private olderPage(before: number): OlderPage {
    if (this.bufferedOlder?.ownerEpoch === this.historyEpoch &&
      this.bufferedOlder?.ownerGen === this.driver.generation &&
      this.bufferedOlder.before === before) return this.bufferedOlder;
    const page: OlderPage = { ownerEpoch: this.historyEpoch, ownerGen: this.driver.generation, before,
      request: this.repository.call(this.path('before_seq=' + before + '&turns=3&limit=160&fold_work=1&lazy_images=1' + this.backgroundFoldParam())) };
    this.bufferedOlder = page;
    page.request.catch(() => { if (this.bufferedOlder === page) this.bufferedOlder = undefined; });
    return page;
  }
  /** Read the opening from the same folded page the timeline prefetches, without inserting rows into the list. */
  turnStartedBefore(before: number): number {
    if (!this.active || !this.historyKey || before <= 0 || before !== this.currentFirstSeq() || this.currentHasMore() !== true) return 0;
    this.prefetchOlder(before);
    const page = this.bufferedOlder;
    if (!page || page.ownerEpoch !== this.historyEpoch || page.ownerGen !== this.driver.generation || page.before !== before) return 0;
    if (page.turnStartedAt === undefined) {
      page.turnStartedAt = 0;
      page.request.then((data: Record<string, Object>): void => {
        if (!this.currentRead(page.ownerEpoch, page.ownerGen) || this.bufferedOlder !== page || this.currentFirstSeq() !== before ||
          Wire.text(data, 'history') !== this.historyKey) return;
        const items = this.batch(data).items;
        if (!items.length || items[items.length - 1].seq >= before) return;
        page.turnStartedAt = currentTurnStartedAt(transcriptExchanges(items));
        if (page.turnStartedAt > 0) this.notifyToolDisplay();
      }).catch(() => {});
    }
    return page.turnStartedAt;
  }
  prefetchOlder(before: number): void {
    if (!this.active || before <= 0 || this.warmedBefore === before || this.currentHasMore() !== true) return;
    this.warmedBefore = before; this.olderPage(before);
  }
  async older(): Promise<void> {
    if (!this.active) return;
    const epoch = this.historyEpoch;
    if (this.mergingOlder && this.mergingEpoch === epoch) return this.mergingOlder;
    if (this.currentHasMore() !== true || this.currentFirstSeq() === null) return;
    const gen = this.driver.generation;
    const operation = (this._partial && !this._anchored && this.unanchoredReducer?.hasMore === true)
      ? this.runUnanchoredOlder(epoch, gen)
      : (async (): Promise<void> => {
          const waiter = this.createEffectWaiter(epoch, gen);
          this.pendingOlderWaiters.push(waiter);
          await this.driver.loadOlder();
          if (!this.driver.usesRustCore && !waiter.attached) {
            const idx = this.pendingOlderWaiters.indexOf(waiter);
            if (idx >= 0) this.pendingOlderWaiters.splice(idx, 1);
            waiter.resolve();
            return;
          }
          await waiter.promise;
        })();
    this.mergingOlder = operation; this.mergingEpoch = epoch;
    try { await operation; }
    finally { if (this.mergingOlder === operation) { this.mergingOlder = undefined; this.mergingEpoch = -1; } }
  }
  private async runUnanchoredOlder(epoch: number, gen: number): Promise<void> {
    const overlay = this.unanchoredReducer;
    const before = overlay?.firstSeq ?? null;
    if (!overlay || before === null || overlay.hasMore !== true) return;
    const page = this.olderPage(before);
    const data = await page.request;
    if (!this.currentRead(epoch, gen)) return;
    if (this.bufferedOlder !== page || this.currentFirstSeq() !== before) return;
    this.bufferedOlder = undefined;
    const batch = this.batch(data);
    overlay.older(batch.items, batch.hasMore === true);
    this.historyReady = Wire.has(data, 'has_more');
    this.emit(false);
  }
  async unfold(id: string): Promise<void> {
    if (!this.active) return;
    const key = id || '';
    const epoch = this.historyEpoch;
    const gen = this.driver.generation;
    const existing = this.activeFoldWaiters.get(key);
    if (existing && existing.epoch === epoch && existing.gen === gen) {
      return existing.promise;
    }
    const hasFold = this.foldItemsCache.has(this.currentItems(), id,
      (item: TranscriptItem): string => item.kind === 'fold' && item.fold !== undefined ? item.id : '');
    if (!hasFold) return;
    const waiter = this.createEffectWaiter(epoch, gen);
    this.activeFoldWaiters.set(key, waiter);
    await this.driver.openFold(id);
    if (!this.driver.usesRustCore && !waiter.attached) {
      if (this.activeFoldWaiters.get(key) === waiter) {
        this.activeFoldWaiters.delete(key);
      }
      waiter.resolve();
      return;
    }
    await waiter.promise;
  }
  /**
   * On-demand lazy expansion of a server `scope="background"` placeholder (#35466). Fetches the
   * next `from_seq..through_seq` page with `fold_work=1`, merges it into the session-memory cache
   * keyed by `fold.id`, and keeps those rows out of the persistent transcript history budget.
   * A `more === true` result carries `nextFrom`; call again to continue.
   */
  async expandBackgroundFold(foldId: string): Promise<ExpandedBackgroundFold | undefined> {
    if (!this.active) return undefined;
    const key = foldId || '';
    const completed = this.backgroundFoldCache.get(key);
    if (completed && !completed.more) return completed;
    const inFlight = this.backgroundFoldOps.get(key);
    if (inFlight) return inFlight;
    const fold = this.currentItems().find(
      (item: TranscriptItem): boolean => item.id === key && isServerBackgroundFold(item)
    );
    if (!fold) return completed;
    const epoch = this.historyEpoch;
    const gen = this.driver.generation;
    const continueFrom = completed?.more ? completed.nextFrom : undefined;
    const operation = (async (): Promise<ExpandedBackgroundFold> => {
      const data = await this.repository.call(this.path(backgroundFoldRangeQuery(fold, continueFrom)));
      if (!this.active || epoch !== this.historyEpoch || gen !== this.driver.generation) {
        return this.backgroundFoldCache.get(key) ?? { items: [], more: false };
      }
      const batch = this.batch(data);
      return this.backgroundFoldCache.mergePage(key, fold, batch.items, Wire.bool(data, 'more'));
    })();
    this.backgroundFoldOps.set(key, operation);
    try {
      return await operation;
    } finally {
      if (this.backgroundFoldOps.get(key) === operation) this.backgroundFoldOps.delete(key);
    }
  }
  /** Expand every page of a background fold up to a bounded page count (defensive against loops). */
  async expandAllBackgroundFold(foldId: string, maxPages: number = 20): Promise<ExpandedBackgroundFold | undefined> {
    let expansion = await this.expandBackgroundFold(foldId);
    let pages = 1;
    while (expansion?.more === true && pages < maxPages) {
      expansion = await this.expandBackgroundFold(foldId);
      pages++;
    }
    return expansion;
  }
  private handleDriverEffect(request: Request, foldId: string | null): void {
    if (!this.active) return;
    const epoch = this.historyEpoch;
    const gen = this.driver.generation;
    if (request.kind === 'subscribe') {
      if (!this.liveSubscription) return;
      const payload: Record<string, Object> = Wire.payload(['type', 'machine_id', 'session_id'], ['subscribe', this.row.machine, this.row.session || this.row.id]);
      if (this._anchored && request.since_seq !== null && request.since_seq !== undefined) {
        payload['since_seq'] = request.since_seq;
      }
      this.repository.transport.send(JSON.stringify(payload));
      return;
    }
    if (request.kind === 'fetch_latest') {
      void (async (): Promise<void> => {
        try {
          await this.pendingFetches;
          if (this.currentRead(epoch, gen)) await this.latest();
        } catch (error) {
          if (this.currentRead(epoch, gen)) this.failure(error instanceof Error ? error : new Error('failed'));
        }
      })();
      return;
    }
    if (request.kind === 'fetch_after') {
      if (this.fillRunning) return;
      this.fillRunning = true;
      const fillId = ++this.fillOpId;
      const runFill = this.runFetchAfterEffect(request.after_seq, epoch, gen, fillId);
      runFill.catch((error: Error) => {
        if (this.currentRead(epoch, gen)) this.failure(error);
      });
      return;
    }
    if (request.kind === 'fetch_older') {
      const waiterIdx = this.pendingOlderWaiters.findIndex(
        (w: EffectWaiter) => !w.attached && w.epoch === epoch && w.gen === gen
      );
      const waiter = waiterIdx >= 0 ? this.pendingOlderWaiters.splice(waiterIdx, 1)[0] : undefined;
      if (waiter) waiter.attached = true;
      const olderOp = this.runFetchOlderEffect(request.before_seq, epoch, gen);
      olderOp.then(
        () => { if (waiter) waiter.resolve(); },
        (error: Error) => {
          if (waiter) waiter.reject(error);
          else if (this.currentRead(epoch, gen)) this.failure(error);
        }
      );
      return;
    }
    if (request.kind === 'fetch_range') {
      const key = foldId || request.fold_id || '';
      const existingWaiter = this.activeFoldWaiters.get(key);
      const waiter = (existingWaiter && existingWaiter.epoch === epoch && existingWaiter.gen === gen)
        ? existingWaiter
        : undefined;
      if (waiter) waiter.attached = true;
      const rangeOp = this.runFetchRangeEffect(
        foldId ?? request.fold_id,
        request.from_seq,
        request.through_seq,
        epoch,
        gen,
        key,
        waiter
      );
      this.activeRangeOps.set(key, rangeOp);
      rangeOp.catch((error: Error) => {
        if (!waiter && this.currentRead(epoch, gen)) this.failure(error);
      });
    }
  }
  private async runFetchAfterEffect(afterSeq: number, epoch: number, gen: number, fillId: number): Promise<void> {
    const owner = this.sync;
    let effectiveAfter = afterSeq;
    try {
      if (this.refreshing) {
        await this.pendingFetches;
      }
      if (!this.currentRead(epoch, gen)) return;
      effectiveAfter = Math.max(afterSeq, this.driver.covered);
      const data = await this.repository.call(this.path('after_seq=' + effectiveAfter + '&lazy_images=1'));
      if (!this.currentRead(epoch, gen)) return;
      const batch = this.batch(data);
      const batchRec = batch as Object as Record<string, Object>;
      const validation = validateCachedDeltaBatch(effectiveAfter, this.effectiveHistory(), {
        history: batch.history ?? null,
        fromSeq: batch.fromSeq ?? null,
        toSeq: batch.toSeq ?? null,
        committedToSeq: typeof batchRec['committedToSeq'] === 'number' ? (batchRec['committedToSeq'] as number) : null,
        moreAfter: batch.moreAfter === true,
        fallback: batch.fallback === true,
        items: batch.items
      });
      const replaced = await this.cursorWasReplaced(batch);
      if (replaced || validation.action === 'reset_history') {
        if (!replaced) {
          this.memoryCache().delete(this.key);
          this.observeHistory(batch.history);
          this.clearUnanchoredOverlay();
          await this.driver.resetToHistory(batch.history ?? null);
          this.pendingHistory = null;
          this.emit(true, true);
        }
        this.catchupPages = 0;
        this.deferringCatchupPersist = false;
        await this.driver.fillFailed().catch(() => {});
        if (this.fillOpId === fillId) this.fillRunning = false;
        await this.latest();
        return;
      }
      if (validation.action === 'refetch_authoritative') {
        this.memoryCache().delete(this.key);
        this.catchupPages = 0;
        this.deferringCatchupPersist = false;
        this.rewritingAnchoredHistory = false;
        this.pendingAuthoritativeReplace = true;
        await this.driver.fillFailed().catch(() => {});
        if (this.fillOpId === fillId) this.fillRunning = false;
        await this.latest();
        return;
      }
      const continues = validation.continuesAfter;
      const lastItem = batch.items.length > 0 ? batch.items[batch.items.length - 1] : undefined;
      const nextCursor = typeof batch.toSeq === 'number' ? batch.toSeq : (lastItem ? lastItem.seq : effectiveAfter);
      if (continues && (nextCursor <= effectiveAfter || this.catchupPages + 1 >= MAX_CACHED_CATCHUP_PAGES)) {
        this.memoryCache().delete(this.key);
        this.catchupPages = 0;
        this.deferringCatchupPersist = false;
        this.rewritingAnchoredHistory = false;
        this.pendingAuthoritativeReplace = true;
        await this.driver.fillFailed().catch(() => {});
        if (this.fillOpId === fillId) this.fillRunning = false;
        await this.latest();
        return;
      }
      this.catchupPages++;
      this.deferringCatchupPersist = continues;
      if (this.fillOpId === fillId) this.fillRunning = false;
      await this.driver.after(batch);
      if (!this.currentRead(epoch, gen)) return;
      if (continues && !this.fillRunning) {
        this.fillRunning = true;
        const nextFillId = ++this.fillOpId;
        const nextAfter = Math.max(nextCursor, this.driver.covered);
        this.runFetchAfterEffect(nextAfter, epoch, gen, nextFillId).catch((error: Error) => {
          if (this.currentRead(epoch, gen)) this.failure(error);
        });
      }
      if (this.fillRunning) {
        this.deferringCatchupPersist = true;
        this.emit(false);
        return;
      }
      this.deferringCatchupPersist = false;
      this.catchupPages = 0;
      if (this.rewritingAnchoredHistory && !this.driver.hasItemsPastCovered() && batch.fallback !== true) {
        this.markAuthoritativeAnchored();
      }
      this.emit(false);
      this.flush().catch((error: Error) => { if (this.active) this.failure(error); });
    } catch (error) {
      if (!this.currentRead(epoch, gen)) return;
      if (this.fillOpId === fillId) {
        this.catchupPages = 0;
        this.deferringCatchupPersist = false;
      }
      chatTrace.noteReadFailure(this.key, 'fill', error as Object, effectiveAfter);
      this.rewritingAnchoredHistory = false; owner.finishFill();
      await this.driver.fillFailed().catch(() => {});
      throw error instanceof Error ? error : new Error('failed');
    } finally {
      if (this.fillOpId === fillId) {
        this.deferringCatchupPersist = false;
        this.fillRunning = false;
      }
    }
  }
  private async runFetchOlderEffect(beforeSeq: number, epoch: number, gen: number): Promise<void> {
    try {
      const page = this.olderPage(beforeSeq);
      const data = await page.request;
      if (!this.currentRead(epoch, gen)) return;
      if (this.bufferedOlder !== page || this.currentFirstSeq() !== beforeSeq) {
        await this.driver.olderFailed();
        return;
      }
      this.bufferedOlder = undefined;
      const batch = this.batch(data);
      if (await this.cursorWasReplaced(batch)) {
        await this.driver.olderFailed();
        await this.latest();
        return;
      }
      await this.driver.older(batch.items, batch.hasMore === true);
      if (this.currentRead(epoch, gen)) {
        this.historyReady = Wire.has(data, 'has_more');
        this.emit();
      }
    } catch (error) {
      if (!this.currentRead(epoch, gen)) return;
      chatTrace.noteReadFailure(this.key, 'reload', error as Object, beforeSeq);
      await this.driver.olderFailed().catch(() => {});
      throw error instanceof Error ? error : new Error('failed');
    }
  }
  private runFetchRangeEffect(
    foldId: string | null,
    fromSeq: number,
    throughSeq: number,
    epoch: number,
    gen: number,
    key: string,
    waiter?: EffectWaiter
  ): Promise<void> {
    let selfPromise: Promise<void> | undefined = undefined;
    selfPromise = (async (): Promise<void> => {
      let failedError: Error | undefined = undefined;
      let expectsMorePages = false;
      try {
        // A server scope="background" placeholder needs fold_work=1 so its nested work folds
        // come expanded; ordinary work folds keep the legacy range query unchanged (#35466).
        const backgroundRange = foldId !== null &&
          this.currentItems().some((item: TranscriptItem): boolean => item.id === foldId && isServerBackgroundFold(item));
        const rangeQuery = 'from_seq=' + fromSeq + '&through_seq=' + throughSeq + '&lazy_images=1' +
          (backgroundRange ? '&fold_work=1' : '');
        const data = await this.repository.call(this.path(rangeQuery));
        if (!this.currentRead(epoch, gen)) return;
        const batch = this.batch(data);
        const more = Wire.bool(data, 'more');
        expectsMorePages = more && batch.items.length > 0;
        await this.driver.range(foldId, batch.items, more);
        if (this.currentRead(epoch, gen)) this.emit();
      } catch (error) {
        if (this.currentRead(epoch, gen)) {
          await this.driver.rangeFailed(foldId).catch(() => {});
          failedError = error instanceof Error ? error : new Error('failed');
          throw failedError;
        }
      } finally {
        const isCurrentOp = this.activeRangeOps.get(key) === selfPromise;
        if (isCurrentOp) {
          this.activeRangeOps.delete(key);
        }
        const awaitingAnotherPage = expectsMorePages && this.driver.usesRustCore && this.currentRead(epoch, gen);
        if (failedError !== undefined) {
          if (waiter && this.activeFoldWaiters.get(key) === waiter) {
            this.activeFoldWaiters.delete(key);
            waiter.reject(failedError);
          }
        } else if (isCurrentOp && !awaitingAnotherPage) {
          if (waiter && this.activeFoldWaiters.get(key) === waiter) {
            this.activeFoldWaiters.delete(key);
            waiter.resolve();
          }
        }
      }
    })();
    return selfPromise;
  }
  private clearPersistTimer(): void {
    if (this.persistTimer !== -1) {
      clearTimeout(this.persistTimer);
      this.persistTimer = -1;
    }
  }
  private writeSnapshotPayload(payload: string, sequence: number): Promise<void> {
    if (sequence !== this.persistSequence) return Promise.resolve();
    if (payload === this.lastPersistedPayload) return Promise.resolve();
    this.lastPersistedPayload = '';
    this.lastPersistAt = Date.now();
    const fullKey = 'transcript:' + this.key;
    const localRec = this.local as Object as Record<string, Object>;
    const hasEpoch = typeof localRec['revision'] === 'function' && typeof localRec['accepts'] === 'function';
    const epoch = hasEpoch ? this.local.revision(fullKey) : 0;
    const cacheable = this._anchored && !this._partial;
    if (!cacheable) {
      this.memoryCache().delete(this.key);
    }
    const writePromise = hasEpoch
      ? this.local.put(fullKey, payload, epoch)
      : this.local.put(fullKey, payload);
    return writePromise.then(() => {
      if (sequence === this.persistSequence) {
        this.lastPersistedPayload = payload;
        if (cacheable && (!hasEpoch || this.local.accepts(fullKey, epoch))) {
          this.memoryCache().set(this.key, payload);
        }
      }
    }, (error: Error) => {
      if (sequence === this.persistSequence) {
        this.persistDirty = true;
        this.cachedStamp = '';
        if (this.active) this.failure(error);
      }
    });
  }
  private persistSnapshot(): Promise<void> {
    this.clearPersistTimer();
    this.persistDirty = false;
    if (!this.liveSubscription) return Promise.resolve();
    const sequence = ++this.persistSequence;
    const snapshot = this.currentSnapshot();
    const packer = TranscriptModel.snapshotPacker;
    let operation: Promise<void>;
    if (packer) {
      operation = packer(snapshot).then(
        (payload: string): Promise<void> => this.writeSnapshotPayload(payload, sequence),
        (): Promise<void> => this.writeSnapshotPayload(boundedTranscriptCache(snapshot), sequence)
      );
    } else {
      const payload = boundedTranscriptCache(snapshot);
      operation = this.writeSnapshotPayload(payload, sequence);
    }
    this.pendingPersist = operation;
    return operation;
  }
  private emit(immediate: boolean = true, allowUnanchoredPersist: boolean = false): void {
    if (!this.active) return;
    this.pendingItems = false;
    const ver = this.currentContentVersion();
    if (this.publishedVersion !== ver) {
      this.publishedItems = this.currentItems();
      this.publishedVersion = ver;
    }
    if ((this.liveText || this.pacer.pendingText(this.deltaPacerKey()) !== undefined) && this.previewLanded()) this.clearPreview();
    this.publish(this.publishedItems, this.currentHasMore() === true, this.historyReady);
    if (!this.liveSubscription) return; // The visible chat owns its cache and WebSocket subscription.
    if (this.deferringCatchupPersist || ((!this._anchored || this._partial) && !allowUnanchoredPersist)) return; // Never persist unanchored, fallback, or mid-catch-up views.
    // Serialize the snapshot only when what it would hold changed, and write it at most every throttle period.
    const stamp = JSON.stringify([this.publishedVersion, this.currentHistory(), this.currentCovered(), this.currentHasMore(), this.currentLoadedOnce()]);
    if (stamp === this.cachedStamp && !this.persistDirty) return;
    this.cachedStamp = stamp;
    this.persistDirty = true;
    const now = Date.now();
    const elapsed = this.lastPersistAt > 0 ? now - this.lastPersistAt : TranscriptModel.PERSIST_THROTTLE_MS;
    if (immediate || elapsed >= TranscriptModel.PERSIST_THROTTLE_MS) {
      this.persistSnapshot().catch(() => {});
      return;
    }
    if (this.persistTimer === -1) {
      const delay = Math.max(100, TranscriptModel.PERSIST_THROTTLE_MS - elapsed);
      this.persistTimer = setTimeout(() => {
        this.persistTimer = -1;
        if (this.active && this.persistDirty && this._anchored && !this._partial) this.persistSnapshot().catch(() => {});
      }, delay);
    }
  }
  flush(): Promise<void> {
    this.clearPersistTimer();
    if (!this.liveSubscription) return Promise.resolve();
    if (!this._anchored || this._partial) return this.pendingPersist;
    if (!this.persistDirty) return this.pendingPersist;
    return this.persistSnapshot();
  }
  close(): Promise<void> {
    if (!this.active) return this.pendingPersist;
    this.clearAutoRetryTimer();
    this._autoRetryPending = false;
    this._retrying = false;
    if (this.liveSubscription && this.pendingItems && this._anchored && !this._partial) this.persistDirty = true;
    const flushed = this.flush().catch(() => {});
    this.active = false;
    this.driver.close();
    this.settlePendingEffectWaiters();
    this.pendingHistory = null;
    this.pendingAuthoritativeHistory = null;
    this.unanchoredReducer = null;
    this.clearLive(); this.publishedItems = []; this.bufferedOlder = undefined;
    this.backgroundFoldCache.clear(); this.backgroundFoldOps.clear();
    if (!this.liveSubscription) return flushed;
    try { this.repository.transport.send(JSON.stringify(Wire.payload(['type', 'machine_id', 'session_id'], ['unsubscribe', this.row.machine, this.row.session || this.row.id]))); } catch (_) {}
    return flushed;
  }
}
