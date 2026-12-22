/**
 * Pure TypeScript Token Usage formatting, 12-week heatmap layout, cache hit-rate,
 * and project ranking logic aligned with iOS (`TokenUsage.swift`, `TokenCalendar.swift`,
 * `TokenProjects.swift`) and Go Hub (`usage_history.go`, `usage_projects.go`).
 */

export interface UsageTokens {
  readonly input: number;
  readonly cacheWrite: number;
  readonly cacheRead: number;
  readonly output: number;
  readonly requests: number;
  readonly total: number;
  readonly hitRate: number | null;
}

export interface UsageDay {
  readonly date: string;
  readonly tokens: UsageTokens;
}

export interface UsageDaysResponse {
  readonly zone: string;
  readonly stored: boolean;
  readonly days: UsageDay[];
}

export interface UsageHour {
  readonly t: number;
  readonly date: string;
  readonly hour: number;
  readonly tokens: UsageTokens;
}

export interface UsageMachineShare {
  readonly id: string;
  readonly name: string;
  readonly tokens: UsageTokens;
}

export interface UsageAgentShare {
  readonly agent: string;
  readonly tokens: UsageTokens;
}

export interface UsagePace {
  readonly today: number;
  readonly usualByNow: number;
  readonly usualDay: number;
  readonly projected: number;
  readonly days: number;
  readonly usualHours: number[];
}

export type UsagePaceDirection = 'ahead' | 'on_pace' | 'lighter';

export interface UsagePaceSummary {
  readonly today: number;
  readonly usualByNow: number;
  readonly usualDay: number;
  readonly projected: number;
  readonly days: number;
  readonly deltaPercent: number | null;
  readonly direction: UsagePaceDirection;
  readonly usualProgressFraction: number;
  readonly todayProgressFraction: number;
  readonly projectedProgressFraction: number;
}

export interface ProjectGroupSplitSummary {
  readonly days: number;
  readonly totalTokens: number;
  readonly developmentTokens: number;
  readonly otherTokens: number;
  readonly unknownTokens: number;
  readonly notSplitTokens: number;
  readonly developmentShare: number;
  readonly otherShare: number;
  readonly unknownAndNotSplitShare: number;
  readonly developmentProjects: RankedUsageProject[];
  readonly otherProjects: RankedUsageProject[];
  readonly unknownProjects: RankedUsageProject[];
  readonly hasNotSplit: boolean;
}

export interface UsageHoursResponse {
  readonly zone: string;
  readonly stored: boolean;
  readonly hours: UsageHour[];
  readonly machines: UsageMachineShare[];
  readonly agents: UsageAgentShare[];
  readonly total: UsageTokens;
  readonly pace: UsagePace | null;
}

export const USAGE_DAYS_COMPACT: number = 20 * 7; // 140 days (20w) on compact phone width
export const USAGE_DAYS_WIDE: number = 52 * 7; // 364 days (1y) on wide foldable/tablet widths
export const USAGE_DAYS_MAX: number = 53 * 7; // 371 days server hard cap
export const USAGE_WIDE_WIDTH_THRESHOLD_VP: number = 600;

export type UsageProjectKind = 'repo' | 'local' | 'folder' | 'home' | 'temp' | 'assistant' | 'unknown';
export type UsageProjectGroup = 'development' | 'other' | 'unknown';
export type UsageProjectRangeKey = 'today' | '3d' | '7d';

export interface UsageProject {
  readonly key: string;
  readonly kind: UsageProjectKind;
  readonly group: UsageProjectGroup;
  readonly name: string;
  readonly host: string;
  readonly machines: number;
  readonly share: number;
  readonly tokens: UsageTokens;
}

export interface UsageModel {
  readonly key: string;
  readonly slot: number;
  readonly share: number;
  readonly tokens: UsageTokens;
}

export interface UsageModelDayColumn {
  readonly date: string;
  readonly slots: number[];
}

export interface UsageModelHourColumn {
  readonly t: number;
  readonly hour: number;
  readonly slots: number[];
}

export interface UsageProjectRange {
  readonly days: number;
  readonly total: UsageTokens;
  readonly projects: UsageProject[];
  readonly notSplit: UsageTokens;
  readonly models?: UsageModel[];
}

export interface UsageProjectsResponse {
  readonly zone: string;
  readonly stored: boolean;
  readonly ranges: UsageProjectRange[];
  readonly modelDays?: UsageModelDayColumn[];
  readonly modelHours?: UsageModelHourColumn[];
}

export interface UsagePart {
  readonly key: string;
  readonly name: string;
  readonly tokens: UsageTokens;
}

export interface UsagePlace {
  readonly machine: string;
  readonly machineName: string;
  readonly place: string;
  readonly worktree: boolean;
  readonly tokens: UsageTokens;
}

export interface UsageProjectBreakdown {
  readonly days: number;
  readonly total: UsageTokens;
  readonly share: number;
  readonly cacheHit: number;
  readonly machines: UsagePart[];
  readonly agents: UsagePart[];
  readonly models: UsagePart[];
  readonly launchers: UsagePart[];
  readonly places: UsagePlace[];
}

export interface UsageProjectDetailResponse {
  readonly zone: string;
  readonly stored: boolean;
  readonly project: UsageProject;
  readonly ranges: UsageProjectBreakdown[];
  readonly days: UsageDay[];
  readonly hours: Array<{ readonly t: number; readonly hour: number; readonly tokens: UsageTokens }>;
}

export interface HeatmapCell {
  readonly column: number;
  readonly row: number;
  readonly date: string | null;
  readonly level: number;
  readonly tokens: UsageTokens;
  readonly isToday: boolean;
}

export interface HeatmapMonthLabel {
  readonly column: number;
  readonly month: number;
  readonly label: string;
}

export interface TokenHeatmapGrid {
  readonly weeks: number;
  readonly columns: HeatmapCell[][];
  readonly months: HeatmapMonthLabel[];
  readonly todayCell: { readonly column: number; readonly row: number } | null;
}

export interface RankedUsageProject {
  readonly project: UsageProject;
  readonly progressFraction: number;
  readonly sharePercent: number;
}

export interface RankedUsagePart {
  readonly part: UsagePart;
  readonly progressFraction: number;
  readonly sharePercent: number;
}

export interface RankedUsagePlace {
  readonly place: UsagePlace;
  readonly progressFraction: number;
  readonly sharePercent: number;
}

export interface ActivityBarItem {
  readonly id: string;
  readonly label: string;
  readonly shortLabel: string;
  readonly tokens: UsageTokens;
  readonly fraction: number;
  readonly isPeak: boolean;
}

export interface HourlyActivitySummary {
  readonly bars: ActivityBarItem[];
  readonly peakId: string;
  readonly totalTokens: number;
}

import { TokenFormat } from './TokenFormat.ts';
export { TokenFormat };

const SHORT_MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

