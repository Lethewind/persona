// @vitest-environment jsdom
// End-to-end regression tests for conversation subtask status indicators in the web sidebar:
// - starting (hollow orange ring + light-orange count pill)
// - running (spinning orange arc + light-orange count pill)
// - needs_you priority (blue alert ring-dot + blue "等你 N" pill)
// - done/idle (no badge, resting gray dot)
// - parked/manual/waiting tasks stay quiet
// - own conversation working / unread / pending / error cues preserved
// - pointer hover & keyboard focus detail tooltips, long titles, menus, fold/expand, and i18n
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: query.includes("hover: hover") && query.includes("pointer: fine"),
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../i18n";
import { resetDirectionNames } from "../lib/direction-names";
import { refreshDirectionTree, resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { writeSidebarDerivedNav } from "../lib/labs";
import { refresh, refreshTodos, reset, upsertSession } from "../lib/store";
import type { Todo } from "../lib/todos";
import type { Interaction, Session } from "../lib/types";
import { SidebarRowHoverHost } from "./SidebarRowHover";
import { Sidebar } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-22T10:00:00Z";
const makeChat = (session_id: string, title: string, patch: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: AT,
  ...patch,
});

let host: HTMLDivElement;
let root: Root;
let chats: Session[];
let agentSessions: Session[];
let todos: Todo[];
let interactions: Interaction[];
let tree: DirectionTree;
let leaders: string[];

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const rowLink = (sid: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${sid}"]`)!;
const statusMark = (sid: string) => rowLink(sid).querySelector<HTMLElement>(".status-mark")!;
const subtaskBadge = (sid: string) => rowLink(sid).querySelector<HTMLElement>("[data-subtask-badge]");
const hoverCard = () => document.querySelector<HTMLElement>("[data-sidebar-row-hover-card]");

beforeEach(async () => {
  localStorage.clear();
  writeSidebarDerivedNav(false);
  await initI18n("zh-Hans");
  vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
  vi.setSystemTime(new Date("2026-12-22T10:02:00Z"));
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(() => ({
    top: 120, right: 264, bottom: 152, left: 0, width: 264, height: 32, x: 0, y: 120, toJSON() {},
  }));

  chats = [
    makeChat("main", "主对话"),
    makeChat("hide-list", "主对话任务隐藏列表"),
    makeChat("ux-dir", "Persona 体验优化方向"),
    makeChat("iter-dir", "Persona 迭代"),
    makeChat("idle-dir", "支持 mrap 下载"),
    makeChat("recent-1", "桌面端窗口快捷键整理"),
  ];
  leaders = ["hide-list", "ux-dir", "iter-dir", "idle-dir"];
  agentSessions = [];
  todos = [];
  interactions = [];
  tree = {
    directions: [
      { id: "hide-list", name: "主对话任务隐藏列表", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "ux-dir", name: "Persona 体验优化方向", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "iter-dir", name: "Persona 迭代", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "idle-dir", name: "支持 mrap 下载", counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
      { id: "main", name: "", secretary: true, counts: { working: 0, needs_you: 0, stuck: 0, review: 0 }, running: false, tasks: [] },
    ],
  };

  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    const path = new URL(url, "http://example.com").pathname;
    const data = path === "/api/v1/assistant"
      ? { machine_id: "hub", online: true, main: "main", leaders, conversations: chats }
      : path === "/api/v1/sessions"
        ? { sessions: [...chats, ...agentSessions] }
        : path === "/api/v1/todos"
          ? { todos }
          : path === "/api/v1/interactions"
            ? { interactions }
            : path === "/api/v1/machines"
              ? { machines: [{ id: "hub", name: "Hub", online: true }, { id: "mac", name: "Mac", online: true }] }
              : path === "/api/v1/assistant/directions/tree"
                ? tree
                : {};
    return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
  }));

  history.replaceState(null, "", "/persona/hide-list");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetDirectionNames();
  resetDirectionTree();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function renderSidebar(sid = "hide-list") {
  await act(async () => {
    await refresh();
    await refreshTodos();
  });
  act(() => root.render(
    <>
      <Sidebar route={{ name: "persona", sid }} onSearch={() => {}} onNewAgent={() => {}} />
      <SidebarRowHoverHost />
    </>,
  ));
  await flush();
}

describe("sidebar conversation subtask status indicators", () => {
  it("keeps progress without a second approval badge at the old home of a folded worker (#34324)", async () => {
    const worker = { machine_id: "mac", session_id: "worker" };
    todos = [{
      id: "release", title: "Review the release", origin: "ux-dir", quiet: true, phase: "pending_review",
      created_at: AT, updated_at: AT, agents: [{ ...worker, linked_at: AT }],
      supervision: { supervisor: "iter-dir", state: "user_check" }, delivery: { state: "pr", unblock: "user" },
    }];
    const approval: Interaction = { ...worker, id: "approval", kind: "permission", created_at: AT,
      folded_under: "ux-dir", folded_under_machine_id: "hub" };
    interactions = [approval];
    agentSessions = [{ ...worker, title: "Worker", cwd: "/work", state: "working", status: "working" }];
    tree.directions[1].tasks = [{ id: "release", title: "Review the release", state: "working", agents: [] }];
    await renderSidebar("ux-dir");
    expect(subtaskBadge("ux-dir")?.getAttribute("data-subtask-badge")).toBe("running");
    expect(subtaskBadge("iter-dir")?.getAttribute("data-subtask-badge")).toBe("needs_you");
    const pending = () => rowLink("ux-dir").querySelector(".rounded-full.text-status-needs-ink [aria-hidden=true]");
    expect(pending()).toBeNull();

    interactions = [approval, { ...approval, id: "question", kind: "question" }];
    await act(async () => refresh());
    expect(pending()?.textContent).toBe("1");
  });

  it.each(["needs_you", "future_phase"])("omits only routine folded cards during a briefing hold (%s, #39124)", async (phase) => {
    const worker = { machine_id: "hub", session_id: "worker" };
    todos = [{
      id: "decision", title: "Pick a date", origin: "ux-dir", quiet: true, phase: phase as Todo["phase"],
      created_at: AT, updated_at: AT, agents: [{ ...worker, linked_at: AT }],
      supervision: { supervisor: "ux-dir", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Pick a date", asked_at: AT, for_briefing: true },
    }];
    const permission: Interaction = { ...worker, id: "approval", kind: "permission", created_at: AT, folded_under: "ux-dir" };
    interactions = [permission];
    await renderSidebar("ux-dir");
    const pending = () => rowLink("ux-dir").querySelector(".rounded-full.text-status-needs-ink [aria-hidden=true]");
    expect(pending()).toBeNull();
    expect(rowLink("ux-dir").querySelector('[data-subtask-badge="needs_you"]')).toBeNull();
    interactions = [permission, { ...permission, id: "direct", kind: "question" },
      { ...permission, id: "escalation", delegate: { reason: "Review the release" } },
      { ...permission, id: "standalone", session_id: "other-worker" }];
    await act(async () => refresh());
    expect(pending()?.textContent).toBe("3");
  });

  it("shows orange hollow ring + light-orange count pill immediately when a subtask is starting (no longer a gray dot)", async () => {
    todos = [{
      id: "todo-start-1",
      title: "网页从对话打开任务时只显示详情",
      origin: "hide-list",
      plan_id: "plan-1",
      created_at: AT,
      updated_at: AT,
      view: { phase: "working", section: "working", reason: "starting", rank: 0 },
    }];
    tree.directions[0] = {
      id: "hide-list",
      name: "主对话任务隐藏列表",
      counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      running: false,
      tasks: [{ id: "todo-start-1", title: "网页从对话打开任务时只显示详情", state: "working", agents: [] }],
    };

    await renderSidebar("hide-list");

    const mark = statusMark("hide-list");
    expect(mark.getAttribute("data-shape")).toBe("ring");
    expect(mark.getAttribute("data-state")).toBe("starting");
    expect(mark.getAttribute("style")).toContain("var(--status-working)");

    const badge = subtaskBadge("hide-list");
    expect(badge).not.toBeNull();
    expect(badge!.getAttribute("data-subtask-badge")).toBe("starting");
    expect(badge!.textContent).toBe("1");
    expect(badge!.className).toContain("bg-field");
    expect(badge!.className).toContain("text-ink-2");
    expect(badge!.getAttribute("role")).toBe("group");
    expect(badge!.getAttribute("aria-label")).toBe(t("sidebar.subtask_starting_count", { count: 1 }));
    expect(badge!.getAttribute("title")).toBeNull();
    expect(badge!.className).not.toContain("bg-orange-tint");
    expect(badge!.className).not.toContain("text-orange");

    // Idle sibling stays a quiet gray dot with no badge.
    expect(statusMark("idle-dir").getAttribute("data-state")).toBe("idle");
    expect(subtaskBadge("idle-dir")).toBeNull();
  });

  it("transitions across starting -> running -> needs_you -> done with accurate counts and priority", async () => {
    todos = [
      {
        id: "t-1", title: "任务一", origin: "ux-dir", plan_id: "p1", created_at: AT, updated_at: AT,
        view: { phase: "working", section: "working", reason: "starting", rank: 0 },
      },
      {
        id: "t-2", title: "任务二", origin: "ux-dir", plan_id: "p1", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "mac", session_id: "s-2", linked_at: AT }],
      },
      {
        id: "t-3", title: "任务三", origin: "ux-dir", plan_id: "p1", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "mac", session_id: "s-3", linked_at: AT }],
      },
    ];
    agentSessions = [
      { machine_id: "mac", session_id: "s-2", title: "Worker 2", cwd: "/work", status: "working", state: "working" },
      { machine_id: "mac", session_id: "s-3", title: "Worker 3", cwd: "/work", status: "working", state: "working" },
    ];
    tree.directions[1] = {
      id: "ux-dir",
      name: "Persona 体验优化方向",
      counts: { working: 3, needs_you: 0, stuck: 0, review: 0 },
      running: true,
      tasks: [
        { id: "t-1", title: "任务一", state: "working", agents: [] },
        { id: "t-2", title: "任务二", state: "working", agents: [{ machine_id: "mac", session_id: "s-2", title: "Worker 2", state: "working" }] },
        { id: "t-3", title: "任务三", state: "working", agents: [{ machine_id: "mac", session_id: "s-3", title: "Worker 3", state: "working" }] },
      ],
    };

    await renderSidebar("ux-dir");

    // 2 running + 1 starting => neutral breathing activity pulse (subtaskRunning) + count 3.
    expect(statusMark("ux-dir").getAttribute("data-shape")).toBe("bg");
    expect(statusMark("ux-dir").getAttribute("data-state")).toBe("bg_working");
    expect(statusMark("ux-dir").getAttribute("style")).toContain("var(--ink-2)");
    expect(statusMark("ux-dir").getAttribute("aria-label")).toBe(t("lib-state-labels.background"));
    expect(subtaskBadge("ux-dir")?.getAttribute("data-subtask-badge")).toBe("running");
    expect(subtaskBadge("ux-dir")?.textContent).toBe("3");

    // Needs you takes priority over concurrent running tasks -> blue ring-dot + blue "等你 1" pill.
    interactions = [{ id: "ix-1", machine_id: "mac", session_id: "s-2", kind: "question", summary: "保留返回入口吗？" }];
    agentSessions[0] = { ...agentSessions[0], state: "needs_you", status: "blocked" };
    todos[1] = { ...todos[1], view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 } };
    tree.directions[1] = {
      ...tree.directions[1],
      counts: { working: 2, needs_you: 1, stuck: 0, review: 0 },
      tasks: [
        { id: "t-2", title: "任务二", state: "needs_you", agents: [{ machine_id: "mac", session_id: "s-2", title: "Worker 2", state: "needs_you" }] },
        { id: "t-3", title: "任务三", state: "working", agents: [{ machine_id: "mac", session_id: "s-3", title: "Worker 3", state: "working" }] },
        { id: "t-1", title: "任务一", state: "working", agents: [] },
      ],
    };
    await act(async () => {
      await refresh();
      await refreshTodos();
      await refreshDirectionTree();
    });
    await flush();

    expect(statusMark("ux-dir").getAttribute("data-shape")).toBe("alert");
    expect(statusMark("ux-dir").getAttribute("data-state")).toBe("needs_you");
    expect(subtaskBadge("ux-dir")?.getAttribute("data-subtask-badge")).toBe("needs_you");
    expect(subtaskBadge("ux-dir")?.textContent).toBe("等你 1");
    expect(subtaskBadge("ux-dir")?.className).toContain("text-status-needs-ink");

    // All subtasks finish -> badge removed, mark returns to gray idle dot.
    interactions = [];
    agentSessions = agentSessions.map((s) => ({ ...s, state: "idle", status: "idle" }));
    todos = todos.map((td) => ({ ...td, done_at: "2026-12-22T10:10:00Z", view: { phase: "done", section: "done", reason: "completed", rank: 0 } }));
    tree.directions[1] = {
      id: "ux-dir",
      name: "Persona 体验优化方向",
      counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
      running: false,
      tasks: [],
    };
    await act(async () => {
      await refresh();
      await refreshTodos();
      await refreshDirectionTree();
    });
    await flush();

    expect(statusMark("ux-dir").getAttribute("data-shape")).toBe("dot");
    expect(statusMark("ux-dir").getAttribute("data-state")).toBe("idle");
    expect(subtaskBadge("ux-dir")).toBeNull();
  });

  it("does not fake running/starting on parked or manual tasks, and preserves the conversation's own states", async () => {
    todos = [
      {
        id: "t-parked", title: "等外部 PR 合并", origin: "idle-dir", created_at: AT, updated_at: AT,
        supervision: { supervisor: "idle-dir", state: "parked" },
        view: { phase: "waiting", section: "waiting", reason: "pr_open", rank: 0 },
      },
      {
        id: "t-start-unread", title: "启动中任务", origin: "hide-list", plan_id: "p1", created_at: AT, updated_at: AT,
        view: { phase: "working", section: "working", reason: "starting", rank: 0 },
      },
    ];
    tree.directions[3] = {
      id: "idle-dir",
      name: "支持 mrap 下载",
      counts: { working: 0, needs_you: 0, stuck: 0, review: 0, waiting: 1 },
      running: false,
      tasks: [{ id: "t-parked", title: "等外部 PR 合并", state: "waiting", wait_kind: "pr_merge", agents: [] }],
    };
    chats[1] = makeChat("hide-list", "主对话任务隐藏列表", { state: "unread", status: "done" });

    await renderSidebar("idle-dir");

    // Parked task does NOT pretend to run or start.
    expect(statusMark("idle-dir").getAttribute("data-state")).toBe("idle");
    expect(subtaskBadge("idle-dir")).toBeNull();

    // Conversation's own unread mark is preserved while subtask count badge remains visible.
    expect(statusMark("hide-list").getAttribute("data-state")).toBe("unread");
    expect(subtaskBadge("hide-list")?.textContent).toBe("1");

    // Conversation's own working state takes precedence over subtask starting ring.
    act(() => upsertSession({ ...chats[1], state: "working", status: "working" }));
    await flush();
    expect(statusMark("hide-list").getAttribute("data-shape")).toBe("arc");
    expect(statusMark("hide-list").getAttribute("data-state")).toBe("working");
    expect(subtaskBadge("hide-list")?.textContent).toBe("1");
  });

  it("shows subtask details on pointer hover and keyboard focus, and preserves fold/menu/long-title ergonomics", async () => {
    const longTitle = "超长常驻对话标题用于验证侧栏省略号截断与徽标菜单互不重叠的完整视觉表现";
    chats[1] = makeChat("hide-list", longTitle);
    todos = [{
      id: "todo-start-1",
      title: "网页从对话打开任务时只显示详情",
      origin: "hide-list",
      plan_id: "plan-1",
      created_at: AT,
      updated_at: AT,
      view: { phase: "working", section: "working", reason: "starting", rank: 0 },
    }];
    tree.directions[0] = {
      id: "hide-list",
      name: longTitle,
      counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      running: false,
      tasks: [{ id: "todo-start-1", title: "网页从对话打开任务时只显示详情", state: "working", agents: [] }],
    };

    await renderSidebar("hide-list");
    const link = rowLink("hide-list");
    expect(link.querySelector(".truncate")?.textContent).toBe(longTitle);
    // Badge wrapper shifts left on hover/focus-within to avoid overlapping the ⋯ menu button.
    expect(subtaskBadge("hide-list")!.parentElement!.className).toContain("group-hover/row:mr-7");

    // Disclosure button expands & collapses direction tasks normally.
    const disclosure = host.querySelector<HTMLButtonElement>('[data-direction="hide-list"] button[aria-expanded]')!;
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");
    act(() => disclosure.click());
    await flush();
    expect(disclosure.getAttribute("aria-expanded")).toBe("true");
    act(() => disclosure.click());
    await flush();
    expect(disclosure.getAttribute("aria-expanded")).toBe("false");

    // Pointer hover reveals starting subtask details.
    act(() => link.dispatchEvent(new PointerEvent("pointerover", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
    await act(async () => { vi.advanceTimersByTime(250); });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(hoverCard()?.getAttribute("role")).toBe("tooltip");
    expect(hoverCard()?.textContent).toContain("网页从对话打开任务时只显示详情");
    expect(hoverCard()?.textContent).toContain(t("assistant-tasks.status_starting"));
    expect(hoverCard()?.querySelector('[data-shape="ring"][data-state="starting"]')).not.toBeNull();
    expect(link.getAttribute("aria-describedby")).toContain(hoverCard()!.id);

    // Dismiss via pointerout.
    act(() => link.dispatchEvent(new PointerEvent("pointerout", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
    expect(hoverCard()).toBeNull();

    // Keyboard focus reveals the exact same detail tooltip and blur dismisses it.
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true })));
    act(() => link.focus());
    await act(async () => { vi.advanceTimersByTime(250); });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(hoverCard()?.textContent).toContain("网页从对话打开任务时只显示详情");
    expect(hoverCard()?.textContent).toContain(t("assistant-tasks.status_starting"));

    act(() => link.blur());
    expect(hoverCard()).toBeNull();
  });

  it("shows a structured tooltip for running and deferred badges on hover/focus and opens the list on click", async () => {
    todos = [
      { id: "t-1", title: "任务一", origin: "ux-dir", plan_id: "p1", created_at: AT, updated_at: AT, view: { phase: "working", section: "working", reason: "starting", rank: 0 } },
      { id: "t-2", title: "任务二", origin: "ux-dir", plan_id: "p1", created_at: AT, updated_at: AT, agents: [{ machine_id: "mac", session_id: "s-2", linked_at: AT }] },
      { id: "t-3", title: "任务三", origin: "ux-dir", plan_id: "p1", created_at: AT, updated_at: AT, agents: [{ machine_id: "mac", session_id: "s-3", linked_at: AT }] },
      { id: "t-wait", title: "周报摘要整理", origin: "ux-dir", created_at: AT, updated_at: AT, ask: { outcome: "decide", verdict: "Pick later", asked_at: AT, for_briefing: true } as Todo["ask"], view: { phase: "needs_you", section: "needs_you", reason: "can_wait", can_wait: true, rank: 0 } },
    ];
    agentSessions = [
      { machine_id: "mac", session_id: "s-2", title: "Worker 2", cwd: "/work", status: "working", state: "working" },
      { machine_id: "mac", session_id: "s-3", title: "Worker 3", cwd: "/work", status: "working", state: "working" },
    ];
    tree.directions[1] = {
      id: "ux-dir",
      name: "Persona 体验优化方向",
      counts: { working: 3, needs_you: 0, stuck: 0, review: 0, can_wait: 1 },
      running: true,
      tasks: [
        { id: "t-1", title: "任务一", state: "working", agents: [] },
        { id: "t-2", title: "任务二", state: "working", agents: [{ machine_id: "mac", session_id: "s-2", title: "Worker 2", state: "working" }] },
        { id: "t-3", title: "任务三", state: "working", agents: [{ machine_id: "mac", session_id: "s-3", title: "Worker 3", state: "working" }] },
      ],
      deferred_tasks: [{ id: "t-wait", title: "周报摘要整理" }],
    };
    const { takeRunningTrayRequest } = await import("../lib/direct-waiting");
    await renderSidebar("ux-dir");
    const running = rowLink("ux-dir").querySelector<HTMLElement>('[data-subtask-badge="running"]')!;
    const deferred = rowLink("ux-dir").querySelector<HTMLElement>('[data-subtask-badge="deferred"]')!;
    expect(running).not.toBeNull();
    expect(deferred).not.toBeNull();
    expect(running.getAttribute("role")).toBe("group");
    expect(deferred.getAttribute("role")).toBe("group");
    expect(deferred.getAttribute("aria-label")).toBe(`${t("assistant-tasks.tray_can_wait")} 1`);
    expect(deferred.getAttribute("title")).toBeNull();
    expect(deferred.textContent).toBe("1");

    // Hover waits 250 ms before showing the structured running list.
    act(() => running.dispatchEvent(new PointerEvent("pointerover", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
    expect(document.querySelector("[data-subtask-tooltip]")).toBeNull();
    await act(async () => { vi.advanceTimersByTime(250); });
    await act(async () => { await vi.dynamicImportSettled(); });
    const tip = document.querySelector<HTMLElement>('[data-subtask-tooltip="running"]')!;
    expect(tip).not.toBeNull();
    expect(tip.getAttribute("role")).toBe("tooltip");
    expect(running.getAttribute("aria-describedby")).toBe(tip.id);
    expect(tip.textContent).toContain(t("sidebar.subtask_tip_running_title"));
    expect(tip.querySelectorAll("[data-tooltip-row]")).toHaveLength(3);
    expect([...tip.querySelectorAll("[data-tooltip-row]")].every((row) => !row.hasAttribute("tabindex"))).toBe(true);
    expect(tip.querySelector("[data-tooltip-action]")?.getAttribute("tabindex")).toBe("0");
    expect(tip.textContent).toContain("任务一");
    expect(tip.textContent).toContain(t("sidebar.subtask_starting"));
    expect(tip.textContent).toContain(t("sidebar.subtask_tip_running"));
    expect(tip.querySelector('[data-shape="ring"][data-state="starting"]')).not.toBeNull();
    expect(document.querySelector("[data-sidebar-row-hover-card]")).toBeNull();

    // Leaving the badge closes after the grace delay; keyboard focus opens at once.
    act(() => running.dispatchEvent(new PointerEvent("pointerout", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
    await act(async () => { vi.advanceTimersByTime(150); });
    expect(document.querySelector("[data-subtask-tooltip]")).toBeNull();
    act(() => running.focus());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(document.querySelector('[data-subtask-tooltip="running"]')).not.toBeNull();
    // Escape closes and keeps focus on the badge.
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })));
    expect(document.querySelector("[data-subtask-tooltip]")).toBeNull();
    expect(document.activeElement).toBe(running);

    // The deferred badge reuses the same tooltip with its briefing note and rows.
    act(() => deferred.focus());
    await act(async () => { await vi.dynamicImportSettled(); });
    const deferredTip = document.querySelector<HTMLElement>('[data-subtask-tooltip="deferred"]')!;
    expect(deferredTip).not.toBeNull();
    expect(deferredTip.textContent).toContain(t("sidebar.subtask_tip_deferred_title"));
    expect(deferredTip.textContent).toContain(t("sidebar.subtask_tip_deferred_note"));
    expect(deferredTip.textContent).toContain("周报摘要整理");
    act(() => deferred.click());
    expect(takeRunningTrayRequest("ux-dir")).toBe(false);

    // Clicking the running badge navigates to its conversation and opens its progress panel.
    vi.mocked(fetch).mockClear();
    act(() => running.click());
    expect(takeRunningTrayRequest("ux-dir")).toBe(true);
  });

  it("keeps counts isolated per conversation when switching routes and formats badges across locales", async () => {
    todos = [
      {
        id: "t-a", title: "A 启动", origin: "hide-list", plan_id: "p-a", created_at: AT, updated_at: AT,
        view: { phase: "working", section: "working", reason: "starting", rank: 0 },
      },
      {
        id: "t-b", title: "B 待处理", origin: "iter-dir", created_at: AT, updated_at: AT,
        ask: { outcome: "decide", verdict: "确认方案", asked_at: AT },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
    ];
    tree.directions[0] = {
      id: "hide-list", name: "主对话任务隐藏列表",
      counts: { working: 1, needs_you: 0, stuck: 0, review: 0 }, running: false,
      tasks: [{ id: "t-a", title: "A 启动", state: "working", agents: [] }],
    };
    tree.directions[2] = {
      id: "iter-dir", name: "Persona 迭代",
      counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, running: false,
      tasks: [{ id: "t-b", title: "B 待处理", state: "needs_you", agents: [] }],
    };

    await renderSidebar("hide-list");
    const fetchCallsBeforeSwitch = vi.mocked(fetch).mock.calls.length;

    // Switch route between conversations: no extra fetches and counts stay strictly isolated.
    act(() => root.render(
      <>
        <Sidebar route={{ name: "persona", sid: "iter-dir" }} onSearch={() => {}} onNewAgent={() => {}} />
        <SidebarRowHoverHost />
      </>,
    ));
    await flush();
    expect(vi.mocked(fetch).mock.calls.length).toBe(fetchCallsBeforeSwitch);
    expect(subtaskBadge("hide-list")?.textContent).toBe("1");
    expect(subtaskBadge("iter-dir")?.textContent).toBe("等你 1");
    expect(subtaskBadge("idle-dir")).toBeNull();

    // Switch locale to English & Japanese and confirm badges localize cleanly.
    await act(async () => { await initI18n("en"); });
    act(() => root.render(
      <>
        <Sidebar route={{ name: "persona", sid: "iter-dir" }} onSearch={() => {}} onNewAgent={() => {}} />
        <SidebarRowHoverHost />
      </>,
    ));
    await flush();
    expect(subtaskBadge("iter-dir")?.textContent).toBe("1 need you");

    await act(async () => { await initI18n("ja"); });
    act(() => root.render(
      <>
        <Sidebar route={{ name: "persona", sid: "iter-dir" }} onSearch={() => {}} onNewAgent={() => {}} />
        <SidebarRowHoverHost />
      </>,
    ));
    await flush();
    expect(subtaskBadge("iter-dir")?.textContent).toBe("対応待ち 1");
  });

  it("renders idle dot instead of working spinner for partial-load idle/not_started and background_waiting directions (#50532)", async () => {
    todos = [
      {
        id: "t-idle-sched",
        title: "Follow up tomorrow",
        origin: "idle-dir",
        direction_id: "idle-dir",
        phase: "idle",
        idle: { reason: "not_started" },
        created_at: AT,
        updated_at: AT,
      },
      {
        id: "t-bg-wait",
        title: "Waiting on background command",
        origin: "iter-dir",
        direction_id: "iter-dir",
        view: { phase: "working", section: "working", reason: "background", rank: 0 },
        agents: [{ machine_id: "mac", session_id: "s-bg-wait", linked_at: AT }],
        created_at: AT,
        updated_at: AT,
      },
    ];
    agentSessions = [
      {
        machine_id: "mac",
        session_id: "s-bg-wait",
        title: "Background waiter",
        cwd: "/work",
        status: "working",
        state: "working",
        background_working: true,
        background_waiting: true,
      },
    ];
    tree.directions[2] = {
      id: "iter-dir",
      name: "Persona 迭代",
      counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      running: true,
      tasks: [{
        id: "t-bg-wait",
        title: "Waiting on background command",
        state: "working",
        agents: [{ machine_id: "mac", session_id: "s-bg-wait", title: "Background waiter", state: "working" }],
      }],
    };
    tree.directions[3] = {
      id: "idle-dir",
      name: "支持 mrap 下载",
      counts: { working: 1, needs_you: 0, stuck: 0, review: 1, user_check: 1 },
      running: true,
      tasks: [
        { id: "t-idle-sched", title: "Follow up tomorrow", state: "working", agents: [] },
        { id: "t-review-unloaded", title: "Old review task", state: "review", agents: [] },
      ],
    };

    await renderSidebar("idle-dir");

    expect(statusMark("idle-dir").getAttribute("data-shape")).toBe("dot");
    expect(statusMark("idle-dir").getAttribute("data-state")).toBe("idle");
    expect(subtaskBadge("idle-dir")?.getAttribute("data-subtask-badge")).toBe("user_check");

    expect(statusMark("iter-dir").getAttribute("data-shape")).toBe("dot");
    expect(statusMark("iter-dir").getAttribute("data-state")).toBe("idle");
    expect(subtaskBadge("iter-dir")).toBeNull();
  });

  it("clears classic tree standalone pure-waiting session spinner when node.running is false (#50532)", async () => {
    agentSessions = [
      {
        machine_id: "mac",
        session_id: "s-standalone-wait",
        title: "Standalone waiter",
        cwd: "/work",
        status: "working",
        state: "working",
        background_working: true,
        background_waiting: true,
      },
    ];
    tree.directions[3] = {
      id: "idle-dir",
      name: "支持 mrap 下载",
      counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
      running: false,
      tasks: [],
      sessions: [{ machine_id: "mac", session_id: "s-standalone-wait", title: "Standalone waiter", source: "owner", state: "working" }],
    };

    await renderSidebar("idle-dir");

    expect(statusMark("idle-dir").getAttribute("data-shape")).toBe("dot");
    expect(statusMark("idle-dir").getAttribute("data-state")).toBe("idle");
    expect(subtaskBadge("idle-dir")).toBeNull();
  });
});
