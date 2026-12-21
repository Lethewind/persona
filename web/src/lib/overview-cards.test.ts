// Overview as the user arranged it (#9745, #10905, lib/overview-cards.ts): the hub's cards in the user's order, the ones
// the arrangement does not name after it, entries for cards that are not there passed over; Overview's own sections
// among them, where they are by default unless named; the edits (move, drop, hide, widen) and what an arrangement
// writes (lib/overview-edit.ts).
import { describe, expect, it } from "vitest";
import { ALWAYS_SHOWN, halvesPaired, keepSections, overviewRuns, readOverview, SECTIONS, type ArrangedCard, type OverviewEntry } from "./overview-cards";
import { arrangeOverview, entryKey } from "./overview-card-more";
import { changeEntry, dropEntry, entriesOf, moveEntry, OVERVIEW_MOST, written } from "./overview-edit";

const card = (extension: string, id: string) => ({ extension, id, title: id, placement: "overview_card" });
// the hub's order: by extension, then the manifest's
const HUB = [card("example-gateway", "today"), card("example-quota", "left"), card("example-today", "needs"), card("example-today", "agenda")];
const keys = (list: { key: string }[]) => list.map((c) => c.key);
// #9745's cards alone, in the arrangement's order
const arrangeCards = <T extends { extension: string; id: string }>(cards: readonly T[], prefs: readonly OverviewEntry[]) =>
  arrangeOverview(cards, prefs).filter((i): i is ArrangedCard<T> => "card" in i);
const id = (e: OverviewEntry) => ("id" in e ? e.id : entryKey(e));
// Overview's own sections as they are by default, above the cards (the cards last, #11147)
const DEFAULT_SECTIONS = ["section:computers", "section:tokens", "section:knowledge", "section:persona"];
const section = (s: string, hidden?: true): OverviewEntry => ({ section: s, ...(hidden ? { hidden } : {}) });

describe("arrangeCards", () => {
  it("without an arrangement: the hub's cards in its order, shown, half a row", () => {
    const out = arrangeCards(HUB, []);
    expect(keys(out)).toEqual(["example-gateway/today", "example-quota/left", "example-today/needs", "example-today/agenda"]);
    expect(out.every((c) => !c.hidden && c.span === "half")).toBe(true);
    expect(out[0].card).toBe(HUB[0]);
  });

  it("keeps new Core cards hidden with no prefs, cards-only hubs, section edits and explicit Reset", () => {
    const optional = { extension: "example", id: "optional" };
    const reserved = { extension: "-pages", id: "future", placement: "overview_card" };
    const chosen = { extension: "-pages", id: "g_0123456789abcdef", placement: "overview_card" };
    const catalog = [HUB[0], optional, reserved, chosen];
    for (const prefs of [readOverview(undefined), [HUB[0]], [section("tokens")], keepSections([optional], [])]) {
      const cards = arrangeCards(catalog, prefs);
      expect(cards.find((c) => c.card === optional)?.hidden).toBe(true);
      expect(cards.find((c) => c.card === reserved)?.hidden).toBe(true);
      expect(cards.find((c) => c.card === chosen)?.hidden).toBe(false);
    }
    const edited = arrangeOverview(catalog, [HUB[0]]);
    const next = written(edited, changeEntry(entriesOf(edited), entryKey(optional), { hidden: false, span: "full" }), [HUB[0]]);
    expect(next.some((e) => "section" in e)).toBe(false);
    expect(arrangeCards(catalog, next).find((c) => c.card === optional)).toMatchObject({ hidden: false, span: "full" });
    expect(arrangeCards(catalog, [{ ...chosen, hidden: true }]).find((c) => c.card === chosen)?.hidden).toBe(true);
  });

  it("the named cards in their place, hidden and wide as chosen; the others after them in the hub's order", () => {
    const out = arrangeCards(HUB, [
      { extension: "example-today", id: "agenda", span: "full" },
      { extension: "example-quota", id: "left", hidden: true },
    ]);
    expect(keys(out)).toEqual(["example-today/agenda", "example-quota/left", "example-gateway/today", "example-today/needs"]);
    expect(out.map((c) => [c.hidden, c.span])).toEqual([[false, "full"], [true, "half"], [true, "half"], [true, "half"]]);
  });

  it("passes over a card that is not there now, and a card named twice", () => {
    const out = arrangeCards(HUB, [
      { extension: "example-removed", id: "card", span: "full" },
      { extension: "example-today", id: "needs", hidden: true },
      { extension: "example-today", id: "needs", span: "full" },
    ]);
    expect(keys(out)).toEqual(["example-today/needs", "example-gateway/today", "example-quota/left", "example-today/agenda"]);
    expect(out[0]).toMatchObject({ hidden: true, span: "half" });
  });
});

