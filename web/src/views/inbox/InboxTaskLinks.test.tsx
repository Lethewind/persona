// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { resetInboxForTests, useInbox, type InboxItem } from "../../lib/inbox";
import { loadRoutedItem } from "../../lib/inbox-more";
import { inboxReturnTo } from "../../lib/inbox-nav";
import type { Todo } from "../../lib/todos";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { taskID, taskManagerID } from "../../lib/task-core-wire";
import { inboxWorkRoster, publishInboxWorkRoster } from "../../test/inbox-work-fixture";
import { Toasts } from "../../ui/atoms";
import { InboxDetail } from "./InboxDetail";
import { closeInboxTaskDialogs, InboxTaskDialogsHost } from "./InboxTaskDialogsHost";
import { InboxTaskLinks, taskLeaderRoute } from "./InboxTaskLinks";

let todos: Todo[] = [];
vi.mock("../../lib/store", async (original) => {
  const m = await original<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(select: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => select({ ...s, todos })) };
});
vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({ useTranslatePrefs: () => ({ enabled: false }), hubTranslation: () => undefined }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const item: InboxItem = { id: "example:event", source: "example", kind: "dm", account: "example", account_name: "Example", title: "A question", preview: "Please investigate", count: 1,
  agent: { state: "drafted", todo_id: "todo_linked", machine_id: "draft-box", session_id: "draft-processing" } };
const todo: Todo = { id: "todo_linked", title: "Investigate the report", created_at: "", updated_at: "", agents: [
  { machine_id: "worker", session_id: "old", title: "Previous round", linked_at: "" },
  { machine_id: "worker", session_id: "current", title: "Current investigation", linked_at: "" },
], lineage: [{ todo_id: "todo_linked", machine: "worker", session_id: "current", current: true, started: "" }] };
let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  settleRosterDefault();
  todos = [todo];
  history.replaceState(null, "", "/inbox/example%3Aevent");
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closeInboxTaskDialogs();
  setRoster(null);
  resetInboxForTests();
  vi.unstubAllGlobals();
});
const draw = (value = item) => act(() => root.render(<InboxDetail item={value} loaded />));

it("shows the linked task and current business Agent, and both links actually navigate", () => {
  draw();
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links.map((x) => x.textContent)).toEqual(["关联待办Investigate the report", "关联 AgentCurrent investigation"]);
  expect(links[0].getAttribute("href")).toBe("/todos?id=todo_linked");
  expect(links[1].getAttribute("href")).toBe("/s/worker/current");
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).not.toContain("Previous round");
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).not.toContain("draft-processing");
  act(() => links[0].click()); expect(location.pathname + location.search).toBe("/todos?id=todo_linked");
  act(() => links[1].click()); expect(location.pathname).toBe("/s/worker/current");
});

it("reads a missing legacy task title by ID from the item's assistant", async () => {
  const older = { ...todo, id: "closed-21", title: "Older completed task", agents: [], lineage: [], done_at: "2026-01-01T00:00:00Z" };
  todos = [];
  const fetcher = vi.fn(async (url: string, _init?: RequestInit) =>
    Response.json(url === "/api/v1/todos/closed-21" ? { todo: older } : {}));
  vi.stubGlobal("fetch", fetcher);
  const linkedItem = { ...item, manager: "other", agent: { ...item.agent!, todo_id: older.id } };
  await act(async () => root.render(<InboxTaskLinks item={linkedItem} />));

  const reads = fetcher.mock.calls.filter(([url]) => url.startsWith("/api/v1/todos"));
  expect(reads.map(([url]) => url)).toEqual(["/api/v1/todos/closed-21"]);
  expect(new Headers(reads[0]?.[1]?.headers).get("X-Persona-Manager")).toBe("other");
  expect(host.querySelector("[data-inbox-task-links] a")?.textContent).toContain(older.title);
});

it("keeps the task link while its Agent is starting and never substitutes an old worker", () => {
  todos = [{ ...todo, lineage: [{ todo_id: todo.id, current: true, started: "" }] }];
  draw();
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(1);
});

it("shows every explicitly sourced task and its current Agent after reload, without needing the legacy link", () => {
  todos = [
    { ...todo, inbox_item: item.id },
    { ...todo, id: "todo_second", title: "Check the fix", inbox_item: item.id,
      lineage: [{ todo_id: "todo_second", current: true, machine: "worker", session_id: "verify", agent: "Verification", started: "" }] },
    { ...todo, id: "unrelated", title: "Unrelated work" },
    { ...todo, id: "other_item", inbox_item: "other:event", title: "Another item" },
    { ...todo, id: "other_manager", manager: "other", inbox_item: item.id, title: "Another manager" },
  ];
  draw({ ...item, agent: undefined });
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links.map((x) => x.getAttribute("href"))).toEqual([
    "/todos?id=todo_linked", "/s/worker/current", "/todos?id=todo_second", "/s/worker/verify",
  ]);
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).not.toMatch(/Unrelated|Another|Previous|draft-processing/);
  act(() => root.unmount());
  root = createRoot(host);
  draw({ ...item, agent: undefined });
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(4);
  act(() => host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")[3].click());
  expect(location.pathname).toBe("/s/worker/verify");
});

