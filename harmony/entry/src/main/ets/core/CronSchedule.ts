/**
 * Pure TypeScript 5-field scheduled task cron parser, validator, visual builder,
 * local next-run fallback, and strict wire payload builder.
 *
 * Wire contract aligned with `server/internal/assistant/schedule/schedule.go` and `schedule_cron.go`:
 *   - repeat: 'once' | 'daily' | 'interval' | 'cron'
 *   - cron: '<5-field>' or supported alias (@yearly/@annually/@monthly/@weekly/@daily/@midnight/@hourly)
 *   - NEVER emits `schedule_kind` or `tz` wire fields.
 *   - Rejects `TZ=`/`CRON_TZ=`, 6-field seconds, `@every`, unknown aliases, and <5 min minimum gap.
 *   - Preserves complex/custom cron expressions losslessly without normalizing them.
 */

export type ScheduleRepeatMode = 'once' | 'daily' | 'interval' | 'cron';

export type VisualCronKind = 'daily' | 'weekdays' | 'weekly' | 'monthly';

export interface VisualCronRule {
  readonly kind: VisualCronKind;
  readonly hour: number;
  readonly minute: number;
  readonly weekdays: number[];
  readonly dayOfMonth: number;
}

export interface CronPreset {
  readonly id: string;
  readonly labelKey: string;
  readonly cron: string;
}

export interface CronValidationResult {
  readonly valid: boolean;
  readonly normalized: string;
  readonly errorCode: string;
  readonly minGapMinutes: number;
}

export interface CronPreviewResult {
  readonly cron: string;
  readonly text: string;
  readonly timezone: string;
  readonly nextRuns: string[];
  readonly fromServer: boolean;
}

export interface SchedulePayloadInput {
  readonly id: string;
  readonly title: string;
  readonly prompt: string;
  readonly repeat: string;
  readonly at: string;
  readonly time: string;
  readonly weekdays: number[];
  readonly everyMinutes: number;
  readonly cron: string;
  readonly enabled: boolean;
  readonly sessionId: string;
  readonly permissionMode: string;
  readonly includePush: boolean;
  readonly push: string;
}

export const SCHEDULE_REPEAT_MODES: readonly ScheduleRepeatMode[] = ['once', 'daily', 'interval', 'cron'];

export const CRON_MIN_GAP_MINUTES: number = 5;

export const CRON_PRESETS: readonly CronPreset[] = [
  { id: 'weekdays_9am', labelKey: 'cron_preset_weekdays_9am', cron: '0 9 * * 1-5' },
  { id: 'daily_830', labelKey: 'cron_preset_daily_830', cron: '30 8 * * *' },
  { id: 'every_30m', labelKey: 'cron_preset_every_30m', cron: '*/30 * * * *' },
  { id: 'monday_9am', labelKey: 'cron_preset_monday_9am', cron: '0 9 * * 1' },
  { id: 'monthly_1st', labelKey: 'cron_preset_monthly_1st', cron: '0 9 1 * *' },
  { id: 'hourly', labelKey: 'cron_preset_hourly', cron: '0 * * * *' }
];

const CRON_ALIASES: Record<string, string> = {
  '@yearly': '0 0 1 1 *',
  '@annually': '0 0 1 1 *',
  '@monthly': '0 0 1 * *',
  '@weekly': '0 0 * * 0',
  '@daily': '0 0 * * *',
  '@midnight': '0 0 * * *',
  '@hourly': '0 * * * *'
};

const MONTH_NAMES: Record<string, number> = {
  jan: 1, feb: 2, mar: 3, apr: 4, may: 5, jun: 6,
  jul: 7, aug: 8, sep: 9, oct: 10, nov: 11, dec: 12
};

const DOW_NAMES: Record<string, number> = {
  sun: 0, mon: 1, tue: 2, wed: 3, thu: 4, fri: 5, sat: 6
};

const STRICT_INT = /^(0|[1-9]\d*)$/;

function parseStrictInt(raw: string, min: number, max: number): number | null {
  if (!STRICT_INT.test(raw)) return null;
  const n = Number(raw);
  return Number.isInteger(n) && n >= min && n <= max ? n : null;
}

function normalizeWhitespace(expr: string): string {
  return expr.trim().split(/\s+/).filter((part: string) => part.length > 0).join(' ');
}

