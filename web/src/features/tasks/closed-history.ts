import { api, credentialOwner, errorText } from "../../lib/api";
import { noteItemManager, stampedHeaders } from "../../lib/manager-choice";
import { getState, setClosedHistoryLoading, updateTodoCache, type State } from "../../lib/store";
import { isClosedForHistory, type Todo } from "../../lib/todos";
import { taskDomainBackboneEnabled, taskSummaryToTodo } from "../../lib/todo-domain-wire";
import type { TaskSummary } from "./types";

import type { TodoClosedCursor, TodoPageMetadata } from "../../lib/todo-board-wire";

export const TODO_RELATED_CONVERSATION_FEATURE = "todo_related_conversation";

type TodoPageAnswer = TodoPageMetadata & { todos: Todo[] };
/** The strict Core closed page envelope (`GET /tasks?filter=closed`). */
type TaskClosedPageAnswer = { tasks?: TaskSummary[]; next_cursor?: string };
type ClosedHistoryState = Pick<State, "closedCursors" | "closedErrors" | "closedLoading">;

export function closedHistoryError({ closedCursors, closedErrors, closedLoading }: ClosedHistoryState, manager: string): string | null {
  const cursor = closedCursors[manager];
  const error = closedErrors[manager];
  return !closedLoading && cursor?.has_more && error && error.cursor === cursor.next_cursor ? error.message : null;
}

/** Walk a bounded number of pages per manager. A page with only duplicates may lead to an older one. The non-session
 *  closed page uses the strict Core `/tasks?filter=closed` domain when the contract is advertised; pre-contract hubs
 *  keep the legacy `/todos` cursor transport. The conversation-scoped page below always uses `related_conversation_id`. */
async function readOlderClosed(
  starts: [string, TodoClosedCursor][],
  previousErrors: State["closedErrors"],
  currentIds: () => ReadonlySet<string> | undefined,
) {
  const cursors: Record<string, TodoClosedCursor> = {};
  const added = new Map<string, Todo>();
  const errors = { ...previousErrors };
  const domain = taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel);
  for (const [manager, start] of starts) {
    delete errors[manager];
    let cursor = start.next_cursor;
    for (let page = 0; cursor && page < 3; page++) {
      try {
        if (domain) {
          const query = new URLSearchParams({ filter: "closed", limit: "50", cursor });
          const answer = await api<TaskClosedPageAnswer>(`/tasks?${query}`, { headers: stampedHeaders(manager) });
          const known = currentIds();
          if (!known) return;
          const before = added.size;
          for (const summary of answer.tasks ?? []) {
            const todo = taskSummaryToTodo(summary);
            if (isClosedForHistory(todo) && !known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
          }
          cursor = answer.next_cursor || "";
          if (added.size > before) break;
        } else {
          const query = new URLSearchParams({ limit: "50", cursor, fields: "list" });
          const answer = await api<TodoPageAnswer>(`/todos?${query}`, { headers: stampedHeaders(manager) });
          const known = currentIds();
          if (!known) return;
          const before = added.size;
          for (const todo of answer.todos ?? []) {
            if (isClosedForHistory(todo) && !known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
          }
          cursor = answer.has_more ? answer.next_cursor || "" : "";
          if (added.size > before) break;
        }
      } catch (reason) {
        if (!currentIds()) return;
        errors[manager] = { cursor, message: errorText(reason) };
        break;
      }
    }
    // Keep the last successful cursor after a failure and still attempt the other managers.
    cursors[manager] = { next_cursor: cursor, has_more: Boolean(cursor) };
  }
  return { rows: [...added.values()], cursors, errors };
}

/** Extends the bounded list without replacing the hub's board. */
export async function loadOlderClosed(manager?: string) {
  const { closedCursors, closedErrors, closedLoading } = getState();
  if (closedLoading) return;
  const starts = Object.entries(closedCursors).filter(([id, cursor]) =>
    (!manager || id === manager) && cursor.has_more && cursor.next_cursor);
  if (!starts.length) return;
  const owner = credentialOwner();
  // A full list refresh or login reset replaces the cursor table, invalidating all older replies.
  const current = () => getState().closedCursors === closedCursors && credentialOwner() === owner;
  setClosedHistoryLoading(true);
  try {
    const history = await readOlderClosed(starts, closedErrors, () => current() ? new Set(getState().todos.map((todo) => todo.id)) : undefined);
    if (!history || !current()) return;
    for (const todo of history.rows) {
      if (todo.manager) noteItemManager(`/todos/${encodeURIComponent(todo.id)}`, todo.manager);
    }
    updateTodoCache(({ todos, olderClosedTodos }) => ({
      todos: [...todos, ...history.rows],
      olderClosedTodos: [...olderClosedTodos, ...history.rows],
      closedCursors: { ...closedCursors, ...history.cursors },
      closedLoading: false,
      closedErrors: history.errors,
    }));
  } catch (reason) {
    if (!current()) return;
    const message = errorText(reason);
    const errors = { ...closedErrors };
    for (const [m, cursor] of starts) errors[m] = { cursor: cursor.next_cursor, message };
    updateTodoCache(() => ({ closedLoading: false, closedErrors: errors }));
  }
}

/** Loads one page of todos scoped to a single conversation without scanning unrelated workspace history. */
export async function loadConversationHistoryPage({
  conversationId,
  manager,
  cursor,
  signal,
}: {
  conversationId: string;
  manager?: string;
  cursor?: string;
  signal?: AbortSignal;
}): Promise<{ nextCursor: string; hasMore: boolean }> {
  const owner = credentialOwner();
  const query = new URLSearchParams({
    related_conversation_id: conversationId,
    limit: "50",
    fields: "list",
  });
  if (cursor) query.set("cursor", cursor);
  const answer = await api<TodoPageAnswer>(`/todos?${query}`, {
    ...(manager ? { headers: stampedHeaders(manager) } : {}),
    signal,
  });
  if (credentialOwner() !== owner) return { nextCursor: "", hasMore: false };
  const fetched = answer.todos ?? [];
  for (const todo of fetched) {
    if (todo.manager) noteItemManager(`/todos/${encodeURIComponent(todo.id)}`, todo.manager);
  }
  if (fetched.length > 0) {
    updateTodoCache(({ todos, olderClosedTodos }) => {
      const known = new Set(todos.map((t) => t.id));
      const added = new Map<string, Todo>();
      for (const todo of fetched) {
        if (!known.has(todo.id) && !added.has(todo.id)) added.set(todo.id, todo);
      }
      if (added.size === 0) return {};
      const nextRows = [...added.values()];
      const nextOlder = nextRows.filter(isClosedForHistory);
      return {
        todos: [...todos, ...nextRows],
        ...(nextOlder.length > 0 ? { olderClosedTodos: [...olderClosedTodos, ...nextOlder] } : {}),
      };
    });
  }
  const nextCursor = answer.has_more ? answer.next_cursor || "" : "";
  return { nextCursor, hasMore: Boolean(nextCursor) };
}
