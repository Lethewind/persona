/**
 * Fleet Live View state & HarmonyOS LiveViewKit projection matching iOS FleetState
 * (apple/Shared/FleetState.swift) and LiveActivityController (docs/apple/live-activity.md).
 * Pure TypeScript so every state transition, privacy masking rule, and payload mapping
 * is verified in host unit tests.
 */
import { conflictingCardUris, parseCardUri, validCardId } from './CardRoutes.ts';
export { buildCardUri } from './CardRoutes.ts';
import { countdownMs, elapsedSinceMs } from './WidgetSnapshot.ts';
import { requiresLockRedaction } from './LockScreenLiveFormState.ts';
export { MeetingEventFence } from './LockScreenLiveFormState.ts';

interface LivePrivacy {
  locked?: boolean;
  lockScreenRedacted?: boolean;
  redacted?: boolean;
}

export function allowLiveDetails(state: LivePrivacy): boolean {
  return state.locked !== true && state.lockScreenRedacted !== true && state.redacted !== true;
}

export type FleetPhase = 'needsYou' | 'working' | 'done' | 'none';
export type FleetItemKind = 'permission' | 'plan' | 'question' | 'screen' | 'working' | 'unread';
export type FleetLifecycleStep = 'start' | 'update' | 'endSoon' | 'nothing';

export interface FleetItemProgress {
  done: number;
  started: number;
}

export interface FleetItem {
  id: string;
  title: string;
  place: string;
  kind: FleetItemKind;
  detail: string;
  interaction: string;
  since: number;
  background: boolean;
  progress: FleetItemProgress | undefined;
}

export interface FleetStats {
  tpm: number;
  tokens: number;
  requests: number;
}

export interface FleetLiveState extends LivePrivacy {
  phase: FleetPhase;
  needsYou: number;
  working: number;
  unread: number;
  items: FleetItem[];
  workingSince: number;
  assistant: boolean;
  details: boolean;
  stats: FleetStats | undefined;
}

export interface FleetSessionSummary {
  machine: string;
  session: string;
  title: string;
  place: string;
  state: string;
  detail: string;
  updatedAtSec: number;
  startedAtSec: number;
  muted: boolean;
  backgroundWorking: boolean;
  backgroundDetail: string;
  progressDone: number;
  progressStarted: number;
  interactionKind: string;
  interactionId: string;
}

export interface FleetStrings {
  appTitle: string;
  needsYouCount: string;
  workingCount: string;
  unreadCount: string;
  allCaughtUp: string;
  assistantReplying: string;
  backgroundTag: string;
  anonPermission: string;
  anonPlan: string;
  anonQuestion: string;
  anonScreen: string;
  anonWorking: string;
  anonUnread: string;
  capsuleNeeds: string;
  capsuleWorking: string;
  capsuleUnread: string;
  capsuleCaughtUp: string;
  moreSuffix: string;
}

export interface LiveViewRichSegment {
  text: string;
  textColor?: string;
}

export interface FleetLiveViewSpec {
  id: number;
  event: string;
  title: string;
  content: LiveViewRichSegment[];
  capsuleKind: 'text' | 'timer' | 'progress';
  capsuleTitle: string;
  capsuleContent: string;
  capsuleBackgroundColor: string;
  timerElapsedMs: number;
  timerPaused: boolean;
  extensionText: string;
  layoutKind: 'default' | 'progress' | 'pickup' | 'custom';
  progressPercent: number;
  progressColor: string;
  pickupTitle: string;
  pickupContent: string;
  targetMachine: string;
  targetSession: string;
  targetDest?: string;
  timerCountdown?: boolean;
  keepTimeSec: number;
  isMute: boolean;
  customAbilityName?: string;
  customAbilityParams?: Record<string, string>;
}

export type MeetingLivePhase = 'upcoming' | 'starting_soon' | 'live' | 'ended' | 'none';

export interface MeetingLiveState extends LivePrivacy {
  revision?: number;
  phase: MeetingLivePhase;
  meetingId: string;
  title: string;
  provider: string;
  startsAtMs: number;
  endsAtMs?: number;
  elapsedMs: number;
  autoJoinEnabled: boolean;
  participantCount: number;
  lockDetails: boolean;
}

export interface MeetingLiveStrings {
  upcomingTitle: string;
  startingSoonTitle: string;
  liveTitle: string;
  defaultTitle: string;
  capsuleUpcoming: string;
  capsuleLive: string;
  autoJoinBadge: string;
  redactedTopic: string;
}

export type SwarmLivePhase = 'active' | 'waiting' | 'done' | 'none';

export interface SwarmLiveState extends LivePrivacy {
  phase: SwarmLivePhase;
  swarmId: string;
  title: string;
  machine: string;
  session: string;
  workingCount: number;
  waitingCount: number;
  totalCount: number;
  doneThreads: number;
  totalThreads: number;
  lockDetails: boolean;
}

export interface SwarmLiveStrings {
  activeTitle: string;
  waitingTitle: string;
  doneTitle: string;
  defaultTitle: string;
  capsuleSwarm: string;
  workersSummary: string;
  threadsSummary: string;
  redactedTitle: string;
}

export interface LiveViewOpenRouteDecision {
  readonly kind: 'route' | 'notification' | 'none';
  readonly routeJson: string;
}

export interface MeetingLiveScheduleEntry extends LivePrivacy {
  readonly id: string;
  readonly title: string;
  readonly provider: string;
  readonly startMs: number | null;
  readonly endMs: number | null;
  readonly allDay: boolean;
  readonly autoJoinEnabled: boolean;
  readonly isPrivate: boolean;
}

export interface OverviewLiveMeetingSource {
  readonly id: string;
  readonly title: string;
  readonly location: string;
  readonly startMs: number | null;
  readonly endMs: number | null;
  readonly allDay: boolean;
  readonly isPrivate?: boolean;
}

export interface SwarmSessionLiveInput {
  readonly machine: string;
  readonly session: string;
  readonly swarmId: string;
  readonly title: string;
  readonly active: boolean;
  readonly workingCount: number;
  readonly waitingCount: number;
  readonly totalCount: number;
  readonly doneThreads: number;
  readonly totalThreads: number;
}

export type RecordingLivePhase = 'recording' | 'paused' | 'uploading' | 'none';

export interface RecordingLiveState extends LivePrivacy {
  phase: RecordingLivePhase;
  recordingId: string;
  topic: string;
  statusText: string;
  startedAtMs: number;
  elapsedMs: number;
  participantMode: boolean;
}

export interface RecordingLiveStrings {
  recordingTitle: string;
  pausedTitle: string;
  uploadingTitle: string;
  defaultTopic: string;
  capsuleRecording: string;
  capsulePaused: string;
  capsuleUploading: string;
}

export const FLEET_LIVE_VIEW_ID: number = 7001;
export const RECORDING_LIVE_VIEW_ID: number = 7002;
export const MEETING_LIVE_VIEW_ID: number = 7003;
export const SWARM_LIVE_VIEW_ID: number = 7004;
export const FLEET_STALE_RENEW_MS: number = 10 * 60 * 1000;
export const FLEET_END_DELAY_MS: number = 60 * 1000;
export const LIVE_VIEW_BACKGROUND_GRACE_MS: number = 15 * 1000;
export const LIVE_VIEW_CARD_ABILITY_NAME: string = 'PersonaLiveViewCardAbility';

const VALID_PHASES: string[] = ['needsYou', 'working', 'done', 'none'];
const VALID_KINDS: string[] = ['permission', 'plan', 'question', 'screen', 'working', 'unread'];

function readString(obj: Record<string, Object>, key: string, fallback: string = ''): string {
  const value = obj[key];
  return typeof value === 'string' ? value : fallback;
}

function readNumber(obj: Record<string, Object>, key: string, fallback: number = 0): number {
  const value = obj[key];
  return typeof value === 'number' && Number.isFinite(value) ? value : fallback;
}

function readBool(obj: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const value = obj[key];
  return typeof value === 'boolean' ? value : fallback;
}

function readObject(obj: Record<string, Object>, key: string): Record<string, Object> | undefined {
  const value = obj[key];
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, Object> : undefined;
}

export function emptyFleetState(details: boolean = false): FleetLiveState {
  return {
    phase: 'none',
    needsYou: 0,
    working: 0,
    unread: 0,
    items: [],
    workingSince: 0,
    assistant: false,
    details: details,
    stats: undefined
  };
}

