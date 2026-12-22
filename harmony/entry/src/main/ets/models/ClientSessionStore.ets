import { requestHome } from '../core/RequestSource';
import type { HarmonyManagerCapabilitiesEntry } from '../core/IntegrationsV2';
import { extractHarmonyManagerCapabilitiesEntry, supportsHarmonyCapabilitiesCatalog } from '../core/IntegrationsV2';
import {
  TURN_CHANGES_SETTINGS_PATH,
  buildTurnChangesSettingsPayload,
  canShowTurnChangesCard,
  isTurnChangesUnsupportedStatus,
  parseTurnChangesSettings
} from '../core/TurnChanges';
import {
  BOTMUX_DISPLAY_MODE_KEY,
  normalizeBotmuxDisplayMode,
  parseAgentsDisplaySettings
} from '../core/BotmuxSettings';
import {
  conversationPinsOrthogonal,
  conversationPinsSupported,
  pinnedConversationIds,
  readConversationPins,
  removeConversationFromSidebarConfig,
  serializeConversationPins
} from '../core/ConversationPins';
import {
  CONVERSATION_ORDER_UNSUPPORTED,
  ConversationOrderCoordinator,
  afterConversationMove,
  afterConversationStep,
  moveConversationIndices,
  parseConversationOrder,
  sortByConversationOrder
} from '../core/ConversationOrder';
import { machineSessionCacheKey, managerHeaderMap } from './ClientBootstrap';
import type { CachedComputerStatus, OptimisticArchiveState, SidebarChatTotal } from './ClientBootstrap';
import type { BotmuxDisplayMode } from '../core/BotmuxPresentation';
import { type ActivePendingSignals } from '../core/BackgroundActivity';
import { BoundedLruMap } from '../core/RuntimeMemoryBudget';
import { hilog } from '@kit.PerformanceAnalysisKit';
import {
  buildHttpSeenBody,
  buildSeenReceiptPayload,
  CONTROL_CHAR_REGEX,
  copyUnreadQuietDisplayState,
  doesRawAckMatchQuietField,
  emptyUnreadQuietDisplayState,
  hasAckForQuietField,
  hasSelectiveUnreadRules as hasSelectiveUnreadRulesState,
  isAnyQuietUnreadActive as isAnyQuietUnreadActiveState,
  isSelectiveOnlyUnread as isSelectiveOnlyUnreadState,
  isValidUnreadSettleHours,
  parseUnreadQuietDisplayState,
  UNREAD_QUIET_ORIGINS,
  MAX_UNREAD_QUIET_PREFIXES,
  MAX_UNREAD_QUIET_PREFIX_RUNES
} from '../core/UnreadQuietRules';
import type { UnreadQuietDisplayState } from '../core/UnreadQuietRules';
import { ChatSendFeedback } from '../core/ChatSendFeedback';
import { DemoRepository } from './DemoRepository';
import { NavigationContext } from './NavigationContext';
import { decodeSessionSnapshot, sanitizeSnapshotSidebarConfig } from '../core/SessionSnapshot';
import type { OutboxTargetIdPair } from './ChatDraftStore';
import { ChatDraftStore, ChatOutboxEntry } from './ChatDraftStore';
import { SnapshotIndexCache } from '../core/ChatDiagnostics';
import { AgentAttentionCard, assistantQuestionEvidenceRows, waitingAgentBadge } from './AgentAttention';
import type { AssistantQuestionEvidenceRow } from './AgentAttention';
import { nativeLiveView } from '../platform/NativeLiveView';
import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { HttpFailure } from '../platform/HubTransport';
import { LocalStore } from '../platform/LocalStore';
import { sessionRelations, SessionRelations, unavailableSessionSources } from './SessionRelations';
import { applyOptimisticArchivedToRows, canDeleteSessionRecord, acceptConversationTrayRecord, parseConversationTrayRecord } from './SessionArchive';
import type { TraySyncDecision, TraySyncSnapshot } from './AssistantTrays';
import type { ConversationTray } from './ConversationTrayWire';
import { HubRepository, segment } from './HubRepository';
import { UIPlacementReads } from '../core/UIPlacementReads';
import { UI_PLACEMENTS_FEATURE } from '../core/UIPlacementsLegacyCompat';
import { mergeWithdrawnQueuedIdsIntoSummary, withdrawnQueuedIdSet } from '../core/WithdrawnMessages';
import { RosterMembershipRead } from './ConversationMembership';
import { Wire, ResourceRow, ChatMessage, HubProfile, HeldAgentMessage } from './Wire';
import { tr } from '../design/Strings';
import { TranscriptModel } from './TranscriptModel';
import { scopeKey } from '../core/Domain';
import { parseHiddenHubPages } from '../core/HubModules';
import { canonicalAgentsNeedsYouCount, canonicalPersonaCardsCount, canonicalTodosNeedsYouCount, countsRosterEntryFromData, encodeStoredCountsViews, parseCountsFrame, reconcileCountsViewsWithRoster, reduceCountsViews } from '../core/CountsView';
import type { AssistantLaunchComputer, AssistantLeaderInfo, ConversationSwitchReport, ConversationSwitchesRequestOptions, RawMachineRecordLike } from '../core/MultiComputerLaunch';
import {
  buildConversationSwitchesPayload,
  eligibleAssistantLaunchComputers,
  parseAssistantLeadersResponse,
  parseConversationSwitchReport
} from '../core/MultiComputerLaunch';
import type { CountsManagerRosterEntry } from '../core/CountsView';
import { scheduleWidgetSnapshotSync } from '../platform/NativeFormSync';
import { todayTokensFromMetrics, todayTokensFromUsageDays } from '../core/TokenUsage';
import { ARCHIVE_SEARCH_FEATURE, isShortArchivedSessionPrefix, runtimeSessionExactLookupPath } from '../core/AssistantSearch';
import type { RuntimeSessionSearchItem } from '../core/AssistantSearch';
import {
  arrangeHarmonyNavigationPages,
  buildNavigationPutPayload,
  emptySidebarPagesConfig,
  isValidNavigationPageKey,
  mergeNavigationRecord,
  readSidebarOmitted,
  readSidebarPages,
  sharedSidebarPageKey
} from '../core/SidebarNavigation';
import { SessionArchive } from './SessionArchive';
import type { NavigationPatchOptions, NavigationSyncStatus, SidebarPagesConfig } from '../core/SidebarNavigation';
import type { ArchiveConversationInput } from '../platform/IndexedArchiveStore';
import { decodeArchiveChatKey, encodeArchiveChatKey } from '../core/OfflineArchiveSearch';
import type { ArchiveSearchHit } from '../core/OfflineArchiveSearch';
import { toAlphanumericVisionScope } from '../core/LocalRagEngine';
import type { LocalRagCitation, VisualSearchHit } from '../core/LocalRagEngine';
import type { ClientModel } from './ClientModel';

/** Retain the first eligible row when a legacy conversation omits the machine. */
class ConversationRowIndex {
  private source: readonly ResourceRow[] | undefined;
  private readonly first: Map<string, ResourceRow> = new Map();
  private readonly exact: Map<string, ResourceRow> = new Map();
  private readonly legacy: Map<string, ResourceRow> = new Map();
  private readonly idOf: (row: ResourceRow) => string;

  constructor(idOf: (row: ResourceRow) => string) { this.idOf = idOf; }

  get(rows: readonly ResourceRow[], id: string, machine: string = ''): ResourceRow | undefined {
    if (this.source !== rows) {
      this.first.clear();
      this.exact.clear();
      this.legacy.clear();
      for (const row of rows) {
        const rowId = this.idOf(row);
        if (!this.first.has(rowId)) this.first.set(rowId, row);
        // A machine-less row matches every machine before any later row can.
        if (this.legacy.has(rowId)) continue;
        if (!row.machine) {
          this.legacy.set(rowId, row);
        } else {
          const key = machineSessionCacheKey(row.machine, rowId);
          if (!this.exact.has(key)) this.exact.set(key, row);
        }
      }
      this.source = rows;
    }
    if (!machine) return this.first.get(id);
    return this.exact.get(machineSessionCacheKey(machine, id)) || this.legacy.get(id);
  }
}

interface DirectoryCopy { row: ResourceRow; key: string; assistant: boolean; }
export interface HeldActionReceipt { scope: string; pairing: number; target: string; expected: HeldAgentMessage; deleted: boolean; }

interface PendingComputerStatus {
  repo: HubRepository;
  work: Promise<Record<string, Object> | undefined>;
}

interface DeletedConversation {
  scope: string;
  id: string;
  session: string;
  epoch: number;
}

interface PlanAuthorityEntry {
  open: boolean;
  seq: number;
  isFeed: boolean;
  order: number;
}

interface PlanAliasReconciliation {
  origCanonicalSet: ReadonlySet<string> | undefined;
  baseSet: Set<string>;
  changed: boolean;
}

/** Live access to model-owned state; detached views can replace their repository and storage. */
export interface ClientSessionStoreHost {
  resetMainBackgroundState: (clearMap?: boolean) => void;
  resetPendingSignalState: (isDemo?: boolean) => void;
  directoryParent: () => ClientModel | undefined;
  peerSessionStore: (view: ClientModel) => ClientSessionStore;
  countsViewsKey: (hubId: string) => string;
  local: () => LocalStore;
  notifyStatusHooks: (view?: ClientModel) => void;
  heldReceipts: (view?: ClientModel) => HeldActionReceipt[];
  replaceHeldReceipts: (owner: ClientModel, receipts: HeldActionReceipt[]) => void;
  navPendingUpload: () => boolean;
  setNavPendingUpload: (value: boolean) => void;
  feedTimer: () => number;
  setFeedTimer: (value: number) => void;
  directoryTask: () => Promise<void> | undefined;
  setDirectoryTask: (value: Promise<void> | undefined) => void;
  chatTotal: () => SidebarChatTotal | undefined;
  repository: (view?: ClientModel) => HubRepository | undefined;
  demoRepository: () => DemoRepository | undefined;
  views: () => Map<string, ClientModel>;
  retired: (view?: ClientModel) => boolean;
  forgettingProfiles: () => Set<string>;
  workspaceNames: () => Map<string, string>;
  pairingRequired: (view?: ClientModel) => boolean;
  publishDirectory: () => void;
  attentionOwner: () => string;
  attentionCards: () => AgentAttentionCard[];
  heldOwner: () => ClientModel;
  heldRevision: (scope: string, view?: ClientModel) => number;
  updatePrivatePlacementAvailability: () => void;
  applyCountsRosterReconcile: (hub: string) => void;
  transcript: (view?: ClientModel) => TranscriptModel | undefined;
  failure: (error: Error) => void;
  refreshCurrent: (directoryEvent?: boolean) => Promise<void>;
  refreshDemo: () => void;
  chatVisible: () => boolean;
  assistantSettingsReadRev: () => number;
  queueRefresh: (background?: boolean) => void;
  preserveWithdrawnQueuedSummaries: (previous: readonly ResourceRow[], incoming: readonly ResourceRow[]) => ResourceRow[];
  placementReads: () => UIPlacementReads;
  updateSendFeedbackSessions: (rows: ResourceRow[]) => void;
  settleWithdrawnQueuedForSessions: (rows: readonly ResourceRow[]) => void;
  reconcileHeldReceipts: (owner: ClientModel, scope: string, kind: 'session' | 'conversation') => void;
  clearPendingDecisions: () => void;
  reconcileMessageCopies: () => void;
  transcriptKey: () => string;
  decisionsVisible: () => boolean;
  readInteractionSnapshot: () => Promise<Record<string, Object>[]>;
  refreshPhoneList: (kind: string, repo: HubRepository, generation: number, scope: string, force: boolean) => Promise<void>;
  syncSideViews: () => void;
  renderedMessages: (view?: ClientModel) => ChatMessage[];
  publishMessages: (view?: ClientModel) => void;
  agentsDisplayKey: (hubId: string) => string;
  context: () => common.UIAbilityContext | undefined;
  persistAgentsDisplayCache: (profileId: string) => Promise<void>;
  advanceAssistantSettingsRead: () => void;
  refreshMainBackgroundProjection: () => void;
  rawPendingInteractions: () => Record<string, Object>[];
  pendingDecisionTarget: () => string;
  rawPendingInteractionsLoaded: () => boolean;
  clearPendingSeen: (key?: string) => void;
  echoedMessageIdsLower: () => Set<string>;
  sendAttempts: () => Map<string, ChatSendFeedback>;
  localMessages: () => ChatOutboxEntry[];
  feedbackChanged: () => void;
  syncOutboxState: () => void;
  completeLocalDelivery: (entry: ChatOutboxEntry, scope: string, repository?: HubRepository, generation?: number) => Promise<void>;
  heldMessages: (row?: ResourceRow) => HeldAgentMessage[];
  computerStatusCache: () => BoundedLruMap<string, CachedComputerStatus>;
  setChatTotal: (value: SidebarChatTotal | undefined) => void;
  setLocalMessages: (value: ChatOutboxEntry[]) => void;
}

export class ClientSessionStore {
  private readonly model: ClientModel;
  private readonly host: ClientSessionStoreHost;
  agentsDisplayRevision: number = 0;
  private agentsDisplaySaveSeq: number = 0;
  private hideAgentIntroducedSaveSeq: number = 0;
  private unreadQuietSaveSeq: number = 0;
  private turnChangesRevision: number = 0;
  private turnChangesPendingWrite: boolean | undefined = undefined;
  private savedConversationOrder: string[] = [];
  private conversationArrange: ConversationOrderCoordinator = new ConversationOrderCoordinator();
  private botmuxDisplayModeRevision: number = 0;
  private initialSessionsListHydrated: boolean = false;
  private initialHydratedKey: string = '';
  private refreshStartedWithSessionsList: boolean = false;
  private helloHydrationKey: string = '';
  private helloHydrationPromise: Promise<void> | undefined = undefined;
  private openPlanIdsByConversation: Map<string, Set<string>> = new Map();
  private planAuthoritySeq: number = 0;
  private planWriteOrder: number = 0;
  private wsPlanAuthorityByKey: Map<string, PlanAuthorityEntry> = new Map();
  private optimisticArchivedSessions: Map<string, OptimisticArchiveState> = new Map();
  private optimisticArchiveEpoch: number = 0;
  private settlingWithdrawnQueued: Set<string> = new Set<string>();
  private directoryOwner: string = '';
  private launchDisplayModels: Map<string, string> = new Map();
  private chatTotalSequence: number = 0;
  private chatTotalApplied: number = 0;
  private navEditSequence: number = 0;
  private navPagesPendingUpload: boolean = false;
  private navStartPendingUpload: boolean = false;
  private navAuthoritativeConfig: string = '';
  private todayTokensRefreshing: boolean = false;
  private todayTokensEpoch: number = 0;
  private readonly conversationByIdCache: ConversationRowIndex = new ConversationRowIndex((row: ResourceRow): string => row.id);
  private readonly conversationBySessionCache: ConversationRowIndex = new ConversationRowIndex((row: ResourceRow): string => row.session || row.id);
  private sessionByTargetCache: SnapshotIndexCache<ResourceRow> = new SnapshotIndexCache<ResourceRow>();
  private sessionByTargetScope: string = '';
  private readonly sessionByMachineSessionCache: SnapshotIndexCache<ResourceRow> = new SnapshotIndexCache<ResourceRow>();
  private directoryCopies = new WeakMap<ResourceRow, DirectoryCopy>();
  private refreshTask: Promise<void> | undefined;
  private refreshOwner: string = '';
  private queuedRefreshCanWait: boolean = false;
  heldRefresh: boolean = false;
  private syncedGeneration: number = -1;
  private savedSnapshotStamp: string = '';
  private directoryRefreshOnly: boolean = false;
  private pendingSeenTimers: Map<string, number> = new Map();
  private rosterSlots: WeakMap<ResourceRow[], number> = new WeakMap<ResourceRow[], number>();
  private lastMachineRaw: string | undefined;
  private lastMachineOnline: boolean = true;
  private seenPending = new Set<string>();
  private detailRefreshPending = new Set<string>();
  private computerStatusPending: Map<string, PendingComputerStatus> = new Map();
  private deletedConversationTombstones: Map<string, DeletedConversation> = new Map();
  private deletionEpoch: number = 0;

  constructor(model: ClientModel, host: ClientSessionStoreHost) {
    this.model = model;
    this.host = host;
  }

