/**
 * Pure TypeScript privacy projection and state formatters for LiveViewLockScreenExtensionAbility
 * and LiveFormExtensionAbility. Zero platform or ArkUI imports.
 */

import { containsRootEscalationText, containsSecretOrCredentialText } from './XiaoYiInteractiveCardState.ts';

export type LockScreenPhase = 'needsYou' | 'working' | 'done' | 'none';
export type LockScreenMeetingPhase = 'upcoming' | 'live' | 'none';

interface RetiredMeeting {
  start: number;
  displaced: boolean;
}

/** Track native commits and confirmed cancellations, never speculative publish intents. */
export class MeetingEventFence {
  private revision: number = 0;
  private sampledAt: number = 0;
  private current: string = '';
  private currentOwner: string = '';
  private currentStart: number = 0;
  private retired: Map<string, RetiredMeeting> = new Map();

  isDisplaced(owner: string, id: string, start: number): boolean {
    return this.retired.get(JSON.stringify([owner, id, start]))?.displaced === true;
  }

  isEnded(owner: string, id: string, start: number): boolean {
    return this.retired.get(JSON.stringify([owner, id, start]))?.displaced === false;
  }

  isRetired(owner: string, id: string, start: number): boolean {
    return this.retired.has(JSON.stringify([owner, id, start]));
  }

  isFresh(sampledAt: number, revision?: number): boolean {
    if (!Number.isFinite(sampledAt)) return false;
    return revision === undefined ? sampledAt >= this.sampledAt : Number.isSafeInteger(revision) && revision > this.revision;
  }

  canAccept(owner: string, id: string, start: number, ended: boolean, sampledAt: number,
    revision?: number, restoreOverlap: boolean = false): boolean {
    if (!this.isFresh(sampledAt, revision) || !Number.isFinite(start)) return false;
    if (ended) {
      return id ? JSON.stringify([owner, id, start]) === this.current : !this.current || owner === this.currentOwner;
    }
    const prior = this.retired.get(JSON.stringify([owner, id, start]));
    return !prior || (prior.displaced && restoreOverlap && revision !== undefined &&
      (!this.current || this.currentOwner === owner));
  }

  /** End a cancelled or displaced occurrence without changing ownership of the visible surface. */
  endOffscreen(owner: string, id: string, start: number, sampledAt: number, revision: number,
    advanceRevision: boolean = true): boolean {
    const key = JSON.stringify([owner, id, start]);
    if (!id || key === this.current || !Number.isFinite(start) || !this.isFresh(sampledAt, revision)) return false;
    if (advanceRevision) {
      this.revision = revision;
      this.sampledAt = Math.max(this.sampledAt, sampledAt);
    }
    this.retire(key, start, false);
    return true;
  }

  /** Commit after the OS accepts the change, never while preparing a Want or awaiting IPC. */
  accept(owner: string, id: string, start: number, ended: boolean, sampledAt: number,
    revision?: number, restoreOverlap: boolean = false): boolean {
    if (!this.canAccept(owner, id, start, ended, sampledAt, revision, restoreOverlap)) return false;
    if (revision !== undefined) this.revision = revision;
    this.sampledAt = Math.max(this.sampledAt, sampledAt);
    this.switchTo(owner, ended ? '' : JSON.stringify([owner, id, start]), start);
    return true;
  }

  // A system dismissal or disabling Live View releases ownership without ending the calendar event.
  release(): void {
    this.current = '';
    this.currentOwner = '';
    this.currentStart = 0;
  }

  rollover(owner: string, id: string, start: number): void {
    this.switchTo(owner, JSON.stringify([owner, id, start]), start);
  }

  private retire(key: string, start: number, displaced: boolean): void {
    this.retired.set(key, { start: start, displaced: displaced });
    if (this.retired.size <= 128) return;
    // Insertion order is not chronological: an upcoming occurrence can precede a live one.
    let oldest = key;
    let earliest = start;
    this.retired.forEach((entry: RetiredMeeting, identity: string): void => {
      if (entry.start < earliest) {
        oldest = identity;
        earliest = entry.start;
      }
    });
    this.retired.delete(oldest);
  }

