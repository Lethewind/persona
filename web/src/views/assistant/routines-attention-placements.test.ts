import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  projectRoutinesAttention,
  routinesAttentionPlacementBinding,
  SCHEDULES_ATTENTION_DISCUSS_MAIN,
  SCHEDULES_ATTENTION_MARK_HANDLED,
  SCHEDULES_ATTENTION_MARK_SEEN,
  SCHEDULES_ATTENTION_OPEN_CHAT,
  SCHEDULES_ATTENTION_REGION,
  SCHEDULES_ATTENTION_TOGGLE_QUIET,
} from "./routines-attention-placements";

const makePlacements = (
  entries: { id: string; visibility?: "pinned" | "more" | "hidden"; hosts?: ("web" | "ios")[] }[],
): PublicPlacements => {
  const bucket = {
    scope: "global",
    region_id: SCHEDULES_ATTENTION_REGION,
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

describe("routines-attention-placements (#24004)", () => {
  it("declares every entry hidden by default", () => {
    for (const entry of Object.values(routinesAttentionPlacementBinding.entries)) {
      expect(entry.defaultVisibility).toBe("hidden");
    }
  });

  it("preserves capability-gated exposure on real UpgradeBaseline hubs without this region, and respects single-entry overrides and non-web bindings", () => {
    const allTrue = {
      showOpenChat: true,
      showDiscussMain: true,
      showMarkHandled: true,
      showMarkSeen: true,
      showToggleQuiet: true,
    };
    expect(projectRoutinesAttention(undefined, "regular")).toEqual(allTrue);

    // Exact server UpgradeBaseline() shape: layout.baseline seeds only core/conversation.header,
    // while recommendation.baseline lists core/schedules.attention entries hidden by default.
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
          region_id: SCHEDULES_ATTENTION_REGION,
          entries: [
            { id: SCHEDULES_ATTENTION_OPEN_CHAT, visibility: "hidden", binding: { hosts: ["web"] } },
            { id: SCHEDULES_ATTENTION_DISCUSS_MAIN, visibility: "hidden", binding: { hosts: ["web"] } },
            { id: SCHEDULES_ATTENTION_MARK_HANDLED, visibility: "hidden", binding: { hosts: ["web"] } },
            { id: SCHEDULES_ATTENTION_MARK_SEEN, visibility: "hidden", binding: { hosts: ["web"] } },
            { id: SCHEDULES_ATTENTION_TOGGLE_QUIET, visibility: "hidden", binding: { hosts: ["web"] } },
          ],
        }],
      },
    } as unknown as PublicPlacements;
    expect(projectRoutinesAttention(upgradeBaseline, "regular")).toEqual(allTrue);

    // Explicit full hidden bucket hides every entry.
    expect(projectRoutinesAttention(makePlacements([
      { id: SCHEDULES_ATTENTION_OPEN_CHAT, visibility: "hidden" },
      { id: SCHEDULES_ATTENTION_DISCUSS_MAIN, visibility: "hidden" },
      { id: SCHEDULES_ATTENTION_MARK_HANDLED, visibility: "hidden" },
      { id: SCHEDULES_ATTENTION_MARK_SEEN, visibility: "hidden" },
      { id: SCHEDULES_ATTENTION_TOGGLE_QUIET, visibility: "hidden" },
    ]), "regular")).toEqual({
      showOpenChat: false,
      showDiscussMain: false,
      showMarkHandled: false,
      showMarkSeen: false,
      showToggleQuiet: false,
    });

    // Overriding one entry hidden leaves un-overridden siblings intact, while non-web bindings hide only that entry.
    expect(projectRoutinesAttention(makePlacements([
      { id: SCHEDULES_ATTENTION_OPEN_CHAT, visibility: "pinned", hosts: ["ios"] },
      { id: SCHEDULES_ATTENTION_DISCUSS_MAIN, visibility: "hidden" },
      { id: SCHEDULES_ATTENTION_MARK_SEEN, visibility: "more" },
    ]), "regular")).toEqual({
      showOpenChat: false,
      showDiscussMain: false,
      showMarkHandled: true,
      showMarkSeen: true,
      showToggleQuiet: true,
    });

    expect(projectRoutinesAttention(makePlacements([
      { id: SCHEDULES_ATTENTION_OPEN_CHAT, visibility: "pinned" },
      { id: SCHEDULES_ATTENTION_DISCUSS_MAIN, visibility: "pinned" },
      { id: SCHEDULES_ATTENTION_MARK_HANDLED, visibility: "pinned" },
      { id: SCHEDULES_ATTENTION_MARK_SEEN, visibility: "pinned" },
      { id: SCHEDULES_ATTENTION_TOGGLE_QUIET, visibility: "pinned" },
    ]), "compact")).toEqual(allTrue);
  });
});
