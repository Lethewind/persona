/**
 * Pure-TS privacy-safe payload sanitizer for Harmony Share (`knockShare` / `gesturesShare`).
 * Never leaks tokens, passwords, private keys, credentialed URLs, private meetings, or demo-only data.
 * Self-contained (zero relative imports) for Node test isolation.
 */

export const MAX_HARMONY_SHARE_RECORDS: number = 8;
export const MAX_HARMONY_SHARE_URI_LEN: number = 2048;

export interface ShareTextPayload {
  title: string;
  text: string;
  url: string;
}

export interface ShareMessageLike {
  role: string;
  text: string;
}

export interface ShareFileCandidate {
  uri: string;
  utd: string;
  title?: string;
  description?: string;
}

export interface ShareBundleRecord {
  kind: 'text' | 'url' | 'file';
  utd: string;
  title: string;
  text: string;
  uri: string;
  description: string;
}

export interface ShareBundlePayload {
  title: string;
  records: ShareBundleRecord[];
  droppedCount: number;
  blockedReason: '' | 'demo' | 'private' | 'sensitive' | 'empty' | 'invalid';
}

export interface SwarmShareSummaryInput {
  title: string;
  active: boolean;
  workingCount: number;
  workerCount: number;
  highlights?: readonly string[];
}

export interface MeetingShareSummaryInput {
  title: string;
  isPrivate: boolean;
  timeLabel?: string;
  provider?: string;
  notes?: string;
  joinUrl?: string;
}

