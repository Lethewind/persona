// Official effective-projection semantics for `core/usage.task-outcomes` (#33506).
//
// The Go catalog ships every entry hidden (governance default-exposure rule). The
// reader must follow projectUIPlacements (baseline + owner overrides) and must not
// optimistically show controls before the snapshot arrives. These tests pin the
// fresh-install / old-layout / explicit-enable path.
import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  HIDDEN_TASK_OUTCOMES,
  projectTaskOutcomes,
  TASK_OUTCOMES_FILTER_ALL,
  TASK_OUTCOMES_FILTER_OPEN,
  TASK_OUTCOMES_NATURE,
  TASK_OUTCOMES_OPEN_DETAIL,
  TASK_OUTCOMES_TYPE_FILTER,
} from "./task-outcomes-placements";

const REGION = uIPlacementRegionID("core/usage.task-outcomes");
const ALL_IDS = [
  TASK_OUTCOMES_FILTER_ALL,
  "core/usage.task-outcomes.filter-upgraded",
  "core/usage.task-outcomes.filter-unknown",
  TASK_OUTCOMES_FILTER_OPEN,
  TASK_OUTCOMES_NATURE,
  TASK_OUTCOMES_TYPE_FILTER,
  TASK_OUTCOMES_OPEN_DETAIL,
];

function entries(visibility: UIPlacementVisibility, ids: readonly string[] = ALL_IDS): UIPlacementEntry[] {
  return ids.map((id) => ({ id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } }));
}

function bucket(scope: string, visibility: UIPlacementVisibility, ids?: readonly string[]): UIPlacementBucket {
  return { scope: uIPlacementScope(scope), region_id: REGION, entries: entries(visibility, ids) };
}

// Mirrors uiplacementsadapt.Initialize for a brand-new owner: layout.baseline is
// seeded from the Go recommendation (all hidden), overrides empty.
function initializedHiddenSnapshot(): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("carrier") },
      revision: uIPlacementRevision("rev-1"),
      baseline: [bucket("global", "hidden")],
      overrides: [],
    },
    recommendation: { digest: "digest-1", baseline: [bucket("global", "hidden")] },
  };
}

function withOverrides(overrides: PublicPlacements["layout"]["overrides"]): PublicPlacements {
  const base = initializedHiddenSnapshot();
  return { ...base, layout: { ...base.layout, overrides } };
}

function visibleAllSnapshot(): PublicPlacements {
  return withOverrides([bucket("global", "pinned")]);
}

describe("projectTaskOutcomes effective projection", () => {
  it("before the snapshot loads: hidden (no optimistic flash)", () => {
    expect(projectTaskOutcomes(undefined, "regular")).toEqual(HIDDEN_TASK_OUTCOMES);
    expect(projectTaskOutcomes(undefined, "regular").openDetailVisible).toBe(false);
  });

  it("fresh hub initialized from the all-hidden catalog: every control hidden", () => {
    const p = projectTaskOutcomes(initializedHiddenSnapshot(), "regular");
    expect(p).toEqual(HIDDEN_TASK_OUTCOMES);
  });

  it("old accepted layout missing the region: hidden until adopted/enabled", () => {
    const old: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("carrier") },
        revision: uIPlacementRevision("rev-old"),
        baseline: [{ scope: uIPlacementScope("global"), region_id: uIPlacementRegionID("core/usage.popover"), entries: [] }],
        overrides: [],
      },
      recommendation: { digest: "d", baseline: [] },
    };
    expect(projectTaskOutcomes(old, "regular").openDetailVisible).toBe(false);
  });

  it("owner explicitly pins every entry via overrides: all reachable", () => {
    const p = projectTaskOutcomes(visibleAllSnapshot(), "regular");
    expect(p.filterAllVisible).toBe(true);
    expect(p.natureVisible).toBe(true);
    expect(p.typeFilterVisible).toBe(true);
    expect(p.openDetailVisible).toBe(true);
  });

  it("partial explicit enablement shows only the pinned entries", () => {
    const snap = withOverrides([{
      scope: uIPlacementScope("global"), region_id: REGION,
      entries: [
        { id: uIPlacementID(TASK_OUTCOMES_OPEN_DETAIL), visibility: "pinned" },
        { id: uIPlacementID(TASK_OUTCOMES_FILTER_ALL), visibility: "more" },
      ],
    }]);
    const p = projectTaskOutcomes(snap, "regular");
    expect(p.openDetailVisible).toBe(true);
    expect(p.filterAllVisible).toBe(true);
    expect(p.filterOpenVisible).toBe(false);
    expect(p.natureVisible).toBe(false);
  });

  it("an explicit hidden override on an otherwise visible entry hides it", () => {
    const snap = withOverrides([
      bucket("global", "pinned"),
      { scope: uIPlacementScope("global"), region_id: REGION, entries: [
        { id: uIPlacementID(TASK_OUTCOMES_NATURE), visibility: "hidden" },
      ] },
    ]);
    const p = projectTaskOutcomes(snap, "regular");
    expect(p.natureVisible).toBe(false);
    expect(p.filterAllVisible).toBe(true);
    expect(p.openDetailVisible).toBe(true);
  });

  it("narrow compact scope overrides the broad regular projection", () => {
    const snap = withOverrides([
      bucket("global", "pinned"),
      { scope: uIPlacementScope("compact"), region_id: REGION, entries: [
        { id: uIPlacementID(TASK_OUTCOMES_OPEN_DETAIL), visibility: "hidden" },
      ] },
    ]);
    expect(projectTaskOutcomes(snap, "compact").openDetailVisible).toBe(false);
    expect(projectTaskOutcomes(snap, "regular").openDetailVisible).toBe(true);
  });

  it("ignores entries whose binding hosts do not include web", () => {
    const snap: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("carrier") },
        revision: uIPlacementRevision("r"),
        baseline: [],
        overrides: [{
          scope: uIPlacementScope("global"), region_id: REGION,
          entries: [{ id: uIPlacementID(TASK_OUTCOMES_FILTER_ALL), visibility: "pinned", binding: { hosts: ["ios"] } }],
        }],
      },
      recommendation: { digest: "d", baseline: [] },
    };
    expect(projectTaskOutcomes(snap, "regular").filterAllVisible).toBe(false);
  });
});
