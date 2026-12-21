// @vitest-environment jsdom
// The sidebar's pages as arranged in Settings › General › Sidebar pages: the order, the list and More, the defaults for new pages.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { adoptSidebarPrefs, arrangePages, arrangeSections, clearPageGroup, EXTENSION_CAP, getSidebarPrefs, ordered, parsePrefs, resetSidebarPrefs, setPageGroup, setPageShown, TOP_PAGES, type SidebarPrefs } from "./sidebar-pages";
import { inList, movePage, setPageOrder, showTurnedOnPage } from "./sidebar-page-more";

const NONE: SidebarPrefs = { order: [], shown: [], hidden: [] };
const pages = (...ks: string[]) => ks.map((k) => ({ k }));
const keys = (ps: { k: string }[]) => ps.map((p) => p.k);

beforeEach(() => localStorage.clear());
afterEach(() => {
  vi.restoreAllMocks();
  resetSidebarPrefs();
});

describe("ordered", () => {
  it("keeps the default order when nothing was chosen", () => {
    expect(ordered(["home", "inbox", "settings"], [])).toEqual(["home", "inbox", "settings"]);
  });
  it("follows the user's order and drops pages that are gone", () => {
    expect(ordered(["home", "inbox", "kb", "settings"], ["kb", "gone", "home"])).toEqual(["inbox", "kb", "home", "settings"]);
  });
  it("puts a page the order does not know right before the one that follows it by default", () => {
    // a new extension's page comes before Settings by default, wherever the user moved the others
    expect(ordered(["home", "kb", "p:new", "settings"], ["kb", "home", "settings"])).toEqual(["kb", "home", "p:new", "settings"]);
    expect(ordered(["fresh", "home", "settings"], ["settings", "home"])).toEqual(["settings", "fresh", "home"]);
    // last by default: last
    expect(ordered(["home", "settings", "late"], ["settings", "home"])).toEqual(["settings", "home", "late"]);
  });
});

describe("inList", () => {
  const WORK = { id: "workbench", title: "工作台" };
  it("keeps Dashboards in the list beside grouped extension pages: the hub put its key in shown on the first Keep (#15017)", () => {
    const ext = ["p:example-today/today", "p:example-quota/quota", "p:example-gateway/usage"];
    const all = [
      { k: "home" },
      { k: "inbox" },
      ...ext.map((k) => ({ k, group: WORK })),
      { k: "p:-pages/index" },
      { k: "p:-pages/pg_3f9a1c0d5e7b2a41" },
      { k: "settings" },
    ];
    // nothing chosen by anyone: ungrouped Dashboards pages and Settings wait under More
    expect(arrangePages(all, NONE).more.map((p) => p.k)).toEqual(["p:-pages/index", "p:-pages/pg_3f9a1c0d5e7b2a41", "settings"]);
    // the navigation record's shown, as the hub writes it on the first Keep and on a pin: those stay in the list, and the
    // cap counts them first, so the extensions' later grouped pages wait under More instead
    const kept = { ...NONE, shown: ["p:-pages/index", "p:-pages/pg_3f9a1c0d5e7b2a41"] };
    const { shown, more } = arrangePages(all, kept);
    expect(keys(shown)).toEqual(["home", "inbox", ext[0], "p:-pages/index", "p:-pages/pg_3f9a1c0d5e7b2a41"]);
    expect(keys(more)).toEqual([ext[1], ext[2], "settings"]);
    // only the index kept: it and two of the three grouped extension pages
    expect(keys(arrangePages(all.filter((p) => !p.k.includes("pg_")), { ...NONE, shown: ["p:-pages/index"] }).shown)).toEqual(["home", "inbox", ext[0], ext[1], "p:-pages/index"]);
  });
  it("lists TOP_PAGES and grouped extension pages up to EXTENSION_CAP; secondary built-ins, Settings, and ungrouped extensions wait under 更多", () => {
    expect([...TOP_PAGES]).toEqual(["home", "inbox", "todos"]);
    const grouped = Array.from({ length: EXTENSION_CAP + 2 }, (_, i) => ({ k: `p:e${i}/page`, group: WORK }));
    const listed = inList([{ k: "home" }, { k: "inbox" }, { k: "todos" }, { k: "routines" }, { k: "kb" }, { k: "machines" }, { k: "p:plain/page" }, ...grouped, { k: "settings" }], NONE);
    expect(listed.has("home") && listed.has("inbox") && listed.has("todos")).toBe(true);
    // a page that is one by itself: Tasks and Personal To-dos in To-dos' place (#24893); without the mark they wait
    const split = inList([{ k: "home" }, { k: "inbox" }, { k: "tasks", top: true }, { k: "personal-todos", modulePage: true, top: true }, { k: "routines" }], NONE);
    expect([...split]).toEqual(["home", "inbox", "tasks", "personal-todos"]);
    expect([...inList([{ k: "tasks" }, { k: "personal-todos" }], NONE)]).toEqual([]);
    for (const k of ["routines", "kb", "machines", "p:plain/page", "settings"]) expect(listed.has(k), k).toBe(false);
    expect(grouped.map((p) => p.k).filter((k) => listed.has(k))).toEqual(grouped.slice(0, EXTENSION_CAP).map((p) => p.k));
  });
  it("follows the user's choices over the defaults, and the cap counts the extension pages shown by choice", () => {
    const all = [
      { k: "home" },
      { k: "p:a/x", group: WORK },
      { k: "p:b/x", group: WORK },
      { k: "p:c/x", group: WORK },
      { k: "p:d/x", group: WORK },
      { k: "settings" },
    ];
    const listed = inList(all, { order: [], shown: ["p:d/x"], hidden: ["home", "p:a/x"] });
    // p:d is shown by choice (1), then p:b and p:c fill the cap of 3 by default
    expect([...listed]).toEqual(["p:b/x", "p:c/x", "p:d/x"]);
    expect(listed.has("home")).toBe(false);
    expect(listed.has("p:a/x")).toBe(false);
    expect(listed.has("settings")).toBe(false);
  });
  it("treats Settings like any other non-top page, respects valid group assignments, and lets hidden override them", () => {
    expect(inList(["home", "settings"], NONE).has("settings")).toBe(false);
    expect(inList(["home", "settings"], { order: [], shown: ["settings"], hidden: [] }).has("settings")).toBe(true);
    expect(inList(["home", "settings"], { order: [], shown: [], hidden: [], assign: { settings: "" } }).has("settings")).toBe(true);
    expect(inList(["home", "settings"], { order: [], shown: [], hidden: ["settings"], assign: { settings: "" } }).has("settings")).toBe(false);
    // stale group id falls back to default (More for non-top pages)
    expect(inList(["home", "kb"], { order: [], shown: [], hidden: [], assign: { kb: "u:gone" } }).has("kb")).toBe(false);
  });
});

