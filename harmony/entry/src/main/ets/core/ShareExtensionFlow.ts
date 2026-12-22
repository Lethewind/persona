/**
 * Pure TypeScript core for out-of-process ShareExtensionAbility payload normalization,
 * pre-upload OCR/NLP prefill merging, target selection, explicit send-confirmation gating,
 * and cross-process SQLite WAL cold-handoff envelope serialization & idempotent consumption.
 *
 * Security & safety invariants:
 * - Never auto-sends messages on share receive or cold open.
 * - Rejects unsafe URI schemes (javascript:, data:, vbscript:, file:///etc/, credentials, traversal).
 * - Enforces strict length bounds on all strings and array lengths.
 */

import type { TodoEntityPrefill } from './NlpEntityFallback';
import type { ShareRecordInput } from './SharePayload';

export const MAX_SHARE_EXT_RECORDS: number = 16;
export const MAX_SHARE_EXT_SCAN_RECORDS: number = 64;
export const MAX_SHARE_EXT_TITLE: number = 256;
export const MAX_SHARE_EXT_TEXT: number = 8000;
export const MAX_SHARE_EXT_URL: number = 2048;
export const MAX_SHARE_EXT_URI: number = 2048;
export const MAX_SHARE_EXT_MEDIA_URIS: number = 8;
export const MAX_SHARE_EXT_OCR_TEXT: number = 16000;
export const MAX_SHARE_EXT_DRAFT_TEXT: number = 16000;
export const MAX_SHARE_EXT_TODO_TITLE: number = 120;
export const MAX_SHARE_EXT_ID: number = 256;

export const SHARE_HANDOFF_WAL_KEY: string = 'persona.share.handoff.wal.v1';
export const SHARE_HANDOFF_CONSUMED_KEY: string = 'persona.share.handoff.consumed.v1';
export const SHARE_HANDOFF_PREFS_NAME: string = 'persona_share_handoff';
export const SHARE_HANDOFF_TTL_MS: number = 30 * 60 * 1000;
export const SHARE_HANDOFF_CONSUMED_TTL_MS: number = 24 * 60 * 60 * 1000;
export const MAX_CONSUMED_HANDOFF_TOKENS: number = 32;

export type ShareDraftMode = 'draft' | 'send' | 'todo';

export interface ShareMediaItem {
  uri: string;
  fileName: string;
  utd: string;
  isImage: boolean;
}

export interface ShareExtensionPayload {
  hasContent: boolean;
  title: string;
  text: string;
  url: string;
  mediaUris: string[];
  mediaItems: ShareMediaItem[];
  rejectedUris: string[];
  overflowMediaCount: number;
  scanTruncated: boolean;
  draftText: string;
}

export interface ShareTargetOption {
  id: string;
  kind: 'assistant' | 'session' | 'todo';
  label: string;
  subtitle: string;
  profileId: string;
  managerId: string;
  machineId: string;
  sessionId: string;
}

export interface SharePrefillMergeResult {
  draftText: string;
  todoTitle: string;
  dueDate: string;
  dueAt: string;
  location: string;
  urls: string[];
  emails: string[];
  ocrText: string;
  usedFallbackSummary: boolean;
}

export interface ShareExtensionState {
  payload: ShareExtensionPayload;
  mode: ShareDraftMode;
  targets: ShareTargetOption[];
  selectedTargetId: string;
  draftText: string;
  todoTitle: string;
  dueDate: string;
  dueAt: string;
  location: string;
  urls: string[];
  emails: string[];
  ocrText: string;
  ocrApplied: boolean;
  ocrSupported: boolean;
  confirmSendArmed: boolean;
  autoSend: false;
}

export interface ShareHandoffEnvelope {
  version: 1;
  token: string;
  createdAtMs: number;
  expiresAtMs: number;
  mode: 'draft';
  autoSend: false;
  targetProfileId: string;
  targetManagerId: string;
  targetMachineId: string;
  targetSessionId: string;
  title: string;
  text: string;
  url: string;
  mediaUris: string[];
  ocrText: string;
  draftText: string;
  todoTitle: string;
  todoDueDate: string;
  todoDueAt: string;
  todoLocation: string;
  urls: string[];
  emails: string[];
}

/** A process-local handle. Only the envelope and lease identity live in the WAL. */
export interface ShareHandoffClaim {
  envelope: ShareHandoffEnvelope;
  until: number;
  acknowledge: () => Promise<boolean>;
  release: () => Promise<boolean>;
}

export interface ConsumedHandoffToken {
  token: string;
  consumedAtMs: number;
}

export interface ShareHandoffConsumeDecision {
  envelope: ShareHandoffEnvelope | undefined;
  duplicate: boolean;
  expired: boolean;
  nextEnvelopeRaw: string;
  nextConsumedRaw: string;
}

const IMAGE_EXT_RE = /\.(png|jpe?g|webp|heic|heif|bmp|gif|tif|tiff)(?:[?#].*)?$/i;
const AUTHORITY_AT_RE = /^[a-z][a-z0-9+.-]*:\/\/[^/?#\s]*@/i;
const FORBIDDEN_SYSTEM_PATH_RE = /(?:^|\/)(?:etc|proc|sys|dev|root|system|vendor)(?:\/|$)|\/data\/(?:local|system)(?:\/|$)/i;

function cleanBoundedText(raw: string, maxChars: number): string {
  if (typeof raw !== 'string') return '';
  const stripped = raw
    .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '')
    .trim();
  if (!stripped) return '';
  // A full prefix of surrogate pairs can fill both budgets with more input still to come.
  const bounded = stripped.length <= maxChars ? stripped :
    Array.from(stripped.slice(0, maxChars * 2)).slice(0, maxChars).join('');
  return bounded.replace(/[\ud800-\udbff]$/, '');
}

function cleanSingleLineId(raw: string): string {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  if (!trimmed || trimmed.length > MAX_SHARE_EXT_ID || /[\u0000-\u001f\u007f]/.test(trimmed)) {
    return '';
  }
  return trimmed;
}

function isValidShareHttpAuthority(authority: string): boolean {
  if (!authority || authority.includes('@') || authority.includes('\\')) return false;
  if (authority.startsWith('[')) {
    const close = authority.indexOf(']');
    if (close <= 1) return false;
    const inner = authority.slice(1, close);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.]+$/.test(inner)) return false;
    const tail = authority.slice(close + 1);
    if (tail) {
      if (!tail.startsWith(':')) return false;
      const portStr = tail.slice(1);
      if (!/^\d+$/.test(portStr)) return false;
      const port = Number(portStr);
      if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
    }
    return true;
  }
  if (authority.includes('[') || authority.includes(']')) return false;
  const firstColon = authority.indexOf(':');
  let host = authority;
  if (firstColon >= 0) {
    if (authority.indexOf(':', firstColon + 1) >= 0) return false;
    const portStr = authority.slice(firstColon + 1);
    if (!/^\d+$/.test(portStr)) return false;
    const port = Number(portStr);
    if (!Number.isInteger(port) || port < 1 || port > 65535) return false;
    host = authority.slice(0, firstColon);
  }
  if (!host || host.startsWith('.') || host.endsWith('.') || host.includes('..') || host.includes('%')) {
    return false;
  }
  return /^[A-Za-z0-9.-]+$/.test(host);
}

