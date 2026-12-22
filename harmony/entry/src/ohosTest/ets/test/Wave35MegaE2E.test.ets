import { describe, expect, it } from '@ohos/hypium';
import { cryptoFramework } from '@kit.CryptoArchitectureKit';
import { nativeTestContext } from './NativeContext';
import {
  assistantWatchDeletePath,
  assistantWatchPausePath,
  assistantWatchResumePath,
  assistantWatchesEventMatchesManager,
  assistantWatchesManagerHeaders,
  assistantWatchesPath,
  extractAssistantWatchesEventManager,
  isMeaningfulWatchTimestamp,
  parseAssistantWatchesListResponse,
  reconcileWatchesWithPending,
  withWatchStatus
} from '../../../main/ets/core/AssistantWatches';
import type { HarmonyAssistantWatch } from '../../../main/ets/core/AssistantWatches';
import {
  buildMeshRouteCandidates,
  candidateTlsPin,
  parsePairingLink,
  verifyMemberOrPrimaryHealth
} from '../../../main/ets/core/MeshPairing';
import type { MeshRouteCandidate } from '../../../main/ets/core/MeshPairing';
import { measureHubRoutes, raceHubRoutes } from '../../../main/ets/core/HubRouteSelection';
import type { RouteClock } from '../../../main/ets/core/HubRouteSelection';
import {
  blockReasonToStringKey,
  countLaterTurns,
  evaluateRewindEligibility,
  projectBranchView,
  resolveBranchStep,
  splitEditablePrefix
} from '../../../main/ets/core/RewindEdit';
import type {
  BranchPayload,
  RewindEligibilityItem,
  RewindEligibilitySession
} from '../../../main/ets/core/RewindEdit';
import type { JsonObject, TranscriptItem } from '../../../main/ets/core/Domain';
import {
  extensionStreamManagerOverride,
  resolveVoiceExtensionManager,
  voiceDiscoveryHeaders,
  voiceExtensionHeaders,
  voiceSettingsTargetForNotice,
  voiceTimbrePreferenceKey,
  voiceWebSocketPath
} from '../../../main/ets/core/VoiceManagerRouting';
import {
  describeAnsweredBy,
  describeAnsweredVia,
  extractCardProvenance,
  formatElapsedRecordingClock,
  formatGpuSummaryText,
  isValidMeetingLimitMinutes,
  isValidMeetingQuietMinutes,
  parseActiveRecordingsNow,
  parseMachineGpus,
  parseMeetingReminderFrame,
  reorderPinnedKeys,
  resolveInChatScreenMode
} from '../../../main/ets/core/SupervisionFleet';
import {
  NativeScreenVideo,
  ScreenVideoDecoderSession
} from '../../../main/ets/platform/NativeScreenVideo';
import {
  SCREEN_VIDEO_FRAME_FLAG_KEYFRAME,
  SCREEN_VIDEO_MSG_FRAME,
  SCREEN_VIDEO_MSG_START,
  ScreenVideoParser,
  buildScreenVideoTierLadder,
  combineFormatAndSampleToAnnexB,
  computeScreenVideoBudget,
  computeStableInlineHeight,
  decodeScreenVideoMessage,
  encodeFrameMessage,
  encodeStartMessage,
  isScreenVideoReady,
  mapScreenVideoCloseCode,
  mapScreenVideoPausedReason,
  parseScreenVideoAdvertise,
  screenVideoConnectPath
} from '../../../main/ets/core/ScreenVideoProtocol';
import { RFBAuth } from '../../../main/ets/core/RFBAuth';
import {
  buildDesktopStatusBarMenuSpecs,
  canOpenDetachedSubwindow,
  canShowPopOutControls,
  createInitialMultiWindowSnapshot,
  isDesktop2in1Device,
  isTabletOr2in1Device,
  projectDesktopStatusBarPayload,
  registerDetachedSubwindow,
  resolveFloatViewSizePx,
  resolveSubwindowGeometry,
  shouldStopFloatViewOnForget,
  subwindowsToCloseOnDisconnect,
  subwindowsToCloseOnForgetHub,
  subwindowsToCloseOnScopeChange
} from '../../../main/ets/core/MultiWindowState';
import type { DetachedWindowDescriptor, StatusBarStrings } from '../../../main/ets/core/MultiWindowState';
import { NativeDesktopStatusBar } from '../../../main/ets/platform/NativeDesktopStatusBar';
import { NativeFloatWindow } from '../../../main/ets/platform/NativeFloatWindow';
import {
  nativeCoreContinuityAvailable,
  registerNativeCoreContinuity
} from '../../../main/ets/platform/NativeCore';
import { CoreContinuityDriver } from '../../../main/ets/core/CoreContinuityDriver';
import { TransportBackpressureQueue } from '../../../main/ets/core/TransportBackpressure';
import {
  OfflineOutboxQueue,
  canAutoSendOfflineItem,
  canManualSendOfflineItem
} from '../../../main/ets/core/OfflineOutboxQueue';
import type { OfflineOutboxStorage } from '../../../main/ets/core/OfflineOutboxQueue';
import {
  archiveScopeBelongsToHub,
  buildArchiveScope,
  buildFts5MatchQuery,
  decodeArchiveChatKey,
  encodeArchiveChatKey,
  parseArchiveScope,
  rankArchiveHits,
  tokenizeArchiveQuery
} from '../../../main/ets/core/OfflineArchiveSearch';
import type { ArchiveSearchCandidate, ArchiveSearchHit } from '../../../main/ets/core/OfflineArchiveSearch';
import {
  computeCompactFormHeightVp,
  hasAnyShellOverlayOpen,
  hasCompetingShellModalOverlay,
  isAdminSettingsPage,
  isFullHeightPhoneViewport,
  isTriFoldPostureKind,
  isWideShell,
  resolveFoldPostureLabelKey
} from '../../../main/ets/core/ShellRouteState';
import type { ShellOverlayFlags } from '../../../main/ets/core/ShellRouteState';
import {
  executeColdStartStages,
  finalizeColdStartMetrics,
  formatColdStartMetricsSummary
} from '../../../main/ets/models/ClientBootstrap';
import {
  buildShareHandoffEnvelope,
  canDispatchConfirmedSend,
  consumeShareHandoffFromStoreState,
  createInitialShareExtensionState,
  normalizeShareExtensionPayload,
  serializeShareHandoffEnvelope,
  setShareExtensionConfirmArmed,
  setShareExtensionMode
} from '../../../main/ets/core/ShareExtensionFlow';
import type { ShareRecordInput } from '../../../main/ets/core/SharePayload';
import {
  RAG_MAX_PROMPT_BYTES,
  assembleLocalRagPrompt,
  synthesizeExtractiveAnswer,
  toAlphanumericVisionScope
} from '../../../main/ets/core/LocalRagEngine';
import {
  LocalAiBridge,
  setLocalAiCapabilityProbeForTest
} from '../../../main/ets/platform/LocalAiBridge';
import { ConfidentialVault } from '../../../main/ets/platform/ConfidentialVault';
import {
  buildInlineCardResolution,
  buildQuestionResolutionPayload,
  nextQuestionConfirmStep,
  nextWatchToggleState,
  parseAgentCardPayload
} from '../../../main/ets/core/AgentCardPayload';
import type { WatchToggleState } from '../../../main/ets/core/AgentCardPayload';
import {
  parseLiveFormCardState,
  parseLockScreenState,
  sanitizeLockScreenText
} from '../../../main/ets/core/LockScreenLiveFormState';
import {
  INTENT_NAME_PATTERN,
  INTENT_VERSION_PATTERN,
  XIAOYI_INTENT_CATALOG,
  buildSafeSuggestionSeeds
} from '../../../main/ets/core/XiaoYiIntentCatalog';
import {
  buildPushKitDiagnosticsSnapshot,
  maskPushKitToken,
  normalizePushKitStatus
} from '../../../main/ets/core/PushKitDiagnostics';
import { NativePushKit } from '../../../main/ets/platform/NativePushKit';

