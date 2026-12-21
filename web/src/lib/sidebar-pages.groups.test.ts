// @vitest-environment jsdom
// The sidebar's groups (#9071): the default layout is Pages alone; an extension's nav_page names its group; the user's
// arrangement overrides it; groups are made, renamed, moved and removed, and removing one never loses a page.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { adoptSidebarPrefs, arrangeSections, getSidebarPrefs, onSidebarPrefsSaved, pageGroups, placePage, readPrefs, removePageGroup, resetSidebarPrefs, setPageGroup, type SidebarPrefs } from "./sidebar-pages";
import { addPageGroup, movePageGroup, renamePageGroup, restoreSidebarPrefs } from "./sidebar-page-more";

const NONE: SidebarPrefs = { order: [], shown: [], hidden: [] };
const WORK = { id: "workbench", title: "工作台" };
// the sidebar's pages in their default order: built-in, then extensions' (Today and Calendar name 工作台, Notes none)
const PAGES = [
  { k: "home" },
  { k: "inbox" },
  { k: "routines" },
  { k: "p:console/today", group: WORK },
  { k: "p:console/calendar", group: WORK },
  { k: "p:notes/notes" },
  { k: "settings" },
];
const drawn = (prefs: SidebarPrefs, pages = PAGES) =>
  arrangeSections(pages, prefs).sections.map((s) => [s.id, s.title ?? "Pages", s.pages.map((p) => p.k)]);
const ids = () => pageGroups(PAGES, getSidebarPrefs()).map((g) => g.id);

const saved = vi.fn<(prefs: SidebarPrefs) => void>();
beforeEach(() => {
  localStorage.clear();
  saved.mockClear();
  onSidebarPrefsSaved(saved);
});
afterEach(() => resetSidebarPrefs());

describe("the default layout", () => {
  it("is Pages alone with TOP_PAGES when no extension names a group and the user made none", () => {
    const plain = PAGES.map(({ k }) => ({ k }));
    expect(drawn(NONE, plain)).toEqual([["", "Pages", ["home", "inbox"]]]);
    expect(arrangeSections(plain, NONE).more.map((p) => p.k)).toEqual(["routines", "p:console/today", "p:console/calendar", "p:notes/notes", "settings"]);
    // grouped extension pages past EXTENSION_CAP wait under More
    const grouped = [...PAGES.slice(0, -1), { k: "p:x/a", group: WORK }, { k: "p:x/b", group: WORK }, { k: "p:x/c", group: WORK }, { k: "settings" }];
    expect(arrangeSections(grouped, NONE).sections[1].pages.map((p) => p.k)).toEqual(["p:console/today", "p:console/calendar", "p:x/a"]);
    expect(arrangeSections(grouped, NONE).more.map((p) => p.k)).toEqual(["routines", "p:notes/notes", "p:x/b", "p:x/c", "settings"]);
  });
});

describe("an extension's group", () => {
  it("omits entries after placement, without promoting other extensions out of More or hiding Settings", () => {
    const pages = [...PAGES, { k: "p:x/a", group: WORK }, { k: "p:x/b", group: WORK }];
    const omitted = new Set(["p:console/today", "p:notes/notes", "settings"]);
    const { sections, more, keys } = arrangeSections(pages, NONE, omitted);
    expect(sections[1].pages.map((page) => page.k)).toEqual(["p:console/calendar", "p:x/a"]);
    expect(more.map((page) => page.k)).toEqual(["routines", "settings", "p:x/b"]);
    expect(keys).toEqual(pages.map((page) => page.k).filter((key) => key === "settings" || !omitted.has(key)));
  });

  it("places its pages in a group after Pages, titled as the manifest says", () => {
    expect(drawn(NONE)).toEqual([
      ["", "Pages", ["home", "inbox"]],
      ["workbench", "工作台", ["p:console/today", "p:console/calendar"]],
    ]);
    expect(arrangeSections(PAGES, NONE).more.map((p) => p.k)).toEqual(["routines", "p:notes/notes", "settings"]);
  });
});

