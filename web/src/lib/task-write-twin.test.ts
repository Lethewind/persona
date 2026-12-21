// W2-S5a: Core /tasks write cutover for PATCH /todos/{id}, PUT|DELETE /todos/{id}/seen and DELETE /todos/{id}.
// Covers the new-route hit, explicit/stamped owner headers, the strict pre-handler N-1 fallback (404/405), and the
// red line that a handler refusal / timeout is never replayed as a second (potentially double) write. Also verifies
// the scalar tasks_write_ack_v2 receipt is folded into the Todo the optimistic settle/store path consumes.
// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./api", async (original) => {
  const actual = await original<typeof import("./api")>();
  return { ...actual, api: vi.fn(), apiBlob: vi.fn() };
});

import { api, ApiError } from "./api";
import { MANAGER_HEADER, noteItemManager } from "./manager-choice";
import { getState, reset } from "./store";
import { deleteTodo, unseeTodo, updateTodoReply } from "./todos";
import { setTodoSeen } from "./todo-seen";
import { checkTaskCompletion } from "./task-completion-check";
import type { Todo } from "./todos";

const apiMock = vi.mocked(api);

function route404(): ApiError {
  return new ApiError(404, "Not Found", { code: "not_found", error: "Not Found" });
}
function route405NonJson(): ApiError {
  return new ApiError(405, "Method Not Allowed", {}, false);
}
function handler404(): ApiError {
  return new ApiError(404, "task not found", { code: "task_not_found", error: "task not found" });
}
function handler409(): ApiError {
  return new ApiError(409, "Write conflict", { code: "todo_write_conflict", error: "Write conflict" });
}

function seedTodo(overrides: Partial<Todo> = {}): Todo {
  const todo: Todo = {
    id: "t1",
    manager: "release-manager",
    title: "Ship it",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-02T00:00:00Z",
    ...overrides,
  };
  getState().todos = [todo];
  return todo;
}

beforeEach(() => {
  apiMock.mockReset();
  reset();
  noteItemManager("/todos/t1", "release-manager");
});

