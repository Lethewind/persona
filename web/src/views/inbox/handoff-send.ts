// What the Inbox's hand-off bar and rows send, and where View goes (docs/assistant/inbox.md "Item actions"): the same
// requests Hand to AI's dialog makes (InboxDialogs.tsx), held behind the bar's toast (lib/inbox-handoff.ts) instead of
// sent at once, and staying on the page. A current detail supplies the context and the manager's preset words.
import { api, ApiError, errorText } from "../../lib/api";
import { startConversation } from "../../lib/assistant-start";
import { enqueueInboxTurn } from "../../lib/assistant-turn";
import type { DraftImage } from "../../lib/drafts";
import { baseName, uuid } from "../../lib/format";
import { handOffSourceKey, recallHandOff, rememberHandOff, storedAgentPath, storedConversationPath } from "../../lib/handoff-memory";
import { itemKey, type InboxItem } from "../../lib/inbox";
import { handOffToMain, itemPath, itemRequest, setDone } from "../../lib/inbox-more";
import { HandOffQueue, setTypedAsk, startTarget, storedHandOffTarget, typedAsk, type HandOffJob, type HandOffPreset, type HandOffTarget } from "../../lib/inbox-handoff";
import { handOffContext, handOffMessage, recordHandOff } from "../../lib/inbox-page";
import { otherManager, ownerHeaders } from "../../lib/manager-choice";
import { machineWithHub } from "../../lib/mesh";
import { openNewAgent } from "../../lib/new-agent";
import { isTransient } from "../../lib/ops";
import { askPersonaOf } from "../../lib/ask-persona";
import { adoptConversation, entryReason, inSendOrder, notePendingHandoff, noteSent, outboxEntry, outboxKey, queueToSession, retryOutboxEntry, type OutboxImage } from "../../lib/outbox";
import { conversationPage } from "../../lib/conversation-page";
import { navigate } from "../../lib/router";
import { getState, refreshAssistant } from "../../lib/store";
import { t } from "../../i18n";
import { toast } from "../../ui/atoms";
import { readHandoffConversations, unavailableReason } from "./handoff-conversations";
import { validateAgent } from "./handoff-agents";
import { handoffContent } from "./handoff-content";

export const HANDOFF_IMAGES_FEATURE = "inbox_handoff_images";

type Place = { machine_id: string; session_id: string };
type HandoffAttempt = { text: string; id: string; version?: string; uncertain?: boolean };

/** Per hand-off: the main chat's text and client id kept while a try may have gone (the same hand-off again, never a
 *  second one), an existing session's outbox entry to retry, and where it went (View). */
const attempts = new Map<number, HandoffAttempt>();
const reread = new Set<number>();
const legacy = new Set<number>();
const mainInFlight = new Set<number>();
const outboxIds = new Map<number, string>();
const places = new Map<number, Place>();
const imageSettlers = new Map<number, (restore: boolean) => void>();

function settleJobImages(id: number, restore: boolean) {
  const settle = imageSettlers.get(id);
  if (!settle) return;
  imageSettlers.delete(id);
  settle(restore);
}

/** Keep the attempt when the hub may have taken it without a reply. */
const mayHaveGone = (e: unknown) => isTransient(e) || (e instanceof ApiError && (e.code === "assistant_in_doubt" || e.code === "assistant_offline"));

async function validateConversation(item: InboxItem, target: Place) {
  const { choices, unavailable } = await readHandoffConversations(item, "send");
  const same = (c: Place) => c.machine_id === target.machine_id && c.session_id === target.session_id;
  const blocked = unavailable.find(same);
  if (blocked) throw new Error(unavailableReason(blocked.reason));
  if (!choices.some(same)) throw new Error(t("inbox-quick.conversation_unavailable"));
}

/** Keep exactly the same context and client ID if an admission reply went missing. */
async function attemptFor(job: HandOffJob<InboxItem>): Promise<HandoffAttempt> {
  const kept = attempts.get(job.id);
  if (kept) return kept;
  const full = await handoffContent(job.item, reread.has(job.id) ? undefined : job.page);
  const ask = (job.preset && full.handoff?.presets?.find((p) => p.id === job.preset)?.ask) || job.ask;
  const attempt = { text: handOffMessage(full, ask, Boolean(job.images?.length)), id: uuid(), version: full.version };
  attempts.set(job.id, attempt);
  return attempt;
}