describe("arrangePages", () => {
  it("keeps an unchosen Core page out of every surface, even when ordered or marked top", () => {
    const catalog = [{ k: "home" }, { k: "future", top: true }, { k: "optional" }, { k: "p:-pages/future" }, { k: "module", modulePage: true }, { k: "settings" }];
    for (const prefs of [NONE, parsePrefs('{"order":["future","home"],"hidden":["inbox"]}')]) {
      const plan = arrangePages(catalog, prefs);
      expect(keys(plan.shown)).toEqual(["home"]);
      expect(keys(plan.more)).toEqual(["module", "settings"]);
      expect(plan.keys).toEqual(["home", "module", "settings"]);
    }
    adoptSidebarPrefs({ shown: ["optional"], hidden: ["future"] });
    expect(keys(arrangePages(catalog, getSidebarPrefs()).more)).toEqual(["future", "module", "settings"]);
    const masked = arrangeSections(catalog, getSidebarPrefs(), new Set(["optional", "settings", "future"]));
    expect(masked.keys).toEqual(["home", "module", "settings"]);
    expect(keys(masked.more)).toEqual(["module", "settings"]);
    resetSidebarPrefs();
    expect(arrangePages(catalog, getSidebarPrefs()).keys).toEqual(masked.keys);
  });

  it("accepts an explicit group placement from a legacy hub", () => {
    const prefs = parsePrefs('{"assign":{"future":""}}');
    expect(keys(arrangePages(pages("future"), prefs).shown)).toEqual(["future"]);
  });

  it("ignores a legacy hide-More choice, keeping its pages under More and hiding More only when empty", () => {
    const prefs = parsePrefs(JSON.stringify({ order: [], shown: ["kb", "settings"], hidden: ["inbox", "health"], more: false }));
    const arranged = arrangePages(pages("home", "inbox", "health", "kb", "settings"), prefs);
    expect(keys(arranged.shown)).toEqual(["home", "kb", "settings"]);
    expect(keys(arranged.more)).toEqual(["inbox", "health"]);
    expect(arrangePages(pages("home", "kb", "settings"), prefs).more).toEqual([]);
  });

  it("splits into the list and 更多, both in the user's order", () => {
    const { shown, more } = arrangePages([...pages("home", "inbox"), { k: "health", modulePage: true }, ...pages("kb", "settings")], { order: ["kb", "home"], shown: ["kb"], hidden: ["inbox"] });
    expect(keys(shown)).toEqual(["kb", "home"]);
    expect(keys(more)).toEqual(["inbox", "health", "settings"]);
  });
});

