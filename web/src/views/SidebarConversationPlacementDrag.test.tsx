// @vitest-environment jsdom
// End-to-end Web sidebar drag-and-drop and context-menu tests for moving Lark-originated
// conversations between Persona chats and Agents (#37843).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../i18n";
import { endPlacementDrag } from "../lib/conversation-placement";
import { resetDirectionNames } from "../lib/direction-names";
import { resetManagerChoice } from "../lib/manager-choice";
import { connect, flushPushes, refresh, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { agentRowMenuItems } from "./AgentRowMenu";
import { Sidebar } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (minutesAgo: number) => new Date(Date.UTC(2026, 11, 21, 12, 0) - minutesAgo * 60_000).toISOString();

const chat = (id: string, minutesAgo: number, extra: Partial<Session> = {}): Session =>
  ({
    machine_id: "hub",
    session_id: id,
    title: `Chat ${id}`,
    cwd: "/persona",
    status: "idle",
    state: "idle",
    assistant: true,
    origin: "user",
    updated_at: at(minutesAgo),
    ...extra,
  }) as Session;

class FakeSocket {
  static last: FakeSocket | null = null;
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  constructor() { FakeSocket.last = this; }
  send() {}
  close() { this.readyState = 3; }
}

const json = (body: unknown) =>
  Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));

function makeDragEvent(type: string, store: Map<string, string>): Event {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as Event & { dataTransfer: unknown };
  ev.dataTransfer = {
    effectAllowed: "all",
    dropEffect: "move",
    setData: (k: string, v: string) => store.set(k, v),
    getData: (k: string) => store.get(k) ?? "",
    get types() { return [...store.keys()]; },
  };
  return ev;
}

let host: HTMLDivElement;
let root: Root;
let sessionsList: Session[];
let placementCalls: Array<{ id: string; placement: string }>;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  endPlacementDrag();
  reset();
  resetDirectionNames();
  resetManagerChoice();
  placementCalls = [];
  sessionsList = [
    chat("main-1", 1, { title: "Main chat" }),
    chat("lark-agent-1", 2, { title: "Lark /agent thread", origin: "lark_agent", status: "working", state: "working" }),
    chat("larkx-1", 3, { title: "Lark channel thread", origin: "channel", origin_ref: "larkx" }),
    chat("user-1", 4, { title: "Ordinary web chat", origin: "user" }),
    chat("lark-in-agents", 5, { title: "Moved Lark chat", origin: "lark_agent", listed_in_agents: true, status: "working", state: "working" }),
    {
      machine_id: "hub",
      session_id: "agent-1",
      title: "Coding agent",
      cwd: "/code/app",
      status: "idle",
      state: "idle",
      assistant: false,
      updated_at: at(6),
    } as Session,
  ];

  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("fetch", vi.fn((input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const match = /\/api\/v1\/assistant\/conversations\/([^/]+)\/placement/.exec(url);
    if (match && init?.method === "PUT") {
      const id = decodeURIComponent(match[1]!);
      const body = JSON.parse(String(init.body)) as { placement: string };
      placementCalls.push({ id, placement: body.placement });
      const listed = body.placement === "agents";
      sessionsList = sessionsList.map((s) =>
        s.session_id === id ? { ...s, listed_in_agents: listed || undefined } : s,
      );
      return json({ conversation_id: id, placement: body.placement, listed_in_agents: listed, changed: true });
    }
    if (url.includes("/api/v1/agents/display-settings")) return json({ grouping: "state", configured: true });
    if (url.includes("/api/v1/assistant/directions/tree")) return json({ directions: [] });
    if (url.includes("/api/v1/assistant")) {
      return json({
        main: "main-1",
        machine_id: "hub",
        leaders: [],
        conversations: sessionsList.filter((s) => s.assistant),
      });
    }
    if (url.includes("/api/v1/sessions")) return json({ sessions: sessionsList });
    if (url.includes("/api/v1/machines")) return json({ machines: [{ id: "hub", name: "Hub", online: true }] });
    if (url.includes("/api/v1/todos")) return json({ todos: [] });
    return json({});
  }));

  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => { root.unmount(); });
  host.remove();
  endPlacementDrag();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function mountSidebar() {
  connect();
  FakeSocket.last?.onopen?.();
  FakeSocket.last?.onmessage?.({ data: JSON.stringify({ type: "hello", features: [] }) });
  await refresh();
  flushPushes();
  await act(async () => {
    root.render(
      <Sidebar
        route={{ name: "persona" }}
        active
        onNewAgent={() => {}}
        onSearch={() => {}}
      />,
    );
  });
  await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
}

