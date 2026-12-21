// @vitest-environment jsdom
// Exercise the real side panel, chat header and menu: a task is an entry point, not the destination of its Agent chat.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi, type MockInstance } from "vitest";

const placementsState = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));

vi.mock("../../lib/ui-placements-client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/ui-placements-client")>();
  return { ...actual, usePublicUIPlacements: () => placementsState.value };
});

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

import { t } from "../../i18n";
import { closePanel, getPanel, openPanel, popPanel, type Panel } from "../../lib/panel";
import { href } from "../../lib/router";
import { navigateClearedSession } from "../../lib/session-clear";
import { handoffFrom } from "../../lib/handoff";
import { applyCompleteSessions, getState, patchAssistant, refreshTodos, reset } from "../../lib/store";
import { TODO_STATUS_INFO, isOverdue, todoDueText, type Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { loadFeed, type TaskPlan } from "../../lib/feed";
import { defaultManager } from "../../lib/manager-choice";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import { SidePanel } from "../shell/overlays/SidePanel";
import { Toasts } from "../../ui/atoms";
import { TASKS_DETAIL_TOOLBAR_REGION, TASKS_ROLE_PIPELINE } from "../tasks/tasks-detail-toolbar-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const at = "2026-11-10T08:00:00Z";
const first: Session = { machine_id: "example-computer", session_id: "example-agent", title: "Example Agent", cwd: "/example", state: "working", status: "working", todo: { id: "example-task", title: "Example task" } } as Session;
const second: Session = { ...first, machine_id: "example-other", session_id: "other-agent", title: "Other Agent" };
const task = (sessions = [first]): Todo => ({
  id: "example-task", title: "Example task", origin: "example-conversation", created_at: at, updated_at: at,
  agents: sessions.map((s) => ({ machine_id: s.machine_id, session_id: s.session_id, title: s.title, linked_at: at })),
});
const detailPlacementSnapshot = (visibility: UIPlacementVisibility): PublicPlacements => ({
  layout: {
    owner: { kind: "hub_public", hub_scope: "hub-test", manager_id: uIPlacementManagerID("default") },
    revision: uIPlacementRevision("rev-1"), baseline: [], overrides: [],
  },
  recommendation: { digest: "digest-1", baseline: [] },
  effective: [{
    scope: uIPlacementScope("web:regular"),
    region_id: uIPlacementRegionID(TASKS_DETAIL_TOOLBAR_REGION),
    entries: [{ id: uIPlacementID(TASKS_ROLE_PIPELINE), visibility, binding: { hosts: ["web"] } }],
  }],
});
let servedTodo: Todo;
let servedListRow: Todo | undefined;
let servedPlans: Record<string, TaskPlan> = {};
let host: HTMLDivElement;
let root: Root;
let newWindow: MockInstance<typeof window.open>;
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

// SidePanel loads the task and Agent panels on first use, and a single Agent's ⋯ its layout (views/AgentMenus.tsx
// agentMenuLayout, #18057): loaded here once, so each test's lazy panel and menu resolve at once
beforeAll(async () => {
  await import("./TaskPanel");
  await (await import("../AgentMenus")).agentMenuLayout.load();
}, 60_000);

beforeEach(() => {
  servedPlans = {};
  servedListRow = undefined;
  placementsState.value = undefined;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const isLegacyOrTask = (suffix: string) =>
      String(url).endsWith(`/todos/${servedTodo.id}${suffix}`) || String(url).endsWith(`/tasks/${servedTodo.id}${suffix}`);
    if (servedTodo.pr_url && isLegacyOrTask("/repositories")) {
      return new Response("not found", { status: 404 });
    }
    if (init?.method === "PATCH" && isLegacyOrTask("")) {
      const patch = JSON.parse(String(init.body)) as { done?: boolean };
      servedTodo = { ...servedTodo, done_at: patch.done ? at : null };
      return new Response(JSON.stringify({ todo: servedTodo }), { headers: { "Content-Type": "application/json" } });
    }
    return new Response(JSON.stringify(
      isLegacyOrTask("/repositories")
        ? { schema_version: 1, manager: defaultManager(), todo_id: servedTodo.id, revision: 0, repositories: [] }
        : String(url).endsWith(`/todos/${servedTodo.id}`) || String(url).endsWith(`/tasks/${servedTodo.id}`) ? { todo: servedTodo }
        : String(url).includes("/todos") || String(url).includes("/tasks/") ? { todos: [servedListRow ?? servedTodo] }
        : String(url).includes("/feed") ? { items: [], plans: servedPlans }
          : String(url).includes("/items") ? { items: [], to_seq: 0 } : {},
    ), { headers: { "Content-Type": "application/json" } });
  }));
  newWindow = vi.spyOn(window, "open").mockReturnValue(null);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  reset();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function open(panel: Panel, todo = task(), sessions = [first], plans?: Record<string, TaskPlan>) {
  servedTodo = todo;
  servedPlans = plans ?? {};
  await act(async () => {
    applyCompleteSessions(sessions);
    await refreshTodos();
    if (plans) await loadFeed("example-conversation");
  });
  act(() => {
    openPanel(panel);
    root.render(<StrictMode><SidePanel /><Toasts /></StrictMode>);
  });
  // the task and Agent panels load with the first one opened (SidePanel's lazy chunk): React.lazy suspends once on its first
  // render even when the module is in, as long as the machine is slow. Each poll runs in act so React's retry can flush.
  await vi.waitFor(async () => {
    await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
    expect(host.querySelector("aside header")).not.toBeNull();
  }, { timeout: 5000, interval: 20 });
  for (let i = 0; i < 6; i++) await settle();
  expect(host.querySelector("aside header")).not.toBeNull();
}
async function clickMore() {
  const button = host.querySelector<HTMLButtonElement>(`aside header button[aria-label="${t("chat-chatview.more_actions")}"]`)
    ?? host.querySelector<HTMLButtonElement>(`aside button[aria-label="${t("assistant-taskpanel.more")}"]`);
  expect(button).not.toBeNull();
  act(() => button!.click());
  await settle();
}
async function clickMenu(label: string) {
  const item = [...document.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemradio"]')].find((el) => [...el.querySelectorAll("span")].some((span) => span.textContent?.trim() === label));
  expect(item, label).toBeDefined();
  act(() => item!.click());
  await settle();
}
async function expectSessionWindow(s = first) {
  await clickMore();
  expect(document.querySelector('[role="menuitem"]')?.textContent).toBe(t("conversation-menu.open_in_new_tab"));
  await clickMenu(t("conversation-menu.open_in_new_tab"));
  expect(newWindow).toHaveBeenLastCalledWith(href({ name: "session", mid: s.machine_id, sid: s.session_id }), "_blank", "noopener");
  expect(newWindow.mock.calls.at(-1)?.[0]).not.toContain("/todos");
}

it("renders notes, acceptance criteria, links, a deadline and quick actions with no Agent", async () => {
  const todo: Todo = {
    ...task([]), due_date: "2026-12-03", pr_url: "https://github.com/example/demo/pull/42",
    notes: "Rollout steps and [reference](https://example.org/reference).\n\nSee [issue 12](https://github.com/example/demo/issues/12).",
    supervision: { supervisor: "example-conversation", done_when: ["The restored window keeps its selection"] },
    wait: { kind: "external_event", waiting_on: "Release window", reason: "Wait for the release notice", until: at },
  };
  servedListRow = { ...todo, notes: undefined, notes_preview: "Rollout steps" };
  await open({ kind: "task", todo: todo.id }, todo, []);
  const details = () => host.querySelector('[data-testid="task-panel-details"]');
  await expect.poll(() => details()?.textContent, { timeout: 5_000 }).toContain("The restored window keeps its selection");
  expect(details()?.textContent).toContain(t(isOverdue(todo) ? "todos.was_due" : "todos.due", { when: todoDueText(todo)! }));
  expect(details()?.querySelector("[data-wait-reason]")?.textContent).toContain("Wait for the release notice");
  expect(details()?.querySelector('a[href="https://example.org/reference"]')).not.toBeNull();
  expect(details()?.querySelector('a[href="https://github.com/example/demo/issues/12"]')).not.toBeNull();
  await expect.poll(() => details()?.querySelector('a[href="https://github.com/example/demo/pull/42"]'), { timeout: 5_000 }).not.toBeNull();
  const done = [...details()!.querySelectorAll("button")].find((button) => button.textContent === t("todos.complete"));
  expect(done).toBeDefined();
  await act(async () => done!.click());
  // W2-S5a: the complete PATCH is sent to the canonical /tasks item twin first.
  expect(vi.mocked(fetch).mock.calls.some(([url, init]) => String(url).endsWith(`/tasks/${todo.id}`) && init?.method === "PATCH")).toBe(true);
});

it("scopes duplicate task ids and detail reads to the panel's manager", async () => {
  const other = { ...task([]), manager: "mgr-a", title: "Assistant A task" };
  const owned = { ...task([]), manager: "mgr-b", title: "Assistant B task" };
  servedListRow = other;
  await open({ kind: "task", todo: owned.id, manager: "mgr-b" }, owned, []);
  expect(host.querySelector("aside header")?.textContent).toContain("Assistant B task");
  expect(host.querySelector("aside header")?.textContent).not.toContain("Assistant A task");
  expect(vi.mocked(fetch).mock.calls.some(([url, init]) =>
    String(url).endsWith(`/todos/${owned.id}`) && new Headers(init?.headers).get("X-Persona-Manager") === "mgr-b"
  )).toBe(true);
});

it("opens and closes to-do details without replacing the Agent transcript", async () => {
  const todo = { ...task(), notes: "Release checklist for the worker" };
  await open({ kind: "task", todo: todo.id }, todo);
  const chat = host.querySelector("aside [data-chat-scroll]");
  const button = [...host.querySelectorAll<HTMLButtonElement>("aside header button")].find((el) => el.textContent === t("assistant-taskpanel.details"))!;
  expect(chat).not.toBeNull();
  expect(host.querySelector("aside [data-task-panel-status]")?.textContent).toBe(TODO_STATUS_INFO.working.label);
  expect(button.getAttribute("aria-expanded")).toBe("false");
  expect(host.querySelector('[data-testid="task-panel-details"]')).toBeNull();
  await act(async () => button.click());
  await expect.poll(() => host.querySelector('[data-testid="task-panel-details"]')?.textContent, { timeout: 5_000 }).toContain(todo.notes);
  expect(button.getAttribute("aria-expanded")).toBe("true");
  await act(async () => button.click());
  expect(host.querySelector('[data-testid="task-panel-details"]')).toBeNull();
  expect(host.querySelector("aside [data-chat-scroll]")).toBe(chat);
});

it("answers a rolled-up step's decision from its task panel", async () => {
  const step: Todo = {
    ...task(), part_of: "example-parent",
    supervision: { state: "needs_user", supervisor: "example-conversation" },
    ask: {
      asked_at: at, outcome: "decide", verdict: "Choose a release", question: "Which release should go out?",
      recommend: "Preview", options: [{ label: "Preview", leads_to: "" }, { label: "Stable", leads_to: "" }],
    },
    view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
  };
  await open({ kind: "task", todo: step.id }, step);
  await expect.poll(() => host.querySelector("aside [data-decision-question]")?.textContent).toBe(step.ask?.question);
  // Later and Don't handle are offered only in the Needs you tray (#24222), not in a task's panel
  const more = host.querySelector<HTMLButtonElement>(`aside button[aria-label="${t("assistant-decisionrow.more")}"]`);
  if (more) act(() => more.click());
  const aside = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].map((button) => button.textContent ?? "");
  expect(aside.some((label) => label.startsWith(t("assistant-task-actions.later")) || label.startsWith(t("assistant-task-actions.dismiss_draft")))).toBe(false);
  expect(host.querySelector('aside [data-testid="decision-later"], aside [data-testid="decision-dismiss"]')).toBeNull();
  if (more) act(() => more.click());
  const option = [...host.querySelectorAll<HTMLButtonElement>("aside button")].find((button) => button.textContent === "Stable");
  expect(option).toBeDefined();
  await act(async () => option!.click());
  const writes = vi.mocked(fetch).mock.calls.filter(([url, init]) => String(url).endsWith("/accept") && init?.method === "POST");
  expect(writes.map(([url, init]) => [url, JSON.parse(String(init?.body))])).toEqual([
    [`/api/v1/tasks/${step.id}/accept`, { asked_at: at, option: "Stable" }],
  ]);
});

