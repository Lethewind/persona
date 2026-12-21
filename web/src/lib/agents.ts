import { storedValue, storeValue } from "./compatibility";
// "Personal agents": the Lark gateway's paired personal agents through the hub's /api/v1/agents (docs/protocol/protocol.md). A session id is
// "<source>:<sessionKey>" and bridge keys contain "/", so the whole id is percent-encoded in paths.
// What only the Agents page and the cards around it use is in lib/agent-more.ts, which loads with them.
import { useSyncExternalStore } from "react";
import { t } from "../i18n";
import { api, credentialOwner, errorText, invalidateInFlightGets } from "./api";
import { afterFirstMessages, isFirstScreenGateOpen } from "./first-screen-gate";
import { SessionList, compareListIds } from "./session-list";
import type { MarkedAgent } from "./agent-kind";
import { toast } from "../ui/atoms";

export interface AgentSession {
  id: string;
  source: string;
  sessionKey: string;
  accountId?: string;
  provider: string;
  title: string;
  kind?: string;
  canSend: boolean;
  unreadCount: number;
  rankTimeMs: number;
  hasAvatar?: boolean;
  avatarVersion?: string;
  /** The latest message as the source lists it (older sources leave it out), and whether the user sent it. */
  previewText?: string;
  previewIsMine?: boolean;
  /** When the user pinned it at the source; 0 or absent: not pinned there. */
  onTopRankTimeMs?: number;
  /** What is left of the account's allowance at its service, when the source knows (quotaGauge reads it). */
  quota?: AgentQuota;
}

/** A source's account allowance as the hub passes it on (server/internal/agents/wire.go AgentQuota). */
export interface AgentQuota {
  state: string;
  /** What is left as a fraction (0–1). */
  remaining?: number | null;
  /** What is left as a percentage (0–100). */
  percent?: number | null;
  tone?: string;
  kind?: string;
  label?: string;
  /** When it resets: epoch ms or an ISO date. */
  resetsAt?: number | string | null;
  checkedAt?: number | string | null;
  source?: string;
  sourceNote?: string;
  stale?: boolean;
  /** The source's own "show it" flag. Not read: older accounts say false while they have a real figure. */
  show?: boolean;
  [more: string]: unknown;
}

/** How a charge is drawn: ok, low (20% or less), exhausted (nothing left), stale (an old reading, muted). */
export type QuotaTone = "ok" | "low" | "exhausted" | "stale";
export interface QuotaGauge {
  /** 0–1. */
  level: number;
  percent: number;
  tone: QuotaTone;
  resetsAt?: number;
}

// Blocks are open-ended: text and tool-call are known, anything else is shown raw.
export interface AgentBlock {
  type: string;
  text?: string;
  name?: string;
  status?: string;
  summary?: string;
  input?: unknown;
  [k: string]: unknown;
}

export interface AgentMessage {
  externalId: string;
  sessionKey?: string;
  role: string;
  blocks: AgentBlock[];
  createTimeMs: number;
  position: number;
  local?: { clientId: string; status: string };
}

export interface MessagePage {
  session?: AgentSession;
  messages: AgentMessage[];
  hasMore: boolean;
  nextCursor?: string;
}

export interface AgentOutboxEntry {
  clientId: string;
  sessionId?: string;
  preview?: string;
  length?: number;
  origin?: string;
  status: string;
  error?: string;
  attempts?: number;
  createdAt?: string;
  updatedAt?: string;
}

export interface SendResult {
  outbox: AgentOutboxEntry;
  duplicate: boolean;
  upstream?: AgentMessage;
}

export const agentPath = (id: string) => `/agents/sessions/${encodeURIComponent(id)}`;

export function fetchSessions() {
  return api<{ sessions: AgentSession[] | null }>("/agents/sessions").then((r) => r.sessions ?? []);
}

// A source's setup state (agents.Setup* on the hub): why a reachable source has nothing to list yet.
export interface AgentSourceStatus {
  source: string;
  enabled: boolean;
  error?: string;
  setup?: "missing" | "disabled" | "no_accounts" | string;
  accounts?: AgentAccount[];
}

