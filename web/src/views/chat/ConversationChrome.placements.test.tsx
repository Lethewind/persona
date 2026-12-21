// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import { Composer } from "../shell/chat/Composer";
import {
  CONVERSATION_CHROME_REGION,
  CONVERSATION_GOAL_BAR,
  CONVERSATION_NAV_RAIL,
  CONVERSATION_PINNED_ANCHOR_BAR,
  CONVERSATION_QUEUE_STRIP,
  CONVERSATION_RELATION_BAR,
  CONVERSATION_RUNNING_STATUS_BAR,
  CONVERSATION_TOPICS_BAR,
  DEFAULT_CONVERSATION_CHROME,
  projectConversationChrome,
} from "./conversation-chrome-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };

function webEntry(id: string, visibility: UIPlacementVisibility): UIPlacementEntry {
  return { id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } };
}

function makeChromeSnapshot(overrides: UIPlacementEntry[] = []): PublicPlacements {
  const baselineEntries = [
    webEntry(CONVERSATION_NAV_RAIL, "pinned"),
    webEntry(CONVERSATION_RELATION_BAR, "pinned"),
    webEntry(CONVERSATION_TOPICS_BAR, "pinned"),
    webEntry(CONVERSATION_PINNED_ANCHOR_BAR, "pinned"),
    webEntry(CONVERSATION_GOAL_BAR, "pinned"),
    webEntry(CONVERSATION_RUNNING_STATUS_BAR, "pinned"),
    webEntry(CONVERSATION_QUEUE_STRIP, "pinned"),
  ];
  const region_id = uIPlacementRegionID(CONVERSATION_CHROME_REGION);
  return {
    layout: {
      owner,
      revision: uIPlacementRevision("rev-chrome-1"),
      baseline: [{ scope: uIPlacementScope("global"), region_id, entries: baselineEntries }],
      overrides: overrides.length
        ? [{ scope: uIPlacementScope("web:regular"), region_id, entries: overrides }]
        : [],
    },
    recommendation: {
      digest: "digest-chrome",
      baseline: [{ scope: uIPlacementScope("global"), region_id, entries: baselineEntries }],
    },
  };
}

describe("core/conversation.chrome placements (#28869 Phase 8-2)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("defaults the 7 chrome slots to shown across cold start, new install, upgrade, and old hub", () => {
    expect(DEFAULT_CONVERSATION_CHROME).toEqual({
      showNavRail: true,
      showRelationBar: true,
      showTopicsBar: true,
      showPinnedAnchorBar: true,
      showGoalBar: true,
      showRunningStatusBar: true,
      showQueueStrip: true,
    });
    // Cold start / placements not fetched yet
    expect(projectConversationChrome(undefined, "regular")).toEqual(DEFAULT_CONVERSATION_CHROME);
    // Fresh install
    expect(projectConversationChrome(makeChromeSnapshot(), "regular")).toEqual(DEFAULT_CONVERSATION_CHROME);
    // Older Hub with empty chrome region
    const emptyHub: PublicPlacements = {
      layout: { owner, revision: uIPlacementRevision("rev-old"), baseline: [], overrides: [] },
      recommendation: { digest: "digest-old", baseline: [] },
    };
    expect(projectConversationChrome(emptyHub, "regular")).toEqual(DEFAULT_CONVERSATION_CHROME);
  });

  it("ignores a historical core/conversation.leader-timeline override left in an old layout (#35466)", () => {
    // Old hubs/accounts may still carry a pinned or hidden leader-timeline entry. The leaf is retired and the bar is
    // gone, so the stale entry must neither throw nor change any live chrome slot.
    const stalePinned = webEntry("core/conversation.leader-timeline", "pinned");
    const snap = makeChromeSnapshot([stalePinned]);
    expect(projectConversationChrome(snap, "regular")).toEqual(DEFAULT_CONVERSATION_CHROME);

    const region_id = uIPlacementRegionID(CONVERSATION_CHROME_REGION);
    const legacyOnly: PublicPlacements = {
      layout: {
        owner,
        revision: uIPlacementRevision("rev-legacy"),
        baseline: [{ scope: uIPlacementScope("global"), region_id, entries: [stalePinned] }],
        overrides: [],
      },
      recommendation: { digest: "digest-legacy", baseline: [] },
    };
    expect(projectConversationChrome(legacyOnly, "regular")).toEqual(DEFAULT_CONVERSATION_CHROME);
  });

  it("hides each of the 7 existing chrome slots independently when overridden to hidden", () => {
    const snap = makeChromeSnapshot([
      { id: uIPlacementID(CONVERSATION_NAV_RAIL), visibility: "hidden" },
      { id: uIPlacementID(CONVERSATION_RELATION_BAR), visibility: "hidden" },
      { id: uIPlacementID(CONVERSATION_TOPICS_BAR), visibility: "hidden" },
      { id: uIPlacementID(CONVERSATION_PINNED_ANCHOR_BAR), visibility: "hidden" },
      { id: uIPlacementID(CONVERSATION_GOAL_BAR), visibility: "hidden" },
      { id: uIPlacementID(CONVERSATION_RUNNING_STATUS_BAR), visibility: "hidden" },
      { id: uIPlacementID(CONVERSATION_QUEUE_STRIP), visibility: "hidden" },
    ]);
    expect(projectConversationChrome(snap, "regular")).toEqual({
      showNavRail: false,
      showRelationBar: false,
      showTopicsBar: false,
      showPinnedAnchorBar: false,
      showGoalBar: false,
      showRunningStatusBar: false,
      showQueueStrip: false,
    });
    expect(projectConversationChrome(snap, "compact")).toEqual(DEFAULT_CONVERSATION_CHROME);
  });

  it("keeps Composer's own Stop button rendered and clickable when RunningStatusBar is hidden", async () => {
    const chrome = projectConversationChrome(
      makeChromeSnapshot([{ id: uIPlacementID(CONVERSATION_RUNNING_STATUS_BAR), visibility: "hidden" }]),
      "regular",
    );
    expect(chrome.showRunningStatusBar).toBe(false);

    const onStop = vi.fn();
    await act(async () => {
      root.render(
        <Composer
          draftKey="m1/s-stop"
          placeholder="Message…"
          working
          onStop={onStop}
          onSend={async () => true}
        />,
      );
    });

    const stopBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-stop"]');
    expect(stopBtn).not.toBeNull();
    act(() => stopBtn!.click());
    expect(onStop).toHaveBeenCalledTimes(1);
  });
});
