/**
 * Pure TypeScript Agent identity and metadata resolution for HarmonyOS chat handoff cards
 * and Progress tray rows, aligned with Web `ProgressAgentMeta.tsx` and `HandoffGroup.tsx` (#51695).
 *
 * Zero ArkUI imports; strict ArkTS compatible and Node host-testable.
 */
import { knownEngineOrEmpty, otherEngineName } from './AssistantModelSwitchLogic.ts';
import type { DispatchBinding, DispatchLink } from './AssistantDispatch.ts';
import { collaborationRoleLabel, findCollaborationRole } from './CollaborationRoles.ts';
import type { CollaborationRoleCatalog } from './CollaborationRoles.ts';
import {
  DRIVER_FAMILY_AGY,
  DRIVER_FAMILY_CLAUDE,
  DRIVER_FAMILY_CODEX,
  DRIVER_FAMILY_TRAEX,
  driverLetterMark,
  extractDriverDescriptor,
  resolveDriver
} from './DriverDescriptor.ts';

export type ProgressAvatarStatus = 'working' | 'starting' | 'needs_you' | 'done' | 'error' | 'offline' | 'idle';

export interface ProgressActivityTimeStrings {
  readonly activeNow: string;
  readonly lastActiveTemplate: string;
  readonly notActive: string;
  readonly justNow: string;
  readonly minuteSuffix: string;
  readonly hourSuffix: string;
  readonly daySuffix: string;
}

export const DEFAULT_PROGRESS_ACTIVITY_TIME_STRINGS: ProgressActivityTimeStrings = {
  activeNow: 'last active just now',
  lastActiveTemplate: 'last active {when}',
  notActive: 'no activity yet',
  justNow: 'Just now',
  minuteSuffix: 'm ago',
  hourSuffix: 'h ago',
  daySuffix: 'd ago'
};

export interface ProgressMachineInfo {
  readonly id: string;
  readonly title: string;
  readonly online?: boolean;
}

export interface ProgressAgentMetaInput {
  readonly session?: Record<string, Object>;
  readonly sessionMachineId?: string;
  readonly sessionState?: string;
  readonly link?: DispatchLink;
  readonly binding?: DispatchBinding;
  readonly plannedMachineId?: string;
  readonly rolesEnabled: boolean;
  readonly catalog?: CollaborationRoleCatalog | null;
  readonly machineLookup?: (id: string) => ProgressMachineInfo | undefined;
  readonly fallbackAt?: string;
  readonly hasAgent: boolean;
  readonly nowMs: number;
  readonly compactTime?: boolean;
  readonly statusHint?: string;
  readonly timeStrings: ProgressActivityTimeStrings;
}

export interface ProgressAgentMeta {
  readonly showAvatar: boolean;
  readonly hasLiveSession: boolean;
  readonly brandKey: string;
  readonly brandGlyph: string;
  readonly hasBrandIcon: boolean;
  readonly engineName: string;
  readonly roleChip: string;
  readonly bindingChip: string;
  readonly accessibleAgentName: string;
  readonly machineId: string;
  readonly deviceName: string;
  readonly deviceOffline: boolean;
  readonly timeText: string;
  readonly avatarStatus: ProgressAvatarStatus;
}

const KNOWN_BRAND_ICON_KEYS: readonly string[] = [
  DRIVER_FAMILY_CLAUDE,
  DRIVER_FAMILY_CODEX,
  DRIVER_FAMILY_AGY,
  DRIVER_FAMILY_TRAEX,
  'gemini',
  'opencode'
];

const ACTIVE_NOW_THRESHOLD_MS: number = 45_000;
const MINUTE_MS: number = 60_000;
const HOUR_MS: number = 3_600_000;
const DAY_MS: number = 24 * HOUR_MS;

function asRecord(value: Object | undefined): Record<string, Object> | undefined {
  return value !== null && value !== undefined && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, Object>
    : undefined;
}

function field(row: Record<string, Object> | undefined, key: string): string {
  const value = row?.[key];
  return typeof value === 'string' ? value.trim() : '';
}

function reportedAgent(value: string): string {
  return value.toLowerCase() === 'unknown' ? '' : value;
}

export function hasKnownAgentBrandIcon(brandKey: string): boolean {
  return KNOWN_BRAND_ICON_KEYS.includes(brandKey);
}

/**
 * Formats a compact relative duration ("3m ago", "2h ago", "1d ago") matching HarmonyOS's existing
 * `agent_time_*` localization resources.
 */
export function formatCompactRelativeAge(timestampIso: string, nowMs: number, strings: ProgressActivityTimeStrings): string {
  const ts = Date.parse(timestampIso);
  if (!Number.isFinite(ts)) return '';
  const elapsed = Math.max(0, nowMs - ts);
  if (elapsed < MINUTE_MS) return strings.justNow;
  if (elapsed < HOUR_MS) return String(Math.floor(elapsed / MINUTE_MS)) + strings.minuteSuffix;
  if (elapsed < DAY_MS) return String(Math.floor(elapsed / HOUR_MS)) + strings.hourSuffix;
  return String(Math.floor(elapsed / DAY_MS)) + strings.daySuffix;
}

