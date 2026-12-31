// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import type { TaskPlan } from "../../lib/feed";
import { defaultManager } from "../../lib/manager-choice";
import { waitName } from "../../lib/state-labels";
import { refreshTodos, reset } from "../../lib/store";
import { TODO_STATUS_INFO, type Todo } from "../../lib/todos";
import { pillClass } from "../../ui/atoms";
import { ConversationTasksPanel } from "../chat/ConversationTasksPanel";
import { taskStateLook } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const at = "2026-12-01T01:00:00Z";
const conversation = "c1";

function makeTodo(overrides: Partial<Todo> & { id: string; title: string }): Todo {
  return { created_at: at, updated_at: at, origin: conversation, ...overrides };
}

describe("conversation tasks draw the trays' row (#24888)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    localStorage.clear();
    reset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  async function serveTodos(todos: Todo[]) {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ todos }), { status: 200, headers: { "Content-Type": "application/json" } })));
    await refreshTodos();
  }

  it("draws the side panel's tasks as the same row, with no box and no Agent link of its own", async () => {
    await serveTodos([makeTodo({ id: "t-panel", title: "Collect the week's receipts" })]);
    await act(async () => root.render(<ConversationTasksPanel sid={conversation} manager={defaultManager()} onClose={() => undefined} />));
    const row = host.querySelector<HTMLElement>('[data-conversation-task="t-panel"]')!;
    expect(row).not.toBeNull();
    expect(row.querySelector(".text-sm.font-semibold")?.textContent).toBe("Collect the week's receipts");
    expect(row.querySelector("[data-task-mark]")).not.toBeNull();
    expect(row.querySelector("[data-task-status]")?.textContent?.trim()).not.toBe("");
    // the boxed row and its underlined title are gone; the row opens the task, whose panel is that Agent's own chat
    expect(host.querySelector(".rounded-control.bg-field.p-3")).toBeNull();
    expect(host.querySelector("button.hover\\:underline")).toBeNull();
    expect(host.textContent).not.toContain("Agent");
  });

  it("turns a mark only while an Agent is being started, and says so in the same words as the trays", async () => {
    const wait = { kind: "todo_handoff", waiting_on: "Book the venue" } as Todo["wait"];
    await serveTodos([
      makeTodo({ id: "t-rest", title: "Book the venue" }),
      makeTodo({ id: "t-wait", title: "Send the invitations", plan_id: "p1", wait }),
      makeTodo({ id: "t-start", title: "Compare three caterers", plan_id: "p1" }),
    ]);
    await act(async () => root.render(<ConversationTasksPanel sid={conversation} manager={defaultManager()} onClose={() => undefined} />));
    const drawn = (id: string) => {
      const row = host.querySelector<HTMLElement>(`[data-conversation-task="${id}"]`)!;
      return [!!row.querySelector("[data-shape='arc']"), row.querySelector("[data-task-status]")!.textContent];
    };
    expect(drawn("t-rest")).toEqual([false, TODO_STATUS_INFO.not_started.label]);
    expect(drawn("t-wait")).toEqual([false, waitName("todo_handoff")]);
    expect(drawn("t-start")).toEqual([true, t("assistant-tasks.status_starting")]);
  });

  it("takes a start from what the hub says of the task, not from the plan that once made it", async () => {
    const view = (phase: string, section: string, reason: string) => ({ phase, section, reason, rank: 0 }) as Todo["view"];
    await serveTodos([
      makeTodo({ id: "t-someday", title: "Repaint the fence", plan_id: "p1", view: view("someday", "someday", "deferred") }),
      makeTodo({ id: "t-over", title: "Collect the quotes", plan_id: "p1", view: view("todo", "todo", "rest") }),
      makeTodo({ id: "t-told", title: "Compare three caterers", view: view("working", "working", "starting") }),
    ]);
    await act(async () => root.render(<ConversationTasksPanel sid={conversation} manager={defaultManager()} onClose={() => undefined} />));
    const drawn = (id: string) => {
      const row = host.querySelector<HTMLElement>(`[data-conversation-task="${id}"]`)!;
      return [!!row.querySelector("[data-shape='arc']"), row.querySelector("[data-task-status]")!.textContent];
    };
    expect(drawn("t-someday")).toEqual([false, TODO_STATUS_INFO.not_started.label]);
    expect(drawn("t-over")).toEqual([false, TODO_STATUS_INFO.not_started.label]);
    expect(drawn("t-told")).toEqual([true, t("assistant-tasks.status_starting")]);
  });

  it("takes an idle Core task at its word, whatever plan still names it", () => {
    // a Core row carries no view; one put off to Someday is idle with no reason, one never handed out says so
    const plans = { p1: { id: "p1", conversation, created_at: at, state: "started", tasks: [{ title: "Repaint the fence", prompt: "", machine: "m", cwd: "/demo", todo_id: "core" }] } } as unknown as Record<string, TaskPlan>;
    const look = (idle?: Todo["idle"]) => taskStateLook(makeTodo({ id: "core", title: "Repaint the fence", phase: "idle", idle }), "not_started", () => undefined, plans);
    for (const idle of [undefined, { reason: "not_started" as const }]) {
      expect(look(idle).label).toBe(TODO_STATUS_INFO.not_started.label);
      expect(look(idle).starting).toBeUndefined();
    }
  });

  it("builds every status pill from the shared one, outlined labels included", () => {
    // the filled default a state uses, and the outline a label that names something else uses: one shape, one size
    expect(pillClass()).toContain("rounded-full");
    expect(pillClass()).toContain("text-submeta"); // 11 px, the floor (#51485)
    expect(pillClass({ tone: "outline" })).toContain("border border-line");
    // an outline pill takes its colour from what it says (an archived conversation is dimmer), so it carries none
    expect(pillClass({ tone: "outline" })).not.toContain("text-ink-2");
  });
});
