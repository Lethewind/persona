import { isPermanentDecisionEvidenceStatus } from '../core/DecisionEvidenceState';
import type { BriefAction, BriefRoute } from './BriefRowActions';
import { BriefRowLedger, briefLedgerFor, briefRowPath, briefTake, briefWritable } from './BriefRowActions';
import { receiptWireState } from './AssistantReceipt';
import { Wire, ResourceRow } from './Wire';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { ConversationTray } from './ConversationTrayWire';
import type { TraySyncDecision, TraySyncSnapshot } from './AssistantTrays';
import { acceptConversationTrayRecord, parseConversationTrayRecord } from './SessionArchive';
import {
  SURFACE_STREAM_EVENT_TYPE,
  SurfaceStreamReducer,
  SurfaceStreamStore
} from '../core/SurfaceStream';
import type { SurfaceStreamEnvelopeResult } from '../core/SurfaceStream';
import { SnapshotIndexCache, SnapshotStringSetCache } from '../core/ChatDiagnostics';
import type {
  OutboundMention,
  OutboundSendersSnapshot,
  OutboundSenderState,
  RawMentionInput
} from '../core/OutboundSenders';
import {
  buildInboxSendersPath,
  EMPTY_SENDERS_SNAPSHOT,
  extractDeliveredState,
  isDeliveredUnknown,
  isEligibleSenderSource,
  outboundSenderErrorKey,
  OutboundSendersCache,
  parseOutboundMentions,
  pickAvailableSenderKey,
  resolveOutboundSenderState,
  sanitizeOutboundMentions,
  shouldInvalidateInboxSenders
} from '../core/OutboundSenders';
import type { FeedPathOptions, PagedFeedSnapshot, TailPageLane, TailReadState } from '../core/FeedTailProtocol';
import {
  advanceTailReadState,
  buildConversationFeedPath,
  buildNextFeedSyncPath,
  createInitialTailReadState,
  DEFAULT_FEED_TAIL_LIMIT,
  hydrateFeedItemsWithPlans,
  MAIN_FEED_TAIL_LIMIT,
  parsePagedFeedSnapshot,
  resolveFeedItemPlan,
  shouldPrunePendingPlans,
  supportsFeedTail
} from '../core/FeedTailProtocol';

export type { FeedPathOptions, PagedFeedSnapshot, TailPageLane, TailReadState };
export {
  advanceTailReadState,
  buildNextFeedSyncPath,
  createInitialTailReadState,
  DEFAULT_FEED_TAIL_LIMIT,
  hydrateFeedItemsWithPlans,
  MAIN_FEED_TAIL_LIMIT,
  shouldPrunePendingPlans
};

interface ConfirmUnverifiedValidation {
  readonly valid: boolean;
  readonly indices: number[];
}

function validateConfirmUnverifiedForStart(
  permissions: Record<string, Object>[],
  confirmUnverified: number[] | null | undefined,
  storedConfirmed: Record<string, string>
): ConfirmUnverifiedValidation {
  if (confirmUnverified === undefined || confirmUnverified === null) {
    return { valid: true, indices: [] };
  }
  if (!Array.isArray(confirmUnverified)) {
    return { valid: false, indices: [] };
  }
  if (confirmUnverified.length === 0) {
    return { valid: true, indices: [] };
  }
  const seen = new Set<number>();
  const out: number[] = [];
  for (const raw of confirmUnverified) {
    if (typeof raw !== 'number' || !Number.isFinite(raw) || !Number.isSafeInteger(raw) || raw < 0 || raw >= permissions.length) {
      return { valid: false, indices: [] };
    }
    const row = permissions[raw];
    if (!row || typeof row !== 'object') {
      return { valid: false, indices: [] };
    }
    const reason = typeof row['reason'] === 'string' ? (row['reason'] as string).trim() : '';
    const revision = typeof row['revision'] === 'string' ? (row['revision'] as string).trim() : '';
    const requested = typeof row['requested'] === 'string' ? (row['requested'] as string).trim() : '';
    if (reason !== 'unverified' || row['owner_confirmable'] !== true || !revision || !requested || requested === 'plan') {
      return { valid: false, indices: [] };
    }
    if (!storedConfirmed || storedConfirmed[String(raw)] !== revision) {
      return { valid: false, indices: [] };
    }
    if (!seen.has(raw)) {
      seen.add(raw);
      out.push(raw);
    }
  }
  out.sort((a: number, b: number) => a - b);
  return { valid: true, indices: out };
}

const ASSISTANT_FEED_FULL_FEATURE: string = 'feed_full';

export interface DecisionBlockerState {
  readonly dialog: string;
  readonly mid: string;
  readonly sid: string;
  readonly recorded: boolean;
  readonly choice?: string;
  readonly round?: string;
  readonly fixedResponse?: string;
  readonly customReply?: boolean;
  readonly askId?: string;
  readonly origin?: string;
}

function makeMessageClientId(counter: number): string {
  return 'msg-' + Date.now().toString(36) + '-' + String(counter) + '-' + Math.random().toString(36).slice(2, 10);
}

function parseSummaryEntryCount(raw: Object | undefined | null): number {
  if (typeof raw !== 'number' || !Number.isFinite(raw)) return 0;
  const n = Math.floor(raw);
  return n > 0 ? n : 0;
}

function parseCreatedAtStamp(raw: Object | undefined | null): number {
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    return raw > 0 && raw < 1e12 ? raw * 1000 : raw;
  }
  if (typeof raw === 'string') {
    const s = raw.trim();
    if (!s) return 0;
    if (/^\d+(?:\.\d+)?$/.test(s)) {
      const n = Number(s);
      if (Number.isFinite(n)) return n > 0 && n < 1e12 ? n * 1000 : n;
    }
    const parsed = Date.parse(s);
    return Number.isFinite(parsed) ? parsed : 0;
  }
  return 0;
}

function generateClientUuidV4(): string {
  const hex = '0123456789abcdef';
  let out = '';
  for (let i = 0; i < 36; i++) {
    if (i === 8 || i === 13 || i === 18 || i === 23) {
      out += '-';
    } else if (i === 14) {
      out += '4';
    } else if (i === 19) {
      out += hex.charAt((Math.floor(Math.random() * 16) & 0x3) | 0x8);
    } else {
      out += hex.charAt(Math.floor(Math.random() * 16));
    }
  }
  return out;
}

export interface FeedAcceptVerificationItem {
  readonly todo_id: string;
  readonly asked_at?: string;
}

export interface FeedAcceptVerificationResult {
  readonly todo_id: string;
  readonly result: string;
  readonly code?: string;
  readonly error?: string;
}

export interface FeedAcceptVerificationsReply {
  readonly results: FeedAcceptVerificationResult[];
  readonly accepted: number;
  readonly handled: number;
  readonly skipped: number;
  readonly failed: number;
  readonly detailCode?: string;
}

function segment(value: string): string { return encodeURIComponent(value); }

export function conversationFeedPath(
  conversation: string,
  manager: string,
  cursor: string = '',
  since: string = '',
  options?: FeedPathOptions
): string {
  return buildConversationFeedPath(conversation, manager, cursor, since, options);
}

export function supportsFeedTailForManager(managerInfo: Record<string, Object> | undefined): boolean {
  return supportsFeedTail(managerInfo);
}

export function parsePagedFeedResponse(
  response: Record<string, Object> | undefined,
  conversation: string = ''
): PagedFeedSnapshot {
  return parsePagedFeedSnapshot(response, conversation);
}

export function resolveFeedPlan(
  item: Record<string, Object>,
  planIndex: Record<string, Record<string, Object>>,
  conversation: string = ''
): Record<string, Object> | undefined {
  return resolveFeedItemPlan(item, planIndex, conversation);
}

function textField(value: Object | undefined, key: string, fallback: string = ''): string {
  return Wire.text(Wire.record(value), key, fallback);
}

function hasId(values: string[], id: string): boolean { return values.includes(id); }

function updated(values: string[], id: string, add: boolean): string[] {
  const next = values.filter((value: string) => value !== id);
  if (add && id) next.push(id);
  return next;
}

function timestamp(value: string): number {
  const parsed = Date.parse(value);
  return Number.isFinite(parsed) ? parsed : 0;
}

function draftPlaceholder(value: string): string {
  const match = /【[^】\n]*】|\{\{[^}\n]*\}\}/.exec(value);
  return match ? match[0] : '';
}

interface TodoReceipts {
  byId: Map<string, Record<string, Object>>;
  latestId: string;
  latestAt: number;
  otherAt: number;
}

interface BriefRowOwner {
  manager: string;
  target?: ResourceRow;
}

// Rows from a scoped read can omit ownership, but an explicit mismatch is never evidence for this owner.
function briefOwned(row: Record<string,Object>, group: string, manager: string): boolean {
  return (!Wire.has(row,'group') || row['group']===group) && (!Wire.has(row,'manager') || row['manager']===manager);
}

interface AssistantRouteSnapshot {
  revision: number;
  admit: (() => boolean) | undefined;
}

/** Editable values kept separately from the server's immutable plan until the owner presses Start. */
@ObservedV2
export class PlanEditTask {
  @Trace title: string = '';
  @Trace prompt: string = '';
  @Trace machine: string = '';
  @Trace cwd: string = '';
  @Trace launcher: string = '';
  @Trace model: string = '';
  @Trace effort: string = '';
  @Trace permission: string = '';
  @Trace readonly: boolean = false;

  constructor(source: Record<string, Object> = {}) {
    this.title = Wire.text(source, 'title');
    this.prompt = Wire.text(source, 'prompt');
    this.machine = Wire.text(source, 'machine');
    this.cwd = Wire.text(source, 'cwd');
    this.launcher = Wire.text(source, 'launcher');
    this.model = Wire.text(source, 'model');
    this.effort = Wire.text(source, 'effort');
    this.permission = Wire.text(source, 'permission', 'default');
    this.readonly = Wire.bool(source, 'readonly');
    if (this.readonly) this.permission = 'plan';
  }

  value(key: string): string {
    if (key === 'title') return this.title;
    if (key === 'prompt') return this.prompt;
    if (key === 'machine') return this.machine;
    if (key === 'cwd') return this.cwd;
    if (key === 'launcher') return this.launcher;
    if (key === 'model') return this.model;
    if (key === 'effort') return this.effort;
    if (key === 'permission') return this.permission;
    return '';
  }
}

export interface DecisionImageFetchResult {
  readonly bytes?: ArrayBuffer;
  readonly status: number;
  readonly permanent: boolean;
}

/** Scoped, in-memory projection of one assistant conversation's real Hub feed. */
@ObservedV2
export class AssistantFeedModel {
  @Trace briefRows: BriefRowLedger = new BriefRowLedger();
  @Trace loading: boolean = false;
  @Trace loadingMore: boolean = false;
  @Trace error: string = '';
  @Trace todoError: string = '';
  @Trace todosReady: boolean = false;
  @Trace itemLookupStatus: string = '';
  @Trace conversationId: string = '';
  @Trace owner: string = '';
  @Trace items: Record<string, Object>[] = [];
  @Trace plans: Record<string, Object> = {};
  @Trace freshPlanIds: string[] = [];
  @Trace loadingPlanIds: string[] = [];
  @Trace planActionErrors: Record<string, Object> = {};
  @Trace planActionMessages: Record<string, Object> = {};
  @Trace planActionTodoIds: Record<string, Object> = {};
  @Trace planPermissionPreviews: Record<string, Record<string, Object>> = {};
  @Trace planPermissionLoading: Record<string, boolean> = {};
  @Trace planPermissionErrors: Record<string, string> = {};
  @Trace planPermissionChanged: Record<string, boolean> = {};
  @Trace planPermissionOverrides: Record<string, Record<string, string>> = {};
  @Trace planOwnerConfirmed: Record<string, Record<string, string>> = {};
  private planPermissionSeq: Record<string, number> = {};
  @Trace taskCards: Record<string, Object>[] = [];
  @Trace todos: Record<string, Object>[] = [];
  @Trace directoryTodos: Record<string,Object>[] = [];
  @Trace views: Record<string, Object> = {};
  @Trace viewActions: Record<string, Object> = {};
  @Trace viewBlocks: string[] = [];
  @Trace surfaceRevision: number = 0;
  private surfaceStore: SurfaceStreamStore = new SurfaceStreamStore();
  @Trace nextCursor: string = '';
  @Trace hasLoaded: boolean = false;
  @Trace feedUnavailable: boolean = false;
  @Trace editing: boolean = false;
  @Trace editingPlanId: string = '';
  @Trace editingPlanVersion: string = '';
  @Trace editTasks: PlanEditTask[] = [];
  @Trace rememberPlans: string[] = [];
  @Trace busyKeys: string[] = [];
  @Trace uncertainKeys: string[] = [];
  @Trace acceptingVerifications: boolean = false;
  @Trace acceptAllError: string = '';
  @Trace pendingMessageIds: string[] = [];
  @Trace messageDrafts: Record<string, Object> = {};
  @Trace messageSenders: Record<string, Object> = {};
  @Trace messageSendersLoading: string[] = [];
  @Trace messageSendersFailed: string[] = [];
  @Trace messageSendersRevision: number = 0;
  @Trace messageSenderChoices: Record<string, Object> = {};
  @Trace messageMentionsMap: Record<string, Object> = {};
  @Trace laterPutAsideKeys: string[] = [];
  @Trace writeBackLaterIds: string[] = [];
  @Trace decisionOutcomes: Record<string, string> = {};
  @Trace decisionErrors: Record<string, string> = {};
  @Trace decisionBlockers: Record<string, DecisionBlockerState> = {};
  @Trace decisionArmedKey: string = '';
  @Trace replyOpenKeys: string[] = [];
  @Trace replyDrafts: Record<string, string> = {};
  @Trace replyStates: Record<string, string> = {};
  @Trace replyErrors: Record<string, string> = {};
  @Trace verifyReturnOpenKeys: string[] = [];
  @Trace verifyReturnDrafts: Record<string, string> = {};
  @Trace verifyReturnCriterion: Record<string, string> = {};
  @Trace verifyReturnStates: Record<string, string> = {};
  @Trace verifyReturnErrors: Record<string, string> = {};
  @Trace summaryTrayRequestSeq: number = 0;
  @Trace summaryTrayRequestConversation: string = '';
  private generation: number = 0;
  private sendersCache: OutboundSendersCache;
  private uncertainMessageClientIds: Map<string, string> = new Map();
  private messageClientIdSeq: number = 0;
  private readonly itemsByIdCache: SnapshotIndexCache<Record<string, Object>> = new SnapshotIndexCache<Record<string, Object>>();
  private readonly todosByIdCache: SnapshotIndexCache<Record<string, Object>> = new SnapshotIndexCache<Record<string, Object>>();
  private readonly dirTodosByIdCache: SnapshotIndexCache<Record<string, Object>> = new SnapshotIndexCache<Record<string, Object>>();
  private readonly viewBlocksSetCache: SnapshotStringSetCache = new SnapshotStringSetCache();
  private readonly receiptsByTodoCache: WeakMap<readonly Record<string, Object>[], Map<string, TodoReceipts>> =
    new WeakMap<readonly Record<string, Object>[], Map<string, TodoReceipts>>();

  constructor(now: () => number = (): number => Date.now()) {
    this.sendersCache = new OutboundSendersCache(now);
  }
  private machineId: string = '';
  private mainPendingIds: string[] | undefined;
  private pageRead: number = 0;
  private todoRead: number = 0;
  private lastPlanPage: number = 0;
  private tailState: TailReadState = createInitialTailReadState(false);
  private tailPendingPlanIds: string[] = [];
  private tailHasPendingPlanIds: boolean = false;
  private clientGeneration: number = -1;
  private scopeKey: string = '';
  private targetKey: string = '';
  private client: ClientModel | undefined;
  private repository: HubRepository | undefined;
  private routeAdmission: (() => boolean) | undefined;
  private routeAdmissionRevision: number = 0;
  @Trace serverTraySnapshot: TraySyncSnapshot | undefined = undefined;
  @Trace serverTrayRevision: number = 0;
  private refreshPromise: Promise<void> | undefined;
  private refreshRun: number = -1;
  private offEvents: (() => void) | undefined;

  private current(run: number): boolean {
    const client = this.client;
    return !!client && run === this.generation && client.owns(this.clientGeneration, this.scopeKey) &&
      client.scope() === this.scopeKey && client.target() === this.targetKey;
  }

  /** The host supplies route visibility. Existing non-routed callers remain admitted by default. */
  setRouteAdmission(admit?: () => boolean): void {
    this.routeAdmission = admit;
    this.routeAdmissionRevision++;
  }

  private routeSnapshot(): AssistantRouteSnapshot {
    return { revision: this.routeAdmissionRevision, admit: this.routeAdmission };
  }

  private routeIsCurrent(snapshot: AssistantRouteSnapshot): boolean {
    try { return this.routeAdmissionRevision === snapshot.revision && (!snapshot.admit || snapshot.admit()); }
    catch (_) { return false; }
  }

  private routeAdmitted(): boolean {
    const snapshot: AssistantRouteSnapshot = this.routeSnapshot();
    return this.routeIsCurrent(snapshot);
  }

  private clearState(): void {
    this.loading = false; this.loadingMore = false; this.error = ''; this.todoError = ''; this.todosReady = false; this.itemLookupStatus = '';
    this.machineId = ''; this.mainPendingIds = undefined; this.pageRead = 0; this.lastPlanPage = 0;
    this.tailState = createInitialTailReadState(false); this.tailPendingPlanIds = []; this.tailHasPendingPlanIds = false;
    this.conversationId = ''; this.owner = ''; this.items = []; this.plans = {}; this.freshPlanIds = []; this.loadingPlanIds = []; this.planActionErrors = {}; this.planActionMessages = {}; this.planActionTodoIds = {}; this.taskCards = []; this.todos = []; this.directoryTodos = [];
    this.planPermissionPreviews = {}; this.planPermissionLoading = {}; this.planPermissionErrors = {}; this.planPermissionChanged = {}; this.planPermissionOverrides = {}; this.planOwnerConfirmed = {}; this.planPermissionSeq = {};
    this.views = {}; this.viewActions = {}; this.viewBlocks = []; this.surfaceStore.clear(); this.surfaceRevision++; this.nextCursor = ''; this.hasLoaded = false; this.feedUnavailable = false;
    this.serverTraySnapshot = undefined; this.serverTrayRevision++;
    this.summaryTrayRequestConversation = '';
    this.editing = false; this.editingPlanId = ''; this.editingPlanVersion = ''; this.editTasks = []; this.rememberPlans = [];
    this.busyKeys = []; this.uncertainKeys = []; this.pendingMessageIds = []; this.messageDrafts = {};
    this.messageSenders = {}; this.messageSendersLoading = []; this.messageSendersFailed = []; this.messageSendersRevision = 0;
    this.messageSenderChoices = {}; this.messageMentionsMap = {};
    this.sendersCache.clear(); this.uncertainMessageClientIds.clear();
    this.acceptingVerifications = false; this.acceptAllError = '';
    this.laterPutAsideKeys = []; this.writeBackLaterIds = [];
    this.decisionOutcomes = {}; this.decisionErrors = {}; this.decisionBlockers = {}; this.decisionArmedKey = '';
    this.replyOpenKeys = []; this.replyDrafts = {}; this.replyStates = {}; this.replyErrors = {};
    this.verifyReturnOpenKeys = []; this.verifyReturnDrafts = {}; this.verifyReturnCriterion = {};
    this.verifyReturnStates = {}; this.verifyReturnErrors = {};
  }

