// Shelved to-dos brought back by hand (#3156, docs/assistant/todo-status-sop.md "Shelving"): the moment of the restore
// counts as activity, so the to-do leaves Shelved and goes back only after another 48 hours without a move. A hub that
// keeps restores (feature `todo_view`, PUT /api/v1/todos/{id}/restored) is told, so the manager's tray and every device
// read it as the to-do's restored_at (#25810 D4); this browser keeps it too (localStorage), at once and for a hub
// without it. Nothing of the to-do changes or is deleted.

import { useCallback, useSyncExternalStore } from "react";
import { api, enc } from "./api";
import { stampedHeaders } from "./manager-choice";
import { getState, hubHas } from "./store";
import { isPersonalDomainRow } from "./todo-domain-wire";
import { SHELVE_AFTER_MS } from "./todo-triage";

const KEY = "persona.todos.restored";
const listeners = new Set<() => void>();
let cache: ReadonlyMap<string, number> | undefined;

function read(): ReadonlyMap<string, number> {
  if (cache) return cache;
  const out = new Map<string, number>();
  try {
    const raw = JSON.parse(localStorage.getItem(KEY) ?? "{}") as Record<string, unknown>;
    for (const [id, at] of Object.entries(raw)) if (typeof at === "number" && Number.isFinite(at)) out.set(id, at);
  } catch {
    // a broken value is as none
  }
  cache = out;
  return out;
}

/** Restores to-do id now: kept until it would be shelved again anyway; older restores are dropped as it is written. */
export function restoreTodo(id: string, now = Date.now()): void {
  const next = new Map<string, number>();
  for (const [k, at] of read()) if (now - at < SHELVE_AFTER_MS) next.set(k, at);
  next.set(id, now);
  cache = next;
  try {
    localStorage.setItem(KEY, JSON.stringify(Object.fromEntries(next)));
  } catch {
    // storage full or off: the restore holds for this page only
  }
  for (const l of listeners) l();
  tellHub(id);
}

/** The hub keeps restores (PUT /api/v1/todos/{id}/restored, #10226). */
const RESTORE_FEATURE = "todo_view";
/** The restores told to the hub, by to-do id: when (ms). */
const told = new Map<string, number>();

/** Tells the hub of the restore, once per restore; a hub or manager without the route answers 404, and the restore
 *  stays this browser's. */
function tellHub(id: string): void {
  const { features, todos } = getState();
  const at = read().get(id);
  if (at === undefined || told.get(id) === at || !hubHas(features, RESTORE_FEATURE)) return;
  told.set(id, at);
  const todo = todos.find((item) => item.id === id);
  const manager = todo?.manager;
  const headers = stampedHeaders(manager);
  // Personal-domain rows use the module's narrow restore route; AI/Core tasks stay on the safe legacy route until
  // the server adds PUT /tasks/{id}/restored (PR-W1 scope).
  const path = isPersonalDomainRow(todo)
    ? `/modules/personal-todos/items/${enc(id)}/restored`
    : `/todos/${enc(id)}/restored`;
  void api(path, { method: "PUT", headers }).catch(() => told.delete(id));
}

/** Tells the hub of the restores this browser kept before it did (once each, #25810 D4): those of open to-dos the hub
 *  has no later restore of. The hub's moment for them is now, which keeps them out of Shelved a little longer. */
export function tellHubOfKeptRestores(): void {
  const { todos } = getState();
  for (const [id, at] of read()) {
    const todo = todos.find((t) => t.id === id);
    const hubAt = todo?.restored_at ? Date.parse(todo.restored_at) : 0;
    if (todo && !todo.done_at && !(hubAt >= at)) tellHub(id);
  }
}

function subscribe(l: () => void): () => void {
  listeners.add(l);
  const onStorage = (e: StorageEvent) => {
    if (e.key !== KEY) return;
    cache = undefined;
    l();
  };
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(l);
    window.removeEventListener("storage", onStorage);
  };
}

/** The restores (to-do id → when) and the function that restores one. */
export function useRestoredTodos(): [ReadonlyMap<string, number>, (id: string) => void] {
  const map = useSyncExternalStore(subscribe, read, read);
  return [map, useCallback((id: string) => restoreTodo(id), [])];
}

/** For tests: forget the cached value. */
export function resetRestoredCache(): void {
  cache = undefined;
}