it("deduplicates the legacy task link and follows its replacement worker", () => {
  todos = [{ ...todo, inbox_item: item.id, lineage: [
    { todo_id: todo.id, machine: "worker", session_id: "current", current: false, started: "" },
    { todo_id: todo.id, machine: "worker", session_id: "replacement", agent: "Replacement", current: true, started: "" },
  ] }];
  draw();
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links.map((x) => x.getAttribute("href"))).toEqual(["/todos?id=todo_linked", "/s/worker/replacement"]);
});

it("keeps source-only relationships scoped to the item's manager", () => {
  todos = [{ ...todo, inbox_item: item.id, manager: "other" }];
  draw({ ...item, agent: undefined });
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
  draw({ ...item, manager: "other", agent: undefined });
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(2);
});

it("uses active workers on an older hub without lineage, excluding released and failed Agents", () => {
  todos = [{ ...todo, lineage: undefined, agents: [todo.agents![1], { ...todo.agents![0], released_at: "2026-01-01" }, { ...todo.agents![0], session_id: "failed", start_error: "Unavailable" }] }];
  draw();
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(2);
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).toContain("Current investigation");
});

it("never borrows another manager's same-ID task, and updates when a link is cleared", () => {
  todos = [{ ...todo, manager: "other" }];
  draw();
  expect(host.querySelector("[data-inbox-task-links]")?.textContent).toBe("关联待办todo_linked");
  draw({ ...item, agent: { state: "skipped" } });
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
});

it("also shows task links above the event body", () => {
  draw({ ...item, status: "action", recap: "Investigating" });
  expect(host.querySelectorAll("[data-inbox-task-links] a")).toHaveLength(2);
});

it("renders compact auto-forward badge, linked to-do fallback title, and fallback reason", () => {
  todos = [];
  draw({
    ...item,
    agent: undefined,
    todo_forward: {
      todo_id: "todo_fwd_1",
      todo_title: "Fix PR #42",
      canonical_url: "https://github.com/example/repo/pull/42",
      match_kind: "pull_request",
      status: "fallback",
      reason: "machine box is offline",
      forwarded_at: "2026-11-21T12:00:00Z",
    },
  });
  const badge = host.querySelector("[data-inbox-todo-forward='fallback']");
  expect(badge).not.toBeNull();
  expect(badge?.textContent).toContain("machine box is offline");
  const links = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
  expect(links).toHaveLength(1);
  expect(links[0].getAttribute("href")).toBe("/todos?id=todo_fwd_1");
  expect(links[0].textContent).toContain("Fix PR #42");
});

it.each([
  ["en", "Routed to supervisor", "Forward failed", "The task is waiting", "No Agent is linked to this task", "No linked Agent is available", "The linked Agent has stopped", "The Agent's computer is offline"],
  ["zh-Hans", "已转给督办对话", "自动转发失败", "任务等待中", "此任务尚未关联 Agent", "没有可用的关联 Agent", "关联的 Agent 已停止", "Agent 所在的电脑已离线"],
  ["ja", "監督チャットに転送", "自動転送に失敗", "タスクは待機中です", "このタスクにエージェントが紐づいていません", "利用できるエージェントがいません", "紐づいているエージェントが停止しています", "エージェントのコンピューターがオフラインです"],
] as const)("renders routing feedback in %s and keeps diagnostics legible", async (lang, fallback, failed, parked, unlinked, unavailable, stopped, offline) => {
  await initI18n(lang);
  const renderForward = (status: "fallback" | "failed", reason: string) => {
    draw({ ...item, todo_forward: { status, reason, todo_id: todo.id } });
    return host.querySelector(`[data-inbox-todo-forward="${status}"]`)!;
  };
  try {
    for (const [reason, label] of [
      ["parked", parked], ["no bound agent on to-do", unlinked], ["no usable bound agent", unavailable],
      ["no_live_agent", unavailable], ["the bound Agent is stopped", stopped], ["stopped", stopped], ["offline", offline],
    ]) {
      const [badge, detail] = renderForward("fallback", reason).children;
      expect(badge.textContent).toBe(fallback);
      expect(badge.classList.contains("text-ink-2")).toBe(true);
      expect(badge.classList.contains("text-red")).toBe(false);
      expect(detail.textContent).toBe(label);
      expect(detail.getAttribute("title")).toBe(label);
    }
    const diagnostic = "parked (supervisor delivery failed)";
    const [badge, detail] = renderForward("failed", diagnostic).children;
    expect(badge.textContent).toBe(failed);
    expect(badge.classList.contains("text-red")).toBe(true);
    expect(detail.textContent).toBe(diagnostic);
    expect(renderForward("failed", "managed_<unknown>").lastElementChild?.textContent).toBe("managed_<unknown>");
  } finally {
    await initI18n("zh-Hans");
  }
});

it("prefers the manager's projection and distinguishes task links, following and personal to-dos", () => {
  publishInboxWorkRoster();
  draw({
    ...item,
    linked_tasks: [
      { id: taskID("task-followed"), title: "Follow the release", phase: "working", via: "entity", binding_id: "binding", following: true },
      { id: taskID("task-reported"), title: "Review the report", phase: "idle", via: "forward" },
    ],
    linked_personal_todos: [{ id: "todo-personal", title: "Save the notes", done: false }],
  });

  const section = host.querySelector("[data-inbox-task-links]")!;
  expect([...section.querySelectorAll("a")].map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
    ["关联任务Follow the release", "/tasks/task-followed?manager=assistant"],
    ["关联任务Review the report", "/tasks/task-reported?manager=assistant"],
    ["已加入待办Save the notes", "/personal-todos/items/todo-personal?manager=assistant"],
  ]);
  expect(section.textContent).toContain("持续跟进中");
  expect([...section.querySelectorAll('[data-inbox-task-link="task-followed"] button')].map((x) => x.textContent)).toEqual(["停止跟进"]);
  expect([...section.querySelectorAll('[data-inbox-task-link="task-reported"] button')].map((x) => x.textContent)).toEqual(["改绑", "解除关联"]);
  expect(section.textContent).not.toMatch(/Current investigation|Investigate the report/);
});