  /** Captures one conversation's generation, scope, selected identity and repository before starting any reads. */
  async open(model: ClientModel, row: ResourceRow, load: boolean = true, routeAdmission?: () => boolean): Promise<void> {
    this.close();
    if (routeAdmission) this.setRouteAdmission(routeAdmission);
    const run = this.generation;
    if (row.kind !== 'conversation' || !row.id || model.target() !== model.target(row)) {
      this.error = 'request_updated';
      return;
    }
    const owner = row.manager || model.profile.manager;
    if (owner !== model.profile.manager) {
      this.error = 'request_updated';
      return;
    }
    let repository: HubRepository;
    try { repository = model.repo(); } catch (_) { this.error = 'offline'; return; }
    this.client = model;
    this.briefRows = briefLedgerFor(model);
    this.repository = repository;
    this.clientGeneration = model.connectionGeneration();
    this.scopeKey = model.scope();
    this.targetKey = model.target(row);
    this.machineId = row.machine;
    this.conversationId = row.id;
    this.owner = owner;
    const cachedTray = model.conversationTraySnapshot?.(row.id);
    if (cachedTray) {
      this.serverTraySnapshot = cachedTray;
      this.serverTrayRevision++;
    }
    if (!this.current(run)) { this.error = 'request_updated'; return; }
    this.offEvents = model.observeEvents((raw: string): void => this.receiveEvent(raw, run));
    if (load) await this.refresh();
  }

  /** Accepts a parsed server `tray` payload monotonically (`epoch`/`rev`, `#26059`). */
  acceptServerTray(rawTray: Object | undefined | null): boolean {
    const viaClient: TraySyncSnapshot | undefined = this.client?.acceptConversationTrayPayload?.(this.conversationId, rawTray);
    const parsed: ConversationTray | undefined = viaClient ? viaClient.tray : parseConversationTrayRecord(rawTray);
    const decision: TraySyncDecision = acceptConversationTrayRecord(this.serverTraySnapshot, parsed);
    if (!decision.accepted || !decision.snapshot) return false;
    this.serverTraySnapshot = decision.snapshot;
    this.serverTrayRevision++;
    return true;
  }

  close(): void {
    this.offEvents?.(); this.offEvents = undefined;
    this.setRouteAdmission(undefined);
    this.generation++;
    this.client = undefined; this.repository = undefined; this.refreshPromise = undefined; this.refreshRun = -1;
    this.clientGeneration = -1; this.scopeKey = ''; this.targetKey = '';
    this.clearState();
  }

  private mergeViews(views: Record<string, Object>): void {
    const sectionOrder = (section: Record<string, Object>, index: number): number => {
      const explicitKey = Wire.text(section, 'key').toLowerCase();
      if (index === 0 && explicitKey === 'status') return -1;
      const candidates = [
        Wire.text(section, 'id').toLowerCase(),
        explicitKey,
        Wire.text(section, 'state').toLowerCase(),
        Wire.text(section, 'status').toLowerCase(),
        Wire.text(section, 'kind').toLowerCase()
      ];
      for (const k of candidates) {
        if (k === 'needs_you' || k === 'your_call' || k === 'decisions') return 0;
        if (k === 'no_reply' || k === 'waiting' || k === 'unsure') return 1;
        if (k === 'in_progress' || k === 'working' || k === 'running') return 2;
        if (k === 'to_sort' || k === 'confirm') return 3;
        if (k === 'done' || k === 'completed') return 5;
      }
      const color = Wire.text(section, 'color').toLowerCase();
      const icon = Wire.text(section, 'icon').toLowerCase();
      if (color === 'accent' || icon === 'bell' || icon === 'questionmark') return 0;
      if (color === 'caution') return 1;
      if (color === 'progress' || icon === 'bolt' || icon === 'play') return 2;
      if (color === 'positive' || icon === 'check' || icon === 'checkmark') return 5;
      return 4;
    };
    const normalizedRecord = (incoming: Record<string, Object>): Record<string, Object> => {
      const rawSections = incoming['sections'];
      if (!Array.isArray(rawSections) || rawSections.length <= 1) return incoming;
      const items = rawSections as Object[];
      const orderedIndexes: number[] = items.map((_raw: Object, idx: number) => idx);
      orderedIndexes.sort((ia: number, ib: number): number => {
        const ra = sectionOrder(Wire.record(items[ia]), ia);
        const rb = sectionOrder(Wire.record(items[ib]), ib);
        return ra !== rb ? ra - rb : ia - ib;
      });
      const ordered: Record<string, Object>[] = orderedIndexes.map((idx: number) => Wire.record(items[idx]));
      const copy: Record<string, Object> = {};
      for (const f of Object.keys(incoming)) copy[f] = incoming[f];
      copy['sections'] = ordered as Object;
      return copy;
    };
    const next: Record<string, Object> = {};
    for (const key of Object.keys(this.views)) next[key] = this.views[key];
    for (const key of Object.keys(views)) {
      const incoming = Wire.record(views[key]), conversation = Wire.text(incoming, 'conversation'), version = incoming['version'];
      if (Wire.text(incoming, 'id') !== key || conversation && conversation !== this.conversationId ||
        typeof version !== 'number' || !Number.isSafeInteger(version) || version <= 0) continue;
      const previous = Wire.record(next[key]);
      const prevVersion = Wire.number(previous, 'version');
      const prevBody = Wire.object(previous, 'view');
      const nextBody = Wire.object(incoming, 'view');
      const prevNeedsLook = Wire.bool(previous, 'needs_look') || Wire.bool(prevBody, 'needs_look');
      const nextNeedsLook = Wire.bool(incoming, 'needs_look') || Wire.bool(nextBody, 'needs_look');
      const prevEntryCount = parseSummaryEntryCount(prevBody['entry_count'] ?? previous['entry_count']);
      const nextEntryCount = parseSummaryEntryCount(nextBody['entry_count'] ?? incoming['entry_count']);
      const pinOrLookChanged = Object.keys(previous).length > 0 && prevVersion === version &&
        (Wire.text(previous, 'pin') !== Wire.text(incoming, 'pin') ||
          prevNeedsLook !== nextNeedsLook ||
          prevEntryCount !== nextEntryCount);
      if (!Object.keys(previous).length || prevVersion < version || pinOrLookChanged) {
        if (Wire.text(incoming, 'pin') === 'top') {
          for (const otherKey of Object.keys(next)) {
            if (otherKey === key) continue;
            const other = Wire.record(next[otherKey]);
            if (Wire.text(other, 'pin') === 'top') {
              const retired: Record<string, Object> = {};
              for (const f of Object.keys(other)) {
                if (f !== 'pin') retired[f] = other[f];
              }
              next[otherKey] = retired;
            }
          }
        }
        next[key] = normalizedRecord(incoming);
      }
    }
    this.views = next;
  }
  private mergeViewActions(actions: Record<string, Object>): void {
    const next: Record<string, Object> = {};
    for (const key of Object.keys(this.viewActions)) next[key] = this.viewActions[key];
    for (const key of Object.keys(actions)) {
      const incoming = Wire.record(actions[key]), previous = Wire.record(next[key]);
      if (Wire.text(incoming, 'key') !== key || !Wire.text(incoming, 'action') || !Wire.text(incoming, 'client_msg_id') || !Wire.text(incoming, 'status')) continue;
      if (Object.keys(previous).length) {
        const immutable = ['action', 'client_msg_id', 'page', 'version', 'text'];
        const previousValues = Wire.object(previous, 'values'), incomingValues = Wire.object(incoming, 'values');
        if (immutable.some((field: string) => JSON.stringify(previous[field] ?? '') !== JSON.stringify(incoming[field] ?? '')) ||
          (Wire.text(previous, 'kind') || 'action') !== (Wire.text(incoming, 'kind') || 'action') ||
          Object.keys(previousValues).length !== Object.keys(incomingValues).length || Object.keys(previousValues).some((name: string) => previousValues[name] !== incomingValues[name]) ||
          Wire.number(incoming, 'revision') <= Wire.number(previous, 'revision')) continue;
      }
      next[key] = incoming;
    }
    this.viewActions = next;
  }
  private mergeViewBlocks(keys: string[]): void {
    const next = this.viewBlocks.slice();
    for (const key of keys) if (key && key.length <= 512 && !/[\u0000-\u001f\u007f]/.test(key) && !next.includes(key)) next.push(key);
    this.viewBlocks = next;
  }
  surfaceReducer(key: string): SurfaceStreamReducer | undefined {
    return this.surfaceStore.get(key);
  }
  applySurfaceStreamEnvelope(frame: Record<string, Object>): SurfaceStreamEnvelopeResult {
    const res = this.surfaceStore.applyEnvelope(frame);
    if (res.ok) {
      this.surfaceRevision++;
      if (res.registered && res.viewKey && res.version >= 1) {
        const reducer = this.surfaceStore.get(res.surfaceId);
        if (reducer) {
          const envelope = Wire.payload(
            ['id', 'conversation', 'version', 'view'],
            [res.viewKey, this.conversationId, res.version, reducer.buildView()]
          );
          this.mergeViews(Wire.payload([res.viewKey], [envelope]));
          if (!res.viewKey.startsWith('view_')) {
            this.mergeViewBlocks([res.viewKey]);
          }
        }
      }
    }
    return res;
  }
  private receiveEvent(raw: string, run: number): void {
    if (!this.current(run) || raw.length > 2 * 1024 * 1024) return;
    const frame = Wire.parse(raw);
    if (Wire.has(frame,'manager') && Wire.text(frame,'manager')!==this.owner) return;
    const type=Wire.text(frame,'type');
    if (type==='task_plan') {
      this.repository?.invalidateInFlightGets?.('/api/v1/todos');
      this.repository?.invalidateInFlightGets?.('/api/v1/tasks');
      const plan=Wire.object(frame,'plan'), id=Wire.text(plan,'id'), origin=Wire.text(plan,'conversation');
      if (!this.matchesPlanOwner(id,plan) || !origin) return;
      if (origin!==this.conversationId && (!this.isMainConversation() || Wire.text(plan,'space')==='health')) return;
      this.lastPlanPage=++this.pageRead;
      if (this.plans[id] && this.planInScope(id,plan) && ['started','dismissed'].includes(Wire.text(plan,'state'))) {
        this.setPlan(id,plan); this.freshPlanIds=updated(this.freshPlanIds,id,false);
      }
      this.refresh().catch(() => undefined);
      return;
    }
    const eventConvId = Wire.text(frame, 'conversation') || Wire.text(frame, 'conversation_id') ||
      (type === 'conversation_deleted' ? Wire.text(frame, 'id') : '');
    if (eventConvId !== this.conversationId) return;
    if (type === 'assistant_tray' || type === 'conversation_tray') {
      const trayPayload = Wire.has(frame, 'tray') ? (frame['tray'] as Object | undefined) : (Wire.has(frame, 'entries') ? frame : undefined);
      this.acceptServerTray(trayPayload);
    } else if (type === 'conversation_deleted') {
      this.serverTraySnapshot = undefined;
      this.serverTrayRevision++;
      this.items = [];
      this.views = {};
      this.plans = {};
      this.directoryTodos = [];
      this.error = 'conversation_deleted';
    } else if (type === 'assistant_view') {
      const view = Wire.object(frame, 'view'), id = Wire.text(view, 'id'); if (id) this.mergeViews(Wire.payload([id], [view]));
    } else if (type === 'assistant_view_action') {
      const action = Wire.object(frame, 'action'), key = Wire.text(action, 'key'); if (key) this.mergeViewActions(Wire.payload([key], [action]));
    } else if (type === 'assistant_view_block') this.mergeViewBlocks([Wire.text(frame, 'key')]);
    else if (type === SURFACE_STREAM_EVENT_TYPE) {
      this.applySurfaceStreamEnvelope(frame);
    } else if (type === 'assistant_feed') {
      const item = Wire.object(frame, 'item');
      if (Wire.text(item, 'conversation', this.conversationId) !== this.conversationId || Wire.text(item, 'manager', this.owner) !== this.owner) return;
      this.mergeItems([item]);
      const view = Wire.object(Wire.object(item, 'body'), 'view'), id = Wire.text(view, 'id');
      if (id && Wire.text(item, 'ref') === id) this.mergeViews(Wire.payload([id], [view]));
      this.refresh().catch(() => undefined);
    }
  }

  private supportsTailRead(): boolean {
    const client = this.client;
    if (!client || !Array.isArray(client.managers)) return false;
    const managerId = this.owner || client.profile.manager || '';
    let entry: ResourceRow | undefined;
    if (managerId) {
      entry = client.managers.find((row: ResourceRow) => {
        const data = row instanceof ResourceRow ? row.data() : Wire.record(row as Object);
        const rowId = typeof row.id === 'string' ? row.id : '';
        return rowId === managerId || Wire.text(data, 'id') === managerId;
      });
    } else if (client.managers.length === 1) {
      entry = client.managers[0];
    }
    if (!entry) return false;
    const data = entry instanceof ResourceRow ? entry.data() : Wire.record(entry as Object);
    return supportsFeedTail(data);
  }

  private feedPath(cursor: string = '', since: string = '', options?: FeedPathOptions): string {
    return conversationFeedPath(this.conversationId, this.owner, cursor, since, options);
  }

  private briefOwner(section: string, id: string): BriefRowOwner | undefined {
    const client=this.client;
    if (!client) return undefined;
    if (section==='later') return {manager:this.owner};
    if (section!=='accept') return undefined;
    const known=client.todos.filter((task:ResourceRow) => task.id===id && (!task.group || task.group===client.profile.id));
    const own=known.find((task:ResourceRow) => (task.manager || this.owner)===this.owner);
    const local=this.directoryTodos.some((task:Record<string,Object>) => Wire.text(task,'id')===id);
    if (!own && !local && known.length>1) return undefined;
    // Only a task from a scoped directory can direct the request to another manager.
    const target=own || (!local && known.length===1 ? known[0] : undefined);
    return {manager:target?.manager || this.owner,target:target};
  }

  private briefScope(section: string, row: Record<string,Object>): string {
    if (!this.client || !this.current(this.generation)) return '';
    const owner=this.briefOwner(section,Wire.text(row,'id'));
    return owner && briefOwned(row,this.client.profile.id,owner.manager) ? JSON.stringify([this.client.profile.id,owner.manager]) : '';
  }

  briefOutcome(section: string, row: Record<string,Object>): string {
    const scope=this.briefScope(section,row);
    return scope ? this.briefRows.outcome(scope,section,row) : '';
  }
  briefError(section: string, row: Record<string,Object>): string {
    const scope=this.briefScope(section,row);
    return scope ? this.briefRows.error(scope,section,row) : '';
  }
  briefFailureDetail(section: string, row: Record<string,Object>): string {
    const scope=this.briefScope(section,row);
    return scope ? this.briefRows.detail(scope,section,row) : '';
  }

  /** Both the submit and its later reads must use the directory-verified task manager, not just a query on the home repository. */
  private briefOwnerRoute(client: ClientModel, repository: HubRepository, owner: BriefRowOwner, run: number, admit: () => boolean): BriefRoute {
    const group=client.profile.id, manager=owner.manager, target=owner.target;
    let destination: ClientModel | undefined, destinationRepository: HubRepository | undefined;
    let destinationGeneration=-1, destinationScope='';
    const current = (): boolean => this.current(run) && client.connected && admit() && (!destination ||
      destination.connected && destination.owns(destinationGeneration,destinationScope) && destination.profile.id===group &&
      destination.profile.manager===manager && destination.repo()===destinationRepository);
    const load=async ():Promise<HubRepository> => {
      if (!target || manager===this.owner) return repository;
      const view=await client.viewFor(target);
      if (!current() || !view.connected || view.profile.id!==group || view.profile.manager!==manager) throw new Error('request_updated');
      destination=view; destinationGeneration=view.connectionGeneration(); destinationScope=view.scope(); destinationRepository=view.repo();
      return destinationRepository;
    };
    return {scope:JSON.stringify([group,manager]),manager:manager,loadRepository:load,current:current,
      blocked:(path:string):boolean => (destination || client).operationBlocked(path), reloadTodos:() => this.refreshTodos(run)};
  }

  private briefRoute(item: Record<string,Object>, section: string, row: Record<string,Object>, visible: () => boolean): BriefRoute | undefined {
    const client=this.client, repository=this.repository, run=this.generation, route=this.routeSnapshot();
    const itemId=Wire.text(item,'id'), id=Wire.text(row,'id'), round=Wire.text(row,'asked_at');
    if (!client || !repository || !itemId || !id || !['accept','later'].includes(section) || Wire.text(item,'kind')!=='brief' ||
        Wire.text(item,'conversation',this.conversationId)!==this.conversationId || !briefOwned(item,client.profile.id,this.owner)) return undefined;
    const owner=this.briefOwner(section,id);
    if (!owner || !briefOwned(row,client.profile.id,owner.manager)) return undefined;
    const targetTodo=owner.target, manager=owner.manager;
    const admit = (): boolean => {
      if (!this.routeIsCurrent(route) || !visible() || client.selected.kind!=='conversation' || !briefWritable(client.selected.data())) return false;
      const live = this.itemById(itemId);
      if (!live || Wire.text(live,'kind')!=='brief' || Wire.text(live,'conversation',this.conversationId)!==this.conversationId ||
          !briefOwned(live,client.profile.id,this.owner) || !briefWritable(live)) return false;
      const match=Wire.rows(Wire.object(live,'body'),section).find((v:Record<string,Object>) => Wire.text(v,'id')===id &&
        (section==='later' || Wire.text(v,'asked_at')===round && Wire.text(v,'outcome')===Wire.text(row,'outcome') &&
          Wire.text(v,'recommend')===Wire.text(row,'recommend')));
      if (!match || !briefWritable(match) || !briefOwned(match,client.profile.id,manager) ||
          section==='accept' && Wire.bool(match,'handled')) return false;
      if (section==='later') return true;
      if (this.briefOwner(section,id)?.manager!==manager) return false;
      const fresh = this.directoryTodoById(id);
      if (fresh && (Wire.text(fresh,'manager',this.owner)!==manager || !briefWritable(fresh))) return false;
      if (!targetTodo) return true;
      const visibleTodo=client.todos.find((r:ResourceRow) => r.id===id && (!r.group || r.group===client.profile.id) &&
        (r.manager || this.owner)===manager);
      return !!visibleTodo && briefWritable(visibleTodo.data());
    };
    const access=this.briefOwnerRoute(client,repository,owner,run,admit);
    return access.current() ? access : undefined;
  }

  canBriefAction(item: Record<string,Object>, section: string, row: Record<string,Object>, action: BriefAction): boolean {
    if (this.briefOutcome(section,row)) return false;
    if (action==='handled' ? section!=='later' : section!=='accept' || !Wire.text(row,'asked_at').trim() ||
        (action==='accept' ? !briefTake(row) : Wire.text(row,'outcome').trim()!=='decide')) return false;
    const route=this.briefRoute(item,section,row,() => true);
    return !!route && !route.blocked(briefRowPath(route.manager,Wire.text(row,'id'),action));
  }

