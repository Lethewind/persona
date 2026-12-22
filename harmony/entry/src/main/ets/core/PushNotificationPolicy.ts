/**
 * Pure-TS security, classification, link validation, and deduplication policy for PushKit
 * remote notifications and silent invalidations (Wave 76).
 * Self-contained (zero relative or `@kit.` imports) so child-process extensions and host Node
 * tests can load it without bundler or mock-hook coupling.
 */

export type PushActionKind = 'fleet' | 'silent_invalidate' | 'meeting_guard' | 'session_open' | 'alert';
export type PushInvalidationScope = '' | 'all' | 'meetings' | 'swarm' | 'inbox' | 'todos' | 'sessions';

export interface PushClassificationInput {
  channel: string;
  kind: string;
  hasFleet: boolean;
  category?: string;
  hasSessionRoute: boolean;
  silentFlag?: boolean;
}

export interface PushIntentClassification {
  action: PushActionKind;
  silent: boolean;
  invalidationScope: PushInvalidationScope;
}

export interface PushDedupeKeyInput {
  channel: string;
  action: PushActionKind;
  messageId?: string;
  relatedKey?: string;
  profile?: string;
  invalidationScope?: PushInvalidationScope;
}

const INVISIBLE_BIDI_RE: RegExp = /[\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/g;
const CONTROL_CHARS_RE: RegExp = /[\u0000-\u001f\u007f-\u009f]/g;
const ROUTE_FORBIDDEN_RE: RegExp = /[\u0000-\u001f\u007f-\u009f\u00ad\u200b-\u200f\u202a-\u202e\u2060-\u2069\ufeff]/;
const SENSITIVE_QUERY_RE: RegExp = /[?&][A-Za-z0-9_-]*(?:token|key|secret|sig|signature|auth|passwd|password|passcode|pwd|cookie|session_token|bearer)=[^&\s]+/i;

const PUSH_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\b(?:(?:sk|pk)[-_]|(?:ghp|gho|ghu|ghs|ghr)_|glpat-|xox[baprs]-|AKIA|AIza)[A-Za-z0-9_-]{8,}/,
  /\bbearer\s+[A-Za-z0-9._\-+/=]{8,}/i,
  /-----BEGIN(?:\s+[A-Z0-9]+){0,4}\s+PRIVATE\s+KEY-----/i,
  /(?:^|[^A-Za-z0-9])(?:[A-Za-z0-9_-]*?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|client[_-]?secret|private[_-]?key|secret[_-]?key|token|secret|password|passwd|passcode|pwd|cookie))["']?\s*[:=]\s*\S+/i,
  /[a-z][a-z0-9+.-]*:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /\b(?:ssh-rsa|ssh-ed25519|ecdsa-sha2-nistp\d+)\s+[A-Za-z0-9+/=]{16,}/i,
  /\bid_(?:rsa|ed25519|ecdsa|dsa)\b/i,
  /\bsecret_handoff\b|\bsecret_run\b/i,
  SENSITIVE_QUERY_RE
];

