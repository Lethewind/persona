// @vitest-environment jsdom
// Main-conversation role-pipeline dock, launch receipt, and related blind-spot fixes.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { collaborationRoleSlug, rolePipelineStageID, type RolePipelineSummary } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";

const api = vi.hoisted(() => vi.fn());
const openTask = vi.hoisted(() => vi.fn());
const openAgent = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../lib/handoff", async (orig) => ({ ...(await orig<typeof import("../../lib/handoff")>()), openTask, openAgent }));

import { getState } from "../../lib/store";
import MainPipelineDock from "./MainPipelineDock";
import { HandoffCard } from "./Handoff";
import PipelineLaunchReceipt from "./PipelineLaunchReceipt";
import { PlanCardView } from "./AssistantPlanCard";
import { AssistantTrayContents } from "../shell/overlays/AssistantTrayContents";
import type { TaskPlan } from "../../lib/feed";
import type { AssistantEntries } from "../../lib/assistant-entries";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeSummary = (over: Partial<RolePipelineSummary> = {}): RolePipelineSummary => ({
  state: "running",
  current: 0,
  total: 3,
  rework_rounds: 0,
  max_rework_rounds: 2,
  stages: [
    { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), current: true },
    { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev") },
    { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
  ],
  updated_at: "2026-12-21T08:00:00Z",
  ...over,
});

const makeTodo = (id: string, title: string, rp: RolePipelineSummary | undefined, extra: Partial<Todo> = {}): Todo => ({
  id,
  title,
  manager: "assistant",
  created_at: "2026-12-21T08:00:00Z",
  updated_at: "2026-12-21T08:00:00Z",
  role_pipeline: rp,
  ...extra,
} as unknown as Todo);

beforeEach(() => {
  api.mockReset();
  openTask.mockReset();
  openAgent.mockReset();
  vi.useRealTimers();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(getState(), {
    assistant: { manager: "assistant", main: "conv-main", collaboration_roles: true, conversations: [] },
    todos: [],
    sessions: {},
    sessionSummaries: [],
    interactions: [],
    answered: [],
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

function renderDock(props: Partial<Parameters<typeof MainPipelineDock>[0]> = {}) {
  const full: Parameters<typeof MainPipelineDock>[0] = {
    mode: "capsule",
    conversation: "conv-main",
    isMain: true,
    manager: "assistant",
    open: false,
    panelId: "pipe-panel",
    onToggle: () => {},
    onClose: () => {},
    capsuleClassName: "capsule",
    ...props,
  };
  act(() => root.render(<MainPipelineDock {...full} />));
}

describe("MainPipelineDock", () => {
  it("renders nothing and makes zero requests when collaboration_roles is off", () => {
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      todos: [makeTodo("t1", "Fix login crash", makeSummary())],
    });
    renderDock();
    expect(host.textContent).toBe("");
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
    expect(api).not.toHaveBeenCalled();
  });

  it("shows collapsed plain-language capsule by default for a single running pipeline", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary())],
    });
    renderDock();
    const capsule = host.querySelector<HTMLButtonElement>("[data-pipeline-dock-capsule]");
    expect(capsule).not.toBeNull();
    expect(capsule?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-pipeline-micro-bar]")?.children.length).toBe(3);
    const label = host.querySelector("[data-pipeline-dock-label]")?.textContent ?? "";
    expect(label).toContain("调查 1/3");
    expect(label).not.toContain("@codeinsight");
    expect(api).not.toHaveBeenCalled();
  });

  it("expands single-pipeline card with stage rail, roles, pulse, view details, and hot swap", async () => {
    api.mockResolvedValueOnce({
      roles: [{
        role: "@review", name: "Reviewer", capability: "review", kind: "review",
        runtime: "claude", readonly: true, worktree: false, default_contract: { commit: true, verdict: true }, purpose: "",
      }],
    });
    const onClose = vi.fn();
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary({
        current: 1,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
        ],
        last_head: "abcdef0123456789",
      }))],
    });
    renderDock({ mode: "panel", open: true, onClose });
    const panel = host.querySelector('[data-pipeline-dock-panel="single"]');
    expect(panel).not.toBeNull();
    expect(host.querySelector('[data-dock-stage="0"]')?.textContent).toContain("@codeinsight");
    expect(host.querySelector('[data-dock-stage="1"]')?.textContent).toContain("@dev");
    expect(host.querySelector("[data-pipeline-dock-pulse]")?.textContent).toBeTruthy();

    const swapBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-swap"]');
    expect(swapBtn).not.toBeNull();
    await act(async () => { swapBtn!.click(); });
    expect(api).toHaveBeenCalledTimes(1);
    expect(api.mock.calls[0][0]).toBe("/assistant/collaboration-roles");

    const detailsBtn = host.querySelector<HTMLButtonElement>('[data-testid="pipeline-dock-details"]');
    act(() => detailsBtn!.click());
    expect(openTask).toHaveBeenCalledWith("t1");
    expect(onClose).toHaveBeenCalled();

    // Escape closes the open swap menu first; a second Escape collapses the panel.
    onClose.mockReset();
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    expect(onClose).toHaveBeenCalledTimes(0);
    act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("shows honest queued status for ready pipelines", () => {
    Object.assign(getState(), {
      todos: [makeTodo("t-ready", "Queued audit", makeSummary({ state: "ready", current: 0 }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("排队中");
  });

  it("shows brief handoff transition cue when advancing stages and then settles", () => {
    vi.useFakeTimers();
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary({ current: 0 }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("调查 1/3");

    Object.assign(getState(), {
      todos: [makeTodo("t1", "Fix login crash", makeSummary({
        current: 1,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
        ],
      }))],
    });
    renderDock();
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("调查完成 → 实现");

    act(() => { vi.advanceTimersByTime(1600); });
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("实现 2/3");
  });

  it("sorts multiple concurrent pipelines by urgency and aggregates the capsule label", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-ready", "Queued task", makeSummary({ state: "ready", current: 0 })),
        makeTodo("t-run", "Running task", makeSummary({ state: "running", current: 1 })),
        makeTodo("t-rework", "Rework task", makeSummary({
          state: "rework",
          current: 1,
          rework_rounds: 1,
          last_finding: "missing edge case test",
          stages: [
            { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true, sent_back: true },
            { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
          ],
        })),
        makeTodo("t-needs", "Needs user task", makeSummary({ state: "needs_user", current: 1 })),
      ],
    });
    renderDock({ mode: "capsule" });
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("4 条流水线");
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("1 项待处理");

    renderDock({ mode: "panel", open: true });
    const ordered = [...host.querySelectorAll<HTMLElement>("[data-pipeline-dock-item]")].map((el) => el.dataset.pipelineDockItem);
    expect(ordered).toEqual(["t-needs", "t-rework", "t-run", "t-ready"]);
    expect(host.querySelectorAll("[data-role-pipeline-mini]").length).toBe(4);
  });

  it("lingers briefly on completed pipelines before retiring", () => {
    vi.useFakeTimers();
    const onHasItems = vi.fn();
    Object.assign(getState(), {
      todos: [makeTodo("t1", "Ship fix", makeSummary({ state: "running", current: 2 }))],
    });
    renderDock({ onHasItemsChange: onHasItems });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).not.toBeNull();

    Object.assign(getState(), {
      todos: [makeTodo("t1", "Ship fix", makeSummary({
        state: "completed",
        current: 2,
        stages: [
          { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
          { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), done: true },
          { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review"), done: true },
        ],
      }), { done_at: "2026-12-21T08:05:00Z" })],
    });
    renderDock({ onHasItemsChange: onHasItems });
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("已完成");

    act(() => { vi.advanceTimersByTime(3100); });
    expect(host.querySelector("[data-pipeline-dock-capsule]")).toBeNull();
    expect(onHasItems).toHaveBeenLastCalledWith(false);
  });
});