export function isFleetItemNeedsYou(item: FleetItem): boolean {
  return item.kind !== 'working' && item.kind !== 'unread';
}

export function fleetItemProgressPercent(item: FleetItem): number {
  if (!item.progress || item.progress.started <= 0) return -1;
  const clamped = Math.max(0, Math.min(item.progress.done, item.progress.started));
  return Math.round(clamped * 100 / item.progress.started);
}

/** Lenient decoder matching Swift `FleetState.init(from:)` and Go `hub.FleetState`. */
export function decodeFleetState(raw: Record<string, Object>, lockDetails: boolean): FleetLiveState {
  const source = readObject(raw, 'fleet') || raw;
  const locked = requiresLockRedaction(raw) || requiresLockRedaction(source);
  lockDetails = lockDetails && !locked;
  const rawPhase = readString(source, 'phase', '');
  const needsYou = Math.max(0, Math.floor(readNumber(source, 'needsYou', 0)));
  const working = Math.max(0, Math.floor(readNumber(source, 'working', 0)));
  const unread = Math.max(0, Math.floor(readNumber(source, 'unread', 0)));
  let phase: FleetPhase = VALID_PHASES.includes(rawPhase) ? rawPhase as FleetPhase : 'none';
  if (phase === 'none') {
    if (needsYou > 0) phase = 'needsYou';
    else if (working > 0) phase = 'working';
    else if (unread > 0) phase = 'done';
  }
  const rawItems = Array.isArray(source['items']) ? source['items'] as Object[] : [];
  const items: FleetItem[] = [];
  for (const entry of rawItems) {
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
    const item = entry as Record<string, Object>;
    const id = readString(item, 'id');
    if (!id) continue;
    const rawKind = readString(item, 'kind', 'screen');
    const kind: FleetItemKind = VALID_KINDS.includes(rawKind) ? rawKind as FleetItemKind : 'screen';
    const progressRaw = readObject(item, 'progress');
    const progress: FleetItemProgress | undefined = progressRaw && readNumber(progressRaw, 'started', 0) > 0
      ? { done: Math.max(0, Math.floor(readNumber(progressRaw, 'done', 0))), started: Math.floor(readNumber(progressRaw, 'started', 0)) }
      : undefined;
    items.push({
      id: id,
      title: readString(item, 'title'),
      place: readString(item, 'place'),
      kind: kind,
      detail: readString(item, 'detail'),
      interaction: lockDetails ? readString(item, 'interaction') : '',
      since: Math.max(0, readNumber(item, 'since', 0)),
      background: readBool(item, 'background', false),
      progress: progress
    });
  }
  const statsRaw = readObject(source, 'stats');
  const stats: FleetStats | undefined = statsRaw ? {
    tpm: Math.max(0, Math.floor(readNumber(statsRaw, 'tpm', 0))),
    tokens: Math.max(0, Math.floor(readNumber(statsRaw, 'tokens', 0))),
    requests: Math.max(0, Math.floor(readNumber(statsRaw, 'requests', 0)))
  } : undefined;
  return {
    phase: phase,
    needsYou: needsYou,
    working: working,
    unread: unread,
    items: items.slice(0, 3),
    workingSince: Math.max(0, readNumber(source, 'workingSince', 0)),
    assistant: readBool(source, 'assistant', false),
    locked: locked,
    details: lockDetails,
    stats: stats
  };
}

/**
 * Local fallback derivation matching `hub/liveactivity.go buildFleet`:
 * excludes muted / idle / offline sessions, prioritizes Needs You (oldest first),
 * then Working (longest-running first), then Unread (newest first).
 */
export function deriveFleetFromSessions(sessions: FleetSessionSummary[], lockDetails: boolean, assistantReplying: boolean = false): FleetLiveState {
  const needs: FleetItem[] = [];
  const working: FleetItem[] = [];
  const unread: FleetItem[] = [];
  let earliestWorkingSince = 0;

  for (const s of sessions) {
    if (!s.machine || !s.session) continue;
    const isNeeds = s.state === 'needs_you';
    if (s.muted && !isNeeds) continue;
    const id = s.machine + '/' + s.session;
    if (isNeeds) {
      const kind: FleetItemKind = s.interactionKind === 'permission' || s.interactionKind === 'plan' || s.interactionKind === 'question'
        ? s.interactionKind as FleetItemKind : 'screen';
      needs.push({
        id: id,
        title: s.title,
        place: s.place,
        kind: kind,
        detail: s.detail,
        interaction: lockDetails ? s.interactionId : '',
        since: s.updatedAtSec,
        background: false,
        progress: undefined
      });
    } else if (s.state === 'working') {
      const since = s.startedAtSec > 0 ? s.startedAtSec : s.updatedAtSec;
      if (since > 0 && (earliestWorkingSince === 0 || since < earliestWorkingSince)) earliestWorkingSince = since;
      const progress: FleetItemProgress | undefined = s.backgroundWorking && s.progressStarted > 0
        ? { done: Math.min(Math.max(0, s.progressDone), s.progressStarted), started: s.progressStarted }
        : undefined;
      working.push({
        id: id,
        title: s.title,
        place: s.place,
        kind: 'working',
        detail: s.backgroundWorking ? s.backgroundDetail : s.detail,
        interaction: '',
        since: since,
        background: s.backgroundWorking,
        progress: progress
      });
    } else if (s.state === 'unread') {
      unread.push({
        id: id,
        title: s.title,
        place: s.place,
        kind: 'unread',
        detail: s.detail,
        interaction: '',
        since: s.updatedAtSec,
        background: false,
        progress: undefined
      });
    }
  }

  needs.sort((a, b) => (a.since || 0) - (b.since || 0));
  working.sort((a, b) => (a.since || 0) - (b.since || 0));
  unread.sort((a, b) => (b.since || 0) - (a.since || 0));

  const items = needs.concat(working, unread).slice(0, 3);
  const phase: FleetPhase = needs.length > 0 ? 'needsYou' : working.length > 0 ? 'working' : unread.length > 0 ? 'done' : 'none';
  return {
    phase: phase,
    needsYou: needs.length,
    working: working.length,
    unread: unread.length,
    items: items,
    workingSince: working.length > 0 ? earliestWorkingSince : 0,
    assistant: assistantReplying,
    details: lockDetails,
    stats: undefined
  };
}

export function fleetShowsNothing(state: FleetLiveState): boolean {
  return state.phase === 'none' && !state.assistant;
}

/** Matches Swift `LiveActivityController.step(_:running:active:)`. */
export function decideFleetStep(state: FleetLiveState, running: boolean, foreground: boolean): FleetLifecycleStep {
  if (fleetShowsNothing(state)) return running ? 'endSoon' : 'nothing';
  if (running) return 'update';
  return foreground && state.phase !== 'none' && state.phase !== 'done' ? 'start' : 'nothing';
}

/** Matches Swift `LiveActivityController.clearsNow(_:to:)` (#8636): last Needs You clears immediately. */
export function shouldClearFleetNow(shown: FleetLiveState | undefined, next: FleetLiveState): boolean {
  if (!shown || !fleetShowsNothing(next)) return false;
  return shown.needsYou > 0 || shown.items.some(isFleetItemNeedsYou);
}

export function fleetFingerprint(state: FleetLiveState): string {
  return JSON.stringify({
    phase: state.phase,
    needsYou: state.needsYou,
    working: state.working,
    unread: state.unread,
    workingSince: Math.floor(state.workingSince),
    assistant: state.assistant,
    details: state.details,
    items: state.items.map((item) => ({
      id: item.id,
      title: state.details ? item.title : '',
      place: state.details ? item.place : '',
      kind: item.kind,
      detail: state.details ? item.detail : '',
      bg: item.background,
      p: item.progress ? `${item.progress.done}/${item.progress.started}` : ''
    }))
  });
}

/** Matches Swift `LiveActivityController.worthUpdating`: skips redundant redraws until stale renew window. */
export function isFleetWorthUpdating(
  shown: FleetLiveState | undefined,
  lastUpdatedMs: number,
  next: FleetLiveState,
  nowMs: number
): boolean {
  if (!shown) return true;
  if (fleetFingerprint(shown) !== fleetFingerprint(next)) return true;
  return nowMs - lastUpdatedMs >= FLEET_STALE_RENEW_MS;
}

