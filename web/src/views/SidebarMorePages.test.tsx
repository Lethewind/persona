// @vitest-environment jsdom
// The pages put away in Settings › General › Sidebar pages wait under More (docs/web/web.md "The sidebar's pages"): a
// fold at the end of the page list, folded until opened and kept open while one of its pages is open. The pages used
// now and then (Scheduled tasks, Knowledge, Machines, Settings) wait there too until the user puts them in the list (the
// owner, 2026-12-01). The rail and the settings list follow the same choices; the rail and a phone's grid keep a More menu.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { setSidebarCollapsed } from "../lib/layout";
import { getSidebarPrefs, resetSidebarPrefs, setPageGroup, setPageShown } from "../lib/sidebar-pages";
import { addPageGroup } from "../lib/sidebar-page-more";
import { reset } from "../lib/store";
import { SidebarPagesGroup } from "./settings/SidebarPages";
import { NavGrid, Sidebar, SidebarRail } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const pageLinks = () => [...host.querySelectorAll<HTMLAnchorElement>("a")].map((a) => a.textContent?.trim() ?? "");
const moreButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("更多"));
/** The names of the pages drawn under the page list's More. */
const moreRows = () => [...host.querySelectorAll<HTMLAnchorElement>('[data-page-list] [data-page-group="more"] a')].map((a) => a.textContent?.trim() ?? "");
const menuRows = () => [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].map((r) => r.textContent ?? "");
const closeMenu = async () => {
  act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await flush();
};
/** The head's assistant menu, opened (its chunk loads on the first click): its rows' text. */
const headMenuRows = async () => {
  act(() => host.querySelector<HTMLElement>("[data-assistant-switcher]")!.click());
  await act(() => vi.dynamicImportSettled());
  await flush();
  const rows = menuRows();
  await closeMenu();
  return rows;
};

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
  reset();
  resetSidebarPrefs();
  vi.unstubAllGlobals();
});

