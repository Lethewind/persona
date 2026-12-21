// @vitest-environment jsdom
// Overview as the user arranged it (#9745, #10905; views/OverviewBody.tsx, ExtensionSlots' OverviewCards,
// OverviewArrange): as it always was without an arrangement; a hidden card neither drawn nor asked for; a full-row card
// across the row and a lone half one still half (web audit item 76); and arranging it: earlier / later, drag and drop,
// width, hide and show, Reset with Undo, Done, without asking a drawn card again; Overview's own sections among the
// cards, moved, hidden (every one of them can be), kept where they are by default unless moved; a row's heading counts the
// cards shown, and arranging opens the rows when folded.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { UIPlace } from "../../lib/extension-ui";

const hub = vi.hoisted(() => ({
  cards: [] as UIPlace[],
  cardsByManager: null as Record<string, UIPlace[]> | null,
  missing: new Set<string>(),
  synced: true as boolean | null,
  mounts: [] as string[],
  mountedByManager: [] as Array<{ key: string; manager?: string }>,
}));
vi.mock("../../lib/extension-slots", () => ({
  useExtensionSlot: (_slot: string, manager?: string) => (hub.cardsByManager ? (hub.cardsByManager[manager ?? "home"] ?? []) : hub.cards),
  useExtensionPlace: () => undefined,
}));
vi.mock("../../lib/start-page", () => ({ useStartPageSynced: () => hub.synced }));
// what a card draws, and so whether its view is asked for: its render request goes out when ExtensionUI mounts
vi.mock("../settings/ExtensionView", async () => {
  const { useEffect } = await import("react");
  return {
    ExtensionUI: ({ extension, ui, manager, onMissing }: { extension: string; ui: string; manager?: string; onMissing?: () => void }) => {
      useEffect(() => {
        const key = `${extension}/${ui}`;
        hub.mounts.push(key);
        hub.mountedByManager.push({ key, manager });
        if (hub.missing.has(`${manager ?? ""}:${key}`)) onMissing?.();
        // eslint-disable-next-line react-hooks/exhaustive-deps -- fire once per mounted (extension, ui, manager) instance
      }, [extension, ui, manager]);
      return <div data-view={`${extension}/${ui}`} data-manager={manager ?? ""} />;
    },
  };
});

import { t } from "../../i18n";
import { feedCacheScope, scopedKey } from "../../lib/feed-cache";
import { loadPages } from "../../lib/lazy-page";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { adoptOverview, getOverviewPrefs, noteOverviewKept, noteSectionsLocal, onOverviewSaved, SECTIONS, type OverviewEntry, type SectionId } from "../../lib/overview-cards";
import { overviewRevision } from "../../lib/overview-card-more";
import { Toasts } from "../../ui/atoms";
import { OverviewBody, type OverviewSections } from "../OverviewBody";
import { OverviewArrangeButton } from "./ExtensionPlaces";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const place = (extension: string, id: string, title: string): UIPlace => ({ extension, id, title, placement: "overview_card", extension_name: extension, size: "compact" }) as UIPlace;
// the hub's order: by extension, then the manifest's
const CARDS = [place("example-gateway", "today", "Usage today"), place("example-quota", "left", "Quota left"), place("example-today", "needs", "Needs me")];
const savedCards = CARDS.map(({ extension, id }) => ({ extension, id }));
const quotaHidden = [{ ...savedCards[1], hidden: true }, savedCards[0], savedCards[2]];

let host: HTMLDivElement;
let root: Root;
let saved: OverviewEntry[][];

beforeAll(() => loadPages());

