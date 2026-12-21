// The Inbox page's half of lib/inbox.ts (docs/assistant/inbox.md): what only the page and the cards that act on an
// item use (marking done, Done's history, refreshing, re-reading or loading one item, hand-offs, AI drafts and
// suggestions, the source labels). It loads with those lazy chunks, so the first screen carries only the list, its
// badge and what the Persona tab reads from lib/inbox.ts. The list's state stays there; this half changes it through
// the helpers lib/inbox.ts exports for it.

import { useSyncExternalStore } from "react";
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, ApiError, enc, errorText } from "./api";
import type { InboxSuggestionAttempt, SuggestionAction } from "./inbox-events";
import { actedText, actOnSuggestion, type AgentConfirmOptions } from "./inbox-suggestion-acts";
import type { InboxStoredSources } from "./inbox-sources-wire";
import { itemHeaders, sameManager, stampedHeaders } from "./manager-choice";
import type { OutboxImage } from "./outbox";
import {
  beginList, droppedChanges, endList, historyNext, inboxLookupKey, isDone, itemKey, keepSameItems, keepStamp, listed,
  patchItem, patchItems, pendingDone, pendingHandoffs, putMark, reloadInbox, replyHintsAfterRead, routesAsked, sameItem,
  set, settleMark, STALE_ACTION_DAYS, state, storedItem, uncertainReplyKey, undoMarks, unsentReplies, withPending,
  type DocRow, type DocStatus, type DoneCursor, type DoneMark, type DraftAgentOptions, type InboxHandoff, type InboxItem,
  type InboxMuteOption, type InboxState, type InboxTriage,
} from "./inbox";

/** An open item whose last activity (`updated_at`) is at least STALE_ACTION_DAYS old. Deliberately `updated_at`, not
 *  `started_at`: a thread keeps getting new `updated_at` stamps for as long as it stays active, however long ago it
 *  started, so this never catches something that just came in, only one nobody (and no reply) has touched in a while. */
export function isStaleAction(it: InboxItem, now: number): boolean {
  const at = it.updated_at ? Date.parse(it.updated_at) : NaN;
  return Number.isFinite(at) && now - at >= STALE_ACTION_DAYS * 24 * 60 * 60 * 1000;
}

/** Re-resolves `items` against the live list and keeps only the ones still open and still stale (codex review,
 *  #1105 bulk-action contract): the confirm dialog can sit open for a while, and an item it named can turn fresh (a
 *  new message lands) or already leave (done elsewhere) before the user confirms. `setAllDone` itself re-resolves
 *  each target through the live list too, so without this a newly-active item would go through on its *current*
 *  version rather than be skipped: it was never stale when sent, so the server has no way to tell. Call this with a
 *  fresh `now` right before building the confirmation and right before sending, not once at the button's click. */
export function liveStaleActionItems(items: InboxItem[], now: number): InboxItem[] {
  return items.flatMap((it) => {
    const current = listed(it) ?? it;
    return !isDone(current) && isStaleAction(current, now) ? [current] : [];
  });
}

export function isLark(it: InboxItem): boolean {
  return it.source === "lark";
}

/** Lark in the filter chips and source groups: the Lark gateway's items and lark-cli's ("Lark · my messages") are one
 *  "Lark", so the list never shows two Lark sources side by side. */
export function isLarkSource(it: InboxItem): boolean {
  return isLark(it) || it.source === "larkcli";
}

/** The thread as people write it (example-org/example-repo#12), undefined when it is only an id. */
export function connectorReference(it: InboxItem): string | undefined {
  const t = it.connector?.thread;
  return t && t.includes("#") ? t : undefined;
}

export function docTypeName(type?: string): string {
  switch (type) {
    case "sheet":
      return t("lib-inbox.doc_sheet");
    case "base":
      return t("lib-inbox.doc_base");
    case "docx":
    case "doc":
      return t("lib-inbox.doc_doc");
    default:
      return t("lib-inbox.doc_cloud");
  }
}

