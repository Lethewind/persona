// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
} from "../lib/ui-placements-wire";

const testEnv = vi.hoisted(() => ({
  narrow: false,
  placements: undefined as PublicPlacements | undefined,
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    get matches() { return query === "(max-width: 1023px)" && testEnv.narrow; },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../lib/ui-placements-client", async (original) => {
  const real = await original<typeof import("../lib/ui-placements-client")>();
  return {
    ...real,
    usePublicUIPlacements: () => testEnv.placements ?? real.usePublicUIPlacements(),
    usePublicUIPlacementsReadOnly: () => (testEnv.placements ? undefined : real.usePublicUIPlacementsReadOnly()),
  };
});

import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { getState, patchAssistant, refreshAssistant, reset, upsertSession } from "../lib/store";
import { sidebarDerivedNav, writeSidebarDerivedNav } from "../lib/labs";
import { clearSidebarLocate, locateInSidebar } from "../lib/sidebar-api";
import { resetSidebarTimeSort, setSidebarTimeSort } from "../lib/sidebar-time-sort";
import { t } from "../i18n";
import type { AssistantInfo, Session } from "../lib/types";
import { Icon } from "../ui/icons";
import { POPOVER_POINTER_LEAVE_MS } from "./assistant/usePopoverPointerLeave";
import { NAV_CONVERSATION_VIEW_ALL, SIDEBAR_CONVERSATIONS_REGION } from "./sidebar-placements";
import { Sidebar } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function flush() {
  return act(async () => {
    await vi.dynamicImportSettled();
  });
}

describe("Sidebar Labs gating (sidebar-derived-nav)", () => {
  let host: HTMLDivElement;
  let root: Root;
  let sidebar: { unarchived_chat_count: number } | null | undefined;
  let profile: Partial<AssistantInfo>;
  let conv: Session;

  beforeEach(() => {
    sidebar = undefined;
    localStorage.clear();
    reset();
    profile = {};
    conv = {
      machine_id: "m1",
      manager: "assistant",
      session_id: "c1",
      title: "Main discussion",
      assistant: true,
      cwd: "",
      status: "idle",
      state: "idle",
      updated_at: "2026-12-06T06:00:00Z",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "c1", name: "Assistant", conversations: [conv], sidebar, ...profile }
          : path === "/api/v1/machines"
            ? { machines: [{ id: "m1", name: "Hub", online: true }] }
            : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );
    upsertSession(conv);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    clearSidebarLocate();
    resetSidebarTimeSort();
    host.remove();
    vi.unstubAllGlobals();
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
  });

  it.each([undefined, null, { unarchived_chat_count: 42 }, { unarchived_chat_count: 0 }])("shows the hub total in derived navigation: %j", async (value) => {
    sidebar = value;
    await refreshAssistant();
    writeSidebarDerivedNav(true);
    await act(async () => { root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />); });
    await flush();
    const count = value?.unarchived_chat_count ?? 1;
    expect([...host.querySelectorAll("span[title]")].some((el) => el.textContent === String(count))).toBe(true);
  });

  it("keeps spawned directions in Mine and shows pinned chats only once with orthogonal pins", async () => {
    const chat = (id: string, origin = "spawned"): Session => ({ ...conv, session_id: id, title: id, origin, state: "unread" });
    profile = {
      sidebar_derived_nav: true,
      conversation_pins_orthogonal: true,
      leaders: ["lead", "scheduled-lead", "pinned-lead"],
      pinned_conversations: ["pinned-lead", "pinned-chat"].map((conversation_id) => ({ conversation_id, machine_id: "m1" })),
      conversations: [conv, chat("lead"), chat("scheduled-lead", "task"), chat("pinned-lead"), chat("pinned-chat"), chat("child")],
    };
    await refreshAssistant();
    await act(async () => { root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />); });
    await flush();

    const panel = host.querySelector("[data-sidebar-chats-panel]")!;
    const rows = () => [...panel.querySelectorAll('a[href^="/persona/"]')].map((a) => a.getAttribute("href")).sort();
    expect(rows()).toEqual(["/persona/lead", "/persona/pinned-chat", "/persona/pinned-lead", "/persona/scheduled-lead"]);
    expect(panel.querySelectorAll('[data-ui-placement="core/navigation.conversation-pinned-section"] a[href^="/persona/"]')).toHaveLength(2);
    expect(host.querySelector('[data-primary-tab="chats"]')?.textContent).toBe(t("sidebar.camp_chats") + "5");
    expect(panel.querySelector('[data-chat-sub-tab="tasks"] span')?.textContent).toBe("1");

    await act(async () => { locateInSidebar({ key: "j:child" }); });
    expect(rows()).toEqual(["/persona/child"]);
    await act(async () => { locateInSidebar({ key: "j:lead" }); });
    expect(panel.querySelector('[data-chat-sub-tab="mine"]')?.getAttribute("aria-checked")).toBe("true");
    expect(panel.querySelector('a[href="/persona/lead"]')).not.toBeNull();
  });

  it("lists automatic chats under Scheduled and keeps spawned continuations separate", async () => {
    const origins = ["spawned", "task", "inbox", "lark_agent", "extension", "unknown"];
    profile = {
      sidebar_derived_nav: true,
      conversation_pins_orthogonal: true,
      leaders: ["continued"],
      conversations: [
        conv,
        ...origins.map((origin) => ({ ...conv, session_id: origin, title: origin, origin })),
        { ...conv, session_id: "continued", origin: "spawned", continued_from: "old" },
        { ...conv, session_id: "archived", origin: "spawned", archived: true },
        { ...conv, session_id: "aside", origin: "aside" },
      ],
    };
    await refreshAssistant();
    await act(async () => { root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />); });
    await flush();

    const panel = host.querySelector("[data-sidebar-chats-panel]")!;
    await act(async () => { panel.querySelector<HTMLButtonElement>('[data-chat-sub-tab="tasks"]')!.click(); });
    expect(panel.querySelectorAll('a[href^="/persona/"]')).toHaveLength(origins.length);
    for (const id of origins) expect(panel.querySelector(`a[href="/persona/${id}"]`)).not.toBeNull();
    await act(async () => { locateInSidebar({ key: "j:continued" }); });
    expect(panel.querySelector('a[href="/persona/continued"]')).not.toBeNull();
    expect(panel.querySelector('[data-chat-sub-tab="continuations"]')?.getAttribute("aria-checked")).toBe("true");
  });

  it("keeps a spawned direction in Recent when switching between time and manual order", async () => {
    profile = {
      sidebar_derived_nav: true,
      conversation_pins_orthogonal: true,
      leaders: ["lead"],
      conversation_order: ["older", "lead"],
      conversations: [
        conv,
        { ...conv, session_id: "older", origin: "user" },
        { ...conv, session_id: "lead", origin: "spawned", updated_at: "2026-12-07T06:00:00Z" },
      ],
    };
    setSidebarTimeSort("hour");
    await refreshAssistant();
    await act(async () => { root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />); });
    await flush();

    const recent = host.querySelector('[data-ui-placement="core/navigation.conversation-recent-section"]')!;
    const order = () => [...recent.querySelectorAll('a[href^="/persona/"]')].map((a) => a.getAttribute("href"));
    expect(order()).toEqual(["/persona/lead", "/persona/older"]);
    expect(recent.querySelector("[data-arrange-row]")).toBeNull();

    act(() => { setSidebarTimeSort("off"); });
    await flush();
    expect(order()).toEqual(["/persona/older", "/persona/lead"]);
    expect(recent.querySelectorAll("[data-arrange-row]")).toHaveLength(1);
  });

  it("defaults to off and toggles cleanly between classic Sidebar and 3-tab SidebarDerived", async () => {
    await refreshAssistant();
    expect(sidebarDerivedNav()).toBe(false);

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);

    await act(async () => {
      writeSidebarDerivedNav(true);
    });
    await flush();

    const tabs = [...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) =>
      el.getAttribute("data-primary-tab"),
    );
    expect(tabs).toEqual(["chats", "dispatched", "local"]);

    await act(async () => {
      writeSidebarDerivedNav(false);
    });
    await flush();

    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);
  });

  it("follows assistant.sidebar_derived_nav from the server over stale localStorage", async () => {
    await refreshAssistant();
    writeSidebarDerivedNav(true);

    await act(async () => {
      patchAssistant({ sidebar_derived_nav: false });
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();
    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);

    await act(async () => {
      patchAssistant({ sidebar_derived_nav: true });
    });
    await flush();
    expect([...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) => el.getAttribute("data-primary-tab"))).toEqual([
      "chats", "dispatched", "local",
    ]);

    await act(async () => {
      patchAssistant({ sidebar_derived_nav: false });
    });
    await flush();
    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);
  });

  it("constrains horizontal overflow on [data-sidebar-scroller] and keeps coarse-pointer new-chat action with the default + icon within scroller bounds (#32047)", async () => {
    await refreshAssistant();
    writeSidebarDerivedNav(true);
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const scroller = host.querySelector<HTMLElement>("[data-sidebar-scroller]")!;
    expect(scroller.className).toMatch(/\boverflow-x-hidden\b/);
    expect(scroller.className).toMatch(/\boverflow-y-auto\b/);

    const newChat = host.querySelector<HTMLAnchorElement>('[data-ui-placement="core/navigation.conversation-create"]')!;
    expect(newChat.tagName).toBe("A");
    expect(newChat.getAttribute("href")).toBe("/persona/new");
    expect(newChat.getAttribute("aria-label")).toBe(t("sidebar.new_chat"));
    expect(newChat.className).toContain("[@media(pointer:coarse)]:size-11");

    const refBox = document.createElement("div");
    const refRoot = createRoot(refBox);
    act(() => refRoot.render(<Icon name="plus" size={12} stroke={2} />));
    const expectedSvg = refBox.querySelector("svg")!;
    const actualSvg = newChat.querySelector("svg")!;
    expect(actualSvg.innerHTML).toBe(expectedSvg.innerHTML);
    expect(actualSvg.getAttribute("width")).toBe(expectedSvg.getAttribute("width"));
    expect(actualSvg.getAttribute("height")).toBe(expectedSvg.getAttribute("height"));
    expect(actualSvg.getAttribute("stroke-width")).toBe(expectedSvg.getAttribute("stroke-width"));
    act(() => refRoot.unmount());
  });

  it("defers CompleteSessions (summary=0) while primaryTab is chats and enables it on dispatched", async () => {
    getState().features = ["sessions_list"];
    localStorage.setItem("persona.sidebarPrimaryTab", "chats");
    await refreshAssistant();
    writeSidebarDerivedNav(true);

    const fetchMock = globalThis.fetch as ReturnType<typeof vi.fn>;
    fetchMock.mockClear();

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const fullCallsOnChats = fetchMock.mock.calls.filter(([u]) => String(u).includes("summary=0"));
    expect(fullCallsOnChats.length).toBe(0);

    const dispatchedTab = host.querySelector<HTMLButtonElement>('[data-primary-tab="dispatched"]');
    expect(dispatchedTab).not.toBeNull();
    await act(async () => {
      dispatchedTab?.click();
    });
    await flush();

    const fullCallsOnDispatched = fetchMock.mock.calls.filter(([u]) => String(u).includes("summary=0"));
    expect(fullCallsOnDispatched.length).toBeGreaterThan(0);
  });
});

