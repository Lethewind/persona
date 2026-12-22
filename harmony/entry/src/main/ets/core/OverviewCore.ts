/**
 * Pure TypeScript Morning Overview parsers, aggregators, and read-only view models,
 * aligned with iOS (`OverviewSummary.swift`, `OverviewModel.swift`, #262ed9f0fd)
 * and Web (`views/overview/digest/*`, `views/overview/attention/*`).
 *
 * Strictly zero ArkUI / `@kit.*` dependencies and strictly read-only guarantees
 * (opening Overview never constructs write requests or triggers `POST .../today`).
 */

import {
  computeResourcesFleetSummary,
  createDemoResourcesSnapshot,
  selectTightestQuotaSummary
} from './ResourcesCore';
import type {
  ResourcesFleetException,
  ResourcesFleetMachineInput,
  ResourcesFleetSummary,
  ResourcesQuotaAccountInput,
  ResourcesQuotaTileSummary
} from './ResourcesCore';
import { evaluateResourcesTodaySummary } from './TokenUsage';
import type {
  ResourcesTodaySummary,
  UsageHoursResponse
} from './TokenUsage';
import { resolveTaskLastOutcome } from './ScheduledRunOutcomes';
import type { ScheduledRunPhase } from './ScheduledRunOutcomes';

export type OverviewGreetingPeriod = 'morning' | 'afternoon' | 'evening';

function asObj(value: Object | null | undefined): Record<string, Object> | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
  return value as Record<string, Object>;
}

function asText(value: Object | null | undefined, fallback: string = ''): string {
  if (typeof value === 'string') return value;
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  return fallback;
}

function asNum(value: Object | null | undefined, fallback: number = 0): number {
  if (typeof value === 'number' && Number.isFinite(value)) return value;
  if (typeof value === 'string' && value.trim()) {
    const parsed = Number(value.trim());
    if (Number.isFinite(parsed)) return parsed;
  }
  return fallback;
}

function asNonNegInt(value: Object | null | undefined): number {
  return Math.max(0, Math.round(asNum(value, 0)));
}

function asStringArray(value: Object | null | undefined): string[] {
  if (!Array.isArray(value)) return [];
  const out: string[] = [];
  for (const item of value as Object[]) {
    if (typeof item === 'string' && item.trim()) out.push(item.trim());
  }
  return out;
}

export function greetingPeriodForHour(hour: number): OverviewGreetingPeriod {
  if (hour < 12) return 'morning';
  if (hour < 18) return 'afternoon';
  return 'evening';
}

export function isOverviewEndpointUnsupportedStatus(status: number): boolean {
  return status === 404 || status === 405;
}

export interface OverviewComputersTileSummary {
  readonly fleet: ResourcesFleetSummary;
  readonly cpuTrend: number[];
  readonly previewExceptions: ResourcesFleetException[];
}

export interface FleetCpuTrendSeries {
  readonly cores: number;
  readonly samples: readonly number[];
}

export function normalizeCpuTrendSamples(raw: Object | null | undefined, limit: number = 24): number[] {
  let arr: Object[] = [];
  if (Array.isArray(raw)) {
    arr = raw as Object[];
  } else {
    const root = asObj(raw);
    if (!root) return [];
    if (Array.isArray(root['points'])) arr = root['points'] as Object[];
    else if (Array.isArray(root['samples'])) arr = root['samples'] as Object[];
  }
  const values: number[] = [];
  for (const entry of arr) {
    const obj = asObj(entry);
    if (!obj) continue;
    const cpuObj = asObj(obj['cpu']);
    const pct = cpuObj?.['percent'] !== undefined
      ? asNum(cpuObj['percent'], Number.NaN)
      : asNum(obj['cpu_percent'] ?? obj['cpu'], Number.NaN);
    if (Number.isFinite(pct)) {
      values.push(Math.max(0, Math.min(100, pct)));
    }
  }
  if (!values.length) return [];
  const sliced = values.slice(Math.max(0, values.length - Math.max(1, limit)));
  return sliced.map((v: number) => Math.max(0, Math.min(1, v / 100)));
}

/**
 * Computes a core-weighted fleet CPU trend across multiple online hosts/owners.
 * Series are right-aligned (most recent bucket at the tail) so machines with shorter retention
 * still contribute accurately to the most recent hours.
 */
export function aggregateFleetCpuTrend(
  seriesList: readonly FleetCpuTrendSeries[],
  limit: number = 24
): number[] {
  const nonEmpty = seriesList.filter((s: FleetCpuTrendSeries) => s.samples.length > 0);
  if (nonEmpty.length === 0) return [];
  let maxLen = 0;
  for (const s of nonEmpty) {
    if (s.samples.length > maxLen) maxLen = s.samples.length;
  }
  const len = Math.min(Math.max(1, limit), maxLen);
  const out: number[] = [];
  for (let idx = 0; idx < len; idx++) {
    const offsetFromEnd = len - 1 - idx;
    let weightedSum = 0;
    let totalCores = 0;
    for (const s of nonEmpty) {
      const sIdx = s.samples.length - 1 - offsetFromEnd;
      if (sIdx < 0) continue;
      const cores = Math.max(1, s.cores);
      weightedSum += Math.max(0, Math.min(1, s.samples[sIdx])) * cores;
      totalCores += cores;
    }
    out.push(totalCores > 0 ? weightedSum / totalCores : 0);
  }
  return out;
}

export function buildOverviewComputersSummary(
  machines: readonly ResourcesFleetMachineInput[],
  cpuTrend: readonly number[] = []
): OverviewComputersTileSummary {
  const fleet = computeResourcesFleetSummary(machines);
  return {
    fleet,
    cpuTrend: cpuTrend.slice(),
    previewExceptions: fleet.exceptions.slice(0, 2)
  };
}

