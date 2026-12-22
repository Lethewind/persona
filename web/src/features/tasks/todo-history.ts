import { enc } from "../../lib/api";
import { apiTaskTwin, taskOwnerHeaders } from "../../lib/task-twin";
import type { Todo, TodoDecision } from "../../lib/todos";

/** How a to-do's Decisions list is shown (#6447, docs/assistant/todos.md "Decision records"): the first few, the
 *  default each time a to-do opens; every one; or none, folded under its title. */
export type DecisionsView = "first" | "all" | "folded";
/** How many decisions the list shows before Show all. */
export const DECISIONS_FIRST = 5;

/** What `view` shows of `list` (the current decisions, or the full history), in its order. */
export function shownDecisions<T>(list: readonly T[], view: DecisionsView): T[] {
  if (view === "folded") return [];
  return view === "first" ? list.slice(0, DECISIONS_FIRST) : [...list];
}

/** The decisions d may be marked as replacing: earlier ones (list order) that are in effect, not d itself. */
export function supersedeCandidates(d: TodoDecision, all: TodoDecision[]): TodoDecision[] {
  const at = all.findIndex((x) => x.id === d.id);
  return all.slice(0, Math.max(at, 0)).filter((x) => !x.superseded_by && x.id !== d.supersedes_id);
}

/** Every decision of a todo, oldest first, superseded ones included (`superseded_by` set). */
export async function fetchTodoDecisions(todoId: string): Promise<TodoDecision[]> {
  const id = enc(todoId);
  const r = await apiTaskTwin<{ decisions: TodoDecision[] }>(`/tasks/${id}/decisions?all=1`, `/todos/${id}/decisions?all=1`, {
    headers: taskOwnerHeaders(id),
  });
  return r.decisions ?? [];
}

export async function addTodoDecision(
  todoId: string,
  d: { question: string; choice: string; reason?: string; supersedes_id?: string },
): Promise<TodoDecision> {
  const id = enc(todoId);
  const r = await apiTaskTwin<{ decision: TodoDecision }>(`/tasks/${id}/decisions`, `/todos/${id}/decisions`, {
    method: "POST",
    headers: taskOwnerHeaders(id),
    json: { question: d.question.trim(), choice: d.choice.trim(), reason: d.reason?.trim() || undefined, supersedes_id: d.supersedes_id || undefined },
  });
  return r.decision;
}

export function reportConcern(todoId: string, report: string): Promise<{ todo: Todo; closed: boolean }> {
  const id = enc(todoId);
  return apiTaskTwin(`/tasks/${id}/decisions`, `/todos/${id}/decisions`, {
    method: "POST",
    headers: taskOwnerHeaders(id),
    json: { source: "reported", choice: report.trim() },
  });
}

/** Marks decision `id` as replacing the earlier `supersedesId` ("" undoes it). */
export async function setDecisionSupersedes(todoId: string, id: string, supersedesId: string): Promise<TodoDecision> {
  const tid = enc(todoId);
  const r = await apiTaskTwin<{ decision: TodoDecision }>(`/tasks/${tid}/decisions/${enc(id)}`, `/todos/${tid}/decisions/${enc(id)}`, {
    method: "PATCH",
    headers: taskOwnerHeaders(tid),
    json: { supersedes_id: supersedesId },
  });
  return r.decision;
}