  private switchTo(owner: string, key: string, start: number): void {
    if (this.current === key) return;
    this.retired.delete(key);
    if (this.current) this.retire(this.current, this.currentStart, key !== '' && this.currentOwner === owner);
    this.current = key;
    this.currentOwner = owner;
    this.currentStart = start;
  }
}

export interface LockScreenSummaryState {
  workingCount: number;
  pendingCount: number;
  unreadCount: number;
  phase: LockScreenPhase;
  statusLabel: string;
  meetingPhase: LockScreenMeetingPhase;
  meetingLabel: string;
  targetEpochMs: number;
  startedAtEpochMs: number;
  autoJoin: boolean;
  swarmWorkingCount: number;
  swarmTotalCount: number;
  canApproveOnLockScreen: false;
  unlockRequiredForActions: true;
  redacted: boolean;
}

export interface LockScreenSanitizeResult {
  text: string;
  redacted: boolean;
}

export interface LiveFormSceneControl {
  id: 'check_status' | 'quick_ask' | 'view_watches';
  dest: 'agents' | 'assistant' | 'watches';
  titleKey: string;
}

export interface LiveFormCardState {
  formId: string;
  workingCount: number;
  pendingCount: number;
  watchesCount: number;
  borderRadius: number;
  controls: readonly LiveFormSceneControl[];
}

export const LIVE_FORM_CONTROLS: readonly LiveFormSceneControl[] = [
  { id: 'check_status', dest: 'agents', titleKey: 'xy2_liveform_check_status' },
  { id: 'quick_ask', dest: 'assistant', titleKey: 'xy2_liveform_quick_ask' },
  { id: 'view_watches', dest: 'watches', titleKey: 'xy2_liveform_view_watches' }
];

const LOCKSCREEN_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bbypasspermissions\b/i,
  /\bssh(?::\/\/|\s+-[a-zA-Z]|\s+[^\s]+@)/i,
  /\bid_(?:rsa|ed25519|ecdsa|dsa)\b/i,
  /\bkeychain\b/i,
  /\bcookie["']?\s*[:=]/i,
  /---\s*a\/|\+\+\+\s*b\//,
  /\bsecret_handoff\b|\bsecret_run\b/i,
  /\bbearer\s+[A-Za-z0-9._\-]{8,}/i,
  /(?:^|[^A-Za-z0-9])(?:[A-Za-z0-9_-]*?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password|passwd|passcode|pwd))["']?\s*[:=]\s*\S+/i,
  /[a-z][a-z0-9+.-]*:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /[?&][A-Za-z0-9_-]*(?:token|key|secret|sig|signature|auth|passwd|password|passcode|pwd)=[^&\s]+/i
];

function flag(value: Object | undefined): boolean {
  return value === true || value === 1 || value === '1' || value === 'true';
}

export function requiresLockRedaction(map: Record<string, Object>): boolean {
  return flag(map['locked']) || flag(map['lockScreenRedacted']) || flag(map['redacted']);
}

function readEpoch(value: Object | undefined): number {
  const ms = typeof value === 'string' && /^\d{1,16}$/.test(value) ? Number(value) : value;
  return typeof ms === 'number' && Number.isSafeInteger(ms) && ms > 0 ? ms : 0;
}