export function fleetHiddenCount(state: FleetLiveState, showing: number = 2): number {
  const total = state.needsYou + state.working + state.unread;
  return Math.max(0, total - Math.min(showing, state.items.length));
}

export function parseFleetTarget(item: FleetItem | undefined): { machine: string; session: string } {
  if (!item || !item.id) return { machine: '', session: '' };
  const slash = item.id.indexOf('/');
  if (slash <= 0 || slash >= item.id.length - 1) return { machine: '', session: '' };
  return { machine: item.id.slice(0, slash), session: item.id.slice(slash + 1) };
}

function formatCount(template: string, count: number): string {
  return template.replace('{count}', String(count));
}

function anonymousLine(item: FleetItem, strings: FleetStrings): string {
  if (item.kind === 'permission') return strings.anonPermission;
  if (item.kind === 'plan') return strings.anonPlan;
  if (item.kind === 'question') return strings.anonQuestion;
  if (item.kind === 'screen') return strings.anonScreen;
  if (item.kind === 'working') return strings.anonWorking;
  return strings.anonUnread;
}

function detailedLine(item: FleetItem, strings: FleetStrings): string {
  const prefix = item.title || item.place || strings.appTitle;
  const tail = item.background && item.detail ? strings.backgroundTag + ' · ' + item.detail : item.detail;
  return tail ? prefix + ' · ' + tail : prefix;
}

/**
 * Projects `FleetLiveState` into a HarmonyOS LiveViewKit card + status bar capsule specification.
 * Colors follow Persona semantic tokens (`StatusPalette` / `Colors`):
 * - needsYou: #FFD93A3A (urgent red, high contrast white ink)
 * - working:  #FFB35400 (working amber)
 * - done:     #FF1D7A4C (unread green)
 * - none:     #FF0071E3 (Persona blue)
 */
export function buildFleetLiveViewSpec(state: FleetLiveState, strings: FleetStrings, nowMs: number = Date.now()): FleetLiveViewSpec {
  const details = state.details && allowLiveDetails(state);
  const totalActive = state.needsYou + state.working + state.unread;
  const first = state.items[0];
  const second = state.items[1];
  const hidden = fleetHiddenCount(state, 2);

  let title = strings.allCaughtUp;
  let capsuleBg = '#FF0071E3';
  let capsuleTitle = strings.capsuleCaughtUp;
  let capsuleContent = strings.appTitle;
  let extensionText = '';

  if (state.phase === 'needsYou') {
    title = formatCount(strings.needsYouCount, state.needsYou);
    capsuleBg = '#FFD93A3A';
    // Compact left capsule fits cleanly beside HarmonyOS pill cutouts (Mate 90 Pro / Mate X7).
    capsuleTitle = state.working > 0 ? '!' + String(state.needsYou) : String(state.needsYou);
    capsuleContent = state.working > 0 ? formatCount(strings.capsuleWorking, state.working) : formatCount(strings.capsuleNeeds, state.needsYou);
    extensionText = String(state.needsYou);
  } else if (state.phase === 'working') {
    title = formatCount(strings.workingCount, state.working);
    capsuleBg = '#FFB35400';
    capsuleTitle = String(state.working);
    capsuleContent = state.unread > 0 ? formatCount(strings.capsuleUnread, state.unread) : formatCount(strings.capsuleWorking, state.working);
    extensionText = String(state.working);
  } else if (state.phase === 'done') {
    title = formatCount(strings.unreadCount, state.unread);
    capsuleBg = '#FF1D7A4C';
    capsuleTitle = String(state.unread);
    capsuleContent = formatCount(strings.capsuleUnread, state.unread);
    extensionText = String(state.unread);
  } else if (state.assistant) {
    title = strings.assistantReplying;
    capsuleBg = '#FF5B4FD6';
    capsuleTitle = strings.appTitle;
    capsuleContent = strings.assistantReplying;
  }

  const summaryParts: string[] = [];
  if (state.needsYou > 0) summaryParts.push(formatCount(strings.needsYouCount, state.needsYou));
  if (state.working > 0) summaryParts.push(formatCount(strings.workingCount, state.working));
  if (state.unread > 0) summaryParts.push(formatCount(strings.unreadCount, state.unread));

  const content: LiveViewRichSegment[] = [];
  if (first) {
    const primaryLine = details ? detailedLine(first, strings) : anonymousLine(first, strings);
    const lines: string[] = [primaryLine.slice(0, 120)];
    if (details && second) {
      const extra = hidden > 0 ? ' ' + strings.moreSuffix.replace('{count}', String(hidden)) : '';
      lines.push((detailedLine(second, strings) + extra).slice(0, 120));
    } else if (hidden > 0) {
      lines[0] = (lines[0] + ' ' + strings.moreSuffix.replace('{count}', String(hidden))).slice(0, 120);
    }
    content.push({ text: lines.join('\n') });
  } else if (summaryParts.length > 0) {
    content.push({ text: summaryParts.join(' · ').slice(0, 120) });
  } else {
    content.push({ text: (state.assistant ? strings.assistantReplying : strings.allCaughtUp).slice(0, 120) });
  }

  const progressPct = first ? fleetItemProgressPercent(first) : -1;
  const elapsedMs = elapsedSinceMs(state.workingSince * 1000, nowMs);

  let capsuleKind: 'text' | 'timer' | 'progress' = 'text';
  let layoutKind: 'default' | 'progress' | 'pickup' = 'default';
  let pickupTitle = '';
  let pickupContent = '';

  if (progressPct >= 0 && state.phase === 'working') {
    capsuleKind = 'progress';
    layoutKind = 'progress';
  } else if (state.phase === 'working' && state.workingSince > 0) {
    capsuleKind = 'timer';
    layoutKind = 'pickup';
    pickupTitle = details && first?.title ? first.title.slice(0, 64) : strings.workingCount.replace('{count}', String(state.working));
    pickupContent = '${placeholder.timer}';
  } else if (state.phase === 'needsYou' && first) {
    layoutKind = 'pickup';
    pickupTitle = details && first.title ? first.title.slice(0, 64) : title;
    pickupContent = (details && first.detail ? first.detail : anonymousLine(first, strings)).slice(0, 96);
  }

  // Deep-link directly when there is a single active agent OR a single urgent Needs-You agent
  // waiting for approval; when multiple agents need attention, return to the full triage list.
  const canDirectTarget = totalActive === 1 || (state.phase === 'needsYou' && state.needsYou === 1);
  const singleTarget = canDirectTarget && first ? parseFleetTarget(first) : { machine: '', session: '' };

  const customParams = buildCustomLiveViewParams(state, title, content[0]?.text || '', strings);

  return {
    id: FLEET_LIVE_VIEW_ID,
    event: layoutKind === 'progress' ? 'PROGRESS' : 'TIMER',
    title: title.slice(0, 120),
    content: content,
    capsuleKind: capsuleKind,
    capsuleTitle: capsuleTitle.slice(0, 32),
    capsuleContent: capsuleContent.slice(0, 48),
    capsuleBackgroundColor: capsuleBg,
    timerElapsedMs: elapsedMs,
    timerPaused: state.phase !== 'working',
    extensionText: extensionText,
    layoutKind: layoutKind,
    progressPercent: progressPct >= 0 ? progressPct : 0,
    progressColor: capsuleBg,
    pickupTitle: pickupTitle,
    pickupContent: pickupContent,
    targetMachine: singleTarget.machine,
    targetSession: singleTarget.session,
    keepTimeSec: state.phase === 'none' ? 0 : 15,
    isMute: state.phase !== 'needsYou',
    customAbilityName: state.phase === 'none' ? undefined : LIVE_VIEW_CARD_ABILITY_NAME,
    customAbilityParams: state.phase === 'none' ? undefined : customParams
  };
}

