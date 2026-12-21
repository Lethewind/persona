// The sidebar's pages as the user arranged them (Settings › General › Sidebar pages, docs/web/web.md "The sidebar's pages"): their order, which
// stay in the list and which wait under More, and the groups they are in (#9071). Kept on the hub for every device of
// the user where it has the route (lib/start-page.ts reads it at the hello and is told each change here), and in this
// browser as its copy (and alone on a hub without it).
//
// Groups: the built-in Pages group ("") and the ones extensions' nav_pages name (`group` of the place), and the user's
// own ("u:<id>"). A page goes in the group the user moved it to, else its extension's, else Pages. A group the user
// removes gives its pages back to where they would be without it; nothing is ever lost.
//
// Single source of truth for visibility across the desktop sidebar, collapsed rail, phone drawer, and Settings ›
// General › Sidebar pages: everyday built-in pages (`TOP_PAGES`) stay in the list by default; extension pages whose
// manifest names an active group stay in that group while fewer than EXTENSION_CAP extension pages are in the list;
// every other eligible page (Settings, feature-module pages, and ungrouped extension pages) waits under
// More until switched on or moved into a group. Settings remains reachable from More, the assistant menu, ⌘K, and the
// mobile tab bar. More appears only while it holds pages.
//
// The edits only Settings and its layout editor make (ordering, moving, turning a page on, the user's groups, putting
// back a reset) and inList are in lib/sidebar-page-more.ts, which loads with them.
import { useSyncExternalStore } from "react";
import { feedCacheScope, scopedKey } from "./feed-cache";
import { isExtensionPage, sidebarPageEnabled } from "./sidebar-eligibility";
export { sidebarPageEnabled } from "./sidebar-eligibility";
import { isProtectedNavPage } from "./sidebar-display";

const KEY = "sidebar.pages";

/** Everyday built-in pages that stay in the sidebar list by default (unless moved to a group or put under More). A page
 *  can also be one by itself (`top`): Tasks and Personal To-dos while they stand in To-dos' place (lib/todos-split.ts,
 *  #24893). */
export const TOP_PAGES: ReadonlySet<string> = new Set(["home", "inbox", "todos"]);

/** How many extension pages the list takes before the next ones wait under More (the user's own choices aside). */
export const EXTENSION_CAP = 3;

/** A group in the user's order: its id ("" Pages, "u:<id>" the user's own, else an extension's) and the title the user
 *  gave it (none: its own). */
export type PageGroup = { id: string; title?: string };

/** What the user chose: an order (keys, the first ones first) and, per key, shown in the list or put under More; the
 *  groups in their order, the group a page was moved to, and the extensions' groups removed. */
export type SidebarPrefs = { order: string[]; shown: string[]; hidden: string[]; more?: boolean; groups?: PageGroup[]; assign?: Record<string, string>; removed?: string[] };

const NONE: SidebarPrefs = { order: [], shown: [], hidden: [] };

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && x !== "") : []);

/** Older Harmony clients saved their native space keys in the shared arrangement. */
export function pageKey(key: string): string {
  if (key === "knowledge") return "kb";
  if (key === "schedules") return "routines";
  if (key === "token_usage") return "machines";
  return key;
}

const pageKeys = (v: unknown): string[] => [...new Set(strings(v).map(pageKey))];

