import { TaskGoal } from "./TaskGoal";
import TaskDeliverables from "./TaskDeliverables";
import { lazy, Suspense, useId, useState } from "react";
import { formatDate, t } from "../../i18n";
import { resultExtras } from "../../lib/brief";
import { useCachedDirectionNames } from "../../lib/direction-names";
import { evidenceAuthorLabel, type EvidenceAuthorContext } from "../../lib/evidence-author";
import { defaultManager, sameManager, useShownManager } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { latestReview, type CheckMark, type ChecklistEntry, type Supervision } from "../../lib/supervision";
import { autoReviewLine, checkCount, checklist } from "../../lib/supervision-more";
import { openMergePRs, triage } from "../../lib/todo-triage";
import type { Todo, SessionLookup } from "../../lib/todos";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { AcceptanceEvidence } from "./AcceptanceEvidence";
import { acceptanceRecheckText } from "./acceptance-recheck";
import { ReviewBadge } from "./Supervision";
import { TaskWaitInfo } from "./TaskWaitInfo";

const BriefResultExtras = lazy(() => import("./TaskBrief").then((m) => ({ default: m.BriefResultExtras })));

const MARK: Record<CheckMark, { icon: "check" | "x" | "clock" | "minus"; className: string; label: () => string }> = {
  stale: { icon: "clock", className: "text-orange", label: () => t("criterion-review.acceptance_stale") },
  met: { icon: "check", className: "text-green", label: () => t("assistant-tasks.review_met") },
  missing: { icon: "x", className: "text-red", label: () => t("assistant-tasks.review_missing") },
  open: { icon: "clock", className: "text-ink-3", label: () => t("assistant-tasks.review_open") },
  // added after the acceptance, which still stands (#3156): nothing waits on it
  unchecked: { icon: "minus", className: "text-ink-3", label: () => t("assistant-tasks.review_unchecked") },
};

