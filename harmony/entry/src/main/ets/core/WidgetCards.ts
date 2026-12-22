/**
 * Pure-TS multi-card FormKit desktop widget projections, privacy sanitization,
 * and interactive widget event / pending-toggle queue state machine.
 * Strictly strips tokens, secrets, passwords, SSH keys, cookies, and credentialed URLs.
 */

import { countdownMs, elapsedSinceMs } from './WidgetSnapshot.ts';
import { TokenFormat } from './TokenFormat.ts';

export const WIDGET_CARDS_VERSION: number = 1;
export const WIDGET_MAX_TODOS: number = 6;
export const WIDGET_TODO_TITLE_MAX_LEN: number = 72;
export const WIDGET_NAME_MAX_LEN: number = 64;
export const WIDGET_PENDING_TOGGLES_LIMIT: number = 32;
export const WIDGET_PENDING_TOGGLE_TTL_MS: number = 24 * 60 * 60 * 1000;
export const FORM_ERR_NOT_EXIST_ID: number = 16501001;
export const FORM_ERR_OPERATION_NOT_SELF: number = 16501003;

export const WIDGET_STORE_NAME: string = 'persona_widget_store';
export const WIDGET_STORE_SNAPSHOT_KEY: string = 'snapshot';
export const WIDGET_STORE_CARDS_KEY: string = 'cards_snapshot';
export const WIDGET_STORE_FORM_IDS_KEY: string = 'form_ids';
export const WIDGET_STORE_FORM_DIMS_KEY: string = 'form_dims';
export const WIDGET_STORE_FORM_NAMES_KEY: string = 'form_names';
export const WIDGET_STORE_PENDING_TOGGLES_KEY: string = 'pending_todo_toggles';
export const WIDGET_STORE_RECONCILE_FLAG_KEY: string = 'work_reconcile_needed';
export const WIDGET_STORE_LAST_BG_REFRESH_KEY: string = 'work_last_refresh_at';

export type WidgetFormName =
  | 'PersonaWidgetCard'
  | 'TodosInteractiveWidget'
  | 'AgentsPulseWidget'
  | 'UsageComputersWidget'
  | 'QuickRecordWidget';

export interface WidgetTodoItem {
  id: string;
  title: string;
  done: boolean;
  urgent: boolean;
  dueLabel: string;
  stage: string;
}

export interface WidgetTodoSource {
  id: string;
  title: string;
  done: boolean;
  urgent: boolean;
  dueDate: string;
  dueAt: string;
  stage: string;
  state: string;
}

export interface WidgetAgentSource {
  machine: string;
  session: string;
  title: string;
  state: string;
  needsYou: boolean;
  working: boolean;
  unread: boolean;
  archived: boolean;
  assistant: boolean;
}

export const WIDGET_MEETING_SOON_WINDOW_MS: number = 15 * 60 * 1000;
export const WIDGET_MEETING_UPCOMING_WINDOW_MS: number = 4 * 60 * 60 * 1000;
export const WIDGET_MEETING_ROLLOVER_HORIZON_MS: number = 12 * 60 * 60 * 1000;
export const WIDGET_UNKNOWN_MEETING_DURATION_MS: number = 60 * 60 * 1000;
export const WIDGET_MAX_UPCOMING_MEETINGS: number = 4;

export type WidgetMeetingPhase = 'none' | 'upcoming' | 'starting_soon' | 'live';

export interface WidgetMeetingPreview {
  id: string;
  title: string;
  provider: string;
  startsAtMs: number;
  endsAtMs: number;
  autoJoin: boolean;
  redacted: boolean;
}

export interface WidgetSwarmSource {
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

export interface WidgetMeetingSource {
  readonly id: string;
  readonly title: string;
  readonly provider: string;
  readonly startMs: number | null;
  readonly endMs: number | null;
  readonly allDay: boolean;
  readonly autoJoinEnabled: boolean;
  readonly isPrivate?: boolean;
}

export interface WidgetComputerSource {
  id: string;
  name: string;
  online: boolean;
}

export interface WidgetPendingTodoToggle {
  todoId: string;
  done: boolean;
  queuedAt: number;
  profileId: string;
  managerId: string;
  demoMode: boolean;
}

export interface WidgetPendingTogglePartition {
  toApply: WidgetPendingTodoToggle[];
  keepForOtherProfiles: WidgetPendingTodoToggle[];
  droppedCount: number;
}

export interface WidgetCardsSnapshot {
  version: number;
  profileId: string;
  managerId: string;
  todos: WidgetTodoItem[];
  openTodos: number;
  pendingToggleCount: number;
  needsYouCount: number;
  workingCount: number;
  idleCount: number;
  unreadCount: number;
  topAgentTitle: string;
  topAgentState: string;
  topAgentMachine: string;
  topAgentSession: string;
  todayTokens: string;
  todayTokensRaw: number;
  onlineComputers: number;
  totalComputers: number;
  topComputerName: string;
  reconcilePendingCount: number;
  updatedAt: number;
  lastBackgroundRefreshAt: number;
  demoMode: boolean;
  swarmActiveCount: number;
  swarmWorkingCount: number;
  swarmWaitingCount: number;
  swarmTotalCount: number;
  swarmProgress: number;
  swarmTitle: string;
  swarmMachine: string;
  swarmSession: string;
  nextMeetingId: string;
  nextMeetingPhase: WidgetMeetingPhase;
  nextMeetingTitle: string;
  nextMeetingProvider: string;
  nextMeetingStartsAtMs: number;
  nextMeetingEndsAtMs: number;
  nextMeetingAutoJoin: boolean;
  nextMeetingRedacted: boolean;
  upcomingMeetings?: WidgetMeetingPreview[];
}

export interface WidgetCardsBuildInput {
  profileId?: string;
  managerId?: string;
  todos?: readonly WidgetTodoSource[];
  agents?: readonly WidgetAgentSource[];
  computers?: readonly WidgetComputerSource[];
  swarms?: readonly WidgetSwarmSource[];
  meetings?: readonly WidgetMeetingSource[];
  /**
   * The Agents badge's number (`counts_view`'s `agents_needs_you`, or that badge's own local fallback). When given,
   * the widget's Needs you count is this number, so the widget and the app never say two numbers
   * (docs/design/DESIGN_SYSTEM.md, "One number").
   */
  agentsNeedsYouCount?: number;
  todayTokens?: number;
  pendingToggles?: readonly WidgetPendingTodoToggle[];
  reconcilePendingCount?: number;
  updatedAt?: number;
  lastBackgroundRefreshAt?: number;
  demoMode?: boolean;
  nowMs?: number;
}

export interface ParsedWidgetFormEvent {
  op: 'toggle_todo' | 'refresh' | 'unknown';
  todoId: string;
}

export interface TodoToggleApplyResult {
  snapshot: WidgetCardsSnapshot;
  pendingToggles: WidgetPendingTodoToggle[];
  changed: boolean;
  nextDone: boolean;
}

const SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bBearer\s+[A-Za-z0-9._\-]{8,}/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:ghp|gho|github_pat)_[A-Za-z0-9_]{8,}/i,
  /["']?(?:token|password|pwd|passcode|secret|apikey|api_key|access_token|refresh_token|client_secret|cookie)["']?\s*[:=]\s*\S+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z ]*PRIVATE KEY-----/i
];

export function extractSafeWidgetProvider(raw: string): string {
  const lower = (raw || '').toLowerCase();
  if (!lower) return '';
  if (lower.includes('zoom.us') || /\bzoom\b/.test(lower)) return 'Zoom';
  if (lower.includes('teams.microsoft.com') || /\bteams\b/.test(lower)) return 'Teams';
  if (lower.includes('meet.google.com') || lower.includes('google meet')) return 'Google Meet';
  if (lower.includes('feishu.cn') || lower.includes('larksuite.com') || /\bfeishu\b/.test(lower)) return 'Feishu';
  if (lower.includes('webex.com') || /\bwebex\b/.test(lower)) return 'Webex';
  if (lower.includes('meeting.tencent.com') || lower.includes('tencent meeting')) return 'Tencent Meeting';
  if (lower.includes('dingtalk.com') || /\bdingtalk\b/.test(lower)) return 'DingTalk';
  return '';
}

function normalizeMeetingPhase(raw: Object | string | undefined): WidgetMeetingPhase {
  if (raw === 'upcoming') return 'upcoming';
  if (raw === 'starting_soon') return 'starting_soon';
  if (raw === 'live') return 'live';
  return 'none';
}

