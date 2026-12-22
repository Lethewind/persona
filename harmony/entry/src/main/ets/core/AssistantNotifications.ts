/**
 * Pure TypeScript Unified Assistant Notifications Center & 120s Push Intercept Merge,
 * aligned with `apple/Shared/AssistantNotifications.swift`, `web/src/lib/notifications-timeline.ts`,
 * and `server/internal/assistantwire/notifications.go`.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

import type {
  PushInterceptDestination,
  PushInterceptRecord
} from './PushIntercepts';
import type { InteractionAnsweredVia } from './SupervisionFleet';
import { resolvePushInterceptDestination } from './PushIntercepts';
import { extractRecordingIdFromRelatedKey, parseAnsweredVia } from './SupervisionFleet';
import { extractPermissionCommand, resolvePermissionCardTitle } from './PermissionTitle';
import { parseTimeMs } from './TimeRule';
import { decodeScheduledRunPhase, selectRawScheduleRunRows } from './ScheduledRunOutcomes';
import type { ScheduledRunPhase } from './ScheduledRunOutcomes';

export type HeldPushRecord = PushInterceptRecord;

export interface NotificationAck {
  readonly state: string;
  readonly at?: string;
}

export interface NotificationRecord {
  readonly id: string;
  readonly kind: string;
  readonly source?: string;
  readonly title: string;
  readonly body?: string;
  readonly at: string;
  readonly machine_id?: string;
  readonly session_id?: string;
  readonly conversation_title?: string;
  readonly todo_id?: string;
  readonly task_id?: string;
  readonly task_title?: string;
  readonly run_id?: string;
  readonly run_status?: string;
  readonly run_phase?: ScheduledRunPhase;
  readonly origin_machine_id?: string;
  readonly origin_session_id?: string;
  readonly delivery_unknown?: boolean;
  readonly recording_id?: string;
  readonly related_key?: string;
  readonly space?: string;
  readonly held?: boolean;
  readonly held_reason?: string;
  readonly push_id?: string;
  readonly push_level?: string;
  readonly delivery_failed?: boolean;
  readonly delivery_outcome?: string;
  readonly delivery_reason?: string;
  readonly delivery_followup_sent?: boolean;
  readonly delivery_suppress_wake?: boolean;
  readonly fallback_channel?: string;
  readonly fallback_status?: string;
  readonly fallback_reason?: string;
  readonly ack: NotificationAck;
}

export type AssistantNotificationsFilter = 'unhandled' | 'handled' | 'all';

export type AssistantNotificationDestination =
  | { readonly kind: 'session'; readonly group: string; readonly machineId: string; readonly sessionId: string }
  | { readonly kind: 'todo'; readonly todoId: string }
  | { readonly kind: 'task_run'; readonly taskId: string; readonly runId?: string }
  | { readonly kind: 'url'; readonly url: string };

export interface NotificationDeliveryBadge {
  readonly tone: 'danger' | 'warning' | 'neutral';
  readonly labelKey: string;
  readonly detail: string;
}

export interface NotificationFallbackBadge {
  readonly tone: 'positive' | 'danger' | 'neutral';
  readonly channel: string;
  readonly labelKey: string;
  readonly detail: string;
}

export interface AssistantNotificationEntry {
  readonly id: string;
  readonly record?: NotificationRecord;
  readonly intercept?: HeldPushRecord;
  readonly timestampMs: number;
  readonly title: string;
  readonly summary: string;
  readonly extraLines: string[];
  readonly sourceLabel: string;
  readonly isHandled: boolean;
  readonly canAck: boolean;
  readonly isRoutine: boolean;
  readonly runStatus: string;
  readonly runPhase?: ScheduledRunPhase;
  readonly heldReasonKey: string;
  readonly deliveryBadge?: NotificationDeliveryBadge;
  readonly fallbackBadge?: NotificationFallbackBadge;
  readonly destination: AssistantNotificationDestination | null;
  readonly recordingId?: string;
}

export interface MergeNotificationsInput {
  readonly notifications: readonly NotificationRecord[];
  readonly intercepts: readonly HeldPushRecord[];
  readonly includeIntercepts: boolean;
  readonly nowMs?: number;
  readonly defaultMachineId?: string;
  readonly knownTodoIds?: readonly string[];
  readonly shownManager?: string;
  readonly defaultManager?: string;
  readonly sameDay?: (aMs: number, bMs: number) => boolean;
}

export const NOTIFICATION_DEDUP_WINDOW_MS = 120 * 1000;

export const HELD_REASON_KEYS: Readonly<Record<string, string>> = {
  'decision_gate_not_owner_action': 'notif_held_not_owner_action',
  'decision_gate_quote_unverified': 'notif_held_quote_unverified',
  'decision_gate_quote_used': 'notif_held_quote_used',
  'ln_p1_held': 'notif_held_briefing',
  'ln_p2_silent': 'notif_held_silent',
  'ln_dedup_12h': 'notif_held_dedup_12h',
  'attn_fragment_batch': 'notif_held_fragment_batch',
  'attn_immersive_held': 'notif_held_immersive',
  'attn_quiet_held': 'notif_held_quiet',
  'attn_deep_deferred': 'notif_held_deep_deferred'
};

function str(rec: Record<string, Object>, key: string): string | undefined {
  const v = rec[key];
  return typeof v === 'string' ? v : undefined;
}

function boolOpt(rec: Record<string, Object>, key: string): boolean | undefined {
  const v = rec[key];
  return typeof v === 'boolean' ? v : undefined;
}

function trimmed(value: string | undefined): string {
  return (value || '').trim();
}

function oneLine(value: string | undefined): string {
  return (value || '').trim().split(/\s+/).filter((part: string) => !!part).join(' ');
}

function defaultSameLocalDay(aMs: number, bMs: number): boolean {
  const da = new Date(aMs);
  const db = new Date(bMs);
  return da.getFullYear() === db.getFullYear() &&
    da.getMonth() === db.getMonth() &&
    da.getDate() === db.getDate();
}

function relatedTodoId(relatedKey: string | undefined): string {
  const clean = trimmed(relatedKey);
  if (!clean.startsWith('todo:')) return '';
  const rest = clean.slice('todo:'.length);
  const at = rest.indexOf('@');
  const colon = rest.indexOf(':');
  let cut = rest.length;
  if (at >= 0) cut = Math.min(cut, at);
  if (colon >= 0) cut = Math.min(cut, colon);
  return trimmed(rest.slice(0, cut));
}

export function assistantNotificationsPath(limit: number = 150): string {
  const safeLimit = Number.isInteger(limit) && limit > 0 ? Math.min(limit, 500) : 150;
  return '/api/v1/assistant/notifications?limit=' + String(safeLimit);
}

export function assistantNotificationAckPath(id: string): string {
  return '/api/v1/assistant/notifications/' + encodeURIComponent(id) + '/ack';
}

export function buildNotificationAckPayload(state: 'handled' | 'unhandled'): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['state'] = state;
  return payload;
}

export function heldReasonExplanationKey(held: boolean | undefined, reason?: string): string {
  if (held !== true) return '';
  const code = trimmed(reason);
  return HELD_REASON_KEYS[code] || 'notif_held_generic';
}

export function parseNotificationRecord(raw: Object | undefined | null): NotificationRecord | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const rec = raw as Record<string, Object>;
  const id = trimmed(str(rec, 'id'));
  if (!id) return null;

  const rawAck = rec['ack'];
  let ack: NotificationAck = { state: 'unhandled' };
  if (rawAck && typeof rawAck === 'object' && !Array.isArray(rawAck)) {
    const ackObj = rawAck as Record<string, Object>;
    const ackState = trimmed(str(ackObj, 'state')) || 'unhandled';
    const ackAt = trimmed(str(ackObj, 'at'));
    ack = ackAt ? { state: ackState, at: ackAt } : { state: ackState };
  }

  const rawPhase = str(rec, 'run_phase') || str(rec, 'phase');
  const deliveryUnknown = boolOpt(rec, 'delivery_unknown');
  const runStatus = str(rec, 'run_status');
  const hasOutcomePhase = !!rawPhase || deliveryUnknown === true;
  const decodedPhase = hasOutcomePhase
    ? decodeScheduledRunPhase(rawPhase, runStatus, { deliveryUnknown: deliveryUnknown === true })
    : undefined;

  return {
    id,
    kind: trimmed(str(rec, 'kind')) || 'notify_user',
    source: str(rec, 'source'),
    title: str(rec, 'title') ?? '',
    body: str(rec, 'body'),
    at: str(rec, 'at') ?? '',
    machine_id: str(rec, 'machine_id'),
    session_id: str(rec, 'session_id'),
    conversation_title: str(rec, 'conversation_title'),
    todo_id: str(rec, 'todo_id'),
    task_id: str(rec, 'task_id'),
    task_title: str(rec, 'task_title'),
    run_id: str(rec, 'run_id'),
    run_status: runStatus,
    run_phase: decodedPhase,
    origin_machine_id: str(rec, 'origin_machine_id'),
    origin_session_id: str(rec, 'origin_session_id'),
    delivery_unknown: deliveryUnknown,
    recording_id: str(rec, 'recording_id'),
    related_key: str(rec, 'related_key'),
    space: str(rec, 'space'),
    held: boolOpt(rec, 'held'),
    held_reason: str(rec, 'held_reason'),
    push_id: str(rec, 'push_id'),
    push_level: str(rec, 'push_level'),
    delivery_failed: boolOpt(rec, 'delivery_failed'),
    delivery_outcome: str(rec, 'delivery_outcome'),
    delivery_reason: str(rec, 'delivery_reason'),
    delivery_followup_sent: boolOpt(rec, 'delivery_followup_sent'),
    delivery_suppress_wake: boolOpt(rec, 'delivery_suppress_wake'),
    fallback_channel: str(rec, 'fallback_channel'),
    fallback_status: str(rec, 'fallback_status'),
    fallback_reason: str(rec, 'fallback_reason'),
    ack
  };
}

export function parseAssistantNotificationsResponse(raw: Record<string, Object>): NotificationRecord[] {
  const rows = Array.isArray(raw['notifications']) ? (raw['notifications'] as Object[]) : [];
  const out: NotificationRecord[] = [];
  for (const item of rows) {
    const parsed = parseNotificationRecord(item);
    if (parsed) out.push(parsed);
  }
  return out;
}

export function parseNotificationAckResponse(raw: Record<string, Object>): NotificationRecord | null {
  return parseNotificationRecord(raw['notification']);
}

export function resolveDeliveryBadge(record: NotificationRecord): NotificationDeliveryBadge | undefined {
  const outcome = trimmed(record.delivery_outcome).toLowerCase();
  const detail = trimmed(record.delivery_reason);
  if (record.delivery_failed !== true && (!outcome || outcome === 'accepted')) {
    return undefined;
  }
  if (outcome === 'refused') {
    return { tone: 'danger', labelKey: 'notif_delivery_refused', detail };
  }
  if (outcome === 'unknown') {
    return { tone: 'warning', labelKey: 'notif_delivery_unknown', detail };
  }
  if (outcome === 'pending') {
    return { tone: 'neutral', labelKey: 'notif_delivery_pending', detail };
  }
  return { tone: 'danger', labelKey: 'notif_delivery_failed', detail };
}

export function resolveFallbackBadge(record: NotificationRecord): NotificationFallbackBadge | undefined {
  const channel = trimmed(record.fallback_channel);
  const status = trimmed(record.fallback_status).toLowerCase();
  const detail = trimmed(record.fallback_reason);
  if (!channel && !status) return undefined;
  if (status === 'sent') {
    return { tone: 'positive', channel, labelKey: 'notif_fallback_sent', detail };
  }
  if (status === 'failed') {
    return { tone: 'danger', channel, labelKey: 'notif_fallback_failed', detail };
  }
  if (status === 'not_configured') {
    return { tone: 'neutral', channel, labelKey: 'notif_fallback_not_configured', detail };
  }
  return (channel || status) ? { tone: 'neutral', channel, labelKey: 'notif_fallback_generic', detail } : undefined;
}

export function resolveNotificationDestination(
  record: NotificationRecord,
  defaultMachineId: string = ''
): AssistantNotificationDestination | null {
  const sessionId = trimmed(record.session_id);
  const machineId = trimmed(record.machine_id) || trimmed(defaultMachineId);
  if (sessionId && machineId) {
    return { kind: 'session', group: '', machineId, sessionId };
  }
  if (trimmed(record.kind) === 'routine_push') {
    const originSessionId = trimmed(record.origin_session_id);
    const originMachineId = trimmed(record.origin_machine_id) || trimmed(defaultMachineId);
    if (originSessionId && originMachineId) {
      return { kind: 'session', group: '', machineId: originMachineId, sessionId: originSessionId };
    }
  }
  const todoId = trimmed(record.todo_id);
  if (todoId) {
    return { kind: 'todo', todoId };
  }
  const taskId = trimmed(record.task_id);
  const runId = trimmed(record.run_id);
  if (taskId || runId) {
    return { kind: 'task_run', taskId, runId: runId || undefined };
  }
  return null;
}

function normalizeInterceptRecord(rec: HeldPushRecord): HeldPushRecord {
  const recObj = rec as Object as Record<string, Object>;
  return {
    at: rec.at || '',
    level: rec.level || '',
    reason: rec.reason || '',
    summary: rec.summary || '',
    title: rec.title || str(recObj, 'title') || '',
    body: rec.body || '',
    manager: rec.manager || '',
    machine_id: rec.machine_id || '',
    session_id: rec.session_id || '',
    todo_id: rec.todo_id || '',
    related_key: rec.related_key || '',
    url: rec.url || '',
    group: rec.group || '',
    also: Array.isArray(rec.also) ? rec.also : []
  };
}

function toNotificationDestination(target: PushInterceptDestination | null): AssistantNotificationDestination | null {
  if (!target) return null;
  if (target.kind === 'todo' && target.todoId) {
    return { kind: 'todo', todoId: target.todoId };
  }
  if (target.kind === 'session' && target.machineId && target.sessionId) {
    return { kind: 'session', group: target.group || '', machineId: target.machineId, sessionId: target.sessionId };
  }
  if (target.kind === 'url' && target.url) {
    return { kind: 'url', url: target.url };
  }
  return null;
}

interface HeldNotifRef {
  readonly record: NotificationRecord;
  readonly timestampMs: number;
  readonly reason: string;
  readonly title: string;
  readonly body: string;
}

function isInterceptCovered(
  title: string,
  body: string,
  intercept: HeldPushRecord,
  timestampMs: number,
  reason: string,
  heldNotifs: readonly HeldNotifRef[]
): boolean {
  const recSession = trimmed(intercept.session_id);
  const recMachine = trimmed(intercept.machine_id);
  const recTodo = trimmed(intercept.todo_id) || relatedTodoId(intercept.related_key);

  for (const notif of heldNotifs) {
    if (Math.abs(notif.timestampMs - timestampMs) > NOTIFICATION_DEDUP_WINDOW_MS) continue;
    if (notif.reason && notif.reason !== reason) continue;

    const notifSession = trimmed(notif.record.session_id);
    const notifMachine = trimmed(notif.record.machine_id);
    const notifTodo = trimmed(notif.record.todo_id) || relatedTodoId(notif.record.related_key);

    if (recSession && notifSession) {
      if (recSession !== notifSession) continue;
      if (recMachine && notifMachine && recMachine !== notifMachine) continue;
    }
    if (recTodo && notifTodo && recTodo !== notifTodo) continue;

    const sameSession = !!recSession && recSession === notifSession &&
      (!recMachine || !notifMachine || recMachine === notifMachine);
    const sameTodo = !!recTodo && recTodo === notifTodo;
    const sameTarget = sameSession || sameTodo;

    if (title && notif.title && title === notif.title) {
      return true;
    }
    if (sameTarget && body && notif.body) {
      if (body === notif.body) return true;
      if (body.length > 1 && body.endsWith('…') && notif.body.startsWith(body.slice(0, -1))) return true;
    }
  }
  return false;
}

export function notificationsEntriesFromRecords(
  records: readonly NotificationRecord[],
  defaultMachineId: string = ''
): AssistantNotificationEntry[] {
  const seen = new Set<string>();
  const out: AssistantNotificationEntry[] = [];
  for (const rec of records) {
    const id = trimmed(rec.id);
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const parsedMs = Date.parse(rec.at);
    const timestampMs = Number.isFinite(parsedMs) ? parsedMs : Number.NEGATIVE_INFINITY;
    const title = trimmed(rec.title) || trimmed(rec.task_title) || trimmed(rec.conversation_title) || '';
    const summary = trimmed(rec.body);
    const sourceLabel = trimmed(rec.task_title) || trimmed(rec.conversation_title) || trimmed(rec.space);
    out.push({
      id,
      record: rec,
      timestampMs,
      title,
      summary,
      extraLines: [],
      sourceLabel,
      isHandled: rec.ack?.state === 'handled',
      canAck: true,
      isRoutine: rec.kind === 'routine_push',
      runStatus: trimmed(rec.run_status),
      runPhase: rec.run_phase,
      heldReasonKey: heldReasonExplanationKey(rec.held, rec.held_reason),
      deliveryBadge: resolveDeliveryBadge(rec),
      fallbackBadge: resolveFallbackBadge(rec),
      destination: resolveNotificationDestination(rec, defaultMachineId),
      recordingId: trimmed(rec.recording_id).toLowerCase() || extractRecordingIdFromRelatedKey(rec.related_key) || undefined
    });
  }
  return sortNotificationEntries(out);
}

export function sortNotificationEntries(entries: readonly AssistantNotificationEntry[]): AssistantNotificationEntry[] {
  return entries.slice().sort((a: AssistantNotificationEntry, b: AssistantNotificationEntry) => {
    if (a.timestampMs !== b.timestampMs) return b.timestampMs - a.timestampMs;
    if (a.id === b.id) return 0;
    return a.id > b.id ? -1 : 1;
  });
}

/**
 * Merges `/api/v1/assistant/notifications` with today's `/api/v1/push/intercepts` when Low-Distraction Mode
 * is enabled, omitting intercepts covered within 120 seconds by a held assistant notification.
 */
