// Pure projection for the detached Background Activity drawer controls (#24004).
// Aligns with server/internal/assistant/uiplacements/uiplacementshttp/recommendation_chat.go.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const BACKGROUND_DRAWER_REGION =
  "core/conversation.background-drawer" satisfies WebUIPlacementRegionID;

export const BACKGROUND_MARK_SEEN =
  "core/conversation.background-mark-seen" satisfies WebUIPlacementEntryID;
export const BACKGROUND_OPEN_ROUTINES =
  "core/conversation.background-open-routines" satisfies WebUIPlacementEntryID;

export const backgroundActivityPlacementBinding = {
  region: BACKGROUND_DRAWER_REGION,
  entries: {
    [BACKGROUND_MARK_SEEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [BACKGROUND_OPEN_ROUTINES]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedBackgroundActivity {
  showMarkSeen: boolean;
  showOpenRoutines: boolean;
}

// Capability-gated exposure when the layout has no bucket for this region (fresh UpgradeBaseline hubs,
// unadopted layouts, or older hubs). Both controls remain 100% hidden while
// assistant.main_background_to_notifications is off (default false), matching the #34320 contract used by
// checkpoint-fork-placements.ts and agy-account-placements.ts.
const CAPABILITY_GATED_BACKGROUND_ACTIVITY: ProjectedBackgroundActivity = {
  showMarkSeen: true,
  showOpenRoutines: true,
};

export function projectBackgroundActivity(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedBackgroundActivity {
  if (!placements) return CAPABILITY_GATED_BACKGROUND_ACTIVITY;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === BACKGROUND_DRAWER_REGION);
  if (!bucket) return CAPABILITY_GATED_BACKGROUND_ACTIVITY;
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const recBucket of placements.recommendation.baseline) {
    if (recBucket.region_id !== BACKGROUND_DRAWER_REGION) continue;
    for (const recEntry of recBucket.entries ?? []) {
      if (recEntry.binding && !recEntry.binding.hosts.includes("web")) visibility.set(recEntry.id, "hidden");
    }
  }
  for (const entry of bucket.entries ?? []) {
    if (!entry.visibility) continue;
    visibility.set(entry.id, entry.binding?.hosts.includes("web") ? entry.visibility : "hidden");
  }
  return {
    showMarkSeen: visibility.get(BACKGROUND_MARK_SEEN) !== "hidden",
    showOpenRoutines: visibility.get(BACKGROUND_OPEN_ROUTINES) !== "hidden",
  };
}
