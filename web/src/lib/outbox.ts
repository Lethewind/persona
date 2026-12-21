import { conversationDeleted, conversationKeyDeleted, onConversationDeleted } from "./conversation-deleted";
// Messages other pages send for a conversation ("Ask Persona" from "Knowledge", "Hand to AI" from the inbox, a new Persona conversation):
// the page moves to the conversation at once and the message shows there as a sending bubble until the transcript has
// it, as the app's outbox does (AppModel.sendNow / askPersona). A failed one stays with the reason, "Retry" and "Delete",
// where it was sent (placeFailed). The conversation's own composer keeps its local sending bubbles (ChatView); one of
// those that fails comes here (keepFailed), so its words stay in the chat and not in the box, as in the apps (#1122).
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, ApiError, credentialOwner, errorText, getToken, isWriteBlockedByCompat, onCredentialChange, sessionPath } from "./api";
import { conversationKey } from "./assistant-chat";
import { showLauncherNote } from "./assistant-start";
import { removeStoredValue, storedValue, storeValue } from "./compatibility";
import { isUUID, uuid } from "./format";
import { getState, onHubEvent, setOutbox, subscribe } from "./store";
import { chosenManager, noteConversation, otherManager } from "./manager-choice";
import { apiOp, isTransient, OP_OFFLINE_MS, OP_RETRY_MS } from "./ops";
import { echoed, isEcho, type Seen, type Sent } from "./echo";
import { parseUserText, type ChatLine, type UserMessage } from "./turns";
import type { Item } from "./types";
import { beginMessageSend, settleMessageEcho } from "./message-send";
import { assertDelivered, isKept, showKept, type KeptReply } from "./undelivered";

export interface OutboxImage {
  mime: string;
  data: string;
}

export interface OutboxEntry {
  /** The client_msg_id: a retry sends the same one, so the hub takes it once. */
  id: string;
  /** It went in another way (the prompt that started a conversation), not with `id`: only its words find it. */
  wordsOnly?: boolean;
  /** The main Inbox handoff's server-added context refers to this item. */
  inboxItemId?: string;
  text: string;
  images: OutboxImage[];
  at: number;
  /** Acceptance starts the transcript grace without changing the send time used to match an untagged copy. */
  acceptedAt?: number;
  /** sent: the hub has it (or it started the conversation); the bubble waits for the transcript. */
  state: "sending" | "sent" | "failed";
  error?: string;
  /** The code its failed send was refused with (dialog_open: a dialog had the terminal, #7343). Kept across a reload
   *  (keepOutgoing); cleared once it is sent, retried or settled by a Check. */
  code?: string;
  dialog?: string;
  dialogMachine?: string;
  dialogSession?: string;
  /** The computer's input box holds text (input_draft): what "Clear and send" clears, when it can. */
  clearable?: string;
  /** The hub keeps this id's definite answer, so an ordinary Retry is another operation. */
  newId?: boolean;
  /** Its send ended with delivered "unknown" (no answer in the hub's time, the link dropped while it went): Check reads
   *  the same operation and refreshes the transcript, never another message POST. A reliable copy shows it as sent. */
  inDoubt?: boolean;
  /** The latest automatic check could not establish delivery. The manual Check can try the same read again. */
  checkFailed?: true;
  /** Why the computer sent the owner's message through a Claude session's message inbox (relay_reason): an uncertain
   *  one whose session runs an older Persona plugin says what fixes it. */
  relay?: string;
  /** Brought back after a reload: even an unconfirmed send can settle by the transcript's words. */
  restored?: boolean;
  /** A reload recovered the message's words, but its images only lived in the old page. */
  lostImages?: boolean;
  launcher?: string;
  model?: string;
  /** Links a replacement send after an in-place edit rewind to its historical branch group (#18238). */
  editGroupId?: string;
  /** Reuses original images from the edited item when replacing text in place (#18238). */
  reuseImagesFromItemId?: string;
  /** Phase-2 send after a committed rewind: Retry only retries POST /messages, never re-runs rewind (#18238). */
  afterRewind?: boolean;
}

/** How long a sent message waits for the transcript before its bubble goes (the transcript may word it differently). */
export const SENT_GRACE_MS = 60_000;

/** How long an abandoned failed message keeps its words, Retry and Delete locally before retention drops it. */
export const FAILED_RETENTION_MS = 7 * 24 * 60 * 60 * 1000;

export function outboxKey(mid: string, sid: string) {
  return conversationKey(mid, sid);
}

/** The bubble an entry shows as: contexts as quote cards, the images, like the transcript will. */
export function outboxMessage(e: OutboxEntry): UserMessage {
  return {
    id: `outbox:${e.id}`,
    ...parseUserText(e.text),
    images: e.images.map((image, i): Item => ({ id: `outbox:${e.id}#${i}`, seq: 0, role: "user", kind: "image", image })),
  };
}

type Described = Pick<OutboxEntry, "text" | "images" | "at"> & Partial<Pick<OutboxEntry, "id" | "wordsOnly">>;

export const outboxSent = (e: Described & Partial<Pick<OutboxEntry, "inDoubt">>): Sent => ({
  id: e.wordsOnly ? undefined : e.id, text: parseUserText(e.text).text, images: e.images, at: e.at, inDoubt: e.inDoubt,
});

/** The transcript has this message: one of its latest user messages, or an item the hub tied to it, is its copy (lib/echo.ts). */
export function arrived(e: Described, users: Seen[]): boolean {
  return users.some((u) => isEcho(outboxSent(e), u));
}

/** What stays once the transcript moved: arrived ones go (one copy each), sent ones past the grace and abandoned failed
 *  ones past the retention; sending stays, but a failed one the hub tied a copy to went in after all (delivered
 *  unknown, #1121): the copy is it. One whose send ended in doubt is found by its words too: the hub's tie can come
 *  late or not at all (a node slow to answer wrote the message after the hub stopped waiting), and a failed bubble
 *  over a message that went in had the owner send it again. A refusal (nothing went in) is never settled by words
 *  alone.
 *  `users`: the latest user messages and the items the hub tied to a message (taggedSeen). `claimed`: the ones that
 *  already answered one, kept across calls. A definite new-id failure never settles by words alone: its Retry must
 *  stay until the bounded retention expires it. */