/** Choices as stored or as the hub sends them. Preserve fields this client does not edit for the next full pages write. */
export function readPrefs(v: unknown): SidebarPrefs {
  if (!v || typeof v !== "object" || Array.isArray(v)) return NONE;
  const { order, shown, hidden, more, groups, assign, removed, ...other } = v as Record<string, unknown>;
  const p: SidebarPrefs = { ...other, order: pageKeys(order), shown: pageKeys(shown), hidden: pageKeys(hidden) };
  const groupList = (Array.isArray(groups) ? groups : [])
    .filter((g): g is PageGroup => typeof g?.id === "string")
    .map(({ title, ...group }) => (title ? { ...group, title: String(title) } : group));
  const assignments = new Map<string, string>();
  for (const [key, group] of Object.entries(assign && typeof assign === "object" ? assign : {})) {
    if (typeof group !== "string") continue;
    const canonical = pageKey(key);
    if (key === canonical || !assignments.has(canonical)) assignments.set(canonical, group);
  }
  const removedIds = strings(removed);
  if (typeof more === "boolean") p.more = more;
  if (groupList.length) p.groups = groupList;
  if (assignments.size) p.assign = Object.fromEntries(assignments);
  if (removedIds.length) p.removed = removedIds;
  return p;
}

/** The stored choices (an unreadable or broken value is none). */
export function parsePrefs(raw: string | null): SidebarPrefs {
  try {
    return raw ? readPrefs(JSON.parse(raw)) : NONE;
  } catch {
    return NONE;
  }
}

/** Whether `p` holds any choice at all. */
export function chosen({ order, shown, hidden, groups, assign, removed, ...other }: SidebarPrefs): boolean {
  return Boolean(order.length || shown.length || hidden.length || groups?.length || removed?.length || Object.keys(assign ?? {}).length || Object.keys(other).length);
}

/** `keys` in the user's order: the ordered ones as ordered; one the order does not know (a page added since, a new
 *  extension) right before the page that comes after it by default, so a new extension's page lands before Settings as it
 *  would have anyway, and Settings stays last. */
export function ordered(keys: readonly string[], order: readonly string[]): string[] {
  const present = new Set(keys);
  const out = order.filter((k, i) => present.has(k) && order.indexOf(k) === i);
  const known = new Set(out);
  keys.forEach((k, i) => {
    if (known.has(k)) return;
    const next = keys.slice(i + 1).find((p) => known.has(p));
    out.splice(next === undefined ? out.length : out.indexOf(next), 0, k);
  });
  return out;
}

/** A page entry (or bare key) accepted by `inList`. */
export type SidebarPageLike = string | { k: string; modulePage?: boolean; group?: { id: string; title: string }; top?: boolean };

function listedPages(items: readonly Exclude<SidebarPageLike, string>[], prefs: SidebarPrefs): Set<string> {
  const ids = new Set(pageGroups(items, prefs).map((g) => g.id));
  const shown = new Set(prefs.shown);
  const hidden = new Set(prefs.hidden);
  const placed = (k: string) => {
    const moved = prefs.assign?.[k];
    return moved !== undefined && ids.has(moved);
  };
  let extensions = items.filter((p) => isExtensionPage(p.k) && !hidden.has(p.k) && (shown.has(p.k) || placed(p.k))).length;
  const out = new Set<string>();
  for (const p of items) {
    const { k } = p;
    if (hidden.has(k)) continue;
    if (shown.has(k) || placed(k) || TOP_PAGES.has(k) || p.top) {
      out.add(k);
    } else if (isExtensionPage(k) && p.group && ids.has(p.group.id) && extensions < EXTENSION_CAP) {
      out.add(k);
      extensions++;
    }
  }
  return out;
}

/** The pages split as the sidebar draws them: the list, then what waits under More, both in the user's order; `keys`:
 *  every page's key in that order (what a move hands to `placePage`). */
export function arrangePages<T extends { k: string; group?: { id: string; title: string } }>(pages: readonly T[], prefs: SidebarPrefs): { shown: T[]; more: T[]; keys: string[] } {
  const eligible = pages.filter((p) => sidebarPageEnabled(p, prefs));
  const byKey = new Map(eligible.map((p) => [p.k, p]));
  const keys = ordered(eligible.map((p) => p.k), prefs.order);
  const all = keys.map((k) => byKey.get(k)!);
  const listed = listedPages(all, prefs);
  return { shown: all.filter((p) => listed.has(p.k)), more: all.filter((p) => !listed.has(p.k)), keys };
}