/** Builds bounded (<= 50 pairs) string parameters for API 26 `LiveViewCardExtensionAbility.onRender`. */
export function buildCustomLiveViewParams(
  state: FleetLiveState,
  title: string,
  subtitle: string,
  strings: FleetStrings
): Record<string, string> {
  const details = state.details && allowLiveDetails(state);
  const params: Record<string, string> = {
    mode: 'fleet',
    phase: state.phase,
    title: title.slice(0, 120),
    subtitle: subtitle.slice(0, 160),
    needsYou: String(state.needsYou),
    working: String(state.working),
    unread: String(state.unread),
    details: details ? '1' : '0'
  };
  const visibleItems = state.items.slice(0, 3);
  for (let i = 0; i < visibleItems.length; i++) {
    const item = visibleItems[i];
    const line = details ? detailedLine(item, strings) : anonymousLine(item, strings);
    params['item' + String(i)] = line.slice(0, 120);
    params['itemKind' + String(i)] = item.kind;
  }
  return params;
}

export function emptyRecordingLiveState(): RecordingLiveState {
  return {
    phase: 'none',
    recordingId: '',
    topic: '',
    statusText: '',
    startedAtMs: 0,
    elapsedMs: 0,
    participantMode: false
  };
}

export function buildRecordingLiveViewSpec(
  state: RecordingLiveState,
  strings: RecordingLiveStrings,
  nowMs: number = Date.now()
): FleetLiveViewSpec {
  const details = allowLiveDetails(state);
  const topic = (details ? (state.topic || '').trim() : '') || strings.defaultTopic;
  const elapsedMs = state.phase === 'recording' && state.startedAtMs > 0
    ? elapsedSinceMs(state.startedAtMs, nowMs) : nonNegativeInt(state.elapsedMs);

  let title = strings.recordingTitle;
  let capsuleBg = '#FFD93A3A';
  let capsuleTitle = strings.capsuleRecording;
  let capsuleContent = topic;
  if (state.phase === 'paused') {
    title = strings.pausedTitle;
    capsuleBg = '#FFB35400';
    capsuleTitle = strings.capsulePaused;
  } else if (state.phase === 'uploading') {
    title = strings.uploadingTitle;
    capsuleBg = '#FF0071E3';
    capsuleTitle = strings.capsuleUploading;
  }

  const statusLine = details ? (state.statusText || '').trim() : '';
  const body = statusLine ? (topic + ' · ' + statusLine).slice(0, 120) : topic.slice(0, 120);
  const customParams: Record<string, string> = {
    mode: 'recording',
    phase: state.phase,
    title: title.slice(0, 120),
    topic: topic.slice(0, 120),
    status: (statusLine || title).slice(0, 120),
    recordingId: details ? sanitizeLiveViewRouteId(state.recordingId, 64) : '',
    startedAtEpochMs: String(nonNegativeInt(state.startedAtMs)),
    participant: state.participantMode ? '1' : '0'
  };

  return {
    id: RECORDING_LIVE_VIEW_ID,
    event: 'TIMER',
    title: title.slice(0, 120),
    content: [{ text: body }],
    capsuleKind: 'timer',
    capsuleTitle: capsuleTitle.slice(0, 32),
    capsuleContent: capsuleContent.slice(0, 48),
    capsuleBackgroundColor: capsuleBg,
    timerElapsedMs: elapsedMs,
    timerPaused: state.phase !== 'recording',
    extensionText: capsuleTitle.slice(0, 16),
    layoutKind: 'pickup',
    progressPercent: 0,
    progressColor: capsuleBg,
    pickupTitle: topic.slice(0, 64),
    pickupContent: '${placeholder.timer}',
    targetMachine: '',
    targetSession: '',
    targetDest: 'recording',
    keepTimeSec: state.phase === 'none' ? 0 : 15,
    isMute: true,
    customAbilityName: state.phase === 'none' ? undefined : LIVE_VIEW_CARD_ABILITY_NAME,
    customAbilityParams: state.phase === 'none' ? undefined : customParams
  };
}

/** Built-in sample states matching iOS `LiveActivityController.showSample` for Settings preview & emulator verification. */
export function sampleFleetState(phase: string, lockDetails: boolean, nowMs: number = Date.now()): FleetLiveState {
  const nowSec = Math.floor(nowMs / 1000);
  const ask: FleetItem = {
    id: 'demo-mac/demo-agent-review',
    title: 'Review release checks',
    place: 'Mac Studio · ReleaseDesk',
    kind: 'permission',
    detail: 'Bash: hvigorw assembleHap',
    interaction: lockDetails ? 'demo-plan-review' : '',
    since: nowSec - 90,
    background: false,
    progress: undefined
  };
  const work: FleetItem = {
    id: 'demo-mac/demo-agent-changelog',
    title: 'Prepare the changelog',
    place: 'Mac Studio · ReleaseDesk',
    kind: 'working',
    detail: 'Generating release summary',
    interaction: '',
    since: nowSec - 420,
    background: false,
    progress: undefined
  };
  const bgAudit: FleetItem = {
    id: 'demo-mac/demo-agent-audit',
    title: 'Harmony UI parity sweep',
    place: 'Mac Studio · persona',
    kind: 'working',
    detail: 'parity-audit · Verify · 18/24',
    interaction: '',
    since: nowSec - 610,
    background: true,
    progress: { done: 18, started: 24 }
  };
  const unreadItem: FleetItem = {
    id: 'demo-mac/demo-agent-notes',
    title: 'Organize project notes',
    place: 'Mac Studio · Notes',
    kind: 'unread',
    detail: 'All unit tests passed',
    interaction: '',
    since: nowSec - 45,
    background: false,
    progress: undefined
  };
  if (phase === 'working') {
    return { phase: 'working', needsYou: 0, working: 2, unread: 1, items: [work, unreadItem], workingSince: nowSec - 420, assistant: false, details: lockDetails, stats: undefined };
  }
  if (phase === 'background') {
    return { phase: 'working', needsYou: 0, working: 2, unread: 1, items: [bgAudit, work], workingSince: nowSec - 610, assistant: false, details: lockDetails, stats: undefined };
  }
  if (phase === 'done') {
    return { phase: 'done', needsYou: 0, working: 0, unread: 1, items: [unreadItem], workingSince: 0, assistant: false, details: lockDetails, stats: undefined };
  }
  if (phase === 'none') {
    return emptyFleetState(lockDetails);
  }
  return { phase: 'needsYou', needsYou: 1, working: 2, unread: 1, items: [ask, work, unreadItem], workingSince: nowSec - 420, assistant: false, details: lockDetails, stats: undefined };
}

const LIVE_VIEW_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\b(?:(?:sk|pk)[-_]|(?:ghp|gho|ghs|glpat|xoxb|xoxp|AKIA|AIza)[-_]?)[A-Za-z0-9_-]{8,}/,
  /\bbearer\s+[A-Za-z0-9._\-]{8,}/i,
  /(?:^|[^A-Za-z0-9])(?:[A-Za-z0-9_-]*?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password|passwd|passcode|pwd|cookie))["']?\s*[:=]\s*\S+/i,
  /[a-z][a-z0-9+.-]*:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /\bbypasspermissions\b/i,
  /\bssh(?::\/\/|\s+-[a-zA-Z]|\s+[^\s]+@)/i,
  /\bid_(?:rsa|ed25519|ecdsa|dsa)\b/i,
  /\bkeychain\b/i,
  /\bsecret_handoff\b|\bsecret_run\b/i,
  /---\s*a\/|\+\+\+\s*b\//,
  /\bsudo\s+|\brm\s+-rf\b/i,
  /[?&][A-Za-z0-9_-]*(?:token|key|secret|sig|signature|auth|passwd|password|passcode|pwd)=[^&\s]+/i
];

interface LiveViewSanitizedLabel {
  readonly text: string;
  readonly redacted: boolean;
}

function clipLiveViewText(text: string, maxChars: number): string {
  const chars = Array.from(text || '');
  if (chars.length <= maxChars) return text || '';
  return chars.slice(0, Math.max(1, maxChars - 1)).join('') + '…';
}

