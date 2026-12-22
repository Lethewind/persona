// Compact in-transcript launch receipt for a task running a collaboration-role pipeline (Labs: collaboration_roles).
// Lazy-loaded by HandoffCard only when collaboration_roles is on and the to-do carries a role_pipeline summary.
// Exports the micro-segment bar and plain-language stage-kind label shared with MainPipelineDock.
import { t } from "../../i18n";
import { parseRolePipelineStageKind, type RolePipelineStageKind, type RolePipelineSummary } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";
import { cx, EASE } from "../../ui/atoms";
import { MOVE_MS, reducedMotion } from "../../ui/motion";
import { useStoppedStage, type StoppedStage } from "./role-pipeline-status";

type KindKey =
  | "role-pipeline.kind_investigate"
  | "role-pipeline.kind_design"
  | "role-pipeline.kind_implement"
  | "role-pipeline.kind_verify"
  | "role-pipeline.kind_review"
  | "role-pipeline.kind_custom";

const KIND_KEYS: Record<RolePipelineStageKind, KindKey> = {
  investigate: "role-pipeline.kind_investigate",
  design: "role-pipeline.kind_design",
  implement: "role-pipeline.kind_implement",
  verify: "role-pipeline.kind_verify",
  review: "role-pipeline.kind_review",
  custom: "role-pipeline.kind_custom",
};

/** Plain-language stage label (no raw @handle) for everyday-facing surfaces (super rules 0 and 4). */
export function stageKindLabel(rawKind: string): string {
  const parsed = parseRolePipelineStageKind(rawKind);
  if (typeof parsed === "string") return t(KIND_KEYS[parsed]);
  return t("role-pipeline.kind_custom");
}

function segmentClass(
  done: boolean,
  current: boolean,
  sentBack: boolean,
  rework: boolean,
  needsUser: boolean,
  completed: boolean,
  stopped?: StoppedStage,
): string {
  if (completed) return "bg-green";
  if (current && stopped) return stopped.red ? "bg-red" : "bg-orange";
  if (rework && sentBack) return "bg-orange";
  if (current) {
    if (needsUser || rework) return "bg-orange";
    return "bg-accent";
  }
  if (done) return "bg-green";
  return "bg-line";
}

/** Glanceable micro-segment progress bar: one compact rounded pill per pipeline stage (zero idle animation). */
export function MicroStageBar({
  summary,
  stopped,
  ignite = false,
  className,
}: {
  summary: RolePipelineSummary;
  stopped?: StoppedStage;
  /** One-shot left-to-right settle on initial launch; ignored when prefers-reduced-motion is set. */
  ignite?: boolean;
  className?: string;
}) {
  const stages = summary.stages.slice(0, 6);
  const completed = summary.state === "completed";
  const rework = summary.state === "rework";
  const needsUser = summary.state === "needs_user";
  const shouldIgnite = ignite && !reducedMotion();
  return (
    <span
      aria-hidden
      data-pipeline-micro-bar={summary.state}
      className={cx("inline-flex shrink-0 items-center gap-[2.5px]", className)}
    >
      {stages.map((stage, i) => {
        const isCurrent = !!stage.current || i === summary.current;
        const isDone = !!stage.done && !isCurrent && !(rework && stage.sent_back);
        return (
          <span
            key={`${stage.id}-${i}`}
            data-micro-seg={i}
            style={{
              transitionProperty: "background-color, opacity, transform",
              transitionDuration: `${MOVE_MS}ms`,
              transitionTimingFunction: EASE,
              ...(shouldIgnite ? { animation: `fade-in ${MOVE_MS}ms ${EASE} ${i * 35}ms both` } : {}),
            }}
            className={cx(
              "h-[3.5px] rounded-full",
              isCurrent && !completed ? "w-3.5" : "w-2.5",
              segmentClass(isDone, isCurrent, !!stage.sent_back, rework, needsUser, completed, stopped),
            )}
          />
        );
      })}
    </span>
  );
}

/** Calm 1-line inline receipt showing a task's role-pipeline route and current outcome inside HandoffCard. */
export default function PipelineLaunchReceipt({ todo }: { todo: Todo }) {
  const summary = todo.role_pipeline;
  const stopped = useStoppedStage(todo.id, todo.manager, summary?.state);
  if (!summary || !summary.stages.length) return null;

  const rework = summary.state === "rework";
  const needsUser = summary.state === "needs_user";
  const completed = summary.state === "completed";
  const pendingReview = summary.state === "pending_review";
  const cancelled = summary.state === "cancelled";
  const total = summary.total || summary.stages.length;
  const stepNum = Math.min(total, Math.max(1, summary.current + 1));

  const stateWord = stopped
    ? stopped.label
    : completed
      ? t("role-pipeline.state_completed")
      : cancelled
        ? t("role-pipeline.state_cancelled")
        : pendingReview
          ? t("role-pipeline.state_pending_review")
          : needsUser
            ? t("role-pipeline.state_needs_user")
            : rework
              ? t("role-pipeline.state_rework")
              : summary.state === "ready"
                ? t("role-pipeline.dock_queued", { current: stepNum, total })
                : t("role-pipeline.receipt_stage_ratio", { current: stepNum, total });

  const badgeTone = stopped
    ? stopped.red ? "text-red" : "text-orange"
    : rework || needsUser
      ? "text-orange"
      : completed || pendingReview
        ? "text-green"
        : "text-ink-3";

  const isFreshLaunch = summary.state === "ready" || (summary.state === "running" && summary.current === 0 && !summary.last_head && !summary.last_artifact);

  return (
    <span
      data-pipeline-launch-receipt={summary.state}
      data-pipeline-launch-stopped={stopped?.stop}
      className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-submeta text-ink-2"
    >
      <MicroStageBar summary={summary} stopped={stopped} ignite={isFreshLaunch} />
      <span className="flex min-w-0 items-center gap-1 truncate">
        {summary.stages.slice(0, 6).map((stage, i) => {
          const isCurrent = !!stage.current || i === summary.current;
          const isDone = completed || (!!stage.done && !isCurrent && !(rework && stage.sent_back));
          const isAlert = (isCurrent && !!stopped) || ((rework || needsUser) && !!stage.sent_back);
          return (
            <span key={`${stage.id}-${i}`} className="inline-flex min-w-0 items-center gap-1">
              <span
                className={cx(
                  "truncate",
                  isAlert ? (stopped?.red ? "font-medium text-red" : "font-medium text-orange")
                    : isCurrent && !completed ? "font-medium text-ink"
                      : isDone ? "text-ink-2"
                        : "text-ink-3",
                )}
              >
                {stageKindLabel(stage.kind)}
              </span>
              {i < summary.stages.slice(0, 6).length - 1 && (
                <span aria-hidden className="text-ink-3/70">→</span>
              )}
            </span>
          );
        })}
      </span>
      <span className={cx("shrink-0 font-medium tabular-nums", badgeTone)}>
        {stateWord}
      </span>
    </span>
  );
}