function asObject(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function asNonNegInt(v: Object | undefined): number {
  return typeof v === 'number' && Number.isFinite(v) && v >= 0 ? Math.trunc(v) : 0;
}

function asNonNegNum(v: Object | undefined): number {
  return typeof v === 'number' && Number.isFinite(v) && v >= 0 ? v : 0;
}

function asText(v: Object | undefined): string {
  return typeof v === 'string' ? v : '';
}

export function emptyUsageTokens(): UsageTokens {
  return { input: 0, cacheWrite: 0, cacheRead: 0, output: 0, requests: 0, total: 0, hitRate: null };
}

export function parseUsageTokens(raw: Object | null | undefined): UsageTokens {
  const obj = asObject(raw);
  if (!obj) return emptyUsageTokens();
  const input = asNonNegInt(obj['in'] ?? obj['input']);
  const cacheWrite = asNonNegInt(obj['cache_write'] ?? obj['cacheWrite']);
  const cacheRead = asNonNegInt(obj['cache_read'] ?? obj['cacheRead']);
  const output = asNonNegInt(obj['out'] ?? obj['output']);
  const requests = asNonNegInt(obj['req'] ?? obj['requests']);
  const total = input + cacheWrite + cacheRead + output;
  const prompt = input + cacheWrite + cacheRead;
  const hitRate = prompt > 0 ? cacheRead / prompt : null;
  return { input, cacheWrite, cacheRead, output, requests, total, hitRate };
}

export function addUsageTokens(a: UsageTokens, b: UsageTokens): UsageTokens {
  const input = a.input + b.input;
  const cacheWrite = a.cacheWrite + b.cacheWrite;
  const cacheRead = a.cacheRead + b.cacheRead;
  const output = a.output + b.output;
  const requests = a.requests + b.requests;
  const total = input + cacheWrite + cacheRead + output;
  const prompt = input + cacheWrite + cacheRead;
  return {
    input,
    cacheWrite,
    cacheRead,
    output,
    requests,
    total,
    hitRate: prompt > 0 ? cacheRead / prompt : null
  };
}

export function sumUsageTokens(list: readonly UsageTokens[]): UsageTokens {
  let acc = emptyUsageTokens();
  for (const item of list) {
    acc = addUsageTokens(acc, item);
  }
  return acc;
}

export function cacheHitRatePercent(tokens: UsageTokens): number {
  if (tokens.hitRate === null || !Number.isFinite(tokens.hitRate)) return 0;
  return Math.round(tokens.hitRate * 1000) / 10;
}

export function sumLastDaysTokens(days: readonly UsageDay[], count: number): UsageTokens {
  if (!days.length || count <= 0) return emptyUsageTokens();
  const slice = days.slice(Math.max(0, days.length - count));
  let acc = emptyUsageTokens();
  for (const day of slice) {
    acc = addUsageTokens(acc, day.tokens);
  }
  return acc;
}

export function parseUsageDaysResponse(raw: Object | null | undefined): UsageDaysResponse {
  const root = asObject(raw);
  const usage = asObject(root?.['usage']) ?? root;
  const zone = asText(usage?.['zone']);
  const stored = usage?.['stored'] === true;
  const rawDays = Array.isArray(usage?.['days']) ? (usage?.['days'] as Object[]) : [];
  const days: UsageDay[] = [];
  for (const entry of rawDays) {
    const obj = asObject(entry);
    if (!obj) continue;
    const date = asText(obj['date']).trim();
    if (!date) continue;
    days.push({ date, tokens: parseUsageTokens(obj) });
  }
  return { zone, stored, days };
}

export function parseUsagePace(raw: Object | null | undefined): UsagePace | null {
  const obj = asObject(raw);
  if (!obj) return null;
  const today = asNonNegInt(obj['today']);
  const usualByNow = asNonNegInt(obj['usual_by_now']);
  const usualDay = asNonNegInt(obj['usual_day']);
  const projected = asNonNegInt(obj['projected']);
  const days = asNonNegInt(obj['days']);
  const rawHours = Array.isArray(obj['usual_hours']) ? (obj['usual_hours'] as Object[]) : [];
  const usualHours: number[] = [];
  for (let h = 0; h < 24; h++) {
    usualHours.push(h < rawHours.length ? asNonNegInt(rawHours[h]) : 0);
  }
  return { today, usualByNow, usualDay, projected, days, usualHours };
}

export function parseUsageHoursResponse(raw: Object | null | undefined): UsageHoursResponse {
  const root = asObject(raw);
  const usage = asObject(root?.['usage']) ?? root;
  const zone = asText(usage?.['zone']);
  const stored = usage?.['stored'] === true;
  const hours: UsageHour[] = [];
  const rawHours = Array.isArray(usage?.['hours']) ? (usage?.['hours'] as Object[]) : [];
  for (const entry of rawHours) {
    const obj = asObject(entry);
    if (!obj) continue;
    hours.push({
      t: asNonNegInt(obj['t']),
      date: asText(obj['date']),
      hour: asNonNegInt(obj['hour']),
      tokens: parseUsageTokens(obj)
    });
  }
  const machines: UsageMachineShare[] = [];
  const rawMachines = Array.isArray(usage?.['machines']) ? (usage?.['machines'] as Object[]) : [];
  for (const entry of rawMachines) {
    const obj = asObject(entry);
    if (!obj) continue;
    machines.push({
      id: asText(obj['id']),
      name: asText(obj['name']),
      tokens: parseUsageTokens(obj)
    });
  }
  const agents: UsageAgentShare[] = [];
  const rawAgents = Array.isArray(usage?.['agents']) ? (usage?.['agents'] as Object[]) : [];
  for (const entry of rawAgents) {
    const obj = asObject(entry);
    if (!obj) continue;
    agents.push({
      agent: asText(obj['agent']),
      tokens: parseUsageTokens(obj)
    });
  }
  const total = parseUsageTokens(usage?.['total']);
  const pace = parseUsagePace(usage?.['pace']);
  return { zone, stored, hours, machines, agents, total, pace };
}

function parseProjectKind(raw: string): UsageProjectKind {
  if (raw === 'repo' || raw === 'local' || raw === 'folder' || raw === 'home' || raw === 'temp' || raw === 'assistant') {
    return raw;
  }
  return 'unknown';
}

function parseProjectGroup(raw: string): UsageProjectGroup {
  if (raw === 'development' || raw === 'other') return raw;
  return 'unknown';
}

function parseUsageProject(raw: Object | undefined): UsageProject | null {
  const obj = asObject(raw);
  if (!obj) return null;
  const key = asText(obj['key']);
  if (!key) return null;
  return {
    key,
    kind: parseProjectKind(asText(obj['kind'])),
    group: parseProjectGroup(asText(obj['group'])),
    name: asText(obj['name']),
    host: asText(obj['host']),
    machines: asNonNegInt(obj['machines']),
    share: asNonNegNum(obj['share']),
    tokens: parseUsageTokens(obj['tokens'])
  };
}

function parseUsageModelsList(raw: Object | undefined): UsageModel[] {
  if (!Array.isArray(raw)) return [];
  const out: UsageModel[] = [];
  for (const entry of raw as Object[]) {
    const obj = asObject(entry);
    if (!obj) continue;
    const key = asText(obj['key']).trim();
    const rawSlot = asNonNegInt(obj['slot']);
    const slot = rawSlot >= 1 && rawSlot <= 5 ? rawSlot : 0;
    const share = Math.max(0, Math.min(1, asNonNegNum(obj['share'])));
    out.push({
      key,
      slot,
      share,
      tokens: parseUsageTokens(obj['tokens'])
    });
  }
  return out;
}

function parseSlotTotals(raw: Object | undefined): number[] {
  if (!Array.isArray(raw)) return [0, 0, 0, 0, 0, 0];
  const out: number[] = [0, 0, 0, 0, 0, 0];
  for (let i = 0; i < 6 && i < (raw as Object[]).length; i++) {
    out[i] = asNonNegInt((raw as Object[])[i]);
  }
  return out;
}

export function parseUsageProjectsResponse(raw: Object | null | undefined): UsageProjectsResponse {
  const root = asObject(raw);
  const usage = asObject(root?.['usage']) ?? root;
  const zone = asText(usage?.['zone']);
  const stored = usage?.['stored'] === true;
  const ranges: UsageProjectRange[] = [];
  const rawRanges = Array.isArray(usage?.['ranges']) ? (usage?.['ranges'] as Object[]) : [];
  for (const entry of rawRanges) {
    const obj = asObject(entry);
    if (!obj) continue;
    const projects: UsageProject[] = [];
    const rawProjects = Array.isArray(obj['projects']) ? (obj['projects'] as Object[]) : [];
    for (const p of rawProjects) {
      const parsed = parseUsageProject(p);
      if (parsed) projects.push(parsed);
    }
    const models = parseUsageModelsList(obj['models']);
    ranges.push({
      days: asNonNegInt(obj['days']),
      total: parseUsageTokens(obj['total']),
      projects,
      notSplit: parseUsageTokens(obj['not_split']),
      models
    });
  }
  const modelDays: UsageModelDayColumn[] = [];
  const rawModelDays = Array.isArray(usage?.['model_days']) ? (usage?.['model_days'] as Object[]) : [];
  for (const entry of rawModelDays) {
    const obj = asObject(entry);
    if (!obj) continue;
    const date = asText(obj['date']).trim();
    if (!date) continue;
    modelDays.push({ date, slots: parseSlotTotals(obj['slots']) });
  }
  const modelHours: UsageModelHourColumn[] = [];
  const rawModelHours = Array.isArray(usage?.['model_hours']) ? (usage?.['model_hours'] as Object[]) : [];
  for (const entry of rawModelHours) {
    const obj = asObject(entry);
    if (!obj) continue;
    modelHours.push({
      t: asNonNegInt(obj['t']),
      hour: asNonNegInt(obj['hour']),
      slots: parseSlotTotals(obj['slots'])
    });
  }
  return { zone, stored, ranges, modelDays, modelHours };
}

function parseUsageParts(raw: Object | undefined): UsagePart[] {
  if (!Array.isArray(raw)) return [];
  const out: UsagePart[] = [];
  for (const entry of raw as Object[]) {
    const obj = asObject(entry);
    if (!obj) continue;
    out.push({
      key: asText(obj['key']),
      name: asText(obj['name']),
      tokens: parseUsageTokens(obj['tokens'])
    });
  }
  return out;
}

function parseUsagePlaces(raw: Object | undefined): UsagePlace[] {
  if (!Array.isArray(raw)) return [];
  const out: UsagePlace[] = [];
  for (const entry of raw as Object[]) {
    const obj = asObject(entry);
    if (!obj) continue;
    out.push({
      machine: asText(obj['machine']),
      machineName: asText(obj['machine_name']),
      place: asText(obj['place']),
      worktree: obj['worktree'] === true,
      tokens: parseUsageTokens(obj['tokens'])
    });
  }
  return out;
}

export function parseUsageProjectDetailResponse(raw: Object | null | undefined): UsageProjectDetailResponse | null {
  const root = asObject(raw);
  const usage = asObject(root?.['usage']) ?? root;
  if (!usage) return null;
  const project = parseUsageProject(usage['project']);
  if (!project) return null;
  const zone = asText(usage['zone']);
  const stored = usage['stored'] === true;
  const ranges: UsageProjectBreakdown[] = [];
  const rawRanges = Array.isArray(usage['ranges']) ? (usage['ranges'] as Object[]) : [];
  for (const entry of rawRanges) {
    const obj = asObject(entry);
    if (!obj) continue;
    ranges.push({
      days: asNonNegInt(obj['days']),
      total: parseUsageTokens(obj['total']),
      share: asNonNegNum(obj['share']),
      cacheHit: asNonNegNum(obj['cache_hit']),
      machines: parseUsageParts(obj['machines']),
      agents: parseUsageParts(obj['agents']),
      models: parseUsageParts(obj['models']),
      launchers: parseUsageParts(obj['launchers']),
      places: parseUsagePlaces(obj['places'])
    });
  }
  const days: UsageDay[] = [];
  const rawDays = Array.isArray(usage['days']) ? (usage['days'] as Object[]) : [];
  for (const entry of rawDays) {
    const obj = asObject(entry);
    if (!obj) continue;
    const date = asText(obj['date']).trim();
    if (!date) continue;
    days.push({ date, tokens: parseUsageTokens(obj['tokens'] ?? obj) });
  }
  const hours: Array<{ readonly t: number; readonly hour: number; readonly tokens: UsageTokens }> = [];
  const rawHours = Array.isArray(usage['hours']) ? (usage['hours'] as Object[]) : [];
  for (const entry of rawHours) {
    const obj = asObject(entry);
    if (!obj) continue;
    hours.push({
      t: asNonNegInt(obj['t']),
      hour: asNonNegInt(obj['hour']),
      tokens: parseUsageTokens(obj['tokens'] ?? obj)
    });
  }
  return { zone, stored, project, ranges, days, hours };
}

/**
 * 5-step intensity buckets (0..4) matching iOS `HeatLevels.levels` (`UsageHistory.swift`):
 * 0 for <= 0; otherwise 1..count by `ceil(count * rank / nonZeroCount)`.
 */
export function heatLevels(values: readonly number[], count: number = 4): number[] {
  if (!Number.isFinite(count) || count <= 0) return values.map(() => 0);
  const buckets = Math.trunc(count);
  if (buckets <= 0) return values.map(() => 0);
  const sorted = values.filter((v: number) => Number.isFinite(v) && v > 0).sort((a: number, b: number) => a - b);
  if (sorted.length === 0) return values.map(() => 0);
  return values.map((v: number): number => {
    if (!Number.isFinite(v) || v <= 0) return 0;
    let lo = 0;
    let hi = sorted.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (sorted[mid] <= v) lo = mid + 1;
      else hi = mid;
    }
    return Math.max(1, Math.min(buckets, Math.ceil((buckets * lo) / sorted.length)));
  });
}

