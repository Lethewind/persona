// @vitest-environment jsdom
// The sidebar's pages are dragged in the sidebar itself (#24252) with a mouse, a trackpad or a pen: onto another page a
// page lands beside it, in that page's group (the top, a group, More), and onto a group's heading it goes first there;
// each drop is one change sent to the hub. The page's menu does the same for the keyboard and screen readers (Move up /
// Move down), and resets the arrangement once there is one.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  // a precise pointer (a mouse): the rows drag
  window.matchMedia = ((query: string) => ({ matches: query === "(any-pointer: fine)", media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { setSidebarCollapsed } from "../lib/layout";
import { getSidebarPrefs, resetSidebarPrefs } from "../lib/sidebar-pages";
import { setPageOrder } from "../lib/sidebar-page-more";
import { reset } from "../lib/store";
import { Sidebar } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let fetchMock: ReturnType<typeof vi.fn>;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const list = () => host.querySelector<HTMLElement>("[data-page-list]")!;
/** The keys of the pages on top (in no group) and under More, as drawn. */
const topKeys = () => [...list().querySelectorAll<HTMLElement>("[data-page-row]")].filter((r) => !r.closest("[data-page-group]")).map((r) => r.dataset.pageRow);
const moreKeys = () => [...list().querySelectorAll<HTMLElement>('[data-page-group="more"] [data-page-row]')].map((r) => r.dataset.pageRow);
const rowOf = (k: string) => list().querySelector<HTMLElement>(`[data-page-row="${k}"]`)!;
/** The PUTs of the arrangement to the hub. */
const navigationPuts = () => fetchMock.mock.calls.filter(([url, init]) => String(url).includes("/navigation") && (init as RequestInit | undefined)?.method === "PUT");
const menuItem = (text: string) => [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].find((el) => el.textContent?.trim() === text);

/** A drag event as the browser fires it, with the pointer `y` px into the target (jsdom's boxes are empty: 0 is the
 *  upper half, 1 the lower). */
function drag(type: string, el: Element, y = 0) {
  const e = new Event(type, { bubbles: true, cancelable: true });
  Object.defineProperty(e, "dataTransfer", { value: { effectAllowed: "", dropEffect: "", setData() {} } });
  Object.defineProperty(e, "clientY", { value: y });
  act(() => void el.dispatchEvent(e));
}

async function render() {
  act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
}

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem("fold:pages:more", "0"); // More open, its rows drawn
  setSidebarCollapsed(false);
  fetchMock = vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } })));
  vi.stubGlobal("fetch", fetchMock);
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetSidebarPrefs();
  vi.unstubAllGlobals();
});

describe("dragging a page in the sidebar", () => {
  it("moves a page from More onto the top, beside the page it is dropped on, in one change", async () => {
    await render();
    expect(topKeys()).toEqual(["home", "inbox", "todos"]);
    expect(moreKeys()).toContain("kb");
    const puts = navigationPuts().length;

    drag("dragstart", rowOf("kb"));
    drag("dragover", rowOf("inbox"), 0);
    expect(rowOf("inbox").querySelector("[data-page-drop-line]")).not.toBeNull();
    drag("drop", rowOf("inbox"), 0);
    drag("dragend", rowOf("kb"));
    await flush();

    expect(topKeys()).toEqual(["home", "kb", "inbox", "todos"]);
    expect(moreKeys()).not.toContain("kb");
    expect(list().querySelector("[data-page-drop-line]")).toBeNull();
    expect(navigationPuts().length - puts).toBe(1);
  });

  it("reorders within a group, after the page when dropped on its lower half", async () => {
    await render();
    drag("dragstart", rowOf("home"));
    drag("dragover", rowOf("todos"), 1);
    drag("drop", rowOf("todos"), 1);
    await flush();
    expect(topKeys()).toEqual(["inbox", "todos", "home"]);
    // a reorder keeps the page's own choices: nothing switched on or off
    expect(getSidebarPrefs().shown).toEqual([]);
    expect(getSidebarPrefs().hidden).toEqual([]);
  });

  it("puts a page dropped on More's heading first under More", async () => {
    await render();
    const heading = list().querySelector<HTMLElement>('[data-page-group="more"] > button')!;
    drag("dragstart", rowOf("inbox"));
    drag("dragover", heading);
    expect(heading.querySelector("[data-page-drop-line]")).not.toBeNull();
    drag("drop", heading);
    await flush();
    expect(topKeys()).toEqual(["home", "todos"]);
    expect(moreKeys()[0]).toBe("inbox");
    expect(getSidebarPrefs().hidden).toEqual(["inbox"]);
  });

  it("lands nothing when the page is dropped where it already is", async () => {
    await render();
    const puts = navigationPuts().length;
    drag("dragstart", rowOf("inbox"));
    drag("dragover", rowOf("inbox"));
    drag("drop", rowOf("inbox"));
    await flush();
    expect(topKeys()).toEqual(["home", "inbox", "todos"]);
    expect(navigationPuts().length).toBe(puts);
  });
});

describe("the page's menu", () => {
  const openMenu = async (k: string) => {
    act(() => void rowOf(k).querySelector("a")!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 })));
    await flush();
  };

  it("moves a page up and down within its group, and not past its ends", async () => {
    await render();
    await openMenu("home");
    expect(menuItem("上移")?.hasAttribute("disabled")).toBe(true);
    expect(menuItem("下移")?.hasAttribute("disabled")).toBe(false);
    act(() => menuItem("下移")!.click());
    await flush();
    expect(topKeys()).toEqual(["inbox", "home", "todos"]);

    await openMenu("home");
    act(() => menuItem("上移")!.click());
    await flush();
    expect(topKeys()).toEqual(["home", "inbox", "todos"]);
  });

  it("offers Reset only once the pages are arranged, and Reset brings the default back", async () => {
    await render();
    await openMenu("inbox");
    expect(menuItem("恢复默认排列")).toBeUndefined();
    act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    await flush();

    act(() => setPageOrder(["todos", "home", "inbox"]));
    await flush();
    expect(topKeys()).toEqual(["todos", "home", "inbox"]);
    await openMenu("inbox");
    act(() => menuItem("恢复默认排列")!.click());
    await flush();
    expect(topKeys()).toEqual(["home", "inbox", "todos"]);
  });
});
