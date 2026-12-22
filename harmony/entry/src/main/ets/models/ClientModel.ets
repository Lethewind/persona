import type { CallFirstStartOptions, StartGateLock } from '../core/StarterCallCoordinator';
import {
  canAcknowledgeMissingReceiptFields,
  canReleaseUnconfirmedWriteFields
} from '../core/PendingWriteSummary';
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
import type { ShareHandoffClaim, ShareHandoffEnvelope } from '../core/ShareExtensionFlow';
import { PendingContinuationDraft, matchesPendingContinuationDraft, matchesPendingShareDraft, PhoneListRead, defaultClientTodosV2Prefs, emptyColdStartMetrics, formatColdStartMetricsSummary, managerHeaderMap, parseAssistantLabsSeen, resolveClientTodosV2Prefs } from './ClientBootstrap';
import type { CachedComputerStatus, ClientTodosV2AttentionPrefs, ClientViewLease, ColdStartMetrics, DevicePreferenceChange, ExpandedAttachmentList, SidebarChatTotal, WidgetTodoToggleResult } from './ClientBootstrap';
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
import { SshTunnel } from './SshTunnel';
import type { PairingSshRoute } from './PairingSsh';
import { storedPhoneInterfaceStyle } from '../core/PhoneInterfaceStyle';
import { clientLocale, setClientLanguage } from '../core/ClientLocale';
import { dictationLocale, dictationTexts } from '../core/DictationLanguage';
import { dictationPreference } from '../platform/DictationPreference';
import type { HubDictationSocket } from '../core/HubDictationSession';
import type { UnreadQuietDisplayState } from '../core/UnreadQuietRules';
import { ChatSendFeedback } from '../core/ChatSendFeedback';
import { i18n } from '@kit.LocalizationKit';
import { DemoRepository } from './DemoRepository';
import { utf8Bytes } from '../core/TranscriptCache';
import { feedMemoryCacheFor, purgeFeedMemoryCacheForHub } from '../core/FeedCacheSync';
import { ChatDraftStore, ChatDraft, ChatOutboxEntry, DraftForwardImage, draftForwardRows } from './ChatDraftStore';
import { clearImagePreviews } from '../platform/NativePreview';
import { forwardPrefix, forwardOrigin, forwardGroups } from '../core/ChatForwardWire';
import { chatTrace, parseReplyTokenUsage } from '../core/ChatDiagnostics';
import type { HubCompatState } from '../core/HubCompat';
import type { HealthSnapshotBacking } from '../platform/NativeHealthSync';
import { replyTranslationStore, ReplyTranslationOwner } from './ReplyTranslationStore';
import type { ReplyTranslationMode, TranslationPrefsData } from '../core/ReplyTranslation';
import { parseMessageContent } from '../core/MessageContent';
import type { DelegatedAnswer } from '../core/DelegateDecisions';
import { AgentAttentionCard } from './AgentAttention';
import type { AssistantQuestionEvidenceRow } from './AgentAttention';
import type { PreparedAttachmentSend } from './ChatAttachments';
import { nativeLiveView } from '../platform/NativeLiveView';
import { SessionWorkspace } from './SessionWorkspace';
import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { HubTransport, EndpointConfig, HttpFailure } from '../platform/HubTransport';
import type { DebugMockHubLaunch } from '../platform/DebugMockHubLaunch';
import { CredentialVault } from '../platform/CredentialVault';
import { LocalStore } from '../platform/LocalStore';
import { SessionRelations } from './SessionRelations';
import { SessionArchive } from './SessionArchive';
import type { TraySyncSnapshot } from './AssistantTrays';
import { HubRepository, segment } from './HubRepository';
import { backgroundActivityFolded, backgroundActivityFoldPatch, backgroundActivityPlacementVisibility, composerModelVariantPatch, conversationHeaderPatch, conversationPlacementPatch, conversationPlacementReset } from '../core/ConversationPlacements';
import type { ComposerModelChoice, ConversationHeaderAction, ConversationPlacementSection } from '../core/ConversationPlacements';
import { savedPromptPlacementPatch, savedPromptPlacementReset } from '../core/SavedPromptPlacements';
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
import { countUnmatchedPendingFollowUps, filterWithdrawnItems, withdrawnClientMsgIds, withdrawnClientMsgIdSet, withdrawnQueuedIdSet } from '../core/WithdrawnMessages';
import type { PendingLocalFollowUpRef } from '../core/WithdrawnMessages';
import { STREAM_OWNER_PRE_ECHO, STREAM_OWNER_UNSET, placeLivePreviewAndOutbox, resolveStreamOwnerSeq } from '../core/InterjectionPlacement';
import { RosterMembershipRead } from './ConversationMembership';
import { Wire, ResourceRow, ChatMessage, Decision, HubProfile, HeldAgentMessage, ImageLimits } from './Wire';
import type { HeldBlockerMeta, UndeliveredBackgroundTask } from '../core/HeldMessagePresentation';
import { tr, Strings } from '../design/Strings';
import { withSourceContext, messageDisplay } from './Compatibility';
import { MutationRecord } from './MutationStore';
import { mutationItemKey } from './TaskRouteCompat';
import { TranscriptModel } from './TranscriptModel';
import type { TranscriptLoadState } from './TranscriptModel';
import type { ItemsErrorKind } from '../core/ItemsLoadRecovery';
import { Pairing, PairingTarget } from '../platform/Pairing';
import type { NetBearerKind } from '../platform/NativeNetResilience';
import { ConversationPlanReplay } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import { isAgentInput, recordedDuration } from '../core/AgentEvents';
import { collaborationCall } from '../core/CollaborationTranscript';
import type { ReplySource } from '../core/ReplyModels';
import { scopeKey, sessionCapabilities, TranscriptReducer, projectTranscriptRows, transcriptRecord, displayQuestionReply } from '../core/Domain';
import type { WorkInspectionStep, TranscriptProjectionMemory, TranscriptDisplayRow, SessionCapabilityInput, EffectiveSessionCapabilities, TranscriptItem, TranscriptSnapshot, JsonObject } from '../core/Domain';
import { isRecordingModuleAllowed } from '../core/XiaoYiActions';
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
import type { AssistantLaunchComputer, AssistantLeaderInfo, ConversationSwitchReport, ConversationSwitchesRequestOptions } from '../core/MultiComputerLaunch';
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
import type { KeptHubCountsViews } from '../core/CountsView';
import { buildDeviceRegisterPayload, deviceRegisterPath } from '../core/NotificationSettings';
import { scheduleWidgetSnapshotSync } from '../platform/NativeFormSync';
import { QuestionReadsBook } from '../core/QuestionReads';
import type { QuestionReadsSnapshot } from '../core/QuestionReads';
import type { RuntimeSessionSearchItem } from '../core/AssistantSearch';
import type { NavigationPatchOptions, NavigationSyncStatus, SidebarPagesConfig } from '../core/SidebarNavigation';
import { IndexedArchiveStore } from '../platform/IndexedArchiveStore';
import type {
  ArchiveConversationInput,
  ArchiveKnowledgeInput,
  ArchiveMessageInput
} from '../platform/IndexedArchiveStore';
import { decodeArchiveChatKey, encodeArchiveChatKey } from '../core/OfflineArchiveSearch';
import type { ArchiveSearchHit, ArchiveSearchKind } from '../core/OfflineArchiveSearch';
import { OfflineOutboxQueue } from '../core/OfflineOutboxQueue';
import type { OfflineOutboxItem } from '../core/OfflineOutboxQueue';
import { LocalAiBridge } from '../platform/LocalAiBridge';
import type { LocalAiDiagnostics } from '../platform/LocalAiBridge';
import { ConfidentialVault } from '../platform/ConfidentialVault';
import type { ConfidentialVaultStatus } from '../platform/ConfidentialVault';
import type { LocalRagAnswer, LocalRagCitation, VisualSearchHit } from '../core/LocalRagEngine';
import { nativePushKit } from '../platform/NativePushKit';
import type { PushKitDiagnosticsSnapshot } from '../core/PushKitDiagnostics';
import { ClientConnectionController, type ClientConnectionHost } from './ClientConnectionController';
import { ClientSessionStore, type ClientSessionStoreHost, type HeldActionReceipt } from './ClientSessionStore';
import { ClientResourceController, type ClientResourceHost } from './ClientResourceController';
import { ClientInteractionController, type ClientInteractionHost } from './ClientInteractionController';
import { ClientMessagingController, type ClientMessagingHost } from './ClientMessagingController';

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

interface PendingShareDraft {
  target: PendingContinuationDraft;
  claim: ShareHandoffClaim;
}

