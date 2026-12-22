// Pure runtime projection for `core/media.health-starter` (#36574): Health's starter on the Web's trial layout
// (modules/health/HealthWorkspace.tsx, Settings › Labs › Health conversations and dashboard). Its prompts and the report
// upload are one entry; Retry when the earlier health chats could not be read is the other. Both show by default (the
// trial that draws this starter is off by default); before the placements are read, and on a hub whose catalog does not
// publish the entries yet, that default holds.
import type { PublicPlacements } from "../lib/ui-placements-client";
import { effectiveUIPlacements } from "../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";

export const HEALTH_STARTER_REGION = "core/media.health-starter" satisfies WebUIPlacementRegionID;
export const HEALTH_STARTER_PROMPTS = "module/health/starter-prompts" satisfies WebUIPlacementEntryID;
export const HEALTH_STARTER_RETRY = "module/health/starter-retry" satisfies WebUIPlacementEntryID;

export const healthStarterPlacementBinding = {
  region: HEALTH_STARTER_REGION,
  entries: {
    [HEALTH_STARTER_PROMPTS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [HEALTH_STARTER_RETRY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedHealthStarter {
  /** The prompts and the report upload show. */
  prompts: boolean;
  /** Retry shows when the earlier health chats could not be read. */
  retry: boolean;
}

export function projectHealthStarter(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedHealthStarter {
  const entries = healthStarterPlacementBinding.entries;
  const vis = new Map<string, UIPlacementVisibility>([
    [HEALTH_STARTER_PROMPTS, entries[HEALTH_STARTER_PROMPTS].defaultVisibility],
    [HEALTH_STARTER_RETRY, entries[HEALTH_STARTER_RETRY].defaultVisibility],
  ]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === HEALTH_STARTER_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (vis.has(entry.id) && entry.visibility && entry.binding?.hosts.includes("web")) vis.set(entry.id, entry.visibility);
  }
  return { prompts: vis.get(HEALTH_STARTER_PROMPTS) !== "hidden", retry: vis.get(HEALTH_STARTER_RETRY) !== "hidden" };
}