export function formatWidgetMeetingCountdown(
  phase: WidgetMeetingPhase,
  startsAtMs: number,
  endsAtMs: number,
  nowMs: number
): string {
  if (phase === 'none' || !Number.isFinite(nowMs) || nowMs < 0) return '';
  const effectiveEndMs = endsAtMs > 0
    ? endsAtMs
    : (startsAtMs > 0 ? startsAtMs + WIDGET_UNKNOWN_MEETING_DURATION_MS : 0);
  if (effectiveEndMs <= 0 || nowMs >= effectiveEndMs) return '';
  if (startsAtMs > 0) {
    const deltaMs = countdownMs(startsAtMs, nowMs);
    if (deltaMs <= 0) return 'LIVE';
    const totalMinutes = Math.floor(deltaMs / 60_000);
    if (totalMinutes < 1) return '<1m';
    if (totalMinutes < 60) return `${totalMinutes}m`;
    const hours = Math.floor(totalMinutes / 60);
    const mins = totalMinutes % 60;
    return mins > 0 ? `${hours}h ${mins}m` : `${hours}h`;
  }
  return phase === 'live' ? 'LIVE' : '';
}

function pickWidgetMeetingFromPreviews(
  previews: readonly WidgetMeetingPreview[],
  nowMs: number
): { pick: WidgetMeetingPreview | undefined; phase: WidgetMeetingPhase; remaining: WidgetMeetingPreview[] } {
  const remaining: WidgetMeetingPreview[] = [];
  let livePick: WidgetMeetingPreview | undefined;
  let soonPick: WidgetMeetingPreview | undefined;
  let upcomingPick: WidgetMeetingPreview | undefined;
  for (let i = 0; i < previews.length; i++) {
    const item = previews[i];
    if (!item || item.startsAtMs <= 0 || item.endsAtMs <= item.startsAtMs) continue;
    if (item.endsAtMs <= nowMs) continue;
    if (item.startsAtMs - nowMs > WIDGET_MEETING_ROLLOVER_HORIZON_MS) continue;
    remaining.push(item);
    if (item.startsAtMs <= nowMs && item.endsAtMs > nowMs) {
      if (!livePick || item.startsAtMs > livePick.startsAtMs) livePick = item;
      continue;
    }
    const delta = item.startsAtMs - nowMs;
    if (delta > 0 && delta <= WIDGET_MEETING_SOON_WINDOW_MS) {
      if (!soonPick || item.startsAtMs < soonPick.startsAtMs) soonPick = item;
    } else if (delta > WIDGET_MEETING_SOON_WINDOW_MS && delta <= WIDGET_MEETING_UPCOMING_WINDOW_MS) {
      if (!upcomingPick || item.startsAtMs < upcomingPick.startsAtMs) upcomingPick = item;
    }
  }
  const pick = livePick || soonPick || upcomingPick;
  const phase: WidgetMeetingPhase = livePick ? 'live' : soonPick ? 'starting_soon' : upcomingPick ? 'upcoming' : 'none';
  return { pick: pick, phase: phase, remaining: remaining.slice(0, WIDGET_MAX_UPCOMING_MEETINGS) };
}

function cloneSnapshotWithMeeting(
  snapshot: WidgetCardsSnapshot,
  nextMeetingId: string,
  nextMeetingPhase: WidgetMeetingPhase,
  nextMeetingTitle: string,
  nextMeetingProvider: string,
  nextMeetingStartsAtMs: number,
  nextMeetingEndsAtMs: number,
  nextMeetingAutoJoin: boolean,
  nextMeetingRedacted: boolean,
  upcomingMeetings: WidgetMeetingPreview[]
): WidgetCardsSnapshot {
  return {
    version: snapshot.version,
    profileId: snapshot.profileId,
    managerId: snapshot.managerId,
    todos: snapshot.todos,
    openTodos: snapshot.openTodos,
    pendingToggleCount: snapshot.pendingToggleCount,
    needsYouCount: snapshot.needsYouCount,
    workingCount: snapshot.workingCount,
    idleCount: snapshot.idleCount,
    unreadCount: snapshot.unreadCount,
    topAgentTitle: snapshot.topAgentTitle,
    topAgentState: snapshot.topAgentState,
    topAgentMachine: snapshot.topAgentMachine,
    topAgentSession: snapshot.topAgentSession,
    todayTokens: snapshot.todayTokens,
    todayTokensRaw: snapshot.todayTokensRaw,
    onlineComputers: snapshot.onlineComputers,
    totalComputers: snapshot.totalComputers,
    topComputerName: snapshot.topComputerName,
    reconcilePendingCount: snapshot.reconcilePendingCount,
    updatedAt: snapshot.updatedAt,
    lastBackgroundRefreshAt: snapshot.lastBackgroundRefreshAt,
    demoMode: snapshot.demoMode,
    swarmActiveCount: snapshot.swarmActiveCount,
    swarmWorkingCount: snapshot.swarmWorkingCount,
    swarmWaitingCount: snapshot.swarmWaitingCount,
    swarmTotalCount: snapshot.swarmTotalCount,
    swarmProgress: snapshot.swarmProgress,
    swarmTitle: snapshot.swarmTitle,
    swarmMachine: snapshot.swarmMachine,
    swarmSession: snapshot.swarmSession,
    nextMeetingId: nextMeetingId,
    nextMeetingPhase: nextMeetingPhase,
    nextMeetingTitle: nextMeetingTitle,
    nextMeetingProvider: nextMeetingProvider,
    nextMeetingStartsAtMs: nextMeetingStartsAtMs,
    nextMeetingEndsAtMs: nextMeetingEndsAtMs,
    nextMeetingAutoJoin: nextMeetingAutoJoin,
    nextMeetingRedacted: nextMeetingRedacted,
    upcomingMeetings: upcomingMeetings
  };
}

export function reconcileWidgetMeetingAtTime(
  snapshot: WidgetCardsSnapshot,
  nowMs: number
): WidgetCardsSnapshot {
  const effectiveNow = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now();
  const previews = Array.isArray(snapshot.upcomingMeetings) ? snapshot.upcomingMeetings : [];
  if (previews.length > 0) {
    const rolled = pickWidgetMeetingFromPreviews(previews, effectiveNow);
    const sameLength = rolled.remaining.length === previews.length;
    if (rolled.pick) {
      const p = rolled.pick;
      const unchanged = snapshot.nextMeetingId === p.id &&
        snapshot.nextMeetingPhase === rolled.phase &&
        snapshot.nextMeetingTitle === (p.redacted ? '' : p.title) &&
        snapshot.nextMeetingProvider === (p.redacted ? '' : p.provider) &&
        snapshot.nextMeetingStartsAtMs === p.startsAtMs &&
        snapshot.nextMeetingEndsAtMs === p.endsAtMs &&
        snapshot.nextMeetingAutoJoin === p.autoJoin &&
        snapshot.nextMeetingRedacted === p.redacted &&
        sameLength;
      if (unchanged) return snapshot;
      return cloneSnapshotWithMeeting(
        snapshot,
        p.id,
        rolled.phase,
        p.redacted ? '' : p.title,
        p.redacted ? '' : p.provider,
        p.startsAtMs,
        p.endsAtMs,
        p.autoJoin,
        p.redacted,
        rolled.remaining
      );
    }
    if (snapshot.nextMeetingPhase === 'none' && sameLength) {
      return snapshot;
    }
    return cloneSnapshotWithMeeting(snapshot, '', 'none', '', '', 0, 0, false, false, rolled.remaining);
  }
  if (snapshot.nextMeetingPhase === 'none') return snapshot;
  const startsAtMs = snapshot.nextMeetingStartsAtMs;
  const effectiveEndMs = snapshot.nextMeetingEndsAtMs > 0
    ? snapshot.nextMeetingEndsAtMs
    : (startsAtMs > 0 ? startsAtMs + WIDGET_UNKNOWN_MEETING_DURATION_MS : 0);
  const delta = startsAtMs > 0 ? startsAtMs - effectiveNow : -1;
  const expiredOrInvalid = startsAtMs <= 0 || effectiveEndMs <= startsAtMs || effectiveNow >= effectiveEndMs;
  const outOfWindow = startsAtMs > 0 && delta > WIDGET_MEETING_UPCOMING_WINDOW_MS;
  if (expiredOrInvalid || outOfWindow) {
    return cloneSnapshotWithMeeting(snapshot, '', 'none', '', '', 0, 0, false, false, []);
  }
  let nextPhase: WidgetMeetingPhase = snapshot.nextMeetingPhase;
  if (delta <= 0) {
    nextPhase = 'live';
  } else if (delta <= WIDGET_MEETING_SOON_WINDOW_MS) {
    nextPhase = 'starting_soon';
  } else {
    nextPhase = 'upcoming';
  }
  if (nextPhase === snapshot.nextMeetingPhase && snapshot.nextMeetingEndsAtMs === effectiveEndMs) return snapshot;
  return cloneSnapshotWithMeeting(
    snapshot,
    snapshot.nextMeetingId,
    nextPhase,
    snapshot.nextMeetingTitle,
    snapshot.nextMeetingProvider,
    snapshot.nextMeetingStartsAtMs,
    effectiveEndMs,
    snapshot.nextMeetingAutoJoin,
    snapshot.nextMeetingRedacted,
    []
  );
}

