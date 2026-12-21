import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  BACKGROUND_DRAWER_REGION,
  BACKGROUND_MARK_SEEN,
  BACKGROUND_OPEN_ROUTINES,
  backgroundActivityPlacementBinding,
  projectBackgroundActivity,
} from "./background-activity-placements";

const makePlacements = (
  entries: { id: string; visibility?: "pinned" | "more" | "hidden"; hosts?: ("web" | "ios")[] }[],
): PublicPlacements => {
  const bucket = {
    scope: "global",
    region_id: BACKGROUND_DRAWER_REGION,
    entries: entries.map(({ id, visibility, hosts = ["web"] }) => ({
      id,
      visibility,
      binding: { hosts },
    })),
  } as unknown as UIPlacementBucket;
  return {
    layout: { baseline: [bucket], overrides: [] },
    recommendation: { baseline: [bucket] },
  } as unknown as PublicPlacements;
};

describe("background-activity-placements (#24004)", () => {
  it("declares both entries hidden by default", () => {
    expect(backgroundActivityPlacementBinding.entries[BACKGROUND_MARK_SEEN].defaultVisibility).toBe("hidden");
    expect(backgroundActivityPlacementBinding.entries[BACKGROUND_OPEN_ROUTINES].defaultVisibility).toBe("hidden");
  });

  it("preserves capability-gated exposure on real UpgradeBaseline hubs without this region, and respects hidden and non-web bindings", () => {
    expect(projectBackgroundActivity(undefined, "regular")).toEqual({ showMarkSeen: true, showOpenRoutines: true });

    const upgradeBaseline = {
      layout: {
        baseline: [{
          scope: "global",
          region_id: "core/conversation.header",
          entries: [{ id: "core/conversation.tasks", visibility: "pinned", binding: { hosts: ["web"] } }],
        }],
        overrides: [],
      },
      recommendation: {
        baseline: [{
          scope: "global",
          region_id: BACKGROUND_DRAWER_REGION,
          entries: [
            { id: BACKGROUND_MARK_SEEN, visibility: "hidden", binding: { hosts: ["web"] } },
            { id: BACKGROUND_OPEN_ROUTINES, visibility: "hidden", binding: { hosts: ["web"] } },
          ],
        }],
      },
    } as unknown as PublicPlacements;
    expect(projectBackgroundActivity(upgradeBaseline, "regular")).toEqual({ showMarkSeen: true, showOpenRoutines: true });

    expect(projectBackgroundActivity(makePlacements([
      { id: BACKGROUND_MARK_SEEN, visibility: "hidden" },
      { id: BACKGROUND_OPEN_ROUTINES, visibility: "hidden" },
    ]), "regular")).toEqual({ showMarkSeen: false, showOpenRoutines: false });

    // Non-web binding fails closed while un-overridden web sibling stays reachable.
    expect(projectBackgroundActivity(makePlacements([
      { id: BACKGROUND_MARK_SEEN, visibility: "pinned", hosts: ["ios"] },
    ]), "regular")).toEqual({ showMarkSeen: false, showOpenRoutines: true });

    expect(projectBackgroundActivity(makePlacements([
      { id: BACKGROUND_MARK_SEEN, visibility: "pinned" },
      { id: BACKGROUND_OPEN_ROUTINES, visibility: "more" },
    ]), "compact")).toEqual({ showMarkSeen: true, showOpenRoutines: true });
  });
});