function sourceKey(item: InboxItem) {
  return handOffSourceKey(item.source, item.mutes, otherManager(item.manager));
}

export function recallInboxHandOff(item: InboxItem) {
  const key = sourceKey(item);
  return key && recallHandOff(key);
}

/** This source goes there next time (#2121). */
export function rememberInboxHandOff(item: InboxItem, target: string) {
  const key = sourceKey(item);
  if (key) rememberHandOff(key, target);
}

async function deliver(job: HandOffJob<InboxItem>): Promise<void> {
  const { item, target } = job;
  const images = job.images?.length ? job.images : undefined;
  const withImages = images ? { images } : {};
  const canHandoffImages = getState().features.includes(HANDOFF_IMAGES_FEATURE);
  if (images && !canHandoffImages && (target.kind === "main" || target.kind === "conversation")) {
    throw new Error(t("inbox-quick.images_unsupported"));
  }
  if (target.kind !== "agent" && !legacy.has(job.id) && (!images || canHandoffImages)) {
    const attempt = await attemptFor(job);
    const { text, id, version } = attempt;
    const session = target.kind === "conversation" ? { machine_id: target.machine_id, session_id: target.session_id } : undefined;
    let pending: ReturnType<typeof notePendingHandoff> | undefined;
    let opened = false;
    const send = () => enqueueInboxTurn(`${itemPath(item.id)}/handoff/queue`, {
      text, ...withImages, version, session, main: target.kind === "main" || undefined, title: target.kind === "conversation" ? target.title : undefined,
      client_id: id, mark_done: job.markDone,
    }, id, itemRequest(item), () => {
      if (!session) return;
      adoptConversation(item.manager, session.session_id, session.machine_id);
      pending = notePendingHandoff(session.machine_id, session.session_id, id, text, item.id, images);
      places.set(job.id, session);
      opened = handOffs.openAccepted(job.id);
    }, attempt.uncertain);
    let checked = !session || attempt.uncertain;
    try {
      const started = session ? await inSendOrder(outboxKey(session.machine_id, session.session_id), async () => {
        // A previous message may have held this turn while the destination changed.
        // After a lost reply, resolve the original operation even if the row is now gone.
        if (!checked) {
          await validateConversation(item, session);
          checked = true;
        }
        return send();
      }) : await send();
      if (started) {
        attempts.delete(job.id);
        const to = started.session;
        adoptConversation(item.manager, to.session_id, to.machine_id);
        if (pending) pending(true);
        else noteSent(to.machine_id, to.session_id, { text, ...withImages, inboxItemId: item.id });
        void refreshAssistant().catch(() => {});
        places.set(job.id, to);
        rememberInboxHandOff(item, storedHandOffTarget(target));
        return;
      }
      legacy.add(job.id);
    } catch (e) {
      pending?.(false);
      if (opened) toast(errorText(e), "error", { label: t("inbox-quick.retry"), run: () => handOffs.retry(job.id) });
      if (checked && mayHaveGone(e)) attempt.uncertain = true;
      else {
        attempts.delete(job.id);
        reread.add(job.id);
      }
      throw e;
    }
  }
  if (target.kind === "agent" || target.kind === "conversation") {
    // An existing destination's outbox keeps the message and operation ID through a Retry.
    const prior = outboxIds.get(job.id);
    if (!prior || outboxEntry(target.machine_id, target.session_id, prior)?.state !== "sent") {
      let entry;
      if (prior) {
        if (target.kind === "conversation") await validateConversation(item, target);
        else await validateAgent(item, target);
        entry = retryOutboxEntry(target.machine_id, target.session_id, prior);
      } else {
        const { text } = await attemptFor(job);
        if (target.kind === "conversation") {
          adoptConversation(item.manager, target.session_id, target.machine_id);
        } else await validateAgent(item, target);
        entry = queueToSession(target.machine_id, target.session_id, { text, ...withImages });
      }
      outboxIds.set(job.id, entry.id);
      if (!(await entry.sent)) {
        const failed = outboxEntry(target.machine_id, target.session_id, entry.id);
        throw new Error((failed && entryReason(failed)) || t("inbox-quick.not_sent"));
      }
    }
    attempts.delete(job.id);
    outboxIds.delete(job.id);
    places.set(job.id, target);
    if (target.kind === "conversation") {
      void recordHandOff(item, target, "conversation", target.title);
      void refreshAssistant().catch(() => {});
    } else {
      void recordHandOff(item, target, "agent", target.title || item.title);
    }
    rememberInboxHandOff(item, storedHandOffTarget(target));
    if (job.markDone) void setDone(item, true);
    return;
  }
  if (target.kind === "main") {
    const alreadyTried = mainInFlight.has(job.id);
    const { text, id } = await attemptFor(job);
    mainInFlight.add(job.id);
    let to: Place;
    try {
      to = await (images ? handOffToMain(item, text, id, false, images) : handOffToMain(item, text, id));
    } catch (e) {
      if (!alreadyTried && e instanceof ApiError && (e.status === 404 || e.status === 405)) {
        // An older hub or manager: the text goes to the main conversation as a plain message, which opens, as Hand to
        // AI always did there; nothing to write back to. A failure after it opens shows there with Retry.
        attempts.delete(job.id);
        const { sent } = await (images ? askPersonaOf(item.manager, text, images) : askPersonaOf(item.manager, text));
        if (job.markDone && await sent) void setDone(item, true);
        rememberInboxHandOff(item, target.kind);
        return;
      }
      if (!mayHaveGone(e)) attempts.delete(job.id);
      throw e;
    }
    attempts.delete(job.id);
    // its requests go to the item's manager; View opens it there, the current assistant unchanged
    adoptConversation(item.manager, to.session_id, to.machine_id);
    noteSent(to.machine_id, to.session_id, { text, ...withImages, inboxItemId: item.id });
    void refreshAssistant().catch(() => {});
    places.set(job.id, to);
    rememberInboxHandOff(item, target.kind);
    if (job.markDone) void setDone(item, true);
    return;
  }
  // a new conversation of the item's own manager, whatever assistant is current
  const { text, id } = await attemptFor(job);
  const r = await startConversation({ prompt: text, ...withImages }, ownerHeaders(item.manager), id).catch((e: unknown) => {
    if (!mayHaveGone(e)) attempts.delete(job.id);
    throw e;
  });
  attempts.delete(job.id);
  void recordHandOff(item, r.session, "conversation", r.session.title);
  adoptConversation(item.manager, r.session.session_id, r.session.machine_id);
  noteSent(r.session.machine_id, r.session.session_id, { text, ...withImages });
  void refreshAssistant().catch(() => {});
  places.set(job.id, r.session);
  rememberInboxHandOff(item, target.kind);
  if (job.markDone) void setDone(item, true);
}

