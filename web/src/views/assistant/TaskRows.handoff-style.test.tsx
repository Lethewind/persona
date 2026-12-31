// @vitest-environment jsdom
// Progress tray rows (ProgressTaskRow and RunningAgentRow) share HandoffCard's visual hierarchy:
// 28px CodingAgentAvatar with status badge, engine/role chip, monitor icon + device name (and offline badge),
// last-active timestamp, and live detail/PR info, falling back cleanly when no Agent identity applies or when finished.
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { type AssistantEntries, type RunningItem, type RunningTask } from "../../lib/assistant-entries";
import { getFeedState, type TaskPlan } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { trayTaskRoots } from "../../lib/parked-task-roots";
import { getState, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Machine, Session } from "../../lib/types";
import { avatarParts } from "../../ui/CodingAgentAvatar";
import { AssistantTrayContents } from "../shell/overlays/AssistantTrayContents";
import { ProgressTaskRow } from "./TaskRows";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const nowMs = Date.parse("2026-12-22T08:05:00Z");
const justNow = "2026-12-22T08:04:40Z";
const fiveMinAgo = "2026-12-22T08:00:00Z";

let host: HTMLDivElement;
let root: Root;

function entriesWith(partial: Partial<AssistantEntries>): AssistantEntries {
  const { running = [], shelved = [], runningRoots = trayTaskRoots([...running, ...shelved]), ...rest } = partial;
  return { needsYou: [], verify: [], running, runningRoots, shelved, parked: [], review: [], finished: [], ...rest };
}

function makeMachine(overrides: Partial<Machine> & { id: string; name: string }): Machine {
  return { online: true, os: "darwin", arch: "arm64", ...overrides } as Machine;
}