describe("SidebarDerived pinned directions and expansion", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
    history.replaceState(null, "", "/persona/lead-1");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
  });

  const settle = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await vi.dynamicImportSettled();
        await Promise.resolve();
      });
    }
  };

  it("preserves the pinned directions section and expands inline to reveal tasks and launched agents", async () => {
    const conv = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
      machine_id: "m1",
      manager: "assistant",
      session_id,
      title,
      assistant: true,
      origin: "user",
      cwd: "",
      status: "idle",
      state: "idle",
      updated_at: "2026-12-10T09:00:00Z",
      ...extra,
    });
    const tree: DirectionTree = {
      directions: [
        {
          id: "lead-1",
          name: "Asset Allocation",
          counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
          running: true,
          tasks: [
            {
              id: "todo-1",
              title: "Rebalance ETFs",
              state: "working",
              agents: [
                {
                  machine_id: "mac",
                  session_id: "agent-1",
                  title: "Portfolio worker",
                  state: "working",
                  children: [
                    { machine_id: "mac", session_id: "agent-2", title: "Sub analyst", state: "idle" },
                  ],
                },
              ],
            },
          ],
        },
        {
          id: "lead-cont",
          name: "Pinned Continuation",
          counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
          running: false,
          tasks: [],
        },
        {
          id: "lead-ext",
          name: "External Worker Lead",
          counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
          running: false,
          external: true,
          machine_id: "mac",
          session_id: "ext-agent-1",
          tasks: [],
        },
      ],
    };

    const conversations = [
      conv("main", "Main"),
      conv("lead-1", "Asset Allocation"),
      conv("lead-cont", "Old continuation", { continued_from: "old-main" }),
      conv("recent-1", "Ordinary Recent Chat", { updated_at: "2026-12-10T08:00:00Z" }),
    ];

    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? {
            machine_id: "m1",
            main: "main",
            name: "Assistant",
            leaders: ["lead-1", "lead-cont", "lead-ext"],
            conversations,
          }
          : path === "/api/v1/assistant/directions/tree"
            ? tree
            : path === "/api/v1/assistant/leaders"
              ? {
                leaders: [
                  { id: "lead-1", name: "Asset Allocation" },
                  { id: "lead-cont", name: "Pinned Continuation" },
                  { id: "lead-ext", name: "External Worker Lead", external: true, machine_id: "mac", session_id: "ext-agent-1" },
                ],
              }
              : path === "/api/v1/machines"
                ? { machines: [{ id: "m1", name: "Hub", online: true }, { id: "mac", name: "Mac", online: true }] }
                : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );

    localStorage.setItem("persona.sidebarPrimaryTab", "chats");
    await refreshAssistant();
    writeSidebarDerivedNav(true);

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona", sid: "lead-1" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();

    const chatsPanel = host.querySelector<HTMLElement>("[data-sidebar-chats-panel]")!;
    expect(chatsPanel).not.toBeNull();
    expect(chatsPanel.textContent).toContain(t("sidebar.directions"));
    expect(chatsPanel.textContent).toContain(t("sidebar.recent_chats"));

    // All pinned directions (including continuation and external direction) remain in Pinned, not flattened or dropped.
    const pinnedIds = [...chatsPanel.querySelectorAll<HTMLElement>("[data-direction]")].map((el) => el.dataset.direction);
    expect(pinnedIds).toEqual(["lead-1", "lead-cont", "lead-ext"]);
    expect(chatsPanel.querySelector('[data-direction="lead-ext"] a[href="/s/mac/ext-agent-1"]')).not.toBeNull();
    // Pinned continuation stays under Mine -> Pinned rather than spawning a Continuations tab.
    expect(chatsPanel.querySelector('[data-chat-sub-tab="continuations"]')).toBeNull();

    // Disclosure button on the pinned direction expands inline to show tasks and launched agents without opening popover.
    const dir = chatsPanel.querySelector<HTMLElement>('[data-direction="lead-1"]')!;
    const expandBtn = dir.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(expandBtn.getAttribute("aria-expanded")).toBe("false");
    expect(dir.querySelector('a[href^="/todos?id="]')).toBeNull();

    act(() => {
      expandBtn.click();
    });
    await settle();

    expect(expandBtn.getAttribute("aria-expanded")).toBe("true");
    expect(dir.querySelector('a[href="/todos?id=todo-1"]')).not.toBeNull();
    expect(document.body.querySelector('[aria-haspopup="dialog"][aria-expanded="true"]')).toBeNull();

    const taskExpandBtn = dir.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidebar.task_agents", { name: "Rebalance ETFs" })}"]`)!;
    act(() => {
      taskExpandBtn.click();
    });
    await settle();

    expect(dir.querySelector('a[href="/s/mac/agent-1"]')?.textContent).toContain("Portfolio worker");
    expect(dir.querySelector('a[href="/s/mac/agent-2"]')?.textContent).toContain("Sub analyst");

    // Clicking the pinned conversation row link itself still toggles DerivedChatsPopover on desktop.
    const convLink = dir.querySelector<HTMLAnchorElement>('a[href="/persona/lead-1"]')!;
    act(() => {
      convLink.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 }));
    });
    await settle();
    expect(convLink.getAttribute("aria-expanded")).toBe("true");
  });

  it("auto-closes Main Chat and pinned direction popovers on mouse pointer leave in SidebarDerived while keeping classic Sidebar unchanged", async () => {
    const conv = (session_id: string, title: string): Session => ({
      machine_id: "m1",
      manager: "assistant",
      session_id,
      title,
      assistant: true,
      origin: "user",
      cwd: "",
      status: "idle",
      state: "idle",
      updated_at: "2026-12-10T09:00:00Z",
    });
    const conversations = [
      conv("main", "Main"),
      conv("lead-1", "Asset Allocation"),
      conv("recent-1", "Ordinary Recent Chat"),
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "main", name: "Assistant", leaders: ["lead-1"], conversations }
          : path === "/api/v1/machines"
            ? { machines: [{ id: "m1", name: "Hub", online: true }] }
            : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );

    localStorage.setItem("persona.sidebarPrimaryTab", "chats");
    await refreshAssistant();
    writeSidebarDerivedNav(true);

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();

    vi.useFakeTimers();
    try {
      const mouseClick = (el: HTMLElement) => {
        act(() => {
          el.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "mouse" }));
          el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 }));
        });
      };

      // 1. Main Chat AllChatsPopover in SidebarDerived: mouse leave from row closes after debounce.
      const mainRow = host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;
      expect(mainRow).not.toBeNull();
      mouseClick(mainRow);
      await settle();
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();

      act(() => { mainRow.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS); });
      expect(document.body.querySelector("[data-all-chats]")).toBeNull();

      // Re-open Main Chat via keyboard (detail === 0): stray outside pointermove must NOT close it.
      act(() => {
        mainRow.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 0 }));
      });
      await settle();
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();
      act(() => { document.body.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();

      // Re-clicking Main Chat still toggles it closed.
      mouseClick(mainRow);
      expect(document.body.querySelector("[data-all-chats]")).toBeNull();

      // 2. Pinned direction DerivedChatsPopover in SidebarDerived: bridges gap into panel, closes after leaving panel.
      const leadLink = host.querySelector<HTMLAnchorElement>('a[href="/persona/lead-1"]')!;
      expect(leadLink).not.toBeNull();
      mouseClick(leadLink);
      await settle();
      const derivedPanel = document.body.querySelector<HTMLElement>("[data-derived-chats]")!;
      expect(derivedPanel).not.toBeNull();

      act(() => { leadLink.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(80); });
      act(() => { derivedPanel.dispatchEvent(new PointerEvent("pointerenter", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(document.body.querySelector("[data-derived-chats]")).not.toBeNull();

      act(() => { derivedPanel.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS); });
      expect(document.body.querySelector("[data-derived-chats]")).toBeNull();

      // 3. Classic Sidebar (Labs off): AllChatsPopover does NOT close on mouse pointer leave.
      await act(async () => { writeSidebarDerivedNav(false); });
      await settle();
      const viewAll = host.querySelector<HTMLAnchorElement>('[data-ui-placement="core/navigation.conversation-view-all"]')!;
      expect(viewAll).not.toBeNull();
      mouseClick(viewAll);
      await settle();
      const classicPopover = document.body.querySelector<HTMLElement>("[data-all-chats]")!;
      expect(classicPopover).not.toBeNull();

      act(() => { viewAll.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { classicPopover.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("SidebarDerived click-popover preference", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
    history.replaceState(null, "", "/persona");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
  });

  const settle = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await vi.dynamicImportSettled();
        await Promise.resolve();
      });
    }
  };

  const mountWithDerivedChild = async (popoverChoice: string | null) => {
    const conv = (session_id: string, title: string): Session => ({
      machine_id: "m1",
      manager: "assistant",
      session_id,
      title,
      assistant: true,
      origin: "user",
      cwd: "",
      status: "idle",
      state: "idle",
      updated_at: "2026-12-10T09:00:00Z",
    });
    const conversations = [conv("main", "Main"), conv("c1", "Discuss launches")];
    const child: Session = {
      machine_id: "m1",
      session_id: "agent-1",
      title: "Launch worker",
      parent_session_id: "c1",
      cwd: "",
      status: "working",
      state: "working",
      updated_at: "2026-12-10T09:05:00Z",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "main", name: "Assistant", conversations }
          : path === "/api/v1/machines"
            ? { machines: [{ id: "m1", name: "Hub", online: true }] }
            : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );
    await refreshAssistant();
    upsertSession(child);
    writeSidebarDerivedNav(true);
    if (popoverChoice !== null) localStorage.setItem("persona.labs.sidebar_derived_click_popover", popoverChoice);
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();
    return host.querySelector<HTMLAnchorElement>('a[href="/persona/c1"]')!;
  };

  const plainClick = (el: HTMLElement) => {
    act(() => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 }));
    });
  };

  it("keeps the default: a plain row click opens the derived popover", async () => {
    const link = await mountWithDerivedChild(null);
    expect(link.getAttribute("aria-haspopup")).toBe("dialog");
    plainClick(link);
    await settle();
    expect(link.getAttribute("aria-expanded")).toBe("true");
    expect(document.body.querySelector("[data-derived-chats]")).not.toBeNull();
  });

  it("when click-popover is off, a plain row click only navigates and the count entry opens the popover", async () => {
    const link = await mountWithDerivedChild("0");
    expect(link.getAttribute("aria-haspopup")).toBeNull();
    plainClick(link);
    await settle();
    expect(link.getAttribute("aria-expanded")).toBeNull();
    expect(document.body.querySelector("[data-derived-chats]")).toBeNull();

    const entry = link.querySelector<HTMLElement>("[data-derived-open]")!;
    expect(entry).not.toBeNull();
    expect(entry.getAttribute("role")).toBe("button");
    expect(entry.getAttribute("tabindex")).toBe("0");
    expect(entry.textContent).toContain("1");

    plainClick(entry);
    await settle();
    expect(document.body.querySelector("[data-derived-chats]")).not.toBeNull();
  });

  it("opens the popover from the count entry with the keyboard when click-popover is off", async () => {
    const link = await mountWithDerivedChild("0");
    const entry = link.querySelector<HTMLElement>("[data-derived-open]")!;
    await act(async () => {
      entry.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await settle();
    expect(document.body.querySelector("[data-derived-chats]")).not.toBeNull();
  });
});

describe("SidebarDerived View all chats footer", () => {
  let host: HTMLDivElement;
  let root: Root;

  const makeViewAllPlacements = (visibility: "pinned" | "hidden"): PublicPlacements => {
    const bucket: UIPlacementBucket = {
      scope: uIPlacementScope("global"),
      region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
      limit: 5,
      entries: [
        { id: uIPlacementID(NAV_CONVERSATION_VIEW_ALL), visibility: "pinned", binding: { hosts: ["web"] } },
      ],
    };
    const overrides: UIPlacementBucket[] = visibility === "hidden"
      ? [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
        entries: [{ id: uIPlacementID(NAV_CONVERSATION_VIEW_ALL), visibility: "hidden" }],
      }]
      : [];
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: uIPlacementManagerID("default") },
        revision: uIPlacementRevision("rev-1"),
        baseline: [bucket],
        overrides,
      },
      recommendation: {
        digest: "digest-1",
        baseline: [bucket],
      },
    };
  };

  const conv = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
    machine_id: "m1",
    manager: "assistant",
    session_id,
    title,
    assistant: true,
    origin: "user",
    cwd: "",
    status: "idle",
    state: "idle",
    updated_at: "2026-12-10T09:00:00Z",
    ...extra,
  });

  const settle = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await vi.dynamicImportSettled();
        await Promise.resolve();
      });
    }
  };

  const mountDerived = async (opts?: {
    conversations?: Session[];
    unarchivedCount?: number;
    onNavigate?: () => void;
    route?: Parameters<typeof Sidebar>[0]["route"];
    classic?: boolean;
  }) => {
    const conversations = opts?.conversations ?? [
      conv("main", "Main"),
      conv("recent-1", "Recent chat"),
      conv("cont-1", "Continued chat", { continued_from: "old-main" }),
      conv("task-1", "Scheduled check", { origin: "task" }),
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? {
            machine_id: "m1",
            main: "main",
            name: "Assistant",
            conversations,
            sidebar: opts?.unarchivedCount !== undefined ? { unarchived_chat_count: opts.unarchivedCount } : undefined,
          }
          : path === "/api/v1/machines"
            ? { machines: [{ id: "m1", name: "Hub", online: true }] }
            : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );
    localStorage.setItem("persona.sidebarPrimaryTab", "chats");
    await refreshAssistant();
    writeSidebarDerivedNav(!opts?.classic);
    const route = opts?.route ?? { name: "persona" as const };
    await act(async () => {
      root.render(<Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} onNavigate={opts?.onNavigate} />);
    });
    await settle();
  };

  beforeEach(() => {
    testEnv.narrow = false;
    testEnv.placements = undefined;
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
    history.replaceState(null, "", "/persona");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    testEnv.narrow = false;
    testEnv.placements = undefined;
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    localStorage.clear();
    reset();
    resetDirectionNames();
    resetDirectionTree();
  });

  it.each([
    { classic: true, ordinary: false },
    { classic: true, ordinary: true },
    { classic: false, ordinary: false },
    { classic: false, ordinary: true },
  ])("lists every chat the View all chats count includes, the main chat once and first: %j", async ({ classic, ordinary }) => {
    const conversations = [
      conv("main", "Main", { updated_at: "2026-12-09T09:00:00Z" }),
      ...(ordinary ? [conv("notes", "Project notes")] : []),
    ];
    await mountDerived({ classic, conversations, unarchivedCount: conversations.length });
    const viewAll = host.querySelector<HTMLAnchorElement>(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)!;
    expect(viewAll.textContent).toContain(String(conversations.length));
    act(() => { viewAll.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 })); });
    await settle();

    const titles = [...document.body.querySelectorAll('[data-all-chats] [role="option"] .truncate')].map((el) => el.textContent);
    expect(titles).toEqual([t("sidebar.main_chat"), ...(ordinary ? ["Project notes"] : [])]);
  });

  it("renders View all chats with unarchived count across chat sub-tabs and when Mine is empty", async () => {
    await mountDerived({ unarchivedCount: 42 });

    const findFooter = () =>
      host.querySelector<HTMLAnchorElement>(`[data-sidebar-chats-panel] [data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`);

    const footer = findFooter()!;
    expect(footer).not.toBeNull();
    expect(footer.getAttribute("href")).toBe("/history");
    expect(footer.textContent).toContain(t("sidebar.view_all_chats"));
    const count = footer.querySelector<HTMLElement>(`span[title="${t("sidebar.unarchived_chat_count", { count: 42 })}"]`);
    expect(count?.querySelector('[aria-hidden]')?.textContent).toBe("42");

    // Stays visible on Continuations and Scheduled/Derived sub-tabs.
    for (const subTab of ["continuations", "tasks"] as const) {
      const btn = host.querySelector<HTMLButtonElement>(`[data-chat-sub-tab="${subTab}"]`)!;
      expect(btn).not.toBeNull();
      act(() => btn.click());
      await settle();
      expect(findFooter()).not.toBeNull();
    }

    // Stays visible even when Mine has no rows at all.
    await mountDerived({ conversations: [conv("main", "Main")], unarchivedCount: 0 });
    const emptyFooter = findFooter()!;
    expect(emptyFooter).not.toBeNull();
    expect(
      emptyFooter
        .querySelector<HTMLElement>(`span[title="${t("sidebar.unarchived_chat_count", { count: 0 })}"]`)
        ?.querySelector('[aria-hidden]')?.textContent,
    ).toBe("0");
  });

  it("hides View all chats and closes its popover when UI Layout hides NAV_CONVERSATION_VIEW_ALL", async () => {
    testEnv.placements = makeViewAllPlacements("pinned");
    await mountDerived({ unarchivedCount: 12 });

    const footer = host.querySelector<HTMLAnchorElement>(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)!;
    expect(footer).not.toBeNull();
    act(() => {
      footer.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 }));
    });
    await settle();
    expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();

    testEnv.placements = makeViewAllPlacements("hidden");
    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await settle();

    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)).toBeNull();
    expect(document.body.querySelector("[data-all-chats]")).toBeNull();
  });

  it("opens AllChatsPopover from footer without pointerleave auto-close, toggles closed on second click, and preserves Main Chat auto-close", async () => {
    await mountDerived({ unarchivedCount: 5 });

    vi.useFakeTimers();
    try {
      const mouseClick = (el: HTMLElement) => {
        act(() => {
          el.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "mouse" }));
          el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 }));
        });
      };

      const mainRow = host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;
      const footer = host.querySelector<HTMLAnchorElement>(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)!;
      expect(footer.getAttribute("aria-haspopup")).toBe("dialog");
      expect(footer.getAttribute("aria-expanded")).toBe("false");
      expect(footer.getAttribute("aria-current")).toBeNull();

      // Open from footer: stays open after mouse leaves both footer and popover.
      mouseClick(footer);
      await settle();
      const popover = document.body.querySelector<HTMLElement>("[data-all-chats]")!;
      expect(popover).not.toBeNull();
      expect(footer.getAttribute("aria-expanded")).toBe("true");
      expect(footer.getAttribute("aria-current")).toBe("page");
      expect(mainRow.getAttribute("aria-expanded")).toBe("false");

      act(() => { footer.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { popover.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();

      // Second click on footer closes the popover.
      mouseClick(footer);
      await settle();
      act(() => { vi.advanceTimersByTime(200); });
      expect(document.body.querySelector("[data-all-chats]")).toBeNull();
      expect(footer.getAttribute("aria-expanded")).toBe("false");
      expect(footer.getAttribute("aria-current")).toBeNull();

      // Modifier click (Cmd/Ctrl/Shift) or non-primary button lets native navigation proceed without opening popover.
      const metaClick = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, metaKey: true, detail: 1 });
      act(() => { footer.dispatchEvent(metaClick); });
      await settle();
      expect(metaClick.defaultPrevented).toBe(false);
      expect(document.body.querySelector("[data-all-chats]")).toBeNull();

      // Main Chat click still opens AllChatsPopover and auto-closes on mouse pointerleave.
      mouseClick(mainRow);
      await settle();
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();
      expect(mainRow.getAttribute("aria-expanded")).toBe("true");
      expect(footer.getAttribute("aria-expanded")).toBe("false");

      act(() => { mainRow.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS); });
      act(() => { vi.advanceTimersByTime(200); });
      expect(document.body.querySelector("[data-all-chats]")).toBeNull();

      // Switching from Main Chat popover to footer popover keeps it open without pointerleave auto-close.
      mouseClick(mainRow);
      await settle();
      expect(mainRow.getAttribute("aria-expanded")).toBe("true");
      mouseClick(footer);
      await settle();
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();
      expect(footer.getAttribute("aria-expanded")).toBe("true");
      expect(mainRow.getAttribute("aria-expanded")).toBe("false");
      act(() => { footer.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" })); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("navigates directly to /history and calls onNavigate on narrow screens", async () => {
    testEnv.narrow = true;
    const onNavigate = vi.fn();
    await mountDerived({ unarchivedCount: 7, onNavigate });

    const footer = host.querySelector<HTMLAnchorElement>(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)!;
    expect(footer).not.toBeNull();
    expect(footer.getAttribute("aria-haspopup")).toBeNull();
    expect(footer.getAttribute("aria-expanded")).toBeNull();

    act(() => {
      footer.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 }));
    });
    await settle();

    expect(window.location.pathname).toBe("/history");
    expect(onNavigate).toHaveBeenCalledTimes(1);
    expect(document.body.querySelector("[data-all-chats]")).toBeNull();
  });

  it("closes a footer-opened AllChatsPopover when switching primary tab to dispatched", async () => {
    await mountDerived({ unarchivedCount: 9 });

    const footer = host.querySelector<HTMLAnchorElement>(`[data-ui-placement="${NAV_CONVERSATION_VIEW_ALL}"]`)!;
    act(() => {
      footer.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 }));
    });
    await settle();
    expect(document.body.querySelector("[data-all-chats]")).not.toBeNull();

    const dispatchedTab = host.querySelector<HTMLButtonElement>('[data-primary-tab="dispatched"]')!;
    expect(dispatchedTab).not.toBeNull();
    act(() => {
      dispatchedTab.click();
    });
    await settle();

    expect(document.body.querySelector("[data-all-chats]")).toBeNull();
  });
});
