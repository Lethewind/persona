// Pure runtime projection for `core/schedules.automation-toolbar` (#28869 Phase 5-4).
// Reconciles the eight server-recommended routines, watches, and subscriptions controls against
// `usePublicUIPlacements` under Option A per-client scopes (`web:regular` / `web:compact`) with zero-surprise fallback.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const SCHEDULES_AUTOMATION_TOOLBAR_REGION =
  "core/schedules.automation-toolbar" satisfies WebUIPlacementRegionID;

export const SCHEDULES_NEW_ROUTINE = "core/schedules.new-routine" satisfies WebUIPlacementEntryID;
export const SCHEDULES_RUN_ROUTINE = "core/schedules.run-routine" satisfies WebUIPlacementEntryID;
export const SCHEDULES_SKIP_NEXT = "core/schedules.skip-next" satisfies WebUIPlacementEntryID;
export const SCHEDULES_EDIT_ROUTINE = "core/schedules.edit-routine" satisfies WebUIPlacementEntryID;
export const SCHEDULES_DELETE_ROUTINE = "core/schedules.delete-routine" satisfies WebUIPlacementEntryID;
export const SCHEDULES_REMOVE_WATCH = "core/schedules.remove-watch" satisfies WebUIPlacementEntryID;
export const SCHEDULES_REFRESH_SUBSCRIPTIONS =
  "core/schedules.refresh-subscriptions" satisfies WebUIPlacementEntryID;
export const SCHEDULES_FILTER_SOURCES = "core/schedules.filter-sources" satisfies WebUIPlacementEntryID;
// The Automation settings row that owns the task-outcomes feature switch. It is a
// hidden-by-default optional entry, pinned explicitly in the layout editor.
export const SCHEDULES_USAGE_TASK_OUTCOMES =
  "core/schedules.usage-task-outcomes" satisfies WebUIPlacementEntryID;

