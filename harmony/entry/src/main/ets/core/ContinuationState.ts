/**
 * Pure-TS cross-device UI continuation state (`EntryAbility.onContinue` / `onWindowStageRestore`).
 * Strictly whitelists non-secret navigation state and drops any credentials, tokens, or URLs.
 * Self-contained (zero relative imports) for Node test isolation.
 */

export const CONTINUATION_STATE_VERSION: number = 2;
export const CONTINUATION_MAX_SECTION: number = 13;
export const CONTINUATION_MAX_ID_LEN: number = 128;
export const CONTINUATION_MAX_PROFILE_SCOPE_LEN: number = 80;
export const CONTINUATION_MAX_MANAGER_ID_LEN: number = 80;
export const CONTINUATION_MAX_DRAFT_PREVIEW_LEN: number = 2000;
export const CONTINUATION_MAX_WORKBENCH_TAB: number = 2;

export interface ContinuationState {
  version: number;
  section: number;
  routeKind: string;
  machineId: string;
  sessionId: string;
  draftPreview: string;
  workbenchTab: number;
  inspectorOpen: boolean;
  demoMode: boolean;
  profileScope: string;
  managerId: string;
}

export type ContinuationSnapshot = ContinuationState;

export interface ContinuationStateInput {
  version?: number;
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

const CONTINUATION_SENSITIVE_PATTERNS: readonly RegExp[] = [
  /\bBearer\s+\S{8,}/i,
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
        return chunk;
      }
    });
    if (next === current) break;
    current = next;
  }
  return current;
}

function matchesAnySensitivePattern(candidate: string): boolean {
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
  if (value !== value.trim()) return undefined;
  if (value.length > CONTINUATION_MAX_ID_LEN) return undefined;
  if (/[\u0000-\u001f\u007f]/.test(value)) return undefined;
  if (containsSensitiveContinuationText(value)) return undefined;
  return value;
}

function sanitizeDraftPreview(value: Object | string | undefined): string {
  if (typeof value !== 'string') return '';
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
  return untruncated.length > CONTINUATION_MAX_DRAFT_PREVIEW_LEN
    ? untruncated.slice(0, CONTINUATION_MAX_DRAFT_PREVIEW_LEN)
    : untruncated;
}

function validateStrictScope(value: Object | string | undefined, maxLen: number): string | undefined {
  if (value === undefined || value === '') return '';
  if (typeof value !== 'string') return undefined;
  if (value !== value.trim()) return undefined;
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
  const rec = input as Record<string, Object>;
  const versionRaw = rec['version'];
  let version = CONTINUATION_STATE_VERSION;
  if (versionRaw !== undefined) {
    if (
      typeof versionRaw !== 'number' ||
      !Number.isInteger(versionRaw) ||
      versionRaw < 1 ||
      versionRaw > CONTINUATION_STATE_VERSION
    ) {
      return undefined;
    }
    version = versionRaw;
  }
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
  if (
    !demoMode &&
    version >= 2 &&
    profileScope.length === 0 &&
    (draftPreview.length > 0 ||
      machineId.length > 0 ||
      sessionId.length > 0 ||
      routeKind === 'session' ||
      routeKind === 'conversation')
  ) {
    return undefined;
  }
  const state: ContinuationState = {
    version: version,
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
  return hasRestorableContent(state) ? state : undefined;
}

export function encodeContinuationState(input: ContinuationStateInput | Record<string, Object>): string {
  const clean = buildContinuationState(input);
  if (!clean) return '';
  return JSON.stringify(clean);
}

export function decodeContinuationState(raw: Object | string | undefined | null): ContinuationState | undefined {
  if (raw === undefined || raw === null) return undefined;
  let parsed: Object;
  if (typeof raw === 'string') {
    const trimmed = raw.trim();
    if (!trimmed) return undefined;
    try {
      parsed = JSON.parse(trimmed) as Object;
    } catch (_) {
      return undefined;
    }
  } else if (typeof raw === 'object' && !Array.isArray(raw)) {
    parsed = raw;
  } else {
    return undefined;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    return undefined;
  }
  return buildContinuationState(parsed as Record<string, Object>);
}