const INVISIBLE_BIDI_RE = /[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g;
const CONTROL_CHARS_RE = /[\u0000-\u001f\u007f-\u009f]/g;

function normalizeLiveViewInput(raw: string): string {
  const source = raw || '';
  const normalized = typeof source.normalize === 'function' ? source.normalize('NFKC') : source;
  return normalized
    .replace(CONTROL_CHARS_RE, ' ')
    .replace(INVISIBLE_BIDI_RE, '')
    .replace(/\s+/g, ' ')
    .trim();
}

const ROUTE_ID_FORBIDDEN_RE = /[\u0000-\u001f\u007f-\u009f\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;

function isLiveViewSensitive(raw: string): boolean {
  const spaced = normalizeLiveViewInput(raw);
  if (!spaced) return false;
  const nfkc = typeof (raw || '').normalize === 'function' ? (raw || '').normalize('NFKC') : (raw || '');
  const stripped = nfkc.replace(CONTROL_CHARS_RE, '').replace(INVISIBLE_BIDI_RE, '').trim();
  for (let i = 0; i < LIVE_VIEW_SENSITIVE_PATTERNS.length; i++) {
    const pattern = LIVE_VIEW_SENSITIVE_PATTERNS[i];
    if (pattern.test(spaced) || pattern.test(stripped)) {
      return true;
    }
  }
  return false;
}

function sanitizeLiveViewLabel(raw: string, maxChars: number): LiveViewSanitizedLabel {
  const clean = normalizeLiveViewInput(raw);
  if (!clean) return { text: '', redacted: false };
  if (isLiveViewSensitive(raw)) {
    return { text: '', redacted: true };
  }
  return { text: clipLiveViewText(clean, maxChars), redacted: false };
}

function sanitizeLiveViewRouteId(raw: string, maxLen: number = 256): string {
  const value = raw || '';
  if (!value || value.length > maxLen || !validCardId(value, 'meetingId')) return '';
  if (value !== value.trim()) return '';
  if (ROUTE_ID_FORBIDDEN_RE.test(value)) return '';
  if (isLiveViewSensitive(value)) return '';
  return value;
}

function nonNegativeInt(value: number): number {
  if (!Number.isFinite(value) || value <= 0) return 0;
  return Math.floor(value);
}

function formatLiveCount(value: number): string {
  const safe = nonNegativeInt(value);
  return safe > 999 ? '999+' : String(safe);
}

export function emptyMeetingLiveState(lockDetails: boolean = false): MeetingLiveState {
  return {
    phase: 'none',
    meetingId: '',
    title: '',
    provider: '',
    startsAtMs: 0,
    endsAtMs: 0,
    elapsedMs: 0,
    autoJoinEnabled: false,
    participantCount: 0,
    lockDetails: lockDetails
  };
}

export function buildMeetingLiveViewSpec(
  state: MeetingLiveState,
  strings: MeetingLiveStrings,
  nowMs: number = Date.now()
): FleetLiveViewSpec {
  const alive = state.phase === 'upcoming' || state.phase === 'starting_soon' || state.phase === 'live';
  const safeTitle = state.lockDetails && allowLiveDetails(state) ? sanitizeLiveViewLabel(state.title, 64) : { text: '', redacted: false };
  const safeProvider = state.lockDetails && allowLiveDetails(state) ? sanitizeLiveViewLabel(state.provider, 32) : { text: '', redacted: false };
  const topic = state.lockDetails && !safeTitle.redacted && !safeProvider.redacted && safeTitle.text
    ? safeTitle.text
    : strings.redactedTopic;
  const provider = state.lockDetails && !safeTitle.redacted && !safeProvider.redacted
    ? safeProvider.text
    : '';

  let title = strings.upcomingTitle;
  let capsuleBg = '#FF4F46E5';
  let capsuleTitle = strings.capsuleUpcoming;
  let isCountdown = true;
  let timerMs = countdownMs(state.startsAtMs, nowMs);

  if (state.phase === 'starting_soon') {
    title = strings.startingSoonTitle;
    capsuleBg = '#FFB35400';
    capsuleTitle = strings.capsuleUpcoming;
    isCountdown = true;
  } else if (state.phase === 'live') {
    title = strings.liveTitle;
    capsuleBg = '#FF1F8F54';
    capsuleTitle = strings.capsuleLive;
    isCountdown = false;
    timerMs = state.startsAtMs > 0 ? elapsedSinceMs(state.startsAtMs, nowMs) : nonNegativeInt(state.elapsedMs);
  }

  const statusParts: string[] = [];
  if (provider) statusParts.push(provider);
  if (state.autoJoinEnabled) statusParts.push(strings.autoJoinBadge);
  const statusLine = statusParts.join(' · ');
  const body = clipLiveViewText(statusLine ? (topic + ' · ' + statusLine) : topic, 120);
  const safeMeetingId = sanitizeLiveViewRouteId(state.meetingId, 256);
  const safeHeaderTitle = clipLiveViewText(title, 120);
  const safeTopic = clipLiveViewText(topic, 120);
  const safeStatus = clipLiveViewText(statusLine, 120);
  const safeCapsuleTitle = clipLiveViewText(capsuleTitle, 32);
  const customParams: Record<string, string> = {
    mode: 'meeting',
    phase: state.phase,
    title: safeHeaderTitle,
    topic: safeTopic,
    status: safeStatus,
    autoJoin: state.autoJoinEnabled ? '1' : '0',
    targetEpochMs: isCountdown ? String(nonNegativeInt(state.startsAtMs)) : '0',
    startedAtEpochMs: isCountdown ? '0' : String(nonNegativeInt(state.startsAtMs)),
    meetingId: safeMeetingId
  };

  return {
    id: MEETING_LIVE_VIEW_ID,
    event: 'TIMER',
    title: safeHeaderTitle,
    content: [{ text: body }],
    capsuleKind: 'timer',
    capsuleTitle: safeCapsuleTitle,
    capsuleContent: clipLiveViewText(topic, 48),
    capsuleBackgroundColor: capsuleBg,
    timerElapsedMs: timerMs,
    timerPaused: !alive,
    timerCountdown: isCountdown,
    extensionText: clipLiveViewText(capsuleTitle, 16),
    layoutKind: 'pickup',
    progressPercent: 0,
    progressColor: capsuleBg,
    pickupTitle: clipLiveViewText(topic, 64),
    pickupContent: '${placeholder.timer}',
    targetMachine: '',
    targetSession: '',
    targetDest: 'meetings',
    keepTimeSec: alive ? 15 : 0,
    isMute: true,
    customAbilityName: alive ? LIVE_VIEW_CARD_ABILITY_NAME : undefined,
    customAbilityParams: alive ? customParams : undefined
  };
}

export function emptySwarmLiveState(lockDetails: boolean = false): SwarmLiveState {
  return {
    phase: 'none',
    swarmId: '',
    title: '',
    machine: '',
    session: '',
    workingCount: 0,
    waitingCount: 0,
    totalCount: 0,
    doneThreads: 0,
    totalThreads: 0,
    lockDetails: lockDetails
  };
}

export function computeSwarmProgressPercent(state: SwarmLiveState): number {
  if (state.phase === 'none') return 0;
  if (state.phase === 'done') return 100;
  const totalThreads = nonNegativeInt(state.totalThreads);
  const doneThreads = Math.min(nonNegativeInt(state.doneThreads), totalThreads);
  if (totalThreads > 0) {
    return Math.max(1, Math.min(100, Math.round((doneThreads / totalThreads) * 100)));
  }
  return state.phase === 'waiting' ? 50 : 0;
}

export function buildSwarmLiveViewSpec(
  state: SwarmLiveState,
  strings: SwarmLiveStrings,
  _nowMs: number = Date.now()
): FleetLiveViewSpec {
  const alive = state.phase !== 'none';
  const working = nonNegativeInt(state.workingCount);
  const waiting = nonNegativeInt(state.waitingCount);
  const total = Math.max(nonNegativeInt(state.totalCount), working + waiting);
  const totalThreads = nonNegativeInt(state.totalThreads);
  const doneThreads = Math.min(nonNegativeInt(state.doneThreads), totalThreads);
  const progress = computeSwarmProgressPercent(state);

  const safeTitle = state.lockDetails && allowLiveDetails(state) ? sanitizeLiveViewLabel(state.title, 64) : { text: '', redacted: false };
  const displayName = state.lockDetails && !safeTitle.redacted && safeTitle.text
    ? safeTitle.text
    : strings.redactedTitle;

  let headerTitle = strings.activeTitle;
  let capsuleBg = '#FF0071E3';
  if (state.phase === 'waiting') {
    headerTitle = strings.waitingTitle;
    capsuleBg = '#FFB35400';
  } else if (state.phase === 'done') {
    headerTitle = strings.doneTitle;
    capsuleBg = '#FF1F8F54';
  }

  const workingLabel = formatLiveCount(working);
  const totalLabel = formatLiveCount(total);
  const workersLine = strings.workersSummary
    .replace(/\{working\}/g, workingLabel)
    .replace(/\{total\}/g, totalLabel);
  const threadsLine = totalThreads > 0
    ? strings.threadsSummary
        .replace(/\{done\}/g, formatLiveCount(doneThreads))
        .replace(/\{total\}/g, formatLiveCount(totalThreads))
    : '';
  const subtitle = clipLiveViewText(threadsLine ? (workersLine + ' · ' + threadsLine) : workersLine, 120);
  const body = clipLiveViewText(displayName + ' · ' + subtitle, 120);
  const safeDisplayName = clipLiveViewText(displayName, 120);
  const safeHeaderTitle = clipLiveViewText(headerTitle, 120);
  const countRatio = workingLabel + '/' + totalLabel;

  const validMachine = sanitizeLiveViewRouteId(state.machine, 256);
  const validSession = sanitizeLiveViewRouteId(state.session, 256);
  const hasValidSessionRoute = validMachine.length > 0 && validSession.length > 0;
  const machine = hasValidSessionRoute ? validMachine : '';
  const session = hasValidSessionRoute ? validSession : '';
  const targetDest = hasValidSessionRoute ? 'session' : 'agents';
  const safeSwarmId = sanitizeLiveViewRouteId(state.swarmId, 256);
  const customParams: Record<string, string> = {
    mode: 'swarm',
    phase: state.phase,
    title: safeDisplayName,
    subtitle: subtitle,
    working: workingLabel,
    total: totalLabel,
    progress: String(progress),
    swarmId: safeSwarmId
  };

  return {
    id: SWARM_LIVE_VIEW_ID,
    event: 'PROGRESS',
    title: safeHeaderTitle,
    content: [{ text: body }],
    capsuleKind: 'progress',
    capsuleTitle: clipLiveViewText(strings.capsuleSwarm, 32),
    capsuleContent: clipLiveViewText(countRatio, 48),
    capsuleBackgroundColor: capsuleBg,
    timerElapsedMs: 0,
    timerPaused: true,
    extensionText: clipLiveViewText(countRatio, 16),
    layoutKind: 'progress',
    progressPercent: progress,
    progressColor: capsuleBg,
    pickupTitle: '',
    pickupContent: '',
    targetMachine: machine,
    targetSession: session,
    targetDest: targetDest,
    keepTimeSec: alive ? 15 : 0,
    isMute: true,
    customAbilityName: alive ? LIVE_VIEW_CARD_ABILITY_NAME : undefined,
    customAbilityParams: alive ? customParams : undefined
  };
}

const DEFAULT_UNKNOWN_MEETING_DURATION_MS: number = 60 * 60 * 1000;
const MEETING_STARTING_SOON_WINDOW_MS: number = 15 * 60 * 1000;
export const MEETING_UPCOMING_WINDOW_MS: number = 60 * 60 * 1000;
export const MEETING_ROLLOVER_HORIZON_MS: number = 12 * 60 * 60 * 1000;
export const MAX_MEETING_ROLLOVER_ENTRIES: number = 16;

function extractSafeMeetingProvider(location: string): string {
  const lower = (location || '').toLowerCase();
  if (!lower) return '';
  if (lower.includes('zoom.us') || /\bzoom\b/.test(lower)) return 'Zoom';
  if (lower.includes('teams.microsoft.com') || /\bteams\b/.test(lower)) return 'Teams';
  if (lower.includes('meet.google.com')) return 'Google Meet';
  if (lower.includes('feishu.cn') || lower.includes('larksuite.com') || /\bfeishu\b/.test(lower)) return 'Feishu';
  if (lower.includes('webex.com') || /\bwebex\b/.test(lower)) return 'Webex';
  if (lower.includes('meeting.tencent.com')) return 'Tencent Meeting';
  if (lower.includes('dingtalk.com')) return 'DingTalk';
  return '';
}

export function projectOverviewMeetingsForLiveView(
  rawMeetings: readonly OverviewLiveMeetingSource[]
): MeetingLiveScheduleEntry[] {
  const projected: MeetingLiveScheduleEntry[] = [];
  for (let i = 0; i < rawMeetings.length; i++) {
    const m = rawMeetings[i];
    projected.push({
      id: m.id,
      title: m.title,
      provider: extractSafeMeetingProvider(m.location || ''),
      startMs: m.startMs,
      endMs: m.endMs,
      allDay: m.allDay,
      autoJoinEnabled: false,
      // Fail closed: withhold details unless the source explicitly marks the meeting non-private.
      isPrivate: m.isPrivate === false ? false : true
    });
  }
  return projected;
}

export function deriveMeetingLiveStateFromSchedule(
  entries: readonly MeetingLiveScheduleEntry[],
  lockDetails: boolean,
  nowMs: number = Date.now()
): MeetingLiveState {
  let livePick: MeetingLiveScheduleEntry | undefined;
  let soonPick: MeetingLiveScheduleEntry | undefined;
  let upcomingPick: MeetingLiveScheduleEntry | undefined;
  const soonWindowMs = MEETING_STARTING_SOON_WINDOW_MS;
  const upcomingWindowMs = 60 * 60 * 1000;
  // Resolve conflicting privacy metadata across all entries sharing an ID before winner selection.
  const restrictedIds = new Set<string>();
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (entry.isPrivate !== false || !allowLiveDetails(entry)) {
      restrictedIds.add(entry.id);
    }
  }

  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (entry.allDay || entry.startMs === null || !Number.isFinite(entry.startMs)) continue;
    const startMs = entry.startMs;
    if (entry.endMs !== null && entry.endMs !== undefined && (!Number.isFinite(entry.endMs) || entry.endMs <= startMs)) {
      continue;
    }
    const effectiveEndMs = entry.endMs !== null && entry.endMs !== undefined
      ? entry.endMs
      : (startMs + DEFAULT_UNKNOWN_MEETING_DURATION_MS);
    if (startMs <= nowMs && effectiveEndMs > nowMs) {
      if (!livePick || startMs > (livePick.startMs as number)) {
        livePick = entry;
      }
      continue;
    }
    const delta = startMs - nowMs;
    if (delta > 0 && delta <= soonWindowMs) {
      if (!soonPick || startMs < (soonPick.startMs as number)) {
        soonPick = entry;
      }
    } else if (delta > soonWindowMs && delta <= upcomingWindowMs) {
      if (!upcomingPick || startMs < (upcomingPick.startMs as number)) {
        upcomingPick = entry;
      }
    }
  }

  if (livePick) {
    const startMs = Math.floor(livePick.startMs as number);
    const liveEffectiveEndMs = livePick.endMs !== null && livePick.endMs !== undefined
      ? livePick.endMs
      : (startMs + DEFAULT_UNKNOWN_MEETING_DURATION_MS);
    return {
      phase: 'live',
      meetingId: livePick.id,
      title: livePick.title,
      provider: livePick.provider,
      startsAtMs: startMs,
      endsAtMs: Math.floor(liveEffectiveEndMs),
      elapsedMs: elapsedSinceMs(startMs, nowMs),
      autoJoinEnabled: livePick.autoJoinEnabled,
      participantCount: 0,
      lockDetails: lockDetails && livePick.isPrivate === false && !restrictedIds.has(livePick.id)
    };
  }
  const nextPick = soonPick || upcomingPick;
  if (nextPick) {
    const startMs = Math.floor(nextPick.startMs as number);
    const nextEffectiveEndMs = nextPick.endMs !== null && nextPick.endMs !== undefined
      ? nextPick.endMs
      : (startMs + DEFAULT_UNKNOWN_MEETING_DURATION_MS);
    return {
      phase: soonPick ? 'starting_soon' : 'upcoming',
      meetingId: nextPick.id,
      title: nextPick.title,
      provider: nextPick.provider,
      startsAtMs: startMs,
      endsAtMs: Math.floor(nextEffectiveEndMs),
      elapsedMs: 0,
      autoJoinEnabled: nextPick.autoJoinEnabled,
      participantCount: 0,
      lockDetails: lockDetails && nextPick.isPrivate === false && !restrictedIds.has(nextPick.id)
    };
  }
  return emptyMeetingLiveState(lockDetails);
}