export function settle(list: OutboxEntry[], users: Seen[], now: number, claimed = new Set<string>()): OutboxEntry[] {
  const shown = echoed(list.filter((e) => e.state !== "failed" || (!e.newId && (e.restored || e.inDoubt))), users, outboxSent, claimed);
  const tied = new Set(users.flatMap((u) => u.client_msg_id ?? []));
  return list.filter((e) => !shown.has(e) && !(e.state === "failed" && !e.wordsOnly && tied.has(e.id)) &&
    (e.state !== "failed" || now - e.at < FAILED_RETENTION_MS) &&
    (e.state !== "sent" || now - (e.acceptedAt ?? e.at) < SENT_GRACE_MS));
}

// When this page wrote the messages it sent, by client_msg_id: a failed message goes before the first one written
// after it (placeFailed), by this clock rather than the computer's.
const written = new Map<string, number>();

/** A message this page sends now (ChatView's own, or an outbox entry): its time, for placeFailed. */
export function noteWritten(id: string, at: number) {
  if (written.size >= 500) written.delete(written.keys().next().value!);
  written.set(id, at);
}

/** Two minutes' slack for the computer's clock when comparing its times with this page's. */
const CLOCK_SLACK_MS = 120_000;

/** When a line was written, for placeFailed: an exchange's message (this page's time for one sent from here; else the
 *  computer's, two minutes' slack for its clock, so a near tie leaves the failed message below); none for other lines. */
function lineWritten(line: ChatLine): number | undefined {
  if (line.kind === "supervision") return line.lines.map(lineWritten).find((at) => at !== undefined);
  if (line.kind === "background_fold") {
    const ts = Date.parse(line.item.ts ?? "");
    return Number.isNaN(ts) ? undefined : ts - CLOCK_SLACK_MS;
  }
  if (line.kind !== "segment" || !line.seg.user) return undefined;
  const mine = line.seg.user.client_msg_id ? written.get(line.seg.user.client_msg_id) : undefined;
  if (mine !== undefined) return mine;
  const ts = Date.parse(line.seg.user.ts ?? "");
  return Number.isNaN(ts) ? undefined : ts - CLOCK_SLACK_MS;
}

/** Where failed messages go (#1122, ChatLines.placeFailed in the apps): one written before a message sent after it goes
 *  right before the first such message's exchange, so the chat reads in the order things were written. One with nothing
 *  after it, and every message still on its way, stay at the end (`rest`), in the order they were written. `before`: by
 *  the id of the line each goes before.
 *  `historyFrom`: when older history is still to load, the time of the oldest loaded item. Failed messages older than
 *  that window (with the same two minutes' clock slack) are omitted so they never jump ahead of the newest page; they
 *  return in place once the pages covering their time load (or `historyFrom` is undefined because no older history
 *  remains). Sends on their way are always placed. */
export function placeFailed(lines: ChatLine[], list: OutboxEntry[], historyFrom?: number): { before: Map<string, OutboxEntry[]>; rest: OutboxEntry[] } {
  const cutoff = historyFrom !== undefined && Number.isFinite(historyFrom) ? historyFrom - CLOCK_SLACK_MS : undefined;
  const scoped = cutoff === undefined ? list : list.filter((e) => e.state !== "failed" || e.at >= cutoff);
  const ordered = [...scoped].sort((a, b) => a.at - b.at);
  const before = new Map<string, OutboxEntry[]>();
  if (!ordered.some((e) => e.state === "failed")) return { before, rest: ordered };
  const after = lines.flatMap((line) => {
    const at = lineWritten(line);
    return at === undefined ? [] : [{ id: line.id, at }];
  });
  const rest: OutboxEntry[] = [];
  for (const e of ordered) {
    const next = e.state === "failed" ? after.find((l) => l.at > e.at) : undefined;
    if (next) before.set(next.id, [...(before.get(next.id) ?? []), e]);
    else rest.push(e);
  }
  return { before, rest };
}

/** While the transcript has not anchored its first page (in either chat mode, even when a live send hides the loading
 *  indicator), restored failed messages belong to history, not to what the page is showing: hold them until the window
 *  is anchored. Sends on their way and failures from this page stay, so sending and a fresh refusal still show at once. */
export function outboxWhileLoading(list: OutboxEntry[]): OutboxEntry[] {
  return list.filter((e) => e.state !== "failed" || !e.restored);
}

/** An uncertain send whose computer said where it is (a Claude session outside Persona's terminals, through its peer
 *  inbox): its own words, not only "not sure it arrived", so the owner knows what to do (approve it on the computer). */
const IN_DOUBT_REASONS: Record<string, string> = {
  peer_held: "lib-outbox.held_on_computer", // a bypass permissions session holds it for approval at the computer
  peer_unconfirmed: "lib-outbox.peer_unconfirmed", // handed over, not taken: held there, or dropped as a repeat
};

/** The code's own words for an uncertain send, when it has some. One the inbox read and the session did not take,
 *  relayed because the session runs a Persona plugin from before busy delivery (plugin_outdated), says that reopening
 *  the session on the computer fixes it (docs/integrations/claude-integration.md "Owner input through the Persona plugin"). */
function inDoubtReason(code: unknown, relay?: unknown): string | undefined {
  if (code === "peer_unconfirmed" && relay === "plugin_outdated") return t("lib-outbox.peer_unconfirmed_old_plugin");
  const key = typeof code === "string" ? IN_DOUBT_REASONS[code] : undefined;
  return key ? t(key) : undefined;
}

function nonEmptyString(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value : undefined;
}