class MemoryOutboxStorage implements OfflineOutboxStorage {
  private readonly store: Map<string, string> = new Map();
  private readonly revisions: Map<string, number> = new Map();

  async get(key: string): Promise<string> {
    return this.store.get(key) || '';
  }

  async put(key: string, value: string): Promise<void> {
    this.store.set(key, value);
  }

  async remove(key: string): Promise<void> {
    this.store.delete(key);
  }

  revision(key: string): number {
    return this.revisions.get(key) || 0;
  }

  accepts(key: string, expected: number): boolean {
    return (this.revisions.get(key) || 0) === expected;
  }

  bumpRevision(key: string): void {
    this.revisions.set(key, (this.revisions.get(key) || 0) + 1);
  }
}

function dhBytes(value: bigint, width: number): Uint8Array {
  const text = value.toString(16).padStart(width * 2, '0');
  const out = new Uint8Array(width);
  for (let i = 0; i < width; i++) {
    out[i] = parseInt(text.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

function makePatternBuffer(length: number, seed: number): ArrayBuffer {
  const buf = new ArrayBuffer(length);
  const view = new Uint8Array(buf);
  for (let i = 0; i < length; i++) {
    view[i] = (i * 29 + seed) & 0xff;
  }
  return buf;
}

function makeBaseOverlayFlags(): ShellOverlayFlags {
  return {
    phoneSettingsShown: false,
    activityVisible: false,
    readerShown: false,
    directionPermissionsVisible: false,
    spacesShown: false,
    showSheet: false,
    chatSearchShown: false,
    quickPaletteOpen: false,
    shortcutHudOpen: false,
    agentSearching: false,
    projectSearching: false,
    chatForwardChoosing: false,
    starredSheetShown: false,
    exportSheetShown: false,
    archivedSheetShown: false,
    standingAuthSheetShown: false,
    fullSearchSheetShown: false,
    autoChatsSheetShown: false,
    spacesSheetShown: false,
    directionsSheetShown: false,
    notificationsSheetShown: false,
    weeklyReviewSheetShown: false,
    urgentCallOverlayVisible: false,
    pushInterceptsSheetShown: false,
    ownerApprovalSheetShown: false,
    storageUsageSheetShown: false,
    topicsSheetShown: false,
    closeSpaceSheetOpen: false,
    tokenUsageOpen: false,
    navigationOrderSheetShown: false,
    chatTitleMenuVisible: false,
    chatBodyMenuVisible: false,
    moduleMenuShown: false,
    messageLiftActive: false
  };
}

function makeStatusBarStrings(): StatusBarStrings {
  return {
    appTitle: 'Persona',
    disconnectedLabel: 'Disconnected',
    lockedSummary: 'Locked',
    needsYouBadge: '{count} needs you',
    workingBadge: '{count} working',
    unreadBadge: '{count} unread',
    allCaughtUp: 'All caught up',
    menuOpenMainChat: 'Open Main Chat',
    menuJumpNeedsYou: 'Jump to Needs You',
    menuToggleQuickCommand: 'Toggle Quick Command',
    menuDetachCode: 'Detach Code Window',
    menuDockCode: 'Dock Code Window'
  };
}

export default function wave35MegaE2ETests(): void {
  describe('Wave35MegaE2ETest', (): void => {
    it('verifies_wave31_watches_mesh_rewind_voice_and_supervision', 0, async (): Promise<void> => {
      // 1. AssistantWatches
      expect(assistantWatchesPath({ status: 'active', space: 'ops' })).assertEqual('/api/v1/assistant/watches?status=active&space=ops');
      expect(assistantWatchPausePath('watch/1')).assertEqual('/api/v1/assistant/watches/watch%2F1/pause');
      expect(assistantWatchResumePath('w1')).assertEqual('/api/v1/assistant/watches/w1/resume');
      expect(assistantWatchDeletePath('w1')).assertEqual('/api/v1/assistant/watches/w1');
      const mgrHeaders = assistantWatchesManagerHeaders('mgr-ops');
      expect(mgrHeaders !== undefined && mgrHeaders['X-Persona-Manager'] === 'mgr-ops').assertTrue();

      const watchRow1: Record<string, Object> = {
        'id': 'w-deploy',
        'title': 'CI release watch',
        'source': 'github',
        'status': 'active',
        'on_match': 'wake',
        'trigger_count': 2,
        'last_triggered_at': '2026-12-04T10:00:00Z'
      };
      const watchRow2: Record<string, Object> = {
        'id': 'w-mail',
        'title': 'Digest watch',
        'source': 'mail',
        'status': 'paused',
        'last_triggered_at': '1970-01-01T00:00:00Z'
      };
      const watchListRaw: Record<string, Object> = { 'watches': [watchRow1, watchRow1, watchRow2] };
      const watchesSnap = parseAssistantWatchesListResponse(watchListRaw);
      expect(watchesSnap.watches.length).assertEqual(2);
      expect(watchesSnap.counts.active).assertEqual(1);
      expect(watchesSnap.counts.paused).assertEqual(1);
      expect(isMeaningfulWatchTimestamp('2026-12-04T10:00:00Z')).assertTrue();
      expect(watchesSnap.watches[1].last_triggered_at).assertEqual('');

      const pausedCopy = withWatchStatus(watchesSnap.watches[0], 'paused', 'Paused');
      const pendingMap = new Map<string, HarmonyAssistantWatch>();
      pendingMap.set('w-deploy', pausedCopy);
      const reconciled = reconcileWatchesWithPending(watchesSnap.watches, pendingMap, new Set<string>(['w-mail']));
      expect(reconciled.length).assertEqual(1);
      expect(reconciled[0].status).assertEqual('paused');
      expect(extractAssistantWatchesEventManager('{"manager":"mgr-ops"}')).assertEqual('mgr-ops');
      expect(assistantWatchesEventMatchesManager(undefined, 'assistant', 'assistant')).assertTrue();
      expect(assistantWatchesEventMatchesManager('mgr-b', 'mgr-a', 'assistant')).assertFalse();

      // 2. MeshPairing (via + zero SPKI pin leak)
      const secretPinToken = 'pair-secret-token-never-leak';
      const pairingUrl =
        'persona://pair?url=https%3A%2F%2F127.0.0.1%3A8443&token=' + secretPinToken +
        '&hub=hub-center-1&fp=sha256-center-pin' +
        '&via=https%3A%2F%2Frelay-a.example.com&via=https%3A%2F%2Frelay-b.example.com';
      const parsedPair = parsePairingLink(pairingUrl);
      expect(parsedPair.usesViaPairing).assertTrue();
      expect(parsedPair.via.length).assertEqual(2);
      expect(parsedPair.pin).assertEqual('sha256-center-pin');

      let badViaError = '';
      try {
        parsePairingLink('persona://pair?url=https%3A%2F%2F127.0.0.1%3A8443&token=' + secretPinToken + '&via=http%3A%2F%2Finsecure.example.com');
      } catch (err) {
        badViaError = (err as Error).message;
      }
      expect(badViaError).assertEqual('invalid_pairing');
      expect(badViaError.includes(secretPinToken)).assertFalse();

      const candidates = buildMeshRouteCandidates(parsedPair.baseUrl, parsedPair.alt, parsedPair.via, parsedPair.pin);
      expect(candidates.length).assertEqual(3);
      expect(candidates[0].isVia).assertFalse();
      expect(candidates[0].pin).assertEqual('sha256-center-pin');
      expect(candidates[1].isVia).assertTrue();
      expect(candidates[1].pin).assertEqual('');
      expect(candidates[2].isVia).assertTrue();
      expect(candidates[2].pin).assertEqual('');
      expect(candidateTlsPin('sha256-center-pin', true)).assertEqual('');
      expect(candidateTlsPin('sha256-center-pin', false)).assertEqual('sha256-center-pin');

      const memberCenter: Record<string, Object> = {
        'hub_id': 'hub-center-1',
        'name': 'Center Hub'
      };
      const memberHealthRaw: Record<string, Object> = {
        'ok': true,
        'hub_id': 'hub-member-1',
        'center': memberCenter
      };
      const healthVerify = verifyMemberOrPrimaryHealth(memberHealthRaw, 'hub-center-1', true);
      expect(healthVerify.accepted).assertTrue();
      expect(healthVerify.matchedViaCenter).assertTrue();
      expect(healthVerify.hubId).assertEqual('hub-center-1');

      let elapsed = 0;
      let latestTimer = 0;
      let delayMs = -1;
      const timers = new Map<number, () => void>();
      const clock: RouteClock = {
        now: (): number => elapsed,
        setTimer: (callback: () => void, delay: number): number => {
          delayMs = delay;
          latestTimer++;
          timers.set(latestTimer, callback);
          return latestTimer;
        },
        clearTimer: (id: number): void => { timers.delete(id); }
      };
      const starts: string[] = [];
      const completions = new Map<string, (value: string) => void>();
      const pendingRace = raceHubRoutes<string>(
        candidates,
        (candidate: MeshRouteCandidate): Promise<string> => {
          starts.push(candidate.url);
          return new Promise<string>((resolve): void => { completions.set(candidate.url, resolve); });
        },
        (): boolean => true,
        clock
      );
      expect(starts.length).assertEqual(1);
      expect(starts[0]).assertEqual(candidates[0].url);
      expect(delayMs).assertEqual(200);
      const stagger = timers.get(latestTimer);
      if (!stagger) throw new Error('missing_stagger_timer');
      elapsed = delayMs;
      stagger();
      expect(starts.length).assertEqual(2);
      expect(starts[1]).assertEqual(candidates[1].url);

      const primaryComplete = completions.get(candidates[0].url);
      const memberComplete = completions.get(candidates[1].url);
      if (!primaryComplete || !memberComplete) throw new Error('missing_route_probe');
      elapsed = 260;
      primaryComplete(candidates[0].url);
      await Promise.resolve();
      await Promise.resolve();
      elapsed = 300;
      memberComplete(candidates[1].url);
      const raced = await pendingRace;
      expect(raced.winner?.url).assertEqual(candidates[1].url);
      expect(raced.attempts[0].rttMs).assertEqual(260);
      expect(raced.attempts[1].rttMs).assertEqual(100);
      expect(starts.length).assertEqual(2);

      const recheckStarts: string[] = [];
      const pendingMeasurements = measureHubRoutes<string>(
        candidates,
        async (candidate: MeshRouteCandidate): Promise<string> => {
          recheckStarts.push(candidate.url);
          if (candidate.url === candidates[2].url) throw new Error('hub_identity_mismatch');
          return candidate.url;
        },
        (): boolean => true,
        clock
      );
      expect(recheckStarts.length).assertEqual(candidates.length);
      const measurements = await pendingMeasurements;
      expect(measurements.length).assertEqual(candidates.length);
      expect(measurements[0].ok).assertTrue();
      expect(measurements[1].ok).assertTrue();
      expect(measurements[2].ok).assertFalse();
      expect(measurements[2].error?.message).assertEqual('hub_identity_mismatch');

      // 3. RewindEdit
      const assistantSession: RewindEligibilitySession = {
        sessionId: 's-assistant-main',
        assistant: true,
        agent: 'claude',
        isSubagent: false,
        guest: false,
        archived: false,
        readOnly: false,
        state: 'offline',
        starting: false,
        pendingInteractions: 0,
        hasQueuedMessages: false,
        hasPendingInput: false,
        switching: false,
        localSending: false,
        capabilities: { read: true, send: true, rewind: true, editInPlace: true }
      };
      const userItem: RewindEligibilityItem = {
        id: 'u-1',
        role: 'user',
        kind: 'text',
        text: 'Check status',
        hasImages: false,
        imageOnly: false,
        queued: false,
        wake: false,
        from: '',
        injected: false,
        sourceKind: '',
        beforeCompact: false,
        retiredSegment: false
      };
      const rewElig = evaluateRewindEligibility('full', assistantSession, userItem);
      expect(rewElig.canRewind).assertTrue();
      expect(rewElig.canEditInPlace).assertTrue();
      expect(rewElig.confirmNotice).assertEqual('assistant_baseline');
      expect(blockReasonToStringKey('before_compact')).assertEqual('session_revision_before_compact');

      const branchPayload: BranchPayload = {
        branch_id: 'br-1',
        group_id: 'grp-1',
        anchor_item_id: '0#0',
        replaced_item_id: '1#0',
        version_index: 1,
        read_only: true,
        partial: false,
        item_count: 1,
        items: [{ id: '1b#0', seq: 2, role: 'user', kind: 'text', text: 'Alt prompt' }],
        feed: []
      };
      const activeItems: TranscriptItem[] = [
        { id: '0#0', seq: 1, role: 'assistant', kind: 'text', text: 'Ready' },
        {
          id: '1#0',
          seq: 2,
          role: 'user',
          kind: 'text',
          text: 'Main prompt',
          branch_group: {
            group_id: 'grp-1',
            anchor_item_id: '0#0',
            current_index: 2,
            total: 2,
            versions: [
              { version_index: 1, branch_id: 'br-1' },
              { version_index: 2, current: true }
            ]
          }
        }
      ];
      const payloadsMap: Record<string, BranchPayload> = { 'br-1': branchPayload };
      const emptyFeed: JsonObject[] = [];
      const proj = projectBranchView({
        active_items: activeItems,
        active_feed: emptyFeed,
        tail_branches: [],
        branch_payloads: payloadsMap,
        selected_branch: { group_id: 'grp-1', branch_id: 'br-1' }
      });
      expect(proj.viewing_history).assertTrue();
      expect(proj.composer_read_only).assertTrue();
      expect(proj.visible_item_ids.join(',')).assertEqual('0#0,1b#0');
      const stepBack = resolveBranchStep(activeItems, null, 'grp-1', -1);
      expect(stepBack.kind).assertEqual('branch');
      const turnCounts = countLaterTurns(activeItems, '0#0', (id: string): string => id);
      expect(turnCounts.turnsAfter).assertEqual(1);
      const prefixSplit = splitEditablePrefix('[ctx]\nEdit me', 'Edit me');
      expect(prefixSplit.prefix).assertEqual('[ctx]\n');
      expect(prefixSplit.editable).assertEqual('Edit me');

      // 4. VoiceManagerRouting
      expect(resolveVoiceExtensionManager('assistant', 'assistant')).assertEqual('');
      expect(resolveVoiceExtensionManager('mgr-voice', 'assistant')).assertEqual('mgr-voice');
      const suppressHeaders = voiceExtensionHeaders('', 'mgr-voice', 'assistant');
      expect(suppressHeaders !== undefined && suppressHeaders['X-Persona-Manager'] === '').assertTrue();
      const discHeaders = voiceDiscoveryHeaders('mgr-voice');
      expect(discHeaders !== undefined && discHeaders['X-Persona-Manager'] === '').assertTrue();
      expect(voiceWebSocketPath('tts-pro', 'mgr-voice')).assertEqual('/api/v1/extensions/tts-pro/ws?manager=mgr-voice');
      expect(extensionStreamManagerOverride('/api/v1/extensions/tts-pro/ws?manager=mgr-voice', '')).assertEqual('mgr-voice');
      expect(voiceTimbrePreferenceKey('grp', 'tts-pro', 'mgr-voice')).assertEqual('voice.timbre.grp.tts-pro@mgr-voice');
      const target = voiceSettingsTargetForNotice('tts-pro', 'mgr-voice', 'model_not_configured', 'assistant', '');
      expect(target !== undefined && target.page === 'model_purpose' && target.id === 'plugin.tts-pro').assertTrue();

      // 5. SupervisionFleet
      const prov = extractCardProvenance({
        'answered_by': 'assistant',
        'answered_via': { 'kind': 'device', 'device': 'Watch', 'owner': true }
      });
      expect(prov.answeredBy).assertEqual('assistant');
      expect(describeAnsweredBy(prov.answeredBy)?.key).assertEqual('delegate_answered_title');
      expect(describeAnsweredVia(prov.answeredVia)?.param).assertEqual('Watch');

      const recs = parseActiveRecordingsNow({
        'now': [{ 'id': 'REC-1', 'name': 'Standup', 'device': 'watch', 'started_at': '2026-12-04T09:00:00Z' }]
      });
      expect(recs.length).assertEqual(1);
      expect(recs[0].id).assertEqual('rec-1');
      expect(formatElapsedRecordingClock(1000, 66000)).assertEqual('01:05');
      expect(parseMeetingReminderFrame({ 'type': 'reminder', 'reason': 'quiet', 'minutes': 20 })?.reason).assertEqual('quiet');
      expect(isValidMeetingQuietMinutes(20)).assertTrue();
      expect(isValidMeetingLimitMinutes(180)).assertTrue();

      const gpus = parseMachineGpus({
        'gpus': [{
          'index': 0,
          'name': 'RTX 4090',
          'utilization_percent': 64,
          'memory_used_bytes': 8 * 1024 * 1024 * 1024,
          'memory_total_bytes': 24 * 1024 * 1024 * 1024,
          'temp_c': 68
        }]
      });
      expect(gpus.length).assertEqual(1);
      expect(formatGpuSummaryText(gpus[0]).includes('64%')).assertTrue();
      const reordered = reorderPinnedKeys(['s1', 's2', 'hidden'], ['s2'], [['s1'], ['s2']], 'up');
      expect(reordered !== null && reordered[0] === 's2' && reordered[2] === 'hidden').assertTrue();
      expect(resolveInChatScreenMode(true)).assertEqual('split');
      expect(resolveInChatScreenMode(false)).assertEqual('sheet');
    });

    it('verifies_wave32_native_video_mask_ard4096_and_2in1_window', 0, async (): Promise<void> => {
      // 1. NativeScreenVideo N-API capability probe & fastXorMask roundtrip
      const nativeReady = NativeScreenVideo.isNativeAvailable();
      expect(nativeReady).assertTrue();
      const codecs = NativeScreenVideo.probeHardwareCodecs();
      expect(typeof codecs.hevc).assertEqual('boolean');
      expect(typeof codecs.avc).assertEqual('boolean');
      expect(typeof codecs.hevcName).assertEqual('string');
      expect(typeof codecs.avcName).assertEqual('string');

      const maskKey = new Uint8Array([0x5a, 0xa5, 0x3c, 0xc3]);
      const original = makePatternBuffer(4099, 17);
      const work = makePatternBuffer(4099, 17);
      NativeScreenVideo.fastXorMask(work, maskKey);
      const maskedView = new Uint8Array(work);
      const origView = new Uint8Array(original);
      expect(maskedView[0] !== origView[0]).assertTrue();
      NativeScreenVideo.fastXorMask(work, maskKey);
      let roundtripOk = true;
      for (let i = 0; i < origView.length; i++) {
        if (maskedView[i] !== origView[i]) {
          roundtripOk = false;
          break;
        }
      }
      expect(roundtripOk).assertTrue();

      const invalidSession = new ScreenVideoDecoderSession(0, 'hevc', -1);
      expect(invalidSession.isOpen()).assertFalse();
      expect(NativeScreenVideo.destroy(invalidSession)).assertFalse();

      // 2. ScreenVideoProtocol codec + Annex-B + quality budget + tier ladder
      const adv = parseScreenVideoAdvertise({ 'version': 1, 'codecs': ['hevc', 'h264'], 'permission': 'granted', 'asked': true });
      expect(isScreenVideoReady(adv)).assertTrue();
      expect(screenVideoConnectPath('mac-1', 'pair-1')).assertEqual('/api/v1/machines/mac-1/screen/video/connect?pair=pair-1&refusals=close');
      expect(mapScreenVideoCloseCode(4429).fallback).assertEqual('busy');
      expect(mapScreenVideoPausedReason('locked')).assertEqual('locked');

      const startWire = encodeStartMessage({ max_size: 1920, fps: 60, max_kbps: 8000, codecs: ['hevc', 'h264'] });
      const frameWire = encodeFrameMessage({
        number: 7,
        captureMicros: 123456,
        flags: SCREEN_VIDEO_FRAME_FLAG_KEYFRAME,
        sample: new Uint8Array([0x26, 0x01, 0xaa, 0xbb])
      });
      const parser = new ScreenVideoParser();
      const combinedWire = new Uint8Array(startWire.length + frameWire.length);
      combinedWire.set(startWire, 0);
      combinedWire.set(frameWire, startWire.length);
      const rawFirst = parser.push(combinedWire.subarray(0, 9));
      expect(rawFirst.length).assertEqual(0);
      const rawSecond = parser.push(combinedWire.subarray(9));
      expect(rawSecond.length).assertEqual(2);
      expect(rawSecond[0].type).assertEqual(SCREEN_VIDEO_MSG_START);
      expect(rawSecond[1].type).assertEqual(SCREEN_VIDEO_MSG_FRAME);
      const decodedFrame = decodeScreenVideoMessage(rawSecond[1].type, rawSecond[1].body);
      expect(decodedFrame.kind).assertEqual('frame');

      const avccSample = new Uint8Array([0, 0, 0, 3, 0x26, 0x01, 0x88]);
      const annexB = combineFormatAndSampleToAnnexB([new Uint8Array([0x40, 0x01])], avccSample, 4);
      expect(annexB.length).assertEqual(4 + 2 + 4 + 3);
      const cellBudget = computeScreenVideoBudget('cellular', false, false, true, true);
      expect(cellBudget.maxKbps).assertEqual(1500);
      const tiers = buildScreenVideoTierLadder(1920, 1080, 3840, 2160, 2560, 'auto', 12000, 60);
      expect(tiers.length >= 2).assertTrue();
      expect(computeStableInlineHeight(320, 800, 600, 48, 16, 1.6, true)).assertEqual(320);

      // 3. RFBAuth 4096-bit pre-warmed ARD Diffie-Hellman exchange
      const dhParams = cryptoFramework.DHKeyUtil.genDHCommonParamsSpec(4096);
      const serverKeys = await cryptoFramework.createAsyKeyGeneratorBySpec(dhParams).generateKeyPair();
      try {
        const serverPublic = serverKeys.pubKey.getAsyKeySpec(cryptoFramework.AsyKeySpecItem.DH_PK_BN) as bigint;
        const exchange = await RFBAuth.beginARDExchange(dhBytes(dhParams.g, 2), dhBytes(dhParams.p, 512), dhBytes(serverPublic, 512));
        expect(exchange.publicKey.length).assertEqual(512);
        expect(exchange.isCleared).assertFalse();
        const reply = await RFBAuth.sealARDWithExchange(exchange, 'pilot', 'secret-pass');
        expect(exchange.isCleared).assertTrue();
        expect(reply.sealed.length).assertEqual(128);
        expect(reply.publicKey.length).assertEqual(512);
      } finally {
        serverKeys.priKey.clearMem();
      }

      // 4. MultiWindowState + guarded NativeDesktopStatusBar & NativeFloatWindow probes
      expect(isDesktop2in1Device('2in1')).assertTrue();
      expect(isTabletOr2in1Device('tablet')).assertTrue();
      expect(canShowPopOutControls(true, true, 1280)).assertTrue();
      expect(canShowPopOutControls(false, false, 390)).assertFalse();

      const strings = makeStatusBarStrings();
      const lockedProj = projectDesktopStatusBarPayload({
        hubId: 'hub-1',
        scope: 'hub-1|assistant',
        connected: true,
        demo: false,
        screenLocked: true,
        needsYou: 2,
        working: 1,
        unread: 3,
        topPendingTitle: 'Secret command'
      }, strings);
      expect(lockedProj.redacted).assertTrue();
      expect(lockedProj.topPendingTitle).assertEqual('');

      const liveProj = projectDesktopStatusBarPayload({
        hubId: 'hub-1',
        scope: 'hub-1|assistant',
        connected: true,
        demo: false,
        screenLocked: false,
        needsYou: 2,
        working: 1,
        unread: 0,
        topPendingTitle: 'Approve test'
      }, strings);
      expect(liveProj.redacted).assertFalse();
      const menuSpecs = buildDesktopStatusBarMenuSpecs(liveProj, false, strings);
      expect(menuSpecs.length).assertEqual(4);

      expect(canOpenDetachedSubwindow('code', {
        hubId: 'hub-1',
        scope: 'hub-1|assistant',
        connected: true,
        demo: false,
        machineId: 'm1',
        sessionId: 's1',
        windowWidthVp: 1024,
        isPCOrTablet: true
      })).assertTrue();

      const winDesc: DetachedWindowDescriptor = {
        kind: 'code',
        windowName: 'persona_sub_code',
        hubId: 'hub-1',
        manager: 'assistant',
        scope: 'hub-1|assistant',
        machineId: 'm1',
        sessionId: 's1',
        title: 'Code',
        tab: 0,
        openedAtMs: 1000
      };
      let mwSnap = createInitialMultiWindowSnapshot();
      mwSnap = registerDetachedSubwindow(mwSnap, winDesc);
      expect(subwindowsToCloseOnScopeChange(mwSnap, 'hub-2|assistant', 'hub-2').length).assertEqual(1);
      expect(subwindowsToCloseOnForgetHub(mwSnap, 'hub-1').length).assertEqual(1);
      expect(subwindowsToCloseOnDisconnect(mwSnap, 'hub-1', 'hub-1|assistant', false).length).assertEqual(1);
      expect(shouldStopFloatViewOnForget({
        activeSubwindows: mwSnap.activeSubwindows,
        floatViewState: 'running',
        floatViewScope: 'hub-1|assistant',
        floatViewHubId: 'hub-1',
        statusBar: liveProj
      }, 'hub-1')).assertTrue();
      const subGeom = resolveSubwindowGeometry('screen', 1920, 1080, 2.0);
      expect(subGeom.widthPx > 0 && subGeom.heightPx > 0).assertTrue();
      const fvSize = resolveFloatViewSizePx({ minWidth: 200, minHeight: 120, maxWidth: 1000, maxHeight: 600 }, 3.0);
      expect(fvSize.widthPx >= 200 && fvSize.heightPx >= 120).assertTrue();

      const ctx = nativeTestContext();
      const statusBar = new NativeDesktopStatusBar();
      try {
        const barInit = await statusBar.initialize(ctx);
        expect(typeof barInit).assertEqual('boolean');
        await statusBar.updateProjection({
          hubId: 'hub-1',
          scope: 'hub-1|assistant',
          connected: true,
          demo: false,
          screenLocked: false,
          needsYou: 1,
          working: 0,
          unread: 0
        }, false);
        statusBar.dispatchMenuCode('toggle_quick_command');
        expect(statusBar.quickCommandSignal).assertEqual(1);
      } finally {
        await statusBar.shutdown();
      }

      const floatWin = new NativeFloatWindow();
      try {
        const floatSup = floatWin.refreshFloatSupport();
        expect(typeof floatSup).assertEqual('boolean');
        expect(typeof floatWin.isPCOrTablet()).assertEqual('boolean');
        const noCtxOpen = await floatWin.openFloatPulse({
          hubId: 'hub-1',
          scope: 'hub-1|assistant',
          connected: true,
          needsYou: 1,
          working: 0,
          unread: 0,
          topPendingTitle: 'Review',
          topPendingMachine: 'm1',
          topPendingSession: 's1'
        });
        expect(noCtxOpen).assertFalse();
        expect(floatWin.lastErrorCode).assertEqual('float_no_context');
      } finally {
        await floatWin.closeFloatPulse();
      }
    });

    it('verifies_wave33_rustcore_continuity_backpressure_outbox_archive_and_bootstrap', 0, async (): Promise<void> => {
      // 1. NativeCore continuity registration & live N-API action step
      expect(registerNativeCoreContinuity()).assertTrue();
      expect(nativeCoreContinuityAvailable()).assertTrue();

      const driver = new CoreContinuityDriver('m-wave35/s-wave35');
      try {
        await driver.openChat(null);
        expect(driver.usesRustCore).assertTrue();
        await driver.latest({
          items: [
            { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'Boot check' },
            { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'Running' }
          ],
          history: 'h-w35',
          toSeq: 2,
          backlog: true,
          hasMore: false
        });
        expect(driver.items.length).assertEqual(2);
        expect(driver.covered).assertEqual(2);
        expect(driver.verified).assertTrue();

        await driver.pushed({
          items: [{ id: '3#0', seq: 3, role: 'assistant', kind: 'text', text: 'Ready' }],
          history: 'h-w35',
          fromSeq: 2,
          toSeq: 3,
          backlog: false,
          hasMore: false
        });
        expect(driver.items.length).assertEqual(3);
        expect(driver.covered).assertEqual(3);
      } finally {
        driver.close();
        expect(driver.closed).assertTrue();
      }

      // 2. TransportBackpressureQueue wire ordering (Move1 -> Click -> Move2)
      const queue = new TransportBackpressureQueue(2, 4, 4096);
      const move1 = queue.admit({ opcode: 2, byteLength: 64, replaceable: true, category: 'motion' });
      const click = queue.admit({ opcode: 2, byteLength: 64, replaceable: false, category: 'generic' });
      expect(move1.action).assertEqual('admit');
      expect(click.action).assertEqual('admit');
      // Soft watermark (2) reached and Click is at tail; Move2 must evict stale Move1 instead of reordering ahead of Click.
      const move2 = queue.admit({ opcode: 2, byteLength: 64, replaceable: true, category: 'motion' });
      expect(move2.action).assertEqual('admit');
      expect(move2.evictedFrameIds.length).assertEqual(1);
      expect(move2.evictedFrameIds[0]).assertEqual(move1.frameId);
      expect(queue.queuedFrames).assertEqual(2);

      // Consecutive tail motion frame coalesces in place.
      const move3 = queue.admit({ opcode: 2, byteLength: 96, replaceable: true, category: 'motion' });
      expect(move3.action).assertEqual('coalesce');
      expect(move3.coalescedFrameId).assertEqual(move2.frameId);

      // 3. OfflineOutboxQueue fail-closed receiptState='unknown' protection
      const outboxStorage = new MemoryOutboxStorage();
      const outbox = new OfflineOutboxQueue(outboxStorage);
      const scope = 'hub-1|assistant';
      const targetKey = 'session:m1:s1';
      outbox.allowScope(scope);
      const staged = await outbox.stage(scope, targetKey, 'outbox-1', 'Send when online', true, 1000);
      expect(canAutoSendOfflineItem(staged)).assertTrue();
      const sending = await outbox.markSending(scope, targetKey, 'outbox-1', 1001);
      expect(sending !== undefined && sending.dispatchedBefore).assertTrue();
      const settled = await outbox.settleDispatchResult(scope, targetKey, 'outbox-1', 'failed_unknown', 'timeout', 1002);
      expect(settled.items.length).assertEqual(1);
      expect(settled.items[0].status).assertEqual('paused');
      expect(settled.items[0].receiptState).assertEqual('unknown');
      expect(settled.items[0].autoSendOnReconnect).assertFalse();
      expect(canAutoSendOfflineItem(settled.items[0])).assertFalse();
      expect(canManualSendOfflineItem(settled.items[0], true)).assertFalse();
      const reOpt = await outbox.setAutoSend(scope, targetKey, 'outbox-1', true, 1003);
      expect(reOpt !== undefined && reOpt.autoSendOnReconnect === false).assertTrue();
      await outbox.clearScope(scope);

      // 4. OfflineArchiveSearch
      const archScope = buildArchiveScope('hub-w35', 'assistant', 2);
      const parsedScope = parseArchiveScope(archScope);
      expect(parsedScope !== null && parsedScope.hubId === 'hub-w35' && parsedScope.epoch === 2).assertTrue();
      expect(archiveScopeBelongsToHub(archScope, 'hub-w35')).assertTrue();
      expect(archiveScopeBelongsToHub(archScope, 'hub-other')).assertFalse();
      const chatKey = encodeArchiveChatKey('session', 'm1', 's1');
      expect(decodeArchiveChatKey(chatKey)?.sessionId).assertEqual('s1');
      expect(tokenizeArchiveQuery('HarmonyOS Release Gate').length).assertEqual(3);
      expect(buildFts5MatchQuery('release gate')).assertEqual('"release"* AND "gate"*');

      const candidates: ArchiveSearchCandidate[] = [
        {
          scope: archScope,
          kind: 'message',
          refId: 'msg-1',
          chatKey: chatKey,
          title: 'Release Gate Status',
          body: 'HarmonyOS release gate passed all smoke checks.',
          timestamp: 500000
        }
      ];
      const hits = rankArchiveHits(candidates, 'release gate', 10, 500000);
      expect(hits.length).assertEqual(1);
      expect(hits[0].ranges.length >= 1).assertTrue();

      // 5. ShellRouteState
      const overlayFlags = makeBaseOverlayFlags();
      expect(hasAnyShellOverlayOpen(overlayFlags)).assertFalse();
      expect(hasCompetingShellModalOverlay(overlayFlags)).assertFalse();
      const fullPhone = isFullHeightPhoneViewport(true, false, 390, 844);
      expect(fullPhone).assertTrue();
      expect(computeCompactFormHeightVp(fullPhone, 844, 36, 44)).assertEqual(800);
      expect(isWideShell(true, 'split')).assertTrue();
      expect(isTriFoldPostureKind('trifold_unfolded')).assertTrue();
      expect(resolveFoldPostureLabelKey('trifold_unfolded', true)).assertEqual('fold_posture_trifold');
      expect(isAdminSettingsPage('assistant')).assertTrue();

      // 6. ClientBootstrap parallel cold-start stages & fault tolerance
      let openCount = 0;
      let warmed = false;
      let tick = 100;
      const bootPhase = await executeColdStartStages({
        openStore: async (): Promise<void> => {
          openCount++;
          tick += 12;
        },
        readQuestionCardHeight: async (): Promise<string> => '220',
        readPreferences: async (): Promise<string> => '{"theme":"dark"}',
        initializeNotifications: async (): Promise<void> => {
          throw new Error('notif_optional_skip');
        },
        readProfiles: async (): Promise<string> => '[{"id":"hub-1"}]',
        restoreCleanup: async (): Promise<void> => {},
        openArchiveStore: async (): Promise<void> => {},
        warmBackgroundCaches: (): void => { warmed = true; },
        nowMs: (): number => tick
      });
      expect(openCount).assertEqual(1);
      expect(warmed).assertTrue();
      expect(bootPhase.questionCardHeight).assertEqual('220');
      expect(bootPhase.profilesRaw).assertEqual('[{"id":"hub-1"}]');
      expect(bootPhase.failedTasks.length).assertEqual(1);
      expect(bootPhase.failedTasks[0]).assertEqual('notifications');
      const bootMetrics = finalizeColdStartMetrics(bootPhase.openMs, bootPhase.parallelStageMs, 5, 25, bootPhase.failedTasks);
      expect(formatColdStartMetricsSummary(bootMetrics).includes('notifications')).assertTrue();
    });

    it('verifies_wave34_share_rag_vault_xiaoyi2_and_lockscreen_guards', 0, async (): Promise<void> => {
      // 1. ShareExtensionFlow (bounded, unsafe URI rejection, autoSend=false, single-use WAL consume)
      const shareRecords: ShareRecordInput[] = [
        {
          title: 'Build Summary',
          content: 'Check deployment notes',
          uri: 'https://example.com/builds/35',
          utd: 'general.hyperlink'
        },
        {
          title: 'Screenshot',
          uri: 'file://media/photo/screen.png',
          utd: 'general.png'
        },
        {
          title: 'Unsafe JS',
          uri: 'javascript:alert(1)'
        },
        {
          title: 'Unsafe System',
          uri: 'file:///etc/passwd'
        }
      ];
      const payload = normalizeShareExtensionPayload(shareRecords, 'file://media/../../secret.txt');
      expect(payload.hasContent).assertTrue();
      expect(payload.url).assertEqual('https://example.com/builds/35');
      expect(payload.mediaItems.length).assertEqual(1);
      expect(payload.rejectedUris.length).assertEqual(3);

      let shareState = createInitialShareExtensionState(payload);
      expect(shareState.autoSend).assertFalse();
      expect(canDispatchConfirmedSend(shareState, true)).assertFalse();
      shareState = setShareExtensionMode(shareState, 'send');
      shareState = setShareExtensionConfirmArmed(shareState, true);
      expect(canDispatchConfirmedSend(shareState, false)).assertFalse();
      expect(canDispatchConfirmedSend(shareState, true)).assertTrue();

      const envelope = buildShareHandoffEnvelope(shareState, 'tok-share-35', 10000);
      expect(envelope.autoSend).assertFalse();
      const rawEnvelope = serializeShareHandoffEnvelope(envelope);
      const firstConsume = consumeShareHandoffFromStoreState(rawEnvelope, '', 'tok-share-35', 10500);
      expect(firstConsume.envelope !== undefined && firstConsume.envelope.autoSend === false).assertTrue();
      expect(firstConsume.duplicate).assertFalse();
      const replayConsume = consumeShareHandoffFromStoreState(firstConsume.nextEnvelopeRaw, firstConsume.nextConsumedRaw, 'tok-share-35', 10600);
      expect(replayConsume.envelope === undefined).assertTrue();
      expect(replayConsume.duplicate).assertTrue();

      // 2. LocalRagEngine & LocalAiBridge
      const visionScope = toAlphanumericVisionScope('hub-alpha_01', 'mgr/ops:2');
      expect(visionScope.length > 0 && visionScope.length <= 32).assertTrue();
      expect(/^[A-Za-z0-9]+$/.test(visionScope)).assertTrue();

      const targetScope = buildArchiveScope('hub-alpha', 'assistant', 1);
      const foreignScope = buildArchiveScope('hub-beta', 'assistant', 1);
      const longTail = 'alpha '.repeat(900);
      const ragHits: ArchiveSearchHit[] = [
        {
          scope: targetScope,
          kind: 'message',
          refId: 'r-1',
          chatKey: encodeArchiveChatKey('session', 'm1', 's1'),
          title: 'Auth Debug',
          body: 'Use Bearer secret-jwt-token-123456 and sk-live-abcdef1234567890 with password=topsecret ' + longTail,
          timestamp: 1000,
          score: 95,
          snippet: '',
          ranges: []
        },
        {
          scope: foreignScope,
          kind: 'message',
          refId: 'r-2',
          chatKey: encodeArchiveChatKey('session', 'm2', 's2'),
          title: 'Foreign Hub Note',
          body: 'Should never cross hub boundary',
          timestamp: 1000,
          score: 99,
          snippet: '',
          ranges: []
        }
      ];
      const assembled = assembleLocalRagPrompt({
        query: 'How is auth configured?',
        hits: ragHits,
        hubId: 'hub-alpha',
        managerId: 'assistant',
        expectedEpoch: 1
      });
      expect(assembled.byteLength <= RAG_MAX_PROMPT_BYTES).assertTrue();
      expect(assembled.rejectedCrossScopeCount).assertEqual(1);
      expect(assembled.redactionCount >= 3).assertTrue();
      expect(assembled.prompt.includes('secret-jwt-token-123456')).assertFalse();
      expect(assembled.prompt.includes('sk-live-abcdef1234567890')).assertFalse();
      expect(assembled.prompt.includes('topsecret')).assertFalse();

      const extractive = synthesizeExtractiveAnswer({
        query: 'How is auth configured?',
        hits: ragHits,
        hubId: 'hub-alpha',
        managerId: 'assistant',
        expectedEpoch: 1
      });
      expect(extractive.engine).assertEqual('extractive_fallback');
      expect(extractive.citations.length).assertEqual(1);
      expect(extractive.answer.includes('secret-jwt-token-123456')).assertFalse();

      const aiBridge = new LocalAiBridge();
      setLocalAiCapabilityProbeForTest((): boolean => false);
      try {
        const aiDiag = aiBridge.getDiagnostics();
        expect(aiDiag.activeRagEngine).assertEqual('extractive_fallback');
        const bridgedAnswer = await aiBridge.answerFromArchive({
          query: 'How is auth configured?',
          hits: ragHits,
          hubId: 'hub-alpha',
          managerId: 'assistant',
          expectedEpoch: 1
        });
        expect(bridgedAnswer.engine).assertEqual('extractive_fallback');
        expect(bridgedAnswer.rejectedCrossScopeCount).assertEqual(1);
      } finally {
        try {
          await aiBridge.release();
        } finally {
          setLocalAiCapabilityProbeForTest(undefined);
        }
      }

      // 3. ConfidentialVault guarded probe
      const vault = new ConfidentialVault(nativeTestContext());
      const vaultStatus = vault.probeCapability();
      expect(vaultStatus.capability).assertEqual('SystemCapability.Security.ConfidentialSpace');
      expect(vaultStatus.mode === 'confidential_enclave' || vaultStatus.mode === 'asset_store_fallback').assertTrue();
      const scrubbed = await vault.redactForLocalInference('hub-alpha', 'token=sk-vault-secret1234567890');
      expect(scrubbed.redactionCount >= 1).assertTrue();
      expect(scrubbed.redactedText.includes('sk-vault-secret1234567890')).assertFalse();

      // 4. XiaoYiInteractiveCardState (4 variants + fail-closed safety refusals)
      const permCard = parseAgentCardPayload({
        'variant': 'permission_diff',
        'decisionId': 'dec-perm-1',
        'canApproveInline': true,
        'commandPreview': 'git status',
        'diffLines': ['+ line added', '- line removed']
      });
      expect(permCard.variant).assertEqual('permission_diff');
      expect(permCard.canApproveInline).assertTrue();
      expect(permCard.diffLines.length).assertEqual(2);
      const permRes = buildInlineCardResolution('permission_diff');
      expect(permRes !== undefined && permRes['allow'] === true).assertTrue();

      const planCard = parseAgentCardPayload({
        'variant': 'plan',
        'decisionId': 'dec-plan-1',
        'canApproveInline': true,
        'planSteps': [{ 'title': 'Run tests', 'status': 'active' }, { 'title': 'Tag build', 'status': 'pending' }]
      });
      expect(planCard.variant).assertEqual('plan');
      expect(planCard.canApproveInline).assertTrue();
      expect(planCard.planSteps.length).assertEqual(2);
      const planRes = buildInlineCardResolution('plan');
      expect(planRes !== undefined && planRes['mode'] === 'acceptEdits').assertTrue();

      const qCard = parseAgentCardPayload({
        'variant': 'question',
        'questionKey': 'env_choice',
        'options': ['Staging', 'Production']
      });
      expect(qCard.variant).assertEqual('question');
      expect(qCard.questionOptions.length).assertEqual(2);
      const qRes = buildQuestionResolutionPayload(qCard.questionKey, qCard.questionOptions[0]);
      expect(qRes !== undefined).assertTrue();
      let qStep = nextQuestionConfirmStep('idle', 'select');
      qStep = nextQuestionConfirmStep(qStep, 'confirm');
      qStep = nextQuestionConfirmStep(qStep, 'ok');
      expect(qStep).assertEqual('answered');

      const wCard = parseAgentCardPayload({
        'variant': 'watch',
        'watchId': 'w-1',
        'watchName': 'Release Watch',
        'watchStatus': 'watching'
      });
      expect(wCard.variant).assertEqual('watch');
      let wState: WatchToggleState = { step: 'idle', status: wCard.watchStatus, pendingAction: '' };
      wState = nextWatchToggleState(wState, 'request');
      wState = nextWatchToggleState(wState, 'confirm');
      wState = nextWatchToggleState(wState, 'ok');
      expect(wState.step).assertEqual('updated');
      expect(wState.status).assertEqual('paused');

      // Fail-closed safety refusals: bypassPermissions, secret_handoff, owner_approval_phrase
      const bypassCard = parseAgentCardPayload({
        'variant': 'plan',
        'decisionId': 'dec-bad-1',
        'canApproveInline': true,
        'planThen': 'bypassPermissions'
      });
      expect(bypassCard.canApproveInline).assertFalse();
      expect(bypassCard.safetyReason).assertEqual('bypass_permissions');
      expect(bypassCard.requiresAppHandoff).assertTrue();
      expect(bypassCard.riskLevel).assertEqual('critical');

      const secretCard = parseAgentCardPayload({
        'variant': 'permission_diff',
        'decisionId': 'dec-bad-2',
        'canApproveInline': true,
        'toolName': 'secret_handoff'
      });
      expect(secretCard.canApproveInline).assertFalse();
      expect(secretCard.safetyReason).assertEqual('secret_handoff');
      expect(secretCard.requiresAppHandoff).assertTrue();

      const ownerPhraseCard = parseAgentCardPayload({
        'variant': 'permission_diff',
        'decisionId': 'dec-bad-3',
        'canApproveInline': true,
        'ownerApprovalPhrase': 'I authorize deployment'
      });
      expect(ownerPhraseCard.canApproveInline).assertFalse();
      expect(ownerPhraseCard.safetyReason).assertEqual('owner_approval_phrase');
      expect(ownerPhraseCard.requiresAppHandoff).assertTrue();

      // 5. LockScreenLiveFormState & 12-intent XIAOYI_INTENT_CATALOG
      const sanitizedSsh = sanitizeLockScreenText('ssh -i id_rsa user@example.com');
      expect(sanitizedSsh.redacted).assertTrue();
      expect(sanitizedSsh.text).assertEqual('');

      const lockState = parseLockScreenState({
        'workingCount': 2,
        'pendingCount': 1,
        'mode': 'bypassPermissions',
        'statusLabel': 'Waiting for approval'
      });
      expect(lockState.canApproveOnLockScreen).assertFalse();
      expect(lockState.unlockRequiredForActions).assertTrue();
      expect(lockState.redacted).assertTrue();
      expect(lockState.statusLabel).assertEqual('');

      const liveForm = parseLiveFormCardState({
        'formId': 'lf-1',
        'workingCount': 2,
        'pendingCount': 1,
        'watchesCount': 4
      });
      expect(liveForm.controls.length).assertEqual(3);

      expect(XIAOYI_INTENT_CATALOG.length).assertEqual(12);
      const unlockIntents: string[] = [];
      for (let i = 0; i < XIAOYI_INTENT_CATALOG.length; i++) {
        const entry = XIAOYI_INTENT_CATALOG[i];
        expect(INTENT_NAME_PATTERN.test(entry.intentName)).assertTrue();
        expect(INTENT_VERSION_PATTERN.test(entry.intentVersion)).assertTrue();
        if (entry.requiresUnlock) {
          unlockIntents.push(entry.intentName);
        }
      }
      expect(unlockIntents.includes('ApproveFirstPending')).assertTrue();
      expect(unlockIntents.includes('TogglePersonaWatch')).assertTrue();
      expect(buildSafeSuggestionSeeds(2, 1).length).assertEqual(4);
    });

    it('verifies_wave35_pushkit_diagnostics_masking_and_safety', 0, async (): Promise<void> => {
      // 1. Constant token mask
      expect(maskPushKitToken('')).assertEqual('');
      expect(maskPushKitToken('abcd')).assertEqual('[redacted]');
      expect(maskPushKitToken('12345678')).assertEqual('[redacted]');
      const rawToken = 'push-token-alpha-beta-9876';
      const masked = maskPushKitToken(rawToken);
      expect(masked).assertEqual('[redacted]');
      expect(masked === rawToken).assertFalse();

      // 2. Status normalization & snapshot builder
      expect(normalizePushKitStatus(undefined, true, true)).assertEqual('registered');
      expect(normalizePushKitStatus('idle', false, true)).assertEqual('token_ready');
      expect(normalizePushKitStatus('unavailable', false, false)).assertEqual('unavailable');
      expect(normalizePushKitStatus('registered', true, false)).assertEqual('idle');

      const diagSnap = buildPushKitDiagnosticsSnapshot({
        status: 'registered',
        registered: true,
        token: rawToken,
        lastCheckedAtMs: 1700000000000,
        messageCount: 5
      });
      expect(diagSnap.status).assertEqual('registered');
      expect(diagSnap.hasToken).assertTrue();
      expect(diagSnap.maskedToken).assertEqual('[redacted]');
      expect(diagSnap.tokenLength).assertEqual(rawToken.length);
      expect(JSON.stringify(diagSnap).includes('tokenFingerprint')).assertFalse();
      expect(diagSnap.messageCount).assertEqual(5);

      // 3. NativePushKit.inspectToken() safety: never triggers registerToken, preserves cached state offline
      const pushFresh = new NativePushKit();
      let registerCalls = 0;
      await pushFresh.registerWithHub(async (_tok: string): Promise<boolean> => {
        registerCalls++;
        return true;
      });
      expect(registerCalls).assertEqual(0);
      const freshInspect = await pushFresh.inspectToken();
      expect(registerCalls).assertEqual(0);
      expect(freshInspect.lastCheckedAtMs > 0).assertTrue();
      expect(freshInspect.registered).assertFalse();
      expect(freshInspect.status === 'unavailable' || freshInspect.status === 'token_ready').assertTrue();

      const pushCached = new NativePushKit();
      const cachedRaw = 'cached-push-token-123456-abcd';
      pushCached.token = cachedRaw;
      pushCached.registered = true;
      pushCached.status = 'registered';
      const cachedInspect = await pushCached.inspectToken();
      expect(cachedInspect.hasToken).assertTrue();
      expect(cachedInspect.maskedToken).assertEqual('[redacted]');
      if (pushCached.getTokenForCopy() === cachedRaw) {
        expect(cachedInspect.registered).assertTrue();
        expect(cachedInspect.status).assertEqual('registered');
      }

      const incoming = pushCached.handleIncoming('IM', {
        type: 'IM',
        data: '{"type":"fleet","title":"Alert","machine_id":"m1"}'
      });
      expect(incoming.channel).assertEqual('IM');
      expect(incoming.kind).assertEqual('fleet');
      expect(pushCached.diagnosticsSnapshot().messageCount).assertEqual(1);
    });
  });
}