function parseUtcDay(dateStr: string): Date | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(dateStr.trim());
  if (!m) return null;
  const year = Number(m[1]);
  const month = Number(m[2]);
  const day = Number(m[3]);
  const d = new Date(Date.UTC(year, month - 1, day));
  if (d.getUTCFullYear() !== year || d.getUTCMonth() !== month - 1 || d.getUTCDate() !== day) return null;
  return d;
}

function formatUtcDay(d: Date): string {
  const y = String(d.getUTCFullYear()).padStart(4, '0');
  const m = String(d.getUTCMonth() + 1).padStart(2, '0');
  const day = String(d.getUTCDate()).padStart(2, '0');
  return `${y}-${m}-${day}`;
}

function addUtcDays(d: Date, offset: number): Date {
  return new Date(d.getTime() + offset * 86400000);
}

/** Monday = row 0, Sunday = row 6. */
function mondayRow(d: Date): number {
  return (d.getUTCDay() + 6) % 7;
}

/**
 * Builds a 12-week (or `weeks` columns × 7 weekdays) heatmap matrix matching `TokenCalendarLayout`.
 */
export function buildTokenHeatmap(days: readonly UsageDay[], weeks: number = 12): TokenHeatmapGrid {
  if (!days.length || !Number.isFinite(weeks) || weeks <= 0) {
    return { weeks: 0, columns: [], months: [], todayCell: null };
  }
  const weekCount = Math.floor(weeks);
  if (weekCount <= 0) {
    return { weeks: 0, columns: [], months: [], todayCell: null };
  }

  let today: Date | null = null;
  const byDate = new Map<string, UsageTokens>();
  for (const day of days) {
    const parsed = parseUtcDay(day.date);
    if (!parsed) continue;
    if (!today || parsed.getTime() > today.getTime()) {
      today = parsed;
    }
    const key = formatUtcDay(parsed);
    const existing = byDate.get(key);
    byDate.set(key, existing ? addUsageTokens(existing, day.tokens) : day.tokens);
  }
  if (!today) {
    return { weeks: 0, columns: [], months: [], todayCell: null };
  }

  const todayRow = mondayRow(today);
  const monday = addUtcDays(today, -todayRow);
  const first = addUtcDays(monday, -7 * (weekCount - 1));

  const cellDates: Array<Array<string | null>> = [];
  const shownTotals: number[] = [];
  for (let c = 0; c < weekCount; c++) {
    const colDates: Array<string | null> = [];
    for (let r = 0; r < 7; r++) {
      const d = addUtcDays(first, 7 * c + r);
      if (d.getTime() > today.getTime()) {
        colDates.push(null);
      } else {
        const key = formatUtcDay(d);
        colDates.push(key);
        shownTotals.push(byDate.get(key)?.total ?? 0);
      }
    }
    cellDates.push(colDates);
  }

  const steps = heatLevels(shownTotals, 4);
  let stepIdx = 0;
  const columns: HeatmapCell[][] = [];
  for (let c = 0; c < weekCount; c++) {
    const col: HeatmapCell[] = [];
    for (let r = 0; r < 7; r++) {
      const key = cellDates[c][r];
      if (key === null) {
        col.push({
          column: c,
          row: r,
          date: null,
          level: -1,
          tokens: emptyUsageTokens(),
          isToday: false
        });
      } else {
        const level = steps[stepIdx++] ?? 0;
        col.push({
          column: c,
          row: r,
          date: key,
          level,
          tokens: byDate.get(key) ?? emptyUsageTokens(),
          isToday: c === weekCount - 1 && r === todayRow
        });
      }
    }
    columns.push(col);
  }

  const months: HeatmapMonthLabel[] = [];
  let lastMonth: number | null = null;
  for (let c = 0; c < weekCount; c++) {
    const d = addUtcDays(first, 7 * c);
    const starts = d.getUTCDate() <= 7;
    const month = d.getUTCMonth();
    if (!starts || (lastMonth !== null && month === lastMonth)) continue;
    if (months.length > 0 && c - months[months.length - 1].column < 3) {
      months.pop();
    }
    months.push({ column: c, month, label: SHORT_MONTHS[month] });
    lastMonth = month;
  }

  return {
    weeks: weekCount,
    columns,
    months,
    todayCell: { column: weekCount - 1, row: todayRow }
  };
}

