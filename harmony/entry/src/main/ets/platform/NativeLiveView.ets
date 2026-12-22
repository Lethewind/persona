import { liveViewManager } from '@kit.LiveViewKit';
import { bundleManager, common, wantAgent } from '@kit.AbilityKit';
import type { WantAgent } from '@ohos.wantAgent';
import type { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { tr } from '../design/Strings';
import { shouldEndLiveViewOnBackground } from '../core/HubModules';
import {
  MeetingEventFence,
  allowLiveDetails,
  FLEET_END_DELAY_MS,
  FLEET_LIVE_VIEW_ID,
  MEETING_LIVE_VIEW_ID,
  RECORDING_LIVE_VIEW_ID,
  SWARM_LIVE_VIEW_ID,
  buildCardUri,
  buildFleetLiveViewSpec,
  buildMeetingLiveViewSpec,
  buildRecordingLiveViewSpec,
  buildSwarmLiveViewSpec,
  decideFleetStep,
  decodeFleetState,
  deriveFleetFromSessions,
  deriveMeetingLiveStateFromSchedule,
  deriveSwarmLiveStateFromSessions,
  emptyFleetState,
  emptyMeetingLiveState,
  emptyRecordingLiveState,
  emptySwarmLiveState,
  isFleetWorthUpdating,
  nextMeetingScheduleTransitionDelayMs,
  nextMeetingTransitionDelayMs,
  normalizeMeetingRolloverSchedule,
  reconcileMeetingStateAtTime,
  sameMeetingOccurrence,
  sampleFleetState,
  shouldClearFleetNow
} from '../core/FleetLiveState';
import type {
  FleetLiveState,
  FleetLiveViewSpec,
  FleetSessionSummary,
  FleetStrings,
  MeetingLiveScheduleEntry,
  MeetingLiveState,
  MeetingLiveStrings,
  RecordingLiveState,
  RecordingLiveStrings,
  SwarmLiveState,
  SwarmLiveStrings,
  SwarmSessionLiveInput
} from '../core/FleetLiveState';

export const LIVE_VIEW_ACTION: string = 'persona.liveview.OPEN';

export interface LiveViewPrefsStorage {
  get(key: string): Promise<string | undefined>;
  put(key: string, value: string): Promise<void>;
}

// LiveViewKit can resolve IPC with a nonzero result when one of the native surfaces failed.
function requireMeetingSuccess(result: liveViewManager.LiveViewResult): void {
  if (result.resultCode !== 0) throw new Error('meeting_surface_update_failed');
}

interface MeetingSourceEvent {
  readonly scope: string;
  readonly revision: number;
  readonly sampledAt: number;
  readonly restoreOverlap: boolean;
  readonly schedule?: MeetingLiveScheduleEntry[];
}

interface PreparedMeetingSubmission {
  readonly state: MeetingLiveState;
  readonly payload: liveViewManager.LiveView;
  readonly nowMs: number;
  readonly wallMs: number;
}

const LIVE_VIEW_PREFS_KEY: string = 'live_view_prefs';
const LIVE_VIEW_ICON: string = 'live_view_icon.png';
const LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS: number[] = [5_000, 15_000, 60_000, 300_000];

function fleetStrings(): FleetStrings {
  return {
    appTitle: tr('persona'),
    needsYouCount: tr('live_view_needs_count'),
    workingCount: tr('live_view_working_count'),
    unreadCount: tr('live_view_unread_count'),
    allCaughtUp: tr('live_view_all_caught_up'),
    assistantReplying: tr('live_view_assistant_replying'),
    backgroundTag: tr('live_view_background_tag'),
    anonPermission: tr('live_view_anon_permission'),
    anonPlan: tr('live_view_anon_plan'),
    anonQuestion: tr('live_view_anon_question'),
    anonScreen: tr('live_view_anon_screen'),
    anonWorking: tr('live_view_anon_working'),
    anonUnread: tr('live_view_anon_unread'),
    capsuleNeeds: tr('live_view_capsule_needs'),
    capsuleWorking: tr('live_view_capsule_working'),
    capsuleUnread: tr('live_view_capsule_unread'),
    capsuleCaughtUp: tr('live_view_capsule_done'),
    moreSuffix: tr('live_view_more_count')
  };
}

function recordingStrings(): RecordingLiveStrings {
  return {
    recordingTitle: tr('live_view_recording_title'),
    pausedTitle: tr('live_view_recording_paused'),
    uploadingTitle: tr('live_view_recording_uploading'),
    defaultTopic: tr('live_view_recording_default_topic'),
    capsuleRecording: tr('live_view_recording_capsule_rec'),
    capsulePaused: tr('live_view_recording_capsule_paused'),
    capsuleUploading: tr('live_view_recording_capsule_upload')
  };
}

function meetingStrings(): MeetingLiveStrings {
  return {
    upcomingTitle: tr('live_view_meeting_upcoming_title'),
    startingSoonTitle: tr('live_view_meeting_starting_soon_title'),
    liveTitle: tr('live_view_meeting_live_title'),
    defaultTitle: tr('live_view_meeting_default_title'),
    capsuleUpcoming: tr('live_view_meeting_capsule_upcoming'),
    capsuleLive: tr('live_view_meeting_capsule_live'),
    autoJoinBadge: tr('live_view_meeting_auto_join'),
    redactedTopic: tr('live_view_meeting_redacted')
  };
}

function swarmStrings(): SwarmLiveStrings {
  return {
    activeTitle: tr('live_view_swarm_active_title'),
    waitingTitle: tr('live_view_swarm_waiting_title'),
    doneTitle: tr('live_view_swarm_done_title'),
    defaultTitle: tr('live_view_swarm_default_title'),
    capsuleSwarm: tr('live_view_swarm_capsule'),
    workersSummary: tr('live_view_swarm_workers_summary'),
    threadsSummary: tr('live_view_swarm_threads_summary'),
    redactedTitle: tr('live_view_swarm_redacted')
  };
}

function summarizeSession(model: ClientModel, row: ResourceRow): FleetSessionSummary {
  const data = row.data();
  const machineId = row.machine || Wire.text(data, 'machine_id');
  const sessionId = row.session || Wire.text(data, 'session_id') || row.id;
  const work = Wire.object(data, 'work');
  const workflows = Wire.rows(data, 'workflows');
  const runningWorkflow = workflows.find((wf: Record<string, Object>) => Wire.text(wf, 'status') === 'running' || Wire.bool(wf, 'running'));
  const bgWorking = Wire.bool(data, 'background_working') || Wire.bool(work, 'background_working');
  const updatedMs = Date.parse(Wire.text(data, 'updated_at'));
  const startedMs = Date.parse(Wire.text(work, 'started_at') || Wire.text(data, 'work_started_at'));
  const wfStartedMs = runningWorkflow ? Date.parse(Wire.text(runningWorkflow, 'started_at')) : Number.NaN;
  const effectiveStartMs = bgWorking && Number.isFinite(wfStartedMs) ? wfStartedMs : startedMs;
  const machineName = machineId ? model.machineName(machineId) || machineId : '';
  const spaceName = Wire.text(data, 'space_name');
  const place = [machineName, spaceName].filter((part: string) => !!part).join(' · ');
  const interaction = Wire.object(data, 'pending_interaction');
  const bgDetail = runningWorkflow
    ? [Wire.text(runningWorkflow, 'name'), Wire.text(runningWorkflow, 'phase')].filter((part: string) => !!part).join(' · ')
    : Wire.text(work, 'background_detail') || Wire.text(data, 'last_text');
  return {
    machine: machineId,
    session: sessionId,
    title: row.title || Wire.text(data, 'title') || tr('agent_untitled'),
    place: place,
    state: row.state || Wire.text(data, 'status'),
    detail: Wire.text(data, 'last_text') || row.detail,
    updatedAtSec: Number.isFinite(updatedMs) ? Math.floor(updatedMs / 1000) : 0,
    startedAtSec: Number.isFinite(effectiveStartMs) ? Math.floor(effectiveStartMs / 1000) : 0,
    muted: Wire.bool(data, 'muted') || Wire.bool(data, 'quiet'),
    backgroundWorking: bgWorking,
    backgroundDetail: bgDetail,
    progressDone: runningWorkflow ? Wire.number(runningWorkflow, 'agents_done', 0) : 0,
    progressStarted: runningWorkflow ? Wire.number(runningWorkflow, 'agents_started', 0) : 0,
    interactionKind: Wire.text(interaction, 'kind') || Wire.text(data, 'needs_you_kind'),
    interactionId: Wire.text(interaction, 'id')
  };
}

function extractSwarmInputFromRow(row: ResourceRow): SwarmSessionLiveInput | null {
  const data = row.data();
  const machineId = row.machine || Wire.text(data, 'machine_id');
  const sessionId = row.session || Wire.text(data, 'session_id') || row.id;
  const swarmObj = Wire.object(data, 'swarm');
  if (swarmObj && Wire.bool(swarmObj, 'present', false)) {
    const workingCount = Wire.number(swarmObj, 'working_count', Wire.number(swarmObj, 'working', 0));
    const waitingCount = Wire.number(swarmObj, 'waiting_count', Wire.number(swarmObj, 'waiting', 0));
    const workerCount = Wire.number(swarmObj, 'worker_count', Wire.number(swarmObj, 'member_count', 0));
    const totalCount = Math.max(workerCount, workingCount + waitingCount);
    const active = Wire.bool(swarmObj, 'active', false) || workingCount > 0 || waitingCount > 0;
    const doneThreads = Wire.number(swarmObj, 'done_threads', Wire.number(swarmObj, 'threads_done', 0));
    const totalThreads = Wire.number(swarmObj, 'total_threads', Wire.number(swarmObj, 'threads_total', 0));
    return {
      machine: machineId,
      session: sessionId,
      swarmId: Wire.text(swarmObj, 'swarm_id') || Wire.text(swarmObj, 'id'),
      title: Wire.text(swarmObj, 'title') || row.title || '',
      active: active,
      workingCount: workingCount,
      waitingCount: waitingCount,
      totalCount: totalCount,
      doneThreads: doneThreads,
      totalThreads: totalThreads
    };
  }
  const workers = Wire.rows(data, 'swarm_workers');
  if (workers.length === 0) return null;
  let workerCount = 0;
  let workingCount = 0;
  let waitingCount = 0;
  for (let i = 0; i < workers.length; i++) {
    const entry = workers[i];
    if (!Wire.text(entry, 'name')) continue;
    workerCount++;
    const st = Wire.text(entry, 'state').toLowerCase();
    if (st === 'working' || st === 'running') workingCount++;
    else if (st === 'waiting' || st === 'idle' || st === 'blocked') waitingCount++;
  }
  if (workerCount === 0) return null;
  return {
    machine: machineId,
    session: sessionId,
    swarmId: '',
    title: row.title || '',
    active: (workingCount + waitingCount) > 0,
    workingCount: workingCount,
    waitingCount: waitingCount,
    totalCount: workerCount,
    doneThreads: 0,
    totalThreads: 0
  };
}

/**
 * HarmonyOS LiveViewKit Fleet controller aligned to iOS `LiveActivityController`
 * (apple/Persona/App/LiveActivityController.swift & docs/apple/live-activity.md).
 */
@ObservedV2
export class NativeLiveView {
  @Trace enabled: boolean = false;
  @Trace lockDetails: boolean = false;
  @Trace systemEnabled: boolean = false;
  @Trace active: boolean = false;
  @Trace busy: boolean = false;
  @Trace statusCode: string = '';
  @Trace currentState: FleetLiveState = emptyFleetState(false);
  @Trace recordingActive: boolean = false;
  @Trace recordingState: RecordingLiveState = emptyRecordingLiveState();
  @Trace meetingActive: boolean = false;
  @Trace meetingState: MeetingLiveState = emptyMeetingLiveState(false);
  @Trace meetingStatusCode: string = '';
  @Trace swarmActive: boolean = false;
  @Trace swarmState: SwarmLiveState = emptySwarmLiveState(false);
  @Trace swarmStatusCode: string = '';

  private context: common.UIAbilityContext | undefined;
  private storage: LiveViewPrefsStorage | undefined;
  private shownState: FleetLiveState | undefined;
  private lastUpdatedMs: number = 0;
  private sequence: number = 1;
  private fleetPublishSeq: number = 0;
  private readonly redactedFleetOwners: Set<string> = new Set();

  private readonly meetingEvents: MeetingEventFence = new MeetingEventFence();
  private meetingSourceRevision: number = 0;
  private meetingIntentSource: MeetingSourceEvent | undefined;
  private meetingRolloverSource: MeetingSourceEvent | undefined;
  private commitMeetingClear: (() => void) | undefined;

  private endTimer: number = -1;
  private backgroundGraceTimer: number = -1;
  private backgroundGraceMs: number = 0;
  private customCardEnabled: boolean = true;
  private epoch: number = 0;
  private recordingEpoch: number = 0;
  private meetingChain: Promise<void> = Promise.resolve();
  private swarmChain: Promise<void> = Promise.resolve();
  private foreground: boolean = true;
  private ownerProfile: string = '';
  private ownerManager: string = '';
  private publishedMeetingOwner: string = '';
  private publishedMeetingManager: string = '';
  private publishedMeetingRawLockDetails: boolean = false;
  private nativeMeetingMayDisclose: boolean = false;
  private discoveredMeetingView: boolean = false;
  private meetingCleanupPending: boolean = false;
  private meetingPrivacySeq: number = 0;
  private meetingRevokedSeqByKey: Map<string, number> = new Map<string, number>();
  private meetingRevocationEvictedWatermark: number = 0;
  private inFlightMeetingOwner: string = '';
  private inFlightMeetingManager: string = '';
  private inFlightMeetingState: MeetingLiveState | undefined;
  private publishedMeetingAtMs: number = 0;
  private publishedMeetingWallMs: number = 0;
  private meetingBoundaryTimer: number = -1;
  private meetingBoundaryEpoch: number = 0;
  private meetingRolloverOwner: string = '';
  private meetingRolloverManager: string = '';
  private meetingRolloverSchedule: MeetingLiveScheduleEntry[] = [];
  private meetingRolloverPrivacySeq: number = 0;
  private meetingRolloverAtMs: number = 0;
  private meetingRolloverWallMs: number = 0;
  private meetingRolloverWakeTimer: number = -1;
  private meetingRolloverWakeEpoch: number = 0;
  private meetingRolloverRetryTimer: number = -1;
  private meetingRolloverRetryEpoch: number = 0;
  private meetingRolloverRetryAttempt: number = 0;
  private meetingCleanupRetryTimer: number = -1;
  private meetingCleanupRetryEpoch: number = 0;
  private meetingCleanupRetryAttempt: number = 0;
  private meetingCleanupRetryInFlight: boolean = false;
  private meetingIntentKind: 'none' | 'publish' | 'stop_all' | 'stop_hub' = 'none';
  private meetingIntentHub: string = '';
  private meetingIntentState: MeetingLiveState = emptyMeetingLiveState(false);
  private meetingIntentRawLockDetails: boolean = false;
  private meetingIntentPrivacySeq: number = 0;
  private meetingIntentOwner: string = '';
  private meetingIntentManager: string = '';
  private meetingIntentAtMs: number = 0;
  private meetingIntentWallMs: number = 0;
  private meetingIntentSeq: number = 0;
  private publishedSwarmOwner: string = '';
  private publishedSwarmManager: string = '';
  private publishedSwarmRawLockDetails: boolean = false;
  private nativeSwarmMayDisclose: boolean = false;
  private discoveredSwarmView: boolean = false;
  private swarmCleanupPending: boolean = false;
  private swarmCleanupRetryTimer: number = -1;
  private swarmCleanupRetryEpoch: number = 0;
  private swarmCleanupRetryAttempt: number = 0;
  private swarmCleanupRetryInFlight: boolean = false;
  private swarmPrivacySeq: number = 0;
  private swarmRevokedSeqByKey: Map<string, number> = new Map<string, number>();
  private swarmRevocationEvictedWatermark: number = 0;
  private swarmIntentKind: 'none' | 'publish' | 'stop_all' | 'stop_hub' = 'none';
  private swarmIntentHub: string = '';
  private swarmIntentState: SwarmLiveState = emptySwarmLiveState(false);
  private swarmIntentRawLockDetails: boolean = false;
  private swarmIntentPrivacySeq: number = 0;
  private swarmIntentOwner: string = '';
  private swarmIntentManager: string = '';
  private swarmIntentAtMs: number = 0;
  private swarmIntentSeq: number = 0;
  private rawHubFleet: Record<string, Object> | undefined;

  // Capture before the calendar request, not when an out-of-order response arrives.
  reserveMeetingRevision(): number {
    return ++this.meetingSourceRevision;
  }

  private meetingScope(profile: string, manager: string): string {
    const owner = profile || this.ownerProfile;
    return JSON.stringify([owner, manager || (owner === this.ownerProfile ? this.ownerManager : '')]);
  }

  private fleetSourceAllowsDetails(): boolean {
    return !this.redactedFleetOwners.has(JSON.stringify([this.ownerProfile, this.ownerManager]));
  }

  private enqueueMeetingBool(task: () => Promise<boolean>): Promise<boolean> {
    const next = this.meetingChain.then(task, task);
    this.meetingChain = next.then((): void => {}, (): void => {});
    return next;
  }

  private enqueueMeetingVoid(task: () => Promise<void>): Promise<void> {
    const next = this.meetingChain.then(task, task);
    this.meetingChain = next.then((): void => {}, (): void => {});
    return next;
  }

  private enqueueSwarmBool(task: () => Promise<boolean>): Promise<boolean> {
    const next = this.swarmChain.then(task, task);
    this.swarmChain = next.then((): void => {}, (): void => {});
    return next;
  }

  private enqueueSwarmVoid(task: () => Promise<void>): Promise<void> {
    const next = this.swarmChain.then(task, task);
    this.swarmChain = next.then((): void => {}, (): void => {});
    return next;
  }

  setBackgroundGraceMs(ms: number): void {
    this.backgroundGraceMs = Math.max(0, Math.floor(ms));
  }

  setCustomCardEnabled(enabled: boolean): void {
    this.customCardEnabled = enabled;
  }

  async initialize(context: common.UIAbilityContext, storage?: LiveViewPrefsStorage): Promise<void> {
    this.context = context;
    if (storage) this.storage = storage;
    await this.loadPrefs();
    await this.refreshSystemState();
  }

  private async loadPrefs(): Promise<void> {
    if (!this.storage) return;
    try {
      const raw = await this.storage.get(LIVE_VIEW_PREFS_KEY);
      if (!raw) return;
      const parsed = Wire.parse(raw);
      this.enabled = Wire.bool(parsed, 'enabled', false);
      if (Wire.has(parsed, 'lockDetails')) this.lockDetails = Wire.bool(parsed, 'lockDetails', false);
    } catch (_) {
      // Keep defaults when local preference storage is unavailable.
    }
  }

  private async savePrefs(): Promise<void> {
    if (!this.storage) return;
    try {
      await this.storage.put(LIVE_VIEW_PREFS_KEY, JSON.stringify({ enabled: this.enabled, lockDetails: this.lockDetails }));
    } catch (_) {
      this.statusCode = 'cache_unavailable';
    }
  }

  async refreshSystemState(): Promise<boolean> {
    try {
      this.systemEnabled = await liveViewManager.isLiveViewEnabled();
      if (!this.systemEnabled && this.active) {
        this.active = false;
        this.shownState = undefined;
      }
      return this.systemEnabled;
    } catch (_) {
      this.systemEnabled = false;
      return false;
    }
  }

  private cancelMeetingCleanupRetryTimer(): void {
    this.meetingCleanupRetryEpoch++;
    this.meetingCleanupRetryInFlight = false;
    if (this.meetingCleanupRetryTimer !== -1) {
      clearTimeout(this.meetingCleanupRetryTimer);
      this.meetingCleanupRetryTimer = -1;
    }
  }

  private scheduleMeetingCleanupRetry(): void {
    if (!this.meetingCleanupPending || (!this.meetingActive && !this.discoveredMeetingView)) {
      return;
    }
    // Preserve an already-armed deadline or queued/in-flight automatic retry.
    if (this.meetingCleanupRetryTimer !== -1 || this.meetingCleanupRetryInFlight) {
      return;
    }
    if (this.meetingCleanupRetryAttempt >= LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS.length) {
      return;
    }
    const delayMs = LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS[this.meetingCleanupRetryAttempt];
    const capturedEpoch = this.meetingCleanupRetryEpoch;
    this.meetingCleanupRetryTimer = setTimeout((): void => {
      this.meetingCleanupRetryTimer = -1;
      if (capturedEpoch !== this.meetingCleanupRetryEpoch) return;
      this.meetingCleanupRetryInFlight = true;
      this.enqueueMeetingVoid((): Promise<void> => this.runMeetingCleanupRetry(capturedEpoch)).catch(() => {});
    }, delayMs);
  }

  private async runMeetingCleanupRetry(expectedEpoch: number): Promise<void> {
    if (expectedEpoch !== this.meetingCleanupRetryEpoch) {
      return;
    }
    if (!this.meetingCleanupPending ||
      (!this.meetingActive && !this.discoveredMeetingView) ||
      this.meetingIntentKind === 'publish' ||
      this.meetingCleanupRetryAttempt >= LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS.length) {
      this.meetingCleanupRetryInFlight = false;
      return;
    }
    this.meetingCleanupRetryAttempt++;
    let cleanupCleared = false;
    try {
      await this.stopPublishedMeetingFailClosed();
      cleanupCleared = !this.meetingCleanupPending && !this.meetingActive && !this.discoveredMeetingView;
    } finally {
      if (expectedEpoch === this.meetingCleanupRetryEpoch) {
        this.meetingCleanupRetryInFlight = false;
        if (this.meetingCleanupPending && (this.meetingActive || this.discoveredMeetingView)) {
          this.ensureMeetingTimers();
        }
      } else if (cleanupCleared &&
        !this.meetingActive &&
        !this.meetingCleanupPending &&
        !this.discoveredMeetingView &&
        this.enabled &&
        this.meetingIntentKind === 'none' &&
        this.meetingRolloverSchedule.length > 0) {
        this.meetingCleanupRetryInFlight = false;
        this.scheduleMeetingRolloverWakeTimer();
      }
    }
  }

  private ensureMeetingTimers(): void {
    if (this.meetingCleanupPending && (this.meetingActive || this.discoveredMeetingView)) {
      if (this.meetingIntentKind !== 'publish') {
        this.scheduleMeetingCleanupRetry();
      }
      return;
    }
    if (this.meetingActive) {
      this.ensureMeetingBoundaryTimer();
    } else if (this.enabled && !this.discoveredMeetingView &&
      this.meetingIntentKind === 'none' && this.meetingRolloverSchedule.length > 0 &&
      nextMeetingScheduleTransitionDelayMs(
        emptyMeetingLiveState(false),
        this.meetingRolloverSchedule,
        this.currentRolloverNowMs()
      ) > 0) {
      this.scheduleMeetingRolloverWakeTimer();
    }
  }

  private cancelSwarmCleanupRetryTimer(): void {
    this.swarmCleanupRetryEpoch++;
    this.swarmCleanupRetryInFlight = false;
    if (this.swarmCleanupRetryTimer !== -1) {
      clearTimeout(this.swarmCleanupRetryTimer);
      this.swarmCleanupRetryTimer = -1;
    }
  }

  private scheduleSwarmCleanupRetry(): void {
    if (!this.swarmCleanupPending || (!this.swarmActive && !this.discoveredSwarmView)) {
      return;
    }
    // Preserve an already-armed deadline or queued/in-flight automatic retry.
    if (this.swarmCleanupRetryTimer !== -1 || this.swarmCleanupRetryInFlight) {
      return;
    }
    if (this.swarmCleanupRetryAttempt >= LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS.length) {
      return;
    }
    const delayMs = LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS[this.swarmCleanupRetryAttempt];
    const capturedEpoch = this.swarmCleanupRetryEpoch;
    this.swarmCleanupRetryTimer = setTimeout((): void => {
      this.swarmCleanupRetryTimer = -1;
      if (capturedEpoch !== this.swarmCleanupRetryEpoch) return;
      this.swarmCleanupRetryInFlight = true;
      this.enqueueSwarmVoid((): Promise<void> => this.runSwarmCleanupRetry(capturedEpoch)).catch(() => {});
    }, delayMs);
  }

  private async runSwarmCleanupRetry(expectedEpoch: number): Promise<void> {
    if (expectedEpoch !== this.swarmCleanupRetryEpoch) {
      return;
    }
    if (!this.swarmCleanupPending ||
      (!this.swarmActive && !this.discoveredSwarmView) ||
      this.swarmIntentKind === 'publish' ||
      this.swarmCleanupRetryAttempt >= LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS.length) {
      this.swarmCleanupRetryInFlight = false;
      return;
    }
    this.swarmCleanupRetryAttempt++;
    try {
      await this.stopPublishedSwarmFailClosed();
    } finally {
      if (expectedEpoch === this.swarmCleanupRetryEpoch) {
        this.swarmCleanupRetryInFlight = false;
        if (this.swarmCleanupPending && (this.swarmActive || this.discoveredSwarmView)) {
          this.ensureSwarmCleanupRetry();
        }
      }
    }
  }

  private ensureSwarmCleanupRetry(): void {
    if (this.swarmCleanupPending && (this.swarmActive || this.discoveredSwarmView) &&
      this.swarmIntentKind !== 'publish') {
      this.scheduleSwarmCleanupRetry();
    }
  }

  private ensureMeetingBoundaryTimer(): void {
    if (this.enabled && this.meetingActive && !this.meetingCleanupPending &&
      !this.discoveredMeetingView && this.meetingBoundaryTimer === -1 &&
      this.meetingIntentKind === 'none') {
      this.scheduleMeetingBoundaryTimer();
    }
  }

  private cancelMeetingBoundaryTimer(): void {
    this.meetingBoundaryEpoch++;
    if (this.meetingBoundaryTimer !== -1) {
      clearTimeout(this.meetingBoundaryTimer);
      this.meetingBoundaryTimer = -1;
    }
  }

  private cancelMeetingRolloverWakeTimer(): void {
    this.meetingRolloverWakeEpoch++;
    if (this.meetingRolloverWakeTimer !== -1) {
      clearTimeout(this.meetingRolloverWakeTimer);
      this.meetingRolloverWakeTimer = -1;
    }
  }

  private cancelMeetingRolloverRetryTimer(): void {
    this.meetingRolloverRetryEpoch++;
    if (this.meetingRolloverRetryTimer !== -1) {
      clearTimeout(this.meetingRolloverRetryTimer);
      this.meetingRolloverRetryTimer = -1;
    }
  }

  private scheduleMeetingRolloverRetry(): void {
    if (!this.enabled || this.meetingCleanupPending || this.discoveredMeetingView ||
      this.meetingRolloverSchedule.length === 0 || this.meetingIntentKind !== 'none') {
      return;
    }
    if (this.meetingRolloverRetryTimer !== -1) return;
    if (this.meetingRolloverRetryAttempt >= LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS.length) {
      // Terminal recovery (Astra P1-R2-02A / P1-R3-01): prune ended entries, stop expired active view fail-closed,
      // preserve an active meeting's strictly future end/cleanup deadline, and keep future schedule wakeups armed.
      const now = this.currentRolloverNowMs();
      const remaining = normalizeMeetingRolloverSchedule(this.meetingRolloverSchedule, now);
      this.meetingRolloverSchedule = remaining;
      let activePhase = 'none';
      if (this.meetingActive) {
        activePhase = reconcileMeetingStateAtTime(this.meetingState, now).phase;
        if (activePhase === 'ended' || activePhase === 'none') {
          this.enqueueMeetingVoid((): Promise<void> => this.stopPublishedMeetingFailClosed()).catch(() => {});
        }
      }
      const futureEntries = remaining.filter((item: MeetingLiveScheduleEntry): boolean =>
        (item.startMs as number) > now
      );
      let futureWakeDelay = -1;
      if (futureEntries.length > 0) {
        const schedDelay = nextMeetingScheduleTransitionDelayMs(emptyMeetingLiveState(false), futureEntries, now);
        futureWakeDelay = schedDelay > 0
          ? schedDelay
          : Math.max(1, Math.ceil((futureEntries[0].startMs as number) - now));
      }
      if (this.meetingActive && activePhase !== 'ended' && activePhase !== 'none') {
        const activeEndsAtMs = this.meetingState.endsAtMs;
        const activeEndDelay = typeof activeEndsAtMs === 'number' && Number.isFinite(activeEndsAtMs) && activeEndsAtMs > now
          ? Math.max(1, Math.ceil(activeEndsAtMs - now))
          : -1;
        let nextDeadlineMs = -1;
        if (activeEndDelay > 0 && futureWakeDelay > 0) {
          nextDeadlineMs = Math.min(activeEndDelay, futureWakeDelay);
        } else if (activeEndDelay > 0) {
          nextDeadlineMs = activeEndDelay;
        } else if (futureWakeDelay > 0) {
          nextDeadlineMs = futureWakeDelay;
        }
        if (nextDeadlineMs > 0) {
          this.cancelMeetingBoundaryTimer();
          const capturedEpoch = this.meetingBoundaryEpoch;
          const capturedOwner = this.publishedMeetingOwner;
          const capturedId = this.meetingState.meetingId;
          const capturedStartsAtMs = this.meetingState.startsAtMs;
          this.meetingBoundaryTimer = setTimeout((): void => {
            this.meetingBoundaryTimer = -1;
            if (capturedEpoch !== this.meetingBoundaryEpoch) return;
            this.meetingRolloverRetryAttempt = 0;
            this.enqueueMeetingVoid((): Promise<void> =>
              this.runMeetingBoundaryReconcile(capturedEpoch, capturedOwner, capturedId, capturedStartsAtMs)
            ).catch(() => {});
          }, nextDeadlineMs);
        }
      } else if (futureWakeDelay > 0) {
        this.cancelMeetingRolloverWakeTimer();
        const capturedEpoch = this.meetingRolloverWakeEpoch;
        const capturedOwner = this.meetingRolloverOwner;
        const capturedManager = this.meetingRolloverManager;
        const capturedPrivacySeq = this.meetingRolloverPrivacySeq;
        this.meetingRolloverWakeTimer = setTimeout((): void => {
          this.meetingRolloverWakeTimer = -1;
          if (capturedEpoch !== this.meetingRolloverWakeEpoch) return;
          this.meetingRolloverRetryAttempt = 0;
          this.enqueueMeetingVoid((): Promise<void> =>
            this.runMeetingRolloverWake(capturedEpoch, capturedOwner, capturedManager, capturedPrivacySeq)
          ).catch(() => {});
        }, futureWakeDelay);
      }
      return;
    }
    const delayMs = LIVE_VIEW_CLEANUP_RETRY_DELAYS_MS[this.meetingRolloverRetryAttempt++];
    const capturedEpoch = this.meetingRolloverRetryEpoch;
    const capturedOwner = this.meetingRolloverOwner;
    const capturedManager = this.meetingRolloverManager;
    const capturedPrivacySeq = this.meetingRolloverPrivacySeq;
    this.meetingRolloverRetryTimer = setTimeout((): void => {
      this.meetingRolloverRetryTimer = -1;
      if (capturedEpoch !== this.meetingRolloverRetryEpoch) return;
      this.enqueueMeetingVoid((): Promise<void> => {
        if (this.meetingActive && this.publishedMeetingOwner === capturedOwner) {
          return this.runMeetingBoundaryReconcile(
            this.meetingBoundaryEpoch,
            this.publishedMeetingOwner,
            this.meetingState.meetingId,
            this.meetingState.startsAtMs
          );
        }
        return this.runMeetingRolloverWake(
          this.meetingRolloverWakeEpoch,
          capturedOwner,
          capturedManager,
          capturedPrivacySeq
        );
      }).catch(() => {});
    }, delayMs);
  }

  private commitMeetingRollover(owner: string, manager: string, state: MeetingLiveState): void {
    const scope = this.meetingScope(owner, manager);
    // A timer may resume a longer meeting after a shorter overlap ends.
    this.meetingEvents.rollover(scope, state.meetingId, state.startsAtMs);
  }

  private clearMeetingRollover(hubId: string = ''): void {
    if (hubId && this.meetingRolloverOwner && this.meetingRolloverOwner !== hubId) {
      return;
    }
    this.cancelMeetingRolloverWakeTimer();
    this.cancelMeetingRolloverRetryTimer();
    this.meetingRolloverRetryAttempt = 0;
    this.meetingRolloverOwner = '';
    this.meetingRolloverManager = '';
    this.meetingRolloverSchedule = [];
    this.meetingRolloverSource = undefined;
    this.meetingRolloverPrivacySeq = 0;
    this.meetingRolloverAtMs = 0;
    this.meetingRolloverWallMs = 0;
  }

  private currentRolloverNowMs(): number {
    const wallMs = Date.now();
    const delta = this.meetingRolloverWallMs > 0 ? Math.max(0, wallMs - this.meetingRolloverWallMs) : 0;
    return this.meetingRolloverAtMs > 0 ? this.meetingRolloverAtMs + delta : wallMs;
  }

  private scheduleMeetingRolloverWakeTimer(referenceNowMs: number = this.currentRolloverNowMs()): void {
    this.cancelMeetingRolloverWakeTimer();
    if (!this.enabled || this.meetingCleanupPending || this.discoveredMeetingView ||
      this.meetingActive || this.meetingRolloverSchedule.length === 0) {
      return;
    }
    const delayMs = nextMeetingScheduleTransitionDelayMs(
      emptyMeetingLiveState(false),
      this.meetingRolloverSchedule,
      referenceNowMs
    );
    if (delayMs < 0) return;
    const capturedEpoch = this.meetingRolloverWakeEpoch;
    const capturedOwner = this.meetingRolloverOwner;
    const capturedManager = this.meetingRolloverManager;
    const capturedPrivacySeq = this.meetingRolloverPrivacySeq;
    this.meetingRolloverWakeTimer = setTimeout((): void => {
      this.meetingRolloverWakeTimer = -1;
      if (capturedEpoch !== this.meetingRolloverWakeEpoch) return;
      this.enqueueMeetingVoid((): Promise<void> =>
        this.runMeetingRolloverWake(capturedEpoch, capturedOwner, capturedManager, capturedPrivacySeq)
      ).catch(() => {});
    }, delayMs);
  }

  private async runMeetingRolloverWake(
    expectedEpoch: number,
    expectedOwner: string,
    expectedManager: string,
    expectedPrivacySeq: number
  ): Promise<void> {
    if (expectedEpoch !== this.meetingRolloverWakeEpoch ||
      !this.enabled ||
      this.meetingCleanupPending ||
      this.discoveredMeetingView ||
      this.meetingActive ||
      this.meetingIntentKind !== 'none' ||
      this.meetingRolloverOwner !== expectedOwner ||
      this.meetingRolloverPrivacySeq !== expectedPrivacySeq ||
      this.meetingRolloverSchedule.length === 0) {
      return;
    }
    const evalWallMs = Date.now();
    const wallDelta = this.meetingRolloverWallMs > 0 ? Math.max(0, evalWallMs - this.meetingRolloverWallMs) : 0;
    const effectiveNow = this.meetingRolloverAtMs > 0 ? this.meetingRolloverAtMs + wallDelta : evalWallMs;
    const reconciledSchedule = normalizeMeetingRolloverSchedule(this.meetingRolloverSchedule, effectiveNow);
    this.meetingRolloverSchedule = reconciledSchedule;
    this.meetingRolloverAtMs = effectiveNow;
    this.meetingRolloverWallMs = evalWallMs;
    const derived = deriveMeetingLiveStateFromSchedule(reconciledSchedule, true, effectiveNow);
    if (derived.phase === 'none' || derived.phase === 'ended') {
      if (reconciledSchedule.length > 0) {
        this.scheduleMeetingRolloverWakeTimer(effectiveNow);
      }
      return;
    }
    const allowRaw = this.isMeetingRawDisclosureAllowed(
      expectedOwner,
      derived.meetingId,
      derived.lockDetails,
      expectedPrivacySeq
    );
    const effectiveDerived: MeetingLiveState = {
      phase: derived.phase,
      meetingId: derived.meetingId,
      title: derived.title,
      provider: derived.provider,
      startsAtMs: derived.startsAtMs,
      endsAtMs: derived.endsAtMs,
      elapsedMs: derived.elapsedMs,
      autoJoinEnabled: derived.autoJoinEnabled,
      participantCount: derived.participantCount,
      lockDetails: allowRaw
    };
    const ok = await this.startOrUpdateMeetingInternal(
      effectiveDerived,
      effectiveNow,
      expectedOwner,
      expectedManager,
      expectedPrivacySeq,
      true,
      this.meetingRolloverSource
    );
    if (ok) {
      this.meetingRolloverRetryAttempt = 0;
      this.cancelMeetingRolloverRetryTimer();
    } else if (this.enabled &&
      !this.meetingActive &&
      !this.meetingCleanupPending &&
      !this.discoveredMeetingView &&
      this.meetingIntentKind === 'none' &&
      this.meetingRolloverOwner === expectedOwner &&
      this.meetingRolloverSchedule.length > 0) {
      this.scheduleMeetingRolloverRetry();
    }
  }

  private currentPublishedMeetingNowMs(): number {
    const wallMs = Date.now();
    const delta = this.publishedMeetingWallMs > 0 ? Math.max(0, wallMs - this.publishedMeetingWallMs) : 0;
    return this.publishedMeetingAtMs > 0 ? this.publishedMeetingAtMs + delta : wallMs;
  }

  private scheduleMeetingBoundaryTimer(
    referenceNowMs: number = this.currentPublishedMeetingNowMs(),
    skipReachedStartBoundaries: boolean = false
  ): void {
    this.cancelMeetingBoundaryTimer();
    if (!this.enabled || !this.meetingActive || this.meetingCleanupPending || this.discoveredMeetingView) {
      return;
    }
    const rolloverForOwner = this.meetingRolloverOwner === this.publishedMeetingOwner
      ? this.meetingRolloverSchedule
      : [];
    const delayMs = rolloverForOwner.length > 0
      ? nextMeetingScheduleTransitionDelayMs(this.meetingState, rolloverForOwner, referenceNowMs, skipReachedStartBoundaries)
      : nextMeetingTransitionDelayMs(this.meetingState, referenceNowMs, skipReachedStartBoundaries);
    if (delayMs < 0) return;
    const capturedEpoch = this.meetingBoundaryEpoch;
    const capturedOwner = this.publishedMeetingOwner;
    const capturedId = this.meetingState.meetingId;
    const capturedStartsAtMs = this.meetingState.startsAtMs;
    this.meetingBoundaryTimer = setTimeout((): void => {
      this.meetingBoundaryTimer = -1;
      if (capturedEpoch !== this.meetingBoundaryEpoch) return;
      this.enqueueMeetingVoid((): Promise<void> =>
        this.runMeetingBoundaryReconcile(capturedEpoch, capturedOwner, capturedId, capturedStartsAtMs)
      ).catch(() => {});
    }, delayMs);
  }

  private async runMeetingBoundaryReconcile(
    expectedEpoch: number,
    expectedOwner: string,
    expectedId: string,
    expectedStartsAtMs: number
  ): Promise<void> {
    if (expectedEpoch !== this.meetingBoundaryEpoch ||
      !this.enabled ||
      !this.meetingActive ||
      this.meetingCleanupPending ||
      this.discoveredMeetingView ||
      this.meetingIntentKind !== 'none' ||
      this.publishedMeetingOwner !== expectedOwner ||
      this.meetingState.meetingId !== expectedId ||
      this.meetingState.startsAtMs !== expectedStartsAtMs) {
      return;
    }
    const evalWallMs = Date.now();
    const wallDelta = this.publishedMeetingWallMs > 0 ? Math.max(0, evalWallMs - this.publishedMeetingWallMs) : 0;
    const effectiveNow = this.publishedMeetingAtMs > 0 ? this.publishedMeetingAtMs + wallDelta : evalWallMs;
    const timedState = reconcileMeetingStateAtTime(this.meetingState, effectiveNow, wallDelta);
    const hasRolloverForOwner = this.meetingRolloverOwner === expectedOwner && this.meetingRolloverSchedule.length > 0;
    const reconciledSchedule = hasRolloverForOwner
      ? normalizeMeetingRolloverSchedule(this.meetingRolloverSchedule, effectiveNow)
      : [];
    const scheduleDerived = hasRolloverForOwner
      ? deriveMeetingLiveStateFromSchedule(reconciledSchedule, true, effectiveNow)
      : emptyMeetingLiveState(false);
    const rollingToOtherMeeting = hasRolloverForOwner &&
      scheduleDerived.phase !== 'none' &&
      scheduleDerived.phase !== 'ended' &&
      !sameMeetingOccurrence(scheduleDerived, this.meetingState);

    if (timedState.phase === 'ended' || timedState.phase === 'none') {
      if (hasRolloverForOwner) {
        this.meetingRolloverSchedule = reconciledSchedule;
        this.meetingRolloverAtMs = effectiveNow;
        this.meetingRolloverWallMs = evalWallMs;
      }
      if (!rollingToOtherMeeting) {
        await this.stopPublishedMeetingFailClosed();
        if (hasRolloverForOwner &&
          reconciledSchedule.length > 0 &&
          this.enabled &&
          !this.meetingActive &&
          !this.meetingCleanupPending &&
          !this.discoveredMeetingView &&
          this.meetingIntentKind === 'none' &&
          this.meetingRolloverOwner === expectedOwner) {
          this.scheduleMeetingRolloverWakeTimer(effectiveNow);
        }
        return;
      }
    }

    if (!rollingToOtherMeeting && timedState.phase === this.meetingState.phase) {
      this.scheduleMeetingBoundaryTimer(effectiveNow);
      return;
    }

    const capturedManager = this.publishedMeetingManager;
    const capturedIntentSeq = this.meetingIntentSeq;
    const targetCandidate = rollingToOtherMeeting ? scheduleDerived : timedState;
    const targetId = targetCandidate.meetingId;
    const targetRawAllowed = rollingToOtherMeeting ? scheduleDerived.lockDetails : this.publishedMeetingRawLockDetails;
    const capturedPrivacySeq = rollingToOtherMeeting ? this.meetingRolloverPrivacySeq : this.meetingPrivacySeq;
    const preAllowDisclosure = this.lockDetails &&
      targetRawAllowed &&
      this.isMeetingRawDisclosureAllowed(expectedOwner, targetId, true, capturedPrivacySeq);
    const preEffectiveState: MeetingLiveState = {
      phase: targetCandidate.phase,
      meetingId: targetCandidate.meetingId,
      title: targetCandidate.title,
      provider: targetCandidate.provider,
      startsAtMs: targetCandidate.startsAtMs,
      endsAtMs: targetCandidate.endsAtMs,
      elapsedMs: targetCandidate.elapsedMs,
      autoJoinEnabled: targetCandidate.autoJoinEnabled,
      participantCount: targetCandidate.participantCount,
      lockDetails: preAllowDisclosure
    };
    this.inFlightMeetingOwner = expectedOwner;
    this.inFlightMeetingManager = capturedManager;
    this.inFlightMeetingState = targetCandidate;
    try {
      const preSpec = buildMeetingLiveViewSpec(preEffectiveState, meetingStrings(), effectiveNow);
      const click = await this.buildClickAction(preSpec, expectedOwner, capturedManager);
      if (expectedEpoch !== this.meetingBoundaryEpoch ||
        !this.enabled ||
        !this.meetingActive ||
        this.meetingCleanupPending ||
        this.discoveredMeetingView ||
        this.meetingIntentKind !== 'none' ||
        this.meetingIntentSeq !== capturedIntentSeq ||
        this.publishedMeetingOwner !== expectedOwner ||
        this.meetingState.meetingId !== expectedId ||
        this.meetingState.startsAtMs !== expectedStartsAtMs) {
        if (this.isMeetingSurfaceExposed() && this.publishedMeetingOwner === expectedOwner &&
          this.meetingState.meetingId === expectedId &&
          this.meetingState.startsAtMs === expectedStartsAtMs &&
          (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
            !this.isMeetingRawDisclosureAllowed(expectedOwner, expectedId, true, this.meetingPrivacySeq))) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      if (preAllowDisclosure &&
        (!this.lockDetails || !targetRawAllowed ||
          !this.isMeetingRawDisclosureAllowed(expectedOwner, targetId, true, capturedPrivacySeq))) {
        if (this.isMeetingSurfaceExposed()) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      const finalWallMs = Date.now();
      const finalWallDelta = this.publishedMeetingWallMs > 0 ? Math.max(0, finalWallMs - this.publishedMeetingWallMs) : 0;
      const finalNow = this.publishedMeetingAtMs > 0 ? this.publishedMeetingAtMs + finalWallDelta : finalWallMs;
      // Re-evaluate full retained schedule after async WantAgent creation so a new winner is never missed (Astra P2-02).
      if (hasRolloverForOwner && this.meetingRolloverOwner === expectedOwner) {
        const freshSchedule = normalizeMeetingRolloverSchedule(this.meetingRolloverSchedule, finalNow);
        const freshDerived = deriveMeetingLiveStateFromSchedule(freshSchedule, true, finalNow);
        this.meetingRolloverSchedule = freshSchedule;
        this.meetingRolloverAtMs = finalNow;
        this.meetingRolloverWallMs = finalWallMs;
        if (freshDerived.phase !== 'none' && freshDerived.phase !== 'ended' &&
          !sameMeetingOccurrence(freshDerived, targetCandidate)) {
          this.scheduleMeetingRolloverRetry();
          return;
        }
      }
      const finalTimed = rollingToOtherMeeting
        ? reconcileMeetingStateAtTime(scheduleDerived, finalNow, Math.max(0, finalNow - effectiveNow))
        : reconcileMeetingStateAtTime(this.meetingState, finalNow, finalWallDelta);
      if (finalTimed.phase === 'ended' || finalTimed.phase === 'none') {
        await this.stopPublishedMeetingFailClosed();
        if (hasRolloverForOwner &&
          this.meetingRolloverOwner === expectedOwner &&
          this.enabled &&
          !this.meetingActive &&
          !this.meetingCleanupPending &&
          !this.discoveredMeetingView &&
          this.meetingIntentKind === 'none') {
          const remaining = normalizeMeetingRolloverSchedule(this.meetingRolloverSchedule, finalNow);
          this.meetingRolloverSchedule = remaining;
          if (remaining.length > 0) this.scheduleMeetingRolloverWakeTimer(finalNow);
        }
        return;
      }
      const finalAllowDisclosure = preAllowDisclosure &&
        this.lockDetails &&
        targetRawAllowed &&
        this.isMeetingRawDisclosureAllowed(expectedOwner, targetId, true, capturedPrivacySeq);
      const finalEffectiveState: MeetingLiveState = {
        phase: finalTimed.phase,
        meetingId: finalTimed.meetingId,
        title: finalTimed.title,
        provider: finalTimed.provider,
        startsAtMs: finalTimed.startsAtMs,
        endsAtMs: finalTimed.endsAtMs,
        elapsedMs: finalTimed.elapsedMs,
        autoJoinEnabled: finalTimed.autoJoinEnabled,
        participantCount: finalTimed.participantCount,
        lockDetails: finalAllowDisclosure
      };
      const finalSpec = buildMeetingLiveViewSpec(finalEffectiveState, meetingStrings(), finalNow);
      const payload = this.buildNativePayloadSync(finalSpec, true, click);
      requireMeetingSuccess(await liveViewManager.updateLiveView(payload));
      // Record actual native surface exposure conservatively even if a newer intent changed owner/id.
      if (finalEffectiveState.lockDetails) {
        if (this.meetingActive || this.meetingCleanupPending || this.discoveredMeetingView) {
          this.nativeMeetingMayDisclose = true;
        }
      } else if (this.meetingActive && this.publishedMeetingOwner === expectedOwner &&
        this.meetingState.meetingId === expectedId &&
        this.meetingState.startsAtMs === expectedStartsAtMs &&
        !this.meetingCleanupPending &&
        this.meetingIntentSeq === capturedIntentSeq && this.meetingIntentKind === 'none' &&
        this.meetingBoundaryEpoch === expectedEpoch) {
        this.nativeMeetingMayDisclose = false;
      }
      if (expectedEpoch !== this.meetingBoundaryEpoch ||
        !this.enabled ||
        !this.meetingActive ||
        this.meetingCleanupPending ||
        this.discoveredMeetingView ||
        this.meetingIntentKind !== 'none' ||
        this.meetingIntentSeq !== capturedIntentSeq ||
        this.publishedMeetingOwner !== expectedOwner ||
        this.meetingState.meetingId !== expectedId ||
        this.meetingState.startsAtMs !== expectedStartsAtMs) {
        if (finalEffectiveState.lockDetails && this.meetingActive &&
          this.publishedMeetingOwner === expectedOwner &&
          this.meetingState.meetingId === expectedId &&
          this.meetingState.startsAtMs === expectedStartsAtMs &&
          (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
            !this.isMeetingRawDisclosureAllowed(expectedOwner, targetId, true, capturedPrivacySeq))) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      if (finalEffectiveState.lockDetails &&
        (!this.lockDetails || !targetRawAllowed ||
          !this.isMeetingRawDisclosureAllowed(expectedOwner, targetId, true, capturedPrivacySeq))) {
        this.publishedMeetingRawLockDetails = false;
        await this.stopPublishedMeetingFailClosed();
        return;
      }
      this.meetingState = finalEffectiveState;
      if (rollingToOtherMeeting) this.commitMeetingRollover(expectedOwner, capturedManager, finalEffectiveState);
      this.publishedMeetingRawLockDetails = this.isMeetingRawDisclosureAllowed(
        expectedOwner,
        targetId,
        targetRawAllowed,
        capturedPrivacySeq
      );
      this.nativeMeetingMayDisclose = finalEffectiveState.lockDetails;
      this.publishedMeetingAtMs = finalNow;
      this.publishedMeetingWallMs = finalWallMs;
      if (hasRolloverForOwner && this.meetingRolloverOwner === expectedOwner) {
        this.meetingRolloverSchedule = normalizeMeetingRolloverSchedule(this.meetingRolloverSchedule, finalNow);
        this.meetingRolloverAtMs = finalNow;
        this.meetingRolloverWallMs = finalWallMs;
      }
      this.meetingStatusCode = '';
      this.meetingRolloverRetryAttempt = 0;
      this.cancelMeetingRolloverRetryTimer();
      this.scheduleMeetingBoundaryTimer();
    } catch (err) {
      const code = Wire.number(Wire.record(err as Object), 'code', 0);
      if ((code === 1003500009 || code === 1003500010) &&
        expectedEpoch === this.meetingBoundaryEpoch &&
        this.meetingActive &&
        this.publishedMeetingOwner === expectedOwner &&
        this.meetingState.meetingId === expectedId &&
        this.meetingState.startsAtMs === expectedStartsAtMs &&
        this.meetingIntentSeq === capturedIntentSeq &&
        this.meetingIntentKind === 'none') {
        this.clearMeetingPublished();
        if (hasRolloverForOwner &&
          this.enabled &&
          !this.meetingCleanupPending &&
          !this.discoveredMeetingView &&
          this.meetingRolloverOwner === expectedOwner &&
          this.meetingRolloverSchedule.length > 0) {
          // Do not resurrect the exact occurrence that was dismissed on the OS side (1003500009/1003500010).
          const now = this.currentRolloverNowMs();
          const remaining = this.meetingRolloverSchedule.filter((item: MeetingLiveScheduleEntry): boolean =>
            !(item.id === expectedId && (item.startMs as number) === expectedStartsAtMs)
          );
          this.meetingRolloverSchedule = remaining;
          if (remaining.length > 0) {
            const nextDelay = nextMeetingScheduleTransitionDelayMs(emptyMeetingLiveState(false), remaining, now);
            if (nextDelay > 0) {
              this.scheduleMeetingRolloverWakeTimer(now);
            } else if (nextDelay === 0) {
              // A distinct successor is already due -> reconcile via bounded backoff retry (Astra P1-R2-02C).
              this.scheduleMeetingRolloverRetry();
            }
          }
        }
        return;
      }
      if (this.isMeetingSurfaceExposed() && this.publishedMeetingOwner === expectedOwner &&
        this.meetingState.meetingId === expectedId &&
        this.meetingState.startsAtMs === expectedStartsAtMs &&
        (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
          !this.isMeetingRawDisclosureAllowed(expectedOwner, expectedId, true, capturedPrivacySeq))) {
        await this.stopPublishedMeetingFailClosed();
      } else if (expectedEpoch === this.meetingBoundaryEpoch &&
        this.meetingIntentSeq === capturedIntentSeq &&
        this.meetingIntentKind === 'none' &&
        this.meetingActive &&
        !this.meetingCleanupPending &&
        !this.discoveredMeetingView &&
        this.publishedMeetingOwner === expectedOwner &&
        this.meetingState.meetingId === expectedId &&
        this.meetingState.startsAtMs === expectedStartsAtMs) {
        if (code === 1003500004 || code === 1003500005) this.meetingStatusCode = 'live_view_entitlement_required';
        else this.meetingStatusCode = 'live_view_unavailable';
        // Use bounded backoff retry for rollovers; for single non-schedule meetings, only re-arm strictly future deadlines.
        if (hasRolloverForOwner && this.meetingRolloverSchedule.length > 0) {
          this.scheduleMeetingRolloverRetry();
        } else {
          const refNow = this.currentPublishedMeetingNowMs();
          if (nextMeetingTransitionDelayMs(this.meetingState, refNow, true) > 0) {
            this.scheduleMeetingBoundaryTimer(refNow, true);
          }
        }
      }
    } finally {
      this.inFlightMeetingOwner = '';
      this.inFlightMeetingManager = '';
      this.inFlightMeetingState = undefined;
    }
  }

  private clearMeetingPublished(): void {
    // A failed stop keeps its source pending until a retry confirms the surface is gone.
    if (this.commitMeetingClear) this.commitMeetingClear();
    else this.meetingEvents.release();
    this.commitMeetingClear = undefined;
    this.cancelMeetingBoundaryTimer();
    this.cancelMeetingCleanupRetryTimer();
    this.meetingCleanupRetryAttempt = 0;
    this.publishedMeetingOwner = '';
    this.publishedMeetingManager = '';
    this.publishedMeetingRawLockDetails = false;
    this.nativeMeetingMayDisclose = false;
    this.discoveredMeetingView = false;
    this.meetingCleanupPending = false;
    this.publishedMeetingAtMs = 0;
    this.publishedMeetingWallMs = 0;
    this.meetingState = emptyMeetingLiveState(this.lockDetails);
    this.meetingActive = false;
    this.meetingStatusCode = '';
  }

  private clearSwarmPublished(): void {
    this.cancelSwarmCleanupRetryTimer();
    this.swarmCleanupRetryAttempt = 0;
    this.publishedSwarmOwner = '';
    this.publishedSwarmManager = '';
    this.publishedSwarmRawLockDetails = false;
    this.nativeSwarmMayDisclose = false;
    this.discoveredSwarmView = false;
    this.swarmCleanupPending = false;
    this.swarmState = emptySwarmLiveState(this.lockDetails);
    this.swarmActive = false;
    this.swarmStatusCode = '';
  }

  private isMeetingSurfaceExposed(): boolean {
    return this.discoveredMeetingView || (this.meetingActive && (this.meetingState.lockDetails || this.nativeMeetingMayDisclose));
  }

  private isSwarmSurfaceExposed(): boolean {
    return this.discoveredSwarmView || (this.swarmActive && (this.swarmState.lockDetails || this.nativeSwarmMayDisclose));
  }

  private isMeetingDisclosureUnauthorized(): boolean {
    return !this.lockDetails || !this.publishedMeetingRawLockDetails;
  }

  private isSwarmDisclosureUnauthorized(): boolean {
    return !this.lockDetails || !this.publishedSwarmRawLockDetails;
  }

  private prepareMeetingSubmission(
    targetState: MeetingLiveState,
    targetRawLock: boolean,
    targetPrivacySeq: number,
    targetOwner: string,
    targetAtMs: number,
    targetWallMs: number,
    click: WantAgent | undefined
  ): PreparedMeetingSubmission | undefined {
    const finalWallMs = Date.now();
    const finalQueueDelayMs = Math.max(0, finalWallMs - targetWallMs);
    const finalNow = targetAtMs + finalQueueDelayMs;
    const finalTimed = reconcileMeetingStateAtTime(targetState, finalNow, finalQueueDelayMs);
    if (finalTimed.phase === 'ended' || finalTimed.phase === 'none') {
      return undefined;
    }
    const finalAllowed = this.isMeetingRawDisclosureAllowed(
      targetOwner,
      finalTimed.meetingId,
      targetRawLock,
      targetPrivacySeq
    );
    const finalEffectiveState: MeetingLiveState = {
      phase: finalTimed.phase,
      meetingId: finalTimed.meetingId,
      title: finalTimed.title,
      provider: finalTimed.provider,
      startsAtMs: finalTimed.startsAtMs,
      endsAtMs: finalTimed.endsAtMs,
      elapsedMs: finalTimed.elapsedMs,
      autoJoinEnabled: finalTimed.autoJoinEnabled,
      participantCount: finalTimed.participantCount,
      lockDetails: this.lockDetails && finalAllowed
    };
    const finalSpec = buildMeetingLiveViewSpec(finalEffectiveState, meetingStrings(), finalNow);
    const payload = this.buildNativePayloadSync(finalSpec, true, click);
    return {
      state: finalEffectiveState,
      payload: payload,
      nowMs: finalNow,
      wallMs: finalWallMs
    };
  }

  private async handleExpiredMeetingPublish(seq: number, targetOwner: string): Promise<void> {
    if (this.discoveredMeetingView) {
      if (seq === this.meetingIntentSeq) this.meetingIntentKind = 'none';
      await this.stopPublishedMeetingFailClosed();
      return;
    }
    if (seq === this.meetingIntentSeq) {
      this.meetingIntentKind = 'none';
      if (this.meetingActive && (!this.publishedMeetingOwner || this.publishedMeetingOwner === targetOwner)) {
        await this.stopPublishedMeetingFailClosed();
      } else {
        this.ensureMeetingTimers();
      }
    } else if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
      await this.stopPublishedMeetingFailClosed();
    } else {
      this.ensureMeetingTimers();
    }
  }

  async setEnabled(value: boolean): Promise<void> {
    if (this.busy) return;
    this.busy = true;
    this.statusCode = '';
    try {
      this.enabled = value;
      if (!value) {
        await Promise.all([this.stopNow(), this.stopRecording(), this.savePrefs()]);
      } else {
        await this.savePrefs();
        await this.refreshSystemState();
        if (this.currentState.phase !== 'none') await this.applyState(this.currentState, Date.now());
      }
    } finally {
      this.busy = false;
    }
  }

  async setLockDetails(value: boolean): Promise<void> {
    if (this.busy) return;
    this.busy = true;
    this.statusCode = '';
    try {
      this.lockDetails = value;
      // Invalidate any in-flight publish synchronously without resurrecting stopped views or altering intentKind.
      const mSeq = this.meetingIntentKind === 'publish' ? ++this.meetingIntentSeq : this.meetingIntentSeq;
      const sSeq = this.swarmIntentKind === 'publish' ? ++this.swarmIntentSeq : this.swarmIntentSeq;
      const meetingRefresh = this.enqueueMeetingVoid((): Promise<void> => this.runMeetingPrivacyRefresh(mSeq));
      const swarmRefresh = this.enqueueSwarmVoid((): Promise<void> => this.runSwarmPrivacyRefresh(sSeq));

      await this.savePrefs();
      const rebuilt: FleetLiveState = this.rawHubFleet
        ? decodeFleetState(this.rawHubFleet, this.lockDetails)
        : {
          phase: this.currentState.phase,
          needsYou: this.currentState.needsYou,
          working: this.currentState.working,
          unread: this.currentState.unread,
          items: this.currentState.items,
          workingSince: this.currentState.workingSince,
          assistant: this.currentState.assistant,
          details: this.lockDetails && this.fleetSourceAllowsDetails(),
          stats: this.currentState.stats
        };
      this.currentState = rebuilt;
      if (this.active) await this.applyState(rebuilt, Date.now(), true);
      await Promise.all([meetingRefresh, swarmRefresh]);
    } finally {
      this.busy = false;
    }
  }

  private async stopPublishedMeetingFailClosed(): Promise<void> {
    this.cancelMeetingBoundaryTimer();
    if (!this.meetingActive && !this.discoveredMeetingView) return;
    try {
      const stopSpec = buildMeetingLiveViewSpec(emptyMeetingLiveState(false), meetingStrings(), Date.now());
      const stopPayload = await this.buildNativePayload(stopSpec, false, '', '');
      requireMeetingSuccess(await liveViewManager.stopLiveView(stopPayload));
      this.clearMeetingPublished();
    } catch (err) {
      const code = Wire.number(Wire.record(err as Object), 'code', 0);
      if (code === 1003500009 || code === 1003500010) {
        this.clearMeetingPublished();
      } else {
        this.meetingCleanupPending = true;
        this.publishedMeetingRawLockDetails = false;
        this.meetingStatusCode = 'live_view_unavailable';
        this.scheduleMeetingCleanupRetry();
      }
    }
  }

  private async stopPublishedSwarmFailClosed(): Promise<void> {
    if (!this.swarmActive && !this.discoveredSwarmView) return;
    try {
      const stopSpec = buildSwarmLiveViewSpec(emptySwarmLiveState(false), swarmStrings(), Date.now());
      const stopPayload = await this.buildNativePayload(stopSpec, false, '', '');
      await liveViewManager.stopLiveView(stopPayload);
      this.clearSwarmPublished();
    } catch (err) {
      const code = Wire.number(Wire.record(err as Object), 'code', 0);
      if (code === 1003500009 || code === 1003500010) {
        this.clearSwarmPublished();
      } else {
        this.swarmCleanupPending = true;
        this.publishedSwarmRawLockDetails = false;
        this.swarmStatusCode = 'live_view_unavailable';
        this.scheduleSwarmCleanupRetry();
      }
    }
  }

  private async reconcilePublishedMeetingRedaction(): Promise<void> {
    if (!this.isMeetingSurfaceExposed() || !this.isMeetingDisclosureUnauthorized()) return;
    const capturedOwner = this.publishedMeetingOwner;
    const capturedManager = this.publishedMeetingManager;
    const capturedId = this.meetingState.meetingId;
    const capturedIntentSeq = this.meetingIntentSeq;
    const capturedAtMs = this.publishedMeetingAtMs;
    const capturedWallMs = this.publishedMeetingWallMs;
    const evalWallMs = Date.now();
    const wallDelta = capturedWallMs > 0 ? Math.max(0, evalWallMs - capturedWallMs) : 0;
    const effectiveNow = capturedAtMs > 0 ? capturedAtMs + wallDelta : evalWallMs;
    const timedState = reconcileMeetingStateAtTime(this.meetingState, effectiveNow, wallDelta);
    if (timedState.phase === 'ended' || timedState.phase === 'none') {
      await this.stopPublishedMeetingFailClosed();
      return;
    }
    const preRedactedState: MeetingLiveState = {
      phase: timedState.phase,
      meetingId: timedState.meetingId,
      title: timedState.title,
      provider: timedState.provider,
      startsAtMs: timedState.startsAtMs,
      endsAtMs: timedState.endsAtMs,
      elapsedMs: timedState.elapsedMs,
      autoJoinEnabled: timedState.autoJoinEnabled,
      participantCount: timedState.participantCount,
      lockDetails: false
    };
    try {
      const preSpec = buildMeetingLiveViewSpec(preRedactedState, meetingStrings(), effectiveNow);
      const click = await this.buildClickAction(preSpec, capturedOwner, capturedManager);
      if (!this.enabled || this.meetingCleanupPending) {
        if (this.meetingActive && this.publishedMeetingOwner === capturedOwner && this.meetingState.meetingId === capturedId) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      if (!this.meetingActive || this.publishedMeetingOwner !== capturedOwner ||
        this.publishedMeetingManager !== capturedManager || this.meetingState.meetingId !== capturedId) {
        return;
      }
      if (!this.isMeetingDisclosureUnauthorized()) {
        return;
      }
      const finalWallMs = Date.now();
      const finalWallDelta = this.publishedMeetingWallMs > 0 ? Math.max(0, finalWallMs - this.publishedMeetingWallMs) : 0;
      const finalNow = this.publishedMeetingAtMs > 0 ? this.publishedMeetingAtMs + finalWallDelta : finalWallMs;
      const finalTimed = reconcileMeetingStateAtTime(this.meetingState, finalNow, finalWallDelta);
      if (finalTimed.phase === 'ended' || finalTimed.phase === 'none') {
        await this.stopPublishedMeetingFailClosed();
        return;
      }
      const finalRedactedState: MeetingLiveState = {
        phase: finalTimed.phase,
        meetingId: finalTimed.meetingId,
        title: finalTimed.title,
        provider: finalTimed.provider,
        startsAtMs: finalTimed.startsAtMs,
        endsAtMs: finalTimed.endsAtMs,
        elapsedMs: finalTimed.elapsedMs,
        autoJoinEnabled: finalTimed.autoJoinEnabled,
        participantCount: finalTimed.participantCount,
        lockDetails: false
      };
      const finalSpec = buildMeetingLiveViewSpec(finalRedactedState, meetingStrings(), finalNow);
      const payload = this.buildNativePayloadSync(finalSpec, true, click);
      requireMeetingSuccess(await liveViewManager.updateLiveView(payload));
      if (this.meetingActive && this.publishedMeetingOwner === capturedOwner && this.meetingState.meetingId === capturedId) {
        this.nativeMeetingMayDisclose = false;
      }
      if (!this.enabled || !this.meetingActive || this.meetingCleanupPending ||
        this.meetingIntentSeq !== capturedIntentSeq ||
        this.publishedMeetingOwner !== capturedOwner ||
        this.publishedMeetingManager !== capturedManager ||
        this.meetingState.meetingId !== capturedId) {
        return;
      }
      this.meetingState = finalRedactedState;
      this.publishedMeetingAtMs = finalNow;
      this.publishedMeetingWallMs = finalWallMs;
      this.scheduleMeetingBoundaryTimer();
    } catch (_) {
      if (this.meetingActive && this.publishedMeetingOwner === capturedOwner && this.meetingState.meetingId === capturedId) {
        await this.stopPublishedMeetingFailClosed();
      }
    }
  }

  private async reconcilePublishedSwarmRedaction(): Promise<void> {
    if (!this.isSwarmSurfaceExposed() || !this.isSwarmDisclosureUnauthorized()) return;
    const capturedOwner = this.publishedSwarmOwner;
    const capturedManager = this.publishedSwarmManager;
    const capturedId = this.swarmState.swarmId;
    const capturedIntentSeq = this.swarmIntentSeq;
    const redactedState: SwarmLiveState = {
      phase: this.swarmState.phase,
      swarmId: this.swarmState.swarmId,
      title: this.swarmState.title,
      machine: this.swarmState.machine,
      session: this.swarmState.session,
      workingCount: this.swarmState.workingCount,
      waitingCount: this.swarmState.waitingCount,
      totalCount: this.swarmState.totalCount,
      doneThreads: this.swarmState.doneThreads,
      totalThreads: this.swarmState.totalThreads,
      lockDetails: false
    };
    try {
      const spec = buildSwarmLiveViewSpec(redactedState, swarmStrings(), Date.now());
      const payload = await this.buildNativePayload(spec, true, capturedOwner, capturedManager);
      if (!this.enabled || this.swarmCleanupPending) {
        if (this.swarmActive && this.publishedSwarmOwner === capturedOwner && this.swarmState.swarmId === capturedId) {
          await this.stopPublishedSwarmFailClosed();
        }
        return;
      }
      if (!this.swarmActive || this.publishedSwarmOwner !== capturedOwner ||
        this.publishedSwarmManager !== capturedManager || this.swarmState.swarmId !== capturedId) {
        return;
      }
      if (!this.isSwarmDisclosureUnauthorized()) {
        return;
      }
      await liveViewManager.updateLiveView(payload);
      if (this.swarmActive && this.publishedSwarmOwner === capturedOwner && this.swarmState.swarmId === capturedId) {
        this.nativeSwarmMayDisclose = false;
      }
      if (!this.enabled || !this.swarmActive || this.swarmCleanupPending ||
        this.swarmIntentSeq !== capturedIntentSeq ||
        this.publishedSwarmOwner !== capturedOwner ||
        this.publishedSwarmManager !== capturedManager ||
        this.swarmState.swarmId !== capturedId) {
        return;
      }
      this.swarmState = redactedState;
    } catch (_) {
      if (this.swarmActive && this.publishedSwarmOwner === capturedOwner && this.swarmState.swarmId === capturedId) {
        await this.stopPublishedSwarmFailClosed();
      }
    }
  }

  private async runMeetingPrivacyRefresh(seq: number): Promise<void> {
    if (this.meetingIntentKind === 'publish') {
      if (seq !== this.meetingIntentSeq) {
        await this.reconcilePublishedMeetingRedaction();
        return;
      }
      const ok = await this.runMeetingPublish(seq);
      if (!ok && this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
        await this.stopPublishedMeetingFailClosed();
      }
      return;
    }
    // Never resurrect or disclose a view with a pending or previously failed teardown, or an untracked discovered view.
    if (this.meetingCleanupPending || this.discoveredMeetingView) {
      await this.stopPublishedMeetingFailClosed();
      return;
    }
    if (this.meetingIntentKind === 'stop_all' ||
      (this.meetingIntentKind === 'stop_hub' && this.meetingActive &&
        (!this.publishedMeetingOwner || this.publishedMeetingOwner === this.meetingIntentHub))) {
      if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
        await this.stopPublishedMeetingFailClosed();
      }
      return;
    }
    if (!this.meetingActive || !this.enabled) return;
    const evalWallMs = Date.now();
    const wallDelta = this.publishedMeetingWallMs > 0 ? Math.max(0, evalWallMs - this.publishedMeetingWallMs) : 0;
    const effectiveNow = this.publishedMeetingAtMs > 0 ? this.publishedMeetingAtMs + wallDelta : evalWallMs;
    const timedState = reconcileMeetingStateAtTime(this.meetingState, effectiveNow, wallDelta);
    if (timedState.phase === 'ended' || timedState.phase === 'none') {
      await this.stopPublishedMeetingFailClosed();
      return;
    }
    const capturedOwner = this.publishedMeetingOwner;
    const capturedManager = this.publishedMeetingManager;
    const capturedId = timedState.meetingId;
    const capturedIntentSeq = this.meetingIntentSeq;
    const capturedPrivacySeq = this.meetingPrivacySeq;
    const effectiveState: MeetingLiveState = {
      phase: timedState.phase,
      meetingId: timedState.meetingId,
      title: timedState.title,
      provider: timedState.provider,
      startsAtMs: timedState.startsAtMs,
      endsAtMs: timedState.endsAtMs,
      elapsedMs: timedState.elapsedMs,
      autoJoinEnabled: timedState.autoJoinEnabled,
      participantCount: timedState.participantCount,
      lockDetails: this.lockDetails && this.publishedMeetingRawLockDetails
    };
    try {
      const preSpec = buildMeetingLiveViewSpec(effectiveState, meetingStrings(), effectiveNow);
      const click = await this.buildClickAction(preSpec, capturedOwner, capturedManager);
      // Revalidate authorization, identity, cleanup state, and intent sequence after async WantAgent creation.
      if (!this.enabled || !this.meetingActive || this.meetingCleanupPending ||
        this.meetingIntentKind !== 'none' || this.meetingIntentSeq !== capturedIntentSeq ||
        this.publishedMeetingOwner !== capturedOwner || this.meetingState.meetingId !== capturedId) {
        if (this.isMeetingSurfaceExposed() && this.publishedMeetingOwner === capturedOwner &&
          this.meetingState.meetingId === capturedId &&
          (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
            !this.isMeetingRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      if (effectiveState.lockDetails &&
        (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
          !this.isMeetingRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
        if (this.isMeetingSurfaceExposed()) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      const finalWallMs = Date.now();
      const finalWallDelta = this.publishedMeetingWallMs > 0 ? Math.max(0, finalWallMs - this.publishedMeetingWallMs) : 0;
      const finalNow = this.publishedMeetingAtMs > 0 ? this.publishedMeetingAtMs + finalWallDelta : finalWallMs;
      const finalTimed = reconcileMeetingStateAtTime(this.meetingState, finalNow, finalWallDelta);
      if (finalTimed.phase === 'ended' || finalTimed.phase === 'none') {
        await this.stopPublishedMeetingFailClosed();
        return;
      }
      // Never widen disclosure relative to the initially authorized refresh state.
      const finalAllowDisclosure = effectiveState.lockDetails &&
        this.lockDetails &&
        this.publishedMeetingRawLockDetails &&
        this.isMeetingRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq);
      const finalEffectiveState: MeetingLiveState = {
        phase: finalTimed.phase,
        meetingId: finalTimed.meetingId,
        title: finalTimed.title,
        provider: finalTimed.provider,
        startsAtMs: finalTimed.startsAtMs,
        endsAtMs: finalTimed.endsAtMs,
        elapsedMs: finalTimed.elapsedMs,
        autoJoinEnabled: finalTimed.autoJoinEnabled,
        participantCount: finalTimed.participantCount,
        lockDetails: finalAllowDisclosure
      };
      const finalSpec = buildMeetingLiveViewSpec(finalEffectiveState, meetingStrings(), finalNow);
      const payload = this.buildNativePayloadSync(finalSpec, true, click);
      requireMeetingSuccess(await liveViewManager.updateLiveView(payload));
      // Record actual native surface exposure conservatively even if a newer intent changed owner/id.
      if (finalEffectiveState.lockDetails) {
        if (this.meetingActive || this.meetingCleanupPending || this.discoveredMeetingView) {
          this.nativeMeetingMayDisclose = true;
        }
      } else if (this.meetingActive && this.publishedMeetingOwner === capturedOwner &&
        this.meetingState.meetingId === capturedId && !this.meetingCleanupPending &&
        this.meetingIntentSeq === capturedIntentSeq && this.meetingIntentKind === 'none') {
        this.nativeMeetingMayDisclose = false;
      }
      // Revalidate identity and intent BEFORE committing state or clearing status after updateLiveView().
      if (!this.enabled || !this.meetingActive || this.meetingCleanupPending ||
        this.meetingIntentKind !== 'none' || this.meetingIntentSeq !== capturedIntentSeq ||
        this.publishedMeetingOwner !== capturedOwner || this.meetingState.meetingId !== capturedId) {
        if (finalEffectiveState.lockDetails && this.meetingActive &&
          this.publishedMeetingOwner === capturedOwner && this.meetingState.meetingId === capturedId &&
          (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
            !this.isMeetingRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
          await this.stopPublishedMeetingFailClosed();
        }
        return;
      }
      if (finalEffectiveState.lockDetails &&
        (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
          !this.isMeetingRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
        this.publishedMeetingRawLockDetails = false;
        await this.stopPublishedMeetingFailClosed();
        return;
      }
      this.meetingState = finalEffectiveState;
      this.nativeMeetingMayDisclose = finalEffectiveState.lockDetails;
      this.publishedMeetingAtMs = finalNow;
      this.publishedMeetingWallMs = finalWallMs;
      this.meetingStatusCode = '';
      this.scheduleMeetingBoundaryTimer();
    } catch (err) {
      if (this.isMeetingSurfaceExposed() && this.publishedMeetingOwner === capturedOwner &&
        this.meetingState.meetingId === capturedId &&
        (!this.lockDetails || !this.publishedMeetingRawLockDetails ||
          !this.isMeetingRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
        await this.stopPublishedMeetingFailClosed();
      } else if (this.meetingIntentSeq === capturedIntentSeq && this.meetingActive && !this.meetingCleanupPending) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (code === 1003500004 || code === 1003500005) this.meetingStatusCode = 'live_view_entitlement_required';
        else this.meetingStatusCode = 'live_view_unavailable';
      }
    }
  }

  private async runSwarmPrivacyRefresh(seq: number): Promise<void> {
    if (this.swarmIntentKind === 'publish') {
      if (seq !== this.swarmIntentSeq) {
        await this.reconcilePublishedSwarmRedaction();
        return;
      }
      const ok = await this.runSwarmPublish(seq);
      if (!ok && this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
        await this.stopPublishedSwarmFailClosed();
      }
      return;
    }
    // Never resurrect or disclose a view with a pending or previously failed teardown, or an untracked discovered view.
    if (this.swarmCleanupPending || this.discoveredSwarmView) {
      await this.stopPublishedSwarmFailClosed();
      return;
    }
    if (this.swarmIntentKind === 'stop_all' ||
      (this.swarmIntentKind === 'stop_hub' && this.swarmActive &&
        (!this.publishedSwarmOwner || this.publishedSwarmOwner === this.swarmIntentHub))) {
      if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
        await this.stopPublishedSwarmFailClosed();
      }
      return;
    }
    if (!this.swarmActive || !this.enabled) return;
    const capturedOwner = this.publishedSwarmOwner;
    const capturedManager = this.publishedSwarmManager;
    const capturedId = this.swarmState.swarmId;
    const capturedIntentSeq = this.swarmIntentSeq;
    const capturedPrivacySeq = this.swarmPrivacySeq;
    const effectiveState: SwarmLiveState = {
      phase: this.swarmState.phase,
      swarmId: this.swarmState.swarmId,
      title: this.swarmState.title,
      machine: this.swarmState.machine,
      session: this.swarmState.session,
      workingCount: this.swarmState.workingCount,
      waitingCount: this.swarmState.waitingCount,
      totalCount: this.swarmState.totalCount,
      doneThreads: this.swarmState.doneThreads,
      totalThreads: this.swarmState.totalThreads,
      lockDetails: this.lockDetails && this.publishedSwarmRawLockDetails
    };
    try {
      const spec = buildSwarmLiveViewSpec(effectiveState, swarmStrings(), Date.now());
      const payload = await this.buildNativePayload(spec, true, capturedOwner, capturedManager);
      // Revalidate authorization, identity, cleanup state, and intent sequence after async WantAgent creation.
      if (!this.enabled || !this.swarmActive || this.swarmCleanupPending ||
        this.swarmIntentKind !== 'none' || this.swarmIntentSeq !== capturedIntentSeq ||
        this.publishedSwarmOwner !== capturedOwner || this.swarmState.swarmId !== capturedId) {
        if (this.isSwarmSurfaceExposed() && this.publishedSwarmOwner === capturedOwner &&
          this.swarmState.swarmId === capturedId &&
          (!this.lockDetails || !this.publishedSwarmRawLockDetails ||
            !this.isSwarmRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
          await this.stopPublishedSwarmFailClosed();
        }
        return;
      }
      if (effectiveState.lockDetails &&
        (!this.lockDetails || !this.publishedSwarmRawLockDetails ||
          !this.isSwarmRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
        if (this.isSwarmSurfaceExposed()) {
          await this.stopPublishedSwarmFailClosed();
        }
        return;
      }
      await liveViewManager.updateLiveView(payload);
      // Record actual native surface exposure conservatively even if a newer intent changed owner/id.
      if (effectiveState.lockDetails) {
        if (this.swarmActive || this.swarmCleanupPending || this.discoveredSwarmView) {
          this.nativeSwarmMayDisclose = true;
        }
      } else if (this.swarmActive && this.publishedSwarmOwner === capturedOwner &&
        this.swarmState.swarmId === capturedId && !this.swarmCleanupPending &&
        this.swarmIntentSeq === capturedIntentSeq && this.swarmIntentKind === 'none') {
        this.nativeSwarmMayDisclose = false;
      }
      // Revalidate identity and intent BEFORE committing state or clearing status after updateLiveView().
      if (!this.enabled || !this.swarmActive || this.swarmCleanupPending ||
        this.swarmIntentKind !== 'none' || this.swarmIntentSeq !== capturedIntentSeq ||
        this.publishedSwarmOwner !== capturedOwner || this.swarmState.swarmId !== capturedId) {
        if (effectiveState.lockDetails && this.swarmActive &&
          this.publishedSwarmOwner === capturedOwner && this.swarmState.swarmId === capturedId &&
          (!this.lockDetails || !this.publishedSwarmRawLockDetails ||
            !this.isSwarmRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
          await this.stopPublishedSwarmFailClosed();
        }
        return;
      }
      if (effectiveState.lockDetails &&
        (!this.lockDetails || !this.publishedSwarmRawLockDetails ||
          !this.isSwarmRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
        this.publishedSwarmRawLockDetails = false;
        await this.stopPublishedSwarmFailClosed();
        return;
      }
      this.swarmState = effectiveState;
      this.nativeSwarmMayDisclose = effectiveState.lockDetails;
      this.swarmStatusCode = '';
    } catch (err) {
      if (this.isSwarmSurfaceExposed() && this.publishedSwarmOwner === capturedOwner &&
        this.swarmState.swarmId === capturedId &&
        (!this.lockDetails || !this.publishedSwarmRawLockDetails ||
          !this.isSwarmRawDisclosureAllowed(capturedOwner, capturedId, true, capturedPrivacySeq))) {
        await this.stopPublishedSwarmFailClosed();
      } else if (this.swarmIntentSeq === capturedIntentSeq && this.swarmActive && !this.swarmCleanupPending) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (code === 1003500004 || code === 1003500005) this.swarmStatusCode = 'live_view_entitlement_required';
        else this.swarmStatusCode = 'live_view_unavailable';
      }
    }
  }

  setForeground(foreground: boolean, hasPushRoute: boolean = true, isDemo: boolean = false): void {
    this.foreground = foreground;
    if (foreground) {
      this.cancelBackgroundGraceTimer();
      this.refreshSystemState().catch(() => {});
      return;
    }
    if (shouldEndLiveViewOnBackground(hasPushRoute, isDemo, this.active)) {
      if (this.backgroundGraceMs > 0) {
        this.scheduleBackgroundGraceStop();
      } else {
        this.stopFleetOnly().catch(() => {});
      }
    }
  }

  private cancelBackgroundGraceTimer(): void {
    if (this.backgroundGraceTimer !== -1) {
      clearTimeout(this.backgroundGraceTimer);
      this.backgroundGraceTimer = -1;
    }
  }

  private scheduleBackgroundGraceStop(): void {
    if (this.backgroundGraceTimer !== -1) return;
    const capturedEpoch = this.epoch;
    this.backgroundGraceTimer = setTimeout((): void => {
      this.backgroundGraceTimer = -1;
      if (!this.foreground && capturedEpoch === this.epoch && this.active) {
        this.stopFleetOnly().catch(() => {});
      }
    }, this.backgroundGraceMs);
  }

  /** Starts or updates the independent Recording LiveView (`id = 7002`), surviving backgrounding while recording. */
  async startOrUpdateRecording(state: RecordingLiveState, nowMs: number = Date.now()): Promise<boolean> {
    this.recordingState = state;
    if (!this.enabled || state.phase === 'none') {
      await this.stopRecording();
      return state.phase === 'none';
    }
    const capturedEpoch = ++this.recordingEpoch;
    const sampledAt = Date.now();
    try {
      const systemOn = await this.refreshSystemState();
      if (!systemOn) {
        this.statusCode = 'live_view_system_disabled';
        return false;
      }
      if (capturedEpoch !== this.recordingEpoch) return false;
      const spec = buildRecordingLiveViewSpec(state, recordingStrings(), nowMs);
      const click = await this.buildClickAction(spec);
      if (capturedEpoch !== this.recordingEpoch) return false;
      const finalNow = nowMs + Math.max(0, Date.now() - sampledAt);
      const payload = this.buildNativePayloadSync(buildRecordingLiveViewSpec(state, recordingStrings(), finalNow), true, click);
      if (!this.recordingActive) {
        try {
          await liveViewManager.startLiveView(payload);
        } catch (err) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500006) await liveViewManager.updateLiveView(payload);
          else throw err as Error;
        }
      } else {
        try {
          await liveViewManager.updateLiveView(payload);
        } catch (err) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500009 || code === 1003500010) {
            await liveViewManager.startLiveView(payload);
          } else {
            throw err as Error;
          }
        }
      }
      if (capturedEpoch !== this.recordingEpoch) return false;
      this.recordingActive = true;
      this.statusCode = '';
      return true;
    } catch (err) {
      const code = Wire.number(Wire.record(err as Object), 'code', 0);
      if (code === 1003500004 || code === 1003500005) this.statusCode = 'live_view_entitlement_required';
      else this.statusCode = 'live_view_unavailable';
      return false;
    }
  }

  async stopRecording(): Promise<void> {
    this.recordingEpoch++;
    this.recordingState = emptyRecordingLiveState();
    if (!this.recordingActive) return;
    this.recordingActive = false;
    try {
      const spec = buildRecordingLiveViewSpec(emptyRecordingLiveState(), recordingStrings(), Date.now());
      const payload = await this.buildNativePayload(spec, false);
      await liveViewManager.stopLiveView(payload);
    } catch (_) {}
  }

  private recordMeetingRevocation(owner: string, meetingId: string): void {
    const key = `${owner}\u0000${meetingId}`;
    const revSeq = ++this.meetingPrivacySeq;
    this.meetingRevokedSeqByKey.delete(key);
    this.meetingRevokedSeqByKey.set(key, revSeq);
    if (this.meetingRevokedSeqByKey.size > 64) {
      const oldest = this.meetingRevokedSeqByKey.keys().next();
      if (!oldest.done) {
        const evictedSeq = this.meetingRevokedSeqByKey.get(oldest.value);
        if (evictedSeq !== undefined) {
          this.meetingRevocationEvictedWatermark = Math.max(this.meetingRevocationEvictedWatermark, evictedSeq);
        }
        this.meetingRevokedSeqByKey.delete(oldest.value);
      }
    }
    if (this.meetingActive && this.publishedMeetingOwner === owner && this.meetingState.meetingId === meetingId) {
      this.publishedMeetingRawLockDetails = false;
    }
  }

  private isMeetingRawDisclosureAllowed(owner: string, meetingId: string, capturedRawLock: boolean, capturedPrivacySeq: number): boolean {
    if (!capturedRawLock) return false;
    const revSeq = this.meetingRevokedSeqByKey.get(`${owner}\u0000${meetingId}`);
    if (revSeq !== undefined) {
      return capturedPrivacySeq > revSeq;
    }
    return capturedPrivacySeq > this.meetingRevocationEvictedWatermark;
  }

  private recordSwarmRevocation(owner: string, swarmId: string): void {
    const key = `${owner}\u0000${swarmId}`;
    const revSeq = ++this.swarmPrivacySeq;
    this.swarmRevokedSeqByKey.delete(key);
    this.swarmRevokedSeqByKey.set(key, revSeq);
    if (this.swarmRevokedSeqByKey.size > 64) {
      const oldest = this.swarmRevokedSeqByKey.keys().next();
      if (!oldest.done) {
        const evictedSeq = this.swarmRevokedSeqByKey.get(oldest.value);
        if (evictedSeq !== undefined) {
          this.swarmRevocationEvictedWatermark = Math.max(this.swarmRevocationEvictedWatermark, evictedSeq);
        }
        this.swarmRevokedSeqByKey.delete(oldest.value);
      }
    }
    if (this.swarmActive && this.publishedSwarmOwner === owner && this.swarmState.swarmId === swarmId) {
      this.publishedSwarmRawLockDetails = false;
    }
  }

  private isSwarmRawDisclosureAllowed(owner: string, swarmId: string, capturedRawLock: boolean, capturedPrivacySeq: number): boolean {
    if (!capturedRawLock) return false;
    const revSeq = this.swarmRevokedSeqByKey.get(`${owner}\u0000${swarmId}`);
    if (revSeq !== undefined) {
      return capturedPrivacySeq > revSeq;
    }
    return capturedPrivacySeq > this.swarmRevocationEvictedWatermark;
  }

  // Calendar requests reserve before fetching. Direct events join that same sequence on arrival;
  // wall time is a timer sample, not an ordering signal after the device clock changes.
  private nextMeetingRevision(revision?: number): number {
    if (revision === undefined) return this.reserveMeetingRevision();
    if (Number.isSafeInteger(revision)) this.meetingSourceRevision = Math.max(this.meetingSourceRevision, revision);
    return revision;
  }

  private foreignMeetingClear(scope: string): boolean {
    if (this.meetingIntentKind === 'publish' &&
      this.meetingScope(this.meetingIntentOwner, this.meetingIntentManager) !== scope) return true;
    if (this.meetingActive) return this.meetingScope(this.publishedMeetingOwner, this.publishedMeetingManager) !== scope;
    return this.meetingRolloverSchedule.length > 0 &&
      this.meetingScope(this.meetingRolloverOwner, this.meetingRolloverManager) !== scope;
  }

  private canSubmitMeeting(source: MeetingSourceEvent, state: MeetingLiveState, ended: boolean): boolean {
    if (this.meetingIntentKind !== 'none' && this.meetingIntentSource &&
      source.revision <= this.meetingIntentSource.revision) return false;
    if (this.meetingIntentKind === 'publish') {
      const targetsIntent = source.scope === this.meetingScope(this.meetingIntentOwner, this.meetingIntentManager) &&
        sameMeetingOccurrence(state, this.meetingIntentState);
      if (ended && state.meetingId && targetsIntent) return this.meetingEvents.isFresh(source.sampledAt, source.revision);
      if (!targetsIntent && !source.restoreOverlap && this.meetingActive &&
        source.scope === this.meetingScope(this.publishedMeetingOwner, this.publishedMeetingManager) &&
        sameMeetingOccurrence(state, this.meetingState)) return false;
    }
    if (ended && state.meetingId && this.meetingIntentKind === 'none' &&
      (!this.meetingActive || source.scope === this.meetingScope(this.publishedMeetingOwner, this.publishedMeetingManager)) &&
      this.meetingEvents.isDisplaced(source.scope, state.meetingId, state.startsAtMs)) {
      return this.meetingEvents.isFresh(source.sampledAt, source.revision);
    }
    return this.meetingEvents.canAccept(source.scope, state.meetingId, state.startsAtMs, ended,
      source.sampledAt, source.revision, source.restoreOverlap);
  }

  private installMeetingSchedule(source: MeetingSourceEvent, owner: string, manager: string,
    privacySeq: number, wallMs: number): void {
    this.clearMeetingRollover();
    if (!source.schedule) return;
    this.meetingRolloverOwner = owner;
    this.meetingRolloverManager = manager;
    // A non-winning cancelled occurrence must not reappear through a later timer rollover.
    this.meetingRolloverSchedule = source.schedule.filter((item: MeetingLiveScheduleEntry): boolean =>
      !this.meetingEvents.isEnded(source.scope, item.id, item.startMs || 0));
    this.meetingRolloverPrivacySeq = privacySeq;
    this.meetingRolloverAtMs = source.sampledAt;
    this.meetingRolloverWallMs = wallMs;
  }

  private stopMeetingFromSource(source: MeetingSourceEvent, owner: string, manager: string, state: MeetingLiveState): Promise<boolean> {
    this.cancelMeetingBoundaryTimer();
    this.meetingIntentKind = owner ? 'stop_hub' : 'stop_all';
    this.meetingIntentHub = owner;
    this.meetingIntentSource = source;
    const seq = ++this.meetingIntentSeq;
    const privacySeq = ++this.meetingPrivacySeq;
    const wallMs = Date.now();
    return this.enqueueMeetingBool(async (): Promise<boolean> => {
      // An end may cancel a pending start without stopping a different still-visible occurrence.
      if (this.meetingActive && (this.meetingScope(this.publishedMeetingOwner, this.publishedMeetingManager) !== source.scope ||
        (state.meetingId && !sameMeetingOccurrence(this.meetingState, state)))) {
        if (this.meetingEvents.endOffscreen(source.scope, state.meetingId, state.startsAtMs, source.sampledAt, source.revision) &&
          this.meetingScope(this.meetingRolloverOwner, this.meetingRolloverManager) === source.scope) {
          this.meetingRolloverSchedule = this.meetingRolloverSchedule.filter((item: MeetingLiveScheduleEntry): boolean =>
            item.id !== state.meetingId || item.startMs !== state.startsAtMs);
        }
        if (seq === this.meetingIntentSeq) this.meetingIntentKind = 'none';
        this.ensureMeetingTimers();
        return false;
      }
      this.commitMeetingClear = (): void => {
        if (!this.meetingActive && state.meetingId) {
          this.meetingEvents.endOffscreen(source.scope, state.meetingId, state.startsAtMs, source.sampledAt, source.revision);
        } else {
          this.meetingEvents.accept(source.scope, '', 0, true, source.sampledAt, source.revision);
        }
        if (this.meetingIntentSource === source) this.installMeetingSchedule(source, owner, manager, privacySeq, wallMs);
        else this.clearMeetingRollover(owner);
      };
      await this.runMeetingStop(seq, owner);
      if (this.meetingActive || this.discoveredMeetingView || this.meetingCleanupPending) return false;
      if (this.meetingIntentSeq === seq) this.scheduleMeetingRolloverWakeTimer();
      return true;
    });
  }

  /** Derives and publishes Meeting LiveView (`id = 7003`) from calendar/schedule entries. */
  async syncMeetingsFromSchedule(
    entries: readonly MeetingLiveScheduleEntry[],
    nowMs: number = Date.now(),
    ownerProfile: string = '',
    ownerManager: string = '',
    revision?: number
  ): Promise<boolean> {
    const resolvedOwner = ownerProfile || this.ownerProfile;
    const resolvedManager = ownerManager || (resolvedOwner === this.ownerProfile ? this.ownerManager : '');
    const scope = this.meetingScope(resolvedOwner, resolvedManager);
    // A calendar may still contain an explicitly ended winner alongside a displaced live meeting.
    const candidates = normalizeMeetingRolloverSchedule(entries, nowMs,
      (id: string, start: number): boolean => this.meetingEvents.isEnded(scope, id, start));
    const derived = deriveMeetingLiveStateFromSchedule(candidates, true, nowMs);
    const empty = derived.phase === 'none' || derived.phase === 'ended';
    if (empty && this.foreignMeetingClear(scope)) return true;
    let revoked = false;
    // Reconcile source-level revocations for published/in-flight/queued meetings of this owner before rejecting a stale winner.
    for (let i = 0; i < entries.length; i++) {
      const entry = entries[i];
      if (entry.isPrivate !== false || !allowLiveDetails(entry)) {
        const matchesPublished = this.meetingActive &&
          this.publishedMeetingOwner === resolvedOwner &&
          this.meetingState.meetingId === entry.id;
        const matchesPending = this.meetingIntentKind === 'publish' &&
          this.meetingIntentOwner === resolvedOwner &&
          this.meetingIntentState.meetingId === entry.id;
        const matchesInFlight = this.inFlightMeetingOwner === resolvedOwner &&
          this.inFlightMeetingState?.meetingId === entry.id;
        const matchesRollover = this.meetingRolloverOwner === resolvedOwner &&
          this.meetingRolloverSchedule.some((item: MeetingLiveScheduleEntry): boolean => item.id === entry.id);
        if (matchesPublished || matchesPending || matchesInFlight || matchesRollover) {
          this.recordMeetingRevocation(resolvedOwner, entry.id);
          revoked = true;
        }
      }
    }
    const source: MeetingSourceEvent = {
      scope: scope, sampledAt: nowMs, revision: this.nextMeetingRevision(revision),
      restoreOverlap: revision !== undefined && derived.phase === 'live',
      schedule: candidates
    };
    const retiredOnly = empty && entries.length > 0 && entries.every((entry: MeetingLiveScheduleEntry): boolean =>
      this.meetingEvents.isRetired(scope, entry.id, entry.startMs || 0));
    if (retiredOnly || !this.canSubmitMeeting(source, derived, empty)) {
      if (revoked) await this.enqueueMeetingVoid((): Promise<void> => this.reconcilePublishedMeetingRedaction());
      return false;
    }
    if (empty) return this.stopMeetingFromSource(source, resolvedOwner, resolvedManager, derived);
    const rolloverPrivacySeq = ++this.meetingPrivacySeq;
    const ok = await this.startOrUpdateMeetingInternal(derived, nowMs, resolvedOwner, resolvedManager,
      rolloverPrivacySeq, false, source);
    if (!ok &&
      this.enabled &&
      !this.meetingActive &&
      !this.meetingCleanupPending &&
      !this.discoveredMeetingView &&
      this.meetingIntentKind === 'none' &&
      this.meetingIntentSource === source && source.schedule && source.schedule.length > 0) {
      // Retain a failed initial schedule only for bounded retry, not as a committed revision.
      this.installMeetingSchedule(source, resolvedOwner, resolvedManager, rolloverPrivacySeq, this.meetingIntentWallMs);
      this.meetingRolloverSource = source;
      this.scheduleMeetingRolloverRetry();
    }
    return ok;
  }

  /** Starts or updates the independent Meeting LiveView (`id = 7003`) with explicit 4-kind intent reconciliation. */
  async startOrUpdateMeeting(
    state: MeetingLiveState,
    nowMs: number = Date.now(),
    ownerProfile: string = '',
    ownerManager: string = '',
    revision?: number
  ): Promise<boolean> {
    const scope = this.meetingScope(ownerProfile, ownerManager);
    const ended = state.phase === 'none' || state.phase === 'ended';
    const resolvedOwner = ownerProfile || this.ownerProfile;
    const resolvedManager = ownerManager || (resolvedOwner === this.ownerProfile ? this.ownerManager : '');
    if (ended && !state.meetingId && this.foreignMeetingClear(scope)) return true;
    const source: MeetingSourceEvent = {
      scope: scope, sampledAt: nowMs, revision: this.nextMeetingRevision(revision ?? state.revision), restoreOverlap: false
    };
    // Privacy is independent of freshness. A submitted IPC may outlive its place in the intent slot.
    const restrict = !ended && (!state.lockDetails || !allowLiveDetails(state));
    const revokeVisible = restrict && this.meetingActive &&
      scope === this.meetingScope(this.publishedMeetingOwner, this.publishedMeetingManager) &&
      sameMeetingOccurrence(this.meetingState, state);
    const revokePending = restrict && this.meetingIntentKind === 'publish' &&
      scope === this.meetingScope(this.meetingIntentOwner, this.meetingIntentManager) &&
      sameMeetingOccurrence(this.meetingIntentState, state);
    const revokeInFlight = restrict && this.inFlightMeetingState &&
      scope === this.meetingScope(this.inFlightMeetingOwner, this.inFlightMeetingManager) &&
      sameMeetingOccurrence(this.inFlightMeetingState, state);
    if (revokeVisible || revokePending || revokeInFlight) this.recordMeetingRevocation(resolvedOwner, state.meetingId);
    const targetsPendingIntent = this.meetingIntentKind === 'publish' &&
      scope === this.meetingScope(this.meetingIntentOwner, this.meetingIntentManager) &&
      sameMeetingOccurrence(state, this.meetingIntentState);
    const targetsVisible = this.meetingActive &&
      scope === this.meetingScope(this.publishedMeetingOwner, this.publishedMeetingManager) &&
      sameMeetingOccurrence(state, this.meetingState);
    if (ended && state.meetingId && this.meetingIntentKind !== 'none' && !targetsPendingIntent && !targetsVisible &&
      this.meetingEvents.isDisplaced(scope, state.meetingId, state.startsAtMs)) {
      const freshAfterIntent = !this.meetingIntentSource || source.revision > this.meetingIntentSource.revision;
      if (freshAfterIntent &&
        this.meetingEvents.endOffscreen(scope, state.meetingId, state.startsAtMs, source.sampledAt, source.revision, false) &&
        this.meetingScope(this.meetingRolloverOwner, this.meetingRolloverManager) === scope) {
        this.meetingRolloverSchedule = this.meetingRolloverSchedule.filter((item: MeetingLiveScheduleEntry): boolean =>
          item.id !== state.meetingId || item.startMs !== state.startsAtMs);
      }
      return false;
    }
    if (!this.canSubmitMeeting(source, state, ended)) {
      if (revokeVisible) await this.enqueueMeetingVoid((): Promise<void> => this.reconcilePublishedMeetingRedaction());
      return false;
    }
    if (ended) return this.stopMeetingFromSource(source, resolvedOwner, resolvedManager, state);
    return this.startOrUpdateMeetingInternal(state, nowMs, resolvedOwner, resolvedManager, undefined, false, source);
  }

  private async startOrUpdateMeetingInternal(
    state: MeetingLiveState,
    nowMs: number,
    resolvedOwner: string,
    resolvedManager: string,
    explicitPrivacySeq: number | undefined,
    alreadyOnMeetingChain: boolean,
    source?: MeetingSourceEvent
  ): Promise<boolean> {
    if (!this.enabled) {
      if (!alreadyOnMeetingChain) await this.stopMeeting('');
      return false;
    }
    // Synchronously record a monotonic identity-scoped revocation on a source-level downgrade.
    const privacySeq = explicitPrivacySeq !== undefined ? explicitPrivacySeq : ++this.meetingPrivacySeq;
    if ((!state.lockDetails || !allowLiveDetails(state)) &&
      (!this.meetingActive || this.publishedMeetingOwner !== resolvedOwner ||
        this.publishedMeetingManager !== resolvedManager || !sameMeetingOccurrence(this.meetingState, state))) {
      this.recordMeetingRevocation(resolvedOwner, state.meetingId);
    }
    this.meetingIntentKind = 'publish';
    this.meetingIntentSource = source;
    this.meetingIntentHub = '';
    this.meetingIntentState = {
      phase: state.phase,
      meetingId: state.meetingId,
      title: state.title,
      provider: state.provider,
      startsAtMs: state.startsAtMs,
      endsAtMs: state.endsAtMs,
      elapsedMs: state.elapsedMs,
      autoJoinEnabled: state.autoJoinEnabled,
      participantCount: state.participantCount,
      lockDetails: state.lockDetails && allowLiveDetails(state)
    };
    this.meetingIntentRawLockDetails = state.lockDetails && allowLiveDetails(state);
    this.meetingIntentPrivacySeq = privacySeq;
    this.meetingIntentOwner = resolvedOwner;
    this.meetingIntentManager = resolvedManager;
    this.meetingIntentAtMs = nowMs;
    this.meetingIntentWallMs = Date.now();
    const seq = ++this.meetingIntentSeq;
    if (alreadyOnMeetingChain) {
      return this.runMeetingPublish(seq);
    }
    return this.enqueueMeetingBool((): Promise<boolean> => this.runMeetingPublish(seq));
  }

  private async runMeetingPublish(seq: number): Promise<boolean> {
    if (seq !== this.meetingIntentSeq || !this.enabled || this.meetingIntentKind !== 'publish') {
      if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
        await this.stopPublishedMeetingFailClosed();
      } else {
        this.ensureMeetingTimers();
      }
      return false;
    }
    const source = this.meetingIntentSource;
    const targetState = this.meetingIntentState;
    // A prior IPC may have committed after admission but before this task reached the chain.
    if (source && !this.meetingEvents.canAccept(source.scope, targetState.meetingId, targetState.startsAtMs,
      false, source.sampledAt, source.revision, source.restoreOverlap)) {
      this.meetingIntentKind = 'none';
      this.ensureMeetingTimers();
      return false;
    }
    const targetRawLock = this.meetingIntentRawLockDetails;
    const targetPrivacySeq = this.meetingIntentPrivacySeq;
    const targetOwner = this.meetingIntentOwner;
    const targetManager = this.meetingIntentManager;
    const targetAtMs = this.meetingIntentAtMs;
    const targetWallMs = this.meetingIntentWallMs;
    this.inFlightMeetingOwner = targetOwner;
    this.inFlightMeetingManager = targetManager;
    this.inFlightMeetingState = targetState;
    try {
      const systemOn = await this.refreshSystemState();
      if (seq !== this.meetingIntentSeq || !this.enabled || this.meetingIntentKind !== 'publish') {
        if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
          await this.stopPublishedMeetingFailClosed();
        } else {
          this.ensureMeetingTimers();
        }
        return false;
      }
      if (!systemOn) {
        this.meetingIntentKind = 'none';
        if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
          await this.stopPublishedMeetingFailClosed();
        }
        if (seq === this.meetingIntentSeq) this.meetingStatusCode = 'live_view_system_disabled';
        this.ensureMeetingTimers();
        return false;
      }
      const evalWallMs = Date.now();
      const queueDelayMs = Math.max(0, evalWallMs - targetWallMs);
      const effectiveNow = targetAtMs + queueDelayMs;
      const timedState = reconcileMeetingStateAtTime(targetState, effectiveNow, queueDelayMs);
      if (timedState.phase === 'ended' || timedState.phase === 'none') {
        await this.handleExpiredMeetingPublish(seq, targetOwner);
        return false;
      }
      const targetCurrentlyAllowed = this.isMeetingRawDisclosureAllowed(
        targetOwner,
        timedState.meetingId,
        targetRawLock,
        targetPrivacySeq
      );
      const effectiveState: MeetingLiveState = {
        phase: timedState.phase,
        meetingId: timedState.meetingId,
        title: timedState.title,
        provider: timedState.provider,
        startsAtMs: timedState.startsAtMs,
        endsAtMs: timedState.endsAtMs,
        elapsedMs: timedState.elapsedMs,
        autoJoinEnabled: timedState.autoJoinEnabled,
        participantCount: timedState.participantCount,
        lockDetails: this.lockDetails && targetCurrentlyAllowed
      };
      const preSpec = buildMeetingLiveViewSpec(effectiveState, meetingStrings(), effectiveNow);
      const click = await this.buildClickAction(preSpec, targetOwner, targetManager);
      if (seq !== this.meetingIntentSeq || !this.enabled || this.meetingIntentKind !== 'publish') {
        if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
          await this.stopPublishedMeetingFailClosed();
        } else {
          this.ensureMeetingTimers();
        }
        return false;
      }
      // Final-boundary synchronous time/phase/disclosure reconciliation immediately before native submission & recovery.
      let submission = this.prepareMeetingSubmission(
        targetState,
        targetRawLock,
        targetPrivacySeq,
        targetOwner,
        targetAtMs,
        targetWallMs,
        click
      );
      if (!submission) {
        await this.handleExpiredMeetingPublish(seq, targetOwner);
        return false;
      }
      if (!this.meetingActive) {
        try {
          requireMeetingSuccess(await liveViewManager.startLiveView(submission.payload));
        } catch (err) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500006) {
            this.discoveredMeetingView = true;
          }
          if (seq !== this.meetingIntentSeq || !this.enabled || this.meetingIntentKind !== 'publish') {
            if (this.discoveredMeetingView || (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized())) {
              await this.stopPublishedMeetingFailClosed();
            }
            return false;
          }
          if (code === 1003500006) {
            const recovery = this.prepareMeetingSubmission(
              targetState,
              targetRawLock,
              targetPrivacySeq,
              targetOwner,
              targetAtMs,
              targetWallMs,
              click
            );
            if (!recovery) {
              await this.handleExpiredMeetingPublish(seq, targetOwner);
              return false;
            }
            submission = recovery;
            requireMeetingSuccess(await liveViewManager.updateLiveView(submission.payload));
          } else {
            throw err as Error;
          }
        }
      } else {
        try {
          requireMeetingSuccess(await liveViewManager.updateLiveView(submission.payload));
        } catch (err) {
          if (seq !== this.meetingIntentSeq || !this.enabled || this.meetingIntentKind !== 'publish') {
            if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
              await this.stopPublishedMeetingFailClosed();
            }
            return false;
          }
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500009 || code === 1003500010) {
            const recovery = this.prepareMeetingSubmission(
              targetState,
              targetRawLock,
              targetPrivacySeq,
              targetOwner,
              targetAtMs,
              targetWallMs,
              click
            );
            if (!recovery) {
              await this.handleExpiredMeetingPublish(seq, targetOwner);
              return false;
            }
            submission = recovery;
            requireMeetingSuccess(await liveViewManager.startLiveView(submission.payload));
          } else {
            throw err as Error;
          }
        }
      }
      const commitRawAllowed = this.isMeetingRawDisclosureAllowed(
        targetOwner,
        targetState.meetingId,
        targetRawLock,
        targetPrivacySeq
      );
      // A lock event can arrive after native submission. Correct the surface before committing;
      // on failure keep tracking the raw submission so the fail-closed stop below owns it.
      if (submission.state.lockDetails && !commitRawAllowed && seq === this.meetingIntentSeq && this.enabled) {
        const redacted = this.prepareMeetingSubmission(targetState, false, targetPrivacySeq, targetOwner,
          targetAtMs, targetWallMs, click);
        if (redacted) {
          try {
            requireMeetingSuccess(await liveViewManager.updateLiveView(redacted.payload));
            submission = redacted;
          } catch (_) {
            // The last confirmed native state is still the original submission.
          }
        }
      }
      // The native view changed even if another intent arrived during IPC. Fence that actual result.
      this.commitMeetingClear = undefined;
      if (source) {
        this.meetingEvents.accept(source.scope, submission.state.meetingId, submission.state.startsAtMs, false,
          source.sampledAt, source.revision, source.restoreOverlap);
        if (source === this.meetingRolloverSource) this.meetingRolloverSource = undefined;
        else if (seq === this.meetingIntentSeq) {
          this.installMeetingSchedule(source, targetOwner, targetManager, targetPrivacySeq, targetWallMs);
        }
      } else {
        this.commitMeetingRollover(targetOwner, targetManager, submission.state);
      }
      this.meetingActive = true;
      this.meetingState = submission.state;
      this.nativeMeetingMayDisclose = submission.state.lockDetails;
      this.discoveredMeetingView = false;
      this.publishedMeetingOwner = targetOwner;
      this.publishedMeetingManager = targetManager;
      this.publishedMeetingRawLockDetails = commitRawAllowed;
      this.meetingCleanupPending = false;
      this.cancelMeetingCleanupRetryTimer();
      this.meetingCleanupRetryAttempt = 0;
      this.publishedMeetingAtMs = submission.nowMs;
      this.publishedMeetingWallMs = submission.wallMs;
      if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
        await this.stopPublishedMeetingFailClosed();
        if (seq === this.meetingIntentSeq) this.meetingIntentKind = 'none';
        return false;
      }
      this.scheduleMeetingBoundaryTimer();
      if (seq !== this.meetingIntentSeq) return false;
      this.meetingIntentKind = 'none';
      this.meetingStatusCode = '';
      return true;
    } catch (err) {
      if (seq === this.meetingIntentSeq) {
        this.meetingIntentKind = 'none';
        if (this.discoveredMeetingView || (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized())) {
          await this.stopPublishedMeetingFailClosed();
        }
        if (seq === this.meetingIntentSeq) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500004 || code === 1003500005) this.meetingStatusCode = 'live_view_entitlement_required';
          else this.meetingStatusCode = 'live_view_unavailable';
        }
        if (this.meetingActive || this.meetingCleanupPending) {
          this.ensureMeetingTimers();
        }
      } else if (this.discoveredMeetingView) {
        await this.stopPublishedMeetingFailClosed();
      }
      return false;
    } finally {
      this.inFlightMeetingOwner = '';
      this.inFlightMeetingManager = '';
      this.inFlightMeetingState = undefined;
    }
  }

  stopMeeting(hubId: string = ''): Promise<void> {
    this.clearMeetingRollover(hubId);
    if (!hubId) {
      this.meetingIntentSource = undefined;
      this.cancelMeetingBoundaryTimer();
      this.meetingIntentKind = 'stop_all';
      this.meetingIntentHub = '';
      const seq = ++this.meetingIntentSeq;
      return this.enqueueMeetingVoid((): Promise<void> => this.runMeetingStop(seq, ''));
    }
    if (this.meetingActive && (!this.publishedMeetingOwner || this.publishedMeetingOwner === hubId)) {
      this.cancelMeetingBoundaryTimer();
    }
    if (this.meetingIntentKind === 'stop_all') {
      return this.enqueueMeetingVoid((): Promise<void> => this.runMeetingStop(-1, hubId));
    }
    if (this.meetingIntentKind === 'publish' && this.meetingIntentOwner !== hubId) {
      return this.enqueueMeetingVoid((): Promise<void> => this.runMeetingStop(-1, hubId));
    }
    this.meetingIntentSource = undefined;
    this.meetingIntentKind = 'stop_hub';
    this.meetingIntentHub = hubId;
    const seq = ++this.meetingIntentSeq;
    return this.enqueueMeetingVoid((): Promise<void> => this.runMeetingStop(seq, hubId));
  }

  private async runMeetingStop(seq: number, hubId: string): Promise<void> {
    if (!hubId) {
      if (!this.meetingActive && !this.discoveredMeetingView) {
        this.clearMeetingPublished();
        if (this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
        return;
      }
      try {
        const spec = buildMeetingLiveViewSpec(emptyMeetingLiveState(this.lockDetails), meetingStrings(), Date.now());
        const payload = await this.buildNativePayload(spec, false, '', '');
        requireMeetingSuccess(await liveViewManager.stopLiveView(payload));
        this.clearMeetingPublished();
        if (this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
      } catch (err) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (code === 1003500009 || code === 1003500010) {
          this.clearMeetingPublished();
          if (this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
        } else {
          this.cancelMeetingBoundaryTimer();
          this.meetingCleanupPending = true;
          this.publishedMeetingRawLockDetails = false;
          this.meetingStatusCode = 'live_view_unavailable';
          this.scheduleMeetingCleanupRetry();
          if (this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
        }
      }
      return;
    }
    // A discovered native view has unknown ownership and must not be forgotten when a hub-scoped stop runs.
    if (this.discoveredMeetingView) {
      if (seq >= 0 && this.meetingIntentSeq === seq) {
        this.meetingIntentKind = 'none';
      }
      await this.stopPublishedMeetingFailClosed();
      return;
    }
    const ownsPublished = this.meetingActive && (!this.publishedMeetingOwner || this.publishedMeetingOwner === hubId);
    if (ownsPublished) {
      try {
        const spec = buildMeetingLiveViewSpec(emptyMeetingLiveState(this.lockDetails), meetingStrings(), Date.now());
        const payload = await this.buildNativePayload(spec, false, '', '');
        requireMeetingSuccess(await liveViewManager.stopLiveView(payload));
        this.clearMeetingPublished();
        if (seq >= 0 && this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
      } catch (err) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (code === 1003500009 || code === 1003500010) {
          this.clearMeetingPublished();
          if (seq >= 0 && this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
        } else {
          this.cancelMeetingBoundaryTimer();
          this.meetingCleanupPending = true;
          this.publishedMeetingRawLockDetails = false;
          this.meetingStatusCode = 'live_view_unavailable';
          this.scheduleMeetingCleanupRetry();
          if (seq >= 0 && this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
        }
      }
      return;
    }
    if (seq >= 0 && this.meetingIntentSeq === seq) this.meetingIntentKind = 'none';
    if (!this.meetingActive) {
      this.clearMeetingPublished();
    } else if (this.isMeetingSurfaceExposed() && this.isMeetingDisclosureUnauthorized()) {
      await this.reconcilePublishedMeetingRedaction();
    } else {
      this.ensureMeetingTimers();
    }
  }

  /** Starts or updates the independent Swarm LiveView (`id = 7004`) with explicit 4-kind intent reconciliation. */
  async startOrUpdateSwarm(
    state: SwarmLiveState,
    nowMs: number = Date.now(),
    ownerProfile: string = '',
    ownerManager: string = ''
  ): Promise<boolean> {
    const resolvedOwner = ownerProfile || this.ownerProfile;
    const resolvedManager = ownerManager || (resolvedOwner === this.ownerProfile ? this.ownerManager : '');
    if (!this.enabled) {
      await this.stopSwarm('');
      return state.phase === 'none';
    }
    if (state.phase === 'none') {
      await this.stopSwarm(resolvedOwner);
      return true;
    }
    // Synchronously record a monotonic identity-scoped revocation on a source-level downgrade.
    const privacySeq = ++this.swarmPrivacySeq;
    if (!state.lockDetails || !allowLiveDetails(state)) {
      this.recordSwarmRevocation(resolvedOwner, state.swarmId);
    }
    this.swarmIntentKind = 'publish';
    this.swarmIntentHub = '';
    this.swarmIntentState = {
      phase: state.phase,
      swarmId: state.swarmId,
      title: state.title,
      machine: state.machine,
      session: state.session,
      workingCount: state.workingCount,
      waitingCount: state.waitingCount,
      totalCount: state.totalCount,
      doneThreads: state.doneThreads,
      totalThreads: state.totalThreads,
      lockDetails: state.lockDetails && allowLiveDetails(state)
    };
    this.swarmIntentRawLockDetails = state.lockDetails && allowLiveDetails(state);
    this.swarmIntentPrivacySeq = privacySeq;
    this.swarmIntentOwner = resolvedOwner;
    this.swarmIntentManager = resolvedManager;
    this.swarmIntentAtMs = nowMs;
    const seq = ++this.swarmIntentSeq;
    return this.enqueueSwarmBool((): Promise<boolean> => this.runSwarmPublish(seq));
  }

  private async runSwarmPublish(seq: number): Promise<boolean> {
    if (seq !== this.swarmIntentSeq || !this.enabled || this.swarmIntentKind !== 'publish') {
      if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
        await this.stopPublishedSwarmFailClosed();
      } else {
        this.ensureSwarmCleanupRetry();
      }
      return false;
    }
    const targetState = this.swarmIntentState;
    const targetRawLock = this.swarmIntentRawLockDetails;
    const targetPrivacySeq = this.swarmIntentPrivacySeq;
    const targetOwner = this.swarmIntentOwner;
    const targetManager = this.swarmIntentManager;
    const targetAtMs = this.swarmIntentAtMs;
    try {
      const systemOn = await this.refreshSystemState();
      if (seq !== this.swarmIntentSeq || !this.enabled || this.swarmIntentKind !== 'publish') {
        if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
          await this.stopPublishedSwarmFailClosed();
        } else {
          this.ensureSwarmCleanupRetry();
        }
        return false;
      }
      if (!systemOn) {
        this.swarmIntentKind = 'none';
        if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
          await this.stopPublishedSwarmFailClosed();
        }
        if (seq === this.swarmIntentSeq) this.swarmStatusCode = 'live_view_system_disabled';
        this.ensureSwarmCleanupRetry();
        return false;
      }
      const targetCurrentlyAllowed = this.isSwarmRawDisclosureAllowed(
        targetOwner,
        targetState.swarmId,
        targetRawLock,
        targetPrivacySeq
      );
      const effectiveState: SwarmLiveState = {
        phase: targetState.phase,
        swarmId: targetState.swarmId,
        title: targetState.title,
        machine: targetState.machine,
        session: targetState.session,
        workingCount: targetState.workingCount,
        waitingCount: targetState.waitingCount,
        totalCount: targetState.totalCount,
        doneThreads: targetState.doneThreads,
        totalThreads: targetState.totalThreads,
        lockDetails: this.lockDetails && targetCurrentlyAllowed
      };
      const spec = buildSwarmLiveViewSpec(effectiveState, swarmStrings(), targetAtMs);
      const payload = await this.buildNativePayload(spec, true, targetOwner, targetManager);
      if (seq !== this.swarmIntentSeq || !this.enabled || this.swarmIntentKind !== 'publish') {
        if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
          await this.stopPublishedSwarmFailClosed();
        } else {
          this.ensureSwarmCleanupRetry();
        }
        return false;
      }
      if (!this.swarmActive) {
        try {
          await liveViewManager.startLiveView(payload);
        } catch (err) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500006) {
            this.discoveredSwarmView = true;
          }
          if (seq !== this.swarmIntentSeq || !this.enabled || this.swarmIntentKind !== 'publish') {
            if (this.discoveredSwarmView || (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized())) {
              await this.stopPublishedSwarmFailClosed();
            }
            return false;
          }
          if (code === 1003500006) await liveViewManager.updateLiveView(payload);
          else throw err as Error;
        }
      } else {
        try {
          await liveViewManager.updateLiveView(payload);
        } catch (err) {
          if (seq !== this.swarmIntentSeq || !this.enabled || this.swarmIntentKind !== 'publish') {
            if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
              await this.stopPublishedSwarmFailClosed();
            }
            return false;
          }
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500009 || code === 1003500010) {
            await liveViewManager.startLiveView(payload);
          } else {
            throw err as Error;
          }
        }
      }
      const commitRawAllowed = this.isSwarmRawDisclosureAllowed(
        targetOwner,
        targetState.swarmId,
        targetRawLock,
        targetPrivacySeq
      );
      this.swarmActive = true;
      this.swarmState = effectiveState;
      this.nativeSwarmMayDisclose = effectiveState.lockDetails;
      this.discoveredSwarmView = false;
      this.publishedSwarmOwner = targetOwner;
      this.publishedSwarmManager = targetManager;
      this.publishedSwarmRawLockDetails = commitRawAllowed;
      this.swarmCleanupPending = false;
      this.cancelSwarmCleanupRetryTimer();
      this.swarmCleanupRetryAttempt = 0;
      if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
        await this.stopPublishedSwarmFailClosed();
        if (seq === this.swarmIntentSeq) this.swarmIntentKind = 'none';
        return false;
      }
      if (seq !== this.swarmIntentSeq) return false;
      this.swarmIntentKind = 'none';
      this.swarmStatusCode = '';
      return true;
    } catch (err) {
      if (seq === this.swarmIntentSeq) {
        this.swarmIntentKind = 'none';
        if (this.discoveredSwarmView || (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized())) {
          await this.stopPublishedSwarmFailClosed();
        }
        if (seq === this.swarmIntentSeq) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          if (code === 1003500004 || code === 1003500005) this.swarmStatusCode = 'live_view_entitlement_required';
          else this.swarmStatusCode = 'live_view_unavailable';
        }
        this.ensureSwarmCleanupRetry();
      } else if (this.discoveredSwarmView) {
        await this.stopPublishedSwarmFailClosed();
      }
      return false;
    }
  }

  async stopSwarm(hubId: string = ''): Promise<void> {
    if (!hubId) {
      this.swarmIntentKind = 'stop_all';
      this.swarmIntentHub = '';
      const seq = ++this.swarmIntentSeq;
      return this.enqueueSwarmVoid((): Promise<void> => this.runSwarmStop(seq, ''));
    }
    if (this.swarmIntentKind === 'stop_all') {
      return this.enqueueSwarmVoid((): Promise<void> => this.runSwarmStop(-1, hubId));
    }
    if (this.swarmIntentKind === 'publish' && this.swarmIntentOwner !== hubId) {
      return this.enqueueSwarmVoid((): Promise<void> => this.runSwarmStop(-1, hubId));
    }
    this.swarmIntentKind = 'stop_hub';
    this.swarmIntentHub = hubId;
    const seq = ++this.swarmIntentSeq;
    return this.enqueueSwarmVoid((): Promise<void> => this.runSwarmStop(seq, hubId));
  }

  private async runSwarmStop(seq: number, hubId: string): Promise<void> {
    if (!hubId) {
      if (!this.swarmActive && !this.discoveredSwarmView) {
        this.clearSwarmPublished();
        if (this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
        return;
      }
      try {
        const spec = buildSwarmLiveViewSpec(emptySwarmLiveState(this.lockDetails), swarmStrings(), Date.now());
        const payload = await this.buildNativePayload(spec, false, '', '');
        await liveViewManager.stopLiveView(payload);
        this.clearSwarmPublished();
        if (this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
      } catch (err) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (code === 1003500009 || code === 1003500010) {
          this.clearSwarmPublished();
          if (this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
        } else {
          this.swarmCleanupPending = true;
          this.publishedSwarmRawLockDetails = false;
          this.swarmStatusCode = 'live_view_unavailable';
          this.scheduleSwarmCleanupRetry();
          if (this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
        }
      }
      return;
    }
    // A discovered native view has unknown ownership and must not be forgotten when a hub-scoped stop runs.
    if (this.discoveredSwarmView) {
      if (seq >= 0 && this.swarmIntentSeq === seq) {
        this.swarmIntentKind = 'none';
      }
      await this.stopPublishedSwarmFailClosed();
      return;
    }
    const ownsPublished = this.swarmActive && (!this.publishedSwarmOwner || this.publishedSwarmOwner === hubId);
    if (ownsPublished) {
      try {
        const spec = buildSwarmLiveViewSpec(emptySwarmLiveState(this.lockDetails), swarmStrings(), Date.now());
        const payload = await this.buildNativePayload(spec, false, '', '');
        await liveViewManager.stopLiveView(payload);
        this.clearSwarmPublished();
        if (seq >= 0 && this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
      } catch (err) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (code === 1003500009 || code === 1003500010) {
          this.clearSwarmPublished();
          if (seq >= 0 && this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
        } else {
          this.swarmCleanupPending = true;
          this.publishedSwarmRawLockDetails = false;
          this.swarmStatusCode = 'live_view_unavailable';
          this.scheduleSwarmCleanupRetry();
          if (seq >= 0 && this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
        }
      }
      return;
    }
    if (seq >= 0 && this.swarmIntentSeq === seq) this.swarmIntentKind = 'none';
    if (!this.swarmActive) {
      this.clearSwarmPublished();
    } else if (this.isSwarmSurfaceExposed() && this.isSwarmDisclosureUnauthorized()) {
      await this.reconcilePublishedSwarmRedaction();
    } else {
      this.ensureSwarmCleanupRetry();
    }
  }

  /** Called when Hub pushes a `{"type":"fleet","fleet":{...}}` WebSocket event. */
  async receiveFleetEvent(model: ClientModel, data: Record<string, Object>, nowMs: number = Date.now()): Promise<void> {
    this.ownerProfile = model.profile.id;
    this.ownerManager = model.profile.manager;
    this.rawHubFleet = data;
    const state = decodeFleetState(data, this.lockDetails);
    const owner = JSON.stringify([this.ownerProfile, this.ownerManager]);
    if (state.locked) this.redactedFleetOwners.add(owner);
    else this.redactedFleetOwners.delete(owner);
    this.currentState = state;
    await this.applyState(state, nowMs);
  }

  /** Local fallback derivation from catalog sessions (used in Demo mode or before Hub sends `fleet`). */
  async syncFromModel(model: ClientModel, nowMs: number = Date.now()): Promise<void> {
    const profileId = model.profile.id;
    const profileManager = model.profile.manager;
    this.ownerProfile = profileId;
    this.ownerManager = profileManager;
    this.rawHubFleet = undefined;
    const rows = model.directoryReady && model.directorySessions.length ? model.directorySessions : model.sessions;
    const liveRows = rows.filter((row: ResourceRow) =>
      row.kind === 'session' && !Wire.bool(row.data(), 'archived') && !Wire.bool(row.data(), 'assistant'));
    const summaries: FleetSessionSummary[] = liveRows.map((row: ResourceRow) => summarizeSession(model, row));
    const state = deriveFleetFromSessions(summaries, this.lockDetails && this.fleetSourceAllowsDetails(), model.assistantReplyWorking());
    this.currentState = state;
    // Register Swarm intent synchronously before awaiting Fleet so concurrent teardown cancels it deterministically.
    const swarmInputs: SwarmSessionLiveInput[] = [];
    for (let i = 0; i < liveRows.length; i++) {
      const parsed = extractSwarmInputFromRow(liveRows[i]);
      if (parsed) swarmInputs.push(parsed);
    }
    const swarmDerived = deriveSwarmLiveStateFromSessions(swarmInputs, this.fleetSourceAllowsDetails());
    const swarmTask: Promise<void> = swarmDerived.phase !== 'none'
      ? this.startOrUpdateSwarm(swarmDerived, nowMs, profileId, profileManager).then((): void => {})
      : (this.swarmActive || this.discoveredSwarmView || this.swarmCleanupPending || this.swarmIntentKind === 'publish')
        ? this.stopSwarm(profileId)
        : Promise.resolve();
    await Promise.all([this.applyState(state, nowMs), swarmTask]);
  }

  /** Matches iOS `LiveActivityController.showSample`: triggers a live preview directly on the device/emulator. */
  async publishSample(phase: string, nowMs: number = Date.now()): Promise<boolean> {
    if (!this.enabled && phase !== 'none') return false;
    this.statusCode = '';
    const sample = sampleFleetState(phase, this.lockDetails, nowMs);
    this.currentState = sample;
    if (phase === 'none') {
      await this.stopFleetOnly();
      return true;
    }
    return this.pushSpec(buildFleetLiveViewSpec(sample, fleetStrings(), nowMs), sample, !this.active, nowMs);
  }

  /** Matches iOS `LiveActivityController.endAll()` / Forget Hub cleanup. */
  async stopNow(hubId: string = ''): Promise<void> {
    await Promise.all([this.stopMeeting(hubId), this.stopSwarm(hubId), this.stopFleetOnly(hubId)]);
  }

  private async stopFleetOnly(hubId: string = ''): Promise<void> {
    if (hubId && this.ownerProfile && this.ownerProfile !== hubId) return;
    this.cancelEndTimer();
    this.cancelBackgroundGraceTimer();
    this.epoch++;
    if (!this.active) {
      this.shownState = undefined;
      return;
    }
    const spec = buildFleetLiveViewSpec(emptyFleetState(this.lockDetails), fleetStrings(), Date.now());
    this.active = false;
    this.shownState = undefined;
    try {
      const payload = await this.buildNativePayload(spec, false);
      await liveViewManager.stopLiveView(payload);
    } catch (_) {
      // Already dismissed or not running on system side.
    }
  }

  private cancelEndTimer(): void {
    if (this.endTimer !== -1) {
      clearTimeout(this.endTimer);
      this.endTimer = -1;
    }
  }

  private async applyState(state: FleetLiveState, nowMs: number, force: boolean = false): Promise<void> {
    if (!this.enabled) {
      if (this.active) await this.stopFleetOnly();
      return;
    }
    const step = decideFleetStep(state, this.active, this.foreground);
    if (step === 'endSoon') {
      if (shouldClearFleetNow(this.shownState, state)) {
        const clearedSpec = buildFleetLiveViewSpec(state, fleetStrings(), nowMs);
        await this.pushSpec(clearedSpec, state, false, nowMs);
      }
      if (this.endTimer === -1) {
        const capturedEpoch = this.epoch;
        this.endTimer = setTimeout(() => {
          this.endTimer = -1;
          if (capturedEpoch === this.epoch) this.stopFleetOnly().catch(() => {});
        }, FLEET_END_DELAY_MS);
      }
      return;
    }
    this.cancelEndTimer();
    if (step === 'nothing') return;
    if (step === 'update' && !force && !isFleetWorthUpdating(this.shownState, this.lastUpdatedMs, state, nowMs)) return;
    const spec = buildFleetLiveViewSpec(state, fleetStrings(), nowMs);
    await this.pushSpec(spec, state, step === 'start', nowMs);
  }

  private async pushSpec(spec: FleetLiveViewSpec, state: FleetLiveState, isStart: boolean, nowMs: number): Promise<boolean> {
    const capturedEpoch = this.epoch;
    const publishSeq = ++this.fleetPublishSeq;
    try {
      const systemOn = await this.refreshSystemState();
      if (!systemOn) {
        this.statusCode = 'live_view_system_disabled';
        return false;
      }
      const payload = await this.buildNativePayload(spec, true);
      if (capturedEpoch !== this.epoch || publishSeq !== this.fleetPublishSeq) return false;
      if (isStart) {
        try {
          await liveViewManager.startLiveView(payload);
        } catch (err) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          // 1003500006: LiveView already exists — update in place.
          if (code === 1003500006) await liveViewManager.updateLiveView(payload);
          else throw err as Error;
        }
      } else {
        try {
          await liveViewManager.updateLiveView(payload);
        } catch (err) {
          const code = Wire.number(Wire.record(err as Object), 'code', 0);
          // 1003500009 / 1003500010: missing or ended on system side — recreate if foregrounded.
          if ((code === 1003500009 || code === 1003500010) && this.foreground) {
            await liveViewManager.startLiveView(payload);
          } else {
            throw err as Error;
          }
        }
      }
      if (capturedEpoch !== this.epoch || publishSeq !== this.fleetPublishSeq) return false;
      this.active = true;
      this.shownState = state;
      this.lastUpdatedMs = nowMs;
      this.statusCode = '';
      return true;
    } catch (err) {
      const code = Wire.number(Wire.record(err as Object), 'code', 0);
      if (code === 1003500004 || code === 1003500005) this.statusCode = 'live_view_entitlement_required';
      else this.statusCode = 'live_view_unavailable';
      return false;
    }
  }

  private async buildClickAction(
    spec: FleetLiveViewSpec,
    ownerProfileOverride?: string,
    ownerManagerOverride?: string
  ): Promise<WantAgent | undefined> {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      const profile = ownerProfileOverride !== undefined
        ? ownerProfileOverride
        : spec.id === MEETING_LIVE_VIEW_ID
          ? (this.publishedMeetingOwner || this.ownerProfile)
          : spec.id === SWARM_LIVE_VIEW_ID
            ? (this.publishedSwarmOwner || this.ownerProfile)
            : this.ownerProfile;
      const manager = ownerManagerOverride !== undefined
        ? ownerManagerOverride
        : spec.id === MEETING_LIVE_VIEW_ID
          ? (this.publishedMeetingManager || (profile === this.ownerProfile ? this.ownerManager : ''))
          : spec.id === SWARM_LIVE_VIEW_ID
            ? (this.publishedSwarmManager || (profile === this.ownerProfile ? this.ownerManager : ''))
            : this.ownerManager;
      const meetingId = spec.customAbilityParams ? (spec.customAbilityParams['meetingId'] || '') : '';
      const keys: string[] = ['profile', 'manager', 'machine', 'session'];
      const vals: string[] = [profile, manager, spec.targetMachine, spec.targetSession];
      keys.push('dest');
      vals.push(spec.targetDest || (spec.targetMachine && spec.targetSession ? 'session' : 'agents'));
      if (meetingId) {
        keys.push('meetingId');
        vals.push(meetingId);
      }
      const params = Wire.payload(keys, vals);
      const uri = buildCardUri('liveview', params);
      if (!uri) return undefined;
      params['personaCardUri'] = uri;
      return await wantAgent.getWantAgent({
        wants: [{ bundleName: info.name, abilityName: 'EntryAbility', action: LIVE_VIEW_ACTION, parameters: params }],
        actionType: wantAgent.OperationType.START_ABILITY,
        requestCode: spec.id,
        actionFlags: [wantAgent.WantAgentFlags.UPDATE_PRESENT_FLAG]
      });
    } catch (_) {
      return undefined;
    }
  }

  private buildNativePayloadSync(
    spec: FleetLiveViewSpec,
    alive: boolean,
    click: WantAgent | undefined
  ): liveViewManager.LiveView {
    const seq = ++this.sequence;

    const primary: liveViewManager.PrimaryData = {
      title: spec.title,
      content: spec.content.map((seg): liveViewManager.RichText => ({ text: seg.text })),
      keepTime: alive ? spec.keepTimeSec : 0,
      clickAction: click
    };

    if (spec.extensionText) {
      primary.extensionData = {
        type: liveViewManager.ExtensionType.EXTENSION_TYPE_CAPSULE_TEXT,
        text: spec.extensionText
      };
    }

    const supportsCustomLayout = this.customCardEnabled &&
      liveViewManager.LayoutType.LAYOUT_TYPE_CUSTOM === 100 &&
      !!spec.customAbilityName &&
      !!spec.customAbilityParams &&
      Object.keys(spec.customAbilityParams).length > 0;

    if (supportsCustomLayout && spec.customAbilityName && spec.customAbilityParams) {
      const customLayout: liveViewManager.CustomLayout = {
        layoutType: liveViewManager.LayoutType.LAYOUT_TYPE_CUSTOM,
        abilityName: spec.customAbilityName,
        abilityParameters: spec.customAbilityParams
      };
      primary.layoutData = customLayout;
    } else if (spec.layoutKind === 'progress') {
      const progressLayout: liveViewManager.ProgressLayout = {
        layoutType: liveViewManager.LayoutType.LAYOUT_TYPE_PROGRESS,
        progress: spec.progressPercent,
        color: spec.progressColor,
        lineType: liveViewManager.LineType.LINE_TYPE_NORMAL_SOLID_LINE,
        indicatorType: liveViewManager.IndicatorType.INDICATOR_TYPE_UNDISPLAYED
      };
      primary.layoutData = progressLayout;
    } else if (spec.layoutKind === 'pickup' && spec.pickupTitle && spec.pickupContent) {
      const pickupLayout: liveViewManager.PickupLayout = {
        layoutType: liveViewManager.LayoutType.LAYOUT_TYPE_PICKUP,
        title: spec.pickupTitle,
        content: spec.pickupContent,
        underlineColor: spec.capsuleBackgroundColor,
        descPic: LIVE_VIEW_ICON
      };
      primary.layoutData = pickupLayout;
    }

    let capsule: liveViewManager.TextCapsule | liveViewManager.TimerCapsule | liveViewManager.ProgressCapsule;
    if (spec.capsuleKind === 'timer') {
      const timerCapsule: liveViewManager.TimerCapsule = {
        type: liveViewManager.CapsuleType.CAPSULE_TYPE_TIMER,
        status: alive ? 1 : -1,
        icon: LIVE_VIEW_ICON,
        backgroundColor: spec.capsuleBackgroundColor,
        content: spec.capsuleTitle,
        time: spec.timerElapsedMs,
        isCountdown: spec.timerCountdown === true,
        isPaused: spec.timerPaused
      };
      capsule = timerCapsule;
    } else if (spec.capsuleKind === 'progress') {
      const progressCapsule: liveViewManager.ProgressCapsule = {
        type: liveViewManager.CapsuleType.CAPSULE_TYPE_PROGRESS,
        status: alive ? 1 : -1,
        icon: LIVE_VIEW_ICON,
        backgroundColor: spec.capsuleBackgroundColor,
        progress: spec.progressPercent,
        max: 100,
        indeterminate: !(spec.progressPercent > 0),
        content: spec.capsuleTitle
      };
      capsule = progressCapsule;
    } else {
      const textCapsule: liveViewManager.TextCapsule = {
        type: liveViewManager.CapsuleType.CAPSULE_TYPE_TEXT,
        status: alive ? 1 : -1,
        icon: LIVE_VIEW_ICON,
        backgroundColor: spec.capsuleBackgroundColor,
        title: spec.capsuleTitle,
        content: spec.capsuleContent
      };
      capsule = textCapsule;
    }

    const view: liveViewManager.LiveView = {
      id: spec.id || FLEET_LIVE_VIEW_ID,
      event: spec.event,
      sequence: seq,
      isMute: spec.isMute,
      lifeCycleMode: liveViewManager.LifeCycleMode.AUTO_STOP_WHEN_APP_TERMINATE,
      liveViewData: {
        primary: primary,
        capsule: capsule
      }
    };
    if (spec.capsuleKind === 'timer' || spec.pickupContent === '${placeholder.timer}') {
      view.timer = {
        time: spec.timerElapsedMs,
        isCountdown: spec.timerCountdown === true,
        isPaused: spec.timerPaused
      };
    }
    return view;
  }

  private async buildNativePayload(
    spec: FleetLiveViewSpec,
    alive: boolean,
    ownerProfileOverride?: string,
    ownerManagerOverride?: string
  ): Promise<liveViewManager.LiveView> {
    const click = alive ? await this.buildClickAction(spec, ownerProfileOverride, ownerManagerOverride) : undefined;
    return this.buildNativePayloadSync(spec, alive, click);
  }
}

export const nativeLiveView: NativeLiveView = new NativeLiveView();
