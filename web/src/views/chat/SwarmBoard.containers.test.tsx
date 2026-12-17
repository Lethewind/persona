// @vitest-environment jsdom
// Full-container Live Swarm Board entry tests:
// covers right-hand Workspace drawer (TaskPanel compact=true + embedded ChatView),
// standalone Coding Agent page, Persona Assistant page, bare embedded ChatView fallback,
// Escape isolation in SidePanel, and zero-DOM guarantees when no Swarm is present.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { SwarmBoardResponse } from "../../lib/swarm-board";
import type { Item, Session } from "../../lib/types";
import type { Todo } from "../../lib/todos";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    matches: /pointer: *fine|hover: *hover/.test(query),
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", loadingEarlier: false }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { openFirstScreenGate } from "../../lib/first-screen-gate";
import { closePanel, SidePanelHeaderContext } from "../../lib/panel";
import { applyCompleteSessions, getState, refreshTodos, reset } from "../../lib/store";
import { ChatView } from "./ChatView";
import { TaskPanel } from "../assistant/TaskPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function makeSwarmBoard(overrides: Partial<SwarmBoardResponse> = {}): SwarmBoardResponse {
  return {
    present: true,
    active: true,
    machine_id: "dev",
    session_id: "agy2-coord-1",
    latest_seq: 2,
    has_more: false,
    truncated: false,
    swarm: {
      swarm_id: "coord-1",
      title: "Drawer Swarm Audit",
      backend: "local",
      version: 1,
    },
    plan: {
      goal: {
        title: "Ship native header trigger",
        line: "Unify header icon entry across drawer and standalone chats.",
      },
    },
    members: [
      { name: "coordinator", role: "coordinator", state: "waiting", session_id: "agy2-coord-1", machine_id: "dev" },
      { name: "worker-alpha", role: "worker", state: "working", session_id: "agy2-w-alpha", machine_id: "dev" },
      { name: "worker-beta", role: "worker", state: "waiting", session_id: "agy2-w-beta", machine_id: "dev" },
    ],
    messages: [
      { seq: 1, agent: "coordinator", text: "Start audit.", kind: "brief", time: "2026-12-17 09:00:00" },
      { seq: 2, agent: "worker-alpha", text: "Inspecting drawer header.", time: "2026-12-17 09:01:00" },
    ],
    ...overrides,
  };
}

const emptySwarmBoard: SwarmBoardResponse = {
  present: false,
  active: false,
  latest_seq: 0,
  has_more: false,
  truncated: false,
  members: [],
  messages: [],
};

const agySession: Session = {
  machine_id: "dev",
  session_id: "agy2-coord-1",
  title: "Migrate Legacy Auth Service",
  cwd: "/code/app",
  agent: "agy2",
  source_kind: "runtime",
  status: "working",
  state: "working",
};

const assistantSession: Session = {
  machine_id: "dev",
  session_id: "conv-swarm",
  title: "Persona Swarm",
  cwd: "",
  agent: "agy2",
  assistant: true,
  status: "idle",
  state: "idle",
};

const taskTodo: Todo = {
  id: "todo-swarm-1",
  title: "Migrate Legacy Auth Service",
  origin: "conv-main",
  created_at: "2026-12-17T08:00:00Z",
  updated_at: "2026-12-17T08:05:00Z",
  agents: [{ machine_id: "dev", session_id: "agy2-coord-1", title: "agy2-coord-1", agent: "agy2", linked_at: "2026-12-17T08:00:00Z" }],
};

let host: HTMLDivElement;
let root: Root;

async function settle() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
      await new Promise((r) => setTimeout(r, 0));
    });
  }
}

beforeAll(async () => {
  await import("./SwarmBoardBar");
  await import("./SwarmBoardDialog");
});

beforeEach(() => {
  openFirstScreenGate();
  closePanel();
  reset();
  Object.assign(getState(), {
    machines: [{ id: "dev", name: "dev", online: true }],
    loaded: true,
  });
  Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  closePanel();
  reset();
});