export function mergeNotificationsAndIntercepts(input: MergeNotificationsInput): AssistantNotificationEntry[] {
  const defaultMachine = trimmed(input.defaultMachineId);
  const out = notificationsEntriesFromRecords(input.notifications, defaultMachine);
  if (!input.includeIntercepts || input.intercepts.length === 0) {
    return out;
  }

  const nowMs = input.nowMs ?? Date.now();
  const sameDay = input.sameDay || defaultSameLocalDay;
  const knownTodoIds = input.knownTodoIds || [];
  const heldNotifs: HeldNotifRef[] = [];
  for (const rec of input.notifications) {
    if (rec.held !== true) continue;
    const ms = Date.parse(rec.at);
    if (!Number.isFinite(ms)) continue;
    heldNotifs.push({
      record: rec,
      timestampMs: ms,
      reason: trimmed(rec.held_reason).toLowerCase(),
      title: oneLine(rec.title),
      body: oneLine(rec.body)
    });
  }

  const shownMgr = trimmed(input.shownManager);
  const defaultMgr = trimmed(input.defaultManager);
  const targetMgr = shownMgr || defaultMgr;
  const occurrences = new Map<string, number>();

  for (const rawRec of input.intercepts) {
    const rec = normalizeInterceptRecord(rawRec);
    const reason = trimmed(rec.reason).toLowerCase();
    if (!reason) continue;
    if (rec.level && rec.level !== 'P0' && rec.level !== 'P1' && rec.level !== 'P2') continue;
    const ms = Date.parse(rec.at);
    if (!Number.isFinite(ms) || !sameDay(ms, nowMs)) continue;

    const recMgr = trimmed(rec.manager);
    if (recMgr && targetMgr && recMgr !== targetMgr) continue;

    const summaryLine = oneLine(rec.summary);
    const primary = oneLine(rec.title) || summaryLine;
    const bodyText = oneLine(rec.body);
    const secondary = bodyText || summaryLine;
    const alsoTitles = (rec.also || []).map((item: string) => oneLine(item)).filter((item: string) => item.length > 0);

    const primaryCovered = isInterceptCovered(primary, bodyText, rec, ms, reason, heldNotifs);
    const remainingAlso = alsoTitles.filter((extra: string) =>
      !isInterceptCovered(extra, '', rec, ms, reason, heldNotifs)
    );

    if (primaryCovered && remainingAlso.length === 0) {
      continue;
    }

    let displayTitle = '';
    let displaySummary = '';
    let extraLines: string[] = [];
    if (primaryCovered) {
      displayTitle = remainingAlso[0] || '';
      displaySummary = '';
      extraLines = remainingAlso.slice(1);
    } else if (primary) {
      displayTitle = primary;
      displaySummary = secondary && secondary !== primary ? secondary : '';
      extraLines = remainingAlso;
    } else {
      displayTitle = bodyText;
      displaySummary = '';
      extraLines = remainingAlso;
    }

    const base = [rec.at, rec.level, rec.reason, rec.related_key || '', rec.manager || ''].join('\u001e');
    const count = occurrences.get(base) ?? 0;
    occurrences.set(base, count + 1);
    const rowId = count === 0 ? 'intercept:' + base : 'intercept:' + base + '#' + String(count);

    out.push({
      id: rowId,
      intercept: rec,
      timestampMs: ms,
      title: displayTitle,
      summary: displaySummary,
      extraLines,
      sourceLabel: '',
      isHandled: false,
      canAck: false,
      isRoutine: false,
      runStatus: '',
      heldReasonKey: heldReasonExplanationKey(true, rec.reason),
      destination: toNotificationDestination(resolvePushInterceptDestination(rec, knownTodoIds)),
      recordingId: extractRecordingIdFromRelatedKey(rec.related_key) || undefined
    });
  }

  return sortNotificationEntries(out);
}

