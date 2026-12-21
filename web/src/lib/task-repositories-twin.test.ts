// W2-S5b: per-task repository association reads/writes try the confirmed task-workspace module twin first and fall
// back to /todos/{id}/repositories once on a strict pre-handler route absence.
// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "./api";
import { loadTaskRepositories, repositoryRequestContext, saveTaskRepositories, type TaskRepositorySet } from "./task-repositories";

type Call = [input: unknown, init?: RequestInit];

const identity = { provider: "github", instance_url: "https://github.com", path: "example/web", canonical_url: "https://github.com/example/web" };
const setBody: TaskRepositorySet = {
  schema_version: 1,
  manager: "assistant",
  todo_id: "t1",
  revision: 1,
  repositories: [{
    repo_id: "web",
    requested_ref: { kind: "default" },
    source_snapshot: { identity, clone_url: identity.canonical_url, catalog_revision: 4, transport_origin: "canonical_default" },
    links: [],
  }],
};

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

function callOf(fetchMock: ReturnType<typeof vi.fn>, index: number): Call {
  return fetchMock.mock.calls[index] as unknown as Call;
}

afterEach(() => {
  vi.unstubAllGlobals();
  setToken("");
});

describe("task repository route twin", () => {
  it("reads the module twin path first with the manager header", async () => {
    setToken("synthetic-token");
    const fetchMock = vi.fn(async () => json(setBody));
    vi.stubGlobal("fetch", fetchMock);
    const context = repositoryRequestContext("assistant", credentialOwner(), () => true);
    await loadTaskRepositories(context, "t1");
    expect(String(callOf(fetchMock, 0)[0])).toContain("/api/v1/modules/task-workspace/tasks/t1/repositories");
    expect(new Headers(callOf(fetchMock, 0)[1]?.headers).get("X-Persona-Manager")).toBe("assistant");
  });

  it("falls back to /todos once on a strict route-miss 404 and keeps the reply", async () => {
    setToken("synthetic-token");
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(json({ code: "not_found", error: "Not Found" }, 404))
      .mockResolvedValueOnce(json(setBody));
    vi.stubGlobal("fetch", fetchMock);
    const context = repositoryRequestContext("assistant", credentialOwner(), () => true);
    await expect(loadTaskRepositories(context, "t1")).resolves.toEqual(setBody);
    expect([String(callOf(fetchMock, 0)[0]), String(callOf(fetchMock, 1)[0])]).toEqual([
      expect.stringContaining("/modules/task-workspace/tasks/t1/repositories"),
      expect.stringContaining("/todos/t1/repositories"),
    ]);
  });

  it("never falls back after a handler-level task_repositories_not_found", async () => {
    setToken("synthetic-token");
    const fetchMock = vi.fn(async () => json({ code: "task_repositories_not_found", error: "missing" }, 404));
    vi.stubGlobal("fetch", fetchMock);
    const context = repositoryRequestContext("assistant", credentialOwner(), () => true);
    await expect(loadTaskRepositories(context, "t1")).rejects.toThrow();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("PUTs the module twin first and falls back for the save", async () => {
    setToken("synthetic-token");
    const saved = { ...setBody, revision: 2 };
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(json({ code: "not_found", error: "Not Found" }, 404))
      .mockResolvedValueOnce(json(saved));
    vi.stubGlobal("fetch", fetchMock);
    const context = repositoryRequestContext("assistant", credentialOwner(), () => true);
    await expect(saveTaskRepositories(context, "t1", 1, 4, [])).resolves.toEqual(saved);
    expect(callOf(fetchMock, 1)[1]?.method).toBe("PUT");
    expect(JSON.parse(String(callOf(fetchMock, 1)[1]?.body)).expected_revision).toBe(1);
  });
});
