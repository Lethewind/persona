import { requestRoute } from "../lib/card-focus";
import { requestHome, requestHomeMachine, SESSIONS_CROSS_MACHINE_HIERARCHY_FEATURE, SESSIONS_HIERARCHY_FEATURE } from "../lib/child-sessions";
import { defaultManager } from "../lib/manager-choice";
import { stateOf } from "../lib/format";
import { orderPending } from "../lib/pending-order";
import { withWorkView, type Route } from "../lib/router";
import type { AnsweredCard } from "../lib/store";
import { supervisorHeldOnly, userCards } from "../lib/supervisor-held";
import type { Interaction } from "../lib/types";
import { answeredSessions } from "./assistant/answered-lookup";

import { t } from "../i18n";
import { api, isAppTooOld } from "../lib/api";
import { PAGE_SIZE, type ListPage } from "../lib/session-list";
import { getState, onHubEvent } from "../lib/store";
import type { Session } from "../lib/types";

type Read = (path: string, signal: AbortSignal) => Promise<ListPage<Session>>;
const readPage: Read = (path, signal) => api<ListPage<Session>>(path, { signal });

/** Read the whole *pending* work set. The scope excludes the main/health chats on the hub; an independent work
 * conversation can have Assistant=true and still belong here. Never use the app's recent-session window. */
export async function readPendingWorkSessions(manager: string | undefined, signal: AbortSignal, read: Read = readPage,
  features: readonly string[] = getState().features) {
  const pending = await pendingPages(manager, signal, read);
  if (!features.includes(SESSIONS_HIERARCHY_FEATURE)) return pending;
  // The ordinary filter sees the child's own wait. Only a roots read filters parents by folded state.
  // Keep the original issuer rows for privacy checks and the work sidebar.
  const key = (s: Session, mid = s.machine_id, sid = s.session_id) => JSON.stringify([s.manager || defaultManager(), mid, sid]);
  const listed = new Set(pending.sessions.map((s) => key(s)));
  const missing = new Set<string>();
  for (const child of pending.sessions) {
    if (!child.folded_under || child.hidden_by_directory) continue;
    const id = key(child, requestHomeMachine(child), requestHome(child));
    if (!listed.has(id)) missing.add(id);
  }
  if (!missing.size) return pending;
  const roots = await pendingPages(manager, signal, read, features);
  return { ...pending, homes: roots.sessions.filter((s) => missing.has(key(s))) };
}

async function pendingPages(manager: string | undefined, signal: AbortSignal, read: Read, roots?: readonly string[]) {
  const sessions: Session[] = [];
  const cursors = new Set<string>();
  let revision: string | undefined;
  let cursor: string | undefined;
  do {
    const query = new URLSearchParams({ scope: "work", state: "needs_you", summary: "1", limit: String(PAGE_SIZE) });
    if (roots) query.set("roots", "1");
    if (roots?.includes(SESSIONS_CROSS_MACHINE_HIERARCHY_FEATURE)) query.set("cross_machine_hierarchy", "1");
    if (manager) query.set("manager", manager);
    if (cursor) query.set("cursor", cursor);
    const page = await read(`/sessions?${query}`, signal);
    signal.throwIfAborted();
    if (!Array.isArray(page?.sessions) || !page.revision || (revision !== undefined && page.revision !== revision) ||
        typeof page.has_more !== "boolean" || (page.has_more && (!page.next_cursor || !page.sessions.length || cursors.has(page.next_cursor)))) {
      throw new Error(t("paged-agents.invalid_page"));
    }
    revision = page.revision;
    sessions.push(...page.sessions);
    cursor = page.has_more ? page.next_cursor : undefined;
    if (cursor) cursors.add(cursor);
  } while (cursor);
  return { sessions, revision };
}

const EMPTY: Session[] = [];
// Coalesce list hints from active sessions; an in-flight read gets at most one trailing read.
const REFRESH_DELAY = 750;
const RETRY_DELAY = 3000;

export type Snapshot = { sessions: Session[]; homes?: Session[]; loaded: boolean; error: boolean; retry: () => void };
const initial: Snapshot = { sessions: EMPTY, loaded: false, error: false, retry: () => {} };

