// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { openFirstScreenGate } from "../../lib/first-screen-gate";
import { closePanel, getPanel, openPanel, popPanel } from "../../lib/panel";
import { getState, reset, upsertSession } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import type { SwarmBoardResponse } from "../../lib/swarm-board";
import type { Session } from "../../lib/types";
import { SessionOverview } from "./SessionOverview";
import { SwarmBoardBar } from "./SwarmBoardBar";
import { SWARM_POLL_ACTIVE_MS, SwarmBoardDialog } from "./SwarmBoardDialog";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia ??= () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function makeBoard(overrides: Partial<SwarmBoardResponse> = {}): SwarmBoardResponse {
  return {
    present: true,
    active: false,
    machine_id: "dev",
    session_id: "agy2-coord-1",
    latest_seq: 3,
    has_more: false,
    truncated: false,
    swarm: {
      swarm_id: "coord-1",
      title: "Auth Service Migration Audit",
      backend: "local",
      version: 1,
      created_at: "2026-12-17T06:52:08Z",
    },
    plan: {
      goal: {
        title: "Eliminate pipeline bottlenecks",
        line: "Inspect ingestion and parser latency end to end.",
      },
      tasks: {
        "worker-alpha": "Audit parser hot loops and regex backtracking.",
        "worker-beta": "Profile network batching and queue stalls.",
      },
      threads: [
        {
          id: "t-parser",
          title: "Parser Hot Path",
          goal: "Find CPU hotspots in HTML extraction.",
          tasks: ["worker-alpha"],
        },
        {
          id: "t-network",
          title: "Network Batching",
          goal: "Measure connection reuse and queue delays.",
          tasks: ["worker-beta"],
        },
      ],
    },
    members: [
      {
        name: "coordinator",
        role: "coordinator",
        state: "waiting",
        phase: "RUNNING",
        wake_mode: "mentions",
        model: "gemini-4-neon-xhigh",
        applied_model: "gemini-4-neon-xhigh",
        conversation_id: "coord-1",
        session_id: "agy2-coord-1",
        machine_id: "dev",
        last_read_seq: 3,
        last_post_seq: 1,
      },
      {
        name: "worker-alpha",
        role: "worker",
        state: "stopped",
        phase: "KILLED",
        killed: true,
        model: "gemini-4-neon-high",
        applied_model: "gemini-4-neon-high",
        conversation_id: "w-alpha",
        session_id: "agy2-w-alpha",
        machine_id: "dev",
        last_read_seq: 3,
        last_post_seq: 2,
      },
      {
        name: "worker-beta",
        role: "worker",
        state: "stopped",
        phase: "KILLED",
        killed: true,
        model: "gemini-4-neon-medium",
        conversation_id: "w-beta",
        last_read_seq: 3,
        last_post_seq: 3,
      },
    ],
    messages: [
      {
        seq: 1,
        agent: "coordinator",
        text: "Kick off the **audit** across both threads.",
        time: "2026-12-17 01:53:16",
        kind: "brief",
      },
      {
        seq: 2,
        agent: "worker-alpha",
        text: "Found regex backtracking in `extractMeta`.",
        time: "2026-12-17 01:55:00",
      },
      {
        seq: 3,
        agent: "worker-beta",
        text: Array.from({ length: 18 }, (_, i) => `Detailed network trace line ${i + 1}: batching latency breakdown and findings.`).join("\n"),
        time: "2026-12-17 01:58:12",
      },
    ],
    ...overrides,
  };
}

let host: HTMLDivElement;
let root: Root;
let fetchMock: ReturnType<typeof vi.fn>;

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

beforeEach(() => {
  openFirstScreenGate();
  closePanel();
  reset();
  Object.assign(getState(), {
    machines: [{ id: "dev", name: "Dev", online: true }],
    loaded: true,
  });
  Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  fetchMock = vi.fn();
  vi.stubGlobal("fetch", fetchMock);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  closePanel();
  reset();
});