function parseFieldAtom(token: string, min: number, max: number, names?: Record<string, number>, allowSevenAsZero: boolean = false): number | null {
  const lower = token.toLowerCase();
  if (names && Object.prototype.hasOwnProperty.call(names, lower)) {
    return names[lower];
  }
  if (!/^\d+$/.test(token)) return null;
  const val = Number(token);
  if (!Number.isInteger(val)) return null;
  if (allowSevenAsZero && val === 7) return 0;
  if (val < min || val > max) return null;
  return val;
}

interface ParsedFieldSet {
  readonly values: Set<number>;
  readonly wildcard: boolean;
}

function parseCronField(
  raw: string,
  min: number,
  max: number,
  names?: Record<string, number>,
  allowSevenAsZero: boolean = false
): ParsedFieldSet | null {
  if (!raw) return null;
  const wildcard = raw.startsWith('*');
  const out = new Set<number>();
  const parts = raw.split(',');
  for (const part of parts) {
    if (!part) return null;
    const slashParts = part.split('/');
    if (slashParts.length > 2) return null;
    const base = slashParts[0];
    let step = 1;
    if (slashParts.length === 2) {
      if (!/^\d+$/.test(slashParts[1])) return null;
      step = Number(slashParts[1]);
      if (!Number.isInteger(step) || step <= 0) return null;
    }

    if (base === '*') {
      for (let v = min; v <= max; v += step) {
        out.add(allowSevenAsZero && v === 7 ? 0 : v);
      }
      continue;
    }

    const dashIdx = base.indexOf('-');
    if (dashIdx >= 0) {
      if (base.indexOf('-', dashIdx + 1) >= 0) return null;
      const startToken = base.slice(0, dashIdx);
      const endToken = base.slice(dashIdx + 1);
      // Reject stepped range ending in 7 to match server sundaySeven() rule.
      if (allowSevenAsZero && slashParts.length === 2 && endToken === '7') return null;
      if (allowSevenAsZero && slashParts.length === 1 && startToken === '7' && endToken === '7') {
        out.add(0);
        continue;
      }
      const startVal = parseFieldAtom(startToken, min, max, names, false);
      let endVal: number | null = null;
      let wrapsSunday = false;
      if (allowSevenAsZero && endToken === '7') {
        endVal = 6;
        wrapsSunday = true;
      } else {
        endVal = parseFieldAtom(endToken, min, max, names, false);
      }
      if (startVal === null || endVal === null) return null;
      if (startVal > endVal && !wrapsSunday) return null;
      for (let v = startVal; v <= endVal; v += step) {
        out.add(v);
      }
      if (wrapsSunday) {
        out.add(0);
      }
      continue;
    }

    // Single value (optional step like 5/15 means 5..max by 15).
    // Match Go sundaySeven(): "7" is mapped only when bare (no "/step").
    const single = parseFieldAtom(base, min, max, names, allowSevenAsZero && slashParts.length === 1);
    if (single === null) return null;
    if (slashParts.length === 2) {
      for (let v = single; v <= max; v += step) {
        out.add(v);
      }
    } else {
      out.add(single);
    }
  }

  if (out.size === 0) return null;
  return { values: out, wildcard };
}

interface ParsedCronSpec {
  readonly normalized: string;
  readonly minutes: number[];
  readonly minuteSet: Set<number>;
  readonly hours: Set<number>;
  readonly dom: Set<number>;
  readonly domWildcard: boolean;
  readonly months: Set<number>;
  readonly dow: Set<number>;
  readonly dowWildcard: boolean;
  readonly minGapMinutes: number;
}

function computeMinimumGap(minutes: number[], hours: Set<number>): number {
  let gap = 24 * 60;
  for (let i = 1; i < minutes.length; i++) {
    const diff = minutes[i] - minutes[i - 1];
    if (diff < gap) gap = diff;
  }
  let adjacentHours = false;
  for (let h = 0; h < 24; h++) {
    if (hours.has(h) && hours.has((h + 1) % 24)) {
      adjacentHours = true;
      break;
    }
  }
  if (adjacentHours && minutes.length > 0) {
    const wrap = 60 - minutes[minutes.length - 1] + minutes[0];
    if (wrap < gap) gap = wrap;
  }
  return gap;
}