describe("Live Swarm Board full-container native entry points", () => {
  it("renders native header trigger in right-hand Workspace drawer (compact TaskPanel + embedded ChatView) with zero duplicate bar and Escape isolation", async () => {
    const swarm = makeSwarmBoard();
    const fetchMock = vi.fn((url: string) => {
      const s = String(url);
      if (s.includes("/swarm")) return Promise.resolve(jsonResponse(swarm));
      if (s.endsWith(`/todos/${taskTodo.id}`)) return Promise.resolve(jsonResponse({ todo: taskTodo }));
      if (s.includes("/todos")) return Promise.resolve(jsonResponse({ todos: [taskTodo] }));
      return Promise.resolve(jsonResponse({ items: [], to_seq: 0 }));
    });
    vi.stubGlobal("fetch", fetchMock);

    // Deliberately leave sessions[dev] empty to verify pagination-hub AGY_PATTERN / agentHint fallback too!
    await act(async () => {
      await refreshTodos();
    });

    const onCloseDrawer = vi.fn();
    await act(async () => {
      root.render(
        <SidePanelHeaderContext.Provider value={{ compact: true }}>
          <TaskPanel todoId={taskTodo.id} onClose={onCloseDrawer} />
        </SidePanelHeaderContext.Provider>,
      );
    });
    await settle();

    const compactHeader = host.querySelector<HTMLElement>('[data-panel-header="compact"]');
    expect(compactHeader).not.toBeNull();

    // Exactly one native header trigger inside compact PanelHeader, and zero full-width/inline duplicate bar
    const triggers = host.querySelectorAll<HTMLButtonElement>("[data-swarm-entry-trigger]");
    expect(triggers.length).toBe(1);
    expect(compactHeader!.contains(triggers[0]!)).toBe(true);
    expect(triggers[0]!.getAttribute("data-variant")).toBe("header");
    expect(triggers[0]!.getAttribute("data-active")).toBe("true");
    expect(triggers[0]!.getAttribute("data-state")).toBe("working");
    expect(triggers[0]!.querySelector("[data-swarm-entry-count]")?.textContent).toBe("2");
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();

    // Clicking drawer trigger opens SwarmBoardDialog
    await act(async () => {
      triggers[0]!.click();
    });
    await settle();
    expect(document.body.querySelector("[data-swarm-board-dialog]")).not.toBeNull();

    // Pressing Escape closes ONLY SwarmBoardDialog, not the parent drawer
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    await settle();
    expect(document.body.querySelector("[data-swarm-board-dialog]")).toBeNull();
    expect(onCloseDrawer).not.toHaveBeenCalled();
  });

  it("renders zero Swarm DOM in both embedded drawer and standalone ChatView when no Swarm is present", async () => {
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const s = String(url);
      if (s.includes("/swarm")) return Promise.resolve(jsonResponse(emptySwarmBoard));
      if (s.endsWith(`/todos/${taskTodo.id}`)) return Promise.resolve(jsonResponse({ todo: taskTodo }));
      if (s.includes("/todos")) return Promise.resolve(jsonResponse({ todos: [taskTodo] }));
      return Promise.resolve(jsonResponse({ items: [], to_seq: 0 }));
    }));

    await act(async () => {
      applyCompleteSessions([agySession]);
      await refreshTodos();
    });

    // 1) Embedded drawer (compact TaskPanel)
    await act(async () => {
      root.render(
        <SidePanelHeaderContext.Provider value={{ compact: true }}>
          <TaskPanel todoId={taskTodo.id} onClose={() => {}} />
        </SidePanelHeaderContext.Provider>,
      );
    });
    await settle();
    expect(host.querySelector("[data-swarm-entry-trigger]")).toBeNull();
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();

    // 2) Standalone Coding Agent page
    await act(async () => {
      root.render(<ChatView mid="dev" sid="agy2-coord-1" inPage />);
    });
    await settle();
    expect(host.querySelector("[data-swarm-entry-trigger]")).toBeNull();
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();
  });

  it("renders native header trigger inside ChatView Header on standalone Coding Agent and Persona Assistant pages without a full-width banner", async () => {
    const swarm = makeSwarmBoard({ active: false, members: [
      { name: "coordinator", role: "coordinator", state: "waiting" },
      { name: "worker-alpha", role: "worker", state: "stopped" },
    ] });
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const s = String(url);
      if (s.includes("/swarm")) return Promise.resolve(jsonResponse(swarm));
      return Promise.resolve(jsonResponse({ items: [], to_seq: 0 }));
    }));

    act(() => applyCompleteSessions([agySession, assistantSession]));

    // 1) Standalone Coding Agent page
    await act(async () => {
      root.render(<ChatView mid="dev" sid="agy2-coord-1" inPage />);
    });
    await settle();

    let header = host.querySelector<HTMLElement>("[data-chat-header]");
    let trigger = header?.querySelector<HTMLButtonElement>("[data-swarm-entry-trigger]");
    expect(header).not.toBeNull();
    expect(trigger).not.toBeNull();
    expect(trigger?.getAttribute("data-variant")).toBe("header");
    expect(trigger?.getAttribute("data-active")).toBe("false");
    expect(trigger?.getAttribute("data-state")).toBe("stopped");
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();

    // 2) Persona Assistant page
    await act(async () => {
      root.render(<ChatView mid="dev" sid="conv-swarm" assistant />);
    });
    await settle();

    header = host.querySelector<HTMLElement>("[data-chat-header]");
    trigger = header?.querySelector<HTMLButtonElement>("[data-swarm-entry-trigger]");
    expect(trigger).not.toBeNull();
    expect(trigger?.getAttribute("data-variant")).toBe("header");
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();

    await act(async () => {
      trigger!.click();
    });
    await settle();
    expect(document.body.querySelector("[data-swarm-board-dialog]")).not.toBeNull();
  });

  it("renders quiet inline fallback trigger on bare embedded ChatView without swarmInHeader and hides it when no Swarm exists", async () => {
    let present = true;
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const s = String(url);
      if (s.includes("/swarm")) return Promise.resolve(jsonResponse(present ? makeSwarmBoard() : emptySwarmBoard));
      return Promise.resolve(jsonResponse({ items: [], to_seq: 0 }));
    }));

    act(() => applyCompleteSessions([agySession]));

    await act(async () => {
      root.render(<ChatView mid="dev" sid="agy2-coord-1" embedded />);
    });
    await settle();

    const trigger = host.querySelector<HTMLButtonElement>("[data-swarm-entry-trigger]");
    expect(trigger).not.toBeNull();
    expect(trigger?.getAttribute("data-variant")).toBe("inline");

    await act(async () => {
      trigger!.click();
    });
    await settle();
    expect(document.body.querySelector("[data-swarm-board-dialog]")).not.toBeNull();

    // Re-render bare embedded with present:false -> zero DOM
    present = false;
    await act(async () => {
      root.render(<ChatView key="plain" mid="dev" sid="agy2-plain" embedded />);
    });
    await settle();
    expect(host.querySelector("[data-swarm-entry-trigger]")).toBeNull();
    expect(host.querySelector("[data-swarm-entry-bar]")).toBeNull();
  });
});
