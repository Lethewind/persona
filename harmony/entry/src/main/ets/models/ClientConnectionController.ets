import { ReconnectEpochFence } from '../core/ReconnectEpochFence';
import type { LinkSwitchReason } from '../core/NetworkTelemetry';
import { PendingContinuationDraft, PhoneListRead, defaultClientTodosV2Prefs, executeColdStartStages, finalizeColdStartMetrics, parseAssistantLabsSeen } from './ClientBootstrap';
import type { ClientViewLease } from './ClientBootstrap';
import { BackgroundSeenStore } from '../core/BackgroundActivity';
import type { HubAccess } from '../core/HubAccess';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { AssistantViewModel } from './AssistantView';
import type { SshProxyLease } from './SshTunnel';
import type { PairingSshRoute } from './PairingSsh';
import { KnowledgeRecording } from './KnowledgeRecording';
import { deviceLook } from './DeviceLook';
import { storedPhoneInterfaceStyle } from '../core/PhoneInterfaceStyle';
import { initializeClientLanguage } from '../core/ClientLocale';
import { parseUnreadQuietDisplayState } from '../core/UnreadQuietRules';
import type { UnreadQuietDisplayState } from '../core/UnreadQuietRules';
import { ChatSendFeedback } from '../core/ChatSendFeedback';
import { dictationPreference } from '../platform/DictationPreference';
import { i18n } from '@kit.LocalizationKit';
import { DemoRepository } from './DemoRepository';
import { purgeFeedMemoryCacheForHub } from '../core/FeedCacheSync';
import { clearImagePreviews } from '../platform/NativePreview';
import { chatTrace } from '../core/ChatDiagnostics';
import { evaluateHubCompat, hubCompatFromErrorCode, hubCompatFromWsClose } from '../core/HubCompat';
import type { HubCompatState } from '../core/HubCompat';
import { replyTranslationStore } from './ReplyTranslationStore';
import { conversationTopicsStore } from './ConversationTopicsStore';
import { decodeInteractionDecision, firstBlockingDecision, outboundSenderErrorKey, parseInteractionReansweredEvent, parseResolutionInfo } from './InteractionDecision';
import { answeredViaToWire, parseAnsweredVia } from '../core/SupervisionFleet';
import { ChatAttachments } from './ChatAttachments';
import { nativeNotifications } from '../platform/NativeNotifications';
import { nativeLiveView } from '../platform/NativeLiveView';
import type { LiveViewPrefsStorage } from '../platform/NativeLiveView';
import { resolveManagerScope } from '../core/ScopePolicy';
import { SessionWorkspace } from './SessionWorkspace';
import { bundleManager, common } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { HubTransport, EndpointConfig, HttpFailure } from '../platform/HubTransport';
import type { DebugMockHubLaunch } from '../platform/DebugMockHubLaunch';
import { CredentialVault } from '../platform/CredentialVault';
import { LocalStore } from '../platform/LocalStore';
import { HubRepository } from './HubRepository';
import { savedPromptsConcernsManager } from '../core/SavedPrompts';
import { UIPlacementReads } from '../core/UIPlacementReads';
import { UI_PLACEMENTS_FEATURE } from '../core/UIPlacementsLegacyCompat';
import type { UIPlacementOwnerRef, UIPlacementPatch } from './UIPlacementsWire';
import { Wire, ResourceRow, Decision, HubProfile } from './Wire';
import { tr } from '../design/Strings';
import { MutationRecord, MutationStore } from './MutationStore';
import { TranscriptModel } from './TranscriptModel';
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
import type { RouteMeasurement, RouteSelection } from '../core/HubRouteSelection';
import { scopeKey } from '../core/Domain';
import { extractPublishedModules, parseStoredHubModules, serializeStoredHubModules } from '../core/XiaoYiActions';
import { COUNTS_VIEW_FEATURE, decodeStoredCountsViews, reduceCountsViews } from '../core/CountsView';
import { clearWidgetSnapshot } from '../platform/NativeFormSync';
import { assistantWatchesEventMatchesManager } from '../core/AssistantWatches';
import { OfflineOutboxQueue } from '../core/OfflineOutboxQueue';
import { ConfidentialVault } from '../platform/ConfidentialVault';
import type { ClientModel } from './ClientModel';
import type { ClientSessionStore } from './ClientSessionStore';

const CLIENT_CLOSEOUT_MARKDOWN_FEATURE: string = 'closeout.markdown.v1';
class LocalLiveViewPrefsStorage implements LiveViewPrefsStorage {
  private readonly store: LocalStore;
  constructor(store: LocalStore) { this.store = store; }
  get(key: string): Promise<string | undefined> { return this.store.get(key); }
  put(key: string, value: string): Promise<void> { return this.store.put(key, value); }
}

/** Live access to model-owned state; detached views can replace their repository and storage. */
export interface ClientConnectionHost {
  advanceConnection: () => number;
  pruneShareTargets: (keep: boolean, profile: HubProfile) => void;
  forgetShareTargets: (id: string) => void;
  clearLocalMessages: () => void;
  forgetHeldActions: (id: string) => void;
  invalidateInteractionReads: () => void;
  forgettingProfiles: () => Set<string>;
  workspaceNames: () => Map<string, string>;
  saveProfiles: () => Promise<void>;
  changePreferences: (action: () => Promise<void>) => Promise<void>;
  local: () => LocalStore;
  cleanupProfiles: () => Map<string, string>;
  centerRecheckTimer: () => number;
  foreground: () => boolean;
  retired: (view?: ClientModel) => boolean;
  sideViews: () => Set<ClientModel>;
  peerConnection: (view: ClientModel) => ClientConnectionController;
  vault: () => CredentialVault | undefined;
  repository: (view?: ClientModel) => HubRepository | undefined;
  connectHubSocket: (transport: HubTransport, hubId: string, owns: () => boolean, confirm: (() => boolean) | undefined, dialFailure: (cause: Error) => void) => Promise<boolean>;
  clearPendingDecisions: () => void;
  transcript: (view?: ClientModel) => TranscriptModel | undefined;
  reconnectTimer: () => number;
  reconnectPaused: () => boolean;
  pairingRequired: (view?: ClientModel) => boolean;
  views: () => Map<string, ClientModel>;
  stopReconnect: () => void;
  queueRefresh: (background?: boolean) => void;
  scheduleReconnect: () => void;
  cancelPendingRoute: () => (() => void) | undefined;
  context: () => common.UIAbilityContext | undefined;
  restoreCleanup: () => Promise<void>;
  debugWindow: () => ClientModel | undefined;
  retirePairing: (id: string) => void;
  retireViews: (id?: string) => void;
  captureViewPath: (path: string) => ClientViewLease;
  sshViewKey: (hub: string) => string;
  advanceNextSuggestionsRevision: () => void;
  advanceAssistantLabsRevision: () => void;
  advanceInterjectBackgroundRevision: () => void;
  offlineOutbox: () => OfflineOutboxQueue;
  cancelDraftTimer: () => void;
  clearPendingSeen: (key?: string) => void;
  placementReads: () => UIPlacementReads;
  privatePlacementReads: () => UIPlacementReads;
  closeTranscript: () => Promise<void>;
  sendAttempts: () => Map<string, ChatSendFeedback>;
  feedbackChanged: () => void;
  resetCollaborationRoles: () => void;
  resetWidgetMeetings: () => void;
  publishDirectory: () => void;
  countsViewsKey: (hubId: string) => string;
  agentsDisplayKey: (hubId: string) => string;
  restoreSnapshot: (generation: number, scope: string) => Promise<void>;
  connectionFailure: (error: Error) => void;
  applyCountsRosterReconcile: (hub: string) => void;
  flushNotification: () => Promise<void>;
  transcriptKey: () => string;
  event: (payload: string) => void;
  notifyModelSyncHooks: () => void;
  chatVisible: () => boolean;
  decisionsVisible: () => boolean;
  directoryParent: () => ClientModel | undefined;
  backgroundSeenStore: () => BackgroundSeenStore;
  clearMainBackgroundForHub: (hubId: string) => void;
  clearDelegatedState: () => void;
  forgetHooks: () => Set<(hubId: string, context: common.Context) => Promise<void>>;
  workspace: () => SessionWorkspace | undefined;
  dispatchDeviceEvent: (payload: string) => void;
  dispatchCallEvent: (type: string, data: Record<string, Object>) => void;
  eventListeners: () => Set<(payload: string, type: string) => void>;
  peerSessionStore: (view: ClientModel) => ClientSessionStore;
  connectPrivatePlacements: (hello: Record<string, Object>, repo: HubRepository, connectionCurrent: () => boolean) => void;
  hydrateSessionListAfterHello: (generation: number, scope: string) => Promise<void>;
  privatePlacementOwner: () => UIPlacementOwnerRef;
  refreshLoadedCollaborationRoles: (view?: ClientModel) => void;
  collaborationRolesManager: () => string;
  todoRead: () => PhoneListRead;
  refreshMainBackgroundProjection: () => void;
  keepDelegatedAnswer: (decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>) => void;
  rawPendingInteractions: () => Record<string, Object>[];
  inboxRead: () => PhoneListRead;
  resetMemoryTrimLevel: () => void;
  setCenterRecheckTimer: (value: number) => void;
  setForeground: (value: boolean) => void;
  setVault: (value: CredentialVault | undefined) => void;
  setRepository: (value: HubRepository | undefined) => void;
  setReconnectTimer: (value: number) => void;
  setReconnectPaused: (value: boolean) => void;
  setPairingRequired: (value: boolean) => void;
  setCancelPendingRoute: (value: (() => void) | undefined) => void;
  setContext: (value: common.UIAbilityContext | undefined) => void;
  setPublishedImageLimits: (value: Record<string, Object>) => void;
  setDemoRepository: (value: DemoRepository | undefined) => void;
  setPendingContinuationDraft: (value: PendingContinuationDraft | undefined) => void;
  setRawPendingInteractionsLoaded: (value: boolean) => void;
  setRawPendingInteractions: (value: Record<string, Object>[]) => void;
}

export class ClientConnectionController {
  // A reconnect replaces the transport, not the logical event subscription.
  // Never use a profile ID, credential or endpoint as the telemetry key.
  private static nextConnectionKey: number = 0;
  private connectionKey: number = ++ClientConnectionController.nextConnectionKey;
  private readonly fence = new ReconnectEpochFence();
  private liveSocket?: HubTransport;
  private readonly model: ClientModel;
  private readonly host: ClientConnectionHost;
  private readonly sessions: ClientSessionStore;
  private helloHub: string = '';
  private helloScope: string = '';
  private helloGeneration: number = -1;
  private helloVersion: string = '';
  private helloFeatures: string[] = [];
  private cachedDeviceId: string = '';
  private pairingProfiles: Set<string> = new Set();
  private forgetEpochs: Map<string, number> = new Map();
  private credentialWrites: Map<string, Promise<void>> = new Map();
  private pendingNotification: Record<string, Object> | undefined;
  private notificationEpoch: number = 0;
  private backgroundFlushers: Set<() => Promise<void>> = new Set();
  reconnectAttempt: number = 0;
  private centerRechecking: boolean = false;
  private routeCheckRevision: number = 0;
  private networkRouteRevision: number = 0;
  private routePreferences = new HubRoutePreferences();
  private routeProfileKey: string = '';
  private activeRouteProxied: boolean = false;

  constructor(model: ClientModel, host: ClientConnectionHost, sessions: ClientSessionStore) {
    this.model = model;
    this.host = host;
    this.sessions = sessions;
    this.fence.onInvalidateBuffer = (): void => this.invalidateBufferedPages();
  }

  private invalidateHistoryBuffer(resume: boolean): void {
    if (!this.transcript || !this.model.hasMoreMessages) return;
    // The prefetch promise is owned by the transcript. Closing it synchronously
    // retires the reducer and flushes its snapshot, leaving displayed rows in place.
    void this.host.closeTranscript();
    if (resume && this.foreground && this.model.connected) this.resumeSocketChat(true);
  }

  private invalidateBufferedPages(): void {
    const resume = !!this.liveSocket;
    this.invalidateHistoryBuffer(resume);
    for (const view of this.host.sideViews()) {
      if (!this.host.retired(view) && this.host.repository(view) === this.repository) {
        this.host.peerConnection(view).invalidateHistoryBuffer(resume);
      }
    }
  }

  private disconnect(): void {
    this.liveSocket = undefined;
    this.fence.advance();
    HubTransport.cancelSocketRecovery?.(this.connectionKey);
    this.model.connected = false;
  }

  private replaceLiveSocket(reason: LinkSwitchReason): void {
    if (!this.model.demo && this.model.connected) this.liveSocket?.beginReplacement?.(reason);
    this.liveSocket = undefined;
    this.fence.advance();
  }

