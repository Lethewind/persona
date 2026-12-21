// @vitest-environment jsdom
// The sidebar's order keeps a page that is not there now (#24252): a feature module or a Labs page switched off, an
// extension disabled. Reordering the others keeps its saved place, so switched back on it is where the user put it; a page
// that appears for the first time still lands where it would by default. A move is one change for the hub.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { arrangePages, getSidebarPrefs, keepAbsent, onSidebarPrefsSaved, ordered, placePage, resetSidebarPrefs, setPageShown, undoSidebarReset, type SidebarPrefs } from "./sidebar-pages";
import { setPageOrder } from "./sidebar-page-more";

/** The pages there are by default, in the default order, with the health module on or off. */
const DEFAULT_WITH_HEALTH = ["home", "inbox", "health", "todos", "routines", "kb", "settings"];
const without = (k: string) => DEFAULT_WITH_HEALTH.filter((x) => x !== k);
/** The order the sidebar shows for the pages there are now (keys in their default order). */
const shown = (now: readonly string[]) => ordered(now, getSidebarPrefs().order);

const saved = vi.fn<(p: SidebarPrefs) => void>();
beforeEach(() => {
  localStorage.clear();
  saved.mockClear();
  onSidebarPrefsSaved(saved);
});
afterEach(() => {
  resetSidebarPrefs();
});

describe("keepAbsent", () => {
  it("is the new order itself while nothing was saved", () => {
    expect(keepAbsent([], ["kb", "home", "inbox"])).toEqual(["kb", "home", "inbox"]);
  });
  it("keeps a page that is not there now in its saved place and fills the other places in the new order", () => {
    expect(keepAbsent(["home", "inbox", "health", "todos", "kb"], ["home", "inbox", "kb", "todos"])).toEqual(["home", "inbox", "health", "kb", "todos"]);
  });
  it("puts the pages the saved order did not have after the others", () => {
    expect(keepAbsent(["home", "gone", "inbox"], ["inbox", "home", "fresh"])).toEqual(["inbox", "gone", "home", "fresh"]);
  });
  it("lets the last of the pages not there now give way past the hub's 256 keys", () => {
    const absent = Array.from({ length: 300 }, (_, i) => `p:old${i}/page`);
    const out = keepAbsent(["home", ...absent, "inbox"], ["inbox", "home"]);
    expect(out).toHaveLength(256);
    expect(out.slice(0, 2)).toEqual(["inbox", "p:old0/page"]);
    expect(out).toContain("home");
    expect(out).not.toContain("p:old299/page");
  });
});

describe("a page switched off and on again", () => {
  it("comes back where the user put it after the others were reordered meanwhile", () => {
    // the user put Health right after the Inbox
    setPageOrder(["home", "inbox", "health", "todos", "routines", "kb", "settings"]);
    // Health's module is switched off; the user moves Knowledge above To-dos
    const off = shown(without("health"));
    expect(off).toEqual(["home", "inbox", "todos", "routines", "kb", "settings"]);
    setPageOrder(["home", "inbox", "kb", "todos", "routines", "settings"]);
    // switched on again: right after the Inbox, where it was
    expect(shown(DEFAULT_WITH_HEALTH)).toEqual(["home", "inbox", "health", "kb", "todos", "routines", "settings"]);
  });

  it("keeps its place through a drag and a move to More while it is off, and its own choice of More", () => {
    setPageOrder(["home", "health", "inbox", "todos", "routines", "kb", "settings"]);
    setPageShown("health", false); // under More
    placePage(shown(without("health")), "kb", { near: "home" }); // Knowledge dragged above Overview
    placePage(shown(without("health")), "routines", { group: null }); // Scheduled tasks under More
    expect(getSidebarPrefs().order).toEqual(["kb", "health", "home", "inbox", "todos", "routines", "settings"]);
    const back = arrangePages(DEFAULT_WITH_HEALTH.map((k) => ({ k })), getSidebarPrefs());
    expect(back.keys).toEqual(["kb", "health", "home", "inbox", "todos", "routines", "settings"]);
    // Health still under More, as the user left it (Knowledge and Settings wait there by default)
    expect(back.more.map((p) => p.k)).toEqual(["kb", "health", "routines", "settings"]);
  });

  it("lands a page that appears for the first time where it would by default, the user's order kept", () => {
    setPageOrder(["kb", "home", "inbox", "todos", "routines", "settings"]);
    // a new extension's page: by default right before Settings
    const now = ["home", "inbox", "todos", "routines", "kb", "p:new/page", "settings"];
    expect(shown(now)).toEqual(["kb", "home", "inbox", "todos", "routines", "p:new/page", "settings"]);
    // and a reorder made with it there keeps it there
    placePage(shown(now), "routines", { near: "kb" });
    expect(shown(now)).toEqual(["routines", "kb", "home", "inbox", "todos", "p:new/page", "settings"]);
  });
});

describe("placePage", () => {
  const keys = ["home", "inbox", "todos", "routines", "kb", "settings"];

  it("moves a page beside another and into a group in one change", () => {
    placePage(keys, "routines", { near: "inbox", group: "" });
    expect(saved).toHaveBeenCalledTimes(1);
    const p = getSidebarPrefs();
    expect(p.order).toEqual(["home", "routines", "inbox", "todos", "kb", "settings"]);
    expect(p.shown).toEqual(["routines"]);
    expect(p.assign).toEqual({ routines: "" });
  });

  it("puts a page under More, out of the group it was moved to", () => {
    placePage(keys, "kb", { group: "u:life" });
    placePage(keys, "kb", { near: "settings", after: true, group: null });
    const p = getSidebarPrefs();
    expect(p.order).toEqual(["home", "inbox", "todos", "routines", "settings", "kb"]);
    expect(p.hidden).toEqual(["kb"]);
    expect(p.shown).toEqual([]);
    expect(p.assign).toBeUndefined();
    expect(saved).toHaveBeenCalledTimes(2);
  });

  it("changes nothing, and sends nothing, when the page stays where it is", () => {
    placePage(keys, "todos", { near: "routines" });
    placePage(keys, "todos", { near: "inbox", after: true });
    placePage(keys, "todos", { near: "todos" });
    expect(saved).not.toHaveBeenCalled();
  });

  it("keeps the explicit choices of a page reordered in its own group", () => {
    placePage(keys, "kb", { near: "home" });
    expect(getSidebarPrefs()).toEqual({ order: ["kb", "home", "inbox", "todos", "routines", "settings"], shown: [], hidden: [] });
  });
});

describe("Reset and its Undo", () => {
  it("puts the arrangement back, unless a newer one took the default's place", () => {
    setPageOrder(["kb", "home"]);
    const before = resetSidebarPrefs();
    expect(getSidebarPrefs().order).toEqual([]);
    expect(undoSidebarReset(before)).toBe(true);
    expect(getSidebarPrefs().order).toEqual(["kb", "home"]);

    const again = resetSidebarPrefs();
    setPageOrder(["home", "kb"]); // another device's, through the hub, or this one's
    expect(undoSidebarReset(again)).toBe(false);
    expect(getSidebarPrefs().order).toEqual(["home", "kb"]);
  });
});