function dialogOpenText(dialog: unknown): string {
  const title = nonEmptyString(dialog);
  return title ? t("lib-outbox.dialog_open_named", { dialog: title }) : t("lib-outbox.dialog_open");
}

/** A message refused (409, nothing delivered) because its conversation is moving to another launcher right now (the
 *  manager's `reason: "switching"`, logical_calls.go logicalSwitchingRefusal): it stays a failed bubble with Retry, and
 *  says so, never a bare "busy". */
export const conversationSwitching = (e: unknown): boolean =>
  e instanceof ApiError && e.status === 409 && e.body.reason === "switching" && e.body.delivered === "none";

/** Only the message outbox interprets a lost 409 body: it could have said op_id_reused, not that the draft was refused. */
function unknownMessageDelivery(e: ApiError): boolean {
  return e.body.delivered === "unknown" || (e.status === 409 && e.bodyReadFailed);
}

/** Why it didn't go, in words. */
export function failureText(e: unknown): string {
  if (e instanceof ApiError && e.code === "input_draft") return t("lib-outbox.input_draft");
  if (e instanceof ApiError && e.code === "dialog_open") return dialogOpenText(e.body.dialog);
  if (e instanceof ApiError && unknownMessageDelivery(e)) return inDoubtReason(e.code, e.body.relay_reason) ?? t("lib-outbox.delivery_unknown");
  if (conversationSwitching(e)) return t("lib-outbox.conversation_switching");
  return errorText(e);
}

/** What a kept entry's bubble says, using the page's current language for a dialog or a known uncertain send. */
export function entryReason(e: Pick<OutboxEntry, "error" | "code" | "inDoubt" | "relay" | "dialog" | "lostImages">): string {
  if (e.code === "dialog_open" && !e.inDoubt) {
    const reason = dialogOpenText(e.dialog);
    return e.lostImages && e.error ? `${reason} (${e.error})` : reason;
  }
  return (e.inDoubt ? inDoubtReason(e.code, e.relay) : undefined) ?? e.error ?? "";
}

/** Held for approval on the computer (peer_held): not a failure, the owner's step there is what is left. */
export function heldOnComputer(e: Pick<OutboxEntry, "code" | "inDoubt">): boolean {
  return Boolean(e.inDoubt) && e.code === "peer_held";
}

// ── the store's side ────────────────────────────────────

function list(key: string): OutboxEntry[] {
  return getState().outbox[key] ?? [];
}

/** Keep messages until their transcript copy arrives, they expire, or the user deletes them. */
function write(key: string, next: OutboxEntry[]) {
  if (conversationKeyDeleted(key)) return;
  const before = list(key);
  setOutbox(key, next);
  for (const e of before) if (!next.some((x) => x.id === e.id)) forgetOutgoing(key, e.id);
  for (const e of next) {
    const previous = before.find((x) => x.id === e.id);
    if (previous === e) continue; // another tab may already have settled this entry
    if (e.state === "sent" && previous) acceptOutgoing(key, e.id, e.acceptedAt ?? e.at);
    else keepOutgoing(key, e);
  }
}

function update(key: string, id: string, patch: Partial<OutboxEntry>) {
  write(key, list(key).map((e) => (e.id === id ? { ...e, ...patch } : e)));
}

const claimedBy = new Map<string, Set<string>>();

/** A fresh page for the tests: which transcript lines answered a sent message is kept for as long as the page runs
 *  (one answers no later message with the same words), so cases with the same chat and line ids start without it. */
export function resetOutboxClaimsForTests() {
  claimedBy.clear();
}

/** Drops what the transcript now has (ChatView calls it with the latest user messages and the tagged items). */
export function settleOutbox(mid: string, sid: string, users: Seen[]) {
  const key = outboxKey(mid, sid);
  const before = list(key);
  if (!before.length) return;
  const claimed = claimedBy.get(key) ?? new Set<string>();
  claimedBy.set(key, claimed);
  const after = settle(before, users, Date.now(), claimed);
  if (after.length !== before.length) {
    for (const e of before) if (!after.includes(e) && arrived(e, users)) settleMessageEcho(mid, sid, e.id);
    write(key, after);
  }
}

const clearFailure = { error: undefined, code: undefined, dialog: undefined, dialogMachine: undefined, dialogSession: undefined };
type FailureDetails = Pick<OutboxEntry, keyof typeof clearFailure>;

function failureDetails(err: unknown): FailureDetails {
  const apiError = err instanceof ApiError ? err : undefined;
  const body = apiError?.code === "dialog_open" ? apiError.body : undefined;
  return {
    error: failureText(err),
    code: apiError?.code,
    dialog: nonEmptyString(body?.dialog),
    dialogMachine: nonEmptyString(body?.machine_id),
    dialogSession: nonEmptyString(body?.session_id),
  };
}

/** A failed entry's fields for the error its send ended with. */
function failedWith(err: unknown): FailureDetails & Pick<OutboxEntry, "state" | "clearable" | "newId" | "inDoubt" | "relay"> {
  // A retry whose ID is already reserved must check that operation before another send can use a fresh ID.
  const inDoubt = err instanceof ApiError && (unknownMessageDelivery(err) || err.code === "op_id_reused");
  const relay = err instanceof ApiError && typeof err.body.relay_reason === "string" ? err.body.relay_reason : undefined;
  return {
    ...failureDetails(err),
    relay,
    // the hub stopped waiting (delivered "unknown"): it may have gone in, and its copy in the transcript settles it (settle)
    inDoubt,
    state: "failed",
    clearable: err instanceof ApiError && err.code === "input_draft" && typeof err.body.clearable === "string" ? err.body.clearable : undefined,
    // A definite answer stays on this id, so its ordinary Retry is another operation. An uncertain send has no Retry:
    // Check queries the original operation instead (a network gap with no answer still retries with the same id).
    newId: !inDoubt && !isTransient(err),
  };
}

/** A message this conversation's own composer sent that did not go (ChatView): from now on a failed bubble here, with
 *  why, "Retry" and "Delete", where it was sent; the box stays empty (#1122). */
