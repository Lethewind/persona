// Pure runtime projection for `core/conversation.chrome` (#28869 Phase 8-2).
// Entries default per `conversationChromePlacementBinding.entries[*].defaultVisibility`:
// - Default `pinned` entries stay shown when unadopted so upgrades keep existing chrome unchanged.
// - The former `core/conversation.leader-timeline` binary entry graduated into the default unified background fold
//   (#35466); its top-resident bar was removed and the leaf is retired from the placement catalog.
import { shellProjection, type ShellContribution } from "../../core/ui-contracts";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

type Banner = Extract<ShellContribution, { role: "banner" }>;

export const CONVERSATION_CHROME_REGION = "core/conversation.chrome" satisfies Banner["region"];

export const CONVERSATION_NAV_RAIL = "core/conversation.nav-rail" satisfies Banner["id"];
export const CONVERSATION_RELATION_BAR = "core/conversation.relation-bar" satisfies Banner["id"];
export const CONVERSATION_TOPICS_BAR = "core/conversation.topics-bar" satisfies Banner["id"];
export const CONVERSATION_PINNED_ANCHOR_BAR = "core/conversation.pinned-anchor-bar" satisfies Banner["id"];
export const CONVERSATION_GOAL_BAR = "core/conversation.goal-bar" satisfies Banner["id"];
export const CONVERSATION_RUNNING_STATUS_BAR = "core/conversation.running-status-bar" satisfies Banner["id"];
export const CONVERSATION_QUEUE_STRIP = "core/conversation.queue-strip" satisfies Banner["id"];

export const conversationChromePlacementBinding = {
  region: CONVERSATION_CHROME_REGION,
  entries: {
    [CONVERSATION_NAV_RAIL]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_RELATION_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_TOPICS_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_PINNED_ANCHOR_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_GOAL_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_RUNNING_STATUS_BAR]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [CONVERSATION_QUEUE_STRIP]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type ConversationChromeEntryID = keyof typeof conversationChromePlacementBinding.entries;

export interface ProjectedConversationChrome {
  showNavRail: boolean;
  showRelationBar: boolean;
  showTopicsBar: boolean;
  showPinnedAnchorBar: boolean;
  showGoalBar: boolean;
  showRunningStatusBar: boolean;
  showQueueStrip: boolean;
}

export const DEFAULT_CONVERSATION_CHROME: ProjectedConversationChrome = {
  showNavRail: true,
  showRelationBar: true,
  showTopicsBar: true,
  showPinnedAnchorBar: true,
  showGoalBar: true,
  showRunningStatusBar: true,
  showQueueStrip: true,
};

export function projectConversationChrome(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedConversationChrome {
  const bucket = shellProjection(placements, formFactor, CONVERSATION_CHROME_REGION);
  if (!bucket?.entries?.length) return DEFAULT_CONVERSATION_CHROME;

  const hidden = new Set<string>();
  const pinned = new Set<string>();
  for (const entry of bucket.entries) {
    if (entry.binding?.hosts.includes("web") && entry.visibility === "hidden") {
      hidden.add(entry.id);
    } else if (entry.binding?.hosts.includes("web") && entry.visibility === "pinned") {
      pinned.add(entry.id);
    }
  }
  if (!hidden.size && !pinned.size) return DEFAULT_CONVERSATION_CHROME;

  const shown = (id: ConversationChromeEntryID): boolean =>
    conversationChromePlacementBinding.entries[id].defaultVisibility === "hidden"
      ? pinned.has(id)
      : !hidden.has(id);

  return {
    showNavRail: shown(CONVERSATION_NAV_RAIL),
    showRelationBar: shown(CONVERSATION_RELATION_BAR),
    showTopicsBar: shown(CONVERSATION_TOPICS_BAR),
    showPinnedAnchorBar: shown(CONVERSATION_PINNED_ANCHOR_BAR),
    showGoalBar: shown(CONVERSATION_GOAL_BAR),
    showRunningStatusBar: shown(CONVERSATION_RUNNING_STATUS_BAR),
    showQueueStrip: shown(CONVERSATION_QUEUE_STRIP),
  };
}
