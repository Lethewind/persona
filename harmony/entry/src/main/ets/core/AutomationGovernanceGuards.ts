/**
 * Pure TypeScript helpers for Assistant automation governance switches:
 * - `park_watch_auto_approve` (#26458)
 * - `accept_goal_landing_check`, `accept_unlanded_followup_required`, `handoff_requires_structure` (#30002)
 * Zero ArkUI imports and ArkTS-strict compliant.
 */

export type LandingGuardField =
  | 'accept_goal_landing_check'
  | 'accept_unlanded_followup_required'
  | 'handoff_requires_structure';

export type AutomationGuardField =
  | 'park_watch_auto_approve'
  | LandingGuardField;

export const LANDING_GUARD_FIELDS: readonly LandingGuardField[] = [
  'accept_goal_landing_check',
  'accept_unlanded_followup_required',
  'handoff_requires_structure'
];

export const AUTOMATION_GUARD_FIELDS: readonly AutomationGuardField[] = [
  'park_watch_auto_approve',
  'accept_goal_landing_check',
  'accept_unlanded_followup_required',
  'handoff_requires_structure'
];

export function isGovernanceGuardField(key: string): boolean {
  for (let i = 0; i < AUTOMATION_GUARD_FIELDS.length; i += 1) {
    if (AUTOMATION_GUARD_FIELDS[i] === key) return true;
  }
  return false;
}

export function isConfirmedAssistantFollowField(key: string): boolean {
  return isGovernanceGuardField(key) || key === 'main_background_to_notifications';
}

export function governanceGuardUnconfirmedKey(key: string): string {
  if (key === 'park_watch_auto_approve') return 'park_watch_unconfirmed';
  if (key === 'main_background_to_notifications') return 'main_background_to_notifications_unconfirmed';
  return 'accept_landing_guard_unconfirmed';
}

export function verifyGovernanceGuardEcho(
  res: Record<string, Object> | undefined | null,
  key: string,
  expectedManager: string,
  enabled: boolean
): boolean {
  if (!res || res[key] !== enabled) return false;
  const respManager = readManagerText(res);
  const manager = expectedManager.trim();
  return !respManager || !manager || respManager === manager;
}

export interface LandingGuardRow {
  readonly field: LandingGuardField;
  readonly on: boolean;
}

function readManagerText(data: Record<string, Object> | undefined | null): string {
  if (!data) return '';
  const raw = data['manager'];
  return typeof raw === 'string' ? raw.trim() : '';
}

/**
 * Matches Web `ParkWatchAutoApprove` / `AssistantSettings` owner guard:
 * editable only when response either omits `manager`, caller lacks an active manager,
 * or both match cleanly.
 */
export function isAssistantProfileOwnerEditable(
  data: Record<string, Object> | undefined | null,
  activeManager: string
): boolean {
  if (!data) return false;
  const respManager = readManagerText(data);
  const expected = activeManager.trim();
  return !respManager || !expected || respManager === expected;
}

export function isParkWatchAutoApproveSupported(data: Record<string, Object> | undefined | null): boolean {
  return !!data && typeof data['park_watch_auto_approve'] === 'boolean';
}

export function resolveParkWatchAutoApprove(data: Record<string, Object> | undefined | null): boolean {
  return !!data && data['park_watch_auto_approve'] === true;
}

export function buildParkWatchAutoApprovePayload(enabled: boolean): Record<string, Object> {
  return { park_watch_auto_approve: enabled };
}

export function verifyParkWatchAutoApproveEcho(
  res: Record<string, Object> | undefined | null,
  expectedManager: string,
  enabled: boolean
): boolean {
  if (!res || res['park_watch_auto_approve'] !== enabled) return false;
  const respManager = readManagerText(res);
  const manager = expectedManager.trim();
  return !respManager || !manager || respManager === manager;
}

export function resolveLandingGuardRows(data: Record<string, Object> | undefined | null): LandingGuardRow[] {
  if (!data) return [];
  const rows: LandingGuardRow[] = [];
  for (let i = 0; i < LANDING_GUARD_FIELDS.length; i += 1) {
    const field = LANDING_GUARD_FIELDS[i];
    const value = data[field];
    if (typeof value === 'boolean') {
      rows.push({ field, on: value });
    }
  }
  return rows;
}

export function buildLandingGuardPayload(field: LandingGuardField, enabled: boolean): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload[field] = enabled;
  return payload;
}

export function verifyLandingGuardEcho(
  res: Record<string, Object> | undefined | null,
  field: LandingGuardField,
  expectedManager: string,
  enabled: boolean
): boolean {
  if (!res || res[field] !== enabled) return false;
  const respManager = readManagerText(res);
  const manager = expectedManager.trim();
  return !respManager || !manager || respManager === manager;
}

export function landingGuardLabelKey(field: LandingGuardField): string {
  return field;
}

export function landingGuardHintKey(field: LandingGuardField): string {
  return field + '_hint';
}
