import { describe, expect, it } from "vitest";
import {
  projectUsageTaskOutcomesRow,
  SCHEDULES_AUTOMATION_TOOLBAR_REGION,
  SCHEDULES_USAGE_TASK_OUTCOMES,
} from "./schedules-automation-placements";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";

const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };
const region = uIPlacementRegionID(SCHEDULES_AUTOMATION_TOOLBAR_REGION);

function entry(visibility: UIPlacementVisibility) {
  return { id: uIPlacementID(SCHEDULES_USAGE_TASK_OUTCOMES), visibility, binding: { hosts: ["web"] } };
}

function snapshot(mode: "undefined" | "fresh-hidden" | "old-layout" | "pinned" | "more"): PublicPlacements | undefined {
  if (mode === "undefined") return undefined;
  if (mode === "old-layout") {
    const bucket = { scope: uIPlacementScope("global"), region_id: region, entries: [] };
    return {
      layout: { owner, revision: uIPlacementRevision("r"), baseline: [], overrides: [] },
      recommendation: { digest: "d", baseline: [bucket] },
    };
  }
  const visibility = mode === "pinned" ? "pinned" : mode === "more" ? "more" : "hidden";
  const bucket = { scope: uIPlacementScope("global"), region_id: region, entries: [entry(visibility)] };
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("r"),
      baseline: [bucket],
      overrides: mode === "pinned"
        ? [{ scope: uIPlacementScope("web:regular"), region_id: region, entries: [entry("pinned")] }]
        : [],
    },
    recommendation: { digest: "d", baseline: [bucket] },
  };
}

describe("projectUsageTaskOutcomesRow", () => {
  it("is hidden before the snapshot loads", () => {
    expect(projectUsageTaskOutcomesRow(undefined, "regular").usageTaskOutcomesRowVisible).toBe(false);
  });
  it("is hidden on a fresh hidden baseline", () => {
    expect(projectUsageTaskOutcomesRow(snapshot("fresh-hidden"), "regular").usageTaskOutcomesRowVisible).toBe(false);
  });
  it("is hidden on an older layout missing the entry/region", () => {
    expect(projectUsageTaskOutcomesRow(snapshot("old-layout"), "regular").usageTaskOutcomesRowVisible).toBe(false);
  });
  it("is hidden for 'more' (only explicit pinned reveals the settings row)", () => {
    expect(projectUsageTaskOutcomesRow(snapshot("more"), "regular").usageTaskOutcomesRowVisible).toBe(false);
  });
  it("shows only after an explicit pinned projection", () => {
    expect(projectUsageTaskOutcomesRow(snapshot("pinned"), "regular").usageTaskOutcomesRowVisible).toBe(true);
  });
  it("honors the compact scope", () => {
    expect(projectUsageTaskOutcomesRow(snapshot("pinned"), "compact").usageTaskOutcomesRowVisible).toBe(true);
  });
});