export function filterNotifications(
  entries: readonly AssistantNotificationEntry[],
  filter: AssistantNotificationsFilter
): AssistantNotificationEntry[] {
  if (filter === 'unhandled') {
    return entries.filter((item: AssistantNotificationEntry) => !item.isHandled && !item.intercept && item.canAck);
  }
  if (filter === 'handled') return entries.filter((item: AssistantNotificationEntry) => item.isHandled);
  return entries.slice();
}

export function assistantNotificationConcernsManager(
  eventManager: string | undefined,
  shownManager: string | undefined,
  defaultManager: string | undefined
): boolean {
  const shown = trimmed(shownManager) || trimmed(defaultManager);
  const target = trimmed(eventManager) || trimmed(defaultManager);
  return shown === target;
}

export function formatNotificationRelativeTime(timestampMs: number, nowMs: number = Date.now()): string {
  if (!Number.isFinite(timestampMs)) return '';
  const d = new Date(timestampMs);
  const now = new Date(nowMs);
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  }
  return (
    String(d.getMonth() + 1).padStart(2, '0') +
    '-' +
    String(d.getDate()).padStart(2, '0') +
    ' ' +
    String(d.getHours()).padStart(2, '0') +
    ':' +
    String(d.getMinutes()).padStart(2, '0')
  );
}

