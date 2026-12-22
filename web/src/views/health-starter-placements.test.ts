import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, type UIPlacementVisibility } from "../lib/ui-placements-wire";
import { HEALTH_STARTER_PROMPTS, HEALTH_STARTER_REGION, HEALTH_STARTER_RETRY, healthStarterPlacementBinding, projectHealthStarter } from "./health-starter-placements";

type Row = { id: string; visibility: UIPlacementVisibility; hosts?: string[] };

function sheet(rows: Row[], scope = "web:regular"): PublicPlacements {
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("one"), baseline: [], overrides: [] },
    recommendation: { digest: "test", baseline: [] },
    effective: [{
      scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(HEALTH_STARTER_REGION),
      entries: rows.map((row) => ({ id: uIPlacementID(row.id), visibility: row.visibility, binding: { hosts: row.hosts ?? ["web"] } })),
    }],
  };
}

describe("Health's starter placements (#36574)", () => {
  it("are the prompts and Retry, both shown by default under the default-off trial", () => {
    expect(healthStarterPlacementBinding.entries).toEqual({
      [HEALTH_STARTER_PROMPTS]: { defaultVisibility: "pinned" },
      [HEALTH_STARTER_RETRY]: { defaultVisibility: "pinned" },
    });
    expect(projectHealthStarter(undefined, "regular")).toEqual({ prompts: true, retry: true });
    expect(projectHealthStarter(sheet([]), "compact")).toEqual({ prompts: true, retry: true });
  });

  it("follows the owner's layout for each entry on the Web", () => {
    expect(projectHealthStarter(sheet([{ id: HEALTH_STARTER_PROMPTS, visibility: "hidden" }]), "regular")).toEqual({ prompts: false, retry: true });
    expect(projectHealthStarter(sheet([{ id: HEALTH_STARTER_RETRY, visibility: "hidden" }]), "regular")).toEqual({ prompts: true, retry: false });
    // another host's row and another size's row leave the Web's default
    expect(projectHealthStarter(sheet([{ id: HEALTH_STARTER_PROMPTS, visibility: "hidden", hosts: ["ios"] }]), "regular").prompts).toBe(true);
    expect(projectHealthStarter(sheet([{ id: HEALTH_STARTER_PROMPTS, visibility: "hidden" }], "web:regular"), "compact").prompts).toBe(true);
  });
});
