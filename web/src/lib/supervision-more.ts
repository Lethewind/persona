// The supervision lines and labels only a task's row, page and review list draw (lib/supervision.ts holds the types
// and the state the first screen reads): the review line and badge, the checklist and its count, the agent's latest
// report, the parked line. It loads with those lazy chunks rather than with every first screen.

import { formatDate, t } from "../i18n";
import { isLegacyCodexRouteNotice } from "./compatibility";
import { acceptanceStands, decisionDismissed, reviewState } from "./supervision";
import type { ChecklistEntry, ReviewTone, Supervision, TaskProgress } from "./supervision";
import type { Todo } from "./todos";

/** The independent review in a line for the task's page ("Nothing blocking · 2 findings"); undefined when there is
 *  none to show (none ran, or it was cancelled because the work went on). */
export function autoReviewLine(sup: Supervision | undefined): string | undefined {
  const a = sup?.auto_review;
  if (!a) return undefined;
  const findings = a.count ? t("assistant-tasks.auto_review_findings", { count: a.count }) : "";
  switch (a.state) {
    case "running":
      return t("assistant-tasks.auto_review_running");
    case "clean":
      return [t("assistant-tasks.auto_review_clean"), findings].filter(Boolean).join(" · ");
    case "blocking":
      return [t("assistant-tasks.auto_review_blocking", { count: a.blocking ?? 1 }), findings].filter(Boolean).join(" · ");
    case "failed":
      return t("assistant-tasks.auto_review_failed");
  }
  return undefined;
}

/** "Parked until Nov 14, 9:00 AM · The design team has to pick the icon set first": a parked task in a line, for its
 *  row among the tasks in progress and for its page; undefined for a task that is not parked. */
export function parkedLine(todo: (Pick<Todo, "done_at"> & { supervision?: Supervision }) | undefined): string | undefined {
  const p = todo?.supervision?.parked;
  if (!todo || !p || reviewState(todo) !== "parked") return undefined;
  const time = formatDate(p.until, { dateStyle: "medium", timeStyle: "short" });
  return time ? t("assistant-tasks.review_parked_until", { time, reason: p.reason }) : t("assistant-tasks.review_parked_reason", { reason: p.reason });
}

/** What the state is called and how it is coloured; undefined for a task that is not supervised. */
export function reviewBadge(todo: Pick<Todo, "done_at" | "decision_review"> & { supervision?: Supervision }): { label: string; tone: ReviewTone } | undefined {
  const sup = todo.supervision;
  if (!sup) return undefined;
  if (reviewState(todo) === "needs_user" && decisionDismissed(todo)) return { label: t("assistant-tasks.review_dismissed"), tone: "muted" };
  switch (reviewState(todo)) {
    case "pending_review":
      return { label: t("assistant-tasks.review_pending"), tone: "accent" };
    case "user_check":
      return { label: t("assistant-tasks.review_user_check"), tone: "orange" };
    case "rework":
      return { label: t("assistant-tasks.review_rework", { round: sup.round ?? 1 }), tone: "orange" };
    case "needs_user":
      return { label: t("assistant-tasks.review_needs_user"), tone: "orange" };
    case "parked":
      return { label: t("assistant-tasks.review_parked"), tone: "muted" };
    case "accepted":
      return { label: t("assistant-tasks.review_accepted"), tone: "green" };
    case "cancelled":
      return { label: t("assistant-tasks.review_cancelled"), tone: "muted" };
  }
  return { label: t("assistant-tasks.review_ongoing"), tone: "muted" };
}

/**
 * Current criterion progress, independent of the task's acceptance. Older hubs
 * omit criteria: retain their review-derived display, including unchecked entries
 * added after a standing acceptance (#3156).
 */
export function checklist(sup: Supervision | undefined): ChecklistEntry[] {
  if (!sup) return [];
  const criteria = sup.done_when ?? [];
  const current = criteria.length ? sup.criteria : undefined;
  const latest = new Map<string, ChecklistEntry>();
  for (const c of current ?? sup.reviews?.flatMap((r) => r.checks ?? []) ?? []) {
    latest.set(c.criterion, {
      criterion: c.criterion,
      mark: "state" in c && c.state !== "not_met" && c.artifacts?.some((a) => a.stale) ? "stale" : "state" in c ? (c.state === "met" ? "met" : c.state === "not_met" ? "missing" : "open") : c.met ? "met" : "missing",
      evidence: c.evidence || undefined,
      artifacts: c.artifacts,
      return_reason: "state" in c ? c.return_reason : undefined,
      ...("state" in c ? { at: c.at, by: c.by } : {}),
    });
  }
  const settled = !current && acceptanceStands({ supervision: sup });
  return [
    ...criteria.map((criterion): ChecklistEntry => latest.get(criterion) ?? { criterion, mark: settled ? "unchecked" : "open", evidence: undefined }),
    ...(current ? [] : [...latest.values()].filter((c) => !criteria.includes(c.criterion))),
  ];
}

/** "2/3": criteria met of all, for a card; "" without criteria. Criteria left unchecked by a standing acceptance
 *  are not counted (an accepted task reads "5/5", not "5/8"). */
export function checkCount(sup: Supervision | undefined): string {
  const list = checklist(sup).filter((c) => c.mark !== "unchecked");
  if (list.length === 0) return "";
  return `${list.filter((c) => c.mark === "met").length}/${list.length}`;
}

function isLegacyStartupProgress(p: TaskProgress | undefined): boolean {
  return p?.kind === "progress" && isLegacyCodexRouteNotice(p.text);
}

/** "Step 3/5 · …", "Asked Persona: …": the agent's latest report in a line for a card, in the hub's paraphrase when it
 *  has one (#3181), else in the agent's words; undefined when it has none. */
export function progressLine(sup: Supervision | undefined): string | undefined {
  const p = sup?.progress;
  if (!p || isLegacyStartupProgress(p)) return undefined;
  const text = p.line?.trim() || p.text;
  if (!text) return undefined;
  return reportLine(p.kind, text, p.step, p.steps);
}

/** The agent's latest report as it wrote it, for the task's details (Markdown); undefined when it has none. */
export function reportText(sup: Supervision | undefined, expanded = true): string | undefined {
  const p = sup?.progress;
  if (!p || isLegacyStartupProgress(p)) return undefined;
  return (expanded ? p.detail?.trim() : "") || p.text?.trim() || undefined;
}

/** A report (on a card, or a feed item of kind "report") in a line. */
export function reportLine(kind: string, text: string, step?: number, steps?: number): string {
  switch (kind) {
    case "question":
      return t("assistant-tasks.report_question", { text });
    case "blocked":
      return t("assistant-tasks.report_blocked", { text });
    case "done":
      return t("assistant-tasks.report_done", { text });
  }
  if (step && steps) return t("assistant-tasks.report_step_of", { step, steps, text });
  if (step) return t("assistant-tasks.report_step", { step, text });
  return text;
}

/** A review in the conversation's feed (kind "review"), in a line. */
export function reviewVerdictLabel(verdict: string, round?: number): string {
  switch (verdict) {
    case "accepted":
      return t("assistant-tasks.review_accepted");
    case "rework":
      return t("assistant-tasks.review_rework", { round: round ?? 1 });
    case "needs_user":
      return t("assistant-tasks.review_needs_user");
    case "parked":
      return t("assistant-tasks.review_parked");
    case "cancelled":
      return t("assistant-tasks.review_cancelled");
  }
  return t("assistant-tasks.review_line");
}
