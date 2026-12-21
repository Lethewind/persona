import type { CallFirstStartOptions, StartGateLock } from '../core/StarterCallCoordinator';
import {
  canAcknowledgeMissingReceiptFields,
  canReleaseUnconfirmedWriteFields
} from '../core/PendingWriteSummary';
import { requestHome } from '../core/RequestSource';
import {
  buildInterjectBackgroundPayload,
  confirmInterjectBackgroundResponse,
  followUpDeliveryMode,
  followUpSendPlan,
  hasHeldBackgroundWait,
  isBackgroundOnlySession,
  parseInterjectBackground
} from '../core/FollowUpDelivery';
import type { FollowUpDeliveryOptions, FollowUpSendPlan } from '../core/FollowUpDelivery';
import { turnChangesFromWork } from '../core/WorkPresentation';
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
import type { ShareHandoffEnvelope } from '../core/ShareExtensionFlow';
import {
  PendingContinuationDraft,
  matchesPendingContinuationDraft,
  matchesPendingShareDraft,
  PhoneListRead,
  defaultClientTodosV2Prefs,
  emptyColdStartMetrics,
  executeColdStartStages,
  finalizeColdStartMetrics,
  formatColdStartMetricsSummary,
  machineSessionCacheKey,
  managerHeaderMap,
  parseAssistantLabsSeen,
  resolveClientTodosV2Prefs,
  validTodosV2QuietHours
} from './ClientBootstrap';
import type {
  CachedComputerStatus,
  ClientTodosV2AttentionPrefs,
  ClientViewLease,
  ColdStartMetrics,
  DevicePreferenceChange,
  ExpandedAttachmentList,
  OptimisticArchiveState,
  SidebarChatTotal,
  WidgetTodoToggleResult
} from './ClientBootstrap';
import type { BotmuxAttachmentMeta, BotmuxDisplayMode, BotmuxMessage } from '../core/BotmuxPresentation';
import type { BackgroundRound } from '../core/BackgroundActivity';
import { activePendingSignalsKey, type ActivePendingSignals, activityFeedRound, type BackgroundSeenState, BackgroundSeenStore, buildBackgroundSeenRequest, compareIsoNano, parseBackgroundSeen, splitBackgroundRounds } from '../core/BackgroundActivity';
import type { TailBranchSummary, ViewerRole } from '../core/RewindEdit';
import { isDuplicateMentionContext } from '../core/MentionMenu';
import type { MentionContextPayload } from '../core/MentionMenu';
import {
  collaborationRoleDispatchSupported,
  deleteCollaborationRole as removeModelRole,
  readCollaborationRoles,
  saveCollaborationRole as putModelRole
} from '../core/CollaborationRoles';
import type { CollaborationRoleCatalog, CollaborationRoleInput, CollaborationRoleTransport } from '../core/CollaborationRoles';
import { parseBranchGroup } from '../core/RewindEdit';
import type { HubAccess } from '../core/HubAccess';
import { ConversationMarkdownCache, extractAssistantReplyFiles, liftedMessageWords, markdownVisibleText, parseMarkdown } from '../core/Markdown';
import {
  BoundedLruMap,
  COMPUTER_STATUS_CACHE_LIMIT,
  EXPANDED_ATTACHMENTS_CACHE_LIMIT,
  MESSAGE_METADATA_CACHE_LIMIT,
  planMemoryTrim,
  resolveListCachedCount
} from '../core/RuntimeMemoryBudget';
import type { ListCacheRole, MemoryPressureTier } from '../core/RuntimeMemoryBudget';
import type { ConversationRecapItem } from './Wire';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { AssistantViewModel } from './AssistantView';
import { SshTunnel } from './SshTunnel';
import type { SshProxyLease } from './SshTunnel';
import type { PairingSshRoute } from './PairingSsh';
import { KnowledgeRecording } from './KnowledgeRecording';
import { deviceLook } from './DeviceLook';
import { storedPhoneInterfaceStyle } from '../core/PhoneInterfaceStyle';
import { clientLocale, initializeClientLanguage, setClientLanguage } from '../core/ClientLocale';
import { dictationLocale, dictationTexts } from '../core/DictationLanguage';
import { HUB_DICTATION_PATH, isHubDictationAvailable } from '../core/HubDictationWire';
import type { HubDictationSocket } from '../core/HubDictationSession';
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
import { dictationPreference } from '../platform/DictationPreference';
import { i18n } from '@kit.LocalizationKit';
import { DemoRepository } from './DemoRepository';
import { NavigationContext } from './NavigationContext';
import { utf8Bytes } from '../core/TranscriptCache';
import { feedMemoryCacheFor, purgeFeedMemoryCacheForHub } from '../core/FeedCacheSync';
import { decodeSessionSnapshot, sanitizeSnapshotSidebarConfig } from '../core/SessionSnapshot';
import type { OutboxTargetIdPair } from './ChatDraftStore';
import { ChatDraftStore, ChatDraft, ChatOutboxEntry, DraftForwardImage, draftForwardRows } from './ChatDraftStore';
import { clearImagePreviews } from '../platform/NativePreview';
import { forwardPrefix, forwardOrigin, forwardGroups } from '../core/ChatForwardWire';
import { chatTrace, parseReplyTokenUsage, SnapshotIndexCache } from '../core/ChatDiagnostics';
import { evaluateHubCompat, hubCompatFromErrorCode, hubCompatFromWsClose } from '../core/HubCompat';
import type { HubCompatState } from '../core/HubCompat';
import type { HealthSnapshotBacking } from '../platform/NativeHealthSync';
import { replyTranslationStore, ReplyTranslationOwner } from './ReplyTranslationStore';
import type { ReplyTranslationMode, TranslationPrefsData } from '../core/ReplyTranslation';
import { conversationTopicsStore } from './ConversationTopicsStore';
import { parseMessageContent } from '../core/MessageContent';
import {
  DELEGATED_KEPT_MAX,
  SECRET_HANDOFF_REFUSED_CODE,
  SECRET_RUN_ENV_REFUSED_CODE,
  buildOwnerApprovalReplyBody,
  decodeInteractionDecision,
  extractOwnerApprovalPhrase,
  firstBlockingDecision,
  interactionCanSubmit,
  interactionCanUseOwnerApprovalPhrase,
  interactionRawData,
  interactionResolution,
  isPersonaAskUserQuestion,
  outboundSenderErrorKey,
  parseDelegatedQuestions,
  parseInteractionReansweredEvent,
  parseResolutionInfo,
  reanswerErrorKey
} from './InteractionDecision';
import type { DelegatedAnswer, DelegatedQuestion } from '../core/DelegateDecisions';
import { answeredViaToWire, parseAnsweredVia } from '../core/SupervisionFleet';
import { ChatAttachments } from './ChatAttachments';
import { AgentAttentionCard, agentAttentionCards, assistantQuestionEvidenceRows, waitingAgentBadge } from './AgentAttention';
import type { AssistantQuestionEvidenceRow } from './AgentAttention';
import type { PreparedAttachmentSend } from './ChatAttachments';
import { nativeNotifications } from '../platform/NativeNotifications';
import { nativeLiveView } from '../platform/NativeLiveView';
import type { LiveViewPrefsStorage } from '../platform/NativeLiveView';
import { resolveManagerScope } from '../core/ScopePolicy';
import { SessionWorkspace } from './SessionWorkspace';
import { bundleManager, common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { HubTransport, EndpointConfig, HttpFailure } from '../platform/HubTransport';
import { CredentialVault } from '../platform/CredentialVault';
import { LocalStore } from '../platform/LocalStore';
import { sessionRelations, SessionRelations, unavailableSessionSources } from './SessionRelations';
import {
  applyOptimisticArchivedToRows,
  canDeleteSessionRecord,
  acceptConversationTrayRecord,
  parseConversationTrayRecord,
  SessionArchive
} from './SessionArchive';
import type { TraySyncDecision, TraySyncSnapshot } from './AssistantTrays';
import type { ConversationTray } from './ConversationTrayWire';
import { HubRepository, segment } from './HubRepository';
import { backgroundActivityFolded, backgroundActivityFoldPatch, backgroundActivityPlacementVisibility, composerModelVariantPatch, conversationHeaderPatch, conversationPlacementPatch, conversationPlacementReset } from '../core/ConversationPlacements';
import type { ComposerModelChoice, ConversationHeaderAction, ConversationPlacementSection } from '../core/ConversationPlacements';
import { savedPromptPlacementPatch, savedPromptPlacementReset } from '../core/SavedPromptPlacements';
import { savedPromptsConcernsManager } from '../core/SavedPrompts';
import type { UIPlacementChoice, UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { UIPlacementReads } from '../core/UIPlacementReads';
import type { UIPlacementEditorStatus } from '../core/UIPlacementReads';
import { publicPlacementAccess, UI_PLACEMENTS_FEATURE } from '../core/UIPlacementsLegacyCompat';
import { secondaryPlacementPatch, secondaryPlacementReset } from '../core/SecondaryPlacements';
import type { SecondaryPlacementGroup, SecondaryPlacementSection } from '../core/SecondaryPlacements';
import type { UIPlacementAccess, UIPlacementRead } from '../core/UIPlacementsLegacyCompat';
import type { UIPlacementOwnerRef, UIPlacementPatch } from './UIPlacementsWire';
import { groupUserImages, transcriptItemImageVersion, transcriptItemSourceMachine } from '../core/MessageImageGallery';
import { parseAssistantActionSource } from '../core/CardReplyPlace';
import type { CardReplyParsed } from '../core/CardReplyPlace';
import { extractSideRequest } from '../core/SideRequest';
import type { SideRequestExtraction } from '../core/SideRequest';
import { OwnSendsBook, countUnmatchedPendingFollowUps, filterWithdrawnItems, mergeWithdrawnQueuedIdsIntoSummary, restorableTextForOwnSend, withdrawnClientMsgIds, withdrawnClientMsgIdSet, withdrawnQueuedIdSet } from '../core/WithdrawnMessages';
import type { PendingLocalFollowUpRef, WithdrawnPendingRef } from '../core/WithdrawnMessages';
import { STREAM_OWNER_PRE_ECHO, STREAM_OWNER_UNSET, placeLivePreviewAndOutbox, resolveStreamOwnerSeq } from '../core/InterjectionPlacement';
import { RosterMembershipRead } from './ConversationMembership';
import { Wire, ResourceRow, ChatMessage, Decision, HubProfile, HeldAgentMessage, ImageLimits } from './Wire';
import type { HeldBlockerMeta, UndeliveredBackgroundTask } from '../core/HeldMessagePresentation';
import { tr, Strings } from '../design/Strings';
import { withSourceContext, messageDisplay } from './Compatibility';
import { MutationRecord, MutationStore } from './MutationStore';
import { canonicalMutationPath } from './TaskRouteCompat';
import { TranscriptModel } from './TranscriptModel';
import type { TranscriptLoadState } from './TranscriptModel';
import type { ItemsErrorKind } from '../core/ItemsLoadRecovery';
import { Pairing, PairingTarget } from '../platform/Pairing';
import type { NetBearerKind } from '../platform/NativeNetResilience';
import {
  CENTER_RECHECK_MS,
  buildMeshRouteCandidates,
  canonicalUrlKey,
  candidateTlsPin,
  isAllowedAltAddress,
  isPrivateOrLanHost,
  normalizeAltCandidateUrl,
  resolveHelloHubIdentity
} from '../core/MeshPairing';
import type { MeshRouteCandidate } from '../core/MeshPairing';
import { HubRoutePreferences } from '../core/HubRoutePreferences';
import type { HubRouteTransport } from '../core/HubRoutePreferences';
import type { RouteMeasurement } from '../core/HubRouteSelection';
import { ConversationPlanReplay } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import { isAgentInput, recordedDuration } from '../core/AgentEvents';
import { collaborationCall } from '../core/CollaborationTranscript';
import type { ReplySource } from '../core/ReplyModels';
import { scopeKey, sessionCapabilities, projectToolTurn, TranscriptReducer, projectTranscriptRows, transcriptRecord, displayQuestionReply } from '../core/Domain';
import type { TranscriptProjectionMemory, TranscriptDisplayRow, SessionCapabilityInput, EffectiveSessionCapabilities, TranscriptItem, TranscriptSnapshot, JsonObject, ToolTurnProjection, WorkInspectionStep } from '../core/Domain';
import { extractPublishedModules, isRecordingModuleAllowed, parseStoredHubModules, serializeStoredHubModules } from '../core/XiaoYiActions';
import {
  LARK_MODULE_FEATURE,
  MAIL_MODULE_FEATURE,
  hasRegisteredPushRoute,
  isHubModuleAllowed,
  isHubPageHidden,
  parseHiddenHubPages
} from '../core/HubModules';
import { buildNextSuggestionsPayload, parseAssistantNextSuggestions, resolveAuthoritativeNextSuggestions } from '../core/NextSuggestions';
import { decodeContinuationState } from '../core/ContinuationState';
import {
  COUNTS_VIEW_FEATURE,
  canonicalAgentsNeedsYouCount,
  canonicalPersonaCardsCount,
  canonicalTodosNeedsYouCount,
  countsRosterEntryFromData,
  decodeStoredCountsViews,
  encodeStoredCountsViews,
  parseCountsFrame,
  reconcileCountsViewsWithRoster,
  reduceCountsViews
} from '../core/CountsView';
import { buildTimelineHighlightsTogglePayload } from '../core/LabsSettings';
import {
  assistantProfilePathForManager,
  buildCollaborationRolesTogglePayload,
  buildIntelligentUIV1TogglePayload,
  buildVisualAnswersDensityPayload,
  collaborationRolesFlag,
  isConfigurationConflict,
  isIntelligentUIV1Supported,
  isVisualAnswersDensitySupported,
  resolveIntelligentUIV1Enabled,
  resolveVisualAnswersDensity
} from '../core/LabsSettings';
import type { VisualAnswersDensity } from '../core/LabsSettings';
import type { AssistantLaunchComputer, AssistantLeaderInfo, ConversationSwitchReport, ConversationSwitchesRequestOptions, RawMachineRecordLike } from '../core/MultiComputerLaunch';
import {
  buildConversationSwitchesPayload,
  eligibleAssistantLaunchComputers,
  parseAssistantLeadersResponse,
  parseConversationSwitchReport
} from '../core/MultiComputerLaunch';
import type { ClaudeTakeoverCapability, ClaudeTakeoverPlan, SessionTakeoverCapability } from '../core/ClaudeTakeover';
import {
  canForkFallbackForClaudeTakeover,
  DRIVER_TAKEOVER_CODEX,
  extractClaudeTakeoverCapability,
  extractSessionTakeoverCapability,
  isClaudeTakeoverOffered,
  isSessionTakeoverOffered,
  parseClaudeTakeoverPlan
} from '../core/ClaudeTakeover';
import type { CountsManagerRosterEntry, KeptHubCountsViews } from '../core/CountsView';
import type { EngineSwitchContext } from '../core/EngineSwitch';
import { buildDeviceRegisterPayload, deviceRegisterPath } from '../core/NotificationSettings';
import { clearWidgetSnapshot, scheduleWidgetSnapshotSync } from '../platform/NativeFormSync';
import { todayTokensFromMetrics, todayTokensFromUsageDays } from '../core/TokenUsage';
import { QuestionReadsBook } from '../core/QuestionReads';
import type { QuestionReadsSnapshot } from '../core/QuestionReads';
import {
  ARCHIVE_SEARCH_FEATURE,
  isShortArchivedSessionPrefix,
  parseArchiveSource,
  runtimeSessionExactLookupPath
} from '../core/AssistantSearch';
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
import type { NavigationPatchOptions, NavigationSyncStatus, SidebarPagesConfig } from '../core/SidebarNavigation';
import { assistantWatchesEventMatchesManager } from '../core/AssistantWatches';
import { IndexedArchiveStore } from '../platform/IndexedArchiveStore';
import type {
  ArchiveConversationInput,
  ArchiveKnowledgeInput,
  ArchiveMessageInput
} from '../platform/IndexedArchiveStore';
import { decodeArchiveChatKey, encodeArchiveChatKey } from '../core/OfflineArchiveSearch';
import type { ArchiveSearchHit, ArchiveSearchKind } from '../core/OfflineArchiveSearch';
import {
  OfflineOutboxQueue,
  canAutoSendOfflineItem,
  canManualSendOfflineItem
} from '../core/OfflineOutboxQueue';
import type { OfflineOutboxItem } from '../core/OfflineOutboxQueue';
import { LocalAiBridge } from '../platform/LocalAiBridge';
import type { LocalAiDiagnostics } from '../platform/LocalAiBridge';
import { ConfidentialVault } from '../platform/ConfidentialVault';
import type { ConfidentialVaultStatus } from '../platform/ConfidentialVault';
import type { LocalRagAnswer, LocalRagCitation, VisualSearchHit } from '../core/LocalRagEngine';
import { nativePushKit } from '../platform/NativePushKit';
import type { PushKitDiagnosticsSnapshot } from '../core/PushKitDiagnostics';
export type {
  ClientTodosV2AttentionPrefs,
  ClientViewLease,
  HeldBlockerMeta,
  UndeliveredBackgroundTask,
  WidgetTodoToggleResult
};

export interface ActiveBackgroundBlockedHeld {
  readonly message: ChatMessage;
  readonly blocker: HeldBlockerMeta;
}

export interface LocalAiDiagnosticsSnapshot {
  readonly ai: LocalAiDiagnostics;
  readonly vault: ConfidentialVaultStatus;
}

/** Retain the first eligible row when a legacy conversation omits the machine. */
const CLIENT_CLOSEOUT_MARKDOWN_FEATURE: string = 'closeout.markdown.v1';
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

interface ComposerSessionSnapshot {
  row: ResourceRow;
  raw: string;
  data: Record<string, Object>;
  capabilities: EffectiveSessionCapabilities;
}

interface DirectoryCopy { row: ResourceRow; key: string; assistant: boolean; }
interface HeldActionReceipt { scope: string; pairing: number; target: string; expected: HeldAgentMessage; deleted: boolean; }

class LocalLiveViewPrefsStorage implements LiveViewPrefsStorage {
  private readonly store: LocalStore;
  constructor(store: LocalStore) { this.store = store; }
  get(key: string): Promise<string | undefined> { return this.store.get(key); }
  put(key: string, value: string): Promise<void> { return this.store.put(key, value); }
}

class LocalHealthSnapshotStorage implements HealthSnapshotBacking {
  private readonly store: LocalStore;
  constructor(store: LocalStore) { this.store = store; }
  get(key: string): Promise<string> { return this.store.get(key); }
  put(key: string, value: string): Promise<void> { return this.store.put(key, value); }
  remove(key: string): Promise<void> { return this.store.remove(key); }
}

export class SideLandingTarget {
  readonly parentKey: string;
  readonly sideRow: ResourceRow;
  constructor(parentKey: string, sideRow: ResourceRow) {
    this.parentKey = parentKey;
    this.sideRow = sideRow;
  }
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

@ObservedV2
export class ClientModel {
  readonly ssh: SshTunnel = new SshTunnel();
  private static pairingEpochs: Map<string, number> = new Map();
  pairingRevision(profileId: string = this.profile.id): number { return ClientModel.pairingEpochs.get(profileId) || 0; }
  private static forgetHooks: Set<(hubId: string, context: common.Context) => Promise<void>> = new Set();
  static registerForgetHook(hook: (hubId: string, context: common.Context) => Promise<void>): void {
    ClientModel.forgetHooks.add(hook);
  }
  private static statusHooks: Set<(pendingCount: number, workingCount: number, context: common.Context) => void> = new Set();
  static registerStatusHook(hook: (pendingCount: number, workingCount: number, context: common.Context) => void): void {
    ClientModel.statusHooks.add(hook);
  }
  private static memoryTrimHooks: Set<(level: number) => void> = new Set();
  static registerMemoryTrimHook(hook: (level: number) => void): void {
    ClientModel.memoryTrimHooks.add(hook);
  }
  private static activePaneCountProvider: (() => number) | undefined = undefined;
  static registerActivePaneCountProvider(provider: (() => number) | undefined): void {
    ClientModel.activePaneCountProvider = provider;
  }
  private static modelSyncHooks: Set<(model: ClientModel, context: common.Context) => void> = new Set();
  static registerModelSyncHook(hook: (model: ClientModel, context: common.Context) => void): void {
    ClientModel.modelSyncHooks.add(hook);
  }
  private notifyModelSyncHooks(): void {
    if (!this.context || this.detached) return;
    for (const hook of ClientModel.modelSyncHooks) {
      try { hook(this, this.context); } catch (_) {}
    }
  }
  private notifyStatusHooks(): void {
    if (this.context && !this.detached && this.ready) {
      scheduleWidgetSnapshotSync(this.context, this);
      this.notifyModelSyncHooks();
    }
    if (this.detached || this.demo || !this.connected || !this.context || ClientModel.statusHooks.size === 0) return;
    const workingCount = this.sessions.filter((s: ResourceRow): boolean => s.state === 'working').length;
    const pendingCount = this.phoneAgentBadge((): boolean => false);
    for (const hook of ClientModel.statusHooks) {
      try { hook(pendingCount, workingCount, this.context); } catch (_) {}
    }
  }
  private retirePairing(id: string): void { ClientModel.pairingEpochs.set(id, (ClientModel.pairingEpochs.get(id) || 0) + 1); }
  retireHubConnections(id: string): void {
    const root = this.directoryParent || this;
    if (root.profile.id === id) {
      root.stopReconnect(); root.reconnectAttempt = 0; root.generation++; root.selectionGeneration++; root.connected = false;
      root.privatePlacementReads.disconnect();
      root.closePendingRoute();
      root.transcript?.clearLive(); root.transcript?.pauseAutoRetry(); root.clearPendingDecisions();
      root.ssh.stop(); root.repository?.close(); root.repository = undefined;
      root.releaseTerminal();
      root.scheduleReconnect();
    }
    root.retireViews(id);
    root.publishDirectory();
  }
  @Trace ready: boolean = false;
  @Trace bootstrapMetrics: ColdStartMetrics = emptyColdStartMetrics();
  bootstrapDiagnosticsSummary(): string {
    return formatColdStartMetricsSummary(this.bootstrapMetrics);
  }
  @Trace projectsRequested: boolean = false;
  @Trace pairingLink: string = '';
  @Trace notificationTarget: string = '';
  @Trace pendingXiaoYiRoute: string = '';
  @Trace pendingShareHandoffRevision: number = 0;
  @Trace pendingShareTodoRevision: number = 0;
  @Trace pendingContinuation: string = '';
  @Trace continuationWorkbenchTab: number = 0;
  @Trace continuationInspectorOpen: boolean = false;
  private pendingShareHandoff: ShareHandoffEnvelope | undefined = undefined;
  private pendingShareDraft: PendingContinuationDraft | undefined = undefined;
  private pendingShareTodo: ShareHandoffEnvelope | undefined = undefined;
  private pendingShareTodoLocationPrefix: string = '';
  private flushingShareTodo: boolean = false;
  private consumedShareHandoffTokens: Set<string> = new Set();
  private pendingContinuationDraft: PendingContinuationDraft | undefined = undefined;
  @Trace rememberedHubModules: string[] | null = null;
  @Trace publicPlacementRead: UIPlacementRead | undefined = undefined;
  @Trace publicPlacementEditorStatus: UIPlacementEditorStatus = 'offline';
  private readonly placementReads = new UIPlacementReads((value: UIPlacementRead | undefined) => {
    this.publicPlacementRead = value;
    this.syncTranscriptBackgroundFold();
  }, (status: UIPlacementEditorStatus) => {
    this.publicPlacementEditorStatus = status;
  });
  @Trace privatePlacementRead: UIPlacementRead | undefined = undefined;
  @Trace privatePlacementEditorStatus: UIPlacementEditorStatus = 'offline';
  private readonly privatePlacementReads = new UIPlacementReads((value: UIPlacementRead | undefined) => {
    this.privatePlacementRead = value;
  }, (status: UIPlacementEditorStatus) => {
    this.privatePlacementEditorStatus = status;
  });
  @Trace useHerdrTabName: boolean = false;
  @Trace agentsDisplaySupported: boolean = false;
  @Trace keepSeenUnread: boolean = false;
  @Trace keepSeenUnreadSupported: boolean = false;
  /** Effective quiet-active flag (broad hide OR any selective unread rule). */
  @Trace hideAgentIntroducedUnread: boolean = false;
  /** Raw server `hide_agent_introduced_unread` flag bound to broad toggles and persisted to cache. */
  @Trace broadHideAgentIntroducedUnread: boolean = false;
  @Trace hideAgentIntroducedUnreadSupported: boolean = false;
  @Trace hideBackgroundUnread: boolean = false;
  @Trace hideBackgroundUnreadSupported: boolean = false;
  @Trace hideRoutineTaskUnread: boolean = false;
  @Trace hideRoutineTaskUnreadSupported: boolean = false;
  @Trace unreadQuietOrigins: string[] = [];
  @Trace unreadQuietOriginsSupported: boolean = false;
  @Trace unreadQuietPrefixes: string[] = [];
  @Trace unreadQuietPrefixesSupported: boolean = false;
  @Trace unreadSettleHours: number = 0;
  @Trace unreadSettleHoursSupported: boolean = false;
  @Trace unreadQuietSaving: boolean = false;
  @Trace agentIntroducedUnreadHintDismissed: boolean = false;
  @Trace agentsDisplaySaving: boolean = false;
  @Trace hideAgentIntroducedUnreadSaving: boolean = false;
  private agentsDisplayRevision: number = 0;
  private agentsDisplaySaveSeq: number = 0;
  private hideAgentIntroducedSaveSeq: number = 0;
  private unreadQuietSaveSeq: number = 0;
  @Trace showBotmux: boolean = true;
  @Trace showBotmuxSupported: boolean = false;
  @Trace botmuxOwnerUnionId: string | undefined = undefined;
  @Trace botmuxDisplayMode: BotmuxDisplayMode = 'decode';
  @Trace turnChangesShown: boolean | null = null;
  @Trace turnChangesConfigured: boolean = false;
  @Trace turnChangesCanWrite: boolean = false;
  @Trace turnChangesUnsupported: boolean = false;
  @Trace turnChangesSaving: boolean = false;
  @Trace turnChangesError: string = '';
  private turnChangesRevision: number = 0;
  private turnChangesPendingWrite: boolean | undefined = undefined;
  @Trace conversationOrder: string[] = [];
  private savedConversationOrder: string[] = [];
  private conversationArrange: ConversationOrderCoordinator = new ConversationOrderCoordinator();
  private botmuxDisplayModeRevision: number = 0;
  private initialSessionsListHydrated: boolean = false;
  private initialHydratedKey: string = '';
  private refreshStartedWithSessionsList: boolean = false;
  private helloHydrationKey: string = '';
  private helloHydrationPromise: Promise<void> | undefined = undefined;
  @Trace nextSuggestionsValue: boolean | null = null;
  @Trace nextSuggestionsLoaded: boolean = false;
  @Trace nextSuggestionsSaving: boolean = false;
  @Trace nextSuggestionsError: string = '';
  private nextSuggestionsRevision: number = 0;
  @Trace interjectBackground: boolean = false;
  @Trace interjectBackgroundSupported: boolean = false;
  @Trace interjectBackgroundSaving: boolean = false;
  @Trace interjectBackgroundError: string = '';
  private interjectBackgroundRevision: number = 0;
  @Trace todosV2Prefs: ClientTodosV2AttentionPrefs = defaultClientTodosV2Prefs();
  @Trace labsSeen: string[] | null = null;
  @Trace todosV2Saving: boolean = false;
  @Trace todosV2Error: string = '';
  @Trace timelineHighlights: boolean = false;
  @Trace timelineHighlightsSupported: boolean = false;
  @Trace dictationTranscriptionMode: string = '';
  @Trace dictationTranscriptionExtension: string = '';
  @Trace dictationTranscriptionReady: boolean = false;
  @Trace timelineHighlightsSaving: boolean = false;
  @Trace timelineHighlightsConflict: boolean = false;
  @Trace timelineHighlightsError: string = '';
  @Trace timelineHighlightsRevision: number = 0;
  timelineHighlightsEventConversation: string = '';
  @Trace collaborationRolesEnabled: boolean = false;
  @Trace collaborationRolesSupported: boolean = false;
  @Trace collaborationRolesSaving: boolean = false;
  @Trace collaborationRolesConflict: boolean = false;
  @Trace collaborationRolesError: string = '';
  @Trace collaborationRoleCatalog: CollaborationRoleCatalog | null = null;
  @Trace mainBackgroundToNotificationsSupported: boolean = false;
  @Trace mainBackgroundToNotifications: boolean = false;
  @Trace mainBackgroundToNotificationsRev: number = 0;
  @Trace backgroundSeenRev: number = 0;
  @Trace pendingSignalsRev: number = 0;
  private rawPendingInteractions: Record<string, Object>[] = [];
  private rawPendingInteractionsLoaded: boolean = false;
  private openPlanIdsByConversation: Map<string, Set<string>> = new Map();
  private planAuthoritySeq: number = 0;
  private planWriteOrder: number = 0;
  private wsPlanAuthorityByKey: Map<string, PlanAuthorityEntry> = new Map();
  private publishedPendingSignalsKey: string = '';
  private mainBackgroundOwnerManager: string = '';
  private readonly backgroundSeenStore: BackgroundSeenStore = new BackgroundSeenStore();
  private readonly mainBackgroundByManager: Map<string, boolean> = new Map();
  private publishedMainBackgroundDetach: boolean = false;
  @Trace collaborationRoleLoading: boolean = false;
  @Trace collaborationRoleWriting: boolean = false;
  @Trace collaborationRoleError: string = '';
  private collaborationRolesEpoch: number = 0;
  private collaborationRolesSettingsSeen: number = 0;
  private collaborationRolesManagerId: string = '';
  private collaborationRoleRefreshPending: boolean = false;
  @Trace intelligentUIV1: boolean = false;
  @Trace intelligentUIV1Supported: boolean = false;
  @Trace intelligentUIV1Saving: boolean = false;
  @Trace intelligentUIV1Conflict: boolean = false;
  @Trace intelligentUIV1Error: string = '';
  @Trace visualAnswersDensity: VisualAnswersDensity = 'auto';
  @Trace visualAnswersDensitySupported: boolean = false;
  @Trace visualAnswersDensitySaving: boolean = false;
  @Trace visualAnswersDensityConflict: boolean = false;
  @Trace visualAnswersDensityError: string = '';
  @Trace assistantSettingsRevision: number = 0;
  private assistantLabsRevision: number = 0;
  private assistantSettingsReadRev: number = 0;
  @Trace countsViews: KeptHubCountsViews = {};
  @Trace countsRevision: number = 0;
  @Trace pushGradingEnabled: boolean | undefined = undefined;
  private cachedPushDeviceId: string = '';
  private countsViewsKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':counts-view-v1';
  }
  private activeHubKey(): string {
    return this.profile.hubId || this.profile.id;
  }
  private countsAuthority(): ClientModel {
    const parent = this.directoryParent;
    if (parent && parent.activeHubKey() === this.activeHubKey()) return parent;
    return this;
  }
  private countsRosterEntries(): CountsManagerRosterEntry[] {
    return this.managers.map((row: ResourceRow): CountsManagerRosterEntry =>
      countsRosterEntryFromData(row.id, row.data(), row.isInstallingManager())
    );
  }
  helloFeaturesList(includeNotify: boolean = !this.detached && this.alerts): string[] {
    const features = nativeNotifications.features(includeNotify).slice();
    const extra: string[] = [
      COUNTS_VIEW_FEATURE,
      CLIENT_CLOSEOUT_MARKDOWN_FEATURE,
      'sessions_side_fold',
      'assistant_model_pick',
      'launcher_switch',
      'engine_switch',
      'urgent_call_ring'
    ];
    if (this.viewerRole !== 'answer_only') {
      extra.push('assistant_aside', 'session_side');
    }
    if (this.viewerRole === 'full') extra.push(UI_PLACEMENTS_FEATURE);
    for (const f of extra) {
      if (!features.includes(f)) features.push(f);
    }
    return features;
  }
  private persistCountsViews(hub: string): void {
    if (!hub || this.demo || this.detached) return;
    const encoded = encodeStoredCountsViews(this.countsViews, hub);
    const key = this.countsViewsKey(hub);
    if (encoded) {
      this.local.put(key, encoded).catch(() => {});
    } else {
      this.local.remove(key).catch(() => {});
    }
  }
  private applyCountsRosterReconcile(hub: string): void {
    const target = this.countsAuthority();
    const activeHub = hub || target.activeHubKey();
    if (!activeHub) return;
    const features = target.features.length > 0 ? target.features : this.features;
    const roster = this !== target && this.managers.length > 0
      ? this.countsRosterEntries()
      : target.countsRosterEntries();
    const next = reconcileCountsViewsWithRoster(target.countsViews, activeHub, features, roster);
    if (next !== target.countsViews) {
      target.countsViews = next;
      target.countsRevision++;
      target.persistCountsViews(activeHub);
      target.notifyStatusHooks();
    }
  }
  async pushDeviceId(): Promise<string> {
    if (this.cachedPushDeviceId) return this.cachedPushDeviceId;
    let stored = '';
    try { stored = await this.local.get('device:push-device-id'); } catch (_) { stored = ''; }
    const clean = stored.trim();
    if (clean) {
      this.cachedPushDeviceId = clean;
      return clean;
    }
    const generated = 'harmony-' + util.generateRandomUUID();
    this.cachedPushDeviceId = generated;
    try { await this.local.put('device:push-device-id', generated); } catch (_) {}
    return generated;
  }
  async registerPushDevice(): Promise<boolean> {
    if (!this.connected && !this.demo) return false;
    const repo = this.repo();
    const generation = this.generation, scope = this.scope();
    const deviceId = await this.pushDeviceId();
    if (!this.owns(generation, scope)) return false;
    const locale = this.language === 'default' ? clientLocale(i18n.getSystemLanguage()) : this.language;
    const payload = buildDeviceRegisterPayload(deviceId, tr('phone') || 'HarmonyOS', locale);
    try {
      await repo.call(deviceRegisterPath(), 'POST', payload, '', () => this.owns(generation, scope));
      return true;
    } catch (_) {
      return false;
    }
  }
  openXiaoYiRoute(routeJson: string): void {
    if (!routeJson || routeJson.length > 16384) return;
    this.pendingXiaoYiRoute = routeJson;
  }
  receiveShareHandoff(envelope: ShareHandoffEnvelope | undefined): boolean {
    if (!envelope || !envelope.token || envelope.autoSend !== false) return false;
    if (this.consumedShareHandoffTokens.has(envelope.token)) return false;
    this.consumedShareHandoffTokens.add(envelope.token);
    if (this.consumedShareHandoffTokens.size > 64) {
      const oldest = Array.from(this.consumedShareHandoffTokens)[0];
      if (oldest !== undefined) this.consumedShareHandoffTokens.delete(oldest);
    }
    this.pendingShareHandoff = envelope;
    this.pendingShareHandoffRevision++;
    return true;
  }
  hasPendingShareHandoff(): boolean {
    return !!this.pendingShareHandoff;
  }
  consumePendingShareHandoff(): ShareHandoffEnvelope | undefined {
    const current = this.pendingShareHandoff;
    this.pendingShareHandoff = undefined;
    return current;
  }
  setPendingShareDraft(profileScope: string, machineId: string, sessionId: string, draft: string, managerId?: string): void {
    if (!draft) {
      this.pendingShareDraft = undefined;
      return;
    }
    const resolvedManager = managerId !== undefined ? managerId : (this.demo ? '' : this.profile.manager);
    this.pendingShareDraft = new PendingContinuationDraft(profileScope, machineId, sessionId, draft, resolvedManager);
  }
  clearPendingShareDraft(): void {
    this.pendingShareDraft = undefined;
  }
  hasPendingShareDraft(): boolean {
    return !!this.pendingShareDraft;
  }
  consumePendingShareDraftNow(): boolean {
    const pending = this.pendingShareDraft;
    if (!pending) return false;
    const currentScope = this.demo ? 'demo' : this.profile.id;
    const currentManager = this.demo ? '' : this.profile.manager;
    const rowSid = this.selected.session || this.selected.id;
    if (this.draftLoading || !matchesPendingShareDraft(
      pending, currentScope, currentManager, this.selected.kind, this.selected.machine, this.selected.id, rowSid, this.mainId
    )) {
      return false;
    }
    this.pendingShareDraft = undefined;
    if (!pending.draft || utf8Bytes(pending.draft) > 100000) return false;
    const existing = this.draft.trim();
    this.draft = !existing ? pending.draft : existing.includes(pending.draft) ? this.draft : this.draft.trimEnd() + '\n\n' + pending.draft;
    this.draftRevision = util.generateRandomUUID();
    this.persistDraft().catch(() => {});
    return true;
  }
  setPendingShareTodo(envelope: ShareHandoffEnvelope | undefined, locationPrefix: string = ''): void {
    if (!envelope || envelope.mode !== 'todo' || envelope.autoSend !== false) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
      return;
    }
    this.pendingShareTodo = envelope;
    this.pendingShareTodoLocationPrefix = locationPrefix;
    this.pendingShareTodoRevision++;
  }
  hasPendingShareTodo(): boolean {
    return !!this.pendingShareTodo;
  }
  async prepareShareHandoffTarget(targetProfileId: string, targetManagerId: string = ''): Promise<boolean> {
    if (!targetProfileId || this.demo) return false;
    if (this.profile.id === targetProfileId && (!targetManagerId || this.profile.manager === targetManagerId)) return true;
    const saved = this.profiles.find((item: HubProfile) => item.id === targetProfileId);
    if (!saved || this.forgettingProfiles.has(saved.id) || this.cleanupProfiles.has(saved.id)) return false;
    const profile = new HubProfile(saved.id, saved.name, saved.baseUrl);
    profile.addresses = saved.addresses.slice();
    profile.manualAddressOrder = saved.manualAddressOrder;
    profile.viaAddresses = (saved.viaAddresses || []).slice();
    profile.hubId = saved.hubId;
    profile.pin = saved.pin;
    profile.manager = targetManagerId || saved.manager;
    await this.selectProfile(profile, this.profile.id === saved.id && this.profile.manager === profile.manager, true);
    return this.profile.id === targetProfileId && (!targetManagerId || this.profile.manager === targetManagerId);
  }
  async flushPendingShareTodo(): Promise<boolean> {
    if (this.flushingShareTodo || !this.pendingShareTodo) return false;
    if (!this.connected && !this.demo) return false;
    const todo = this.pendingShareTodo;
    if (todo.targetProfileId && !this.demo && this.profile.id !== todo.targetProfileId) return false;
    if (todo.targetManagerId && !this.demo && this.profile.manager !== todo.targetManagerId) return false;
    if (this.forgettingProfiles.has(this.profile.id)) return false;
    const prefix = this.pendingShareTodoLocationPrefix;
    this.pendingShareTodo = undefined;
    this.pendingShareTodoLocationPrefix = '';
    this.flushingShareTodo = true;
    try {
      const ok = await this.createTodoFromText(
        todo.todoTitle || todo.draftText,
        todo.title,
        todo.todoDueDate,
        todo.todoDueAt,
        todo.todoLocation,
        prefix
      );
      if (!ok && !this.connected && !this.demo && !this.pendingShareTodo && !this.forgettingProfiles.has(this.profile.id)) {
        this.pendingShareTodo = todo;
        this.pendingShareTodoLocationPrefix = prefix;
        this.pendingShareTodoRevision++;
      }
      return ok;
    } finally {
      this.flushingShareTodo = false;
    }
  }
  queueContinuation(raw: Object | string | undefined): void {
    const decoded = decodeContinuationState(raw);
    if (!decoded) return;
    this.pendingContinuation = JSON.stringify(decoded);
  }
  setPendingContinuationDraft(profileScope: string, machineId: string, sessionId: string, draft: string, managerId?: string): void {
    if (!draft) {
      this.pendingContinuationDraft = undefined;
      return;
    }
    const resolvedManager = managerId !== undefined ? managerId : (this.demo ? '' : this.profile.manager);
    this.pendingContinuationDraft = new PendingContinuationDraft(profileScope, machineId, sessionId, draft, resolvedManager);
  }
  clearPendingContinuationDraft(): void {
    this.pendingContinuationDraft = undefined;
  }
  private hubModulesKey(hubId: string): string {
    return 'xiaoyi:' + scopeKey({ groupId: hubId, managerId: '' }) + ':hub-modules';
  }
  private agentsDisplayKey(hubId: string): string {
    return 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':agents-display';
  }
  isRecordingModuleAllowed(): boolean {
    return isRecordingModuleAllowed(this.features, this.rememberedHubModules);
  }
  canPreviewDemoRecordings(): boolean {
    return this.demo;
  }
  mailModuleAllowed(): boolean {
    return this.demo || isHubModuleAllowed(MAIL_MODULE_FEATURE, this.features, this.rememberedHubModules);
  }
  larkModuleAllowed(): boolean {
    return this.demo || isHubModuleAllowed(LARK_MODULE_FEATURE, this.features, this.rememberedHubModules);
  }
  inboxPageVisible(): boolean {
    return this.demo || !parseHiddenHubPages(this.sidebarConfig).has('inbox');
  }
  todosPageVisible(): boolean {
    const hidden = parseHiddenHubPages(this.sidebarConfig);
    return this.demo || (!hidden.has('todos') && !hidden.has('todo'));
  }
  knowledgePageVisible(): boolean {
    return !isHubPageHidden('knowledge', this.sidebarConfig, this.demo);
  }
  /**
   * Whether this device has a registered Hub background push route (#16783, PushHealth).
   * Returns `true` for Demo mode or when Push Kit token registration succeeded on this device;
   * safely falls back to `false` on unsigned/emulator builds so LiveViews don't freeze stale.
   */
  @Trace pushRegistered: boolean = false;
  @Trace networkOnline: boolean = true;
  @Trace networkBearer: NetBearerKind | '' = '';
  setPushRouteRegistered(registered: boolean): void {
    this.pushRegistered = registered;
    for (const view of this.views.values()) view.setPushRouteRegistered(registered);
  }
  hasPushRoute(): boolean {
    return this.demo || hasRegisteredPushRoute(this.pushRegistered);
  }
  pushKitDiagnosticsSnapshot(): PushKitDiagnosticsSnapshot {
    return nativePushKit.diagnosticsSnapshot();
  }
  async inspectPushKitToken(): Promise<PushKitDiagnosticsSnapshot> {
    return await nativePushKit.inspectToken();
  }
  getPushKitTokenForCopy(): string {
    return nativePushKit.getTokenForCopy();
  }
  @Trace forgottenProfile: string = '';
  @Trace forgottenEpoch: number = 0;
  @Trace busy: boolean = false;
  @Trace error: string = '';
  @Trace diagnosticCode: string = '';
  @Trace connected: boolean = false;
  @Trace demo: boolean = false;
  @Trace profiles: HubProfile[] = [];
  @Trace private pairingRequired: boolean = false;
  @Trace private workspaceNames: Map<string, string> = new Map();
  @Trace profile: HubProfile = new HubProfile();
  @Trace activeUrl: string = '';
  @Trace activeRouteVia: boolean = false;
  @Trace managers: ResourceRow[] = [];
  @Trace rosterDefaultId: string = '';
  @Trace features: string[] = [];
  @Trace starredRevision: number = 0;
  @Trace assistantWatchesRevision: number = 0;
  @Trace assistantWatchesEventManager: string = '';
  @Trace private publishedImageLimits: Record<string, Object> = {};
  private helloHub: string = '';
  private helloScope: string = '';
  private helloGeneration: number = -1;
  private helloVersion: string = '';
  private helloFeatures: string[] = [];
  @Trace hubCompat: HubCompatState = 'ok';
  @Trace hubCompatNoticeDismissed: boolean = false;
  @Trace hubCompatDetail: string = '';
  private cachedDeviceId: string = '';
  @Trace section: number = 0;
  @Trace sessions: ResourceRow[] = [];
  @Trace sessionsReady: boolean = false;
  @Trace private attentionCards: AgentAttentionCard[] = [];
  @Trace private attentionOwner: string = '';
  private attentionReadRevision: number = 0;
  @Trace archives: SessionArchive = new SessionArchive();
  @Trace conversationTrays: Map<string, TraySyncSnapshot> = new Map();
  @Trace conversationTrayRevision: number = 0;
  private optimisticArchivedSessions: Map<string, OptimisticArchiveState> = new Map();
  private optimisticArchiveEpoch: number = 0;
  rosterMembershipRead?: RosterMembershipRead;
  @Trace conversations: ResourceRow[] = [];
  @Trace namingAgentKeys: string[] = [];
  @Trace machines: ResourceRow[] = [];
  @Trace directorySessions: ResourceRow[] = [];
  @Trace directoryMachines: ResourceRow[] = [];
  @Trace directoryLoading: boolean = false;
  @Trace directoryUnavailable: number = 0;
  @Trace directoryUnavailableHubs: ResourceRow[] = [];
  @Trace directoryReady: boolean = false;
  @Trace withdrawnNoticeId: string = '';
  @Trace withdrawnNoticeText: string = '';
  @Trace withdrawnRestoreImages: string[] = [];
  @Trace stoppingBackgroundKey: string = '';
  @Trace stopBackgroundErrorTarget: string = '';
  @Trace stopBackgroundErrorMessage: string = '';
  private readonly ownSends: OwnSendsBook = new OwnSendsBook();
  private ownSendsLoadedScope: string = '';
  private ownSendsLoadTask: Promise<void> | undefined;
  private withdrawnRestoreChain: Promise<void> | undefined;
  private liveStreamOwnerSeq: number = STREAM_OWNER_UNSET;
  private lastObservedEchoedUserSeq: number = -1;
  private pendingStreamTurnReset: boolean = false;
  @Trace localOutboxRevision: number = 0;
  private settlingWithdrawnQueued: Set<string> = new Set<string>();
  @Trace memoryPressureTier: MemoryPressureTier = 'normal';
  @Trace memoryTrimGeneration: number = 0;
  private lastMemoryTrimLevel: number = -1;
  private messageSideRequests: BoundedLruMap<string, SideRequestExtraction> = new BoundedLruMap<string, SideRequestExtraction>(MESSAGE_METADATA_CACHE_LIMIT);
  private messageCardReplies: BoundedLruMap<string, CardReplyParsed> = new BoundedLruMap<string, CardReplyParsed>(MESSAGE_METADATA_CACHE_LIMIT);
  private cachedHeldReceiptKind(targetKey: string): 'conversation' | 'session' {
    try {
      const parts = JSON.parse(targetKey) as Object;
      if (Array.isArray(parts) && (parts as Object[])[1] === 'conversation') return 'conversation';
    } catch (_) {}
    return 'session';
  }
  private reconcileHeldReceipts(owner: ClientModel, scope: string, kind: 'session' | 'conversation'): void {
    if (!owner.heldReceipts.length) return;
    owner.heldReceipts = owner.heldReceipts.filter((receipt: HeldActionReceipt) => {
      if (receipt.scope !== scope) return true;
      if (this.cachedHeldReceiptKind(receipt.target) !== kind) return true;
      if (receipt.pairing !== this.pairingRevision()) return false;
      const row = kind === 'conversation'
        ? this.conversations.find((item: ResourceRow): boolean => this.target(item) === receipt.target)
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
    });
  }
  private continuingNewChatTarget: string = '';
  private directoryTask: Promise<void> | undefined;
  private directoryOwner: string = '';
  private directoryParent: ClientModel | undefined;
  @Trace todos: ResourceRow[] = [];
  @Trace knowledge: ResourceRow[] = [];
  @Trace knowledgeKind: string = 'projects';
  @Trace inbox: ResourceRow[] = [];
  private inboxRead: PhoneListRead = new PhoneListRead();
  private todoRead: PhoneListRead = new PhoneListRead();
  @Trace selected: ResourceRow = new ResourceRow();
  @Trace messages: ChatMessage[] = [];
  @Trace cards: ResourceRow[] = [];
  @Trace decision: Decision | undefined;
  @Trace pendingDecisions: Decision[] = [];
  @Trace personaQuestions: Decision[] = [];
  private pendingDecisionTarget: string = '';
  @Trace private decisionReadyTarget: string = '';
  private decisionRefreshSequence: number = 0;
  @Trace draft: string = '';
  @Trace draftRevision: string = '';
  private localMessages: ChatOutboxEntry[] = [];
  private activeMessages: Set<string> = new Set();
  private sendAttempts: Map<string, ChatSendFeedback> = new Map();
  @Trace private sendFeedbackRevision: number = 0;
  private feedbackTimer: number = -1;
  private feedbackDeadline: number = 0;
  private renderedMessages: ChatMessage[] = [];
  private liveTranscriptText: string = '';
  private echoedMessages: Set<string> = new Set();
  @Trace private heldActions: string[] = [];
  @Trace private heldReceipts: HeldActionReceipt[] = [];
  private heldRevisions: Map<string, number> = new Map();
  private heldOwner(): ClientModel { return this.directoryParent ? this.directoryParent.heldOwner() : this; }
  private heldRevision(scope: string): number { return this.heldRevisions.get(scope) || 0; }
  private heldChanged(scope: string): void { this.heldRevisions.set(scope, this.heldRevision(scope) + 1); }
  @Trace draftLoading: boolean = false;
  @Trace sourceContext: string = '';
  @Trace reply: string = '';
  @Trace operationState: string = '';
  @Trace mainId: string = '';
  @Trace mainMachineId: string = '';
  /** Legacy assistant profile fold switch; the server omits it for the default folded behavior. */
  @Trace mainBackgroundFolded: boolean = true;
  /** Device form factor used to resolve form-scoped placement layers; updated by the conversation shell. */
  private backgroundFoldFormFactor: UIPlacementFormFactor = 'compact';
  /** Last effective fold value already pushed to the transcript; the first sync only seeds it. */
  private backgroundFoldApplied: boolean | undefined = undefined;
  private launchDisplayModels: Map<string, string> = new Map();
  @Trace launchDisplayRevision: number = 0;
  @Trace sidebarConfig: string = '';
  @Trace private chatTotal: SidebarChatTotal | undefined = undefined;
  private chatTotalSequence: number = 0;
  private chatTotalApplied: number = 0;
  @Trace navigationSyncStatus: NavigationSyncStatus = 'unknown';
  @Trace navigationSaving: boolean = false;
  @Trace sidebarVisibilitySaving: boolean = false;
  @Trace sidebarVisibilityError: string = '';
  @Trace navigationError: string = '';
  @Trace startPageKey: string = '';
  private navEditSequence: number = 0;
  private navPendingUpload: boolean = false;
  private navPagesPendingUpload: boolean = false;
  private navStartPendingUpload: boolean = false;
  private navAuthoritativeConfig: string = '';
  @Trace todayTokens: number = 0;
  private todayTokensRefreshing: boolean = false;
  private todayTokensEpoch: number = 0;
  readonly questionReadsBook: QuestionReadsBook = new QuestionReadsBook();
  @Trace questionReadsRevision: number = 0;
  readonly archiveStore: IndexedArchiveStore = new IndexedArchiveStore();
  readonly localAiBridge: LocalAiBridge = new LocalAiBridge();
  confidentialVault: ConfidentialVault | undefined;
  @Trace offlineQueueItems: OfflineOutboxItem[] = [];
  @Trace offlineQueueOptIn: boolean = false;
  @Trace offlineQueueBusy: boolean = false;
  private offlineDrainRunning: boolean = false;
  @Trace delegatedRevision: number = 0;
  private delegatedAnswersList: DelegatedAnswer[] = [];
  private reansweredAnswers: Map<string, Record<string, string>> = new Map();

  delegatedForSelected(): DelegatedAnswer[] {
    if (!this.isChat()) return [];
    const machine = this.selected.machine;
    const session = this.selected.session || this.selected.id;
    const group = this.profile.id;
    const _rev = this.delegatedRevision;
    return this.delegatedAnswersList.filter((item: DelegatedAnswer) =>
      item.machineId === machine && item.sessionId === session && (!item.group || item.group === group)
    );
  }

  reansweredFor(uid: string): Record<string, string> | undefined {
    const _rev = this.delegatedRevision;
    return this.reansweredAnswers.get(uid);
  }

  dropDelegated(uid: string): void {
    const next = this.delegatedAnswersList.filter((item: DelegatedAnswer) => item.id !== uid);
    if (next.length !== this.delegatedAnswersList.length) {
      this.delegatedAnswersList = next;
      this.delegatedRevision++;
    }
  }

  private clearDelegatedState(): void {
    this.delegatedAnswersList = [];
    this.reansweredAnswers.clear();
    this.delegatedRevision++;
  }

  private keepDelegatedAnswer(decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>): void {
    if (decision.kind !== 'question' || answeredBy !== 'assistant') return;
    const group = this.profile.id;
    const uid = group ? group + '|' + decision.id : decision.id;
    if (this.delegatedAnswersList.some((item: DelegatedAnswer) => item.id === uid)) return;
    const raw = interactionRawData(decision);
    const questions: DelegatedQuestion[] = parseDelegatedQuestions(raw);
    const manager = Wire.text(raw, 'manager') || this.profile.manager;
    const entry: DelegatedAnswer = {
      id: uid,
      interactionId: decision.id,
      group,
      machineId: decision.machine,
      sessionId: decision.session,
      manager,
      questions,
      answers,
      reason,
      at: Date.now(),
      reanswerable: questions.length > 0,
      rawInteraction: raw
    };
    const next = this.delegatedAnswersList.concat([entry]);
    if (next.length > DELEGATED_KEPT_MAX) {
      next.splice(0, next.length - DELEGATED_KEPT_MAX);
    }
    this.delegatedAnswersList = next;
    this.delegatedRevision++;
  }

  noteReanswered(uidOrId: string, answers: Record<string, string>): void {
    const keys = Object.keys(answers);
    if (!uidOrId || keys.length === 0) return;
    const candidates: string[] = [uidOrId];
    if (this.profile.id && !uidOrId.includes('|')) {
      candidates.push(this.profile.id + '|' + uidOrId);
    }
    for (const targetUid of candidates) {
      const existing = this.reansweredAnswers.get(targetUid) || {};
      const merged: Record<string, string> = {};
      for (const k of Object.keys(existing)) merged[k] = existing[k];
      for (const k of keys) merged[k] = answers[k];
      this.reansweredAnswers.set(targetUid, merged);
    }
    this.delegatedRevision++;
  }

  canChangeDelegatedAnswer(answer: DelegatedAnswer): boolean {
    if (!this.connected && !this.demo) return false;
    const machine = answer.machineId;
    const sid = answer.sessionId;
    const row = this.cachedSessionByMachineSession(machine, sid) ||
      this.conversationBySessionCache.get(this.conversations, sid, machine);
    if (!row) {
      return this.isChat() && this.selected.machine === machine && (this.selected.session || this.selected.id) === sid && this.canCompose();
    }
    return this.capabilities(row).canSend;
  }

  async reanswerDelegated(answer: DelegatedAnswer, changedAnswers: Record<string, string>): Promise<string> {
    if (Object.keys(changedAnswers).length === 0) return tr('delegate_error_no_answer');
    if ((!this.connected && !this.demo) || !this.repository) return tr('delegate_error_offline');
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    try {
      await repo.reanswer(answer.interactionId, changedAnswers, answer.manager, (): boolean => this.owns(generation, scope));
      if (!this.owns(generation, scope)) return tr('delegate_error_offline');
      this.noteReanswered(answer.id, changedAnswers);
      return '';
    } catch (error) {
      if (error instanceof HttpFailure) {
        const key = reanswerErrorKey(error.status, error.code, error.userMessage);
        const translated = tr(key);
        return translated !== key ? translated : (error.userMessage || tr('delegate_error_failed'));
      }
      return tr('delegate_error_failed');
    }
  }

  private chatTotalOwner(): string {
    return JSON.stringify([this.generation, this.profile.id, this.profile.hubId, this.profile.manager || this.rosterDefaultId]);
  }

  allChatsTotal(): string {
    const total = this.chatTotal;
    return total && total.owner === this.chatTotalOwner() ? String(total.value) : '';
  }

  // Directory and settings reads overlap. A newer push wins even if it repeats the same number.
  private beginChatTotalRead(): (snapshot: Record<string, Object>) => void {
    const sequence = ++this.chatTotalSequence, owner = this.chatTotalOwner();
    const repo = this.repository, transport = repo?.transport;
    return (snapshot: Record<string, Object>): void => {
      if (owner === this.chatTotalOwner() && this.repository === repo && repo?.transport === transport &&
          sequence > this.chatTotalApplied) this.acceptChatTotal(snapshot, sequence, false);
    };
  }

  private acceptChatTotal(data: Record<string, Object>, sequence: number, pushed: boolean): void {
    const manager = Wire.text(data, 'manager');
    if (manager && manager !== (this.profile.manager || this.rosterDefaultId)) return;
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
    const payload = Wire.parse(this.sidebarConfig);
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
    if (this.sidebarConfig !== config) this.sidebarConfig = config;
    if (Wire.has(payload, 'start') && typeof payload['start'] === 'string') {
      this.startPageKey = payload['start'] as string;
    }
    // A scoped settings page can use a detached model. Publish its confirmed Hub preference to the visible drawer only for the same owner.
    const parent = this.directoryParent;
    if (confirmedEdit && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      const current = Wire.parse(parent.sidebarConfig);
      current['recent_task_chats'] = Wire.bool(assistant,'recent_task_chats');
      current['conversation_pins_supported'] = pins.supported;
      current['conversation_pins_orthogonal'] = pins.orthogonal;
      current['pinned_conversations'] = serializeConversationPins(pins.pins);
      parent.sidebarConfig = JSON.stringify(current);
    }
  }
  conversationPinsSupported(): boolean {
    return (this.demo && !!this.demoRepository) || conversationPinsSupported(Wire.parse(this.sidebarConfig));
  }
  conversationPinsOrthogonal(): boolean {
    return conversationPinsOrthogonal(Wire.parse(this.sidebarConfig));
  }
  pinnedConversationIds(): string[] {
    return pinnedConversationIds(Wire.parse(this.sidebarConfig));
  }
  applyNavigationConfig(data: Record<string, Object>, fromServer: boolean = true): void {
    const pending = fromServer && (this.navPendingUpload || this.navigationSaving);
    const existing = Wire.parse(this.sidebarConfig);
    const merged = mergeNavigationRecord(existing, data, pending);
    const next = JSON.stringify(merged);
    if (this.sidebarConfig !== next) this.sidebarConfig = next;
    const nextStart = typeof merged['start'] === 'string' ? (merged['start'] as string) : '';
    if (nextStart !== this.startPageKey) this.startPageKey = nextStart;
    if (fromServer && !pending) {
      this.navAuthoritativeConfig = next;
      if (this.navigationSyncStatus !== 'readOnly') {
        this.navigationSyncStatus = 'synced';
      }
      this.navigationError = '';
    }
  }
  sidebarPagesConfig(): SidebarPagesConfig {
    const parsed = Wire.parse(this.sidebarConfig);
    return readSidebarPages(parsed['pages']) || emptySidebarPagesConfig();
  }
  sidebarOmitted(): string[] {
    return readSidebarOmitted(Wire.parse(this.sidebarConfig)['sidebar_omitted']);
  }
  supportsSidebarVisibility(): boolean {
    return this.features.includes('navigation_sidebar_visibility_v1');
  }
  canEditSidebarVisibility(): boolean {
    return this.supportsSidebarVisibility() && this.connected && !this.demo && this.viewerRole === 'full' &&
      !this.navigationSaving && !this.sidebarVisibilitySaving && this.navigationSyncStatus !== 'readOnly';
  }
  async setSidebarOmitted(key: string, omitted: boolean): Promise<boolean> {
    const page = sharedSidebarPageKey(key);
    const repo = this.repository;
    if (!repo || !this.canEditSidebarVisibility() || !page || page === 'settings' || !isValidNavigationPageKey(page)) return false;
    const previous = this.sidebarOmitted();
    if (previous.includes(page) === omitted) return false;
    const generation = this.generation, scope = this.scope();
    const current = (): boolean => this.owns(generation, scope) && this.repository === repo;
    this.sidebarVisibilitySaving = true;
    this.sidebarVisibilityError = '';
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
      if (unchanged(this)) this.applyNavigationConfig(change);
      const parent = this.directoryParent;
      if (parent && parent.scope() === scope && parent.profile.hubId === this.profile.hubId && unchanged(parent)) {
        parent.applyNavigationConfig(change);
      }
      return true;
    } catch (error) {
      if (!current()) return false;
      if (error instanceof HttpFailure && error.status === 403) this.navigationSyncStatus = 'readOnly';
      this.sidebarVisibilityError = this.navigationSyncStatus === 'readOnly' ? 'navigation_read_only' : 'conversation_layout_unconfirmed';
      return false;
    } finally {
      if (current()) {
        this.navEditSequence++;
        this.sidebarVisibilitySaving = false;
      }
    }
  }
  arrangedSidebarSpaces(available: string[]): string[] {
    const config = Wire.parse(this.sidebarConfig);
    return arrangeHarmonyNavigationPages(available, readSidebarPages(config['pages']),
      parseHiddenHubPages(this.sidebarConfig), readSidebarOmitted(config['sidebar_omitted'])).shownSpaces;
  }
  isDirectoryChildOf(parent: ClientModel): boolean {
    return this.directoryParent === parent;
  }
  async saveNavigationPatch(options: NavigationPatchOptions): Promise<boolean> {
    if (this.sidebarVisibilitySaving) return false;
    const seq = ++this.navEditSequence;
    const nextPages = options.resetPages ? emptySidebarPagesConfig() : options.pages;
    let payload: Record<string, Object>;
    try {
      payload = buildNavigationPutPayload({
        pages: nextPages,
        start: options.start
      }, Wire.parse(this.sidebarConfig), this.supportsSidebarVisibility());
    } catch (error) {
      this.navigationError = error instanceof Error ? error.message : 'failed';
      return false;
    }
    const previousConfig = this.sidebarConfig;
    const previousStart = this.startPageKey;
    this.applyNavigationConfig(payload, false);
    this.navigationError = '';

    if (this.demo) {
      this.navigationSyncStatus = 'localOnly';
      this.navPendingUpload = false;
      this.navPagesPendingUpload = false;
      this.navStartPendingUpload = false;
      this.publishNavigationToParent();
      return true;
    }
    if (!this.connected || !this.repository) {
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      this.navigationSyncStatus = 'error';
      this.publishNavigationToParent();
      return false;
    }
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    this.navigationSaving = true;
    try {
      const response = await repo.call('/api/v1/navigation', 'PUT', payload);
      if (!this.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      this.navPendingUpload = false;
      this.navPagesPendingUpload = false;
      this.navStartPendingUpload = false;
      this.navigationSaving = false;
      this.applyNavigationConfig(response, true);
      this.publishNavigationToParent();
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || seq !== this.navEditSequence) return false;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.navigationSyncStatus = 'localOnly';
        this.navigationError = '';
        this.publishNavigationToParent();
        return true;
      }
      if (error instanceof HttpFailure && error.status === 403) {
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.navigationSyncStatus = 'readOnly';
        this.navigationError = 'navigation_read_only';
        if (this.navAuthoritativeConfig) {
          this.sidebarConfig = this.navAuthoritativeConfig;
          const authParsed = Wire.parse(this.navAuthoritativeConfig);
          this.startPageKey = typeof authParsed['start'] === 'string' ? (authParsed['start'] as string) : '';
        } else {
          this.sidebarConfig = previousConfig;
          this.startPageKey = previousStart;
        }
        this.publishNavigationToParent();
        return false;
      }
      this.navPendingUpload = true;
      if (nextPages !== undefined) this.navPagesPendingUpload = true;
      if (options.start !== undefined) this.navStartPendingUpload = true;
      this.navigationSyncStatus = 'error';
      this.navigationError = error instanceof Error && error.message ? error.message : 'failed';
      return false;
    } finally {
      if (this.owns(generation, scope) && seq === this.navEditSequence) {
        this.navigationSaving = false;
      }
    }
  }
  private publishNavigationToParent(): void {
    const parent = this.directoryParent;
    if (parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.sidebarConfig = this.sidebarConfig;
      parent.startPageKey = this.startPageKey;
      parent.navigationSyncStatus = this.navigationSyncStatus;
      parent.navAuthoritativeConfig = this.navAuthoritativeConfig;
    }
  }
  private preferenceTask: Promise<void> = Promise.resolve();
  private async changePreferences(action: () => Promise<void>): Promise<void> { const task = this.preferenceTask.then(action, action); this.preferenceTask = task.catch(() => {}); await task; }
  @Trace language: string = 'default';
  @Trace languageChanging: boolean = false;
  @Trace appearance: number = 0;
  @Trace style: string = 'system';
  @Trace alerts: boolean = true;
  @Trace terminalText: string = '';
  @Trace terminalControl: boolean = false;
  @Trace resourceRows: ResourceRow[] = [];
  private activeResourceListKind: string = '';
  private committedResourceListKind: string = '';
  private committedResourceFiltered: boolean = false;
  private committedKnowledgeKind: string = '';
  private committedKnowledgeSearchQuery: string | undefined = undefined;
  private committedResourceEpoch: number = 0;
  private committedFilteredRefreshSeq: number = 0;
  private committedFilteredRefreshInFlight: number = 0;
  private committedFilteredRefreshCommittedSeq: number = 0;
  private committedFilteredRefreshPendingSeq: number = 0;
  private filteredSearchPendingSeq: number = 0;
  private filteredSearchPendingKind: string = '';
  private filteredSearchPendingQuery: string = '';
  private committedFilteredRecoveryAfterSeq: number = -1;
  private committedFilteredRecoveryAfterRefreshSeq: number = -1;
  private committedFilteredRecoveryEpoch: number = -1;
  private committedFilteredRecoveryFiltered: boolean = false;
  private committedFilteredRecoveryGen: number = 0;
  private committedFilteredRecoveryScope: string = '';
  private committedFilteredRecoveryTarget: string = '';
  private committedFilteredRecoveryKind: string = '';
  private committedFilteredRecoveryQuery: string | undefined = undefined;
  private resourceListSeq: number = 0;
  private resourceListBusy: boolean = false;
  private activeKnowledgeSearchQuery: string | undefined = undefined;
  private knowledgeCacheSeq: number = 0;
  private knowledgeMutationEpoch: number = 0;
  private knowledgeCacheInFlight: number = 0;
  private knowledgeCacheCommittedSeq: number = 0;
  private knowledgeCacheCommittedKind: string = '';
  private knowledgeCachePendingSeq: number = 0;
  private knowledgeCachePendingKind: string = '';
  private knowledgeCacheRecoveryAfterSeq: number = -1;
  private knowledgeCacheRecoveryEpoch: number = -1;
  private knowledgeRecoveryAttemptedKinds: Set<string> = new Set<string>();
  private knowledgeCacheRecoveryGen: number = 0;
  private knowledgeCacheRecoveryScope: string = '';
  private knowledgeCacheRecoveryTarget: string = '';
  private knowledgeCacheRecoveryKind: string = '';
  private selectedRefreshSeq: number = 0;
  @Trace detail: string = '';
  @Trace hasMoreMessages: boolean = false;
  private deviceEvent: ((payload: string) => void) | undefined;
  private callEvent: ((type: string, data: Record<string, Object>) => void) | undefined;
  private eventListeners: Set<(payload: string, type: string) => void> = new Set();
  observeEvents(listener: (payload: string, type: string) => void): () => void { this.eventListeners.add(listener); return (): void => { this.eventListeners.delete(listener); }; }
  setDeviceEvents(handler: ((payload: string) => void) | undefined): void { this.deviceEvent = handler; }
  setCallEvents(handler: ((type: string, data: Record<string, Object>) => void) | undefined): void { this.callEvent = handler; }
  private workspace: SessionWorkspace | undefined;
  setWorkspace(workspace: SessionWorkspace | undefined): void { if (this.workspace && this.workspace !== workspace) this.workspace.hide(); this.workspace = workspace; }
  selectWorkspaceTab(index: number): void { this.workspace?.selectTab(index); }
  @Trace transcriptHistoryReady: boolean = false;
  @Trace itemsPageError: string = '';
  @Trace itemsPageErrorKind: ItemsErrorKind | '' = '';
  @Trace itemsPageErrorDetail: string = '';
  @Trace itemsAnchored: boolean = false;
  @Trace itemsPartial: boolean = false;
  @Trace itemsRetrying: boolean = false;
  @Trace itemsAutoRetryPending: boolean = false;
  @Trace tailBranches: TailBranchSummary[] = [];
  @Trace viewerRole: ViewerRole = 'full';
  private revisionHistory: string = '';
  private publishedBranchSource?: readonly TailBranchSummary[];
  @Trace chatHistoryLoading: boolean = false;
  private transcript: TranscriptModel | undefined;
  private transcriptKey: string = '';
  private revisionItems: TranscriptItem[] = [];
  private publishedSource?: readonly TranscriptItem[];
  private messageProjectionScope: string = '';
  private exchangeProjection?: TranscriptProjectionMemory;
  private projectedMessages?: WeakMap<TranscriptDisplayRow, ChatMessage>;
  private publishedRunning: boolean = false;
  private publishedCollaborationRoles: boolean = false;
  private revisionItemsVersion: number = 0;
  get transcriptVersion(): number { return this.revisionItemsVersion; }
  private expandedAttachments: BoundedLruMap<string, ExpandedAttachmentList> = new BoundedLruMap<string, ExpandedAttachmentList>(EXPANDED_ATTACHMENTS_CACHE_LIMIT);
  private planReplay: ConversationPlanReplay | undefined;
  private planFromStart: boolean = true;
  executionPlan(report?: JsonObject): ConversationPlan | undefined {
    if (!this.planReplay) {
      this.planReplay = new ConversationPlanReplay();
      this.planReplay.accept(this.revisionItems);
    }
    return this.planReplay.view(report, this.planFromStart);
  }
  async readPlanDetails(plan: ConversationPlan, stillOpen: () => boolean): Promise<ConversationPlan | undefined> {
    const transcript = this.transcript, target = this.target();
    if (!transcript || !this.connected) throw new Error('offline');
    return transcript.readPlanDetails(plan, () => stillOpen() && this.transcript === transcript && this.target() === target);
  }
  transcriptItems(): readonly TranscriptItem[] { return this.revisionItems.slice(); }
  transcriptHistory(): string { return this.revisionHistory; }
  hasLocalSendInFlight(): boolean { return this.operationState === 'pending' || this.activeMessages.size > 0; }
  hasCompactionInFlight(): boolean { return this.transcript?.liveCompacting === true; }
  revisionSessionRow(row: ResourceRow = this.selected): ResourceRow { return this.sessionRow(row); }
  revisionConversationRow(row: ResourceRow = this.selected): ResourceRow | undefined {
    return this.conversationBySessionCache.get(this.conversations, row.session || row.id, row.machine);
  }

  private activityOwner: string = '';
  private activityRounds: readonly BackgroundRound[] = [];
  private readonly conversationByIdCache: ConversationRowIndex = new ConversationRowIndex((row: ResourceRow) => row.id);
  private readonly conversationBySessionCache: ConversationRowIndex = new ConversationRowIndex((row: ResourceRow) => row.session || row.id);
  private sessionByTargetCache: SnapshotIndexCache<ResourceRow> = new SnapshotIndexCache<ResourceRow>();
  private sessionByTargetScope: string = '';
  private readonly sessionByMachineSessionCache: SnapshotIndexCache<ResourceRow> = new SnapshotIndexCache<ResourceRow>();

  private cachedSessionByTarget(targetKey: string): ResourceRow | undefined {
    const scope = this.scope();
    if (scope !== this.sessionByTargetScope) {
      this.sessionByTargetScope = scope;
      this.sessionByTargetCache = new SnapshotIndexCache<ResourceRow>();
    }
    return this.sessionByTargetCache.get(this.sessions, targetKey, (item: ResourceRow): string => this.target(item));
  }

  private cachedSessionByMachineSession(machine: string, sid: string): ResourceRow | undefined {
    return this.sessionByMachineSessionCache.get(this.sessions, machineSessionCacheKey(machine, sid),
      (item: ResourceRow): string => machineSessionCacheKey(item.machine, item.session || item.id));
  }

  mainActivityRow(): ResourceRow | undefined {
    if (!this.mainId) return undefined;
    const hit = this.conversationByIdCache.get(this.conversations, this.mainId, this.mainMachineId);
    if (!hit || this.isMainActivityRow(hit)) return hit;
    return this.conversations.find((row: ResourceRow): boolean => this.isMainActivityRow(row));
  }

  private isMainActivityRow(row: ResourceRow): boolean {
    return row.kind === 'conversation' && !!this.mainId && row.id === this.mainId &&
      (!this.mainMachineId || row.machine === this.mainMachineId) && (!row.group || row.group === this.profile.id) &&
      (!row.manager || row.manager === this.profile.manager);
  }

  readActivityTranscript(row: ResourceRow, publish: (items: readonly TranscriptItem[], more: boolean, ready: boolean) => void,
    failure: (error: Error) => void): TranscriptModel | undefined {
    const main = this.mainActivityRow();
    if (!main || this.target(main) !== this.target(row)) throw new Error('request_updated');
    if (this.demo && this.demoRepository) {
      publish(this.demoRepository.historyItems(row) as Object as TranscriptItem[], false, true);
      return undefined;
    }
    return new TranscriptModel(row, this.repo(), this.local, this.target(row), publish, failure, undefined, undefined, false,
      { backgroundFold: this.backgroundFoldEnabled() });
  }

  feedInBackground(kind: string, at: number): boolean {
    return this.activityOwner === this.target() && !!activityFeedRound(this.activityRounds, kind, at);
  }
  private repository: HubRepository | undefined;
  private demoRepository: DemoRepository | undefined;
  private detached: boolean = false;
  isDetached(): boolean { return this.detached; }
  private retired: boolean = false;
  private views: Map<string, ClientModel> = new Map();
  private viewTasks: Map<string, Promise<ClientModel>> = new Map();
  private sideViews: Set<ClientModel> = new Set();
  @Trace sideLanding: SideLandingTarget | undefined = undefined;

  createSideOverlayModel(sideRow: ResourceRow): ClientModel {
    const view = new ClientModel();
    view.detached = true;
    view.local = this.local;
    view.vault = this.vault;
    view.context = this.context;
    view.demo = this.demo;
    view.demoRepository = this.demoRepository;
    view.repository = this.repository;
    view.ready = this.ready;
    view.foreground = this.foreground;
    view.appearance = this.appearance;
    view.style = this.style;
    view.language = this.language;
    view.alerts = false;
    view.profile = this.profile;
    view.profiles = this.profiles.slice();
    view.features = this.features.slice();
    view.viewerRole = this.viewerRole;
    view.connected = this.connected;
    view.mainId = this.mainId;
    view.mainMachineId = this.mainMachineId;
    view.sidebarConfig = this.sidebarConfig;
    view.sessions = this.sessions;
    view.conversations = this.conversations;
    view.machines = this.machines;
    view.todos = this.todos;
    view.sessionsReady = this.sessionsReady;
    view.directoryReady = this.directoryReady;
    view.directoryParent = this;
    this.sideViews.add(view);
    view.acceptCollaborationRolesFlag(this.collaborationRolesSupported ? this.collaborationRolesEnabled : null,
      this.collaborationRolesManagerId);
    void view.select(sideRow, true);
    return view;
  }

  releaseSideOverlayModel(sideModel: ClientModel): void {
    this.sideViews.delete(sideModel);
    sideModel.hideConversation();
    sideModel.retired = true;
  }

  private syncSideViews(): void {
    this.sideViews.forEach((view: ClientModel) => {
      if (view.retired) return;
      view.connected = this.connected;
      view.features = this.features.slice();
      view.viewerRole = this.viewerRole;
      view.sessions = this.sessions;
      view.conversations = this.conversations;
      view.machines = this.machines;
      view.todos = this.todos;
      view.sidebarConfig = this.sidebarConfig;
      const sel = view.selected;
      if (sel.kind === 'session') {
        const latest = this.cachedSessionByTarget(this.target(sel));
        if (latest && !sel.matches(latest)) view.selected = latest;
      } else if (sel.kind === 'conversation') {
        const latest = this.conversationByIdCache.get(this.conversations, sel.id, sel.machine);
        if (latest && !sel.matches(latest)) view.selected = latest;
      }
      if (view.demo && view.isChat() && view.chatVisible) {
        void view.loadChat(view.selected);
      } else if (view.isChat() && view.selected.kind === 'session' && (view.connected || view.demo)) {
        view.refreshDecisions().catch(() => {});
      }
    });
  }

  // A detail context retains its paired Hub and manager without changing the workspace selection.
  async viewFor(row: ResourceRow, allowCachedSession: boolean = false): Promise<ClientModel> {
    const group = row.group || this.profile.id;
    if (group === this.profile.id && (!row.manager || row.manager === this.profile.manager)) return this;
    if (this.retired || !this.profile.id || this.demo || this.forgettingProfiles.has(group) || this.cleanupProfiles.has(group)) throw new Error('request_updated');
    const source = group === this.profile.id ? this.profile : this.profiles.find((profile: HubProfile) => profile.id === group);
    if (!source) throw new Error('request_updated');
    const manager = row.manager || source.manager, key = JSON.stringify([group, manager]), existing = this.views.get(key);
    const cached = allowCachedSession && row.kind === 'session' && row.state === 'offline' &&
      existing?.profile.id === group && existing.profile.manager === manager;
    if (existing && !existing.retired && (existing.connected || cached)) return existing;
    const taskKey = JSON.stringify([this.generation, key]), pending = this.viewTasks.get(taskKey); if (pending) return pending;
    const generation = this.generation, scope = this.scope();
    const task = this.connectView(manager, key, generation, scope, source);
    this.viewTasks.set(taskKey, task);
    try { return await task; } finally { if (this.viewTasks.get(taskKey) === task) this.viewTasks.delete(taskKey); }
  }
  private async connectView(manager: string, key: string, generation: number, scope: string, source: HubProfile = this.profile): Promise<ClientModel> {
    let view = this.views.get(key);
    if (!view || view.retired) {
      view = new ClientModel(); view.detached = true; view.local = this.local; view.vault = this.vault; view.context = this.context;
      if (this.context) view.ssh.initialize(this.context);
      view.ready = this.ready; view.foreground = this.foreground; view.appearance = this.appearance; view.style = this.style; view.alerts = false;
      view.networkOnline = this.networkOnline; view.networkBearer = this.networkBearer;
      view.profiles = this.profiles.slice(); view.directoryParent = this; this.views.set(key, view);
    }
    const profile = new HubProfile(source.id, source.name, source.baseUrl);
    profile.addresses = source.addresses.slice(); profile.manualAddressOrder = source.manualAddressOrder; profile.viaAddresses = (source.viaAddresses || []).slice(); profile.hubId = source.hubId; profile.pin = source.pin; profile.manager = manager;
    await view.selectProfile(profile, true);
    this.publishDirectory();
    if (!this.owns(generation, scope) || this.forgettingProfiles.has(source.id) || view.retired || !view.connected) throw new Error(view.error || 'request_updated');
    return view;
  }
  directoryOwnerFor(row: ResourceRow): ClientModel | undefined {
    const group = row.group || this.profile.id;
    if (group === this.profile.id && row.manager === this.profile.manager) return this;
    return Array.from(this.views.values()).find((view: ClientModel) => !view.retired && view.profile.id === group && view.profile.manager === row.manager);
  }
  directoryOwners(): ClientModel[] { const owners: ClientModel[] = [this]; for (const owner of this.views.values()) if (!owner.retired && !this.forgettingProfiles.has(owner.profile.id)) owners.push(owner); return owners; }
  workspaceName(profile: HubProfile): string {
    return this.workspaceNames.get(profile.id) || profile.name || tr('hub');
  }
  workspaceStatus(profile: HubProfile): string {
    if (profile.id === this.profile.id) {
      if (this.pairingRequired) return 'workspace_pair_again';
      return this.connected ? 'online' : this.error ? 'offline' : 'workspace_disconnected';
    }
    const views = Array.from(this.views.values()).filter((view: ClientModel) => !view.retired && view.profile.id === profile.id);
    if (views.some((view: ClientModel) => view.connected)) return 'online';
    if (views.some((view: ClientModel) => view.pairingRequired)) return 'workspace_pair_again';
    return views.some((view: ClientModel) => !!view.error) ? 'offline' : 'workspace_disconnected';
  }
  groupName(row: ResourceRow): string {
    const profile = this.profiles.find((p: HubProfile) => p.id === (row.group || this.profile.id)) || this.profile;
    return (this.directoryParent || this).workspaceName(profile);
  }
  async renameWorkspace(profile: HubProfile, name: string): Promise<void> {
    if (!this.profiles.includes(profile) || this.forgettingProfiles.has(profile.id)) throw new Error('request_updated');
    const previous = this.workspaceNames.get(profile.id);
    const alias = name.trim();
    if (alias && alias !== profile.name) this.workspaceNames.set(profile.id, alias);
    else this.workspaceNames.delete(profile.id);
    try { await this.saveProfiles(); }
    catch (error) {
      if (this.profiles.includes(profile) && this.workspaceName(profile) === (alias || profile.name)) {
        if (previous) this.workspaceNames.set(profile.id, previous);
        else this.workspaceNames.delete(profile.id);
      }
      throw error as Error;
    }
  }
  async refreshDirectory(): Promise<void> {
    if (this.detached || this.demo) { this.publishDirectory(); return; }
    const generation = this.generation, scope = this.scope(), owner = JSON.stringify([generation, scope]);
    if (this.directoryTask && this.directoryOwner === owner) return this.directoryTask;
    const task = this.loadDirectory(generation, scope); this.directoryTask = task; this.directoryOwner = owner;
    try { await task; } finally { if (this.directoryTask === task) this.directoryTask = undefined; }
  }
  private async loadDirectory(generation: number, scope: string): Promise<void> {
    this.directoryLoading = true; let unavailable = 0;
    const failedHubs: ResourceRow[] = [];
    const seenFailedProfileIds = new Set<string>();
    const noteUnavailable = (profile: HubProfile): void => {
      unavailable++;
      if (!seenFailedProfileIds.has(profile.id)) {
        seenFailedProfileIds.add(profile.id);
        const errRow = new ResourceRow();
        errRow.id = profile.id;
        errRow.title = this.workspaceName(profile);
        errRow.detail = 'directory_partly_unavailable';
        failedHubs.push(errRow);
      }
    };
    const profiles = this.profiles.slice();
    try {
      for (const profile of profiles) {
        if (!this.owns(generation, scope)) return;
        if (this.forgettingProfiles.has(profile.id)) continue;
        const target = new ResourceRow(); target.group = profile.id; target.manager = profile.manager;
        let view: ClientModel;
        try { view = await this.viewFor(target); if (view.connected) await view.refresh(); else noteUnavailable(profile); }
        catch (_) { noteUnavailable(profile); continue; }
        if (!this.owns(generation, scope)) return;
        const managers = view.managers.slice();
        for (const manager of managers) {
          if (!this.owns(generation, scope)) return;
          if (manager.id === view.profile.manager) continue;
          const scoped = new ResourceRow(); scoped.group = profile.id; scoped.manager = manager.id;
          try { const child = await this.viewFor(scoped); if (child.connected) await child.refresh(); else noteUnavailable(profile); } catch (_) { noteUnavailable(profile); }
        }
      }
    } finally {
      if (this.owns(generation, scope)) { this.directoryLoading = false; this.directoryUnavailable = unavailable; this.directoryUnavailableHubs = failedHubs; this.directoryReady = true; this.publishDirectory(); }
    }
  }
  private directoryCopies = new WeakMap<ResourceRow, DirectoryCopy>();
  private directoryRow(row: ResourceRow, view: ClientModel): DirectoryCopy {
    const group = view.profile.id, state = view.connected ? row.state : 'offline';
    const prior = this.directoryCopies.get(row);
    if (prior && prior.row.matches(row, group, state)) return prior;
    const copy = row.copy(group, state);
    const entry: DirectoryCopy = { row: copy, key: copy.key(), assistant: row.kind === 'session' && Wire.bool(row.data(), 'assistant') };
    this.directoryCopies.set(row, entry);
    return entry;
  }
  private publishDirectory(): void {
    if (this.directoryParent) { this.directoryParent.publishDirectory(); return; }
    const sessions = new Map<string, ResourceRow>(), machines = new Map<string, ResourceRow>();
    const profiles = new Set<string>(this.profiles.map((profile: HubProfile) => profile.id));
    if (this.demo) profiles.add(this.profile.id);
    const views: ClientModel[] = [this]; for (const view of this.views.values()) views.push(view);
    for (const view of views) {
      if (view.retired || !profiles.has(view.profile.id) || this.forgettingProfiles.has(view.profile.id)) continue;
      for (const row of view.sessions) { if (Wire.bool(row.data(), 'deleted')) continue; const entry = this.directoryRow(row, view); if (!entry.assistant) sessions.set(entry.key, entry.row); }
      for (const row of view.machines) { const entry = this.directoryRow(row, view); machines.set(entry.key, entry.row); }
    }
    this.directorySessions = ResourceRow.reconcile(this.directorySessions, Array.from(sessions.values()));
    this.directoryMachines = ResourceRow.reconcile(this.directoryMachines, Array.from(machines.values()));
  }
  private retireViews(id: string = ''): void {
    for (const key of this.views.keys()) {
      const view = this.views.get(key); if (!view || id && view.profile.id !== id) continue;
      view.retired = true; view.generation++; view.selectionGeneration++;
      view.background().catch(() => {}); this.views.delete(key);
    }
    this.viewTasks.clear();
  }
  private refreshTask: Promise<void> | undefined;
  private refreshOwner: string = '';
  private vault: CredentialVault | undefined;
  private local: LocalStore = new LocalStore();
  private readonly offlineOutbox: OfflineOutboxQueue = new OfflineOutboxQueue(this.local);
  private context: common.UIAbilityContext | undefined;
  widgetMeetings: Object[] = [];
  widgetMeetingsScope: string = '';
  private widgetMeetingsEpoch: number = 0;
  currentWidgetOwnerScope(): string {
    return `${this.profile?.id || ''}\0${this.profile?.manager || ''}\0${this.demo ? '1' : '0'}`;
  }
  currentWidgetMeetingEpoch(): number {
    return this.widgetMeetingsEpoch;
  }
  private resetWidgetMeetings(): void {
    this.widgetMeetings = [];
    this.widgetMeetingsScope = '';
    this.widgetMeetingsEpoch++;
  }
  updateWidgetMeetings(meetings: readonly Object[], sourceScope: string, sourceEpoch: number): void {
    if (this.detached || !this.profile?.id) return;
    const currentScope = this.currentWidgetOwnerScope();
    if (sourceScope !== currentScope || sourceEpoch !== this.widgetMeetingsEpoch) return;
    this.widgetMeetings = meetings.slice();
    this.widgetMeetingsScope = currentScope;
    if (this.context) {
      scheduleWidgetSnapshotSync(this.context, this);
    }
  }
  private generation: number = 0;
  private selectionGeneration: number = 0;
  private newConversationSelection: number = -1;
  private startLockLeases: Map<string, number> = new Map();
  private nextStartLockToken: number = 1;
  readonly startGate: StartGateLock = {
    tryAcquire: (scopeKey: string, _kind: 'typed' | 'call'): number => {
      const key = scopeKey.trim() || 'default';
      if (this.startLockLeases.has(key)) return 0;
      const token = this.nextStartLockToken++;
      this.startLockLeases.set(key, token);
      return token;
    },
    release: (scopeKey: string, token: number): void => {
      const key = scopeKey.trim() || 'default';
      if (this.startLockLeases.get(key) === token) {
        this.startLockLeases.delete(key);
      }
    },
    isLocked: (scopeKey: string): boolean => {
      const key = scopeKey.trim() || 'default';
      return this.startLockLeases.has(key);
    }
  };
  @Trace unresolvedWrites: MutationRecord[] = [];

  private forgettingProfiles: Set<string> = new Set();
  private cleanupProfiles: Map<string, string> = new Map();
  @Trace pendingCleanupCount: number = 0;
  private async saveCleanup(): Promise<void> {
    await this.changePreferences(async (): Promise<void> => {
      await this.local.put('hub-cleanup', JSON.stringify(Array.from(this.cleanupProfiles.entries())));
    });
    this.pendingCleanupCount = this.cleanupProfiles.size;
  }
  private async restoreCleanup(): Promise<void> {
    const pendingCleanup = await this.local.get('hub-cleanup');
    if (pendingCleanup) {
      if (pendingCleanup.length > 65536) throw new Error('cleanup_incomplete');
      const pending = JSON.parse(pendingCleanup) as string[][];
      if (!Array.isArray(pending) || pending.length > 128) throw new Error('cleanup_incomplete');
      for (const pair of pending) {
        if (!Array.isArray(pair) || pair.length !== 2 || pair.some((value: string): boolean => typeof value !== 'string' || !value || value.length > 128 || /[\u0000-\u001f\u007f]/.test(value))) throw new Error('cleanup_incomplete');
        this.cleanupProfiles.set(pair[0], pair[1]);
      }
      this.pendingCleanupCount = this.cleanupProfiles.size;
    }
  }
  async retryCleanup(): Promise<void> {
    for (const id of Array.from(this.cleanupProfiles.keys())) { try { await this.forgetProfile(id); } catch (_) {} }
  }
  private pairingProfiles: Set<string> = new Set();
  private forgetEpochs: Map<string, number> = new Map();
  private credentialWrites: Map<string, Promise<void>> = new Map();
  private pendingNotification: Record<string, Object> | undefined;
  private notificationEpoch: number = 0;
  private async credentialChange(id: string, action: () => Promise<void>): Promise<void> {
    const previous = this.credentialWrites.get(id) || Promise.resolve();
    const work = previous.catch(() => {}).then(action), tail = work.catch(() => {});
    this.credentialWrites.set(id, tail);
    try { await work; } finally { if (this.credentialWrites.get(id) === tail) this.credentialWrites.delete(id); }
  }
  private feedTimer: number = -1;
  private queuedRefreshCanWait: boolean = false;
  private heldRefresh: boolean = false;
  private draftTimer: number = -1;
  private backgroundFlushers: Set<() => Promise<void>> = new Set();
  registerBackgroundFlush(flusher: () => Promise<void>): void { this.backgroundFlushers.add(flusher); }
  unregisterBackgroundFlush(flusher: () => Promise<void>): void { this.backgroundFlushers.delete(flusher); }
  private flushBackgroundCallbacks(): Promise<void> {
    if (!this.backgroundFlushers.size) return Promise.resolve();
    const flushes = Array.from(this.backgroundFlushers.values()).map((flusher: () => Promise<void>): Promise<void> => flusher().catch(() => {}));
    return Promise.all(flushes).then(() => undefined);
  }
  private foreground: boolean = true;
  private reconnectTimer: number = -1;
  private reconnectAttempt: number = 0;
  private reconnectPaused: boolean = false;
  private centerRecheckTimer: number = -1;
  private centerRechecking: boolean = false;
  private routeCheckRevision: number = 0;
  private networkRouteRevision: number = 0;
  private routePreferences = new HubRoutePreferences();
  private routeProfileKey: string = '';
  private activeRouteProxied: boolean = false;
  private cancelPendingRoute: (() => void) | undefined;
  private syncedGeneration: number = -1;
  private savedSnapshotStamp: string = '';
  activeRouteUrl(): string { return this.activeUrl || this.profile.baseUrl; }
  isUsingViaRoute(): boolean { return this.activeRouteVia; }
  private clearCenterRecheckTimer(): void {
    if (this.centerRecheckTimer !== -1) {
      clearTimeout(this.centerRecheckTimer);
      this.centerRecheckTimer = -1;
    }
  }
  private stopCenterRecheck(): void {
    this.clearCenterRecheckTimer();
    this.routeCheckRevision++;
    this.routePreferences.resetRecheck();
  }
  private routeTransport(): HubRouteTransport {
    const bearer = this.networkBearer;
    return bearer === 'wifi' || bearer === 'cellular' || bearer === 'ethernet' ? bearer : 'other';
  }
  private routeCandidates(profile: HubProfile): MeshRouteCandidate[] {
    const via = profile.hubId ? profile.viaAddresses || [] : [];
    const alternate = profile.hubId && (profile.pin || via.length > 0) ? profile.addresses : [];
    return buildMeshRouteCandidates(profile.baseUrl, alternate, via, profile.pin, profile.manualAddressOrder);
  }
  private canRecheckRoutes(): boolean {
    return this.foreground && this.networkOnline && !this.demo && !this.retired && this.connected &&
      !this.activeRouteProxied && !!this.profile.hubId && !this.profile.manualAddressOrder &&
      ((!!this.profile.pin && this.profile.addresses.length > 0) || (this.profile.viaAddresses || []).length > 0) &&
      !(this.ssh.configuration?.enabled && this.ssh.configuration?.routePolicy === 'always');
  }
  private scheduleCenterRecheck(): void {
    this.clearCenterRecheckTimer();
    if (!this.canRecheckRoutes()) return;
    const generation = this.generation, scope = this.scope();
    this.centerRecheckTimer = setTimeout(() => {
      this.centerRecheckTimer = -1;
      if (this.owns(generation, scope)) {
        this.recheckPreferredRoute().catch(() => {});
      }
    }, CENTER_RECHECK_MS);
  }
  private hasInFlightRouteWrites(): boolean {
    return this.hasLocalSendInFlight() ||
      this.navigationSaving || this.sidebarVisibilitySaving ||
      this.unresolvedWrites.some((record: MutationRecord) => record.state === 'pending') ||
      Array.from(this.sideViews.values()).some((view: ClientModel): boolean => !view.retired && view.hasInFlightRouteWrites());
  }
  async recheckPreferredRoute(): Promise<boolean> {
    if (!this.canRecheckRoutes() || this.centerRechecking) return false;
    if (this.cleanupProfiles.has(this.profile.id) || this.pairingProfiles.size > 0 || this.hasInFlightRouteWrites()) {
      this.routePreferences.resetRecheck();
      this.scheduleCenterRecheck();
      return false;
    }
    const generation = this.generation, scope = this.scope(), targetProfile = this.profile;
    const revision = this.routeCheckRevision, transport = this.routeTransport();
    const active = canonicalUrlKey(this.activeRouteUrl());
    const current = (): boolean => this.owns(generation, scope) && this.canRecheckRoutes() &&
      this.routeCheckRevision === revision && this.profile === targetProfile;
    this.centerRechecking = true;
    let challenger: MeshRouteCandidate | undefined;
    try {
      const candidates = this.routeCandidates(targetProfile);
      if (candidates.length < 2 || !candidates.some((candidate: MeshRouteCandidate): boolean => canonicalUrlKey(candidate.url) === active)) return false;
      let access: HubAccess | undefined;
      const token = await this.vault?.get(targetProfile.id, (value: HubAccess | undefined): void => { access = value; });
      if (!current() || this.hasInFlightRouteWrites() || !token) return false;
      const attempts = await Pairing.measureRoutes(candidates, targetProfile.hubId, current, access);
      if (!current()) return false;
      if (this.hasInFlightRouteWrites()) { this.routePreferences.resetRecheck(); return false; }
      const key = this.routePreferences.recheck(transport, active, this.routeSamples(attempts));
      challenger = candidates.find((route: MeshRouteCandidate): boolean => canonicalUrlKey(route.url) === key);
      if (!challenger) return false;
      return await this.handoffRoute(challenger, token, access, transport, current);
    } catch (_) {
      if (current()) {
        if (challenger) this.routePreferences.defer(transport, canonicalUrlKey(challenger.url));
        this.routePreferences.resetRecheck();
      }
      return false;
    } finally {
      this.centerRechecking = false;
      if (current()) this.scheduleCenterRecheck();
    }
  }
  private handoffRoute(route: MeshRouteCandidate, token: string, access: HubAccess | undefined,
    transport: HubRouteTransport, current: () => boolean): Promise<boolean> {
    const repository = this.repository;
    if (!repository) return Promise.resolve(false);
    const profile = this.profile, scope = this.scope(), key = canonicalUrlKey(route.url);
    const generation = this.generation;
    let installed = false;
    const config = new EndpointConfig(route.url, profile.hubId, token, route.pin, profile.manager, [], undefined, access);
    const replacement = new HubTransport(config);
    // Publish the verified WebSocket itself, while the old route can still serve requests.
    return this.connectHubSocket(replacement, profile.hubId, (): boolean =>
      this.owns(generation, scope) && this.repository === repository && (!installed || repository.transport === replacement),
      (): boolean => {
        if (!current() || this.repository !== repository || this.cleanupProfiles.has(profile.id) ||
          this.pairingProfiles.size > 0 || this.hasInFlightRouteWrites()) {
          if (current()) this.routePreferences.resetRecheck();
          return false;
        }
        installed = true;
        repository.replaceTransport(replacement);
        this.clearPendingDecisions();
        this.releaseTerminal();
        this.transcript?.clearLive();
        this.activeUrl = route.url;
        this.activeRouteVia = route.isVia;
        this.routePreferences.prefer(transport, key);
        for (const view of this.sideViews) {
          if (!view.retired && view.repository === repository) {
            view.transcript?.clearLive();
            view.resumeSocketChat(true);
          }
        }
        return true;
      }, (_error: Error): void => {
        if (current()) this.routePreferences.defer(transport, key);
      });
  }
  private routeSamples(attempts: RouteMeasurement<PairingTarget>[]): Map<string, number> {
    const samples = new Map<string, number>();
    for (const attempt of attempts) {
      if (attempt.ok) samples.set(canonicalUrlKey(attempt.candidate.url), attempt.rttMs);
    }
    return samples;
  }
  private stopReconnect(): void { if (this.reconnectTimer !== -1) clearTimeout(this.reconnectTimer); this.reconnectTimer = -1; this.stopCenterRecheck(); }
  private scheduleReconnect(): void {
    if (this.error === 'cloudflare_access_required' || this.error === 'cloudflare_access_rejected') return;
    if (this.hubCompat === 'appTooOld') return;
    if (!this.foreground || this.demo || this.reconnectPaused || this.pairingRequired || !this.profile.id || this.cleanupProfiles.has(this.profile.id) || this.reconnectTimer !== -1 || this.pairingProfiles.size > 0) return;
    const generation = this.generation, scope = this.scope(), delay = Math.min(30000, 1000 * Math.pow(2, Math.min(5, this.reconnectAttempt++)));
    this.reconnectTimer = setTimeout(() => { this.reconnectTimer = -1;
      if (this.foreground && this.owns(generation, scope) && !this.connected) this.selectProfile(this.profile, true).catch((error: Error) => this.failure(error));
    }, delay);
  }
  /**
   * Reacts immediately to OS network reachability (`netAvailable` / `netCapabilitiesChange`) and
   * NetworkBoostKit handover transitions instead of waiting out 30s backoff or 120s SSH direct polls.
   */
  handleNetworkResilienceEvent(kind: string, online: boolean, shouldReconnect: boolean, shouldProbeDirect: boolean, bearer: NetBearerKind | '' = ''): void {
    const previousTransport = this.routeTransport();
    const wasOnline = this.networkOnline;
    this.networkOnline = online;
    if (bearer) this.networkBearer = bearer;
    const networkChanged = online !== wasOnline || previousTransport !== this.routeTransport() || kind === 'handover_complete';
    if (networkChanged) {
      this.networkRouteRevision++;
      this.stopCenterRecheck();
      if (this.connected || !online) this.closePendingRoute();
    }
    for (const view of this.views.values()) {
      view.handleNetworkResilienceEvent(kind, online, shouldReconnect, shouldProbeDirect, bearer);
    }
    if (!online) return;
    if (this.retired || !this.foreground || this.demo || !this.profile.id) return;
    if (shouldProbeDirect) {
      if (typeof this.ssh?.probeDirectNow === 'function') {
        this.ssh.probeDirectNow().catch(() => false);
      }
    }
    if ((shouldReconnect || networkChanged) && !this.reconnectPaused && !this.pairingRequired &&
      this.hubCompat !== 'appTooOld' &&
      this.error !== 'cloudflare_access_required' && this.error !== 'cloudflare_access_rejected' &&
      !this.cleanupProfiles.has(this.profile.id) && this.pairingProfiles.size === 0) {
      this.reconnectAttempt = 0;
      if (!this.connected) {
        this.stopReconnect();
        this.selectProfile(this.profile, true).catch((error: Error) => this.failure(error));
      } else if (kind === 'handover_complete') {
        this.queueRefresh();
      }
    }
    if (networkChanged && this.canRecheckRoutes()) {
      this.scheduleCenterRecheck();
      this.recheckPreferredRoute().catch(() => false);
    }
  }
  /** Trims truly disposable in-memory caches in response to `UIAbility.onMemoryLevel` without touching authoritative send/echo state. */
  trimMemory(level: number): void {
    let activePaneCount = 1;
    if (ClientModel.activePaneCountProvider) {
      try { activePaneCount = ClientModel.activePaneCountProvider(); } catch (_) { activePaneCount = 1; }
    }
    const plan = planMemoryTrim(level, activePaneCount, this.chatVisible);
    this.memoryPressureTier = plan.tier;
    this.lastMemoryTrimLevel = level;
    this.memoryTrimGeneration++;
    if (!this.detached) {
      for (const hook of ClientModel.memoryTrimHooks) {
        try { hook(level); } catch (_) {}
      }
    }
    if (plan.clearComputerStatusCache) {
      this.computerStatusCache.clear();
    } else if (plan.pruneStaleComputerStatus) {
      const curGen = this.generation;
      const curScope = this.scope();
      const now = Date.now();
      this.computerStatusCache.pruneWhere((entry: CachedComputerStatus): boolean =>
        entry.generation !== curGen || entry.scope !== curScope || now - entry.fetchedAt > 30000
      );
    }
    if (plan.pruneInactiveMessageMetadata && (this.messageSideRequests.size > 0 || this.messageCardReplies.size > 0)) {
      const activeIds = new Set<string>();
      for (let i = 0; i < this.messages.length; i++) {
        const msg = this.messages[i];
        if (msg.id && (this.messageSideRequests.has(msg.id) || this.messageCardReplies.has(msg.id))) {
          activeIds.add(msg.id);
        }
        if (msg.itemId && (this.messageSideRequests.has(msg.itemId) || this.messageCardReplies.has(msg.itemId))) {
          activeIds.add(msg.itemId);
        }
      }
      this.messageSideRequests.pruneNotIn(activeIds);
      this.messageCardReplies.pruneNotIn(activeIds);
    }
    this.expandedAttachments.trimToCapacity(plan.expandedAttachmentsMaxEntries);
    if (plan.clearImagePreviews && this.context && (this.profile.hubId || this.profile.id)) {
      try { clearImagePreviews(this.context, this.profile.hubId || this.profile.id); } catch (_) {}
    }
    for (const view of this.views.values()) view.trimMemory(level);
  }
  listCachedCount(role: ListCacheRole, activePaneCount: number = 1): number {
    return resolveListCachedCount(role, activePaneCount, this.memoryPressureTier);
  }
  trimDocumentCache(
    cache: ConversationMarkdownCache,
    activePaneCount: number = 1,
    chatVisible: boolean = this.chatVisible
  ): number {
    const plan = planMemoryTrim(this.lastMemoryTrimLevel, activePaneCount, chatVisible);
    return cache.trimToBudget(plan.markdownDocMaxEntries, plan.markdownDocMaxChars);
  }
  private applyHubCompatRejection(compat: HubCompatState, detail: string = ''): void {
    if (compat === 'ok') return;
    this.hubCompat = compat;
    if (compat === 'appTooOld') this.hubCompatNoticeDismissed = false;
    if (detail) this.hubCompatDetail = detail;
    this.error = compat === 'appTooOld' ? 'hub_compat_app_too_old' : 'hub_compat_hub_too_old';
    this.reconnectPaused = true;
    this.stopReconnect();
    this.stopCenterRecheck();
  }
  private connectionFailure(error: Error): void {
    const code = error instanceof HttpFailure ? error.code : error.message;
    const compat = hubCompatFromErrorCode(code);
    if (compat) {
      this.applyHubCompatRejection(compat, error instanceof HttpFailure ? error.userMessage : '');
      return;
    }
    if (this.hubCompat === 'appTooOld') {
      this.error = 'hub_compat_app_too_old';
      this.reconnectPaused = true;
      this.stopReconnect();
      return;
    }
    if (['frame_too_large', 'message_too_large', 'response_too_large'].includes(code)) {
      this.error = 'hub_sync_too_large';
    } else if (['hub_identity_mismatch', 'hub_pin_mismatch', 'tls_pin_mismatch'].includes(code)) {
      const failedUrl = this.activeRouteUrl();
      const hasNonPrivateRoute = (this.profile.addresses || []).concat(this.profile.viaAddresses || [])
        .some((candidate: string) => !!candidate && !isPrivateOrLanHost(candidate));
      if (failedUrl && isPrivateOrLanHost(failedUrl) && hasNonPrivateRoute) {
        this.error = 'offline';
        this.scheduleReconnect();
        return;
      }
      this.error = 'hub_identity_error';
    } else if (error instanceof HttpFailure && (error.status === 401 || error.status === 403)) {
      this.pairingRequired = error.status === 401;
      this.error = this.pairingRequired ? 'workspace_pair_again' : 'permission_denied';
    } else {
      this.error = 'offline';
      this.scheduleReconnect();
      return;
    }
    this.reconnectPaused = true;
    this.stopReconnect();
  }
  private chatVisible: boolean = false;
  private chatVisibilityRevision: number = 0;
  private decisionsVisible: boolean = false;
  watchDecisions(visible: boolean): void { this.decisionsVisible = visible; if (visible && this.connected && this.isChat()) this.refreshDecisions().catch((error: Error) => this.failure(error)); }
  private clearPendingDecisions(): void {
    this.decisionRefreshSequence++;
    this.pendingDecisionTarget = '';
    this.decisionReadyTarget = '';
    this.pendingDecisions = [];
    this.personaQuestions = [];
    this.decision = undefined;
    this.rawPendingInteractions = [];
    this.rawPendingInteractionsLoaded = this.demo;
    this.pendingSignalsRev++;
  }
  private resetPendingSignalState(isDemo: boolean = false): void {
    this.rawPendingInteractions = [];
    this.rawPendingInteractionsLoaded = isDemo;
    this.openPlanIdsByConversation.clear();
    this.wsPlanAuthorityByKey.clear();
    this.planAuthoritySeq = 0;
    this.planWriteOrder = 0;
    this.publishedPendingSignalsKey = '';
    this.activeResourceListKind = '';
    this.committedResourceListKind = '';
    this.committedResourceFiltered = false;
    this.committedKnowledgeKind = '';
    this.committedKnowledgeSearchQuery = undefined;
    this.committedResourceEpoch++;
    this.committedFilteredRefreshSeq++;
    this.committedFilteredRefreshCommittedSeq = 0;
    this.committedFilteredRefreshPendingSeq = 0;
    this.filteredSearchPendingSeq = 0;
    this.filteredSearchPendingKind = '';
    this.filteredSearchPendingQuery = '';
    this.clearFilteredSearchRecovery();
    this.activeKnowledgeSearchQuery = undefined;
    this.resourceListSeq++;
    this.knowledgeCacheSeq++;
    this.knowledgeMutationEpoch++;
    this.knowledgeRecoveryAttemptedKinds.clear();
    this.knowledgeCacheCommittedSeq = 0;
    this.knowledgeCacheCommittedKind = '';
    this.knowledgeCachePendingSeq = 0;
    this.knowledgeCachePendingKind = '';
    this.clearKnowledgeCacheRecovery();
    this.selectedRefreshSeq++;
    if (this.resourceListBusy) {
      this.resourceListBusy = false;
      this.busy = false;
    }
    this.pendingSignalsRev++;
  }
  private async readInteractionSnapshot(): Promise<Record<string, Object>[]> {
    const generation = this.generation, scope = this.scope(), revision = ++this.attentionReadRevision;
    try {
      const values = await this.repo().decisions();
      if (revision === this.attentionReadRevision && this.owns(generation, scope)) {
        this.attentionCards = agentAttentionCards(values, this.profile.manager);
        this.attentionOwner = JSON.stringify([generation, scope]);
        this.rawPendingInteractions = values.slice();
        this.rawPendingInteractionsLoaded = true;
        this.pendingSignalsRev++;
        this.refreshMainBackgroundProjection();
        this.notifyStatusHooks();
        return values;
      }
      return [];
    } catch (error) {
      if (revision === this.attentionReadRevision && this.owns(generation, scope)) {
        this.rawPendingInteractionsLoaded = false;
        this.pendingSignalsRev++;
        this.refreshMainBackgroundProjection();
      }
      throw error as Error;
    }
  }
  // Old briefing rows name a waiting card without its chat. Resolve it only from this owner's current snapshot.
  briefWaitingSession(cardID: string): ResourceRow | undefined {
    if (!cardID || !this.connected || this.attentionOwner !== JSON.stringify([this.generation, this.scope()])) return undefined;
    const matches = this.attentionCards.filter((card: AgentAttentionCard) => card.id === cardID && !!card.session);
    if (matches.length !== 1) return undefined;
    const card = matches[0];
    return this.sessions.find((row: ResourceRow) => row.manager === this.profile.manager &&
      (!row.group || row.group === this.profile.id) && row.machine === card.machine && (row.session || row.id) === card.session);
  }

  needsYouQuestionEvidence(): AssistantQuestionEvidenceRow[] {
    if (!this.connected || this.attentionOwner !== JSON.stringify([this.generation, this.scope()])) return [];
    return assistantQuestionEvidenceRows(this.attentionCards, this.conversations, this.selected,
      this.profile.id, this.profile.manager);
  }

  phoneAgentBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    if (!this.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalAgentsNeedsYouCount(auth.countsViews, hub, auth.features, auth.countsRosterEntries(), this.profile.manager);
    if (canonical !== undefined) return canonical;
    const current = this.attentionOwner === JSON.stringify([this.generation, this.scope()]);
    return waitingAgentBadge(this.sessions, this.todos, current ? this.attentionCards : [],
      this.profile.id, this.profile.manager, muted, current);
  }
  phonePersonaCardsBadge(): number {
    if (!this.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalPersonaCardsCount(auth.countsViews, hub, auth.features, auth.countsRosterEntries(), this.profile.manager);
    if (canonical !== undefined) return canonical;
    if (this.attentionOwner !== JSON.stringify([this.generation, this.scope()])) return 0;
    const conversationKeys = new Set<string>();
    for (const conv of this.conversations) {
      if (Wire.bool(conv.data(), 'archived')) continue;
      if (conv.group && conv.group !== this.profile.id) continue;
      if (conv.manager && conv.manager !== this.profile.manager) continue;
      conversationKeys.add((conv.machine || '') + '/' + (conv.session || conv.id));
    }
    for (const todo of this.todos) {
      if (todo.group && todo.group !== this.profile.id || todo.manager && todo.manager !== this.profile.manager) continue;
      const data = todo.data();
      if (!Wire.bool(data, 'quiet')) continue;
      for (const agent of Wire.rows(data, 'agents')) {
        conversationKeys.add(Wire.text(agent, 'machine_id') + '/' + Wire.text(agent, 'session_id'));
      }
    }
    let count = 0;
    for (const card of this.attentionCards) {
      if (card.held || card.hidden || !card.session) continue;
      if (conversationKeys.has(card.machine + '/' + card.session)) count++;
    }
    return count;
  }
  /** The Agents badge's number over every assistant this directory lists: the dock, the widget and the tab draw it. */
  agentsNeedsYouTotal(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.directoryOwners().reduce((total: number, owner: ClientModel) => total + owner.phoneAgentBadge(muted), 0);
  }
  /** The Persona dot's number (`persona_cards`) over every assistant this directory lists. */
  personaCardsTotal(): number {
    return this.directoryOwners().reduce((total: number, owner: ClientModel) => total + owner.phonePersonaCardsBadge(), 0);
  }
  phoneNeedsYouBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.phoneAgentBadge(muted) + this.phonePersonaCardsBadge();
  }
  private replacePendingDecisions(interactions: Record<string, Object>[], row: ResourceRow, target: string,
    generation: number, scope: string, sequence: number): void {
    if (!this.owns(generation, scope) || this.target() !== target || sequence !== this.decisionRefreshSequence) return;
    const next: Decision[] = [], seen = new Set<string>(), previous = this.pendingDecisions;
    const session = row.session || row.id, sideFold = this.features.includes('sessions_side_fold');
    for (const data of interactions) {
      const nested = Wire.object(data, 'interaction');
      const machine = Wire.text(data, 'machine_id', Wire.text(nested, 'machine_id'));
      const sessionId = Wire.text(data, 'session_id', Wire.text(nested, 'session_id'));
      const manager = Wire.text(data, 'manager', Wire.text(data, 'manager_id'));
      // A folded child's, worker's or side's request is answered in the chat it folds under (web requestHome), and
      // keeps its own machine and session as its write target.
      const home = machine === row.machine && sessionId === session ? undefined : requestHome(data, sideFold);
      if (home && (home.machine !== row.machine || home.session !== session) || manager && manager !== this.profile.manager) continue;
      let request = this.decodeDecision(data);
      request.machine = machine; request.session = sessionId;
      if (!request.id || seen.has(request.id)) continue;
      seen.add(request.id);
      const old = previous.find((item: Decision): boolean => item.id === request.id);
      if (old && old.revision === request.revision && old.raw === request.raw) {
        if (old.status === 'resolved' && request.status === 'open' || old.status === 'pending' && request.status === 'open') {
          request = old;
        } else {
          old.status = request.status;
          request = old;
        }
      }
      next.push(request);
    }
    this.pendingDecisionTarget = target;
    this.pendingDecisions = next;
    this.personaQuestions = next.filter((request: Decision): boolean => isPersonaAskUserQuestion(request, this.selected.kind));
    this.decision = firstBlockingDecision(next, this.selected.kind);
    this.decisionReadyTarget = target;
    this.pendingSignalsRev++;
    this.refreshMainBackgroundProjection();
    if (this.transcript?.liveActive || this.transcript?.liveThinking) this.publishMessages();
  }
  async refreshDecisions(): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target(), row = this.selected;
    const sequence = ++this.decisionRefreshSequence;
    try {
      const interactions = await this.readInteractionSnapshot();
      this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target && sequence === this.decisionRefreshSequence) this.failure(error as Error);
      throw error as Error;
    }
  }

  // A device preference shared by Persona's conversation docks across Hubs and rotations.
  @Trace questionCardHeightShare: number = -1;
  async setQuestionCardHeight(share: number): Promise<void> {
    if (!Number.isFinite(share)) return;
    this.questionCardHeightShare = share < 0 ? -1 : Math.max(0,Math.min(1,share));
    const stored = this.questionCardHeightShare;
    await this.changePreferences(async (): Promise<void> => {
      if (stored < 0) await this.local.remove('ui.questionCardHeight');
      else await this.local.put('ui.questionCardHeight',String(stored));
    });
  }

  async initialize(context: common.UIAbilityContext): Promise<void> {
    const bootStart = Date.now();
    this.context = context;
    dictationPreference.load(context);
    this.ssh.initialize(context);
    this.vault = new CredentialVault(context);
    this.confidentialVault = new ConfidentialVault(context);
    const phase = await executeColdStartStages({
      openStore: (): Promise<void> => this.local.open(context),
      readQuestionCardHeight: (): Promise<string> => this.local.get('ui.questionCardHeight'),
      readPreferences: (): Promise<string> => this.local.get('preferences'),
      initializeNotifications: (): Promise<void> => nativeNotifications.initialize(context),
      readProfiles: (): Promise<string> => this.local.get('profiles'),
      restoreCleanup: (): Promise<void> => this.restoreCleanup(),
      openArchiveStore: (): Promise<void> => this.archiveStore.open(context).catch(() => {}),
      warmBackgroundCaches: (): void => {
        if (!this.detached) {
          nativeLiveView.initialize(context, new LocalLiveViewPrefsStorage(this.local)).catch(() => {});
          replyTranslationStore.loadLocalPrefs(this.local).catch(() => {});
          this.localAiBridge.initialize(context).catch(() => {});
        }
      }
    });
    const share = Number(phase.questionCardHeight);
    if (phase.questionCardHeight && Number.isFinite(share)) this.questionCardHeightShare = Math.max(0, Math.min(1, share));
    const preferences = Wire.parse(phase.preferencesRaw);
    this.appearance = Wire.number(preferences, 'appearance');
    const savedStyle = Wire.text(preferences, 'style', 'system');
    this.style = storedPhoneInterfaceStyle(savedStyle);
    this.alerts = Wire.bool(preferences, 'alerts', true); this.language = Wire.text(preferences, 'language', 'default');
    if (!['default', 'en-US', 'zh-CN', 'ja-JP'].includes(this.language)) this.language = 'default';
    i18n.System.setAppPreferredLanguage(this.language); initializeClientLanguage(this.language);
    const saved = Wire.parse(phase.profilesRaw);
    this.profiles = Wire.rows(saved, 'profiles').map((item: Record<string, Object>) => {
      const profile = new HubProfile(Wire.text(item, 'id'), Wire.text(item, 'name'), Wire.text(item, 'baseUrl'));
      const label = Wire.text(item, 'label');
      if (label) this.workspaceNames.set(profile.id, label);
      profile.addresses = Wire.strings(item, 'addresses'); profile.manualAddressOrder = Wire.bool(item, 'manualAddressOrder'); profile.viaAddresses = Wire.strings(item, 'viaAddresses'); profile.hubId = Wire.text(item, 'hubId'); profile.pin = Wire.text(item, 'pin'); profile.manager = Wire.text(item, 'manager');
      return profile;
    });
    this.ready = true;
    this.bootstrapMetrics = finalizeColdStartMetrics(
      phase.openMs,
      phase.parallelStageMs,
      0,
      Math.max(0, Date.now() - bootStart),
      phase.failedTasks
    );
    const profileSelectStart = Date.now();
    try {
      await this.retryCleanup();
      const active = Wire.text(saved, 'active');
      const profile = this.profiles.find((item: HubProfile) => item.id === active) || this.profiles.find((item: HubProfile) => !this.cleanupProfiles.has(item.id));
      if (profile) { if (this.foreground) await this.selectProfile(profile); else this.profile = profile; }
    } finally {
      const profileSelectMs = Math.max(0, Date.now() - profileSelectStart);
      const totalMs = Math.max(0, Date.now() - bootStart);
      this.bootstrapMetrics = finalizeColdStartMetrics(
        phase.openMs,
        phase.parallelStageMs,
        profileSelectMs,
        totalMs,
        phase.failedTasks
      );
      hilog.info(0x0000, 'PersonaBootstrap', 'coldStart open=%{public}dms parallel=%{public}dms select=%{public}dms total=%{public}dms',
        this.bootstrapMetrics.openMs, this.bootstrapMetrics.parallelStageMs, this.bootstrapMetrics.profileSelectMs, this.bootstrapMetrics.totalMs);
    }
  }
  scope(): string { return scopeKey({ groupId: this.profile.id, managerId: this.profile.manager }); }
  target(row: ResourceRow = this.selected): string { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); }
  repo(): HubRepository {
    if (!this.repository || !this.connected) throw new Error('offline');
    return this.repository;
  }
  connectionGeneration(): number { return this.generation; }
  appBuildNumber(): number {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      return typeof info?.versionCode === 'number' && Number.isFinite(info.versionCode) ? info.versionCode : 0;
    } catch (_) {
      return 0;
    }
  }
  dismissHubCompatNotice(): void { this.hubCompatNoticeDismissed = true; }
  showHubCompatBanner(): boolean {
    return !this.demo && !!this.profile.id &&
      (this.hubCompat === 'appTooOld' || (this.hubCompat === 'hubTooOld' && !this.hubCompatNoticeDismissed));
  }
  async recheckHubCompatibility(): Promise<void> {
    if (this.retired || this.demo || !this.profile.id) return;
    this.hubCompat = 'ok';
    this.hubCompatDetail = '';
    this.hubCompatNoticeDismissed = false;
    this.reconnectPaused = false;
    await this.selectProfile(this.profile, true);
  }
  replyTranslationTarget(): string {
    return clientLocale(this.language === 'default' ? i18n.getSystemLanguage() : this.language);
  }
  private translationOwner(): ReplyTranslationOwner {
    return new ReplyTranslationOwner(
      this.scope(),
      (path: string, method: string, body: Record<string, Object>, timeout: number): Promise<Record<string, Object>> =>
        this.repo().requestDirect(path, method, body, timeout),
      (): Promise<string> => this.ensureDeviceId()
    );
  }
  toggleReplyTranslation(rowId: string, text: string, historical: boolean = false): void {
    replyTranslationStore.toggle(this.translationOwner(), rowId, text, this.replyTranslationTarget(), historical);
  }
  retryReplyTranslation(rowId: string, text: string, historical: boolean = false): void {
    replyTranslationStore.retry(this.translationOwner(), rowId, text, this.replyTranslationTarget(), historical);
  }
  async loadTranslationLocalPrefs(): Promise<void> {
    await replyTranslationStore.loadLocalPrefs(this.local);
  }
  async setReplyTranslationMode(next: ReplyTranslationMode): Promise<void> {
    await replyTranslationStore.setDefaultReplyMode(this.local, next);
  }
  async fetchTranslatePrefs(): Promise<TranslationPrefsData> {
    return replyTranslationStore.fetchRemotePrefs(this.translationOwner());
  }
  async saveTranslatePrefs(next: TranslationPrefsData): Promise<boolean> {
    return replyTranslationStore.saveRemotePrefs(this.translationOwner(), this.local, next);
  }
  async ensureDeviceId(): Promise<string> {
    if (this.cachedDeviceId) return this.cachedDeviceId;
    if (this.context) {
      try {
        const store = await preferences.getPreferences(this.context, 'persona.device-features');
        const existing = (store.getSync('device_id', '') as string || '').trim();
        if (existing) {
          this.cachedDeviceId = existing;
          return existing;
        }
      } catch (_) {}
    }
    try {
      const localExisting = (await this.local.get('device:id')).trim();
      if (localExisting) {
        this.cachedDeviceId = localExisting;
        return localExisting;
      }
    } catch (_) {}
    if (this.demo) {
      this.cachedDeviceId = 'demo-device';
      return this.cachedDeviceId;
    }
    const generated = util.generateRandomUUID(true);
    this.cachedDeviceId = generated;
    if (this.context) {
      try {
        const store = await preferences.getPreferences(this.context, 'persona.device-features');
        store.putSync('device_id', generated);
        await store.flush();
      } catch (_) {}
    }
    try { await this.local.put('device:id', generated); } catch (_) {}
    return generated;
  }
  verifiedServerVersion(feature: string): string {
    return this.connected && !!this.helloHub && this.helloHub === this.profile.hubId &&
      this.owns(this.helloGeneration, this.helloScope) && this.helloFeatures.includes(feature) ? this.helloVersion : '';
  }
  owns(generation: number, scope: string): boolean { return !this.retired && generation === this.generation && scope === this.scope(); }
  selectedScreenMachine(): ResourceRow | undefined {
    const chat = this.selected, profile = this.profile;
    if (!this.connected || this.demo || !this.isChat() || !chat.machine || !profile.id ||
      (chat.group && chat.group !== profile.id) || (chat.manager && chat.manager !== profile.manager)) return undefined;
    const machine = ResourceRow.ownedMachine(this.machines, chat.machine, profile.id, profile.manager);
    if (!machine?.supportsScreen()) return undefined;
    const target = machine.copy(profile.id);
    target.manager = profile.manager;
    return target;
  }
  isChat(): boolean { return this.selected.kind === 'conversation' || this.selected.kind === 'session'; }
  isAppInForeground(): boolean { return !this.retired && this.foreground; }
  isForegroundChat(): boolean { return !this.retired && this.foreground && this.chatVisible && this.isChat(); }
  reportError(error: Error | HttpFailure): void { this.failure(error as Error); }
  operationBlocked(path: string): boolean {
    // Compare through canonicalMutationPath so a journal record persisted under /todos before the
    // prefix upgrade still blocks the equivalent /tasks write afterwards (#34278). The active
    // profile manager is the journal scope manager, so a redundant ?manager=<self> is folded with
    // a legacy no-query record while an explicit other-manager query stays distinct.
    const scopeManager = (this.profile?.manager || '').trim();
    const canonical = canonicalMutationPath(path, '', scopeManager);
    return this.unresolvedWrites.some((record: MutationRecord) => canonicalMutationPath(record.path, record.method, scopeManager) === canonical);
  }
  private failure(error: Error): void {
    // Reads cancelled by a rejected socket must not replace the reason already shown for this connection.
    if (!this.connected && this.reconnectPaused && this.error &&
      !(error instanceof HttpFailure && (error.resultUnknown || error.resultPending))) return;
    if (error instanceof HttpFailure) {
      if (error.status === 409) {
        const compat = hubCompatFromErrorCode(error.code);
        if (compat) {
          this.applyHubCompatRejection(compat, error.userMessage);
          if (compat === 'appTooOld') {
            this.connected = false;
            this.repository?.close();
          }
          return;
        }
      }
      if (['secret_handoff_elsewhere', 'secret_run_env_elsewhere', 'secret_run_card_only', 'secret_handoff_card_only', 'outbound_card_only'].includes(error.code)) {
        this.error = error.userMessage || error.code; return;
      }
      const senderErr = outboundSenderErrorKey(error.status, error.code, error.rawBody, error.message);
      if (senderErr) {
        this.error = senderErr; return;
      }
      if (error.code === 'cloudflare_access_required' || error.code === 'cloudflare_access_rejected') {
        this.stopReconnect(); this.error = error.resultUnknown ? 'result_unknown' : error.code; return;
      }
      if (error.status === 401 || error.status === 403) this.stopReconnect();
      if (error.status === 401) { this.pairingRequired = true; this.reconnectPaused = true; }
      this.error = error.resultPending ? 'pending' : error.userMessage ? error.userMessage : error.resultUnknown ? 'result_unknown' : error.code === 'response_too_large' ? 'hub_sync_too_large' : error.status === 401 ? 'welcome' :
        error.status === 403 ? 'permission_denied' : error.status === 409 || error.status === 410 ? 'request_updated' : 'failed';
    } else {
      const localErr = outboundSenderErrorKey(0, '', '', error.message);
      this.error = localErr ? localErr : ['offline', 'pending_action'].includes(error.message) ? error.message : 'failed';
    }
  }
  private async saveProfiles(): Promise<void> {
    if (this.detached) return;
    const profiles = this.profiles.map((p: HubProfile) => Wire.payload(
      ['id', 'name', 'baseUrl', 'addresses', 'viaAddresses', 'hubId', 'pin', 'manager', 'label', 'manualAddressOrder'],
      [p.id, p.name, p.baseUrl, p.addresses, p.viaAddresses || [], p.hubId, p.pin, p.manager, this.workspaceNames.get(p.id) || '', p.manualAddressOrder]));
    await this.local.put('profiles', JSON.stringify({ profiles: profiles, active: this.profile.id }));
  }
  private async applyAppearance(change: DevicePreferenceChange): Promise<boolean> {
    let saved = false;
    await this.changePreferences(async (): Promise<void> => {
      const mode = change.appearance === undefined ? this.appearance : change.appearance;
      const requested = change.style === undefined ? this.style : change.style;
      const style = storedPhoneInterfaceStyle(requested);
      const alerts = change.alerts === undefined ? this.alerts : change.alerts;
      try { await this.local.put('preferences', JSON.stringify({ appearance: mode, style: style, alerts: alerts, language: this.language })); }
      catch (_) { this.error = 'cache_unavailable'; return; }
      this.appearance = mode; this.style = style; this.alerts = alerts;
      for (const view of this.views.values()) { view.appearance = mode; view.style = style; }
      saved = true;
    });
    return saved;
  }
  async setAppearance(mode: number, style?: string, alerts?: boolean): Promise<boolean> { return await this.applyAppearance({ appearance: mode, style: style, alerts: alerts }); }
  async setStyle(style: string): Promise<void> { await this.applyAppearance({ style: style }); }
  async setAlerts(alerts: boolean): Promise<void> { await this.applyAppearance({ alerts: alerts }); }
  async setLanguage(language: string): Promise<void> {
    if (this.languageChanging || !['default', 'en-US', 'zh-CN', 'ja-JP'].includes(language)) return;
    this.languageChanging = true; let applied = false;
    try {
      await this.changePreferences(async (): Promise<void> => {
        const previous = this.language;
        const effective = clientLocale(i18n.getSystemLanguage());
        const previousNative = previous === 'default' ? (effective === 'zh-Hans' ? 'zh-CN' : effective === 'ja' ? 'ja-JP' : 'en-US') : previous;
        i18n.System.setAppPreferredLanguage(language); applied = true;
        try { await this.local.put('preferences', JSON.stringify({ appearance: this.appearance, style: this.style, alerts: this.alerts, language: language })); }
        catch (error) {
          i18n.System.setAppPreferredLanguage(previousNative);
          if (previous === 'default') i18n.System.setAppPreferredLanguage('default');
          setClientLanguage(previousNative); Strings.refresh(); throw error as Error;
        }
        this.language = language;
        // Native 'default' changes resources only after a cold start. Keep this
        // launch's effective wire language until the UI actually follows it.
        if (language !== 'default') setClientLanguage(language);
        Strings.refresh();
        if (!this.detached) replyTranslationStore.resetAll();
        for (const view of this.views.values()) view.language = language;
        this.announceLanguage();
      });
    } catch (_) { this.error = applied ? 'cache_unavailable' : 'language_change_failed'; }
    finally { this.languageChanging = false; }
  }
  announceLanguage(): void {
    for (const owner of this.directoryOwners()) {
      if (owner.connected && !owner.demo) {
        try { owner.repo().transport.hello(owner.helloFeaturesList()); } catch (_) {}
      }
    }
  }
  async useEndpoint(config: EndpointConfig, name: string, admit?: () => boolean, route?: PairingSshRoute): Promise<void> {
    if (this.forgettingProfiles.has(config.hubId) || this.cleanupProfiles.has(config.hubId)) throw new Error('pending_action');
    if (!this.vault) throw new Error('storage_unavailable');
    if (this.pairingProfiles.size > 0) throw new Error('pending_action');
    if (admit && !admit()) throw new Error('request_updated');
    this.pairingProfiles.add(config.hubId); this.stopReconnect();
    try {
    this.retirePairing(config.hubId);
    this.retireViews(config.hubId);
    if (this.profile.id === config.hubId) this.ssh.stop();
    const epoch = this.forgetEpochs.get(config.hubId) || 0, vault = this.vault;
    const current = (): boolean => epoch === (this.forgetEpochs.get(config.hubId) || 0) && !this.forgettingProfiles.has(config.hubId) && (!admit || admit());
    let previous: string | null = null, written = false;
    let previousAccess: HubAccess | undefined;
    let settleRoute: ((committed: boolean) => Promise<void>) | undefined;
    const rollback = async (): Promise<void> => {
      let installedAccess: HubAccess | undefined;
      const installed = await vault.get(config.hubId, (value: HubAccess | undefined): void => { installedAccess = value; });
      if (installed !== config.token || (config.access ? !config.access.equals(installedAccess) : !!installedAccess)) return;
      if (previous && epoch === (this.forgetEpochs.get(config.hubId) || 0) && !this.forgettingProfiles.has(config.hubId)) await vault.put(config.hubId, previous, previousAccess);
      else await vault.remove(config.hubId);
    };
    await this.credentialChange(config.hubId, async (): Promise<void> => {
      if (!current()) throw new Error('request_updated');
      previous = await vault.get(config.hubId, (value: HubAccess | undefined): void => { previousAccess = value; }); if (!current()) throw new Error('request_updated');
      try {
        if (route) {
          this.local.allowHub(config.hubId);
          const state = this.captureViewPath(this.sshViewKey(config.hubId));
          settleRoute = await route.install(config.hubId, config.baseUrl, config.pin, state, current);
        }
        if (!current()) throw new Error('request_updated');
        await vault.put(config.hubId, config.token, config.access); written = true;
        if (!current()) throw new Error('request_updated');
      } catch (error) {
        try { if (written) await rollback(); } finally { if (settleRoute) await settleRoute(false); }
        throw error as Error;
      }
    });
    if (!current()) {
      try { if (written) await this.credentialChange(config.hubId, rollback); }
      finally { if (settleRoute) await settleRoute(false); }
      throw new Error('request_updated');
    }
    this.retireHubConnections(config.hubId);
    const profile = new HubProfile(config.hubId, name, config.baseUrl);
    profile.addresses = config.alternateUrls?.slice() || []; profile.viaAddresses = config.viaUrls?.slice() || []; profile.hubId = config.hubId; profile.pin = config.pin; profile.manager = config.managerId;
    this.profiles = this.profiles.filter((item: HubProfile) => item.id !== profile.id).concat([profile]);
    if (settleRoute) await settleRoute(true);
    await this.selectProfile(profile);
    } finally {
      this.pairingProfiles.delete(config.hubId);
      if (!this.connected) this.scheduleReconnect();
    }
  }
  async selectProfile(profile: HubProfile, preserve: boolean = false, notification: boolean = false): Promise<void> {
    if (this.retired || this.forgettingProfiles.has(profile.id) || this.cleanupProfiles.has(profile.id)) throw new Error('pending_action');
    if (!this.detached && this.profile.id && (this.profile.id !== profile.id || this.profile.manager !== profile.manager)) this.retireViews();
    if (!notification && this.pendingNotification && (Wire.text(this.pendingNotification, 'profile') !== profile.id || Wire.text(this.pendingNotification, 'manager') !== profile.manager)) {
      this.pendingNotification = undefined; this.notificationEpoch++;
    }
    if (this.demo) {
      void this.clearOnDemo();
    }
    this.local.allowHub(profile.id); ChatAttachments.allowHub(profile.hubId || profile.id);
    this.archiveStore.allowHub(profile.id);
    this.localAiBridge.allowHub(profile.id);
    if (profile.hubId && profile.hubId !== profile.id) this.localAiBridge.allowHub(profile.hubId);
    this.offlineOutbox.allowScope(scopeKey({ groupId: profile.id, managerId: profile.manager }));
    this.ssh.stop(); this.stopReconnect(); this.cancelDraftTimer(); this.clearPendingSeen(); const keep = preserve && profile.id === this.profile.id && profile.manager === this.profile.manager;
    const routeProfileKey = JSON.stringify([profile.id, profile.hubId, profile.pin]);
    if (this.routeProfileKey !== routeProfileKey) {
      this.routeProfileKey = routeProfileKey;
      this.routePreferences = new HubRoutePreferences();
    }
    this.reconnectPaused = false; this.pairingRequired = false;
    if (!keep) { this.reconnectAttempt = 0; this.archives = new SessionArchive(); this.conversationTrays.clear(); this.conversationTrayRevision++; this.optimisticArchivedSessions.clear(); }
    if (!keep) this.pendingContinuationDraft = undefined;
    const targetScope = this.demo ? 'demo' : profile.id;
    if (this.pendingShareDraft && this.pendingShareDraft.profileScope !== targetScope) {
      this.pendingShareDraft = undefined;
    }
    if (this.pendingShareTodo && this.pendingShareTodo.targetProfileId && this.pendingShareTodo.targetProfileId !== profile.id) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
    }
    this.todayTokensRefreshing = false; this.todayTokensEpoch++;
    const saved = this.persistDraft(); const flushed = this.flushBackgroundCallbacks();
    const generation = ++this.generation; this.selectionGeneration++; const selection = this.selected;
    this.navigationSaving = false;
    this.sidebarVisibilitySaving = false;
    this.sidebarVisibilityError = '';
    this.placementReads.disconnect();
    this.privatePlacementReads.disconnect();
    if (profile.id !== this.profile.id || profile.hubId !== this.profile.hubId) this.publicPlacementRead = undefined;
    this.closePendingRoute();
    this.closeTranscript(); this.releaseTerminal(); this.repository?.close(); this.repository = undefined;
    this.sendAttempts.clear(); this.feedbackChanged();
    const previousHub = this.activeHubKey();
    this.profile = profile; this.activeUrl = profile.baseUrl; this.activeRouteVia = false; this.activeRouteProxied = false;
    const scope = this.scope(); this.connected = false;
    this.resetCollaborationRoles();
    this.clearPendingDecisions();
    this.unresolvedWrites = []; this.operationState = '';
    if (!keep) { this.sidebarConfig = ''; this.navigationSyncStatus = 'unknown'; this.navigationError = ''; this.startPageKey = ''; this.navAuthoritativeConfig = ''; this.navPendingUpload = false; this.navPagesPendingUpload = false; this.navStartPendingUpload = false; this.navEditSequence++; this.todayTokens = 0; this.resetWidgetMeetings(); this.questionReadsBook.reset(); this.questionReadsRevision++; this.rosterDefaultId = ''; this.mainId = ''; this.mainMachineId = ''; this.features = []; this.rememberedHubModules = null; this.useHerdrTabName = false; this.agentsDisplaySupported = false; this.keepSeenUnread = false; this.keepSeenUnreadSupported = false; this.hideAgentIntroducedUnread = false; this.hideAgentIntroducedUnreadSupported = false; this.hideAgentIntroducedUnreadSaving = false; this.resetUnreadQuietState(); this.resetMainBackgroundState(true); this.resetPendingSignalState(false); this.agentsDisplaySaving = false; this.agentsDisplayRevision++; this.showBotmux = true; this.showBotmuxSupported = false; this.botmuxOwnerUnionId = undefined; this.turnChangesShown = null; this.turnChangesConfigured = false; this.turnChangesCanWrite = false; this.turnChangesUnsupported = false; this.turnChangesSaving = false; this.turnChangesError = ''; this.turnChangesPendingWrite = undefined; this.turnChangesRevision++; this.conversationOrder = []; this.savedConversationOrder = []; this.conversationArrange.resetPending(); this.initialSessionsListHydrated = false; this.initialHydratedKey = ''; this.refreshStartedWithSessionsList = false; this.helloHydrationKey = ''; this.helloHydrationPromise = undefined; this.publishedImageLimits = {}; this.managers = []; this.pushGradingEnabled = undefined; this.error = ''; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; this.hubCompatDetail = ''; if (!this.detached) replyTranslationStore.resetAll(); }
    void this.loadBotmuxDisplayMode();
    if (!keep && previousHub !== this.activeHubKey()) { this.countsViews = {}; this.countsRevision++; }
    this.demo = false; this.demoRepository = undefined;
    this.nextSuggestionsValue = null; this.nextSuggestionsLoaded = false; this.nextSuggestionsSaving = false; this.nextSuggestionsError = ''; this.nextSuggestionsRevision++;
    if (!keep) {
      this.todosV2Prefs = defaultClientTodosV2Prefs();
      this.labsSeen = null; this.todosV2Saving = false; this.todosV2Error = '';
      this.timelineHighlights = false; this.timelineHighlightsSupported = false; this.timelineHighlightsSaving = false; this.timelineHighlightsConflict = false; this.timelineHighlightsError = ''; this.timelineHighlightsEventConversation = ''; this.timelineHighlightsRevision++;
      this.dictationTranscriptionMode = ''; this.dictationTranscriptionExtension = ''; this.dictationTranscriptionReady = false;
      this.interjectBackground = false; this.interjectBackgroundSupported = false; this.interjectBackgroundSaving = false; this.interjectBackgroundError = ''; this.interjectBackgroundRevision++;
      this.intelligentUIV1 = false; this.intelligentUIV1Supported = false; this.intelligentUIV1Saving = false; this.intelligentUIV1Conflict = false; this.intelligentUIV1Error = '';
      this.visualAnswersDensity = 'auto'; this.visualAnswersDensitySupported = false; this.visualAnswersDensitySaving = false; this.visualAnswersDensityConflict = false; this.visualAnswersDensityError = '';
      this.assistantSettingsRevision++; this.assistantLabsRevision++;
    }
    this.namingAgentKeys = [];
    if (!keep) { this.sessionsReady = false; this.sessions = []; this.machines = []; this.conversations = []; this.todos = []; this.inbox = []; this.knowledge = []; this.messages = []; } this.selected = keep ? selection : new ResourceRow(); this.draftLoading = false;
    if (!keep && !this.detached) { this.directoryReady = false; this.directoryLoading = false; this.directoryUnavailable = 0; this.directoryUnavailableHubs = []; this.publishDirectory(); }
    if (!keep) { this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; }
    await Promise.all([saved, flushed]); if (!this.owns(generation, scope)) return;
    const ownerId = profile.id;
    const displayRevAtStart = this.agentsDisplayRevision;
    const hubKey = this.activeHubKey();
    const shouldLoadCounts = !this.detached && !!hubKey && !this.countsViews[hubKey];
    const profileReads = await Promise.allSettled([
      this.local.get(this.hubModulesKey(ownerId)),
      shouldLoadCounts ? this.local.get(this.countsViewsKey(hubKey)) : Promise.resolve(''),
      this.local.get('agents-introduced-unread-hint-dismissed'),
      this.local.get(this.agentsDisplayKey(ownerId))
    ]);
    if (!this.owns(generation, scope) || ownerId !== this.profile.id) return;
    const displayRes = profileReads[3] as PromiseSettledResult<string>;
    if (displayRes.status === 'fulfilled' && displayRes.value &&
        !this.anyDisplaySettingSaving() && displayRevAtStart === this.agentsDisplayRevision) {
      try {
        const p = Wire.parse(displayRes.value);
        if (typeof p['use_herdr_tab_name'] === 'boolean') {
          this.useHerdrTabName = p['use_herdr_tab_name'] === true;
          this.agentsDisplaySupported = true;
        }
        if (typeof p['keep_seen_unread'] === 'boolean') {
          this.keepSeenUnread = p['keep_seen_unread'] === true;
          this.keepSeenUnreadSupported = true;
        }
        if (typeof p['hide_agent_introduced_unread'] === 'boolean') {
          this.broadHideAgentIntroducedUnread = p['hide_agent_introduced_unread'] === true;
          this.hideAgentIntroducedUnreadSupported = true;
        }
        const cachedQuiet = parseUnreadQuietDisplayState(p);
        const curQuiet = this.unreadQuietDisplayStateView();
        const mergedQuiet: UnreadQuietDisplayState = {
          hideBackgroundUnreadSupported: cachedQuiet.hideBackgroundUnreadSupported || curQuiet.hideBackgroundUnreadSupported,
          hideBackgroundUnread: cachedQuiet.hideBackgroundUnreadSupported ? cachedQuiet.hideBackgroundUnread : curQuiet.hideBackgroundUnread,
          hideRoutineTaskUnreadSupported: cachedQuiet.hideRoutineTaskUnreadSupported || curQuiet.hideRoutineTaskUnreadSupported,
          hideRoutineTaskUnread: cachedQuiet.hideRoutineTaskUnreadSupported ? cachedQuiet.hideRoutineTaskUnread : curQuiet.hideRoutineTaskUnread,
          unreadQuietOriginsSupported: cachedQuiet.unreadQuietOriginsSupported || curQuiet.unreadQuietOriginsSupported,
          unreadQuietOrigins: cachedQuiet.unreadQuietOriginsSupported ? cachedQuiet.unreadQuietOrigins : curQuiet.unreadQuietOrigins.slice(),
          unreadQuietPrefixesSupported: cachedQuiet.unreadQuietPrefixesSupported || curQuiet.unreadQuietPrefixesSupported,
          unreadQuietPrefixes: cachedQuiet.unreadQuietPrefixesSupported ? cachedQuiet.unreadQuietPrefixes : curQuiet.unreadQuietPrefixes.slice(),
          unreadSettleHoursSupported: cachedQuiet.unreadSettleHoursSupported || curQuiet.unreadSettleHoursSupported,
          unreadSettleHours: cachedQuiet.unreadSettleHoursSupported ? cachedQuiet.unreadSettleHours : curQuiet.unreadSettleHours
        };
        this.applyUnreadQuietState(ownerId, mergedQuiet);
        if (typeof p['show_botmux'] === 'boolean') {
          this.showBotmux = p['show_botmux'] === true;
          this.showBotmuxSupported = true;
        }
        if (typeof p['turn_changes_shown'] === 'boolean' && this.turnChangesShown === null && !this.turnChangesUnsupported) {
          this.turnChangesShown = p['turn_changes_shown'] === true;
        }
      } catch (_) {}
    }
    const hubModulesRes = profileReads[0] as PromiseSettledResult<string>;
    const countsRes = profileReads[1] as PromiseSettledResult<string>;
    const hintRes = profileReads[2] as PromiseSettledResult<string>;
    if (hubModulesRes.status === 'fulfilled') {
      try { this.rememberedHubModules = parseStoredHubModules(hubModulesRes.value); } catch (_) { this.rememberedHubModules = null; }
    } else {
      this.rememberedHubModules = null;
    }
    if (shouldLoadCounts && countsRes.status === 'fulfilled' && countsRes.value) {
      try {
        const decodedCounts = decodeStoredCountsViews(countsRes.value, hubKey);
        if (decodedCounts[hubKey]) {
          this.countsViews = decodedCounts;
          this.countsRevision++;
        }
      } catch (_) {}
    }
    if (hintRes.status === 'fulfilled' && hintRes.value === '1') {
      this.agentIntroducedUnreadHintDismissed = true;
    }
    await this.saveProfiles(); if (!this.owns(generation, scope) || !this.foreground) return;
    let access: HubAccess | undefined;
    const token = await this.vault?.get(profile.id, (value: HubAccess | undefined): void => { access = value; });
    if (!this.owns(generation, scope)) return;
    if (!token) { this.error = 'workspace_pair_again'; this.pairingRequired = true; this.reconnectPaused = true; return; }
    const restore = !keep || !this.sessionsReady;
    if (profile.manager && restore) await this.restoreSnapshot(generation, scope);
    let proxy: SshProxyLease | undefined;
    const networkRevision = this.networkRouteRevision, transport = this.routeTransport();
    let activeAddress = profile.baseUrl;
    let activePin = candidateTlsPin(profile.pin, false, profile.baseUrl);
    let activeIsVia = false;
    let automaticRoute = false;
    const ownsSelection = (): boolean => this.owns(generation, scope) && this.foreground;
    const current = (): boolean => ownsSelection() && this.networkRouteRevision === networkRevision;
    try {
      await this.ssh.bind(this, (): boolean => this.foreground && !this.retired && !this.forgettingProfiles.has(profile.id));
      if (!current()) return;
      const candidates = this.routeCandidates(profile);
      const allowAutomatic = !profile.manualAddressOrder && candidates.length > 1;
      const direct = async (required: boolean, admit: () => boolean, bearer: HubRouteTransport): Promise<MeshRouteCandidate> => {
        if (candidates.length === 1 && !required) return candidates[0];
        const ordered = allowAutomatic ? this.routePreferences.order(bearer, candidates) : candidates;
        const eligible = allowAutomatic ? ordered.filter((route: MeshRouteCandidate): boolean =>
          !this.routePreferences.isDeferred(bearer, canonicalUrlKey(route.url))) : ordered;
        const result = await Pairing.selectRoutes(eligible.length ? eligible : ordered, profile.hubId,
          profile.manualAddressOrder, admit, access).catch(async (error: Error) => {
          if (!admit() || !eligible.length || eligible.length === ordered.length) throw error;
          const deferred = ordered.filter((route: MeshRouteCandidate): boolean => !eligible.includes(route));
          return Pairing.selectRoutes(deferred, profile.hubId, false, admit, access);
        });
        if (allowAutomatic && admit()) this.routePreferences.observe(bearer, this.routeSamples(result.attempts));
        if (!result.winner) throw new Error('hub_unavailable');
        return result.winner;
      };
      const config = this.ssh.configuration, policy = config?.enabled ? config.routePolicy : 'legacy';
      let chosen: MeshRouteCandidate | undefined;
      if (policy === 'fallback') {
        try { chosen = await direct(true, current, transport); }
        catch (error) {
          if (!current()) return;
          proxy = await this.ssh.acquire(current);
          if (!proxy) throw error as Error;
          this.ssh.watchDirect(async (): Promise<string> => {
            const revision = this.networkRouteRevision;
            const route = await direct(true, (): boolean => ownsSelection() && this.networkRouteRevision === revision, this.routeTransport());
            return route.url;
          }, (): void => {
            if (ownsSelection()) this.selectProfile(profile,true).catch((failure: Error) => this.failure(failure));
          });
        }
      } else {
        try { proxy = await this.ssh.acquire(); }
        catch (error) { if (policy !== 'always' || !current()) throw error as Error; }
        if (!proxy) chosen = await direct(policy === 'always', current, transport);
      }
      if (!current()) return;
      if (!proxy && (policy === 'always' || policy === 'fallback')) this.ssh.usingDirectAddress();
      if (chosen) {
        activeAddress = chosen.url; activePin = chosen.pin; activeIsVia = chosen.isVia;
        automaticRoute = allowAutomatic;
      } else if (proxy) {
        activePin = profile.pin;
      }
      this.activeUrl = activeAddress;
      this.activeRouteVia = activeIsVia;
      this.activeRouteProxied = !!proxy;
    } catch (error) { if (current()) this.connectionFailure(error as Error); return; }
    if (!current()) return;
    const routeKey = canonicalUrlKey(activeAddress);
    const dialFailure = (error: Error): void => {
      const compatCode = error instanceof HttpFailure ? hubCompatFromErrorCode(error.code) : hubCompatFromErrorCode(error.message);
      if (compatCode || this.hubCompat === 'appTooOld') {
        this.connectionFailure(error);
        return;
      }
      if (automaticRoute && current()) {
        this.routePreferences.defer(transport, routeKey);
        if (this.routeCandidates(profile).some((route: MeshRouteCandidate): boolean =>
          !this.routePreferences.isDeferred(transport, canonicalUrlKey(route.url)))) {
          this.error = 'offline';
          this.scheduleReconnect();
          return;
        }
      }
      this.connectionFailure(error);
    };
    let defaultOwner = '';
    const probe = new HubTransport(new EndpointConfig(activeAddress, profile.hubId, token, activePin, '', [], proxy, access));
    try {
      const roster = Wire.parse(await probe.request('/api/v1/managers'));
      if (!current()) return;
      defaultOwner = Wire.text(roster, 'default'); this.rosterDefaultId = defaultOwner;
      const managerId = resolveManagerScope(profile.manager, defaultOwner, Wire.rows(roster, 'managers').map((item: Record<string, Object>) => Wire.text(item, 'id')));
      if (managerId !== profile.manager) {
        const canonical = new HubProfile(profile.id, profile.name, profile.baseUrl);
        canonical.manualAddressOrder = profile.manualAddressOrder;
        canonical.addresses = profile.addresses.slice(); canonical.viaAddresses = (profile.viaAddresses || []).slice(); canonical.hubId = profile.hubId; canonical.pin = profile.pin; canonical.manager = managerId;
        this.profiles = this.profiles.map((item: HubProfile) => item.id === canonical.id ? canonical : item);
        await this.selectProfile(canonical); return;
      }
      this.managers = Wire.rows(roster, 'managers').map((item: Record<string,Object>) => ResourceRow.from(item,'manager'));
      this.applyCountsRosterReconcile(this.activeHubKey());
    } catch (error) {
      if (!current()) return;
      // A hub without manager support has one legacy scope. Never downgrade a named manager.
      if (!(error instanceof HttpFailure && error.status === 404 && !profile.manager)) { dialFailure(error as Error); return; }
    } finally { probe.close(); }
    if (!profile.manager && restore) await this.restoreSnapshot(generation, scope);
    if (!current()) return;
    const config = new EndpointConfig(activeAddress, profile.hubId, token, activePin, profile.manager, [], proxy, access);
    const repository = new HubRepository(config, this.local, () => { if (this.owns(generation, scope)) this.unresolvedWrites = this.repository?.mutations?.blocked() || []; }, defaultOwner);
    if (!automaticRoute) this.repository = repository;
    await repository.mutations?.load(); if (!current()) { repository.close(); return; }
    this.unresolvedWrites = repository.mutations?.blocked() || [];
    const confirm = (): boolean => {
      if (!current()) return false;
      this.repository = repository;
      this.routePreferences.prefer(transport, routeKey);
      return true;
    };
    const socket = repository.transport;
    await this.connectHubSocket(socket, profile.hubId, (): boolean =>
      this.owns(generation, scope) && repository.transport === socket,
      automaticRoute ? confirm : undefined, (error: Error): void => {
        if (current()) dialFailure(error);
      });
    if (this.owns(generation, scope)) await this.flushNotification();
  }
  private connectHubSocket(transport: HubTransport, hubId: string, owns: () => boolean,
    confirm: (() => boolean) | undefined, dialFailure: (cause: Error) => void): Promise<boolean> {
    return new Promise<boolean>((resolve) => {
      let confirmed = !confirm, closed = false, onlineSince = 0, readyPublished = false, timer = -1;
      let socketRejectedCompat: HubCompatState | undefined = undefined;
      const cancel = (): void => {
        closed = true;
        finish(false);
        transport.close();
      };
      const finish = (ready: boolean): void => {
        if (timer !== -1) clearTimeout(timer);
        timer = -1;
        if (this.cancelPendingRoute === cancel) this.cancelPendingRoute = undefined;
        resolve(ready);
      };
      const failed = (cause: Error): void => {
        if (closed) return;
        closed = true;
        finish(false);
        if (!owns()) return;
        const traceKey = this.transcriptKey || this.target();
        chatTrace.noteLink(traceKey, 'failed', false, false, cause.message);
        const causeCode = cause instanceof HttpFailure ? cause.code : cause.message;
        const closeCompat = hubCompatFromErrorCode(causeCode) ||
          (typeof transport.getCloseCode === 'function' ? hubCompatFromWsClose(transport.getCloseCode(), transport.getCloseReason()) : undefined);
        const rejectedCompat = closeCompat || socketRejectedCompat;
        if (closeCompat) {
          this.applyHubCompatRejection(closeCompat, cause instanceof HttpFailure ? cause.userMessage : '');
        }
        if (!confirmed) {
          if (rejectedCompat) {
            this.connected = false;
            this.helloGeneration = -1;
            this.applyHubCompatRejection(rejectedCompat);
            this.publishConnectionState();
            chatTrace.noteLinkShown(traceKey, 'failed');
          } else {
            dialFailure(cause);
          }
        } else {
          this.connected = false;
          this.placementReads.disconnect();
          this.privatePlacementReads.disconnect();
          this.helloGeneration = -1;
          if (!rejectedCompat && this.hubCompat !== 'appTooOld') this.hubCompat = 'ok';
          this.stopCenterRecheck();
          // Keep backing off across short-lived sockets.
          if (onlineSince && Date.now() - onlineSince >= 30000) this.reconnectAttempt = 0;
          this.transcript?.clearLive(); this.transcript?.pauseAutoRetry();
          this.clearPendingDecisions(); this.releaseTerminal();
          if (rejectedCompat) {
            this.applyHubCompatRejection(rejectedCompat);
          } else {
            this.connectionFailure(cause);
          }
          this.publishConnectionState();
          chatTrace.noteLinkShown(traceKey, 'failed');
        }
      };
      const ready = (): void => {
        if (readyPublished || !owns()) return;
        readyPublished = true;
        onlineSince = Date.now();
        finish(true);
        const traceKey = this.transcriptKey || this.target();
        chatTrace.noteLink(traceKey, 'connected');
        this.hubSocketReady();
        chatTrace.noteLinkShown(traceKey, 'connected');
      };
      if (confirm) {
        this.cancelPendingRoute = cancel;
        timer = setTimeout((): void => {
          failed(new Error('hub_unavailable'));
          transport.close();
        }, 10000);
      }
      transport.connect((payload: string): void => {
        if (closed || !owns()) return;
        const parsedFrame = Wire.parse(payload);
        const frameType = Wire.text(parsedFrame, 'type');
        const frameErrorCompat = frameType === 'error' ? hubCompatFromErrorCode(Wire.text(parsedFrame, 'code')) : undefined;
        let frameHelloCompat: HubCompatState | undefined = undefined;
        if (frameType === 'hello') {
          const evaluated = evaluateHubCompat({
            protocol: Wire.has(parsedFrame, 'protocol') ? Wire.number(parsedFrame, 'protocol', 0) : undefined,
            min_client_protocol: Wire.has(parsedFrame, 'min_client_protocol') ? Wire.number(parsedFrame, 'min_client_protocol', 0) : undefined,
            min_app_build: Wire.has(parsedFrame, 'min_app_build') ? Wire.number(parsedFrame, 'min_app_build', 0) : undefined
          }, this.appBuildNumber());
          if ((!Wire.text(parsedFrame, 'hub_id') && evaluated !== 'ok') || evaluated === 'appTooOld') {
            frameHelloCompat = evaluated;
          }
        }
        if (frameErrorCompat) socketRejectedCompat = frameErrorCompat;
        else if (frameHelloCompat) socketRejectedCompat = frameHelloCompat;
        if (!confirmed) {
          if (!resolveHelloHubIdentity(payload, hubId).valid) {
            if (frameHelloCompat || frameErrorCompat) {
              this.event(payload);
            }
            return;
          }
          if (!confirm?.()) { cancel(); return; }
          confirmed = true;
          ready();
        }
        this.event(payload);
      }, (state: string, cause?: Error): void => {
        if (state === 'offline' || state === 'closed') failed(cause || new Error('offline'));
        else if (state === 'connecting' && owns() && !closed) chatTrace.noteLink(this.transcriptKey || this.target(), 'connecting');
        else if (confirmed && (state === 'ready' || state === 'online')) ready();
      }).catch((error: Error): void => failed(error));
    });
  }
  private hubSocketReady(): void {
    const wasConnected = this.connected;
    this.connected = true;
    this.stopReconnect();
    this.scheduleCenterRecheck();
    if (!wasConnected) this.notifyModelSyncHooks();
    this.resumeSocketChat(wasConnected);
    this.publishConnectionState();
  }
  private resumeSocketChat(replacedRoute: boolean): void {
    if (this.isChat() && (this.chatVisible || this.decisionsVisible)) {
      const row = this.selected;
      if (this.chatVisible) {
        if (this.transcript && this.transcriptKey === this.target(row) && (replacedRoute || !this.transcript.anchored)) {
          this.transcript.onSocketReconnected().catch((error: Error) => {
            if (!this.itemsPageError) this.failure(error);
          });
          this.refreshDecisions().catch(() => {});
        } else {
          this.loadChat(row).catch((error: Error) => this.failure(error));
        }
      }
      else this.refreshDecisions().catch((error: Error) => this.failure(error));
    }
  }
  private publishConnectionState(): void {
    this.publishDirectory();
    if (!this.detached) nativeLiveView.syncFromModel(this).catch(() => {});
  }
  private closePendingRoute(): void {
    this.cancelPendingRoute?.();
  }
  private async restoreSnapshot(generation: number, scope: string): Promise<void> {
    try {
      const owner = this.heldOwner(), heldRevision = owner.heldRevision(scope);
      const snapshot = decodeSessionSnapshot(await new ChatDraftStore(this.local).readSessionSnapshot(scope));
      // An unreadable snapshot (one stored before it was bounded was cut at 8 MiB) is no snapshot; the next sync replaces it.
      if (!this.owns(generation, scope) || heldRevision !== owner.heldRevision(scope) || !snapshot) return;
      const restored = owner.heldReceipts.filter((receipt: HeldActionReceipt) => receipt.scope !== scope);
      for (const saved of Wire.rows(snapshot, 'heldActions')) {
        const target = Wire.text(saved, 'target'), expected = new HeldAgentMessage();
        expected.id = Wire.text(saved, 'id'); if (!target || !expected.id) continue;
        expected.state = Wire.text(saved, 'state'); expected.line = Wire.text(saved, 'line'); expected.deleteOnly = Wire.bool(saved, 'deleteOnly');
        expected.queued = Wire.bool(saved, 'queued') && expected.state !== 'failed';
        expected.blocker = expected.state === 'failed' ? '' : Wire.text(saved, 'blocker');
        restored.push({ scope: scope, pairing: this.pairingRevision(), target: target, expected: expected, deleted: Wire.bool(saved, 'deleted') });
      }
      owner.heldReceipts = restored;
      this.sessionsReady = Wire.has(snapshot, 'sessions');
      this.sessions = Wire.rows(snapshot, 'sessions').map((data: Record<string, Object>) => this.cachedRow(data, 'session')).filter((row: ResourceRow) => !Wire.bool(row.data(), 'deleted'));
      const restoredSidebar = sanitizeSnapshotSidebarConfig(Wire.text(snapshot, 'sidebarConfig')) || '';
      this.sidebarConfig = restoredSidebar;
      if (this.sidebarConfig) {
        const config=Wire.parse(this.sidebarConfig);
        this.mainId=Wire.text(config,'main'); this.mainMachineId=Wire.text(config,'main_machine_id');
        this.startPageKey = typeof config['start'] === 'string' ? (config['start'] as string) : '';
      }
      this.conversations = Wire.rows(snapshot, 'conversations').map((data: Record<string, Object>) => this.cachedRow(data, 'conversation')).filter((row: ResourceRow) => !Wire.bool(row.data(), 'deleted')); this.publishDirectory();
    } catch (_) { if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
  }
  listedManagers(): ResourceRow[] {
    return this.managers.filter((row: ResourceRow) => !!row.id && !Wire.bool(row.data(), 'hidden'));
  }
  managerCapabilitiesRoster(): HarmonyManagerCapabilitiesEntry[] {
    return this.managers.map((row: ResourceRow): HarmonyManagerCapabilitiesEntry =>
      extractHarmonyManagerCapabilitiesEntry(row.id, row.data())
    );
  }
  managerSupportsCapabilitiesCatalog(managerId?: string): boolean {
    const target = ((managerId !== undefined ? managerId : '') || this.profile.manager || this.rosterDefaultId || '').trim();
    return supportsHarmonyCapabilitiesCatalog(this.managerCapabilitiesRoster(), target);
  }
  managerDisplayName(managerId?: string): string {
    const target = ((managerId !== undefined ? managerId : '') || this.profile.manager || this.rosterDefaultId || '').trim();
    const row = this.managers.find((item: ResourceRow) => item.id.trim() === target);
    if (row) {
      const title = (row.title || Wire.text(row.data(), 'name')).trim();
      if (title) return title;
    }
    return target;
  }
  async refreshManagerRoster(): Promise<void> {
    if (!this.connected && !this.demo) return;
    const generation = this.generation;
    const scope = this.scope();
    const repo = this.repo();
    let rosterDefault = this.rosterDefaultId;
    try {
      const managers = await repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string, Object>) => {
        const def = Wire.text(roster, 'default');
        if (def) rosterDefault = def;
      });
      if (!this.owns(generation, scope)) return;
      this.managers = ResourceRow.reconcile(this.managers, managers);
      this.rosterDefaultId = rosterDefault;
      this.updatePrivatePlacementAvailability();
      this.applyCountsRosterReconcile(this.activeHubKey());
    } catch (_) {
      // Older hubs without /api/v1/managers keep existing roster state.
    }
  }
  async selectListedManager(id: string, sourceScope: string): Promise<void> {
    if (sourceScope !== this.scope() || this.profile.manager === id) return;
    const row = this.listedManagers().find((item: ResourceRow) => item.id === id);
    if (!row || row.isInstallingManager()) return;
    const group = this.profile.id;
    try { await this.selectManager(id); }
    catch (error) {
      if (this.profile.id === group && (this.scope() === sourceScope || this.profile.manager === id)) this.reportError(error as Error);
    }
  }
  async selectManager(id: string): Promise<void> {
    if (this.demo && id === this.profile.manager) return;
    const profile = new HubProfile(this.profile.id, this.profile.name, this.profile.baseUrl);
    profile.addresses = this.profile.addresses.slice(); profile.manualAddressOrder = this.profile.manualAddressOrder; profile.viaAddresses = (this.profile.viaAddresses || []).slice(); profile.hubId = this.profile.hubId; profile.pin = this.profile.pin; profile.manager = id;
    this.profiles = this.profiles.map((item: HubProfile) => item.id === profile.id ? profile : item);
    await this.selectProfile(profile);
  }
  async forgetProfile(id: string): Promise<void> {
    if (this.directoryParent) return this.directoryParent.forgetProfile(id);
    let profile = this.profiles.find((item: HubProfile) => item.id === id);
    if (!profile && this.cleanupProfiles.has(id)) { profile = new HubProfile(id); profile.hubId = this.cleanupProfiles.get(id) || id; }
    if (!profile || this.forgettingProfiles.has(id)) return;
    this.cleanupProfiles.set(id, profile.hubId || id); this.pendingCleanupCount = this.cleanupProfiles.size;
    this.forgettingProfiles.add(id); AssistantViewModel.forgetProfile(id); conversationTopicsStore.forgetHub(id); this.retireViews(id);
    this.retirePairing(id);
    const profileHubId = profile.hubId;
    if (this.profile.id === id || this.profile.hubId !== profileHubId) {
      this.placementReads.forgetHub(profileHubId);
      this.privatePlacementReads.forgetHub(profileHubId);
    }
    const sharedHubElsewhere = !!profileHubId && profileHubId !== id &&
      this.profiles.some((item: HubProfile) => item.id !== id && item.hubId === profileHubId);
    this.backgroundSeenStore.clearHub(id);
    this.clearMainBackgroundForHub(id);
    if (profileHubId && profileHubId !== id && !sharedHubElsewhere) {
      this.backgroundSeenStore.clearHub(profileHubId);
      this.clearMainBackgroundForHub(profileHubId);
    }
    let nextCounts = reduceCountsViews(this.countsViews, { event: 'signedOut', hub: id });
    if (profileHubId && profileHubId !== id && !sharedHubElsewhere) {
      nextCounts = reduceCountsViews(nextCounts, { event: 'signedOut', hub: profileHubId });
    }
    if (nextCounts !== this.countsViews) {
      this.countsViews = nextCounts;
      this.countsRevision++;
    }
    const belongsToHub = (scope: string): boolean => (JSON.parse(scope) as string[])[0] === id;
    this.heldReceipts = this.heldReceipts.filter((receipt: HeldActionReceipt) => !belongsToHub(receipt.scope));
    for (const scope of this.heldRevisions.keys()) if (belongsToHub(scope)) this.heldRevisions.delete(scope);
    this.forgetEpochs.set(id, (this.forgetEpochs.get(id) || 0) + 1);
    if (this.pendingNotification && Wire.text(this.pendingNotification, 'profile') === id) { this.pendingNotification = undefined; this.notificationEpoch++; }
    const remainingOtherHubs = this.profiles.filter((item: HubProfile) => item.id !== id).length;
    if (this.pendingShareHandoff && (this.pendingShareHandoff.targetProfileId === id || this.profile.id === id || (!this.pendingShareHandoff.targetProfileId && remainingOtherHubs === 0))) {
      this.pendingShareHandoff = undefined;
      this.pendingShareHandoffRevision++;
    }
    if (this.pendingShareDraft && (this.pendingShareDraft.profileScope === id || this.profile.id === id || (!this.pendingShareDraft.profileScope && remainingOtherHubs === 0))) {
      this.pendingShareDraft = undefined;
    }
    if (this.pendingShareTodo && (this.pendingShareTodo.targetProfileId === id || this.profile.id === id || (!this.pendingShareTodo.targetProfileId && remainingOtherHubs === 0))) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
      this.pendingShareTodoRevision++;
    }
    if (this.profile.id === id || remainingOtherHubs === 0) {
      this.consumedShareHandoffTokens.clear();
    }
    try {
    if (this.profile.id === id) {
      this.ssh.stop();
      this.stopReconnect(); this.cancelDraftTimer(); this.clearPendingSeen(); this.closeTranscript(); this.releaseTerminal();
      this.repository?.close(); this.repository = undefined; this.generation++; this.selectionGeneration++;
      this.closePendingRoute();
      this.profile = new HubProfile(); this.connected = false; this.selected = new ResourceRow();
      this.publicPlacementRead = undefined;
      this.resetCollaborationRoles();
    this.archives = new SessionArchive();
    this.conversationTrays.clear(); this.conversationTrayRevision++; this.optimisticArchivedSessions.clear();
      this.sendAttempts.clear(); this.feedbackChanged();
      this.sessionsReady = false; this.sessions = []; this.conversations = []; this.machines = []; this.managers = []; this.todos = []; this.knowledge = []; this.inbox = [];
      this.clearPendingDecisions();
      this.clearDelegatedState();
      this.messages = []; this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; this.detail = ''; this.reply = ''; this.mainId = ''; this.mainMachineId = ''; this.sidebarConfig = ''; this.navigationSyncStatus = 'unknown'; this.navigationError = ''; this.startPageKey = ''; this.navAuthoritativeConfig = ''; this.navPendingUpload = false; this.navPagesPendingUpload = false; this.navStartPendingUpload = false; this.todayTokens = 0; this.todayTokensRefreshing = false; this.todayTokensEpoch++; this.resetWidgetMeetings(); this.questionReadsBook.reset(); this.questionReadsRevision++;
      this.unresolvedWrites = []; this.operationState = ''; this.notificationTarget = ''; this.pendingXiaoYiRoute = ''; this.pendingContinuation = ''; this.continuationInspectorOpen = false; this.continuationWorkbenchTab = 0; this.pendingContinuationDraft = undefined; this.draftLoading = false; this.features = []; this.rememberedHubModules = null; this.useHerdrTabName = false; this.agentsDisplaySupported = false; this.keepSeenUnread = false; this.keepSeenUnreadSupported = false; this.hideAgentIntroducedUnread = false; this.hideAgentIntroducedUnreadSupported = false; this.hideAgentIntroducedUnreadSaving = false; this.resetUnreadQuietState(); this.resetMainBackgroundState(true); this.resetPendingSignalState(false); this.agentsDisplaySaving = false; this.agentsDisplayRevision++; this.showBotmux = true; this.showBotmuxSupported = false; this.botmuxOwnerUnionId = undefined; this.turnChangesShown = null; this.turnChangesConfigured = false; this.turnChangesCanWrite = false; this.turnChangesUnsupported = false; this.turnChangesSaving = false; this.turnChangesError = ''; this.turnChangesPendingWrite = undefined; this.turnChangesRevision++; this.conversationOrder = []; this.savedConversationOrder = []; this.conversationArrange.resetPending(); this.initialSessionsListHydrated = false; this.initialHydratedKey = ''; this.refreshStartedWithSessionsList = false; this.helloHydrationKey = ''; this.helloHydrationPromise = undefined; this.nextSuggestionsValue = null; this.nextSuggestionsLoaded = false; this.nextSuggestionsSaving = false; this.nextSuggestionsError = ''; this.nextSuggestionsRevision++;
      this.todosV2Prefs = defaultClientTodosV2Prefs(); this.labsSeen = null; this.todosV2Saving = false; this.todosV2Error = ''; this.timelineHighlights = false; this.timelineHighlightsSupported = false; this.timelineHighlightsSaving = false; this.timelineHighlightsConflict = false; this.timelineHighlightsError = ''; this.timelineHighlightsEventConversation = ''; this.timelineHighlightsRevision++; this.dictationTranscriptionMode = ''; this.dictationTranscriptionExtension = ''; this.dictationTranscriptionReady = false; this.interjectBackground = false; this.interjectBackgroundSupported = false; this.interjectBackgroundSaving = false; this.interjectBackgroundError = ''; this.interjectBackgroundRevision++; this.assistantSettingsRevision++; this.assistantLabsRevision++; this.error = ''; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; this.hubCompatDetail = ''; if (!this.detached) replyTranslationStore.resetAll();
      this.namingAgentKeys = [];
      this.launchDisplayModels.clear();
      this.launchDisplayRevision++;
      this.publishedImageLimits = {};
      this.pushGradingEnabled = undefined;
    }
    this.publishDirectory();
    try { await this.saveCleanup(); } catch (_) { this.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    const forgettingSsh = this.ssh.forget(id);
    const forgettingRecordings = this.context ? KnowledgeRecording.forgetProfile(id, this.context) : Promise.resolve();
    const forgettingLook = deviceLook.forgetHub(id, profile.hubId || id);
    // Retire writes before awaiting credential removal so late callbacks cannot recreate cached content.
    purgeFeedMemoryCacheForHub(this.local as Object, id);
    if (profile.hubId && profile.hubId !== id && !sharedHubElsewhere) {
      purgeFeedMemoryCacheForHub(this.local as Object, profile.hubId);
    }
    const purging = this.local.purgeHub(id);
    const purgingArchive = this.archiveStore.purgeHub(id);
    const purgingDistinctHubArchive = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.archiveStore.purgeHub(profile.hubId)
      : Promise.resolve();
    const purgingLocalAi = this.localAiBridge.purgeHub(id);
    const purgingDistinctLocalAi = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.localAiBridge.purgeHub(profile.hubId)
      : Promise.resolve();
    const purgingConfidentialVault = this.confidentialVault
      ? this.confidentialVault.remove(id)
      : Promise.resolve();
    const purgingDistinctConfidentialVault = this.confidentialVault && profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.confidentialVault.remove(profile.hubId)
      : Promise.resolve();
    const purgingCounts = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.local.remove(this.countsViewsKey(profile.hubId))
      : Promise.resolve();
    this.forgottenProfile = id; this.forgottenEpoch++;
    MutationStore.forgetHub(this.local, id);
    this.offlineOutbox.forgetHub(id);
    const cleanup = await Promise.allSettled([
      forgettingSsh,
      forgettingRecordings,
      forgettingLook,
      purging,
      purgingArchive,
      purgingDistinctHubArchive,
      purgingLocalAi,
      purgingDistinctLocalAi,
      purgingConfidentialVault,
      purgingDistinctConfidentialVault,
      purgingCounts
    ]);
    let cleanupFailed = cleanup.some((result: PromiseSettledResult<void>): boolean => result.status === 'rejected');
    if (this.context) { try { await ChatAttachments.forgetHub(this.context, profile.hubId || id); } catch (_) { cleanupFailed = true; } }
    if (this.context) { try { clearImagePreviews(this.context, profile.hubId || id); } catch (_) { cleanupFailed = true; } }
    try { await nativeNotifications.clear(id); } catch (_) { cleanupFailed = true; }
    if (!this.detached) { nativeLiveView.stopNow(id).catch(() => {}); }
    if (this.context) {
      for (const hook of ClientModel.forgetHooks) {
        try { await hook(id, this.context); } catch (_) {}
      }
      if (!this.detached && (!this.profile.id || this.profile.id === id)) {
        this.resetWidgetMeetings();
        try { await clearWidgetSnapshot(this.context); } catch (_) {}
      }
    }
    try { await this.credentialChange(id, async (): Promise<void> => { await this.vault?.remove(id, true); }); } catch (_) { cleanupFailed = true; }
    this.profiles = this.profiles.filter((item: HubProfile) => item.id !== id); this.workspaceNames.delete(id); this.publishDirectory();
    try { await this.saveProfiles(); } catch (_) { cleanupFailed = true; }
    if (cleanupFailed) { this.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    this.cleanupProfiles.delete(id);
    try { await this.saveCleanup(); }
    catch (_) { this.cleanupProfiles.set(id, profile.hubId || id); this.pendingCleanupCount = this.cleanupProfiles.size; this.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    if (this.cleanupProfiles.size === 0 && this.error === 'cleanup_incomplete') this.error = '';
    } finally { this.forgettingProfiles.delete(id); }
  }
  private applyCountsFrame(payload: string): void {
    const target = this.countsAuthority();
    const hub = target.activeHubKey();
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
      target.persistCountsViews(hub);
      target.notifyStatusHooks();
    }
  }
  private event(payload: string): void {
    try {
      const data = Wire.parse(payload), type = Wire.text(data, 'type');
      if (type === 'hello') {
        this.helloGeneration = -1;
        const hubId = Wire.text(data, 'hub_id');
        if (hubId && hubId !== this.profile.hubId) { this.repository?.close(); this.error = 'identity_changed'; return; }
        const helloCompat = evaluateHubCompat({
          protocol: Wire.has(data, 'protocol') ? Wire.number(data, 'protocol', 0) : undefined,
          min_client_protocol: Wire.has(data, 'min_client_protocol') ? Wire.number(data, 'min_client_protocol', 0) : undefined,
          min_app_build: Wire.has(data, 'min_app_build') ? Wire.number(data, 'min_app_build', 0) : undefined
        }, this.appBuildNumber());
        if (!hubId && helloCompat !== 'ok') {
          this.applyHubCompatRejection(helloCompat);
          return;
        }
        if (hubId && hubId === this.profile.hubId) {
          this.helloHub = hubId; this.helloScope = this.scope(); this.helloGeneration = this.generation;
          this.helloVersion = Wire.text(data, 'server_version'); this.helloFeatures = Wire.strings(data, 'features');
        }
      }
      if (type === 'assistant_settings' && Wire.has(data, 'sidebar')) {
        this.acceptChatTotal(data, ++this.chatTotalSequence, true);
        // A sidebar broadcast carries inventory only. Settings observers would trigger unrelated reads.
        if (Object.keys(data).every((key: string) => ['type', 'manager', 'sidebar', 'event_seq'].includes(key))) return;
      }
      this.workspace?.onEvent(data);
      if (type === 'tool_call') this.deviceEvent?.(payload);
      if ((type === 'urgent_call' || type === 'live_calls' ||
        (type === 'conversation_deleted' && (!Wire.text(data, 'manager') || Wire.text(data, 'manager') === this.profile.manager))) &&
        !this.detached) this.callEvent?.(type, data);
      for (const listener of this.eventListeners) { try { listener(payload, type); } catch (_) {} }
      const historyError = type === 'error' && !!Wire.text(data, 'machine_id') && !!Wire.text(data, 'session_id');
      const transcriptFrame = type === 'items' || type === 'items_replace' || type === 'delta' ||
        type === 'live_tools' || type === 'live' || historyError;
      if (transcriptFrame) {
        this.sideViews.forEach((sv: ClientModel) => {
          if (!sv.retired) sv.transcript?.receive(data);
        });
      }
      if (type === 'interaction' || type === 'interactions' || type === 'interaction_resolved') {
        this.sideViews.forEach((sv: ClientModel) => {
          if (!sv.retired && sv.isChat() && sv.selected.kind === 'session') {
            sv.refreshDecisions().catch(() => {});
          }
        });
      }
      if (type === 'interaction_reanswered') {
        const parsedRe = parseInteractionReansweredEvent(data);
        if (parsedRe) {
          this.sideViews.forEach((sv: ClientModel) => {
            if (!sv.retired) sv.noteReanswered(parsedRe.id, parsedRe.answers);
          });
        }
      }
      if (type === 'hello') {
        this.publishedImageLimits = Wire.object(data, 'image_limits');
        this.features = Wire.strings(data, 'features');
        this.pushGradingEnabled = Wire.has(data, 'push_grading') ? Wire.bool(data, 'push_grading') : undefined;
        const hubKey = this.activeHubKey();
        if (hubKey && !this.features.includes(COUNTS_VIEW_FEATURE)) {
          const auth = this.countsAuthority();
          const cleared = reduceCountsViews(auth.countsViews, { event: 'unsupported', hub: hubKey });
          if (cleared !== auth.countsViews) {
            auth.countsViews = cleared;
            auth.countsRevision++;
            auth.persistCountsViews(hubKey);
          }
        } else if (hubKey) {
          this.applyCountsRosterReconcile(hubKey);
        }
        const compat = evaluateHubCompat({
          protocol: Wire.has(data, 'protocol') ? Wire.number(data, 'protocol', 0) : undefined,
          min_client_protocol: Wire.has(data, 'min_client_protocol') ? Wire.number(data, 'min_client_protocol', 0) : undefined,
          min_app_build: Wire.has(data, 'min_app_build') ? Wire.number(data, 'min_app_build', 0) : undefined
        }, this.appBuildNumber());
        if (compat === 'appTooOld') {
          this.applyHubCompatRejection('appTooOld');
          return;
        }
        this.connected = true; this.error = '';
        this.hubCompat = compat;
        if (compat === 'ok') this.hubCompatDetail = '';
        conversationTopicsStore.reconnect(this);
        if (this.features.length > 0 && this.profile.id) {
          const published = extractPublishedModules(this.features);
          this.rememberedHubModules = published;
          this.local.put(this.hubModulesKey(this.profile.id), serializeStoredHubModules(published)).catch(() => {});
        }
        this.repository?.transport.hello(this.helloFeaturesList());
        const generation = this.generation, scope = this.scope();
        const repo = this.repository;
        if (repo && this.viewerRole === 'full') {
          const transport = repo.transport;
          const current = (): boolean => this.owns(generation, scope) && this.repository === repo &&
            repo.transport === transport && this.connected && this.viewerRole === 'full';
          void this.placementReads.connect(data, this.profile.hubId, async (view: string): Promise<Record<string, Object> | undefined> => {
            const value = current() ? await repo.publicUIPlacements(view) : undefined;
            return current() ? value : undefined;
          }, async (patch: UIPlacementPatch, view: string): Promise<Record<string, Object> | undefined> => {
            const value = current() ? await repo.patchPublicUIPlacements(patch, view) : undefined;
            return current() ? value : undefined;
          });
          this.connectPrivatePlacements(data, repo, current);
        } else {
          this.placementReads.disconnect();
          this.privatePlacementReads.disconnect();
          this.publicPlacementRead = undefined;
        }
        this.reconcileWrites().then(async (): Promise<void> => {
          if (this.owns(generation, scope)) await this.hydrateSessionListAfterHello(generation, scope);
        }).then(async (): Promise<void> => { if (this.owns(generation, scope)) await this.flushNotification(); }).then((): void => { if (this.owns(generation, scope)) void this.drainAutoSendOfflineQueue(); }).catch((error: Error) => { if (this.owns(generation, scope)) this.failure(error); });
      } else if (type === 'counts') {
        this.applyCountsFrame(payload);
      } else if (type === 'push_grading') {
        this.pushGradingEnabled = Wire.bool(data, 'enabled');
      } else if (type === 'sessions_list') {
        const rev = Wire.text(data, 'revision');
        const hydrating = this.helloHydrationPromise && this.helloHydrationKey === JSON.stringify([this.generation, this.scope()]);
        if (!(hydrating && !rev) && !this.repository?.hasSessionRevision(rev)) this.queueRefresh(true);
      } else if (type === 'notify') { if (!this.detached) nativeNotifications.receive(this, data); }
      else if (type === 'fleet') { if (!this.detached) nativeLiveView.receiveFleetEvent(this, data).catch(() => {}); }
      else if (type === 'ui_placements_changed') {
        void this.placementReads.invalidate(data);
        void this.privatePlacementReads.invalidate(data);
      } else if (type === 'assistant_saved_prompts') {
        const owner = this.privatePlacementOwner();
        if (savedPromptsConcernsManager(Wire.text(data, 'manager'), owner.manager_id)) {
          void this.privatePlacementReads.invalidate({ owner });
        }
      }
      else if (type === 'navigation') {
        if (['sidebar_omitted', 'pages', 'start', 'overview', 'hidden', 'hidden_pages'].some((key: string) => Wire.has(data, key))) {
          this.applyNavigationConfig(data, true);
        } else if (this.repository && !this.demo && !this.navPendingUpload && !this.navigationSaving) {
          this.refreshNavigation(this.repository, this.generation, this.scope()).catch(() => {});
        }
      }
      else if (type === 'error' && !historyError) {
        const compat = hubCompatFromErrorCode(Wire.text(data, 'code'));
        if (compat) {
          this.applyHubCompatRejection(compat, Wire.text(data, 'error'));
        }
      }
      else if (transcriptFrame) { this.transcript?.receive(data); } else if (type === 'terminal') {
        if (Wire.text(data, 'machine_id') === this.selected.machine && Wire.text(data, 'session_id') === this.selected.session)
          this.terminalText = (this.terminalText + Wire.text(data, 'data')).slice(-200000);
      } else if (type === 'assistant_starred') {
        this.starredRevision++;
      } else if (type === 'timeline_highlights') {
        this.timelineHighlightsEventConversation = Wire.text(data, 'conversation');
        this.timelineHighlightsRevision++;
      } else if (type === 'assistant_watches') {
        const eventManager = Wire.text(data, 'manager');
        if (assistantWatchesEventMatchesManager(eventManager, this.profile.manager, this.rosterDefaultId)) {
          this.assistantWatchesEventManager = eventManager;
          this.assistantWatchesRevision++;
        }
      } else if (type === 'model_profile') {
        const eventManager = Wire.text(data, 'manager');
        if (this.collaborationRolesEnabledFor(eventManager)) {
          this.refreshLoadedCollaborationRoles();
          this.sideViews.forEach((view: ClientModel) => view.refreshLoadedCollaborationRoles());
        }
      } else if (type === 'assistant_settings') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.collaborationRolesManager()) {
          if (Wire.has(data, 'settings')) this.acceptAssistantSettings(Wire.object(data, 'settings'));
          else this.acceptAssistantSettings(data);
          this.assistantSettingsRevision++;
          this.todoRead.change++;
          if (!this.demo && this.repository) {
            this.refreshAssistantSettings().then((settings: Record<string, Object>) => {
              if (settings['collaboration_roles'] !== true) return;
              this.refreshLoadedCollaborationRoles();
              this.sideViews.forEach((view: ClientModel) => view.refreshLoadedCollaborationRoles());
            }).catch(() => {});
            this.queueRefresh(true);
          }
        }
      } else if (type === 'read_settings') {
        this.assistantSettingsRevision++;
      } else if (type === 'assistant_labs_seen') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.profile.manager) {
          const parsedSeen = parseAssistantLabsSeen(data);
          if (parsedSeen !== null) {
            this.labsSeen = parsedSeen;
            this.assistantSettingsRevision++;
          } else if (!this.demo && this.repository) {
            this.refreshAssistantSettings().catch(() => {});
          }
        }
      } else if (type === 'conversation_topics') {
        const convId = Wire.text(data, 'conversation_id', Wire.text(data, 'conversation'));
        const ver = Wire.number(data, 'version', 0);
        if (convId) conversationTopicsStore.invalidate(this, convId, ver);
      } else if (type === 'interaction_reanswered') {
        const parsedRe = parseInteractionReansweredEvent(data);
        if (parsedRe) this.noteReanswered(parsedRe.id, parsedRe.answers);
      } else if (type === 'assistant_tray' || type === 'conversation_tray') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.profile.manager) {
          const convId = Wire.text(data, 'conversation') || Wire.text(data, 'conversation_id');
          const trayPayload = Wire.has(data, 'tray') ? (data['tray'] as Object | undefined) : (Wire.has(data, 'entries') ? data : undefined);
          if (convId) this.acceptConversationTrayPayload(convId, trayPayload);
        }
      } else if (type === 'conversation_deleted') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.profile.manager) {
          const convId = Wire.text(data, 'conversation_id', Wire.text(data, 'id'));
          if (convId) {
            this.conversationTrays.delete(this.conversationTrayKey(convId));
            this.conversationTrayRevision++;
            this.conversations = this.conversations.filter((row: ResourceRow) => (row.session || row.id) !== convId);
            this.sessions = this.sessions.filter((row: ResourceRow) => !(Wire.bool(row.data(), 'assistant') && (row.session || row.id) === convId));
            if (this.sidebarConfig) {
              const cleaned = JSON.stringify(removeConversationFromSidebarConfig(Wire.parse(this.sidebarConfig), convId));
              if (cleaned !== this.sidebarConfig) this.sidebarConfig = cleaned;
            }
            this.publishDirectory();
          }
          this.queueRefresh(true);
        }
      } else if (['interaction', 'interactions', 'interaction_resolved', 'session', 'sessions', 'sessions_delta', 'item', 'items', 'session_delta', 'todo', 'inbox', 'task_plan', 'assistant_feed', 'managers', 'machines'].includes(type)) {
        if (type === 'interaction' || type === 'interactions') {
          this.attentionReadRevision++;
          this.decisionRefreshSequence++;
          this.rawPendingInteractionsLoaded = false;
          this.pendingSignalsRev++;
          this.refreshMainBackgroundProjection();
        }
        if (type === 'interaction_resolved') {
          const ixObj = Wire.object(data, 'interaction');
          const resolvedId = Wire.text(data, 'id') || Wire.text(ixObj, 'id');
          const resInfo = parseResolutionInfo(data);
          const viaWire = answeredViaToWire(parseAnsweredVia(data['answered_via']));
          if (resolvedId) {
            this.attentionReadRevision++;
            this.decisionRefreshSequence++;
            const matched = this.pendingDecisions.find((item: Decision) => item.id === resolvedId) ||
              (this.decision?.id === resolvedId ? this.decision : undefined) ||
              (Object.keys(ixObj).length > 0 ? decodeInteractionDecision(data) : undefined);
            if (matched && viaWire) {
              const parsedRaw = Wire.parse(matched.raw);
              parsedRaw['answered_via'] = viaWire;
              matched.raw = JSON.stringify(parsedRaw);
            }
            if (matched && resInfo.answered_by === 'assistant') {
              this.keepDelegatedAnswer(matched, resInfo.answered_by, resInfo.reason, resInfo.answers);
            }
            if (matched) matched.status = 'resolved';
            this.pendingDecisions = this.pendingDecisions.filter((item: Decision) => item.id !== resolvedId);
            this.personaQuestions = this.personaQuestions.filter((item: Decision) => item.id !== resolvedId);
            if (this.decision?.id === resolvedId) {
              this.decision = firstBlockingDecision(this.pendingDecisions, this.selected.kind);
            }
            this.rawPendingInteractions = this.rawPendingInteractions.filter((item: Record<string, Object>) => {
              const nested = Wire.object(item, 'interaction');
              const itemId = Wire.text(item, 'id') || Wire.text(nested, 'id');
              return itemId !== resolvedId;
            });
            this.pendingSignalsRev++;
            this.refreshMainBackgroundProjection();
          }
        }
        if (type === 'task_plan') {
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
                this.pendingSignalsRev++;
                this.refreshMainBackgroundProjection();
              }
            }
          }
        }
        if (type === 'inbox') {
          this.inboxRead.change++;
          this.repository?.invalidateInFlightGets?.('/api/v1/inbox');
        }
        if (type === 'todo' || type === 'todos' || type === 'task' || type === 'tasks') {
          this.todoRead.change++;
          this.repository?.invalidateInFlightGets?.('/api/v1/todos');
          this.repository?.invalidateInFlightGets?.('/api/v1/tasks');
        }
        this.queueRefresh(['session','sessions','sessions_delta','session_delta','machines','managers','todo','todos','task','tasks','inbox'].includes(type));
      }
    } catch (_) { this.error = 'failed'; }
  }
  private queueRefresh(background: boolean = false): void {
    const canWait = background && (this.feedTimer === -1 || this.queuedRefreshCanWait);
    this.queuedRefreshCanWait = canWait;
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer);
    const generation = this.generation, scope = this.scope();
    this.feedTimer = setTimeout(() => {
      this.feedTimer = -1;
      // A push may arrive after an in-flight GET already read the previous row.
      Promise.resolve(this.refreshTask).then(async (): Promise<void> => {
        if (!this.owns(generation, scope)) return;
        if (canWait && this.transcript?.readingHistory) { this.heldRefresh = true; return; }
        this.heldRefresh = false; await this.refresh(canWait);
      }).catch((error: Error) => { if (this.owns(generation, scope)) this.failure(error); });
    }, 100);
  }
  private directoryRefreshOnly: boolean = false;
  async refresh(directoryEvent: boolean = false): Promise<void> {
    const owner = JSON.stringify([this.generation, this.scope()]);
    if (this.refreshTask && this.refreshOwner === owner) {
      if (directoryEvent || !this.directoryRefreshOnly) return this.refreshTask;
      await this.refreshTask;
      if (owner === JSON.stringify([this.generation,this.scope()])) await this.refresh();
      return;
    }
    this.directoryRefreshOnly = directoryEvent;
    const task = this.refreshCurrent(directoryEvent); this.refreshTask = task; this.refreshOwner = owner;
    try { await task; } finally { if (this.refreshTask === task) this.refreshTask = undefined; }
  }
  private async refreshCurrent(directoryEvent: boolean = false): Promise<void> {
    if (this.demo && this.demoRepository) { this.refreshDemo(); if (this.isChat() && this.chatVisible) await this.loadChat(this.selected); return; }
    if (!this.connected || !this.repository) return;
    const generation = this.generation, scope = this.scope(), repo = this.repository, owner = this.heldOwner(), heldRevision = owner.heldRevision(scope);
    const transport = repo.transport, membership = new RosterMembershipRead();
    this.rosterMembershipRead = membership;
    let directoryDone = false, assistantDone = false;
    const retireRead = (): void => {
      if (directoryDone && assistantDone && this.rosterMembershipRead === membership) this.rosterMembershipRead = undefined;
    };
    this.busy = true;
    try {
      const startGeneration = this.generation, startScope = this.scope();
      const startAssistantRev = this.assistantSettingsReadRev;
      const startArchiveEpoch = this.optimisticArchiveEpoch;
      const previousSessions = this.sessions, previousChats = this.conversations;
      const paged = this.features.includes('sessions_list');
      this.refreshStartedWithSessionsList = paged;
      const sessionsPromise = repo.sessions(paged);
      const acceptTotal = this.beginChatTotalRead();
      const assistantPromise = repo.call('/api/v1/assistant').then((snapshot: Record<string, Object>): Record<string, Object> => {
        acceptTotal(snapshot);
        if (this.rosterMembershipRead === membership && this.owns(startGeneration, startScope) && this.connected && this.repository === repo && repo.transport === transport &&
            (paged || !this.sessionsReady || this.conversations.length === 0)) {
          this.landAssistantSnapshot(snapshot, true, this.assistantSettingsReadRev === startAssistantRev, membership);
        }
        return snapshot;
      }).finally(() => { assistantDone = true; retireRead(); });
      const fetched = await Promise.all([sessionsPromise, assistantPromise]);
      const sessions = fetched[0], assistant = fetched[1];
      const machines = await repo.machines();
      let managers: ResourceRow[] = [];
      let managersReadOk = false;
      let rosterDefault = this.rosterDefaultId;
      if (this.managers.length || this.features.includes('sessions_manager') || this.features.includes('managers')) {
        try { managers = await repo.list('/api/v1/managers', 'managers', 'manager', false, (roster: Record<string,Object>) => { rosterDefault = Wire.text(roster,'default'); }); managersReadOk = true; }
        catch (error) { if (!(error instanceof HttpFailure) || ![404,501].includes(error.status)) throw error as Error; }
      }
      if (!this.owns(generation, scope) || this.repository !== repo) return;
      if (heldRevision !== owner.heldRevision(scope)) { this.queueRefresh(); return; }
      const liveSessions = this.preserveWithdrawnQueuedSummaries(
        this.sessions,
        this.applyOptimisticArchiveState(sessions.filter((row: ResourceRow) => !Wire.bool(row.data(), 'deleted')))
      );
      liveSessions.forEach((row: ResourceRow) => row.group = this.profile.id); machines.forEach((row: ResourceRow) => row.group = this.profile.id);
      this.sessions = ResourceRow.reconcile(this.sessions, liveSessions);
      this.sessionsReady = true;
      this.machines = ResourceRow.reconcile(this.machines, machines);
      this.managers = ResourceRow.reconcile(this.managers, managers);
      this.rosterDefaultId = rosterDefault;
      if (managersReadOk) {
        this.applyCountsRosterReconcile(this.activeHubKey());
      }
      if (managersReadOk && repo.transport === transport) {
        const carrier = this.managers.find((row: ResourceRow) => row.id === this.placementReads.carrier);
        if (carrier) void this.placementReads.setCarrierAvailable(carrier.id, Wire.bool(carrier.data(), UI_PLACEMENTS_FEATURE));
        this.updatePrivatePlacementAvailability();
      }
      if (!this.detached && this.syncedGeneration !== generation) {
        this.syncedGeneration = generation;
        hilog.info(0x0000, 'PersonaNet', 'initial_sync_complete %{public}s', this.features.includes('sessions_list') ? 'paged' : 'legacy');
      }
      this.updateSendFeedbackSessions(this.sessions);
      this.settleWithdrawnQueuedForSessions(this.sessions);
      this.notifyStatusHooks();
      this.reconcileHeldReceipts(owner, scope, 'session');
      this.publishDirectory();
      if (!this.detached) nativeLiveView.syncFromModel(this).catch(() => {});
      const beforeSelection = this.selected, beforeRaw = beforeSelection.raw, beforeState = beforeSelection.state;
      if (this.selected.kind === 'session') {
        const archived = Wire.bool(this.selected.data(), 'archived');
        const selected = this.cachedSessionByTarget(this.target(this.selected)) ||
          (archived || this.selected.session.includes('@') ? this.sessionFamily(this.selected).find(this.selected) : undefined);
        if (selected) {
          if (!this.selected.matches(selected)) this.selected = selected;
          this.settleWithdrawnQueuedForSessions([selected]);
        }
        else if (archived) this.clearPendingDecisions();
        else { this.selected.raw = JSON.stringify(Wire.payload(['read_only'], [true])); this.selected.state = 'unknown'; this.clearPendingDecisions(); }
        this.reconcileMessageCopies();
      }
      this.landAssistantSnapshot(assistant, false, this.assistantSettingsReadRev === startAssistantRev, membership);
      this.reconcileOptimisticArchiveSnapshot(startArchiveEpoch, liveSessions, this.conversations);
      this.reconcileHeldReceipts(owner, scope, 'conversation');
      this.indexDirectoryArchive();
      if (this.selected.kind === 'conversation') {
        const current = this.conversationByIdCache.get(this.conversations, this.selected.id, this.selected.machine);
        if (current) this.selected = current;
      }
      const heldActions = owner.heldReceipts.filter((receipt: HeldActionReceipt) => receipt.scope === scope)
        .map((receipt: HeldActionReceipt) => this.cachedHeldAction(receipt));
      const revision = repo.sessionListRevision;
      const stamp = revision ? JSON.stringify([generation, revision, heldRevision, heldActions.length, this.sidebarConfig]) : '';
      if (!stamp || stamp !== this.savedSnapshotStamp || previousSessions !== this.sessions || previousChats !== this.conversations) {
        this.savedSnapshotStamp = '';
        const current = (): boolean => this.owns(generation, scope) && owner.heldRevision(scope) === heldRevision;
        try {
          await new ChatDraftStore(this.local).saveSessionSnapshot(scope, this.sessions, this.conversations, heldActions, current, this.sidebarConfig);
          if (current()) this.savedSnapshotStamp = stamp;
        } catch (_) { if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
      }
      const sameSession = this.selected.kind === 'session' && this.selected === beforeSelection &&
        this.selected.raw === beforeRaw && this.selected.state === beforeState;
      const subscribed = directoryEvent && sameSession && this.transcriptKey === this.target() && this.transcript?.canDeferDirectoryRead();
      if (this.isChat() && this.chatVisible && !subscribed) await this.loadChat(this.selected);
      else if (this.isChat() && (this.decisionsVisible || this.chatVisible)) await this.refreshDecisions();
      else this.readInteractionSnapshot().catch(() => {});
      this.refreshPhoneList('todo', repo, generation, scope, false).catch(() => {});
      if (this.section === 2) await this.refreshPhoneList('inbox', repo, generation, scope, true);
      else if (!this.detached) this.refreshPhoneList('inbox', repo, generation, scope, false).catch(() => {});
      this.refreshAgentsDisplay(repo, generation, scope).catch(() => {});
      this.refreshTurnChangesSettings(repo, generation, scope).catch(() => {});
      this.refreshNavigation(repo, generation, scope).catch(() => {});
      this.refreshTodayTokens(repo, generation, scope).catch(() => {});
    } catch (error) { if (this.owns(generation, scope)) this.failure(error as Error); }
    finally {
      directoryDone = true; retireRead();
      if (this.owns(generation, scope)) { this.busy = false; this.publishDirectory(); this.syncSideViews(); }
    }
  }
  private syncViewsAgentsDisplay(profileId: string, supported: boolean, enabled: boolean, keepSeenSupported: boolean = this.keepSeenUnreadSupported, keepSeen: boolean = this.keepSeenUnread): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        view.agentsDisplaySupported = supported;
        view.useHerdrTabName = enabled;
        view.keepSeenUnreadSupported = keepSeenSupported;
        view.keepSeenUnread = keepSeen;
      }
    }
  }
  private anyDisplaySettingSaving(): boolean {
    return this.agentsDisplaySaving || this.hideAgentIntroducedUnreadSaving || this.unreadQuietSaving;
  }
  private unreadQuietDisplayStateView(): UnreadQuietDisplayState {
    return {
      hideBackgroundUnreadSupported: this.hideBackgroundUnreadSupported,
      hideBackgroundUnread: this.hideBackgroundUnread,
      hideRoutineTaskUnreadSupported: this.hideRoutineTaskUnreadSupported,
      hideRoutineTaskUnread: this.hideRoutineTaskUnread,
      unreadQuietOriginsSupported: this.unreadQuietOriginsSupported,
      unreadQuietOrigins: this.unreadQuietOrigins,
      unreadQuietPrefixesSupported: this.unreadQuietPrefixesSupported,
      unreadQuietPrefixes: this.unreadQuietPrefixes,
      unreadSettleHoursSupported: this.unreadSettleHoursSupported,
      unreadSettleHours: this.unreadSettleHours
    };
  }
  private applyHideAgentIntroduced(profileId: string, supported: boolean, enabled: boolean): void {
    if (profileId !== this.profile.id) return;
    this.hideAgentIntroducedUnreadSupported = supported;
    this.broadHideAgentIntroducedUnread = enabled;
    const effective = isAnyQuietUnreadActiveState(this.unreadQuietDisplayStateView(), enabled);
    this.hideAgentIntroducedUnread = effective;
    for (const v of this.views.values()) if (v.profile.id === profileId && !v.retired) {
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
    return isSelectiveOnlyUnreadState(this.unreadQuietDisplayStateView(), this.broadHideAgentIntroducedUnread);
  }
  hasAnyQuietUnreadActive(): boolean {
    return isAnyQuietUnreadActiveState(this.unreadQuietDisplayStateView(), this.broadHideAgentIntroducedUnread);
  }
  hasAnyUnreadQuietSettingsSupported(): boolean {
    return this.hideBackgroundUnreadSupported ||
      this.hideRoutineTaskUnreadSupported ||
      this.unreadQuietOriginsSupported ||
      this.unreadQuietPrefixesSupported ||
      this.unreadSettleHoursSupported;
  }
  private resetUnreadQuietState(): void {
    const empty = emptyUnreadQuietDisplayState();
    this.broadHideAgentIntroducedUnread = false;
    this.hideAgentIntroducedUnread = false;
    this.hideBackgroundUnreadSupported = empty.hideBackgroundUnreadSupported;
    this.hideBackgroundUnread = empty.hideBackgroundUnread;
    this.hideRoutineTaskUnreadSupported = empty.hideRoutineTaskUnreadSupported;
    this.hideRoutineTaskUnread = empty.hideRoutineTaskUnread;
    this.unreadQuietOriginsSupported = empty.unreadQuietOriginsSupported;
    this.unreadQuietOrigins = [];
    this.unreadQuietPrefixesSupported = empty.unreadQuietPrefixesSupported;
    this.unreadQuietPrefixes = [];
    this.unreadSettleHoursSupported = empty.unreadSettleHoursSupported;
    this.unreadSettleHours = 0;
    this.agentsDisplaySaving = false;
    this.hideAgentIntroducedUnreadSaving = false;
    this.unreadQuietSaving = false;
    this.agentsDisplaySaveSeq++;
    this.hideAgentIntroducedSaveSeq++;
    this.unreadQuietSaveSeq++;
  }
  private applyUnreadQuietState(profileId: string, next: UnreadQuietDisplayState): void {
    if (profileId !== this.profile.id) return;
    this.hideBackgroundUnreadSupported = next.hideBackgroundUnreadSupported;
    this.hideBackgroundUnread = next.hideBackgroundUnread;
    this.hideRoutineTaskUnreadSupported = next.hideRoutineTaskUnreadSupported;
    this.hideRoutineTaskUnread = next.hideRoutineTaskUnread;
    this.unreadQuietOriginsSupported = next.unreadQuietOriginsSupported;
    this.unreadQuietOrigins = next.unreadQuietOrigins.slice();
    this.unreadQuietPrefixesSupported = next.unreadQuietPrefixesSupported;
    this.unreadQuietPrefixes = next.unreadQuietPrefixes.slice();
    this.unreadSettleHoursSupported = next.unreadSettleHoursSupported;
    this.unreadSettleHours = next.unreadSettleHours;
    const effective = isAnyQuietUnreadActiveState(next, this.broadHideAgentIntroducedUnread);
    this.hideAgentIntroducedUnread = effective;
    for (const v of this.views.values()) {
      if (v.profile.id === profileId && !v.retired) {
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
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        view.botmuxDisplayModeRevision++;
        view.botmuxDisplayMode = mode;
      }
    }
  }
  private syncViewsShowBotmux(profileId: string, supported: boolean, showBotmux: boolean, ownerUnionId?: string): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        view.showBotmuxSupported = supported;
        view.showBotmux = showBotmux;
        view.botmuxOwnerUnionId = ownerUnionId;
      }
    }
  }
  private syncViewsTurnChanges(profileId: string): void {
    for (const view of this.views.values()) {
      if (view.profile.id === profileId && !view.retired) {
        const prev = view.turnChangesShown;
        view.turnChangesShown = this.turnChangesShown;
        view.turnChangesConfigured = this.turnChangesConfigured;
        view.turnChangesCanWrite = this.turnChangesCanWrite;
        view.turnChangesUnsupported = this.turnChangesUnsupported;
        view.turnChangesError = this.turnChangesError;
        if (prev !== view.turnChangesShown && view.renderedMessages.length > 0) {
          view.publishMessages();
        }
      }
    }
  }
  private persistAgentsDisplayCache(profileId: string): Promise<void> {
    if (this.demo) return Promise.resolve();
    const k: string[] = [], v: Object[] = [];
    if (this.agentsDisplaySupported) { k.push('use_herdr_tab_name'); v.push(this.useHerdrTabName); }
    if (this.keepSeenUnreadSupported) { k.push('keep_seen_unread'); v.push(this.keepSeenUnread); }
    if (this.hideAgentIntroducedUnreadSupported) { k.push('hide_agent_introduced_unread'); v.push(this.broadHideAgentIntroducedUnread); }
    if (this.hideBackgroundUnreadSupported) { k.push('hide_background_unread'); v.push(this.hideBackgroundUnread); }
    if (this.hideRoutineTaskUnreadSupported) { k.push('hide_routine_task_unread'); v.push(this.hideRoutineTaskUnread); }
    if (this.unreadQuietOriginsSupported) { k.push('unread_quiet_origins'); v.push(this.unreadQuietOrigins.slice()); }
    if (this.unreadQuietPrefixesSupported) { k.push('unread_quiet_prefixes'); v.push(this.unreadQuietPrefixes.slice()); }
    if (this.unreadSettleHoursSupported) { k.push('unread_settle_hours'); v.push(this.unreadSettleHours); }
    if (this.showBotmuxSupported) { k.push('show_botmux'); v.push(this.showBotmux); }
    if (this.turnChangesShown !== null && !this.turnChangesUnsupported) { k.push('turn_changes_shown'); v.push(this.turnChangesShown === true); }
    return this.local.put(this.agentsDisplayKey(profileId), k.length ? JSON.stringify(Wire.payload(k, v)) : '{}').catch(() => {});
  }
  dismissAgentIntroducedUnreadHint(): void { this.agentIntroducedUnreadHintDismissed = true; this.local.put('agents-introduced-unread-hint-dismissed', '1').catch(() => {}); }
  /**
   * Effective background-round fold default (#36137): the governed `core/message.background-activity` placement
   * leaf wins (hidden folds, pinned expands); a Hub snapshot without the leaf falls back to
   * `assistant.main_background_folded`, and both absent default to folded.
   */
  backgroundFoldEnabled(): boolean {
    return backgroundActivityFolded(this.publicPlacementRead, this.backgroundFoldFormFactor, this.mainBackgroundFolded);
  }

  /** Update the device form factor used for placement-layer resolution and re-sync the live transcript request. */
  setPlacementFormFactor(formFactor: UIPlacementFormFactor): void {
    if (this.backgroundFoldFormFactor === formFactor) return;
    this.backgroundFoldFormFactor = formFactor;
    this.syncTranscriptBackgroundFold();
  }

  private syncTranscriptBackgroundFold(): void {
    const enabled = this.backgroundFoldEnabled();
    this.transcript?.setBackgroundFoldEnabled?.(enabled);
    // The first sync seeds the value the transcript was constructed with; only a real policy change
    // re-reads the open chat with the new fold_background hint (mirrors Android
    // HubChatRepository.setBackgroundFoldRequest: same value is a no-op, a change dispatches FetchLatest).
    if (this.backgroundFoldApplied === undefined) {
      this.backgroundFoldApplied = enabled;
      return;
    }
    if (this.backgroundFoldApplied === enabled) return;
    this.backgroundFoldApplied = enabled;
    this.reloadOpenChatForBackgroundFold();
  }

  /**
   * Re-fetch the currently open chat after a fold-policy change so the snapshot is rebuilt from the
   * hub's answer: enabling gains server background placeholders, disabling drops them and restores the
   * per-round view. This mirrors Android's existing-session check; a closed chat has no transcript and
   * picks the value up on its next open via the new TranscriptModel.
   */
  private reloadOpenChatForBackgroundFold(): void {
    if (!this.isChat() || !this.transcript) return;
    if (this.transcriptKey !== this.target(this.selected)) return;
    void this.loadChat(this.selected).catch((error: Error) => this.failure(error));
  }

  /**
   * A remote `main_background_folded` edit (another device or a settings tool) can leave the cached
   * governed leaf stale. When the incoming canonical value disagrees with the leaf projected for the
   * current form factor, re-fetch the authoritative placements projection so the leaf cannot mask the
   * new setting. An older Hub without the leaf is already governed by the canonical value and needs no
   * refresh; the caller only invokes this for a value that actually changed, so a local optimistic echo
   * of the same value does not trigger a redundant GET.
   */
  private refreshPlacementsForDivergentBackgroundFold(nextFolded: boolean): void {
    const visibility = backgroundActivityPlacementVisibility(this.publicPlacementRead, this.backgroundFoldFormFactor);
    if (visibility === undefined) return;
    const leafFolded = visibility === 'hidden';
    if (leafFolded === nextFolded) return;
    void this.retryPublicPlacements();
  }

  /**
   * User-facing Fold/Expand write (#36137). A Hub that manages the governed leaf takes the placement PATCH; the
   * server bridge persists the canonical `main_background_folded`. An older Hub without the leaf receives the legacy
   * assistant setting PUT directly. The transcript query switches immediately on the optimistic value. The settings
   * sheet passes its own form factor because the chat shell is at its extraction line budget and does not push it.
   */
  async setBackgroundFolded(folded: boolean, formFactor?: UIPlacementFormFactor): Promise<boolean> {
    if (this.demo) {
      this.mainBackgroundFolded = folded;
      if (formFactor) this.backgroundFoldFormFactor = formFactor;
      this.syncTranscriptBackgroundFold();
      return true;
    }
    if (!this.connected || !this.repository || this.viewerRole !== 'full') return false;
    if (formFactor) this.backgroundFoldFormFactor = formFactor;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const previous = this.mainBackgroundFolded;
    const read = this.publicPlacementRead;
    const patch = read ? backgroundActivityFoldPatch(read, this.backgroundFoldFormFactor, folded) : undefined;
    this.mainBackgroundFolded = folded;
    this.syncTranscriptBackgroundFold();
    try {
      if (patch) {
        await this.placementReads.patch(patch);
      } else {
        const manager = this.profile.manager;
        const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
        const result = await repo.call(path, 'PUT', Wire.payload(['main_background_folded'], [folded]),
          '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
        if (!this.owns(generation, scope) || this.repository !== repo) return false;
        this.acceptAssistantSettings(result, true);
      }
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo) {
        this.mainBackgroundFolded = previous;
        this.syncTranscriptBackgroundFold();
        this.failure(error as Error);
      }
      return false;
    }
  }

  async editConversationHeader(formFactor: UIPlacementFormFactor, id: ConversationHeaderAction, edit: UIPlacementChoice): Promise<void> {
    const read = this.publicPlacementRead;
    if (!read || !this.connected || this.viewerRole !== 'full') return;
    const patch = conversationHeaderPatch(read, formFactor, id, edit);
    if (patch) await this.placementReads.patch(patch);
  }

  async editConversationActions(formFactor: UIPlacementFormFactor, section: 'messages' | 'composer',
    id: string, choice: UIPlacementChoice): Promise<void> {
    const read = this.publicPlacementRead;
    if (!read || !this.connected || this.viewerRole !== 'full') return;
    const patch = conversationPlacementPatch(read, formFactor, section, id, choice);
    if (patch) await this.placementReads.patch(patch);
  }

  async editComposerModelVariant(formFactor: UIPlacementFormFactor, choice: ComposerModelChoice): Promise<void> {
    const read = this.publicPlacementRead;
    if (!read || !this.connected || this.viewerRole !== 'full') return;
    const patch = composerModelVariantPatch(read, formFactor, choice);
    if (patch) await this.placementReads.patch(patch);
  }

  async movePlacement(patch: UIPlacementPatch): Promise<void> {
    if (!this.connected || this.viewerRole !== 'full') return;
    if (patch.owner.kind === 'assistant_private') {
      if (this.activePrivatePlacements()) await this.privatePlacementReads.patch(patch);
    } else {
      await this.placementReads.patch(patch);
    }
  }

  async resetConversationPlacements(formFactor: UIPlacementFormFactor, section: ConversationPlacementSection): Promise<void> {
    const read = this.publicPlacementRead;
    if (!read || !this.connected || this.viewerRole !== 'full') return;
    const patch = conversationPlacementReset(read, formFactor, section);
    if (patch) await this.placementReads.patch(patch);
  }

  async retryPublicPlacements(): Promise<void> {
    await this.placementReads.retry();
  }

  async editSecondaryPlacement(formFactor: UIPlacementFormFactor, section: SecondaryPlacementSection,
    id: string, choice: UIPlacementChoice): Promise<void> {
    const read = this.publicPlacementRead;
    if (!read || !this.connected || this.viewerRole !== 'full') return;
    const patch = secondaryPlacementPatch(read, formFactor, section, id, choice);
    if (patch) await this.placementReads.patch(patch);
  }

  async resetSecondaryPlacements(formFactor: UIPlacementFormFactor, group: SecondaryPlacementGroup): Promise<void> {
    const read = this.publicPlacementRead;
    if (!read || !this.connected || this.viewerRole !== 'full') return;
    const patch = secondaryPlacementReset(read, formFactor, group);
    if (patch) await this.placementReads.patch(patch);
  }

  private privatePlacementOwner(): UIPlacementOwnerRef {
    return { kind: 'assistant_private', hub_scope: this.profile.hubId, manager_id: this.profile.manager };
  }

  private managerSupportsPrivatePlacements(manager: string): boolean {
    const row = this.managers.find((item: ResourceRow) => item.id === manager);
    return !!row && Wire.bool(row.data(), UI_PLACEMENTS_FEATURE);
  }

  private connectPrivatePlacements(hello: Record<string, Object>, repo: HubRepository, connectionCurrent: () => boolean): void {
    // Directory views can have live connections to other assistants. Only the selected assistant owns shortcuts.
    if (this.detached) return;
    const owner = this.privatePlacementOwner();
    const manager = owner.manager_id;
    // The verified owner in hello proves that this Hub routes placements. The roster advertises each private route separately.
    const access: UIPlacementAccess | undefined = manager && publicPlacementAccess(hello, owner.hub_scope) ?
      { owner, available: this.managerSupportsPrivatePlacements(manager) } : undefined;
    const current = (): boolean => connectionCurrent() && this.profile.manager === manager;
    void this.privatePlacementReads.connectOwner(access, async (): Promise<Record<string, Object> | undefined> => {
      const value = current() ? await repo.privateUIPlacements(manager) : undefined;
      return current() ? value : undefined;
    }, async (patch: UIPlacementPatch): Promise<Record<string, Object> | undefined> => {
      const value = current() ? await repo.patchPrivateUIPlacements(manager, patch) : undefined;
      return current() ? value : undefined;
    });
  }

  private updatePrivatePlacementAvailability(): void {
    const manager = this.privatePlacementReads.carrier;
    if (manager) void this.privatePlacementReads.setCarrierAvailable(manager, this.managerSupportsPrivatePlacements(manager));
  }

  activePrivatePlacements(): UIPlacementRead | undefined {
    const read = this.privatePlacementRead, owner = read?.layout.owner;
    return this.connected && this.viewerRole === 'full' && owner?.kind === 'assistant_private' &&
      owner.hub_scope === this.profile.hubId && owner.manager_id === this.profile.manager ? read : undefined;
  }

  async editSavedPromptPlacement(formFactor: UIPlacementFormFactor, id: string, choice: UIPlacementChoice): Promise<void> {
    const read = this.activePrivatePlacements();
    if (!read) return;
    const patch = savedPromptPlacementPatch(read, formFactor, id, choice);
    if (patch) await this.privatePlacementReads.patch(patch);
  }

  async resetSavedPromptPlacements(formFactor: UIPlacementFormFactor, ids: readonly string[]): Promise<void> {
    const generation = this.connectionGeneration(), scope = this.scope();
    let read = this.activePrivatePlacements();
    while (read && this.owns(generation, scope)) {
      const patch = savedPromptPlacementReset(read, formFactor, ids);
      if (!patch || !await this.privatePlacementReads.patch(patch)) return;
      read = this.activePrivatePlacements();
    }
  }

  async retryPrivatePlacements(): Promise<void> {
    await this.privatePlacementReads.retry();
  }

  composerPlacementTarget(): string {
    return JSON.stringify([this.scope(), this.generation, this.selectionGeneration, this.target()]);
  }


  async refreshNavigation(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.demo) return;
    if (this.navPendingUpload) {
      const pages = this.sidebarPagesConfig();
      const sendPages = this.navPagesPendingUpload || !this.navStartPendingUpload;
      try {
        const patch: Record<string, Object> = buildNavigationPutPayload({
          pages: sendPages ? pages : undefined,
          start: this.navStartPendingUpload ? this.startPageKey : (this.startPageKey || undefined)
        }, Wire.parse(this.sidebarConfig), this.supportsSidebarVisibility());
        const pushed = await repo.call('/api/v1/navigation', 'PUT', patch);
        if (!this.owns(generation, scope)) return;
        this.navPendingUpload = false;
        this.navPagesPendingUpload = false;
        this.navStartPendingUpload = false;
        this.applyNavigationConfig(pushed, true);
        return;
      } catch (error) {
        if (!this.owns(generation, scope)) return;
        if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
          this.navPendingUpload = false;
          this.navPagesPendingUpload = false;
          this.navStartPendingUpload = false;
          this.navigationSyncStatus = 'localOnly';
          return;
        }
        if (error instanceof HttpFailure && error.status === 403) {
          this.navPendingUpload = false;
          this.navPagesPendingUpload = false;
          this.navStartPendingUpload = false;
          this.navigationSyncStatus = 'readOnly';
        }
      }
    }
    const seqAtStart = this.navEditSequence;
    try {
      const result = await repo.call('/api/v1/navigation');
      if (!this.owns(generation, scope) || this.navEditSequence !== seqAtStart || this.navPendingUpload) return;
      this.applyNavigationConfig(result, true);
    } catch (error) {
      if (!this.owns(generation, scope)) return;
      if (error instanceof HttpFailure && (error.status === 404 || error.status === 405)) {
        this.navigationSyncStatus = 'localOnly';
      } else if (error instanceof HttpFailure && error.status === 403) {
        this.navigationSyncStatus = 'readOnly';
      }
      /* Older hubs omit /api/v1/navigation; leave existing page visibility untouched. */
    }
  }
  async refreshTodayTokens(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.todayTokensRefreshing || !this.connected) return;
    const tokenEpoch = ++this.todayTokensEpoch;
    this.todayTokensRefreshing = true;
    try {
      let total = 0;
      try {
        const rawDays = await repo.call('/api/v1/usage/days?days=2');
        if (!this.owns(generation, scope) || this.repository !== repo) return;
        total = todayTokensFromUsageDays(rawDays, Date.now());
      } catch (_) {
        total = 0;
      }
      if (total <= 0) {
        try {
          const rawMetrics = await repo.call('/api/v1/metrics');
          if (!this.owns(generation, scope) || this.repository !== repo) return;
          total = todayTokensFromMetrics(rawMetrics);
        } catch (_) {}
      }
      if (!this.owns(generation, scope) || this.repository !== repo) return;
      if (total !== this.todayTokens) {
        this.todayTokens = total;
        if (this.context && !this.detached && this.ready) {
          scheduleWidgetSnapshotSync(this.context, this);
        }
      }
    } finally {
      if (tokenEpoch === this.todayTokensEpoch) {
        this.todayTokensRefreshing = false;
      }
    }
  }
  async refreshAgentsDisplay(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.agentsDisplaySaving || this.hideAgentIntroducedUnreadSaving || this.unreadQuietSaving) return;
    const rev = this.agentsDisplayRevision;
    try {
      const result = await repo.call('/api/v1/agents/display-settings');
      if (!this.owns(generation, scope) || rev !== this.agentsDisplayRevision || this.agentsDisplaySaving || this.hideAgentIntroducedUnreadSaving || this.unreadQuietSaving) return;
      const keepSupported = typeof result['keep_seen_unread'] === 'boolean';
      const keepEnabled = keepSupported ? result['keep_seen_unread'] === true : false;
      this.keepSeenUnreadSupported = keepSupported;
      this.keepSeenUnread = keepEnabled;
      if (typeof result['use_herdr_tab_name'] === 'boolean') {
        const enabled = result['use_herdr_tab_name'] === true;
        this.agentsDisplaySupported = true;
        this.useHerdrTabName = enabled;
        this.syncViewsAgentsDisplay(this.profile.id, true, enabled, keepSupported, keepEnabled);
      } else {
        this.agentsDisplaySupported = false;
        this.useHerdrTabName = false;
        this.syncViewsAgentsDisplay(this.profile.id, false, false, keepSupported, keepEnabled);
      }
      const parsedDisplay = parseAgentsDisplaySettings(result);
      this.showBotmuxSupported = parsedDisplay.showBotmuxSupported;
      this.showBotmux = parsedDisplay.showBotmux;
      this.botmuxOwnerUnionId = parsedDisplay.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(this.profile.id, this.showBotmuxSupported, this.showBotmux, this.botmuxOwnerUnionId);
      const hasHide = typeof result['hide_agent_introduced_unread'] === 'boolean';
      this.applyHideAgentIntroduced(this.profile.id, hasHide, hasHide && result['hide_agent_introduced_unread'] === true);
      this.applyUnreadQuietState(this.profile.id, parseUnreadQuietDisplayState(result));
      if (this.showBotmuxSupported) this.publishDirectory();
      this.persistAgentsDisplayCache(this.profile.id);
    } catch (error) {
      if (error instanceof HttpFailure && [404, 501].includes(error.status) && this.owns(generation, scope) && rev === this.agentsDisplayRevision) {
        this.agentsDisplaySupported = false;
        this.useHerdrTabName = false;
        this.keepSeenUnreadSupported = false;
        this.keepSeenUnread = false;
        this.showBotmuxSupported = false;
        this.showBotmux = true;
        this.botmuxOwnerUnionId = undefined;
        this.syncViewsAgentsDisplay(this.profile.id, false, false, false, false);
        this.syncViewsShowBotmux(this.profile.id, false, true, undefined);
        this.applyHideAgentIntroduced(this.profile.id, false, false);
        this.applyUnreadQuietState(this.profile.id, emptyUnreadQuietDisplayState());
        void this.persistAgentsDisplayCache(this.profile.id);
        this.publishDirectory();
      }
    }
  }
  async setUseHerdrTabName(enabled: boolean): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.useHerdrTabName;
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.agentsDisplaySaveSeq;
    this.agentsDisplaySaving = true;
    this.useHerdrTabName = enabled;
    this.syncViewsAgentsDisplay(profileId, true, enabled, this.keepSeenUnreadSupported, this.keepSeenUnread);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['use_herdr_tab_name'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['use_herdr_tab_name'] === 'boolean' ? result['use_herdr_tab_name'] === true : enabled;
      this.agentsDisplaySupported = true;
      this.useHerdrTabName = acknowledged;
      this.syncViewsAgentsDisplay(profileId, true, acknowledged, this.keepSeenUnreadSupported, this.keepSeenUnread);
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.useHerdrTabName = previous;
        this.syncViewsAgentsDisplay(profileId, true, previous, this.keepSeenUnreadSupported, this.keepSeenUnread);
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.agentsDisplaySaveSeq) this.agentsDisplaySaving = false;
    }
  }
  async setKeepSeenUnread(enabled: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || !this.keepSeenUnreadSupported || this.anyDisplaySettingSaving()) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.keepSeenUnread;
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.agentsDisplaySaveSeq;
    this.agentsDisplaySaving = true;
    this.keepSeenUnread = enabled;
    this.syncViewsAgentsDisplay(profileId, this.agentsDisplaySupported, this.useHerdrTabName, true, enabled);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['keep_seen_unread'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const acknowledged = typeof result['keep_seen_unread'] === 'boolean' ? result['keep_seen_unread'] === true : enabled;
      this.keepSeenUnreadSupported = true;
      this.keepSeenUnread = acknowledged;
      this.syncViewsAgentsDisplay(profileId, this.agentsDisplaySupported, this.useHerdrTabName, true, acknowledged);
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.keepSeenUnread = previous;
        this.syncViewsAgentsDisplay(profileId, this.agentsDisplaySupported, this.useHerdrTabName, true, previous);
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.agentsDisplaySaveSeq) this.agentsDisplaySaving = false;
    }
  }
  async setHideAgentIntroducedUnread(enabled: boolean): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id, rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.hideAgentIntroducedSaveSeq;
    this.hideAgentIntroducedUnreadSaving = true;
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['hide_agent_introduced_unread'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = typeof result['hide_agent_introduced_unread'] === 'boolean' ? result['hide_agent_introduced_unread'] === true : enabled;
      this.applyHideAgentIntroduced(profileId, true, ack);
      this.publishDirectory();
      await this.persistAgentsDisplayCache(profileId);
      return this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) this.failure(error as Error);
      return false;
    } finally {
      if (saveSeq === this.hideAgentIntroducedSaveSeq) this.hideAgentIntroducedUnreadSaving = false;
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
    if (this.demo || !this.connected || !this.repository || this.anyDisplaySettingSaving()) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.unreadQuietDisplayState();
    const rev = ++this.agentsDisplayRevision;
    const saveSeq = ++this.unreadQuietSaveSeq;
    let shouldRefresh = false;
    let serverApplied = false;
    this.unreadQuietSaving = true;
    this.applyUnreadQuietState(profileId, optimistic);
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload([field], [value]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const ack = parseUnreadQuietDisplayState(result);
      if (!hasAckForQuietField(ack, field)) {
        // Do not persist an unconfirmed optimistic value if the hub omitted the target field.
        this.applyUnreadQuietState(profileId, this.withoutQuietFieldSupport(previous, field));
        this.publishDirectory();
        serverApplied = true;
        await this.persistAgentsDisplayCache(profileId).catch(() => {});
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
      this.publishDirectory();
      serverApplied = true;
      await this.persistAgentsDisplayCache(profileId).catch(() => {});
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      shouldRefresh = true;
      // Verify raw wire acknowledgement before lossy display normalization while retaining authoritative display state.
      return doesRawAckMatchQuietField(result, field, value);
    } catch (error) {
      if (!serverApplied && this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.applyUnreadQuietState(profileId, previous);
        this.publishDirectory();
        void this.persistAgentsDisplayCache(profileId).catch(() => {});
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (saveSeq === this.unreadQuietSaveSeq) this.unreadQuietSaving = false;
      if (shouldRefresh && this.owns(generation, scope) && this.repository === repo) {
        this.refresh().catch(() => {});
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
    const clean = UNREAD_QUIET_ORIGINS.filter((item: string) => uniqueInput.has(item));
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
  private landAssistantSnapshot(assistant: Record<string, Object>, immediate: boolean, applySettings: boolean, membership: RosterMembershipRead): void {
    if (applySettings) {
      this.acceptSidebarConfig(assistant);
      this.acceptAssistantSettings(assistant, false, true);
      this.acceptConversationOrder(assistant, true);
    }
    this.mainId = Wire.text(assistant, 'main');
    this.mainMachineId = Wire.text(assistant, 'main_machine_id', Wire.text(assistant, 'machine_id'));
    const conversations = Wire.rows(assistant, 'conversations')
      .filter((data: Record<string, Object>) => !Wire.bool(data, 'deleted'))
      .map((data: Record<string, Object>) => {
        const row = ResourceRow.from(data, 'conversation'); row.group = this.profile.id; row.manager = this.profile.manager;
        if (!row.machine) row.machine = Wire.text(assistant, 'machine_id');
        if (!row.session) row.session = row.id;
        return membership.apply(this.profile.id, this.profile.manager || this.rosterDefaultId, row);
      });
    if (immediate && conversations.length === 0 && this.conversations.length > 0) return;
    this.conversations = ResourceRow.reconcile(this.conversations, this.applyOptimisticArchiveState(conversations));
    membership.publishedRows(this.conversations);
  }
  private async hydrateSessionListAfterHello(generation: number, scope: string): Promise<void> {
    if (!this.owns(generation, scope)) return;
    const paged = this.features.includes('sessions_list');
    if (!paged) {
      await this.refresh();
      return;
    }
    const key = JSON.stringify([generation, scope]);
    if (this.initialSessionsListHydrated && this.initialHydratedKey === key) return;
    if (this.helloHydrationPromise && this.helloHydrationKey === key) {
      return this.helloHydrationPromise;
    }
    const task = (async (): Promise<void> => {
      if (this.refreshTask && this.refreshOwner === key && !this.refreshStartedWithSessionsList) {
        await this.refreshTask.catch(() => {});
      }
      if (!this.owns(generation, scope)) return;
      await this.refresh();
      if (this.owns(generation, scope)) {
        this.initialSessionsListHydrated = true;
        this.initialHydratedKey = key;
      }
    })();
    this.helloHydrationKey = key;
    this.helloHydrationPromise = task;
    try {
      await task;
    } finally {
      if (this.helloHydrationPromise === task) this.helloHydrationPromise = undefined;
    }
  }
  private async loadBotmuxDisplayMode(): Promise<void> {
    const rev = this.botmuxDisplayModeRevision;
    try {
      const saved = await this.local.get(BOTMUX_DISPLAY_MODE_KEY);
      if (rev === this.botmuxDisplayModeRevision && saved) {
        this.botmuxDisplayMode = normalizeBotmuxDisplayMode(saved);
      }
    } catch (_) {}
  }
  async setBotmuxDisplayMode(mode: BotmuxDisplayMode): Promise<void> {
    const next = normalizeBotmuxDisplayMode(mode);
    this.botmuxDisplayModeRevision++;
    this.botmuxDisplayMode = next;
    this.syncViewsBotmuxDisplayMode(this.profile.id, next);
    await this.local.put(BOTMUX_DISPLAY_MODE_KEY, next).catch(() => {});
  }
  async setShowBotmux(enabled: boolean): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository || this.agentsDisplaySaving) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const previous = this.showBotmux;
    const rev = ++this.agentsDisplayRevision;
    this.agentsDisplaySaving = true;
    this.showBotmux = enabled;
    this.syncViewsShowBotmux(profileId, this.showBotmuxSupported, enabled, this.botmuxOwnerUnionId);
    this.publishDirectory();
    try {
      const result = await repo.call('/api/v1/agents/display-settings', 'PUT', Wire.payload(['show_botmux'], [enabled]));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.agentsDisplayRevision) return false;
      const parsed = parseAgentsDisplaySettings(result);
      this.showBotmuxSupported = parsed.showBotmuxSupported || true;
      this.showBotmux = parsed.showBotmuxSupported ? parsed.showBotmux : enabled;
      if (parsed.botmuxOwnerUnionId !== undefined) this.botmuxOwnerUnionId = parsed.botmuxOwnerUnionId;
      this.syncViewsShowBotmux(profileId, this.showBotmuxSupported, this.showBotmux, this.botmuxOwnerUnionId);
      this.publishDirectory();
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.agentsDisplayRevision) {
        this.showBotmux = previous;
        this.syncViewsShowBotmux(profileId, this.showBotmuxSupported, previous, this.botmuxOwnerUnionId);
        this.publishDirectory();
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.agentsDisplayRevision) this.agentsDisplaySaving = false;
    }
  }
  showsTurnChanges(): boolean {
    const row = this.sessionRow();
    const data: Record<string, Object> = row.kind ? row.data() : Wire.parse('{}');
    return canShowTurnChangesCard(
      this.turnChangesShown,
      this.demo,
      this.selected.kind,
      Wire.bool(data, 'assistant'),
      Wire.text(data, 'source_kind'),
      this.selected.session || this.selected.id
    );
  }
  async refreshTurnChangesSettings(repo: HubRepository, generation: number, scope: string): Promise<void> {
    if (this.demo || this.turnChangesSaving || !this.owns(generation, scope)) return;
    const rev = this.turnChangesRevision;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH);
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.turnChangesSaving) return;
      const parsed = parseTurnChangesSettings(result);
      if (!parsed) return;
      const prev = this.turnChangesShown;
      this.turnChangesShown = parsed.shown;
      this.turnChangesConfigured = parsed.configured;
      this.turnChangesCanWrite = parsed.canWrite;
      this.turnChangesUnsupported = false;
      if (this.turnChangesPendingWrite === undefined) this.turnChangesError = '';
      if (prev !== this.turnChangesShown) this.publishMessages();
      this.syncViewsTurnChanges(this.profile.id);
      await this.persistAgentsDisplayCache(this.profile.id);
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision || this.turnChangesSaving) return;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        const prev = this.turnChangesShown;
        this.turnChangesShown = null;
        this.turnChangesConfigured = false;
        this.turnChangesCanWrite = false;
        this.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.turnChangesError = '';
        if (prev !== null) this.publishMessages();
        this.syncViewsTurnChanges(this.profile.id);
        await this.persistAgentsDisplayCache(this.profile.id);
      }
    }
  }
  async setTurnChangesShown(enabled: boolean): Promise<boolean> {
    if (this.demo || this.turnChangesSaving || this.turnChangesUnsupported || !this.turnChangesCanWrite) return false;
    if (!this.connected || !this.repository) {
      this.turnChangesPendingWrite = enabled;
      this.turnChangesError = 'offline';
      this.syncViewsTurnChanges(this.profile.id);
      return false;
    }
    const generation = this.generation, scope = this.scope(), repo = this.repository, profileId = this.profile.id;
    const rev = ++this.turnChangesRevision;
    const previous = this.turnChangesShown;
    this.turnChangesSaving = true;
    this.turnChangesError = '';
    this.turnChangesPendingWrite = enabled;
    try {
      const result = await repo.call(TURN_CHANGES_SETTINGS_PATH, 'PUT', buildTurnChangesSettingsPayload(enabled));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      const parsed = parseTurnChangesSettings(result);
      const nextShown = parsed ? parsed.shown : enabled;
      this.turnChangesShown = nextShown;
      this.turnChangesConfigured = parsed ? parsed.configured : true;
      this.turnChangesCanWrite = parsed ? parsed.canWrite : true;
      this.turnChangesUnsupported = false;
      this.turnChangesPendingWrite = undefined;
      this.turnChangesError = '';
      if (previous !== nextShown) this.publishMessages();
      this.syncViewsTurnChanges(profileId);
      await this.persistAgentsDisplayCache(profileId);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.turnChangesRevision) return false;
      if (error instanceof HttpFailure && isTurnChangesUnsupportedStatus(error.status)) {
        this.turnChangesShown = null;
        this.turnChangesConfigured = false;
        this.turnChangesCanWrite = false;
        this.turnChangesUnsupported = true;
        this.turnChangesPendingWrite = undefined;
        this.turnChangesError = '';
        if (previous !== null) this.publishMessages();
        this.syncViewsTurnChanges(profileId);
        await this.persistAgentsDisplayCache(profileId);
        return false;
      }
      this.turnChangesShown = previous;
      this.turnChangesError = error instanceof HttpFailure
        ? (error.status === 401 || error.status === 403 ? 'permission_denied' : (error.code || 'failed'))
        : 'failed';
      this.syncViewsTurnChanges(profileId);
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.turnChangesRevision) this.turnChangesSaving = false;
    }
  }
  async retryTurnChanges(): Promise<boolean> {
    if (this.turnChangesPendingWrite !== undefined) return this.setTurnChangesShown(this.turnChangesPendingWrite);
    if (!this.repository) return false;
    this.turnChangesError = '';
    await this.refreshTurnChangesSettings(this.repository, this.generation, this.scope());
    return !this.turnChangesError;
  }
  conversationOrderScope(): string {
    return (this.profile.id || '') + '|' + (this.profile.manager || '');
  }
  private syncDisplayedConversationOrder(): void {
    this.conversationOrder = this.conversationArrange.shown(this.conversationOrderScope(), this.savedConversationOrder);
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
    const main = this.mainId, mainMachine = this.mainMachineId, group = this.profile.id, manager = this.profile.manager;
    const open = this.conversations.filter((row: ResourceRow): boolean => {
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
    return sortByConversationOrder(byActivity, this.conversationOrder, (row: ResourceRow): string => row.session || row.id)
      .map((row: ResourceRow): string => row.session || row.id);
  }
  async moveConversation(shown: readonly string[], fromIndex: number, toIndex: number): Promise<boolean> {
    const move = moveConversationIndices(shown, fromIndex, toIndex);
    if (!move) return false;
    const order = afterConversationMove(this.arrangedConversationIds(), this.conversationOrder, move.from, move.to);
    return this.saveConversationOrder(order);
  }
  async stepConversation(id: string, step: -1 | 1, shown: readonly string[]): Promise<boolean> {
    const order = afterConversationStep(this.arrangedConversationIds(), shown, this.conversationOrder, id, step);
    if (!order) return false;
    return this.saveConversationOrder(order);
  }
  async resetConversationOrder(): Promise<string[] | undefined> {
    const before = this.conversationOrder.slice();
    if (before.length === 0) return undefined;
    const ok = await this.saveConversationOrder([]);
    return ok ? before : undefined;
  }
  async saveConversationOrder(order: readonly string[]): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, orderScope = this.conversationOrderScope();
    const manager = this.profile.manager || this.rosterDefaultId || '';
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    this.assistantSettingsReadRev++;
    try {
      const saveTask = this.conversationArrange.save(
        order,
        orderScope,
        async (nextOrder: string[]): Promise<Record<string, Object> | undefined> => {
          const result = await repo.call(path, 'PUT', { 'conversation_order': nextOrder }, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
          if (!this.owns(generation, scope) || this.repository !== repo) throw new Error('stale_owner');
          return result;
        },
        (saved: string[]): void => {
          if (this.owns(generation, scope) && this.conversationOrderScope() === orderScope) {
            this.savedConversationOrder = saved;
            this.assistantSettingsReadRev++;
            this.syncDisplayedConversationOrder();
          }
        }
      );
      this.syncDisplayedConversationOrder();
      const res = await saveTask;
      if (res.outcome === 'superseded') return true;
      if (res.outcome === 'saved' && this.owns(generation, scope) && this.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
      }
      return res.outcome === 'saved';
    } catch (error) {
      if (this.owns(generation, scope) && this.conversationOrderScope() === orderScope) {
        this.syncDisplayedConversationOrder();
        this.refreshAssistantSettings().catch(() => {});
        const msg = (error as Error).message || '';
        this.error = msg === CONVERSATION_ORDER_UNSUPPORTED ? CONVERSATION_ORDER_UNSUPPORTED : 'failed';
      }
      return false;
    }
  }
  clearTimelineHighlightsConflict(): void { this.timelineHighlightsConflict = false; }
  async setTimelineHighlights(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.timelineHighlightsSaving) return false;
    if (!this.timelineHighlightsSupported) return false;
    const expected = this.timelineHighlights;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildTimelineHighlightsTogglePayload(value, expected);
    this.timelineHighlightsSaving = true;
    this.timelineHighlightsError = '';
    this.timelineHighlightsConflict = false;
    this.timelineHighlights = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['timeline_highlights'] !== value) {
        this.timelineHighlights = expected;
        this.timelineHighlightsError = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.timelineHighlights = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.timelineHighlightsConflict = true;
        this.timelineHighlightsError = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.timelineHighlightsError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.timelineHighlightsSaving = false;
    }
  }
  clearIntelligentUIV1Conflict(): void { this.intelligentUIV1Conflict = false; }
  async setIntelligentUIV1(value: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.intelligentUIV1Saving) return false;
    if (!this.intelligentUIV1Supported) return false;
    const expected = this.intelligentUIV1;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildIntelligentUIV1TogglePayload(value, expected);
    this.intelligentUIV1Saving = true;
    this.intelligentUIV1Error = '';
    this.intelligentUIV1Conflict = false;
    this.intelligentUIV1 = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['intelligent_ui_v1'] !== value) {
        this.intelligentUIV1 = expected;
        this.intelligentUIV1Error = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.intelligentUIV1 = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.intelligentUIV1Conflict = true;
        this.intelligentUIV1Error = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.intelligentUIV1Error = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.intelligentUIV1Saving = false;
    }
  }
  clearVisualAnswersDensityConflict(): void { this.visualAnswersDensityConflict = false; }
  async setVisualAnswersDensity(value: VisualAnswersDensity): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.visualAnswersDensitySaving) return false;
    if (!this.visualAnswersDensitySupported) return false;
    const expected = this.visualAnswersDensity;
    if (expected === value) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildVisualAnswersDensityPayload(value, expected);
    this.visualAnswersDensitySaving = true;
    this.visualAnswersDensityError = '';
    this.visualAnswersDensityConflict = false;
    this.visualAnswersDensity = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['visual_answers_density'] !== value) {
        this.visualAnswersDensity = expected;
        this.visualAnswersDensityError = 'failed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.visualAnswersDensity = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        this.visualAnswersDensityConflict = true;
        this.visualAnswersDensityError = 'labs_conflict_notice';
        this.refreshAssistantSettings().catch(() => {});
      } else {
        this.visualAnswersDensityError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.visualAnswersDensitySaving = false;
    }
  }
  private collaborationRolesManager(): string {
    return this.profile.manager || this.collaborationRolesManagerId || this.rosterDefaultId;
  }

  private resolveAssistantManager(explicit: string = ''): string {
    return (explicit || this.profile.manager || this.rosterDefaultId || '').trim();
  }

  private mainBackgroundScopeKey(owner: string = ''): string {
    const hubId = (this.profile.hubId || this.profile.id || '').trim();
    const mgr = this.resolveAssistantManager(owner);
    return hubId && mgr ? hubId + '\u0000' + mgr : '';
  }

  private clearMainBackgroundForHub(hubId: string): void {
    const prefix = (hubId || '').trim() + '\u0000';
    if (!prefix || prefix === '\u0000') return;
    const keys = Array.from(this.mainBackgroundByManager.keys());
    for (let i = 0; i < keys.length; i++) {
      if (keys[i].startsWith(prefix)) this.mainBackgroundByManager.delete(keys[i]);
    }
  }

  private resetMainBackgroundState(clearMap: boolean = true): void {
    const hadMap = clearMap && this.mainBackgroundByManager.size > 0;
    const changed = this.mainBackgroundToNotificationsSupported ||
      this.mainBackgroundToNotifications ||
      this.mainBackgroundOwnerManager !== '' ||
      hadMap;
    this.mainBackgroundToNotificationsSupported = false;
    this.mainBackgroundToNotifications = false;
    this.mainBackgroundOwnerManager = '';
    if (clearMap) this.mainBackgroundByManager.clear();
    if (changed) this.mainBackgroundToNotificationsRev++;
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
    if (this.selected && (this.selected.id || this.selected.session)) {
      if (this.selected.kind === 'conversation') convRows.push(this.selected);
      else sessRows.push(this.selected);
    }
    for (let i = 0; i < this.conversations.length; i++) convRows.push(this.conversations[i]);
    for (let i = 0; i < this.sessions.length; i++) sessRows.push(this.sessions[i]);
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
    if (this.selected && (this.selected.id || this.selected.session)) {
      if (this.selected.kind === 'conversation') convRows.push(this.selected);
      else sessRows.push(this.selected);
    }
    for (let i = 0; i < this.conversations.length; i++) convRows.push(this.conversations[i]);
    for (let i = 0; i < this.sessions.length; i++) sessRows.push(this.sessions[i]);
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
    b.forEach((v: string) => {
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
    baseSet.forEach((pid: string) => candidatePids.add(pid));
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
        aliasSet.forEach((pid: string) => {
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
    candidatePids.forEach((pid: string) => {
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
      this.pendingSignalsRev++;
      this.refreshMainBackgroundProjection();
    }
  }

  activePendingSignalsFor(row: ResourceRow): ActivePendingSignals {
    const convId = (row.id || '').trim();
    const sid = row.session || row.id;
    const rowMgr = this.resolveAssistantManager(row.manager || Wire.text(row.data(), 'manager'));
    const activeToolUseIds = new Set<string>();
    const activeInteractionIds = new Set<string>();
    const activePlanIds = new Set<string>();
    const sideFold = this.features.includes('sessions_side_fold');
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
    const rowTarget = this.target(row);
    for (let i = 0; i < this.pendingDecisions.length; i++) {
      const d = this.pendingDecisions[i];
      if (d.status === 'resolved') continue;
      if (this.pendingDecisionTarget !== rowTarget && d.session !== sid) continue;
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
        storedPlans.forEach((pid: string) => {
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
    candidatePlanIds.forEach((pid: string) => {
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
    for (let i = 0; i < this.todos.length; i++) {
      const todo = this.todos[i];
      const tData = todo.data();
      const tMgr = todo.manager || Wire.text(tData, 'manager');
      if (tMgr && rowMgr && tMgr !== rowMgr) continue;
      const tSid = Wire.text(tData, 'conversation', Wire.text(tData, 'session_id'));
      if (tSid && !matchedPlanConvs.has(tSid)) continue;
      const pid = Wire.text(tData, 'plan_id');
      if (pid && !resolvedPlanIds.has(pid) && Wire.text(tData, 'plan_state') === 'open') activePlanIds.add(pid);
    }
    const rowData = row.data();
    const pendingStateUnknown = !this.demo && (
      !this.rawPendingInteractionsLoaded ||
      ((Wire.number(rowData, 'pending_interactions') > 0 || row.state === 'needs_you') &&
        activeInteractionIds.size === 0 && activeToolUseIds.size === 0)
    );
    return { activeToolUseIds, activeInteractionIds, activePlanIds, pendingStateUnknown };
  }

  mainBackgroundToNotificationsFor(owner: string): boolean {
    if (this.demo) return false;
    const targetMgr = this.resolveAssistantManager(owner);
    if (!targetMgr) return false;
    const scopeKey = this.mainBackgroundScopeKey(targetMgr);
    if (scopeKey && this.mainBackgroundByManager.has(scopeKey)) {
      return this.mainBackgroundByManager.get(scopeKey) === true;
    }
    if (this.mainBackgroundOwnerManager && targetMgr === this.mainBackgroundOwnerManager) {
      return this.mainBackgroundToNotificationsSupported && this.mainBackgroundToNotifications;
    }
    return false;
  }

  mainBackgroundSeenAt(sessionId: string, managerId: string = ''): string {
    const hubId = this.profile.hubId || this.profile.id;
    return this.backgroundSeenStore.mainSeenForSession(hubId, this.resolveAssistantManager(managerId), sessionId);
  }

  unseenMainBackgroundCount(sessionId: string, managerId: string = '', timestamps: readonly string[] = []): number {
    const hubId = this.profile.hubId || this.profile.id;
    return this.backgroundSeenStore.countUnseenTimestamps(hubId, this.resolveAssistantManager(managerId), sessionId, timestamps);
  }

  async markBackgroundActivitySeen(
    surface: 'main' | 'routines',
    observedAt: string,
    sessionId: string = '',
    managerId: string = ''
  ): Promise<boolean> {
    if (this.demo || !this.connected || !this.repository) return false;
    const body = buildBackgroundSeenRequest(surface, observedAt, sessionId);
    if (!body) return false;
    const hubId = this.profile.hubId || this.profile.id;
    const manager = this.resolveAssistantManager(managerId);
    const generation = this.generation;
    const scope = this.scope();
    const repo = this.repository;
    const admits = (): boolean => this.owns(generation, scope) && this.repository === repo && this.connected && !this.demo;
    try {
      const payload = body.session_id
        ? Wire.payload(['surface', 'session_id', 'observed_at'], [body.surface, body.session_id, body.observed_at])
        : Wire.payload(['surface', 'observed_at'], [body.surface, body.observed_at]);
      const result = await repo.call(
        '/api/v1/assistant/notifications/seen',
        'POST',
        payload,
        '',
        admits,
        false,
        undefined,
        false,
        undefined,
        managerHeaderMap(manager)
      );
      if (!admits()) return false;
      const resultManager = Wire.text(result, 'manager').trim();
      if (manager && resultManager && resultManager !== manager) return false;
      const parent = this.directoryParent;
      const syncParent = parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId;
      if (Wire.has(result, 'background_seen')) {
        const merged = parseBackgroundSeen(Wire.object(result, 'background_seen'));
        if (merged && hubId) {
          this.backgroundSeenStore.merge(hubId, manager, merged);
          this.backgroundSeenRev++;
          if (syncParent && parent) {
            parent.backgroundSeenStore.merge(hubId, manager, merged);
            parent.backgroundSeenRev++;
          }
        }
        if (surface === 'main') {
          const ackTs = body.session_id && merged?.main_seen_by_session ? merged.main_seen_by_session[body.session_id] : '';
          return Boolean(ackTs && compareIsoNano(ackTs, body.observed_at) >= 0);
        }
        const ackTs = merged?.routines_seen_at || '';
        return Boolean(ackTs && compareIsoNano(ackTs, body.observed_at) >= 0);
      }
      if (hubId && surface === 'main' && body.session_id) {
        const fallbackMap: Record<string, string> = {};
        fallbackMap[body.session_id] = body.observed_at;
        const patch: BackgroundSeenState = { main_seen_by_session: fallbackMap };
        this.backgroundSeenStore.merge(hubId, manager, patch);
        this.backgroundSeenRev++;
        if (syncParent && parent) {
          parent.backgroundSeenStore.merge(hubId, manager, patch);
          parent.backgroundSeenRev++;
        }
        return true;
      }
      if (hubId && surface === 'routines') {
        const patch: BackgroundSeenState = { routines_seen_at: body.observed_at };
        this.backgroundSeenStore.merge(hubId, manager, patch);
        this.backgroundSeenRev++;
        if (syncParent && parent) {
          parent.backgroundSeenStore.merge(hubId, manager, patch);
          parent.backgroundSeenRev++;
        }
        return true;
      }
      return false;
    } catch (_) {
      return false;
    }
  }

  collaborationRolesEnabledFor(owner: string): boolean {
    return this.collaborationRolesEnabled && this.viewerRole === 'full' &&
      (!owner || owner === this.collaborationRolesManager());
  }

  collaborationRoleDispatchSupported(): boolean {
    return collaborationRoleDispatchSupported(this.collaborationRolesEnabledFor(''), this.collaborationRoleCatalog);
  }

  private clearCollaborationRoleCatalog(): void {
    this.collaborationRolesEpoch++;
    this.collaborationRoleCatalog = null;
    this.collaborationRoleLoading = false;
    this.collaborationRoleWriting = false;
    this.collaborationRoleError = '';
    this.collaborationRoleRefreshPending = false;
  }

  private resetCollaborationRoles(): void {
    this.collaborationRolesSaving = false;
    this.clearCollaborationRolesConflict();
    this.collaborationRolesError = '';
    this.clearCollaborationRoleCatalog();
    this.acceptCollaborationRolesFlag(null, '');
  }

  private acceptCollaborationRolesFlag(flag: boolean | null, managerId: string = this.collaborationRolesManagerId): void {
    const managerChanged = this.collaborationRolesManagerId !== managerId;
    this.collaborationRolesManagerId = managerId;
    this.collaborationRolesSupported = flag !== null;
    if (managerChanged || this.collaborationRolesEnabled !== (flag === true)) {
      this.collaborationRolesEnabled = flag === true;
      if (managerChanged || !this.collaborationRolesEnabled) this.clearCollaborationRoleCatalog();
      this.refreshCollaborationTranscript();
    }
    this.sideViews.forEach((view: ClientModel) => {
      if (view.scope() === this.scope()) view.acceptCollaborationRolesFlag(flag, managerId);
    });
  }

  clearCollaborationRolesConflict(): void {
    this.collaborationRolesConflict = false;
  }

  async setCollaborationRoles(enabled: boolean): Promise<boolean> {
    const repo = this.repository;
    if ((!this.connected && !this.demo) || !repo || this.viewerRole !== 'full' ||
      !this.collaborationRolesSupported || this.collaborationRolesSaving) return false;
    const expected = this.collaborationRolesEnabled;
    if (expected === enabled) return true;
    const generation = this.generation, scope = this.scope(), manager = this.collaborationRolesManager();
    const admits = (): boolean => this.owns(generation, scope) && repo === this.repository &&
      manager === this.collaborationRolesManager();
    this.collaborationRolesSaving = true;
    this.collaborationRolesConflict = false;
    this.collaborationRolesError = '';
    // Retire any read that started before this edit. Activate role requests only on confirmed settings.
    const readRevision = ++this.assistantSettingsReadRev;
    const settingsSeen = this.collaborationRolesSettingsSeen;
    try {
      const path = assistantProfilePathForManager(manager);
      const payload = buildCollaborationRolesTogglePayload(enabled, expected);
      const result = await repo.call(path, 'PUT', payload, '', admits, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!admits()) return false;
      const resultManager = Wire.text(result, 'manager');
      if ((manager && resultManager && manager !== resultManager) || result['collaboration_roles'] !== enabled) {
        this.collaborationRolesError = 'failed';
        void this.refreshAssistantSettings().catch(() => {});
        return false;
      }
      if (readRevision === this.assistantSettingsReadRev && settingsSeen === this.collaborationRolesSettingsSeen) {
        this.assistantSettingsReadRev++;
        this.acceptAssistantSettings(result, true);
        this.assistantSettingsRevision++;
      } else {
        // A settings event can land the result of a second device's edit before this PUT returns.
        await this.refreshAssistantSettings();
        if (!admits()) return false;
        if (!this.collaborationRolesSupported || this.collaborationRolesEnabled !== enabled) {
          this.collaborationRolesConflict = true;
          this.collaborationRolesError = 'labs_conflict_notice';
          return false;
        }
      }
      this.refreshLoadedCollaborationRoles();
      return true;
    } catch (error) {
      if (!admits()) return false;
      this.collaborationRolesConflict = error instanceof HttpFailure && isConfigurationConflict(error.status, error.code);
      this.collaborationRolesError = this.collaborationRolesConflict ? 'labs_conflict_notice' : 'failed';
      void this.refreshAssistantSettings().catch(() => {});
      return false;
    } finally {
      if (this.owns(generation, scope)) this.collaborationRolesSaving = false;
    }
  }

  private roleTransport(repo: HubRepository, admits: () => boolean): CollaborationRoleTransport {
    return (path: string, method: string, body?: Record<string, Object>, manager?: string): Promise<Record<string, Object>> =>
      repo.call(path, method, body || {}, '', admits, false, undefined, false, undefined, managerHeaderMap(manager || ''));
  }

  private collaborationRoleAdmission(repo: HubRepository, manager: string): () => boolean {
    const generation = this.generation, scope = this.scope(), epoch = this.collaborationRolesEpoch;
    return (): boolean => this.connected && this.owns(generation, scope) && this.repository === repo &&
      epoch === this.collaborationRolesEpoch && this.collaborationRolesEnabledFor(manager) &&
      manager === this.collaborationRolesManager();
  }

  private refreshLoadedCollaborationRoles(): void {
    if (this.collaborationRoleCatalog || this.collaborationRoleLoading) void this.loadCollaborationRoles(true);
  }

  async loadCollaborationRoles(force: boolean = false): Promise<void> {
    const repo = this.repository, manager = this.collaborationRolesManager();
    if (!repo || (!force && this.collaborationRoleCatalog)) return;
    const admits = this.collaborationRoleAdmission(repo, manager);
    if (!admits()) return;
    if (this.collaborationRoleLoading || this.collaborationRoleWriting) {
      if (force) this.collaborationRoleRefreshPending = true;
      return;
    }
    this.collaborationRoleLoading = true;
    if (this.collaborationRoleError !== 'collaboration_role_conflict') this.collaborationRoleError = '';
    try {
      const catalog = await readCollaborationRoles(this.roleTransport(repo, admits), manager);
      if (admits() && (!this.collaborationRoleCatalog || catalog.revision >= this.collaborationRoleCatalog.revision)) {
        this.collaborationRoleCatalog = catalog;
      }
    } catch (error) {
      if (admits() && this.collaborationRoleError !== 'collaboration_role_conflict') {
        this.collaborationRoleError = 'failed';
      }
    } finally {
      if (admits()) {
        this.collaborationRoleLoading = false;
        this.flushCollaborationRoleRefresh();
      }
    }
  }

  private flushCollaborationRoleRefresh(): void {
    if (!this.collaborationRoleRefreshPending) return;
    this.collaborationRoleRefreshPending = false;
    void this.loadCollaborationRoles(true);
  }

  async saveCollaborationRole(id: string, input: CollaborationRoleInput): Promise<boolean> {
    return this.writeCollaborationRole((transport: CollaborationRoleTransport, manager: string): Promise<CollaborationRoleCatalog> =>
      putModelRole(transport, manager, id, input));
  }

  async deleteCollaborationRole(id: string, revision: number): Promise<boolean> {
    return this.writeCollaborationRole((transport: CollaborationRoleTransport, manager: string): Promise<CollaborationRoleCatalog> =>
      removeModelRole(transport, manager, id, revision));
  }

  private async writeCollaborationRole(
    write: (transport: CollaborationRoleTransport, manager: string) => Promise<CollaborationRoleCatalog>
  ): Promise<boolean> {
    const repo = this.repository, manager = this.collaborationRolesManager();
    if (!repo || this.collaborationRoleWriting) return false;
    const admits = this.collaborationRoleAdmission(repo, manager);
    if (!admits()) return false;
    this.collaborationRoleWriting = true;
    this.collaborationRoleError = '';
    try {
      const catalog = await write(this.roleTransport(repo, admits), manager);
      if (!admits()) return false;
      if (!this.collaborationRoleCatalog || catalog.revision >= this.collaborationRoleCatalog.revision) {
        this.collaborationRoleCatalog = catalog;
      }
      return true;
    } catch (error) {
      if (!admits()) return false;
      if (error instanceof HttpFailure && error.status === 409) {
        this.collaborationRoleError = 'collaboration_role_conflict';
        this.collaborationRoleRefreshPending = true;
      } else {
        this.collaborationRoleError = error instanceof HttpFailure ? error.userMessage || error.code : 'failed';
      }
      return false;
    } finally {
      if (admits()) {
        this.collaborationRoleWriting = false;
        this.flushCollaborationRoleRefresh();
      }
    }
  }

  acceptAssistantSettings(assistant: Record<string, Object>, confirmedEdit: boolean = false, fullSnapshot: boolean = false): void {
    this.acceptConversationOrder(assistant, fullSnapshot);
    if (fullSnapshot || Wire.has(assistant, 'main_background_folded')) {
      const nextBackgroundFolded = Wire.bool(assistant, 'main_background_folded', true);
      const previousBackgroundFolded = this.mainBackgroundFolded;
      this.mainBackgroundFolded = nextBackgroundFolded;
      this.syncTranscriptBackgroundFold();
      // A real incoming change (the optimistic write already set the same value, so its echo is not a
      // change) that disagrees with the cached governed leaf means the leaf is stale; re-fetch it.
      if (nextBackgroundFolded !== previousBackgroundFolded) {
        this.refreshPlacementsForDivergentBackgroundFold(nextBackgroundFolded);
      }
    }
    const tlSupported = typeof assistant['timeline_highlights'] === 'boolean';
    const nextTimelineHighlights = tlSupported ? assistant['timeline_highlights'] === true : false;
    const nextPrefs = resolveClientTodosV2Prefs(assistant, this.todosV2Prefs);
    const nextSeen = parseAssistantLabsSeen(assistant);
    if (fullSnapshot || Wire.has(assistant, 'collaboration_roles')) {
      this.collaborationRolesSettingsSeen++;
      const previous = this.collaborationRolesSupported ? this.collaborationRolesEnabled : null;
      this.acceptCollaborationRolesFlag(collaborationRolesFlag(assistant, fullSnapshot, previous),
        Wire.text(assistant, 'manager') || this.collaborationRolesManagerId);
    }
    if (fullSnapshot || Wire.has(assistant, 'timeline_highlights') || tlSupported) {
      this.timelineHighlightsSupported = tlSupported;
      this.timelineHighlights = nextTimelineHighlights;
    } else if (!this.timelineHighlightsSupported) {
      this.timelineHighlights = false;
    }
    const parsedInterject = parseInterjectBackground(assistant);
    if (fullSnapshot || Wire.has(assistant, 'interject_background') || parsedInterject !== null) {
      this.interjectBackgroundSupported = parsedInterject !== null;
      this.interjectBackground = parsedInterject === true;
    } else if (!this.interjectBackgroundSupported) {
      this.interjectBackground = false;
    }
    const uiV1Supported = isIntelligentUIV1Supported(assistant);
    const nextUiV1 = resolveIntelligentUIV1Enabled(assistant, false);
    if (fullSnapshot || Wire.has(assistant, 'intelligent_ui_v1') || uiV1Supported) {
      this.intelligentUIV1Supported = uiV1Supported;
      this.intelligentUIV1 = nextUiV1;
    } else if (!this.intelligentUIV1Supported) {
      this.intelligentUIV1 = false;
    }
    const densitySupported = isVisualAnswersDensitySupported(assistant);
    const nextDensity = resolveVisualAnswersDensity(assistant, 'auto');
    if (fullSnapshot || Wire.has(assistant, 'visual_answers_density') || densitySupported) {
      this.visualAnswersDensitySupported = densitySupported;
      this.visualAnswersDensity = nextDensity;
    } else if (!this.visualAnswersDensitySupported) {
      this.visualAnswersDensity = 'auto';
    }
    if (fullSnapshot || Wire.has(assistant, 'dictation_transcription_mode')) {
      this.dictationTranscriptionMode = Wire.text(assistant, 'dictation_transcription_mode');
    }
    if (fullSnapshot || Wire.has(assistant, 'dictation_transcription_extension')) {
      this.dictationTranscriptionExtension = Wire.text(assistant, 'dictation_transcription_extension');
    }
    if (fullSnapshot || Wire.has(assistant, 'dictation_transcription_ready')) {
      this.dictationTranscriptionReady = Wire.bool(assistant, 'dictation_transcription_ready');
    }
    const detachSupported = typeof assistant['main_background_to_notifications'] === 'boolean';
    const mgrKey = this.resolveAssistantManager(Wire.text(assistant, 'manager'));
    const detachScopeKey = this.mainBackgroundScopeKey(mgrKey);
    let selfDetachChanged = false;
    if (fullSnapshot || Wire.has(assistant, 'main_background_to_notifications') || detachSupported) {
      const nextDetach = detachSupported && assistant['main_background_to_notifications'] === true;
      const prevSupported = this.mainBackgroundToNotificationsSupported;
      const prevDetach = this.mainBackgroundToNotifications;
      const prevOwner = this.mainBackgroundOwnerManager;
      const prevMapVal = detachScopeKey ? this.mainBackgroundByManager.get(detachScopeKey) : undefined;
      this.mainBackgroundToNotificationsSupported = detachSupported;
      this.mainBackgroundToNotifications = nextDetach;
      this.mainBackgroundOwnerManager = detachSupported ? mgrKey : '';
      let nextMapVal: boolean | undefined = prevMapVal;
      if (detachSupported && detachScopeKey) {
        this.mainBackgroundByManager.set(detachScopeKey, nextDetach);
        nextMapVal = nextDetach;
      } else if (detachScopeKey && fullSnapshot) {
        this.mainBackgroundByManager.delete(detachScopeKey);
        nextMapVal = undefined;
      }
      if (prevDetach !== nextDetach || prevSupported !== detachSupported || prevOwner !== this.mainBackgroundOwnerManager || prevMapVal !== nextMapVal) {
        this.mainBackgroundToNotificationsRev++;
        selfDetachChanged = true;
      }
    }
    let parsedBgSeen: BackgroundSeenState | undefined = undefined;
    const seenHub = this.profile.hubId || this.profile.id;
    const seenMgr = mgrKey;
    if (Wire.has(assistant, 'background_seen')) {
      parsedBgSeen = parseBackgroundSeen(Wire.object(assistant, 'background_seen'));
      if (parsedBgSeen && seenHub) {
        this.backgroundSeenStore.merge(seenHub, seenMgr, parsedBgSeen);
        this.backgroundSeenRev++;
      }
    }
    if (selfDetachChanged) {
      this.refreshMainBackgroundProjection();
    }
    this.todosV2Prefs = nextPrefs;
    if (nextSeen !== null) this.labsSeen = nextSeen;
    const parent = this.directoryParent;
    if (confirmedEdit && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.assistantSettingsReadRev++;
      parent.todosV2Prefs = this.todosV2Prefs;
      parent.timelineHighlightsSupported = this.timelineHighlightsSupported;
      parent.timelineHighlights = this.timelineHighlights;
      parent.dictationTranscriptionMode = this.dictationTranscriptionMode;
      parent.dictationTranscriptionExtension = this.dictationTranscriptionExtension;
      parent.dictationTranscriptionReady = this.dictationTranscriptionReady;
      parent.interjectBackgroundSupported = this.interjectBackgroundSupported;
      parent.interjectBackground = this.interjectBackground;
      parent.acceptCollaborationRolesFlag(this.collaborationRolesSupported ? this.collaborationRolesEnabled : null,
        this.collaborationRolesManagerId);
      parent.intelligentUIV1Supported = this.intelligentUIV1Supported;
      parent.intelligentUIV1 = this.intelligentUIV1;
      parent.visualAnswersDensitySupported = this.visualAnswersDensitySupported;
      parent.visualAnswersDensity = this.visualAnswersDensity;
      let parentDetachChanged = false;
      if (fullSnapshot || Wire.has(assistant, 'main_background_to_notifications') || detachSupported) {
        const parentPrevSupported = parent.mainBackgroundToNotificationsSupported;
        const parentPrevDetach = parent.mainBackgroundToNotifications;
        const parentPrevOwner = parent.mainBackgroundOwnerManager;
        const parentPrevMapVal = detachScopeKey ? parent.mainBackgroundByManager.get(detachScopeKey) : undefined;
        parent.mainBackgroundToNotificationsSupported = this.mainBackgroundToNotificationsSupported;
        parent.mainBackgroundToNotifications = this.mainBackgroundToNotifications;
        parent.mainBackgroundOwnerManager = this.mainBackgroundOwnerManager;
        let parentNextMapVal: boolean | undefined = parentPrevMapVal;
        if (this.mainBackgroundToNotificationsSupported && detachScopeKey) {
          parent.mainBackgroundByManager.set(detachScopeKey, this.mainBackgroundToNotifications);
          parentNextMapVal = this.mainBackgroundToNotifications;
        } else if (detachScopeKey && fullSnapshot) {
          parent.mainBackgroundByManager.delete(detachScopeKey);
          parentNextMapVal = undefined;
        }
        if (parentPrevDetach !== parent.mainBackgroundToNotifications ||
          parentPrevSupported !== parent.mainBackgroundToNotificationsSupported ||
          parentPrevOwner !== parent.mainBackgroundOwnerManager ||
          parentPrevMapVal !== parentNextMapVal) {
          parent.mainBackgroundToNotificationsRev++;
          parentDetachChanged = true;
        }
      }
      if (parsedBgSeen && seenHub) {
        parent.backgroundSeenStore.merge(seenHub, seenMgr, parsedBgSeen);
        parent.backgroundSeenRev++;
      }
      if (this.labsSeen !== null) parent.labsSeen = this.labsSeen;
      parent.assistantSettingsRevision++;
      if (parentDetachChanged) {
        parent.refreshMainBackgroundProjection();
      }
    }
  }
  async refreshAssistantSettings(): Promise<Record<string, Object>> {
    if ((!this.connected && !this.demo) || !this.repository) return {};
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager || this.rosterDefaultId || '';
    const rev = ++this.assistantSettingsReadRev;
    const acceptTotal = this.beginChatTotalRead();
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const result = await repo.call(path, 'GET', {}, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
    acceptTotal(result);
    if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantSettingsReadRev) return {};
    const resultManager = Wire.text(result, 'manager');
    if (manager && resultManager && resultManager !== manager) return {};
    if (Wire.has(result, 'main') || Wire.has(result, 'leaders') || Wire.has(result, 'pinned_conversations') ||
      Wire.has(result, 'conversation_pins_supported') || Wire.has(result, 'conversation_pins_orthogonal') ||
      Wire.has(result, 'background_supervisor') ||
      Wire.has(result, 'recent_task_chats') || Wire.has(result, 'conversations')) {
      this.acceptSidebarConfig(result);
    }
    this.acceptAssistantSettings(result, false, true);
    this.assistantSettingsRevision++;
    this.todosV2Error = '';
    if (!this.timelineHighlightsConflict) this.timelineHighlightsError = '';
    return result;
  }
  async saveTodosV2AttentionPrefs(patch: Record<string, Object>): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.todosV2Saving || !Object.keys(patch).length) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager;
    const rev = ++this.assistantLabsRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const previous = this.todosV2Prefs;
    this.todosV2Saving = true;
    this.todosV2Error = '';
    this.todosV2Prefs = resolveClientTodosV2Prefs(patch, previous);
    try {
      const result = await repo.call(path, 'PUT', patch, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      this.todoRead.change++;
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.assistantLabsRevision) return false;
      this.todosV2Prefs = previous;
      this.todosV2Error = error instanceof Error ? error.message : 'failed';
      this.failure(error as Error);
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.assistantLabsRevision) this.todosV2Saving = false;
    }
  }
  async markLabsSeen(ids: readonly string[]): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository) return false;
    const known = this.labsSeen || [];
    const missing = ids.filter((id: string) => !!id && !known.includes(id));
    if (!missing.length && this.labsSeen !== null) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager;
    const merged: string[] = known.slice();
    for (const id of ids) { if (id && !merged.includes(id)) merged.push(id); }
    this.labsSeen = merged;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload: Record<string, Object> = {};
    payload['labs_seen'] = merged;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      const confirmed = parseAssistantLabsSeen(result);
      if (confirmed !== null) this.labsSeen = confirmed;
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      return true;
    } catch (_) {
      return false;
    }
  }
  syncNextSuggestions(assistant: Record<string, Object>): void {
    const parsed = parseAssistantNextSuggestions(assistant);
    if (parsed !== null) {
      this.nextSuggestionsValue = parsed;
      this.nextSuggestionsLoaded = true;
      if (this.demo) this.refreshDemo();
    }
    const parent = this.directoryParent;
    if (parsed !== null && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.nextSuggestionsValue = parsed;
      parent.nextSuggestionsLoaded = true;
      if (parent.demo) parent.refreshDemo();
    }
  }
  async loadNextSuggestions(): Promise<void> {
    if ((!this.connected && !this.demo) || !this.repository || this.nextSuggestionsSaving) return;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const rev = ++this.nextSuggestionsRevision;
    this.nextSuggestionsError = '';
    try {
      const result = await repo.call('/api/v1/assistant');
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.nextSuggestionsRevision) return;
      this.nextSuggestionsValue = parseAssistantNextSuggestions(result);
      this.nextSuggestionsLoaded = true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.nextSuggestionsRevision) {
        this.nextSuggestionsError = error instanceof Error ? error.message : 'failed';
      }
    }
  }
  async setNextSuggestions(enabled: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || this.nextSuggestionsValue === null || this.nextSuggestionsSaving) return false;
    const previous = this.nextSuggestionsValue;
    if (previous === enabled) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const rev = ++this.nextSuggestionsRevision;
    this.nextSuggestionsSaving = true;
    this.nextSuggestionsError = '';
    this.nextSuggestionsValue = enabled;
    try {
      const result = await repo.call('/api/v1/assistant', 'PUT', buildNextSuggestionsPayload(enabled));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.nextSuggestionsRevision) return false;
      const authoritative = resolveAuthoritativeNextSuggestions(result, enabled);
      this.nextSuggestionsValue = authoritative;
      this.nextSuggestionsLoaded = true;
      if (this.demo) this.refreshDemo();
      return authoritative === enabled;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.nextSuggestionsRevision) {
        this.nextSuggestionsValue = previous;
        this.nextSuggestionsError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.nextSuggestionsRevision) this.nextSuggestionsSaving = false;
    }
  }
  syncInterjectBackground(assistant: Record<string, Object>): void {
    const parsed = parseInterjectBackground(assistant);
    if (parsed !== null) {
      this.interjectBackgroundSupported = true;
      this.interjectBackground = parsed;
    }
    const parent = this.directoryParent;
    if (parsed !== null && parent && parent.scope() === this.scope() && parent.profile.hubId === this.profile.hubId) {
      parent.interjectBackgroundSupported = true;
      parent.interjectBackground = parsed;
      parent.assistantSettingsRevision++;
    }
  }
  async setInterjectBackground(enabled: boolean): Promise<boolean> {
    if ((!this.connected && !this.demo) || !this.repository || !this.interjectBackgroundSupported || this.interjectBackgroundSaving) return false;
    const previous = this.interjectBackground;
    if (previous === enabled) return true;
    const generation = this.generation, scope = this.scope(), repo = this.repository, manager = this.profile.manager;
    const rev = ++this.interjectBackgroundRevision;
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    this.interjectBackgroundSaving = true;
    this.interjectBackgroundError = '';
    this.interjectBackground = enabled;
    try {
      const result = await repo.call(path, 'PUT', buildInterjectBackgroundPayload(enabled), '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.owns(generation, scope) || this.repository !== repo || rev !== this.interjectBackgroundRevision) return false;
      if (!confirmInterjectBackgroundResponse(result, enabled, manager)) {
        this.interjectBackground = previous;
        this.interjectBackgroundError = 'follow_up_toggle_unconfirmed';
        return false;
      }
      this.acceptAssistantSettings(result, true);
      this.assistantSettingsRevision++;
      if (this.demo) this.refreshDemo();
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo && rev === this.interjectBackgroundRevision) {
        this.interjectBackground = previous;
        this.interjectBackgroundError = error instanceof Error ? error.message : 'failed';
        this.failure(error as Error);
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && rev === this.interjectBackgroundRevision) this.interjectBackgroundSaving = false;
    }
  }
  private async refreshPhoneList(kind: string, repo: HubRepository, generation: number, scope: string, force: boolean): Promise<void> {
    const state = kind === 'todo' ? this.todoRead : this.inboxRead;
    const change = state.change, key = JSON.stringify([generation, scope, change]);
    if (key === state.pendingKey && state.pending) return state.pending;
    if (!force && key === state.snapshot) return;
    state.pendingKey = key;
    const read = kind === 'todo' ? repo.todos() : repo.inbox();
    state.pending = read.then((rows: ResourceRow[]) => {
      if (!this.owns(generation, scope) || state.change !== change) return;
      if (kind === 'todo') {
        this.todos = rows;
        this.syncSelectedFromResourceRows('todo', rows);
        if (this.activeResourceListKind === 'todo') {
          this.commitResourceRows(rows, 'todo', false);
        } else {
          this.reconcileCommittedResourceRows('todo', rows);
        }
        this.pendingSignalsRev++;
        this.refreshMainBackgroundProjection();
      } else {
        this.inbox = rows;
        this.syncSelectedFromResourceRows('inbox', rows);
        if (this.activeResourceListKind === 'inbox') {
          this.commitResourceRows(rows, 'inbox', false);
        } else {
          this.reconcileCommittedResourceRows('inbox', rows);
        }
      }
      state.snapshot = key;
    }).finally(() => {
      if (state.pendingKey === key) { state.pending = undefined; state.pendingKey = ''; }
    });
    return state.pending;
  }
  async refreshTodosSnapshot(force: boolean = true): Promise<ResourceRow[]> {
    if (!this.connected || this.demo) return this.todos;
    await this.refreshPhoneList('todo', this.repo(), this.generation, this.scope(), force);
    return this.todos;
  }
  async refreshInboxSnapshot(force: boolean = true): Promise<ResourceRow[]> {
    if (!this.connected || this.demo) return this.inbox;
    await this.refreshPhoneList('inbox', this.repo(), this.generation, this.scope(), force);
    return this.inbox;
  }
  phoneTodoBadge(): number {
    if (!this.connected) return 0;
    const auth = this.countsAuthority();
    const hub = this.activeHubKey();
    const canonical = canonicalTodosNeedsYouCount(auth.countsViews, hub, auth.features, auth.countsRosterEntries(), this.profile.manager);
    if (canonical !== undefined) return canonical;
    return this.todos.filter((row: ResourceRow): boolean =>
      (!row.manager || row.manager === this.profile.manager) && !row.isDone() && !Wire.bool(row.data(), 'quiet')).length;
  }
  async openMain(): Promise<ResourceRow> {
    const generation = this.generation, scope = this.scope(), repository = this.repository;
    await this.refresh();
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    let row = this.conversations.find((item: ResourceRow) => item.id === this.mainId && (!this.mainMachineId || item.machine === this.mainMachineId));
    if (!row) {
      const token = this.startGate.tryAcquire(scope, 'typed');
      if (token === 0) throw new Error('start_in_progress');
      try {
        row = await this.repo().newConversation(true, util.generateRandomUUID());
        if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
        row.group = this.profile.id;
        await this.refresh();
      } finally {
        this.startGate.release(scope, token);
      }
    }
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    if (!row.title) row.title = tr('main_chat'); await this.select(row);
    if (!this.owns(generation, scope) || this.selected.key() !== row.key()) throw new Error('request_updated'); return row;
  }
  eligibleLaunchComputers(): AssistantLaunchComputer[] {
    const pool = this.machines.length > 0 ? this.machines : this.directoryMachines;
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
    return eligibleAssistantLaunchComputers(mapped, this.profile.manager, this.mainMachineId);
  }
  isNewConversation(): boolean {
    return this.newConversationSelection === this.selectionGeneration && !this.messages.length && this.selected.id !== this.mainId;
  }
  async newConversation(machineId: string = ''): Promise<ResourceRow> {
    const generation = this.generation, scope = this.scope(), repository = this.repo();
    const token = this.startGate.tryAcquire(scope, 'typed');
    if (token === 0) throw new Error('start_in_progress');
    let row: ResourceRow;
    try {
      row = await repository.newConversation(false, util.generateRandomUUID(), machineId);
      if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
      if (!row.title) row.title = tr('new_chat'); row.group = this.profile.id; await this.refresh();
    } finally {
      this.startGate.release(scope, token);
    }
    if (!this.owns(generation, scope) || this.repository !== repository) throw new Error('request_updated');
    await this.select(row);
    if (!this.owns(generation, scope) || this.selected.key() !== row.key()) throw new Error('request_updated');
    this.newConversationSelection = this.selectionGeneration;
    return row;
  }

  /**
   * Opens an idle assistant conversation via call-first start (`{ prompt: "" }`),
   * adopting it into the session list while selecting it only if `wanted()` still holds.
   */
  async openConversationForCall(
    main: boolean,
    machineId: string = '',
    options?: CallFirstStartOptions,
    wanted?: () => boolean
  ): Promise<ResourceRow | undefined> {
    const generation = this.generation, scope = this.scope(), repository = this.repo();
    const opId = (options?.deferStartId || '').trim() || util.generateRandomUUID();
    const row = await repository.newConversation(main, opId, machineId, options);
    if (!this.owns(generation, scope) || this.repository !== repository) return undefined;
    if (!row.title) row.title = tr(main ? 'main_chat' : 'new_chat');
    row.group = this.profile.id;
    await this.refresh();
    if (!this.owns(generation, scope) || this.repository !== repository) return undefined;
    if (wanted && !wanted()) {
      return row;
    }
    await this.select(row);
    if (!this.owns(generation, scope) || this.selected.key() !== row.key()) return row;
    if (!main) this.newConversationSelection = this.selectionGeneration;
    return row;
  }
  async fetchAssistantLeaders(): Promise<AssistantLeaderInfo[]> {
    if ((!this.connected && !this.demo) || !this.repository) return [];
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const raw = await repo.assistantLeaders();
    if (!this.owns(generation, scope) || this.repository !== repo) return [];
    return parseAssistantLeadersResponse(raw);
  }
  async switchConversationsBatch(options: ConversationSwitchesRequestOptions): Promise<ConversationSwitchReport | undefined> {
    if ((!this.connected && !this.demo) || !this.repository) return undefined;
    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const body = buildConversationSwitchesPayload(options);
    const raw = await repo.switchConversationsBatch(body, util.generateRandomUUID());
    if (!this.owns(generation, scope) || this.repository !== repo) return undefined;
    const report = parseConversationSwitchReport(raw);
    if (!options.preview) {
      if (this.demo) this.refreshDemo();
      else this.queueRefresh(true);
    }
    return report;
  }
  async openNotification(target: Record<string, Object>): Promise<void> {
    const id = Wire.text(target, 'profile'), manager = Wire.text(target, 'manager'), machine = Wire.text(target, 'machine'), session = Wire.text(target, 'session');
    if ([id, manager, machine, session].some((value: string) => value.length > 256) || !id || !machine || !session) return;
    const isDemoTarget = this.demo && id === this.profile.id;
    const saved = isDemoTarget ? this.profile : this.profiles.find((item: HubProfile) => item.id === id);
    if (!saved) return;
    this.pendingNotification = Wire.payload(['profile', 'manager', 'machine', 'session'], [id, manager, machine, session]);
    this.notificationEpoch++;
    if (!this.foreground) return;
    if (!isDemoTarget && (this.profile.id !== id || this.profile.manager !== manager || !this.connected)) {
      const profile = new HubProfile(saved.id, saved.name, saved.baseUrl); profile.addresses = saved.addresses.slice(); profile.manualAddressOrder = saved.manualAddressOrder; profile.viaAddresses = (saved.viaAddresses || []).slice(); profile.hubId = saved.hubId; profile.pin = saved.pin; profile.manager = manager;
      await this.selectProfile(profile, this.profile.id === id && this.profile.manager === manager, true);
    }
    await this.flushNotification();
  }
  private makeResolvedSessionRow(entry: Record<string, Object>, fallbackArchived: boolean = false): ResourceRow {
    const data: Record<string, Object> = Wire.record(JSON.parse(JSON.stringify(entry)) as Object);
    if (fallbackArchived && !Wire.has(data, 'archived')) data['archived'] = true;
    const isAssistant = Wire.bool(data, 'assistant');
    const row = ResourceRow.from(data, isAssistant ? 'conversation' : 'session');
    row.group = this.profile.id;
    if (!row.manager) row.manager = this.profile.manager;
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
    const inMemory = this.conversations.concat(this.sessions).concat(this.archives.rows)
      .find((item: ResourceRow) => item.machine === machine && (item.session || item.id) === session);
    if (inMemory) return inMemory;
    if (!this.connected || !this.repository || this.demo) return undefined;

    const generation = this.generation, scope = this.scope(), repo = this.repository;
    const includeArchived = this.features.includes(ARCHIVE_SEARCH_FEATURE);
    if (this.features.includes('sessions_lookup') || includeArchived) {
      try {
        const lookupPath = runtimeSessionExactLookupPath(machine, session, includeArchived);
        const page = await repo.call(lookupPath);
        if (!this.owns(generation, scope)) return undefined;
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

    if (!includeArchived || !this.owns(generation, scope)) return undefined;
    let infoMissing = false;
    try {
      const infoPath = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/info';
      const info = await repo.call(infoPath);
      if (!this.owns(generation, scope)) return undefined;
      if (Wire.bool(info, 'archived') || (Wire.text(info, 'session_id') === session && Wire.text(info, 'machine_id', machine) === machine)) {
        if (!Wire.text(info, 'machine_id')) info['machine_id'] = machine;
        if (!Wire.text(info, 'session_id')) info['session_id'] = session;
        return this.makeResolvedSessionRow(info);
      }
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 404) infoMissing = true;
    }

    if (infoMissing && allowPrefix && isShortArchivedSessionPrefix(session) && this.owns(generation, scope)) {
      try {
        const res = await repo.call('/api/v1/sessions/archived?machine_id=' + segment(machine));
        if (!this.owns(generation, scope)) return undefined;
        const rows = Wire.rows(res, 'sessions').filter((entry: Record<string, Object>) =>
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

  questionReadsFor(row: ResourceRow = this.selected): QuestionReadsSnapshot {
    const _rev = this.questionReadsRevision;
    const mid = row.machine;
    const sid = row.session || row.id;
    return this.questionReadsBook.snapshot(mid, sid);
  }

  async loadQuestionReads(row: ResourceRow = this.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !this.connected || !this.repository) return;
    const repo = this.repository, generation = this.generation, scope = this.scope();
    const transport = (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
      repo.call(path, method, body || {});
    await this.questionReadsBook.load(mid, sid, transport, Date.now());
    if (this.owns(generation, scope) && this.repository === repo) {
      this.questionReadsRevision++;
    }
  }

  async markQuestionAnswersRead(keys: readonly string[], row: ResourceRow = this.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !keys.length) return;
    const repo = this.repository, generation = this.generation, scope = this.scope();
    const transport = repo && this.connected
      ? (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
          repo.call(path, method, body || {})
      : undefined;
    const changed = await this.questionReadsBook.markRead(mid, sid, keys, transport, Date.now());
    if (changed && this.owns(generation, scope)) {
      this.questionReadsRevision++;
    }
  }

  private async flushNotification(): Promise<void> {
    const target = this.pendingNotification, epoch = this.notificationEpoch;
    if (!target || !this.foreground || !this.connected) return;
    const id = Wire.text(target, 'profile'), manager = Wire.text(target, 'manager'), machine = Wire.text(target, 'machine'), session = Wire.text(target, 'session');
    if (this.profile.id !== id || this.profile.manager !== manager || this.forgettingProfiles.has(id)) return;
    const generation = this.generation, scope = this.scope(); this.error = '';
    await this.refresh();
    if (epoch !== this.notificationEpoch || target !== this.pendingNotification || !this.owns(generation, scope) || !this.foreground || !this.connected || this.error) return;
    const row = await this.resolveSessionByIds(machine, session, true);
    if (epoch !== this.notificationEpoch || target !== this.pendingNotification || !this.owns(generation, scope) || !this.foreground || !this.connected) return;
    this.pendingNotification = undefined;
    if (row) this.notificationTarget = JSON.stringify(row); else this.error = 'request_updated';
  }
  private cachedRow(data: Record<string, Object>, kind: string): ResourceRow {
    const row = ResourceRow.from(data, kind); row.group = this.profile.id; row.raw = Wire.text(data, 'raw', '{}'); row.session = Wire.text(data, 'session', row.id); return row;
  }
  private cancelDraftTimer(): void { if (this.draftTimer !== -1) clearTimeout(this.draftTimer); this.draftTimer = -1; }
  sendFeedbackPhase(): string {
    if (!this.sendFeedbackRevision) return '';
    const current = this.sendAttempts.get(this.target());
    const phase = current?.visible(Date.now()) || '';
    // After its own echo, actual running work has its own status line.
    if (phase === 'processing' && current && current.echoSequence >= 0 && this.renderedMessages.some((m: ChatMessage) => m.role === 'work' && m.running)) return '';
    return phase;
  }
  isSendingMessage(id: string): boolean { return this.sendFeedbackPhase() === 'sending' && this.sendAttempts.get(this.target())?.id === id; }
  sendFeedbackWorkHeader(): boolean {
    return this.sendFeedbackPhase() === 'processing' && (this.sendAttempts.get(this.target())?.echoSequence ?? -1) >= 0;
  }
  sendFeedbackStartedAt(): number {
    if (!this.sendFeedbackRevision) return 0;
    const current = this.sendAttempts.get(this.target());
    return current ? (current.startedAt || current.acceptedAt || 0) : 0;
  }
  private feedbackChanged(): void {
    this.sendFeedbackRevision++;
    const current = this.sendAttempts.get(this.target()), now = Date.now();
    const deadline = this.isForegroundChat() && current?.visible(now) === 'processing' ? current.acceptedAt + ChatSendFeedback.acceptedWindow : 0;
    if (deadline === this.feedbackDeadline) return;
    if (this.feedbackTimer !== -1) clearTimeout(this.feedbackTimer);
    this.feedbackTimer = -1; this.feedbackDeadline = deadline;
    if (deadline) this.feedbackTimer = setTimeout(() => { this.feedbackTimer = -1; this.feedbackDeadline = 0; this.feedbackChanged(); }, Math.max(1, deadline-now));
  }
  private makeSendFeedback(row: ResourceRow, entry: ChatOutboxEntry): ChatSendFeedback {
    const current = this.sessionRow(row), data = current.data();
    return new ChatSendFeedback(entry.id, row.machine, row.session || row.id, entry.afterSequence, entry.at,
      Wire.text(data,'status',current.state), Wire.text(data,'failure_reason'), Wire.text(data,'state_since'));
  }
  private updateSendFeedbackSessions(rows: ResourceRow[]): void {
    if (!this.sendAttempts.size) return;
    const now = Date.now();
    for (const target of this.sendAttempts.keys()) {
      const attempt = this.sendAttempts.get(target); if (!attempt) continue;
      if (!attempt.visible(now) && now - Math.max(attempt.acceptedAt,attempt.startedAt) >= ChatSendFeedback.acceptedWindow) {
        this.sendAttempts.delete(target); continue;
      }
      const row = rows.find((r: ResourceRow) => r.machine === attempt.machine && (r.session || r.id) === attempt.session);
      if (row) {
        const data = row.data();
        const wasProcessing = attempt.visible(now) === 'processing';
        attempt.observeSession(Wire.text(data,'status',row.state), Wire.text(data,'failure_reason'), Wire.text(data,'state_since'));
        if (wasProcessing && !attempt.visible(now)) this.endSendFeedback(this.scope(),target,attempt);
      }
    }
    this.feedbackChanged();
  }
  private async endSendFeedback(scope: string, target: string, attempt: ChatSendFeedback): Promise<void> {
    attempt.finish(); this.feedbackChanged();
    try { await new ChatDraftStore(this.local).finishFeedback(scope,attempt.id); } catch (_) {
      if (this.scope() === scope && this.target() === target) this.error = 'cache_unavailable';
    }
  }
  private pendingSeenTimers: Map<string, number> = new Map();
  private clearPendingSeen(key?: string): void {
    if (key !== undefined) {
      const timer = this.pendingSeenTimers.get(key);
      if (timer !== undefined) { clearTimeout(timer); this.pendingSeenTimers.delete(key); }
      return;
    }
    this.pendingSeenTimers.forEach((timer: number) => clearTimeout(timer));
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
    this.sessions = this.sessions.map((item: ResourceRow): ResourceRow => {
      if (!matches(item)) return item;
      changed = true;
      return this.cloneSeenRow(item);
    });
    if (matches(this.selected)) { this.selected = this.cloneSeenRow(this.selected); }
    if (changed) this.publishDirectory();
  }
  /** Marks a session seen when opened: optimistic local update, WS `seen` frame first, HTTP `/seen` fallback (#12583). */
  markSessionSeenOnOpen(row: ResourceRow): void {
    if (!this.sessionNeedsSeen(row)) return;
    const data = row.readData();
    const machine = row.machine || Wire.text(data, 'machine_id');
    const session = row.session || Wire.text(data, 'session_id') || row.id;
    if (!machine || !session) return;
    const generation = this.generation, scope = this.scope(), repo = this.repository, demo = this.demo, demoRepo = this.demoRepository;
    // Capture observed_at from the exact same row snapshot before optimistic seen mutates local state.
    const observedAt = Wire.text(data, 'updated_at');
    this.applyOptimisticSeen(row);
    const seenKey = scope + ':' + machine + '/' + session;
    this.clearPendingSeen(seenKey);
    const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(session) + '/seen';
    const sendHttp = (): void => {
      if (!this.owns(generation, scope)) return;
      if (demo && demoRepo) {
        demoRepo.call(path, 'POST', buildHttpSeenBody(observedAt)).catch(() => {});
        return;
      }
      if (!this.connected || !repo) return;
      repo.call(path, 'POST', buildHttpSeenBody(observedAt)).then((res: Record<string, Object>) => {
        if (res && res['recorded'] === false && this.owns(generation, scope) && this.repository === repo) {
          this.refresh().catch(() => {});
        }
      }).catch(() => {});
    };
    let wsSent = false;
    if (!demo && this.connected && repo) {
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
    const timer = setTimeout(() => {
      this.pendingSeenTimers.delete(seenKey);
      if (!this.owns(generation, scope)) return;
      const current = this.sessions.find((item: ResourceRow) =>
        (item.machine || Wire.text(item.data(), 'machine_id')) === machine &&
        (item.session || Wire.text(item.data(), 'session_id') || item.id) === session);
      if (current) {
        const obsMs = Date.parse(observedAt);
        const curMs = Date.parse(Wire.text(current.readData(), 'updated_at'));
        if (Number.isFinite(obsMs) && Number.isFinite(curMs) && curMs > obsMs) return;
      }
      if (current && !this.sessionNeedsSeen(current) && this.connected && this.owns(generation, scope)) {
        // Optimistic update already cleared local state; confirm over HTTP once if hub hasn't pushed a seen_at yet.
        if (!Wire.text(current.data(), 'seen_at')) sendHttp();
      } else {
        sendHttp();
      }
    }, 4000) as number;
    this.pendingSeenTimers.set(seenKey, timer);
  }
  async select(row: ResourceRow, openConversation: boolean = true, admit?: () => boolean, onChatSelected?: () => void): Promise<void> {
    if (admit && !admit()) return;
    if (row.group && row.group !== this.profile.id || row.manager && row.manager !== this.profile.manager) throw new Error('request_updated');
    const generation = this.generation, scope = this.scope(), selection = ++this.selectionGeneration;
    this.cancelDraftTimer(); await this.persistDraft();
    if (!this.owns(generation, scope) || selection !== this.selectionGeneration || (admit && !admit())) return;
    this.chatVisible = false; this.chatHistoryLoading = false; this.chatVisibilityRevision++;
    this.closeTranscript(); this.releaseTerminal(); this.selected = row; this.messages = []; this.clearPendingDecisions(); this.error = '';
    this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.draftLoading = true;
    this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.operationState = '';
    this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false;
    this.feedbackChanged();
    // The old target is gone. A routed session can paint its own cached history while local delivery is restored.
    const opened = onChatSelected && openConversation && this.isChat() ? this.showConversation(row) : undefined;
    if (opened && onChatSelected) onChatSelected();
    let continuationApplied = false;
    try {
      const saved = await new ChatDraftStore(this.local).read(this.target());
      if (!this.owns(generation, scope) || selection !== this.selectionGeneration) return;
      this.draft = saved.text; this.sourceContext = saved.context; this.draftRevision = saved.revision;
      if (this.pendingContinuationDraft) {
        const pending = this.pendingContinuationDraft;
        const currentScope = this.demo ? 'demo' : this.profile.id;
        const currentManager = this.demo ? '' : this.profile.manager;
        const rowSid = row.session || row.id;
        if (matchesPendingContinuationDraft(pending, currentScope, currentManager, row.machine, rowSid)) {
          this.pendingContinuationDraft = undefined;
          if (!this.draft.trim() && pending.draft && utf8Bytes(pending.draft) <= 100000) {
            this.draft = pending.draft;
            this.draftRevision = util.generateRandomUUID();
            continuationApplied = true;
          }
        }
      }
      if (this.pendingShareDraft) {
        const pendingShare = this.pendingShareDraft;
        const currentScope = this.demo ? 'demo' : this.profile.id;
        const currentManager = this.demo ? '' : this.profile.manager;
        const rowSid = row.session || row.id;
        if (matchesPendingShareDraft(pendingShare, currentScope, currentManager, row.kind, row.machine, row.id, rowSid, this.mainId)) {
          this.pendingShareDraft = undefined;
          if (pendingShare.draft && utf8Bytes(pendingShare.draft) <= 100000) {
            const existing = this.draft.trim();
            this.draft = !existing
              ? pendingShare.draft
              : existing.includes(pendingShare.draft)
                ? this.draft
                : this.draft.trimEnd() + '\n\n' + pendingShare.draft;
            this.draftRevision = util.generateRandomUUID();
            continuationApplied = true;
          }
        }
      }
      await this.restoreOutbox(generation, scope);
      await this.loadOfflineQueueForCurrentChat(generation, scope, this.target());
    } finally { if (this.owns(generation, scope) && selection === this.selectionGeneration) this.draftLoading = false; }
    if (!this.owns(generation, scope) || selection !== this.selectionGeneration) return;
    if (admit && !admit()) return;
    if (continuationApplied) {
      await this.persistDraft().catch(() => {});
    }
    if (opened) { await opened; return; }
    this.chatVisible = this.isChat() && openConversation;
    if (this.chatVisible && row.kind === 'session') this.markSessionSeenOnOpen(row);
    this.feedbackChanged();
    if (this.chatVisible) { void this.acknowledgeVisibleSession(row); await this.loadChat(row); }
    else if (this.isChat()) await this.restoreCachedTranscript(row);
    // Dedicated resource workspaces own their reads and endpoint-specific loading/error state.
  }
  updateDraft(text: string): void {
    if (this.draftLoading || text === this.draft) return;
    const maxBytes = 100000;
    // A UTF-16 code unit contributes at most three UTF-8 bytes. Only count exactly near the limit.
    if (text.length > maxBytes || (text.length * 3 > maxBytes && utf8Bytes(text) > maxBytes)) {
      this.error = 'chat_attachment_text_too_large';
      return;
    }
    this.draftRevision = util.generateRandomUUID();
    this.draft = text;
    if (this.draftTimer !== -1) clearTimeout(this.draftTimer);
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.draftTimer = setTimeout(() => { this.draftTimer = -1; this.persistDraft().catch(() => { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }); }, 200);
  }
  async persistDraft(): Promise<void> {
    if (!this.profile.id || !this.selected.id || this.draftLoading) return;
    if (!this.draftRevision && (this.draft || this.sourceContext)) this.draftRevision = util.generateRandomUUID();
    const draft = new ChatDraft(); draft.text = this.draft; draft.context = this.sourceContext; draft.revision = this.draftRevision;
    await new ChatDraftStore(this.local).save(this.target(), draft);
  }
  async restoreLocalDelivery(): Promise<void> { await this.restoreOutbox(this.generation, this.scope()); }
  private async restoreOutbox(generation: number, scope: string): Promise<void> {
    void this.restoreOwnSendsForScope(scope);
    const epoch = this.local.revision('outbox:' + scope), target = this.target(), repository = this.repository, entries = await new ChatDraftStore(this.local).list(scope);
    if (!this.owns(generation, scope) || target !== this.target() || !this.local.accepts('outbox:' + scope, epoch)) return;
    this.localMessages = entries;
    if (!this.sendAttempts.has(target)) {
      const now = Date.now(), last = entries.filter((entry: ChatOutboxEntry) => entry.target === target).pop();
      if (last && last.state === 'done' && last.acceptedAt > 0 && now < last.acceptedAt + ChatSendFeedback.acceptedWindow) {
        const attempt = this.makeSendFeedback(this.selected,last); attempt.accept(last.acceptedAt);
        this.sendAttempts.set(target,attempt); this.feedbackChanged();
      }
    }
    for (const entry of entries) if (this.local.accepts('outbox:' + scope, epoch) && entry.state === 'pending' && !entry.confirmedPending && !this.activeMessages.has(entry.id) && !this.unresolvedWrites.some((record: MutationRecord) => record.id === entry.id)) { entry.state = 'unknown'; await new ChatDraftStore(this.local).settle(scope, entry.id, 'unknown'); }
    for (const entry of entries) if (entry.target === target && entry.state === 'done') await this.completeLocalDelivery(entry, scope, repository);
    if (!this.owns(generation, scope) || target !== this.target() || !this.local.accepts('outbox:' + scope, epoch)) return;
    this.syncOutboxState(); this.reconcileMessageCopies();
  }
  private syncOutboxState(): void {
    const target = this.target();
    const echoedLower = this.echoedMessageIdsLower();
    const withdrawn = this.activeWithdrawnQueuedIds();
    const entries = this.localMessages.filter((entry: ChatOutboxEntry) => {
      if (entry.target !== target) return false;
      const lower = entry.id.trim().toLowerCase();
      return !echoedLower.has(lower) && !withdrawn.has(lower);
    });
    const blocking = entries.find((entry: ChatOutboxEntry) => ['pending', 'unknown'].includes(entry.state));
    this.operationState = blocking?.state || (entries.length ? entries[entries.length - 1].state : '');
    this.localOutboxRevision++;
  }
  // Roster snapshots are replaced on refresh. Repeated composer reads usually resolve the
  // same session and computer, but a replacement or a moved row must be looked up again.
  private rosterSlots: WeakMap<ResourceRow[], number> = new WeakMap<ResourceRow[], number>();
  private currentRosterRow(rows: ResourceRow[], matches: (row: ResourceRow) => boolean): ResourceRow | undefined {
    const slot = this.rosterSlots.get(rows);
    if (slot !== undefined && rows[slot] && matches(rows[slot])) return rows[slot];
    const index = rows.findIndex(matches);
    if (index < 0) return undefined;
    this.rosterSlots.set(rows, index);
    return rows[index];
  }

  private sessionRow(row: ResourceRow = this.selected): ResourceRow {
    const machine = row.machine, session = row.session || row.id;
    return this.currentRosterRow(this.sessions, (item: ResourceRow): boolean =>
      item.machine === machine && (item.session || item.id) === session) || row;
  }

  private inputMachine(id: string): ResourceRow | undefined {
    return this.currentRosterRow(this.machines, (item: ResourceRow): boolean => item.id === id);
  }

  private lastMachineRaw: string | undefined;
  private lastMachineOnline: boolean = true;
  private inputMachineOnline(machine: ResourceRow): boolean {
    if (machine.raw !== this.lastMachineRaw) {
      this.lastMachineOnline = Wire.bool(machine.data(), 'online', true);
      this.lastMachineRaw = machine.raw;
    }
    return this.lastMachineOnline;
  }
  imageLimits(row: ResourceRow = this.selected): ImageLimits {
    // A conversation carries its agent under `launcher`; with only `agent` read, an assistant conversation running
    // codex fell back to claude's limits (review P1).
    const data = this.sessionRow(row).data();
    return ImageLimits.forAgent(this.publishedImageLimits, Wire.text(data, 'agent') || Wire.text(data, 'launcher'));
  }
  private heldSourceRow(row: ResourceRow = this.selected): ResourceRow {
    const session = this.sessionRow(row);
    if (row.kind === 'conversation') {
      const conv = this.revisionConversationRow(row) || row;
      if (Wire.rows(conv.data(), 'undelivered').length > 0 || Wire.rows(session.data(), 'undelivered').length === 0) {
        return conv;
      }
    }
    return session;
  }
  private allowsAssistantHeld(row: ResourceRow, sourceData?: Record<string, Object>): boolean {
    return row.kind === 'conversation' || Wire.bool(sourceData || this.heldSourceRow(row).data(), 'assistant') || Wire.bool(row.data(), 'assistant');
  }
  private heldMessages(row: ResourceRow = this.selected): HeldAgentMessage[] {
    if (row.kind !== 'session' && row.kind !== 'conversation') return [];
    const data = this.heldSourceRow(row).data();
    const allowEmptyComputer = this.allowsAssistantHeld(row, data);
    const seen = new Set<string>(), held: HeldAgentMessage[] = [];
    for (const raw of Wire.rows(data, 'undelivered')) {
      const message = HeldAgentMessage.from(raw);
      if (message && (allowEmptyComputer || !!message.computer.trim()) && !seen.has(message.id)) {
        seen.add(message.id);
        held.push(message);
      }
    }
    return held;
  }
  private applyOutboxUserTags(message: ChatMessage, rawText: string, localOps: boolean = false): void {
    const side = extractSideRequest(rawText || '');
    const display = messageDisplay(side.cleanText), content = parseMessageContent(display?.text ?? side.cleanText);
    const cardReply = parseAssistantActionSource(content?.text || '');
    message.text = cardReply ? cardReply.text : (content?.text || '');
    message.source = display.sources;
    if (!localOps) {
      message.filePaths = content.files;
      message.imagePaths = content.images;
    } else {
      message.imagePaths = content.images;
      message.filePaths = content.files;
    }
    this.indexMessageExtras(message, side, cardReply);
  }

  private latestEchoedUserSeq(): number {
    let latest = -1;
    for (let i = this.revisionItems.length - 1; i >= 0; i--) {
      const item = this.revisionItems[i];
      if (item.role === 'user' && item.seq > latest) {
        latest = item.seq;
      }
    }
    return latest;
  }

  private firstNewEchoedUserSeq(afterSeq: number): number {
    let earliest = -1;
    for (let i = 0; i < this.revisionItems.length; i++) {
      const item = this.revisionItems[i];
      if (item.role === 'user' && item.seq > afterSeq && (earliest < 0 || item.seq < earliest)) {
        earliest = item.seq;
      }
    }
    return earliest;
  }

  private activeWithdrawnQueuedIds(): Set<string> {
    if (this.selected.kind !== 'session') return new Set<string>();
    return withdrawnQueuedIdSet(this.sessionRow(this.selected).data());
  }

  private echoedMessageIdsLower(): Set<string> {
    const out = new Set<string>();
    this.echoedMessages.forEach((id: string) => {
      const lower = id.trim().toLowerCase();
      if (lower) out.add(lower);
    });
    return out;
  }

  private preserveWithdrawnQueuedSummaries(previous: readonly ResourceRow[], incoming: readonly ResourceRow[]): ResourceRow[] {
    if (!previous.length || !incoming.length) return incoming.slice();
    const priorByTarget = new Map<string, Record<string, Object>>();
    for (let i = 0; i < previous.length; i++) {
      const row = previous[i];
      if (row.kind !== 'session') continue;
      priorByTarget.set(this.target(row), row.data());
    }
    return incoming.map((row: ResourceRow): ResourceRow => {
      if (row.kind !== 'session') return row;
      const prevData = priorByTarget.get(this.target(row));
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

  /** Count of optimistic local follow-ups awaiting server queue/transcript projection (#34621). */
  pendingQueuedFollowUpCount(): number {
    const _rev = this.localOutboxRevision;
    void _rev;
    if (!this.selected.id || (this.selected.kind !== 'session' && this.selected.kind !== 'conversation')) return 0;
    const data = this.sessionRow(this.selected).data();
    const status = Wire.text(data, 'status', this.selected.state).trim().toLowerCase();
    const busy = status === 'working' || status === 'running' || status === 'blocked' || Wire.bool(data, 'working') || this.turnWorking();
    const hasWireQueue = Array.isArray(data['queued']) && (data['queued'] as Object[]).length > 0;
    if (!busy && !hasWireQueue) return 0;
    const target = this.target();
    const withdrawn = this.activeWithdrawnQueuedIds();
    const echoedLower = this.echoedMessageIdsLower();
    const pendingLocal: PendingLocalFollowUpRef[] = [];
    for (let i = 0; i < this.localMessages.length; i++) {
      const entry = this.localMessages[i];
      if (entry.target !== target || entry.state === 'failed' || entry.state === 'done') continue;
      const lower = entry.id.trim().toLowerCase();
      if (echoedLower.has(lower) || withdrawn.has(lower)) continue;
      pendingLocal.push({ id: entry.id, text: entry.text });
    }
    return countUnmatchedPendingFollowUps(pendingLocal, data);
  }

  private settleWithdrawnQueuedForSessions(rows: readonly ResourceRow[]): void {
    const scope = this.scope();
    const generation = this.generation;
    const echoedLower = this.echoedMessageIdsLower();
    const activeTarget = this.target();
    const toDrop: ChatOutboxEntry[] = [];
    const dropKeys = new Set<string>();
    const settlingKeys: string[] = [];
    let feedbackTouched = false;
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      if (row.kind !== 'session') continue;
      const withdrawn = withdrawnQueuedIdSet(row.data());
      if (!withdrawn.size) continue;
      const rowTarget = this.target(row);
      const feedback = this.sendAttempts.get(rowTarget);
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
    if (feedbackTouched) this.feedbackChanged();
    if (!toDrop.length) return;
    // Settle optimistic local bubbles & outbox rows silently: NEVER restore draft and NEVER hide transcript items (#32591).
    this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry) => !dropKeys.has(JSON.stringify([entry.target, entry.id.trim().toLowerCase()])));
    this.syncOutboxState();
    this.publishMessages();
    Promise.allSettled(toDrop.map((entry: ChatOutboxEntry): Promise<void> => this.completeLocalDelivery(entry, scope)))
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
            await new ChatDraftStore(this.local).discardEchoedForTargets(scope, succeededPairs);
          } catch (_) {
            discardFailed = true;
          }
        }
        if (this.owns(generation, scope)) {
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
              this.localOutboxRevision++;
            }
            this.error = 'cache_unavailable';
          }
          this.syncOutboxState();
          this.publishMessages();
        }
      })
      .finally(() => {
        for (let k = 0; k < settlingKeys.length; k++) this.settlingWithdrawnQueued.delete(settlingKeys[k]);
      });
  }

  private publishMessages(): void {
    const withdrawnQueued = this.activeWithdrawnQueuedIds();
    const echoedLower = this.echoedMessageIdsLower();
    const held = this.heldMessages().filter((item: HeldAgentMessage) => {
      const lower = item.id.trim().toLowerCase();
      return !this.echoedMessages.has(item.id) && !echoedLower.has(lower) && !withdrawnQueued.has(lower);
    });
    const heldIds = new Set(held.map((item: HeldAgentMessage) => item.id));
    const heldBubbles = held.map((item: HeldAgentMessage): ChatMessage => {
      const message = new ChatMessage('held:' + item.id, 'user', '');
      message.held = item; message.at = Date.parse(item.at) || 0; message.localImageCount = item.images;
      message.ownerTarget = this.target();
      this.applyOutboxUserTags(message, item.text, false);
      return message;
    });
    const messages = this.localMessages.filter((entry: ChatOutboxEntry) => {
      const lower = entry.id.trim().toLowerCase();
      return entry.target === this.target() && !this.echoedMessages.has(entry.id) &&
        !echoedLower.has(lower) && !heldIds.has(entry.id) && !withdrawnQueued.has(lower);
    }).map((entry: ChatOutboxEntry): ChatMessage => {
      const message = new ChatMessage('local:' + entry.id, 'user', '');
      message.at = entry.at; message.ownerTarget = entry.target; message.localImageCount = entry.imageCount;
      message.localOperation = entry.id; message.deliveryState = entry.state; message.failed = entry.state === 'failed';
      this.applyOutboxUserTags(message, entry.text, true);
      return message;
    });
    const stream = this.transcript;
    const tailWork = this.renderedMessages[this.renderedMessages.length - 1]?.work;
    const phase = tailWork?.latestExchange && tailWork.running && !stream?.liveCompacting && !this.liveTranscriptText ? tailWork.phaseTitle || '' : '';
    const claudeCall = tailWork?.agent === 'claude' && tailWork.running && tailWork.unresolvedToolCount > 0;
    const proposed = claudeCall ? '' : stream?.liveSummary || (tailWork?.unresolvedToolCount ? '' : phase);
    const summary = /^(?:functions\.)?exec(?:_command)?$/i.test(proposed.trim()) ? '' : proposed;
    const retryCount = stream?.liveRetryCount || '';
    let pulse = retryCount ? tr('work_live_reconnecting') + ' ' + retryCount : summary;
    let hideEmptyWork = !!pulse || !!this.liveTranscriptText;
    if (!pulse && !this.liveTranscriptText && !stream?.liveTools?.length && (stream?.liveActive || stream?.liveThinking || stream?.liveCompacting)) {
      const row = this.sessionRow(), data = row.data();
      const waiting = !!this.decision || this.pendingDecisions.length > 0 || row.state === 'needs_you' || row.state === 'blocked' ||
        Wire.text(data, 'status') === 'blocked' || Wire.number(data, 'pending_interactions') > 0 || Wire.bool(data, 'background_working');
      const visibleCall = this.renderedMessages.some(message => message.work?.latestExchange === true &&
        message.work.running && message.work.unresolvedToolCount > 0);
      hideEmptyWork = true;
      if (!waiting && !visibleCall) {
        if (stream.liveCompacting) pulse = tr('work_live_compacting');
        else if (!stream.liveThinking && Wire.text(data, 'agent') !== 'codex' &&
          !(tailWork?.agent === 'claude' && tailWork.sectionTitle)) pulse = tr('work_live_active');
      }
    }
    const rawDisplay = this.renderedMessages.filter(message => !hideEmptyWork || !message.work || message.work.inspectionSteps.length > 0);
    const showTurnChanges = this.showsTurnChanges();
    const display = showTurnChanges
      ? rawDisplay
      : rawDisplay.map((item: ChatMessage): ChatMessage => item.turnChanges ? item.withoutTurnChanges() : item);
    const lastDisplay = display[display.length - 1];
    const placedStream = placeLivePreviewAndOutbox({
      liveText: this.liveTranscriptText,
      streamOwnerSeq: this.liveStreamOwnerSeq,
      latestEchoedUserSeq: this.latestEchoedUserSeq(),
      lastDisplay: lastDisplay ? {
        role: lastDisplay.role,
        text: lastDisplay.text,
        hasTurnDuration: !!lastDisplay.turnDuration,
        hasProcessIds: !!lastDisplay.processIds,
        narration: lastDisplay.narration === true
      } : undefined
    });
    if (placedStream.placement === 'replace_last' && lastDisplay) {
      const live = new ChatMessage(lastDisplay.id, 'assistant', placedStream.text);
      live.ownerTarget = this.target(); live.narration = placedStream.narration;
      display[display.length - 1] = live;
    } else if (placedStream.placement === 'append_before_outbox') {
      const live = new ChatMessage('live-reply:' + this.target(), 'assistant', placedStream.text);
      live.ownerTarget = this.target(); live.narration = placedStream.narration;
      display.push(live);
    }
    const visible = display.concat(heldBubbles, messages);
    const last = visible[visible.length - 1];
    const calls = stream?.liveTools;
    const latestCall = calls?.length ? calls[calls.length - 1].id : '';
    const phaseBetweenCalls = !latestCall && stream?.liveActive && last?.work?.running && !!summary;
    if ((summary || retryCount) && last?.work?.latestExchange && (phase || phaseBetweenCalls || (latestCall && last.work.inspectionSteps.some(step =>
      step.kind === 'tool' && !step.result && step.use.live_tool === true &&
      (step.use.tool_use_id || step.use.toolUseId) === latestCall)))) {
      // Decorate the visible copy only. The same group can stop being last when prose or a queued message arrives.
      const current = new ChatMessage(last.id, 'work');
      current.ownerTarget = last.ownerTarget; current.work = last.work; current.at = last.at;
      current.liveSummary = pulse; current.providerRetry = !!retryCount;
      visible[visible.length - 1] = current;
    } else if (pulse && (last?.role !== 'assistant' || last.text.trim() !== pulse)) {
      const activity = new ChatMessage('live-activity:' + this.target(), 'live_activity', pulse);
      activity.ownerTarget = this.target(); activity.providerRetry = !!retryCount; visible.push(activity);
    }
    this.messages = visible;
  }
  dictationLocaleForChat(): string {
    const language = this.language === 'default' ? i18n.System.getSystemLanguage() : this.language;
    return dictationLocale(dictationPreference.choice, dictationTexts(this.draft, this.revisionItems), dictationPreference.last, language);
  }
  rememberDictationLocale(locale: string): void { dictationPreference.remember(locale); }
  prepareHubDictationSocketFactory(): () => HubDictationSocket | undefined {
    if (this.demo || !this.connected || !this.repository) {
      return (): HubDictationSocket | undefined => undefined;
    }
    if (!isHubDictationAvailable(this.dictationTranscriptionMode, this.dictationTranscriptionReady)) {
      return (): HubDictationSocket | undefined => undefined;
    }
    const generation = this.generation;
    const scope = this.scope();
    const repo = this.repository;
    const ownsAdmitted = (): boolean => !this.demo && this.connected && this.owns(generation, scope) && this.repository === repo;
    return (): HubDictationSocket | undefined => {
      if (!ownsAdmitted()) return undefined;
      let stream: HubTransport;
      try {
        stream = repo.transport.stream(HUB_DICTATION_PATH);
      } catch (_) {
        return undefined;
      }
      let closedNotified = false;
      let activeOnClosed: (() => void) | undefined = undefined;
      const closeOnce = (): void => {
        try { stream.close(); } catch (_) {}
      };
      const notifyClosedOnce = (): void => {
        if (closedNotified) return;
        closedNotified = true;
        const cb = activeOnClosed;
        activeOnClosed = undefined;
        if (cb) cb();
      };
      const failStale = (): void => {
        closeOnce();
        notifyClosedOnce();
      };
      const wrapper: HubDictationSocket = {
        connect: async (onText: (payload: string) => void, onClosed: () => void): Promise<void> => {
          activeOnClosed = onClosed;
          if (!ownsAdmitted()) {
            failStale();
            throw new Error('connection_closed');
          }
          await stream.connect(
            (payload: string): void => {
              if (!ownsAdmitted()) {
                failStale();
                return;
              }
              onText(payload);
            },
            (state: string): void => {
              if (state === 'ready') return;
              if (state === 'closed' || state === 'offline' || state === 'error' || !ownsAdmitted()) {
                closeOnce();
                notifyClosedOnce();
              }
            }
          );
          if (!ownsAdmitted()) {
            failStale();
            throw new Error('connection_closed');
          }
        },
        sendText: (payload: string): boolean => {
          if (!ownsAdmitted()) {
            failStale();
            return false;
          }
          return stream.send(payload);
        },
        sendBinary: (payload: ArrayBuffer): boolean => {
          if (!ownsAdmitted()) {
            failStale();
            return false;
          }
          return stream.sendBinary(payload);
        },
        close: (): void => {
          closedNotified = true;
          activeOnClosed = undefined;
          closeOnce();
        }
      };
      return wrapper;
    };
  }
  openHubDictationSocket(): HubDictationSocket | undefined {
    return this.prepareHubDictationSocketFactory()();
  }
  chatCollaborationRolesEnabled(): boolean {
    const row = this.sessionRow(this.selected);
    return this.collaborationRolesEnabledFor(row.manager || Wire.text(row.data(), 'manager') || Wire.text(row.data(), 'manager_id'));
  }
  private refreshCollaborationTranscript(): void {
    if (!this.selected.id || (!this.publishedSource && !this.revisionItems.length)) return;
    this.publishTranscript(this.publishedSource || this.revisionItems, this.turnWorking(), !this.hasMoreMessages, true);
  }
  private refreshMainBackgroundProjection(): void {
    if (!this.selected.id || !this.isMainActivityRow(this.selected)) return;
    if (!this.publishedSource && !this.revisionItems.length) return;
    this.publishTranscript(this.publishedSource || this.revisionItems, this.turnWorking(), !this.hasMoreMessages, true);
  }
  private publishTranscript(
    items: readonly TranscriptItem[],
    running: boolean,
    fromStart: boolean = !this.hasMoreMessages,
    stableItems: boolean = false,
    overrideHistory?: string,
    overrideTailBranches?: readonly TailBranchSummary[],
  ): void {
    const changed = !stableItems || items !== this.publishedSource;
    const tailWithdrawn = items.length > 0 && (items[items.length - 1] as Object as Record<string, Object>)['withdrawn'] === true;
    if (changed && tailWithdrawn) {
      this.transcript?.clearLive();
      if (this.liveTranscriptText) this.liveTranscriptText = '';
      this.liveStreamOwnerSeq = STREAM_OWNER_UNSET;
    }
    const working = tailWithdrawn ? running : (running || !!this.transcript?.liveActive);
    const history = overrideHistory !== undefined ? overrideHistory : (this.transcript?.historyKey || '');
    const branches = overrideTailBranches !== undefined ? overrideTailBranches : this.transcript?.tailBranches?.();
    const branchesChanged = overrideTailBranches !== undefined
      ? JSON.stringify(branches || []) !== JSON.stringify(this.tailBranches)
      : (branches !== this.publishedBranchSource && (!!branches?.length || this.tailBranches.length > 0));
    if (changed || this.revisionHistory !== history || branchesChanged) this.revisionItemsVersion++;
    this.revisionHistory = history;
    this.publishedBranchSource = branches;
    if (branchesChanged) this.tailBranches = branches ? branches.slice() : [];
    if (changed || this.planFromStart !== fromStart) this.planReplay = undefined;
    this.planFromStart = fromStart;
    const rawVisible = filterWithdrawnItems(items);
    const withdrawnIds = withdrawnClientMsgIds(items);
    const withdrawnSet = withdrawnClientMsgIdSet(items);
    if (changed) {
      this.publishedSource = stableItems ? items : undefined; this.revisionItems = rawVisible.slice();
      const nextEchoedSeq = this.latestEchoedUserSeq();
      if (this.liveStreamOwnerSeq === STREAM_OWNER_PRE_ECHO && nextEchoedSeq > this.lastObservedEchoedUserSeq) {
        const earliestNew = this.firstNewEchoedUserSeq(this.lastObservedEchoedUserSeq);
        if (earliestNew >= 0) this.liveStreamOwnerSeq = earliestNew;
      }
      if (nextEchoedSeq > this.lastObservedEchoedUserSeq && this.lastObservedEchoedUserSeq >= 0 && !this.liveTranscriptText) {
        this.pendingStreamTurnReset = true;
      }
      if (nextEchoedSeq > this.lastObservedEchoedUserSeq) {
        this.lastObservedEchoedUserSeq = nextEchoedSeq;
      }
      this.echoedMessages = new Set(items.filter((item: TranscriptItem) => item.role === 'user').map((item: TranscriptItem) => Wire.text(Wire.record(item as Object), 'client_msg_id')).filter((id: string) => !!id));
      if (items.length > 0 && this.selected.id && this.profile.id) {
        this.indexTranscriptArchive(this.selected, rawVisible);
      }
      if (withdrawnIds.length > 0 && this.target()) {
        this.scheduleWithdrawnRestore(this.scope(), this.target(), items, withdrawnIds);
      }
    }
    const collaborationRoles = this.chatCollaborationRolesEnabled();
    const detachMainBg = this.mainBackgroundToNotificationsFor(this.selected.manager || Wire.text(this.selected.data(), 'manager'));
    const isMain = this.isMainActivityRow(this.selected);
    const activeSignals = isMain && detachMainBg ? this.activePendingSignalsFor(this.selected) : undefined;
    const pendingSignalsKey = activeSignals ? activePendingSignalsKey(activeSignals) : '';
    if (changed || this.publishedRunning !== working || this.publishedCollaborationRoles !== collaborationRoles ||
      this.publishedMainBackgroundDetach !== detachMainBg || this.publishedPendingSignalsKey !== pendingSignalsKey) {
      const liveSid = this.selected.session || this.selected.id;
      const historyLegs = this.selected.kind === 'session' ? Wire.rows(this.sessionRow().data(), 'engine_history') : [];
      const activeItems = historyLegs.length ? this.sliceLiveEngineStretch(rawVisible, historyLegs, liveSid) : rawVisible;
      const projection = isMain ? splitBackgroundRounds(activeItems, detachMainBg ? working : running, collaborationRoles, detachMainBg, activeSignals) : undefined;
      this.activityOwner = isMain ? this.target() : '';
      this.activityRounds = projection?.rounds || [];
      this.renderedMessages = this.projectMessages(projection?.timeline || activeItems, running);
      const feedback = this.sendAttempts.get(this.target());
      if (feedback) {
        if (withdrawnSet.has(feedback.id.toLowerCase())) {
          feedback.finish();
        } else {
          feedback.observeItems(projection?.timeline || activeItems);
        }
        this.feedbackChanged();
      }
    }
    this.publishedRunning = working;
    this.publishedCollaborationRoles = collaborationRoles;
    this.publishedMainBackgroundDetach = detachMainBg;
    this.publishedPendingSignalsKey = pendingSignalsKey;
    this.reconcileMessageCopies();
  }
  private reconcileMessageCopies(): void {
    const heldIds = new Set(this.heldMessages().map((item: HeldAgentMessage) => item.id)), scope = this.scope(), generation = this.generation, target = this.target();
    const matched = this.localMessages.filter((entry: ChatOutboxEntry) => entry.target === target && (this.echoedMessages.has(entry.id) || heldIds.has(entry.id)));
    this.publishMessages();
    if (matched.length) {
      Promise.all(matched.map((entry: ChatOutboxEntry): Promise<void> => this.completeLocalDelivery(entry, scope))).then(async (): Promise<void> => {
        await new ChatDraftStore(this.local).discardEchoed(scope, matched.map((entry: ChatOutboxEntry) => entry.id));
        if (this.owns(generation, scope) && this.target() === target) { this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry) => !matched.some((done: ChatOutboxEntry) => done.id === entry.id)); this.syncOutboxState(); this.publishMessages(); }
      }).catch(() => { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; });
    }
  }
  canCheckLocalMessage(id: string): boolean {
    const entry = this.localMessages.find((value: ChatOutboxEntry) => value.id === id && value.target === this.target());
    return this.connected && !!entry && entry.state === 'unknown' && !this.activeMessages.has(id) && !this.unresolvedWrites.some((record: MutationRecord) => record.id === id);
  }
  canRestoreMessage(id: string): boolean {
    const entry = this.localMessages.find((value: ChatOutboxEntry) => value.id === id && value.target === this.target());
    return !!entry && entry.state === 'failed' && (this.draft !== entry.draft || this.sourceContext !== entry.context);
  }
  async restoreMessageDraft(id: string): Promise<void> {
    const entry = this.localMessages.find((value: ChatOutboxEntry) => value.id === id && value.target === this.target());
    if (!entry || entry.state !== 'failed') return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.cancelDraftTimer(); this.draft = entry.draft; this.sourceContext = entry.context; this.draftRevision = util.generateRandomUUID();
    try { await this.persistDraft(); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
  }
  private async completeLocalDelivery(entry: ChatOutboxEntry, scope: string, repository: HubRepository | undefined = this.repository): Promise<void> {
    const valid = (): boolean => !repository?.mutations?.scopeRetired && this.local.accepts('outbox:' + scope, entry.localEpoch);
    if (!valid()) return;
    if (entry.attachmentSnapshot) ChatAttachments.suppressStoredSnapshot(entry.attachmentSnapshot, entry.target);
    entry.state = 'done';
    if (this.target() === entry.target) {
      this.operationState = 'done';
      if (entry.revision && this.draftRevision === entry.revision) { this.cancelDraftTimer(); this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; }
      this.publishMessages();
    }
    const store = new ChatDraftStore(this.local);
    const journal = repository?.mutations?.blocked().find((record: MutationRecord) => record.id === entry.id);
    if (journal) await repository?.mutations?.finish(journal, 'done');
    await store.settle(scope, entry.id, 'done', entry.acceptedAt); await store.acknowledge(entry.target, entry.revision);
    if (entry.attachmentSnapshot) {
      if (!this.context) throw new Error('chat_attachment_storage_unavailable');
      await ChatAttachments.commitStoredSnapshot(this.context, entry.attachmentSnapshot, entry.target, valid);
      if (!valid()) return;
      await store.attachmentsCommitted(scope, entry.id); entry.attachmentSnapshot = '';
    }
  }
  private async restoreCachedTranscript(row: ResourceRow): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target(row), selection = this.selectionGeneration;
    try {
      const memCached = feedMemoryCacheFor(this.local as Object).get(target);
      const saved = memCached ? memCached : await this.local.get('transcript:' + target);
      if (!saved || !this.owns(generation, scope) || selection !== this.selectionGeneration || target !== this.target() || this.transcript) return;
      const reducer = new TranscriptReducer(); reducer.restore(JSON.parse(saved) as TranscriptSnapshot);
      this.publishTranscript(reducer.items, false, reducer.hasMore === false); this.hasMoreMessages = false;
    } catch (_) { /* A missing or unreadable preview can be filled by the normal history read. */ }
  }
  private async cachedChat(row: ResourceRow): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target(row), visibility = this.chatVisibilityRevision;
    await this.restoreCachedTranscript(row);
    if (!this.owns(generation, scope) || visibility !== this.chatVisibilityRevision || target !== this.target()) return;
    this.clearPendingDecisions(); this.error = 'offline';
  }
  private seenPending = new Set<string>();

  private detailRefreshPending = new Set<string>();

  async refreshSessionDetail(row: ResourceRow = this.selected): Promise<boolean> {
    if (row.kind !== 'session' || !this.connected || !row.machine) return false;
    const sid = row.session || row.id;
    if (!sid || sid.includes('@')) return false;
    const target = this.target(row), repo = this.repo(), generation = this.generation, scope = this.scope();
    const key = JSON.stringify([generation, scope, target]);
    if (this.detailRefreshPending.has(key)) return false;
    this.detailRefreshPending.add(key);
    try {
      const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(sid);
      const result = await repo.call(path, 'GET', {}, '', (): boolean => this.owns(generation, scope) && this.repository === repo);
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      const detail = Wire.object(result, 'session');
      if (!Object.keys(detail).length) return false;
      const applyDetail = (item: ResourceRow): ResourceRow => {
        if (this.target(item) !== target) return item;
        const copy = item.copy(item.group, Wire.text(detail, 'state', item.state));
        copy.title = Wire.text(detail, 'title', copy.title);
        copy.path = Wire.text(detail, 'cwd', copy.path);
        copy.raw = JSON.stringify(detail);
        return copy;
      };
      this.sessions = this.sessions.map(applyDetail);
      if (this.target() === target) this.selected = applyDetail(this.selected);
      this.publishDirectory();
      return true;
    } catch (_) {
      return false;
    } finally {
      this.detailRefreshPending.delete(key);
    }
  }

  private async acknowledgeVisibleSession(row: ResourceRow): Promise<void> {
    if (row.kind !== 'session' || (row.session || row.id).includes('@') || !this.chatVisible || !this.connected || this.target(row) !== this.target()) return;
    const session = this.sessionRow(row), raw = session.data();
    if (session.state !== 'unread' && !(session.state === 'idle' && Wire.bool(Wire.object(raw, 'work'), 'just_finished'))) return;
    const target = this.target(row), repo = this.repo(), generation = this.generation, scope = this.scope();
    const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/seen';
    const key = JSON.stringify([generation, scope, target]);
    if (!row.machine || this.seenPending.has(key) || this.operationBlocked(path)) return;
    const owner = (): boolean => this.owns(generation, scope) && this.repository === repo;
    const visible = (): boolean => owner() && this.chatVisible && target === this.target();
    this.seenPending.add(key);
    try {
      // Opening the chat counts as reading even if the user goes back before the journal dispatches.
      const sameResult = (): boolean => owner() && this.sessionRow(row).raw === session.raw && this.sessionRow(row).state === session.state;
      await repo.call(path, 'POST', {}, '', sameResult);
      if (!owner()) return;
      const update = (item: ResourceRow): ResourceRow => {
        if (this.target(item) !== target || item.raw !== session.raw || item.state !== session.state) return item;
        const read = item.copy(item.group, 'idle'), data = read.data();
        data['state'] = 'idle'; data['unread'] = false;
        const work = Wire.object(data, 'work');
        if (Wire.has(work, 'just_finished')) { work['just_finished'] = false; data['work'] = work; }
        read.raw = JSON.stringify(data); return read;
      };
      this.sessions = this.sessions.map(update);
      if (this.target() === target) this.selected = update(this.selected);
      this.publishDirectory();
    } catch (error) { if (visible()) this.failure(error as Error); }
    finally { this.seenPending.delete(key); }
  }

  private sliceLiveEngineStretch(items: readonly TranscriptItem[], historyLegs: Record<string, Object>[], liveSid: string): readonly TranscriptItem[] {
    if (!historyLegs.some((leg: Record<string, Object>) => Wire.text(leg, 'session_id') === liveSid)) return items;
    const lastUntil = Wire.text(historyLegs[historyLegs.length - 1], 'until');
    const afterMs = Date.parse(lastUntil);
    const hasAfter = Number.isFinite(afterMs);
    let currentTs: number | undefined = items.map((i: TranscriptItem): number | undefined => {
      const parsed = typeof i['ts'] === 'string' ? Date.parse(i['ts'] as string) : NaN;
      return Number.isFinite(parsed) ? parsed : undefined;
    }).find((v: number | undefined) => v !== undefined);
    return items.filter((i: TranscriptItem) => {
      const parsed = typeof i['ts'] === 'string' ? Date.parse(i['ts'] as string) : NaN;
      if (Number.isFinite(parsed)) currentTs = parsed;
      return currentTs !== undefined && (!hasAfter || currentTs > afterMs);
    });
  }

  sessionFamily(row: ResourceRow): SessionRelations {
    const foldGroups = this.features.includes('sessions_side_fold') ? new Set<string>([this.profile.id, row.group].filter((v: string) => !!v)) : new Set<string>();
    return sessionRelations(Wire.bool(row.data(), 'archived') ? this.archives.rows : this.sessions, unavailableSessionSources([this]), undefined, foldGroups);
  }

  async loadChat(row: ResourceRow): Promise<void> {
    if (this.demo && this.demoRepository) {
      const meta = this.demoRepository.transcriptMeta(row);
      this.publishTranscript(
        this.demoRepository.historyItems(row) as Object as TranscriptItem[],
        this.turnWorking(),
        true,
        false,
        meta.history,
        meta.tailBranches as Object as TailBranchSummary[],
      );
      this.hasMoreMessages = false;
      this.transcriptHistoryReady = true;
      this.itemsAnchored = true;
      this.itemsPartial = false;
      this.itemsPageError = '';
      this.itemsPageErrorKind = '';
      this.itemsPageErrorDetail = '';
      this.itemsRetrying = false;
      this.itemsAutoRetryPending = false;
      void this.acknowledgeVisibleSession(row);
      void this.loadQuestionReads(row);
      await this.refreshDecisions();
      return;
    }
    const generation = this.generation, scope = this.scope(), target = this.target(row);
    if (!this.connected) { await this.cachedChat(row); return; }
    const visibility = this.chatVisibilityRevision;
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.chatVisibilityRevision === visibility;
    void this.loadQuestionReads(row);
    // A restored archive route may open before the history list has been visited.
    if (Wire.bool(row.data(), 'archived') && this.features.includes('agent_session_archives') && !this.archives.has(row.machine)) {
      void this.archives.read(path => this.repo().call(path), this.profile.id, this.profile.manager, row.machine, current)
        .catch((error: Error) => { if (current()) this.failure(error); });
    }
    if (!current()) return;
    const sequence = ++this.decisionRefreshSequence;
    const decisions = this.readInteractionSnapshot().then((interactions: Record<string,Object>[]) => {
      if (current()) this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
    }).catch((error: Error) => { if (current() && sequence === this.decisionRefreshSequence) this.failure(error); });
    if (!this.transcript || this.transcriptKey !== target) {
      this.closeTranscript(); this.transcriptKey = target;
      const initialBackgroundFold = this.backgroundFoldEnabled();
      // The new transcript is built with this hint, so it is the baseline for change detection.
      this.backgroundFoldApplied = initialBackgroundFold;
      chatTrace.noteStoreMade(target, 0, 0);
      this.transcript = new TranscriptModel(row, this.repo(), this.local, target, (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean) => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        this.hasMoreMessages = hasMore; this.transcriptHistoryReady = historyReady; this.publishTranscript(items, this.turnWorking(), !hasMore, true);
        if (historyReady) void this.acknowledgeVisibleSession(row);
      }, (error: Error) => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        const isAuthOrConnection = error instanceof HttpFailure && (
          error.status === 401 ||
          error.status === 403 ||
          error.code === 'cloudflare_access_required' ||
          error.code === 'cloudflare_access_rejected'
        );
        if (isAuthOrConnection || !this.itemsPageError) this.failure(error);
      },
      (text: string) => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        const prevText = this.liveTranscriptText;
        this.liveTranscriptText = text;
        const turnReset = this.pendingStreamTurnReset;
        this.pendingStreamTurnReset = false;
        this.liveStreamOwnerSeq = resolveStreamOwnerSeq(this.liveStreamOwnerSeq, this.latestEchoedUserSeq(), prevText, text, turnReset);
        this.publishMessages();
      }, () => {
        if (!this.owns(generation, scope) || this.target() !== target) return;
        this.renderedMessages = this.projectMessages(this.revisionItems, this.turnWorking());
        this.publishMessages();
      }, true, {
        backgroundFold: initialBackgroundFold,
        onLoadState: (state: TranscriptLoadState): void => {
          if (this.owns(generation, scope) && this.target() === target) this.applyTranscriptLoadState(state);
        }
      });
      await this.transcript.open();
    } else await this.transcript.latest();
    if (current()) void this.acknowledgeVisibleSession(row);
    await decisions;
  }
  projectTranscriptItems(items: readonly TranscriptItem[], running: boolean = false, historical: boolean = false): ChatMessage[] {
    return this.projectMessages(items, running, historical);
  }
  private projectMessages(items: readonly TranscriptItem[], running: boolean, historical: boolean = false): ChatMessage[] {
    const visibleInputItems = this.messageSideRequests
      ? filterWithdrawnItems(items)
      : (items.some((it: TranscriptItem) => (it as Object as Record<string, Object>)['withdrawn'] === true)
        ? items.filter((it: TranscriptItem) => (it as Object as Record<string, Object>)['withdrawn'] !== true)
        : items);
    const target = this.target();
    const session = this.sessionRow().data();
    const cwd = Wire.text(session, 'cwd') || this.selected?.path || '';
    const delegated = Wire.text(session, 'source_kind') === 'subagent_transcript' || (this.selected?.session || this.selected?.id || '').includes('@');
    const agent = Wire.text(session, 'agent');
    const collaborationRoles = this.chatCollaborationRolesEnabled();
    const scope = JSON.stringify([target, this.revisionHistory, agent, cwd, delegated, this.language, collaborationRoles]);
    if (!historical && this.messageProjectionScope !== scope) {
      this.messageProjectionScope = scope;
      this.exchangeProjection = { exchanges: new Map() };
      this.projectedMessages = new WeakMap<TranscriptDisplayRow, ChatMessage>();
    }
    const mapped = historical ? undefined : this.projectedMessages;
    const replySources = new Map<string, ReplySource>();
    const messages = projectTranscriptRows(visibleInputItems, !historical && (running || !!this.transcript?.liveActive), historical ? undefined : this.transcript?.liveTools, agent,
      (action: string): string => tr('next_step_' + action),
      (): number => !historical && this.connected ? this.transcript?.turnStartedBefore(visibleInputItems[0]?.seq ?? 0) ?? 0 : 0,
      historical ? undefined : this.exchangeProjection, collaborationRoles, replySources).map((row, index, rows): ChatMessage => {
      // Image grouping mutates the anchor, and expanding clipped inputs can supply
      // attachments without a wire item change. Rebuild those rows even in old turns.
      let reusable = row.kind !== 'image';
      if (row.kind === 'input') {
        const before = rows[index - 1]?.kind, after = rows[index + 1]?.kind;
        reusable = !row.item.full_size && !row.item.question_replies_cut &&
          before !== 'image' && before !== 'input' && after !== 'image' && after !== 'input';
      }
      const cached = reusable ? mapped?.get(row) : undefined;
      const source = replySources.get(row.id);
      if (cached && cached.replySource === source) return cached;
      if (row.kind === 'work') {
        const summary = new ChatMessage(row.id, 'work');
        summary.historical = historical;
        summary.replySource = source;
        summary.work = row.work; summary.turnChanges = turnChangesFromWork(row.work, cwd); summary.ownerTarget = target;
        summary.at = row.work.userMessages.length ? this.itemTime(row.work.userMessages[0]) : 0;
        summary.running = row.work.running; summary.toolCount = row.work.toolCount; summary.thoughtCount = row.work.thoughtCount;
        mapped?.set(row, summary);
        return summary;
      }
      if (row.kind === 'collaboration') {
        const message = new ChatMessage(row.id, 'collaboration');
        message.historical = historical;
        message.ownerTarget = target;
        message.itemId = row.step.use.id;
        message.at = this.itemTime(row.step.use);
        message.collaboration = collaborationCall(row.step, row.handle);
        mapped?.set(row, message);
        return message;
      }
      const item = row.item;
      const message = new ChatMessage(row.id);
      const rawBm = item['botmux'];
      if (rawBm !== null && rawBm !== undefined && typeof rawBm === 'object' && !Array.isArray(rawBm)) {
        const bmRec = rawBm as Record<string, Object>;
        const bmKind = typeof bmRec['kind'] === 'string' ? (bmRec['kind'] as string).trim() : '';
        if (bmKind) {
          const bmMeta: BotmuxAttachmentMeta[] = [];
          const rawMeta = bmRec['attachment_meta'];
          if (Array.isArray(rawMeta)) {
            for (const entryObj of rawMeta as Object[]) {
              if (entryObj === null || entryObj === undefined || typeof entryObj !== 'object' || Array.isArray(entryObj)) continue;
              const metaRec = entryObj as Record<string, Object>;
              const mKind = typeof metaRec['kind'] === 'string' ? (metaRec['kind'] as string).trim() : '';
              if (!mKind) continue;
              const mName = typeof metaRec['name'] === 'string' ? (metaRec['name'] as string).trim() : '';
              const mMime = typeof metaRec['mime_type'] === 'string' ? (metaRec['mime_type'] as string).trim() : '';
              bmMeta.push({ kind: mKind, name: mName || undefined, mime_type: mMime || undefined });
            }
          }
          const bmMentions: string[] = Array.isArray(bmRec['mentions'])
            ? (bmRec['mentions'] as Object[]).filter((v: Object) => typeof v === 'string').map((v: Object) => (v as string).trim()).filter((v: string) => v.length > 0)
            : [];
          const bmCountRaw = typeof bmRec['attachments'] === 'number' && Number.isFinite(bmRec['attachments']) ? Math.max(0, Math.trunc(bmRec['attachments'] as number)) : 0;
          const bmSender = typeof bmRec['sender'] === 'string' ? (bmRec['sender'] as string).trim() : '';
          const bmSenderType = typeof bmRec['sender_type'] === 'string' ? (bmRec['sender_type'] as string).trim() : '';
          const bmSource = typeof bmRec['source'] === 'string' ? (bmRec['source'] as string).trim() : '';
          const decodedBm: BotmuxMessage = {
            kind: bmKind,
            text: typeof bmRec['text'] === 'string' ? bmRec['text'] as string : '',
            sender: bmSender || undefined,
            sender_type: bmSenderType || undefined,
            quoted: bmRec['quoted'] === true,
            topic_context: bmRec['topic_context'] === true,
            thread: bmRec['thread'] === true,
            attachments: bmCountRaw,
            attachment_meta: bmMeta,
            mentions: bmMentions,
            source: bmSource || undefined,
            final: bmRec['final'] === true,
            voice: bmRec['voice'] === true,
            truncated: bmRec['truncated'] === true
          };
          message.botmux = decodedBm;
        }
      }
      message.ownerTarget = target; message.itemId = item.id; message.at = this.itemTime(item);
      message.historical = historical;
      if (item.role === 'user') {
        message.branchGroup = parseBranchGroup(item['branch_group']);
        message.beforeCompact = item['before_compact'] === true;
        message.retiredSegment = item['retired_segment'] === true;
      }
      message.sourceFingerprint = typeof item['source_fingerprint'] === 'string' ? item['source_fingerprint'] as string : '';
      if (row.kind === 'next_step') {
        message.role = 'next_step'; message.nextStep = row.proposal;
      } else if (row.kind === 'image') {
        message.role = item.role === 'user' ? 'user' : 'assistant'; message.imageId = item.id;
        const itemMachine = transcriptItemSourceMachine(item);
        const itemVer = transcriptItemImageVersion(item);
        message.sourceMachine = itemMachine;
        message.imageVersion = itemVer;
        if (item.id && (itemMachine || itemVer)) {
          const meta: Record<string, string> = {};
          if (itemMachine) meta['sourceMachine'] = itemMachine;
          if (itemVer) meta['imageVersion'] = itemVer;
          message.imageMeta[item.id] = meta;
        }
      } else if (row.supervisionActivity) {
        message.role = 'event';
        message.event = item;
        message.supervisionActivity = row.supervisionActivity;
        message.userTextClipped = Number(item.full_size) > 0;
      } else if (row.kind === 'event' || (row.kind === 'input' && isAgentInput(item) &&
        !(collaborationRoles && item.text?.includes('handoff_id="') && messageDisplay(item.text, true).engineSwitch?.handoffId))) {
        message.role = 'event'; message.event = item;
      } else if (row.kind === 'input') {
        message.taskBrief = delegated;
        message.userTextClipped = Number(item.full_size) > 0 || item.question_replies_cut === true;
        if (this.messageSideRequests) {
          const side = extractSideRequest(item.text || '');
          const display = messageDisplay(side.cleanText, collaborationRoles), content = parseMessageContent(display?.text ?? side.cleanText, message.userTextClipped, !delegated);
          const cardReply = parseAssistantActionSource(content?.text || '');
          message.role = 'user'; message.text = cardReply ? cardReply.text : (content?.text || ''); message.source = display.sources;
          if (display.engineSwitch) message.engineSwitch = display.engineSwitch;
          this.indexMessageExtras(message, side, cardReply);
          const expanded = !historical && message.userTextClipped ? this.expandedAttachments.get(item.id) : undefined;
          const same = expanded && expanded.history === (this.transcript?.historyKey || '') && expanded.seq === item.seq &&
            expanded.at === message.at && expanded.preview === item.text;
          if (same && expanded!.attachmentOnly) message.text = '';
          message.imagePaths = same ? expanded!.images : content.images;
          message.filePaths = same ? expanded!.files : content.files;
        } else {
          const display = messageDisplay(item.text || '', collaborationRoles), content = parseMessageContent(display.text, message.userTextClipped, !delegated);
          message.role = 'user'; message.text = content.text; message.source = display.sources;
          if (display.engineSwitch) message.engineSwitch = display.engineSwitch;
          const expanded = !historical && message.userTextClipped ? this.expandedAttachments.get(item.id) : undefined;
          const same = expanded && expanded.history === (this.transcript?.historyKey || '') && expanded.seq === item.seq &&
            expanded.at === message.at && expanded.preview === item.text;
          if (same && expanded!.attachmentOnly) message.text = '';
          message.imagePaths = same ? expanded!.images : content.images;
          message.filePaths = same ? expanded!.files : content.files;
        }
        message.queued = item.queued === true;
      } else {
        message.role = 'assistant'; message.text = item.text || ''; message.narration = row.kind === 'narration';
        if (this.messageSideRequests && message.text) {
          message.filePaths = extractAssistantReplyFiles(message.text);
        }
        message.textLang = typeof item.text_lang === 'string' ? item.text_lang.trim() : '';
        message.replySource = source;
        message.replyModel = typeof item['model'] === 'string' ? (item['model'] as string).trim() : '';
        message.replySeq = typeof item.seq === 'number' ? item.seq : 0;
        const milliseconds = transcriptRecord(row.duration?.turn_duration)?.duration_ms;
        message.turnDuration = recordedDuration(milliseconds);
        message.turnMilliseconds = typeof milliseconds === 'number' ? milliseconds : undefined;
        message.processIds = row.processIds;
        message.leadIds = row.leadIds;
        message.partialProcess = row.partialProcess === true;
        message.unread = item['unread'] === true;
        message.replyUsage = parseReplyTokenUsage(item['usage'] as Object);
      }
      if (reusable) mapped?.set(row, message);
      return message;
    });
    const combined: ChatMessage[] = [];
    messages.forEach((message: ChatMessage) => {
      const item = message.event;
      if (item?.kind === 'recap' && item.role === 'system' && item.id && item.text?.trim()) {
        const previous = combined[combined.length - 1];
        const recap = previous?.role === 'recap' ? previous : new ChatMessage('recap:' + item.id, 'recap');
        if (recap !== previous) { recap.historical = historical; recap.ownerTarget = target; recap.at = this.itemTime(item); recap.itemId = item.id; combined.push(recap); }
        recap.text = item.text; recap.recaps.push({id:item.id, at:this.itemTime(item), text:item.text});
      } else combined.push(message);
    });
    const last = combined[combined.length - 1];
    if (last?.role === 'recap') last.terminalRecap = true;
    return groupUserImages(combined);
  }
  private itemTime(item: TranscriptItem): number {
    const value = item['ts']; const parsed = typeof value === 'string' ? Date.parse(value) : 0;
    return Number.isFinite(parsed) ? parsed : 0;
  }
  private applyTranscriptLoadState(state: TranscriptLoadState): void {
    this.itemsAnchored = state.anchored;
    this.itemsPartial = state.partial;
    this.itemsPageError = state.pageError ? state.pageError.headlineKey : '';
    this.itemsPageErrorKind = state.pageError ? state.pageError.kind : '';
    this.itemsPageErrorDetail = state.pageError ? state.pageError.detail : '';
    this.itemsRetrying = state.retrying;
    this.itemsAutoRetryPending = state.autoRetryPending;
  }
  private resetTranscriptLoadState(): void {
    this.itemsAnchored = false;
    this.itemsPartial = false;
    this.itemsPageError = '';
    this.itemsPageErrorKind = '';
    this.itemsPageErrorDetail = '';
    this.itemsRetrying = false;
    this.itemsAutoRetryPending = false;
  }
  async retryTranscriptLoad(): Promise<void> {
    if (this.transcript && this.transcriptKey === this.target()) {
      await this.transcript.retryNow();
      return;
    }
    if (this.isChat() && this.chatVisible) {
      await this.loadChat(this.selected);
    }
  }
  pauseTranscriptAutoRetry(): void {
    this.transcript?.pauseAutoRetry();
  }
  private closeTranscript(): Promise<void> {
    if (this.transcriptKey) chatTrace.noteStoreLifecycle(this.transcriptKey, this.forgettingProfiles.has(this.profile.id) ? 'dropped' : 'cleared');
    this.expandedAttachments.clear();
    this.messageProjectionScope = '';
    this.exchangeProjection = undefined;
    this.projectedMessages = undefined;
    this.transcriptHistoryReady = false;
    this.resetTranscriptLoadState();
    const closing = this.transcript ? Promise.resolve(this.transcript.close()).catch(() => {}) : Promise.resolve();
    this.liveTranscriptText = '';
    this.liveStreamOwnerSeq = STREAM_OWNER_UNSET;
    this.lastObservedEchoedUserSeq = -1;
    this.pendingStreamTurnReset = false;
    this.transcript = undefined;
    this.transcriptKey = '';
    this.planReplay = undefined;
    this.publishedSource = undefined;
    this.publishedBranchSource = undefined;
    this.revisionHistory = '';
    this.tailBranches = [];
    this.revisionItems = [];
    this.revisionItemsVersion++;
    return closing;
  }
  showConversation(row: ResourceRow): Promise<void> {
    this.chatVisible = true; this.feedbackChanged(); this.chatHistoryLoading = true;
    void this.acknowledgeVisibleSession(row);
    const visibility = ++this.chatVisibilityRevision, generation = this.generation, scope = this.scope(), target = this.target(row);
    const current = (): boolean => this.chatVisibilityRevision === visibility && this.owns(generation, scope) && this.target() === target;
    return this.loadChat(row).catch((error: Error) => { if (current()) this.failure(error); })
      .finally(() => { if (current()) this.chatHistoryLoading = false; });
  }
  hideConversation(releaseTools: boolean = true): void { this.chatVisible = false; this.feedbackChanged(); this.chatHistoryLoading = false; this.chatVisibilityRevision++; this.closeTranscript(); this.clearPendingDecisions(); if (releaseTools) this.releaseTerminal(); this.persistDraft().catch(() => this.error = 'failed'); }
  decisionSourceMessage(toolUseId: string): string {
    return this.transcriptKey === this.target() ? this.transcript?.decisionSource(toolUseId) || '' : '';
  }
  holdHistoryRendering(): (() => void) | undefined {
    const stream = this.transcript;
    if (!stream) return undefined;
    const release = stream.holdHistoryRendering(), generation = this.generation, scope = this.scope();
    return (): void => {
      release();
      if (this.heldRefresh && !this.transcript?.readingHistory && this.owns(generation, scope)) {
        this.heldRefresh = false; this.queueRefresh(true);
      }
    };
  }
  get oldestTranscriptSeq(): number { return this.revisionItems[0]?.seq ?? 0; }
  prefetchOlder(): void {
    if (this.connected && this.hasMoreMessages) this.transcript?.prefetchOlder(this.oldestTranscriptSeq);
  }
  /** An earlier page that cannot be read is reported by the Load more row with its Retry, not as a page notice. */
  async loadOlder(): Promise<boolean> {
    try { if (!this.transcript) return false; await this.transcript.older(); return true; }
    catch (error) {
      if (error instanceof HttpFailure && (error.status === 401 || error.status === 403)) this.failure(error as Error);
      return false;
    }
  }
  async readFullUserText(message: ChatMessage): Promise<string> {
    const repo = this.repository, owner = this.transcript;
    const target = this.target(), row = this.selected;
    const history = owner?.historyKey || '';
    const partial = this.revisionItems.find(item => item.id === message.itemId);
    const admitted = (): boolean => !!repo && this.repository === repo && !!owner && owner === this.transcript && (owner.historyKey || '') === history &&
      (message.role === 'user' || (!!message.supervisionActivity && this.chatCollaborationRolesEnabled())) &&
      message.ownerTarget === target && this.target() === target && !!message.itemId &&
      this.revisionItems.some(item => item.id === message.itemId && item.role === 'user' && item.kind === 'text' && this.itemTime(item) === message.at && item.seq === partial?.seq && item.text === partial?.text);
    if (!repo || !admitted()) throw new Error('request_updated');
    const path = '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/items/' + segment(message.itemId) + '/full';
    const data = await repo.call(path, 'GET', {}, '', admitted);
    const item = data as Object as TranscriptItem;
    if (!admitted() || item.id !== message.itemId || item.role !== 'user' || item.kind !== 'text' || !item.text) throw new Error('request_updated');
    if (message.supervisionActivity) return item.text;
    const content = parseMessageContent(messageDisplay(displayQuestionReply(item).text || '').text, false, !message.taskBrief);
    if (partial && (content.images.length || content.files.length)) {
      this.expandedAttachments.set(partial.id, { attachmentOnly:!content.text, history, seq:partial.seq, at:message.at, preview:displayQuestionReply(partial).text || '',
        images:content.images, files:content.files });
      this.renderedMessages = this.projectMessages(this.revisionItems, this.turnWorking());
      this.publishMessages();
    }
    return content.text;
  }
  async expandTurnProcess(reply: ChatMessage, isOpen: () => boolean): Promise<void> {
    const transcript = this.transcript, target = this.target();
    if (!transcript || reply.ownerTarget !== target) return;
    const valid = (): boolean => this.transcript === transcript && this.target() === target && this.connected && isOpen();
    let current: ChatMessage | undefined = reply;
    while (valid() && current?.partialProcess && this.hasMoreMessages) {
      const first = this.revisionItems[0]?.id;
      if (!await this.loadOlder() || !valid() || first === this.revisionItems[0]?.id) break;
      current = this.renderedMessages.find(m => m.itemId === reply.itemId && !!m.processIds);
    }
    if (!valid() || !current?.processIds) return;
    const ids = new Set(current.processIds);
    for (const m of this.renderedMessages) {
      if (!valid()) return;
      if (ids.has(m.id) && m.work?.inspectionSteps.some(step => step.kind === 'fold')) await this.expandWork(m);
    }
  }
  async expandWork(message: ChatMessage): Promise<void> {
    const transcript = this.transcript;
    if (!transcript || !message.work || message.ownerTarget !== this.target()) return;
    try {
      for (const step of message.work.inspectionSteps) {
        if (this.transcript !== transcript) return;
        if (step.kind === 'fold') await transcript.unfold(step.id);
      }
    } catch (error) { if (this.transcript === transcript) this.failure(error as Error); }
  }
  private decodeDecision(data: Record<string, Object>): Decision {
    const decision = decodeInteractionDecision(data);
    const nested = Wire.object(data, 'interaction');
    if (!decision.revision) decision.revision = Wire.text(data, 'revision', Wire.text(nested, 'revision'));
    decision.machine = Wire.text(data, 'machine_id', decision.machine);
    decision.session = Wire.text(data, 'session_id', decision.session);
    if (this.operationBlocked('/api/v1/interactions/' + segment(decision.id) + '/resolve')) decision.status = 'unknown';
    return decision;
  }
  sentForwards(message:ChatMessage):Record<string,Object>[] {
    if(message.ownerTarget!==this.target() || message.role!=='user' || !message.source)return [];
    const original=this.revisionItems.find((item:TranscriptItem)=>item.id===(message.itemId||message.id));
    return original?.text?forwardPrefix(original.text).entries.filter((r:Record<string,Object>)=>Wire.text(r,'kind')==='forward'):[];
  }
  sentDirectionReferences(message: ChatMessage): Record<string, Object>[] {
    if (message.ownerTarget !== this.target() || message.role !== 'user' || !message.source) return [];
    const item = this.revisionItems.find((v: TranscriptItem) => v.id === (message.itemId || message.id));
    if (!item?.text?.includes('direction_id=')) return [];
    return forwardPrefix(item.text).entries.filter((ref: Record<string, Object>) =>
      Wire.text(ref, 'kind') === 'context' && !!Wire.text(ref, 'direction_id'));
  }
  sentOtherSourceTitle(message:ChatMessage):string {
    if (!this.sentForwards(message).length && !this.sentDirectionReferences(message).length) return message.source;
    const item=this.revisionItems.find((v:TranscriptItem) => v.id===(message.itemId || message.id));
    return item?.text ? forwardPrefix(item.text).entries.filter((r:Record<string,Object>) =>
      Wire.text(r,'kind')!=='forward' && !(Wire.text(r, 'kind') === 'context' && Wire.text(r, 'direction_id')))
      .map((r:Record<string,Object>) => Wire.text(r,'title')).filter((v:string)=>!!v).join(' · ') : message.source;
  }
  canReadMention(row: ResourceRow): boolean {
    const data = row.readData();
    return (!row.group || row.group === this.profile.id) &&
      (!row.manager || row.manager === (this.profile.manager || this.rosterDefaultId)) &&
      !Wire.bool(data, 'deleted') && !Wire.bool(data, 'archived') && !Wire.bool(data, 'health') &&
      Wire.text(data, 'space') !== 'health' && this.capabilities(row).canRead;
  }
  directionMentionTarget(ref: Record<string, Object>): ResourceRow | undefined {
    const manager = Wire.text(ref, 'manager'), machine = Wire.text(ref, 'machine_id'), session = Wire.text(ref, 'session_id');
    const conversation = Wire.text(ref, 'conversation_id');
    if (!this.connected || !machine || !session || !Wire.text(ref, 'direction_id') ||
      (manager && manager !== (this.profile.manager || this.rosterDefaultId)) ||
      (conversation && conversation !== session) || Wire.text(ref, 'url') !==
        'persona://session/' + encodeURIComponent(machine) + '/' + encodeURIComponent(session)) return undefined;
    const rows = conversation ? this.conversations : this.sessions.concat(this.directorySessions);
    return rows.find((row: ResourceRow) => row.kind === (conversation ? 'conversation' : 'session') &&
      row.machine === machine && (row.session || row.id) === session && this.canReadMention(row));
  }
  forwardedOrigin(ref:Record<string,Object>):ResourceRow|undefined {
    const link=forwardOrigin(ref);if(!link)return undefined;
    const dir=this.forwardDirectory();
    return dir.conversations.concat(dir.sessions).find(r=>(!r.group||r.group===this.profile.id) &&
      r.machine===link.machine && (r.session||r.id)===link.session && this.capabilities(r).canRead);
  }
  sentForwardGroups(message:ChatMessage):Record<string,Object>[][] {
    if(message.ownerTarget!==this.target() || message.role!=='user' || !message.source)return [];
    const original=this.revisionItems.find((item:TranscriptItem)=>item.id===(message.itemId||message.id));
    return original?.text?forwardGroups(forwardPrefix(original.text).entries):[];
  }
  forwardDraftGroups():Record<string,Object>[][] {return forwardGroups(this.draftContexts(this.sourceContext));}
  hasForwardContext():boolean { return this.sourceContext.includes('"forward"') && draftForwardRows(this.sourceContext).length>0; }
  forwardContexts():Record<string,Object>[] { return draftForwardRows(this.sourceContext); }
  hasSendableContext():boolean {
    if (!this.sourceContext) return false;
    try {
      return this.draftContexts(this.sourceContext).some((ref:Record<string,Object>) =>
        !!Wire.text(ref,'kind') && !!(Wire.text(ref,'text') || Wire.text(ref,'id') || Wire.text(ref,'msg') || Wire.text(ref,'item_id') || Wire.text(ref,'title')));
    } catch (_) { return false; }
  }
  prepareMessageText(text:string=this.draft,attachmentNoteKey:string=''):string {
    const hasContext=this.hasSendableContext();
    if (!text.trim() && attachmentNoteKey) text=tr(attachmentNoteKey);
    else if (!text.trim() && hasContext) {
      const forwards=this.forwardContexts().length;
      text=tr(forwards>1 ? 'chat_forward_several_note' : forwards===1 ? 'chat_forward_single_note' : 'chat_context_only_note');
    }
    return hasContext ? withSourceContext(text,this.sourceContext,this.features) : text;
  }
  /** Target lists use only the directory captured for the originating Hub. */
  forwardDirectory():ClientModel {
    const root=this.directoryParent;
    return root && root.profile.id===this.profile.id && root.profile.hubId===this.profile.hubId ? root : this;
  }
  canForwardTo(row:ResourceRow,ended:boolean=true,allowSelected:boolean=false):boolean {
    if (!this.connected || (row.group && row.group!==this.profile.id) || !['session','conversation'].includes(row.kind) ||
      !row.id || !row.machine || !this.profile.id) return false;
    const endpoints=this.forwardDirectory();
    const current=endpoints.conversations.concat(endpoints.sessions).find(r=>r.kind===row.kind && r.id===row.id &&
      r.machine===row.machine && (!r.group || r.group===this.profile.id) && (!r.manager || !row.manager || r.manager===row.manager));
    if(!current)return false;
    const d=current.data(), effective=this.capabilities(current), caps=Wire.object(d,'capabilities');
    if(Wire.bool(d,'deleted') || Wire.has(d,'capabilities') && !Wire.bool(caps,'send'))return false;
    if (!effective.canSend || Wire.bool(d,'archived') || Wire.bool(d,'health') || Wire.bool(d,'is_health') ||
        Wire.text(d,'space')==='health' || Wire.text(d,'purpose')==='health' || Wire.text(d,'kind')==='health') return false;
    if (!allowSelected && this.selected.machine===row.machine && (this.selected.session||this.selected.id)===(row.session||row.id)) return false;
    if (row.kind==='conversation' || Wire.bool(d,'assistant')) return true;
    const machine=endpoints.machines.find((m:ResourceRow)=>m.id===row.machine && (!m.group || m.group===this.profile.id));
    return !!machine && Wire.bool(machine.data(),'online') && (ended || current.state.toLowerCase()!=='offline');
  }
  async receiveForward(target:ResourceRow,refs:Record<string,Object>[],images:DraftForwardImage[],transfer:string,admit:()=>boolean,allowSelected:boolean=false):Promise<void> {
    const generation=this.connectionGeneration(),scope=this.scope();
    const key=JSON.stringify([scopeKey({groupId:this.profile.id,managerId:target.manager || this.profile.manager}),target.kind,target.machine,target.id]);
    const current=():boolean=>admit() && this.owns(generation,scope) && this.canForwardTo(target,true,allowSelected);
    if(!current()) throw new Error('request_updated');
    const root=this.directoryParent || this, viewers:ClientModel[]=[root,...Array.from(root.views.values())];
    const active=viewers.filter((v:ClientModel)=>v.selected.id && v.target()===key && !v.draftLoading && !v.retired);
    for(const v of active) if(v.draftTimer!==-1){v.cancelDraftTimer();await v.persistDraft();}
    const snapshots=new Map<ClientModel,string>();
    for(const v of active)snapshots.set(v,v.draftRevision);
    const store=new ChatDraftStore(this.local);
    let merged=await store.appendForwards(key,refs,images,transfer,current);
    if(!current())throw new Error('request_updated');
    for(const v of active) if(v.target()===key && !v.retired) {
      if(v.draftRevision!==snapshots.get(v)){
        v.cancelDraftTimer();await v.persistDraft();
        merged=await store.appendForwards(key,refs,images,transfer,current);
      }
      if(!current() || v.target()!==key || v.retired)continue;
      v.draft=merged.text;v.sourceContext=merged.context;v.draftRevision=merged.revision;
    }
  }
  async removeForward(item:string,url:string):Promise<void> {
    const before=this.sourceContext,key=this.target(),old=this.draftRevision;
    const refs=this.draftContexts(before);const index=refs.findIndex((v:Record<string,Object>)=>Wire.text(v,'kind')==='forward' && Wire.text(v,'msg')===item && Wire.text(v,'url')===url);
    if(index<0)return;refs.splice(index,1);this.sourceContext=refs.length?JSON.stringify(Wire.payload(['contexts'],[refs])):'';this.draftRevision=util.generateRandomUUID();
    const current=this.draftRevision;
    try { await this.persistDraft();await new ChatDraftStore(this.local).discardForwardMedia(key,before,this.sourceContext); }
    catch (_) { if(this.target()===key && this.draftRevision===current){this.sourceContext=before;this.draftRevision=old;this.error='cache_unavailable';} }
  }
  async send(admit?: () => boolean, choiceText?: string): Promise<boolean> {
    if (admit && !admit()) return false;
    const fromDraft = choiceText === undefined, text = choiceText ?? this.draft;
    if (utf8Bytes(text) > 100000) { this.error = 'chat_attachment_text_too_large'; return false; }
    if (this.draftLoading || this.decisionBlocksMessage() || !this.canSend() || (!text.trim() && !this.hasSendableContext()) || ['pending', 'unknown'].includes(this.operationState)) return false;
    const prepared = fromDraft ? this.prepareMessageText(text) : text;
    if (utf8Bytes(prepared) > 100000) { this.error = 'chat_attachment_request_too_large'; return false; }
    if (this.demo && this.demoRepository) {
      try {
        const cur = this.sessionRow(this.selected);
        const isAsst = this.selected.kind === 'conversation' || Wire.bool(cur.data(), 'assistant');
        const applySwitch = !isAsst && (!!Wire.text(Wire.object(cur.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(this.selected.data(), 'pending_switch'), 'launcher'));
        this.demoRepository.sendLocal(this.selected, prepared, applySwitch);
        if (fromDraft) { this.sourceContext = ''; this.updateDraft(''); }
        await this.refresh();
        await this.loadChat(this.selected); return true;
      } catch (error) { this.failure(error as Error); return false; }
    }
    return this.dispatchMessage(this.repo(), this.selected, prepared, [], this.generation, this.scope(), this.target(),
      fromDraft ? text : undefined, fromDraft ? this.sourceContext : '', '', admit);
  }
  async sendPrepared(prepared: PreparedAttachmentSend, draft: string, context: string, admit?: () => boolean): Promise<boolean> {
    if (admit && !admit() || !prepared.repository || this.draftLoading || !this.canSend() || ['pending', 'unknown'].includes(this.operationState) ||
      !this.owns(prepared.generation, prepared.scope) || this.target() !== prepared.modelTarget || this.repository !== prepared.repository ||
      this.target(prepared.row) !== prepared.modelTarget || (!prepared.text.trim() && !prepared.images.length)) return false;
    if (this.draft !== draft || this.sourceContext !== context) { this.error = 'chat_attachment_selection_changed'; return false; }
    return this.dispatchMessage(prepared.repository, prepared.row, prepared.text, prepared.images, prepared.generation, prepared.scope, prepared.modelTarget, draft, context, JSON.stringify(prepared.snapshot), admit);
  }
  private lastDispatchUnknown: boolean = false;
  private async dispatchMessage(repo: HubRepository, row: ResourceRow, text: string, images: Object[], generation: number, scope: string, target: string, draft: string | undefined, context: string, attachmentSnapshot: string = '', admit?: () => boolean, presetId: string = ''): Promise<boolean> {
    this.lastDispatchUnknown = false;
    if ((row.session || row.id).includes('@') || Wire.bool(this.sessionRow(row).data(), 'is_subagent')) {
      this.error = 'relation_transcript_notice';
      return false;
    }
    const store = new ChatDraftStore(this.local), entry = new ChatOutboxEntry();
    const hub = this.profile.id, pairing = this.pairingRevision();
    const paired = (): boolean => (ClientModel.pairingEpochs.get(hub) || 0) === pairing && this.local.accepts('outbox:' + scope, entry.localEpoch);
    entry.id = presetId || util.generateRandomUUID(); entry.target = target; entry.text = text; entry.context = context;
    entry.draft = draft ?? text; entry.imageCount = images.length; entry.attachmentSnapshot = attachmentSnapshot;
    entry.at = Date.now(); entry.localEpoch = this.local.revision('outbox:' + scope);
    if (draft !== undefined) {
      if (!this.draftRevision) this.draftRevision = util.generateRandomUUID();
      entry.revision = this.draftRevision; this.cancelDraftTimer();
    }
    const draftCurrent = (): boolean => draft === undefined || this.draftRevision === entry.revision;
    entry.afterSequence = this.revisionItems.length ? this.revisionItems[this.revisionItems.length-1].seq : 0;
    const feedback = this.makeSendFeedback(row,entry);
    this.sendAttempts.set(target,feedback); this.feedbackChanged();
    this.activeMessages.add(entry.id); this.operationState = 'pending'; this.error = ''; let dispatched = false, staged = false;
    try {
      if (draft !== undefined) {
        const captured = new ChatDraft(); captured.text = draft; captured.context = context; captured.revision = entry.revision;
        await store.save(target, captured);
      }
      if (admit && !admit() || !this.owns(generation, scope) || this.target() !== target || this.repository !== repo) { feedback.finish(); this.feedbackChanged(); this.activeMessages.delete(entry.id); if (this.owns(generation, scope) && this.target() === target) { this.operationState = 'failed'; this.error = 'request_updated'; } return false; }
      if (context.includes('"forward"') && draftForwardRows(context).length) {
        const current=():boolean=>this.owns(generation,scope) && this.target()===target && this.repository===repo && this.draftRevision===entry.revision && (!admit || admit());
        const extras=await store.forwardedImages(target,context,4-images.length,current);
        images=images.concat(extras);entry.imageCount=images.length;
        if (utf8Bytes(JSON.stringify(Wire.payload(['text','images'],[text,images])))>=4*1024*1024) throw new Error('chat_attachment_request_too_large');
      }
      await store.stage(scope, entry); staged = true;
      if (admit && !admit() || !this.owns(generation, scope) || this.target() !== target || this.repository !== repo || !draftCurrent() || this.decisionBlocksMessage() || !this.canSend()) { feedback.finish(); this.feedbackChanged(); await store.settle(scope, entry.id, 'failed'); this.activeMessages.delete(entry.id); entry.state = 'failed'; if (this.owns(generation, scope) && this.target() === target) { this.operationState = 'failed'; this.error = 'request_updated'; this.publishMessages(); } return false; }
      this.localMessages = this.localMessages.filter((old: ChatOutboxEntry) => old.id !== entry.id).concat([entry]); this.publishMessages();
      const ownImageData = images.map((img: Object) => {
        const rec = img as Record<string, Object>;
        const data = typeof rec['data'] === 'string' ? rec['data'] as string : '';
        const mime = typeof rec['mime'] === 'string' && (rec['mime'] as string).trim() ? (rec['mime'] as string).trim() : 'image/jpeg';
        return data ? (mime + '\n' + data) : '';
      }).filter((v: string) => !!v);
      const ownSendText = restorableTextForOwnSend(
        text,
        draft,
        context,
        attachmentSnapshot,
        images.length,
        ClientModel.withdrawnStandInNotes()
      );
      this.ownSends.noteSend(target, entry.id, ownSendText, images.length, ownImageData, context, entry.at);
      void this.persistOwnSends(scope);
      dispatched = true;
      const currentRow = this.sessionRow(row);
      const isAssistant = row.kind === 'conversation' || Wire.bool(currentRow.data(), 'assistant');
      const applySwitch = !isAssistant && (!!Wire.text(Wire.object(currentRow.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(row.data(), 'pending_switch'), 'launcher'));
      const followUpPlan = this.followUpSendPlanFor(row, text);
      const reply = await repo.send(row, text, entry.id, '', images, (): boolean => (!admit || admit()) && this.owns(generation, scope) && this.target() === target && this.repository === repo && draftCurrent() && !this.decisionBlocksMessage() && this.canSend(), this.imageLimits(row).requestBytes, '', '', '', applySwitch, followUpPlan.steer);
      if (reply && Wire.text(reply,'delivered') === 'later') feedback.finish();
      else if (paired()) {
        const now = Date.now(); feedback.accept(now);
        if (feedback.visible(now) === 'processing') entry.acceptedAt = now;
      }
      this.feedbackChanged();
      if (reply && (row.kind === 'session' || row.kind === 'conversation') && Wire.text(reply, 'delivered') === 'later') {
        const raw = Wire.object(reply, 'undelivered'), held = HeldAgentMessage.from(raw);
        if (held?.id === entry.id && (this.allowsAssistantHeld(row) || !!held.computer.trim())) {
          if (!paired()) { this.activeMessages.delete(entry.id); return true; }
          this.heldOwner().heldChanged(scope);
          if (entry.state !== 'done' && this.owns(generation, scope) && this.repository === repo) {
            const source = this.heldSourceRow(row), data = source.data(), list = Wire.rows(data, 'undelivered');
            if (!list.some((item: Record<string, Object>) => Wire.text(item, 'id') === entry.id)) {
              data['undelivered'] = list.concat([raw]); source.raw = JSON.stringify(data);
            }
            // The other device may already have canceled this operation while its initial reply was in flight.
            this.queueRefresh();
          }
          this.activeMessages.delete(entry.id);
          // The manager now owns this operation. A later cancellation must not resurrect a local "sent" bubble.
          let cached = true;
          try { await store.cacheHeldMessage(scope, target, row, entry.id, raw, paired); }
          catch (_) { cached = false; if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
          try {
            await this.completeLocalDelivery(entry, scope, repo);
            if (cached) await store.discardEchoed(scope, [entry.id]);
            if (this.owns(generation, scope) && this.target() === target) {
              this.localMessages = this.localMessages.filter((item: ChatOutboxEntry) => item.id !== entry.id);
              this.syncOutboxState(); this.publishMessages();
            }
          } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
          return true;
        }
      }
    } catch (error) {
      feedback.finish(); this.feedbackChanged();
      if (entry.state === 'done') {
        this.activeMessages.delete(entry.id);
        try { await this.completeLocalDelivery(entry, scope, repo); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
        return true;
      }
      const preDispatchPendingAction = error instanceof HttpFailure && error.code === 'pending_action';
      const pending = !preDispatchPendingAction && error instanceof HttpFailure && error.resultPending;
      const unknown = !preDispatchPendingAction && (error instanceof HttpFailure ? error.resultUnknown : dispatched);
      this.lastDispatchUnknown = pending || unknown;
      this.activeMessages.delete(entry.id); entry.state = pending ? 'pending' : unknown ? 'unknown' : 'failed'; entry.confirmedPending = pending;
      if (staged) { try { await store.settle(scope, entry.id, entry.state); } catch (_) {} }
      if (this.owns(generation, scope) && this.target() === target) {
        this.operationState = entry.state; this.failure(error as Error); if (unknown) this.error = pending ? 'pending' : 'result_unknown'; this.publishMessages();
      }
      return false;
    }
    this.activeMessages.delete(entry.id);
    // The acknowledgement belongs to the captured draft even if its destination is no longer on screen.
    try { await this.completeLocalDelivery(entry, scope, repo); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
    if (this.owns(generation, scope) && this.target() === target) {
      try { await this.loadChat(row); } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
    }
    return true;
  }
  async useMessageContext(message: ChatMessage): Promise<void> {
    if (!message.text || message.ownerTarget !== this.target() ||
      (!message.historical && !this.messages.some((item: ChatMessage) => item.id === message.id && item.text === message.text))) return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (utf8Bytes(message.text) > 100000) { this.error = 'chat_attachment_text_too_large'; return; }
    this.sourceContext = JSON.stringify(Wire.payload(['kind', 'title', 'item_id', 'machine_id', 'session_id', 'manager', 'text'],
      ['message', this.selected.title || tr('message'), message.itemId || message.id, this.selected.machine, this.selected.session || this.selected.id, this.profile.manager, message.text]));
    this.draftRevision = util.generateRandomUUID();
    try { await this.persistDraft(); } catch (_) { if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable'; }
  }
  private matchesMessageSelection(source: string, plain: boolean, selection: string): boolean {
    const lifted = liftedMessageWords(source, plain);
    if (lifted.includes(selection)) return true;
    const norm = (value: string): string => value.replace(/\s+/g, ' ').trim();
    const target = norm(selection);
    if (!target) return false;
    if (norm(lifted).includes(target)) return true;
    if (!plain && norm(markdownVisibleText(parseMarkdown(source))).includes(target)) return true;
    return false;
  }
  async quoteMessageContext(message: ChatMessage, author: string, selection?: string): Promise<boolean> {
    const target=this.target(),generation=this.generation,scope=this.scope();
    if (this.draftLoading || !message.text || message.ownerTarget!==target ||
      (!message.historical && !this.messages.some((item:ChatMessage) => item.id===message.id && item.text===message.text))) return false;
    const text=selection===undefined ? message.text : selection.trim();
    if (!text || selection!==undefined && !this.matchesMessageSelection(message.text,message.role==='user',text)) return false;
    const previous=this.sourceContext,previousRevision=this.draftRevision,refs=this.draftContexts(previous);
    const id=message.itemId || message.id,part=selection===undefined ? '' : 'selection';
    if (id && refs.some((ref:Record<string,Object>) => Wire.text(ref,'kind')==='quote' && Wire.text(ref,'msg')===id &&
      Wire.text(ref,'part')===part && (!part || Wire.text(ref,'text')===text))) return true;
    const ref=Wire.payload(['kind','title','url','msg','text'],['quote',author,'',id,text]);
    if (part) ref['part']=part;
    refs.push(ref);
    const next=this.serializeDraftContexts(refs);
    if (utf8Bytes(next)>100000) { this.error='chat_attachment_text_too_large'; return false; }
    const revision=util.generateRandomUUID(); this.sourceContext=next; this.draftRevision=revision;
    const current=():boolean => this.owns(generation,scope) && this.target()===target && this.draftRevision===revision;
    try { await this.persistDraft(); return current(); }
    catch (_) {
      if (current()) { this.sourceContext=previous; this.draftRevision=previousRevision; this.error='cache_unavailable'; }
      return false;
    }
  }
  private todoCreatingKeys: Set<string> = new Set();
  healthSnapshotBacking(): HealthSnapshotBacking {
    return new LocalHealthSnapshotStorage(this.local);
  }

  insertDraftText(snippet: string): void {
    const clean = (snippet || '').trim();
    if (!clean) return;
    const next = this.draft.trim() ? (this.draft.trimEnd() + '\n' + clean) : clean;
    if (utf8Bytes(next) > 100000) return;
    this.draft = next;
    this.draftRevision = util.generateRandomUUID();
  }

  async createTodoFromText(
    rawText: string,
    sourceTitle: string = '',
    dueDate: string = '',
    dueAt: string = '',
    location: string = '',
    locationPrefix: string = ''
  ): Promise<boolean> {
    const cleaned = (rawText || '').trim();
    if (!cleaned || (!this.connected && !this.demo)) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const lines = cleaned.split(/\r?\n/).map((line: string): string => line.trim()).filter((line: string): boolean => line.length > 0);
    const firstLine = (lines[0] || cleaned).slice(0, 120).trim();
    if (!firstLine) return false;
    const dedupKey = scope + '\0' + firstLine;
    if (this.todoCreatingKeys.has(dedupKey)) return false;
    this.todoCreatingKeys.add(dedupKey);
    const noteParts: string[] = [];
    if (sourceTitle.trim()) noteParts.push(sourceTitle.trim());
    if (location.trim()) {
      const label = locationPrefix.trim() ? (locationPrefix.trim() + ' ') : '';
      noteParts.push(label + location.trim());
    }
    if (cleaned !== firstLine) noteParts.push(cleaned.slice(0, 4000));
    const body = Wire.payload(['title'], [firstLine]);
    if (noteParts.length > 0) body['notes'] = noteParts.join('\n\n');
    if (dueAt.trim()) body['due_at'] = dueAt.trim();
    else if (dueDate.trim()) body['due_date'] = dueDate.trim();
    try {
      await repo.call('/api/v1/todos', 'POST', body, '', (): boolean => this.owns(generation, scope));
      if (this.owns(generation, scope)) {
        this.todoRead.change++;
        this.refreshPhoneList('todo', repo, generation, scope, false).catch(() => {});
      }
      return true;
    } catch (_) {
      return false;
    } finally {
      this.todoCreatingKeys.delete(dedupKey);
    }
  }

  async applyWidgetTodoToggle(todoId: string, done: boolean, manager: string = ''): Promise<WidgetTodoToggleResult> {
    const cleanId = (todoId || '').trim();
    if (!cleanId) return 'drop';
    if (!this.connected && !this.demo) return 'retry';
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    // Wave 1 (#34278): Core /tasks writes must name the task's owning manager; the Widget WAL
    // entry carries it. The repo also sends the active profile manager header.
    const cleanManager = (manager || '').trim() || this.profile.manager || '';
    const path = '/api/v1/tasks/' + segment(cleanId) + (cleanManager ? '?manager=' + segment(cleanManager) : '');
    if (this.operationBlocked(path)) return 'retry';
    try {
      await repo.call(path, 'PATCH', Wire.payload(['done'], [done]), '', (): boolean => this.owns(generation, scope));
      if (this.owns(generation, scope)) {
        this.todoRead.change++;
        this.refreshPhoneList('todo', repo, generation, scope, false).catch(() => {});
      }
      return 'applied';
    } catch (error) {
      if (
        error instanceof HttpFailure &&
        (error.status === 400 || error.status === 403 || error.status === 404 || error.status === 410 || error.status === 422)
      ) {
        return 'drop';
      }
      return 'retry';
    }
  }
  @Trace interruptPendingKey: string = '';
  private interruptIdentity(): string { return JSON.stringify([this.generation, this.target()]); }
  /** A turn is running. A row the hub reports as working only because of background work (background_working) has
   *  ended its turn: its closing reply, next-step box and finished plan show as for an idle session. */
  turnWorking(): boolean {
    const snapshot = this.composerSession(), row = snapshot.row, data = snapshot.data;
    if (Wire.bool(data, 'background_working')) return false;
    return row.state === 'working' || Wire.text(data, 'status') === 'working' || Wire.bool(data, 'working') ||
      this.selected.kind === 'session' && Wire.text(data, 'status', row.state) === 'blocked';
  }
  assistantReplyWorking(): boolean { return this.selected.kind === 'conversation' && this.turnWorking(); }
  followUpDeliveryOptions(row?: ResourceRow, controlOrEdit?: boolean): FollowUpDeliveryOptions {
    const targetRow = row ?? this.selected;
    const liveRow = this.sessionRow(targetRow);
    const data = liveRow.data();
    const assistant = targetRow.kind === 'conversation' || Wire.bool(data, 'assistant');
    const targetId = this.target(targetRow);
    const cardWaits = (this.target() === targetId && (!!this.decision || this.pendingDecisions.length > 0)) ||
      Wire.number(data, 'pending_interactions') > 0;
    const heldBackground = hasHeldBackgroundWait(data);
    return {
      assistant,
      interject: this.interjectBackgroundSupported && this.interjectBackground,
      interjectAvailable: this.interjectBackgroundSupported,
      backgroundEnded: isBackgroundOnlySession(data),
      heldBackground,
      cardWaits,
      controlOrEdit
    };
  }
  followUpSendPlanFor(row: ResourceRow, text: string, controlOrEdit: boolean = false): FollowUpSendPlan {
    const liveRow = this.sessionRow(row);
    const trimmed = text.trim();
    const isControl = controlOrEdit || trimmed === '/clear' || trimmed === '/compact';
    return followUpSendPlan(liveRow.data(), this.followUpDeliveryOptions(row, isControl));
  }
  followUpWillQueue(): boolean {
    if (!this.isChat()) return false;
    const liveRow = this.sessionRow(this.selected);
    return followUpDeliveryMode(liveRow.data(), this.followUpDeliveryOptions(this.selected)) === 'queue';
  }
  agentQueuesMessages(): boolean {
    if (this.selected.kind !== 'session' || !this.turnWorking()) return false;
    if (this.interjectBackgroundSupported && this.interjectBackground) {
      return this.followUpWillQueue();
    }
    return true;
  }
  stopPending(): boolean { return this.interruptPendingKey === this.interruptIdentity(); }
  private interruptibleTurn(): boolean {
    if (!this.isChat() || !this.canInterrupt()) return false;
    const snapshot = this.composerSession(), row = snapshot.row, data = snapshot.data, status = Wire.text(data, 'status', row.state);
    if (status === 'offline' || Wire.bool(data, 'archived') || Wire.bool(data, 'deleted')) return false;
    return this.turnWorking() || status === 'blocked' ||
      (this.transcriptKey === this.target() && this.transcript?.liveActive === true);
  }
  canStop(): boolean {
    const path = '/api/v1/sessions/' + encodeURIComponent(this.selected.machine) + '/' + encodeURIComponent(this.selected.session || this.selected.id) + '/interrupt';
    return this.interruptibleTurn() && this.interruptPendingKey !== this.interruptIdentity() && !this.operationBlocked(path);
  }
  async stop(admission?: () => boolean): Promise<boolean> {
    if (!this.canStop() || admission && !admission()) return false;
    const generation = this.generation, scope = this.scope(), target = this.target(), row = this.selected, repo = this.repo();
    const feedback = this.sendAttempts.get(target);
    const pending = this.interruptIdentity(), admit = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && this.interruptibleTurn() && (!admission || admission());
    this.interruptPendingKey = pending;
    try { await repo.stop(row, admit); } catch (error) {
      if (this.owns(generation, scope) && this.target() === target && this.repository === repo) this.failure(error as Error);
      return false;
    } finally { if (this.interruptPendingKey === pending) this.interruptPendingKey = ''; }
    if (feedback && this.owns(generation,scope) && this.sendAttempts.get(target) === feedback) await this.endSendFeedback(scope,target,feedback);
    if (!this.owns(generation, scope) || this.target() !== target || this.repository !== repo) return false;
    if (this.demo && this.demoRepository === repo) this.refreshDemo(); else this.queueRefresh();
    return true;
  }
  /** Clears a terminal Agent's context in place (POST …/clear, `session_clear`; web lib/session-clear.ts). The Agent
   *  may come back under a new session id, which is then opened in its place. False when it failed (`detail` says why). */
  async clearSession(row: ResourceRow): Promise<boolean> {
    const mid = row.machine, sid = row.session || row.id;
    if (!this.connected || !mid || !sid) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    let next = sid;
    try {
      const resp = await repo.call('/api/v1/sessions/' + encodeURIComponent(mid) + '/' + encodeURIComponent(sid) + '/clear',
        'POST', {}, util.generateRandomUUID(), () => this.owns(generation, scope) && this.repository === repo);
      next = Wire.text(resp, 'session_id').trim() || sid;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo) this.failure(error as Error);
      return false;
    }
    if (!this.owns(generation, scope) || this.repository !== repo) return false;
    await this.refresh().catch(() => {});
    if (next !== sid && this.owns(generation, scope) && (this.selected.session || this.selected.id) === sid) {
      const created = this.sessions.find((item: ResourceRow) => item.machine === mid && (item.session || item.id) === next);
      if (created) await this.select(created);
    }
    return true;
  }
  async sendOwnerApprovalPhrase(decision: Decision, admit?: () => boolean, ackHardBlocks: boolean = false): Promise<boolean> {
    if (admit && !admit()) return false;
    if (!this.connected || !interactionCanSubmit(decision)) return false;
    const rawData = interactionRawData(decision);
    const phrase = extractOwnerApprovalPhrase(rawData);
    if (!interactionCanUseOwnerApprovalPhrase(decision, '', undefined, '', ackHardBlocks)) {
      this.error = 'request_updated';
      return false;
    }
    const machine = decision.machine || Wire.text(rawData, 'machine_id') || this.selected.machine;
    const session = decision.session || Wire.text(rawData, 'session_id') ||
      (this.selected.kind === 'session' ? (this.selected.session || this.selected.id) : '');
    if (!phrase || !machine || !session) {
      this.error = 'request_updated';
      return false;
    }
    const canApproveTarget = (): boolean => {
      if (!this.connected || this.viewerRole === 'answer_only') return false;
      const targetSession = this.sessions.find((item: ResourceRow) =>
        item.machine === machine && (item.session || item.id) === session
      );
      if (targetSession) return this.capabilities(targetSession).canApprove;
      const selectedTargetMatches = this.selected.kind === 'session' &&
        this.selected.machine === machine &&
        (this.selected.session || this.selected.id) === session;
      return selectedTargetMatches ? this.canApprove() : true;
    };
    if (!canApproveTarget()) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const raw = decision.raw;
    const dispatch = (): boolean => this.owns(generation, scope) && this.repository === repo &&
      decision.status === 'pending' && decision.raw === raw && canApproveTarget() && (!admit || admit());
    this.error = '';
    const opId = util.generateRandomUUID().toLowerCase();
    const replyBody = buildOwnerApprovalReplyBody(decision.id, Wire.text(rawData, 'created_at'), phrase, opId);
    decision.status = 'pending';
    try {
      const reply = await repo.replyOwnerApproval(machine, session, replyBody, opId, dispatch);
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== decision.id) {
        throw new HttpFailure(502, 'owner_approval_unconfirmed');
      }
      decision.status = 'resolved';
      this.pendingDecisions = this.pendingDecisions.filter((item: Decision): boolean => item.id !== decision.id);
      if (this.decision?.id === decision.id) this.decision = undefined;
      this.queueRefresh();
      return true;
    } catch (error) {
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'open';
      this.failure(error as Error);
      return false;
    }
  }

  /** Asks about an assistant-owned approval without answering it (`POST /api/v1/interactions/{id}/clarify`,
   *  `can_clarify`). `clientMsgId` stays the same for a retry of the same words. Throws when it was not delivered. */
  async askAboutApproval(decision: Decision, text: string, clientMsgId: string): Promise<void> {
    const length = Array.from(text.trim()).length; // core/ApprovalQuestion.ts approvalQuestionReady
    if (!this.connected || length === 0 || length > 1000) throw new Error('request_updated');
    const createdAt = Wire.text(interactionRawData(decision), 'created_at');
    const headers: Record<string, string> | undefined = createdAt ? { 'X-Persona-Interaction-Created-At': createdAt } : undefined;
    await this.repo().call('/api/v1/interactions/' + encodeURIComponent(decision.id) + '/clarify', 'POST',
      Wire.payload(['text', 'client_msg_id'], [text, clientMsgId]), clientMsgId, undefined, false, undefined, false, undefined, headers);
  }
  async answer(option: string, values: Record<string, Object>, expected?: Decision, admit?: () => boolean, fromCard: boolean = false): Promise<void> {
    if (admit && !admit()) return;
    if (!this.canApprove()) return;
    const row = this.selected, target = this.target();
    let decision = expected ? this.pendingDecisions.find((item: Decision): boolean => item.id === expected.id && item.raw === expected.raw) : this.decision;
    if (!decision && expected && !this.pendingDecisionTarget && this.pendingDecisions.length === 0 && this.decision === expected) decision = expected;
    if (!decision || expected && (expected.id !== decision.id || expected.raw !== decision.raw || expected.machine !== decision.machine || expected.session !== decision.session)) { this.error = 'request_updated'; return; }
    const session = row.session || row.id;
    if (this.pendingDecisionTarget && (this.pendingDecisionTarget !== target || !this.pendingDecisions.some((item: Decision): boolean => item === decision) ||
      decision.machine !== row.machine || decision.session !== session || row.manager && row.manager !== this.profile.manager)) {
      this.error = 'request_updated'; return;
    }
    if (!interactionCanSubmit(decision)) return;
    this.error = '';
    const personaQuestion = isPersonaAskUserQuestion(decision, row.kind);
    const request = new Decision();
    request.id = decision.id; request.raw = decision.raw; request.kind = decision.kind; request.revision = decision.revision;
    request.machine = decision.machine; request.session = decision.session; request.prompt = decision.prompt;
    request.options = decision.options.slice(); request.fields = decision.fields.slice(); request.status = decision.status;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo &&
      (this.pendingDecisionTarget === target ? this.pendingDecisions.some((item: Decision): boolean => item === decision) :
        !this.pendingDecisionTarget && this.pendingDecisions.length === 0 && this.decision === decision);
    const ownedDecision = decision, previousState = this.operationState; let retiredBeforeSend = false;
    const dispatch = (): boolean => { const allowed = current() && ownedDecision.status === 'pending' && ownedDecision.raw === request.raw && this.canApprove() && (!admit || admit()); if (!allowed) retiredBeforeSend = true; return allowed; };
    if (option === 'owner_reply') {
      const rawData = interactionRawData(decision);
      const phrase = extractOwnerApprovalPhrase(rawData);
      const requestedPhrase = Wire.text(values, 'phrase');
      const targetMachine = decision.machine || Wire.text(rawData, 'machine_id') || row.machine;
      const targetSession = decision.session || Wire.text(rawData, 'session_id') || session;
      const selectedSender = typeof values['selected_sender'] === 'string' ? (values['selected_sender'] as string) : '';
      const editedText = typeof values['edited_text'] === 'string' ? (values['edited_text'] as string) : undefined;
      const denyReason = Wire.text(values, 'message') || Wire.text(values, 'feedback');
      const ackHardBlocks = values['ack_hard_blocks'] === true;
      if (!phrase || !interactionCanUseOwnerApprovalPhrase(decision, selectedSender, editedText, denyReason, ackHardBlocks) ||
        (requestedPhrase && requestedPhrase !== phrase) || !targetMachine || !targetSession) {
        this.error = 'request_updated';
        return;
      }
      const opId = util.generateRandomUUID().toLowerCase();
      const createdAt = Wire.text(rawData, 'created_at');
      const replyBody = buildOwnerApprovalReplyBody(decision.id, createdAt, phrase, opId);
      decision.status = 'pending';
      this.operationState = 'pending';
      try {
        const reply = await repo.replyOwnerApproval(targetMachine, targetSession, replyBody, opId, dispatch);
        if (!current()) return;
        if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== decision.id) {
          throw new HttpFailure(502, 'owner_approval_unconfirmed');
        }
      } catch (error) {
        if (!current()) return;
        if (retiredBeforeSend) {
          if (decision.status === 'pending' && decision.raw === request.raw) {
            decision.status = 'open';
            if (this.operationState === 'pending') this.operationState = previousState;
          }
          return;
        }
        const gone = error instanceof HttpFailure && error.status === 410;
        decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : gone ? 'cancelled' : 'open';
        this.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
        this.failure(error as Error);
        if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.loadChat(row);
        return;
      }
      if (!current()) return;
      decision.status = 'resolved';
      this.operationState = 'done';
      if (this.demo && this.demoRepository === repo) this.refreshDemo();
      try { await this.loadChat(row); } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
      return;
    }
    let submittedResolution: Record<string, Object> | undefined = undefined;
    try { submittedResolution = interactionResolution(request, option, values); } catch (_) {}
    decision.status = 'pending';
    if (!personaQuestion) this.operationState = 'pending';
    let resolveResult: Record<string, Object> = {};
    try {
      resolveResult = await repo.resolve(request, option, values, util.generateRandomUUID(), dispatch, fromCard);
    } catch (error) {
      if (!current()) return;
      if (retiredBeforeSend) {
        if (decision.status === 'pending' && decision.raw === request.raw) {
          decision.status = 'open';
          if (!personaQuestion && this.operationState === 'pending') this.operationState = previousState;
        }
        return;
      }
      const gone = error instanceof HttpFailure && error.status === 410;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : gone ? 'cancelled' : 'open';
      if (!personaQuestion) this.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
      this.failure(error as Error);
      if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.loadChat(row);
      return;
    }
    if (!current()) return;
    if (resolveResult['already'] === true && decision.kind === 'question') {
      const resInfo = parseResolutionInfo(resolveResult);
      if (resInfo.answered_by === 'assistant') {
        this.keepDelegatedAnswer(decision, resInfo.answered_by, resInfo.reason, resInfo.answers);
      }
    }
    const serverResolution = Wire.object(resolveResult, 'resolution');
    const authoritativeResolution = resolveResult['already'] === true && Object.keys(serverResolution).length > 0
      ? serverResolution
      : submittedResolution;
    if (authoritativeResolution) {
      decision.resolution = authoritativeResolution;
      if (expected && expected !== decision) expected.resolution = authoritativeResolution;
    }
    const viaWire = answeredViaToWire(parseAnsweredVia(resolveResult['answered_via']));
    if (viaWire) {
      const parsedRaw = Wire.parse(decision.raw);
      parsedRaw['answered_via'] = viaWire;
      decision.raw = JSON.stringify(parsedRaw);
      if (expected && expected !== decision) expected.raw = decision.raw;
    }
    decision.status = 'resolved';
    if (expected && expected !== decision) expected.status = 'resolved';
    if (!personaQuestion) this.operationState = 'done';
    if (this.demo && this.demoRepository === repo) this.refreshDemo();
    // A refresh failure cannot turn an acknowledged approval into another sendable decision.
    try { await this.loadChat(row); } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
  }
  private commitResourceRows(
    rows: ResourceRow[],
    kind: string,
    filtered: boolean,
    knowledgeKind: string = '',
    query: string | undefined = undefined
  ): void {
    this.resourceRows = rows;
    this.committedResourceListKind = kind;
    this.committedResourceFiltered = filtered;
    this.committedKnowledgeKind = kind === 'knowledge' ? knowledgeKind : '';
    this.committedKnowledgeSearchQuery = kind === 'knowledge' && filtered ? query : undefined;
    this.committedResourceEpoch++;
    this.committedFilteredRefreshSeq++;
    this.clearFilteredSearchRecovery();
  }
  private reconcileCommittedResourceRows(kind: string, rows: readonly ResourceRow[], knowledgeKind: string = ''): void {
    if (this.committedResourceListKind === kind && !this.committedResourceFiltered &&
      (kind !== 'knowledge' || this.committedKnowledgeKind === knowledgeKind)) {
      this.resourceRows = rows.slice();
      if (kind === 'knowledge') {
        const seq = ++this.committedFilteredRefreshSeq;
        this.committedFilteredRefreshCommittedSeq = seq;
        if (this.committedFilteredRecoveryEpoch === this.committedResourceEpoch &&
          !this.committedFilteredRecoveryFiltered &&
          this.committedFilteredRecoveryKind === knowledgeKind) {
          this.clearFilteredSearchRecovery();
        }
      }
      return;
    }
    if (kind === 'knowledge' && this.committedResourceListKind === 'knowledge') {
      if (this.committedResourceFiltered) return;
      if (this.committedKnowledgeKind && knowledgeKind && this.committedKnowledgeKind !== knowledgeKind) return;
    }
    if (!this.resourceRows.some((item: ResourceRow) => item.kind === kind)) return;
    const byKey = new Map<string, ResourceRow>();
    for (const item of rows) byKey.set(item.key(), item);
    let changed = false;
    const next = this.resourceRows.map((item: ResourceRow) => {
      if (item.kind !== kind) return item;
      if (kind === 'knowledge' && knowledgeKind && item.path && item.path !== knowledgeKind) return item;
      const updated = byKey.get(item.key());
      if (updated && updated !== item &&
        (kind !== 'knowledge' || !item.path || !updated.path || item.path === updated.path)) {
        changed = true;
        return updated;
      }
      return item;
    });
    if (changed) this.resourceRows = next;
  }
  async listResources(kind: string): Promise<void> {
    this.error = ''; this.resourceListBusy = true; this.busy = true;
    const generation = this.generation, scope = this.scope();
    const listSeq = ++this.resourceListSeq;
    this.activeResourceListKind = kind;
    this.activeKnowledgeSearchQuery = undefined;
    let uncommittedKnowledgeSeq = 0;
    try {
      if (kind === 'todo' || kind === 'inbox') {
        if (this.demo) {
          const rows = kind === 'todo' ? await this.repo().todos() : await this.repo().inbox();
          if (!this.owns(generation, scope) || this.resourceListSeq !== listSeq) return;
          this.commitResourceRows(rows, kind, false);
          if (kind === 'todo') this.todos = rows;
          else this.inbox = rows;
        } else {
          const readState = kind === 'todo' ? this.todoRead : this.inboxRead;
          let attempts = 0;
          while (this.owns(generation, scope) && this.resourceListSeq === listSeq && attempts < 3) {
            attempts++;
            const change = readState.change;
            const rows = kind === 'todo' ? await this.refreshTodosSnapshot(true) : await this.refreshInboxSnapshot(true);
            if (!this.owns(generation, scope) || this.resourceListSeq !== listSeq) return;
            if (readState.change === change) {
              this.commitResourceRows(rows, kind, false);
              break;
            }
            if (readState.snapshot === JSON.stringify([generation, scope, readState.change])) {
              this.commitResourceRows(kind === 'todo' ? this.todos : this.inbox, kind, false);
              break;
            }
          }
        }
      } else {
        const kKind = this.knowledgeKind;
        const kSeq = ++this.knowledgeCacheSeq;
        let rows: ResourceRow[];
        this.knowledgeCacheInFlight++;
        this.knowledgeCachePendingSeq = kSeq;
        this.knowledgeCachePendingKind = kKind;
        try {
          rows = await this.repo().knowledge(kKind);
        } catch (error) {
          uncommittedKnowledgeSeq = kSeq;
          throw (error instanceof Error ? error : new Error(String(error)));
        } finally {
          this.knowledgeCacheInFlight = Math.max(0, this.knowledgeCacheInFlight - 1);
          if (this.knowledgeCachePendingSeq === kSeq) {
            this.knowledgeCachePendingSeq = 0;
            this.knowledgeCachePendingKind = '';
          }
        }
        if (!this.commitUnfilteredKnowledgeSnapshot(rows, generation, scope, kKind, kSeq)) {
          uncommittedKnowledgeSeq = kSeq;
        }
        if (!this.owns(generation, scope) || this.resourceListSeq !== listSeq) return;
        if (this.knowledgeKind !== kKind) return;
        this.commitResourceRows(rows, 'knowledge', false, kKind);
      }
    } catch (error) { if (this.owns(generation, scope) && this.resourceListSeq === listSeq) this.failure(error as Error); }
    finally {
      if (this.owns(generation, scope) && this.resourceListSeq === listSeq && this.resourceListBusy) {
        this.resourceListBusy = false;
        this.busy = false;
      }
      if (uncommittedKnowledgeSeq > 0) {
        await this.recoverDelegatedKnowledgeCacheIfNeeded(uncommittedKnowledgeSeq);
      }
    }
  }
  private async refreshTodosAfterSupersededMutation(generation: number, scope: string, target: string): Promise<void> {
    try {
      await this.refreshTodosSnapshot(true);
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target) {
        this.failure(error as Error);
      }
    }
  }
  private async refreshInboxAfterSupersededMutation(generation: number, scope: string, target: string): Promise<void> {
    if (!this.connected || this.demo) return;
    try {
      await this.refreshInboxSnapshot(true);
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target) {
        this.failure(error as Error);
      }
    }
  }
  private async reconcileActiveResourceAfterMutation(kind: string, generation: number, scope: string, target: string): Promise<void> {
    if (kind === 'todo') this.todoRead.change++;
    else if (kind === 'inbox') {
      this.inboxRead.change++;
      this.repository?.invalidateInFlightGets?.('/api/v1/inbox');
    }
    const activeKind = this.activeResourceListKind;
    if (activeKind === '' || activeKind === kind) {
      if (kind === 'knowledge' && this.activeKnowledgeSearchQuery !== undefined) {
        await this.searchKnowledge(this.activeKnowledgeSearchQuery);
      } else {
        await this.listResources(kind);
      }
    } else if (kind === 'todo') {
      await this.refreshTodosAfterSupersededMutation(generation, scope, target);
    } else if (kind === 'inbox') {
      await this.refreshInboxAfterSupersededMutation(generation, scope, target);
    }
  }
  private syncSelectedFromResourceRows(kind: string, rows: readonly ResourceRow[], knowledgeKind: string = ''): void {
    if (this.selected.kind !== kind) return;
    if (kind === 'knowledge' && knowledgeKind && this.selected.path && this.selected.path !== knowledgeKind) return;
    const matched = rows.find((item: ResourceRow) =>
      item.key() === this.selected.key() &&
      (kind !== 'knowledge' || !this.selected.path || !item.path || item.path === this.selected.path)
    );
    if (matched) this.selected = matched;
  }
  private armKnowledgeCacheRecovery(
    afterSeq: number,
    mutationEpoch: number,
    generation: number,
    scope: string,
    target: string,
    kind: string
  ): void {
    if (this.knowledgeCacheRecoveryEpoch < 0 ||
      this.knowledgeCacheRecoveryGen !== generation ||
      this.knowledgeCacheRecoveryScope !== scope ||
      mutationEpoch > this.knowledgeCacheRecoveryEpoch ||
      (mutationEpoch === this.knowledgeCacheRecoveryEpoch && afterSeq >= this.knowledgeCacheRecoveryAfterSeq)) {
      this.knowledgeCacheRecoveryAfterSeq = afterSeq;
      this.knowledgeCacheRecoveryEpoch = mutationEpoch;
      this.knowledgeCacheRecoveryGen = generation;
      this.knowledgeCacheRecoveryScope = scope;
      this.knowledgeCacheRecoveryTarget = target;
      this.knowledgeCacheRecoveryKind = kind;
    }
  }
  private clearKnowledgeCacheRecovery(): void {
    this.knowledgeCacheRecoveryAfterSeq = -1;
    this.knowledgeCacheRecoveryEpoch = -1;
    this.knowledgeCacheRecoveryGen = 0;
    this.knowledgeCacheRecoveryScope = '';
    this.knowledgeCacheRecoveryTarget = '';
    this.knowledgeCacheRecoveryKind = '';
  }
  private async recoverDelegatedKnowledgeCacheIfNeeded(failedSeq: number): Promise<void> {
    const afterSeq = this.knowledgeCacheRecoveryAfterSeq;
    const recoveryEpoch = this.knowledgeCacheRecoveryEpoch;
    if (afterSeq < 0 || recoveryEpoch < 0 || failedSeq <= afterSeq) return;
    const gen = this.knowledgeCacheRecoveryGen;
    const scope = this.knowledgeCacheRecoveryScope;
    const target = this.knowledgeCacheRecoveryTarget;
    if (!this.owns(gen, scope) || this.knowledgeMutationEpoch !== recoveryEpoch) {
      this.clearKnowledgeCacheRecovery();
      return;
    }
    const initialKind = this.knowledgeKind;
    if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === initialKind) {
      this.clearKnowledgeCacheRecovery();
      return;
    }
    if (this.knowledgeRecoveryAttemptedKinds.has(initialKind)) {
      this.clearKnowledgeCacheRecovery();
      return;
    }
    const initialPending = this.knowledgeCachePendingSeq > afterSeq &&
      this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
      this.knowledgeCachePendingKind === initialKind;
    if (initialPending) return;
    this.clearKnowledgeCacheRecovery();
    for (let hop = 0; hop < 2; hop++) {
      if (!this.owns(gen, scope) || this.knowledgeMutationEpoch !== recoveryEpoch) return;
      const kind = this.knowledgeKind;
      if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === kind) return;
      if (this.knowledgeRecoveryAttemptedKinds.has(kind)) return;
      const hasNewerPending = this.knowledgeCachePendingSeq > afterSeq &&
        this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
        this.knowledgeCachePendingKind === kind;
      if (hasNewerPending) {
        if (this.knowledgeCacheRecoveryAfterSeq < 0) {
          this.armKnowledgeCacheRecovery(afterSeq, recoveryEpoch, gen, scope, target, kind);
        }
        return;
      }
      this.knowledgeRecoveryAttemptedKinds.add(kind);
      await this.refreshUnfilteredKnowledgeCache(gen, scope, target, kind);
      if (!this.owns(gen, scope) || this.knowledgeMutationEpoch !== recoveryEpoch) return;
      if (this.knowledgeKind === kind) return;
    }
  }
  private commitUnfilteredKnowledgeSnapshot(
    rows: ResourceRow[],
    generation: number,
    scope: string,
    kind: string,
    kSeq: number
  ): boolean {
    if (!this.owns(generation, scope) || this.knowledgeKind !== kind || this.knowledgeCacheSeq !== kSeq) return false;
    this.knowledgeCacheCommittedSeq = kSeq;
    this.knowledgeCacheCommittedKind = kind;
    if (this.knowledgeCacheRecoveryAfterSeq >= 0 && kSeq > this.knowledgeCacheRecoveryAfterSeq) {
      this.clearKnowledgeCacheRecovery();
    }
    this.knowledge = rows;
    this.indexKnowledgeArchive(rows, kind);
    this.syncSelectedFromResourceRows('knowledge', rows, kind);
    this.reconcileCommittedResourceRows('knowledge', rows, kind);
    return true;
  }
  private async refreshUnfilteredKnowledgeCache(
    generation: number,
    scope: string,
    target: string,
    kind: string,
    ownAfterSeq: number = -1
  ): Promise<ResourceRow[]> {
    const kSeq = ++this.knowledgeCacheSeq;
    this.knowledgeCacheInFlight++;
    this.knowledgeCachePendingSeq = kSeq;
    this.knowledgeCachePendingKind = kind;
    let committed = false;
    try {
      const rows = await this.repo().knowledge(kind);
      committed = this.commitUnfilteredKnowledgeSnapshot(rows, generation, scope, kind, kSeq);
      return committed ? rows : [];
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error);
      return [];
    } finally {
      this.knowledgeCacheInFlight = Math.max(0, this.knowledgeCacheInFlight - 1);
      if (this.knowledgeCachePendingSeq === kSeq) {
        this.knowledgeCachePendingSeq = 0;
        this.knowledgeCachePendingKind = '';
      }
      if (!committed && this.knowledgeCacheRecoveryAfterSeq >= 0 &&
        this.knowledgeCacheRecoveryAfterSeq !== ownAfterSeq) {
        await this.recoverDelegatedKnowledgeCacheIfNeeded(kSeq);
      }
    }
  }
  private async ensurePostMutationKnowledgeCache(
    afterSeq: number,
    mutationEpoch: number,
    startedUnfiltered: boolean,
    generation: number,
    scope: string,
    target: string,
    initialKind: string
  ): Promise<void> {
    let kind = initialKind;
    let startedDirect = startedUnfiltered;
    for (let attempt = 0; attempt < 2; attempt++) {
      if (!this.owns(generation, scope) || this.knowledgeMutationEpoch !== mutationEpoch) return;
      const hasCommit = this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === kind;
      if (hasCommit || this.knowledgeRecoveryAttemptedKinds.has(kind)) return;
      const hasCurrentPending = this.knowledgeCachePendingSeq > afterSeq &&
        this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
        this.knowledgeCachePendingKind === kind;
      const directUnfilteredFailed = startedDirect &&
        this.knowledgeCacheSeq === afterSeq + 1 && !hasCurrentPending;
      if (directUnfilteredFailed) {
        this.knowledgeRecoveryAttemptedKinds.add(kind);
        return;
      }
      if (hasCurrentPending) {
        this.armKnowledgeCacheRecovery(afterSeq, mutationEpoch, generation, scope, target, kind);
        return;
      }
      this.armKnowledgeCacheRecovery(afterSeq, mutationEpoch, generation, scope, target, kind);
      const refreshSeq = this.knowledgeCacheSeq + 1;
      await this.refreshUnfilteredKnowledgeCache(generation, scope, target, kind, afterSeq);
      if (!this.owns(generation, scope) || this.knowledgeMutationEpoch !== mutationEpoch) return;
      if (this.knowledgeKind !== kind) {
        const nextKind = this.knowledgeKind;
        if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === nextKind) return;
        if (this.knowledgeRecoveryAttemptedKinds.has(nextKind)) return;
        if (this.knowledgeCacheRecoveryAfterSeq === afterSeq &&
          this.knowledgeCacheRecoveryEpoch === mutationEpoch &&
          this.knowledgeCacheRecoveryGen === generation &&
          this.knowledgeCacheRecoveryScope === scope &&
          this.knowledgeCacheRecoveryKind === kind) {
          this.clearKnowledgeCacheRecovery();
        }
        kind = nextKind;
        startedDirect = false;
        continue;
      }
      if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === kind) return;
      if (this.knowledgeCacheRecoveryAfterSeq !== afterSeq ||
        this.knowledgeCacheRecoveryEpoch !== mutationEpoch ||
        this.knowledgeCacheRecoveryGen !== generation ||
        this.knowledgeCacheRecoveryScope !== scope ||
        this.knowledgeCacheRecoveryKind !== kind) {
        return;
      }
      if (this.knowledgeCacheSeq > refreshSeq) {
        const stillHasCurrentPending = this.knowledgeCachePendingSeq > afterSeq &&
          this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
          this.knowledgeCachePendingKind === kind;
        if (!stillHasCurrentPending && !this.knowledgeRecoveryAttemptedKinds.has(kind)) {
          this.knowledgeRecoveryAttemptedKinds.add(kind);
          this.clearKnowledgeCacheRecovery();
          await this.refreshUnfilteredKnowledgeCache(generation, scope, target, kind);
        }
        return;
      }
      this.knowledgeRecoveryAttemptedKinds.add(kind);
      this.clearKnowledgeCacheRecovery();
      return;
    }
  }
  private hasCurrentPendingFilteredRead(
    afterListSeq: number,
    afterRefreshSeq: number,
    isFiltered: boolean,
    kind: string,
    query: string | undefined
  ): boolean {
    const foregroundPending = isFiltered && query !== undefined &&
      this.filteredSearchPendingSeq > afterListSeq &&
      this.filteredSearchPendingSeq === this.resourceListSeq &&
      this.filteredSearchPendingKind === kind &&
      this.filteredSearchPendingQuery === query;
    const backgroundPending = this.committedFilteredRefreshPendingSeq > afterRefreshSeq &&
      this.committedFilteredRefreshPendingSeq === this.committedFilteredRefreshSeq;
    return foregroundPending || backgroundPending;
  }
  private async revalidateCommittedKnowledgeSearch(
    generation: number,
    scope: string,
    target: string,
    ownAfterRefreshSeq: number = -1
  ): Promise<void> {
    if (this.committedResourceListKind !== 'knowledge') return;
    const isFiltered = this.committedResourceFiltered;
    const query = isFiltered ? this.committedKnowledgeSearchQuery : undefined;
    if (isFiltered && query === undefined) return;
    const kKind = this.committedKnowledgeKind || this.knowledgeKind;
    if (!isFiltered && !kKind) return;
    const epoch = this.committedResourceEpoch;
    const seq = ++this.committedFilteredRefreshSeq;
    this.committedFilteredRefreshInFlight++;
    this.committedFilteredRefreshPendingSeq = seq;
    let committed = false;
    try {
      const rows = isFiltered && query !== undefined
        ? await this.repo().knowledge(kKind, query)
        : await this.repo().knowledge(kKind);
      if (!this.owns(generation, scope)) return;
      if (this.committedResourceEpoch !== epoch || this.committedFilteredRefreshSeq !== seq) return;
      if (this.committedResourceListKind !== 'knowledge' ||
        this.committedResourceFiltered !== isFiltered ||
        this.committedKnowledgeKind !== kKind ||
        (isFiltered ? this.committedKnowledgeSearchQuery !== query : this.committedKnowledgeSearchQuery !== undefined)) {
        return;
      }
      this.committedFilteredRefreshCommittedSeq = seq;
      this.resourceRows = rows;
      if (!isFiltered) this.syncSelectedFromResourceRows('knowledge', rows, kKind);
      committed = true;
      if (this.committedFilteredRecoveryEpoch === epoch &&
        this.committedFilteredRecoveryAfterRefreshSeq >= 0 &&
        seq > this.committedFilteredRecoveryAfterRefreshSeq) {
        this.clearFilteredSearchRecovery();
      }
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target &&
        this.committedResourceEpoch === epoch && this.committedFilteredRefreshSeq === seq) {
        this.failure(error as Error);
      }
    } finally {
      this.committedFilteredRefreshInFlight = Math.max(0, this.committedFilteredRefreshInFlight - 1);
      if (this.committedFilteredRefreshPendingSeq === seq) this.committedFilteredRefreshPendingSeq = 0;
      if (!committed && this.committedFilteredRecoveryAfterRefreshSeq >= 0 &&
        this.committedFilteredRecoveryAfterRefreshSeq !== ownAfterRefreshSeq) {
        await this.recoverDelegatedFilteredRefreshIfNeeded(seq);
      }
    }
  }
  private armFilteredSearchRecovery(
    afterSeq: number,
    afterRefreshSeq: number,
    epoch: number,
    isFiltered: boolean,
    generation: number,
    scope: string,
    target: string,
    kind: string,
    query: string | undefined
  ): void {
    if (this.committedFilteredRecoveryAfterRefreshSeq < 0 ||
      this.committedFilteredRecoveryEpoch !== epoch ||
      this.committedFilteredRecoveryGen !== generation ||
      this.committedFilteredRecoveryScope !== scope ||
      afterRefreshSeq >= this.committedFilteredRecoveryAfterRefreshSeq) {
      this.committedFilteredRecoveryAfterSeq = afterSeq;
      this.committedFilteredRecoveryAfterRefreshSeq = afterRefreshSeq;
      this.committedFilteredRecoveryEpoch = epoch;
      this.committedFilteredRecoveryFiltered = isFiltered;
      this.committedFilteredRecoveryGen = generation;
      this.committedFilteredRecoveryScope = scope;
      this.committedFilteredRecoveryTarget = target;
      this.committedFilteredRecoveryKind = kind;
      this.committedFilteredRecoveryQuery = query;
    }
  }
  private clearFilteredSearchRecovery(): void {
    this.committedFilteredRecoveryAfterSeq = -1;
    this.committedFilteredRecoveryAfterRefreshSeq = -1;
    this.committedFilteredRecoveryEpoch = -1;
    this.committedFilteredRecoveryFiltered = false;
    this.committedFilteredRecoveryGen = 0;
    this.committedFilteredRecoveryScope = '';
    this.committedFilteredRecoveryTarget = '';
    this.committedFilteredRecoveryKind = '';
    this.committedFilteredRecoveryQuery = undefined;
  }
  private async tryRecoverDelegatedFilteredSearch(afterSeq: number, afterRefreshSeq: number): Promise<void> {
    const epoch = this.committedFilteredRecoveryEpoch;
    const isFiltered = this.committedFilteredRecoveryFiltered;
    const gen = this.committedFilteredRecoveryGen;
    const scope = this.committedFilteredRecoveryScope;
    const target = this.committedFilteredRecoveryTarget;
    const kind = this.committedFilteredRecoveryKind;
    const query = this.committedFilteredRecoveryQuery;
    if (!this.owns(gen, scope) ||
      this.committedResourceEpoch !== epoch ||
      this.committedResourceListKind !== 'knowledge' ||
      this.committedResourceFiltered !== isFiltered ||
      this.committedKnowledgeKind !== kind ||
      (isFiltered ? this.committedKnowledgeSearchQuery !== query : this.committedKnowledgeSearchQuery !== undefined)) {
      this.clearFilteredSearchRecovery();
      return;
    }
    if (this.committedFilteredRefreshCommittedSeq > afterRefreshSeq) {
      this.clearFilteredSearchRecovery();
      return;
    }
    if (this.hasCurrentPendingFilteredRead(afterSeq, afterRefreshSeq, isFiltered, kind, query)) return;
    this.clearFilteredSearchRecovery();
    await this.revalidateCommittedKnowledgeSearch(gen, scope, target);
  }
  private async recoverDelegatedFilteredSearchIfNeeded(failedListSeq: number): Promise<void> {
    const afterSeq = this.committedFilteredRecoveryAfterSeq;
    const afterRefreshSeq = this.committedFilteredRecoveryAfterRefreshSeq;
    if (afterSeq < 0 || afterRefreshSeq < 0 || failedListSeq <= afterSeq) return;
    await this.tryRecoverDelegatedFilteredSearch(afterSeq, afterRefreshSeq);
  }
  private async recoverDelegatedFilteredRefreshIfNeeded(failedRefreshSeq: number): Promise<void> {
    const afterSeq = this.committedFilteredRecoveryAfterSeq;
    const afterRefreshSeq = this.committedFilteredRecoveryAfterRefreshSeq;
    if (afterSeq < 0 || afterRefreshSeq < 0 || failedRefreshSeq <= afterRefreshSeq) return;
    await this.tryRecoverDelegatedFilteredSearch(afterSeq, afterRefreshSeq);
  }
  private async ensurePostMutationFilteredKnowledgeSearch(
    afterListSeq: number,
    afterRefreshSeq: number,
    startEpoch: number,
    startedSameFiltered: boolean,
    mutatedKnowledgeKind: string,
    generation: number,
    scope: string,
    target: string
  ): Promise<void> {
    if (!this.owns(generation, scope) ||
      this.committedResourceEpoch !== startEpoch ||
      this.committedResourceListKind !== 'knowledge') {
      return;
    }
    const isFiltered = this.committedResourceFiltered;
    const query = isFiltered ? this.committedKnowledgeSearchQuery : undefined;
    if (isFiltered && query === undefined) return;
    const kind = this.committedKnowledgeKind || this.knowledgeKind;
    if (!isFiltered) {
      if (!kind || kind === this.knowledgeKind) return;
      if (mutatedKnowledgeKind && mutatedKnowledgeKind !== kind) return;
    }
    if (this.committedFilteredRefreshCommittedSeq > afterRefreshSeq) return;
    const hasCurrentPending = this.hasCurrentPendingFilteredRead(afterListSeq, afterRefreshSeq, isFiltered, kind, query);
    const directFilteredFailed = isFiltered && startedSameFiltered &&
      this.resourceListSeq === afterListSeq + 1 && !hasCurrentPending;
    if (directFilteredFailed) return;
    if (hasCurrentPending) {
      this.armFilteredSearchRecovery(afterListSeq, afterRefreshSeq, startEpoch, isFiltered, generation, scope, target, kind, query);
      return;
    }
    this.armFilteredSearchRecovery(afterListSeq, afterRefreshSeq, startEpoch, isFiltered, generation, scope, target, kind, query);
    const revalSeq = this.committedFilteredRefreshSeq + 1;
    await this.revalidateCommittedKnowledgeSearch(generation, scope, target, afterRefreshSeq);
    if (!this.owns(generation, scope) || this.committedResourceEpoch !== startEpoch ||
      this.committedFilteredRefreshCommittedSeq > afterRefreshSeq) {
      return;
    }
    if (this.committedFilteredRecoveryAfterRefreshSeq !== afterRefreshSeq ||
      this.committedFilteredRecoveryAfterSeq !== afterListSeq ||
      this.committedFilteredRecoveryEpoch !== startEpoch ||
      this.committedFilteredRecoveryFiltered !== isFiltered ||
      this.committedFilteredRecoveryGen !== generation ||
      this.committedFilteredRecoveryScope !== scope ||
      this.committedFilteredRecoveryKind !== kind ||
      this.committedFilteredRecoveryQuery !== query) {
      return;
    }
    if (this.committedFilteredRefreshSeq > revalSeq) {
      if (!this.hasCurrentPendingFilteredRead(afterListSeq, afterRefreshSeq, isFiltered, kind, query)) {
        this.clearFilteredSearchRecovery();
        await this.revalidateCommittedKnowledgeSearch(generation, scope, target);
      }
      return;
    }
    this.clearFilteredSearchRecovery();
  }
  private affectsCommittedKnowledgeView(mutatedKnowledgeKind: string): boolean {
    if (this.committedResourceListKind !== 'knowledge') return false;
    if (this.committedResourceFiltered) return true;
    const committedKind = this.committedKnowledgeKind || this.knowledgeKind;
    return !mutatedKnowledgeKind || !committedKind || committedKind === mutatedKnowledgeKind;
  }
  private async reconcileAfterSave(row: ResourceRow, generation: number, scope: string, target: string): Promise<void> {
    const selectedSeq = ++this.selectedRefreshSeq;
    const expectedPhoneChange = row.kind === 'todo' ? this.todoRead.change + 1 : (row.kind === 'inbox' ? this.inboxRead.change + 1 : 0);
    const mutatedKnowledgeKind = row.kind === 'knowledge' ? (row.path || '').trim() : '';
    const affectsCommittedKnowledge = row.kind === 'knowledge' && this.affectsCommittedKnowledgeView(mutatedKnowledgeKind);
    let postAckKnowledgeSeq = 0;
    let postAckMutationEpoch = 0;
    let postAckFilteredRefreshSeq = 0;
    if (row.kind === 'knowledge') {
      this.knowledgeCacheSeq++;
      postAckKnowledgeSeq = this.knowledgeCacheSeq;
      postAckMutationEpoch = ++this.knowledgeMutationEpoch;
      this.knowledgeRecoveryAttemptedKinds.clear();
      this.clearKnowledgeCacheRecovery();
      if (affectsCommittedKnowledge) {
        this.committedFilteredRefreshSeq++;
        postAckFilteredRefreshSeq = this.committedFilteredRefreshSeq;
        this.clearFilteredSearchRecovery();
      }
    }
    const postAckListSeq = this.resourceListSeq;
    const postAckCommittedEpoch = this.committedResourceEpoch;
    const postAckKnowledgeKind = this.knowledgeKind;
    const startedUnfilteredKnowledge = row.kind === 'knowledge' &&
      (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
      this.activeKnowledgeSearchQuery === undefined;
    const startedSameFilteredKnowledge = row.kind === 'knowledge' &&
      this.committedResourceListKind === 'knowledge' &&
      this.committedResourceFiltered &&
      this.committedKnowledgeSearchQuery !== undefined &&
      (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
      this.knowledgeKind === this.committedKnowledgeKind &&
      this.activeKnowledgeSearchQuery === this.committedKnowledgeSearchQuery;
    await this.reconcileActiveResourceAfterMutation(row.kind, generation, scope, target);
    if (!this.owns(generation, scope)) return;
    if (row.kind === 'knowledge') {
      await this.ensurePostMutationKnowledgeCache(
        postAckKnowledgeSeq,
        postAckMutationEpoch,
        startedUnfilteredKnowledge && this.knowledgeKind === postAckKnowledgeKind,
        generation,
        scope,
        target,
        this.knowledgeKind
      );
      if (affectsCommittedKnowledge) {
        await this.ensurePostMutationFilteredKnowledgeSearch(
          postAckListSeq, postAckFilteredRefreshSeq, postAckCommittedEpoch, startedSameFilteredKnowledge, mutatedKnowledgeKind, generation, scope, target
        );
      }
      return;
    }
    if (row.kind === 'todo' || row.kind === 'inbox') {
      const readState = row.kind === 'todo' ? this.todoRead : this.inboxRead;
      let attempts = 0;
      while (this.owns(generation, scope) && attempts < 3) {
        const currentKey = JSON.stringify([generation, scope, readState.change]);
        const currentPending = readState.pending !== undefined && readState.pendingKey === currentKey;
        if (readState.change <= expectedPhoneChange || currentPending || readState.snapshot === currentKey) break;
        attempts++;
        const beforeChange = readState.change;
        if (row.kind === 'todo') {
          await this.refreshTodosAfterSupersededMutation(generation, scope, target);
        } else {
          await this.refreshInboxAfterSupersededMutation(generation, scope, target);
        }
        if (readState.change === beforeChange) break;
      }
      if (!this.owns(generation, scope)) return;
    }
    let refreshed: ResourceRow | undefined;
    if (row.kind === 'todo') {
      refreshed = this.todos.find((item: ResourceRow) => item.key() === row.key());
    } else if (row.kind === 'inbox') {
      refreshed = this.inbox.find((item: ResourceRow) => item.key() === row.key());
    } else if (this.activeResourceListKind === '' || this.activeResourceListKind === row.kind) {
      refreshed = this.resourceRows.find((item: ResourceRow) => item.key() === row.key());
    }
    if (refreshed && this.owns(generation, scope) && this.target() === target &&
      this.selectedRefreshSeq === selectedSeq && this.selected.key() === row.key()) {
      this.selected = refreshed;
    }
  }
  async saveResource(row: ResourceRow, title: string, content: string, done?: boolean): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(); await repo.save(row, title, content, done);
      if (!this.owns(generation, scope)) return false;
      await this.reconcileAfterSave(row, generation, scope, target);
      return this.owns(generation, scope) && this.target() === target;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  async deleteResource(row: ResourceRow): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(); await repo.remove(row);
      if (!this.owns(generation, scope)) return false;
      let needsKnowledgeCacheReplacement = false;
      let needsFilteredSearchReplacement = false;
      let postDeleteKnowledgeSeq = 0;
      let postDeleteMutationEpoch = 0;
      let postDeleteFilteredRefreshSeq = 0;
      const postDeleteListSeq = this.resourceListSeq;
      const postDeleteCommittedEpoch = this.committedResourceEpoch;
      const postDeleteKnowledgeKind = this.knowledgeKind;
      const startedUnfilteredKnowledge = row.kind === 'knowledge' &&
        (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
        this.activeKnowledgeSearchQuery === undefined;
      const startedSameFilteredKnowledge = row.kind === 'knowledge' &&
        this.committedResourceListKind === 'knowledge' &&
        this.committedResourceFiltered &&
        this.committedKnowledgeSearchQuery !== undefined &&
        (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
        this.knowledgeKind === this.committedKnowledgeKind &&
        this.activeKnowledgeSearchQuery === this.committedKnowledgeSearchQuery;
      const deletedKey = row.key();
      const deletedKnowledgeKind = row.kind === 'knowledge' ? (row.path || '').trim() : '';
      const affectsCommittedKnowledge = row.kind === 'knowledge' && this.affectsCommittedKnowledgeView(deletedKnowledgeKind);
      if (row.kind === 'knowledge') {
        needsKnowledgeCacheReplacement = this.knowledgeCacheInFlight > 0 || this.knowledgeCacheRecoveryAfterSeq >= 0;
        needsFilteredSearchReplacement = affectsCommittedKnowledge &&
          (this.committedFilteredRefreshInFlight > 0 || this.committedFilteredRecoveryAfterSeq >= 0);
        this.knowledgeCacheSeq++;
        postDeleteKnowledgeSeq = this.knowledgeCacheSeq;
        if (needsKnowledgeCacheReplacement) {
          postDeleteMutationEpoch = ++this.knowledgeMutationEpoch;
          this.knowledgeRecoveryAttemptedKinds.clear();
          this.clearKnowledgeCacheRecovery();
        }
        if (affectsCommittedKnowledge) {
          this.committedFilteredRefreshSeq++;
          postDeleteFilteredRefreshSeq = this.committedFilteredRefreshSeq;
          if (needsFilteredSearchReplacement) this.clearFilteredSearchRecovery();
        }
        const cacheMatchesRowKind = !deletedKnowledgeKind || !this.knowledgeCacheCommittedKind ||
          this.knowledgeCacheCommittedKind === deletedKnowledgeKind;
        if (cacheMatchesRowKind) {
          const matchedCachedRow = this.knowledge.find((item: ResourceRow) =>
            item.key() === deletedKey && (!deletedKnowledgeKind || !item.path || item.path === deletedKnowledgeKind));
          if (matchedCachedRow) {
            const cachedKind = this.knowledgeCacheCommittedKind || deletedKnowledgeKind ||
              (matchedCachedRow.path || '').trim() || this.knowledgeKind;
            this.knowledge = this.knowledge.filter((item: ResourceRow) =>
              item.key() !== deletedKey || (!!deletedKnowledgeKind && !!item.path && item.path !== deletedKnowledgeKind));
            this.indexKnowledgeArchive(this.knowledge, cachedKind);
          }
        }
      } else if (row.kind === 'inbox') {
        this.inbox = this.inbox.filter((item: ResourceRow) => item.key() !== row.key());
      } else if (row.kind === 'todo') {
        this.todos = this.todos.filter((item: ResourceRow) => item.key() !== row.key());
        this.pendingSignalsRev++;
        this.refreshMainBackgroundProjection();
      }
      if (this.resourceRows.some((item: ResourceRow) =>
        item.kind === row.kind && item.key() === deletedKey &&
        (!deletedKnowledgeKind || !item.path || item.path === deletedKnowledgeKind))) {
        this.resourceRows = this.resourceRows.filter((item: ResourceRow) =>
          item.kind !== row.kind || item.key() !== deletedKey ||
          (!!deletedKnowledgeKind && !!item.path && item.path !== deletedKnowledgeKind));
      }
      await this.reconcileActiveResourceAfterMutation(row.kind, generation, scope, target);
      if (needsKnowledgeCacheReplacement && this.owns(generation, scope)) {
        await this.ensurePostMutationKnowledgeCache(
          postDeleteKnowledgeSeq,
          postDeleteMutationEpoch,
          startedUnfilteredKnowledge && this.knowledgeKind === postDeleteKnowledgeKind,
          generation,
          scope,
          target,
          this.knowledgeKind
        );
      }
      if (needsFilteredSearchReplacement && this.owns(generation, scope)) {
        await this.ensurePostMutationFilteredKnowledgeSearch(
          postDeleteListSeq, postDeleteFilteredRefreshSeq, postDeleteCommittedEpoch, startedSameFilteredKnowledge, deletedKnowledgeKind, generation, scope, target
        );
      }
      return this.owns(generation, scope) && this.target() === target;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  private draftContexts(context: string): Record<string, Object>[] {
    const saved = Wire.parse(context), contexts = Wire.rows(saved, 'contexts').slice();
    if (!contexts.length && Wire.text(saved, 'kind')) contexts.push(saved);
    return contexts;
  }
  async addDraftContext(row: ResourceRow, expectedTarget: string, generation: number, scope: string): Promise<boolean> {
    const current = (): boolean => this.owns(generation, scope) && this.target() === expectedTarget && this.canCompose() &&
      (!row.group || row.group === this.profile.id) && row.manager === this.profile.manager;
    if (!current() || this.draftLoading || !['knowledge', 'todo', 'inbox'].includes(row.kind)) return false;
    const previous = this.sourceContext, previousRevision = this.draftRevision;
    const contexts = this.draftContexts(previous);
    if (contexts.some((item: Record<string, Object>) => Wire.text(item, 'id') === row.id && Wire.text(item, 'kind') === row.kind && Wire.text(item, 'manager') === row.manager && (row.kind !== 'knowledge' || Wire.text(item, 'entry_kind') === row.path))) return true;
    const reference = Wire.payload(['kind', 'id', 'title', 'manager'], [row.kind, row.id, row.title || row.id, row.manager]);
    if (row.kind === 'knowledge') reference['entry_kind'] = row.path;
    contexts.push(reference);
    const next = JSON.stringify(Wire.payload(['contexts'], [contexts]));
    if (next.length > 65536 || contexts.length > 16 || !current()) return false;
    const revision = util.generateRandomUUID(); this.sourceContext = next; this.draftRevision = revision;
    try { await this.persistDraft(); return current() && this.draftRevision === revision; }
    catch (_) {
      if (current() && this.draftRevision === revision) { this.sourceContext = previous; this.draftRevision = previousRevision; this.error = 'cache_unavailable'; }
      return false;
    }
  }

  async handoff(row: ResourceRow): Promise<ResourceRow> {
    const owner = row.manager, generation = this.generation, scope = this.scope();
    const view = await this.viewFor(row);
    if (!this.owns(generation, scope)) throw new Error('request_updated');
    if (view !== this) { const target = await view.handoff(row); if (!this.owns(generation, scope)) throw new Error('request_updated'); return target; }
    const target = await this.openMain();
    if (!this.owns(generation, scope) || this.selected.key() !== target.key()) throw new Error('request_updated');
    const contexts = this.draftContexts(this.sourceContext);
    const ref = Wire.payload(['kind', 'id', 'title', 'manager'], [row.kind, row.id, row.title, owner]);
    if (!contexts.some((item: Record<string, Object>) => Wire.text(item, 'id') === row.id && Wire.text(item, 'kind') === row.kind)) contexts.push(ref);
    this.sourceContext = JSON.stringify(Wire.payload(['contexts'], [contexts])); this.draftRevision = util.generateRandomUUID();
    await this.persistDraft();
    if (!this.owns(generation, scope) || this.selected.key() !== target.key()) throw new Error('request_updated'); return target;
  }
  async pair(pairing: Pairing, target: PairingTarget, admit?: () => boolean): Promise<void> {
    if (!this.vault) throw new Error('storage_unavailable');
    const epoch = this.forgetEpochs.get(target.hubId) || 0, generation = this.generation, scope = this.scope();
    const current = (): boolean => this.owns(generation, scope) && this.foreground && epoch === (this.forgetEpochs.get(target.hubId) || 0) && !this.forgettingProfiles.has(target.hubId) && (!admit || admit());
    if (!current()) throw new Error('request_updated');
    const route = pairing.sshRoute;
    try {
      const config = await pairing.redeem(target, tr('phone'), current);
      if (!current()) throw new Error('request_updated');
      const resolvedName = (config.hubName && config.hubName.trim()) ? config.hubName.trim() : target.name;
      await this.useEndpoint(config, resolvedName, current, route);
    } finally { route?.close(); }
  }
  private lastComposerSession: ComposerSessionSnapshot | undefined;
  private composerSession(row: ResourceRow = this.sessionRow()): ComposerSessionSnapshot {
    const previous = this.lastComposerSession;
    if (previous && previous.row === row && previous.raw === row.raw) return previous;
    const data = row.data(), caps = Wire.object(data, 'capabilities');
    const sid = row.session || row.id;
    const subagent = sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript';
    const input: SessionCapabilityInput = { sourceKind: subagent ? 'subagent_transcript' : Wire.text(data, 'source_kind'),
      readOnly: Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) || subagent, readOnlyReason: Wire.text(data, 'read_only_reason'),
      capabilities: { read: Wire.bool(caps, 'read'), send: !subagent && Wire.bool(caps, 'send'), interrupt: !subagent && Wire.bool(caps, 'interrupt'),
        approve: !subagent && Wire.bool(caps, 'approve'), terminal: !subagent && Wire.bool(caps, 'terminal'), attach: !subagent && Wire.bool(caps, 'attach') } };
    const next: ComposerSessionSnapshot = { row, raw: row.raw, data, capabilities: sessionCapabilities(input) };
    this.lastComposerSession = next;
    return next;
  }

  private capabilities(row: ResourceRow = this.sessionRow()): EffectiveSessionCapabilities {
    return this.composerSession(row).capabilities;
  }
  sessionTakeoverCapability(): SessionTakeoverCapability | null {
    return extractSessionTakeoverCapability(this.sessionRow().data());
  }

  takeoverOffered(): boolean {
    const row = this.sessionRow(), data = row.data();
    if (!isSessionTakeoverOffered(this.connected, this.selected.kind, row.machine, this.capabilities().canSend, data)) {
      return false;
    }
    const cap = extractSessionTakeoverCapability(data);
    // takeOverSession() below implements only the Codex transport (/codex/...).
    // The generic descriptor-declared driver transport arrives in W7-2; until then
    // fail closed for kind "driver" (and any unknown kind) so it is never advertised
    // as a Codex takeover. Claude has its own claudeTakeoverOffered() flow.
    return !!cap && cap.kind === DRIVER_TAKEOVER_CODEX;
  }

  takeoverCanResume(): boolean {
    const cap = this.sessionTakeoverCapability();
    return this.takeoverOffered() && !!cap && cap.can_resume;
  }

  claudeTakeoverCapability(): ClaudeTakeoverCapability | null {
    return extractClaudeTakeoverCapability(this.sessionRow().data());
  }

  claudeTakeoverOffered(): boolean {
    const row = this.sessionRow();
    return isClaudeTakeoverOffered(this.connected || this.demo, this.selected.kind, row.machine, this.capabilities().canSend, row.data());
  }

  claudeTakeoverCanResume(): boolean {
    const cap = this.claudeTakeoverCapability();
    return this.claudeTakeoverOffered() && !!cap && cap.can_resume;
  }

  claudeTakeoverCanForkFallback(): boolean {
    return this.claudeTakeoverOffered() && canForkFallbackForClaudeTakeover(this.sessionRow().data());
  }

  async prepareClaudeTakeover(admit: () => boolean): Promise<ClaudeTakeoverPlan | undefined> {
    if (!admit() || !this.claudeTakeoverOffered()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const path = '/api/v1/machines/' + segment(row.machine) + '/claude/' + segment(row.session || row.id) + '/takeover';
    if (this.operationBlocked(path)) throw new Error('pending_action');
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const raw = await repo.prepareClaudeTakeover(row.machine, row.session || row.id, current);
    if (!current()) return undefined;
    const plan = parseClaudeTakeoverPlan(raw);
    if (!plan) throw new Error('request_updated');
    return plan;
  }

  async commitClaudeTakeover(token: string, confirmStop: boolean, admit: () => boolean): Promise<ResourceRow | undefined> {
    if (!admit() || !this.claudeTakeoverOffered()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const path = '/api/v1/machines/' + segment(row.machine) + '/claude/' + segment(row.session || row.id) + '/takeover';
    if (this.operationBlocked(path)) throw new Error('pending_action');
    const owner = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const result = await repo.commitClaudeTakeover(row.machine, row.session || row.id, token, confirmStop, owner);
    if (!owner()) return undefined;
    const taken = ResourceRow.from(Wire.object(result, 'session'), 'session');
    taken.machine = taken.machine || row.machine;
    taken.manager = row.manager;
    taken.group = this.profile.id;
    if (this.demo) this.refreshDemo();
    else await this.refresh();
    return owner() ? taken : undefined;
  }

  async forkClaudeTakeoverFallback(admit: () => boolean, at: string = '', side: boolean = false): Promise<ResourceRow | undefined> {
    if (!admit() || !this.claudeTakeoverCanForkFallback()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const owner = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const result = await repo.forkSession(row.machine, row.session || row.id, at, side, owner, util.generateRandomUUID());
    if (!owner()) return undefined;
    const sid = Wire.text(result, 'session_id');
    if (!sid) throw new Error('request_updated');
    if (this.demo) this.refreshDemo();
    else await this.refresh();
    if (!owner()) return undefined;
    const found = this.sessions.find((item: ResourceRow) => item.machine === row.machine && (item.session || item.id) === sid);
    if (found) return found;
    const created = ResourceRow.from(
      Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title', 'cwd', 'agent', 'can_fork'],
        [sid, sid, row.machine, row.manager, row.title, row.path, 'claude', true]),
      'session'
    );
    created.machine = row.machine;
    created.manager = row.manager;
    created.group = this.profile.id;
    created.session = sid;
    return created;
  }

  async takeOverSession(continueInstead: boolean, confirm: (continuation: boolean) => Promise<boolean>, admit: () => boolean): Promise<ResourceRow | undefined> {
    if (!admit() || !this.takeoverOffered()) return undefined;
    const row = this.sessionRow(), generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const owner = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo && admit();
    const current = (): boolean => owner() && this.takeoverOffered();
    const path = '/api/v1/machines/' + segment(row.machine) + '/codex/' + segment(row.session || row.id) + '/takeover';
    if (this.operationBlocked(path)) throw new Error('pending_action');
    const plan = await repo.call(path);
    if (!current()) return undefined;
    if (!Wire.has(plan, 'can_resume') || !Wire.has(plan, 'running') || !Wire.text(plan, 'token')) throw new Error('request_updated');
    if (!continueInstead && Wire.bool(plan,'can_resume')) {
      const running = Wire.bool(plan,'running');
      if (running && !await confirm(false) || !current()) return undefined;
      try {
        const result = await repo.call(path,'POST',Wire.payload(['token','confirm_stop'],[Wire.text(plan,'token'),running]),'',current,false,
          (reply: Record<string,Object>): boolean => !!Wire.text(Wire.object(reply,'session'),'session_id') && Wire.text(Wire.object(reply,'session'),'machine_id',row.machine) === row.machine);
        if (!owner()) return undefined;
        const taken = ResourceRow.from(Wire.object(result,'session'),'session');
        taken.machine = taken.machine || row.machine; taken.manager = row.manager; taken.group = this.profile.id;
        await this.refresh();
        return owner() ? taken : undefined;
      } catch (error) {
        if ((error as HttpFailure).code !== 'codex_takeover_continue_only') throw error as Error;
        if (!current()) return undefined;
      }
    }
    const prompt = Wire.text(plan,'continuation_prompt');
    if (!prompt || !await confirm(true) || !current()) return undefined;
    const machine = this.machines.find(item => item.id === row.machine && item.manager === this.profile.manager);
    if (!machine) throw new Error('offline');
    return this.createAgent(prompt,machine,Wire.text(plan,'cwd'),'codex',Wire.text(Wire.object(row.data(),'todo'),'id'),current,'codex');
  }

  canAttach(): boolean { return this.connected && this.capabilities().canAttach; }
  async attach(admit?: () => boolean): Promise<void> {
    if (!this.canAttach()) return; const generation = this.generation, scope = this.scope(), row = this.selected;
    const current = (): boolean => this.owns(generation, scope) && this.target(row) === this.target() && this.canAttach() && (!admit || admit());
    try { await this.repo().call('/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/attach', 'POST', {}, '', current);
      await this.refresh(); if (this.owns(generation, scope) && this.target(row) === this.target()) { const updated = this.sessions.find((item: ResourceRow) => item.key() === row.key()); if (updated) await this.select(updated); }
    } catch (error) { if (this.owns(generation, scope)) this.failure(error as Error); }
  }
  private decisionsReady(): boolean {
    if (!this.isChat() || this.decisionReadyTarget === this.target()) return true;
    // Preserve compatibility with callers that still provide only the blocking decision.
    return !this.pendingDecisionTarget && this.pendingDecisions.length === 0 && this.decision !== undefined;
  }
  private coldHeldPlaceholder(row: ResourceRow, data: Record<string, Object>): boolean {
    // A freshly restarted manager knows only this held operation's machine and session, until the runtime is listed.
    return this.features.includes('agent_message_hold') && Wire.text(data, 'status', row.state) === 'offline' &&
      !Wire.text(data, 'source_kind') && !Wire.text(data, 'agent') && !Wire.text(data, 'agent_label') &&
      !row.title && !row.path && !Wire.has(data, 'capabilities') && Wire.has(data, 'undelivered');
  }
  agentInputNotice(): string {
    if (this.selected.kind !== 'session') return '';
    const snapshot = this.composerSession(), row = snapshot.row, data = snapshot.data, caps = Wire.object(data, 'capabilities');
    if (Wire.bool(data, 'assistant')) return '';
    const source = Wire.text(data, 'source_kind'), status = Wire.text(data, 'status', row.state);
    if ((!source || source === 'codex_history') && ['offline', 'interrupted'].includes(status) &&
      Wire.bool(caps, 'read') && Wire.bool(caps, 'terminal') && !Wire.bool(caps, 'send')) return 'agent_stopped';
    if (source === 'subagent_transcript' || Wire.bool(data, 'is_subagent') || (row.session || row.id).includes('@')) return 'relation_transcript_notice';
    if (Wire.bool(data, 'archived')) return 'read_only';
    if (Wire.bool(data, 'deleted') || this.coldHeldPlaceholder(row, data) || !snapshot.capabilities.canSend ||
      (Wire.has(data, 'capabilities') && !Wire.bool(caps, 'send'))) return 'read_only';
    const machine = this.inputMachine(row.machine);
    if (this.connected && machine && !this.inputMachineOnline(machine)) {
      return this.features.includes('agent_message_hold') ? 'agent_computer_holds' : 'agent_computer_offline';
    }
    return '';
  }
  // A follow-up while an Agent waits is a message to that session. It never resolves an interaction.
  // A legacy caller with only a blocking decision has no verified snapshot for this route.
  decisionBlocksMessage(): boolean {
    if (!this.decision) return false;
    return this.selected.kind !== 'session' || this.pendingDecisionTarget !== this.target() ||
      this.decisionReadyTarget !== this.pendingDecisionTarget || !this.pendingDecisions.includes(this.decision);
  }
  canSend(): boolean { return this.connected && this.canCompose() && this.decisionsReady() && !this.decisionBlocksMessage(); }
  canCompose(): boolean {
    if (!this.isChat()) return false;
    const snapshot = this.composerSession();
    const notice = this.agentInputNotice();
    return snapshot.capabilities.canSend && (!notice || notice === 'agent_computer_holds');
  }
  isAsideConversation(row: ResourceRow = this.selected): boolean {
    const data = (row.kind === 'conversation' ? this.revisionConversationRow(row) || row : this.sessionRow(row)).data();
    return (row.kind === 'conversation' || Wire.bool(data, 'assistant')) && Wire.text(data, 'origin').trim() === 'aside';
  }
  isReadOnlySideSession(row: ResourceRow = this.selected): boolean {
    if (this.isAsideConversation(row)) return true;
    const data = this.sessionRow(row).data();
    return Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) && Wire.text(data, 'folded_as') === 'side';
  }
  private asideEngineSupported(data: Record<string, Object>): boolean {
    if (Wire.text(data, 'source_kind').trim() === 'runtime') return false;
    const raw = (Wire.text(data, 'agent') || Wire.text(data, 'launcher')).trim().toLowerCase().replace(/[\s._-]+/g, '');
    return !raw || raw.startsWith('claude') || raw.startsWith('codex');
  }
  canAskOnTheSide(row: ResourceRow = this.selected): boolean {
    if (!this.connected || !row || !['session', 'conversation'].includes(row.kind)) return false;
    const role = (this.viewerRole || '').trim().toLowerCase();
    if (role === 'answer_only' || role === 'read_only') return false;
    const live = row.kind === 'conversation' ? (this.revisionConversationRow(row) || row) : this.sessionRow(row);
    const data = live.data();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'deleted') || Wire.bool(data, 'starting')) return false;
    const sid = live.session || Wire.text(data, 'session_id') || live.id;
    if (!sid) return false;
    const bgSupervisor = Wire.text(Wire.parse(this.sidebarConfig), 'background_supervisor');
    const isAssistant = live.kind === 'conversation' || Wire.bool(data, 'assistant');
    if (isAssistant) {
      if (!this.features.includes('assistant_aside')) return false;
      if (Wire.bool(data, 'guest') || !!Wire.text(data, 'space').trim() || Wire.bool(data, 'meeting')) return false;
      if (!!bgSupervisor && sid === bgSupervisor) return false;
      const origin = Wire.text(data, 'origin').trim();
      if (['inbox', 'aside', 'task', 'meeting'].includes(origin)) return false;
      return this.asideEngineSupported(data);
    }
    if (!this.features.includes('session_side')) return false;
    if (Wire.bool(data, 'is_subagent') || sid.includes('@')) return false;
    return !!(live.machine || this.mainMachineId);
  }
  async askOnTheSide(row: ResourceRow, rawPrompt: string, clientMsgId?: string): Promise<ResourceRow> {
    const trimmed = (rawPrompt || '').trim();
    if (!trimmed) throw new Error('side_chat_text_required');
    if (Array.from(trimmed).length > 32000) throw new Error('side_chat_text_too_long');
    const live = row.kind === 'conversation' ? (this.revisionConversationRow(row) || row) : this.sessionRow(row);
    const data = live.data();
    const isAssistant = live.kind === 'conversation' || Wire.bool(data, 'assistant');
    const sid = live.session || Wire.text(data, 'session_id') || live.id;
    const mid = live.machine || this.mainMachineId;
    const lang = this.language === 'default' ? clientLocale(i18n.System.getSystemLanguage()) : this.language;
    const op = (clientMsgId || '').trim() || util.generateRandomUUID();
    const path = isAssistant
      ? '/api/v1/assistant/conversations/' + segment(sid) + '/aside'
      : '/api/v1/sessions/' + segment(mid) + '/' + segment(sid) + '/fork';
    const payload = Wire.payload(['text', 'client_msg_id'], [trimmed, op]);
    if (lang) payload['lang'] = lang;
    if (isAssistant && mid) payload['machine_id'] = mid;
    if (!isAssistant) payload['side'] = true;
    try {
      const resp = await this.repo().call(path, 'POST', payload, op);
      const newSid = Wire.text(resp, 'session_id').trim();
      const sendError = Wire.text(resp, 'send_error').trim();
      if (!newSid) throw new Error('side_chat_failed');
      if (this.demo) this.refreshDemo();
      else await this.refresh();
      const created = (isAssistant ? this.conversations : this.sessions).find((item: ResourceRow) =>
        (item.session || item.id) === newSid && (!mid || !item.machine || item.machine === mid)
      );
      if (created) {
        if (sendError) this.detail = sendError;
        return created;
      }
      const fallback = ResourceRow.from(Wire.payload(
        ['id', 'session_id', 'machine_id', 'title', 'state', 'origin', 'origin_ref', 'folded_under', 'folded_as', 'assistant'],
        [newSid, newSid, mid, trimmed.slice(0, 80), sendError ? 'error' : 'working', isAssistant ? 'aside' : 'side', sid, sid, 'side', isAssistant]
      ), isAssistant ? 'conversation' : 'session');
      fallback.group = this.profile.id;
      fallback.manager = this.profile.manager;
      fallback.session = newSid;
      if (sendError) this.detail = sendError;
      return fallback;
    } catch (e) {
      const errObj = e as Object as Record<string, Object>;
      const status = Wire.number(errObj, 'status');
      const code = Wire.text(errObj, 'code').trim().toLowerCase();
      const userMessage = Wire.text(errObj, 'userMessage');
      if (code === 'aside_text_required') throw new Error('side_chat_text_required');
      if (code === 'aside_text_too_long' || code === 'side_text_too_long') throw new Error('side_chat_text_too_long');
      if (code === 'aside_unsupported') throw new Error('side_chat_aside_unsupported');
      if (code === 'side_unsupported') throw new Error('side_chat_side_unsupported');
      if (status === 409) throw new Error(isAssistant ? 'side_chat_aside_unsupported' : 'side_chat_side_unsupported');
      if (status === 403) throw new Error('permission_denied');
      if (userMessage && userMessage.trim()) throw new Error(userMessage.trim());
      throw new Error('side_chat_failed');
    }
  }
  sideParentRow(sideRow: ResourceRow = this.selected): ResourceRow | undefined {
    const data = sideRow.data();
    const parentId = Wire.text(data, 'folded_under') || Wire.text(data, 'origin_ref') || Wire.text(data, 'parent_agent_id');
    if (!parentId) return undefined;
    const isParentAssistant = sideRow.kind === 'conversation' || Wire.text(data, 'origin') === 'aside';
    const pool = isParentAssistant ? this.conversations.concat(this.sessions) : this.sessions;
    const machine = Wire.text(data, 'folded_under_machine_id') || sideRow.machine;
    return pool.find((item: ResourceRow) =>
      (item.session || item.id) === parentId && (!machine || !item.machine || item.machine === machine)
    );
  }
  async promoteSideQuestion(sideRow: ResourceRow): Promise<ResourceRow> {
    const data = sideRow.data();
    const isAssistant = sideRow.kind === 'conversation' || Wire.bool(data, 'assistant') || Wire.text(data, 'origin') === 'aside';
    const sid = sideRow.session || Wire.text(data, 'session_id') || sideRow.id;
    const mid = sideRow.machine || this.mainMachineId;
    const path = isAssistant
      ? '/api/v1/assistant/conversations/' + segment(sid) + '/aside/promote'
      : '/api/v1/sessions/' + segment(mid) + '/' + segment(sid) + '/fork';
    const body: Record<string, Object> = isAssistant ? {} : Wire.payload(['promote_side'], [true]);
    await this.repo().call(path, 'POST', body, util.generateRandomUUID());
    if (this.demo) this.refreshDemo();
    else await this.refresh();
    const promoted = (isAssistant ? this.conversations : this.sessions).find((item: ResourceRow) =>
      (item.session || item.id) === sid && (!mid || !item.machine || item.machine === mid)
    );
    if (promoted) return promoted;
    const copy = sideRow.copy();
    const nextData = copy.data();
    const cleanedData: Record<string, Object> = {};
    Object.keys(nextData).forEach((k: string) => {
      if (k !== 'folded_under' && k !== 'folded_as' && k !== 'origin') {
        cleanedData[k] = nextData[k];
      }
    });
    copy.raw = JSON.stringify(cleanedData);
    return copy;
  }
  async quoteSideReplyToParent(parentRow: ResourceRow, sideRow: ResourceRow, replyText: string): Promise<boolean> {
    const trimmed = (replyText || '').trim();
    if (!trimmed || !parentRow.id) return false;
    const target = this.target(parentRow);
    const prefixLabel = tr('side_send_to_main_prefix');
    const title = sideRow.title.trim() ? prefixLabel + ' · ' + sideRow.title.trim() : prefixLabel;
    const ref = Wire.payload(['kind', 'title', 'url', 'msg', 'part', 'text'], ['quote', title, '', sideRow.session || sideRow.id, 'selection', trimmed]);
    if (sideRow.machine) ref['machine_id'] = sideRow.machine;
    const jsonContext = JSON.stringify(Wire.payload(['contexts'], [[ref]]));
    const root = this.directoryParent || this;
    const viewers: ClientModel[] = [root, ...Array.from(root.views.values())];
    if (!viewers.includes(this)) viewers.push(this);
    const active: ClientModel[] = viewers.filter((viewer: ClientModel) =>
      !viewer.retired && !!viewer.selected.id && !viewer.draftLoading && viewer.target() === target
    );
    if (active.length > 0) {
      for (const viewer of active) {
        const merged = this.appendContextEntries(viewer.sourceContext, jsonContext);
        if (utf8Bytes(merged) > 100000) {
          this.error = 'chat_attachment_request_too_large';
          viewer.error = 'chat_attachment_request_too_large';
          return false;
        }
        const prevContext = viewer.sourceContext;
        const prevRevision = viewer.draftRevision;
        viewer.cancelDraftTimer();
        viewer.sourceContext = merged;
        viewer.draftRevision = util.generateRandomUUID();
        try {
          await viewer.persistDraft();
        } catch (_) {
          viewer.sourceContext = prevContext;
          viewer.draftRevision = prevRevision;
          viewer.error = 'cache_unavailable';
          this.error = 'cache_unavailable';
          return false;
        }
      }
      return true;
    }
    try {
      const store = new ChatDraftStore(this.local);
      const existing = await store.read(target);
      const merged = this.appendContextEntries(existing.context, jsonContext);
      if (utf8Bytes(merged) > 100000) {
        this.error = 'chat_attachment_request_too_large';
        return false;
      }
      const draft = new ChatDraft();
      draft.text = existing.text;
      draft.context = merged;
      draft.revision = util.generateRandomUUID();
      await store.save(target, draft);
      return true;
    } catch (_) {
      this.error = 'cache_unavailable';
      return false;
    }
  }
  private appendContextEntries(existingJson: string, additionJson: string): string {
    const prev = this.draftContexts(existingJson);
    const added = this.draftContexts(additionJson);
    const combined = prev.concat(added);
    return combined.length ? JSON.stringify(Wire.payload(['contexts'], [combined])) : '';
  }
  resolveEngineSwitchHome(row: ResourceRow): ResourceRow {
    const sid = row.session || row.id;
    if (!row.machine || !sid) return row;
    if (this.sessions.some((item: ResourceRow) => item.machine === row.machine && (item.session || item.id) === sid)) return row;
    return this.sessions.find((item: ResourceRow) =>
      item.machine === row.machine &&
      Wire.rows(item.data(), 'engine_history').some((leg: Record<string, Object>) => Wire.text(leg, 'session_id') === sid)
    ) || row;
  }
  offersHeldAction(message: ChatMessage, retry: boolean): boolean {
    const expected = message.held;
    if (!expected || message.ownerTarget !== this.target() || !this.connected || this.demo || !this.profile.id ||
      this.echoedMessages.has(expected.id)) return false;
    const selected = this.selected, row = this.heldSourceRow(selected), data = row.data(), capabilities = this.capabilities();
    if (selected.kind === 'conversation') {
      if (capabilities.readOnly || !(selected.session || selected.id) || (selected.group && selected.group !== this.profile.id) ||
        (selected.manager && selected.manager !== this.profile.manager)) return false;
      if (!this.canCompose() && Wire.bool(data, 'deleted')) return false;
      const held = this.matchingHeldInstruction(expected, selected);
      return !!held && (!retry || (held.state === 'failed' && !held.deleteOnly));
    }
    if (!this.features.includes('agent_message_hold')) return false;
    if (!row.machine || !(row.session || row.id) || (row.group && row.group !== this.profile.id) ||
      (row.manager && row.manager !== this.profile.manager)) return false;
    // The manager keeps this read-capable placeholder while a runtime is absent from its computer.
    const archivedRuntime = Wire.text(data, 'source_kind') === 'runtime' && Wire.text(data, 'status', row.state) === 'offline';
    const heldPlaceholder = (archivedRuntime || this.coldHeldPlaceholder(row, data)) && capabilities.canRead &&
      !capabilities.readOnly && !Wire.bool(data, 'deleted');
    if (!this.canCompose() && !heldPlaceholder) return false;
    const held = this.matchingHeldInstruction(expected, row);
    return !!held && held.text === expected.text && held.images === expected.images && held.computer === expected.computer &&
      held.at === expected.at && (!retry || (held.state === 'failed' && !held.deleteOnly));
  }
  // An accepted Retry follows the manager's instruction even if the displayed message changes.
  private matchingHeldInstruction(expected: HeldAgentMessage, row: ResourceRow): HeldAgentMessage | undefined {
    return this.heldMessages(row).find((item: HeldAgentMessage) => item.id === expected.id && item.state === expected.state &&
      item.line === expected.line && item.deleteOnly === expected.deleteOnly && item.blocker === expected.blocker);
  }
  private removeHeldMessage(row: ResourceRow, id: string): boolean {
    const data = row.data(), previous = Wire.rows(data, 'undelivered');
    const kept = previous.filter((value: Record<string, Object>) => Wire.text(value, 'id') !== id);
    if (kept.length === previous.length) return false;
    data['undelivered'] = kept; row.raw = JSON.stringify(data); return true;
  }
  private cachedHeldAction(receipt: HeldActionReceipt): Record<string, Object> {
    const expected = receipt.expected;
    if (receipt.deleted) return Wire.payload(['target', 'id', 'deleted'], [receipt.target, expected.id, true]);
    return Wire.payload(['target', 'id', 'state', 'line', 'deleteOnly', 'queued', 'blocker'],
      [receipt.target, expected.id, expected.state, expected.line, expected.deleteOnly, expected.queued, expected.blocker]);
  }
  canActOnHeld(message: ChatMessage, retry: boolean): boolean {
    if (!this.offersHeldAction(message, retry) || !message.held) return false;
    const path = this.heldActionPath(message.held.id, message.held);
    return !(retry && this.heldRetryPending(message)) && !this.heldActions.includes(JSON.stringify([message.ownerTarget, message.id])) &&
      !this.operationBlocked(path) && !this.operationBlocked(path + '/retry');
  }
  heldRetryPending(message: ChatMessage): boolean {
    return this.heldOwner().heldReceipts.some((receipt: HeldActionReceipt) => !receipt.deleted && receipt.target === message.ownerTarget &&
      receipt.pairing === this.pairingRevision() && receipt.expected.id === message.held?.id);
  }
  private heldActionPath(id: string, held?: HeldAgentMessage): string {
    const row = this.selected;
    if (row.kind === 'conversation' || (held && !held.computer.trim() && this.allowsAssistantHeld(row))) {
      return '/api/v1/assistant/conversations/' + segment(row.session || row.id) + '/undelivered/' + segment(id);
    }
    return '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/held/' + segment(id);
  }
  async actOnHeld(message: ChatMessage, retry: boolean, admit?: () => boolean): Promise<void> {
    if (admit && !admit() || !this.canActOnHeld(message, retry) || !message.held) return;
    const row = this.selected, expected = message.held, id = expected.id, path = this.heldActionPath(id, expected);
    const repo = this.repo(), scope = this.scope(), generation = this.generation, hub = this.profile.id, pairing = this.pairingRevision();
    const key = JSON.stringify([message.ownerTarget, message.id]);
    const current = (): boolean => (!admit || admit()) && this.owns(generation, scope) && this.pairingRevision() === pairing &&
      this.repository === repo && this.offersHeldAction(message, retry);
    this.heldActions = this.heldActions.concat([key]);
    try {
      await repo.call(path + (retry ? '/retry' : ''), retry ? 'POST' : 'DELETE', {}, '', current, false,
        (result: Record<string, Object>): boolean => Wire.bool(result, 'ok'));
      const paired = (): boolean => (ClientModel.pairingEpochs.get(hub) || 0) === pairing;
      const inScope = this.scope() === scope && !this.retired;
      if (paired() && (!retry || !inScope || this.matchingHeldInstruction(expected, row))) {
        const owner = this.heldOwner(); owner.heldChanged(scope);
        const receipt: HeldActionReceipt = { scope: scope, pairing: pairing, target: message.ownerTarget, expected: expected, deleted: !retry };
        owner.heldReceipts = owner.heldReceipts.filter((old: HeldActionReceipt) => old.target !== receipt.target || old.expected.id !== id).concat([receipt]);
        if (inScope && !retry) {
          const primary = this.heldSourceRow(row), secondary = this.sessionRow(row);
          this.removeHeldMessage(primary, id);
          if (secondary !== primary) this.removeHeldMessage(secondary, id);
          this.publishMessages();
        }
        try { await new ChatDraftStore(this.local).cacheHeldMessage(scope, message.ownerTarget, row, id, undefined, paired, this.cachedHeldAction(receipt)); }
        catch (_) { if (this.owns(generation, scope)) this.error = 'cache_unavailable'; }
      }
    } catch (error) {
      if (current()) this.failure(error as Error);
    } finally {
      this.heldActions = this.heldActions.filter((item: string) => item !== key);
      if (this.owns(generation, scope) && this.repository === repo) this.queueRefresh();
    }
  }
  canApprove(): boolean { return this.connected && this.capabilities().canApprove && this.decisionsReady(); }
  canApproveSession(row: ResourceRow): boolean {
    const session=this.sessions.find((item: ResourceRow) => item.machine===row.machine && (item.session || item.id)===(row.session || row.id));
    return this.connected && row.manager===this.profile.manager && (!row.group || row.group===this.profile.id) &&
      !!session && this.capabilities(session).canApprove;
  }
  canInterrupt(): boolean { return this.connected && this.capabilities().canInterrupt; }
  canInterruptSession(row: ResourceRow): boolean {
    if (!this.connected || row.kind !== 'session') return false;
    if (row.group && row.group !== this.profile.id) return false;
    if (row.manager && row.manager !== this.profile.manager) return false;
    const session = this.sessions.find((item: ResourceRow) =>
      item.machine === row.machine && (item.session || item.id) === (row.session || row.id)
    );
    return this.capabilities(session || row).canInterrupt;
  }
  private serializeDraftContexts(refs: Record<string,Object>[]): string {
    if (!refs.length) return '';
    return JSON.stringify(refs.length===1 ? refs[0] : Wire.payload(['contexts'],[refs]));
  }
  private hasSameMentionContext(contexts: readonly Record<string, Object>[], payload: MentionContextPayload): boolean {
    return isDuplicateMentionContext(contexts, payload);
  }
  async addMentionContext(payload: MentionContextPayload): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.canCompose();
    if (!current() || this.draftLoading) return false;
    const previous = this.sourceContext, previousRevision = this.draftRevision;
    const contexts = this.draftContexts(previous);
    if (this.hasSameMentionContext(contexts, payload)) return true;
    const reference = payload.kind === 'workspace'
      ? Wire.payload(['kind', 'title', 'url', 'machine', 'cwd', 'text'],
          ['workspace', payload.title, payload.url, payload.machine || '', payload.cwd || '', payload.text])
      : Wire.payload(['kind', 'title', 'url', 'text'], ['context', payload.title, payload.url, payload.text]);
    if (payload.kind === 'workspace' && payload.branch) reference['branch'] = payload.branch;
    if (payload.kind === 'context' && payload.direction_id) {
      if (!payload.machine_id || !payload.session_id) return false;
      reference['direction_id'] = payload.direction_id;
      reference['machine_id'] = payload.machine_id;
      reference['session_id'] = payload.session_id;
      if (payload.conversation_id) reference['conversation_id'] = payload.conversation_id;
      if (payload.manager) reference['manager'] = payload.manager;
    }
    contexts.push(reference);
    const next = this.serializeDraftContexts(contexts);
    if (contexts.length > 16 || utf8Bytes(next) > 65536 || !current()) return false;
    const revision = util.generateRandomUUID();
    this.sourceContext = next;
    this.draftRevision = revision;
    try {
      await this.persistDraft();
      return current() && this.draftRevision === revision;
    } catch (_) {
      if (current() && this.draftRevision === revision) {
        this.sourceContext = previous;
        this.draftRevision = previousRevision;
        this.error = 'cache_unavailable';
      }
      return false;
    }
  }
  draftMentionContexts(): Record<string, Object>[] {
    if (!this.sourceContext) return [];
    return this.draftContexts(this.sourceContext).filter((ref: Record<string, Object>) => ['workspace', 'context'].includes(Wire.text(ref, 'kind')));
  }
  removeMentionContext(ref: Record<string, Object>): void {
    const before = this.draftContexts(this.sourceContext), key = JSON.stringify(ref);
    const index = before.findIndex((candidate: Record<string, Object>) =>
      JSON.stringify(candidate) === key && ['workspace', 'context'].includes(Wire.text(candidate, 'kind')));
    if (index < 0) return;
    before.splice(index, 1);
    this.sourceContext = this.serializeDraftContexts(before);
    this.draftRevision = util.generateRandomUUID();
    void this.persistDraft().catch(() => { this.error = 'cache_unavailable'; });
  }
  draftMessageQuotes(): Record<string,Object>[] {
    if (!this.sourceContext) return [];
    return this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>) => ['message','quote'].includes(Wire.text(ref,'kind')));
  }
  otherContextTitle(): string {
    if (!this.sourceContext) return '';
    return this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>) => !['message','quote','forward'].includes(Wire.text(ref,'kind')))
      .map((ref:Record<string,Object>) => Wire.text(ref,'title')).filter((title:string) => !!title).join(' · ');
  }
  nonMentionOtherContextTitle(): string {
    if (!this.sourceContext) return '';
    return this.draftContexts(this.sourceContext)
      .filter((ref: Record<string, Object>) => !['message', 'quote', 'forward', 'workspace', 'context'].includes(Wire.text(ref, 'kind')))
      .map((ref: Record<string, Object>) => Wire.text(ref, 'title'))
      .filter((title: string) => !!title)
      .join(' · ');
  }
  removeNonMentionOtherContexts(): void {
    const keep = this.draftContexts(this.sourceContext)
      .filter((ref: Record<string, Object>) => ['message', 'quote', 'forward', 'workspace', 'context'].includes(Wire.text(ref, 'kind')));
    if (!keep.length) { this.removeContext(); return; }
    this.sourceContext = this.serializeDraftContexts(keep);
    this.draftRevision = util.generateRandomUUID();
    void this.persistDraft().catch(() => { this.error = 'cache_unavailable'; });
  }
  removeMessageQuote(ref: Record<string,Object>): void {
    const before=this.draftContexts(this.sourceContext),key=JSON.stringify(ref);
    const index=before.findIndex((candidate:Record<string,Object>) => JSON.stringify(candidate)===key &&
      ['message','quote'].includes(Wire.text(candidate,'kind')));
    if (index<0) return;
    before.splice(index,1); this.sourceContext=this.serializeDraftContexts(before);
    this.draftRevision=util.generateRandomUUID(); void this.persistDraft().catch(() => this.error='cache_unavailable');
  }
  removeOtherContexts(): void {
    const keep=this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>) => ['message','quote','forward'].includes(Wire.text(ref,'kind')));
    if (!keep.length) { this.removeContext(); return; }
    this.sourceContext=this.serializeDraftContexts(keep); this.draftRevision=util.generateRandomUUID();
    void this.persistDraft().catch(() => this.error='cache_unavailable');
  }
  contextTitle(): string {
    if (!this.sourceContext) return ''; const data = Wire.parse(this.sourceContext);
    return Wire.rows(data, 'contexts').map((item: Record<string, Object>) => Wire.text(item, 'title')).join(' · ') || Wire.text(data, 'title');
  }
  shortPath(path: string): string { return path.replace(/\\/g, '/').split('/').filter((part: string) => !!part).slice(-2).join('/'); }
  machineName(id: string): string { return this.inputMachine(id)?.title || id; }
  async reconcileWrites(): Promise<void> {
    const repo = this.repo(), generation = this.generation, scope = this.scope();
    if (!this.features.includes('client_ops')) {
      const journal = repo.mutations;
      if (journal) {
        for (const record of journal.blocked().slice()) {
          if (journal.record(record.id) === record && canReleaseUnconfirmedWriteFields(record.state, record.requiresReceipt, record.confirmedPending)) {
            await journal.finish(record, 'unknown', () => this.owns(generation, scope) && journal.blocked().includes(record));
          }
        }
      }
      if (this.owns(generation, scope)) {
        this.unresolvedWrites = repo.mutations?.blocked() || [];
        await this.restoreOutbox(generation, scope);
        await this.loadOfflineQueueForCurrentChat(generation, scope, this.target());
      }
      return;
    }
    const records = (repo.mutations?.blocked() || []).slice();
    for (const entry of await new ChatDraftStore(this.local).list(scope)) if (['pending', 'unknown'].includes(entry.state) && !records.some((record: MutationRecord) => record.id === entry.id) && !this.activeMessages.has(entry.id)) { const record = new MutationRecord(); record.id = entry.id; record.state = entry.state; records.push(record); }
    for (const record of records) {
      try {
        const result = await repo.call('/api/v1/ops/' + segment(record.id));
        if (!this.owns(generation, scope)) return;
        const state = Wire.text(result, 'state');
        if (['done', 'failed', 'unknown', 'pending'].includes(state)) {
          const journal = repo.mutations;
          // A concurrent authoritative refresh may acknowledge this exact row while the write waits its turn.
          if (journal && journal.record(record.id) === record) {
            await journal.finish(record, state, () => this.owns(generation, scope) && journal.blocked().includes(record));
          }
          const entry = (await new ChatDraftStore(this.local).list(scope)).find((item: ChatOutboxEntry) => item.id === record.id);
          if (entry) { if (state === 'done') await this.completeLocalDelivery(entry, scope); else await new ChatDraftStore(this.local).settle(scope, entry.id, state); }
        }
      } catch (error) {
        if (error instanceof HttpFailure && error.status === 404) {
          const journal = repo.mutations;
          if (journal && journal.record(record.id) === record && canReleaseUnconfirmedWriteFields(record.state, record.requiresReceipt, record.confirmedPending)) {
            await journal.finish(record, 'unknown', () => this.owns(generation, scope) && journal.blocked().includes(record));
          }
        }
        /* A missing receipt never proves that a write did not execute. */
      }
    }
    if (this.owns(generation, scope)) { this.unresolvedWrites = repo.mutations?.blocked() || [];
      await this.restoreOutbox(generation, scope);
      await this.loadOfflineQueueForCurrentChat(generation, scope, this.target()); }
  }
  async acknowledgeWrite(id: string): Promise<void> {
    const repo = this.repo(), generation = this.generation, scope = this.scope();
    if (this.features.includes('client_ops')) {
      try {
        const result = await repo.call('/api/v1/ops/' + segment(id)); if (!this.owns(generation, scope)) return;
        const state = Wire.text(result, 'state'), record = repo.mutations?.blocked().find((item: MutationRecord) => item.id === id);
        if (state !== 'unknown') {
          if (record && ['done', 'failed', 'pending'].includes(state)) await repo.mutations?.finish(record, state);
          const entry = (await new ChatDraftStore(this.local).list(scope)).find((item: ChatOutboxEntry) => item.id === id);
          if (entry && state === 'done') await this.completeLocalDelivery(entry, scope, repo);
          else if (entry && ['failed', 'pending'].includes(state)) await new ChatDraftStore(this.local).settle(scope, id, state);
          if (this.owns(generation, scope)) { this.unresolvedWrites = repo.mutations?.blocked() || []; await this.restoreOutbox(generation, scope); } return;
        }
      } catch (error) {
        const localOnly = !(repo.mutations?.blocked().some((record: MutationRecord) => record.id === id));
        const blockedRecord = repo.mutations?.record(id);
        const allowMissingReceipt = error instanceof HttpFailure && error.status === 404 && !localOnly &&
          !!blockedRecord && canAcknowledgeMissingReceiptFields(blockedRecord.state, blockedRecord.confirmedPending);
        if (allowMissingReceipt && repo.mutations && blockedRecord) {
          if (canReleaseUnconfirmedWriteFields(blockedRecord.state, blockedRecord.requiresReceipt, blockedRecord.confirmedPending)) {
            await repo.mutations.finish(blockedRecord, 'unknown', () => this.owns(generation, scope) && !!repo.mutations?.blocked().includes(blockedRecord));
          }
          if (!this.owns(generation, scope)) return;
        } else if (!(error instanceof HttpFailure && error.status === 404 && localOnly)) {
          if (this.owns(generation, scope)) this.failure(error as Error);
          return;
        } else if (!this.owns(generation, scope) || !this.canCheckLocalMessage(id)) {
          return;
        }
      }
    }
    await repo.mutations?.acknowledge(id);
    if (repo.mutations?.blocked().some((record: MutationRecord) => record.id === id)) return;
    await new ChatDraftStore(this.local).settle(scope, id, 'checked');
    if (this.owns(generation, scope)) { this.unresolvedWrites = repo.mutations?.blocked() || []; await this.restoreOutbox(generation, scope); }
  }
  private sshViewKey(hub: string): string { return 'view:' + scopeKey({ groupId: hub, managerId: '' }) + ':ssh-tunnel'; }
  private viewKey(key: string): string {
    if (key === 'pickIncludeQuestions') return 'device:pickIncludeQuestions';
    if (key === 'forwardTargets') return 'view:'+scopeKey({groupId:this.profile.id,managerId:''})+':forwardTargets';
    if (key === 'agent-hub-mode') return 'device:agent-hub-mode';
    if (key === 'usage.hiddenProviders') return 'device:usage.hiddenProviders';
    if (key === 'workstation.layout') return 'device:workstation.layout';
    if (key === 'tasks.filter' || key === 'personalTodos.filter' || key === 'personal.todos.filter.v1') {
      return 'device:' + key;
    }
    return key === 'ssh-tunnel' ? this.sshViewKey(this.profile.id) : 'view:' + this.scope() + ':' + key;
  }

  supportsAssistantTray(): boolean {
    return this.features.includes('assistant_tray') || this.features.includes('assistant_tray_v1');
  }

  private conversationTrayKey(conversationId: string): string {
    return this.scope() + ':' + conversationId;
  }

  conversationTraySnapshot(conversationId: string): TraySyncSnapshot | undefined {
    void this.conversationTrayRevision;
    return conversationId ? this.conversationTrays.get(this.conversationTrayKey(conversationId)) : undefined;
  }

  acceptConversationTrayPayload(conversationId: string, rawTray: Object | undefined | null): TraySyncSnapshot | undefined {
    if (!conversationId) return undefined;
    const parsed: ConversationTray | undefined = parseConversationTrayRecord(rawTray);
    if (!parsed) return undefined;
    const key = this.conversationTrayKey(conversationId);
    const decision: TraySyncDecision = acceptConversationTrayRecord(this.conversationTrays.get(key), parsed);
    if (!decision.accepted || !decision.snapshot) return decision.snapshot;
    this.conversationTrays.set(key, decision.snapshot);
    this.conversationTrayRevision++;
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
      if (Wire.bool(data, 'archived') === pending.archived) {
        this.optimisticArchivedSessions.delete(key);
        return row;
      }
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
    const present = new Set<string>();
    for (let i = 0; i < sessions.length; i++) {
      present.add(this.optimisticArchiveKey(sessions[i].machine, sessions[i].session || sessions[i].id));
    }
    for (let i = 0; i < conversations.length; i++) {
      present.add(this.optimisticArchiveKey(conversations[i].machine, conversations[i].session || conversations[i].id));
    }
    const toDelete: string[] = [];
    this.optimisticArchivedSessions.forEach((state: OptimisticArchiveState, key: string): void => {
      if (state.archived && startEpoch >= state.epoch && !present.has(key)) {
        toDelete.push(key);
      }
    });
    for (let i = 0; i < toDelete.length; i++) {
      this.optimisticArchivedSessions.delete(toDelete[i]);
    }
  }

  /** Optimistically marks a session/conversation archived until the next Hub snapshot agrees (#26006). */
  setConversationArchived(machineId: string, sessionId: string, archived: boolean): void {
    const cleanSession = (sessionId || '').trim();
    if (!cleanSession) return;
    const cleanMachine = (machineId || '').trim();
    const epoch = ++this.optimisticArchiveEpoch;
    this.optimisticArchivedSessions.set(this.optimisticArchiveKey(cleanMachine, cleanSession), { archived, epoch });
    const nextSessions = applyOptimisticArchivedToRows(this.sessions, cleanMachine, cleanSession, archived);
    if (nextSessions.changed) this.sessions = nextSessions.rows;
    const nextDirectory = applyOptimisticArchivedToRows(this.directorySessions, cleanMachine, cleanSession, archived);
    if (nextDirectory.changed) this.directorySessions = nextDirectory.rows;
    const nextConversations = applyOptimisticArchivedToRows(this.conversations, cleanMachine, cleanSession, archived);
    if (nextConversations.changed) this.conversations = nextConversations.rows;
    if (nextSessions.changed || nextDirectory.changed || nextConversations.changed) this.publishDirectory();
  }

  canDeleteSessionRow(row: ResourceRow): boolean { return canDeleteSessionRecord(row); }
  viewRevision(key: string): number { return this.local.revision(this.viewKey(key)); }
  /** Outcome bookkeeping stays on the admitted scope, even after navigation; Forget retires the captured epoch. */
  captureView(key: string): ClientViewLease {
    return this.captureViewPath(this.viewKey(key));
  }
  async savedRenameTargets(group:string, manager:string, machine:string, source:string, requestId:string):Promise<string[]> {
    const scope=this.scope(), generation=this.connectionGeneration();
    const root=this.viewKey('worktree-request:');
    const prefix=JSON.stringify([scope,group,manager,machine,source]).slice(0,-1)+',';
    const keys=await this.local.keys(root+prefix,requestId);
    if (!this.owns(generation,scope)) throw new Error('request_updated');
    return keys.filter((key:string)=>key.startsWith(root+prefix) && key.endsWith(',"rename"]')).map((key:string)=>key.slice(root.length));
  }
  private captureViewPath(path: string): ClientViewLease {
    const local = this.local, epoch = local.revision(path);
    const valid = (): boolean => local.accepts(path, epoch);
    return { storageKey:path, epoch: epoch, valid: valid,
      read: async (): Promise<string> => {
        if (!valid()) throw new Error('request_updated');
        const result = await local.get(path);
        if (!valid()) throw new Error('request_updated');
        return result;
      },
      write: async (value: string): Promise<void> => {
        if (!valid()) throw new Error('request_updated');
        await local.put(path, value, epoch);
        if (!valid()) throw new Error('request_updated');
      },
      clearIfUnchanged: async (expected: string): Promise<void> => {
        if (valid()) await local.remove(path, epoch, expected);
      } };
  }
  async saveView(key: string, value: string, expectedEpoch: number = this.viewRevision(key)): Promise<void> { await this.local.put(this.viewKey(key), value, expectedEpoch); }
  async loadView(key: string): Promise<string> { return this.local.get(this.viewKey(key)); }
  removeContext():void {
    const previous=this.sourceContext,target=this.target();this.sourceContext='';this.draftRevision=util.generateRandomUUID();
    this.persistDraft().then(()=>new ChatDraftStore(this.local).discardForwardMedia(target,previous,'')).catch(()=>this.error='failed');
  }
  private autoRenameKey(row: ResourceRow): string {
    const sid = row.session || row.id;
    return JSON.stringify([this.scope(), this.connectionGeneration(), row.machine, sid]);
  }
  canAutoRenameAgent(row: ResourceRow): boolean {
    if (!this.connected || row.kind !== 'session' || Wire.bool(row.data(), 'assistant')) return false;
    const data = row.data();
    const sid = row.session || row.id;
    if (sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript') return false;
    if (!this.demo && !this.features.includes('agent_autoname')) return false;
    return !!row.machine && !!sid;
  }
  isAutoRenamingRow(row: ResourceRow): boolean {
    if (!row || row.kind !== 'session') return false;
    return this.namingAgentKeys.includes(this.autoRenameKey(row));
  }
  async autoRenameAgent(row: ResourceRow): Promise<string> {
    if (!this.canAutoRenameAgent(row)) return '';
    const key = this.autoRenameKey(row);
    if (this.namingAgentKeys.includes(key)) return '';
    const machine = row.machine, sid = row.session || row.id;
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(sid) + '/autoname';
    if (this.operationBlocked(path)) return 'pending_action';
    const generation = this.generation, scope = this.scope();
    this.namingAgentKeys = this.namingAgentKeys.concat([key]);
    try {
      await this.repo().call(path, 'POST', {}, '', () => this.owns(generation, scope));
      if (!this.owns(generation, scope)) return '';
      if (this.demo) await this.refresh();
      return '';
    } catch (error) {
      if (!this.owns(generation, scope)) return '';
      const msg = error instanceof Error ? error.message : 'failed';
      return msg || 'failed';
    } finally {
      this.namingAgentKeys = this.namingAgentKeys.filter((entry: string) => entry !== key);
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
    this.launchDisplayRevision++;
  }
  optimisticLaunchDisplayModel(row: ResourceRow = this.selected): string {
    const _rev = this.launchDisplayRevision;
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
  async createAgent(prompt: string, machine: ResourceRow, directory: string, launcher: string, todoId: string = '', admit?: () => boolean, workspaceId: string = '', host: string = '', model: string = '', effort: string = '', tabName: string = '', agent: string = '', permissionMode: string = ''): Promise<ResourceRow> {
    if (machine.manager !== this.profile.manager) throw new Error('request_updated');
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    const row = await repo.createAgent(prompt, machine, directory, launcher, util.generateRandomUUID(), todoId, (): boolean => this.owns(generation, scope) && (!admit || admit()), workspaceId, host, model, effort, tabName, agent, permissionMode);
    if (!this.owns(generation, scope)) throw new Error('request_updated');
    if (model.trim()) this.recordLaunchDisplayModel(row.machine || machine.id, row.session || row.id, model);
    try { await this.refresh(); } catch (_) { if (this.owns(generation, scope)) this.error = 'failed'; }
    if (!this.owns(generation, scope)) throw new Error('request_updated'); row.group = this.profile.id; return row;
  }
  async saveKnowledge(row: ResourceRow, tags: string, importance: string): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(); await repo.saveKnowledge(row, tags.split(',').map((value: string) => value.trim()).filter((value: string) => !!value), importance);
      if (!this.owns(generation, scope)) return false;
      await this.reconcileAfterSave(row, generation, scope, target);
      return this.owns(generation, scope) && this.target() === target;
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  async searchKnowledge(query: string): Promise<void> {
    const generation = this.generation, scope = this.scope(), kind = this.knowledgeKind;
    const listSeq = ++this.resourceListSeq;
    const isUnfiltered = !query.trim();
    const kSeq = isUnfiltered ? ++this.knowledgeCacheSeq : 0;
    this.activeResourceListKind = 'knowledge';
    this.activeKnowledgeSearchQuery = isUnfiltered ? undefined : query;
    if (isUnfiltered) {
      this.knowledgeCacheInFlight++;
      this.knowledgeCachePendingSeq = kSeq;
      this.knowledgeCachePendingKind = kind;
    } else {
      this.filteredSearchPendingSeq = listSeq;
      this.filteredSearchPendingKind = kind;
      this.filteredSearchPendingQuery = query;
    }
    let committed = false;
    try {
      const repo = this.repo(), rows = await repo.knowledge(kind, query);
      if (isUnfiltered) {
        committed = this.commitUnfilteredKnowledgeSnapshot(rows, generation, scope, kind, kSeq);
      }
      if (this.owns(generation, scope) && this.knowledgeKind === kind && this.resourceListSeq === listSeq) {
        this.commitResourceRows(rows, 'knowledge', !isUnfiltered, kind, isUnfiltered ? undefined : query);
        if (!isUnfiltered) committed = true;
      }
    } catch (error) {
      if (this.owns(generation, scope) && this.knowledgeKind === kind && this.resourceListSeq === listSeq) this.failure(error as Error);
    } finally {
      if (isUnfiltered) {
        this.knowledgeCacheInFlight = Math.max(0, this.knowledgeCacheInFlight - 1);
        if (this.knowledgeCachePendingSeq === kSeq) {
          this.knowledgeCachePendingSeq = 0;
          this.knowledgeCachePendingKind = '';
        }
      } else if (this.filteredSearchPendingSeq === listSeq) {
        this.filteredSearchPendingSeq = 0;
        this.filteredSearchPendingKind = '';
        this.filteredSearchPendingQuery = '';
      }
      if (this.owns(generation, scope) && this.resourceListSeq === listSeq && this.resourceListBusy) {
        this.resourceListBusy = false;
        this.busy = false;
      }
      if (!committed) {
        if (isUnfiltered) {
          await this.recoverDelegatedKnowledgeCacheIfNeeded(kSeq);
        } else {
          await this.recoverDelegatedFilteredSearchIfNeeded(listSeq);
        }
      }
    }
  }
  private applyAcknowledgedInboxRow(row: ResourceRow, next: ResourceRow, target: string): void {
    this.selectedRefreshSeq++;
    const key = row.key();
    if (this.target() === target && this.selected.key() === key) this.selected = next;
    let matched = false;
    const updatedInbox = this.inbox.map((item: ResourceRow) => {
      if (item.key() === key) {
        matched = true;
        return next;
      }
      return item;
    });
    if (matched) {
      this.inbox = updatedInbox;
      this.reconcileCommittedResourceRows('inbox', this.inbox);
    } else if (this.resourceRows.some((item: ResourceRow) => item.kind === 'inbox' && item.key() === key)) {
      this.resourceRows = this.resourceRows.map((item: ResourceRow) => item.kind === 'inbox' && item.key() === key ? next : item);
    }
  }
  async replyTo(row: ResourceRow, text: string): Promise<boolean> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return false;
    try {
      const repo = this.repo(), next = await repo.reply(row, text, util.generateRandomUUID());
      if (!this.owns(generation, scope)) return false;
      this.applyAcknowledgedInboxRow(row, next, target);
      await this.reconcileActiveResourceAfterMutation('inbox', generation, scope, target);
      return this.owns(generation, scope);
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); return false; }
  }
  async processInbox(row: ResourceRow): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    if (row.manager !== this.profile.manager) return;
    try {
      const repo = this.repo(), next = await repo.processInbox(row);
      if (!this.owns(generation, scope)) return;
      this.applyAcknowledgedInboxRow(row, next, target);
      await this.reconcileActiveResourceAfterMutation('inbox', generation, scope, target);
    } catch (error) { if (this.owns(generation, scope) && this.target() === target) this.failure(error as Error); }
  }
  private refreshDemo(): void {
    const demo = this.demoRepository; if (!this.demo || !demo) return;
    const roster = demo.roster(); this.features = roster.features; this.mainId = roster.mainId;
    this.sessions = roster.sessions; this.sessionsReady = true; this.machines = roster.machines; this.conversations = roster.conversations; this.mainMachineId = roster.conversations.find((row: ResourceRow) => row.id === roster.mainId)?.machine || '';
    if (roster.leaders.length > 0 || roster.pinnedConversations.length > 0 || this.sidebarConfig !== '') {
      this.acceptSidebarConfig(Wire.payload(
        ['main', 'main_machine_id', 'leaders', 'pinned_conversations', 'conversation_pins_supported'],
        [roster.mainId, this.mainMachineId, roster.leaders, roster.pinnedConversations, roster.conversationPinsSupported]
      ));
    }
    this.todos = roster.todos; this.knowledge = roster.knowledge; this.inbox = roster.inbox;
    this.knowledgeCacheCommittedKind = this.knowledgeKind;
    this.indexDirectoryArchive();
    this.indexKnowledgeArchive(this.knowledge, this.knowledgeKind);
    this.timelineHighlightsSupported = true;
    this.timelineHighlights = demo.timelineHighlightsEnabled();
    this.intelligentUIV1Supported = true;
    this.intelligentUIV1 = demo.intelligentUIV1Enabled();
    this.visualAnswersDensitySupported = true;
    this.visualAnswersDensity = resolveVisualAnswersDensity({ visual_answers_density: demo.visualAnswersDensity() }, 'auto');
    const demoPrefs = demo.todosV2PrefsSnapshot();
    this.todosV2Prefs = {
      todos_v2_auto_seen: demoPrefs.todos_v2_auto_seen,
      todos_v2_pending_review_sla_hours: demoPrefs.todos_v2_pending_review_sla_hours,
      todos_v2_can_wait_sla_hours: demoPrefs.todos_v2_can_wait_sla_hours,
      todos_v2_fold_children: demoPrefs.todos_v2_fold_children,
      todos_v2_quiet_hours: demoPrefs.todos_v2_quiet_hours,
      todos_v2_digest_window_minutes: demoPrefs.todos_v2_digest_window_minutes
    };
    this.labsSeen = demo.labsSeenIds();
    this.rosterDefaultId = this.profile.manager;
    this.managers = [ResourceRow.from(demo.managerRecord(tr('local_demo')), 'manager')];
    if (this.selected.kind === 'session') { const current = this.sessions.find((row: ResourceRow) => row.id === this.selected.id && row.machine === this.selected.machine); if (current) this.selected = current; }
    else if (this.selected.kind === 'conversation') { const current = this.conversations.find((row: ResourceRow) => row.id === this.selected.id && (!row.machine || !this.selected.machine || row.machine === this.selected.machine)); if (current) this.selected = current; }
    this.directoryReady = true; this.directoryLoading = false; this.directoryUnavailable = 0; this.directoryUnavailableHubs = []; this.publishDirectory(); this.syncSideViews();
    if (!this.detached) nativeLiveView.syncFromModel(this).catch(() => {});
    if (this.context && !this.detached) {
      scheduleWidgetSnapshotSync(this.context, this);
      this.notifyModelSyncHooks();
    }
    if (demo) void this.refreshTodayTokens(demo, this.generation, this.scope());
  }
  useDemo(): void {
    this.ssh.stop(); this.stopReconnect(); this.closePendingRoute(); this.cancelDraftTimer(); this.flushBackgroundCallbacks().catch(() => {}); this.closeTranscript(); this.releaseTerminal(); this.retireViews(); this.repository?.close(); this.generation++; this.selectionGeneration++;
    this.placementReads.disconnect();
    this.privatePlacementReads.disconnect();
    this.publicPlacementRead = undefined;
    this.archives = new SessionArchive();
    this.conversationTrays.clear(); this.conversationTrayRevision++; this.optimisticArchivedSessions.clear();
    this.publishedImageLimits = {};
    this.namingAgentKeys = [];
    this.demo = true; this.pairingRequired = false; this.connected = true; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; this.hubCompatDetail = ''; if (!this.detached) replyTranslationStore.resetAll(); this.profile = new HubProfile('demo', tr('local_demo')); this.profile.hubId = 'demo'; this.profile.manager = 'demo';
    this.resetCollaborationRoles();
    this.features = []; this.rememberedHubModules = null; this.sidebarConfig = ''; this.navigationSyncStatus = 'localOnly'; this.navigationError = ''; this.startPageKey = ''; this.navAuthoritativeConfig = ''; this.navPendingUpload = false; this.navPagesPendingUpload = false; this.navStartPendingUpload = false; this.todayTokens = 0; this.todayTokensRefreshing = false; this.todayTokensEpoch++; this.resetWidgetMeetings(); this.questionReadsBook.reset(); this.questionReadsRevision++;
    this.countsViews = {}; this.countsRevision++; this.pushGradingEnabled = undefined;
    this.useHerdrTabName = false; this.agentsDisplaySupported = false; this.keepSeenUnread = false; this.keepSeenUnreadSupported = true; this.hideAgentIntroducedUnread = false; this.hideAgentIntroducedUnreadSupported = false; this.hideAgentIntroducedUnreadSaving = false; this.resetUnreadQuietState(); this.resetMainBackgroundState(true); this.resetPendingSignalState(true); this.agentsDisplaySaving = false; this.agentsDisplayRevision++; this.showBotmux = true; this.showBotmuxSupported = false; this.botmuxOwnerUnionId = undefined; this.turnChangesShown = null; this.turnChangesConfigured = false; this.turnChangesCanWrite = false; this.turnChangesUnsupported = false; this.turnChangesSaving = false; this.turnChangesError = ''; this.turnChangesPendingWrite = undefined; this.turnChangesRevision++; this.conversationOrder = []; this.savedConversationOrder = []; this.conversationArrange.resetPending(); this.initialSessionsListHydrated = false; this.initialHydratedKey = ''; this.refreshStartedWithSessionsList = false; this.helloHydrationKey = ''; this.helloHydrationPromise = undefined;
    void this.loadBotmuxDisplayMode();
    this.nextSuggestionsValue = true; this.nextSuggestionsLoaded = true; this.nextSuggestionsSaving = false; this.nextSuggestionsError = ''; this.nextSuggestionsRevision++;
    this.interjectBackground = false; this.interjectBackgroundSupported = false; this.interjectBackgroundSaving = false; this.interjectBackgroundError = ''; this.interjectBackgroundRevision++;
    this.todosV2Prefs = defaultClientTodosV2Prefs();
    this.timelineHighlights = false; this.timelineHighlightsSupported = true;
    this.timelineHighlightsSaving = false; this.timelineHighlightsConflict = false; this.timelineHighlightsError = '';
    this.timelineHighlightsEventConversation = ''; this.timelineHighlightsRevision++;
    this.intelligentUIV1 = false; this.intelligentUIV1Supported = true;
    this.intelligentUIV1Saving = false; this.intelligentUIV1Conflict = false; this.intelligentUIV1Error = '';
    this.visualAnswersDensity = 'auto'; this.visualAnswersDensitySupported = true;
    this.visualAnswersDensitySaving = false; this.visualAnswersDensityConflict = false; this.visualAnswersDensityError = '';
    this.labsSeen = null; this.todosV2Saving = false; this.todosV2Error = ''; this.assistantSettingsRevision++; this.assistantLabsRevision++;
    this.sendAttempts.clear(); this.feedbackChanged();
    this.demoRepository = new DemoRepository(this.local); this.repository = this.demoRepository;
    this.selected = new ResourceRow(); this.messages = []; this.publishedSource = undefined; this.revisionItems = []; this.revisionItemsVersion++; this.clearPendingDecisions(); this.clearDelegatedState(); this.pendingContinuationDraft = undefined; this.pendingShareDraft = undefined; this.pendingShareTodo = undefined; this.pendingShareTodoLocationPrefix = ''; this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.draftLoading = false;
    this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; this.unresolvedWrites = []; this.operationState = ''; this.resourceRows = []; this.detail = ''; this.reply = '';
    this.knowledgeKind = 'projects';
    void this.clearOnDemo(true);
    this.refreshDemo(); this.error = ''; this.section = 0;
  }
  releaseTerminal(): void { this.workspace?.hide(); this.terminalControl = false; }
  async background(keepTransportAlive: boolean = false): Promise<void> {
    this.foreground = false;
    this.stopCenterRecheck();
    this.closePendingRoute();
    if (!this.detached) { nativeLiveView.setForeground(false, this.hasPushRoute(), this.demo); replyTranslationStore.pauseAll(); }
    if (!keepTransportAlive) { this.ssh.stop(); this.stopReconnect(); }
    this.cancelDraftTimer();
    const flushes = this.flushBackgroundCallbacks();
    const transcriptFlush = this.closeTranscript();
    this.clearPendingDecisions(); this.releaseTerminal();
    this.feedbackChanged();
    if (!keepTransportAlive) { const repository = this.repository; repository?.close(); }
    const children = Array.from(this.views.values()).map((view: ClientModel): Promise<void> => view.background(keepTransportAlive));
    await Promise.all([transcriptFlush, this.persistDraft(), flushes, ...children]);
  }
  /** Tears down background SSH/WS transport once a background VOIP continuous task ends or is cancelled. */
  suspendBackgroundTransport(): void {
    if (this.foreground) return;
    this.ssh.stop();
    this.stopReconnect();
    const repository = this.repository;
    repository?.close();
    for (const view of this.views.values()) view.suspendBackgroundTransport();
  }
  activateForeground(): void { this.foreground = true; this.memoryPressureTier = 'normal'; this.lastMemoryTrimLevel = -1; this.scheduleCenterRecheck(); if (!this.detached) { nativeLiveView.setForeground(true); replyTranslationStore.resumeAll(); } this.feedbackChanged(); for (const view of this.views.values()) view.activateForeground(); }
  async foregrounded(): Promise<void> { if (this.retired) return; this.activateForeground(); await this.retryCleanup(); if (this.retired || !this.foreground) return; if (this.profile.id && !this.demo && !this.connected && this.hubCompat !== 'appTooOld') await this.selectProfile(this.profile, true); await this.flushNotification(); }
  async shutdown(): Promise<void> { await this.background(); this.retireViews(); if (!this.detached) { await this.local.close(); await this.archiveStore.close(); await this.localAiBridge.release(); } }

  /** Normalizes a candidate Hub alternate URL matching `HubTransport.normalizeBaseUrl()` and `EndpointConfig` (`https://`-only). */
  private normalizeCandidateHubUrl(raw: string): string {
    try {
      const normalized = normalizeAltCandidateUrl(raw);
      return isAllowedAltAddress(normalized) ? normalized : '';
    } catch (_) {
      return '';
    }
  }

  /** Updates post-pairing candidate Hub addresses (`https://` or direct LAN `http://`, max 8) and refreshes active transport. */
  async updateHubAddresses(hubId: string, addresses: string[]): Promise<boolean> {
    const cleanId = (hubId || this.profile.id || '').trim();
    if (!cleanId) return false;
    const deduped: string[] = [];
    const seen = new Set<string>();
    const targetProfile = this.profiles.find((p: HubProfile) => p.id === cleanId) || (this.profile.id === cleanId ? this.profile : undefined);
    if (!targetProfile) return false;
    if (targetProfile.baseUrl) {
      const normalizedPrimary = this.normalizeCandidateHubUrl(targetProfile.baseUrl);
      seen.add((normalizedPrimary || targetProfile.baseUrl.trim()).toLowerCase());
    }
    for (const raw of addresses) {
      const trimmed = (raw || '').trim();
      if (!trimmed) continue;
      const normalized = this.normalizeCandidateHubUrl(trimmed);
      if (!normalized) return false;
      const key = normalized.toLowerCase();
      if (seen.has(key)) continue;
      if (deduped.length >= 8) return false;
      seen.add(key);
      deduped.push(normalized);
    }
    targetProfile.addresses = deduped;
    targetProfile.manualAddressOrder = deduped.length > 0;
    if (this.profile.id === cleanId) {
      const next = new HubProfile(this.profile.id, this.profile.name, this.profile.baseUrl);
      next.addresses = deduped.slice();
      next.manualAddressOrder = targetProfile.manualAddressOrder;
      next.viaAddresses = (this.profile.viaAddresses || []).slice();
      next.hubId = this.profile.hubId;
      next.pin = this.profile.pin;
      next.manager = this.profile.manager;
      this.profile = next;
    }
    if (!this.demo) {
      try { await this.saveProfiles(); } catch (_) { return false; }
      if (this.profile.id === cleanId) {
        this.selectProfile(this.profile, true).catch(() => undefined);
      }
    }
    return true;
  }

  /** Reports whether a Cloudflare Access service token is stored for `hubId` without ever exposing secrets. */
  async readHubAccessSummary(hubId: string): Promise<Record<string, Object>> {
    const cleanId = (hubId || this.profile.id || '').trim();
    if (!cleanId || this.demo || !this.vault) {
      return Wire.payload(['configured', 'origin'], [false, '']);
    }
    let access: HubAccess | undefined;
    try {
      await this.vault.get(cleanId, (value: HubAccess | undefined): void => { access = value; });
    } catch (_) {
      access = undefined;
    }
    return Wire.payload(['configured', 'origin'], [!!access, access ? access.origin : '']);
  }

  /** Updates or clears the stored Cloudflare Access service token in the encrypted AssetStore vault. */
  async updateHubAccess(hubId: string, nextAccess: HubAccess | undefined): Promise<boolean> {
    const cleanId = (hubId || this.profile.id || '').trim();
    if (!cleanId) return false;
    if (this.demo) return true;
    if (!this.vault) throw new Error('storage_unavailable');
    const vault = this.vault;
    await this.credentialChange(cleanId, async (): Promise<void> => {
      const token = await vault.get(cleanId);
      if (!token) throw new Error('workspace_pair_again');
      await vault.put(cleanId, token, nextAccess);
    });
    if (this.profile.id === cleanId && !this.demo) {
      this.selectProfile(this.profile, true).catch(() => undefined);
    }
    return true;
  }

  private computerStatusCache: BoundedLruMap<string, CachedComputerStatus> = new BoundedLruMap<string, CachedComputerStatus>(COMPUTER_STATUS_CACHE_LIMIT);
  private computerStatusPending: Map<string, Promise<Record<string, Object> | undefined>> = new Map();

  cachedComputerStatus(row: ResourceRow, maxAgeMs: number = 30000): Record<string, Object> | undefined {
    if (!row || !row.id) return undefined;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    const entry = this.computerStatusCache.peek(key);
    if (!entry) return undefined;
    if (entry.generation !== this.generation || entry.scope !== this.scope()) {
      this.computerStatusCache.delete(key);
      return undefined;
    }
    if (Date.now() - entry.fetchedAt > maxAgeMs) return undefined;
    this.computerStatusCache.get(key);
    return entry.data;
  }

  updateComputerStatusCache(row: ResourceRow, data: Record<string, Object>): void {
    if (!row || !row.id) return;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    this.computerStatusCache.set(key, {
      data,
      fetchedAt: Date.now(),
      generation: this.generation,
      scope: this.scope()
    });
  }

  invalidateComputerStatus(machineId: string): void {
    this.computerStatusCache.delete('computer:' + machineId);
    this.computerStatusCache.delete('desktop:' + machineId);
  }

  async prefetchComputerStatus(row: ResourceRow, force: boolean = false): Promise<Record<string, Object> | undefined> {
    if (!row || !row.id || this.demo || !this.connected) return undefined;
    const key = (row.isLinuxDesktop() ? 'desktop:' : 'computer:') + row.id;
    if (!force) {
      const cached = this.cachedComputerStatus(row);
      if (cached) return cached;
      const inflight = this.computerStatusPending.get(key);
      if (inflight) return inflight;
    }
    const generation = this.generation;
    const scope = this.scope();
    const encId = segment((row.id || '').trim());
    const path = row.isLinuxDesktop()
      ? '/api/v1/machines/' + encId + '/desktop'
      : '/api/v1/machines/' + encId + '/computer';
    const work = this.repo().call(path).then((res: Record<string, Object>): Record<string, Object> => {
      if (this.owns(generation, scope)) {
        this.computerStatusCache.set(key, { data: res, fetchedAt: Date.now(), generation, scope });
      }
      return res;
    }).finally((): void => {
      if (this.computerStatusPending.get(key) === work) {
        this.computerStatusPending.delete(key);
      }
    });
    this.computerStatusPending.set(key, work);
    return work;
  }

  /** Tests reachability of a candidate Hub URL and returns measured latency without leaking credentials. */
  async testHubAddress(url: string): Promise<Record<string, Object>> {
    const clean = (url || '').trim();
    if (!clean) return Wire.payload(['reachable', 'latency_ms', 'error'], [false, 0, 'invalid']);
    const start = Date.now();
    if (this.demo) {
      return Wire.payload(['reachable', 'latency_ms', 'error'], [true, 18, '']);
    }
    let access: HubAccess | undefined;
    if (this.vault && this.profile.id) {
      try { await this.vault.get(this.profile.id, (value: HubAccess | undefined): void => { access = value; }); } catch (_) {}
    }
    try {
      const cleanKey = canonicalUrlKey(clean);
      const isViaTarget = (this.profile.viaAddresses || []).some((viaUrl: string) => canonicalUrlKey(viaUrl) === cleanKey);
      if (typeof Pairing.reachableRoute === 'function') {
        if (isViaTarget) {
          await Pairing.reachableRoute('', [], [clean], this.profile.hubId, '', (): boolean => !this.retired, access, true);
        } else {
          await Pairing.reachableRoute(clean, [], [], this.profile.hubId, this.profile.pin, (): boolean => !this.retired, access, true);
        }
      } else {
        await Pairing.reachable(clean, [], this.profile.hubId, this.profile.pin, (): boolean => !this.retired, access, true);
      }
      return Wire.payload(['reachable', 'latency_ms', 'error'], [true, Math.max(1, Date.now() - start), '']);
    } catch (err) {
      const code = (err as Error)?.message || 'unreachable';
      return Wire.payload(['reachable', 'latency_ms', 'error'], [false, Math.max(0, Date.now() - start), code]);
    }
  }

  archiveScope(): string {
    const hubId = this.demo ? 'demo' : this.profile.id;
    const managerId = this.demo ? 'demo' : this.profile.manager;
    return hubId ? this.archiveStore.scopeFor(hubId, managerId) : '';
  }

  async clearOnDemo(reopenForDemo: boolean = false): Promise<void> {
    await this.archiveStore.clearOnDemo().catch(() => {});
    await this.localAiBridge.purgeHub('demo').catch(() => {});
    await this.confidentialVault?.remove('demo').catch(() => {});
    this.offlineOutbox.forgetHub('demo');
    purgeFeedMemoryCacheForHub(this.local as Object, 'demo');
    await this.local.purgeHub('demo').catch(() => {});
    if (this.demo || this.profile.id === 'demo') {
      this.offlineQueueItems = [];
      this.offlineQueueOptIn = false;
      this.offlineQueueBusy = false;
    }
    if (reopenForDemo && this.demo) {
      this.archiveStore.allowHub('demo');
      this.localAiBridge.allowHub('demo');
      this.local.allowHub('demo');
      this.offlineOutbox.allowScope(scopeKey({ groupId: 'demo', managerId: 'demo' }));
      this.indexDemoArchive();
    }
  }

  private indexDemoArchive(): void {
    this.indexDirectoryArchive();
    this.indexKnowledgeArchive(this.knowledge, this.knowledgeCacheCommittedKind || this.knowledgeKind);
  }

  private rowUpdatedTimestamp(row: ResourceRow): number {
    const data = row.data();
    const raw = Wire.text(data, 'updated_at', Wire.text(data, 'last_at', Wire.text(data, 'created_at')));
    const parsed = raw ? Date.parse(raw) : NaN;
    return Number.isFinite(parsed) ? parsed : Date.now();
  }

  private indexDirectoryArchive(): void {
    if (!this.archiveStore.isOpen()) return;
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isScopeCurrent(scope)) return;
    const items: ArchiveConversationInput[] = [];
    const combined = this.conversations.concat(this.sessions);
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
      void this.archiveStore.indexConversations(scope, items).catch(() => {});
    }
  }

  private indexTranscriptArchive(row: ResourceRow, items: readonly TranscriptItem[]): void {
    if (!this.archiveStore.isOpen() || !row.id || items.length === 0) return;
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isScopeCurrent(scope)) return;
    const sid = row.session || row.id;
    const chatKey = encodeArchiveChatKey(row.kind || 'conversation', row.machine || '', sid);
    const messages: ArchiveMessageInput[] = [];
    const slice = items.slice(-200);
    for (let i = 0; i < slice.length; i++) {
      const item = slice[i];
      if (!item || !item.id) continue;
      if (item.role !== 'user' && item.role !== 'assistant') continue;
      const text = (displayQuestionReply(item).text || item.text || '').trim();
      if (!text) continue;
      messages.push({
        itemId: item.id,
        role: item.role,
        seq: typeof item.seq === 'number' && Number.isFinite(item.seq) ? item.seq : i,
        body: text,
        createdAt: this.itemTime(item) || Date.now()
      });
    }
    const convInput: ArchiveConversationInput = {
      id: chatKey,
      title: row.title || sid,
      summary: messages.length > 0 ? messages[messages.length - 1].body.slice(0, 240) : (row.detail || ''),
      updatedAt: this.rowUpdatedTimestamp(row)
    };
    void this.archiveStore.indexConversations(scope, [convInput]).catch(() => {});
    if (messages.length > 0) {
      void this.archiveStore.indexMessages(scope, chatKey, messages).catch(() => {});
    }
  }

  private indexKnowledgeArchive(rows: readonly ResourceRow[], kind: string): void {
    if (!this.archiveStore.isOpen() || rows.length === 0) return;
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isScopeCurrent(scope)) return;
    const cleanKind = (kind || '').trim() || 'projects';
    const items: ArchiveKnowledgeInput[] = [];
    for (let i = 0; i < rows.length; i++) {
      const row = rows[i];
      if (!row.id) continue;
      const data = row.data();
      const body = Wire.text(data, 'content') || Wire.text(data, 'summary') || Wire.text(data, 'body') || row.detail || '';
      items.push({
        itemId: row.id,
        title: row.title || row.id,
        body,
        updatedAt: this.rowUpdatedTimestamp(row)
      });
    }
    if (items.length > 0) {
      void this.archiveStore.indexKnowledge(scope, cleanKind, items).catch(() => {});
    }
  }

  async searchLocalArchive(query: string, scopeKind: 'chats' | 'agents' | 'all' = 'all'): Promise<ArchiveSearchHit[]> {
    const scope = this.archiveScope();
    if (!scope || !this.archiveStore.isOpen() || !this.archiveStore.isScopeCurrent(scope)) return [];
    const kinds: ArchiveSearchKind[] = scopeKind === 'agents'
      ? ['conversation', 'message']
      : ['conversation', 'message', 'knowledge'];
    const hits = await this.archiveStore.search(scope, query, { kinds, limit: 30 });
    if (scopeKind === 'all') return hits;
    return hits.filter((hit: ArchiveSearchHit): boolean => {
      if (hit.kind === 'knowledge') return scopeKind === 'chats';
      const parts = decodeArchiveChatKey(hit.chatKey);
      const rowKind = parts ? parts.kind : 'conversation';
      return scopeKind === 'agents' ? rowKind === 'session' : rowKind !== 'session';
    });
  }

  rowFromArchiveHit(hit: ArchiveSearchHit): ResourceRow | undefined {
    if (hit.kind === 'knowledge') {
      const found = this.knowledge.find((r: ResourceRow) => r.id === hit.refId);
      if (found) return found;
      const row = ResourceRow.from(
        Wire.payload(['id', 'title', 'content', 'kind'], [hit.refId, hit.title, hit.body, hit.chatKey]),
        'knowledge'
      );
      row.group = this.profile.id;
      row.manager = this.profile.manager;
      return row;
    }
    const parts = decodeArchiveChatKey(hit.chatKey);
    if (!parts) return undefined;
    const pool = parts.kind === 'session' ? this.sessions.concat(this.archives.rows) : this.conversations;
    const existing = pool.find((r: ResourceRow) =>
      (!parts.machineId || r.machine === parts.machineId) && (r.session || r.id) === parts.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [parts.sessionId, parts.sessionId, parts.machineId, hit.title || parts.sessionId, hit.snippet || hit.body]
    );
    const row = ResourceRow.from(data, parts.kind === 'session' ? 'session' : 'conversation');
    row.group = this.profile.id;
    row.manager = this.profile.manager;
    return row;
  }

  private effectiveArchiveHubId(): string {
    return this.demo ? 'demo' : this.profile.id;
  }

  private effectiveArchiveManagerId(): string {
    return this.demo ? 'demo' : this.profile.manager;
  }

  async askLocalArchive(query: string, scopeKind: 'chats' | 'agents' | 'all' = 'all'): Promise<LocalRagAnswer> {
    const generation = this.connectionGeneration();
    const modelScope = this.scope();
    const hubId = this.effectiveArchiveHubId();
    const managerId = this.effectiveArchiveManagerId();
    const cleanQuery = (query || '').trim();
    if (!hubId || !cleanQuery) {
      return {
        query: cleanQuery,
        answer: '',
        engine: 'extractive_fallback',
        citations: [],
        promptBytes: 0,
        redactionCount: 0,
        rejectedCrossScopeCount: 0,
        truncated: false
      };
    }

    const hits = await this.searchLocalArchive(cleanQuery, scopeKind);
    if (!this.owns(generation, modelScope)) {
      return {
        query: cleanQuery,
        answer: '',
        engine: 'extractive_fallback',
        citations: [],
        promptBytes: 0,
        redactionCount: 0,
        rejectedCrossScopeCount: 0,
        truncated: false
      };
    }

    const vault = this.confidentialVault;
    const answer = await this.localAiBridge.answerFromArchive({
      query: cleanQuery,
      hits: hits.slice(0, 8),
      hubId,
      managerId,
      expectedEpoch: this.archiveStore.hubEpoch(hubId),
      redactPrompt: vault
        ? async (prompt: string): Promise<string> => (await vault.redactForLocalInference(hubId, prompt)).redactedText
        : undefined
    });

    if (!this.owns(generation, modelScope)) {
      return {
        query: cleanQuery,
        answer: '',
        engine: 'extractive_fallback',
        citations: [],
        promptBytes: 0,
        redactionCount: 0,
        rejectedCrossScopeCount: 0,
        truncated: false
      };
    }
    return answer;
  }

  async searchVisualArchive(query: string, limit: number = 30): Promise<VisualSearchHit[]> {
    const generation = this.connectionGeneration();
    const modelScope = this.scope();
    const hubId = this.effectiveArchiveHubId();
    const managerId = this.effectiveArchiveManagerId();
    if (!hubId || !(query || '').trim()) return [];
    const results = await this.localAiBridge.searchImages(hubId, managerId, query, limit);
    if (!this.owns(generation, modelScope)) return [];
    return results;
  }

  async indexVisualArchiveImage(
    imagePath: string,
    row?: ResourceRow,
    itemId: string = '',
    caption: string = ''
  ): Promise<boolean> {
    const hubId = this.effectiveArchiveHubId();
    const managerId = this.effectiveArchiveManagerId();
    const scope = this.archiveScope();
    if (!hubId || !scope || !this.archiveStore.isScopeCurrent(scope) || !imagePath) return false;
    this.localAiBridge.allowHub(hubId);
    const targetRow = row || this.selected;
    const sessionId = targetRow ? (targetRow.session || targetRow.id) : '';
    const machineId = targetRow ? targetRow.machine : '';
    const title = targetRow ? (targetRow.title || sessionId) : '';
    return await this.localAiBridge.indexImage(hubId, managerId, {
      imagePath,
      sessionId,
      machineId,
      itemId,
      title,
      caption
    });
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
    const pool = this.conversations.concat(this.sessions).concat(this.archives.rows);
    const existing = pool.find((r: ResourceRow) =>
      (!hit.machineId || r.machine === hit.machineId) && (r.session || r.id) === hit.sessionId
    );
    if (existing) return existing;
    const data = Wire.payload(
      ['id', 'session_id', 'machine_id', 'title', 'last_text'],
      [hit.sessionId, hit.sessionId, hit.machineId, hit.title || hit.sessionId, hit.snippet]
    );
    const row = ResourceRow.from(data, 'conversation');
    row.group = this.profile.id;
    row.manager = this.profile.manager;
    return row;
  }

  getLocalAiDiagnostics(): LocalAiDiagnosticsSnapshot {
    const ai = this.localAiBridge.getDiagnostics();
    const vault = this.confidentialVault
      ? this.confidentialVault.probeCapability()
      : new ConfidentialVault(this.context).probeCapability();
    return { ai, vault };
  }

  localAiDiagnosticsSummary(): string {
    const snap = this.getLocalAiDiagnostics();
    const ragLabel = snap.ai.activeRagEngine === 'rag_kit'
      ? tr('local_rag_engine_rag_kit')
      : snap.ai.activeRagEngine === 'local_chat_model'
        ? tr('local_rag_engine_local_model')
        : tr('local_rag_engine_extractive');
    const visionLabel = snap.ai.visionSearchSupported
      ? tr('local_vision_source_kit')
      : tr('local_vision_source_fallback');
    const vaultLabel = snap.vault.mode === 'confidential_enclave'
      ? tr('local_ai_vault_enclave')
      : tr('local_ai_vault_asset_fallback');
    return tr('local_ai_diagnostics_summary')
      .replace('{rag}', ragLabel)
      .replace('{vision}', visionLabel)
      .replace('{vault}', vaultLabel);
  }

  private async loadOfflineQueueForCurrentChat(generation: number, scope: string, target: string): Promise<void> {
    if (!this.profile.id || !this.selected.id || this.demo) {
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = [];
        this.offlineQueueOptIn = false;
      }
      return;
    }
    try {
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (!this.owns(generation, scope) || this.target() !== target) return;
      this.offlineQueueItems = state.items;
      this.offlineQueueOptIn = state.optIn;
    } catch (_) {}
  }

  async setOfflineQueueOptIn(enabled: boolean): Promise<void> {
    if (this.demo || !this.profile.id || !this.selected.id || !this.isChat()) return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      const state = await this.offlineOutbox.setOptIn(scope, target, enabled);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueOptIn = state.optIn;
        this.offlineQueueItems = state.items;
      }
    } catch (_) {
      if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable';
    }
  }

  async queueOfflineMessage(rawText: string, autoSendOnReconnect: boolean = false): Promise<boolean> {
    const text = (rawText || '').trim();
    if (!text || this.demo || !this.profile.id || !this.selected.id || !this.isChat() || !this.canCompose() || this.decisionBlocksMessage()) {
      return false;
    }
    if (utf8Bytes(text) > 100000) {
      this.error = 'chat_attachment_text_too_large';
      return false;
    }
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.offlineQueueBusy = true;
    try {
      await this.offlineOutbox.stage(scope, target, util.generateRandomUUID(), text, autoSendOnReconnect);
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = state.items;
        this.offlineQueueOptIn = state.optIn;
        if (this.draft === rawText || this.draft.trim() === text) {
          this.cancelDraftTimer();
          this.draft = '';
          this.draftRevision = util.generateRandomUUID();
          await this.persistDraft().catch(() => {});
        }
      }
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target) {
        const msg = error instanceof Error ? error.message : 'cache_unavailable';
        this.error = msg;
      }
      return false;
    } finally {
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueBusy = false;
      }
    }
  }

  async editOfflineQueueItem(id: string): Promise<boolean> {
    const item = this.offlineQueueItems.find((entry: OfflineOutboxItem) => entry.id === id);
    if (!item || item.status === 'sending' || item.receiptState === 'unknown' || item.dispatchedBefore) return false;
    const mergedDraft = this.draft.trim() ? (item.text + '\n' + this.draft) : item.text;
    if (utf8Bytes(mergedDraft) > 100000) {
      this.error = 'chat_attachment_text_too_large';
      return false;
    }
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      const state = await this.offlineOutbox.remove(scope, target, id);
      if (!this.owns(generation, scope) || this.target() !== target) return false;
      this.offlineQueueItems = state.items;
      if (state.items.some((entry: OfflineOutboxItem) => entry.id === id)) return false;
      this.cancelDraftTimer();
      this.draft = mergedDraft;
      this.draftRevision = util.generateRandomUUID();
      await this.persistDraft().catch(() => {});
      return true;
    } catch (_) {
      if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable';
      return false;
    }
  }

  async removeOfflineQueueItem(id: string): Promise<void> {
    const item = this.offlineQueueItems.find((entry: OfflineOutboxItem) => entry.id === id);
    if (!item || item.status === 'sending') return;
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      const state = await this.offlineOutbox.remove(scope, target, id);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = state.items;
      }
    } catch (_) {
      if (this.owns(generation, scope) && this.target() === target) this.error = 'cache_unavailable';
    }
  }

  async toggleOfflineItemAutoSend(id: string, enabled: boolean): Promise<void> {
    const generation = this.generation, scope = this.scope(), target = this.target();
    try {
      await this.offlineOutbox.setAutoSend(scope, target, id, enabled);
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = state.items;
      }
    } catch (_) {}
  }

  private offlineMessagePath(row: ResourceRow): string {
    return '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/messages';
  }

  canSendOfflineQueuedNow(): boolean {
    if (!this.canSend() || this.demo || !this.selected.id) return false;
    if (['pending', 'unknown'].includes(this.operationState)) return false;
    const msgPath = this.offlineMessagePath(this.selected);
    if (this.operationBlocked(msgPath)) return false;
    if (this.repository?.mutations?.blocked().some((r: MutationRecord) => r.path === msgPath && r.method === 'POST')) return false;
    return true;
  }

  async sendOfflineQueueItemNow(id: string): Promise<boolean> {
    if (!this.connected || this.demo || !this.canSendOfflineQueuedNow()) return false;
    const item = this.offlineQueueItems.find((entry: OfflineOutboxItem) => entry.id === id);
    if (!item || !canManualSendOfflineItem(item, this.connected)) return false;
    const generation = this.generation, scope = this.scope(), target = this.target();
    this.offlineQueueBusy = true;
    try {
      return await this.dispatchOfflineQueueItem(item, this.selected, generation, scope, target);
    } finally {
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueBusy = false;
      }
    }
  }

  private resolveOfflineTargetRow(targetKey: string): ResourceRow | undefined {
    if (this.selected.id && this.target(this.selected) === targetKey) {
      return this.selected;
    }
    try {
      const parsed = JSON.parse(targetKey) as Object;
      if (!Array.isArray(parsed) || parsed.length !== 4) return undefined;
      const kind = typeof parsed[1] === 'string' ? parsed[1] : '';
      const machine = typeof parsed[2] === 'string' ? parsed[2] : '';
      const id = typeof parsed[3] === 'string' ? parsed[3] : '';
      const pool = kind === 'session' ? this.sessions : this.conversations;
      return pool.find((r: ResourceRow) => r.kind === kind && r.machine === machine && r.id === id);
    } catch (_) {
      return undefined;
    }
  }

  private async dispatchOfflineQueueItem(
    item: OfflineOutboxItem,
    row: ResourceRow,
    generation: number,
    scope: string,
    target: string
  ): Promise<boolean> {
    if (!this.connected || this.demo || !this.repository || !this.owns(generation, scope)) return false;
    if (!this.capabilities(row).canSend || Wire.bool(row.data(), 'archived') || Wire.bool(row.data(), 'deleted')) return false;
    if (target === this.target() && (this.decisionBlocksMessage() || !this.canSend() || ['pending', 'unknown'].includes(this.operationState))) return false;

    const repo = this.repository;
    const msgPath = this.offlineMessagePath(row);
    if (this.operationBlocked(msgPath)) return false;
    if (repo.mutations?.blocked().some((r: MutationRecord) => r.path === msgPath && r.method === 'POST')) return false;

    const draftStore = new ChatDraftStore(this.local);
    let draftEntries: ChatOutboxEntry[] = [];
    try {
      draftEntries = await draftStore.list(scope);
    } catch (_) {
      return false;
    }
    if (!this.owns(generation, scope) || !this.connected || this.repository !== repo) return false;
    if (draftEntries.some((entry: ChatOutboxEntry) => entry.target === target && ['pending', 'unknown'].includes(entry.state))) {
      return false;
    }

    const hasFailedAttempt =
      draftEntries.some((entry: ChatOutboxEntry) => entry.id === item.id && entry.state === 'failed') ||
      repo.mutations?.record(item.id)?.state === 'failed';
    const dispatchId = hasFailedAttempt ? util.generateRandomUUID() : item.id;
    if (hasFailedAttempt) {
      await draftStore.discardEchoed(scope, [item.id]).catch(() => {});
      if (this.owns(generation, scope) && this.target() === target) {
        this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry) => entry.id !== item.id);
      }
    }

    const marked = await this.offlineOutbox.markSending(scope, target, item.id);
    if (!marked) return false;
    if (this.owns(generation, scope) && this.target() === target) {
      const midState = await this.offlineOutbox.loadChat(scope, target);
      if (this.owns(generation, scope) && this.target() === target) {
        this.offlineQueueItems = midState.items;
      }
    }

    let ok = false;
    let unknownOutcome = false;
    let errorCode = '';

    if (target === this.target() && this.selected.id) {
      ok = await this.dispatchMessage(
        repo,
        row,
        item.text,
        [],
        generation,
        scope,
        target,
        undefined,
        '',
        '',
        (): boolean => this.owns(generation, scope) && this.connected && this.target() === target && this.canSend(),
        dispatchId
      );
      if (!ok) {
        errorCode = this.error || (this.lastDispatchUnknown ? 'result_unknown' : 'send_failed');
        unknownOutcome = errorCode === 'pending_action' ? false : this.lastDispatchUnknown;
      }
    } else {
      let dispatched = false;
      try {
        const currentRow = this.sessionRow(row);
        const isAssistant = row.kind === 'conversation' || Wire.bool(currentRow.data(), 'assistant');
        const applySwitch = !isAssistant && (!!Wire.text(Wire.object(currentRow.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(row.data(), 'pending_switch'), 'launcher'));
        dispatched = true;
        await repo.send(
          row,
          item.text,
          dispatchId,
          '',
          [],
          (): boolean => this.owns(generation, scope) && this.connected && this.repository === repo && this.capabilities(row).canSend,
          this.imageLimits(row).requestBytes,
          '',
          '',
          '',
          applySwitch
        );
        ok = true;
      } catch (error) {
        errorCode = error instanceof HttpFailure ? error.code : (error instanceof Error && error.message === 'pending_action' ? 'pending_action' : 'send_failed');
        if (errorCode === 'pending_action') {
          unknownOutcome = false;
        } else {
          unknownOutcome = error instanceof HttpFailure ? (error.resultUnknown || error.resultPending) : dispatched;
        }
      }
    }

    const nextState = await this.offlineOutbox.settleDispatchResult(
      scope,
      target,
      item.id,
      ok ? 'sent' : (unknownOutcome ? 'failed_unknown' : 'failed_pre_dispatch'),
      errorCode
    );
    if (this.owns(generation, scope) && this.target() === target) {
      this.offlineQueueItems = nextState.items;
    }
    return ok;
  }

  async drainAutoSendOfflineQueue(): Promise<void> {
    if (!this.connected || this.demo || !this.profile.id || !this.repository || this.offlineDrainRunning) return;
    const generation = this.generation, scope = this.scope();
    this.offlineDrainRunning = true;
    try {
      const targets = await this.offlineOutbox.listScopeTargets(scope);
      for (let t = 0; t < targets.length; t++) {
        if (!this.owns(generation, scope) || !this.connected) return;
        const target = targets[t];
        const row = this.resolveOfflineTargetRow(target);
        if (!row) continue;
        const state = await this.offlineOutbox.loadChat(scope, target);
        if (!this.owns(generation, scope) || !this.connected) return;
        if (target === this.target()) {
          this.offlineQueueItems = state.items;
          this.offlineQueueOptIn = state.optIn;
        }
        for (let i = 0; i < state.items.length; i++) {
          const item = state.items[i];
          if (!canAutoSendOfflineItem(item)) continue;
          if (!this.owns(generation, scope) || !this.connected) return;
          await this.dispatchOfflineQueueItem(item, row, generation, scope, target);
        }
      }
    } finally {
      this.offlineDrainRunning = false;
    }
  }

  private indexMessageExtras(message: ChatMessage, side: SideRequestExtraction, cardReply: CardReplyParsed | null): void {
    const keys: string[] = [];
    if (message.itemId) keys.push(message.itemId);
    if (message.id && message.id !== message.itemId) keys.push(message.id);
    for (let i = 0; i < keys.length; i++) {
      const k = keys[i];
      if (side.isSideRequest) this.messageSideRequests.set(k, side);
      else this.messageSideRequests.delete(k);
      if (cardReply) this.messageCardReplies.set(k, cardReply);
      else this.messageCardReplies.delete(k);
    }
  }

  sideRequestFor(message: ChatMessage): SideRequestExtraction | undefined {
    return (message.itemId ? this.messageSideRequests.get(message.itemId) : undefined) ||
      this.messageSideRequests.get(message.id);
  }

  cardReplyFor(message: ChatMessage): CardReplyParsed | undefined {
    return (message.itemId ? this.messageCardReplies.get(message.itemId) : undefined) ||
      this.messageCardReplies.get(message.id);
  }

  heldBlockerFor(message: ChatMessage): HeldBlockerMeta | undefined {
    if (!message.held || message.held.blocker !== 'background_tasks') return undefined;
    return {
      blocker: message.held.blocker,
      tasks: message.held.backgroundTasks,
      totalCount: message.held.backgroundTasksCount
    };
  }

  activeBackgroundBlockedHeld(): ActiveBackgroundBlockedHeld | undefined {
    if (this.selected.kind !== 'conversation') return undefined;
    for (let i = 0; i < this.messages.length; i++) {
      const msg = this.messages[i];
      if (!msg.held) continue;
      const blocker = this.heldBlockerFor(msg);
      if (blocker && blocker.blocker === 'background_tasks') {
        return { message: msg, blocker };
      }
    }
    return undefined;
  }

  isStoppingBackground(): boolean {
    return this.stoppingBackgroundKey === this.interruptIdentity();
  }

  stopBackgroundError(): string {
    return this.stopBackgroundErrorTarget === this.target() ? this.stopBackgroundErrorMessage : '';
  }

  private mapStopBackgroundErrorKey(error: Object): string {
    if (error instanceof HttpFailure) {
      const code = (error.code || '').trim().toLowerCase();
      if (code === 'active_turn' || code === 'turn_active') return 'chat_undelivered_bg_refusal_active_turn';
      if (code === 'compacting' || code === 'compaction') return 'chat_undelivered_bg_refusal_compaction';
      if (code === 'pending_question' || code === 'question_pending') return 'chat_undelivered_bg_refusal_question';
      if (code === 'node_outdated' || code === 'unsupported' || error.status === 404 || error.status === 501) {
        return 'chat_undelivered_bg_refusal_outdated';
      }
      if (error.message && !/^[a-z0-9_]+$/.test(error.message)) return error.message;
    }
    return error instanceof Error && error.message ? error.message : 'failed';
  }

  async stopBackgroundTasksAndSend(heldId: string): Promise<boolean> {
    if (!this.connected || this.demo || !this.repository || !heldId) return false;
    const row = this.selected;
    if (row.kind !== 'conversation') return false;
    const key = this.interruptIdentity();
    if (this.stoppingBackgroundKey === key) return false;
    const generation = this.generation, scope = this.scope(), target = this.target(), repo = this.repo();
    const sid = row.session || row.id;
    const path = '/api/v1/assistant/conversations/' + segment(sid) + '/undelivered/' + segment(heldId) + '/stop-background-and-send';
    this.stoppingBackgroundKey = key;
    if (this.stopBackgroundErrorTarget === target) this.stopBackgroundErrorMessage = '';
    try {
      await repo.call(path, 'POST', {}, '', (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo);
      if (!this.owns(generation, scope) || this.target() !== target || this.repository !== repo) return false;
      const clearSource = (source: ResourceRow): boolean => {
        const data = source.data(), list = Wire.rows(data, 'undelivered');
        if (list.length === 0) return false;
        const updated = list.map((entry: Record<string, Object>) => {
          const eid = Wire.text(entry, 'id');
          if (eid !== heldId && Wire.text(entry, 'blocker') !== 'background_tasks') return entry;
          const next: Record<string, Object> = {};
          const keys = Object.keys(entry);
          for (let ki = 0; ki < keys.length; ki++) {
            const k = keys[ki];
            if (k === 'blocker' || k === 'background_tasks' || k === 'background_tasks_count' || k === 'error') continue;
            next[k] = entry[k];
          }
          next['state'] = 'waiting';
          return next;
        });
        data['undelivered'] = updated;
        source.raw = JSON.stringify(data);
        return true;
      };
      const primary = this.heldSourceRow(row), secondary = this.sessionRow(row);
      const changedPrimary = clearSource(primary);
      const changedSecondary = secondary !== primary ? clearSource(secondary) : false;
      if (changedPrimary || changedSecondary) {
        this.publishMessages();
      }
      this.queueRefresh(true);
      return true;
    } catch (error) {
      if (this.owns(generation, scope) && this.target() === target) {
        const msgKey = this.mapStopBackgroundErrorKey(error as Object);
        this.stopBackgroundErrorTarget = target;
        this.stopBackgroundErrorMessage = tr(msgKey) !== msgKey ? tr(msgKey) : msgKey;
      }
      return false;
    } finally {
      if (this.stoppingBackgroundKey === key) this.stoppingBackgroundKey = '';
    }
  }

  async continueInNewChat(): Promise<boolean> {
    if (!this.connected || this.demo || !this.repository) return false;
    const row = this.selected;
    if (!row || (row.kind !== 'session' && row.kind !== 'conversation')) return false;
    const sid = row.session || row.id;
    const machine = row.machine || this.mainMachineId;
    if (!sid || !machine) return false;
    const target = this.target();
    if (this.continuingNewChatTarget === target) return false;
    const generation = this.generation, scope = this.scope(), repo = this.repo();
    this.continuingNewChatTarget = target;
    try {
      const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(sid) + '/continue-in-new-chat';
      const result = await repo.call(path, 'POST', {}, util.generateRandomUUID(), (): boolean => this.owns(generation, scope) && this.repository === repo);
      if (!this.owns(generation, scope) || this.repository !== repo) return false;
      const sessionObj = Wire.object(result, 'session');
      const nextRow = Object.keys(sessionObj).length > 0
        ? ResourceRow.from(sessionObj, row.kind)
        : undefined;
      await this.refresh();
      if (nextRow && this.owns(generation, scope)) {
        nextRow.group = this.profile.id;
        await this.select(nextRow);
      }
      return true;
    } catch (error) {
      if (this.owns(generation, scope)) this.failure(error as Error);
      return false;
    } finally {
      if (this.continuingNewChatTarget === target) this.continuingNewChatTarget = '';
    }
  }

  private async restoreOwnSendsForScope(scope: string): Promise<void> {
    if (!scope || this.ownSendsLoadedScope === scope) return;
    if (this.ownSendsLoadTask) {
      await this.ownSendsLoadTask.catch(() => {});
      if (this.ownSendsLoadedScope === scope) return;
    }
    const task = (async (): Promise<void> => {
      try {
        const raw = await this.local.get('own-sends:' + scope);
        if (raw && this.scope() === scope) {
          this.ownSends.adoptJson(raw);
        }
        if (this.scope() === scope) this.ownSendsLoadedScope = scope;
      } catch (_) {}
    })();
    this.ownSendsLoadTask = task;
    try { await task; } finally { if (this.ownSendsLoadTask === task) this.ownSendsLoadTask = undefined; }
  }

  private async persistOwnSends(scope: string): Promise<void> {
    if (!scope) return;
    try { await this.local.put('own-sends:' + scope, this.ownSends.exportJson()); } catch (_) {}
  }

  private agentLabelForWithdrawn(): string {
    const data = this.sessionRow().data();
    return Wire.text(data, 'agent_label') || Wire.text(data, 'agent') || this.selected?.title || 'Claude';
  }

  private static readonly withdrawnStandInKeys: readonly string[] = [
    'chat_context_only_note',
    'chat_forward_single_note',
    'chat_forward_several_note',
    'chat_context_image_note',
    'chat_context_files_note'
  ];

  private static withdrawnStandInNotes(): string[] {
    return ClientModel.withdrawnStandInKeys.map((key: string): string => tr(key)).filter((v: string): boolean => !!v.trim());
  }

  private static mergeWithdrawnDraft(currentDraft: string, restoredText: string): string {
    const cur = currentDraft.trim();
    const back = restoredText.trim();
    if (!cur) return back;
    if (!back) return cur;
    return back + '\n' + cur;
  }

  private scheduleWithdrawnRestore(scope: string, target: string, rawItems: readonly TranscriptItem[], withdrawnIds: readonly string[]): void {
    const prev = this.withdrawnRestoreChain;
    const task = (async (): Promise<void> => {
      if (prev) await prev.catch(() => {});
      await this.restoreOwnSendsForScope(scope);
      if (this.retired || this.scope() !== scope) return;
      this.processWithdrawnMessages(target, rawItems, withdrawnIds);
    })();
    this.withdrawnRestoreChain = task;
    void task.finally(() => {
      if (this.withdrawnRestoreChain === task) this.withdrawnRestoreChain = undefined;
    });
  }

  private processWithdrawnMessages(target: string, rawItems: readonly TranscriptItem[], withdrawnIds: readonly string[]): void {
    if (target !== this.target()) return;
    const scope = this.scope();
    const pending: WithdrawnPendingRef[] = this.localMessages
      .filter((entry: ChatOutboxEntry) => entry.target === target && entry.state !== 'done')
      .map((entry: ChatOutboxEntry): WithdrawnPendingRef => ({ id: entry.id, createdAt: entry.at }));
    const plan = this.ownSends.peekNewestRestore(
      target,
      rawItems,
      withdrawnIds,
      pending,
      (item: TranscriptItem): boolean => isAgentInput(item),
      ClientModel.withdrawnStandInNotes()
    );
    if (target !== this.target()) return;
    if (plan.handledIds.length > 0) {
      this.ownSends.commitRestoreClaim(target, plan.handledIds);
      void this.persistOwnSends(scope);
    }
    const restored = plan.candidate;
    if (!restored) return;
    if (restored.text.trim()) {
      this.updateDraft(ClientModel.mergeWithdrawnDraft(this.draft, restored.text));
    }
    if (restored.context) {
      this.sourceContext = this.sourceContext.trim()
        ? this.appendContextEntries(this.sourceContext, restored.context)
        : restored.context;
    }
    this.withdrawnRestoreImages = restored.images.slice();
    void this.persistDraft().catch(() => {});
    const agent = this.agentLabelForWithdrawn();
    this.withdrawnNoticeId = restored.id;
    this.withdrawnNoticeText = tr('chat_withdrawn_restored').replace('{agent}', agent);
  }

  clearWithdrawnNotice(id: string): void {
    if (this.withdrawnNoticeId === id) {
      this.withdrawnNoticeId = '';
      this.withdrawnNoticeText = '';
      this.withdrawnRestoreImages = [];
    }
  }
}

export const client = new ClientModel();