describe("PipelineLaunchReceipt and HandoffCard integration", () => {
  it("renders inline launch receipt and opens task detail on click", async () => {
    const todo = makeTodo("t-pipe", "Fix login crash", makeSummary({
      current: 1,
      stages: [
        { id: rolePipelineStageID("investigate"), kind: "investigate", role: collaborationRoleSlug("@codeinsight"), done: true },
        { id: rolePipelineStageID("implement"), kind: "implement", role: collaborationRoleSlug("@dev"), current: true },
        { id: rolePipelineStageID("review"), kind: "review", role: collaborationRoleSlug("@review") },
      ],
    }), {
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: "2026-12-21T08:00:00Z" }],
    } as Partial<Todo>);
    Object.assign(getState(), {
      todos: [todo],
      sessions: { m1: [{ machine_id: "m1", session_id: "s1", title: "worker", cwd: "/app", state: "working", status: "working", updated_at: "2026-12-21T08:00:00Z" }] },
    });

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <HandoffCard handoff={{ key: "h1", title: "Fix login crash", wake: "started", mid: "m1", sid: "s1", todo: "t-pipe", manager: "assistant" }} />
        </Suspense>,
      );
    });
    // Render receipt directly as well to assert deterministic markup without waiting for dynamic import flake.
    act(() => root.render(<PipelineLaunchReceipt todo={todo} />));
    const receipt = host.querySelector("[data-pipeline-launch-receipt]");
    expect(receipt).not.toBeNull();
    expect(receipt?.textContent).toContain("调查");
    expect(receipt?.textContent).toContain("实现");
    expect(receipt?.textContent).toContain("评审");
    expect(receipt?.textContent).toContain("2/3");

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <HandoffCard handoff={{ key: "h1", title: "Fix login crash", wake: "started", mid: "m1", sid: "s1", todo: "t-pipe", manager: "assistant" }} />
        </Suspense>,
      );
    });
    const btn = host.querySelector<HTMLButtonElement>("[data-handoff-card]");
    expect(btn).not.toBeNull();
    act(() => btn!.click());
    expect(openTask).toHaveBeenCalledWith("t-pipe");
    expect(openAgent).not.toHaveBeenCalled();
  });
});