export function updateWidgetCardsBackgroundMeta(
  snapshot: WidgetCardsSnapshot,
  pendingToggleCount: number,
  reconcilePendingCount: number,
  nowMs: number
): WidgetCardsSnapshot {
  const reconciled = reconcileWidgetMeetingAtTime(snapshot, nowMs);
  return {
    version: reconciled.version,
    profileId: reconciled.profileId,
    managerId: reconciled.managerId,
    todos: reconciled.todos,
    openTodos: reconciled.openTodos,
    pendingToggleCount: clampNonNegativeInt(pendingToggleCount, 0),
    needsYouCount: reconciled.needsYouCount,
    workingCount: reconciled.workingCount,
    idleCount: reconciled.idleCount,
    unreadCount: reconciled.unreadCount,
    topAgentTitle: reconciled.topAgentTitle,
    topAgentState: reconciled.topAgentState,
    topAgentMachine: reconciled.topAgentMachine,
    topAgentSession: reconciled.topAgentSession,
    todayTokens: reconciled.todayTokens,
    todayTokensRaw: reconciled.todayTokensRaw,
    onlineComputers: reconciled.onlineComputers,
    totalComputers: reconciled.totalComputers,
    topComputerName: reconciled.topComputerName,
    reconcilePendingCount: clampNonNegativeInt(reconcilePendingCount, 0),
    updatedAt: reconciled.updatedAt,
    lastBackgroundRefreshAt: clampNonNegativeInt(nowMs, reconciled.lastBackgroundRefreshAt),
    demoMode: reconciled.demoMode,
    swarmActiveCount: reconciled.swarmActiveCount,
    swarmWorkingCount: reconciled.swarmWorkingCount,
    swarmWaitingCount: reconciled.swarmWaitingCount,
    swarmTotalCount: reconciled.swarmTotalCount,
    swarmProgress: reconciled.swarmProgress,
    swarmTitle: reconciled.swarmTitle,
    swarmMachine: reconciled.swarmMachine,
    swarmSession: reconciled.swarmSession,
    nextMeetingId: reconciled.nextMeetingId,
    nextMeetingPhase: reconciled.nextMeetingPhase,
    nextMeetingTitle: reconciled.nextMeetingTitle,
    nextMeetingProvider: reconciled.nextMeetingProvider,
    nextMeetingStartsAtMs: reconciled.nextMeetingStartsAtMs,
    nextMeetingEndsAtMs: reconciled.nextMeetingEndsAtMs,
    nextMeetingAutoJoin: reconciled.nextMeetingAutoJoin,
    nextMeetingRedacted: reconciled.nextMeetingRedacted,
    upcomingMeetings: reconciled.upcomingMeetings || []
  };
}

function clampNonNegativeInt(value: Object | number | undefined, fallback: number = 0): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  return Math.max(0, Math.floor(value));
}

function stripControlChars(raw: string): string {
  let out = '';
  for (let i = 0; i < raw.length; i++) {
    const code = raw.charCodeAt(i);
    out += code < 0x20 || code === 0x7f ? ' ' : raw.charAt(i);
  }
  return out.replace(/\s+/g, ' ').trim();
}

function hasSensitiveText(value: string): boolean {
  for (let i = 0; i < SENSITIVE_PATTERNS.length; i++) {
    if (SENSITIVE_PATTERNS[i].test(value)) return true;
  }
  return false;
}

export function sanitizeWidgetLabel(raw: Object | string | undefined, maxLen: number): string {
  if (typeof raw !== 'string') return '';
  const cleaned = stripControlChars(raw);
  if (!cleaned || hasSensitiveText(cleaned)) return '';
  if (cleaned.length <= maxLen) return cleaned;
  return cleaned.slice(0, Math.max(1, maxLen - 1)).trimEnd() + '…';
}

export function sanitizeWidgetId(raw: Object | string | undefined): string {
  if (typeof raw !== 'string') return '';
  if (/[\u0000-\u001f\u007f]/.test(raw)) return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 128) return '';
  if (hasSensitiveText(trimmed)) return '';
  return trimmed;
}

export const WIDGET_FORM_LIMIT: number = 64;

export function validFormId(id: string): boolean {
  return /^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$/.test(id) && !['constructor', 'prototype', 'toString'].includes(id);
}

export function parseFormIds(raw: string): string[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const ids: string[] = [];
    for (const item of items) {
      if (typeof item === 'string' && validFormId(item) && !ids.includes(item)) {
        ids.push(item);
        if (ids.length === WIDGET_FORM_LIMIT) break;
      }
    }
    return ids;
  } catch (_) {
    return [];
  }
}

export function parseFormDims(raw: string): Record<string, string> {
  const dims: Record<string, string> = {};
  if (!raw) return dims;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return dims;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec).slice(0, WIDGET_FORM_LIMIT)) {
      if (!validFormId(key)) continue;
      const value = rec[key];
      if (value === '2*2' || value === '2*4' || value === '4*4') {
        dims[key] = value as string;
      }
    }
  } catch (_) {}
  return dims;
}

export function parseFormNames(raw: string): Record<string, WidgetFormName> {
  const names: Record<string, WidgetFormName> = {};
  if (!raw) return names;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return names;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec).slice(0, WIDGET_FORM_LIMIT)) {
      if (!validFormId(key)) continue;
      names[key] = normalizeWidgetFormName(rec[key]);
    }
  } catch (_) {}
  return names;
}

export function normalizeWidgetFormName(raw: Object | string | undefined): WidgetFormName {
  if (raw === 'TodosInteractiveWidget') return 'TodosInteractiveWidget';
  if (raw === 'AgentsPulseWidget') return 'AgentsPulseWidget';
  if (raw === 'UsageComputersWidget') return 'UsageComputersWidget';
  if (raw === 'QuickRecordWidget') return 'QuickRecordWidget';
  return 'PersonaWidgetCard';
}

function formatDayKey(nowMs: number): string {
  const dt = new Date(nowMs);
  const y = String(dt.getFullYear());
  const m = String(dt.getMonth() + 1).padStart(2, '0');
  const d = String(dt.getDate()).padStart(2, '0');
  return `${y}-${m}-${d}`;
}

function resolveDueLabel(dueDate: string, dueAt: string, todayKey: string): string {
  const raw = (dueDate || dueAt || '').trim();
  if (!raw) return '';
  const dayPart = raw.length >= 10 ? raw.slice(0, 10) : raw;
  if (dayPart === todayKey) return 'today';
  if (/^\d{4}-\d{2}-\d{2}$/.test(dayPart)) {
    return dayPart < todayKey ? 'overdue' : dayPart.slice(5);
  }
  return '';
}

function todoSortWeight(item: WidgetTodoItem): number {
  let score = 0;
  if (item.done) score += 1000;
  if (item.urgent) score -= 200;
  if (item.dueLabel === 'overdue') score -= 120;
  else if (item.dueLabel === 'today') score -= 80;
  else if (item.dueLabel) score -= 20;
  return score;
}

export function defaultWidgetCardsSnapshot(): WidgetCardsSnapshot {
  return {
    version: WIDGET_CARDS_VERSION,
    profileId: '',
    managerId: '',
    todos: [],
    openTodos: 0,
    pendingToggleCount: 0,
    needsYouCount: 0,
    workingCount: 0,
    idleCount: 0,
    unreadCount: 0,
    topAgentTitle: '',
    topAgentState: '',
    topAgentMachine: '',
    topAgentSession: '',
    todayTokens: '0',
    todayTokensRaw: 0,
    onlineComputers: 0,
    totalComputers: 0,
    topComputerName: '',
    reconcilePendingCount: 0,
    updatedAt: 0,
    lastBackgroundRefreshAt: 0,
    demoMode: false,
    swarmActiveCount: 0,
    swarmWorkingCount: 0,
    swarmWaitingCount: 0,
    swarmTotalCount: 0,
    swarmProgress: 0,
    swarmTitle: '',
    swarmMachine: '',
    swarmSession: '',
    nextMeetingId: '',
    nextMeetingPhase: 'none',
    nextMeetingTitle: '',
    nextMeetingProvider: '',
    nextMeetingStartsAtMs: 0,
    nextMeetingEndsAtMs: 0,
    nextMeetingAutoJoin: false,
    nextMeetingRedacted: false,
    upcomingMeetings: []
  };
}

/**
 * Classifies an HTTP status returned while draining a queued desktop widget todo toggle.
 * Permanent 4xx rejections are dropped; network/5xx/rate-limit errors stay queued for retry.
 */
export function classifyWidgetToggleHttpStatus(status: number): 'drop' | 'retry' {
  if (status === 400 || status === 403 || status === 404 || status === 410 || status === 422) {
    return 'drop';
  }
  return 'retry';
}

