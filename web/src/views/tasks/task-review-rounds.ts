import { formatDate, t } from "../../i18n";
import { briefExpect } from "../../lib/brief";
import { reviewVerdictLabel } from "../../lib/supervision-more";
import type { TaskDetailRound, TaskDetailRow, TaskRound } from "../../features/tasks";

export type ReviewRoundTone = "green" | "orange" | "muted";

export interface DerivedReviewRound {
  key: string;
  round: number;
  verdict?: string;
  verdictLabel?: string;
  verdictTone: ReviewRoundTone;
  estimateMinutes?: number;
  actualMinutes?: number;
  at?: string;
  note?: string;
}

function positiveMinutes(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) && value > 0 ? value : undefined;
}

function reviewVerdictTone(verdict: string | undefined): ReviewRoundTone {
  switch (verdict) {
    case "accepted":
    case "done":
    case "completed":
      return "green";
    case "rework":
    case "needs_user":
      return "orange";
    default:
      return "muted";
  }
}

/**
 * Localizes a review round's verdict or legacy status without duplicating the leading
 * "Round N" prefix or mislabeling unreviewed/unknown legacy states as "Review".
 */
function resolveReviewRoundVerdictLabel(verdict: string | undefined, round: number): string | undefined {
  switch (verdict) {
    case "rework":
      return t("tasks-core.round_verdict_rework");
    case "accepted":
    case "needs_user":
    case "parked":
    case "cancelled":
      return reviewVerdictLabel(verdict, round);
    case "in_progress":
    case "working":
      return t("tasks-core.phase_working");
    case "pending_review":
      return t("tasks-core.phase_pending_review");
    case "waiting":
      return t("tasks-core.phase_waiting");
    case "done":
    case "completed":
      return t("tasks-core.phase_done");
    default:
      return undefined;
  }
}

/** Active expected duration in minutes from the task brief (with supervision fallback); 0 when none is set. */
export function taskExpectedMinutes(task: Pick<TaskDetailRow, "brief" | "supervision">): number {
  const fromBrief = task.brief ? briefExpect(task.brief) : 0;
  if (fromBrief > 0) return fromBrief;
  return positiveMinutes(task.supervision?.expect_minutes) ?? 0;
}

/**
 * Narrow compatibility guard that accepts legacy `TaskRound` fixtures while rejecting wire
 * conversation timeline groups (`TodoRound`, which carry `entries: TodoTimelineEntry[]`).
 */
export function isLegacyTaskRound(value: TaskDetailRound | null | undefined): value is TaskRound {
  if (!value || typeof value !== "object") return false;
  if ("entries" in value && Array.isArray(value.entries)) return false;
  const candidate = value as Record<string, unknown>;
  const hasRoundNumber = typeof candidate.round === "number" && Number.isFinite(candidate.round);
  const hasDuration = Boolean(positiveMinutes(candidate.estimate_minutes) || positiveMinutes(candidate.actual_minutes));
  const hasVerdict = typeof candidate.verdict === "string" && candidate.verdict.trim().length > 0;
  const hasText =
    (typeof candidate.summary === "string" && candidate.summary.trim().length > 0) ||
    (typeof candidate.note === "string" && candidate.note.trim().length > 0);
  return hasRoundNumber || hasDuration || hasVerdict || hasText;
}

function parseMillis(value: string | undefined): number | undefined {
  if (!value) return undefined;
  const ms = Date.parse(value);
  return Number.isFinite(ms) ? ms : undefined;
}

/**
 * Matches brief completion events (ordered oldest-first) to supervision reviews using each review's
 * time window `(prevReviewAt, reviewAt]`, preventing a later round's completion duration from being
 * misattributed to an earlier rework round when only some rounds recorded completions.
 */