describe("the stored choices", () => {
  it("reads back what was set, and a broken value is none", () => {
    setPageShown("health", false);
    setPageShown("p:a/x", true);
    setPageOrder(["kb", "home"]);
    expect(getSidebarPrefs()).toEqual({ order: ["kb", "home"], shown: ["p:a/x"], hidden: ["health"] });
    setPageShown("health", true);
    expect(getSidebarPrefs().hidden).toEqual([]);
    expect(getSidebarPrefs().shown).toEqual(["p:a/x", "health"]);
    expect(parsePrefs("{not json")).toEqual(NONE);
    expect(parsePrefs(JSON.stringify({ order: [1, "home"], shown: "x" }))).toEqual({ order: ["home"], shown: [], hidden: [] });
  });
  it("keeps an explicit More choice even when it is the only saved preference", () => {
    adoptSidebarPrefs({ ...NONE, more: false });
    expect(parsePrefs(localStorage.getItem("sidebar.pages"))).toEqual({ ...NONE, more: false });
    expect(parsePrefs('{"order":[],"shown":[],"hidden":[],"more":"no"}')).toEqual(NONE);
    resetSidebarPrefs();
    expect(getSidebarPrefs()).not.toHaveProperty("more");
  });

  it("shows and hides 设置 like any other page", () => {
    setPageShown("settings", true);
    expect(getSidebarPrefs()).toEqual({ order: [], shown: ["settings"], hidden: [] });
    setPageShown("settings", false);
    expect(getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: ["settings"] });
  });
  it("clears a prior hide for a page moved into a group while keeping other hides", () => {
    setPageShown("kb", false);
    setPageShown("inbox", false);
    setPageGroup("kb", "u:work");
    expect(getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: ["inbox"], assign: { kb: "u:work" } });
  });
  it("moves a page one place, and stops at the ends", () => {
    movePage(["home", "inbox", "kb"], "kb", -1);
    expect(getSidebarPrefs().order).toEqual(["home", "kb", "inbox"]);
    movePage(["home", "kb", "inbox"], "home", -1);
    expect(getSidebarPrefs().order).toEqual(["home", "kb", "inbox"]);
  });
  it("keeps hide, reorder, unhide, and reset in memory while storage writes fail", () => {
    const setItem = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("storage blocked"); });
    const removeItem = vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => { throw new Error("storage blocked"); });
    setPageShown("health", false);
    expect(getSidebarPrefs().hidden).toEqual(["health"]);
    setPageOrder(["kb", "home"]);
    expect(getSidebarPrefs().order).toEqual(["kb", "home"]);
    setPageShown("health", true);
    expect(getSidebarPrefs().hidden).toEqual([]);
    expect(getSidebarPrefs().shown).toContain("health");
    resetSidebarPrefs();
    expect(getSidebarPrefs()).toEqual(NONE);

    setItem.mockRestore();
    removeItem.mockRestore();
    setPageShown("health", false);
    expect(getSidebarPrefs().hidden).toEqual(["health"]);
    expect(parsePrefs(localStorage.getItem("sidebar.pages")).hidden).toEqual(["health"]);
  });

  it("resets to the defaults", () => {
    setPageShown("health", false);
    resetSidebarPrefs();
    expect(getSidebarPrefs()).toEqual(NONE);
    expect(localStorage.getItem("sidebar.pages")).toBeNull();
  });
});

describe("a page turned on in Settings (the owner, 2026-12-01)", () => {
  it("goes in the list on top, where the user sees it", () => {
    showTurnedOnPage("messages");
    expect(getSidebarPrefs().shown).toEqual(["messages"]);
    showTurnedOnPage("messages");
    expect(getSidebarPrefs().shown).toEqual(["messages"]);
  });

  it("stays where the user put it: under More or in a group", () => {
    setPageShown("starred", false);
    setPageGroup("workspace-board", "u:work");
    showTurnedOnPage("starred");
    showTurnedOnPage("workspace-board");
    expect(getSidebarPrefs()).toMatchObject({ shown: [], hidden: ["starred"], assign: { "workspace-board": "u:work" } });
  });
});

describe("a page taken out of its group", () => {
  it("goes back where the default puts it, the other moves kept", () => {
    setPageGroup("settings", "u:work");
    setPageGroup("kb", "u:work");
    clearPageGroup("settings");
    expect(getSidebarPrefs().assign).toEqual({ kb: "u:work" });
    clearPageGroup("settings");
    expect(getSidebarPrefs().assign).toEqual({ kb: "u:work" });
  });
});