export function rangeDaysForKey(range: UsageProjectRangeKey): number {
  if (range === 'today') return 1;
  if (range === '3d') return 3;
  return 7;
}

export function selectProjectRange(projects: UsageProjectsResponse, range: UsageProjectRangeKey): UsageProjectRange | null {
  if (!projects.ranges.length) return null;
  const wantedDays = rangeDaysForKey(range);
  return projects.ranges.find((r: UsageProjectRange) => r.days === wantedDays) ?? projects.ranges[projects.ranges.length - 1];
}

export function selectProjectBreakdown(detail: UsageProjectDetailResponse, range: UsageProjectRangeKey): UsageProjectBreakdown | null {
  if (!detail.ranges.length) return null;
  const wantedDays = rangeDaysForKey(range);
  return detail.ranges.find((r: UsageProjectBreakdown) => r.days === wantedDays) ?? detail.ranges[detail.ranges.length - 1];
}

/**
 * Ranks a range's projects largest-first and normalizes progress fractions against the largest item (`0..1`).
 */
export function rankProjectsForRange(projects: UsageProjectsResponse, range: UsageProjectRangeKey): RankedUsageProject[] {
  const selected = selectProjectRange(projects, range);
  if (!selected || !selected.projects.length) return [];
  const sorted = selected.projects.slice().sort((a: UsageProject, b: UsageProject) => {
    if (b.tokens.total !== a.tokens.total) return b.tokens.total - a.tokens.total;
    return a.key.localeCompare(b.key);
  });
  const top = Math.max(1, sorted[0].tokens.total, selected.notSplit.total);
  const whole = Math.max(1, selected.total.total);
  return sorted.map((project: UsageProject): RankedUsageProject => ({
    project,
    progressFraction: Math.max(0, Math.min(1, project.tokens.total / top)),
    sharePercent: Math.round(((project.share > 0 ? project.share : project.tokens.total / whole) * 1000)) / 10
  }));
}

