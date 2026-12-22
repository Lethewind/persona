import type { WidgetFormName } from './WidgetCards.ts';

export type CardSource = WidgetFormName | 'liveview';
export type CardDestination = 'assistant' | 'agents' | 'session' | 'todos' | 'usage' | 'machines' |
  'recording' | 'dictate' | 'meetings';

export interface CardRoute {
  dest: CardDestination;
  cardRoute: boolean;
  profile: string;
  manager: string;
  machine: string;
  session: string;
  todoId: string;
  meetingId: string;
  autoStart: boolean;
}

const FIELDS: readonly string[] = ['dest', 'profile', 'manager', 'machine', 'session', 'todoId', 'meetingId', 'autoStart'];

function ownsDestination(source: string, dest: string): boolean {
  if (source === 'AgentsPulseWidget') return dest === 'agents' || dest === 'session';
  if (source === 'QuickRecordWidget') return ['recording', 'dictate', 'assistant'].includes(dest);
  if (source === 'TodosInteractiveWidget') return dest === 'todos' || dest === 'meetings';
  if (source === 'UsageComputersWidget') return dest === 'usage' || dest === 'machines';
  if (source === 'PersonaWidgetCard') return ['assistant', 'agents', 'todos', 'usage', 'dictate', 'recording', 'meetings'].includes(dest);
  return source === 'liveview' && ['agents', 'session', 'meetings', 'recording'].includes(dest);
}

// Opaque routing identifiers, never arbitrary URLs, free text, credentials or nested encodings.
export function validCardId(value: Object | undefined, field: string = ''): boolean {
  if (value === undefined || value === '') return true;
  if (typeof value !== 'string' || value.length > 256) return false;
  if (field === 'meetingId' && /^\d+\/\d+@\d{1,16}$/.test(value)) return true;
  return /^[a-zA-Z0-9_~.-][a-zA-Z0-9_~.:/-]*$/.test(value) &&
    !/^(?:javascript|data|file|https?|persona):/i.test(value) && !value.includes('//') && !value.split('/').some((part: string): boolean => part === '.' || part === '..') &&
    !/(?:^|[/:])(?:sk-|gh[pousr]_|github_pat_|eyJ[A-Za-z0-9_-]+\.)|(?:token|secret|password|cookie|api[_-]?key|authorization):/i.test(value);
}

function validatedRoute(source: string, fields: Record<string, string>): CardRoute | undefined {
  const dest = fields['dest'];
  if (!ownsDestination(source, dest)) return undefined;
  for (const key of Object.keys(fields)) {
    if (!FIELDS.includes(key) || !validCardId(fields[key], key)) return undefined;
  }
  const profile = fields['profile'] || '';
  const manager = fields['manager'] || '';
  const machine = fields['machine'] || '';
  const session = fields['session'] || '';
  const meetingId = fields['meetingId'] || '';
  const todoId = fields['todoId'] || '';
  if (!profile && (manager || machine || session || meetingId || todoId)) return undefined;
  if (dest === 'session' && (!machine || !session)) return undefined;
  if (dest !== 'session' && (machine || session)) return undefined;
  if ((dest !== 'meetings' && meetingId) || (dest !== 'todos' && todoId)) return undefined;
  if (fields['autoStart'] && (fields['autoStart'] !== '1' || source !== 'QuickRecordWidget' || dest !== 'recording')) return undefined;
  // Accept legacy Quick Record links for navigation only. Capture is a separate native action.
  return { dest: dest as CardDestination, cardRoute: true, profile: profile, manager: manager, machine: machine,
    session: session, meetingId: meetingId, todoId: todoId, autoStart: false };
}

/** Only the small, typed routing vocabulary crosses the process boundary. */
export function buildCardUri(source: CardSource, params: Record<string, Object>): string {
  const fields: Record<string, string> = {};
  const query: string[] = [];
  for (const key of FIELDS) {
    const value = params[key];
    if (value === undefined || value === '') continue;
    if (typeof value !== 'string' || !validCardId(value, key)) return '';
    fields[key] = value;
    query.push(key + '=' + encodeURIComponent(value));
  }
  if (!validatedRoute(source, fields)) return '';
  const path = source === 'liveview' ? 'liveview' : 'widget/' + source;
  return 'persona://open/' + path + '?' + query.join('&');
}

export function isCardUri(uri: string): boolean {
  return /^persona:\/\/open\/+(widget|liveview)/i.test(uri.trim());
}

/** All decoders must agree before any one of them can consume a reserved card path. */
export function conflictingCardUris(uri: string, params?: Record<string, Object>): boolean {
  let first = uri;
  let card = isCardUri(uri) || params?.['personaCardUri'] !== undefined;
  let conflict = false;
  for (const key of ['uri', 'deep_link', 'personaCardUri', 'personaXiaoYiUri']) {
    const alias = params?.[key];
    if (alias === undefined) continue;
    if (typeof alias !== 'string' || !alias) {
      conflict = true;
      continue;
    }
    if (isCardUri(alias)) card = true;
    if (!first) first = alias;
    else if (first !== alias) conflict = true;
  }
  return card && conflict;
}

export function parseCardUri(uri: string, channel: 'widget' | 'liveview'): CardRoute | undefined {
  if (typeof uri !== 'string' || uri.length > 4096 || /[\s#\\]/.test(uri)) return undefined;
  const match = /^persona:\/\/open\/(liveview|widget\/([A-Za-z]+))\?([^?]+)$/.exec(uri);
  if (!match || (channel === 'liveview') !== (match[1] === 'liveview') || match[2] === 'liveview') return undefined;
  const fields: Record<string, string> = {};
  for (const pair of match[3].split('&')) {
    const parts = pair.split('=');
    const key = parts[0];
    if (parts.length !== 2 || !parts[1] || !FIELDS.includes(key) || fields[key] !== undefined) return undefined;
    try {
      fields[key] = decodeURIComponent(parts[1]);
    } catch (_) {
      return undefined;
    }
  }
  return validatedRoute(match[2] || 'liveview', fields);
}

/** FormKit forwards parameters, not Want.uri, on both cold and warm launches. */
export function widgetRouteParams(source: WidgetFormName, dest: string, profile: string, manager: string,
  itemId: string = '', machine: string = '', session: string = '', autoStart: boolean = false): Record<string, Object> {
  const fields: Record<string, Object> = {};
  fields['dest'] = dest;
  fields['profile'] = profile;
  fields['manager'] = manager;
  fields['machine'] = machine;
  fields['session'] = session;
  if (itemId && dest === 'todos') fields['todoId'] = itemId;
  if (itemId && dest === 'meetings' && validCardId(itemId, 'meetingId')) fields['meetingId'] = itemId;
  const params: Record<string, Object> = {};
  params['personaCardUri'] = buildCardUri(source, fields);
  if (autoStart && source === 'QuickRecordWidget' && dest === 'recording') params['personaWidgetAction'] = 'quick_record';
  return params;
}
