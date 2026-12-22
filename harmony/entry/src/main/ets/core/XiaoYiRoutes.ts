/** Pure deep-link route parsing and building for XiaoYi, Intents Kit, A2A cards, and Share handoff. */

import { conflictingCardUris, isCardUri, parseCardUri } from './CardRoutes.ts';

export type XiaoYiDestination =
  | 'assistant'
  | 'meetings'
  | 'machines'
  | 'usage'
  | 'agents'
  | 'session'
  | 'todos'
  | 'knowledge'
  | 'health'
  | 'inbox'
  | 'inbox_history'
  | 'recording'
  | 'dictate'
  | 'search'
  | 'settings_xiaoyi'
  | 'watches'
  | 'share';

export interface XiaoYiRoute {
  dest: XiaoYiDestination;
  cardRoute?: boolean;
  meetingId?: string;
  todoId?: string;
  profile: string;
  manager: string;
  machine: string;
  session: string;
  autoStart: boolean;
  text: string;
  title: string;
  url: string;
  focus: string;
}

const MAX_URI_LENGTH: number = 16384;
const MAX_ID_LENGTH: number = 256;
const MAX_TEXT_LENGTH: number = 8000;
const MAX_TITLE_LENGTH: number = 256;
const MAX_URL_LENGTH: number = 2048;

const ALLOWED_DESTINATIONS: readonly XiaoYiDestination[] = [
  'assistant',
  'agents',
  'session',
  'todos',
  'knowledge',
  'health',
  'inbox',
  'inbox_history',
  'recording',
  'dictate',
  'search',
  'settings_xiaoyi',
  'watches',
  'share'
];

function hasControlChars(value: string): boolean {
  return /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/.test(value);
}

function hasAnyControlChars(value: string): boolean {
  return /[\u0000-\u001f\u007f]/.test(value);
}

function normalizeDestination(raw: string): XiaoYiDestination | undefined {
  const lowered = raw.trim().toLowerCase();
  if (lowered === 'todo') return 'todos';
  if (lowered === 'notifications' || lowered === 'inbox_history' || lowered === 'inbox-history') return 'inbox_history';
  if (lowered === 'recordings' || lowered === 'meeting') return 'recording';
  if (lowered === 'xiaoyi' || lowered === 'phone_xiaoyi') return 'settings_xiaoyi';
  if (lowered === 'assistant_watches' || lowered === 'watch') return 'watches';
  for (let i = 0; i < ALLOWED_DESTINATIONS.length; i++) {
    if (ALLOWED_DESTINATIONS[i] === lowered) return ALLOWED_DESTINATIONS[i];
  }
  return undefined;
}

function sanitizeId(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > MAX_ID_LENGTH || hasAnyControlChars(trimmed)) return '';
  return trimmed;
}

function sanitizeText(raw: string, maxLen: number): string {
  if (!raw) return '';
  const cleaned = raw.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '').trim();
  if (!cleaned) return '';
  const chars = Array.from(cleaned);
  return chars.length > maxLen ? chars.slice(0, maxLen).join('') : cleaned;
}

function isValidTcpPort(port: string): boolean {
  if (!/^\d{1,5}$/.test(port)) return false;
  const num = Number(port);
  return Number.isInteger(num) && num >= 1 && num <= 65535;
}

function isValidHttpAuthority(authority: string): boolean {
  if (!authority || authority.includes('@')) return false;
  if (authority.startsWith('[')) {
    const close = authority.indexOf(']');
    if (close <= 1) return false;
    const inner = authority.slice(1, close);
    if (!inner.includes(':') || !/^[0-9a-fA-F:.%]+$/.test(inner)) return false;
    const tail = authority.slice(close + 1);
    if (tail && (!tail.startsWith(':') || !isValidTcpPort(tail.slice(1)))) return false;
    return true;
  }
  if (authority.includes('[') || authority.includes(']')) return false;
  const colonIdx = authority.indexOf(':');
  let host = authority;
  if (colonIdx >= 0) {
    if (!isValidTcpPort(authority.slice(colonIdx + 1))) return false;
    host = authority.slice(0, colonIdx);
  }
  return !!host && !host.startsWith('.') && !host.endsWith('.') && !host.includes('..') &&
    /^[a-zA-Z0-9.-]+$/.test(host);
}

export function sanitizeHttpUrl(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > MAX_URL_LENGTH || hasAnyControlChars(trimmed) || /\s/.test(trimmed) || trimmed.includes('\\')) {
    return '';
  }
  const match = /^https?:\/\/([^/?#]+)/i.exec(trimmed);
  if (!match || !isValidHttpAuthority(match[1])) return '';
  return trimmed;
}

function safeEncodeURIComponent(value: string): string {
  let out = '';
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff) {
      if (i + 1 < value.length) {
        const next = value.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          out += value[i] + value[i + 1];
          i++;
          continue;
        }
      }
      out += '\uFFFD';
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      out += '\uFFFD';
    } else {
      out += value[i];
    }
  }
  return encodeURIComponent(out);
}

function decodeQueryValue(raw: string): string | undefined {
  try {
    return decodeURIComponent(raw.replace(/\+/g, '%20'));
  } catch (_) {
    return undefined;
  }
}