beforeEach(() => {
  resetManagerChoice();
  localStorage.clear();
  localStorage.setItem("persona.token", "test-token"); // the copy is kept per hub and sign-in
  window.dispatchEvent(new StorageEvent("storage", { key: null }));
  hub.cards = CARDS;
  hub.cardsByManager = null;
  hub.missing = new Set();
  hub.synced = true;
  hub.mounts = [];
  hub.mountedByManager = [];
  empty = [];
  saved = [];
  onOverviewSaved((p) => saved.push(p));
  noteOverviewKept(true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
});

// Overview's own sections as Home hands them over, each drawn as a mark of its own while it has rows (`empty`: the
// ones that have none now); their names while arranging are the editor's, Home's headings' words
const TITLES: Record<SectionId, string> = {
  computers: t("overview-morning.computers"),
  tokens: t("overview-morning.tokens"),
  knowledge: t("overview-morning.knowledge"),
  persona: t("overview-morning.persona"),
};
let empty: SectionId[] = [];
const sections = () => Object.fromEntries(SECTIONS.map((id) => [id, !empty.includes(id) && <div data-home-section={id} />])) as OverviewSections;
const body = (editing: boolean, extra: { start?: React.ReactNode; after?: Partial<Record<SectionId, React.ReactNode>> } = {}) => (
  <OverviewBody editing={editing} onDone={() => draw(false)} sections={sections()} {...extra} />
);
const draw = (editing = false) => act(() => root.render(<>{body(editing)}<Toasts /></>));
// this browser's copy, as another tab would leave it (the store reads it again)
const arrange = (list: OverviewEntry[]) => {
  const key = scopedKey(feedCacheScope(), "overview.cards")!;
  const oldValue = localStorage.getItem(key);
  localStorage.setItem(key, JSON.stringify(list));
  window.dispatchEvent(new StorageEvent("storage", { key, oldValue, newValue: JSON.stringify(list) }));
};
const cards = () => [...host.querySelectorAll<HTMLElement>("[data-extension-card]")];
const order = () => cards().map((c) => c.dataset.extensionCard);
// the grid of cards, inside the section under its heading (#11148)
const grid = () => host.querySelector("[data-overview-cards] > div[id]")!;
const card = (key: string) => host.querySelector<HTMLElement>(`[data-extension-card="${key}"]`)!;
const press = (el: Element | null | undefined) => act(() => (el as HTMLElement).click());
const byLabel = (label: string) => host.querySelector<HTMLElement>(`[aria-label="${label}"]`);
const byText = (text: string) => [...document.querySelectorAll<HTMLElement>("button")].find((b) => b.textContent === text);

describe("Overview's cards", () => {
  it("without an arrangement: the hub's cards in its order, half a row, two a row", () => {
    draw();
    expect(order()).toEqual(["example-gateway/today", "example-quota/left", "example-today/needs"]);
    expect(cards().some((c) => c.classList.contains("col-span-full"))).toBe(false);
    expect(grid().className).toContain("md:grid-cols-2");
    expect(hub.mounts).toEqual(["example-gateway/today", "example-quota/left", "example-today/needs"]);
  });

  it("never mounts an optional Core card before opting in or after reset on an old hub", () => {
    hub.synced = false;
    hub.cards = [...CARDS, place("-pages", "future", "Optional"), place("-pages", "g_0123456789abcdef", "My page")];
    draw();
    expect(order()).toEqual([...savedCards.map((c) => c.extension + "/" + c.id), "-pages/g_0123456789abcdef"]);
    draw(true);
    expect(hub.mounts).not.toContain("-pages/future");
    const toggle = () => byLabel(t("extensions-overviewarrange.show", { name: "Optional" }));
    press(toggle());
    expect(hub.mounts).toContain("-pages/future");
    press(byText(t("extensions-overviewarrange.reset")));
    draw();
    expect(order()).not.toContain("-pages/future");
    expect(order()).toContain("-pages/g_0123456789abcdef");
    expect(saved.at(-1)).toEqual([]);
    press(byText(t("extensions-overviewarrange.undo")));
    expect(order()).toContain("-pages/future");
  });

  it("a hidden card is not drawn, and its view is never asked for", () => {
    arrange(quotaHidden);
    draw();
    expect(order()).toEqual(["example-gateway/today", "example-today/needs"]);
    expect(hub.mounts).not.toContain("example-quota/left");
  });

  it("the heading counts the cards shown; arranging opens a folded section, without its Collapse / Expand (#11148)", () => {
    arrange(quotaHidden);
    localStorage.setItem("fold:overview-cards", "1");
    const count = () => host.querySelector("[data-overview-cards] h2")!.nextElementSibling?.textContent;
    const fold = () => host.querySelector("[data-overview-cards] button[aria-expanded]");
    draw();
    expect(count()).toBe("2");
    expect(cards()).toEqual([]);
    expect(fold()?.getAttribute("aria-expanded")).toBe("false");
    draw(true);
    expect(order()).toEqual(["example-quota/left", "example-gateway/today", "example-today/needs"]);
    expect(count()).toBe("2");
    expect(fold()).toBeNull();
    draw(false);
    expect(cards()).toEqual([]);
    expect(fold()?.getAttribute("aria-expanded")).toBe("false");
  });

  it("a full-row card spans the row; a lone half card stays half on a wide page (web audit item 76)", () => {
    arrange([{ ...savedCards[2], span: "full" }, { ...savedCards[1], hidden: true }, savedCards[0]]);
    draw();
    expect(order()).toEqual(["example-today/needs", "example-gateway/today"]);
    expect(card("example-today/needs").className).toContain("col-span-full");
    expect(card("example-gateway/today").className).not.toContain("col-span-full");
    // one half card: it fills the row until the page has room for two columns of rows, then takes one
    expect(grid().className).not.toContain("md:grid-cols-2");
    expect(grid().className).toContain("@min-[60rem]:grid-cols-2");
  });

  it("does not load newly installed cards until shown, and passes over removed ones", () => {
    arrange([{ extension: "example-removed", id: "card", span: "full" }, { extension: "example-quota", id: "left" }]);
    draw();
    expect(order()).toEqual(["example-quota/left"]);
    draw(true);
    expect(order()).toEqual(["example-quota/left", "example-gateway/today", "example-today/needs"]);
    expect(hub.mounts).toEqual(["example-quota/left"]);
    press(byLabel(t("extensions-overviewarrange.show", { name: "Usage today" })));
    press(byText(t("extensions-overviewarrange.done")));
    expect(order()).toEqual(["example-quota/left", "example-gateway/today"]);
    expect(hub.mounts).not.toContain("example-today/needs");
  });

  it("all hidden: no row at all, and the button to arrange them stays", () => {
    arrange(CARDS.map((c) => ({ extension: c.extension, id: c.id, hidden: true })));
    act(() => root.render(<><OverviewArrangeButton on={false} onClick={() => {}} />{body(false)}</>));
    expect(host.querySelector("section")).toBeNull();
    expect(byLabel(t("home.arrange"))?.getAttribute("aria-pressed")).toBe("false");
    expect(hub.mounts).toEqual([]);
  });

  it("labels the single Arrange button and guides a first visit without extension cards (#33069)", () => {
    hub.cards = [];
    const visit = (on: boolean): void => root.render(
      <>
        <OverviewArrangeButton on={on} onClick={() => visit(!on)} />
        <OverviewBody editing={on} onDone={() => visit(false)} sections={sections()} />
      </>,
    );
    act(() => visit(false));
    const button = byLabel(t("home.arrange")) as HTMLButtonElement;
    expect(button.labels?.[0].textContent).toBe(t("home.arrange_label") + t("home.arrange_guide"));
    expect(document.activeElement).not.toBe(button);
    button.focus();
    press(button.labels?.[0]);
    expect(button.getAttribute("aria-pressed")).toBe("true");
    const editor = host.querySelector("[data-overview-arrange]")!;
    expect(document.activeElement).toBe(editor.querySelector("h2"));
    expect(editor.querySelector("h2")?.textContent).toBe(t("home.arrange"));
    expect(editor.textContent).toContain(t("extensions-overviewarrange.sections_hint"));
    expect(editor.textContent).not.toContain(t("extensions-overviewarrange.hint"));
    expect(editor.querySelector('[role="status"]')?.textContent).toBe(t("extensions-overviewarrange.selected", { selected: SECTIONS.length, total: SECTIONS.length }));
    press(byText(t("extensions-overviewarrange.done")));
    expect(document.activeElement).toBe(button);
    expect(button.getAttribute("aria-pressed")).toBe("false");
    expect(saved).toEqual([]);
  });

  it("offers guidance on demand, describes the switches and always reopens folded without saving", () => {
    hub.cards = [];
    draw(true);
    const guide = () => byText(t("extensions-overviewarrange.start"))!;
    const toggle = () => byLabel(t("extensions-overviewarrange.show", { name: TITLES.knowledge }))!;
    expect(guide().getAttribute("aria-expanded")).toBe("false");
    expect(host.textContent).not.toContain(t("extensions-overviewarrange.ask_example"));
    expect(toggle().hasAttribute("aria-describedby")).toBe(false);
    guide().focus();
    press(guide());
    expect(document.activeElement).toBe(guide());
    expect(guide().getAttribute("aria-expanded")).toBe("true");
    const help = document.getElementById(guide().getAttribute("aria-controls")!)!;
    expect(help.textContent).toContain(t("extensions-overviewarrange.ask_example"));
    expect(help.textContent).toContain(t("overview-morning.follow"));
    expect(help.textContent).toContain(t("settings.start_page"));
    expect(help.textContent).not.toContain(t("extensions-overviewarrange.optional_cards"));
    expect(document.getElementById(toggle().getAttribute("aria-describedby")!)?.textContent).toBe(t("extensions-overviewarrange.notes"));
    press(guide());
    expect(toggle().hasAttribute("aria-describedby")).toBe(false);
    press(guide());
    press(byText(t("extensions-overviewarrange.done")));
    draw(true);
    expect(guide().getAttribute("aria-expanded")).toBe("false");
    expect(toggle().hasAttribute("aria-describedby")).toBe(false);
    expect(saved).toEqual([]);
  });

  it("previews only selected names in order and preserves widths, hidden cards and unavailable entries", () => {
    const future = { section: "later_section", hidden: true };
    const missing = { extension: "other", id: "unavailable", span: "full" as const };
    const wide = { ...savedCards[0], span: "full" as const };
    const hidden = { ...savedCards[1], hidden: true };
    arrange([wide, future, hidden, missing, savedCards[2]]);
    draw(true);
    const mounted = [...hub.mounts];
    press(byText(t("extensions-overviewarrange.start")));
    expect(host.textContent).toContain(t("extensions-overviewarrange.optional_cards"));
    const preview = () => host.querySelector('[data-overview-arrange] [aria-live="polite"]')?.textContent;
    expect(preview()).toBe([...SECTIONS.map((key) => TITLES[key]), "Usage today", "Needs me"].join(" → "));
    expect(saved).toEqual([]);
    press(byLabel(t("extensions-overviewarrange.earlier", { name: TITLES.knowledge })));
    press(byLabel(t("extensions-overviewarrange.show", { name: TITLES.computers })));
    expect(preview()).toBe([TITLES.knowledge, TITLES.tokens, TITLES.persona, "Usage today", "Needs me"].join(" → "));
    expect(saved).toHaveLength(2);
    expect(saved.at(-1)).toEqual(expect.arrayContaining([wide, hidden, future, missing]));
    expect(hub.mounts).toEqual(mounted);
    press(byText(t("extensions-overviewarrange.reset")));
    expect(preview()).toContain("Quota left");
    press(byText(t("extensions-overviewarrange.undo")));
    expect(preview()).not.toContain("Quota left");
    expect(saved.at(-1)).toEqual(saved[1]);
  });

  it("guides an empty selection without loading hidden cards or moving focus when a switch changes", () => {
    arrange([...savedCards.map((card) => ({ ...card, hidden: true })), ...SECTIONS.map((section) => ({ section, hidden: true }))]);
    draw(true);
    const editor = host.querySelector("[data-overview-arrange]")!;
    const status = editor.querySelector('[role="status"]')!;
    expect(editor.textContent).toContain(t("extensions-overviewarrange.hint"));
    expect(status.textContent).toBe(t("extensions-overviewarrange.none"));
    press(byText(t("extensions-overviewarrange.start")));
    expect(editor.textContent).toContain(t("extensions-overviewarrange.empty_order"));
    expect(saved).toEqual([]);
    const toggle = byLabel(t("extensions-overviewarrange.show", { name: TITLES.knowledge }))!;
    toggle.focus();
    press(toggle);
    expect(document.activeElement).toBe(toggle);
    expect(status.textContent).toBe(t("extensions-overviewarrange.selected", { selected: 1, total: SECTIONS.length + CARDS.length }));
    press(toggle);
    expect(status.textContent).toBe(t("extensions-overviewarrange.none"));
    expect(hub.mounts).toEqual([]);
    expect(saved).toHaveLength(2);
  });
});

describe("arranging them", () => {
  it("moves a card earlier and later with its arrows, the ends disabled", () => {
    draw(true);
    // the first card goes on past the sections above it (#10905; the cards last by default, #11147): the first of those
    // is the end, and the last card
    expect(byLabel(t("extensions-overviewarrange.earlier", { name: "Usage today" }))).toHaveProperty("disabled", false);
    expect(byLabel(t("extensions-overviewarrange.earlier", { name: TITLES.computers }))).toHaveProperty("disabled", true);
    expect(byLabel(t("extensions-overviewarrange.later", { name: "Needs me" }))).toHaveProperty("disabled", true);
    press(byLabel(t("extensions-overviewarrange.later", { name: "Usage today" })));
    expect(saved.at(-1)?.map((e) => ("id" in e ? e.id : e.section))).toEqual(["left", "today", "needs"]);
    expect(order()).toEqual(["example-quota/left", "example-gateway/today", "example-today/needs"]);
    press(byLabel(t("extensions-overviewarrange.earlier", { name: "Needs me" })));
    expect(order()).toEqual(["example-quota/left", "example-today/needs", "example-gateway/today"]);
    expect(getOverviewPrefs().map((e) => ("id" in e ? e.id : e.section))).toEqual(["left", "needs", "today"]);
  });

  it("a card dragged onto another takes its place", () => {
    draw(true);
    const drag = (type: string, el: HTMLElement) => {
      const e = new Event(type, { bubbles: true, cancelable: true });
      Object.defineProperty(e, "dataTransfer", { value: { setData() {}, effectAllowed: "", dropEffect: "" } });
      act(() => void el.dispatchEvent(e));
    };
    const from = card("example-today/needs");
    const onto = card("example-gateway/today");
    expect(from.draggable).toBe(true);
    drag("dragstart", from);
    expect(from.dataset.drag).toBe("from");
    drag("dragover", onto);
    expect(onto.dataset.drag).toBe("over");
    expect(onto.className).toContain("data-[drag=over]:inset-ring-2 data-[drag=over]:inset-ring-accent");
    drag("drop", onto);
    drag("dragend", from);
    expect(host.querySelector("[data-drag]")).toBeNull();
    expect(order()).toEqual(["example-today/needs", "example-gateway/today", "example-quota/left"]);
    expect(saved).toHaveLength(1);
  });

  it("makes a card a full row and half again", () => {
    draw(true);
    const width = byLabel(t("extensions-overviewarrange.width", { name: "Quota left" })) as HTMLSelectElement;
    act(() => {
      width.value = "full";
      width.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(card("example-quota/left").className).toContain("col-span-full");
    expect(saved.at(-1)).toEqual([{ extension: "example-gateway", id: "today" }, { extension: "example-quota", id: "left", span: "full" }, { extension: "example-today", id: "needs" }]);
    act(() => {
      width.value = "half";
      width.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(card("example-quota/left").className).not.toContain("col-span-full");
  });

  it("hides a card (drawn as its outline, nothing of it asked for) and shows it again", () => {
    arrange(quotaHidden);
    draw(true);
    // drawn in its place while arranging, without its content
    expect(order()).toEqual(["example-quota/left", "example-gateway/today", "example-today/needs"]);
    expect(card("example-quota/left").textContent).toContain(t("extensions-overviewarrange.hidden"));
    expect(card("example-quota/left").querySelector("[data-view]")).toBeNull();
    expect(hub.mounts).not.toContain("example-quota/left");
    const show = byLabel(t("extensions-overviewarrange.show", { name: "Quota left" }))!;
    expect(show.getAttribute("aria-checked")).toBe("false");
    press(show);
    expect(hub.mounts).toContain("example-quota/left");
    expect(saved.at(-1)?.[0]).toEqual({ extension: "example-quota", id: "left" });
    press(byLabel(t("extensions-overviewarrange.show", { name: "Needs me" })));
    expect(saved.at(-1)?.[2]).toEqual({ extension: "example-today", id: "needs", hidden: true });
    // Done: the hidden one is gone from Overview
    press(byText(t("extensions-overviewarrange.done")));
    expect(order()).toEqual(["example-quota/left", "example-gateway/today"]);
  });

  it("arranging and done ask no drawn card again, and its content takes no click meanwhile", () => {
    draw();
    expect(hub.mounts).toHaveLength(3);
    draw(true);
    expect(card("example-gateway/today").querySelector("[inert]")).not.toBeNull();
    draw(false);
    expect(hub.mounts).toHaveLength(3);
    expect(card("example-gateway/today").querySelector("[inert]")).toBeNull();
    expect(card("example-gateway/today").draggable).toBe(false);
  });

  it("a card's entrance plays once: moved after it, the card does not play it again", () => {
    draw(true);
    const first = card("example-gateway/today");
    expect(first.style.animation).toContain("fade-up");
    act(() => void first.dispatchEvent(new Event("animationend", { bubbles: true })));
    expect(first.style.animation).toBe("");
    press(byLabel(t("extensions-overviewarrange.later", { name: "Usage today" })));
    expect(card("example-gateway/today")).toBe(first);
    expect(first.style.animation).toBe("");
    // one inside it ending is not the card's
    const second = card("example-quota/left");
    act(() => void second.querySelector("[data-view]")!.dispatchEvent(new Event("animationend", { bubbles: true })));
    expect(second.style.animation).toContain("fade-up");
  });

  it("Reset puts the cards back as they were, with Undo", () => {
    const list = [{ extension: "example-today", id: "needs", span: "full" as const }, { extension: "example-gateway", id: "today", hidden: true }];
    arrange(list);
    draw(true);
    press(byText(t("extensions-overviewarrange.reset")));
    expect(saved.at(-1)).toEqual([]);
    expect(order()).toEqual(["example-gateway/today", "example-quota/left", "example-today/needs"]);
    expect(byText(t("extensions-overviewarrange.reset"))).toBeUndefined();
    press(byText(t("extensions-overviewarrange.undo")));
    expect(saved.at(-1)).toEqual(list);
    expect(order()).toEqual(["example-today/needs", "example-gateway/today", "example-quota/left"]);
  });

  // review of #9778, P1: Undo put the old arrangement back over a newer one
  it("Undo leaves a newer arrangement alone and says so: one from another device, or another tab", () => {
    const list = [{ extension: "example-today", id: "needs", span: "full" as const }];
    const phone = [{ extension: "example-quota", id: "left", hidden: true }];
    for (const elsewhere of [() => adoptOverview(phone), () => arrange(phone)]) {
      arrange(list);
      draw(true);
      saved = [];
      press(byText(t("extensions-overviewarrange.reset")));
      act(elsewhere);
      press(byText(t("extensions-overviewarrange.undo")));
      expect(getOverviewPrefs()).toEqual(phone);
      expect(saved).toEqual([[]]); // nothing written over it
      expect(document.body.textContent).toContain(t("extensions-overviewarrange.undo_stale"));
      expect(order()[0]).toBe("example-quota/left");
    }
  });

  // review of #9778, P2: a newer arrangement that is none too was taken for the one Reset left
  it("an older Reset's Undo leaves a newer one alone: reset, arranged again, reset again", () => {
    const list = [{ extension: "example-today", id: "needs", span: "full" as const }];
    arrange(list);
    draw(true);
    press(byText(t("extensions-overviewarrange.reset")));
    press(byLabel(t("extensions-overviewarrange.later", { name: "Usage today" }))); // arranged again
    press(byText(t("extensions-overviewarrange.reset")));
    const undos = [...document.querySelectorAll<HTMLElement>("button")].filter((b) => b.textContent === t("extensions-overviewarrange.undo"));
    expect(undos).toHaveLength(2);
    saved = [];
    press(undos[0]); // the first Reset's
    expect(getOverviewPrefs()).toEqual([]);
    expect(saved).toEqual([]);
    expect(document.body.textContent).toContain(t("extensions-overviewarrange.undo_stale"));
    press(undos[1]); // the second's still puts back what it reset
    expect(saved).toEqual([[{ extension: "example-quota", id: "left" }, { extension: "example-gateway", id: "today" }, { extension: "example-today", id: "needs" }]]);
  });

  // review of #9778, P2: another tab clearing storage, signing out or removing another sign-in's copy refused Undo
  it("Undo still puts back after storage events that leave this sign-in's copy as Reset left it", () => {
    const list = [{ extension: "example-today", id: "needs", span: "full" as const }];
    const key = scopedKey(feedCacheScope(), "overview.cards")!;
    arrange(list);
    draw(true);
    press(byText(t("extensions-overviewarrange.reset")));
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: "persona.feed.another:overview.cards", oldValue: JSON.stringify(list), newValue: null }));
      window.dispatchEvent(new StorageEvent("storage", { key, oldValue: null, newValue: null })); // nothing of it changed
      window.dispatchEvent(new StorageEvent("storage", { key: null })); // storage cleared: this sign-in held no copy
    });
    saved = [];
    press(byText(t("extensions-overviewarrange.undo")));
    expect(saved).toEqual([list]);
  });

  it("a clear of storage that held this sign-in's copy is newer for Undo, one another tab just wrote too", () => {
    const list = [{ extension: "example-today", id: "needs", span: "full" as const }];
    // nothing drawn reads the copy (Reset's toast outlives Overview): the store still knows what it held
    const before = overviewRevision();
    act(() => {
      arrange(list);
      window.dispatchEvent(new StorageEvent("storage", { key: null }));
    });
    expect(overviewRevision()).toBe(before + 2);
  });

  it("says where the arrangement is kept: every device, or this browser only", () => {
    draw(true);
    const head = () => host.querySelector("[data-overview-arrange]")!.textContent;
    expect(head()).toContain(t("settings.start_page_footer_synced"));
    act(() => noteOverviewKept(false));
    expect(head()).toContain(t("settings.start_page_footer_local"));
    act(() => noteOverviewKept(true));
    act(() => noteSectionsLocal(true)); // a default manager of #9745: the cards follow, the sections stay here
    expect(head()).toContain(t("extensions-overviewarrange.sections_local"));
    act(() => noteSectionsLocal(false));
    expect(head()).toContain(t("settings.start_page_footer_synced"));
    hub.synced = false; // a hub without the route
    draw(true);
    expect(head()).toContain(t("settings.start_page_footer_local"));
  });
});

