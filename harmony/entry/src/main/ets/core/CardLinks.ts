/**
 * Pure TypeScript deliverable link parser, validator, deduplicator, and badge metadata mapper
 * for Wave 39B (`#24259`, `labeled-task-deliverables`), aligned with `schema/wire/card-links.schema.json`
 * and cross-client behavior in Server, Web, iOS, and Android.
 *
 * Intentionally avoids redeclaring generated wire schema types from `CardLinksWire.ets`
 * (`TodoCardLink`, `TodoCardLinkKind`, `UnknownTodoCardLinkKind`, `parseTodoCardLinkKind`).
 */

import { parseXiaoYiUri } from './XiaoYiRoutes.ts';

export type CardDeliverableKindValue = 'preview' | 'recording' | 'report' | 'dashboard' | 'diff';

export const CARD_DELIVERABLE_KINDS: readonly CardDeliverableKindValue[] = [
  'preview',
  'recording',
  'report',
  'dashboard',
  'diff'
];

/** Unknown future kind preserved structurally identically to `UnknownTodoCardLinkKind`. */
export interface UnknownCardDeliverableKind {
  readonly unknown: string;
}

export type CardDeliverableKind = CardDeliverableKindValue | UnknownCardDeliverableKind;

export interface CardDeliverableInput {
  readonly label?: string;
  readonly url?: string;
  readonly kind?: string | CardDeliverableKind;
}

export interface CardDeliverableLink {
  readonly label: string;
  readonly url: string;
  readonly kind?: CardDeliverableKind;
  readonly knownKind?: CardDeliverableKindValue;
  readonly unknownKind: string;
}

export interface CardDeliverableKindMetadata {
  readonly isKnown: boolean;
  readonly knownKind?: CardDeliverableKindValue;
  readonly rawKind: string;
  readonly badgeKey: string;
  readonly customBadgeText: string;
  readonly symbolName: string;
}