function decodePathSegment(raw: string): string | undefined {
  try {
    return decodeURIComponent(raw);
  } catch (_) {
    return undefined;
  }
}

function parseQueryParams(query: string): Map<string, string> | undefined {
  const params = new Map<string, string>();
  if (!query) return params;
  const pairs = query.split('&');
  for (let i = 0; i < pairs.length; i++) {
    const pair = pairs[i];
    if (!pair) continue;
    const eq = pair.indexOf('=');
    const rawKey = eq >= 0 ? pair.slice(0, eq) : pair;
    const rawValue = eq >= 0 ? pair.slice(eq + 1) : '';
    const key = decodeQueryValue(rawKey);
    const value = decodeQueryValue(rawValue);
    if (key === undefined || value === undefined) return undefined;
    if (params.has(key)) return undefined;
    params.set(key, value);
  }
  return params;
}

export function createXiaoYiRoute(dest: XiaoYiDestination): XiaoYiRoute {
  return {
    dest: dest,
    profile: '',
    manager: '',
    machine: '',
    session: '',
    autoStart: false,
    text: '',
    title: '',
    url: '',
    focus: ''
  };
}

/** Parse a `persona://open?...` URI. Pairing and password-login URIs return undefined. */
export function parseXiaoYiUri(uri: string): XiaoYiRoute | undefined {
  if (!uri || uri.length > MAX_URI_LENGTH || hasAnyControlChars(uri)) return undefined;
  const match = /^persona:\/\/([^/?#]+)(\/[^?#]*)?(?:\?([^#]*))?(?:#.*)?$/i.exec(uri.trim());
  if (!match) return undefined;
  const host = match[1].toLowerCase();
  if (host !== 'open') return undefined;

  // Card paths share the registered `open` host, but never fall back to XiaoYi's more permissive query grammar.
  if (/^\/+(widget|liveview)/i.test(match[2] || '')) {
    const parsed = parseCardUri(uri, 'widget') || parseCardUri(uri, 'liveview');
    if (!parsed) return undefined;
    const route = createXiaoYiRoute(parsed.dest);
    route.cardRoute = true;
    route.profile = parsed.profile;
    route.manager = parsed.manager;
    route.machine = parsed.machine;
    route.session = parsed.session;
    route.meetingId = parsed.meetingId;
    route.todoId = parsed.todoId;
    // A public link can open the recording screen, never authorize microphone capture.
    return route;
  }
  const params = parseQueryParams(match[3] || '');
  if (!params) return undefined;

  const pathTrimmed = (match[2] || '').replace(/^\/+|\/+$/g, '');
  const pathSegments = pathTrimmed ? pathTrimmed.split('/') : [];
  let pathDest = pathTrimmed;
  let pathFocus = '';
  if (pathSegments[0]?.toLowerCase() === 'notifications' && pathSegments.length <= 2) {
    pathDest = 'notifications';
    if (pathSegments[1]) {
      const decodedFocus = decodePathSegment(pathSegments[1]);
      if (decodedFocus === undefined) return undefined;
      pathFocus = decodedFocus;
    }
  }
  const rawDest = params.get('dest') || pathDest || 'assistant';
  let dest = normalizeDestination(rawDest);
  if (dest === 'inbox' && (params.get('view') || '').trim().toLowerCase() === 'history') {
    dest = 'inbox_history';
  }
  if (!dest) return undefined;

  const rawProfile = params.get('profile') || '';
  const rawManager = params.get('manager') || '';
  const rawMachine = params.get('machine') || '';
  const rawSession = params.get('session') || '';
  const rawFocus = params.get('focus') || pathFocus;
  if ((rawProfile && !sanitizeId(rawProfile)) ||
    (rawManager && !sanitizeId(rawManager)) ||
    (rawMachine && !sanitizeId(rawMachine)) ||
    (rawSession && !sanitizeId(rawSession)) ||
    (rawFocus && !sanitizeId(rawFocus))) {
    return undefined;
  }

  const route = createXiaoYiRoute(dest);
  route.profile = sanitizeId(rawProfile);
  route.manager = sanitizeId(rawManager);
  route.machine = sanitizeId(rawMachine);
  route.session = sanitizeId(rawSession);
  route.text = sanitizeText(params.get('text') || '', MAX_TEXT_LENGTH);
  route.title = sanitizeText(params.get('title') || '', MAX_TITLE_LENGTH);
  route.url = sanitizeHttpUrl(params.get('url') || '');
  route.focus = sanitizeId(rawFocus);

  if (route.dest === 'session' && (!route.machine || !route.session)) return undefined;
  return route;
}

function readParamString(parameters: Record<string, Object> | undefined, key: string): string {
  if (!parameters) return '';
  const value = parameters[key];
  return typeof value === 'string' ? value : '';
}

/** Parse a XiaoYi route from Want URI or explicit Want parameters. */
export function parseXiaoYiWant(uri: string, parameters?: Record<string, Object>): XiaoYiRoute | undefined {
  if (conflictingCardUris(uri, parameters)) return undefined;
  // Already handled or rejected by the dedicated FormKit/LiveViewKit Want decoders.
  if (parameters?.['personaCardUri'] !== undefined || parameters?.['personaWidgetDest'] !== undefined) return undefined;
  // Never reinterpret a rejected or conflicting card link as a generic personaDest.
  for (const key of ['uri', 'deep_link']) {
    const alias = readParamString(parameters, key);
    if (isCardUri(alias) && alias !== uri) return undefined;
  }
  const paramUri = readParamString(parameters, 'personaXiaoYiUri');
  for (const candidate of [uri, paramUri]) {
    if (!candidate) continue;
    const parsed = parseXiaoYiUri(candidate);
    if (parsed || isCardUri(candidate)) return parsed;
  }
  const rawDest = readParamString(parameters, 'personaDest');
  if (!rawDest) return undefined;
  const dest = normalizeDestination(rawDest);
  if (!dest) return undefined;

  const rawProfile = readParamString(parameters, 'profile');
  const rawManager = readParamString(parameters, 'manager');
  const rawMachine = readParamString(parameters, 'machine');
  const rawSession = readParamString(parameters, 'session');
  const rawFocus = readParamString(parameters, 'focus');
  if ((rawProfile && !sanitizeId(rawProfile)) ||
    (rawManager && !sanitizeId(rawManager)) ||
    (rawMachine && !sanitizeId(rawMachine)) ||
    (rawSession && !sanitizeId(rawSession)) ||
    (rawFocus && !sanitizeId(rawFocus))) {
    return undefined;
  }

  const route = createXiaoYiRoute(dest);
  route.profile = sanitizeId(rawProfile);
  route.manager = sanitizeId(rawManager);
  route.machine = sanitizeId(rawMachine);
  route.session = sanitizeId(rawSession);
  route.text = sanitizeText(readParamString(parameters, 'text'), MAX_TEXT_LENGTH);
  route.title = sanitizeText(readParamString(parameters, 'title'), MAX_TITLE_LENGTH);
  route.url = sanitizeHttpUrl(readParamString(parameters, 'url'));
  route.focus = sanitizeId(rawFocus);
  if (route.dest === 'session' && (!route.machine || !route.session)) return undefined;
  return route;
}

/** Build a validated `persona://open?...` URI suitable for Intents, A2A artifacts, and AgentUI cards. */
export function buildXiaoYiRouteUri(route: XiaoYiRoute): string {
  const coreParts: string[] = ['dest=' + safeEncodeURIComponent(route.dest)];
  const safeProfile = sanitizeId(route.profile);
  if (safeProfile) coreParts.push('profile=' + safeEncodeURIComponent(safeProfile));
  const safeManager = sanitizeId(route.manager);
  if (safeManager) coreParts.push('manager=' + safeEncodeURIComponent(safeManager));
  const safeMachine = sanitizeId(route.machine);
  if (safeMachine) coreParts.push('machine=' + safeEncodeURIComponent(safeMachine));
  const safeSession = sanitizeId(route.session);
  if (safeSession) coreParts.push('session=' + safeEncodeURIComponent(safeSession));
  const safeFocus = sanitizeId(route.focus);
  if (safeFocus) coreParts.push('focus=' + safeEncodeURIComponent(safeFocus));
  if (route.autoStart) coreParts.push('autoStart=1');

  const base = 'persona://open?' + coreParts.join('&');
  if (base.length > MAX_URI_LENGTH) {
    return 'persona://open?dest=' + safeEncodeURIComponent(route.dest);
  }

  const optionalParts: string[] = [];
  if (route.title) {
    const safeTitle = sanitizeText(route.title, MAX_TITLE_LENGTH);
    if (safeTitle) optionalParts.push('title=' + safeEncodeURIComponent(safeTitle));
  }
  if (route.url) {
    const safeUrl = sanitizeHttpUrl(route.url);
    if (safeUrl) optionalParts.push('url=' + safeEncodeURIComponent(safeUrl));
  }
  if (route.text) {
    const safeText = sanitizeText(route.text, MAX_TEXT_LENGTH);
    if (safeText && !hasControlChars(safeText)) optionalParts.push('text=' + safeEncodeURIComponent(safeText));
  }

  let built = base;
  for (let i = 0; i < optionalParts.length; i++) {
    const candidate = built + '&' + optionalParts[i];
    if (candidate.length <= MAX_URI_LENGTH) {
      built = candidate;
    }
  }
  return built;
}

/** Format incoming shared content into a readable unsent draft without auto-sending. */
export function formatSharedDraftText(title: string, text: string, url: string): string {
  const safeTitle = sanitizeText(title, MAX_TITLE_LENGTH);
  const safeText = sanitizeText(text, MAX_TEXT_LENGTH);
  const safeUrl = sanitizeHttpUrl(url);
  const segments: string[] = [];
  if (safeTitle && safeTitle !== safeText && safeTitle !== safeUrl) segments.push(safeTitle);
  if (safeText) segments.push(safeText);
  if (safeUrl && !safeText.includes(safeUrl)) segments.push(safeUrl);
  return sanitizeText(segments.join('\n'), MAX_TEXT_LENGTH);
}