/**
 * Re-evaluates a meeting's phase and elapsed timer at `effectiveNow` so delayed publications
 * never emit expired meetings as live or leave upcoming meetings stuck at a zero countdown.
 */
export function reconcileMeetingStateAtTime(
  state: MeetingLiveState,
  effectiveNow: number,
  queueDelayMs: number = 0
): MeetingLiveState {
  if (state.phase === 'none' || state.phase === 'ended') {
    return state;
  }
  const endMs = state.endsAtMs;
  if (typeof endMs === 'number' && Number.isFinite(endMs) && endMs > 0 && effectiveNow >= Math.floor(endMs)) {
    return {
      phase: 'ended',
      meetingId: state.meetingId,
      title: state.title,
      provider: state.provider,
      startsAtMs: state.startsAtMs,
      endsAtMs: Math.floor(endMs),
      elapsedMs: 0,
      autoJoinEnabled: state.autoJoinEnabled,
      participantCount: state.participantCount,
      lockDetails: false
    };
  }
  if ((state.phase === 'upcoming' || state.phase === 'starting_soon') && state.startsAtMs > 0) {
    if (effectiveNow >= state.startsAtMs) {
      return {
        phase: 'live',
        meetingId: state.meetingId,
        title: state.title,
        provider: state.provider,
        startsAtMs: state.startsAtMs,
        endsAtMs: state.endsAtMs,
        elapsedMs: elapsedSinceMs(state.startsAtMs, effectiveNow),
        autoJoinEnabled: state.autoJoinEnabled,
        participantCount: state.participantCount,
        lockDetails: state.lockDetails && allowLiveDetails(state)
      };
    }
    if (state.phase === 'upcoming' && state.startsAtMs - effectiveNow <= MEETING_STARTING_SOON_WINDOW_MS) {
      return {
        phase: 'starting_soon',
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
    }
    return state;
  }
  if (state.phase === 'live') {
    const nextElapsedMs = state.startsAtMs > 0 ? elapsedSinceMs(state.startsAtMs, effectiveNow)
      : nonNegativeInt(state.elapsedMs) + nonNegativeInt(queueDelayMs);
    return {
      phase: state.phase,
      meetingId: state.meetingId,
      title: state.title,
      provider: state.provider,
      startsAtMs: state.startsAtMs,
      endsAtMs: state.endsAtMs,
      elapsedMs: nextElapsedMs,
      autoJoinEnabled: state.autoJoinEnabled,
      participantCount: state.participantCount,
      lockDetails: state.lockDetails && allowLiveDetails(state)
    };
  }
  return state;
}

export const MAX_MEETING_TIMER_DELAY_MS: number = 2_000_000_000;

export function sameMeetingOccurrence(a: MeetingLiveState, b: MeetingLiveState): boolean {
  return a.meetingId === b.meetingId && a.startsAtMs === b.startsAtMs;
}

export function normalizeMeetingRolloverSchedule(
  entries: readonly MeetingLiveScheduleEntry[],
  nowMs: number = Date.now(),
  isEnded?: (id: string, start: number) => boolean
): MeetingLiveScheduleEntry[] {
  const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now();
  const maxStartMs = safeNow + MEETING_ROLLOVER_HORIZON_MS;
  // Pre-scan ALL entries for duplicate-ID privacy conflicts BEFORE filtering or capping (P2-R19-01).
  const restrictedIds = new Set<string>();
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (entry.isPrivate !== false || !allowLiveDetails(entry)) {
      restrictedIds.add(entry.id);
    }
  }
  const eligible: MeetingLiveScheduleEntry[] = [];
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (entry.allDay || entry.startMs === null || !Number.isFinite(entry.startMs)) continue;
    const startMs = Math.floor(entry.startMs);
    if (startMs <= 0 || startMs > maxStartMs || isEnded?.(entry.id, startMs)) continue;
    if (entry.endMs !== null && entry.endMs !== undefined && (!Number.isFinite(entry.endMs) || Math.floor(entry.endMs) <= startMs)) {
      continue;
    }
    const effectiveEndMs = entry.endMs !== null && entry.endMs !== undefined
      ? Math.floor(entry.endMs)
      : (startMs + DEFAULT_UNKNOWN_MEETING_DURATION_MS);
    if (effectiveEndMs <= safeNow) continue;
    eligible.push({
      id: entry.id,
      title: entry.title,
      provider: entry.provider,
      startMs: startMs,
      endMs: effectiveEndMs,
      allDay: false,
      autoJoinEnabled: entry.autoJoinEnabled === true,
      isPrivate: (entry.isPrivate === false && !restrictedIds.has(entry.id)) ? false : true
    });
  }
  // Relevance-aware retention (Astra P2-01): always preserve the current winner first,
  // then future meetings (starting > safeNow) for preemption/next rollover, then other active fallbacks.
  const currentWinner = deriveMeetingLiveStateFromSchedule(eligible, true, safeNow);
  const sortEntries = (a: MeetingLiveScheduleEntry, b: MeetingLiveScheduleEntry): number => {
    const aStart = a.startMs as number;
    const bStart = b.startMs as number;
    if (aStart !== bStart) return aStart - bStart;
    const aEnd = a.endMs as number;
    const bEnd = b.endMs as number;
    if (aEnd !== bEnd) return aEnd - bEnd;
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  };
  const retained: MeetingLiveScheduleEntry[] = [];
  const used = new Set<number>();
  if (currentWinner.phase !== 'none' && currentWinner.phase !== 'ended') {
    for (let i = 0; i < eligible.length; i++) {
      const e = eligible[i];
      if (e.id === currentWinner.meetingId && (e.startMs as number) === currentWinner.startsAtMs) {
        retained.push(e);
        used.add(i);
        break;
      }
    }
  }
  const futureIdx: number[] = [];
  const activeFallbackIdx: number[] = [];
  for (let i = 0; i < eligible.length; i++) {
    if (used.has(i)) continue;
    if ((eligible[i].startMs as number) > safeNow) futureIdx.push(i);
    else activeFallbackIdx.push(i);
  }
  futureIdx.sort((i: number, j: number): number => sortEntries(eligible[i], eligible[j]));
  // Keep latest-ending/latest-starting overlapping active fallbacks first for resume after preemption.
  activeFallbackIdx.sort((i: number, j: number): number => {
    const aEnd = eligible[i].endMs as number;
    const bEnd = eligible[j].endMs as number;
    if (aEnd !== bEnd) return bEnd - aEnd;
    return (eligible[j].startMs as number) - (eligible[i].startMs as number);
  });
  for (let k = 0; k < futureIdx.length && retained.length < MAX_MEETING_ROLLOVER_ENTRIES; k++) {
    retained.push(eligible[futureIdx[k]]);
  }
  for (let k = 0; k < activeFallbackIdx.length && retained.length < MAX_MEETING_ROLLOVER_ENTRIES; k++) {
    retained.push(eligible[activeFallbackIdx[k]]);
  }
  retained.sort(sortEntries);
  return retained;
}

