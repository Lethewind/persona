// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { endPlacementDrag, startPlacementDrag } from "./conversation-placement";
import { setLook } from "./looks";
import { DEFAULT_SIDEBAR_AGENTS, type ProjectedSidebarAgents } from "./sidebar-agents-placement";
import {
  getAlwaysShowSidebarAgents,
  setAlwaysShowSidebarAgents,
  useEffectiveSidebarAgentsPlacement,
} from "./sidebar-agents-visibility";
import { getState, reset } from "./store";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let latest: ProjectedSidebarAgents;

function Probe({ placement, gateAdd = false }: { placement: ProjectedSidebarAgents; gateAdd?: boolean }) {
  latest = useEffectiveSidebarAgentsPlacement(placement, gateAdd);
  return null;
}

function renderProbe(placement: ProjectedSidebarAgents = DEFAULT_SIDEBAR_AGENTS, gateAdd = false) {
  act(() => {
    root.render(<Probe placement={placement} gateAdd={gateAdd} />);
  });
  return latest;
}

beforeEach(() => {
  localStorage.clear();
  endPlacementDrag();
  reset();
  setLook("sidebar_view", "full");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  endPlacementDrag();
  localStorage.clear();
  reset();
});

describe("sidebar-agents-visibility", () => {
  it("hides the Agents section by default even when sessionCounts.total, sessions, launches, or pins exist", () => {
    expect(getAlwaysShowSidebarAgents()).toBe(false);
    Object.assign(getState(), {
      loaded: true,
      sessionCounts: { total: 12, state: { idle: 12 }, machine: {}, project: {}, group: {} },
      sessions: {
        m1: [{ machine_id: "m1", session_id: "agent-1", title: "Background worker", cwd: "/work", status: "working", state: "working" }],
      },
      launches: {
        "launch-1": { id: "launch-1", machineId: "m1", cwd: "/work", launcher: "claude", text: "Task", attachments: [], phase: "starting" },
      },
      pins: { sessions: ["m1/agent-1"], spaces: [], directories: [] },
    });

    const normal = renderProbe(DEFAULT_SIDEBAR_AGENTS);
    expect(normal.showSection).toBe(false);
    expect(normal.showAdd).toBe(true);

    const rail = renderProbe(DEFAULT_SIDEBAR_AGENTS, true);
    expect(rail.showSection).toBe(false);
    expect(rail.showAdd).toBe(false);
  });

  it("reveals the Agents section when the Settings switch is enabled", () => {
    renderProbe(DEFAULT_SIDEBAR_AGENTS, true);
    expect(latest.showSection).toBe(false);
    expect(latest.showAdd).toBe(false);

    act(() => setAlwaysShowSidebarAgents(true));
    expect(latest.showSection).toBe(true);
    expect(latest.showAdd).toBe(true);
  });

  it("reveals the Agents section when explicitly pinned in Interface Layout, and keeps hidden override authoritative", () => {
    expect(renderProbe({ ...DEFAULT_SIDEBAR_AGENTS, explicitPinned: true }).showSection).toBe(true);

    act(() => setAlwaysShowSidebarAgents(true));
    expect(renderProbe({ ...DEFAULT_SIDEBAR_AGENTS, showSection: false, explicitPinned: true }).showSection).toBe(false);
  });

  it("reveals the Agents section in Agents-only sidebar look or while dragging a chat to Agents", () => {
    renderProbe(DEFAULT_SIDEBAR_AGENTS);
    expect(latest.showSection).toBe(false);

    act(() => setLook("sidebar_view", "agents"));
    expect(latest.showSection).toBe(true);

    act(() => setLook("sidebar_view", "full"));
    expect(latest.showSection).toBe(false);

    act(() => startPlacementDrag({ sid: "c1", mid: "m1", from: "chats" }));
    expect(latest.showSection).toBe(true);

    act(() => endPlacementDrag());
    expect(latest.showSection).toBe(false);
  });
});
