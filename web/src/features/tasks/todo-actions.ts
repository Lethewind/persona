import { useCallback, useRef } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, enc, errorText } from "../../lib/api";
import { currentHeaders, noteItemManager, sameManager } from "../../lib/manager-choice";
import { getState, putTodo, refreshTodos, updateTodoCache } from "../../lib/store";
import { apiTaskTwin, isPreHandlerRouteAbsent, taskOwnerHeaders } from "../../lib/task-twin";
import type { TodoActiveBlocker, TodoBlockerState } from "../../lib/todo-board-wire";
import { updateTodo, updateTodoReply, type Todo, type TodoPatch } from "../../lib/todos";
import { sayStillRunning } from "../../lib/still-running";
import type { TodoStillRunning } from "../../lib/todo-view-wire";
import { toast } from "../../ui/atoms";

/** Takes a confirmed deletion out of the loaded rows. */
export function dropTodo(id: string, manager?: string) {
  noteItemManager(`/todos/${encodeURIComponent(id)}`, undefined);
  updateTodoCache((cache) => {
    const matches = (todo: Todo) => todo.id === id && (!manager || sameManager(todo.manager, manager));
    return {
      todos: cache.todos.filter((todo) => !matches(todo)),
      olderClosedTodos: cache.olderClosedTodos.filter((todo) => !matches(todo)),
    };
  }, true);
}

export function useTodoCompletion(owner: string, setReportingConcern?: (todo: Todo) => void) {
  // `open`: the row's checkbox shows it open (`checksAsOpen`): a failed start waiting on the owner is ticked to close it
  const completing = useRef(new Set<string>());
  const toggleDone = useCallback(async function toggle(todo: Todo, open = !todo.done_at, offerUndo = true) {
    if (open && todo.kind === "concern") {
      setReportingConcern?.(todo);
      return;
    }
    const key = JSON.stringify([todo.manager, todo.id]);
    if (completing.current.has(key) || owner !== credentialOwner()) return;
    completing.current.add(key);
    let saved: Todo;
    let stillRunning: TodoStillRunning | null | undefined;
    try {
      ({ todo: saved, stillRunning } = await updateTodoReply(todo.id, { done: open }, todo.manager));
    } catch (error) {
      if (owner === credentialOwner()) toast(t("todos.action_failed", { error: errorText(error) }), "error");
      return;
    } finally {
      completing.current.delete(key);
    }
    if (owner !== credentialOwner()) return;
    if (saved) putTodo({ ...saved, manager: todo.manager, view: saved.view, done_at: saved.done_at ?? null,
      seen_at: saved.seen_at ?? null, cancelled_at: saved.cancelled_at, done_by: saved.done_by, start_error: saved.start_error });
    const undo = () => {
      const current = getState().todos.find((td) => td.id === todo.id && sameManager(td.manager, todo.manager));
      if (current && (current.done_at ?? null) === (saved?.done_at ?? null) &&
          (current.reopened_at ?? null) === (saved?.reopened_at ?? null)) void toggle(current, !open, false);
    };
    // closed while its Agent still runs something (#25811): say what, with View and Undo, instead of the plain Done
    if (offerUndo && saved && !(open && sayStillRunning(stillRunning, todo.title, false, undo))) toast(open ? t("todos.completed") : t("todos.reopened"), "ok", {
      label: t("lib-agents.undo"), durationMs: 4000, run: undo,
    });
    void refreshTodos().catch(() => {});
  }, [owner, setReportingConcern]);
  return toggleDone;
}

// a to-do dragged to another time or day on the calendar (#2045): saved at once, said when it fails (it goes back)
export async function moveTodo(id: string, patch: TodoPatch) {
  try {
    await updateTodo(id, patch);
    await refreshTodos();
  } catch (e) {
    toast(t("todos.calendar_move_failed", { error: errorText(e) }), "error");
  }
}

