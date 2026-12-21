// @vitest-environment jsdom
// What a dispatch draws in the conversation (#3700, #5096: cindy's hand-off card): a card for each Agent it handed work
// to, which opens that Agent's own page, never a side panel and never the whole In progress tray.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

import { currentLanguage, initI18n, t } from "../../i18n";
import { when } from "../../lib/format";
import { getFeedState, loadEarlierFeed, loadFeed, type DisplayLine, type FeedItem, type PlanTask, type TaskPlan } from "../../lib/feed";
import { handoffFrom } from "../../lib/handoff";
import { setAgentOpenMode } from "../../lib/agent-open";
import { BUILTIN_MANAGER, noteConversation, resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { closePanel, getPanel } from "../../lib/panel";
import { stateCount, waitName } from "../../lib/state-labels";
import { runtimeIdentity, SESSIONS_LOOKUP_FEATURE } from "../../lib/runtime-list";
import { applyCompleteSessions, getState, patchAssistant, refreshAssistant, refreshTodos, reset } from "../../lib/store";
import { TODO_STATUS_INFO, type Todo, type TodoAgent } from "../../lib/todos";
import type { Session } from "../../lib/types";
import {
  groupAssistantLines,
  HandoffCard,
  HandoffFeedRun,
  HandoffGroupStateContext,
  lastActive,
  sessionIn,
  shortSessionId,
} from "./Handoff";
import { handoffAgents, handoffLiveBucket, TASK_LINE_SLACK_MS, taskHandoffs } from "./HandoffGroup";
import { todoID } from "../../lib/ids-wire";
import { AssistantActionBar, FeedLineView } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const at = "2026-11-10T08:00:00Z";
const conversation = "dispatch-demo";
const agent: Session = { machine_id: "example-computer", session_id: "0f3c2a91-5d7e-4b8a-9c11-2e4f6a8b7ed0", title: "Example Agent", cwd: "/example", state: "working", status: "working", updated_at: at } as Session;
const linked = (id: string, title: string, sessions: Session[], extra: Partial<Todo> = {}): Todo => ({
  id, title, origin: conversation, created_at: at, updated_at: at,
  agents: sessions.map((s) => ({ machine_id: s.machine_id, session_id: s.session_id, title: s.title, linked_at: at })), ...extra,
});
let served: Todo[];
let host: HTMLDivElement;
let root: Root;
const settle = () => act(async () => {
  await vi.dynamicImportSettled();
  await new Promise((r) => setTimeout(r, 0));
});
const opened = () => location.pathname + location.search;
const tray = () => host.querySelector<HTMLButtonElement>('[data-tray-entry="running"]')!;
const cards = () => [...host.querySelectorAll<HTMLElement>("[data-handoff-card]")];

beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    // one to-do's own read, as the hub answers it: the row, or 404 once it is deleted. W2-S5b tries /tasks first
    // ({ task } envelope), then the strict N-1 fallback /todos ({ todo } envelope).
    const taskRow = /\/api\/v1\/tasks\/([^/?]+)(?:\?|$)/.exec(String(url))?.[1];
    const row = taskRow ?? /\/api\/v1\/todos\/([^/?]+)(?:\?|$)/.exec(String(url))?.[1];
    if (row) {
      const todo = served.find((x) => x.id === decodeURIComponent(row));
      if (todo) return Response.json(taskRow ? { task: todo } : { todo });
      // A handler-level business 404 (task_not_found) is never route absence; the harness mirrors the hub.
      return Response.json({ error: "not found", code: taskRow ? "task_not_found" : "todo_not_found" }, { status: 404 });
    }
    return new Response(JSON.stringify(String(url).includes("/todos") ? { todos: served, todo_write_seq: 10 } : String(url).includes("/items") ? { items: [], to_seq: 0 } : {}), { headers: { "Content-Type": "application/json" } });
  }));
  history.replaceState(null, "", "/persona");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setAgentOpenMode("panel");
  closePanel();
  reset();
  history.replaceState(null, "", "/");
  for (const id of Object.keys(getFeedState().plans)) delete getFeedState().plans[id];
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

async function show(item: FeedItem, todos: Todo[], sessions: Session[]) {
  served = todos;
  await act(async () => {
    applyCompleteSessions(sessions);
    await refreshTodos();
  });
  await act(async () => root.render(<StrictMode><AssistantActionBar conversation={conversation} /><div data-chat-scroll><FeedLineView item={item} simplified /></div></StrictMode>));
  await settle();
}

