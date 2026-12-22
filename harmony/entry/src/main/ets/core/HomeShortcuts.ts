/**
 * Pure-TS home launcher shortcuts & multi-card widget deep-link routing engine.
 * Covers static quick actions, dynamic recent-chat shortcut metadata projection,
 * public `shortcutManager.setShortcutVisibleForSelf` visibility planning, and
 * Want routing for `EntryAbility.receiveWant()`.
 */

import { conflictingCardUris, parseCardUri, validCardId } from './CardRoutes.ts';
import { parseShortcutWant, resolveShortcutRoute } from './NativeShortcuts.ts';

export const SHORTCUT_ACTION_OPEN_CHAT: string = 'persona.shortcut.OPEN_CHAT';
export const SHORTCUT_ACTION_QUICK_RECORD: string = 'persona.shortcut.QUICK_RECORD';
export const SHORTCUT_ACTION_OPEN_TODOS: string = 'persona.shortcut.OPEN_TODOS';
export const SHORTCUT_ACTION_NEW_CHAT: string = 'persona.shortcut.NEW_CHAT';
export const SHORTCUT_ACTION_NEEDS_YOU: string = 'persona.shortcut.NEEDS_YOU';
export const SHORTCUT_ACTION_OPEN_MACHINES: string = 'persona.shortcut.OPEN_MACHINES';
export const SHORTCUT_ACTION_OPEN_USAGE: string = 'persona.shortcut.OPEN_USAGE';

export const RECENT_CHAT_SHORTCUT_IDS: readonly string[] = ['recent_chat_1', 'recent_chat_2'];
export const MAX_RECENT_CHAT_SHORTCUTS: number = 2;

export type HomeShortcutRouteDest =
  | 'assistant'
  | 'new_chat'
  | 'agents'
  | 'session'
  | 'todos'
  | 'usage'
  | 'machines'
  | 'recording'
  | 'dictate'
  | 'search'
  | 'meetings';

export interface HomeShortcutRoute {
  dest: HomeShortcutRouteDest;
  profile: string;
  manager: string;
  machine: string;
  session: string;
  todoId: string;
  meetingId: string;
  autoStart: boolean;
  source: 'shortcut' | 'widget';
}

export interface RecentChatShortcutItem {
  slot: number;
  shortcutId: string;
  profile: string;
  manager: string;
  machine: string;
  session: string;
  title: string;
  kind: 'conversation' | 'session';
  updatedAtMs: number;
}

export interface RecentChatCandidate {
  profile: string;
  manager: string;
  machine: string;
  session: string;
  title: string;
  kind: 'conversation' | 'session';
  updatedAtMs: number;
  archived?: boolean;
}

export interface ShortcutVisibilityItem {
  shortcutId: string;
  visible: boolean;
}

const SENSITIVE_SHORTCUT_PATTERNS: readonly RegExp[] = [
  /\bBearer\s+[A-Za-z0-9._\-]{8,}/i,
  /\bsk-[A-Za-z0-9_\-]{8,}/i,
  /\b(?:ghp|gho|github_pat)_[A-Za-z0-9_]{8,}/i,
  /["']?(?:token|password|pwd|passcode|secret|apikey|api_key|access_token|refresh_token|client_secret|cookie)["']?\s*[:=]\s*\S+/i,
  /https?:\/\/[^/\s:@]+:[^/\s@]+@/i,
  /-----BEGIN [A-Z ]*PRIVATE KEY-----/i
];

function hasControlChars(value: string): boolean {
  return /[\u0000-\u001f\u007f]/.test(value);
}

function hasSensitiveData(value: string): boolean {
  for (let i = 0; i < SENSITIVE_SHORTCUT_PATTERNS.length; i++) {
    if (SENSITIVE_SHORTCUT_PATTERNS[i].test(value)) return true;
  }
  return false;
}

function sanitizeId(raw: Object | string | undefined): string {
  if (typeof raw !== 'string') return '';
  if (hasControlChars(raw)) return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 256 || hasSensitiveData(trimmed)) return '';
  return trimmed;
}