/** Validate an HTTP(S) share URL, rejecting control characters, whitespace, backslashes, authority `@`, and invalid hosts/ports. */
export function isSafeShareHttpUrl(raw: string): boolean {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  if (!trimmed || trimmed.length > MAX_SHARE_EXT_URL) return false;
  if (/[\u0000-\u001f\u007f\s\\]/.test(trimmed)) return false;
  if (AUTHORITY_AT_RE.test(trimmed)) return false;
  const decoded = decodeUriRepeatedly(trimmed);
  if (!decoded || /[\u0000-\u001f\u007f\\]/.test(decoded)) return false;
  const lower = trimmed.toLowerCase();
  const prefixLen = lower.startsWith('https://') ? 8 : (lower.startsWith('http://') ? 7 : 0);
  if (!prefixLen) return false;
  const afterScheme = trimmed.slice(prefixLen);
  if (!afterScheme) return false;
  let authEnd = afterScheme.length;
  for (let i = 0; i < afterScheme.length; i++) {
    const ch = afterScheme[i];
    if (ch === '/' || ch === '?' || ch === '#') {
      authEnd = i;
      break;
    }
  }
  return isValidShareHttpAuthority(afterScheme.slice(0, authEnd));
}

export function sanitizeShareHttpUrl(raw: string): string {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  return isSafeShareHttpUrl(trimmed) ? trimmed : '';
}

function decodeNextPercentLayer(input: string): string {
  return input.replace(/(?:%[0-9a-fA-F]{2})+/g, (chunk: string): string => {
    try {
      return decodeURIComponent(chunk);
    } catch (_) {
      return chunk.replace(/%[0-9a-fA-F]{2}/g, (pair: string): string => {
        const code = parseInt(pair.slice(1), 16);
        return code < 0x80 ? String.fromCharCode(code) : pair;
      });
    }
  });
}