interface ComposerSessionSnapshot {
  row: ResourceRow;
  raw: string;
  data: Record<string, Object>;
  capabilities: EffectiveSessionCapabilities;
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
      root.stopReconnect(); root.connection.reconnectAttempt = 0; root.generation++; root.selectionGeneration++; root.connected = false;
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
  private pendingShareHandoff: ShareHandoffClaim | undefined = undefined;
  private pendingShareDraft: PendingShareDraft | undefined = undefined;
  private pendingShareTodo: ShareHandoffEnvelope | undefined = undefined;
  private pendingShareTodoLocationPrefix: string = '';
  private flushingShareTodo: boolean = false;
  private pendingContinuationDraft: PendingContinuationDraft | undefined = undefined;
  @Trace rememberedHubModules: string[] | null = null;
  @Trace publicPlacementRead: UIPlacementRead | undefined = undefined;
  @Trace publicPlacementEditorStatus: UIPlacementEditorStatus = 'offline';
  private readonly placementReads = new UIPlacementReads((value: UIPlacementRead | undefined): void => {
    this.publicPlacementRead = value;
    this.syncTranscriptBackgroundFold();
  }, (status: UIPlacementEditorStatus): void => {
    this.publicPlacementEditorStatus = status;
  });
  @Trace privatePlacementRead: UIPlacementRead | undefined = undefined;
  @Trace privatePlacementEditorStatus: UIPlacementEditorStatus = 'offline';
  private readonly privatePlacementReads = new UIPlacementReads((value: UIPlacementRead | undefined): void => {
    this.privatePlacementRead = value;
  }, (status: UIPlacementEditorStatus): void => {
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
  @Trace conversationOrder: string[] = [];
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
  private countsViewsKey(hubId: string): string { return this.sessionStore.countsViewsKey(hubId); }
  helloFeaturesList(includeNotify: boolean = !this.detached && this.alerts): string[] {
    return this.connection.helloFeaturesList(includeNotify);
  }
  private applyCountsRosterReconcile(hub: string): void {
    this.sessionStore.applyCountsRosterReconcile(hub);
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
      await repo.call(deviceRegisterPath(), 'POST', payload, '', (): boolean => this.owns(generation, scope));
      return true;
    } catch (_) {
      return false;
    }
  }
  openXiaoYiRoute(routeJson: string): void {
    if (!routeJson || routeJson.length > 16384) return;
    this.pendingXiaoYiRoute = routeJson;
  }
  receiveShareHandoff(claim: ShareHandoffClaim): boolean {
    if (!claim.envelope.token || claim.envelope.autoSend !== false || claim.until <= Date.now()) return false;
    this.pendingShareHandoff = claim;
    this.pendingShareHandoffRevision++;
    return true;
  }
  hasPendingShareHandoff(): boolean {
    return !!this.pendingShareHandoff;
  }
  consumePendingShareHandoff(): ShareHandoffClaim | undefined {
    const current = this.pendingShareHandoff;
    this.pendingShareHandoff = undefined;
    return current;
  }
  async setPendingShareDraft(claim: ShareHandoffClaim, draft: string): Promise<'staged' | 'delivered' | 'retry'> {
    const envelope = claim.envelope;
    const scope = this.scope();
    if (await new ChatDraftStore(this.local).acceptedShare(scope, envelope.token)) return 'delivered';
    if (this.demo || this.scope() !== scope || claim.until <= Date.now() || this.profile.id !== envelope.targetProfileId ||
      this.profile.manager !== envelope.targetManagerId) return 'retry';
    const target = new PendingContinuationDraft(this.profile.id, envelope.targetMachineId,
      envelope.targetSessionId, draft, this.profile.manager);
    this.pendingShareDraft = { target: target, claim: claim };
    return 'staged';
  }
  clearPendingShareDraft(): void {
    if (this.pendingShareDraft) void this.pendingShareDraft.claim.release();
    this.pendingShareDraft = undefined;
  }
  hasPendingShareDraft(): boolean {
    return !!this.pendingShareDraft && this.pendingShareDraft.claim.until > Date.now();
  }
  private applyPendingShareDraft(): Promise<void> | undefined {
    const pending = this.pendingShareDraft;
    if (!pending || this.draftLoading || !this.profile.id || !this.selected.id) return undefined;
    if (pending.claim.until <= Date.now()) {
      this.clearPendingShareDraft();
      return undefined;
    }
    if (!matchesPendingShareDraft(pending.target, this.demo ? 'demo' : this.profile.id, this.demo ? '' : this.profile.manager,
      this.selected.kind, this.selected.machine, this.selected.id, this.selected.session || this.selected.id, this.mainId)) {
      return undefined;
    }
    const text = pending.target.draft;
    const existing = this.draft.trim();
    const merged = !existing ? text : existing.includes(text) ? this.draft : this.draft.trimEnd() + '\n\n' + text;
    if (!text || utf8Bytes(merged) > 100000) {
      this.error = 'chat_attachment_text_too_large';
      this.clearPendingShareDraft();
      return undefined;
    }
    this.pendingShareDraft = undefined;
    return this.persistShareDraft(pending.claim, merged);
  }
  private async persistShareDraft(claim: ShareHandoffClaim, merged: string): Promise<void> {
    const scope = this.scope(), target = this.target(), selection = this.selectionGeneration;
    const revision = this.draftRevision, pairing = this.pairingRevision();
    // A reconnect may advance the selection counter while retaining the very same draft.
    const current = (): boolean => this.scope() === scope && this.target() === target && this.pairingRevision() === pairing;
    // Keep edits, sends and autosaves off the old revision during the local transaction.
    this.draftLoading = true;
    try {
      const draft = new ChatDraft();
      draft.text = merged;
      draft.context = this.sourceContext;
      draft.revision = util.generateRandomUUID();
      await new ChatDraftStore(this.local).saveShare(target, draft, scope, claim.envelope.token, claim.until);
      if (current() && this.draftRevision === revision && (selection === this.selectionGeneration || !this.draftLoading)) {
        this.draft = draft.text;
        this.draftRevision = draft.revision;
      }
    } catch (_) {
      if (current() && claim.until > Date.now()) this.error = 'cache_unavailable';
      await claim.release();
      return;
    } finally {
      if (current() && selection === this.selectionGeneration) {
        this.draftLoading = false;
        this.messaging.flushDeferredWithdrawnRestore();
      }
    }
    // A failed acknowledgement cannot undo the committed draft and receipt.
    await claim.acknowledge();
  }
  consumePendingShareDraftNow(): boolean {
    return !!this.applyPendingShareDraft();
  }
  setPendingShareTodo(envelope: ShareHandoffEnvelope | undefined, locationPrefix: string = ''): void {
    if (!envelope || String(envelope.mode) !== 'todo' || envelope.autoSend !== false) {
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
    const saved = this.profiles.find((item: HubProfile): boolean => item.id === targetProfileId);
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
  private agentsDisplayKey(hubId: string): string { return this.sessionStore.agentsDisplayKey(hubId); }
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
  @Trace hubCompat: HubCompatState = 'ok';
  @Trace hubCompatNoticeDismissed: boolean = false;
  @Trace hubCompatDetail: string = '';
  @Trace section: number = 0;
  @Trace sessions: ResourceRow[] = [];
  @Trace sessionsReady: boolean = false;
  @Trace private attentionCards: AgentAttentionCard[] = [];
  @Trace private attentionOwner: string = '';
  private attentionReadRevision: number = 0;
  @Trace archives: SessionArchive = new SessionArchive();
  @Trace conversationTrays: Map<string, TraySyncSnapshot> = new Map();
  @Trace conversationTrayRevision: number = 0;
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
  private liveStreamOwnerSeq: number = STREAM_OWNER_UNSET;
  private lastObservedEchoedUserSeq: number = -1;
  private pendingStreamTurnReset: boolean = false;
  @Trace localOutboxRevision: number = 0;
  @Trace memoryPressureTier: MemoryPressureTier = 'normal';
  @Trace memoryTrimGeneration: number = 0;
  private lastMemoryTrimLevel: number = -1;
  private messageSideRequests: BoundedLruMap<string, SideRequestExtraction> = new BoundedLruMap<string, SideRequestExtraction>(MESSAGE_METADATA_CACHE_LIMIT);
  private messageCardReplies: BoundedLruMap<string, CardReplyParsed> = new BoundedLruMap<string, CardReplyParsed>(MESSAGE_METADATA_CACHE_LIMIT);
  private reconcileHeldReceipts(owner: ClientModel, scope: string, kind: 'session' | 'conversation'): void {
    this.sessionStore.reconcileHeldReceipts(owner, scope, kind);
  }
  private continuingNewChatTarget: string = '';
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
  @Trace launchDisplayRevision: number = 0;
  @Trace sidebarConfig: string = '';
  @Trace private chatTotal: SidebarChatTotal | undefined = undefined;
  @Trace navigationSyncStatus: NavigationSyncStatus = 'unknown';
  @Trace navigationSaving: boolean = false;
  @Trace sidebarVisibilitySaving: boolean = false;
  @Trace sidebarVisibilityError: string = '';
  @Trace navigationError: string = '';
  @Trace startPageKey: string = '';
  @Trace todayTokens: number = 0;
  readonly questionReadsBook: QuestionReadsBook = new QuestionReadsBook();
  @Trace questionReadsRevision: number = 0;
  readonly archiveStore: IndexedArchiveStore = new IndexedArchiveStore();
  readonly localAiBridge: LocalAiBridge = new LocalAiBridge();
  confidentialVault: ConfidentialVault | undefined;
  @Trace offlineQueueItems: OfflineOutboxItem[] = [];
  @Trace offlineQueueOptIn: boolean = false;
  @Trace offlineQueueBusy: boolean = false;
  @Trace delegatedRevision: number = 0;

  delegatedForSelected(): DelegatedAnswer[] { return this.interactions.delegatedForSelected(); }

  reansweredFor(uid: string): Record<string, string> | undefined { return this.interactions.reansweredFor(uid); }

  dropDelegated(uid: string): void { this.interactions.dropDelegated(uid); }

  private clearDelegatedState(): void { this.interactions.clearDelegatedState(); }

  private keepDelegatedAnswer(decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>): void {
    this.interactions.keepDelegatedAnswer(decision, answeredBy, reason, answers);
  }

  noteReanswered(uidOrId: string, answers: Record<string, string>): void {
    this.interactions.noteReanswered(uidOrId, answers);
  }

  canChangeDelegatedAnswer(answer: DelegatedAnswer): boolean {
    return this.interactions.canChangeDelegatedAnswer(answer);
  }

  async reanswerDelegated(answer: DelegatedAnswer, changedAnswers: Record<string, string>): Promise<string> {
    return this.interactions.reanswerDelegated(answer, changedAnswers);
  }
  allChatsTotal(): string { return this.sessionStore.allChatsTotal(); }
  private beginChatTotalRead(): (snapshot: Record<string, Object>) => void {
    return this.sessionStore.beginChatTotalRead();
  }
  acceptSidebarConfig(assistant: Record<string,Object>, confirmedEdit: boolean = false): void {
    this.sessionStore.acceptSidebarConfig(assistant, confirmedEdit);
  }
  conversationPinsSupported(): boolean { return this.sessionStore.conversationPinsSupported(); }
  conversationPinsOrthogonal(): boolean { return this.sessionStore.conversationPinsOrthogonal(); }
  pinnedConversationIds(): string[] { return this.sessionStore.pinnedConversationIds(); }
  applyNavigationConfig(data: Record<string, Object>, fromServer: boolean = true): void {
    this.sessionStore.applyNavigationConfig(data, fromServer);
  }
  sidebarPagesConfig(): SidebarPagesConfig { return this.sessionStore.sidebarPagesConfig(); }
  sidebarOmitted(): string[] { return this.sessionStore.sidebarOmitted(); }
  supportsSidebarVisibility(): boolean { return this.sessionStore.supportsSidebarVisibility(); }
  canEditSidebarVisibility(): boolean { return this.sessionStore.canEditSidebarVisibility(); }
  setSidebarOmitted(key: string, omitted: boolean): Promise<boolean> {
    return this.sessionStore.setSidebarOmitted(key, omitted);
  }
  arrangedSidebarSpaces(available: string[]): string[] {
    return this.sessionStore.arrangedSidebarSpaces(available);
  }
  isDirectoryChildOf(parent: ClientModel): boolean { return this.sessionStore.isDirectoryChildOf(parent); }
  saveNavigationPatch(options: NavigationPatchOptions): Promise<boolean> {
    return this.sessionStore.saveNavigationPatch(options);
  }
  private preferenceTask: Promise<void> = Promise.resolve();
  private async changePreferences(action: () => Promise<void>): Promise<void> { const task = this.preferenceTask.then(action, action); this.preferenceTask = task.catch((): void => {}); await task; }
  @Trace language: string = 'default';
  @Trace languageChanging: boolean = false;
  @Trace appearance: number = 0;
  @Trace style: string = 'system';
  @Trace alerts: boolean = true;
  @Trace terminalText: string = '';
  @Trace terminalControl: boolean = false;
  @Trace resourceRows: ResourceRow[] = [];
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
  private transcriptOwner: (() => boolean) | undefined;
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
    return transcript.readPlanDetails(plan, (): boolean => stillOpen() && this.transcript === transcript && this.target() === target);
  }
  transcriptItems(): readonly TranscriptItem[] { return this.revisionItems.slice(); }
  transcriptHistory(): string { return this.revisionHistory; }
  hasLocalSendInFlight(): boolean { return this.operationState === 'pending' || this.activeMessages.size > 0; }
  hasCompactionInFlight(): boolean { return this.transcript?.liveCompacting === true; }
  revisionSessionRow(row: ResourceRow = this.selected): ResourceRow {
    return this.sessionStore.revisionSessionRow(row);
  }
  revisionConversationRow(row: ResourceRow = this.selected): ResourceRow | undefined {
    return this.sessionStore.revisionConversationRow(row);
  }

  private activityOwner: string = '';
  private activityRounds: readonly BackgroundRound[] = [];
  private cachedSessionByTarget(targetKey: string): ResourceRow | undefined {
    return this.sessionStore.cachedSessionByTarget(targetKey);
  }
  private cachedSessionByMachineSession(machine: string, sid: string): ResourceRow | undefined {
    return this.sessionStore.cachedSessionByMachineSession(machine, sid);
  }
  mainActivityRow(): ResourceRow | undefined { return this.sessionStore.mainActivityRow(); }
  private isMainActivityRow(row: ResourceRow): boolean { return this.sessionStore.isMainActivityRow(row); }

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
    this.sideViews.forEach((view: ClientModel): void => {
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
        const latest = this.sessionStore.conversationById(sel.id, sel.machine);
        if (latest && !sel.matches(latest)) view.selected = latest;
      }
      if (view.demo && view.isChat() && view.chatVisible) {
        void view.loadChat(view.selected);
      } else if (view.isChat() && view.selected.kind === 'session' && (view.connected || view.demo)) {
        view.refreshDecisions().catch((): void => {});
      }
    });
  }