const EMBEDDED_WS_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bB[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*a[\t\r\n\v\f\ufeff]*r[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*r[\s\ufeff]+[A-Za-z0-9._\-+/=]{8,}/i,
  /-----[\t\r\n\v\f\ufeff]*B[\t\r\n\v\f\ufeff]*E[\t\r\n\v\f\ufeff]*G[\t\r\n\v\f\ufeff]*I[\t\r\n\v\f\ufeff]*N[\s\ufeff]+(?:[A-Z0-9]+[\s\ufeff]+){0,4}P[\t\r\n\v\f\ufeff]*R[\t\r\n\v\f\ufeff]*I[\t\r\n\v\f\ufeff]*V[\t\r\n\v\f\ufeff]*A[\t\r\n\v\f\ufeff]*T[\t\r\n\v\f\ufeff]*E[\s\ufeff]+K[\t\r\n\v\f\ufeff]*E[\t\r\n\v\f\ufeff]*Y-----/i
];

function decodePercentOnce(input: string): string {
  if (!input.includes('%')) return input;
  try {
    return decodeURIComponent(input);
  } catch (_) {
    return input.replace(/(?:%[0-9A-Fa-f]{2})+/g, (seq: string): string => {
      try {
        return decodeURIComponent(seq);
      } catch (_err) {
        return seq.replace(/%([0-7][0-9A-Fa-f])/g, (_m: string, hex: string): string =>
          String.fromCharCode(parseInt(hex, 16))
        );
      }
    });
  }
}

function decodePercentBounded(input: string, maxPasses: number = 4): string {
  let current = input;
  for (let i = 0; i < maxPasses; i++) {
    if (!current.includes('%')) break;
    const next = decodePercentOnce(current);
    if (next === current) break;
    current = next;
  }
  return current;
}

function testPatterns(candidate: string): boolean {
  if (!candidate) return false;
  for (let i = 0; i < PUSH_SENSITIVE_PATTERNS.length; i++) {
    if (PUSH_SENSITIVE_PATTERNS[i].test(candidate)) return true;
  }
  for (let i = 0; i < EMBEDDED_WS_SENSITIVE_PATTERNS.length; i++) {
    if (EMBEDDED_WS_SENSITIVE_PATTERNS[i].test(candidate)) return true;
  }
  return false;
}

/**
 * Multi-form credential scanner covering raw, NFKC, control/bidi-stripped, whitespace-collapsed,
 * and bounded 4-pass percent-decoded variants.
 */
export function containsSensitivePushSecret(raw: string | undefined | null): boolean {
  if (typeof raw !== 'string' || !raw) return false;
  const nfkc = typeof raw.normalize === 'function' ? raw.normalize('NFKC') : raw;
  const decoded = decodePercentBounded(nfkc, 4);
  const strippedRaw = nfkc.replace(CONTROL_CHARS_RE, '').replace(INVISIBLE_BIDI_RE, '');
  const strippedDecoded = decoded.replace(CONTROL_CHARS_RE, '').replace(INVISIBLE_BIDI_RE, '');
  const collapsedRaw = nfkc.replace(CONTROL_CHARS_RE, ' ').replace(INVISIBLE_BIDI_RE, '').replace(/\s+/g, ' ').trim();
  const collapsedDecoded = decoded.replace(CONTROL_CHARS_RE, ' ').replace(INVISIBLE_BIDI_RE, '').replace(/\s+/g, ' ').trim();
  return testPatterns(nfkc) ||
    testPatterns(decoded) ||
    testPatterns(strippedRaw) ||
    testPatterns(strippedDecoded) ||
    testPatterns(collapsedRaw) ||
    testPatterns(collapsedDecoded);
}

export function clipPushText(text: string, maxChars: number): string {
  const chars = Array.from(text || '');
  if (chars.length <= maxChars) return text || '';
  return chars.slice(0, Math.max(1, maxChars - 1)).join('') + '…';
}

export function sanitizePushDisplayText(
  raw: string | undefined | null,
  fallback: string,
  maxChars: number
): string {
  if (typeof raw !== 'string') return fallback;
  const nfkc = typeof raw.normalize === 'function' ? raw.normalize('NFKC') : raw;
  const cleaned = nfkc
    .replace(CONTROL_CHARS_RE, ' ')
    .replace(INVISIBLE_BIDI_RE, '')
    .replace(/\s+/g, ' ')
    .trim();
  if (!cleaned) return fallback;
  if (containsSensitivePushSecret(raw) || containsSensitivePushSecret(cleaned)) {
    return fallback;
  }
  return clipPushText(cleaned, maxChars);
}

export const ALLOWED_PUSH_PATHS: readonly string[] = [
  '/meetings',
  '/inbox',
  '/todos',
  '/sessions',
  '/swarms',
  '/agents',
  '/overview',
  '/health'
];

const ALLOWED_PUSH_PATH_SET: Set<string> = new Set<string>(ALLOWED_PUSH_PATHS);
const ALLOWED_OPEN_TABS: Set<string> = new Set<string>([
  'meetings',
  'inbox',
  'todos',
  'sessions',
  'swarms',
  'agents',
  'overview',
  'health'
]);
const PUSH_ROUTE_ID_RE: RegExp = /^[A-Za-z0-9._:-]+$/;

export function utf8ByteLength(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) bytes += 1;
    else if (code < 0x800) bytes += 2;
    else if (code >= 0xd800 && code <= 0xdbff) {
      if (i + 1 < text.length) {
        const next = text.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          bytes += 4;
          i++;
          continue;
        }
      }
      // Unpaired high surrogate encodes as U+FFFD (3 bytes) in TextEncoder.
      bytes += 3;
    } else {
      bytes += 3;
    }
  }
  return bytes;
}