export function keepFailed(mid: string, sid: string, sent: Pick<OutboxEntry, "id" | "text" | "images" | "at" | "launcher" | "model" | "editGroupId" | "reuseImagesFromItemId" | "afterRewind">, err: unknown) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key).filter((e) => e.id !== sent.id), { ...sent, ...failedWith(err) }]);
}

// ── one conversation's sends, in order ──────────────────

const sendTurns = new Map<string, Promise<void>>();
/** As long as a send can honestly take (a gap waited out, a session resuming): a POST still open after this hung (a send
 *  has no fetch timeout), and the later ones stop waiting for it. */
const SEND_TURN_MAX_MS = OP_OFFLINE_MS + OP_RETRY_MS;

/** Runs `post` once the conversation's earlier sends have settled, however they ended: two POSTs in flight can reach the
 *  hub in either order. With none before it, it starts at once. */
export function inSendOrder<T>(key: string, post: () => Promise<T>): Promise<T> {
  const before = sendTurns.get(key);
  const turn = before ? Promise.race([before, new Promise<void>((done) => setTimeout(done, SEND_TURN_MAX_MS))]).then(post) : post();
  const settled = turn.then(() => {}, () => {});
  sendTurns.set(key, settled);
  void settled.then(() => {
    if (sendTurns.get(key) === settled) sendTurns.delete(key);
  });
  return turn;
}

// ── kept across reloads ─────────────────────────────────

const KEPT_PREFIX = "outbox-msg:";
const keptKey = (key: string, id: string) => `${KEPT_PREFIX}${key}/${id}`;
type Outgoing = Pick<OutboxEntry, "id" | "text" | "images" | "at"> & Partial<OutboxEntry>;

// In-memory image payloads (and image-only sends that have no text to persist) kept across client-side
// conversation switches in the same tab, keyed by keptKey(key, id). Never written to localStorage.
const keptImages = new Map<string, OutboxImage[]>();
const keptImageOnly = new Map<string, Outgoing>();
const cloneImages = (images: OutboxImage[]): OutboxImage[] => images.map(({ mime, data }) => ({ mime, data }));
// Moves on every change to the kept copies: this page's own, and another tab's (a storage event). restoreOutbox
// reads every key in localStorage, and a transcript update calls it again: with these copies, the store's list and the
// sends in flight all as they were last time, it would bring nothing back, so it does not read them again.
let keptRevision = 0;
if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key.startsWith(KEPT_PREFIX)) keptRevision++;
  });
}
const lastRestore = new Map<string, { revision: number; entries: OutboxEntry[] | undefined; inFlight: string }>();

/** Keeps one message's words until its transcript copy arrives (pictures stay in memory for same-tab navigation,
 *  never in localStorage where they would fill the quota). Storage can be full or refused; the message then lasts
 *  only as long as the page. */
export function keepOutgoing(key: string, e: Outgoing) {
  if (conversationKeyDeleted(key)) return;
  keptRevision++;
  const hasText = Boolean(e.text.trim());
  const hasImages = e.images.length > 0;
  if (!hasText && !hasImages) return;
  const storageKey = keptKey(key, e.id);
  if (!hasText) {
    keptImageOnly.set(storageKey, { ...e, images: cloneImages(e.images) });
    keptImages.set(storageKey, cloneImages(e.images));
    return;
  }
  keptImageOnly.delete(storageKey);
  try {
    storeValue(storageKey, JSON.stringify({
      id: e.id, text: e.text, at: e.at, launcher: e.launcher, model: e.model, newId: e.newId, inDoubt: e.inDoubt,
      error: e.error, code: e.code, dialog: e.dialog, dialogMachine: e.dialogMachine, dialogSession: e.dialogSession,
      relay: e.relay, state: e.state, acceptedAt: e.acceptedAt, wordsOnly: e.wordsOnly, clearable: e.clearable, images: e.images.length,
      editGroupId: e.editGroupId, reuseImagesFromItemId: e.reuseImagesFromItemId, afterRewind: e.afterRewind, inboxItemId: e.inboxItemId,
    }));
    if (hasImages) keptImages.set(storageKey, cloneImages(e.images));
    else keptImages.delete(storageKey);
  } catch {
    keptImages.delete(storageKey);
    // only this page's copy then
  }
}

/** HTTP acceptance keeps the bubble pending across reloads, but never revives a copy already settled by an echo
 *  (possibly in another tab) before the HTTP response arrived. */
export function acceptOutgoing(key: string, id: string, acceptedAt = Date.now()) {
  if (conversationKeyDeleted(key)) return;
  keptRevision++;
  // Navigation can restore the message while its original page's POST is still open. Update that existing bubble
  // too; the original component's setPending no longer reaches it. An already settled entry stays absent.
  const entries = list(key);
  if (entries.some((e) => e.id === id && e.state !== "sent")) {
    setOutbox(key, entries.map((e) => e.id === id ? { ...e, ...clearFailure, state: "sent", acceptedAt, clearable: undefined, newId: undefined, inDoubt: undefined } : e));
  }
  const storageKey = keptKey(key, id);
  const mem = keptImageOnly.get(storageKey);
  if (mem) {
    keptImageOnly.set(storageKey, { ...mem, ...clearFailure, state: "sent", acceptedAt, clearable: undefined, newId: undefined, inDoubt: undefined });
  }
  try {
    const saved = storedValue(storageKey);
    if (saved === null) return;
    storeValue(storageKey, JSON.stringify({ ...JSON.parse(saved), ...clearFailure, state: "sent", acceptedAt, newId: undefined, inDoubt: undefined }));
  } catch {
    // storage unavailable: keep only the current page's bubble
  }
}

export function forgetOutgoing(key: string, id: string) {
  keptRevision++;
  const storageKey = keptKey(key, id);
  keptImages.delete(storageKey);
  keptImageOnly.delete(storageKey);
  try {
    removeStoredValue(storageKey);
  } catch {
    // nothing to clear
  }
}