describe("hand-off cards", () => {
  it("shows matched roles and Agents before sessions arrive and keeps only the Agent labels when Labs is off", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: string) => Response.json(new URL(input, "http://localhost").pathname.endsWith("/model-roles")
      ? { revision: 1, roles: { dev: { display_name: "Developer", launcher: "claude" }, review: { display_name: "Reviewer", launcher: "codex" } } }
      : { manager: BUILTIN_MANAGER, conversations: [], collaboration_roles: true })));
    await act(async () => { await refreshAssistant(); });
    const plan: TaskPlan = {
      id: "role-dispatch", conversation, state: "started",
      tasks: [
        { title: "Implement the settings", prompt: "", machine: agent.machine_id, cwd: agent.cwd,
          resolved: { preset: "dev", preset_display_name: "Development", agent: "claude", legacy_launcher: "gateway" } },
        { title: "Check the release", prompt: "", machine: agent.machine_id, cwd: agent.cwd,
          resolved: { preset: "review", runtime: "codex" } },
        { title: "Check the inventory", prompt: "", machine: agent.machine_id, cwd: agent.cwd, tier: "requested",
          resolved: { requested_preset: "requested", agent: "codex" } },
      ],
    };
    const standalone: FeedItem = {
      id: "standalone", conversation, at, kind: "task", ref: "standalone-todo",
      body: { preset: "writing", agent: "claude" },
    };
    await act(async () => root.render(<HandoffFeedRun items={[
      { id: "role-plan", conversation, at, kind: "plan", ref: plan.id, body: { plan } },
      standalone,
    ]} />));
    await settle();
    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    await settle();
    const bindings = () => cards().map((card) => card.querySelector("[data-handoff-binding]")?.textContent);
    expect(bindings()).toEqual(["@Development · Claude Code", "@Reviewer · Codex", "Codex", "@writing · Claude Code"]);
    await act(async () => patchAssistant({ collaboration_roles: false }));
    expect(bindings()).toEqual(["Claude Code", "Codex", "Codex", "Claude Code"]);
  });

  it("keeps the resolved Agent until a runtime session reports its actual Agent", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ manager: BUILTIN_MANAGER, conversations: [], collaboration_roles: true })));
    const summary: Session = { ...agent, source_kind: "runtime" };
    await act(async () => {
      await refreshAssistant();
      applyCompleteSessions([summary]);
      root.render(<HandoffCard handoff={{
        key: "review-delivery", title: "Review the changes", wake: "started",
        mid: agent.machine_id, sid: agent.session_id, preset: "review", agentKind: "codex",
      }} />);
    });
    const binding = () => host.querySelector("[data-handoff-binding]")?.textContent;
    expect(binding()).toBe("@review · Codex");

    await act(async () => applyCompleteSessions([{ ...summary, agent: "claude" }]));
    expect(binding()).toBe("@review · Claude Code");
    await act(async () => patchAssistant({ collaboration_roles: false }));
    expect(binding()).toBe("Claude Code");
  });

  it("renders reference-only feed plans in the timeline, handoff group and pending tray, with an embedded fallback", async () => {
    const conversation = "plan-ref-cards";
    const pendingAt = "2026-11-10T08:01:00Z";
    const watermark = "2026-11-10T08:03:00Z";
    const openPlan = (id: string, title: string): TaskPlan => ({
      id, conversation, state: "open", tasks: [{ title, prompt: "", machine: agent.machine_id, cwd: agent.cwd }],
    });
    const line = (plan: TaskPlan, at: string): FeedItem => ({ id: `feed-${plan.id}`, conversation, at, kind: "plan", ref: plan.id });
    const open = openPlan("open-ref", "Review the draft");
    const fallback = openPlan("embedded-ref", "Check the archived draft");
    const started: TaskPlan = {
      ...openPlan("started-ref", "Run the build"),
      state: "started",
      tasks: ["build-a", "build-b", "build-c"].map((id) => ({
        title: id, prompt: "", machine: agent.machine_id, cwd: agent.cwd, todo_id: id,
      })),
    };
    const recent = line(open, pendingAt);
    const older = line(started, at);
    const embedded = { ...line(fallback, "2026-11-10T08:02:00Z"), body: { plan: fallback } };
    const queries: string[] = [];
    setRoster({ default: BUILTIN_MANAGER, managers: [{ id: BUILTIN_MANAGER, name: "Assistant", online: true, feed_tail: true }] });
    noteConversation(conversation, BUILTIN_MANAGER);
    vi.stubGlobal("fetch", vi.fn(async (input: string) => {
      const url = new URL(input, "http://localhost");
      if (!url.pathname.endsWith("/feed")) return Response.json({});
      queries.push(url.search);
      if (url.searchParams.has("tail")) return Response.json({ items: [recent, embedded], plans: { [open.id]: open },
        pending_plan_ids: [open.id], watermark, older_cursor: "earlier" });
      return Response.json({ items: [older], plans: { [started.id]: started }, older_cursor: "" });
    }));

    try {
      await loadFeed(conversation);
      await loadEarlierFeed(conversation, Date.parse(older.at));
      expect(queries).toEqual(["?tail=200&plans=ref", "?older_cursor=earlier&plans=ref"]);
      const items = getFeedState().feeds[conversation];
      await act(async () => root.render(<>
        <AssistantActionBar conversation={conversation} />
        <section data-plan-timeline>{items.slice(1).map((item) => <FeedLineView item={item} simplified key={item.id} />)}</section>
        <HandoffFeedRun items={items.slice(0, 1)} />
      </>));
      await settle();

      const timeline = host.querySelector("[data-plan-timeline]");
      expect(timeline?.textContent).toContain("Review the draft");
      expect(timeline?.textContent).toContain("Check the archived draft");
      expect(timeline?.querySelectorAll("[data-plan-actions]")).toHaveLength(2);
      // two or more hand-offs share one collapsible card, collapsed by default (#30149)
      const groupToggle = host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!;
      expect(host.querySelector("[data-handoff-group-head]")).toBe(groupToggle);
      expect(groupToggle.getAttribute("aria-expanded")).toBe("false");
      expect(cards()).toHaveLength(0);
      act(() => groupToggle.click());
      expect(cards().map((card) => card.dataset.handoffCard)).toEqual(["started-ref/0", "started-ref/1", "started-ref/2"]);

      const needs = host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')!;
      expect(needs.textContent).toBe(`${t("lib-state-labels.needs_you")}1`);
      await act(async () => needs.click());
      await settle();
      expect(host.querySelector('[data-needs-row="plan:open-ref"]')?.textContent).toContain("Review the draft");
      expect(host.querySelector('[data-needs-row="plan:embedded-ref"]')).toBeNull();
    } finally {
      act(() => {
        resetManagerChoice();
        resetRoster();
      });
    }
  });

  it("says a carried-over task is gone only once its own read answers 404", async () => {
    served = [];
    await act(async () => {
      applyCompleteSessions([]);
      await refreshTodos();
    });
    const carried: FeedItem = {
      id: "carried-missing", conversation, at, kind: "task", ref: "missing-carried",
      body: { reason: "handover", wake: "active" },
    };
    await act(async () => root.render(<HandoffFeedRun items={[carried]} />));
    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    await settle();
    await settle();
    const list = host.querySelector<HTMLElement>("[data-handoff-group-list]")!;
    expect(list.textContent).toContain(t("assistant-tasks.handoff_gone"));
  });

  it.each([
    ["en", "Carried over 4 tasks from last main chat", "Waiting", "Needs you"],
    ["zh-Hans", "已承接旧主对话的 4 个任务", "等待中", "需要你"],
    ["ja", "前のメインチャットから4件を引き継ぎました", "待機中", "要対応"],
  ] as const)("folds carried tasks into one row in %s and shows their actual states", async (lang, summary, parked, pending) => {
    const previous = currentLanguage();
    await initI18n(lang);
    try {
      const idle = { ...agent, session_id: "idle-worker", state: "idle", status: "idle" } as Session;
      served = [
        linked("unstarted", "Unstarted task", []),
        linked("parked", "Parked task", [], { supervision: { supervisor: conversation, state: "parked" } }),
        linked("pending", "Owner decision", [], { supervision: { supervisor: conversation, state: "needs_user" } }),
        linked("idle", "Idle task", [idle, agent]),
        linked("fresh", "New task", []),
      ];
      await act(async () => {
        applyCompleteSessions([idle]);
        await refreshTodos();
      });
      const item = (ref: string): FeedItem => ({ id: `feed-${ref}`, at, kind: "task", ref, conversation });
      const carried = served.slice(0, 4).map(({ id }) => ({ ...item(id), body: { reason: "handover", wake: "active" } }));
      const single: DisplayLine = { kind: "feed", id: "single-handover", item: carried[0]! };
      expect(groupAssistantLines([single])).toEqual([{ kind: "handoff_run", id: single.id, items: [single.item] }]);
      await act(async () => root.render(<HandoffFeedRun items={[...carried, item("fresh")]} />));
      await settle();

      const toggle = host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!;
      expect(toggle.textContent).toContain(summary);
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(host.querySelector("[data-handoff-group-summary], [data-handoff-surfaced]")).toBeNull();
      expect(cards().map((card) => card.dataset.handoffCard)).toEqual(["todo:fresh"]);
      expect(cards()[0]?.textContent).toContain(t("assistant-tasks.starting_agent"));

      act(() => toggle.click());
      const list = host.querySelector<HTMLElement>("[data-handoff-group-list]")!;
      const status = (id: string) => list.querySelector(`[data-handoff-card="todo:${id}"] [data-handoff-state]`);
      expect(list.id).toBe(toggle.getAttribute("aria-controls"));
      expect(list.querySelectorAll("[data-handoff-card]")).toHaveLength(4);
      expect(status("unstarted")?.getAttribute("data-handoff-state")).toBe("not_started");
      expect(status("parked")?.textContent).toBe(parked);
      expect(status("pending")?.textContent).toBe(pending);
      expect(status("idle")?.getAttribute("data-handoff-state")).toBe("follow_up");
      expect(list.textContent).not.toContain(t("assistant-tasks.starting_agent"));
      act(() => toggle.click());
      expect(host.querySelector("[data-handoff-group-list]")).toBeNull();

      await act(async () => root.render(<HandoffFeedRun items={[single.item]} />));
      const lone = host.querySelector("[data-handoff-cards='1'] [data-handoff-group-toggle]");
      expect(lone?.textContent).toContain(t("assistant-tasks.carried_over_tasks", { count: 1 }));
      expect(lone?.getAttribute("aria-expanded")).toBe("false");
    } finally {
      await initI18n(previous);
    }
  });

  it.each([
    ["pending_placement", "Example computer: directory missing"],
    ["machine_reconnect", "Waiting for the computer to come online. The task will start automatically."],
  ])("shows a %s wait in its hand-off card until the Agent starts", async (key, reason) => {
    const plan: TaskPlan = { id: "queued-plan", conversation, state: "started", created_at: at, tasks: [{
      title: "Queued task", prompt: "Check the files", machine: "", cwd: "/example", todo_id: "queued-task",
      queue: { key, reason },
    }] };
    const item: FeedItem = { id: "queued-plan-event", conversation, at, kind: "plan", ref: plan.id };
    getFeedState().plans[plan.id] = plan;
    await show(item, [linked("queued-task", "Queued task", [])], []);
    expect(cards()).toHaveLength(1);
    expect(cards()[0]?.textContent).toContain(reason);
    expect(cards()[0]?.textContent).not.toContain(t("assistant-tasks.starting_agent"));

    const { queue: _queue, ...placed } = plan.tasks[0]!;
    getFeedState().plans[plan.id] = { ...plan, tasks: [{ ...placed, machine: agent.machine_id }] };
    await show(item, [linked("queued-task", "Queued task", [agent])], [agent]);
    expect(cards()).toHaveLength(1);
    // the Agent is up: the row is its Agent's (P6 N1: the task's title leads, the Agent's own in the tooltip)
    expect(cards()[0]?.getAttribute("title")).toContain("Example Agent");
    expect(cards()[0]?.querySelector('[data-handoff-state="working"]')).not.toBeNull();
    expect(cards()[0]?.textContent).not.toContain(reason);
  });

  it("one dispatched task: its Agent's row, its task's title, one state word, opening the Agent in the side panel, or its page with the way back set to Full page, not the In progress tray", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task" }, [linked("example-task", "Example task", [agent])], [agent]);
    const [card] = cards();
    expect(cards()).toHaveLength(1);
    expect(card!.tagName).toBe("BUTTON");
    // P6 N1: the task's own words lead; the Agent's session title is in the tooltip
    expect(card!.textContent).toContain("Example task");
    expect(card!.textContent).not.toContain("Example Agent");
    // P6 N2: a new Agent has no chip, as the state column already says what it does
    expect(card!.querySelector("[data-handoff-wake]")).toBeNull();
    expect(card!.querySelector('[data-handoff-state="working"]')?.textContent).toBe(t("lib-state-labels.working"));
    // the id is only in the tooltip, cindy's short form
    expect(card!.textContent).not.toContain("0f3c2a91");
    expect(card!.getAttribute("title")).toBe("Example Agent · 0f3c2a91…7ed0");
    // the default (#5424): beside the chat, which stays where it is
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: agent.session_id });
    expect(opened()).toBe("/persona");
    act(() => closePanel());
    // set to Full page (#5096): the Agent's page, which says where it came from
    setAgentOpenMode("page");
    act(() => card!.click());
    expect(opened()).toBe(`/s/example-computer/${agent.session_id}`);
    expect(handoffFrom()).toEqual({ path: "/persona" });
    expect(getPanel()).toBeNull();
    expect(tray().getAttribute("aria-expanded")).toBe("false");
  });

  it("a task made of an Agent that was running already says Already active", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task", body: { wake: "active" } }, [linked("example-task", "Example task", [agent])], [agent]);
    expect(cards()[0]!.querySelector('[data-handoff-wake="active"]')?.textContent).toBe(t("assistant-tasks.handoff_wake_active"));
  });

  it("a closed Agent the hand-off resumed has no chip: only Already active and Continuation say where it came from (P6 N2)", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task", body: { wake: "resumed" } }, [linked("example-task", "Example task", [agent])], [agent]);
    expect(cards()[0]!.querySelector("[data-handoff-wake]")).toBeNull();
    expect(cards()[0]!.querySelector('[data-handoff-state="working"]')).not.toBeNull();
  });

  // Anchored at its line's time (#11854): the first Agents linked from then on. Before #11854 this held because the
  // card kept the to-do's earliest Agents whatever line it was under; now it holds because the line is the earlier one.
  it("draws the Agents the hand-off went to, not one a later message started (that one has its own card)", async () => {
    const next: Session = { ...agent, session_id: "next-agent", title: "Next Agent" };
    const todo = linked("example-task", "Example task", [agent, next]);
    todo.agents![1]!.linked_at = "2026-11-10T09:00:00Z";
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task", body: { wake: "active" } }, [todo], [agent, next]);
    expect(cards().map((c) => c.getAttribute("data-handoff-card"))).toEqual([`example-computer/${agent.session_id}`]);
  });

  it("before its Agent is up the card is the task's: starting, and it opens the to-do", async () => {
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task" }, [linked("example-task", "Example task", [])], []);
    const [card] = cards();
    expect(card!.textContent).toContain("Example task");
    expect(card!.textContent).toContain(t("assistant-tasks.starting_agent"));
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "example-task" });
    act(() => closePanel());
    setAgentOpenMode("page");
    act(() => card!.click());
    expect(opened()).toBe("/todos?id=example-task");
  });

  it("a task that did not start says why; one removed since says so and opens nothing", async () => {
    const plan: TaskPlan = { id: "plan-two", conversation, state: "started", created_at: at, tasks: [
      { title: "Broken task", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "broken-task" },
      { title: "Removed task", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "removed-task", todo_write_seq: 10 },
    ] };
    getFeedState().plans[plan.id] = plan;
    await show({ id: "plan-event", conversation, at, kind: "plan", ref: plan.id }, [linked("broken-task", "Broken task", [], { start_error: "launcher missing", done_at: at })], []);
    // folded, the caught-up list without the row already counts it as ended, not starting
    expect(host.querySelector("[data-handoff-group-summary]")?.textContent).not.toContain(t("assistant-tasks.multi_handoff_starting", { count: 1 }));
    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    // the row's own read answers 404: only that says the task is gone
    await settle();
    const [broken, removed] = cards();
    act(() => broken!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "broken-task" });
    // a raw error that names no known cause says to open the task, where it is (#8237)
    expect(broken!.textContent).toContain(t("assistant-tasks.start_failed_details"));
    expect(broken!.textContent).not.toContain("launcher missing");
    expect(removed!.tagName).toBe("DIV");
    expect(removed!.textContent).toContain("Removed task");
    expect(removed!.textContent).toContain(t("assistant-tasks.handoff_gone"));
  });

  it("shows a failed continuation without making its previous to-do the destination", async () => {
    const plan: TaskPlan = { id: "plan-failed", conversation, state: "started", created_at: at, tasks: [
      { title: "Carry on the task", prompt: "a", cwd: "/example", machine: "example-computer", continues: "previous-task", error: "continues: cannot stop agent example-computer/session on to-do previous-task: exit status 1" },
    ] };
    getFeedState().plans[plan.id] = plan;
    await show({ id: "plan-event", conversation, at, kind: "plan", ref: plan.id }, [linked("previous-task", "Previous task", [agent])], [agent]);
    const [card] = cards();
    expect(card!.tagName).toBe("DIV");
    expect(card!.querySelector('[data-handoff-wake="continuation"]')).not.toBeNull();
    expect(card!.querySelector("[data-handoff-failure]")?.textContent).toBe(t("assistant-tasks.start_failed_short"));
    act(() => card!.click());
    expect(getPanel()).toBeNull();
  });

  it("wraps the recovery instructions and filenames on an interactive failed launch", async () => {
    const failure = 'The previous workspace has uncommitted changes. Commit or stash them, then retry (task_retry). Changed files include "timeout.ts".';
    await show({ id: "task-event", conversation, at, kind: "task", ref: "example-task" }, [linked("example-task", "Example task", [], { start_error: failure, done_at: at })], []);
    const [card] = cards();
    const reason = card!.querySelector("[data-handoff-failure]");
    expect(card!.tagName).toBe("BUTTON");
    expect(reason?.textContent).toContain(failure);
    expect(reason?.classList.contains("break-words")).toBe(true);
    expect(reason?.classList.contains("truncate")).toBe(false);
  });

  describe("a to-do continued by later plans (#11854)", () => {
    // three plans on one to-do: the first made it, the next two continued it; each continuation released the Agent
    // before and cleared the older plan's todo_id, as the hub does (tasks_start.go)
    const hour = (h: number, m = 0) => `2026-11-10T${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}:00Z`;
    const session = (id: string, title: string, state: "working" | "idle"): Session => ({ ...agent, session_id: id, title, state, status: state } as Session);
    const first = session("first-agent", "First Agent", "idle");
    const second = session("second-agent", "Second Agent", "idle");
    const third = session("third-agent", "Third Agent", "working");
    const row = (s: Session, linkedAt: string, releasedAt?: string): TodoAgent => ({ machine_id: s.machine_id, session_id: s.session_id, title: s.title, linked_at: linkedAt, released_at: releasedAt });
    const todoWith = (agents: TodoAgent[]): Todo => ({ id: "continued-task", title: "Continued task", origin: conversation, plan_id: "plan-a", created_at: hour(8), updated_at: hour(12), agents });
    const plan = (id: string, at: string, task: Partial<TaskPlan["tasks"][number]>): FeedItem => {
      getFeedState().plans[id] = { id, conversation, state: "started", created_at: at, tasks: [{ title: "Continued task", prompt: "p", cwd: "/example", machine: "example-computer", ...task }] };
      return { id: `${id}-event`, conversation, at, kind: "plan", ref: id };
    };
    const plans = () => ({
      a: plan("plan-a", hour(8), {}),
      b: plan("plan-b", hour(9), { continues: "continued-task" }),
      c: plan("plan-c", hour(12), { continues: "continued-task", todo_id: "continued-task" }),
    });
    const ids = () => cards().map((c) => c.getAttribute("data-handoff-card"));

    it("the newest plan's card is the running Agent it started, and opens it, not the first stopped one", async () => {
      const { c } = plans();
      const todo = todoWith([row(third, hour(12, 1)), row(second, hour(9, 1), hour(12)), row(first, hour(8, 1), hour(9))]);
      await show(c, [todo], [first, second, third]);
      expect(ids()).toEqual([`example-computer/third-agent`]);
      const [card] = cards();
      // which Agent: in the tooltip, the task's title on the row (P6 N1)
      expect(card!.getAttribute("title")).toContain("Third Agent");
      expect(card!.querySelector('[data-handoff-wake="continuation"]')).not.toBeNull();
      expect(card!.querySelector('[data-handoff-state="working"]')).not.toBeNull();
      act(() => card!.click());
      expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: "third-agent" });
    });

    it("cards under the earlier plans keep the Agents those plans started, the first one included (its todo_id was cleared)", async () => {
      const { a, b } = plans();
      const todo = todoWith([row(third, hour(12, 1)), row(second, hour(9, 1), hour(12)), row(first, hour(8, 1), hour(9))]);
      await show(b, [todo], [first, second, third]);
      expect(ids()).toEqual([`example-computer/second-agent`]);
      act(() => root.render(<StrictMode><div data-chat-scroll><FeedLineView item={a} simplified /></div></StrictMode>));
      await settle();
      expect(ids()).toEqual([`example-computer/first-agent`]);
      // a plan's newly started Agent has no chip (P6 N2): the state column says what it does
      expect(cards()[0]!.querySelector("[data-handoff-wake]")).toBeNull();
    });

    it("before the newest plan's Agent is linked its card says starting, never an older Agent", async () => {
      const { c } = plans();
      await show(c, [todoWith([row(second, hour(9, 1), hour(12)), row(first, hour(8, 1), hour(9))])], [first, second]);
      expect(ids()).toEqual(["todo:continued-task"]);
      expect(cards()[0]!.textContent).toContain(t("assistant-tasks.starting_agent"));
      expect(cards()[0]!.textContent).not.toContain("Second Agent");
    });

    it("with every Agent stopped, the newest plan's card is the Agent it started, the latest", async () => {
      const { c } = plans();
      const todo = todoWith([row(third, hour(12, 1), hour(13)), row(second, hour(9, 1), hour(12)), row(first, hour(8, 1), hour(9))]);
      await show(c, [todo], [first, second, { ...third, state: "idle", status: "idle" } as Session]);
      expect(ids()).toEqual([`example-computer/third-agent`]);
    });

    it("several Agents the newest plan started together each get a card; the released older ones none", async () => {
      const { c } = plans();
      const fourth = session("fourth-agent", "Fourth Agent", "working");
      const todo = todoWith([row(fourth, hour(12, 2)), row(third, hour(12, 1)), row(second, hour(9, 1), hour(12)), row(first, hour(8, 1), hour(9))]);
      await show(c, [todo], [first, second, third, fourth]);
      act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
      // in the hub's order (formatTodo: the newest linked first)
      expect(ids()).toEqual([`example-computer/fourth-agent`, `example-computer/third-agent`]);
    });

    // continued in quick succession: the previous Agent was linked 10 seconds before the newest plan's line, within a
    // task line's look-behind (TASK_LINE_SLACK_MS); a plan line takes none, so it is never the plan's own
    describe("when the previous Agent was linked just before the newest plan's line", () => {
      const justBefore = (releasedAt?: string) => row(second, "2026-11-10T11:59:50Z", releasedAt);

      it("its card says starting until the plan's Agent is linked, not the previous one", async () => {
        const { c } = plans();
        await show(c, [todoWith([justBefore("2026-11-10T12:00:20Z"), row(first, hour(8, 1), hour(9))])], [first, second]);
        expect(ids()).toEqual(["todo:continued-task"]);
        expect(cards()[0]!.textContent).toContain(t("assistant-tasks.starting_agent"));
      });

      it("then it is only the plan's Agent, linked soon after", async () => {
        const { c } = plans();
        await show(c, [todoWith([row(third, hour(12, 1)), justBefore("2026-11-10T12:00:20Z"), row(first, hour(8, 1), hour(9))])], [first, second, third]);
        expect(ids()).toEqual([`example-computer/third-agent`]);
      });

      it("or linked more than two minutes later", async () => {
        const { c } = plans();
        await show(c, [todoWith([row(third, hour(12, 5)), justBefore("2026-11-10T12:00:20Z"), row(first, hour(8, 1), hour(9))])], [first, second, third]);
        expect(ids()).toEqual([`example-computer/third-agent`]);
      });
    });
  });

  it("a message that started a new Agent for its task has that Agent's card under it", async () => {
    const next: Session = { ...agent, session_id: "next-agent", title: "Next Agent" };
    await show({ id: "routed-event", conversation, at, kind: "routed", ref: "example-task", body: { text: "Go on", new_agent: "next-agent", new_agent_machine: "example-computer" } },
      [linked("example-task", "Example task", [agent, next])], [agent, next]);
    const [card] = cards();
    expect(cards()).toHaveLength(1);
    expect(card!.getAttribute("title")).toContain("Next Agent");
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: "next-agent" });
    act(() => closePanel());
    setAgentOpenMode("page");
    act(() => card!.click());
    expect(opened()).toBe("/s/example-computer/next-agent");
  });
});