/**
 * Computes milliseconds until the next meeting phase boundary (`starting_soon`, `live`, or `ended`),
 * returning `-1` when no timer is needed or `0` when a boundary has already been reached.
 */
export function nextMeetingTransitionDelayMs(
  state: MeetingLiveState,
  nowMs: number,
  skipReachedStartBoundaries: boolean = false
): number {
  if (state.phase === 'none' || state.phase === 'ended') {
    return -1;
  }
  const endMs = typeof state.endsAtMs === 'number' && Number.isFinite(state.endsAtMs) && state.endsAtMs > 0
    ? Math.floor(state.endsAtMs)
    : 0;
  const startMs = Number.isFinite(state.startsAtMs) && state.startsAtMs > 0
    ? state.startsAtMs
    : 0;
  let targetMs = 0;
  const consider = (candidate: number): void => {
    if (candidate <= 0 || !Number.isFinite(candidate)) return;
    if (targetMs === 0 || candidate < targetMs) targetMs = candidate;
  };
  if (state.phase === 'upcoming' && startMs > 0) {
    const soonAt = startMs - MEETING_STARTING_SOON_WINDOW_MS;
    if (!skipReachedStartBoundaries || soonAt > nowMs) consider(soonAt);
    if (!skipReachedStartBoundaries || startMs > nowMs) consider(startMs);
  } else if (state.phase === 'starting_soon' && startMs > 0) {
    if (!skipReachedStartBoundaries || startMs > nowMs) consider(startMs);
  }
  if (endMs > 0) consider(endMs);
  if (targetMs <= 0) return -1;
  if (targetMs <= nowMs) return 0;
  return Math.min(MAX_MEETING_TIMER_DELAY_MS, Math.max(1, Math.ceil(targetMs - nowMs)));
}

