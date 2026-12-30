// What a chat does with a history told anew (lib/history-carry.ts): reads it back to its reader, gives what they had
// opened its new names and puts their item where it was. Loaded with the history matching, after the first screen.
import type { RefObject } from "react";
import { api } from "../../lib/api";
import { lineOfItem } from "../../lib/chat-search";
import { carriedNames, carryReader, matchItems, OLDER_TURNS, reachReader, stepsTo, type CarriedReader } from "../../lib/history-carry";
import { reconcileHistoryTail } from "../../lib/transcript-reconcile";
import type { Item, ItemsPage } from "../../lib/types";
import { bumpExpandedVersion, drawnTo, keptOpen } from "./expanded";
import { chatLineRow, type SemanticAnchor } from "./virtual/anchors";

/** How often one history is read back to the reader when it never gets to show (more came than is kept meanwhile). */
const MAX_READ_BACKS = 3;
/** How long a summary that mounts under another name is drawn as far as the reader is. */
const DRAWN_TO_MS = 3_000;
/** How long the reader's item is waited for before its row is drawn. */
const LAND_MS = 1_500;

/** Each kept choice under a chat's scope moves to the name `rename` gives its key, and goes when it gives none; opened
 *  ranges by their line numbers. `reader`: how far into a turn's summary the reader is, drawn at once when it mounts
 *  under its new name (work-budget.ts). */
export function rekeyExpanded(scope: string, rename: (key: string) => string | undefined, renumber: (seq: number) => number | undefined, reader?: { turn: string; steps: number }) {
  const group = reader && `${scope}work-turn-seg:${reader.turn}`, until = Date.now() + DRAWN_TO_MS;
  drawnTo.steps = reader && ((key) => (Date.now() < until && (key === group || key?.startsWith(`${group}:`)) ? reader.steps : 0));
  for (const map of keptOpen.choices) {
    const mine = [...map].filter(([key]) => key.startsWith(scope));
    for (const [key] of mine) map.delete(key);
    for (const [key, open] of mine) {
      const to = rename(key.slice(scope.length));
      if (to !== undefined) map.set(scope + to, open);
    }
  }
  const ranges = keptOpen.ranges.get(scope)?.flatMap(([from, through]): [number, number][] => {
    const [a, b] = [renumber(from), renumber(through)];
    return a === undefined || b === undefined ? [] : [[a, b]];
  });
  if (ranges) keptOpen.ranges.set(scope, ranges);
  bumpExpandedVersion();
}

/** Finds the reader's row once it is drawn, and how far it is from where it was: nothing yet, or `row` missing when it
 *  came too late. */
export type FindCarried = (el: HTMLElement) => { row?: Element; at: number; off: number } | undefined;
export interface Carried {
  reader?: CarriedReader;
  /** The last item when it only has another name (nothing new came in). */
  last?: string;
  /** Where the reader's item goes in the new rows: the anchor to hold, and how to find its row once it is drawn. */
  place?: (was: SemanticAnchor, lines: Parameters<typeof lineOfItem>[0], items: Item[]) => { anchor: SemanticAnchor; find: FindCarried } | undefined;
}

function placeReader(reader: CarriedReader, was: SemanticAnchor, lines: Parameters<typeof lineOfItem>[0], items: Item[]) {
  const line = lineOfItem(lines, items, reader.id);
  if (!line) return undefined;
  // The same item goes where it was. One before it, when the item is gone, starts there, or at the view's top.
  const inRow = reader.exact && reader.from === was.itemId, at = reader.exact ? was.offset : Math.max(0, was.offset - was.intraOffset);
  const rowAt = inRow ? was.offset - was.intraOffset : at, id = inRow || !reader.exact ? reader.id : undefined, until = performance.now() + LAND_MS;
  const find: FindCarried = (el) => {
    const row = chatLineRow(el, line);
    if (!row) return undefined;
    if (performance.now() > until) return { at: 0, off: 0 };
    const item = id === undefined ? row : row.querySelector(`[data-items~="${CSS.escape(id)}"]`), to = item ?? row, top = item ? at : rowAt;
    return { row: to, at: top, off: to.getBoundingClientRect().top - el.getBoundingClientRect().top - top };
  };
  return { anchor: { ...was, segmentId: line, itemId: reader.id, offset: at, intraOffset: inRow ? was.intraOffset : 0 }, find };
}

