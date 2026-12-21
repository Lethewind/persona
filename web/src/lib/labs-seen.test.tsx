// @vitest-environment jsdom
// Regression for the #35626 review: experiments that have settled out of Labs into a registered advanced
// destination (display_placement === "advanced") must not keep the Labs unread dot alive, and must not be
// written into the visit's seen-remnant list.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { LABS_CATALOG } from "./labs-catalog";
import { useHasUnseenLabs } from "./labs-seen";
import { resetManagerChoice, setRosterDefault } from "./manager-choice";
import { resetRoster } from "./managers";
import { reset as resetStore, getState } from "./store";
import type { FeatureDecision } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function decision(id: string, display_placement: "labs" | "advanced", settings_target: string): FeatureDecision {
  return { id, stage: "beta", effective: false, source: "channel", cost: "none", display_placement, settings_target };
}

const SETTLED: FeatureDecision[] = [
  decision("sidebar_keep_place", "advanced", "appearance.sidebar-keep-place"),
  decision("agents_highlights", "advanced", "agents.highlights"),
];
const OPEN: FeatureDecision[] = [
  decision("sidebar_keep_place", "labs", "appearance.sidebar-keep-place"),
  decision("agents_highlights", "labs", "agents.highlights"),
];

// Every catalog lab except the two windowed trials is already seen, so the dot can only come from those two.
const seenExceptWindowed = LABS_CATALOG.filter(
  (id) => id !== "sidebar_keep_place" && id !== "agents_highlights",
);

function DotHarness() {
  const unseen = useHasUnseenLabs();
  return <div data-labs-unseen={unseen ? "1" : "0"} />;
}

beforeEach(() => {
  localStorage.clear();
  setRosterDefault("assistant");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetStore();
  resetRoster();
  resetManagerChoice();
  localStorage.clear();
});

function seed(features: FeatureDecision[] | undefined) {
  resetStore();
  Object.assign(getState(), {
    labsSeen: seenExceptWindowed,
    assistant: {
      machine_id: "m1",
      manager: "assistant",
      conversations: [],
      agents_highlights: false,
      sidebar_keep_place: null,
      ...(features ? { features } : {}),
    },
  });
}

describe("useHasUnseenLabs settlement lifecycle (#35626 review)", () => {
  it("is false once both windowed trials settle into advanced Settings", async () => {
    seed(SETTLED);
    await act(async () => root.render(<DotHarness />));
    expect(host.querySelector("[data-labs-unseen]")?.getAttribute("data-labs-unseen")).toBe("0");
  });

  it("is true while the same trials are still presented in Labs", async () => {
    seed(OPEN);
    await act(async () => root.render(<DotHarness />));
    expect(host.querySelector("[data-labs-unseen]")?.getAttribute("data-labs-unseen")).toBe("1");
  });

  it("is true for an older hub without the placement projection", async () => {
    seed(undefined);
    await act(async () => root.render(<DotHarness />));
    expect(host.querySelector("[data-labs-unseen]")?.getAttribute("data-labs-unseen")).toBe("1");
  });
});