describe("SwarmBoardBar dual-entry probe and native header/inline trigger", () => {
  it("hides completely (zero DOM) when Persona assistant conversation has no Swarm (200 present:false)", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse({
      present: false,
      active: false,
      latest_seq: 0,
      has_more: false,
      truncated: false,
      members: [],
      messages: [],
    })));

    await act(async () => {
      root.render(<SwarmBoardBar mid="dev" sid="conv-plain" assistant />);
    });
    await flush();

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String(fetchMock.mock.calls[0][0])).toContain("/api/v1/assistant/conversations/conv-plain/swarm?summary=1&machine_id=dev");
    expect(host.querySelector("[data-swarm-entry-trigger]")).toBeNull();
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();
    expect(host.childElementCount).toBe(0);
  });

  it("silently degrades and hides (zero DOM) on 501/404 from older nodes", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse({ code: "unsupported", error: "not implemented" }, 501)));

    await act(async () => {
      root.render(<SwarmBoardBar mid="dev" sid="conv-old" assistant />);
    });
    await flush();

    expect(host.querySelector("[data-swarm-entry-trigger]")).toBeNull();
    expect(host.childElementCount).toBe(0);
  });

  it("renders native header icon+count trigger for ended Swarm with tooltip and lazily opens Live Swarm Board", async () => {
    const summaryBoard = makeBoard({
      active: false,
      plan: undefined,
      messages: [],
      latest_seq: 0,
    });
    const fullBoard = makeBoard();

    fetchMock.mockImplementation((url: string) => {
      if (String(url).includes("summary=1")) return Promise.resolve(jsonResponse(summaryBoard));
      return Promise.resolve(jsonResponse(fullBoard));
    });

    await act(async () => {
      root.render(<SwarmBoardBar mid="dev" sid="conv-swarm" assistant />);
    });
    await flush();

    const trigger = host.querySelector<HTMLButtonElement>("[data-swarm-entry-trigger]");
    expect(trigger).not.toBeNull();
    expect(trigger?.getAttribute("data-variant")).toBe("header");
    expect(trigger?.getAttribute("data-active")).toBe("false");
    expect(trigger?.getAttribute("data-state")).toBe("stopped");
    expect(trigger?.getAttribute("aria-haspopup")).toBe("dialog");
    expect(trigger?.getAttribute("aria-expanded")).toBe("false");
    expect(trigger?.querySelector("[data-swarm-entry-count]")?.textContent).toBe("2");
    expect(trigger?.querySelector("[data-swarm-entry-dot]")?.getAttribute("data-state")).toBe("stopped");

    const tooltip = host.querySelector("[data-swarm-entry-tooltip]");
    expect(tooltip?.textContent).toContain("Auth Service Migration Audit");
    expect(tooltip?.textContent).toContain(t("chat-swarmboard.worker_count", { count: 2 }));
    expect(tooltip?.textContent).toContain(t("chat-swarmboard.status_ended"));
    expect(tooltip?.textContent).toContain(t("chat-swarmboard.readonly_short"));

    await act(async () => {
      trigger!.click();
    });
    await flush();

    expect(trigger?.getAttribute("aria-expanded")).toBe("true");
    const dialog = document.body.querySelector("[data-swarm-board-dialog]");
    expect(dialog).not.toBeNull();
    expect(dialog?.textContent).toContain("Eliminate pipeline bottlenecks");
    expect(dialog?.querySelectorAll("[data-swarm-message]").length).toBe(3);
  });

  it("distinguishes active working vs active waiting vs ended states and supports dense & inline variants", async () => {
    // 1) Active working
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse(makeBoard({
      active: true,
      members: [
        { name: "coordinator", role: "coordinator", state: "waiting" },
        { name: "worker-alpha", role: "worker", state: "working" },
      ],
    }))));

    await act(async () => {
      root.render(<SwarmBoardBar mid="dev" sid="agy2-123" assistant={false} dense />);
    });
    await flush();

    expect(String(fetchMock.mock.calls[0][0])).toContain("/api/v1/sessions/dev/agy2-123/swarm?summary=1");
    let trigger = host.querySelector<HTMLButtonElement>("[data-swarm-entry-trigger]")!;
    expect(trigger.getAttribute("data-active")).toBe("true");
    expect(trigger.getAttribute("data-state")).toBe("working");
    expect(trigger.getAttribute("data-dense")).toBe("true");
    expect(trigger.querySelector("[data-swarm-entry-dot]")?.getAttribute("data-state")).toBe("working");
    expect(trigger.querySelector("[data-swarm-entry-count]")?.textContent).toBe("1");

    // 2) Active waiting (workers waiting, none actively working)
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse(makeBoard({
      active: true,
      members: [
        { name: "coordinator", role: "coordinator", state: "waiting" },
        { name: "worker-alpha", role: "worker", state: "waiting" },
      ],
    }))));

    await act(async () => {
      root.render(<SwarmBoardBar mid="dev" sid="agy2-wait" assistant={false} variant="inline" />);
    });
    await flush();

    trigger = host.querySelector<HTMLButtonElement>("[data-swarm-entry-trigger]")!;
    expect(trigger.getAttribute("data-variant")).toBe("inline");
    expect(trigger.getAttribute("data-active")).toBe("true");
    expect(trigger.getAttribute("data-state")).toBe("waiting");
    expect(trigger.querySelector("[data-swarm-entry-dot]")?.getAttribute("data-state")).toBe("waiting");
  });
});

