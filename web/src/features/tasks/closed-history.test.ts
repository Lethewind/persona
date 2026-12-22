import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getState, reset, updateTodoCache } from "../../lib/store";
import { closedHistoryError, loadOlderClosed } from "./closed-history";

const api = vi.hoisted(() => vi.fn<(path: string, init?: RequestInit) => Promise<unknown>>());
vi.mock("../../lib/api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/api")>()),
  api,
}));

beforeEach(() => {
  reset();
  // The strict `/tasks?filter=closed` transport is capability-gated; advertise the contract for these tests.
  getState().features = ["tasks_contracts_v1"];
  api.mockReset();
});

afterEach(() => reset());

describe("closed to-do history (strict /tasks domain)", () => {
  it("keeps each manager's error until that manager's page succeeds", async () => {
    updateTodoCache(() => ({ closedCursors: {
      a: { has_more: true, next_cursor: "a-1" },
      b: { has_more: true, next_cursor: "b-1" },
    } }));
    api.mockRejectedValueOnce(new Error("First manager unavailable"));
    api.mockRejectedValueOnce(new Error("Second manager unavailable"));
    api.mockResolvedValueOnce({ tasks: [], next_cursor: undefined });

    await loadOlderClosed();
    expect(closedHistoryError(getState(), "a")).toBe("First manager unavailable");
    expect(closedHistoryError(getState(), "b")).toBe("Second manager unavailable");

    await loadOlderClosed("b");
    expect(closedHistoryError(getState(), "a")).toBe("First manager unavailable");
    expect(closedHistoryError(getState(), "b")).toBeNull();
    // Every non-session page now reads the Core closed domain with the manager header.
    const paths = api.mock.calls.map(([path]) => path);
    expect(paths.every((p) => p.startsWith("/tasks?filter=closed&"))).toBe(true);
    expect(api.mock.calls.map(([, init]) => new Headers(init?.headers).get("X-Persona-Manager"))).toEqual(["a", "b", "b"]);
  });

  it("associates a failure with the cursor reached after skipping an empty page", async () => {
    updateTodoCache(() => ({ closedCursors: { a: { has_more: true, next_cursor: "a-1" } } }));
    api.mockResolvedValueOnce({ tasks: [], next_cursor: "a-2" });
    api.mockRejectedValueOnce(new Error("Page unavailable"));

    await loadOlderClosed("a");

    expect(getState().closedCursors.a).toEqual({ has_more: true, next_cursor: "a-2" });
    expect(closedHistoryError(getState(), "a")).toBe("Page unavailable");
    expect(api.mock.calls[0][0]).toContain("filter=closed");
    expect(api.mock.calls[0][0]).toContain("cursor=a-1");
  });

  it("maps closed task summaries into the cache and advances the opaque cursor", async () => {
    updateTodoCache(() => ({ closedCursors: { a: { has_more: true, next_cursor: "a-1" } } }));
    api.mockResolvedValueOnce({
      tasks: [
        { id: "todo_done", title: "Done", phase: "done", updated_at: "2026-12-01T00:00:00Z", done_at: "2026-12-01T00:00:00Z" },
        { id: "todo_open", title: "Open", phase: "working", updated_at: "2026-12-02T00:00:00Z" },
      ],
      next_cursor: "a-2",
    });

    await loadOlderClosed("a");

    const ids = getState().todos.map((t) => t.id);
    expect(ids).toContain("todo_done");
    // Only closed rows join the history cache.
    expect(getState().olderClosedTodos.map((t) => t.id)).toContain("todo_done");
    expect(getState().olderClosedTodos.map((t) => t.id)).not.toContain("todo_open");
    expect(getState().closedCursors.a).toEqual({ has_more: true, next_cursor: "a-2" });
  });
});