/** The mail's IMAP folder. The default inbox needs no label. */
export function sourceMailbox(it: InboxItem): string | undefined {
  const mailbox = it.mail?.mailbox;
  return mailbox && mailbox.toLowerCase() !== "inbox" ? mailbox : undefined;
}

export function agentDraft(it: InboxItem): string | undefined {
  return it.agent?.state === "drafted" && it.agent.draft ? it.agent.draft : undefined;
}

/** Item ids are `lark:<feed>:<pos>` / `mail:<acc>:<thread>:<uid>`: the colons stay as they are in the path. */
export function itemPath(id: string): string {
  return `/inbox/${enc(id).replace(/%3A/gi, ":")}`;
}

/** The header naming an item's manager on a request about it (none for the default's). */
export const itemRequest = (it: { manager?: string }) => itemHeaders(it.manager);

const handoffImageIds = new WeakMap<OutboxImage, number>();
let nextHandoffImageId = 0;
function handoffImageKey(image: OutboxImage): [string, number, number] {
  let id = handoffImageIds.get(image);
  if (id === undefined) {
    id = ++nextHandoffImageId;
    handoffImageIds.set(image, id);
  }
  return [image.mime, image.data.length, id];
}

/** "Hand to AI" to Persona's main conversation (docs/assistant/inbox.md "Item actions"): the item's manager sends text there
 *  after a block naming the item, or starts the conversation with it, and the conversation may write back to the item.
 *  The same clientID again sends nothing more. Resolves to the conversation it went to. */
export function handOffToMain(item: InboxItem, text: string, clientID: string, reusePending = false, images?: OutboxImage[]): Promise<InboxHandoff> {
  const snapshot = suggestionSnapshot(item);
  const observed = state.uncertainReplies;
  const key = JSON.stringify([itemKey(snapshot), text, reusePending ? true : clientID, ...(images?.length ? [images.map(handoffImageKey)] : [])]);
  const pending = pendingHandoffs.get(key);
  if (pending) return pending;
  const request = api<{ session: InboxHandoff; item?: InboxItem }>(`${itemPath(item.id)}/handoff`, {
    method: "POST",
    json: { text, client_id: clientID, ...(reusePending ? { reuse_pending: true } : {}), ...(images?.length ? { images } : {}) },
    headers: itemRequest(item),
  }).then((r) => {
    if (r.item?.id === item.id) reconcileSuggestionItem(snapshot, r.item, observed);
    return r.session;
  }).finally(() => { if (pendingHandoffs.get(key) === request) pendingHandoffs.delete(key); });
  pendingHandoffs.set(key, request);
  return request;
}

/** On-demand Agent drafting (POST /api/v1/inbox/{id}/draft-agent): starts a read-only OriginInbox Agent with the
 *  chosen launcher/model/tier (or Settings › Models › AI twin default) to research and write a reply suggestion back. */
export function draftWithAgent(item: InboxItem, opts: DraftAgentOptions): Promise<{ session: InboxHandoff; item?: InboxItem }> {
  const snapshot = suggestionSnapshot(item);
  const observed = state.uncertainReplies;
  const body: Record<string, string> = { instruction: (opts.instruction ?? "").trim() };
  if (opts.tier) body.tier = opts.tier;
  if (opts.launcher) body.launcher = opts.launcher;
  if (opts.model) body.model = opts.model;
  if (opts.effort) body.effort = opts.effort;
  if (opts.machine_id) body.machine_id = opts.machine_id;
  return api<{ session: InboxHandoff; item?: InboxItem }>(`${itemPath(item.id)}/draft-agent`, {
    method: "POST", json: body, headers: itemRequest(item),
  }).then((r) => {
    if (r.item?.id === item.id) reconcileSuggestionItem(snapshot, r.item, observed);
    return r;
  });
}

/** Keeps the item's unticked proposed changes (none: forgets them). */
export function keepDropped(key: string, dropped: readonly string[]) {
  if (dropped.length) droppedChanges.set(key, dropped);
  else droppedChanges.delete(key);
}