// =============================================================================
// Wave 37D Unified Inbox History Model (Notifications + Cards + Decisions + Runs)
// =============================================================================

export type UnifiedHistoryRecordKind = 'notify_user' | 'needs_user' | 'interaction' | 'routine_push';

export type HistoryOutcomeKind =
  | 'allowed'
  | 'declined'
  | 'resolved'
  | 'expired'
  | 'cancelled'
  | 'dismissed'
  | 'accepted'
  | 'done'
  | 'rework'
  | 'ongoing';

export interface HistoryAnswerPair {
  readonly label: string;
  readonly answer?: string;
}

export type HistoryPrimaryLink =
  | { readonly kind: 'session'; readonly machineId: string; readonly sessionId: string; readonly label?: string }
  | { readonly kind: 'todo'; readonly todoId: string; readonly label?: string }
  | { readonly kind: 'task_run'; readonly taskId: string; readonly runId?: string; readonly label?: string }
  | { readonly kind: 'url'; readonly url: string; readonly label?: string };

export interface InteractionQuestionWire {
  readonly id?: string;
  readonly header?: string;
  readonly question?: string;
  readonly is_other?: boolean;
}

export interface InteractionHistoryRecord {
  readonly id: string;
  readonly machine_id: string;
  readonly session_id: string;
  readonly session_title?: string;
  readonly todo_id?: string;
  readonly kind: string;
  readonly title?: string;
  readonly summary?: string;
  readonly tool_name?: string;
  readonly tool_input?: Record<string, Object> | string;
  readonly questions: readonly InteractionQuestionWire[];
  readonly elicitation?: Record<string, Object>;
  readonly created_at: string;
  readonly status: string;
  readonly resolution?: Record<string, Object>;
  readonly resolved_at?: string;
  readonly ended_by?: string;
  readonly answered_via?: InteractionAnsweredVia;
}

export interface UnifiedHistoryItem {
  readonly id: string;
  readonly kind: UnifiedHistoryRecordKind;
  readonly title: string;
  readonly untitledFallbackKey: string;
  readonly summary: string;
  readonly at: string;
  readonly timestampMs: number;
  readonly held: boolean;
  readonly heldReason: string;
  readonly heldReasonKey: string;
  readonly runStatus: string;
  readonly runPhase?: ScheduledRunPhase;
  readonly deliveryBadge?: NotificationDeliveryBadge;
  readonly fallbackBadge?: NotificationFallbackBadge;
  readonly stateKind?: 'answered' | 'answered_by_assistant';
  readonly outcomeKind?: HistoryOutcomeKind;
  readonly outcomeInline?: string;
  readonly answeredVia?: InteractionAnsweredVia;
  readonly sourceLabel: string;
  readonly sourceIsMainChat: boolean;
  readonly machineId?: string;
  readonly sessionId?: string;
  readonly todoId?: string;
  readonly taskId?: string;
  readonly runId?: string;
  readonly interactionKind?: string;
  readonly answers?: readonly HistoryAnswerPair[];
  readonly raw?: string;
  readonly extraLines: readonly string[];
  readonly recordingId?: string;
  readonly link?: HistoryPrimaryLink;
  readonly secondaryLink?: HistoryPrimaryLink;
  readonly notificationId?: string;
}

export interface BuildUnifiedHistoryInput {
  readonly entries: readonly AssistantNotificationEntry[];
  readonly interactions?: readonly InteractionHistoryRecord[];
  readonly todos?: readonly Record<string, Object>[];
  readonly pendingIds?: ReadonlySet<string>;
  readonly defaultMachineId?: string;
  readonly mainSessionId?: string;
  readonly mainMachineId?: string;
  readonly sessionTitleById?: ReadonlyMap<string, string>;
  readonly locale?: string;
  readonly translate?: (key: string) => string;
}

export function interactionsHistoryPath(limit: number = 100): string {
  const safeLimit = Number.isInteger(limit) && limit > 0 ? Math.min(limit, 200) : 100;
  return '/api/v1/interactions/history?limit=' + String(safeLimit);
}

export function assistantRunsPath(limit: number = 60): string {
  const safeLimit = Number.isInteger(limit) && limit > 0 ? Math.min(limit, 200) : 60;
  return '/api/v1/assistant/runs?limit=' + String(safeLimit);
}

export function runsToFallbackNotifications(raw: Record<string, Object>): NotificationRecord[] {
  const rows = selectRawScheduleRunRows(raw);
  const out: NotificationRecord[] = [];
  for (let i = 0; i < rows.length; i += 1) {
    const item = rows[i];
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = item as Record<string, Object>;
    const id = trimmed(str(rec, 'id')) || trimmed(str(rec, 'run_id'));
    if (
      !id ||
      boolOpt(rec, 'owner_skipped') === true ||
      boolOpt(rec, 'quiet') === true ||
      boolOpt(rec, 'condition_skipped') === true ||
      boolOpt(rec, 'ended') === true
    ) {
      continue;
    }
    const rawPhase = trimmed(str(rec, 'phase'));
    const deliveryUnknown = boolOpt(rec, 'delivery_unknown') === true;
    const runStatus = trimmed(str(rec, 'status')) || trimmed(str(rec, 'run_status'));
    const hasPhaseInfo = !!rawPhase || deliveryUnknown;
    const runPhase = decodeScheduledRunPhase(rawPhase, runStatus, {
      deliveryUnknown,
      quiet: boolOpt(rec, 'quiet') === true
    });
    const sessionId = trimmed(str(rec, 'session_id'));
    const originMachineId = trimmed(str(rec, 'origin_machine_id'));
    const originSessionId = trimmed(str(rec, 'origin_session_id'));
    if (
      !sessionId &&
      !(originMachineId && originSessionId) &&
      runStatus !== 'failed' &&
      runPhase !== 'failed' &&
      runPhase !== 'accepted' &&
      runPhase !== 'running' &&
      runPhase !== 'unconfirmed' &&
      runPhase !== 'unknown'
    ) {
      continue;
    }
    const at =
      trimmed(str(rec, 'last_phase_at')) ||
      trimmed(str(rec, 'at')) ||
      trimmed(str(rec, 'due')) ||
      trimmed(str(rec, 'ended_at')) ||
      trimmed(str(rec, 'started_at'));
    const taskTitle = trimmed(str(rec, 'title')) || trimmed(str(rec, 'task_title'));
    const body = trimmed(str(rec, 'error')) || trimmed(str(rec, 'summary')) || trimmed(str(rec, 'body'));
    const taskId = trimmed(str(rec, 'ref_id')) || trimmed(str(rec, 'task_id'));
    const effectiveRunStatus =
      deliveryUnknown || (runStatus === 'ok' && hasPhaseInfo && runPhase !== 'succeeded') ? '' : runStatus;
    out.push({
      id: `run:${id}`,
      kind: 'routine_push',
      source: 'schedule_run',
      title: taskTitle,
      body: body || undefined,
      at,
      machine_id: str(rec, 'machine_id'),
      session_id: sessionId || undefined,
      origin_machine_id: originMachineId || undefined,
      origin_session_id: originSessionId || undefined,
      delivery_unknown: deliveryUnknown || undefined,
      todo_id: str(rec, 'todo_id'),
      task_id: taskId || undefined,
      task_title: taskTitle || undefined,
      run_id: id,
      run_status: effectiveRunStatus,
      run_phase: hasPhaseInfo ? runPhase : undefined,
      ack: { state: 'unhandled' }
    });
  }
  return out;
}

