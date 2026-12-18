// @vitest-environment jsdom
// Full runtime projection tests for core/conversation.header (#28869 Phase 3-a1):
// covers all 12 registered Web entries, default zero-surprise fallback (old Hub & frozen baseline),
// live visibility / order / limit edits under Option A (web:regular / web:compact),
// and host-protected safety paths (Interrupt, mobile sidebar/back, More entry).
import { act, useSyncExternalStore } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { groupAssistantMenu } from "../agent-menu-layout";
import { ChatHeaderContribution } from "../shell/chat/ChatHeaderActions";
import { openAgentMore } from "../../test/agent-menu";
import { AGENT_ARCHIVES_FEATURE } from "../../lib/agent-archives";
import { COMPACT_FEATURE, NEW_MAIN_FEATURE } from "../../lib/compaction";
import { CLEAR_MAIN_FEATURE } from "../../lib/main-clear";
import { ASSISTANT_ASIDE_FEATURE } from "../../lib/side-chat";
import { REVIEW_FEATURE, type Item, type Session } from "../../lib/types";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  CONVERSATION_ARCHIVE,
  CONVERSATION_ASK_ON_SIDE,
  CONVERSATION_CLEAR,
  CONVERSATION_COMPACT,
  CONVERSATION_NEW_SEGMENT,
  CONVERSATION_COPY_SESSION_ID,
  CONVERSATION_DELETE,
  CONVERSATION_DIRECTION_HANDOFF,
  CONVERSATION_EXPORT,
  CONVERSATION_FILES,
  CONVERSATION_FIND,
  CONVERSATION_GIT,
  projectConversationHeaderPlacements,
  resolveConversationHeaderPlacements,
  CONVERSATION_HEADER_REGION,
  CONVERSATION_KNOWLEDGE,
  CONVERSATION_LOCATE_IN_SIDEBAR,
  CONVERSATION_MUTE,
  CONVERSATION_NEW_CHAT,
  CONVERSATION_NEW_MAIN,
  CONVERSATION_PIN,
  CONVERSATION_RENAME,
  CONVERSATION_REVIEW_CHANGES,
  CONVERSATION_SESSION_OVERVIEW,
  CONVERSATION_SHARE,
  CONVERSATION_TASKS,
  CONVERSATION_TERMINAL,
  type PlacementID,
} from "./conversation-header-placements";

const media = vi.hoisted(() => {
  const state = { phone: false, headerWidth: 0 };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    get matches() {
      return state.phone
        ? /max-width: (639|767|1023)px|hover: none|pointer: coarse/.test(query)
        : /pointer: *fine|hover: *hover/.test(query);
    },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return state;
});

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", loadingEarlier: false }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const managed = vi.hoisted(() => {
  type Snapshot = ReturnType<typeof import("../../lib/ui-placements-client").usePublicUIPlacements>;
  let current: Snapshot = undefined;
  const listeners = new Set<() => void>();
  return {
    get value() { return current; },
    set value(next: Snapshot) {
      current = next;
      listeners.forEach((fn) => fn());
    },
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
});
vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => useSyncExternalStore(managed.subscribe, () => managed.value, () => managed.value),
}));

const { ChatView, Header } = await import("../shell/chat/ChatView");
const { chooseManager } = await import("../../lib/manager-choice");
const { applyCompleteSessions, reset, upsertSession } = await import("../../lib/store");
const { closePanel, getPanel, openPanel } = await import("../../lib/panel");
const { clearSidebarLocate, getPendingSidebarLocate } = await import("../../lib/sidebar-api");
const { initI18n, t } = await import("../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const REGION = uIPlacementRegionID(CONVERSATION_HEADER_REGION);
const OWNER = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("carrier") };

const PHASE3_GLOBAL_ENTRIES: readonly [PlacementID, UIPlacementVisibility][] = [
  [CONVERSATION_TASKS, "pinned"],
  [CONVERSATION_LOCATE_IN_SIDEBAR, "pinned"],
  [CONVERSATION_SESSION_OVERVIEW, "pinned"],
  [CONVERSATION_FILES, "pinned"],
  [CONVERSATION_NEW_CHAT, "pinned"],
  [CONVERSATION_SHARE, "more"],
  [CONVERSATION_FIND, "more"],
  [CONVERSATION_KNOWLEDGE, "more"],
  [CONVERSATION_ASK_ON_SIDE, "more"],
  [CONVERSATION_RENAME, "more"],
  [CONVERSATION_EXPORT, "more"],
  [CONVERSATION_ARCHIVE, "more"],
];

const SERVER_GLOBAL_ENTRIES: readonly [PlacementID, UIPlacementVisibility][] = [
  ...PHASE3_GLOBAL_ENTRIES,
  [CONVERSATION_TERMINAL, "more"],
  [CONVERSATION_COMPACT, "more"],
  [CONVERSATION_NEW_SEGMENT, "more"],
  [CONVERSATION_CLEAR, "more"],
  [CONVERSATION_NEW_MAIN, "more"],
  [CONVERSATION_PIN, "more"],
  [CONVERSATION_MUTE, "more"],
  [CONVERSATION_GIT, "more"],
  [CONVERSATION_REVIEW_CHANGES, "more"],
  [CONVERSATION_COPY_SESSION_ID, "more"],
  [CONVERSATION_DELETE, "more"],
  [CONVERSATION_DIRECTION_HANDOFF, "hidden"],
];