function sanitizeTitle(raw: Object | string | undefined, maxLen: number = 48): string {
  if (typeof raw !== 'string') return '';
  let out = '';
  for (let i = 0; i < raw.length; i++) {
    const code = raw.charCodeAt(i);
    out += code < 0x20 || code === 0x7f ? ' ' : raw.charAt(i);
  }
  const clean = out.replace(/\s+/g, ' ').trim();
  if (!clean || hasSensitiveData(clean)) return '';
  if (clean.length <= maxLen) return clean;
  return clean.slice(0, maxLen - 1).trimEnd() + '…';
}

function makeRoute(dest: HomeShortcutRouteDest, source: 'shortcut' | 'widget'): HomeShortcutRoute {
  return {
    dest: dest,
    profile: '',
    manager: '',
    machine: '',
    session: '',
    todoId: '',
    meetingId: '',
    autoStart: false,
    source: source
  };
}

/**
 * Projects active conversations & sessions into up to 2 privacy-safe recent-chat launcher slots.
 * Returns empty in demo mode or when disconnected/no active profile so zero private titles leak.
 */
export function projectRecentChatShortcuts(
  candidates: readonly RecentChatCandidate[],
  connected: boolean,
  demoMode: boolean
): RecentChatShortcutItem[] {
  if (!connected || demoMode) return [];
  const dedup = new Map<string, RecentChatCandidate>();
  for (let i = 0; i < candidates.length; i++) {
    const c = candidates[i];
    if (c.archived) continue;
    const machine = sanitizeId(c.machine);
    const session = sanitizeId(c.session);
    const profile = sanitizeId(c.profile);
    if (!machine || !session || !profile) continue;
    const key = `${profile}:${machine}:${session}`;
    const existing = dedup.get(key);
    if (!existing || c.updatedAtMs > existing.updatedAtMs) {
      dedup.set(key, c);
    }
  }

  const ordered = Array.from(dedup.values()).sort((a: RecentChatCandidate, b: RecentChatCandidate) => {
    const diff = (Number.isFinite(b.updatedAtMs) ? b.updatedAtMs : 0) -
      (Number.isFinite(a.updatedAtMs) ? a.updatedAtMs : 0);
    if (diff !== 0) return diff;
    return a.session.localeCompare(b.session);
  });

  const result: RecentChatShortcutItem[] = [];
  for (let slot = 0; slot < Math.min(MAX_RECENT_CHAT_SHORTCUTS, ordered.length); slot++) {
    const item = ordered[slot];
    result.push({
      slot: slot,
      shortcutId: RECENT_CHAT_SHORTCUT_IDS[slot],
      profile: sanitizeId(item.profile),
      manager: sanitizeId(item.manager),
      machine: sanitizeId(item.machine),
      session: sanitizeId(item.session),
      title: sanitizeTitle(item.title, 48),
      kind: item.kind === 'conversation' ? 'conversation' : 'session',
      updatedAtMs: Number.isFinite(item.updatedAtMs) && item.updatedAtMs > 0 ? Math.floor(item.updatedAtMs) : 0
    });
  }
  return result;
}

export function serializeRecentChatShortcuts(items: readonly RecentChatShortcutItem[]): string {
  return JSON.stringify(items.slice(0, MAX_RECENT_CHAT_SHORTCUTS));
}