/** Custom cards can be rendered independently of the lock-screen extension. Never copy arbitrary strings when locked. */
export function projectLiveCardParams(params: Record<string, string>): Record<string, string> {
  if (!requiresLockRedaction(params)) return params;
  const safe: Record<string, string> = {};
  if (['meeting', 'recording', 'swarm', 'fleet'].includes(params['mode'])) safe['mode'] = params['mode'];
  if (['needsYou', 'working', 'done', 'none', 'upcoming', 'starting_soon', 'live', 'recording', 'paused',
    'uploading', 'active', 'waiting'].includes(params['phase'])) safe['phase'] = params['phase'];
  for (const key of ['needsYou', 'working', 'unread', 'total', 'progress']) {
    safe[key] = String(readNum(params, key));
  }
  safe['autoJoin'] = flag(params['autoJoin']) ? '1' : '0';
  safe['targetEpochMs'] = String(readEpoch(params['targetEpochMs']));
  safe['startedAtEpochMs'] = String(readEpoch(params['startedAtEpochMs']));
  return safe;
}

function readStr(map: Record<string, Object>, key: string): string {
  const val = map[key];
  return typeof val === 'string' ? val : '';
}

function readNum(map: Record<string, Object>, key: string): number {
  const val = map[key];
  if (typeof val === 'number' && Number.isFinite(val) && val >= 0) {
    return Math.min(999, Math.floor(val));
  }
  if (typeof val === 'string' && /^\d+$/.test(val.trim())) {
    return Math.min(999, Number(val.trim()));
  }
  return 0;
}

function clipText(raw: string, maxChars: number): string {
  const clean = (raw || '').replace(/[\u0000-\u001f\u007f]/g, ' ').replace(/\s+/g, ' ').trim();
  const chars = Array.from(clean);
  return chars.length <= maxChars ? clean : chars.slice(0, maxChars - 1).join('') + '…';
}

/**
 * Redact any secret, SSH, token, diff, or bypassPermissions text before display on the lock screen.
 * Returns an empty string with `redacted: true` whenever sensitive material is detected.
 */