describe("Agent panel new-window destination", () => {
  it("shows the list's full verification report before the detail refresh returns", async () => {
    const todo: Todo = {
      ...task(), notes: "",
      brief: { id: "brief-1", goal: "Confirm the complete itinerary" },
      supervision: { supervisor: "owner", state: "user_check", done_when: ["Check the route"], criteria: [{ criterion: "Check the route", state: "met", evidence: "Both transfers checked" }] },
    };
    let respond!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => { respond = resolve; });
    const fetch = vi.mocked(globalThis.fetch);
    const get = fetch.getMockImplementation()!;
    fetch.mockImplementation((url, init) => String(url).endsWith(`/todos/${todo.id}`) ? pending : get(url, init));
    await open({ kind: "task", todo: todo.id }, todo);
    expect(fetch.mock.calls.some(([url]) => String(url).endsWith(`/todos/${todo.id}`))).toBe(true);
    expect(host.textContent).toContain(todo.brief?.goal);
    expect(host.textContent).toContain("Both transfers checked");

    await act(async () => respond(Response.json({ error: "Detail unavailable" }, { status: 503 })));
    expect(host.querySelector("[role=alert]")).toBeNull();
    expect(host.textContent).toContain("Both transfers checked");
  });

  it("opens the verification report first and restores it after inspecting a released worker", async () => {
    const todo = task();
    todo.manager = "review-assistant";
    todo.agents![0].released_at = at;
    todo.brief = { id: "brief-1", created_at: at, started_by: "owner", goal: "Confirm the complete itinerary" };
    todo.supervision = { supervisor: "owner", state: "user_check", done_when: ["Check the route"], criteria: [{ criterion: "Check the route", state: "met", evidence: "Both transfers checked" }] };
    todo.ask = { verdict: "Ready to verify", summary: "The itinerary is ready.", asked_at: at, link: "https://example.com/itinerary" };
    servedListRow = { ...todo, notes_preview: "Preview summary", brief: {}, supervision: { supervisor: "owner", state: "user_check", reviews: [] } };
    await open({ kind: "task", todo: todo.id }, todo);
    expect(host.textContent).toContain("Confirm the complete itinerary");
    expect(host.textContent).toContain(todo.ask.summary);
    expect(host.textContent).toContain("Both transfers checked");
    expect(getState().todos[0]).toEqual(servedListRow);
    const request = vi.mocked(fetch).mock.calls.find(([url]) => String(url).endsWith(`/todos/${todo.id}`));
    expect(new Headers(request?.[1]?.headers).get("X-Persona-Manager")).toBe(todo.manager);
    expect(host.querySelector("a")?.href).toBe(todo.ask.link);
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent === t("assistant-taskpanel.raw_session"));
    act(() => button!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: first.machine_id, sid: first.session_id });
    act(() => { popPanel(); });
    expect(host.textContent).toContain(todo.ask.summary);
  });

  it("opens the displayed Agent session from a task card or task-backed In progress tray entry", async () => {
    await open({ kind: "task", todo: "example-task" });
    expect(host.querySelector("aside header h1")?.textContent).toBe("Example task");
    await expectSessionWindow();
  });

  it("opens a directly opened Agent session, even when that Agent is linked to a task", async () => {
    await open({ kind: "agent", mid: first.machine_id, sid: first.session_id });
    expect(host.querySelector("aside header h1")?.textContent).toBe(first.title);
    await expectSessionWindow();
  });

  it("says Open in new window in the desktop app, which has no tabs", async () => {
    (window as { personaDesktop?: unknown }).personaDesktop = {};
    try {
      await open({ kind: "agent", mid: first.machine_id, sid: first.session_id });
      await clickMore();
      expect(document.querySelector('[role="menuitem"]')?.textContent).toBe(t("assistant-taskpanel.open_in_new_window"));
    } finally {
      delete (window as { personaDesktop?: unknown }).personaDesktop;
    }
  });

  it("keeps a single-Agent panel's window command first, with only one destructive action on top", async () => {
    const session: Session = { ...first, status: "idle", state: "idle" };
    await open({ kind: "agent", mid: session.machine_id, sid: session.session_id }, task(), [session]);
    await clickMore();
    const labels = () => [...document.querySelectorAll('[role="menuitem"]')].map((row) => row.querySelector("span")?.textContent);
    const top = [t("conversation-menu.open_in_new_tab"), t("chat-chatview.rename"), t("chat-chatview.pin"), t("sidebar.more"), t("agentmenus.close")];
    expect(labels()).toEqual(top);
    await clickMenu(t("sidebar.more"));
    expect(labels().slice(top.length)).toContain(t("chat-chatview.delete_chat"));
    expect(new Set(labels()).size).toBe(labels().length);
  });

  it("lists a task Agent's every action in sections, the window command first and Close… last (the user, 2026-12-11)", async () => {
    await open({ kind: "task", todo: "example-task" }, task(), [first]);
    await clickMore();
    const rows = [...document.querySelectorAll<HTMLElement>('[role="menuitem"], [role="presentation"]')]
      .filter((row) => row.closest('[role="menu"]'));
    const labels = rows.filter((row) => row.getAttribute("role") === "menuitem").map((row) => row.querySelector("span")?.textContent);
    const headings = rows.filter((row) => row.getAttribute("role") === "presentation").map((row) => row.textContent);
    expect(labels[0]).toBe(t("conversation-menu.open_in_new_tab"));
    expect(labels).not.toContain(t("sidebar.more"));
    expect(labels.at(-1)).toBe(t("agentmenus.close"));
    expect(labels.indexOf(t("chat-chatview.interrupt"))).toBeLessThan(labels.indexOf(t("chat-chatview.share")));
    expect(labels.indexOf(t("chat-chatview.share"))).toBeLessThan(labels.indexOf(t("chat-chatview.export")));
    expect(labels.indexOf(t("chat-chatview.export"))).toBeLessThan(labels.indexOf(t("chat-chatview.unlink_todo")));
    expect(labels.indexOf(t("chat-chatview.copy_session_id"))).toBeGreaterThan(labels.indexOf(t("chat-chatview.mute")));
    expect(headings).toEqual([t("agentmenus.section_conversation"), t("agentmenus.section_organize"), t("agentmenus.developer")]);
    expect(new Set(labels).size).toBe(labels.length);
  });

  it("keeps the open conversation and its focused draft when another task Agent becomes more urgent", async () => {
    await open({ kind: "task", todo: "example-task" }, task([first, second]), [first, second]);
    const field = host.querySelector<HTMLTextAreaElement>("aside textarea")!;
    expect(field).not.toBeNull();
    act(() => {
      field.focus();
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(field, "Part of a reply");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });

    await act(async () => applyCompleteSessions([first, { ...second, state: "needs_you" }]));
    expect(host.querySelector("aside textarea")).toBe(field);
    expect(document.activeElement).toBe(field);
    expect(field.value).toBe("Part of a reply");
    await expectSessionWindow();
  });

  it("follows the Agent selected in a multi-Agent task, including its machine", async () => {
    await open({ kind: "task", todo: "example-task" }, task([first, second]), [first, second]);
    await expectSessionWindow();
    act(() => host.querySelector<HTMLButtonElement>(`aside button[aria-label="${t("assistant-taskpanel.switch_agent")}"]`)!.click());
    await settle();
    await clickMenu(second.title);
    await expectSessionWindow(second);
  });

  it("shows the cleared Agent's replacement in the same task before and after the task link arrives", async () => {
    await open({ kind: "task", todo: "example-task" }, task([first, second]), [first, second]);
    act(() => host.querySelector<HTMLButtonElement>(`aside button[aria-label="${t("assistant-taskpanel.switch_agent")}"]`)!.click());
    await settle();
    await clickMenu(second.title);

    const before = location.href;
    const fresh = { ...second, session_id: "fresh-agent", title: "Fresh Agent" };
    await act(async () => navigateClearedSession(second.machine_id, second.session_id, fresh.session_id, getPanel()));

    expect(location.href).toBe(before);
    expect(host.querySelector("aside header h1")?.textContent).toBe("Example task");
    await expectSessionWindow(fresh);

    servedTodo = task([first, second, fresh]);
    await act(async () => {
      applyCompleteSessions([first, second, fresh]);
      await refreshTodos();
    });
    await expectSessionWindow(fresh);
  });

  it("keeps Open in new window first before and after the linked Agent loads", async () => {
    await open({ kind: "task", todo: "example-task" }, task(), []);
    await expectSessionWindow();
    act(() => applyCompleteSessions([first]));
    await expectSessionWindow();
  });

  it("opens the task only while the panel has no unreleased Agent to show", async () => {
    await open({ kind: "task", todo: "example-task" }, task([]), []);
    await clickMore();
    await clickMenu(t("conversation-menu.open_in_new_tab"));
    expect(newWindow).toHaveBeenCalledExactlyOnceWith(href({ name: "todos", id: "example-task" }), "_blank", "noopener");
  });

  it("keeps the separate linked-task menu item pointing to the task", async () => {
    const before = location.href;
    await open({ kind: "task", todo: "example-task" });
    try {
      await clickMore();
      await clickMenu(t("chat-chatview.todo_label", { title: "Example task" }));
      expect(location.pathname + location.search).toBe("/todos?id=example-task");
      expect(newWindow).not.toHaveBeenCalled();
    } finally {
      history.replaceState({}, "", before);
    }
  });
});