/** What one read of a chat (useTranscript's effect) shares with this. */
export interface CarryOver {
  chat: string;
  path: string;
  items: RefObject<Item[]>;
  reading: RefObject<(() => readonly string[] | undefined) | undefined>;
  opened: RefObject<Map<string, NonNullable<Item["fold"]> & { seq: number }>>;
  history: RefObject<string>;
  hasMore: RefObject<boolean>;
  covered: RefObject<number | undefined>;
  replacing: RefObject<boolean>;
  /** Whether a page may take the rows' place now, its clear line being this chat's. */
  sure: (page: ItemsPage) => boolean;
  /** The old rows stay up from here on, while the history `told` is read. */
  begin: (told: string) => void;
}

export function carryOver({ chat, path, items, reading, opened, history, hasMore, covered, replacing, sure, begin }: CarryOver) {
  let reached: Item[] = []; // the placeholders whose steps came with the page
  let backs = { history: "", times: 0 }; // how often a history was read back and did not get to show: a busy chat can outrun it
  let stop: AbortController | undefined;
  let brought: ItemsPage | undefined;
  /** A page of a changed history while the reader is above the end, that joins the loaded rows nowhere, so that all of
   *  them would go (transcript-reconcile.ts). */
  const replacesAll = (p: ItemsPage) => (replacing.current || Boolean(p.history && history.current && p.history !== history.current)) &&
    !p.fallback && !p.more_after && Boolean(p.items?.length) && items.current.length > 0 && sure(p) && Boolean(reading.current?.()?.length) &&
    !reconcileHistoryTail({
      prevItems: items.current, prevHistory: history.current, prevCommittedToSeq: covered.current,
      prevHasMore: hasMore.current, expanded: opened.current, page: p, pushes: [],
    }).reconciled;
  return {
    /** The rows shown give way to `next`: what the reader was at and had opened goes by the new history's names. Only the
     *  chat itself does this: another view of the session (Background activity) shares what is opened. */
    carry(next: Item[]): Carried | undefined {
      const prev = items.current, last = next.at(-1);
      if (!reading.current || !prev.length || !last) return undefined;
      const found = matchItems(prev, next), ids = reading.current();
      const names = carriedNames(prev, found), reader = ids && carryReader(prev, next, found, ids);
      rekeyExpanded(`${chat}:`, names.key, names.line, reader && stepsTo(next, reader.id));
      backs.times = 0;
      return {
        reader,
        last: [...found.values()].includes(last) ? last.id : undefined,
        place: reader && ((was, lines, rows) => placeReader(reader, was, lines, rows)),
      };
    },
    /** Another view of the session read `p`, and only the newest turns: this one has to read anew, back to its reader. */
    missed: (p: ItemsPage) => p !== brought && !(backs.history === p.history && backs.times >= MAX_READ_BACKS) && replacesAll(p),
    stop: () => stop?.abort(),
    /** The page shows: the steps that came with it stay open. */
    shown() {
      for (const { id, seq, fold } of reached.splice(0)) if (fold) opened.current.set(id, { ...fold, seq });
    },
    /** The newest page, read back to what the reader looks at when it would take all rows' place. */
    async readBack(p: ItemsPage, pageQuery: string, signal: AbortSignal): Promise<ItemsPage> {
      brought = p;
      if (signal.aborted || !replacesAll(p)) return p;
      const told = p.history ?? "";
      backs = { history: told, times: backs.history === told ? backs.times + 1 : 1 };
      if (backs.times > MAX_READ_BACKS) return p;
      if (!replacing.current) begin(told);
      const mine = stop = new AbortController(), end = () => mine.abort();
      signal.addEventListener("abort", end);
      const ask = (query: string, asked: AbortSignal) => api<ItemsPage>(`${path}/items?${query}`, { signal: asked, dedupe: false });
      const older = pageQuery.replace(/\bturns=\d+/, `turns=${OLDER_TURNS}`);
      try {
        const back = await reachReader({
          prev: () => items.current, page: p, reading: () => reading.current?.(), opened: opened.current, signal: mine.signal,
          older: (before, asked) => ask(`${older}&before_seq=${before}`, asked),
          range: (from, through, asked) => ask(`from_seq=${from}&through_seq=${through}&lazy_images=1`, asked),
        });
        reached = back.opened;
        return brought = back.page;
      } finally {
        signal.removeEventListener("abort", end);
        if (stop === mine) stop = undefined;
      }
    },
  };
}