/**
 * Formats an Agent's relative activity copy, aligned with Web `progressLastActive` / `lastActive`:
 * - `compact === true`: compact duration only ("3m ago", "Just now") for narrow phone layouts
 * - `compact === false`: "last active just now" (<45s) or "last active {when}"
 */
export function formatProgressLastActive(
  session: Record<string, Object> | undefined,
  fallbackAt: string,
  nowMs: number,
  compact: boolean,
  strings: ProgressActivityTimeStrings
): string {
  const at = field(session, 'activity_at') || field(session, 'updated_at') || fallbackAt.trim();
  if (!at) return '';
  const ts = Date.parse(at);
  if (!Number.isFinite(ts)) return '';
  if (compact) {
    return formatCompactRelativeAge(at, nowMs, strings);
  }
  const elapsed = Math.max(0, nowMs - ts);
  if (elapsed < ACTIVE_NOW_THRESHOLD_MS) return strings.activeNow;
  const age = formatCompactRelativeAge(at, nowMs, strings);
  return age ? strings.lastActiveTemplate.replace('{when}', age) : '';
}

/**
 * Selects the primary linked Agent record from a to-do's `agents` array (active non-errored link first,
 * then any non-errored link, then the first record).
 */
export function selectPrimaryTodoAgent(todo: Record<string, Object> | undefined): Record<string, Object> | undefined {
  const rawAgents = todo?.['agents'];
  if (!Array.isArray(rawAgents) || rawAgents.length === 0) return undefined;
  let nonErrored: Record<string, Object> | undefined;
  let first: Record<string, Object> | undefined;
  for (const raw of rawAgents as Object[]) {
    const rec = asRecord(raw);
    if (!rec) continue;
    if (!first) first = rec;
    const released = field(rec, 'released_at') || field(rec, 'dismissed_at');
    const startError = field(rec, 'start_error');
    if (!released && !startError) return rec;
    if (!startError && !nonErrored) nonErrored = rec;
  }
  return nonErrored || first;
}

/** Picks the first valid ISO timestamp from a candidate list for fallback last-active display. */
export function firstValidIsoTimestamp(candidates: readonly (string | undefined)[]): string {
  for (const raw of candidates) {
    const trimmed = typeof raw === 'string' ? raw.trim() : '';
    if (trimmed && Number.isFinite(Date.parse(trimmed))) return trimmed;
  }
  return '';
}

/** Maps a HarmonyOS task/session status string onto the HandoffCard avatar corner badge status. */
export function resolveProgressAvatarStatus(
  statusHint: string,
  sessionState: string,
  hasLiveSession: boolean
): ProgressAvatarStatus {
  const hint = statusHint.trim().toLowerCase();
  const live = sessionState.trim().toLowerCase();
  if (hint === 'failed' || hint === 'error' || hint === 'interrupted') return 'error';
  if (hint === 'needs_you' || hint === 'usage_limit') return 'needs_you';
  if (hint === 'done' || hint === 'accepted') return 'done';
  if (hint === 'starting' || hint === 'waiting_prerequisites') return 'starting';
  if (hint === 'working' || hint === 'waiting' || hint === 'unread') return 'working';
  if (live === 'needs_you') return 'needs_you';
  if (live === 'error' || live === 'failed') return 'error';
  if (live === 'done') return 'done';
  if (live === 'working' || live === 'waiting' || live === 'unread') return 'working';
  if (live === 'offline') return 'offline';
  if (!hasLiveSession && (hint === 'not_started' || !hint)) return 'starting';
  return 'idle';
}

/**
 * Whether a bottom Progress tray row should render the 28vp Agent avatar + compact metadata strip.
 * Non-agent rows (mail/message, plan, question), non-progress buckets (needs, verify, done, parked, review),
 * and failed/cancelled/done statuses keep their lightweight status marks unchanged.
 */
export function trayRowUsesHandoffStyle(
  bucket: string,
  kind: string,
  status: string,
  showAvatar: boolean
): boolean {
  if (bucket !== 'progress') return false;
  if (kind !== 'todo' && kind !== 'agent') return false;
  const st = status.trim().toLowerCase();
  if (st === 'done' || st === 'accepted' || st === 'cancelled' || st === 'failed' || st === 'error') return false;
  return showAvatar;
}

/** Resolves execution machine ID from a live session (preferring `host` / execution target, falling back to `machine_id`). */
function resolveSessionMachineId(session: Record<string, Object> | undefined, explicitMachineId: string): string {
  const host = field(session, 'host');
  if (host) return host;
  const sessionMid = field(session, 'machine_id');
  if (sessionMid) return sessionMid;
  return explicitMachineId.trim();
}

/**
 * Unified resolver for HarmonyOS chat handoff cards and Progress tray rows.
 * Aligns brand mark, engine/role chip, machine name + offline indicator, and last-active copy with Web #51695.
 */