describe("PATCH /tasks/{id} write twin", () => {
  it("hits /tasks first with the patch body and the stamped owner header, then folds the scalar ack", async () => {
    seedTodo();
    apiMock.mockResolvedValue({
      task: {
        id: "t1",
        title: "Ship it",
        updated_at: "2026-02-01T00:00:00Z",
        done_at: "2026-02-02T00:00:00Z",
        priority: "normal",
        due_at: "2026-03-01T00:00:00Z",
      },
    });

    const result = await updateTodoReply("t1", { done: true });

    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1");
    expect(apiMock.mock.calls[0][1]).toMatchObject({
      method: "PATCH",
      json: { done: true },
      headers: { [MANAGER_HEADER]: "release-manager" },
    });
    // The scalar receipt is folded onto the known row; normal priority maps to the Todo empty default.
    expect(result.todo.id).toBe("t1");
    expect(result.todo.done_at).toBe("2026-02-02T00:00:00Z");
    expect(result.todo.priority).toBe("");
    expect(result.todo.due_at).toBe("2026-03-01T00:00:00Z");
    // Projection-only fields survive from the seeded row.
    expect(result.todo.title).toBe("Ship it");
  });

  it("prefers an explicit manager argument over the list-read stamp", async () => {
    apiMock.mockResolvedValue({ task: { id: "t1" } });
    await updateTodoReply("t1", { title: "x" }, "explicit-mgr");
    expect(apiMock.mock.calls[0]?.[1]?.headers).toEqual({ [MANAGER_HEADER]: "explicit-mgr" });
  });

  it("falls back to /todos once on a pre-handler JSON 404 and keeps the rich legacy reply", async () => {
    apiMock
      .mockRejectedValueOnce(route404())
      .mockResolvedValueOnce({
        ok: true,
        todo: { id: "t1", title: "Legacy", created_at: "c", updated_at: "u" },
        counts: { open: 2 },
      });

    const result = await updateTodoReply("t1", { title: "Legacy" });

    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1");
    expect(apiMock.mock.calls[1][0]).toBe("/todos/t1");
    expect(apiMock.mock.calls[1][1]).toMatchObject({ method: "PATCH", json: { title: "Legacy" } });
    expect(result.todo.title).toBe("Legacy");
  });

  it("falls back on a non-JSON 405 pre-handler absence", async () => {
    apiMock.mockRejectedValueOnce(route405NonJson()).mockResolvedValueOnce({ todo: { id: "t1" } });
    await updateTodoReply("t1", { title: "x" });
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[1][0]).toBe("/todos/t1");
  });

  it("never replays after a handler-level 404 (task_not_found)", async () => {
    apiMock.mockRejectedValue(handler404());
    await expect(updateTodoReply("t1", { title: "x" })).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1");
  });

  it("never replays after a handler 409 refusal", async () => {
    apiMock.mockRejectedValue(handler409());
    await expect(updateTodoReply("t1", { done: true })).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);
  });

  it("never replays after a timeout/transport error (ambiguous write outcome)", async () => {
    apiMock.mockRejectedValue(new Error("timeout"));
    await expect(updateTodoReply("t1", { title: "x" })).rejects.toThrow("timeout");
    expect(apiMock).toHaveBeenCalledTimes(1);
  });

  it("clears stale done provenance and cancellation on a reopen scalar receipt (W2-S5b P2)", async () => {
    seedTodo({
      done_at: "2026-02-02T00:00:00Z",
      done_by: "review",
      done_reason: "reviewed",
      start_error: "did not start",
      cancelled_at: "2026-02-03T00:00:00Z",
      cancelled_reason: "cancelled",
    });
    // The narrow TaskWritten omits done_by/done_reason/start_error and cancelled_at is zero/absent.
    apiMock.mockResolvedValue({ task: { id: "t1", reopened_at: "2026-03-01T00:00:00Z" } });

    const result = await updateTodoReply("t1", { done: false });

    expect(result.todo.done_at).toBeNull();
    expect(result.todo.done_by).toBeUndefined();
    expect(result.todo.done_reason).toBeUndefined();
    expect(result.todo.start_error).toBeUndefined();
    expect(result.todo.cancelled_at).toBeNull();
    expect(result.todo.cancelled_reason).toBeUndefined();
    expect(result.todo.reopened_at).toBe("2026-03-01T00:00:00Z");
  });
});

describe("DELETE /tasks/{id} write twin", () => {
  it("hits /tasks DELETE with the owner header and accepts the scalar {ok:true} ack", async () => {
    apiMock.mockResolvedValue({ ok: true });
    await deleteTodo("t1");
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1");
    expect(apiMock.mock.calls[0][1]).toMatchObject({
      method: "DELETE",
      headers: { [MANAGER_HEADER]: "release-manager" },
    });
  });

  it("falls back to /todos DELETE once on pre-handler 404", async () => {
    apiMock.mockRejectedValueOnce(route404()).mockResolvedValueOnce({ ok: true });
    await deleteTodo("t1");
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1");
    expect(apiMock.mock.calls[1][0]).toBe("/todos/t1");
    expect(apiMock.mock.calls[1][1]).toMatchObject({ method: "DELETE" });
  });

  it("does not replay a DELETE after a handler 404", async () => {
    apiMock.mockRejectedValue(handler404());
    await expect(deleteTodo("t1")).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);
  });
});

