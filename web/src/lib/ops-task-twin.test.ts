// W2-S5b: apiOpTaskTwin preserves one op id across the canonical /tasks attempt, the strict pre-handler N-1
// fallback to /todos, and gap retries. A handler refusal must never trigger the legacy replay.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { OP_HEADER, apiOpTaskTwin } from "./ops";

const OP = "0b6c1c9e-4f1a-4c3b-9d2e-7a5f8e1d2c3b";
type Call = [input: unknown, init?: RequestInit];

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function callOf(fetcher: ReturnType<typeof vi.fn>, index: number): Call {
  return fetcher.mock.calls[index] as unknown as Call;
}

beforeEach(() => vi.stubGlobal("localStorage", { getItem: () => "tok" }));
afterEach(() => vi.unstubAllGlobals());

describe("apiOpTaskTwin", () => {
  it("calls the tasks twin once with the stable op id", async () => {
    const fetcher = vi.fn(async () => jsonResponse({ outcome: "answered" }));
    vi.stubGlobal("fetch", fetcher);
    await apiOpTaskTwin("/tasks/t1/asks/a/answer", "/todos/t1/asks/a/answer", { method: "POST", opId: OP, json: { text: "hi" } });
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(String(callOf(fetcher, 0)[0])).toContain("/api/v1/tasks/t1/asks/a/answer");
    expect(new Headers(callOf(fetcher, 0)[1]?.headers).get(OP_HEADER)).toBe(OP);
  });

  it("repeats once at the legacy path on a strict pre-handler 404 with the same op id and body", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce(jsonResponse({ code: "not_found", error: "Not Found" }, 404))
      .mockResolvedValueOnce(jsonResponse({ outcome: "answered" }));
    vi.stubGlobal("fetch", fetcher);
    await apiOpTaskTwin("/tasks/t1/asks/a/answer", "/todos/t1/asks/a/answer", { method: "POST", opId: OP, json: { text: "hi" } });
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(String(callOf(fetcher, 0)[0])).toContain("/tasks/t1/asks/a/answer");
    expect(String(callOf(fetcher, 1)[0])).toContain("/todos/t1/asks/a/answer");
    expect(new Headers(callOf(fetcher, 0)[1]?.headers).get(OP_HEADER)).toBe(OP);
    expect(new Headers(callOf(fetcher, 1)[1]?.headers).get(OP_HEADER)).toBe(OP);
    expect(JSON.parse(String(callOf(fetcher, 1)[1]?.body))).toEqual({ text: "hi" });
  });

  it("never falls back after a handler-level 404", async () => {
    const fetcher = vi.fn(async () => jsonResponse({ code: "ask_not_found", error: "ask not found" }, 404));
    vi.stubGlobal("fetch", fetcher);
    await expect(
      apiOpTaskTwin("/tasks/t1/asks/a/answer", "/todos/t1/asks/a/answer", { opId: OP }),
    ).rejects.toBeInstanceOf(ApiError);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(String(callOf(fetcher, 0)[0])).toContain("/tasks/t1/asks/a/answer");
  });
});