/** One of a source's accounts as `/agents` lists it: the personal list's Browse by account groups by `accountId`. */
export interface AgentAccount {
  accountId: string;
  provider?: string;
  displayName?: string;
  status?: string;
  sessionCount?: number;
  hasAvatar?: boolean;
  avatarVersion?: string;
}

const SETUP_HINTS: Record<string, string> = {
  missing: t("lib-agents.setup_missing"),
  disabled: t("lib-agents.setup_disabled"),
  no_accounts: t("lib-agents.setup_no_accounts"),
};

/** What to do so the sources list agents, or why one can't: one line per source that is not set up or is failing. */
export const setupHints = (sources: AgentSourceStatus[]) => sources.flatMap((x) => (x.setup && SETUP_HINTS[x.setup] ? [SETUP_HINTS[x.setup]] : x.error ? [x.error] : []));

export function fetchSources() {
  return api<{ sources: AgentSourceStatus[] | null }>("/agents").then((r) => r.sources ?? []);
}

// "Remove from list" (POST …/hide): the conversation stays in its source and comes back by itself when it gets a new
// message; …/unhide brings it back by hand. Hidden ones are left out of the list and its counts by the hub.
export function hideSession(id: string) {
  return api(`${agentPath(id)}/hide`, { method: "POST" });
}
export function unhideSession(id: string) {
  return api(`${agentPath(id)}/unhide`, { method: "POST" });
}

// Removed here and not yet re-pulled from the hub: rows leave the list at once, and come back if the hub refuses.
let goingIds: ReadonlySet<string> = new Set();
const goingListeners = new Set<() => void>();
function setGoing(next: ReadonlySet<string>) {
  goingIds = next;
  goingListeners.forEach((l) => l());
}
export function useGoingIds(): ReadonlySet<string> {
  return useSyncExternalStore(
    (l) => {
      goingListeners.add(l);
      return () => goingListeners.delete(l);
    },
    () => goingIds,
  );
}

/** What the hub does for a remove / restore; tests swap it. */
export interface HideDeps {
  hide: (id: string) => Promise<unknown>;
  unhide: (id: string) => Promise<unknown>;
  refresh: () => Promise<unknown>;
  notify: (text: string, tone: "ok" | "error", action?: { label: string; run: () => void }) => void;
}

/** "Remove from list": the row goes at once; the toast offers Undo; a refusal puts it back and says why. */
export async function removeAgentSession(s: Pick<AgentSession, "id" | "title">, deps: HideDeps): Promise<boolean> {
  const title = s.title || t("lib-format.untitled_session");
  setGoing(new Set([...goingIds, s.id]));
  try {
    await deps.hide(s.id);
    deps.notify(t("lib-agents.removed_toast", { title }), "ok", { label: t("lib-agents.undo"), run: () => void restoreAgentSession(s, deps) });
    return true;
  } catch (e) {
    deps.notify(t("lib-agents.hide_failed", { error: errorText(e) }), "error");
    return false;
  } finally {
    await deps.refresh().catch(() => {});
    const next = new Set(goingIds);
    next.delete(s.id);
    setGoing(next);
  }
}

/** "Restore": back in the list. */
export async function restoreAgentSession(s: Pick<AgentSession, "id" | "title">, deps: HideDeps): Promise<boolean> {
  const title = s.title || t("lib-format.untitled_session");
  try {
    await deps.unhide(s.id);
    deps.notify(t("lib-agents.restored_toast", { title }), "ok");
    return true;
  } catch (e) {
    deps.notify(t("lib-agents.unhide_failed", { error: errorText(e) }), "error");
    return false;
  } finally {
    await deps.refresh().catch(() => {});
  }
}

// ── pure helpers (tested) ───────────────────────────────

const PROVIDER_LABEL: Record<string, string> = { grok_bot: "Grok Bot", muse: "Muse", muse2api: "Muse", cue: "Cue", dots: "Dots", claude_duet: "Claude Duet", gemini_tasks: "Gemini", gemini_app: "Gemini for Mac", groq: "Groq" };
export function providerLabel(p: string): string {
  if (p === "bot") return t("lib-agents.bot");
  return PROVIDER_LABEL[p] ?? (p || t("lib-agents.other"));
}

