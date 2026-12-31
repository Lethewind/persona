import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  TASKS_DIRECTION_OKR,
  TASKS_DIRECTION_OKR_REGION,
  projectTasksDirectionOkr,
  tasksDirectionOkrPlacementBinding,
} from "./tasks-direction-okr-placements";

function makeSnapshot(
  okrVisibility: UIPlacementVisibility | undefined,
  scope = "web:regular",
): PublicPlacements {
  const entries = [];
  if (okrVisibility) {
    entries.push({ id: uIPlacementID(TASKS_DIRECTION_OKR), visibility: okrVisibility, binding: { hosts: ["web"] } });
  }
  const bucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(TASKS_DIRECTION_OKR_REGION),
    entries,
  };
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("m1") },
      revision: uIPlacementRevision("rev-1"),
      baseline: [bucket],
      overrides: [],
    },
    recommendation: { digest: "d1", baseline: [bucket] },
    effective: [bucket],
  };
}

describe("tasks-direction-okr-placements", () => {
  it("defaults to shown (pinned) when placements are absent or hub does not publish the entry", () => {
    expect(tasksDirectionOkrPlacementBinding.entries[TASKS_DIRECTION_OKR].defaultVisibility).toBe("pinned");
    expect(projectTasksDirectionOkr(undefined, "regular")).toEqual({ shown: true });
    expect(projectTasksDirectionOkr(undefined, "compact")).toEqual({ shown: true });
  });

  it("hides the OKR section when overridden to hidden in Interface Layout", () => {
    expect(projectTasksDirectionOkr(makeSnapshot("hidden"), "regular")).toEqual({ shown: false });
    expect(projectTasksDirectionOkr(makeSnapshot("hidden", "web:compact"), "compact")).toEqual({ shown: false });
    expect(projectTasksDirectionOkr(makeSnapshot("pinned"), "regular")).toEqual({ shown: true });
  });
});