export interface OverviewTokensTileSummary {
  readonly today: ResourcesTodaySummary;
  readonly tightestQuota: ResourcesQuotaTileSummary | null;
}

export function buildOverviewTokensSummary(
  hours: UsageHoursResponse | null | undefined,
  fleet: ResourcesFleetSummary,
  quotaAccounts: readonly ResourcesQuotaAccountInput[],
  nowMs: number = Date.now()
): OverviewTokensTileSummary {
  return {
    today: evaluateResourcesTodaySummary(hours, fleet.todayTokensTotal),
    tightestQuota: selectTightestQuotaSummary(quotaAccounts, nowMs)
  };
}

export type KBSegmentKind = 'docs' | 'meetings' | 'people' | 'topics' | 'projects' | 'events' | 'recordings' | 'chats';

export interface OverviewKnowledgeSegment {
  readonly kind: KBSegmentKind;
  readonly count: number;
  readonly share: number;
}

export interface OverviewKnowledgeSummary {
  readonly available: boolean;
  readonly degraded: boolean;
  readonly fromStatsEndpoint: boolean;
  readonly total: number;
  readonly diskBytes: number;
  readonly indexReady: boolean;
  readonly indexedAtMs: number | null;
  readonly segments: OverviewKnowledgeSegment[];
}

const KB_SEGMENT_ORDER: readonly KBSegmentKind[] = [
  'docs',
  'meetings',
  'people',
  'topics',
  'projects',
  'events',
  'recordings',
  'chats'
];

export function parseKBStatsResponse(raw: Object | null | undefined): OverviewKnowledgeSummary {
  const root = asObj(raw);
  if (!root) {
    return {
      available: false,
      degraded: false,
      fromStatsEndpoint: true,
      total: 0,
      diskBytes: 0,
      indexReady: false,
      indexedAtMs: null,
      segments: []
    };
  }
  const entries = asObj(root['entries']) ?? {};
  const counts: Record<string, number> = {};
  let sumKinds = 0;
  for (const k of KB_SEGMENT_ORDER) {
    const c = asNonNegInt(entries[k]);
    counts[k] = c;
    sumKinds += c;
  }
  const explicitTotal = asNonNegInt(entries['total']);
  const total = Math.max(explicitTotal, sumKinds);
  const denom = Math.max(1, sumKinds);
  const segments: OverviewKnowledgeSegment[] = [];
  for (const k of KB_SEGMENT_ORDER) {
    const c = counts[k] ?? 0;
    if (c > 0) {
      segments.push({ kind: k, count: c, share: c / denom });
    }
  }
  const disk = asObj(root['disk']);
  const search = asObj(root['search_index']);
  const updatedText = asText(search?.['updated_at']).trim();
  const updatedMs = updatedText ? Date.parse(updatedText) : Number.NaN;
  return {
    available: true,
    degraded: false,
    fromStatsEndpoint: true,
    total,
    diskBytes: asNonNegInt(disk?.['bytes']),
    indexReady: search?.['ready'] === true,
    indexedAtMs: Number.isFinite(updatedMs) ? updatedMs : null,
    segments
  };
}

export function buildFallbackKnowledgeSummary(kindCounts: Record<string, number>): OverviewKnowledgeSummary {
  let sum = 0;
  const counts: Record<string, number> = {};
  for (const k of KB_SEGMENT_ORDER) {
    const c = Math.max(0, Math.round(kindCounts[k] ?? 0));
    counts[k] = c;
    sum += c;
  }
  const denom = Math.max(1, sum);
  const segments: OverviewKnowledgeSegment[] = [];
  for (const k of KB_SEGMENT_ORDER) {
    const c = counts[k] ?? 0;
    if (c > 0) {
      segments.push({ kind: k, count: c, share: c / denom });
    }
  }
  return {
    available: true,
    degraded: true,
    fromStatsEndpoint: false,
    total: sum,
    diskBytes: 0,
    indexReady: false,
    indexedAtMs: null,
    segments
  };
}

export type OverviewNeedsYouKind = 'interaction' | 'todo';

export interface OverviewNeedsYouItem {
  readonly id: string;
  readonly kind: OverviewNeedsYouKind;
  readonly title: string;
  readonly subtitle: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly todoId: string;
  readonly urgent: boolean;
  readonly updatedAtMs: number;
}

export interface OverviewRawInteraction {
  readonly id: string;
  readonly title: string;
  readonly subtitle: string;
  readonly kind: string;
  readonly status: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly urgent: boolean;
  readonly displayOnly: boolean;
  readonly updatedAtMs: number;
}

export interface OverviewRawTodo {
  readonly id: string;
  readonly title: string;
  readonly subtitle: string;
  readonly status: string;
  readonly needsYou: boolean;
  readonly dueAtMs: number | null;
  readonly allDay: boolean;
  readonly updatedAtMs: number;
  readonly urgent: boolean;
}

export interface OverviewRawRoutine {
  readonly id: string;
  readonly title: string;
  readonly enabled: boolean;
  readonly nextRunAtMs: number | null;
  readonly lastPhase?: ScheduledRunPhase;
  readonly lastPhaseAt?: string;
}

