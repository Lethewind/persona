import { common, abilityAccessCtrl, bundleManager, Permissions } from '@kit.AbilityKit';
import { preferences } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { audio } from '@kit.AudioKit';
import { calendarManager } from '@kit.CalendarKit';
import { contact } from '@kit.ContactsKit';
import { storageStatistics } from '@kit.CoreFileKit';
import { i18n } from '@kit.LocalizationKit';
import { geoLocationManager } from '@kit.LocationKit';
import { connection } from '@kit.NetworkKit';
import { notificationManager } from '@kit.NotificationKit';
import { batteryInfo, deviceInfo, pasteboard, systemDateTime } from '@kit.BasicServicesKit';
import { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { messageDisplay } from './Compatibility';
import { HubTransport, HttpFailure } from '../platform/HubTransport';
import {
  buildOutboundVoiceStartFields
} from '../core/UrgentCallSession';
import type { OutboundVoiceStartRequest } from '../core/UrgentCallSession';
import {
  evaluateStarterVoiceAvailability,
  StarterCallCoordinator,
  starterVoiceProbeKey
} from '../core/StarterCallCoordinator';
import type { StarterCallSnapshot, StarterCallPhase } from '../core/StarterCallCoordinator';
import {
  resolveVoiceExtensionManagerFromRow,
  voiceDiscoveryHeaders,
  voiceExtensionHeaders,
  voiceIdentityKey,
  voiceInfoPath,
  voiceModelPurposePath,
  voiceSettingsTargetForNotice,
  voiceSpeechGatePreferenceKey,
  voiceTimbrePreferenceKey,
  voiceVoicesPath,
  voiceWebSocketPath
} from '../core/VoiceManagerRouting';
import type { VoiceSettingsTarget } from '../core/VoiceManagerRouting';
import { voicePlaybackActive } from '../core/VoiceBarLogic';
import { VoiceAudioBridge } from '../platform/device/VoiceAudioBridge';
import {
  LocalVoiceBargeIn,
  VOICE_PCM_CUT_MAX_MS,
  buildVoiceAudioCapabilitiesFrame
} from '../core/VoiceBargeIn';
import type { HarmonySpeechSetupOffer } from '../core/SpeechSetup';
import {
  buildSpeechSetupPostBody,
  parseSpeechSetup,
  SPEECH_SETUP_PATH,
  SPEECH_SETUP_TIMEOUT_MS,
  speechSetupAcceptLanguageHeader,
  speechSetupNeedOffer,
  speechSetupPostPath
} from '../core/SpeechSetup';
import { tr } from '../design/Strings';
import { documentScanBridge } from '../platform/NativeVisionTools';
import {
  nativeAlarmRows,
  nativeAlarmPlan,
  pauseNativeAlarm,
  resumeNativeAlarm,
  phoneAlarmGranted,
  PhoneAlarm
} from '../platform/NativePhoneAlarms';
import type { NativePhoneWritePlan } from '../platform/NativePhoneWrites';
import { prepareContactWrite, prepareCalendarWrite, searchNativePlaces, hasNativeRecurrence } from '../platform/NativePhoneWrites';
import type { HealthSnapshotBacking } from '../platform/NativeHealthSync';
import { nativeHealthSync } from '../platform/NativeHealthSync';
import type { PhoneToolSpec } from '../core/PhoneToolsCatalog';
import {
  buildDeviceDiagnostics,
  buildPhoneToolsCatalog,
  PERM_CALENDAR_READ,
  PERM_CALENDAR_WRITE,
  PERM_CONTACTS_READ,
  PERM_CONTACTS_WRITE,
  PERM_LOCATION,
  PERM_PASTEBOARD_READ,
  PERM_PHOTOS_READ
} from '../core/PhoneToolsCatalog';
import {
  isDeviceScreenLocked,
  prepareCallStartPlan,
  prepareHealthWritePlan,
  prepareMessagesComposePlan,
  runDocumentScan,
  runHealthRequestAccess,
  runHealthSamples,
  runHealthSources,
  runHealthSummary,
  runHealthTypes,
  runHealthWatch,
  runMapsNavigate,
  runMapsRoute,
  runMapsSearchNearby,
  runMediaControl,
  runMediaOpen,
  runMediaPlay,
  runMusicSnapshot,
  runPhoneNotify,
  runPhotoGet,
  runPhotosRecent,
  runVisionOcr,
  runWorkoutDetail,
  runWorkoutsRecent
} from '../platform/NativePhoneToolsExtended';

const CONTACTS: string = PERM_CONTACTS_READ;
const CONTACTS_WRITE: string = PERM_CONTACTS_WRITE;
const CALENDAR_READ: string = PERM_CALENDAR_READ;
const CALENDAR_WRITE: string = PERM_CALENDAR_WRITE;
const LOCATION: string = PERM_LOCATION;
const PASTEBOARD_READ: string = PERM_PASTEBOARD_READ;
const PHOTOS_READ: string = PERM_PHOTOS_READ;
const MICROPHONE: string = 'ohos.permission.MICROPHONE';
const TOOL_TIMEOUT_MS: number = 90000;
const COMPLETED_LIMIT: number = 128;
const VOICE_RUN_LIMIT: number = 20;
const VOICE_RUN_STATES: string[] = ['sending', 'sent', 'working', 'needs_you', 'blocked', 'held', 'done',
  'failed', 'refused', 'unknown', 'folded'];
const VOICE_RESUME_RUN_LIMIT: number = 10;
const VOICE_HISTORY_LIMIT: number = 40;
const VOICE_RETRY_DELAYS: number[] = [1000, 4000, 10000];
const VOICE_STABLE_MS: number = 60000;

type ConfirmAction = (title: string, message: string, approve: () => void, deny: () => void) => void;
interface DeviceResult {
  content: Array<Record<string, Object>>;
  is_error: boolean;
}

interface CallOwner {
  model: ClientModel;
  scope: string;
  transport: HubTransport;
}

interface CachedDeviceResult {
  owner: CallOwner;
  result: DeviceResult;
}

interface DeviceVoiceRunUpdate {
  task: string;
  state: string;
  msgIds: string[];
  baseSeq: number;
  startedAt: Object;
  code: string;
  message: string;
  draft: string;
  clearable: string;
  resendable: boolean;
}

export interface VoiceCallSessionHooks {
  onStart: (context: common.UIAbilityContext | undefined, title: string, muted: boolean) => void;
  onMute: (muted: boolean) => void;
  onEnd: () => void;
}

export interface VoiceSettingsDestination {
  readonly page: string;
  readonly row: ResourceRow;
}

class DeviceToolDefinition {
  name: string = '';
  description: string = '';
  source: string = '';
  permissions: string[] = [];
  syscaps: string[] = [];
  foregroundOnly: boolean = false;
  write: boolean = false;
  inputSchema: Record<string, Object> = {};
  constructor(spec: PhoneToolSpec) {
    this.name = spec.name;
    this.description = spec.description;
    this.source = spec.source;
    this.inputSchema = spec.inputSchema;
    this.permissions = spec.permissions;
    this.syscaps = spec.syscaps;
    this.foregroundOnly = spec.foregroundOnly;
    this.write = spec.write;
  }
  wire(): Record<string, Object> {
    return Wire.payload(['name', 'description', 'input_schema'], [this.name, this.description, this.inputSchema]);
  }
}

@ObservedV2
export class DevicePermissionRow {
  id: string = '';
  label: string = '';
  permission: string = '';
  @Trace status: string = 'unavailable';
  constructor(id: string, label: string, permission: string, status: string) {
    this.id = id; this.label = label; this.permission = permission; this.status = status;
  }
  canRequest(): boolean { return this.status === 'not_determined' || this.status === 'denied'; }
}

@ObservedV2
export class DeviceVoiceLine {
  id: string = '';
  @Trace role: string = 'assistant';
  @Trace text: string = '';
  @Trace final: boolean = false;
  constructor(id: string, role: string, text: string, final: boolean) {
    this.id = id; this.role = role; this.text = text; this.final = final;
  }
}

@ObservedV2
export class DeviceVoiceRun {
  id: string = '';
  @Trace task: string = '';
  @Trace state: string = '';
  msgIds: string[] = [];
  baseSeq: number = 0;
  startedAt: Object = '';
  @Trace code: string = '';
  @Trace message: string = '';
  @Trace draft: string = '';
  @Trace clearable: string = '';
  @Trace resendable: boolean = false;
  @Trace seenGeneration: number = 0;
  constructor(id: string, task: string, state: string, msgIds: string[], baseSeq: number,
    startedAt: Object, code: string, message: string, draft: string, clearable: string, resendable: boolean = false) {
    this.id = id; this.task = task; this.state = state; this.msgIds = msgIds; this.baseSeq = baseSeq;
    this.startedAt = startedAt; this.code = code; this.message = message; this.draft = draft;
    this.clearable = clearable; this.resendable = resendable;
  }
  isOpen(): boolean { return !['done', 'failed', 'refused', 'unknown', 'folded'].includes(this.state); }
  resumeFrame(): Record<string, Object> {
    const frame = Wire.payload(['id', 'msg_ids', 'task', 'base_seq', 'state'],
      [this.id, this.msgIds, this.task, this.baseSeq, this.state]);
    if (typeof this.startedAt === 'string' && this.startedAt.length > 0 || typeof this.startedAt === 'number') {
      frame['started_at'] = this.startedAt;
    }
    return frame;
  }
}

function safeCanIUse(syscap: string): boolean {
  try {
    return canIUse(syscap);
  } catch (_) {
    return false;
  }
}

function integerValue(args: Record<string, Object>, key: string, fallback: number, min: number, max: number): number {
  const value = args[key];
  return typeof value === 'number' && Number.isFinite(value as number) ? Math.min(max, Math.max(min, Math.round(value as number))) : fallback;
}

function optionalText(args: Record<string, Object>, key: string): string {
  const value = args[key]; return typeof value === 'string' ? (value as string).trim() : '';
}

function dateArgument(value: string, fallback: Date): Date {
  if (!value) return fallback;
  if (!/(Z|[+-][0-9]{2}:[0-9]{2})$/i.test(value)) throw new Error('ISO 8601 time must include a timezone.');
  const parsed = new Date(value);
  if (!Number.isFinite(parsed.getTime())) throw new Error('The time is not valid ISO 8601.');
  return parsed;
}

function localIso(date: Date): string {
  const shifted = new Date(date.getTime() - date.getTimezoneOffset() * 60000);
  const local = shifted.toISOString().slice(0, 19);
  const offset = -date.getTimezoneOffset();
  const sign = offset >= 0 ? '+' : '-';
  const hours = String(Math.floor(Math.abs(offset) / 60)).padStart(2, '0');
  const minutes = String(Math.abs(offset) % 60).padStart(2, '0');
  return local + sign + hours + ':' + minutes;
}

function jsonText(value: Object): string { return JSON.stringify(value); }

function resultText(text: string, isError: boolean = false): DeviceResult {
  return { content: [Wire.payload(['type', 'text'], ['text', text])], is_error: isError };
}

function jsonResult(value: Object): DeviceResult { return resultText(JSON.stringify(value)); }

interface RunningCall {
  cancelled: boolean;
  expired: boolean;
  owner: CallOwner;
  cancel: (() => void) | undefined;
  confirmCancel: (() => void) | undefined;
}

export function shouldSuspendBackgroundTransportAfterVoicePermission(
  visible: boolean,
  requestingPermission: boolean,
  voiceActive: boolean,
  urgentCallActive: boolean
): boolean {
  return !visible && !requestingPermission && !voiceActive && !urgentCallActive;
}

/** Native phone tools and the lifecycle boundary for an optional foreground voice call. */
@ObservedV2
export class DeviceFeatures {
  static onVoiceLifecycle: ((active: boolean) => void) | undefined = undefined;
  static onPermissionBackgroundCleanup: (() => void) | undefined = undefined;
  @Trace status: string = 'offline';
  @Trace toolCount: number = 0;
  @Trace voiceStatus: string = 'voice_unavailable';
  @Trace voiceExtensionId: string = '';
  @Trace voiceExtensionManager: string = '';
  @Trace voiceActive: boolean = false;
  @Trace voiceMuted: boolean = false;
  @Trace voiceCaptions: DeviceVoiceLine[] = [];
  @Trace voiceRuns: DeviceVoiceRun[] = [];
  @Trace voiceFeatures: string[] = [];
  @Trace voiceProtocol: number = 0;
  @Trace voiceToolLabel: string = '';
  @Trace voiceAskingId: string = '';
  @Trace voiceNotice: string = '';
  @Trace voiceNoticeCode: string = '';
  @Trace voiceCallsOffer: HarmonySpeechSetupOffer | undefined = undefined;
  @Trace voiceBoundMachine: string = '';
  @Trace voiceBoundSession: string = '';
  @Trace voiceBoundKind: string = '';
  @Trace voiceBoundTitle: string = '';
  @Trace voiceBoundTargetKey: string = '';
  @Trace voiceStartedAt: number = 0;
  @Trace voiceInputLevel: number = 0;
  @Trace voiceOutputLevel: number = 0;
  @Trace voiceSpeaking: boolean = false;
  @Trace voiceHearing: boolean = false;
  @Trace voiceHeld: boolean = false;
  @Trace voiceTimbre: string = '';
  @Trace voiceModel: string = '';
  @Trace voiceVoiceIds: string[] = [];
  @Trace voiceVoiceNames: string[] = [];
  @Trace voiceDefaultTimbre: string = '';
  @Trace voiceVoicesState: string = 'idle';
  @Trace voiceSpeechGate: boolean = true;
  @Trace voiceDismissedRuns: string[] = [];
  @Trace voiceDemoMode: boolean = false;
  @Trace starterCallPhase: StarterCallPhase = 'idle';
  @Trace starterCallLabel: string = '';
  @Trace starterCallBusyLabel: string = '';
  @Trace starterCallError: string = '';
  @Trace permissions: DevicePermissionRow[] = [];
  readonly starterDialer: StarterCallCoordinator = new StarterCallCoordinator(undefined, (snap: StarterCallSnapshot): void => {
    this.starterCallPhase = snap.phase;
    this.starterCallLabel = snap.label;
    this.starterCallBusyLabel = snap.busyLabel;
    this.starterCallError = snap.errorCode;
  });
  private starterRequiresProtocol2: boolean = false;
  private voiceProbeKey: string = '';
  private outboundRequest: OutboundVoiceStartRequest | undefined = undefined;
  private outboundOutcomeSettled: boolean = false;
  private outboundEndedCallback: ((seconds: number, transcript: string) => void) | undefined = undefined;
  private outboundAbortUnsub: (() => void) | undefined = undefined;
  private voiceSessionHooks: VoiceCallSessionHooks | undefined = undefined;
  private voiceVoicesLoadedModel: string = '';
  private voiceVoicesLoadedOwner: string = '';
  private voicePrefsMemory: Map<string, string> = new Map();
  private voiceDemoCounter: number = 0;
  private model: ClientModel | undefined;
  private abilityContext: common.UIAbilityContext | undefined;
  private confirmAction: ConfirmAction | undefined;
  private scopeKey: string = '';
  private targetKey: string = '';
  private foregrounded: boolean = false;
  private callPending: Map<string, Promise<DeviceResult>> = new Map();
  private callState: Map<string, RunningCall> = new Map();
  private callOwners: Map<string, CallOwner> = new Map();
  private completed: Map<string, CachedDeviceResult> = new Map();
  private registrationKey: string = '';
  private syncing: Promise<void> = Promise.resolve();
  private voiceDiscoveryGeneration: number = 0;
  private voiceCallGeneration: number = 0;
  private voiceConnectionGeneration: number = 0;
  private voiceRetryAttempt: number = 0;
  private voiceRetryTimer: number = -1;
  private voiceReady: boolean = false;
  private voiceIdentity: string = '';
  private voiceOwnerModel: ClientModel | undefined;
  private voiceExpectedTarget: Record<string, Object> | undefined;
  private voiceResumeAvailable: boolean = false;
  private voiceEverReady: boolean = false;
  private voiceAudioStarting: boolean = false;
  private voiceAudioStarted: boolean = false;
  private voiceTransport: HubTransport | undefined;
  private voiceAudio: VoiceAudioBridge = new VoiceAudioBridge();
  private voiceBarge: LocalVoiceBargeIn = new LocalVoiceBargeIn();
  private voicePcmGen: number = 0;
  private voicePcmAccepted: number = 0;
  private voicePcmCutTimer: number = -1;
  private voiceSentEchoCancellation: boolean = false;
  private voiceReplyActive: boolean = false;
  private voiceReadyTimer: number = -1;
  private voiceStableTimer: number = -1;
  private voiceInputRate: number = 16000;
  private voiceOutputRate: number = 24000;
  private voiceResumePending: boolean = false;
  private voiceTools: Map<string, string> = new Map();
  private voiceStarting: boolean = false;
  private voicePermissionVisit: number = 0;
  private voicePermissionDeferredBgVisit: number = 0;
  private voiceForegroundWaiters: Array<() => void> = [];
  private voiceStartVisit: number = 0;
  private voiceExplicitTargetLock: boolean = false;
  private backgroundVoiceKept: boolean = false;
  private voiceCallProtocol: number = 0;
  private alarmAccess: boolean = false;
  private notificationsEnabled: boolean = false;
  private registeredTransport: HubTransport | undefined;
  private registeredDeviceId: string = '';
  private healthStoreBacking: HealthSnapshotBacking | undefined;
  private healthStoreOverride: HealthSnapshotBacking | undefined;
  private lockedOverride: boolean | undefined;
  private readonly launchedAtIso: string = new Date().toISOString();

  setHealthSnapshotStore(backing: HealthSnapshotBacking | undefined): void {
    this.healthStoreOverride = backing;
    this.healthStoreBacking = backing;
  }

  setDeviceLockedForTest(locked: boolean | undefined): void {
    this.lockedOverride = locked;
  }

  boundTo(model: ClientModel): boolean { return this.model === model; }
  setVoiceCallSessionHooks(hooks: VoiceCallSessionHooks | undefined): void { this.voiceSessionHooks = hooks; }

  isVoiceBoundTo(machine: string, session: string): boolean {
    return this.voiceActive && !!machine && !!session &&
      this.voiceBoundMachine === machine && this.voiceBoundSession === session;
  }
  private unregisterPhone(): void {
    this.registeredTransport?.send(JSON.stringify(Wire.payload(['type', 'device_id', 'tools'], ['register_phone', this.registeredDeviceId, []])));
    this.registeredTransport = undefined; this.registeredDeviceId = ''; this.registrationKey = '';
  }

  private readonly catalog: DeviceToolDefinition[] = buildPhoneToolsCatalog().map(
    (spec: PhoneToolSpec): DeviceToolDefinition => new DeviceToolDefinition(spec)
  );

  bind(model: ClientModel, context: common.UIAbilityContext, confirm: ConfirmAction): void {
    const previousModel = this.model;
    const previousScope = this.scopeKey;
    if (previousModel && previousModel !== model) {
      previousModel.setDeviceEvents(undefined); this.unregisterPhone(); this.cancelAll('scope_changed');
    }
    this.model = model; this.abilityContext = context; this.confirmAction = confirm; this.foregrounded = true;
    this.healthStoreBacking = this.healthStoreOverride ?? (!model.isDetached() && !model.profile?.debugMock &&
      typeof model.healthSnapshotBacking === 'function' ? model.healthSnapshotBacking() : undefined);
    model.setDeviceEvents((payload: string): void => this.receive(payload, model));
    const nextScope = model.scope();
    this.scopeKey = nextScope; this.targetKey = model.target();
    if (previousModel && previousModel !== model) {
      this.stopVoice('voice_ready', true).catch(() => undefined);
      this.resetVoiceExtensionState('voice_unavailable');
    } else if (previousScope && previousScope !== nextScope) {
      this.cancelAll('scope_changed');
      this.stopVoice('voice_ready', true).catch(() => undefined);
      this.resetVoiceExtensionState('voice_unavailable');
    }
    this.refreshPermissions();
    this.context();
  }

  /** Re-checks profile and target identity before registering or continuing a scoped operation. */
  contextChanged(): void { this.context(); }

  /** Main-shell integration name retained for the feature lifecycle hooks. */
  context(): void {
    const model = this.model;
    if (!model) return;
    const nextScope = model.scope(), nextTarget = model.target();
    if (nextScope !== this.scopeKey) {
      this.cancelAll('scope_changed');
      this.stopVoice('voice_ready', true).catch(() => undefined);
      this.resetVoiceExtensionState('voice_unavailable');
      this.scopeKey = nextScope;
      this.targetKey = nextTarget;
    } else if (nextTarget !== this.targetKey) {
      // Navigating between chats/tabs keeps an already established voice call alive for CallReturnPill;
      // an unestablished connecting stream is invalidated when the target moves before `ready`.
      if (this.voiceActive && !this.voiceEverReady && !this.voiceExplicitTargetLock) {
        this.stopVoice('voice_ready', true).catch(() => undefined);
      }
      this.targetKey = nextTarget;
    }
    this.flushVoiceForegroundWaiters();
    this.sync().catch(() => this.status = 'offline');
    this.refreshVoice().catch(() => this.voiceStatus = 'voice_unavailable');
  }

  receive(text: string, source: ClientModel | undefined = this.model): void {
    let data: Record<string, Object>;
    try { data = Wire.parse(text); } catch (_) { return; }
    if (Wire.text(data, 'type') !== 'tool_call') return;
    const callId = Wire.text(data, 'call_id'), name = Wire.text(data, 'name');
    if (!callId || !name) return;
    const model = this.model;
    if (!model || source !== model || !model.connected || model.demo) return;
    const scope = model.scope();
    if (scope !== this.scopeKey) return;
    let transport: HubTransport;
    try { transport = model.repo().transport; } catch (_) { return; }
    const owner: CallOwner = { model: model, scope: scope, transport: transport };
    const args = Wire.object(data, 'args');
    this.handleCall(callId, name, args, owner).catch(() => this.sendResult(callId,
      resultText('The phone action failed.', true), owner));
  }

  receiveBinary(_payload: ArrayBuffer): void {
    // Voice audio belongs to its authenticated extension stream, not the app socket.
  }

  async requestAccess(id: string): Promise<void> {
    const permission = id === 'contacts' ? CONTACTS : id === 'contacts_write' ? CONTACTS_WRITE : id === 'calendar_read' ? CALENDAR_READ :
      id === 'calendar_write' ? CALENDAR_WRITE : id === 'location' ? LOCATION : id === 'clipboard_read' ? PASTEBOARD_READ :
      id === 'photos' ? PHOTOS_READ : '';
    const context = this.abilityContext;
    if (!permission || !context) return;
    const status = this.permissionStatus(permission);
    try {
      if (status === 'not_determined') await abilityAccessCtrl.createAtManager().requestPermissionsFromUser(
        context, [permission] as Permissions[]);
      else if (status === 'denied') await abilityAccessCtrl.createAtManager().requestPermissionOnSetting(context, [permission] as Permissions[]);
      else if (status === 'invalid') this.status = 'permission_unavailable';
    } catch (_) { this.status = 'permission_unavailable'; }
    this.refreshPermissions(); await this.sync();
  }

  isRequestingVoicePermission(): boolean {
    return this.voiceStarting && this.voicePermissionVisit > 0 && this.voicePermissionVisit === this.voiceStartVisit;
  }

  notifyConnectionReady(): void {
    this.flushVoiceForegroundWaiters();
  }

  private flushVoiceForegroundWaiters(): void {
    // Snapshot so unsettled waiters stay registered for subsequent readiness notifications (e.g. Hub reconnect after foreground).
    const waiters = this.voiceForegroundWaiters.slice();
    for (const wake of waiters) wake();
  }

  async foreground(): Promise<void> {
    this.foregrounded = true; this.backgroundVoiceKept = false;
    this.voicePermissionDeferredBgVisit = 0;
    this.flushVoiceForegroundWaiters();
    this.refreshPermissions(); await this.sync(); await this.refreshVoice();
    nativeHealthSync.refreshLockedSnapshotIfStale(this.abilityContext, this.healthStoreBacking, Date.now(), this.scopeKey || 'default').catch(() => {});
  }

  private waitForForegroundAfterPermission(model: ClientModel, startVisit: number, timeoutMs: number = 1500): Promise<boolean> {
    const ready = (): boolean => this.foregrounded && model === this.model && model.connected && !model.demo;
    const aborted = (): boolean => startVisit !== this.voiceStartVisit || model !== this.model || model.demo;
    if (ready() || aborted()) return Promise.resolve(ready());
    return new Promise<boolean>((resolve) => {
      let settled = false;
      const done = (ok: boolean): void => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        const idx = this.voiceForegroundWaiters.indexOf(onWake);
        if (idx >= 0) this.voiceForegroundWaiters.splice(idx, 1);
        resolve(ok);
      };
      const onWake = (): void => {
        if (ready()) done(true);
        else if (aborted()) done(false);
      };
      const timer = setTimeout(() => done(ready()), timeoutMs);
      this.voiceForegroundWaiters.push(onWake);
    });
  }

  async background(keepVoiceAlive: boolean = false): Promise<void> {
    this.foregrounded = false;
    this.starterDialer.onStarterVisibilityChanged(false, '', true);
    if (this.isRequestingVoicePermission()) {
      // System permission modal briefly backgrounds EntryAbility; cancel unrelated tool prompts but keep this voice start alive.
      this.voicePermissionDeferredBgVisit = this.voicePermissionVisit;
      this.cancelAll('background', true);
      return;
    }
    const preserveVoice = keepVoiceAlive && this.voiceActive;
    this.cancelAll('background', preserveVoice);
    if (preserveVoice) {
      this.backgroundVoiceKept = true;
      return;
    }
    this.backgroundVoiceKept = false;
    await this.stopVoice('voice_ready', true);
    if (this.foregrounded) return;
    this.refreshPermissions(); await this.sync();
  }

  /** Stops a voice call that was intentionally kept alive in background when OS cancels the VOIP task. */
  async stopBackgroundVoiceIfCancelled(): Promise<void> {
    if (!this.foregrounded && (this.backgroundVoiceKept || this.voiceActive)) {
      this.backgroundVoiceKept = false;
      await this.stopVoice('voice_ready', true);
      if (!this.foregrounded) {
        this.refreshPermissions();
        await this.sync().catch(() => {});
      }
    }
  }

  hide(): void {
    // Keep established voice calls alive across navigation/tab switches so CallReturnPill can return to them.
    if (this.voiceActive && !this.voiceEverReady) {
      this.stopVoice('voice_ready').catch(() => undefined);
    }
  }

  private acceptVoicePcm(): void {
    if (this.voicePcmCutTimer !== -1) {
      clearTimeout(this.voicePcmCutTimer);
      this.voicePcmCutTimer = -1;
    }
    this.voicePcmAccepted = this.voicePcmGen;
  }

  private cutVoicePlaybackLocal(): void {
    this.voiceReplyActive = false;
    this.voiceSpeaking = false;
    this.voiceOutputLevel = 0;
    this.voiceAudio.clear();
    const cutGen = ++this.voicePcmGen;
    if (this.voicePcmCutTimer !== -1) {
      clearTimeout(this.voicePcmCutTimer);
      this.voicePcmCutTimer = -1;
    }
    this.voicePcmCutTimer = setTimeout((): void => {
      if (this.voicePcmGen === cutGen) {
        this.voicePcmCutTimer = -1;
        this.voicePcmAccepted = this.voicePcmGen;
      }
    }, VOICE_PCM_CUT_MAX_MS);
  }

  interrupt(): void {
    if (!this.voiceActive) return;
    if (this.voiceDemoMode) {
      this.voiceSpeaking = false;
      this.voiceOutputLevel = 0;
      return;
    }
    if (this.voiceReady) this.voiceTransport?.send(JSON.stringify(Wire.payload(['type'], ['interrupt'])));
    this.cutVoicePlaybackLocal();
  }

  setStarterRequiresProtocol2(requiresProtocol2: boolean): void {
    this.starterRequiresProtocol2 = requiresProtocol2;
    const model = this.model;
    const scope = model?.scope() || '';
    const nextKey = starterVoiceProbeKey(scope, this.voiceExtensionId, this.voiceExtensionManager, requiresProtocol2);
    if (nextKey === this.voiceProbeKey) return;
    this.voiceProbeKey = nextKey;
    if (requiresProtocol2 && this.voiceProtocol < 2) {
      this.voiceExtensionId = '';
      this.voiceProtocol = 0;
      this.voiceFeatures = [];
      this.voiceStatus = 'voice_unavailable';
    }
    this.refreshVoice().catch(() => {});
  }

  canStartVoiceFromStarter(model: ClientModel, isMainStarter: boolean, activeUrgentCall: boolean = false): boolean {
    const requiresProtocol2 = !isMainStarter;
    const activeLabel = this.voiceActive ? (this.voiceBoundTitle || tr('persona')) : '';
    const evalResult = evaluateStarterVoiceAvailability({
      hubConnected: !!model.connected,
      demo: !!model.demo,
      starting: this.voiceStarting || this.starterDialer.isHoldingComposer(model.scope()) || model.startGate.isLocked(model.scope()),
      hasSetupGate: false,
      activeVoiceLabel: activeLabel,
      activeUrgentCall: activeUrgentCall,
      requiresProtocol2: requiresProtocol2,
      extensionId: this.voiceExtensionId,
      protocol: this.voiceProtocol,
      voiceStatus: this.voiceStatus,
      callsOfferPresent: !!this.voiceCallsOffer
    });
    return this.foregrounded && evalResult.canStart;
  }

  cancelStarterVoiceCall(): void {
    const model = this.model;
    this.starterDialer.hangUp(model?.startGate);
  }

  notifyStarterVisibility(visible: boolean, pageKey: string, inBackground: boolean = false): void {
    this.starterDialer.onStarterVisibilityChanged(visible, pageKey, inBackground);
  }

  async startVoiceFromStarter(
    model: ClientModel,
    isMainStarter: boolean,
    machineId: string = '',
    pageKey: string = 'starter',
    onOpened?: (row: ResourceRow) => boolean,
    activeUrgentCall: boolean = false
  ): Promise<boolean> {
    const scope = model.scope();
    const label = model.profile?.name || tr('persona');
    const activeVoice = this.voiceActive ? (this.voiceBoundTitle || tr('persona')) : '';
    const attemptId = this.starterDialer.startDial(
      scope,
      label,
      isMainStarter,
      pageKey,
      activeVoice,
      activeUrgentCall,
      model.startGate
    );
    if (attemptId <= 0) return false;
    try {
      const row = await model.openConversationForCall(
        isMainStarter,
        machineId,
        { main: isMainStarter, machineId },
        () => this.starterDialer.isWanted(attemptId)
      );
      if (!row || !row.id) {
        this.starterDialer.markOpenFailed(attemptId, 'failed', model.startGate);
        return false;
      }
      const openedMachine = (row.machine || machineId || (model.demo ? 'demo-mac' : '')).trim();
      const openedSession = (row.session || row.id).trim();
      const canBind = this.starterDialer.markConversationOpened(attemptId, openedMachine, openedSession, model.startGate);
      if (!canBind) return false;
      if (onOpened && !onOpened(row)) {
        this.starterDialer.hangUp(model.startGate);
        return false;
      }
      const pending = this.starterDialer.takePendingBind(openedMachine, openedSession);
      if (!pending) return false;
      const started = await this.startVoiceForTarget(
        model,
        pending.machineId,
        pending.sessionId,
        row.title || label,
        row.kind || 'conversation'
      );
      if (!started) {
        this.starterDialer.markLiveEnded(attemptId);
      }
      return started;
    } catch (_) {
      this.starterDialer.markOpenFailed(attemptId, 'failed', model.startGate);
      return false;
    }
  }

  canStartVoice(): boolean {
    const target = this.voiceTarget();
    return !this.voiceActive && !this.voiceStarting && this.foregrounded && !!this.model?.connected && !this.model.demo &&
      !!this.voiceExtensionId && !!target && ['voice_ready', 'voice_idle', 'voice_target_unavailable', 'voice_main_only',
        'voice_microphone_denied', 'voice_microphone_unavailable', 'voice_audio_unavailable', 'voice_connection_failed',
        'voice_timeout', 'voice_disconnected'].includes(this.voiceStatus);
  }

  canStartVoiceInChat(model?: ClientModel): boolean {
    const owner = model || this.model;
    if (!owner || this.voiceActive || this.voiceStarting || this.starterDialer.isHoldingComposer(owner.scope())) return false;
    const row = owner.selected;
    if (!row || !(row.session || row.id)) {
      return this.canStartVoiceFromStarter(owner, !owner.mainId);
    }
    if (owner.demo) {
      return (row.kind === 'session' || row.kind === 'conversation') && !!(row.session || row.id);
    }
    if (this.canStartVoice()) return true;
    return this.foregrounded && !!owner.connected && !!this.voiceCallsOffer && !!this.voiceTarget(2);
  }

  async startVoiceInChat(model?: ClientModel): Promise<void> {
    const owner = model || this.model;
    if (!owner || this.voiceActive || this.voiceStarting) return;
    const row = owner.selected;
    if (!row || !(row.session || row.id)) {
      await this.startVoiceFromStarter(owner, !owner.mainId);
      return;
    }
    if (owner.demo) {
      this.startDemoVoice(owner);
      return;
    }
    if (!this.canStartVoice()) return;
    await this.startVoice();
  }

  async submitCallsSpeechSetup(key: string = ''): Promise<void> {
    const model = this.model;
    if (!model || !model.connected || model.demo) {
      throw new HttpFailure(0, 'failed', false);
    }
    const headers = speechSetupAcceptLanguageHeader(model.language || 'default', i18n.getSystemLocale());
    const result = await model.repo().call(
      speechSetupPostPath('calls'),
      'POST',
      buildSpeechSetupPostBody(key),
      '',
      () => this.model === model && model.connected && !model.demo,
      false,
      undefined,
      false,
      undefined,
      headers,
      SPEECH_SETUP_TIMEOUT_MS
    );
    const parsed = parseSpeechSetup(result);
    if (parsed) {
      this.voiceCallsOffer = speechSetupNeedOffer(parsed.calls);
    } else {
      this.voiceCallsOffer = undefined;
    }
    await this.refreshVoice();
  }

  private settleOutboundOutcome(outcome: 'ready' | 'fallback'): void {
    const req = this.outboundRequest;
    if (!req || this.outboundOutcomeSettled) return;
    this.outboundOutcomeSettled = true;
    if (outcome === 'fallback') {
      req.abortHandle.abort();
    }
    try {
      req.onOutcome(outcome);
    } catch (_) {}
  }

  private clearOutboundTracking(): void {
    if (this.outboundAbortUnsub) {
      try { this.outboundAbortUnsub(); } catch (_) {}
      this.outboundAbortUnsub = undefined;
    }
    this.outboundRequest = undefined;
    this.outboundOutcomeSettled = false;
    this.outboundEndedCallback = undefined;
  }

  private formatVoiceCaptionsTranscript(): string {
    return this.voiceCaptions
      .filter((line: DeviceVoiceLine) => line.text.trim().length > 0)
      .map((line: DeviceVoiceLine) => (line.role === 'user' ? tr('voice_you') : 'Persona') + ': ' + line.text.trim())
      .join('\n');
  }

  /**
   * Starts a voice call bound to an explicit target `(machineId, sessionId)`, optionally carrying
   * outbound realtime duplex call metadata (`mode: "call"`, `call_id`, `context_packet`).
   */
  async startVoiceForTarget(
    owner: ClientModel,
    machineId: string,
    sessionId: string,
    title: string = '',
    kind: string = 'conversation',
    outbound?: OutboundVoiceStartRequest,
    onOutboundEnded?: (seconds: number, transcript: string) => void
  ): Promise<boolean> {
    if (outbound?.abortHandle.aborted) {
      outbound.onOutcome('fallback');
      return false;
    }
    if (this.voiceActive || this.voiceStarting || !owner) {
      outbound?.onOutcome('fallback');
      return false;
    }
    const cleanMachine = machineId.trim();
    const cleanSession = sessionId.trim();
    if (!cleanMachine || !cleanSession) {
      outbound?.onOutcome('fallback');
      return false;
    }
    if (owner.demo) {
      this.startDemoVoiceForTarget(owner, cleanMachine, cleanSession, title, kind, outbound, onOutboundEnded);
      return true;
    }
    return await this.startVoiceInternal(
      owner,
      Wire.payload(['machine_id', 'session_id'], [cleanMachine, cleanSession]),
      title || cleanSession,
      kind || 'conversation',
      true,
      outbound,
      onOutboundEnded
    );
  }

  private startDemoVoice(owner: ClientModel): void {
    const row = owner.selected;
    if (!row || (row.kind !== 'session' && row.kind !== 'conversation')) return;
    const machine = row.machine || 'demo-mac';
    const session = row.session || row.id;
    if (!session) return;
    this.startDemoVoiceForTarget(owner, machine, session, row.title || session, row.kind);
  }

  private startDemoVoiceForTarget(
    owner: ClientModel,
    machine: string,
    session: string,
    title: string,
    kind: string,
    outbound?: OutboundVoiceStartRequest,
    onOutboundEnded?: (seconds: number, transcript: string) => void
  ): void {
    this.clearOutboundTracking();
    this.outboundRequest = outbound;
    this.outboundEndedCallback = onOutboundEnded;
    this.outboundOutcomeSettled = false;
    if (outbound) {
      this.outboundAbortUnsub = outbound.abortHandle.onAbort(() => {
        if (this.voiceActive && this.voiceOutboundCallActive()) {
          this.stopVoice('voice_ready', true).catch(() => {});
        }
      });
    }
    this.voiceCallGeneration++;
    this.voiceConnectionGeneration++;
    this.voiceDemoMode = true;
    this.voiceExtensionId = 'voice';
    this.voiceExtensionManager = '';
    this.voiceProtocol = 2;
    this.voiceCallProtocol = 2;
    this.voiceFeatures = outbound ? ['resume', 'speech_gate', 'call', 'reply'] : ['resume', 'speech_gate'];
    this.voiceOwnerModel = owner;
    this.voiceBoundMachine = machine;
    this.voiceBoundSession = session;
    this.voiceBoundKind = kind || 'conversation';
    this.voiceBoundTitle = title || session;
    this.voiceBoundTargetKey = owner.target();
    this.voiceExpectedTarget = Wire.payload(['machine_id', 'session_id'], [machine, session]);
    this.voiceIdentity = voiceIdentityKey(owner.scope(), this.voiceBoundTargetKey, this.voiceExtensionId, this.voiceExtensionManager);
    this.voiceReady = true;
    this.voiceEverReady = true;
    this.voiceActive = true;
    this.voiceMuted = false;
    this.voiceHeld = false;
    this.voiceReplyActive = false;
    this.voiceSpeaking = false;
    this.voiceHearing = false;
    this.voiceStartedAt = Date.now();
    this.voiceStatus = 'voice_listening';
    this.voiceModel = 'persona-voice-realtime';
    this.voiceDefaultTimbre = 'alloy';
    if (!this.voiceTimbre) this.voiceTimbre = 'alloy';
    this.voiceVoiceIds = ['alloy', 'nova', 'shimmer', 'echo'];
    this.voiceVoiceNames = ['Alloy', 'Nova', 'Shimmer', 'Echo'];
    this.voiceVoicesState = 'loaded';
    this.voiceDismissedRuns = [];
    const opener = outbound?.contextPacket?.opening_line ||
      'Voice chat is live in offline demo mode. Try typing a line or testing voice run actions.';
    this.voiceCaptions = [
      new DeviceVoiceLine('demo:1', 'assistant', opener, true)
    ];
    const demoRun = new DeviceVoiceRun(
      'demo-voice-run-1',
      'Deploy staging after tests pass',
      'refused',
      [],
      0,
      new Date().toISOString(),
      'unprompted',
      '',
      '',
      '',
      true
    );
    demoRun.seenGeneration = this.voiceConnectionGeneration;
    this.voiceRuns = outbound ? [] : [demoRun];
    this.voiceSessionHooks?.onStart(this.abilityContext, this.voiceBoundTitle, false);
    this.settleOutboundOutcome('ready');
  }

  private voiceOutboundCallActive(): boolean {
    return !!this.outboundRequest;
  }

  async startVoice(): Promise<void> {
    const model = this.model;
    if (!model) return;
    const protocol = this.voiceProtocol || 2;
    const target = this.voiceTarget(protocol);
    const selectedRow = model.selected;
    if (!target) {
      this.voiceStatus = 'voice_target_unavailable';
      return;
    }
    await this.startVoiceInternal(
      model,
      target,
      selectedRow?.title || Wire.text(target, 'session_id'),
      selectedRow?.kind || 'session',
      false
    );
  }

  private async startVoiceInternal(
    model: ClientModel,
    target: Record<string, Object>,
    boundTitle: string,
    boundKind: string,
    explicitTargetLock: boolean,
    outbound?: OutboundVoiceStartRequest,
    onOutboundEnded?: (seconds: number, transcript: string) => void
  ): Promise<boolean> {
    const context = this.abilityContext;
    if (this.voiceActive || this.voiceStarting || !context || !this.foregrounded || !model.connected || model.demo) {
      outbound?.onOutcome('fallback');
      return false;
    }
    if (!this.voiceExtensionId) await this.refreshVoice();
    if (!model.connected || model.demo || model !== this.model || !this.voiceExtensionId ||
      !['voice_ready', 'voice_idle', 'voice_connection_failed', 'voice_timeout', 'voice_disconnected',
        'voice_audio_unavailable', 'voice_microphone_denied', 'voice_microphone_unavailable',
        'voice_target_unavailable', 'voice_main_only'].includes(this.voiceStatus)) {
      outbound?.onOutcome('fallback');
      return false;
    }
    const extensionId = this.voiceExtensionId;
    const extensionManager = this.voiceExtensionManager;
    const protocol = this.voiceProtocol;
    if (protocol !== 1 && protocol !== 2) {
      outbound?.onOutcome('fallback');
      return false;
    }
    const validProtocol1Target = (): boolean => {
      if (explicitTargetLock) {
        return boundKind === 'conversation' && !!model.mainId && Wire.text(target, 'session_id') === model.mainId;
      }
      const mainTarget = this.voiceTarget(1);
      return !!mainTarget &&
        Wire.text(mainTarget, 'machine_id') === Wire.text(target, 'machine_id') &&
        Wire.text(mainTarget, 'session_id') === Wire.text(target, 'session_id');
    };
    if (protocol === 1 && !validProtocol1Target()) {
      this.voiceStatus = 'voice_main_only';
      outbound?.onOutcome('fallback');
      return false;
    }
    if (outbound && protocol < 2) {
      outbound.onOutcome('fallback');
      return false;
    }
    const scope = model.scope();
    const targetKey = explicitTargetLock
      ? JSON.stringify([Wire.text(target, 'machine_id'), Wire.text(target, 'session_id')])
      : model.target();
    if (!explicitTargetLock && targetKey) {
      // Sync targetKey with the active selection before awaiting permissions so later target switches still invalidate this start.
      this.targetKey = targetKey;
    }
    const identity = voiceIdentityKey(scope, targetKey, extensionId, extensionManager);
    const startVisit = ++this.voiceStartVisit; this.voiceStarting = true; this.voiceDiscoveryGeneration++;
    const isCurrentStart = (): boolean => startVisit === this.voiceStartVisit && model === this.model && model.scope() === scope;
    let launched = false;
    try {
      const permission = this.permissionStatus(MICROPHONE);
      if (permission === 'not_determined') {
        this.voicePermissionVisit = startVisit;
        try { await abilityAccessCtrl.createAtManager().requestPermissionsFromUser(context, [MICROPHONE] as Permissions[]); }
        catch (_) { if (isCurrentStart()) this.voiceStatus = 'voice_microphone_denied'; return false; }
        finally { if (this.voicePermissionVisit === startVisit) this.voicePermissionVisit = 0; }
        if (!isCurrentStart()) return false;
        if (this.permissionStatus(MICROPHONE) !== 'granted') { this.voiceStatus = 'voice_microphone_denied'; return false; }
        await this.waitForForegroundAfterPermission(model, startVisit);
      } else if (permission === 'denied') {
        this.voicePermissionVisit = startVisit;
        try { await abilityAccessCtrl.createAtManager().requestPermissionOnSetting(context, [MICROPHONE] as Permissions[]); }
        catch (_) { if (isCurrentStart()) this.voiceStatus = 'voice_microphone_denied'; return false; }
        finally { if (this.voicePermissionVisit === startVisit) this.voicePermissionVisit = 0; }
        if (!isCurrentStart()) return false;
        if (this.permissionStatus(MICROPHONE) !== 'granted') { this.voiceStatus = 'voice_microphone_denied'; return false; }
        await this.waitForForegroundAfterPermission(model, startVisit);
      } else if (permission !== 'granted') {
        this.voiceStatus = 'voice_microphone_unavailable'; return false;
      }
      if (outbound?.abortHandle.aborted) {
        return false;
      }
      if (startVisit !== this.voiceStartVisit || protocol !== this.voiceProtocol ||
        !this.foregrounded || model !== this.model || !model.connected || model.demo || model.scope() !== scope ||
        (protocol === 1 && !validProtocol1Target()) ||
        (!explicitTargetLock && (model.target() !== targetKey || targetKey !== this.targetKey)) ||
        scope !== this.scopeKey ||
        extensionId !== this.voiceExtensionId || extensionManager !== this.voiceExtensionManager) {
        return false;
      }

      this.clearOutboundTracking();
      this.voiceExplicitTargetLock = explicitTargetLock;
      this.outboundRequest = outbound;
      this.outboundOutcomeSettled = false;
      this.outboundEndedCallback = onOutboundEnded;
      if (outbound) {
        this.outboundAbortUnsub = outbound.abortHandle.onAbort(() => {
          if (this.voiceActive) {
            this.stopVoice('voice_ready', true).catch(() => undefined);
          }
        });
      }

      this.voiceCallProtocol = protocol;
      const generation = ++this.voiceCallGeneration;
      this.voiceDemoMode = false;
      this.voiceOwnerModel = model;
      this.voiceIdentity = identity;
      this.voiceExpectedTarget = target;
      this.voiceBoundMachine = Wire.text(target, 'machine_id');
      this.voiceBoundSession = Wire.text(target, 'session_id');
      this.voiceBoundKind = boundKind || 'session';
      this.voiceBoundTitle = boundTitle || this.voiceBoundSession;
      this.voiceBoundTargetKey = targetKey;
      this.voiceStartedAt = Date.now();
      this.voiceReady = false;
      this.voiceEverReady = false;
      this.voiceResumePending = false;
      this.voiceResumeAvailable = (this.voiceActive ? this.voiceCallProtocol : this.voiceProtocol) === 2 && this.voiceFeatures.includes('resume');
      this.voiceRetryAttempt = 0;
      this.voiceActive = true;
      this.voiceMuted = false;
      this.voiceHeld = false;
      this.voiceReplyActive = false;
      this.voiceSpeaking = false;
      this.voiceHearing = false;
      this.voiceInputLevel = 0;
      this.voiceOutputLevel = 0;
      this.voiceAudio.setMuted(false);
      this.voiceAudio.setLevelListener((inputLvl: number, outputLvl: number): void => {
        if (!this.voiceActive) return;
        this.voiceInputLevel = inputLvl;
        this.voiceOutputLevel = outputLvl;
        this.voiceSpeaking = this.voiceReplyActive || outputLvl > 0.04;
        this.voiceHearing = !this.voiceMuted && inputLvl > 0.06 && outputLvl <= 0.04;
      });
      this.voiceAudioStarting = false;
      this.voiceAudioStarted = false;
      this.voiceCaptions = [];
      this.voiceRuns = [];
      this.voiceDismissedRuns = [];
      this.voiceAskingId = '';
      this.voiceNotice = '';
      this.voiceNoticeCode = '';
      this.voiceStatus = 'voice_connecting';
      this.voiceSessionHooks?.onStart(context, this.voiceBoundTitle, false);
      try { DeviceFeatures.onVoiceLifecycle?.(true); } catch (_) {}
      launched = true;
      await this.openVoiceConnection(generation, identity, target, false);
      return this.voiceActive || this.voiceEverReady;
    } finally {
      if (this.voicePermissionVisit === startVisit) this.voicePermissionVisit = 0;
      if (startVisit === this.voiceStartVisit) this.voiceStarting = false;
      if (!launched && !this.foregrounded && this.voicePermissionDeferredBgVisit === startVisit &&
        startVisit === this.voiceStartVisit && !this.isRequestingVoicePermission() && !this.voiceActive) {
        this.voicePermissionDeferredBgVisit = 0;
        this.refreshPermissions();
        this.sync().catch(() => {});
        try { DeviceFeatures.onPermissionBackgroundCleanup?.(); } catch (_) {}
      } else if (this.voicePermissionDeferredBgVisit === startVisit) {
        this.voicePermissionDeferredBgVisit = 0;
      }
      if (!launched && outbound && !this.outboundOutcomeSettled) {
        outbound.onOutcome('fallback');
      }
    }
  }

  async endVoice(): Promise<void> { await this.stopVoice('voice_ready'); }

  attachVoiceAudioHost(): () => void {
    return this.voiceAudio.attachHost();
  }

  setVoiceMuted(muted: boolean): void {
    if (!this.voiceActive) return;
    this.voiceMuted = muted;
    if (muted) {
      this.voiceHearing = false;
      this.voiceInputLevel = 0;
    }
    this.voiceAudio.setMuted(muted);
    this.voiceSessionHooks?.onMute(muted);
  }

  sayVoiceText(text: string): boolean {
    const clean = (text || '').trim();
    if (!clean || !this.voiceActive || !this.voiceReady) return false;
    if (this.voiceNoticeCode === 'text_not_sent' || this.voiceNotice === 'text_not_sent') {
      this.voiceNotice = '';
      this.voiceNoticeCode = '';
    }
    if (this.voiceDemoMode) {
      const id = ++this.voiceDemoCounter;
      this.voiceCaptions = this.voiceCaptions.concat([
        new DeviceVoiceLine('demo:u:' + String(id), 'user', clean, true),
        new DeviceVoiceLine('demo:a:' + String(id), 'assistant', 'Got it — handling "' + clean + '" in voice chat.', true)
      ]);
      return true;
    }
    if (!this.voiceTransport) return false;
    return this.voiceTransport.send(JSON.stringify(Wire.payload(['type', 'text'], ['text', clean])));
  }

  canResendVoiceRun(runId: string): boolean {
    if (!this.voiceActive || !this.voiceReady) return false;
    if (!this.voiceDemoMode && !this.voiceTransport) return false;
    const run = this.voiceRuns.find((item: DeviceVoiceRun) => item.id === runId);
    if (!run || run.state !== 'refused' || run.seenGeneration !== this.voiceConnectionGeneration) return false;
    if (run.code === 'unprompted') {
      return run.resendable && this.voiceFeatures.includes('speech_gate') && run.task.trim().length > 0;
    }
    return true;
  }

  resendVoiceRun(runId: string, clearingDraft: boolean = false): boolean {
    if (!this.canResendVoiceRun(runId)) return false;
    const run = this.voiceRuns.find((item: DeviceVoiceRun) => item.id === runId);
    if (!run) return false;
    if (clearingDraft && !run.clearable) return false;
    if (this.voiceDemoMode) {
      run.state = 'working';
      run.code = '';
      this.voiceCaptions = this.voiceCaptions.concat([
        new DeviceVoiceLine('demo:r:' + String(++this.voiceDemoCounter), 'assistant', 'Sent: ' + (run.task || run.id), true)
      ]);
      return true;
    }
    const payload = clearingDraft
      ? Wire.payload(['type', 'id', 'clear_draft'], ['resend', runId, run.clearable])
      : Wire.payload(['type', 'id'], ['resend', runId]);
    return this.voiceTransport?.send(JSON.stringify(payload)) === true;
  }

  dismissVoiceRun(runId: string): void {
    if (!runId || this.voiceDismissedRuns.includes(runId)) return;
    this.voiceDismissedRuns = this.voiceDismissedRuns.concat([runId]);
  }

  async loadVoiceVoices(force: boolean = false): Promise<void> {
    const model = this.voiceOwnerModel || this.model;
    if (!model || !this.voiceExtensionId) return;
    const ownerKey = JSON.stringify([this.voiceExtensionId, this.voiceExtensionManager]);
    if (!force && this.voiceVoicesState === 'loaded' && this.voiceVoicesLoadedModel === this.voiceModel &&
      this.voiceVoicesLoadedOwner === ownerKey) return;
    if (this.voiceDemoMode || model.demo) {
      this.voiceVoiceIds = ['alloy', 'nova', 'shimmer', 'echo'];
      this.voiceVoiceNames = ['Alloy', 'Nova', 'Shimmer', 'Echo'];
      this.voiceDefaultTimbre = 'alloy';
      this.voiceVoicesLoadedModel = this.voiceModel;
      this.voiceVoicesLoadedOwner = ownerKey;
      this.voiceVoicesState = 'loaded';
      return;
    }
    const targetExtensionId = this.voiceExtensionId;
    const targetManager = this.voiceExtensionManager;
    this.voiceVoicesState = 'loading';
    try {
      const path = voiceVoicesPath(targetExtensionId, this.voiceModel);
      const headers = this.voiceRequestHeaders(model, targetManager);
      const raw = headers
        ? await model.repo().call(path, 'GET', {}, '', undefined, false, undefined, false, undefined, headers)
        : await model.repo().call(path);
      if (this.voiceExtensionId !== targetExtensionId || this.voiceExtensionManager !== targetManager) return;
      const rawVoices = raw['voices'];
      const ids: string[] = [];
      const names: string[] = [];
      if (Array.isArray(rawVoices)) {
        for (const item of rawVoices as Object[]) {
          if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
          const rec = item as Record<string, Object>;
          const id = Wire.text(rec, 'id').trim();
          if (!id || ids.includes(id)) continue;
          ids.push(id);
          names.push(Wire.text(rec, 'name').trim() || id);
        }
      }
      this.voiceVoiceIds = ids;
      this.voiceVoiceNames = names;
      this.voiceDefaultTimbre = Wire.text(raw, 'default').trim();
      this.voiceVoicesLoadedModel = this.voiceModel;
      this.voiceVoicesLoadedOwner = ownerKey;
      this.voiceVoicesState = 'loaded';
    } catch (_) {
      if (this.voiceExtensionId === targetExtensionId && this.voiceExtensionManager === targetManager) {
        this.voiceVoicesState = 'failed';
      }
    }
  }

  async loadVoiceModelPurpose(owner?: ClientModel): Promise<Record<string, Object> | undefined> {
    const model = owner || this.voiceOwnerModel || this.model;
    if (!model || !this.voiceExtensionId || this.voiceDemoMode || model.demo) return undefined;
    const path = voiceModelPurposePath(this.voiceExtensionId);
    const headers = this.voiceRequestHeaders(model, this.voiceExtensionManager);
    try {
      return headers
        ? await model.repo().call(path, 'GET', {}, '', undefined, false, undefined, false, undefined, headers)
        : await model.repo().call(path);
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 404) return undefined;
      throw error as Error;
    }
  }

  voiceSettingsDestination(noticeCode: string = this.voiceNoticeCode): VoiceSettingsDestination | undefined {
    const model = this.voiceOwnerModel || this.model;
    const target: VoiceSettingsTarget | undefined = voiceSettingsTargetForNotice(
      this.voiceExtensionId,
      this.voiceExtensionManager,
      noticeCode,
      model?.rosterDefaultId,
      model?.profile?.manager,
    );
    if (!target) return undefined;
    const row = new ResourceRow(target.id, target.id, 'settings_detail');
    row.group = model?.profile?.id || '';
    row.manager = target.manager;
    const destination: VoiceSettingsDestination = { page: target.page, row: row };
    return destination;
  }

  async setVoiceSpeechGate(enabled: boolean): Promise<void> {
    this.voiceSpeechGate = enabled;
    const model = this.voiceOwnerModel || this.model;
    if (!this.voiceExtensionId || this.voiceDemoMode || model?.demo) return;
    const key = voiceSpeechGatePreferenceKey(this.voicePreferenceGroup(model), this.voiceExtensionId, this.voiceExtensionManager);
    await this.saveVoicePreference(key, enabled ? 'true' : 'false');
  }

  async changeVoiceTimbre(voiceId: string): Promise<void> {
    const clean = (voiceId || '').trim();
    if (!clean || clean === this.voiceTimbre) return;
    this.voiceTimbre = clean;
    const model = this.voiceOwnerModel || this.model;
    if (this.voiceExtensionId && !this.voiceDemoMode && !model?.demo) {
      const key = voiceTimbrePreferenceKey(this.voicePreferenceGroup(model), this.voiceExtensionId, this.voiceExtensionManager);
      await this.saveVoicePreference(key, clean);
    }
    if (!this.voiceActive || this.voiceDemoMode) return;
    const expected = this.voiceExpectedTarget;
    if (!expected || !this.voiceIdentity) return;
    const stream = this.voiceTransport;
    this.voiceTransport = undefined;
    stream?.close();
    await this.voiceAudio.stop(true);
    await this.openVoiceConnection(this.voiceCallGeneration, this.voiceIdentity, expected, this.voiceResumeAvailable);
  }

  private voiceTarget(protocol: number = this.voiceActive ? this.voiceCallProtocol : this.voiceProtocol): Record<string, Object> | undefined {
    const model = this.model, row = model?.selected;
    if (!model || !row || !['session', 'conversation'].includes(row.kind)) return undefined;
    const machine = row.machine, session = row.session || row.id;
    if (!machine || !session || protocol === 1 && (row.kind !== 'conversation' || row.id !== model.mainId)) return undefined;
    return Wire.payload(['machine_id', 'session_id'], [machine, session]);
  }

  private voiceCallCurrent(generation: number, identity: string): boolean {
    const model = this.model;
    if (generation !== this.voiceCallGeneration || !this.voiceActive || !model || model !== this.voiceOwnerModel ||
      model.scope() !== this.scopeKey || identity !== this.voiceIdentity || !(this.foregrounded || this.backgroundVoiceKept)) {
      return false;
    }
    const boundKey = (this.voiceEverReady || this.voiceExplicitTargetLock) ? this.voiceBoundTargetKey : model.target();
    if (!this.voiceEverReady && !this.voiceExplicitTargetLock && model.target() !== this.targetKey) return false;
    return identity === voiceIdentityKey(model.scope(), boundKey, this.voiceExtensionId, this.voiceExtensionManager);
  }

  private voiceCurrent(generation: number, connectionGeneration: number, identity: string): boolean {
    return connectionGeneration === this.voiceConnectionGeneration && this.voiceCallCurrent(generation, identity);
  }

  private async openVoiceConnection(generation: number, identity: string, target: Record<string, Object>, resume: boolean): Promise<void> {
    if (!this.voiceCallCurrent(generation, identity)) return;
    const model = this.voiceOwnerModel;
    if (!model) return;
    const connectionGeneration = ++this.voiceConnectionGeneration;
    let stream: HubTransport | undefined;
    let socketOpen = false;
    this.voiceReady = false;
    this.voiceStatus = resume ? 'voice_reconnecting' : 'voice_connecting';
    try {
      stream = model.repo().transport.stream(voiceWebSocketPath(this.voiceExtensionId, this.voiceExtensionManager));
      this.voiceTransport = stream;
      await stream.connect((payload: string) => {
        if (this.voiceCurrent(generation, connectionGeneration, identity)) {
          this.receiveVoiceFrame(payload, generation, connectionGeneration, identity, target);
        }
      }, (state: string) => {
        if (state === 'ready') { socketOpen = true; return; }
        if (socketOpen && this.voiceCurrent(generation, connectionGeneration, identity)) {
          this.handleVoiceDisconnect(generation, connectionGeneration, identity, target, stream, undefined).catch(() => undefined);
        }
      }, (payload: ArrayBuffer) => {
        if (this.voiceCurrent(generation, connectionGeneration, identity) && this.voiceReady &&
          this.voicePcmAccepted === this.voicePcmGen) {
          this.voiceAudio.enqueue(payload);
        }
      });
      if (!this.voiceCurrent(generation, connectionGeneration, identity)) { stream.close(); return; }
      if (!stream.send(JSON.stringify(this.voiceStartFrame(target, resume)))) throw new Error('voice_start_not_queued');
      this.voiceReadyTimer = setTimeout(() => {
        if (this.voiceCurrent(generation, connectionGeneration, identity) && !this.voiceReady) {
          this.handleVoiceDisconnect(generation, connectionGeneration, identity, target, stream, undefined).catch(() => undefined);
        }
      }, 15000);
    } catch (error) {
      if (this.voiceCurrent(generation, connectionGeneration, identity)) {
        await this.handleVoiceDisconnect(generation, connectionGeneration, identity, target, stream, error as Error);
      }
    }
  }

  private voiceStartFrame(target: Record<string, Object>, resume: boolean): Record<string, Object> {
    // Legacy voice always addresses this manager's main chat and has no target/resume frames.
    if (this.voiceCallProtocol === 1) return Wire.payload(['type'], ['start']);
    const start = Wire.payload(['type', 'protocol', 'target', 'speech_gate'], ['start', 2, target, this.voiceSpeechGate]);
    const echoCancel = this.voiceAudio.plannedCancelsEcho();
    this.voiceSentEchoCancellation = echoCancel;
    start['echo_cancellation'] = echoCancel;
    if (this.voiceTimbre) start['voice'] = this.voiceTimbre;
    if (this.outboundRequest) {
      const outboundFields = buildOutboundVoiceStartFields(this.outboundRequest.callId, this.outboundRequest.contextPacket);
      for (const k of Object.keys(outboundFields)) {
        start[k] = outboundFields[k];
      }
    }
    const recent = this.recentVoiceLines();
    if (recent.length > 0) start['recent'] = recent;
    if (resume && this.voiceResumeAvailable) {
      const history = this.voiceCaptions.filter((line: DeviceVoiceLine) => !!line.text.trim()).slice(-VOICE_HISTORY_LIMIT)
        .map((line: DeviceVoiceLine): Object => Wire.payload(['role', 'text'], [line.role, line.text]));
      const runs = this.voiceRuns.filter((run: DeviceVoiceRun) => run.isOpen()).slice(-VOICE_RESUME_RUN_LIMIT)
        .map((run: DeviceVoiceRun): Object => run.resumeFrame());
      if (history.length > 0) start['history'] = history;
      if (runs.length > 0) start['resume'] = Wire.payload(['runs'], [runs]);
    }
    return start;
  }

  private async handleVoiceDisconnect(generation: number, connectionGeneration: number, identity: string,
    target: Record<string, Object>, stream: HubTransport | undefined, error: Error | undefined): Promise<void> {
    if (!this.voiceCurrent(generation, connectionGeneration, identity) || this.voiceTransport !== stream) return;
    if (this.voiceReadyTimer !== -1) clearTimeout(this.voiceReadyTimer);
    if (this.voiceStableTimer !== -1) clearTimeout(this.voiceStableTimer);
    this.voiceReadyTimer = -1;
    this.voiceStableTimer = -1;
    this.voiceConnectionGeneration++;
    this.voiceTransport = undefined;
    this.voiceReady = false;
    this.voiceAudioStarting = false;
    this.voiceAudioStarted = false;
    this.voiceAskingId = '';
    this.voiceReplyActive = false;
    this.voiceSpeaking = false;
    this.acceptVoicePcm();
    this.voiceAudio.setHoldListener(undefined);
    this.voiceAudio.setCaptureMeterListener(undefined);
    this.voiceAudio.clear();
    stream?.close();
    await this.voiceAudio.stop(true);
    if (!this.voiceCallCurrent(generation, identity)) return;

    const failure = error instanceof HttpFailure ? error : undefined;
    if (failure && (failure.status === 401 || failure.status === 403 || (failure.status === 404 && !this.voiceEverReady))) {
      await this.stopVoice('voice_connection_failed');
      return;
    }
    if (this.voiceEverReady && !this.voiceResumeAvailable) {
      await this.stopVoice('voice_disconnected');
      return;
    }
    if (this.voiceRetryAttempt >= VOICE_RETRY_DELAYS.length) {
      await this.stopVoice('voice_disconnected');
      return;
    }
    const delay = VOICE_RETRY_DELAYS[this.voiceRetryAttempt++];
    this.voiceResumePending = this.voiceEverReady && this.voiceResumeAvailable;
    this.voiceStatus = 'voice_reconnecting';
    this.voiceRetryTimer = setTimeout(() => {
      this.voiceRetryTimer = -1;
      if (!this.voiceCallCurrent(generation, identity)) return;
      const expected = this.voiceExpectedTarget;
      if (!expected) { this.stopVoice('voice_target_unavailable').catch(() => undefined); return; }
      this.openVoiceConnection(generation, identity, expected, this.voiceResumePending).catch(() => undefined);
    }, delay);
  }

  private recentVoiceLines(): Record<string, Object>[] {
    const model = this.model;
    if (!model) return [];
    const lines: Record<string, Object>[] = [];
    for (const message of model.messages) {
      if (message.role !== 'user' && message.role !== 'assistant') continue;
      const text = messageDisplay(message.text).text.replace(/\s+/g, ' ').trim();
      if (!text) continue;
      lines.push(Wire.payload(['role', 'text'], [message.role, text.length > 300 ? text.slice(0, 299) + '…' : text]));
    }
    const userLines: number[] = [];
    lines.forEach((line: Record<string, Object>, index: number) => { if (Wire.text(line, 'role') === 'user') userLines.push(index); });
    if (userLines.length > 3) lines.splice(0, userLines[userLines.length - 3]);
    return lines.slice(-12);
  }

  private async stopVoice(status: string, clearConversation: boolean = false): Promise<void> {
    if (this.voiceReadyTimer !== -1) clearTimeout(this.voiceReadyTimer);
    if (this.voiceStableTimer !== -1) clearTimeout(this.voiceStableTimer);
    if (this.voiceRetryTimer !== -1) clearTimeout(this.voiceRetryTimer);
    this.voiceReadyTimer = -1;
    this.voiceStableTimer = -1;
    this.voiceRetryTimer = -1;
    const wasEverReady = this.voiceEverReady;
    const elapsedSec = this.voiceStartedAt > 0 ? Math.max(0, Math.floor((Date.now() - this.voiceStartedAt) / 1000)) : 0;
    const endedTranscript = this.outboundEndedCallback ? this.formatVoiceCaptionsTranscript() : '';
    const endedCb = this.outboundEndedCallback;
    this.settleOutboundOutcome('fallback');
    this.clearOutboundTracking();
    this.voiceStartVisit++; this.voiceStarting = false; this.voicePermissionVisit = 0; this.voicePermissionDeferredBgVisit = 0; this.voiceCallProtocol = 0; this.voiceExplicitTargetLock = false;
    this.flushVoiceForegroundWaiters();
    this.voiceCallGeneration++;
    this.voiceConnectionGeneration++;
    this.voiceReady = false;
    this.voiceIdentity = '';
    this.voiceOwnerModel = undefined;
    this.voiceExpectedTarget = undefined;
    this.voiceBoundMachine = '';
    this.voiceBoundSession = '';
    this.voiceBoundKind = '';
    this.voiceBoundTitle = '';
    this.voiceBoundTargetKey = '';
    this.voiceStartedAt = 0;
    this.voiceInputLevel = 0;
    this.voiceOutputLevel = 0;
    this.voiceReplyActive = false;
    this.voiceSpeaking = false;
    this.voiceHearing = false;
    this.voiceHeld = false;
    this.voiceDemoMode = false;
    this.voiceResumeAvailable = false;
    this.voiceEverReady = false;
    this.voiceResumePending = false;
    this.voiceRetryAttempt = 0;
    this.voiceFeatures = []; this.voiceTools.clear(); this.voiceToolLabel = '';
    this.voiceAudioStarting = false;
    this.voiceAudioStarted = false;
    this.voiceAskingId = '';
    const wasVoiceActive = this.voiceActive;
    const stream = this.voiceTransport;
    this.voiceTransport = undefined;
    this.voiceActive = false;
    this.backgroundVoiceKept = false;
    this.voiceMuted = false;
    if (wasVoiceActive) {
      try { DeviceFeatures.onVoiceLifecycle?.(false); } catch (_) {}
      this.starterDialer.markLiveEnded();
    }
    if (endedCb && wasEverReady) {
      try { endedCb(elapsedSec, endedTranscript); } catch (_) {}
    }
    if (this.voiceExtensionId) this.voiceStatus = status;
    else this.voiceStatus = 'voice_unavailable';
    this.voiceAudio.setLevelListener(undefined);
    this.voiceAudio.setHoldListener(undefined);
    this.voiceAudio.setCaptureMeterListener(undefined);
    this.voiceBarge.resetAll();
    this.acceptVoicePcm();
    this.voiceAudio.clear();
    stream?.close();
    this.voiceSessionHooks?.onEnd();
    if (clearConversation) {
      this.voiceRuns = [];
      this.voiceCaptions = [];
      this.voiceDismissedRuns = [];
      this.voiceNotice = '';
      this.voiceNoticeCode = '';
    }
    await this.voiceAudio.stop();
  }

  private receiveVoiceFrame(payload: string, generation: number, connectionGeneration: number,
    identity: string, expected: Record<string, Object>): void {
    let frame: Record<string, Object>;
    try { frame = Wire.parse(payload); } catch (_) { return; }
    const type = Wire.text(frame, 'type');
    if (type === 'ready') {
      const target = Wire.object(frame, 'target');
      const protocol = Wire.number(frame, 'protocol', 1);
      const hasTarget = Object.keys(target).length > 0;
      if (protocol !== this.voiceCallProtocol || Wire.has(frame, 'protocol') && typeof frame['protocol'] !== 'number' ||
        (protocol === 2 || hasTarget) && (Wire.text(target, 'machine_id') !== Wire.text(expected, 'machine_id') ||
        Wire.text(target, 'session_id') !== Wire.text(expected, 'session_id'))) {
        this.stopVoice('voice_protocol_unsupported').catch(() => undefined);
        return;
      }
      const inputRate = Wire.number(frame, 'input_rate', 16000), outputRate = Wire.number(frame, 'output_rate', 24000);
      if (!Number.isInteger(inputRate) || !Number.isInteger(outputRate) || inputRate < 8000 || inputRate > 96000 || outputRate < 8000 || outputRate > 96000) {
        this.stopVoice('voice_audio_unavailable').catch(() => undefined);
        return;
      }
      if (this.voiceReady) return;
      if (this.outboundRequest?.abortHandle.aborted) {
        this.stopVoice('voice_ready', true).catch(() => undefined);
        return;
      }
      if (this.voiceReadyTimer !== -1) clearTimeout(this.voiceReadyTimer);
      this.voiceReadyTimer = -1;
      const newCall = !this.voiceEverReady;
      this.voiceReady = true;
      this.voiceEverReady = true;
      this.settleOutboundOutcome('ready');
      if (this.voiceStableTimer !== -1) clearTimeout(this.voiceStableTimer);
      this.voiceStableTimer = setTimeout(() => {
        this.voiceStableTimer = -1;
        if (this.voiceCurrent(generation, connectionGeneration, identity) && this.voiceReady) this.voiceRetryAttempt = 0;
      }, VOICE_STABLE_MS);
      this.voiceResumePending = false;
      this.voiceFeatures = protocol === 2 ? Wire.strings(frame, 'features') : [];
      this.voiceResumeAvailable = (this.voiceActive ? this.voiceCallProtocol : this.voiceProtocol) === 2 && this.voiceFeatures.includes('resume');
      const readyModel = Wire.text(frame, 'model').trim();
      if (readyModel) this.voiceModel = readyModel;
      const readyVoice = Wire.text(frame, 'voice').trim();
      if (readyVoice) this.voiceTimbre = readyVoice;
      this.voiceInputRate = inputRate;
      this.voiceOutputRate = outputRate;
      this.voiceStatus = 'voice_starting_audio';
      this.voiceAudioStarting = true;
      this.voiceAudio.setPlaybackRate(outputRate);
      this.voiceAudio.setHoldListener((held: boolean, stopped: boolean): void => {
        if (!this.voiceCurrent(generation, connectionGeneration, identity)) return;
        if (stopped) {
          this.stopVoice('voice_audio_unavailable').catch(() => undefined);
          return;
        }
        this.voiceHeld = held;
        if (held) {
          this.voiceHearing = false;
          this.voiceInputLevel = 0;
          this.voiceOutputLevel = 0;
        }
      });
      this.voiceAudio.start(inputRate, outputRate, (data: ArrayBuffer) => {
        if (this.voiceCurrent(generation, connectionGeneration, identity) && this.voiceReady) this.voiceTransport?.sendBinary(data);
      }, newCall).then(() => {
        if (!this.voiceCurrent(generation, connectionGeneration, identity)) return;
        this.voiceAudioStarting = false;
        this.voiceAudioStarted = true;
        this.voiceAudio.setCaptureMeterListener((rawRms: number, durationMs: number): void => {
          if (!this.voiceCurrent(generation, connectionGeneration, identity)) return;
          const admitted = this.voiceReady && !this.voiceDemoMode && this.voicePcmAccepted === this.voicePcmGen;
          const active = voicePlaybackActive(admitted, this.voiceHeld,
            this.voiceReplyActive, this.voiceSpeaking, this.voiceAudio.hasQueuedPlayback());
          const speech = this.voiceBarge.isVoice(rawRms, durationMs);
          if (this.voiceAudio.evaluateCapture(active, rawRms, durationMs, speech)) {
            this.interrupt();
          }
        });
        if (this.voiceCallProtocol === 2 && this.voiceAudio.cancelsEcho() !== this.voiceSentEchoCancellation) {
          this.voiceSentEchoCancellation = this.voiceAudio.cancelsEcho();
          this.voiceTransport?.send(JSON.stringify(buildVoiceAudioCapabilitiesFrame(this.voiceSentEchoCancellation)));
        }
        if (this.voiceReady) this.voiceStatus = 'voice_listening';
      }).catch(() => {
        if (this.voiceCurrent(generation, connectionGeneration, identity)) this.stopVoice('voice_audio_unavailable').catch(() => undefined);
      });
      return;
    }
    if (type === 'clear') {
      this.voiceReplyActive = false;
      this.voiceSpeaking = false;
      this.voiceOutputLevel = 0;
      this.voiceAudio.clear();
      this.acceptVoicePcm();
      return;
    }
    if (type === 'state') {
      const stateVal = Wire.text(frame, 'state');
      this.voiceReplyActive = stateVal === 'speaking';
      this.voiceSpeaking = stateVal === 'speaking';
      this.voiceHearing = stateVal === 'hearing';
      return;
    }
    if (type === 'transcript') { this.updateVoiceCaption(frame, connectionGeneration); return; }
    if (type === 'tool') {
      const id = Wire.text(frame, 'id');
      if (!id) return;
      if (Wire.bool(frame, 'done')) this.voiceTools.delete(id);
      else if (this.voiceTools.has(id) || this.voiceTools.size < 16) this.voiceTools.set(id, Wire.text(frame, 'label', tr('working')).slice(0, 256));
      const labels = Array.from(this.voiceTools.values()); this.voiceToolLabel = labels.length ? labels[labels.length - 1] : '';
      return;
    }
    if (type === 'reply') {
      const stateVal = Wire.text(frame, 'state');
      if (stateVal === 'start') {
        this.voiceAudio.beginTurn();
        this.acceptVoicePcm();
        this.voiceReplyActive = true;
        this.voiceSpeaking = true;
      } else if (stateVal === 'end') {
        this.voiceReplyActive = false;
        this.voiceSpeaking = false;
      }
      return;
    }
    if (this.voiceCallProtocol === 1 && ['run', 'ask', 'link'].includes(type)) return;
    if (type === 'run') { this.updateVoiceRun(frame, connectionGeneration); return; }
    if (type === 'ask') { this.updateVoiceAsk(frame); return; }
    if (type === 'link') {
      const state = Wire.text(frame, 'state');
      if (state === 'paused') this.voiceStatus = 'voice_paused';
      else if (state === 'waking') this.voiceStatus = 'voice_waking';
      else if (state === 'reconnecting') this.voiceStatus = 'voice_reconnecting';
      else if (state === 'live' && this.voiceReady) this.voiceStatus = 'voice_listening';
      return;
    }
    if (type === 'error') {
      this.voiceNoticeCode = Wire.text(frame, 'code');
      this.voiceNotice = Wire.text(frame, 'message');
      if (Wire.bool(frame, 'fatal')) this.stopVoice('voice_connection_failed').catch(() => undefined);
    }
  }

  private updateVoiceCaption(frame: Record<string, Object>, connectionGeneration: number): void {
    const id = Wire.text(frame, 'id'), role = Wire.text(frame, 'role'), text = Wire.text(frame, 'text');
    if (!id || !['user', 'assistant'].includes(role)) return;
    const key = String(connectionGeneration) + ':' + id;
    const existing = this.voiceCaptions.find((line: DeviceVoiceLine) => line.id === key);
    if (existing) {
      if (existing.final) return;
      existing.text = text;
      existing.final = Wire.bool(frame, 'final');
      return;
    }
    if (!text.trim()) return;
    const line = new DeviceVoiceLine(key, role, text, Wire.bool(frame, 'final'));
    const before = Wire.text(frame, 'before');
    const position = this.voiceCallProtocol === 2 && before ? this.voiceCaptions.findIndex((item: DeviceVoiceLine) => item.id === String(connectionGeneration) + ':' + before) : -1;
    if (position >= 0) this.voiceCaptions.splice(position, 0, line);
    else this.voiceCaptions.push(line);
    if (this.voiceCaptions.length > VOICE_HISTORY_LIMIT) this.voiceCaptions.splice(0, this.voiceCaptions.length - VOICE_HISTORY_LIMIT);
  }

  private updateVoiceRun(frame: Record<string, Object>, connectionGeneration: number): void {
    const id = Wire.text(frame, 'id');
    if (!id) return;
    const rawState = Wire.text(frame, 'state');
    const state = VOICE_RUN_STATES.includes(rawState) ? rawState : 'unknown';
    const startedValue = frame['started_at'];
    const startedAt: Object = typeof startedValue === 'string' && startedValue.length > 0 ? startedValue as Object :
      typeof startedValue === 'number' && Number.isFinite(startedValue as number) ? startedValue as Object : '';
    const base = Math.max(0, Math.floor(Wire.number(frame, 'base_seq')));
    const values: DeviceVoiceRunUpdate = {
      task: Wire.text(frame, 'task'), state: state, msgIds: Wire.strings(frame, 'msg_ids'),
      baseSeq: base, startedAt: startedAt, code: Wire.text(frame, 'code'), message: Wire.text(frame, 'message'),
      draft: Wire.text(frame, 'draft'), clearable: Wire.text(frame, 'clearable'),
      resendable: Wire.bool(frame, 'resendable')
    };
    const existing = this.voiceRuns.find((run: DeviceVoiceRun) => run.id === id);
    if (existing) {
      existing.task = values.task; existing.state = values.state; existing.msgIds = values.msgIds;
      existing.baseSeq = values.baseSeq; existing.startedAt = values.startedAt; existing.code = values.code;
      existing.message = values.message; existing.draft = values.draft; existing.clearable = values.clearable;
      existing.resendable = values.resendable;
      existing.seenGeneration = connectionGeneration;
      return;
    }
    this.voiceRuns.push(new DeviceVoiceRun(id, values.task, values.state, values.msgIds, values.baseSeq,
      values.startedAt, values.code, values.message, values.draft, values.clearable, values.resendable));
    this.voiceRuns[this.voiceRuns.length - 1].seenGeneration = connectionGeneration;
    if (this.voiceRuns.length > VOICE_RUN_LIMIT) {
      const completed = this.voiceRuns.findIndex((run: DeviceVoiceRun) => !run.isOpen());
      this.voiceRuns.splice(completed >= 0 ? completed : 0, 1);
    }
  }

  private updateVoiceAsk(frame: Record<string, Object>): void {
    const id = Wire.text(frame, 'interaction_id'), state = Wire.text(frame, 'state');
    if (!id) return;
    if (state === 'asking') {
      this.voiceAskingId = id;
      const model = this.model;
      if (model && model.connected && model.isChat()) model.refreshDecisions().catch(() => undefined);
      return;
    }
    if ((state === 'answered' || state === 'released') && this.voiceAskingId === id) {
      this.voiceAskingId = '';
      const by = Wire.text(frame, 'by');
      this.voiceNotice = by === 'elsewhere' ? tr('voice_ask_released_elsewhere') : '';
      const model = this.model;
      if (model && model.connected && model.isChat()) model.refreshDecisions().catch(() => undefined);
    }
  }

  permissionRows(): DevicePermissionRow[] { return this.permissions; }

  private permissionStatus(permission: string): string {
    try {
      const state = abilityAccessCtrl.createAtManager().getSelfPermissionStatus(permission as Permissions);
      if (state === abilityAccessCtrl.PermissionStatus.GRANTED) return 'granted';
      if (state === abilityAccessCtrl.PermissionStatus.NOT_DETERMINED) return 'not_determined';
      if (state === abilityAccessCtrl.PermissionStatus.DENIED || state === abilityAccessCtrl.PermissionStatus.RESTRICTED) return 'denied';
    } catch (_) { }
    return 'invalid';
  }

  private refreshPermissions(): void {
    this.permissions = [
      new DevicePermissionRow('contacts', 'contacts', CONTACTS, this.permissionStatus(CONTACTS)),
      new DevicePermissionRow('contacts_write', 'contacts_write', CONTACTS_WRITE, this.permissionStatus(CONTACTS_WRITE)),
      new DevicePermissionRow('calendar_read', 'calendar', CALENDAR_READ, this.permissionStatus(CALENDAR_READ)),
      new DevicePermissionRow('calendar_write', 'calendar', CALENDAR_WRITE, this.permissionStatus(CALENDAR_WRITE)),
      new DevicePermissionRow('location', 'location', LOCATION, this.permissionStatus(LOCATION)),
      new DevicePermissionRow('clipboard_read', 'clipboard', PASTEBOARD_READ, this.permissionStatus(PASTEBOARD_READ)),
      new DevicePermissionRow('photos', 'photos', PHOTOS_READ, this.permissionStatus(PHOTOS_READ))
    ];
  }

  private usable(tool: DeviceToolDefinition): boolean {
    if (tool.foregroundOnly && !this.foregrounded) return false;
    if (tool.source === 'phone_native_alarms' && !this.alarmAccess) return false;
    if (tool.source === 'notifications' && !this.notificationsEnabled) return false;
    for (const cap of tool.syscaps) {
      if (!safeCanIUse(cap)) return false;
    }
    for (const permission of tool.permissions) {
      if (this.permissionStatus(permission) !== 'granted') return false;
    }
    return true;
  }

  private owns(owner: CallOwner): boolean {
    const model = this.model;
    if (model !== owner.model || !model.connected || model.demo || this.scopeKey !== owner.scope || model.scope() !== owner.scope) return false;
    try { return model.repo().transport === owner.transport; } catch (_) { return false; }
  }

  private async sync(): Promise<void> {
    const model = this.model;
    if (!model) return;
    const scope = model.scope();
    if (!model.connected || model.demo || model.profile?.debugMock || scope !== this.scopeKey) {
      this.status = 'offline'; this.toolCount = 0; return;
    }
    let transport: HubTransport;
    try { transport = model.repo().transport; } catch (_) { this.status = 'offline'; this.toolCount = 0; return; }
    const owner: CallOwner = { model: model, scope: scope, transport: transport };
    const task = this.syncing.then(async () => {
      if (!this.owns(owner)) return;
      const id = await this.deviceId();
      if (!this.owns(owner)) return;
      let notificationsEnabled = false;
      try { notificationsEnabled = await notificationManager.isNotificationEnabled(); } catch (_) { notificationsEnabled = false; }
      const alarmAccess = await phoneAlarmGranted();
      if (!this.owns(owner)) return;
      this.notificationsEnabled = notificationsEnabled;
      this.alarmAccess = alarmAccess;
      const selected = this.catalog.filter((tool: DeviceToolDefinition) => this.usable(tool));
      const tools = selected.map((tool: DeviceToolDefinition): Object => tool.wire());
      const modelName = deviceInfo.productModel || deviceInfo.softwareModel || '';
      const series = deviceInfo.productSeries || '';
      const simulator = /emulator|simulator/i.test(modelName + ' ' + series);
      const sent = transport.send(JSON.stringify(Wire.payload(
        ['type', 'device_id', 'platform', 'device_name', 'simulator', 'tools'],
        ['register_phone', id, 'harmony', modelName || deviceInfo.brand || 'HarmonyOS phone', simulator, tools])));
      if (!this.owns(owner)) return;
      if (sent) { this.registeredTransport = transport; this.registeredDeviceId = id; }
      this.registrationKey = JSON.stringify([scope, id]);
      this.toolCount = sent ? selected.length : 0;
      this.status = sent ? 'connected' : 'offline';
    }).catch(() => {
      if (this.owns(owner)) { this.status = 'offline'; this.toolCount = 0; }
    });
    this.syncing = task;
    await task;
  }

  private async deviceId(): Promise<string> {
    const context = this.abilityContext;
    if (!context) throw new Error('storage_unavailable');
    const store = await preferences.getPreferences(context, 'persona.device-features');
    const existing = store.getSync('device_id', '') as string;
    if (existing && /^[a-f0-9-]{36}$/i.test(existing)) return existing;
    const id = util.generateRandomUUID();
    store.putSync('device_id', id); await store.flush();
    return id;
  }

  private resetVoiceExtensionCache(): void {
    this.voiceVoiceIds = [];
    this.voiceVoiceNames = [];
    this.voiceDefaultTimbre = '';
    this.voiceVoicesLoadedModel = '';
    this.voiceVoicesLoadedOwner = '';
    this.voiceVoicesState = 'idle';
    this.voiceTimbre = '';
    this.voiceModel = '';
    this.voiceSpeechGate = true;
  }

  private resetVoiceExtensionState(status: string = 'voice_unavailable', preserveCallsOffer: boolean = false): void {
    this.voiceExtensionId = '';
    this.voiceExtensionManager = '';
    this.voiceFeatures = [];
    this.voiceResumeAvailable = false;
    this.voiceNotice = '';
    this.voiceNoticeCode = '';
    if (!preserveCallsOffer) this.voiceCallsOffer = undefined;
    this.resetVoiceExtensionCache();
    this.voiceStatus = status;
  }

  private voicePreferenceGroup(model?: ClientModel): string {
    const owner = model || this.voiceOwnerModel || this.model;
    return (owner?.profile?.id || '').trim() || (owner?.demo ? 'demo' : '');
  }

  private voiceRequestHeaders(model: ClientModel, manager: string = this.voiceExtensionManager): Record<string, string> | undefined {
    return voiceExtensionHeaders(manager, model.profile?.manager, model.rosterDefaultId);
  }

  private async readVoicePreference(key: string, fallback: string = ''): Promise<string> {
    if (!key) return fallback;
    const context = this.abilityContext;
    if (context) {
      try {
        const store = await preferences.getPreferences(context, 'persona.device-features');
        const value = store.getSync(key, '') as string;
        if (typeof value === 'string' && value.length > 0) {
          this.voicePrefsMemory.set(key, value);
          return value;
        }
      } catch (_) {}
    }
    return this.voicePrefsMemory.get(key) ?? fallback;
  }

  private async saveVoicePreference(key: string, value: string): Promise<void> {
    if (!key) return;
    this.voicePrefsMemory.set(key, value);
    const context = this.abilityContext;
    if (context) {
      try {
        const store = await preferences.getPreferences(context, 'persona.device-features');
        store.putSync(key, value);
        await store.flush();
      } catch (_) {}
    }
  }

  private async loadVoicePreferences(model: ClientModel, extensionId: string, manager: string): Promise<void> {
    const group = this.voicePreferenceGroup(model);
    const savedTimbre = await this.readVoicePreference(voiceTimbrePreferenceKey(group, extensionId, manager), '');
    const savedGate = await this.readVoicePreference(voiceSpeechGatePreferenceKey(group, extensionId, manager), 'true');
    if (this.voiceExtensionId !== extensionId || this.voiceExtensionManager !== manager || this.model !== model) return;
    this.voiceTimbre = savedTimbre;
    this.voiceSpeechGate = savedGate !== 'false';
  }

  private async refreshVoice(): Promise<void> {
    const model = this.model;
    if (this.voiceActive || this.voiceStarting) return;
    const discovery = ++this.voiceDiscoveryGeneration;
    const scope = model?.scope() || '';
    if (!model?.connected || model.demo) {
      this.resetVoiceExtensionState('voice_unavailable');
      return;
    }
    try {
      const repo = model.repo();
      const listHeaders = voiceDiscoveryHeaders(model.profile?.manager);
      const langHeaders = speechSetupAcceptLanguageHeader(model.language || 'default', i18n.getSystemLocale());
      const setupPromise = repo.call(
        SPEECH_SETUP_PATH,
        'GET',
        {},
        '',
        () => discovery === this.voiceDiscoveryGeneration && this.model === model && model.connected && !model.demo &&
          model.scope() === scope,
        false,
        undefined,
        false,
        undefined,
        langHeaders
      ).catch(() => ({} as Record<string, Object>));
      const response = listHeaders
        ? await repo.call('/api/v1/extensions', 'GET', {}, '', undefined, false, undefined, false, undefined, listHeaders)
        : await repo.call('/api/v1/extensions');
      const setupRaw = await setupPromise;
      if (this.voiceActive || this.voiceStarting || discovery !== this.voiceDiscoveryGeneration || this.model !== model || !model.connected || model.demo ||
        model.scope() !== scope) return;
      const parsedSetup = parseSpeechSetup(setupRaw);
      this.voiceCallsOffer = parsedSetup ? speechSetupNeedOffer(parsedSetup.calls) : undefined;
      const rows = Wire.rows(response, 'extensions');
      const voice = rows.find((row: Record<string, Object>) => Wire.text(row, 'kind') === 'voice' && Wire.text(row, 'status') === 'running');
      const waiting = !voice
        ? rows.find((row: Record<string, Object>) => Wire.text(row, 'kind') === 'voice' && Wire.text(row, 'status') === 'needs_setup')
        : undefined;
      const picked = voice || waiting;
      if (!picked) {
        this.resetVoiceExtensionState('voice_unavailable', true);
        return;
      }
      const id = Wire.text(picked, 'id');
      if (!id || !/^[A-Za-z0-9._-]{1,128}$/.test(id)) {
        this.resetVoiceExtensionState('voice_unavailable');
        return;
      }
      const manager = resolveVoiceExtensionManagerFromRow(picked, model.rosterDefaultId);
      if (this.voiceExtensionId !== id || this.voiceExtensionManager !== manager) {
        this.voiceNotice = '';
        this.voiceNoticeCode = '';
        this.resetVoiceExtensionCache();
      }
      this.voiceExtensionId = id;
      this.voiceExtensionManager = manager;
      if (!voice) {
        this.voiceFeatures = [];
        this.voiceResumeAvailable = false;
        this.voiceNotice = '';
        this.voiceNoticeCode = '';
        await this.loadVoicePreferences(model, id, manager);
        if (this.voiceActive || this.voiceStarting || discovery !== this.voiceDiscoveryGeneration || this.model !== model || !model.connected || model.demo ||
          model.scope() !== scope) return;
        this.voiceStatus = 'voice_needs_setup';
        return;
      }
      let info: Record<string, Object>;
      const infoPath = voiceInfoPath(id);
      const headers = this.voiceRequestHeaders(model, manager);
      try {
        info = headers
          ? await repo.call(infoPath, 'GET', {}, '', undefined, false, undefined, false, undefined, headers)
          : await repo.call(infoPath);
      } catch (error) {
        if (!(error instanceof HttpFailure) || error.status !== 404) throw error as Error;
        info = Wire.payload(['protocol'], [1]);
      }
      if (this.voiceActive || this.voiceStarting || discovery !== this.voiceDiscoveryGeneration || this.model !== model || !model.connected || model.demo ||
        model.scope() !== scope) return;
      const highest = Wire.number(info, 'protocol');
      if (!Number.isSafeInteger(highest) || highest < 1) { this.voiceProtocol = 0; this.voiceStatus = 'voice_protocol_unsupported'; return; }
      // /info advertises its highest version. Opt into a version this client implements.
      this.voiceProtocol = highest >= 2 ? 2 : 1;
      this.voiceFeatures = this.voiceProtocol === 2 ? Wire.strings(info, 'features') : [];
      this.voiceResumeAvailable = (this.voiceActive ? this.voiceCallProtocol : this.voiceProtocol) === 2 && this.voiceFeatures.includes('resume');
      await this.loadVoicePreferences(model, id, manager);
      if (this.voiceActive || this.voiceStarting || discovery !== this.voiceDiscoveryGeneration || this.model !== model || !model.connected || model.demo ||
        model.scope() !== scope) return;
      if (Wire.bool(info, 'needs_setup') || Wire.text(info, 'setup') === 'required') {
        this.voiceNotice = '';
        this.voiceNoticeCode = '';
        this.voiceStatus = 'voice_needs_setup';
        return;
      }
      this.voiceStatus = this.voiceTarget() ? 'voice_ready' : this.voiceProtocol === 1 ? 'voice_main_only' : 'voice_target_unavailable';
    } catch (_) {
      if (discovery === this.voiceDiscoveryGeneration && this.model === model && model.scope() === scope) {
        this.resetVoiceExtensionState('voice_unavailable');
      }
    }
  }

  private sameOwner(left: CallOwner | undefined, right: CallOwner): boolean {
    return !!left && left.model === right.model && left.scope === right.scope && left.transport === right.transport;
  }

  private async handleCall(callId: string, name: string, args: Record<string, Object>, owner: CallOwner): Promise<void> {
    if (!this.owns(owner)) return;
    const key = JSON.stringify([owner.scope, callId]);
    const cached = this.completed.get(key);
    if (cached) {
      if (this.sameOwner(cached.owner, owner)) this.sendResult(callId, cached.result, owner);
      return;
    }
    const existing = this.callPending.get(key);
    if (existing) {
      if (this.sameOwner(this.callOwners.get(key), owner)) this.sendResult(callId, await existing, owner);
      return;
    }
    const toolDef = this.catalog.find((item: DeviceToolDefinition) => item.name === name);
    const allowBackgroundRead = !!toolDef && !toolDef.foregroundOnly && !toolDef.write;
    if (!this.foregrounded && !allowBackgroundRead) {
      this.sendResult(callId, resultText('Persona entered the background before the phone action started. Nothing was run.', true), owner);
      return;
    }

    const call: RunningCall = { cancelled: false, expired: false, owner: owner, cancel: undefined, confirmCancel: undefined };
    this.callOwners.set(key, owner);
    this.callState.set(key, call);
    const promise = this.runWithDeadline(key, call, name, args);
    this.callPending.set(key, promise);
    const result = await promise;
    if (this.callPending.get(key) === promise) this.callPending.delete(key);
    this.callState.delete(key);
    this.remember(key, owner, result);
    if (this.foregrounded || allowBackgroundRead) this.sendResult(callId, result, owner);
  }

  private async runWithDeadline(key: string, call: RunningCall, name: string, args: Record<string, Object>): Promise<DeviceResult> {
    let deadline: number = -1;
    const expired = new Promise<DeviceResult>((resolve) => {
      deadline = setTimeout(() => {
        call.expired = true; call.confirmCancel?.();
        if (name === 'phone_document_scan') documentScanBridge.cancelActive();
        resolve(resultText('The phone action timed out after 90 seconds. Check whether it completed before trying again.', true));
      }, TOOL_TIMEOUT_MS);
    });
    const cancelled = new Promise<DeviceResult>((resolve) => { call.cancel = () => resolve(resultText('The phone action was stopped because Persona left the foreground. Nothing was queued or replayed.', true)); });
    const work = this.runTool(call, name, args).then((value: DeviceResult) => value).catch((error: Error) => resultText(error.message || 'Phone action failed.', true));
    const result = await Promise.race([work, expired, cancelled]);
    if (deadline !== -1) clearTimeout(deadline);
    call.cancel = undefined; call.confirmCancel = undefined;
    return result;
  }

  private async resolveDeviceLocked(): Promise<boolean> {
    if (this.lockedOverride !== undefined) return this.lockedOverride;
    return await isDeviceScreenLocked();
  }

  private async runTool(call: RunningCall, name: string, args: Record<string, Object>): Promise<DeviceResult> {
    const tool = this.catalog.find((item: DeviceToolDefinition) => item.name === name);
    if (!tool) return resultText('Unknown phone tool: ' + name + '.', true);
    if (tool.source === 'phone_native_alarms' && (!this.alarmAccess || !await phoneAlarmGranted())) return resultText('Alarm access is unavailable. Review Alarms and Timers on the phone.', true);
    for (const cap of tool.syscaps) {
      if (!safeCanIUse(cap)) return resultText('Capability is unavailable on this HarmonyOS device: ' + cap + '.', true);
    }
    if (tool.foregroundOnly && !this.foregrounded && name !== 'phone_health_request_access') return resultText('This phone action is only available while Persona is on screen.', true);
    for (const permission of tool.permissions) {
      if (this.permissionStatus(permission) === 'not_determined') {
        await this.requestNativePermission(permission);
        this.refreshPermissions(); await this.sync();
      }
      if (call.cancelled || call.expired) return resultText('The phone action ended before permission was granted. Nothing was run.', true);
      if (this.permissionStatus(permission) !== 'granted') return resultText('Permission is unavailable or denied: ' + permission + '. Review Persona in system permission settings.', true);
    }
    if (call.cancelled || call.expired) return resultText('The phone action ended before it started.', true);
    let plan: NativePhoneWritePlan | undefined;
    if (tool.write) {
      const context = this.abilityContext;
      if (!context) return resultText('The phone window is unavailable.', true);
      if (name === 'phone_contacts_create' || name === 'phone_contacts_update') plan = await prepareContactWrite(context, args, name === 'phone_contacts_update');
      else if (tool.source === 'phone_native_alarms') plan = await nativeAlarmPlan(context, name, args);
      else if (name === 'phone_calendar_update_event' || name === 'phone_calendar_delete_event') plan = await prepareCalendarWrite(context, args, name === 'phone_calendar_delete_event');
      else if (name === 'phone_health_write_sample') plan = await prepareHealthWritePlan(context, args);
      else if (name === 'phone_call_start') plan = await prepareCallStartPlan(context, args);
      else if (name === 'phone_messages_compose') plan = await prepareMessagesComposePlan(context, args);
      if (call.cancelled || call.expired || !this.owns(call.owner)) return resultText('The phone action ended before confirmation.', true);
      if (!this.foregrounded || !this.confirmAction) return resultText('The phone cannot show a native confirmation right now. Nothing was changed.', true);
      const summary = plan ? [tr('phone_before'), JSON.stringify(plan.before, null, 2), tr('phone_after'), JSON.stringify(plan.after, null, 2)].join('\n') : '';
      const approved = await this.confirmWrite(call, tool, args, summary);
      if (!approved) return resultText(call.expired ? 'No approval arrived within 90 seconds. Nothing was changed.' : 'The user declined on the phone.', true);
    }
    if (call.cancelled || call.expired || !this.owns(call.owner)) return resultText('The phone action ended before it started.', true);
    const admit = (): boolean => !call.cancelled && !call.expired && this.foregrounded && this.owns(call.owner) && this.usable(tool);
    if (plan) return jsonResult(await plan.execute(admit));
    switch (name) {
      case 'phone_alarms_list': {
        const alarms = await nativeAlarmRows(this.abilityContext);
        return jsonResult(Wire.payload(['count', 'alarms'], [alarms.length, alarms.map((alarm: PhoneAlarm) => alarm.wire())]));
      }
      case 'phone_alarm_pause':
        return jsonResult(await pauseNativeAlarm(this.abilityContext, args, admit));
      case 'phone_alarm_resume': {
        const context = this.abilityContext;
        if (!context) return resultText('The phone window is unavailable.', true);
        return jsonResult(await resumeNativeAlarm(context, args, admit));
      }
      case 'phone_location_search': return jsonResult(await searchNativePlaces(args));
      case 'phone_contacts_search': return await this.searchContacts(args);
      case 'phone_calendar_events': return await this.calendarEvents(args);
      case 'phone_calendar_create_event': return await this.createCalendarEvent(args, admit);
      case 'phone_location_current': return await this.currentLocation();
      case 'phone_device_info': return await this.deviceInfo();
      case 'phone_clipboard_get': return await this.readClipboard();
      case 'phone_clipboard_set': return await this.writeClipboard(args);
      case 'phone_health_summary': return await runHealthSummary(this.abilityContext, this.healthStoreBacking, args, await this.resolveDeviceLocked(), this.scopeKey || 'default');
      case 'phone_health_types': return await runHealthTypes(this.abilityContext, args);
      case 'phone_health_samples': return await runHealthSamples(this.abilityContext, this.healthStoreBacking, args, await this.resolveDeviceLocked(), this.scopeKey || 'default');
      case 'phone_health_sources': return await runHealthSources(this.abilityContext, this.healthStoreBacking, args, await this.resolveDeviceLocked(), this.scopeKey || 'default');
      case 'phone_health_request_access': return await runHealthRequestAccess(this.abilityContext, args, this.foregrounded);
      case 'phone_health_watch': return await runHealthWatch(this.abilityContext, this.healthStoreBacking, args, this.scopeKey || 'default');
      case 'phone_workouts_recent': return await runWorkoutsRecent(this.abilityContext, args);
      case 'phone_workout_detail': return await runWorkoutDetail(this.abilityContext, args);
      case 'phone_photos_recent': return await runPhotosRecent(this.abilityContext, args);
      case 'phone_photo_get': return await runPhotoGet(this.abilityContext, args);
      case 'phone_maps_search_nearby': return await runMapsSearchNearby(this.abilityContext, args);
      case 'phone_maps_navigate': return await runMapsNavigate(this.abilityContext, args, this.foregrounded);
      case 'phone_maps_route': return await runMapsRoute(this.abilityContext, args);
      case 'phone_notify': return await runPhoneNotify(this.abilityContext, args);
      case 'phone_media_play': return await runMediaPlay(this.abilityContext, args, this.foregrounded);
      case 'phone_media_control': return await runMediaControl(args);
      case 'phone_media_open': return await runMediaOpen(this.abilityContext, args, this.foregrounded);
      case 'phone_music_snapshot': return await runMusicSnapshot(args);
      case 'phone_vision_ocr': return await runVisionOcr(args);
      case 'phone_document_scan': return await runDocumentScan(args, this.foregrounded);
      default: return resultText('Unknown phone tool: ' + name + '.', true);
    }
  }

  private async requestNativePermission(permission: string): Promise<void> {
    const context = this.abilityContext;
    if (!context) throw new Error('Permission request is unavailable without an active phone window.');
    const current = this.permissionStatus(permission);
    if (current === 'granted') return;
    if (current === 'not_determined') {
      await abilityAccessCtrl.createAtManager().requestPermissionsFromUser(context, [permission] as Permissions[]);
      return;
    }
    if (current === 'denied') {
      await abilityAccessCtrl.createAtManager().requestPermissionOnSetting(context, [permission] as Permissions[]);
      return;
    }
    throw new Error('Permission is not declared or supported by this HarmonyOS build: ' + permission + '.');
  }

  private async confirmWrite(call: RunningCall, tool: DeviceToolDefinition, args: Record<string, Object>, summary: string = ''): Promise<boolean> {
    return new Promise<boolean>((resolve) => {
      let settled = false;
      const finish = (allowed: boolean): void => {
        if (settled) return;
        settled = true; call.confirmCancel = undefined; resolve(allowed);
      };
      call.confirmCancel = () => finish(false);
      const title = tr(tool.source);
      const detail = summary || (tool.name === 'phone_calendar_create_event' ?
        [optionalText(args, 'title'), optionalText(args, 'start'), optionalText(args, 'end'), optionalText(args, 'location'), optionalText(args, 'calendar')].filter((part: string) => part.length > 0).join('\n') :
        JSON.stringify({ clipboard_text: args['text'] }));
      this.confirmAction?.(title, detail, () => finish(true), () => finish(false));
    });
  }

  private async searchContacts(args: Record<string, Object>): Promise<DeviceResult> {
    const query = optionalText(args, 'query');
    const limit = integerValue(args, 'limit', 10, 1, 50);
    const context = this.abilityContext;
    if (!context) return resultText('Contacts are unavailable right now.', true);
    const all = await contact.queryContacts(context);
    const needle = query.toLocaleLowerCase();
    const digits = query.replace(/[^0-9]/g, '');
    const results: Record<string, Object>[] = [];
    for (const person of all) {
      const name = person.name?.fullName || '';
      const company = person.organization?.name || '';
      const job = person.organization?.title || '';
      const phones = (person.phoneNumbers || []).map((item: contact.PhoneNumber): Object =>
        Wire.payload(['label', 'number'], [item.labelName || 'other', item.phoneNumber]));
      const emails = (person.emails || []).map((item: contact.Email): Object =>
        Wire.payload(['label', 'email'], [item.labelName || 'other', item.email]));
      const searchable = [name, company, job].concat((person.phoneNumbers || []).map((item: contact.PhoneNumber) => item.phoneNumber),
        (person.emails || []).map((item: contact.Email) => item.email)).join(' ').toLocaleLowerCase();
      const phoneDigits = (person.phoneNumbers || []).map((item: contact.PhoneNumber) => item.phoneNumber.replace(/[^0-9]/g, '')).join(' ');
      if (query && !searchable.includes(needle) && !(digits.length >= 3 && phoneDigits.includes(digits))) continue;
      const birthday = (person.events || []).find((item: contact.Event) => item.labelId === contact.Event.EVENT_BIRTHDAY)?.eventDate || '';
      results.push(Wire.payload(['id', 'name', 'company', 'job_title', 'phones', 'emails', 'birthday'], [
        person.key || String(person.id || ''), name, company, job, phones, emails, birthday
      ]));
      if (results.length >= limit) break;
    }
    return jsonResult(Wire.payload(['query', 'count', 'results'], [query, results.length, results]));
  }

  private async calendarList(): Promise<calendarManager.Calendar[]> {
    const context = this.abilityContext;
    if (!context) throw new Error('Calendar is unavailable right now.');
    return calendarManager.getCalendarManager(context).getAllCalendars();
  }

  private async calendarEvents(args: Record<string, Object>): Promise<DeviceResult> {
    const now = new Date(), today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    const start = dateArgument(optionalText(args, 'start'), today);
    const end = dateArgument(optionalText(args, 'end'), new Date(start.getTime() + 7 * 86400000));
    if (end.getTime() <= start.getTime()) return resultText('end must be after start.', true);
    const query = optionalText(args, 'query').toLocaleLowerCase();
    const limit = integerValue(args, 'limit', 50, 1, 200);
    const calendars = await this.calendarList();
    const found: Record<string, Object>[] = [];
    const filter = calendarManager.EventFilter.filterByTime(start.getTime(), end.getTime());
    for (const calendar of calendars) {
      const account = calendar.getAccount();
      const label = account.displayName || account.name || String(calendar.id);
      let events: calendarManager.Event[] = [];
      if (typeof calendar.queryEventInstances === 'function') {
        try {
          events = await calendar.queryEventInstances(
            start.getTime(),
            end.getTime(),
            undefined,
            ['id', 'title', 'startTime', 'endTime', 'instanceStartTime', 'instanceEndTime', 'isAllDay', 'description', 'timeZone', 'location', 'attendee', 'recurrenceRule']
          );
        } catch (_) {
          events = await calendar.getEvents(filter, ['id', 'title', 'startTime', 'endTime', 'isAllDay', 'description', 'timeZone', 'location', 'attendee', 'recurrenceRule']);
        }
      } else {
        events = await calendar.getEvents(filter, ['id', 'title', 'startTime', 'endTime', 'isAllDay', 'description', 'timeZone', 'location', 'attendee', 'recurrenceRule']);
      }
      for (const event of events) {
        const location = event.location?.location || '';
        const notes = (event.description || '').slice(0, 300);
        const searchable = [event.title || '', location, notes].join(' ').toLocaleLowerCase();
        if (query && !searchable.includes(query)) continue;
        const attendees = (event.attendee || []).map((item: calendarManager.Attendee): Object => Wire.payload(['name', 'email'], [item.name || '', item.email || '']));
        const startMs = typeof event.instanceStartTime === 'number' && event.instanceStartTime > 0 ? event.instanceStartTime : event.startTime;
        const endMs = typeof event.instanceEndTime === 'number' && event.instanceEndTime > 0 ? event.instanceEndTime : event.endTime;
        const recurring = hasNativeRecurrence(event);
        const row = Wire.payload(['id', 'title', 'start', 'end', 'all_day', 'calendar', 'location', 'notes', 'attendees', 'recurring'], [
          String(event.id || ''), event.title || '', new Date(startMs).toISOString(), new Date(endMs).toISOString(),
          !!event.isAllDay, label, location, notes, attendees, recurring
        ]);
        if (recurring) row['occurrence_start'] = new Date(startMs).toISOString();
        found.push(row);
        if (found.length >= limit) break;
      }
      if (found.length >= limit) break;
    }
    found.sort((a: Record<string, Object>, b: Record<string, Object>) => Date.parse(String(a['start'])) - Date.parse(String(b['start'])));
    return jsonResult(Wire.payload(['count', 'events'], [found.length, found]));
  }

  private async createCalendarEvent(args: Record<string, Object>, admit: () => boolean): Promise<DeviceResult> {
    const context = this.abilityContext;
    const title = optionalText(args, 'title'), startRaw = optionalText(args, 'start'), endRaw = optionalText(args, 'end');
    if (!context || !title || !startRaw || !endRaw) return resultText('title, start, and end are required.', true);
    const start = dateArgument(startRaw, new Date());
    const end = dateArgument(endRaw, new Date());
    if (end.getTime() <= start.getTime()) return resultText('end must be after start.', true);
    const manager = calendarManager.getCalendarManager(context);
    const requested = optionalText(args, 'calendar').toLocaleLowerCase();
    let selected: calendarManager.Calendar | undefined;
    if (requested) {
      const calendars = await manager.getAllCalendars();
      selected = calendars.find((calendar: calendarManager.Calendar) => {
        const account = calendar.getAccount();
        const values = [account.displayName || '', account.name || ''].map((value: string) => value.toLocaleLowerCase());
        return values.some((value: string) => value === requested || value.includes(requested));
      });
      if (!selected) return resultText('No matching calendar was found.', true);
    } else selected = await new Promise<calendarManager.Calendar>((resolve, reject) => {
      manager.getCalendar().then(resolve).catch(reject);
    });
    if (!selected) return resultText('The default calendar is unavailable.', true);
    const location = optionalText(args, 'location');
    const event: calendarManager.Event = {
      type: calendarManager.EventType.NORMAL,
      title: title,
      startTime: start.getTime(),
      endTime: end.getTime(),
      timeZone: systemDateTime.getTimezoneSync(),
      isAllDay: Wire.bool(args, 'all_day'),
      description: optionalText(args, 'notes')
    };
    if (location) event.location = { location: location };
    if (!admit()) return resultText('The phone action ended before the event was saved.', true);
    const id = await selected.addEvent(event);
    if (id <= 0) return resultText('The calendar did not confirm that the event was saved.', true);
    return jsonResult(Wire.payload(['ok', 'id'], [true, String(id)]));
  }

  private async currentLocation(): Promise<DeviceResult> {
    try {
      const location = await geoLocationManager.getCurrentLocation({ timeoutMs: 15000, maxAccuracy: 100 });
      let address: Record<string, Object> | undefined;
      try {
        const matches = await geoLocationManager.getAddressesFromLocation({ latitude: location.latitude, longitude: location.longitude, maxItems: 1, locale: i18n.getSystemLocale() });
        const place = matches[0];
        if (place) address = Wire.payload(['name', 'country', 'province', 'city', 'district', 'street', 'formatted'], [
          place.placeName || '', place.countryName || '', place.administrativeArea || '', place.locality || '',
          place.subLocality || '', place.roadName || '',
          [place.countryName || '', place.administrativeArea || '', place.locality || '', place.subLocality || '',
            place.roadName || '', place.premises || ''].filter((part: string) => part.length > 0).join(', ')
        ]);
      } catch (_) { }
      const result = Wire.payload(['latitude', 'longitude', 'accuracy_meters', 'altitude_meters', 'timestamp', 'timezone'], [
        location.latitude, location.longitude, location.accuracy, location.altitude,
        new Date(location.timeStamp).toISOString(), systemDateTime.getTimezoneSync()
      ]);
      if (address) result['address'] = address;
      return jsonResult(result);
    } catch (error) { return resultText('Location could not be obtained within 15 seconds: ' + (error as Error).message, true); }
  }

  private async deviceInfo(): Promise<DeviceResult> {
    const bundle = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_WITH_APPLICATION);
    let storageFree: number | undefined;
    let storageTotal: number | undefined;
    try { storageFree = await storageStatistics.getFreeSize(); } catch (_) { }
    try { storageTotal = await storageStatistics.getTotalSize(); } catch (_) { }
    let network = 'offline';
    try {
      if (await connection.hasDefaultNet()) {
        const handle = await connection.getDefaultNet();
        const capability = await connection.getNetCapabilities(handle);
        if (capability.bearerTypes.includes(connection.NetBearType.BEARER_WIFI)) network = 'wifi';
        else if (capability.bearerTypes.includes(connection.NetBearType.BEARER_CELLULAR)) network = 'cellular';
        else if (capability.bearerTypes.includes(connection.NetBearType.BEARER_ETHERNET)) network = 'wired';
      }
    } catch (_) { network = 'unknown'; }
    const charging = batteryInfo.chargingStatus === batteryInfo.BatteryChargeState.ENABLE ? 'charging' :
      batteryInfo.chargingStatus === batteryInfo.BatteryChargeState.FULL ? 'full' :
      batteryInfo.chargingStatus === batteryInfo.BatteryChargeState.DISABLE ? 'unplugged' : 'unknown';
    const profileUrl = this.model?.profile?.baseUrl || '';
    const appInfo = bundle.appInfo;
    const isDebug = appInfo ? !!appInfo.debug : false;
    const diagnostics = buildDeviceDiagnostics({
      bundleId: bundle.name || 'com.example.persona.harmony',
      configuration: isDebug ? 'debug' : 'release',
      hubUrl: profileUrl,
      hubVersion: '',
      hubConnection: this.model?.connected ? 'connected' : 'offline',
      launchedAtIso: this.launchedAtIso,
      toolCount: this.toolCount,
      platformVersion: String(deviceInfo.sdkApiVersion || '')
    });
    const payload = Wire.payload(['model', 'model_name', 'system', 'os_version', 'battery_percent', 'battery_state',
      'storage_free_bytes', 'storage_total_bytes', 'network', 'timezone', 'utc_offset_seconds', 'locale',
      'app_version', 'app_build', 'app_channel', 'build', 'runtime'], [
      deviceInfo.productModel || deviceInfo.softwareModel || '', deviceInfo.productModelAlias || deviceInfo.productModel || '',
      deviceInfo.osFullName || 'HarmonyOS', deviceInfo.osFullName, batteryInfo.batterySOC, charging, storageFree || 0, storageTotal || 0,
      network, systemDateTime.getTimezoneSync(), -new Date().getTimezoneOffset() * 60, i18n.getSystemLocale(),
      bundle.versionName || '', String(bundle.versionCode), isDebug ? 'debug' : 'release',
      diagnostics.build, diagnostics.runtime
    ]);
    return jsonResult(payload);
  }

  private async readClipboard(): Promise<DeviceResult> {
    if (!this.foregrounded) return resultText('Clipboard access requires Persona to be on screen.', true);
    const board: pasteboard.SystemPasteboard = pasteboard.getSystemPasteboard();
    const data: pasteboard.PasteData = await board.getData();
    const mime: string = data.getPrimaryMimeType();
    if (!mime.includes('text')) return resultText('{"text":null,"note":"The clipboard is empty or does not hold text."}');
    const text: string = data.getPrimaryText();
    return jsonResult(Wire.payload(['text', 'characters'], [text, text.length]));
  }

  private async writeClipboard(args: Record<string, Object>): Promise<DeviceResult> {
    if (!this.foregrounded) return resultText('Clipboard access requires Persona to be on screen.', true);
    if (typeof args['text'] !== 'string') return resultText('text is required.', true);
    const value = args['text'] as string;
    const board: pasteboard.SystemPasteboard = pasteboard.getSystemPasteboard();
    const before = board.getChangeCount();
    const data: pasteboard.PasteData = pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, value);
    await board.setData(data);
    if (board.getChangeCount() === before) return resultText('The text did not reach the clipboard. Nothing was copied.', true);
    return jsonResult(Wire.payload(['ok', 'characters'], [true, value.length]));
  }

  private sendResult(callId: string, result: DeviceResult, owner: CallOwner): void {
    if (!this.owns(owner)) return;
    try {
      owner.transport.send(JSON.stringify(Wire.payload(['type', 'call_id', 'content', 'is_error'],
        ['tool_result', callId, result.content, result.is_error])));
    } catch (_) { }
  }

  private remember(key: string, owner: CallOwner, result: DeviceResult): void {
    this.completed.set(key, { owner: owner, result: result });
    if (this.completed.size > COMPLETED_LIMIT) {
      const oldest = this.completed.keys().next().value as string;
      this.completed.delete(oldest); this.callOwners.delete(oldest);
    }
  }

  private cancelAll(_reason: string, preserveVoice: boolean = false): void {
    documentScanBridge.cancelActive();
    this.callState.forEach((call: RunningCall) => {
      call.cancelled = true; call.confirmCancel?.(); call.cancel?.();
    });
    if (!preserveVoice) this.stopVoice('voice_ready');
  }
}

export const deviceFeatures: DeviceFeatures = new DeviceFeatures();
