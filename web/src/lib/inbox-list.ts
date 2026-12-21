// Filters and grouping belong to the lazy Inbox view. The shell needs the shared data and badge only.
import { t } from "../i18n";
import { api, ApiError, errorText } from "./api";
import { itemHeaders } from "./manager-choice";
import { groupNext, hasText, inboxLookupKey, type DoneCursor, isDone, type InboxFilter, type InboxItem, type InboxSections, type SectionKey } from "./inbox";
import { appendDoneHistory, getInbox, pastListed, updateDoneHistory, isLarkSource } from "./inbox-more";
import { inFolderFilter } from "./inbox-folder-filter";
import { statusOf } from "./inbox-suggestion";
import { byTime } from "./times";
export { waitingAgents } from "./inbox";

export const TIERS: { key: SectionKey; title: string }[] = [
  { key: "action", title: t("lib-inbox.tier_action") },
  { key: "working", title: t("lib-inbox.tier_working") },
  { key: "fyi", title: t("lib-inbox.tier_fyi") },
  { key: "noise", title: t("lib-inbox.tier_noise") },
];

const AT_ME = t("lib-inbox.kind_at_me");

/** The short tag next to the title. */
export function kindLabel(it: InboxItem): string | undefined {
  if (it.connector) return it.connector.label || undefined;
  switch (it.kind) {
    case "dm":
      return t("lib-inbox.kind_dm");
    case "mention":
      return it.lark?.at_all ? t("lib-inbox.kind_at_all") : AT_ME;
    case "bot":
      return t("lib-inbox.kind_bot");
    case "doc":
      return it.doc?.notice === "comment" || it.doc?.notice === "reply" ? t("lib-inbox.kind_comment") : AT_ME;
    case "moment":
      return it.moment?.notice?.startsWith("atIn") ? AT_ME : t("lib-inbox.moments");
    default:
      return undefined;
  }
}

export function matches(it: InboxItem, f: InboxFilter): boolean {
  const label = inboxSourceLabelFilter(f.source);
  if (label) {
    if (it.source_label !== label) return false;
  } else if (f.source === "feishu") {
    if (!isLarkSource(it)) return false;
  } else if (f.source && it.source !== f.source && it.account !== f.source && it.mail?.account_id !== f.source) return false;
  if (f.kind === "agent") return false; // only the waiting agents
  if (f.folder && !inFolderFilter(it, f.folder)) return false;
  if (f.kind) {
    const ok = it.kind === f.kind || (f.kind === "mention" && (it.kind === "doc" || (it.kind === "moment" && kindLabel(it) === AT_ME)));
    if (!ok) return false;
  }
  return hasText([it.title, it.sender, it.preview, it.summary, it.where], f.query);
}

export function inboxSourceLabelFilter(source: string): string {
  return source.startsWith("label:") ? source.slice("label:".length) : "";
}

const byUpdated = (a: InboxItem, b: InboxItem) => byTime(b.updated_at, a.updated_at) || a.id.localeCompare(b.id);
const byDoneAt = (a: InboxItem, b: InboxItem) => byTime(b.done_at, a.done_at) || a.id.localeCompare(b.id);

/** The open items by section (the hub's `status`, else the triage tier; newest first) and the done ones (most
 * recently done first). */
export function sections(items: InboxItem[], f: InboxFilter): InboxSections {
  const out: InboxSections = { tiers: { action: [], working: [], fyi: [], noise: [] }, done: [] };
  for (const it of items) {
    if (!matches(it, f)) continue;
    if (isDone(it)) out.done.push(it);
    else out.tiers[statusOf(it)].push(it);
  }
  for (const t of TIERS) out.tiers[t.key].sort(byUpdated);
  out.done.sort(byDoneAt);
  return out;
}