function asObjRecord(raw: Object | undefined | null): Record<string, Object> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  return raw as Record<string, Object>;
}

function parseQuestionList(raw: Object | undefined | null): InteractionQuestionWire[] {
  if (!Array.isArray(raw)) return [];
  const out: InteractionQuestionWire[] = [];
  for (let i = 0; i < raw.length; i += 1) {
    const item = asObjRecord(raw[i] as Object);
    if (!item) continue;
    out.push({
      id: str(item, 'id'),
      header: str(item, 'header'),
      question: str(item, 'question'),
      is_other: boolOpt(item, 'is_other')
    });
  }
  return out;
}

export function parseInteractionHistoryRecord(raw: Object | undefined | null): InteractionHistoryRecord | null {
  const envelope = asObjRecord(raw);
  if (!envelope) return null;
  const ix = asObjRecord(envelope['interaction']) ?? envelope;
  const id = trimmed(str(ix, 'id')) || trimmed(str(envelope, 'id'));
  if (!id) return null;

  const toolInputRaw = ix['tool_input'];
  let toolInput: Record<string, Object> | string | undefined;
  if (typeof toolInputRaw === 'string') {
    toolInput = toolInputRaw;
  } else {
    toolInput = asObjRecord(toolInputRaw);
  }

  const rawVia = envelope['answered_via'] ?? ix['answered_via'];
  const answeredVia = parseAnsweredVia(rawVia as Object | undefined);

  return {
    id,
    machine_id: trimmed(str(ix, 'machine_id')) || trimmed(str(envelope, 'machine_id')),
    session_id: trimmed(str(ix, 'session_id')) || trimmed(str(envelope, 'session_id')),
    session_title: str(ix, 'session_title') ?? str(envelope, 'session_title'),
    todo_id: str(ix, 'todo_id') ?? str(envelope, 'todo_id'),
    kind: trimmed(str(ix, 'kind')) || 'question',
    title: str(ix, 'title'),
    summary: str(ix, 'summary'),
    tool_name: str(ix, 'tool_name'),
    tool_input: toolInput,
    questions: parseQuestionList(ix['questions']),
    elicitation: asObjRecord(ix['elicitation']),
    created_at: trimmed(str(ix, 'created_at')) || trimmed(str(envelope, 'created_at')),
    status: trimmed(str(envelope, 'status')) || trimmed(str(ix, 'status')) || 'resolved',
    resolution: asObjRecord(envelope['resolution']) ?? asObjRecord(ix['resolution']),
    resolved_at: trimmed(str(envelope, 'resolved_at')) || trimmed(str(ix, 'resolved_at')) || undefined,
    ended_by: trimmed(str(envelope, 'ended_by')) || trimmed(str(ix, 'ended_by')) || undefined,
    answered_via: answeredVia
  };
}

export function parseInteractionHistoryResponse(raw: Record<string, Object>): InteractionHistoryRecord[] {
  const list = Array.isArray(raw['interactions']) ? (raw['interactions'] as Object[]) : [];
  const out: InteractionHistoryRecord[] = [];
  for (let i = 0; i < list.length; i += 1) {
    const parsed = parseInteractionHistoryRecord(list[i]);
    if (parsed) out.push(parsed);
  }
  return out;
}

export function formatRawToolRequest(
  toolName: string | undefined,
  toolInput: Record<string, Object> | string | undefined
): string {
  const head = trimmed(toolName);
  let body = '';
  if (typeof toolInput === 'string') {
    body = toolInput.trim();
  } else if (toolInput) {
    try {
      body = JSON.stringify(toolInput, null, 2);
    } catch {
      body = '';
    }
  }
  if (head && body) return `${head}\n${body}`;
  return head || body;
}

function formatAnswerValue(val: Object | undefined): string {
  if (val === undefined || val === null) return '';
  if (typeof val === 'string') return oneLine(val);
  if (typeof val === 'number' || typeof val === 'boolean') return String(val);
  if (Array.isArray(val)) {
    const parts: string[] = [];
    for (let i = 0; i < val.length; i += 1) {
      const s = formatAnswerValue(val[i] as Object);
      if (s) parts.push(s);
    }
    return parts.join(', ');
  }
  return '';
}

function questionNames(questions: readonly InteractionQuestionWire[]): string {
  const labels: string[] = [];
  for (let i = 0; i < questions.length; i += 1) {
    const label = oneLine(questions[i].header) || oneLine(questions[i].question);
    if (label && labels.indexOf(label) < 0) labels.push(label);
  }
  return labels.join(' · ');
}

function extractAnswersFromResolution(
  ix: InteractionHistoryRecord
): HistoryAnswerPair[] {
  const resolution = ix.resolution;
  if (!resolution) return [];
  const answersObj = asObjRecord(resolution['answers']);
  const optionVal = oneLine(str(resolution, 'option'));
  const reasonVal = oneLine(str(resolution, 'reason'));
  const out: HistoryAnswerPair[] = [];

  if (ix.questions.length > 0 && answersObj) {
    const used = new Set<string>();
    for (let i = 0; i < ix.questions.length; i += 1) {
      const q = ix.questions[i];
      const header = oneLine(q.header);
      const qText = oneLine(q.question);
      const label = header || qText || `Q${i + 1}`;
      const candidates = [trimmed(q.question), trimmed(q.header), trimmed(q.id), String(i)];
      let answer = '';
      for (let c = 0; c < candidates.length; c += 1) {
        const key = candidates[c];
        if (!key || used.has(key)) continue;
        const val = formatAnswerValue(answersObj[key]);
        if (val) {
          used.add(key);
          answer = val;
          break;
        }
      }
      if (!answer && out.length === 0 && optionVal) {
        answer = optionVal;
      }
      out.push(answer ? { label, answer } : { label });
    }
    const extraKeys = Object.keys(answersObj);
    for (let i = 0; i < extraKeys.length; i += 1) {
      const k = extraKeys[i];
      if (used.has(k)) continue;
      const val = formatAnswerValue(answersObj[k]);
      if (val) out.push({ label: k, answer: val });
    }
    return out;
  }

  if (answersObj) {
    const keys = Object.keys(answersObj);
    for (let i = 0; i < keys.length; i += 1) {
      const k = keys[i];
      const val = formatAnswerValue(answersObj[k]);
      if (val) out.push({ label: k, answer: val });
    }
    if (out.length > 0) return out;
  }

  const single =
    optionVal ||
    reasonVal ||
    oneLine(str(resolution, 'answer')) ||
    oneLine(str(resolution, 'choice')) ||
    oneLine(str(resolution, 'free_text'));
  if (single && ix.questions.length === 1) {
    const label = oneLine(ix.questions[0].header) || oneLine(ix.questions[0].question);
    out.push({ label: label || 'Answer', answer: single });
  } else if (single && ix.kind === 'question') {
    out.push({ label: oneLine(ix.title) || 'Answer', answer: single });
  }
  return out;
}