export function sanitizePushRouteField(raw: string | undefined | null, maxLen: number = 128): string {
  if (typeof raw !== 'string') return '';
  if (!raw || raw.length > maxLen) return '';
  if (raw !== raw.trim()) return '';
  if (ROUTE_FORBIDDEN_RE.test(raw)) return '';
  if (raw.includes('..') || raw.includes('\\')) return '';
  if (!PUSH_ROUTE_ID_RE.test(raw)) return '';
  if (containsSensitivePushSecret(raw)) return '';
  return raw;
}

function validatePushQueryString(queryPart: string): boolean {
  if (!queryPart) return true;
  if (queryPart === '?') return true;
  if (!queryPart.startsWith('?')) return false;
  const seenKeys = new Set<string>();
  const pairs = queryPart.slice(1).split('&');
  for (let i = 0; i < pairs.length; i++) {
    const pair = pairs[i];
    if (!pair) continue;
    const eq = pair.indexOf('=');
    if (eq < 0) return false;
    const k = decodePercentBounded(pair.slice(0, eq), 2).toLowerCase();
    const v = decodePercentBounded(pair.slice(eq + 1), 2);
    if (seenKeys.has(k)) return false;
    seenKeys.add(k);
    if (k === 'tab' || k === 'dest') {
      if (!ALLOWED_OPEN_TABS.has(v.toLowerCase())) return false;
    } else if (k === 'id' || k === 'session' || k === 'machine' || k === 'profile' || k === 'manager' || k === 'recording_id') {
      if (!sanitizePushRouteField(v, 128)) return false;
    } else {
      return false;
    }
  }
  return true;
}

/**
 * Validates push deep links strictly against an explicit allowlist of app routes
 * (`/meetings`, `/inbox`, `/todos`, `/sessions`, `/swarms`, `/agents`, `/overview`, `/health`)
 * or `persona://open` with shared strict query validation and no fragments.
 */