function hasReachableCronDate(
  dom: Set<number>,
  domWildcard: boolean,
  months: Set<number>,
  dow: Set<number>,
  dowWildcard: boolean
): boolean {
  // Scan a 5-year window from current year (matching robfig/cron's 5-year limit, covering leap years).
  const startYear = new Date().getUTCFullYear();
  const cursor = new Date(Date.UTC(startYear, 0, 1));
  const limitYear = startYear + 5;
  while (cursor.getUTCFullYear() <= limitYear) {
    const month = cursor.getUTCMonth() + 1;
    if (months.has(month)) {
      const domMatch = dom.has(cursor.getUTCDate());
      const dowMatch = dow.has(cursor.getUTCDay());
      const dayMatch = (!domWildcard && !dowWildcard) ? (domMatch || dowMatch) : (domMatch && dowMatch);
      if (dayMatch) return true;
    }
    cursor.setUTCDate(cursor.getUTCDate() + 1);
  }
  return false;
}

function parseCronInternal(expr: string): { spec: ParsedCronSpec | null; errorCode: string; normalized: string; minGap: number } {
  const normalized = normalizeWhitespace(expr || '');
  if (!normalized) {
    return { spec: null, errorCode: 'cron_err_empty', normalized: '', minGap: 0 };
  }
  const upper = normalized.toUpperCase();
  if (upper.startsWith('TZ=') || upper.startsWith('CRON_TZ=')) {
    return { spec: null, errorCode: 'cron_err_tz_forbidden', normalized, minGap: 0 };
  }
  let fields = normalized.split(' ');
  if (normalized.startsWith('@')) {
    const lowerHead = fields[0].toLowerCase();
    if (lowerHead === '@every') {
      return { spec: null, errorCode: 'cron_err_every_forbidden', normalized, minGap: 0 };
    }
    const aliasTarget = CRON_ALIASES[lowerHead];
    if (!aliasTarget || fields.length > 1) {
      return { spec: null, errorCode: 'cron_err_alias_invalid', normalized, minGap: 0 };
    }
    fields = aliasTarget.split(' ');
  }
  if (fields.length === 6) {
    return { spec: null, errorCode: 'cron_err_six_fields_forbidden', normalized, minGap: 0 };
  }
  if (fields.length !== 5) {
    return { spec: null, errorCode: 'cron_err_field_count', normalized, minGap: 0 };
  }

  const minSet = parseCronField(fields[0], 0, 59);
  if (!minSet) return { spec: null, errorCode: 'cron_err_minute', normalized, minGap: 0 };
  const hourSet = parseCronField(fields[1], 0, 23);
  if (!hourSet) return { spec: null, errorCode: 'cron_err_hour', normalized, minGap: 0 };
  const domSet = parseCronField(fields[2], 1, 31);
  if (!domSet) return { spec: null, errorCode: 'cron_err_dom', normalized, minGap: 0 };
  const monthSet = parseCronField(fields[3], 1, 12, MONTH_NAMES);
  if (!monthSet) return { spec: null, errorCode: 'cron_err_month', normalized, minGap: 0 };
  const dowSet = parseCronField(fields[4], 0, 6, DOW_NAMES, true);
  if (!dowSet) return { spec: null, errorCode: 'cron_err_dow', normalized, minGap: 0 };

  const minutes = Array.from(minSet.values).sort((a: number, b: number) => a - b);
  const minGap = computeMinimumGap(minutes, hourSet.values);
  if (minGap < CRON_MIN_GAP_MINUTES) {
    return { spec: null, errorCode: 'cron_err_too_frequent', normalized, minGap };
  }
  if (!hasReachableCronDate(domSet.values, domSet.wildcard, monthSet.values, dowSet.values, dowSet.wildcard)) {
    return { spec: null, errorCode: 'cron_err_never', normalized, minGap };
  }

  return {
    spec: {
      normalized,
      minutes,
      minuteSet: minSet.values,
      hours: hourSet.values,
      dom: domSet.values,
      domWildcard: domSet.wildcard,
      months: monthSet.values,
      dow: dowSet.values,
      dowWildcard: dowSet.wildcard,
      minGapMinutes: minGap
    },
    errorCode: '',
    normalized,
    minGap
  };
}

