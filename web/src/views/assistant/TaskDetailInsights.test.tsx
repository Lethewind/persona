// @vitest-environment jsdom
// Second-step detail enhancements: real dispatch advice records, event reason summaries, per-attempt/net headline
// tokens and the deep link to the original task. Old hubs without advice keep the quiet unavailable note.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const detailPayload = vi.hoisted(() => ({ current: null as unknown }));

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  return {
    ...real,
    api: (path: string) => {
      if (path.startsWith("/usage/task-outcomes/detail")) {
        return Promise.resolve({ usage: detailPayload.current });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    },
  };
});

import { TaskDetailBody } from "./TaskDetailDialog";

let root: Root;
let host: HTMLDivElement;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  globalThis.ResizeObserver ??= class { observe() {} disconnect() {} unobserve() {} } as unknown as typeof ResizeObserver;
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function renderDetail(payload: unknown) {
  detailPayload.current = payload;
  await act(async () => {
    root.render(<TaskDetailBody todoId="t_1" days={1} />);
  });
  await vi.waitFor(() => expect(host.querySelector("[data-task-detail]")).not.toBeNull());
}

describe("TaskDetailBody advice and reason summaries", () => {
  it("renders real shadow advice with suggested vs actual model and reason", async () => {
    await renderDetail({
      todo_id: "t_1",
      task: { todo_id: "t_1", title: "T", tokens: { in: 100, out: 50 } },
      attempts: [],
      requests: [],
      events: [],
      advice: [{
        at: "2026-12-16T03:00:00Z", mode: "shadow", tier: "core",
        suggested_model: "gemini-4-neon-xhigh", actual_model: "agy-neon-medium",
        reason: "complex architecture", matched: false,
      }],
    });
    const list = host.querySelector("[data-advice-list]");
    expect(list).not.toBeNull();
    expect(host.querySelectorAll("[data-advice]")).toHaveLength(1);
    expect(host.querySelector("[data-advice-mode]")?.textContent).toContain("影子");
    expect(host.querySelector("[data-advice-match]")?.textContent).toContain("不一致");
    expect(host.textContent).toContain("gemini-4-neon-xhigh");
    expect(host.textContent).toContain("agy-neon-medium");
    expect(host.querySelector("[data-advice-reason]")?.textContent).toBe("complex architecture");
    // Real advice replaces the unavailable note entirely.
    expect(host.querySelector("[data-dispatch-advice-note]")).toBeNull();
  });

  it("renders the event reason summary with round and model transition", async () => {
    await renderDetail({
      todo_id: "t_1",
      task: { todo_id: "t_1", title: "T" },
      attempts: [],
      requests: [],
      events: [{
        at: "2026-12-16T03:10:00Z", kind: "upgrade",
        detail: {
          summary: "escalate for complexity", round: 2,
          from_model: "relay/model_api/seed-serving-dev-test-20261128",
          to_model: "gemini-4-neon-xhigh",
        },
      }],
    });
    const row = host.querySelector("[data-event=upgrade]");
    const summary = row?.querySelector("[data-event-summary]");
    expect(summary).not.toBeNull();
    const text = summary?.textContent ?? "";
    expect(text).toContain("escalate for complexity");
    expect(text).toContain("轮次 2");
    expect(text).toContain("seed-serving-dev");
    expect(text).toContain("gemini-4-neon-xhigh");
    // Full technical id stays out of the compact line (short name only).
    expect(text).not.toContain("relay/model_api");
  });

  it("does not fabricate a summary line when the event detail has no safe fields", async () => {
    await renderDetail({
      todo_id: "t_1",
      task: { todo_id: "t_1", title: "T" },
      attempts: [],
      requests: [],
      events: [{ at: "2026-12-16T03:10:00Z", kind: "retry", detail: { internal: "x" } }],
    });
    expect(host.querySelector("[data-event-summary]")).toBeNull();
    expect(host.querySelector("[data-event=retry]")?.textContent).toContain("重试");
  });

  it("shows net-new tokens as the primary attempt and header figure with total hint", async () => {
    await renderDetail({
      todo_id: "t_1",
      task: { todo_id: "t_1", title: "T", tokens: { in: 12000, cache_read: 90000, cache_write: 2000, out: 4000 } },
      attempts: [{
        attempt_id: "a_1", phase: "initial",
        tokens: { in: 1000, cache_read: 5000, cache_write: 100, out: 400 },
      }],
      requests: [{
        request_id: "r_1", tokens: { in: 200, cache_read: 800, out: 100 },
      }],
      events: [],
    });
    // Header net = 12000 + 2000 + 4000 = 18K, not the 108K four-kind total.
    const stacks = host.querySelectorAll("[data-token-stack]");
    expect(stacks.length).toBeGreaterThanOrEqual(2);
    const headerStack = stacks[0];
    expect(headerStack.textContent).toContain("18K");
    expect(headerStack.textContent).toContain("108K");
    // Attempt net = 1000 + 100 + 400 = 1.5K.
    const attemptStack = host.querySelector("[data-attempt] [data-token-stack]");
    expect(attemptStack?.querySelector("[data-net-tokens]")?.textContent).toContain("1.5K");
    // Request row shows net / total (net 300, total 1100).
    const reqRow = host.querySelector("[data-request=r_1]");
    expect(reqRow?.textContent).toContain("300");
    expect(reqRow?.textContent).toContain("1.1K");
  });

  it("shows the read-only /todos/<id> path (a clickable anchor would be a new governed control)", async () => {
    await renderDetail({
      todo_id: "todo-abc",
      task: { todo_id: "todo-abc", title: "T" },
      attempts: [],
      requests: [],
      events: [],
    });
    const path = host.querySelector("[data-open-task-path=todo-abc]");
    expect(path).not.toBeNull();
    expect(path?.textContent).toContain("/todos/todo-abc");
    expect(path?.textContent).toContain("原任务路径");
    // No unregistered anchor is rendered: Core UI Governance (#36134) must stay green.
    expect(host.querySelector("a[data-open-task-link]")).toBeNull();
  });
});
