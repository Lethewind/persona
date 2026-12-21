// Lazy Inbox-page write operations (folders, mutes, policies, bulk done/dismiss, replies, doc statuses).
// Keeping these out of lib/inbox.ts prevents shipping Inbox-only mutation code in the first screen.
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, ApiError, enc, errorText } from "./api";
import { statusOf } from "./inbox-suggestion";
import { itemHeaders, stampedHeaders } from "./manager-choice";
import {
  bulkMessage,
  droppedChanges,
  inboxLookupKey,
  itemKey,
  setAllDone,
  unsentReplies,
  type DocChange,
  type DocRow,
  type DocStatus,
  type DoneMark,
  type InboxItem,
  type InboxMuteOption,
  type InboxPolicy,
  type PolicyAutoAgent,
  type PolicyTier,
  type PolicyTwin,
} from "./inbox";
import {
  getInbox,
  inboxWriteBridge,
  itemPath,
  itemRequest,
  movingKey,
  muteCovers,
  replaceItem,
} from "./inbox-more";
export { bulkMessage, setAllDone };

/** "Move to folder…": files the item under `folder` by hand ("" in no folder), or hands it back to the model (null).
 *  Shown at once; a failure puts it back. Resolves to whether the hub took it. */
export async function moveToFolder(item: InboxItem, folder: string | null): Promise<boolean> {
  const before = inboxWriteBridge.storedItem(item);
  if (!before) return false;
  inboxWriteBridge.patchItem(before, (it) => ({ ...it, folder: folder || undefined, folder_by: folder === null ? undefined : "user" }));
  try {
    const r = await api<InboxItem>(`${itemPath(item.id)}/folder`, { method: "PUT", json: { folder }, headers: itemRequest(before) });
    if (r?.id === item.id) replaceItem(inboxWriteBridge.keepStamp(r, before));
    return true;
  } catch (e) {
    inboxWriteBridge.patchItem(before, (it) => ({ ...it, folder: before.folder, folder_by: before.folder_by }));
    toast(t("lib-inbox.folder_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/**
 * Mute this repository / chat / sender (iOS InboxStore.mute): the item and the open ones of its source the mute covers go to "Done"
 * at once ("Muted: <name>"), the hub keeps the mute and files them too; a failure puts them back.
 */
export async function muteItem(item: InboxItem, o: InboxMuteOption): Promise<void> {
  const state = getInbox();
  const before = new Map([...state.history, ...state.items].map((it) => [inboxLookupKey(it), it]));
  for (const [key, it] of before) if (!muteCovers(item.source, o, it, item)) before.delete(key);
  const mark: DoneMark = { done_at: new Date().toISOString(), done_by: "read", reason: t("lib-inbox.muted_reason", { name: o.name }) };
  for (const key of before.keys()) inboxWriteBridge.putMark(key, mark);
  inboxWriteBridge.patchItems((it) => before.has(inboxLookupKey(it)) ? { ...it, ...mark } : it);
  try {
    await api("/inbox/mutes", { method: "POST", json: { item_id: item.id, tag: o.tag }, headers: itemRequest(item) });
    before.forEach((_, key) => inboxWriteBridge.settleMark(key, mark, true));
    toast(t("lib-inbox.muted", { name: o.name }), "ok");
  } catch (e) {
    before.forEach((_, key) => inboxWriteBridge.settleMark(key, mark, false));
    inboxWriteBridge.undoMarks(before, true);
    toast(t("lib-inbox.mute_failed", { error: errorText(e) }), "error");
  }
}

function policyReaches(source: string, o: InboxMuteOption, it: InboxItem, manager: { manager?: string }): boolean {
  return muteCovers(source, o, it, manager) && Boolean(it.tier) && statusOf(it) !== "working";
}

/**
 * Set the policy of what an item has under an option's tag (POST /api/v1/inbox/policies), or change it (PATCH, with
 * `id`): the open items it covers take its tier at once ("Your rule: <name>"); the hub does the same and the next
 * push confirms it; a failure puts them back. Setting none of tier/twin/auto_agent removes the policy. Resolves to the
 * policy, or null when the hub refused. `stamped`: name `manager` even when it is the default (a rule a list read from each manager).
 */
export async function saveInboxPolicy(
  target: { item?: InboxItem; option: InboxMuteOption; source: string; id?: string; manager?: string; stamped?: boolean },
  tier: PolicyTier,
  twin: PolicyTwin,
  autoAgent: PolicyAutoAgent = "",
): Promise<InboxPolicy | null> {
  const { option: o, source } = target;
  const owner = { manager: target.manager ?? target.item?.manager };
  const before = new Map(tier ? getInbox().items.filter((it) => policyReaches(source, o, it, owner)).map((it) => [itemKey(it), it]) : []);
  const reason = t("lib-inbox.policy_reason", { name: o.name });
  const statusFor = (it: InboxItem) => (it.status && it.status !== "working" ? tier || it.status : it.status);
  inboxWriteBridge.set({ items: getInbox().items.map((it) => (before.has(itemKey(it)) && it.tier !== tier ? { ...it, tier, status: statusFor(it), reason, urgent: tier === "action" ? it.urgent : false } : it)) });
  const headers = target.stamped ? stampedHeaders(owner.manager) : itemHeaders(owner.manager);
  try {
    const r = target.id
      ? await api<{ policy: InboxPolicy }>(`/inbox/policies/${enc(target.id)}`, { method: "PATCH", json: { tier, twin, auto_agent: autoAgent }, headers })
      : await api<{ policy: InboxPolicy }>("/inbox/policies", { method: "POST", json: { item_id: target.item?.id, tag: o.tag, tier, twin, auto_agent: autoAgent }, headers });
    toast(tier || twin || autoAgent ? t("lib-inbox.policy_saved", { name: o.name }) : t("lib-inbox.policy_removed", { name: o.name }), "ok");
    return r.policy && owner.manager ? { ...r.policy, manager: owner.manager } : r.policy;
  } catch (e) {
    inboxWriteBridge.set({ items: getInbox().items.map((it) => before.get(itemKey(it)) ?? it) });
    toast(t("lib-inbox.policy_failed", { error: errorText(e) }), "error");
    return null;
  }
}

/** "Send": the hub replies in the chat / by mail / in the document and files the item as done. */
export async function sendReply(item: InboxItem, text: string, changes: DocChange[] = [], expectedSender?: "bot" | "user", selectedSender?: string, onError?: (code?: string) => void): Promise<boolean> {
  const key = itemKey(item);
  if (getInbox().sending.includes(key)) return false;
  const before = inboxWriteBridge.storedItem(item);
  const markKey = inboxLookupKey(item);
  inboxWriteBridge.set({ sending: [...getInbox().sending, key] });
  const mark: DoneMark = { done_at: new Date().toISOString(), done_by: "replied" };
  inboxWriteBridge.putMark(markKey, mark);
  inboxWriteBridge.patchItem(item, (it) => ({ ...it, ...mark }));
  const dropped = droppedChanges.get(key);
  unsentReplies.delete(key);
  droppedChanges.delete(key);
  try {
    const r = await api<InboxItem>(`${itemPath(item.id)}/reply`, {
      method: "POST",
      json: {
        text,
        changes: changes.length ? changes : undefined,
        ...(selectedSender ? { selected_sender: selectedSender } : expectedSender ? { expected_sender_identity: expectedSender } : {}),
      },
      headers: itemRequest(item),
    });
    const hub = r?.id === item.id ? inboxWriteBridge.keepStamp(r, item) : undefined;
    inboxWriteBridge.settleMark(markKey, mark, true, hub);
    if (hub) replaceItem(inboxWriteBridge.withPending([hub])[0]);
    toast(t("lib-inbox.sent_done"), "ok");
    return true;
  } catch (e) {
    inboxWriteBridge.settleMark(markKey, mark, false);
    inboxWriteBridge.undoMarks(new Map([[markKey, before ?? item]]));
    if (text) unsentReplies.set(key, text);
    if (dropped) droppedChanges.set(key, dropped);
    onError?.(e instanceof ApiError && typeof e.body?.code === "string" ? e.body.code : undefined);
    toast(t("lib-inbox.reply_failed", { error: errorText(e) }), "error");
    return false;
  } finally {
    inboxWriteBridge.set({ sending: getInbox().sending.filter((x) => x !== key) });
  }
}

/** Moves a row's status in its document: shown at once, written by the hub, the item replaced by the hub's fresh
 * read; a failure puts the old value back. */
export async function setDocStatus(item: InboxItem, row: DocRow, status: DocStatus, value: string): Promise<void> {
  const key = movingKey(item, row, status);
  if (value === status.value || getInbox().moving.includes(key)) return;
  const previous = inboxWriteBridge.storedItem(item)?.doc?.rows?.find((r) => r.ref === row.ref)?.status?.find((s) => s.field === status.field)?.value;
  const patchStatus = (next: string, expected?: string) => inboxWriteBridge.patchItem(item, (it) => ({
    ...it,
    doc: it.doc && {
      ...it.doc,
      rows: it.doc.rows?.map((r) => r.ref !== row.ref ? r : {
        ...r,
        status: r.status?.map((s) => s.field === status.field && (expected === undefined || s.value === expected) ? { ...s, value: next } : s),
      }),
    },
  }));
  inboxWriteBridge.set({ moving: [...getInbox().moving, key] });
  patchStatus(value);
  try {
    const fresh = await api<InboxItem>(`${itemPath(item.id)}/doc/status`, { method: "POST", json: { ref: row.ref, field: status.field, value }, headers: itemRequest(item) });
    if (fresh?.id === item.id) replaceItem(fresh, item.manager);
    toast(t("lib-inbox.status_changed", { name: status.name, value }), "ok");
  } catch (e) {
    if (previous !== undefined) patchStatus(previous, value);
    toast(t("lib-inbox.status_failed", { error: errorText(e) }), "error");
  } finally {
    inboxWriteBridge.set({ moving: getInbox().moving.filter((x) => x !== key) });
  }
}