/**
 * Returns true ONLY for permanent FormKit errors (`16501001` non-existent form, `16501003` not owned
 * by this app) so transient IPC/service failures never prune active form registrations.
 */
export function isPermanentFormUpdateError(error: Object | undefined | null): boolean {
  if (!error || typeof error !== 'object') return false;
  const rec = error as Record<string, Object>;
  const rawCode = rec['code'];
  const code = typeof rawCode === 'number' ? rawCode : Number(rawCode);
  return code === FORM_ERR_NOT_EXIST_ID || code === FORM_ERR_OPERATION_NOT_SELF;
}

/**
 * Projects ClientModel collections into a privacy-safe multi-card snapshot.
 * Overlays ONLY queued local widget todo toggles scoped to the same `(profileId, managerId, demoMode)`.
 */
export function buildWidgetCardsSnapshot(input: WidgetCardsBuildInput): WidgetCardsSnapshot {
  const nowMs = typeof input.nowMs === 'number' && Number.isFinite(input.nowMs) && input.nowMs > 0
    ? input.nowMs
    : Date.now();
  const profileId = sanitizeWidgetId(input.profileId);
  const managerId = sanitizeWidgetId(input.managerId);
  const demoMode = input.demoMode === true;
  const todayKey = formatDayKey(nowMs);
  const allPendingToggles = sanitizePendingTodoToggles(input.pendingToggles || []);
  const pendingMap = new Map<string, boolean>();
  let scopedPendingCount = 0;
  for (let i = 0; i < allPendingToggles.length; i++) {
    const entry = allPendingToggles[i];
    if (entry.queuedAt > 0 && nowMs > entry.queuedAt && nowMs - entry.queuedAt > WIDGET_PENDING_TOGGLE_TTL_MS) {
      continue;
    }
    const matchesScope = entry.demoMode === demoMode &&
      entry.profileId === profileId &&
      entry.managerId === managerId;
    if (matchesScope) {
      pendingMap.set(entry.todoId, entry.done);
      scopedPendingCount++;
    }
  }

  // 1. Todos projection
  const projectedTodos: WidgetTodoItem[] = [];
  let openTodos = 0;
  const srcTodos = input.todos || [];
  for (let i = 0; i < srcTodos.length; i++) {
    const raw = srcTodos[i];
    const id = sanitizeWidgetId(raw.id);
    if (!id) continue;
    const title = sanitizeWidgetLabel(raw.title, WIDGET_TODO_TITLE_MAX_LEN);
    if (!title) continue;
    const stateLower = (raw.state || '').toLowerCase();
    const baseDone = raw.done || stateLower === 'done' || stateLower === 'completed';
    const done = pendingMap.has(id) ? (pendingMap.get(id) === true) : baseDone;
    if (!done) openTodos++;
    const dueLabel = resolveDueLabel(raw.dueDate, raw.dueAt, todayKey);
    const urgent = raw.urgent || stateLower === 'needs_you' || dueLabel === 'overdue';
    projectedTodos.push({
      id: id,
      title: title,
      done: done,
      urgent: urgent,
      dueLabel: dueLabel,
      stage: sanitizeWidgetLabel(raw.stage, 24)
    });
  }
  projectedTodos.sort((a: WidgetTodoItem, b: WidgetTodoItem) => {
    const diff = todoSortWeight(a) - todoSortWeight(b);
    return diff !== 0 ? diff : a.id.localeCompare(b.id);
  });
  const visibleTodos = projectedTodos.slice(0, WIDGET_MAX_TODOS);

  // 2. Agents pulse projection
  let needsYouCount = 0;
  let workingCount = 0;
  let idleCount = 0;
  let unreadCount = 0;
  let topNeeds: WidgetAgentSource | undefined;
  let topWorking: WidgetAgentSource | undefined;
  let topFallback: WidgetAgentSource | undefined;

  const srcAgents = input.agents || [];
  for (let i = 0; i < srcAgents.length; i++) {
    const agent = srcAgents[i];
    if (agent.archived || agent.assistant) continue;
    const st = (agent.state || '').toLowerCase();
    const isNeeds = agent.needsYou || st === 'needs_you' || st === 'blocked';
    const isWorking = !isNeeds && (agent.working || st === 'working' || st === 'running');
    const isUnread = !isNeeds && !isWorking && (agent.unread || st === 'unread' || st === 'done');
    if (isNeeds) {
      needsYouCount++;
      if (!topNeeds) topNeeds = agent;
    } else if (isWorking) {
      workingCount++;
      if (!topWorking) topWorking = agent;
    } else {
      idleCount++;
      if (isUnread) unreadCount++;
      if (!topFallback) topFallback = agent;
    }
  }
  if (input.agentsNeedsYouCount !== undefined) {
    needsYouCount = clampNonNegativeInt(input.agentsNeedsYouCount, needsYouCount);
  }
  const chosenAgent = topNeeds || topWorking || topFallback;
  const topAgentState = topNeeds
    ? 'needs_you'
    : topWorking
      ? 'working'
      : chosenAgent
        ? 'idle'
        : '';

  // 3. Usage & computers projection (NEVER fabricate tokens!)
  const rawTokens = clampNonNegativeInt(input.todayTokens, 0);
  const formattedTokens = rawTokens > 0 ? TokenFormat.count(rawTokens) : '0';

  const srcComputers = input.computers || [];
  let onlineComputers = 0;
  let topComputerName = '';
  for (let i = 0; i < srcComputers.length; i++) {
    const comp = srcComputers[i];
    if (comp.online) {
      onlineComputers++;
      if (!topComputerName) {
        topComputerName = sanitizeWidgetLabel(comp.name || comp.id, WIDGET_NAME_MAX_LEN);
      }
    }
  }

  // 4. Swarm pulse projection (uncapped active count; single-swarm deep link only)
  const srcSwarms = input.swarms || [];
  let swarmActiveCount = 0;
  let swarmWorkingSum = 0;
  let swarmWaitingSum = 0;
  let swarmTotalSum = 0;
  let swarmDoneThreads = 0;
  let swarmTotalThreads = 0;
  let primarySwarm: WidgetSwarmSource | undefined;
  for (let i = 0; i < srcSwarms.length; i++) {
    const sw = srcSwarms[i];
    const w = clampNonNegativeInt(sw.workingCount, 0);
    const wait = clampNonNegativeInt(sw.waitingCount, 0);
    if (!sw.active && w === 0 && wait === 0) continue;
    swarmActiveCount++;
    swarmWorkingSum += w;
    swarmWaitingSum += wait;
    swarmTotalSum += Math.max(clampNonNegativeInt(sw.totalCount, 0), w + wait);
    swarmDoneThreads += clampNonNegativeInt(sw.doneThreads, 0);
    swarmTotalThreads += clampNonNegativeInt(sw.totalThreads, 0);
    if (!primarySwarm || (w > 0 && clampNonNegativeInt(primarySwarm.workingCount, 0) === 0)) {
      primarySwarm = sw;
    }
  }
  const swarmTotalCount = Math.max(swarmTotalSum, swarmWorkingSum + swarmWaitingSum);
  const swarmClampedDone = Math.min(swarmDoneThreads, swarmTotalThreads);
  const swarmProgress = swarmActiveCount === 0
    ? 0
    : swarmTotalThreads > 0
      ? Math.min(100, Math.round((swarmClampedDone / swarmTotalThreads) * 100))
      : 0;
  const rawSwarmTitle = primarySwarm && typeof primarySwarm.title === 'string' ? primarySwarm.title : '';
  const swarmTitle = primarySwarm && !hasSensitiveText(rawSwarmTitle)
    ? sanitizeWidgetLabel(rawSwarmTitle, WIDGET_NAME_MAX_LEN)
    : '';
  const singleSwarmMachine = swarmActiveCount === 1 && primarySwarm ? sanitizeWidgetId(primarySwarm.machine) : '';
  const singleSwarmSession = swarmActiveCount === 1 && primarySwarm ? sanitizeWidgetId(primarySwarm.session) : '';
  const hasSingleSwarmRoute = singleSwarmMachine.length > 0 && singleSwarmSession.length > 0;

  // 5. Next meeting projection (fail-closed privacy + conflicting duplicate canonical ID restriction)
  const srcMeetings = input.meetings || [];
  const restrictedMeetingIds = new Set<string>();
  for (let i = 0; i < srcMeetings.length; i++) {
    const entry = srcMeetings[i];
    const canonicalId = sanitizeWidgetId(entry.id);
    if (!canonicalId) continue;
    if (entry.isPrivate !== false) {
      restrictedMeetingIds.add(canonicalId);
    }
  }
  const upcomingCandidates: WidgetMeetingPreview[] = [];
  for (let i = 0; i < srcMeetings.length; i++) {
    const entry = srcMeetings[i];
    if (entry.allDay || entry.startMs === null || !Number.isFinite(entry.startMs) || entry.startMs < 1) continue;
    const startMs = Math.floor(entry.startMs);
    if (entry.endMs !== null && entry.endMs !== undefined && (!Number.isFinite(entry.endMs) || Math.floor(entry.endMs) <= startMs)) {
      continue;
    }
    const effectiveEndMs = entry.endMs !== null && entry.endMs !== undefined
      ? Math.floor(entry.endMs)
      : (startMs + WIDGET_UNKNOWN_MEETING_DURATION_MS);
    if (effectiveEndMs <= nowMs) continue;
    if (startMs - nowMs > WIDGET_MEETING_ROLLOVER_HORIZON_MS) continue;
    const canonicalId = sanitizeWidgetId(entry.id);
    const isRestricted = entry.isPrivate !== false || canonicalId.length === 0 || restrictedMeetingIds.has(canonicalId);
    const rawTitle = typeof entry.title === 'string' ? entry.title : '';
    const rawProvider = typeof entry.provider === 'string' ? entry.provider : '';
    const sensitive = hasSensitiveText(rawTitle) || hasSensitiveText(rawProvider);
    let safeTitle = '';
    let safeProvider = '';
    let redacted = false;
    if (isRestricted || sensitive) {
      redacted = true;
    } else {
      safeTitle = sanitizeWidgetLabel(rawTitle, WIDGET_NAME_MAX_LEN);
      safeProvider = extractSafeWidgetProvider(rawProvider);
      if (!safeTitle) {
        redacted = true;
        safeProvider = '';
      }
    }
    upcomingCandidates.push({
      id: canonicalId,
      title: safeTitle,
      provider: safeProvider,
      startsAtMs: startMs,
      endsAtMs: effectiveEndMs,
      autoJoin: entry.autoJoinEnabled === true,
      redacted: redacted
    });
  }
  upcomingCandidates.sort((a: WidgetMeetingPreview, b: WidgetMeetingPreview): number => {
    if (a.startsAtMs !== b.startsAtMs) return a.startsAtMs - b.startsAtMs;
    if (a.endsAtMs !== b.endsAtMs) return a.endsAtMs - b.endsAtMs;
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  });
  // Select the primary active/soon/upcoming meeting across ALL eligible entries before capping stored previews.
  // Reserve the nearest future meeting so older overlapping meetings never crowd out the next transition (Astra P2-04).
  const fullPick = pickWidgetMeetingFromPreviews(upcomingCandidates, nowMs);
  const upcomingMeetings: WidgetMeetingPreview[] = [];
  if (fullPick.pick) {
    upcomingMeetings.push(fullPick.pick);
  }
  const nearestFuture = upcomingCandidates.find((cand: WidgetMeetingPreview): boolean =>
    cand !== fullPick.pick && cand.startsAtMs > nowMs
  );
  if (nearestFuture && upcomingMeetings.length < WIDGET_MAX_UPCOMING_MEETINGS) {
    upcomingMeetings.push(nearestFuture);
  }
  for (let i = 0; i < upcomingCandidates.length && upcomingMeetings.length < WIDGET_MAX_UPCOMING_MEETINGS; i++) {
    const cand = upcomingCandidates[i];
    if (cand === fullPick.pick || cand === nearestFuture) continue;
    upcomingMeetings.push(cand);
  }
  upcomingMeetings.sort((a: WidgetMeetingPreview, b: WidgetMeetingPreview): number => {
    if (a.startsAtMs !== b.startsAtMs) return a.startsAtMs - b.startsAtMs;
    if (a.endsAtMs !== b.endsAtMs) return a.endsAtMs - b.endsAtMs;
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  });
  let nextMeetingId = '';
  let nextMeetingPhase: WidgetMeetingPhase = 'none';
  let nextMeetingTitle = '';
  let nextMeetingProvider = '';
  let nextMeetingStartsAtMs = 0;
  let nextMeetingEndsAtMs = 0;
  let nextMeetingAutoJoin = false;
  let nextMeetingRedacted = false;
  if (fullPick.pick) {
    nextMeetingId = fullPick.pick.id;
    nextMeetingPhase = fullPick.phase;
    nextMeetingStartsAtMs = fullPick.pick.startsAtMs;
    nextMeetingEndsAtMs = fullPick.pick.endsAtMs;
    nextMeetingAutoJoin = fullPick.pick.autoJoin;
    nextMeetingRedacted = fullPick.pick.redacted;
    nextMeetingTitle = fullPick.pick.redacted ? '' : fullPick.pick.title;
    nextMeetingProvider = fullPick.pick.redacted ? '' : fullPick.pick.provider;
  }

  return {
    version: WIDGET_CARDS_VERSION,
    profileId: profileId,
    managerId: managerId,
    todos: visibleTodos,
    openTodos: openTodos,
    pendingToggleCount: scopedPendingCount,
    needsYouCount: needsYouCount,
    workingCount: workingCount,
    idleCount: idleCount,
    unreadCount: unreadCount,
    topAgentTitle: chosenAgent ? sanitizeWidgetLabel(chosenAgent.title, WIDGET_NAME_MAX_LEN) : '',
    topAgentState: topAgentState,
    topAgentMachine: chosenAgent ? sanitizeWidgetId(chosenAgent.machine) : '',
    topAgentSession: chosenAgent ? sanitizeWidgetId(chosenAgent.session) : '',
    todayTokens: formattedTokens,
    todayTokensRaw: rawTokens,
    onlineComputers: onlineComputers,
    totalComputers: srcComputers.length,
    topComputerName: topComputerName,
    reconcilePendingCount: clampNonNegativeInt(input.reconcilePendingCount, 0),
    updatedAt: clampNonNegativeInt(input.updatedAt, nowMs),
    lastBackgroundRefreshAt: clampNonNegativeInt(input.lastBackgroundRefreshAt, 0),
    demoMode: demoMode,
    swarmActiveCount: swarmActiveCount,
    swarmWorkingCount: swarmWorkingSum,
    swarmWaitingCount: swarmWaitingSum,
    swarmTotalCount: swarmTotalCount,
    swarmProgress: swarmProgress,
    swarmTitle: swarmTitle,
    swarmMachine: hasSingleSwarmRoute ? singleSwarmMachine : '',
    swarmSession: hasSingleSwarmRoute ? singleSwarmSession : '',
    nextMeetingId: nextMeetingId,
    nextMeetingPhase: nextMeetingPhase,
    nextMeetingTitle: nextMeetingTitle,
    nextMeetingProvider: nextMeetingProvider,
    nextMeetingStartsAtMs: nextMeetingStartsAtMs,
    nextMeetingEndsAtMs: nextMeetingEndsAtMs,
    nextMeetingAutoJoin: nextMeetingAutoJoin,
    nextMeetingRedacted: nextMeetingRedacted,
    upcomingMeetings: upcomingMeetings
  };
}

