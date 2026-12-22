import type { TodoBoardProjection, TodoBoardRead } from "../../lib/todo-board-wire";
import { api, credentialOwner } from "../../lib/api";
import { shownManager, stampedHeaders } from "../../lib/manager-choice";
import { applyScopedTodoBoard, getState } from "../../lib/store";
import { TODO_LIST_CLOSED_LIMIT } from "../../lib/todos";
import { moduleFeatureEnabled, TASK_WORKSPACE_MODULE_FEATURE } from "../../lib/todo-domain-wire";

export { applyTodoCountDelta } from "./board-local";

let requested: { manager: string; source: TodoBoardProjection } | undefined;

/** The merged list contains all managers' totals. The shown assistant's counts need its own projection. On a hub that
 *  advertises the Task Workspace module the strict read fetches `/modules/task-workspace/board` (the same
 *  TodoBoardProjection shape); pre-module/N-1 hubs keep the legacy `/todos?fields=list` scoped envelope. A transient
 *  or absent route keeps the previous projection. */
export async function refreshScopedTodoBoard(manager: string, source: TodoBoardProjection) {
  if (getState().boardsByManager || getState().todoBoard !== source) return;
  if (requested?.manager === manager && requested.source === source) return;
  const request = requested = { manager, source };
  const owner = credentialOwner();
  const workspaceDomain = moduleFeatureEnabled(getState().features, TASK_WORKSPACE_MODULE_FEATURE);
  try {
    let board: TodoBoardProjection | null | undefined;
    let countRevision: string | null | undefined;
    if (workspaceDomain) {
      board = await api<TodoBoardProjection>("/modules/task-workspace/board", { headers: stampedHeaders(manager) });
    } else {
      const answer = await api<TodoBoardRead>("/todos", {
        query: { closed_limit: TODO_LIST_CLOSED_LIMIT, fields: "list" }, headers: stampedHeaders(manager),
      });
      board = answer.board ?? null;
      countRevision = answer.count_revision;
    }
    if (requested !== request) return;
    if (getState().todoBoard === source && shownManager() === manager && credentialOwner() === owner) {
      applyScopedTodoBoard({ manager, board: board ?? null, countRevision }, source);
      return;
    }
  } catch {
    // Keep the previous projection for this assistant on a transient failure or a hub without the route.
  }
  if (requested === request) requested = undefined;
}