it("keeps an existing personal to-do readable when its assistant disables the module", () => {
  publishInboxWorkRoster();
  draw({ ...item, manager: "work", linked_personal_todos: [{ id: "todo-personal", title: "Save the notes", done: true }] });
  const section = host.querySelector("[data-inbox-task-links]")!;
  expect(section.textContent).toBe("已加入待办Save the notes");
  expect(section.querySelector("a")).toBeNull();
});

it("routes legacy agent and forwarding links to Tasks when the older manager advertises the Task Kernel", () => {
  publishInboxWorkRoster();
  draw({ ...item, manager: "older", todo_forward: { todo_id: "forwarded", todo_title: "A forwarded task", status: "forwarded" } });
  expect([...host.querySelectorAll("[data-inbox-task-links] a")].map((a) => a.getAttribute("href"))).toEqual([
    "/tasks/todo_linked?manager=older", "/tasks/forwarded?manager=older",
  ]);
  draw({ ...item, manager: "older", linked_tasks: [] });
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
});

it("unlinks static and entity associations on the owning assistant and refreshes a history item", async () => {
  const current: InboxItem = {
    ...item, manager: "work", agent: undefined, done_at: "2026-01-01T00:00:00Z",
    linked_tasks: [
      { id: taskID("static"), title: "Static association", phase: "idle", via: "link" },
      { id: taskID("entity"), title: "Entity association", phase: "working", via: "entity", binding_id: "binding/2", following: true },
    ],
  };
  const requests: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    requests.push(`${init?.method ?? "GET"} ${path} ${new Headers(init?.headers).get("X-Persona-Manager")}`);
    if (init?.method === "DELETE") {
      if (path.includes("/tasks/")) current.linked_tasks = current.linked_tasks?.filter((link) => !path.includes(`/tasks/${link.id}/`));
      return new Response(null, { status: 204 });
    }
    return Response.json({ ...current, manager: undefined, linked_tasks: current.linked_tasks?.length ? current.linked_tasks : undefined });
  }));
  publishInboxWorkRoster();
  function HistoricalLinks() {
    const row = useInbox((s) => s.history[0]);
    return row ? <InboxTaskLinks item={row} /> : null;
  }
  await act(async () => loadRoutedItem(current.id, current.manager));
  await act(async () => root.render(<HistoricalLinks />));
  const press = async (label: string) => {
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;
    await act(async () => button.click());
  };
  requests.length = 0;
  await press("解除关联");
  expect(host.textContent).not.toContain("Static association");
  expect(host.textContent).toContain("Entity association");
  await press("停止跟进");
  expect(host.querySelector("[data-inbox-task-links]")).toBeNull();
  expect(requests).toEqual([
    "DELETE /api/v1/tasks/static/inbox-items/example%3Aevent work",
    "GET /api/v1/inbox/example:event work",
    "DELETE /api/v1/assistant/external-source-bindings/binding%2F2 work",
    "DELETE /api/v1/tasks/entity/inbox-items/example%3Aevent work",
    "GET /api/v1/inbox/example:event work",
  ]);
});

it.each([
  ["en", "Possibly related", "Linked task", "Confirm", "Rebind", "Not this", "Unlink"],
  ["zh-Hans", "可能相关", "关联任务", "确认关联", "改绑", "不是这个", "解除关联"],
  ["ja", "関連候補", "関連するタスク", "関連付けを確定", "付け替え", "対象外", "関連付けを解除"],
] as const)(
  "distinguishes suggested vs confirmed links in %s, treats omitted link_state as confirmed, and hides controls when tasksInbox is off",
  async (lang, suggestedLabel, confirmedLabel, confirmLabel, rebindLabel, dismissLabel, unlinkLabel) => {
    await initI18n(lang);
    try {
      publishInboxWorkRoster();
      draw({
        ...item,
        agent: undefined,
        linked_tasks: [
          { id: taskID("task-a-suggested"), title: "Candidate task", phase: "working", via: "link", link_id: "lnk_1", link_state: "suggested", source_kind: "judge", confidence: "medium" },
          { id: taskID("task-b-legacy"), title: "Legacy confirmed task", phase: "idle", via: "agent" },
          { id: taskID("task-c-confirmed"), title: "Confirmed forward task", phase: "working", via: "forward", link_state: "confirmed", source_kind: "forward" },
        ],
      });

      const rows = [...host.querySelectorAll<HTMLElement>("[data-inbox-task-link]")];
      // Confirmed links appear ahead of suggested candidates; legacy omitted link_state is treated as confirmed.
      expect(rows.map((r) => [r.dataset.inboxTaskLink, r.dataset.linkState, r.dataset.linkVia])).toEqual([
        ["task-b-legacy", "confirmed", "agent"],
        ["task-c-confirmed", "confirmed", "forward"],
        ["task-a-suggested", "suggested", "link"],
      ]);

      expect(rows[0]!.textContent).toContain(confirmedLabel);
      expect(rows[0]!.textContent).not.toContain(suggestedLabel);
      expect([...rows[0]!.querySelectorAll("button")].map((b) => b.textContent)).toEqual([rebindLabel, unlinkLabel]);

      expect(rows[1]!.textContent).toContain(confirmedLabel);
      expect([...rows[1]!.querySelectorAll("button")].map((b) => b.textContent)).toEqual([rebindLabel, unlinkLabel]);

      expect(rows[2]!.textContent).toContain(suggestedLabel);
      expect(rows[2]!.textContent).not.toContain(confirmedLabel);
      expect([...rows[2]!.querySelectorAll("button")].map((b) => b.textContent)).toEqual([confirmLabel, rebindLabel, dismissLabel]);

      // Older manager without tasks_inbox_v1: still distinguishes suggested visually, hides governance buttons.
      draw({
        ...item,
        manager: "older",
        agent: undefined,
        linked_tasks: [
          { id: taskID("task-a-suggested"), title: "Candidate task", phase: "working", via: "link", link_state: "suggested" },
        ],
      });
      const olderRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-a-suggested"]')!;
      expect(olderRow.dataset.linkState).toBe("suggested");
      expect(olderRow.textContent).toContain(suggestedLabel);
      expect(olderRow.textContent).not.toContain(confirmedLabel);
      expect(olderRow.querySelectorAll("button")).toHaveLength(0);
    } finally {
      await initI18n("zh-Hans");
    }
  },
);