function open(job: HandOffJob<InboxItem>) {
  const to = places.get(job.id);
  if (!to) return;
  places.delete(job.id);
  navigate(job.target.kind === "agent"
    ? { name: "session", mid: to.machine_id, sid: to.session_id }
    : conversationPage(to.session_id, to.machine_id, job.item.manager, undefined, job.target.kind === "conversation"));
}

/** The Inbox's hand-offs, as the toasts show them. */
export const handOffs = new HandOffQueue<InboxItem>({ deliver, open, describe: errorText });
handOffs.subscribe(() => {
  const snapshot = handOffs.snapshot();
  const alive = new Set(snapshot.map((job) => job.id));
  for (const entries of [attempts, outboxIds, places, reread, legacy, mainInFlight]) {
    for (const id of entries.keys()) if (!alive.has(id)) entries.delete(id);
  }
  for (const job of snapshot) {
    if (job.phase === "sent") settleJobImages(job.id, false);
  }
  for (const id of [...imageSettlers.keys()]) {
    if (!alive.has(id)) settleJobImages(id, false);
  }
});
// Undo of a typed ask: its images and words go back into that item's field before drop revokes blob URLs
handOffs.restore = (key, text, id) => {
  settleJobImages(id, true);
  if (!typedAsk(key).trim()) setTypedAsk(key, text);
};