function keptEntries(key: string): (Outgoing & { lostImages: boolean })[] {
  const out: (Outgoing & { lostImages: boolean })[] = [];
  const seen = new Set<string>();
  const prefix = keptKey(key, "");
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const name = localStorage.key(i);
      if (!name?.startsWith(prefix)) continue;
      const { images, ...k } = JSON.parse(storedValue(name) ?? "null") as Omit<Outgoing, "images"> & { images?: number };
      if (k.id && typeof k.text === "string") {
        const kept = keptImages.get(name);
        out.push({ ...k, images: kept ? cloneImages(kept) : [], lostImages: Boolean(images) && !kept?.length });
        seen.add(k.id);
      }
    }
  } catch {
    // storage unavailable or an unreadable entry: nothing to bring back from localStorage
  }
  for (const [name, k] of keptImageOnly) {
    if (!name.startsWith(prefix) || seen.has(k.id)) continue;
    out.push({ ...k, images: cloneImages(k.images), lostImages: false });
  }
  return out;
}

/** Failed entries written before a clear floor timestamp (type predicate helper). */
const failedBefore = (e: { state?: OutboxEntry["state"]; at: number }, floor: number): boolean =>
  e.state === "failed" && typeof e.at === "number" && Number.isFinite(e.at) && e.at < floor;

/** Drops abandoned failed messages before a conversation clear floor (`clear_floor_at`, milliseconds or ISO): they
 *  belong to the history the clear removed. Sends on their way and failures at or after the boundary stay. Prunes
 *  both the store and stored copies not restored yet; returns how many entries were pruned. */
export function pruneOutboxBefore(mid: string, sid: string, clearFloorAt: number | string): number {
  const floor = typeof clearFloorAt === "string" ? Date.parse(clearFloorAt) : clearFloorAt;
  if (!Number.isFinite(floor)) return 0;
  const key = outboxKey(mid, sid);
  const before = list(key);
  const after = before.filter((e) => !failedBefore(e, floor));
  let pruned = before.length - after.length;
  if (pruned) write(key, after);
  for (const entry of keptEntries(key)) {
    if (!failedBefore(entry, floor)) continue;
    forgetOutgoing(key, entry.id);
    pruned++;
  }
  return pruned;
}

const restored = new Set<string>();

/** After a reload: accepted messages return as sent, without resending; unconfirmed ones as failed with Retry (or Check
 *  when their outcome was uncertain) and Delete, once the transcript is in, so a message that did reach the hub is
 *  settled (settle) before it shows. Abandoned failed and unsent entries past FAILED_RETENTION_MS are forgotten.
 *  `inFlight`: ids this page is sending right now, which already have their bubble. */
export function restoreOutbox(mid: string, sid: string, inFlight: string[] = []) {
  if (conversationDeleted(mid, sid)) return;
  const key = outboxKey(mid, sid);
  const first = !restored.has(key);
  const flying = inFlight.join("\n");
  const last = lastRestore.get(key);
  if (!first && last?.revision === keptRevision && last.entries === getState().outbox[key] && last.inFlight === flying) return;
  restored.add(key);
  const now = Date.now();
  const back = keptEntries(key).filter((k) => {
    // Only the first visit recovers unconfirmed/failed sends. A later transcript update must not turn another tab's
    // live POST into a failed bubble with Retry. Accepted messages can return whenever this conversation is revisited.
    if (k.state !== "sent" && !first) return false;
    if (inFlight.includes(k.id) || list(key).some((e) => e.id === k.id)) return false;
    // Preserve the original grace across reloads: a transcript may never echo a command verbatim, and retaining it
    // indefinitely would leave a stale pending bubble and stored text forever. Unconfirmed sends still need Retry.
    if (k.state === "sent" && now - (k.acceptedAt ?? k.at) >= SENT_GRACE_MS) {
      forgetOutgoing(key, k.id);
      return false;
    }
    // Abandoned failures and unsent messages have a bounded local life; fresh refusals keep Retry and Delete.
    if (k.state !== "sent" && now - k.at >= FAILED_RETENTION_MS) {
      forgetOutgoing(key, k.id);
      return false;
    }
    return true;
  });
  if (back.length) setOutbox(key, [...list(key), ...restoredEntries(back)]);
  lastRestore.set(key, { revision: keptRevision, entries: getState().outbox[key], inFlight: flying });
}

function restoredEntries(back: (Outgoing & { lostImages: boolean })[]): OutboxEntry[] {
  return back.map(({ lostImages, images, ...k }): OutboxEntry => ({
    ...k, images, restored: true,
    ...(k.state === "sent"
      ? { ...clearFailure, state: "sent" }
      : {
        state: "failed", lostImages,
        error: lostImages ? t("lib-outbox.not_confirmed_images")
          : k.error ?? t(k.inDoubt ? "lib-outbox.delivery_unknown" : "lib-outbox.not_confirmed"),
      }),
  }));
}

/** A fresh page for the tests: every conversation can restore its unconfirmed messages once again. */
export function resetRestoredForTests() {
  restored.clear();
  lastRestore.clear();
  keptImages.clear();
  keptImageOnly.clear();
}

/** How the node says your own message went into a Claude outside Persona's terminals (session.send's answer). */
export type DeliveryReply = { delivered_as?: string; relay_reason?: string };

/**
 * What to tell you when your own message to a Claude with Persona's plugin went through its message inbox instead of
 * as your input (docs/integrations/claude-integration.md "Owner input through the Persona plugin"): the Agent may not
 * take it as your approval. Nothing when it went in as your input, or when the session has no plugin (it always used
 * the inbox there, and its row says so).
 */
export function relayNotice(reply?: DeliveryReply): string | undefined {
  if (reply?.delivered_as !== "relayed") return undefined;
  switch (reply.relay_reason) {
    case "busy":
      return t("lib-outbox.relayed_busy");
    case "plugin_outdated":
      return t("lib-outbox.relayed_old_plugin");
    case "plugin_unavailable":
    case "plugin_refused":
    case "plugin_unconfirmed":
      return t("lib-outbox.relayed_plugin");
  }
  return undefined;
}

