// Pure runtime projection for `core/message.process-blocks` (#28869 Phase 8-2).
// Projects vertical top-to-bottom rendering order across the 5 turn blocks and visibility for the
// 4 non-protected blocks. `core/message.answer-body` is HOST-PROTECTED / NON-HIDEABLE (reorderable only).
import type { ShellContribution } from "../../core/ui-contracts";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements, orderPlacementGroup } from "../../lib/ui-placements-effective";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

type ProcessBlock = Extract<ShellContribution, { role: "display-mode"; region: "core/message.process-blocks" }>;

export const MESSAGE_PROCESS_BLOCKS_REGION = "core/message.process-blocks" satisfies ProcessBlock["region"];

// The background-activity leaf is the unified non-user fold switch (#36137), not one of the vertical process blocks
// rendered by this projection. It is registered in the same region for governance/parity and defaults hidden; the
// Interface Layout canvas binds it in Phase 2. Keeping it out of DEFAULT_PROCESS_BLOCK_ORDER avoids rendering it as a
// turn block here.
export const MESSAGE_BACKGROUND_ACTIVITY = "core/message.background-activity" satisfies ProcessBlock["id"];
export const MESSAGE_THINKING_BLOCK = "core/message.thinking-block" satisfies ProcessBlock["id"];
export const MESSAGE_WORK_STEPS = "core/message.work-steps" satisfies ProcessBlock["id"];
export const MESSAGE_ANSWER_BODY = "core/message.answer-body" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_SOURCES = "core/message.turn-sources" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_CHANGES = "core/message.turn-changes" satisfies ProcessBlock["id"];

export const messageProcessBlocksPlacementBinding = {
  region: MESSAGE_PROCESS_BLOCKS_REGION,
  entries: {
    [MESSAGE_BACKGROUND_ACTIVITY]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [MESSAGE_THINKING_BLOCK]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_ANSWER_BODY]: { defaultVisibility: "pinned" as UIPlacementVisibility, nonHideable: true },
    [MESSAGE_TURN_SOURCES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_TURN_CHANGES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type MessageProcessBlockID = keyof typeof messageProcessBlocksPlacementBinding.entries;

export const DEFAULT_PROCESS_BLOCK_ORDER: readonly MessageProcessBlockID[] = [
  MESSAGE_THINKING_BLOCK,
  MESSAGE_WORK_STEPS,
  MESSAGE_ANSWER_BODY,
  MESSAGE_TURN_SOURCES,
  MESSAGE_TURN_CHANGES,
];

export interface ProjectedMessageProcessBlocks {
  /** Visible blocks in vertical top-to-bottom order. `core/message.answer-body` is ALWAYS present. */
  order: readonly MessageProcessBlockID[];
  showThinkingBlock: boolean;
  showWorkSteps: boolean;
  /** Host-protected: always true even if a stale or crafted placement marks answer-body hidden. */
  showAnswerBody: true;
  showTurnSources: boolean;
  showTurnChanges: boolean;
  /** True when thinking-block immediately precedes work-steps (both visible) so they can share one unified WorkGroup. */
  combineThinkingAndWork: boolean;
  /** True when the visible order matches the default top-to-bottom relative order. */
  isDefaultOrder: boolean;
}

function describeBlocks(order: readonly MessageProcessBlockID[]): ProjectedMessageProcessBlocks {
  const thinkIdx = order.indexOf(MESSAGE_THINKING_BLOCK);
  const workIdx = order.indexOf(MESSAGE_WORK_STEPS);
  return {
    order,
    showThinkingBlock: thinkIdx >= 0,
    showWorkSteps: workIdx >= 0,
    showAnswerBody: true,
    showTurnSources: order.includes(MESSAGE_TURN_SOURCES),
    showTurnChanges: order.includes(MESSAGE_TURN_CHANGES),
    combineThinkingAndWork: thinkIdx >= 0 && workIdx === thinkIdx + 1,
    isDefaultOrder: order === DEFAULT_PROCESS_BLOCK_ORDER,
  };
}

export const DEFAULT_MESSAGE_PROCESS_BLOCKS = describeBlocks(DEFAULT_PROCESS_BLOCK_ORDER);

export function projectMessageProcessBlocks(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedMessageProcessBlocks {
  if (!placements) return DEFAULT_MESSAGE_PROCESS_BLOCKS;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === MESSAGE_PROCESS_BLOCKS_REGION);
  if (!bucket?.entries?.length) return DEFAULT_MESSAGE_PROCESS_BLOCKS;

  const visById = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visById.set(entry.id, entry.visibility);
  }
  if (!visById.size) return DEFAULT_MESSAGE_PROCESS_BLOCKS;

  const fullOrder = orderPlacementGroup(DEFAULT_PROCESS_BLOCK_ORDER, visById);
  const order = fullOrder.filter((id) => {
    // Host-protected guard: answer-body can NEVER be hidden.
    if (id === MESSAGE_ANSWER_BODY) return true;
    return visById.get(id) !== "hidden";
  });

  return DEFAULT_PROCESS_BLOCK_ORDER.every((id, index) => id === order[index])
    ? DEFAULT_MESSAGE_PROCESS_BLOCKS : describeBlocks(order);
}

/**
 * Projects the governed `core/message.background-activity` fold switch (#36137):
 * - `"hidden"` → `true` (default folded)
 * - `"pinned"` → `false` (expanded in full)
 * - absent / unsupported / older Hub → `undefined` (callers fall back to `assistant.main_background_folded`).
 */
export function projectBackgroundActivityFolded(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor = "regular",
): boolean | undefined {
  if (!placements) return undefined;
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor)).find(
    (item) => item.region_id === MESSAGE_PROCESS_BLOCKS_REGION,
  );
  const entry = bucket?.entries?.find(
    (item) => item.id === MESSAGE_BACKGROUND_ACTIVITY && item.binding?.hosts.includes("web"),
  );
  if (entry?.visibility === "hidden") return true;
  if (entry?.visibility === "pinned") return false;
  return undefined;
}