export function resolveProgressAgentMeta(input: ProgressAgentMetaInput): ProgressAgentMeta {
  const session = input.session;
  const binding = input.binding;
  const link = input.link;
  const sourceKind = field(session, 'source_kind');
  const liveAgentRaw = ['codex_app_server', 'codex_history'].includes(sourceKind)
    ? 'codex'
    : reportedAgent(field(session, 'agent'));
  const liveLabel = field(session, 'agent_label');
  const liveLauncher = field(session, 'launcher');
  const linkedAgent = reportedAgent(link?.agent ?? '');
  const launchAgent = reportedAgent(binding?.agent ?? '');
  const launchLauncher = binding?.launcher ?? '';
  const launcher = liveAgentRaw ? (liveLauncher || launchLauncher) : (launchLauncher || liveLauncher);
  const launcherKind = knownEngineOrEmpty(launcher);

  const hasLiveSession = Boolean(session && Object.keys(session).length > 0);
  const recordedEngine = liveAgentRaw || linkedAgent || launchAgent || launcherKind;

  const catalogRole = input.rolesEnabled && binding?.preset
    ? findCollaborationRole(binding.preset, input.catalog ?? null)
    : undefined;
  const roleEngine = recordedEngine || reportedAgent(catalogRole?.resolvedProviderId ?? '') || knownEngineOrEmpty(catalogRole?.launcher ?? '');
  const effectiveEngine = input.rolesEnabled ? (roleEngine || recordedEngine) : recordedEngine;

  const sessionDriver = extractDriverDescriptor(session);
  const resolvedDriver = resolveDriver({
    agent: effectiveEngine,
    launcher,
    agentLabel: liveLabel,
    sourceKind,
    driver: sessionDriver
  });

  const displayLabel = knownEngineOrEmpty(liveAgentRaw, false, sessionDriver) ? '' : liveLabel;
  const engineSource = effectiveEngine.toLowerCase() === 'paseo' ? launcher : effectiveEngine;
  const engineName = displayLabel || (engineSource ? otherEngineName(engineSource, sessionDriver) : '');

  const rawRoleLabel = input.rolesEnabled && binding?.preset
    ? collaborationRoleLabel(binding.preset, binding.presetDisplayName, input.catalog ?? null)
    : '';
  const roleChip = rawRoleLabel ? (rawRoleLabel.startsWith('@') ? rawRoleLabel : '@' + rawRoleLabel) : '';

  const brandKey = resolvedDriver.iconKey;
  const hasBrandIcon = hasKnownAgentBrandIcon(brandKey);
  const brandGlyph = resolvedDriver.brandGlyph || driverLetterMark(engineName || resolvedDriver.displayName || resolvedDriver.id);

  // Matching Web HandoffCard & ProgressAgentMeta: when a known brand avatar is shown alongside a role,
  // shrink the visible chip to `@role` and preserve the execution engine name for accessibility.
  const bindingChip = hasBrandIcon && roleChip
    ? roleChip
    : [roleChip, engineName].filter((part: string): boolean => !!part).join(' · ');
  const accessibleAgentName = hasBrandIcon && roleChip && engineName ? engineName : '';

  const rawPlannedMachine = (input.plannedMachineId ?? '').trim();
  const plannedMachine = rawPlannedMachine && rawPlannedMachine !== 'auto' ? rawPlannedMachine : '';
  const machineId = resolveSessionMachineId(session, input.sessionMachineId ?? '') || link?.machineId || plannedMachine;
  const machineInfo = machineId && input.machineLookup ? input.machineLookup(machineId) : undefined;
  const deviceName = machineId ? (machineInfo?.title.trim() || machineId) : '';
  const deviceOffline = machineInfo?.online === false;

  const activeText = formatProgressLastActive(
    session,
    input.fallbackAt ?? '',
    input.nowMs,
    input.compactTime === true,
    input.timeStrings
  );
  const timeText = input.hasAgent ? (activeText || input.timeStrings.notActive) : '';

  const showAvatar = Boolean(
    hasLiveSession || effectiveEngine || launchAgent || launcher || binding?.preset || link?.sessionId
  );
  const avatarStatus = resolveProgressAvatarStatus(
    input.statusHint ?? '',
    input.sessionState ?? field(session, 'state'),
    hasLiveSession
  );

  return {
    showAvatar,
    hasLiveSession,
    brandKey,
    brandGlyph,
    hasBrandIcon,
    engineName,
    roleChip,
    bindingChip,
    accessibleAgentName,
    machineId,
    deviceName,
    deviceOffline,
    timeText,
    avatarStatus
  };
}

/** Joins the visible handoff metadata fields into a concise accessibility summary. */
export function formatProgressMetaAccessibility(
  meta: ProgressAgentMeta,
  offlineLabel: string
): string {
  const parts: string[] = [];
  if (meta.bindingChip) parts.push(meta.bindingChip);
  if (meta.accessibleAgentName) parts.push(meta.accessibleAgentName);
  if (meta.deviceName) {
    parts.push(meta.deviceOffline ? meta.deviceName + ' · ' + offlineLabel : meta.deviceName);
  }
  if (meta.timeText) parts.push(meta.timeText);
  return parts.join(' · ');
}