describe("readOverview", () => {
  it("keeps the entries that name a card; anything else is none", () => {
    expect(readOverview(null)).toEqual([]);
    expect(readOverview({ extension: "a", id: "b" })).toEqual([]);
    expect(readOverview([{ extension: "example-quota", id: "left", hidden: true, span: "full" }, { extension: "example-gateway" }, "example-today/needs", null, 1])).toEqual([
      { extension: "example-quota", id: "left", hidden: true, span: "full" },
    ]);
  });

  it("an entry of another shape draws as the default", () => {
    const out = arrangeCards(HUB, readOverview([{ extension: "example-gateway", id: "today", hidden: "yes", span: "wide" }]));
    expect(out[0]).toMatchObject({ key: "example-gateway/today", hidden: false, span: "half" });
  });
});

describe("the edits", () => {
  const list = entriesOf(arrangeCards(HUB, [{ ...HUB[1], hidden: true }, { extension: "example-removed", id: "card" }, HUB[0], HUB[2], HUB[3]]));

  it("an arrangement writes every card there is now, in its place, and only what differs from the default, at most OVERVIEW_MOST", () => {
    const many = Array.from({ length: OVERVIEW_MOST + 5 }, (_, i) => card(`example-${i}`, "card"));
    expect(entriesOf(arrangeCards(many, []))).toHaveLength(OVERVIEW_MOST);
    expect(list).toEqual([
      { extension: "example-quota", id: "left", hidden: true },
      { extension: "example-gateway", id: "today" },
      { extension: "example-today", id: "needs" },
      { extension: "example-today", id: "agenda" },
    ]);
  });

  it("moves a card one place earlier or later, and not past either end", () => {
    expect(moveEntry(list, "example-today/needs", -1).map(id)).toEqual(["left", "needs", "today", "agenda"]);
    expect(moveEntry(list, "example-today/needs", 1).map(id)).toEqual(["left", "today", "agenda", "needs"]);
    expect(moveEntry(list, "example-quota/left", -1)).toEqual(list);
    expect(moveEntry(list, "example-today/agenda", 1)).toEqual(list);
  });

  it("a card dropped on another takes its place", () => {
    expect(dropEntry(list, "example-today/agenda", "example-quota/left").map(id)).toEqual(["agenda", "left", "today", "needs"]);
    expect(dropEntry(list, "example-quota/left", "example-today/needs").map(id)).toEqual(["today", "needs", "left", "agenda"]);
    expect(dropEntry(list, "example-quota/left", "example-quota/left")).toEqual(list);
  });

  it("hides, shows and widens a card, writing only what differs from the default", () => {
    const wide = changeEntry(list, "example-gateway/today", { span: "full" });
    expect(wide[1]).toEqual({ extension: "example-gateway", id: "today", span: "full" });
    const shown = changeEntry(wide, "example-quota/left", { hidden: false });
    expect(shown[0]).toEqual({ extension: "example-quota", id: "left" });
    expect(changeEntry(shown, "example-gateway/today", { hidden: true, span: "half" })[1]).toEqual({ extension: "example-gateway", id: "today", hidden: true });
  });
});

describe("halvesPaired", () => {
  it("pairs half-row cards only when two or more of them are drawn (a lone one: web audit item 76)", () => {
    const half = { hidden: false, span: "half" as const };
    expect(halvesPaired([half, half])).toBe(true);
    expect(halvesPaired([half, { hidden: true, span: "half" }])).toBe(false);
    expect(halvesPaired([half, { hidden: true, span: "half" }], true)).toBe(true); // arranging: the hidden one is drawn
    expect(halvesPaired([{ hidden: false, span: "full" }, half])).toBe(false);
    expect(halvesPaired([{ hidden: false, span: "full" }, half, half])).toBe(true);
  });
});