function isSameMainChat(
  sessionId: string,
  machineId: string,
  mainSessionId: string,
  mainMachineId: string
): boolean {
  if (!sessionId || !mainSessionId || sessionId !== mainSessionId) return false;
  if (!machineId || !mainMachineId) return true;
  return machineId === mainMachineId;
}

function resolveSessionSource(
  sessionId: string,
  machineId: string,
  explicitTitle: string | undefined,
  sessionTitleById: ReadonlyMap<string, string> | undefined,
  mainSessionId: string,
  mainMachineId: string
): { label: string; isMainChat: boolean } {
  const cleanTitle = oneLine(explicitTitle) || (sessionId && sessionTitleById ? oneLine(sessionTitleById.get(sessionId)) : '');
  const mainChat = isSameMainChat(sessionId, machineId, mainSessionId, mainMachineId);
  return {
    label: mainChat ? '' : cleanTitle,
    isMainChat: mainChat
  };
}

function extractInteractionIdFromRelatedKey(relatedKey: string | undefined): string {
  const clean = trimmed(relatedKey);
  if (!clean.startsWith('interaction:')) return '';
  const rest = clean.slice('interaction:'.length);
  const at = rest.indexOf('@');
  const colon = rest.indexOf(':');
  let cut = rest.length;
  if (at >= 0) cut = Math.min(cut, at);
  if (colon >= 0) cut = Math.min(cut, colon);
  return trimmed(rest.slice(0, cut));
}

function interactionToHistoryItem(
  ix: InteractionHistoryRecord,
  defaultMachineId: string,
  mainSessionId: string,
  mainMachineId: string,
  sessionTitleById: ReadonlyMap<string, string> | undefined,
  locale: string,
  translate?: (key: string) => string
): UnifiedHistoryItem | null {
  const status = ix.status.toLowerCase();
  if (status === 'pending' || status === 'open') return null;

  const at = ix.resolved_at || ix.created_at;
  const timestampMs = parseTimeMs(at);
  if (!Number.isFinite(timestampMs)) return null;

  const machineId = ix.machine_id || defaultMachineId;
  const resolution = ix.resolution;
  const isPermission = ix.kind === 'permission';
  const toolName = trimmed(ix.tool_name);
  const hubSummary = oneLine(ix.summary) || oneLine(ix.title);
  const cmd = extractPermissionCommand(ix.tool_input);

  let title = '';
  let untitledFallbackKey = 'history_untitled_interaction';
  if (isPermission) {
    title = resolvePermissionCardTitle(hubSummary, toolName, ix.tool_input, translate, locale);
  } else {
    const names = questionNames(ix.questions);
    title = names || hubSummary;
    if (!title) {
      if (ix.kind === 'plan') untitledFallbackKey = 'history_untitled_plan';
      else if (ix.kind === 'form') untitledFallbackKey = 'history_untitled_form';
      else if (ix.kind === 'link') untitledFallbackKey = 'history_untitled_link';
    }
  }

  let summary = '';
  if (ix.questions.length > 1) {
    summary = '';
  } else if (isPermission) {
    const inputObj = typeof ix.tool_input === 'object' && ix.tool_input && !Array.isArray(ix.tool_input)
      ? ix.tool_input as Record<string, Object>
      : undefined;
    let detailSummary = cmd;
    if (!detailSummary && inputObj) {
      const summaryKeys = ['command', 'description', 'file_path', 'path', 'url', 'prompt'];
      for (let i = 0; i < summaryKeys.length; i += 1) {
        const v = oneLine(str(inputObj, summaryKeys[i]));
        if (v) {
          detailSummary = v;
          break;
        }
      }
    }
    summary = detailSummary && detailSummary !== title
      ? detailSummary
      : (hubSummary && hubSummary !== title && hubSummary !== toolName ? hubSummary : '');
  } else {
    const qBody = ix.questions.length === 1 ? oneLine(ix.questions[0].question) : '';
    if (qBody && qBody !== title) {
      summary = qBody;
    } else if (hubSummary && hubSummary !== title) {
      summary = hubSummary;
    } else if (ix.elicitation) {
      summary = oneLine(str(ix.elicitation, 'message')) || oneLine(str(ix.elicitation, 'url'));
    }
  }

  const answers = extractAnswersFromResolution(ix);
  let outcomeKind: HistoryOutcomeKind | undefined;
  let outcomeInline = '';
  const answeredBy = trimmed(resolution ? str(resolution, 'answered_by') : '').toLowerCase();
  const answeredByAssistant = answeredBy === 'assistant' || ix.ended_by === 'assistant';
  const cancel = Boolean(resolution && boolOpt(resolution, 'cancel') === true);
  const dismiss = Boolean(resolution && boolOpt(resolution, 'dismiss') === true);
  const allowOpt = resolution ? boolOpt(resolution, 'allow') : undefined;
  const optionVal = oneLine(resolution ? str(resolution, 'option') : '');
  const reasonVal = oneLine(resolution ? str(resolution, 'reason') : '');
  const hasAnswerPairs = answers.some((a: HistoryAnswerPair) => Boolean(a.answer));

  if (status === 'expired') {
    outcomeKind = 'expired';
  } else if (status === 'cancelled' || status === 'canceled' || cancel) {
    outcomeKind = 'cancelled';
  } else if (dismiss) {
    outcomeKind = 'dismissed';
    if (reasonVal) outcomeInline = reasonVal;
  } else if (optionVal || hasAnswerPairs || reasonVal) {
    if (optionVal) {
      outcomeInline = optionVal;
    } else if (answers.length === 1 && answers[0].answer) {
      outcomeInline = answers[0].answer;
    } else if (!hasAnswerPairs && reasonVal) {
      outcomeInline = reasonVal;
    }
  } else if (typeof allowOpt === 'boolean' && !answeredBy) {
    outcomeKind = allowOpt ? 'allowed' : 'declined';
  } else {
    outcomeKind = 'resolved';
  }

  const stateKind: 'answered' | 'answered_by_assistant' | undefined =
    outcomeKind === 'expired' || outcomeKind === 'cancelled' || outcomeKind === 'dismissed'
      ? undefined
      : answeredByAssistant
        ? 'answered_by_assistant'
        : 'answered';

  const sourceInfo = resolveSessionSource(
    ix.session_id,
    machineId,
    ix.session_title,
    sessionTitleById,
    mainSessionId,
    mainMachineId
  );

  const link: HistoryPrimaryLink | undefined = ix.session_id && machineId
    ? {
        kind: 'session',
        machineId,
        sessionId: ix.session_id,
        label: sourceInfo.label || undefined
      }
    : undefined;

  const todoId = trimmed(ix.todo_id);
  const secondaryLink: HistoryPrimaryLink | undefined = todoId
    ? { kind: 'todo', todoId }
    : undefined;

  const raw = isPermission ? formatRawToolRequest(toolName, ix.tool_input) : '';

  return {
    id: `ix:${ix.id}`,
    kind: 'interaction',
    title,
    untitledFallbackKey,
    summary,
    at,
    timestampMs,
    held: false,
    heldReason: '',
    heldReasonKey: '',
    runStatus: '',
    stateKind,
    outcomeKind,
    outcomeInline: outcomeInline || undefined,
    answeredVia: ix.answered_via,
    sourceLabel: sourceInfo.label,
    sourceIsMainChat: sourceInfo.isMainChat,
    machineId: machineId || undefined,
    sessionId: ix.session_id || undefined,
    todoId: todoId || undefined,
    interactionKind: ix.kind,
    answers: answers.length > 0 ? answers : undefined,
    raw: raw || undefined,
    extraLines: [],
    link: link ?? secondaryLink,
    secondaryLink: link ? secondaryLink : undefined
  };
}

