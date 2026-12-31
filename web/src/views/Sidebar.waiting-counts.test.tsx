// @vitest-environment jsdom
// Regression tests for waiting-count alignment across Overview, Main Chat, To-dos badge, visible direction rows,
// and the sidebar "Persona chats" section header using synthetic direction fixtures.
import { showFullSidebar } from "../test/placed-entries";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { initI18n, t } from "../i18n";
import { assistantEntries, decisionLaterKey } from "../lib/assistant-entries";
import { asBackgroundSupervisorCard } from "../lib/background-supervisor";
import { mainChatCards } from "../lib/main-chat-cards";
import { stateCount } from "../lib/state-labels";
import { directUserWaiting, directWaitingCount } from "../lib/direct-waiting";
import { resetDirectionNames } from "../lib/direction-names";
import { directionStateName, readDirectionTreeOnce, refreshDirectionTree, resetDirectionTree } from "../lib/direction-tree";
import { getFeedState, later as deferLater, type TaskPlan } from "../lib/feed";
import { conversationID } from "../lib/ids-wire";
import { loadPages } from "../lib/lazy-page";
import { defaultManager, resetManagerChoice } from "../lib/manager-choice";
import { writeSidebarConversationTreeEnabled } from "../lib/sidebar-conversation-tree";
import { resetLocalEnabledNavPages, restoreLocalEnabledNavPages } from "../lib/sidebar-display";
import { resetSidebarPrefs, setPageShown } from "../lib/sidebar-pages";
import { setRecentCount } from "../lib/sidebar-recent";
import { cardWithdrawn, connect, dropSession, endInteraction, flushPushes, getState, refresh, refreshAssistant, refreshTodos, reset, saveMutes, subscribe, upsertSession, useStore } from "../lib/store";
import { taskID, taskManagerID } from "../lib/task-core-wire";
import { taskDetailToTodoRow, taskSummaryToTodo } from "../lib/todo-domain-wire";
import type { Todo } from "../lib/todos";
import type { OwnerAsk } from "../lib/todo-view-wire";
import type { Interaction, Session } from "../lib/types";
import { Sidebar } from "./shell/navigation/Sidebar";
import { SidebarRail } from "./shell/navigation/SidebarRail";
import { AssistantActionBar } from "./assistant/Tasks";
import { SidebarRowHoverHost } from "./SidebarRowHover";
import { startConversationWaitObserver } from "./use-conversation-subtask-status";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const AT = "2026-11-25T10:00:00Z";
const conv = (session_id: string, title: string, updated_at = AT): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at,
});

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket | undefined;
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number; reason?: string }) => void) | null = null;
  constructor(public url: string) { FakeSocket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  open() { this.readyState = 1; this.onopen?.(); }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
  drop(code = 1006) { this.readyState = 3; this.onclose?.({ code } as CloseEvent); }
}

let host: HTMLDivElement;
let root: Root;