  async performBriefAction(item: Record<string,Object>, section: string, row: Record<string,Object>, action: BriefAction,
    visible: () => boolean): Promise<boolean> {
    const route=this.briefRoute(item,section,row,visible);
    return route ? this.briefRows.perform(route,section,row,action) : false;
  }

  async acceptVerifications(items: readonly FeedAcceptVerificationItem[]): Promise<FeedAcceptVerificationsReply | undefined> {
    const run = this.generation;
    if (!this.current(run) || !this.repository || this.acceptingVerifications || !items.length) return undefined;
    const conversation = this.conversationId;
    if (!conversation) return undefined;
    this.acceptingVerifications = true;
    this.acceptAllError = '';
    try {
      // Wave 1 (#34278): S1 dual-registers this batch route at /tasks/accept-verifications;
      // HubRepository retries /todos on a verified pre-handler absence for N-1 Hubs.
      const path = this.ownerPath('/api/v1/tasks/accept-verifications');
      const wireItems: Record<string, Object>[] = [];
      for (const item of items.slice(0, 50)) {
        const entry = Wire.payload(['todo_id'], [item.todo_id]);
        if (item.asked_at) entry['asked_at'] = item.asked_at;
        wireItems.push(entry);
      }
      const body = Wire.payload(['conversation', 'items'], [conversation, wireItems]);
      const headers: Record<string, string> = {};
      if (this.owner) headers['X-Persona-Manager'] = this.owner;
      const raw = await this.repository.call(
        path, 'POST', body, '', () => this.current(run), false, undefined, false, undefined, headers
      );
      if (!this.current(run)) return undefined;
      const parsedResults: FeedAcceptVerificationResult[] = [];
      let detailCode = '';
      for (const rec of Wire.rows(raw, 'results')) {
        const todoId = Wire.text(rec, 'todo_id');
        if (!todoId) continue;
        const resultKind = Wire.text(rec, 'result', 'failed');
        const resultCode = Wire.text(rec, 'code');
        if (!detailCode && (resultKind === 'skipped' || resultKind === 'failed') && resultCode) {
          detailCode = resultCode;
        }
        parsedResults.push({
          todo_id: todoId,
          result: resultKind,
          code: resultCode || undefined,
          error: Wire.text(rec, 'error') || undefined
        });
      }
      const reply: FeedAcceptVerificationsReply = {
        results: parsedResults,
        accepted: Wire.number(raw, 'accepted', 0),
        handled: Wire.number(raw, 'handled', 0),
        skipped: Wire.number(raw, 'skipped', 0),
        failed: Wire.number(raw, 'failed', 0),
        detailCode: detailCode || undefined
      };
      await this.refreshTodos(run);
      return reply;
    } catch (error) {
      if (this.current(run)) {
        const data = error as Object as Record<string, Object>;
        const code = typeof data['code'] === 'string' ? data['code'] as string : '';
        this.acceptAllError = code || this.errorKey(error as Error);
      }
      throw error as Error;
    } finally {
      if (this.generation === run) this.acceptingVerifications = false;
    }
  }

  private ownerPath(path: string): string { return this.owner ? path + '?manager=' + segment(this.owner) : path; }

  private mergeItems(incoming: Record<string, Object>[]): void {
    const byId: Record<string, Record<string, Object>> = {};
    this.items.forEach((item: Record<string, Object>) => {
      const id = Wire.text(item, 'id'); if (id) byId[id] = item;
    });
    incoming.forEach((item: Record<string, Object>) => {
      const id = Wire.text(item, 'id'); if (id) byId[id] = item;
    });
    this.items = Object.keys(byId).map((id: string) => byId[id]).sort((left: Record<string, Object>, right: Record<string, Object>) => {
      const order = timestamp(Wire.text(left, 'at')) - timestamp(Wire.text(right, 'at'));
      return order !== 0 ? order : Wire.text(left, 'id').localeCompare(Wire.text(right, 'id'));
    });
  }

  private isMainConversation(): boolean {
    const client=this.client;
    return !!client && client.mainId===this.conversationId && (!client.mainMachineId || client.mainMachineId===this.machineId);
  }

  private matchesPlanOwner(id:string,plan:Record<string,Object>):boolean {
    return !!id && Wire.text(plan,'id')===id && (!Wire.text(plan,'manager') || Wire.text(plan,'manager')===this.owner) &&
      (!Wire.text(plan,'group') || Wire.text(plan,'group')===this.client?.profile.id);
  }

  private planInScope(id:string,plan:Record<string,Object>):boolean {
    if (!this.matchesPlanOwner(id,plan)) return false;
    const origin=Wire.text(plan,'conversation'), previous=Wire.text(this.plan(id),'conversation');
    if (previous && origin!==previous) return false;
    if (!origin || origin===this.conversationId) {
      return !this.isMainConversation() || Wire.text(plan,'state')!=='open' || !this.mainPendingIds || this.mainPendingIds.includes(id);
    }
    return this.isMainConversation() && Wire.text(plan,'space')!=='health' && !!previous &&
      (Wire.text(plan,'state')!=='open' || !this.mainPendingIds || this.mainPendingIds.includes(id));
  }

  private dropPlan(id:string):void {
    if (!this.plans[id]) return;
    const next:Record<string,Object>={};
    for (const key of Object.keys(this.plans)) if (key!==id) next[key]=this.plans[key];
    this.plans=next; this.freshPlanIds=updated(this.freshPlanIds,id,false);
  }

  private filterFeedItems(items: readonly Record<string, Object>[]): Record<string, Object>[] {
    return items.filter((item: Record<string, Object>) => {
      const conversation = Wire.text(item, 'conversation');
      const manager = Wire.text(item, 'manager');
      return (!conversation || conversation === this.conversationId) && (!manager || manager === this.owner);
    });
  }

  private mergePlans(
    result: Record<string, Object>,
    related: string[],
    complete: boolean,
    prunePending: boolean = true,
    pendingPlanIdsOverride?: string[]
  ): void {
    const incoming=Wire.object(result,'plans'), main=this.isMainConversation();
    const hasOverride=pendingPlanIdsOverride !== undefined;
    const hasIndex=prunePending && main && (hasOverride || Array.isArray(result['pending_plan_ids']));
    if (hasIndex) {
      this.mainPendingIds=hasOverride ? (pendingPlanIdsOverride as string[]).slice() : Wire.strings(result,'pending_plan_ids');
    }
    const next:Record<string,Object>={};
    for (const id of Object.keys(this.plans)) {
      if (Wire.has(incoming,id)) continue;
      const old=this.plan(id), origin=Wire.text(old,'conversation'), foreign=!!origin && origin!==this.conversationId;
      if (prunePending && main && Wire.text(old,'state')==='open' && (this.mainPendingIds && !this.mainPendingIds.includes(id) ||
          !hasIndex && complete && foreign)) continue;
      next[id]=old;
    }
    for (const id of Object.keys(incoming)) {
      const plan=Wire.record(incoming[id]), origin=Wire.text(plan,'conversation'), previous=this.plan(id);
      if (!this.matchesPlanOwner(id,plan)) continue;
      if (Wire.text(previous,'conversation') && origin!==Wire.text(previous,'conversation')) continue;
      if (origin && origin!==this.conversationId) {
        if (!main || Wire.text(plan,'space')==='health' || Wire.text(plan,'state')!=='open' ||
            prunePending && this.mainPendingIds && !this.mainPendingIds.includes(id)) continue;
      } else if (!related.includes(id) && !this.plans[id] &&
          !(main && origin && Wire.text(plan,'state')==='open')) continue;
      if (prunePending && main && this.mainPendingIds && Wire.text(plan,'state')==='open' && !this.mainPendingIds.includes(id)) continue;
      next[id]=plan;
    }
    this.freshPlanIds=this.freshPlanIds.filter((id:string)=>Wire.has(next,id) && JSON.stringify(next[id])===JSON.stringify(this.plans[id]));
    this.plans=next;
  }

  private mergeTaskCards(incoming: Record<string, Object>[]): void {
    if (!incoming.length) return; // Empty/null projections are upsert pages, never a deletion snapshot.
    const byId: Record<string, Record<string, Object>> = {};
    this.taskCards.forEach((card: Record<string, Object>) => {
      const id = Wire.text(card, 'id'); if (id) byId[id] = card;
    });
    incoming.forEach((card: Record<string, Object>) => {
      const id = Wire.text(card, 'id');
      const planId = Wire.text(card, 'plan_id');
      if (planId) {
        const plan = Wire.record(this.plans[planId]);
        if (Wire.text(plan, 'conversation') && Wire.text(plan, 'conversation') !== this.conversationId) return;
      }
      if (id) byId[id] = card;
    });
    this.taskCards = Object.keys(byId).map((id: string) => byId[id]).sort((left: Record<string, Object>, right: Record<string, Object>) => {
      const order = timestamp(Wire.text(left, 'at')) - timestamp(Wire.text(right, 'at'));
      return order !== 0 ? order : Wire.text(left, 'id').localeCompare(Wire.text(right, 'id'));
    });
  }

  private mergePage(
    result: Record<string, Object>,
    sequence: number,
    complete: boolean,
    lane: TailPageLane = 'since'
  ): PagedFeedSnapshot {
    const snapshot = parsePagedFeedSnapshot(result, this.conversationId);
    const nextTailState = advanceTailReadState(this.tailState, snapshot, lane);
    this.tailState = nextTailState;
    if (lane === 'initial') {
      this.tailPendingPlanIds = snapshot.pendingPlanIds.slice();
      this.tailHasPendingPlanIds = snapshot.hasPendingPlanIds;
    } else if (lane === 'pending') {
      for (let i = 0; i < snapshot.pendingPlanIds.length; i++) {
        const id = snapshot.pendingPlanIds[i];
        if (!this.tailPendingPlanIds.includes(id)) this.tailPendingPlanIds.push(id);
      }
      if (snapshot.hasPendingPlanIds) this.tailHasPendingPlanIds = true;
    }
    const hydratedAll = hydrateFeedItemsWithPlans(snapshot.hydratedItems, nextTailState.planIndex, this.conversationId);
    const incomingItems = this.filterFeedItems(hydratedAll);
    this.mergeItems(incomingItems);
    const related: string[] = [];
    incomingItems.forEach((item: Record<string, Object>) => {
      const ref = Wire.text(item, 'ref');
      if (Wire.text(item, 'kind') === 'plan' && ref && !related.includes(ref)) related.push(ref);
    });
    if (sequence>=this.lastPlanPage) {
      this.lastPlanPage=sequence;
      const prunePending = lane !== 'older' && nextTailState.pendingComplete;
      const useMergedPendingIds = (lane === 'pending' || lane === 'initial') && this.tailHasPendingPlanIds && prunePending;
      this.mergePlans(
        result,
        related,
        (complete || lane === 'pending') && prunePending,
        prunePending,
        useMergedPendingIds ? this.tailPendingPlanIds : undefined
      );
    }
    if (Wire.has(result, 'task_cards') && Array.isArray(result['task_cards'])) this.mergeTaskCards(Wire.rows(result, 'task_cards'));
    if (Wire.has(result, 'tray')) this.acceptServerTray(result['tray'] as Object | undefined);
    this.mergeViews(Wire.object(result, 'views'));
    this.mergeViewActions(Wire.object(result, 'view_actions'));
    this.mergeViewBlocks(Wire.strings(result, 'view_blocks'));
    this.pendingMessageIds = this.pendingMessageIds.filter((id: string) => {
      const item = this.itemById(id);
      const body = Wire.object(item || {}, 'body');
      return !(Wire.text(body, 'sent_at') || Wire.text(body, 'filed_at') || Wire.text(body, 'dismissed_at'));
    });
    this.refreshExpiredMessageSenders();
    return snapshot;
  }

  private async readPage(
    run: number,
    cursor: string = '',
    since: string = '',
    options?: FeedPathOptions,
    lane: TailPageLane = 'since'
  ): Promise<Record<string, Object> | undefined> {
    if (!this.current(run) || !this.repository) return undefined;
    const path = this.feedPath(cursor, since, options), sequence=++this.pageRead;
    const result = await this.repository.call(
      path,
      'GET',
      {},
      '',
      undefined,
      false,
      undefined,
      false,
      undefined,
      { 'X-Persona-Features': ASSISTANT_FEED_FULL_FEATURE }
    );
    if (!this.current(run)) return undefined;
    const isComplete = !cursor && !since && !(options && options.pendingCursor) && !(options && options.olderCursor);
    this.mergePage(result, sequence, isComplete, lane);
    return result;
  }

  private latestSeenAt(): string {
    let newest = '';
    let newestTime = 0;
    this.items.forEach((item: Record<string, Object>) => {
      const body = Wire.object(item, 'body');
      const candidates = [Wire.text(item, 'at'), Wire.text(body, 'sent_at'), Wire.text(body, 'filed_at'),
        Wire.text(body, 'dismissed_at'), Wire.text(body, 'dismissal_updated_at')];
      candidates.forEach((value: string) => {
        const at = timestamp(value);
        if (at > newestTime) { newestTime = at; newest = value; }
      });
    });
    return newest;
  }

  async refresh(): Promise<void> {
    const run = this.generation;
    if (!this.current(run) || this.feedUnavailable) return;
    if (this.refreshPromise && this.refreshRun === run) return this.refreshPromise;
    this.loading = true; this.error = '';
    const work = this.refreshCurrent(run);
    this.refreshPromise = work; this.refreshRun = run;
    try { await work; }
    finally {
      if (this.refreshPromise === work) this.refreshPromise = undefined;
      if (this.generation === run) this.loading = false;
    }
  }

  private async drainPendingTailPages(run: number, initialCursor: string): Promise<boolean> {
    let pendingCursor = initialCursor;
    const seen = new Set<string>();
    for (let page = 0; pendingCursor && page < 20; page++) {
      if (seen.has(pendingCursor)) break;
      seen.add(pendingCursor);
      const pendingResult = await this.readPage(run, '', '', { pendingCursor, plansRef: true }, 'pending');
      if (!pendingResult || !this.current(run)) return false;
      const next = Wire.text(pendingResult, 'pending_cursor').trim();
      if (next === pendingCursor) break;
      pendingCursor = next;
    }
    return this.current(run);
  }

  private async refreshCurrent(run: number): Promise<void> {
    try {
      const initial = !this.hasLoaded;
      const tailSupported = this.supportsTailRead();
      if (initial && tailSupported) {
        this.tailState = createInitialTailReadState(true);
        const tailLimit = this.isMainConversation() ? MAIN_FEED_TAIL_LIMIT : DEFAULT_FEED_TAIL_LIMIT;
        let firstResult: Record<string, Object> | undefined;
        try {
          firstResult = await this.readPage(run, '', '', { tail: tailLimit, plansRef: true }, 'initial');
        } catch (error) {
          if (this.errorKey(error as Error) === 'unsupported') {
            if (this.current(run)) this.feedUnavailable = true;
            return;
          }
          throw error as Error;
        }
        if (!firstResult || !this.current(run)) return;
        const firstSnapshot = parsePagedFeedSnapshot(firstResult, this.conversationId);
        if (firstSnapshot.usedTailLane) {
          this.nextCursor = firstSnapshot.olderCursor;
          this.feedUnavailable = false;
          this.hasLoaded = true;
          if (firstSnapshot.pendingCursor) {
            const drained = await this.drainPendingTailPages(run, firstSnapshot.pendingCursor);
            if (!drained || !this.current(run)) return;
          }
          await this.refreshTodos(run);
          return;
        }
        // Manager rolled back or ignored `tail`: adopt legacy response cleanly.
        this.tailState = createInitialTailReadState(false);
        this.nextCursor = firstSnapshot.nextCursor;
        this.feedUnavailable = false;
        this.hasLoaded = true;
        let fallbackCursor = firstSnapshot.nextCursor;
        for (let page = 1; fallbackCursor && page < 4; page++) {
          const before = fallbackCursor;
          const nextResult = await this.readPage(run, fallbackCursor, '', undefined, 'older');
          if (!nextResult || !this.current(run)) return;
          fallbackCursor = Wire.text(nextResult, 'next_cursor');
          this.nextCursor = fallbackCursor;
          if (fallbackCursor === before) break;
        }
        if (!this.current(run)) return;
        await this.refreshTodos(run);
        return;
      }

      if (!initial && tailSupported && this.tailState.pendingCursor) {
        const drained = await this.drainPendingTailPages(run, this.tailState.pendingCursor);
        if (!drained || !this.current(run)) return;
      }

      const usePlansRef = tailSupported && this.tailState.tailSupported;
      const since = initial ? '' : (usePlansRef && this.tailState.watermark ? this.tailState.watermark : this.latestSeenAt());
      const sinceOptions: FeedPathOptions | undefined = usePlansRef ? { plansRef: true } : undefined;
      let result: Record<string, Object> | undefined;
      try {
        result = await this.readPage(run, '', since, sinceOptions, initial ? 'initial' : 'since');
      } catch (error) {
        // Older Hubs provide the conversation transcript without the optional activity feed.
        if (initial && this.errorKey(error as Error) === 'unsupported') {
          if (this.current(run)) this.feedUnavailable = true;
          return;
        }
        throw error as Error;
      }
      if (!result || !this.current(run)) return;
      if (initial) this.nextCursor = Wire.text(result, 'next_cursor');
      this.feedUnavailable = false; this.hasLoaded = true;
      let cursor = Wire.text(result, 'next_cursor');
      // A refresh window can be large; bound it and continue from its newest timestamp on the next refresh.
      for (let page = 1; cursor && page < 4; page++) {
        const before = cursor;
        result = await this.readPage(run, cursor, '', sinceOptions, initial ? 'older' : 'since');
        if (!result || !this.current(run)) return;
        cursor = Wire.text(result, 'next_cursor');
        // The next cursor is the boundary after the newest page actually read.
        // Keep it only for the initial, full-history window: a later since
        // refresh has a separate cursor and must not replace the older-history
        // boundary exposed by Load more.
        if (initial) this.nextCursor = cursor;
        if (cursor === before) break;
      }
      if (!this.current(run)) return;
      await this.refreshTodos(run);
    } catch (error) {
      if (this.current(run)) this.error = this.errorKey(error as Error);
    }
  }

  async loadMore(): Promise<boolean> {
    const run = this.generation, cursor = this.nextCursor;
    if (!cursor || !this.current(run) || this.loadingMore) return false;
    this.loadingMore = true; this.todoError = ''; this.error = '';
    try {
      const useTail = this.tailState.tailSupported && this.supportsTailRead();
      const result = useTail
        ? await this.readPage(run, '', '', { olderCursor: cursor, plansRef: true }, 'older')
        : await this.readPage(run, cursor, '', undefined, 'older');
      if (!result || !this.current(run)) return false;
      const next = useTail ? Wire.text(result, 'older_cursor').trim() : Wire.text(result, 'next_cursor');
      if (next === cursor) { this.error = 'request_updated'; return false; }
      this.nextCursor = next;
      await this.refreshTodos(run);
      return this.current(run);
    } catch (error) { if (this.current(run)) this.error = this.errorKey(error as Error); return false; }
    finally { if (this.generation === run) this.loadingMore = false; }
  }

  private async completeLocateMatch(itemId: string, kind: string, found: Record<string, Object>, run: number): Promise<string> {
    this.itemLookupStatus = Wire.text(found, 'kind') === kind ? 'found' : 'mismatch';
    if (this.itemLookupStatus === 'found' && kind === 'plan') {
      const planId = Wire.text(found, 'ref');
      if (planId) await this.reconcilePlan(planId, run);
    }
    await this.refreshTodos(run);
    return this.itemLookupStatus;
  }