export function sanitizePendingTodoToggles(
  items: readonly WidgetPendingTodoToggle[]
): WidgetPendingTodoToggle[] {
  const byKey = new Map<string, WidgetPendingTodoToggle>();
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    const todoId = sanitizeWidgetId(item.todoId);
    if (!todoId) continue;
    const profileId = sanitizeWidgetId(item.profileId);
    const managerId = sanitizeWidgetId(item.managerId);
    const demoMode = item.demoMode === true;
    const dedupKey = `${profileId}\0${managerId}\0${demoMode ? '1' : '0'}\0${todoId}`;
    byKey.set(dedupKey, {
      todoId: todoId,
      done: item.done === true,
      queuedAt: clampNonNegativeInt(item.queuedAt, 0),
      profileId: profileId,
      managerId: managerId,
      demoMode: demoMode
    });
  }
  const out = Array.from(byKey.values());
  out.sort((a: WidgetPendingTodoToggle, b: WidgetPendingTodoToggle) => a.queuedAt - b.queuedAt);
  return out.slice(-WIDGET_PENDING_TOGGLES_LIMIT);
}

/**
 * Partitions queued desktop widget todo toggles for the active Hub/manager/demo session:
 * - Drops entries older than 24h (`WIDGET_PENDING_TOGGLE_TTL_MS`).
 * - Drops entries belonging to forgotten profiles (`!knownProfileIds.includes(profileId)`).
 * - Drops entries whose `demoMode` mismatches the active mode (demo toggles never hit a live Hub,
 *   and live toggles never mutate demo state).
 * - Selects entries matching `(activeProfileId, activeManagerId, activeDemo)` for immediate apply.
 * - Preserves valid entries belonging to other paired profiles/managers until that Hub is active.
 */