/** One group of the sidebar's pages as drawn: its id, its title (none: Pages, which the app names) and its pages. */
export type PageSection<T> = { id: string; title?: string; pages: T[] };

/** The groups in the user's order, with their titles: Pages first unless moved, the user's own, then the extensions'
 *  (`pages`' `group`, first named first) not removed. */
export function pageGroups(pages: readonly { group?: { id: string; title: string } }[], prefs: SidebarPrefs): { id: string; title?: string }[] {
  const named = new Map<string, string>();
  for (const p of pages) if (p.group && !prefs.removed?.includes(p.group.id) && !named.has(p.group.id)) named.set(p.group.id, p.group.title);
  const out: { id: string; title?: string }[] = [];
  const add = (id: string, title?: string) => out.some((g) => g.id === id) || out.push({ id, ...(title ? { title } : {}) });
  if (!prefs.groups?.some((g) => g.id === "")) add("");
  for (const g of prefs.groups ?? []) if (g.id === "" || g.id.startsWith("u:") || named.has(g.id)) add(g.id, g.title?.trim() || named.get(g.id));
  for (const [id, title] of named) add(id, title);
  return out;
}

/** The pages split into their groups, in order, and what waits under More (drawn at the end of Pages). */
export function arrangeSections<T extends { k: string; group?: { id: string; title: string } }>(pages: readonly T[], prefs: SidebarPrefs, omitted?: ReadonlySet<string>): { sections: PageSection<T>[]; more: T[]; keys: string[] } {
  const { shown, more, keys } = arrangePages(pages, prefs);
  const groups = pageGroups(pages, prefs);
  const ids = new Set(groups.map((g) => g.id));
  const groupOf = (p: T) => {
    const moved = prefs.assign?.[p.k];
    return moved !== undefined && ids.has(moved) ? moved : p.group && ids.has(p.group.id) ? p.group.id : "";
  };
  const visible = (key: string) => !omitted?.has(key) || isProtectedNavPage(key);
  const listed = omitted?.size ? shown.filter((page) => visible(page.k)) : shown;
  return {
    sections: groups.map((group) => ({ ...group, pages: listed.filter((page) => groupOf(page) === group.id) })),
    more: omitted?.size ? more.filter((page) => visible(page.k)) : more,
    keys: omitted?.size ? keys.filter(visible) : keys,
  };
}

// ── the stored choices ───────────────────────────────────

const listeners = new Set<() => void>();
let omittedScope: string | null | undefined;
let omitted: ReadonlySet<string> = new Set();

export function readSidebarOmitted(value: unknown): ReadonlySet<string> {
  return new Set(strings(value).map(pageKey).filter((key) => !isProtectedNavPage(key)));
}

export function getSidebarOmitted(): ReadonlySet<string> {
  const owner = feedCacheScope();
  if (owner !== omittedScope) {
    omittedScope = owner;
    const key = scopedKey(owner, "sidebar-omitted");
    try {
      omitted = readSidebarOmitted(key && JSON.parse(localStorage.getItem(key) ?? "null"));
    } catch {
      omitted = new Set();
    }
  }
  return omitted;
}

export function adoptSidebarOmitted(value: unknown) {
  omittedScope = feedCacheScope();
  omitted = readSidebarOmitted(value);
  const key = scopedKey(omittedScope, "sidebar-omitted");
  if (key) {
    try {
      if (omitted.size) localStorage.setItem(key, JSON.stringify([...omitted]));
      else localStorage.removeItem(key);
    } catch {}
  }
  listeners.forEach((listener) => listener());
}

let cached: { raw: string | null; prefs: SidebarPrefs } = { raw: null, prefs: NONE };
let volatile: { raw: string | null; prefs: SidebarPrefs } | null = null;