describe("更多 in the sidebar", () => {
  it("is not there while every page is in the list", async () => {
    for (const k of ["routines", "kb", "machines", "review-center", "settings"]) setPageShown(k, true);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(moreButton()).toBeUndefined();
  });

  it.each([["expanded", Sidebar], ["rail", SidebarRail]] as const)("keeps a Settings shortcut outside direct navigation (%s)", async (_layout, SidebarView) => {
    act(() => root.render(<SidebarView route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(await headMenuRows()).toContain("设置");
    act(() => setPageShown("settings", true));
    await flush();
    expect(host.querySelector('a[href="/settings"]:not([tabindex="-1"])')?.closest("[inert]")).toBeNull();
    expect(await headMenuRows()).not.toContain("设置");
    act(() => setPageShown("settings", false));
    await flush();
    expect(await headMenuRows()).toContain("设置");
  });

  it("holds the daily pages put away in a fold at the list's end, folded until opened, and opens to them", async () => {
    setPageShown("inbox", false);
    setPageShown("todos", false);
    setPageShown("kb", false);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const more = moreButton()!;
    expect(more.textContent?.trim()).toBe("更多");
    expect(more.getAttribute("aria-expanded")).toBe("false");
    // the page list's last group
    const group = more.closest<HTMLElement>("[data-page-group]")!;
    expect(group.getAttribute("data-page-group")).toBe("more");
    expect(group.parentElement!.matches("[data-page-list]")).toBe(true);
    expect(group.nextElementSibling).toBeNull();
    // the folded More draws none of its pages; opened, it lists them as rows, and stays open next time
    expect(pageLinks()).not.toContain("收件箱");
    expect(pageLinks()).not.toContain("待办");
    act(() => more.click());
    expect(more.getAttribute("aria-expanded")).toBe("true");
    expect(moreRows()).toEqual(["收件箱", "待办", "外部评审", "定时任务", "知识库", "资源", "设置"]);
    expect(localStorage.getItem("fold:pages:more")).toBe("0");
    // the head's assistant menu lists no pages, only its own Settings row
    const head = await headMenuRows();
    expect(head).toContain("设置");
    expect(head).not.toContain("定时任务");
  });

  it("folds and unfolds as every sidebar group does: its rows glide, its chevron turns on the same timing", async () => {
    setPageShown("inbox", false);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const more = moreButton()!;
    // The grid and chevron use the same direction class.
    const fold = more.closest<HTMLElement>("[data-page-group]")!.querySelector<HTMLElement>(":scope > .grid")!;
    const chevron = more.querySelector<SVGElement>("svg")!;
    expect(fold.style.gridTemplateRows).toBe("0fr");
    act(() => more.click());
    await vi.waitFor(() => expect(fold.style.gridTemplateRows).toBe("1fr"));
    expect(fold.classList.contains("fold-open")).toBe(true);
    expect(chevron.classList.contains("fold-open")).toBe(true);
    act(() => more.click());
    expect(fold.style.gridTemplateRows).toBe("0fr");
    expect(fold.classList.contains("fold-close")).toBe(true);
    expect(chevron.classList.contains("fold-close")).toBe(true);
    // its rows stay while it shuts, so it folds over them instead of snapping to an empty box
    expect(moreRows()).toContain("收件箱");
  });

  it("is open while one of its pages is open, that page's row current, without keeping the fold open", async () => {
    setPageShown("inbox", false);
    act(() => root.render(<Sidebar route={{ name: "inbox" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const more = moreButton()!;
    expect(more.getAttribute("aria-expanded")).toBe("true");
    expect(more.querySelector("span.font-medium")?.textContent).toBe("更多");
    const inbox = host.querySelector<HTMLAnchorElement>('[data-page-group="more"] a[href="/inbox"]')!;
    expect(inbox.textContent?.trim()).toBe("收件箱");
    expect(inbox.getAttribute("aria-current")).toBe("page");
    // opened to show the page, not by the user: the next load starts folded again
    expect(localStorage.getItem("fold:pages:more")).toBeNull();
  });

  it("keeps More available for pages put away in an older arrangement", async () => {
    setPageShown("inbox", false);
    setPageShown("kb", false);
    localStorage.setItem("sidebar.pages", JSON.stringify({ ...getSidebarPrefs(), more: false }));
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(moreButton()).toBeTruthy();
    expect(getSidebarPrefs().more).toBe(false);
    expect(pageLinks()).not.toContain("收件箱");
    act(() => moreButton()!.click());
    await flush();
    expect(moreRows()).toEqual(expect.arrayContaining(["收件箱", "知识库", "设置"]));
  });

  it("is a ⋯ on the rail that lists them", async () => {
    setPageShown("inbox", false);
    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const labels = [...host.querySelectorAll("nav a")].map((a) => a.getAttribute("aria-label"));
    expect(labels).not.toContain("收件箱");
    const more = host.querySelector<HTMLButtonElement>('nav button[aria-haspopup="menu"]')!;
    // Inbox, put away, and the pages used now and then
    expect(more.getAttribute("aria-label")).toBe("更多（6 个页面）");
    act(() => more.click());
    await flush();
    expect(menuRows()).toContain("收件箱");
  });

  it("is a ⋯ in the phone drawer's grid whose pick closes the drawer", async () => {
    const onNavigate = vi.fn();
    const page = (k: string, label: string) => ({ k, to: { name: k } as never, icon: "gear" as const, label });
    act(() => root.render(<NavGrid pages={[page("home", "总览")]} more={[page("kb", "知识库")]} activeKey="home" go={() => () => {}} onNavigate={onNavigate} />));
    act(() => host.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!.click());
    await flush();
    const row = [...document.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]')].find((el) => el.textContent?.includes("知识库"))!;
    act(() => row.click());
    await flush();
    expect(location.pathname).toBe("/kb");
    expect(onNavigate).toHaveBeenCalledTimes(1);
  });
});

describe("设置 › 通用 › 侧栏", () => {
  const sw = (name: string) => host.querySelector<HTMLButtonElement>(`button[role="switch"][aria-label="在侧边栏显示「${name}」"]`)!;
  const rowText = (key: string) => host.querySelector<HTMLLIElement>(`li[data-page="${key}"]`)?.textContent ?? "";
  const topPageLinks = () => [...host.querySelectorAll<HTMLAnchorElement>("[data-page-list] a")].filter((a) => !a.closest("[data-page-group]")).map((a) => a.textContent?.trim() ?? "");

  it("matches the sidebar defaults: TOP_PAGES on, tucked pages and 设置 off (not locked), and toggling stays 100% in sync", async () => {
    act(() => root.render(<><Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} /><SidebarPagesGroup /></>));
    await flush();
    // default top pages are on in Settings and drawn at the top of the sidebar
    for (const [label, key] of [["总览", "home"], ["收件箱", "inbox"], ["待办", "todos"]] as const) {
      expect(sw(label).getAttribute("aria-checked"), label).toBe("true");
      expect(rowText(key), label).toContain("显示在侧边栏");
    }
    expect(topPageLinks()).toEqual(["总览", "收件箱", "待办"]);

    // pages tucked under More by default appear switched off in Settings, including Settings itself (never locked)
    for (const [label, key] of [["外部评审", "review-center"], ["定时任务", "routines"], ["知识库", "kb"], ["资源", "machines"], ["设置", "settings"]] as const) {
      expect(sw(label).getAttribute("aria-checked"), label).toBe("false");
      expect(sw(label).disabled, label).toBe(false);
      expect(rowText(key), label).toContain("位于「更多」中");
    }
    expect(host.textContent).not.toContain("始终显示在侧边栏");
    // a built-in page's line says where it is, not its badge's explanation
    expect(rowText("inbox")).not.toContain("·");

    // turning Knowledge and Settings on moves them directly into the sidebar top list
    act(() => sw("知识库").click());
    act(() => sw("设置").click());
    await flush();
    expect(sw("知识库").getAttribute("aria-checked")).toBe("true");
    expect(rowText("kb")).toContain("显示在侧边栏");
    expect(sw("设置").getAttribute("aria-checked")).toBe("true");
    expect(rowText("settings")).toContain("显示在侧边栏");
    expect(topPageLinks()).toEqual(["总览", "收件箱", "待办", "知识库", "设置"]);

    // turning Settings back off returns it to More, while Settings stays reachable in More and in the head assistant menu
    act(() => sw("设置").click());
    await flush();
    expect(sw("设置").getAttribute("aria-checked")).toBe("false");
    expect(rowText("settings")).toContain("位于「更多」中");
    expect(topPageLinks()).toEqual(["总览", "收件箱", "待办", "知识库"]);
    act(() => moreButton()!.click());
    await flush();
    expect(moreRows()).toContain("设置");
    expect(await headMenuRows()).toContain("设置");
  });

  it("keeps 设置 reachable via More, the rail's More menu, and the assistant menu even when every page is switched off", async () => {
    for (const k of ["home", "inbox", "todos", "review-center", "routines", "kb", "machines", "settings"]) setPageShown(k, false);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(topPageLinks()).toEqual([]);
    // More opens automatically because the current route (home) sits under it
    expect(moreButton()!.getAttribute("aria-expanded")).toBe("true");
    expect(moreRows()).toContain("设置");
    expect(await headMenuRows()).toContain("设置");

    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const railMore = host.querySelector<HTMLButtonElement>('nav button[aria-haspopup="menu"]')!;
    act(() => railMore.click());
    await flush();
    expect(menuRows()).toEqual(expect.arrayContaining(["设置", "整理侧边栏…"]));
    await closeMenu();
  });

  it("lets 设置 and previously hidden pages move between custom groups, Top, and More in sync across Sidebar and Settings", async () => {
    const work = addPageGroup([""], "工作");
    setPageShown("kb", false);
    act(() => root.render(<><Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} /><SidebarPagesGroup /></>));
    await flush();

    // Settings has a group selector now (no longer locked to Pages)
    const settingsSelect = host.querySelector<HTMLSelectElement>('select[aria-label="「设置」所属分组"]')!;
    const kbSelect = host.querySelector<HTMLSelectElement>('select[aria-label="「知识库」所属分组"]')!;
    expect(settingsSelect).not.toBeNull();
    // moving a previously hidden page or Settings into a custom group displays it in that group in both Sidebar and Settings
    act(() => {
      const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
      setter.call(settingsSelect, work);
      settingsSelect.dispatchEvent(new Event("change", { bubbles: true }));
      setter.call(kbSelect, work);
      kbSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    const workLinks = [...host.querySelectorAll<HTMLAnchorElement>(`[data-page-list] [data-page-group="${work}"] a`)].map((a) => a.textContent?.trim());
    expect(workLinks).toEqual(["知识库", "设置"]);
    expect(sw("知识库").getAttribute("aria-checked")).toBe("true");
    expect(sw("设置").getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector(`[data-settings-group="sidebar-pages"] [data-page-group="${work}"] li[data-page="settings"]`)).not.toBeNull();

    // right-click context menu on Settings in the sidebar moves it back to More and syncs Settings
    const settingsRow = host.querySelector<HTMLAnchorElement>(`[data-page-list] [data-page-group="${work}"] a[href="/settings"]`)!;
    act(() => settingsRow.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 20, clientY: 20 })));
    await flush();
    const moveItem = [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].find((el) => el.textContent?.includes("移动到分组"))!;
    act(() => moveItem.click());
    await flush();
    const moreChoice = [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].find((el) => el.textContent?.trim() === "更多")!;
    act(() => moreChoice.click());
    await flush();
    expect(sw("设置").getAttribute("aria-checked")).toBe("false");
    expect(rowText("settings")).toContain("位于「更多」中");
    expect(host.querySelector(`[data-settings-group="sidebar-pages"] [data-page-group=""] li[data-page="settings"]`)).not.toBeNull();
    expect(host.querySelector(`[data-page-list] [data-page-group="${work}"] a[href="/settings"]`)).toBeNull();

    // dragging Settings in Settings › Sidebar pages onto a page in the custom group moves Settings into that group too
    const settingsLi = host.querySelector<HTMLLIElement>('li[data-page="settings"]')!;
    const kbInWorkLi = host.querySelector<HTMLLIElement>(`[data-page-group="${work}"] li[data-page="kb"]`)!;
    const dt = { effectAllowed: "move", setData() {} };
    act(() => {
      const start = new Event("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(start, "dataTransfer", { value: dt });
      settingsLi.dispatchEvent(start);
    });
    await flush();
    act(() => {
      kbInWorkLi.dispatchEvent(new Event("dragover", { bubbles: true, cancelable: true }));
      kbInWorkLi.dispatchEvent(new Event("drop", { bubbles: true, cancelable: true }));
      settingsLi.dispatchEvent(new Event("dragend", { bubbles: true }));
    });
    await flush();
    expect(sw("设置").getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector(`[data-settings-group="sidebar-pages"] [data-page-group="${work}"] li[data-page="settings"]`)).not.toBeNull();
    expect(host.querySelector(`[data-page-list] [data-page-group="${work}"] a[href="/settings"]`)).not.toBeNull();
  });

  it("preserves legacy saved assign:{settings:''} and moves a page with its arrows; 恢复默认 forgets every choice", async () => {
    setPageGroup("settings", "");
    act(() => root.render(<><Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} /><SidebarPagesGroup /></>));
    await flush();
    // legacy saved placement of Settings at top stays shown in both Sidebar and Settings
    expect(sw("设置").getAttribute("aria-checked")).toBe("true");
    expect(topPageLinks()).toContain("设置");

    const order = () => [...host.querySelectorAll("li[data-page]")].map((li) => li.getAttribute("data-page"));
    const first = order()[0]!;
    const second = order()[1]!;
    const down = host.querySelector<HTMLButtonElement>(`li[data-page="${first}"] button[aria-label^="下移"]`)!;
    act(() => down.click());
    expect(order().slice(0, 2)).toEqual([second, first]);
    const reset = [...host.querySelectorAll("button")].find((b) => b.textContent === "恢复默认")!;
    act(() => reset.click());
    await flush();
    expect(order().slice(0, 2)).toEqual([first, second]);
    expect(getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: [] });
    expect(sw("设置").getAttribute("aria-checked")).toBe("false");
    expect(topPageLinks()).not.toContain("设置");
  });

  it("has no hide-More control while keeping put-away pages in the normal list", async () => {
    setPageShown("kb", false);
    act(() => root.render(<SidebarPagesGroup />));
    await flush();
    expect(host.querySelector("[data-sidebar-more]")).toBeNull();
    expect(host.textContent).not.toContain("显示「更多」");
    expect(getSidebarPrefs().hidden).toEqual(["kb"]);
    expect(host.textContent).toContain("位于「更多」中");
  });
});
