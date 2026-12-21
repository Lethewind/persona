import { phoneTextSize } from '../platform/PhoneTextSizePreference';
import { nativeMeetingServices } from '../platform/NativeMeetingServices';
import { phonePasswordLogin } from '../platform/PhonePasswordLogin';
import { isPairingLink } from '../core/WireCompatibility';
import { encodeContinuationState } from '../core/ContinuationState';
import { parseXiaoYiWant } from '../core/XiaoYiRoutes';
import { DeviceFeatures, deviceFeatures } from '../models/DeviceFeatures';
import { UrgentCallCenter, urgentCallCenter } from '../models/UrgentCallCenter';
import { nativeVoipCall } from '../platform/NativeVoipCall';
import { XiaoYiRuntimeContext } from '../xiaoyi/XiaoYiRuntimeContext';
import { IntentSuggestionsService } from '../xiaoyi/IntentSuggestionsService';
import { ShareReceiver } from '../xiaoyi/ShareReceiver';
import { AbilityConstant, ConfigurationConstant, UIAbility, Want, appMemoryOptimizer, common } from '@kit.AbilityKit';
import type { Configuration } from '@kit.AbilityKit';
import { rpc } from '@kit.IPCKit';
import { window } from '@kit.ArkUI';
import { Strings, tr } from '../design/Strings';
import { ClientModel, client } from '../models/ClientModel';
import { TranscriptModel } from '../models/TranscriptModel';
import { nativeNotifications, NOTIFICATION_ACTION } from '../platform/NativeNotifications';
import { LIVE_VIEW_ACTION, nativeLiveView } from '../platform/NativeLiveView';
import { LIVE_VIEW_BACKGROUND_GRACE_MS, parseLiveViewOpenRoute } from '../core/FleetLiveState';
import { Wire } from '../models/Wire';
import { AgentViewCore } from '../models/AgentViews';
import { clearAgentListSortCaches, nativeAgentViews } from '../core/AgentListAdapter';
import {
  clearNativeCoreCaches,
  registerNativeCoreContinuity,
  registerNativeCoreProjections
} from '../platform/NativeCore';
import { registerNativeScreenVideoDecoder } from '../platform/NativeScreenVideoAdapter';
import { nativeMemoryOptimizer } from '../platform/NativeMemoryOptimizer';
import { KnowledgeRecording } from '../models/KnowledgeRecording';
import { activeRecordingsStore } from '../models/ActiveRecordingsStore';
import { toastCenter } from '../models/ToastCenter';
import { NativeRecording } from '../platform/NativeRecording';
import { HttpFailure, HubTransport } from '../platform/HubTransport';
import {
  meetingGuardEndFailureKey,
  meetingGuardOpenRouteJson,
  parseMeetingGuardEndRequest,
  parseMeetingGuardOpenRequest
} from '../core/MeetingGuard';
import { packTranscriptSnapshot } from '../platform/TranscriptSnapshotWorker';
import { nativeNetResilience } from '../platform/NativeNetResilience';
import type { NetResilienceEvent } from '../platform/NativeNetResilience';
import { nativeBackgroundContinuity } from '../platform/NativeBackgroundContinuity';
import type { ContinuousTaskKind } from '../platform/NativeBackgroundContinuity';
import { nativePushKit } from '../platform/NativePushKit';
import type { ParsedPushMessage } from '../platform/NativePushKit';
import { PushInvalidationCoordinator } from '../core/PushNotificationPolicy';
import type { PushInvalidationHost, PushInvalidationOwner, PushInvalidationScope } from '../core/PushNotificationPolicy';
import { deviceLook } from '../models/DeviceLook';
import { NativeDictation } from '../platform/NativeDictation';
import { nativeEnvironment } from '../platform/NativeEnvironment';
import { parseShortcutWant, resolveShortcutRoute } from '../core/NativeShortcuts';
import {
  SHORTCUT_ACTION_OPEN_CHAT,
  encodeHomeShortcutRoute,
  parseHomeLaunchWant
} from '../core/HomeShortcuts';
import {
  clearHomeShortcutsOnForget,
  nativeHomeShortcuts,
  readCachedRecentChatShortcutsSync,
  syncHomeShortcutsFromModel
} from '../platform/NativeHomeShortcuts';
import { nativeHandPreference } from '../platform/NativeHandPreference';
import { nativeReadAloud } from '../platform/NativeReadAloud';
import { nativeHarmonyShare } from '../platform/NativeHarmonyShare';
import {
  drainPendingWidgetTodoToggles,
  prunePendingWidgetTogglesForHub,
  refreshWidgetFromModelNow
} from '../platform/NativeFormSync';
import { cancelWorkSchedulerOnForget, nativeWorkScheduler } from '../platform/NativeWorkScheduler';
import { clipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { documentScanBridge } from '../platform/NativeVisionTools';
import { nativeDesktopStatusBar } from '../platform/NativeDesktopStatusBar';
import { nativeFloatWindow } from '../platform/NativeFloatWindow';
import type { DesktopQuickMenuActionId } from '../core/MultiWindowState';
import { extractShareHandoffTokenFromWant } from '../core/ShareExtensionFlow';
import { consumePendingShareHandoff, purgeShareHandoffsForHub } from '../platform/ShareHandoffStore';

class WidgetCallParcelable implements rpc.Parcelable {
  marshalling(_dataOut: rpc.MessageSequence): boolean { return true; }
  unmarshalling(_dataIn: rpc.MessageSequence): boolean { return true; }
}

function clearXiaoYiSuggestionsOnForget(_hubId: string, context: common.Context): Promise<void> {
  return IntentSuggestionsService.clearAll(context);
}

function syncXiaoYiSuggestionsOnStatus(pendingCount: number, workingCount: number, context: common.Context): void {
  IntentSuggestionsService.scheduleStatusShare(context, pendingCount, workingCount);
}

interface PendingMeetingGuardEnd {
  recordingId: string;
  profile: string;
  manager: string;
}

export default class EntryAbility extends UIAbility {
  private lifecycle: number = 0;
  private shareGeneration: number = 0;
  private destroyed: boolean = false;
  private visible: boolean = true;
  private pendingNotification: Record<string, Object> | undefined;
  private pendingMeetingGuardEnd: PendingMeetingGuardEnd | undefined;
  private meetingGuardDispatching: boolean = false;
  private meetingGuardSwitchedProfile: boolean = false;
  private pendingXiaoYiRoute: string = '';
  private pendingShareHandoffToken: string = '';
  private consumingShareHandoff: boolean = false;
  private pendingShareHandoffRecheck: boolean = false;
  private drainingWidgetToggles: boolean = false;
  private reconcilingBackgroundFlag: boolean = false;
  private pushInvalidationCoordinator: PushInvalidationCoordinator = new PushInvalidationCoordinator();
  private lastColdStartMs: number = 0;
  private unsubscribeNet: (() => void) | undefined;
  private unsubscribeTaskCancel: (() => void) | undefined;
  coldStartElapsedMs(): number { return this.lastColdStartMs; }
  onCreate(want: Want, launchParam: AbilityConstant.LaunchParam): void {
    // Sessions from an older manager get their five-phase view from the shared core (#15397).
    AgentViewCore.fallback = nativeAgentViews;
    registerNativeCoreProjections();
    registerNativeCoreContinuity();
    registerNativeScreenVideoDecoder();
    TranscriptModel.snapshotPacker = packTranscriptSnapshot;
    ClientModel.registerMemoryTrimHook((_level: number): void => {
      clearAgentListSortCaches();
      clearNativeCoreCaches();
    });
    if (typeof ClientModel.registerActivePaneCountProvider === 'function') {
      ClientModel.registerActivePaneCountProvider((): number => nativeEnvironment.activePaneCount);
    }
    nativeBackgroundContinuity.initialize(this.context);
    this.unsubscribeTaskCancel = nativeBackgroundContinuity.onTaskCancelled((_reason: number, activeKinds: ContinuousTaskKind[]): void => {
      if (activeKinds.includes('audio_recording')) {
        KnowledgeRecording.backgroundAll(false).then(() => nativeMeetingServices.setRecordingEvent('')).catch(() => {});
        nativeLiveView.stopRecording().catch(() => {});
      }
      if (activeKinds.includes('voip')) {
        deviceFeatures.stopBackgroundVoiceIfCancelled().catch(() => {});
        if (!this.visible && urgentCallCenter.hasActiveCall()) {
          urgentCallCenter.hangUp().catch(() => {});
        }
        if (!this.visible) client.suspendBackgroundTransport();
      }
    });
    nativeLiveView.setBackgroundGraceMs(LIVE_VIEW_BACKGROUND_GRACE_MS);
    this.bindContinuityHooks();
    this.unsubscribeNet = nativeNetResilience.subscribe((event: NetResilienceEvent): void => {
      HubTransport.setSessionPathPreference(event.preferredPath);
      client.handleNetworkResilienceEvent(event.kind, event.online, event.shouldReconnect, event.shouldProbeDirect, event.bearer);
    });
    nativeNetResilience.start();
    nativePushKit.initialize(this, {
      onRegistrationChange: (registered: boolean, _token: string): void => {
        client.setPushRouteRegistered(registered);
      },
      onMessage: (message: ParsedPushMessage): void => {
        this.handlePushMessage(message);
      }
    }).catch(() => {});
    XiaoYiRuntimeContext.bind(this.context);
    ClientModel.registerForgetHook(clearXiaoYiSuggestionsOnForget);
    ClientModel.registerStatusHook(syncXiaoYiSuggestionsOnStatus);
    // Single authoritative forget/sync registration: scoped per-Hub shortcut cleanup, widget toggle pruning & WorkScheduler lifecycle.
    ClientModel.registerForgetHook(async (hubId: string, context: common.Context): Promise<void> => {
      const activeId = client.profile?.id || '';
      const remainingOtherHubs = Array.isArray(client.profiles)
        ? client.profiles.filter((p) => p.id !== hubId).length
        : 0;
      const shouldCancelWork = !activeId || activeId === hubId || remainingOtherHubs === 0;
      await clearHomeShortcutsOnForget(hubId, context, activeId);
      await prunePendingWidgetTogglesForHub(context, hubId);
      await cancelWorkSchedulerOnForget(hubId, context, shouldCancelWork);
      await nativeDesktopStatusBar.forgetProfile(hubId, activeId);
      await nativeFloatWindow.forgetProfile(hubId);
      this.pushInvalidationCoordinator.clearOwner(hubId);
      if (typeof purgeShareHandoffsForHub === 'function') {
        await purgeShareHandoffsForHub(context, hubId, shouldCancelWork);
      }
    });
    ClientModel.registerModelSyncHook((model: ClientModel, context: common.Context): void => {
      syncHomeShortcutsFromModel(model, context);
      nativeDesktopStatusBar.syncFromModel(model, context).catch(() => {});
      nativeFloatWindow.syncFromModel(model);
      this.syncFloatWindowPulse(model);
      if (model.demo) {
        nativeWorkScheduler.cancelPeriodicRefresh(context);
      }
      if (model.ready && (model.connected || model.demo)) {
        this.reconcileBackgroundWorkOnResume();
        this.pushInvalidationCoordinator.flush(this.pushInvalidationHost());
        this.dispatchMeetingGuardEnd();
      }
    });
    nativeFloatWindow.bindAbilityContext(this.context);
    nativeFloatWindow.setRestoreActionHandler((routePayload?: Record<string, Object>): void => {
      if (routePayload && Wire.text(routePayload, 'machine') && Wire.text(routePayload, 'session')) {
        this.pendingNotification = routePayload;
        this.dispatchNotification();
      }
    });
    nativeDesktopStatusBar.setActionHandler((action: DesktopQuickMenuActionId): void => {
      this.handleDesktopStatusBarAction(action);
    });
    nativeDesktopStatusBar.initialize(this.context).catch(() => {});
    nativeHomeShortcuts.loadRecentChats(this.context).catch(() => {});
    phoneTextSize.attach(this.context);
    nativeHandPreference.attach(this.context).catch(() => {});
    try {
      this.callee.on('refreshWidget', (_data: rpc.MessageSequence): rpc.Parcelable => {
        refreshWidgetFromModelNow(this.context, client).catch(() => {});
        return new WidgetCallParcelable();
      });
    } catch (_) {}
    nativeEnvironment.update(this.context.config);
    Strings.bind(this.context.resourceManager);
    deviceLook.initialize(this.context).catch(() => { deviceLook.error = 'device_look_storage_failed'; });
    this.receiveWant(want);
    this.receiveContinuation(want, launchParam);
    if ((want.action === NOTIFICATION_ACTION || want.action === LIVE_VIEW_ACTION) &&
      !this.pendingMeetingGuardEnd && !parseMeetingGuardOpenRequest(Wire.record(want.parameters))) {
      const wantParams = Wire.record(want.parameters);
      if (want.action === LIVE_VIEW_ACTION) {
        const decision = parseLiveViewOpenRoute(wantParams);
        if (decision.kind === 'route') {
          this.pendingNotification = undefined;
          this.pendingXiaoYiRoute = decision.routeJson;
        } else if (decision.kind === 'notification') {
          this.pendingNotification = wantParams;
        }
      } else {
        this.pendingNotification = wantParams;
      }
    }
    client.initialize(this.context).then(() => {
      if (client.bootstrapMetrics) {
        this.lastColdStartMs = client.bootstrapMetrics.totalMs;
      }
      if (client.demo) {
        nativeWorkScheduler.cancelPeriodicRefresh(this.context);
      } else if (client.profile.id) {
        if (typeof nativeWorkScheduler.scheduleAdaptiveRefresh === 'function') {
          nativeWorkScheduler.scheduleAdaptiveRefresh(this.context).catch(() => {});
        } else {
          nativeWorkScheduler.schedulePeriodicRefresh(this.context);
        }
      }
      this.reconcileBackgroundWorkOnResume();
      syncHomeShortcutsFromModel(client, this.context);
      nativeDesktopStatusBar.syncFromModel(client, this.context).catch(() => {});
      nativeFloatWindow.syncFromModel(client);
      this.syncFloatWindowPulse(client);
      if (!this.visible) return;
      this.context.getApplicationContext().setColorMode(client.appearance === 1 ? ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT :
        client.appearance === 2 ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_NOT_SET);
      this.dispatchNotification();
      this.dispatchMeetingGuardEnd();
      this.dispatchXiaoYiRoute();
      this.consumeShareHandoffOnResume();
    }).catch(() => { client.error = 'failed'; client.ready = true; });
  }
  private reconcileBackgroundWorkOnResume(): void {
    if (!client.ready) return;
    if (client.connected && !this.reconcilingBackgroundFlag) {
      this.reconcilingBackgroundFlag = true;
      nativeWorkScheduler.peekReconcileNeededOnResume(this.context).then(async (flag): Promise<void> => {
        if (flag && flag.pendingCount > 0 && client.ready && client.connected) {
          await client.reconcileWrites();
          await nativeWorkScheduler.clearReconcileNeededOnResume(this.context);
        }
      }).catch(() => {}).finally((): void => {
        this.reconcilingBackgroundFlag = false;
      });
    }
    if ((client.connected || client.demo) && !this.drainingWidgetToggles) {
      this.drainingWidgetToggles = true;
      drainPendingWidgetTodoToggles(this.context, client).catch(() => {}).finally((): void => {
        this.drainingWidgetToggles = false;
      });
    }
  }
  private receiveWant(want: Want): void {
    const params = Wire.record(want.parameters);
    const guardRecordingId = parseMeetingGuardEndRequest(params);
    if (guardRecordingId) {
      this.pendingNotification = undefined;
      this.meetingGuardSwitchedProfile = false;
      this.pendingMeetingGuardEnd = {
        recordingId: guardRecordingId,
        profile: Wire.text(params, 'profile'),
        manager: Wire.text(params, 'manager')
      };
      return;
    }
    if (parseMeetingGuardOpenRequest(params)) {
      this.pendingNotification = undefined;
      this.pendingXiaoYiRoute = meetingGuardOpenRouteJson(params);
      return;
    }
    nativeMeetingServices.receive(params);
    const uri = want.uri || '';
    if (phonePasswordLogin.receive(uri)) return;
    if (uri.length <= 16384 && isPairingLink(uri)) { client.pairingLink = uri; return; }
    if (want.action !== NOTIFICATION_ACTION) {
      const handoffToken = extractShareHandoffTokenFromWant(uri, params);
      if (handoffToken) {
        this.shareGeneration++;
        this.pendingShareHandoffToken = handoffToken;
        return;
      }
      if (ShareReceiver.isShareWant(want)) {
        const gen = ++this.shareGeneration;
        ShareReceiver.parseWant(want).then((shared) => {
          if (gen === this.shareGeneration && !this.destroyed && shared.hasContent && shared.route) {
            this.pendingXiaoYiRoute = JSON.stringify(shared.route);
            this.dispatchXiaoYiRoute();
          }
        }).catch(() => {});
        return;
      }
      this.shareGeneration++;
      const shortcutId = parseShortcutWant(params);
      if (shortcutId) {
        const decided = resolveShortcutRoute(shortcutId);
        this.pendingXiaoYiRoute = JSON.stringify(Wire.payload(['dest'], [decided.dest]));
        return;
      }
      const cachedRecents = readCachedRecentChatShortcutsSync(this.context);
      const rawShortcutAction = Wire.text(params, 'personaShortcutAction') || (want.action || '');
      if (
        rawShortcutAction === SHORTCUT_ACTION_OPEN_CHAT &&
        !Wire.text(params, 'machine') &&
        cachedRecents.length === 0
      ) {
        const gen = ++this.shareGeneration;
        nativeHomeShortcuts.loadRecentChats(this.context).then((loaded) => {
          if (gen !== this.shareGeneration || this.destroyed) return;
          const resolved = parseHomeLaunchWant(want.action, params, loaded);
          if (resolved) {
            this.pendingXiaoYiRoute = encodeHomeShortcutRoute(resolved);
            this.dispatchXiaoYiRoute();
          }
        }).catch(() => {});
        return;
      }
      const homeRoute = parseHomeLaunchWant(want.action, params, cachedRecents);
      if (homeRoute) {
        this.pendingXiaoYiRoute = encodeHomeShortcutRoute(homeRoute);
        return;
      }
      const deepLink = Wire.text(params, 'deep_link');
      const route = parseXiaoYiWant(uri || deepLink, params);
      if (route) { this.pendingXiaoYiRoute = JSON.stringify(route); return; }
      if (!uri && params['personaPage'] === 'projects') client.projectsRequested = true;
    }
  }
  private receiveContinuation(want: Want, launchParam?: AbilityConstant.LaunchParam): void {
    const params = Wire.record(want.parameters);
    const isContinuation = launchParam?.launchReason === AbilityConstant.LaunchReason?.CONTINUATION ||
      params['personaContinuation'] !== undefined;
    if (isContinuation) {
      client.queueContinuation(params['personaContinuation']);
    }
  }
  onNewWant(want: Want, launchParam: AbilityConstant.LaunchParam): void {
    nativeEnvironment.update(this.context.config);
    this.receiveWant(want);
    this.receiveContinuation(want, launchParam);
    if ((want.action === NOTIFICATION_ACTION || want.action === LIVE_VIEW_ACTION) &&
      !this.pendingMeetingGuardEnd && !parseMeetingGuardOpenRequest(Wire.record(want.parameters))) {
      const wantParams = Wire.record(want.parameters);
      if (want.action === LIVE_VIEW_ACTION) {
        const decision = parseLiveViewOpenRoute(wantParams);
        if (decision.kind === 'route') {
          this.pendingNotification = undefined;
          this.pendingXiaoYiRoute = decision.routeJson;
        } else if (decision.kind === 'notification') {
          this.pendingXiaoYiRoute = '';
          this.pendingNotification = wantParams;
          this.dispatchNotification();
        }
      } else {
        this.pendingNotification = wantParams;
        this.dispatchNotification();
      }
    }
    this.dispatchMeetingGuardEnd();
    this.dispatchXiaoYiRoute();
    this.consumeShareHandoffOnResume();
  }
  onContinue(wantParam: Record<string, Object>): AbilityConstant.OnContinueResult {
    const profileId = client.profile ? (client.profile.id || '') : '';
    const managerId = client.demo ? '' : (client.profile ? (client.profile.manager || '') : '');
    if (!client.ready || (!client.demo && !profileId)) {
      return AbilityConstant.OnContinueResult.REJECT;
    }
    const selectedKind = client.selected ? (client.selected.kind || '') : '';
    const inferredKind = selectedKind ||
      (client.section === 10 ? 'recordings' : client.section === 12 ? 'overview' : client.section === 13 ? 'resources' : '');
    const encoded = encodeContinuationState({
      section: client.section,
      routeKind: inferredKind,
      machineId: client.selected ? (client.selected.machine || '') : '',
      sessionId: client.selected ? (client.selected.session || client.selected.id || '') : '',
      draftPreview: client.draft,
      workbenchTab: client.continuationWorkbenchTab,
      inspectorOpen: client.continuationInspectorOpen === true,
      demoMode: client.demo,
      profileScope: client.demo ? 'demo' : profileId,
      managerId: managerId
    });
    if (!encoded) return AbilityConstant.OnContinueResult.REJECT;
    wantParam['personaContinuation'] = encoded;
    return AbilityConstant.OnContinueResult.AGREE;
  }
  onWindowStageRestore(stage: window.WindowStage): void {
    nativeEnvironment.bindWindow(stage.getMainWindowSync());
    nativeFloatWindow.bindWindowStage(stage, this.context);
    stage.loadContent('pages/Index', (error) => { if (error.code) client.error = 'failed'; });
  }
  onConfigurationUpdate(_configuration: Configuration): void {
    phoneTextSize.refresh(_configuration.fontSizeScale || 0);
    nativeEnvironment.update(_configuration);
    if (client.language === 'default') { Strings.refresh(); client.announceLanguage(); }
    nativeDesktopStatusBar.refreshForLocaleOrLock().catch(() => {});
  }
  private dispatchNotification(): void {
    if (!this.visible || !client.ready || !this.pendingNotification) return;
    const target = this.pendingNotification; this.pendingNotification = undefined;
    client.openNotification(target).catch(() => {});
  }
  private dispatchMeetingGuardEnd(): void {
    if (this.destroyed || !this.pendingMeetingGuardEnd || this.meetingGuardDispatching) return;
    const req = this.pendingMeetingGuardEnd;
    this.meetingGuardDispatching = true;
    void this.performMeetingGuardEnd(req).finally((): void => {
      this.meetingGuardDispatching = false;
    });
  }
  private async performMeetingGuardEnd(req: PendingMeetingGuardEnd): Promise<void> {
    try {
      const localStopped = await KnowledgeRecording.stopActiveCaptureById(req.recordingId);
      if (localStopped) {
        if (this.pendingMeetingGuardEnd === req) this.pendingMeetingGuardEnd = undefined;
        return;
      }
    } catch (_) {}
    if (!client.ready) return;
    if (client.demo) {
      if (this.pendingMeetingGuardEnd === req) this.pendingMeetingGuardEnd = undefined;
      return;
    }
    if (req.profile && client.profile.id !== req.profile) {
      const saved = Array.isArray(client.profiles)
        ? client.profiles.find((p) => p.id === req.profile)
        : undefined;
      if (!saved) {
        if (this.pendingMeetingGuardEnd === req) this.pendingMeetingGuardEnd = undefined;
        return;
      }
      if (!this.meetingGuardSwitchedProfile && typeof client.selectProfile === 'function') {
        this.meetingGuardSwitchedProfile = true;
        try {
          await client.selectProfile(saved, false, true);
        } catch (_) {}
      }
      if (this.destroyed || req.profile !== client.profile.id) {
        return;
      }
    }
    if (!client.connected) {
      return;
    }
    if (this.pendingMeetingGuardEnd === req) {
      this.pendingMeetingGuardEnd = undefined;
    }
    this.meetingGuardSwitchedProfile = false;
    try {
      activeRecordingsStore.configure(client);
      const result = await activeRecordingsStore.stopRecording(client, req.recordingId, req.manager);
      if (!result) {
        const status = activeRecordingsStore.lastFailureStatus || 0;
        const code = activeRecordingsStore.lastFailureCode || '';
        const key = (status || code)
          ? meetingGuardEndFailureKey(status, code)
          : (activeRecordingsStore.lastError || 'supervision_meeting_stop_failed');
        const message = tr(key);
        if (this.visible) toastCenter.error(message);
        else await nativeNotifications.reportMeetingStopFailure(message);
      }
    } catch (err) {
      let key = 'supervision_meeting_stop_failed';
      if (err instanceof HttpFailure) {
        key = meetingGuardEndFailureKey(err.status, err.code);
      }
      const message = tr(key);
      if (this.visible) toastCenter.error(message);
      else await nativeNotifications.reportMeetingStopFailure(message);
    }
  }
  private dispatchXiaoYiRoute(): void {
    if (!this.visible || !client.ready || !this.pendingXiaoYiRoute) return;
    const route = this.pendingXiaoYiRoute; this.pendingXiaoYiRoute = '';
    client.openXiaoYiRoute(route);
  }
  private consumeShareHandoffOnResume(): void {
    if (this.destroyed || !this.visible || !client.ready) return;
    if (this.consumingShareHandoff) {
      this.pendingShareHandoffRecheck = true;
      return;
    }
    if (typeof consumePendingShareHandoff !== 'function') return;
    this.consumingShareHandoff = true;
    const expected = this.pendingShareHandoffToken;
    this.pendingShareHandoffToken = '';
    consumePendingShareHandoff(this.context, expected).then((envelope): void => {
      if (this.destroyed) return;
      if (envelope && typeof client.receiveShareHandoff === 'function') {
        client.receiveShareHandoff(envelope);
      }
    }).catch(() => {}).finally((): void => {
      this.consumingShareHandoff = false;
      if (this.pendingShareHandoffRecheck) {
        this.pendingShareHandoffRecheck = false;
        this.consumeShareHandoffOnResume();
      }
    });
  }
  onWindowStageCreate(stage: window.WindowStage): void {
    nativeEnvironment.bindWindow(stage.getMainWindowSync());
    nativeFloatWindow.bindWindowStage(stage, this.context);
    stage.loadContent('pages/Index', (error) => { if (error.code) client.error = 'failed'; });
  }
  private syncFloatWindowPulse(model: ClientModel): void {
    const dirRows = model.directoryReady && Array.isArray(model.directorySessions) ? model.directorySessions : [];
    const baseRows = Array.isArray(model.sessions) ? model.sessions : [];
    const rows = dirRows.length ? dirRows : baseRows;
    let needsYou = 0;
    let working = 0;
    let unread = 0;
    let topTitle = '';
    let topManager = '';
    let topMachine = '';
    let topSession = '';
    for (const row of rows) {
      if (row.kind !== 'session') continue;
      const data = row.data();
      if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant') || Wire.bool(data, 'hidden_by_directory')) continue;
      const rawState = row.state || Wire.text(data, 'status');
      if (Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked') {
        needsYou++;
        if (!topTitle) {
          topTitle = row.title || Wire.text(data, 'title') || row.id;
          topManager = row.manager || model.profile?.manager || '';
          topMachine = row.machine;
          topSession = row.session || row.id;
        }
      } else if (Wire.bool(data, 'working') || rawState === 'working' || rawState === 'running') {
        working++;
      } else if (rawState === 'done' || rawState === 'unread' || Wire.bool(data, 'unread')) {
        unread++;
      }
    }
    nativeFloatWindow.updatePulseSummary({
      hubId: model.profile?.id || (model.demo ? 'demo' : ''),
      scope: typeof model.scope === 'function' ? model.scope() : '',
      connected: model.connected || model.demo,
      needsYou: needsYou,
      working: working,
      unread: unread,
      topPendingTitle: topTitle,
      topPendingManager: topManager,
      topPendingMachine: topMachine,
      topPendingSession: topSession
    });
  }
  private handleDesktopStatusBarAction(action: DesktopQuickMenuActionId): void {
    nativeFloatWindow.focusMainWindow().catch(() => {});
    if (!client.ready) return;
    if (action === 'open_main_chat') {
      client.openXiaoYiRoute(JSON.stringify(Wire.payload(['dest'], ['assistant'])));
      return;
    }
    if (action === 'jump_needs_you') {
      const rows = client.directoryReady && client.directorySessions.length ? client.directorySessions : client.sessions;
      const urgent = rows.find((row) => {
        if (row.kind !== 'session') return false;
        const data = row.data();
        if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant') || Wire.bool(data, 'hidden_by_directory')) return false;
        const rawState = row.state || Wire.text(data, 'status');
        return Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked';
      });
      if (urgent && urgent.machine) {
        const owner = client.directoryOwnerFor(urgent) || client;
        this.pendingNotification = Wire.payload(
          ['profile', 'manager', 'machine', 'session'],
          [owner.profile.id || client.profile.id, owner.profile.manager || client.profile.manager, urgent.machine, urgent.session || urgent.id]
        );
        this.dispatchNotification();
      } else {
        client.openXiaoYiRoute(JSON.stringify(Wire.payload(['dest'], ['agents'])));
      }
    }
  }
  private bindContinuityHooks(): void {
    KnowledgeRecording.onEndedElsewhereNotice = (): void => {
      if (nativeEnvironment.foreground) {
        toastCenter.info(tr('meeting_guard_ended_elsewhere'));
      }
    };
    NativeRecording.onCaptureLifecycle = (active: boolean, id: string, _participant: boolean): void => {
      const leaseKey = 'recording:' + (id || 'active');
      if (active) {
        nativeBackgroundContinuity.acquireContinuousTask(leaseKey, 'audio_recording', tr('background_task_recording_title')).catch(() => {});
      } else {
        nativeBackgroundContinuity.releaseContinuousTask(leaseKey).catch(() => {});
      }
    };
    NativeRecording.onPlaybackLifecycle = (active: boolean, id: string, title: string): void => {
      const leaseKey = 'playback:' + (id || 'active');
      if (active) {
        nativeBackgroundContinuity.acquireContinuousTask(leaseKey, 'audio_playback', title || tr('persona')).catch(() => {});
      } else {
        nativeBackgroundContinuity.releaseContinuousTask(leaseKey).catch(() => {});
      }
    };
    KnowledgeRecording.onRecordingLiveEvent = (
      active: boolean, id: string, topic: string, phase: string, startedAtMs: number, participant: boolean
    ): void => {
      if (active) {
        const livePhase = phase === 'paused' ? 'paused' : phase === 'uploading' ? 'uploading' : 'recording';
        nativeLiveView.startOrUpdateRecording({
          phase: livePhase,
          recordingId: id,
          topic: topic,
          statusText: '',
          startedAtMs: startedAtMs,
          elapsedMs: 0,
          participantMode: participant
        }).catch(() => {});
      } else {
        nativeLiveView.stopRecording().catch(() => {});
      }
    };
    KnowledgeRecording.onUploadLifecycle = (active: boolean, id: string): void => {
      const leaseKey = 'upload:' + (id || 'active');
      if (active) {
        nativeBackgroundContinuity.acquireContinuousTask(leaseKey, 'data_transfer', tr('background_task_transfer_title')).catch(() => {});
      } else {
        nativeBackgroundContinuity.releaseContinuousTask(leaseKey).catch(() => {});
      }
    };
    DeviceFeatures.onVoiceLifecycle = (active: boolean): void => {
      if (active) {
        nativeBackgroundContinuity.acquireContinuousTask('voice:active', 'voip', tr('background_task_voice_title')).catch(() => {});
      } else {
        nativeBackgroundContinuity.releaseContinuousTask('voice:active').catch(() => {});
        if (!this.visible && !urgentCallCenter.hasActiveCall()) client.suspendBackgroundTransport();
      }
    };
    UrgentCallCenter.onUrgentCallLifecycle = (active: boolean, title?: string): void => {
      if (active) {
        nativeBackgroundContinuity.acquireContinuousTask('urgent_call:active', 'voip', title || tr('background_task_voice_title')).catch(() => {});
      } else {
        nativeBackgroundContinuity.releaseContinuousTask('urgent_call:active').catch(() => {});
        if (!this.visible && !deviceFeatures.voiceActive) client.suspendBackgroundTransport();
      }
    };
  }
  private pushInvalidationHost(): PushInvalidationHost {
    return {
      isActive: (): boolean => !this.destroyed && this.visible && !client.demo,
      isReady: (): boolean => client.ready && client.connected && typeof client.refresh === 'function',
      currentOwner: (): PushInvalidationOwner => {
        const owner: PushInvalidationOwner = {
          profile: client.profile?.id || '',
          manager: client.profile?.manager || ''
        };
        return owner;
      },
      runRefresh: async (_scope: PushInvalidationScope, owner: PushInvalidationOwner): Promise<boolean> => {
        if ((client.profile?.id || '') !== owner.profile || (client.profile?.manager || '') !== owner.manager) {
          return false;
        }
        try {
          await client.refresh(true);
          return true;
        } catch (_) {
          return false;
        }
      }
    };
  }

  private handlePushMessage(message: ParsedPushMessage): void {
    if (this.destroyed || client.demo) return;
    // Fail-closed Hub scope fencing: require non-empty matching profile for all Hub-scoped actions.
    if (!message.profile || !client.profile?.id || message.profile !== client.profile.id) {
      return;
    }
    if (message.manager && client.profile?.manager && message.manager !== client.profile.manager) {
      return;
    }
    if (message.fleet) {
      nativeLiveView.receiveFleetEvent(client, message.fleet).catch(() => {});
      return;
    }
    if (message.actionKind === 'silent_invalidate') {
      const scope = message.invalidationScope || 'all';
      if (!this.visible) {
        if (typeof nativeWorkScheduler.flagReconcileNeededOnResume === 'function') {
          nativeWorkScheduler.flagReconcileNeededOnResume(this.context, 1, `push_invalidate:${scope}`).catch(() => {});
        }
      }
      // Record pending refresh durably per owner (survives offline, profile switch, throttling, or failures).
      this.pushInvalidationCoordinator.enqueue(scope, this.pushInvalidationHost(), {
        profile: message.profile,
        manager: message.manager || client.profile?.manager || ''
      });
      return;
    }
    if (message.machine && message.session && this.visible && client.ready) {
      this.pendingNotification = Wire.payload(
        ['profile', 'manager', 'machine', 'session'],
        [message.profile, message.manager || client.profile.manager, message.machine, message.session]
      );
      this.dispatchNotification();
    }
  }
  onMemoryLevel(level: AbilityConstant.MemoryLevel): void {
    // client.trimMemory(level) invokes the registered memory trim hook (clearAgentListSortCaches + clearNativeCoreCaches).
    client.trimMemory(level);
    nativeMemoryOptimizer.handleMemoryLevel(
      level,
      typeof appMemoryOptimizer?.evictFilePages === 'function'
        ? (files: string[]): Promise<void> => appMemoryOptimizer.evictFilePages(files)
        : undefined,
      typeof appMemoryOptimizer?.evictModuleFilePages === 'function'
        ? (modules: string[]): Promise<void> => appMemoryOptimizer.evictModuleFilePages(modules)
        : undefined
    );
  }
  onWindowStageDestroy(): void {
    nativeFloatWindow.closeAllSubWindows().catch(() => {});
    nativeFloatWindow.unbindWindowStage();
    nativeEnvironment.unbindWindow();
  }
  onBackground(): void {
    clipboardOfferWatcher.onBackground();
    documentScanBridge.cancelActive();
    nativeEnvironment.foreground = false;
    nativeHandPreference.onBackground();
    nativeHarmonyShare.suspend();
    NativeDictation.cancelActive();
    if (client.ready && !client.demo && client.profile.id) {
      if (typeof nativeWorkScheduler.scheduleAdaptiveRefresh === 'function') {
        nativeWorkScheduler.scheduleAdaptiveRefresh(this.context).catch(() => {});
      } else {
        nativeWorkScheduler.schedulePeriodicRefresh(this.context);
      }
    }
    this.visible = false;
    this.lifecycle++;
    deviceLook.bind(undefined).catch(() => {});
    const keepRecordingAlive = KnowledgeRecording.hasActiveCapture() && nativeBackgroundContinuity.hasActiveMode('audio_recording');
    const keepVoiceAlive = (deviceFeatures.voiceActive || urgentCallCenter.hasActiveCall()) && nativeBackgroundContinuity.hasActiveMode('voip');
    nativeBackgroundContinuity.runWithSuspendDelay('persona_background_flush', async (): Promise<void> => {
      await Promise.all([
        KnowledgeRecording.backgroundAll(keepRecordingAlive).then(() => {
          if (!keepRecordingAlive) nativeMeetingServices.setRecordingEvent('');
        }),
        deviceFeatures.background(keepVoiceAlive),
        client.background(keepVoiceAlive)
      ]);
    }).catch(() => {});
  }
  onForeground(): void {
    phoneTextSize.refresh(this.context.config.fontSizeScale || 0);
    nativeHandPreference.onForeground();
    nativeHarmonyShare.resume();
    nativeEnvironment.foreground = true;
    nativeMeetingServices.initialize(this.context).catch(() => {});
    nativeEnvironment.update(this.context.config);
    const epoch = ++this.lifecycle; this.visible = true; client.activateForeground();
    if (!client.ready) return;
    nativeNotifications.refresh().then(async (): Promise<void> => {
      if (!this.visible || epoch !== this.lifecycle) return;
      await client.foregrounded();
      if (this.visible && epoch === this.lifecycle) {
        this.dispatchNotification();
        this.dispatchMeetingGuardEnd();
        this.dispatchXiaoYiRoute();
        this.consumeShareHandoffOnResume();
        this.reconcileBackgroundWorkOnResume();
        this.pushInvalidationCoordinator.flush(this.pushInvalidationHost(), true);
        clipboardOfferWatcher.onForeground(this.context, client).catch(() => {});
        nativeDesktopStatusBar.syncFromModel(client, this.context).catch(() => {});
        this.syncFloatWindowPulse(client);
      }
    }).catch(() => { if (this.visible && epoch === this.lifecycle) client.error = 'failed'; });
    deviceFeatures.foreground().catch(() => {});
  }
  onDestroy(): void {
    this.destroyed = true;
    this.shareGeneration++;
    if (this.unsubscribeNet) { this.unsubscribeNet(); this.unsubscribeNet = undefined; }
    if (this.unsubscribeTaskCancel) { this.unsubscribeTaskCancel(); this.unsubscribeTaskCancel = undefined; }
    nativeNetResilience.stop();
    this.pushInvalidationCoordinator.dispose(this.pushInvalidationHost());
    nativePushKit.shutdown();
    NativeRecording.onCaptureLifecycle = undefined;
    NativeRecording.onPlaybackLifecycle = undefined;
    KnowledgeRecording.onRecordingLiveEvent = undefined;
    KnowledgeRecording.onUploadLifecycle = undefined;
    KnowledgeRecording.onEndedElsewhereNotice = undefined;
    DeviceFeatures.onVoiceLifecycle = undefined;
    UrgentCallCenter.onUrgentCallLifecycle = undefined;
    try { this.callee.off('refreshWidget'); } catch (_) {}
    IntentSuggestionsService.resetSchedule();
    phoneTextSize.detach();
    nativeHandPreference.detach();
    nativeHarmonyShare.unregisterAll();
    nativeReadAloud.shutdown().catch(() => {});
    urgentCallCenter.hangUp().catch(() => {});
    nativeVoipCall.cleanup().catch(() => {});
    nativeEnvironment.foreground = false;
    nativeLiveView.stopRecording().catch(() => {});
    nativeLiveView.stopNow().catch(() => {});
    nativeBackgroundContinuity.stopAll().catch(() => {});
    NativeDictation.cancelActive();
    clipboardOfferWatcher.onBackground();
    documentScanBridge.cancelActive();
    nativeEnvironment.unbindWindow();
    nativeDesktopStatusBar.shutdown().catch(() => {});
    nativeFloatWindow.shutdown().catch(() => {});
    this.visible = false;
    this.lifecycle++;
    this.pendingNotification = undefined;
    this.pendingMeetingGuardEnd = undefined;
    this.meetingGuardDispatching = false;
    this.meetingGuardSwitchedProfile = false;
    this.pendingXiaoYiRoute = '';
    this.pendingShareHandoffToken = '';
    this.pendingShareHandoffRecheck = false;
    deviceLook.bind(undefined).catch(() => {});
    KnowledgeRecording.backgroundAll().catch(() => {});
    deviceFeatures.background().catch(() => {});
    client.shutdown().catch(() => {});
  }
}