const NONE: readonly string[] = [];

/** The item's kept reply edit (undefined: none, the AI twin's draft stands); redraws when it changes. */
export function useUnsentReply(key: string): string | undefined {
  const read = () => unsentReplies.get(key);
  return useSyncExternalStore(unsentReplies.watch, read, read);
}

/** The item's unticked proposed changes (docChangeKey); redraws when they change. */
export function useDroppedChanges(key: string): readonly string[] {
  const read = () => droppedChanges.get(key) ?? NONE;
  return useSyncExternalStore(droppedChanges.watch, read, read);
}

export function getInbox(): InboxState {
  return state;
}

/** Puts the hub's copy of one item in place (a fresh read after a status move, a reply). An answer is its manager's,
 *  unstamped: `manager` says whose (the item's the request was about); none: the default's. */
export function replaceItem(item: InboxItem, manager?: string) {
  if (!item?.id) return;
  const ref = { id: item.id, manager: item.manager ?? manager };
  patchItem(ref, (before) => keepStamp(item, before));
}

/** Re-reads a changed item's projection, including when it was opened from older Done history. */
export async function refreshInboxItem(item: InboxItem): Promise<void> {
  const fresh = await api<InboxItem>(itemPath(item.id), { headers: stampedHeaders(item.manager) });
  replaceItem(fresh, item.manager);
}

/** Rows the hub changed or took out of the list (a merge, a to-do): its copies replace ours (`manager` says whose answer it is:
 *  the default's answers carry no stamp), and `gone` ids leave the list (a merged row's members are hidden by the hub). */
export function applyInboxChange(changed: InboxItem[], gone: string[], manager?: string) {
  const fresh = new Map(changed.map((it) => [it.id, it]));
  const out = new Set(gone);
  const same = (it: InboxItem) => sameManager(it.manager, manager);
  set({
    items: withPending(state.items.filter((it) => !(same(it) && out.has(it.id))).map((it) => (same(it) && fresh.has(it.id) ? keepStamp(fresh.get(it.id)!, it) : it))),
  });
}

/** "Refresh": the hub collects Feishu and mail now, then lists. Its whole list has no cursor: what is held stays, so the
 * next reload's delta is still from the list its cursor names. */
export async function refreshInbox(): Promise<void> {
  set({ loading: true });
  const seq = beginList();
  const observed = state.uncertainReplies;
  try {
    const r = await api<{ items?: InboxItem[]; triage?: InboxTriage; stored_sources?: InboxStoredSources | null }>("/inbox/refresh?sources=all", { method: "POST" });
    set({ items: keepSameItems(state.items, withPending(r.items ?? [], seq)), triage: r.triage ?? null, storedSources: r.stored_sources ?? null, loaded: true, fullPending: false, error: "",
      uncertainReplies: replyHintsAfterRead(r.items ?? [], observed) });
  } catch (e) {
    toast(t("lib-inbox.refresh_failed", { error: errorText(e) }), "error");
  } finally {
    endList(seq);
    set({ loading: false });
  }
}

/** "Done" / "Move back": shown at once, sent in the background; a failure puts the item back. */
/** Marks an item done or open; resolves to whether the hub took it. */
export async function setDone(item: InboxItem, done: boolean): Promise<boolean> {
  const before = storedItem(item);
  if (!before) return false;
  const key = inboxLookupKey(before);
  const mark: DoneMark = { done_at: done ? new Date().toISOString() : null, done_by: done ? "user" : null };
  putMark(key, mark);
  patchItem(before, (it) => ({ ...it, ...mark }));
  try {
    const r = await api<InboxItem>(`${itemPath(item.id)}/done`, { method: "POST", json: { done }, headers: itemRequest(before) });
    const hub = r?.id === item.id ? keepStamp(r, before) : undefined;
    settleMark(key, mark, true, hub);
    // The hub answers the item as it has it now; a newer mark still out stays on top.
    if (hub) replaceItem(withPending([hub])[0]);
    if (!done && !listed(before)) void reloadInbox();
    return true;
  } catch (e) {
    settleMark(key, mark, false);
    undoMarks(new Map([[key, before]]));
    toast(t(done ? "lib-inbox.done_failed" : "lib-inbox.undone_failed", { error: errorText(e) }), "error");
    return false;
  }
}

