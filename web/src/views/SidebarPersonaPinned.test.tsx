// @vitest-environment jsdom
// The sidebar's main chat (#5581): the home icon in the sidebar's head, beside the assistant's menu and search, so it
// stays on screen while the list under it scrolls, and its shortcut (Mod+Alt+P by default, "Open Persona") in its
// tooltip and spoken shortcut, following a rebinding.
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// jsdom has no matchMedia (the sidebar's modules read it when they load) and no ResizeObserver (its highlight)
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { setSidebarCollapsed } from "../lib/layout";
import { reset } from "../lib/store";
import { clearBinding, resetAllBindings, setBinding, setShortcutEnabled } from "../lib/shortcuts-edit";
import { useShortcuts } from "../lib/use-shortcuts";
import { Sidebar, SidebarRail } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const row = () => host.querySelector<HTMLAnchorElement>('a[aria-description="Persona 主对话"]')!;
/** The chord its tooltip shows after its name ("主对话 Ctrl+Alt+P"): null without one. */
const hint = () => row().title.replace(/^主对话 ?/, "") || null;

beforeEach(() => {
  localStorage.clear();
  setSidebarCollapsed(false);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetAllBindings();
  vi.unstubAllGlobals();
});

describe("the main chat in the sidebar's head", () => {
  it("sits in the head above the scrolling list, beside the assistant's menu and search, before the pages", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const list = host.querySelector<HTMLElement>("[data-sidebar-rows]")!;
    // not in the list, so nothing scrolls under it and no sticky box is needed
    expect(list.contains(row())).toBe(false);
    expect(host.querySelector("[data-sidebar-sticky]")).toBeNull();
    expect(row().compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const head = row().parentElement!;
    expect(head.querySelector("[data-assistant-switcher]")).not.toBeNull();
    expect(head.querySelector('button[aria-label="搜索会话"]')).not.toBeNull();
    expect(head.textContent).not.toContain("页面");
    // the pages are the list's first block: its first link is a row of the page list
    expect(list.querySelector("a")!.closest("[data-page-list]")).not.toBeNull();
  });

  it("keeps its selected state and its own hover fill (the gliding highlight is the list's, not the head's)", async () => {
    act(() => root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(row().getAttribute("aria-current")).toBe("page");
    expect(row().classList.contains("bg-hover")).toBe(true);
    expect(row().className).toContain("text-ink");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(row().getAttribute("aria-current")).toBeNull();
    expect(row().className).toContain("hover:bg-hover");
  });

  it("scrolls sidebar rows inside a clipped scroller below the head's main chat and keeps Liquid Glass headers static/transparent (#16663)", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const list = host.querySelector<HTMLElement>("[data-sidebar-rows]")!;
    const scroller = list.querySelector<HTMLElement>(":scope > [data-sidebar-scroller][data-row-scroller]")!;
    expect(scroller).not.toBeNull();
    expect(scroller.contains(row())).toBe(false);
    expect(scroller.className).toMatch(/\boverflow-y-auto\b/);
    expect([...list.children].filter((c) => c.getAttribute("aria-hidden") !== "true")).toEqual([scroller]);

    const css = readFileSync(join(__dirname, "../styles.css"), "utf8");
    expect(css).not.toMatch(/:root\[data-surface-style="liquid-glass"\]\s+\[data-sidebar-rows\]\s*\{[^}]*mask-image/);
    expect(css).toMatch(/:root\[data-surface-style="liquid-glass"\]\s+\[data-app-shell\]\s+:is\(\[data-sidebar-root\],\s*\[data-sidebar-rail\],\s*\[data-sidebar-sticky\]\)\s*\{[^}]*background:\s*transparent/);
    expect(css).toMatch(/:root\[data-surface-style="liquid-glass"\]\s+\.sidebar-group-heading\s*\{[^}]*position:\s*static;\s*[^}]*background:\s*transparent/);
    expect(css).toMatch(/:root\[data-surface-style="liquid-glass"\]\s+\.sidebar-group-heading\[data-edge\]::after\s*\{[^}]*display:\s*none/);
    expect(css).toMatch(/\[data-sidebar-rows\]\s+\.group\\\/row:has\(>\s*button\[aria-haspopup="menu"\]\):hover\b/);
  });
});

describe("the Persona shortcut on the main chat", () => {
  it("shows the default chord, and follows a rebinding, clearing and turning it off", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    // jsdom is not a Mac: Ctrl
    expect(row().title).toBe("主对话 Ctrl+Alt+P");
    expect(hint()).toBe("Ctrl+Alt+P");
    expect(row().getAttribute("aria-keyshortcuts")).toBe("Control+Alt+P");
    act(() => setBinding("persona", "Mod+Shift+Y"));
    expect(hint()).toBe("Ctrl+Shift+Y");
    expect(row().getAttribute("aria-keyshortcuts")).toBe("Control+Shift+Y");
    act(() => setShortcutEnabled("persona", false));
    expect(hint()).toBeNull();
    expect(row().hasAttribute("aria-keyshortcuts")).toBe(false);
    act(() => setShortcutEnabled("persona", true));
    expect(hint()).toBe("Ctrl+Shift+Y");
    act(() => clearBinding("persona"));
    expect(hint()).toBeNull();
    act(() => resetAllBindings());
    expect(hint()).toBe("Ctrl+Alt+P");
  });

  it("is in the folded rail's tooltip too", async () => {
    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const persona = host.querySelector<HTMLAnchorElement>('a[aria-label="主对话"]')!;
    expect(persona.title).toBe("主对话 (Ctrl+Alt+P)");
    act(() => setBinding("persona", "Mod+Shift+Y"));
    expect(persona.title).toBe("主对话 (Ctrl+Shift+Y)");
  });

  it("Ctrl+Alt+P opens the main conversation, as a click on the row does", async () => {
    function Shell() {
      useShortcuts({ route: { name: "home" }, narrow: false, toggleDrawer: () => {} });
      return null;
    }
    act(() => root.render(<Shell />));
    expect(location.pathname).toBe("/overview");
    act(() => void dispatchEvent(new KeyboardEvent("keydown", { key: "p", code: "KeyP", ctrlKey: true, altKey: true, bubbles: true, cancelable: true })));
    expect(location.pathname).toBe("/");
  });

  it("in the narrow drawer it closes the drawer too, also when Persona is already open", async () => {
    const close = vi.fn();
    function Shell() {
      useShortcuts({ route: { name: "persona" }, narrow: true, toggleDrawer: () => {}, closeDrawer: close });
      return null;
    }
    act(() => root.render(<Shell />));
    act(() => void dispatchEvent(new KeyboardEvent("keydown", { key: "p", code: "KeyP", ctrlKey: true, altKey: true, bubbles: true, cancelable: true })));
    expect(location.pathname).toBe("/");
    expect(close).toHaveBeenCalledTimes(1);
  });
});