// Overview, the drawer and the work sidebar share a single read and refresh loop per assistant.
// Release the snapshot (and any in-flight read) with the last subscriber.
function pendingSource(manager: string | undefined) {
  let snapshot = initial;
  const listeners = new Set<() => void>();
  const publish = (next: Snapshot) => {
    snapshot = next;
    for (const notify of listeners) notify();
  };
  let stop: () => void;
  const start = () => {
    const abort = new AbortController();
    let revision: string | undefined;
    let reading = false, dirty = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const schedule = (delay = REFRESH_DELAY) => {
      if (isAppTooOld()) return;
      dirty = true;
      if (!reading && timer === undefined && document.visibilityState !== "hidden") timer = setTimeout(() => void refresh(), delay);
    };
    const refresh = async () => {
      timer = undefined;
      if (abort.signal.aborted || !dirty || document.visibilityState === "hidden" || isAppTooOld()) return;
      reading = true;
      dirty = false;
      let delay = REFRESH_DELAY;
      try {
        const next = await readPendingWorkSessions(manager, abort.signal);
        revision = next.revision;
        publish({ ...next, loaded: true, error: false, retry });
      } catch {
        if (abort.signal.aborted) return;
        publish({ ...snapshot, error: true, retry });
        if (!isAppTooOld()) {
          dirty = true;
          delay = RETRY_DELAY;
        }
      } finally {
        reading = false;
        if (dirty && !abort.signal.aborted && !isAppTooOld()) schedule(delay);
      }
    };
    const offList = onHubEvent("sessions_list", (msg) => { if (revision === undefined || revision !== msg?.revision) schedule(); });
    const offHello = onHubEvent("hello", () => schedule());
    const onVisible = () => { if (dirty && document.visibilityState !== "hidden") schedule(0); };
    document.addEventListener("visibilitychange", onVisible);
    const retry = () => {
      clearTimeout(timer);
      timer = undefined;
      schedule(0);
    };
    void refresh();
    return () => {
      abort.abort();
      clearTimeout(timer);
      offList();
      offHello();
      document.removeEventListener("visibilitychange", onVisible);
    };
  };
  return {
    get: () => snapshot,
    subscribe(listener: () => void) {
      listeners.add(listener);
      if (listeners.size === 1) stop = start();
      return () => {
        listeners.delete(listener);
        if (!listeners.size) {
          stop();
          snapshot = initial;
          sources.delete(manager);
        }
      };
    },
  };
}

const sources = new Map<string | undefined, ReturnType<typeof pendingSource>>();

export function pendingFor(manager: string | undefined) {
  return {
    get: () => sources.get(manager)?.get() ?? initial,
    subscribe(listener: () => void) {
      const source = sources.get(manager) ?? pendingSource(manager);
      sources.set(manager, source);
      return source.subscribe(listener);
    },
  };
}

export * as projection from "./overview/overview-actions";

export interface SidebarPendingRow {
  key: string;
  machineId: string;
  session?: Session;
  cards: Interaction[];
  to: Route;
}

const sessionKey = (mid: string, sid: string) => `session:${JSON.stringify([mid, sid])}`;

/** The current assistant's pending cards and sessions that still need attention without a card. */
export function sidebarPending(sessions: Session[], interactions: Interaction[], answered: Record<string, AnsweredCard>): SidebarPendingRow[] {
  const bySession = new Map(sessions.map((s) => [sessionKey(s.machine_id, s.session_id), s]));
  const rows = new Map<string, SidebarPendingRow>();
  // a card a task's supervisor holds is not the user's yet (lib/supervisor-held.ts), nor is an agent waiting only on such
  const cards = [...new Map(userCards(interactions).map((ix) => [ix.id, ix])).values()];
  const held = supervisorHeldOnly(interactions);
  for (const ix of cards.sort((a, b) => (b.created_at ?? "").localeCompare(a.created_at ?? "") || a.id.localeCompare(b.id))) {
    // a child session's card is its parent's (#5120): one row per parent, opening the parent
    const homeMid = requestHomeMachine(ix);
    const key = ix.session_id ? sessionKey(homeMid, requestHome(ix)) : `request:${ix.id}`;
    const existing = rows.get(key);
    if (existing) {
      existing.cards.push(ix);
      continue;
    }
    const to = requestRoute(ix);
    // A remembered terminal view cannot answer a card; the conversation can.
    rows.set(key, { key, machineId: homeMid, session: bySession.get(key), cards: [ix], to: to.name === "session" ? withWorkView({ ...to, view: "chat" }, true) : to });
  }
  const waiting = answeredSessions(sessions, cards, answered)
    .filter((s) => stateOf(s) === "needs_you");
  for (const s of waiting) {
    const homeMid = requestHomeMachine(s);
    const home = requestHome(s);
    const key = sessionKey(homeMid, home);
    if (held.has(`${homeMid}/${home}`)) continue;
    if (!rows.has(key)) rows.set(key, { key, machineId: homeMid, session: bySession.get(key) ?? s, cards: [], to: { name: "session", mid: homeMid, sid: home, view: "chat", work: true } });
  }
  // Urgency class first, then the longest wait within it (#8167); the row set above is unchanged by the ordering.
  return orderPending([...rows.values()]);
}
