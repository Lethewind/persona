/**
 * Pure-TS cross-device UI continuation state (`EntryAbility.onContinue` / `onWindowStageRestore`).
 * Strictly whitelists non-secret navigation state and drops credentials, tokens and private paths.
 * Self-contained (zero relative imports) for Node test isolation.
 */

export const CONTINUATION_STATE_VERSION: number = 2;
export const CONTINUATION_MAX_SECTION: number = 13;
export const CONTINUATION_MAX_ID_LEN: number = 128;
export const CONTINUATION_MAX_PROFILE_SCOPE_LEN: number = 80;
export const CONTINUATION_MAX_MANAGER_ID_LEN: number = 80;
export const CONTINUATION_MAX_DRAFT_PREVIEW_LEN: number = 2000;
export const CONTINUATION_MAX_WORKBENCH_TAB: number = 2;

// Reserve headroom for the other Want parameters, including JSON escaping.
export const CONTINUATION_MAX_BYTES: number = 4096;
export const CONTINUATION_MAX_CLOCK_SKEW_MS: number = 5000;
export const CONTINUATION_TTL_MS: number = 5 * 60 * 1000;

export interface ContinuationScope {
  profileScope: string;
  managerId: string;
  demoMode: boolean;
}

export interface ContinuationTarget extends ContinuationScope {
  routeKind: string;
  machineId: string;
  sessionId: string;
}

export interface ContinuationScroll {
  id: string;
  offset: number;
  atEnd: boolean;
  clearFloorSeq?: number;
}

export interface ContinuationState extends ContinuationTarget {
  createdAtMs: number;
  expiresAtMs: number;
  scroll?: ContinuationScroll;
  version: number;
  section: number;
  draftPreview: string;
  workbenchTab: number;
  inspectorOpen: boolean;
}

export type ContinuationSnapshot = ContinuationState;

export interface ContinuationStateInput {
  version?: number;
  createdAtMs?: number;
  expiresAtMs?: number;
  scroll?: ContinuationScroll;
  section?: number;
  routeKind?: string;
  machineId?: string;
  sessionId?: string;
  draftPreview?: string;
  workbenchTab?: number;
  inspectorOpen?: boolean;
  demoMode?: boolean;
  profileScope?: string;
  managerId?: string;
}

const ALLOWED_ROUTE_KINDS: readonly string[] = [
  '',
  'conversation',
  'session',
  'todo',
  'knowledge',
  'health',
  'inbox',
  'settings',
  'projects',
  'agents',
  'devices',
  'recordings',
  'overview',
  'resources',
  'meetings',
  'swarm'
];