  get navPendingUpload(): boolean { return this.host.navPendingUpload(); }
  set navPendingUpload(value: boolean) { this.host.setNavPendingUpload(value); }
  private get feedTimer(): number { return this.host.feedTimer(); }
  private set feedTimer(value: number) { this.host.setFeedTimer(value); }
  private get directoryTask(): Promise<void> | undefined { return this.host.directoryTask(); }
  private set directoryTask(value: Promise<void> | undefined) { this.host.setDirectoryTask(value); }
  private get chatTotal(): SidebarChatTotal | undefined { return this.host.chatTotal(); }
  private set chatTotal(value: SidebarChatTotal | undefined) { this.host.setChatTotal(value); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get demoRepository(): DemoRepository | undefined { return this.host.demoRepository(); }
  private get pairingRequired(): boolean { return this.host.pairingRequired(); }
  private get transcript(): TranscriptModel | undefined { return this.host.transcript(); }
  private get context(): common.UIAbilityContext | undefined { return this.host.context(); }
  private get rawPendingInteractions(): Record<string, Object>[] { return this.host.rawPendingInteractions(); }
  private get rawPendingInteractionsLoaded(): boolean { return this.host.rawPendingInteractionsLoaded(); }
  private get localMessages(): ChatOutboxEntry[] { return this.host.localMessages(); }
  private set localMessages(value: ChatOutboxEntry[]) { this.host.setLocalMessages(value); }

  resetArchives(): void {
    this.model.archives = new SessionArchive();
    this.model.conversationTrays.clear();
    this.model.conversationTrayRevision++;
    this.optimisticArchivedSessions.clear();
    this.deletedConversationTombstones.clear();
    this.computerStatusPending.clear();
  }

  invalidateTodayTokens(): void {
    this.todayTokensRefreshing = false;
    this.todayTokensEpoch++;
  }

  resetNavigation(status: NavigationSyncStatus, invalidateEdits: boolean): void {
    this.model.sidebarConfig = '';
    this.model.navigationSyncStatus = status;
    this.model.navigationError = '';
    this.model.startPageKey = '';
    this.navAuthoritativeConfig = '';
    this.navPendingUpload = false;
    this.navPagesPendingUpload = false;
    this.navStartPendingUpload = false;
    if (invalidateEdits) this.navEditSequence++;
  }

  resetDisplayState(demo: boolean): void {
    this.model.useHerdrTabName = false;
    this.model.agentsDisplaySupported = false;
    this.model.keepSeenUnread = false;
    this.model.keepSeenUnreadSupported = demo;
    this.model.hideAgentIntroducedUnread = false;
    this.model.hideAgentIntroducedUnreadSupported = false;
    this.model.hideAgentIntroducedUnreadSaving = false;
    this.resetUnreadQuietState();
    this.host.resetMainBackgroundState(true);
    this.host.resetPendingSignalState(demo);
    this.model.agentsDisplaySaving = false;
    this.agentsDisplayRevision++;
    this.model.showBotmux = true;
    this.model.showBotmuxSupported = false;
    this.model.botmuxOwnerUnionId = undefined;
    this.model.turnChangesShown = null;
    this.model.turnChangesConfigured = false;
    this.model.turnChangesCanWrite = false;
    this.model.turnChangesUnsupported = false;
    this.model.turnChangesSaving = false;
    this.model.turnChangesError = '';
    this.turnChangesPendingWrite = undefined;
    this.turnChangesRevision++;
    this.model.conversationOrder = [];
    this.savedConversationOrder = [];
    this.conversationArrange.resetPending();
    this.initialSessionsListHydrated = false;
    this.initialHydratedKey = '';
    this.refreshStartedWithSessionsList = false;
    this.helloHydrationKey = '';
    this.helloHydrationPromise = undefined;
  }

  resetPlanAuthority(): void {
    this.openPlanIdsByConversation.clear();
    this.wsPlanAuthorityByKey.clear();
    this.planAuthoritySeq = 0;
    this.planWriteOrder = 0;
  }

  resetLaunchDisplay(): void {
    this.launchDisplayModels.clear();
    this.model.launchDisplayRevision++;
  }

  countsViewsKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':counts-view-v1';
  }
  activeHubKey(): string {
    return this.model.profile.hubId || this.model.profile.id;
  }
  countsAuthority(): ClientModel {
    const parent = this.host.directoryParent();
    if (parent && this.host.peerSessionStore(parent).activeHubKey() === this.activeHubKey()) return parent;
    return this.model;
  }
  countsRosterEntries(): CountsManagerRosterEntry[] {
    return this.model.managers.map((row: ResourceRow): CountsManagerRosterEntry =>
      countsRosterEntryFromData(row.id, row.data(), row.isInstallingManager())
    );
  }
  persistCountsViews(hub: string): void {
    if (!hub || this.model.demo || this.model.isDetached()) return;
    const encoded = encodeStoredCountsViews(this.model.countsViews, hub);
    const key = this.host.countsViewsKey(hub);
    if (encoded) {
      this.host.local().put(key, encoded).catch((): void => {});
    } else {
      this.host.local().remove(key).catch((): void => {});
    }
  }
  applyCountsRosterReconcile(hub: string): void {
    const target = this.countsAuthority();
    const activeHub = hub || this.host.peerSessionStore(target).activeHubKey();
    if (!activeHub) return;
    const features = target.features.length > 0 ? target.features : this.model.features;
    const roster = this.model !== target && this.model.managers.length > 0
      ? this.countsRosterEntries()
      : this.host.peerSessionStore(target).countsRosterEntries();
    const next = reconcileCountsViewsWithRoster(target.countsViews, activeHub, features, roster);
    if (next !== target.countsViews) {
      target.countsViews = next;
      target.countsRevision++;
      this.host.peerSessionStore(target).persistCountsViews(activeHub);
      this.host.notifyStatusHooks(target);
    }
  }
  agentsDisplayKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':agents-display';
  }
  private cachedHeldReceiptKind(targetKey: string): 'conversation' | 'session' {
    try {
      const parts = JSON.parse(targetKey) as Object;
      if (Array.isArray(parts) && (parts as Object[])[1] === 'conversation') return 'conversation';
    } catch (_) {}
    return 'session';
  }
  reconcileHeldReceipts(owner: ClientModel, scope: string, kind: 'session' | 'conversation'): void {
    if (!this.host.heldReceipts(owner).length) return;
    this.host.replaceHeldReceipts(owner, this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean => {
      if (receipt.scope !== scope) return true;
      if (this.cachedHeldReceiptKind(receipt.target) !== kind) return true;
      if (receipt.pairing !== this.model.pairingRevision()) return false;
      const row = kind === 'conversation'
        ? this.model.conversations.find((item: ResourceRow): boolean => this.model.target(item) === receipt.target)
        : this.cachedSessionByTarget(receipt.target);
      // The Hub can omit an entire computer while its manager still holds this operation.
      if (!row) return true;
      if (receipt.deleted) {
        const removed = this.removeHeldMessage(row, receipt.expected.id);
        if (kind === 'conversation') {
          const backing = this.sessionRow(row);
          if (backing !== row) this.removeHeldMessage(backing, receipt.expected.id);
        }
        return removed;
      }
      // The Hub can return the same cached failure after the manager has already started checking.
      return !!this.matchingHeldInstruction(receipt.expected, row);
    }));
  }

  private chatTotalOwner(): string {
    return JSON.stringify([this.model.connectionGeneration(), this.model.profile.id, this.model.profile.hubId, this.model.profile.manager || this.model.rosterDefaultId]);
  }

  allChatsTotal(): string {
    const total = this.chatTotal;
    return total && total.owner === this.chatTotalOwner() ? String(total.value) : '';
  }

  // Directory and settings reads overlap. A newer push wins even if it repeats the same number.
  beginChatTotalRead(): (snapshot: Record<string, Object>) => void {
    const sequence = ++this.chatTotalSequence, owner = this.chatTotalOwner();
    const repo = this.repository, transport = repo?.transport;
    return (snapshot: Record<string, Object>): void => {
      if (owner === this.chatTotalOwner() && this.repository === repo && repo?.transport === transport &&
          sequence > this.chatTotalApplied) this.acceptChatTotal(snapshot, sequence, false);
    };
  }

  acceptPushedChatTotal(data: Record<string, Object>): void {
    this.acceptChatTotal(data, ++this.chatTotalSequence, true);
  }

  private acceptChatTotal(data: Record<string, Object>, sequence: number, pushed: boolean): void {
    const manager = Wire.text(data, 'manager');
    if (manager && manager !== (this.model.profile.manager || this.model.rosterDefaultId)) return;
    const value = Wire.number(Wire.object(data, 'sidebar'), 'unarchived_chat_count', -1);
    if (!manager || !Number.isSafeInteger(value) || value < 0) {
      if (pushed) return;
      // Older hubs omit sidebar. Never infer a total from a partial or filtered list.
      this.chatTotal = undefined;
    } else {
      this.chatTotal = { owner: this.chatTotalOwner(), value };
    }
    this.chatTotalApplied = sequence;
  }

  acceptSidebarConfig(assistant: Record<string,Object>, confirmedEdit: boolean = false): void {
    const payload = Wire.parse(this.model.sidebarConfig);
    payload['main'] = Wire.text(assistant, 'main');
    payload['main_machine_id'] = Wire.text(assistant, 'main_machine_id', Wire.text(assistant, 'machine_id'));
    payload['leaders'] = Wire.strings(assistant, 'leaders');
    payload['background_supervisor'] = Wire.text(assistant, 'background_supervisor');
    payload['recent_task_chats'] = Wire.bool(assistant, 'recent_task_chats');
    const pins = readConversationPins(assistant);
    payload['conversation_pins_supported'] = pins.supported;
    payload['conversation_pins_orthogonal'] = pins.orthogonal;
    payload['pinned_conversations'] = serializeConversationPins(pins.pins);
    for (const navKey of ['pages', 'hidden', 'hidden_pages', 'start', 'overview']) {
      if (Wire.has(assistant, navKey)) payload[navKey] = assistant[navKey];
    }
    if (Array.isArray(assistant['sidebar_omitted'])) payload['sidebar_omitted'] = readSidebarOmitted(assistant['sidebar_omitted']);
    const config = JSON.stringify(payload);
    if (this.model.sidebarConfig !== config) this.model.sidebarConfig = config;
    if (Wire.has(payload, 'start') && typeof payload['start'] === 'string') {
      this.model.startPageKey = payload['start'] as string;
    }
    // A scoped settings page can use a detached model. Publish its confirmed Hub preference to the visible drawer only for the same owner.
    const parent = this.host.directoryParent();
    if (confirmedEdit && parent && parent.scope() === this.model.scope() && parent.profile.hubId === this.model.profile.hubId) {
      const current = Wire.parse(parent.sidebarConfig);
      current['recent_task_chats'] = Wire.bool(assistant,'recent_task_chats');
      current['conversation_pins_supported'] = pins.supported;
      current['conversation_pins_orthogonal'] = pins.orthogonal;
      current['pinned_conversations'] = serializeConversationPins(pins.pins);
      parent.sidebarConfig = JSON.stringify(current);
    }
  }
  conversationPinsSupported(): boolean {
    return (this.model.demo && !!this.demoRepository) || conversationPinsSupported(Wire.parse(this.model.sidebarConfig));
  }
  conversationPinsOrthogonal(): boolean {
    return conversationPinsOrthogonal(Wire.parse(this.model.sidebarConfig));
  }
  pinnedConversationIds(): string[] {
    return pinnedConversationIds(Wire.parse(this.model.sidebarConfig));
  }
  applyNavigationConfig(data: Record<string, Object>, fromServer: boolean = true): void {
    const pending = fromServer && (this.navPendingUpload || this.model.navigationSaving);
    const existing = Wire.parse(this.model.sidebarConfig);
    const merged = mergeNavigationRecord(existing, data, pending);
    const next = JSON.stringify(merged);
    if (this.model.sidebarConfig !== next) this.model.sidebarConfig = next;
    const nextStart = typeof merged['start'] === 'string' ? (merged['start'] as string) : '';
    if (nextStart !== this.model.startPageKey) this.model.startPageKey = nextStart;
    if (fromServer && !pending) {
      this.navAuthoritativeConfig = next;
      if (this.model.navigationSyncStatus !== 'readOnly') {
        this.model.navigationSyncStatus = 'synced';
      }
      this.model.navigationError = '';
    }
  }
  sidebarPagesConfig(): SidebarPagesConfig {
    const parsed = Wire.parse(this.model.sidebarConfig);
    return readSidebarPages(parsed['pages']) || emptySidebarPagesConfig();
  }
  sidebarOmitted(): string[] {
    return readSidebarOmitted(Wire.parse(this.model.sidebarConfig)['sidebar_omitted']);
  }
  supportsSidebarVisibility(): boolean {
    return this.model.features.includes('navigation_sidebar_visibility_v1');
  }
  canEditSidebarVisibility(): boolean {
    return this.model.supportsSidebarVisibility() && this.model.connected && !this.model.demo && this.model.viewerRole === 'full' &&
      !this.model.navigationSaving && !this.model.sidebarVisibilitySaving && this.model.navigationSyncStatus !== 'readOnly';
  }
  async setSidebarOmitted(key: string, omitted: boolean): Promise<boolean> {
    const page = sharedSidebarPageKey(key);
    const repo = this.repository;
    if (!repo || !this.model.canEditSidebarVisibility() || !page || page === 'settings' || !isValidNavigationPageKey(page)) return false;
    const previous = this.model.sidebarOmitted();
    if (previous.includes(page) === omitted) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    this.model.sidebarVisibilitySaving = true;
    this.model.sidebarVisibilityError = '';
    this.navEditSequence++;
    try {
      const edit: Record<string, Object> = {};
      edit['op'] = omitted ? 'omit_page' : 'restore_page';
      edit['page'] = page;
      const response = await repo.call('/api/v1/navigation', 'PATCH', edit);
      if (!current()) return false;
      if (!Array.isArray(response['sidebar_omitted'])) throw new Error('sidebar_omitted');
      const change: Record<string, Object> = {};
      change['sidebar_omitted'] = response['sidebar_omitted'];
      const unchanged = (model: ClientModel): boolean => JSON.stringify(model.sidebarOmitted()) === JSON.stringify(previous);
      if (unchanged(this.model)) this.model.applyNavigationConfig(change);
      const parent = this.host.directoryParent();
      if (parent && parent.scope() === scope && parent.profile.hubId === this.model.profile.hubId && unchanged(parent)) {
        parent.applyNavigationConfig(change);
      }
      return true;
    } catch (error) {
      if (!current()) return false;
      if (error instanceof HttpFailure && error.status === 403) this.model.navigationSyncStatus = 'readOnly';
      this.model.sidebarVisibilityError = this.model.navigationSyncStatus === 'readOnly' ? 'navigation_read_only' : 'conversation_layout_unconfirmed';
      return false;
    } finally {
      if (current()) {
        this.navEditSequence++;
        this.model.sidebarVisibilitySaving = false;
      }
    }
  }
  arrangedSidebarSpaces(available: string[]): string[] {
    const config = Wire.parse(this.model.sidebarConfig);
    return arrangeHarmonyNavigationPages(available, readSidebarPages(config['pages']),
      parseHiddenHubPages(this.model.sidebarConfig), readSidebarOmitted(config['sidebar_omitted'])).shownSpaces;
  }
  isDirectoryChildOf(parent: ClientModel): boolean {
    return this.host.directoryParent() === parent;
  }
  async saveNavigationPatch(options: NavigationPatchOptions): Promise<boolean> {
    if (this.model.sidebarVisibilitySaving) return false;
    const seq = ++this.navEditSequence;
    const nextPages = options.resetPages ? emptySidebarPagesConfig() : options.pages;
    let payload: Record<string, Object>;
    try {
      payload = buildNavigationPutPayload({
        pages: nextPages,
        start: options.start
      }, Wire.parse(this.model.sidebarConfig), this.model.supportsSidebarVisibility());
    } catch (error) {
      this.model.navigationError = error instanceof Error ? error.message : 'failed';
      return false;
    }
    const previousConfig = this.model.sidebarConfig;
    const previousStart = this.model.startPageKey;
    this.model.applyNavigationConfig(payload, false);
    this.model.navigationError = '';

    if (this.model.demo) {
      this.model.navigationSyncStatus = 'localOnly';
      this.navPendingUpload = false;
      this.navPagesPendingUpload = false;
      this.navStartPendingUpload = false;
      this.publishNavigationToParent();
      return true;
    }
    if (!this.model.connected || !this.repository) {
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      this.model.navigationSyncStatus = 'error';
      this.publishNavigationToParent();
      return false;
    }
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    this.model.navigationSaving = true;
    try {
      const response = await repo.call('/api/v1/navigation', 'PUT', payload);
      if (!this.model.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      this.navPendingUpload = false;
      this.navPagesPendingUpload = false;
      this.navStartPendingUpload = false;
      this.model.navigationSaving = false;
      this.model.applyNavigationConfig(response, true);
      this.publishNavigationToParent();
      return true;
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.model.navigationSyncStatus = 'localOnly';
        this.model.navigationError = '';
        this.publishNavigationToParent();
        return true;
      }
      if (error instanceof HttpFailure && error.status === 403) {
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.model.navigationSyncStatus = 'readOnly';
        this.model.navigationError = 'navigation_read_only';
        if (this.navAuthoritativeConfig) {
          this.model.sidebarConfig = this.navAuthoritativeConfig;
          const authParsed = Wire.parse(this.navAuthoritativeConfig);
          this.model.startPageKey = typeof authParsed['start'] === 'string' ? (authParsed['start'] as string) : '';
        } else {
          this.model.sidebarConfig = previousConfig;
          this.model.startPageKey = previousStart;
        }
        this.publishNavigationToParent();
        return false;
      }
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      this.model.navigationSyncStatus = 'error';
      this.model.navigationError = error instanceof Error && error.message ? error.message : 'failed';
      return false;
    } finally {
      if (this.model.owns(generation, scope) && seq === this.navEditSequence) {
        this.model.navigationSaving = false;
      }
    }
  }
  private publishNavigationToParent(): void {
    const parent = this.host.directoryParent();
    if (parent && parent.scope() === this.model.scope() && parent.profile.hubId === this.model.profile.hubId) {
      parent.sidebarConfig = this.model.sidebarConfig;
      parent.startPageKey = this.model.startPageKey;
      parent.navigationSyncStatus = this.model.navigationSyncStatus;
      this.host.peerSessionStore(parent).navAuthoritativeConfig = this.navAuthoritativeConfig;
    }
  }
  conversationBySession(sid: string, machine: string): ResourceRow | undefined {
    return this.conversationBySessionCache.get(this.model.conversations, sid, machine);
  }

  conversationById(id: string, machine: string): ResourceRow | undefined {
    return this.conversationByIdCache.get(this.model.conversations, id, machine);
  }

  revisionSessionRow(row: ResourceRow = this.model.selected): ResourceRow { return this.sessionRow(row); }
  revisionConversationRow(row: ResourceRow = this.model.selected): ResourceRow | undefined {
    return this.conversationBySession(row.session || row.id, row.machine);
  }

  cachedSessionByTarget(targetKey: string): ResourceRow | undefined {
    const scope = this.model.scope();
    if (scope !== this.sessionByTargetScope) {
      this.sessionByTargetScope = scope;
      this.sessionByTargetCache = new SnapshotIndexCache<ResourceRow>();
    }
    return this.sessionByTargetCache.get(this.model.sessions, targetKey, (item: ResourceRow): string => this.model.target(item));
  }

  cachedSessionByMachineSession(machine: string, sid: string): ResourceRow | undefined {
    return this.sessionByMachineSessionCache.get(this.model.sessions, machineSessionCacheKey(machine, sid),
      (item: ResourceRow): string => machineSessionCacheKey(item.machine, item.session || item.id));
  }

  mainActivityRow(): ResourceRow | undefined {
    if (!this.model.mainId) return undefined;
    const hit = this.conversationById(this.model.mainId, this.model.mainMachineId);
    if (!hit || this.isMainActivityRow(hit)) return hit;
    return this.model.conversations.find((row: ResourceRow): boolean => this.isMainActivityRow(row));
  }

  isMainActivityRow(row: ResourceRow): boolean {
    return row.kind === 'conversation' && !!this.model.mainId && row.id === this.model.mainId &&
      (!this.model.mainMachineId || row.machine === this.model.mainMachineId) && (!row.group || row.group === this.model.profile.id) &&
      (!row.manager || row.manager === this.model.profile.manager);
  }
  directoryOwnerFor(row: ResourceRow): ClientModel | undefined {
    const group = row.group || this.model.profile.id;
    if (group === this.model.profile.id && row.manager === this.model.profile.manager) return this.model;
    return Array.from(this.host.views().values()).find((view: ClientModel): boolean => !this.host.retired(view) && view.profile.id === group && view.profile.manager === row.manager);
  }
  directoryOwners(): ClientModel[] { const owners: ClientModel[] = [this.model]; for (const owner of this.host.views().values()) if (!this.host.retired(owner) && !this.host.forgettingProfiles().has(owner.profile.id)) owners.push(owner); return owners; }
  workspaceName(profile: HubProfile): string {
    return this.host.workspaceNames().get(profile.id) || profile.name || tr('hub');
  }
  workspaceStatus(profile: HubProfile): string {
    if (profile.id === this.model.profile.id) {
      if (this.pairingRequired) return 'workspace_pair_again';
      return this.model.connected ? 'online' : this.model.error ? 'offline' : 'workspace_disconnected';
    }
    const views = Array.from(this.host.views().values()).filter((view: ClientModel): boolean => !this.host.retired(view) && view.profile.id === profile.id);
    if (views.some((view: ClientModel): boolean => view.connected)) return 'online';
    if (views.some((view: ClientModel): boolean => this.host.pairingRequired(view))) return 'workspace_pair_again';
    return views.some((view: ClientModel): boolean => !!view.error) ? 'offline' : 'workspace_disconnected';
  }
  groupName(row: ResourceRow): string {
    const profile = this.model.profiles.find((p: HubProfile): boolean => p.id === (row.group || this.model.profile.id)) || this.model.profile;
    return (this.host.directoryParent() || this.model).workspaceName(profile);
  }
  async refreshDirectory(): Promise<void> {
    if (this.model.isDetached() || this.model.demo) { this.host.publishDirectory(); return; }
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), owner = JSON.stringify([generation, scope]);
    if (this.directoryTask && this.directoryOwner === owner) return this.directoryTask;
    const task = this.loadDirectory(generation, scope); this.directoryTask = task; this.directoryOwner = owner;
    try { await task; } finally { if (this.directoryTask === task) this.directoryTask = undefined; }
  }
  private async loadDirectory(generation: number, scope: string): Promise<void> {
    this.model.directoryLoading = true; let unavailable = 0;
    const failedHubs: ResourceRow[] = [];
    const seenFailedProfileIds = new Set<string>();
    const noteUnavailable = (profile: HubProfile): void => {
      unavailable++;
      if (!seenFailedProfileIds.has(profile.id)) {
        seenFailedProfileIds.add(profile.id);
        const errRow = new ResourceRow();
        errRow.id = profile.id;
        errRow.title = this.model.workspaceName(profile);
        errRow.detail = 'directory_partly_unavailable';
        failedHubs.push(errRow);
      }
    };
    const profiles = this.model.profiles.slice();
    try {
      for (const profile of profiles) {
        if (!this.model.owns(generation, scope)) return;
        if (this.host.forgettingProfiles().has(profile.id)) continue;
        const target = new ResourceRow(); target.group = profile.id; target.manager = profile.manager;
        let view: ClientModel;
        try { view = await this.model.viewFor(target); if (view.connected) await view.refresh(); else noteUnavailable(profile); }
        catch (_) { noteUnavailable(profile); continue; }
        if (!this.model.owns(generation, scope)) return;
        const managers = view.managers.slice();
        for (const manager of managers) {
          if (!this.model.owns(generation, scope)) return;
          if (manager.id === view.profile.manager) continue;
          const scoped = new ResourceRow(); scoped.group = profile.id; scoped.manager = manager.id;
          try { const child = await this.model.viewFor(scoped); if (child.connected) await child.refresh(); else noteUnavailable(profile); } catch (_) { noteUnavailable(profile); }
        }
      }
    } finally {
      if (this.model.owns(generation, scope)) { this.model.directoryLoading = false; this.model.directoryUnavailable = unavailable; this.model.directoryUnavailableHubs = failedHubs; this.model.directoryReady = true; this.host.publishDirectory(); }
    }
  }
  private directoryRow(row: ResourceRow, view: ClientModel): DirectoryCopy {
    const group = view.profile.id, state = view.connected ? row.state : 'offline';
    const prior = this.directoryCopies.get(row);
    if (prior && prior.row.matches(row, group, state)) return prior;
    const copy = row.copy(group, state);
    const entry: DirectoryCopy = { row: copy, key: copy.key(), assistant: row.kind === 'session' && Wire.bool(row.data(), 'assistant') };
    this.directoryCopies.set(row, entry);
    return entry;
  }
  publishDirectory(): void {
    const parent = this.host.directoryParent();
    if (parent) { this.host.peerSessionStore(parent).publishDirectory(); return; }
    const sessions = new Map<string, ResourceRow>(), machines = new Map<string, ResourceRow>();
    const profiles = new Set<string>(this.model.profiles.map((profile: HubProfile): string => profile.id));
    if (this.model.demo || this.model.profile.debugMock) profiles.add(this.model.profile.id);
    const views: ClientModel[] = [this.model]; for (const view of this.host.views().values()) views.push(view);
    for (const view of views) {
      if (this.host.retired(view) || !profiles.has(view.profile.id) || this.host.forgettingProfiles().has(view.profile.id)) continue;
      for (const row of view.sessions) { if (Wire.bool(row.data(), 'deleted')) continue; const entry = this.directoryRow(row, view); if (!entry.assistant) sessions.set(entry.key, entry.row); }
      for (const row of view.machines) { const entry = this.directoryRow(row, view); machines.set(entry.key, entry.row); }
    }
    this.model.directorySessions = ResourceRow.reconcile(this.model.directorySessions, Array.from(sessions.values()));
    this.model.directoryMachines = ResourceRow.reconcile(this.model.directoryMachines, Array.from(machines.values()));
  }
  // Old briefing rows name a waiting card without its chat. Resolve it only from this owner's current snapshot.
  briefWaitingSession(cardID: string): ResourceRow | undefined {
    if (!cardID || !this.model.connected || this.host.attentionOwner() !== JSON.stringify([this.model.connectionGeneration(), this.model.scope()])) return undefined;
    const matches = this.host.attentionCards().filter((card: AgentAttentionCard): boolean => card.id === cardID && !!card.session);
    if (matches.length !== 1) return undefined;
    const card = matches[0];
    return this.model.sessions.find((row: ResourceRow): boolean => row.manager === this.model.profile.manager &&
      (!row.group || row.group === this.model.profile.id) && row.machine === card.machine && (row.session || row.id) === card.session);
  }

  needsYouQuestionEvidence(): AssistantQuestionEvidenceRow[] {
    if (!this.model.connected || this.host.attentionOwner() !== JSON.stringify([this.model.connectionGeneration(), this.model.scope()])) return [];
    return assistantQuestionEvidenceRows(this.host.attentionCards(), this.model.conversations, this.model.selected,
      this.model.profile.id, this.model.profile.manager);
  }

  phoneAgentBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    if (!this.model.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalAgentsNeedsYouCount(auth.countsViews, hub, auth.features, this.host.peerSessionStore(auth).countsRosterEntries(), this.model.profile.manager);
    if (canonical !== undefined) return canonical;
    const current = this.host.attentionOwner() === JSON.stringify([this.model.connectionGeneration(), this.model.scope()]);
    return waitingAgentBadge(this.model.sessions, this.model.todos, current ? this.host.attentionCards() : [],
      this.model.profile.id, this.model.profile.manager, muted, current);
  }
  phonePersonaCardsBadge(): number {
    if (!this.model.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalPersonaCardsCount(auth.countsViews, hub, auth.features, this.host.peerSessionStore(auth).countsRosterEntries(), this.model.profile.manager);
    if (canonical !== undefined) return canonical;
    if (this.host.attentionOwner() !== JSON.stringify([this.model.connectionGeneration(), this.model.scope()])) return 0;
    const conversationKeys = new Set<string>();
    for (const conv of this.model.conversations) {
      if (Wire.bool(conv.data(), 'archived')) continue;
      if (conv.group && conv.group !== this.model.profile.id) continue;
      if (conv.manager && conv.manager !== this.model.profile.manager) continue;
      conversationKeys.add((conv.machine || '') + '/' + (conv.session || conv.id));
    }
    for (const todo of this.model.todos) {
      if (todo.group && todo.group !== this.model.profile.id || todo.manager && todo.manager !== this.model.profile.manager) continue;
      const data = todo.data();
      if (!Wire.bool(data, 'quiet')) continue;
      for (const agent of Wire.rows(data, 'agents')) {
        conversationKeys.add(Wire.text(agent, 'machine_id') + '/' + Wire.text(agent, 'session_id'));
      }
    }
    let count = 0;
    for (const card of this.host.attentionCards()) {
      if (card.held || card.hidden || !card.session) continue;
      if (conversationKeys.has(card.machine + '/' + card.session)) count++;
    }
    return count;
  }
  /** The Agents badge's number over every assistant this directory lists: the dock, the widget and the tab draw it. */
  agentsNeedsYouTotal(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.model.directoryOwners().reduce((total: number, owner: ClientModel): number => total + owner.phoneAgentBadge(muted), 0);
  }
  /** The Persona dot's number (`persona_cards`) over every assistant this directory lists. */
  personaCardsTotal(): number {
    return this.model.directoryOwners().reduce((total: number, owner: ClientModel): number => total + owner.phonePersonaCardsBadge(), 0);
  }
  phoneNeedsYouBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.model.phoneAgentBadge(muted) + this.model.phonePersonaCardsBadge();
  }
  async restoreSnapshot(generation: number, scope: string): Promise<void> {
    try {
      const owner = this.host.heldOwner(), heldRevision = this.host.heldRevision(scope, owner);
      const snapshot = decodeSessionSnapshot(await new ChatDraftStore(this.host.local()).readSessionSnapshot(scope));
      // An unreadable snapshot (one stored before it was bounded was cut at 8 MiB) is no snapshot; the next sync replaces it.
      if (!this.model.owns(generation, scope) || heldRevision !== this.host.heldRevision(scope, owner) || !snapshot) return;
      const restored = this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean => receipt.scope !== scope);
      for (const saved of Wire.rows(snapshot, 'heldActions')) {
        const target = Wire.text(saved, 'target'), expected = new HeldAgentMessage();
        expected.id = Wire.text(saved, 'id'); if (!target || !expected.id) continue;
        expected.state = Wire.text(saved, 'state'); expected.line = Wire.text(saved, 'line'); expected.deleteOnly = Wire.bool(saved, 'deleteOnly');
        expected.queued = Wire.bool(saved, 'queued') && expected.state !== 'failed';
        expected.blocker = expected.state === 'failed' ? '' : Wire.text(saved, 'blocker');
        restored.push({ scope: scope, pairing: this.model.pairingRevision(), target: target, expected: expected, deleted: Wire.bool(saved, 'deleted') });
      }
      this.host.replaceHeldReceipts(owner, restored);
      this.model.sessionsReady = Wire.has(snapshot, 'sessions');
      this.model.sessions = Wire.rows(snapshot, 'sessions').map((data: Record<string, Object>): ResourceRow => this.cachedRow(data, 'session')).filter((row: ResourceRow): boolean => !Wire.bool(row.data(), 'deleted'));
      const restoredSidebar = sanitizeSnapshotSidebarConfig(Wire.text(snapshot, 'sidebarConfig')) || '';
      this.model.sidebarConfig = restoredSidebar;
      if (this.model.sidebarConfig) {
        const config=Wire.parse(this.model.sidebarConfig);
        this.model.mainId=Wire.text(config,'main'); this.model.mainMachineId=Wire.text(config,'main_machine_id');
        this.model.startPageKey = typeof config['start'] === 'string' ? (config['start'] as string) : '';
      }
      this.model.conversations = Wire.rows(snapshot, 'conversations').map((data: Record<string, Object>): ResourceRow => this.cachedRow(data, 'conversation')).filter((row: ResourceRow): boolean => !Wire.bool(row.data(), 'deleted')); this.host.publishDirectory();
    } catch (_) { if (this.model.owns(generation, scope)) this.model.error = 'cache_unavailable'; }
  }
  managerCapabilitiesRoster(): HarmonyManagerCapabilitiesEntry[] {
    return this.model.managers.map((row: ResourceRow): HarmonyManagerCapabilitiesEntry =>
      extractHarmonyManagerCapabilitiesEntry(row.id, row.data())
    );
  }
  managerSupportsCapabilitiesCatalog(managerId?: string): boolean {
    const target = ((managerId !== undefined ? managerId : '') || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
    return supportsHarmonyCapabilitiesCatalog(this.model.managerCapabilitiesRoster(), target);
  }
  managerDisplayName(managerId?: string): string {
    const target = ((managerId !== undefined ? managerId : '') || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
    const row = this.model.managers.find((item: ResourceRow): boolean => item.id.trim() === target);
    if (row) {
      const title = (row.title || Wire.text(row.data(), 'name')).trim();
      if (title) return title;
    }
    return target;
  }
  async refreshManagerRoster(): Promise<void> {
    if (!this.model.connected && !this.model.demo) return;
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const repo = this.model.repo();
    let rosterDefault = this.model.rosterDefaultId;
    try {
      const managers = await repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string, Object>): void => {
        const def = Wire.text(roster, 'default');
        if (def) rosterDefault = def;
      });
      if (!this.model.owns(generation, scope)) return;
      this.model.managers = ResourceRow.reconcile(this.model.managers, managers);
      this.model.rosterDefaultId = rosterDefault;
      this.host.updatePrivatePlacementAvailability();
      this.host.applyCountsRosterReconcile(this.activeHubKey());
    } catch (_) {
      // Older hubs without /api/v1/managers keep existing roster state.
    }
  }
  applyCountsFrame(payload: string): void {
    const target = this.countsAuthority();
    const hub = this.host.peerSessionStore(target).activeHubKey();
    if (!hub) return;
    const parsed = parseCountsFrame(payload);
    if (!parsed.valid) return;
    if (parsed.view === null) {
      const next = reduceCountsViews(target.countsViews, { event: 'arrivedEmpty', hub: hub, manager: parsed.manager });
      if (next !== target.countsViews) {
        target.countsViews = next;
        target.countsRevision++;
      }
      return;
    }
    const next = reduceCountsViews(target.countsViews, { event: 'arrived', hub: hub, manager: parsed.manager, view: parsed.view });
    if (next !== target.countsViews) {
      target.countsViews = next;
      target.countsRevision++;
      this.host.peerSessionStore(target).persistCountsViews(hub);
      this.host.notifyStatusHooks(target);
    }
  }
  queueRefresh(background: boolean = false): void {
    const canWait = background && (this.feedTimer === -1 || this.queuedRefreshCanWait);
    this.queuedRefreshCanWait = canWait;
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer);
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.feedTimer = setTimeout((): void => {
      this.feedTimer = -1;
      // A push may arrive after an in-flight GET already read the previous row.
      Promise.resolve(this.refreshTask).then(async (): Promise<void> => {
        if (!this.model.owns(generation, scope)) return;
        if (canWait && this.transcript?.readingHistory) { this.heldRefresh = true; return; }
        this.heldRefresh = false; await this.model.refresh(canWait);
      }).catch((error: Error): void => { if (this.model.owns(generation, scope)) this.host.failure(error); });
    }, 100);
  }
  async refresh(directoryEvent: boolean = false): Promise<void> {
    const owner = JSON.stringify([this.model.connectionGeneration(), this.model.scope()]);
    if (this.refreshTask && this.refreshOwner === owner) {
      if (directoryEvent || !this.directoryRefreshOnly) return this.refreshTask;
      await this.refreshTask;
      if (owner === JSON.stringify([this.model.connectionGeneration(),this.model.scope()])) await this.model.refresh();
      return;
    }
    this.directoryRefreshOnly = directoryEvent;
    const task = this.host.refreshCurrent(directoryEvent); this.refreshTask = task; this.refreshOwner = owner;
    try { await task; } finally { if (this.refreshTask === task) this.refreshTask = undefined; }
  }
  async refreshCurrent(directoryEvent: boolean = false): Promise<void> {
    if (this.model.demo && this.demoRepository) { this.host.refreshDemo(); if (this.model.isChat() && this.host.chatVisible()) await this.model.loadChat(this.model.selected); return; }
    if (!this.model.connected || !this.repository) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, owner = this.host.heldOwner(), heldRevision = this.host.heldRevision(scope, owner);
    const transport = repo.transport, membership = new RosterMembershipRead();
    const ownsRead = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    this.model.rosterMembershipRead = membership;
    let directoryDone = false, assistantDone = false;
    const retireRead = (): void => {
      if (directoryDone && assistantDone && this.model.rosterMembershipRead === membership) this.model.rosterMembershipRead = undefined;
    };
    this.model.busy = true;
    try {
      const startAssistantRev = this.host.assistantSettingsReadRev();
      const startArchiveEpoch = this.optimisticArchiveEpoch, startDeletionEpoch = this.deletionEpoch;
      const previousSessions = this.model.sessions, previousChats = this.model.conversations;
      const paged = this.model.features.includes('sessions_list');
      this.refreshStartedWithSessionsList = paged;
      const sessionsPromise = repo.sessions(paged);
      const acceptTotal = this.beginChatTotalRead();
      const assistantPromise = repo.call('/api/v1/assistant').then((snapshot: Record<string, Object>): Record<string, Object> => {
        acceptTotal(snapshot);
        if (this.model.rosterMembershipRead === membership && ownsRead() && this.model.connected && repo.transport === transport &&
            (paged || !this.model.sessionsReady || this.model.conversations.length === 0)) {
          this.landAssistantSnapshot(snapshot, true, this.host.assistantSettingsReadRev() === startAssistantRev, membership);
        }
        return snapshot;
      }).finally((): void => { assistantDone = true; retireRead(); });
      const fetched = await Promise.all([sessionsPromise, assistantPromise]);
      const sessions = fetched[0], assistant = fetched[1];
      const machines = await repo.machines();
      let managers: ResourceRow[] = [];
      let managersReadOk = false;
      let rosterDefault = this.model.rosterDefaultId;
      if (this.model.managers.length || this.model.features.includes('sessions_manager') || this.model.features.includes('managers')) {
        try { managers = await repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string,Object>): void => { rosterDefault = Wire.text(roster,'default'); }); managersReadOk = true; }
        catch (error) { if (!(error instanceof HttpFailure) || ![404,501].includes(error.status)) throw error as Error; }
      }
      if (!ownsRead() || this.model.rosterMembershipRead !== membership) return;
      if (heldRevision !== this.host.heldRevision(scope, owner)) { this.host.queueRefresh(); return; }
      const rawSessions = sessions.filter((row: ResourceRow): boolean => !Wire.bool(row.readData(), 'deleted'));
      const deleted = this.deletedConversationIds(assistant);
      const visibleSessions = this.withoutDeletedSessions(rawSessions, deleted);
      const liveSessions = this.host.preserveWithdrawnQueuedSummaries(
        this.model.sessions, this.applyOptimisticArchiveState(visibleSessions)
      );
      liveSessions.forEach((row: ResourceRow): string => row.group = this.model.profile.id); machines.forEach((row: ResourceRow): string => row.group = this.model.profile.id);
      this.model.sessions = ResourceRow.reconcile(this.model.sessions, liveSessions);
      this.model.sessionsReady = true;
      if (paged) {
        this.initialSessionsListHydrated = true;
        this.initialHydratedKey = JSON.stringify([generation, scope]);
      }
      this.model.machines = ResourceRow.reconcile(this.model.machines, machines);
      this.model.managers = ResourceRow.reconcile(this.model.managers, managers);
      this.model.rosterDefaultId = rosterDefault;
      if (managersReadOk) {
        this.host.applyCountsRosterReconcile(this.activeHubKey());
      }
      if (managersReadOk && repo.transport === transport) {
        const carrier = this.model.managers.find((row: ResourceRow): boolean => row.id === this.host.placementReads().carrier);
        if (carrier) void this.host.placementReads().setCarrierAvailable(carrier.id, Wire.bool(carrier.data(), UI_PLACEMENTS_FEATURE));
        this.host.updatePrivatePlacementAvailability();
      }
      if (!this.model.isDetached() && this.syncedGeneration !== generation) {
        this.syncedGeneration = generation;
        try {
          hilog.info(0x0000, 'PersonaNet', 'initial_sync_complete %{public}s', this.model.features.includes('sessions_list') ? 'paged' : 'legacy');
        } catch (_) { /* Diagnostics must not interrupt synchronization. */ }
      }
      this.host.updateSendFeedbackSessions(this.model.sessions);
      this.host.settleWithdrawnQueuedForSessions(this.model.sessions);
      this.host.notifyStatusHooks();
      this.host.reconcileHeldReceipts(owner, scope, 'session');
      this.host.publishDirectory();
      if (!this.model.isDetached()) nativeLiveView.syncFromModel(this.model).catch((): void => {});
      const beforeSelection = this.model.selected, beforeRaw = beforeSelection.raw, beforeState = beforeSelection.state;
      if (this.model.selected.kind === 'session') {
        const archived = Wire.bool(this.model.selected.data(), 'archived');
        const selected = this.cachedSessionByTarget(this.model.target(this.model.selected)) ||
          (archived || this.model.selected.session.includes('@') ? this.model.sessionFamily(this.model.selected).find(this.model.selected) : undefined);
        if (selected) {
          if (!this.model.selected.matches(selected)) this.model.selected = selected;
          this.host.settleWithdrawnQueuedForSessions([selected]);
        }
        else if (archived) this.host.clearPendingDecisions();
        else { this.model.selected.raw = JSON.stringify(Wire.payload(['read_only'], [true])); this.model.selected.state = 'unknown'; this.host.clearPendingDecisions(); }
        this.host.reconcileMessageCopies();
      }
      const rawConversations = this.landAssistantSnapshot(assistant, false,
        this.host.assistantSettingsReadRev() === startAssistantRev, membership, deleted);
      if (Array.isArray(assistant['conversations'])) {
        this.reconcileOptimisticArchiveSnapshot(startArchiveEpoch, rawSessions, rawConversations);
        this.reconcileDeletedConversations(startDeletionEpoch, rawSessions, rawConversations);
      }
      this.host.reconcileHeldReceipts(owner, scope, 'conversation');
      this.indexDirectoryArchive();
      if (this.model.selected.kind === 'conversation') {
        const current = this.conversationById(this.model.selected.id, this.model.selected.machine);
        if (current) this.model.selected = current;
      }
      const heldActions = this.host.heldReceipts(owner).filter((receipt: HeldActionReceipt): boolean => receipt.scope === scope)
        .map((receipt: HeldActionReceipt): Record<string, Object> => this.cachedHeldAction(receipt));
      const revision = repo.sessionListRevision;
      const stamp = revision ? JSON.stringify([generation, revision, heldRevision, heldActions.length, this.model.sidebarConfig]) : '';
      if (!stamp || stamp !== this.savedSnapshotStamp || previousSessions !== this.model.sessions || previousChats !== this.model.conversations) {
        this.savedSnapshotStamp = '';
        const snapshotEpoch = this.deletionEpoch;
        const current = (): boolean => ownsRead() && this.host.heldRevision(scope, owner) === heldRevision && this.deletionEpoch === snapshotEpoch;
        try {
          await new ChatDraftStore(this.host.local()).saveSessionSnapshot(scope, this.model.sessions, this.model.conversations, heldActions, current, this.model.sidebarConfig);
          if (current()) this.savedSnapshotStamp = stamp;
        } catch (_) { if (ownsRead()) this.model.error = 'cache_unavailable'; }
      }
      if (!ownsRead()) return;
      const sameSession = this.model.selected.kind === 'session' && this.model.selected === beforeSelection &&
        this.model.selected.raw === beforeRaw && this.model.selected.state === beforeState;
      const subscribed = directoryEvent && sameSession && this.host.transcriptKey() === this.model.target() && this.transcript?.canDeferDirectoryRead();
      if (this.model.isChat() && this.host.chatVisible() && !subscribed) await this.model.loadChat(this.model.selected);
      else if (this.model.isChat() && (this.host.decisionsVisible() || this.host.chatVisible())) await this.model.refreshDecisions();
      else this.host.readInteractionSnapshot().catch((): void => {});
      if (!ownsRead()) return;
      this.host.refreshPhoneList('todo', repo, generation, scope, false).catch((): void => {});
      if (this.model.section === 2) await this.host.refreshPhoneList('inbox', repo, generation, scope, true);
      else if (!this.model.isDetached()) this.host.refreshPhoneList('inbox', repo, generation, scope, false).catch((): void => {});
      if (!ownsRead()) return;
      this.model.refreshAgentsDisplay(repo, generation, scope).catch((): void => {});
      this.model.refreshTurnChangesSettings(repo, generation, scope).catch((): void => {});
      this.model.refreshNavigation(repo, generation, scope).catch((): void => {});
      this.model.refreshTodayTokens(repo, generation, scope).catch((): void => {});
    } catch (error) { if (ownsRead()) this.host.failure(error as Error); }
    finally {
      directoryDone = true; retireRead();
      if (ownsRead()) { this.model.busy = false; this.host.publishDirectory(); this.host.syncSideViews(); }
    }
  }
  private syncViewsAgentsDisplay(profileId: string, supported: boolean, enabled: boolean, keepSeenSupported: boolean = this.model.keepSeenUnreadSupported, keepSeen: boolean = this.model.keepSeenUnread): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        view.agentsDisplaySupported = supported;
        view.useHerdrTabName = enabled;
        view.keepSeenUnreadSupported = keepSeenSupported;
        view.keepSeenUnread = keepSeen;
      }
    }
  }
  anyDisplaySettingSaving(): boolean {
    return this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving || this.model.unreadQuietSaving;
  }
  unreadQuietDisplayStateView(): UnreadQuietDisplayState {
    return {
      hideBackgroundUnreadSupported: this.model.hideBackgroundUnreadSupported,
      hideBackgroundUnread: this.model.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: this.model.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: this.model.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: this.model.unreadQuietOriginsSupported,
      unreadQuietOrigins: this.model.unreadQuietOrigins,
      unreadQuietPrefixesSupported: this.model.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: this.model.unreadQuietPrefixes,
      unreadSettleHoursSupported: this.model.unreadSettleHoursSupported,
      unreadSettleHours: this.model.unreadSettleHours
    };
  }
  private applyHideAgentIntroduced(profileId: string, supported: boolean, enabled: boolean): void {
    if (profileId !== this.model.profile.id) return;
    this.model.hideAgentIntroducedUnreadSupported = supported;
    this.model.broadHideAgentIntroducedUnread = enabled;
    const effective = isAnyQuietUnreadActiveState(this.unreadQuietDisplayStateView(), enabled);
    this.model.hideAgentIntroducedUnread = effective;
    for (const v of this.host.views().values()) if (v.profile.id === profileId && !this.host.retired(v)) {
      v.hideAgentIntroducedUnreadSupported = supported;
      v.broadHideAgentIntroducedUnread = enabled;
      v.hideAgentIntroducedUnread = effective;
    }
  }
  unreadQuietDisplayState(): UnreadQuietDisplayState {
    return copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
  }
  hasSelectiveUnreadRules(): boolean {
    return hasSelectiveUnreadRulesState(this.unreadQuietDisplayStateView());
  }
  isSelectiveOnlyUnread(): boolean {
    return isSelectiveOnlyUnreadState(this.unreadQuietDisplayStateView(), this.model.broadHideAgentIntroducedUnread);
  }
  hasAnyQuietUnreadActive(): boolean {
    return isAnyQuietUnreadActiveState(this.unreadQuietDisplayStateView(), this.model.broadHideAgentIntroducedUnread);
  }
  hasAnyUnreadQuietSettingsSupported(): boolean {
    return this.model.hideBackgroundUnreadSupported ||
      this.model.hideRoutineTaskUnreadSupported ||
      this.model.unreadQuietOriginsSupported ||
      this.model.unreadQuietPrefixesSupported ||
      this.model.unreadSettleHoursSupported;
  }
  private resetUnreadQuietState(): void {
    const empty = emptyUnreadQuietDisplayState();
    this.model.broadHideAgentIntroducedUnread = false;
    this.model.hideAgentIntroducedUnread = false;
    this.model.hideBackgroundUnreadSupported = empty.hideBackgroundUnreadSupported;
    this.model.hideBackgroundUnread = empty.hideBackgroundUnread;
    this.model.hideRoutineTaskUnreadSupported = empty.hideRoutineTaskUnreadSupported;
    this.model.hideRoutineTaskUnread = empty.hideRoutineTaskUnread;
    this.model.unreadQuietOriginsSupported = empty.unreadQuietOriginsSupported;
    this.model.unreadQuietOrigins = [];
    this.model.unreadQuietPrefixesSupported = empty.unreadQuietPrefixesSupported;
    this.model.unreadQuietPrefixes = [];
    this.model.unreadSettleHoursSupported = empty.unreadSettleHoursSupported;
    this.model.unreadSettleHours = 0;
    this.model.agentsDisplaySaving = false;
    this.model.hideAgentIntroducedUnreadSaving = false;
    this.model.unreadQuietSaving = false;
    this.agentsDisplaySaveSeq++;
    this.hideAgentIntroducedSaveSeq++;
    this.unreadQuietSaveSeq++;
  }
  applyUnreadQuietState(profileId: string, next: UnreadQuietDisplayState): void {
    if (profileId !== this.model.profile.id) return;
    this.model.hideBackgroundUnreadSupported = next.hideBackgroundUnreadSupported;
    this.model.hideBackgroundUnread = next.hideBackgroundUnread;
    this.model.hideRoutineTaskUnreadSupported = next.hideRoutineTaskUnreadSupported;
    this.model.hideRoutineTaskUnread = next.hideRoutineTaskUnread;
    this.model.unreadQuietOriginsSupported = next.unreadQuietOriginsSupported;
    this.model.unreadQuietOrigins = next.unreadQuietOrigins.slice();
    this.model.unreadQuietPrefixesSupported = next.unreadQuietPrefixesSupported;
    this.model.unreadQuietPrefixes = next.unreadQuietPrefixes.slice();
    this.model.unreadSettleHoursSupported = next.unreadSettleHoursSupported;
    this.model.unreadSettleHours = next.unreadSettleHours;
    const effective = isAnyQuietUnreadActiveState(next, this.model.broadHideAgentIntroducedUnread);
    this.model.hideAgentIntroducedUnread = effective;
    for (const v of this.host.views().values()) {
      if (v.profile.id === profileId && !this.host.retired(v)) {
        v.hideBackgroundUnreadSupported = next.hideBackgroundUnreadSupported;
        v.hideBackgroundUnread = next.hideBackgroundUnread;
        v.hideRoutineTaskUnreadSupported = next.hideRoutineTaskUnreadSupported;
        v.hideRoutineTaskUnread = next.hideRoutineTaskUnread;
        v.unreadQuietOriginsSupported = next.unreadQuietOriginsSupported;
        v.unreadQuietOrigins = next.unreadQuietOrigins.slice();
        v.unreadQuietPrefixesSupported = next.unreadQuietPrefixesSupported;
        v.unreadQuietPrefixes = next.unreadQuietPrefixes.slice();
        v.unreadSettleHoursSupported = next.unreadSettleHoursSupported;
        v.unreadSettleHours = next.unreadSettleHours;
        v.hideAgentIntroducedUnread = effective;
      }
    }
  }
  private syncViewsBotmuxDisplayMode(profileId: string, mode: BotmuxDisplayMode): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        this.host.peerSessionStore(view).botmuxDisplayModeRevision++;
        view.botmuxDisplayMode = mode;
      }
    }
  }
  private syncViewsShowBotmux(profileId: string, supported: boolean, showBotmux: boolean, ownerUnionId?: string): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        view.showBotmuxSupported = supported;
        view.showBotmux = showBotmux;
        view.botmuxOwnerUnionId = ownerUnionId;
      }
    }
  }
  private syncViewsTurnChanges(profileId: string): void {
    for (const view of this.host.views().values()) {
      if (view.profile.id === profileId && !this.host.retired(view)) {
        const prev = view.turnChangesShown;
        view.turnChangesShown = this.model.turnChangesShown;
        view.turnChangesConfigured = this.model.turnChangesConfigured;
        view.turnChangesCanWrite = this.model.turnChangesCanWrite;
        view.turnChangesUnsupported = this.model.turnChangesUnsupported;
        view.turnChangesError = this.model.turnChangesError;
        if (prev !== view.turnChangesShown && this.host.renderedMessages(view).length > 0) {
          this.host.publishMessages(view);
        }
      }
    }
  }
  persistAgentsDisplayCache(profileId: string): Promise<void> {
    if (this.model.demo) return Promise.resolve();
    const k: string[] = [], v: Object[] = [];
    if (this.model.agentsDisplaySupported) { k.push('use_herdr_tab_name'); v.push(this.model.useHerdrTabName); }
    if (this.model.keepSeenUnreadSupported) { k.push('keep_seen_unread'); v.push(this.model.keepSeenUnread); }
    if (this.model.hideAgentIntroducedUnreadSupported) { k.push('hide_agent_introduced_unread'); v.push(this.model.broadHideAgentIntroducedUnread); }
    if (this.model.hideBackgroundUnreadSupported) { k.push('hide_background_unread'); v.push(this.model.hideBackgroundUnread); }
    if (this.model.hideRoutineTaskUnreadSupported) { k.push('hide_routine_task_unread'); v.push(this.model.hideRoutineTaskUnread); }
    if (this.model.unreadQuietOriginsSupported) { k.push('unread_quiet_origins'); v.push(this.model.unreadQuietOrigins.slice()); }
    if (this.model.unreadQuietPrefixesSupported) { k.push('unread_quiet_prefixes'); v.push(this.model.unreadQuietPrefixes.slice()); }
    if (this.model.unreadSettleHoursSupported) { k.push('unread_settle_hours'); v.push(this.model.unreadSettleHours); }
    if (this.model.showBotmuxSupported) { k.push('show_botmux'); v.push(this.model.showBotmux); }
    if (this.model.turnChangesShown !== null && !this.model.turnChangesUnsupported) { k.push('turn_changes_shown'); v.push(this.model.turnChangesShown === true); }
    return this.host.local().put(this.host.agentsDisplayKey(profileId), k.length ? JSON.stringify(Wire.payload(k, v)) : '{}').catch((): void => {});
  }
  dismissAgentIntroducedUnreadHint(): void { this.model.agentIntroducedUnreadHintDismissed = true; this.host.local().put('agents-introduced-unread-hint-dismissed', '1').catch((): void => {}); }

  async refreshNavigation(repo: HubRepository, generation: number, scope: string): Promise<void> {
    const seqAtStart = this.navEditSequence;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo && this.navEditSequence === seqAtStart;
    if (this.model.demo || !current()) return;
    if (this.navPendingUpload) {
      const pages = this.model.sidebarPagesConfig();
      const sendPages = this.navPagesPendingUpload || !this.navStartPendingUpload;
      try {
        const patch: Record<string, Object> = buildNavigationPutPayload({
          pages: sendPages ? pages : undefined,
          start: this.navStartPendingUpload ? this.model.startPageKey : (this.model.startPageKey || undefined)
        }, Wire.parse(this.model.sidebarConfig), this.model.supportsSidebarVisibility());
        const pushed = await repo.call('/api/v1/navigation', 'PUT', patch, '', current);
        if (!current()) return;
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.model.applyNavigationConfig(pushed, true);
        return;
      } catch (error) {
        if (!current()) return;
        if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
          this.navPendingUpload = false;
          this.navPagesPendingUpload = false;
          this.navStartPendingUpload = false;
          this.model.navigationSyncStatus = 'localOnly';
          return;
        }
        if (error instanceof HttpFailure && error.status === 403) {
          this.navPendingUpload = false;
          this.navPagesPendingUpload = false;
          this.navStartPendingUpload = false;
          this.model.navigationSyncStatus = 'readOnly';
        }
      }
    }
    try {
      const result = await repo.call('/api/v1/navigation');
      if (!current() || this.navPendingUpload) return;
      this.model.applyNavigationConfig(result, true);
    } catch (error) {
      if (!current()) return;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.model.navigationSyncStatus = 'localOnly';
      } else if (error instanceof HttpFailure && error.status === 403) {
        this.model.navigationSyncStatus = 'readOnly';
      }
      /* Older hubs omit /api/v1/navigation; leave existing page visibility untouched. */
    }
  }
  async refreshTodayTokens(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.todayTokensRefreshing || !this.model.connected) return;
    const tokenEpoch = ++this.todayTokensEpoch;
    this.todayTokensRefreshing = true;
    try {
      let total = 0;
      try {
        const rawDays = await repo.call('/api/v1/usage/days?days=2');
        if (!this.model.owns(generation, scope) || this.repository !== repo) return;
        total = todayTokensFromUsageDays(rawDays, Date.now());
      } catch (_) {
        total = 0;
      }
      if (total <= 0) {
        try {
          const rawMetrics = await repo.call('/api/v1/metrics');
          if (!this.model.owns(generation, scope) || this.repository !== repo) return;
          total = todayTokensFromMetrics(rawMetrics);
        } catch (_) {}
      }
      if (!this.model.owns(generation, scope) || this.repository !== repo) return;
      if (total !== this.model.todayTokens) {
        this.model.todayTokens = total;
        if (this.context && !this.model.isDetached() && this.model.ready) {
          scheduleWidgetSnapshotSync(this.context, this.model);
        }
      }
    } finally {
      if (tokenEpoch === this.todayTokensEpoch) {
        this.todayTokensRefreshing = false;
      }
    }
  }
  async refreshAgentsDisplay(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving || this.model.unreadQuietSaving) return;
    const rev = this.agentsDisplayRevision;
    try {
      const result = await repo.call('/api/v1/agents/display-settings');
      if (!this.model.owns(generation, scope) || rev !== this.agentsDisplayRevision || this.model.agentsDisplaySaving || this.model.hideAgentIntroducedUnreadSaving || this.model.unreadQuietSaving) return;
      const keepSupported = typeof result['keep_seen_unread'] === 'boolean';
      const keepEnabled = keepSupported ? result['keep_seen_unread'] === true : false;
      this.model.keepSeenUnreadSupported = keepSupported;
      this.model.keepSeenUnread = keepEnabled;
      if (typeof result['use_herdr_tab_name'] === 'boolean') {
        const enabled = result['use_herdr_tab_name'] === true;
        this.model.agentsDisplaySupported = true;
        this.model.useHerdrTabName = enabled;
        this.syncViewsAgentsDisplay(this.model.profile.id, true, enabled, keepSupported, keepEnabled);
      } else {
        this.model.agentsDisplaySupported = false;
        this.model.useHerdrTabName = false;
        this.syncViewsAgentsDisplay(this.model.profile.id, false, false, keepSupported, keepEnabled);
      }
      const parsedDisplay = parseAgentsDisplaySettings(result);
      this.model.showBotmuxSupported = parsedDisplay.showBotmuxSupported;
      this.model.showBotmux = parsedDisplay.showBotmux;
      this.model.botmuxOwnerUnionId = parsedDisplay.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(this.model.profile.id, this.model.showBotmuxSupported, this.model.showBotmux, this.model.botmuxOwnerUnionId);
      const hasHide = typeof result['hide_agent_introduced_unread'] === 'boolean';
      this.applyHideAgentIntroduced(this.model.profile.id, hasHide, hasHide && result['hide_agent_introduced_unread'] === true);
      this.applyUnreadQuietState(this.model.profile.id, parseUnreadQuietDisplayState(result));
      if (this.model.showBotmuxSupported) this.host.publishDirectory();
      this.host.persistAgentsDisplayCache(this.model.profile.id);
    } catch (error) {
      if (error instanceof HttpFailure && [404, 501].includes(error.status) && this.model.owns(generation, scope) && rev === this.agentsDisplayRevision) {
        this.model.agentsDisplaySupported = false;
        this.model.useHerdrTabName = false;
        this.model.keepSeenUnreadSupported = false;
        this.model.keepSeenUnread = false;
        this.model.showBotmuxSupported = false;
        this.model.showBotmux = true;
        this.model.botmuxOwnerUnionId = undefined;
        this.syncViewsAgentsDisplay(this.model.profile.id, false, false, false, false);
        this.syncViewsShowBotmux(this.model.profile.id, false, true, undefined);
        this.applyHideAgentIntroduced(this.model.profile.id, false, false);
        this.applyUnreadQuietState(this.model.profile.id, emptyUnreadQuietDisplayState());
        void this.host.persistAgentsDisplayCache(this.model.profile.id);
        this.host.publishDirectory();
      }
    }
  }
  async setUseHerdrTabName(enabled: boolean): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.useHerdrTabName;
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.agentsDisplaySaveSeq;
    this.model.agentsDisplaySaving = true;
    this.model.useHerdrTabName = enabled;
    this.syncViewsAgentsDisplay(profileId, true, enabled, this.model.keepSeenUnreadSupported, this.model.keepSeenUnread);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['use_herdr_tab_name'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['use_herdr_tab_name'] === 'boolean' ? result['use_herdr_tab_name'] === true : enabled;
      this.model.agentsDisplaySupported = true;
      this.model.useHerdrTabName = acknowledged;
      this.syncViewsAgentsDisplay(profileId, true, acknowledged, this.model.keepSeenUnreadSupported, this.model.keepSeenUnread);
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.model.useHerdrTabName = previous;
        this.syncViewsAgentsDisplay(profileId, true, previous, this.model.keepSeenUnreadSupported, this.model.keepSeenUnread);
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.agentsDisplaySaveSeq) this.model.agentsDisplaySaving = false;
    }
  }
  async setKeepSeenUnread(enabled: boolean): Promise<boolean> {
    if ((!this.model.connected && !this.model.demo) || !this.repository || !this.model.keepSeenUnreadSupported || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.keepSeenUnread;
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.agentsDisplaySaveSeq;
    this.model.agentsDisplaySaving = true;
    this.model.keepSeenUnread = enabled;
    this.syncViewsAgentsDisplay(profileId, this.model.agentsDisplaySupported, this.model.useHerdrTabName, true, enabled);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['keep_seen_unread'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['keep_seen_unread'] === 'boolean' ? result['keep_seen_unread'] === true : enabled;
      this.model.keepSeenUnreadSupported = true;
      this.model.keepSeenUnread = acknowledged;
      this.syncViewsAgentsDisplay(profileId, this.model.agentsDisplaySupported, this.model.useHerdrTabName, true, acknowledged);
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.model.keepSeenUnread = previous;
        this.syncViewsAgentsDisplay(profileId, this.model.agentsDisplaySupported, this.model.useHerdrTabName, true, previous);
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.agentsDisplaySaveSeq) this.model.agentsDisplaySaving = false;
    }
  }
  async setHideAgentIntroducedUnread(enabled: boolean): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id, rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.hideAgentIntroducedSaveSeq;
    this.model.hideAgentIntroducedUnreadSaving = true;
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['hide_agent_introduced_unread'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = typeof result['hide_agent_introduced_unread'] === 'boolean' ? result['hide_agent_introduced_unread'] === true : enabled;
      this.applyHideAgentIntroduced(profileId, true, ack);
      this.host.publishDirectory();
      await this.host.persistAgentsDisplayCache(profileId);
      return this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) this.host.failure(error as Error);
      return false;
    } finally {
      if (saveSeq === this.hideAgentIntroducedSaveSeq) this.model.hideAgentIntroducedUnreadSaving = false;
    }
  }
  private withoutQuietFieldSupport(base: UnreadQuietDisplayState, field: string): UnreadQuietDisplayState {
    const next = copyUnreadQuietDisplayState(base);
    return {
      hideBackgroundUnreadSupported: field === 'hide_background_unread' ? false : next.hideBackgroundUnreadSupported,
      hideBackgroundUnread: field === 'hide_background_unread' ? false : next.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: field === 'hide_routine_task_unread' ? false : next.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: field === 'hide_routine_task_unread' ? false : next.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: field === 'unread_quiet_origins' ? false : next.unreadQuietOriginsSupported,
      unreadQuietOrigins: field === 'unread_quiet_origins' ? [] : next.unreadQuietOrigins,
      unreadQuietPrefixesSupported: field === 'unread_quiet_prefixes' ? false : next.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: field === 'unread_quiet_prefixes' ? [] : next.unreadQuietPrefixes,
      unreadSettleHoursSupported: field === 'unread_settle_hours' ? false : next.unreadSettleHoursSupported,
      unreadSettleHours: field === 'unread_settle_hours' ? 0 : next.unreadSettleHours
    };
  }
  private async saveUnreadQuietSetting(field: string, value: Object, optimistic: UnreadQuietDisplayState): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.unreadQuietDisplayState();
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.unreadQuietSaveSeq;
    let shouldRefresh = false;
    let serverApplied = false;
    this.model.unreadQuietSaving = true;
    this.applyUnreadQuietState(profileId, optimistic);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload([field], [value]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = parseUnreadQuietDisplayState(result);
      if (!hasAckForQuietField(ack, field)) {
        // Do not persist an unconfirmed optimistic value if the hub omitted the target field.
        this.applyUnreadQuietState(profileId, this.withoutQuietFieldSupport(previous, field));
        this.host.publishDirectory();
        serverApplied = true;
        await this.host.persistAgentsDisplayCache(profileId).catch((): void => {});
        shouldRefresh = true;
        return false;
      }
      const merged: UnreadQuietDisplayState = {
        hideBackgroundUnreadSupported: ack.hideBackgroundUnreadSupported || optimistic.hideBackgroundUnreadSupported,
        hideBackgroundUnread: ack.hideBackgroundUnreadSupported ? ack.hideBackgroundUnread : optimistic.hideBackgroundUnread,
        hideRoutineTaskUnreadSupported: ack.hideRoutineTaskUnreadSupported || optimistic.hideRoutineTaskUnreadSupported,
        hideRoutineTaskUnread: ack.hideRoutineTaskUnreadSupported ? ack.hideRoutineTaskUnread : optimistic.hideRoutineTaskUnread,
        unreadQuietOriginsSupported: ack.unreadQuietOriginsSupported || optimistic.unreadQuietOriginsSupported,
        unreadQuietOrigins: ack.unreadQuietOriginsSupported ? ack.unreadQuietOrigins : optimistic.unreadQuietOrigins.slice(),
        unreadQuietPrefixesSupported: ack.unreadQuietPrefixesSupported || optimistic.unreadQuietPrefixesSupported,
        unreadQuietPrefixes: ack.unreadQuietPrefixesSupported ? ack.unreadQuietPrefixes : optimistic.unreadQuietPrefixes.slice(),
        unreadSettleHoursSupported: ack.unreadSettleHoursSupported || optimistic.unreadSettleHoursSupported,
        unreadSettleHours: ack.unreadSettleHoursSupported ? ack.unreadSettleHours : optimistic.unreadSettleHours
      };
      this.applyUnreadQuietState(profileId, merged);
      this.host.publishDirectory();
      serverApplied = true;
      await this.host.persistAgentsDisplayCache(profileId).catch((): void => {});
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      shouldRefresh = true;
      // Verify raw wire acknowledgement before lossy display normalization while retaining authoritative display state.
      return doesRawAckMatchQuietField(result, field, value);
    } catch (error) {
      if (!serverApplied && this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.applyUnreadQuietState(profileId, previous);
        this.host.publishDirectory();
        void this.host.persistAgentsDisplayCache(profileId).catch((): void => {});
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.unreadQuietSaveSeq) this.model.unreadQuietSaving = false;
      if (shouldRefresh && this.model.owns(generation, scope) && this.repository === repo) {
        this.model.refresh().catch((): void => {});
      }
    }
  }
  async setHideBackgroundUnread(enabled: boolean): Promise<boolean> {
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('hide_background_unread', enabled, {
      hideBackgroundUnreadSupported: true,
      hideBackgroundUnread: enabled,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setHideRoutineTaskUnread(enabled: boolean): Promise<boolean> {
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('hide_routine_task_unread', enabled, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: true,
      hideRoutineTaskUnread: enabled,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setUnreadQuietOrigins(origins: string[]): Promise<boolean> {
    const uniqueInput = new Set<string>(origins);
    const clean = UNREAD_QUIET_ORIGINS.filter((item: string): boolean => uniqueInput.has(item));
    if (clean.length !== uniqueInput.size) return false;
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('unread_quiet_origins', clean, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: true,
      unreadQuietOrigins: clean.slice(),
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setUnreadQuietPrefixes(prefixes: string[]): Promise<boolean> {
    const clean: string[] = [];
    const seen = new Set<string>();
    for (let i = 0; i < prefixes.length; i++) {
      const trimmed = (prefixes[i] || '').trim();
      if (!trimmed) continue;
      if (CONTROL_CHAR_REGEX.test(trimmed)) return false;
      if (Array.from(trimmed).length > MAX_UNREAD_QUIET_PREFIX_RUNES) return false;
      if (!seen.has(trimmed)) {
        if (clean.length >= MAX_UNREAD_QUIET_PREFIXES) return false;
        seen.add(trimmed);
        clean.push(trimmed);
      }
    }
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('unread_quiet_prefixes', clean, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: true,
      unreadQuietPrefixes: clean.slice(),
      unreadSettleHoursSupported: cur.unreadSettleHoursSupported,
      unreadSettleHours: cur.unreadSettleHours
    });
  }
  async setUnreadSettleHours(hours: number): Promise<boolean> {
    if (!isValidUnreadSettleHours(hours)) return false;
    const cur = copyUnreadQuietDisplayState(this.unreadQuietDisplayStateView());
    return this.saveUnreadQuietSetting('unread_settle_hours', hours, {
      hideBackgroundUnreadSupported: cur.hideBackgroundUnreadSupported,
      hideBackgroundUnread: cur.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: cur.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: cur.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: cur.unreadQuietOriginsSupported,
      unreadQuietOrigins: cur.unreadQuietOrigins,
      unreadQuietPrefixesSupported: cur.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: cur.unreadQuietPrefixes,
      unreadSettleHoursSupported: true,
      unreadSettleHours: hours
    });
  }
  private landAssistantSnapshot(assistant: Record<string, Object>, immediate: boolean, applySettings: boolean,
    membership: RosterMembershipRead, deleted: Set<string> = this.deletedConversationIds(assistant)): ResourceRow[] {
    if (applySettings) {
      let settings = assistant;
      for (const id of deleted) settings = removeConversationFromSidebarConfig(settings, id);
      this.model.acceptSidebarConfig(settings);
      this.model.acceptAssistantSettings(settings, false, true);
      this.model.acceptConversationOrder(settings, true);
    }
    this.model.mainId = Wire.text(assistant, 'main');
    this.model.mainMachineId = Wire.text(assistant, 'main_machine_id', Wire.text(assistant, 'machine_id'));
    const conversations = Wire.rows(assistant, 'conversations')
      .filter((data: Record<string, Object>): boolean => !Wire.bool(data, 'deleted'))
      .map((data: Record<string, Object>): ResourceRow => {
        const row = ResourceRow.from(data, 'conversation'); row.group = this.model.profile.id; row.manager = this.model.profile.manager;
        if (!row.machine) row.machine = Wire.text(assistant, 'machine_id');
        if (!row.session) row.session = row.id;
        return membership.apply(this.model.profile.id, this.model.profile.manager || this.model.rosterDefaultId, row);
      });
    const visible = deleted.size ? conversations.filter((row: ResourceRow): boolean =>
      !deleted.has(row.id) && !deleted.has(row.session)) : conversations;
    if (immediate && visible.length === 0 && this.model.conversations.length > 0) return conversations;
    this.model.conversations = ResourceRow.reconcile(this.model.conversations, this.applyOptimisticArchiveState(visible));
    membership.publishedRows(this.model.conversations);
    return conversations;
  }
  isHydratingSessionList(): boolean {
    return !!this.helloHydrationPromise &&
      this.helloHydrationKey === JSON.stringify([this.model.connectionGeneration(), this.model.scope()]);
  }

  async hydrateSessionListAfterHello(generation: number, scope: string): Promise<void> {
    if (!this.model.owns(generation, scope)) return;
    const paged = this.model.features.includes('sessions_list');
    if (!paged) {
      await this.model.refresh();
      return;
    }
    const key = JSON.stringify([generation, scope]);
    if (this.initialSessionsListHydrated && this.initialHydratedKey === key) return;
    if (this.helloHydrationPromise && this.helloHydrationKey === key) {
      return this.helloHydrationPromise;
    }
    const task = (async (): Promise<void> => {
      if (this.refreshTask && this.refreshOwner === key && !this.refreshStartedWithSessionsList) {
        await this.refreshTask.catch((): void => {});
      }
      if (!this.model.owns(generation, scope)) return;
      await this.model.refresh();
    })();
    this.helloHydrationKey = key;
    this.helloHydrationPromise = task;
    try {
      await task;
    } finally {
      if (this.helloHydrationPromise === task) this.helloHydrationPromise = undefined;
    }
  }
  async loadBotmuxDisplayMode(): Promise<void> {
    const rev = this.botmuxDisplayModeRevision;
    try {
      const saved = await this.host.local().get(BOTMUX_DISPLAY_MODE_KEY);
      if (rev === this.botmuxDisplayModeRevision && saved) {
        this.model.botmuxDisplayMode = normalizeBotmuxDisplayMode(saved);
      }
    } catch (_) {}
  }
  async setBotmuxDisplayMode(mode: BotmuxDisplayMode): Promise<void> {
    const next = normalizeBotmuxDisplayMode(mode);
    this.botmuxDisplayModeRevision++;
    this.model.botmuxDisplayMode = next;
    this.syncViewsBotmuxDisplayMode(this.model.profile.id, next);
    await this.host.local().put(BOTMUX_DISPLAY_MODE_KEY, next).catch((): void => {});
  }
  async setShowBotmux(enabled: boolean): Promise<boolean> {
    if (this.model.demo || !this.model.connected || !this.repository || this.model.agentsDisplaySaving) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const previous = this.model.showBotmux;
    const rev = ++this.agentsDisplayRevision;
    this.model.agentsDisplaySaving = true;
    this.model.showBotmux = enabled;
    this.syncViewsShowBotmux(profileId, this.model.showBotmuxSupported, enabled, this.model.botmuxOwnerUnionId);
    this.host.publishDirectory();
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['show_botmux'], [enabled]));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const parsed = parseAgentsDisplaySettings(result);
      this.model.showBotmuxSupported = parsed.showBotmuxSupported || true;
      this.model.showBotmux = parsed.showBotmuxSupported ? parsed.showBotmux : enabled;
      if (parsed.botmuxOwnerUnionId !== undefined) this.model.botmuxOwnerUnionId = parsed.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(profileId, this.model.showBotmuxSupported, this.model.showBotmux, this.model.botmuxOwnerUnionId);
      this.host.publishDirectory();
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.model.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.model.showBotmux = previous;
        this.syncViewsShowBotmux(profileId, this.model.showBotmuxSupported, previous, this.model.botmuxOwnerUnionId);
        this.host.publishDirectory();
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (this.model.owns(generation, scope) && rev === this.agentsDisplayRevision) this.model.agentsDisplaySaving = false;
    }
  }
  showsTurnChanges(): boolean {
    const row = this.sessionRow();
    const data: Record<string, Object> = row.kind ? row.data() : Wire.parse('{}');
    return canShowTurnChangesCard(
      this.model.turnChangesShown,
      this.model.demo,
      this.model.selected.kind,
      Wire.bool(data, 'assistant'),
      Wire.text(data, 'source_kind'),
      this.model.selected.session || this.model.selected.id
    );
  }
  async refreshTurnChangesSettings(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.model.demo || this.model.turnChangesSaving || !this.model.owns(generation, scope)) return;
    const rev = this.turnChangesRevision;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH);
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.model.turnChangesSaving) return;
      const parsed = parseTurnChangesSettings(result);
      if (!parsed) return;
      const prev = this.model.turnChangesShown;
      this.model.turnChangesShown = parsed.shown;
      this.model.turnChangesConfigured = parsed.configured;
      this.model.turnChangesCanWrite = parsed.canWrite;
      this.model.turnChangesUnsupported = false;
      if (this.turnChangesPendingWrite === undefined) this.model.turnChangesError = '';
      if (prev !== this.model.turnChangesShown) this.host.publishMessages();
      this.syncViewsTurnChanges(this.model.profile.id);
      await this.host.persistAgentsDisplayCache(this.model.profile.id);
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.model.turnChangesSaving) return;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        const prev = this.model.turnChangesShown;
        this.model.turnChangesShown = null;
        this.model.turnChangesConfigured = false;
        this.model.turnChangesCanWrite = false;
        this.model.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.model.turnChangesError = '';
        if (prev !== null) this.host.publishMessages();
        this.syncViewsTurnChanges(this.model.profile.id);
        await this.host.persistAgentsDisplayCache(this.model.profile.id);
      }
    }
  }
  async setTurnChangesShown(enabled: boolean): Promise<boolean> {
    if (this.model.demo || this.model.turnChangesSaving || this.model.turnChangesUnsupported || !this.model.turnChangesCanWrite) return false;
    if (!this.model.connected || !this.repository) {
      this.turnChangesPendingWrite = enabled;
      this.model.turnChangesError = 'offline';
      this.syncViewsTurnChanges(this.model.profile.id);
      return false;
    }
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, profileId = this.model.profile.id;
    const rev = ++this.turnChangesRevision;
    const previous = this.model.turnChangesShown;
    this.model.turnChangesSaving = true;
    this.model.turnChangesError = '';
    this.turnChangesPendingWrite = enabled;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH, 'PUT', buildTurnChangesSettingsPayload(enabled));
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      const parsed = parseTurnChangesSettings(result);
      const nextShown = parsed ? parsed.shown : enabled;
      this.model.turnChangesShown = nextShown;
      this.model.turnChangesConfigured = parsed ? parsed.configured : true;
      this.model.turnChangesCanWrite = parsed ? parsed.canWrite : true;
      this.model.turnChangesUnsupported = false;
      this.turnChangesPendingWrite = undefined;
      this.model.turnChangesError = '';
      if (previous !== nextShown) this.host.publishMessages();
      this.syncViewsTurnChanges(profileId);
      await this.host.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        this.model.turnChangesShown = null;
        this.model.turnChangesConfigured = false;
        this.model.turnChangesCanWrite = false;
        this.model.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.model.turnChangesError = '';
        if (previous !== null) this.host.publishMessages();
        this.syncViewsTurnChanges(profileId);
        await this.host.persistAgentsDisplayCache(profileId);
        return false;
      }
      this.model.turnChangesShown = previous;
      this.model.turnChangesError = error instanceof HttpFailure
        ? (error.status === 401 || error.status === 403 ? 'permission_denied' : (error.code || 'failed'))
        : 'failed';
      this.syncViewsTurnChanges(profileId);
      return false;
    } finally {
      if (this.model.owns(generation, scope) && rev === this.turnChangesRevision) this.model.turnChangesSaving = false;
    }
  }
  async retryTurnChanges(): Promise<boolean> {
    if (this.turnChangesPendingWrite !== undefined) return this.model.setTurnChangesShown(this.turnChangesPendingWrite);
    if (!this.repository) return false;
    this.model.turnChangesError = '';
    await this.model.refreshTurnChangesSettings(this.repository, this.model.connectionGeneration(), this.model.scope());
    return !this.model.turnChangesError;
  }
  conversationOrderScope(): string {
    return (this.model.profile.id || '') + '|' + (this.model.profile.manager || '');
  }
  private syncDisplayedConversationOrder(): void {
    this.model.conversationOrder = this.conversationArrange.shown(this.model.conversationOrderScope(), this.savedConversationOrder);
  }
  acceptConversationOrder(assistant: Record<string, Object> | undefined, fullSnapshot: boolean = false): void {
    if (!assistant) return;
    const hasField = Wire.has(assistant, 'conversation_order');
    if (!hasField && !fullSnapshot) return;
    const parsed = parseConversationOrder(assistant['conversation_order']);
    this.savedConversationOrder = parsed ?? [];
    this.syncDisplayedConversationOrder();
  }
  private arrangedConversationIds(): string[] {
    const main = this.model.mainId, mainMachine = this.model.mainMachineId, group = this.model.profile.id, manager = this.model.profile.manager;
    const open = this.model.conversations.filter((row: ResourceRow): boolean => {
      const id = row.session || row.id;
      const data = row.data();
      return id.length > 0 && (!row.group || row.group === group) && (!row.manager || row.manager === manager) &&
        !(id === main && (!mainMachine || row.machine === mainMachine)) && !Wire.bool(data, 'archived') &&
        Wire.text(data, 'origin').trim() !== 'aside';
    });
    const timestamp = (row: ResourceRow): number => {
      const data = row.data();
      const raw = Wire.text(data, 'updated_at', Wire.text(data, 'created_at'));
      const stamp = Date.parse(raw);
      if (!Number.isFinite(stamp)) return Number.NEGATIVE_INFINITY;
      const fraction = raw.match(/:\d{2}\.\d{3}(\d+)/);
      return stamp + (fraction ? Number('0.' + fraction[1]) : 0);
    };
    const byActivity = open.slice().sort((a: ResourceRow, b: ResourceRow): number => {
      const diff = timestamp(b) - timestamp(a);
      if (diff !== 0) return diff;
      const left = a.session || a.id, right = b.session || b.id;
      return left < right ? -1 : left > right ? 1 : 0;
    });
    return sortByConversationOrder(byActivity, this.model.conversationOrder, (row: ResourceRow): string => row.session || row.id)
      .map((row: ResourceRow): string => row.session || row.id);
  }
  async moveConversation(shown: readonly string[], fromIndex: number, toIndex: number): Promise<boolean> {
    const move = moveConversationIndices(shown, fromIndex, toIndex);
    if (!move) return false;
    const order = afterConversationMove(this.arrangedConversationIds(), this.model.conversationOrder, move.from, move.to);
    return this.model.saveConversationOrder(order);
  }
  async stepConversation(id: string, step: -1 | 1, shown: readonly string[]): Promise<boolean> {
    const order = afterConversationStep(this.arrangedConversationIds(), shown, this.model.conversationOrder, id, step);
    if (!order) return false;
    return this.model.saveConversationOrder(order);
  }
  async resetConversationOrder(): Promise<string[] | undefined> {
    const before = this.model.conversationOrder.slice();
    if (before.length === 0) return undefined;
    const ok = await this.model.saveConversationOrder([]);
    return ok ? before : undefined;
  }
  async saveConversationOrder(order: readonly string[]): Promise<boolean> {
    if ((!this.model.connected && !this.model.demo) || !this.repository) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, orderScope = this.model.conversationOrderScope();
    const manager = this.model.profile.manager || this.model.rosterDefaultId || '';
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    this.host.advanceAssistantSettingsRead();
    try {
      const saveTask = this.conversationArrange.save(
        order,
        orderScope,
        async (nextOrder: string[]): Promise<Record<string, Object> | undefined> => {
          const result = await repo.call(path, 'PUT', { 'conversation_order': nextOrder }, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
          if (!this.model.owns(generation, scope) || this.repository !== repo) throw new Error('stale_owner');
          return result;
        },
        (saved: string[]): void => {
          if (this.model.owns(generation, scope) && this.model.conversationOrderScope() === orderScope) {
            this.savedConversationOrder = saved;
            this.host.advanceAssistantSettingsRead();
            this.syncDisplayedConversationOrder();
          }
        }
      );
      this.syncDisplayedConversationOrder();
      const res = await saveTask;
      if (res.outcome === 'superseded') return true;
      if (res.outcome === 'saved' && this.model.owns(generation, scope) && this.model.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
      }
      return res.outcome === 'saved';
    } catch (error) {
      if (this.model.owns(generation, scope) && this.model.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
        this.model.refreshAssistantSettings().catch((): void => {});
        const msg = (error as Error).message || '';
        this.model.error = msg === CONVERSATION_ORDER_UNSUPPORTED ? CONVERSATION_ORDER_UNSUPPORTED : 'failed';
      }
      return false;
    }
  }

  resolveAssistantManager(explicit: string = ''): string {
    return (explicit || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
  }

  currentPlanAuthoritySeq(): number {
    return this.planAuthoritySeq;
  }

  private planScopeKey(conversation: string, managerId: string = ''): string {
    const conv = (conversation || '').trim();
    if (!conv) return '';
    return this.resolveAssistantManager(managerId) + '\u0000' + conv;
  }

  private canonicalPlanConversationId(idOrSession: string, managerId: string = ''): string {
    const raw = (idOrSession || '').trim();
    if (!raw) return '';
    const mgr = this.resolveAssistantManager(managerId);
    const convRows: ResourceRow[] = [];
    const sessRows: ResourceRow[] = [];
    if (this.model.selected && (this.model.selected.id || this.model.selected.session)) {
      if (this.model.selected.kind === 'conversation') convRows.push(this.model.selected);
      else sessRows.push(this.model.selected);
    }
    for (let i = 0; i < this.model.conversations.length; i++) convRows.push(this.model.conversations[i]);
    for (let i = 0; i < this.model.sessions.length; i++) sessRows.push(this.model.sessions[i]);
    const tiers: ResourceRow[][] = [convRows, sessRows];
    for (let t = 0; t < tiers.length; t++) {
      const rows = tiers[t];
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (!row || (row.manager && mgr && row.manager !== mgr)) continue;
        if ((row.id || '').trim() === raw) return raw;
      }
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (!row || (row.manager && mgr && row.manager !== mgr)) continue;
        const cid = (row.id || '').trim();
        const rsid = (row.session || '').trim();
        if (rsid === raw && cid) return cid;
      }
    }
    return raw;
  }

  private planAliasesFor(canonicalConv: string, managerId: string = ''): string[] {
    const out: string[] = [];
    const seen = new Set<string>();
    const mgr = this.resolveAssistantManager(managerId);
    const convRows: ResourceRow[] = [];
    const sessRows: ResourceRow[] = [];
    if (this.model.selected && (this.model.selected.id || this.model.selected.session)) {
      if (this.model.selected.kind === 'conversation') convRows.push(this.model.selected);
      else sessRows.push(this.model.selected);
    }
    for (let i = 0; i < this.model.conversations.length; i++) convRows.push(this.model.conversations[i]);
    for (let i = 0; i < this.model.sessions.length; i++) sessRows.push(this.model.sessions[i]);
    const tiers: ResourceRow[][] = [convRows, sessRows];
    for (let t = 0; t < tiers.length; t++) {
      const rows = tiers[t];
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (!row || (row.manager && mgr && row.manager !== mgr)) continue;
        if ((row.id || '').trim() !== canonicalConv) continue;
        const rsid = (row.session || '').trim();
        if (rsid && rsid !== canonicalConv && !seen.has(rsid)) {
          seen.add(rsid);
          out.push(rsid);
        }
      }
    }
    return out;
  }

  private setsEqual(a: ReadonlySet<string> | undefined, b: ReadonlySet<string>): boolean {
    const aSize = a ? a.size : 0;
    if (aSize !== b.size) return false;
    if (!a) return true;
    let equal = true;
    b.forEach((v: string): void => {
      if (!a.has(v)) equal = false;
    });
    return equal;
  }

  private isPlanAuthorityNewer(a: PlanAuthorityEntry, b: PlanAuthorityEntry): boolean {
    if (a.seq !== b.seq) return a.seq > b.seq;
    if (a.isFeed !== b.isFeed) return a.isFeed;
    return a.order > b.order;
  }

  private reconcilePlanAliasKeys(canonicalConv: string, managerId: string = ''): PlanAliasReconciliation {
    const canonicalScopeKey = this.planScopeKey(canonicalConv, managerId);
    const origCanonicalSet = this.openPlanIdsByConversation.get(canonicalScopeKey);
    const baseSet = new Set<string>(origCanonicalSet ? Array.from(origCanonicalSet) : []);
    let changed = false;
    const aliases = this.planAliasesFor(canonicalConv, managerId);
    const candidatePids = new Set<string>();
    baseSet.forEach((pid: string): Set<string> => candidatePids.add(pid));
    const canonPrefix = canonicalScopeKey + '\u0000';
    const existingKeys = Array.from(this.wsPlanAuthorityByKey.keys());
    for (let j = 0; j < existingKeys.length; j++) {
      const sk = existingKeys[j];
      if (sk.startsWith(canonPrefix)) candidatePids.add(sk.slice(canonPrefix.length));
    }
    for (let i = 0; i < aliases.length; i++) {
      const aliasScopeKey = this.planScopeKey(aliases[i], managerId);
      if (!aliasScopeKey || aliasScopeKey === canonicalScopeKey) continue;
      const aliasSet = this.openPlanIdsByConversation.get(aliasScopeKey);
      if (aliasSet) {
        aliasSet.forEach((pid: string): void => {
          candidatePids.add(pid);
          baseSet.add(pid);
        });
        this.openPlanIdsByConversation.delete(aliasScopeKey);
        changed = true;
      }
      const aliasPrefix = aliasScopeKey + '\u0000';
      const seqKeys = Array.from(this.wsPlanAuthorityByKey.keys());
      for (let j = 0; j < seqKeys.length; j++) {
        const sk = seqKeys[j];
        if (!sk.startsWith(aliasPrefix)) continue;
        const pid = sk.slice(aliasPrefix.length);
        candidatePids.add(pid);
        const aliasEntry = this.wsPlanAuthorityByKey.get(sk);
        if (aliasEntry) {
          const canonPlanKey = canonPrefix + pid;
          const prevEntry = this.wsPlanAuthorityByKey.get(canonPlanKey);
          if (!prevEntry || this.isPlanAuthorityNewer(aliasEntry, prevEntry)) {
            this.wsPlanAuthorityByKey.set(canonPlanKey, aliasEntry);
          }
        }
        this.wsPlanAuthorityByKey.delete(sk);
      }
    }
    candidatePids.forEach((pid: string): void => {
      const canonAuth = this.wsPlanAuthorityByKey.get(canonPrefix + pid);
      if (canonAuth) {
        if (canonAuth.open) baseSet.add(pid);
        else baseSet.delete(pid);
      }
    });
    if (!this.setsEqual(origCanonicalSet, baseSet)) changed = true;
    return { origCanonicalSet: origCanonicalSet, baseSet: baseSet, changed: changed };
  }

  recordFeedPlans(
    conversation: string,
    planIndex: Record<string, Record<string, Object>>,
    managerId: string = '',
    observedSeq: number = -1
  ): void {
    const rawConv = (conversation || '').trim();
    if (!rawConv || !planIndex) return;
    const conv = this.canonicalPlanConversationId(rawConv, managerId);
    const scopeKey = this.planScopeKey(conv, managerId);
    if (!scopeKey) return;
    const keys = Object.keys(planIndex);
    if (keys.length === 0) return;
    const merged = this.reconcilePlanAliasKeys(conv, managerId);
    const nextSet = new Set<string>(merged.baseSet);
    const aliases = new Set<string>(this.planAliasesFor(conv, managerId));
    let authorityChanged = false;
    for (let i = 0; i < keys.length; i++) {
      const plan = planIndex[keys[i]];
      if (!plan) continue;
      const planConv = Wire.text(plan, 'conversation').trim();
      if (planConv && planConv !== conv && planConv !== rawConv && !aliases.has(planConv)) continue;
      const pid = (Wire.text(plan, 'id') || keys[i]).trim();
      const state = Wire.text(plan, 'state').trim();
      if (!pid || !state) continue;
      const planKey = scopeKey + '\u0000' + pid;
      const prevAuth = this.wsPlanAuthorityByKey.get(planKey);
      if (observedSeq >= 0 && prevAuth && prevAuth.seq > observedSeq) continue;
      const isOpen = state === 'open';
      if (!prevAuth || prevAuth.open !== isOpen) authorityChanged = true;
      if (isOpen) nextSet.add(pid);
      else nextSet.delete(pid);
      const effSeq = observedSeq >= 0 ? observedSeq : this.planAuthoritySeq;
      const nextSeq = prevAuth ? Math.max(prevAuth.seq, effSeq) : effSeq;
      this.wsPlanAuthorityByKey.set(planKey, {
        open: isOpen,
        seq: nextSeq,
        isFeed: true,
        order: ++this.planWriteOrder
      });
    }
    const setChanged = merged.changed || !this.setsEqual(merged.origCanonicalSet, nextSet);
    if (setChanged) {
      if (nextSet.size > 0) this.openPlanIdsByConversation.set(scopeKey, nextSet);
      else this.openPlanIdsByConversation.delete(scopeKey);
    }
    if (setChanged || authorityChanged) {
      this.model.pendingSignalsRev++;
      this.host.refreshMainBackgroundProjection();
    }
  }

  activePendingSignalsFor(row: ResourceRow): ActivePendingSignals {
    const convId = (row.id || '').trim();
    const sid = row.session || row.id;
    const rowMgr = this.resolveAssistantManager(row.manager || Wire.text(row.data(), 'manager'));
    const activeToolUseIds = new Set<string>();
    const activeInteractionIds = new Set<string>();
    const activePlanIds = new Set<string>();
    const sideFold = this.model.features.includes('sessions_side_fold');
    for (let i = 0; i < this.rawPendingInteractions.length; i++) {
      const data = this.rawPendingInteractions[i];
      const nested = Wire.object(data, 'interaction');
      const status = Wire.text(data, 'status', Wire.text(nested, 'status'));
      if (status === 'resolved') continue;
      const manager = Wire.text(data, 'manager', Wire.text(data, 'manager_id', Wire.text(nested, 'manager', Wire.text(nested, 'manager_id'))));
      if (manager && rowMgr && manager !== rowMgr) continue;
      const machine = Wire.text(data, 'machine_id', Wire.text(nested, 'machine_id'));
      const sessionId = Wire.text(data, 'session_id', Wire.text(nested, 'session_id'));
      const matchesOwn = (!machine && !sessionId) || (machine === row.machine && sessionId === sid) || (!machine && sessionId === sid);
      const home = matchesOwn ? undefined : requestHome(data, sideFold);
      if (!matchesOwn && !(home && home.machine === row.machine && home.session === sid)) continue;
      const iid = Wire.text(data, 'id', Wire.text(nested, 'id'));
      if (iid) activeInteractionIds.add(iid);
      const tid = Wire.text(data, 'tool_use_id', Wire.text(nested, 'tool_use_id'));
      if (tid) activeToolUseIds.add(tid);
    }
    const rowTarget = this.model.target(row);
    for (let i = 0; i < this.model.pendingDecisions.length; i++) {
      const d = this.model.pendingDecisions[i];
      if (d.status === 'resolved') continue;
      if (this.host.pendingDecisionTarget() !== rowTarget && d.session !== sid) continue;
      if (d.id) activeInteractionIds.add(d.id);
      try {
        const parsed = Wire.parse(d.raw);
        const tid = Wire.text(parsed, 'tool_use_id');
        if (tid) activeToolUseIds.add(tid);
      } catch (_) {}
    }
    const canonicalConv = this.canonicalPlanConversationId(convId || sid, rowMgr);
    const planScopeKeys: string[] = [];
    const seenPlanScopes = new Set<string>();
    const pushPlanScope = (id: string): void => {
      const sk = this.planScopeKey(id, rowMgr);
      if (sk && !seenPlanScopes.has(sk)) {
        seenPlanScopes.add(sk);
        planScopeKeys.push(sk);
      }
    };
    pushPlanScope(canonicalConv);
    const aliases = this.planAliasesFor(canonicalConv, rowMgr);
    for (let i = 0; i < aliases.length; i++) pushPlanScope(aliases[i]);
    if (sid && sid !== canonicalConv) pushPlanScope(sid);
    const candidatePlanIds = new Set<string>();
    for (let i = 0; i < planScopeKeys.length; i++) {
      const storedPlans = this.openPlanIdsByConversation.get(planScopeKeys[i]);
      if (storedPlans) {
        storedPlans.forEach((pid: string): void => {
          candidatePlanIds.add(pid);
          activePlanIds.add(pid);
        });
      }
    }
    const authKeys = Array.from(this.wsPlanAuthorityByKey.keys());
    for (let i = 0; i < planScopeKeys.length; i++) {
      const prefix = planScopeKeys[i] + '\u0000';
      for (let j = 0; j < authKeys.length; j++) {
        const ak = authKeys[j];
        if (ak.startsWith(prefix)) candidatePlanIds.add(ak.slice(prefix.length));
      }
    }
    const resolvedPlanIds = new Set<string>();
    candidatePlanIds.forEach((pid: string): void => {
      let winning: PlanAuthorityEntry | undefined;
      for (let i = 0; i < planScopeKeys.length; i++) {
        const entry = this.wsPlanAuthorityByKey.get(planScopeKeys[i] + '\u0000' + pid);
        if (entry && (!winning || this.isPlanAuthorityNewer(entry, winning))) winning = entry;
      }
      if (winning) {
        resolvedPlanIds.add(pid);
        if (winning.open) activePlanIds.add(pid);
        else activePlanIds.delete(pid);
      }
    });
    const matchedPlanConvs = new Set<string>();
    if (convId) matchedPlanConvs.add(convId);
    if (sid) matchedPlanConvs.add(sid);
    if (canonicalConv) matchedPlanConvs.add(canonicalConv);
    for (let i = 0; i < aliases.length; i++) matchedPlanConvs.add(aliases[i]);
    for (let i = 0; i < this.model.todos.length; i++) {
      const todo = this.model.todos[i];
      const tData = todo.data();
      const tMgr = todo.manager || Wire.text(tData, 'manager');
      if (tMgr && rowMgr && tMgr !== rowMgr) continue;
      const tSid = Wire.text(tData, 'conversation', Wire.text(tData, 'session_id'));
      if (tSid && !matchedPlanConvs.has(tSid)) continue;
      const pid = Wire.text(tData, 'plan_id');
      if (pid && !resolvedPlanIds.has(pid) && Wire.text(tData, 'plan_state') === 'open') activePlanIds.add(pid);
    }
    const rowData = row.data();
    const pendingStateUnknown = !this.model.demo && (
      !this.rawPendingInteractionsLoaded ||
      ((Wire.number(rowData, 'pending_interactions') > 0 || row.state === 'needs_you') &&
        activeInteractionIds.size === 0 && activeToolUseIds.size === 0)
    );
    return { activeToolUseIds, activeInteractionIds, activePlanIds, pendingStateUnknown };
  }
  phoneTodoBadge(): number {
    if (!this.model.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalTodosNeedsYouCount(auth.countsViews, hub, auth.features, this.host.peerSessionStore(auth).countsRosterEntries(), this.model.profile.manager);
    if (canonical !== undefined) return canonical;
    return this.model.todos.filter((row: ResourceRow): boolean =>
      (!row.manager || row.manager === this.model.profile.manager) && !row.isDone() && !Wire.bool(row.data(), 'quiet')).length;
  }
  private newOperationId(): string {
    try { return util.generateRandomUUID(); }
    catch (error) { throw error as Error; }
  }

  async openMain(): Promise<ResourceRow> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repository = this.repository;
    await this.model.refresh();
    if (!this.model.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    let row = this.model.conversations.find((item: ResourceRow): boolean => item.id === this.model.mainId && (!this.model.mainMachineId || item.machine === this.model.mainMachineId));
    if (!row) {
      const token = this.model.startGate.tryAcquire(scope, 'typed');
      if (token === 0) throw new Error('start_in_progress');
      try {
        row = await this.model.repo().newConversation(true, this.newOperationId());
        if (!this.model.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
        row.group = this.model.profile.id;
        await this.model.refresh();
      } finally {
        this.model.startGate.release(scope, token);
      }
    }
    if (!this.model.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    if (!row.title) row.title = tr('main_chat'); await this.model.select(row);
    if (!this.model.owns(generation, scope) || this.model.selected.key() !== row.key()) throw new Error('request_updated'); return row;
  }
  eligibleLaunchComputers(): AssistantLaunchComputer[] {
    const pool = this.model.machines.length > 0 ? this.model.machines : this.model.directoryMachines;
    const mapped: RawMachineRecordLike[] = pool.map((row: ResourceRow): RawMachineRecordLike => {
      const data = row.data();
      const pending = Wire.text(data, 'trust') === 'pending' ||
        Wire.bool(data, 'pending_confirm') || Wire.bool(data, 'pending');
      return {
        id: row.id,
        title: row.title || Wire.text(data, 'name') || row.id,
        manager: row.manager || Wire.text(data, 'manager'),
        online: Wire.bool(data, 'online', row.state === 'online'),
        pending,
        os: Wire.text(data, 'os')
      };
    });
    return eligibleAssistantLaunchComputers(mapped, this.model.profile.manager, this.model.mainMachineId);
  }
  async fetchAssistantLeaders(): Promise<AssistantLeaderInfo[]> {
    if ((!this.model.connected && !this.model.demo) || !this.repository) return [];
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const raw = await repo.assistantLeaders();
    if (!this.model.owns(generation, scope) || this.repository !== repo) return [];
    return parseAssistantLeadersResponse(raw);
  }
  async switchConversationsBatch(options: ConversationSwitchesRequestOptions): Promise<ConversationSwitchReport | undefined> {
    if ((!this.model.connected && !this.model.demo) || !this.repository) return undefined;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const body = buildConversationSwitchesPayload(options);
    const raw = await repo.switchConversationsBatch(body, this.newOperationId());
    if (!this.model.owns(generation, scope) || this.repository !== repo) return undefined;
    const report = parseConversationSwitchReport(raw);
    if (!options.preview) {
      if (this.model.demo) this.host.refreshDemo();
      else this.host.queueRefresh(true);
    }
    return report;
  }
  private makeResolvedSessionRow(entry: Record<string, Object>, fallbackArchived: boolean = false): ResourceRow {
    const data: Record<string, Object> = Wire.record(JSON.parse(JSON.stringify(entry)) as Object);
    if (fallbackArchived && !Wire.has(data, 'archived')) data['archived'] = true;
    const isAssistant = Wire.bool(data, 'assistant');
    const row = ResourceRow.from(data, isAssistant ? 'conversation' : 'session');
    row.group = this.model.profile.id;
    if (!row.manager) row.manager = this.model.profile.manager;
    if (!row.session) row.session = row.id;
    return row;
  }

  mergeArchivedSearchRow(entry: RuntimeSessionSearchItem): ResourceRow {
    const row = this.makeResolvedSessionRow(entry.rawRecord, entry.archived);
    if (!row.machine) row.machine = entry.machine_id;
    if (!row.id) row.id = entry.session_id;
    if (!row.session) row.session = entry.session_id;
    if (!row.title) row.title = entry.title;
    if (!row.path && entry.cwd) row.path = entry.cwd;
    return row;
  }

  /**
   * Resolve a target session for deep links / notifications, honoring `agent_session_archives`
   * (`include_archived=1` exact lookup -> `/info` -> archived prefix list) without polluting active `sessions`.
   */
  async resolveSessionByIds(machine: string, session: string, allowPrefix: boolean = false): Promise<ResourceRow | undefined> {
    if (!machine || !session) return undefined;
    const inMemory = this.model.conversations.concat(this.model.sessions).concat(this.model.archives.rows)
      .find((item: ResourceRow): boolean => item.machine === machine && (item.session || item.id) === session);
    if (inMemory) return inMemory;
    if (!this.model.connected || !this.repository || this.model.demo) return undefined;

    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const includeArchived = this.model.features.includes(ARCHIVE_SEARCH_FEATURE);
    if (this.model.features.includes('sessions_lookup') || includeArchived) {
      try {
        const lookupPath = runtimeSessionExactLookupPath(machine, session, includeArchived);
        const page = await repo.call(lookupPath);
        if (!this.model.owns(generation, scope)) return undefined;
        if (Array.isArray(page['sessions']) && Array.isArray(page['remove']) &&
          (page['remove'] as Object[]).length === 0 && page['has_more'] === false &&
          typeof page['revision'] === 'string' && !!(page['revision'] as string)) {
          const rows = Wire.rows(page, 'sessions');
          if (rows.length === 1) {
            const first = rows[0];
            const firstMid = Wire.text(first, 'machine_id', Wire.text(first, 'machine'));
            const firstSid = Wire.text(first, 'session_id', Wire.text(first, 'id'));
            if (firstMid === machine && firstSid === session && typeof first['waiting'] !== 'boolean') {
              return this.makeResolvedSessionRow(first);
            }
          }
        }
      } catch (_) {}
    }

    if (!includeArchived || !this.model.owns(generation, scope)) return undefined;
    let infoMissing = false;
    try {
      const infoPath = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/info';
      const info = await repo.call(infoPath);
      if (!this.model.owns(generation, scope)) return undefined;
      if (Wire.bool(info, 'archived') || (Wire.text(info, 'session_id') === session && Wire.text(info, 'machine_id', machine) === machine)) {
        if (!Wire.text(info, 'machine_id')) info['machine_id'] = machine;
        if (!Wire.text(info, 'session_id')) info['session_id'] = session;
        return this.makeResolvedSessionRow(info);
      }
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 404) infoMissing = true;
    }

    if (infoMissing && allowPrefix && isShortArchivedSessionPrefix(session) && this.model.owns(generation, scope)) {
      try {
        const res = await repo.call('/api/v1/sessions/archived?machine_id=' + segment(machine));
        if (!this.model.owns(generation, scope)) return undefined;
        const rows = Wire.rows(res, 'sessions').filter((entry: Record<string, Object>): boolean =>
          !Wire.bool(entry, 'assistant') &&
          Wire.text(entry, 'machine_id') === machine &&
          Wire.text(entry, 'session_id', Wire.text(entry, 'id')).startsWith(session));
        if (rows.length === 1) {
          return this.makeResolvedSessionRow(rows[0], true);
        }
      } catch (_) {}
    }
    return undefined;
  }
  private cachedRow(data: Record<string, Object>, kind: string): ResourceRow {
    const row = ResourceRow.from(data, kind); row.group = this.model.profile.id; row.raw = Wire.text(data, 'raw', '{}'); row.session = Wire.text(data, 'session', row.id); return row;
  }
  clearPendingSeen(key?: string): void {
    if (key !== undefined) {
      const timer = this.pendingSeenTimers.get(key);
      if (timer !== undefined) { clearTimeout(timer); this.pendingSeenTimers.delete(key); }
      return;
    }
    this.pendingSeenTimers.forEach((timer: number): void => clearTimeout(timer));
    this.pendingSeenTimers.clear();
  }
  private sessionNeedsSeen(row: ResourceRow): boolean {
    if (row.kind !== 'session') return false;
    if (row.state === 'unread') return true;
    const data = row.data();
    if (row.state === 'idle' && Wire.bool(Wire.object(data, 'work'), 'just_finished')) return true;
    const view = Wire.object(data, 'view');
    const reason = Wire.object(view, 'reason');
    const kind = Wire.text(reason, 'kind');
    if (kind === 'unseen' || kind === 'just_finished') return true;
    return kind === 'asks' && Wire.bool(reason, 'unseen');
  }
  private cloneSeenRow(item: ResourceRow): ResourceRow {
    const next = NavigationContext.rowFrom(JSON.stringify(item));
    const data = next.data();
    data['state'] = 'idle';
    const work = Wire.object(data, 'work');
    if (Wire.bool(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
    const view = Wire.object(data, 'view');
    if (Wire.text(view, 'phase') === 'done') {
      const reason = Wire.object(view, 'reason');
      const kind = Wire.text(reason, 'kind');
      if (kind === 'unseen' || kind === 'just_finished') {
        data['view'] = Wire.payload(['phase', 'reason', 'rank'], ['idle', Wire.payload(['kind'], ['seen']), 40]);
      } else if (kind === 'asks' && Wire.bool(reason, 'unseen')) {
        reason['unseen'] = false;
        view['reason'] = reason;
        data['view'] = view;
      }
    }
    next.raw = JSON.stringify(data);
    next.state = 'idle';
    return next;
  }
  private applyOptimisticSeen(row: ResourceRow): void {
    const machine = row.machine || Wire.text(row.data(), 'machine_id');
    const session = row.session || Wire.text(row.data(), 'session_id') || row.id;
    const matches = (item: ResourceRow): boolean => item.kind === 'session' &&
      (item.machine || Wire.text(item.data(), 'machine_id')) === machine &&
      (item.session || Wire.text(item.data(), 'session_id') || item.id) === session;
    let changed = false;
    this.model.sessions = this.model.sessions.map((item: ResourceRow): ResourceRow => {
      if (!matches(item)) return item;
      changed = true;
      return this.cloneSeenRow(item);
    });
    if (matches(this.model.selected)) { this.model.selected = this.cloneSeenRow(this.model.selected); }
    if (changed) this.host.publishDirectory();
  }
  /** Marks a session seen when opened: optimistic local update, WS `seen` frame first, HTTP `/seen` fallback (#12583). */
  markSessionSeenOnOpen(row: ResourceRow): void {
    if (!this.sessionNeedsSeen(row)) return;
    const data = row.readData();
    const machine = row.machine || Wire.text(data, 'machine_id');
    const session = row.session || Wire.text(data, 'session_id') || row.id;
    if (!machine || !session) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository, demo = this.model.demo, demoRepo = this.demoRepository;
    // Capture observed_at from the exact same row snapshot before optimistic seen mutates local state.
    const observedAt = Wire.text(data, 'updated_at');
    this.applyOptimisticSeen(row);
    const seenKey = scope + ':' + machine + '/' + session;
    this.host.clearPendingSeen(seenKey);
    const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(session) + '/seen';
    const sendHttp = (): void => {
      if (!this.model.owns(generation, scope)) return;
      if (demo && demoRepo) {
        demoRepo.call(path, 'POST', buildHttpSeenBody(observedAt)).catch((): void => {});
        return;
      }
      if (!this.model.connected || !repo) return;
      repo.call(path, 'POST', buildHttpSeenBody(observedAt)).then((res: Record<string, Object>): void => {
        if (res && res['recorded'] === false && this.model.owns(generation, scope) && this.repository === repo) {
          this.model.refresh().catch((): void => {});
        }
      }).catch((): void => {});
    };
    let wsSent = false;
    if (!demo && this.model.connected && repo) {
      try {
        wsSent = repo.transport.send(JSON.stringify(
          buildSeenReceiptPayload(machine, session, observedAt)
        ));
      } catch (_) { wsSent = false; }
    }
    if (!wsSent) {
      sendHttp();
      return;
    }
    const timer = setTimeout((): void => {
      this.pendingSeenTimers.delete(seenKey);
      if (!this.model.owns(generation, scope)) return;
      const current = this.model.sessions.find((item: ResourceRow): boolean =>
        (item.machine || Wire.text(item.data(), 'machine_id')) === machine &&
        (item.session || Wire.text(item.data(), 'session_id') || item.id) === session);
      if (current) {
        const obsMs = Date.parse(observedAt);
        const curMs = Date.parse(Wire.text(current.readData(), 'updated_at'));
        if (Number.isFinite(obsMs) && Number.isFinite(curMs) && curMs > obsMs) return;
      }
      if (current && !this.sessionNeedsSeen(current) && this.model.connected && this.model.owns(generation, scope)) {
        // Optimistic update already cleared local state; confirm over HTTP once if hub hasn't pushed a seen_at yet.
        if (!Wire.text(current.data(), 'seen_at')) sendHttp();
      } else {
        sendHttp();
      }
    }, 4000) as number;
    this.pendingSeenTimers.set(seenKey, timer);
  }
  private currentRosterRow(rows: ResourceRow[], matches: (row: ResourceRow) => boolean): ResourceRow | undefined {
    const slot = this.rosterSlots.get(rows);
    if (slot !== undefined && rows[slot] && matches(rows[slot])) return rows[slot];
    const index = rows.findIndex(matches);
    if (index < 0) return undefined;
    this.rosterSlots.set(rows, index);
    return rows[index];
  }

  sessionRow(row: ResourceRow = this.model.selected): ResourceRow {
    const machine = row.machine, session = row.session || row.id;
    return this.currentRosterRow(this.model.sessions, (item: ResourceRow): boolean =>
      item.machine === machine && (item.session || item.id) === session) || row;
  }

  inputMachine(id: string): ResourceRow | undefined {
    return this.currentRosterRow(this.model.machines, (item: ResourceRow): boolean => item.id === id);
  }
  inputMachineOnline(machine: ResourceRow): boolean {
    if (machine.raw !== this.lastMachineRaw) {
      this.lastMachineOnline = Wire.bool(machine.data(), 'online', true);
      this.lastMachineRaw = machine.raw;
    }
    return this.lastMachineOnline;
  }

  preserveWithdrawnQueuedSummaries(previous: readonly ResourceRow[], incoming: readonly ResourceRow[]): ResourceRow[] {
    if (!previous.length || !incoming.length) return incoming.slice();
    const priorByTarget = new Map<string, Record<string, Object>>();
    for (let i = 0; i < previous.length; i++) {
      const row = previous[i];
      if (row.kind !== 'session') continue;
      priorByTarget.set(this.model.target(row), row.data());
    }
    return incoming.map((row: ResourceRow): ResourceRow => {
      if (row.kind !== 'session') return row;
      const prevData = priorByTarget.get(this.model.target(row));
      if (!prevData) return row;
      const nextData = row.data();
      if (Wire.has(nextData, 'withdrawn_queued_ids') && Array.isArray(nextData['withdrawn_queued_ids'])) return row;
      const merged = mergeWithdrawnQueuedIdsIntoSummary(prevData, nextData);
      if (!merged || !merged.length) return row;
      const copy = row.copy(row.group, row.state);
      const cloned: Record<string, Object> = {};
      const keys = Object.keys(nextData);
      for (let k = 0; k < keys.length; k++) cloned[keys[k]] = nextData[keys[k]];
      cloned['withdrawn_queued_ids'] = merged;
      copy.raw = JSON.stringify(cloned);
      return copy;
    });
  }

  settleWithdrawnQueuedForSessions(rows: readonly ResourceRow[]): void {
    const scope = this.model.scope();
    const generation = this.model.connectionGeneration();
    const repository = this.repository;
    const echoedLower = this.host.echoedMessageIdsLower();
    const activeTarget = this.model.target();
    const toDrop: ChatOutboxEntry[] = [];
    const dropKeys = new Set<string>();
    const settlingKeys: string[] = [];
    let feedbackTouched = false;
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      if (row.kind !== 'session') continue;
      const withdrawn = withdrawnQueuedIdSet(row.data());
      if (!withdrawn.size) continue;
      const rowTarget = this.model.target(row);
      const feedback = this.host.sendAttempts().get(rowTarget);
      if (feedback && withdrawn.has(feedback.id.trim().toLowerCase())) {
        feedback.finish();
        feedbackTouched = true;
      }
      for (let j = 0; j < this.localMessages.length; j++) {
        const entry = this.localMessages[j];
        if (entry.target !== rowTarget) continue;
        const lower = entry.id.trim().toLowerCase();
        if (!withdrawn.has(lower)) continue;
        if (rowTarget === activeTarget && echoedLower.has(lower)) continue;
        const targetIdKey = JSON.stringify([rowTarget, lower]);
        const settleKey = JSON.stringify([scope, rowTarget, lower]);
        if (this.settlingWithdrawnQueued.has(settleKey) || dropKeys.has(targetIdKey)) continue;
        this.settlingWithdrawnQueued.add(settleKey);
        settlingKeys.push(settleKey);
        dropKeys.add(targetIdKey);
        toDrop.push(entry);
      }
    }
    if (feedbackTouched) this.host.feedbackChanged();
    if (!toDrop.length) return;
    // Settle optimistic local bubbles & outbox rows silently: NEVER restore draft and NEVER hide transcript items (#32591).
    this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry): boolean => !dropKeys.has(JSON.stringify([entry.target, entry.id.trim().toLowerCase()])));
    this.host.syncOutboxState();
    this.host.publishMessages();
    Promise.allSettled(toDrop.map((entry: ChatOutboxEntry): Promise<void> => this.host.completeLocalDelivery(entry, scope, repository, generation)))
      .then(async (results: PromiseSettledResult<void>[]): Promise<void> => {
        const succeededPairs: OutboxTargetIdPair[] = [];
        const failedEntries: ChatOutboxEntry[] = [];
        for (let k = 0; k < toDrop.length; k++) {
          if (results[k].status === 'fulfilled') {
            succeededPairs.push({ target: toDrop[k].target, id: toDrop[k].id });
          } else {
            failedEntries.push(toDrop[k]);
          }
        }
        let discardFailed = false;
        if (succeededPairs.length > 0) {
          try {
            await new ChatDraftStore(this.host.local()).discardEchoedForTargets(scope, succeededPairs);
          } catch (_) {
            discardFailed = true;
          }
        }
        if (this.model.owns(generation, scope)) {
          const toRestore = discardFailed ? toDrop : failedEntries;
          if (toRestore.length > 0) {
            const present = new Set<string>(this.localMessages.map((e: ChatOutboxEntry): string => JSON.stringify([e.target, e.id.trim().toLowerCase()])));
            const restored: ChatOutboxEntry[] = [];
            for (let k = 0; k < toRestore.length; k++) {
              const e = toRestore[k];
              const key = JSON.stringify([e.target, e.id.trim().toLowerCase()]);
              if (!present.has(key)) restored.push(e);
            }
            if (restored.length) {
              this.localMessages = this.localMessages.concat(restored);
              this.model.localOutboxRevision++;
            }
            this.model.error = 'cache_unavailable';
          }
          this.host.syncOutboxState();
          this.host.publishMessages();
        }
      })
      .finally((): void => {
        for (let k = 0; k < settlingKeys.length; k++) this.settlingWithdrawnQueued.delete(settlingKeys[k]);
      });
  }

  async refreshSessionDetail(row: ResourceRow = this.model.selected): Promise<boolean> {
    if (row.kind !== 'session' || !this.model.connected || !row.machine) return false;
    const sid = row.session || row.id;
    if (!sid || sid.includes('@')) return false;
    const target = this.model.target(row), repo = this.model.repo(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    const key = JSON.stringify([generation, scope, target]);
    if (this.detailRefreshPending.has(key)) return false;
    const archiveKey = this.optimisticArchiveKey(row.machine, sid);
    const pendingAtStart = this.optimisticArchivedSessions.has(archiveKey);
    const archivedAtStart = Wire.bool(this.sessionRow(row).readData(), 'archived');
    const withdrawnAtStart = withdrawnQueuedIdSet(this.sessionRow(row).readData());
    this.detailRefreshPending.add(key);
    try {
      const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(sid);
      const result = await repo.call(path, 'GET', {}, '', (): boolean => this.model.owns(generation, scope) && this.repository === repo);
      if (!this.model.owns(generation, scope) || this.repository !== repo) return false;
      const detail = Wire.object(result, 'session');
      if (!Object.keys(detail).length) return false;
      const applyDetail = (item: ResourceRow): ResourceRow => {
        if (this.model.target(item) !== target) return item;
        const copy = item.copy(item.group, Wire.text(detail, 'state', item.state));
        copy.title = Wire.text(detail, 'title', copy.title);
        copy.path = Wire.text(detail, 'cwd', copy.path);
        const previous = item.readData(), merged: Record<string, Object> = {};
        for (const field of Object.keys(detail)) merged[field] = detail[field];
        const withdrawn = mergeWithdrawnQueuedIdsIntoSummary(previous, detail);
        if (Array.isArray(detail['withdrawn_queued_ids'])) {
          const nextIds = Wire.strings(detail, 'withdrawn_queued_ids');
          const nextLower = new Set<string>(nextIds.map((id: string): string => id.toLowerCase()));
          const addedDuringRead = Wire.strings(previous, 'withdrawn_queued_ids').filter((id: string): boolean => {
            const lower = id.toLowerCase();
            return !withdrawnAtStart.has(lower) && !nextLower.has(lower);
          });
          if (addedDuringRead.length > 0) merged['withdrawn_queued_ids'] = nextIds.concat(addedDuringRead);
        } else if (withdrawn) {
          merged['withdrawn_queued_ids'] = withdrawn;
        }
        // Both rosters may already have confirmed the edit and retired the overlay during this GET.
        const pending = this.optimisticArchivedSessions.get(archiveKey);
        const archived = Wire.bool(previous, 'archived');
        if (pending) merged['archived'] = pending.archived;
        else if (pendingAtStart || archived !== archivedAtStart) merged['archived'] = archived;
        copy.raw = JSON.stringify(merged);
        return copy;
      };
      this.model.sessions = this.model.sessions.map(applyDetail);
      if (this.model.target() === target) {
        this.model.selected = this.cachedSessionByTarget(target) || applyDetail(this.model.selected);
      }
      this.host.publishDirectory();
      return true;
    } catch (_) {
      return false;
    } finally {
      this.detailRefreshPending.delete(key);
    }
  }

  async acknowledgeVisibleSession(row: ResourceRow): Promise<void> {
    if (row.kind !== 'session' || (row.session || row.id).includes('@') || !this.host.chatVisible() || !this.model.connected || this.model.target(row) !== this.model.target()) return;
    const session = this.sessionRow(row), raw = session.data();
    if (session.state !== 'unread' && !(session.state === 'idle' && Wire.bool(Wire.object(raw, 'work'), 'just_finished'))) return;
    const target = this.model.target(row), repo = this.model.repo(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/seen';
    const key = JSON.stringify([generation, scope, target]);
    if (!row.machine || this.seenPending.has(key) || this.model.operationBlocked(path)) return;
    const owner = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    const visible = (): boolean => owner() && this.host.chatVisible() && target === this.model.target();
    this.seenPending.add(key);
    try {
      // Opening the chat counts as reading even if the user goes back before the journal dispatches.
      const sameResult = (): boolean => owner() && this.sessionRow(row).raw === session.raw && this.sessionRow(row).state === session.state;
      await repo.call(path, 'POST', {}, '', sameResult);
      if (!owner()) return;
      const update = (item: ResourceRow): ResourceRow => {
        if (this.model.target(item) !== target || item.raw !== session.raw || item.state !== session.state) return item;
        const read = item.copy(item.group, 'idle'), data = read.data();
        data['state'] = 'idle'; data['unread'] = false;
        const work = Wire.object(data, 'work');
        if (Wire.has(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
        read.raw = JSON.stringify(data); return read;
      };
      this.model.sessions = this.model.sessions.map(update);
      if (this.model.target() === target) this.model.selected = update(this.model.selected);
      this.host.publishDirectory();
    } catch (error) { if (visible()) this.host.failure(error as Error); }
    finally { this.seenPending.delete(key); }
  }

  sessionFamily(row: ResourceRow): SessionRelations {
    const foldGroups = this.model.features.includes('sessions_side_fold') ? new Set<string>([this.model.profile.id, row.group].filter((v: string): boolean => !!v)) : new Set<string>();
    return sessionRelations(Wire.bool(row.data(), 'archived') ? this.model.archives.rows : this.model.sessions, unavailableSessionSources([this.model]), undefined, foldGroups);
  }
  // An accepted Retry follows the manager's instruction even if the displayed message changes.
  matchingHeldInstruction(expected: HeldAgentMessage, row: ResourceRow): HeldAgentMessage | undefined {
    return this.host.heldMessages(row).find((item: HeldAgentMessage): boolean => item.id === expected.id && item.state === expected.state &&
      item.line === expected.line && item.deleteOnly === expected.deleteOnly && item.blocker === expected.blocker);
  }
  removeHeldMessage(row: ResourceRow, id: string): boolean {
    const data = row.data(), previous = Wire.rows(data, 'undelivered');
    const kept = previous.filter((value: Record<string, Object>): boolean => Wire.text(value, 'id') !== id);
    if (kept.length === previous.length) return false;
    data['undelivered'] = kept; row.raw = JSON.stringify(data); return true;
  }
  cachedHeldAction(receipt: HeldActionReceipt): Record<string, Object> {
    const expected = receipt.expected;
    if (receipt.deleted) return Wire.payload(['target', 'id', 'deleted'], [receipt.target, expected.id, true]);
    return Wire.payload(['target', 'id', 'state', 'line', 'deleteOnly', 'queued', 'blocker'],
      [receipt.target, expected.id, expected.state, expected.line, expected.deleteOnly, expected.queued, expected.blocker]);
  }

  supportsAssistantTray(): boolean {
    return this.model.features.includes('assistant_tray') || this.model.features.includes('assistant_tray_v1');
  }

  private conversationTrayKey(conversationId: string): string {
    return this.model.scope() + ':' + conversationId;
  }

  conversationTraySnapshot(conversationId: string): TraySyncSnapshot | undefined {
    void this.model.conversationTrayRevision;
    return conversationId ? this.model.conversationTrays.get(this.conversationTrayKey(conversationId)) : undefined;
  }

  acceptConversationTrayPayload(conversationId: string, rawTray: Object | undefined | null): TraySyncSnapshot | undefined {
    if (!conversationId) return undefined;
    const parsed: ConversationTray | undefined = parseConversationTrayRecord(rawTray);
    if (!parsed) return undefined;
    const key = this.conversationTrayKey(conversationId);
    const decision: TraySyncDecision = acceptConversationTrayRecord(this.model.conversationTrays.get(key), parsed);
    if (!decision.accepted || !decision.snapshot) return decision.snapshot;
    this.model.conversationTrays.set(key, decision.snapshot);
    this.model.conversationTrayRevision++;
    return decision.snapshot;
  }

  private optimisticArchiveKey(machineId: string, sessionId: string): string {
    return JSON.stringify([(machineId || '').trim(), (sessionId || '').trim()]);
  }

  private applyOptimisticArchiveState(rows: readonly ResourceRow[]): ResourceRow[] {
    if (!this.optimisticArchivedSessions.size) return rows.slice();
    return rows.map((row: ResourceRow): ResourceRow => {
      const sid = row.session || row.id;
      const key = this.optimisticArchiveKey(row.machine, sid);
      const pending = this.optimisticArchivedSessions.get(key);
      if (pending === undefined) return row;
      const data = row.data();
      if (Wire.bool(data, 'archived') === pending.archived) return row;
      data['archived'] = pending.archived;
      const updated = row.copy(row.group, row.state);
      updated.raw = JSON.stringify(data);
      return updated;
    });
  }

  private reconcileOptimisticArchiveSnapshot(
    startEpoch: number,
    sessions: readonly ResourceRow[],
    conversations: readonly ResourceRow[]
  ): void {
    if (!this.optimisticArchivedSessions.size) return;
    // An early assistant publication or a detail read cannot confirm the other snapshot.
    const seen = new Set<string>();
    const conflicts = new Set<string>();
    const check = (row: ResourceRow): void => {
      const key = this.optimisticArchiveKey(row.machine, row.session || row.id);
      const pending = this.optimisticArchivedSessions.get(key);
      if (!pending) return;
      seen.add(key);
      if (Wire.bool(row.readData(), 'archived') !== pending.archived) conflicts.add(key);
    };
    sessions.forEach(check);
    conversations.forEach(check);
    this.optimisticArchivedSessions.forEach((state: OptimisticArchiveState, key: string): void => {
      if (state.epoch > startEpoch || conflicts.has(key)) return;
      // Absence from active rosters never confirms an unarchive; require a matching live row.
      if (!state.archived && !seen.has(key)) return;
      this.optimisticArchivedSessions.delete(key);
    });
  }

  /** Optimistically marks a session/conversation archived until the next Hub snapshot agrees (#26006). */
  setConversationArchived(machineId: string, sessionId: string, archived: boolean): void {
    const cleanSession = (sessionId || '').trim();
    if (!cleanSession) return;
    const cleanMachine = (machineId || '').trim();
    const epoch = ++this.optimisticArchiveEpoch;
    this.optimisticArchivedSessions.set(this.optimisticArchiveKey(cleanMachine, cleanSession), { archived, epoch });
    const nextSessions = applyOptimisticArchivedToRows(this.model.sessions, cleanMachine, cleanSession, archived);
    if (nextSessions.changed) this.model.sessions = nextSessions.rows;
    const nextDirectory = applyOptimisticArchivedToRows(this.model.directorySessions, cleanMachine, cleanSession, archived);
    if (nextDirectory.changed) this.model.directorySessions = nextDirectory.rows;
    const nextConversations = applyOptimisticArchivedToRows(this.model.conversations, cleanMachine, cleanSession, archived);
    if (nextConversations.changed) this.model.conversations = nextConversations.rows;
    if (nextSessions.changed || nextDirectory.changed || nextConversations.changed) this.host.publishDirectory();
  }

  canDeleteSessionRow(row: ResourceRow): boolean { return canDeleteSessionRecord(row); }
  private autoRenameKey(row: ResourceRow): string {
    const sid = row.session || row.id;
    return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), row.machine, sid]);
  }
  canAutoRenameAgent(row: ResourceRow): boolean {
    if (!this.model.connected || row.kind !== 'session' || Wire.bool(row.data(), 'assistant')) return false;
    const data = row.data();
    const sid = row.session || row.id;
    if (sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript') return false;
    if (!this.model.demo && !this.model.features.includes('agent_autoname')) return false;
    return !!row.machine && !!sid;
  }
  isAutoRenamingRow(row: ResourceRow): boolean {
    if (!row || row.kind !== 'session') return false;
    return this.model.namingAgentKeys.includes(this.autoRenameKey(row));
  }
  async autoRenameAgent(row: ResourceRow): Promise<string> {
    if (!this.model.canAutoRenameAgent(row)) return '';
    const key = this.autoRenameKey(row);
    if (this.model.namingAgentKeys.includes(key)) return '';
    const machine = row.machine, sid = row.session || row.id;
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(sid) + '/autoname';
    if (this.model.operationBlocked(path)) return 'pending_action';
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.model.namingAgentKeys = this.model.namingAgentKeys.concat([key]);
    try {
      await this.model.repo().call(path, 'POST', {}, '', (): boolean => this.model.owns(generation, scope));
      if (!this.model.owns(generation, scope)) return '';
      if (this.model.demo) await this.model.refresh();
      return '';
    } catch (error) {
      if (!this.model.owns(generation, scope)) return '';
      const msg = error instanceof Error ? error.message : 'failed';
      return msg || 'failed';
    } finally {
      this.model.namingAgentKeys = this.model.namingAgentKeys.filter((entry: string): boolean => entry !== key);
    }
  }
  private launchDisplayKey(machine: string, session: string): string {
    return (machine || '').trim() + '\0' + (session || '').trim();
  }
  recordLaunchDisplayModel(machine: string, session: string, displayModel: string): void {
    const clean = (displayModel || '').trim();
    const key = this.launchDisplayKey(machine, session);
    if (!clean || !machine.trim() || !session.trim()) return;
    this.launchDisplayModels.set(key, clean);
    this.model.launchDisplayRevision++;
  }
  optimisticLaunchDisplayModel(row: ResourceRow = this.model.selected): string {
    const _rev = this.model.launchDisplayRevision;
    void _rev;
    if (!row || !row.id) return '';
    const data = row.data();
    const key = this.launchDisplayKey(row.machine, row.session || row.id);
    const cached = this.launchDisplayModels.get(key) || '';
    if (Wire.text(data, 'model').trim() || Wire.has(data, 'requested_model')) {
      if (cached) {
        this.launchDisplayModels.delete(key);
      }
      return '';
    }
    return cached.trim();
  }

  cachedComputerStatus(row: ResourceRow, maxAgeMs: number = 30000): Record<string, Object> | undefined {
    if (!row || !row.id) return undefined;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    const entry = this.host.computerStatusCache().peek(key);
    if (!entry) return undefined;
    if (entry.generation !== this.model.connectionGeneration() || entry.scope !== this.model.scope()) {
      this.host.computerStatusCache().delete(key);
      return undefined;
    }
    if (Date.now() - entry.fetchedAt > maxAgeMs) return undefined;
    this.host.computerStatusCache().get(key);
    return entry.data;
  }

  updateComputerStatusCache(row: ResourceRow, data: Record<string, Object>): void {
    if (!row || !row.id) return;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    this.host.computerStatusCache().set(key, {
      data,
      fetchedAt: Date.now(),
      generation: this.model.connectionGeneration(),
      scope: this.model.scope()
    });
  }

  invalidateComputerStatus(machineId: string): void {
    this.host.computerStatusCache().delete('computer:' + machineId);
    this.host.computerStatusCache().delete('desktop:' + machineId);
  }

  async prefetchComputerStatus(row: ResourceRow, force: boolean = false): Promise<Record<string, Object> | undefined> {
    if (!row || !row.id || this.model.demo || !this.model.connected) return undefined;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const cacheKey = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    const key = JSON.stringify([generation, scope, cacheKey]);
    if (!force) {
      const cached = this.model.cachedComputerStatus(row);
      if (cached) return cached;
      const inflight = this.computerStatusPending.get(key);
      if (inflight && inflight.repo === repo) return inflight.work;
    }
    const encId = segment((row.id || '').trim());
    const path = row.isLinuxDesktop()
      ? '/api/v1/machines/' + encId + '/desktop'
      : '/api/v1/machines/' + encId + '/computer';
    const work = repo.call(path).then((res: Record<string, Object>): Record<string, Object> | undefined => {
      if (!this.model.owns(generation, scope) || this.repository !== repo) return undefined;
      this.host.computerStatusCache().set(cacheKey, { data: res, fetchedAt: Date.now(), generation, scope });
      return res;
    }, (error: Object): Promise<Record<string, Object> | undefined> => {
      if (!this.model.owns(generation, scope) || this.repository !== repo) return Promise.resolve(undefined);
      return Promise.reject(error);
    }).finally((): void => {
      if (this.computerStatusPending.get(key)?.work === work) this.computerStatusPending.delete(key);
    });
    this.computerStatusPending.set(key, { repo, work });
    return work;
  }

  rowUpdatedTimestamp(row: ResourceRow): number {
    const data = row.data();
    const raw = Wire.text(data, 'updated_at', Wire.text(data, 'last_at', Wire.text(data, 'created_at')));
    const parsed = raw ? Date.parse(raw) : NaN;
    return Number.isFinite(parsed) ? parsed : Date.now();
  }

  indexDirectoryArchive(): void {
    if (!this.model.archiveStore.isOpen()) return;
    const scope = this.model.archiveScope();
    if (!scope || !this.model.archiveStore.isScopeCurrent(scope)) return;
    const items: ArchiveConversationInput[] = [];
    const combined = this.model.conversations.concat(this.model.sessions);
    for (let i = 0; i < combined.length; i++) {
      const row = combined[i];
      const sid = row.session || row.id;
      if (!sid) continue;
      const data = row.data();
      const chatKey = encodeArchiveChatKey(row.kind || 'conversation', row.machine || '', sid);
      const summary = Wire.text(data, 'last_text') || row.detail || Wire.text(data, 'cwd') || '';
      const title = row.title || sid;
      items.push({
        id: chatKey,
        title,
        summary,
        updatedAt: this.rowUpdatedTimestamp(row)
      });
    }
    if (items.length > 0) {
      void this.model.archiveStore.indexConversations(scope, items).catch((): void => {});
    }
  }

  rowFromArchiveHit(hit: ArchiveSearchHit): ResourceRow | undefined {
    if (hit.scope && hit.scope !== this.model.archiveScope()) return undefined;
    if (hit.kind === 'knowledge') {
      const found = this.model.knowledge.find((r: ResourceRow): boolean => r.id === hit.refId);
      if (found) return found;
      const row = ResourceRow.from(
        Wire.payload(['id', 'title', 'content', 'kind'], [hit.refId, hit.title, hit.body, hit.chatKey]),
        'knowledge'
      );
      row.group = this.model.profile.id;
      row.manager = this.model.profile.manager;
      return row;
    }
    const parts = decodeArchiveChatKey(hit.chatKey);
    if (!parts) return undefined;
    const pool = parts.kind === 'session' ? this.model.sessions.concat(this.model.archives.rows) : this.model.conversations;
    const existing = pool.find((r: ResourceRow): boolean =>
      (!parts.machineId || r.machine === parts.machineId) && (r.session || r.id) === parts.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [parts.sessionId, parts.sessionId, parts.machineId, hit.title || parts.sessionId, hit.snippet || hit.body]
    );
    const row = ResourceRow.from(data, parts.kind === 'session' ? 'session' : 'conversation');
    row.group = this.model.profile.id;
    row.manager = this.model.profile.manager;
    return row;
  }

  rowFromRagCitation(citation: LocalRagCitation): ResourceRow | undefined {
    const syntheticHit: ArchiveSearchHit = {
      scope: citation.scope,
      kind: citation.kind,
      refId: citation.itemId,
      chatKey: citation.targetKey,
      title: citation.title,
      body: citation.excerpt,
      timestamp: 0,
      score: 1,
      snippet: citation.excerpt,
      ranges: []
    };
    return this.rowFromArchiveHit(syntheticHit);
  }

  rowFromVisualHit(hit: VisualSearchHit): ResourceRow | undefined {
    if (!hit.sessionId) return undefined;
    // VisionKit uses a different key from the epoch-scoped text archive.
    const scope = toAlphanumericVisionScope(this.model.demo ? 'demo' : this.model.profile.id,
      this.model.demo ? 'demo' : this.model.profile.manager);
    const payload = Wire.object(Wire.record(hit), 'payload');
    if ((hit.scope !== undefined && hit.scope !== scope) ||
        (Wire.has(payload, 'scope') && payload['scope'] !== scope)) return undefined;
    const pool = this.model.conversations.concat(this.model.sessions).concat(this.model.archives.rows);
    const existing = pool.find((r: ResourceRow): boolean =>
      (!hit.machineId || r.machine === hit.machineId) && (r.session || r.id) === hit.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [hit.sessionId, hit.sessionId, hit.machineId, hit.title || hit.sessionId, hit.snippet]
    );
    const row = ResourceRow.from(data, 'conversation');
    row.group = this.model.profile.id;
    row.manager = this.model.profile.manager;
    return row;
  }
  acceptPlanEvent(data: Record<string, Object>): void {
    const planObj = Wire.object(data, 'plan');
    const planId = (Wire.text(planObj, 'id') || Wire.text(data, 'plan_id') || Wire.text(data, 'id')).trim();
    const conv = (Wire.text(planObj, 'conversation') || Wire.text(data, 'conversation')).trim();
    const planMgr = Wire.text(planObj, 'manager') || Wire.text(data, 'manager') || '';
    const planState = (Wire.text(planObj, 'state') || Wire.text(data, 'state')).trim();
    if (planId && conv) {
      const canonicalConv = this.canonicalPlanConversationId(conv, planMgr);
      const scopeKey = this.planScopeKey(canonicalConv, planMgr);
      if (scopeKey) {
        const prevMerged = this.reconcilePlanAliasKeys(canonicalConv, planMgr);
        const planKey = scopeKey + '\u0000' + planId;
        const nextSet = new Set<string>(prevMerged.baseSet);
        let nextOpen: boolean | undefined;
        if (planState === 'open') {
          nextOpen = true;
          nextSet.add(planId);
        } else if (planState) {
          nextOpen = false;
          nextSet.delete(planId);
        }
        const prevAuth = this.wsPlanAuthorityByKey.get(planKey);
        let authorityChanged = false;
        if (nextOpen !== undefined) {
          if (!prevAuth || prevAuth.open !== nextOpen) authorityChanged = true;
          this.wsPlanAuthorityByKey.set(planKey, {
            open: nextOpen,
            seq: ++this.planAuthoritySeq,
            isFeed: false,
            order: ++this.planWriteOrder
          });
        }
        const setChanged = prevMerged.changed || !this.setsEqual(prevMerged.origCanonicalSet, nextSet);
        if (setChanged) {
          if (nextSet.size > 0) this.openPlanIdsByConversation.set(scopeKey, nextSet);
          else this.openPlanIdsByConversation.delete(scopeKey);
        }
        if (setChanged || authorityChanged) {
          this.model.pendingSignalsRev++;
          this.host.refreshMainBackgroundProjection();
        }
      }
    }
  }

  private deletedConversationIds(assistant: Record<string, Object>): Set<string> {
    const ids = new Set<string>();
    if (!this.deletedConversationTombstones.size) return ids;
    const scope = this.model.scope();
    // A delete can arrive before the first roster reveals the backing session ID.
    for (const data of Wire.rows(assistant, 'conversations')) {
      const entry = this.deletedConversationTombstones.get(this.conversationTrayKey(Wire.text(data, 'id')));
      if (entry) entry.session = Wire.text(data, 'session_id') || entry.session;
    }
    this.deletedConversationTombstones.forEach((entry: DeletedConversation): void => {
      if (entry.scope !== scope) return;
      ids.add(entry.id);
      ids.add(entry.session);
    });
    return ids;
  }

  private withoutDeletedSessions(rows: ResourceRow[], ids: Set<string>): ResourceRow[] {
    if (!ids.size) return rows;
    // An unrelated Agent session can share the conversation's ID.
    return rows.filter((row: ResourceRow): boolean =>
      !Wire.bool(row.readData(), 'assistant') || (!ids.has(row.id) && !ids.has(row.session)));
  }

  private reconcileDeletedConversations(startEpoch: number, sessions: ResourceRow[], conversations: ResourceRow[]): void {
    if (!this.deletedConversationTombstones.size) return;
    const scope = this.model.scope(), present = new Set<string>();
    for (const row of conversations) { present.add(row.id); present.add(row.session); }
    for (const row of sessions) {
      if (Wire.bool(row.readData(), 'assistant')) { present.add(row.id); present.add(row.session); }
    }
    this.deletedConversationTombstones.forEach((entry: DeletedConversation, key: string): void => {
      if (entry.scope === scope && entry.epoch <= startEpoch && !present.has(entry.id) && !present.has(entry.session)) {
        this.deletedConversationTombstones.delete(key);
      }
    });
  }

  removeConversation(convId: string): void {
    if (!convId) return;
    const key = this.conversationTrayKey(convId);
    const session = this.conversationById(convId, '')?.session || this.deletedConversationTombstones.get(key)?.session || convId;
    this.deletedConversationTombstones.set(key, { scope: this.model.scope(), id: convId, session, epoch: ++this.deletionEpoch });
    this.model.conversationTrays.delete(key);
    this.model.conversationTrayRevision++;
    const deleted = new Set<string>([convId, session]);
    this.model.conversations = this.model.conversations.filter((row: ResourceRow): boolean => !deleted.has(row.id) && !deleted.has(row.session));
    this.model.sessions = this.withoutDeletedSessions(this.model.sessions, deleted);
    if (this.model.sidebarConfig) {
      const cleaned = JSON.stringify(removeConversationFromSidebarConfig(Wire.parse(this.model.sidebarConfig), convId));
      if (cleaned !== this.model.sidebarConfig) this.model.sidebarConfig = cleaned;
    }
    this.host.publishDirectory();
  }

}
