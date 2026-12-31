// What an In progress row opens onto (#24551, replacing #18327's Overview / Details switch): its subtasks or its Agent's
// checklist as steps, the Agent's own words the folded row leaves out (the original), and the link to the task.
// ProgressTaskRow (TaskRows.tsx) draws it under an opened row, in the trays' lazy chunk.
import { useId, useState } from "react";
import { t } from "../../i18n";
import type { OverviewStep, RowSteps } from "../../lib/assistant-overview";
import { openTask } from "../../lib/handoff";
import { stateName } from "../../lib/state-labels";
import { Button, cx, Pill } from "../../ui/atoms";
import { DisclosureButton } from "../../ui/Disclosure";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { useClamped } from "../../ui/use-clamped";
import { PlanStepRows, StoppedMark } from "./PlanStepRows";

function StepRow({ step }: { step: OverviewStep }) {
  const done = step.state === "done";
  const stopped = step.state === "interrupted" || step.state === "failed";
  const statusId = useId();
  const detailId = `${statusId}-detail`;
  const status = step.state === "shelved" ? t("todos.section_shelved")
    : step.state === "open" ? t("todos.section_other") : stateName(step.state);
  return (
    <div data-overview-step={step.todoId} data-overview-step-state={step.state}>
      <button
        type="button"
        data-overview-step-task={step.todoId}
        aria-label={t("assistant-tasks.overview_open_task_label", { title: step.title })}
        aria-describedby={step.statusText ? `${statusId} ${detailId}` : statusId}
        onClick={() => openTask(step.todoId, step.manager)}
        className="flex min-h-11 w-full min-w-0 items-center gap-2 rounded-control py-1 text-left hover:bg-hover"
      >
        <span aria-hidden className="flex w-4 shrink-0 justify-center">
          {done ? <Icon name="check" size={13} className="text-green" />
            : stopped ? <StoppedMark />
            : <StatusMark state={step.state === "working" || step.state === "needs_you" ? step.state : "idle"} size="sm" label={false} />}
        </span>
        <span className="min-w-0 flex-1">
          <span className={cx("block truncate text-xs", done ? "text-ink-2 line-through" : step.state === "working" ? "font-medium text-ink" : "text-ink")} title={step.title}>
            {step.title}
          </span>
          {step.statusText && (
            <span id={detailId} data-overview-step-status className="block truncate text-submeta text-ink-2" title={step.statusText}>
              {step.statusText}
            </span>
          )}
        </span>
        <span id={statusId} className={cx("max-w-[40%] shrink-0 truncate text-right text-xs", stopped ? "text-red" : "text-ink-2")} title={status}>
          {step.state === "queued" ? <Pill data-overview-step-queued="">{status}</Pill> : status}
        </span>
      </button>
    </div>
  );
}

/** The Agent's own words the folded row leaves out (#24758, #25011): wrapped cleanly up to three lines, with the
 *  shared Show full text / Show less disclosure under it whenever the clamp still cuts them. */
function RowOriginal({ text }: { text: string }) {
  const [expanded, setExpanded] = useState(false);
  const textId = useId();
  const clamp = useClamped<HTMLSpanElement>(expanded, "y", text);
  return (
    <div className="flex min-w-0 flex-col py-1">
      <p data-row-original className="flex min-w-0 items-start gap-1.5 text-xs leading-snug">
        <span className="shrink-0 text-ink-3">{t("ui-disclosure.raw")}</span>
        <span
          id={textId}
          ref={clamp.ref}
          data-row-original-text={expanded ? "open" : ""}
          className={cx("min-w-0 flex-1 whitespace-pre-wrap select-text [overflow-wrap:anywhere] text-ink-2", !expanded && "line-clamp-3")}
          title={expanded ? undefined : text}
        >
          {text}
        </span>
      </p>
      {(clamp.cut || expanded) && (
        <DisclosureButton
          kind="full"
          open={expanded}
          onToggle={() => setExpanded((v) => !v)}
          controls={textId}
          data-row-original-toggle=""
          className="mt-1 -ml-3 self-start"
        />
      )}
    </div>
  );
}

/** The opened row's body, under its title's column: the steps, then the Agent's own words the folded row leaves out
 *  (Q4: until the hub sends a line in the owner's language, they are shown only here, marked as the original), then
 *  Open task as a quiet button. */
export function RowStepsBody({ todoId, steps, original, hasSession = false, subtaskCount, indentClass = "pl-10" }: { todoId: string; steps: RowSteps; original?: string; hasSession?: boolean; subtaskCount?: { done: number; total: number }; indentClass?: string }) {
  const planItems = steps.steps.length ? undefined : steps.planItems;
  // the checklist's own line for the step under way already says these words
  const shownOriginal = original && !planItems?.some((item) => item.status === "in_progress" && item.text === original) ? original : undefined;
  const heading = steps.steps.length > 0
    ? t("assistant-tasks.overview_steps_heading_subtasks", {
      done: subtaskCount?.done ?? steps.steps.filter((step) => step.state === "done").length,
      total: subtaskCount?.total ?? steps.steps.length,
    })
    : planItems?.length
      ? t("assistant-tasks.overview_steps_heading_plan", {
        done: planItems.filter((step) => step.status === "done").length,
        total: planItems.length,
      })
      : undefined;
  return (
    <div data-row-steps={todoId} data-row-steps-source={steps.steps.length ? "children" : planItems?.length ? "plan" : "none"} className={cx("flex min-w-0 flex-col gap-0.5 pb-2.5 pr-3 pt-0.5", indentClass)}>
      {heading && (
        <p data-row-steps-heading className="pb-0.5 text-submeta font-medium text-ink-3">
          {heading}
        </p>
      )}
      {steps.steps.map((step) => <StepRow key={step.todoId} step={step} />)}
      {planItems && <PlanStepRows steps={planItems} stopped={steps.stopped} />}
      {shownOriginal && <RowOriginal key={`${todoId}\0${shownOriginal}`} text={shownOriginal} />}
      <div className="-ml-3 flex flex-wrap items-center gap-1 pt-1">
        <Button tone="quiet" size="sm" className="touch-hit" data-row-open-task={todoId} onClick={() => openTask(todoId)}>
          {t(hasSession ? "assistant-tasks.open_conversation" : "assistant-tasks.open_task")}
          <Icon name="chevronRight" size={12} />
        </Button>
      </div>
    </div>
  );
}
