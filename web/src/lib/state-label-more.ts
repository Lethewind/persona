// A waiting task's one-line summary (what it waits on and until when), for the task rows and their wait details:
// lib/state-labels.ts names the states for every page; this loads with the task pages that draw the summary.

import { formatDate, t } from "../i18n";
import { serverWaitReason, waitName } from "./state-labels";
import type { TodoWait, TodoWaitKind } from "./todo-wait-wire";

const waitSummaryTemplates: Record<TodoWaitKind, string> = {
  person_reply: "task-wait.summary_person_reply",
  merge_review: "task-wait.summary_merge_review",
  pr_merge: "task-wait.summary_pr_merge",
  external_event: "task-wait.summary_external_event",
  date: "task-wait.summary_date",
  todo_handoff: "task-wait.summary_todo_handoff",
  agent: "task-wait.summary_agent",
  usage_limit: "task-wait.summary_usage_limit",
  parked: "task-wait.summary_external_event",
};

const DATE_ONLY = /^(\d{4})-(\d{2})-(\d{2})$/;
const LOCAL_DATE_TIME = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})(?::(\d{2}))?$/;
const ISO_DATE_TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})$/;
const ALREADY_WAIT_TEXT = /^(?:\u7b49\u5f85|\u7b49\s|waiting\b|awaiting\b)|(?:\u5f85\u3061|\u5f85\u6a5f\u4e2d)$/i;

function formatWaitDateTarget(raw: string, now: number): string | undefined {
  const currentYear = new Date(now).getFullYear();
  const dateOnly = DATE_ONLY.exec(raw);
  if (dateOnly) {
    const year = Number(dateOnly[1]);
    const month = Number(dateOnly[2]);
    const day = Number(dateOnly[3]);
    const d = new Date(year, month - 1, day);
    if (d.getFullYear() !== year || d.getMonth() !== month - 1 || d.getDate() !== day) return undefined;
    return formatDate(d, year === currentYear ? { month: "short", day: "numeric" } : { year: "numeric", month: "short", day: "numeric" }) || undefined;
  }
  const localTime = LOCAL_DATE_TIME.exec(raw);
  if (localTime) {
    const year = Number(localTime[1]);
    const month = Number(localTime[2]);
    const day = Number(localTime[3]);
    const hour = Number(localTime[4]);
    const minute = Number(localTime[5]);
    const second = localTime[6] ? Number(localTime[6]) : 0;
    const d = new Date(year, month - 1, day, hour, minute, second);
    if (
      d.getFullYear() !== year || d.getMonth() !== month - 1 || d.getDate() !== day ||
      d.getHours() !== hour || d.getMinutes() !== minute || d.getSeconds() !== second
    ) return undefined;
    const opts: Intl.DateTimeFormatOptions = { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
    return formatDate(d, year === currentYear ? opts : { year: "numeric", ...opts }) || undefined;
  }
  if (ISO_DATE_TIME.test(raw)) {
    const ms = Date.parse(raw);
    if (!Number.isFinite(ms)) return undefined;
    const d = new Date(ms);
    const opts: Intl.DateTimeFormatOptions = { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
    return formatDate(d, d.getFullYear() === currentYear ? opts : { year: "numeric", ...opts }) || undefined;
  }
  return undefined;
}

export function waitSummary(wait: TodoWait, now = Date.now()): string {
  const kind = serverWaitReason(wait);
  const target = wait.waiting_on?.trim();
  const reason = wait.reason?.trim();
  if (kind === "date") {
    if (target) {
      const time = formatWaitDateTarget(target, now);
      return time ? t("task-wait.summary_date_time", { time }) : t("task-wait.summary_date", { target });
    }
    const scheduled = (wait.wake_at || wait.until)?.trim();
    const time = scheduled ? formatWaitDateTarget(scheduled, now) : undefined;
    if (time) return t("task-wait.summary_date_time", { time });
    return reason || waitName(kind);
  }
  if (target) {
    if ((kind === "external_event" || kind === "parked") && ALREADY_WAIT_TEXT.test(target)) return target;
    return t(waitSummaryTemplates[kind], { target });
  }
  return reason || (wait.watch ? t("task-wait.kind_watch") : waitName(kind));
}