  /** Reads the source feed from its head until the exact item is found or the authoritative history ends. */
  async locateItem(itemId: string, kind: string): Promise<string> {
    const run = this.generation;
    if (!itemId || !kind || !this.current(run) || !this.repository || !this.routeAdmitted()) {
      this.itemLookupStatus = 'error';
      return this.itemLookupStatus;
    }
    this.itemLookupStatus = 'loading';
    this.error = '';
    const seen = new Set<string>();
    const useTail = this.supportsTailRead();
    let cursor = '';
    try {
      if (useTail) {
        this.tailState = createInitialTailReadState(true);
        const tailLimit = this.isMainConversation() ? MAIN_FEED_TAIL_LIMIT : DEFAULT_FEED_TAIL_LIMIT;
        const firstResult = await this.readPage(run, '', '', { tail: tailLimit, plansRef: true }, 'initial');
        if (!firstResult || !this.current(run) || !this.routeAdmitted()) return this.itemLookupStatus;
        this.hasLoaded = true;
        const firstSnapshot = parsePagedFeedSnapshot(firstResult, this.conversationId);
        if (firstSnapshot.usedTailLane) {
          const olderStart = firstSnapshot.olderCursor;
          this.nextCursor = olderStart;
          const firstHydrated = hydrateFeedItemsWithPlans(firstSnapshot.hydratedItems, this.tailState.planIndex, this.conversationId);
          const firstFound = this.filterFeedItems(firstHydrated).find((item: Record<string, Object>) => Wire.text(item, 'id') === itemId);
          if (firstFound) return await this.completeLocateMatch(itemId, kind, firstFound, run);

          let pendingCursor = firstSnapshot.pendingCursor;
          const seenPending = new Set<string>();
          for (let page = 0; pendingCursor && page < 20 && this.current(run) && this.routeAdmitted(); page++) {
            if (seenPending.has(pendingCursor)) {
              this.itemLookupStatus = 'error';
              this.error = 'failed';
              return this.itemLookupStatus;
            }
            seenPending.add(pendingCursor);
            const pendingResult = await this.readPage(run, '', '', { pendingCursor, plansRef: true }, 'pending');
            if (!pendingResult || !this.current(run) || !this.routeAdmitted()) return this.itemLookupStatus;
            const pendingSnapshot = parsePagedFeedSnapshot(pendingResult, this.conversationId);
            const pendingHydrated = hydrateFeedItemsWithPlans(pendingSnapshot.hydratedItems, this.tailState.planIndex, this.conversationId);
            const pendingFound = this.filterFeedItems(pendingHydrated).find((item: Record<string, Object>) => Wire.text(item, 'id') === itemId);
            if (pendingFound) {
              this.nextCursor = olderStart;
              return await this.completeLocateMatch(itemId, kind, pendingFound, run);
            }
            const nextPending = pendingSnapshot.pendingCursor;
            if (nextPending === pendingCursor) {
              this.itemLookupStatus = 'error';
              this.error = 'failed';
              return this.itemLookupStatus;
            }
            pendingCursor = nextPending;
          }

          cursor = olderStart;
          while (this.current(run) && this.repository && this.routeAdmitted()) {
            if (!cursor) {
              this.nextCursor = '';
              this.itemLookupStatus = 'missing';
              await this.refreshTodos(run);
              return this.itemLookupStatus;
            }
            if (seen.has(cursor)) {
              this.itemLookupStatus = 'error';
              this.error = 'failed';
              return this.itemLookupStatus;
            }
            seen.add(cursor);
            const olderResult = await this.readPage(run, '', '', { olderCursor: cursor, plansRef: true }, 'older');
            if (!olderResult || !this.current(run) || !this.routeAdmitted()) return this.itemLookupStatus;
            const olderSnapshot = parsePagedFeedSnapshot(olderResult, this.conversationId);
            const olderHydrated = hydrateFeedItemsWithPlans(olderSnapshot.hydratedItems, this.tailState.planIndex, this.conversationId);
            const olderFound = this.filterFeedItems(olderHydrated).find((item: Record<string, Object>) => Wire.text(item, 'id') === itemId);
            if (olderFound) {
              this.nextCursor = olderSnapshot.olderCursor;
              return await this.completeLocateMatch(itemId, kind, olderFound, run);
            }
            const nextOlder = olderSnapshot.olderCursor;
            if (nextOlder === cursor) {
              this.itemLookupStatus = 'error';
              this.error = 'failed';
              return this.itemLookupStatus;
            }
            cursor = nextOlder;
            this.nextCursor = nextOlder;
          }
          return this.itemLookupStatus;
        }
        this.tailState = createInitialTailReadState(false);
        const fallbackFound = this.filterFeedItems(firstSnapshot.hydratedItems).find((item: Record<string, Object>) => Wire.text(item, 'id') === itemId);
        if (fallbackFound) {
          this.nextCursor = firstSnapshot.nextCursor;
          return await this.completeLocateMatch(itemId, kind, fallbackFound, run);
        }
        cursor = firstSnapshot.nextCursor;
        this.nextCursor = cursor;
        if (!cursor) {
          this.itemLookupStatus = 'missing';
          await this.refreshTodos(run);
          return this.itemLookupStatus;
        }
      }

      while (this.current(run) && this.repository && this.routeAdmitted()) {
        const result = await this.readPage(run, cursor, '', undefined, cursor ? 'older' : 'initial');
        if (!result || !this.current(run) || !this.routeAdmitted()) return this.itemLookupStatus;
        this.hasLoaded = true;
        const pageSnapshot = parsePagedFeedSnapshot(result, this.conversationId);
        const pageItems = this.filterFeedItems(pageSnapshot.hydratedItems);
        const found = pageItems.find((item: Record<string, Object>) => Wire.text(item, 'id') === itemId);
        if (found) {
          this.nextCursor = Wire.text(result, 'next_cursor');
          return await this.completeLocateMatch(itemId, kind, found, run);
        }

        const next = Wire.text(result, 'next_cursor');
        if (!next) {
          this.nextCursor = '';
          this.itemLookupStatus = 'missing';
          await this.refreshTodos(run);
          return this.itemLookupStatus;
        }
        if (next === cursor || seen.has(next)) {
          this.itemLookupStatus = 'error';
          this.error = 'failed';
          return this.itemLookupStatus;
        }
        if (cursor) seen.add(cursor);
        cursor = next;
        this.nextCursor = next;
      }
    } catch (error) {
      if (this.current(run)) {
        this.error = this.errorKey(error as Error);
        this.itemLookupStatus = 'error';
      }
    }
    return this.itemLookupStatus;
  }

  /** Resolve briefing rows from their task owner's reads. A missing ask, a handled card, or a completed local write is not Agent delivery. */
  private async refreshBriefDecisions(run: number, current: () => boolean): Promise<void> {
    const client=this.client, repository=this.repository, items=this.items;
    if (!client || !repository || !current()) return;
    const group=client.profile.id, ledger=this.briefRows, seen=new Set<string>();
    // Do not refetch a page for each copy/round of a briefing; keep transcript evidence only for this refresh.
    const pages=new Map<string,Record<string,Object>>();
    for (const item of items) {
      if (Wire.text(item,'kind')!=='brief' || Wire.text(item,'conversation')!==this.conversationId || !briefOwned(item,group,this.owner)) continue;
      for (const row of Wire.rows(Wire.object(item,'body'),'accept')) {
        if (!current() || this.items!==items) return;
        const id=Wire.text(row,'id'), round=Wire.text(row,'asked_at');
        if (!id || !round) continue;
        const owner=this.briefOwner('accept',id);
        if (!owner || !briefOwned(row,group,owner.manager)) continue;
        const manager=owner.manager, local=manager===this.owner, scope=JSON.stringify([group,manager]);
        if (local) ledger.noteHandled(scope,row);
        if (Wire.text(row,'outcome')!=='decide') continue;
        const key=JSON.stringify([manager,id,round]);
        if (seen.has(key)) continue;
        seen.add(key);
        let todo=local ? this.directoryTodoById(id) : undefined;
        if (todo && ledger.reconcileBlocked(scope,row,todo)) continue;
        const waiting=ledger.waitingForDelivery(scope,row);
        if (!waiting && (local || Wire.bool(row,'handled') || ledger.outcome(scope,'accept',row))) continue;
        const access=this.briefOwnerRoute(client,repository,owner,run,() => current() && this.items===items && this.briefOwner('accept',id)?.manager===manager);
        try {
          const repo=await access.loadRepository();
          const read=async (path: string):Promise<Record<string,Object>> => {
            if (!access.current()) throw new Error('request_updated');
            const pageKey=JSON.stringify([manager,path]), known=pages.get(pageKey);
            if (known) return known;
            const page=await repo.call(path,'GET',{},'',access.current);
            if (!access.current() || !briefOwned(page,group,manager)) throw new Error('request_updated');
            pages.set(pageKey,page);
            return page;
          };
          if (!local) {
            todo=Wire.object(await read(briefRowPath(manager,id,'complete')),'todo');
            if (!access.current() || !briefOwned(todo,group,manager) || Wire.text(todo,'id')!==id || ledger.reconcileBlocked(scope,row,todo)) continue;
          }
          if (!todo || !waiting || !access.current()) continue;
          const origin=Wire.text(todo,'origin');
          if (!origin) continue;
          // The brief can be in the main conversation while the manager routed the recommendation in the task's origin.
          const relays=local && origin===this.conversationId ? items : Wire.rows(await read(conversationFeedPath(origin,manager)),'items');
          await ledger.reconcileEcho(scope,row,todo,relays.filter((r:Record<string,Object>) => briefOwned(r,group,manager)),
            (mid:string,sid:string) => read('/api/v1/sessions/'+segment(mid)+'/'+segment(sid)+'/items?limit=80&strict=1&lazy_images=1'), access.current);
        } catch (_) { /* The recorded answer stands; a missing or unreadable receipt is not a reason to send again. */ }
      }
    }
  }

  private async refreshTodos(run: number): Promise<void> {
    if (!this.current(run) || !this.repository || !this.client) return;
    const sequence=++this.todoRead, route=this.routeSnapshot(), group=this.client.profile.id;
    const current=():boolean => this.current(run) && this.todoRead===sequence;
    let path = '/api/v1/todos';
    if (this.owner) path += '?manager=' + segment(this.owner);
    this.todosReady = false;
    try {
      const result = await this.repository.call(path);
      if (!current()) return;
      if (!briefOwned(result,group,this.owner)) throw new Error('request_updated');
      this.directoryTodos = Wire.rows(result, 'todos').filter((todo:Record<string,Object>) =>
        !!Wire.text(todo,'id') && briefOwned(todo,group,this.owner));
      // Workflow writes stay with the supervising conversation, even when its main tray lists the whole directory.
      this.todos = this.directoryTodos.filter((todo:Record<string,Object>) => Wire.text(todo,'origin') === this.conversationId);
      this.todoError = '';
      this.todosReady = true;
      await this.refreshBriefDecisions(run,() => current() && this.routeIsCurrent(route));
    } catch (error) { if (current()) { this.todoError = this.errorKey(error as Error); this.todosReady = false; } }
  }

  private errorKey(error: Error): string {
    const data = error as Object as Record<string, Object>;
    if (data['resultUnknown'] === true) return 'result_unknown';
    const rawBody = typeof data['rawBody'] === 'string' ? data['rawBody'] as string : '';
    if (isDeliveredUnknown(rawBody, false)) return 'result_unknown';
    const status = typeof data['status'] === 'number' ? data['status'] as number : 0;
    const code = typeof data['code'] === 'string' ? data['code'] as string : '';
    const senderKey = outboundSenderErrorKey(status, code, rawBody, error.message);
    if (senderKey) return senderKey;
    if (status === 401 || status === 403) return 'permission_denied';
    if (status === 404) return 'unsupported';
    if (status === 409 || status === 410) return 'request_updated';
    return error.message === 'offline' ? 'offline' : 'failed';
  }

  private plan(id: string): Record<string, Object> { return Wire.record(this.plans[id]); }
  private planActionPath(id: string, action: string): string {
    return '/api/v1/task-plans/' + segment(id) + '/' + action;
  }
  private blocked(path: string): boolean {
    if (hasId(this.uncertainKeys, path)) return true;
    return !!this.client && this.client.operationBlocked(path);
  }
  private markBusy(key: string, value: boolean): void { this.busyKeys = updated(this.busyKeys, key, value); }
  private markUncertain(path: string, value: boolean): void { this.uncertainKeys = updated(this.uncertainKeys, path, value); }
  private setPlan(id: string, plan: Record<string, Object>): void {
    if (!id || Wire.text(plan, 'id') !== id) return;
    if (!this.planInScope(id,plan)) return;
    const next: Record<string, Object> = {};
    Object.keys(this.plans).forEach((key: string) => next[key] = this.plans[key]);
    next[id] = plan; this.plans = next;
    this.freshPlanIds = updated(this.freshPlanIds, id, true);
  }

  planState(id: string): string { return Wire.text(this.plan(id), 'state', 'unknown'); }
  planIsFresh(id: string): boolean { return hasId(this.freshPlanIds, id); }
  planLoading(id: string): boolean { return hasId(this.loadingPlanIds, id); }
  private setPlanActionError(id: string, error: string, message: string = '', todoId: string = ''): void {
    const next: Record<string, Object> = {};
    Object.keys(this.planActionErrors).filter((key: string) => key !== id || !!error)
      .forEach((key: string) => next[key] = this.planActionErrors[key]);
    if (error) next[id] = error;
    this.planActionErrors = next;

    const nextMessages: Record<string, Object> = {};
    Object.keys(this.planActionMessages).filter((key: string) => key !== id || !!message)
      .forEach((key: string) => nextMessages[key] = this.planActionMessages[key]);
    if (message) nextMessages[id] = message;
    this.planActionMessages = nextMessages;

    const nextTodos: Record<string, Object> = {};
    Object.keys(this.planActionTodoIds).filter((key: string) => key !== id || !!todoId)
      .forEach((key: string) => nextTodos[key] = this.planActionTodoIds[key]);
    if (todoId) nextTodos[id] = todoId;
    this.planActionTodoIds = nextTodos;
  }
  planActionError(id: string): string {
    const error = this.planActionErrors[id];
    return typeof error === 'string' ? error as string : '';
  }
  planActionMessage(id: string): string {
    const message = this.planActionMessages[id];
    return typeof message === 'string' ? message as string : '';
  }
  planActionTodoId(id: string): string {
    const todoId = this.planActionTodoIds[id];
    return typeof todoId === 'string' ? todoId as string : '';
  }
  supportsPlanPermissionPreview(): boolean {
    const client = this.client as Object as Record<string, Object> | undefined;
    if (!client) return false;
    const features = client['features'];
    if (Array.isArray(features)) return (features as string[]).includes('permissions.task-plan-preview');
    return false;
  }

  planHasDeferredTasks(id: string): boolean {
    const p = this.plan(id);
    if (Wire.text(p, 'state') !== 'started') return false;
    return Wire.rows(p, 'tasks').some((task: Record<string, Object>) =>
      task['permission_deferred'] === true && !Wire.text(task, 'todo_id').trim()
    );
  }

  planIsPendingStart(id: string): boolean {
    return this.planState(id) === 'open' || this.planHasDeferredTasks(id);
  }

  planPermissionPreview(id: string): Record<string, Object> {
    return this.planPermissionPreviews[id] || {};
  }

  planPermissionOverride(id: string, index: number): string {
    const map = this.planPermissionOverrides[id];
    return map ? (map[String(index)] || '') : '';
  }

  planPermissionTaskEdits(id: string): Record<string, Object>[] | undefined {
    const map = this.planPermissionOverrides[id];
    if (!map || !Object.keys(map).length) return undefined;
    const tasks = Wire.rows(this.plan(id), 'tasks');
    let hasEdit = false;
    const out: Record<string, Object>[] = tasks.map((_task: Record<string, Object>, index: number) => {
      const mode = map[String(index)];
      if (mode && mode.trim()) {
        hasEdit = true;
        const patch: Record<string, Object> = {};
        patch['permission'] = mode.trim();
        return patch;
      }
      return {} as Record<string, Object>;
    });
    return hasEdit ? out : undefined;
  }

  planOwnerConfirmedFor(id: string): Record<string, string> {
    return this.planOwnerConfirmed[id] || {};
  }

