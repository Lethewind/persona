// @vitest-environment jsdom
// The sidebar folds (#2524): to a rail of icons with its button or ⌘⌥B / Ctrl+Alt+B (kept across reloads), and each of
// its blocks under its title: Pages, Agents, and the groups inside Agents, each fold kept in this browser.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// the feature modules (the health page is one: docs/web/web.md "Modules")
import { MODULES } from "../modules";
// jsdom has no matchMedia (the sidebar's modules read it when they load) and no ResizeObserver (its highlight)
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { COLLAPSED_KEY, getLayout, setSidebarCollapsed, useLayout } from "../lib/layout";
import { setAllFolded } from "../lib/sidebar-api";
import { getHiddenNavPages, setNavPageHidden } from "../lib/sidebar-display";
import { adoptSidebarOmitted, getSidebarPrefs, setPageGroup, setPageShown } from "../lib/sidebar-pages";
import { addPageGroup } from "../lib/sidebar-page-more";
import { startRoute } from "../lib/start-page";
import { getState, refresh, reset } from "../lib/store";
import type { AssistantInfo, Session } from "../lib/types";
import { eventChord, getBindings, matchShortcut } from "../lib/shortcuts";
import { checkBinding } from "../lib/shortcut-catalog";
import { useShortcuts } from "../lib/use-shortcuts";
import { initI18n, t } from "../i18n";
import { NavGrid, Sidebar, SidebarRail, useNavPages } from "./shell/navigation/Sidebar";
import { checkedGrouping, groupingRadios, listMenuButton, sortRadios } from "./sidebar-grouping.testkit";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const button = (name: string) => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.getAttribute("aria-label") === name || b.textContent?.trim() === name);
const sectionBody = (title: string) => button(title)!.closest(".mt-1, .mt-3")!.querySelector("[inert], .flex.flex-col") as HTMLElement;
/** Closes an open menu (Escape). */
const closeHeadMenu = async () => {
  act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await flush();
};
/** A hub with an assistant whose one other chat makes the "Persona 对话" section. */
const withAssistant = async () => {
  const conv = (id: string, title: string): Session => ({ machine_id: "hub", session_id: id, title, cwd: "/", status: "idle", state: "idle", assistant: true });
  const assistant: AssistantInfo = { machine_id: "hub", main: "main", conversations: [conv("main", "Persona"), conv("c1", "整理周报")] };
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const body = new URL(url, "http://x").pathname === "/api/v1/assistant" ? assistant : {};
    return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
  }));
  await act(() => refresh());
};
/** A hub with one computer and one working agent, so the Agents list has a group (the fold-all button needs one, #6447). */
const withAgent = async () => {
  const agent: Session = { machine_id: "mac", session_id: "s1", title: "改发布脚本", cwd: "/code/a", status: "working", state: "working" };
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const path = new URL(url, "http://x").pathname;
    const body = path === "/api/v1/sessions" ? { sessions: [agent] } : path === "/api/v1/machines" ? { machines: [{ id: "mac", name: "工作电脑", online: true }] } : {};
    return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
  }));
  await refresh();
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
  adoptSidebarOmitted([]);
  vi.unstubAllGlobals();
});

