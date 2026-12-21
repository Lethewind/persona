// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ensureTodo, getState, reset, subscribe, updateTodoCache } from "./store";
import { LOOKUP_CONCURRENCY, LOOKUP_REMEMBER_MS, lookUpTodo, resetTodoLookups } from "./todo-lookup";
import type { Todo } from "./todos";

describe("lookUpTodo", () => {
  let rowReads: string[] = [];
  // a to-do closed long after it was made: past the list's closed window, still on the hub
  const closedLong = { id: "todo_closed_long", title: "Closed long after it was made", done_at: "2026-12-15T10:00:00Z", done_by: "review", created_at: "2026-11-01T10:00:00Z", agents: [] };
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  const notFound = () => json({ error: "not found", code: "todo_not_found" }, 404);
  let rowAnswer: (id: string) => Response | Promise<Response> = notFound;
  const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

  // a start that failed and that its supervisor cancelled afterwards, stored before #5322 without a done_by: the hub's
  // window counts it closed (Todo.Cancelled, #24264), isClosedForHistory reads it open
  const cancelledFailedStart: Todo = {
    id: "todo_cancelled_start", title: "Failed to start, then cancelled", done_at: "2026-11-10T10:00:00Z", start_error: "the agent did not start",
    created_at: "2026-11-01T10:00:00Z", updated_at: "2026-11-10T10:05:00Z", agents: [],
    supervision: { supervisor: "main", state: "cancelled", reviews: [{ at: "2026-11-10T10:05:00Z", verdict: "cancelled" }] },
  };
  const drop = (id: string) => updateTodoCache(({ todos, olderClosedTodos }) => ({
    todos: todos.filter((x) => x.id !== id), olderClosedTodos: olderClosedTodos.filter((x) => x.id !== id),
  }));

  beforeEach(() => {
    reset();
    resetTodoLookups();
    rowReads = [];
    rowAnswer = notFound;
    vi.stubGlobal("localStorage", { getItem: () => "mock-token", setItem: () => {}, removeItem: () => {} });
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example").pathname;
      // W2-S5b: the canonical read is /api/v1/tasks/{id} (envelope { task }); the N-1 fallback is /todos/{id}
      // (envelope { todo }). The harness answers either prefix with the same row.
      const legacyMatch = path.match(/^\/api\/v1\/todos\/([^/]+)$/);
      const taskMatch = path.match(/^\/api\/v1\/tasks\/([^/]+)$/);
      if (legacyMatch || taskMatch) {
        const id = decodeURIComponent((legacyMatch ?? taskMatch)![1]!);
        rowReads.push(id);
        const response = await rowAnswer(id);
        // Adapt the legacy { todo } fixture envelope to the core { task } envelope on the tasks prefix.
        if (taskMatch && response.ok) {
          const body = await response.clone().json() as { todo?: unknown };
          return json({ task: body.todo }, response.status);
        }
        return response;
      }
      // the bounded list, caught up, without the rows these tests ask about
      if (path === "/api/v1/todos") return new Response(JSON.stringify({ todos: [], todo_write_seq: 5 }), { status: 200, headers: { "Content-Type": "application/json", "X-Persona-Todo-Write-Seq": "5" } });
      return json({});
    }));
  });

  afterEach(async () => {
    await settle();
    reset();
    resetTodoLookups();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("a 404 records the task gone, and a settled id is not asked again", async () => {
    lookUpTodo("todo_missing_a");
    lookUpTodo("todo_missing_a"); // one read while one is out
    await settle();
    expect(rowReads).toEqual(["todo_missing_a"]);
    expect(getState().todoGone.todo_missing_a).toBe(true);
    lookUpTodo("todo_missing_a");
    await settle();
    expect(rowReads).toEqual(["todo_missing_a"]);
  });

  it("brings in a closed row the list's closed window left out, and keeps it across the next list read", async () => {
    rowAnswer = () => json({ todo: closedLong });
    lookUpTodo(closedLong.id);
    await settle();
    expect(getState().todoGone[closedLong.id]).toBeUndefined();
    expect(getState().todos.find((x) => x.id === closedLong.id)?.title).toBe(closedLong.title);
    expect(getState().olderClosedTodos.map((x) => x.id)).toContain(closedLong.id);
    await ensureTodo("todo_missing_b", 5); // another full list read, which again has no closed rows
    await settle();
    expect(getState().todos.some((x) => x.id === closedLong.id)).toBe(true);
  });

  it("a failed read says nothing and is asked again on the next call", async () => {
    rowAnswer = () => json({ error: "unavailable" }, 503);
    lookUpTodo("todo_missing_a");
    await settle();
    expect(getState().todoGone.todo_missing_a).toBeUndefined();
    lookUpTodo("todo_missing_a");
    await settle();
    expect(rowReads).toEqual(["todo_missing_a", "todo_missing_a"]);
  });

  it("keeps a cancelled failed start, which the list's closed window leaves out, across the next list read", async () => {
    rowAnswer = () => json({ todo: cancelledFailedStart });
    lookUpTodo(cancelledFailedStart.id);
    await settle();
    expect(getState().todos.some((x) => x.id === cancelledFailedStart.id)).toBe(true);
    await ensureTodo("todo_missing_b", 5); // a full list read without it
    await settle();
    expect(getState().todos.some((x) => x.id === cancelledFailedStart.id)).toBe(true);
    lookUpTodo(cancelledFailedStart.id);
    await settle();
    expect(rowReads).toEqual([cancelledFailedStart.id]);
  });

  it("puts back a row read in the last minute without reading it again, and reads it once the minute is over", async () => {
    rowAnswer = () => json({ todo: closedLong });
    const now = vi.spyOn(Date, "now");
    now.mockReturnValue(Date.parse("2026-12-19T10:00:00Z"));
    lookUpTodo(closedLong.id);
    await settle();
    drop(closedLong.id);
    expect(getState().todos.some((x) => x.id === closedLong.id)).toBe(false);
    lookUpTodo(closedLong.id);
    await settle();
    expect(rowReads).toEqual([closedLong.id]);
    expect(getState().todos.some((x) => x.id === closedLong.id)).toBe(true);
    drop(closedLong.id);
    now.mockReturnValue(Date.parse("2026-12-19T10:00:00Z") + LOOKUP_REMEMBER_MS);
    lookUpTodo(closedLong.id);
    await settle();
    expect(rowReads).toEqual([closedLong.id, closedLong.id]);
  });

  it("falls back from /tasks/{id} to /todos/{id} once on a strict pre-handler route 404 (N-1 hub)", async () => {
    const paths: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example").pathname;
      if (path === "/api/v1/tasks/todo_legacy") {
        paths.push(path);
        // Exact hub route-miss shape for an unmatched mux pattern (jsonRouteErrors, standard English text).
        return json({ code: "not_found", error: "Not Found" }, 404);
      }
      if (path === "/api/v1/todos/todo_legacy") {
        paths.push(path);
        return json({ todo: { ...closedLong, id: "todo_legacy" } });
      }
      if (path === "/api/v1/todos") return new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } });
      return json({});
    }));
    lookUpTodo("todo_legacy");
    await settle();
    expect(paths).toEqual(["/api/v1/tasks/todo_legacy", "/api/v1/todos/todo_legacy"]);
    expect(getState().todos.some((x) => x.id === "todo_legacy")).toBe(true);
  });

  it("does not fall back when /tasks/{id} answers a handler-level task_not_found", async () => {
    const paths: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example").pathname;
      if (path === "/api/v1/tasks/todo_missing") {
        paths.push(path);
        return json({ code: "task_not_found", error: "task not found" }, 404);
      }
      if (path === "/api/v1/todos/todo_missing") paths.push(path);
      return json({});
    }));
    lookUpTodo("todo_missing");
    await settle();
    expect(paths).toEqual(["/api/v1/tasks/todo_missing"]);
    expect(getState().todoGone.todo_missing).toBe(true);
  });

  it("reads the rows asked for in one tick a few at a time and brings them in with one update", async () => {
    const ids = Array.from({ length: 10 }, (_, i) => `todo_old_${i}`);
    const waiting: (() => void)[] = [];
    let out = 0;
    let most = 0;
    rowAnswer = (id) => {
      out++;
      most = Math.max(most, out);
      return new Promise((resolve) => waiting.push(() => {
        out--;
        resolve(json({ todo: { ...closedLong, id } }));
      }));
    };
    const seen: unknown[] = [];
    const stop = subscribe(() => {
      const { todos } = getState();
      if (seen.at(-1) !== todos) seen.push(todos);
    });
    for (const id of ids) lookUpTodo(id);
    for (let i = 0; i < 20 && (rowReads.length < ids.length || waiting.length > 0); i++) {
      await settle();
      waiting.splice(0).forEach((answer) => answer());
      await settle();
    }
    stop();
    expect(rowReads).toEqual(ids);
    expect(most).toBe(LOOKUP_CONCURRENCY);
    expect(seen).toHaveLength(1);
    expect(ids.every((id) => getState().olderClosedTodos.some((x) => x.id === id))).toBe(true);
  });
});