  private get centerRecheckTimer(): number { return this.host.centerRecheckTimer(); }
  private set centerRecheckTimer(value: number) { this.host.setCenterRecheckTimer(value); }
  private get foreground(): boolean { return this.host.foreground(); }
  private set foreground(value: boolean) { this.host.setForeground(value); }
  private get vault(): CredentialVault | undefined { return this.host.vault(); }
  private set vault(value: CredentialVault | undefined) { this.host.setVault(value); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private set repository(value: HubRepository | undefined) { this.host.setRepository(value); }
  private get transcript(): TranscriptModel | undefined { return this.host.transcript(); }
  private get reconnectTimer(): number { return this.host.reconnectTimer(); }
  private set reconnectTimer(value: number) { this.host.setReconnectTimer(value); }
  private get reconnectPaused(): boolean { return this.host.reconnectPaused(); }
  private set reconnectPaused(value: boolean) { this.host.setReconnectPaused(value); }
  private get pairingRequired(): boolean { return this.host.pairingRequired(); }
  private set pairingRequired(value: boolean) { this.host.setPairingRequired(value); }
  private get cancelPendingRoute(): (() => void) | undefined { return this.host.cancelPendingRoute(); }
  private set cancelPendingRoute(value: (() => void) | undefined) { this.host.setCancelPendingRoute(value); }
  private get context(): common.UIAbilityContext | undefined { return this.host.context(); }
  private set context(value: common.UIAbilityContext | undefined) { this.host.setContext(value); }
  private set publishedImageLimits(value: Record<string, Object>) { this.host.setPublishedImageLimits(value); }
  private set demoRepository(value: DemoRepository | undefined) { this.host.setDemoRepository(value); }
  private set pendingContinuationDraft(value: PendingContinuationDraft | undefined) { this.host.setPendingContinuationDraft(value); }
  private set rawPendingInteractionsLoaded(value: boolean) { this.host.setRawPendingInteractionsLoaded(value); }
  private get rawPendingInteractions(): Record<string, Object>[] { return this.host.rawPendingInteractions(); }
  private set rawPendingInteractions(value: Record<string, Object>[]) { this.host.setRawPendingInteractions(value); }

  helloFeaturesList(includeNotify: boolean = !this.model.isDetached() && this.model.alerts): string[] {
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
    if (this.model.viewerRole !== 'answer_only') {
      extra.push('assistant_aside', 'session_side');
    }
    if (this.model.viewerRole === 'full') extra.push(UI_PLACEMENTS_FEATURE);
    for (const f of extra) {
      if (!features.includes(f)) features.push(f);
    }
    return features;
  }
  private hubModulesKey(hubId: string): string {
    return 'xiaoyi:' + scopeKey({ groupId: hubId, managerId: '' }) + ':hub-modules';
  }
  async renameWorkspace(profile: HubProfile, name: string): Promise<void> {
    if (!this.model.profiles.includes(profile) || this.host.forgettingProfiles().has(profile.id)) throw new Error('request_updated');
    const previous = this.host.workspaceNames().get(profile.id);
    const alias = name.trim();
    if (alias && alias !== profile.name) this.host.workspaceNames().set(profile.id, alias);
    else this.host.workspaceNames().delete(profile.id);
    try { await this.host.saveProfiles(); }
    catch (error) {
      if (this.model.profiles.includes(profile) && this.model.workspaceName(profile) === (alias || profile.name)) {
        if (previous) this.host.workspaceNames().set(profile.id, previous);
        else this.host.workspaceNames().delete(profile.id);
      }
      throw error as Error;
    }
  }
  private async saveCleanup(): Promise<void> {
    await this.host.changePreferences(async (): Promise<void> => {
      await this.host.local().put('hub-cleanup', JSON.stringify(Array.from(this.host.cleanupProfiles().entries())));
    });
    this.model.pendingCleanupCount = this.host.cleanupProfiles().size;
  }
  async restoreCleanup(): Promise<void> {
    const pendingCleanup = await this.host.local().get('hub-cleanup');
    if (pendingCleanup) {
      if (pendingCleanup.length > 65536) throw new Error('cleanup_incomplete');
      const pending = JSON.parse(pendingCleanup) as string[][];
      if (!Array.isArray(pending) || pending.length > 128) throw new Error('cleanup_incomplete');
      for (const pair of pending) {
        if (!Array.isArray(pair) || pair.length !== 2 || pair.some((value: string): boolean => typeof value !== 'string' || !value || value.length > 128 || /[\u0000-\u001f\u007f]/.test(value))) throw new Error('cleanup_incomplete');
        this.host.cleanupProfiles().set(pair[0], pair[1]);
      }
      this.model.pendingCleanupCount = this.host.cleanupProfiles().size;
    }
  }
  async retryCleanup(): Promise<void> {
    for (const id of Array.from(this.host.cleanupProfiles().keys())) { try { await this.model.forgetProfile(id); } catch (_) {} }
  }
  private async credentialChange(id: string, action: () => Promise<void>): Promise<void> {
    const previous = this.credentialWrites.get(id) || Promise.resolve();
    const work = previous.catch((): void => {}).then(action), tail = work.catch((): void => {});
    this.credentialWrites.set(id, tail);
    try { await work; } finally { if (this.credentialWrites.get(id) === tail) this.credentialWrites.delete(id); }
  }
  registerBackgroundFlush(flusher: () => Promise<void>): void { this.backgroundFlushers.add(flusher); }
  unregisterBackgroundFlush(flusher: () => Promise<void>): void { this.backgroundFlushers.delete(flusher); }
  flushBackgroundCallbacks(): Promise<void> {
    if (!this.backgroundFlushers.size) return Promise.resolve();
    const flushes = Array.from(this.backgroundFlushers.values()).map((flusher: () => Promise<void>): Promise<void> => flusher().catch((): void => {}));
    return Promise.all(flushes).then((): void => {});
  }
  activeRouteUrl(): string { return this.model.activeUrl || this.model.profile.baseUrl; }
  isUsingViaRoute(): boolean { return this.model.activeRouteVia; }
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
    const bearer = this.model.networkBearer;
    return bearer === 'wifi' || bearer === 'cellular' || bearer === 'ethernet' ? bearer : 'other';
  }
  private routeCandidates(profile: HubProfile): MeshRouteCandidate[] {
    const via = profile.hubId ? profile.viaAddresses || [] : [];
    const alternate = profile.hubId && (profile.pin || via.length > 0) ? profile.addresses : [];
    return buildMeshRouteCandidates(profile.baseUrl, alternate, via, profile.pin, profile.manualAddressOrder);
  }
  private canRecheckRoutes(): boolean {
    return this.foreground && this.model.networkOnline && !this.model.demo && !this.host.retired() && this.model.connected &&
      !this.activeRouteProxied && !!this.model.profile.hubId && !this.model.profile.manualAddressOrder &&
      ((!!this.model.profile.pin && this.model.profile.addresses.length > 0) || (this.model.profile.viaAddresses || []).length > 0) &&
      !(this.model.ssh.configuration?.enabled && this.model.ssh.configuration?.routePolicy === 'always');
  }
  private scheduleCenterRecheck(): void {
    this.clearCenterRecheckTimer();
    if (!this.canRecheckRoutes()) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    this.centerRecheckTimer = setTimeout((): void => {
      this.centerRecheckTimer = -1;
      if (this.model.owns(generation, scope)) {
        this.model.recheckPreferredRoute().catch((): void => {});
      }
    }, CENTER_RECHECK_MS);
  }
  hasInFlightRouteWrites(): boolean {
    return this.model.hasLocalSendInFlight() ||
      this.model.navigationSaving || this.model.sidebarVisibilitySaving ||
      this.model.unresolvedWrites.some((record: MutationRecord): boolean => record.state === 'pending') ||
      Array.from(this.host.sideViews().values()).some((view: ClientModel): boolean => !this.host.retired(view) && this.host.peerConnection(view).hasInFlightRouteWrites());
  }
  async recheckPreferredRoute(): Promise<boolean> {
    if (!this.canRecheckRoutes() || this.centerRechecking) return false;
    if (this.host.cleanupProfiles().has(this.model.profile.id) || this.pairingProfiles.size > 0 || this.hasInFlightRouteWrites()) {
      this.routePreferences.resetRecheck();
      this.scheduleCenterRecheck();
      return false;
    }
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), targetProfile = this.model.profile;
    const revision = this.routeCheckRevision, transport = this.routeTransport();
    const active = canonicalUrlKey(this.model.activeRouteUrl());
    const current = (): boolean => this.model.owns(generation, scope) && this.canRecheckRoutes() &&
      this.routeCheckRevision === revision && this.model.profile === targetProfile;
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
    const profile = this.model.profile, scope = this.model.scope(), key = canonicalUrlKey(route.url);
    const generation = this.model.connectionGeneration();
    let installed = false;
    const config = new EndpointConfig(route.url, profile.hubId, token, route.pin, profile.manager, [], undefined, access);
    const replacement = new HubTransport(config);
    // Publish the verified WebSocket itself, while the old route can still serve requests.
    return this.host.connectHubSocket(replacement, profile.hubId, (): boolean =>
      this.model.owns(generation, scope) && this.repository === repository && (!installed || repository.transport === replacement),
      (): boolean => {
        if (!current() || this.repository !== repository || this.host.cleanupProfiles().has(profile.id) ||
          this.pairingProfiles.size > 0 || this.hasInFlightRouteWrites()) {
          if (current()) this.routePreferences.resetRecheck();
          return false;
        }
        installed = true;
        this.replaceLiveSocket('route');
        // Side views can start reads as soon as the confirmed route is installed.
        replacement.reconnectFence = this.fence;
        repository.replaceTransport(replacement);
        this.host.clearPendingDecisions();
        this.model.releaseTerminal();
        this.transcript?.clearLive();
        this.model.activeUrl = route.url;
        this.model.activeRouteVia = route.isVia;
        this.routePreferences.prefer(transport, key);
        for (const view of this.host.sideViews()) {
          if (!this.host.retired(view) && this.host.repository(view) === repository) {
            this.host.transcript(view)?.clearLive();
            this.host.peerConnection(view).resumeSocketChat(true);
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
  stopReconnect(): void { if (this.reconnectTimer !== -1) clearTimeout(this.reconnectTimer); this.reconnectTimer = -1; this.stopCenterRecheck(); }
  scheduleReconnect(): void {
    if (this.model.error === 'cloudflare_access_required' || this.model.error === 'cloudflare_access_rejected') return;
    if (this.model.hubCompat === 'appTooOld') return;
    if (!this.foreground || this.model.demo || this.reconnectPaused || this.pairingRequired || !this.model.profile.id || this.host.cleanupProfiles().has(this.model.profile.id) || this.reconnectTimer !== -1 || this.pairingProfiles.size > 0) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), delay = Math.min(30000, 1000 * Math.pow(2, Math.min(5, this.reconnectAttempt++)));
    const ticket = this.fence.capture();
    const timer = setTimeout((): void => {
      if (this.reconnectTimer !== timer) return;
      this.reconnectTimer = -1;
      if (!this.fence.current(ticket)) return;
      if (this.foreground && this.model.owns(generation, scope) && !this.model.connected) this.reconnectNow();
    }, delay);
    this.reconnectTimer = timer;
  }
  private reconnectNow(reason: LinkSwitchReason = 'stalled'): void {
    if (this.model.connected) this.replaceLiveSocket(reason);
    const pending = this.model.selectProfile(this.model.profile, true);
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), ticket = this.fence.capture();
    pending.catch((error: Error): void => {
      if (this.model.owns(generation, scope) && this.fence.current(ticket)) this.failure(error);
    });
  }
  /**
   * Reacts immediately to OS network reachability (`netAvailable` / `netCapabilitiesChange`) and
   * NetworkBoostKit handover transitions instead of waiting out 30s backoff or 120s SSH direct polls.
   */
  handleNetworkResilienceEvent(kind: string, online: boolean, shouldReconnect: boolean, shouldProbeDirect: boolean, bearer: NetBearerKind | '' = ''): void {
    const previousTransport = this.routeTransport();
    const wasOnline = this.model.networkOnline;
    this.model.networkOnline = online;
    if (bearer) this.model.networkBearer = bearer;
    const networkChanged = online !== wasOnline || previousTransport !== this.routeTransport() || kind === 'handover_complete';
    if (networkChanged) {
      this.networkRouteRevision++;
      this.fence.advance();
      this.stopCenterRecheck();
      this.closePendingRoute();
    }
    for (const view of this.host.views().values()) {
      view.handleNetworkResilienceEvent(kind, online, shouldReconnect, shouldProbeDirect, bearer);
    }
    if (!online) return;
    if (this.host.retired() || !this.foreground || this.model.demo || !this.model.profile.id) return;
    if (shouldProbeDirect) {
      if (typeof this.model.ssh?.probeDirectNow === 'function') {
        this.model.ssh.probeDirectNow().catch((): boolean => false);
      }
    }
    if ((shouldReconnect || networkChanged) && !this.reconnectPaused && !this.pairingRequired &&
      this.model.hubCompat !== 'appTooOld' &&
      this.model.error !== 'cloudflare_access_required' && this.model.error !== 'cloudflare_access_rejected' &&
      !this.host.cleanupProfiles().has(this.model.profile.id) && this.pairingProfiles.size === 0) {
      this.reconnectAttempt = 0;
      // A socket that outlived a lost path may never get an OS close callback.
      const stalled = !wasOnline && shouldReconnect && !!this.liveSocket && !this.hasInFlightRouteWrites();
      if (!this.model.connected || stalled) {
        this.host.stopReconnect();
        this.reconnectNow();
      } else if (kind === 'handover_complete') {
        this.host.queueRefresh();
      }
    }
    if (networkChanged && this.canRecheckRoutes()) {
      this.scheduleCenterRecheck();
      this.model.recheckPreferredRoute().catch((): boolean => false);
    }
  }
  private applyHubCompatRejection(compat: HubCompatState, detail: string = ''): void {
    if (compat === 'ok') return;
    this.model.hubCompat = compat;
    if (compat === 'appTooOld') this.model.hubCompatNoticeDismissed = false;
    if (detail) this.model.hubCompatDetail = detail;
    this.model.error = compat === 'appTooOld' ? 'hub_compat_app_too_old' : 'hub_compat_hub_too_old';
    this.reconnectPaused = true;
    this.host.stopReconnect();
    this.stopCenterRecheck();
  }
  connectionFailure(error: Error): void {
    const code = error instanceof HttpFailure ? error.code : error.message;
    const compat = hubCompatFromErrorCode(code);
    if (compat) {
      this.applyHubCompatRejection(compat, error instanceof HttpFailure ? error.userMessage : '');
      return;
    }
    if (this.model.hubCompat === 'appTooOld') {
      this.model.error = 'hub_compat_app_too_old';
      this.reconnectPaused = true;
      this.host.stopReconnect();
      return;
    }
    if (['frame_too_large', 'message_too_large', 'response_too_large'].includes(code)) {
      this.model.error = 'hub_sync_too_large';
    } else if (['hub_identity_mismatch', 'hub_pin_mismatch', 'tls_pin_mismatch'].includes(code)) {
      const failedUrl = this.model.activeRouteUrl();
      const hasNonPrivateRoute = (this.model.profile.addresses || []).concat(this.model.profile.viaAddresses || [])
        .some((candidate: string): boolean => !!candidate && !isPrivateOrLanHost(candidate));
      if (failedUrl && isPrivateOrLanHost(failedUrl) && hasNonPrivateRoute) {
        this.model.error = 'offline';
        this.host.scheduleReconnect();
        return;
      }
      this.model.error = 'hub_identity_error';
    } else if (error instanceof HttpFailure && (error.status === 401 || error.status === 403)) {
      this.pairingRequired = error.status === 401;
      this.model.error = this.pairingRequired ? 'workspace_pair_again' : 'permission_denied';
    } else {
      this.model.error = 'offline';
      this.host.scheduleReconnect();
      return;
    }
    this.reconnectPaused = true;
    this.host.stopReconnect();
  }

  async openDebugMockHub(context: common.UIAbilityContext, probe: HubTransport, spec: DebugMockHubLaunch): Promise<void> {
    const profile = new HubProfile('debug-mock-hub', 'Mock Hub', spec.url);
    profile.debugMock = true;
    try {
      await this.host.local().open(context);
      if (this.host.retired()) { await this.host.local().close(); return; }
      const roster = Wire.parse(await probe.request('/api/v1/managers'));
      profile.manager = resolveManagerScope('', Wire.text(roster, 'default'),
        Wire.rows(roster, 'managers').map((row: Record<string, Object>): string => Wire.text(row, 'id')));
    } finally { this.cancelPendingRoute = undefined; probe.close(); }
    if (this.host.retired()) return;
    this.model.profile = profile;
    this.model.rosterDefaultId = profile.manager;
    this.fence.advance(this.model.scope());
    this.model.activeUrl = profile.baseUrl;
    const config = new EndpointConfig(profile.baseUrl, '', spec.token, '', profile.manager);
    config.debugLoopbackMock = true;
    const repo = new HubRepository(config, this.host.local());
    this.repository = repo;
    await repo.mutations?.load();
    if (this.host.retired()) return;
    // Wait for hello capabilities before the normal Assistant destination opens and requests its feed.
    const current = (): boolean => !this.host.retired() && this.repository === repo;
    await this.host.connectHubSocket(repo.transport, '', current, current, (error: Error): void => this.failure(error));
    if (current()) this.model.ready = true;
  }

  async initialize(context: common.UIAbilityContext): Promise<void> {
    if (!this.model.isDetached()) HubTransport.setDemoModeSource?.((): boolean => this.model.demo);
    const bootStart = Date.now();
    this.context = context;
    dictationPreference.load(context);
    this.model.ssh.initialize(context);
    this.vault = new CredentialVault(context);
    this.model.confidentialVault = new ConfidentialVault(context);
    const phase = await executeColdStartStages({
      openStore: (): Promise<void> => this.host.local().open(context),
      readQuestionCardHeight: (): Promise<string> => this.host.local().get('ui.questionCardHeight'),
      readPreferences: (): Promise<string> => this.host.local().get('preferences'),
      initializeNotifications: (): Promise<void> => nativeNotifications.initialize(context),
      readProfiles: (): Promise<string> => this.host.local().get('profiles'),
      restoreCleanup: (): Promise<void> => this.host.restoreCleanup(),
      openArchiveStore: (): Promise<void> => this.model.archiveStore.open(context).catch((): void => {}),
      warmBackgroundCaches: (): void => {
        if (!this.model.isDetached()) {
          nativeLiveView.initialize(context, new LocalLiveViewPrefsStorage(this.host.local())).catch((): void => {});
          replyTranslationStore.loadLocalPrefs(this.host.local()).catch((): void => {});
          this.model.localAiBridge.initialize(context).catch((): void => {});
        }
      }
    });
    const share = Number(phase.questionCardHeight);
    if (phase.questionCardHeight && Number.isFinite(share)) this.model.questionCardHeightShare = Math.max(0, Math.min(1, share));
    const preferences = Wire.parse(phase.preferencesRaw);
    this.model.appearance = Wire.number(preferences, 'appearance');
    const savedStyle = Wire.text(preferences, 'style', 'system');
    this.model.style = storedPhoneInterfaceStyle(savedStyle);
    this.model.alerts = Wire.bool(preferences, 'alerts', true); this.model.language = Wire.text(preferences, 'language', 'default');
    if (!['default', 'en-US', 'zh-CN', 'ja-JP'].includes(this.model.language)) this.model.language = 'default';
    if (!this.host.debugWindow()) {
      try { i18n.System.setAppPreferredLanguage(this.model.language); }
      catch (_) { /* Keep the saved in-app language even if the system rejects the preference. */ }
      initializeClientLanguage(this.model.language);
    }
    const saved = Wire.parse(phase.profilesRaw);
    this.model.profiles = Wire.rows(saved, 'profiles').map((item: Record<string, Object>): HubProfile => {
      const profile = new HubProfile(Wire.text(item, 'id'), Wire.text(item, 'name'), Wire.text(item, 'baseUrl'));
      const label = Wire.text(item, 'label');
      if (label) this.host.workspaceNames().set(profile.id, label);
      profile.addresses = Wire.strings(item, 'addresses'); profile.manualAddressOrder = Wire.bool(item, 'manualAddressOrder'); profile.viaAddresses = Wire.strings(item, 'viaAddresses'); profile.hubId = Wire.text(item, 'hubId'); profile.pin = Wire.text(item, 'pin'); profile.manager = Wire.text(item, 'manager');
      return profile;
    });
    this.model.ready = true;
    this.model.bootstrapMetrics = finalizeColdStartMetrics(
      phase.openMs,
      phase.parallelStageMs,
      0,
      Math.max(0, Date.now() - bootStart),
      phase.failedTasks
    );
    const profileSelectStart = Date.now();
    try {
      await this.model.retryCleanup();
      const active = Wire.text(saved, 'active');
      const profile = this.model.profiles.find((item: HubProfile): boolean => item.id === active) || this.model.profiles.find((item: HubProfile): boolean => !this.host.cleanupProfiles().has(item.id));
      if (profile) { if (this.foreground) await this.model.selectProfile(profile); else this.model.profile = profile; }
    } finally {
      const profileSelectMs = Math.max(0, Date.now() - profileSelectStart);
      const totalMs = Math.max(0, Date.now() - bootStart);
      this.model.bootstrapMetrics = finalizeColdStartMetrics(
        phase.openMs,
        phase.parallelStageMs,
        profileSelectMs,
        totalMs,
        phase.failedTasks
      );
      try {
        hilog.info(0x0000, 'PersonaBootstrap', 'coldStart open=%{public}dms parallel=%{public}dms select=%{public}dms total=%{public}dms',
          this.model.bootstrapMetrics.openMs, this.model.bootstrapMetrics.parallelStageMs, this.model.bootstrapMetrics.profileSelectMs, this.model.bootstrapMetrics.totalMs);
      } catch (_) { /* Diagnostics must not interrupt synchronization. */ }
    }
  }
  appBuildNumber(): number {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      return typeof info?.versionCode === 'number' && Number.isFinite(info.versionCode) ? info.versionCode : 0;
    } catch (_) {
      return 0;
    }
  }
  dismissHubCompatNotice(): void { this.model.hubCompatNoticeDismissed = true; }
  showHubCompatBanner(): boolean {
    return !this.model.demo && !!this.model.profile.id &&
      (this.model.hubCompat === 'appTooOld' || (this.model.hubCompat === 'hubTooOld' && !this.model.hubCompatNoticeDismissed));
  }
  async recheckHubCompatibility(): Promise<void> {
    if (this.host.retired() || this.model.demo || !this.model.profile.id) return;
    this.model.hubCompat = 'ok';
    this.model.hubCompatDetail = '';
    this.model.hubCompatNoticeDismissed = false;
    this.reconnectPaused = false;
    await this.model.selectProfile(this.model.profile, true);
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
      const localExisting = (await this.host.local().get('device:id')).trim();
      if (localExisting) {
        this.cachedDeviceId = localExisting;
        return localExisting;
      }
    } catch (_) {}
    if (this.model.demo) {
      this.cachedDeviceId = 'demo-device';
      return this.cachedDeviceId;
    }
    let generated: string;
    try { generated = util.generateRandomUUID(true); }
    catch (error) { throw error as Error; }
    this.cachedDeviceId = generated;
    if (this.context) {
      try {
        const store = await preferences.getPreferences(this.context, 'persona.device-features');
        store.putSync('device_id', generated);
        await store.flush();
      } catch (_) {}
    }
    try { await this.host.local().put('device:id', generated); } catch (_) {}
    return generated;
  }
  verifiedServerVersion(feature: string): string {
    return this.model.connected && !!this.helloHub && this.helloHub === this.model.profile.hubId &&
      this.model.owns(this.helloGeneration, this.helloScope) && this.helloFeatures.includes(feature) ? this.helloVersion : '';
  }
  failure(error: Error): void {
    // Reads cancelled by a rejected socket must not replace the reason already shown for this connection.
    if (!this.model.connected && this.reconnectPaused && this.model.error &&
      !(error instanceof HttpFailure && (error.resultUnknown || error.resultPending))) return;
    if (error instanceof HttpFailure) {
      if (error.status === 409) {
        const compat = hubCompatFromErrorCode(error.code);
        if (compat) {
          this.applyHubCompatRejection(compat, error.userMessage);
          if (compat === 'appTooOld') {
            this.model.connected = false;
            this.repository?.close();
          }
          return;
        }
      }
      if (['secret_handoff_elsewhere', 'secret_run_env_elsewhere', 'secret_run_card_only', 'secret_handoff_card_only', 'outbound_card_only'].includes(error.code)) {
        this.model.error = error.userMessage || error.code; return;
      }
      const senderErr = outboundSenderErrorKey(error.status, error.code, error.rawBody, error.message);
      if (senderErr) {
        this.model.error = senderErr; return;
      }
      if (error.code === 'cloudflare_access_required' || error.code === 'cloudflare_access_rejected') {
        this.host.stopReconnect(); this.model.error = error.resultUnknown ? 'result_unknown' : error.code; return;
      }
      if (error.status === 401 || error.status === 403) this.host.stopReconnect();
      if (error.status === 401) { this.pairingRequired = true; this.reconnectPaused = true; }
      this.model.error = error.resultPending ? 'pending' : error.userMessage ? error.userMessage : error.resultUnknown ? 'result_unknown' : error.code === 'response_too_large' ? 'hub_sync_too_large' : error.status === 401 ? 'welcome' :
        error.status === 403 ? 'permission_denied' : error.status === 409 || error.status === 410 ? 'request_updated' : 'failed';
    } else {
      const localErr = outboundSenderErrorKey(0, '', '', error.message);
      this.model.error = localErr ? localErr : ['offline', 'pending_action'].includes(error.message) ? error.message : 'failed';
    }
  }
  async saveProfiles(): Promise<void> {
    if (this.model.isDetached()) return;
    const profiles = this.model.profiles.map((p: HubProfile): Record<string, Object> => Wire.payload(
      ['id', 'name', 'baseUrl', 'addresses', 'viaAddresses', 'hubId', 'pin', 'manager', 'label', 'manualAddressOrder'],
      [p.id, p.name, p.baseUrl, p.addresses, p.viaAddresses || [], p.hubId, p.pin, p.manager, this.host.workspaceNames().get(p.id) || '', p.manualAddressOrder]));
    await this.host.local().put('profiles', JSON.stringify({ profiles: profiles, active: this.model.profile.id }));
  }
  async useEndpoint(config: EndpointConfig, name: string, admit?: () => boolean, route?: PairingSshRoute): Promise<void> {
    if (this.host.forgettingProfiles().has(config.hubId) || this.host.cleanupProfiles().has(config.hubId)) throw new Error('pending_action');
    if (!this.vault) throw new Error('storage_unavailable');
    if (this.pairingProfiles.size > 0) throw new Error('pending_action');
    if (admit && !admit()) throw new Error('request_updated');
    this.pairingProfiles.add(config.hubId); this.host.stopReconnect();
    try {
    this.host.retirePairing(config.hubId);
    this.host.retireViews(config.hubId);
    if (this.model.profile.id === config.hubId) this.model.ssh.stop();
    const epoch = this.forgetEpochs.get(config.hubId) || 0, vault = this.vault;
    const current = (): boolean => epoch === (this.forgetEpochs.get(config.hubId) || 0) && !this.host.forgettingProfiles().has(config.hubId) && (!admit || admit());
    let previous: string | null = null, written = false;
    let previousAccess: HubAccess | undefined;
    let settleRoute: ((committed: boolean) => Promise<void>) | undefined;
    const rollback = async (): Promise<void> => {
      let installedAccess: HubAccess | undefined;
      const installed = await vault.get(config.hubId, (value: HubAccess | undefined): void => { installedAccess = value; });
      if (installed !== config.token || (config.access ? !config.access.equals(installedAccess) : !!installedAccess)) return;
      if (previous && epoch === (this.forgetEpochs.get(config.hubId) || 0) && !this.host.forgettingProfiles().has(config.hubId)) await vault.put(config.hubId, previous, previousAccess);
      else await vault.remove(config.hubId);
    };
    await this.credentialChange(config.hubId, async (): Promise<void> => {
      if (!current()) throw new Error('request_updated');
      previous = await vault.get(config.hubId, (value: HubAccess | undefined): void => { previousAccess = value; }); if (!current()) throw new Error('request_updated');
      try {
        if (route) {
          this.host.local().allowHub(config.hubId);
          const state = this.host.captureViewPath(this.host.sshViewKey(config.hubId));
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
    this.model.retireHubConnections(config.hubId);
    const profile = new HubProfile(config.hubId, name, config.baseUrl);
    profile.addresses = config.alternateUrls?.slice() || []; profile.viaAddresses = config.viaUrls?.slice() || []; profile.hubId = config.hubId; profile.pin = config.pin; profile.manager = config.managerId;
    this.model.profiles = this.model.profiles.filter((item: HubProfile): boolean => item.id !== profile.id).concat([profile]);
    if (settleRoute) await settleRoute(true);
    await this.model.selectProfile(profile);
    } finally {
      this.pairingProfiles.delete(config.hubId);
      if (!this.model.connected) this.host.scheduleReconnect();
    }
  }
  async selectProfile(profile: HubProfile, preserve: boolean = false, notification: boolean = false): Promise<void> {
    if (this.host.retired() || this.host.forgettingProfiles().has(profile.id) || this.host.cleanupProfiles().has(profile.id)) throw new Error('pending_action');
    if (!this.model.isDetached() && this.model.profile.id && (this.model.profile.id !== profile.id || this.model.profile.manager !== profile.manager)) this.host.retireViews();
    if (!notification && this.pendingNotification && (Wire.text(this.pendingNotification, 'profile') !== profile.id || Wire.text(this.pendingNotification, 'manager') !== profile.manager)) {
      this.pendingNotification = undefined; this.notificationEpoch++;
    }
    if (this.model.demo) {
      void this.model.clearOnDemo();
    }
    this.host.local().allowHub(profile.id); ChatAttachments.allowHub(profile.hubId || profile.id);
    this.model.archiveStore.allowHub(profile.id);
    this.model.localAiBridge.allowHub(profile.id);
    if (profile.hubId && profile.hubId !== profile.id) this.model.localAiBridge.allowHub(profile.hubId);
    this.host.offlineOutbox().allowScope(scopeKey({ groupId: profile.id, managerId: profile.manager }));
    this.model.ssh.stop(); this.host.stopReconnect(); this.host.cancelDraftTimer(); this.host.clearPendingSeen(); const keep = preserve && profile.id === this.model.profile.id && profile.manager === this.model.profile.manager;
    const sameHub = !this.model.demo && profile.id === this.model.profile.id && profile.hubId === this.model.profile.hubId;
    if (!sameHub || profile.manager !== this.model.profile.manager) {
      this.disconnect();
      if (!sameHub) this.fence.advance('');
    } else if (this.liveSocket) this.replaceLiveSocket('config');
    const routeProfileKey = JSON.stringify([profile.id, profile.hubId, profile.manager]);
    if (profile.pin !== this.model.profile.pin) this.routePreferences = new HubRoutePreferences();
    if (this.routeProfileKey !== routeProfileKey) {
      this.connectionKey = ++ClientConnectionController.nextConnectionKey;
      this.routeProfileKey = routeProfileKey;
      this.routePreferences = new HubRoutePreferences();
    }
    this.reconnectPaused = false; this.pairingRequired = false;
    if (!keep) { this.reconnectAttempt = 0; this.sessions.resetArchives(); }
    this.host.pruneShareTargets(keep, profile);
    this.sessions.invalidateTodayTokens();
    const saved = this.model.persistDraft(); const flushed = this.flushBackgroundCallbacks();
    const generation = this.host.advanceConnection(); const selection = this.model.selected;
    this.model.navigationSaving = false;
    this.model.sidebarVisibilitySaving = false;
    this.model.sidebarVisibilityError = '';
    this.host.placementReads().disconnect();
    this.host.privatePlacementReads().disconnect();
    if (profile.id !== this.model.profile.id || profile.hubId !== this.model.profile.hubId) this.model.publicPlacementRead = undefined;
    this.closePendingRoute();
    this.host.closeTranscript(); this.model.releaseTerminal(); this.repository?.close(); this.repository = undefined;
    this.host.sendAttempts().clear(); this.host.feedbackChanged();
    const previousHub = this.sessions.activeHubKey();
    this.model.profile = profile; this.model.activeUrl = profile.baseUrl; this.model.activeRouteVia = false; this.activeRouteProxied = false;
    const scope = this.model.scope(); this.model.connected = false;
    const selectionTicket = this.fence.advance(scope);
    const selected = (): boolean => this.model.owns(generation, scope) && this.fence.current(selectionTicket);
    this.host.resetCollaborationRoles();
    this.host.clearPendingDecisions();
    this.model.unresolvedWrites = []; this.model.operationState = '';
    if (!keep) {
      this.sessions.resetNavigation('unknown', true);
      this.model.todayTokens = 0;
      this.host.resetWidgetMeetings();
      this.model.questionReadsBook.reset();
      this.model.questionReadsRevision++;
      this.model.rosterDefaultId = '';
      this.model.mainId = '';
      this.model.mainMachineId = '';
      this.model.features = [];
      this.model.rememberedHubModules = null;
      this.sessions.resetDisplayState(false);
      this.publishedImageLimits = {};
      this.model.managers = [];
      this.model.pushGradingEnabled = undefined;
      this.model.error = '';
      this.model.hubCompat = 'ok';
      this.model.hubCompatNoticeDismissed = false;
      this.model.hubCompatDetail = '';
      if (!this.model.isDetached()) replyTranslationStore.resetAll();
    }
    void this.sessions.loadBotmuxDisplayMode();
    if (!keep && previousHub !== this.sessions.activeHubKey()) { this.model.countsViews = {}; this.model.countsRevision++; }
    this.model.demo = false; this.demoRepository = undefined;
    this.model.nextSuggestionsValue = null;
    this.model.nextSuggestionsLoaded = false;
    this.model.nextSuggestionsSaving = false;
    this.model.nextSuggestionsError = '';
    this.host.advanceNextSuggestionsRevision();
    if (!keep) {
      this.model.todosV2Prefs = defaultClientTodosV2Prefs();
      this.model.labsSeen = null; this.model.todosV2Saving = false; this.model.todosV2Error = '';
      this.model.timelineHighlights = false;
      this.model.timelineHighlightsSupported = false;
      this.model.timelineHighlightsSaving = false;
      this.model.timelineHighlightsConflict = false;
      this.model.timelineHighlightsError = '';
      this.model.timelineHighlightsEventConversation = '';
      this.model.timelineHighlightsRevision++;
      this.model.dictationTranscriptionMode = ''; this.model.dictationTranscriptionExtension = ''; this.model.dictationTranscriptionReady = false;
      this.model.interjectBackground = false;
      this.model.interjectBackgroundSupported = false;
      this.model.interjectBackgroundSaving = false;
      this.model.interjectBackgroundError = '';
      this.host.advanceInterjectBackgroundRevision();
      this.model.intelligentUIV1 = false;
      this.model.intelligentUIV1Supported = false;
      this.model.intelligentUIV1Saving = false;
      this.model.intelligentUIV1Conflict = false;
      this.model.intelligentUIV1Error = '';
      this.model.visualAnswersDensity = 'auto';
      this.model.visualAnswersDensitySupported = false;
      this.model.visualAnswersDensitySaving = false;
      this.model.visualAnswersDensityConflict = false;
      this.model.visualAnswersDensityError = '';
      this.model.assistantSettingsRevision++; this.host.advanceAssistantLabsRevision();
    }
    this.model.namingAgentKeys = [];
    if (!keep) { this.model.sessionsReady = false; this.model.sessions = []; this.model.machines = []; this.model.conversations = []; this.model.todos = []; this.model.inbox = []; this.model.knowledge = []; this.model.messages = []; } this.model.selected = keep ? selection : new ResourceRow(); this.model.draftLoading = false;
    if (!keep && !this.model.isDetached()) { this.model.directoryReady = false; this.model.directoryLoading = false; this.model.directoryUnavailable = 0; this.model.directoryUnavailableHubs = []; this.host.publishDirectory(); }
    if (!keep) { this.model.draft = ''; this.model.sourceContext = ''; this.model.draftRevision = ''; this.host.clearLocalMessages(); this.model.offlineQueueItems = []; this.model.offlineQueueOptIn = false; this.model.offlineQueueBusy = false; }
    await Promise.all([saved, flushed]); if (!selected()) return;
    const ownerId = profile.id;
    const displayRevAtStart = this.sessions.agentsDisplayRevision;
    const hubKey = this.sessions.activeHubKey();
    const shouldLoadCounts = !this.model.isDetached() && !!hubKey && !this.model.countsViews[hubKey];
    const profileReads = await Promise.allSettled([
      this.host.local().get(this.hubModulesKey(ownerId)),
      shouldLoadCounts ? this.host.local().get(this.host.countsViewsKey(hubKey)) : Promise.resolve(''),
      this.host.local().get('agents-introduced-unread-hint-dismissed'),
      this.host.local().get(this.host.agentsDisplayKey(ownerId))
    ]);
    if (!selected() || ownerId !== this.model.profile.id) return;
    const displayRes = profileReads[3] as PromiseSettledResult<string>;
    if (displayRes.status === 'fulfilled' && displayRes.value &&
        !this.sessions.anyDisplaySettingSaving() && displayRevAtStart === this.sessions.agentsDisplayRevision) {
      try {
        const p = Wire.parse(displayRes.value);
        if (typeof p['use_herdr_tab_name'] === 'boolean') {
          this.model.useHerdrTabName = p['use_herdr_tab_name'] === true;
          this.model.agentsDisplaySupported = true;
        }
        if (typeof p['keep_seen_unread'] === 'boolean') {
          this.model.keepSeenUnread = p['keep_seen_unread'] === true;
          this.model.keepSeenUnreadSupported = true;
        }
        if (typeof p['hide_agent_introduced_unread'] === 'boolean') {
          this.model.broadHideAgentIntroducedUnread = p['hide_agent_introduced_unread'] === true;
          this.model.hideAgentIntroducedUnreadSupported = true;
        }
        const cachedQuiet = parseUnreadQuietDisplayState(p);
        const curQuiet = this.sessions.unreadQuietDisplayStateView();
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
        this.sessions.applyUnreadQuietState(ownerId, mergedQuiet);
        if (typeof p['show_botmux'] === 'boolean') {
          this.model.showBotmux = p['show_botmux'] === true;
          this.model.showBotmuxSupported = true;
        }
        if (typeof p['turn_changes_shown'] === 'boolean' && this.model.turnChangesShown === null && !this.model.turnChangesUnsupported) {
          this.model.turnChangesShown = p['turn_changes_shown'] === true;
        }
      } catch (_) {}
    }
    const hubModulesRes = profileReads[0] as PromiseSettledResult<string>;
    const countsRes = profileReads[1] as PromiseSettledResult<string>;
    const hintRes = profileReads[2] as PromiseSettledResult<string>;
    if (hubModulesRes.status === 'fulfilled') {
      try { this.model.rememberedHubModules = parseStoredHubModules(hubModulesRes.value); } catch (_) { this.model.rememberedHubModules = null; }
    } else {
      this.model.rememberedHubModules = null;
    }
    if (shouldLoadCounts && countsRes.status === 'fulfilled' && countsRes.value) {
      try {
        const decodedCounts = decodeStoredCountsViews(countsRes.value, hubKey);
        if (decodedCounts[hubKey]) {
          this.model.countsViews = decodedCounts;
          this.model.countsRevision++;
        }
      } catch (_) {}
    }
    if (hintRes.status === 'fulfilled' && hintRes.value === '1') {
      this.model.agentIntroducedUnreadHintDismissed = true;
    }
    await this.host.saveProfiles(); if (!selected() || !this.foreground) return;
    let access: HubAccess | undefined;
    const token = await this.vault?.get(profile.id, (value: HubAccess | undefined): void => { access = value; });
    if (!selected()) return;
    if (!token) { this.model.error = 'workspace_pair_again'; this.pairingRequired = true; this.reconnectPaused = true; return; }
    const restore = !keep || !this.model.sessionsReady;
    if (profile.manager && restore) await this.host.restoreSnapshot(generation, scope);
    let proxy: SshProxyLease | undefined;
    const networkRevision = this.networkRouteRevision, transport = this.routeTransport();
    let activeAddress = profile.baseUrl;
    let activePin = candidateTlsPin(profile.pin, false, profile.baseUrl);
    let activeIsVia = false;
    let automaticRoute = false;
    // The SSH watcher is registered before the roster probe creates the socket.
    // Bind it once to this selection's socket, never to a later same-profile route.
    let routeSocket: HubTransport | undefined;
    const ownsRoute = (): boolean => this.model.owns(generation, scope) && this.foreground && routeSocket !== undefined &&
      this.liveSocket === routeSocket && this.repository?.transport === routeSocket;
    const current = (): boolean => selected() && this.foreground && this.networkRouteRevision === networkRevision;
    try {
      await this.model.ssh.bind(this.model, (): boolean => this.foreground && !this.host.retired() && !this.host.forgettingProfiles().has(profile.id));
      if (!current()) return;
      const candidates = this.routeCandidates(profile);
      const allowAutomatic = !profile.manualAddressOrder && candidates.length > 1;
      const direct = async (required: boolean, admit: () => boolean, bearer: HubRouteTransport): Promise<MeshRouteCandidate> => {
        if (candidates.length === 1 && !required) return candidates[0];
        const ordered = allowAutomatic ? this.routePreferences.order(bearer, candidates) : candidates;
        const eligible = allowAutomatic ? ordered.filter((route: MeshRouteCandidate): boolean =>
          !this.routePreferences.isDeferred(bearer, canonicalUrlKey(route.url))) : ordered;
        const result = await Pairing.selectRoutes(eligible.length ? eligible : ordered, profile.hubId,
          profile.manualAddressOrder, admit, access).catch(async (error: Error): Promise<RouteSelection<PairingTarget>> => {
          if (!admit() || !eligible.length || eligible.length === ordered.length) throw error;
          const deferred = ordered.filter((route: MeshRouteCandidate): boolean => !eligible.includes(route));
          return Pairing.selectRoutes(deferred, profile.hubId, false, admit, access);
        });
        if (allowAutomatic && admit()) this.routePreferences.observe(bearer, this.routeSamples(result.attempts));
        if (!result.winner) throw new Error('hub_unavailable');
        return result.winner;
      };
      const config = this.model.ssh.configuration, policy = config?.enabled ? config.routePolicy : 'legacy';
      let chosen: MeshRouteCandidate | undefined;
      if (policy === 'fallback') {
        try { chosen = await direct(true, current, transport); }
        catch (error) {
          if (!current()) return;
          proxy = await this.model.ssh.acquire(current);
          if (!proxy) throw error as Error;
          // The tunnel serializes probes. A retained socket can probe again
          // after a bearer change, but only a fresh success can renew its ticket.
          let restoreTicket = selectionTicket;
          this.model.ssh.watchDirect(async (): Promise<string> => {
            const ticket = this.fence.capture();
            const admit = (): boolean => ownsRoute() && this.fence.current(ticket);
            if (!admit()) throw new Error('request_updated');
            const route = await direct(true, admit, this.routeTransport());
            if (!admit()) throw new Error('request_updated');
            restoreTicket = ticket;
            return route.url;
          }, (): boolean => {
            if (!ownsRoute() || !this.fence.current(restoreTicket)) return false;
            this.reconnectNow('route');
            return true;
          });
        }
      } else {
        try { proxy = await this.model.ssh.acquire(); }
        catch (error) { if (policy !== 'always' || !current()) throw error as Error; }
        if (!proxy) chosen = await direct(policy === 'always', current, transport);
      }
      if (!current()) return;
      if (!proxy && (policy === 'always' || policy === 'fallback')) this.model.ssh.usingDirectAddress();
      if (chosen) {
        activeAddress = chosen.url; activePin = chosen.pin; activeIsVia = chosen.isVia;
        automaticRoute = allowAutomatic;
      } else if (proxy) {
        activePin = profile.pin;
      }
      this.model.activeUrl = activeAddress;
      this.model.activeRouteVia = activeIsVia;
      this.activeRouteProxied = !!proxy;
    } catch (error) { if (current()) this.host.connectionFailure(error as Error); return; }
    if (!current()) return;
    const routeKey = canonicalUrlKey(activeAddress);
    const dialFailure = (error: Error): void => {
      const compatCode = error instanceof HttpFailure ? hubCompatFromErrorCode(error.code) : hubCompatFromErrorCode(error.message);
      if (compatCode || this.model.hubCompat === 'appTooOld') {
        this.host.connectionFailure(error);
        return;
      }
      if (automaticRoute && current()) {
        this.routePreferences.defer(transport, routeKey);
        if (this.routeCandidates(profile).some((route: MeshRouteCandidate): boolean =>
          !this.routePreferences.isDeferred(transport, canonicalUrlKey(route.url)))) {
          this.model.error = 'offline';
          this.host.scheduleReconnect();
          return;
        }
      }
      this.host.connectionFailure(error);
    };
    let defaultOwner = '';
    const probe = new HubTransport(new EndpointConfig(activeAddress, profile.hubId, token, activePin, '', [], proxy, access));
    try {
      const roster = Wire.parse(await probe.request('/api/v1/managers'));
      if (!current()) return;
      defaultOwner = Wire.text(roster, 'default'); this.model.rosterDefaultId = defaultOwner;
      const managerId = resolveManagerScope(profile.manager, defaultOwner, Wire.rows(roster, 'managers').map((item: Record<string, Object>): string => Wire.text(item, 'id')));
      if (managerId !== profile.manager) {
        const canonical = new HubProfile(profile.id, profile.name, profile.baseUrl);
        canonical.manualAddressOrder = profile.manualAddressOrder;
        canonical.addresses = profile.addresses.slice(); canonical.viaAddresses = (profile.viaAddresses || []).slice(); canonical.hubId = profile.hubId; canonical.pin = profile.pin; canonical.manager = managerId;
        this.model.profiles = this.model.profiles.map((item: HubProfile): HubProfile => item.id === canonical.id ? canonical : item);
        await this.model.selectProfile(canonical); return;
      }
      this.model.managers = Wire.rows(roster, 'managers').map((item: Record<string,Object>): ResourceRow => ResourceRow.from(item,'manager'));
      this.host.applyCountsRosterReconcile(this.sessions.activeHubKey());
    } catch (error) {
      if (!current()) return;
      // A hub without manager support has one legacy scope. Never downgrade a named manager.
      if (!(error instanceof HttpFailure && error.status === 404 && !profile.manager)) { dialFailure(error as Error); return; }
    } finally { probe.close(); }
    if (!profile.manager && restore) await this.host.restoreSnapshot(generation, scope);
    if (!current()) return;
    const config = new EndpointConfig(activeAddress, profile.hubId, token, activePin, profile.manager, [], proxy, access);
    const repository = new HubRepository(config, this.host.local(), (): void => { if (this.model.owns(generation, scope)) this.model.unresolvedWrites = this.repository?.mutations?.blocked() || []; }, defaultOwner);
    if (!automaticRoute) this.repository = repository;
    await repository.mutations?.load(); if (!current()) { repository.close(); return; }
    this.model.unresolvedWrites = repository.mutations?.blocked() || [];
    const confirm = (): boolean => {
      if (!current()) return false;
      this.repository = repository;
      this.routePreferences.prefer(transport, routeKey);
      return true;
    };
    const socket = repository.transport;
    routeSocket = socket;
    await this.host.connectHubSocket(socket, profile.hubId, (): boolean =>
      this.model.owns(generation, scope) && repository.transport === socket,
      automaticRoute ? confirm : undefined, (error: Error): void => {
        if (current()) dialFailure(error);
      });
    if (selected()) await this.host.flushNotification();
  }
  connectHubSocket(transport: HubTransport, hubId: string, owns: () => boolean,
    confirm: (() => boolean) | undefined, dialFailure: (cause: Error) => void): Promise<boolean> {
    return new Promise<boolean>((resolve: (value: boolean | PromiseLike<boolean>) => void): void => {
      const scope = this.model.scope();
      // A probe may validate its hello against the live floor, but its own
      // HTTP requests must not publish watermarks before route confirmation.
      const fence = this.fence;
      if (!confirm) transport.reconnectFence = fence;
      let ticket = fence.capture();
      let confirmed = !confirm, closed = false, onlineSince = 0, readyPublished = false, timer = -1;
      // A path observation retires pending dials and reads, not the still-live
      // admitted socket. Its next frame is new work, unlike a queued dial result.
      const current = (): boolean => owns() && scope === this.model.scope() &&
        (readyPublished ? this.liveSocket === transport : fence.current(ticket));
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
        if (!current()) return;
        if (this.liveSocket === transport) {
          this.liveSocket = undefined;
          fence.advance();
        }
        const traceKey = this.host.transcriptKey() || this.model.target();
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
            this.model.connected = false;
            this.helloGeneration = -1;
            this.applyHubCompatRejection(rejectedCompat);
            this.publishConnectionState();
            chatTrace.noteLinkShown(traceKey, 'failed');
          } else {
            dialFailure(cause);
          }
        } else {
          this.model.connected = false;
          this.host.placementReads().disconnect();
          this.host.privatePlacementReads().disconnect();
          this.helloGeneration = -1;
          if (!rejectedCompat && this.model.hubCompat !== 'appTooOld') this.model.hubCompat = 'ok';
          this.stopCenterRecheck();
          // Keep backing off across short-lived sockets.
          if (onlineSince && Date.now() - onlineSince >= 30000) this.reconnectAttempt = 0;
          this.transcript?.clearLive(); this.transcript?.pauseAutoRetry();
          this.host.clearPendingDecisions(); this.model.releaseTerminal();
          if (rejectedCompat) {
            this.applyHubCompatRejection(rejectedCompat);
          } else {
            this.host.connectionFailure(cause);
          }
          this.publishConnectionState();
          chatTrace.noteLinkShown(traceKey, 'failed');
        }
      };
      const ready = (): void => {
        if (closed || readyPublished) return;
        if (!current()) { cancel(); return; }
        transport.reconnectFence = fence;
        this.liveSocket = transport;
        readyPublished = true;
        onlineSince = Date.now();
        finish(true);
        const traceKey = this.host.transcriptKey() || this.model.target();
        chatTrace.noteLink(traceKey, 'connected');
        this.hubSocketReady();
        chatTrace.noteLinkShown(traceKey, 'connected');
      };
      this.cancelPendingRoute = cancel;
      if (confirm) {
        timer = setTimeout((): void => {
          failed(new Error('hub_unavailable'));
          transport.close();
        }, 10000);
      }
      transport.connect((payload: string): void => {
        if (closed) return;
        if (!current()) { cancel(); return; }
        const parsedFrame = Wire.parse(payload);
        const writer = parsedFrame['writer_epoch'];
        if (readyPublished) ticket = fence.capture();
        if (!fence.accepts(ticket, writer)) {
          if (parsedFrame['type'] === 'hello') { failed(new Error('request_updated')); transport.close(); }
          return;
        }
        const frameType = Wire.text(parsedFrame, 'type');
        const frameErrorCompat = frameType === 'error' ? hubCompatFromErrorCode(Wire.text(parsedFrame, 'code')) : undefined;
        let frameHelloCompat: HubCompatState | undefined = undefined;
        if (frameType === 'hello') {
          const evaluated = evaluateHubCompat({
            protocol: Wire.has(parsedFrame, 'protocol') ? Wire.number(parsedFrame, 'protocol', 0) : undefined,
            min_client_protocol: Wire.has(parsedFrame, 'min_client_protocol') ? Wire.number(parsedFrame, 'min_client_protocol', 0) : undefined,
            min_app_build: Wire.has(parsedFrame, 'min_app_build') ? Wire.number(parsedFrame, 'min_app_build', 0) : undefined
          }, this.model.appBuildNumber());
          if ((!Wire.text(parsedFrame, 'hub_id') && evaluated !== 'ok') || evaluated === 'appTooOld') {
            frameHelloCompat = evaluated;
          }
        }
        if (frameErrorCompat) socketRejectedCompat = frameErrorCompat;
        else if (frameHelloCompat) socketRejectedCompat = frameHelloCompat;
        if (!confirmed) {
          if (!resolveHelloHubIdentity(payload, hubId).valid) {
            if (frameHelloCompat || frameErrorCompat) {
              this.host.event(payload);
            }
            return;
          }
          if (!confirm?.()) { cancel(); return; }
          confirmed = true;
          ticket = fence.capture();
          ready();
        }
        if (!fence.admit(ticket, writer)) return;
        this.host.event(payload);
      }, (state: string, cause?: Error): void => {
        if (state === 'offline' || state === 'closed') failed(cause || new Error('offline'));
        else if (state === 'connecting' && current() && !closed) chatTrace.noteLink(this.host.transcriptKey() || this.model.target(), 'connecting');
        else if (confirmed && (state === 'ready' || state === 'online')) ready();
      }, undefined, this.model.demo ? undefined : this.connectionKey).catch((error: Error): void => failed(error));
    });
  }
  private hubSocketReady(): void {
    const wasConnected = this.model.connected;
    this.model.connected = true;
    this.host.stopReconnect();
    this.scheduleCenterRecheck();
    if (!wasConnected) this.host.notifyModelSyncHooks();
    this.resumeSocketChat(wasConnected);
    this.publishConnectionState();
  }
  resumeSocketChat(replacedRoute: boolean): void {
    const ticket = this.fence.capture(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => this.model.owns(generation, scope) && this.fence.current(ticket);
    if (this.model.isChat() && (this.host.chatVisible() || this.host.decisionsVisible())) {
      const row = this.model.selected;
      if (this.host.chatVisible()) {
        if (this.transcript && this.host.transcriptKey() === this.model.target(row) && (replacedRoute || !this.transcript.anchored)) {
          this.transcript.onSocketReconnected().catch((error: Error): void => {
            if (current() && !this.model.itemsPageError) this.failure(error);
          });
          this.model.refreshDecisions().catch((): void => {});
        } else {
          this.model.loadChat(row).catch((error: Error): void => { if (current()) this.failure(error); });
        }
      }
      else this.model.refreshDecisions().catch((error: Error): void => { if (current()) this.failure(error); });
    }
  }
  private publishConnectionState(): void {
    this.host.publishDirectory();
    if (!this.model.isDetached()) nativeLiveView.syncFromModel(this.model).catch((): void => {});
  }
  closePendingRoute(): void {
    this.cancelPendingRoute?.();
  }
  async selectListedManager(id: string, sourceScope: string): Promise<void> {
    if (sourceScope !== this.model.scope() || this.model.profile.manager === id) return;
    const row = this.model.listedManagers().find((item: ResourceRow): boolean => item.id === id);
    if (!row || row.isInstallingManager()) return;
    const group = this.model.profile.id;
    try { await this.model.selectManager(id); }
    catch (error) {
      if (this.model.profile.id === group && (this.model.scope() === sourceScope || this.model.profile.manager === id)) this.model.reportError(error as Error);
    }
  }
  async selectManager(id: string): Promise<void> {
    if (this.model.demo && id === this.model.profile.manager) return;
    const profile = new HubProfile(this.model.profile.id, this.model.profile.name, this.model.profile.baseUrl);
    profile.addresses = this.model.profile.addresses.slice(); profile.manualAddressOrder = this.model.profile.manualAddressOrder; profile.viaAddresses = (this.model.profile.viaAddresses || []).slice(); profile.hubId = this.model.profile.hubId; profile.pin = this.model.profile.pin; profile.manager = id;
    this.model.profiles = this.model.profiles.map((item: HubProfile): HubProfile => item.id === profile.id ? profile : item);
    await this.model.selectProfile(profile);
  }
  async forgetProfile(id: string): Promise<void> {
    const parent = this.host.directoryParent();
    if (parent) return parent.forgetProfile(id);
    let profile = this.model.profiles.find((item: HubProfile): boolean => item.id === id);
    if (!profile && this.host.cleanupProfiles().has(id)) { profile = new HubProfile(id); profile.hubId = this.host.cleanupProfiles().get(id) || id; }
    if (!profile || this.host.forgettingProfiles().has(id)) return;
    this.host.cleanupProfiles().set(id, profile.hubId || id); this.model.pendingCleanupCount = this.host.cleanupProfiles().size;
    this.host.forgettingProfiles().add(id); AssistantViewModel.forgetProfile(id); conversationTopicsStore.forgetHub(id); this.host.retireViews(id);
    this.host.retirePairing(id);
    const profileHubId = profile.hubId;
    if (this.model.profile.id === id || this.model.profile.hubId !== profileHubId) {
      this.host.placementReads().forgetHub(profileHubId);
      this.host.privatePlacementReads().forgetHub(profileHubId);
    }
    const sharedHubElsewhere = !!profileHubId && profileHubId !== id &&
      this.model.profiles.some((item: HubProfile): boolean => item.id !== id && item.hubId === profileHubId);
    this.host.backgroundSeenStore().clearHub(id);
    this.host.clearMainBackgroundForHub(id);
    if (profileHubId && profileHubId !== id && !sharedHubElsewhere) {
      this.host.backgroundSeenStore().clearHub(profileHubId);
      this.host.clearMainBackgroundForHub(profileHubId);
    }
    let nextCounts = reduceCountsViews(this.model.countsViews, { event: 'signedOut', hub: id });
    if (profileHubId && profileHubId !== id && !sharedHubElsewhere) {
      nextCounts = reduceCountsViews(nextCounts, { event: 'signedOut', hub: profileHubId });
    }
    if (nextCounts !== this.model.countsViews) {
      this.model.countsViews = nextCounts;
      this.model.countsRevision++;
    }
    this.host.forgetHeldActions(id);
    this.forgetEpochs.set(id, (this.forgetEpochs.get(id) || 0) + 1);
    if (this.pendingNotification && Wire.text(this.pendingNotification, 'profile') === id) { this.pendingNotification = undefined; this.notificationEpoch++; }
    this.host.forgetShareTargets(id);
    try {
    if (this.model.profile.id === id) {
      this.disconnect();
      this.fence.advance('');
      this.model.ssh.stop();
      this.host.stopReconnect(); this.host.cancelDraftTimer(); this.host.clearPendingSeen(); this.host.closeTranscript(); this.model.releaseTerminal();
      this.repository?.close(); this.repository = undefined; this.host.advanceConnection();
      this.closePendingRoute();
      this.model.profile = new HubProfile(); this.model.connected = false; this.model.selected = new ResourceRow();
      this.model.publicPlacementRead = undefined;
      this.host.resetCollaborationRoles();
      this.sessions.resetArchives();
      this.host.sendAttempts().clear(); this.host.feedbackChanged();
      this.model.sessionsReady = false; this.model.sessions = []; this.model.conversations = []; this.model.machines = []; this.model.managers = []; this.model.todos = []; this.model.knowledge = []; this.model.inbox = [];
      this.host.clearPendingDecisions();
      this.host.clearDelegatedState();
      this.model.messages = [];
      this.model.draft = '';
      this.model.sourceContext = '';
      this.model.draftRevision = '';
      this.host.clearLocalMessages();
      this.model.offlineQueueItems = [];
      this.model.offlineQueueOptIn = false;
      this.model.offlineQueueBusy = false;
      this.model.detail = '';
      this.model.reply = '';
      this.model.mainId = '';
      this.model.mainMachineId = '';
      this.sessions.resetNavigation('unknown', false);
      this.model.todayTokens = 0;
      this.sessions.invalidateTodayTokens();
      this.host.resetWidgetMeetings();
      this.model.questionReadsBook.reset();
      this.model.questionReadsRevision++;
      this.model.unresolvedWrites = [];
      this.model.operationState = '';
      this.model.notificationTarget = '';
      this.model.pendingXiaoYiRoute = '';
      this.model.pendingContinuation = '';
      this.model.continuationInspectorOpen = false;
      this.model.continuationWorkbenchTab = 0;
      this.pendingContinuationDraft = undefined;
      this.model.draftLoading = false;
      this.model.features = [];
      this.model.rememberedHubModules = null;
      this.sessions.resetDisplayState(false);
      this.model.nextSuggestionsValue = null;
      this.model.nextSuggestionsLoaded = false;
      this.model.nextSuggestionsSaving = false;
      this.model.nextSuggestionsError = '';
      this.host.advanceNextSuggestionsRevision();
      this.model.todosV2Prefs = defaultClientTodosV2Prefs();
      this.model.labsSeen = null;
      this.model.todosV2Saving = false;
      this.model.todosV2Error = '';
      this.model.timelineHighlights = false;
      this.model.timelineHighlightsSupported = false;
      this.model.timelineHighlightsSaving = false;
      this.model.timelineHighlightsConflict = false;
      this.model.timelineHighlightsError = '';
      this.model.timelineHighlightsEventConversation = '';
      this.model.timelineHighlightsRevision++;
      this.model.dictationTranscriptionMode = '';
      this.model.dictationTranscriptionExtension = '';
      this.model.dictationTranscriptionReady = false;
      this.model.interjectBackground = false;
      this.model.interjectBackgroundSupported = false;
      this.model.interjectBackgroundSaving = false;
      this.model.interjectBackgroundError = '';
      this.host.advanceInterjectBackgroundRevision();
      this.model.assistantSettingsRevision++;
      this.host.advanceAssistantLabsRevision();
      this.model.error = '';
      this.model.hubCompat = 'ok';
      this.model.hubCompatNoticeDismissed = false;
      this.model.hubCompatDetail = '';
      if (!this.model.isDetached()) replyTranslationStore.resetAll();
      this.model.namingAgentKeys = [];
      this.sessions.resetLaunchDisplay();
      this.publishedImageLimits = {};
      this.model.pushGradingEnabled = undefined;
    }
    this.host.publishDirectory();
    try { await this.saveCleanup(); } catch (_) { this.model.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    const forgettingSsh = this.model.ssh.forget(id);
    const forgettingRecordings = this.context ? KnowledgeRecording.forgetProfile(id, this.context) : Promise.resolve();
    const forgettingLook = deviceLook.forgetHub(id, profile.hubId || id);
    // Retire writes before awaiting credential removal so late callbacks cannot recreate cached content.
    purgeFeedMemoryCacheForHub(this.host.local() as Object, id);
    if (profile.hubId && profile.hubId !== id && !sharedHubElsewhere) {
      purgeFeedMemoryCacheForHub(this.host.local() as Object, profile.hubId);
    }
    const purging = this.host.local().purgeHub(id);
    const purgingArchive = this.model.archiveStore.purgeHub(id);
    const purgingDistinctHubArchive = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.model.archiveStore.purgeHub(profile.hubId)
      : Promise.resolve();
    const purgingLocalAi = this.model.localAiBridge.purgeHub(id);
    const purgingDistinctLocalAi = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.model.localAiBridge.purgeHub(profile.hubId)
      : Promise.resolve();
    const purgingConfidentialVault = this.model.confidentialVault
      ? this.model.confidentialVault.remove(id)
      : Promise.resolve();
    const purgingDistinctConfidentialVault = this.model.confidentialVault && profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.model.confidentialVault.remove(profile.hubId)
      : Promise.resolve();
    const purgingCounts = profile.hubId && profile.hubId !== id && !sharedHubElsewhere
      ? this.host.local().remove(this.host.countsViewsKey(profile.hubId))
      : Promise.resolve();
    this.model.forgottenProfile = id; this.model.forgottenEpoch++;
    MutationStore.forgetHub(this.host.local(), id);
    this.host.offlineOutbox().forgetHub(id);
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
    if (!this.model.isDetached()) { nativeLiveView.stopNow(id).catch((): void => {}); }
    if (this.context) {
      for (const hook of this.host.forgetHooks()) {
        try { await hook(id, this.context); } catch (_) {}
      }
      if (!this.model.isDetached() && (!this.model.profile.id || this.model.profile.id === id)) {
        this.host.resetWidgetMeetings();
        try { await clearWidgetSnapshot(this.context); } catch (_) {}
      }
    }
    try { await this.credentialChange(id, async (): Promise<void> => { await this.vault?.remove(id, true); }); } catch (_) { cleanupFailed = true; }
    this.model.profiles = this.model.profiles.filter((item: HubProfile): boolean => item.id !== id); this.host.workspaceNames().delete(id); this.host.publishDirectory();
    try { await this.host.saveProfiles(); } catch (_) { cleanupFailed = true; }
    if (cleanupFailed) { this.model.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    this.host.cleanupProfiles().delete(id);
    try { await this.saveCleanup(); }
    catch (_) { this.host.cleanupProfiles().set(id, profile.hubId || id); this.model.pendingCleanupCount = this.host.cleanupProfiles().size; this.model.error = 'cleanup_incomplete'; throw new Error('cleanup_incomplete'); }
    if (this.host.cleanupProfiles().size === 0 && this.model.error === 'cleanup_incomplete') this.model.error = '';
    } finally { this.host.forgettingProfiles().delete(id); }
  }
  private applyInteractionResolved(data: Record<string, Object>): void {
    const ixObj = Wire.object(data, 'interaction');
    const resolvedId = Wire.text(data, 'id') || Wire.text(ixObj, 'id');
    const resInfo = parseResolutionInfo(data);
    const viaWire = answeredViaToWire(parseAnsweredVia(data['answered_via']));
    if (resolvedId) {
      this.host.invalidateInteractionReads();
      const matched = this.model.pendingDecisions.find((item: Decision): boolean => item.id === resolvedId) ||
        (this.model.decision?.id === resolvedId ? this.model.decision : undefined) ||
        (Object.keys(ixObj).length > 0 ? decodeInteractionDecision(data) : undefined);
      if (matched && viaWire) {
        const parsedRaw = Wire.parse(matched.raw);
        parsedRaw['answered_via'] = viaWire;
        try { matched.raw = JSON.stringify(parsedRaw); } catch (_) { /* Keep the original wire snapshot. */ }
      }
      if (matched && resInfo.answered_by === 'assistant') {
        this.host.keepDelegatedAnswer(matched, resInfo.answered_by, resInfo.reason, resInfo.answers);
      }
      if (matched) matched.status = 'resolved';
      this.model.pendingDecisions = this.model.pendingDecisions.filter((item: Decision): boolean => item.id !== resolvedId);
      this.model.personaQuestions = this.model.personaQuestions.filter((item: Decision): boolean => item.id !== resolvedId);
      if (this.model.decision?.id === resolvedId) {
        this.model.decision = firstBlockingDecision(this.model.pendingDecisions, this.model.selected.kind);
      }
      this.rawPendingInteractions = this.rawPendingInteractions.filter((item: Record<string, Object>): boolean => {
        const nested = Wire.object(item, 'interaction');
        const itemId = Wire.text(item, 'id') || Wire.text(nested, 'id');
        return itemId !== resolvedId;
      });
      this.model.pendingSignalsRev++;
      this.host.refreshMainBackgroundProjection();
    }
  }

  event(payload: string): void {
    try {
      const data = Wire.parse(payload), type = Wire.text(data, 'type');
      if (type === 'hello') {
        this.helloGeneration = -1;
        const hubId = Wire.text(data, 'hub_id');
        // Only the ephemeral window learns its identity from the first hello, never a paired profile.
        const expectedHub = this.model.profile.debugMock ? this.helloHub || hubId : this.model.profile.hubId;
        if (hubId && hubId !== expectedHub) { this.repository?.close(); this.model.error = 'identity_changed'; return; }
        const helloCompat = evaluateHubCompat({
          protocol: Wire.has(data, 'protocol') ? Wire.number(data, 'protocol', 0) : undefined,
          min_client_protocol: Wire.has(data, 'min_client_protocol') ? Wire.number(data, 'min_client_protocol', 0) : undefined,
          min_app_build: Wire.has(data, 'min_app_build') ? Wire.number(data, 'min_app_build', 0) : undefined
        }, this.model.appBuildNumber());
        if (!hubId && helloCompat !== 'ok') {
          this.applyHubCompatRejection(helloCompat);
          return;
        }
        if (hubId && hubId === expectedHub) {
          this.helloHub = hubId; this.helloScope = this.model.scope(); this.helloGeneration = this.model.connectionGeneration();
          this.helloVersion = Wire.text(data, 'server_version'); this.helloFeatures = Wire.strings(data, 'features');
        }
      }
      if (type === 'interaction_resolved' || type === 'interaction_reanswered') {
        const nested = Wire.object(data, 'interaction');
        const manager = Wire.text(data, 'manager') || Wire.text(data, 'manager_id') ||
          Wire.text(nested, 'manager') || Wire.text(nested, 'manager_id');
        const primary = this.model.profile.manager || this.model.rosterDefaultId;
        const owner = manager || primary;
        const reanswered = parseInteractionReansweredEvent(data);
        for (const view of this.host.sideViews()) {
          if (this.host.retired(view) || view.profile.id !== this.model.profile.id ||
            owner !== (view.profile.manager || view.rosterDefaultId)) continue;
          if (reanswered) view.noteReanswered(reanswered.id, reanswered.answers);
          if (type === 'interaction_resolved') {
            this.host.peerConnection(view).applyInteractionResolved(data);
            if (view.isChat() && view.selected.kind === 'session') view.refreshDecisions().catch((): void => {});
          }
        }
        if (owner !== primary) return;
      }
      if (type === 'assistant_settings' && Wire.has(data, 'sidebar')) {
        this.sessions.acceptPushedChatTotal(data);
        // A sidebar broadcast carries inventory only. Settings observers would trigger unrelated reads.
        if (Object.keys(data).every((key: string): boolean => ['type', 'manager', 'sidebar', 'event_seq'].includes(key))) return;
      }
      this.host.workspace()?.onEvent(data);
      if (type === 'tool_call' && !this.model.profile.debugMock) this.host.dispatchDeviceEvent(payload);
      if ((type === 'urgent_call' || type === 'live_calls' ||
        (type === 'conversation_deleted' && (!Wire.text(data, 'manager') || Wire.text(data, 'manager') === this.model.profile.manager))) &&
        !this.model.isDetached()) this.host.dispatchCallEvent(type, data);
      for (const listener of this.host.eventListeners()) { try { listener(payload, type); } catch (_) {} }
      const historyError = type === 'error' && !!Wire.text(data, 'machine_id') && !!Wire.text(data, 'session_id');
      const transcriptFrame = type === 'items' || type === 'items_replace' || type === 'delta' ||
        type === 'live_tools' || type === 'live' || historyError;
      if (transcriptFrame) {
        this.host.sideViews().forEach((sv: ClientModel): void => {
          if (!this.host.retired(sv)) this.host.transcript(sv)?.receive(data);
        });
      }
      if (type === 'interaction' || type === 'interactions') {
        this.host.sideViews().forEach((sv: ClientModel): void => {
          if (!this.host.retired(sv) && sv.isChat() && sv.selected.kind === 'session') {
            sv.refreshDecisions().catch((): void => {});
          }
        });
      }
      if (type === 'hello') {
        this.publishedImageLimits = Wire.object(data, 'image_limits');
        this.model.features = Wire.strings(data, 'features');
        this.model.pushGradingEnabled = Wire.has(data, 'push_grading') ? Wire.bool(data, 'push_grading') : undefined;
        const hubKey = this.sessions.activeHubKey();
        if (hubKey && !this.model.features.includes(COUNTS_VIEW_FEATURE)) {
          const auth = this.sessions.countsAuthority();
          const cleared = reduceCountsViews(auth.countsViews, { event: 'unsupported', hub: hubKey });
          if (cleared !== auth.countsViews) {
            auth.countsViews = cleared;
            auth.countsRevision++;
            this.host.peerSessionStore(auth).persistCountsViews(hubKey);
          }
        } else if (hubKey) {
          this.host.applyCountsRosterReconcile(hubKey);
        }
        const compat = evaluateHubCompat({
          protocol: Wire.has(data, 'protocol') ? Wire.number(data, 'protocol', 0) : undefined,
          min_client_protocol: Wire.has(data, 'min_client_protocol') ? Wire.number(data, 'min_client_protocol', 0) : undefined,
          min_app_build: Wire.has(data, 'min_app_build') ? Wire.number(data, 'min_app_build', 0) : undefined
        }, this.model.appBuildNumber());
        if (compat === 'appTooOld') {
          this.applyHubCompatRejection('appTooOld');
          return;
        }
        this.model.connected = true; this.model.error = '';
        this.model.hubCompat = compat;
        if (compat === 'ok') this.model.hubCompatDetail = '';
        conversationTopicsStore.reconnect(this.model);
        if (this.model.features.length > 0 && this.model.profile.id) {
          const published = extractPublishedModules(this.model.features);
          this.model.rememberedHubModules = published;
          this.host.local().put(this.hubModulesKey(this.model.profile.id), serializeStoredHubModules(published)).catch((): void => {});
        }
        this.repository?.transport.hello(this.model.helloFeaturesList());
        const generation = this.model.connectionGeneration(), scope = this.model.scope();
        // Path changes cancel reads, but do not abandon the surviving socket's
        // notification and outbox work. A handoff changes the transport itself.
        const repo = this.repository, admitted = repo?.transport;
        const helloCurrent = (): boolean => this.model.owns(generation, scope) && this.repository === repo &&
          repo?.transport === admitted && this.model.connected;
        if (repo && this.model.viewerRole === 'full') {
          const transport = repo.transport;
          const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo &&
            repo.transport === transport && this.model.connected && this.model.viewerRole === 'full';
          void this.host.placementReads().connect(data, this.model.profile.hubId, async (view: string): Promise<Record<string, Object> | undefined> => {
            const value = current() ? await repo.publicUIPlacements(view) : undefined;
            return current() ? value : undefined;
          }, async (patch: UIPlacementPatch, view: string): Promise<Record<string, Object> | undefined> => {
            const value = current() ? await repo.patchPublicUIPlacements(patch, view) : undefined;
            return current() ? value : undefined;
          });
          this.host.connectPrivatePlacements(data, repo, current);
        } else {
          this.host.placementReads().disconnect();
          this.host.privatePlacementReads().disconnect();
          this.model.publicPlacementRead = undefined;
        }
        this.model.reconcileWrites().then(async (): Promise<void> => {
          if (helloCurrent()) await this.host.hydrateSessionListAfterHello(generation, scope);
        }).then(async (): Promise<void> => { if (helloCurrent()) await this.host.flushNotification(); }).then((): void => { if (helloCurrent()) void this.model.drainAutoSendOfflineQueue(); }).catch((error: Error): void => { if (helloCurrent()) this.failure(error); });
      } else if (type === 'counts') {
        this.sessions.applyCountsFrame(payload);
      } else if (type === 'push_grading') {
        this.model.pushGradingEnabled = Wire.bool(data, 'enabled');
      } else if (type === 'sessions_list') {
        const rev = Wire.text(data, 'revision');
        const hydrating = this.sessions.isHydratingSessionList();
        if (!(hydrating && !rev) && !this.repository?.hasSessionRevision(rev)) this.host.queueRefresh(true);
      } else if (type === 'notify') { if (!this.model.isDetached()) nativeNotifications.receive(this.model, data); }
      else if (type === 'fleet') { if (!this.model.isDetached()) nativeLiveView.receiveFleetEvent(this.model, data).catch((): void => {}); }
      else if (type === 'ui_placements_changed') {
        void this.host.placementReads().invalidate(data);
        void this.host.privatePlacementReads().invalidate(data);
      } else if (type === 'assistant_saved_prompts') {
        const owner = this.host.privatePlacementOwner();
        if (savedPromptsConcernsManager(Wire.text(data, 'manager'), owner.manager_id)) {
          void this.host.privatePlacementReads().invalidate({ owner });
        }
      }
      else if (type === 'navigation') {
        if (['sidebar_omitted', 'pages', 'start', 'overview', 'hidden', 'hidden_pages'].some((key: string): boolean => Wire.has(data, key))) {
          this.model.applyNavigationConfig(data, true);
        } else if (this.repository && !this.model.demo && !this.sessions.navPendingUpload && !this.model.navigationSaving) {
          this.model.refreshNavigation(this.repository, this.model.connectionGeneration(), this.model.scope()).catch((): void => {});
        }
      }
      else if (type === 'error' && !historyError) {
        const compat = hubCompatFromErrorCode(Wire.text(data, 'code'));
        if (compat) {
          this.applyHubCompatRejection(compat, Wire.text(data, 'error'));
        }
      }
      else if (transcriptFrame) { this.transcript?.receive(data); } else if (type === 'terminal') {
        if (Wire.text(data, 'machine_id') === this.model.selected.machine && Wire.text(data, 'session_id') === this.model.selected.session)
          this.model.terminalText = (this.model.terminalText + Wire.text(data, 'data')).slice(-200000);
      } else if (type === 'assistant_starred') {
        this.model.starredRevision++;
      } else if (type === 'timeline_highlights') {
        this.model.timelineHighlightsEventConversation = Wire.text(data, 'conversation');
        this.model.timelineHighlightsRevision++;
      } else if (type === 'assistant_watches') {
        const eventManager = Wire.text(data, 'manager');
        if (assistantWatchesEventMatchesManager(eventManager, this.model.profile.manager, this.model.rosterDefaultId)) {
          this.model.assistantWatchesEventManager = eventManager;
          this.model.assistantWatchesRevision++;
        }
      } else if (type === 'model_profile') {
        const eventManager = Wire.text(data, 'manager');
        if (this.model.collaborationRolesEnabledFor(eventManager)) {
          this.host.refreshLoadedCollaborationRoles();
          this.host.sideViews().forEach((view: ClientModel): void => this.host.refreshLoadedCollaborationRoles(view));
        }
      } else if (type === 'assistant_settings') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.host.collaborationRolesManager()) {
          if (Wire.has(data, 'settings')) this.model.acceptAssistantSettings(Wire.object(data, 'settings'));
          else this.model.acceptAssistantSettings(data);
          this.model.assistantSettingsRevision++;
          this.host.todoRead().change++;
          if (!this.model.demo && this.repository) {
            this.model.refreshAssistantSettings().then((settings: Record<string, Object>): void => {
              if (settings['collaboration_roles'] !== true) return;
              this.host.refreshLoadedCollaborationRoles();
              this.host.sideViews().forEach((view: ClientModel): void => this.host.refreshLoadedCollaborationRoles(view));
            }).catch((): void => {});
            this.host.queueRefresh(true);
          }
        }
      } else if (type === 'read_settings') {
        this.model.assistantSettingsRevision++;
      } else if (type === 'assistant_labs_seen') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.model.profile.manager) {
          const parsedSeen = parseAssistantLabsSeen(data);
          if (parsedSeen !== null) {
            this.model.labsSeen = parsedSeen;
            this.model.assistantSettingsRevision++;
          } else if (!this.model.demo && this.repository) {
            this.model.refreshAssistantSettings().catch((): void => {});
          }
        }
      } else if (type === 'conversation_topics') {
        const convId = Wire.text(data, 'conversation_id', Wire.text(data, 'conversation'));
        const ver = Wire.number(data, 'version', 0);
        if (convId) conversationTopicsStore.invalidate(this.model, convId, ver);
      } else if (type === 'interaction_reanswered') {
        const parsedRe = parseInteractionReansweredEvent(data);
        if (parsedRe) this.model.noteReanswered(parsedRe.id, parsedRe.answers);
      } else if (type === 'assistant_tray' || type === 'conversation_tray') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.model.profile.manager) {
          const convId = Wire.text(data, 'conversation') || Wire.text(data, 'conversation_id');
          const trayPayload = Wire.has(data, 'tray') ? (data['tray'] as Object | undefined) : (Wire.has(data, 'entries') ? data : undefined);
          if (convId) this.model.acceptConversationTrayPayload(convId, trayPayload);
        }
      } else if (type === 'conversation_deleted') {
        const eventManager = Wire.text(data, 'manager');
        if (!eventManager || eventManager === this.model.profile.manager) {
          const convId = Wire.text(data, 'conversation_id', Wire.text(data, 'id'));
          if (convId) {
            this.sessions.removeConversation(convId);
          }
          this.host.queueRefresh(true);
        }
      } else if (['interaction', 'interactions', 'interaction_resolved', 'session', 'sessions', 'sessions_delta', 'item', 'items', 'session_delta', 'todo', 'inbox', 'task_plan', 'assistant_feed', 'managers', 'machines'].includes(type)) {
        if (type === 'interaction' || type === 'interactions') {
          this.host.invalidateInteractionReads();
          this.rawPendingInteractionsLoaded = false;
          this.model.pendingSignalsRev++;
          this.host.refreshMainBackgroundProjection();
        }
        if (type === 'interaction_resolved') this.applyInteractionResolved(data);
        if (type === 'task_plan') this.sessions.acceptPlanEvent(data);
        if (type === 'inbox') {
          this.host.inboxRead().change++;
          this.repository?.invalidateInFlightGets?.('/api/v1/inbox');
        }
        if (type === 'todo' || type === 'todos' || type === 'task' || type === 'tasks') {
          this.host.todoRead().change++;
          this.repository?.invalidateInFlightGets?.('/api/v1/todos');
          this.repository?.invalidateInFlightGets?.('/api/v1/tasks');
          this.repository?.invalidateInFlightGets?.('/api/v1/modules/personal-todos/items');
        }
        this.host.queueRefresh(['session','sessions','sessions_delta','session_delta','machines','managers','todo','todos','task','tasks','inbox'].includes(type));
      }
    } catch (_) { this.model.error = 'failed'; }
  }
  async openNotification(target: Record<string, Object>): Promise<void> {
    const id = Wire.text(target, 'profile'), manager = Wire.text(target, 'manager'), machine = Wire.text(target, 'machine'), session = Wire.text(target, 'session');
    if ([id, manager, machine, session].some((value: string): boolean => value.length > 256) || !id || !machine || !session) return;
    const isDemoTarget = this.model.demo && id === this.model.profile.id;
    const saved = isDemoTarget ? this.model.profile : this.model.profiles.find((item: HubProfile): boolean => item.id === id);
    if (!saved) return;
    this.pendingNotification = Wire.payload(['profile', 'manager', 'machine', 'session'], [id, manager, machine, session]);
    this.notificationEpoch++;
    if (!this.foreground) return;
    if (!isDemoTarget && (this.model.profile.id !== id || this.model.profile.manager !== manager || !this.model.connected)) {
      const profile = new HubProfile(saved.id, saved.name, saved.baseUrl); profile.addresses = saved.addresses.slice(); profile.manualAddressOrder = saved.manualAddressOrder; profile.viaAddresses = (saved.viaAddresses || []).slice(); profile.hubId = saved.hubId; profile.pin = saved.pin; profile.manager = manager;
      await this.model.selectProfile(profile, this.model.profile.id === id && this.model.profile.manager === manager, true);
    }
    await this.host.flushNotification();
  }

  async flushNotification(): Promise<void> {
    const target = this.pendingNotification, epoch = this.notificationEpoch;
    if (!target || !this.foreground || !this.model.connected) return;
    const id = Wire.text(target, 'profile'), manager = Wire.text(target, 'manager'), machine = Wire.text(target, 'machine'), session = Wire.text(target, 'session');
    if (this.model.profile.id !== id || this.model.profile.manager !== manager || this.host.forgettingProfiles().has(id)) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(); this.model.error = '';
    await this.model.refresh();
    if (epoch !== this.notificationEpoch || target !== this.pendingNotification || !this.model.owns(generation, scope) || !this.foreground || !this.model.connected || this.model.error) return;
    const row = await this.model.resolveSessionByIds(machine, session, true);
    if (epoch !== this.notificationEpoch || target !== this.pendingNotification || !this.model.owns(generation, scope) || !this.foreground || !this.model.connected) return;
    this.pendingNotification = undefined;
    if (row) this.model.notificationTarget = JSON.stringify(row); else this.model.error = 'request_updated';
  }
  async pair(pairing: Pairing, target: PairingTarget, admit?: () => boolean): Promise<void> {
    if (!this.vault) throw new Error('storage_unavailable');
    const epoch = this.forgetEpochs.get(target.hubId) || 0, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const current = (): boolean => this.model.owns(generation, scope) && this.foreground && epoch === (this.forgetEpochs.get(target.hubId) || 0) && !this.host.forgettingProfiles().has(target.hubId) && (!admit || admit());
    if (!current()) throw new Error('request_updated');
    const route = pairing.sshRoute;
    try {
      const config = await pairing.redeem(target, tr('phone'), current);
      if (!current()) throw new Error('request_updated');
      const resolvedName = (config.hubName && config.hubName.trim()) ? config.hubName.trim() : target.name;
      await this.model.useEndpoint(config, resolvedName, current, route);
    } finally { route?.close(); }
  }
  async background(keepTransportAlive: boolean = false): Promise<void> {
    this.foreground = false;
    if (!keepTransportAlive && !this.model.demo) this.disconnect();
    this.stopCenterRecheck();
    this.closePendingRoute();
    if (!this.model.isDetached()) { nativeLiveView.setForeground(false, this.model.hasPushRoute(), this.model.demo); replyTranslationStore.pauseAll(); }
    if (!keepTransportAlive) { this.model.ssh.stop(); this.host.stopReconnect(); }
    this.host.cancelDraftTimer();
    const flushes = this.flushBackgroundCallbacks();
    const transcriptFlush = this.host.closeTranscript();
    this.host.clearPendingDecisions(); this.model.releaseTerminal();
    this.host.feedbackChanged();
    if (!keepTransportAlive) { const repository = this.repository; repository?.close(); }
    const children = Array.from(this.host.views().values()).map((view: ClientModel): Promise<void> => view.background(keepTransportAlive));
    await Promise.all([transcriptFlush, this.model.persistDraft(), flushes, ...children]);
  }
  /** Tears down background SSH/WS transport once a background VOIP continuous task ends or is cancelled. */
  suspendBackgroundTransport(): void {
    if (this.foreground) return;
    if (!this.model.demo) this.disconnect();
    this.model.ssh.stop();
    this.host.stopReconnect();
    const repository = this.repository;
    repository?.close();
    for (const view of this.host.views().values()) view.suspendBackgroundTransport();
  }
  activateForeground(): void {
    const wasBackground = !this.foreground;
    this.foreground = true;
    this.model.memoryPressureTier = 'normal';
    this.host.resetMemoryTrimLevel();
    this.scheduleCenterRecheck();
    if (!this.model.isDetached()) {
      nativeLiveView.setForeground(true);
      replyTranslationStore.resumeAll();
    }
    this.host.feedbackChanged();
    for (const view of this.host.views().values()) view.activateForeground();
    for (const view of this.host.sideViews()) {
      if (!this.host.retired(view) && this.host.repository(view) === this.repository) view.activateForeground();
    }
    // Invalidation synchronously resumes visible readers on a retained socket.
    if (wasBackground) this.fence.advance();
  }

  async foregrounded(): Promise<void> {
    if (this.host.retired()) return;
    this.model.activateForeground();
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), ticket = this.fence.capture();
    await this.model.retryCleanup();
    if (this.host.retired() || !this.foreground || !this.model.owns(generation, scope) || !this.fence.current(ticket)) return;
    if (this.model.profile.id && !this.model.demo && !this.model.connected && this.model.hubCompat !== 'appTooOld') {
      await this.model.selectProfile(this.model.profile, true);
    }
    await this.host.flushNotification();
  }

  async shutdown(): Promise<void> {
    await this.model.background();
    this.host.retireViews();
    if (!this.model.isDetached()) {
      await this.host.local().close();
      await this.model.archiveStore.close();
      await this.model.localAiBridge.release();
    }
  }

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
    const cleanId = (hubId || this.model.profile.id || '').trim();
    if (!cleanId) return false;
    const deduped: string[] = [];
    const seen = new Set<string>();
    const targetProfile = this.model.profiles.find((p: HubProfile): boolean => p.id === cleanId) || (this.model.profile.id === cleanId ? this.model.profile : undefined);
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
    if (this.model.profile.id === cleanId) {
      const next = new HubProfile(this.model.profile.id, this.model.profile.name, this.model.profile.baseUrl);
      next.addresses = deduped.slice();
      next.manualAddressOrder = targetProfile.manualAddressOrder;
      next.viaAddresses = (this.model.profile.viaAddresses || []).slice();
      next.hubId = this.model.profile.hubId;
      next.pin = this.model.profile.pin;
      next.manager = this.model.profile.manager;
      this.model.profile = next;
    }
    if (!this.model.demo) {
      try { await this.host.saveProfiles(); } catch (_) { return false; }
      if (this.model.profile.id === cleanId) {
        this.model.selectProfile(this.model.profile, true).catch((): void => {});
      }
    }
    return true;
  }

  /** Reports whether a Cloudflare Access service token is stored for `hubId` without ever exposing secrets. */
  async readHubAccessSummary(hubId: string): Promise<Record<string, Object>> {
    const cleanId = (hubId || this.model.profile.id || '').trim();
    if (!cleanId || this.model.demo || !this.vault) {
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
    const cleanId = (hubId || this.model.profile.id || '').trim();
    if (!cleanId) return false;
    if (this.model.demo) return true;
    if (!this.vault) throw new Error('storage_unavailable');
    const vault = this.vault;
    await this.credentialChange(cleanId, async (): Promise<void> => {
      const token = await vault.get(cleanId);
      if (!token) throw new Error('workspace_pair_again');
      await vault.put(cleanId, token, nextAccess);
    });
    if (this.model.profile.id === cleanId && !this.model.demo) {
      this.model.selectProfile(this.model.profile, true).catch((): void => {});
    }
    return true;
  }

  /** Tests reachability of a candidate Hub URL and returns measured latency without leaking credentials. */
  async testHubAddress(url: string): Promise<Record<string, Object>> {
    const clean = (url || '').trim();
    if (!clean) return Wire.payload(['reachable', 'latency_ms', 'error'], [false, 0, 'invalid']);
    const start = Date.now();
    if (this.model.demo) {
      return Wire.payload(['reachable', 'latency_ms', 'error'], [true, 18, '']);
    }
    let access: HubAccess | undefined;
    if (this.vault && this.model.profile.id) {
      try { await this.vault.get(this.model.profile.id, (value: HubAccess | undefined): void => { access = value; }); } catch (_) {}
    }
    try {
      const cleanKey = canonicalUrlKey(clean);
      const isViaTarget = (this.model.profile.viaAddresses || []).some((viaUrl: string): boolean => canonicalUrlKey(viaUrl) === cleanKey);
      if (typeof Pairing.reachableRoute === 'function') {
        if (isViaTarget) {
          await Pairing.reachableRoute('', [], [clean], this.model.profile.hubId, '', (): boolean => !this.host.retired(), access, true);
        } else {
          await Pairing.reachableRoute(clean, [], [], this.model.profile.hubId, this.model.profile.pin, (): boolean => !this.host.retired(), access, true);
        }
      } else {
        await Pairing.reachable(clean, [], this.model.profile.hubId, this.model.profile.pin, (): boolean => !this.host.retired(), access, true);
      }
      return Wire.payload(['reachable', 'latency_ms', 'error'], [true, Math.max(1, Date.now() - start), '']);
    } catch (err) {
      const code = (err as Error)?.message || 'unreachable';
      return Wire.payload(['reachable', 'latency_ms', 'error'], [false, Math.max(0, Date.now() - start), code]);
    }
  }
}