describe("the user's arrangement", () => {
  it("overrides the manifest: a page moved to Pages or to the user's own group stays there, Settings included", () => {
    setPageGroup("p:console/today", "");
    const life = addPageGroup(ids(), "生活");
    setPageGroup("routines", life);
    setPageGroup("settings", life);
    expect(drawn(getSidebarPrefs())).toEqual([
      ["", "Pages", ["home", "inbox", "p:console/today"]],
      ["workbench", "工作台", ["p:console/calendar"]],
      [life, "生活", ["routines", "settings"]],
    ]);
  });

  it("renames a group, and a blank name gives an extension's group its own back", () => {
    renamePageGroup(ids(), "workbench", "Work");
    expect(drawn(getSidebarPrefs())[1].slice(0, 2)).toEqual(["workbench", "Work"]);
    renamePageGroup(ids(), "workbench", "  ");
    expect(drawn(getSidebarPrefs())[1].slice(0, 2)).toEqual(["workbench", "工作台"]);
  });

  it("reorders the groups, Pages too", () => {
    const life = addPageGroup(ids(), "生活");
    setPageGroup("routines", life);
    movePageGroup(ids(), "", 1);
    expect(drawn(getSidebarPrefs()).map((s) => s[0])).toEqual(["workbench", "", life]);
    movePageGroup(ids(), life, -1);
    movePageGroup(ids(), life, -1);
    expect(drawn(getSidebarPrefs()).map((s) => s[0])).toEqual([life, "workbench", ""]);
  });

  it("removes a user group in one save and returns its pages to their default groups", () => {
    const life = addPageGroup(ids(), "生活");
    placePage([], "routines", { group: life });
    placePage([], "p:console/today", { group: life });
    setPageGroup("inbox", WORK.id);
    saved.mockClear();

    removePageGroup(life);

    expect(saved).toHaveBeenCalledExactlyOnceWith({
      ...NONE, shown: ["routines", "p:console/today"], groups: [{ id: "" }, { id: WORK.id }], assign: { inbox: WORK.id },
    }, expect.any(Function));
    expect(drawn(getSidebarPrefs())).toEqual([
      ["", "Pages", ["home", "routines"]],
      [WORK.id, WORK.title, ["inbox", "p:console/today", "p:console/calendar"]],
    ]);
  });

  it("removing an extension's group returns its unplaced pages to More without losing any, and Undo brings it back", () => {
    const before = getSidebarPrefs();
    removePageGroup("workbench");
    expect(saved).toHaveBeenCalledExactlyOnceWith({ ...NONE, groups: [], assign: {}, removed: ["workbench"] }, expect.any(Function));
    const after = arrangeSections(PAGES, getSidebarPrefs());
    expect(drawn(getSidebarPrefs())).toEqual([["", "Pages", ["home", "inbox"]]]);
    expect(after.more.map((p) => p.k)).toEqual(["routines", "p:console/today", "p:console/calendar", "p:notes/notes", "settings"]);
    // every page is still reachable (shown + More)
    expect([...after.sections.flatMap((s) => s.pages), ...after.more].map((p) => p.k).sort()).toEqual(PAGES.map((p) => p.k).sort());
    restoreSidebarPrefs(before);
    expect(drawn(getSidebarPrefs())).toEqual(drawn(NONE));
  });

  it("a page moved to a group that is gone goes back to where it would be", () => {
    expect(drawn({ ...NONE, assign: { "p:console/today": "u:gone", inbox: "u:gone" } })).toEqual(drawn(NONE));
  });

  it("reads back what it stored, and what the hub sends, ignoring what is not of its shape", () => {
    const life = addPageGroup(ids(), "生活");
    setPageGroup("routines", life);
    expect(readPrefs(JSON.parse(JSON.stringify(getSidebarPrefs())))).toEqual(getSidebarPrefs());
    expect(readPrefs({ order: ["home", 3], groups: [{ id: "u:x", title: "X" }, { title: "no id" }], assign: { a: "u:x", b: 1 }, removed: "nope" })).toEqual({
      order: ["home"], shown: [], hidden: [], groups: [{ id: "u:x", title: "X" }], assign: { a: "u:x" },
    });
    expect(readPrefs(null)).toEqual(NONE);
  });
});

describe("editing groups from an assistant that cannot see every extension", () => {
  const otherPages = PAGES.filter(({ k }) => !k.startsWith("p:"));
  const work = { id: WORK.id, title: "My work", appearance: { accent: "blue" } };
  const library = { id: "library", title: "Reference" };
  const shared = { id: "u:shared", title: "Shared" };
  const original = {
    ...NONE,
    groups: [work, { id: "" }, library, shared],
    assign: { "p:console/today": WORK.id, "p:console/calendar": shared.id, "p:library/index": library.id },
  };
  const visibleIds = () => pageGroups(otherPages, getSidebarPrefs()).map((group) => group.id);

  beforeEach(() => adoptSidebarPrefs(original));

  it("adds a group without losing the other assistant's groups, titles, or assignments", () => {
    expect(visibleIds()).toEqual(["", shared.id]);
    const id = addPageGroup(visibleIds(), "New");

    expect(saved).toHaveBeenCalledExactlyOnceWith({
      ...original, groups: [...original.groups, { id, title: "New" }],
    }, expect.any(Function));
    expect(drawn(getSidebarPrefs())).toEqual([
      [work.id, work.title, ["p:console/today"]],
      ["", "Pages", ["home", "inbox"]],
      [shared.id, shared.title, ["p:console/calendar"]],
      [id, "New", []],
    ]);
  });

  it("reorders visible groups through their saved positions and keeps unseen groups in order", () => {
    movePageGroup(visibleIds(), shared.id, -1);

    expect(saved).toHaveBeenCalledExactlyOnceWith({ ...original, groups: [work, shared, library, { id: "" }] }, expect.any(Function));
    expect(visibleIds()).toEqual([shared.id, ""]);
  });

  it("keeps the implicit position of Pages while editing another group", () => {
    adoptSidebarPrefs({ ...original, groups: [work, library, shared] });
    renamePageGroup(visibleIds(), shared.id, "Renamed");

    expect(saved).toHaveBeenCalledExactlyOnceWith({
      ...original, groups: [{ id: "" }, work, library, { id: shared.id, title: "Renamed" }],
    }, expect.any(Function));
  });
});