function decisionFromTodo(
  rawTodo: Record<string, Object>,
  defaultMachineId: string,
  pendingIds: ReadonlySet<string>,
  sessionTitleById?: ReadonlyMap<string, string>
): UnifiedHistoryItem | null {
  const id = trimmed(str(rawTodo, 'id'));
  if (!id || pendingIds.has(id) || pendingIds.has(`todo:${id}`) || pendingIds.has(`decision:${id}`)) return null;

  const supObj = asObjRecord(rawTodo['supervision']);
  const askObj = asObjRecord(rawTodo['ask']);
  const decisionReviewObj = asObjRecord(rawTodo['decision_review']);
  const viewObj = asObjRecord(rawTodo['view']);

  const doneAt = trimmed(str(rawTodo, 'done_at'));
  const cancelledAt = trimmed(str(rawTodo, 'cancelled_at'));
  const rawStatus = trimmed(str(rawTodo, 'status')).toLowerCase();
  const isCancelled = Boolean(cancelledAt) || rawStatus === 'cancelled';
  const dismissalId = trimmed(decisionReviewObj ? str(decisionReviewObj, 'dismissal_id') : '');
  const reviewAt = trimmed(decisionReviewObj ? str(decisionReviewObj, 'review_at') : '');

  const reviewState = trimmed(supObj ? str(supObj, 'state') : '').toLowerCase();
  const askOutcome = trimmed(askObj ? str(askObj, 'outcome') : '').toLowerCase();
  const askAt = trimmed(askObj ? str(askObj, 'asked_at') : '');
  const forBriefing = askObj ? boolOpt(askObj, 'for_briefing') === true : false;
  const viewSection = trimmed(viewObj ? str(viewObj, 'section') : '');
  const viewReason = trimmed(viewObj ? str(viewObj, 'reason') : '');

  const reviewsRaw = supObj && Array.isArray(supObj['reviews']) ? (supObj['reviews'] as Object[]) : [];
  let hasNeedsUserReview = false;
  let lastNeedsUserReview: Record<string, Object> | undefined;
  let latestReview: Record<string, Object> | undefined;
  for (let i = 0; i < reviewsRaw.length; i += 1) {
    const rev = asObjRecord(reviewsRaw[i]);
    if (!rev) continue;
    latestReview = rev;
    if (trimmed(str(rev, 'verdict')).toLowerCase() === 'needs_user') {
      hasNeedsUserReview = true;
      lastNeedsUserReview = rev;
    }
  }

  const latestReviewAt = latestReview ? trimmed(str(latestReview, 'at')) : '';
  const isDismissed = Boolean(dismissalId) && (!latestReviewAt || reviewAt === latestReviewAt);

  // Open waiting decisions stay in Needs You / Inbox, never in History.
  if (!doneAt && !isCancelled && !isDismissed) {
    const waitingNeed =
      reviewState === 'needs_user' ||
      ((askOutcome === 'decide' || askOutcome === 'cannot') && !forBriefing) ||
      (viewSection === 'needs_you' && viewReason !== 'agent_asks');
    if (waitingNeed) return null;
  }

  const hadDecisionPoint =
    hasNeedsUserReview ||
    Boolean(dismissalId) ||
    (Boolean(askAt) && (askOutcome === 'decide' || askOutcome === 'cannot'));
  const movedOn =
    Boolean(doneAt) ||
    isCancelled ||
    isDismissed ||
    (reviewState !== 'needs_user' && (reviewsRaw.length > 0 || Boolean(reviewAt)));

  if (!hadDecisionPoint || !movedOn) return null;

  const at =
    latestReviewAt ||
    doneAt ||
    cancelledAt ||
    reviewAt ||
    trimmed(str(rawTodo, 'updated_at')) ||
    trimmed(str(rawTodo, 'created_at'));
  const timestampMs = parseTimeMs(at);
  if (!Number.isFinite(timestampMs)) return null;

  const latestVerdict = latestReview ? trimmed(str(latestReview, 'verdict')).toLowerCase() : '';
  let outcomeKind: HistoryOutcomeKind = 'resolved';
  if (isCancelled) outcomeKind = 'cancelled';
  else if (latestVerdict === 'accepted' || reviewState === 'accepted') outcomeKind = 'accepted';
  else if (latestVerdict === 'rework' || reviewState === 'rework') outcomeKind = 'rework';
  else if (doneAt) outcomeKind = 'done';
  else if (isDismissed) outcomeKind = 'dismissed';
  else if (reviewState === 'pending_review' || reviewState === 'user_check' || reviewState === 'parked' || reviewState === 'ongoing') {
    outcomeKind = 'ongoing';
  }

  const title = oneLine(str(rawTodo, 'title')) || oneLine(str(rawTodo, 'text'));
  if (!title) return null;

  const summary =
    oneLine(lastNeedsUserReview ? str(lastNeedsUserReview, 'reason') : '') ||
    oneLine(lastNeedsUserReview ? str(lastNeedsUserReview, 'note') : '') ||
    oneLine(latestReview ? str(latestReview, 'note') : '') ||
    oneLine(latestReview ? str(latestReview, 'reason') : '') ||
    oneLine(askObj ? str(askObj, 'prompt') : '') ||
    oneLine(supObj ? str(supObj, 'summary') : '');

  const rawOrigin = rawTodo['origin'];
  let originSession = '';
  let originMachine = defaultMachineId;
  if (typeof rawOrigin === 'string') {
    originSession = trimmed(rawOrigin);
  } else {
    const originObj = asObjRecord(rawOrigin);
    if (originObj) {
      originSession = trimmed(str(originObj, 'session_id'));
      originMachine = trimmed(str(originObj, 'machine_id')) || defaultMachineId;
    }
  }

  const directionId =
    trimmed(str(rawTodo, 'effective_direction_id')) ||
    trimmed(str(rawTodo, 'direction_id')) ||
    trimmed(supObj ? str(supObj, 'supervisor') : '') ||
    originSession;
  const resolvedDirectionName = directionId && sessionTitleById ? oneLine(sessionTitleById.get(directionId)) : '';
  const sourceLabel =
    oneLine(str(rawTodo, 'effective_direction_name')) ||
    resolvedDirectionName ||
    oneLine(str(rawTodo, 'direction_name')) ||
    oneLine(str(rawTodo, 'space'));

  const primaryLink: HistoryPrimaryLink = { kind: 'todo', todoId: id };
  const secondaryLink: HistoryPrimaryLink | undefined = originSession
    ? { kind: 'session', machineId: originMachine, sessionId: originSession }
    : undefined;

  return {
    id: `todo:${id}`,
    kind: 'needs_user',
    title,
    untitledFallbackKey: 'history_untitled_notification',
    summary,
    at,
    timestampMs,
    held: false,
    heldReason: '',
    heldReasonKey: '',
    runStatus: '',
    outcomeKind,
    sourceLabel,
    sourceIsMainChat: false,
    machineId: originMachine || undefined,
    sessionId: originSession || undefined,
    todoId: id,
    extraLines: [],
    link: primaryLink,
    secondaryLink
  };
}