// ── Done's history (#2200) ───

export function appendDoneHistory(got: InboxItem[]): InboxItem[] {
  const seen = new Set(state.history.filter(isDone).map(inboxLookupKey));
  const fresh = got.filter((it) => !seen.has(inboxLookupKey(it)));
  const replaced = new Set(fresh.map(inboxLookupKey));
  return [...state.history.filter((it) => !replaced.has(inboxLookupKey(it))), ...fresh];
}

/**
 * One more page of done items from each manager that has more (the list holds only the last few days), appended to
 * `history` newest first, each stamped with its manager. A hub without the history (404 / 405) has nothing more: Done
 * then shows what the list holds. `managers`: the managers' ids, or [undefined] for one.
 */
export async function loadOlderDone(managers: (string | undefined)[]): Promise<void> {
  const asks = managers.filter((m) => historyNext.get(m ?? "") !== null);
  if (state.historyLoading || !asks.length) return;
  set({ historyLoading: true });
  const pages = await Promise.allSettled(asks.map(async (m) => {
    const cur = historyNext.get(m ?? "");
    const q = new URLSearchParams({ sources: "all", limit: "100" });
    if (cur) {
      q.set("before", cur.before);
      q.set("before_id", cur.before_id);
    }
    try {
      const r = await api<{ items?: InboxItem[]; next?: DoneCursor }>(`/inbox/done?${q}`, { headers: itemHeaders(m) });
      historyNext.set(m ?? "", r.next ?? null);
      return (r.items ?? []).map((it) => (m && !it.manager ? { ...it, manager: m } : it));
    } catch (e) {
      if (e instanceof ApiError && (e.status === 404 || e.status === 405)) {
        historyNext.set(m ?? "", null);
        return [];
      }
      throw e;
    }
  }));
  const got = pages.flatMap((p) => (p.status === "fulfilled" ? p.value : []));
  const errors: Record<string, string> = { ...state.historyError };
  pages.forEach((p, i) => {
    const m = asks[i] ?? "";
    // a manager offline (503) or gone (404) is asked again next time, without a word: its Done is what the list has
    const quiet = p.status === "rejected" && p.reason instanceof ApiError && (p.reason.status === 503 || p.reason.status === 404);
    if (p.status === "rejected" && !quiet) errors[m] = errorText(p.reason);
    else delete errors[m];
  });
  set({
    history: appendDoneHistory(got),
    historyMore: managers.map((m) => m ?? "").filter((m) => historyNext.get(m) !== null),
    historyLoading: false,
    historyError: errors,
  });
}

/** Only the Inbox view reads day counts and pages of a group. Keep its updates confined to Done. */
export function updateDoneHistory(patch: Partial<Pick<InboxState, "doneDays" | "history" | "historyError" | "groupLoading" | "groupComplete">>) {
  set(patch);
}

/**
 * Where a group's first page starts when the list already holds its newest done items: just past the oldest one the
 * list holds of that manager, if it falls in the group. The list's done items are the newest of the history (every
 * open item and the newest 200 done within three days, #5549), so a page from the group's end would bring only rows
 * the list has, and its Show older would seem to do nothing.
 */
export function pastListed(manager: string | undefined, range: { start: number; end: number }): DoneCursor | undefined {
  // the history's order is done_at, then id, both descending; a mark of this app's is not the hub's done_at
  let oldest: InboxItem | undefined;
  let at = Infinity;
  for (const it of state.items) {
    if (!it.done_at || !sameManager(it.manager, manager) || pendingDone.has(inboxLookupKey(it))) continue;
    const t = Date.parse(it.done_at);
    if (t < at || (t === at && oldest && it.id < oldest.id)) [oldest, at] = [it, t];
  }
  return oldest && at >= range.start && at < range.end ? { before: oldest.done_at!, before_id: oldest.id } : undefined;
}