export function parseRecentChatShortcuts(raw: string | undefined | null): RecentChatShortcutItem[] {
  if (typeof raw !== 'string' || !raw.trim()) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const arr = parsed as Object[];
    const out: RecentChatShortcutItem[] = [];
    for (let i = 0; i < arr.length && out.length < MAX_RECENT_CHAT_SHORTCUTS; i++) {
      const entry = arr[i];
      if (!entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
      const rec = entry as Record<string, Object>;
      const slotRaw = typeof rec['slot'] === 'number' ? Math.trunc(rec['slot']) : i;
      if (slotRaw < 0 || slotRaw >= MAX_RECENT_CHAT_SHORTCUTS) continue;
      const profile = sanitizeId(rec['profile']);
      const machine = sanitizeId(rec['machine']);
      const session = sanitizeId(rec['session']);
      if (!profile || !machine || !session) continue;
      out.push({
        slot: slotRaw,
        shortcutId: RECENT_CHAT_SHORTCUT_IDS[slotRaw],
        profile: profile,
        manager: sanitizeId(rec['manager']),
        machine: machine,
        session: session,
        title: sanitizeTitle(rec['title'], 48),
        kind: rec['kind'] === 'conversation' ? 'conversation' : 'session',
        updatedAtMs: typeof rec['updatedAtMs'] === 'number' && Number.isFinite(rec['updatedAtMs'])
          ? Math.max(0, Math.floor(rec['updatedAtMs']))
          : 0
      });
    }
    return out;
  } catch (_) {
    return [];
  }
}

export const MAX_LAUNCHER_VISIBLE_SHORTCUTS: number = 4;

/**
 * Computes which shortcuts should be visible via public `shortcutManager.setShortcutVisibleForSelf(id, visible)`.
 * Strictly respects HarmonyOS Launcher's 4-shortcut display cap so dynamic recent chats and
 * `pending_approvals` are NEVER clipped past slot 4:
 * - Slots 1-2 (always visible): `ask_persona`, `voice_recording`
 * - Slots 3-4 (dynamic priority):
 *   1. If `pendingCount > 0` (connected, non-demo): `pending_approvals` + (`recent_chat_1` or `open_todos`)
 *   2. Else if `recentChatsCount >= 2` (connected, non-demo): `recent_chat_1` + `recent_chat_2`
 *   3. Else if `recentChatsCount === 1` (connected, non-demo): `recent_chat_1` + `open_todos`
 *   4. Otherwise (offline / demo / no recents): `open_todos` + `new_chat`
 */
export function computeShortcutVisibilityPlan(
  pendingCount: number,
  recentChatsCount: number,
  connected: boolean,
  demoMode: boolean
): ShortcutVisibilityItem[] {
  const allowDynamic = connected && !demoMode;
  const showPending = allowDynamic && Number.isFinite(pendingCount) && pendingCount > 0;
  const recents = allowDynamic && Number.isFinite(recentChatsCount) ? Math.max(0, Math.floor(recentChatsCount)) : 0;

  let showRecent1 = false;
  let showRecent2 = false;
  let showTodos = false;
  let showNewChat = false;

  if (showPending) {
    showRecent1 = recents >= 1;
    showTodos = !showRecent1;
  } else if (recents >= 2) {
    showRecent1 = true;
    showRecent2 = true;
  } else if (recents === 1) {
    showRecent1 = true;
    showTodos = true;
  } else {
    showTodos = true;
    showNewChat = true;
  }

  return [
    { shortcutId: 'ask_persona', visible: true },
    { shortcutId: 'voice_recording', visible: true },
    { shortcutId: 'pending_approvals', visible: showPending },
    { shortcutId: 'recent_chat_1', visible: showRecent1 },
    { shortcutId: 'recent_chat_2', visible: showRecent2 },
    { shortcutId: 'open_todos', visible: showTodos },
    { shortcutId: 'new_chat', visible: showNewChat },
    { shortcutId: 'quick_search', visible: false }
  ];
}

/**
 * Parses incoming launcher shortcut Wants (`want.action`, `personaShortcutAction`, `personaShortcut`)
 * and FormKit widget router Wants (`personaWidgetDest`, `personaTodoId`, `machine`, `session`)
 * into a unified validated `HomeShortcutRoute`.
 */
