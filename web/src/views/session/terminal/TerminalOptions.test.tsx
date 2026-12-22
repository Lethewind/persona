// @vitest-environment jsdom
// Terminal settings › Appearance: three choices a screen reader names, Match page until another is picked, and the
// line under the label saying the one chosen. Renderer: what draws this terminal, with the way to Settings › Labs (no
// switch of its own).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { AppearanceRow, RendererRow, TerminalOptions } from "./TerminalOptions";
import type { FeedView, TerminalFeed } from "./feed";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

const radios = () => [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
const checked = () => radios().find((r) => r.getAttribute("aria-checked") === "true")?.getAttribute("aria-label");

describe("Appearance in Terminal settings", () => {
  it("offers Match page, Light and Dark, Match page chosen", () => {
    act(() => root.render(<AppearanceRow />));
    expect(host.querySelector('[role="radiogroup"]')?.getAttribute("aria-label")).toBe(t("session-terminal-terminaloptions.appearance"));
    expect(radios().map((r) => r.getAttribute("aria-label"))).toEqual([
      t("session-terminal-terminaloptions.appearance_page"),
      t("session-terminal-terminaloptions.appearance_light"),
      t("session-terminal-terminaloptions.appearance_dark"),
    ]);
    expect(checked()).toBe(t("session-terminal-terminaloptions.appearance_page"));
    expect(host.textContent).toContain(t("session-terminal-terminaloptions.appearance_hint_page"));
  });

  it("keeps a choice in this browser and can go back to Match page", () => {
    act(() => root.render(<AppearanceRow />));
    act(() => radios()[2].click());
    expect(localStorage.getItem("persona.terminal.appearance")).toBe("dark");
    expect(checked()).toBe(t("session-terminal-terminaloptions.appearance_dark"));
    expect(host.textContent).toContain(t("session-terminal-terminaloptions.appearance_hint_dark"));
    act(() => radios()[0].click());
    expect(localStorage.getItem("persona.terminal.appearance")).toBeNull();
    expect(checked()).toBe(t("session-terminal-terminaloptions.appearance_page"));
  });
});

describe("Renderer in Terminal settings", () => {
  it.each([
    [{ renderer: "standard", rendererFellBack: false }, "session-terminal-terminaloptions.renderer_standard"],
    [{ renderer: "webgl", rendererFellBack: false }, "session-terminal-terminaloptions.renderer_webgl"],
    [{ renderer: "standard", rendererFellBack: true }, "session-terminal-terminaloptions.renderer_fell_back"],
  ] as const)("says what draws this terminal (%o) and has no switch", (v, line) => {
    act(() => root.render(<RendererRow v={v} />));
    expect(host.textContent).toContain(t("session-terminal-terminaloptions.renderer"));
    expect(host.textContent).toContain(t(line));
    expect(host.querySelector('[role="switch"]')).toBeNull();
  });

  it("offers no way to Labs: the renderer choice graduated (#36568)", () => {
    act(() => root.render(<RendererRow v={{ renderer: "webgl", rendererFellBack: false }} />));
    expect(host.querySelector("button")).toBeNull();
    expect(host.textContent).not.toContain(t("settings-nav.tab_labs"));
  });
});

describe("Mouse in Terminal settings", () => {
  it("lists Select locally first as the default and switches to Send to program", () => {
    const anchor = document.createElement("button");
    document.body.append(anchor);
    const setMouse = vi.fn();
    const feed = { setMouse, setWrap: vi.fn(), setFontSize: vi.fn(), setCursorStyle: vi.fn(), setCursorBlink: vi.fn() } as unknown as TerminalFeed;
    const v = {
      typing: true,
      control: "active",
      wrap: false,
      fontSize: 13,
      mouse: "local",
      cursorStyle: "block",
      cursorBlink: true,
      renderer: "standard",
      rendererFellBack: false,
    } as unknown as FeedView;

    act(() =>
      root.render(
        <TerminalOptions
          anchor={anchor}
          feed={feed}
          v={v}
          keyBar={false}
          onKeyBar={() => {}}
          onEditShortcuts={() => {}}
          onClose={() => {}}
        />,
      ),
    );

    const group = document.querySelector(`[role="radiogroup"][aria-label="${t("terminal-mouse.label")}"]`)!;
    const options = [...group.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(options.map((b) => b.textContent)).toEqual([t("terminal-mouse.mode_local"), t("terminal-mouse.mode_program")]);
    expect(options[0].getAttribute("aria-checked")).toBe("true");
    expect(options[1].getAttribute("aria-checked")).toBe("false");
    expect(document.body.textContent).toContain(t("terminal-mouse.hint_local"));

    act(() => options[1].click());
    expect(setMouse).toHaveBeenCalledWith("program");
    anchor.remove();
  });
});
