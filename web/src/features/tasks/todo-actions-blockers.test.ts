// W2-S5b: blocker helpers cut over to the canonical /tasks/{id}/gates twin with the strict pre-handler N-1
// fallback to /todos/{id}/blockers. Covers the core gate->blocker adaptation, the different request body field
// names, owner headers, one-shot fallback and the no-replay rule for handler refusals.
// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../lib/api", async (original) => {
  const actual = await original<typeof import("../../lib/api")>();
  return { ...actual, api: vi.fn() };
});

import { api, ApiError } from "../../lib/api";
import { MANAGER_HEADER, noteItemManager } from "../../lib/manager-choice";
import { addTodoExternalPRBlocker, cancelTodoBlocker } from "./todo-actions";

const apiMock = vi.mocked(api);

function route404(): ApiError {
  return new ApiError(404, "Not Found", { code: "not_found", error: "Not Found" });
}
function handler404(): ApiError {
  return new ApiError(404, "task not found", { code: "task_not_found", error: "task not found" });
}

beforeEach(() => {
  apiMock.mockReset();
  noteItemManager("/todos/t1", "release-manager");
});

describe("addTodoExternalPRBlocker", () => {
  it("POSTs the core gate body (target) to /tasks gates and adapts the gate reply", async () => {
    apiMock.mockResolvedValue({
      gate: {
        id: "g1", kind: "pr_merged", target: "https://example.com/pull/7", state: "active",
        target_title: "Fix", target_status: "open",
      },
    });
    const blocker = await addTodoExternalPRBlocker("t1", "  https://example.com/pull/7  ");
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0]?.[0]).toBe("/tasks/t1/gates");
    expect(apiMock.mock.calls[0]?.[1]).toMatchObject({
      method: "POST",
      json: { kind: "external_pr", target: "https://example.com/pull/7" },
      headers: { [MANAGER_HEADER]: "release-manager" },
    });
    expect(blocker).toMatchObject({
      id: "g1",
      kind: "external_pr",
      target_ref: "https://example.com/pull/7",
      state: "active",
      target_title: "Fix",
    });
  });

  it("falls back once to /todos blockers with target_ref and returns the legacy blocker", async () => {
    apiMock.mockRejectedValueOnce(route404()).mockResolvedValueOnce({
      blocker: { id: "b1", kind: "external_pr", target_ref: "pr", state: "active", attempts: 0 },
    });
    const blocker = await addTodoExternalPRBlocker("t1", "pr");
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[0]?.[0]).toBe("/tasks/t1/gates");
    expect(apiMock.mock.calls[0]?.[1]?.json).toEqual({ kind: "external_pr", target: "pr" });
    expect(apiMock.mock.calls[1]?.[0]).toBe("/todos/t1/blockers");
    expect(apiMock.mock.calls[1]?.[1]?.json).toEqual({ kind: "external_pr", target_ref: "pr" });
    expect(blocker.id).toBe("b1");
  });

  it("does not replay after a handler-level 404", async () => {
    apiMock.mockRejectedValue(handler404());
    await expect(addTodoExternalPRBlocker("t1", "pr")).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0]?.[0]).toBe("/tasks/t1/gates");
  });
});

describe("cancelTodoBlocker", () => {
  it("DELETEs the canonical gate path first with the owner header", async () => {
    apiMock.mockResolvedValue({ ok: true });
    await cancelTodoBlocker("t1", "g1");
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0]?.[0]).toBe("/tasks/t1/gates/g1");
    expect(apiMock.mock.calls[0]?.[1]).toMatchObject({ method: "DELETE", headers: { [MANAGER_HEADER]: "release-manager" } });
  });

  it("falls back to the legacy blocker path once on a pre-handler 404", async () => {
    apiMock.mockRejectedValueOnce(route404()).mockResolvedValueOnce({ ok: true });
    await cancelTodoBlocker("t1", "b1");
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(apiMock.mock.calls[1]?.[0]).toBe("/todos/t1/blockers/b1");
  });

  it("never replays a DELETE after a handler refusal", async () => {
    apiMock.mockRejectedValue(handler404());
    await expect(cancelTodoBlocker("t1", "b1")).rejects.toBeInstanceOf(ApiError);
    expect(apiMock).toHaveBeenCalledTimes(1);
  });
});