export function rankUsageParts(parts: readonly UsagePart[]): RankedUsagePart[] {
  const nonZero = parts.filter((p: UsagePart) => p.tokens.total > 0);
  if (!nonZero.length) return [];
  const sorted = nonZero.slice().sort((a: UsagePart, b: UsagePart) => {
    if (b.tokens.total !== a.tokens.total) return b.tokens.total - a.tokens.total;
    return a.key.localeCompare(b.key);
  });
  const top = Math.max(1, sorted[0].tokens.total);
  const sum = Math.max(1, sorted.reduce((acc: number, item: UsagePart) => acc + item.tokens.total, 0));
  return sorted.map((part: UsagePart): RankedUsagePart => ({
    part,
    progressFraction: Math.max(0, Math.min(1, part.tokens.total / top)),
    sharePercent: Math.round((part.tokens.total / sum) * 1000) / 10
  }));
}

export function formatSharePercent(percent: number): string {
  if (percent > 0 && percent < 0.1) return '<0.1%';
  if (percent >= 10) return `${Math.round(percent)}%`;
  return `${Number(percent.toFixed(1))}%`;
}

export function formatHourLabel(hour: number): string {
  const h = Math.max(0, Math.min(23, Math.trunc(hour)));
  return String(h).padStart(2, '0') + ':00';
}

export function buildRecentHourlyActivity(hours: readonly UsageHour[], maxBars: number = 24): HourlyActivitySummary {
  if (!hours.length || maxBars <= 0) {
    return { bars: [], peakId: '', totalTokens: 0 };
  }
  const sorted = hours.slice().sort((a: UsageHour, b: UsageHour) => {
    if (a.t !== b.t) return a.t - b.t;
    if (a.date !== b.date) return a.date.localeCompare(b.date);
    return a.hour - b.hour;
  });
  const sliced = sorted.slice(Math.max(0, sorted.length - maxBars));
  let peak = 0;
  let peakId = '';
  let totalTokens = 0;
  for (let i = 0; i < sliced.length; i++) {
    const t = sliced[i].tokens.total;
    totalTokens += t;
    if (t >= peak) {
      peak = t;
      peakId = (sliced[i].date || String(sliced[i].t)) + ':' + String(sliced[i].hour);
    }
  }
  const denom = Math.max(1, peak);
  const bars: ActivityBarItem[] = sliced.map((entry: UsageHour): ActivityBarItem => {
    const id = (entry.date || String(entry.t)) + ':' + String(entry.hour);
    const shortClock = formatHourLabel(entry.hour);
    const shortDate = entry.date ? entry.date.slice(5) : '';
    return {
      id,
      label: shortDate ? shortDate + ' ' + shortClock : shortClock,
      shortLabel: shortClock,
      tokens: entry.tokens,
      fraction: entry.tokens.total > 0 ? Math.max(0.06, Math.min(1, entry.tokens.total / denom)) : 0,
      isPeak: id === peakId && peak > 0
    };
  });
  return { bars, peakId, totalTokens };
}

export function buildProjectActivityBars(
  detail: UsageProjectDetailResponse,
  range: UsageProjectRangeKey
): HourlyActivitySummary {
  if (range === 'today') {
    const rawHours = detail.hours;
    if (!rawHours.length) return { bars: [], peakId: '', totalTokens: 0 };
    const sorted = rawHours.slice().sort((a, b) => {
      if (a.t !== b.t) return a.t - b.t;
      return a.hour - b.hour;
    });
    let peak = 0;
    let peakId = '';
    let totalTokens = 0;
    for (const h of sorted) {
      totalTokens += h.tokens.total;
      const id = h.t > 0 ? 'h:' + String(h.t) + ':' + String(h.hour) : 'h:' + String(h.hour);
      if (h.tokens.total >= peak) {
        peak = h.tokens.total;
        peakId = id;
      }
    }
    const denom = Math.max(1, peak);
    const bars: ActivityBarItem[] = sorted.map((h): ActivityBarItem => {
      const id = h.t > 0 ? 'h:' + String(h.t) + ':' + String(h.hour) : 'h:' + String(h.hour);
      const lbl = formatHourLabel(h.hour);
      return {
        id,
        label: lbl,
        shortLabel: lbl,
        tokens: h.tokens,
        fraction: h.tokens.total > 0 ? Math.max(0.06, Math.min(1, h.tokens.total / denom)) : 0,
        isPeak: id === peakId && peak > 0
      };
    });
    return { bars, peakId, totalTokens };
  }
  const count = rangeDaysForKey(range);
  const sliced = detail.days.slice(Math.max(0, detail.days.length - count));
  if (!sliced.length) return { bars: [], peakId: '', totalTokens: 0 };
  let peak = 0;
  let peakId = '';
  let totalTokens = 0;
  for (const d of sliced) {
    totalTokens += d.tokens.total;
    if (d.tokens.total >= peak) {
      peak = d.tokens.total;
      peakId = d.date;
    }
  }
  const denom = Math.max(1, peak);
  const bars: ActivityBarItem[] = sliced.map((d: UsageDay): ActivityBarItem => ({
    id: d.date,
    label: d.date,
    shortLabel: d.date.slice(5),
    tokens: d.tokens,
    fraction: d.tokens.total > 0 ? Math.max(0.06, Math.min(1, d.tokens.total / denom)) : 0,
    isPeak: d.date === peakId && peak > 0
  }));
  return { bars, peakId, totalTokens };
}

export function rankMachineShares(machines: readonly UsageMachineShare[]): RankedUsagePart[] {
  const parts: UsagePart[] = machines.map((m: UsageMachineShare): UsagePart => ({
    key: m.id || m.name,
    name: m.name || m.id,
    tokens: m.tokens
  }));
  return rankUsageParts(parts);
}

export function rankAgentShares(agents: readonly UsageAgentShare[]): RankedUsagePart[] {
  const parts: UsagePart[] = agents.map((a: UsageAgentShare): UsagePart => ({
    key: a.agent,
    name: a.agent,
    tokens: a.tokens
  }));
  return rankUsageParts(parts);
}

export function rankUsagePlaces(places: readonly UsagePlace[]): RankedUsagePlace[] {
  const nonZero = places.filter((p: UsagePlace) => p.tokens.total > 0);
  if (!nonZero.length) return [];
  const sorted = nonZero.slice().sort((a: UsagePlace, b: UsagePlace) => {
    if (b.tokens.total !== a.tokens.total) return b.tokens.total - a.tokens.total;
    return a.place.localeCompare(b.place);
  });
  const top = Math.max(1, sorted[0].tokens.total);
  const sum = Math.max(1, sorted.reduce((acc: number, item: UsagePlace) => acc + item.tokens.total, 0));
  return sorted.map((place: UsagePlace): RankedUsagePlace => ({
    place,
    progressFraction: Math.max(0, Math.min(1, place.tokens.total / top)),
    sharePercent: Math.round((place.tokens.total / sum) * 1000) / 10
  }));
}