describe("verification report without a review round", () => {
  const stoppedTask = (patch: Partial<Todo> = {}): Todo => ({
    ...task(),
    supervision: { supervisor: "owner", state: "user_check" },
    ...patch,
  });

  it("opens the existing to-do detail from the report header", async () => {
    const before = location.href;
    const todo = stoppedTask();
    await open({ kind: "task", todo: todo.id }, todo);
    try {
      await clickMore();
      await clickMenu(t("chat-chatview.todo_label", { title: todo.title }));
      expect(location.pathname + location.search).toBe("/todos?id=example-task");
    } finally {
      history.replaceState({}, "", before);
    }
  });

  it("completes directly and offers the same Undo as the to-do detail", async () => {
    const todo = stoppedTask();
    await open({ kind: "task", todo: todo.id }, todo);
    const done = [...host.querySelectorAll<HTMLButtonElement>("aside button")].find((button) => button.textContent === t("todos.complete"));
    expect(done).toBeDefined();
    await act(async () => done!.click());
    await vi.waitFor(() => {
      const writes = vi.mocked(fetch).mock.calls.filter(([, init]) => init?.method === "PATCH");
      expect(writes.map(([url, init]) => [url, JSON.parse(String(init?.body))])).toEqual([
        [`/api/v1/tasks/${todo.id}`, { done: true }],
      ]);
    });
    const undo = [...document.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === t("lib-agents.undo"));
    expect(undo).toBeDefined();
    await act(async () => undo!.click());
    await vi.waitFor(() => {
      expect(vi.mocked(fetch).mock.calls.filter(([, init]) => init?.method === "PATCH").map(([, init]) => JSON.parse(String(init?.body)))).toEqual([
        { done: true }, { done: false },
      ]);
    });
  });

  it("does not offer direct completion for an unreported concern", async () => {
    const todo = stoppedTask({ kind: "concern" });
    await open({ kind: "task", todo: todo.id }, todo);
    expect([...host.querySelectorAll<HTMLButtonElement>("aside button")].some((button) => button.textContent === t("todos.complete"))).toBe(false);
  });
});