export function partitionPendingTodoToggles(
  queue: readonly WidgetPendingTodoToggle[],
  activeProfileId: string,
  activeManagerId: string,
  activeDemo: boolean,
  knownProfileIds: readonly string[],
  nowMs: number
): WidgetPendingTogglePartition {
  const clean = sanitizePendingTodoToggles(queue);
  const activeProf = sanitizeWidgetId(activeProfileId);
  const activeMgr = sanitizeWidgetId(activeManagerId);
  const knownSet = new Set<string>();
  for (let i = 0; i < knownProfileIds.length; i++) {
    const id = sanitizeWidgetId(knownProfileIds[i]);
    if (id) knownSet.add(id);
  }
  if (activeProf && !activeDemo) knownSet.add(activeProf);

  const toApply: WidgetPendingTodoToggle[] = [];
  const keepForOtherProfiles: WidgetPendingTodoToggle[] = [];
  let droppedCount = 0;

  for (let i = 0; i < clean.length; i++) {
    const entry = clean[i];
    if (entry.queuedAt > 0 && nowMs > entry.queuedAt && nowMs - entry.queuedAt > WIDGET_PENDING_TOGGLE_TTL_MS) {
      droppedCount++;
      continue;
    }
    if (entry.demoMode !== activeDemo) {
      if (entry.demoMode) {
        // Stale demo toggle while on a live Hub: discard safely.
        droppedCount++;
      } else if (entry.profileId && knownSet.has(entry.profileId)) {
        // Live toggle while briefly viewing Demo: preserve for when the live Hub returns.
        keepForOtherProfiles.push(entry);
      } else {
        droppedCount++;
      }
      continue;
    }
    if (activeDemo) {
      toApply.push(entry);
      continue;
    }
    // Live mode: drop toggles whose profileId is missing or no longer paired.
    if (!entry.profileId || !knownSet.has(entry.profileId)) {
      droppedCount++;
      continue;
    }
    if (entry.profileId === activeProf && entry.managerId === activeMgr) {
      toApply.push(entry);
    } else {
      keepForOtherProfiles.push(entry);
    }
  }

  return {
    toApply: toApply,
    keepForOtherProfiles: keepForOtherProfiles,
    droppedCount: droppedCount
  };
}

export function parsePendingTodoToggles(raw: string | undefined | null): WidgetPendingTodoToggle[] {
  if (typeof raw !== 'string' || !raw.trim()) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const list = parsed as Object[];
    const collected: WidgetPendingTodoToggle[] = [];
    for (let i = 0; i < list.length; i++) {
      const entry = list[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const rec = entry as Record<string, Object>;
      const todoId = sanitizeWidgetId(rec['todoId']);
      if (!todoId) continue;
      collected.push({
        todoId: todoId,
        done: rec['done'] === true,
        queuedAt: clampNonNegativeInt(rec['queuedAt'], 0),
        profileId: sanitizeWidgetId(rec['profileId']),
        managerId: sanitizeWidgetId(rec['managerId']),
        demoMode: rec['demoMode'] === true
      });
    }
    return sanitizePendingTodoToggles(collected);
  } catch (_) {
    return [];
  }
}

export function serializePendingTodoToggles(items: readonly WidgetPendingTodoToggle[]): string {
  return JSON.stringify(sanitizePendingTodoToggles(items));
}

export function parseWidgetCardsSnapshot(raw: string | undefined | null): WidgetCardsSnapshot {
  if (typeof raw !== 'string' || !raw.trim()) return defaultWidgetCardsSnapshot();
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return defaultWidgetCardsSnapshot();
    }
    const rec = parsed as Record<string, Object>;
    const rawTodos = Array.isArray(rec['todos']) ? (rec['todos'] as Object[]) : [];
    const todos: WidgetTodoItem[] = [];
    for (let i = 0; i < rawTodos.length && todos.length < WIDGET_MAX_TODOS; i++) {
      const entry = rawTodos[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const t = entry as Record<string, Object>;
      const id = sanitizeWidgetId(t['id']);
      const title = sanitizeWidgetLabel(t['title'], WIDGET_TODO_TITLE_MAX_LEN);
      if (!id || !title) continue;
      todos.push({
        id: id,
        title: title,
        done: t['done'] === true,
        urgent: t['urgent'] === true,
        dueLabel: sanitizeWidgetLabel(t['dueLabel'], 24),
        stage: sanitizeWidgetLabel(t['stage'], 24)
      });
    }
    const rawTokens = clampNonNegativeInt(rec['todayTokensRaw'], 0);
    const todayTokensStr = sanitizeWidgetLabel(rec['todayTokens'], 32) ||
      (rawTokens > 0 ? TokenFormat.count(rawTokens) : '0');

    const rawSwarmTitle = typeof rec['swarmTitle'] === 'string' ? rec['swarmTitle'] : '';
    const parsedSwarmTitle = hasSensitiveText(rawSwarmTitle)
      ? ''
      : sanitizeWidgetLabel(rawSwarmTitle, WIDGET_NAME_MAX_LEN);
    const rawMeetingPhase = normalizeMeetingPhase(rec['nextMeetingPhase']);
    const rawStart = rec['nextMeetingStartsAtMs'];
    const rawEnd = rec['nextMeetingEndsAtMs'];
    const parsedStart = typeof rawStart === 'number' && Number.isFinite(rawStart) && rawStart > 0
      ? Math.floor(rawStart)
      : 0;
    const endAbsentOrZero = rawEnd === undefined || rawEnd === null || rawEnd === 0;
    const parsedEnd = parsedStart <= 0
      ? 0
      : endAbsentOrZero
        ? parsedStart + WIDGET_UNKNOWN_MEETING_DURATION_MS
        : (typeof rawEnd === 'number' && Number.isFinite(rawEnd) && rawEnd > parsedStart ? Math.floor(rawEnd) : 0);
    const hasValidMeeting = rawMeetingPhase !== 'none' && parsedStart > 0 && parsedEnd > parsedStart;
    const rawMeetingTitle = typeof rec['nextMeetingTitle'] === 'string' ? rec['nextMeetingTitle'] : '';
    const rawMeetingProvider = typeof rec['nextMeetingProvider'] === 'string' ? rec['nextMeetingProvider'] : '';
    const sanitizedMeetingTitle = sanitizeWidgetLabel(rawMeetingTitle, WIDGET_NAME_MAX_LEN);
    const parsedMeetingRedacted = hasValidMeeting && (
      rec['nextMeetingRedacted'] !== false ||
      !sanitizedMeetingTitle ||
      hasSensitiveText(rawMeetingTitle) ||
      hasSensitiveText(rawMeetingProvider)
    );
    const parsedMeetingId = hasValidMeeting ? sanitizeWidgetId(rec['nextMeetingId']) : '';
    const parsedMeetingTitle = hasValidMeeting && !parsedMeetingRedacted ? sanitizedMeetingTitle : '';
    const parsedMeetingProvider = hasValidMeeting && !parsedMeetingRedacted ? extractSafeWidgetProvider(rawMeetingProvider) : '';
    const parsedMeetingAutoJoin = hasValidMeeting && rec['nextMeetingAutoJoin'] === true;

    const rawUpcoming = Array.isArray(rec['upcomingMeetings']) ? (rec['upcomingMeetings'] as Object[]) : [];
    const parsedUpcomingDraft: WidgetMeetingPreview[] = [];
    const restrictedUpcomingIds = new Set<string>();
    for (let i = 0; i < rawUpcoming.length; i++) {
      const entry = rawUpcoming[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const m = entry as Record<string, Object>;
      const id = sanitizeWidgetId(m['id']);
      const rawItemTitle = typeof m['title'] === 'string' ? m['title'] : '';
      const rawItemProvider = typeof m['provider'] === 'string' ? m['provider'] : '';
      const itemSanitizedTitle = sanitizeWidgetLabel(rawItemTitle, WIDGET_NAME_MAX_LEN);
      const itemRedacted = m['redacted'] !== false ||
        !itemSanitizedTitle ||
        hasSensitiveText(rawItemTitle) ||
        hasSensitiveText(rawItemProvider);
      if (id && itemRedacted) {
        restrictedUpcomingIds.add(id);
      }
    }
    for (let i = 0; i < rawUpcoming.length && parsedUpcomingDraft.length < WIDGET_MAX_UPCOMING_MEETINGS; i++) {
      const entry = rawUpcoming[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const m = entry as Record<string, Object>;
      const sRaw = m['startsAtMs'];
      const eRaw = m['endsAtMs'];
      const sMs = typeof sRaw === 'number' && Number.isFinite(sRaw) && sRaw > 0 ? Math.floor(sRaw) : 0;
      const eMs = typeof eRaw === 'number' && Number.isFinite(eRaw) && eRaw > sMs ? Math.floor(eRaw) : 0;
      if (sMs <= 0 || eMs <= sMs) continue;
      const id = sanitizeWidgetId(m['id']);
      const rawItemTitle = typeof m['title'] === 'string' ? m['title'] : '';
      const rawItemProvider = typeof m['provider'] === 'string' ? m['provider'] : '';
      const itemSanitizedTitle = sanitizeWidgetLabel(rawItemTitle, WIDGET_NAME_MAX_LEN);
      const itemRedacted = !id ||
        restrictedUpcomingIds.has(id) ||
        m['redacted'] !== false ||
        !itemSanitizedTitle ||
        hasSensitiveText(rawItemTitle) ||
        hasSensitiveText(rawItemProvider);
      parsedUpcomingDraft.push({
        id: id,
        title: itemRedacted ? '' : itemSanitizedTitle,
        provider: itemRedacted ? '' : extractSafeWidgetProvider(rawItemProvider),
        startsAtMs: sMs,
        endsAtMs: eMs,
        autoJoin: m['autoJoin'] === true,
        redacted: itemRedacted
      });
    }
    parsedUpcomingDraft.sort((a: WidgetMeetingPreview, b: WidgetMeetingPreview): number => {
      if (a.startsAtMs !== b.startsAtMs) return a.startsAtMs - b.startsAtMs;
      if (a.endsAtMs !== b.endsAtMs) return a.endsAtMs - b.endsAtMs;
      return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
    });

    return {
      version: clampNonNegativeInt(rec['version'], WIDGET_CARDS_VERSION) || WIDGET_CARDS_VERSION,
      profileId: sanitizeWidgetId(rec['profileId']),
      managerId: sanitizeWidgetId(rec['managerId']),
      todos: todos,
      openTodos: clampNonNegativeInt(rec['openTodos'], 0),
      pendingToggleCount: clampNonNegativeInt(rec['pendingToggleCount'], 0),
      needsYouCount: clampNonNegativeInt(rec['needsYouCount'], 0),
      workingCount: clampNonNegativeInt(rec['workingCount'], 0),
      idleCount: clampNonNegativeInt(rec['idleCount'], 0),
      unreadCount: clampNonNegativeInt(rec['unreadCount'], 0),
      topAgentTitle: sanitizeWidgetLabel(rec['topAgentTitle'], WIDGET_NAME_MAX_LEN),
      topAgentState: sanitizeWidgetLabel(rec['topAgentState'], 24),
      topAgentMachine: sanitizeWidgetId(rec['topAgentMachine']),
      topAgentSession: sanitizeWidgetId(rec['topAgentSession']),
      todayTokens: todayTokensStr,
      todayTokensRaw: rawTokens,
      onlineComputers: clampNonNegativeInt(rec['onlineComputers'], 0),
      totalComputers: clampNonNegativeInt(rec['totalComputers'], 0),
      topComputerName: sanitizeWidgetLabel(rec['topComputerName'], WIDGET_NAME_MAX_LEN),
      reconcilePendingCount: clampNonNegativeInt(rec['reconcilePendingCount'], 0),
      updatedAt: clampNonNegativeInt(rec['updatedAt'], 0),
      lastBackgroundRefreshAt: clampNonNegativeInt(rec['lastBackgroundRefreshAt'], 0),
      demoMode: rec['demoMode'] === true,
      swarmActiveCount: clampNonNegativeInt(rec['swarmActiveCount'], 0),
      swarmWorkingCount: clampNonNegativeInt(rec['swarmWorkingCount'], 0),
      swarmWaitingCount: clampNonNegativeInt(rec['swarmWaitingCount'], 0),
      swarmTotalCount: clampNonNegativeInt(rec['swarmTotalCount'], 0),
      swarmProgress: Math.min(100, clampNonNegativeInt(rec['swarmProgress'], 0)),
      swarmTitle: parsedSwarmTitle,
      swarmMachine: sanitizeWidgetId(rec['swarmMachine']),
      swarmSession: sanitizeWidgetId(rec['swarmSession']),
      nextMeetingId: parsedMeetingId,
      nextMeetingPhase: hasValidMeeting ? rawMeetingPhase : 'none',
      nextMeetingTitle: parsedMeetingTitle,
      nextMeetingProvider: parsedMeetingProvider,
      nextMeetingStartsAtMs: hasValidMeeting ? parsedStart : 0,
      nextMeetingEndsAtMs: hasValidMeeting ? parsedEnd : 0,
      nextMeetingAutoJoin: parsedMeetingAutoJoin,
      nextMeetingRedacted: parsedMeetingRedacted,
      upcomingMeetings: parsedUpcomingDraft
    };
  } catch (_) {
    return defaultWidgetCardsSnapshot();
  }
}

export function serializeWidgetCardsSnapshot(snapshot: WidgetCardsSnapshot): string {
  return JSON.stringify(snapshot);
}

/**
 * Parses a FormKit `postCardAction({ action: 'message', params })` payload received in
 * `PersonaFormAbility.onFormEvent(formId, message)`.
 */
export function parseWidgetFormEvent(message: string | undefined | null): ParsedWidgetFormEvent {
  if (typeof message !== 'string' || !message.trim()) {
    return { op: 'unknown', todoId: '' };
  }
  try {
    const parsed = JSON.parse(message) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return { op: 'unknown', todoId: '' };
    }
    const rec = parsed as Record<string, Object>;
    const op = rec['op'];
    if (op === 'toggle_todo') {
      const todoId = sanitizeWidgetId(rec['todoId']);
      if (todoId) {
        return { op: 'toggle_todo', todoId: todoId };
      }
      return { op: 'unknown', todoId: '' };
    }
    if (op === 'refresh') {
      return { op: 'refresh', todoId: '' };
    }
    return { op: 'unknown', todoId: '' };
  } catch (_) {
    return { op: 'unknown', todoId: '' };
  }
}