beforeAll(async () => {
  await Promise.all([loadPages(), avatarParts.load()]);
}, 60_000);

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["Date"], now: new Date(nowMs) });
  await initI18n("en");
  localStorage.clear();
  reset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("ProgressTaskRow Handoff-aligned UI", () => {
  it("renders 28px CodingAgentAvatar, engine chip, device monitor, active time, and live detail/PR", async () => {
    const machine = makeMachine({ id: "mac-studio", name: "Mac Studio" });
    const session: Session = {
      machine_id: "mac-studio",
      session_id: "s-claude",
      title: "Build worker",
      cwd: "/work/persona",
      agent: "claude",
      state: "working",
      status: "working",
      activity_at: justNow,
      updated_at: justNow,
    } as Session;
    const todo: Todo = {
      id: "todo-live",
      title: "Ship progress tray polish",
      origin: "conv-main",
      created_at: fiveMinAgo,
      updated_at: justNow,
      pr_url: "https://github.com/example/persona/pull/51648",
      agents: [{ machine_id: "mac-studio", session_id: "s-claude", linked_at: fiveMinAgo, agent: "claude" }],
      supervision: { supervisor: "conv-main", progress: { kind: "progress", text: "Running test suite", at: justNow } },
    };
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      machines: [machine],
      todos: [todo],
      sessions: { "mac-studio": [session] },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <ProgressTaskRow
            card={{ id: "card-live", todo_id: todo.id, at: fiveMinAgo, updated_at: justNow, state: "working" }}
            conversation="conv-main"
            countsOpen
          />
        </Suspense>,
      );
    });

    const row = host.querySelector<HTMLElement>("[data-task-slot='card-live']")!;
    expect(row).not.toBeNull();
    const mark = row.querySelector<HTMLElement>("[data-task-mark='working']")!;
    expect(mark.className).toContain("size-7");
    const avatar = mark.querySelector<HTMLElement>("[data-coding-agent-avatar]")!;
    expect(avatar).not.toBeNull();
    expect(avatar.dataset.codingAgentAvatar).toBe("claude");
    expect(avatar.style.width).toBe("28px");
    expect(avatar.style.height).toBe("28px");
    expect(avatar.querySelector("[data-avatar-status='working'] [data-shape='arc']")).not.toBeNull();

    expect(row.querySelector("[data-task-binding]")?.textContent).toBe("Claude Code");
    const device = row.querySelector<HTMLElement>("[data-task-device]")!;
    expect(device.textContent).toContain("Mac Studio");
    expect(device.querySelector("svg")).not.toBeNull();
    expect(device.hasAttribute("data-task-device-offline")).toBe(false);
    expect(row.querySelector("[data-task-time]")?.textContent).toBe(t("assistant-tasks.handoff_active_now"));
    expect(row.textContent).toContain("Running test suite");
    expect(row.textContent).toContain(t("assistant-tasks.progress_pr", { number: "51648" }));
    expect(row.querySelector("[data-task-status='working']")?.textContent).toBe(t("lib-state-labels.working"));
  });

  it("shows offline device badge when the executing computer is offline", async () => {
    const offlineMac = makeMachine({ id: "dev-box", name: "Dev Box", online: false });
    const session: Session = {
      machine_id: "dev-box",
      session_id: "s-codex",
      title: "Codex run",
      cwd: "/work",
      agent: "codex",
      state: "idle",
      status: "idle",
      updated_at: fiveMinAgo,
    } as Session;
    const todo: Todo = {
      id: "todo-offline",
      title: "Check offline build",
      origin: "conv-main",
      created_at: fiveMinAgo,
      updated_at: fiveMinAgo,
      agents: [{ machine_id: "dev-box", session_id: "s-codex", linked_at: fiveMinAgo, agent: "codex" }],
    };
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      machines: [offlineMac],
      todos: [todo],
      sessions: { "dev-box": [session] },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <ProgressTaskRow
            card={{ id: "card-offline", todo_id: todo.id, at: fiveMinAgo, updated_at: fiveMinAgo, state: "working" }}
            conversation="conv-main"
            countsOpen
          />
        </Suspense>,
      );
    });

    const row = host.querySelector<HTMLElement>("[data-task-slot='card-offline']")!;
    expect(row.querySelector<HTMLElement>("[data-coding-agent-avatar]")?.dataset.codingAgentAvatar).toBe("codex");
    expect(row.querySelector("[data-task-binding]")?.textContent).toBe("Codex");
    const device = row.querySelector<HTMLElement>("[data-task-device]")!;
    expect(device.getAttribute("data-task-device-offline")).toBe("true");
    expect(device.textContent).toContain("Dev Box");
    expect(device.textContent).toContain(t("assistant-tasks.handoff_device_offline"));
  });

  it("renders @role chip with sr-only brand name when collaboration roles are enabled", async () => {
    const machine = makeMachine({ id: "m-role", name: "Workstation" });
    const plan: TaskPlan = {
      id: "plan-role",
      conversation: "conv-main",
      state: "started",
      created_at: fiveMinAgo,
      tasks: [{
        title: "Investigate timeout",
        prompt: "Check logs",
        cwd: "/work",
        machine: "m-role",
        todo_id: "todo-role",
        resolved: { preset: "developer", preset_display_name: "Developer", agent: "claude" },
      }],
    };
    getFeedState().plans[plan.id] = plan;
    const session: Session = {
      machine_id: "m-role",
      session_id: "s-role",
      title: "Timeout worker",
      cwd: "/work",
      agent: "claude",
      state: "working",
      status: "working",
      activity_at: justNow,
      updated_at: justNow,
    } as Session;
    const todo: Todo = {
      id: "todo-role",
      title: "Investigate timeout",
      origin: "conv-main",
      plan_id: plan.id,
      created_at: fiveMinAgo,
      updated_at: justNow,
      agents: [{ machine_id: "m-role", session_id: "s-role", linked_at: fiveMinAgo, agent: "claude" }],
    };
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: true, conversations: [] },
      machines: [machine],
      todos: [todo],
      sessions: { "m-role": [session] },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    try {
      await act(async () => {
        root.render(
          <Suspense fallback={null}>
            <ProgressTaskRow
              card={{ id: "card-role", todo_id: todo.id, plan_id: plan.id, index: 0, at: fiveMinAgo, updated_at: justNow, state: "working" }}
              conversation="conv-main"
              countsOpen
            />
          </Suspense>,
        );
      });

      const row = host.querySelector<HTMLElement>("[data-task-slot='card-role']")!;
      const chip = row.querySelector<HTMLElement>("[data-task-binding]")!;
      expect(chip.textContent).toBe("@Developer");
      expect(chip.getAttribute("data-role-activity-binding")).toBe("true");
      expect(chip.nextElementSibling?.className).toBe("sr-only");
      expect(chip.nextElementSibling?.textContent).toBe("Claude Code");
    } finally {
      delete getFeedState().plans[plan.id];
    }
  });

  it("falls back to centered status mark without CodingAgentAvatar when no Agent identity exists or when finished", async () => {
    const plainTodo: Todo = {
      id: "todo-plain",
      title: "Unassigned task",
      origin: "conv-main",
      created_at: fiveMinAgo,
      updated_at: fiveMinAgo,
      agents: [],
    };
    const doneTodo: Todo = {
      id: "todo-done",
      title: "Finished task",
      origin: "conv-main",
      created_at: fiveMinAgo,
      updated_at: justNow,
      done_at: justNow,
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: fiveMinAgo, agent: "claude" }],
    };
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      machines: [makeMachine({ id: "m1", name: "Home Mac" })],
      todos: [plainTodo, doneTodo],
      sessions: {
        m1: [{ machine_id: "m1", session_id: "s1", title: "Done worker", cwd: "/work", agent: "claude", state: "idle", status: "idle", updated_at: justNow } as Session],
      },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <ProgressTaskRow
            card={{ id: "card-plain", todo_id: plainTodo.id, at: fiveMinAgo, updated_at: fiveMinAgo, state: "not_started" }}
            conversation="conv-main"
            countsOpen
          />
          <ProgressTaskRow
            card={{ id: "card-done", todo_id: doneTodo.id, at: fiveMinAgo, updated_at: justNow, state: "done" }}
            conversation="conv-main"
            countsOpen={false}
            inFinished
          />
        </Suspense>,
      );
    });

    const plainRow = host.querySelector<HTMLElement>("[data-task-slot='card-plain']")!;
    expect(plainRow.querySelector("[data-coding-agent-avatar]")).toBeNull();
    expect(plainRow.querySelector("[data-task-mark]")?.className).toMatch(/(^| )w-4( |$)/);
    expect(plainRow.querySelector("[data-task-agent-meta]")).toBeNull();

    const doneRow = host.querySelector<HTMLElement>("[data-task-slot='card-done']")!;
    expect(doneRow.querySelector("[data-coding-agent-avatar]")).toBeNull();
    expect(doneRow.querySelector("[data-task-mark='done']")?.className).toMatch(/(^| )w-4( |$)/);
    expect(doneRow.querySelector("[data-task-agent-meta]")).toBeNull();
  });

  it("aligns disclosed RowSteps under the title column when showing a 28px avatar", async () => {
    const machine = makeMachine({ id: "m1", name: "MacBook Pro" });
    const session: Session = {
      machine_id: "m1",
      session_id: "s1",
      title: "Release worker",
      cwd: "/work",
      agent: "claude",
      state: "working",
      status: "working",
      activity_at: justNow,
      updated_at: justNow,
      plan: { done: 1, total: 2, current: "Verify build", items: [{ text: "Build", status: "done" }, { text: "Verify build", status: "in_progress" }] },
    } as Session;
    const todo: Todo = {
      id: "todo-steps",
      title: "Ship release",
      origin: "conv-main",
      created_at: fiveMinAgo,
      updated_at: justNow,
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: fiveMinAgo, agent: "claude" }],
    };
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      machines: [machine],
      todos: [todo],
      sessions: { m1: [session] },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <ProgressTaskRow
            card={{ id: "card-steps", todo_id: todo.id, at: fiveMinAgo, updated_at: justNow, state: "working" }}
            conversation="conv-main"
            countsOpen
            steps={{ steps: [], planItems: session.plan!.items }}
          />
        </Suspense>,
      );
    });

    const row = host.querySelector<HTMLButtonElement>("[data-task-slot='card-steps']")!;
    expect(row.getAttribute("aria-expanded")).toBe("false");
    await act(async () => row.click());
    expect(row.getAttribute("aria-expanded")).toBe("true");
    const stepsEl = host.querySelector<HTMLElement>("[data-row-steps='todo-steps']")!;
    expect(stepsEl.className).toMatch(/(^| )pl-13( |$)/);
  });

  it("shows compact reroute indicator on ProgressTaskRow when planned task moved machines", async () => {
    const backup = makeMachine({ id: "linux-2", name: "Linux Backup", os: "linux", arch: "amd64" });
    const plan: TaskPlan = {
      id: "plan-tray-reroute",
      conversation: "conv-main",
      state: "started",
      created_at: fiveMinAgo,
      tasks: [{
        title: "Verify build",
        prompt: "Run build",
        cwd: "/home/dev/repo",
        machine: "linux-2",
        todo_id: "todo-tray-rr",
        reroute: {
          from_machine: "Linux Primary",
          to_machine: "Linux Backup",
          reason: "Moved from Linux Primary to Linux Backup: load exceeded limit",
        },
      }],
    };
    getFeedState().plans[plan.id] = plan;
    const session: Session = {
      machine_id: "linux-2",
      session_id: "s-rr",
      title: "Build worker",
      cwd: "/home/dev/repo",
      agent: "claude",
      state: "working",
      status: "working",
      activity_at: justNow,
      updated_at: justNow,
    } as Session;
    const todo: Todo = {
      id: "todo-tray-rr",
      title: "Verify build",
      origin: "conv-main",
      plan_id: plan.id,
      created_at: fiveMinAgo,
      updated_at: justNow,
      agents: [{ machine_id: "linux-2", session_id: "s-rr", linked_at: fiveMinAgo, agent: "claude" }],
    };
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      machines: [backup],
      todos: [todo],
      sessions: { "linux-2": [session] },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    try {
      await act(async () => {
        root.render(
          <Suspense fallback={null}>
            <ProgressTaskRow
              card={{ id: "card-rr", todo_id: todo.id, plan_id: plan.id, index: 0, at: fiveMinAgo, updated_at: justNow, state: "working" }}
              conversation="conv-main"
              countsOpen
            />
          </Suspense>,
        );
      });

      const device = host.querySelector<HTMLElement>("[data-task-slot='card-rr'] [data-task-device]")!;
      expect(device.getAttribute("data-task-device-rerouted")).toBe("true");
      expect(device.textContent).toContain("Linux Backup");
      expect(device.querySelector("[data-task-reroute]")?.textContent).toBe("Moved from Linux Primary");
      expect(device.getAttribute("title")).toContain("Moved from Linux Primary to Linux Backup");
    } finally {
      delete getFeedState().plans[plan.id];
    }
  });
});

