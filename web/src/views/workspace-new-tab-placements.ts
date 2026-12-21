// Pure runtime projection for `core/shell.side-workspace` (#35847): the right-hand workspace's New tab (Settings › Labs ›
// Right-hand workspace), its + after the tabs and the page of what the conversation can open (views/WorkspaceRow.tsx).
// One entry for all of it: while it is hidden there is no +, no New tab page, and closing the temporary tab with no tab
// to go back to closes the panel as before. It shows by default (the trial that draws the workspace is off by default);
// before the placements are read, and on a hub whose catalog does not publish the entry yet, that default holds.
import type { PublicPlacements } from "../lib/ui-placements-client";
import { effectiveUIPlacements } from "../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../lib/ui-placements-wire";

export const SIDE_WORKSPACE_REGION = "core/shell.side-workspace" satisfies WebUIPlacementRegionID;
export const WORKSPACE_NEW_TAB = "core/shell.side-workspace-new-tab" satisfies WebUIPlacementEntryID;

export const workspaceNewTabPlacementBinding = {
  region: SIDE_WORKSPACE_REGION,
  entries: {
    [WORKSPACE_NEW_TAB]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedWorkspaceNewTab {
  /** The +, the New tab page and its cards show. */
  newTab: boolean;
}

export function projectWorkspaceNewTab(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedWorkspaceNewTab {
  const vis = new Map<string, UIPlacementVisibility>([[WORKSPACE_NEW_TAB, workspaceNewTabPlacementBinding.entries[WORKSPACE_NEW_TAB].defaultVisibility]]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === SIDE_WORKSPACE_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (entry.id === WORKSPACE_NEW_TAB && entry.visibility && entry.binding?.hosts.includes("web")) vis.set(entry.id, entry.visibility);
  }
  return { newTab: vis.get(WORKSPACE_NEW_TAB) !== "hidden" };
}
