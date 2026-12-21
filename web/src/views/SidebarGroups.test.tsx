// @vitest-environment jsdom
// The sidebar's groups (#9071): with none, Pages alone as before (the page list's rows on top, no heading of their own,
// and More, the fold for every other page); a group the user made is a foldable section of its own, after the top rows,
// holding the pages moved to it, in the wide sidebar and in a phone's drawer below its grid.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// the feature modules (the health page is one: docs/web/web.md "Modules")
import { MODULES } from "../modules";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { setSidebarCollapsed } from "../lib/layout";
import { resetSidebarPrefs, setPageGroup } from "../lib/sidebar-pages";
import { addPageGroup } from "../lib/sidebar-page-more";
import { reset } from "../lib/store";
import { Sidebar } from "./shell/navigation/Sidebar";
// the health module, when this run has it (the core-only lane, #13932, runs with no module)
const HEALTH = MODULES.some((m) => m.id === "health");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
/** Every fold's title: the sidebar's sections and the page list's groups. */
const headings = () => [...host.querySelectorAll("[data-sidebar-group-heading] button[aria-expanded], [data-page-group] > button[aria-expanded]")].map((b) => b.textContent?.trim() ?? "");
/** The page list, the names of its top pages (under no heading: the top is Pages), and its groups' ids in order. */
const list = () => host.querySelector<HTMLElement>("[data-page-list]");
const topPages = () => [...(list()?.querySelectorAll("a") ?? [])].filter((a) => !a.closest("[data-page-group]")).map((a) => a.textContent?.trim() ?? "");
const groupIds = () => [...(list()?.querySelectorAll("[data-page-group]") ?? [])].map((g) => g.getAttribute("data-page-group"));
const groupHeading = (title: string) => [...host.querySelectorAll<HTMLElement>("[data-page-group] > button[aria-expanded]")].find((h) => h.textContent?.trim() === title);
const linksUnder = (title: string) => [...(groupHeading(title)?.parentElement?.querySelectorAll("a") ?? [])].map((a) => a.textContent?.trim() ?? "");

beforeEach(() => {
  localStorage.clear();
  setSidebarCollapsed(false);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetSidebarPrefs();
  reset();
  vi.unstubAllGlobals();
});

describe("sidebar groups", () => {
  it("is Pages alone when no group is named", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(list()).not.toBeNull();
    expect(topPages().length).toBeGreaterThan(0);
    expect(headings().filter((h) => h === "页面" || h === "生活")).toEqual([]);
    // no group but More, the fold every other page waits under (when one does)
    expect(groupIds().filter((id) => id !== "more")).toEqual([]);
  });

  it.skipIf(!HEALTH)("draws the user's group after Pages, with the pages moved to it", async () => {
    const life = addPageGroup([""], "生活");
    setPageGroup("health", life);
    setPageGroup("routines", life);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(headings().filter((h) => h === "页面" || h === "生活")).toEqual(["生活"]);
    // the user's group, then More (when any page is left to wait under it)
    expect(groupIds().filter((id) => id !== "more")).toEqual([life]);
    expect(groupIds()[0]).toBe(life);
    expect(linksUnder("生活")).toEqual(["健康", "定时任务"]);
    expect(topPages().length).toBeGreaterThan(0);
    expect(topPages()).not.toContain("健康");
    // after the top pages
    const lastTop = [...list()!.querySelectorAll("a")].filter((a) => !a.closest("[data-page-group]")).at(-1)!;
    expect(lastTop.compareDocumentPosition(groupHeading("生活")!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
});