describe("folding the whole sidebar", () => {
  it("has a button at the top that folds it to the rail and keeps that", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const fold = button("收起侧边栏")!;
    expect(fold.getAttribute("aria-expanded")).toBe("true");
    expect(fold.title).toContain("Ctrl+Alt+B");
    act(() => fold.click());
    expect(getLayout().sidebarCollapsed).toBe(true);
    expect(localStorage.getItem(COLLAPSED_KEY)).toBe("1");
  });

  it("the rail keeps the daily pages as icons, the others behind its More, and its own way back", async () => {
    act(() => root.render(<SidebarRail route={{ name: "settings" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const links = [...host.querySelectorAll("nav a")].map((a) => a.getAttribute("aria-label"));
    expect(links).toEqual(expect.arrayContaining(["总览", "收件箱", "待办"]));
    // the pages used now and then wait under More, folded as in the open sidebar: no icons of their own
    for (const name of ["定时任务", "知识库", "资源", "设置"]) expect(host.querySelector(`a[aria-label="${name}"]`)).toBeNull();
    // the main chat stands above the pages, in the open sidebar's order
    const main = host.querySelector<HTMLAnchorElement>('a[aria-label="主对话"]')!;
    expect(main.closest("nav")).toBeNull();
    expect(main.compareDocumentPosition(host.querySelector("nav")!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(host.textContent).toBe(""); // icons only: no labels, no numbers
    // the rail's More lists them
    const more = host.querySelector<HTMLButtonElement>('nav button[aria-haspopup="menu"]')!;
    act(() => more.click());
    await flush();
    const rows = [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].map((r) => r.textContent);
    expect(rows).toEqual(expect.arrayContaining(["定时任务", "知识库", "资源", "设置"]));
    await closeHeadMenu();
    const open = button("展开侧边栏")!;
    expect(open.getAttribute("aria-expanded")).toBe("false");
    setSidebarCollapsed(true);
    act(() => open.click());
    expect(getLayout().sidebarCollapsed).toBe(false);
  });

  it("omits duplicate collapse, search bar, and top rail buttons when MacBayTools hosts them (#17136)", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} hideCollapse />));
    await flush();
    expect(button("收起侧边栏")).toBeUndefined();
    expect([...host.querySelectorAll("button")].find((b) => b.textContent?.includes("搜索会话"))).toBeUndefined();

    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} hideCollapse />));
    await flush();
    expect(button("展开侧边栏")).toBeUndefined();
    expect(host.querySelector("[data-rail-top-controls]")).toBeNull();
  });
});

describe("the focus across a fold (web usability audit item 23)", () => {
  // as App.tsx draws the column: the rail in place of the sidebar, so the button pressed is taken away
  function Column({ shortcuts = false }: { shortcuts?: boolean }) {
    const folded = useLayout().sidebarCollapsed;
    return (
      <div data-sidebar-column>
        {shortcuts && <Keys />}
        {folded ? <SidebarRail route={{ name: "todos" }} onSearch={() => {}} onNewAgent={() => {}} /> : <Sidebar route={{ name: "todos" }} onSearch={() => {}} onNewAgent={() => {}} />}
      </div>
    );
  }
  function Keys() {
    useShortcuts({ route: { name: "todos" }, narrow: false, toggleDrawer: () => {} });
    return null;
  }

  it("moves to the expand button after folding by the keyboard, and back to collapse after opening", async () => {
    act(() => root.render(<Column />));
    await flush();
    const fold = button("收起侧边栏")!;
    fold.focus();
    act(() => fold.click()); // Enter and Space on a focused button click it
    expect(getLayout().sidebarCollapsed).toBe(true);
    expect(document.activeElement).toBe(button("展开侧边栏"));
    act(() => button("展开侧边栏")!.click());
    expect(getLayout().sidebarCollapsed).toBe(false);
    expect(document.activeElement).toBe(button("收起侧边栏"));
  });

  it("takes no focus when the button was not focused (Safari doesn't focus a clicked button)", async () => {
    act(() => root.render(<Column />));
    await flush();
    act(() => button("收起侧边栏")!.click());
    expect(getLayout().sidebarCollapsed).toBe(true);
    expect(document.activeElement).toBe(document.body);
  });

  it("keeps the focus in the column when the shortcut folds it from a row inside", async () => {
    act(() => root.render(<Column shortcuts />));
    await flush();
    host.querySelector<HTMLAnchorElement>('a[href="/todos"]')!.focus();
    act(() => void dispatchEvent(new KeyboardEvent("keydown", { key: "b", code: "KeyB", ctrlKey: true, altKey: true, bubbles: true, cancelable: true })));
    expect(getLayout().sidebarCollapsed).toBe(true);
    expect(document.activeElement).toBe(button("展开侧边栏"));
  });
});