/** Validates a 5-field cron expression using the server's exact acceptance rules. */
export function validateCronExpression(expr: string): CronValidationResult {
  const parsed = parseCronInternal(expr);
  return {
    valid: parsed.spec !== null,
    normalized: parsed.normalized,
    errorCode: parsed.errorCode,
    minGapMinutes: parsed.minGap
  };
}

/**
 * Parses only canonical visual 5-field expressions into a visual builder model.
 * Complex expressions (steps, ranges, multiple hours, month restrictions, aliases,
 * non-canonical spacing/numbers) return `null` so the raw expression is preserved losslessly.
 */
export function parseVisualCron(expr: string): VisualCronRule | null {
  const trimmed = (expr || '').trim();
  if (!trimmed || trimmed.startsWith('@')) return null;
  const fields = trimmed.split(/\s+/);
  if (fields.length !== 5) return null;
  const minute = parseStrictInt(fields[0], 0, 59);
  const hour = parseStrictInt(fields[1], 0, 23);
  if (minute === null || hour === null) return null;
  if (fields[3] !== '*') return null;

  const domField = fields[2];
  const dowField = fields[4];

  if (domField === '*') {
    if (dowField === '*') {
      return { kind: 'daily', hour, minute, weekdays: [1, 2, 3, 4, 5, 6, 7], dayOfMonth: 1 };
    }
    if (dowField === '1-5') {
      return { kind: 'weekdays', hour, minute, weekdays: [1, 2, 3, 4, 5], dayOfMonth: 1 };
    }
    const rawDays = dowField.split(',');
    const days: number[] = [];
    for (const token of rawDays) {
      const normalized = token === '0' ? '7' : token;
      const d = parseStrictInt(normalized, 1, 7);
      if (d === null) return null;
      if (days.length > 0 && d <= days[days.length - 1]) return null;
      days.push(d);
    }
    if (days.length === 0) return null;
    return { kind: 'weekly', hour, minute, weekdays: days, dayOfMonth: 1 };
  }

  if (dowField !== '*') return null;
  const dom = parseStrictInt(domField, 1, 31);
  if (dom === null) return null;
  return { kind: 'monthly', hour, minute, weekdays: [1], dayOfMonth: dom };
}

/** Compiles a visual builder rule into a canonical 5-field cron expression. */
export function compileVisualCron(rule: VisualCronRule): string {
  const minute = Math.max(0, Math.min(59, Math.trunc(rule.minute)));
  const hour = Math.max(0, Math.min(23, Math.trunc(rule.hour)));
  if (rule.kind === 'daily') {
    return `${minute} ${hour} * * *`;
  }
  if (rule.kind === 'weekdays') {
    return `${minute} ${hour} * * 1-5`;
  }
  if (rule.kind === 'monthly') {
    const dom = Math.max(1, Math.min(31, Math.trunc(rule.dayOfMonth)));
    return `${minute} ${hour} ${dom} * *`;
  }
  const uniqueDays = Array.from(new Set(
    rule.weekdays
      .map((d: number) => Math.trunc(d))
      .filter((d: number) => d >= 1 && d <= 7)
  )).sort((a: number, b: number) => a - b);
  const days = uniqueDays.length > 0 ? uniqueDays : [1];
  return `${minute} ${hour} * * ${days.join(',')}`;
}

export function isComplexCronExpression(expr: string): boolean {
  const trimmed = (expr || '').trim();
  if (!trimmed) return false;
  return parseVisualCron(trimmed) === null;
}

export function buildCronPreviewPath(expr: string): string {
  return '/api/v1/assistant/tasks/cron?cron=' + encodeURIComponent(normalizeWhitespace(expr));
}

export function parseCronPreviewResponse(raw: Record<string, Object> | null | undefined): CronPreviewResult | null {
  if (!raw || typeof raw !== 'object') return null;
  const cron = typeof raw['cron'] === 'string' ? (raw['cron'] as string) : '';
  if (!cron) return null;
  const text = typeof raw['text'] === 'string' ? (raw['text'] as string) : '';
  const timezone = typeof raw['timezone'] === 'string' ? (raw['timezone'] as string) : '';
  const rawRuns = Array.isArray(raw['next_runs']) ? (raw['next_runs'] as Object[]) : [];
  const nextRuns: string[] = [];
  for (const item of rawRuns) {
    if (typeof item === 'string' && item.trim()) nextRuns.push(item.trim());
  }
  return { cron, text, timezone, nextRuns, fromServer: true };
}