const SENSITIVE_PATTERNS: readonly RegExp[] = [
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
const SHARE_AUTHORITY_AT_RE = /^[a-z][a-z0-9+.-]*:\/\/[^/?#\s]*@/i;
const SHARE_FORBIDDEN_SYS_PATH_RE = /(?:^|\/)(?:etc|proc|sys|dev|root|system|vendor)(?:\/|$)|\/data\/(?:local|system)(?:\/|$)/i;
const FILE_UTDS: readonly string[] = ['general.file', 'general.image', 'general.png', 'general.jpeg', 'general.gif',
  'general.heic', 'general.heif', 'com.google.webp', 'general.tiff', 'com.microsoft.bmp', 'com.adobe.pdf', 'general.plain-text'];
const SHARE_HTTP_URL_RE = /^https?:\/\/[a-z0-9.-]+(?::\d{1,5})?(?:[/?#][^\s]*)?$/i;
const SHARE_DNS_LABEL_RE = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i;
const SHARE_PERSONA_URL_RE = /^persona:\/\/open(?:[/?#][^\s]*)?$/i;
const SHARE_BUNDLE_NAME_RE = /^[a-z0-9][a-z0-9._-]{1,127}$/i;

const MAX_SHARE_TITLE: number = 120;
const MAX_SHARE_TEXT: number = 4000;
const MAX_SHARE_HIGHLIGHTS: number = 4;
const MAX_SHARE_HIGHLIGHT_LEN: number = 240;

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

function decodeNextPercentLayer(raw: string): string {
  return raw.replace(PERCENT_BYTES_RE, (chunk: string): string => {
    try {
      return decodeURIComponent(chunk);
    } catch (_) {
      return chunk.replace(/%[0-9A-Fa-f]{2}/g, (single: string): string => {
        const code = parseInt(single.slice(1), 16);
        return code < 0x80 ? String.fromCharCode(code) : single;
      });
    }
  });
}

/**
 * Decode a URI repeatedly up to 4 passes and require fixed-point convergence.
 * Pass 0 runs strict `decodeURIComponent()` to reject malformed raw percent escapes;
 * subsequent passes decode only valid `%XX` runs so literal percents produced by `%25`
 * do not falsely reject valid filenames or URLs.
 */
function decodeUriRepeatedly(raw: string): string | undefined {
  let current = raw;
  try {
    current = decodeURIComponent(raw);
  } catch (_) {
    return undefined;
  }
  if (current === raw) return current;
  for (let pass = 1; pass < 4; pass++) {
    const next = decodeNextPercentLayer(current);
    if (next === current) return current;
    current = next;
  }
  return decodeNextPercentLayer(current) === current ? current : undefined;
}

function matchesAnyShareSensitivePattern(candidate: string): boolean {
  for (let i = 0; i < SENSITIVE_PATTERNS.length; i++) {
    if (SENSITIVE_PATTERNS[i].test(candidate)) return true;
  }
  return false;
}

/**
 * Evaluate raw, control/invisible-stripped, whitespace-collapsed, and percent-decoded
 * forms BEFORE truncation so split, invisible-char, encoded, or trailing credentials
 * can never slip into HarmonyShare IPC.
 */
export function containsSensitiveShareData(raw: string): boolean {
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
    if (matchesAnyShareSensitivePattern(forms[i])) return true;
  }
  return false;
}

export function sanitizeShareTitle(raw: string, fallback: string = 'Persona'): string {
  const source = raw || '';
  if (containsSensitiveShareData(source)) return fallback;
  const cleaned = source.replace(/[\u0000-\u001f\u007f]/g, ' ').replace(/\s+/g, ' ').trim();
  if (!cleaned || containsSensitiveShareData(cleaned)) return fallback;
  return cleaned.length > MAX_SHARE_TITLE ? cleaned.slice(0, MAX_SHARE_TITLE - 1).trimEnd() + '…' : cleaned;
}

export function sanitizeShareText(raw: string): string {
  const source = raw || '';
  if (containsSensitiveShareData(source)) return '';
  const cleaned = source.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '').trim();
  if (!cleaned || containsSensitiveShareData(cleaned)) return '';
  return cleaned.length > MAX_SHARE_TEXT ? cleaned.slice(0, MAX_SHARE_TEXT - 1).trimEnd() + '…' : cleaned;
}

function hasValidShareUrlSchemeAndAuthority(candidate: string): boolean {
  if (SHARE_HTTP_URL_RE.test(candidate)) {
    const afterScheme = candidate.slice(candidate.indexOf('://') + 3);
    const hostPort = afterScheme.split(/[/?#]/)[0];
    if (!hostPort) return false;
    const colonIdx = hostPort.indexOf(':');
    const host = colonIdx >= 0 ? hostPort.slice(0, colonIdx) : hostPort;
    const portStr = colonIdx >= 0 ? hostPort.slice(colonIdx + 1) : '';
    if (!host || host.length > 253) return false;
    const labels = host.split('.');
    for (let i = 0; i < labels.length; i++) {
      if (!SHARE_DNS_LABEL_RE.test(labels[i])) return false;
    }
    if (colonIdx >= 0) {
      if (!/^\d{1,5}$/.test(portStr)) return false;
      const port = Number(portStr);
      if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
    }
    return true;
  }
  if (SHARE_PERSONA_URL_RE.test(candidate)) return true;
  return false;
}

function extractDecodedSchemeAndAuthority(candidate: string): string {
  const sepIdx = candidate.indexOf('://');
  if (sepIdx < 0) return candidate;
  const afterScheme = candidate.slice(sepIdx + 3);
  const endIdx = afterScheme.search(/[/?#]/);
  return endIdx >= 0 ? candidate.slice(0, sepIdx + 3 + endIdx) : candidate;
}

function canonicalizeFileUriPath(uri: string): string {
  const sepIdx = uri.indexOf('://');
  if (sepIdx < 0) return uri;
  const scheme = uri.slice(0, sepIdx + 3);
  const rest = uri.slice(sepIdx + 3).split(/[?#]/)[0];
  const slashIdx = rest.indexOf('/');
  if (slashIdx < 0) return scheme + rest;
  const authority = rest.slice(0, slashIdx);
  const rawSegments = rest.slice(slashIdx).split('/');
  const cleanSegments: string[] = [];
  for (let i = 0; i < rawSegments.length; i++) {
    const seg = rawSegments[i];
    if (!seg || seg === '.') continue;
    cleanSegments.push(seg);
  }
  return scheme + authority + '/' + cleanSegments.join('/');
}

export function sanitizeShareUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.length > 1024 || /[\u0000-\u001f\u007f\s\\]/.test(trimmed)) return '';
  if (SHARE_AUTHORITY_AT_RE.test(trimmed)) return '';
  if (containsSensitiveShareData(trimmed)) return '';
  if (!hasValidShareUrlSchemeAndAuthority(trimmed)) return '';

  const decoded = decodeUriRepeatedly(trimmed);
  if (decoded === undefined) return '';
  if (/[\u0000-\u001f\u007f\\\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]/.test(decoded)) return '';
  if (SHARE_AUTHORITY_AT_RE.test(decoded)) return '';
  if (containsSensitiveShareData(decoded)) return '';
  const decodedHead = extractDecodedSchemeAndAuthority(decoded);
  if (/\s/.test(decodedHead)) return '';
  if (!hasValidShareUrlSchemeAndAuthority(decodedHead)) return '';
  return trimmed;
}

export function sanitizeShareUtd(raw: string, fallback: string = ''): string {
  if (typeof raw !== 'string' || raw.length > 128) return '';
  const type = (raw || fallback).trim().toLowerCase();
  if (type === 'image/*') return 'general.image';
  if (type === 'image/jpg' || type === 'general.jpg') return 'general.jpeg';
  if (type === 'image/webp' || type === 'general.webp') return 'com.google.webp';
  if (type === 'image/bmp') return 'com.microsoft.bmp';
  if (type === 'general.pdf' || type === 'application/pdf') return 'com.adobe.pdf';
  if (type === 'general.text' || /^text\/plain(?:;\s*charset=utf-8)?$/.test(type)) return 'general.plain-text';
  if (type === 'general.file-uri' || type === 'application/octet-stream') return 'general.file';
  const normalized = type.replace(/^image\//, 'general.');
  return FILE_UTDS.includes(normalized) ? normalized : '';
}

export function isSafeHarmonyShareFileUri(raw: string, allowedBundleName: string = ''): boolean {
  const uri = raw;
  if (typeof uri !== 'string' || uri !== uri.trim() || !uri || uri.length > MAX_HARMONY_SHARE_URI_LEN) return false;
  if (/[\u0000-\u001f\u007f]/.test(uri)) return false;
  if (uri.includes('..') || uri.includes('\\')) return false;
  if (SHARE_AUTHORITY_AT_RE.test(uri)) return false;
  if (containsSensitiveShareData(uri)) return false;

  const decoded = decodeUriRepeatedly(uri);
  if (decoded === undefined) return false;
  if (decoded.includes('..') || decoded.includes('\\') || /[\u0000-\u001f\u007f]/.test(decoded)) return false;
  if (SHARE_AUTHORITY_AT_RE.test(decoded)) return false;
  if (containsSensitiveShareData(decoded)) return false;

  const lower = decoded.toLowerCase();
  if (/^(javascript|data|vbscript|about|blob|ftp|ftps|smb|ssh|tel|mailto|http|https|content):/i.test(lower)) return false;
  const canonicalLower = canonicalizeFileUriPath(lower);
  if (SHARE_FORBIDDEN_SYS_PATH_RE.test(lower) || SHARE_FORBIDDEN_SYS_PATH_RE.test(canonicalLower)) return false;

  if (/%(?:25)*(?:2f|5c)/i.test(uri) || /\/\.(?:\/|$)/.test(decoded)) return false;
  if (/^file:\/\/(media|docs)\/[^/?#]/i.test(uri) || /^datashare:\/\/\/media\/[^/?#]/i.test(uri)) return true;
  if (/[?#]/.test(uri)) return false;
  const match = /^file:\/\/([^/]*)\/data\/storage\/el[1-5]\/base\/[^/?#]/.exec(uri);
  if (match && (!match[1] || (SHARE_BUNDLE_NAME_RE.test(allowedBundleName) && match[1] === allowedBundleName))) return true;
  return false;
}

function decodeUriOnce(raw: string): string | undefined {
  try {
    return decodeURIComponent(raw);
  } catch (_) {
    return undefined;
  }
}

/**
 * Structure-first canonical URI key for HarmonyShare deduplication.
 * Strips query/fragment BEFORE decoding and decodes path components exactly once
 * so encoded `#`/`?` and distinct filenames (`report#1.png` vs `report%231.png`) never collide.
 */
export function canonicalHarmonyShareUriKey(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';
  const sepIdx = trimmed.indexOf('://');
  if (sepIdx < 0) {
    const decodedBare = decodeUriOnce(trimmed);
    return decodedBare !== undefined ? decodedBare : '';
  }
  const scheme = trimmed.slice(0, sepIdx).toLowerCase();
  const rawAfterScheme = trimmed.slice(sepIdx + 3);
  const structPart = (scheme === 'file' || scheme === 'datashare')
    ? rawAfterScheme.split(/[?#]/)[0]
    : rawAfterScheme;
  const slashIdx = structPart.indexOf('/');
  const rawAuthority = slashIdx >= 0 ? structPart.slice(0, slashIdx) : structPart;
  const rawPath = slashIdx >= 0 ? structPart.slice(slashIdx) : '';
  const decodedAuthority = decodeUriOnce(rawAuthority);
  const decodedPath = decodeUriOnce(rawPath);
  if (decodedAuthority === undefined || decodedPath === undefined) return '';
  const normAuthority = (scheme === 'file' || scheme === 'datashare')
    ? decodedAuthority.toLowerCase()
    : decodedAuthority;
  const normPath = decodedPath.replace(/\/{2,}/g, '/');
  return scheme + '://' + normAuthority + normPath;
}

export function buildShareTextPayload(
  title: string,
  text: string,
  url: string = ''
): ShareTextPayload | undefined {
  const safeText = sanitizeShareText(text);
  const safeUrl = sanitizeShareUrl(url);
  if (!safeText && !safeUrl) return undefined;
  return {
    title: sanitizeShareTitle(title),
    text: safeText,
    url: safeUrl
  };
}

export function buildConversationSharePayload(
  demo: boolean,
  title: string,
  messages: readonly ShareMessageLike[]
): ShareTextPayload | undefined {
  if (demo) return undefined;
  for (let i = messages.length - 1; i >= 0; i--) {
    const msg = messages[i];
    if (!msg || (msg.role !== 'assistant' && msg.role !== 'user')) continue;
    const candidate = sanitizeShareText(msg.text);
    if (candidate) {
      return {
        title: sanitizeShareTitle(title),
        text: candidate,
        url: ''
      };
    }
  }
  return undefined;
}

export function buildSwarmSharePayload(
  demo: boolean,
  input: SwarmShareSummaryInput
): ShareTextPayload | undefined {
  if (demo || !input) return undefined;
  if (containsSensitiveShareData(input.title || '')) return undefined;
  const safeTitle = sanitizeShareTitle(input.title, 'Swarm');
  const rawWorking = Number.isFinite(input.workingCount) ? Math.max(0, Math.floor(input.workingCount)) : 0;
  const rawTotal = Number.isFinite(input.workerCount) ? Math.max(0, Math.floor(input.workerCount)) : 0;
  const total = Math.max(rawTotal, rawWorking);
  const working = Math.min(rawWorking, total);
  const statusLine = (input.active ? 'Active' : 'Idle') + ' · ' + String(working) + '/' + String(total) + ' workers';
  const lines: string[] = [safeTitle, statusLine];
  if (input.highlights && input.highlights.length > 0) {
    let added = 0;
    for (let i = 0; i < input.highlights.length && added < MAX_SHARE_HIGHLIGHTS; i++) {
      const cleaned = sanitizeShareText(input.highlights[i]);
      if (!cleaned) continue;
      const single = cleaned.replace(/\s+/g, ' ').trim();
      if (!single) continue;
      const clipped = single.length > MAX_SHARE_HIGHLIGHT_LEN
        ? single.slice(0, MAX_SHARE_HIGHLIGHT_LEN - 1).trimEnd() + '…'
        : single;
      lines.push('- ' + clipped);
      added++;
    }
  }
  const summary = sanitizeShareText(lines.join('\n'));
  if (!summary) return undefined;
  return {
    title: safeTitle,
    text: summary,
    url: ''
  };
}

export function buildMeetingSharePayload(
  demo: boolean,
  input: MeetingShareSummaryInput
): ShareTextPayload | undefined {
  if (demo || !input || input.isPrivate !== false) return undefined;
  if (containsSensitiveShareData(input.title || '')) return undefined;
  const safeTitle = sanitizeShareTitle(input.title, '');
  if (!safeTitle) return undefined;
  const lines: string[] = [safeTitle];
  const metaParts: string[] = [];
  if (input.timeLabel) {
    const safeTime = sanitizeShareText(input.timeLabel).replace(/\s+/g, ' ').trim();
    if (safeTime) metaParts.push(safeTime);
  }
  if (input.provider) {
    const safeProvider = sanitizeShareText(input.provider).replace(/\s+/g, ' ').trim();
    if (safeProvider) metaParts.push(safeProvider);
  }
  if (metaParts.length > 0) {
    lines.push(metaParts.join(' · '));
  }
  if (input.notes) {
    const safeNotes = sanitizeShareText(input.notes);
    if (safeNotes) lines.push(safeNotes);
  }
  const safeUrl = input.joinUrl ? sanitizeShareUrl(input.joinUrl) : '';
  const summary = sanitizeShareText(lines.join('\n'));
  if (!summary && !safeUrl) return undefined;
  return {
    title: safeTitle,
    text: summary,
    url: safeUrl
  };
}

export function buildMultiRecordShareBundle(
  demo: boolean,
  title: string,
  text: string = '',
  url: string = '',
  files: readonly ShareFileCandidate[] = [],
  allowedBundleName: string = ''
): ShareBundlePayload {
  if (demo) {
    return { title: '', records: [], droppedCount: 0, blockedReason: 'demo' };
  }
  if (containsSensitiveShareData(title || '')) {
    const candidateCount = (text && text.trim().length > 0 ? 1 : 0) +
      (url && url.trim().length > 0 ? 1 : 0) +
      files.length;
    return {
      title: '',
      records: [],
      droppedCount: Math.max(1, candidateCount),
      blockedReason: 'sensitive'
    };
  }
  const count = files.length + (text.trim() ? 1 : 0) + (url.trim() ? 1 : 0);
  const invalid: ShareBundlePayload = { title: '', records: [], droppedCount: count, blockedReason: 'invalid' };
  if (count > MAX_HARMONY_SHARE_RECORDS) return invalid;
  const safeTitle = sanitizeShareTitle(title);
  const records: ShareBundleRecord[] = [];
  let droppedCount = 0;
  let sawSensitive = false;

  if (text && text.trim().length > 0) {
    if (containsSensitiveShareData(text)) {
      droppedCount++;
      sawSensitive = true;
    } else {
      const safeText = sanitizeShareText(text);
      if (safeText) {
        records.push({
          kind: 'text',
          utd: 'general.plain-text',
          title: safeTitle,
          text: safeText,
          uri: '',
          description: ''
        });
      }
    }
  }

  if (url && url.trim().length > 0) {
    if (containsSensitiveShareData(url)) {
      droppedCount++;
      sawSensitive = true;
    } else {
      const safeUrl = sanitizeShareUrl(url);
      if (safeUrl && records.length < MAX_HARMONY_SHARE_RECORDS) {
        records.push({
          kind: 'url',
          utd: 'general.hyperlink',
          title: safeTitle,
          text: '',
          uri: safeUrl,
          description: ''
        });
      } else {
        droppedCount++;
      }
    }
  }

  const seenKeys = new Set<string>();
  for (let i = 0; i < files.length; i++) {
    const file = files[i];
    if (!file || !isSafeHarmonyShareFileUri(file.uri, allowedBundleName)) return invalid;
    const rawUri = file.uri;
    const rawFileTitle = file.title || '';
    const rawFileDesc = file.description || '';
    if (containsSensitiveShareData(rawFileTitle) || containsSensitiveShareData(rawFileDesc)) return invalid;
    const safeUtd = sanitizeShareUtd(file.utd);
    const dedupeKey = canonicalHarmonyShareUriKey(rawUri);
    if (!safeUtd || !dedupeKey || seenKeys.has(dedupeKey)) return invalid;
    seenKeys.add(dedupeKey);
    records.push({
      kind: 'file',
      utd: safeUtd,
      title: sanitizeShareTitle(rawFileTitle, safeTitle),
      text: '',
      uri: rawUri,
      description: rawFileDesc ? sanitizeShareText(rawFileDesc) : ''
    });
  }

  if (records.length && droppedCount) return invalid;
  if (records.length === 0) {
    return {
      title: '',
      records: [],
      droppedCount: droppedCount,
      blockedReason: sawSensitive ? 'sensitive' : 'empty'
    };
  }
  return {
    title: safeTitle,
    records: records,
    droppedCount: droppedCount,
    blockedReason: ''
  };
}