it("confirms and dismisses suggested links, unlinks via=agent/forward, and handles failures with friendly errorText", async () => {
  let current: InboxItem = {
    ...item,
    manager: "work",
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-sugg"), title: "Suggested task", phase: "working", via: "link", link_id: "lnk_sugg", link_state: "suggested", source_kind: "judge", confidence: "high" },
      { id: taskID("task-sugg-2"), title: "Wrong candidate", phase: "idle", via: "link", link_id: "lnk_wrong", link_state: "suggested", source_kind: "judge", confidence: "low" },
      { id: taskID("task-agent"), title: "Agent task", phase: "working", via: "agent", link_state: "confirmed", source_kind: "handoff" },
    ],
  };
  let failNextConfirm = true;
  const requests: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    const method = init?.method ?? "GET";
    requests.push(`${method} ${path} ${new Headers(init?.headers).get("X-Persona-Manager")}`);
    if (method === "POST" && path.endsWith("/confirm")) {
      if (failNextConfirm) {
        failNextConfirm = false;
        return Response.json({ error: "task link already archived" }, { status: 409 });
      }
      current = {
        ...current,
        linked_tasks: current.linked_tasks?.map((l) =>
          path.includes(`/tasks/${l.id}/`) ? { ...l, link_state: "confirmed", source_kind: "manual" } : l,
        ),
      };
      return Response.json({ link: { id: "lnk_sugg", kind: "inbox_item", external_ref: `inbox:${current.id}`, role: "context", created_at: "", updated_at: "" } });
    }
    if (method === "DELETE" && path.includes("/tasks/")) {
      current = {
        ...current,
        linked_tasks: current.linked_tasks?.filter((l) => !path.includes(`/tasks/${l.id}/`)),
      };
      return new Response(null, { status: 204 });
    }
    return Response.json({ ...current, manager: undefined, linked_tasks: current.linked_tasks?.length ? current.linked_tasks : undefined });
  }));

  publishInboxWorkRoster();
  function LiveLinks() {
    const row = useInbox((s) => s.history[0]);
    return (
      <>
        {row ? <InboxTaskLinks item={row} /> : null}
        <Toasts />
      </>
    );
  }
  await act(async () => loadRoutedItem(current.id, current.manager));
  await act(async () => root.render(<LiveLinks />));
  requests.length = 0;

  // 1. Confirm failure shows friendly errorText and keeps suggested state intact.
  const confirmBtn = host.querySelector<HTMLButtonElement>('[data-inbox-task-link="task-sugg"] [data-task-action="confirm"]')!;
  await act(async () => confirmBtn.click());
  expect(document.body.textContent).toContain("无法确认任务关联。task link already archived");
  expect(host.querySelector<HTMLElement>('[data-inbox-task-link="task-sugg"]')?.dataset.linkState).toBe("suggested");

  // 2. Retry confirm succeeds -> transitions to confirmed and shows ok toast.
  await act(async () => host.querySelector<HTMLButtonElement>('[data-inbox-task-link="task-sugg"] [data-task-action="confirm"]')!.click());
  expect(host.querySelector<HTMLElement>('[data-inbox-task-link="task-sugg"]')?.dataset.linkState).toBe("confirmed");
  expect(document.body.textContent).toContain("已确认关联到「Suggested task」");

  // 3. Dismiss second suggested candidate -> calls DELETE tombstone and removes it.
  await act(async () => host.querySelector<HTMLButtonElement>('[data-inbox-task-link="task-sugg-2"] [data-task-action="dismiss"]')!.click());
  expect(host.querySelector('[data-inbox-task-link="task-sugg-2"]')).toBeNull();

  // 4. Unlink via="agent" -> calls DELETE tombstone and removes it.
  await act(async () => host.querySelector<HTMLButtonElement>('[data-inbox-task-link="task-agent"] [data-task-action="unlink"]')!.click());
  expect(host.querySelector('[data-inbox-task-link="task-agent"]')).toBeNull();

  expect(requests).toEqual([
    "POST /api/v1/tasks/task-sugg/inbox-items/example%3Aevent/confirm work",
    "GET /api/v1/inbox/example:event work",
    "POST /api/v1/tasks/task-sugg/inbox-items/example%3Aevent/confirm work",
    "GET /api/v1/inbox/example:event work",
    "DELETE /api/v1/tasks/task-sugg-2/inbox-items/example%3Aevent work",
    "GET /api/v1/inbox/example:event work",
    "DELETE /api/v1/tasks/task-agent/inbox-items/example%3Aevent work",
    "GET /api/v1/inbox/example:event work",
  ]);
});

