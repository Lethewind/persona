// Pure projection for Scheduled tasks attention-first controls (#24004).
// Aligns with server/internal/assistant/uiplacements/uiplacementshttp/recommendation_secondary.go.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const SCHEDULES_ATTENTION_REGION =
  "core/schedules.attention" satisfies WebUIPlacementRegionID;

export const SCHEDULES_ATTENTION_OPEN_CHAT =
  "core/schedules.attention-open-chat" satisfies WebUIPlacementEntryID;
export const SCHEDULES_ATTENTION_DISCUSS_MAIN =
  "core/schedules.attention-discuss-main" satisfies WebUIPlacementEntryID;
export const SCHEDULES_ATTENTION_MARK_HANDLED =
  "core/schedules.attention-mark-handled" satisfies WebUIPlacementEntryID;
export const SCHEDULES_ATTENTION_MARK_SEEN =
  "core/schedules.attention-mark-seen" satisfies WebUIPlacementEntryID;
export const SCHEDULES_ATTENTION_TOGGLE_QUIET =
  "core/schedules.attention-toggle-quiet" satisfies WebUIPlacementEntryID;

export const routinesAttentionPlacementBinding = {
  region: SCHEDULES_ATTENTION_REGION,
  entries: {
    [SCHEDULES_ATTENTION_OPEN_CHAT]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [SCHEDULES_ATTENTION_DISCUSS_MAIN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [SCHEDULES_ATTENTION_MARK_HANDLED]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [SCHEDULES_ATTENTION_MARK_SEEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [SCHEDULES_ATTENTION_TOGGLE_QUIET]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedRoutinesAttention {
  showOpenChat: boolean;
  showDiscussMain: boolean;
  showMarkHandled: boolean;
  showMarkSeen: boolean;
  showToggleQuiet: boolean;
}

// Capability-gated exposure when the layout has no bucket for this region (fresh UpgradeBaseline hubs,
// unadopted layouts, or older hubs). Both surfaces remain 100% hidden while
// assistant.main_background_to_notifications is off (default false), matching the #34320 contract used by
// checkpoint-fork-placements.ts and agy-account-placements.ts.
const CAPABILITY_GATED_ROUTINES_ATTENTION: ProjectedRoutinesAttention = {
  showOpenChat: true,
  showDiscussMain: true,
  showMarkHandled: true,
  showMarkSeen: true,
  showToggleQuiet: true,
};

export function projectRoutinesAttention(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedRoutinesAttention {
  if (!placements) return CAPABILITY_GATED_ROUTINES_ATTENTION;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === SCHEDULES_ATTENTION_REGION);
  if (!bucket) return CAPABILITY_GATED_ROUTINES_ATTENTION;
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const recBucket of placements.recommendation.baseline) {
    if (recBucket.region_id !== SCHEDULES_ATTENTION_REGION) continue;
    for (const recEntry of recBucket.entries ?? []) {
      if (recEntry.binding && !recEntry.binding.hosts.includes("web")) visibility.set(recEntry.id, "hidden");
    }
  }
  for (const entry of bucket.entries ?? []) {
    if (!entry.visibility) continue;
    visibility.set(entry.id, entry.binding?.hosts.includes("web") ? entry.visibility : "hidden");
  }
  return {
    showOpenChat: visibility.get(SCHEDULES_ATTENTION_OPEN_CHAT) !== "hidden",
    showDiscussMain: visibility.get(SCHEDULES_ATTENTION_DISCUSS_MAIN) !== "hidden",
    showMarkHandled: visibility.get(SCHEDULES_ATTENTION_MARK_HANDLED) !== "hidden",
    showMarkSeen: visibility.get(SCHEDULES_ATTENTION_MARK_SEEN) !== "hidden",
    showToggleQuiet: visibility.get(SCHEDULES_ATTENTION_TOGGLE_QUIET) !== "hidden",
  };
}