let scope = feedCacheScope();
export function getSidebarPrefs(): SidebarPrefs {
  const now = feedCacheScope();
  if (now !== scope) {
    const previous = scope;
    scope = now;
    if (previous !== null) keep(NONE); // another sign-in must not inherit or hand over this account's copy
  }
  if (volatile) return volatile.prefs;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(KEY);
  } catch {
    // storage blocked: the defaults
  }
  if (raw !== cached.raw) cached = { raw, prefs: parsePrefs(raw) };
  return cached.prefs;
}

// The hub's copy is told each change made here (lib/start-page.ts), not the ones it sent (adoptSidebarPrefs).
export type SidebarEdit = (p: SidebarPrefs) => SidebarPrefs;
let told: ((p: SidebarPrefs, edit: SidebarEdit) => void) | null = null;
export const onSidebarPrefsSaved = (f: NonNullable<typeof told>) => void (told = f);

/** Takes the hub's choices as this browser's. */
export function adoptSidebarPrefs(v: unknown) {
  getSidebarPrefs();
  keep(readPrefs(v));
}

function save(edit: SidebarEdit) {
  const before = getSidebarPrefs();
  const p = edit(before);
  if (p === before) return;
  keep(p);
  told?.(p, edit);
}

function keep(p: SidebarPrefs) {
  const raw = chosen(p) ? JSON.stringify(p) : null;
  try {
    if (raw !== null) localStorage.setItem(KEY, raw);
    else localStorage.removeItem(KEY);
    volatile = null;
  } catch {
    volatile = { raw, prefs: p }; // storage blocked: the change lasts until the page reloads at most
  }
  cached = { raw, prefs: p };
  listeners.forEach((l) => l());
}

/** Puts page `k` in the list (`on`) or under More; the choice sticks over the default. */
export function setPageShown(k: string, on: boolean) {
  save((p) => ({ ...p, shown: on ? [...p.shown.filter((x) => x !== k), k] : p.shown.filter((x) => x !== k), hidden: on ? p.hidden.filter((x) => x !== k) : [...p.hidden.filter((x) => x !== k), k] }));
}

/** The most keys the hub takes in a list (server/internal/assistant/navigation.go sidebarPagesMost). */
const MOST_KEYS = 256;

/** `next`, the new order of the pages there are now, laid over the saved `order`: a page saved there that is not there now
 *  (its module or its Labs switch off, its extension disabled) keeps its place, so it comes back where the user put it.
 *  The pages there are take the saved places of pages there are, in their new order; the ones the saved order did not
 *  have go after them. The iPhone's editor keeps places the same way (NavigationArrangement.applying(.reorder)). Past the
 *  hub's limit, the last of the pages not there now give way. */
export function keepAbsent(order: readonly string[], next: readonly string[]): string[] {
  const now = [...new Set(next)];
  const present = new Set(now);
  const seen = new Set<string>();
  const out: string[] = [];
  let i = 0;
  for (const k of order) {
    if (seen.has(k)) continue;
    seen.add(k);
    if (!present.has(k)) out.push(k);
    else if (i < now.length) out.push(now[i++]);
  }
  out.push(...now.slice(i));
  let spare = MOST_KEYS - now.length;
  return out.length <= MOST_KEYS ? out : out.filter((k) => present.has(k) || spare-- > 0);
}

/** Where `placePage` puts a page: next to page `near` (before it, or `after` it), and in group `group` ("" the list's
 *  top, a group's id, null under More; left out: the group it is in). */
export type PagePlace = { near?: string; after?: boolean; group?: string | null };

/** Moves page `k` among `keys` (every page there is now, in the user's order) and to another group in one change, so a
 *  drag or a menu's move is one write to the hub. Moved under More it leaves any group it was moved to, so switched
 *  back on later it returns to where it would be by default; moved to a group it is in the list there. */
