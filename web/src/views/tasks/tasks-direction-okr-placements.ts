// Pure runtime projection for `core/tasks.direction-okr` (#39544): Direction OKR & effect attribution section
// embedded in Task Workspace direction overview (`web/src/modules/task-workspace/direction-okr/DirectionOkrSlot.tsx`).
// Shown by default while the opt-in `task-workspace` module is enabled; users can hide it in Settings › Interface Layout.
// Before placements are read, and on an older hub that does not publish this entry yet, the default holds.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const TASKS_DIRECTION_OKR_REGION = "core/tasks.direction-okr" satisfies WebUIPlacementRegionID;
export const TASKS_DIRECTION_OKR = "module/task-workspace/direction-okr" satisfies WebUIPlacementEntryID;

export const tasksDirectionOkrPlacementBinding = {
  region: TASKS_DIRECTION_OKR_REGION,
  entries: {
    [TASKS_DIRECTION_OKR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedTasksDirectionOkr {
  /** Whether the direction overview OKR & attribution section is shown. */
  shown: boolean;
}

export function projectTasksDirectionOkr(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedTasksDirectionOkr {
  const entries = tasksDirectionOkrPlacementBinding.entries;
  const vis = new Map<string, UIPlacementVisibility>([
    [TASKS_DIRECTION_OKR, entries[TASKS_DIRECTION_OKR].defaultVisibility],
  ]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === TASKS_DIRECTION_OKR_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (vis.has(entry.id) && entry.visibility && entry.binding?.hosts.includes("web")) {
      vis.set(entry.id, entry.visibility);
    }
  }
  return {
    shown: vis.get(TASKS_DIRECTION_OKR) !== "hidden",
  };
}