  setPlanOwnerConfirmed(id: string, index: number, revision: string): void {
    const next: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.planOwnerConfirmed)) {
      if (k !== id) next[k] = this.planOwnerConfirmed[k];
    }
    const row: Record<string, string> = {};
    const prior = this.planOwnerConfirmed[id] || {};
    const targetKey = String(index);
    for (const k of Object.keys(prior)) {
      if (k !== targetKey) row[k] = prior[k];
    }
    const cleanRev = (revision || '').trim();
    if (cleanRev) row[targetKey] = cleanRev;
    if (Object.keys(row).length > 0) next[id] = row;
    this.planOwnerConfirmed = next;
  }

  clearPlanOwnerConfirmed(id: string): void {
    const next: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.planOwnerConfirmed)) {
      if (k !== id) next[k] = this.planOwnerConfirmed[k];
    }
    this.planOwnerConfirmed = next;
  }

  private clearPlanPermissionOverrides(id: string): void {
    const nextOv: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.planPermissionOverrides)) {
      if (k !== id) nextOv[k] = this.planPermissionOverrides[k];
    }
    this.planPermissionOverrides = nextOv;
    this.clearPlanOwnerConfirmed(id);
  }

  setPlanPermissionOverride(id: string, index: number, mode: string): void {
    const next: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.planPermissionOverrides)) next[k] = this.planPermissionOverrides[k];
    const row: Record<string, string> = {};
    const prior = next[id] || {};
    const targetKey = String(index);
    for (const k of Object.keys(prior)) {
      if (k !== targetKey) row[k] = prior[k];
    }
    if (mode && mode.trim()) row[targetKey] = mode.trim();
    next[id] = row;
    this.planPermissionOverrides = next;
    this.setPlanOwnerConfirmed(id, index, '');
    this.planPermissionChanged = this.replaceBoolRecord(this.planPermissionChanged, id, false);
    if (this.supportsPlanPermissionPreview()) {
      void this.previewPlanPermissions(id, this.planPermissionTaskEdits(id));
    }
  }

  private replaceBoolRecord(source: Record<string, boolean>, key: string, value: boolean): Record<string, boolean> {
    const next: Record<string, boolean> = {};
    for (const k of Object.keys(source)) {
      if (k !== key) next[k] = source[k];
    }
    if (value) next[key] = true;
    return next;
  }

  async previewPlanPermissions(id: string, edits?: Record<string, Object>[]): Promise<boolean> {
    const run = this.generation, repository = this.repository;
    if (!repository || !this.current(run) || !this.supportsPlanPermissionPreview()) return false;
    const seq = (this.planPermissionSeq[id] || 0) + 1;
    this.planPermissionSeq[id] = seq;
    this.clearPlanOwnerConfirmed(id);
    const path = this.planActionPath(id, 'permission-preview');
    this.planPermissionLoading = this.replaceBoolRecord(this.planPermissionLoading, id, true);
    this.planPermissionErrors = this.replaceStringMap(this.planPermissionErrors, id, '');
    try {
      const body: Record<string, Object> = {};
      if (edits) body['tasks'] = edits;
      const response = await repository.call(path, 'POST', body);
      if (!this.current(run) || this.planPermissionSeq[id] !== seq) return false;
      const next: Record<string, Record<string, Object>> = {};
      for (const k of Object.keys(this.planPermissionPreviews)) next[k] = this.planPermissionPreviews[k];
      next[id] = response;
      this.planPermissionPreviews = next;
      if (edits === undefined) this.clearPlanPermissionOverrides(id);
      else this.clearPlanOwnerConfirmed(id);
      return true;
    } catch (_) {
      if (this.current(run) && this.planPermissionSeq[id] === seq) {
        this.clearPlanOwnerConfirmed(id);
        this.planPermissionErrors = this.replaceStringMap(this.planPermissionErrors, id, 'perm_preview_failed');
      }
      return false;
    } finally {
      if (this.generation === run && this.planPermissionSeq[id] === seq) {
        this.planPermissionLoading = this.replaceBoolRecord(this.planPermissionLoading, id, false);
      }
    }
  }

  private planAllowsWrites(): boolean { return !!this.client && this.client.canApprove(); }
  planCanStart(id: string): boolean {
    const path = this.planActionPath(id, 'start');
    return this.current(this.generation) && this.routeAdmitted() && this.planAllowsWrites() && this.planInScope(id,this.plan(id)) && this.planIsFresh(id) && this.planIsPendingStart(id) &&
      !hasId(this.busyKeys, 'plan:' + id) && !this.blocked(path);
  }
  planCanDismiss(id: string): boolean {
    const path = this.planActionPath(id, 'dismiss');
    return this.current(this.generation) && this.routeAdmitted() && this.planAllowsWrites() && this.planInScope(id,this.plan(id)) && this.planIsFresh(id) && this.planState(id) === 'open' &&
      !hasId(this.busyKeys, 'plan:' + id) && !this.blocked(path);
  }
  planCanEdit(id: string): boolean {
    const path = this.planActionPath(id, 'start');
    return this.current(this.generation) && this.routeAdmitted() && this.planAllowsWrites() && this.planInScope(id,this.plan(id)) && this.planState(id) === 'open' &&
      !hasId(this.busyKeys, 'plan:' + id) && !this.blocked(path);
  }
  planBusy(id: string): boolean { return hasId(this.busyKeys, 'plan:' + id); }
  rememberPlan(id: string): boolean { return hasId(this.rememberPlans, id); }
  toggleRememberPlan(id: string): void { this.rememberPlans = updated(this.rememberPlans, id, !this.rememberPlan(id)); }

  beginEditPlan(id: string): boolean {
    if (!this.planIsFresh(id) || this.planState(id) !== 'open' || !this.planCanStart(id)) return false;
    this.editingPlanId = id;
    this.editingPlanVersion = JSON.stringify(this.plan(id));
    this.editTasks = Wire.rows(this.plan(id), 'tasks').map((task: Record<string, Object>) => new PlanEditTask(task));
    this.editing = true;
    return true;
  }

  updateEditTask(index: number, key: string, value: string): void {
    if (!this.editing || index < 0 || index >= this.editTasks.length || !['title', 'prompt', 'machine', 'cwd', 'permission'].includes(key)) return;
    const current = this.editTasks[index];
    if (key === 'permission') {
      if (current.readonly) current.permission = 'plan';
      else if (this.supportsPlanPermissionPreview() && ['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions'].includes(value)) current.permission = value;
      else if (value === 'bypassPermissions') current.permission = value;
      else return;
    } else if (key === 'title') current.title = value;
    else if (key === 'prompt') current.prompt = value;
    else if (key === 'machine') current.machine = value;
    else if (key === 'cwd') current.cwd = value;
    this.editTasks = this.editTasks.slice();
  }

  private editPayload(): Record<string, Object>[] {
    const original = Wire.rows(this.plan(this.editingPlanId), 'tasks');
    return this.editTasks.map((edited: PlanEditTask, index: number) => {
      const before = original[index] || {};
      const patch: Record<string, Object> = {};
      ['title', 'prompt', 'machine', 'cwd'].forEach((key: string) => {
        const value = edited.value(key).trim();
        if (value && value !== Wire.text(before, key)) patch[key] = value;
      });
      if (!edited.readonly && edited.permission !== Wire.text(before, 'permission', 'default')) {
        if (this.supportsPlanPermissionPreview() || edited.permission === 'bypassPermissions') patch['permission'] = edited.permission;
      }
      return patch;
    });
  }

  cancelPlanEdit(): void { this.editing = false; this.editingPlanId = ''; this.editingPlanVersion = ''; this.editTasks = []; }

  async startEditedPlan(): Promise<boolean> {
    const id = this.editingPlanId;
    if (!id || this.editTasks.some((task: PlanEditTask) => !task.title.trim() || !task.prompt.trim() || !task.machine.trim() || !task.cwd.trim())) {
      this.error = 'required'; return false;
    }
    if (!this.supportsPlanPermissionPreview() && this.editTasks.some((task: PlanEditTask) => !task.readonly && task.permission !== 'bypassPermissions')) {
      this.error = 'assistant_feed_permission_required'; return false;
    }
    if (this.supportsPlanPermissionPreview()) {
      await this.previewPlanPermissions(id, this.editPayload());
      this.cancelPlanEdit();
      return true;
    }
    const started = await this.startPlan(id, this.rememberPlan(id), this.editPayload(), this.editingPlanVersion);
    if (started) this.cancelPlanEdit();
    return started;
  }

  async startPlan(
    id: string,
    remember: boolean = false,
    edits?: Record<string, Object>[],
    expectedVersion: string = '',
    permissions?: Record<string, Object>[],
    startReadyOnly: boolean = false,
    confirmUnverified?: number[]
  ): Promise<boolean> {
    const usePermissionStart = Array.isArray(permissions) && this.supportsPlanPermissionPreview();
    const run = this.generation, path = this.planActionPath(id, usePermissionStart ? 'permission-start' : 'start');
    const repository = this.repository;
    const route = this.routeSnapshot();
    if (!repository || !this.current(run) || !this.routeIsCurrent(route)) {
      if (this.blocked(path)) this.error = 'result_unknown';
      return false;
    }
    const displayedVersion = expectedVersion || JSON.stringify(this.plan(id));
    if (!displayedVersion || displayedVersion === '{}') {
      this.error = 'request_updated';
      this.setPlanActionError(id, this.error);
      return false;
    }
    await this.reconcilePlan(id, run);
    if (!this.current(run) || !this.routeIsCurrent(route)) return false;
    if (!this.planIsFresh(id)) { if (!this.error) this.error = 'failed'; return false; }
    const planVersion = JSON.stringify(this.plan(id));
    if (displayedVersion !== planVersion) {
      this.error = 'request_updated';
      this.setPlanActionError(id, this.error);
      return false;
    }
    if (!this.planCanStart(id)) {
      if (this.blocked(path)) this.error = 'result_unknown';
      else if (!this.planAllowsWrites()) this.error = 'permission_denied';
      if (this.error) this.setPlanActionError(id, this.error);
      return false;
    }
    const body = Wire.payload(['remember'], [remember]);
    if (edits) body['tasks'] = edits;
    if (usePermissionStart && permissions) {
      const confirmCheck = validateConfirmUnverifiedForStart(permissions, confirmUnverified, this.planOwnerConfirmedFor(id));
      if (!confirmCheck.valid) {
        this.error = 'request_updated';
        this.setPlanActionError(id, 'request_updated');
        return false;
      }
      body['permissions'] = permissions;
      if (startReadyOnly) body['start_ready_only'] = true;
      if (confirmCheck.indices.length > 0) body['confirm_unverified'] = confirmCheck.indices;
    }
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route) &&
      this.planAllowsWrites() && this.planInScope(id,this.plan(id)) && this.planIsPendingStart(id) && JSON.stringify(this.plan(id)) === planVersion;
    this.error = ''; this.setPlanActionError(id, ''); this.markBusy('plan:' + id, true);
    try {
      if (!admit()) {
        if (!this.planAllowsWrites()) { this.error = 'permission_denied'; this.setPlanActionError(id, this.error); }
        else if (this.current(run) && this.routeIsCurrent(route)) { this.error = 'request_updated'; this.setPlanActionError(id, this.error); }
        return false;
      }
      const response = await repository.call(path, 'POST', body, '', admit);
      if (!this.current(run)) return false;
      const started = Wire.object(response, 'plan');
      if (Wire.text(started, 'state') !== 'started' || !this.planInScope(id,started)) {
        this.markUncertain(path, true); this.error = 'result_unknown'; this.setPlanActionError(id, this.error);
        await this.reconcilePlan(id, run);
        await this.refresh();
        return false;
      }
      this.setPlan(id, started); this.markUncertain(path, false);
      this.clearPlanPermissionOverrides(id);
      this.planPermissionChanged = this.replaceBoolRecord(this.planPermissionChanged, id, false);
      await this.refresh();
      if (!this.current(run)) return false;
      return true;
    } catch (error) {
      if (!this.current(run)) return false;
      const data = error as Object as Record<string, Object>;
      if (data['code'] === 'permission_preview_changed') {
        this.clearPlanPermissionOverrides(id);
        this.planPermissionChanged = this.replaceBoolRecord(this.planPermissionChanged, id, true);
        this.error = 'perm_changed_notice';
        this.setPlanActionError(id, 'perm_changed_notice');
        await this.previewPlanPermissions(id);
        return false;
      }
      if (data['code'] === 'plan_overlap') {
        const userMessage = typeof data['userMessage'] === 'string' ? (data['userMessage'] as string).trim() : '';
        const todoId = typeof data['todoId'] === 'string' ? (data['todoId'] as string).trim() : '';
        this.error = 'plan_overlap';
        this.setPlanActionError(id, 'plan_overlap', userMessage, todoId);
        if (this.current(run)) await this.refreshTodos(run);
        return false;
      }
      this.error = this.errorKey(error as Error);
      this.setPlanActionError(id, this.error);
      if (this.error === 'result_unknown') {
        this.markUncertain(path, true);
        await this.reconcilePlan(id, run);
      } else if (this.error === 'request_updated' || this.error === 'unsupported') {
        await this.reconcilePlan(id, run);
      }
      if (this.current(run) && (this.error === 'result_unknown' || this.error === 'request_updated' || this.error === 'unsupported')) {
        // A competing device may have started the plan before this response was
        // lost or rejected. Read its linked Todos before presenting a retry path.
        await this.refreshTodos(run);
      }
      return false;
    } finally { if (this.generation === run) this.markBusy('plan:' + id, false); }
  }

  async dismissPlan(id: string, expectedVersion: string = ''): Promise<boolean> {
    const run = this.generation, path = this.planActionPath(id, 'dismiss'), repository = this.repository;
    const route = this.routeSnapshot();
    if (!repository || !this.current(run) || !this.routeIsCurrent(route)) {
      if (this.blocked(path)) this.error = 'result_unknown';
      return false;
    }
    const displayedVersion = expectedVersion || JSON.stringify(this.plan(id));
    if (!displayedVersion || displayedVersion === '{}') {
      this.error = 'request_updated';
      this.setPlanActionError(id, this.error);
      return false;
    }
    await this.reconcilePlan(id, run);
    if (!this.current(run) || !this.routeIsCurrent(route)) return false;
    if (!this.planIsFresh(id)) { if (!this.error) this.error = 'failed'; return false; }
    const planVersion = JSON.stringify(this.plan(id));
    if (displayedVersion !== planVersion) {
      this.error = 'request_updated';
      this.setPlanActionError(id, this.error);
      return false;
    }
    if (!this.planCanDismiss(id)) {
      if (this.blocked(path)) this.error = 'result_unknown';
      else if (!this.planAllowsWrites()) this.error = 'permission_denied';
      if (this.error) this.setPlanActionError(id, this.error);
      return false;
    }
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route) &&
      this.planAllowsWrites() && this.planInScope(id,this.plan(id)) && this.planState(id) === 'open' && JSON.stringify(this.plan(id)) === planVersion;
    this.error = ''; this.setPlanActionError(id, ''); this.markBusy('plan:' + id, true);
    try {
      if (!admit()) {
        if (!this.planAllowsWrites()) { this.error = 'permission_denied'; this.setPlanActionError(id, this.error); }
        else if (this.current(run) && this.routeIsCurrent(route)) { this.error = 'request_updated'; this.setPlanActionError(id, this.error); }
        return false;
      }
      const response = await repository.call(path, 'POST', Wire.payload([], []), '', admit);
      if (!this.current(run)) return false;
      const dismissed = Wire.object(response, 'plan');
      if (Wire.text(dismissed, 'state') !== 'dismissed' || !this.planInScope(id,dismissed)) {
        this.markUncertain(path, true); this.error = 'result_unknown'; this.setPlanActionError(id, this.error);
        await this.reconcilePlan(id, run); return false;
      }
      this.setPlan(id, dismissed); this.markUncertain(path, false);
      await this.refresh(); return this.current(run);
    } catch (error) {
      if (!this.current(run)) return false;
      this.error = this.errorKey(error as Error);
      this.setPlanActionError(id, this.error);
      if (this.error === 'result_unknown') this.markUncertain(path, true);
      if (this.error === 'result_unknown' || this.error === 'request_updated' || this.error === 'unsupported') await this.reconcilePlan(id, run);
      return false;
    } finally { if (this.generation === run) this.markBusy('plan:' + id, false); }
  }

  private async reconcilePlan(id: string, run: number): Promise<void> {
    this.freshPlanIds = updated(this.freshPlanIds, id, false);
    if (!this.current(run) || !this.repository || !this.routeAdmitted()) return;
    const repository = this.repository, original=this.plan(id), origin=Wire.text(original,'conversation');
    const fromAnother=!!origin && origin!==this.conversationId;
    const path = this.ownerPath('/api/v1/task-plans/' + segment(id));
    this.loadingPlanIds = updated(this.loadingPlanIds, id, true);
    try {
      const result = await repository.call(path);
      if (!this.current(run) || this.repository !== repository || !this.routeAdmitted()) return;
      const plan = Wire.object(result, 'plan');
      if (Wire.text(plan,'state')==='open' && ['started','dismissed'].includes(this.planState(id))) return;
      if (!this.planInScope(id,plan) || (fromAnother && Wire.text(this.plan(id),'conversation')!==origin)) {
        if (fromAnother) this.dropPlan(id);
        this.error = 'request_updated';
        this.setPlanActionError(id, this.error);
        return;
      }
      this.setPlan(id, plan);
      const state = Wire.text(plan, 'state');
      const actionPath = this.planActionPath(id, 'start');
      const dismissPath = this.planActionPath(id, 'dismiss');
      if (state === 'started' || state === 'dismissed' || state === 'open' && !this.client?.operationBlocked(actionPath) && !this.client?.operationBlocked(dismissPath)) {
        this.markUncertain(actionPath, false); this.markUncertain(dismissPath, false);
      }
    } catch (error) {
      if (this.current(run)) {
        this.error = this.errorKey(error as Error);
        if (fromAnother && (this.error==='unsupported' || this.error==='permission_denied')) this.dropPlan(id);
        this.setPlanActionError(id, this.error);
      }
      // Keep the feed snapshot readable, but do not admit writes from a failed current-plan read.
    } finally {
      if (this.generation === run) this.loadingPlanIds = updated(this.loadingPlanIds, id, false);
    }
  }

  async editPlan(id: string): Promise<boolean> {
    const run = this.generation, route = this.routeSnapshot();
    const permission = this.planAllowsWrites();
    if (!permission) {
      this.error = 'permission_denied';
      this.setPlanActionError(id, this.error);
      return false;
    }
    if (!await this.refreshPlan(id) || !this.current(run) || !this.routeIsCurrent(route)) return false;
    if (!this.planAllowsWrites()) {
      this.error = 'permission_denied';
      this.setPlanActionError(id, this.error);
      return false;
    }
    return this.beginEditPlan(id);
  }

  async refreshPlan(id: string): Promise<boolean> {
    if (!id || !this.current(this.generation)) return false;
    const run = this.generation;
    this.error = '';
    this.setPlanActionError(id, '');
    await this.reconcilePlan(id, run);
    return this.current(run) && this.planIsFresh(id);
  }

  /** Returns the same lead Agent order used by the task receipt on iOS. */
  receiptLeadAgent(todoId: string): Record<string, Object> {
    const todo = this.todo(todoId);
    let selected: Record<string, Object> = {};
    let bestPriority = Number.MAX_SAFE_INTEGER;
    let bestUpdated = 0;
    Wire.rows(todo, 'agents').filter((agent: Record<string, Object>) => !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at'))
      .forEach((agent: Record<string, Object>) => {
        const machineId = Wire.text(agent, 'machine_id'), sessionId = Wire.text(agent, 'session_id');
        if (!machineId || !sessionId) return;
        const listed = this.client?.sessions.find((candidate: ResourceRow) => candidate.manager === this.owner &&
          candidate.machine === machineId && (candidate.session || candidate.id) === sessionId);
        if (!listed) return;
        const data = listed.data();
        const state = listed.state || Wire.text(data, 'state', Wire.text(data, 'status'));
        if (!Wire.text(data, 'state') && !Wire.text(data, 'status') && listed.state) data['state'] = listed.state;
        const priority = state === 'needs_you' ? 0 : state === 'unread' ? 1 : state === 'working' ? 2 :
          ['waiting', 'starting', 'not_started'].includes(state) ? 3 : state === 'idle' ? 4 : state === 'unknown' ? 5 : 6;
        const parsedUpdated = Date.parse(Wire.text(data, 'updated_at', Wire.text(agent, 'updated_at')));
        const updatedAt = Number.isFinite(parsedUpdated) ? parsedUpdated : 0;
        if (priority < bestPriority || priority === bestPriority && updatedAt > bestUpdated) {
          bestPriority = priority;
          bestUpdated = updatedAt;
          selected = data;
        }
      });
    return selected;
  }

  private receiptForRecovery(receiptId: string, todoId: string): Record<string, Object> {
    if (!receiptId || !todoId) return {};
    const receipts = this.receiptsForTodo(todoId);
    const item = receipts?.byId.get(receiptId);
    if (!receipts || !item) return {};
    if (!this.receiptRecoveryResolution(item)) {
      const at = timestamp(Wire.text(item, 'at'));
      const latestOther = receipts.latestId === receiptId ? receipts.otherAt : receipts.latestAt;
      if (latestOther >= at) return {};
      if (Wire.rows(this.todo(todoId), 'agents').some((agent: Record<string, Object>) => !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at') && timestamp(Wire.text(agent, 'linked_at')) > at)) return {};
    }
    return item;
  }

  private receiptRecoveryResolution(item: Record<string, Object>): string {
    return Wire.text(Wire.object(item, 'body'), 'resolution');
  }

  private receiptRecoveryState(item: Record<string, Object>): string {
    return receiptWireState(item);
  }

  private receiptRecoverySnapshot(item: Record<string, Object>): string {
    return JSON.stringify({
      id: Wire.text(item, 'id'), kind: Wire.text(item, 'kind'), ref: Wire.text(item, 'ref'),
      conversation: Wire.text(item, 'conversation', this.conversationId), manager: Wire.text(item, 'manager', this.owner),
      state: this.receiptRecoveryState(item), resolution: this.receiptRecoveryResolution(item)
    });
  }

  private receiptPlanFailure(todo: Record<string, Object>): string {
    const planId = Wire.text(todo, 'plan_id');
    const plan = this.plan(planId);
    const todoId = Wire.text(todo, 'id');
    const task = Wire.rows(plan, 'tasks').find((candidate: Record<string, Object>) => Wire.text(candidate, 'todo_id') === todoId);
    return Wire.text(todo, 'start_error') || Wire.text(task || {}, 'error');
  }

  canRetryReceipt(receiptId: string, todoId: string, allowBusy: boolean = false): boolean {
    const item = this.receiptForRecovery(receiptId, todoId), todo = this.todo(todoId);
    const path = this.ownerPath('/api/v1/tasks/' + segment(todoId) + '/retry');
    return this.current(this.generation) && this.routeAdmitted() && this.planAllowsWrites() && !!todoId &&
      this.receiptRecoveryState(item) === 'failed' && Object.keys(todo).length > 0 &&
      Wire.text(todo, 'manager', this.owner) === this.owner && Wire.text(todo, 'origin') === this.conversationId &&
      !!Wire.text(todo, 'plan_id') && !!Wire.text(todo, 'done_at') && !!Wire.text(todo, 'start_error') &&
      (allowBusy || !hasId(this.busyKeys, 'todo:' + todoId)) && (allowBusy || !this.blocked(path));
  }

  canContinueReceipt(receiptId: string, todoId: string, allowBusy: boolean = false): boolean {
    const item = this.receiptForRecovery(receiptId, todoId), resolution = this.receiptRecoveryResolution(item), todo = this.todo(todoId);
    const path = this.ownerPath('/api/v1/tasks/' + segment(todoId) + '/retry');
    if (!this.current(this.generation) || !this.routeAdmitted() || !this.planAllowsWrites() || !todoId ||
      this.receiptRecoveryState(item) !== 'interrupted' || !['', 'pending'].includes(resolution) ||
      !Object.keys(todo).length || Wire.text(todo, 'manager', this.owner) !== this.owner ||
      Wire.text(todo, 'origin') !== this.conversationId || !Wire.text(todo, 'plan_id') || Wire.text(todo, 'done_at') ||
      !allowBusy && (hasId(this.busyKeys, 'todo:' + todoId) || this.blocked(path))) return false;
    const lead = this.receiptLeadAgent(todoId), state = Wire.text(lead, 'state', Wire.text(lead, 'status'));
    const error = Wire.text(lead, 'turn_error');
    if (!error || !['idle', 'unread'].includes(state)) return false;
    const work = Wire.object(lead, 'work');
    if (Wire.bool(work, 'deferred')) return false;
    const autoContinues = Wire.bool(lead, 'turn_error_resumes') ||
      Wire.text(work, 'phase') === 'blocked' && !!Wire.text(work, 'resets_at') && !!Wire.text(work, 'wake_at');
    const resetAtValue = Wire.text(lead, 'turn_error_resets_at') || Wire.text(work, 'resets_at');
    const resetAt = Date.parse(resetAtValue);
    const usageLimited = Wire.text(lead, 'turn_error_kind') === 'usage_limit' && !!error &&
      ['idle', 'unread'].includes(state) && (!Number.isFinite(resetAt) || Date.now() <= resetAt + 10 * 60 * 1000);
    // Match the receipt model: an automatic usage-limit continuation blocks a manual action only while the
    // limit is active. Expired limits are interrupted again; an unknown reset time remains limited.
    return !(usageLimited && autoContinues);
  }

  async retryReceipt(receiptId: string, todoId: string, action: string): Promise<boolean> {
    if (action !== 'retry' && action !== 'continue') return false;
    if (action === 'retry' ? !this.canRetryReceipt(receiptId, todoId) : !this.canContinueReceipt(receiptId, todoId)) return false;
    const run = this.generation, repository = this.repository;
    const route = this.routeSnapshot();
    if (!repository || !this.current(run) || !this.routeIsCurrent(route)) return false;
    const clickedReceipt = this.receiptForRecovery(receiptId, todoId);
    const clickedReceiptSnapshot = this.receiptRecoverySnapshot(clickedReceipt);
    this.error = '';
    // Re-read the clicked card from the authoritative feed before preparing its write. This makes the Hub's
    // resolution (especially `resumed`) part of the user's action even if the view was left open while it changed.
    const located = await this.locateItem(receiptId, 'receipt');
    if (!this.current(run) || this.repository !== repository || !this.routeIsCurrent(route)) return false;
    const freshReceipt = this.receiptForRecovery(receiptId, todoId);
    if (located !== 'found' || this.receiptRecoverySnapshot(freshReceipt) !== clickedReceiptSnapshot) {
      this.error = 'request_updated';
      return false;
    }
    if (!this.todosReady) {
      this.error = this.todoError || 'failed';
      return false;
    }
    if (action === 'retry' ? !this.canRetryReceipt(receiptId, todoId) : !this.canContinueReceipt(receiptId, todoId)) {
      this.error = 'request_updated';
      return false;
    }
    const path = this.ownerPath('/api/v1/tasks/' + segment(todoId) + '/retry');
    const todoSnapshot = JSON.stringify(this.todo(todoId));
    const receiptSnapshot = this.receiptRecoverySnapshot(freshReceipt);
    const resolution = this.receiptRecoveryResolution(freshReceipt);
    // Busy and the blocked journal row are expected while this write is being journaled. The initial gate above
    // checks for pre-existing rows; this callback checks the captured receipt and todo after journaling.
    const canRecover = (): boolean => action === 'retry' ? this.canRetryReceipt(receiptId, todoId, true) : this.canContinueReceipt(receiptId, todoId, true);
    const admit = (): boolean => {
      const currentReceipt = this.receiptForRecovery(receiptId, todoId);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) &&
        this.receiptRecoverySnapshot(currentReceipt) === receiptSnapshot && this.receiptRecoveryResolution(currentReceipt) === resolution &&
        JSON.stringify(this.todo(todoId)) === todoSnapshot && canRecover();
    };
    this.error = '';
    this.markBusy('todo:' + todoId, true);
    const conversation = this.conversationId, owner = this.owner;
    const acknowledged = (response: Record<string, Object>): boolean => {
      const todo = Wire.object(response, 'todo');
      return Wire.text(todo, 'id') === todoId && Wire.text(todo, 'origin') === conversation &&
        (!Wire.has(todo, 'manager') || typeof todo['manager'] === 'string' && todo['manager'] === owner);
    };
    try {
      if (!admit()) return false;
      const response = await repository.call(path, 'POST', Wire.payload([], []), '', admit, false, acknowledged);
      if (!this.current(run)) return false;
      if (!acknowledged(response)) {
        this.markUncertain(path, true);
        await this.locateItem(receiptId, 'receipt');
        if (this.current(run)) this.error = 'result_unknown';
        return false;
      }
      this.markUncertain(path, false);
      await this.refresh();
      return this.current(run);
    } catch (error) {
      if (!this.current(run)) return false;
      this.error = this.errorKey(error as Error);
      if (this.error === 'result_unknown') {
        this.markUncertain(path, true);
        await this.locateItem(receiptId, 'receipt');
        if (this.current(run)) this.error = 'result_unknown';
      }
      if (this.error === 'request_updated' || this.error === 'unsupported') await this.refreshTodos(run);
      return false;
    } finally {
      if (this.generation === run) this.markBusy('todo:' + todoId, false);
    }
  }

  setMessageDraft(id: string, value: string): void {
    const next: Record<string, Object> = {};
    Object.keys(this.messageDrafts).forEach((key: string) => next[key] = this.messageDrafts[key]);
    next[id] = value; this.messageDrafts = next;
  }
  messageDraft(item: Record<string, Object>): string {
    const id = Wire.text(item, 'id');
    const custom = this.messageDrafts[id];
    return typeof custom === 'string' ? custom as string : Wire.text(Wire.object(item, 'body'), 'draft');
  }
  setMessageMentions(id: string, mentions: readonly RawMentionInput[]): void {
    const next: Record<string, Object> = {};
    Object.keys(this.messageMentionsMap).forEach((key: string) => next[key] = this.messageMentionsMap[key]);
    next[id] = sanitizeOutboundMentions(mentions);
    this.messageMentionsMap = next;
  }
  messageMentions(item: Record<string, Object>): OutboundMention[] {
    const id = Wire.text(item, 'id');
    if (Wire.has(this.messageMentionsMap, id) && Array.isArray(this.messageMentionsMap[id])) {
      return this.messageMentionsMap[id] as OutboundMention[];
    }
    return parseOutboundMentions(Wire.object(item, 'body')['mentions']);
  }
  private messageSenderEligible(item: Record<string, Object>): boolean {
    if (Wire.text(item, 'kind') !== 'message') return false;
    if (!Wire.text(item, 'ref') || this.messageState(item) !== 'open') return false;
    return isEligibleSenderSource(Wire.text(Wire.object(item, 'body'), 'source'));
  }
  private messageSenderCacheKey(item: Record<string, Object>): string {
    return OutboundSendersCache.inboxKey(this.scopeKey, this.owner, Wire.text(item, 'ref'));
  }
  private refreshExpiredMessageSenders(): void {
    for (const item of this.items) {
      if (!this.messageSenderEligible(item)) continue;
      const key = this.messageSenderCacheKey(item);
      if (this.sendersCache.peek(key) === null) {
        void this.loadMessageSenders(item, false);
      }
    }
  }
  messageSenderState(item: Record<string, Object>): OutboundSenderState {
    if (!this.messageSenderEligible(item)) return resolveOutboundSenderState([], '', '', false, '', false);
    const _rev = this.messageSendersRevision;
    void _rev;
    const key = this.messageSenderCacheKey(item);
    const id = Wire.text(item, 'id');
    const rawChoice = this.messageSenderChoices[id];
    const explicit = typeof rawChoice === 'string' ? rawChoice as string : '';
    const loading = hasId(this.messageSendersLoading, key);
    const cached = this.sendersCache.peek(key);
    if (cached !== null) {
      return resolveOutboundSenderState(cached.options, cached.defaultSender, explicit, loading, key, false);
    }
    // Preserve the last resolved display snapshot (200 with options, 200 empty, or 404/405 fail-open)
    // so editing a draft past the 30s cache TTL never deadlocks the card in an unrequested loading state.
    if (Wire.has(this.messageSenders, key)) {
      const snap = this.messageSenders[key] as OutboundSendersSnapshot;
      return resolveOutboundSenderState(snap.options, snap.defaultSender, explicit, loading, key, false);
    }
    if (hasId(this.messageSendersFailed, key) && !loading) {
      return resolveOutboundSenderState([], '', '', false, key, true);
    }
    // Never-loaded eligible card: treat as loading on frame 1 so blind send is impossible.
    return resolveOutboundSenderState([], '', '', true, key, false);
  }
  selectMessageSender(id: string, senderKey: string): void {
    const item = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
    if (!item) return;
    const state = this.messageSenderState(item);
    const picked = pickAvailableSenderKey(state.options, senderKey);
    if (!picked) return;
    const next: Record<string, Object> = {};
    Object.keys(this.messageSenderChoices).forEach((k: string) => next[k] = this.messageSenderChoices[k]);
    next[id] = picked;
    this.messageSenderChoices = next;
  }
  private setDisplayMessageSenderSnapshot(key: string, snapshot: OutboundSendersSnapshot | undefined): void {
    const next: Record<string, Object> = {};
    Object.keys(this.messageSenders).forEach((k: string) => {
      if (k !== key) next[k] = this.messageSenders[k];
    });
    if (snapshot !== undefined) next[key] = snapshot;
    this.messageSenders = next;
  }
  private clearDisplayMessageSendersByPrefix(prefix: string): void {
    const next: Record<string, Object> = {};
    let changed = false;
    Object.keys(this.messageSenders).forEach((k: string) => {
      if (k.startsWith(prefix)) changed = true;
      else next[k] = this.messageSenders[k];
    });
    if (changed) {
      this.messageSenders = next;
      this.messageSendersRevision++;
    }
  }
  async loadMessageSenders(item: Record<string, Object>, force: boolean = false): Promise<OutboundSenderState> {
    if (!this.messageSenderEligible(item)) return resolveOutboundSenderState([], '', '', false, '', false);
    const run = this.generation;
    const repository = this.repository;
    if (!repository || !this.current(run)) return this.messageSenderState(item);
    const ref = Wire.text(item, 'ref');
    const key = this.messageSenderCacheKey(item);
    if (!force) {
      const hit = this.sendersCache.peek(key);
      if (hit !== null) {
        this.setDisplayMessageSenderSnapshot(key, hit);
        this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
        this.messageSendersRevision++;
        return this.messageSenderState(item);
      }
    }
    const path = buildInboxSendersPath(ref, this.owner);
    this.messageSendersLoading = updated(this.messageSendersLoading, key, true);
    this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
    const isUnsupported = (error: Object): boolean => {
      const rec = error as Record<string, Object>;
      const status = typeof rec['status'] === 'number' ? rec['status'] as number : 0;
      return status === 404 || status === 405;
    };
    try {
      const loaded = await this.sendersCache.load(
        key,
        (): Promise<Record<string, Object>> => repository.call(path),
        isUnsupported,
        force
      );
      if (!this.current(run)) return this.messageSenderState(item);
      const snapshot = loaded === null ? EMPTY_SENDERS_SNAPSHOT : loaded;
      this.setDisplayMessageSenderSnapshot(key, snapshot);
      this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
      const id = Wire.text(item, 'id');
      const existingChoice = typeof this.messageSenderChoices[id] === 'string' ? this.messageSenderChoices[id] as string : '';
      if (existingChoice && !pickAvailableSenderKey(snapshot.options, existingChoice)) {
        const nextChoices: Record<string, Object> = {};
        Object.keys(this.messageSenderChoices).filter((k: string) => k !== id)
          .forEach((k: string) => nextChoices[k] = this.messageSenderChoices[k]);
        this.messageSenderChoices = nextChoices;
      }
      this.messageSendersRevision++;
    } catch (_) {
      // Transient 5xx/network failure retains any prior resolved display snapshot; cold failures expose retry state.
      if (this.current(run)) {
        if (!Wire.has(this.messageSenders, key)) {
          this.messageSendersFailed = updated(this.messageSendersFailed, key, true);
        } else {
          this.messageSendersFailed = updated(this.messageSendersFailed, key, false);
        }
        this.messageSendersRevision++;
      }
    } finally {
      if (this.generation === run) {
        this.messageSendersLoading = updated(this.messageSendersLoading, key, false);
      }
    }
    return this.messageSenderState(item);
  }
  messageState(item: Record<string, Object>): string {
    const body = Wire.object(item, 'body');
    if (Wire.text(body, 'sent_at')) return 'sent';
    if (Wire.text(body, 'filed_at')) return 'filed';
    if (Wire.text(body, 'dismissed_at')) return 'dismissed';
    if (hasId(this.pendingMessageIds, Wire.text(item, 'id'))) return 'pending';
    return 'open';
  }
  messageCanSend(item: Record<string, Object>): boolean {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body'), ref = Wire.text(item, 'ref');
    const path = this.ownerPath('/api/v1/inbox/' + segment(ref) + '/reply');
    const draft = this.messageDraft(item);
    const senderAllowed = !this.messageSenderEligible(item) || this.messageSenderState(item).canSend;
    return this.current(this.generation) && Wire.text(item, 'kind') === 'message' && !!id && !!ref &&
      this.messageState(item) === 'open' && draft.trim().length > 0 && !draftPlaceholder(draft) && senderAllowed &&
      !this.blocked(path) && !hasId(this.busyKeys, 'message:' + id) &&
      Wire.has(body, 'draft');
  }
  async sendMessage(id: string, text: string): Promise<boolean> {
    const run = this.generation, item = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
    if (!item || !this.messageCanSend(item) || text !== this.messageDraft(item)) return false;
    const eligibleSender = this.messageSenderEligible(item);
    let senderState = eligibleSender ? this.messageSenderState(item) : resolveOutboundSenderState([], '', '', false, '', false);
    if (eligibleSender && (senderState.loading || !senderState.canSend)) {
      this.error = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
      return false;
    }
    if (eligibleSender && this.sendersCache.peek(this.messageSenderCacheKey(item)) === null) {
      const priorKey = senderState.effectiveKey;
      senderState = await this.loadMessageSenders(item, false);
      if (!this.current(run)) return false;
      if (senderState.loading || !senderState.canSend) {
        this.error = senderState.loading ? 'outbound_sender_loading' : senderState.loadFailed ? 'outbound_sender_load_failed' : 'invalid_sender_selection';
        return false;
      }
      if (priorKey && senderState.effectiveKey !== priorKey) {
        this.error = 'outbound_error_sender_changed';
        return false;
      }
    }
    const ref = Wire.text(item, 'ref');
    const path = '/api/v1/inbox/' + segment(ref) + '/reply' + (this.owner ? '?manager=' + segment(this.owner) : '');
    if (this.blocked(path)) { this.error = 'result_unknown'; return false; }
    const repository = this.repository;
    if (!repository || !this.current(run)) return false;
    const route = this.routeSnapshot();
    const clientId = this.uncertainMessageClientIds.get(id) || makeMessageClientId(++this.messageClientIdSeq);
    const mentions = this.messageMentions(item);
    const body: Record<string, Object> = Wire.payload(['text', 'card', 'client_id'], [text, id, clientId]);
    if (senderState.effectiveKey) body['selected_sender'] = senderState.effectiveKey;
    if (mentions.length > 0) {
      const wireMentions: Record<string, Object>[] = [];
      for (let i = 0; i < mentions.length; i++) {
        const entry: Record<string, Object> = {};
        entry['ref'] = mentions[i].ref;
        entry['name'] = mentions[i].name;
        wireMentions.push(entry);
      }
      body['mentions'] = wireMentions;
    }
    const admit = (): boolean => {
      const currentItem = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) && !!currentItem &&
        this.messageState(currentItem) === 'open' && this.messageDraft(currentItem) === text &&
        Wire.text(currentItem, 'ref') === ref;
    };
    this.markBusy('message:' + id, true); this.error = '';
    try {
      if (!admit()) return false;
      await repository.call(path, 'POST', body, clientId, admit);
      if (!this.current(run)) return false;
      this.uncertainMessageClientIds.delete(id);
      this.pendingMessageIds = updated(this.pendingMessageIds, id, true);
      await this.refresh();
      return this.current(run);
    } catch (error) {
      if (!this.current(run)) return false;
      const data = error as Object as Record<string, Object>;
      const rawBody = typeof data['rawBody'] === 'string' ? data['rawBody'] as string : '';
      const delivered = extractDeliveredState(rawBody);
      const status = typeof data['status'] === 'number' ? data['status'] as number : 0;
      const code = typeof data['code'] === 'string' ? data['code'] as string : '';
      const ambiguous = isDeliveredUnknown(rawBody, data['resultUnknown'] === true);
      if (ambiguous) {
        this.uncertainMessageClientIds.set(id, clientId);
        this.error = 'result_unknown';
        this.pendingMessageIds = updated(this.pendingMessageIds, id, true);
        return false;
      }
      this.error = this.errorKey(error as Error);
      if (eligibleSender && shouldInvalidateInboxSenders(code, delivered, status, !!senderState.effectiveKey)) {
        const prefix = OutboundSendersCache.inboxPrefix(this.scopeKey, this.owner, ref);
        this.sendersCache.invalidatePrefix(prefix);
        this.clearDisplayMessageSendersByPrefix(prefix);
        void this.loadMessageSenders(item, true);
      }
      return false;
    } finally { if (this.generation === run) this.markBusy('message:' + id, false); }
  }

  messageCanDismiss(item: Record<string, Object>): boolean {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body');
    const path = this.ownerPath('/api/v1/assistant/feed/' + segment(id) + '/dismiss');
    return this.current(this.generation) && Wire.text(item, 'kind') === 'message' && this.messageState(item) === 'open' &&
      !!Wire.text(body, 'draft') && !this.blocked(path) && !hasId(this.busyKeys, 'message:' + id);
  }
  async dismissMessage(id: string): Promise<boolean> {
    const run = this.generation, item = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
    if (!item || !this.messageCanDismiss(item) || !this.repository) return false;
    const repository = this.repository, route = this.routeSnapshot();
    const path = '/api/v1/assistant/feed/' + segment(id) + '/dismiss' + (this.owner ? '?manager=' + segment(this.owner) : '');
    const draft = Wire.text(Wire.object(item, 'body'), 'draft');
    const admit = (): boolean => {
      const currentItem = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) && !!currentItem &&
        this.messageState(currentItem) === 'open' && Wire.text(Wire.object(currentItem, 'body'), 'draft') === draft;
    };
    this.markBusy('message:' + id, true); this.error = '';
    try {
      if (!admit()) return false;
      const response = await repository.call(path, 'POST', Wire.payload(['draft'], [draft]), '', admit);
      if (!this.current(run)) return false;
      const updated = Wire.object(response, 'item');
      if (Wire.text(updated, 'id') !== id || Wire.text(updated, 'conversation') !== this.conversationId) { this.error = 'request_updated'; return false; }
      this.mergeItems([updated]); return true;
    } catch (error) {
      if (this.current(run)) {
        this.error = this.errorKey(error as Error);
        if (this.error === 'result_unknown') this.pendingMessageIds = updated(this.pendingMessageIds, id, true);
      }
      return false;
    }
    finally { if (this.generation === run) this.markBusy('message:' + id, false); }
  }
  messageCanUndo(item: Record<string, Object>): boolean {
    const id = Wire.text(item, 'id'), body = Wire.object(item, 'body'), token = Wire.text(body, 'dismissal_id');
    const path = this.ownerPath('/api/v1/assistant/feed/' + segment(id) + '/undo-dismiss');
    return this.current(this.generation) && Wire.text(item, 'kind') === 'message' && !!token && this.messageState(item) === 'dismissed' &&
      !this.blocked(path) && !hasId(this.busyKeys, 'message:' + id);
  }
  async undoDismissMessage(id: string): Promise<boolean> {
    const run = this.generation, item = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
    if (!item || !this.messageCanUndo(item) || !this.repository) return false;
    const repository = this.repository, route = this.routeSnapshot();
    const token = Wire.text(Wire.object(item, 'body'), 'dismissal_id');
    const path = '/api/v1/assistant/feed/' + segment(id) + '/undo-dismiss' + (this.owner ? '?manager=' + segment(this.owner) : '');
    const admit = (): boolean => {
      const currentItem = this.items.find((value: Record<string, Object>) => Wire.text(value, 'id') === id);
      return this.current(run) && this.repository === repository && this.routeIsCurrent(route) && !!currentItem &&
        this.messageState(currentItem) === 'dismissed' && Wire.text(Wire.object(currentItem, 'body'), 'dismissal_id') === token;
    };
    this.markBusy('message:' + id, true); this.error = '';
    try {
      if (!admit()) return false;
      const response = await repository.call(path, 'POST', Wire.payload(['dismissal_id'], [token]), '', admit);
      if (!this.current(run)) return false;
      const updated = Wire.object(response, 'item');
      if (Wire.text(updated, 'id') !== id || Wire.text(updated, 'conversation') !== this.conversationId) { this.error = 'request_updated'; return false; }
      this.mergeItems([updated]); return true;
    } catch (error) { if (this.current(run)) this.error = this.errorKey(error as Error); return false; }
    finally { if (this.generation === run) this.markBusy('message:' + id, false); }
  }

  private itemById(id: string): Record<string, Object> | undefined {
    return this.itemsByIdCache.get(this.items, id, (row: Record<string, Object>): string => Wire.text(row, 'id'));
  }

  private directoryTodoById(id: string): Record<string, Object> | undefined {
    return this.dirTodosByIdCache.get(this.directoryTodos, id, (row: Record<string, Object>): string => Wire.text(row, 'id'));
  }

  private receiptsForTodo(todoId: string): TodoReceipts | undefined {
    let byTodo = this.receiptsByTodoCache.get(this.items);
    if (!byTodo) {
      byTodo = new Map<string, TodoReceipts>();
      for (const item of this.items) {
        if (Wire.text(item, 'kind') !== 'receipt') continue;
        const ref = Wire.text(item, 'ref'), id = Wire.text(item, 'id');
        if (!ref) continue;
        const at = timestamp(Wire.text(item, 'at'));
        let group = byTodo.get(ref);
        if (!group) {
          group = { byId: new Map<string, Record<string, Object>>(), latestId: id, latestAt: at, otherAt: -Infinity };
          byTodo.set(ref, group);
        } else if (group.latestId === id) {
          group.latestAt = Math.max(group.latestAt, at);
        } else if (at > group.latestAt) {
          group.otherAt = group.latestAt;
          group.latestId = id;
          group.latestAt = at;
        } else {
          group.otherAt = Math.max(group.otherAt, at);
        }
        // The clicked row is the first matching receipt in scope. Recency compares distinct receipt IDs.
        if (!group.byId.has(id) && Wire.text(item, 'conversation', this.conversationId) === this.conversationId &&
          Wire.text(item, 'manager', this.owner) === this.owner) group.byId.set(id, item);
      }
      this.receiptsByTodoCache.set(this.items, byTodo);
    }
    return byTodo.get(todoId);
  }

  todo(todoId: string): Record<string, Object> {
    return this.todosByIdCache.get(this.todos, todoId, (value: Record<string, Object>): string => Wire.text(value, 'id')) || {};
  }
  taskCardsForConversation(): Record<string, Object>[] {
    const rows: Record<string, Object>[] = [];
    const seen = new Set<string>();
    this.taskCards.forEach((card: Record<string, Object>) => {
      const id = Wire.text(card, 'todo_id');
      if (id && !seen.has(id) && Object.keys(this.todo(id)).length) { rows.push(card); seen.add(id); }
    });
    // Legacy servers may omit task_cards; feed refs and started plan todo ids still identify real tasks.
    this.items.forEach((item: Record<string, Object>) => {
      const kind = Wire.text(item, 'kind');
      if (kind === 'task' || kind === 'receipt' || kind === 'report' || kind === 'review') {
        const id = Wire.text(item, 'ref');
        if (id && !seen.has(id) && Object.keys(this.todo(id)).length) {
          rows.push(Wire.payload(['id', 'todo_id', 'state'], ['todo:' + id, id, 'unknown'])); seen.add(id);
        }
      }
    });
    Object.keys(this.plans).forEach((planId: string) => {
      const plan = Wire.record(this.plans[planId]);
      Wire.rows(plan, 'tasks').forEach((task: Record<string, Object>, index: number) => {
        const id = Wire.text(task, 'todo_id');
        if (id && !seen.has(id) && Object.keys(this.todo(id)).length) {
          rows.push(Wire.payload(['id', 'plan_id', 'index', 'todo_id', 'at', 'updated_at', 'state'],
            ['plan:' + planId + ':' + String(index), planId, index, id, Wire.text(plan, 'created_at'), Wire.text(plan, 'updated_at'), 'unknown']));
          seen.add(id);
        }
      });
    });
    // A task remains in its supervising conversation after its original feed entry is paged out.
    this.todos.forEach((todo:Record<string,Object>) => {
      const id=Wire.text(todo,'id');
      if (id && !seen.has(id) && Wire.text(todo,'origin')===this.conversationId && Wire.text(todo,'manager',this.owner)===this.owner) {
        rows.push(Wire.payload(['id','todo_id','state','at'],['todo:'+id,id,'unknown',Wire.text(todo,'created_at')]));
        seen.add(id);
      }
    });
    return rows.sort((left: Record<string, Object>, right: Record<string, Object>) => timestamp(Wire.text(left, 'at')) - timestamp(Wire.text(right, 'at')));
  }

  pinnedTopView(): Record<string, Object> | undefined {
    let picked: Record<string, Object> | undefined = undefined;
    let pickedVersion = -1;
    let pickedCreated = -1;
    let pickedId = '';
    const blocked = this.viewBlocksSetCache.forArray(this.viewBlocks);
    for (const key of Object.keys(this.views)) {
      if (blocked.has(key)) continue;
      const rec = Wire.record(this.views[key]);
      if (Wire.text(rec, 'pin') !== 'top') continue;
      const conv = Wire.text(rec, 'conversation');
      if (conv && this.conversationId && conv !== this.conversationId) continue;
      const version = Wire.number(rec, 'version');
      const created = parseCreatedAtStamp(rec['created_at'] ?? Wire.object(rec, 'view')['created_at']);
      const id = Wire.text(rec, 'id', key);
      if (!picked ||
        version > pickedVersion ||
        (version === pickedVersion && (created > pickedCreated || (created === pickedCreated && id >= pickedId)))) {
        picked = rec;
        pickedVersion = version;
        pickedCreated = created;
        pickedId = id;
      }
    }
    return picked;
  }

  requestSummaryTray(conversationId: string = this.conversationId): void {
    const conv = (conversationId || this.conversationId || '').trim();
    if (!conv) return;
    this.summaryTrayRequestConversation = conv;
    this.summaryTrayRequestSeq += 1;
  }

  async markPinnedCardOpened(viewKey: string, clientMsgId: string = ''): Promise<void> {
    const run = this.generation;
    const key = (viewKey || '').trim();
    if (!key || !this.conversationId || !this.current(run) || !this.repository) return;
    const existing = Wire.record(this.views[key]);
    const body = Wire.object(existing, 'view');
    const needsLook = Wire.bool(existing, 'needs_look') || Wire.bool(body, 'needs_look');
    if (!needsLook) return;
    const repository = this.repository, route = this.routeSnapshot();
    const path = '/api/v1/assistant/conversations/' + segment(this.conversationId) + '/views/' + segment(key) +
      '/actions' + (this.owner ? '?manager=' + segment(this.owner) : '');
    const msgId = (clientMsgId || '').trim() || generateClientUuidV4();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);
    try {
      await repository.call(path, 'POST', Wire.payload(['action', 'client_msg_id'], ['opened', msgId]), '', admit);
    } catch (_) {}
  }

  openTodo(id: string): ResourceRow | undefined {
    if (!this.current(this.generation)) return undefined;
    const owned = this.todo(id);
    const todo = Object.keys(owned).length
      ? owned
      : (this.directoryTodos.find((value: Record<string, Object>) => Wire.text(value, 'id') === id) || {});
    if (!Object.keys(todo).length || Wire.text(todo, 'manager', this.owner) !== this.owner) return undefined;
    const originMatches = Wire.text(todo, 'origin') === this.conversationId;
    const supervisor = Wire.text(Wire.object(todo, 'supervision'), 'supervisor');
    const supervisedMatch = Wire.bool(todo, 'supervised') === true && (!supervisor || supervisor === this.conversationId);
    const supervisorMatches = supervisor === this.conversationId;
    if (!originMatches && !supervisedMatch && !supervisorMatches) return undefined;
    const row = ResourceRow.from(todo, 'todo'); row.manager = this.owner; return row;
  }

  /**
   * Opens a covering/superseding task referenced by `covered_by` or `view.line.args.todo_id` (`#25898`).
   * Looks up loaded todos first and falls back to explicit title metadata only when `id` is verified non-empty.
   */
  openCoveringTodo(id: string, fallbackTitle: string = ''): ResourceRow | undefined {
    const cleanId = (id || '').trim();
    if (!cleanId || !this.current(this.generation)) return undefined;
    const direct = this.openTodo(cleanId);
    if (direct) return direct;
    const owned = this.todo(cleanId);
    const found = Object.keys(owned).length
      ? owned
      : (this.directoryTodos.find((value: Record<string, Object>) => Wire.text(value, 'id') === cleanId) || {});
    if (Object.keys(found).length > 0 && Wire.text(found, 'manager', this.owner) === this.owner) {
      const row = ResourceRow.from(found, 'todo');
      row.manager = this.owner;
      return row;
    }
    if (!fallbackTitle.trim()) return undefined;
    const row = new ResourceRow(cleanId, fallbackTitle.trim(), 'todo');
    row.manager = this.owner;
    return row;
  }

  /** Authenticated fetch for sanitized visual-evidence decision images (`#24067`, `#34591`). */
  async fetchDecisionVisualImageResult(todoId: string, imageUrl: string): Promise<DecisionImageFetchResult> {
    const run = this.generation;
    const cleanId = (todoId || '').trim();
    const path = (imageUrl || '').trim();
    // The server now emits /api/v1/tasks/{id}/images/decision- URLs (task_read_detail.go) while
    // older payloads still use /api/v1/todos/{id}/images/decision-; accept both (#34278).
    const expectedPrefixes: string[] = cleanId
      ? [
          '/api/v1/todos/' + segment(cleanId) + '/images/decision-',
          '/api/v1/tasks/' + segment(cleanId) + '/images/decision-'
        ]
      : [];
    let matchedPrefix = '';
    let suffix = '';
    for (const prefix of expectedPrefixes) {
      if (path.startsWith(prefix)) { matchedPrefix = prefix; suffix = path.slice(prefix.length); break; }
    }
    if (!matchedPrefix || !/^[-0-9T:.Z]+$/.test(suffix)) {
      return { status: 400, permanent: true };
    }
    if (!this.current(run) || !this.repository) {
      return { status: 0, permanent: false };
    }
    const repository = this.repository;
    const routeSnapshot = this.routeSnapshot();
    const route = this.ownerPath(path);
    try {
      const response = await repository.transport.requestBytes(route);
      if (!this.current(run) || this.repository !== repository || !this.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      return { bytes: response.data, status: 200, permanent: false };
    } catch (err) {
      if (!this.current(run) || this.repository !== repository || !this.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      const status = err && typeof err === 'object' ? Wire.number(err as Object as Record<string, Object>, 'status', 0) : 0;
      return { status, permanent: isPermanentDecisionEvidenceStatus(status) };
    }
  }

  async fetchDecisionVisualImageBytes(todoId: string, imageUrl: string): Promise<ArrayBuffer | undefined> {
    const res = await this.fetchDecisionVisualImageResult(todoId, imageUrl);
    return res.bytes;
  }

  /** Authenticated eager download for inline decision-prose image refs (`#22425`, `#34591`). */
  async fetchDecisionMachineImageResult(machineId: string, filePath: string, cwd: string = '~'): Promise<DecisionImageFetchResult> {
    const run = this.generation;
    const mid = (machineId || '').trim();
    const cleanPath = (filePath || '').trim();
    if (!mid || !cleanPath) return { status: 400, permanent: true };
    if (!this.current(run) || !this.repository) return { status: 0, permanent: false };
    const repository = this.repository;
    const routeSnapshot = this.routeSnapshot();
    const route = '/api/v1/machines/' + segment(mid) + '/file/download?path=' + segment(cleanPath) + '&cwd=' + segment(cwd || '~');
    try {
      const response = await repository.transport.requestBytes(route);
      if (!this.current(run) || this.repository !== repository || !this.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      return { bytes: response.data, status: 200, permanent: false };
    } catch (err) {
      if (!this.current(run) || this.repository !== repository || !this.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      const status = err && typeof err === 'object' ? Wire.number(err as Object as Record<string, Object>, 'status', 0) : 0;
      return { status, permanent: isPermanentDecisionEvidenceStatus(status) };
    }
  }

  async fetchDecisionMachineImageBytes(machineId: string, filePath: string, cwd: string = '~'): Promise<ArrayBuffer | undefined> {
    const res = await this.fetchDecisionMachineImageResult(machineId, filePath, cwd);
    return res.bytes;
  }

  openAgent(todoId: string, agent: Record<string, Object>): ResourceRow | undefined {
    if (!this.current(this.generation) || Wire.text(this.todo(todoId), 'origin') !== this.conversationId) return undefined;
    const machine = Wire.text(agent, 'machine_id'), session = Wire.text(agent, 'session_id');
    if (!machine || !session) return undefined;
    const listed = this.client?.sessions.find((row: ResourceRow) => row.manager === this.owner && row.machine === machine && (row.session || row.id) === session);
    if (listed) return listed;
    const row = new ResourceRow(session, Wire.text(agent, 'title', Wire.text(agent, 'agent', session)), 'session');
    row.machine = machine; row.session = session; row.manager = this.owner; row.path = Wire.text(agent, 'cwd');
    row.raw = JSON.stringify(agent); return row;
  }

  private replaceStringMap(entries: Record<string, string>, key: string, value: string): Record<string, string> {
    const next: Record<string, string> = {};
    Object.keys(entries).forEach((other: string) => {
      if (other !== key) next[other] = entries[other];
    });
    if (value) next[key] = value;
    return next;
  }

  private replaceBlockerMap(
    entries: Record<string, DecisionBlockerState>,
    key: string,
    value?: DecisionBlockerState
  ): Record<string, DecisionBlockerState> {
    const next: Record<string, DecisionBlockerState> = {};
    Object.keys(entries).forEach((other: string) => {
      if (other !== key) next[other] = entries[other];
    });
    if (value) next[key] = value;
    return next;
  }

  private parseErrorDetails(error: Object): Record<string, Object> {
    const rec = error as Record<string, Object>;
    const rawMsg = typeof rec['message'] === 'string' ? (rec['message'] as string) : '';
    const rawBody = typeof rec['rawBody'] === 'string'
      ? (rec['rawBody'] as string)
      : (rawMsg.trim().startsWith('{') ? rawMsg : '');
    const emptyRec: Record<string, Object> = {};
    const parsed: Record<string, Object> = rawBody ? Wire.parse(rawBody) : emptyRec;
    const status = typeof rec['status'] === 'number' ? (rec['status'] as number) : Wire.number(parsed, 'status');
    const code = typeof rec['code'] === 'string' ? (rec['code'] as string) : Wire.text(parsed, 'code');
    const message = (rawMsg && !rawMsg.trim().startsWith('{')) ? rawMsg : Wire.text(parsed, 'message');
    const recorded = typeof rec['recorded'] === 'boolean' ? (rec['recorded'] as boolean) : Wire.bool(parsed, 'recorded');
    const delivered = typeof rec['delivered'] === 'string' ? (rec['delivered'] as string) : Wire.text(parsed, 'delivered');
    return Wire.payload(
      ['status', 'code', 'message', 'recorded', 'delivered', 'dialog', 'machine_id', 'session_id'],
      [
        status,
        code,
        message,
        recorded,
        delivered,
        Wire.text(parsed, 'dialog'),
        Wire.text(parsed, 'machine_id'),
        Wire.text(parsed, 'session_id')
      ]
    );
  }

  decisionRoundKey(todoId: string, askedAt: string): string {
    return (todoId || '').trim() + '@' + (askedAt || '').trim();
  }

  isDecisionPutAside(todoId: string, askedAt: string): boolean {
    const key = this.decisionRoundKey(todoId, askedAt);
    return this.laterPutAsideKeys.includes(key) || this.laterPutAsideKeys.includes((todoId || '').trim());
  }

  putDecisionAsideLater(todoId: string, askedAt: string): void {
    const key = this.decisionRoundKey(todoId, askedAt);
    if (!this.laterPutAsideKeys.includes(key)) {
      this.laterPutAsideKeys = this.laterPutAsideKeys.concat([key]);
    }
  }

  restoreDecisionAsideLater(todoId: string, askedAt: string): void {
    const key = this.decisionRoundKey(todoId, askedAt);
    const id = (todoId || '').trim();
    this.laterPutAsideKeys = this.laterPutAsideKeys.filter((item: string) => item !== key && item !== id);
  }

  isWriteBackAside(itemId: string): boolean {
    return !!itemId && this.writeBackLaterIds.includes(itemId);
  }

  putWriteBackAsideLater(itemId: string): void {
    if (itemId && !this.writeBackLaterIds.includes(itemId)) {
      this.writeBackLaterIds = this.writeBackLaterIds.concat([itemId]);
    }
  }

  restoreWriteBackAsideLater(itemId: string): void {
    this.writeBackLaterIds = this.writeBackLaterIds.filter((id: string) => id !== itemId);
  }

  decisionOutcome(key: string): string {
    return this.decisionOutcomes[key] || '';
  }

  decisionError(key: string): string {
    return this.decisionErrors[key] || '';
  }

  decisionBlocker(key: string): DecisionBlockerState | undefined {
    return this.decisionBlockers[key];
  }

  isDecisionArmed(key: string, optionIdx: number): boolean {
    return this.decisionArmedKey === key + ':' + String(optionIdx);
  }

  armDecisionOption(key: string, optionIdx: number): boolean {
    const armed = key + ':' + String(optionIdx);
    if (this.decisionArmedKey === armed) {
      this.decisionArmedKey = '';
      return true;
    }
    this.decisionArmedKey = armed;
    return false;
  }

  isDecisionReplyOpen(key: string): boolean {
    return this.replyOpenKeys.includes(key) ||
      (this.replyDrafts[key] || '').length > 0 ||
      !!this.replyStates[key];
  }

  openDecisionReply(key: string): void {
    if (!this.replyOpenKeys.includes(key)) {
      this.replyOpenKeys = this.replyOpenKeys.concat([key]);
    }
  }

  closeDecisionReply(key: string): void {
    if ((this.replyDrafts[key] || '').trim().length > 0 || this.replyStates[key] === 'sending') return;
    this.replyOpenKeys = this.replyOpenKeys.filter((item: string) => item !== key);
    this.replyErrors = this.replaceStringMap(this.replyErrors, key, '');
    if (this.replyStates[key] === 'failed') {
      this.replyStates = this.replaceStringMap(this.replyStates, key, '');
    }
  }

  decisionReplyDraft(key: string): string {
    return this.replyDrafts[key] || '';
  }

  setDecisionReplyDraft(key: string, value: string): void {
    this.replyDrafts = this.replaceStringMap(this.replyDrafts, key, value);
    if (this.replyErrors[key]) {
      this.replyErrors = this.replaceStringMap(this.replyErrors, key, '');
    }
    if (this.replyStates[key] === 'failed' || this.replyStates[key] === 'unsure') {
      this.replyStates = this.replaceStringMap(this.replyStates, key, '');
    }
  }

  async refreshDecisionReplyStatus(key: string): Promise<void> {
    const run = this.generation;
    if (!this.current(run)) return;
    await this.refreshTodos(run);
    if (!this.current(run)) return;
    if (this.replyStates[key] === 'unsure') {
      this.replyStates = this.replaceStringMap(this.replyStates, key, '');
    }
  }

  decisionReplyState(key: string): string {
    return this.replyStates[key] || '';
  }

  decisionReplyError(key: string): string {
    return this.replyErrors[key] || '';
  }

  async answerTodoDecision(
    todoId: string,
    askedAt: string,
    option: string = '',
    fixedResponse: string = '',
    choiceLabel: string = '',
    executionMode: string = '',
    executionRevision: string = ''
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    if (!id || !round || !this.current(run) || !this.repository) return false;
    const key = this.decisionRoundKey(id, round);
    const path = this.ownerPath('/api/v1/tasks/' + segment(id) + '/accept');
    if (this.decisionOutcomes[key] === 'busy' || this.decisionReplyState(key) === 'sending' || this.blocked(path)) return false;
    const repository = this.repository;
    const route = this.routeSnapshot();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);

    this.decisionArmedKey = '';
    this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, 'busy');
    this.decisionErrors = this.replaceStringMap(this.decisionErrors, key, '');
    this.decisionBlockers = this.replaceBlockerMap(this.decisionBlockers, key, undefined);

    const body = fixedResponse
      ? Wire.payload(['asked_at', 'response'], [round, fixedResponse])
      : Wire.payload(['asked_at', 'option'], [round, option]);
    if (!fixedResponse && executionMode && executionMode.trim()) body['execution_mode'] = executionMode.trim();
    if (!fixedResponse && executionRevision && executionRevision.trim()) body['execution_revision'] = executionRevision.trim();

    try {
      const response = await repository.call(path, 'POST', body, '', admit);
      if (!this.current(run)) return false;
      const delivered = Wire.text(response, 'delivered') || Wire.text(response, 'delivery');
      const outcome = delivered === 'pending'
        ? 'pending'
        : fixedResponse
          ? 'handled'
          : delivered === 'none' || delivered === 'recorded'
            ? 'recorded'
            : 'accepted';
      this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, outcome);
      if (outcome !== 'pending') {
        await this.refreshTodos(run);
      }
      return true;
    } catch (error) {
      if (!this.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const status = Wire.number(errInfo, 'status');
      const code = Wire.text(errInfo, 'code');
      const recorded = Wire.bool(errInfo, 'recorded');
      const delivered = Wire.text(errInfo, 'delivered');
      if (recorded && (delivered === 'none' || !delivered) && (status === 423 || (status === 409 && code !== 'answer_recorded'))) {
        const keptChoice = (choiceLabel || '').trim() || (option || '').trim() || (fixedResponse || '').trim();
        this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, '');
        this.decisionBlockers = this.replaceBlockerMap(this.decisionBlockers, key, {
          dialog: Wire.text(errInfo, 'dialog'),
          mid: Wire.text(errInfo, 'machine_id'),
          sid: Wire.text(errInfo, 'session_id'),
          recorded: true,
          choice: keptChoice,
          round,
          fixedResponse: (fixedResponse || '').trim() || undefined
        });
        return false;
      }
      if (status === 409 && code === 'execution_permission_changed') {
        this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, '');
        this.decisionErrors = this.replaceStringMap(this.decisionErrors, key, 'perm_changed_notice');
        await this.refreshTodos(run);
        return false;
      }
      if (code === 'ask_stale') {
        this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, 'already_handled');
        await this.refreshTodos(run);
        return false;
      }
      if (status === 422 && code === 'todo_accept_delivery_changed') {
        this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, 'recheck_waiting');
        await this.refreshTodos(run);
        return false;
      }
      this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, '');
      this.decisionErrors = this.replaceStringMap(
        this.decisionErrors,
        key,
        Wire.text(errInfo, 'message') || code || this.errorKey(error as Error)
      );
      return false;
    }
  }

  async sendTodoDecisionWords(
    todoId: string,
    askedAt: string,
    askId: string,
    origin: string,
    rawText: string
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    const trimmedText = (rawText || '').trim();
    if (!id || !trimmedText || !this.current(run) || !this.repository) return false;
    const key = this.decisionRoundKey(id, round);
    const effectiveAsk = askId && !askId.startsWith('step:')
      ? askId
      : !origin && round
        ? 'todo:decision@' + round
        : '';
    const path = effectiveAsk
      ? this.ownerPath('/api/v1/tasks/' + segment(id) + '/asks/' + segment(effectiveAsk) + '/answer')
      : origin
        ? this.ownerPath('/api/v1/assistant/conversations/' + segment(origin) + '/route')
        : '';
    if (!path || this.replyStates[key] === 'sending' || this.blocked(path)) return false;
    const repository = this.repository;
    const route = this.routeSnapshot();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);
    const opId = makeMessageClientId(++this.messageClientIdSeq);
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;

    this.replyStates = this.replaceStringMap(this.replyStates, key, 'sending');
    this.replyErrors = this.replaceStringMap(this.replyErrors, key, '');

    const body = effectiveAsk
      ? Wire.payload(['text'], [trimmedText])
      : round
        ? Wire.payload(['todo_id', 'text', 'asked_at'], [id, trimmedText, round])
        : Wire.payload(['todo_id', 'text'], [id, trimmedText]);

    try {
      const response = await repository.call(path, 'POST', body, opId, admit, false, undefined, false, undefined, headers);
      if (!this.current(run)) return false;
      const delivered = Wire.text(response, 'delivered');
      const nextState = delivered === 'pending'
        ? 'pending'
        : delivered === 'none' || delivered === 'recorded'
          ? 'recorded'
          : 'done';
      this.replyStates = this.replaceStringMap(this.replyStates, key, nextState);
      this.replyDrafts = this.replaceStringMap(this.replyDrafts, key, '');
      this.decisionBlockers = this.replaceBlockerMap(this.decisionBlockers, key, undefined);
      await this.refreshTodos(run);
      return true;
    } catch (error) {
      if (!this.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const status = Wire.number(errInfo, 'status');
      const code = Wire.text(errInfo, 'code');
      const recorded = Wire.bool(errInfo, 'recorded');
      const delivered = Wire.text(errInfo, 'delivered');
      if (recorded && (delivered === 'none' || !delivered) && (status === 423 || (status === 409 && code !== 'answer_recorded'))) {
        this.replyStates = this.replaceStringMap(this.replyStates, key, 'failed');
        this.replyErrors = this.replaceStringMap(this.replyErrors, key, 'card_action_recorded_refused');
        this.decisionBlockers = this.replaceBlockerMap(this.decisionBlockers, key, {
          dialog: Wire.text(errInfo, 'dialog'),
          mid: Wire.text(errInfo, 'machine_id'),
          sid: Wire.text(errInfo, 'session_id'),
          recorded: true,
          choice: trimmedText,
          round,
          customReply: true,
          askId: effectiveAsk,
          origin
        });
        return false;
      }
      if (status === 409 && code === 'execution_permission_changed') {
        this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, '');
        this.decisionErrors = this.replaceStringMap(this.decisionErrors, key, 'perm_changed_notice');
        await this.refreshTodos(run);
        return false;
      }
      if (code === 'ask_stale') {
        this.replyStates = this.replaceStringMap(this.replyStates, key, 'done');
        this.replyDrafts = this.replaceStringMap(this.replyDrafts, key, '');
        await this.refreshTodos(run);
        return false;
      }
      if (code === 'send_in_doubt' || status === 502) {
        this.replyStates = this.replaceStringMap(this.replyStates, key, 'unsure');
        return false;
      }
      this.replyStates = this.replaceStringMap(this.replyStates, key, 'failed');
      this.replyErrors = this.replaceStringMap(
        this.replyErrors,
        key,
        Wire.text(errInfo, 'message') || code || this.errorKey(error as Error)
      );
      return false;
    }
  }

  async dismissTodoDecision(
    todoId: string,
    askedAt: string,
    askId: string = '',
    blockedRound: boolean = false
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    if (!id || (!askId && !round) || !this.current(run) || !this.repository) return false;
    const targetAsk = (askId && !askId.startsWith('step:')) ? askId : ('todo:decision@' + round);
    const key = this.decisionRoundKey(id, round);
    const path = this.ownerPath('/api/v1/tasks/' + segment(id) + '/asks/' + segment(targetAsk) + '/answer');
    if (this.decisionOutcomes[key] === 'busy' || this.decisionReplyState(key) === 'sending' || this.blocked(path)) return false;
    const repository = this.repository;
    const route = this.routeSnapshot();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);
    const opId = makeMessageClientId(++this.messageClientIdSeq);
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;

    this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, 'busy');
    this.decisionErrors = this.replaceStringMap(this.decisionErrors, key, '');
    try {
      await repository.call(path, 'POST', Wire.payload(['outcome'], ['decline']), opId, admit, false, undefined, false, undefined, headers);
      if (!this.current(run)) return false;
      this.decisionBlockers = this.replaceBlockerMap(this.decisionBlockers, key, undefined);
      this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, blockedRound ? 'recorded' : 'dismissed');
      await this.refreshTodos(run);
      return true;
    } catch (error) {
      if (!this.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const code = Wire.text(errInfo, 'code');
      this.decisionOutcomes = this.replaceStringMap(this.decisionOutcomes, key, '');
      this.decisionErrors = this.replaceStringMap(this.decisionErrors, key, Wire.text(errInfo, 'message') || code || this.errorKey(error as Error));
      return false;
    }
  }

  async setTodoDoneFromTray(todoId: string, done: boolean): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    if (!id || !this.current(run) || !this.repository) return false;
    // Wave 1 (#34278): this tray completion ignores the ack and re-reads the wide list, so the
    // {task} vs {todo} envelope difference is irrelevant; ownerPath carries the owning manager.
    const path = this.ownerPath('/api/v1/tasks/' + segment(id));
    if (hasId(this.busyKeys, 'todo:' + id) || this.blocked(path)) return false;
    const repository = this.repository;
    const route = this.routeSnapshot();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);
    const opId = makeMessageClientId(++this.messageClientIdSeq);
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;
    this.markBusy('todo:' + id, true);
    try {
      await repository.call(path, 'PATCH', Wire.payload(['done'], [done]), opId, admit, false, undefined, false, undefined, headers);
      if (!this.current(run)) return false;
      await this.refreshTodos(run);
      return true;
    } catch (error) {
      if (this.current(run)) this.todoError = this.errorKey(error as Error);
      return false;
    } finally {
      if (this.generation === run) this.markBusy('todo:' + id, false);
    }
  }

  verifyReturnKey(todoId: string, askedAt: string): string {
    return (todoId || '').trim() + '@' + (askedAt || '').trim();
  }

  isVerifyReturnOpen(key: string): boolean {
    return this.verifyReturnOpenKeys.includes(key);
  }

  openVerifyReturn(key: string, defaultCriterion: string = ''): void {
    if (this.verifyReturnStates[key] === 'returned' || this.verifyReturnStates[key] === 'pending' || this.verifyReturnStates[key] === 'already') {
      return;
    }
    if (!this.verifyReturnOpenKeys.includes(key)) {
      this.verifyReturnOpenKeys = this.verifyReturnOpenKeys.concat([key]);
    }
    if (defaultCriterion && !this.verifyReturnCriterion[key]) {
      this.verifyReturnCriterion = this.replaceStringMap(this.verifyReturnCriterion, key, defaultCriterion);
    }
  }

  cancelVerifyReturn(key: string): void {
    if (this.verifyReturnStates[key] === 'busy') return;
    this.verifyReturnOpenKeys = this.verifyReturnOpenKeys.filter((item: string) => item !== key);
    if (this.verifyReturnStates[key] === 'failed' || this.verifyReturnStates[key] === 'stale') {
      this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, '');
    }
    this.verifyReturnErrors = this.replaceStringMap(this.verifyReturnErrors, key, '');
  }

  verifyReturnDraft(key: string): string {
    return this.verifyReturnDrafts[key] || '';
  }

  setVerifyReturnDraft(key: string, text: string): void {
    this.verifyReturnDrafts = this.replaceStringMap(this.verifyReturnDrafts, key, text);
    if (this.verifyReturnStates[key] === 'failed') {
      this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, '');
    }
    this.verifyReturnErrors = this.replaceStringMap(this.verifyReturnErrors, key, '');
  }

  selectedVerifyReturnCriterion(key: string, fallback: string = ''): string {
    return this.verifyReturnCriterion[key] || fallback;
  }

  selectVerifyReturnCriterion(key: string, criterion: string): void {
    this.verifyReturnCriterion = this.replaceStringMap(this.verifyReturnCriterion, key, criterion);
    if (this.verifyReturnStates[key] === 'stale') {
      this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, '');
    }
  }

  verifyReturnState(key: string): string {
    return this.verifyReturnStates[key] || '';
  }

  verifyReturnError(key: string): string {
    return this.verifyReturnErrors[key] || '';
  }

  async submitVerifyReturn(
    todoId: string,
    askedAt: string,
    criterion: string,
    revision: string,
    conversation: string,
    rawReason: string,
    fallbackReason: string = 'Returned for rework — please review and update.'
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    if (!id || !this.current(run) || !this.repository) return false;
    const key = this.verifyReturnKey(id, round);
    if (this.verifyReturnStates[key] === 'busy') return false;

    const cleanDraft = (rawReason || '').trim().slice(0, 1000);
    const reason = cleanDraft || fallbackReason;
    const usesCriterion = !!(criterion && revision);
    const routeConv = (conversation || this.conversationId || '').trim();
    const path = usesCriterion
      ? this.ownerPath('/api/v1/todos/' + segment(id) + '/criteria/review')
      : routeConv
        ? this.ownerPath('/api/v1/assistant/conversations/' + segment(routeConv) + '/route')
        : '';
    if (!path || this.blocked(path)) return false;

    const repository = this.repository;
    const route = this.routeSnapshot();
    const admit = (): boolean => this.current(run) && this.repository === repository && this.routeIsCurrent(route);
    const opId = makeMessageClientId(++this.messageClientIdSeq);
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;

    this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, 'busy');
    this.verifyReturnErrors = this.replaceStringMap(this.verifyReturnErrors, key, '');

    const body = usesCriterion
      ? Wire.payload(['criterion', 'revision', 'action', 'reason'], [criterion, revision, 'return', reason])
      : round
        ? Wire.payload(['todo_id', 'text', 'asked_at', 'verification'], [id, reason, round, true])
        : Wire.payload(['todo_id', 'text'], [id, reason]);

    try {
      const response = await repository.call(path, 'POST', body, opId, admit, false, undefined, false, undefined, headers);
      if (!this.current(run)) return false;
      const delivered = Wire.text(response, 'delivery') || Wire.text(response, 'delivered');
      this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, delivered === 'pending' ? 'pending' : 'returned');
      this.verifyReturnDrafts = this.replaceStringMap(this.verifyReturnDrafts, key, '');
      this.verifyReturnOpenKeys = this.verifyReturnOpenKeys.filter((item: string) => item !== key);
      await this.refreshTodos(run);
      return true;
    } catch (error) {
      if (!this.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const status = Wire.number(errInfo, 'status');
      const code = Wire.text(errInfo, 'code');
      if (status === 409) {
        if (usesCriterion) {
          this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, 'stale');
        } else {
          this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, 'already');
          this.verifyReturnDrafts = this.replaceStringMap(this.verifyReturnDrafts, key, '');
          this.verifyReturnOpenKeys = this.verifyReturnOpenKeys.filter((item: string) => item !== key);
        }
        await this.refreshTodos(run);
        return false;
      }
      this.verifyReturnStates = this.replaceStringMap(this.verifyReturnStates, key, 'failed');
      this.verifyReturnErrors = this.replaceStringMap(
        this.verifyReturnErrors,
        key,
        Wire.text(errInfo, 'message') || code || this.errorKey(error as Error)
      );
      return false;
    }
  }
}