export function buildOverviewNeedsYouItems(
  interactions: readonly OverviewRawInteraction[],
  todos: readonly OverviewRawTodo[],
  limit: number = 6
): OverviewNeedsYouItem[] {
  const out: OverviewNeedsYouItem[] = [];
  const seen = new Set<string>();

  for (const inter of interactions) {
    if (inter.displayOnly) continue;
    const status = inter.status.trim().toLowerCase();
    if (status === 'resolved' || status === 'done' || status === 'dismissed' || status === 'cancelled') continue;
    const dedup = 'inter:' + inter.id;
    if (!inter.id || seen.has(dedup)) continue;
    seen.add(dedup);
    out.push({
      id: dedup,
      kind: 'interaction',
      title: inter.title || 'Pending decision',
      subtitle: inter.subtitle,
      machineId: inter.machineId,
      sessionId: inter.sessionId,
      todoId: '',
      urgent: inter.urgent || inter.kind === 'approval' || inter.kind === 'permission',
      updatedAtMs: inter.updatedAtMs
    });
  }

  for (const t of todos) {
    const status = t.status.trim().toLowerCase();
    if (status === 'done' || status === 'cancelled' || status === 'archived') continue;
    if (!t.needsYou && status !== 'waiting_user' && status !== 'pending_review') continue;
    const dedup = 'todo:' + t.id;
    if (!t.id || seen.has(dedup)) continue;
    seen.add(dedup);
    out.push({
      id: dedup,
      kind: 'todo',
      title: t.title,
      subtitle: t.subtitle,
      machineId: '',
      sessionId: '',
      todoId: t.id,
      urgent: t.urgent,
      updatedAtMs: t.updatedAtMs
    });
  }

  out.sort((a: OverviewNeedsYouItem, b: OverviewNeedsYouItem) => {
    if (a.urgent !== b.urgent) return a.urgent ? -1 : 1;
    if (b.updatedAtMs !== a.updatedAtMs) return b.updatedAtMs - a.updatedAtMs;
    return a.title.localeCompare(b.title);
  });

  return limit > 0 ? out.slice(0, limit) : out;
}

export type OverviewScheduleSource = 'meeting' | 'todo' | 'routine';

export interface OverviewScheduleItem {
  readonly id: string;
  readonly source: OverviewScheduleSource;
  readonly title: string;
  readonly detail: string;
  readonly startMs: number | null;
  readonly endMs: number | null;
  readonly allDay: boolean;
  readonly ongoing: boolean;
  readonly targetId: string;
  readonly routineOutcomePhase?: ScheduledRunPhase;
}

export interface OverviewCalendarSummary {
  readonly nextEvent: OverviewScheduleItem | null;
  readonly ongoing: boolean;
  readonly upcomingCount: number;
  readonly clearSchedule: boolean;
  readonly timelineItems: OverviewScheduleItem[];
  readonly nowDividerIndex: number;
}

function isSameLocalDay(aMs: number, bMs: number): boolean {
  const a = new Date(aMs);
  const b = new Date(bMs);
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
}

export interface OverviewRawMeeting {
  readonly id: string;
  readonly title: string;
  readonly location: string;
  readonly startMs: number | null;
  readonly endMs: number | null;
  readonly allDay: boolean;
}

export function buildOverviewScheduleAndCalendar(
  meetings: readonly OverviewRawMeeting[],
  todos: readonly OverviewRawTodo[],
  routines: readonly OverviewRawRoutine[],
  nowMs: number = Date.now()
): OverviewCalendarSummary {
  const timed: OverviewScheduleItem[] = [];
  const allDayItems: OverviewScheduleItem[] = [];
  const seenIds = new Set<string>();

  for (const m of meetings) {
    const key = 'meeting:' + (m.id || m.title);
    if (seenIds.has(key) || !m.title.trim()) continue;
    seenIds.add(key);
    const startMs = m.startMs;
    const endMs = m.endMs !== null && startMs !== null ? Math.max(startMs, m.endMs) : m.endMs;
    const ongoing = !m.allDay && startMs !== null && startMs <= nowMs && (endMs === null ? nowMs - startMs < 3600_000 : nowMs < endMs);
    const item: OverviewScheduleItem = {
      id: key,
      source: 'meeting',
      title: m.title.trim(),
      detail: m.location.trim(),
      startMs,
      endMs,
      allDay: m.allDay,
      ongoing,
      targetId: m.id
    };
    if (m.allDay || startMs === null) {
      allDayItems.push(item);
    } else if (isSameLocalDay(startMs, nowMs) || ongoing) {
      timed.push(item);
    }
  }

  for (const t of todos) {
    const status = t.status.trim().toLowerCase();
    if (status === 'done' || status === 'cancelled' || status === 'archived') continue;
    if (t.dueAtMs === null) continue;
    if (!isSameLocalDay(t.dueAtMs, nowMs)) continue;
    const key = 'todo:' + t.id;
    if (seenIds.has(key) || !t.title.trim()) continue;
    seenIds.add(key);
    const item: OverviewScheduleItem = {
      id: key,
      source: 'todo',
      title: t.title.trim(),
      detail: t.subtitle.trim(),
      startMs: t.allDay ? null : t.dueAtMs,
      endMs: null,
      allDay: t.allDay,
      ongoing: false,
      targetId: t.id
    };
    if (item.allDay) allDayItems.push(item);
    else timed.push(item);
  }

  for (const r of routines) {
    if (!r.enabled || r.nextRunAtMs === null) continue;
    if (!isSameLocalDay(r.nextRunAtMs, nowMs)) continue;
    const key = 'routine:' + r.id;
    if (seenIds.has(key) || !r.title.trim()) continue;
    seenIds.add(key);
    timed.push({
      id: key,
      source: 'routine',
      title: r.title.trim(),
      detail: '',
      startMs: r.nextRunAtMs,
      endMs: null,
      allDay: false,
      ongoing: false,
      targetId: r.id,
      routineOutcomePhase: r.lastPhase
    });
  }

  timed.sort((a: OverviewScheduleItem, b: OverviewScheduleItem) => {
    const sa = a.startMs ?? 0;
    const sb = b.startMs ?? 0;
    if (sa !== sb) return sa - sb;
    return a.title.localeCompare(b.title);
  });

  const timelineItems = allDayItems.concat(timed);
  let nowDividerIndex = timelineItems.length;
  for (let i = 0; i < timelineItems.length; i++) {
    const item = timelineItems[i];
    if (!item.allDay && item.startMs !== null && item.startMs >= nowMs) {
      nowDividerIndex = i;
      break;
    }
  }

  const meetingCandidates = timelineItems.filter((item: OverviewScheduleItem) => item.source === 'meeting');
  const ongoingMeeting = meetingCandidates.find((item: OverviewScheduleItem) => item.ongoing);
  const upcomingMeetings = meetingCandidates.filter(
    (item: OverviewScheduleItem) => !item.allDay && item.startMs !== null && item.startMs >= nowMs
  );
  const nextEvent = ongoingMeeting ?? upcomingMeetings[0] ?? (meetingCandidates.find((item: OverviewScheduleItem) => item.allDay) ?? null);
  const fallbackEvent = nextEvent ?? (timelineItems.find((item: OverviewScheduleItem) => !item.allDay && (item.startMs ?? 0) >= nowMs) ?? null);

  return {
    nextEvent: fallbackEvent,
    ongoing: Boolean(ongoingMeeting),
    upcomingCount: upcomingMeetings.length,
    clearSchedule: timelineItems.length === 0,
    timelineItems,
    nowDividerIndex
  };
}

