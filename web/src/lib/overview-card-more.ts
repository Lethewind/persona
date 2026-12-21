// Overview's half of lib/overview-cards.ts: arranging the cards and sections for drawing (arrangeOverview and the
// keys it works by), saving an arrangement and the hooks that redraw on a change. It loads with Overview, its editor
// and the layout settings; lib/overview-cards.ts keeps the stored arrangement the first screen reads at the hello.

import { useSyncExternalStore } from "react";
import { ALWAYS_SHOWN, getOverviewPrefs, isSection, keep, listeners, overviewKept, revision, SECTIONS, sectionsLocal, told } from "./overview-cards";
import type { ArrangedItem, OverviewCard, OverviewEntry, SectionId } from "./overview-cards";

const DEFAULT_SECTIONS: readonly SectionId[] = ["computers", "tokens", "knowledge", "persona"];

/** A card's key: `<extension>/<id>`. */
export const cardKey = (c: { extension: string; id: string }) => `${c.extension}/${c.id}`;
/** A section's key: `section:<id>`, never a card's (a card's has a "/"). */
export const sectionKey = (id: string) => `section:${id}`;
export const entryKey = (e: OverviewEntry) => (isSection(e) ? sectionKey(e.section) : cardKey(e));

// Only the installed extensions' original slot gets the empty-layout default. The hub reserves
// leading "-" for its own providers (extmgr/pages_hook.go). A kept page is offered only after
// "Show on Overview", itself a choice. Explicit layout entries always win, including hidden ones.
function showUnplacedCard(card: OverviewCard, customized: boolean): boolean {
  if (card.extension === "-pages" && /^g_[0-9a-f]{16}$/.test(card.id)) return true;
  return !customized && card.placement === "overview_card" && !card.extension.startsWith("-");
}

/** Overview's cards and sections in the user's arrangement: the named ones in their place, hidden and wide as chosen;
 *  new sections follow their default predecessor and new cards follow the last named card in the editor.
 *  Empty and reset layouts share the original defaults. Newly added Core entries start hidden. */
export function arrangeOverview<T extends OverviewCard>(cards: readonly T[], prefs: readonly OverviewEntry[]): ArrangedItem<T>[] {
  const byKey = new Map<string, T>();
  for (const c of cards) if (!byKey.has(cardKey(c))) byKey.set(cardKey(c), c);
  const out: ArrangedItem<T>[] = [];
  const placed = new Set<string>();
  for (const e of prefs) {
    const key = entryKey(e);
    if (placed.has(key)) continue; // named twice
    if (isSection(e)) {
      if (!(SECTIONS as readonly string[]).includes(e.section)) continue; // a newer web's
      out.push({ section: e.section as SectionId, key, hidden: e.hidden === true && !ALWAYS_SHOWN.includes(e.section) });
    } else {
      const card = byKey.get(key);
      if (!card) continue; // not there now
      out.push({ card, key, hidden: e.hidden === true, span: e.span === "full" ? "full" : "half" });
    }
    placed.add(key);
  }
  const customized = prefs.length > 0;
  // Only this web's sections count: a newer web's, kept after Reset, does not make it an arrangement of sections.
  const hasSections = out.some((i) => "section" in i);
  SECTIONS.forEach((id, i) => {
    const key = sectionKey(id);
    if (placed.has(key)) return;
    const hidden = hasSections || !DEFAULT_SECTIONS.includes(id);
    out.splice(i ? out.findIndex((x) => x.key === sectionKey(SECTIONS[i - 1])) + 1 : 0, 0, { section: id, key, hidden });
  });
  const last = out.findLastIndex((i) => "card" in i);
  let at = last < 0 ? out.length : last + 1;
  for (const [key, card] of byKey) {
    if (!placed.has(key)) out.splice(at++, 0, { card, key, hidden: !showUnplacedCard(card, customized), span: "half" });
  }
  return out;
}

export const overviewRevision = () => revision;

/** Keeps `list` as the arrangement and sends it to the hub (none: the cards as they always were). */
export function saveOverview(list: OverviewEntry[]) {
  keep(list);
  told?.(list);
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

export const useOverviewPrefs = () => useSyncExternalStore(subscribe, getOverviewPrefs, getOverviewPrefs);
export const useOverviewKept = () => useSyncExternalStore(subscribe, overviewKept, overviewKept);
export const useSectionsLocal = () => useSyncExternalStore(subscribe, sectionsLocal, sectionsLocal);