async function deliver(mid: string, sid: string, e: OutboxEntry, clearDraft?: string, flight = beginMessageSend(mid, sid, e.id, e.text)): Promise<boolean> {
  const key = outboxKey(mid, sid);
  try {
    // stays sending through a gap (a hub restart); the client_msg_id is the op id
    const r = await inSendOrder(key, () => apiOp<({ launcher_note?: string; waits_on_computer?: boolean } & DeliveryReply & KeptReply) | undefined>(`${sessionPath(mid, sid)}/messages`, {
      ...flight.request,
      method: "POST",
      opId: e.id,
      json: {
        text: e.text,
        images: e.images.length ? e.images : undefined,
        client_msg_id: e.id,
        launcher: e.launcher || undefined,
        model: e.model || undefined,
        clear_draft: clearDraft,
        edit_group_id: e.editGroupId || undefined,
        reuse_images_from_item_id: e.reuseImagesFromItemId || undefined,
      },
    }));
    assertDelivered(r); // a bare operation receipt is no delivery (#10194)
    if (!flight.current()) {
      if (list(key).includes(e)) keepFailed(mid, sid, e, new ApiError(502, "", { delivered: "unknown" }));
      return true;
    }
    if (isKept(r)) {
      // the assistant keeps it and sends it by itself: the row's bubble shows it on every device from now on
      flight.finish("failed");
      write(key, list(key).filter((x) => x.id !== e.id));
      showKept(mid, sid, r?.undelivered);
      return true;
    }
    flight.finish("delivered");
    update(key, e.id, { ...clearFailure, state: "sent", acceptedAt: Date.now(), clearable: undefined });
    showLauncherNote(`${mid}/${sid}`, r?.launcher_note);
    // An outside-terminal Claude took it behind a question only the computer can answer (#5890).
    if (r?.waits_on_computer) toast(t("lib-outbox.waits_on_computer"), "info");
    const relayed = relayNotice(r);
    if (relayed) toast(relayed, "info");
    return true;
  } catch (err) {
    if (!flight.current()) {
      if (list(key).includes(e)) keepFailed(mid, sid, e, err);
      return false;
    }
    if (flight.echoed()) return true;
    flight.finish("failed");
    update(key, e.id, failedWith(err));
    return false;
  } finally {
    flight.finish();
  }
}

/** Shows the message in that conversation and sends it; false when it didn't go (the bubble says why). */
export function sendToSession(mid: string, sid: string, out: { text: string; images?: OutboxImage[] }, opts: { launcher?: string; model?: string } = {}): Promise<boolean> {
  return queueToSession(mid, sid, out, opts).sent;
}

/** sendToSession, also naming the entry it made: for a place that offers its own retry of it (the overview's Continue). */
export function queueToSession(mid: string, sid: string, out: { text: string; images?: OutboxImage[] }, opts: { launcher?: string; model?: string } = {}): { id: string; sent: Promise<boolean> } {
  const key = outboxKey(mid, sid);
  const e: OutboxEntry = { id: uuid(), text: out.text, images: out.images ?? [], at: Date.now(), state: "sending", launcher: opts.launcher, model: opts.model };
  const flight = beginMessageSend(mid, sid, e.id, e.text);
  noteWritten(e.id, e.at);
  write(key, [...list(key), e]);
  return { id: e.id, sent: deliver(mid, sid, e, undefined, flight) };
}

/** One entry of a conversation's outbox, as it stands. */
export function outboxEntry(mid: string, sid: string, id: string): OutboxEntry | undefined {
  return list(outboxKey(mid, sid)).find((e) => e.id === id);
}

interface ClientOperation {
  id?: string;
  kind?: string;
  target?: { path?: string };
  state?: string;
  result?: { status?: number; body?: string };
}

export type OutboxCheck = "applied" | "not_applied" | "unknown" | "unavailable" | "stale";
// The hub retains client operations for 30 days. Give recent sends room for clock skew.
const MISSING_OP_RETRY_MS = 24 * 60 * 60 * 1000;
const checks = new WeakMap<OutboxEntry, Promise<OutboxCheck>>();
const rechecks = new Map<string, Set<() => void>>();

/** Every mounted view of a conversation receives late Check refreshes, including for a Check started before a leave
 *  and return. Each cleanup removes only its own registration, leaving other mounted views registered. */
export function registerOutboxRecheck(mid: string, sid: string, recheck: () => void): () => void {
  const key = outboxKey(mid, sid);
  const mounted = rechecks.get(key) ?? new Set<() => void>();
  mounted.add(recheck);
  rechecks.set(key, mounted);
  return () => {
    mounted.delete(recheck);
    if (!mounted.size && rechecks.get(key) === mounted) rechecks.delete(key);
  };
}

function messageOperation(op: ClientOperation, mid: string, sid: string, id: string): boolean {
  // Go stores r.URL.Path, already decoded once. Compare the raw ids directly: decoding the receipt again would turn a
  // literal "%2F" in an id into a slash. Also accept the previously encoded form for compatibility.
  const decoded = `/api/v1/sessions/${mid}/${sid}/messages`, encoded = `/api/v1${sessionPath(mid, sid)}/messages`;
  return typeof op?.id === "string" && op.id.toLowerCase() === id.toLowerCase() && op.kind === "message" &&
    (op.target?.path === decoded || op.target?.path === encoded);
}

/** The saved HTTP outcome, when the hub recorded one. A recovered operation may have no result. */
function operationOutcome(op: ClientOperation): ApiError | undefined {
  const saved = op.result;
  if (!saved?.body || typeof saved.status !== "number") return;
  try {
    const bytes = Uint8Array.from(atob(saved.body), (c) => c.charCodeAt(0));
    const body = JSON.parse(new TextDecoder().decode(bytes)) as Record<string, unknown>;
    const message = typeof body.error === "string" && body.error ? body.error : `HTTP ${saved.status}`;
    return new ApiError(saved.status, message, body);
  } catch {
    // Missing or unreadable results have only the operation's state.
  }
}