describe("Open Agent page button", () => {
  const button = () => host.querySelector<HTMLButtonElement>(`aside header button[aria-label="${t("sidepanel.open_agent_page")}"]`);
  async function expectJump(s: Session) {
    const before = location.href;
    try {
      const b = button();
      expect(b).not.toBeNull();
      expect(b!.title).toBe(t("sidepanel.open_agent_page"));
      const expand = b!.nextElementSibling;
      expect(expand?.getAttribute("aria-label")).toBe(t("sidepanel.expand_fullscreen"));
      expect(expand?.nextElementSibling?.getAttribute("aria-label")).toBe(t("sidepanel.close"));
      act(() => b!.click());
      await settle();
      expect(location.pathname).toBe(href({ name: "session", mid: s.machine_id, sid: s.session_id }));
      expect(getPanel()).toBeNull();
      expect(newWindow).not.toHaveBeenCalled();
    } finally {
      history.replaceState({}, "", before);
    }
  }

  it("opens the task's Agent as its own page and closes the panel", async () => {
    await open({ kind: "task", todo: "example-task" });
    await expectJump(first);
  });

  it("follows the Agent picked in a multi-Agent task", async () => {
    await open({ kind: "task", todo: "example-task" }, task([first, second]), [first, second]);
    act(() => host.querySelector<HTMLButtonElement>(`aside button[aria-label="${t("assistant-taskpanel.switch_agent")}"]`)!.click());
    await settle();
    await clickMenu(second.title);
    await expectJump(second);
  });

  it("from a conversation, says where it came from and Back opens the task's panel again", async () => {
    const before = location.href;
    history.replaceState(null, "", "/persona");
    try {
      await open({ kind: "task", todo: "example-task" });
      act(() => button()!.click());
      await settle();
      expect(location.pathname).toBe(href({ name: "session", mid: first.machine_id, sid: first.session_id }));
      expect(handoffFrom()).toEqual({ path: "/persona" });
      expect(getPanel()).toBeNull();
      await act(async () => {
        await new Promise<void>((done) => {
          addEventListener("popstate", () => setTimeout(done, 0), { once: true });
          history.back();
        });
      });
      expect(location.pathname).toBe("/persona");
      expect(getPanel()).toEqual({ kind: "task", todo: "example-task" });
    } finally {
      history.replaceState({}, "", before);
    }
  });

  it("opens a directly opened Agent's page", async () => {
    await open({ kind: "agent", mid: first.machine_id, sid: first.session_id });
    await expectJump(first);
  });

  it.each([
    ["not started", task([])],
    ["failed to start", { ...task([]), start_error: "Synthetic start failure" }],
    ["released", { ...task(), id: "released-agent", agents: [{ ...task().agents![0], released_at: at }] }],
  ])("is absent while the task has no Agent to show (%s)", async (_, todo) => {
    await open({ kind: "task", todo: todo.id }, todo, []);
    expect(host.querySelector("aside header")).not.toBeNull();
    expect(button()).toBeNull();
  });
});