describe("SessionOverview upgraded SwarmRoster", () => {
  it("supports multi-account agy2 runtime, opens worker subsession when session_id is present, or focuses worker in board", async () => {
    const agy2Session: Session = {
      machine_id: "dev",
      session_id: "agy2-coord-1",
      title: "Multi-account Swarm",
      cwd: "/code/app",
      agent: "agy2",
      source_kind: "runtime",
      status: "working",
      state: "working",
    };
    upsertSession(agy2Session);

    const summaryBoard = makeBoard({ messages: [], plan: undefined });
    const fullBoard = makeBoard();

    fetchMock.mockImplementation((url: string) => {
      const s = String(url);
      if (s.endsWith("/info")) {
        return Promise.resolve(jsonResponse({
          swarm_workers: [
            { name: "worker-alpha", state: "working" },
            { name: "worker-beta", state: "waiting" },
          ],
          swarm: {
            present: true,
            swarm_id: "coord-1",
            title: "Auth Service Migration Audit",
            active: true,
            worker_count: 2,
            working_count: 1,
            waiting_count: 1,
            stopped_count: 0,
            member_count: 3,
          },
        }));
      }
      if (s.includes("summary=1")) return Promise.resolve(jsonResponse(summaryBoard));
      return Promise.resolve(jsonResponse(fullBoard));
    });

    await act(async () => {
      root.render(
        <SessionOverview
          id="ov-swarm"
          session={agy2Session}
          machineName="Dev"
          items={[]}
          tasks={emptyTaskIndex()}
          children={[]}
        />,
      );
    });
    await flush();

    const roster = host.querySelector<HTMLElement>("[data-swarm-roster]")!;
    expect(roster).not.toBeNull();
    const header = roster.querySelector<HTMLButtonElement>(":scope > button[aria-expanded]")!;
    await act(async () => {
      header.click();
    });
    await flush();

    // Title and open-board button are rendered
    expect(roster.querySelector("[data-swarm-roster-title]")?.textContent).toContain("Auth Service Migration Audit");
    expect(roster.querySelector("[data-swarm-open-board]")).not.toBeNull();

    // Clicking worker-alpha (has session_id: agy2-w-alpha) opens subagent side panel directly
    const alphaBtn = roster.querySelector<HTMLButtonElement>('[data-swarm-worker-row="worker-alpha"]')!;
    expect(alphaBtn.getAttribute("data-swarm-worker-jump")).toBe("true");
    await act(async () => {
      alphaBtn.click();
    });
    expect(getPanel()).toEqual({
      kind: "subagent",
      mid: "dev",
      sid: "agy2-w-alpha",
      parentMid: "dev",
      parentSid: "agy2-coord-1",
      from: "overview",
    });

    // Clicking worker-beta (no session_id) opens Live Swarm Board focused on worker-beta
    const betaBtn = roster.querySelector<HTMLButtonElement>('[data-swarm-worker-row="worker-beta"]')!;
    expect(betaBtn.getAttribute("data-swarm-worker-jump")).toBeNull();
    await act(async () => {
      betaBtn.click();
    });
    await flush();

    const dialog = document.body.querySelector("[data-swarm-board-dialog]")!;
    expect(dialog).not.toBeNull();
    expect(dialog.querySelector("[data-swarm-filter-member]")?.textContent).toContain("worker-beta");
    expect([...dialog.querySelectorAll("[data-swarm-message]")].map((el) => el.getAttribute("data-swarm-message"))).toEqual(["3"]);
  });
});