export function sanitizeLockScreenText(raw: string): LockScreenSanitizeResult {
  const source = raw || '';
  const nfkc = typeof source.normalize === 'function' ? source.normalize('NFKC') : source;
  const spaced = nfkc
    .replace(/[\u0000-\u001f\u007f-\u009f]/g, ' ')
    .replace(/[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g, '')
    .replace(/\s+/g, ' ')
    .trim();
  if (!spaced) return { text: '', redacted: false };
  const stripped = nfkc
    .replace(/[\u0000-\u001f\u007f-\u009f\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g, '')
    .trim();
  if (
    containsSecretOrCredentialText(spaced) ||
    containsRootEscalationText(spaced) ||
    containsSecretOrCredentialText(stripped) ||
    containsRootEscalationText(stripped)
  ) {
    return { text: '', redacted: true };
  }
  for (let i = 0; i < LOCKSCREEN_SENSITIVE_PATTERNS.length; i++) {
    const pattern = LOCKSCREEN_SENSITIVE_PATTERNS[i];
    if (pattern.test(spaced) || pattern.test(stripped)) {
      return { text: '', redacted: true };
    }
  }
  return { text: clipText(spaced, 96), redacted: false };
}

/**
 * Parse untrusted lock-screen parameters into a strict privacy-safe LockScreenSummaryState.
 * Lock screen NEVER permits inline approval of secrets, bypassPermissions, or privileged actions.
 */
export function parseLockScreenState(params?: Record<string, Object>, locked: boolean = false): LockScreenSummaryState {
  const map: Record<string, Object> = params || {};
  const workingCount = readNum(map, 'workingCount') || readNum(map, 'working');
  const pendingCount = readNum(map, 'pendingCount') || readNum(map, 'needsYou');
  const unreadCount = readNum(map, 'unreadCount') || readNum(map, 'unread');

  const rawPhase = readStr(map, 'phase').trim();
  let phase: LockScreenPhase = 'none';
  if (rawPhase === 'needsYou' || rawPhase === 'working' || rawPhase === 'done' || rawPhase === 'none') {
    phase = rawPhase;
  } else if (pendingCount > 0) {
    phase = 'needsYou';
  } else if (workingCount > 0) {
    phase = 'working';
  } else if (unreadCount > 0) {
    phase = 'done';
  }

  const candidateLabel = readStr(map, 'statusLabel') || readStr(map, 'subtitle') || readStr(map, 'status');
  const sanitized = sanitizeLockScreenText(candidateLabel);
  const rawMeetingPhase = readStr(map, 'meetingPhase').trim() || (map['mode'] === 'meeting' ? rawPhase : '');
  const meetingPhase: LockScreenMeetingPhase =
    rawMeetingPhase === 'live'
      ? 'live'
      : rawMeetingPhase === 'upcoming' || rawMeetingPhase === 'starting_soon'
        ? 'upcoming'
        : 'none';
  const rawMeetingLabel = readStr(map, 'meetingLabel') || readStr(map, 'meetingTitle');
  const sanitizedMeeting = sanitizeLockScreenText(rawMeetingLabel);
  const rawLockDetails = map['lockDetails'];
  const statusDetailsDenied =
    rawLockDetails === false ||
    rawLockDetails === 0 ||
    readStr(map, 'lockDetails') === '0' ||
    readStr(map, 'lockDetails') === 'false';
  const meetingDetailsAllowed =
    rawLockDetails === true ||
    rawLockDetails === 1 ||
    readStr(map, 'lockDetails') === '1' ||
    readStr(map, 'lockDetails') === 'true';
  const swarmWorkingCount = readNum(map, 'swarmWorkingCount') || readNum(map, 'swarmWorking');
  const swarmTotalCount = Math.max(
    readNum(map, 'swarmTotalCount') || readNum(map, 'swarmTotal'),
    swarmWorkingCount
  );
  const rawDetail = readStr(map, 'detail');
  const rawCommand = readStr(map, 'command');
  // Check raw detail/command/mode flags too so sensitive state always forces redaction even if statusLabel was blank.
  const hasSensitiveHint = sanitizeLockScreenText(rawDetail).redacted ||
    sanitizeLockScreenText(rawCommand).redacted ||
    sanitizedMeeting.redacted ||
    readStr(map, 'mode') === 'bypassPermissions' ||
    readStr(map, 'planThen') === 'bypassPermissions';
  const anyRedacted = locked || requiresLockRedaction(map) || sanitized.redacted || hasSensitiveHint;

  return {
    workingCount: workingCount,
    pendingCount: pendingCount,
    unreadCount: unreadCount,
    phase: phase,
    statusLabel: anyRedacted || statusDetailsDenied ? '' : sanitized.text,
    meetingPhase: meetingPhase,
    targetEpochMs: readEpoch(map['targetEpochMs']),
    startedAtEpochMs: readEpoch(map['startedAtEpochMs']),
    autoJoin: flag(map['autoJoin']),
    meetingLabel: anyRedacted || !meetingDetailsAllowed ? '' : sanitizedMeeting.text,
    swarmWorkingCount: swarmWorkingCount,
    swarmTotalCount: swarmTotalCount,
    canApproveOnLockScreen: false,
    unlockRequiredForActions: true,
    redacted: anyRedacted
  };
}

/** Parse LiveForm LocalStorage parameters into bounded interactive widget state. */
export function parseLiveFormCardState(params?: Record<string, Object>): LiveFormCardState {
  const map: Record<string, Object> = params || {};
  const formId = clipText(readStr(map, 'formId'), 64);
  const workingCount = readNum(map, 'workingCount');
  const pendingCount = readNum(map, 'pendingCount');
  const watchesCount = readNum(map, 'watchesCount');
  const rawRadius = map['borderRadius'];
  const borderRadius = typeof rawRadius === 'number' && Number.isFinite(rawRadius) && rawRadius >= 0
    ? Math.min(48, rawRadius)
    : 16;

  return {
    formId: formId,
    workingCount: workingCount,
    pendingCount: pendingCount,
    watchesCount: watchesCount,
    borderRadius: borderRadius,
    controls: LIVE_FORM_CONTROLS
  };
}