export type OverviewDigestDurationUnit = 'd' | 'h' | 'm' | 's' | '';

export interface OverviewDigestReason {
  readonly code: string;
  readonly count: number;
  readonly durationValue: number;
  readonly durationUnit: OverviewDigestDurationUnit;
  readonly textFallback: string;
}

export interface OverviewDigestItem {
  readonly id: string;
  readonly kind: string;
  readonly title: string;
  readonly summary: string;
  readonly category: string;
  readonly clusterKey: string;
  readonly clusterLabel: string;
  readonly boardBucket: string;
  readonly lifecycleState: string;
  readonly blockedChildren: number;
  readonly dueAtMs: number | null;
  readonly observedAtMs: number | null;
  readonly reasons: OverviewDigestReason[];
  readonly reasonChips: string[];
  readonly score: number;
  readonly sessionId: string;
  readonly conversationId: string;
  readonly machineId: string;
  readonly todoId: string;
  readonly taskId: string;
}

export interface OverviewDigestCluster {
  readonly key: string;
  readonly label: string;
  readonly count: number;
  readonly openCount: number;
  readonly needsYouCount: number;
}

export interface OverviewDigestTotals {
  readonly items: number;
  readonly open: number;
  readonly waitingOnOwner: number;
  readonly acceptancePending: number;
  readonly topN: number;
  readonly clusters: number;
}

export interface OverviewDigestData {
  readonly axis: string;
  readonly total: number;
  readonly totals: OverviewDigestTotals | null;
  readonly items: OverviewDigestItem[];
  readonly clusters: OverviewDigestCluster[];
}

const KNOWN_OVERVIEW_REASON_CODES: ReadonlySet<string> = new Set<string>([
  'owner_decision_waiting_age',
  'acceptance_waiting_age',
  'irreversible',
  'overdue',
  'lifecycle_expired',
  'lifecycle_needs_recheck',
  'recipient_invalid',
  'blocks_children',
  'p0_card',
  'p1_card',
  'priority_high',
  'deterministic_backoff'
]);

const KNOWN_REASON_LABELS: Record<string, string> = {
  owner_decision_waiting_age: 'Waiting on decision',
  acceptance_waiting_age: 'Waiting verification',
  irreversible: 'Irreversible',
  overdue: 'Overdue',
  lifecycle_expired: 'Expired',
  lifecycle_needs_recheck: 'Needs recheck',
  recipient_invalid: 'Recipient invalid',
  blocks_children: 'Blocks children',
  p0_card: 'P0 card',
  p1_card: 'P1 card',
  priority_high: 'High priority',
  deterministic_backoff: 'Backoff'
};

function computeReasonDuration(params: Record<string, Object> | null): { value: number; unit: OverviewDigestDurationUnit } {
  if (!params) return { value: 0, unit: '' };
  const ageDays = Math.floor(asNum(params['age_days'], 0));
  if (ageDays > 0) return { value: ageDays, unit: 'd' };
  const ageHours = Math.floor(asNum(params['age_hours'], 0));
  if (ageHours > 0) return { value: ageHours, unit: 'h' };
  const rawSeconds = Math.floor(asNum(params['age_seconds'] ?? params['overdue_seconds'], 0));
  if (rawSeconds <= 0) return { value: 0, unit: '' };
  if (rawSeconds >= 86400) return { value: Math.floor(rawSeconds / 86400), unit: 'd' };
  if (rawSeconds >= 3600) return { value: Math.floor(rawSeconds / 3600), unit: 'h' };
  if (rawSeconds >= 60) return { value: Math.floor(rawSeconds / 60), unit: 'm' };
  return { value: rawSeconds, unit: 's' };
}

function formatFallbackReasonChip(reason: OverviewDigestReason): string {
  if (reason.textFallback) return reason.textFallback;
  const base = KNOWN_REASON_LABELS[reason.code] ?? reason.code;
  if (reason.code === 'blocks_children' && reason.count > 0) {
    return base + ' (' + String(reason.count) + ')';
  }
  if (reason.code === 'deterministic_backoff' && reason.count > 0) {
    return base + ' (' + String(reason.count) + ')';
  }
  if (reason.durationValue > 0 && reason.durationUnit) {
    return base + ' · ' + String(reason.durationValue) + reason.durationUnit;
  }
  return base;
}