function asObj(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function asStr(raw: Object | undefined): string {
  return typeof raw === 'string' ? raw : '';
}

function asRawKind(raw: Object | undefined): string | CardDeliverableKind | undefined {
  if (typeof raw === 'string') return raw;
  const obj = asObj(raw);
  if (obj) {
    const unknown = asStr(obj['unknown']).trim();
    if (unknown) {
      const preserved: UnknownCardDeliverableKind = { unknown };
      return preserved;
    }
  }
  return undefined;
}

export function isKnownCardDeliverableKind(value: string): boolean {
  return CARD_DELIVERABLE_KINDS.includes(value as CardDeliverableKindValue);
}

/**
 * Parses a raw `TodoCardLink.kind` string or preserves an already-wrapped unknown kind,
 * keeping future unknown values intact instead of dropping or coercing them.
 */
export function parseCardDeliverableKind(raw: string | CardDeliverableKind | undefined): CardDeliverableKind | undefined {
  if (!raw) return undefined;
  if (typeof raw !== 'string') {
    const unknownText = typeof raw.unknown === 'string' ? raw.unknown.trim() : '';
    if (!unknownText) return undefined;
    if (isKnownCardDeliverableKind(unknownText)) return unknownText as CardDeliverableKindValue;
    const preserved: UnknownCardDeliverableKind = { unknown: unknownText };
    return preserved;
  }
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  if (isKnownCardDeliverableKind(trimmed)) {
    return trimmed as CardDeliverableKindValue;
  }
  const unknown: UnknownCardDeliverableKind = { unknown: trimmed };
  return unknown;
}

export function cardDeliverableKindValue(kind: CardDeliverableKind | undefined): CardDeliverableKindValue | undefined {
  if (typeof kind === 'string' && isKnownCardDeliverableKind(kind)) {
    return kind as CardDeliverableKindValue;
  }
  return undefined;
}

export function unknownCardDeliverableKindText(kind: CardDeliverableKind | undefined): string {
  if (!kind || typeof kind === 'string') return '';
  return typeof kind.unknown === 'string' ? kind.unknown : '';
}

const KNOWN_KB_COLLECTIONS: readonly string[] = [
  'projects',
  'chats',
  'people',
  'docs',
  'meetings',
  'events',
  'recordings'
];

function safePersonaPart(value: string): boolean {
  return !!value && value !== '.' && value !== '..' && !/[\\\u0000-\u001f\u007f]/.test(value);
}

function decodeNextPercentLayer(value: string): string {
  return value.replace(/(?:%[0-9a-fA-F]{2})+/g, (chunk: string): string => {
    try {
      return decodeURIComponent(chunk);
    } catch (_) {
      return chunk.replace(/%[0-9a-fA-F]{2}/g, (single: string): string => {
        const code = parseInt(single.slice(1), 16);
        return code < 0x80 ? String.fromCharCode(code) : single;
      });
    }
  });
}

function hasUnsafePersonaPath(value: string): boolean {
  let current = value;
  for (let depth = 0; depth < 3; depth++) {
    if (/[\\\u0000-\u001f\u007f]/.test(current)) return true;
    const parts = current.split('/');
    for (let i = 0; i < parts.length; i++) {
      if (parts[i] === '.' || parts[i] === '..') return true;
    }
    const next = decodeNextPercentLayer(current);
    if (next === current) return false;
    current = next;
  }
  if (/[\\\u0000-\u001f\u007f]/.test(current)) return true;
  const tail = current.split('/');
  for (let i = 0; i < tail.length; i++) {
    if (tail[i] === '.' || tail[i] === '..') return true;
  }
  return false;
}

function hasEncodedSeparator(value: string): boolean {
  let current = value;
  for (let depth = 0; depth < 3; depth++) {
    if (current.includes('/')) return true;
    const next = decodeNextPercentLayer(current);
    if (next === current) return false;
    current = next;
  }
  return current.includes('/');
}

function sanitizePersonaDeliverableUrl(canonical: string): string {
  if (/%(?![0-9a-fA-F]{2})/.test(canonical)) return '';
  try {
    if (/[\\\u0000-\u001f\u007f]/.test(decodeURIComponent(canonical))) return '';
  } catch (_) {
    return '';
  }

  const afterScheme = canonical.slice('persona://'.length);
  if (!afterScheme || afterScheme.startsWith('/')) return '';

  const authorityEnd = afterScheme.search(/[/?#]/);
  const host = authorityEnd >= 0 ? afterScheme.slice(0, authorityEnd) : afterScheme;
  if (!host || host.includes('@')) return '';

  const hostLower = host.toLowerCase();
  const normalized = 'persona://' + hostLower + afterScheme.slice(host.length);

  if (hostLower === 'open') {
    if (parseXiaoYiUri(normalized)) {
      return normalized;
    }
    return '';
  }

  if (afterScheme.includes('?') || afterScheme.includes('#')) return '';
  if (authorityEnd <= 0 || afterScheme[authorityEnd] !== '/') return '';

  const encoded = afterScheme.slice(authorityEnd + 1);
  if (!encoded || encoded.endsWith('/')) return '';

  const segments = encoded.split('/');
  const decoded: string[] = [];
  for (let i = 0; i < segments.length; i++) {
    try {
      const part = decodeURIComponent(segments[i]);
      if (!safePersonaPart(part) || hasUnsafePersonaPath(part)) return '';
      decoded.push(part);
    } catch (_) {
      return '';
    }
  }

  if (hostLower === 'session') {
    if (decoded.length !== 2) return '';
    for (let i = 0; i < decoded.length; i++) {
      if (hasEncodedSeparator(decoded[i])) return '';
    }
    return normalized;
  }

  if (hostLower === 'task') {
    if (decoded.length !== 1 || hasEncodedSeparator(decoded[0])) return '';
    return normalized;
  }

  if (hostLower === 'kb') {
    if (decoded.length < 2 || !KNOWN_KB_COLLECTIONS.includes(decoded[0])) return '';
    for (let i = 0; i < decoded.length; i++) {
      if (hasEncodedSeparator(decoded[i])) return '';
    }
    return normalized;
  }

  if (hostLower === 'file') {
    if (decoded.length !== 2 || hasEncodedSeparator(decoded[0]) || !decoded[1].startsWith('/')) return '';
    if (hasUnsafePersonaPath(decoded[1])) return '';
    return normalized;
  }

  return '';
}

/**
 * Validates and normalizes safe deliverable URLs (`https://`, `http://`, `persona://`),
 * rejecting credentials, control characters, whitespace, backslashes, unsafe schemes,
 * malformed authorities, unsupported or unsafe `persona://` targets, and bare `/todos/<todoId>` self-links.
 */
export function sanitizeCardDeliverableUrl(raw: string, todoId: string = ''): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed) return '';
  if (/[\u0000-\u001F\u007F]/.test(trimmed)) return '';
  if (/\s/.test(trimmed)) return '';
  if (trimmed.includes('\\')) return '';

  const schemeMatch = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\//.exec(trimmed);
  if (!schemeMatch) return '';

  const scheme = schemeMatch[1].toLowerCase();
  if (scheme !== 'https' && scheme !== 'http' && scheme !== 'persona') {
    return '';
  }

  const afterScheme = trimmed.slice(schemeMatch[0].length);
  if (!afterScheme) return '';

  const canonical = scheme + '://' + afterScheme;
  if (scheme === 'persona') {
    return sanitizePersonaDeliverableUrl(canonical);
  }

  const pathOrQueryStart = afterScheme.search(/[/?#]/);
  const authority = pathOrQueryStart >= 0 ? afterScheme.slice(0, pathOrQueryStart) : afterScheme;
  if (!authority || authority.includes('@')) return '';

  const host = extractAuthorityHost(authority);
  if (!host) return '';

  const rest = pathOrQueryStart >= 0 ? afterScheme.slice(pathOrQueryStart) : '';
  const cleanTodoId = todoId.trim();
  const hasQueryOrHash = rest.includes('?') || rest.includes('#');
  if (cleanTodoId && !hasQueryOrHash && rest.startsWith('/')) {
    const pathname = rest.replace(/\/+$/, '');
    const selfRaw = '/todos/' + cleanTodoId;
    const selfEncoded = '/todos/' + encodeURIComponent(cleanTodoId);
    if (pathname === selfRaw || pathname === selfEncoded) {
      return '';
    }
  }

  return canonical;
}

function isValidTcpPort(port: string): boolean {
  if (!/^\d{1,5}$/.test(port)) return false;
  const num = Number(port);
  return Number.isInteger(num) && num >= 1 && num <= 65535;
}

function extractAuthorityHost(authority: string): string {
  if (!authority) return '';
  if (authority.startsWith('[')) {
    const close = authority.indexOf(']');
    if (close <= 1) return '';
    const inner = authority.slice(1, close);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.%]+$/.test(inner)) return '';
    const tail = authority.slice(close + 1);
    if (tail && (!tail.startsWith(':') || !isValidTcpPort(tail.slice(1)))) return '';
    return authority.slice(0, close + 1).toLowerCase();
  }
  if (authority.includes('[') || authority.includes(']')) return '';
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    const port = authority.slice(colonIdx + 1);
    if (!isValidTcpPort(port)) return '';
    host = authority.slice(0, colonIdx);
  }
  if (!host || host.startsWith('.') || host.endsWith('.') || host.includes('..') || !/^[a-zA-Z0-9.-]+$/.test(host)) {
    return '';
  }
  return host.toLowerCase();
}