describe("SwarmBoardDialog full rendering, filtering, collapsing, polling & states", () => {
  it("renders plan, threads, members, board.jsonl messages, supports member/thread filtering, long message collapse, and child session jump", async () => {
    const board = makeBoard({ truncated: true, has_more: true });
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse(board)));
    const onClose = vi.fn();
    const onOpenMemberSession = vi.fn();

    await act(async () => {
      root.render(
        <SwarmBoardDialog
          open
          onClose={onClose}
          target={{ mid: "dev", sid: "agy2-coord-1" }}
          onOpenMemberSession={onOpenMemberSession}
        />,
      );
    });
    await flush();

    const dialog = document.body.querySelector<HTMLElement>("[data-swarm-board-dialog]")!;
    expect(dialog).not.toBeNull();
    expect(dialog.textContent).toContain("Auth Service Migration Audit");
    expect(dialog.textContent).toContain("Eliminate pipeline bottlenecks");
    expect(dialog.textContent).toContain("Inspect ingestion and parser latency end to end.");
    expect(dialog.querySelector("[data-swarm-truncated]")).not.toBeNull();
    expect(dialog.querySelector("[data-swarm-has-more]")).not.toBeNull();

    // Members show coordinator badge, model badge, task summary, read/post seq
    const alphaCard = dialog.querySelector<HTMLElement>('[data-swarm-member="worker-alpha"]')!;
    expect(alphaCard.textContent).toContain("gemini-4-neon-high");
    expect(alphaCard.textContent).toContain("Audit parser hot loops");
    expect(alphaCard.textContent).toContain("#3");
    expect(alphaCard.textContent).toContain("#2");

    // Long message (#3) starts collapsed and toggles expand/collapse
    const msg3 = dialog.querySelector<HTMLElement>('[data-swarm-message="3"]')!;
    expect(msg3.querySelector(".sb-msg-body-wrap")?.getAttribute("data-collapsed")).toBe("true");
    const toggleBtn = msg3.querySelector<HTMLButtonElement>('[data-swarm-toggle-msg="3"]')!;
    expect(toggleBtn.textContent).toBe(t("chat-swarmboard.expand_message"));
    act(() => toggleBtn.click());
    expect(msg3.querySelector(".sb-msg-body-wrap")?.getAttribute("data-collapsed")).toBeNull();
    expect(toggleBtn.textContent).toBe(t("chat-swarmboard.collapse_message"));
    act(() => toggleBtn.click());
    expect(msg3.querySelector(".sb-msg-body-wrap")?.getAttribute("data-collapsed")).toBe("true");

    // Filter by thread "Parser Hot Path" -> shows only worker-alpha's message (#2) and thread detail
    const parserThreadBtn = dialog.querySelector<HTMLButtonElement>('[data-swarm-thread="t-parser"]')!;
    act(() => parserThreadBtn.click());
    expect(dialog.querySelector("[data-swarm-thread-detail]")?.textContent).toContain("Find CPU hotspots in HTML extraction.");
    expect([...dialog.querySelectorAll("[data-swarm-message]")].map((el) => el.getAttribute("data-swarm-message"))).toEqual(["2"]);
    expect(dialog.querySelector('[data-swarm-member="worker-alpha"]')?.getAttribute("data-thread-highlight")).toBe("true");
    expect(dialog.querySelector('[data-swarm-member="worker-beta"]')?.getAttribute("data-dimmed")).toBe("true");

    // Clear filter restores all 3 messages
    act(() => dialog.querySelector<HTMLButtonElement>("[data-swarm-clear-filter]")!.click());
    expect(dialog.querySelectorAll("[data-swarm-message]").length).toBe(3);

    // Filter by member coordinator -> shows only #1
    act(() => dialog.querySelector<HTMLButtonElement>('[data-swarm-member="coordinator"] button')!.click());
    expect([...dialog.querySelectorAll("[data-swarm-message]")].map((el) => el.getAttribute("data-swarm-message"))).toEqual(["1"]);

    // Click "Open session" on worker-alpha -> triggers callback and closes dialog
    act(() => dialog.querySelector<HTMLButtonElement>('[data-swarm-open-session="worker-alpha"]')!.click());
    expect(onOpenMemberSession).toHaveBeenCalledWith({ mid: "dev", sid: "agy2-w-alpha" });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("polls incrementally with since_seq while active, merges new messages, supports New-only filter, and stops when inactive or hidden", async () => {
    vi.useFakeTimers();
    let swarmCalls = 0;

    fetchMock.mockImplementation((url: string) => {
      const s = String(url);
      if (!s.includes("/swarm")) return Promise.resolve(jsonResponse({}));
      swarmCalls++;
      if (swarmCalls === 1) {
        expect(s).not.toContain("since_seq=");
        return Promise.resolve(jsonResponse(makeBoard({
          active: true,
          latest_seq: 2,
          members: [
            { name: "coordinator", role: "coordinator", state: "waiting" },
            { name: "worker-alpha", role: "worker", state: "working" },
          ],
          messages: [
            { seq: 1, agent: "coordinator", text: "Start", kind: "brief", time: "2026-12-17 02:00:00" },
            { seq: 2, agent: "worker-alpha", text: "Working on it", time: "2026-12-17 02:01:00" },
          ],
        })));
      }
      if (swarmCalls === 2) {
        expect(s).toContain("since_seq=2");
        return Promise.resolve(jsonResponse(makeBoard({
          active: true,
          latest_seq: 3,
          members: [
            { name: "coordinator", role: "coordinator", state: "waiting" },
            { name: "worker-alpha", role: "worker", state: "working" },
          ],
          messages: [
            { seq: 3, agent: "worker-alpha", text: "Fresh incremental update", time: "2026-12-17 02:02:00" },
          ],
        })));
      }
      expect(s).toContain("since_seq=3");
      return Promise.resolve(jsonResponse(makeBoard({
        active: false,
        latest_seq: 4,
        members: [
          { name: "coordinator", role: "coordinator", state: "waiting" },
          { name: "worker-alpha", role: "worker", state: "stopped", killed: true },
        ],
        messages: [
          { seq: 4, agent: "worker-alpha", text: "All done", time: "2026-12-17 02:03:00" },
        ],
      })));
    });

    await act(async () => {
      root.render(<SwarmBoardDialog open onClose={() => {}} target={{ mid: "dev", sid: "agy2-live" }} />);
    });
    await flush();

    const dialog = document.body.querySelector<HTMLElement>("[data-swarm-board-dialog]")!;
    expect(dialog.querySelectorAll("[data-swarm-message]").length).toBe(2);

    // Advance one active poll interval -> incremental fetch since_seq=2 appends #3
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SWARM_POLL_ACTIVE_MS);
    });
    await flush();
    expect(swarmCalls).toBe(2);
    expect([...dialog.querySelectorAll("[data-swarm-message]")].map((el) => el.getAttribute("data-swarm-message"))).toEqual(["1", "2", "3"]);

    // Toggle "New only" -> shows only #3 (seq > baselineSeq=2)
    act(() => dialog.querySelector<HTMLButtonElement>("[data-swarm-only-new]")!.click());
    expect([...dialog.querySelectorAll("[data-swarm-message]")].map((el) => el.getAttribute("data-swarm-message"))).toEqual(["3"]);

    // Hide tab -> advancing timer does NOT poll while hidden
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SWARM_POLL_ACTIVE_MS * 3);
    });
    expect(swarmCalls).toBe(2);

    // Return to visible -> immediately catches up with since_seq=3; response sets active=false
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await Promise.resolve();
    });
    await flush();
    expect(swarmCalls).toBe(3);
    expect([...dialog.querySelectorAll("[data-swarm-message]")].map((el) => el.getAttribute("data-swarm-message"))).toEqual(["3", "4"]);

    // Swarm is now ended (active=false) -> advancing timer must NOT trigger any further polling
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SWARM_POLL_ACTIVE_MS * 5);
    });
    expect(swarmCalls).toBe(3);
  });

  it("does not poll for an already-ended Swarm and supports manual refresh", async () => {
    vi.useFakeTimers();
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse(makeBoard({ active: false }))));

    await act(async () => {
      root.render(<SwarmBoardDialog open onClose={() => {}} target={{ mid: "dev", sid: "agy2-ended" }} />);
    });
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(SWARM_POLL_ACTIVE_MS * 4);
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // Manual refresh triggers a fresh read on demand
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="swarm-board-refresh"]')!.click();
    });
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("renders error state with retry and empty state when no messages or no board exist", async () => {
    let fail = true;
    fetchMock.mockImplementation(() => {
      if (fail) return Promise.resolve(jsonResponse({ code: "node_unreachable", error: "computer offline" }, 503));
      return Promise.resolve(jsonResponse(makeBoard({ messages: [], latest_seq: 0 })));
    });

    await act(async () => {
      root.render(<SwarmBoardDialog open onClose={() => {}} target={{ mid: "dev", sid: "agy2-err" }} />);
    });
    await flush();

    expect(document.body.querySelector("[data-swarm-error]")).not.toBeNull();

    fail = false;
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="swarm-board-retry"]')!.click();
    });
    await flush();

    expect(document.body.querySelector("[data-swarm-error]")).toBeNull();
    expect(document.body.querySelector("[data-swarm-empty-messages]")).not.toBeNull();
  });

  it("renders empty-board state when present is false", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse({
      present: false,
      active: false,
      latest_seq: 0,
      has_more: false,
      truncated: false,
      members: [],
      messages: [],
    })));

    await act(async () => {
      root.render(<SwarmBoardDialog open onClose={() => {}} target={{ mid: "dev", sid: "agy2-none" }} />);
    });
    await flush();

    expect(document.body.querySelector("[data-swarm-empty-board]")).not.toBeNull();
  });

  it("deduplicates repeated goal title, clamps long goal line, shows speaker live dots, closes on Escape, and pushes subagent panel preserving back stack", async () => {
    const longGoalLine = "Audit every stage of the pipeline from ingestion through queueing, parser hot loops, retries, and backpressure so latency drops under 50ms across all workers.";
    const board = makeBoard({
      plan: {
        goal: {
          title: "Auth Service Migration Audit", // identical to swarm.title -> deduplicated
          line: longGoalLine,
        },
        tasks: { "worker-alpha": "Audit parser hot loops." },
      },
    });
    fetchMock.mockImplementation(() => Promise.resolve(jsonResponse(board)));
    const onClose = vi.fn();

    // Simulate opening SwarmBoardDialog while a parent TaskPanel is open in SidePanel.
    openPanel({ kind: "task", todo: "todo-parent" });

    await act(async () => {
      root.render(<SwarmBoardDialog open onClose={onClose} target={{ mid: "dev", sid: "agy2-coord-1" }} />);
    });
    await flush();

    const dialog = document.body.querySelector<HTMLElement>("[data-swarm-board-dialog]")!;
    // Goal title omitted because it matches swarm.title
    expect(dialog.querySelector("[data-swarm-goal-title]")).toBeNull();
    // Subtitle omits redundant member_count when workers > 0
    const subtitle = dialog.querySelector("[data-swarm-subtitle]")?.textContent ?? "";
    expect(subtitle).toContain(t("chat-swarmboard.worker_count", { count: 2 }));
    expect(subtitle).not.toContain(t("chat-swarmboard.member_count", { count: 3 }));

    // Long goal line starts clamped and expands/collapses on click
    const goalLineEl = dialog.querySelector<HTMLElement>(".sb-goal-line")!;
    expect(goalLineEl.getAttribute("data-clamped")).toBe("true");
    const goalToggle = dialog.querySelector<HTMLButtonElement>("[data-swarm-toggle-goal]")!;
    act(() => goalToggle.click());
    expect(goalLineEl.getAttribute("data-clamped")).toBeNull();
    expect(goalToggle.getAttribute("aria-expanded")).toBe("true");

    // Message #1 (coordinator) has coordinator rail & speaker live dot
    const msg1 = dialog.querySelector<HTMLElement>('[data-swarm-message="1"]')!;
    expect(msg1.getAttribute("data-coordinator")).toBe("true");
    expect(msg1.querySelector(".sb-msg-agent .sb-dot")?.getAttribute("data-state")).toBe("waiting");
    const timeEl = msg1.querySelector<HTMLElement>("time")!;
    expect(timeEl.getAttribute("title")).toBe("2026-12-17 01:53:16");

    // Clicking open-subsession on worker-alpha pushes subagent panel WITHOUT from:"overview" so Back returns to task panel
    act(() => dialog.querySelector<HTMLButtonElement>('[data-swarm-open-session="worker-alpha"]')!.click());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(getPanel()).toEqual({
      kind: "subagent",
      mid: "dev",
      sid: "agy2-w-alpha",
      parentMid: "dev",
      parentSid: "agy2-coord-1",
    });
    expect(popPanel()).toBe(true);
    expect(getPanel()).toEqual({ kind: "task", todo: "todo-parent" });

    // Escape closes dialog via onClose
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it("shows floating new-messages jump pill when scrolled up and clears it on click", async () => {
    vi.useFakeTimers();
    let call = 0;
    fetchMock.mockImplementation(() => {
      call++;
      if (call === 1) {
        return Promise.resolve(jsonResponse(makeBoard({
          active: true,
          latest_seq: 1,
          members: [
            { name: "coordinator", role: "coordinator", state: "waiting" },
            { name: "worker-alpha", role: "worker", state: "working" },
          ],
          messages: [{ seq: 1, agent: "coordinator", text: "Start", kind: "brief" }],
        })));
      }
      return Promise.resolve(jsonResponse(makeBoard({
        active: true,
        latest_seq: 2,
        members: [
          { name: "coordinator", role: "coordinator", state: "waiting" },
          { name: "worker-alpha", role: "worker", state: "working" },
        ],
        messages: [{ seq: 2, agent: "worker-alpha", text: "Fresh update while reading history" }],
      })));
    });

    await act(async () => {
      root.render(<SwarmBoardDialog open onClose={() => {}} target={{ mid: "dev", sid: "agy2-live" }} />);
    });
    await flush();

    // Simulate user scrolled up far from bottom
    const feed = document.body.querySelector<HTMLElement>(".sb-feed-scroll")!;
    Object.defineProperty(feed, "scrollHeight", { value: 1200, configurable: true });
    Object.defineProperty(feed, "clientHeight", { value: 400, configurable: true });
    feed.scrollTop = 100;

    await act(async () => {
      await vi.advanceTimersByTimeAsync(SWARM_POLL_ACTIVE_MS);
    });
    await flush();

    const floatingJump = document.body.querySelector<HTMLButtonElement>("[data-swarm-floating-jump]");
    expect(floatingJump).not.toBeNull();
    expect(floatingJump?.textContent).toContain(t("chat-swarmboard.new_messages_jump", { count: 1 }));

    act(() => floatingJump!.click());
    expect(feed.scrollTop).toBe(1200);
    expect(document.body.querySelector("[data-swarm-floating-jump]")).toBeNull();
  });
});