describe("Overview's own sections (#10905)", () => {
  const CARD_KEYS = ["example-gateway/today", "example-quota/left", "example-today/needs", "example-today/agenda"];
  // Knowledge first, then the other sections in their order, then the cards: the user's target arrangement
  const KNOWLEDGE_FIRST: OverviewEntry[] = [
    section("knowledge"),
    ...SECTIONS.filter((s) => s !== "knowledge").map((s) => section(s)),
    ...HUB.map((c) => ({ extension: c.extension, id: c.id })),
  ];

  it("without an arrangement: the sections in their order, then the cards (#11147), all shown", () => {
    const out = arrangeOverview(HUB, []);
    expect(keys(out)).toEqual([...DEFAULT_SECTIONS, ...CARD_KEYS]);
    expect(out.every((i) => !i.hidden)).toBe(true);
    expect(SECTIONS).toEqual(["computers", "tokens", "knowledge", "persona"]);
  });

  it("an arrangement of only cards (#9745's) leaves the sections where they are by default, above the cards", () => {
    const out = arrangeOverview(HUB, [{ extension: "example-today", id: "agenda" }, { extension: "example-quota", id: "left", hidden: true }]);
    expect(keys(out)).toEqual([...DEFAULT_SECTIONS, "example-today/agenda", "example-quota/left", "example-gateway/today", "example-today/needs"]);
    expect(keys(out.filter((item) => !item.hidden))).toEqual([...DEFAULT_SECTIONS, "example-today/agenda"]);
  });

  it("keeps new sections and cards hidden across upgrades and subsequent edits until explicitly shown", () => {
    const saved = [section("knowledge"), HUB[1], section("computers"), section("tokens"), HUB[0], HUB[2]];
    const items = arrangeOverview(HUB, saved);
    expect(keys(items.filter((item) => !item.hidden))).toEqual(saved.map(entryKey));
    expect(keys(items.filter((item) => item.hidden))).toEqual(["section:persona", "example-today/agenda"]);
    const edited = written(items, changeEntry(entriesOf(items), "section:persona", { hidden: false }), saved);
    expect(keys(arrangeOverview(HUB, edited).filter((item) => item.hidden))).toEqual(["example-today/agenda"]);
  });

  it("a section the arrangement moves comes in its place: Knowledge first, above Computers", () => {
    const out = arrangeOverview(HUB, KNOWLEDGE_FIRST);
    expect(keys(out)).toEqual(["section:knowledge", ...DEFAULT_SECTIONS.filter((k) => k !== "section:knowledge"), ...CARD_KEYS]);
  });

  it("a section it does not name (one added since) comes where it is by default: right after the one before it", () => {
    const without = (x: string, from = KNOWLEDGE_FIRST) => from.filter((e) => !("section" in e && e.section === x));
    // Persona (after Knowledge by default) follows Knowledge, which stays first
    expect(keys(arrangeOverview(HUB, without("persona")))).toEqual(["section:knowledge", "section:persona", "section:computers", "section:tokens", ...CARD_KEYS]);
    // Persona after Knowledge, still above the cards
    const inOrder = [...SECTIONS.map((s) => section(s)), ...HUB.map((c) => ({ extension: c.extension, id: c.id }))];
    const noPersona = keys(arrangeOverview(HUB, without("persona", inOrder)));
    expect(noPersona.slice(noPersona.indexOf("section:knowledge"), noPersona.indexOf("section:knowledge") + 3)).toEqual(["section:knowledge", "section:persona", CARD_KEYS[0]]);
    // the first of them by default comes first
    expect(keys(arrangeOverview(HUB, without("computers"))).slice(0, 2)).toEqual(["section:computers", "section:knowledge"]);
  });

  it("cards it does not name come after the last card it names; with none named, at the end, where they are by default", () => {
    const some = [section("knowledge"), { extension: "example-quota", id: "left" }, ...SECTIONS.filter((s) => s !== "knowledge").map((s) => section(s))];
    expect(keys(arrangeOverview(HUB, some)).slice(0, 6)).toEqual(["section:knowledge", "example-quota/left", "example-gateway/today", "example-today/needs", "example-today/agenda", "section:computers"]);
    // arranged while there was no card: a card installed since comes at the end, not in Knowledge's place at the top
    const noCards = KNOWLEDGE_FIRST.filter((e) => "section" in e);
    expect(keys(arrangeOverview(HUB, noCards))).toEqual(keys(arrangeOverview(HUB, KNOWLEDGE_FIRST)));
  });

  it("every section can be hidden: none is only moved", () => {
    expect(ALWAYS_SHOWN).toEqual([]);
    const hiddenOf = (prefs: OverviewEntry[]) => Object.fromEntries(arrangeOverview(HUB, prefs).filter((i) => "section" in i).map((i) => [i.key, i.hidden]));
    expect(hiddenOf(SECTIONS.map((s) => section(s, true)))).toEqual(Object.fromEntries(DEFAULT_SECTIONS.map((k) => [k, true])));
    // the ones the list does not hide stay shown
    expect(hiddenOf([section("computers", true), section("tokens"), section("knowledge"), section("persona", true)])).toEqual({ "section:computers": true, "section:tokens": false, "section:knowledge": false, "section:persona": true });
  });

  it("a section this web does not have (a newer web's) is passed over, and one named twice once", () => {
    const out = arrangeOverview(HUB, [section("later_section"), section("tokens"), section("tokens", true)]);
    expect(keys(out)).not.toContain("section:later_section");
    expect(keys(out).filter((k) => k === "section:tokens")).toHaveLength(1);
    expect(out.find((i) => i.key === "section:tokens")?.hidden).toBe(false);
  });

  it("an arrangement saved before the morning glance: its old sections are passed over, and a change keeps them", () => {
    // In progress moved first, Needs you after it, Unread hidden after Computers (the one section both webs have)
    const cards = HUB.map((c) => ({ extension: c.extension, id: c.id }));
    const old = [section("in_progress"), section("needs_you"), section("computers"), section("unread", true), ...cards];
    const now = arrangeOverview(HUB, old);
    // Computers in its place, the sections added since each after the one before it, the cards after them
    expect(keys(now)).toEqual([...DEFAULT_SECTIONS, ...CARD_KEYS]);
    expect(keys(now)).not.toContain("section:needs_you");
    expect(keys(now)).not.toContain("section:in_progress");
    // Persona moved before Knowledge: the old sections are written where they were, after the entry they followed
    const out = written(now, moveEntry(entriesOf(now), "section:persona", -1), old);
    expect(out).toEqual([
      section("in_progress"), section("needs_you"), section("computers"), section("unread", true), section("tokens", true), section("persona", true), section("knowledge", true), ...cards,
    ]);
  });

  it("readOverview keeps the entries that name a section, with or without hidden", () => {
    expect(readOverview([section("knowledge"), { section: 3 }, section("persona", true), { extension: "example-quota", id: "left" }])).toEqual([
      section("knowledge"), section("persona", true), { extension: "example-quota", id: "left" },
    ]);
  });

  it("runs: the cards that come one after another are one row, named by their place among the rows", () => {
    const rest = ["tokens", "persona"].map((s) => section(s));
    const runs = overviewRuns(arrangeOverview(HUB, [section("knowledge"), { extension: "example-quota", id: "left" }, section("computers"), { extension: "example-today", id: "agenda" }, ...rest]));
    expect(runs.map((r) => ("cards" in r ? [r.key, keys(r.cards)] : r.key)).slice(0, 4)).toEqual([
      "section:knowledge",
      ["cards:0", ["example-quota/left"]],
      "section:computers",
      ["cards:1", ["example-today/agenda", "example-gateway/today", "example-today/needs"]],
    ]);
    // the default's one row keeps its name when a section moves: its cards are not drawn again
    const row = (prefs: OverviewEntry[]) => overviewRuns(arrangeOverview(HUB, prefs)).find((r) => "cards" in r)?.key;
    expect(row(KNOWLEDGE_FIRST)).toBe("cards:0");
    expect(row([])).toBe("cards:0");
  });

  describe("what a change writes", () => {
    const items = arrangeOverview(HUB, []);

    it("only the cards while no section was ever placed and the sections are where they are by default", () => {
      const list = moveEntry(entriesOf(items), "example-quota/left", -1);
      expect(written(items, list, [])).toEqual([{ extension: "example-quota", id: "left" }, { extension: "example-gateway", id: "today" }, { extension: "example-today", id: "needs" }, { extension: "example-today", id: "agenda" }]);
    });

    it("every section once one is moved or hidden, and from then on, back in its place too (until Reset)", () => {
      const moved = written(items, dropEntry(entriesOf(items), "section:knowledge", "section:computers"), []);
      expect(moved).toEqual(KNOWLEDGE_FIRST);
      const hidden = written(items, changeEntry(entriesOf(items), "section:persona", { hidden: true }), []);
      expect(hidden.find((e) => entryKey(e) === "section:persona")).toEqual(section("persona", true));
      expect(hidden.filter((e) => "section" in e)).toHaveLength(SECTIONS.length);
      // put back where it was by default: the list still names them, or a hub keeping the sections of a list naming
      // none (for #9745's web) would keep the old place
      const now = arrangeOverview(HUB, moved);
      const back = written(now, dropEntry(entriesOf(now), "section:knowledge", "section:tokens"), moved);
      expect(back.filter((e) => "section" in e).map(entryKey)).toEqual(DEFAULT_SECTIONS);
    });

    it("a section this web does not have stays after the entry it followed, or first", () => {
      const cards = HUB.map((c) => ({ extension: c.extension, id: c.id }));
      const rest = SECTIONS.filter((s) => s !== "knowledge").map((s) => section(s));
      const prefs = [section("later_first"), section("knowledge"), ...cards.slice(0, 2), section("later_section"), ...cards.slice(2), ...rest];
      const now = arrangeOverview(HUB, prefs);
      const out = written(now, moveEntry(entriesOf(now), "example-today/needs", -1), prefs);
      // Needs me moved before Quota left: the newer web's section stays after Quota left, the entry it followed
      expect(out.map(entryKey).slice(0, 7)).toEqual(["section:later_first", "section:knowledge", "example-gateway/today", "example-today/needs", "example-quota/left", "section:later_section", "example-today/agenda"]);
    });

    it("preserves another assistant's unprojected cards (order, hidden, span) across card-only edits", () => {
      const assistantA = [card("ext-a", "first"), card("ext-a", "second")];
      const assistantB = [card("ext-b", "alpha"), card("ext-b", "beta")];
      // Bare card-only prefs saved under Assistant A: second full-width first, first hidden
      const prefsA: OverviewEntry[] = [
        { extension: "ext-a", id: "second", span: "full" },
        { extension: "ext-a", id: "first", hidden: true },
      ];
      const itemsB = arrangeOverview(assistantB, prefsA);
      // Reorder, widen, and hide under Assistant B
      let editedB = moveEntry(entriesOf(itemsB), "ext-b/beta", -1);
      editedB = changeEntry(editedB, "ext-b/beta", { hidden: false, span: "full" });
      editedB = changeEntry(editedB, "ext-b/alpha", { hidden: true });
      const saved = written(itemsB, editedB, prefsA);
      // Stays a bare card-only list (no sections written) and keeps Assistant A's cards intact
      expect(saved.some((e) => "section" in e)).toBe(false);
      expect(saved).toEqual([
        { extension: "ext-a", id: "second", span: "full" },
        { extension: "ext-a", id: "first", hidden: true },
        { extension: "ext-b", id: "beta", span: "full" },
        { extension: "ext-b", id: "alpha", hidden: true },
      ]);
      // Switching back to Assistant A restores its ordering, span, and hidden state intact
      const restoredA = arrangeOverview(assistantA, saved);
      expect(keys(restoredA)).toEqual([...DEFAULT_SECTIONS, "ext-a/second", "ext-a/first"]);
      expect(restoredA.slice(-2)).toMatchObject([
        { key: "ext-a/second", hidden: false, span: "full" },
        { key: "ext-a/first", hidden: true, span: "half" },
      ]);
    });

    it("keeps unprojected cards after sections when a card-only arrangement promotes to section-aware", () => {
      const assistantA = [card("ext-a", "first"), card("ext-a", "second")];
      const assistantB = [card("ext-b", "alpha")];
      const prefsA: OverviewEntry[] = [
        { extension: "ext-a", id: "second", span: "full" },
        { extension: "ext-a", id: "first", hidden: true },
      ];
      const itemsB = arrangeOverview(assistantB, prefsA);
      // Moving a section on Assistant B promotes prefs from cards-only to section-aware
      const saved = written(itemsB, dropEntry(entriesOf(itemsB), "section:knowledge", "section:computers"), prefsA);
      // Assistant A's cards stay below the sections (where cards belong by default), never jumping above Computers
      const restoredA = arrangeOverview(assistantA, saved);
      expect(keys(restoredA)).toEqual([
        "section:knowledge",
        ...DEFAULT_SECTIONS.filter((k) => k !== "section:knowledge"),
        "ext-a/second",
        "ext-a/first",
      ]);
      expect(restoredA.slice(-2)).toMatchObject([
        { key: "ext-a/second", hidden: false, span: "full" },
        { key: "ext-a/first", hidden: true, span: "half" },
      ]);
    });

    it("preserves unprojected cards at their exact anchors (top, after a shared card, and after sections) and deduplicates", () => {
      const shared = card("ext-shared", "status");
      const assistantA = [card("ext-a", "top"), shared, card("ext-a", "after-shared"), card("ext-a", "bottom")];
      const assistantB = [shared, card("ext-b", "only")];
      const prefs: OverviewEntry[] = [
        { extension: "ext-a", id: "top", span: "full" },
        { extension: "ext-a", id: "top", hidden: true }, // duplicate ignored
        ...SECTIONS.map((s) => section(s)),
        { extension: "ext-shared", id: "status" },
        { extension: "ext-a", id: "after-shared", hidden: true },
        { extension: "ext-a", id: "bottom", span: "full" },
      ];
      const itemsB = arrangeOverview(assistantB, prefs);
      const editedB = changeEntry(entriesOf(itemsB), "ext-b/only", { span: "full" });
      const saved = written(itemsB, editedB, prefs);
      expect(saved.filter((e) => entryKey(e) === "ext-a/top")).toHaveLength(1);
      const restoredA = arrangeOverview(assistantA, saved);
      expect(keys(restoredA)).toEqual([
        "ext-a/top",
        ...DEFAULT_SECTIONS,
        "ext-shared/status",
        "ext-a/after-shared",
        "ext-a/bottom",
      ]);
      expect(restoredA.find((i) => i.key === "ext-a/top")).toMatchObject({ hidden: false, span: "full" });
      expect(restoredA.find((i) => i.key === "ext-a/after-shared")).toMatchObject({ hidden: true, span: "half" });
      expect(restoredA.find((i) => i.key === "ext-a/bottom")).toMatchObject({ hidden: false, span: "full" });
    });

    it("keeps bare-list preserved cards up to OVERVIEW_MOST without losing slots to omitted sections", () => {
      const keptCount = OVERVIEW_MOST - 2;
      const prefsA: OverviewEntry[] = Array.from({ length: keptCount }, (_, i) => ({ extension: `ext-a-${i}`, id: "card", hidden: i === 0 }));
      const assistantB = [card("ext-b", "one"), card("ext-b", "two")];
      const itemsB = arrangeOverview(assistantB, prefsA);
      const saved = written(itemsB, moveEntry(entriesOf(itemsB), "ext-b/two", -1), prefsA);
      expect(saved).toHaveLength(OVERVIEW_MOST);
      expect(saved[0]).toEqual({ extension: "ext-a-0", id: "card", hidden: true });
      expect(saved.slice(-2)).toEqual([{ extension: "ext-b", id: "two", hidden: true }, { extension: "ext-b", id: "one", hidden: true }]);
    });

    it("hides and shows a section, moves it, and drops it on a card, writing only what differs from the default", () => {
      const list = entriesOf(items);
      expect(list.slice(0, 4)).toEqual(SECTIONS.map((s) => section(s)));
      expect(changeEntry(list, "section:tokens", { hidden: true, span: "full" }).find((e) => entryKey(e) === "section:tokens")).toEqual(section("tokens", true));
      expect(changeEntry(changeEntry(list, "section:tokens", { hidden: true }), "section:tokens", { hidden: false }).find((e) => entryKey(e) === "section:tokens")).toEqual(section("tokens"));
      expect(moveEntry(list, "section:persona", 1).map(entryKey).slice(3, 5)).toEqual(["example-gateway/today", "section:persona"]);
      expect(dropEntry(list, "section:knowledge", "example-gateway/today").map(entryKey).slice(3, 5)).toEqual(["example-gateway/today", "section:knowledge"]);
    });
  });
});

// The web's copy of the default manager's rule, for the cards a manager of #9745 sends while the sections are this
// browser's alone: server/internal/assistant/navigation_test.go TestKeepSections's cases, each the same.
describe("keepSections", () => {
  const c = (i: string): OverviewEntry => ({ extension: "example", id: i });
  const show = (l: readonly OverviewEntry[]) => l.map((e) => ("section" in e ? e.section : e.id)).join(" ");
  it("lays a list of only cards over the stored sections as the manager does", () => {
    const cases: [OverviewEntry[], OverviewEntry[], string][] = [
      [[], [c("a")], "a"],
      [[c("a"), c("b")], [c("b"), c("a")], "b a"],
      [[section("s"), c("a"), section("t"), c("b")], [c("b"), c("a"), c("c")], "s b t a c"],
      [[section("s"), section("t")], [c("a")], "s t a"],
      [[c("a"), section("s"), c("b")], [c("c")], "c s"],
      [[section("s")], [], ""],
      [[section("s"), c("a")], [section("t"), c("a")], "t a"],
    ];
    for (const [stored, list, want] of cases) expect(show(keepSections(stored, list))).toBe(want);
  });
});
