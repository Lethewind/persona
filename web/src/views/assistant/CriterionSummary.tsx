import { TaskGoal } from "./TaskGoal";
import TaskDeliverables from "./TaskDeliverables";
import { formatDate, t } from "../../i18n";
import { checkCount, checklist } from "../../lib/supervision-more";
import type { Todo } from "../../lib/todos";
import { Button, cx } from "../../ui/atoms";
import { todoWithDetail, useTodoDetail } from "../../features/tasks/todo-reads";

export function CriterionSummary({ todo: row }: { todo: Todo }) {
  const detail = useTodoDetail(row.id, row.manager);
  const todo = todoWithDetail(row, detail);
  const feedback = row.notes === undefined && detail.error != null && <div role="alert" className="flex items-center gap-2 text-meta text-ink-2">
    {t("todos.detail_load_failed")}
    <Button size="sm" icon="retry" onClick={detail.retry}>{t("todos.retry")}</Button>
  </div>;
  const list = checklist(todo.supervision);
  if (todo.goal_review || !list.length) return <>{feedback}<TaskGoal todo={todo} /><TaskDeliverables todo={todo} /></>;
  return <section data-criterion-summary className="mt-3 rounded-control bg-inset p-3 text-meta [[data-assistant-tray=needs]_&]:rounded-none [[data-assistant-tray=needs]_&]:border-t [[data-assistant-tray=needs]_&]:border-line [[data-assistant-tray=needs]_&]:bg-transparent">
    {feedback}
    <div className="flex flex-wrap items-center gap-2"><strong>{t("assistant-tasks.review_title")}</strong><span>{t("todos.acceptance_progress", { count: checkCount(todo.supervision) })}</span></div>
    <TaskDeliverables todo={todo} />
    <ul className="mt-2 divide-y divide-line">
      {list.map((c) => <li key={c.criterion} className="flex w-full items-baseline gap-2 py-2 text-left">
        <span className={cx("shrink-0", c.mark === "met" ? "text-green" : c.mark === "stale" ? "text-orange" : c.mark === "missing" ? "text-red" : "text-ink-3")}>{t(`criterion-review.acceptance_${c.mark}`)}</span>
        <span className="min-w-0 [overflow-wrap:anywhere]">{c.criterion}
          {c.mark === "met" && c.by?.trim() === "user" && <span className="mt-1 flex flex-wrap gap-x-1 text-submeta text-ink-3">{t("criterion-review.acceptance_owner_passed")}{c.at && <> · <time dateTime={c.at}>{formatDate(c.at, {month:"short",day:"numeric",hour:"2-digit",minute:"2-digit"})}</time></>}</span>}
          {c.return_reason && <span className="mt-1 block text-submeta text-ink-2">{t("criterion-review.acceptance_return_reason", { reason: c.return_reason })}</span>}
        </span>
      </li>)}
    </ul>
  </section>;
}