describe("seen /tasks/{id}/seen write twin", () => {
  it("PUTs /tasks/{id}/seen for mark-seen and settles the scalar seen_at", async () => {
    seedTodo();
    apiMock.mockResolvedValue({ task: { id: "t1", seen_at: "2026-03-01T10:00:00Z" } });

    const applied = await setTodoSeen("t1", true);

    expect(applied).toBe(true);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1/seen");
    expect(apiMock.mock.calls[0][1]).toMatchObject({
      method: "PUT",
      headers: { [MANAGER_HEADER]: "release-manager" },
    });
    expect(getState().todos[0]?.seen_at).toBe("2026-03-01T10:00:00Z");
  });

  it("DELETEs /tasks/{id}/seen for unsee and clears seen_at from the scalar ack", async () => {
    seedTodo({ seen_at: "2026-01-05T00:00:00Z" });
    apiMock.mockResolvedValue({ task: { id: "t1", seen_at: undefined } });

    const todo = await unseeTodo("t1");

    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1/seen");
    expect(apiMock.mock.calls[0][1]).toMatchObject({ method: "DELETE" });
    // An absent omitzero seen_at is authoritative cleared state.
    expect(todo?.seen_at).toBeNull();
  });

  it("falls back to the legacy /todos seen route once on a pre-handler 404", async () => {
    seedTodo();
    apiMock
      .mockRejectedValueOnce(route404())
      .mockResolvedValueOnce({ todo: { id: "t1", seen_at: "2026-03-01T10:00:00Z" } });

    const applied = await setTodoSeen("t1", true);
    expect(applied).toBe(true);
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1/seen");
    expect(apiMock.mock.calls[1][0]).toBe("/todos/t1/seen");
    expect(apiMock.mock.calls[1][1]).toMatchObject({ method: "PUT" });
  });

  it("falls back on a non-JSON 501 pre-handler absence", async () => {
    seedTodo();
    apiMock.mockRejectedValueOnce(new ApiError(501, "Not Implemented", {}, false)).mockResolvedValueOnce({
      todo: { id: "t1" },
    });
    await setTodoSeen("t1", false);
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[1][0]).toBe("/todos/t1/seen");
    expect(apiMock.mock.calls[1][1]).toMatchObject({ method: "DELETE" });
  });

  it("does not replay after a handler 409 refusal and still rolls the optimistic mark back", async () => {
    seedTodo({ seen_at: "2026-01-05T00:00:00Z" });
    apiMock.mockRejectedValue(handler409());

    await expect(setTodoSeen("t1", true)).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1/seen");
    // The failure settle restores the pre-write row (the optimistic timestamp is gone).
    expect(getState().todos[0]?.seen_at).toBe("2026-01-05T00:00:00Z");
  });

  it("does not replay after a network error", async () => {
    seedTodo();
    apiMock.mockRejectedValue(new Error("offline"));
    await expect(setTodoSeen("t1", true)).rejects.toThrow("offline");
    expect(apiMock).toHaveBeenCalledTimes(1);
  });

  it("returns false without a request when the row is absent from the store", async () => {
    getState().todos = [];
    const applied = await setTodoSeen("missing", true);
    expect(applied).toBe(false);
    expect(apiMock).not.toHaveBeenCalled();
  });
});

describe("done-check /tasks/{id}/done-check twin (same verdict shape)", () => {
  const signal = new AbortController().signal;

  it("hits /tasks first with the apply body and manager header and parses the verdict", async () => {
    apiMock.mockResolvedValue({ verdict: "done", reason: "ok", would_close: false, applied: true });
    const out = await checkTaskCompletion("t1", "release-manager", signal);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1/done-check");
    expect(apiMock.mock.calls[0][1]).toMatchObject({
      method: "POST",
      json: { apply: true },
      headers: { [MANAGER_HEADER]: "release-manager" },
    });
    expect(out).toMatchObject({ verdict: "done", applied: true, would_close: false });
  });

  it("falls back to /todos once on a pre-handler 404", async () => {
    apiMock
      .mockRejectedValueOnce(route404())
      .mockResolvedValueOnce({ verdict: "not_done", applied: false });
    const out = await checkTaskCompletion("t1", "release-manager", signal);
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[0][0]).toBe("/tasks/t1/done-check");
    expect(apiMock.mock.calls[1][0]).toBe("/todos/t1/done-check");
    expect(out.verdict).toBe("not_done");
  });

  it("never replays the apply judgment after a handler 404 or a timeout", async () => {
    apiMock.mockRejectedValue(handler404());
    await expect(checkTaskCompletion("t1", "release-manager", signal)).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);

    apiMock.mockReset();
    apiMock.mockRejectedValue(new Error("timeout"));
    await expect(checkTaskCompletion("t1", "release-manager", signal)).rejects.toThrow("timeout");
    expect(apiMock).toHaveBeenCalledTimes(1);
  });
});