/** The name of where a hand-off goes, for the bar and the toasts. */
export function targetName(target: HandOffTarget): string {
  if (target.kind === "main") return t("inbox-quick.target_main");
  if (target.kind === "new") return t("inbox-quick.target_new");
  return target.title || t(target.kind === "conversation" ? "inbox-quick.untitled_conversation" : "inbox-quick.agent");
}

/** Holds `ask` for the Undo window, then hands `item` to `target`. A chip's ask names its preset, so it goes in the
 *  manager's words; a typed one is put back into the field by Undo. */
export function queueHandOff(
  item: InboxItem,
  target: HandOffTarget,
  ask: { preset: HandOffPreset } | { text: string; images?: OutboxImage[] },
  options?: { sendNow?: boolean; markDone?: boolean; page?: InboxItem; settleImages?: (restore: boolean) => void },
): number {
  const pending = handOffs.pending(itemKey(item));
  if (pending?.phase === "sending") {
    options?.settleImages?.(true);
    return pending.id;
  }
  const typed = "text" in ask;
  const images = typed && ask.images?.length ? ask.images : undefined;
  const label = typed
    ? (ask.text.trim() || (images ? t(images.length === 1 ? "inbox-quick.images_label_one" : "inbox-quick.images_label_other", { count: images.length }) : ""))
    : ask.preset.title;
  const id = handOffs.queue({
    key: itemKey(item),
    item,
    page: options?.page,
    target,
    label,
    ask: typed ? ask.text : ask.preset.ask,
    preset: typed ? undefined : ask.preset.id,
    typed,
    images,
    markDone: options?.markDone,
  }, options?.sendNow);
  if (options?.settleImages) {
    const cur = handOffs.snapshot().find((j) => j.id === id);
    if (cur && cur.phase !== "sent") imageSettlers.set(id, options.settleImages);
    else options.settleImages(false);
  }
  return id;
}

/** A row's one tap (Look into it in the list): where this item's source went last time, else the main chat. */
export async function queueRowHandOff(item: InboxItem, preset: HandOffPreset): Promise<void> {
  const stored = recallInboxHandOff(item);
  const path = storedAgentPath(stored);
  if (path) {
    const slash = path.indexOf("/");
    const agent = await validateAgent(item, { machine_id: path.slice(0, slash), session_id: path.slice(slash + 1) });
    queueHandOff(item, { ...agent, kind: "agent" }, { preset });
    return;
  }
  const conversations = storedConversationPath(stored) ? (await readHandoffConversations(item)).choices : [];
  const start = startTarget(stored, [], conversations);
  if (stored !== null && (!start.resolved || start.resolved.gone)) throw new Error(t("inbox-quick.conversation_unavailable"));
  queueHandOff(item, start.target, { preset });
}

/** New Agent… (#5933): New agent with the item as the card over the first message and `ask` as the message; nothing is
 *  sent before its Start. Once the Agent is going, this source remembers it and the item records it. */
export async function handOffToNewAgent(item: InboxItem, ask: string, onStarted?: (target: HandOffTarget) => void, images?: DraftImage[]): Promise<void> {
  const full = await api<InboxItem>(itemPath(item.id), { headers: itemRequest(item) });
  openNewAgent({
    forwards: [handOffContext({ ...item, ...full })],
    prompt: ask,
    ...(images?.length ? { images } : {}),
    onStarted: (s) => {
      const title = s.title?.trim() || baseName(s.cwd);
      const target: HandOffTarget = { kind: "agent", machine_id: s.machine_id, session_id: s.session_id, title, machine: machineWithHub(s.machine_id, getState().machines) };
      rememberInboxHandOff(item, storedHandOffTarget(target));
      void recordHandOff(item, s, "agent", title);
      onStarted?.(target);
    },
  });
}