function parseOverviewReasons(raw: Object | null | undefined): OverviewDigestReason[] {
  if (!Array.isArray(raw)) return [];
  const out: OverviewDigestReason[] = [];
  for (const entry of raw as Object[]) {
    if (typeof entry === 'string') {
      const trimmed = entry.trim();
      if (trimmed) {
        out.push({
          code: KNOWN_OVERVIEW_REASON_CODES.has(trimmed) ? trimmed : '',
          count: 0,
          durationValue: 0,
          durationUnit: '',
          textFallback: trimmed
        });
      }
      continue;
    }
    const obj = asObj(entry);
    if (!obj) continue;
    const code = asText(obj['code']).trim();
    // Match Go server contract: ignore unknown structured reason codes cleanly.
    if (!code || !KNOWN_OVERVIEW_REASON_CODES.has(code)) continue;
    const params = asObj(obj['params']);
    const dur = computeReasonDuration(params);
    const count = code === 'blocks_children'
      ? asNonNegInt(params?.['children'])
      : code === 'deterministic_backoff'
        ? asNonNegInt(params?.['fails'])
        : 0;
    out.push({
      code,
      count,
      durationValue: dur.value,
      durationUnit: dur.unit,
      textFallback: ''
    });
  }
  return out.slice(0, 3);
}

export function parseOverviewDigestResponse(raw: Object | null | undefined): OverviewDigestData | null {
  const root = asObj(raw);
  if (!root) return null;
  const hasWireStructure =
    Array.isArray(root['top_n']) ||
    Array.isArray(root['items']) ||
    asObj(root['totals']) !== null ||
    Array.isArray(root['clusters']);
  if (!hasWireStructure) return null;

  const rawItems = Array.isArray(root['top_n'])
    ? (root['top_n'] as Object[])
    : Array.isArray(root['items'])
      ? (root['items'] as Object[])
      : [];

  const items: OverviewDigestItem[] = [];
  for (let i = 0; i < rawItems.length; i++) {
    const obj = asObj(rawItems[i]);
    if (!obj) continue;
    const title = asText(obj['title'] ?? obj['headline']).trim();
    if (!title) continue;
    const id = asText(obj['id'], 'digest-' + String(i)).trim();
    const deepLink = asObj(obj['deep_link']);
    const targetObj = deepLink ?? asObj(obj['target']) ?? asObj(obj['ref']);
    const clusterKey = asText(obj['cluster_key'] ?? obj['category']).trim();
    const clusterLabel = asText(obj['cluster_label'] ?? clusterKey).trim();
    const reasons = parseOverviewReasons(obj['reasons']);
    const fallbackStringChips = reasons.length > 0
      ? reasons.map(formatFallbackReasonChip)
      : asStringArray(obj['reason_chips'] ?? obj['chips']).slice(0, 3);
    const summaryText = asText(obj['summary'] ?? obj['subtitle'] ?? obj['reason'] ?? clusterLabel).trim();

    items.push({
      id,
      kind: asText(obj['kind'] ?? obj['item_kind'], 'item').trim(),
      title,
      summary: summaryText,
      category: clusterKey,
      clusterKey,
      clusterLabel,
      boardBucket: asText(obj['board_bucket']).trim(),
      lifecycleState: asText(obj['lifecycle_state']).trim(),
      blockedChildren: asNonNegInt(obj['blocked_children']),
      dueAtMs: parseTimeMsOrNull(obj['due_at']),
      observedAtMs: parseTimeMsOrNull(obj['observed_at']),
      reasons,
      reasonChips: fallbackStringChips,
      score: asNum(obj['score'] ?? obj['priority'], 0),
      sessionId: asText(targetObj?.['session_id'] ?? obj['session_id']).trim(),
      conversationId: asText(targetObj?.['conversation_id'] ?? obj['conversation_id']).trim(),
      machineId: asText(targetObj?.['machine_id'] ?? obj['machine_id']).trim(),
      todoId: asText(targetObj?.['todo_id'] ?? obj['todo_id']).trim(),
      taskId: asText(targetObj?.['task_id'] ?? obj['task_id']).trim()
    });
  }

  const rawClusters = Array.isArray(root['clusters']) ? (root['clusters'] as Object[]) : [];
  const clusters: OverviewDigestCluster[] = [];
  for (const entry of rawClusters) {
    const obj = asObj(entry);
    if (!obj) continue;
    const key = asText(obj['key'] ?? obj['id']).trim();
    const label = asText(obj['label'] ?? obj['title'] ?? key).trim();
    if (!label) continue;
    clusters.push({
      key: key || label,
      label,
      count: asNonNegInt(obj['count']),
      openCount: asNonNegInt(obj['open_count'] ?? obj['open']),
      needsYouCount: asNonNegInt(obj['needs_you_count'] ?? obj['needs_you'])
    });
  }

  const totalsObj = asObj(root['totals']);
  const totals: OverviewDigestTotals | null = totalsObj
    ? {
        items: asNonNegInt(totalsObj['items']),
        open: asNonNegInt(totalsObj['open']),
        waitingOnOwner: asNonNegInt(totalsObj['waiting_on_owner']),
        acceptancePending: asNonNegInt(totalsObj['acceptance_pending']),
        topN: asNonNegInt(totalsObj['top_n']),
        clusters: asNonNegInt(totalsObj['clusters'])
      }
    : null;

  return {
    axis: asText(root['axis'], 'category').trim() || 'category',
    total: totals ? Math.max(items.length, totals.open || totals.topN || totals.items) : Math.max(items.length, asNonNegInt(root['total'])),
    totals,
    items,
    clusters
  };
}

export interface OverviewAttentionWindow {
  readonly intercepted: number;
  readonly held: number;
  readonly silenced: number;
  readonly handledTodos: number;
  readonly decisionPending: number;
  readonly acceptancePending: number;
  readonly pendingQueue: number;
  readonly autoAuthorized: number;
  readonly sourcesAvailable: boolean;
}

