// @vitest-environment jsdom
// P4-7 Task Workspace governance cockpit, detail orchestration, causal trace, and P4-6 polish tests (#19908).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearTaskCache, taskID, taskManagerID, type TaskDetailsResponse, type TaskSummary } from "../../features/tasks";
import { credentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { reset } from "../../lib/store";
import { buildCausalTraceView, clearWorkspaceCache, type WorkspaceTaskTrace } from "./api";
import { TaskWorkspaceBoard } from "./TaskWorkspaceBoard";
import { TaskWorkspaceDetailContext } from "./TaskWorkspaceDetailContext";
import { useTaskTitleHydration } from "./useTaskTitleHydration";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setSelectValue(el: HTMLSelectElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const SAMPLE_TASKS: TaskSummary[] = [
  {
    id: taskID("todo_a"),
    manager: taskManagerID("team-mgr"),
    title: "Release pipeline" as never,
    phase: "needs_you",
    updated_at: "2026-12-01T10:00:00Z",
  },
  {
    id: taskID("todo_b"),
    manager: taskManagerID("team-mgr"),
    title: "API migration" as never,
    phase: "working",
    updated_at: "2026-12-01T11:00:00Z",
  },
  {
    id: taskID("todo_c"),
    manager: taskManagerID("team-mgr"),
    title: "Smoke tests" as never,
    phase: "waiting",
    updated_at: "2026-12-01T12:00:00Z",
  },
];

const SAMPLE_BOARD = {
  status_groups: [
    {
      key: "needs_you",
      total_count: 1,
      visible_count: 1,
      entries: [{ todo_id: "todo_a" }],
    },
    {
      key: "in_progress",
      total_count: 2,
      visible_count: 2,
      entries: [{ todo_id: "todo_b" }, { todo_id: "todo_c" }],
    },
  ],
  direction_groups: [
    {
      direction_id: "dir_release",
      label: "Release",
      counts: { needs_you: 1, in_progress: 2, pending_review: 0, waiting: 0, done: 0, total: 3 },
      todo_ids: ["todo_a", "todo_b", "todo_c"],
    },
  ],
  project_groups: [
    {
      key: "dir_release::repo_app",
      direction_id: "dir_release",
      label: "App",
      repositories: [{ repo_id: "repo_app", label: "example/app" }],
      todo_ids: ["todo_a", "todo_b", "todo_c"],
      counts: { total: 3, open: 3, needs_you: 1 },
    },
  ],
  pending_decisions: [
    {
      todo_id: "todo_a",
      ask_id: "todo:decision@2026-12-01T10:00:00Z",
      asked_at: "2026-12-01T10:00:00Z",
      ask: { verdict: "Ship now?", asked_at: "2026-12-01T10:00:00Z" },
    },
  ],
  sidebar_tree: [],
  counts: {
    needs_you: 1,
    can_wait: 0,
    in_progress: 2,
    pending_review: 0,
    waiting: 0,
    todo: 0,
    someday: 0,
    done: 0,
    cancelled: 0,
    open_total: 3,
  },
};

const BASE_DETAIL: TaskDetailsResponse = {
  task: {
    id: taskID("todo_b"),
    manager: taskManagerID("team-mgr"),
    title: "API migration" as never,
    notes: "",
    phase: "working",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T11:00:00Z",
    done_at: null,
    quiet: false,
    agents: [],
  },
  criteria: [],
  rounds: [],
  decisions: [],
  links: [],
  gates: [
    {
      id: "blk_pr_1",
      kind: "pr_merged",
      target: "https://github.com/example/app/pull/41",
      state: "active",
      edge_epoch: 1,
      created_at: "2026-12-01T09:00:00Z",
      updated_at: "2026-12-01T09:00:00Z",
    },
  ],
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  clearTaskCache();
  clearWorkspaceCache();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearTaskCache();
  clearWorkspaceCache();
  vi.unstubAllGlobals();
});

describe("TaskWorkspaceBoard governance cockpit (P4-7)", () => {
  it("submits fenced decision batches with expected_ask_id/expected_asked_at and surfaces stale rejections with recheck", async () => {
    let groupsCalls = 0;
    const batchPayloads: { body: unknown; manager: string | null }[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const headers = new Headers(init?.headers);
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(SAMPLE_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/decisions/groups") {
          groupsCalls++;
          return json({
            total_pending: 3,
            groups: [
              {
                key: "shared_cause:release",
                cause_kind: "shared_cause",
                label: "When should we ship?",
                count: 3,
                items: [
                  {
                    task_id: "todo_a",
                    ask_id: "todo:decision@2026-12-01T10:00:00Z",
                    asked_at: "2026-12-01T10:00:00Z",
                    ask: {
                      verdict: "needs_user",
                      question: "When should we ship?",
                      asked_at: "2026-12-01T10:00:00Z",
                      recommend: "Wait",
                      options: [{ label: "Ship now" }, { label: "Wait" }],
                    },
                  },
                  {
                    task_id: "todo_b",
                    ask_id: "todo:decision@2026-12-01T10:05:00Z",
                    asked_at: "2026-12-01T10:05:00Z",
                    ask: {
                      verdict: "needs_user",
                      question: "When should we ship?",
                      asked_at: "2026-12-01T10:05:00Z",
                      options: [{ label: "Ship now" }, { label: "Wait" }],
                    },
                  },
                  {
                    task_id: "todo_c",
                    ask_id: "todo:decision@2026-12-01T10:06:00Z",
                    asked_at: "2026-12-01T10:06:00Z",
                    ask: {
                      verdict: "Begin fixes?",
                      asked_at: "2026-12-01T10:06:00Z",
                      options: [
                        { label: "Start fixes", execution_permission: { mode: "auto", source: "agent", allowed_modes: ["auto"] } },
                        { label: "Wait" },
                      ],
                    },
                  },
                ],
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/decisions/batch" && init?.method === "POST") {
          batchPayloads.push({
            body: JSON.parse(String(init.body)),
            manager: headers.get(MANAGER_HEADER),
          });
          return json({
            succeeded: 1,
            failed: 1,
            results: [
              { task_id: "todo_a", ok: true },
              {
                task_id: "todo_b",
                ok: false,
                error: {
                  status: 409,
                  code: "ask_stale",
                  message: "The pending question changed before your reply was applied.",
                },
              },
            ],
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();

    // Open Decisions tab
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-decisions"]')!.click());
    await flush();

    expect(host.querySelectorAll('[data-testid="tw-decision-item"]').length).toBe(3);
    const repair = host.querySelector('[data-testid="tw-decision-item"][data-task-id="todo_c"]')!;
    expect(repair.querySelector("input[type=checkbox]")).toBeNull();
    expect(repair.textContent).not.toContain("Start fixes");
    // Select the group. The repair must stay outside the batch even though it also has a Wait option.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-decision-select-group-shared_cause:release"]')!.click());
    await flush();

    // Pick shared option "Wait" and submit batch
    const waitChip = [...host.querySelectorAll<HTMLButtonElement>('[data-testid="tw-batch-option-chip"]')].find(
      (b) => b.textContent === "Wait",
    )!;
    act(() => waitChip.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-decisions-submit-batch"]')!.click());
    await flush();

    expect(batchPayloads).toHaveLength(1);
    expect(batchPayloads[0]?.manager).toBe("team-mgr");
    expect(batchPayloads[0]?.body).toEqual({
      items: [
        {
          task_id: "todo_a",
          expected_ask_id: "todo:decision@2026-12-01T10:00:00Z",
          expected_asked_at: "2026-12-01T10:00:00Z",
          option: "Wait",
        },
        {
          task_id: "todo_b",
          expected_ask_id: "todo:decision@2026-12-01T10:05:00Z",
          expected_asked_at: "2026-12-01T10:05:00Z",
          option: "Wait",
        },
      ],
    });

    // Receipt shows 1 OK and 1 stale rejection with reason and recheck button
    const receipt = host.querySelector('[data-testid="tw-decisions-receipt"]')!;
    expect(receipt).not.toBeNull();
    const okRow = host.querySelector('[data-testid="tw-decision-receipt-item"][data-task-id="todo_a"]')!;
    const staleRow = host.querySelector('[data-testid="tw-decision-receipt-item"][data-task-id="todo_b"]')!;
    expect(okRow.getAttribute("data-ok")).toBe("true");
    expect(staleRow.getAttribute("data-ok")).toBe("false");
    expect(staleRow.getAttribute("data-error-code")).toBe("ask_stale");
    expect(staleRow.textContent).toContain("The pending question changed");

    const callsBeforeRecheck = groupsCalls;
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-decisions-recheck"]')!.click());
    await flush();
    expect(groupsCalls).toBeGreaterThan(callsBeforeRecheck);
  });

  it("supports bulk reorganize and dry-run retitle preview before applying", async () => {
    const reorgBodies: unknown[] = [];
    const retitleCalls: string[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(SAMPLE_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") {
          return json({ directions: [{ id: "dir_release", name: "Release" }] });
        }
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/reorganize" && init?.method === "POST") {
          reorgBodies.push(JSON.parse(String(init.body)));
          return json({
            updated: [
              { id: "todo_b", title: "API migration", part_of: "todo_a", direction_id: "dir_release" },
            ],
            transferred_ids: [],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/retitle" && init?.method === "POST") {
          retitleCalls.push(url.search);
          const dry = url.searchParams.get("dry_run") === "1";
          return json({
            dry_run: dry,
            todos: [
              {
                id: "todo_c",
                old_title: "Long verbose prompt title that should be cleaned up",
                new_title: "Run smoke tests",
              },
            ],
          });
        }
        return json({});
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();

    // Open Organize/Maintenance tab
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-maintenance"]')!.click());
    await flush();

    // Select todo_b, set parent=todo_a, direction=dir_release, include_children=true
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-check-todo_b"]')!.click());
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-reorg-parent-mode"]')!, "set"));
    await flush();
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-reorg-parent-target"]')!, "todo_a"));
    act(() => setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-reorg-direction-mode"]')!, "set"));
    await flush();
    act(() =>
      setSelectValue(host.querySelector<HTMLSelectElement>('[data-testid="tw-reorg-direction-target"]')!, "dir_release"),
    );
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-reorg-include-children"]')!.click());
    await flush();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-reorg-apply"]')!.click());
    await flush();

    expect(reorgBodies).toEqual([
      {
        ids: ["todo_b"],
        part_of: "todo_a",
        direction_id: "dir_release",
        include_children: true,
      },
    ]);
    expect(host.querySelector('[data-testid="tw-reorganize-receipt"]')).not.toBeNull();

    // Switch to Retitle sub-tab: Preview dry-run first, then Apply
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-maint-tab-retitle"]')!.click());
    await flush();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-retitle-preview-btn"]')!.click());
    await flush();
    expect(retitleCalls).toEqual(["?dry_run=1"]);
    expect(host.querySelector('[data-testid="tw-retitle-preview-list"]')?.textContent).toContain("Run smoke tests");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-retitle-apply-btn"]')!.click());
    await flush();
    expect(retitleCalls).toEqual(["?dry_run=1", ""]);
    expect(host.querySelector('[data-testid="tw-retitle-receipt"]')).not.toBeNull();
  });

  it("surfaces write-scope conflicts banner and navigates to involved tasks, and renders read-only merge train", async () => {
    const mergeTrainMethods: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(SAMPLE_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") {
          return json({
            conflicts: [
              {
                task_a: "todo_a",
                task_b: "todo_b",
                repo_key: "example/app",
                layer: "both",
                action: "serialize",
                static_overlaps: ["src/api"],
                runtime_files: ["src/api/handler.go"],
              },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/mergetrain") {
          mergeTrainMethods.push(init?.method ?? "GET");
          return json({
            repos: [
              {
                repo_key: "example/app",
                head: {
                  todo_id: "todo_a",
                  pr_number: 41,
                  pr_url: "https://github.com/example/app/pull/41",
                  state: "active",
                  policy: "auto_merge",
                  approved: true,
                  position: 1,
                  conflicts: false,
                  head_oid: "abc123456789",
                  checked_at: "2026-12-01T11:55:00Z",
                },
                queue: [
                  {
                    todo_id: "todo_b",
                    pr_number: 42,
                    pr_url: "https://github.com/example/app/pull/42",
                    state: "awaiting_approval",
                    policy: "human_review_required",
                    approved: false,
                    position: 2,
                    conflicts: true,
                  },
                ],
              },
            ],
            by_todo: {},
          });
        }
        return json({});
      }),
    );

    const onSelectTask = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="team-mgr"
          detailManager="team-mgr"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={onSelectTask}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();

    // Board shows conflict count badge and the conflicts notice, whose button opens the Conflicts tab
    expect(host.querySelector('[data-testid="tw-tab-conflicts"] [data-count-badge]')?.textContent).toBe("1");
    const notice = host.querySelector('[data-testid="tw-board-conflict-banner"]')!;
    expect(notice.hasAttribute("data-error-notice")).toBe(true);
    expect(notice.querySelector(".text-orange")).not.toBeNull();
    act(() => notice.querySelector<HTMLButtonElement>('[data-testid="tw-board-conflict-open"]')!.click());
    await flush();

    const conflictCard = host.querySelector('[data-testid="tw-conflict-card"]')!;
    expect(conflictCard.textContent).toContain("src/api/handler.go");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-conflict-task-todo_b"]')!.click());
    expect(onSelectTask).toHaveBeenCalledWith("todo_b", "team-mgr");

    // Open Read-Only Merge Train tab
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-tab-mergetrain"]')!.click());
    await flush();

    expect(mergeTrainMethods).toEqual(["GET"]);
    const items = host.querySelectorAll('[data-testid="tw-mergetrain-item"]');
    expect(items.length).toBe(2);
    expect(items[0]?.getAttribute("data-head")).toBe("true");
    expect(host.querySelector('[data-testid="tw-mergetrain-pr-link"]')?.getAttribute("href")).toBe(
      "https://github.com/example/app/pull/41",
    );
  });

  it("shows loading immediately on cold manager switch without flashing empty state (P4-6 fix)", async () => {
    let resolveMgrB!: (res: Response) => void;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        const headers = new Headers(init?.headers);
        const mgr = headers.get(MANAGER_HEADER);
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          if (mgr === "mgr-b") {
            return new Promise<Response>((resolve) => {
              resolveMgrB = resolve;
            });
          }
          return json(SAMPLE_BOARD);
        }
        if (url.pathname === "/api/v1/modules/task-workspace/write-conflicts") return json({ conflicts: [] });
        return json({ directions: [], repositories: [] });
      }),
    );

    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="mgr-a"
          detailManager="mgr-a"
          tasks={SAMPLE_TASKS}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-buckets"]')).not.toBeNull();

    // Cold switch to mgr-b: must show loading immediately and NEVER flash tw-empty
    act(() =>
      root.render(
        <TaskWorkspaceBoard
          manager="mgr-b"
          detailManager="mgr-b"
          tasks={[]}
          canWrite
          narrow={false}
          refreshTick={0}
          onSelectTask={vi.fn()}
          onSwitchToBasic={vi.fn()}
          onRefresh={vi.fn()}
          detailPane={<div />}
        />,
      ),
    );
    expect(host.querySelector('[data-testid="tw-loading"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-empty"]')).toBeNull();

    // Resolve mgr-b board
    resolveMgrB(
      new Response(JSON.stringify(SAMPLE_BOARD), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await flush();
    expect(host.querySelector('[data-testid="tw-loading"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-buckets"]')).not.toBeNull();
  });
});

describe("TaskWorkspaceDetailContext orchestration, causal trace, and abort-safe hydration (P4-7)", () => {
  it("orchestrates hierarchy PUT/DELETE with cycle feedback, split, merge, and cyclic/truncated causal trace", async () => {
    const hierarchyCalls: { method: string; body?: unknown }[] = [];
    const splitBodies: unknown[] = [];
    const mergeBodies: unknown[] = [];
    let traceFetches = 0;

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") return json(SAMPLE_BOARD);
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_b") {
          const method = init?.method ?? "GET";
          if (method === "GET") {
            return json({ task_id: "todo_b", part_of: "todo_a", children: [] });
          }
          if (method === "PUT") {
            const parsed = JSON.parse(String(init?.body));
            hierarchyCalls.push({ method, body: parsed });
            if (parsed.part_of === "todo_cycle") {
              return json({ error: "Hierarchy cannot contain a cycle." }, 400);
            }
            return json({ task_id: "todo_b", part_of: parsed.part_of });
          }
          if (method === "DELETE") {
            hierarchyCalls.push({ method });
            return json({ task_id: "todo_b", part_of: "" });
          }
        }
        if (url.pathname === "/api/v1/modules/task-workspace/tasks/todo_b/split" && init?.method === "POST") {
          splitBodies.push(JSON.parse(String(init.body)));
          return json({
            source_id: "todo_b",
            moved_blockers: 1,
            children: [
              { id: "todo_child_1", title: "Draft schema" },
              { id: "todo_child_2", title: "Run tests", after: ["todo_child_1"] },
            ],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/tasks/todo_b/merge" && init?.method === "POST") {
          mergeBodies.push(JSON.parse(String(init.body)));
          return json({
            target_id: "todo_b",
            source_id: "todo_c",
            reparented_children: ["todo_sub_c"],
            transferred_blockers: 1,
            transferred_links: 2,
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/tasks/todo_b/trace") {
          traceFetches++;
          const trace: WorkspaceTaskTrace = {
            task_id: "todo_b",
            manager: "team-mgr",
            truncated: true,
            nodes: [
              {
                kind: "task",
                id: "todo_b",
                events: [
                  { kind: "created", at: "2026-12-01T08:00:00Z", cause_ref: { kind: "task", id: "todo_a" } },
                  { kind: "started", at: "2026-12-01T09:00:00Z", cause_ref: { kind: "external_run", id: "ci/run-7" } },
                ],
              },
              {
                kind: "task",
                id: "todo_a",
                events: [
                  { kind: "created", at: "2026-12-01T07:00:00Z", cause_ref: { kind: "task", id: "todo_b" } },
                ],
              },
              { kind: "external_run", id: "ci/run-7" },
            ],
            edges: [
              { cause: { kind: "task", id: "todo_a" }, task_id: "todo_b", event_index: 0 },
              { cause: { kind: "external_run", id: "ci/run-7" }, task_id: "todo_b", event_index: 1 },
              { cause: { kind: "task", id: "todo_b" }, task_id: "todo_a", event_index: 0 },
            ],
          };
          return json(trace);
        }
        if (url.pathname === "/api/v1/tasks/todo_a") {
          return json({
            task: { ...BASE_DETAIL.task, id: "todo_a", title: "Release pipeline" },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          });
        }
        return json({});
      }),
    );

    const onOpenTask = vi.fn();
    const onMutated = vi.fn();
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_b"
          manager="team-mgr"
          detail={BASE_DETAIL}
          canWrite
          onOpenTask={onOpenTask}
          onMutated={onMutated}
        />,
      ),
    );
    await flush();

    // Trace is on-demand: not fetched yet!
    expect(traceFetches).toBe(0);

    // 1. Hierarchy: test self-loop rejection, server cycle error, valid PUT, and DELETE
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-hierarchy"]')!.click());
    await flush();
    // the parent editor is a fold, mounted when it opens
    const openParentEditor = () => {
      const trigger = host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-edit-parent-trigger"]')!;
      if (trigger.getAttribute("aria-expanded") === "false") act(() => trigger.click());
    };
    openParentEditor();
    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-hierarchy-parent-input"]')!, "todo_b"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-save"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-hierarchy-error"]')).not.toBeNull();
    expect(hierarchyCalls).toHaveLength(0);

    act(() =>
      setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-hierarchy-parent-input"]')!, "todo_cycle"),
    );
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-save"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-hierarchy-error"]')?.textContent).toContain("cycle");

    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-hierarchy-parent-input"]')!, "todo_c"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-save"]')!.click());
    await flush();
    expect(hierarchyCalls.at(-1)).toEqual({ method: "PUT", body: { part_of: "todo_c" } });

    openParentEditor();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-hierarchy-detach"]')!.click());
    await flush();
    expect(hierarchyCalls.at(-1)).toEqual({ method: "DELETE" });

    // 2. Split task
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-split"]')!.click());
    await flush();
    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-split-title-0"]')!, "Draft schema"));
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-split-copy-links-0"]')!.click());
    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-split-title-1"]')!, "Run tests"));
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-split-after-1-0"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-split-submit"]')!.click());
    await flush();

    expect(splitBodies).toEqual([
      {
        children: [
          { title: "Draft schema", priority: "normal", copy_repo_links: true },
          { title: "Run tests", priority: "normal", after_indices: [0] },
        ],
      },
    ]);
    expect(host.querySelector('[data-testid="tw-split-receipt"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-split-created-todo_child_1"]')!.click());
    expect(onOpenTask).toHaveBeenCalledWith("todo_child_1", "team-mgr");

    // 3. Merge task (requires confirmation)
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-merge"]')!.click());
    await flush();
    act(() => setInputValue(host.querySelector<HTMLInputElement>('[data-testid="tw-merge-source-input"]')!, "todo_c"));
    act(() => host.querySelector<HTMLInputElement>('[data-testid="tw-merge-force"]')!.click());
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-merge-request-btn"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="tw-merge-confirm-box"]')).not.toBeNull();
    expect(mergeBodies).toHaveLength(0);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-merge-confirm-btn"]')!.click());
    await flush();
    expect(mergeBodies).toEqual([{ source_id: "todo_c", force_with_active_agent: true }]);
    expect(host.querySelector('[data-testid="tw-merge-receipt"]')).not.toBeNull();

    // 4. Causal Trace: fetches on demand, handles cycles + truncation safely, and jumps to upstream task
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-orch-btn-trace"]')!.click());
    await flush();

    expect(traceFetches).toBe(1);
    expect(host.querySelector('[data-testid="tw-trace-truncated"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-trace-has-cycles"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-trace-cycle-badge"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="tw-trace-jump-todo_a"]')!.click());
    expect(onOpenTask).toHaveBeenCalledWith("todo_a", "team-mgr");
    expect(onMutated).toHaveBeenCalled();
  });

  it("retries cold-read title hydration on the same mounted instance after an aborted read (P4-6 fix)", async () => {
    let parentReadAttempts = 0;
    let firstAborted = false;
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/modules/task-workspace/board") {
          return json({
            ...SAMPLE_BOARD,
            status_groups: [],
            direction_groups: [],
            project_groups: [],
          });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/directions") return json({ directions: [] });
        if (url.pathname === "/api/v1/assistant/repositories") return json({ repositories: [] });
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_b") {
          return json({ task_id: "todo_b", part_of: "todo_remote_parent", children: [] });
        }
        if (url.pathname === "/api/v1/modules/task-workspace/hierarchy/todo_c") {
          return json({ task_id: "todo_c", part_of: "", children: [] });
        }
        if (url.pathname === "/api/v1/tasks/todo_remote_parent") {
          parentReadAttempts++;
          if (parentReadAttempts === 1) {
            return new Promise<Response>((_, reject) => {
              init?.signal?.addEventListener("abort", () => {
                firstAborted = true;
                reject(new DOMException("aborted", "AbortError"));
              });
            });
          }
          return json({
            task: { ...BASE_DETAIL.task, id: "todo_remote_parent", title: "Hydrated Parent Title" },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          });
        }
        return json({});
      }),
    );

    // 1. Mount todo_b: starts cold-reading todo_remote_parent (stays pending)
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_b"
          manager="team-mgr"
          detail={BASE_DETAIL}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(parentReadAttempts).toBe(1);
    expect(host.querySelector('[data-testid="tw-detail-parent"]')?.textContent).toContain("todo_remote_parent");

    // 2. Switch to todo_c on the SAME mounted instance -> aborts in-flight read for todo_remote_parent
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_c"
          manager="team-mgr"
          detail={{ ...BASE_DETAIL, task: { ...BASE_DETAIL.task, id: taskID("todo_c"), title: "Smoke tests" as never } }}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(firstAborted).toBe(true);

    // 3. Return to todo_b on the SAME mounted instance -> must retry hydration and show the resolved title!
    act(() =>
      root.render(
        <TaskWorkspaceDetailContext
          taskId="todo_b"
          manager="team-mgr"
          detail={BASE_DETAIL}
          canWrite
          onOpenTask={vi.fn()}
          onMutated={vi.fn()}
        />,
      ),
    );
    await flush();
    expect(parentReadAttempts).toBe(2);
    expect(host.querySelector('[data-testid="tw-detail-parent"]')?.textContent).toContain("Hydrated Parent Title");
  });
});

describe("buildCausalTraceView pure graph helper", () => {
  it("layers branching/diamond causes and detects cycles safely without infinite recursion", () => {
    const view = buildCausalTraceView({
      task_id: "t_root",
      manager: "default",
      truncated: true,
      nodes: [
        {
          kind: "task",
          id: "t_root",
          events: [
            { kind: "created", at: "2026-12-01T10:00:00Z", cause_ref: { kind: "task", id: "t_left" } },
            { kind: "started", at: "2026-12-01T10:01:00Z", cause_ref: { kind: "task", id: "t_right" } },
          ],
        },
        {
          kind: "task",
          id: "t_left",
          events: [{ kind: "created", at: "2026-12-01T09:00:00Z", cause_ref: { kind: "task", id: "t_shared" } }],
        },
        {
          kind: "task",
          id: "t_right",
          events: [{ kind: "created", at: "2026-12-01T09:05:00Z", cause_ref: { kind: "task", id: "t_shared" } }],
        },
        {
          kind: "task",
          id: "t_shared",
          events: [{ kind: "created", at: "2026-12-01T08:00:00Z", cause_ref: { kind: "task", id: "t_root" } }],
        },
      ],
      edges: [
        { cause: { kind: "task", id: "t_left" }, task_id: "t_root", event_index: 0 },
        { cause: { kind: "task", id: "t_right" }, task_id: "t_root", event_index: 1 },
        { cause: { kind: "task", id: "t_shared" }, task_id: "t_left", event_index: 0 },
        { cause: { kind: "task", id: "t_shared" }, task_id: "t_right", event_index: 0 },
        { cause: { kind: "task", id: "t_root" }, task_id: "t_shared", event_index: 0 },
      ],
    });

    expect(view.truncated).toBe(true);
    expect(view.nodeCount).toBe(4);
    expect(view.edgeCount).toBe(5);
    expect(view.layers.map((l) => l.depth)).toEqual([0, 1, 2]);
    expect(view.cycleEdges.length).toBe(1);
    const sharedNode = view.layers[2]?.nodes.find((n) => n.node.id === "t_shared");
    expect(sharedNode?.downstreamCount).toBe(2);
  });
});

describe("useTaskTitleHydration batched cold reads", () => {
  it("chains follow-up batches past maxBatch so all cold task titles resolve without retrying settled errors", async () => {
    const requested: string[] = [];
    const resolvers = new Map<string, (res: Response) => void>();

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        const id = url.pathname.split("/").pop() ?? "";
        requested.push(id);
        return new Promise<Response>((resolve) => {
          resolvers.set(id, resolve);
        });
      }),
    );

    const ids = ["todo_1", "todo_2", "todo_3", "todo_4", "todo_5", "todo_6"];
    function Harness() {
      const { resolveTaskTitle } = useTaskTitleHydration({
        taskIds: ids,
        manager: "team-mgr",
        owner: credentialOwner(),
        maxBatch: 4,
      });
      return (
        <div>
          {ids.map((id) => (
            <span key={id} data-testid={`title-${id}`}>
              {resolveTaskTitle(id)}
            </span>
          ))}
        </div>
      );
    }

    act(() => root.render(<Harness />));
    await flush();

    // First batch fetches exactly maxBatch (4) cold IDs
    expect(requested).toEqual(["todo_1", "todo_2", "todo_3", "todo_4"]);

    // Settle batch 1: 3 succeed, 1 returns deterministic 404
    for (const id of ["todo_1", "todo_2", "todo_3"]) {
      resolvers.get(id)?.(
        new Response(
          JSON.stringify({
            task: { ...BASE_DETAIL.task, id, title: `Title ${id}` },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );
    }
    resolvers.get("todo_4")?.(
      new Response(JSON.stringify({ error: "not found" }), {
        status: 404,
        headers: { "Content-Type": "application/json" },
      }),
    );
    await flush();

    // Follow-up batch automatically starts for the remaining 2 cold IDs (and does not retry todo_4)
    expect(requested).toEqual(["todo_1", "todo_2", "todo_3", "todo_4", "todo_5", "todo_6"]);

    for (const id of ["todo_5", "todo_6"]) {
      resolvers.get(id)?.(
        new Response(
          JSON.stringify({
            task: { ...BASE_DETAIL.task, id, title: `Title ${id}` },
            criteria: [],
            rounds: [],
            decisions: [],
            links: [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );
    }
    await flush();

    expect(host.querySelector('[data-testid="title-todo_1"]')?.textContent).toBe("Title todo_1");
    expect(host.querySelector('[data-testid="title-todo_4"]')?.textContent).toBe("todo_4");
    expect(host.querySelector('[data-testid="title-todo_5"]')?.textContent).toBe("Title todo_5");
    expect(host.querySelector('[data-testid="title-todo_6"]')?.textContent).toBe("Title todo_6");
    expect(requested).toHaveLength(6);
  });
});