function refreshOutboxTranscript(key: string) {
  // Snapshot the registrations: a reload can mount or unmount a view.
  for (const recheck of [...(rechecks.get(key) ?? [])]) {
    try { recheck(); } catch {
      // A view that closed cannot refresh; the other views still can.
    }
  }
}

/** Read-only reconciliation of an uncertain send. A saved success or a reliable echo settles it.
 *  A definite failure or a missing recent operation brings Retry back. */
export function checkOutbox(mid: string, sid: string, id: string): Promise<OutboxCheck> {
  return readDelivery(mid, sid, id, true);
}

function readDelivery(mid: string, sid: string, id: string, refreshTranscript: boolean): Promise<OutboxCheck> {
  const key = outboxKey(mid, sid);
  const entry = list(key).find((x) => x.id === id);
  if (!entry || entry.state !== "failed" || !entry.inDoubt) return Promise.resolve("stale");
  const existing = checks.get(entry);
  if (existing) return existing;
  const token = getToken(), tokenOwner = credentialOwner();
  const current = () => credentialOwner() === tokenOwner && getToken() === token && list(key).find((x) => x.id === id) === entry;
  const run = (async (): Promise<OutboxCheck> => {
    let op: ClientOperation | undefined;
    let missing = false;
    let unavailable = false;
    try {
      op = await api<ClientOperation>(`/ops/${encodeURIComponent(id)}`, { token, tokenOwner, isAuthContextCurrent: current });
    } catch (err) {
      // Only the hub's operation lookup can report a missing receipt. A gateway or an older hub may return its own 404.
      missing = err instanceof ApiError && err.status === 404 && err.isJson && err.code === "not_found" && err.body.error === "no such operation";
      unavailable = !missing;
    }
    if (!current()) return "stale";
    if (refreshTranscript) refreshOutboxTranscript(key);
    if (!current()) return "stale";
    const receipt = op && messageOperation(op, mid, sid, id) ? op : undefined;
    const outcome = receipt && (receipt.state === "failed" || receipt.state === "unknown") ? operationOutcome(receipt) : undefined;
    if (receipt?.state === "done" || outcome?.body.delivered === "yes") {
      update(key, id, { ...clearFailure, state: "sent", acceptedAt: Date.now(), clearable: undefined, newId: undefined, inDoubt: undefined, checkFailed: undefined });
      return "applied";
    }
    if (receipt?.state === "failed" || outcome?.body.delivered === "none") {
      const failure = outcome ? failureDetails(outcome) : { ...clearFailure, error: t("lib-outbox.delivery_failed") };
      update(key, id, { ...failure, inDoubt: false, newId: true, checkFailed: undefined });
      return "not_applied";
    }
    const age = Date.now() - entry.at;
    if (missing && isUUID(id) && age >= 0 && age < MISSING_OP_RETRY_MS && !entry.lostImages && !inDoubtReason(entry.code, entry.relay)) {
      // The hub claims UUID operations before sending. Reuse the ID so that a concurrent original send still wins once.
      update(key, id, { ...clearFailure, error: t("lib-outbox.delivery_not_recorded"), inDoubt: false, newId: false, checkFailed: undefined });
      return "not_applied";
    }
    // Pending and unknown keep the original id and the read-only fallback. This hint belongs to this page.
    if (!entry.checkFailed) setOutbox(key, list(key).map((e) => e === entry ? { ...e, checkFailed: true } : e));
    return unavailable ? "unavailable" : "unknown";
  })();
  checks.set(entry, run);
  const forget = () => checks.delete(entry);
  void run.then(forget, forget);
  return run;
}

const RECHECK_DELAY_MS = 250;

/** Coalesce recovery signals across conversations, including ones whose bubbles are off screen. */
export function startOutboxRechecks(): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  let scanAll = false;
  let previous = getState().outbox;
  const schedule = (all: boolean) => {
    if (!Object.keys(previous).length) return;
    scanAll ||= all;
    clearTimeout(timer);
    timer = setTimeout(() => {
      const includeChecked = scanAll;
      scanAll = false;
      if (!getToken() || navigator.onLine === false || isWriteBlockedByCompat()) return;
      const owner = credentialOwner();
      for (const [key, entries] of Object.entries(getState().outbox)) {
        const split = key.indexOf("/");
        if (split <= 0) continue;
        const mid = key.slice(0, split), sid = key.slice(split + 1);
        const jobs = entries
          .filter((entry) => entry.state === "failed" && entry.inDoubt && (includeChecked || !entry.checkFailed) && !checks.has(entry))
          .map((entry) => readDelivery(mid, sid, entry.id, false));
        // A burst can include several messages from the same chat. Read its open transcript once.
        if (jobs.length) void Promise.all(jobs).then((results) => {
          if (credentialOwner() === owner && results.some((result) => result !== "stale")) refreshOutboxTranscript(key);
        });
      }
    }, RECHECK_DELAY_MS);
  };
  const recover = () => schedule(true);
  const foreground = () => { if (document.visibilityState === "visible") recover(); };
  const offHello = onHubEvent("hello", recover);
  const offOutbox = subscribe(() => {
    const next = getState().outbox;
    if (next === previous) return;
    const added = Object.entries(next).some(([key, entries]) =>
      entries.some((entry) => entry.state === "failed" && entry.inDoubt && !entry.checkFailed && !previous[key]?.includes(entry)));
    previous = next;
    // A send can become uncertain without a disconnect. This also picks up messages restored when a chat opens.
    if (added && document.visibilityState === "visible") schedule(false);
  });
  window.addEventListener("online", recover);
  window.addEventListener("focus", foreground);
  document.addEventListener("visibilitychange", foreground);
  recover();
  return () => {
    clearTimeout(timer);
    offHello();
    offOutbox();
    window.removeEventListener("online", recover);
    window.removeEventListener("focus", foreground);
    document.removeEventListener("visibilitychange", foreground);
  };
}