// a priority, due date or reminder chosen in a row's menu: saved at once, as the to-do's page saves its fields; false
// when it failed (said in a toast)
export async function savePlan(id: string, patch: TodoPatch): Promise<boolean> {
  try {
    await updateTodo(id, patch);
    await refreshTodos();
    return true;
  } catch (e) {
    toast(t("todos.save_plan_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/**
 * Adapt a canonical `/tasks/{id}/gates` record to the legacy `TodoActiveBlocker` shape these helpers return. The gate
 * vocabulary uses `target`/`pr_merged`/`resolved`; the legacy blocker vocabulary uses `target_ref`/`external_pr` and
 * the wire state `resolved` for a satisfied edge.
 */
function gateToActiveBlocker(gate: Record<string, unknown>): TodoActiveBlocker {
  const kind = gate.kind === "pr_merged" ? "external_pr" : String(gate.kind ?? "manual_wait");
  const state: TodoBlockerState = gate.state === "satisfied" ? "resolved" : gate.state === "cancelled" ? "cancelled" : "active";
  return {
    id: String(gate.id) as TodoActiveBlocker["id"],
    kind: kind as TodoActiveBlocker["kind"],
    target_ref: String(gate.target ?? ""),
    state,
    ...(typeof gate.target_title === "string" ? { target_title: gate.target_title } : {}),
    ...(typeof gate.target_status === "string" ? { target_status: gate.target_status as TodoActiveBlocker["target_status"] } : {}),
  };
}

interface GateAddReply {
  gate?: Record<string, unknown>;
  blocker?: TodoActiveBlocker;
}

/**
 * Add the external-PR blocker edge through the canonical `/tasks/{id}/gates` twin first. The two handlers speak
 * different request field names (`target` vs `target_ref`), so the pre-handler N-1 fallback repeats with the legacy
 * body shape. Only a provable pre-handler route absence (never a handler refusal) triggers the one fallback.
 */
async function addExternalPRGateTwin(id: string, targetRef: string, headers?: Record<string, string>): Promise<GateAddReply> {
  const encoded = enc(id);
  const coreBody = { kind: "external_pr", target: targetRef };
  try {
    return await api<GateAddReply>(`/tasks/${encoded}/gates`, {
      method: "POST", headers, json: coreBody,
    });
  } catch (error) {
    if (!isPreHandlerRouteAbsent(error)) throw error;
    const legacy = await api<{ blocker: TodoActiveBlocker }>(`/todos/${encoded}/blockers`, {
      method: "POST", headers, json: { kind: "external_pr", target_ref: targetRef },
    });
    return { blocker: legacy.blocker };
  }
}

/** Adds an external PR blocker edge to an open to-do under todos_v2 (#16198, #16199). */
export async function addTodoExternalPRBlocker(id: string, targetRef: string): Promise<TodoActiveBlocker> {
  const trimmed = targetRef.trim();
  // Preserve the original switcher header; otherwise resolve the list-read owner stamp for the item.
  const ownerHeaders = currentHeaders() ?? taskOwnerHeaders(enc(id));
  const result = await addExternalPRGateTwin(id, trimmed, ownerHeaders);
  // A legacy reply already carries the blocker shape; a core reply carries `gate` and needs adaptation.
  if (result.blocker) return result.blocker;
  if (result.gate) return gateToActiveBlocker(result.gate);
  // A successful write must not fabricate a malformed edge.
  throw new Error("Invalid blocker response");
}

/** Cancels an active blocker edge on a to-do under todos_v2 (#16198, #16199). */
export async function cancelTodoBlocker(id: string, blockerId: string): Promise<void> {
  const encoded = enc(id);
  const ownerHeaders = currentHeaders() ?? taskOwnerHeaders(encoded);
  await apiTaskTwin<{ ok?: boolean }>(
    `/tasks/${encoded}/gates/${enc(blockerId)}`,
    `/todos/${encoded}/blockers/${enc(blockerId)}`,
    {
      method: "DELETE",
      ...(ownerHeaders ? { headers: ownerHeaders } : {}),
    },
  );
}