function dayMatchesSpec(spec: ParsedCronSpec, dayOfMonth: number, dayOfWeek: number): boolean {
  const domMatch = spec.dom.has(dayOfMonth);
  const dowMatch = spec.dow.has(dayOfWeek);
  if (!spec.domWildcard && !spec.dowWildcard) {
    return domMatch || dowMatch; // Vixie OR when both DOM & DOW are restricted
  }
  return domMatch && dowMatch;
}

function localOffsetMs(instantMs: number): number {
  return -new Date(instantMs).getTimezoneOffset() * 60_000;
}

function localWallClockUtcMs(instantMs: number): number {
  const d = new Date(instantMs);
  return Date.UTC(
    d.getFullYear(),
    d.getMonth(),
    d.getDate(),
    d.getHours(),
    d.getMinutes(),
    d.getSeconds(),
    d.getMilliseconds()
  );
}

function showsLocalWall(d: Date, year: number, month: number, day: number, hour: number, minute: number): boolean {
  return d.getFullYear() === year &&
    d.getMonth() === month &&
    d.getDate() === day &&
    d.getHours() === hour &&
    d.getMinutes() === minute;
}

function localWallInstantMs(wallUtcMs: number): number {
  const w = new Date(wallUtcMs);
  const year = w.getUTCFullYear();
  const month = w.getUTCMonth();
  const day = w.getUTCDate();
  const hour = w.getUTCHours();
  const minute = w.getUTCMinutes();
  const t = new Date(year, month, day, hour, minute, 0, 0);
  const beforeOff = localOffsetMs(t.getTime() - 12 * 3600_000);
  if (!showsLocalWall(t, year, month, day, hour, minute)) {
    const exactUtc = Date.UTC(year, month, day, hour, minute, 0, 0);
    return exactUtc - beforeOff;
  }
  const off = localOffsetMs(t.getTime());
  if (beforeOff > off) {
    const earlier = new Date(t.getTime() - (beforeOff - off));
    if (showsLocalWall(earlier, year, month, day, hour, minute)) {
      return earlier.getTime();
    }
  }
  return t.getTime();
}

function nextWallSpecMatchUtcMs(spec: ParsedCronSpec, afterWallUtcMs: number, maxWallUtcMs: number): number | null {
  const cursor = new Date(afterWallUtcMs);
  cursor.setUTCSeconds(0, 0);
  cursor.setUTCMinutes(cursor.getUTCMinutes() + 1);
  let guard = 0;
  while (cursor.getTime() <= maxWallUtcMs && guard < 150000) {
    guard++;
    const month = cursor.getUTCMonth() + 1;
    if (!spec.months.has(month)) {
      cursor.setUTCMonth(cursor.getUTCMonth() + 1, 1);
      cursor.setUTCHours(0, 0, 0, 0);
      continue;
    }
    const dom = cursor.getUTCDate();
    const dow = cursor.getUTCDay();
    if (!dayMatchesSpec(spec, dom, dow)) {
      cursor.setUTCDate(dom + 1);
      cursor.setUTCHours(0, 0, 0, 0);
      continue;
    }
    const hour = cursor.getUTCHours();
    if (!spec.hours.has(hour)) {
      cursor.setUTCHours(hour + 1, 0, 0, 0);
      continue;
    }
    const minute = cursor.getUTCMinutes();
    if (!spec.minuteSet.has(minute)) {
      const nextMin = spec.minutes.find((m: number) => m > minute);
      if (nextMin !== undefined) {
        cursor.setUTCMinutes(nextMin, 0, 0);
      } else {
        cursor.setUTCHours(hour + 1, 0, 0, 0);
      }
      continue;
    }
    return cursor.getTime();
  }
  return null;
}