/** The task's criteria, each as its latest report or review found it, and what the supervisor said last. */
export function ReviewChecklist({
  todo,
  lookup,
  compact = false,
  hideWaitInfo = false,
  verificationDetails = false,
  wrapHeader = false,
}: {
  todo: Todo;
  lookup?: SessionLookup;
  compact?: boolean;
  hideWaitInfo?: boolean;
  verificationDetails?: boolean;
  wrapHeader?: boolean;
}) {
  const cachedDirectionNames = useCachedDirectionNames();
  const assistant = useStore((s) => s.assistant);
  const shown = useShownManager();
  const detailsId = useId();
  const sup = todo.supervision;
  if (!sup) return null;
  const list = checklist(sup);
  const review = latestReview(sup);
  const parked = !hideWaitInfo && todo.wait == null && triage(todo, lookup, Date.now()).section === "parked";
  // What this list cannot say of finished work (#3822): the criteria a scope change dropped, and what was done beyond the brief.
  const extras = todo.done_at ? resultExtras(todo) : undefined;
  const hasReviewNote = Boolean(review?.note && review.note !== todo.ask?.summary);
  const hasAutoReview = Boolean(autoReviewLine(sup));
  const recheck = sup.acceptance_recheck;
  if (todo.goal_review) return verificationDetails ? null : <section data-testid="review-goal" className="mt-3 text-meta"><TaskGoal todo={todo} /><TaskDeliverables todo={todo} /></section>;
  if (compact && list.length === 0 && !extras && !parked && !hasReviewNote && !hasAutoReview && !recheck) {
    return (
      <section
        data-testid="review-checklist"
        data-compact-empty="true"
        className="mt-3 flex flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-3"
      >
        <span className="font-medium text-ink-2">{t("assistant-tasks.review_title")}</span>
        <span aria-hidden>·</span>
        <span>{t("assistant-tasks.review_none")}</span>
        <ReviewBadge todo={todo} />
        {sup.expect_minutes ? (
          <span className="ml-auto text-submeta text-ink-3">
            {t("assistant-tasks.review_expect", { minutes: sup.expect_minutes })}
          </span>
        ) : null}
      </section>
    );
  }
  const assistantMatchesTodo = Boolean(assistant && sameManager(assistant.manager ?? shown, todo.manager));
  const authorCtx: EvidenceAuthorContext = {
    manager: todo.manager,
    directionNames: sameManager(todo.manager, defaultManager()) ? cachedDirectionNames : undefined,
    conversations: assistantMatchesTodo ? assistant?.conversations : undefined,
    mainConversationId: assistantMatchesTodo ? assistant?.main : undefined,
    lookup,
  };
  const criterionRows = list.map((c) => <CriterionRow key={`${todo.manager ?? ""}/${todo.id}/${c.criterion}`} todo={todo} entry={c} authorCtx={authorCtx} verificationDetails={verificationDetails} />);
  if (verificationDetails) return list.length > 0 && (
    <DisclosureSection data-verify-drawer-checks bodyId={detailsId} lazy chevron="end"
      className="min-w-0 rounded-control border border-line text-meta"
      headerClassName="touch-hit flex min-h-11 w-full items-center gap-2 rounded-control px-3 py-2 hover:bg-hover"
      bodyClassName="px-3"
      header={<>
        <span className="min-w-0 flex-1 font-medium">{t("assistant-tasks.verify_view_checks", { count: list.length })}</span>
        <span className="text-ink-3">{t("todos.acceptance_progress", { count: checkCount(sup) || "0" })}</span>
      </>}>
      <ul className="divide-y divide-line border-t border-line">{criterionRows}</ul>
    </DisclosureSection>
  );
  return (
    <section data-testid="review-checklist" className="mt-4 rounded-control bg-surface p-3 shadow-hairline">
      <div className={cx("flex items-center gap-2", wrapHeader && "flex-wrap gap-y-1")}>
        <span className={cx("text-[12.5px] font-semibold text-ink-2", wrapHeader && "whitespace-nowrap")}>{t("assistant-tasks.review_title")}</span>
        <ReviewBadge todo={todo} />
        {!wrapHeader && <span className="flex-1" />}
        {sup.expect_minutes ? (
          <span className={cx("text-[12px] text-ink-3", wrapHeader && "ml-auto whitespace-nowrap")}>
            {t("assistant-tasks.review_expect", { minutes: sup.expect_minutes })}
          </span>
        ) : null}
      </div>
      {recheck && (
        <div role="status" data-acceptance-recheck className="mt-2 rounded-control border border-line bg-field p-2.5 text-meta leading-relaxed">
          <div className="font-medium text-ink">{acceptanceRecheckText(sup)}</div>
          <div className="mt-1 text-label text-ink-2">{t(recheck.queued ? "assistant-brief.recheck_queued" : "assistant-brief.recheck_retrying")}</div>
        </div>
      )}
      {list.length === 0 ? (
        <p className="mt-2 text-[12.5px] text-ink-3">{t("assistant-tasks.review_none")}</p>
      ) : (
        <ul className="mt-2 divide-y divide-line">
          {criterionRows}
        </ul>
      )}
      {extras && (
        <Suspense fallback={null}>
          <BriefResultExtras dropped={extras.dropped} alsoDone={extras.alsoDone} />
        </Suspense>
      )}
      {parked && <div data-testid="review-parked" className="mt-2 select-text"><TaskWaitInfo todo={todo} merges={openMergePRs(todo, Date.now())} expanded /></div>}
      {review?.note && review.note !== todo.ask?.summary && <p className="mt-2 text-[12.5px] leading-[1.6] text-ink-2 select-text">{t("assistant-tasks.review_note", { note: review.note })}</p>}
      <AutoReviewResult sup={sup} />
    </section>
  );
}