describe("Overview's own sections (#10905)", () => {
  const CARD_KEYS = ["example-gateway/today", "example-quota/left", "example-today/needs"];
  // what is drawn, top to bottom: the cards by key, the sections by id, a section's bar while arranging as `bar:<id>`
  const drawnOrder = () =>
    [...host.querySelectorAll<HTMLElement>("[data-extension-card],[data-home-section],[data-overview-section],[data-mark]")].map(
      (el) => el.dataset.extensionCard ?? el.dataset.homeSection ?? (el.dataset.overviewSection ? `bar:${el.dataset.overviewSection}` : `mark:${el.dataset.mark}`),
    );
  const bar = (id: SectionId) => host.querySelector<HTMLElement>(`[data-overview-section="${id}"]`)!;
  const cardsThenSections = (o: OverviewEntry[]) => o.map((e) => ("id" in e ? e.id : e.section));
  const OTHER_SECTIONS: OverviewEntry[] = SECTIONS.filter((x) => x !== "knowledge").map((x) => ({ section: x }));
  // Knowledge first, then the other sections and the cards as they were: the user's target arrangement
  const KNOWLEDGE_FIRST: OverviewEntry[] = [{ section: "knowledge" }, ...OTHER_SECTIONS, ...savedCards];

  it("without an arrangement: the sections in their order, then the cards (#11147); Loading where the sections begin, what comes after Knowledge after it", () => {
    act(() => root.render(body(false, { start: <i data-mark="loading" />, after: { knowledge: <i data-mark="quiet" /> } })));
    expect(drawnOrder()).toEqual(["mark:loading", ...SECTIONS.slice(0, 3), "mark:quiet", "persona", ...CARD_KEYS]);
  });

  it("Knowledge moved first (here, or on another device): right under the greeting, above Computers, the rest as they were", () => {
    arrange(KNOWLEDGE_FIRST);
    act(() => root.render(body(false, { start: <i data-mark="loading" /> })));
    expect(drawnOrder()).toEqual(["mark:loading", "knowledge", "computers", "tokens", "persona", ...CARD_KEYS]);
    // the cards are still one row
    expect(host.querySelectorAll("section")).toHaveLength(1);
  });

  it("the cards moved above every section: Loading still comes where the sections begin, under them", () => {
    arrange([...savedCards, ...SECTIONS.map((x) => ({ section: x }))]);
    act(() => root.render(body(false, { start: <i data-mark="loading" /> })));
    expect(drawnOrder()).toEqual([...CARD_KEYS, "mark:loading", ...SECTIONS]);
  });

  it("a hidden section is not drawn, what comes after Knowledge still is; every section can be hidden", () => {
    arrange([...SECTIONS.map((x) => ({ section: x, hidden: x !== "tokens" })), ...savedCards]);
    act(() => root.render(body(false, { after: { knowledge: <i data-mark="quiet" /> } })));
    expect(drawnOrder()).toEqual(["tokens", "mark:quiet", ...CARD_KEYS]);
    act(() => arrange([...SECTIONS.map((x) => ({ section: x, hidden: true })), ...savedCards]));
    act(() => root.render(body(false)));
    expect(drawnOrder()).toEqual(CARD_KEYS);
  });

  it("a section between cards splits them into two rows, each laid out on its own, each with its heading; they fold as one", () => {
    arrange([{ extension: "example-gateway", id: "today" }, { section: "knowledge" }, { extension: "example-quota", id: "left" }, { extension: "example-today", id: "needs" }, ...OTHER_SECTIONS]);
    draw();
    expect(drawnOrder().slice(0, 4)).toEqual(["example-gateway/today", "knowledge", "example-quota/left", "example-today/needs"]);
    const rows = [...host.querySelectorAll("section")];
    expect(rows).toHaveLength(2);
    // a lone half card keeps item 76's rule; the two after the section go two a row
    expect(rows[0].querySelector("div[id]")!.className).not.toContain("md:grid-cols-2");
    expect(rows[1].querySelector("div[id]")!.className).toContain("md:grid-cols-2");
    // each row says how many cards it shows (#11148); folding one folds them all, and opens them all again
    expect(rows.map((r) => r.querySelector("h2")!.nextElementSibling?.textContent)).toEqual(["1", "2"]);
    press(rows[1].querySelector("button[aria-expanded]"));
    expect(cards()).toEqual([]);
    expect([...host.querySelectorAll("section button[aria-expanded]")].map((b) => b.getAttribute("aria-expanded"))).toEqual(["false", "false"]);
    press(host.querySelector("section button[aria-expanded]"));
    expect(order()).toEqual(["example-gateway/today", "example-quota/left", "example-today/needs"]);
  });

  it("arranging: each section is a bar in its place, even with no rows now; every one has its switch, none is only moved", () => {
    empty = ["computers", "tokens"];
    draw(true);
    expect(drawnOrder()).toEqual([...SECTIONS.map((x) => `bar:${x}`), ...CARD_KEYS]);
    for (const x of SECTIONS) expect(bar(x).textContent).toContain(TITLES[x]);
    // a switch the user can reach on every bar, and no unseen stand-in for one, nor "always shown"
    const reachable = (id: SectionId) => [...bar(id).querySelectorAll("[role=switch]")].filter((x) => !x.closest("[aria-hidden]"));
    for (const x of SECTIONS) {
      expect(reachable(x)).toHaveLength(1);
      expect(bar(x).querySelector("[aria-hidden] [role=switch]")).toBeNull();
      expect(bar(x).textContent).not.toContain(t("extensions-overviewarrange.always_shown"));
    }
    // the first section's earlier and the last card's later are the ends
    expect(byLabel(t("extensions-overviewarrange.earlier", { name: TITLES.computers }))).toHaveProperty("disabled", true);
    expect(byLabel(t("extensions-overviewarrange.earlier", { name: "Usage today" }))).toHaveProperty("disabled", false);
    expect(byLabel(t("extensions-overviewarrange.later", { name: "Needs me" }))).toHaveProperty("disabled", true);
  });

  it("Knowledge dropped on Computers takes its place, first; the list then names every section, and Done keeps it there", () => {
    draw(true);
    const drag = (type: string, el: HTMLElement) => {
      const e = new Event(type, { bubbles: true, cancelable: true });
      Object.defineProperty(e, "dataTransfer", { value: { setData() {}, effectAllowed: "", dropEffect: "" } });
      act(() => void el.dispatchEvent(e));
    };
    expect(bar("knowledge").draggable).toBe(true);
    drag("dragstart", bar("knowledge"));
    drag("dragover", bar("computers"));
    expect(bar("computers").dataset.drag).toBe("over");
    drag("drop", bar("computers"));
    drag("dragend", bar("knowledge"));
    expect(host.querySelector("[data-drag]")).toBeNull();
    expect(saved).toHaveLength(1);
    expect(saved[0]).toEqual(KNOWLEDGE_FIRST);
    expect(drawnOrder()[0]).toBe("bar:knowledge");
    // the cards stayed drawn: nothing of them is asked again
    expect(hub.mounts).toHaveLength(3);
    press(byText(t("extensions-overviewarrange.done")));
    expect(drawnOrder().slice(0, 2)).toEqual(["knowledge", "computers"]);
    expect(hub.mounts).toHaveLength(3);
  });

  it("a card moves on past the sections with its arrows, and a section past the cards", () => {
    draw(true);
    press(byLabel(t("extensions-overviewarrange.earlier", { name: "Usage today" })));
    expect(cardsThenSections(saved.at(-1)!)).toEqual(["computers", "tokens", "knowledge", "today", "persona", "left", "needs"]);
    press(byLabel(t("extensions-overviewarrange.later", { name: TITLES.persona })));
    expect(cardsThenSections(saved.at(-1)!).slice(-3)).toEqual(["left", "persona", "needs"]);
  });

  it("hides a section (its bar an outline) and shows it again; after Done it is not drawn", () => {
    draw(true);
    press(byLabel(t("extensions-overviewarrange.show", { name: TITLES.tokens })));
    expect(saved.at(-1)?.find((e) => "section" in e && e.section === "tokens")).toEqual({ section: "tokens", hidden: true });
    expect(bar("tokens").className).toContain("shadow-hairline");
    expect(bar("tokens").textContent).toContain(t("extensions-overviewarrange.section_hidden"));
    press(byText(t("extensions-overviewarrange.done")));
    expect(drawnOrder()).not.toContain("tokens");
    draw(true);
    press(byLabel(t("extensions-overviewarrange.show", { name: TITLES.tokens })));
    expect(saved.at(-1)?.find((e) => "section" in e && e.section === "tokens")).toEqual({ section: "tokens" });
  });

  it("moving only cards, with the sections where they are by default, writes only cards (a manager of #9745 keeps it)", () => {
    draw(true);
    press(byLabel(t("extensions-overviewarrange.earlier", { name: "Needs me" })));
    expect(saved.at(-1)).toEqual([{ extension: "example-gateway", id: "today" }, { extension: "example-today", id: "needs" }, { extension: "example-quota", id: "left" }]);
  });

  it("a section this web does not have (a newer web's) stays where it was when this one changes the arrangement", () => {
    arrange([{ section: "later_section" }, ...KNOWLEDGE_FIRST]);
    draw(true);
    expect(drawnOrder()).not.toContain("bar:later_section");
    press(byLabel(t("extensions-overviewarrange.later", { name: "Usage today" })));
    expect(cardsThenSections(saved.at(-1)!)).toEqual(["later_section", "knowledge", "computers", "tokens", "persona", "left", "today", "needs"]);
  });

  it("Reset shows all sections and cards, and Undo restores the pre-upgrade arrangement", () => {
    const savedLayout = [{ section: "knowledge" }, { section: "computers" }, savedCards[1]];
    arrange(savedLayout);
    draw();
    expect(drawnOrder()).toEqual(["knowledge", "computers", "example-quota/left"]);
    draw(true);
    expect(bar("persona").textContent).toContain(t("extensions-overviewarrange.section_hidden"));
    press(byText(t("extensions-overviewarrange.reset")));
    expect(saved.at(-1)).toEqual([]);
    expect(drawnOrder()).toEqual([...SECTIONS.map((x) => `bar:${x}`), ...CARD_KEYS]);
    draw();
    expect(drawnOrder()).toEqual([...SECTIONS, ...CARD_KEYS]);
    press(byText(t("extensions-overviewarrange.undo")));
    expect(saved.at(-1)).toEqual(savedLayout);
    expect(drawnOrder()).toEqual(["knowledge", "computers", "example-quota/left"]);
  });
});

