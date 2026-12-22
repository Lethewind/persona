// W2-S5c: the three task-scoped workspace naming routes try the Wave 0 S3 task-workspace module twins first and
// fall back to the legacy /todos paths once on a strict pre-handler route absence. The manager-wide /assistant
// naming routes are untouched.
// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "./api";
import { repositoryRequestContext } from "./task-repositories";
import { loadWorkspaceRules, previewWorkspaceNaming, saveWorkspaceRules } from "./workspace-naming";

function json(body: unknown, status = 200, contentType = "application/json") {
  return new Response(typeof body === "string" ? body : JSON.stringify(body), {
    status,
    headers: { "Content-Type": contentType },
  });
}

/** Exact hub jsonRouteErrors shape for an unmatched mux pattern (English standard text). */
const routeMiss404 = () => json({ code: "not_found", error: "Not Found" }, 404);
const methodNotAllowed405 = () => json({ code: "method_not_allowed", error: "Method Not Allowed" }, 405);
const notImplemented501 = () => json("not implemented", 501, "text/plain");

function pathsOf(fetchMock: ReturnType<typeof vi.fn>): string[] {
  return fetchMock.mock.calls.map(([input]) => new URL(String(input), "http://hub.example").pathname);
}

function context() {
  return repositoryRequestContext("assistant", credentialOwner(), () => true);
}

const ruleRecord = { todo_id: "t1", revision: 3, workspace_rules: { base_directory: "/tasks" } };
const previewBody = { status: "complete" as const, diagnostics: [], plan: {
  version: "workspace-naming/v1", digest: "d", base_path: "/home/u/ws", root_path: "/home/u/ws/t1", task_slug: "t1",
  node: { home: "/home/u" },
  source: { manager: "assistant", todo_id: "t1", title: "T", machine_id: "box", planned_at: "2026-12-21T00:00:00Z", timezone: "UTC", rules: {}, layout: "root", repository_snapshot: { repos: [] } },
  repositories: [],
} };
const previewInput = { machine_id: "box", layout: "root" as const, selected_repo_ids: [] as string[], workspace_rules: { base_directory: null, task_directory_template: null, branch_template: null } };

beforeEach(() => {
  setToken("synthetic-token");
});

afterEach(() => {
  vi.unstubAllGlobals();
  setToken("");
});

describe("workspace rules twin", () => {
  it("loads the module twin path first with the manager header", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => json(ruleRecord));
    vi.stubGlobal("fetch", fetchMock);
    await loadWorkspaceRules(context(), "t1");
    expect(pathsOf(fetchMock)[0]).toBe("/api/v1/modules/task-workspace/tasks/t1/workspace-rules");
    const init = fetchMock.mock.calls[0]![1]!;
    expect(new Headers(init.headers).get("X-Persona-Manager")).toBe("assistant");
  });

  it("falls back to /todos once on a pre-handler 404, 405 or non-JSON 501", async () => {
    for (const miss of [routeMiss404(), methodNotAllowed405(), notImplemented501()]) {
      const fetchMock = vi.fn().mockResolvedValueOnce(miss).mockResolvedValueOnce(json(ruleRecord));
      vi.stubGlobal("fetch", fetchMock);
      await expect(loadWorkspaceRules(context(), "t1")).resolves.toEqual(ruleRecord);
      expect(pathsOf(fetchMock)).toEqual([
        "/api/v1/modules/task-workspace/tasks/t1/workspace-rules",
        "/api/v1/todos/t1/workspace-rules",
      ]);
      vi.unstubAllGlobals();
    }
  });

  it.each([
    ["handler business 404", () => json({ code: "task_not_found", error: "task not found" }, 404)],
    ["handler 400", () => json({ code: "workspace_naming_path_invalid", error: "invalid" }, 400)],
    ["handler 500", () => json({ error: "boom" }, 500)],
  ])("does not replay after a %s", async (_label, answer) => {
    const fetchMock = vi.fn(async () => answer());
    vi.stubGlobal("fetch", fetchMock);
    await expect(loadWorkspaceRules(context(), "t1")).rejects.toBeTruthy();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(pathsOf(fetchMock)[0]).toBe("/api/v1/modules/task-workspace/tasks/t1/workspace-rules");
  });

  it("saves via the module twin PUT first and falls back once on route absence", async () => {
    const saved = { ...ruleRecord, revision: 4 };
    const fetchMock = vi.fn().mockResolvedValueOnce(routeMiss404()).mockResolvedValueOnce(json(saved));
    vi.stubGlobal("fetch", fetchMock);
    await expect(saveWorkspaceRules(context(), "t1", 3, { base_directory: "/tasks" })).resolves.toEqual(saved);
    expect(pathsOf(fetchMock)).toEqual([
      "/api/v1/modules/task-workspace/tasks/t1/workspace-rules",
      "/api/v1/todos/t1/workspace-rules",
    ]);
    const firstInit = fetchMock.mock.calls[0]![1] as RequestInit;
    expect(firstInit.method).toBe("PUT");
    expect(JSON.parse(firstInit.body as string)).toMatchObject({ expected_revision: 3 });
  });
});

describe("workspace naming preview twin", () => {
  it("posts to the module twin preview first and falls back once", async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(routeMiss404()).mockResolvedValueOnce(json(previewBody));
    vi.stubGlobal("fetch", fetchMock);
    await expect(previewWorkspaceNaming(context(), "t1", previewInput)).resolves.toEqual(previewBody);
    expect(pathsOf(fetchMock)).toEqual([
      "/api/v1/modules/task-workspace/tasks/t1/workspace-naming/preview",
      "/api/v1/todos/t1/workspace-naming/preview",
    ]);
  });

  it("never replays a handler 409 business refusal", async () => {
    const fetchMock = vi.fn(async () => json({ code: "workspace_naming_conflict", error: "revision conflict" }, 409));
    vi.stubGlobal("fetch", fetchMock);
    await expect(previewWorkspaceNaming(context(), "t1", previewInput)).rejects.toBeTruthy();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(pathsOf(fetchMock)[0]).toBe("/api/v1/modules/task-workspace/tasks/t1/workspace-naming/preview");
  });
});

describe("manager-wide naming without a todo id stays on /assistant", () => {
  it("loads/saves /assistant and previews /assistant/workspace-naming/preview only", async () => {
    const assistantSettings = { manager: "assistant", workspace_naming_version: "workspace-naming/v1", workspace_rules: {} };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://hub.example").pathname;
      if (path.endsWith("/assistant/workspace-naming/preview")) return json(previewBody);
      return json(assistantSettings);
    });
    vi.stubGlobal("fetch", fetchMock);

    await saveWorkspaceRules(context(), undefined, 0, {});
    await previewWorkspaceNaming(context(), undefined, previewInput);

    const paths = pathsOf(fetchMock);
    expect(paths).toContain("/api/v1/assistant");
    expect(paths).toContain("/api/v1/assistant/workspace-naming/preview");
    expect(paths.some((p) => p.includes("/modules/task-workspace/"))).toBe(false);
    expect(paths.some((p) => p.startsWith("/api/v1/todos/"))).toBe(false);
  });
});