function makeServerRecommendationBaseline(): UIPlacementBucket[] {
  return [
    {
      scope: uIPlacementScope("global"),
      region_id: REGION,
      limit: 4,
      entries: SERVER_GLOBAL_ENTRIES.map(([id, visibility]): UIPlacementEntry => ({
        id: uIPlacementID(id),
        visibility,
        binding: { hosts: ["web"] },
      })),
    },
    {
      scope: uIPlacementScope("compact"),
      region_id: REGION,
      entries: [
        CONVERSATION_TASKS,
        CONVERSATION_LOCATE_IN_SIDEBAR,
        CONVERSATION_SESSION_OVERVIEW,
        CONVERSATION_FILES,
        CONVERSATION_NEW_CHAT,
      ].map((id): UIPlacementEntry => ({
        id: uIPlacementID(id),
        visibility: "more",
      })),
    },
  ];
}

function makeSnapshot(overrides: UIPlacementBucket[] = [], baseline: UIPlacementBucket[] = makeServerRecommendationBaseline()) {
  const recommendation = makeServerRecommendationBaseline();
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides,
    },
    recommendation: {
      digest: "rec-phase3-0",
      baseline: recommendation,
    },
  };
}

const agentSession: Session = {
  machine_id: "mac",
  session_id: "s1",
  manager: "assistant",
  title: "Runtime test agent",
  cwd: "/code/example",
  status: "idle",
  state: "idle",
  agent: "claude",
  capabilities: { read: true, send: true, rename: true, interrupt: true, close: true },
};

const assistantSession: Session = {
  machine_id: "hub",
  session_id: "c2",
  manager: "assistant",
  title: "Project planning",
  cwd: "",
  status: "idle",
  state: "idle",
  assistant: true,
  agent: "claude",
  capabilities: { read: true, send: true, rename: true },
};

const reply: Item = { id: "i1", seq: 1, role: "assistant", kind: "text", text: "Ready.", ts: "2026-12-11T00:00:00Z" };

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

const headerEl = () => host.querySelector("header")!;
const toolbarButtons = () => [...headerEl().querySelectorAll<HTMLButtonElement>("button")];
const toolbarButtonByLabel = (label: string) =>
  toolbarButtons().find((b) => b.getAttribute("aria-label") === label);
const menuRows = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')];
const openMoreMenu = async () => {
  const more = toolbarButtonByLabel(t("chat-chatview.more_actions"));
  expect(more, "More button should be reachable").toBeTruthy();
  act(() => more!.click());
  await flush();
  expect(menuRows().length).toBeGreaterThan(0);
};
const allMenuLabels = (includeAgentSubmenu = false) => {
  if (includeAgentSubmenu) {
    const moreItem = menuRows().find((r) => r.textContent?.includes(t("sidebar.more")));
    if (moreItem) openAgentMore();
  }
  return menuRows().map((row) => row.querySelector("span")?.textContent ?? row.textContent ?? "");
};