it("disables all row actions and blocks synchronous double-clicks while a mutation is in flight", async () => {
  let resolveConfirm!: () => void;
  let confirmCalls = 0;
  const current: InboxItem = {
    ...item,
    manager: "work",
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-sugg"), title: "Candidate task", phase: "working", via: "link", link_state: "suggested" },
      { id: taskID("task-other"), title: "Other linked task", phase: "idle", via: "forward", link_state: "confirmed" },
    ],
  };
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    if (init?.method === "POST" && path.endsWith("/confirm")) {
      confirmCalls += 1;
      await new Promise<void>((r) => { resolveConfirm = r; });
      return Response.json({ link: { id: "lnk_1", kind: "inbox_item", external_ref: `inbox:${current.id}`, role: "context", created_at: "", updated_at: "" } });
    }
    return Response.json({ ...current, manager: undefined });
  }));

  publishInboxWorkRoster();
  draw(current);

  const confirmBtn = host.querySelector<HTMLButtonElement>('[data-inbox-task-link="task-sugg"] [data-task-action="confirm"]')!;
  const allButtons = () => [...host.querySelectorAll<HTMLButtonElement>("[data-inbox-task-links] button")];

  // Synchronous double-click before state updates only sends one request.
  act(() => {
    confirmBtn.click();
    confirmBtn.click();
  });
  expect(confirmCalls).toBe(1);
  expect(allButtons().every((b) => b.disabled)).toBe(true);
  expect(confirmBtn.getAttribute("aria-busy")).toBe("true");

  await act(async () => {
    resolveConfirm();
    await Promise.resolve();
  });
  expect(allButtons().every((b) => !b.disabled)).toBe(true);
});

it("opens the lazy Rebind dialog from InboxTaskLinks, submits rebind, and refreshes the item", async () => {
  let current: InboxItem = {
    ...item,
    manager: "work",
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-old"), title: "Old forward task", phase: "working", via: "forward", link_state: "confirmed" },
    ],
  };
  const calls: { method: string; path: string; manager: string | null; body?: unknown }[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, path, manager: new Headers(init?.headers).get("X-Persona-Manager"), body });
    if (path === "/api/v1/tasks") {
      return Response.json({
        tasks: [
          { id: taskID("task-old"), manager: taskManagerID("work"), title: "Old forward task", phase: "working", updated_at: "" },
          { id: taskID("task-new"), manager: taskManagerID("work"), title: "New target task", phase: "needs_you", updated_at: "" },
        ],
        counts: { open: 2, closed: 0, needs_you: 1 },
      });
    }
    if (method === "POST" && path.endsWith("/rebind")) {
      current = {
        ...current,
        linked_tasks: [{ id: taskID("task-new"), title: "New target task", phase: "needs_you", via: "link", link_state: "confirmed", source_kind: "manual" }],
      };
      return Response.json({ link: { id: "lnk_rebound", kind: "inbox_item", external_ref: `inbox:${current.id}`, role: "context", created_at: "", updated_at: "" } });
    }
    return Response.json({ ...current, manager: undefined });
  }));

  publishInboxWorkRoster();
  function LiveWithHost() {
    const row = useInbox((s) => s.history[0]);
    return (
      <>
        {row ? <InboxTaskLinks item={row} /> : null}
        <InboxTaskDialogsHost />
        <Toasts />
      </>
    );
  }
  await act(async () => loadRoutedItem(current.id, current.manager));
  await act(async () => root.render(<LiveWithHost />));
  calls.length = 0;

  await act(async () => host.querySelector<HTMLButtonElement>('[data-inbox-task-link="task-old"] [data-task-action="rebind"]')!.click());
  await vi.waitFor(() => {
    expect(document.querySelector('[data-testid="inbox-link-task-option"][data-task-id="task-old"]')).not.toBeNull();
  });

  const oldOpt = document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-option"][data-task-id="task-old"]')!;
  const newOpt = document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-option"][data-task-id="task-new"]')!;
  expect(oldOpt.disabled).toBe(true);
  expect(newOpt.disabled).toBe(false);

  act(() => newOpt.click());
  await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="inbox-link-task-submit"]')!.click());
  await vi.waitFor(() => {
    expect(host.querySelector('[data-inbox-task-link="task-new"]')).not.toBeNull();
  });

  expect(calls.find((c) => c.method === "POST" && c.path.endsWith("/rebind"))).toEqual({
    method: "POST",
    path: "/api/v1/tasks/task-old/inbox-items/example%3Aevent/rebind",
    manager: "work",
    body: { to_task_id: "task-new" },
  });
  expect(host.querySelector('[data-inbox-task-link="task-old"]')).toBeNull();
  expect(host.querySelector('[data-inbox-task-link="task-new"]')?.textContent).toContain("New target task");
  expect(document.body.textContent).toContain("已改绑到「New target task」");
});