export interface OverviewAttentionMetricsData {
  readonly days7: OverviewAttentionWindow;
  readonly days30: OverviewAttentionWindow;
}

function parseAttentionWindow(raw: Object | null | undefined, fallbackObj?: Record<string, Object> | null): OverviewAttentionWindow {
  const obj = asObj(raw) ?? fallbackObj;
  const interObj = asObj(obj?.['interruptions']);
  const todosObj = asObj(obj?.['todos']);
  const queueObj = asObj(obj?.['queue']);
  const confirmObj = asObj(obj?.['confirmations']);
  const sourcesObj = asObj(obj?.['sources']);
  const decisionPending = asNonNegInt(queueObj?.['decision_pending']);
  const acceptancePending = asNonNegInt(queueObj?.['acceptance_pending']);
  const pendingQueue = queueObj
    ? decisionPending + acceptancePending
    : asNonNegInt(obj?.['pending_queue'] ?? obj?.['pending']);
  const interSource = asText(sourcesObj?.['interruptions']).trim().toLowerCase();
  return {
    intercepted: asNonNegInt(interObj?.['total'] ?? obj?.['intercepted'] ?? obj?.['triage_intercepted']),
    held: asNonNegInt(interObj?.['held'] ?? obj?.['held'] ?? obj?.['triage_held']),
    silenced: asNonNegInt(interObj?.['silenced'] ?? obj?.['silenced'] ?? obj?.['triage_silenced']),
    handledTodos: asNonNegInt(todosObj?.['total_closed'] ?? obj?.['handled_todos'] ?? obj?.['closed_todos'] ?? obj?.['todos_done']),
    decisionPending,
    acceptancePending,
    pendingQueue,
    autoAuthorized: asNonNegInt(confirmObj?.['auto_authorized'] ?? obj?.['auto_authorized']),
    sourcesAvailable: interSource !== 'unavailable'
  };
}

export function parseAttentionMetricsResponse(raw: Object | null | undefined): OverviewAttentionMetricsData | null {
  const root = asObj(raw);
  if (!root) return null;
  const hasKnownKey =
    root['window_7d'] !== undefined ||
    root['window_30d'] !== undefined ||
    root['7d'] !== undefined ||
    root['days_7'] !== undefined ||
    root['30d'] !== undefined ||
    root['days_30'] !== undefined ||
    root['intercepted'] !== undefined ||
    root['held'] !== undefined ||
    root['handled_todos'] !== undefined;
  if (!hasKnownKey) return null;
  const days7 = parseAttentionWindow(root['window_7d'] ?? root['7d'] ?? root['days_7'], root);
  const days30 = parseAttentionWindow(root['window_30d'] ?? root['30d'] ?? root['days_30'], root);
  return { days7, days30 };
}

function parseTimeMsOrNull(raw: Object | null | undefined): number | null {
  if (typeof raw === 'number' && Number.isFinite(raw)) {
    return raw > 1e12 ? raw : raw * 1000;
  }
  const text = asText(raw).trim();
  if (!text) return null;
  const ms = Date.parse(text);
  return Number.isFinite(ms) ? ms : null;
}

export function parseOverviewTodosList(raw: Object | null | undefined): OverviewRawTodo[] {
  const root = asObj(raw);
  const items = Array.isArray(raw)
    ? (raw as Object[])
    : Array.isArray(root?.['tasks'])
      ? (root['tasks'] as Object[])
      : Array.isArray(root?.['todos'])
        ? (root['todos'] as Object[])
        : Array.isArray(root?.['items'])
          ? (root['items'] as Object[])
          : [];
  const out: OverviewRawTodo[] = [];
  for (const entry of items) {
    const obj = asObj(entry);
    if (!obj) continue;
    const id = asText(obj['id']).trim();
    const title = asText(obj['title'] ?? obj['name']).trim();
    if (!id || !title) continue;
    // Core TaskSummary carries the closed `phase` vocabulary; the wide row carries free-form
    // `status`. Normalize phase onto the overview status buckets when status is absent.
    let status = asText(obj['status'], '').trim().toLowerCase();
    if (!status) {
      const phase = asText(obj['phase']).trim().toLowerCase();
      if (phase === 'done') status = 'done';
      else if (phase === 'cancelled') status = 'cancelled';
      else if (phase === 'needs_you' || phase === 'pending_review') status = 'pending_review';
      else status = 'open';
    }
    const needsYou = obj['needs_you'] === true || obj['waiting_user'] === true ||
      obj['ask_pending'] === true || status === 'waiting_user' || status === 'pending_review' ||
      status === 'needs_you';
    const dueAtMs = parseTimeMsOrNull(obj['due_at'] ?? obj['due_date'] ?? obj['scheduled_at']);
    const dueDateStr = asText(obj['due_date']).trim();
    const allDay = obj['all_day'] === true || (/^\d{4}-\d{2}-\d{2}$/.test(dueDateStr) && obj['due_at'] === undefined);
    const updatedAtMs = parseTimeMsOrNull(obj['updated_at'] ?? obj['created_at']) ?? 0;
    const priority = asText(obj['priority']).trim().toLowerCase();
    out.push({
      id,
      title,
      subtitle: asText(obj['summary'] ?? obj['subtitle'] ?? obj['detail'] ?? obj['notes']).trim(),
      status,
      needsYou,
      dueAtMs,
      allDay,
      updatedAtMs,
      urgent: obj['urgent'] === true || priority === 'high' || priority === 'urgent'
    });
  }
  return out;
}

export function countOpenOverviewTodos(todos: readonly OverviewRawTodo[]): number {
  let count = 0;
  for (const t of todos) {
    const st = t.status.trim().toLowerCase();
    if (st !== 'done' && st !== 'cancelled' && st !== 'archived' && st !== 'someday') {
      count++;
    }
  }
  return count;
}