export function formatAgentDisplayName(key: string, notSplitLabel: string): string {
  const clean = key.trim().toLowerCase();
  if (!clean) return notSplitLabel;
  if (clean === 'claude') return 'Claude';
  if (clean === 'codex') return 'Codex';
  if (clean === 'gemini') return 'Gemini';
  if (clean === 'antigravity' || clean === 'agy') return 'Antigravity';
  if (clean === 'cursor' || clean === 'cursor-agent' || clean === 'cursor_agent' || clean === 'cursoragent') return 'Cursor';
  if (clean === 'opencode') return 'OpenCode';
  return key.trim();
}

export function formatLauncherDisplayName(
  key: string,
  terminalLabel: string,
  names?: Record<string, string>
): string {
  const clean = key.trim();
  if (!clean) return terminalLabel;
  const named = names ? names[clean] : undefined;
  if (named && named.trim()) return named.trim();
  return clean;
}

function formatDayInZone(nowMs: number, zone: string): string {
  const d = new Date(nowMs);
  if (zone) {
    try {
      const parts = new Intl.DateTimeFormat('en-CA', {
        timeZone: zone,
        year: 'numeric',
        month: '2-digit',
        day: '2-digit'
      }).formatToParts(d);
      let y = '';
      let m = '';
      let day = '';
      for (const part of parts) {
        if (part.type === 'year') y = part.value;
        else if (part.type === 'month') m = part.value;
        else if (part.type === 'day') day = part.value;
      }
      if (y && m && day) return y + '-' + m + '-' + day;
    } catch (_) {
      // Fall back to local calendar date below when the zone name is unsupported.
    }
  }
  const yyyy = String(d.getFullYear()).padStart(4, '0');
  const mm = String(d.getMonth() + 1).padStart(2, '0');
  const dd = String(d.getDate()).padStart(2, '0');
  return yyyy + '-' + mm + '-' + dd;
}

/**
 * Aggregate today's token total from `/api/v1/usage/days?days=2`.
 * Matches the current calendar day in `usage.zone` (or local date when absent).
 */
export function todayTokensFromUsageDays(raw: Object | null | undefined, nowMs: number = Date.now()): number {
  const parsed = parseUsageDaysResponse(raw);
  if (!parsed.days.length) return 0;
  const todayKey = formatDayInZone(nowMs, parsed.zone);
  let total = 0;
  for (let i = 0; i < parsed.days.length; i++) {
    const day = parsed.days[i];
    if (day.date === todayKey) total += day.tokens.total;
  }
  return total;
}

function metricsTodayTotal(usageObj: Record<string, Object> | null): number {
  if (!usageObj) return 0;
  const rawToday = usageObj['today'];
  if (typeof rawToday === 'number' && Number.isFinite(rawToday) && rawToday >= 0) {
    return Math.trunc(rawToday);
  }
  const today = asObject(rawToday);
  return today ? parseUsageTokens(today).total : 0;
}

/**
 * Aggregate today's token total across all machines from `/api/v1/metrics` (`machines[].usage.today`).
 */
export function todayTokensFromMetrics(raw: Object | null | undefined): number {
  const root = asObject(raw);
  if (!root) return 0;
  const machines = Array.isArray(root['machines']) ? (root['machines'] as Object[]) : [];
  let sum = 0;
  for (const item of machines) {
    const rec = asObject(item);
    sum += metricsTodayTotal(asObject(rec?.['usage']));
  }
  if (sum > 0) return sum;
  return metricsTodayTotal(asObject(root['usage']));
}

/** Adaptive days range: 140 (20w) on compact phones, 364 (1y, capped to 371) on wide foldables/tablets. */
export function adaptiveUsageDaysForWidth(widthVp: number): number {
  const desired = Number.isFinite(widthVp) && widthVp >= USAGE_WIDE_WIDTH_THRESHOLD_VP
    ? USAGE_DAYS_WIDE
    : USAGE_DAYS_COMPACT;
  return Math.max(1, Math.min(USAGE_DAYS_MAX, desired));
}

export function adaptiveHeatmapWeeksForWidth(widthVp: number): number {
  if (!Number.isFinite(widthVp) || widthVp < USAGE_WIDE_WIDTH_THRESHOLD_VP) return 20;
  return Math.min(52, Math.max(26, Math.floor(adaptiveUsageDaysForWidth(widthVp) / 7)));
}

export function compactCardHeatmapWeeksForWidth(widthVp: number): number {
  if (!Number.isFinite(widthVp) || widthVp <= 0) return 16;
  if (widthVp >= USAGE_WIDE_WIDTH_THRESHOLD_VP) return 28;
  if (widthVp >= 400) return 20;
  return 16;
}

export function usageDaysPathForWidth(widthVp: number): string {
  return '/api/v1/usage/days?days=' + String(adaptiveUsageDaysForWidth(widthVp));
}

/**
 * Evaluates `#21811` Usual-Day Pace comparison (ahead / on_pace / lighter vs usual by now,
 * plus projected end-of-day vs usual full day). Returns null when server omits `pace`.
 */
export function evaluateUsagePace(pace: UsagePace | null | undefined): UsagePaceSummary | null {
  if (!pace) return null;
  let deltaPercent: number | null = null;
  let direction: UsagePaceDirection = 'on_pace';
  if (pace.usualByNow > 0) {
    deltaPercent = Math.round((pace.today / pace.usualByNow - 1) * 100);
    if (deltaPercent > 5) direction = 'ahead';
    else if (deltaPercent < -5) direction = 'lighter';
    else direction = 'on_pace';
  } else if (pace.today > 0) {
    direction = 'ahead';
  }
  const scale = Math.max(1, pace.usualDay, pace.projected, pace.today);
  return {
    today: pace.today,
    usualByNow: pace.usualByNow,
    usualDay: pace.usualDay,
    projected: pace.projected,
    days: pace.days,
    deltaPercent,
    direction,
    usualProgressFraction: Math.max(0, Math.min(1, pace.usualByNow / scale)),
    todayProgressFraction: Math.max(0, Math.min(1, pace.today / scale)),
    projectedProgressFraction: Math.max(0, Math.min(1, pace.projected / scale))
  };
}

/**
 * Groups projects by the exact server `UsageProject.group` enum (`'development' | 'other' | 'unknown'`)
 * and tracks `not_split` tokens separately for the Dev vs Non-Dev summary bar and breakdown sections.
 */