describe("task panel dispatch feedback (#7552)", () => {
  const emptyTask = (id: string, patch: Partial<Todo> = {}): Todo => ({ ...task([]), id, ...patch });
  const planFor = (todo: Todo, state: TaskPlan["state"], error?: string): TaskPlan => ({
    id: `${todo.id}-plan`, conversation: "example-conversation", state,
    tasks: [{ title: todo.title, prompt: "Synthetic task", machine: "example-computer", cwd: "/example", todo_id: todo.id, error }],
  });
  const panelText = () => host.querySelector("aside")?.textContent ?? "";
  const expectNeutral = () => expect(panelText()).not.toContain(t("assistant-tasks.status_starting"));

  it.each([undefined, "example-conversation"])("does not claim a never-dispatched to-do is starting (origin %s)", async (origin) => {
    const todo = emptyTask(`unstarted-${origin ? "conversation" : "personal"}`, { origin });
    await open({ kind: "task", todo: todo.id }, todo, []);
    expect(host.querySelector("aside header")?.textContent).toContain(TODO_STATUS_INFO.not_started.label);
    expectNeutral();
  });

  it("keeps Starting while a plan-created task has not received its plan yet", async () => {
    const todo = emptyTask("unloaded-plan-task", { plan_id: "not-loaded-plan" });
    await open({ kind: "task", todo: todo.id }, todo, []);
    expect(host.querySelector("aside header")?.textContent).toContain(t("assistant-tasks.status_starting"));
  });

  it.each(["open", "started"] as const)("keeps Starting when a loaded %s plan takes over the to-do", async (state) => {
    const todo = emptyTask(`takeover-${state}`);
    const plan = planFor(todo, state);
    await open({ kind: "task", todo: todo.id }, todo, [], { [plan.id]: plan });
    expect(host.querySelector("aside header")?.textContent).toContain(t("assistant-tasks.status_starting"));
  });

  it("drops the pending explanation when a takeover plan is dismissed", async () => {
    const todo = emptyTask("dismissed-takeover");
    const plan = planFor(todo, "started");
    await open({ kind: "task", todo: todo.id }, todo, [], { [plan.id]: plan });
    expect(panelText()).toContain(t("assistant-tasks.status_starting"));
    servedPlans = { [plan.id]: { ...plan, state: "dismissed" } };
    await act(async () => { await loadFeed("example-conversation"); });
    expect(host.querySelector("aside header")?.textContent).toContain(TODO_STATUS_INFO.not_started.label);
    expectNeutral();
  });

  it("updates a neutral panel when a plan later takes over the to-do", async () => {
    const todo = emptyTask("later-takeover", { origin: undefined });
    await open({ kind: "task", todo: todo.id }, todo, []);
    expectNeutral();
    const plan = planFor(todo, "open");
    servedPlans = { [plan.id]: plan };
    await act(async () => { await loadFeed("example-conversation"); });
    expect(host.querySelector("aside header")?.textContent).toContain(t("assistant-tasks.status_starting"));
  });

  it.each(["todo", "legacy-plan"] as const)("keeps the %s start failure and retry action", async (source) => {
    const todo = emptyTask(`failed-${source}`, { notes: "The original brief stays visible" });
    const plan = planFor(todo, "started", "Synthetic start failure");
    if (source === "todo") todo.start_error = "Synthetic start failure";
    else todo.plan_id = plan.id;
    await open({ kind: "task", todo: todo.id }, todo, [], source === "legacy-plan" ? { [plan.id]: plan } : undefined);
    expect(panelText()).toContain(t("assistant-taskpanel.start_failed"));
    expect(panelText()).toContain("Synthetic start failure");
    expect(panelText()).toContain(t("assistant-taskpanel.retry"));
    expectNeutral();
    await expect.poll(() => host.querySelector('[data-testid="task-panel-details"]')?.textContent, { timeout: 5_000 }).toContain(todo.notes);
  });

  it("offers the computer's other launcher before Retry when its own can't start there, where the hub takes it (#10365)", async () => {
    const todo = emptyTask("failed-launcher", { start_error: "Synthetic terminal refusal", done_at: at });
    const plan = planFor(todo, "started", "Synthetic terminal refusal");
    plan.tasks[0] = { ...plan.tasks[0], error_code: "launcher_missing", error_args: { where: "terminal", launcher: "work" }, retry_with: ["claude"] };
    const features = getState().features;
    getState().features = ["task_retry_launcher"];
    try {
      await open({ kind: "task", todo: todo.id }, todo, [], { [plan.id]: plan });
      const instead = host.querySelector<HTMLButtonElement>("[data-testid=task-retry-launcher]");
      expect(instead?.textContent).toBe(t("assistant-task-actions.use_launcher_instead", { launcher: "claude" }));
      expect(panelText()).toContain(t("assistant-taskpanel.retry"));
      await act(async () => instead!.click());
      await settle();
      const post = vi.mocked(fetch).mock.calls.find(([url, init]) => String(url).endsWith("/tasks/failed-launcher/retry") || String(url).endsWith("/todos/failed-launcher/retry") && init?.method === "POST");
      expect(post?.[1]?.body).toBe(JSON.stringify({ launcher: "claude" }));
    } finally {
      getState().features = features;
    }
  });

  it("answers the question its tab's shell stopped on beside Retry, where the hub takes it (#10365)", async () => {
    const todo = emptyTask("failed-question", { start_error: "Synthetic shell question", done_at: at });
    const plan = planFor(todo, "started", "Synthetic shell question");
    plan.tasks[0] = { ...plan.tasks[0], error_code: "shell_waiting", error_args: { line: "Press Enter to continue", pane: "w1:p2", kind: "press_key",
      choices: "enter", kept_until: new Date(Date.now() + 5 * 60_000).toISOString() } };
    const features = getState().features;
    getState().features = ["todo_start_answer"];
    try {
      await open({ kind: "task", todo: todo.id }, todo, [], { [plan.id]: plan });
      const choice = () => host.querySelector<HTMLButtonElement>("[data-testid=shell-choice-enter]");
      await vi.waitFor(async () => {
        await settle();
        expect(choice()).not.toBeNull();
      }, { timeout: 5000, interval: 20 });
      expect(panelText()).toContain(t("assistant-taskpanel.retry"));
      await act(async () => choice()!.click());
      await settle();
      const post = vi.mocked(fetch).mock.calls.find(([url, init]) => String(url).endsWith("/tasks/failed-question/start/answer") || String(url).endsWith("/todos/failed-question/start/answer") && init?.method === "POST");
      expect(post?.[1]?.body).toBe(JSON.stringify({ choice: "enter" }));
    } finally {
      getState().features = features;
    }
  });

  it("does not describe released or completed work as a new Agent start", async () => {
    const released = emptyTask("released-task", { agents: [{ ...task().agents![0], released_at: at }] });
    await open({ kind: "task", todo: released.id }, released, []);
    expectNeutral();
    servedTodo = emptyTask("completed-task", { done_at: at, plan_id: "completed-plan" });
    await act(async () => { await refreshTodos(); openPanel({ kind: "task", todo: servedTodo.id }); });
    await settle();
    expect(host.querySelector("aside header")?.textContent).toContain(TODO_STATUS_INFO.done.label);
    expectNeutral();
  });

  it("renders a superseded failed start calmly in TaskPanel with navigation to the covering task (#21809)", async () => {
    const superseded = emptyTask("superseded-task", {
      title: "Retry #412 login timeout",
      start_error: "machine offline",
      done_at: at,
      view: {
        phase: "done",
        section: "done",
        reason: "superseded",
        rank: 8,
        line: { key: "superseded", args: { todo_id: "cover-task", todo_title: "Fix #412 login timeout" } },
      },
    });
    await open({ kind: "task", todo: superseded.id }, superseded, []);
    expect(host.querySelector("aside header")?.textContent).toContain(TODO_STATUS_INFO.done.label);
    expect(host.querySelector("aside [role=alert]")).toBeNull();
    expect(panelText()).not.toContain(t("assistant-taskpanel.retry"));
    const notice = host.querySelector("[data-testid=task-panel-superseded]");
    expect(notice?.textContent).toContain(t("todos.covered_by_todo", { title: "Fix #412 login timeout" }));
    const openCover = host.querySelector<HTMLButtonElement>("[data-testid=task-panel-superseded-open]")!;
    expect(openCover).not.toBeNull();
    act(() => openCover.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "cover-task" });
  });
});