describe("per-assistant Overview card isolation and non-destructive editing (#18655)", () => {
  it("remounts same-ID cards on assistant switch (never reusing stale gone state) and hides cards on an assistant with none", () => {
    setRosterDefault("home");
    hub.cardsByManager = {
      home: [place("example-quota", "left", "Home Quota")],
      work: [place("example-quota", "left", "Work Quota")],
      empty: [],
    };
    // Home's card triggers onMissing (gone = true); Work's card with the same ID must still render cleanly.
    hub.missing = new Set(["home:example-quota/left"]);
    draw();
    expect(card("example-quota/left")).toBeNull();
    expect(hub.mountedByManager).toEqual([{ key: "example-quota/left", manager: "home" }]);

    act(() => chooseManager("work"));
    expect(card("example-quota/left")).not.toBeNull();
    expect(card("example-quota/left").querySelector("[data-view]")?.getAttribute("data-manager")).toBe("work");
    expect(hub.mountedByManager).toEqual([
      { key: "example-quota/left", manager: "home" },
      { key: "example-quota/left", manager: "work" },
    ]);

    act(() => chooseManager("empty"));
    expect(host.querySelector("[data-overview-cards]")).toBeNull();
    expect(cards()).toEqual([]);
  });

  it("editing and saving Overview layout under Assistant B preserves Assistant A's card order, hidden, and span", () => {
    setRosterDefault("home");
    hub.cardsByManager = {
      home: [place("ext-home", "a", "Home A"), place("ext-home", "b", "Home B")],
      work: [place("ext-work", "x", "Work X"), place("ext-work", "y", "Work Y")],
    };

    // Arrange under Assistant A (home): move Home B before Home A, widen Home B to full, hide Home A
    draw(true);
    press(byLabel(t("extensions-overviewarrange.earlier", { name: "Home B" })));
    const widthB = byLabel(t("extensions-overviewarrange.width", { name: "Home B" })) as HTMLSelectElement;
    act(() => {
      widthB.value = "full";
      widthB.dispatchEvent(new Event("change", { bubbles: true }));
    });
    press(byLabel(t("extensions-overviewarrange.show", { name: "Home A" })));
    expect(order()).toEqual(["ext-home/b", "ext-home/a"]);
    expect(card("ext-home/b").className).toContain("col-span-full");

    // Switch to Assistant B (work), show Work Y, move it before Work X and widen it
    act(() => chooseManager("work"));
    expect(order()).toEqual(["ext-work/x", "ext-work/y"]);
    press(byLabel(t("extensions-overviewarrange.show", { name: "Work Y" })));
    press(byLabel(t("extensions-overviewarrange.earlier", { name: "Work Y" })));
    const widthY = byLabel(t("extensions-overviewarrange.width", { name: "Work Y" })) as HTMLSelectElement;
    act(() => {
      widthY.value = "full";
      widthY.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(order()).toEqual(["ext-work/y", "ext-work/x"]);
    expect(card("ext-work/y").className).toContain("col-span-full");

    // Switch back to Assistant A (home) and leave arranging mode: A's order, span, and hidden state are intact
    act(() => chooseManager("home"));
    draw(false);
    expect(order()).toEqual(["ext-home/b"]);
    expect(card("ext-home/b").className).toContain("col-span-full");
    expect(card("ext-home/a")).toBeNull();
  });
});