export function parseOverviewInteractionsList(raw: Object | null | undefined): OverviewRawInteraction[] {
  const root = asObj(raw);
  const items = Array.isArray(raw)
    ? (raw as Object[])
    : Array.isArray(root?.['interactions'])
      ? (root['interactions'] as Object[])
      : Array.isArray(root?.['items'])
        ? (root['items'] as Object[])
        : [];
  const out: OverviewRawInteraction[] = [];
  for (const entry of items) {
    const obj = asObj(entry);
    if (!obj) continue;
    const id = asText(obj['id']).trim();
    if (!id) continue;
    const kind = asText(obj['kind'] ?? obj['type']).trim().toLowerCase();
    const status = asText(obj['status'], 'pending').trim().toLowerCase();
    const displayOnly = obj['display_only'] === true || obj['held'] === true || kind === 'notice' || kind === 'display';
    out.push({
      id,
      title: asText(obj['title'] ?? obj['question'] ?? obj['prompt']).trim(),
      subtitle: asText(obj['subtitle'] ?? obj['machine_name'] ?? obj['summary']).trim(),
      kind,
      status,
      machineId: asText(obj['machine_id'] ?? obj['machine']).trim(),
      sessionId: asText(obj['session_id'] ?? obj['session']).trim(),
      urgent: obj['urgent'] === true,
      displayOnly,
      updatedAtMs: parseTimeMsOrNull(obj['updated_at'] ?? obj['created_at']) ?? 0
    });
  }
  return out;
}

export function parseOverviewRoutinesList(raw: Object | null | undefined): OverviewRawRoutine[] {
  const root = asObj(raw);
  const items = Array.isArray(raw)
    ? (raw as Object[])
    : Array.isArray(root?.['tasks'])
      ? (root['tasks'] as Object[])
      : Array.isArray(root?.['items'])
        ? (root['items'] as Object[])
        : [];
  const out: OverviewRawRoutine[] = [];
  for (const entry of items) {
    const obj = asObj(entry);
    if (!obj) continue;
    const id = asText(obj['id']).trim();
    const title = asText(obj['title'] ?? obj['name']).trim();
    if (!id || !title) continue;
    const enabled = obj['enabled'] === false || obj['paused'] === true ? false : true;
    const outcome = resolveTaskLastOutcome(obj);
    out.push({
      id,
      title,
      enabled,
      nextRunAtMs: parseTimeMsOrNull(obj['next_run_at'] ?? obj['next_run'] ?? obj['run_at']),
      lastPhase: outcome?.phase,
      lastPhaseAt: outcome?.at || undefined
    });
  }
  return out;
}

export function parseOverviewMeetingsFromTodayCardData(raw: Object | null | undefined): OverviewRawMeeting[] {
  const root = asObj(raw);
  if (!root) return [];
  const rawEvents = Array.isArray(root['events'])
    ? (root['events'] as Object[])
    : Array.isArray(root['meetings'])
      ? (root['meetings'] as Object[])
      : Array.isArray(root['calendar'])
        ? (root['calendar'] as Object[])
        : [];
  const out: OverviewRawMeeting[] = [];
  for (let i = 0; i < rawEvents.length; i++) {
    const obj = asObj(rawEvents[i]);
    if (!obj) continue;
    const title = asText(obj['title'] ?? obj['summary'] ?? obj['name']).trim();
    if (!title) continue;
    out.push({
      id: asText(obj['id'], 'card-event-' + String(i)).trim(),
      title,
      location: asText(obj['location'] ?? obj['room'] ?? obj['calendar']).trim(),
      startMs: parseTimeMsOrNull(obj['start'] ?? obj['start_at'] ?? obj['start_time']),
      endMs: parseTimeMsOrNull(obj['end'] ?? obj['end_at'] ?? obj['end_time']),
      allDay: obj['all_day'] === true
    });
  }
  return out;
}

export interface DemoOverviewSnapshot {
  readonly openTodosCount: number;
  readonly computers: OverviewComputersTileSummary;
  readonly tokens: OverviewTokensTileSummary;
  readonly knowledge: OverviewKnowledgeSummary;
  readonly calendar: OverviewCalendarSummary;
  readonly needsYou: OverviewNeedsYouItem[];
  readonly digest: OverviewDigestData;
  readonly attention: OverviewAttentionMetricsData;
}