export function summarizeProjectGroupSplit(
  projects: UsageProjectsResponse | null | undefined,
  range: UsageProjectRangeKey
): ProjectGroupSplitSummary | null {
  if (!projects) return null;
  const selected = selectProjectRange(projects, range);
  if (!selected) return null;
  const ranked = rankProjectsForRange(projects, range);
  const developmentProjects: RankedUsageProject[] = [];
  const otherProjects: RankedUsageProject[] = [];
  const unknownProjects: RankedUsageProject[] = [];
  let developmentTokens = 0;
  let otherTokens = 0;
  let unknownTokens = 0;
  for (const item of ranked) {
    if (item.project.group === 'development') {
      developmentProjects.push(item);
      developmentTokens += item.project.tokens.total;
    } else if (item.project.group === 'other') {
      otherProjects.push(item);
      otherTokens += item.project.tokens.total;
    } else {
      unknownProjects.push(item);
      unknownTokens += item.project.tokens.total;
    }
  }
  const notSplitTokens = selected.notSplit.total;
  const totalTokens = Math.max(selected.total.total, developmentTokens + otherTokens + unknownTokens + notSplitTokens);
  const denom = Math.max(1, totalTokens);
  return {
    days: selected.days,
    totalTokens,
    developmentTokens,
    otherTokens,
    unknownTokens,
    notSplitTokens,
    developmentShare: Math.max(0, Math.min(1, developmentTokens / denom)),
    otherShare: Math.max(0, Math.min(1, otherTokens / denom)),
    unknownAndNotSplitShare: Math.max(0, Math.min(1, (unknownTokens + notSplitTokens) / denom)),
    developmentProjects,
    otherProjects,
    unknownProjects,
    hasNotSplit: notSplitTokens > 0
  };
}

export interface UsageModelRowItem {
  readonly model: UsageModel;
  readonly displayName: string;
  readonly progressFraction: number;
  readonly sharePercent: number;
}

export interface UsageModelsSplitSummary {
  readonly days: number;
  readonly totalTokens: number;
  readonly slotted: UsageModelRowItem[];
  readonly otherModels: UsageModelRowItem[];
  readonly otherTokens: UsageTokens;
  readonly otherSharePercent: number;
  readonly unknownModel: UsageModelRowItem | null;
}

export interface UsageModelStackedSegment {
  readonly slot: number;
  readonly tokens: number;
  readonly fractionOfMax: number;
}

export interface UsageModelStackedColumn {
  readonly key: string;
  readonly label: string;
  readonly total: number;
  readonly segments: UsageModelStackedSegment[];
}

export interface UsageModelSlotMeta {
  readonly slot: number;
  readonly modelKey: string;
  readonly displayName: string;
}

export interface UsageModelChartData {
  readonly columns: UsageModelStackedColumn[];
  readonly maxTotal: number;
  readonly slots: UsageModelSlotMeta[];
}

export function hasUsageModels(projects: UsageProjectsResponse | null | undefined): boolean {
  if (!projects || !Array.isArray(projects.ranges)) return false;
  return projects.ranges.some((r: UsageProjectRange) => Array.isArray(r.models) && r.models.length > 0);
}

/**
 * Formats canonical model slugs cleanly while preserving distinct family/version tokens.
 */
export function formatModelDisplayName(rawKey: string, unknownLabel: string = ''): string {
  const trimmed = rawKey.trim();
  if (!trimmed) return unknownLabel;
  const slash = trimmed.lastIndexOf('/');
  const leaf = slash >= 0 && slash < trimmed.length - 1 ? trimmed.slice(slash + 1) : trimmed;
  // Strip trailing YYYYMMDD release stamp (e.g., claude-sonnet-4-5-20250929 -> claude-sonnet-4-5).
  return leaf.replace(/-\d{8}$/, '');
}

export function summarizeUsageModels(
  projects: UsageProjectsResponse | null | undefined,
  range: UsageProjectRangeKey
): UsageModelsSplitSummary | null {
  if (!projects) return null;
  const selected = selectProjectRange(projects, range);
  if (!selected) return null;
  const rawModels = selected.models ?? [];
  const totalTokens = selected.total.total;
  const denom = Math.max(1, totalTokens);

  const slottedRaw: UsageModel[] = [];
  const otherRaw: UsageModel[] = [];
  let unknownRaw: UsageModel | null = null;

  for (const m of rawModels) {
    if (!m.key) {
      unknownRaw = unknownRaw
        ? { key: '', slot: 0, share: unknownRaw.share + m.share, tokens: addUsageTokens(unknownRaw.tokens, m.tokens) }
        : m;
    } else if (m.slot >= 1 && m.slot <= 5) {
      slottedRaw.push(m);
    } else {
      otherRaw.push(m);
    }
  }

  slottedRaw.sort((a: UsageModel, b: UsageModel) => {
    if (b.tokens.total !== a.tokens.total) return b.tokens.total - a.tokens.total;
    return a.slot - b.slot;
  });
  otherRaw.sort((a: UsageModel, b: UsageModel) => {
    if (b.tokens.total !== a.tokens.total) return b.tokens.total - a.tokens.total;
    return a.key.localeCompare(b.key);
  });

  const otherTokens = sumUsageTokens(otherRaw.map((m: UsageModel) => m.tokens));
  const peak = Math.max(
    1,
    slottedRaw.reduce((max: number, m: UsageModel) => Math.max(max, m.tokens.total), 0),
    otherTokens.total,
    unknownRaw ? unknownRaw.tokens.total : 0
  );

  const toRow = (m: UsageModel): UsageModelRowItem => ({
    model: m,
    displayName: formatModelDisplayName(m.key),
    progressFraction: Math.max(0, Math.min(1, m.tokens.total / peak)),
    sharePercent: Math.round(((m.share > 0 ? m.share : m.tokens.total / denom) * 1000)) / 10
  });

  return {
    days: selected.days,
    totalTokens,
    slotted: slottedRaw.map(toRow),
    otherModels: otherRaw.map(toRow),
    otherTokens,
    otherSharePercent: Math.round(((otherTokens.total / denom) * 1000)) / 10,
    unknownModel: unknownRaw ? toRow(unknownRaw) : null
  };
}

/**
 * Builds stacked bar columns for `By model` matching `web/src/views/assistant/TokenProjects.tsx`:
 * Today uses 24 `model_hours`, 3d/7d slice the last 3/7 `model_days`.
 * Stack order keeps top-5 slots `[1..5]` anchored at the base and slot `0` (Other) on top.
 */