// The agent mark (ui/AgentMark.tsx) a provider's product is drawn with, only where the provider is that product's own
// agent. Dots and Grok Bot are different products: they draw their labels' letters, never ChatGPT's or Grok's marks.
const PROVIDER_MARK: Record<string, MarkedAgent> = { claude_duet: "claude", gemini_tasks: "gemini", gemini_app: "gemini" };

/** The `agent` to hand AgentMark for a provider: its product's mark, else its label, whose first letter is drawn ("" would
 *  be Claude Code's). */
export function providerMarkAgent(p: string): string {
  return PROVIDER_MARK[p] ?? providerLabel(p);
}

/** What the personal list knows of the account a group is keyed by: its name and provider. The name is the account's own
 *  (`displayName`), else its provider's label; an account `/agents` does not list is named after the provider of its
 *  loaded sessions, and only one known nowhere by its id. `provider` is "" when nothing says which it is. */
export function accountGroup(id: string, sources: readonly AgentSourceStatus[] | null | undefined, sessions: readonly Pick<AgentSession, "accountId" | "provider">[]): { name: string; provider: string } {
  for (const src of sources ?? []) {
    for (const a of Array.isArray(src.accounts) ? src.accounts : []) {
      if (!a || typeof a !== "object" || a.accountId !== id) continue;
      const provider = typeof a.provider === "string" ? a.provider : "";
      const named = typeof a.displayName === "string" ? a.displayName.trim() : "";
      if (named) return { name: named, provider };
      if (provider) return { name: providerLabel(provider), provider };
    }
  }
  const provider = sessions.find((s) => s.accountId === id && s.provider)?.provider ?? "";
  return provider ? { name: providerLabel(provider), provider } : { name: id, provider: "" };
}

export type AccountAvatarTarget =
  | { kind: "account"; source: string; accountId: string; avatarVersion?: string }
  | { kind: "session"; id: string; avatarVersion?: string };

/** Where a personal account's proxied avatar comes from: the account's own hub-proxied avatar when `/agents` reports
 *  one, else a loaded session of that account that carries one (preferring a main session), else null. */
export function accountAvatar(
  id: string,
  sources: readonly AgentSourceStatus[] | null | undefined,
  sessions: readonly Pick<AgentSession, "id" | "accountId" | "kind" | "hasAvatar" | "avatarVersion">[],
): AccountAvatarTarget | null {
  for (const src of sources ?? []) {
    if (!src.source) continue;
    for (const a of Array.isArray(src.accounts) ? src.accounts : []) {
      if (a && typeof a === "object" && a.accountId === id && a.hasAvatar) {
        return { kind: "account", source: src.source, accountId: id, avatarVersion: a.avatarVersion };
      }
    }
  }
  const match = sessions.find((s) => s.accountId === id && s.hasAvatar && s.kind === "main")
    ?? sessions.find((s) => s.accountId === id && s.hasAvatar);
  return match ? { kind: "session", id: match.id, avatarVersion: match.avatarVersion } : null;
}

export const totalUnread = (list: AgentSession[]) => list.reduce((n, s) => n + (s.unreadCount || 0), 0);

export type BlockView =
  | { kind: "text"; text: string }
  | { kind: "reaction"; emoji: string }
  | { kind: "tool"; name: string; detail: string }
  | { kind: "attachment"; name: string; image: boolean; url: string | null }
  | { kind: "raw"; json: string };

export const messageText = (m: AgentMessage) => m.blocks.filter((b) => b.type === "text").map((b) => b.text ?? "").join("\n");

// A message typed here and not yet seen in the session. It keeps its clientId so a retry is idempotent on the hub.
export interface Outgoing {
  clientId: string;
  text: string;
  /** When the message was first typed; a same-id retry keeps it. */
  at: number;
  /** The local or hub status change, whichever this entry last reconciled. */
  updatedAt: number;
  status: "sending" | "sent" | "failed";
  error?: string;
  attempts?: number;
}