/** Keep a named item outside the list's cursor, including folded rows and older Done items. */
export function loadRoutedItem(id: string, manager: string | undefined): Promise<void> {
  const key = inboxLookupKey({ id, manager });
  const asked = routesAsked.get(key);
  if (asked) return asked;
  set({ routing: [...state.routing, key] });
  const read = api<InboxItem>(itemPath(id), { headers: stampedHeaders(manager), skipManagerSelection: true })
    .then((r) => {
      const it = r?.id === id ? (manager && !r.manager ? { ...r, manager } : r) : undefined;
      if (!it || (manager && !sameManager(manager, it.manager))) {
        routesAsked.delete(key);
        return;
      }
      if (!state.history.some((x) => sameItem(x, it)) && !listed(it)) set({ history: [...state.history, it] });
    })
    .catch(() => { routesAsked.delete(key); })
    .finally(() => set({ routing: state.routing.filter((x) => x !== key) }));
  routesAsked.set(key, read);
  return read;
}

/** Internal bridge for lazy Inbox-page writes in lib/inbox-writes.ts. */
export const inboxWriteBridge = {
  set,
  storedItem,
  listed,
  patchItem,
  patchItems,
  keepStamp,
  putMark,
  settleMark,
  undoMarks,
  withPending,
};

/** Whether a mute covers an item: the same source, still open, and the same thing among what it can be muted by; with
 *  `manager`, only that manager's items (each manager keeps its own mutes and rules). */
export function muteCovers(source: string, o: InboxMuteOption, it: InboxItem, manager?: { manager?: string }): boolean {
  return it.source === source && !isDone(it) && (it.mutes ?? []).some((m) => m.tag === o.tag && m.value === o.value) && (!manager || sameManager(it.manager, manager.manager));
}

function suggestionSnapshot(item: InboxItem): InboxItem {
  return storedItem(item) ?? item;
}

/** Keep a store update that arrived during this request; only merge its reply receipts into that current item. */
function reconcileSuggestionItem(ref: InboxItem, fresh: InboxItem, observed = state.uncertainReplies): boolean {
  if (fresh.id !== ref.id || fresh.manager && !sameManager(fresh.manager, ref.manager)) return false;
  const before = storedItem(ref);
  const attempts = new Map<number, InboxSuggestionAttempt>();
  for (const a of before?.suggestion_attempts ?? []) attempts.set(a.version, a);
  for (const a of fresh.suggestion_attempts ?? []) {
    const old = attempts.get(a.version);
    if (old && (Date.parse(old.at) > Date.parse(a.at) || old.status === "sent" || old.status === "unknown" && a.status === "failed")) continue;
    attempts.set(a.version, a);
  }
  const latest = (it: InboxItem | undefined) => Math.max(it?.suggestion?.version ?? 0, ...(it?.suggestion_attempts ?? []).map((a) => a.version));
  const kept = before && (before !== ref || latest(before) > Math.max(latest(fresh), ref.suggestion?.version ?? 0)) ? before : fresh;
  // A target conflict can arrive after a newer copy of the same draft. Keep that copy and apply the Hub's send block.
  const suggestion = fresh.suggestion?.target_stale && kept.suggestion?.version === fresh.suggestion.version
    ? { ...kept.suggestion, target_stale: true }
    : kept.suggestion;
  // Match the server's existing bounded handling-chain history; missing older receipts stay unknown to the UI.
  const receipts = [...attempts.values()].sort((a, b) => a.version - b.version).slice(-50);
  const next = { ...kept, suggestion, ...(receipts.length ? { suggestion_attempts: receipts } : {}) };
  const uncertain = replyHintsAfterRead([keepStamp(fresh, ref)], observed);
  const replace = (it: InboxItem) => sameItem(it, ref) ? keepStamp(next, it) : it;
  set({ items: state.items.map(replace), history: state.history.map(replace), uncertainReplies: uncertain });
  return true;
}