beforeEach(async () => {
  await initI18n("en");
  media.phone = false;
  media.headerWidth = 1024;
  managed.value = undefined;
  clearSidebarLocate();
  const offsetWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetWidth")!.get!;
  vi.spyOn(HTMLElement.prototype, "offsetWidth", "get").mockImplementation(function (this: HTMLElement) {
    return this.tagName === "HEADER" ? media.headerWidth || (media.phone ? 390 : 1024) : offsetWidth.call(this);
  });
  localStorage.clear();
  Object.assign(transcript, { items: [reply], hasMore: false, loadingEarlier: false });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  act(() => closePanel());
  host.remove();
  clearSidebarLocate();
  reset();
  chooseManager(null);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("core/conversation.header full runtime projection (#28869 Phase 3-a1)", () => {
  it("keeps shipped Assistant places on old and frozen hubs, then applies the fixed slot projection", async () => {
    applyCompleteSessions([assistantSession], []);
    const project = t("assistant-conversation-project.menu");
    const team = t("chat-chatview.team");
    const render = (actions: React.ComponentProps<typeof Header>["actions"]) => act(() => root.render(
      <Header session={assistantSession} machineName="Computer" assistant title="Planning" siblings={[]} onInterrupt={() => {}}
        team={{ open: false, needs: false, onToggle: vi.fn() }} actions={actions} />,
    ));
    const supplied = <ChatHeaderContribution source="space-actions"><button>History</button></ChatHeaderContribution>;
    render(supplied);
    await flush();
    expect(toolbarButtonByLabel(team)).toBeTruthy();
    expect(headerEl().textContent).toContain("History");
    await openMoreMenu();
    expect(allMenuLabels().filter((label) => label === project)).toHaveLength(1);
    act(() => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));

    const snapshot = makeSnapshot();
    const fixed = (region: string, ...ids: string[]): UIPlacementBucket => ({
      scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID("core/conversation." + region),
      entries: ids.map((id) => ({ id: uIPlacementID("core/conversation." + id), visibility: "hidden", binding: { hosts: ["web"] } })),
    });
    const additions = [fixed("header-actions", "team", "space-actions"), fixed("header-overflow", "project", "assistant-profile")];
    snapshot.recommendation.baseline.push(...additions);
    act(() => { managed.value = snapshot; });
    await openMoreMenu();
    expect(allMenuLabels()).toContain(project);
    expect(toolbarButtonByLabel(team)).toBeTruthy();

    act(() => { managed.value = { ...snapshot, effective: additions }; });
    expect(allMenuLabels()).not.toContain(project);
    expect(allMenuLabels()).not.toContain(t("assistant-assistantchat.details"));
    expect(allMenuLabels()).toContain(t("chat-chatview.share"));
    expect(toolbarButtonByLabel(team)).toBeUndefined();
    expect(headerEl().textContent).not.toContain("History");
    render(<button>Unregistered</button>);
    expect(headerEl().textContent).not.toContain("Unregistered");
  });

  it("rejects unknown panel commands and preserves the callbacks of projected commands", async () => {
    const select = vi.fn();
    const items = ["open-window", "unregistered"].map((key) => ({ key, label: key, onSelect: select }));
    act(() => root.render(<Header session={agentSession} machineName="Computer" title="Task" siblings={[]} onInterrupt={() => {}}
      panel={{ kind: "task", items, onClose: vi.fn() }} />));
    await flush();
    await openMoreMenu();
    expect(allMenuLabels()).not.toContain("unregistered");
    const open = menuRows().find((row) => row.textContent === "open-window");
    expect(open).toBeTruthy();
    act(() => open!.click());
    expect(select).toHaveBeenCalledTimes(1);
  });

  it("copies the bound AGY conversation from the header menu", async () => {
    const uuid = "aaaaaaaa-0000-4000-8000-000000000001";
    const writeText = vi.fn();
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const session = { ...agentSession, agent: "agy", session_id: "agy-w6g-p6", pane_id: "w6g:p6", aliases: [`agy-${uuid}`] };
    applyCompleteSessions([session], [], { features: [AGENT_ARCHIVES_FEATURE] });
    act(() => root.render(<ChatView mid="mac" sid={session.session_id} inPage />));
    await flush();
    await openMoreMenu();
    allMenuLabels(true);
    const copy = menuRows().find((row) => row.textContent?.includes(t("chat-chatview.copy_session_id")));
    await act(async () => copy!.click());
    expect(writeText).toHaveBeenCalledWith(uuid);
  });

  it("uses the existing overview button to return from a subagent opened from a card", async () => {
    applyCompleteSessions([agentSession], []);
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();
    act(() => openPanel({ kind: "subagent", mid: "mac", sid: "s1@child", from: "card" }));
    const buttons = host.querySelectorAll<HTMLButtonElement>("[data-session-overview-trigger]");
    expect(buttons).toHaveLength(1);
    expect(buttons[0].classList.contains("bg-hover")).toBe(true);
    expect(buttons[0].getAttribute("aria-pressed")).toBe("false");
    act(() => buttons[0].click());
    await flush();
    expect(getPanel()).toBeNull();
    expect(buttons[0].getAttribute("aria-pressed")).toBe("true");
  });

  it("preserves exact online defaults on old Hub (no placements) and pre-Phase-3 frozen baseline", async () => {
    applyCompleteSessions([agentSession], [], { features: [AGENT_ARCHIVES_FEATURE, ASSISTANT_ASIDE_FEATURE] });

    // 1. Old Hub: usePublicUIPlacements returns undefined -> bundled defaults stay 100% intact.
    managed.value = undefined;
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeTruthy();
    // Share defaults to More even without Hub placements — never a standalone top-bar button (#30772).
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeUndefined();

    await openMoreMenu();
    const oldHubLabels = allMenuLabels(true);
    expect(oldHubLabels).toContain(t("chat-chatview.share"));
    expect(oldHubLabels).toContain(t("chat-chatview.search_menu"));
    expect(oldHubLabels).toContain(t("chat-chatview.rename"));
    expect(oldHubLabels).toContain(t("chat-chatview.export"));
    expect(oldHubLabels).toContain(t("agentmenus.archive"));

    // Clicking Share… inside ⋯ opens SharingDialog for the Agent session.
    const fetched: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>(async (url) => {
        fetched.push(String(url));
        return new Response(JSON.stringify({ shares: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );
    const shareRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.share")));
    expect(shareRow).toBeTruthy();
    act(() => shareRow!.click());
    await vi.waitFor(() => {
      expect(fetched.some((u) => u.includes("/api/v1/agent-shares?machine=mac&session_id=s1"))).toBe(true);
    });

    // Close menu and remount with frozen pre-Phase-3 baseline (only tasks in layout.baseline).
    act(() => root.unmount());
    root = createRoot(host);
    const frozenBaseline: UIPlacementBucket[] = [
      {
        scope: uIPlacementScope("global"),
        region_id: REGION,
        entries: [{ id: uIPlacementID(CONVERSATION_TASKS), visibility: "pinned", binding: { hosts: ["web"] } }],
      },
      {
        scope: uIPlacementScope("compact"),
        region_id: REGION,
        entries: [{ id: uIPlacementID(CONVERSATION_TASKS), visibility: "more" }],
      },
    ];
    managed.value = makeSnapshot(
      [{ scope: uIPlacementScope("web:regular"), region_id: REGION, entries: [{ id: uIPlacementID(CONVERSATION_TASKS), visibility: "hidden" }] }],
      frozenBaseline,
    );
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    // Adopted tasks honors its override (hidden), while the 11 unadopted entries keep defaults (Share in More).
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeUndefined();
    await openMoreMenu();
    expect(allMenuLabels(true)).toContain(t("chat-chatview.share"));
  });

  it("projects all 12 entries on desktop with limit enforcement, custom order, pin, overflow, and hide", async () => {
    applyCompleteSessions([agentSession], [], { features: [AGENT_ARCHIVES_FEATURE, ASSISTANT_ASIDE_FEATURE] });

    // Start with fresh Phase 3-0 server baseline (limit: 4; tasks, locate, overview, files pinned; rest in More).
    managed.value = makeSnapshot();
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    const initialLabels = toolbarButtons().map((b) => b.getAttribute("aria-label"));
    expect(initialLabels.slice(0, 4)).toEqual([
      t("sidepanel.conversation_tasks"),
      t("chat-chatview.locate_in_sidebar"),
      t("chat-chatview.session_overview"),
      t("chat-chatview.files"),
    ]);
    // Share defaults to "more" in server recommendation -> not in toolbar, present in More.
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeUndefined();

    // Live update while ChatView stays mounted (through memoized Header): pin Share, Find, Export;
    // reorder Export, Find, Share first; hide Rename and Archive; move Locate to More; set limit=3.
    act(() => {
      managed.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: REGION,
          limit: 3,
          order: [
            uIPlacementID(CONVERSATION_EXPORT),
            uIPlacementID(CONVERSATION_FIND),
            uIPlacementID(CONVERSATION_SHARE),
            uIPlacementID(CONVERSATION_SESSION_OVERVIEW),
            uIPlacementID(CONVERSATION_FILES),
            uIPlacementID(CONVERSATION_TASKS),
          ],
          entries: [
            { id: uIPlacementID(CONVERSATION_EXPORT), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_FIND), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_SHARE), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_RENAME), visibility: "hidden" },
            { id: uIPlacementID(CONVERSATION_ARCHIVE), visibility: "hidden" },
            { id: uIPlacementID(CONVERSATION_LOCATE_IN_SIDEBAR), visibility: "more" },
          ],
        },
      ]);
    });
    await flush();

    // Exact top 3 pinned entries in custom order appear in toolbar; remaining pinned entries spill to More.
    const editedLabels = toolbarButtons().map((b) => b.getAttribute("aria-label"));
    expect(editedLabels.slice(0, 3)).toEqual([
      t("chat-chatview.export"),
      t("chat-chatview.search_menu"),
      t("chat-chatview.share_button"),
    ]);
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeUndefined();

    await openMoreMenu();
    const overflowLabels = allMenuLabels(true);
    // Spilled pinned entries + explicit "more" entries are reachable in More; hidden entries are absent everywhere.
    expect(overflowLabels).toContain(t("chat-chatview.files"));
    expect(overflowLabels).toContain(t("sidepanel.conversation_tasks"));
    expect(overflowLabels).toContain(t("chat-chatview.session_overview"));
    expect(overflowLabels).toContain(t("chat-chatview.locate_in_sidebar"));
    expect(overflowLabels).not.toContain(t("chat-chatview.rename"));
    expect(overflowLabels).not.toContain(t("agentmenus.archive"));
    expect(overflowLabels).not.toContain(t("chat-chatview.export"));
    expect(overflowLabels).not.toContain(t("chat-chatview.search_menu"));
    expect(overflowLabels).not.toContain(t("chat-chatview.share"));

    // Clicking an overflowed entry (locate-in-sidebar) executes the real action.
    const locateRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.locate_in_sidebar")));
    expect(locateRow).toBeTruthy();
    act(() => locateRow!.click());
    expect(getPendingSidebarLocate()?.key).toBe("s:mac/s1");
  });

  it("controls Assistant-specific entries (new-chat, knowledge, ask-on-side, archive) and Option A scope isolation", async () => {
    applyCompleteSessions([assistantSession], [], { features: [AGENT_ARCHIVES_FEATURE, ASSISTANT_ASIDE_FEATURE] });
    upsertSession({ ...assistantSession, session_id: "c-main", title: "Persona" });

    // On web:regular, pin Knowledge, Ask on side, Archive, Rename; move New chat to More; limit=6.
    // On web:compact, pin ONLY Knowledge and hide Archive (verifies web:regular vs web:compact isolation).
    managed.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: REGION,
        limit: 6,
        entries: [
          { id: uIPlacementID(CONVERSATION_KNOWLEDGE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_ASK_ON_SIDE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_ARCHIVE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_RENAME), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_NEW_CHAT), visibility: "more" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: REGION,
        entries: [
          { id: uIPlacementID(CONVERSATION_KNOWLEDGE), visibility: "pinned" },
          { id: uIPlacementID(CONVERSATION_ARCHIVE), visibility: "hidden" },
        ],
      },
    ]);

    // 1. Desktop (1024px -> web:regular)
    media.phone = false;
    media.headerWidth = 1024;
    act(() => root.render(<ChatView mid="hub" sid="c2" assistant onToggleSidebar={() => {}} />));
    await flush();

    expect(toolbarButtonByLabel(t("assistant-assistantchat.knowledge"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.ask_on_side"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("conversation-menu.archive"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.rename"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.new_chat"))).toBeUndefined();

    await openMoreMenu();
    const regularMore = allMenuLabels(false);
    expect(regularMore).toContain(t("chat-chatview.new_chat"));
    expect(regularMore).not.toContain(t("assistant-assistantchat.knowledge"));
    expect(regularMore).not.toContain(t("chat-chatview.ask_on_side"));
    expect(regularMore).not.toContain(t("conversation-menu.archive"));
    expect(regularMore).not.toContain(t("chat-chatview.rename"));

    // 2. Phone (390px -> web:compact): only Knowledge is pinned; Archive is hidden; New chat is in More.
    act(() => root.unmount());
    root = createRoot(host);
    media.phone = true;
    media.headerWidth = 390;
    act(() => root.render(<ChatView mid="hub" sid="c2" assistant onToggleSidebar={() => {}} />));
    await flush();

    expect(toolbarButtonByLabel(t("assistant-assistantchat.knowledge"))).toBeTruthy();
    expect(toolbarButtonByLabel(t("chat-chatview.ask_on_side"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("conversation-menu.archive"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.rename"))).toBeUndefined();

    await openMoreMenu();
    const compactMore = allMenuLabels(false);
    expect(compactMore).toContain(t("chat-chatview.new_chat"));
    expect(compactMore).toContain(t("chat-chatview.ask_on_side"));
    expect(compactMore).toContain(t("chat-chatview.rename"));
    expect(compactMore).not.toContain(t("assistant-assistantchat.knowledge"));
    expect(compactMore).not.toContain(t("conversation-menu.archive"));
  });

  it("spills all pinned toolbar actions into More when limit is 0", async () => {
    applyCompleteSessions([agentSession], [], { features: [AGENT_ARCHIVES_FEATURE] });
    managed.value = makeSnapshot([
      { scope: uIPlacementScope("web:regular"), region_id: REGION, limit: 0 },
    ]);

    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeUndefined();

    await openMoreMenu();
    const moreLabels = allMenuLabels(true);
    expect(moreLabels).toContain(t("sidepanel.conversation_tasks"));
    expect(moreLabels).toContain(t("chat-chatview.locate_in_sidebar"));
    expect(moreLabels).toContain(t("chat-chatview.session_overview"));
    expect(moreLabels).toContain(t("chat-chatview.files"));

    // Clicking spilled Files row still opens the Files side panel.
    const filesRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.files")));
    expect(filesRow).toBeTruthy();
    act(() => filesRow!.click());
    expect(getPanel()).toMatchObject({ kind: "files", mid: "mac", sid: "s1" });
  });

  it("protects core safety paths (Interrupt, mobile sidebar/back, and More button) even when all 12 entries are hidden", async () => {
    const workingAgent: Session = { ...agentSession, status: "working", state: "working" };
    const onInterrupt = vi.fn();
    const onToggleSidebar = vi.fn();

    managed.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:compact"),
        region_id: REGION,
        limit: 0,
        entries: SERVER_GLOBAL_ENTRIES.map(([id]): UIPlacementEntry => ({
          id: uIPlacementID(id),
          visibility: "hidden",
        })),
      },
    ]);

    media.phone = true;
    media.headerWidth = 390;
    act(() => {
      root.render(
        <Header
          session={workingAgent}
          title={workingAgent.title!}
          machineName="Mac"
          siblings={[]}
          onInterrupt={onInterrupt}
          onToggleSidebar={onToggleSidebar}
          onSearch={() => {}}
          overview={{ id: "ov", open: false, toggle: () => {} }}
          placement={{ id: CONVERSATION_TASKS, checked: false, onSelect: () => {} }}
        />,
      );
    });
    await flush();

    // 1. Mobile sidebar / back control in start slot stays reachable.
    const sidebarBtn = headerEl().querySelector<HTMLButtonElement>("button");
    expect(sidebarBtn).toBeTruthy();
    act(() => sidebarBtn!.click());
    expect(onToggleSidebar).toHaveBeenCalledOnce();

    // 2. None of the 12 hidden optional actions appear in the toolbar.
    expect(toolbarButtonByLabel(t("sidepanel.conversation_tasks"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.locate_in_sidebar"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.session_overview"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.files"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.share_button"))).toBeUndefined();

    // 3. More button and Interrupt action stay reachable.
    await openMoreMenu();
    const labels = allMenuLabels(true);
    expect(labels).toContain(t("chat-chatview.interrupt"));
    expect(labels).not.toContain(t("chat-chatview.share"));
    expect(labels).not.toContain(t("chat-chatview.rename"));
    expect(labels).not.toContain(t("chat-chatview.export"));
    expect(labels).not.toContain(t("chat-chatview.search_menu"));

    const stopRow = menuRows().find((r) => r.textContent?.includes(t("chat-chatview.interrupt")));
    expect(stopRow).toBeTruthy();
    act(() => stopRow!.click());
    expect(onInterrupt).toHaveBeenCalledOnce();
  });

  it("wires Phase 4-A0 header More entries (pin, mute, git, review-changes, copy-session-id, delete, terminal) with zero change on default and frozen pre-Phase-4 baselines", async () => {
    // Omit AGENT_ARCHIVES_FEATURE so offerSessionDelete offers Delete chat alongside Review changes.
    applyCompleteSessions([agentSession], [], { features: [REVIEW_FEATURE] });

    // 1. Pre-Phase-4 frozen baseline (only the original 12 entries adopted): all 10 new entries keep exact online defaults.
    const phase3Baseline: UIPlacementBucket[] = [
      {
        scope: uIPlacementScope("global"),
        region_id: REGION,
        limit: 4,
        entries: PHASE3_GLOBAL_ENTRIES.map(([id, visibility]): UIPlacementEntry => ({
          id: uIPlacementID(id),
          visibility,
          binding: { hosts: ["web"] },
        })),
      },
    ];
    managed.value = makeSnapshot([], phase3Baseline);
    act(() => root.render(<ChatView mid="mac" sid="s1" inPage />));
    await flush();

    // Desktop toolbar does NOT promote any of the 10 More entries, and More menu keeps Pin, Mute, Review changes, Copy Session ID, Delete (and omits desktop Git).
    expect(toolbarButtonByLabel(t("chat-chatview.pin"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.mute"))).toBeUndefined();
    expect(toolbarButtonByLabel("Git")).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.review_changes"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.copy_session_id"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("chat-chatview.delete_chat"))).toBeUndefined();

    await openMoreMenu();
    const frozenLabels = allMenuLabels(true);
    expect(frozenLabels).toContain(t("chat-chatview.pin"));
    expect(frozenLabels).toContain(t("chat-chatview.mute"));
    expect(frozenLabels).toContain(t("chat-chatview.review_changes"));
    expect(frozenLabels).toContain(t("chat-chatview.copy_session_id"));
    expect(frozenLabels).toContain(t("chat-chatview.delete_chat"));
    expect(frozenLabels).not.toContain("Git");

    // 2. Live Phase 4-A0 projection: pin Git, Review changes, Pin, Copy Session ID in custom order; hide Mute and Delete.
    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
      managed.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: REGION,
          limit: 4,
          order: [
            uIPlacementID(CONVERSATION_GIT),
            uIPlacementID(CONVERSATION_REVIEW_CHANGES),
            uIPlacementID(CONVERSATION_PIN),
            uIPlacementID(CONVERSATION_COPY_SESSION_ID),
            uIPlacementID(CONVERSATION_TASKS),
            uIPlacementID(CONVERSATION_LOCATE_IN_SIDEBAR),
            uIPlacementID(CONVERSATION_SESSION_OVERVIEW),
            uIPlacementID(CONVERSATION_FILES),
          ],
          entries: [
            { id: uIPlacementID(CONVERSATION_GIT), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_REVIEW_CHANGES), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_PIN), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_COPY_SESSION_ID), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_MUTE), visibility: "hidden" },
            { id: uIPlacementID(CONVERSATION_DELETE), visibility: "hidden" },
          ],
        },
      ]);
    });
    await flush();

    const liveLabels = toolbarButtons().map((b) => b.getAttribute("aria-label"));
    expect(liveLabels.slice(0, 4)).toEqual([
      "Git",
      t("chat-chatview.review_changes"),
      t("chat-chatview.pin"),
      t("chat-chatview.copy_session_id"),
    ]);

    // Clicking pinned Git opens the real Git side panel.
    act(() => toolbarButtonByLabel("Git")!.click());
    expect(getPanel()).toMatchObject({ kind: "git", mid: "mac", sid: "s1" });

    // More menu omits pinned Git / Review / Pin / Copy Session ID and hidden Mute / Delete.
    await openMoreMenu();
    const afterEditLabels = allMenuLabels(true);
    expect(afterEditLabels).not.toContain("Git");
    expect(afterEditLabels).not.toContain(t("chat-chatview.review_changes"));
    expect(afterEditLabels).not.toContain(t("chat-chatview.pin"));
    expect(afterEditLabels).not.toContain(t("chat-chatview.copy_session_id"));
    expect(afterEditLabels).not.toContain(t("chat-chatview.mute"));
    expect(afterEditLabels).not.toContain(t("chat-chatview.delete_chat"));

    // 3. Phone Terminal placement: hiding omits the phone More menu entry while keeping the independent terminal switch;
    // pinning places it in the toolbar without rendering a duplicate terminal button.
    act(() => root.unmount());
    root = createRoot(host);
    media.phone = true;
    media.headerWidth = 390;
    const onView = vi.fn();
    managed.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:compact"),
        region_id: REGION,
        entries: [{ id: uIPlacementID(CONVERSATION_TERMINAL), visibility: "hidden" }],
      },
    ]);
    act(() => {
      root.render(
        <Header
          session={agentSession}
          title={agentSession.title!}
          machineName="Mac"
          siblings={[]}
          onInterrupt={() => {}}
          view="chat"
          onView={onView}
        />,
      );
    });
    await flush();
    expect(toolbarButtons().filter((b) => b.getAttribute("aria-label") === t("lib-terminals.terminal"))).toHaveLength(1);
    await openMoreMenu();
    expect(allMenuLabels(true)).not.toContain(t("lib-terminals.terminal"));

    act(() => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
      managed.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:compact"),
          region_id: REGION,
          entries: [{ id: uIPlacementID(CONVERSATION_TERMINAL), visibility: "pinned" }],
        },
      ]);
    });
    await flush();
    const termButtons = toolbarButtons().filter((b) => b.getAttribute("aria-label") === t("lib-terminals.terminal"));
    expect(termButtons).toHaveLength(1);
    act(() => termButtons[0].click());
    expect(onView).toHaveBeenCalledWith("term");
  });

  it.each([390, 1024])("keeps the same right-hand search and More controls for main and direction chats at %i px", async (width) => {
    media.headerWidth = width;
    media.phone = width < 640;
    const main = { ...assistantSession, session_id: "c-main" };
    applyCompleteSessions([main, assistantSession], [], {
      assistant: { main: main.session_id, machine_id: "hub", conversations: [main, assistantSession] },
      features: [COMPACT_FEATURE],
    });
    managed.value = makeSnapshot([{
      scope: uIPlacementScope(media.phone ? "web:compact" : "web:regular"),
      region_id: REGION,
      entries: [{ id: uIPlacementID(CONVERSATION_FIND), visibility: "pinned" }],
    }]);
    for (const session of [main, assistantSession]) {
      const isMain = session === main;
      act(() => root.render(
        <Header key={session.session_id} session={session} title={session.title} machineName="Hub" siblings={[]}
          assistant main={isMain} direction={!isMain} topCenter={isMain ? <nav /> : undefined}
          onInterrupt={() => {}} onSearch={() => {}} />,
      ));
      await flush();
      expect(headerEl().querySelector("h1[data-chat-title]")?.textContent).toBe(session.title);
      const labels = toolbarButtons().map((button) => button.getAttribute("aria-label"));
      expect(labels.at(-1)).toBe(t("chat-chatview.more_actions"));
      expect(labels.filter((label) => label === t("chat-chatview.search_menu"))).toHaveLength(1);
      await openMoreMenu();
      expect(allMenuLabels()).not.toContain(t("chat-chatview.search_menu"));
      const context = menuRows().find((row) => row.textContent === t("assistant-assistantchat.context_menu"));
      act(() => context!.click());
      expect(allMenuLabels()).toContain(t("assistant-assistantchat.compact"));
    }
  });

  it.each([true, false])("offers one fresh session action in the context menu (direction %s)", async (direction) => {
    applyCompleteSessions([assistantSession], [], {
      assistant: { main: "main", machine_id: "hub", conversations: [assistantSession], leaders: direction ? [assistantSession.session_id] : [] },
      features: [COMPACT_FEATURE, "assistant_direction_clear", "assistant_new_segment"],
    });
    managed.value = makeSnapshot();
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ enabled: true, epoch: 2, direction_clear: true })));
    act(() => root.render(<ChatView mid="hub" sid={assistantSession.session_id} assistant inPage />));
    await flush();
    await openMoreMenu();
    act(() => menuRows().find((row) => row.textContent === t("assistant-assistantchat.context_menu"))!.click());
    expect(allMenuLabels().filter((label) => label === t("assistant-assistantchat.segment_menu"))).toHaveLength(1);
    expect(allMenuLabels()).not.toContain(t("assistant-assistantchat.clear"));
  });

  it.each([500, 900])("shows Start fresh session after Compact by default and respects a hidden override at width %i", (width) => {
    const offered = [
      { id: CONVERSATION_COMPACT, menuKey: "compact", onSelect: vi.fn() },
      { id: CONVERSATION_NEW_SEGMENT, menuKey: "new-segment", onSelect: vi.fn() },
    ] as const;
    expect(resolveConversationHeaderPlacements(width, offered).overflowIds.has(CONVERSATION_NEW_SEGMENT)).toBe(true);
    const defaults = makeSnapshot();
    const projected = projectConversationHeaderPlacements(defaults.layout, defaults.recommendation);
    const { overflow } = resolveConversationHeaderPlacements(width, offered, projected);
    const menu = groupAssistantMenu(overflow.map((action) => ({ ...action, key: action.menuKey! })));
    const children = menu.find((item) => item.key === "context")?.children;
    expect(Array.isArray(children) && children.map((item) => item.key)).toEqual(["compact", "new-segment"]);
    const snapshot = makeSnapshot([{
      scope: uIPlacementScope(width === 500 ? "web:compact" : "web:regular"), region_id: REGION,
      entries: [{ id: uIPlacementID(CONVERSATION_NEW_SEGMENT), visibility: "hidden" }],
    }]);
    const customized = projectConversationHeaderPlacements(snapshot.layout, snapshot.recommendation);
    expect(resolveConversationHeaderPlacements(width, offered, customized).hiddenIds.has(CONVERSATION_NEW_SEGMENT)).toBe(true);
  });

  it("controls Assistant main chat context actions (compact, clear, new-main) in real time", async () => {
    const mainSession: Session = { ...assistantSession, session_id: "c-main", title: "Persona" };
    applyCompleteSessions([mainSession], [], {
      assistant: { main: "c-main", machine_id: "hub", conversations: [mainSession] },
      features: [COMPACT_FEATURE, CLEAR_MAIN_FEATURE, NEW_MAIN_FEATURE],
    });
    managed.value = makeSnapshot();

    act(() => {
      root.render(
        <Header
          session={mainSession}
          title="Persona"
          machineName="Hub"
          siblings={[]}
          assistant
          main
          onInterrupt={() => {}}
        />,
      );
    });
    await flush();

    // Default state: compact, clear, new-main stay off the toolbar.
    expect(toolbarButtonByLabel(t("assistant-assistantchat.compact"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("assistant-assistantchat.clear"))).toBeUndefined();
    expect(toolbarButtonByLabel(t("assistant-assistantchat.new_main_ellipsis"))).toBeUndefined();

    // Live edit: pin compact and new-main in custom order ahead of locate/new-chat, hide clear.
    act(() => {
      managed.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: REGION,
          order: [
            uIPlacementID(CONVERSATION_NEW_MAIN),
            uIPlacementID(CONVERSATION_COMPACT),
            uIPlacementID(CONVERSATION_LOCATE_IN_SIDEBAR),
            uIPlacementID(CONVERSATION_NEW_CHAT),
          ],
          entries: [
            { id: uIPlacementID(CONVERSATION_NEW_MAIN), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_COMPACT), visibility: "pinned" },
            { id: uIPlacementID(CONVERSATION_CLEAR), visibility: "hidden" },
          ],
        },
      ]);
    });
    await flush();

    const buttons = toolbarButtons().map((b) => b.getAttribute("aria-label"));
    expect(buttons.slice(0, 2)).toEqual([
      t("assistant-assistantchat.new_main_ellipsis"),
      t("assistant-assistantchat.compact"),
    ]);
    expect(toolbarButtonByLabel(t("assistant-assistantchat.clear"))).toBeUndefined();

    await openMoreMenu();
    const menuLabels = allMenuLabels();
    expect(menuLabels).not.toContain(t("assistant-assistantchat.context_menu"));
    expect(menuLabels).not.toContain(t("assistant-assistantchat.compact"));
    expect(menuLabels).not.toContain(t("assistant-assistantchat.clear"));
    expect(menuLabels).not.toContain(t("assistant-assistantchat.new_main_ellipsis"));
  });

  it("places move-direction and background-activity in More by default and supports promoting/hiding (#28869 Phase 8-2)", async () => {
    const offered = [
      { id: "core/conversation.move-direction" as const, menuKey: "move-to-direction", onSelect: () => {} },
      { id: "core/conversation.background-activity" as const, menuKey: "background-activity", onSelect: () => {} },
    ];
    // 1. Unadopted default puts both in overflow (`more`).
    const unadopted = resolveConversationHeaderPlacements(900, offered);
    expect(unadopted.toolbar).toHaveLength(0);
    expect(unadopted.overflow.map((a) => a.key)).toEqual([
      "core/conversation.move-direction",
      "core/conversation.background-activity",
    ]);

    // 2. Adopted layout promoting move-direction to pinned and hiding background-activity.
    const bucket: UIPlacementBucket = {
      scope: uIPlacementScope("global"),
      region_id: REGION,
      entries: [
        { id: uIPlacementID("core/conversation.move-direction"), visibility: "more", binding: { hosts: ["web"] } },
        { id: uIPlacementID("core/conversation.background-activity"), visibility: "more", binding: { hosts: ["web"] } },
      ],
    };
    const projected = projectConversationHeaderPlacements(
      {
        owner: OWNER,
        revision: uIPlacementRevision("rev-header-82"),
        baseline: [bucket],
        overrides: [
          {
            scope: uIPlacementScope("web:regular"),
            region_id: REGION,
            entries: [
              { id: uIPlacementID("core/conversation.move-direction"), visibility: "pinned" },
              { id: uIPlacementID("core/conversation.background-activity"), visibility: "hidden" },
            ],
          },
        ],
      },
      { digest: "digest-header-82", baseline: [bucket] },
    );
    const resolved = resolveConversationHeaderPlacements(900, offered, projected);
    expect(resolved.toolbar.map((a) => a.key)).toEqual(["core/conversation.move-direction"]);
    expect(resolved.overflow).toHaveLength(0);
    expect(resolved.hiddenIds.has("core/conversation.background-activity")).toBe(true);
  });

  it("keeps Auto Rename out of the header until it is chosen in Interface Layout (#32843)", () => {
    const offered = [{ id: "core/conversation.auto-rename" as const, menuKey: "auto-rename", onSelect: () => {} }];
    for (const width of [900, 500]) {
      const unadopted = resolveConversationHeaderPlacements(width, offered);
      expect(unadopted.toolbar).toHaveLength(0);
      expect(unadopted.overflow).toHaveLength(0);
      expect(unadopted.hiddenIds.has("core/conversation.auto-rename")).toBe(true);
    }
    const bucket: UIPlacementBucket = {
      scope: uIPlacementScope("global"),
      region_id: REGION,
      entries: [{ id: uIPlacementID("core/conversation.auto-rename"), visibility: "hidden", binding: { hosts: ["web"] } }],
    };
    const chosen = projectConversationHeaderPlacements(
      {
        owner: OWNER,
        revision: uIPlacementRevision("rev-header-auto-rename"),
        baseline: [bucket],
        overrides: [{ scope: uIPlacementScope("web:regular"), region_id: REGION, entries: [{ id: uIPlacementID("core/conversation.auto-rename"), visibility: "more" }] }],
      },
      { digest: "digest-header-auto-rename", baseline: [bucket] },
    );
    expect(resolveConversationHeaderPlacements(900, offered, chosen).overflow.map((a) => a.key)).toEqual(["core/conversation.auto-rename"]);
  });

  it("keeps direction-handoff hidden by default and opens DirectionHandoffDialog when enabled on an active direction (#32597)", async () => {
    const offered = [{ id: CONVERSATION_DIRECTION_HANDOFF, onSelect: () => {} } as const];
    const unadoptedRegular = resolveConversationHeaderPlacements(900, offered);
    expect(unadoptedRegular.toolbar).toHaveLength(0);
    expect(unadoptedRegular.overflow).toHaveLength(0);
    expect(unadoptedRegular.hiddenIds.has(CONVERSATION_DIRECTION_HANDOFF)).toBe(true);

    const unadoptedCompact = resolveConversationHeaderPlacements(500, offered);
    expect(unadoptedCompact.toolbar).toHaveLength(0);
    expect(unadoptedCompact.overflow).toHaveLength(0);
    expect(unadoptedCompact.hiddenIds.has(CONVERSATION_DIRECTION_HANDOFF)).toBe(true);

    const directionSession: Session = {
      ...assistantSession,
      session_id: "dir-leader-1",
      title: "Release Rollout",
    };
    applyCompleteSessions([directionSession], [], {
      assistant: { machine_id: "hub", main: "main-1", leaders: ["dir-leader-1"], conversations: [directionSession] },
    });

    // Default hidden: not shown on toolbar even for an active direction.
    act(() => {
      managed.value = makeSnapshot();
      root.render(
        <Header
          session={directionSession}
          title="Release Rollout"
          machineName="Hub"
          siblings={[]}
          assistant
          direction
          onInterrupt={() => {}}
        />,
      );
    });
    await flush();
    expect(toolbarButtonByLabel(t("assistant-assistantchat.direction_handoff_ellipsis"))).toBeUndefined();

    // Promoted to pinned via Interface Layout (ahead of the 4-item toolbar limit): appears on active direction toolbar and opens DirectionHandoffDialog.
    act(() => {
      managed.value = makeSnapshot([
        {
          scope: uIPlacementScope("web:regular"),
          region_id: REGION,
          order: [
            uIPlacementID(CONVERSATION_DIRECTION_HANDOFF),
            uIPlacementID(CONVERSATION_LOCATE_IN_SIDEBAR),
            uIPlacementID(CONVERSATION_NEW_CHAT),
          ],
          entries: [{ id: uIPlacementID(CONVERSATION_DIRECTION_HANDOFF), visibility: "pinned" }],
        },
      ]);
    });
    await flush();

    const btn = toolbarButtonByLabel(t("assistant-assistantchat.direction_handoff_ellipsis"));
    expect(btn).toBeDefined();
    act(() => btn!.click());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(document.querySelector("[data-direction-handoff-dialog]")).not.toBeNull();

    // Non-direction ordinary assistant chat never offers direction-handoff even when pinned.
    act(() => {
      root.render(
        <Header
          session={{ ...assistantSession, session_id: "ordinary-1" }}
          title="Ordinary Chat"
          machineName="Hub"
          siblings={[]}
          assistant
          direction={false}
          onInterrupt={() => {}}
        />,
      );
    });
    await flush();
    expect(toolbarButtonByLabel(t("assistant-assistantchat.direction_handoff_ellipsis"))).toBeUndefined();
  });
});
