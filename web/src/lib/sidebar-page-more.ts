// The Settings half of lib/sidebar-pages.ts: which pages are in the list (inList, for Settings' page lists) and the
// edits only Settings and its layout editor make (ordering and moving pages, turning a page on, the user's groups,
// putting back a reset). It loads with them; the sidebar itself reads lib/sidebar-pages.ts.

import { sidebarPageEnabled } from "./sidebar-eligibility";
import { keepAbsent, listed, listedPages, placePage, save } from "./sidebar-pages";
import type { PageGroup, SidebarPageLike, SidebarPrefs } from "./sidebar-pages";

/** Whether each page is in the sidebar list rather than waiting under More: explicit hidden/shown choices win, then a
 *  page assigned to a valid group stays in the list, then `TOP_PAGES`, then extension pages whose manifest names an
 *  active group while fewer than `EXTENSION_CAP` extension pages are in the list (counted in the order shown). */
export function inList(pages: readonly SidebarPageLike[], prefs: SidebarPrefs): Set<string> {
  const items = pages.map((p) => (typeof p === "string" ? { k: p } : p)).filter((p) => sidebarPageEnabled(p, prefs));
  return listedPages(items, prefs);
}

/** A page the user has just turned on in Settings (Messages, Starred, the workflow board, a feature module's page)
 *  goes in the list on top, where they see it, unless they already put it somewhere (under More or in a group):
 *  their own placement wins (the owner, 2026-12-01). */
export function showTurnedOnPage(k: string) {
  save((p) => p.shown.includes(k) || p.hidden.includes(k) || p.assign?.[k] !== undefined ? p : { ...p, shown: [...p.shown, k] });
}

/** The whole order, as the list now has it (`keys`: every page there is now); a page not there now keeps its place. */
export function setPageOrder(keys: readonly string[]) {
  save((p) => ({ ...p, order: keepAbsent(p.order, keys) }));
}

/** Moves `k` one place up (-1) or down (+1) among `keys` (the order shown). */
export function movePage(keys: readonly string[], k: string, by: -1 | 1) {
  const i = keys.indexOf(k);
  const j = i + by;
  if (i < 0 || j < 0 || j >= keys.length) return;
  placePage(keys, k, { near: keys[j], after: by === 1 });
}

/** Puts back choices as they were (a removed group's Undo). */
export const restoreSidebarPrefs = (p: SidebarPrefs) => save(() => p);

/** Fill the saved slots of the visible groups. Groups from other assistants keep their slots and metadata. */
function withPageGroups(p: SidebarPrefs, visible: PageGroup[]): SidebarPrefs {
  const stored = p.groups ?? [];
  const order = stored.map((g) => g.id);
  if (!order.includes("")) order.unshift(""); // Pages is first until explicitly moved.
  const byId = new Map([...stored, ...visible].map((g) => [g.id, g]));
  const groups = keepAbsent(order, visible.map((g) => g.id)).map((id) => byId.get(id) ?? { id });
  return { ...p, groups };
}

/** Makes a group of the user's own at the end, named `title`; its id. */
export function addPageGroup(ids: readonly string[], title: string): string {
  const id = `u:${Date.now().toString(36)}${Math.floor(Math.random() * 1296).toString(36)}`;
  save((p) => withPageGroups(p, [...listed(ids, p), { id, title: title.trim() }]));
  return id;
}

/** Names group `id` `title` (a blank one gives an extension's group its own name back). */
export function renamePageGroup(ids: readonly string[], id: string, title: string) {
  save((p) => {
    const name = title.trim();
    const groups = listed(ids, p).map((g) => {
      if (g.id !== id) return g;
      const { title: _previous, ...group } = g;
      return name ? { ...group, title: name } : group;
    });
    return withPageGroups(p, groups);
  });
}

/** Moves group `id` one place up (-1) or down (+1). */
export function movePageGroup(ids: readonly string[], id: string, by: -1 | 1) {
  const near = ids[ids.indexOf(id) + by];
  if (!ids.includes(id) || near === undefined) return;
  save((p) => {
    const groups = listed(ids, p);
    const moved = groups.find((g) => g.id === id)!;
    const rest = groups.filter((g) => g.id !== id);
    rest.splice(rest.findIndex((g) => g.id === near) + (by === 1 ? 1 : 0), 0, moved);
    return withPageGroups(p, rest);
  });
}