/**
 * Applies an optimistic todo completion toggle inside `PersonaFormAbility.onFormEvent()` and
 * queues the toggle for Hub reconciliation when the app next becomes active.
 */
export function applyOptimisticTodoToggle(
  snapshot: WidgetCardsSnapshot,
  existingQueue: readonly WidgetPendingTodoToggle[],
  todoId: string,
  nowMs: number
): TodoToggleApplyResult {
  const cleanId = sanitizeWidgetId(todoId);
  if (!cleanId) {
    return {
      snapshot: snapshot,
      pendingToggles: sanitizePendingTodoToggles(existingQueue),
      changed: false,
      nextDone: false
    };
  }
  let matched = false;
  let nextDone = true;
  const nextTodos: WidgetTodoItem[] = [];
  let deltaOpen = 0;

  for (let i = 0; i < snapshot.todos.length; i++) {
    const item = snapshot.todos[i];
    if (item.id === cleanId) {
      matched = true;
      nextDone = !item.done;
      deltaOpen = nextDone ? -1 : 1;
      nextTodos.push({
        id: item.id,
        title: item.title,
        done: nextDone,
        urgent: item.urgent,
        dueLabel: item.dueLabel,
        stage: item.stage
      });
    } else {
      nextTodos.push(item);
    }
  }

  if (!matched) {
    return {
      snapshot: snapshot,
      pendingToggles: sanitizePendingTodoToggles(existingQueue),
      changed: false,
      nextDone: false
    };
  }

  const nextQueue = sanitizePendingTodoToggles(
    existingQueue.concat([{
      todoId: cleanId,
      done: nextDone,
      queuedAt: clampNonNegativeInt(nowMs, 0),
      profileId: snapshot.profileId,
      managerId: snapshot.managerId,
      demoMode: snapshot.demoMode
    }])
  );
  let scopedPendingCount = 0;
  for (let i = 0; i < nextQueue.length; i++) {
    const q = nextQueue[i];
    if (q.profileId === snapshot.profileId && q.managerId === snapshot.managerId && q.demoMode === snapshot.demoMode) {
      scopedPendingCount++;
    }
  }
  const nextSnapshot: WidgetCardsSnapshot = {
    version: snapshot.version,
    profileId: snapshot.profileId,
    managerId: snapshot.managerId,
    todos: nextTodos,
    openTodos: Math.max(0, snapshot.openTodos + deltaOpen),
    pendingToggleCount: scopedPendingCount,
    needsYouCount: snapshot.needsYouCount,
    workingCount: snapshot.workingCount,
    idleCount: snapshot.idleCount,
    unreadCount: snapshot.unreadCount,
    topAgentTitle: snapshot.topAgentTitle,
    topAgentState: snapshot.topAgentState,
    topAgentMachine: snapshot.topAgentMachine,
    topAgentSession: snapshot.topAgentSession,
    todayTokens: snapshot.todayTokens,
    todayTokensRaw: snapshot.todayTokensRaw,
    onlineComputers: snapshot.onlineComputers,
    totalComputers: snapshot.totalComputers,
    topComputerName: snapshot.topComputerName,
    reconcilePendingCount: snapshot.reconcilePendingCount,
    updatedAt: clampNonNegativeInt(nowMs, snapshot.updatedAt),
    lastBackgroundRefreshAt: snapshot.lastBackgroundRefreshAt,
    demoMode: snapshot.demoMode,
    swarmActiveCount: snapshot.swarmActiveCount,
    swarmWorkingCount: snapshot.swarmWorkingCount,
    swarmWaitingCount: snapshot.swarmWaitingCount,
    swarmTotalCount: snapshot.swarmTotalCount,
    swarmProgress: snapshot.swarmProgress,
    swarmTitle: snapshot.swarmTitle,
    swarmMachine: snapshot.swarmMachine,
    swarmSession: snapshot.swarmSession,
    nextMeetingId: snapshot.nextMeetingId,
    nextMeetingPhase: snapshot.nextMeetingPhase,
    nextMeetingTitle: snapshot.nextMeetingTitle,
    nextMeetingProvider: snapshot.nextMeetingProvider,
    nextMeetingStartsAtMs: snapshot.nextMeetingStartsAtMs,
    nextMeetingEndsAtMs: snapshot.nextMeetingEndsAtMs,
    nextMeetingAutoJoin: snapshot.nextMeetingAutoJoin,
    nextMeetingRedacted: snapshot.nextMeetingRedacted
  };

  return {
    snapshot: nextSnapshot,
    pendingToggles: nextQueue,
    changed: true,
    nextDone: nextDone
  };
}