describe("the card's words", () => {
  it("shortens an id as cindy does", () => {
    expect(shortSessionId("0f3c2a91-5d7e-4b8a-9c11-2e4f6a8b7ed0")).toBe("0f3c2a91…7ed0");
    expect(shortSessionId("short-id")).toBe("short-id");
  });

  it("says when the Agent was last active", () => {
    // Local noon keeps the five-minute-old timestamp on the same calendar day in every time zone.
    const now = new Date(2026, 10, 10, 12, 0, 0).getTime();
    expect(lastActive({ activity_at: new Date(now - 10_000).toISOString() }, now)).toBe(t("assistant-tasks.handoff_active_now"));
    expect(lastActive({ updated_at: new Date(now - 5 * 60_000).toISOString() }, now)).toMatch(/5/);
    expect(lastActive({}, now)).toBeUndefined();
  });

  it("writes that time by the one time rule: within today how long ago, before today the date", () => {
    // 2026-11-10 10:00 local, so the hours below stay inside the same calendar day whatever the test machine's zone
    const now = new Date(2026, 10, 10, 10, 0, 0).getTime();
    const hoursAgo = new Date(now - 3 * 3600_000).toISOString();
    const beforeToday = new Date(2026, 10, 4, 21, 30, 0).toISOString();
    expect(lastActive({ updated_at: hoursAgo }, now)).toBe(t("assistant-tasks.handoff_last_active", { when: when(hoursAgo, now) }));
    expect(lastActive({ updated_at: hoursAgo }, now)).toContain(t("lib-format.hours_ago", { count: 3 }));
    // the date, never "6 days ago" or a weekday
    expect(lastActive({ updated_at: beforeToday }, now)).toContain(when(beforeToday, now));
    expect(lastActive({ updated_at: beforeToday }, now)).not.toMatch(/ago|前|日前/);
    // the phone's narrow card writes the same words, not a short style of its own
    expect(lastActive({ updated_at: beforeToday }, now, true)).toBe(when(beforeToday, now));
  });
});

describe("which Agents a card stands for (#11854)", () => {
  const row = (id: string, linkedAt: string, extra: Partial<TodoAgent> = {}): TodoAgent => ({ machine_id: "example-computer", session_id: id, linked_at: linkedAt, ...extra });
  const names = (agents: TodoAgent[]) => agents.map((a) => a.session_id);

  it("without an anchor: the newest batch still linked, not the first", () => {
    const agents = [row("old", "2026-11-10T08:00:00Z", { released_at: "2026-11-10T09:00:00Z" }), row("new", "2026-11-10T12:00:00Z"), row("new-too", "2026-11-10T12:01:00Z")];
    expect(names(handoffAgents(agents))).toEqual(["new", "new-too"]);
  });

  it("without an anchor and with every Agent released: the one released last", () => {
    const agents = [row("first", "2026-11-10T08:00:00Z", { released_at: "2026-11-10T09:00:00Z" }), row("last", "2026-11-10T09:00:00Z", { released_at: "2026-11-10T12:00:00Z" })];
    expect(names(handoffAgents(agents))).toEqual(["last"]);
  });

  it("anchored: the first Agents linked since, skipping ones that failed to start; none yet unless it may fall back", () => {
    const agents = [row("old", "2026-11-10T08:00:00Z", { released_at: "2026-11-10T09:00:00Z" }), row("failed", "2026-11-10T09:00:30Z", { start_error: "x" }), row("retry", "2026-11-10T09:05:00Z")];
    expect(names(handoffAgents(agents, "2026-11-10T09:00:00Z"))).toEqual(["retry"]);
    expect(names(handoffAgents(agents.slice(0, 1), "2026-11-10T09:00:00Z", false))).toEqual([]);
    expect(names(handoffAgents(agents.slice(0, 1), "2026-11-10T09:00:00Z"))).toEqual(["old"]);
  });

  it("looks behind its anchor only as far as asked: a task line's 30 seconds, a plan line's none", () => {
    const agents = [row("previous", "2026-11-10T11:59:50Z"), row("planned", "2026-11-10T12:03:00Z")];
    expect(names(handoffAgents(agents, "2026-11-10T12:00:00Z", false, TASK_LINE_SLACK_MS))).toEqual(["previous"]);
    expect(names(handoffAgents(agents, "2026-11-10T12:00:00Z", false))).toEqual(["planned"]);
    expect(names(handoffAgents(agents.slice(0, 1), "2026-11-10T12:00:00Z", false))).toEqual([]);
  });
});