it("surfaces dismiss and refresh failures via friendly errorText toasts without raw stacks", async () => {
  const current: InboxItem = {
    ...item,
    manager: "work",
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-sugg"), title: "Candidate task", phase: "working", via: "link", link_state: "suggested" },
    ],
  };
  let failRefresh = false;
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    if (init?.method === "DELETE") {
      return Response.json({ error: "permission denied" }, { status: 403 });
    }
    if (init?.method === "POST" && path.endsWith("/confirm")) {
      failRefresh = true;
      return Response.json({ link: { id: "lnk_1", kind: "inbox_item", external_ref: `inbox:${current.id}`, role: "context", created_at: "", updated_at: "" } });
    }
    if (failRefresh) {
      return Response.json({ error: "temporary timeout" }, { status: 503 });
    }
    return Response.json({ ...current, manager: undefined });
  }));

  publishInboxWorkRoster();
  act(() => {
    root.render(
      <>
        <InboxTaskLinks item={current} />
        <Toasts />
      </>,
    );
  });

  await act(async () => host.querySelector<HTMLButtonElement>('[data-task-action="dismiss"]')!.click());
  expect(document.body.textContent).toContain("无法忽略此关联建议。permission denied");
  expect(document.body.textContent).not.toMatch(/at\s+\w+\s*\(/);

  await act(async () => host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')!.click());
  expect(document.body.textContent).toContain("无法刷新关联内容。");
  expect(document.body.textContent).toContain("temporary timeout");
});