/**
 * Serializes a `WidgetCardsSnapshot` into the flat FormKit binding payload consumed by
 * `TodosInteractiveWidget`, `AgentsPulseWidget`, `UsageComputersWidget`, and `QuickRecordWidget`.
 */
export function toCardFormBindingObject(
  formName: WidgetFormName,
  snapshot: WidgetCardsSnapshot,
  dimension: string = '2*4',
  nowMs: number = Date.now(),
  startedAtEpochMs: number = 0
): Record<string, Object> {
  const fresh = reconcileWidgetMeetingAtTime(snapshot, nowMs);
  const nextMeetingCountdown = formatWidgetMeetingCountdown(
    fresh.nextMeetingPhase,
    fresh.nextMeetingStartsAtMs,
    fresh.nextMeetingEndsAtMs,
    nowMs
  );
  const validDim = dimension === '2*2' || dimension === '2*4' || dimension === '4*4' ? dimension : '2*4';
  const result: Record<string, Object> = {};
  result['profileId'] = fresh.profileId;
  result['managerId'] = fresh.managerId;
  result['targetEpochMs'] = fresh.nextMeetingStartsAtMs;
  result['remainingMs'] = countdownMs(fresh.nextMeetingStartsAtMs, nowMs);
  result['elapsedMs'] = elapsedSinceMs(fresh.nextMeetingStartsAtMs, nowMs);
  result['version'] = fresh.version;
  result['dimension'] = validDim;
  result['demoMode'] = fresh.demoMode;
  result['updatedAt'] = fresh.updatedAt;
  result['lastBackgroundRefreshAt'] = fresh.lastBackgroundRefreshAt;
  result['reconcilePendingCount'] = fresh.reconcilePendingCount;

  if (formName === 'TodosInteractiveWidget') {
    result['todosJson'] = JSON.stringify(fresh.todos);
    result['openTodos'] = fresh.openTodos;
    result['pendingToggleCount'] = fresh.pendingToggleCount;
    result['nextMeetingId'] = fresh.nextMeetingId;
    result['nextMeetingPhase'] = fresh.nextMeetingPhase;
    result['nextMeetingTitle'] = fresh.nextMeetingTitle;
    result['nextMeetingProvider'] = fresh.nextMeetingProvider;
    result['nextMeetingAutoJoin'] = fresh.nextMeetingAutoJoin;
    result['nextMeetingRedacted'] = fresh.nextMeetingRedacted;
    result['nextMeetingCountdown'] = nextMeetingCountdown;
    return result;
  }

  if (formName === 'AgentsPulseWidget') {
    result['needsYouCount'] = fresh.needsYouCount;
    result['workingCount'] = fresh.workingCount;
    result['idleCount'] = fresh.idleCount;
    result['unreadCount'] = fresh.unreadCount;
    result['topAgentTitle'] = fresh.topAgentTitle;
    result['topAgentState'] = fresh.topAgentState;
    result['topAgentMachine'] = fresh.topAgentMachine;
    result['topAgentSession'] = fresh.topAgentSession;
    result['topAgentProfile'] = fresh.profileId;
    result['topAgentManager'] = fresh.managerId;
    result['swarmActiveCount'] = fresh.swarmActiveCount;
    result['swarmWorkingCount'] = fresh.swarmWorkingCount;
    result['swarmWaitingCount'] = fresh.swarmWaitingCount;
    result['swarmTotalCount'] = fresh.swarmTotalCount;
    result['swarmProgress'] = fresh.swarmProgress;
    result['swarmTitle'] = fresh.swarmTitle;
    result['swarmMachine'] = fresh.swarmMachine;
    result['swarmSession'] = fresh.swarmSession;
    return result;
  }

  if (formName === 'UsageComputersWidget') {
    result['todayTokens'] = fresh.todayTokens;
    result['onlineComputers'] = fresh.onlineComputers;
    result['totalComputers'] = fresh.totalComputers;
    result['topComputerName'] = fresh.topComputerName;
    return result;
  }

  if (formName === 'QuickRecordWidget') {
    result['startedAtEpochMs'] = startedAtEpochMs;
    result['recordingElapsedMs'] = elapsedSinceMs(startedAtEpochMs, nowMs);
    result['needsYouCount'] = fresh.needsYouCount;
    result['openTodos'] = fresh.openTodos;
    result['swarmActiveCount'] = fresh.swarmActiveCount;
    result['nextMeetingId'] = fresh.nextMeetingId;
    result['nextMeetingPhase'] = fresh.nextMeetingPhase;
    result['nextMeetingCountdown'] = nextMeetingCountdown;
    return result;
  }

  // PersonaWidgetCard preserves all legacy keys and adds Wave 73 Swarm + Next Meeting + workstation metadata.
  result['needsYouCount'] = fresh.needsYouCount;
  result['workingCount'] = fresh.workingCount;
  result['unreadCount'] = fresh.unreadCount;
  result['topTitle'] = fresh.topAgentTitle;
  result['todayTokens'] = fresh.todayTokens;
  result['openTodos'] = fresh.openTodos;
  result['onlineComputers'] = fresh.onlineComputers;
  result['totalComputers'] = fresh.totalComputers;
  result['swarmActiveCount'] = fresh.swarmActiveCount;
  result['swarmWorkingCount'] = fresh.swarmWorkingCount;
  result['swarmWaitingCount'] = fresh.swarmWaitingCount;
  result['swarmTotalCount'] = fresh.swarmTotalCount;
  result['swarmProgress'] = fresh.swarmProgress;
  result['swarmTitle'] = fresh.swarmTitle;
  result['nextMeetingId'] = fresh.nextMeetingId;
  result['nextMeetingPhase'] = fresh.nextMeetingPhase;
  result['nextMeetingTitle'] = fresh.nextMeetingTitle;
  result['nextMeetingProvider'] = fresh.nextMeetingProvider;
  result['nextMeetingAutoJoin'] = fresh.nextMeetingAutoJoin;
  result['nextMeetingRedacted'] = fresh.nextMeetingRedacted;
  result['nextMeetingCountdown'] = nextMeetingCountdown;
  return result;
}

export interface LegacyOverviewSnapshotLike {
  readonly needsYouCount: number;
  readonly workingCount: number;
  readonly unreadCount: number;
  readonly topTitle: string;
  readonly todayTokens: string;
  readonly openTodos: number;
  readonly updatedAt: number;
  readonly demoMode: boolean;
}

/**
 * Merges `PersonaWidgetCard` FormKit binding data from `WidgetCardsSnapshot`, falling back to
 * legacy `WidgetSnapshot` values ONLY when `cards.updatedAt === 0 && legacy.updatedAt > 0`.
 */
export function toOverviewWidgetBindingObject(
  legacy: LegacyOverviewSnapshotLike,
  cards: WidgetCardsSnapshot,
  dimension: string = '2*4',
  nowMs: number = Date.now()
): Record<string, Object> {
  const result = toCardFormBindingObject('PersonaWidgetCard', cards, dimension, nowMs);
  if (cards.updatedAt === 0 && legacy.updatedAt > 0) {
    result['needsYouCount'] = clampNonNegativeInt(legacy.needsYouCount, 0);
    result['workingCount'] = clampNonNegativeInt(legacy.workingCount, 0);
    result['unreadCount'] = clampNonNegativeInt(legacy.unreadCount, 0);
    result['topTitle'] = sanitizeWidgetLabel(legacy.topTitle, 120);
    result['todayTokens'] = sanitizeWidgetLabel(legacy.todayTokens, 32) || '0';
    result['openTodos'] = clampNonNegativeInt(legacy.openTodos, 0);
    result['updatedAt'] = clampNonNegativeInt(legacy.updatedAt, 0);
    result['demoMode'] = legacy.demoMode === true;
  }
  return result;
}
