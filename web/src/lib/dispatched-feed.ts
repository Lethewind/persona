import { hasDeferredPlanTasks, itemPlan, type FeedItem, type TaskPlan } from "./feed";
import { todoStatus, type Todo } from "./todos";

/** The to-do plan task i ran on: its todo_id, or, once a later plan continued that to-do and cleared it (#11854), the
 *  one it continued or reused, else the one only this task can have made (the to-do keeps the plan it came from). A
 *  task that failed to start keeps none: its card says why. */
export function planTaskTodo(plan: TaskPlan, i: number, todos: readonly Todo[]): string | undefined {
  const task = plan.tasks[i];
  if (!task) return undefined;
  if (task.todo_id) return task.todo_id;
  if (task.error || plan.state !== "started") return undefined;
  if (task.continues || task.reuse_todo) return task.continues || task.reuse_todo;
  const bare = plan.tasks.filter((x) => !x.todo_id && !x.error && !x.continues && !x.reuse_todo);
  const held = new Set(plan.tasks.map((x) => x.todo_id || x.continues || x.reuse_todo).filter(Boolean));
  const made = todos.filter((x) => x.plan_id === plan.id && !held.has(x.id));
  return bare.length === 1 && made.length === 1 ? made[0]!.id : undefined;
}

/** Whether a dispatched to-do is definitively terminal and safe to fold. Reuses the same `todoStatus` derivation the
 *  hand-off card draws from; it reports `"done"` only for a closed row without a start error, so running, queued,
 *  interrupted, needs-you, failed-start and unknown rows all fail closed (#36137). */
export function isSettledDispatchedTodo(todo: Todo | undefined): boolean {
  return todo ? todoStatus(todo) === "done" : false;
}

/** One plan task is settled only when its work is terminal. A server auto-cover persists both `skipped: true` and
 *  `covered_by` (#plan_overlap), so the covering to-do is authoritative and must be checked first; a bare `skipped`
 *  with no covering id is a pure manual skip and is terminal on its own. An unresolved id or an open covering to-do
 *  fails closed (#36137). */
function isSettledPlanTask(plan: TaskPlan, index: number, todos: readonly Todo[]): boolean {
  const task = plan.tasks[index];
  if (!task) return false;
  if (task.covered_by?.todo_id) return isSettledDispatchedTodo(todos.find((todo) => todo.id === task.covered_by!.todo_id));
  if (task.skipped === true) return true;
  const todoId = planTaskTodo(plan, index, todos);
  return isSettledDispatchedTodo(todoId ? todos.find((todo) => todo.id === todoId) : undefined);
}

/** Whether a feed item is a settled dispatched-task strip safe to coalesce into a background fold group or move into
 *  a background round's feed. Strictly fail-closed (#36137, #37329): a non-handover task folds only when its live to-do
 *  is terminally settled; a started plan folds only when every associated task's work is terminally settled (skipped
 *  or closed), with no permission-deferred wait. A dismissed plan is itself a terminal plan-level disposition.
 *  Anything still running, failed, interrupted, queued, waiting on the owner, or unresolvable stays visible. */
export function isSettledDispatchedFeed(
  item: FeedItem,
  plans?: Readonly<Record<string, TaskPlan>>,
  todos?: readonly Todo[],
): boolean {
  if (item.kind === "task") {
    if (item.body?.reason === "handover" || !item.ref) return false;
    return isSettledDispatchedTodo(todos?.find((todo) => todo.id === item.ref));
  }
  if (item.kind === "plan") {
    const plan = (item.ref ? plans?.[item.ref] : undefined) ?? itemPlan(item);
    if (!plan) return false;
    if (plan.state === "dismissed") return true;
    if (plan.state !== "started" || hasDeferredPlanTasks(plan)) return false;
    // No live to-do snapshot means settlement cannot be proven: keep the plan visible rather than hiding active work.
    if (!todos) return false;
    return plan.tasks.every((_, index) => isSettledPlanTask(plan, index, todos));
  }
  return false;
}