describe("collapsible multi-task hand-off groups (#17766)", () => {
  const mkSession = (id: string, title: string, state: Session["state"], extra: Partial<Session> = {}): Session => ({
    ...agent,
    session_id: id,
    title,
    state,
    status: state === "needs_you" ? "blocked" : state === "working" ? "working" : "idle",
    ...extra,
  } as Session);

  const toggleBtn = () => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]");
  const summaryEl = () => host.querySelector<HTMLElement>("[data-handoff-group-summary]");
  const head = () => host.querySelector<HTMLElement>("[data-handoff-group-head]");
  const listEl = () => host.querySelector<HTMLElement>("[data-handoff-group-list]");

  it("collapses 2 hand-offs by default into a compact toggleable summary card (#30149)", async () => {
    const s1 = mkSession("s1", "Agent One", "working");
    const s2 = mkSession("s2", "Agent Two", "working");
    const plan: TaskPlan = {
      id: "plan-two-direct",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Task One", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "t1" },
        { title: "Task Two", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "t2" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    await show(
      { id: "plan-two-ev", conversation, at, kind: "plan", ref: plan.id },
      [linked("t1", "Task One", [s1]), linked("t2", "Task Two", [s2])],
      [s1, s2],
    );
    const group = host.querySelector("[data-handoff-group]")!;
    expect(group.getAttribute("data-handoff-cards")).toBe("2");
    expect(group.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(head()).toBe(toggleBtn());
    expect(toggleBtn()!.tagName).toBe("BUTTON");
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("false");
    expect(toggleBtn()!.hasAttribute("aria-controls")).toBe(false);
    expect(head()!.textContent).toContain(t("assistant-tasks.multi_handoff_title", { count: 2 }));
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 2));
    expect(listEl()).toBeNull();
    expect(cards()).toHaveLength(0);

    act(() => toggleBtn()!.click());
    expect(group.getAttribute("data-handoff-group")).toBe("expanded");
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("true");
    expect(toggleBtn()!.getAttribute("aria-controls")).toBe(listEl()!.id);
    expect(cards()).toHaveLength(2);

    act(() => toggleBtn()!.click());
    expect(group.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("false");
    expect(listEl()).toBeNull();
    expect(cards()).toHaveLength(0);
  });

  it("collapses 5 rows by default under a toggleable head with live counts and expands all on click", async () => {
    const s1 = mkSession("s1", "Agent 1", "working");
    const s2 = mkSession("s2", "Agent 2", "working");
    const s3 = mkSession("s3", "Agent 3", "working");
    const plan: TaskPlan = {
      id: "plan-five",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Task 1", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "t1" },
        { title: "Task 2", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "t2" },
        { title: "Task 3", prompt: "c", cwd: "/example", machine: "example-computer", todo_id: "t3" },
        { title: "Task 4", prompt: "d", cwd: "/example", machine: "example-computer", todo_id: "t4" },
        { title: "Task 5", prompt: "e", cwd: "/example", machine: "example-computer", todo_id: "t5" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    await show(
      { id: "plan-five-ev", conversation, at, kind: "plan", ref: plan.id },
      [
        linked("t1", "Task 1", [s1]),
        linked("t2", "Task 2", [s2]),
        linked("t3", "Task 3", [s3]),
        linked("t4", "Task 4", []),
        linked("t5", "Task 5", []),
      ],
      [s1, s2, s3],
    );

    const group = host.querySelector("[data-handoff-cards]")!;
    expect(group.getAttribute("data-handoff-cards")).toBe("5");
    expect(group.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("false");
    expect(toggleBtn()!.textContent).toContain(t("assistant-tasks.multi_handoff_expand"));
    expect(head()!.textContent).toContain(t("assistant-tasks.multi_handoff_title", { count: 5 }));
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="starting"]')?.textContent).toBe(t("assistant-tasks.multi_handoff_starting", { count: 2 }));
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 3));
    expect(cards()).toHaveLength(0);

    // Expanding shows every row in plan order and preserves card click behavior
    act(() => toggleBtn()!.click());
    expect(group.getAttribute("data-handoff-group")).toBe("expanded");
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("true");
    expect(toggleBtn()!.textContent).toContain(t("chat-interactions.collapse"));
    expect(toggleBtn()!.getAttribute("aria-controls")).toBe(listEl()!.id);
    expect(cards().map((c) => c.getAttribute("data-handoff-card"))).toEqual([
      "example-computer/s1",
      "example-computer/s2",
      "example-computer/s3",
      "todo:t4",
      "todo:t5",
    ]);
    act(() => cards()[1]!.click());
    expect(getPanel()).toEqual({ kind: "agent", mid: "example-computer", sid: "s2" });

    // Collapsing again hides all rows
    act(() => toggleBtn()!.click());
    expect(group.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(cards()).toHaveLength(0);
  });

  it("expands all 7 rows in one click with no secondary Show all fold, and collapses back cleanly", async () => {
    const tasks = Array.from({ length: 7 }, (_, i) => ({ title: `Task ${i + 1}`, prompt: "a", cwd: "/example", machine: "example-computer", todo_id: `t${i + 1}` }));
    const plan: TaskPlan = { id: "plan-seven", conversation, state: "started", created_at: at, tasks };
    getFeedState().plans[plan.id] = plan;
    await show({ id: "plan-seven-ev", conversation, at, kind: "plan", ref: plan.id }, tasks.map((task) => linked(task.todo_id!, task.title, [])), []);
    const group = host.querySelector("[data-handoff-cards]")!;
    expect(group.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(cards()).toHaveLength(0);
    expect(host.querySelector("[data-testid=handoff-group-more]")).toBeNull();
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("false");

    act(() => toggleBtn()!.click());
    expect(group.getAttribute("data-handoff-group")).toBe("expanded");
    expect(cards()).toHaveLength(7);
    expect(host.querySelector("[data-testid=handoff-group-more]")).toBeNull();
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("true");

    act(() => toggleBtn()!.click());
    expect(group.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(cards()).toHaveLength(0);
  });

  it("highlights urgent attention counts while collapsed and shows every row in plan order when expanded", async () => {
    const sWorking1 = mkSession("w1", "Working 1", "working");
    const sWorking2 = mkSession("w2", "Working 2", "working");
    const sNeeds = mkSession("n1", "Waiting Agent", "needs_you");
    const sCut = mkSession("c1", "Cut Agent", "idle", { turn_error: "upstream 502" });
    const plan: TaskPlan = {
      id: "plan-urgent",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Working 1", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "t1" },
        { title: "Needs you task", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "t2" },
        { title: "Cut task", prompt: "c", cwd: "/example", machine: "example-computer", todo_id: "t3" },
        { title: "Failed task", prompt: "d", cwd: "/example", machine: "example-computer", todo_id: "t4" },
        { title: "Working 2", prompt: "e", cwd: "/example", machine: "example-computer", todo_id: "t5" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    await show(
      { id: "plan-urgent-ev", conversation, at, kind: "plan", ref: plan.id },
      [
        linked("t1", "Working 1", [sWorking1]),
        linked("t2", "Needs you task", [sNeeds]),
        linked("t3", "Cut task", [sCut]),
        linked("t4", "Failed task", [], { start_error: "machine offline", done_at: at }),
        linked("t5", "Working 2", [sWorking2]),
      ],
      [sWorking1, sWorking2, sNeeds, sCut],
    );

    // Collapsed: no rows or surfaced split-cards, while summary keeps semantic highlights for all urgent states
    expect(host.querySelector("[data-handoff-group]")?.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(host.querySelector("[data-handoff-surfaced]")).toBeNull();
    expect(cards()).toHaveLength(0);
    const failedSeg = summaryEl()!.querySelector('[data-handoff-summary-state="failed"]')!;
    const cutSeg = summaryEl()!.querySelector('[data-handoff-summary-state="interrupted"]')!;
    const needsSeg = summaryEl()!.querySelector('[data-handoff-summary-state="needs_you"]')!;
    expect(failedSeg.className).toContain("text-red");
    expect(failedSeg.className).toContain("font-medium");
    expect(cutSeg.className).toContain("text-red");
    expect(cutSeg.className).toContain("font-medium");
    expect(needsSeg.className).toContain("text-status-needs-ink");
    expect(needsSeg.className).toContain("font-medium");

    // Expanded: every row in the plan's order, none duplicated
    act(() => toggleBtn()!.click());
    expect(cards().map((c) => c.getAttribute("data-handoff-card"))).toEqual([
      "example-computer/w1",
      "example-computer/n1",
      "example-computer/c1",
      "todo:t4",
      "example-computer/w2",
    ]);
  });

  it("keeps manual expand state stable across live status transitions (starting -> working -> done)", async () => {
    const plan: TaskPlan = {
      id: "plan-live",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Task 1", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "t1" },
        { title: "Task 2", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "t2" },
        { title: "Task 3", prompt: "c", cwd: "/example", machine: "example-computer", todo_id: "t3" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    await show(
      { id: "plan-live-ev", conversation, at, kind: "plan", ref: plan.id },
      [linked("t1", "Task 1", []), linked("t2", "Task 2", []), linked("t3", "Task 3", [])],
      [],
    );
    expect(summaryEl()!.textContent).toContain(t("assistant-tasks.multi_handoff_starting", { count: 3 }));
    expect(cards()).toHaveLength(0);

    // User expands while tasks are starting
    act(() => toggleBtn()!.click());
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("true");
    expect(cards()).toHaveLength(3);

    // Agents start and move to working -> stays expanded
    const s1 = mkSession("s1", "Agent 1", "working");
    const s2 = mkSession("s2", "Agent 2", "working");
    const s3 = mkSession("s3", "Agent 3", "unread");
    served = [linked("t1", "Task 1", [s1]), linked("t2", "Task 2", [s2]), linked("t3", "Task 3", [s3])];
    await act(async () => {
      applyCompleteSessions([s1, s2, s3]);
      await refreshTodos();
    });
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("true");
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 2));
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="done"]')?.textContent).toBe(stateCount("done", 1));
    expect(cards()).toHaveLength(3);

    // All finish -> still expanded
    const d1 = mkSession("s1", "Agent 1", "idle");
    const d2 = mkSession("s2", "Agent 2", "idle");
    const d3 = mkSession("s3", "Agent 3", "idle");
    await act(async () => {
      applyCompleteSessions([d1, d2, d3]);
    });
    expect(toggleBtn()!.getAttribute("aria-expanded")).toBe("true");
    expect(cards()).toHaveLength(3);
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="done"]')?.textContent).toBe(stateCount("done", 3));
  });

  it("groups consecutive standalone task feed items into collapsed summaries, splits on notices, and persists toggle state via HandoffGroupStateContext", async () => {
    const s1 = mkSession("s1", "Agent 1", "working");
    const s2 = mkSession("s2", "Agent 2", "working");
    const s3 = mkSession("s3", "Agent 3", "needs_you");
    const f1: FeedItem = { id: "f1", conversation, at, kind: "task", ref: "t1" };
    const f2: FeedItem = { id: "f2", conversation, at, kind: "task", ref: "t2" };
    const f3: FeedItem = { id: "f3", conversation, at, kind: "task", ref: "t3" };
    const notice: FeedItem = { id: "n1", conversation, at, kind: "notice", body: { text: "Between runs" } };
    const f4: FeedItem = { id: "f4", conversation, at, kind: "task", ref: "t4" };
    const f5: FeedItem = { id: "f5", conversation, at, kind: "task", ref: "t5" };

    const lines: DisplayLine[] = [
      { kind: "feed", id: "feed-f1", item: f1 },
      { kind: "feed", id: "feed-f2", item: f2 },
      { kind: "feed", id: "feed-f3", item: f3 },
      { kind: "feed", id: "feed-n1", item: notice },
      { kind: "feed", id: "feed-f4", item: f4 },
      { kind: "feed", id: "feed-f5", item: f5 },
    ];
    const grouped = groupAssistantLines(lines);
    expect(grouped.map((g) => g.kind)).toEqual(["handoff_run", "feed", "handoff_run"]);

    served = [
      linked("t1", "Task 1", [s1]),
      linked("t2", "Task 2", [s2]),
      linked("t3", "Task 3", [s3]),
      linked("t4", "Task 4", []),
      linked("t5", "Task 5", []),
    ];
    await act(async () => {
      applyCompleteSessions([s1, s2, s3]);
      await refreshTodos();
    });

    const stateMap = new Map<string, boolean>();
    const renderOther = (it: FeedItem) => <FeedLineView item={it} simplified />;
    const renderGroups = () => (
      <StrictMode>
        <HandoffGroupStateContext.Provider value={stateMap}>
          {grouped.map((g) =>
            g.kind === "handoff_run"
              ? <HandoffFeedRun key={g.id} items={g.items} renderOther={renderOther} />
              : <FeedLineView key={g.id} item={(g as Extract<DisplayLine, { kind: "feed" }>).item} simplified />,
          )}
        </HandoffGroupStateContext.Provider>
      </StrictMode>
    );
    act(() => root.render(renderGroups()));
    await settle();

    // Both runs start collapsed
    const groups = () => [...host.querySelectorAll<HTMLElement>("[data-handoff-cards]")];
    expect(groups()).toHaveLength(2);
    expect(groups()[0]!.getAttribute("data-handoff-cards")).toBe("3");
    expect(groups()[0]!.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(groups()[0]!.querySelectorAll("[data-handoff-card]")).toHaveLength(0);
    expect(groups()[1]!.getAttribute("data-handoff-cards")).toBe("2");
    expect(groups()[1]!.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(groups()[1]!.querySelectorAll("[data-handoff-card]")).toHaveLength(0);
    expect(stateMap.size).toBe(0);

    // Expanding the first run records its choice in HandoffGroupStateContext without affecting the second
    act(() => groups()[0]!.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    expect(groups()[0]!.getAttribute("data-handoff-group")).toBe("expanded");
    expect(groups()[0]!.querySelectorAll("[data-handoff-card]")).toHaveLength(3);
    expect(groups()[1]!.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(stateMap.get("f1")).toBe(true);

    // Remounting with the same HandoffGroupStateContext preserves the user's expanded choice
    act(() => root.render(<div />));
    act(() => root.render(renderGroups()));
    await settle();
    expect(groups()[0]!.getAttribute("data-handoff-group")).toBe("expanded");
    expect(groups()[0]!.querySelectorAll("[data-handoff-card]")).toHaveLength(3);
    expect(groups()[1]!.getAttribute("data-handoff-group")).toBe("collapsed");
    expect(groups()[1]!.querySelectorAll("[data-handoff-card]")).toHaveLength(0);
  });

  it("splits around an open plan inside a consecutive plan/task run", async () => {
    const openPlan: TaskPlan = {
      id: "plan-open",
      conversation,
      state: "open",
      created_at: at,
      tasks: [{ title: "Needs approval", prompt: "a", cwd: "/example", machine: "example-computer" }],
    };
    getFeedState().plans[openPlan.id] = openPlan;
    served = [linked("t1", "Standalone Task", [agent])];
    await act(async () => {
      applyCompleteSessions([agent]);
      await refreshTodos();
    });
    const runItems: FeedItem[] = [
      { id: "open-ev", conversation, at, kind: "plan", ref: openPlan.id },
      { id: "task-ev", conversation, at, kind: "task", ref: "t1" },
    ];
    act(() => {
      root.render(
        <StrictMode>
          <HandoffFeedRun items={runItems} renderOther={(it) => <FeedLineView item={it} simplified />} />
        </StrictMode>,
      );
    });
    await settle();
    expect(host.querySelector("[data-plan-actions]")).not.toBeNull();
    expect(cards()).toHaveLength(1);
    expect(cards()[0]!.getAttribute("data-handoff-card")).toBe(`example-computer/${agent.session_id}`);
  });

  it("reads off-page running sessions from store.taskRows in both HandoffCard and HandoffGroup, and falls back to todo timestamps when updated_at is absent", async () => {
    const offPageWithTime: Session = { ...agent, session_id: "task-row-1", title: "Off-page Agent 1", state: "working", status: "working", updated_at: at } as Session;
    const offPageNoTime: Session = { machine_id: "example-computer", session_id: "task-row-2", title: "Off-page Agent 2", cwd: "/example", state: "working", status: "working" } as Session;
    const offPageThird: Session = { ...agent, session_id: "task-row-3", title: "Off-page Agent 3", state: "working", status: "working", updated_at: at } as Session;
    const byId = new Map([offPageWithTime, offPageNoTime, offPageThird].map((s) => [s.session_id, s]));

    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const u = String(url);
      if (u.includes("/todos")) {
        return new Response(JSON.stringify({ todos: served }), { headers: { "Content-Type": "application/json" } });
      }
      if (u.includes("/sessions?")) {
        const sid = new URL(u, "https://example.test").searchParams.get("session_id") ?? "";
        const found = byId.get(sid);
        return new Response(JSON.stringify({ sessions: found ? [found] : [] }), { headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({}), { headers: { "Content-Type": "application/json" } });
    }));

    const plan: TaskPlan = {
      id: "plan-taskrows",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Task 1", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "tr1" },
        { title: "Task 2", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "tr2" },
        { title: "Task 3", prompt: "c", cwd: "/example", machine: "example-computer", todo_id: "tr3" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    served = [
      linked("tr1", "Task 1", [offPageWithTime]),
      linked("tr2", "Task 2", [offPageNoTime], { updated_at: at }),
      linked("tr3", "Task 3", [offPageThird]),
    ];

    // Keep sessions and sessionSummaries empty; lookUpTaskAgents populates store.taskRows only.
    Object.assign(getState(), { features: [SESSIONS_LOOKUP_FEATURE] });
    await act(async () => {
      await refreshTodos();
    });
    await vi.waitFor(() => {
      expect(getState().taskRows[runtimeIdentity(offPageWithTime)]).toBeDefined();
      expect(getState().taskRows[runtimeIdentity(offPageNoTime)]).toBeDefined();
      expect(getState().taskRows[runtimeIdentity(offPageThird)]).toBeDefined();
    });
    expect(getState().sessions["example-computer"]).toBeUndefined();
    expect(getState().sessionSummaries).toEqual([]);
    expect(sessionIn(getState(), "example-computer", "task-row-1")?.session_id).toBe("task-row-1");

    act(() => root.render(
      <StrictMode>
        <AssistantActionBar conversation={conversation} />
        <div data-chat-scroll>
          <FeedLineView item={{ id: "plan-taskrows-ev", conversation, at, kind: "plan", ref: plan.id }} simplified />
        </div>
      </StrictMode>,
    ));
    await settle();

    // The group's head aggregates all 3 taskRows sessions as working (not starting) while collapsed.
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 3));
    expect(summaryEl()!.querySelector('[data-handoff-summary-state="starting"]')).toBeNull();

    // Expanding shows each row in working state, and the session without updated_at uses todo.updated_at instead of "no activity yet".
    act(() => toggleBtn()!.click());
    expect(cards()).toHaveLength(3);
    for (const card of cards()) {
      expect(card.querySelector('[data-handoff-state="working"]')?.textContent).toContain(t("lib-state-labels.working"));
      expect(card.textContent).not.toContain(t("assistant-tasks.handoff_not_active"));
    }
  });

  it("renders Done status and completion timestamp on HandoffCard when todo.done_at is set and the session is no longer in store", async () => {
    const doneAt = "2026-11-10T08:30:00Z";
    const finishedAgent: Session = { ...agent, session_id: "archived-worker", title: "Finished Worker", state: "idle", status: "idle" } as Session;
    const doneTodo = linked("done-task", "Done task", [finishedAgent], {
      done_at: doneAt,
      updated_at: "2026-11-10T08:20:00Z",
      agents: [{
        machine_id: finishedAgent.machine_id,
        session_id: finishedAgent.session_id,
        title: finishedAgent.title,
        linked_at: at,
        released_at: "2026-11-10T08:25:00Z",
      }],
    });

    // Pass no sessions to store -> sessionIn returns undefined, mirroring evicted completed task sessions.
    await show({ id: "done-task-ev", conversation, at, kind: "task", ref: "done-task" }, [doneTodo], []);
    const [card] = cards();
    expect(card).toBeDefined();
    expect(card!.querySelector('[data-handoff-state="done"]')?.textContent).toContain(TODO_STATUS_INFO.done.label);
    expect(card!.textContent).not.toContain(t("assistant-tasks.handoff_not_active"));
  });

  // The list keeps every open to-do but only the newest-made closed ones (TODO_LIST_CLOSED_LIMIT). A task made long ago
  // and closed a minute ago is past that window: its card took the caught-up list's silence for a deletion, kept
  // Already active beside "This task no longer exists", and re-read the list without end.
  describe("a task the caught-up list leaves out", () => {
    const listReads = () => vi.mocked(fetch).mock.calls.filter(([url]) => /\/api\/v1\/todos(\?|$)/.test(String(url))).length;
    const rowReads = (id: string) => vi.mocked(fetch).mock.calls.filter(([url]) => String(url).includes(`/api/v1/tasks/${id}`) || String(url).includes(`/api/v1/todos/${id}`)).length;
    const hubWith = (rows: Todo[], seq = 10) => vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const taskRow = /\/api\/v1\/tasks\/([^/?]+)(?:\?|$)/.exec(String(url))?.[1];
      const row = taskRow ?? /\/api\/v1\/todos\/([^/?]+)(?:\?|$)/.exec(String(url))?.[1];
      if (row) {
        const todo = rows.find((x) => x.id === decodeURIComponent(row));
        if (todo) return Response.json(taskRow ? { task: todo } : { todo });
        return Response.json({ error: "not found", code: taskRow ? "task_not_found" : "todo_not_found" }, { status: 404 });
      }
      // the bounded list: none of these rows, caught up to the cards' writes. A read loop stalls at 40 reads, so it fails
      // the read count below instead of hanging the run.
      if (String(url).includes("/todos") && listReads() > 40) return new Promise<Response>(() => {});
      if (String(url).includes("/todos")) return Response.json(seq ? { todos: [], todo_write_seq: seq } : { todos: [] }, seq ? { headers: { "X-Persona-Todo-Write-Seq": String(seq) } } : undefined);
      return Response.json(String(url).includes("/items") ? { items: [], to_seq: 0 } : {});
    }));
    const settled = async () => {
      for (let i = 0; i < 4; i++) await settle();
    };

    it("closed: reads its own row and shows its title, how it closed and no Already active, and opens", async () => {
      const accepted = linked("accepted-task", "Accepted long after it was made", [agent], {
        created_at: "2026-10-01T08:00:00Z", done_at: "2026-11-10T08:30:00Z", done_by: "review",
        agents: [{ machine_id: agent.machine_id, session_id: agent.session_id, title: agent.title, linked_at: "2026-10-01T08:00:00Z", released_at: "2026-11-10T08:30:00Z" }],
      });
      hubWith([accepted]);
      await show({ id: "accepted-ev", conversation, at, kind: "task", ref: "accepted-task", todo_write_seq: 10, body: { wake: "active" } }, [], [agent]);
      await settled();
      const [card] = cards();
      expect(card!.tagName).toBe("BUTTON");
      expect(card!.textContent).toContain("Accepted long after it was made");
      // closed wins over what its Agent does now, in the task list's words
      expect(card!.querySelector('[data-handoff-state="done"]')?.textContent).toBe(t("lib-todos.review_done"));
      expect(card!.textContent).not.toContain(t("assistant-tasks.handoff_gone"));
      expect(card!.querySelector("[data-handoff-wake]")).toBeNull();
      expect(rowReads("accepted-task")).toBe(1);
      // the row stays through the next list read, which again leaves it out
      await act(async () => { await refreshTodos(); });
      await settled();
      expect(cards()[0]!.textContent).toContain("Accepted long after it was made");
    });

    it("deleted: says so only after its own read answers 404, without Already active, and stops reading", async () => {
      hubWith([]);
      await show({ id: "deleted-ev", conversation, at, kind: "task", ref: "deleted-task", todo_write_seq: 10, body: { wake: "active" } }, [], []);
      await settled();
      const [card] = cards();
      expect(card!.tagName).toBe("DIV");
      expect(card!.textContent).toContain(t("assistant-tasks.handoff_gone"));
      expect(card!.querySelector("[data-handoff-wake]")).toBeNull();
      expect(rowReads("deleted-task")).toBe(1);
      // a list refresh (a push) must not set the card asking again and again
      await act(async () => { await refreshTodos(); });
      await settled();
      const reads = listReads();
      await settled();
      await settled();
      expect(listReads()).toBe(reads);
      expect(cards()[0]!.textContent).toContain(t("assistant-tasks.handoff_gone"));
    });

    it("on a hub without write sequences, the grace re-read does not set the card reading the list without end", async () => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      try {
        hubWith([], 0);
        await show({ id: "legacy-ev", conversation, at, kind: "task", ref: "legacy-deleted", body: { wake: "active" } }, [], []);
        await settled();
        await act(async () => { await vi.advanceTimersByTimeAsync(2500); }); // the legacy second read
        await settled();
        const reads = listReads();
        await settled();
        await settled();
        expect(listReads()).toBe(reads);
        expect(reads).toBeLessThan(6);
        expect(cards()[0]!.textContent).toContain(t("assistant-tasks.handoff_gone"));
      } finally {
        vi.useRealTimers();
      }
    });

    it("while its own read is out, it claims nothing", async () => {
      let answer: (r: Response) => void = () => {};
      hubWith([]);
      const base = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation(async (url) => /\/api\/v1\/(?:tasks|todos)\/pending-task/.test(String(url)) ? new Promise<Response>((r) => { answer = r; }) : base(url));
      await show({ id: "pending-ev", conversation, at, kind: "task", ref: "pending-task", todo_write_seq: 10, body: { wake: "active" } }, [], []);
      await settled();
      const [card] = cards();
      expect(card!.textContent).not.toContain(t("assistant-tasks.handoff_gone"));
      expect(card!.textContent).not.toContain(t("assistant-tasks.starting_agent"));
      expect(card!.querySelector("[data-handoff-wake]")).toBeNull();
      await act(async () => answer(Response.json({ error: "not found", code: "todo_not_found" }, { status: 404 })));
      await settled();
      expect(cards()[0]!.textContent).toContain(t("assistant-tasks.handoff_gone"));
    });
  });
});

it("shows the hub's selected account and recovery time on the dispatched task card", async () => {
  const note = "Using Backup account instead. Primary account is expected to recover in about 2 hr.";
  const plan: TaskPlan = {
    id: "quota-plan", conversation, state: "started", created_at: at, tasks: [{
      title: "Quota task", prompt: "Check the files", machine: agent.machine_id, cwd: "/example", todo_id: "quota-task",
      dispatch: { reason: "unavailable", launcher: "backup", quota_note: note },
    }],
  };
  getFeedState().plans[plan.id] = plan;
  await show({ id: "quota-plan-event", conversation, at, kind: "plan", ref: plan.id },
    [linked("quota-task", "Quota task", [agent])], [agent]);
  expect(cards()).toHaveLength(1);
  expect(cards()[0]!.textContent).toContain(note);
});

describe("covered and superseded hand-offs (#21809)", () => {
  const mkSession = (id: string, title: string, state: Session["state"]): Session => ({
    ...agent,
    session_id: id,
    title,
    state,
    status: state === "working" ? "working" : "idle",
  } as Session);
  const summaryEl = () => host.querySelector<HTMLElement>("[data-handoff-group-summary]");
  const head = () => host.querySelector<HTMLElement>("[data-handoff-group-head]");

  it("renders superseded failed starts and skipped/covered plan items calmly without red failure counts or stuck starting", async () => {
    const sWork = mkSession("s-work", "Active Worker", "working");
    const sCover = mkSession("s-cover", "Cover Worker", "working");
    const plan: TaskPlan = {
      id: "plan-mixed-covered",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Run lint pass", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "t-work" },
        {
          title: "Duplicate check",
          prompt: "b",
          cwd: "/example",
          machine: "example-computer",
          skipped: true,
          covered_by: { todo_id: todoID("t-existing"), todo_title: "Existing check", todo_url: "/todos/t-existing" },
        },
        { title: "Retry #412 fix", prompt: "c", cwd: "/example", machine: "example-computer", todo_id: "t-superseded", error: "machine offline" },
        { title: "Real failed sibling", prompt: "d", cwd: "/example", machine: "example-computer", todo_id: "t-real-fail", error: "launcher missing" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    const todos: Todo[] = [
      linked("t-work", "Run lint pass", [sWork], { plan_id: plan.id }),
      linked("t-existing", "Existing check", [sCover]),
      linked("t-active-412", "Fix #412 root cause", [sCover]),
      linked("t-superseded", "Retry #412 fix", [], {
        plan_id: plan.id,
        start_error: "machine offline",
        done_at: at,
        view: {
          phase: "done",
          section: "done",
          reason: "superseded",
          rank: 8,
          line: { key: "superseded", args: { todo_id: "t-active-412", todo_title: "Fix #412 root cause" } },
        },
      }),
      linked("t-real-fail", "Real failed sibling", [], { plan_id: plan.id, start_error: "launcher missing", done_at: at }),
    ];

    await show({ id: "plan-mixed-ev", conversation, at, kind: "plan", ref: plan.id }, todos, [sWork, sCover]);

    // 3 dispatched tasks (1 pre-skipped does not inflate dispatched header count), 4 total rows in group.
    expect(head()?.textContent).toContain(t("assistant-tasks.multi_handoff_title", { count: 3 }));
    // Only the 1 real uncovered failure counts as red failed; covered items count calmly in muted covered; zero starting.
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="failed"]')?.textContent).toBe(t("assistant-tasks.multi_handoff_failed", { count: 1 }));
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 1));
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="covered"]')?.textContent).toBe(t("assistant-tasks.multi_handoff_covered", { count: 2 }));
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="starting"]')).toBeNull();

    // Expanding reveals calm covered rows with target titles and click navigation to the covering to-dos.
    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    const allCards = cards();
    expect(allCards).toHaveLength(4);
    const coveredSkipped = allCards[1]!;
    expect(coveredSkipped.querySelector('[data-handoff-state="covered"]')?.textContent).toContain(
      t("assistant-tasks.handoff_covered_by", { title: "Existing check" }),
    );
    expect(coveredSkipped.querySelector("[data-handoff-failure]")).toBeNull();
    expect(coveredSkipped.textContent).not.toContain(t("assistant-tasks.starting_agent"));
    act(() => coveredSkipped.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "t-existing" });
    act(() => closePanel());

    const coveredSuperseded = allCards[2]!;
    expect(coveredSuperseded.querySelector('[data-handoff-state="covered"]')?.textContent).toContain(
      t("assistant-tasks.handoff_covered_by", { title: "Fix #412 root cause" }),
    );
    expect(coveredSuperseded.querySelector("[data-handoff-failure]")).toBeNull();
    act(() => coveredSuperseded.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "t-active-412" });
  });

  it("handles older hubs without server view via client supersededFailedStartTargets on plans and standalone tasks", async () => {
    const sCover = mkSession("s-old-cover", "Active Cover", "working");
    const todos: Todo[] = [
      linked("t-cover", "Fix #555 memory leak", [sCover]),
      linked("t-old-fail", "Investigate #555 memory leak", [], { start_error: "machine offline", done_at: at }),
    ];
    await show({ id: "task-old-ev", conversation, at, kind: "task", ref: "t-old-fail" }, todos, [sCover]);
    const [card] = cards();
    expect(card).toBeDefined();
    expect(card!.querySelector('[data-handoff-state="covered"]')?.textContent).toContain(
      t("assistant-tasks.handoff_covered_by", { title: "Fix #555 memory leak" }),
    );
    expect(card!.querySelector("[data-handoff-failure]")).toBeNull();
    act(() => card!.click());
    expect(getPanel()).toEqual({ kind: "task", todo: "t-cover" });
  });

  it("shows a calm all-covered header when every task in a 3-task plan was skipped/covered and renders bare skipped items cleanly", async () => {
    const plan: TaskPlan = {
      id: "plan-all-covered",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Task A", prompt: "a", cwd: "/example", machine: "example-computer", skipped: true, covered_by: { todo_id: todoID("c-a"), todo_title: "Cover A" } },
        { title: "Task B", prompt: "b", cwd: "/example", machine: "example-computer", skipped: true, covered_by: { todo_id: todoID("c-b"), todo_title: "Cover B" } },
        { title: "Task C", prompt: "c", cwd: "/example", machine: "example-computer", skipped: true },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    await show({ id: "plan-all-cov-ev", conversation, at, kind: "plan", ref: plan.id }, [], []);

    expect(head()?.textContent).toContain(t("assistant-tasks.multi_handoff_covered", { count: 3 }));
    expect(summaryEl()).toBeNull();

    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    const allCards = cards();
    expect(allCards).toHaveLength(3);
    expect(allCards[2]!.tagName).toBe("DIV");
    expect(allCards[2]!.querySelector('[data-handoff-state="covered"]')?.textContent).toContain(t("assistant-tasks.handoff_skipped"));
    expect(allCards[2]!.textContent).not.toContain(t("assistant-tasks.starting_agent"));
  });

  it("classifies covered handoffs into the calm covered bucket ahead of failed or starting", () => {
    const state = getState();
    expect(handoffLiveBucket({ key: "k1", title: "Covered", wake: "created", covered: true }, state)).toBe("covered");
    expect(handoffLiveBucket({ key: "k2", title: "Superseded", wake: "created", todo: "sup-1", failure: "offline" }, state, new Set(["sup-1"]))).toBe("covered");
    expect(handoffLiveBucket({ key: "k3", title: "Real fail", wake: "created", todo: "fail-1", failure: "offline" }, state, new Set())).toBe("failed");
  });

  // A start can fail before its to-do is written (#34869: the continuation's snapshot was refused by the database), so
  // the plan task has no todo_id and nothing for supersededFailedStartTargets to match. The assistant retries it at once
  // in a new plan; once that retry runs or finishes, the first card is covered, not a red failure left on the head.
  describe("a failed start without a to-do, retried by a later plan (#34869)", () => {
    const title = "热上线8795并注册arkconn节点";
    const refused = 'ERROR: invalid byte sequence for encoding "UTF8": 0x00 (SQLSTATE 22021)';
    const failedPlan: TaskPlan = {
      id: "plan-no-todo-failed",
      conversation,
      state: "started",
      created_at: "2026-11-10T08:00:00Z",
      tasks: [{ title, prompt: "a", cwd: "/example", machine: "example-computer", continues: "t-prev", error: refused }],
    };
    const retryPlan = (task: Partial<PlanTask>, extra: Partial<TaskPlan> = {}): TaskPlan => ({
      id: "plan-no-todo-retry",
      conversation,
      state: "started",
      created_at: "2026-11-10T08:00:07Z",
      tasks: [{ title: "热上线 8795 并注册 ArkConn 节点。", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "t-retry", ...task }],
      ...extra,
    });
    async function showRun(plans: TaskPlan[], todos: Todo[], sessions: Session[], shown = plans) {
      served = todos;
      await act(async () => {
        applyCompleteSessions(sessions);
        await refreshTodos();
      });
      for (const p of plans) getFeedState().plans[p.id] = p;
      const items: FeedItem[] = shown.map((p) => ({ id: `${p.id}-ev`, conversation, at: p.created_at!, kind: "plan", ref: p.id }));
      await act(async () => root.render(<StrictMode><HandoffFeedRun items={items} /></StrictMode>));
      await settle();
    }
    const segment = (bucket: string) => summaryEl()?.querySelector(`[data-handoff-summary-state="${bucket}"]`)?.textContent;

    it.each([
      ["running", "working" as const, {}],
      ["finished", "idle" as const, { done_at: "2026-11-10T08:30:00Z" }],
    ])("is covered once the retry with the same title is %s: no red failure on the group's head", async (_, state, extra) => {
      const s = mkSession("s-retry", "Retry Agent", state);
      const retry = retryPlan({});
      await showRun([failedPlan, retry], [linked("t-retry", "热上线 8795 并注册 ArkConn 节点。", [s], { plan_id: retry.id, ...extra })], [s]);

      expect(segment("failed")).toBeUndefined();
      expect(segment("covered")).toBe(t("assistant-tasks.multi_handoff_covered", { count: 1 }));
      act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
      const failedCard = cards()[0]!;
      expect(failedCard.querySelector("[data-handoff-failure]")).toBeNull();
      expect(failedCard.querySelector('[data-handoff-state="covered"]')?.textContent).toContain(
        t("assistant-tasks.handoff_covered_by", { title: "热上线 8795 并注册 ArkConn 节点。" }),
      );
      act(() => failedCard.click());
      expect(getPanel()).toEqual({ kind: "task", todo: "t-retry" });
    });

    it("is covered by a retry whose line is in another run, as a single card", async () => {
      const s = mkSession("s-retry", "Retry Agent", "working");
      const retry = retryPlan({});
      await showRun([failedPlan, retry], [linked("t-retry", title, [s], { plan_id: retry.id })], [s], [failedPlan]);

      const [card] = cards();
      expect(card!.querySelector("[data-handoff-failure]")).toBeNull();
      expect(card!.querySelector('[data-handoff-state="covered"]')).not.toBeNull();
    });

    it.each<[string, number, () => { plans: TaskPlan[]; todos: Todo[] }]>([
      ["no later task has its title", 1, () => {
        const retry = retryPlan({ title: "Register another node" });
        return { plans: [failedPlan, retry], todos: [linked("t-retry", "Register another node", [], { plan_id: retry.id })] };
      }],
      ["the retry failed to start too, without a to-do", 2, () => ({
        plans: [failedPlan, retryPlan({ todo_id: undefined, continues: undefined, error: "launcher missing" })],
        todos: [],
      })],
      ["the retry's to-do failed to start", 2, () => {
        const retry = retryPlan({});
        return { plans: [failedPlan, retry], todos: [linked("t-retry", title, [], { plan_id: retry.id, start_error: "machine offline", done_at: "2026-11-10T08:00:09Z" })] };
      }],
      ["the retry continues another to-do", 1, () => {
        const retry = retryPlan({ continues: "t-other" });
        return { plans: [failedPlan, retry], todos: [linked("t-retry", title, [], { plan_id: retry.id })] };
      }],
      ["the task with its title ran before it, not after", 1, () => {
        const earlier = retryPlan({}, { created_at: "2026-11-10T07:59:00Z" });
        return { plans: [earlier, failedPlan], todos: [linked("t-retry", title, [], { plan_id: earlier.id })] };
      }],
    ])("stays a red start failure when %s", async (_, failed, setup) => {
      const { plans, todos } = setup();
      await showRun(plans, todos, []);

      expect(segment("failed")).toBe(t("assistant-tasks.multi_handoff_failed", { count: failed }));
      expect(segment("covered")).toBeUndefined();
      act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
      const failedCard = cards()[plans.indexOf(failedPlan)]!;
      expect(failedCard.querySelector("[data-handoff-failure]")).not.toBeNull();
      expect(failedCard.querySelector('[data-handoff-state="covered"]')).toBeNull();
    });

    it("stays a red start failure when the task with its title is in another conversation", async () => {
      const retry = retryPlan({}, { conversation: "another-conversation" });
      await showRun([failedPlan, retry], [linked("t-retry", title, [], { plan_id: retry.id })], [], [failedPlan]);

      const [card] = cards();
      expect(card!.querySelector("[data-handoff-failure]")).not.toBeNull();
      expect(card!.querySelector('[data-handoff-state="covered"]')).toBeNull();
    });
  });

  it.each([
    ["en", "1 waiting on prerequisites", "Waiting on a prerequisite", "Waiting for Audit API schema, Update migration scripts"],
    ["zh-Hans", "1 个等前置", "等前置任务", "等待 Audit API schema、Update migration scripts 完成"],
    ["ja", "前提待ち1件", "前提タスク待ち", "Audit API schema、Update migration scripts の完了待ち"],
  ] as const)(
    "shows unmet prerequisites with blocking task titles and a separate group bucket in %s, then transitions to starting once done",
    async (lang, bucketLabel, rowLabel, waitingLine) => {
      const previous = currentLanguage();
      await initI18n(lang);
      try {
        const s1 = mkSession("s-pre-1", "Worker 1", "working");
        const s2 = mkSession("s-pre-2", "Worker 2", "working");
        const s1Done = mkSession("s-pre-1", "Worker 1", "idle");
        const s2Done = mkSession("s-pre-2", "Worker 2", "idle");
        const s3 = mkSession("s-pre-3", "Worker 3", "working");
        const plan: TaskPlan = {
          id: `plan-prereq-${lang}`,
          conversation,
          state: "started",
          created_at: at,
          tasks: [
            { title: "Audit API schema", prompt: "audit", cwd: "/example", machine: "example-computer", todo_id: "todo_pre_1" },
            { title: "Update migration scripts", prompt: "migrate", cwd: "/example", machine: "example-computer", todo_id: "todo_pre_2" },
            {
              title: "Run integration suite",
              prompt: "test",
              cwd: "/example",
              machine: "example-computer",
              todo_id: "todo_pre_3",
              after: ["todo_pre_1", "todo_pre_2"],
              prerequisites: [
                { todo_id: "todo_pre_1", title: "Audit API schema", done: false },
                { todo_id: "todo_pre_2", title: "Update migration scripts", done: false },
              ],
              queue: { key: "todo_blockers", reason: "Waiting on prerequisites", blockers: ["todo_pre_1", "todo_pre_2"] },
            },
          ],
        };
        const item: FeedItem = { id: `ev-prereq-${lang}`, conversation, at, kind: "plan", ref: plan.id };
        getFeedState().plans[plan.id] = plan;

        // 1. Both prerequisites running -> Task 3 waits on prerequisites and is NOT counted as starting.
        await show(item, [
          linked("todo_pre_1", "Audit API schema", [s1], { plan_id: plan.id }),
          linked("todo_pre_2", "Update migration scripts", [s2], { plan_id: plan.id }),
          linked("todo_pre_3", "Run integration suite", [], {
            plan_id: plan.id,
            after: ["todo_pre_1", "todo_pre_2"],
            prerequisites: [
              { todo_id: "todo_pre_1", title: "Audit API schema", done: false },
              { todo_id: "todo_pre_2", title: "Update migration scripts", done: false },
            ],
            view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 },
          }),
        ], [s1, s2]);

        expect(head()?.textContent).toContain(t("assistant-tasks.multi_handoff_title", { count: 3 }));
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 2));
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="waiting_prerequisites"]')?.textContent).toBe(bucketLabel);
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="starting"]')).toBeNull();

        act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
        const waitingCard = cards()[2]!;
        expect(waitingCard.querySelector('[data-handoff-state="waiting_prerequisites"]')?.textContent).toBe(rowLabel);
        expect(waitingCard.querySelector('[data-handoff-state="waiting_prerequisites"]')?.textContent).toBe(waitName("prerequisite"));
        expect(waitingCard.querySelector("[data-handoff-prerequisites]")?.textContent).toBe(waitingLine);
        expect(waitingCard.textContent).not.toContain(t("assistant-tasks.starting_agent"));
        expect(waitingCard.textContent).not.toContain("todo_pre_1");

        // 2. First prerequisite completes -> Task 3 updates inline to name only the remaining prerequisite.
        await show(item, [
          linked("todo_pre_1", "Audit API schema", [s1Done], { plan_id: plan.id, done_at: at }),
          linked("todo_pre_2", "Update migration scripts", [s2], { plan_id: plan.id }),
          linked("todo_pre_3", "Run integration suite", [], {
            plan_id: plan.id,
            after: ["todo_pre_2"],
            prerequisites: [
              { todo_id: "todo_pre_1", title: "Audit API schema", done: true },
              { todo_id: "todo_pre_2", title: "Update migration scripts", done: false },
            ],
            view: { phase: "waiting", section: "waiting", reason: "parked", rank: 0 },
          }),
        ], [s1Done, s2]);

        expect(summaryEl()?.querySelector('[data-handoff-summary-state="waiting_prerequisites"]')?.textContent).toBe(bucketLabel);
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="starting"]')).toBeNull();
        expect(cards()[2]!.querySelector("[data-handoff-prerequisites]")?.textContent).toBe(
          t("assistant-tasks.multi_handoff_waiting_for", { titles: "Update migration scripts" }),
        );

        // 3. Both prerequisites complete -> Task 3 transitions to starting_agent and moves into the starting bucket
        //    even while todo.view.reason is still "queued" during Agent launch.
        await show(item, [
          linked("todo_pre_1", "Audit API schema", [s1Done], { plan_id: plan.id, done_at: at }),
          linked("todo_pre_2", "Update migration scripts", [s2Done], { plan_id: plan.id, done_at: at }),
          linked("todo_pre_3", "Run integration suite", [], {
            plan_id: plan.id,
            prerequisites: [
              { todo_id: "todo_pre_1", title: "Audit API schema", done: true },
              { todo_id: "todo_pre_2", title: "Update migration scripts", done: true },
            ],
            view: { phase: "todo", section: "todo", reason: "queued", rank: 0 },
          }),
        ], [s1Done, s2Done]);

        expect(summaryEl()?.querySelector('[data-handoff-summary-state="waiting_prerequisites"]')).toBeNull();
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="starting"]')?.textContent).toBe(
          t("assistant-tasks.multi_handoff_starting", { count: 1 }),
        );
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="done"]')?.textContent).toBe(stateCount("done", 2));
        expect(cards()[2]!.querySelector('[data-handoff-state="starting"]')?.textContent).toBe(t("assistant-tasks.starting_agent"));
        expect(cards()[2]!.querySelector("[data-handoff-prerequisites]")).toBeNull();

        // 4. Once Task 3's Agent starts, the row transitions to working.
        await show(item, [
          linked("todo_pre_1", "Audit API schema", [s1Done], { plan_id: plan.id, done_at: at }),
          linked("todo_pre_2", "Update migration scripts", [s2Done], { plan_id: plan.id, done_at: at }),
          linked("todo_pre_3", "Run integration suite", [s3], {
            plan_id: plan.id,
            prerequisites: [
              { todo_id: "todo_pre_1", title: "Audit API schema", done: true },
              { todo_id: "todo_pre_2", title: "Update migration scripts", done: true },
            ],
          }),
        ], [s1Done, s2Done, s3]);

        expect(summaryEl()?.querySelector('[data-handoff-summary-state="starting"]')).toBeNull();
        expect(summaryEl()?.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 1));
        expect(cards()[2]!.querySelector('[data-handoff-state="working"]')).not.toBeNull();
      } finally {
        await initI18n(previous);
      }
    },
  );

  it("keeps ordinary dispatches without prerequisites showing starting_agent and the starting bucket unchanged", async () => {
    const s1 = mkSession("s-ord-1", "Worker 1", "working");
    const s2 = mkSession("s-ord-2", "Worker 2", "working");
    const plan: TaskPlan = {
      id: "plan-ordinary-starting",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Task 1", prompt: "1", cwd: "/example", machine: "example-computer", todo_id: "todo_ord_1" },
        { title: "Task 2", prompt: "2", cwd: "/example", machine: "example-computer", todo_id: "todo_ord_2" },
        { title: "Task 3", prompt: "3", cwd: "/example", machine: "example-computer", todo_id: "todo_ord_3" },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    await show({ id: "ev-ord", conversation, at, kind: "plan", ref: plan.id }, [
      linked("todo_ord_1", "Task 1", [s1], { plan_id: plan.id }),
      linked("todo_ord_2", "Task 2", [s2], { plan_id: plan.id }),
      linked("todo_ord_3", "Task 3", [], { plan_id: plan.id }),
    ], [s1, s2]);

    expect(summaryEl()?.querySelector('[data-handoff-summary-state="starting"]')?.textContent).toBe(
      t("assistant-tasks.multi_handoff_starting", { count: 1 }),
    );
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 2));
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="waiting_prerequisites"]')).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    expect(cards()[2]!.textContent).toContain(t("assistant-tasks.starting_agent"));
    expect(cards()[2]!.querySelector("[data-handoff-prerequisites]")).toBeNull();
  });

  it("renders waiting on prerequisites from plan data before todos load and truncates 4+ prerequisite titles with a full tooltip", async () => {
    const plan: TaskPlan = {
      id: "plan-many-prereqs",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Prepare A", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "todo_m1" },
        {
          title: "Final verification",
          prompt: "v",
          cwd: "/example",
          machine: "example-computer",
          todo_id: "todo_m5",
          prerequisites: [
            { todo_id: "todo_m1", title: "Prepare A", done: false },
            { todo_id: "todo_m2", title: "Prepare B", done: false },
            { todo_id: "todo_m3", title: "Prepare C", done: false },
            { todo_id: "todo_m4", title: "Prepare D", done: false },
          ],
        },
      ],
    };
    getFeedState().plans[plan.id] = plan;
    // Render before refreshTodos completes (todosLoaded === false); PlanTask.prerequisites still drives the row and summary.
    const item: FeedItem = { id: "ev-many-prereqs", conversation, at, kind: "plan", ref: plan.id };
    await act(async () => root.render(<StrictMode><AssistantActionBar conversation={conversation} /><div data-chat-scroll><FeedLineView item={item} simplified /></div></StrictMode>));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    await vi.waitFor(() => {
      expect(summaryEl()?.querySelector('[data-handoff-summary-state="waiting_prerequisites"]')?.textContent).toBe(
        t("assistant-tasks.multi_handoff_waiting_prerequisites", { count: 1 }),
      );
      const prereqEl = cards()[1]!.querySelector<HTMLElement>("[data-handoff-prerequisites]");
      expect(prereqEl?.textContent).toBe(
        t("assistant-tasks.multi_handoff_waiting_for_more", {
          titles: ["Prepare A", "Prepare B"].join(t("assistant-tasks.list_separator")),
          count: 2,
        }),
      );
      expect(prereqEl?.getAttribute("title")).toBe(
        ["Prepare A", "Prepare B", "Prepare C", "Prepare D"].join(t("assistant-tasks.list_separator")),
      );
    }, { timeout: 10_000 });
    expect(handoffLiveBucket({ key: "wait-1", title: "Waiting", wake: "created", waitingPrerequisites: true }, getState())).toBe("waiting_prerequisites");
  });

  it.each([false, true])("excludes worker-spawned subagents from dispatched task counts and handoff rows when collaboration_roles=%s", async (collaborationRoles) => {
    const w1 = mkSession("worker-1", "Worker 1", "working");
    const s1 = mkSession("spawned-1", "Subagent 1", "working");
    const w2 = mkSession("worker-2", "Worker 2", "working");
    const s2 = mkSession("spawned-2", "Subagent 2", "working");

    const plan: TaskPlan = {
      id: "plan-with-spawned",
      conversation,
      state: "started",
      created_at: at,
      tasks: [
        { title: "Primary task A", prompt: "a", cwd: "/example", machine: "example-computer", todo_id: "todo_primary_a" },
        { title: "Primary task B", prompt: "b", cwd: "/example", machine: "example-computer", todo_id: "todo_primary_b" },
      ],
    };
    getFeedState().plans[plan.id] = plan;

    const todoA: Todo = {
      id: "todo_primary_a", title: "Primary task A", origin: conversation, plan_id: plan.id, created_at: at, updated_at: at,
      agents: [
        { machine_id: w1.machine_id, session_id: w1.session_id, title: w1.title, linked_at: at, source: "manual" },
        { machine_id: s1.machine_id, session_id: s1.session_id, title: s1.title, linked_at: at, source: "spawned", via: `${w1.machine_id}/${w1.session_id}` },
      ],
    };
    const todoB: Todo = {
      id: "todo_primary_b", title: "Primary task B", origin: conversation, plan_id: plan.id, created_at: at, updated_at: at,
      agents: [
        { machine_id: w2.machine_id, session_id: w2.session_id, title: w2.title, linked_at: at, source: "manual" },
        { machine_id: s2.machine_id, session_id: s2.session_id, title: s2.title, linked_at: at, source: "spawned", via: `${w2.machine_id}/${w2.session_id}` },
      ],
    };

    // Direct unit check on taskHandoffs: spawned subagents are excluded by default.
    const direct = taskHandoffs(todoA, { key: "k", title: todoA.title, todoId: todoA.id }, "started", {}, { loaded: true, syncedWriteSeq: 10, refreshPending: false }, at);
    expect(direct.map((h) => h.sid)).toEqual(["worker-1"]);

    await act(async () => patchAssistant({ manager: BUILTIN_MANAGER, collaboration_roles: collaborationRoles }));
    await show({ id: "ev-plan-spawned", conversation, at, kind: "plan", ref: plan.id }, [todoA, todoB], [w1, s1, w2, s2]);

    // 2 dispatched tasks (not 4), 2 working (not 4).
    expect(head()?.textContent).toContain(t("assistant-tasks.multi_handoff_title", { count: 2 }));
    expect(summaryEl()?.querySelector('[data-handoff-summary-state="working"]')?.textContent).toBe(stateCount("working", 2));
    act(() => host.querySelector<HTMLButtonElement>("[data-handoff-group-toggle]")!.click());
    expect(cards().map((c) => c.dataset.handoffCard)).toEqual(["example-computer/worker-1", "example-computer/worker-2"]);

    // Standalone task feed item also excludes spawned subagents.
    const solo: Todo = {
      id: "todo_solo_spawned", title: "Solo task", origin: conversation, created_at: at, updated_at: at,
      agents: [
        { machine_id: w1.machine_id, session_id: w1.session_id, title: w1.title, linked_at: at, source: "manual" },
        { machine_id: s1.machine_id, session_id: s1.session_id, title: s1.title, linked_at: at, source: "spawned", via: `${w1.machine_id}/${w1.session_id}` },
      ],
    };
    await show({ id: "ev-solo-spawned", conversation, at, kind: "task", ref: solo.id }, [solo], [w1, s1]);
    expect(cards().map((c) => c.dataset.handoffCard)).toEqual(["example-computer/worker-1"]);
  });
});