/** Shows an accepted Inbox turn until its manager confirms delivery. */
export function notePendingHandoff(mid: string, sid: string, id: string, text: string, inboxItemId: string, images?: OutboxImage[]) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key), { id, text, images: images ?? [], inboxItemId, at: Date.now(), state: "sending" }]);
  return (sent: boolean) => {
    if (sent) update(key, id, { state: "sent", acceptedAt: Date.now() });
    else write(key, list(key).filter((entry) => entry.id !== id));
  };
}

/** A message that already went in another way (the prompt that started a conversation): its bubble until the transcript has it. */
export function noteSent(mid: string, sid: string, out: { text: string; images?: OutboxImage[]; inboxItemId?: string }) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key), {
    id: uuid(), wordsOnly: true, text: out.text, images: out.images ?? [], inboxItemId: out.inboxItemId, at: Date.now(), state: "sent",
  }]);
}

/** A send the conversation refused only because it was compacting its context (code compacting, nothing typed): it
 *  waits in the bubble as queued and goes again by itself once compaction ends (#25317), never as a failed send. */
export function waitsForCompaction(e: Pick<OutboxEntry, "state" | "code" | "inDoubt">): boolean {
  return e.state === "failed" && !e.inDoubt && e.code === "compacting";
}

/** Sends again every message of this conversation that waits for its compaction (waitsForCompaction). */
export function retryCompactionWaiters(mid: string, sid: string): void {
  if (isWriteBlockedByCompat()) return;
  for (const e of list(outboxKey(mid, sid))) if (waitsForCompaction(e)) void retryOutbox(mid, sid, e.id);
}

export function retryOutbox(mid: string, sid: string, id: string, clearDraft?: string): Promise<boolean> {
  return retryOutboxEntry(mid, sid, id, clearDraft).sent;
}

/** retryOutbox, also naming the entry the retry is (a new id only after a definite answer). */
export function retryOutboxEntry(mid: string, sid: string, id: string, clearDraft?: string): { id: string; sent: Promise<boolean> } {
  const key = outboxKey(mid, sid);
  const e = list(key).find((x) => x.id === id);
  if (!e || e.state !== "failed") return { id, sent: Promise.resolve(false) };
  // Every entry point is held to the same rule: an uncertain send is checked, never posted again under a new id.
  if (e.inDoubt) return { id, sent: checkOutbox(mid, sid, id).then((result) => result === "applied") };
  // A gap the hub never answered is retried with the same id (the hub does it at most once). A definite answer stays
  // on the old receipt, so this ordinary Retry is a new operation.
  const next: OutboxEntry = { ...e, ...clearFailure, id: e.newId ? uuid() : e.id, newId: false, state: "sending", acceptedAt: undefined, at: Date.now() };
  const flight = beginMessageSend(mid, sid, next.id, next.text);
  noteWritten(next.id, next.at);
  write(key, list(key).map((x) => (x.id === id ? next : x)));
  return { id: next.id, sent: deliver(mid, sid, next, clearDraft, flight) };
}

/** Drops one message from the conversation's outbox, and its copy kept for reloads; nothing is sent. A failed one is
 *  only on this device, so this is its Delete (#4626). Returns what puts it back where it was (Undo), nothing when it
 *  was not there. */
export function discardOutbox(mid: string, sid: string, id: string): (() => void) | undefined {
  const key = outboxKey(mid, sid);
  const before = list(key);
  const at = before.findIndex((e) => e.id === id);
  if (at < 0) return undefined;
  const gone = before[at];
  write(key, before.filter((e) => e.id !== id));
  return () => {
    const now = list(key);
    if (now.some((e) => e.id === gone.id)) return;
    write(key, [...now.slice(0, at), gone, ...now.slice(at)]);
  };
}

/** Ask Persona loads its manager/op-id orchestration only when the owner uses it. */
export function askPersona(text: string): Promise<void> {
  const context = { credential: credentialOwner(), manager: chosenManager() ?? undefined, opId: uuid() };
  return import("./ask-persona").then((m) => m.askPersona(text, context));
}

// The conversations a page opened for an item's own assistant (a hand-off, an inbox item's Ask Persona, an inbox
// chat's summary): the computer each runs on and whose it is. The page that shows one (PersonaAssistant) finds it there when it
// is another assistant's than the current one, which stays current (docs/assistant/managers.md "Clients": an item's
// things open as themselves and never change the pick).
const homes = new Map<string, { machine: string; manager?: string }>();

/** owner's conversation sid, on computer machine (owner none: the default's): its requests go to owner, and its page
 *  shows it on that computer, whichever assistant is current. */
export function adoptConversation(owner: string | undefined, sid: string, machine: string) {
  noteConversation(sid, otherManager(owner));
  if (sid && machine) homes.set(sid, { machine, manager: owner });
}

/** Where a conversation adopted here runs and whose it is (undefined: none adopted). */
export function adoptedConversation(sid: string): { machine: string; manager?: string } | undefined {
  return homes.get(sid);
}

onConversationDeleted((mid, sid) => {
  const key = outboxKey(mid, sid);
  for (const entry of keptEntries(key)) forgetOutgoing(key, entry.id);
  const prefix = keptKey(key, "");
  for (const name of [...keptImages.keys()]) if (name.startsWith(prefix)) keptImages.delete(name);
  for (const name of [...keptImageOnly.keys()]) if (name.startsWith(prefix)) keptImageOnly.delete(name);
  restored.delete(key);
});

onCredentialChange(() => {
  // Keep durable words/op ids for recovery, but no private memory or in-page restore marks cross a credential boundary.
  for (const key of Object.keys(getState().outbox)) setOutbox(key, []);
  for (const memory of [restored, claimedBy, written, sendTurns, keptImages, keptImageOnly, rechecks, homes]) memory.clear();
});