  // A detail context retains its paired Hub and manager without changing the workspace selection.
  async viewFor(row: ResourceRow, allowCachedSession: boolean = false): Promise<ClientModel> {
    const group = row.group || this.profile.id;
    if (group === this.profile.id && (!row.manager || row.manager === this.profile.manager)) return this;
    if (this.retired || !this.profile.id || this.demo || this.forgettingProfiles.has(group) || this.cleanupProfiles.has(group)) throw new Error('request_updated');
    const source = group === this.profile.id ? this.profile : this.profiles.find((profile: HubProfile): boolean => profile.id === group);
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
    return this.sessionStore.directoryOwnerFor(row);
  }
  directoryOwners(): ClientModel[] { return this.sessionStore.directoryOwners(); }
  workspaceName(profile: HubProfile): string { return this.sessionStore.workspaceName(profile); }
  workspaceStatus(profile: HubProfile): string { return this.sessionStore.workspaceStatus(profile); }
  groupName(row: ResourceRow): string { return this.sessionStore.groupName(row); }
  renameWorkspace(profile: HubProfile, name: string): Promise<void> {
    return this.connection.renameWorkspace(profile, name);
  }
  refreshDirectory(): Promise<void> { return this.sessionStore.refreshDirectory(); }
  private publishDirectory(): void { this.sessionStore.publishDirectory(); }
  private retireViews(id: string = ''): void {
    for (const key of this.views.keys()) {
      const view = this.views.get(key); if (!view || id && view.profile.id !== id) continue;
      view.retired = true; view.generation++; view.selectionGeneration++;
      view.background().catch((): void => {}); this.views.delete(key);
    }
    this.viewTasks.clear();
  }
  private vault: CredentialVault | undefined;
  private local: LocalStore;
  private readonly offlineOutbox: OfflineOutboxQueue;
  private readonly connection: ClientConnectionController;
  private readonly sessionStore: ClientSessionStore;
  private readonly resources: ClientResourceController;
  private readonly interactions: ClientInteractionController;
  private readonly messaging: ClientMessagingController;
  constructor(local: LocalStore = new LocalStore()) {
    this.local = local;
    this.offlineOutbox = new OfflineOutboxQueue(local);
    this.resources = new ClientResourceController(this, this.resourcesHost());
    this.interactions = new ClientInteractionController(this, this.interactionsHost());
    this.messaging = new ClientMessagingController(this, this.messagingHost());
    this.sessionStore = new ClientSessionStore(this, this.sessionStoreHost());
    this.connection = new ClientConnectionController(this, this.connectionHost(), this.sessionStore);
  }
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
  private restoreCleanup(): Promise<void> { return this.connection.restoreCleanup(); }
  retryCleanup(): Promise<void> { return this.connection.retryCleanup(); }
  private draftTimer: number = -1;
  registerBackgroundFlush(flusher: () => Promise<void>): void {
    this.connection.registerBackgroundFlush(flusher);
  }
  unregisterBackgroundFlush(flusher: () => Promise<void>): void {
    this.connection.unregisterBackgroundFlush(flusher);
  }
  private flushBackgroundCallbacks(): Promise<void> { return this.connection.flushBackgroundCallbacks(); }
  private foreground: boolean = true;
  private navPendingUpload: boolean = false;
  private feedTimer: number = -1;
  private directoryTask: Promise<void> | undefined;
  private reconnectTimer: number = -1;
  private reconnectPaused: boolean = false;
  private centerRecheckTimer: number = -1;
  private cancelPendingRoute: (() => void) | undefined;
  activeRouteUrl(): string { return this.connection.activeRouteUrl(); }
  isUsingViaRoute(): boolean { return this.connection.isUsingViaRoute(); }
  recheckPreferredRoute(): Promise<boolean> { return this.connection.recheckPreferredRoute(); }
  private stopReconnect(): void { this.connection.stopReconnect(); }
  private scheduleReconnect(): void { this.connection.scheduleReconnect(); }
  handleNetworkResilienceEvent(kind: string, online: boolean, shouldReconnect: boolean, shouldProbeDirect: boolean, bearer: NetBearerKind | '' = ''): void {
    this.connection.handleNetworkResilienceEvent(kind, online, shouldReconnect, shouldProbeDirect, bearer);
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
  private connectionFailure(error: Error): void { this.connection.connectionFailure(error); }
  private chatVisible: boolean = false;
  private chatVisibilityRevision: number = 0;
  private decisionsVisible: boolean = false;
  watchDecisions(visible: boolean): void { this.decisionsVisible = visible; if (visible && this.connected && this.isChat()) this.refreshDecisions().catch((): void => {}); }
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
    this.sessionStore.resetPlanAuthority();
    this.publishedPendingSignalsKey = '';
    this.resources.reset();
    this.pendingSignalsRev++;
  }
  private readInteractionSnapshot(): Promise<Record<string, Object>[]> {
    return this.interactions.readInteractionSnapshot();
  }
  briefWaitingSession(cardID: string): ResourceRow | undefined {
    return this.sessionStore.briefWaitingSession(cardID);
  }
  needsYouQuestionEvidence(): AssistantQuestionEvidenceRow[] {
    return this.sessionStore.needsYouQuestionEvidence();
  }
  phoneAgentBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.sessionStore.phoneAgentBadge(muted);
  }
  phonePersonaCardsBadge(): number { return this.sessionStore.phonePersonaCardsBadge(); }
  agentsNeedsYouTotal(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.sessionStore.agentsNeedsYouTotal(muted);
  }
  personaCardsTotal(): number { return this.sessionStore.personaCardsTotal(); }
  phoneNeedsYouBadge(muted: (row: ResourceRow, space: string) => boolean): number {
    return this.sessionStore.phoneNeedsYouBadge(muted);
  }
  private replacePendingDecisions(interactions: Record<string, Object>[], row: ResourceRow, target: string,
    generation: number, scope: string, sequence: number): void {
    this.interactions.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
  }
  async refreshDecisions(): Promise<void> { return this.interactions.refreshDecisions(); }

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

  // A fresh window model keeps the mock out of the paired client's profile list, vault and background services.
  private debugWindow: ClientModel | undefined;
  windowModel(): ClientModel { return this.debugWindow || this; }

  closeDebugMockHub(): void {
    const previous = this.debugWindow;
    if (!previous) return;
    this.debugWindow = undefined;
    previous.retired = true;
    previous.closePendingRoute();
    previous.repository?.close();
    previous.background().catch((): void => {}).finally((): Promise<void> => previous.local.close()).catch((): void => {});
    setClientLanguage(this.language);
  }

  connectDebugMockHub(context: common.UIAbilityContext, spec: DebugMockHubLaunch): ClientModel {
    const config = new EndpointConfig(spec.url, '', spec.token, '');
    config.debugLoopbackMock = true;
    // HubTransport checks the installed bundle and endpoint independently of Want parsing.
    const probe = new HubTransport(config);
    this.closeDebugMockHub();
    const model = new ClientModel(new LocalStore('mock-' + util.generateRandomUUID() + '.db', false));
    this.debugWindow = model;
    model.cancelPendingRoute = (): void => probe.close();
    model.detached = true;
    model.reconnectPaused = true;
    model.section = 0;
    model.appearance = spec.appearance ?? 0;
    model.language = spec.language || 'default';
    setClientLanguage(model.language);
    model.openDebugMockHub(context, probe, spec).catch((): void => {
      if (!model.retired) { model.error = 'failed'; model.ready = true; }
    });
    return model;
  }
  private openDebugMockHub(context: common.UIAbilityContext, probe: HubTransport, spec: DebugMockHubLaunch): Promise<void> {
    return this.connection.openDebugMockHub(context, probe, spec);
  }
  initialize(context: common.UIAbilityContext): Promise<void> {
    return this.connection.initialize(context);
  }
  scope(): string { return scopeKey({ groupId: this.profile.id, managerId: this.profile.manager }); }
  target(row: ResourceRow = this.selected): string { return JSON.stringify([this.scope(), row.kind, row.machine, row.id]); }
  repo(): HubRepository {
    if (!this.repository || !this.connected) throw new Error('offline');
    return this.repository;
  }
  connectionGeneration(): number { return this.generation; }
  appBuildNumber(): number { return this.connection.appBuildNumber(); }
  dismissHubCompatNotice(): void { this.connection.dismissHubCompatNotice(); }
  showHubCompatBanner(): boolean { return this.connection.showHubCompatBanner(); }
  recheckHubCompatibility(): Promise<void> { return this.connection.recheckHubCompatibility(); }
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
  ensureDeviceId(): Promise<string> { return this.connection.ensureDeviceId(); }
  verifiedServerVersion(feature: string): string { return this.connection.verifiedServerVersion(feature); }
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
    // Compare through the domain-independent item key so a journal record persisted under /todos
    // before the prefix upgrade blocks the equivalent /tasks or personal-module write afterwards
    // (#34278/#34745 H1). The active profile manager is the journal scope manager, so a redundant
    // ?manager=<self> is folded with a legacy no-query record while an explicit other-manager query
    // stays distinct.
    const scopeManager = (this.profile?.manager || '').trim();
    const canonical = mutationItemKey(path, scopeManager);
    return this.unresolvedWrites.some((record: MutationRecord): boolean =>
      mutationItemKey(record.path, scopeManager) === canonical);
  }
  private failure(error: Error): void { this.connection.failure(error); }
  private saveProfiles(): Promise<void> { return this.connection.saveProfiles(); }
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
  useEndpoint(config: EndpointConfig, name: string, admit?: () => boolean, route?: PairingSshRoute): Promise<void> {
    return this.connection.useEndpoint(config, name, admit, route);
  }
  selectProfile(profile: HubProfile, preserve: boolean = false, notification: boolean = false): Promise<void> {
    return this.connection.selectProfile(profile, preserve, notification);
  }
  private connectHubSocket(transport: HubTransport, hubId: string, owns: () => boolean,
    confirm: (() => boolean) | undefined, dialFailure: (cause: Error) => void): Promise<boolean> { return this.connection.connectHubSocket(transport, hubId, owns, confirm, dialFailure); }
  private closePendingRoute(): void { this.connection.closePendingRoute(); }
  private restoreSnapshot(generation: number, scope: string): Promise<void> {
    return this.sessionStore.restoreSnapshot(generation, scope);
  }
  listedManagers(): ResourceRow[] {
    return this.managers.filter((row: ResourceRow) => !!row.id && !Wire.bool(row.data(), 'hidden'));
  }
  managerCapabilitiesRoster(): HarmonyManagerCapabilitiesEntry[] {
    return this.sessionStore.managerCapabilitiesRoster();
  }
  managerSupportsCapabilitiesCatalog(managerId?: string): boolean {
    return this.sessionStore.managerSupportsCapabilitiesCatalog(managerId);
  }
  managerDisplayName(managerId?: string): string { return this.sessionStore.managerDisplayName(managerId); }
  refreshManagerRoster(): Promise<void> { return this.sessionStore.refreshManagerRoster(); }
  selectListedManager(id: string, sourceScope: string): Promise<void> {
    return this.connection.selectListedManager(id, sourceScope);
  }
  selectManager(id: string): Promise<void> { return this.connection.selectManager(id); }
  forgetProfile(id: string): Promise<void> { return this.connection.forgetProfile(id); }
  private event(payload: string): void { this.connection.event(payload); }
  private queueRefresh(background: boolean = false): void { this.sessionStore.queueRefresh(background); }
  refresh(directoryEvent: boolean = false): Promise<void> {
    return this.sessionStore.refresh(directoryEvent);
  }
  private refreshCurrent(directoryEvent: boolean = false): Promise<void> {
    return this.sessionStore.refreshCurrent(directoryEvent);
  }
  unreadQuietDisplayState(): UnreadQuietDisplayState { return this.sessionStore.unreadQuietDisplayState(); }
  hasSelectiveUnreadRules(): boolean { return this.sessionStore.hasSelectiveUnreadRules(); }
  isSelectiveOnlyUnread(): boolean { return this.sessionStore.isSelectiveOnlyUnread(); }
  hasAnyQuietUnreadActive(): boolean { return this.sessionStore.hasAnyQuietUnreadActive(); }
  hasAnyUnreadQuietSettingsSupported(): boolean {
    return this.sessionStore.hasAnyUnreadQuietSettingsSupported();
  }
  private persistAgentsDisplayCache(profileId: string): Promise<void> {
    return this.sessionStore.persistAgentsDisplayCache(profileId);
  }
  dismissAgentIntroducedUnreadHint(): void { this.sessionStore.dismissAgentIntroducedUnreadHint(); }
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
    void this.loadChat(this.selected).catch((error: Error): void => this.failure(error));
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
    const row = this.managers.find((item: ResourceRow): boolean => item.id === manager);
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
  refreshNavigation(repo: HubRepository, generation: number, scope: string): Promise<void> {
    return this.sessionStore.refreshNavigation(repo, generation, scope);
  }
  refreshTodayTokens(repo: HubRepository, generation: number, scope: string): Promise<void> {
    return this.sessionStore.refreshTodayTokens(repo, generation, scope);
  }
  refreshAgentsDisplay(repo: HubRepository, generation: number, scope: string): Promise<void> {
    return this.sessionStore.refreshAgentsDisplay(repo, generation, scope);
  }
  setUseHerdrTabName(enabled: boolean): Promise<boolean> {
    return this.sessionStore.setUseHerdrTabName(enabled);
  }
  setKeepSeenUnread(enabled: boolean): Promise<boolean> {
    return this.sessionStore.setKeepSeenUnread(enabled);
  }
  setHideAgentIntroducedUnread(enabled: boolean): Promise<boolean> {
    return this.sessionStore.setHideAgentIntroducedUnread(enabled);
  }
  setHideBackgroundUnread(enabled: boolean): Promise<boolean> {
    return this.sessionStore.setHideBackgroundUnread(enabled);
  }
  setHideRoutineTaskUnread(enabled: boolean): Promise<boolean> {
    return this.sessionStore.setHideRoutineTaskUnread(enabled);
  }
  setUnreadQuietOrigins(origins: string[]): Promise<boolean> {
    return this.sessionStore.setUnreadQuietOrigins(origins);
  }
  setUnreadQuietPrefixes(prefixes: string[]): Promise<boolean> {
    return this.sessionStore.setUnreadQuietPrefixes(prefixes);
  }
  setUnreadSettleHours(hours: number): Promise<boolean> {
    return this.sessionStore.setUnreadSettleHours(hours);
  }
  private hydrateSessionListAfterHello(generation: number, scope: string): Promise<void> {
    return this.sessionStore.hydrateSessionListAfterHello(generation, scope);
  }
  private loadBotmuxDisplayMode(): Promise<void> { return this.sessionStore.loadBotmuxDisplayMode(); }
  setBotmuxDisplayMode(mode: BotmuxDisplayMode): Promise<void> {
    return this.sessionStore.setBotmuxDisplayMode(mode);
  }
  setShowBotmux(enabled: boolean): Promise<boolean> { return this.sessionStore.setShowBotmux(enabled); }
  showsTurnChanges(): boolean { return this.sessionStore.showsTurnChanges(); }
  refreshTurnChangesSettings(repo: HubRepository, generation: number, scope: string): Promise<void> {
    return this.sessionStore.refreshTurnChangesSettings(repo, generation, scope);
  }
  setTurnChangesShown(enabled: boolean): Promise<boolean> {
    return this.sessionStore.setTurnChangesShown(enabled);
  }
  retryTurnChanges(): Promise<boolean> { return this.sessionStore.retryTurnChanges(); }
  conversationOrderScope(): string { return this.sessionStore.conversationOrderScope(); }
  acceptConversationOrder(assistant: Record<string, Object> | undefined, fullSnapshot: boolean = false): void {
    this.sessionStore.acceptConversationOrder(assistant, fullSnapshot);
  }
  moveConversation(shown: readonly string[], fromIndex: number, toIndex: number): Promise<boolean> {
    return this.sessionStore.moveConversation(shown, fromIndex, toIndex);
  }
  stepConversation(id: string, step: -1 | 1, shown: readonly string[]): Promise<boolean> {
    return this.sessionStore.stepConversation(id, step, shown);
  }
  resetConversationOrder(): Promise<string[] | undefined> {
    return this.sessionStore.resetConversationOrder();
  }
  saveConversationOrder(order: readonly string[]): Promise<boolean> {
    return this.sessionStore.saveConversationOrder(order);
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
        this.refreshAssistantSettings().catch((): void => {});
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
        this.refreshAssistantSettings().catch((): void => {});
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
        this.refreshAssistantSettings().catch((): void => {});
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
    return this.sessionStore.resolveAssistantManager(explicit);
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
  currentPlanAuthoritySeq(): number { return this.sessionStore.currentPlanAuthoritySeq(); }
  recordFeedPlans(
    conversation: string,
    planIndex: Record<string, Record<string, Object>>,
    managerId: string = '',
    observedSeq: number = -1
  ): void { this.sessionStore.recordFeedPlans(conversation, planIndex, managerId, observedSeq); }
  activePendingSignalsFor(row: ResourceRow): ActivePendingSignals {
    return this.sessionStore.activePendingSignalsFor(row);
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
    this.sideViews.forEach((view: ClientModel): void => {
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
        void this.refreshAssistantSettings().catch((): void => {});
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
      void this.refreshAssistantSettings().catch((): void => {});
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
    const missing = ids.filter((id: string): boolean => !!id && !known.includes(id));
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
  private refreshPhoneList(kind: string, repo: HubRepository, generation: number, scope: string, force: boolean): Promise<void> {
    return this.resources.refreshPhoneList(kind, repo, generation, scope, force);
  }
  async refreshTodosSnapshot(force: boolean = true): Promise<ResourceRow[]> {
    return this.resources.refreshTodosSnapshot(force);
  }
  async refreshInboxSnapshot(force: boolean = true): Promise<ResourceRow[]> {
    return this.resources.refreshInboxSnapshot(force);
  }
  phoneTodoBadge(): number { return this.sessionStore.phoneTodoBadge(); }
  openMain(): Promise<ResourceRow> { return this.sessionStore.openMain(); }
  eligibleLaunchComputers(): AssistantLaunchComputer[] {
    return this.sessionStore.eligibleLaunchComputers();
  }
  isNewConversation(): boolean {
    return this.newConversationSelection === this.selectionGeneration && !this.messages.length && this.selected.id !== this.mainId;
  }
  async newConversation(machineId: string = '', wanted?: () => boolean): Promise<ResourceRow> {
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
    if (wanted && !wanted()) return row;
    await this.select(row, true, wanted);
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
  fetchAssistantLeaders(): Promise<AssistantLeaderInfo[]> {
    return this.sessionStore.fetchAssistantLeaders();
  }
  switchConversationsBatch(options: ConversationSwitchesRequestOptions): Promise<ConversationSwitchReport | undefined> {
    return this.sessionStore.switchConversationsBatch(options);
  }
  openNotification(target: Record<string, Object>): Promise<void> {
    return this.connection.openNotification(target);
  }
  mergeArchivedSearchRow(entry: RuntimeSessionSearchItem): ResourceRow {
    return this.sessionStore.mergeArchivedSearchRow(entry);
  }
  resolveSessionByIds(machine: string, session: string, allowPrefix: boolean = false): Promise<ResourceRow | undefined> {
    return this.sessionStore.resolveSessionByIds(machine, session, allowPrefix);
  }

  questionReadsFor(row: ResourceRow = this.selected): QuestionReadsSnapshot {
    return this.interactions.questionReadsFor(row);
  }

  async loadQuestionReads(row: ResourceRow = this.selected): Promise<void> { return this.interactions.loadQuestionReads(row); }

  async markQuestionAnswersRead(keys: readonly string[], row: ResourceRow = this.selected): Promise<void> {
    return this.interactions.markQuestionAnswersRead(keys, row);
  }
  private flushNotification(): Promise<void> { return this.connection.flushNotification(); }
  private cancelDraftTimer(): void { if (this.draftTimer !== -1) clearTimeout(this.draftTimer); this.draftTimer = -1; }
  sendFeedbackPhase(): string { return this.messaging.sendFeedbackPhase(); }
  isSendingMessage(id: string): boolean { return this.messaging.isSendingMessage(id); }
  sendFeedbackWorkHeader(): boolean { return this.messaging.sendFeedbackWorkHeader(); }
  sendFeedbackStartedAt(): number { return this.messaging.sendFeedbackStartedAt(); }
  private feedbackChanged(): void { this.messaging.feedbackChanged(); }
  private updateSendFeedbackSessions(rows: ResourceRow[]): void { this.messaging.updateSendFeedbackSessions(rows); }
  private endSendFeedback(scope: string, target: string, attempt: ChatSendFeedback): Promise<void> {
    return this.messaging.endSendFeedback(scope, target, attempt);
  }
  private clearPendingSeen(key?: string): void { this.sessionStore.clearPendingSeen(key); }
  markSessionSeenOnOpen(row: ResourceRow): void { this.sessionStore.markSessionSeenOnOpen(row); }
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
      await this.restoreOutbox(generation, scope);
      await this.loadOfflineQueueForCurrentChat(generation, scope, this.target());
    } finally { if (this.owns(generation, scope) && selection === this.selectionGeneration) this.draftLoading = false; }
    if (!this.owns(generation, scope) || selection !== this.selectionGeneration) return;
    this.messaging.flushDeferredWithdrawnRestore();
    if (admit && !admit()) return;
    const shareSave = this.applyPendingShareDraft();
    if (shareSave) {
      await shareSave;
      if (!this.owns(generation, scope) || selection !== this.selectionGeneration || (admit && !admit())) return;
    } else if (continuationApplied) {
      await this.persistDraft().catch((): void => {});
    }
    if (opened) { await opened; return; }
    this.chatVisible = this.isChat() && openConversation;
    if (this.chatVisible && row.kind === 'session') this.markSessionSeenOnOpen(row);
    this.feedbackChanged();
    if (this.chatVisible) { void this.acknowledgeVisibleSession(row); await this.loadChat(row); }
    else if (this.isChat()) await this.restoreCachedTranscript(row);
    // Dedicated resource workspaces own their reads and endpoint-specific loading/error state.
  }
  updateDraft(text: string): void { this.messaging.updateDraft(text); }
  async persistDraft(): Promise<void> { return this.messaging.persistDraft(); }
  async restoreLocalDelivery(): Promise<void> { return this.messaging.restoreLocalDelivery(); }
  private restoreOutbox(generation: number, scope: string): Promise<void> {
    return this.messaging.restoreOutbox(generation, scope);
  }
  private syncOutboxState(): void { this.messaging.syncOutboxState(); }
  private sessionRow(row: ResourceRow = this.selected): ResourceRow {
    return this.sessionStore.sessionRow(row);
  }
  private inputMachine(id: string): ResourceRow | undefined { return this.sessionStore.inputMachine(id); }
  private inputMachineOnline(machine: ResourceRow): boolean {
    return this.sessionStore.inputMachineOnline(machine);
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
    this.echoedMessages.forEach((id: string): void => {
      const lower = id.trim().toLowerCase();
      if (lower) out.add(lower);
    });
    return out;
  }
  private preserveWithdrawnQueuedSummaries(previous: readonly ResourceRow[], incoming: readonly ResourceRow[]): ResourceRow[] {
    return this.sessionStore.preserveWithdrawnQueuedSummaries(previous, incoming);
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
    this.sessionStore.settleWithdrawnQueuedForSessions(rows);
  }

  private publishMessages(): void {
    const withdrawnQueued = this.activeWithdrawnQueuedIds();
    const echoedLower = this.echoedMessageIdsLower();
    const held = this.heldMessages().filter((item: HeldAgentMessage): boolean => {
      const lower = item.id.trim().toLowerCase();
      return !this.echoedMessages.has(item.id) && !echoedLower.has(lower) && !withdrawnQueued.has(lower);
    });
    const heldIds = new Set(held.map((item: HeldAgentMessage): string => item.id));
    const heldBubbles = held.map((item: HeldAgentMessage): ChatMessage => {
      const message = new ChatMessage('held:' + item.id, 'user', '');
      message.held = item; message.at = Date.parse(item.at) || 0; message.localImageCount = item.images;
      message.ownerTarget = this.target();
      this.applyOutboxUserTags(message, item.text, false);
      return message;
    });
    const messages = this.localMessages.filter((entry: ChatOutboxEntry): boolean => {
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
      const visibleCall = this.renderedMessages.some((message: ChatMessage): boolean => message.work?.latestExchange === true &&
        message.work.running && message.work.unresolvedToolCount > 0);
      hideEmptyWork = true;
      if (!waiting && !visibleCall) {
        if (stream.liveCompacting) pulse = tr('work_live_compacting');
        else if (!stream.liveThinking && Wire.text(data, 'agent') !== 'codex' &&
          !(tailWork?.agent === 'claude' && tailWork.sectionTitle)) pulse = tr('work_live_active');
      }
    }
    const rawDisplay = this.renderedMessages.filter((message: ChatMessage): boolean => !hideEmptyWork || !message.work || message.work.inspectionSteps.length > 0);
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
    if ((summary || retryCount) && last?.work?.latestExchange && (phase || phaseBetweenCalls || (latestCall && last.work.inspectionSteps.some((step: WorkInspectionStep): boolean =>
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
    let language = this.language;
    if (language === 'default') {
      try { language = i18n.System.getSystemLanguage(); } catch (_) { language = ''; }
    }
    return dictationLocale(dictationPreference.choice, dictationTexts(this.draft, this.revisionItems), dictationPreference.last, language);
  }
  rememberDictationLocale(locale: string): void { dictationPreference.remember(locale); }
  prepareHubDictationSocketFactory(): () => HubDictationSocket | undefined {
    return this.messaging.prepareHubDictationSocketFactory();
  }
  openHubDictationSocket(): HubDictationSocket | undefined { return this.messaging.openHubDictationSocket(); }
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
      this.echoedMessages = new Set(items.filter((item: TranscriptItem): boolean => item.role === 'user').map((item: TranscriptItem): string => Wire.text(Wire.record(item as Object), 'client_msg_id')).filter((id: string): boolean => !!id));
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
    const heldIds = new Set(this.heldMessages().map((item: HeldAgentMessage): string => item.id)), scope = this.scope(), generation = this.generation, target = this.target();
    const repo = this.repository;
    const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.repository === repo;
    const matched = this.localMessages.filter((entry: ChatOutboxEntry): boolean => entry.target === target && (this.echoedMessages.has(entry.id) || heldIds.has(entry.id)));
    this.publishMessages();
    if (matched.length) {
      Promise.all(matched.map((entry: ChatOutboxEntry): Promise<void> => this.completeLocalDelivery(entry, scope, repo, generation))).then(async (): Promise<void> => {
        if (!current()) return;
        await new ChatDraftStore(this.local).discardEchoed(scope, matched.map((entry: ChatOutboxEntry): string => entry.id));
        if (current()) { this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry): boolean => !matched.some((done: ChatOutboxEntry): boolean => done.id === entry.id)); this.syncOutboxState(); this.publishMessages(); }
      }).catch((): void => { if (current()) this.error = 'cache_unavailable'; });
    }
  }
  canCheckLocalMessage(id: string): boolean { return this.messaging.canCheckLocalMessage(id); }
  canRestoreMessage(id: string): boolean { return this.messaging.canRestoreMessage(id); }
  async restoreMessageDraft(id: string): Promise<void> { return this.messaging.restoreMessageDraft(id); }
  private completeLocalDelivery(entry: ChatOutboxEntry, scope: string, repository: HubRepository | undefined = this.repository,
    generation: number = this.generation): Promise<void> {
    return this.messaging.completeLocalDelivery(entry, scope, repository, generation);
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
  refreshSessionDetail(row: ResourceRow = this.selected): Promise<boolean> {
    return this.sessionStore.refreshSessionDetail(row);
  }
  private acknowledgeVisibleSession(row: ResourceRow): Promise<void> {
    return this.sessionStore.acknowledgeVisibleSession(row);
  }

  private sliceLiveEngineStretch(items: readonly TranscriptItem[], historyLegs: Record<string, Object>[], liveSid: string): readonly TranscriptItem[] {
    if (!historyLegs.some((leg: Record<string, Object>): boolean => Wire.text(leg, 'session_id') === liveSid)) return items;
    const lastUntil = Wire.text(historyLegs[historyLegs.length - 1], 'until');
    const afterMs = Date.parse(lastUntil);
    const hasAfter = Number.isFinite(afterMs);
    let currentTs: number | undefined = items.map((i: TranscriptItem): number | undefined => {
      const parsed = typeof i['ts'] === 'string' ? Date.parse(i['ts'] as string) : NaN;
      return Number.isFinite(parsed) ? parsed : undefined;
    }).find((v: number | undefined): boolean => v !== undefined);
    return items.filter((i: TranscriptItem): boolean => {
      const parsed = typeof i['ts'] === 'string' ? Date.parse(i['ts'] as string) : NaN;
      if (Number.isFinite(parsed)) currentTs = parsed;
      return currentTs !== undefined && (!hasAfter || currentTs > afterMs);
    });
  }
  sessionFamily(row: ResourceRow): SessionRelations { return this.sessionStore.sessionFamily(row); }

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
    const visibility = this.chatVisibilityRevision, repository = this.repository;
    const ownsChat = (): boolean => this.owns(generation, scope) && this.repository === repository && this.target() === target;
    const current = (): boolean => ownsChat() && this.chatVisibilityRevision === visibility;
    void this.loadQuestionReads(row);
    // A restored archive route may open before the history list has been visited.
    if (Wire.bool(row.data(), 'archived') && this.features.includes('agent_session_archives') && !this.archives.has(row.machine)) {
      void this.archives.read((path: string): Promise<Record<string, Object>> => this.repo().call(path), this.profile.id, this.profile.manager, row.machine, current)
        .catch((error: Error): void => { if (current()) this.failure(error); });
    }
    if (!current()) return;
    const sequence = ++this.decisionRefreshSequence;
    const snapshot = this.readInteractionSnapshot(), revision = this.attentionReadRevision;
    const decisions = snapshot.then((interactions: Record<string,Object>[]): void => {
      if (current() && revision === this.attentionReadRevision) this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
    }).catch((error: Error): void => { if (current() && revision === this.attentionReadRevision && sequence === this.decisionRefreshSequence) this.failure(error); });
    // The original owner captures the repository and generation, not just the chat key.
    if (!this.transcript || this.transcriptKey !== target || !this.transcriptOwner?.()) {
      this.closeTranscript(); this.transcriptKey = target;
      const initialBackgroundFold = this.backgroundFoldEnabled();
      // The new transcript is built with this hint, so it is the baseline for change detection.
      this.backgroundFoldApplied = initialBackgroundFold;
      chatTrace.noteStoreMade(target, 0, 0);
      this.transcriptOwner = ownsChat;
      const active = (): boolean => this.transcriptOwner === ownsChat && ownsChat();
      this.transcript = new TranscriptModel(row, this.repo(), this.local, target, (items: readonly TranscriptItem[], hasMore: boolean, historyReady: boolean): void => {
        if (!active()) return;
        this.hasMoreMessages = hasMore; this.transcriptHistoryReady = historyReady; this.publishTranscript(items, this.turnWorking(), !hasMore, true);
        if (historyReady) void this.acknowledgeVisibleSession(row);
      }, (error: Error): void => {
        if (!active()) return;
        const isAuthOrConnection = error instanceof HttpFailure && (
          error.status === 401 ||
          error.status === 403 ||
          error.code === 'cloudflare_access_required' ||
          error.code === 'cloudflare_access_rejected'
        );
        if (isAuthOrConnection || !this.itemsPageError) this.failure(error);
      },
      (text: string): void => {
        if (!active()) return;
        const prevText = this.liveTranscriptText;
        this.liveTranscriptText = text;
        const turnReset = this.pendingStreamTurnReset;
        this.pendingStreamTurnReset = false;
        this.liveStreamOwnerSeq = resolveStreamOwnerSeq(this.liveStreamOwnerSeq, this.latestEchoedUserSeq(), prevText, text, turnReset);
        this.publishMessages();
      }, (): void => {
        if (!active()) return;
        this.renderedMessages = this.projectMessages(this.revisionItems, this.turnWorking());
        this.publishMessages();
      }, true, {
        backgroundFold: initialBackgroundFold,
        onLoadState: (state: TranscriptLoadState): void => {
          if (active()) this.applyTranscriptLoadState(state);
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
      : (items.some((it: TranscriptItem): boolean => (it as Object as Record<string, Object>)['withdrawn'] === true)
        ? items.filter((it: TranscriptItem): boolean => (it as Object as Record<string, Object>)['withdrawn'] !== true)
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
      historical ? undefined : this.exchangeProjection, collaborationRoles, replySources).map((row: TranscriptDisplayRow, index: number, rows: TranscriptDisplayRow[]): ChatMessage => {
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
            ? (bmRec['mentions'] as Object[]).filter((v: Object): boolean => typeof v === 'string').map((v: Object): string => (v as string).trim()).filter((v: string): boolean => v.length > 0)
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
    messages.forEach((message: ChatMessage): void => {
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
    this.transcriptOwner = undefined;
    const closing = this.transcript ? Promise.resolve(this.transcript.close()).catch((): void => {}) : Promise.resolve();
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
    return this.loadChat(row).catch((error: Error): void => { if (current()) this.failure(error); })
      .finally((): void => { if (current()) this.chatHistoryLoading = false; });
  }
  hideConversation(releaseTools: boolean = true): void { this.chatVisible = false; this.feedbackChanged(); this.chatHistoryLoading = false; this.chatVisibilityRevision++; this.closeTranscript(); this.clearPendingDecisions(); if (releaseTools) this.releaseTerminal(); this.persistDraft().catch((): void => { this.error = 'failed'; }); }
  decisionSourceMessage(toolUseId: string): string {
    return this.transcriptKey === this.target() ? this.transcript?.decisionSource(toolUseId) || '' : '';
  }
  holdHistoryRendering(): (() => void) | undefined {
    const stream = this.transcript;
    if (!stream) return undefined;
    const release = stream.holdHistoryRendering(), generation = this.generation, scope = this.scope();
    return (): void => {
      release();
      if (this.sessionStore.heldRefresh && !this.transcript?.readingHistory && this.owns(generation, scope)) {
        this.sessionStore.heldRefresh = false; this.queueRefresh(true);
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
    const partial = this.revisionItems.find((item: TranscriptItem): boolean => item.id === message.itemId);
    const admitted = (): boolean => !!repo && this.repository === repo && !!owner && owner === this.transcript && (owner.historyKey || '') === history &&
      (message.role === 'user' || (!!message.supervisionActivity && this.chatCollaborationRolesEnabled())) &&
      message.ownerTarget === target && this.target() === target && !!message.itemId &&
      this.revisionItems.some((item: TranscriptItem): boolean => item.id === message.itemId && item.role === 'user' && item.kind === 'text' && this.itemTime(item) === message.at && item.seq === partial?.seq && item.text === partial?.text);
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
      current = this.renderedMessages.find((m: ChatMessage): boolean => m.itemId === reply.itemId && !!m.processIds);
    }
    if (!valid() || !current?.processIds) return;
    const ids = new Set(current.processIds);
    for (const m of this.renderedMessages) {
      if (!valid()) return;
      if (ids.has(m.id) && m.work?.inspectionSteps.some((step: WorkInspectionStep): boolean => step.kind === 'fold')) await this.expandWork(m);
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
  sentForwards(message:ChatMessage):Record<string,Object>[] {
    if(message.ownerTarget!==this.target() || message.role!=='user' || !message.source)return [];
    const original=this.revisionItems.find((item:TranscriptItem): boolean => item.id===(message.itemId||message.id));
    return original?.text?forwardPrefix(original.text).entries.filter((r:Record<string,Object>): boolean => Wire.text(r,'kind')==='forward'):[];
  }
  sentDirectionReferences(message: ChatMessage): Record<string, Object>[] {
    if (message.ownerTarget !== this.target() || message.role !== 'user' || !message.source) return [];
    const item = this.revisionItems.find((v: TranscriptItem): boolean => v.id === (message.itemId || message.id));
    if (!item?.text?.includes('direction_id=')) return [];
    return forwardPrefix(item.text).entries.filter((ref: Record<string, Object>): boolean =>
      Wire.text(ref, 'kind') === 'context' && !!Wire.text(ref, 'direction_id'));
  }
  sentOtherSourceTitle(message:ChatMessage):string {
    if (!this.sentForwards(message).length && !this.sentDirectionReferences(message).length) return message.source;
    const item=this.revisionItems.find((v:TranscriptItem): boolean => v.id===(message.itemId || message.id));
    return item?.text ? forwardPrefix(item.text).entries.filter((r:Record<string,Object>): boolean =>
      Wire.text(r,'kind')!=='forward' && !(Wire.text(r, 'kind') === 'context' && Wire.text(r, 'direction_id')))
      .map((r:Record<string,Object>): string => Wire.text(r,'title')).filter((v:string): boolean => !!v).join(' · ') : message.source;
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
    return rows.find((row: ResourceRow): boolean => row.kind === (conversation ? 'conversation' : 'session') &&
      row.machine === machine && (row.session || row.id) === session && this.canReadMention(row));
  }
  forwardedOrigin(ref:Record<string,Object>):ResourceRow|undefined {
    const link=forwardOrigin(ref);if(!link)return undefined;
    const dir=this.forwardDirectory();
    return dir.conversations.concat(dir.sessions).find((r: ResourceRow): boolean => (!r.group||r.group===this.profile.id) &&
      r.machine===link.machine && (r.session||r.id)===link.session && this.capabilities(r).canRead);
  }
  sentForwardGroups(message:ChatMessage):Record<string,Object>[][] {
    if(message.ownerTarget!==this.target() || message.role!=='user' || !message.source)return [];
    const original=this.revisionItems.find((item:TranscriptItem): boolean => item.id===(message.itemId||message.id));
    return original?.text?forwardGroups(forwardPrefix(original.text).entries):[];
  }
  forwardDraftGroups():Record<string,Object>[][] {return forwardGroups(this.draftContexts(this.sourceContext));}
  hasForwardContext():boolean { return this.sourceContext.includes('"forward"') && draftForwardRows(this.sourceContext).length>0; }
  forwardContexts():Record<string,Object>[] { return draftForwardRows(this.sourceContext); }
  hasSendableContext():boolean {
    if (!this.sourceContext) return false;
    try {
      return this.draftContexts(this.sourceContext).some((ref:Record<string,Object>): boolean =>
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
    const current=endpoints.conversations.concat(endpoints.sessions).find((r: ResourceRow): boolean => r.kind===row.kind && r.id===row.id &&
      r.machine===row.machine && (!r.group || r.group===this.profile.id) && (!r.manager || !row.manager || r.manager===row.manager));
    if(!current)return false;
    const d=current.data(), effective=this.capabilities(current), caps=Wire.object(d,'capabilities');
    if(Wire.bool(d,'deleted') || Wire.has(d,'capabilities') && !Wire.bool(caps,'send'))return false;
    if (!effective.canSend || Wire.bool(d,'archived') || Wire.bool(d,'health') || Wire.bool(d,'is_health') ||
        Wire.text(d,'space')==='health' || Wire.text(d,'purpose')==='health' || Wire.text(d,'kind')==='health') return false;
    if (!allowSelected && this.selected.machine===row.machine && (this.selected.session||this.selected.id)===(row.session||row.id)) return false;
    if (row.kind==='conversation' || Wire.bool(d,'assistant')) return true;
    const machine=endpoints.machines.find((m:ResourceRow): boolean => m.id===row.machine && (!m.group || m.group===this.profile.id));
    return !!machine && Wire.bool(machine.data(),'online') && (ended || current.state.toLowerCase()!=='offline');
  }
  async receiveForward(target:ResourceRow,refs:Record<string,Object>[],images:DraftForwardImage[],transfer:string,admit:()=>boolean,allowSelected:boolean=false):Promise<(() => Promise<boolean>) | undefined> {
    const generation=this.connectionGeneration(),scope=this.scope();
    const key=JSON.stringify([scopeKey({groupId:this.profile.id,managerId:target.manager || this.profile.manager}),target.kind,target.machine,target.id]);
    const current=():boolean=>admit() && this.owns(generation,scope) && this.canForwardTo(target,true,allowSelected);
    if(!current()) throw new Error('request_updated');
    const root=this.directoryParent || this, viewers:ClientModel[]=[root,...Array.from(root.views.values())];
    const active=viewers.filter((v: ClientModel): boolean => !!v.selected.id && v.target()===key && !v.draftLoading && !v.retired);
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
    // A detached first send bypasses the outbox. Remove only this transfer on success, preserving unrelated draft text or forwards.
    return async (): Promise<boolean> => {
      const updated = await store.removeForwardTransfer(key, transfer);
      let pruned = !!updated;
      const live: ClientModel[] = [root, ...Array.from(root.views.values())];
      for (const v of live) {
        if (v.target() !== key || v.retired || v.draftLoading) continue;
        const currentRefs = v.draftContexts(v.sourceContext);
        const remaining = currentRefs.filter((ref: Record<string, Object>): boolean =>
          Wire.text(ref, 'local_transfer') !== transfer);
        if (remaining.length === currentRefs.length) continue;
        pruned = true;
        v.sourceContext = remaining.length ? JSON.stringify(Wire.payload(['contexts'], [remaining])) : '';
        if (updated && v.draftRevision === transfer) v.draftRevision = updated.revision;
      }
      return pruned;
    };
  }
  async removeForward(item:string,url:string):Promise<void> {
    const before=this.sourceContext,key=this.target(),old=this.draftRevision;
    const refs=this.draftContexts(before);const index=refs.findIndex((v:Record<string,Object>): boolean => Wire.text(v,'kind')==='forward' && Wire.text(v,'msg')===item && Wire.text(v,'url')===url);
    if(index<0)return;refs.splice(index,1);this.sourceContext=refs.length?JSON.stringify(Wire.payload(['contexts'],[refs])):'';this.draftRevision=util.generateRandomUUID();
    const current=this.draftRevision;
    try { await this.persistDraft();await new ChatDraftStore(this.local).discardForwardMedia(key,before,this.sourceContext); }
    catch (_) { if(this.target()===key && this.draftRevision===current){this.sourceContext=before;this.draftRevision=old;this.error='cache_unavailable';} }
  }
  private notifyMessageStaged(onStaged?: () => void): void { this.messaging.notifyMessageStaged(onStaged); }
  async send(admit?: () => boolean, choiceText?: string, onStaged?: () => void): Promise<boolean> {
    if (admit && !admit()) return false;
    const fromDraft = choiceText === undefined, text = choiceText ?? this.draft;
    if (utf8Bytes(text) > 100000) { this.error = 'chat_attachment_text_too_large'; return false; }
    if (this.draftLoading || this.decisionBlocksMessage() || !this.canSend() || (!text.trim() && !this.hasSendableContext()) || ['pending', 'unknown'].includes(this.operationState)) return false;
    const prepared = fromDraft ? this.prepareMessageText(text) : text;
    if (utf8Bytes(prepared) > 100000) { this.error = 'chat_attachment_request_too_large'; return false; }
    if (this.demo && this.demoRepository) {
      const generation = this.generation, scope = this.scope(), target = this.target(), repo = this.demoRepository;
      const current = (): boolean => this.owns(generation, scope) && this.target() === target && this.demoRepository === repo;
      try {
        const cur = this.sessionRow(this.selected);
        const isAsst = this.selected.kind === 'conversation' || Wire.bool(cur.data(), 'assistant');
        const applySwitch = !isAsst && (!!Wire.text(Wire.object(cur.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(this.selected.data(), 'pending_switch'), 'launcher'));
        this.demoRepository.sendLocal(this.selected, prepared, applySwitch);
        this.notifyMessageStaged(onStaged);
        if (!current()) return true;
        if (fromDraft) { this.sourceContext = ''; this.updateDraft(''); }
        await this.refresh();
        if (current()) await this.loadChat(this.selected);
        return true;
      } catch (error) { if (current()) this.failure(error as Error); return false; }
    }
    return this.dispatchMessage(this.repo(), this.selected, prepared, [], this.generation, this.scope(), this.target(),
      fromDraft ? text : undefined, fromDraft ? this.sourceContext : '', '', admit, '', onStaged);
  }
  async sendPrepared(prepared: PreparedAttachmentSend, draft: string, context: string, admit?: () => boolean, onStaged?: () => void): Promise<boolean> {
    if (admit && !admit() || !prepared.repository || this.draftLoading || !this.canSend() || ['pending', 'unknown'].includes(this.operationState) ||
      !this.owns(prepared.generation, prepared.scope) || this.target() !== prepared.modelTarget || this.repository !== prepared.repository ||
      this.target(prepared.row) !== prepared.modelTarget || (!prepared.text.trim() && !prepared.images.length)) return false;
    if (this.draft !== draft || this.sourceContext !== context) { this.error = 'chat_attachment_selection_changed'; return false; }
    let snapshot: string;
    try { snapshot = JSON.stringify(prepared.snapshot); }
    catch (_) { this.error = 'chat_attachment_selection_changed'; return false; }
    return this.dispatchMessage(prepared.repository, prepared.row, prepared.text, prepared.images, prepared.generation,
      prepared.scope, prepared.modelTarget, draft, context, snapshot, admit, '', onStaged);
  }
  private dispatchMessage(repo: HubRepository, row: ResourceRow, text: string, images: Object[], generation: number, scope: string, target: string, draft: string | undefined, context: string, attachmentSnapshot: string = '', admit?: () => boolean, presetId: string = '', onStaged?: () => void): Promise<boolean> {
    return this.messaging.dispatchMessage(repo, row, text, images, generation, scope, target, draft, context, attachmentSnapshot, admit, presetId, onStaged);
  }
  async useMessageContext(message: ChatMessage): Promise<void> {
    if (!message.text || message.ownerTarget !== this.target() ||
      (!message.historical && !this.messages.some((item: ChatMessage): boolean => item.id === message.id && item.text === message.text))) return;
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
      (!message.historical && !this.messages.some((item:ChatMessage): boolean => item.id===message.id && item.text===message.text))) return false;
    const text=selection===undefined ? message.text : selection.trim();
    if (!text || selection!==undefined && !this.matchesMessageSelection(message.text,message.role==='user',text)) return false;
    const previous=this.sourceContext,previousRevision=this.draftRevision,refs=this.draftContexts(previous);
    const id=message.itemId || message.id,part=selection===undefined ? '' : 'selection';
    if (id && refs.some((ref:Record<string,Object>): boolean => Wire.text(ref,'kind')==='quote' && Wire.text(ref,'msg')===id &&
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
    return this.resources.createTodoFromText(rawText, sourceTitle, dueDate, dueAt, location, locationPrefix);
  }

  async applyWidgetTodoToggle(todoId: string, done: boolean, manager: string = ''): Promise<WidgetTodoToggleResult> {
    return this.resources.applyWidgetTodoToggle(todoId, done, manager);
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
        'POST', {}, util.generateRandomUUID(), (): boolean => this.owns(generation, scope) && this.repository === repo);
      next = Wire.text(resp, 'session_id').trim() || sid;
    } catch (error) {
      if (this.owns(generation, scope) && this.repository === repo) this.failure(error as Error);
      return false;
    }
    if (!this.owns(generation, scope) || this.repository !== repo) return false;
    await this.refresh().catch((): void => {});
    if (next !== sid && this.owns(generation, scope) && (this.selected.session || this.selected.id) === sid) {
      const created = this.sessions.find((item: ResourceRow): boolean => item.machine === mid && (item.session || item.id) === next);
      if (created) await this.select(created);
    }
    return true;
  }
  async sendOwnerApprovalPhrase(decision: Decision, admit?: () => boolean, ackHardBlocks: boolean = false): Promise<boolean> {
    return this.interactions.sendOwnerApprovalPhrase(decision, admit, ackHardBlocks);
  }

  /** Asks about an assistant-owned approval without answering it (`POST /api/v1/interactions/{id}/clarify`,
   *  `can_clarify`). `clientMsgId` stays the same for a retry of the same words. Throws when it was not delivered. */
  async askAboutApproval(decision: Decision, text: string, clientMsgId: string): Promise<void> {
    return this.interactions.askAboutApproval(decision, text, clientMsgId);
  }
  async answer(option: string, values: Record<string, Object>, expected?: Decision, admit?: () => boolean, fromCard: boolean = false): Promise<void> {
    return this.interactions.answer(option, values, expected, admit, fromCard);
  }
  async listResources(kind: string): Promise<void> { return this.resources.listResources(kind); }
  async saveResource(row: ResourceRow, title: string, content: string, done?: boolean): Promise<boolean> {
    return this.resources.saveResource(row, title, content, done);
  }
  async deleteResource(row: ResourceRow): Promise<boolean> { return this.resources.deleteResource(row); }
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
    if (contexts.some((item: Record<string, Object>): boolean => Wire.text(item, 'id') === row.id && Wire.text(item, 'kind') === row.kind && Wire.text(item, 'manager') === row.manager && (row.kind !== 'knowledge' || Wire.text(item, 'entry_kind') === row.path))) return true;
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
    if (!contexts.some((item: Record<string, Object>): boolean => Wire.text(item, 'id') === row.id && Wire.text(item, 'kind') === row.kind)) contexts.push(ref);
    this.sourceContext = JSON.stringify(Wire.payload(['contexts'], [contexts])); this.draftRevision = util.generateRandomUUID();
    await this.persistDraft();
    if (!this.owns(generation, scope) || this.selected.key() !== target.key()) throw new Error('request_updated'); return target;
  }
  pair(pairing: Pairing, target: PairingTarget, admit?: () => boolean): Promise<void> {
    return this.connection.pair(pairing, target, admit);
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
    const found = this.sessions.find((item: ResourceRow): boolean => item.machine === row.machine && (item.session || item.id) === sid);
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
    const machine = this.machines.find((item: ResourceRow): boolean => item.id === row.machine && item.manager === this.profile.manager);
    if (!machine) throw new Error('offline');
    return this.createAgent(prompt,machine,Wire.text(plan,'cwd'),'codex',Wire.text(Wire.object(row.data(),'todo'),'id'),current,'codex');
  }

  canAttach(): boolean { return this.connected && this.capabilities().canAttach; }
  async attach(admit?: () => boolean): Promise<void> {
    if (!this.canAttach()) return; const generation = this.generation, scope = this.scope(), row = this.selected;
    const current = (): boolean => this.owns(generation, scope) && this.target(row) === this.target() && this.canAttach() && (!admit || admit());
    try { await this.repo().call('/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/attach', 'POST', {}, '', current);
      await this.refresh(); if (this.owns(generation, scope) && this.target(row) === this.target()) { const updated = this.sessions.find((item: ResourceRow): boolean => item.key() === row.key()); if (updated) await this.select(updated); }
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
      const created = (isAssistant ? this.conversations : this.sessions).find((item: ResourceRow): boolean =>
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
    return pool.find((item: ResourceRow): boolean =>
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
    const promoted = (isAssistant ? this.conversations : this.sessions).find((item: ResourceRow): boolean =>
      (item.session || item.id) === sid && (!mid || !item.machine || item.machine === mid)
    );
    if (promoted) return promoted;
    const copy = sideRow.copy();
    const nextData = copy.data();
    const cleanedData: Record<string, Object> = {};
    Object.keys(nextData).forEach((k: string): void => {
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
    const active: ClientModel[] = viewers.filter((viewer: ClientModel): boolean =>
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
    if (this.sessions.some((item: ResourceRow): boolean => item.machine === row.machine && (item.session || item.id) === sid)) return row;
    return this.sessions.find((item: ResourceRow): boolean =>
      item.machine === row.machine &&
      Wire.rows(item.data(), 'engine_history').some((leg: Record<string, Object>): boolean => Wire.text(leg, 'session_id') === sid)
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
  private matchingHeldInstruction(expected: HeldAgentMessage, row: ResourceRow): HeldAgentMessage | undefined {
    return this.sessionStore.matchingHeldInstruction(expected, row);
  }
  private removeHeldMessage(row: ResourceRow, id: string): boolean {
    return this.sessionStore.removeHeldMessage(row, id);
  }
  private cachedHeldAction(receipt: HeldActionReceipt): Record<string, Object> {
    return this.sessionStore.cachedHeldAction(receipt);
  }
  canActOnHeld(message: ChatMessage, retry: boolean): boolean {
    if (!this.offersHeldAction(message, retry) || !message.held) return false;
    const path = this.heldActionPath(message.held.id, message.held);
    return !(retry && this.heldRetryPending(message)) && !this.heldActions.includes(JSON.stringify([message.ownerTarget, message.id])) &&
      !this.operationBlocked(path) && !this.operationBlocked(path + '/retry');
  }
  heldRetryPending(message: ChatMessage): boolean {
    return this.heldOwner().heldReceipts.some((receipt: HeldActionReceipt): boolean => !receipt.deleted && receipt.target === message.ownerTarget &&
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
        owner.heldReceipts = owner.heldReceipts.filter((old: HeldActionReceipt): boolean => old.target !== receipt.target || old.expected.id !== id).concat([receipt]);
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
      this.heldActions = this.heldActions.filter((item: string): boolean => item !== key);
      if (this.owns(generation, scope) && this.repository === repo) this.queueRefresh();
    }
  }
  canApprove(): boolean { return this.connected && this.capabilities().canApprove && this.decisionsReady(); }
  canApproveSession(row: ResourceRow): boolean {
    const session=this.sessions.find((item: ResourceRow): boolean => item.machine===row.machine && (item.session || item.id)===(row.session || row.id));
    return this.connected && row.manager===this.profile.manager && (!row.group || row.group===this.profile.id) &&
      !!session && this.capabilities(session).canApprove;
  }
  canInterrupt(): boolean { return this.connected && this.capabilities().canInterrupt; }
  canInterruptSession(row: ResourceRow): boolean {
    if (!this.connected || row.kind !== 'session') return false;
    if (row.group && row.group !== this.profile.id) return false;
    if (row.manager && row.manager !== this.profile.manager) return false;
    const session = this.sessions.find((item: ResourceRow): boolean =>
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
    return this.draftContexts(this.sourceContext).filter((ref: Record<string, Object>): boolean => ['workspace', 'context'].includes(Wire.text(ref, 'kind')));
  }
  removeMentionContext(ref: Record<string, Object>): void {
    const before = this.draftContexts(this.sourceContext), key = JSON.stringify(ref);
    const index = before.findIndex((candidate: Record<string, Object>): boolean =>
      JSON.stringify(candidate) === key && ['workspace', 'context'].includes(Wire.text(candidate, 'kind')));
    if (index < 0) return;
    before.splice(index, 1);
    this.sourceContext = this.serializeDraftContexts(before);
    this.draftRevision = util.generateRandomUUID();
    void this.persistDraft().catch((): void => { this.error = 'cache_unavailable'; });
  }
  draftMessageQuotes(): Record<string,Object>[] {
    if (!this.sourceContext) return [];
    return this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>): boolean => ['message','quote'].includes(Wire.text(ref,'kind')));
  }
  otherContextTitle(): string {
    if (!this.sourceContext) return '';
    return this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>): boolean => !['message','quote','forward'].includes(Wire.text(ref,'kind')))
      .map((ref:Record<string,Object>): string => Wire.text(ref,'title')).filter((title:string): boolean => !!title).join(' · ');
  }
  nonMentionOtherContextTitle(): string {
    if (!this.sourceContext) return '';
    return this.draftContexts(this.sourceContext)
      .filter((ref: Record<string, Object>): boolean => !['message', 'quote', 'forward', 'workspace', 'context'].includes(Wire.text(ref, 'kind')))
      .map((ref: Record<string, Object>): string => Wire.text(ref, 'title'))
      .filter((title: string): boolean => !!title)
      .join(' · ');
  }
  removeNonMentionOtherContexts(): void {
    const keep = this.draftContexts(this.sourceContext)
      .filter((ref: Record<string, Object>): boolean => ['message', 'quote', 'forward', 'workspace', 'context'].includes(Wire.text(ref, 'kind')));
    if (!keep.length) { this.removeContext(); return; }
    this.sourceContext = this.serializeDraftContexts(keep);
    this.draftRevision = util.generateRandomUUID();
    void this.persistDraft().catch((): void => { this.error = 'cache_unavailable'; });
  }
  removeMessageQuote(ref: Record<string,Object>): void {
    const before=this.draftContexts(this.sourceContext),key=JSON.stringify(ref);
    const index=before.findIndex((candidate:Record<string,Object>): boolean => JSON.stringify(candidate)===key &&
      ['message','quote'].includes(Wire.text(candidate,'kind')));
    if (index<0) return;
    before.splice(index,1); this.sourceContext=this.serializeDraftContexts(before);
    this.draftRevision=util.generateRandomUUID(); void this.persistDraft().catch((): void => { this.error = 'cache_unavailable'; });
  }
  removeOtherContexts(): void {
    const keep=this.draftContexts(this.sourceContext).filter((ref:Record<string,Object>): boolean => ['message','quote','forward'].includes(Wire.text(ref,'kind')));
    if (!keep.length) { this.removeContext(); return; }
    this.sourceContext=this.serializeDraftContexts(keep); this.draftRevision=util.generateRandomUUID();
    void this.persistDraft().catch((): void => { this.error = 'cache_unavailable'; });
  }
  contextTitle(): string {
    if (!this.sourceContext) return ''; const data = Wire.parse(this.sourceContext);
    return Wire.rows(data, 'contexts').map((item: Record<string, Object>): string => Wire.text(item, 'title')).join(' · ') || Wire.text(data, 'title');
  }
  shortPath(path: string): string { return path.replace(/\\/g, '/').split('/').filter((part: string): boolean => !!part).slice(-2).join('/'); }
  machineName(id: string): string { return this.inputMachine(id)?.title || id; }
  async reconcileWrites(): Promise<void> {
    const repo = this.repo(), generation = this.generation, scope = this.scope();
    const current = (): boolean => this.owns(generation, scope) && this.repository === repo;
    if (!this.features.includes('client_ops')) {
      const journal = repo.mutations;
      if (journal) {
        for (const record of journal.blocked().slice()) {
          if (journal.record(record.id) === record && canReleaseUnconfirmedWriteFields(record.state, record.requiresReceipt, record.confirmedPending)) {
            await journal.finish(record, 'unknown', (): boolean => current() && journal.blocked().includes(record));
          }
        }
      }
      if (current()) {
        this.unresolvedWrites = repo.mutations?.blocked() || [];
        await this.restoreOutbox(generation, scope);
        await this.loadOfflineQueueForCurrentChat(generation, scope, this.target());
      }
      return;
    }
    const records = (repo.mutations?.blocked() || []).slice();
    for (const entry of await new ChatDraftStore(this.local).list(scope)) if (['pending', 'unknown'].includes(entry.state) && !records.some((record: MutationRecord): boolean => record.id === entry.id) && !this.activeMessages.has(entry.id)) { const record = new MutationRecord(); record.id = entry.id; record.state = entry.state; records.push(record); }
    for (const record of records) {
      if (!current()) return;
      try {
        const result = await repo.call('/api/v1/ops/' + segment(record.id));
        if (!current()) return;
        const state = Wire.text(result, 'state');
        if (['done', 'failed', 'unknown', 'pending'].includes(state)) {
          const journal = repo.mutations;
          // A concurrent authoritative refresh may acknowledge this exact row while the write waits its turn.
          if (journal && journal.record(record.id) === record) {
            await journal.finish(record, state, (): boolean => current() && journal.blocked().includes(record));
          }
          if (!current()) return;
          const entry = (await new ChatDraftStore(this.local).list(scope)).find((item: ChatOutboxEntry): boolean => item.id === record.id);
          if (entry && state === 'done') await this.completeLocalDelivery(entry, scope, repo, generation);
          else if (entry && current()) await new ChatDraftStore(this.local).settle(scope, entry.id, state);
        }
      } catch (error) {
        if (error instanceof HttpFailure && error.status === 404) {
          const journal = repo.mutations;
          if (journal && journal.record(record.id) === record && canReleaseUnconfirmedWriteFields(record.state, record.requiresReceipt, record.confirmedPending)) {
            await journal.finish(record, 'unknown', (): boolean => current() && journal.blocked().includes(record));
          }
        }
        /* A missing receipt never proves that a write did not execute. */
      }
    }
    if (current()) { this.unresolvedWrites = repo.mutations?.blocked() || [];
      await this.restoreOutbox(generation, scope);
      await this.loadOfflineQueueForCurrentChat(generation, scope, this.target()); }
  }
  async acknowledgeWrite(id: string): Promise<void> {
    const repo = this.repo(), generation = this.generation, scope = this.scope();
    const current = (): boolean => this.owns(generation, scope) && this.repository === repo;
    if (this.features.includes('client_ops')) {
      try {
        const result = await repo.call('/api/v1/ops/' + segment(id)); if (!current()) return;
        const state = Wire.text(result, 'state'), record = repo.mutations?.blocked().find((item: MutationRecord): boolean => item.id === id);
        if (state !== 'unknown') {
          if (record && ['done', 'failed', 'pending'].includes(state)) await repo.mutations?.finish(record, state);
          if (!current()) return;
          const entry = (await new ChatDraftStore(this.local).list(scope)).find((item: ChatOutboxEntry): boolean => item.id === id);
          if (entry && state === 'done') await this.completeLocalDelivery(entry, scope, repo, generation);
          else if (entry && current() && ['failed', 'pending'].includes(state)) await new ChatDraftStore(this.local).settle(scope, id, state);
          if (current()) { this.unresolvedWrites = repo.mutations?.blocked() || []; await this.restoreOutbox(generation, scope); } return;
        }
      } catch (error) {
        const localOnly = !(repo.mutations?.blocked().some((record: MutationRecord): boolean => record.id === id));
        const blockedRecord = repo.mutations?.record(id);
        const allowMissingReceipt = error instanceof HttpFailure && error.status === 404 && !localOnly &&
          !!blockedRecord && canAcknowledgeMissingReceiptFields(blockedRecord.state, blockedRecord.confirmedPending);
        if (allowMissingReceipt && repo.mutations && blockedRecord) {
          if (canReleaseUnconfirmedWriteFields(blockedRecord.state, blockedRecord.requiresReceipt, blockedRecord.confirmedPending)) {
            await repo.mutations.finish(blockedRecord, 'unknown', (): boolean => current() && !!repo.mutations?.blocked().includes(blockedRecord));
          }
          if (!current()) return;
        } else if (!(error instanceof HttpFailure && error.status === 404 && localOnly)) {
          if (current()) this.failure(error as Error);
          return;
        } else if (!current() || !this.canCheckLocalMessage(id)) {
          return;
        }
      }
    }
    await repo.mutations?.acknowledge(id);
    if (!current() || repo.mutations?.blocked().some((record: MutationRecord): boolean => record.id === id)) return;
    await new ChatDraftStore(this.local).settle(scope, id, 'checked');
    if (current()) { this.unresolvedWrites = repo.mutations?.blocked() || []; await this.restoreOutbox(generation, scope); }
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
  supportsAssistantTray(): boolean { return this.sessionStore.supportsAssistantTray(); }
  conversationTraySnapshot(conversationId: string): TraySyncSnapshot | undefined {
    return this.sessionStore.conversationTraySnapshot(conversationId);
  }
  acceptConversationTrayPayload(conversationId: string, rawTray: Object | undefined | null): TraySyncSnapshot | undefined {
    return this.sessionStore.acceptConversationTrayPayload(conversationId, rawTray);
  }
  setConversationArchived(machineId: string, sessionId: string, archived: boolean): void {
    this.sessionStore.setConversationArchived(machineId, sessionId, archived);
  }
  canDeleteSessionRow(row: ResourceRow): boolean { return this.sessionStore.canDeleteSessionRow(row); }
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
    return keys.filter((key:string): boolean => key.startsWith(root+prefix) && key.endsWith(',"rename"]')).map((key:string): string => key.slice(root.length));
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
    this.persistDraft().then((): Promise<void> => new ChatDraftStore(this.local).discardForwardMedia(target,previous,'')).catch((): void => { this.error = 'failed'; });
  }
  canAutoRenameAgent(row: ResourceRow): boolean { return this.sessionStore.canAutoRenameAgent(row); }
  isAutoRenamingRow(row: ResourceRow): boolean { return this.sessionStore.isAutoRenamingRow(row); }
  autoRenameAgent(row: ResourceRow): Promise<string> { return this.sessionStore.autoRenameAgent(row); }
  recordLaunchDisplayModel(machine: string, session: string, displayModel: string): void {
    this.sessionStore.recordLaunchDisplayModel(machine, session, displayModel);
  }
  optimisticLaunchDisplayModel(row: ResourceRow = this.selected): string {
    return this.sessionStore.optimisticLaunchDisplayModel(row);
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
    return this.resources.saveKnowledge(row, tags, importance);
  }
  async searchKnowledge(query: string): Promise<void> { return this.resources.searchKnowledge(query); }
  async replyTo(row: ResourceRow, text: string): Promise<boolean> { return this.resources.replyTo(row, text); }
  async processInbox(row: ResourceRow): Promise<void> { return this.resources.processInbox(row); }
  private refreshDemo(): void {
    const demo = this.demoRepository; if (!this.demo || !demo) return;
    const roster = demo.roster(); this.features = roster.features; this.mainId = roster.mainId;
    this.sessions = roster.sessions; this.sessionsReady = true; this.machines = roster.machines; this.conversations = roster.conversations; this.mainMachineId = roster.conversations.find((row: ResourceRow): boolean => row.id === roster.mainId)?.machine || '';
    if (roster.leaders.length > 0 || roster.pinnedConversations.length > 0 || this.sidebarConfig !== '') {
      this.acceptSidebarConfig(Wire.payload(
        ['main', 'main_machine_id', 'leaders', 'pinned_conversations', 'conversation_pins_supported'],
        [roster.mainId, this.mainMachineId, roster.leaders, roster.pinnedConversations, roster.conversationPinsSupported]
      ));
    }
    this.todos = roster.todos; this.knowledge = roster.knowledge; this.inbox = roster.inbox;
    this.resources.knowledgeCacheCommittedKind = this.knowledgeKind;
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
    if (this.selected.kind === 'session') { const current = this.sessions.find((row: ResourceRow): boolean => row.id === this.selected.id && row.machine === this.selected.machine); if (current) this.selected = current; }
    else if (this.selected.kind === 'conversation') { const current = this.conversations.find((row: ResourceRow): boolean => row.id === this.selected.id && (!row.machine || !this.selected.machine || row.machine === this.selected.machine)); if (current) this.selected = current; }
    this.directoryReady = true; this.directoryLoading = false; this.directoryUnavailable = 0; this.directoryUnavailableHubs = []; this.publishDirectory(); this.syncSideViews();
    if (!this.detached) nativeLiveView.syncFromModel(this).catch((): void => {});
    if (this.context && !this.detached) {
      scheduleWidgetSnapshotSync(this.context, this);
      this.notifyModelSyncHooks();
    }
    if (demo) void this.refreshTodayTokens(demo, this.generation, this.scope());
  }
  useDemo(): void {
    this.ssh.stop(); this.stopReconnect(); this.closePendingRoute(); this.cancelDraftTimer(); this.flushBackgroundCallbacks().catch((): void => {}); this.closeTranscript(); this.releaseTerminal(); this.retireViews(); this.repository?.close(); this.generation++; this.selectionGeneration++;
    this.placementReads.disconnect();
    this.privatePlacementReads.disconnect();
    this.publicPlacementRead = undefined;
    this.sessionStore.resetArchives();
    this.publishedImageLimits = {};
    this.namingAgentKeys = [];
    this.demo = true; this.pairingRequired = false; this.connected = true; this.hubCompat = 'ok'; this.hubCompatNoticeDismissed = false; this.hubCompatDetail = ''; if (!this.detached) replyTranslationStore.resetAll(); this.profile = new HubProfile('demo', tr('local_demo')); this.profile.hubId = 'demo'; this.profile.manager = 'demo';
    this.resetCollaborationRoles();
    this.features = [];
    this.rememberedHubModules = null;
    this.sessionStore.resetNavigation('localOnly', false);
    this.todayTokens = 0;
    this.sessionStore.invalidateTodayTokens();
    this.resetWidgetMeetings();
    this.questionReadsBook.reset();
    this.questionReadsRevision++;
    this.countsViews = {}; this.countsRevision++; this.pushGradingEnabled = undefined;
    this.sessionStore.resetDisplayState(true);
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
    this.selected = new ResourceRow(); this.messages = []; this.publishedSource = undefined; this.revisionItems = []; this.revisionItemsVersion++; this.clearPendingDecisions(); this.clearDelegatedState(); this.pendingContinuationDraft = undefined; this.clearPendingShareDraft(); this.pendingShareTodo = undefined; this.pendingShareTodoLocationPrefix = ''; this.draft = ''; this.sourceContext = ''; this.draftRevision = ''; this.draftLoading = false;
    this.localMessages = []; this.renderedMessages = []; this.echoedMessages.clear(); this.offlineQueueItems = []; this.offlineQueueOptIn = false; this.offlineQueueBusy = false; this.unresolvedWrites = []; this.operationState = ''; this.resourceRows = []; this.detail = ''; this.reply = '';
    this.knowledgeKind = 'projects';
    void this.clearOnDemo(true);
    this.refreshDemo(); this.error = ''; this.section = 0;
  }
  releaseTerminal(): void { this.workspace?.hide(); this.terminalControl = false; }
  background(keepTransportAlive: boolean = false): Promise<void> {
    return this.connection.background(keepTransportAlive);
  }
  suspendBackgroundTransport(): void { this.connection.suspendBackgroundTransport(); }
  activateForeground(): void { this.connection.activateForeground(); }
  foregrounded(): Promise<void> { return this.connection.foregrounded(); }
  shutdown(): Promise<void> { return this.connection.shutdown(); }
  updateHubAddresses(hubId: string, addresses: string[]): Promise<boolean> {
    return this.connection.updateHubAddresses(hubId, addresses);
  }
  readHubAccessSummary(hubId: string): Promise<Record<string, Object>> {
    return this.connection.readHubAccessSummary(hubId);
  }
  updateHubAccess(hubId: string, nextAccess: HubAccess | undefined): Promise<boolean> {
    return this.connection.updateHubAccess(hubId, nextAccess);
  }

  private computerStatusCache: BoundedLruMap<string, CachedComputerStatus> = new BoundedLruMap<string, CachedComputerStatus>(COMPUTER_STATUS_CACHE_LIMIT);
  cachedComputerStatus(row: ResourceRow, maxAgeMs: number = 30000): Record<string, Object> | undefined {
    return this.sessionStore.cachedComputerStatus(row, maxAgeMs);
  }
  updateComputerStatusCache(row: ResourceRow, data: Record<string, Object>): void {
    this.sessionStore.updateComputerStatusCache(row, data);
  }
  invalidateComputerStatus(machineId: string): void {
    this.sessionStore.invalidateComputerStatus(machineId);
  }
  prefetchComputerStatus(row: ResourceRow, force: boolean = false): Promise<Record<string, Object> | undefined> {
    return this.sessionStore.prefetchComputerStatus(row, force);
  }
  testHubAddress(url: string): Promise<Record<string, Object>> {
    return this.connection.testHubAddress(url);
  }

  archiveScope(): string {
    const hubId = this.demo ? 'demo' : this.profile.id;
    const managerId = this.demo ? 'demo' : this.profile.manager;
    return hubId ? this.archiveStore.scopeFor(hubId, managerId) : '';
  }

  async clearOnDemo(reopenForDemo: boolean = false): Promise<void> {
    await this.archiveStore.clearOnDemo().catch((): void => {});
    await this.localAiBridge.purgeHub('demo').catch((): void => {});
    await this.confidentialVault?.remove('demo').catch((): void => {});
    this.offlineOutbox.forgetHub('demo');
    purgeFeedMemoryCacheForHub(this.local as Object, 'demo');
    await this.local.purgeHub('demo').catch((): void => {});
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
    this.indexKnowledgeArchive(this.knowledge, this.resources.knowledgeCacheCommittedKind || this.knowledgeKind);
  }
  private rowUpdatedTimestamp(row: ResourceRow): number {
    return this.sessionStore.rowUpdatedTimestamp(row);
  }
  private indexDirectoryArchive(): void { this.sessionStore.indexDirectoryArchive(); }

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
    void this.archiveStore.indexConversations(scope, [convInput]).catch((): void => {});
    if (messages.length > 0) {
      void this.archiveStore.indexMessages(scope, chatKey, messages).catch((): void => {});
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
      void this.archiveStore.indexKnowledge(scope, cleanKind, items).catch((): void => {});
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
    return this.sessionStore.rowFromArchiveHit(hit);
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
    return this.sessionStore.rowFromRagCitation(citation);
  }
  rowFromVisualHit(hit: VisualSearchHit): ResourceRow | undefined {
    return this.sessionStore.rowFromVisualHit(hit);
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

  private loadOfflineQueueForCurrentChat(generation: number, scope: string, target: string): Promise<void> {
    return this.messaging.loadOfflineQueueForCurrentChat(generation, scope, target);
  }

  async setOfflineQueueOptIn(enabled: boolean): Promise<void> { return this.messaging.setOfflineQueueOptIn(enabled); }

  async queueOfflineMessage(rawText: string, autoSendOnReconnect: boolean = false): Promise<boolean> {
    return this.messaging.queueOfflineMessage(rawText, autoSendOnReconnect);
  }

  async editOfflineQueueItem(id: string): Promise<boolean> { return this.messaging.editOfflineQueueItem(id); }

  async removeOfflineQueueItem(id: string): Promise<void> { return this.messaging.removeOfflineQueueItem(id); }

  async toggleOfflineItemAutoSend(id: string, enabled: boolean): Promise<void> {
    return this.messaging.toggleOfflineItemAutoSend(id, enabled);
  }

  canSendOfflineQueuedNow(): boolean { return this.messaging.canSendOfflineQueuedNow(); }

  async sendOfflineQueueItemNow(id: string): Promise<boolean> { return this.messaging.sendOfflineQueueItemNow(id); }

  async drainAutoSendOfflineQueue(): Promise<void> { return this.messaging.drainAutoSendOfflineQueue(); }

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
        const updated = list.map((entry: Record<string, Object>): Record<string, Object> => {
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

  private scheduleWithdrawnRestore(scope: string, target: string, rawItems: readonly TranscriptItem[], withdrawnIds: readonly string[]): void {
    this.messaging.scheduleWithdrawnRestore(scope, target, rawItems, withdrawnIds);
  }

  clearWithdrawnNotice(id: string): void { this.messaging.clearWithdrawnNotice(id); }

  private advanceConnection(): number {
    this.offlineQueueBusy = false;
    this.generation++;
    this.selectionGeneration++;
    return this.generation;
  }

  private pruneShareTargets(keep: boolean, profile: HubProfile): void {
    if (!keep) this.pendingContinuationDraft = undefined;
    const targetScope = this.demo ? 'demo' : profile.id;
    if (this.pendingShareDraft && this.pendingShareDraft.target.profileScope !== targetScope) {
      this.clearPendingShareDraft();
    }
    if (this.pendingShareTodo && this.pendingShareTodo.targetProfileId && this.pendingShareTodo.targetProfileId !== profile.id) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
    }
  }

  private forgetShareTargets(id: string): void {
    const remainingOtherHubs = this.profiles.filter((item: HubProfile): boolean => item.id !== id).length;
    if (this.pendingShareHandoff && (this.pendingShareHandoff.envelope.targetProfileId === id || this.profile.id === id || (!this.pendingShareHandoff.envelope.targetProfileId && remainingOtherHubs === 0))) {
      void this.pendingShareHandoff.release();
      this.pendingShareHandoff = undefined;
      this.pendingShareHandoffRevision++;
    }
    if (this.pendingShareDraft && (this.pendingShareDraft.target.profileScope === id || this.profile.id === id || (!this.pendingShareDraft.target.profileScope && remainingOtherHubs === 0))) {
      this.clearPendingShareDraft();
    }
    if (this.pendingShareTodo && (this.pendingShareTodo.targetProfileId === id || this.profile.id === id || (!this.pendingShareTodo.targetProfileId && remainingOtherHubs === 0))) {
      this.pendingShareTodo = undefined;
      this.pendingShareTodoLocationPrefix = '';
      this.pendingShareTodoRevision++;
    }
  }

  private clearLocalMessages(): void {
    this.localMessages = [];
    this.renderedMessages = [];
    this.echoedMessages.clear();
  }

  private forgetHeldActions(id: string): void {
    const belongsToHub = (scope: string): boolean => (JSON.parse(scope) as string[])[0] === id;
    this.heldReceipts = this.heldReceipts.filter((receipt: HeldActionReceipt): boolean => !belongsToHub(receipt.scope));
    for (const scope of this.heldRevisions.keys()) if (belongsToHub(scope)) this.heldRevisions.delete(scope);
  }

  private invalidateInteractionReads(): void {
    this.attentionReadRevision++;
    this.decisionRefreshSequence++;
  }

  private resourcesHost(): ClientResourceHost {
    return {
      todoRead: (): PhoneListRead => this.todoRead,
      inboxRead: (): PhoneListRead => this.inboxRead,
      refreshMainBackgroundProjection: (): void => this.refreshMainBackgroundProjection(),
      failure: (error: Error): void => this.failure(error),
      repository: (): HubRepository | undefined => this.repository,
      indexKnowledgeArchive: (rows: readonly ResourceRow[], kind: string): void => this.indexKnowledgeArchive(rows, kind)
    };
  }

  private interactionsHost(): ClientInteractionHost {
    return {
      cachedSessionByMachineSession: (machine: string, sid: string): ResourceRow | undefined => this.cachedSessionByMachineSession(machine, sid),
      conversationBySession: (sid: string, machine: string): ResourceRow | undefined => this.sessionStore.conversationBySession(sid, machine),
      capabilities: (row?: ResourceRow): EffectiveSessionCapabilities => this.capabilities(row),
      repository: (): HubRepository | undefined => this.repository,
      attentionReadRevision: (): number => this.attentionReadRevision,
      setAttentionReadRevision: (value: number): void => { this.attentionReadRevision = value; },
      setAttentionCards: (value: AgentAttentionCard[]): void => { this.attentionCards = value; },
      setAttentionOwner: (value: string): void => { this.attentionOwner = value; },
      setRawPendingInteractions: (value: Record<string, Object>[]): void => { this.rawPendingInteractions = value; },
      setRawPendingInteractionsLoaded: (value: boolean): void => { this.rawPendingInteractionsLoaded = value; },
      refreshMainBackgroundProjection: (): void => this.refreshMainBackgroundProjection(),
      notifyStatusHooks: (): void => this.notifyStatusHooks(),
      decisionRefreshSequence: (): number => this.decisionRefreshSequence,
      setDecisionRefreshSequence: (value: number): void => { this.decisionRefreshSequence = value; },
      pendingDecisionTarget: (): string => this.pendingDecisionTarget,
      setPendingDecisionTarget: (value: string): void => { this.pendingDecisionTarget = value; },
      setDecisionReadyTarget: (value: string): void => { this.decisionReadyTarget = value; },
      transcript: (): TranscriptModel | undefined => this.transcript,
      publishMessages: (): void => this.publishMessages(),
      failure: (error: Error): void => this.failure(error),
      queueRefresh: (background?: boolean): void => this.queueRefresh(background),
      demoRepository: (): DemoRepository | undefined => this.demoRepository,
      refreshDemo: (): void => this.refreshDemo()
    };
  }

  private messagingHost(): ClientMessagingHost {
    return {
      sendFeedbackRevision: (): number => this.sendFeedbackRevision,
      setSendFeedbackRevision: (value: number): void => { this.sendFeedbackRevision = value; },
      sendAttempts: (): Map<string, ChatSendFeedback> => this.sendAttempts,
      renderedMessages: (): ChatMessage[] => this.renderedMessages,
      feedbackTimer: (): number => this.feedbackTimer,
      setFeedbackTimer: (value: number): void => { this.feedbackTimer = value; },
      sessionRow: (row?: ResourceRow): ResourceRow => this.sessionRow(row),
      local: (): LocalStore => this.local,
      draftTimer: (): number => this.draftTimer,
      setDraftTimer: (value: number): void => { this.draftTimer = value; },
      repository: (): HubRepository | undefined => this.repository,
      localMessages: (): ChatOutboxEntry[] => this.localMessages,
      setLocalMessages: (value: ChatOutboxEntry[]): void => { this.localMessages = value; },
      activeMessages: (): Set<string> => this.activeMessages,
      reconcileMessageCopies: (): void => this.reconcileMessageCopies(),
      echoedMessageIdsLower: (): Set<string> => this.echoedMessageIdsLower(),
      activeWithdrawnQueuedIds: (): Set<string> => this.activeWithdrawnQueuedIds(),
      revisionItems: (): TranscriptItem[] => this.revisionItems,
      cancelDraftTimer: (): void => this.cancelDraftTimer(),
      publishMessages: (): void => this.publishMessages(),
      context: (): common.UIAbilityContext | undefined => this.context,
      allowsAssistantHeld: (row: ResourceRow, sourceData?: Record<string, Object>): boolean => this.allowsAssistantHeld(row, sourceData),
      heldChanged: (scope: string): void => this.heldOwner().heldChanged(scope),
      heldSourceRow: (row?: ResourceRow): ResourceRow => this.heldSourceRow(row),
      queueRefresh: (background?: boolean): void => this.queueRefresh(background),
      failure: (error: Error): void => this.failure(error),
      offlineOutbox: (): OfflineOutboxQueue => this.offlineOutbox,
      capabilities: (row?: ResourceRow): EffectiveSessionCapabilities => this.capabilities(row),
      appendContextEntries: (existingJson: string, additionJson: string): string => this.appendContextEntries(existingJson, additionJson)
    };
  }

  private connectionHost(): ClientConnectionHost {
    return {
      advanceConnection: (): number => this.advanceConnection(),
      pruneShareTargets: (keep: boolean, profile: HubProfile): void => this.pruneShareTargets(keep, profile),
      forgetShareTargets: (id: string): void => this.forgetShareTargets(id),
      clearLocalMessages: (): void => this.clearLocalMessages(),
      forgetHeldActions: (id: string): void => this.forgetHeldActions(id),
      invalidateInteractionReads: (): void => this.invalidateInteractionReads(),
      forgettingProfiles: (): Set<string> => this.forgettingProfiles,
      workspaceNames: (): Map<string, string> => this.workspaceNames,
      saveProfiles: (): Promise<void> => this.saveProfiles(),
      changePreferences: (action: () => Promise<void>): Promise<void> => this.changePreferences(action),
      local: (): LocalStore => this.local,
      cleanupProfiles: (): Map<string, string> => this.cleanupProfiles,
      centerRecheckTimer: (): number => this.centerRecheckTimer,
      foreground: (): boolean => this.foreground,
      retired: (view?: ClientModel): boolean => (view || this).retired,
      sideViews: (): Set<ClientModel> => this.sideViews,
      peerConnection: (view: ClientModel): ClientConnectionController => view.connection,
      vault: (): CredentialVault | undefined => this.vault,
      repository: (view?: ClientModel): HubRepository | undefined => (view || this).repository,
      connectHubSocket: (transport: HubTransport, hubId: string, owns: () => boolean, confirm: (() => boolean) | undefined, dialFailure: (cause: Error) => void): Promise<boolean> => this.connectHubSocket(transport, hubId, owns, confirm, dialFailure),
      clearPendingDecisions: (): void => this.clearPendingDecisions(),
      transcript: (view?: ClientModel): TranscriptModel | undefined => (view || this).transcript,
      reconnectTimer: (): number => this.reconnectTimer,
      reconnectPaused: (): boolean => this.reconnectPaused,
      pairingRequired: (view?: ClientModel): boolean => (view || this).pairingRequired,
      views: (): Map<string, ClientModel> => this.views,
      stopReconnect: (): void => this.stopReconnect(),
      queueRefresh: (background?: boolean): void => this.queueRefresh(background),
      scheduleReconnect: (): void => this.scheduleReconnect(),
      cancelPendingRoute: (): (() => void) | undefined => this.cancelPendingRoute,
      context: (): common.UIAbilityContext | undefined => this.context,
      restoreCleanup: (): Promise<void> => this.restoreCleanup(),
      debugWindow: (): ClientModel | undefined => this.debugWindow,
      retirePairing: (id: string): void => this.retirePairing(id),
      retireViews: (id?: string): void => this.retireViews(id),
      captureViewPath: (path: string): ClientViewLease => this.captureViewPath(path),
      sshViewKey: (hub: string): string => this.sshViewKey(hub),
      advanceNextSuggestionsRevision: (): void => { this.nextSuggestionsRevision++; },
      advanceAssistantLabsRevision: (): void => { this.assistantLabsRevision++; },
      advanceInterjectBackgroundRevision: (): void => { this.interjectBackgroundRevision++; },
      offlineOutbox: (): OfflineOutboxQueue => this.offlineOutbox,
      cancelDraftTimer: (): void => this.cancelDraftTimer(),
      clearPendingSeen: (key?: string): void => this.clearPendingSeen(key),
      placementReads: (): UIPlacementReads => this.placementReads,
      privatePlacementReads: (): UIPlacementReads => this.privatePlacementReads,
      closeTranscript: (): Promise<void> => this.closeTranscript(),
      sendAttempts: (): Map<string, ChatSendFeedback> => this.sendAttempts,
      feedbackChanged: (): void => this.feedbackChanged(),
      resetCollaborationRoles: (): void => this.resetCollaborationRoles(),
      resetWidgetMeetings: (): void => this.resetWidgetMeetings(),
      publishDirectory: (): void => this.publishDirectory(),
      countsViewsKey: (hubId: string): string => this.countsViewsKey(hubId),
      agentsDisplayKey: (hubId: string): string => this.agentsDisplayKey(hubId),
      restoreSnapshot: (generation: number, scope: string): Promise<void> => this.restoreSnapshot(generation, scope),
      connectionFailure: (error: Error): void => this.connectionFailure(error),
      applyCountsRosterReconcile: (hub: string): void => this.applyCountsRosterReconcile(hub),
      flushNotification: (): Promise<void> => this.flushNotification(),
      transcriptKey: (): string => this.transcriptKey,
      event: (payload: string): void => this.event(payload),
      notifyModelSyncHooks: (): void => this.notifyModelSyncHooks(),
      chatVisible: (): boolean => this.chatVisible,
      decisionsVisible: (): boolean => this.decisionsVisible,
      directoryParent: (): ClientModel | undefined => this.directoryParent,
      backgroundSeenStore: (): BackgroundSeenStore => this.backgroundSeenStore,
      clearMainBackgroundForHub: (hubId: string): void => this.clearMainBackgroundForHub(hubId),
      clearDelegatedState: (): void => this.clearDelegatedState(),
      forgetHooks: (): Set<(hubId: string, context: common.Context) => Promise<void>> => ClientModel.forgetHooks,
      workspace: (): SessionWorkspace | undefined => this.workspace,
      dispatchDeviceEvent: (payload: string): void => this.deviceEvent?.(payload),
      dispatchCallEvent: (type: string, data: Record<string, Object>): void => this.callEvent?.(type, data),
      eventListeners: (): Set<(payload: string, type: string) => void> => this.eventListeners,
      peerSessionStore: (view: ClientModel): ClientSessionStore => view.sessionStore,
      connectPrivatePlacements: (hello: Record<string, Object>, repo: HubRepository, connectionCurrent: () => boolean): void => this.connectPrivatePlacements(hello, repo, connectionCurrent),
      hydrateSessionListAfterHello: (generation: number, scope: string): Promise<void> => this.hydrateSessionListAfterHello(generation, scope),
      privatePlacementOwner: (): UIPlacementOwnerRef => this.privatePlacementOwner(),
      refreshLoadedCollaborationRoles: (view?: ClientModel): void => (view || this).refreshLoadedCollaborationRoles(),
      collaborationRolesManager: (): string => this.collaborationRolesManager(),
      todoRead: (): PhoneListRead => this.todoRead,
      refreshMainBackgroundProjection: (): void => this.refreshMainBackgroundProjection(),
      keepDelegatedAnswer: (decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>): void => this.keepDelegatedAnswer(decision, answeredBy, reason, answers),
      rawPendingInteractions: (): Record<string, Object>[] => this.rawPendingInteractions,
      inboxRead: (): PhoneListRead => this.inboxRead,
      resetMemoryTrimLevel: (): void => { this.lastMemoryTrimLevel = -1; },
      setCenterRecheckTimer: (value: number): void => { this.centerRecheckTimer = value; },
      setForeground: (value: boolean): void => { this.foreground = value; },
      setVault: (value: CredentialVault | undefined): void => { this.vault = value; },
      setRepository: (value: HubRepository | undefined): void => { this.repository = value; },
      setReconnectTimer: (value: number): void => { this.reconnectTimer = value; },
      setReconnectPaused: (value: boolean): void => { this.reconnectPaused = value; },
      setPairingRequired: (value: boolean): void => { this.pairingRequired = value; },
      setCancelPendingRoute: (value: (() => void) | undefined): void => { this.cancelPendingRoute = value; },
      setContext: (value: common.UIAbilityContext | undefined): void => { this.context = value; },
      setPublishedImageLimits: (value: Record<string, Object>): void => { this.publishedImageLimits = value; },
      setDemoRepository: (value: DemoRepository | undefined): void => { this.demoRepository = value; },
      setPendingContinuationDraft: (value: PendingContinuationDraft | undefined): void => { this.pendingContinuationDraft = value; },
      setRawPendingInteractionsLoaded: (value: boolean): void => { this.rawPendingInteractionsLoaded = value; },
      setRawPendingInteractions: (value: Record<string, Object>[]): void => { this.rawPendingInteractions = value; }
    };
  }

  private sessionStoreHost(): ClientSessionStoreHost {
    return {
      resetPendingSignalState: (isDemo?: boolean): void => this.resetPendingSignalState(isDemo),
      resetMainBackgroundState: (clearMap?: boolean): void => this.resetMainBackgroundState(clearMap),
      directoryParent: (): ClientModel | undefined => this.directoryParent,
      peerSessionStore: (view: ClientModel): ClientSessionStore => view.sessionStore,
      countsViewsKey: (hubId: string): string => this.countsViewsKey(hubId),
      local: (): LocalStore => this.local,
      notifyStatusHooks: (view?: ClientModel): void => (view || this).notifyStatusHooks(),
      heldReceipts: (view?: ClientModel): HeldActionReceipt[] => (view || this).heldReceipts,
      replaceHeldReceipts: (owner: ClientModel, receipts: HeldActionReceipt[]): void => { owner.heldReceipts = receipts; },
      navPendingUpload: (): boolean => this.navPendingUpload,
      setNavPendingUpload: (value: boolean): void => { this.navPendingUpload = value; },
      feedTimer: (): number => this.feedTimer,
      setFeedTimer: (value: number): void => { this.feedTimer = value; },
      directoryTask: (): Promise<void> | undefined => this.directoryTask,
      setDirectoryTask: (value: Promise<void> | undefined): void => { this.directoryTask = value; },
      chatTotal: (): SidebarChatTotal | undefined => this.chatTotal,
      repository: (view?: ClientModel): HubRepository | undefined => (view || this).repository,
      demoRepository: (): DemoRepository | undefined => this.demoRepository,
      views: (): Map<string, ClientModel> => this.views,
      retired: (view?: ClientModel): boolean => (view || this).retired,
      forgettingProfiles: (): Set<string> => this.forgettingProfiles,
      workspaceNames: (): Map<string, string> => this.workspaceNames,
      pairingRequired: (view?: ClientModel): boolean => (view || this).pairingRequired,
      publishDirectory: (): void => this.publishDirectory(),
      attentionOwner: (): string => this.attentionOwner,
      attentionCards: (): AgentAttentionCard[] => this.attentionCards,
      heldOwner: (): ClientModel => this.heldOwner(),
      heldRevision: (scope: string, view?: ClientModel): number => (view || this).heldRevision(scope),
      updatePrivatePlacementAvailability: (): void => this.updatePrivatePlacementAvailability(),
      applyCountsRosterReconcile: (hub: string): void => this.applyCountsRosterReconcile(hub),
      transcript: (view?: ClientModel): TranscriptModel | undefined => (view || this).transcript,
      failure: (error: Error): void => this.failure(error),
      refreshCurrent: (directoryEvent?: boolean): Promise<void> => this.refreshCurrent(directoryEvent),
      refreshDemo: (): void => this.refreshDemo(),
      chatVisible: (): boolean => this.chatVisible,
      assistantSettingsReadRev: (): number => this.assistantSettingsReadRev,
      queueRefresh: (background?: boolean): void => this.queueRefresh(background),
      preserveWithdrawnQueuedSummaries: (previous: readonly ResourceRow[], incoming: readonly ResourceRow[]): ResourceRow[] => this.preserveWithdrawnQueuedSummaries(previous, incoming),
      placementReads: (): UIPlacementReads => this.placementReads,
      updateSendFeedbackSessions: (rows: ResourceRow[]): void => this.updateSendFeedbackSessions(rows),
      settleWithdrawnQueuedForSessions: (rows: readonly ResourceRow[]): void => this.settleWithdrawnQueuedForSessions(rows),
      reconcileHeldReceipts: (owner: ClientModel, scope: string, kind: 'session' | 'conversation'): void => this.reconcileHeldReceipts(owner, scope, kind),
      clearPendingDecisions: (): void => this.clearPendingDecisions(),
      reconcileMessageCopies: (): void => this.reconcileMessageCopies(),
      transcriptKey: (): string => this.transcriptKey,
      decisionsVisible: (): boolean => this.decisionsVisible,
      readInteractionSnapshot: (): Promise<Record<string, Object>[]> => this.readInteractionSnapshot(),
      refreshPhoneList: (kind: string, repo: HubRepository, generation: number, scope: string, force: boolean): Promise<void> => this.refreshPhoneList(kind, repo, generation, scope, force),
      syncSideViews: (): void => this.syncSideViews(),
      renderedMessages: (view?: ClientModel): ChatMessage[] => (view || this).renderedMessages,
      publishMessages: (view?: ClientModel): void => (view || this).publishMessages(),
      agentsDisplayKey: (hubId: string): string => this.agentsDisplayKey(hubId),
      context: (): common.UIAbilityContext | undefined => this.context,
      persistAgentsDisplayCache: (profileId: string): Promise<void> => this.persistAgentsDisplayCache(profileId),
      advanceAssistantSettingsRead: (): void => { this.assistantSettingsReadRev++; },
      refreshMainBackgroundProjection: (): void => this.refreshMainBackgroundProjection(),
      rawPendingInteractions: (): Record<string, Object>[] => this.rawPendingInteractions,
      pendingDecisionTarget: (): string => this.pendingDecisionTarget,
      rawPendingInteractionsLoaded: (): boolean => this.rawPendingInteractionsLoaded,
      clearPendingSeen: (key?: string): void => this.clearPendingSeen(key),
      echoedMessageIdsLower: (): Set<string> => this.echoedMessageIdsLower(),
      sendAttempts: (): Map<string, ChatSendFeedback> => this.sendAttempts,
      localMessages: (): ChatOutboxEntry[] => this.localMessages,
      feedbackChanged: (): void => this.feedbackChanged(),
      syncOutboxState: (): void => this.syncOutboxState(),
      completeLocalDelivery: (entry: ChatOutboxEntry, scope: string, repository?: HubRepository, generation?: number): Promise<void> => this.completeLocalDelivery(entry, scope, repository, generation),
      heldMessages: (row?: ResourceRow): HeldAgentMessage[] => this.heldMessages(row),
      computerStatusCache: (): BoundedLruMap<string, CachedComputerStatus> => this.computerStatusCache,
      setChatTotal: (value: SidebarChatTotal | undefined): void => { this.chatTotal = value; },
      setLocalMessages: (value: ChatOutboxEntry[]): void => { this.localMessages = value; }
    };
  }
}

export const client = new ClientModel();
