/**
 * Pure TypeScript sidebar/drawer conversation status mark classification (Scheme A, aligned with Web).
 * Distinguishes an active foreground reply from finished turns that still have background work or
 * subordinate tasks running, or background-only waiting.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

export type SidebarChatMarkState =
  | 'working'
  | 'background_working'
  | 'background_waiting'
  | 'needs_you'
  | 'unread'
  | '';

export type DirectionBranchRunKind = 'none' | 'foreground' | 'background_working' | 'background_waiting';

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function textField(data: Record<string, Object>, key: string): string {
  const value = data[key];
  return typeof value === 'string' ? value.trim() : '';
}

function boolField(data: Record<string, Object>, key: string): boolean {
  return data[key] === true;
}

function viewReasonKind(data: Record<string, Object>): string {
  const view = asRecord(data['view']);
  const reason = asRecord(view['reason']);
  return textField(reason, 'kind');
}

function viewReasonWaiting(data: Record<string, Object>): boolean {
  const view = asRecord(data['view']);
  const reason = asRecord(view['reason']);
  return boolField(reason, 'waiting');
}

/**
 * Resolves the base conversation state string from raw wire payload and row fallback state,
 * preserving legacy `blocked` -> `needs_you` and `done` -> `unread` mapping.
 */
export function resolveAssistantBaseState(
  data: Record<string, Object> | undefined | null,
  rowState: string = ''
): string {
  const rec = asRecord(data);
  const state = textField(rec, 'state');
  if (state) return state;
  if (rowState === 'blocked') return 'needs_you';
  if (rowState === 'done') return 'unread';
  return rowState;
}

/**
 * Classifies a conversation's sidebar/drawer status mark (Scheme A):
 * - Foreground reply (`working`): active `working`/`running` state with neither `background_working`,
 *   `background_waiting`, nor `view.reason.kind === 'background'`.
 * - Background-only running (`background_working`): `background_working` (not `background_waiting`),
 *   or `view.reason.kind === 'background'` without waiting, or the conversation itself is neither
 *   foreground-working nor `needs_you`/`unread` while a subordinate task (`nodeRunning`) is active.
 * - Background-only waiting (`background_waiting`): `background_waiting` (or `view.reason` background+waiting)
 *   with no active subordinate task (`!nodeRunning`).
 * - Preserves `needs_you` and `unread` with priority over passive background/subordinate marks.
 */
export function classifySidebarChatStatus(
  data: Record<string, Object> | undefined | null,
  rowState: string = '',
  nodeRunning: boolean = false
): SidebarChatMarkState {
  const rec = asRecord(data);
  const base = resolveAssistantBaseState(rec, rowState);
  if (base === 'needs_you') return 'needs_you';
  if (base === 'unread') return 'unread';

  const bgWorking = boolField(rec, 'background_working');
  const bgWaiting = boolField(rec, 'background_waiting');
  const reasonKind = viewReasonKind(rec);
  const reasonBg = reasonKind === 'background';
  const reasonBgWaiting = reasonBg && viewReasonWaiting(rec);
  const isWorking = base === 'working' || base === 'running';

  // Foreground reply: actively working with no background-only markers.
  if (isWorking && !bgWorking && !bgWaiting && !reasonBg) {
    return 'working';
  }

  // Active subordinate tasks elevate non-foreground / background-waiting chats to background_working.
  if (nodeRunning) {
    return 'background_working';
  }

  // Explicit background-only waiting (no active subordinate task).
  if (bgWaiting || reasonBgWaiting) {
    return 'background_waiting';
  }

  // Background-only working without waiting.
  if (bgWorking || (isWorking && reasonBg)) {
    return 'background_working';
  }

  return '';
}

/**
 * Maps a conversation's sidebar status and direction tree `nodeRunning` flag into the
 * branch status indicator kind rendered by `DirectionBranchStatus`.
 */
export function classifyDirectionBranchRunKind(
  data: Record<string, Object> | undefined | null,
  rowState: string = '',
  nodeRunning: boolean = false
): DirectionBranchRunKind {
  const rec = asRecord(data);
  const base = resolveAssistantBaseState(rec, rowState);
  const bgWorking = boolField(rec, 'background_working');
  const bgWaiting = boolField(rec, 'background_waiting');
  const reasonKind = viewReasonKind(rec);
  const reasonBg = reasonKind === 'background';
  const reasonBgWaiting = reasonBg && viewReasonWaiting(rec);
  const isWorking = base === 'working' || base === 'running';

  if (isWorking && !bgWorking && !bgWaiting && !reasonBg) {
    return 'foreground';
  }
  if (nodeRunning) {
    return 'background_working';
  }
  if (bgWaiting || reasonBgWaiting) {
    return 'background_waiting';
  }
  if (bgWorking || (isWorking && reasonBg)) {
    return 'background_working';
  }
  return 'none';
}

/**
 * Resolves the effective branch run kind inside `DirectionBranchStatus`, honoring an explicit
 * `runKind` prop when provided while remaining backwards-compatible with legacy `running` / `node.running`.
 */
export function resolveDirectionBranchRunKind(
  runKind: DirectionBranchRunKind | undefined,
  running: boolean,
  nodeRunning: boolean
): DirectionBranchRunKind {
  if (runKind !== undefined) {
    if (runKind === 'foreground') return 'foreground';
    if (nodeRunning) return 'background_working';
    return runKind;
  }
  if (running) return 'foreground';
  if (nodeRunning) return 'background_working';
  return 'none';
}

/** Localized string key for a sidebar conversation status mark (for labels and accessibility). */
export function sidebarChatStatusLabelKey(state: string): string {
  switch (state) {
    case 'needs_you': return 'phone_todo_section_needs';
    case 'working': return 'phone_todo_section_working';
    case 'background_working': return 'voice_run_held';
    case 'background_waiting': return 'agent_group_background';
    case 'unread': return 'phone_sidebar_unread';
    default: return '';
  }
}

/** Localized string key for `DirectionBranchStatus` accessibility text. */
export function directionBranchRunLabelKey(kind: DirectionBranchRunKind): string {
  switch (kind) {
    case 'foreground': return 'working';
    case 'background_working': return 'voice_run_held';
    case 'background_waiting': return 'agent_group_background';
    default: return '';
  }
}