describe("RunningAgentRow Handoff-aligned UI", () => {
  it("renders CodingAgentAvatar, engine chip, device name, active time, and detail inside the In progress tray", async () => {
    const machine = makeMachine({ id: "m-solo", name: "Linux Devbox" });
    const soloSession: Session = {
      machine_id: "m-solo",
      session_id: "s-solo",
      title: "Solo refactoring",
      cwd: "/work/repo",
      agent: "codex",
      state: "working",
      status: "working",
      activity: "Running vitest",
      activity_at: justNow,
      updated_at: justNow,
    } as Session;
    Object.assign(getState(), {
      assistant: { manager: "assistant", main: "conv-main", collaboration_roles: false, conversations: [] },
      machines: [machine],
      todos: [],
      sessions: { "m-solo": [soloSession] },
      interactions: [],
      answered: [],
      sessionSummaries: [],
    });

    const runningAgent: RunningItem = {
      kind: "agent",
      key: "agent:m-solo/s-solo",
      session: soloSession,
    };
    const runningTask: RunningTask[] = [];
    await act(async () => {
      root.render(
        <AssistantTrayContents
          tray="running"
          id="tray-running"
          label="In progress"
          count={1}
          openTodos={() => {}}
          close={() => {}}
          conversation="conv-main"
          entries={entriesWith({ running: [...runningTask, runningAgent] })}
          waiting={[]}
          directWaiting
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

    const agentRow = host.querySelector<HTMLElement>("[data-running-agent='m-solo/s-solo']")!;
    expect(agentRow).not.toBeNull();
    const avatar = agentRow.querySelector<HTMLElement>("[data-coding-agent-avatar]")!;
    expect(avatar.dataset.codingAgentAvatar).toBe("codex");
    expect(avatar.style.width).toBe("28px");
    expect(avatar.querySelector("[data-avatar-status='working'] [data-shape='arc']")).not.toBeNull();
    expect(agentRow.querySelector("[data-task-binding]")?.textContent).toBe("Codex");
    expect(agentRow.querySelector("[data-task-device]")?.textContent).toContain("Linux Devbox");
    expect(agentRow.querySelector("[data-task-time]")?.textContent).toBe(t("assistant-tasks.handoff_active_now"));
    expect(agentRow.textContent).toContain("Running vitest");
    expect(agentRow.textContent).toContain(t("lib-state-labels.working"));
  });
});