export function parseHomeLaunchWant(
  wantAction: string | undefined,
  parameters: Record<string, Object> | undefined,
  recentChats: readonly RecentChatShortcutItem[] = [],
  verifyQuickRecord?: () => boolean,
  wantUri: string = ''
): HomeShortcutRoute | undefined {
  const params = parameters || {};
  if (conflictingCardUris(wantUri, params)) return undefined;

  const cardUri = params['personaCardUri'] ?? params['uri'] ?? params['deep_link'];
  if (params['personaCardUri'] !== undefined || (typeof cardUri === 'string' && cardUri.startsWith('persona://open/widget'))) {
    if (typeof cardUri !== 'string' || params['personaWidgetDest'] !== undefined || params['personaShortcutAction'] !== undefined ||
      params['personaShortcut'] !== undefined || params['personaDest'] !== undefined ||
      (params['uri'] !== undefined && params['uri'] !== cardUri) || (params['deep_link'] !== undefined && params['deep_link'] !== cardUri)) return undefined;
    const parsed = parseCardUri(cardUri, 'widget');
    if (!parsed) return undefined;
    for (const key of ['profile', 'manager', 'meetingId', 'todoId', 'machine', 'session', 'autoStart', 'dest', 'personaTodoId']) {
      if (params[key] !== undefined) return undefined;
    }
    // The separate FormKit action is never derived from a public URI. EntryAbility verifies the caller.
    const autoStart = parsed.dest === 'recording' && cardUri.startsWith('persona://open/widget/QuickRecordWidget?') &&
      params['personaWidgetAction'] === 'quick_record' &&
      params['personaCardUri'] === cardUri && params['uri'] === undefined && params['deep_link'] === undefined &&
      params['personaXiaoYiUri'] === undefined && !wantAction?.startsWith('persona.shortcut.') && verifyQuickRecord?.() === true;
    return { dest: parsed.dest, profile: parsed.profile, manager: parsed.manager, machine: parsed.machine,
      session: parsed.session, todoId: parsed.todoId, meetingId: parsed.meetingId, autoStart: autoStart, source: 'widget' };
  }
  if (params['personaWidgetDest'] !== undefined && (cardUri !== undefined || params['personaShortcut'] !== undefined ||
    params['personaShortcutAction'] !== undefined || wantAction?.startsWith('persona.shortcut.'))) return undefined;

  // 1. Legacy Wave 17 `personaShortcut` parameter
  const legacyId = parseShortcutWant(params);
  if (legacyId) {
    const resolved = resolveShortcutRoute(legacyId);
    const route = makeRoute(resolved.dest, 'shortcut');
    route.autoStart = resolved.autoStart;
    return route;
  }

  // 2. Action-based home launcher shortcuts (`persona.shortcut.*`)
  const rawAction = sanitizeId(params['personaShortcutAction']) || sanitizeId(wantAction);
  if (rawAction) {
    if (rawAction === SHORTCUT_ACTION_NEW_CHAT) {
      return makeRoute('new_chat', 'shortcut');
    }
    if (rawAction === SHORTCUT_ACTION_QUICK_RECORD) {
      const route = makeRoute('recording', 'shortcut');
      route.autoStart = cardUri === undefined && params['personaXiaoYiUri'] === undefined &&
        wantAction === SHORTCUT_ACTION_QUICK_RECORD && verifyQuickRecord?.() === true;
      return route;
    }
    if (rawAction === SHORTCUT_ACTION_OPEN_TODOS) {
      const route = makeRoute('todos', 'shortcut');
      route.todoId = sanitizeId(params['personaTodoId'] || params['todoId']);
      return route;
    }
    if (rawAction === SHORTCUT_ACTION_NEEDS_YOU) {
      return makeRoute('agents', 'shortcut');
    }
    if (rawAction === SHORTCUT_ACTION_OPEN_MACHINES) {
      return makeRoute('machines', 'shortcut');
    }
    if (rawAction === SHORTCUT_ACTION_OPEN_USAGE) {
      return makeRoute('usage', 'shortcut');
    }
    if (rawAction === SHORTCUT_ACTION_OPEN_CHAT) {
      const explicitMachine = sanitizeId(params['machine']);
      const explicitSession = sanitizeId(params['session']);
      if (explicitMachine && explicitSession) {
        const route = makeRoute('session', 'shortcut');
        route.profile = sanitizeId(params['profile']);
        route.manager = sanitizeId(params['manager']);
        route.machine = explicitMachine;
        route.session = explicitSession;
        return route;
      }
      const slotRaw = params['personaRecentSlot'];
      const slotIndex = typeof slotRaw === 'number'
        ? Math.trunc(slotRaw)
        : typeof slotRaw === 'string' && /^\d+$/.test(slotRaw.trim())
          ? Number.parseInt(slotRaw.trim(), 10)
          : 0;
      const matched = recentChats.find((c: RecentChatShortcutItem) => c.slot === slotIndex) || recentChats[0];
      if (matched) {
        const route = makeRoute('session', 'shortcut');
        route.profile = matched.profile;
        route.manager = matched.manager;
        route.machine = matched.machine;
        route.session = matched.session;
        return route;
      }
      return makeRoute('assistant', 'shortcut');
    }
  }

  // 3. Multi-card FormKit widget `router` Want (`personaWidgetDest`)
  const widgetDest = sanitizeId(params['personaWidgetDest']);
  if (widgetDest) {
    if (widgetDest !== params['personaWidgetDest']) return undefined;
    const profile = params['profile'];
    if ((typeof profile !== 'string' || !profile.trim()) && (params['manager'] || params['machine'] ||
      params['session'] || params['meetingId'] || params['todoId'] || params['personaTodoId'])) return undefined;
    for (const key of ['profile', 'manager', 'machine', 'session', 'meetingId', 'todoId', 'personaTodoId']) {
      if (!validCardId(params[key], key)) return widgetDest === 'meetings' ? makeRoute('meetings', 'widget') : undefined;
    }
    if (
      widgetDest === 'assistant' ||
      widgetDest === 'new_chat' ||
      widgetDest === 'agents' ||
      widgetDest === 'todos' ||
      widgetDest === 'usage' ||
      widgetDest === 'machines' ||
      widgetDest === 'recording' ||
      widgetDest === 'dictate' ||
      widgetDest === 'search' ||
      widgetDest === 'meetings'
    ) {
      const route = makeRoute(widgetDest, 'widget');
      if (widgetDest === 'todos') route.todoId = sanitizeId(params['personaTodoId'] || params['todoId']);
      route.profile = sanitizeId(params['profile']);
      route.manager = sanitizeId(params['manager']);
      route.meetingId = widgetDest === 'meetings' ? sanitizeId(params['meetingId']) : '';
      if (widgetDest === 'meetings' && !route.meetingId) {
        route.profile = '';
        route.manager = '';
      }
      return route;
    }
    if (widgetDest === 'session') {
      const machine = sanitizeId(params['machine']);
      const session = sanitizeId(params['session']);
      if (machine && session) {
        const route = makeRoute('session', 'widget');
        route.profile = sanitizeId(params['profile']);
        route.manager = sanitizeId(params['manager']);
        route.machine = machine;
        route.session = session;
        return route;
      }
      return makeRoute('agents', 'widget');
    }
  }

  return undefined;
}

/**
 * Serializes a `HomeShortcutRoute` to the JSON payload expected by `ClientModel.openXiaoYiRoute()`
 * and `Index.consumeXiaoYiRoute()`.
 */
export function encodeHomeShortcutRoute(route: HomeShortcutRoute): string {
  const payload: Record<string, Object> = {};
  payload['dest'] = route.dest;
  if (route.source === 'widget') payload['cardRoute'] = true;
  if (route.profile) payload['profile'] = route.profile;
  if (route.manager) payload['manager'] = route.manager;
  if (route.machine) payload['machine'] = route.machine;
  if (route.session) payload['session'] = route.session;
  if (route.todoId) payload['todoId'] = route.todoId;
  if (route.meetingId) payload['meetingId'] = route.meetingId;
  if (route.autoStart) payload['autoStart'] = true;
  return JSON.stringify(payload);
}