it("keeps per-item pending state isolated across item switches and manager-stamp normalization", async () => {
  let resolveA!: () => void;
  let resolveB!: () => void;
  let confirmCallsA = 0;
  let confirmCallsB = 0;
  const itemA: InboxItem = {
    ...item,
    id: "example:item-a",
    manager: undefined,
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-a"), title: "Task A", phase: "working", via: "link", link_state: "suggested" },
    ],
  };
  const itemB: InboxItem = {
    ...item,
    id: "example:item-b",
    manager: "assistant",
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-b"), title: "Task B", phase: "working", via: "link", link_state: "suggested" },
    ],
  };
  vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
    const path = new URL(input, location.origin).pathname;
    if (path === "/api/v1/managers") return Response.json(inboxWorkRoster);
    if (init?.method === "POST" && path.includes("/tasks/task-a/")) {
      confirmCallsA += 1;
      await new Promise<void>((r) => { resolveA = r; });
      return Response.json({ link: { id: "lnk_a", kind: "inbox_item", external_ref: `inbox:${itemA.id}`, role: "context", created_at: "", updated_at: "" } });
    }
    if (init?.method === "POST" && path.includes("/tasks/task-b/")) {
      confirmCallsB += 1;
      await new Promise<void>((r) => { resolveB = r; });
      return Response.json({ link: { id: "lnk_b", kind: "inbox_item", external_ref: `inbox:${itemB.id}`, role: "context", created_at: "", updated_at: "" } });
    }
    return Response.json({ ...(path.includes("item-b") ? itemB : itemA), manager: undefined });
  }));

  publishInboxWorkRoster();
  // Render same InboxTaskLinks instance across itemA -> itemB -> itemA (stamped).
  act(() => root.render(<InboxTaskLinks item={itemA} />));
  act(() => host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')!.click());
  expect(confirmCallsA).toBe(1);
  expect(host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')?.disabled).toBe(true);
  expect(host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')?.getAttribute("aria-busy")).toBe("true");

  // Switch to itemB on same instance -> itemB is NOT blocked by itemA, triggers its own in-flight confirm.
  act(() => root.render(<InboxTaskLinks item={itemB} />));
  const confirmB = host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')!;
  expect(confirmB.disabled).toBe(false);
  act(() => confirmB.click());
  expect(confirmCallsB).toBe(1);
  expect(host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')?.disabled).toBe(true);

  // Switch back to itemA (now stamped with manager="assistant") -> STILL shows disabled + aria-busy and blocks re-click.
  act(() => root.render(<InboxTaskLinks item={{ ...itemA, manager: "assistant" }} />));
  const confirmA = host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')!;
  expect(confirmA.disabled).toBe(true);
  expect(confirmA.getAttribute("aria-busy")).toBe("true");
  act(() => confirmA.click());
  expect(confirmCallsA).toBe(1);

  // Resolve itemA -> itemA unlocks while itemB stays in-flight; then resolve itemB.
  await act(async () => {
    resolveA();
    await Promise.resolve();
  });
  expect(host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')?.disabled).toBe(false);

  act(() => root.render(<InboxTaskLinks item={itemB} />));
  expect(host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')?.disabled).toBe(true);
  await act(async () => {
    resolveB();
    await Promise.resolve();
  });
  expect(host.querySelector<HTMLButtonElement>('[data-task-action="confirm"]')?.disabled).toBe(false);
});

it("omits governance buttons for via=entity without binding_id, treats entity links as confirmed defensively, and labels task groups", () => {
  publishInboxWorkRoster();
  draw({
    ...item,
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-entity-nobind"), title: "Entity without binding", phase: "working", via: "entity" },
      { id: taskID("task-entity-weird"), title: "Entity with suggested flag", phase: "working", via: "entity", binding_id: "b_1", following: true, link_state: "suggested" },
    ],
  });

  const noBindRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-entity-nobind"]')!;
  expect(noBindRow.getAttribute("role")).toBe("group");
  expect(noBindRow.getAttribute("aria-label")).toBe("Entity without binding");
  expect(noBindRow.querySelectorAll("button")).toHaveLength(0);

  const weirdRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-entity-weird"]')!;
  expect(weirdRow.getAttribute("role")).toBe("group");
  expect(weirdRow.getAttribute("aria-label")).toBe("Entity with suggested flag");
  expect(weirdRow.dataset.linkState).toBe("confirmed");
  expect(weirdRow.textContent).toContain("持续跟进中");
  expect(weirdRow.textContent).not.toContain("可能相关");
  expect([...weirdRow.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["停止跟进"]);
});

it.each([
  ["en", "Open leader session: Platform Lead", "Leader session", "Open leader session"],
  ["zh-Hans", "打开负责人会话：Platform Lead", "负责人会话", "打开负责人会话"],
  ["ja", "リーダーセッションを開く：Platform Lead", "リーダーセッション", "リーダーセッションを開く"],
] as const)(
  "renders read-time status_line, Leader badge, and non-nested Leader session deep-link in %s",
  async (lang, expectedAriaLabel, expectedFallbackLabel, expectedUnnamedAriaLabel) => {
    await initI18n(lang);
    try {
      publishInboxWorkRoster();
      draw({
        ...item,
        agent: undefined,
        linked_tasks: [
          {
            id: taskID("task-stage3"),
            title: "Ship OAuth fix",
            phase: "working",
            via: "link",
            link_state: "confirmed",
            progress_state: "working",
            progress_summary: "Running CI checks",
            progress_on: "PR #42",
            progress_at: "2026-12-07T01:00:00Z",
            leader_name: "Platform Lead",
            leader_machine_id: "box-1",
            leader_session_id: "sess-leader-1",
            status_line: "Running CI checks on PR #42",
          },
          {
            id: taskID("task-review"),
            title: "Review release notes",
            phase: "pending_review",
            via: "forward",
            link_state: "confirmed",
            progress_state: "done_for_review",
            leader_machine_id: "box-2",
            leader_session_id: "sess-leader-2",
            status_line: "Ready for review",
          },
          {
            id: taskID("task-stuck"),
            title: "Unblock migration",
            phase: "needs_you",
            via: "link",
            link_state: "confirmed",
            progress_state: "stuck",
            status_line: "Blocked on schema approval",
          },
          {
            id: taskID("task-suggested-stage3"),
            title: "Candidate task",
            phase: "needs_you",
            via: "link",
            link_state: "suggested",
            progress_state: "waiting_on_you",
            leader_name: "Release Lead",
            status_line: "Waiting on your approval",
          },
        ],
      });

      const confirmedRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-stage3"]')!;
      const statusLine = confirmedRow.querySelector<HTMLElement>('[data-task-status-line="working"]')!;
      expect(statusLine).not.toBeNull();
      expect(statusLine.textContent).toBe("Running CI checks on PR #42");
      expect(statusLine.getAttribute("title")).toBe("Running CI checks on PR #42");

      const leaderLink = confirmedRow.querySelector<HTMLAnchorElement>('a[data-task-leader-link="task-stage3"]')!;
      expect(leaderLink).not.toBeNull();
      expect(leaderLink.textContent).toBe("Platform Lead");
      expect(leaderLink.getAttribute("href")).toBe("/s/box-1/sess-leader-1");
      expect(leaderLink.getAttribute("aria-label")).toBe(expectedAriaLabel);
      expect(leaderLink.getAttribute("title")).toBe(expectedAriaLabel);
      expect(leaderLink.className).toContain("focus-visible:rounded-full!");
      expect(leaderLink.className).not.toContain("focus-visible:outline-2");
      expect(leaderLink.className).not.toContain("focus-visible:outline-accent");
      expect(leaderLink.closest(".truncate")).toBeNull();

      // Verify zero nested <a> tags across all rendered task & leader links.
      const allAnchors = [...host.querySelectorAll<HTMLAnchorElement>("[data-inbox-task-links] a")];
      expect(allAnchors.length).toBe(6);
      for (const anchor of allAnchors) {
        expect(anchor.querySelector("a")).toBeNull();
        expect(anchor.parentElement?.closest("a")).toBeNull();
      }

      // Leader with session IDs but no leader_name uses localized fallback label, action-oriented aria-label, and no redundant title.
      const reviewRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-review"]')!;
      expect(reviewRow.querySelector('[data-task-status-line="done_for_review"]')?.className).toContain("text-green");
      const fallbackLeader = reviewRow.querySelector<HTMLAnchorElement>('a[data-task-leader-link="task-review"]')!;
      expect(fallbackLeader.textContent).toBe(expectedFallbackLabel);
      expect(fallbackLeader.getAttribute("aria-label")).toBe(expectedUnnamedAriaLabel);
      expect(fallbackLeader.getAttribute("title")).toBeNull();
      expect(fallbackLeader.getAttribute("href")).toBe("/s/box-2/sess-leader-2");

      // Stuck progress uses danger text token.
      const stuckRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-stuck"]')!;
      expect(stuckRow.querySelector('[data-task-status-line="stuck"]')?.className).toContain("text-red");

      // Suggested task renders muted status_line and static Leader badge (not a broken link) while keeping governance buttons.
      const suggestedRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-suggested-stage3"]')!;
      const suggestedStatus = suggestedRow.querySelector<HTMLElement>('[data-task-status-line="waiting_on_you"]')!;
      expect(suggestedStatus.textContent).toBe("Waiting on your approval");
      expect(suggestedStatus.className).toContain("text-ink-3");
      const staticLeader = suggestedRow.querySelector<HTMLElement>('[data-task-leader="Release Lead"]')!;
      expect(staticLeader.tagName).toBe("SPAN");
      expect(suggestedRow.querySelector("[data-task-leader-link]")).toBeNull();
      expect(suggestedRow.querySelectorAll("button")).toHaveLength(3);

      // Modifier click keeps native new-tab behavior; plain click navigates to the Leader session route and records Inbox return state.
      act(() => { leaderLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, metaKey: true })); });
      expect(location.pathname).toBe("/inbox/example%3Aevent");
      act(() => leaderLink.click());
      expect(location.pathname).toBe("/s/box-1/sess-leader-1");
      expect(inboxReturnTo(history.state)).toEqual({ id: "example:event" });
    } finally {
      await initI18n("zh-Hans");
    }
  },
);

it("degrades silently on N-1 payloads without Stage 3 fields and unknown progress_state values", () => {
  publishInboxWorkRoster();
  draw({
    ...item,
    agent: undefined,
    linked_tasks: [
      { id: taskID("task-n1"), title: "Legacy projection task", phase: "working", via: "link", link_state: "confirmed" },
      { id: taskID("task-blank"), title: "Blank projection task", phase: "idle", via: "link", status_line: "   ", leader_name: "  ", leader_machine_id: "m1", leader_session_id: "   " },
      { id: taskID("task-future"), title: "Future state task", phase: "working", via: "link", progress_state: "future_v2", status_line: "Custom future status" },
    ],
  });

  const n1Row = host.querySelector<HTMLElement>('[data-inbox-task-link="task-n1"]')!;
  expect(n1Row.querySelector("[data-task-status-line]")).toBeNull();
  expect(n1Row.querySelector("[data-task-leader]")).toBeNull();
  expect(n1Row.querySelectorAll("a")).toHaveLength(1);
  expect(n1Row.querySelectorAll("button")).toHaveLength(2);

  const blankRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-blank"]')!;
  expect(blankRow.querySelector("[data-task-status-line]")).toBeNull();
  expect(blankRow.querySelector("[data-task-leader]")).toBeNull();
  expect(blankRow.querySelector("[data-task-leader-link]")).toBeNull();

  const futureRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-future"]')!;
  const futureStatus = futureRow.querySelector<HTMLElement>('[data-task-status-line="future_v2"]')!;
  expect(futureStatus.textContent).toBe("Custom future status");
  expect(futureStatus.className).toContain("text-ink-3");
});

it("rejects traversal and control-character route segments in taskLeaderRoute while allowing slashes in session_id", () => {
  const baseTask = { id: taskID("task-seg"), title: "Segment guard", phase: "working" as const, via: "link" as const };
  for (const [mid, sid] of [
    [".", "sess-1"],
    ["..", "sess-1"],
    ["box-1", "."],
    ["box-1", ".."],
    ["box\n1", "sess-1"],
    ["box-1", "sess\u00001"],
    ["box-1", "sess\u001f1"],
    ["box-1", "sess\u007f1"],
  ] as const) {
    expect(taskLeaderRoute({ ...baseTask, leader_machine_id: mid, leader_session_id: sid })).toBeUndefined();
  }

  expect(taskLeaderRoute({ ...baseTask, leader_machine_id: "box-1", leader_session_id: "team/leader-1" })).toEqual({
    name: "session",
    mid: "box-1",
    sid: "team/leader-1",
  });

  publishInboxWorkRoster();
  draw({
    ...item,
    agent: undefined,
    linked_tasks: [
      { ...baseTask, id: taskID("task-dotdot"), leader_name: "Unsafe Lead", leader_machine_id: "..", leader_session_id: "admin" },
      { ...baseTask, id: taskID("task-ctrl"), leader_machine_id: "box-1", leader_session_id: "bad\u0007id" },
      { ...baseTask, id: taskID("task-slash"), leader_name: "Slash Lead", leader_machine_id: "box-1", leader_session_id: "team/leader-1" },
    ],
  });

  // Invalid segments degrade to a static badge when leader_name exists, or nothing when unnamed.
  const dotdotRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-dotdot"]')!;
  expect(dotdotRow.querySelector('[data-task-leader="Unsafe Lead"]')?.tagName).toBe("SPAN");
  expect(dotdotRow.querySelector("[data-task-leader-link]")).toBeNull();

  const ctrlRow = host.querySelector<HTMLElement>('[data-inbox-task-link="task-ctrl"]')!;
  expect(ctrlRow.querySelector("[data-task-leader]")).toBeNull();
  expect(ctrlRow.querySelector("[data-task-leader-link]")).toBeNull();

  // Slashes inside session_id remain valid and percent-encoded in the link href.
  const slashLink = host.querySelector<HTMLAnchorElement>('a[data-task-leader-link="task-slash"]')!;
  expect(slashLink).not.toBeNull();
  expect(slashLink.getAttribute("href")).toBe("/s/box-1/team%2Fleader-1");
});