const rowLink = () => host.querySelector<HTMLAnchorElement>('a[href="/persona/notes"]')!;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  showFullSidebar();
  localStorage.clear();
  localStorage.setItem("sidebar.agents.always_show", "1");
  FakeSocket.last = undefined;
  vi.stubGlobal("WebSocket", FakeSocket);
  writeSidebarConversationTreeEnabled(true);
  await initI18n("en");
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  await act(async () => { await vi.dynamicImportSettled(); });
  host.remove();
  reset();
  resetDirectionNames();
  resetManagerChoice();
  getFeedState().plans = {};
  getFeedState().later = {};
  delete getFeedState().feeds["main"];
  delete getFeedState().taskCards["main"];
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("sidebar waiting counts and cross-surface agreement", () => {
  it.each([
    { scenario: "one delivery", badge: 1 },
    { scenario: "a briefing sibling", briefing: true, badge: 1 },
    { scenario: "a transferred sibling", moved: true, badge: 1 },
    { scenario: "one anonymous tree request", anonymous: true, badge: 2 },
    { scenario: "two deliveries", second: true, badge: 2 },
    { scenario: "two deliveries and an anonymous request", second: true, anonymous: true, badge: 3 },
    { scenario: "a delivery and the tree parent's live Agent question", direct: true, badge: 2 },
    { scenario: "a delivery and a quiet recommendation", choice: "both", badge: 2 },
    { scenario: "only a quiet recommendation", choice: "only", badge: 1 },
    { scenario: "a delivery through an idle intermediate step", nested: true, badge: 1 },
    { scenario: "an Agent and a briefing step", treeAsk: true, briefing: true, badge: 1 },
    { scenario: "an Agent, a briefing step and an anonymous request", treeAsk: true, briefing: true, anonymous: true, badge: 2 },
    { scenario: "an Agent and a transferred step", treeAsk: true, moved: true, badge: 1 },
    { scenario: "an Agent, a transferred step and an anonymous request", treeAsk: true, moved: true, anonymous: true, badge: 2 },
    { scenario: "an independent decision", independent: true, badge: 2 },
    { scenario: "a parent's own question before cards load", own: "question" as const, briefing: true, badge: 1 },
    { scenario: "a parent's own tool approval before cards load", own: "tool" as const, moved: true, badge: 1 },
  ])("counts a named Core parent in Main with $scenario", async ({
    briefing, moved, anonymous, second, direct, independent, own, badge, choice, nested, treeAsk,
  }) => {
    const base = { id: taskID("release"), manager: taskManagerID(defaultManager()), title: "Prepare the release",
      created_at: AT, updated_at: AT, effective_direction_id: conversationID("main") };
    const detail = { ...base, origin: "main", notes: "", agents: [], quiet: true, done_at: null };
    const parent = own ? taskDetailToTodoRow({ ...detail, phase: "needs_you", quiet: false, needs: { kind: own },
      agents: [{ machine_id: "studio", session_id: "worker", linked_at: AT }] })!
      : taskSummaryToTodo({ ...base, phase: "idle", idle: { reason: "not_started" } });
    const todos = [parent];
    const intermediate = taskID("prepare");
    if (nested) todos.push(taskSummaryToTodo({ ...base, id: intermediate, part_of: base.id, title: "Prepare notes",
      phase: "idle", idle: { reason: "not_started" } }));
    const step = { ...detail, part_of: nested ? intermediate : base.id };
    const delivery = (supervisor: string, key = supervisor) => taskDetailToTodoRow({ ...step, id: taskID("delivery-" + key),
      title: "Check the release", phase: "pending_review", supervision: { supervisor, state: "user_check" },
      delivery: { state: "pr", unblock: "user", gate: "Approve release" } })!;
    const hasDelivery = !own && !treeAsk && choice !== "only";
    if (hasDelivery) todos.push(delivery("main"));
    if (second) todos.push(delivery("main", "second"));
    if (moved) todos.push(delivery("current"));
    if (briefing || independent || choice) todos.push(taskDetailToTodoRow({ ...step, id: taskID(independent ? "todo_od_date" : "date"),
      title: "Choose a date", quiet: !independent, phase: "needs_you", ask_pending: true, supervision: { supervisor: "main", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Choose a date", recommend: "Friday", asked_at: AT, for_briefing: briefing } })!);

    // The direction tree has the binding before the idle Core summary has the worker.
    const worker: Session = { machine_id: "studio", session_id: "worker", title: "Release notes", cwd: "/project",
      status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT };
    const question: Interaction = { id: "release-question", machine_id: worker.machine_id, session_id: worker.session_id,
      kind: "question", created_at: AT, questions: [{ question: "Which edition?", options: [{ label: "Preview" }, { label: "Stable" }] }] };
    const chats = [conv("main", "Persona"), conv("current", "Current")];
    const counts = { needs_you: anonymous ? 2 : 1 };
    const ordinary = { id: "notes", counts, tasks: [{ id: "draft", title: "Notes", state: "needs_you",
      agents: [{ ...worker, session_id: "writer" }] }] };
    if (treeAsk) {
      // An ordinary chat has its own tree-bound Agent and only a hidden child, too.
      chats.push(conv("notes", "Notes"));
      const draft = { ...base, id: taskID("draft"), title: "Notes", effective_direction_id: conversationID("notes") };
      todos.push(taskSummaryToTodo({ ...draft, phase: "idle", idle: { reason: "not_started" } }));
      todos.push(taskDetailToTodoRow({ ...detail, effective_direction_id: draft.effective_direction_id,
        id: taskID("draft-step"), part_of: draft.id, phase: "needs_you", ask_pending: true,
        supervision: { supervisor: moved ? "current" : "notes", state: "needs_user" },
        ask: { outcome: "decide", verdict: "Choose a date", recommend: "Friday", asked_at: AT, for_briefing: briefing } })!);
    }
    let live = !!direct;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: false, conversations: chats,
      });
      if (path === "/api/v1/assistant/directions/tree") return Response.json({
        directions: [{ id: "main", name: "", secretary: true, counts,
          tasks: [{ id: parent.id, title: parent.title, state: "needs_you", agents: direct || treeAsk ? [worker] : [] }] }],
        conversations: treeAsk ? [ordinary] : [],
      });
      if (path === "/api/v1/todos") return Response.json({ todos });
      if (path === "/api/v1/sessions") return Response.json({ sessions: live ? [worker] : [] });
      if (path === "/api/v1/interactions") return Response.json({ interactions: live ? [question] : [] });
      if ((direct || treeAsk) && path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }, { id: "studio", online: true }] });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    act(() => root.render(<><Sidebar {...props} /><AssistantActionBar conversation="main" /></>));
    await flush();
    const mainBadge = () => host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting");
    if (treeAsk) {
      expect.soft(mainBadge()).toBe(String(badge));
      expect.soft(host.querySelector('a[href="/persona/notes"]')?.textContent).toContain(t("sidebar.leader_needs_you", { count: badge }));
      expect(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')).toBeNull();
      live = true;
      await act(async () => { await refresh(); upsertSession(worker); });
      await flush();
    }
    expect.soft(mainBadge()).toBe(String(badge));
    const tray = host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]');
    // The tree already knows about the parent's own request before its worker session or card has loaded.
    const rows = hasDelivery ? ["task:delivery-main"] : [];
    if (choice) rows.unshift("task:date");
    if (second) rows.push("task:delivery-second");
    if (live) rows.unshift("agent:studio/worker");
    if (independent) rows.push("task:todo_od_date");
    // Progressive disclosure: with nothing to list, no empty Needs you capsule is drawn.
    if (!rows.length) {
      expect(tray).toBeNull();
      return;
    }
    expect(Number(tray?.querySelector("[data-tray-entry-count]")?.textContent ?? 0)).toBe(rows.length);
    await act(async () => tray!.click());
    await flush();
    expect([...host.querySelectorAll("[data-needs-row]")].map((row) => row.getAttribute("data-needs-row")).sort()).toEqual(rows);
    if (live) expect(host.querySelector('[data-needs-row="agent:studio/worker"]')?.textContent).toContain("Which edition?");
    if (choice) {
      await act(async () => host.querySelector<HTMLButtonElement>('button[data-needs-row="task:date"][aria-expanded="false"]')?.click());
      await flush();
      expect(host.querySelector('[data-needs-row="task:date"] [data-brief-row="accept"]')?.textContent).toContain(t("assistant-brief.take"));
    }
  });

  const staleTrees = ["main", "notes"].flatMap((home) => [
    ...["none", "briefing", "moved"].flatMap((child) => [0, 1].map((anonymous) => ({ home, child, anonymous, first: "together" }))),
    { home, child: "none", anonymous: 0, first: "tree" },
    { home, child: "briefing", anonymous: 1, first: "session" },
  ]);
  staleTrees.push(
    { home: "notes", child: "none", anonymous: 0, first: "card" },
    { home: "notes", child: "moved", anonymous: 0, first: "folded" },
    { home: "main", child: "delivery", anonymous: 1, first: "together" },
  );
  it.each(staleTrees)("reconciles the stale $home tree ($first, child=$child, anonymous=$anonymous)", async ({ home, child, anonymous, first }) => {
    const core = { id: taskID("draft"), title: "Draft", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID(home), updated_at: AT };
    const todos = [taskSummaryToTodo({ ...core, phase: "idle", idle: { reason: "not_started" } })];
    const delivery = child === "delivery";
    if (delivery) todos.push(taskDetailToTodoRow({ ...core, id: taskID("approval"), part_of: core.id, title: "Approve release",
      origin: "main", created_at: AT, notes: "", agents: [], quiet: true, done_at: null, phase: "pending_review",
      supervision: { supervisor: home, state: "user_check" }, delivery: { state: "pr", gate: "Approve release", unblock: "user" } })!);
    else if (child !== "none") todos.push(taskDetailToTodoRow({ ...core, id: taskID("date"), part_of: core.id, title: "Set a date",
      origin: "main", created_at: AT, notes: "", agents: [], quiet: true, done_at: null, phase: "needs_you", ask_pending: true,
      supervision: { supervisor: child === "moved" ? "current" : home, state: "needs_user" },
      ask: { outcome: "decide", verdict: "Choose a date", recommend: "Friday", asked_at: AT, for_briefing: child === "briefing" } })!);
    let worker: Session = { machine_id: "studio", session_id: "writer", title: "Write notes", cwd: "/project",
      status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT };
    let card: Interaction = { machine_id: worker.machine_id, session_id: worker.session_id, id: "edition",
      kind: "question", created_at: AT, questions: [{ question: "Which edition?" }] };
    // Keep the tree independent from session pushes. Only the tree-first case clears and reopens the request.
    const nodeFor = ({ machine_id, session_id, title, state }: Session) => ({
      id: home, counts: { needs_you: Number(state === "needs_you") + anonymous },
      tasks: [{ id: core.id, title: core.title, state, agents: [{ machine_id, session_id, title, state }] }],
    });
    let node = nodeFor(worker);
    const main = home === "main";
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({ machine_id: "hub", main: "main", sidebar_derived_nav: false,
        conversations: [conv("main", "Persona"), conv("notes", "Notes"), conv("current", "Current")] });
      if (path === "/api/v1/assistant/directions/tree") return Response.json({
        directions: main ? [{ ...node, secretary: true }] : [], conversations: main ? [] : [node],
      });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }, { id: "studio", online: true }] });
      if (path === "/api/v1/todos") return Response.json({ todos });
      if (path === "/api/v1/sessions") return Response.json({ sessions: [worker] });
      if (path === "/api/v1/interactions") return Response.json({ interactions: [card] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    act(() => root.render(<><Sidebar {...props} /><AssistantActionBar conversation="main" /></>));
    const check = async (stage: string, live: number, cardCount = live) => {
      await flush();
      const count = live + anonymous + Number(delivery);
      const badge = host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting");
      expect.soft(badge, stage).toBe(main && count ? String(count) : undefined);
      if (!main) {
        const ordinary = host.querySelector('a[href="/persona/notes"] [data-subtask-badge]');
        expect.soft([ordinary?.getAttribute("data-subtask-badge"), ordinary?.textContent], stage)
          .toEqual(count ? ["needs_you", t("sidebar.leader_needs_you", { count })] : ["running", "1"]);
      }
      expect(Number(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent ?? 0), stage)
        .toBe(cardCount + Number(delivery));
    };
    await check("first question", 1);
    act(() => endInteraction(card.id, { ix: card, resolution: { answers: { "Which edition?": "Preview" } }, at: Date.parse(AT) }));
    await check("answered locally", 0);
    worker = { ...worker, state: "working", status: "working", pending_interactions: 0 };
    act(() => upsertSession(worker));
    await check("working", 0);
    const next = "2026-11-25T10:01:00Z";
    const waiting: Session = { ...worker, state: "needs_you", status: "blocked", pending_interactions: 1, updated_at: next, state_since: next };
    if (first === "tree") {
      node = nodeFor(worker);
      await act(async () => { await refreshDirectionTree({ force: true }); });
      await check("tree cleared", 0);
      node = nodeFor(waiting);
      await act(async () => { await refreshDirectionTree({ force: true }); });
      await check("new tree before session and card", 1, 0);
    } else if (first === "session") {
      act(() => { cardWithdrawn(card.id, card.created_at); upsertSession(waiting); });
      await check("new session before card", 1, 0);
    }
    card = { ...card, id: "format", created_at: next, questions: [{ question: "Which format?" }] };
    if (first === "folded") {
      card = { ...card, folded_under: "current", folded_under_machine_id: "hub" };
      await act(() => refresh());
      await check("new question routed to current", 0);
      expect(host.querySelector('a[href="/persona/current"] .rounded-full.text-status-needs-ink [aria-hidden=true]')?.textContent).toBe("1");
      return;
    }
    if (first === "card") {
      await act(() => refresh());
      await check("new card before session", 1, 0);
    }
    worker = waiting;
    await act(async () => { await refresh(); upsertSession(worker); });
    await check("next question", 1);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')!.click());
    await flush();
    expect(host.querySelector('[data-needs-row="agent:studio/writer"]')?.textContent).toContain("Which format?");
    if (delivery) expect(host.querySelector('[data-needs-row="task:approval"]')).not.toBeNull();
  });

  const protocolPush = async (message: Record<string, unknown>, socket = FakeSocket.last) => {
    act(() => socket?.push(message));
    act(() => flushPushes());
    await flush();
  };

  async function mountCoreNotesTree(opts: {
    child?: "none" | "briefing" | "moved" | "ordinary";
    cards?: Interaction[];
    hover?: boolean;
    autoShow?: boolean;
    anonymous?: boolean;
    delivery?: boolean;
    deliveryRoot?: boolean;
    deliveryMiddle?: boolean;
    opaqueIds?: boolean;
    independent?: boolean;
    omitParentTodo?: boolean;
    plan?: boolean;
    holdTree?: boolean;
    machinesHang?: boolean;
    trayConversation?: "main" | "notes";
  } = {}) {
    const child = opts.child ?? "none";
    const core = { id: taskID("draft"), title: "Draft", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID("notes"), updated_at: AT };
    const todos: Todo[] = opts.omitParentTodo ? [] : [taskSummaryToTodo({ ...core, phase: "idle", idle: { reason: "not_started" } })];
    if (opts.deliveryMiddle && todos.length) {
      todos[0] = { ...taskSummaryToTodo({ ...core, phase: "needs_you" }), ask_pending: true,
        ask: { outcome: "decide", verdict: "Choose a date", recommend: "Friday", asked_at: AT, for_briefing: false },
        view: { phase: "needs_you", section: "needs_you", reason: "verify", rank: 0, steps: { done: 0, total: 1 } } };
      todos.push(taskDetailToTodoRow({ ...core, id: taskID("prepare"), part_of: core.id, title: "Prepare notes",
        origin: "main", created_at: AT, notes: "", agents: [], quiet: false, done_at: null, phase: "idle",
        idle: { reason: "not_started" } })!);
    }
    if (child !== "none") todos.push(taskDetailToTodoRow({ ...core, id: taskID("date"), part_of: core.id, title: "Set a date",
      origin: "main", created_at: AT, notes: "", agents: [], quiet: child === "briefing" || child === "moved", done_at: null,
      phase: "needs_you", ask_pending: true,
      supervision: { supervisor: child === "moved" ? "current" : "notes", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Choose a date", recommend: "Friday", asked_at: AT, for_briefing: child === "briefing" } })!);
    if (opts.independent) todos.push(taskDetailToTodoRow({ ...core, id: taskID("todo_od_date"), part_of: core.id, title: "Independent date",
      origin: "main", created_at: AT, notes: "", agents: [], quiet: false, done_at: null, phase: "needs_you", ask_pending: true,
      supervision: { supervisor: "notes", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Choose a date", recommend: "Friday", asked_at: AT, for_briefing: false } })!);
    if (opts.delivery) todos.push(taskDetailToTodoRow({ ...core, id: taskID("approval"),
      ...(opts.deliveryRoot ? {} : { part_of: opts.deliveryMiddle ? taskID("prepare") : core.id }), title: "Approve release",
      origin: "main", created_at: AT, notes: "", agents: [], quiet: true, done_at: null, phase: "pending_review",
      supervision: { supervisor: "notes", state: "user_check" }, delivery: { state: "pr", gate: "Approve release", unblock: "user" } })!);
    const owner = opts.opaqueIds ? { machine_id: "studio/eu", session_id: "team/writer" } : { machine_id: "studio", session_id: "writer" };
    let worker: Session = { ...owner, title: "Write notes", cwd: "/project",
      status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT };
    let cards: Interaction[] = opts.cards ?? [{ ...owner, id: "edition", kind: "question", created_at: AT, questions: [{ question: "Which edition?" }] }];
    type TestNode = {
      id: string;
      counts: { needs_you: number; working?: number; review?: number; user_check?: number };
      tasks: Array<{ id: string; title: string; state: string; agents: Array<{ machine_id: string; session_id: string; title: string; state: string }> }>;
    };
    // Real server projection: an ordinary sub-decision and anonymous waits are not tree-named, and a quiet
    // delivery approval is projected as review/user_check rather than pre-added to tree needs_you.
    const treeNeeds = 1 + (opts.anonymous ? 1 : 0) + (opts.independent ? 1 : 0);
    const treeTasks: TestNode["tasks"] = [{ id: core.id, title: core.title, state: "needs_you",
      agents: [{ ...owner, title: "Write notes", state: "needs_you" }] }];
    if (opts.delivery) treeTasks.push({ id: taskID("approval"), title: "Approve release", state: "review", agents: [] });
    if (opts.independent) treeTasks.push({ id: "todo_od_date", title: "Independent date", state: "needs_you", agents: [] });
    let node: TestNode = { id: "notes", counts: { needs_you: treeNeeds, ...(opts.delivery ? { review: 1, user_check: 1 } : {}) }, tasks: treeTasks };
    const conversations = [conv("main", "Persona"), conv("notes", "Notes"), conv("current", "Current")];
    const requested: string[] = [];
    const treeWaiters: Array<() => void> = [];
    let treeHeld = opts.holdTree === true;
    const machinesHeld = opts.machinesHang === true;
    if (opts.plan) {
      getFeedState().plans = { "plan-notes": { id: "plan-notes", conversation: "notes", state: "open", created_at: AT,
        tasks: [{ title: "Start the plan", prompt: "Do it", machine: "studio", cwd: "/project" }] } };
    }
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      requested.push(`${path}${new URL(url, "http://hub.example.com").search}`);
      if (path === "/api/v1/assistant") return Response.json({ machine_id: "hub", main: "main", sidebar_derived_nav: false, conversations });
      if (path === "/api/v1/assistant/directions/tree") {
        const snapshot = JSON.parse(JSON.stringify(node)) as TestNode;
        const homes = new URL(url, "http://hub.example.com").searchParams.get("conversation_homes") === "1";
        const response = () => Response.json(
          snapshot.id === "__empty__" ? { directions: [], conversations: [] } : homes ? { directions: [], conversations: [snapshot] } : { directions: [snapshot] },
        );
        if (treeHeld) {
          return new Promise<Response>((resolve, reject) => {
            const signal = init?.signal;
            if (signal?.aborted) { reject(new DOMException("Aborted", "AbortError")); return; }
            const onAbort = () => reject(new DOMException("Aborted", "AbortError"));
            signal?.addEventListener("abort", onAbort, { once: true });
            treeWaiters.push(() => { signal?.removeEventListener("abort", onAbort); resolve(response()); });
          });
        }
        return response();
      }
      if (path === "/api/v1/machines") {
        if (machinesHeld) return new Promise<Response>(() => {});
        return Response.json({ machines: [{ id: "hub", online: true }, { id: "studio", online: true },
          ...(opts.opaqueIds ? [{ id: owner.machine_id, online: true }] : [])] });
      }
      if (path === "/api/v1/todos") return Response.json({ todos });
      if (path === "/api/v1/sessions") return Response.json({ sessions: [worker] });
      if (path === "/api/v1/interactions") return Response.json({ interactions: cards });
      return Response.json({});
    }));
    if (opts.machinesHang) {
      void refresh();
      await act(async () => { await refreshAssistant(); await refreshTodos(); });
    } else {
      await act(async () => { await refresh(); await refreshTodos(); });
    }
    act(() => connect());
    act(() => { FakeSocket.last!.readyState = 1; FakeSocket.last!.open(); });
    await protocolPush({ type: "hello", server_version: "v1", event_stream: "stream", event_seq: 1, resumed: true, features: [] });
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    const show = async () => {
      act(() => root.render(<>
        <Sidebar {...props} />
        <AssistantActionBar conversation={opts.trayConversation ?? "main"} />
        {opts.hover && <SidebarRowHoverHost />}
      </>));
      await flush();
    };
    const hide = async () => {
      act(() => root.render(<></>));
      await flush();
    };
    if (opts.autoShow !== false) await show();
    else {
      startConversationWaitObserver();
      if (!opts.holdTree) await act(async () => { await refreshDirectionTree({ force: true }); });
      else if (!treeWaiters.length) act(() => { void refreshDirectionTree({ force: true }); });
      await flush();
    }
    const badge = () => {
      const b = host.querySelector('a[href="/persona/notes"] [data-subtask-badge]');
      return [b?.getAttribute("data-subtask-badge"), b?.textContent];
    };
    const tray = () => Number(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent ?? 0);
    const check = async (stage: string, live: number, trayCount = live) => {
      await flush();
      expect.soft(badge(), stage).toEqual(live ? ["needs_you", t("sidebar.leader_needs_you", { count: live })] : ["running", "1"]);
      expect.soft(tray(), stage).toBe(trayCount);
    };
    const patchWorker = async (patch: Partial<Session>) => {
      worker = { ...worker, ...patch };
      await protocolPush({ type: "session", session: worker });
    };
    const openTray = async () => {
      await flush();
      const button = host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]');
      if (button && button.getAttribute("aria-expanded") !== "true") {
        await act(async () => { button.click(); });
        await flush();
      }
      return [...host.querySelectorAll<HTMLElement>("[data-needs-row]")].map((row) => [row.getAttribute("data-needs-row") ?? "", row.textContent ?? ""] as const);
    };
    return {
      card: (id?: string): Interaction => (id ? cards.find((ix) => ix.id === id) : cards[0])!,
      cards: () => cards,
      requested: () => [...requested],
      clearRequested() { requested.length = 0; },
      session: (patch: Partial<Session> = {}) => ({ ...worker, ...patch }),
      openTray,
      check,
      show,
      hide,
      badge: async () => { await flush(); return badge(); },
      tray: async () => { await flush(); return tray(); },
      async resume(patch: Partial<Session> = {}) {
        await patchWorker({ state: "working", status: "working", pending_interactions: 0, ...patch });
      },
      async idle(patch: Partial<Session> = {}) {
        await patchWorker({ state: "idle", status: "idle", pending_interactions: 0, ...patch });
      },
      async wait(patch: Partial<Session> = {}) {
        await patchWorker({ state: "needs_you", status: "blocked", pending_interactions: 1, ...patch });
      },
      async interaction(ix: Interaction) {
        cards = [...cards.filter((old) => old.id !== ix.id), ix];
        await protocolPush({ type: "interaction", interaction: ix });
      },
      async resolve(ix: Interaction, created_at = ix.created_at) {
        cards = cards.filter((old) => !(old.id === ix.id && old.created_at === created_at));
        await protocolPush({ type: "interaction_resolved", id: ix.id, ...(created_at ? { created_at } : {}) });
      },
      async localAnswer(ix: Interaction) {
        cards = cards.filter((old) => !(old.id === ix.id && old.created_at === ix.created_at));
        act(() => endInteraction(ix.id, { ix, resolution: { answers: { "Which edition?": "Preview" } }, at: Date.parse(AT) }));
        await flush();
      },
      async refreshTree(nextNode: TestNode) {
        node = nextNode;
        await act(async () => { await refreshDirectionTree({ force: true }); });
        await flush();
      },
      async reconnect() {
        act(() => connect());
        act(() => { FakeSocket.last!.readyState = 1; FakeSocket.last!.open(); });
        await protocolPush({ type: "hello", server_version: "v1", event_stream: "stream", event_seq: 2, resumed: true, features: [] });
      },
      async disconnect() {
        act(() => FakeSocket.last?.drop(1006));
        await flush();
      },
      async batch(messages: Array<Record<string, unknown>>) {
        act(() => {
          for (const message of messages) FakeSocket.last?.push(message);
          flushPushes();
        });
        await flush();
      },
      async holdTree(next?: TestNode) {
        if (next) node = next;
        treeHeld = true;
        act(() => { void refreshDirectionTree({ force: true }); });
        await flush();
      },
      async holdConcurrentTree(next: TestNode, since = Date.now() + 10_000) {
        node = next;
        treeHeld = true;
        act(() => { void readDirectionTreeOnce(since); });
        await flush();
      },
      async releaseTree(index?: number) {
        if (index !== undefined) {
          const [resolve] = treeWaiters.splice(index, 1);
          resolve?.();
          await flush();
          return;
        }
        treeHeld = false;
        const waiters = treeWaiters.splice(0);
        for (const resolve of waiters) resolve();
        await flush();
      },
      setTreeHeld(held: boolean) { treeHeld = held; },
      pendingTrees: () => treeWaiters.length,
      async reload() {
        await act(async () => { await refreshAssistant(); await refreshTodos(); });
        await flush();
      },
      async setRootTodo(todo: Todo) {
        todos[0] = todo;
        await act(async () => { await refreshTodos(); });
        await flush();
      },
      setNode(next: TestNode) { node = next; },
    };
  }

  it.each(["none", "briefing", "moved"] as const)("settles the ordinary sidebar when a remote answer resumes the worker before interaction_resolved (%s child)", async (child) => {
    const fx = await mountCoreNotesTree({ child });
    const first = fx.card();
    await fx.check("first question", 1);
    // The remote answer's session push arrives first, while the old card is still pending.
    await fx.resume();
    await fx.check("worker resumed while the old card is pending", 1, 0);
    // The same card's interaction_resolved arrives after; the direction tree never refreshed.
    await fx.resolve(first);
    await fx.check("old card withdrawn", 0);
    expect(getState().interactions).toEqual([]);
  });

  it("clears the ordinary sidebar on a local answer without refreshing the direction tree", async () => {
    const local = await mountCoreNotesTree();
    await local.localAnswer(local.card());
    await local.check("answered locally", 0);
  });

  it("clears the ordinary sidebar when interaction_resolved arrives before the resumed session", async () => {
    const reverse = await mountCoreNotesTree();
    await reverse.resolve(reverse.card());
    await flush();
    expect.soft(await reverse.badge(), "card gone before the session resumes").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await reverse.tray(), "card gone before the session resumes").toBe(0);
    await reverse.resume();
    await reverse.check("resumed after interaction_resolved", 0);
  });

  it.each(["before", "after"] as const)("keeps a new request visible when it arrives %s the old card is withdrawn", async (order) => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.check("worker resumed with the old card pending", 1, 0);
    const next: Interaction = { ...old, id: "format", created_at: "2026-11-25T10:01:00Z", questions: [{ question: "Which format?" }] };
    const pending = async (stage: string) => {
      await flush();
      expect.soft(await fx.badge(), stage).toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    };
    if (order === "before") {
      await fx.interaction(next);
      await pending("new card before withdrawal");
      await fx.wait();
      await pending("new request waiting before withdrawal");
      expect.soft(await fx.tray(), "new request waiting before withdrawal").toBeGreaterThan(0);
      await fx.resolve(old);
      await pending("old card withdrawn, new one pending");
      expect.soft(await fx.tray(), "old card withdrawn, new one pending").toBeGreaterThan(0);
      expect.soft((await fx.openTray()).find(([key]) => key === "agent:studio/writer")?.[1], "new question text").toContain("Which format?");
      expect(getState().interactions.map((ix) => ix.id)).toEqual(["format"]);
    } else {
      await fx.resolve(old);
      await fx.check("old card withdrawn", 0);
      await fx.interaction(next);
      await pending("new card after withdrawal");
      await fx.wait();
      await pending("new request waiting after withdrawal");
      expect.soft(await fx.tray(), "new request waiting after withdrawal").toBeGreaterThan(0);
      expect.soft((await fx.openTray()).find(([key]) => key === "agent:studio/writer")?.[1], "new question text").toContain("Which format?");
      expect(getState().interactions.map((ix) => ix.id)).toEqual(["format"]);
    }
  });

  it("distinguishes a same-id replacement occurrence from the withdrawn old card", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.check("worker resumed with the old occurrence pending", 1, 0);
    const replacement: Interaction = { ...old, created_at: "2026-11-25T10:01:00Z", questions: [{ question: "Which language?" }] };
    await fx.interaction(replacement);
    expect(getState().interactions.map((ix) => [ix.id, ix.created_at])).toEqual([["edition", replacement.created_at]]);
    await flush();
    expect.soft(await fx.badge(), "replacement occurrence visible").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    // A late interaction_resolved for the older occurrence does not remove or settle the replacement.
    await fx.resolve(old, old.created_at);
    expect(getState().interactions.map((ix) => [ix.id, ix.created_at])).toEqual([["edition", replacement.created_at]]);
    await flush();
    expect.soft(await fx.badge(), "late old resolution ignored").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    await fx.wait();
    await fx.resume();
    await fx.resolve(replacement);
    await fx.check("replacement occurrence answered remotely", 0);
    expect(getState().interactions).toEqual([]);
  });

  it("keeps a parallel card when only one of two cards is answered while waiting", async () => {
    const a: Interaction = { machine_id: "studio", session_id: "writer", id: "first", kind: "question", created_at: AT, questions: [{ question: "Which edition?" }] };
    const b: Interaction = { ...a, id: "second", created_at: "2026-11-25T10:00:30Z", questions: [{ question: "Which format?" }] };
    const fx = await mountCoreNotesTree({ cards: [a, b] });
    expect(await fx.badge()).toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect(await fx.tray()).toBe(1);
    await fx.resolve(a);
    await flush();
    expect.soft(await fx.badge(), "one of two cards answered").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "remaining parallel card count").toBe(1);
    expect.soft((await fx.openTray()).find(([key]) => key === "agent:studio/writer")?.[1], "remaining card text").toContain("Which format?");
    expect(getState().interactions.map((ix) => ix.id)).toEqual(["second"]);
    await fx.resume();
    await fx.check("worker resumed with the remaining card pending", 1, 0);
    await fx.resolve(b);
    await fx.check("both cards answered remotely", 0);
  });

  it("keeps a parallel card visible when one is withdrawn after the worker resumed", async () => {
    const a: Interaction = { machine_id: "studio", session_id: "writer", id: "first", kind: "question", created_at: AT, questions: [{ question: "Which edition?" }] };
    const b: Interaction = { ...a, id: "second", created_at: "2026-11-25T10:00:30Z", questions: [{ question: "Which format?" }] };
    const fx = await mountCoreNotesTree({ cards: [a, b] });
    await fx.resume();
    await fx.check("worker resumed with two cards pending", 1, 0);
    await fx.resolve(a);
    await flush();
    expect.soft(await fx.badge(), "one withdrawn while resumed").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect(getState().interactions.map((ix) => ix.id)).toEqual(["second"]);
    await fx.resolve(b);
    await fx.check("both cards withdrawn while resumed", 0);
  });

  it("invalidates stop evidence when the worker leaves working before the old card resolves", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.check("worker resumed with the old card pending", 1, 0);
    await fx.idle();
    await flush();
    expect.soft(await fx.badge(), "worker idle with old card pending").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "old card withdrawn after leaving working").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "old card withdrawn after leaving working").toBe(0);
  });

  it("starts a new wait cleanly on a rapid working -> needs_you switch", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await fx.check("old card answered remotely", 0);
    const next: Interaction = { ...old, id: "format", created_at: "2026-11-25T10:01:00Z", questions: [{ question: "Which format?" }] };
    await fx.wait({ updated_at: "2026-11-25T10:01:00Z" });
    await fx.interaction(next);
    await flush();
    expect.soft(await fx.badge(), "new wait after rapid working -> needs_you").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "new wait after rapid working -> needs_you").toBeGreaterThan(0);
    await fx.resume();
    await fx.resolve(next);
    await fx.check("new question answered remotely", 0);
  });

  it("invalidates held stop evidence on disconnect and reconnect", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.check("worker resumed with the old card pending", 1, 0);
    await fx.disconnect();
    await fx.reconnect();
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "old card withdrawn across a disconnect").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "old card withdrawn across a disconnect").toBe(0);
    expect(getState().interactions).toEqual([]);
  });

  it("keeps the settled sidebar across an early direction tree refresh", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.check("worker resumed with the old card pending", 1, 0);
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: "draft", title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    await fx.check("early tree refresh", 0);
    await fx.resolve(old);
    await fx.check("interaction_resolved after early tree refresh", 0);
    expect(getState().interactions).toEqual([]);
  });

  it("keeps the settled sidebar across a late direction tree refresh", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await fx.check("settled before late tree refresh", 0);
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: "draft", title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    await fx.check("late tree refresh", 0);
    expect(getState().interactions).toEqual([]);
  });

  it("keeps the settled state when the last sidebar subscriber unmounts and remounts", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.check("worker resumed with the old card pending", 1, 0);
    await fx.hide();
    await fx.resolve(old);
    await flush();
    await fx.show();
    await fx.check("sidebar remounted after remote answer", 0);
    expect(getState().interactions).toEqual([]);
  });

  it("resets the wait evidence on a direction tree lifecycle reset", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await fx.check("settled before tree reset", 0);
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: "draft", title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    // Resetting the tree (another login / another tree) drops the old evidence; a fresh stale waiting tree is not suppressed.
    act(() => resetDirectionTree());
    await flush();
    await fx.refreshTree({ id: "notes", counts: { needs_you: 1 }, tasks: [{ id: "draft", title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] });
    await flush();
    expect.soft(await fx.badge(), "stale waiting tree after tree reset").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
  });

  it("keeps an ordinary same-conversation sub-decision in the sidebar and tray after the old card resolves", async () => {
    const fx = await mountCoreNotesTree({ child: "ordinary" });
    await flush();
    const initial = await fx.badge();
    expect.soft(initial?.[0], "initial ordinary sub-decision").toBe("needs_you");
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "ordinary sub-decision remains after old card resolves").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "tray counts the ordinary sub-decision").toBe(1);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')?.click());
    await flush();
    expect(host.querySelector('[data-needs-row="task:date"]')?.textContent).toContain("Set a date");
  });

  it("observes an intermediate idle inside one same-frame burst and notifies views once", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.check("initial wait", 1);
    const notified = vi.fn();
    const unsubscribe = subscribe(notified);
    try {
      await fx.batch([
        { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
        { type: "session", session: fx.session({ state: "idle", status: "idle", pending_interactions: 0 }) },
        { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
        { type: "interaction_resolved", id: old.id, created_at: old.created_at },
      ]);
      expect(notified, "coalesced view notification count").toHaveBeenCalledTimes(1);
      expect.soft(await fx.badge(), "intermediate idle invalidates stop evidence").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
      expect.soft(await fx.tray(), "tray cleared after the burst").toBe(0);
      expect(getState().interactions).toEqual([]);
    } finally {
      unsubscribe();
    }
  });

  it("observes a remote answer while the sidebar has never mounted, and shows running on first reveal", async () => {
    const fx = await mountCoreNotesTree({ autoShow: false });
    const old = fx.card();
    fx.clearRequested();
    await fx.resume();
    await fx.resolve(old);
    await flush();
    expect(fx.requested().filter((p) => p.includes("todo=") || p.includes("/feed")), "hidden sidebar does not fetch Agents or feeds").toEqual([]);
    await fx.show();
    await fx.check("first sidebar reveal after hidden remote answer", 0);
    expect(getState().interactions).toEqual([]);
  });

  it.each([
    { scenario: "anonymous item and an ordinary sub-decision", anonymous: true, child: "ordinary" as const, delivery: false, expected: 2, tray: ["task:date"] },
    { scenario: "anonymous item, an ordinary sub-decision and an explicit delivery approval", anonymous: true, child: "ordinary" as const, delivery: true, expected: 3, tray: ["task:approval", "task:date"] },
    { scenario: "an ordinary sub-decision and an explicit delivery approval", anonymous: false, child: "ordinary" as const, delivery: true, expected: 2, tray: ["task:approval", "task:date"] },
  ])("keeps every unlisted and visible request through the remote answer with $scenario", async ({ anonymous, child, delivery, expected, tray }) => {
    const fx = await mountCoreNotesTree({ anonymous, child, delivery, trayConversation: "notes" });
    const expectedBadge = ["needs_you", t("sidebar.leader_needs_you", { count: expected })];
    expect.soft(await fx.badge(), "initial count").toEqual(expectedBadge);
    const old = fx.card();
    await fx.resume();
    expect.soft(await fx.badge(), "resumed count").toEqual(expectedBadge);
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "withdrawn count").toEqual(expectedBadge);
    const rows = await fx.openTray();
    expect.soft(rows.map(([key]) => key).sort(), "exact visible request rows").toEqual(tray);
    expect.soft(await fx.tray(), "exact tray total").toBe(tray.length);
  });

  it.each([false, true])("counts a remaining quiet explicit approval once after the remote answer (anonymous=%s)", async (anonymous) => {
    const fx = await mountCoreNotesTree({ delivery: true, anonymous, trayConversation: "notes" });
    const expected = anonymous ? 2 : 1;
    const badge = ["needs_you", t("sidebar.leader_needs_you", { count: expected })];
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "approval only count").toEqual(badge);
    const rows = await fx.openTray();
    expect.soft(rows.map(([key]) => key), "exact approval tray rows").toEqual(["task:approval"]);
    expect.soft(await fx.tray(), "exact approval tray total").toBe(1);
  });

  it.each([false, true])("counts an independent root approval with the anonymous remainder (anonymous=%s)", async (anonymous) => {
    const fx = await mountCoreNotesTree({ delivery: true, deliveryRoot: true, anonymous, trayConversation: "notes" });
    const expected = 1 + (anonymous ? 1 : 0);
    const badge = ["needs_you", t("sidebar.leader_needs_you", { count: expected })];
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "independent approval and anonymous count").toEqual(badge);
    const rows = await fx.openTray();
    expect.soft(rows.map(([key]) => key), "exact independent root approval tray rows").toEqual(["task:approval"]);
    expect.soft(await fx.tray(), "exact independent root approval tray total").toBe(1);
  });

  it("counts a grandchild delivery approval under its visible carrier root", async () => {
    const fx = await mountCoreNotesTree({ delivery: true, deliveryMiddle: true, trayConversation: "notes" });
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "multi-level carried approval count").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    const rows = await fx.openTray();
    expect.soft(rows.map(([key]) => key), "exact multi-level carrier tray rows").toEqual([`task:${taskID("draft")}`]);
    expect.soft(await fx.tray(), "exact multi-level carrier tray total").toBe(1);
  });

  it.each(["unknown", "missing", "control"] as const)("clears the withdrawal credential before the first tree on %s interruption", async (mode) => {
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    if (mode === "unknown") {
      await fx.batch([
        { type: "session", session: fx.session({ state: "unknown", status: "unknown", pending_interactions: 0 }) },
        { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
      ]);
    } else if (mode === "missing") {
      act(() => dropSession("studio", "writer"));
      await flush();
      await fx.resume();
    }
    await fx.releaseTree();
    await fx.show();
    if (mode === "control") await fx.check("control settles after the first tree", 0);
    else await fx.check("interrupted credential does not settle a stale first tree", 1, 0);
  });

  it.each(["unknown", "missing", "control"] as const)("truncates a reverse withdrawal before the first tree on %s interruption", async (mode) => {
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    await fx.resolve(old);
    await flush();
    if (mode === "unknown") {
      await fx.batch([
        { type: "session", session: fx.session({ state: "unknown", status: "unknown", pending_interactions: 0 }) },
        { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
      ]);
    } else if (mode === "missing") {
      act(() => dropSession("studio", "writer"));
      await flush();
      await fx.resume();
    } else {
      await fx.resume();
    }
    await fx.releaseTree();
    await fx.show();
    if (mode === "control") await fx.check("reverse control settles after the first tree", 0);
    else await fx.check("interrupted reverse withdrawal does not settle a stale first tree", 1, 0);
  });

  it.each(["forward", "reverse", "local"] as const)("settles opaque slash machine and session ids (%s)", async (mode) => {
    const fx = await mountCoreNotesTree({ opaqueIds: true });
    const old = fx.card();
    if (mode === "forward") {
      await fx.resume();
      await fx.resolve(old);
    } else if (mode === "reverse") {
      await fx.resolve(old);
      await flush();
      await fx.resume();
    } else {
      await fx.localAnswer(old);
    }
    await fx.check("slash opaque ids settled", 0);
    expect(getState().interactions).toEqual([]);
  });

  it.each(["forward", "reverse"] as const)("does not revive a stale named tree row after Core settles it (%s)", async (order) => {
    const root = { id: taskID("draft"), title: "Draft", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID("notes"), updated_at: AT, created_at: AT };
    const detail = (patch: Record<string, unknown>) => taskDetailToTodoRow({ ...root, ...patch } as never)!;
    const deferred = detail({ phase: "needs_you", ask_pending: true,
      supervision: { supervisor: "notes", state: "needs_user" }, ask: { outcome: "decide", verdict: "Pick one", asked_at: AT } });
    const states: Array<{ name: string; todo: Todo; running?: boolean; defer?: Todo }> = [
      { name: "done", todo: taskSummaryToTodo({ ...root, phase: "done" } as never) },
      { name: "waiting dependency", todo: taskSummaryToTodo({ ...root, phase: "waiting", wait: { kind: "dependency" } } as never) },
      { name: "working", todo: taskSummaryToTodo({ ...root, phase: "working" } as never), running: true },
      { name: "ordinary acceptance", todo: detail({ phase: "pending_review", supervision: { supervisor: "notes", state: "user_check" } }) },
      { name: "local defer", todo: deferred, defer: deferred },
    ];
    for (const state of states) {
      const fx = await mountCoreNotesTree();
      expect.soft(await fx.badge(), `${state.name} initial`).toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
      const old = fx.card();
      const apply = async () => {
        if (state.defer) await act(async () => { deferLater(decisionLaterKey(state.defer!)); });
        await fx.setRootTodo(state.todo);
      };
      if (order === "forward") {
        await apply();
        await fx.resolve(old);
      } else {
        await fx.resolve(old);
        await flush();
        await apply();
      }
      await flush();
      const badge = await fx.badge();
      if (state.running) expect.soft(badge, `${state.name} ${order}`).toEqual(["running", "1"]);
      else expect.soft(badge?.[0], `${state.name} ${order}`).not.toBe("needs_you");
      expect.soft(await fx.tray(), `${state.name} ${order} tray`).toBe(0);
    }
  });

  it("keeps a new same-id live answer visible when Core is working on a partially loaded tree", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resolve(old);
    await flush();
    const root = { id: taskID("draft"), title: "Draft", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID("notes"), updated_at: AT, created_at: AT };
    await fx.setRootTodo(taskSummaryToTodo({ ...root, phase: "working" } as never));
    const fresh: Interaction = { ...old, created_at: "2026-11-25T10:01:00Z", questions: [{ question: "Which edition now?" }] };
    await fx.interaction(fresh);
    await flush();
    expect.soft(await fx.badge(), "live card waits in the sidebar").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "live card waits in the tray").toBe(1);
    expect.soft((await fx.openTray()).find(([key]) => key === "agent:studio/writer")?.[1], "new card text").toContain("Which edition now?");
  });

  it.each(["local-later", "server-later"] as const)("keeps a worker's new same-id live card visible after task decision Later on a partially loaded tree (%s)", async (laterMode) => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.resolve(old);
    await flush();
    const root = {
      id: taskID("draft"), title: "Draft", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID("notes"), origin: "notes", created_at: AT, updated_at: AT,
      done_at: null, notes: "", agents: [],
      phase: "needs_you", ask_pending: true,
      supervision: { supervisor: "notes", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Pick one", asked_at: AT },
      ...(laterMode === "server-later" ? { decision_later: { round_at: AT, at: AT } } : {}),
    };
    const deferred = taskDetailToTodoRow(root as never)!;
    if (laterMode === "local-later") await act(async () => { deferLater(decisionLaterKey(deferred)); });
    await fx.setRootTodo(deferred);
    await flush();
    // Control: Later suppresses the task's own decision before any live worker card arrives.
    expect.soft((await fx.badge())[0], "later suppresses task decision alone").not.toBe("needs_you");
    expect.soft(await fx.tray(), "tray is 0 before live card").toBe(0);
    // New same-id live direct card arrives for the worker: Later must NOT suppress it.
    const fresh: Interaction = { ...old, created_at: "2026-11-25T10:01:00Z", questions: [{ question: "Need input now?" }] };
    await fx.interaction(fresh);
    await flush();
    expect.soft(await fx.badge(), "live card beats Later in sidebar").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    expect.soft(await fx.tray(), "live card beats Later in tray").toBe(1);
    // Control: closing the task still excludes it from needs_you.
    await fx.setRootTodo(taskSummaryToTodo({ ...root, phase: "done" } as never));
    await flush();
    expect.soft((await fx.badge())[0], "closed task stays quiet").not.toBe("needs_you");
  });

  it("keeps worker reassignment counts aligned with tray in same-direction and cross-direction layouts", async () => {
    const worker = { machine_id: "studio", session_id: "writer" };
    const card: Interaction = { ...worker, id: "ask-reassigned", kind: "question", created_at: AT, questions: [{ question: "Next step?" }] };
    const nextSession: Session = {
      ...worker, title: "Writer", cwd: "/project", status: "blocked", state: "needs_you",
      pending_interactions: 1, updated_at: AT, todo: { id: "next", title: "Next task" },
    };
    const oldIdle = taskSummaryToTodo({
      id: taskID("old"), title: "Old task", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID("notes"), updated_at: AT, phase: "idle", idle: { reason: "not_started" },
    });
    const oldOwnDecision = taskDetailToTodoRow({
      id: taskID("old"), title: "Old task", manager: taskManagerID(defaultManager()),
      effective_direction_id: conversationID("notes"), origin: "notes", created_at: AT, updated_at: AT,
      done_at: null, notes: "", quiet: false, agents: [],
      phase: "needs_you", supervision: { supervisor: "notes", state: "needs_user" },
      ask: { outcome: "decide", verdict: "Old task own decision", asked_at: AT },
    })!;
    const makeNext = (dir: string): Todo => ({
      id: "next", title: "Next task", origin: dir, effective_direction_id: dir,
      created_at: AT, updated_at: AT, agents: [{ ...worker, linked_at: AT }],
    });
    let todos: Todo[] = [oldIdle, makeNext("notes")];
    const staleTree = {
      directions: [
        { id: "notes", name: "Notes", counts: { needs_you: 1, working: 0, stuck: 0, review: 0 },
          tasks: [{ id: oldIdle.id, title: oldIdle.title, state: "needs_you", agents: [{ ...worker, title: "Writer", state: "needs_you" }] }] },
        { id: "current", name: "Current", counts: { needs_you: 0, working: 0, stuck: 0, review: 0 }, tasks: [] },
      ],
    };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: false, leaders: ["notes", "current"],
        conversations: [conv("main", "Persona"), conv("notes", "Notes"), conv("current", "Current")],
      });
      if (path === "/api/v1/assistant/directions/tree") return Response.json(staleTree);
      if (path === "/api/v1/todos") return Response.json({ todos });
      if (path === "/api/v1/sessions") return Response.json({ sessions: [nextSession] });
      if (path === "/api/v1/interactions") return Response.json({ interactions: [card] });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }, { id: "studio", online: true }] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    act(() => root.render(<>
      <Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />
      <AssistantActionBar conversation="notes" />
    </>));
    await flush();
    const rowBadge = (dir: string) => host.querySelector(`a[href="/persona/${dir}"] [data-subtask-badge]`)?.textContent ?? "";
    const trayCount = () => Number(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent ?? 0);

    // Same-direction: Notes badge = 1, tray = 1 (task:next only).
    expect.soft(rowBadge("notes"), "same-dir badge").toBe(t("sidebar.leader_needs_you", { count: 1 }));
    expect.soft(trayCount(), "same-dir tray").toBe(1);

    // Cross-direction: Notes = 0 (no needs_you), Current = 1.
    todos = [oldIdle, makeNext("current")];
    await act(async () => { await refreshTodos(); });
    await flush();
    expect.soft(host.querySelector('a[href="/persona/notes"] [data-subtask-badge]')?.getAttribute("data-subtask-badge"), "cross-dir old home quiet").not.toBe("needs_you");
    expect.soft(rowBadge("current"), "cross-dir new home badge").toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Cross-direction with old task's own independent decision: Notes = 1, Current = 1.
    todos = [oldOwnDecision, makeNext("current")];
    await act(async () => { await refreshTodos(); });
    await flush();
    expect.soft(rowBadge("notes"), "cross-dir old task own decision preserved").toBe(t("sidebar.leader_needs_you", { count: 1 }));
    expect.soft(rowBadge("current"), "cross-dir new home still 1").toBe(t("sidebar.leader_needs_you", { count: 1 }));
  });

  it("settles reverse withdrawal when a working tree starts refreshing between resolve and working", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    // Start from an existing working tree (no waiting row) with no refresh in flight.
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    // Reverse order: card resolves first while worker is still needs_you.
    await fx.resolve(old);
    await flush();
    // Refresh starts after resolve and holds a stale waiting tree.
    await fx.holdTree({ id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] });
    // Worker resumes working while the stale waiting tree is in flight.
    await fx.resume();
    // Release the stale waiting tree: sidebar must show running, not flip back to needs_you.
    await fx.releaseTree();
    await fx.check("reverse withdrawal across post-resolve refresh stays running", 0);
  });

  it.each(["idle", "unknown", "missing", "control"] as const)("does not let a legitimate empty tree re-arm an interrupted observation in Sidebar (%s)", async (mode) => {
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    // Start a second concurrent tree read (stale waiting) while the first read is set to return empty.
    fx.setNode({ id: "__empty__", counts: { needs_you: 0 }, tasks: [] });
    // First read already started by mountCoreNotesTree (captured waiting snapshot); replace with clean double hold:
    await fx.releaseTree();
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    await fx.show();
    // Queue two concurrent in-flight reads: read A = empty tree, read B = stale waiting tree.
    await fx.holdTree({ id: "__empty__", counts: { needs_you: 0 }, tasks: [] });
    await fx.holdConcurrentTree({ id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] });
    await fx.resume();
    if (mode === "idle") {
      await fx.idle();
      await fx.resume();
    } else if (mode === "unknown") {
      await fx.batch([
        { type: "session", session: fx.session({ state: "unknown", status: "unknown", pending_interactions: 0 }) },
        { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
      ]);
    } else if (mode === "missing") {
      act(() => dropSession("studio", "writer"));
      await flush();
      await fx.resume();
    }
    // Release read A (legitimate empty tree), then withdraw card, then release read B (late stale waiting tree).
    await fx.releaseTree(0);
    await fx.resolve(old);
    await fx.releaseTree(0);
    fx.setTreeHeld(false);
    if (mode === "control") await fx.check("uninterrupted control settles across empty tree", 0);
    else await fx.check(`interrupted (${mode}) stays waiting after empty tree`, 1, 0);
  });

  it.each(["mode-switch-abort", "concurrent-newer-wins"] as const)("does not let an aborted or superseded old-read evidence suppress a newer waiting tree (%s)", async (scenario) => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    const waitingNode = { id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] };
    // Start from an existing working tree.
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    // Read 6 starts and is held in flight; worker resumes and card withdraws.
    await fx.holdTree(waitingNode);
    await fx.resume();
    await fx.resolve(old);
    if (scenario === "mode-switch-abort") {
      // Switching mode aborts read 6 and starts new-mode read 7, which resolves with a waiting tree.
      fx.setNode(waitingNode);
      fx.setTreeHeld(false);
      await act(async () => { writeSidebarConversationTreeEnabled(false); });
      await flush();
    } else {
      // Concurrent read 7 starts after withdrawal and returns BEFORE read 6.
      await fx.holdConcurrentTree(waitingNode);
      await fx.releaseTree(1);
      await fx.releaseTree(0);
      fx.setTreeHeld(false);
    }
    expect.soft(await fx.badge(), `${scenario} shows needs_you`).toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
  });

  it.each(["A", "B"] as const)("keeps DOM identity and focus when %s of two slash-colliding workers withdraws", async (first) => {
    const aOwner = { machine_id: "studio/eu", session_id: "writer" };
    const bOwner = { machine_id: "studio", session_id: "eu/writer" };
    const workers: Session[] = [
      { ...aOwner, title: "Worker A", cwd: "/project", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
      { ...bOwner, title: "Worker B", cwd: "/project", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
    ];
    let cards: Interaction[] = [
      { ...aOwner, id: "card-a", kind: "question", created_at: AT, questions: [{ question: "Ask A" }] },
      { ...bOwner, id: "card-b", kind: "question", created_at: AT, questions: [{ question: "Ask B" }] },
    ];
    const node = { id: "notes", counts: { needs_you: 2 }, tasks: [
      { id: taskID("task-a"), title: "Task A", state: "needs_you", agents: [{ ...aOwner, title: "A", state: "needs_you" }] },
      { id: taskID("task-b"), title: "Task B", state: "needs_you", agents: [{ ...bOwner, title: "B", state: "needs_you" }] },
    ] };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({ machine_id: "hub", main: "main", sidebar_derived_nav: false,
        conversations: [conv("main", "Persona"), conv("notes", "Notes")] });
      if (path === "/api/v1/assistant/directions/tree") return Response.json({ directions: [], conversations: [node] });
      if (path === "/api/v1/todos") return Response.json({ todos: [] });
      if (path === "/api/v1/sessions") return Response.json({ sessions: workers });
      if (path === "/api/v1/interactions") return Response.json({ interactions: cards });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }, { id: "studio/eu", online: true }, { id: "studio", online: true }] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    act(() => connect());
    act(() => { FakeSocket.last!.readyState = 1; FakeSocket.last!.open(); });
    await protocolPush({ type: "hello", server_version: "v1", event_stream: "stream", event_seq: 1, resumed: true, features: [] });
    const consoleError = vi.spyOn(console, "error");
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    act(() => root.render(<><Sidebar {...props} /><AssistantActionBar conversation="main" /></>));
    await flush();
    const badge = () => host.querySelector('a[href="/persona/notes"] [data-subtask-badge]');
    const tray = () => Number(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent ?? 0);
    expect(badge()?.getAttribute("data-subtask-badge")).toBe("needs_you");
    expect(badge()?.textContent).toContain("2");
    act(() => host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')?.click());
    await flush();
    const rowFor = (title: string) => [...host.querySelectorAll<HTMLButtonElement>("button[data-needs-row]")]
      .find((row) => row.textContent?.includes(title))!;
    const firstIndex = first === "A" ? 0 : 1;
    const otherIndex = 1 - firstIndex;
    const targetRow = rowFor(`Worker ${first}`);
    const otherRow = rowFor(`Worker ${otherIndex === 0 ? "A" : "B"}`);
    expect(targetRow).toBeTruthy();
    expect(otherRow).toBeTruthy();
    expect(targetRow.getAttribute("data-needs-row")).not.toBe(otherRow.getAttribute("data-needs-row"));
    act(() => targetRow.focus());
    expect(document.activeElement).toBe(targetRow);
    const target = { ...workers[firstIndex], state: "working" as const, status: "working", pending_interactions: 0 };
    cards = cards.filter((card) => card.id !== (firstIndex === 0 ? "card-a" : "card-b"));
    await protocolPush({ type: "session", session: target });
    await protocolPush({ type: "interaction_resolved", id: firstIndex === 0 ? "card-a" : "card-b", created_at: AT });
    await flush();
    expect.soft(badge()?.getAttribute("data-subtask-badge"), "the other worker waits").toBe("needs_you");
    expect.soft(badge()?.textContent, "the other worker remains counted").toContain("1");
    expect.soft(tray(), "one card still waits").toBe(1);
    const surviving = rowFor(`Worker ${otherIndex === 0 ? "A" : "B"}`);
    expect(surviving, "the surviving row keeps its DOM node").toBe(otherRow);
    expect(targetRow.isConnected, "the withdrawn row is gone").toBe(false);
    expect(document.activeElement, "focus does not move to the other worker").not.toBe(surviving);
    const other = { ...workers[otherIndex], state: "working" as const, status: "working", pending_interactions: 0 };
    cards = [];
    await protocolPush({ type: "session", session: other });
    await protocolPush({ type: "interaction_resolved", id: otherIndex === 0 ? "card-a" : "card-b", created_at: AT });
    await flush();
    expect.soft(badge()?.getAttribute("data-subtask-badge"), "both workers settled").not.toBe("needs_you");
    expect.soft(tray(), "no card remains").toBe(0);
    expect(consoleError.mock.calls.filter((args) => args.some((arg) => typeof arg === "string" && arg.includes("same key"))), "no duplicate key warning").toEqual([]);
  });

  it("merges tree named and anonymous waits before adding an independent unstarted plan", async () => {
    const fx = await mountCoreNotesTree({ anonymous: true, plan: true });
    const badge = (count: number) => ["needs_you", t("sidebar.leader_needs_you", { count })];
    expect.soft(await fx.badge(), "initial tree wait, anonymous and plan").toEqual(badge(3));
    const old = fx.card();
    await fx.resume();
    expect.soft(await fx.badge(), "resumed while the old card is pending").toEqual(badge(3));
    await fx.resolve(old);
    await flush();
    expect.soft(await fx.badge(), "anonymous wait and independent plan").toEqual(badge(2));
  });

  it.each([
    { order: "forward", anonymous: 0, partial: false },
    { order: "reverse", anonymous: 0, partial: false },
    { order: "forward", anonymous: 1, partial: false },
    { order: "reverse", anonymous: 1, partial: false },
    { order: "forward", anonymous: 0, partial: true },
    { order: "reverse", anonymous: 1, partial: true },
  ])("keeps the independent decision boundary ($order, anonymous=$anonymous, partial=$partial)", async ({ order, anonymous, partial }) => {
    const fx = await mountCoreNotesTree({ independent: true, anonymous: anonymous === 1, omitParentTodo: partial });
    const badge = (count: number) => ["needs_you", t("sidebar.leader_needs_you", { count })];
    const initial = 2 + anonymous;
    expect.soft(await fx.badge(), "initial count").toEqual(badge(initial));
    const old = fx.card();
    if (order === "forward") {
      await fx.resume();
      expect.soft(await fx.badge(), "resumed count").toEqual(badge(initial));
      await fx.resolve(old);
    } else {
      await fx.resolve(old);
      await flush();
      expect.soft(await fx.badge(), "withdrawn before resume").toEqual(badge(initial));
      await fx.resume();
    }
    await flush();
    expect.soft(await fx.badge(), "settled independent count").toEqual(badge(1 + anonymous));
    const rows = await fx.openTray();
    expect.soft(rows.map(([key]) => key), "independent request row").toEqual(["task:todo_od_date"]);
    expect.soft(await fx.tray(), "settled tray total").toBe(1);
  });

  it.each(["early", "late"] as const)("settles the first direction tree read when it arrives %s", async (arrival) => {
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    if (arrival === "early") {
      await fx.releaseTree();
      await fx.show();
      await fx.check("waiting tree arrived before the answer", 1);
      await fx.resume();
      await fx.resolve(old);
      await fx.check("settled after the early first tree read", 0);
    } else {
      await fx.resume();
      await fx.resolve(old);
      await flush();
      await fx.releaseTree();
      await fx.show();
      await fx.check("first reveal after the stale first tree read", 0);
    }
    expect(getState().interactions).toEqual([]);
  });

  it.each(["early", "late"] as const)("keeps the settled wait across an %s in-flight direction tree refresh", async (arrival) => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.check("initial wait", 1);
    await fx.holdTree();
    if (arrival === "early") {
      await fx.releaseTree();
      await fx.check("early refresh response", 1);
      await fx.resume();
      await fx.resolve(old);
      await fx.check("settled after the early refresh response", 0);
    } else {
      await fx.resume();
      await fx.check("resumed while the refresh is in flight", 1, 0);
      await fx.resolve(old);
      await fx.check("settled before the late refresh response", 0);
      await fx.releaseTree();
      await fx.check("late refresh response", 0);
    }
  });

  it("does not suppress a genuinely newer tree wait after a settled stale read", async () => {
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await flush();
    await fx.releaseTree();
    await fx.show();
    await fx.check("settled stale first tree", 0);
    await fx.refreshTree({ id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] });
    await flush();
    expect.soft(await fx.badge(), "genuinely newer tree wait").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
  });

  it("keeps direction tree read generations monotonic across conversation tree mode switches", async () => {
    writeSidebarConversationTreeEnabled(false);
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    await fx.releaseTree();
    await fx.show();
    await fx.check("first tree", 1);
    const waiting = { id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] };
    await fx.refreshTree(waiting);
    await fx.refreshTree(waiting);
    await fx.resume();
    await fx.resolve(old);
    await fx.check("old wait settled in the old mode", 0);
    await act(async () => { writeSidebarConversationTreeEnabled(true); });
    await flush();
    expect.soft(await fx.badge(), "new same-key waiting tree after the mode switch").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
    const next: Interaction = { ...old, id: "next", created_at: "2026-11-25T10:01:00Z", questions: [{ question: "Which format?" }] };
    await fx.interaction(next);
    await fx.wait();
    await fx.check("new waiting request with the same key", 1);
    await fx.refreshTree(waiting);
    await fx.check("later waiting tree read", 1);
  });

  it("settles when the first waiting tree arrives between the remote resume and card withdrawal", async () => {
    const fx = await mountCoreNotesTree({ autoShow: false, holdTree: true });
    const old = fx.card();
    await fx.resume();
    await fx.releaseTree();
    await fx.show();
    await fx.check("first tree arrived while the old card is still pending", 1, 0);
    await fx.resolve(old);
    await fx.check("old card withdrawn after the first tree", 0);
    expect(getState().interactions).toEqual([]);
  });

  it("keeps the settled working state when an existing working tree lacks the worker row before a late stale refresh", async () => {
    const fx = await mountCoreNotesTree();
    const old = fx.card();
    await fx.check("initial wait", 1);
    await fx.resume();
    await fx.check("resumed with the old card pending", 1, 0);
    await fx.refreshTree({ id: "notes", counts: { needs_you: 0, working: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "working",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "working" }] }] });
    await fx.check("working tree without a waiting worker row", 0);
    await fx.holdTree({ id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] });
    await fx.resolve(old);
    await fx.check("old card withdrawn while a stale waiting refresh is in flight", 0);
    await fx.releaseTree();
    await fx.check("late stale waiting refresh", 0);
  });

  it.each(["in-flight", "tree-first"] as const)("keeps waiting after an interrupted same-frame working burst with the %s tree", async (mode) => {
    const fx = await mountCoreNotesTree(mode === "in-flight" ? { autoShow: false, holdTree: true } : {});
    const old = fx.card();
    await fx.batch([
      { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
      { type: "session", session: fx.session({ state: "idle", status: "idle", pending_interactions: 0 }) },
      { type: "session", session: fx.session({ state: "working", status: "working", pending_interactions: 0 }) },
      { type: "interaction_resolved", id: old.id, created_at: old.created_at },
    ]);
    if (mode === "in-flight") {
      await fx.releaseTree();
      await fx.show();
    }
    await fx.check("interrupted working burst stays waiting", 1, 0);
  });

  it("clears settled wait evidence on an account reset while the initial load is incomplete", async () => {
    const fx = await mountCoreNotesTree({ machinesHang: true });
    const old = fx.card();
    await protocolPush({ type: "session", session: fx.session({ state: "needs_you", status: "blocked", pending_interactions: 1 }) });
    await protocolPush({ type: "interaction", interaction: old });
    await fx.localAnswer(old);
    await fx.check("local answer before initial load completes", 0);
    expect(getState().loaded, "initial load is still incomplete").toBe(false);
    act(() => reset());
    await flush();
    fx.setNode({ id: "notes", counts: { needs_you: 1 }, tasks: [{ id: taskID("draft"), title: "Draft", state: "needs_you",
      agents: [{ machine_id: "studio", session_id: "writer", title: "Write notes", state: "needs_you" }] }] });
    await fx.reload();
    await fx.reconnect();
    await protocolPush({ type: "session", session: fx.session({ state: "needs_you", status: "blocked", pending_interactions: 1, updated_at: "2026-11-25T10:01:00Z" }) });
    await act(async () => { await refreshDirectionTree({ force: true }); });
    await flush();
    expect.soft(await fx.badge(), "new account waiting tree").toEqual(["needs_you", t("sidebar.leader_needs_you", { count: 1 })]);
  });

  it("shows the same settled working state in the hover and focus details as in the sidebar row", async () => {
    const matchMedia = vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
      matches: query.includes("hover: hover") && query.includes("pointer: fine"), media: query, onchange: null,
      addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
    }) as MediaQueryList);
    const bounds = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockReturnValue({
      top: 120, right: 264, bottom: 152, left: 0, width: 264, height: 32, x: 0, y: 120, toJSON() {},
    } as DOMRect);
    try {
    const fx = await mountCoreNotesTree({ hover: true });
    const old = fx.card();
    await fx.resume();
    await fx.resolve(old);
    await fx.check("remote answer settled", 0);
    const link = rowLink();
    act(() => link.dispatchEvent(new PointerEvent("pointerover", { pointerType: "mouse", bubbles: true, relatedTarget: document.body })));
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 280)); await vi.dynamicImportSettled(); });
    await flush();
    const progress = () => document.querySelector("[data-sidebar-row-hover-card] [data-sidebar-hover-progress]");
    expect(progress()?.textContent).toContain("Draft");
    expect(progress()?.textContent).toContain(t("sidebar-row-hover.background_work"));
    expect(progress()?.textContent).toContain(directionStateName("working"));
    expect(progress()?.textContent).not.toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(rowLink().querySelector("[data-subtask-badge]")?.getAttribute("data-subtask-badge")).toBe("running");
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(document.querySelector("[data-sidebar-row-hover-card]")).toBeNull();
    // Keyboard focus shows the same settled detail as the pointer and the row badge.
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true })));
    act(() => rowLink().focus());
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 280)); await vi.dynamicImportSettled(); });
    await flush();
    expect(progress()?.textContent).toContain("Draft");
    expect(progress()?.textContent).toContain(directionStateName("working"));
    expect(progress()?.textContent).not.toContain(t("sidebar.leader_needs_you", { count: 1 }));
    } finally {
      matchMedia.mockRestore();
      bounds.mockRestore();
    }
    expect(vi.isMockFunction(window.matchMedia), "matchMedia spy restored").toBe(false);
    expect(vi.isMockFunction(HTMLElement.prototype.getBoundingClientRect), "bounds spy restored").toBe(false);
  });

  it("shows a direction beyond Recent in three-column Waiting and returns its badge to Main on other tabs", async () => {
    const chats = Array.from({ length: 5 }, (_, i) => conv(`chat-${i}`, `Chat ${i}`));
    const todo: Todo = {
      id: "booking", title: "Book tickets", origin: "trip", created_at: AT, updated_at: AT,
      ask: { outcome: "decide", verdict: "Choose a date", asked_at: AT },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: true, conversation_pins_orthogonal: true, leaders: ["trip"],
        conversations: [conv("main", "Persona"), ...chats, conv("trip", "Trip", "2026-11-01T00:00:00Z")],
      });
      if (path === "/api/v1/assistant/directions/tree") return Response.json({
        directions: [{ id: "trip", name: "Trip", counts: { needs_you: 1 }, tasks: [{ id: todo.id, title: todo.title, state: "needs_you" }] }],
        conversations: [],
      });
      if (path === "/api/v1/todos") return Response.json({ todos: [todo] });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    await act(async () => root.render(<><Sidebar {...props} /><SidebarRail {...props} /></>));
    await flush();
    expect(host.querySelector('[data-waiting-chats] a[href="/persona/trip"]')).not.toBeNull();
    expect(host.querySelector("[data-main-waiting]")).toBeNull();
    expect(host.querySelector('[data-sidebar-rail] a[href="/"]')?.getAttribute("aria-label")).toBe(t("sidebar.main_chat"));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-primary-tab="local"]')!.click());
    expect(host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting")).toBe("1");
    await act(async () => root.render(<SidebarRail {...props} />));
    expect(host.querySelector('[data-sidebar-rail] a[href="/"]')?.getAttribute("aria-label")).toBe(t("sidebar.main_waiting_badge_title", { count: 1 }));
  });

  it.each([
    { derived: false, grouped: false },
    { derived: true, grouped: false },
    { derived: false, grouped: true },
    { derived: true, grouped: true },
  ])("applies a saved Recent fold only when Recent can fold (derived: $derived, grouped: $grouped)", async ({ derived, grouped }) => {
    localStorage.setItem("fold:recent-chats", "1");
    const conversations = [conv("main", "Persona"), conv("trip", "Trip"), conv("work", "Work")];
    const todo: Todo = {
      id: "booking", title: "Book tickets", origin: "trip", created_at: AT, updated_at: AT,
      ask: { outcome: "decide", verdict: "Choose a date", asked_at: AT },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: derived, leaders: grouped ? ["work"] : [], conversations,
      });
      if (path === "/api/v1/assistant/directions/tree") return Response.json({
        directions: grouped ? [{ id: "work", name: "Work", tasks: [] }] : [],
        conversations: [{ id: "trip", counts: { needs_you: 1 }, tasks: [{ id: todo.id, title: todo.title, state: "needs_you" }] }],
      });
      if (path === "/api/v1/todos") return Response.json({ todos: [todo] });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    await act(async () => root.render(<><Sidebar {...props} /><SidebarRail {...props} /></>));
    await flush();
    expect(Boolean(host.querySelector("[data-sidebar-chats-panel]"))).toBe(derived);
    if (!grouped) expect(host.querySelector('a[href="/persona/trip"]')?.textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting")).toBe(grouped ? "1" : undefined);
    expect(host.querySelector('[data-sidebar-rail] a[href="/"]')?.getAttribute("aria-label")).toBe(
      grouped ? t("sidebar.main_waiting_badge_title", { count: 1 }) : t("sidebar.main_chat"));
  });

  it.each([false, true])("routes decisions and linked approvals only to visible homes (tree enabled: %s)", async (treeMode) => {
    writeSidebarConversationTreeEnabled(treeMode);
    const conversations = [conv("main", "Persona"), conv("product", "Product"), conv("trip", "Trip"), conv("background", "Background")];
    const worker = { machine_id: "studio", session_id: "designer", title: "Design", status: "blocked", state: "needs_you" };
    const approval: Interaction = {
      ...worker, id: "approve", kind: "permission", owner_proposal: true, created_at: AT,
    };
    const decision = (id: string, supervisor: string): Todo => ({
      id, title: id, origin: "main", created_at: AT, updated_at: AT,
      supervision: { supervisor, state: "needs_user" },
      ask: { outcome: "decide", verdict: "Choose a date", asked_at: AT },
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
    });
    const todos: Todo[] = [
      decision("Launch date", "product"),
      { id: "Design", title: "Design", origin: "product", created_at: AT, updated_at: AT,
        agents: [{ ...worker, linked_at: AT }], view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0 } },
    ];
    const home = (id: string, ...ids: string[]) => ({
      id, name: id, counts: { working: 0, needs_you: ids.length, stuck: 0, review: 0 },
      tasks: ids.map((key) => ({ id: key, title: key, state: "needs_you", agents: key === "Design" ? [worker] : [] })),
    });
    const tree = {
      directions: [home("product", "Launch date", "Design"), home("hidden", "Unlisted"), home("background", "Review"),
        { ...home("main"), secretary: true }],
      conversations: [home("trip", "Booking")],
    };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: false, background_supervisor: "background", leaders: ["product", "hidden", "background"], conversations,
      });
      if (path === "/api/v1/assistant/directions/tree") return Response.json(tree);
      if (path === "/api/v1/todos") return Response.json({ todos });
      if (path === "/api/v1/sessions") return Response.json({ sessions: [worker] });
      if (path === "/api/v1/interactions") return Response.json({ interactions: [approval] });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }, { id: "studio", online: true }] });
      return Response.json({});
    }));
    await act(async () => { await refresh(); await refreshTodos(); });
    const props = { route: { name: "home" } as const, onSearch() {}, onNewAgent() {} };
    act(() => root.render(<><Sidebar {...props} /><SidebarRail {...props} /><AssistantActionBar conversation="main" /></>));
    await flush();
    const rail = () => host.querySelector('[data-sidebar-rail] a[href="/"]')?.getAttribute("aria-label");
    const badge = () => host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting");
    const trayCount = () => host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent;
    expect(trayCount()).toBe("2");
    expect(host.querySelector('a[href="/persona/product"]')?.textContent).toContain(t("sidebar.leader_needs_you", { count: 2 }));
    expect(host.querySelector("[data-direction-counts]")?.textContent).toContain(t("sidebar.leader_needs_you", { count: treeMode ? 3 : 2 }));
    expect(badge()).toBeUndefined();
    expect(rail()).toBe(t("sidebar.main_chat"));

    todos.push(decision("Unlisted", "hidden"), decision("Review", "background"), decision("Invitation", "main"), decision("Booking", "trip"));
    await act(() => refreshTodos());
    await flush();
    const count = treeMode ? 3 : 4;
    expect(badge()).toBe(String(count));
    expect(rail()).toBe(t("sidebar.main_waiting_badge_title", { count }));
    expect(trayCount()).toBe("6");
  });

  it.each([
    { approvalKind: "tool", ownerProposal: false },
    { approvalKind: "owner-only", ownerProposal: true },
  ])("shows a background supervisor $approvalKind approval once in Main and clears both counts after approval", async ({ ownerProposal }) => {
    await initI18n("zh-Hans");
    const supervisor: Session = { ...conv("bg-sup", "Claude Code"), origin: "task", state: "needs_you", status: "blocked", pending_interactions: 1 };
    const approval: Interaction = {
      id: "supervisor-approval", kind: "permission", tool_name: "ATS", machine_id: supervisor.machine_id,
      session_id: supervisor.session_id, created_at: AT, summary: "Approve the review command", owner_proposal: ownerProposal,
    };
    const resolvePath = `/api/v1/interactions/${approval.id}/resolve`;
    let pending = [approval];
    const fetchHub = vi.fn(async (url: string, init?: RequestInit) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: false, background_supervisor: supervisor.session_id,
        conversations: [conv("main", "Persona"), supervisor],
      });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", name: "Hub", online: true }] });
      if (path === "/api/v1/sessions") return Response.json({ sessions: [supervisor] });
      if (path === "/api/v1/todos") return Response.json({ todos: [] });
      if (path === "/api/v1/interactions") return Response.json({ interactions: pending });
      if (path === resolvePath && init?.method === "POST") {
        pending = [];
        return Response.json({ ok: true });
      }
      return Response.json({});
    });
    vi.stubGlobal("fetch", fetchHub);

    function MainActionBar() {
      const ownAsks = useStore((s) => s.interactions.map((ix) => asBackgroundSupervisorCard(ix, "main", "hub")));
      return <AssistantActionBar conversation="main" ownAsks={ownAsks} />;
    }
    await act(() => refresh());
    act(() => root.render(<>
      <Sidebar route={{ name: "persona", sid: "main" }} onSearch={() => {}} onNewAgent={() => {}} />
      <MainActionBar />
    </>));
    await flush();

    const badge = () => host.querySelector("[data-main-waiting]");
    const needs = host.querySelector<HTMLButtonElement>('[data-assistant-actionbar] [data-tray-entry="needs"]')!;
    const needsLabel = t("lib-state-labels.needs_you");
    expect(badge()?.textContent).toBe(t("sidebar.main_chat") + t("sidebar.leader_needs_you", { count: 1 }));
    expect(needs.textContent).toBe(`${needsLabel}1`);

    await act(async () => needs.click());
    await flush();
    const row = '[data-needs-row="agent:hub/bg-sup"]';
    const folded = host.querySelector<HTMLButtonElement>(`button${row}`)!;
    expect(folded.textContent).toContain("后台督办");
    expect(host.querySelector(`[data-own-ask="${approval.id}"]`)).toBeNull();
    await act(async () => folded.click());
    await flush();

    const title = host.querySelector<HTMLButtonElement>(`${row} [data-needs-title]`)!;
    expect(title.textContent).toBe("后台督办");
    // one way there, not two (#23351): an opened Agent row opens from its title, and has no Open link of its own at
    // its end the way a task row does
    expect(host.querySelectorAll(`${row} [data-needs-open-entry]`)).toHaveLength(0);
    history.replaceState(null, "", "/persona/main");
    act(() => title.click());
    expect(location.pathname).toBe("/persona/bg-sup");

    const card = host.querySelector<HTMLElement>(`${row} [data-card="${approval.id}"]`)!;
    expect(card.textContent).toContain("ATS");
    const cardButton = (label: string) => [...card.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === label)!;
    await act(async () => cardButton(t("chat-interactions.allow")).click());
    await act(async () => cardButton(t("approval-impact.confirm")).click());
    await flush();
    const answers = fetchHub.mock.calls.filter(([url, init]) => String(url) === resolvePath && init?.method === "POST");
    expect(answers.map(([, init]) => JSON.parse(String(init?.body)))).toEqual([{ allow: true }]);
    expect(host.querySelector(row)).toBeNull();
    expect(host.querySelector('[data-assistant-actionbar] [data-tray-entry="needs"]')).toBeNull();
    expect(badge()).toBeNull();
  }, 60_000); // the first test loads the sidebar's on-demand chunks cold (3–5 s here under load)

  it.each([
    { listed: true, badge: undefined },
    { listed: false, badge: "1" },
  ])("counts a direction's passed-up question once in the sidebar and lists it in Main's tray (direction listed: $listed)", async ({ listed, badge }) => {
    const lead: Session = { ...conv("garden", "Garden"), state: "needs_you", status: "blocked", pending_interactions: 1 };
    const question: Interaction = {
      id: "budget", kind: "question", machine_id: "hub", session_id: "garden", session_title: "Garden", created_at: AT,
      questions: [{ question: "Which budget?", options: [{ label: "Small" }] }], delegate: { reason: "Only you know." },
    };
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") return Response.json({
        machine_id: "hub", main: "main", sidebar_derived_nav: false, leaders: ["garden"], conversations: [conv("main", "Persona"), lead],
      });
      if (path === "/api/v1/assistant/directions/tree") return Response.json({
        directions: [{ id: "main", name: "", secretary: true, tasks: [] }, ...(listed ? [{ id: "garden", name: "Garden", tasks: [] }] : [])], conversations: [],
      });
      if (path === "/api/v1/interactions") return Response.json({ interactions: [question] });
      if (path === "/api/v1/machines") return Response.json({ machines: [{ id: "hub", online: true }] });
      if (path === "/api/v1/todos") return Response.json({ todos: [] });
      return Response.json({});
    }));
    function MainActionBar() {
      const ownAsks = useStore((s) => mainChatCards(s.assistant, s.interactions, "main", "hub"));
      return <AssistantActionBar conversation="main" ownAsks={ownAsks} />;
    }
    await act(async () => { await refresh(); await refreshTodos(); });
    act(() => root.render(<><Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} /><MainActionBar /></>));
    await flush();
    expect(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent).toBe("1");
    expect(host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting")).toBe(badge);
    if (listed) expect(host.querySelector('a[href="/persona/garden"]')?.textContent).toContain(stateCount("needs_you", 1));
    act(() => host.querySelector<HTMLButtonElement>('[data-assistant-actionbar] [data-tray-entry="needs"]')!.click());
    await flush();
    expect(host.querySelector('[data-own-ask="budget"]')?.textContent).toContain("Which budget?");
    // once the direction is muted its card is no longer Main's to count
    act(() => void saveMutes({ spaces: [], sessions: ["hub/garden"] }));
    await flush();
    expect(host.querySelector("[data-main-waiting]")).toBeNull();
    act(() => void saveMutes({ spaces: [], sessions: [] }));
    await flush();
    expect(host.querySelector("[data-main-waiting]")?.getAttribute("data-main-waiting")).toBe(badge);
  });

  it("sums only visible rows in the Persona chats header, excluding hidden directions, main plans, and folded recent rows", async () => {
    setRecentCount(5);
    const conversations: Session[] = [
      conv("main", "Persona", "2026-11-25T10:09:00Z"),
      conv("dir-alpha", "Alpha Direction", "2026-11-25T10:08:00Z"),
      conv("dir-beta", "Beta Direction", "2026-11-25T10:07:00Z"),
      conv("bg-sup", "Background Supervisor", "2026-11-25T10:06:00Z"),
      conv("recent-visible", "Visible Recent Chat", "2026-11-25T10:05:00Z"),
      conv("recent-2", "Recent Two", "2026-11-25T10:04:00Z"),
      conv("recent-3", "Recent Three", "2026-11-25T10:03:00Z"),
      conv("recent-4", "Recent Four", "2026-11-25T10:02:00Z"),
      conv("recent-5", "Recent Five", "2026-11-25T10:01:00Z"),
      conv("recent-truncated", "Truncated Recent Chat", "2026-11-25T10:00:00Z"),
    ];
    const plans: Record<string, TaskPlan> = {
      pMain: { id: "pMain", conversation: "main", state: "open", created_at: AT, tasks: [] },
      pVisibleRecent: { id: "pVisibleRecent", conversation: "recent-visible", state: "open", created_at: AT, tasks: [] },
      pTruncatedRecent: { id: "pTruncatedRecent", conversation: "recent-truncated", state: "open", created_at: AT, tasks: [] },
    };
    const tree = {
      directions: [
        { id: "dir-alpha", name: "Alpha", counts: { working: 1, needs_you: 2, stuck: 0, review: 0, planned: 0 }, running: true, tasks: [] },
        { id: "dir-beta", name: "Beta", counts: { working: 0, needs_you: 1, stuck: 0, review: 0, planned: 0 }, running: false, tasks: [] },
        // Present in tree.directions but omitted from assistant.conversations and not external -> hidden from visible list.
        { id: "dir-hidden", name: "Hidden", counts: { working: 0, needs_you: 5, stuck: 0, review: 0, planned: 0 }, running: true, tasks: [] },
        { id: "bg-sup", name: "Background", counts: { working: 0, needs_you: 3, stuck: 0, review: 0, planned: 0 }, running: false, tasks: [] },
        { id: "main", name: "", secretary: true, counts: { working: 0, needs_you: 4, stuck: 0, review: 0, planned: 0 }, running: true, tasks: [] },
      ],
    };
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") {
        return Promise.resolve(Response.json({
          machine_id: "hub",
          main: "main",
          sidebar_derived_nav: false,
          background_supervisor: "bg-sup",
          leaders: ["dir-alpha", "dir-beta", "dir-hidden", "bg-sup"],
          conversations,
        }));
      }
      if (path === "/api/v1/assistant/directions/tree") return Promise.resolve(Response.json(tree));
      if (path === "/api/v1/assistant/conversations/main/feed") return Promise.resolve(Response.json({ items: [], plans, task_cards: [] }));
      if (path === "/api/v1/machines") return Promise.resolve(Response.json({ machines: [{ id: "hub", name: "Hub", online: true }] }));
      if (path === "/api/v1/todos") return Promise.resolve(Response.json({ todos: [] }));
      if (path === "/api/v1/sessions") return Promise.resolve(Response.json({ sessions: [] }));
      if (path === "/api/v1/interactions") return Promise.resolve(Response.json({ interactions: [] }));
      return Promise.resolve(Response.json({}));
    }));

    await act(() => refresh());
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();

    // Visible rows under Persona chats: dir-alpha (2), dir-beta (1), recent-visible (1) => header must be 4, never 12+.
    const alphaRow = host.querySelector<HTMLAnchorElement>('a[href="/persona/dir-alpha"]')!;
    const betaRow = host.querySelector<HTMLAnchorElement>('a[href="/persona/dir-beta"]')!;
    const recentRow = host.querySelector<HTMLAnchorElement>('a[href="/persona/recent-visible"]')!;
    expect(alphaRow.textContent).toContain(t("sidebar.leader_needs_you", { count: 2 }));
    expect(betaRow.textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(recentRow.textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(host.querySelector('a[href="/persona/dir-hidden"]')).toBeNull();
    expect(host.querySelector('a[href="/persona/recent-truncated"]')).toBeNull();

    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 4 }));

    // Folding Recent removes recent-visible from visible rows -> header matches visible directions sum (2 + 1 = 3).
    const recentToggle = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent?.includes(t("sidebar.recent_chats")))!;
    act(() => recentToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 3 }));

    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    // 4 anonymous tree tasks + 3 open plans outside visible homes (pMain, folded pVisibleRecent, truncated pTruncatedRecent) => main badge count 7.
    const railMain = [...host.querySelectorAll("[data-sidebar-rail] a")]
      .find((link) => link.getAttribute("aria-label") === t("sidebar.main_waiting_badge_title", { count: 7 }));
    expect(railMain).toBeDefined();
    // one mark on the 28 px icon (#51485): the waiting dot while something waits, no working arc beside it
    expect(railMain?.querySelector("[data-rail-waiting]")).not.toBeNull();
    expect(railMain?.querySelector('[data-state="working"][data-shape="arc"]')).toBeNull();

    act(() => { writeSidebarConversationTreeEnabled(false); });
    expect(railMain?.querySelector('[data-state="working"][data-shape="arc"]')).toBeNull();
    expect(railMain?.getAttribute("aria-label")).toBe(t("sidebar.main_waiting_badge_title", { count: 3 }));
    expect(railMain?.getAttribute("aria-label")).not.toBe(t("sidebar.main_waiting_badge_title", { count: 7 }));
  });

  it("keeps Overview, Main Chat, To-dos, visible directions, and section header aligned at 1 when 4 internal read-only permission cards are supervisor-held", async () => {
    restoreLocalEnabledNavPages(["home", "todos"]);
    setPageShown("home", true);
    setPageShown("todos", true);
    onTestFinished(() => {
      resetLocalEnabledNavPages();
      resetSidebarPrefs();
    });
    const conversations: Session[] = [
      conv("main", "Persona", "2026-11-25T10:09:00Z"),
      conv("dir-alpha", "Alpha Direction", "2026-11-25T10:08:00Z"),
      conv("dir-beta", "Beta Direction", "2026-11-25T10:07:00Z"),
    ];
    const sessions: Session[] = [
      // Four agents waiting only on supervisor-held read-only permission cards (including one folded child).
      { machine_id: "m1", session_id: "s-held-1", title: "Alpha reader 1", cwd: "/work/a", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
      { machine_id: "m1", session_id: "s-held-2", title: "Alpha parent", cwd: "/work/a", status: "working", state: "working", children: { total: 1, needs_you: 1 }, updated_at: AT },
      { machine_id: "m1", session_id: "s-held-2-sub", folded_under: "s-held-2", title: "Alpha child", cwd: "/work/a", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
      { machine_id: "m1", session_id: "s-held-3", title: "Beta reader 1", cwd: "/work/b", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
      { machine_id: "m1", session_id: "s-held-4", title: "Beta reader 2", cwd: "/work/b", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
      // One genuinely escalated agent card for the owner.
      { machine_id: "m1", session_id: "s-owner-esc", title: "Alpha deploy gate", cwd: "/work/a", status: "blocked", state: "needs_you", pending_interactions: 1, updated_at: AT },
    ];
    const interactions: Interaction[] = [
      { id: "ix-ro-1", machine_id: "m1", session_id: "s-held-1", kind: "permission", tool_name: "Read", delegating: true, created_at: AT },
      { id: "ix-ro-2", machine_id: "m1", session_id: "s-held-2-sub", folded_under: "s-held-2", kind: "permission", tool_name: "Read", delegating: true, created_at: AT },
      { id: "ix-ro-3", machine_id: "m1", session_id: "s-held-3", kind: "permission", tool_name: "Read", delegating: true, created_at: AT },
      { id: "ix-ro-4", machine_id: "m1", session_id: "s-held-4", kind: "permission", tool_name: "Read", delegating: true, created_at: AT },
      { id: "ix-owner-1", machine_id: "m1", session_id: "s-owner-esc", kind: "permission", tool_name: "Bash", delegating: false, delegate: { reason: "Needs owner approval to publish release" }, created_at: AT },
    ];
    const todos: Todo[] = [
      {
        id: "t-held-1", title: "Alpha read check 1", origin: "main", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "m1", session_id: "s-held-1", linked_at: AT }],
        supervision: { supervisor: "dir-alpha", state: "", reviews: [] },
        view: { phase: "working", section: "working", reason: "persona_working", rank: 0 },
      },
      {
        id: "t-held-2", title: "Alpha read check 2", origin: "main", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "m1", session_id: "s-held-2", linked_at: AT }],
        supervision: { supervisor: "dir-alpha", state: "", reviews: [] },
        view: { phase: "working", section: "working", reason: "persona_working", rank: 0 },
      },
      {
        id: "t-held-3", title: "Beta read check 1", origin: "main", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "m1", session_id: "s-held-3", linked_at: AT }],
        supervision: { supervisor: "dir-beta", state: "", reviews: [] },
        view: { phase: "working", section: "working", reason: "persona_working", rank: 0 },
      },
      {
        id: "t-held-4", title: "Beta read check 2", origin: "main", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "m1", session_id: "s-held-4", linked_at: AT }],
        supervision: { supervisor: "dir-beta", state: "", reviews: [] },
        view: { phase: "working", section: "working", reason: "persona_working", rank: 0 },
      },
      {
        id: "t-owner-1", title: "Alpha release approval", origin: "main", created_at: AT, updated_at: AT,
        agents: [{ machine_id: "m1", session_id: "s-owner-esc", linked_at: AT }],
        supervision: { supervisor: "dir-alpha", state: "", reviews: [] },
        view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0, asks: [{ id: "run:m1/s-owner-esc", kind: "tool", home: "run", risk: "open", lockscreen: "open_only", interaction: "ix-owner-1" as OwnerAsk["interaction"] }] },
      },
    ];
    const tree = {
      directions: [
        { id: "dir-alpha", name: "Alpha", counts: { working: 2, needs_you: 1, stuck: 0, review: 0, planned: 0 }, running: true, tasks: [] },
        { id: "dir-beta", name: "Beta", counts: { working: 2, needs_you: 0, stuck: 0, review: 0, planned: 0 }, running: true, tasks: [] },
        { id: "main", name: "", secretary: true, counts: { working: 0, needs_you: 0, stuck: 0, review: 0, planned: 0 }, running: false, tasks: [] },
      ],
    };

    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") {
        return Promise.resolve(Response.json({
          machine_id: "hub",
          main: "main",
          sidebar_derived_nav: false,
          leaders: ["dir-alpha", "dir-beta"],
          conversations,
        }));
      }
      if (path === "/api/v1/assistant/directions/tree") return Promise.resolve(Response.json(tree));
      if (path === "/api/v1/assistant/conversations/main/feed") return Promise.resolve(Response.json({ items: [], plans: {}, task_cards: [] }));
      if (path === "/api/v1/machines") return Promise.resolve(Response.json({ machines: [{ id: "hub", name: "Hub", online: true }, { id: "m1", name: "Worker", online: true }] }));
      if (path === "/api/v1/todos") return Promise.resolve(Response.json({ todos }));
      if (path === "/api/v1/sessions") return Promise.resolve(Response.json({ sessions }));
      if (path === "/api/v1/interactions") return Promise.resolve(Response.json({ interactions }));
      return Promise.resolve(Response.json({}));
    }));

    await act(async () => {
      await refresh();
      await refreshTodos();
    });
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();

    // 1. Overview badge: 1 (excludes the 4 supervisor-held read-only cards)
    const overviewRow = host.querySelector<HTMLAnchorElement>('a[href="/overview"]')!;
    expect(overviewRow.textContent).toContain("1");

    // 2. Main Chat sidebar row (useMainWaiting) and bottom chip projection: 1
    const mainWaitingBadge = host.querySelector<HTMLElement>("[data-main-waiting]")!;
    expect(mainWaitingBadge?.getAttribute("data-main-waiting")).toBe("1");
    // the main chat row: its label, then the count
    expect(mainWaitingBadge?.textContent).toBe(t("sidebar.main_chat") + t("sidebar.leader_needs_you", { count: 1 }));
    const entries = assistantEntries({ conversation: "main", main: "main", todos, sessions, interactions, plans: {}, feed: [], now: Date.parse(AT) });
    expect(directWaitingCount(directUserWaiting(entries.needsYou), [])).toBe(1);

    // 3. To-dos sidebar badge: 1
    const todosRow = host.querySelector<HTMLAnchorElement>('a[href="/todos"]')!;
    expect(todosRow.textContent).toContain("1");

    // 4. Visible directions & Persona chats header: dir-alpha=1, dir-beta=0, header=1
    const alphaRow = host.querySelector<HTMLAnchorElement>('a[href="/persona/dir-alpha"]')!;
    const betaRow = host.querySelector<HTMLAnchorElement>('a[href="/persona/dir-beta"]')!;
    expect(alphaRow.textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(betaRow.textContent).not.toContain("need you");
    const headerTally = host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")!;
    expect(headerTally.textContent).toBe(t("sidebar.leader_needs_you", { count: 1 }));
  });
});
