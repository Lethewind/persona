// The manager's inbox state key in the app's words (docs/assistant/inbox.md "Following up"). The key, its
// translations and the shared examples live in spec/fixtures/inbox/now.json; an older hub's missing key, or a newer
// hub's unknown one, leaves each existing state line on its own words.
import { formatDate, t } from "../i18n";
import { type InboxItem } from "./inbox";
import { connectorReference, docTypeName, isLark, sourceMailbox } from "./inbox-more";
import { hm } from "./routines";
import { stateName } from "./state-labels";

// State keys only: the catalogs also hold composition fragments (next, look_again…) and calendar words.
const NOW_KEYS = new Set([
  "confirm_reply", "confirm_agent", "confirm_handoff", "decide", "queued", "looking", "agent_working", "waiting", "follow_up_ask", "check_due", "failed",
  "needs_you", "fyi", "folded", "done_replied", "done_manager", "done_user", "done_read", "done_dismissed", "done_muted", "done_superseded", "done_aged_out",
]);

/** Who wrote what: the row's line under the summary (or its second line before triage); `preview` is the hub's
 * translation of a foreign mail's when it is shown. */
export function fromLine(it: InboxItem, preview?: string): string {
  if (it.source === "assistant") return it.preview; // the assistant's own row: the tag already says who, so no "Assistant:" prefix
  if (it.doc) return `${docTypeName(it.doc.type)} · ${it.preview}`; // the preview names who: "<name> mentioned you"
  if (it.moment) return t("lib-inbox.sender_line", { sender: it.sender ?? "", text: it.preview });
  if (it.connector) {
    // example-org/example-repo#12 · bob: please take a look (full-width colon)
    const who = [it.sender ?? "", it.preview].filter(Boolean).join(t("lib-inbox.sender_separator"));
    return [connectorReference(it) ?? "", who].filter(Boolean).join(" · ");
  }
  if (preview && it.sender) return t("lib-inbox.sender_line", { sender: it.sender, text: preview });
  // a Feishu direct chat's title already is the sender
  if (!it.sender || (isLark(it) && it.lark && !it.lark.is_group)) return it.preview;
  return t("lib-inbox.sender_line", { sender: it.sender, text: it.preview });
}

/** Where the item came from, then who said what. A direct chat names the sender once. */
export function rowMeta(it: InboxItem, translatedPreview?: string): string {
  const place = it.where || sourceMailbox(it);
  if (!place) return fromLine(it, translatedPreview);
  const preview = translatedPreview || it.preview;
  const latest = it.sender && preview ? t("lib-inbox.sender_line", { sender: it.sender, text: preview }) : it.sender || preview;
  return it.sender === place ? latest : [place, latest].filter(Boolean).join(" · ");
}

/** A follow-up moment in the local zone: "09:00" today, "tomorrow 09:00", then a date and the 24-hour clock. */
function followTime(iso: string, now = new Date()): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime()) || d.getFullYear() < 1970) return "";
  const day = (x: Date) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
  const days = Math.round((day(d) - day(now)) / 86_400_000);
  if (days === 0) return hm(d);
  if (days === 1) return `${t("lib-inbox-now.tomorrow")} ${hm(d)}`;
  const opts: Intl.DateTimeFormatOptions = { month: "short", day: "numeric" };
  if (d.getFullYear() !== now.getFullYear()) opts.year = "numeric";
  return `${formatDate(d, opts)} ${hm(d)}`;
}

/** Whitespace alone is an absent optional part; keep the manager's original words otherwise. */
function present(value?: string): string | undefined {
  return value?.trim() ? value : undefined;
}

export type FollowWaitTarget =
  | { kind: "task"; taskId: string; label: string; checkAt?: string; next?: string }
  | { kind: "external_entity"; ref: string; label: string; checkAt?: string; next?: string };

/**
 * Explicit waiting target on `item.follow` when the hub records a structured `task` or `external_entity`
 * subscription. Returns undefined for `counterparty`, omitted (older hub), unknown target kinds, or blank refs.
 */
export function followWaitTarget(item: InboxItem, now = new Date()): FollowWaitTarget | undefined {
  const follow = item.follow;
  if (!follow) return undefined;
  const next = present(follow.next);
  const checkAt = follow.check_at ? followTime(follow.check_at, now) || undefined : undefined;
  if (follow.target_kind === "task") {
    const taskId = follow.task_id?.trim();
    if (!taskId) return undefined;
    const linkedTitle = item.linked_tasks?.find((link) => link.id === taskId)?.title?.trim();
    const label = linkedTitle || follow.who?.trim() || taskId;
    return { kind: "task", taskId, label, checkAt, next };
  }
  if (follow.target_kind === "external_entity") {
    const ref = follow.external_ref?.trim();
    if (!ref) return undefined;
    const label = follow.who?.trim() || ref;
    return { kind: "external_entity", ref, label, checkAt, next };
  }
  return undefined;
}

/** Formats the next-step tail for an explicit waiting target, avoiding consecutive colons when check_at is absent. */
export function followWaitNextText(target: Pick<FollowWaitTarget, "checkAt" | "next">): string {
  if (!target.next) return "";
  return target.checkAt ? t("lib-inbox-now.next", { next: target.next }) : ` · ${target.next}`;
}

/** The item's current state in words, or undefined when this app does not know the manager's key. */
export function nowText(item: InboxItem): string | undefined {
  const key = item.now;
  if (!key || !NOW_KEYS.has(key)) return undefined;
  if (key === "confirm_reply" && item.suggestion?.target_stale) return t("inbox-inboxevent.draft_outdated");
  if (key === "needs_you") return stateName("needs_you");
  const follow = item.follow;
  const who = present(follow?.who);
  const next = present(follow?.next);
  if (key === "waiting") {
    const target = followWaitTarget(item);
    if (target) {
      const waiting = target.kind === "task"
        ? t("inbox-inboxevent.waiting_task", { target: target.label })
        : t("inbox-inboxevent.waiting_external", { target: target.label });
      const fallback = target.checkAt ? t("inbox-inboxevent.waiting_fallback_check", { time: target.checkAt }) : "";
      return `${waiting}${fallback}${followWaitNextText(target)}`;
    }
    const waiting = who ? t("lib-inbox-now.waiting", { who }) : t("lib-inbox-now.waiting_anyone");
    const time = follow?.check_at ? followTime(follow.check_at) : "";
    const again = time ? t("lib-inbox-now.look_again", { time }) : "";
    return `${waiting}${again}${next ? t("lib-inbox-now.next", { next }) : ""}`;
  }
  if (key === "check_due") {
    return `${t("lib-inbox-now.check_due")}${next ? t("lib-inbox-now.next", { next }) : ""}`;
  }
  if (key === "failed") {
    const reason = present(item.handling?.error);
    return reason ? t("lib-inbox-now.failed", { reason }) : t("lib-inbox-now.failed_plain");
  }
  return t(`lib-inbox-now.${key}`);
}