function cardDeliverableDedupKey(safeUrl: string): string {
  const schemeIdx = safeUrl.indexOf('://');
  if (schemeIdx < 0) return safeUrl;
  const scheme = safeUrl.slice(0, schemeIdx).toLowerCase();
  const after = safeUrl.slice(schemeIdx + 3);
  if (scheme === 'persona') {
    return scheme + '://' + after;
  }
  const splitIdx = after.search(/[/?#]/);
  const authority = (splitIdx >= 0 ? after.slice(0, splitIdx) : after).toLowerCase();
  const rest = splitIdx >= 0 ? after.slice(splitIdx) : '';
  if (!rest) return scheme + '://' + authority + '/';
  return scheme + '://' + authority + rest;
}

export function cardDeliverableFallbackLabel(safeUrl: string): string {
  if (!safeUrl) return '';
  if (safeUrl.startsWith('persona://')) {
    const after = safeUrl.slice('persona://'.length);
    const endIdx = after.search(/[?#]/);
    const target = endIdx >= 0 ? after.slice(0, endIdx) : after;
    const cleaned = target.replace(/\/+$/, '');
    if (cleaned) {
      return cleaned.length <= 40 ? cleaned : cleaned.slice(0, 40);
    }
    return 'persona';
  }
  const schemeIdx = safeUrl.indexOf('://');
  if (schemeIdx < 0) return safeUrl;
  const after = safeUrl.slice(schemeIdx + 3);
  const splitIdx = after.search(/[/?#]/);
  const authority = splitIdx >= 0 ? after.slice(0, splitIdx) : after;
  const host = extractAuthorityHost(authority);
  if (host) return host;
  return safeUrl.length <= 48 ? safeUrl : safeUrl.slice(0, 48);
}

/**
 * Returns localized badge resource keys, symbol names, and unknown-kind preservation
 * metadata for rendering a `CardDeliverableLink`.
 */
export function cardDeliverableKindMetadata(link: CardDeliverableLink): CardDeliverableKindMetadata {
  const known = link.knownKind;
  if (known === 'preview') {
    return {
      isKnown: true,
      knownKind: 'preview',
      rawKind: 'preview',
      badgeKey: 'deliverable_kind_preview',
      customBadgeText: '',
      symbolName: 'eye'
    };
  }
  if (known === 'recording') {
    return {
      isKnown: true,
      knownKind: 'recording',
      rawKind: 'recording',
      badgeKey: 'deliverable_kind_recording',
      customBadgeText: '',
      symbolName: 'waveform'
    };
  }
  if (known === 'report') {
    return {
      isKnown: true,
      knownKind: 'report',
      rawKind: 'report',
      badgeKey: 'deliverable_kind_report',
      customBadgeText: '',
      symbolName: 'doc_plaintext'
    };
  }
  if (known === 'dashboard') {
    return {
      isKnown: true,
      knownKind: 'dashboard',
      rawKind: 'dashboard',
      badgeKey: 'deliverable_kind_dashboard',
      customBadgeText: '',
      symbolName: 'square_grid_2x2'
    };
  }
  if (known === 'diff') {
    return {
      isKnown: true,
      knownKind: 'diff',
      rawKind: 'diff',
      badgeKey: 'deliverable_kind_diff',
      customBadgeText: '',
      symbolName: 'arrow_left_arrow_right'
    };
  }
  if (link.unknownKind) {
    return {
      isKnown: false,
      rawKind: link.unknownKind,
      badgeKey: 'deliverable_kind_link',
      customBadgeText: link.unknownKind,
      symbolName: 'link'
    };
  }
  return {
    isKnown: false,
    rawKind: '',
    badgeKey: '',
    customBadgeText: '',
    symbolName: 'link'
  };
}

export function cardDeliverableBadgeText(link: CardDeliverableLink, trFn: (key: string) => string): string {
  const meta = cardDeliverableKindMetadata(link);
  if (meta.isKnown && meta.badgeKey) {
    return trFn(meta.badgeKey);
  }
  if (meta.customBadgeText) {
    return meta.customBadgeText;
  }
  return '';
}

export function formatCardDeliverableAccessibility(
  link: CardDeliverableLink,
  trFn: (key: string) => string
): string {
  const kindText = cardDeliverableBadgeText(link, trFn);
  if (kindText) {
    const template = trFn('deliverable_link_open_a11y');
    if (template && template !== 'deliverable_link_open_a11y') {
      return template.replace('{kind}', kindText).replace('{label}', link.label);
    }
    return kindText + ': ' + link.label;
  }
  const plainTemplate = trFn('deliverable_link_open_plain_a11y');
  if (plainTemplate && plainTemplate !== 'deliverable_link_open_plain_a11y') {
    return plainTemplate.replace('{label}', link.label);
  }
  return link.label;
}

export function cardDeliverableItemKey(link: CardDeliverableLink, index: number): string {
  return String(index) + '|' + link.url + '|' + link.label + '|' + (link.knownKind || link.unknownKind);
}

interface InternalLinkCandidate {
  readonly link: CardDeliverableLink;
  readonly explicitLabel: boolean;
}

function appendUniqueCandidate(
  out: InternalLinkCandidate[],
  indexByKey: Map<string, number>,
  rawUrl: string,
  rawLabel: string,
  rawKind: string | CardDeliverableKind | undefined,
  todoId: string
): void {
  const safeUrl = sanitizeCardDeliverableUrl(rawUrl, todoId);
  if (!safeUrl) return;
  const trimmedLabel = rawLabel.trim();
  const explicitLabel = trimmedLabel.length > 0;
  const label = explicitLabel ? trimmedLabel : cardDeliverableFallbackLabel(safeUrl);
  const parsedKind = parseCardDeliverableKind(rawKind);
  const knownKind = cardDeliverableKindValue(parsedKind);
  const unknownKind = unknownCardDeliverableKindText(parsedKind);
  const next: CardDeliverableLink = {
    label,
    url: safeUrl,
    kind: parsedKind,
    knownKind,
    unknownKind
  };

  const key = cardDeliverableDedupKey(safeUrl);
  const prevIdx = indexByKey.get(key);
  if (prevIdx === undefined) {
    indexByKey.set(key, out.length);
    out.push({ link: next, explicitLabel });
    return;
  }

  // Never drop an explicitly labeled or typed deliverable in favor of an earlier unlabeled match.
  const prev = out[prevIdx];
  const mergedLabel = prev.explicitLabel ? prev.link.label : next.label;
  const mergedExplicit = prev.explicitLabel || explicitLabel;
  const mergedKind = prev.link.kind ?? next.kind;
  const mergedKnownKind = prev.link.knownKind ?? next.knownKind;
  const mergedUnknownKind = prev.link.unknownKind || next.unknownKind;
  out[prevIdx] = {
    explicitLabel: mergedExplicit,
    link: {
      label: mergedLabel,
      url: prev.link.url,
      kind: mergedKind,
      knownKind: mergedKnownKind,
      unknownKind: mergedUnknownKind
    }
  };
}

/**
 * Normalizes structured deliverable links together with legacy single-URL fields.
 * Structured links are scanned first; URL matches are deduplicated cleanly without dropping
 * labeled entries, unsafe URLs are omitted, and unknown kinds remain intact.
 */
export function normalizeCardDeliverableLinks(
  structured: readonly (CardDeliverableInput | Record<string, Object>)[] | null | undefined,
  legacyUrls: readonly string[] | null | undefined = undefined,
  todoId: string = ''
): CardDeliverableLink[] {
  const candidates: InternalLinkCandidate[] = [];
  const indexByKey = new Map<string, number>();

  if (Array.isArray(structured)) {
    for (let i = 0; i < structured.length; i++) {
      const item = structured[i];
      if (!item || typeof item !== 'object') continue;
      const obj = asObj(item as Object);
      if (!obj) continue;
      const rawUrl = asStr(obj['url']);
      const rawLabel = asStr(obj['label']);
      const rawKind = asRawKind(obj['kind']);
      appendUniqueCandidate(candidates, indexByKey, rawUrl, rawLabel, rawKind, todoId);
    }
  }

  if (Array.isArray(legacyUrls)) {
    for (let i = 0; i < legacyUrls.length; i++) {
      const legacy = legacyUrls[i];
      if (typeof legacy !== 'string' || !legacy.trim()) continue;
      appendUniqueCandidate(candidates, indexByKey, legacy, '', undefined, todoId);
    }
  }

  const out: CardDeliverableLink[] = [];
  for (let i = 0; i < candidates.length; i++) {
    out.push(candidates[i].link);
  }
  return out;
}

function rawLinkRows(container: Record<string, Object> | null, key: string = 'links'): Record<string, Object>[] {
  if (!container) return [];
  const raw = container[key];
  if (!Array.isArray(raw)) return [];
  const out: Record<string, Object>[] = [];
  for (let i = 0; i < raw.length; i++) {
    const obj = asObj(raw[i] as Object);
    if (obj) out.push(obj);
  }
  return out;
}

/** Extracts safe deliverable links from a task ask payload (`ask.links` + legacy `link`/`url`/`evidence_url`). */
export function extractTaskAskDeliverables(
  ask: Record<string, Object> | null | undefined,
  todoId: string = ''
): CardDeliverableLink[] {
  const obj = asObj(ask);
  if (!obj) return [];
  const structured = rawLinkRows(obj);
  const legacy = [
    asStr(obj['evidence_link']),
    asStr(obj['evidence_url']),
    asStr(obj['link']),
    asStr(obj['url'])
  ];
  return normalizeCardDeliverableLinks(structured, legacy, todoId);
}

/**
 * Extracts safe deliverable links from a stored brief row (`row.links` + legacy `evidence_link`/`evidence_url`/`url`).
 * Deliberately ignores `row.link`, which stores the to-do navigation route rather than deliverable evidence.
 */
export function extractBriefRowDeliverables(
  row: Record<string, Object> | null | undefined,
  todoId: string = ''
): CardDeliverableLink[] {
  const obj = asObj(row);
  if (!obj) return [];
  const resolvedTodoId = todoId.trim() || asStr(obj['id']).trim();
  const structured = rawLinkRows(obj);
  const legacy = [
    asStr(obj['evidence_link']),
    asStr(obj['evidence_url']),
    asStr(obj['url'])
  ];
  return normalizeCardDeliverableLinks(structured, legacy, resolvedTodoId);
}

/**
 * Extracts safe deliverable links from an escalated/delegated interaction payload or direct `delegate` object.
 */
export function extractDelegateDeliverables(
  rawInteractionOrDelegate: Record<string, Object> | null | undefined,
  todoId: string = ''
): CardDeliverableLink[] {
  const root = asObj(rawInteractionOrDelegate);
  if (!root) return [];
  const nestedDelegate = asObj(root['delegate']);
  const primary = nestedDelegate ?? root;
  const resolvedTodoId = todoId.trim() || asStr(root['todo_id']).trim();

  const structured: Record<string, Object>[] = rawLinkRows(primary);
  if (nestedDelegate) {
    const rootLinks = rawLinkRows(root);
    for (let i = 0; i < rootLinks.length; i++) {
      structured.push(rootLinks[i]);
    }
  }

  const legacy: string[] = [
    asStr(primary['evidence_link']),
    asStr(primary['evidence_url']),
    asStr(primary['url']),
    asStr(primary['link'])
  ];
  if (nestedDelegate) {
    legacy.push(asStr(root['evidence_link']), asStr(root['evidence_url']), asStr(root['link']));
  }

  return normalizeCardDeliverableLinks(structured, legacy, resolvedTodoId);
}

/** Extracts safe deliverable links from a to-do decision record (`decision.links` + legacy URL fields). */
export function extractDecisionRecordDeliverables(
  decision: Record<string, Object> | null | undefined,
  todoId: string = ''
): CardDeliverableLink[] {
  const obj = asObj(decision);
  if (!obj) return [];
  const resolvedTodoId = todoId.trim() || asStr(obj['todo_id']).trim();
  const structured = rawLinkRows(obj);
  const legacy = [
    asStr(obj['evidence_link']),
    asStr(obj['evidence_url']),
    asStr(obj['url']),
    asStr(obj['link'])
  ];
  return normalizeCardDeliverableLinks(structured, legacy, resolvedTodoId);
}

/**
 * Extracts safe deliverable links from a to-do detail payload (`ask`, root `links`, `delivery`, `pr_url`,
 * and optional detail link entries), preserving labeled items and deduplicating identical URLs.
 */
export function extractTodoDetailDeliverables(
  rawTodo: Record<string, Object> | null | undefined,
  askOverride: Record<string, Object> | null | undefined = undefined,
  extraDetailLinks: readonly Record<string, Object>[] | null | undefined = undefined
): CardDeliverableLink[] {
  const todo = asObj(rawTodo);
  const ask = asObj(askOverride) ?? (todo ? asObj(todo['ask']) : null);
  const todoId = todo ? asStr(todo['id']).trim() : '';

  const structured: Record<string, Object>[] = [];
  const askLinks = rawLinkRows(ask);
  for (let i = 0; i < askLinks.length; i++) structured.push(askLinks[i]);

  if (todo) {
    const todoLinks = rawLinkRows(todo);
    for (let i = 0; i < todoLinks.length; i++) structured.push(todoLinks[i]);

    const delivery = asObj(todo['delivery']);
    const deliveryLinks = rawLinkRows(delivery);
    for (let i = 0; i < deliveryLinks.length; i++) structured.push(deliveryLinks[i]);
  }

  if (Array.isArray(extraDetailLinks)) {
    for (let i = 0; i < extraDetailLinks.length; i++) {
      const row = asObj(extraDetailLinks[i] as Object);
      if (row) structured.push(row);
    }
  }

  const legacy: string[] = [];
  if (ask) {
    legacy.push(asStr(ask['evidence_link']), asStr(ask['evidence_url']), asStr(ask['link']), asStr(ask['url']));
  }
  if (todo) {
    legacy.push(
      asStr(todo['evidence_link']),
      asStr(todo['evidence_url']),
      asStr(todo['pr_url']),
      asStr(todo['url'])
    );
    const delivery = asObj(todo['delivery']);
    if (delivery) {
      legacy.push(asStr(delivery['url']), asStr(delivery['link']));
    }
  }

  return normalizeCardDeliverableLinks(structured, legacy, todoId);
}