describe("localized page names in the drawer and desktop sidebar (#3579)", { timeout: 30_000 }, () => {
// the health module, when this run has it (the core-only lane, #13932, runs with no module)
  const HEALTH = MODULES.some((m) => m.id === "health");
  // without it the same pages less Health
  const withHealth = <T,>(xs: readonly T[]) => (HEALTH ? [...xs] : xs.filter((_, i) => i !== 2));
  const locales = [
    { lang: "en", full: ["Overview", "Inbox", "Health", "Scheduled tasks", "Knowledge", "Resources"], short: ["Home", "Inbox", "Health", "Tasks", "KB", "Resources"] },
    { lang: "ja", full: ["概要", "受信トレイ", "ヘルスケア", "定期タスク", "ナレッジ", "リソース"], short: ["概要", "受信", "健康", "定期", "ナレッジ", "リソース"] },
    { lang: "zh-Hans", full: ["总览", "收件箱", "健康", "定时任务", "知识库", "资源"], short: ["总览", "收件箱", "健康", "定时任务", "知识库", "资源"] },
  ].map((l) => ({ ...l, full: withHealth(l.full), short: withHealth(l.short) }));
  const paths = withHealth(["/overview", "/inbox", "/health", "/routines", "/kb", "/machines"]);
  const pageLink = (path: string) => host.querySelector<HTMLAnchorElement>(`a[href="${path}"]`)!;
  function DrawerPages() {
    const { all } = useNavPages();
    return <NavGrid pages={all} activeKey="home" go={() => () => {}} />;
  }

  afterEach(() => initI18n("zh-Hans"), 30_000);

  it("masks entries in the list, groups and More without changing routes, modules or saved destinations", async () => {
    Object.assign(getState(), { conn: "online", features: ["navigation_sidebar_visibility_v1"] });
    const group = addPageGroup([""], "Work");
    setPageGroup("kb", group);
    setPageShown("routines", false);
    setNavPageHidden("home", true);
    const original = getSidebarPrefs();
    const moduleRoute = startRoute("health");
    if (HEALTH) expect(moduleRoute).not.toBeNull();
    history.replaceState(null, "", "/inbox");
    act(() => root.render(<Sidebar route={{ name: "inbox" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const more = host.querySelector<HTMLButtonElement>('[data-page-group="more"] button')!;
    act(() => more.click());
    await flush();
    expect(pageLink("/inbox").getAttribute("aria-current")).toBe("page");
    expect(pageLink("/kb").closest("[data-page-group]")?.getAttribute("data-page-group")).toBe(group);
    expect(pageLink("/routines").closest("[data-page-group]")?.getAttribute("data-page-group")).toBe("more");
    expect(pageLink("/overview")).not.toBeNull();
    act(() => adoptSidebarOmitted(["home", "inbox", "knowledge", "schedules", "token_usage", "health", "settings"]));
    await flush();
    for (const path of paths) expect(pageLink(path)).toBeNull();
    expect(pageLink("/settings")).not.toBeNull();
    expect(location.pathname).toBe("/inbox");
    expect(startRoute("inbox")).toEqual({ name: "inbox" });
    expect(startRoute("health")).toEqual(moduleRoute);
    expect(getSidebarPrefs()).toBe(original);
    expect([...getHiddenNavPages()]).toEqual(["home"]);
    act(() => root.render(<DrawerPages />));
    await flush();
    for (const path of paths) expect(pageLink(path)).not.toBeNull();
    act(() => root.render(<Sidebar route={{ name: "inbox" }} onSearch={() => {}} onNewAgent={() => {}} />));
    act(() => adoptSidebarOmitted([]));
    await flush();
    expect(pageLink("/overview")).not.toBeNull();
    expect(pageLink("/inbox").getAttribute("aria-current")).toBe("page");
    expect(pageLink("/kb").closest("[data-page-group]")?.getAttribute("data-page-group")).toBe(group);
    expect(pageLink("/routines").closest("[data-page-group]")?.getAttribute("data-page-group")).toBe("more");
  });

  it.each(locales)("uses short visible names and full accessible names in $lang", async ({ lang, full, short }) => {
    await initI18n(lang);
    act(() => root.render(<DrawerPages />));
    await flush();
    paths.forEach((path, i) => {
      const link = pageLink(path);
      expect(link.textContent).toBe(short[i]);
      expect(link.title).toBe(full[i]);
      expect(link.getAttribute("aria-label")).toBe(full[i]);
      expect(link.getAttribute("aria-current")).toBe(i === 0 ? "page" : null);
    });
  });

  // every page is a row of the page list under its full name (the short ones are the drawer's grid's), and an icon on the
  // rail named in full
  it.each(locales)("lists the pages by their full names on the desktop and on the icon rail in $lang", async ({ lang, full }) => {
    await initI18n(lang);
    // More open, so the pages waiting under it (Health, Scheduled tasks, Knowledge, Resources) are drawn too, in the list
    // and on the rail
    localStorage.setItem("fold:pages:more", "0");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    paths.forEach((path, i) => {
      const link = pageLink(path);
      expect(link.closest("[data-page-list]")).not.toBeNull();
      expect(link.textContent).toBe(full[i]);
      expect(link.getAttribute("aria-current")).toBe(i === 0 ? "page" : null);
    });

    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    paths.forEach((path, i) => {
      const link = pageLink(path);
      expect(link.textContent).toBe("");
      expect(link.title).toBe(full[i]);
      expect(link.getAttribute("aria-label")).toBe(full[i]);
      expect(link.getAttribute("aria-current")).toBe(i === 0 ? "page" : null);
    });
  });
});

describe("the shortcut", () => {
  function Shell({ narrow, toggleDrawer }: { narrow: boolean; toggleDrawer: () => void }) {
    useShortcuts({ route: { name: "home" }, narrow, toggleDrawer });
    return null;
  }
  const press = () => dispatchEvent(new KeyboardEvent("keydown", { key: "b", code: "KeyB", ctrlKey: true, altKey: true, bubbles: true, cancelable: true }));

  it("is Mod+Alt+B: Mod+B is already the right panel's, Mod+Shift+B the browser's", () => {
    const b = getBindings();
    expect(b["left-sidebar"]).toBe("Mod+Alt+B");
    expect(b["right-panel"]).toBe("Mod+B");
    expect(checkBinding("left-sidebar", { mod: true, alt: false, shift: false, key: "B" }, b, "other")).toMatchObject({ ok: false, reason: "conflict", with: "right-panel" });
    expect(checkBinding("left-sidebar", { mod: true, alt: false, shift: true, key: "B" }, b, "other")).toMatchObject({ ok: false, reason: "reserved" });
    const ev = { key: "b", code: "KeyB", ctrlKey: true, metaKey: false, altKey: true, shiftKey: false };
    expect(eventChord(ev, "other")?.mod).toBe(true);
    expect(matchShortcut(ev, b, "other")?.def.id).toBe("left-sidebar");
    expect(matchShortcut({ ...ev, ctrlKey: false, metaKey: true }, b, "mac")?.def.id).toBe("left-sidebar");
  });

  it("folds and opens the column on a wide screen, kept in this browser", () => {
    const drawer = vi.fn();
    act(() => root.render(<Shell narrow={false} toggleDrawer={drawer} />));
    press();
    expect(getLayout().sidebarCollapsed).toBe(true);
    expect(localStorage.getItem(COLLAPSED_KEY)).toBe("1");
    press();
    expect(getLayout().sidebarCollapsed).toBe(false);
    expect(drawer).not.toHaveBeenCalled();
  });

  it("still opens and closes the drawer on a narrow screen, folding nothing", () => {
    const drawer = vi.fn();
    act(() => root.render(<Shell narrow toggleDrawer={drawer} />));
    press();
    expect(drawer).toHaveBeenCalledTimes(1);
    expect(getLayout().sidebarCollapsed).toBe(false);
  });
});

describe("folding a block of the sidebar", () => {
  it("keeps the Hub notice in the sidebar footer outside the page list and every fold", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => Response.json(
      String(url).endsWith("/hub/update") ? { state: "building" } : {},
    )));
    const onNavigate = vi.fn();
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} onNavigate={onNavigate} />));
    await flush();
    await act(() => vi.dynamicImportSettled());
    const sidebar = host.querySelector("[data-sidebar-root]")!;
    const scroller = host.querySelector("[data-sidebar-scroller]")!;
    const notice = host.querySelector('[data-testid="hub-notice"]')!;
    expect(host.querySelector('a[href="/settings"]')).toBeNull();
    // anchored in the sidebar footer, outside the scroller, page list, groups, and agents
    expect(notice).not.toBeNull();
    expect(notice.closest("[data-sidebar-root]")).toBe(sidebar);
    expect(notice.closest("[data-sidebar-scroller]")).toBeNull();
    expect(notice.closest("[data-page-list]")).toBeNull();
    expect(notice.closest("[data-page-group]")).toBeNull();
    expect(notice.closest("[data-sidebar-agents]")).toBeNull();
    expect(scroller.compareDocumentPosition(notice) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(host.querySelectorAll('[data-testid="hub-notice"]')).toHaveLength(1);
    const fold = button("Agents")!;
    act(() => fold.click());
    expect(notice.closest("[inert]")).toBeNull();
    act(() => fold.click());
    expect(notice.closest("[inert]")).toBeNull();
    act(() => notice.querySelector("button")!.click());
    expect(location.pathname + location.search).toBe("/settings?tab=hub");
    expect(onNavigate).toHaveBeenCalledOnce();
  });

  it("places the narrow drawer Hub notice in the sidebar footer instead of inside NavGrid", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => Response.json(
      String(url).endsWith("/hub/update") ? { state: "building" } : {},
    )));
    const originalMatchMedia = window.matchMedia;
    window.matchMedia = ((query: string) => ({
      matches: query === "(max-width: 1023px)",
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    })) as typeof window.matchMedia;
    try {
      const onNavigate = vi.fn();
      act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} onNavigate={onNavigate} />));
      await flush();
      await act(() => vi.dynamicImportSettled());
      const sidebar = host.querySelector("[data-sidebar-root]")!;
      const scroller = host.querySelector("[data-sidebar-scroller]")!;
      const notice = host.querySelector('[data-testid="hub-notice"]')!;
      expect(notice).not.toBeNull();
      expect(notice.closest("[data-sidebar-root]")).toBe(sidebar);
      expect(notice.closest("[data-sidebar-scroller]")).toBeNull();
      expect(notice.closest("nav")).toBeNull();
      expect(scroller.compareDocumentPosition(notice) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(host.querySelectorAll('[data-testid="hub-notice"]')).toHaveLength(1);
      act(() => notice.querySelector("button")!.click());
      expect(location.pathname + location.search).toBe("/settings?tab=hub");
      expect(onNavigate).toHaveBeenCalledOnce();
    } finally {
      window.matchMedia = originalMatchMedia;
    }
  });

  it("folds「Persona 对话」under its title and keeps it, the head's main chat staying", async () => {
    await withAssistant();
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const title = button("Persona 对话")!;
    expect(title.getAttribute("aria-expanded")).toBe("true");
    act(() => title.click());
    expect(title.getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem("fold:persona")).toBe("1");
    expect(sectionBody("Persona 对话").hasAttribute("inert")).toBe(true);
    // the main chat stays in the head above it
    const main = host.querySelector('a[aria-description="Persona 主对话"]')!;
    expect(main).not.toBeNull();
    expect(main.closest("[inert]")).toBeNull();
  });

  it("gives a section and its chevron the same fold tokens in both directions", async () => {
    await withAssistant();
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const title = button("Persona 对话")!;
    const section = title.closest(".mt-1, .mt-3")!;
    const fold = [...section.children].find((el) => el.classList.contains("grid")) as HTMLElement;
    const chevron = title.querySelector("svg")!;
    expect(fold.classList.contains("fold-open")).toBe(true);
    expect(chevron.classList.contains("fold-open")).toBe(true);
    expect(fold.style.opacity).toBe("1");

    act(() => title.click());
    expect(fold.classList.contains("fold-close")).toBe(true);
    expect(chevron.classList.contains("fold-close")).toBe(true);
    expect(fold.style.opacity).toBe("1");
  });

  it("folds the whole Agents block,「+」 staying on its title", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const title = button("Agents")!;
    act(() => title.click());
    expect(title.getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem("fold:agents")).toBe("1");
    expect(button("新建 Agent")).toBeDefined();
  });

  it("offers the groupings in one menu above the quick filter, 按待办 first and the default (#2812)", async () => {
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    // the groupings are a section of the title row's ⋯ since #22669 (a button naming the current one before), under
    // their heading, the current one checked
    expect(host.querySelector('[role="radiogroup"][aria-label="Agent 分组"]')).toBeNull();
    expect(host.querySelector('button[aria-haspopup="menu"][aria-label^="Agent 分组"]')).toBeNull();
    expect(await checkedGrouping(host)).toBe("按待办");
    const menu = listMenuButton(host)!;
    expect(menu.closest("[data-sidebar-agents-controls]")).not.toBeNull();
    act(() => menu.click());
    expect(menu.getAttribute("aria-expanded")).toBe("true");
    expect(document.body.querySelector('[role="menu"]')!.textContent).toContain("Agent 分组");
    const choices = groupingRadios();
    expect(choices.map((b) => b.textContent)).toEqual(["按待办", "按机器", "按仓库", "按项目", "按状态"]);
    expect(choices.map((b) => b.getAttribute("aria-checked"))).toEqual(["true", "false", "false", "false", "false"]);
    act(() => choices[1].click());
    await flush();
    expect(localStorage.getItem("persona.agentGrouping")).toBe("machine");
    expect(document.body.querySelector('[role="menu"]')).toBeNull();
    expect(await checkedGrouping(host)).toBe("按机器");
  });

  it("keeps a grouping chosen before", async () => {
    localStorage.setItem("persona.agentGrouping", "state");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    // the ⋯'s checked grouping since #22669 (the title row's button named it before)
    expect(await checkedGrouping(host)).toBe("按状态");
  });

  it("starts as it was left, the page list having no fold of its own (an old 页面 fold is not read)", async () => {
    localStorage.setItem("fold:pages", "1");
    localStorage.setItem("fold:agents", "1");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(button("页面")).toBeUndefined();
    const list = host.querySelector<HTMLElement>("[data-page-list]")!;
    expect(list.closest("[inert]")).toBeNull();
    expect(list.querySelector('a[href="/overview"]')).not.toBeNull();
    expect(button("Agents")!.getAttribute("aria-expanded")).toBe("false");
  });

  it("leaves Agents open when every group folds (its title stays to read), and the page list and its groups as they were", async () => {
    // More opened by hand
    localStorage.setItem("fold:pages:more", "0");
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    act(() => setAllFolded(true));
    expect(button("Agents")!.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem("fold:agents")).toBeNull();
    const list = host.querySelector<HTMLElement>("[data-page-list]")!;
    expect(list.closest("[inert]")).toBeNull();
    expect(list.querySelector('a[href="/overview"]')).not.toBeNull();
    expect(localStorage.getItem("fold:pages:more")).toBe("0");
    for (const heading of list.querySelectorAll("[data-page-group] > button[aria-expanded]")) expect(heading.getAttribute("aria-expanded")).toBe("true");
  });
});