// Persisted messages lose the clientId (externalId changes from local:<clientId>), so a local bubble is dropped once
// a user message with the same text, no older than it was typed (with clock slack), shows up.
export function pendingOutgoing(out: Outgoing[], messages: AgentMessage[], slackMs = 120_000): Outgoing[] {
  const used = new Set<string>();
  return out.filter((o) => {
    if (o.status === "failed" || o.status === "sending") return true;
    const m = messages.find((x) => !used.has(x.externalId) && x.role === "user" && x.createTimeMs >= o.at - slackMs && messageText(x).trim() === o.text.trim());
    if (!m) return true;
    used.add(m.externalId);
    return false;
  });
}

// ── session list store, refreshed on the hub's {"type":"agents"} event ─

type ListState = { sessions: AgentSession[]; loaded: boolean; error: string; hints: string[]; sources: AgentSourceStatus[] | null };
let list: ListState = { sessions: [], loaded: false, error: "", hints: [], sources: null };
const listeners = new Set<() => void>();
const emit = (p: Partial<ListState>) => {
  list = { ...list, ...p };
  listeners.forEach((l) => l());
};

let bounded = false;
export const personalOrder = (a: AgentSession, b: AgentSession) => b.rankTimeMs - a.rankTimeMs || compareListIds(a.id, b.id);
export const AGENTS_PAGE_COUNTS_FEATURE = "agents_page_counts";
let pageCounts = false;
/** Set from hello: whether this hub reads a personal page's counts with it (`with_counts`, #6496), one request per
 *  refresh instead of two. A filtered personal list follows (PagedSessionList). */
export function setPersonalPageCounts(on: boolean) { pageCounts = on; }
export const personalSessions = new SessionList<AgentSession>("/agents/sessions", (s) => s.id, personalOrder, undefined, undefined, { pageCounts: () => pageCounts });
export function setAgentListMode(enabled: boolean) {
  bounded = enabled;
}
personalSessions.subscribe(() => {
  if (!bounded) return;
  const page = personalSessions.getSnapshot();
  emit({ sessions: page.rows, loaded: page.loaded, error: page.error ?? "" });
});

let inflight: Promise<void> | null = null;
// A call while a pull is on the way: that pull may have been answered before the change the call is for, so one more
// pull follows it (one, however many calls came meanwhile).
let queued: Promise<void> | null = null;
// Bumped by resetAgents(): a pull still on its way belongs to the previous login, so its answer (and the follow-up
// pull queued behind it) is dropped.
let listGen = 0;
// The sources' status (GET /api/v1/agents: setup, error, accounts) is the hub asking every source's extension in turn.
// It changes with the list, which the hub announces as an agents event with session_ids [] (a source removed, a source's
// listing starting or stopping to fail, an extension's agentsrc.updated without keys, a hide), not with one session's
// new message. So an event naming sessions re-reads only the list, and its pull no longer waits on every extension; the
// status is read with it again once it is SOURCES_FRESH_MS old, for what an extension changes without saying so.
export const SOURCES_FRESH_MS = 60_000;
let sourcesReadAt = Number.NEGATIVE_INFINITY;
// Whether one of the calls the queued follow-up stands for wanted the status too.
let queuedSources = false;
export function refreshAgentSessions(withSources = true): Promise<void> {
  if (inflight) {
    const gen = listGen;
    queuedSources ||= withSources;
    if (!queued) {
      const next: Promise<void> = inflight.then(() => {
        // only clear our own slot: after resetAgents() a newer login may have queued its own follow-up
        if (queued === next) queued = null;
        const sources = queuedSources;
        if (gen === listGen) queuedSources = false;
        return gen === listGen ? refreshAgentSessions(sources) : undefined;
      });
      queued = next;
    }
    return queued;
  }
  const gen = listGen;
  const read = bounded ? personalSessions.load().then(() => personalSessions.getSnapshot().rows) : fetchSessions();
  const status =
    withSources || Date.now() - sourcesReadAt >= SOURCES_FRESH_MS
      ? fetchSources().then(
          (sources) => {
            if (gen === listGen) sourcesReadAt = Date.now();
            return sources;
          },
          () => null,
        )
      : Promise.resolve(null);
  const pull: Promise<void> = Promise.all([read, status])
    .then(([sessions, sources]) => {
      if (gen === listGen) emit({ sessions, loaded: true, error: "", ...(sources ? { sources, hints: setupHints(sources) } : {}) });
    })
    .catch((e) => {
      if (gen === listGen) emit({ loaded: true, error: errorText(e) });
    })
    .finally(() => {
      if (inflight === pull) inflight = null;
    });
  inflight = pull;
  return pull;
}