describe("Blind-spot fixes", () => {
  it("shows pipeline summary on read-only role pipelines in AssistantPlanCard", () => {
    const plan = {
      id: "plan-ro",
      conversation: "conv-main",
      state: "open",
      created_at: "2026-12-21T08:00:00Z",
      tasks: [{
        title: "Read-only architecture audit",
        prompt: "Audit the auth flow",
        machine: "m1",
        cwd: "/app",
        readonly: true,
        role_pipeline: {
          enabled: true,
          stages: [
            { id: "investigate", kind: "investigate", role: "@codeinsight", contract: { artifact: true } },
            { id: "review", kind: "review", role: "@review", contract: { verdict: true } },
          ],
        },
      }],
    } as unknown as TaskPlan;

    act(() => {
      root.render(
        <PlanCardView
          plan={plan}
          remember={false}
          scheduleGrant={false}
          editing={false}
          ultraChoice={{}}
          workspaceChoice={{}}
          setRemember={() => {}}
          setScheduleGrant={() => {}}
          setEditing={() => {}}
          setUltraChoice={() => {}}
          setWorkspaceChoice={() => {}}
          numberClass="text-[11px]"
          rememberClass="text-[12.5px]"
          rule={null}
        />,
      );
    });
    const summary = host.querySelector("[data-plan-pipeline-summary]");
    expect(summary).not.toBeNull();
    expect(summary?.textContent).toContain("调查");
    expect(summary?.textContent).toContain("评审");
  });

  it("renders RolePipelineMiniRail inside QueuedTaskRow in AssistantTrayContents", async () => {
    const queuedTodo = makeTodo("t-q", "Queued pipeline task", makeSummary({ state: "ready", current: 0 }), {
      view: { reason: "queued", phase: "queued" },
    } as unknown as Partial<Todo>);
    Object.assign(getState(), { todos: [queuedTodo] });
    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      running: [{
        kind: "task",
        key: "t-q",
        todo: queuedTodo,
        card: { id: "c-q", todo_id: "t-q", state: "running" },
        status: "not_started",
        countsOpen: true,
      } as never],
      runningRoots: new Map([["t-q", "t-q"]]),
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    };
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-run"
          label="进行中"
          count={1}
          openTodos={() => {}}
          close={() => {}}
          conversation="conv-main"
          entries={entries}
          waiting={[]}
          directWaiting
          wrapUp={[]}
          needsCount={0}
          ownAsks={[]}
          openRows={new Set()}
          toggleRow={() => {}}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
    await act(async () => { await Promise.resolve(); });
    expect(host.querySelector('[data-task-slot="c-q"]')).not.toBeNull();
    expect(host.querySelector("[data-role-pipeline-mini]")).not.toBeNull();
  });

  it("scopes non-main assistant conversations by origin and supervisor while hiding unrelated pipelines", () => {
    Object.assign(getState(), {
      todos: [
        makeTodo("t-origin", "Origin pipeline", makeSummary({ current: 0 }), { origin: "conv-side" }),
        makeTodo("t-sup", "Supervised pipeline", makeSummary({ current: 1 }), {
          supervision: { state: "running", supervisor: "conv-side" },
        } as unknown as Partial<Todo>),
        makeTodo("t-other", "Main chat pipeline", makeSummary({ current: 2 }), { origin: "conv-main" }),
      ],
    });
    renderDock({ mode: "panel", conversation: "conv-side", isMain: false, open: true });
    const ids = [...host.querySelectorAll<HTMLElement>("[data-pipeline-dock-item]")].map((el) => el.dataset.pipelineDockItem);
    expect(ids).toEqual(expect.arrayContaining(["t-origin", "t-sup"]));
    expect(ids).toHaveLength(2);
    expect(ids).not.toContain("t-other");
  });

  it("keeps MainPipelineDock pipeline-only while AssistantTrayContents running tray shows mixed tasks with accurate pulse count", async () => {
    const normalTodo = makeTodo("t-normal", "Update API error docs", undefined, {
      origin: "conv-side",
      view: { reason: "agent_running", phase: "working" },
    } as unknown as Partial<Todo>);
    const pipeTodo = makeTodo("t-pipe-active", "Refactor webhook idempotency", makeSummary({ current: 1 }), {
      origin: "conv-side",
      view: { reason: "agent_running", phase: "working" },
    } as unknown as Partial<Todo>);
    const completedPipe = makeTodo("t-pipe-done", "Finished pipeline", makeSummary({ state: "completed", current: 2 }), {
      origin: "conv-side",
    });
    const otherChatPipe = makeTodo("t-pipe-other", "Unrelated main pipeline", makeSummary({ current: 0 }), {
      origin: "conv-main",
    });

    Object.assign(getState(), { todos: [normalTodo, pipeTodo, completedPipe, otherChatPipe] });
    renderDock({ mode: "capsule", conversation: "conv-side", isMain: false, open: false });
    expect(host.querySelector("[data-pipeline-dock-capsule]")?.getAttribute("data-pipeline-dock-count")).toBe("1");
    expect(host.querySelector("[data-pipeline-dock-label]")?.textContent).toContain("实现 2/3");

    const entries: AssistantEntries = {
      needsYou: [],
      verify: [],
      running: [
        {
          kind: "task",
          key: "t-normal",
          todo: normalTodo,
          card: { id: "c-normal", todo_id: "t-normal", state: "running" },
          status: "working",
          countsOpen: true,
        } as never,
        {
          kind: "task",
          key: "t-pipe-active",
          todo: pipeTodo,
          card: { id: "c-pipe", todo_id: "t-pipe-active", state: "running" },
          status: "working",
          countsOpen: true,
        } as never,
      ],
      runningRoots: new Map([["t-normal", "t-normal"], ["t-pipe-active", "t-pipe-active"]]),
      shelved: [],
      parked: [],
      review: [],
      finished: [],
    };
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-mixed"
          label="进行中"
          count={2}
          openTodos={() => {}}
          close={() => {}}
          conversation="conv-side"
          entries={entries}
          waiting={[]}
          directWaiting={false}
          wrapUp={[]}
          needsCount={0}
          ownAsks={[]}
          openRows={new Set()}
          toggleRow={() => {}}
          openOwn={() => {}}
          showShelved={false}
          toggleShelved={() => {}}
        />,
      );
    });
    await act(async () => { await Promise.resolve(); });
    expect(host.querySelector("[data-pipeline-pulse]")?.textContent).toBe("1 条流水线");
    expect(host.querySelector('[data-task-slot="c-normal"]')).not.toBeNull();
    expect(host.querySelector('[data-task-slot="c-pipe"]')).not.toBeNull();
  });
});