export function buildModelStackedColumns(
  projects: UsageProjectsResponse | null | undefined,
  range: UsageProjectRangeKey
): UsageModelChartData {
  if (!projects) return { columns: [], maxTotal: 0, slots: [] };
  const slotNames = new Map<number, string>();
  const orderedRanges = projects.ranges.slice().sort((a: UsageProjectRange, b: UsageProjectRange) => b.days - a.days);
  for (const r of orderedRanges) {
    for (const m of r.models ?? []) {
      if (m.slot >= 1 && m.slot <= 5 && m.key && !slotNames.has(m.slot)) {
        slotNames.set(m.slot, m.key);
      }
    }
  }
  const slots: UsageModelSlotMeta[] = [];
  for (let s = 1; s <= 5; s++) {
    const key = slotNames.get(s) ?? '';
    if (key) {
      slots.push({ slot: s, modelKey: key, displayName: formatModelDisplayName(key) });
    }
  }

  const rawEntries: Array<{ key: string; label: string; slotValues: number[] }> = [];
  if (range === 'today') {
    for (const h of projects.modelHours ?? []) {
      const hh = String(Math.max(0, Math.min(23, h.hour))).padStart(2, '0');
      rawEntries.push({
        key: 'h:' + String(h.t) + ':' + hh,
        label: hh,
        slotValues: h.slots
      });
    }
  } else {
    const count = rangeDaysForKey(range);
    const days = (projects.modelDays ?? []).slice(Math.max(0, (projects.modelDays ?? []).length - count));
    for (const d of days) {
      rawEntries.push({
        key: 'd:' + d.date,
        label: d.date.length >= 10 ? d.date.slice(5) : d.date,
        slotValues: d.slots
      });
    }
  }

  let maxTotal = 0;
  for (const item of rawEntries) {
    const sum = item.slotValues.reduce((acc: number, v: number) => acc + Math.max(0, v), 0);
    if (sum > maxTotal) maxTotal = sum;
  }

  const columns: UsageModelStackedColumn[] = rawEntries.map((item): UsageModelStackedColumn => {
    const slotOrder = [1, 2, 3, 4, 5, 0];
    const segments: UsageModelStackedSegment[] = [];
    let total = 0;
    for (const s of slotOrder) {
      const val = Math.max(0, item.slotValues[s] ?? 0);
      total += val;
      if (val > 0 && maxTotal > 0) {
        segments.push({
          slot: s,
          tokens: val,
          fractionOfMax: val / maxTotal
        });
      }
    }
    return {
      key: item.key,
      label: item.label,
      total,
      segments
    };
  });

  return { columns, maxTotal, slots };
}

export type ResourcesTodaySource = 'pace' | 'hours' | 'machines' | 'none';

export interface ResourcesTodaySummary {
  readonly todayTokens: number;
  readonly source: ResourcesTodaySource;
  readonly aheadPercent: number | null;
  readonly usualByNow: number;
  readonly usualDay: number;
  readonly projected: number;
  readonly daysWindow: number;
}

/**
 * Matches iOS `ResourcesTodaySummary` (`ResourcesSummary.swift` / `OverviewModel.swift` #262ed9f0fd):
 * - Today total: `pace.today` -> latest hub day sum in `/usage/hours?days=1` -> machine cards `usage.today` fallback.
 * - Comparison percentage: derived ONLY from `pace` when `usualByNow > 0` (never from partial-day vs full-day average).
 */
export function evaluateResourcesTodaySummary(
  hours: UsageHoursResponse | null | undefined,
  machinesTodayFallback: number = 0
): ResourcesTodaySummary {
  if (hours && hours.pace) {
    const pace = hours.pace;
    const aheadPercent = pace.usualByNow > 0
      ? Math.round((pace.today / pace.usualByNow - 1) * 100)
      : null;
    return {
      todayTokens: Math.max(0, pace.today),
      source: 'pace',
      aheadPercent,
      usualByNow: Math.max(0, pace.usualByNow),
      usualDay: Math.max(0, pace.usualDay),
      projected: Math.max(0, pace.projected),
      daysWindow: Math.max(0, pace.days)
    };
  }
  if (hours && hours.hours.length > 0) {
    const latestDate = hours.hours.reduce((acc: string, item: UsageHour) => (
      item.date && item.date > acc ? item.date : acc
    ), '');
    const dayHours = latestDate
      ? hours.hours.filter((item: UsageHour) => item.date === latestDate)
      : hours.hours;
    const sum = dayHours.reduce((acc: number, item: UsageHour) => acc + item.tokens.total, 0);
    return {
      todayTokens: Math.max(0, sum),
      source: 'hours',
      aheadPercent: null,
      usualByNow: 0,
      usualDay: 0,
      projected: 0,
      daysWindow: 0
    };
  }
  if (Number.isFinite(machinesTodayFallback) && machinesTodayFallback > 0) {
    return {
      todayTokens: Math.max(0, Math.round(machinesTodayFallback)),
      source: 'machines',
      aheadPercent: null,
      usualByNow: 0,
      usualDay: 0,
      projected: 0,
      daysWindow: 0
    };
  }
  return {
    todayTokens: 0,
    source: hours ? 'hours' : 'none',
    aheadPercent: null,
    usualByNow: 0,
    usualDay: 0,
    projected: 0,
    daysWindow: 0
  };
}

export interface ResourcesTodayCurve {
  readonly cumulative: number[];
  readonly usualCumulative: number[];
  readonly sparkline: number[];
  readonly usualSparkline: number[];
  readonly projectedEnd: number;
  readonly peak: number;
  readonly currentHourIndex: number;
}

/**
 * Computes a 24h cumulative token curve + sparkline (`0..1`) aligned with iOS `ResourcesTodayCurve`.
 */
export function buildResourcesTodayCurve(hours: UsageHoursResponse | null | undefined): ResourcesTodayCurve | null {
  if (!hours || hours.hours.length === 0) return null;
  const latestDate = hours.hours.reduce((acc: string, item: UsageHour) => (
    item.date && item.date > acc ? item.date : acc
  ), '');
  const dayHours = latestDate ? hours.hours.filter((item: UsageHour) => item.date === latestDate) : hours.hours;
  const hourly = new Array<number>(24).fill(0);
  let maxHourIdx = 0;
  for (const h of dayHours) {
    const idx = Math.max(0, Math.min(23, h.hour));
    hourly[idx] += Math.max(0, h.tokens.total);
    if (idx > maxHourIdx) maxHourIdx = idx;
  }
  const cumulative: number[] = [];
  let running = 0;
  for (let i = 0; i <= maxHourIdx; i++) {
    running += hourly[i];
    cumulative.push(running);
  }
  const usualHours = hours.pace?.usualHours ?? [];
  const usualCumulative: number[] = [];
  let usualRun = 0;
  for (let i = 0; i < 24; i++) {
    usualRun += Math.max(0, usualHours[i] ?? 0);
    usualCumulative.push(usualRun);
  }
  const projectedEnd = Math.max(running, hours.pace?.projected ?? 0);
  const peak = Math.max(
    1,
    cumulative.reduce((acc: number, v: number) => Math.max(acc, v), 0),
    usualCumulative.reduce((acc: number, v: number) => Math.max(acc, v), 0),
    projectedEnd
  );
  const sparkline = cumulative.map((v: number) => Math.max(0, Math.min(1, v / peak)));
  const usualSparkline = usualCumulative.map((v: number) => Math.max(0, Math.min(1, v / peak)));
  return {
    cumulative,
    usualCumulative,
    sparkline,
    usualSparkline,
    projectedEnd,
    peak,
    currentHourIndex: maxHourIdx
  };
}