// One cold read per login, even if the socket reconnects before the transcript settles.
let deferredHello: { gen: number; owner: string } | undefined;
export function refreshAgentSessionsOnHello(): void {
  if (isFirstScreenGateOpen()) {
    void refreshAgentSessions();
    return;
  }
  const gen = listGen;
  const owner = credentialOwner();
  if (deferredHello?.gen === gen && deferredHello.owner === owner) return;
  deferredHello = { gen, owner };
  void afterFirstMessages().then(() => {
    if (gen === listGen && owner === credentialOwner()) void refreshAgentSessions();
  });
}

// Called by the WebSocket handler: re-pull the list, and tell open sessions which ids moved (empty = all).
export function agentsChanged(ids: string[]) {
  if (bounded) personalSessions.invalidate();
  void refreshAgentSessions(ids.length === 0);
  changedListeners.forEach((l) => l(ids));
}

const changedListeners = new Set<(ids: string[]) => void>();

export function resetAgents() {
  bounded = false;
  personalSessions.reset();
  listGen++;
  invalidateInFlightGets("/agents/sessions");
  invalidateInFlightGets("/agents");
  // the next login's first pull starts right away instead of waiting behind the old one
  inflight = null;
  queued = null;
  queuedSources = false;
  sourcesReadAt = Number.NEGATIVE_INFINITY;
  emit({ sessions: [], loaded: false, error: "", hints: [], sources: null });
}

export function useAgentList(): ListState {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => list,
    () => list, // a static render (an Inbox detail's Trail names personal Agents, #16770) reads the same list
  );
}

// ── list prefs: pins, view (group / sort / show / providers), custom sections — shared on the hub ─

export type GroupBy = "date" | "provider" | "none";
export type SortBy = "updated" | "unread" | "name";
export type ShowMode = "all" | "unread" | "sendable";
export interface AgentListView {
  group?: GroupBy;
  sort?: SortBy;
  show?: ShowMode;
  providers?: string[]; // empty = every provider
}
export interface AgentSectionDef {
  id: string;
  name: string;
}
export interface AgentPrefs {
  pins: string[];
  view: AgentListView;
  sections: AgentSectionDef[];
  assign: Record<string, string>; // session id → section id
  /** Removed from the list: session id → when (ms). Changed only through hide / unhide; the hub keeps it on a save. */
  hidden?: Record<string, number>;
}
export const DEFAULT_VIEW: Required<AgentListView> = { group: "date", sort: "updated", show: "all", providers: [] };
export const emptyPrefs = (): AgentPrefs => ({ pins: [], view: {}, sections: [], assign: {} });
export const viewOf = (p: AgentPrefs): Required<AgentListView> => ({ ...DEFAULT_VIEW, ...Object.fromEntries(Object.entries(p.view ?? {}).filter(([, v]) => v !== undefined && v !== "")) }) as Required<AgentListView>;
export const isDefaultView = (p: AgentPrefs) => {
  const v = viewOf(p);
  return v.group === DEFAULT_VIEW.group && v.sort === DEFAULT_VIEW.sort && v.show === DEFAULT_VIEW.show && !v.providers.length;
};

export interface SessionGroup {
  key: string; // "pinned", "sec:<id>", "p:<provider>", "d:<bucket>", "all"
  label: string;
  sessions: AgentSession[];
  unread: number;
}

/** A session's date group by local calendar days: a day is 23 or 25 hours on the days the clocks change, so the
 *  groups start at midnights, never at 24-hour steps back from today's (#9912). */
export function dateBucket(ms: number, now = Date.now()): { key: string; label: string; order: number } {
  const d = new Date(now);
  const daysBack = (n: number) => new Date(d.getFullYear(), d.getMonth(), d.getDate() - n).getTime();
  if (ms >= daysBack(0)) return { key: "today", label: t("lib-agents.date_today"), order: 0 };
  if (ms >= daysBack(1)) return { key: "yesterday", label: t("lib-agents.date_yesterday"), order: 1 };
  if (ms >= daysBack(7)) return { key: "week", label: t("lib-agents.date_week"), order: 2 };
  if (ms >= daysBack(30)) return { key: "month", label: t("lib-agents.date_month"), order: 3 };
  return { key: "older", label: t("lib-agents.date_older"), order: 4 };
}

