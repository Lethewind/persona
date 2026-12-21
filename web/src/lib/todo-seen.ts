// Seen to-dos (#5707, docs/assistant/todo-status-sop.md "Seen").
import { credentialOwner, enc } from "./api";
import { sameManager } from "./manager-choice";
import { getState, hubHas, previewTodoSeen, refreshTodos } from "./store";
import { normalizeTaskWriteReply } from "./task-write-ack";
import { apiTaskTwin, taskOwnerHeaders } from "./task-twin";
import { confirmedTodoWrite } from "./todos";

export const TODO_SEEN_FEATURE = "todo_seen";

export function todoSeenOn(features: string[]): boolean {
  return hubHas(features, TODO_SEEN_FEATURE);
}

/** Show the mark at once, then use the server's timestamp on success or restore the confirmed row on failure. */
export async function setTodoSeen(id: string, seen: boolean, after = 0, manager?: string): Promise<boolean> {
  const { todos, todoBoard } = getState();
  const todo = todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager)));
  if (!todo) return false;
  const settle = previewTodoSeen(todo, seen ? new Date(Math.max(Date.now(), after)).toISOString() : null);
  if (!settle) return false;
  const owner = credentialOwner();
  const encoded = enc(id);
  let reply: ReturnType<typeof normalizeTaskWriteReply>;
  try {
    // W2-S5a: try the canonical /tasks seen twin first, with the strict pre-handler N-1 fallback to /todos/seen.
    const ownerHeaders = taskOwnerHeaders(encoded, todo.manager);
    const raw = await apiTaskTwin<unknown>(`/tasks/${encoded}/seen`, `/todos/${encoded}/seen`, {
      method: seen ? "PUT" : "DELETE",
      ...(ownerHeaders ? { headers: ownerHeaders } : {}),
    });
    // The /tasks reply is the scalar TaskWritten receipt; fold it onto the optimistic row. The legacy reply is the
    // rich TodoWriteDelta and passes through unchanged so its count delta keeps applying.
    reply = normalizeTaskWriteReply(raw, todo);
  } catch (error) {
    settle();
    throw error;
  }
  const applied = settle(confirmedTodoWrite(reply, owner, todo.manager));
  if (applied && todoBoard) void refreshTodos().catch(() => {});
  return applied;
}