export const schedulesAutomationToolbarPlacementBinding = {
  region: SCHEDULES_AUTOMATION_TOOLBAR_REGION,
  entries: {
    [SCHEDULES_NEW_ROUTINE]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [SCHEDULES_RUN_ROUTINE]: { defaultVisibility: "more" as UIPlacementVisibility },
    [SCHEDULES_SKIP_NEXT]: { defaultVisibility: "more" as UIPlacementVisibility },
    [SCHEDULES_EDIT_ROUTINE]: { defaultVisibility: "more" as UIPlacementVisibility },
    [SCHEDULES_DELETE_ROUTINE]: { defaultVisibility: "more" as UIPlacementVisibility },
    [SCHEDULES_REMOVE_WATCH]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [SCHEDULES_REFRESH_SUBSCRIPTIONS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [SCHEDULES_FILTER_SOURCES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [SCHEDULES_USAGE_TASK_OUTCOMES]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export type SchedulesAutomationToolbarEntryID =
  keyof typeof schedulesAutomationToolbarPlacementBinding.entries;

export type RoutineRowActionID =
  | typeof SCHEDULES_RUN_ROUTINE
  | typeof SCHEDULES_SKIP_NEXT
  | typeof SCHEDULES_EDIT_ROUTINE
  | typeof SCHEDULES_DELETE_ROUTINE;

const ALL_ENTRIES = Object.keys(
  schedulesAutomationToolbarPlacementBinding.entries,
) as SchedulesAutomationToolbarEntryID[];
const KNOWN_ENTRIES = new Set<string>(ALL_ENTRIES);
const ROUTINE_ROW_SET = new Set<string>([
  SCHEDULES_RUN_ROUTINE,
  SCHEDULES_SKIP_NEXT,
  SCHEDULES_EDIT_ROUTINE,
  SCHEDULES_DELETE_ROUTINE,
]);

const BUNDLED_PINNED: readonly SchedulesAutomationToolbarEntryID[] = [
  SCHEDULES_NEW_ROUTINE,
  SCHEDULES_REMOVE_WATCH,
  SCHEDULES_REFRESH_SUBSCRIPTIONS,
  SCHEDULES_FILTER_SOURCES,
];

const BUNDLED_MORE: readonly SchedulesAutomationToolbarEntryID[] = [
  SCHEDULES_RUN_ROUTINE,
  SCHEDULES_SKIP_NEXT,
  SCHEDULES_EDIT_ROUTINE,
  SCHEDULES_DELETE_ROUTINE,
];

const BUNDLED_ROUTINE_ROW_PINNED: readonly RoutineRowActionID[] = [];
const BUNDLED_ROUTINE_ROW_MORE: readonly RoutineRowActionID[] = [
  SCHEDULES_RUN_ROUTINE,
  SCHEDULES_SKIP_NEXT,
  SCHEDULES_EDIT_ROUTINE,
  SCHEDULES_DELETE_ROUTINE,
];

const BUNDLED_VISIBILITY: Readonly<Record<SchedulesAutomationToolbarEntryID, UIPlacementVisibility>> = {
  [SCHEDULES_NEW_ROUTINE]: "pinned",
  [SCHEDULES_RUN_ROUTINE]: "more",
  [SCHEDULES_SKIP_NEXT]: "more",
  [SCHEDULES_EDIT_ROUTINE]: "more",
  [SCHEDULES_DELETE_ROUTINE]: "more",
  [SCHEDULES_REMOVE_WATCH]: "pinned",
  [SCHEDULES_REFRESH_SUBSCRIPTIONS]: "pinned",
  [SCHEDULES_FILTER_SOURCES]: "pinned",
  // The task-outcomes settings row is a new optional entry: absent snapshot/region
  // keeps it hidden rather than showing a control the owner has not enabled.
  [SCHEDULES_USAGE_TASK_OUTCOMES]: "hidden",
};

const EMPTY_HIDDEN: ReadonlySet<SchedulesAutomationToolbarEntryID> = new Set<SchedulesAutomationToolbarEntryID>();

export interface ProjectedSchedulesAutomationToolbar {
  pinned: readonly SchedulesAutomationToolbarEntryID[];
  more: readonly SchedulesAutomationToolbarEntryID[];
  hidden: ReadonlySet<SchedulesAutomationToolbarEntryID>;
  visibility: Readonly<Record<SchedulesAutomationToolbarEntryID, UIPlacementVisibility>>;
  routineRowPinned: readonly RoutineRowActionID[];
  routineRowMore: readonly RoutineRowActionID[];
  limit?: number;
}

const BUNDLED_RESULT: ProjectedSchedulesAutomationToolbar = {
  pinned: BUNDLED_PINNED,
  more: BUNDLED_MORE,
  hidden: EMPTY_HIDDEN,
  visibility: BUNDLED_VISIBILITY,
  routineRowPinned: BUNDLED_ROUTINE_ROW_PINNED,
  routineRowMore: BUNDLED_ROUTINE_ROW_MORE,
};

export function projectSchedulesAutomationToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedSchedulesAutomationToolbar {
  if (!placements) return BUNDLED_RESULT;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === SCHEDULES_AUTOMATION_TOOLBAR_REGION);
  if (!bucket) return BUNDLED_RESULT;

  const rawPinned: SchedulesAutomationToolbarEntryID[] = [];
  const rawMore: SchedulesAutomationToolbarEntryID[] = [];
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !KNOWN_ENTRIES.has(entry.id)) continue;
    const id = entry.id as SchedulesAutomationToolbarEntryID;
    if (entry.visibility === "pinned") rawPinned.push(id);
    else if (entry.visibility === "more") rawMore.push(id);
  }

  const cap = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const pinned = cap !== undefined ? rawPinned.slice(0, cap) : rawPinned;
  const spilled = cap !== undefined ? rawPinned.slice(cap) : [];
  const more = [...spilled, ...rawMore];

  const visibility = {} as Record<SchedulesAutomationToolbarEntryID, UIPlacementVisibility>;
  const hidden = new Set<SchedulesAutomationToolbarEntryID>();
  for (const id of ALL_ENTRIES) {
    visibility[id] = "hidden";
    hidden.add(id);
  }
  for (const id of pinned) {
    visibility[id] = "pinned";
    hidden.delete(id);
  }
  for (const id of more) {
    visibility[id] = "more";
    hidden.delete(id);
  }

  return {
    pinned,
    more,
    hidden,
    visibility,
    routineRowPinned: pinned.filter((id): id is RoutineRowActionID => ROUTINE_ROW_SET.has(id)),
    routineRowMore: more.filter((id): id is RoutineRowActionID => ROUTINE_ROW_SET.has(id)),
    limit: bucket.limit,
  };
}

export interface ProjectedUsageTaskOutcomesRow {
  usageTaskOutcomesRowVisible: boolean;
}

// Dedicated fail-closed gate for the Settings → Automation task-outcomes switch row.
// The entry is hidden by default: only an explicit pinned projection (layout editor
// adopt + pin) reveals it. A missing snapshot / region / entry stays false, so the
// row never flashes before the owner's hidden baseline arrives.
export function projectUsageTaskOutcomesRow(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedUsageTaskOutcomesRow {
  if (!placements) return { usageTaskOutcomesRowVisible: false };
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === SCHEDULES_AUTOMATION_TOOLBAR_REGION);
  if (!bucket) return { usageTaskOutcomesRowVisible: false };
  const visById = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (entry.binding?.hosts.includes("web") && entry.visibility) visById.set(entry.id, entry.visibility);
  }
  return { usageTaskOutcomesRowVisible: visById.get(SCHEDULES_USAGE_TASK_OUTCOMES) === "pinned" };
}