/**
 * Computes milliseconds until the next meeting phase change OR multi-meeting rollover/preemption
 * across `schedule`. Returns `-1` when no future transition exists, or `0` when already due.
 */
export function nextMeetingScheduleTransitionDelayMs(
  state: MeetingLiveState,
  schedule: readonly MeetingLiveScheduleEntry[],
  nowMs: number,
  skipReachedStartBoundaries: boolean = false
): number {
  const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now();
  if (state.phase === 'none' || state.phase === 'ended') {
    let wakeTargetMs = 0;
    for (let i = 0; i < schedule.length; i++) {
      const entry = schedule[i];
      if (entry.allDay || entry.startMs === null || !Number.isFinite(entry.startMs)) continue;
      const startMs = Math.floor(entry.startMs);
      if (entry.endMs !== null && entry.endMs !== undefined && (!Number.isFinite(entry.endMs) || Math.floor(entry.endMs) <= startMs)) {
        continue;
      }
      const effectiveEndMs = entry.endMs !== null && entry.endMs !== undefined
        ? Math.floor(entry.endMs)
        : (startMs + DEFAULT_UNKNOWN_MEETING_DURATION_MS);
      if (effectiveEndMs <= safeNow) continue;
      const enterWindowMs = startMs - MEETING_UPCOMING_WINDOW_MS;
      const candidate = enterWindowMs <= safeNow ? safeNow : enterWindowMs;
      if (wakeTargetMs === 0 || candidate < wakeTargetMs) {
        wakeTargetMs = candidate;
      }
    }
    if (wakeTargetMs <= 0) return -1;
    if (wakeTargetMs <= safeNow) return 0;
    return Math.min(MAX_MEETING_TIMER_DELAY_MS, Math.max(1, Math.ceil(wakeTargetMs - safeNow)));
  }

  let bestDelay = nextMeetingTransitionDelayMs(state, safeNow, skipReachedStartBoundaries);
  const considerPreempt = (candidateMs: number): void => {
    if (!Number.isFinite(candidateMs) || candidateMs <= safeNow) return;
    const delay = Math.min(MAX_MEETING_TIMER_DELAY_MS, Math.max(1, Math.ceil(candidateMs - safeNow)));
    if (bestDelay < 0 || delay < bestDelay) {
      bestDelay = delay;
    }
  };
  for (let i = 0; i < schedule.length; i++) {
    const entry = schedule[i];
    if (entry.allDay || entry.startMs === null || !Number.isFinite(entry.startMs)) continue;
    const startMs = Math.floor(entry.startMs);
    if (entry.endMs !== null && entry.endMs !== undefined && (!Number.isFinite(entry.endMs) || Math.floor(entry.endMs) <= startMs)) {
      continue;
    }
    const effectiveEndMs = entry.endMs !== null && entry.endMs !== undefined
      ? Math.floor(entry.endMs)
      : (startMs + DEFAULT_UNKNOWN_MEETING_DURATION_MS);
    if (effectiveEndMs <= safeNow || startMs <= safeNow) continue;
    if (entry.id === state.meetingId && startMs === state.startsAtMs) continue;
    // An overlapping later-starting meeting preempts the active live meeting at its start time.
    if (state.phase === 'live' && startMs > state.startsAtMs) {
      considerPreempt(startMs);
    } else if ((state.phase === 'upcoming' || state.phase === 'starting_soon') && startMs < state.startsAtMs) {
      considerPreempt(startMs);
    }
  }
  return bestDelay;
}

export function deriveSwarmLiveStateFromSessions(
  sessions: readonly SwarmSessionLiveInput[],
  lockDetails: boolean
): SwarmLiveState {
  const activeList: SwarmSessionLiveInput[] = [];
  let workingSum = 0;
  let waitingSum = 0;
  let totalSum = 0;
  let doneThreadsSum = 0;
  let totalThreadsSum = 0;

  for (let i = 0; i < sessions.length; i++) {
    const s = sessions[i];
    const w = nonNegativeInt(s.workingCount);
    const wait = nonNegativeInt(s.waitingCount);
    if (!s.active && w === 0 && wait === 0) continue;
    activeList.push(s);
    workingSum += w;
    waitingSum += wait;
    totalSum += Math.max(nonNegativeInt(s.totalCount), w + wait);
    doneThreadsSum += nonNegativeInt(s.doneThreads);
    totalThreadsSum += nonNegativeInt(s.totalThreads);
  }

  if (activeList.length === 0) {
    return emptySwarmLiveState(lockDetails);
  }

  const primary = activeList.find((s: SwarmSessionLiveInput): boolean => nonNegativeInt(s.workingCount) > 0) || activeList[0];
  const single = activeList.length === 1;
  return {
    phase: workingSum > 0 ? 'active' : 'waiting',
    swarmId: primary.swarmId,
    title: primary.title,
    machine: single ? primary.machine : '',
    session: single ? primary.session : '',
    workingCount: workingSum,
    waitingCount: waitingSum,
    totalCount: Math.max(totalSum, workingSum + waitingSum),
    doneThreads: Math.min(doneThreadsSum, totalThreadsSum),
    totalThreads: totalThreadsSum,
    lockDetails: lockDetails
  };
}

export function parseLiveViewOpenRoute(
  params: Record<string, Object> | undefined | null,
  wantUri: string = ''
): LiveViewOpenRouteDecision {
  if (!params || typeof params !== 'object' || Array.isArray(params) || conflictingCardUris(wantUri, params)) {
    return { kind: 'none', routeJson: '' };
  }
  const rejected: LiveViewOpenRouteDecision = { kind: 'none', routeJson: '' };
  const uri = params['personaCardUri'] ?? params['uri'] ?? params['deep_link'] ?? params['personaXiaoYiUri'] ?? (wantUri || undefined);
  if (uri !== undefined) {
    if (typeof uri !== 'string' || (params['uri'] !== undefined && uri !== params['uri']) ||
      (params['deep_link'] !== undefined && uri !== params['deep_link'])) return rejected;
    if (params['personaWidgetDest'] !== undefined || params['autoStart'] !== undefined || params['todoId'] !== undefined) return rejected;
    const route = parseCardUri(uri, 'liveview');
    if (!route || (params['dest'] !== undefined && route.dest !== params['dest']) ||
      (params['profile'] !== undefined && route.profile !== params['profile']) ||
      (params['manager'] !== undefined && route.manager !== params['manager']) ||
      (params['meetingId'] !== undefined && route.meetingId !== params['meetingId']) ||
      (params['machine'] !== undefined && route.machine !== params['machine']) ||
      (params['session'] !== undefined && route.session !== params['session'])) return rejected;
    return { kind: 'route', routeJson: JSON.stringify(route) };
  }
  for (const key of ['dest', 'profile', 'manager', 'machine', 'session', 'meetingId']) {
    if (!validCardId(params[key], key)) return rejected;
  }
  const dest = readString(params, 'dest');
  const profile = readString(params, 'profile');
  const manager = readString(params, 'manager');
  const machine = readString(params, 'machine');
  const session = readString(params, 'session');
  const meetingId = readString(params, 'meetingId');
  if (manager && !profile) return rejected;
  if (dest && dest !== 'session' && (machine || session)) return rejected;
  if (dest !== 'meetings' && meetingId) return rejected;
  if (dest === 'recording') return { kind: 'route', routeJson: JSON.stringify({ dest, profile, manager }) };
  if (dest === 'meetings') {
    const safeMeetingId = meetingId ? sanitizeLiveViewRouteId(meetingId, 256) : '';
    return {
      kind: 'route',
      routeJson: JSON.stringify({ dest: 'meetings', profile, manager, meetingId: safeMeetingId })
    };
  }
  if (dest === 'agents') {
    return {
      kind: 'route',
      routeJson: JSON.stringify({ dest: 'agents', profile, manager })
    };
  }
  if ((dest === '' || dest === 'session') && profile && machine && session) {
    return { kind: 'notification', routeJson: '' };
  }
  return { kind: 'none', routeJson: '' };
}