describe("under the right-hand workspace's tabs (#30419)", () => {
  it.each(["released", "unassigned"])("keeps Files with the chat when the previous worker is %s", async (initial) => {
    const before = location.href;
    localStorage.setItem("persona.labs.side_workspace", "1");
    history.replaceState(null, "", "/persona/example-conversation");
    try {
      const replacement = { ...second, cwd: "/replacement" };
      const agent = initial === "released" ? { mid: first.machine_id, sid: first.session_id } : undefined;
      await open({ kind: "task", todo: "example-task", agent }, task(agent ? [first] : []), [first, replacement]);
      const tab = (id: string) => host.querySelector<HTMLButtonElement>(`aside [data-tab="${id}"]`);
      const picker = () => host.querySelector<HTMLElement>("aside [data-workspace-subject]")?.dataset.workspaceSubject;
      await vi.waitFor(() => expect(tab("chat")).not.toBeNull());
      if (agent) expect(picker()).toBe(`${agent.mid}/${agent.sid}`);
      else expect(tab("files")).toBeNull();

      servedTodo = { ...task([first, replacement]), updated_at: "2026-11-10T09:00:00Z" };
      servedTodo.agents![0].released_at = servedTodo.updated_at;
      await act(async () => { await refreshTodos(); });
      await settle();
      expect(picker()).toBe(`${replacement.machine_id}/${replacement.session_id}`);
      expect(tab("files")).not.toBeNull();
      expect(getPanel()).toMatchObject({ kind: "task", agent: { mid: replacement.machine_id, sid: replacement.session_id } });
      await act(async () => {
        tab("files")!.click();
        await import("../session/FilesPanel");
      });
      expect(getPanel()).toEqual({ kind: "files", mid: replacement.machine_id, sid: replacement.session_id, cwd: replacement.cwd });
    } finally {
      localStorage.removeItem("persona.labs.side_workspace");
      history.replaceState({}, "", before);
    }
  });

  it("beside a Persona chat, draws a slim bar with the Agent picker over its chat, which has no header of its own", async () => {
    const before = location.href;
    localStorage.setItem("persona.labs.side_workspace", "1");
    history.replaceState(null, "", "/persona/example-conversation");
    try {
      await open({ kind: "task", todo: "example-task" });
      const aside = host.querySelector("aside")!;
      await vi.waitFor(() => expect(aside.querySelector("[data-workspace-tabs]")).not.toBeNull());
      expect(aside.querySelector('[data-panel-header="compact"]')).not.toBeNull();
      expect(aside.querySelector("[data-workspace-subject]")?.getAttribute("data-workspace-subject")).toBe(`${first.machine_id}/${first.session_id}`);
      expect(aside.querySelector("[data-chat-header]")).toBeNull();
      expect(aside.querySelector(`header button[aria-label="${t("sidepanel.open_agent_page")}"]`)).not.toBeNull();
    } finally {
      localStorage.removeItem("persona.labs.side_workspace");
      history.replaceState({}, "", before);
    }
  });
});

