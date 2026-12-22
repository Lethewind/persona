/**
 * Pure-TS privacy-safe summary snapshot for HarmonyOS Home Screen Service Widgets (`@kit.FormKit`).
 * Strictly excludes tokens, passwords, SSH keys, cookies, URLs with credentials, and message bodies.
 */

import { TokenFormat } from './TokenFormat.ts';

export const WIDGET_SNAPSHOT_VERSION: number = 1;
export const WIDGET_TOP_TITLE_MAX_LEN: number = 120;
export const WIDGET_TOKENS_MAX_LEN: number = 32;

/** Re-sample the original epoch on every bind; never add a refresh interval to a previous reading. */
export function countdownMs(targetEpochMs: number, nowMs: number): number {
  if (!Number.isFinite(targetEpochMs) || !Number.isFinite(nowMs) || targetEpochMs <= 0 || nowMs < 0) return 0;
  return Math.max(0, Math.floor(targetEpochMs - nowMs));
}

export function elapsedSinceMs(startedAtEpochMs: number, nowMs: number): number {
  return startedAtEpochMs > 0 ? countdownMs(nowMs, startedAtEpochMs) : 0;
}

export interface WidgetSnapshot {
  version: number;
  needsYouCount: number;
  workingCount: number;
  unreadCount: number;
  topTitle: string;
  todayTokens: string;
  openTodos: number;
  updatedAt: number;
  demoMode: boolean;
}

export interface WidgetSnapshotInput {
  version?: number;
  needsYouCount?: number;
  workingCount?: number;
  unreadCount?: number;
  topTitle?: string;
  todayTokens?: number | string;
  openTodos?: number;
  updatedAt?: number;
  demoMode?: boolean;
}

const SENSITIVE_VALUE_PATTERNS: RegExp[] = [
  /\bBearer\s+[A-Za-z0-9._\-]{8,}/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:ghp|gho|github_pat)_[A-Za-z0-9_]{8,}/i,
  /["']?(?:token|password|pwd|passcode|secret|apikey|api_key|access_token|refresh_token|client_secret|cookie)["']?\s*[:=]\s*\S+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z ]*PRIVATE KEY-----/i
];

function clampNonNegativeInt(value: Object | number | undefined, fallback: number = 0): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  return Math.max(0, Math.floor(value));
}

function sanitizeControlChars(raw: string): string {
  let out = '';
  for (let i = 0; i < raw.length; i++) {
    const code = raw.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      out += ' ';
    } else {
      out += raw.charAt(i);
    }
  }
  return out.replace(/\s+/g, ' ').trim();
}

function containsSensitiveValue(text: string): boolean {
  for (const pattern of SENSITIVE_VALUE_PATTERNS) {
    if (pattern.test(text)) return true;
  }
  return false;
}

function sanitizeTopTitle(value: Object | string | undefined): string {
  if (typeof value !== 'string') return '';
  const cleaned = sanitizeControlChars(value);
  if (!cleaned || containsSensitiveValue(cleaned)) return '';
  if (cleaned.length <= WIDGET_TOP_TITLE_MAX_LEN) return cleaned;
  return cleaned.slice(0, WIDGET_TOP_TITLE_MAX_LEN - 1).trimEnd() + '…';
}

export function formatCompactTokens(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '0';
  return TokenFormat.count(Math.floor(value));
}

function sanitizeTodayTokens(value: Object | number | string | undefined): string {
  if (typeof value === 'number') {
    return formatCompactTokens(value);
  }
  if (typeof value === 'string') {
    const cleaned = sanitizeControlChars(value);
    if (!cleaned || containsSensitiveValue(cleaned)) return '0';
    return cleaned.slice(0, WIDGET_TOKENS_MAX_LEN);
  }
  return '0';
}

export function defaultWidgetSnapshot(): WidgetSnapshot {
  return {
    version: WIDGET_SNAPSHOT_VERSION,
    needsYouCount: 0,
    workingCount: 0,
    unreadCount: 0,
    topTitle: '',
    todayTokens: '0',
    openTodos: 0,
    updatedAt: 0,
    demoMode: false
  };
}

export function buildWidgetSnapshot(input: WidgetSnapshotInput | Record<string, Object>): WidgetSnapshot {
  const rec = input as Record<string, Object>;
  const versionRaw = clampNonNegativeInt(rec['version'], WIDGET_SNAPSHOT_VERSION);
  return {
    version: versionRaw > 0 ? versionRaw : WIDGET_SNAPSHOT_VERSION,
    needsYouCount: clampNonNegativeInt(rec['needsYouCount'], 0),
    workingCount: clampNonNegativeInt(rec['workingCount'], 0),
    unreadCount: clampNonNegativeInt(rec['unreadCount'], 0),
    topTitle: sanitizeTopTitle(rec['topTitle']),
    todayTokens: sanitizeTodayTokens(rec['todayTokens']),
    openTodos: clampNonNegativeInt(rec['openTodos'], 0),
    updatedAt: clampNonNegativeInt(rec['updatedAt'], 0),
    demoMode: rec['demoMode'] === true
  };
}

export function serializeWidgetSnapshot(snapshot: WidgetSnapshot): string {
  return JSON.stringify(buildWidgetSnapshot(snapshot));
}

export function parseWidgetSnapshot(raw: string | undefined | null): WidgetSnapshot {
  if (typeof raw !== 'string' || !raw.trim()) {
    return defaultWidgetSnapshot();
  }
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      return defaultWidgetSnapshot();
    }
    return buildWidgetSnapshot(parsed as Record<string, Object>);
  } catch (_) {
    return defaultWidgetSnapshot();
  }
}

export function toFormBindingObject(snapshot: WidgetSnapshot, dimension: string = '2*4'): Record<string, Object> {
  const clean = buildWidgetSnapshot(snapshot);
  const validDim = dimension === '2*2' || dimension === '2*4' || dimension === '4*4' ? dimension : '2*4';
  const result: Record<string, Object> = {};
  result['version'] = clean.version;
  result['needsYouCount'] = clean.needsYouCount;
  result['workingCount'] = clean.workingCount;
  result['unreadCount'] = clean.unreadCount;
  result['topTitle'] = clean.topTitle;
  result['todayTokens'] = clean.todayTokens;
  result['openTodos'] = clean.openTodos;
  result['updatedAt'] = clean.updatedAt;
  result['demoMode'] = clean.demoMode;
  result['dimension'] = validDim;
  return result;
}