function destinationToHistoryLink(
  dest: AssistantNotificationDestination | null
): HistoryPrimaryLink | undefined {
  if (!dest) return undefined;
  if (dest.kind === 'session') {
    return { kind: 'session', machineId: dest.machineId, sessionId: dest.sessionId };
  }
  if (dest.kind === 'todo') {
    return { kind: 'todo', todoId: dest.todoId };
  }
  if (dest.kind === 'task_run') {
    return { kind: 'task_run', taskId: dest.taskId, runId: dest.runId };
  }
  if (dest.kind === 'url') {
    return { kind: 'url', url: dest.url };
  }
  return undefined;
}

function notificationEntryToHistoryItem(
  entry: AssistantNotificationEntry,
  mainSessionId: string,
  mainMachineId: string,
  sessionTitleById: ReadonlyMap<string, string> | undefined
): UnifiedHistoryItem | null {
  const rec = entry.record;
  const rawKind = trimmed(rec?.kind).toLowerCase();

  if (rawKind === 'needs_user' || rawKind === 'interaction') {
    if (!entry.isHandled) return null;
  }

  let kind: UnifiedHistoryRecordKind = 'notify_user';
  if (rawKind === 'routine_push') kind = 'routine_push';
  else if (rawKind === 'needs_user') kind = 'needs_user';
  else if (rawKind === 'interaction') kind = 'interaction';

  const rawAt = trimmed(rec?.at) || trimmed(entry.intercept?.at);
  const parsedMs = Number.isFinite(entry.timestampMs) ? entry.timestampMs : parseTimeMs(rawAt);
  const timestampMs = Number.isFinite(parsedMs) ? parsedMs : Number.NEGATIVE_INFINITY;
  const at = rawAt || (Number.isFinite(parsedMs) ? new Date(parsedMs).toISOString() : '');

  const sessionId = trimmed(rec?.session_id) || trimmed(entry.intercept?.session_id);
  const machineId = trimmed(rec?.machine_id) || trimmed(entry.intercept?.machine_id);
  const taskLabel = trimmed(rec?.task_title);
  const sourceInfo = resolveSessionSource(
    sessionId,
    machineId,
    trimmed(rec?.conversation_title) || taskLabel || entry.sourceLabel,
    sessionTitleById,
    mainSessionId,
    mainMachineId
  );

  const link = destinationToHistoryLink(entry.destination);
  const held = entry.heldReasonKey.length > 0;
  const heldReason = trimmed(rec?.held_reason) || trimmed(entry.intercept?.reason);

  return {
    id: entry.id,
    kind,
    title: entry.title,
    untitledFallbackKey: kind === 'routine_push' ? 'history_untitled_routine' : 'history_untitled_notification',
    summary: entry.summary,
    at,
    timestampMs,
    held,
    heldReason,
    heldReasonKey: entry.heldReasonKey,
    runStatus: entry.runStatus,
    runPhase: entry.runPhase,
    deliveryBadge: entry.deliveryBadge,
    fallbackBadge: entry.fallbackBadge,
    outcomeKind: rawKind === 'needs_user' || rawKind === 'interaction' ? 'resolved' : undefined,
    sourceLabel: taskLabel || sourceInfo.label || entry.sourceLabel,
    sourceIsMainChat: sourceInfo.isMainChat,
    machineId: machineId || undefined,
    sessionId: sessionId || undefined,
    todoId: trimmed(rec?.todo_id) || trimmed(entry.intercept?.todo_id) || undefined,
    taskId: trimmed(rec?.task_id) || undefined,
    runId: trimmed(rec?.run_id) || undefined,
    extraLines: entry.extraLines,
    recordingId: entry.recordingId,
    link,
    notificationId: rec?.id
  };
}

export function sortUnifiedHistoryItems(items: readonly UnifiedHistoryItem[]): UnifiedHistoryItem[] {
  return items.slice().sort((a: UnifiedHistoryItem, b: UnifiedHistoryItem) => {
    if (a.timestampMs !== b.timestampMs) return b.timestampMs - a.timestampMs;
    if (a.id === b.id) return 0;
    return a.id > b.id ? -1 : 1;
  });
}

/** Merge all 4 History sources into a single deduped, sorted list with open waiting items excluded. */
export function buildUnifiedHistoryItems(input: BuildUnifiedHistoryInput): UnifiedHistoryItem[] {
  const defaultMachineId = trimmed(input.defaultMachineId);
  const mainSessionId = trimmed(input.mainSessionId);
  const mainMachineId = trimmed(input.mainMachineId) || defaultMachineId;
  const pendingIds = input.pendingIds ?? new Set<string>();
  const locale = input.locale ?? 'en';

  const out: UnifiedHistoryItem[] = [];
  const seenIds = new Set<string>();
  const seenIxIds = new Set<string>();
  const seenDecisionTodoIds = new Set<string>();

  const interactions = input.interactions ?? [];
  for (let i = 0; i < interactions.length; i += 1) {
    const ix = interactions[i];
    if (!ix.id || pendingIds.has(ix.id) || pendingIds.has(`ix:${ix.id}`) || seenIxIds.has(ix.id)) continue;
    const item = interactionToHistoryItem(
      ix,
      defaultMachineId,
      mainSessionId,
      mainMachineId,
      input.sessionTitleById,
      locale,
      input.translate
    );
    if (!item || seenIds.has(item.id)) continue;
    seenIxIds.add(ix.id);
    seenIds.add(item.id);
    out.push(item);
  }

  const todos = input.todos ?? [];
  for (let i = 0; i < todos.length; i += 1) {
    const item = decisionFromTodo(todos[i], defaultMachineId, pendingIds, input.sessionTitleById);
    if (!item || seenIds.has(item.id)) continue;
    if (item.todoId) seenDecisionTodoIds.add(item.todoId);
    seenIds.add(item.id);
    out.push(item);
  }

  for (let i = 0; i < input.entries.length; i += 1) {
    const entry = input.entries[i];
    const rec = entry.record;
    if (pendingIds.has(entry.id) || (rec && pendingIds.has(rec.id))) continue;
    const entryTodoId = trimmed(rec?.todo_id) || relatedTodoId(rec?.related_key) ||
      trimmed(entry.intercept?.todo_id) || relatedTodoId(entry.intercept?.related_key);
    if (rec && entryTodoId) {
      const k = trimmed(rec.kind).toLowerCase();
      if (
        k === 'needs_user' &&
        (pendingIds.has(entryTodoId) ||
          pendingIds.has(`todo:${entryTodoId}`) ||
          pendingIds.has(`decision:${entryTodoId}`) ||
          seenDecisionTodoIds.has(entryTodoId))
      ) {
        continue;
      }
    }
    const relatedIx = extractInteractionIdFromRelatedKey(rec?.related_key ?? entry.intercept?.related_key);
    if (relatedIx && (seenIxIds.has(relatedIx) || pendingIds.has(relatedIx) || pendingIds.has(`ix:${relatedIx}`))) {
      continue;
    }

    const item = notificationEntryToHistoryItem(entry, mainSessionId, mainMachineId, input.sessionTitleById);
    if (!item || seenIds.has(item.id)) continue;
    seenIds.add(item.id);
    out.push(item);
  }

  return sortUnifiedHistoryItems(out);
}