const PRIVATE_PATH = /\/(?:data\/(?:storage|app|user|data|service)|storage|private\/var|Users|home|sandbox)(?:\/|$)/i;
const CONTINUATION_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /(?:file|fd|datashare|content):\/\//i,
  /\b(?:credential[s]?|auth|session[-_]?id|database[-_]?url)["']?\s*[:=]\s*\S+/i,
  /\beyJ[\w-]+\.[\w-]+\.[\w-]+/,
  /\b[a-z][a-z0-9+.-]{0,31}:\/\/[^/\s]+@/i,
  /\bBearer\s+(?!of\b)\S+/i,
  /\bAuthorization\s*[:=]\s*(?:Bearer|Basic|Digest|Token)\s+\S+/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:(?:ghp|gho|ghu|ghs|ghr)_|glpat-)[A-Za-z0-9_\-]{8,}/i,
  /\bgithub_pat_[A-Za-z0-9_]{12,}/i,
  /\bAIza[0-9A-Za-z_\-]{16,}/,
  /\bxox[baprs]-[A-Za-z0-9\-]{8,}/i,
  /\bAKIA[0-9A-Z]{16}\b/,
  /["']?(?:x[-_]?)?(?:api[-_]?key|access[-_]?token|refresh[-_]?token|auth[-_]?token|client[-_]?secret|session[-_]?token|private[-_]?key|token|password|passwd|pwd|passcode|secret|cookie|authorization)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|\S+)/i,
  /[?&](?:pwd|passcode|password|passwd|token|api[-_]?key|access[-_]?token|secret|auth|sig|signature|key)=[^&#\s]+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----/i
];

const CONTROL_AND_INVISIBLE_RE: RegExp = /[\u0000-\u001f\u007f\u00ad\u034f\u061c\u180e\u200b-\u200f\u202a-\u202e\u2060-\u206f\ufeff]/g;
const NON_WS_CONTROL_AND_INVISIBLE_RE: RegExp = /[\u0000-\u0008\u000e-\u001f\u007f\u00ad\u034f\u061c\u180e\u200b-\u200f\u202a-\u202e\u2060-\u206f\ufeff]/g;
const EMBEDDED_WS_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bB[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*a[\t\r\n\v\f\ufeff]*r[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*r\s+\S{8,}/i,
  /\bA[\t\r\n\v\f\ufeff]*u[\t\r\n\v\f\ufeff]*t[\t\r\n\v\f\ufeff]*h[\t\r\n\v\f\ufeff]*o[\t\r\n\v\f\ufeff]*r[\t\r\n\v\f\ufeff]*i[\t\r\n\v\f\ufeff]*z[\t\r\n\v\f\ufeff]*a[\t\r\n\v\f\ufeff]*t[\t\r\n\v\f\ufeff]*i[\t\r\n\v\f\ufeff]*o[\t\r\n\v\f\ufeff]*n[\t\r\n\v\f\ufeff ]*[:=][\t\r\n\v\f\ufeff ]*(?:B[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*a[\t\r\n\v\f\ufeff]*r[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*r|B[\t\r\n\v\f\ufeff]*a[\t\r\n\v\f\ufeff]*s[\t\r\n\v\f\ufeff]*i[\t\r\n\v\f\ufeff]*c|D[\t\r\n\v\f\ufeff]*i[\t\r\n\v\f\ufeff]*g[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*s[\t\r\n\v\f\ufeff]*t|T[\t\r\n\v\f\ufeff]*o[\t\r\n\v\f\ufeff]*k[\t\r\n\v\f\ufeff]*e[\t\r\n\v\f\ufeff]*n)\s+\S+/i,
  /-----B[\t\r\n\v\f\ufeff]*E[\t\r\n\v\f\ufeff]*G[\t\r\n\v\f\ufeff]*I[\t\r\n\v\f\ufeff]*N[\s]+(?:[A-Z0-9]+[\s]+)*P[\t\r\n\v\f\ufeff]*R[\t\r\n\v\f\ufeff]*I[\t\r\n\v\f\ufeff]*V[\t\r\n\v\f\ufeff]*A[\t\r\n\v\f\ufeff]*T[\t\r\n\v\f\ufeff]*E[\s]+K[\t\r\n\v\f\ufeff]*E[\t\r\n\v\f\ufeff]*Y-----/i
];
const PERCENT_BYTES_RE: RegExp = /(?:%[0-9A-Fa-f]{2})+/g;
const STRICT_SCOPE_FORBIDDEN_RE: RegExp = /[\u0000-\u0020\u007f]|:\/\/|[@?=#\s]/;
const STRICT_SCOPE_KEYWORD_RE: RegExp = /\b(?:bearer|token|password|passwd|pwd|passcode|secret|cookie|auth|apikey|api_key|api-key)\b/i;

function stripControlAndInvisible(raw: string): string {
  return raw.replace(CONTROL_AND_INVISIBLE_RE, '');
}

function stripNonWhitespaceControlAndInvisible(raw: string): string {
  return raw.replace(NON_WS_CONTROL_AND_INVISIBLE_RE, '');
}

function collapseSpaceAndInvisible(raw: string): string {
  return raw.replace(CONTROL_AND_INVISIBLE_RE, ' ').replace(/\s+/g, ' ');
}

function decodePercentSafe(raw: string): string {
  let current = raw;
  for (let pass = 0; pass < 4; pass++) {
    const next = current.replace(PERCENT_BYTES_RE, (chunk: string): string => {
      try {
        return decodeURIComponent(chunk);
      } catch (_) {
        return chunk.replace(/%[0-7][0-9a-f]/gi, (pair: string): string => String.fromCharCode(parseInt(pair.slice(1), 16)));
      }
    });
    if (next === current) break;
    current = next;
  }
  return current;
}

function matchesAnySensitivePattern(candidate: string): boolean {
  // Only the path check exempts web links. Still scan the complete URL for credentials.
  if (PRIVATE_PATH.test(candidate.replace(/\bhttps?:\/\/[a-z0-9.-]+(?::\d+)?\/[^\s()\[\]<>"'`,;|\uff0c\uff1b\uff1a\u3002]*/gi, ' '))) return true;
  for (let i = 0; i < CONTINUATION_SENSITIVE_PATTERNS.length; i++) {
    if (CONTINUATION_SENSITIVE_PATTERNS[i].test(candidate)) return true;
  }
  return false;
}

/**
 * Check raw, control/invisible-stripped, whitespace-collapsed, and percent-decoded
 * representations BEFORE truncation so split, invisible-char, encoded, or trailing
 * credentials are rejected fail-closed.
 */
export function containsSensitiveContinuationText(raw: string): boolean {
  if (!raw) return false;
  const decoded = decodePercentSafe(raw);
  if (/%[0-7][0-9a-f]/i.test(decoded)) return true;
  const strippedRaw = stripNonWhitespaceControlAndInvisible(raw);
  const strippedDecoded = stripNonWhitespaceControlAndInvisible(decoded);
  for (let i = 0; i < EMBEDDED_WS_SENSITIVE_PATTERNS.length; i++) {
    const re = EMBEDDED_WS_SENSITIVE_PATTERNS[i];
    if (re.test(raw) || re.test(decoded) || re.test(strippedRaw) || re.test(strippedDecoded)) return true;
  }
  const forms: readonly string[] = [
    raw,
    stripControlAndInvisible(raw),
    strippedRaw,
    collapseSpaceAndInvisible(raw),
    decoded,
    stripControlAndInvisible(decoded),
    strippedDecoded,
    collapseSpaceAndInvisible(decoded)
  ];
  for (let i = 0; i < forms.length; i++) {
    if (matchesAnySensitivePattern(forms[i])) return true;
  }
  return false;
}

function validateStrictId(value: Object | string | undefined): string | undefined {
  if (value === undefined || value === '') return '';
  if (typeof value !== 'string') return undefined;
  if (value !== value.trim() || /^(?:\/|\\)|\.\.[\\/]/.test(value)) return undefined;
  if (value.length > CONTINUATION_MAX_ID_LEN || /[@?#=]/.test(value)) return undefined;
  if (/[\u0000-\u001f\u007f]/.test(value)) return undefined;
  if (containsSensitiveContinuationText(value)) return undefined;
  return value;
}

function sanitizeDraftPreview(value: Object | string | undefined): string {
  if (typeof value !== 'string' || value.length > 65536) return '';
  if (containsSensitiveContinuationText(value)) return '';
  let untruncated = '';
  for (let i = 0; i < value.length; i++) {
    const ch = value.charAt(i);
    const code = value.charCodeAt(i);
    if (ch === '\r') continue;
    if (ch === '\n' || ch === '\t' || (code >= 0x20 && code !== 0x7f)) {
      untruncated += ch;
    }
  }
  if (containsSensitiveContinuationText(untruncated)) return '';
  return untruncated.slice(0, CONTINUATION_MAX_DRAFT_PREVIEW_LEN).replace(/[\ud800-\udbff]$/, '');
}

function validateStrictScope(value: Object | string | undefined, maxLen: number): string | undefined {
  if (value === undefined || value === '') return '';
  if (typeof value !== 'string') return undefined;
  if (value !== value.trim() || /^(?:\/|\\)|\.\.[\\/]/.test(value)) return undefined;
  if (value.length > maxLen) return undefined;
  if (STRICT_SCOPE_FORBIDDEN_RE.test(value)) return undefined;
  if (STRICT_SCOPE_KEYWORD_RE.test(value)) return undefined;
  if (containsSensitiveContinuationText(value)) return undefined;
  return value;
}

function sanitizeRouteKind(value: Object | string | undefined): string {
  if (typeof value !== 'string') return '';
  const trimmed = value.trim();
  return ALLOWED_ROUTE_KINDS.includes(trimmed) ? trimmed : '';
}

function clampInt(value: Object | number | undefined, min: number, max: number, fallback: number): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return fallback;
  const n = Math.floor(value);
  if (n < min) return min;
  if (n > max) return max;
  return n;
}

function hasRestorableContent(state: ContinuationState): boolean {
  return state.section > 0 ||
    state.routeKind.length > 0 ||
    state.machineId.length > 0 ||
    state.sessionId.length > 0 ||
    state.draftPreview.trim().length > 0 ||
    state.workbenchTab > 0 ||
    state.inspectorOpen ||
    state.demoMode;
}

export function buildContinuationState(input: ContinuationStateInput | Record<string, Object>): ContinuationState | undefined {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return undefined;
  const rec = input as Record<string, Object>;
  const versionRaw = rec['version'];
  if (versionRaw !== undefined && versionRaw !== CONTINUATION_STATE_VERSION) return undefined;
  const now = Date.now();
  const timestamp = rec['createdAtMs'];
  const created = timestamp === undefined ? now : timestamp;
  if (typeof created !== 'number' || !Number.isSafeInteger(created) || created <= 0 ||
    created > now + CONTINUATION_MAX_CLOCK_SKEW_MS || now - created >= CONTINUATION_TTL_MS) return undefined;
  const deadline = rec['expiresAtMs'];
  const expires = deadline === undefined ? created + CONTINUATION_TTL_MS : deadline;
  if (typeof expires !== 'number' || !Number.isSafeInteger(expires) || expires <= now || expires <= created ||
    expires > created + CONTINUATION_TTL_MS) return undefined;
  const demoMode = rec['demoMode'] === true;
  let profileScope = 'demo';
  let managerId = '';
  if (!demoMode) {
    const validScope = validateStrictScope(rec['profileScope'], CONTINUATION_MAX_PROFILE_SCOPE_LEN);
    const validManager = validateStrictScope(rec['managerId'], CONTINUATION_MAX_MANAGER_ID_LEN);
    if (validScope === undefined || validManager === undefined) return undefined;
    if (validManager.length > 0 && validScope.length === 0) return undefined;
    profileScope = validScope;
    managerId = validManager;
  }
  const machineId = validateStrictId(rec['machineId']);
  const sessionId = validateStrictId(rec['sessionId']);
  if (machineId === undefined || sessionId === undefined) return undefined;
  const routeKind = sanitizeRouteKind(rec['routeKind']);
  const draftPreview = sanitizeDraftPreview(rec['draftPreview']);
  if (!profileScope || (!demoMode && profileScope === 'demo')) return undefined;
  const state: ContinuationState = {
    version: CONTINUATION_STATE_VERSION,
    createdAtMs: created,
    expiresAtMs: expires,
    section: clampInt(rec['section'], 0, CONTINUATION_MAX_SECTION, 0),
    routeKind: routeKind,
    machineId: machineId,
    sessionId: sessionId,
    draftPreview: draftPreview,
    workbenchTab: clampInt(rec['workbenchTab'], 0, CONTINUATION_MAX_WORKBENCH_TAB, 0),
    inspectorOpen: rec['inspectorOpen'] === true,
    demoMode: demoMode,
    profileScope: profileScope,
    managerId: managerId
  };
  if (isChat(state)) state.scroll = cleanScroll(rec['scroll'] as ContinuationScroll);
  return hasRestorableContent(state) ? state : undefined;
}

function isChat(target: ContinuationTarget): boolean {
  return !!target.machineId && !!target.sessionId && (target.routeKind === 'conversation' || target.routeKind === 'session');
}

function cleanScroll(value: ContinuationScroll | undefined): ContinuationScroll | undefined {
  if (!value || typeof value.atEnd !== 'boolean') return undefined;
  if (value.atEnd) return { id: '', offset: 0, atEnd: true };
  const id = validateStrictId(value.id);
  if (!id || !Number.isFinite(value.offset) || Math.abs(value.offset) > 100000) return undefined;
  const scroll: ContinuationScroll = { id: id, offset: value.offset, atEnd: false };
  if (value.clearFloorSeq !== undefined && Number.isSafeInteger(value.clearFloorSeq) && value.clearFloorSeq >= 0) {
    scroll.clearFloorSeq = value.clearFloorSeq;
  }
  return scroll;
}

function sameScope(a: ContinuationScope, b: ContinuationScope): boolean {
  return a.demoMode === b.demoMode && a.profileScope === b.profileScope && a.managerId === b.managerId;
}

function sameTarget(a: ContinuationTarget, b: ContinuationTarget): boolean {
  return sameScope(a, b) && a.routeKind === b.routeKind && a.machineId === b.machineId && a.sessionId === b.sessionId;
}

export interface ContinuationReader {
  target: ContinuationTarget;
  read: () => ContinuationScroll | undefined;
  restore: (scroll: ContinuationScroll) => boolean;
}

// The ability snapshots synchronously. Keep only the active reader, never a transcript or draft.
let reader: ContinuationReader | undefined;
let pendingScroll: ContinuationScroll | undefined;
let pendingTarget: ContinuationTarget | undefined;
let pendingUntil = 0;

export function resetContinuationReader(): void {
  reader = undefined;
  pendingScroll = undefined;
  pendingTarget = undefined;
}

export function retryContinuationScroll(): void {
  if (!pendingScroll || !pendingTarget) return;
  if (Date.now() < pendingUntil &&
    (!reader || !sameTarget(reader.target, pendingTarget) || !reader.restore(pendingScroll))) return;
  pendingScroll = undefined;
  pendingTarget = undefined;
}

export function bindContinuationReader(next: ContinuationReader): () => void {
  reader = next;
  retryContinuationScroll();
  return (): void => { if (reader === next) reader = undefined; };
}

// Called only after the route dispatcher has found the exact row on the current hub.
export function restoreContinuationScroll(state?: ContinuationState): void {
  pendingScroll = undefined;
  pendingTarget = undefined;
  if (!state?.scroll || state.version !== CONTINUATION_STATE_VERSION || !isChat(state) || Date.now() >= state.expiresAtMs) return;
  pendingScroll = state.scroll;
  pendingTarget = { profileScope: state.profileScope, managerId: state.managerId, demoMode: state.demoMode,
    machineId: state.machineId, sessionId: state.sessionId, routeKind: state.routeKind };
  pendingUntil = state.expiresAtMs;
  retryContinuationScroll();
}

function utf8Bytes(text: string): number {
  let bytes = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.codePointAt(i) || 0;
    bytes += code < 128 ? 1 : code < 2048 ? 2 : code < 65536 ? 3 : 4;
    if (code >= 65536) i++;
  }
  return bytes;
}

export function encodeContinuationState(input: ContinuationStateInput | Record<string, Object>): string {
  try {
    const clean = buildContinuationState(input);
    if (!clean) return '';
    if (!clean.scroll && reader && isChat(clean) && sameTarget(reader.target, clean)) {
      clean.scroll = cleanScroll(reader.read());
    }
    let encoded = JSON.stringify(clean);
    if (utf8Bytes(encoded) <= CONTINUATION_MAX_BYTES) return encoded;
    // Trim only the preview, at a Unicode scalar boundary. Charge the escaped JSON bytes.
    const draft = clean.draftPreview;
    clean.draftPreview = '';
    let remaining = CONTINUATION_MAX_BYTES - utf8Bytes(JSON.stringify(clean));
    for (const ch of Array.from(draft)) {
      remaining -= utf8Bytes(JSON.stringify(ch)) - 2;
      if (remaining < 0) break;
      clean.draftPreview += ch;
    }
    encoded = JSON.stringify(clean);
    return utf8Bytes(encoded) <= CONTINUATION_MAX_BYTES ? encoded : '';
  } catch (_) {
    return '';
  }
}

export function decodeContinuationState(raw: Object | string | undefined | null,
  expected?: ContinuationScope): ContinuationState | undefined {
  if (!raw || (typeof raw !== 'string' && typeof raw !== 'object')) return undefined;
  try {
    const encoded = typeof raw === 'string' ? raw : JSON.stringify(raw);
    if (!encoded || encoded.length > CONTINUATION_MAX_BYTES || utf8Bytes(encoded) > CONTINUATION_MAX_BYTES) return undefined;
    const rec = JSON.parse(encoded) as Record<string, Object>;
    if (!rec || typeof rec !== 'object' || Array.isArray(rec)) return undefined;
    // Legacy navigation is inspectable by old callers, never accepted by scoped restore.
    if (rec['version'] === 1 && !expected && typeof rec['routeKind'] === 'string' &&
      rec['routeKind'] !== 'session' && rec['routeKind'] !== 'conversation' && !rec['machineId'] &&
      !rec['sessionId'] && !rec['draftPreview'] && !rec['managerId'] && !rec['demoMode']) {
      const nav: ContinuationStateInput = { section: rec['section'] as number, routeKind: rec['routeKind'] as string,
        profileScope: rec['profileScope'] as string };
      const legacy = buildContinuationState(nav);
      if (legacy) legacy.version = 1;
      return legacy;
    }
    if (rec['version'] !== CONTINUATION_STATE_VERSION || typeof rec['createdAtMs'] !== 'number' ||
      typeof rec['expiresAtMs'] !== 'number' ||
      typeof rec['managerId'] !== 'string' || typeof rec['demoMode'] !== 'boolean' ||
      typeof rec['routeKind'] !== 'string' || !ALLOWED_ROUTE_KINDS.includes(rec['routeKind'] as string) ||
      (rec['demoMode'] && (rec['profileScope'] !== 'demo' || rec['managerId'] !== ''))) return undefined;
    const state = buildContinuationState(rec);
    return state && (!expected || sameScope(state, expected)) ? state : undefined;
  } catch (_) {
    return undefined;
  }
}