describe("collaboration-role pipeline upgrade (Labs)", () => {
  it("leaves an ordinary single-Agent task free of any pipeline banner", async () => {
    Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
    await act(async () => { patchAssistant({ collaboration_roles: true }); });
    await open({ kind: "task", todo: "example-task" }, task(), [first]);
    expect(host.querySelector("[data-role-pipeline]")).toBeNull();
    expect(host.textContent).not.toContain(t("role-pipeline.start_title"));
  });

  it("keeps the upgrade hidden until its placement is visible", async () => {
    Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
    await act(async () => { patchAssistant({ collaboration_roles: true }); });
    await open({ kind: "task", todo: "example-task" }, task([]), []);
    await clickMore();
    const labels = [...document.querySelectorAll('[role="menuitem"]')].map((row) => row.querySelector("span")?.textContent);
    expect(labels).not.toContain(t("assistant-taskpanel.start_role_pipeline"));
  });

  it.each(["more", "pinned"] as const)("offers the upgrade in ⋯ when its placement is %s and opens the composer in a dialog", async (visibility) => {
    Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
    await act(async () => { patchAssistant({ collaboration_roles: true }); });
    placementsState.value = detailPlacementSnapshot(visibility);
    await open({ kind: "task", todo: "example-task" }, task([]), []);
    await clickMore();
    await clickMenu(t("assistant-taskpanel.start_role_pipeline"));
    await act(async () => { await vi.dynamicImportSettled(); });
    await vi.waitFor(() => {
      const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
      expect(dialog?.textContent).toContain(t("role-pipeline.start_title"));
      expect(dialog?.textContent).toContain(t("role-pipeline.start_hint"));
    }, { timeout: 15000, interval: 20 });
  }, 20000);

  it("shows no upgrade item while the Labs switch is off", async () => {
    Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: false, conversations: [] } });
    await act(async () => { patchAssistant({ collaboration_roles: false }); });
    await open({ kind: "task", todo: "example-task" }, task(), [first]);
    await clickMore();
    const labels = [...document.querySelectorAll('[role="menuitem"]')].map((row) => row.querySelector("span")?.textContent);
    expect(labels).not.toContain(t("assistant-taskpanel.start_role_pipeline"));
  });
});
