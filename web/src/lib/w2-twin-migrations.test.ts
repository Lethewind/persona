// Batch 2 (#34278): second-wave same-handler sub-resource/action migrations use the /tasks twins first, keep the
// strict pre-handler fallback, and stamp the owning manager explicitly for Core /tasks writes.
// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./api", async (original) => {
  const actual = await original<typeof import("./api")>();
  return { ...actual, api: vi.fn(), apiBlob: vi.fn() };
});

import { api } from "./api";
import { MANAGER_HEADER, noteItemManager } from "./manager-choice";

const apiMock = vi.mocked(api);

beforeEach(() => {
  apiMock.mockReset();
  noteItemManager("/todos/t1", "release-manager");
});

describe("role pipeline migration", () => {
  it("reads and mutates /tasks pipeline routes with the manager header", async () => {
    const { readRolePipeline, startRolePipeline, hotSwapRole, cancelRolePipeline, dispatchRoleAgent } =
      await import("./role-pipeline");
    const pipeline = { todo_id: "t1", state: "ready", stages: [], max_rework_rounds: 1, current: 0, rework_rounds: 0, created_at: "", updated_at: "" };
    apiMock.mockResolvedValue({ pipeline });

    await readRolePipeline("t1", "m-other", undefined);
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/pipeline", expect.objectContaining({
      headers: { [MANAGER_HEADER]: "m-other" },
    }));

    await startRolePipeline("t1", "m-other", [], 2);
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/pipeline", expect.objectContaining({
      method: "POST", headers: { [MANAGER_HEADER]: "m-other" },
    }));

    await hotSwapRole("t1", "m-other", "review", "why");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/pipeline/hot-swap", expect.objectContaining({
      method: "POST", headers: { [MANAGER_HEADER]: "m-other" },
    }));

    await cancelRolePipeline("t1", "m-other");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/pipeline/cancel", expect.objectContaining({
      method: "POST", headers: { [MANAGER_HEADER]: "m-other" },
    }));

    await dispatchRoleAgent("t1", "m-other", 3);
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/pipeline/dispatch", expect.objectContaining({
      method: "POST", headers: { [MANAGER_HEADER]: "m-other" },
      json: { expected_revision: 3 },
    }));
    expect(apiMock).toHaveBeenCalledTimes(5);
  });

  it("falls back to /todos only after a pre-handler route absence", async () => {
    const { readRolePipeline } = await import("./role-pipeline");
    const { ApiError } = await import("./api");
    apiMock
      .mockRejectedValueOnce(new ApiError(404, "Not Found", { code: "not_found", error: "Not Found" }))
      .mockResolvedValueOnce({ pipeline: null });
    await expect(readRolePipeline("t1")).resolves.toBeNull();
    expect(apiMock).toHaveBeenNthCalledWith(1, "/tasks/t1/pipeline", expect.anything());
    expect(apiMock).toHaveBeenNthCalledWith(2, "/todos/t1/pipeline", expect.anything());
  });
});

describe("decision history migration", () => {
  it("uses the /tasks decisions twins and no longer carries the dead /todos trace export", async () => {
    const history = await import("../features/tasks/todo-history");
    apiMock.mockResolvedValue({ decisions: [{ id: "d1" }] });
    await history.fetchTodoDecisions("t 1");
    expect(apiMock).toHaveBeenCalledWith("/tasks/t%201/decisions?all=1", expect.anything());

    apiMock.mockResolvedValue({ decision: { id: "d2" } });
    await history.addTodoDecision("t1", { question: "q", choice: "c" });
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/decisions", expect.objectContaining({ method: "POST" }));

    await history.setDecisionSupersedes("t1", "d2", "d1");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/decisions/d2", expect.objectContaining({ method: "PATCH" }));

    // The old zero-caller `fetchTodoCausalTrace` (/todos/{id}/trace) export was removed; the live trace
    // client is the task-workspace module's fetchWorkspaceTaskTrace.
    expect((history as Record<string, unknown>).fetchTodoCausalTrace).toBeUndefined();
    expect(apiMock).not.toHaveBeenCalledWith(expect.stringContaining("/trace"), expect.anything());
  });
});

describe("agent and space bindings migration", () => {
  it("calls the /tasks agents and spaces twins with owner headers", async () => {
    const todos = await import("./todos");
    apiMock.mockResolvedValue({ ok: true, linked: 1 });
    await todos.linkAgentToTodo("t1", "m1", "s1");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/agents/m1/s1", expect.objectContaining({
      method: "PUT", headers: { [MANAGER_HEADER]: expect.any(String) },
    }));
    await todos.unlinkAgentFromTodo("t1", "m1", "s1");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/agents/m1/s1", expect.objectContaining({ method: "DELETE" }));
    await todos.linkSpaceToTodo("t1", "m1", "proj space");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/spaces/m1/proj%20space", expect.objectContaining({ method: "PUT" }));
    await todos.unlinkSpaceFromTodo("t1", "m1", "proj space");
    expect(apiMock).toHaveBeenLastCalledWith("/tasks/t1/spaces/m1/proj%20space", expect.objectContaining({ method: "DELETE" }));
  });
});

describe("thread unbind migration", () => {
  it("uses the /tasks thread twin (hub owner-routed) without a manager header", async () => {
    const { unbindTodoThread } = await import("./todo-thread");
    apiMock.mockResolvedValue(undefined);
    await unbindTodoThread("t1");
    expect(apiMock).toHaveBeenCalledWith("/tasks/t1/thread", expect.objectContaining({ method: "DELETE" }));
  });
});