/** Only an owner's current pass folds by default; unresolved or expired proof stays visible. */
function CriterionRow({ todo, entry: c, authorCtx, verificationDetails = false }: { todo: Todo; entry: ChecklistEntry; authorCtx: EvidenceAuthorContext; verificationDetails?: boolean }) {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const passed = c.mark === "met" && c.by?.trim() === "user";
  const open = !passed || expanded;
  const m = MARK[c.mark];
  const author = evidenceAuthorLabel(c.by, authorCtx);
  const role = c.by?.trim().startsWith("agent:") ? t("criterion-review.acceptance_agent") : c.by?.trim().startsWith("supervisor:") ? t("criterion-review.acceptance_supervisor") : undefined;
  return (
    <li className={cx("py-3 text-meta first:pt-2 last:pb-1", verificationDetails && "col-span-full")}>
      <div className="flex items-baseline gap-2">
        <span aria-label={m.label()} className={cx("inline-flex shrink-0 items-center gap-1 text-meta", m.className)}>{c.mark === "unchecked" && <Icon name="minus" size={13} stroke={2.4} />}{t(`criterion-review.acceptance_${c.mark}`)}</span>
        {passed ? <button type="button" aria-expanded={open} aria-controls={bodyId} onClick={() => setExpanded(!expanded)} className="touch-hit flex min-w-0 items-center gap-1 text-left text-ink pointer-coarse:min-h-11">
          <span className="min-w-0 [overflow-wrap:anywhere]">{c.criterion}</span><Icon name={open ? "chevron" : "chevronRight"} size={12} className="shrink-0 text-ink-3" />
        </button> : <span className="min-w-0 text-ink [overflow-wrap:anywhere]">{c.criterion}</span>}
      </div>
      <div id={bodyId} hidden={!open}>
        {open && <div className="mt-1.5">
          <AcceptanceEvidence todo={todo} entry={c} />
          {c.return_reason && <p className="mt-1 text-meta text-ink-2">{t("criterion-review.acceptance_return_reason", { reason: c.return_reason })}</p>}
        </div>}
      </div>
      <div className="mt-2 flex min-h-7 flex-wrap items-center gap-x-2 gap-y-1">
        {(c.at || author) && <span className="flex flex-wrap gap-x-1.5 text-submeta text-ink-3">
          {passed ? <span data-testid="review-evidence-author" className="text-green">{t("criterion-review.acceptance_owner_passed")}</span> : <>
            {role && <span>{role} ·</span>}
            {author && <span data-testid="review-evidence-author">{author}</span>}
          </>}
          {c.at && <><span aria-hidden>·</span><time dateTime={c.at} title={c.at}>{formatDate(c.at, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}</time></>}
        </span>}
      </div>
    </li>
  );
}

/** The independent reviewer's result (#2173) under the criteria: a line, and its report on a click. Nothing when no
 *  review ran, so a task without one looks as it did. */
function AutoReviewResult({ sup }: { sup: Supervision }) {
  const [open, setOpen] = useState(false);
  const line = autoReviewLine(sup);
  if (!line) return null;
  const findings = sup.auto_review?.findings;
  return (
    <div data-testid="auto-review" className="mt-2 flex flex-col gap-1 text-[12.5px] text-ink-2">
      <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5">
        <Icon name="target" size={12} className="shrink-0" />
        <span className="shrink-0 whitespace-nowrap font-semibold">{t("assistant-task-actions.auto_review_title")}</span>
        <span className="min-w-0">· {line}</span>
        {findings && (
          <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="touch-hit ml-auto shrink-0 whitespace-nowrap text-ink-3 hover:text-ink-2">
            {t(open ? "assistant-task-actions.auto_review_hide" : "assistant-task-actions.auto_review_show")}
          </button>
        )}
      </div>
      {open && findings && (
        <div data-testid="auto-review-findings" className="leading-[1.55] whitespace-pre-wrap text-ink select-text [overflow-wrap:anywhere]">
          {findings}
        </div>
      )}
    </div>
  );
}