export function sanitizePushLink(raw: string | undefined | null): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 512) return '';
  if (ROUTE_FORBIDDEN_RE.test(trimmed)) return '';
  if (trimmed.includes('\\') || trimmed.includes('..')) return '';
  const decoded = decodePercentBounded(trimmed, 4);
  if (ROUTE_FORBIDDEN_RE.test(decoded) || decoded.includes('..') || decoded.includes('\\')) {
    return '';
  }
  // Consistent fragment policy: disallow fragments on push links (Reviewer B P2 / Astra P2-R2-03).
  if (trimmed.includes('#') || decoded.includes('#')) {
    return '';
  }
  if (containsSensitivePushSecret(trimmed) || containsSensitivePushSecret(decoded)) {
    return '';
  }
  if (trimmed.startsWith('/')) {
    if (trimmed.startsWith('//')) return '';
    if (SENSITIVE_QUERY_RE.test(trimmed) || SENSITIVE_QUERY_RE.test(decoded)) return '';
    const qIdx = trimmed.indexOf('?');
    const rawPath = qIdx >= 0 ? trimmed.slice(0, qIdx) : trimmed;
    const queryPart = qIdx >= 0 ? trimmed.slice(qIdx) : '';
    const decodedPath = decodePercentBounded(rawPath, 4);
    if (!ALLOWED_PUSH_PATH_SET.has(rawPath) || !ALLOWED_PUSH_PATH_SET.has(decodedPath)) {
      return '';
    }
    if (!validatePushQueryString(queryPart)) {
      return '';
    }
    return trimmed;
  }
  const openMatch = /^persona:\/\/open(?:(\/[^?#]*)?(\?[^#]*)?)?$/i.exec(trimmed);
  if (openMatch) {
    if (SENSITIVE_QUERY_RE.test(trimmed) || SENSITIVE_QUERY_RE.test(decoded)) return '';
    const pathPart = openMatch[1] || '';
    if (pathPart && pathPart !== '/') {
      const decPath = decodePercentBounded(pathPart, 4);
      if (!ALLOWED_PUSH_PATH_SET.has(pathPart) || !ALLOWED_PUSH_PATH_SET.has(decPath)) {
        return '';
      }
    }
    const queryPart = openMatch[2] || '';
    if (!validatePushQueryString(queryPart)) {
      return '';
    }
    return trimmed;
  }
  return '';
}

export function normalizePushBadgeNumber(raw: Object | number | string | undefined | null): number | undefined {
  let num: number = NaN;
  if (typeof raw === 'number') {
    num = raw;
  } else if (typeof raw === 'string' && /^\s*\d{1,4}\s*$/.test(raw)) {
    num = Number(raw.trim());
  }
  if (!Number.isFinite(num)) return undefined;
  const intVal = Math.floor(num);
  if (intVal < 0 || intVal > 999 || intVal !== num) return undefined;
  return intVal;
}

export function resolveInvalidationScope(kindRaw: string): PushInvalidationScope {
  const k = (kindRaw || '').trim().toLowerCase();
  if (!k) return '';
  if (k === 'invalidate' || k === 'sync' || k === 'refresh' || k === 'background_sync' || k === 'data_sync') {
    return 'all';
  }
  if (k === 'meetings_updated' || k === 'meeting_updated' || k === 'meetings_invalidate' || k === 'calendar_updated') {
    return 'meetings';
  }
  if (k === 'swarm_updated' || k === 'swarms_updated' || k === 'swarm_invalidate') {
    return 'swarm';
  }
  if (k === 'inbox_updated' || k === 'inbox_invalidate') {
    return 'inbox';
  }
  if (k === 'todos_updated' || k === 'todo_updated' || k === 'todos_invalidate') {
    return 'todos';
  }
  if (k === 'sessions_updated' || k === 'session_updated' || k === 'agents_updated') {
    return 'sessions';
  }
  return '';
}

export function classifyPushIntent(input: PushClassificationInput): PushIntentClassification {
  if (input.hasFleet) {
    return { action: 'fleet', silent: input.channel === 'BACKGROUND' || input.silentFlag === true, invalidationScope: '' };
  }
  const scope = resolveInvalidationScope(input.kind);
  const isSilent = input.channel === 'BACKGROUND' || input.silentFlag === true || scope !== '';
  if (scope !== '' || input.channel === 'BACKGROUND' || input.silentFlag === true) {
    return {
      action: 'silent_invalidate',
      silent: true,
      invalidationScope: scope || 'all'
    };
  }
  if (input.category === 'MEETING_GUARD') {
    return { action: 'meeting_guard', silent: false, invalidationScope: '' };
  }
  if (input.hasSessionRoute) {
    return { action: 'session_open', silent: false, invalidationScope: '' };
  }
  return { action: 'alert', silent: isSilent, invalidationScope: '' };
}

/**
 * Returns a deterministic deduplication key ONLY when the push carries an explicit `messageId`,
 * or when a `silent_invalidate` push carries an explicit `relatedKey`.
 */
export function computePushDedupeKey(input: PushDedupeKeyInput): string {
  const msgId = sanitizePushRouteField(input.messageId || '', 128);
  if (msgId) {
    // Route fields may contain colons. Use a separator they cannot contain.
    return `msg:${input.channel}|${input.profile || ''}|${msgId}`;
  }
  if (input.action === 'silent_invalidate') {
    const rel = sanitizePushRouteField(input.relatedKey || '', 160);
    if (rel) {
      return `inv:${input.profile || ''}|${input.invalidationScope || 'all'}|${rel}`;
    }
  }
  return '';
}

export const PUSH_TOKEN_MAX_RETRIES: number = 4;

/** Equal jitter keeps even the earliest retry away from a failing Hub. Zero means stop. */
export function pushTokenRetryDelayMs(retryIndex: number, jitter: number = Math.random()): number {
  if (!Number.isInteger(retryIndex) || retryIndex < 0 || retryIndex >= PUSH_TOKEN_MAX_RETRIES) return 0;
  const half = 500 * Math.pow(2, retryIndex);
  const fraction = Number.isFinite(jitter) ? Math.min(1, Math.max(0, jitter)) : 0.5;
  return half + Math.floor(half * fraction);
}

/** One bound Hub, one retry budget per device token. Reset also fences queued timer callbacks. */
export class PushTokenRegistration {
  readonly registerToken: (token: string) => Promise<boolean>;
  private readonly notify: (registered: boolean, token: string) => void;
  private generation: number = 0;
  private retryIndex: number = 0;
  private timer: number = -1;
  private flight: Promise<boolean> | undefined;
  private acknowledged: boolean = false;

  // Unlike the generation's flight, a Hub's write tail survives rotation and rebinding.
  private readonly writes: Map<string, Promise<boolean>>;
  private readonly scope: string;

  constructor(
    registerToken: (token: string) => Promise<boolean>,
    notify: (registered: boolean, token: string) => void,
    writes: Map<string, Promise<boolean>> = new Map<string, Promise<boolean>>(),
    scope: string = ''
  ) {
    this.writes = writes;
    this.scope = scope;
    this.registerToken = registerToken;
    this.notify = notify;
  }

  get registered(): boolean {
    return this.acknowledged;
  }

  reset(): void {
    this.generation++;
    if (this.timer !== -1) clearTimeout(this.timer);
    this.timer = -1;
    this.retryIndex = 0;
    this.flight = undefined;
    this.acknowledged = false;
  }

  register(token: string): Promise<boolean> {
    if (this.flight) return this.flight;
    if (!token || this.acknowledged || this.timer !== -1 || this.retryIndex > PUSH_TOKEN_MAX_RETRIES) {
      return Promise.resolve(this.acknowledged);
    }
    const generation = this.generation;
    // Wait for the actual Hub write, not just its local acknowledgement fence. Superseded
    // queued generations skip dispatch entirely once the preceding write settles.
    const dispatch = async (): Promise<boolean> => {
      if (generation !== this.generation) return false;
      let ok = false;
      try {
        ok = await this.registerToken(token) === true;
      } catch (_) {}
      if (generation !== this.generation) return false;
      this.flight = undefined;
      this.acknowledged = ok;
      if (!ok) {
        const delay = pushTokenRetryDelayMs(this.retryIndex++);
        if (delay > 0) {
          this.timer = setTimeout((): void => {
            if (generation !== this.generation) return;
            this.timer = -1;
            void this.register(token);
          }, delay) as Object as number;
        }
      }
      this.notify(ok, token);
      return ok;
    };
    const previous = this.writes.get(this.scope) || Promise.resolve(false);
    const flight = previous.then(dispatch, dispatch);
    this.flight = flight;
    this.writes.set(this.scope, flight);
    const release = (): void => {
      if (this.writes.get(this.scope) === flight) this.writes.delete(this.scope);
    };
    flight.then(release, release);
    return flight;
  }
}

export const PUSH_DEDUPE_MAX_ENTRIES: number = 128;
export const PUSH_DEDUPE_DEFAULT_TTL_MS: number = 30_000;
export const PUSH_SILENT_INV_TTL_MS: number = 5_000;

export class PushDedupeCache {
  private readonly entries: Map<string, number> = new Map<string, number>();
  private readonly maxEntries: number;

  constructor(maxEntries: number = PUSH_DEDUPE_MAX_ENTRIES) {
    this.maxEntries = Math.max(8, Math.floor(maxEntries));
  }

  /**
   * Returns `true` when `key` was already recorded within `ttlMs`.
   * Clock-skew safe: if `nowMs < seenAt`, treats the old record as stale and refreshes it.
   */
  isDuplicateAndRecord(key: string, nowMs: number = Date.now(), ttlMs: number = PUSH_DEDUPE_DEFAULT_TTL_MS): boolean {
    if (!key) return false;
    const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? nowMs : Date.now();
    const safeTtl = Math.max(0, Math.floor(ttlMs));
    const prev = this.entries.get(key);
    if (prev !== undefined && safeNow >= prev && (safeNow - prev) < safeTtl) {
      return true;
    }
    this.entries.delete(key);
    this.entries.set(key, safeNow);
    while (this.entries.size > this.maxEntries) {
      const oldest = this.entries.keys().next();
      if (oldest.done) break;
      this.entries.delete(oldest.value);
    }
    return false;
  }

  clear(): void {
    this.entries.clear();
  }
}

export const PUSH_INVALIDATION_THROTTLE_MS: number = 3_000;
export const PUSH_INVALIDATION_MAX_OWNERS: number = 16;
export const PUSH_INVALIDATION_MAX_RETRIES: number = 3;

export interface PushInvalidationOwner {
  profile: string;
  manager: string;
}

export interface PushInvalidationHost {
  isActive: () => boolean;
  isReady: () => boolean;
  currentOwner: () => PushInvalidationOwner;
  runRefresh: (scope: PushInvalidationScope, owner: PushInvalidationOwner) => Promise<boolean>;
  nowMs?: () => number;
  scheduleTimer?: (cb: () => void, delayMs: number) => number;
  cancelTimer?: (handle: number) => void;
}

interface PendingInvalidationEntry {
  profile: string;
  manager: string;
  scope: PushInvalidationScope;
  failureCount: number;
  nextRetryAtMs: number;
  exhausted: boolean;
  retryEpoch: number;
  dirtyDuringFlight: boolean;
}

function ownerKeyOf(owner: PushInvalidationOwner): string {
  const p = (owner.profile || '').trim();
  const m = (owner.manager || '').trim();
  return p ? `${p}\u0000${m}` : '';
}

function mergeInvalidationScope(prev: PushInvalidationScope, next: PushInvalidationScope): PushInvalidationScope {
  if (!prev || next === 'all' || !next) return next || 'all';
  if (prev !== next) return 'all';
  return prev;
}

/**
 * Owner-scoped coalescing silent-invalidation coordinator (Astra P1-R2-01, Reviewer B P2):
 * - Keys pending invalidations by `(profile, manager)` so switching Hubs never consumes or leaks another Hub's work.
 * - Revalidates owner identity before calling `runRefresh()` AND before clearing pending state.
 * - Schedules bounded exponential retries (`3s`, `6s`, `12s`) on transient failures/rejections.
 */
export class PushInvalidationCoordinator {
  private readonly pendingByOwner: Map<string, PendingInvalidationEntry> = new Map<string, PendingInvalidationEntry>();
  private inFlight: boolean = false;
  private inFlightOwnerKey: string = '';
  private lastStartedAtMs: number = 0;
  private timerHandle: number = -1;
  private timerTargetAtMs: number = 0;
  private lifecycleEpoch: number = 0;
  private readonly throttleMs: number;

  constructor(throttleMs: number = PUSH_INVALIDATION_THROTTLE_MS) {
    this.throttleMs = Math.max(0, Math.floor(throttleMs));
  }

  get hasPending(): boolean {
    return this.pendingByOwner.size > 0;
  }

  hasPendingFor(owner: PushInvalidationOwner): boolean {
    const key = ownerKeyOf(owner);
    return key ? this.pendingByOwner.has(key) : false;
  }

  currentScopeFor(owner: PushInvalidationOwner): PushInvalidationScope {
    const key = ownerKeyOf(owner);
    if (!key) return '';
    return this.pendingByOwner.get(key)?.scope || '';
  }

  private now(host: PushInvalidationHost): number {
    return host.nowMs ? host.nowMs() : Date.now();
  }

  private clearTrailing(host: PushInvalidationHost): void {
    if (this.timerHandle !== -1) {
      if (host.cancelTimer) {
        host.cancelTimer(this.timerHandle);
      } else {
        clearTimeout(this.timerHandle);
      }
      this.timerHandle = -1;
      this.timerTargetAtMs = 0;
    }
  }

  private scheduleTrailing(host: PushInvalidationHost, delayMs: number, nowMs: number): void {
    const delay = Math.max(1, Math.floor(delayMs));
    const targetAtMs = nowMs + delay;
    if (this.timerHandle !== -1) {
      if (this.timerTargetAtMs > 0 && this.timerTargetAtMs <= targetAtMs) {
        return;
      }
      this.clearTrailing(host);
    }
    const scheduledEpoch = this.lifecycleEpoch;
    const cb = (): void => {
      if (this.lifecycleEpoch !== scheduledEpoch) return;
      this.timerHandle = -1;
      this.timerTargetAtMs = 0;
      this.flush(host);
    };
    this.timerTargetAtMs = targetAtMs;
    this.timerHandle = host.scheduleTimer
      ? host.scheduleTimer(cb, delay)
      : (setTimeout(cb, delay) as Object as number);
  }

  private recordOwnerFailure(
    latest: PendingInvalidationEntry,
    host: PushInvalidationHost,
    scheduleForCurrentOwner: boolean
  ): void {
    latest.failureCount++;
    if (latest.failureCount <= PUSH_INVALIDATION_MAX_RETRIES) {
      const failNow = this.now(host);
      const backoff = Math.max(1, this.throttleMs * Math.pow(2, latest.failureCount - 1));
      latest.nextRetryAtMs = failNow + backoff;
      if (scheduleForCurrentOwner && host.isActive()) {
        this.scheduleTrailing(host, backoff, failNow);
      }
    } else {
      latest.exhausted = true;
      latest.nextRetryAtMs = 0;
    }
  }

  enqueue(scope: PushInvalidationScope, host: PushInvalidationHost, owner?: PushInvalidationOwner): void {
    const resolvedOwner = owner || host.currentOwner();
    const key = ownerKeyOf(resolvedOwner);
    if (!key) return;
    const existing = this.pendingByOwner.get(key);
    if (existing) {
      existing.scope = mergeInvalidationScope(existing.scope, scope);
      existing.failureCount = 0;
      existing.nextRetryAtMs = 0;
      existing.exhausted = false;
      existing.retryEpoch++;
      if (this.inFlight && this.inFlightOwnerKey === key) {
        existing.dirtyDuringFlight = true;
      }
    } else {
      while (this.pendingByOwner.size >= PUSH_INVALIDATION_MAX_OWNERS) {
        const oldest = this.pendingByOwner.keys().next();
        if (oldest.done) break;
        this.pendingByOwner.delete(oldest.value);
      }
      this.pendingByOwner.set(key, {
        profile: resolvedOwner.profile,
        manager: resolvedOwner.manager,
        scope: scope || 'all',
        failureCount: 0,
        nextRetryAtMs: 0,
        exhausted: false,
        retryEpoch: 0,
        dirtyDuringFlight: this.inFlight && this.inFlightOwnerKey === key
      });
    }
    this.flush(host);
  }

  flush(host: PushInvalidationHost, forceResetRetry: boolean = false): void {
    const curOwner = host.currentOwner();
    const key = ownerKeyOf(curOwner);
    const curEntry = key ? this.pendingByOwner.get(key) : undefined;
    // Apply explicit foreground reset BEFORE single-flight/readiness guards so it is never lost (Astra P2-R4-01).
    if (forceResetRetry && curEntry) {
      curEntry.failureCount = 0;
      curEntry.nextRetryAtMs = 0;
      curEntry.exhausted = false;
      curEntry.retryEpoch++;
    }
    if (this.inFlight) return;
    if (!host.isActive() || !host.isReady()) return;
    if (!key || !curEntry) return;
    const entry = curEntry;
    if (entry.exhausted) return;
    const nowMs = this.now(host);
    let waitMs = 0;
    if (entry.nextRetryAtMs > 0) {
      const maxBackoff = Math.max(1, this.throttleMs) * Math.pow(2, PUSH_INVALIDATION_MAX_RETRIES);
      if (entry.nextRetryAtMs - nowMs > maxBackoff) {
        entry.nextRetryAtMs = nowMs + Math.max(1, this.throttleMs);
      }
      if (nowMs < entry.nextRetryAtMs) {
        waitMs = Math.max(waitMs, entry.nextRetryAtMs - nowMs);
      }
    }
    if (this.lastStartedAtMs > 0 && nowMs >= this.lastStartedAtMs) {
      const elapsed = nowMs - this.lastStartedAtMs;
      if (elapsed < this.throttleMs) {
        waitMs = Math.max(waitMs, this.throttleMs - elapsed);
      }
    }
    if (waitMs > 0) {
      this.scheduleTrailing(host, waitMs, nowMs);
      return;
    }
    this.clearTrailing(host);
    this.inFlight = true;
    this.inFlightOwnerKey = key;
    this.lastStartedAtMs = nowMs;
    entry.dirtyDuringFlight = false;
    const runScope = entry.scope || 'all';
    const runOwner: PushInvalidationOwner = { profile: entry.profile, manager: entry.manager };
    const launchedEntry = entry;
    const capturedRetryEpoch = entry.retryEpoch;
    const capturedLifecycleEpoch = this.lifecycleEpoch;
    let dispatched = false;
    const handleFailure = (): void => {
      if (this.lifecycleEpoch !== capturedLifecycleEpoch) return;
      this.inFlight = false;
      this.inFlightOwnerKey = '';
      const latest = this.pendingByOwner.get(key);
      const stillSameOwner = ownerKeyOf(host.currentOwner()) === key;
      const sameInstanceAndEpoch = latest === launchedEntry && latest.retryEpoch === capturedRetryEpoch;
      if (dispatched && latest && sameInstanceAndEpoch) {
        // Account dispatched failures even after an owner switch without arming old owner's timer over new owner (Astra P2-R4-02).
        this.recordOwnerFailure(latest, host, stillSameOwner);
        if (!stillSameOwner) {
          this.flush(host);
        }
        return;
      }
      this.flush(host);
    };
    Promise.resolve()
      .then((): Promise<boolean> => {
        if (
          this.lifecycleEpoch !== capturedLifecycleEpoch ||
          !host.isActive() ||
          !host.isReady() ||
          ownerKeyOf(host.currentOwner()) !== key ||
          this.pendingByOwner.get(key) !== launchedEntry
        ) {
          return Promise.resolve(false);
        }
        dispatched = true;
        return host.runRefresh(runScope, runOwner);
      })
      .then(
        (ok: boolean): void => {
          if (this.lifecycleEpoch !== capturedLifecycleEpoch) return;
          this.inFlight = false;
          this.inFlightOwnerKey = '';
          const latest = this.pendingByOwner.get(key);
          const stillSameOwner = ownerKeyOf(host.currentOwner()) === key;
          const sameInstance = latest === launchedEntry;
          const sameInstanceAndEpoch = sameInstance && latest.retryEpoch === capturedRetryEpoch;
          // P3-R5-01: A succeeding in-flight refresh consumes the same entry even if a same-owner foreground
          // reset bumped retryEpoch (avoiding one redundant refresh), while failure accounting still requires epoch match.
          if (ok && stillSameOwner && latest && sameInstance && !latest.dirtyDuringFlight) {
            this.pendingByOwner.delete(key);
          } else if (ok && stillSameOwner && latest) {
            latest.failureCount = 0;
            latest.nextRetryAtMs = 0;
            latest.exhausted = false;
            this.flush(host);
          } else if (!ok && dispatched && latest && sameInstanceAndEpoch) {
            this.recordOwnerFailure(latest, host, stillSameOwner);
            if (!stillSameOwner) {
              this.flush(host);
            }
          } else {
            this.flush(host);
          }
        },
        (): void => {
          handleFailure();
        }
      );
  }

  clearOwner(profile: string): void {
    const target = (profile || '').trim();
    if (!target) return;
    for (const key of Array.from(this.pendingByOwner.keys())) {
      const entry = this.pendingByOwner.get(key);
      if (entry && entry.profile === target) {
        this.pendingByOwner.delete(key);
      }
    }
  }

  dispose(host: PushInvalidationHost): void {
    this.lifecycleEpoch++;
    this.clearTrailing(host);
    this.pendingByOwner.clear();
    this.inFlight = false;
    this.inFlightOwnerKey = '';
  }
}