export function matchesQuery(s: AgentSession, q: string) {
  const needle = q.trim().toLowerCase();
  return !needle || s.title.toLowerCase().includes(needle) || s.provider.toLowerCase().includes(needle) || providerLabel(s.provider).toLowerCase().includes(needle) || Boolean(s.previewText?.toLowerCase().includes(needle));
}

function sorter(sort: SortBy) {
  return (a: AgentSession, b: AgentSession) =>
    sort === "unread" ? (b.unreadCount || 0) - (a.unreadCount || 0) || b.rankTimeMs - a.rankTimeMs
    : sort === "name" ? (a.title || "").localeCompare(b.title || "", "zh") || b.rankTimeMs - a.rankTimeMs
    : b.rankTimeMs - a.rankTimeMs;
}

const mk = (key: string, label: string, sessions: AgentSession[]): SessionGroup => ({ key, label, sessions, unread: sessions.reduce((n, s) => n + (s.unreadCount || 0), 0) });

// Filters (query, show, providers), then "Pinned" (pin order) first, custom sections next, then the chosen grouping,
// each sorted by the chosen order. Empty groups are dropped.
export function arrangeSessions(list: AgentSession[], prefs: AgentPrefs, q = "", now = Date.now()): SessionGroup[] {
  const v = viewOf(prefs);
  const keep = list.filter((s) => matchesQuery(s, q) && (v.show !== "unread" || s.unreadCount > 0) && (v.show !== "sendable" || s.canSend) && (!v.providers.length || v.providers.includes(s.provider)));
  const byId = new Map(keep.map((s) => [s.id, s]));
  const out: SessionGroup[] = [];
  const pinned = prefs.pins.map((id) => byId.get(id)).filter((s): s is AgentSession => !!s);
  const used = new Set(pinned.map((s) => s.id));
  if (pinned.length) out.push(mk("pinned", t("lib-agents.pinned"), pinned));
  const cmp = sorter(v.sort);
  for (const sec of prefs.sections) {
    const ss = keep.filter((s) => !used.has(s.id) && prefs.assign[s.id] === sec.id).sort(cmp);
    ss.forEach((s) => used.add(s.id));
    if (ss.length) out.push(mk(`sec:${sec.id}`, sec.name, ss));
  }
  const rest = keep.filter((s) => !used.has(s.id)).sort(cmp);
  if (v.group === "none") {
    if (rest.length) out.push(mk("all", out.length ? t("lib-agents.other") : "", rest));
  } else if (v.group === "provider") {
    const by = new Map<string, AgentSession[]>();
    for (const s of rest) (by.get(s.provider) ?? by.set(s.provider, []).get(s.provider)!).push(s);
    const gs = [...by].map(([p, ss]) => mk(`p:${p}`, providerLabel(p), ss));
    const top = (g: SessionGroup) => Math.max(...g.sessions.map((s) => s.rankTimeMs));
    out.push(...(v.sort === "name" ? gs.sort((a, b) => a.label.localeCompare(b.label, "zh")) : gs.sort((a, b) => top(b) - top(a))));
  } else {
    const by = new Map<string, { label: string; order: number; ss: AgentSession[] }>();
    for (const s of rest) {
      const b = dateBucket(s.rankTimeMs, now);
      (by.get(b.key) ?? by.set(b.key, { label: b.label, order: b.order, ss: [] }).get(b.key)!).ss.push(s);
    }
    out.push(...[...by].sort((a, b) => a[1].order - b[1].order).map(([k, g]) => mk(`d:${k}`, g.label, g.ss)));
  }
  return out;
}

export function togglePin(p: AgentPrefs, id: string): AgentPrefs {
  return { ...p, pins: p.pins.includes(id) ? p.pins.filter((x) => x !== id) : [id, ...p.pins] };
}
export function removeSection(p: AgentPrefs, id: string): AgentPrefs {
  return { ...p, sections: p.sections.filter((s) => s.id !== id), assign: Object.fromEntries(Object.entries(p.assign).filter(([, v]) => v !== id)) };
}