export function placePage(keys: readonly string[], k: string, place: PagePlace) {
  save((p) => {
    let next = p;
    if (place.near !== undefined && place.near !== k && keys.includes(place.near)) {
      const current = ordered(keys, p.order);
      const rest = current.filter((x) => x !== k);
      rest.splice(rest.indexOf(place.near) + (place.after ? 1 : 0), 0, k);
      if (rest.some((x, i) => x !== current[i])) next = { ...next, order: keepAbsent(p.order, rest) };
    }
    if (place.group === null) {
      const { [k]: _left, ...assign } = p.assign ?? {};
      next = { ...next, shown: p.shown.filter((x) => x !== k), hidden: [...p.hidden.filter((x) => x !== k), k], assign };
      if (!Object.keys(assign).length) delete next.assign;
    } else if (place.group !== undefined) {
      next = { ...next, hidden: p.hidden.filter((x) => x !== k), shown: p.shown.includes(k) ? p.shown : [...p.shown, k], assign: { ...p.assign, [k]: place.group } };
    }
    return next;
  });
}

/** Back to the defaults: order, list, More and groups as if nothing had been chosen. Returns the choices it replaced,
 *  for an Undo (`undoSidebarReset`). */
export function resetSidebarPrefs(): SidebarPrefs {
  const before = getSidebarPrefs();
  save(() => ({ ...NONE }));
  return before;
}

/** A Reset's Undo: puts `before` back unless a newer arrangement (this device's or another's, through the hub) has
 *  taken the defaults' place meanwhile; false then, and nothing changes. */
export function undoSidebarReset(before: SidebarPrefs): boolean {
  if (chosen(getSidebarPrefs())) return false;
  save(() => before);
  return true;
}

// ── groups (#9071) ───────────────────────────────────────
// `ids` is the groups' order as drawn (pageGroups): the first change to it writes the whole order down.

const listed = (ids: readonly string[], p: SidebarPrefs): PageGroup[] => {
  const order = p.groups?.map((g) => g.id) ?? [];
  if (!order.includes("")) order.unshift("");
  return ordered(ids, order).map((id) => p.groups?.find((g) => g.id === id) ?? { id });
};

/** Removes group `id`: its pages go back to where they would be without it (their extension's group, else Pages). An
 *  extension's group stays away until Reset. Pages cannot be removed. */
export function removePageGroup(id: string) {
  if (!id) return;
  save((p) => {
    const assign = Object.fromEntries(Object.entries(p.assign ?? {}).filter(([, g]) => g !== id));
    return { ...p, groups: (p.groups ?? []).filter((g) => g.id !== id), assign, removed: id.startsWith("u:") ? p.removed : [...(p.removed ?? []).filter((g) => g !== id), id] };
  });
}

/** Takes page `k` out of the group it was moved to, back where the default puts it. */
export function clearPageGroup(k: string) {
  save((p) => {
    if (p.assign?.[k] === undefined) return p;
    const assign = { ...p.assign };
    delete assign[k];
    return { ...p, assign };
  });
}

/** Moves page `k` into group `id` ("" Pages) and clears any explicit hide so the moved page appears there. */
export function setPageGroup(k: string, id: string) {
  save((p) => ({ ...p, hidden: p.hidden.filter((x) => x !== k), assign: { ...p.assign, [k]: id } }));
}

if (typeof window !== "undefined") {
  // another tab changed it
  window.addEventListener("storage", (e) => {
    if (e.key === KEY || e.key === null) {
      volatile = null;
      listeners.forEach((l) => l());
    }
  });
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

export function useSidebarPrefs(): SidebarPrefs {
  return useSyncExternalStore(subscribe, getSidebarPrefs, () => cached.prefs);
}

export const useSidebarOmitted = () => useSyncExternalStore(subscribe, getSidebarOmitted, getSidebarOmitted);

// For lib/sidebar-page-more.ts only: the Settings half, which loads with Settings rather than with the first screen.
export { listedPages, save, listed };
