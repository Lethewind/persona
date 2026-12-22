// @vitest-environment jsdom
// Full View shares Single pane's terminal Appearance and displays the current renderer in the gear menu.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FullView } from "./full";

const view: FullView = {
  ready: true,
  renderer: "webgl",
  rendererFellBack: false,
  status: "live",
  note: "",
  cols: 80,
  rows: 24,
  control: "active",
  mods: { ctrl: "off", alt: "off", shift: "off" },
  selection: false,
  find: null,
  palette: null,
  failedToStart: false,
  uploading: null,
  dropping: false,
  elsewhere: null,
};

const feedMocks = vi.hoisted(() => ({
  subscribe: vi.fn(() => () => {}),
  claim: vi.fn(),
  yield: vi.fn(),
}));

vi.mock("./full-registry", () => ({
  acquireFeed: () => ({
    fresh: false,
    feed: {
      subscribe: feedMocks.subscribe,
      snapshot: () => view,
      claim: feedMocks.claim,
      yield: feedMocks.yield,
      focus() {},
      reconnect() {},
      hasSelection: () => false,
      driving: true,
    },
  }),
  releaseFeed: () => {},
}));

import { t } from "../../../i18n";
import { KeptPanelShownContext } from "../../KeptPanelShown";
import { FullTerminal } from "./FullTerminal";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let slot: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  localStorage.setItem("persona.terminal.keyBar", "0");
  host = document.body.appendChild(document.createElement("div"));
  slot = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  localStorage.clear();
});

describe("Full view's gear", () => {
  it("shows the active renderer and applies Appearance to the terminal", () => {
    act(() => root.render(<FullTerminal mid="m1" sid="s1" cwd="" slot={slot} live delay={0} onFallback={() => {}} onFailed={() => {}} />));
    const gear = slot.querySelector<HTMLButtonElement>(`button[aria-label="${t("terminal-full.settings")}"]`);
    expect(gear).not.toBeNull();
    act(() => gear!.click());
    const menu = document.querySelector(`[role="dialog"][aria-label="${t("terminal-full.settings")}"]`)!;
    expect(menu).not.toBeNull();
    expect(menu.querySelectorAll('[role="radiogroup"]')).toHaveLength(1);
    expect(menu.querySelector('[role="radiogroup"]')?.getAttribute("aria-label")).toBe(t("session-terminal-terminaloptions.appearance"));
    expect(menu.querySelectorAll('[role="switch"], input')).toHaveLength(0);
    const renderer = menu.querySelector('[data-terminal-renderer="webgl"]')!;
    expect(renderer.textContent).toContain(t("session-terminal-terminaloptions.renderer_webgl"));
    expect(renderer.querySelector("button")).toBeNull(); // the renderer graduated: nothing to open in Labs (#36568)
    const dark = menu.querySelector<HTMLButtonElement>(`[role="radio"][aria-label="${t("session-terminal-terminaloptions.appearance_dark")}"]`)!;
    act(() => dark.click());
    expect(localStorage.getItem("persona.terminal.appearance")).toBe("dark");
    // the screen box takes the scheme
    expect(host.querySelector('[data-terminal-scheme="dark"]')).not.toBeNull();
    act(() => gear!.click());
    expect(document.querySelector('[role="dialog"]')).toBeNull();
  });

  it("pauses subscriptions and yields the feed synchronously when KeptPanelShownContext hides it", () => {
    const render = (shown: boolean) =>
      act(() =>
        root.render(
          <KeptPanelShownContext.Provider value={shown}>
            <FullTerminal mid="m1" sid="s1" cwd="" slot={slot} live delay={0} onFallback={() => {}} onFailed={() => {}} />
          </KeptPanelShownContext.Provider>,
        ),
      );
    render(true);
    expect(feedMocks.subscribe).toHaveBeenCalledTimes(1);
    expect(feedMocks.claim).toHaveBeenCalledTimes(1);
    expect(feedMocks.yield).toHaveBeenCalledTimes(0);

    render(false);
    expect(feedMocks.yield).toHaveBeenCalledTimes(1);
    expect(slot.childElementCount).toBe(0);

    render(true);
    expect(feedMocks.subscribe).toHaveBeenCalledTimes(2);
    expect(feedMocks.claim).toHaveBeenCalledTimes(2);
  });
});