function decodeUriRepeatedly(raw: string): string | undefined {
  let current: string;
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

function canonicalizeUriPathForSystemCheck(lowerUri: string): string {
  const queryOrHash = lowerUri.search(/[?#]/);
  const withoutSuffix = queryOrHash >= 0 ? lowerUri.slice(0, queryOrHash) : lowerUri;
  const schemeSep = withoutSuffix.indexOf('://');
  if (schemeSep < 0) return withoutSuffix;
  const afterScheme = withoutSuffix.slice(schemeSep + 3);
  const slashIdx = afterScheme.indexOf('/');
  if (slashIdx < 0) return '';
  const rawPath = afterScheme.slice(slashIdx);
  const parts = rawPath.split('/');
  const normalized: string[] = [];
  for (let i = 0; i < parts.length; i++) {
    const seg = parts[i];
    if (!seg || seg === '.') continue;
    normalized.push(seg);
  }
  return '/' + normalized.join('/');
}

/**
 * Validate a shared local media/file/fd URI.
 * Allows HarmonyOS media library, DataShare, sandbox storage and legacy fd metadata while rejecting
 * traversal (including double-encoded `%252e%252e`), authority `@`, host-based `file://<host>/...`,
 * script schemes, and sensitive system paths such as `file:///etc/`.
 */
export function isSafeSharedMediaUri(raw: string): boolean {
  if (typeof raw !== 'string' || raw !== raw.trim()) return false;
  const uri = raw;
  if (!uri || uri.length > MAX_SHARE_EXT_URI) return false;
  if (/[\u0000-\u001f\u007f]/.test(uri)) return false;
  if (uri.includes('..') || uri.includes('\\')) return false;
  if (AUTHORITY_AT_RE.test(uri)) return false;

  const decoded = decodeUriRepeatedly(uri);
  if (decoded === undefined) return false;
  if (decoded.includes('..') || decoded.includes('\\') || /[\u0000-\u001f\u007f]/.test(decoded)) {
    return false;
  }
  if (AUTHORITY_AT_RE.test(decoded)) return false;

  const lower = decoded.toLowerCase();
  if (/^(javascript|data|vbscript|about|blob|ftp|ftps|smb|ssh|tel|mailto|http|https):/i.test(lower)) {
    return false;
  }
  if (FORBIDDEN_SYSTEM_PATH_RE.test(lower) || FORBIDDEN_SYSTEM_PATH_RE.test(canonicalizeUriPathForSystemCheck(lower))) {
    return false;
  }

  // Match the original authority, not a decoded lookalike. Only provider URIs may
  // cross the external Want boundary; fd metadata is never opened or persisted.
  if (/^fd:\/\/\d+$/i.test(uri)) return true;
  if (/%(?:25)*(?:2f|5c)/i.test(uri) || /\/\.(?:\/|$)/.test(decoded)) return false;
  if (/^file:\/\/(media|docs)\/[^/?#]/i.test(uri) || /^datashare:\/\/\/media\/[^/?#]/i.test(uri)) return true;
  if (/^file:\/\/(?:[a-z0-9][a-z0-9._-]{1,127})?\/data\/storage\/el[1-5]\/(base|distributedfiles)\/[^/?#]/i.test(uri)) {
    return !/[?#]/.test(uri);
  }
  return false;
}

export function isSharedProviderUri(uri: string): boolean {
  return /^(?:file:\/\/(?:media|docs)\/|datashare:\/\/\/media\/)/i.test(uri) && isSafeSharedMediaUri(uri);
}

export function sanitizeSharedMediaUri(raw: string): string {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
  return isSafeSharedMediaUri(trimmed) ? trimmed : '';
}

function decodeUriOnce(raw: string): string | undefined {
  try {
    return decodeURIComponent(raw);
  } catch (_) {
    return undefined;
  }
}

/**
 * Structure-first canonical deduplication key for shared media URIs: strips query/fragment
 * BEFORE decoding and decodes path components exactly once so encoded `#`/`?` and distinct
 * filenames (`report#1.png` vs `report%231.png`) never collide, while duplicate variants
 * (`FILE://...`, `?width=100`, single-encoded filename chars) collapse cleanly.
 */
export function canonicalSharedMediaKey(raw: string): string {
  const trimmed = typeof raw === 'string' ? raw.trim() : '';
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

export function extractUriFileName(uri: string): string {
  const clean = (uri || '').trim().split(/[?#]/)[0];
  if (!clean) return '';
  const idx = clean.lastIndexOf('/');
  const segment = idx >= 0 ? clean.slice(idx + 1) : clean;
  if (!segment) return '';
  try {
    return cleanBoundedText(decodeURIComponent(segment), 120);
  } catch (_) {
    return cleanBoundedText(segment, 120);
  }
}

const IMAGE_UTDS: readonly string[] = ['general.image', 'general.png', 'general.jpeg', 'general.heic',
  'general.heif', 'com.google.webp', 'general.gif', 'general.tiff', 'com.microsoft.bmp'];

/** Normalize the SDK identifiers and the MIME aliases supplied by older senders. */
export function normalizeShareUtd(raw: string): string {
  if (typeof raw !== 'string' || raw.length > 128) return '';
  const type = raw.trim().toLowerCase();
  if (type === 'image/*') return 'general.image';
  if (type === 'image/jpg' || type === 'general.jpg') return 'general.jpeg';
  if (type === 'image/webp' || type === 'general.webp') return 'com.google.webp';
  if (type === 'image/bmp') return 'com.microsoft.bmp';
  if (type === 'application/pdf' || type === 'general.pdf' || type === 'com.adobe.pdf') return 'com.adobe.pdf';
  if (type === 'general.text' || type === 'general.plain-text' || /^text\/plain(?:;\s*charset=utf-8)?$/.test(type)) return 'general.plain-text';
  if (type === 'general.hyperlink' || type === 'general.url' || type === 'text/uri-list') return 'general.hyperlink';
  if (type === 'general.file' || type === 'general.file-uri' || type === 'application/octet-stream') return 'general.file';
  const image = type.replace(/^image\//, 'general.');
  return IMAGE_UTDS.includes(image) ? image : '';
}

export function isImageMediaHint(uri: string, utd: string = ''): boolean {
  const type = normalizeShareUtd(utd);
  if (type && type !== 'general.file') return IMAGE_UTDS.includes(type);
  return !utd || type === 'general.file' ? IMAGE_EXT_RE.test(uri) || /^(?:file:\/\/media|datashare:\/\/\/media)\/photo\//i.test(uri) : false;
}

function formatBaseDraft(title: string, text: string, url: string): string {
  const parts: string[] = [];
  if (title && title !== text && title !== url) {
    parts.push(title);
  }
  if (text) {
    parts.push(text);
  }
  if (url && !text.includes(url) && title !== url) {
    parts.push(url);
  }
  return cleanBoundedText(parts.join('\n'), MAX_SHARE_EXT_DRAFT_TEXT);
}

function readStringParam(params: Record<string, Object> | undefined, keys: readonly string[]): string {
  if (!params) return '';
  for (let i = 0; i < keys.length; i++) {
    const val = params[keys[i]];
    if (typeof val === 'string' && val.trim().length > 0) {
      return val;
    }
  }
  return '';
}

/**
 * Normalize ShareKit records and Want fallback URI/parameters into a bounded, sanitized payload.
 * Unsafe URIs are rejected and tracked in `rejectedUris` without ever throwing.
 */
export function normalizeShareExtensionPayload(
  records: readonly ShareRecordInput[],
  fallbackUri: string = '',
  fallbackParams?: Record<string, Object>,
  providerOnly: boolean = false
): ShareExtensionPayload {
  let title = '';
  let url = '';
  const textParts: string[] = [];
  const mediaUris: string[] = [];
  const mediaItems: ShareMediaItem[] = [];
  const rejectedUris: string[] = [];
  const seenMedia = new Set<string>();
  const mediaIndexByKey = new Map<string, number>();
  let overflowMediaCount = 0;
  let scanTruncated = false;
  let scannedCount = 0;

  const recordRejectedUri = (raw: string): void => {
    const clipped = providerOnly ? 'unsupported:' + String(rejectedUris.length) : cleanBoundedText(raw, MAX_SHARE_EXT_URI);
    if (clipped && !rejectedUris.includes(clipped) && rejectedUris.length < MAX_SHARE_EXT_RECORDS) {
      rejectedUris.push(clipped);
    }
  };

  const considerUri = (rawUri: string, rawUtd: string, rawTitle: string): void => {
    if (typeof rawUri !== 'string' || !rawUri) return;
    const trimmed = rawUri;
    if (isSafeShareHttpUrl(trimmed)) {
      if (!url) url = trimmed;
      return;
    }
    if (providerOnly && !isSharedProviderUri(trimmed)) {
      recordRejectedUri(trimmed);
      return;
    }
    if (isSafeSharedMediaUri(trimmed) && rawUtd !== 'general.hyperlink') {
      const mediaKey = canonicalSharedMediaKey(trimmed);
      if (!mediaKey) {
        recordRejectedUri(trimmed);
        return;
      }
      if (seenMedia.has(mediaKey)) {
        // Upgrade empty UTD metadata when a later duplicate carries a valid UTD.
        const existingIdx = mediaIndexByKey.get(mediaKey);
        const cleanUtd = cleanBoundedText(rawUtd, 128);
        if (existingIdx !== undefined && cleanUtd && !mediaItems[existingIdx].utd) {
          mediaItems[existingIdx].utd = cleanUtd;
          mediaItems[existingIdx].isImage = isImageMediaHint(mediaItems[existingIdx].uri, cleanUtd);
        }
        return;
      }
      seenMedia.add(mediaKey);
      if (mediaUris.length >= MAX_SHARE_EXT_MEDIA_URIS) {
        overflowMediaCount++;
        return;
      }
      mediaIndexByKey.set(mediaKey, mediaItems.length);
      mediaUris.push(trimmed);
      const fileName = extractUriFileName(trimmed) || cleanBoundedText(rawTitle, 120) || 'shared-file';
      mediaItems.push({
        uri: trimmed,
        fileName: fileName,
        utd: cleanBoundedText(rawUtd, 128),
        isImage: isImageMediaHint(trimmed, rawUtd)
      });
      return;
    }
    recordRejectedUri(trimmed);
  };

  for (let i = 0; i < records.length; i++) {
    if (scannedCount >= MAX_SHARE_EXT_SCAN_RECORDS) {
      scanTruncated = true;
      break;
    }
    scannedCount++;
    const rec = records[i];
    if (!rec) continue;
    const recTitle = cleanBoundedText(rec.title || '', MAX_SHARE_EXT_TITLE);
    const recContent = cleanBoundedText(rec.content || '', MAX_SHARE_EXT_TEXT);
    const recDesc = cleanBoundedText(rec.description || '', MAX_SHARE_EXT_TEXT);
    const recUtd = normalizeShareUtd(rec.utd || '');
    if (rec.utd && !recUtd) {
      if (rec.uri) recordRejectedUri(rec.uri);
      continue;
    }

    if (!title && recTitle) title = recTitle;
    if (rec.uri) {
      considerUri(rec.uri, recUtd, recTitle);
    }
    if (recContent) {
      if (recUtd === 'general.hyperlink' && !isSafeShareHttpUrl(recContent)) {
        recordRejectedUri(recContent);
      } else if (isSafeShareHttpUrl(recContent)) {
        if (!url) url = recContent;
      } else if (/^(javascript|data|vbscript|file|fd|content|datashare|https?):/i.test(recContent)) {
        recordRejectedUri(recContent);
      } else if (!textParts.includes(recContent)) {
        textParts.push(recContent);
      }
    }
    if (recDesc && recDesc !== recContent && recDesc !== recTitle && !textParts.includes(recDesc)) {
      textParts.push(recDesc);
    }
  }

  if (fallbackUri) {
    considerUri(fallbackUri, '', title);
  }

  if (fallbackParams) {
    const paramTitle = cleanBoundedText(
      readStringParam(fallbackParams, ['ohos.extra.param.key.shareTitle', 'title', 'subject']),
      MAX_SHARE_EXT_TITLE
    );
    const paramUrl = readStringParam(fallbackParams, ['ohos.extra.param.key.shareUrl', 'url']);
    const paramText = cleanBoundedText(
      readStringParam(fallbackParams, ['ohos.extra.param.key.shareAbstract', 'text', 'content', 'summary']),
      MAX_SHARE_EXT_TEXT
    );
    if (!title && paramTitle) title = paramTitle;
    if (paramUrl) considerUri(paramUrl, '', title);
    if (paramText && !textParts.includes(paramText)) {
      if (isSafeShareHttpUrl(paramText)) {
        if (!url) url = paramText;
      } else if (/^(javascript|data|vbscript|file|fd|content|datashare|https?):/i.test(paramText)) {
        recordRejectedUri(paramText);
      } else {
        textParts.push(paramText);
      }
    }
    const streamRaw = fallbackParams['ability.params.stream'];
    if (Array.isArray(streamRaw)) {
      for (let i = 0; i < streamRaw.length; i++) {
        if (scannedCount >= MAX_SHARE_EXT_SCAN_RECORDS) {
          scanTruncated = true;
          break;
        }
        scannedCount++;
        if (typeof streamRaw[i] === 'string') {
          considerUri(streamRaw[i] as string, '', title);
        }
      }
    } else if (typeof streamRaw === 'string') {
      if (scannedCount >= MAX_SHARE_EXT_SCAN_RECORDS) {
        scanTruncated = true;
      } else {
        scannedCount++;
        considerUri(streamRaw, '', title);
      }
    }
  }

  const text = cleanBoundedText(textParts.join('\n'), MAX_SHARE_EXT_TEXT);
  let draftText = formatBaseDraft(title, text, url);
  if (!draftText && mediaItems.length > 0) {
    draftText = formatMediaFallbackSummary(mediaItems, overflowMediaCount);
  }
  const hasContent = Boolean(title || text || url || mediaItems.length > 0);

  return {
    hasContent: hasContent,
    title: title,
    text: text,
    url: url,
    mediaUris: mediaUris,
    mediaItems: mediaItems,
    rejectedUris: rejectedUris,
    overflowMediaCount: overflowMediaCount,
    scanTruncated: scanTruncated,
    draftText: draftText
  };
}

/** Only OS-granted provider URIs may enter from another application. In particular,
 * a sender cannot ask the receiver to read its own fd or private sandbox path. */
export function normalizeIncomingShare(records: readonly ShareRecordInput[], fallbackUri: string = '',
  params?: Record<string, Object>): ShareExtensionPayload {
  if (!Array.isArray(records) || records.length > MAX_SHARE_EXT_RECORDS) return normalizeShareExtensionPayload([]);
  const payload = normalizeShareExtensionPayload(records, fallbackUri, params, true);
  if (payload.scanTruncated || payload.overflowMediaCount) {
    return normalizeShareExtensionPayload([]);
  }
  return payload;
}

export function formatMediaFallbackSummary(mediaItems: readonly ShareMediaItem[], overflowCount: number = 0): string {
  if (!mediaItems || mediaItems.length === 0) return '';
  const names = mediaItems
    .map((item: ShareMediaItem): string => item.fileName)
    .filter((name: string): boolean => name.length > 0)
    .slice(0, 4);
  if (names.length === 0) return '';
  const safeOverflow = Number.isFinite(overflowCount) && overflowCount > 0 ? Math.floor(overflowCount) : 0;
  const totalCount = mediaItems.length + safeOverflow;
  if (totalCount === 1 && names.length === 1) return 'Shared attachment: ' + names[0];
  const extra = totalCount > names.length ? ' (+' + String(totalCount - names.length) + ')' : '';
  return 'Shared attachments: ' + names.join(', ') + extra;
}

export function formatSharedMediaUrisSummary(mediaUris: readonly string[]): string {
  if (!mediaUris || mediaUris.length === 0) return '';
  const items: ShareMediaItem[] = [];
  const seen = new Set<string>();
  let overflow = 0;
  for (let i = 0; i < mediaUris.length; i++) {
    const safe = sanitizeSharedMediaUri(mediaUris[i]);
    if (!safe) continue;
    const key = canonicalSharedMediaKey(safe);
    if (!key || seen.has(key)) continue;
    seen.add(key);
    if (items.length >= MAX_SHARE_EXT_MEDIA_URIS) {
      overflow++;
      continue;
    }
    items.push({
      uri: safe,
      fileName: extractUriFileName(safe) || 'shared-file',
      utd: '',
      isImage: isImageMediaHint(safe, '')
    });
  }
  return formatMediaFallbackSummary(items, overflow);
}

/**
 * Re-hydrate a serialized `ShareExtensionPayload` JSON from `PersonaShareExtensionAbility`
 * while keeping text/title/URL outside the media scan budget, merging duplicate candidates
 * (preserving the first valid non-empty `utd` and `fileName`), enforcing a single global
 * `MAX_SHARE_EXT_SCAN_RECORDS` counter (`scanTruncated`), and re-validating every URL/URI
 * fail-closed.
 *
 * `overflowMediaCount` contract: upstream overflow count for the same original share batch,
 * merged with recomputed overflow via `Math.max`.
 */
export function hydrateSharePayloadFromSerializedJson(rawJson: string): ShareExtensionPayload {
  if (!rawJson || rawJson.length > 262144 || !rawJson.trim()) {
    return normalizeShareExtensionPayload([]);
  }
  let parsed: Record<string, Object> | undefined;
  try {
    const obj = JSON.parse(rawJson) as Object;
    if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
      parsed = obj as Record<string, Object>;
    }
  } catch (_) {
    return normalizeShareExtensionPayload([]);
  }
  if (!parsed) return normalizeShareExtensionPayload([]);

  const title = typeof parsed['title'] === 'string' ? (parsed['title'] as string) : '';
  const text = typeof parsed['text'] === 'string' ? (parsed['text'] as string) : '';
  const url = typeof parsed['url'] === 'string' ? (parsed['url'] as string) : '';

  const mergedByKey = new Map<string, ShareRecordInput>();
  const fileNamesByKey = new Map<string, string>();
  const rejectedFromScan: string[] = [];
  let scanTruncated = parsed['scanTruncated'] === true;
  let scannedMedia = 0;

  const noteRejected = (raw: string): void => {
    const clipped = cleanBoundedText(raw, MAX_SHARE_EXT_URI);
    if (clipped && !rejectedFromScan.includes(clipped) && rejectedFromScan.length < MAX_SHARE_EXT_RECORDS) {
      rejectedFromScan.push(clipped);
    }
  };

  const considerSerializedMedia = (uri: string, utd: string, fileName: string): void => {
    const trimmed = uri.trim();
    if (!trimmed) return;
    if (isSafeShareHttpUrl(trimmed)) return;
    if (!isSafeSharedMediaUri(trimmed)) {
      noteRejected(trimmed);
      return;
    }
    const key = canonicalSharedMediaKey(trimmed);
    if (!key) {
      noteRejected(trimmed);
      return;
    }
    const cleanUtd = cleanBoundedText(utd, 128);
    const cleanName = cleanBoundedText(fileName, 120);
    const existing = mergedByKey.get(key);
    if (existing) {
      if (!existing.utd && cleanUtd) {
        existing.utd = cleanUtd;
      }
    } else {
      mergedByKey.set(key, { uri: trimmed, utd: cleanUtd, title: '' });
    }
    if (cleanName && !fileNamesByKey.has(key)) {
      fileNamesByKey.set(key, cleanName);
    }
  };

  const rawItems = parsed['mediaItems'];
  if (Array.isArray(rawItems)) {
    for (let i = 0; i < rawItems.length; i++) {
      if (scannedMedia >= MAX_SHARE_EXT_SCAN_RECORDS) {
        scanTruncated = true;
        break;
      }
      scannedMedia++;
      const row = rawItems[i] as Record<string, Object>;
      if (!row || typeof row !== 'object') continue;
      const uri = typeof row['uri'] === 'string' ? (row['uri'] as string) : '';
      const utd = typeof row['utd'] === 'string' ? (row['utd'] as string) : '';
      const fileName = typeof row['fileName'] === 'string' ? (row['fileName'] as string) : '';
      if (uri) considerSerializedMedia(uri, utd, fileName);
    }
  }
  const rawUris = parsed['mediaUris'];
  if (Array.isArray(rawUris)) {
    for (let i = 0; i < rawUris.length; i++) {
      if (scannedMedia >= MAX_SHARE_EXT_SCAN_RECORDS) {
        scanTruncated = true;
        break;
      }
      scannedMedia++;
      if (typeof rawUris[i] === 'string') {
        considerSerializedMedia(rawUris[i] as string, '', '');
      }
    }
  }

  // Keep text/title/URL record outside media scan cap by seeding via fallbackParams when media fills budget.
  const mediaRecords: ShareRecordInput[] = Array.from(mergedByKey.values());
  const fallbackParams: Record<string, Object> = {};
  if (title) fallbackParams['title'] = title;
  if (text) fallbackParams['text'] = text;
  if (url) fallbackParams['url'] = url;
  const normalized = normalizeShareExtensionPayload(mediaRecords, '', fallbackParams);
  normalized.scanTruncated = normalized.scanTruncated || scanTruncated;

  for (let i = 0; i < normalized.mediaItems.length; i++) {
    const key = canonicalSharedMediaKey(normalized.mediaItems[i].uri);
    const preserved = key ? fileNamesByKey.get(key) : undefined;
    if (preserved) {
      normalized.mediaItems[i].fileName = preserved;
    }
  }

  for (let i = 0; i < rejectedFromScan.length && normalized.rejectedUris.length < MAX_SHARE_EXT_RECORDS; i++) {
    if (!normalized.rejectedUris.includes(rejectedFromScan[i])) {
      normalized.rejectedUris.push(rejectedFromScan[i]);
    }
  }
  const rawRejected = parsed['rejectedUris'];
  if (Array.isArray(rawRejected)) {
    for (let i = 0; i < rawRejected.length && normalized.rejectedUris.length < MAX_SHARE_EXT_RECORDS; i++) {
      if (typeof rawRejected[i] !== 'string') continue;
      const candidate = (rawRejected[i] as string).trim();
      if (!candidate || isSafeShareHttpUrl(candidate) || isSafeSharedMediaUri(candidate)) continue;
      const clipped = cleanBoundedText(candidate, MAX_SHARE_EXT_URI);
      if (clipped && !normalized.rejectedUris.includes(clipped)) {
        normalized.rejectedUris.push(clipped);
      }
    }
  }
  const rawOverflow = parsed['overflowMediaCount'];
  if (typeof rawOverflow === 'number' && Number.isFinite(rawOverflow) && rawOverflow > 0) {
    const extra = Math.min(Math.floor(rawOverflow), MAX_SHARE_EXT_SCAN_RECORDS);
    if (extra > normalized.overflowMediaCount) {
      normalized.overflowMediaCount = extra;
    }
  }
  if (!normalized.title && !normalized.text && !normalized.url && normalized.mediaItems.length > 0) {
    normalized.draftText = formatMediaFallbackSummary(normalized.mediaItems, normalized.overflowMediaCount);
  }
  return normalized;
}

/**
 * Merge pre-upload OCR text and NLP extracted entities into preview draft and to-do fields
 * without duplicating title, original text, or URLs.
 */
export function mergeSharePrefill(
  payload: ShareExtensionPayload,
  rawOcrText: string = '',
  prefill?: TodoEntityPrefill
): SharePrefillMergeResult {
  const ocrText = cleanBoundedText(rawOcrText, MAX_SHARE_EXT_OCR_TEXT);
  const segments: string[] = [];
  const pushUnique = (candidate: string): void => {
    const clean = cleanBoundedText(candidate, MAX_SHARE_EXT_TEXT);
    if (!clean) return;
    for (let i = 0; i < segments.length; i++) {
      if (segments[i] === clean || segments[i].includes(clean)) return;
    }
    segments.push(clean);
  };

  if (payload.title && payload.title !== payload.text && payload.title !== payload.url) {
    pushUnique(payload.title);
  }
  if (payload.text) {
    pushUnique(payload.text);
  }
  if (ocrText) {
    const seenLines = new Set<string>();
    if (payload.title) seenLines.add(payload.title.trim());
    if (payload.url) seenLines.add(payload.url.trim());
    if (payload.text) {
      const textLines = payload.text.split(/\r?\n/);
      for (let i = 0; i < textLines.length; i++) {
        const tl = textLines[i].trim();
        if (tl) seenLines.add(tl);
      }
    }
    const dedupedOcrLines = ocrText
      .split(/\r?\n/)
      .map((line: string): string => line.trim())
      .filter((line: string): boolean => line.length > 0 && !seenLines.has(line));
    if (dedupedOcrLines.length > 0) {
      pushUnique(dedupedOcrLines.join('\n'));
    }
  }
  if (payload.url) {
    pushUnique(payload.url);
  }

  let usedFallbackSummary = false;
  if (segments.length === 0 && payload.mediaItems.length > 0) {
    const fallback = formatMediaFallbackSummary(payload.mediaItems, payload.overflowMediaCount);
    if (fallback) {
      segments.push(fallback);
      usedFallbackSummary = true;
    }
  }

  const draftText = cleanBoundedText(segments.join('\n\n'), MAX_SHARE_EXT_DRAFT_TEXT);

  const urls: string[] = [];
  const addUrl = (rawUrl: string): void => {
    const safe = sanitizeShareHttpUrl(rawUrl);
    if (safe && !urls.includes(safe)) urls.push(safe);
  };
  if (payload.url) addUrl(payload.url);
  if (prefill && Array.isArray(prefill.urls)) {
    for (let i = 0; i < prefill.urls.length; i++) addUrl(prefill.urls[i]);
  }

  const emails: string[] = [];
  if (prefill && Array.isArray(prefill.emails)) {
    for (let i = 0; i < prefill.emails.length; i++) {
      const email = cleanBoundedText(prefill.emails[i], 256);
      if (email && !emails.includes(email)) emails.push(email);
    }
  }

  const dueDate = prefill ? cleanBoundedText(prefill.dueDate, 32) : '';
  const dueAt = prefill ? cleanBoundedText(prefill.dueAt, 64) : '';
  const location = prefill ? cleanBoundedText(prefill.location, 160) : '';

  let todoSource = payload.title || payload.text || ocrText || payload.url;
  if (!todoSource && payload.mediaItems.length > 0) {
    todoSource = payload.mediaItems[0].fileName;
  }
  const firstLine = (todoSource || '')
    .split(/\r?\n/)
    .map((line: string): string => line.trim())
    .find((line: string): boolean => line.length > 0) || '';
  const todoTitle = cleanBoundedText(firstLine, MAX_SHARE_EXT_TODO_TITLE);

  return {
    draftText: draftText,
    todoTitle: todoTitle,
    dueDate: dueDate,
    dueAt: dueAt,
    location: location,
    urls: urls,
    emails: emails,
    ocrText: ocrText,
    usedFallbackSummary: usedFallbackSummary
  };
}

export function buildDefaultShareTargets(
  activeProfileId: string = '',
  activeProfileName: string = '',
  activeManagerId: string = '',
  sessions: readonly ShareTargetOption[] = []
): ShareTargetOption[] {
  const out: ShareTargetOption[] = [];
  const profileId = cleanSingleLineId(activeProfileId);
  const managerId = cleanSingleLineId(activeManagerId);
  const profileLabel = cleanBoundedText(activeProfileName, 80) || 'Persona Assistant';

  out.push({
    id: 'assistant:main',
    kind: 'assistant',
    label: profileLabel,
    subtitle: profileId ? 'Main Assistant' : 'Stage in Persona',
    profileId: profileId,
    managerId: managerId,
    machineId: '',
    sessionId: ''
  });

  const seenIds = new Set<string>(['assistant:main']);
  for (let i = 0; i < sessions.length && out.length < 8; i++) {
    const item = sessions[i];
    if (!item) continue;
    const cleanId = cleanSingleLineId(item.id);
    if (!cleanId || seenIds.has(cleanId)) continue;
    const cleanMachineId = cleanSingleLineId(item.machineId);
    const cleanSessionId = cleanSingleLineId(item.sessionId);
    if (!cleanMachineId || !cleanSessionId) continue;
    seenIds.add(cleanId);
    out.push({
      id: cleanId,
      kind: 'session',
      label: cleanBoundedText(item.label, 80) || cleanSessionId,
      subtitle: cleanBoundedText(item.subtitle, 80),
      profileId: cleanSingleLineId(item.profileId) || profileId,
      managerId: cleanSingleLineId(item.managerId) || managerId,
      machineId: cleanMachineId,
      sessionId: cleanSessionId
    });
  }

  return out;
}

export function createInitialShareExtensionState(
  payload: ShareExtensionPayload,
  targets: readonly ShareTargetOption[] = buildDefaultShareTargets(),
  prefill?: TodoEntityPrefill,
  ocrSupported: boolean = false
): ShareExtensionState {
  const safeTargets = targets.length > 0 ? targets.slice() : buildDefaultShareTargets();
  const merged = mergeSharePrefill(payload, '', prefill);
  return {
    payload: payload,
    mode: 'draft',
    targets: safeTargets,
    selectedTargetId: safeTargets[0].id,
    draftText: merged.draftText || payload.draftText,
    todoTitle: merged.todoTitle,
    dueDate: merged.dueDate,
    dueAt: merged.dueAt,
    location: merged.location,
    urls: merged.urls,
    emails: merged.emails,
    ocrText: '',
    ocrApplied: false,
    ocrSupported: ocrSupported,
    confirmSendArmed: false,
    autoSend: false
  };
}

export function setShareExtensionMode(state: ShareExtensionState, mode: ShareDraftMode): ShareExtensionState {
  return {
    payload: state.payload,
    mode: mode,
    targets: state.targets,
    selectedTargetId: state.selectedTargetId,
    draftText: state.draftText,
    todoTitle: state.todoTitle,
    dueDate: state.dueDate,
    dueAt: state.dueAt,
    location: state.location,
    urls: state.urls,
    emails: state.emails,
    ocrText: state.ocrText,
    ocrApplied: state.ocrApplied,
    ocrSupported: state.ocrSupported,
    confirmSendArmed: false,
    autoSend: false
  };
}

export function setShareExtensionConfirmArmed(state: ShareExtensionState, armed: boolean): ShareExtensionState {
  return {
    payload: state.payload,
    mode: state.mode,
    targets: state.targets,
    selectedTargetId: state.selectedTargetId,
    draftText: state.draftText,
    todoTitle: state.todoTitle,
    dueDate: state.dueDate,
    dueAt: state.dueAt,
    location: state.location,
    urls: state.urls,
    emails: state.emails,
    ocrText: state.ocrText,
    ocrApplied: state.ocrApplied,
    ocrSupported: state.ocrSupported,
    confirmSendArmed: state.mode === 'send' ? Boolean(armed) : false,
    autoSend: false
  };
}

/** Strict safety gate: network send requires explicit 'send' mode, armed confirmation, and explicit tap. */
export function canDispatchConfirmedSend(state: ShareExtensionState, userTappedConfirm: boolean): boolean {
  if (!userTappedConfirm) return false;
  if (state.mode !== 'send') return false;
  if (!state.confirmSendArmed) return false;
  return state.draftText.trim().length > 0;
}

export function findSelectedShareTarget(state: ShareExtensionState): ShareTargetOption {
  for (let i = 0; i < state.targets.length; i++) {
    if (state.targets[i].id === state.selectedTargetId) {
      return state.targets[i];
    }
  }
  return state.targets[0] || buildDefaultShareTargets()[0];
}

function dedupeSafeMediaUris(rawUris: readonly string[]): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < rawUris.length && out.length < MAX_SHARE_EXT_MEDIA_URIS; i++) {
    const safe = sanitizeSharedMediaUri(rawUris[i]);
    if (!safe) continue;
    const key = canonicalSharedMediaKey(safe);
    if (!key || seen.has(key)) continue;
    seen.add(key);
    out.push(safe);
  }
  return out;
}

export function buildShareHandoffEnvelope(
  state: ShareExtensionState,
  token: string,
  nowMs: number = Date.now()
): ShareHandoffEnvelope {
  const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : Date.now();
  const safeToken = state.payload.scanTruncated || state.payload.overflowMediaCount > 0 ||
    state.payload.mediaUris.length > MAX_SHARE_EXT_MEDIA_URIS ? '' : cleanSingleLineId(token);
  const target = findSelectedShareTarget(state);
  const safeDraft = cleanBoundedText(state.draftText, MAX_SHARE_EXT_DRAFT_TEXT);
  const safeTodoTitle = cleanBoundedText(state.todoTitle || safeDraft, MAX_SHARE_EXT_TODO_TITLE);

  return {
    version: 1,
    token: safeToken,
    createdAtMs: safeNow,
    expiresAtMs: safeNow + SHARE_HANDOFF_TTL_MS,
    mode: 'draft',
    autoSend: false,
    targetProfileId: cleanSingleLineId(target.profileId),
    targetManagerId: cleanSingleLineId(target.managerId),
    targetMachineId: cleanSingleLineId(target.machineId),
    targetSessionId: cleanSingleLineId(target.sessionId),
    title: cleanBoundedText(state.payload.title, MAX_SHARE_EXT_TITLE),
    text: cleanBoundedText(state.payload.text, MAX_SHARE_EXT_TEXT),
    url: sanitizeShareHttpUrl(state.payload.url),
    mediaUris: state.payload.mediaUris.slice(),
    ocrText: cleanBoundedText(state.ocrText, MAX_SHARE_EXT_OCR_TEXT),
    draftText: safeDraft,
    todoTitle: safeTodoTitle,
    todoDueDate: cleanBoundedText(state.dueDate, 32),
    todoDueAt: cleanBoundedText(state.dueAt, 64),
    todoLocation: cleanBoundedText(state.location, 160),
    urls: state.urls
      .map((u: string): string => sanitizeShareHttpUrl(u))
      .filter((u: string): boolean => u.length > 0)
      .slice(0, 16),
    emails: state.emails
      .map((e: string): string => cleanBoundedText(e, 256))
      .filter((e: string): boolean => e.length > 0)
      .slice(0, 16)
  };
}

export function serializeShareHandoffEnvelope(envelope: ShareHandoffEnvelope): string {
  return JSON.stringify(envelope);
}

export function parseShareHandoffEnvelope(
  raw: string,
  nowMs: number = Date.now(),
  allowExpired: boolean = false
): ShareHandoffEnvelope | undefined {
  if (!raw || raw.length > 65536) return undefined;
  try {
    const parsed = JSON.parse(raw) as Record<string, Object>;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
    if (parsed['version'] !== 1) return undefined;
    const token = cleanSingleLineId(typeof parsed['token'] === 'string' ? (parsed['token'] as string) : '');
    if (!token || token !== parsed['token']) return undefined;
    for (const key of ['targetProfileId', 'targetManagerId', 'targetMachineId', 'targetSessionId']) {
      const value = parsed[key];
      if (typeof value !== 'string' || value !== cleanSingleLineId(value)) return undefined;
    }
    if ((!parsed['targetProfileId'] && (parsed['targetManagerId'] || parsed['targetMachineId'])) ||
      !!parsed['targetMachineId'] !== !!parsed['targetSessionId']) return undefined;

    const createdAtMs = typeof parsed['createdAtMs'] === 'number' && Number.isFinite(parsed['createdAtMs'])
      ? Math.floor(parsed['createdAtMs'] as number)
      : 0;
    const expiresAtMs = typeof parsed['expiresAtMs'] === 'number' && Number.isFinite(parsed['expiresAtMs'])
      ? Math.floor(parsed['expiresAtMs'] as number)
      : 0;
    const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : Date.now();
    if (createdAtMs !== parsed['createdAtMs'] || expiresAtMs !== parsed['expiresAtMs'] ||
      createdAtMs <= 0 || createdAtMs > safeNow || expiresAtMs <= createdAtMs ||
      (!allowExpired && expiresAtMs <= safeNow) ||
      expiresAtMs - createdAtMs > SHARE_HANDOFF_TTL_MS) return undefined;


    const readStr = (key: string, maxLen: number): string => {
      const val = parsed[key];
      return typeof val === 'string' ? cleanBoundedText(val, maxLen) : '';
    };
    const readStrArr = (key: string): string[] => {
      const val = parsed[key];
      if (!Array.isArray(val)) return [];
      const out: string[] = [];
      for (let i = 0; i < val.length; i++) {
        if (typeof val[i] === 'string') out.push(val[i] as string);
      }
      return out;
    };

    const media = parsed['mediaUris'];
    if (!Array.isArray(media) || media.length > MAX_SHARE_EXT_MEDIA_URIS) return undefined;
    const mediaUris = dedupeSafeMediaUris(readStrArr('mediaUris'));
    if (mediaUris.length !== media.length || mediaUris.some((uri: string, i: number): boolean => uri !== media[i])) return undefined;
    const urls = readStrArr('urls')
      .map((u: string): string => sanitizeShareHttpUrl(u))
      .filter((u: string): boolean => u.length > 0)
      .slice(0, 16);
    const emails = readStrArr('emails')
      .map((e: string): string => cleanBoundedText(e, 256))
      .filter((e: string): boolean => e.length > 0)
      .slice(0, 16);

    const draftText = readStr('draftText', MAX_SHARE_EXT_DRAFT_TEXT);
    const todoTitle = readStr('todoTitle', MAX_SHARE_EXT_TODO_TITLE);
    const title = readStr('title', MAX_SHARE_EXT_TITLE);
    const text = readStr('text', MAX_SHARE_EXT_TEXT);
    const url = sanitizeShareHttpUrl(typeof parsed['url'] === 'string' ? (parsed['url'] as string) : '');
    const ocrText = readStr('ocrText', MAX_SHARE_EXT_OCR_TEXT);

    if (!draftText && !todoTitle && !title && !text && !url && mediaUris.length === 0) {
      return undefined;
    }

    return {
      version: 1,
      token: token,
      createdAtMs: createdAtMs,
      expiresAtMs: expiresAtMs,
      mode: 'draft',
      // Always force autoSend=false on deserialize/replay so cold opens never auto-send.
      autoSend: false,
      targetProfileId: cleanSingleLineId(readStr('targetProfileId', MAX_SHARE_EXT_ID)),
      targetManagerId: cleanSingleLineId(readStr('targetManagerId', MAX_SHARE_EXT_ID)),
      targetMachineId: cleanSingleLineId(readStr('targetMachineId', MAX_SHARE_EXT_ID)),
      targetSessionId: cleanSingleLineId(readStr('targetSessionId', MAX_SHARE_EXT_ID)),
      title: title,
      text: text,
      url: url,
      mediaUris: mediaUris,
      ocrText: ocrText,
      draftText: draftText,
      todoTitle: todoTitle,
      todoDueDate: readStr('todoDueDate', 32),
      todoDueAt: readStr('todoDueAt', 64),
      todoLocation: readStr('todoLocation', 160),
      urls: urls,
      emails: emails
    };
  } catch (_) {
    return undefined;
  }
}

export function parseConsumedHandoffTokens(raw: string, nowMs: number = Date.now()): ConsumedHandoffToken[] {
  if (!raw) return [];
  const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : Date.now();
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const out: ConsumedHandoffToken[] = [];
    const seen = new Set<string>();
    const items = parsed as Object[];
    for (let i = 0; i < items.length; i++) {
      const row = items[i] as Record<string, Object>;
      if (!row || typeof row !== 'object') continue;
      const token = cleanSingleLineId(typeof row['token'] === 'string' ? (row['token'] as string) : '');
      const consumedAtMs = typeof row['consumedAtMs'] === 'number' && Number.isFinite(row['consumedAtMs'])
        ? Math.floor(row['consumedAtMs'] as number)
        : 0;
      if (!token || consumedAtMs <= 0) continue;
      if (safeNow - consumedAtMs >= SHARE_HANDOFF_CONSUMED_TTL_MS) continue;
      if (seen.has(token)) continue;
      seen.add(token);
      out.push({ token: token, consumedAtMs: consumedAtMs });
    }
    if (out.length > MAX_CONSUMED_HANDOFF_TOKENS) {
      return out.slice(out.length - MAX_CONSUMED_HANDOFF_TOKENS);
    }
    return out;
  } catch (_) {
    return [];
  }
}

export function serializeConsumedHandoffTokens(tokens: readonly ConsumedHandoffToken[]): string {
  const capped = tokens.length > MAX_CONSUMED_HANDOFF_TOKENS
    ? tokens.slice(tokens.length - MAX_CONSUMED_HANDOFF_TOKENS)
    : tokens.slice();
  return JSON.stringify(capped);
}

/**
 * Pure atomic WAL state transition for consuming a staged share handoff envelope once.
 * Guarantees idempotency across cold starts, onNewWant, and resume races.
 */
export function consumeShareHandoffFromStoreState(
  currentEnvelopeRaw: string,
  currentConsumedRaw: string,
  expectedToken: string = '',
  nowMs: number = Date.now()
): ShareHandoffConsumeDecision {
  const safeNow = Number.isFinite(nowMs) && nowMs > 0 ? Math.floor(nowMs) : Date.now();
  const consumed = parseConsumedHandoffTokens(currentConsumedRaw, safeNow);
  const consumedSet = new Set<string>(consumed.map((entry: ConsumedHandoffToken): string => entry.token));
  const cleanExpected = cleanSingleLineId(expectedToken);

  if (!currentEnvelopeRaw || !currentEnvelopeRaw.trim()) {
    return {
      envelope: undefined,
      duplicate: cleanExpected ? consumedSet.has(cleanExpected) : false,
      expired: false,
      nextEnvelopeRaw: '',
      nextConsumedRaw: serializeConsumedHandoffTokens(consumed)
    };
  }

  const envelope = parseShareHandoffEnvelope(currentEnvelopeRaw, safeNow);
  if (!envelope) {
    return {
      envelope: undefined,
      duplicate: false,
      expired: true,
      nextEnvelopeRaw: '',
      nextConsumedRaw: serializeConsumedHandoffTokens(consumed)
    };
  }

  if (expectedToken !== cleanExpected || (cleanExpected && envelope.token !== cleanExpected)) {
    return {
      envelope: undefined,
      duplicate: consumedSet.has(cleanExpected),
      expired: false,
      nextEnvelopeRaw: currentEnvelopeRaw,
      nextConsumedRaw: serializeConsumedHandoffTokens(consumed)
    };
  }

  if (consumedSet.has(envelope.token)) {
    return {
      envelope: undefined,
      duplicate: true,
      expired: false,
      nextEnvelopeRaw: '',
      nextConsumedRaw: serializeConsumedHandoffTokens(consumed)
    };
  }

  const nextConsumed = consumed.concat([{ token: envelope.token, consumedAtMs: safeNow }]);
  return {
    envelope: envelope,
    duplicate: false,
    expired: false,
    nextEnvelopeRaw: '',
    nextConsumedRaw: serializeConsumedHandoffTokens(nextConsumed)
  };
}

/**
 * Determine whether a WAL-staged share handoff envelope belongs to a forgotten Hub and should be purged.
 */
export function shouldPurgeShareHandoffForHub(
  currentEnvelopeRaw: string,
  hubId: string,
  clearUnscoped: boolean = false,
  nowMs: number = Date.now()
): boolean {
  if (!currentEnvelopeRaw || !currentEnvelopeRaw.trim()) return false;
  const envelope = parseShareHandoffEnvelope(currentEnvelopeRaw, nowMs);
  if (!envelope) return true; // Expired or corrupt WAL entries are always safe to purge.
  const cleanHub = cleanSingleLineId(hubId);
  if (cleanHub && envelope.targetProfileId === cleanHub) return true;
  if (clearUnscoped && !envelope.targetProfileId) return true;
  return false;
}

export function extractShareHandoffTokenFromWant(uri: string = '', parameters?: Record<string, Object>): string {
  if (parameters) {
    const paramToken = parameters['personaShareHandoffToken'];
    if (typeof paramToken === 'string') {
      const clean = cleanSingleLineId(paramToken);
      if (clean) return clean;
    }
  }
  const trimmed = (uri || '').trim();
  if (!trimmed || !/^persona:\/\/open(?:\?|\/|$)/i.test(trimmed)) return '';
  const qIdx = trimmed.indexOf('?');
  if (qIdx < 0) return '';
  const query = trimmed.slice(qIdx + 1).split('#')[0];
  const pairs = query.split('&');
  for (let i = 0; i < pairs.length; i++) {
    const pair = pairs[i];
    const eq = pair.indexOf('=');
    const key = eq >= 0 ? pair.slice(0, eq) : pair;
    if (key !== 'handoffToken') continue;
    const rawVal = eq >= 0 ? pair.slice(eq + 1) : '';
    try {
      return cleanSingleLineId(decodeURIComponent(rawVal.replace(/\+/g, '%20')));
    } catch (_) {
      return '';
    }
  }
  return '';
}