function nextLocalCronInstantMs(spec: ParsedCronSpec, afterMs: number): number | null {
  let wall = localWallClockUtcMs(afterMs);
  const afterOff = localOffsetMs(afterMs);
  const prevOff = localOffsetMs(afterMs - 12 * 3600_000);
  if (afterOff > prevOff) {
    const gapMs = afterOff - prevOff;
    if (localOffsetMs(afterMs - gapMs) < afterOff) {
      wall -= gapMs;
    }
  }
  const maxWallUtcMs = wall + 5 * 366 * 24 * 60 * 60 * 1000;
  let best: number | null = null;
  let stop = 0;
  for (let iter = 0; iter < 1000; iter++) {
    const matched = nextWallSpecMatchUtcMs(spec, wall, maxWallUtcMs);
    if (matched === null) break;
    wall = matched;
    if (best !== null && wall >= stop) break;
    const at = localWallInstantMs(wall);
    if (at > afterMs && (best === null || at < best)) {
      best = at;
      stop = localWallClockUtcMs(best);
      if (wall >= stop) break;
    }
  }
  return best;
}

/**
 * Local fallback calculating up to `count` upcoming ISO-8601 run timestamps
 * when the hub preview endpoint is unreachable or unsupported.
 */
export function computeLocalNextRuns(expr: string, count: number = 5, nowMs: number = Date.now()): string[] {
  const parsed = parseCronInternal(expr);
  if (!parsed.spec || !Number.isFinite(count) || count <= 0) return [];
  const limit = Math.trunc(count);
  if (limit <= 0) return [];
  const spec = parsed.spec;
  const results: string[] = [];
  let after = Number.isFinite(nowMs) ? nowMs : Date.now();
  while (results.length < limit) {
    const next = nextLocalCronInstantMs(spec, after);
    if (next === null) break;
    results.push(new Date(next).toISOString());
    after = next;
  }
  return results;
}

export function buildLocalCronPreview(expr: string, nowMs: number = Date.now()): CronPreviewResult | null {
  const validation = validateCronExpression(expr);
  if (!validation.valid) return null;
  let timezone = 'UTC';
  try {
    const resolved = Intl.DateTimeFormat().resolvedOptions().timeZone;
    if (resolved) timezone = resolved;
  } catch (_) {}
  return {
    cron: validation.normalized,
    text: '',
    timezone,
    nextRuns: computeLocalNextRuns(validation.normalized, 5, nowMs),
    fromServer: false
  };
}

/**
 * Builds the exact wire JSON payload for POST/PUT /api/v1/assistant/tasks.
 * Strictly omits forbidden fields (`schedule_kind`, `tz`).
 */
export function buildScheduleTaskPayload(input: SchedulePayloadInput): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['title'] = input.title.trim();
  payload['prompt'] = input.prompt;
  payload['repeat'] = input.repeat;
  payload['time'] = input.repeat === 'daily' ? input.time : '';
  payload['weekdays'] = input.repeat === 'daily' ? input.weekdays.slice() : [];
  payload['every_minutes'] = input.repeat === 'interval' ? input.everyMinutes : 0;
  payload['enabled'] = input.enabled;
  payload['session_id'] = input.sessionId;
  payload['permission_mode'] = input.permissionMode;
  if (input.repeat === 'cron') {
    payload['cron'] = input.cron.trim();
  } else {
    payload['cron'] = '';
  }
  if (input.id) {
    payload['id'] = input.id;
  }
  if (input.includePush) {
    payload['push'] = input.push;
  }
  if (input.repeat === 'once' && input.at.trim()) {
    payload['at'] = input.at.trim();
  }
  return payload;
}

export function formatCronRunTimestamp(iso: string, timezone: string = ''): string {
  const ms = Date.parse(iso);
  if (!Number.isFinite(ms)) return iso;
  const date = new Date(ms);
  const opts: Intl.DateTimeFormatOptions = {
    weekday: 'short',
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23'
  };
  try {
    if (timezone && timezone !== 'Local') {
      return new Intl.DateTimeFormat(undefined, { ...opts, timeZone: timezone }).format(date);
    }
    return new Intl.DateTimeFormat(undefined, opts).format(date);
  } catch (_) {
    const mm = String(date.getMonth() + 1).padStart(2, '0');
    const dd = String(date.getDate()).padStart(2, '0');
    const hh = String(date.getHours()).padStart(2, '0');
    const mi = String(date.getMinutes()).padStart(2, '0');
    return `${mm}-${dd} ${hh}:${mi}`;
  }
}