export function createDemoOverviewSnapshot(nowMs: number = Date.now()): DemoOverviewSnapshot {
  const res = createDemoResourcesSnapshot(nowMs);
  const cpuTrend = [
    0.16, 0.14, 0.12, 0.11, 0.13, 0.15, 0.18, 0.22,
    0.24, 0.21, 0.28, 0.35, 0.41, 0.38, 0.44, 0.52,
    0.49, 0.43, 0.39, 0.41, 0.38, 0.37, 0.34, 0.31
  ];
  const computers = buildOverviewComputersSummary(res.fleetMachines, cpuTrend);
  const tokens = buildOverviewTokensSummary(res.hoursData, computers.fleet, res.quotaAccounts, nowMs);
  const knowledge = parseKBStatsResponse({
    entries: {
      docs: 18,
      meetings: 9,
      people: 7,
      topics: 5,
      projects: 3,
      total: 42
    },
    disk: { bytes: 18_400_000 },
    search_index: { ready: true, updated_at: new Date(nowMs - 120_000).toISOString() }
  });

  const baseDay = new Date(nowMs);
  baseDay.setHours(9, 30, 0, 0);
  const atHour = (hour: number, minute: number): number => {
    const d = new Date(baseDay.getTime());
    d.setHours(hour, minute, 0, 0);
    return d.getTime();
  };

  const meetings: OverviewRawMeeting[] = [
    {
      id: 'demo-m1',
      title: 'Harmony Wave 37 Sync',
      location: 'Feishu VC',
      startMs: atHour(10, 0),
      endMs: atHour(10, 45),
      allDay: false
    },
    {
      id: 'demo-m2',
      title: 'Architecture & Hub Latency Review',
      location: 'Room 4B',
      startMs: Math.max(nowMs + 35 * 60_000, atHour(14, 30)),
      endMs: Math.max(nowMs + 80 * 60_000, atHour(15, 15)),
      allDay: false
    }
  ];

  const rawTodos: OverviewRawTodo[] = [
    {
      id: 'demo-t1',
      title: 'Approve PR #24114 verification matrix',
      subtitle: 'Waiting for your review',
      status: 'waiting_user',
      needsYou: true,
      dueAtMs: Math.max(nowMs + 90 * 60_000, atHour(16, 0)),
      allDay: false,
      updatedAtMs: nowMs - 15 * 60_000,
      urgent: true
    },
    {
      id: 'demo-t2',
      title: 'Verify nightly quota threshold config',
      subtitle: 'Open task',
      status: 'open',
      needsYou: false,
      dueAtMs: null,
      allDay: false,
      updatedAtMs: nowMs - 45 * 60_000,
      urgent: false
    },
    {
      id: 'demo-t3',
      title: 'Follow up with Infra on node relay cert',
      subtitle: 'Open task',
      status: 'open',
      needsYou: false,
      dueAtMs: null,
      allDay: false,
      updatedAtMs: nowMs - 90 * 60_000,
      urgent: false
    }
  ];

  const rawInteractions: OverviewRawInteraction[] = [
    {
      id: 'demo-int-1',
      title: 'Claude Code asks to run ohpm install',
      subtitle: 'Mac Studio · persona',
      kind: 'permission',
      status: 'pending',
      machineId: 'demo-mac',
      sessionId: 'demo-agent-review',
      urgent: true,
      displayOnly: false,
      updatedAtMs: nowMs - 4 * 60_000
    }
  ];

  const rawRoutines: OverviewRawRoutine[] = [
    {
      id: 'demo-r1',
      title: 'Daily digest compilation',
      enabled: true,
      nextRunAtMs: Math.max(nowMs + 120 * 60_000, atHour(18, 0))
    }
  ];

  const calendar = buildOverviewScheduleAndCalendar(meetings, rawTodos, rawRoutines, nowMs);
  const needsYou = buildOverviewNeedsYouItems(rawInteractions, rawTodos);

  const digest: OverviewDigestData = {
    axis: 'category',
    total: 3,
    totals: {
      items: 5,
      open: 3,
      waitingOnOwner: 1,
      acceptancePending: 0,
      topN: 2,
      clusters: 2
    },
    items: [
      {
        id: 'dg-1',
        kind: 'decision',
        title: 'Build agent waiting on ohpm permission',
        summary: 'Mac Studio · persona worktree',
        category: 'engineering',
        clusterKey: 'engineering',
        clusterLabel: 'Engineering',
        boardBucket: 'needs_you',
        lifecycleState: 'active',
        blockedChildren: 1,
        dueAtMs: null,
        observedAtMs: nowMs - 4 * 60_000,
        reasons: [
          { code: 'owner_decision_waiting_age', count: 0, durationValue: 4, durationUnit: 'm', textFallback: '' },
          { code: 'blocks_children', count: 1, durationValue: 0, durationUnit: '', textFallback: '' }
        ],
        reasonChips: ['Waiting on decision · 4m', 'Blocks children (1)'],
        score: 95,
        sessionId: 'demo-agent-review',
        conversationId: '',
        machineId: 'demo-mac',
        todoId: '',
        taskId: ''
      },
      {
        id: 'dg-2',
        kind: 'todo',
        title: 'Approve PR #24114 verification matrix',
        summary: 'Engineering · Needs verification',
        category: 'engineering',
        clusterKey: 'engineering',
        clusterLabel: 'Engineering',
        boardBucket: 'pending_review',
        lifecycleState: 'active',
        blockedChildren: 0,
        dueAtMs: Math.max(nowMs + 90 * 60_000, atHour(16, 0)),
        observedAtMs: nowMs - 15 * 60_000,
        reasons: [
          { code: 'acceptance_waiting_age', count: 0, durationValue: 15, durationUnit: 'm', textFallback: '' },
          { code: 'priority_high', count: 0, durationValue: 0, durationUnit: '', textFallback: '' }
        ],
        reasonChips: ['Waiting verification · 15m', 'High priority'],
        score: 82,
        sessionId: '',
        conversationId: '',
        machineId: '',
        todoId: 'demo-t1',
        taskId: ''
      }
    ],
    clusters: [
      { key: 'engineering', label: 'Engineering', count: 2, openCount: 2, needsYouCount: 2 },
      { key: 'resources', label: 'Resources', count: 1, openCount: 1, needsYouCount: 0 }
    ]
  };

  const attention: OverviewAttentionMetricsData = {
    days7: {
      intercepted: 19,
      held: 6,
      silenced: 11,
      handledTodos: 14,
      decisionPending: 1,
      acceptancePending: 1,
      pendingQueue: needsYou.length,
      autoAuthorized: 8,
      sourcesAvailable: true
    },
    days30: {
      intercepted: 78,
      held: 22,
      silenced: 47,
      handledTodos: 53,
      decisionPending: 1,
      acceptancePending: 1,
      pendingQueue: needsYou.length,
      autoAuthorized: 31,
      sourcesAvailable: true
    }
  };

  return {
    openTodosCount: rawTodos.length,
    computers,
    tokens,
    knowledge,
    calendar,
    needsYou,
    digest,
    attention
  };
}