function matchReviewCompletionMinutes(
  reviews: readonly { at?: string }[],
  log: readonly { at?: string; kind: string; actual_minutes?: number }[] | undefined,
  latestActualMinutes: number | undefined,
): (number | undefined)[] {
  const completions = (log ?? [])
    .filter((event) => event.kind === "completion")
    .map((event) => ({ at: parseMillis(event.at), minutes: positiveMinutes(event.actual_minutes) }))
    .filter((event): event is { at: number | undefined; minutes: number } => event.minutes !== undefined);

  if (completions.length === 0) {
    return reviews.map((_, idx) => (idx === reviews.length - 1 ? latestActualMinutes : undefined));
  }

  const used = new Set<number>();
  return reviews.map((review, idx) => {
    const curAt = parseMillis(review.at);
    const prevAt = idx > 0 ? parseMillis(reviews[idx - 1]?.at) : undefined;
    const isLast = idx === reviews.length - 1;
    if (curAt !== undefined) {
      const matchIdx = completions.findIndex((c, cIdx) => {
        if (used.has(cIdx) || c.at === undefined) return false;
        if (prevAt !== undefined && c.at <= prevAt) return false;
        return c.at <= curAt || isLast;
      });
      if (matchIdx >= 0) {
        used.add(matchIdx);
        return completions[matchIdx].minutes;
      }
      return undefined;
    }
    if (completions.length === reviews.length && !used.has(idx)) {
      used.add(idx);
      return completions[idx].minutes;
    }
    return isLast && !used.has(completions.length - 1) ? completions[completions.length - 1].minutes : undefined;
  });
}

/**
 * Derives supervision estimate & review rounds for the Task Detail Overview.
 * Prefers authoritative `task.supervision.reviews` (enriched with `task.brief` completion durations),
 * and falls back only to legacy `TaskRound` items—never treating conversation `TodoRound[]` groups as reviews.
 */
export function deriveTaskReviewRounds(
  task: Pick<TaskDetailRow, "brief" | "supervision">,
  rawRounds?: readonly TaskDetailRound[],
): DerivedReviewRound[] {
  const reviews = task.supervision?.reviews ?? [];
  if (reviews.length > 0) {
    const matchedMinutes = matchReviewCompletionMinutes(
      reviews,
      task.brief?.log,
      positiveMinutes(task.brief?.actual_minutes),
    );

    return reviews.map((review, idx) => {
      const round = typeof review.round === "number" && Number.isFinite(review.round) && review.round > 0 ? review.round : idx + 1;
      const actualMinutes = matchedMinutes[idx];
      const note = review.reason?.trim() || review.note?.trim() || undefined;
      const at = review.at?.trim() || undefined;
      return {
        key: `review-${idx}-${round}-${at ?? ""}`,
        round,
        verdict: review.verdict,
        verdictLabel: resolveReviewRoundVerdictLabel(review.verdict, round),
        verdictTone: reviewVerdictTone(review.verdict),
        actualMinutes,
        at,
        note,
      };
    });
  }

  const legacyRounds = (rawRounds ?? []).filter(isLegacyTaskRound);
  return legacyRounds.map((item, idx) => {
    const round = typeof item.round === "number" && Number.isFinite(item.round) && item.round > 0 ? item.round : idx + 1;
    const rawVerdict = item.verdict?.trim() || item.status?.trim() || "";
    const at = (item.at || item.ended_at || item.started_at)?.trim() || undefined;
    const note = item.summary?.trim() || item.note?.trim() || undefined;
    return {
      key: `legacy-${idx}-${round}-${at ?? ""}`,
      round,
      verdict: rawVerdict || undefined,
      verdictLabel: resolveReviewRoundVerdictLabel(rawVerdict || undefined, round),
      verdictTone: reviewVerdictTone(rawVerdict),
      estimateMinutes: positiveMinutes(item.estimate_minutes),
      actualMinutes: positiveMinutes(item.actual_minutes),
      at,
      note,
    };
  });
}

/** Formats duration + date metadata with non-empty dot joining so no orphan leading separator ever renders. */
export function formatReviewRoundMeta(round: DerivedReviewRound): string {
  const duration = round.actualMinutes
    ? t("assistant-tasks.time_minutes", { count: round.actualMinutes })
    : round.estimateMinutes
      ? t("tasks-core.brief_expect_minutes", { minutes: round.estimateMinutes })
      : "";
  const date = round.at ? formatDate(round.at) : "";
  return [duration, date].filter(Boolean).join(" · ");
}