describe("Sidebar Lark conversation drag-and-drop placement", () => {
  it("drags an eligible Lark conversation from Persona chats into Agents and drags a moved row back", async () => {
    await mountSidebar();

    const chatsZone = host.querySelector<HTMLElement>("[data-sidebar-chats-dropzone]")!;
    const agentsZone = host.querySelector<HTMLElement>("[data-sidebar-agents-dropzone]")!;
    expect(chatsZone).toBeTruthy();
    expect(agentsZone).toBeTruthy();

    // Only Lark-originated rows under Persona chats are marked draggable to Agents.
    const larkRow = chatsZone.querySelector<HTMLAnchorElement>('a[href="/persona/lark-agent-1"]')!;
    const larkxRow = chatsZone.querySelector<HTMLAnchorElement>('a[href="/persona/larkx-1"]')!;
    const userRow = chatsZone.querySelector<HTMLAnchorElement>('a[href="/persona/user-1"]')!;
    expect(larkRow.dataset.placementDrag).toBe("chats");
    expect(larkxRow.dataset.placementDrag).toBe("chats");
    expect(userRow.dataset.placementDrag).toBeUndefined();

    // Already-moved Lark row appears in Agents and still links to /persona/<id>.
    const agentHrefs = [...agentsZone.querySelectorAll<HTMLAnchorElement>("a")].map((a) => a.getAttribute("href"));
    expect(agentHrefs).toContain("/persona/lark-in-agents");
    const movedRow = agentsZone.querySelector<HTMLAnchorElement>('a[href="/persona/lark-in-agents"]')!;
    expect(movedRow.dataset.placementDrag).toBe("agents");
    expect(chatsZone.querySelector('a[href="/persona/lark-in-agents"]')).toBeNull();

    // Drag lark-agent-1 onto Agents dropzone.
    const dt1 = new Map<string, string>();
    await act(async () => {
      larkRow.dispatchEvent(makeDragEvent("dragstart", dt1));
    });
    expect(agentsZone.querySelector('[data-placement-drop-hint="agents"]')).toBeTruthy();
    await act(async () => {
      agentsZone.dispatchEvent(makeDragEvent("dragover", dt1));
    });
    expect(agentsZone.dataset.placementOver).toBe("true");
    await act(async () => {
      agentsZone.dispatchEvent(makeDragEvent("drop", dt1));
      await new Promise((r) => setTimeout(r, 20));
    });

    expect(placementCalls).toContainEqual({ id: "lark-agent-1", placement: "agents" });
    expect(chatsZone.querySelector('a[href="/persona/lark-agent-1"]')).toBeNull();
    expect(agentsZone.querySelector('a[href="/persona/lark-agent-1"]')).toBeTruthy();

    // Drag lark-in-agents from Agents back onto Persona chats dropzone.
    const dt2 = new Map<string, string>();
    await act(async () => {
      movedRow.dispatchEvent(makeDragEvent("dragstart", dt2));
    });
    expect(chatsZone.querySelector('[data-placement-drop-hint="chats"]')).toBeTruthy();
    await act(async () => {
      chatsZone.dispatchEvent(makeDragEvent("dragover", dt2));
      chatsZone.dispatchEvent(makeDragEvent("drop", dt2));
      await new Promise((r) => setTimeout(r, 20));
    });

    expect(placementCalls).toContainEqual({ id: "lark-in-agents", placement: "chats" });
    expect(chatsZone.querySelector('a[href="/persona/lark-in-agents"]')).toBeTruthy();
    expect(agentsZone.querySelector('a[href="/persona/lark-in-agents"]')).toBeNull();
  });

  it("exposes Move back to Persona chats in AgentRowMenu only for moved Lark conversations", () => {
    const movedLark = chat("lark-in-agents", 1, { origin: "lark_agent", listed_in_agents: true });
    const agentItems = agentRowMenuItems(movedLark, {
      pinned: false,
      muted: false,
      features: [],
      onRename: () => {},
      onDelete: () => {},
    });
    expect(agentItems.some((it) => it.key === "persona" && it.label === t("agentmenus.move_to_persona_chats"))).toBe(true);
    expect(agentItems.some((it) => it.label === t("agentmenus.hand_to_persona"))).toBe(false);

    const regularAgent: Session = {
      machine_id: "hub",
      session_id: "agent-1",
      title: "Coding agent",
      cwd: "/code/app",
      status: "idle",
      state: "idle",
      assistant: false,
    };
    const regularItems = agentRowMenuItems(regularAgent, {
      pinned: false,
      muted: false,
      features: [],
      onRename: () => {},
      onDelete: () => {},
    });
    expect(regularItems.some((it) => it.label === t("agentmenus.move_to_persona_chats"))).toBe(false);
    expect(regularItems.some((it) => it.key === "persona" && it.label === t("agentmenus.hand_to_persona"))).toBe(true);
  });
});