/** Done as the list shows it: the list's done items, then the history's it doesn't have (the list's copy is newer). */
export function doneWithHistory(done: InboxItem[], history: InboxItem[], f: InboxFilter, items: InboxItem[]): InboxItem[] {
  if (!history.length) return done;
  const listedKeys = new Set(items.map(inboxLookupKey));
  const older = history.filter((it) => isDone(it) && matches(it, f) && !listedKeys.has(inboxLookupKey(it)));
  return older.length ? [...done, ...older].sort(byDoneAt) : done;
}

/**
 * Each manager's done items per day (GET /api/v1/inbox/done/days, #2967) in this device's zone, so Done lists every
 * day's group with its count before any of its items load. A hub without them (404 / 405, or 400 for a zone it doesn't
 * know) gets null: Done pages its history from the newest, as before. An offline manager stays unknown and is asked
 * again next time. Returns the managers that have no counts.
 */
export async function loadDoneDays(managers: (string | undefined)[]): Promise<(string | undefined)[]> {
  const q = new URLSearchParams({ tz: Intl.DateTimeFormat().resolvedOptions().timeZone, sources: "all" });
  const got = await Promise.allSettled(managers.map(async (m) => {
    try {
      const r = await api<{ days?: { day: string; count: number }[] }>(`/inbox/done/days?${q}`, { headers: itemHeaders(m) });
      return Object.fromEntries((r.days ?? []).map((d) => [d.day, d.count]));
    } catch (e) {
      if (e instanceof ApiError && (e.status === 404 || e.status === 405 || e.status === 400)) return null;
      throw e;
    }
  }));
  const doneDays = { ...getInbox().doneDays };
  got.forEach((p, i) => {
    if (p.status === "fulfilled") doneDays[managers[i] ?? ""] = p.value;
  });
  updateDoneHistory({ doneDays });
  return managers.filter((m) => doneDays[m ?? ""] === null);
}

/**
 * One page of a Done group's own items (#2969): from the group's end (`before` alone is a moment: the items done before
 * it), then from where its last page ended. The group is complete when a page reaches its start or the history ends.
 * The items join `history`; those of older groups a page also brings stay there for theirs.
 */
export async function loadDoneGroup(manager: string | undefined, key: string, range: { start: number; end: number }): Promise<void> {
  const id = `${manager ?? ""}|${key}`;
  const { groupLoading, groupComplete } = getInbox();
  if (groupLoading.includes(id) || groupComplete.includes(id)) return;
  updateDoneHistory({ groupLoading: [...groupLoading, id] });
  const q = new URLSearchParams({ sources: "all", limit: "100" });
  const cur = groupNext.get(id) ?? pastListed(manager, range);
  if (cur) {
    q.set("before", cur.before);
    q.set("before_id", cur.before_id);
  } else if (Number.isFinite(range.end)) q.set("before", new Date(range.end).toISOString());
  const m = manager ?? "";
  try {
    const r = await api<{ items?: InboxItem[]; next?: DoneCursor }>(`/inbox/done?${q}`, { headers: itemHeaders(manager) });
    const got = (r.items ?? []).map((it) => (manager && !it.manager ? { ...it, manager } : it));
    const last = got.at(-1)?.done_at;
    const complete = !r.next || !last || Date.parse(last) < range.start;
    if (complete) groupNext.delete(id);
    else groupNext.set(id, r.next!);
    const state = getInbox();
    const { [m]: _, ...errors } = state.historyError;
    updateDoneHistory({
      history: appendDoneHistory(got),
      groupLoading: state.groupLoading.filter((x) => x !== id),
      groupComplete: complete ? [...state.groupComplete, id] : state.groupComplete,
      historyError: errors,
    });
  } catch (e) {
    // a manager offline (503) or gone (404) is asked again when the group opens again, without a word
    const state = getInbox();
    const quiet = e instanceof ApiError && (e.status === 503 || e.status === 404);
    updateDoneHistory({ groupLoading: state.groupLoading.filter((x) => x !== id), historyError: quiet ? state.historyError : { ...state.historyError, [m]: errorText(e) } });
  }
}