export function normalizePrefs(x: Partial<AgentPrefs> | null | undefined): AgentPrefs {
  return { pins: Array.isArray(x?.pins) ? x!.pins : [], view: x?.view && typeof x.view === "object" ? x.view : {}, sections: Array.isArray(x?.sections) ? x!.sections : [], assign: x?.assign && typeof x.assign === "object" ? x.assign : {}, ...(x?.hidden && typeof x.hidden === "object" ? { hidden: x.hidden } : {}) };
}

// Hub-backed (GET/PUT /agents/prefs) so web and iOS share pins; mirrored to localStorage, which is also the
// fallback when the hub predates the endpoint.
const PREFS_LS = "persona.agents.prefs";
const readLocal = (): AgentPrefs => {
  try {
    return normalizePrefs(JSON.parse(storedValue(PREFS_LS) ?? "null"));
  } catch {
    return emptyPrefs();
  }
};
let prefs: AgentPrefs = readLocal();
let hubPrefs = true;
const prefListeners = new Set<() => void>();
const emitPrefs = (p: AgentPrefs) => {
  prefs = p;
  try {
    storeValue(PREFS_LS, JSON.stringify(p));
  } catch {
    /* private mode */
  }
  prefListeners.forEach((l) => l());
};

const prefsGone = (e: unknown) => {
  const status = (e as { status?: number }).status;
  if (status === 404 || status === 405) hubPrefs = false;
};

// A GET answer is applied only if it can't undo something newer: no local change since it was sent (prefsRev), no
// PUT on its way when it was sent (prefsOut; that PUT's answer carries the hub's state), and no later GET applied
// already (prefsGetSeq / prefsGetApplied; separate connections can answer out of order).
let prefsRev = 0;
let prefsOut = 0;
let prefsGetSeq = 0;
let prefsGetApplied = 0;
// A GET sent while a PUT is out will be dropped, so a change from another device it may carry is pulled again once
// the PUTs are done.
let prefsPullAfterSave = false;
export function refreshAgentPrefs(): Promise<void> {
  const rev = prefsOut ? -1 : prefsRev;
  if (rev === -1) prefsPullAfterSave = true;
  const seq = ++prefsGetSeq;
  return api<AgentPrefs>("/agents/prefs", { dedupe: false })
    .then((p) => {
      hubPrefs = true;
      if (rev !== prefsRev || seq < prefsGetApplied) return;
      prefsGetApplied = seq;
      emitPrefs(normalizePrefs(p));
    })
    .catch(prefsGone);
}

let saveSeq = 0;
export function updateAgentPrefs(f: (p: AgentPrefs) => AgentPrefs) {
  const before = prefs;
  const next = f(prefs);
  const rev = ++prefsRev;
  emitPrefs(next);
  if (!hubPrefs) return;
  const seq = ++saveSeq;
  prefsOut++;
  api<AgentPrefs>("/agents/prefs", { method: "PUT", json: next })
    .then((p) => seq === saveSeq && emitPrefs(normalizePrefs(p)))
    .catch((e) => {
      prefsGone(e);
      if (!hubPrefs) return; // a hub without the endpoint: the change stays here only
      // Not saved (#1880): put back what was there unless a later change came, say so, and read the hub's once the
      // PUTs are done (an earlier change that failed too may still show under a later one's undo).
      if (rev === prefsRev) emitPrefs(before);
      prefsPullAfterSave = true;
      toast(t("lib-agents.prefs_save_failed", { error: errorText(e) }), "error");
    })
    .finally(() => {
      prefsOut--;
      if (prefsOut || !prefsPullAfterSave) return;
      prefsPullAfterSave = false;
      if (hubPrefs) void refreshAgentPrefs();
    });
}

export function useAgentPrefs(): AgentPrefs {
  return useSyncExternalStore(
    (l) => {
      prefListeners.add(l);
      return () => prefListeners.delete(l);
    },
    () => prefs,
  );
}

// The session list's state, for lib/agent-more.ts only: the Agents page's half, which loads with the page rather than
// with the first screen.
export { list, emit, changedListeners };
