// W2-S5c: fetchTodoMergeTrain tries the task-workspace module twin first; confirmTodoCreate's image-rollback
// DELETE tries /tasks/{id} first. Both allow exactly one strict pre-handler-only fallback to the legacy path.
// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "./api";
import { confirmTodoCreate, fetchTodoMergeTrain, type Todo } from "./todos";

function json(body: unknown, status = 200, contentType = "application/json") {
  return new Response(typeof body === "string" ? body : JSON.stringify(body), {
    status,
    headers: { "Content-Type": contentType },
  });
}

const routeMiss404 = () => json({ code: "not_found", error: "Not Found" }, 404);

function pathsOf(fetchMock: ReturnType<typeof vi.fn>): string[] {
  return fetchMock.mock.calls.map(([input]) => new URL(String(input), "http://hub.example").pathname);
}

beforeEach(() => {
  setToken("synthetic-token");
});

afterEach(() => {
  vi.unstubAllGlobals();
  setToken("");
});

describe("fetchTodoMergeTrain twin", () => {
  const snapshot = { repos: [{ repo_key: "r", queue: [] }], by_todo: { t1: { repo_key: "r", position: 1 } } };

  it("reads /modules/task-workspace/mergetrain first", async () => {
    const fetchMock = vi.fn(async () => json(snapshot));
    vi.stubGlobal("fetch", fetchMock);
    const out = await fetchTodoMergeTrain();
    expect(pathsOf(fetchMock)[0]).toBe("/api/v1/modules/task-workspace/mergetrain");
    expect(out.repos).toHaveLength(1);
  });

  it("falls back to /todos/mergetrain once on a strict pre-handler 404", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(routeMiss404()).mockResolvedValueOnce(json(snapshot));
    vi.stubGlobal("fetch", fetchMock);
    await expect(fetchTodoMergeTrain(new AbortController().signal)).resolves.toMatchObject({ repos: [{ repo_key: "r" }] });
    expect(pathsOf(fetchMock)).toEqual([
      "/api/v1/modules/task-workspace/mergetrain",
      "/api/v1/todos/mergetrain",
    ]);
  });

  it("does not replay a handler 404 with a business code", async () => {
    const fetchMock = vi.fn(async () => json({ code: "mergetrain_unavailable", error: "snapshot unavailable" }, 404));
    vi.stubGlobal("fetch", fetchMock);
    await expect(fetchTodoMergeTrain()).rejects.toBeTruthy();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});

describe("confirmTodoCreate image rollback delete twin", () => {
  const image = { id: "img-1", mime: "image/png", data: "AAAA" };
  const created: Todo = { id: "todo-img", title: "with image", created_at: "2026-12-21T00:00:00Z", updated_at: "2026-12-21T00:00:00Z", agents: [] };

  it("deletes through /tasks/{id} first when images were not persisted", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "DELETE") return json({ ok: true });
      return json({ todo: created });
    });
    vi.stubGlobal("fetch", fetchMock);
    await expect(
      confirmTodoCreate({ todo: created }, [image], { headers: { "X-Test": "1" } }),
    ).rejects.toThrow();
    const deleteCalls = fetchMock.mock.calls.filter(([, init]) => init?.method === "DELETE");
    expect(deleteCalls).toHaveLength(1);
    expect(new URL(String(deleteCalls[0]![0]), "http://hub.example").pathname).toBe("/api/v1/tasks/todo-img");
    expect(new Headers(deleteCalls[0]![1]?.headers).get("X-Test")).toBe("1");
  });

  it("falls back to DELETE /todos/{id} once on a pre-handler route absence", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://hub.example").pathname;
      if (init?.method === "DELETE") {
        if (path === "/api/v1/tasks/todo-img") return routeMiss404();
        return json({ ok: true });
      }
      return json({ todo: created });
    });
    vi.stubGlobal("fetch", fetchMock);
    await expect(confirmTodoCreate({ todo: created }, [image], {})).rejects.toThrow();
    const deletePaths = fetchMock.mock.calls
      .filter(([, init]) => init?.method === "DELETE")
      .map(([input]) => new URL(String(input), "http://hub.example").pathname);
    expect(deletePaths).toEqual(["/api/v1/tasks/todo-img", "/api/v1/todos/todo-img"]);
  });

  it("does not replay the delete after a handler refusal and reports cleanup failure", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "DELETE") return json({ code: "todo_not_found", error: "todo not found" }, 404);
      return json({ todo: created });
    });
    vi.stubGlobal("fetch", fetchMock);
    await expect(confirmTodoCreate({ todo: created }, [image], {})).rejects.toThrow();
    const deleteCalls = fetchMock.mock.calls.filter(([, init]) => init?.method === "DELETE");
    expect(deleteCalls).toHaveLength(1);
  });

  it("returns the todo unchanged when all images match", async () => {
    const storedImage = { id: "img-1", mime: "image/png", width: 1, height: 1, url: "/img" };
    const fetchMock = vi.fn(async () => json({ todo: { ...created, images: [storedImage] } }));
    vi.stubGlobal("fetch", fetchMock);
    const todo = await confirmTodoCreate({ todo: { ...created, images: [storedImage] } }, [image], {});
    expect(todo.id).toBe("todo-img");
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