describe("ordering the Agents list (#11801)", () => {
  it("ignores the old per-browser activity sort key: the ⋯ menu's Sort starts on priority, the hub's default (#18750)", async () => {
    localStorage.setItem("persona.agentSort", "updated");
    await withAgent();
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-sidebar-agents-controls] button[aria-label="Agent 列表选项"]')!.click());
    // the Filter and fold all lead the ⋯ (2026-12-02), then the grouping (#22669) and its sorts
    expect([...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].slice(0, 2).map((r) => r.textContent)).toEqual(["筛选", "全部折叠"]);
    const sorts = sortRadios();
    expect(sorts.map((r) => r.textContent)).toEqual(["智能优先", "优先级", "最近更新", "固定顺序"]);
    expect(sorts.map((r) => r.getAttribute("aria-checked"))).toEqual(["false", "true", "false", "false"]);
  });
});

describe("the Agents ⋯'s fold-all row (#3027, #6447)", () => {
  it("opens with 全部展开 the spaces folded by hand, and leaves the other blocks", async () => {
    localStorage.setItem("fold:space:mac/a", "1");
    localStorage.setItem("persona.agentGrouping", "machine");
    await withAgent();
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    // a row of the ⋯ since 2026-12-02: opens the ⋯ and returns it
    const fold = async () => {
      act(() => host.querySelector<HTMLButtonElement>("[data-sidebar-agents-controls] [data-testid=agents-list-menu]")!.click());
      await flush();
      return [...document.body.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')].find((r) => r.textContent === "全部折叠" || r.textContent === "全部展开")!;
    };
    let row = await fold();
    if (row.textContent === "全部折叠") {
      act(() => row.click());
      await flush();
      row = await fold();
    }
    expect(row.textContent).toBe("全部展开");
    act(() => row.click());
    await flush();
    expect(localStorage.getItem("fold:space:mac/a")).toBe("0");
    expect(localStorage.getItem("fold:persona")).toBeNull();
    expect(button("Agents")!.getAttribute("aria-expanded")).toBe("true");
  });
});

describe("the main conversation: Persona chats' first row, pinned (the owner, 2026-12-01; was the head's home icon, #10544)", () => {
  const conv = (id: string, title: string): Session => ({ machine_id: "hub", session_id: id, title, cwd: "/", status: "idle", state: "idle", assistant: true, pending_interactions: id === "main" ? 2 : 0 });
  const assistant: AssistantInfo = { machine_id: "hub", main: "main", leaders: ["c1"], conversations: [conv("main", "Persona"), conv("c1", "整理周报")] };
  const block = (title: string) => button(title)!.closest(".mt-1, .mt-3") as HTMLElement;
  const mainRow = () => host.querySelector<HTMLAnchorElement>('a[aria-description="Persona 主对话"]')!;
  const load = async () => {
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const body = new URL(url, "http://x").pathname === "/api/v1/assistant" ? assistant : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));
    await act(() => refresh());
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
  };

  it("offers New chat in「Persona 对话」, not above the main chat, and an icon in the rail, only with an assistant (#3231)", async () => {
    const newChats = () => [...host.querySelectorAll<HTMLAnchorElement>('a[href="/persona/new"]')];
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(newChats()).toEqual([]);
    await load();
    // one entry: the compose icon at the end of the Persona chats title, as on the phone's sidebar, folded or not; not a row
    expect(newChats()).toHaveLength(1);
    const icon = newChats()[0];
    expect(icon.textContent).toBe("");
    expect(icon.getAttribute("aria-label")).toBe("新对话");
    expect(icon.getAttribute("title")).toBe("新对话");
    expect(icon.closest(".group\\/sec")).not.toBeNull();
    expect(block("Persona 对话").contains(icon)).toBe(true);
    const chatRows = [...block("Persona 对话").querySelectorAll("a")];
    expect(chatRows.some((a) => a.textContent?.includes("整理周报"))).toBe(true);
    const all = [...host.querySelectorAll("a")];
    // the title's New chat, then the main chat as the section's first row
    expect(all.indexOf(mainRow())).toBeGreaterThan(all.indexOf(icon));
    // not inside the main chat's row
    expect(mainRow().parentElement!.contains(icon)).toBe(false);
    act(() => button("Persona 对话")!.click());
    await flush();
    expect(newChats().filter((a) => !a.closest("[inert]"))).toHaveLength(1);
    act(() => button("Persona 对话")!.click());
    await flush();
    // the open new chat page lights the icon
    act(() => root.render(<Sidebar route={{ name: "persona-new" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(newChats()[0].getAttribute("aria-current")).toBe("page");
    act(() => root.render(<SidebarRail route={{ name: "persona-new" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(newChats()[0].getAttribute("aria-label")).toBe("新对话");
    expect(newChats()[0].getAttribute("aria-current")).toBe("page");
  });

  it("is Persona chats' first row, pinned under its title, with its pending count, and not in the head", async () => {
    await load();
    // not in the head beside the assistant's menu and search any more
    const search = button("搜索会话")!;
    expect(search.parentElement!.contains(mainRow())).toBe(false);
    // Persona chats' first row, before the other conversations
    const section = block("Persona 对话");
    expect(section.contains(mainRow())).toBe(true);
    const rows = [...section.querySelectorAll<HTMLAnchorElement>("a")].filter((a) => a.getAttribute("href") !== "/persona/new");
    expect(rows[0]).toBe(mainRow());
    expect(rows.slice(1).some((a) => a.textContent?.includes("整理周报"))).toBe(true);
    // the pages come before it
    expect(host.querySelector('a[href="/overview"]')!.compareDocumentPosition(mainRow()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // a row: its name, then its pending count, in its name too
    expect(mainRow().textContent).toBe("主对话2");
    expect(mainRow().getAttribute("data-main-waiting")).toBe("2");
    expect(mainRow().getAttribute("aria-label")).toBe(t("sidebar.main_waiting_badge_title", { count: 2 }));
    expect(mainRow().title).toContain("主对话");
    expect(host.querySelectorAll('a[aria-description="Persona 主对话"]')).toHaveLength(1);
    expect(host.querySelector('a[href="/persona/main"]')).toBeNull();
    // the menu key (Shift+F10) opens the conversation's menu on it
    act(() => void mainRow().dispatchEvent(new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true, cancelable: true })));
    await act(() => vi.dynamicImportSettled());
    await flush();
    expect(document.body.querySelector('[role="menu"]')).not.toBeNull();
  });

  it("stays on show however「Persona 对话」and Agents are folded", async () => {
    await load();
    act(() => button("Persona 对话")!.click());
    act(() => button("Agents")!.click());
    expect(mainRow()).not.toBeNull();
    expect(mainRow().closest("[inert]")).toBeNull();
  });

  it("is drawn while the first load is out, before the hub answers", async () => {
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>(() => {})));
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(mainRow()).not.toBeNull();
    expect(mainRow().compareDocumentPosition(host.querySelector("[data-sidebar-rows] a")!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
});