async function readSuggestionItem(item: InboxItem): Promise<void> {
  const snapshot = suggestionSnapshot(item);
  const observed = state.uncertainReplies;
  try {
    const fresh = await api<InboxItem>(itemPath(item.id), { headers: itemRequest(item) });
    reconcileSuggestionItem(snapshot, fresh, observed);
  } catch { /* The local uncertain hint stays; a failed GET cannot authorize another send. */ }
}

/** Run only the displayed suggestion version; reconcile its outcome with updates received while it was in flight. */
export async function suggestionAct(item: InboxItem, action: SuggestionAction, text?: string, due?: string, expectedVersion = item.suggestion?.version, selectedSender?: string, onError?: (code?: string) => void, agentOptions?: AgentConfirmOptions): Promise<boolean> {
  const current = suggestionSnapshot(item);
  const s = current.suggestion;
  const key = itemKey(current);
  if (!s || s.version !== expectedVersion || state.sending.includes(key)) return false;
  const attempt = current.suggestion_attempts?.find((a) => a.version === s.version);
  const confirmation = action === "confirm" && s.kind === "reply" && !s.handback;
  const uncertainKey = uncertainReplyKey(current, s.version);
  if (confirmation && (s.target_stale || state.uncertainReplies[uncertainKey] || attempt && (attempt.status !== "failed" || !attempt.retryable))) return false;
  // A stale editor must not silently confirm different words from the frozen attempt.
  if (confirmation && attempt && text !== undefined && text !== attempt.text) return false;
  const sentText = attempt?.text ?? text ?? s.text;
  set({ sending: [...state.sending, key] });
  try {
    // A Retry confirms the frozen server payload; it never submits the current editor's draft as a new send.
    const r = await actOnSuggestion(itemPath(current.id), s.version, action, confirmation && attempt ? undefined : text, undefined, current.manager, due, confirmation ? selectedSender : undefined, action === "confirm" && s.kind === "agent" && !s.handback ? agentOptions : undefined);
    if (r.ok) {
      if (r.item?.id === current.id) reconcileSuggestionItem(current, r.item);
      toast(actedText(s, action, agentOptions), "ok");
      return true;
    }
    if (r.stale) {
      if (r.item) reconcileSuggestionItem(current, r.item);
      else void reloadInbox();
      toast(r.error, "info");
    } else if (confirmation && r.code === "reply_target_changed") {
      if (r.item) reconcileSuggestionItem(current, r.item);
      else await readSuggestionItem(current);
    } else if (s.kind === "handoff" && r.code === "handoff_target_unavailable") {
      if (r.item) reconcileSuggestionItem(current, r.item);
      toast(t("lib-inbox-events.handoff_unavailable"), "error");
    } else {
      if (confirmation) {
        if (r.delivered === "none") {
          if (r.item) reconcileSuggestionItem(current, r.item);
        } else {
          set({ uncertainReplies: { ...state.uncertainReplies, [uncertainKey]: {
            version: s.version, status: "unknown", retryable: false, text: sentText, at: new Date().toISOString(), conversation: s.conversation,
          } } });
          if (!r.item || !reconcileSuggestionItem(current, r.item)) await readSuggestionItem(current);
        }
      } else if (r.item) {
        reconcileSuggestionItem(current, r.item);
      }
      if (r.code === "inbox_item_done") void reloadInbox();
      onError?.(r.code);
      toast(t("lib-inbox.suggestion_failed", { error: r.error }), "error");
    }
    return false;
  } finally {
    set({ sending: state.sending.filter((x) => x !== key) });
  }
}

export function movingKey(item: InboxItem, row: DocRow, status: DocStatus) {
  return `${itemKey(item)}|${row.ref}|${status.field}`;
}
