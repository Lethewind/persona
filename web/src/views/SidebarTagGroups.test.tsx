// @vitest-environment jsdom
// The sidebar's groups of Persona chats (#25940): assistant.conversation_groups, and the filter entries from an older hub.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  const css = ((globalThis as { CSS?: Partial<typeof CSS> }).CSS ??= {});
  css.escape ??= (s: string) => s.replace(/[^\w-]/g, (c) => `\\${c}`);
});

import { initI18n, t } from "../i18n";
import { CODE_PROJECTS_LABS_KEY, CODE_PROJECTS_VIEW_KEY } from "../lib/code-projects-preferences";
import { getToken, setPairedToken } from "../lib/api";
import { conversationGroups, sameGroups, tagGroupFoldKey } from "../lib/conversation-groups";
import { movedTags } from "../lib/conversation-group-actions";
import { writeSidebarDerivedNav } from "../lib/labs";
import { chooseManager, MANAGER_HEADER } from "../lib/manager-choice";
import { OP_HEADER } from "../lib/ops";
import { resetDirectionNames } from "../lib/direction-names";
import { resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { writeSidebarConversationTreeEnabled } from "../lib/sidebar-conversation-tree";
import { getFeedState, type TaskPlan } from "../lib/feed";
import { setRecentCount } from "../lib/sidebar-recent";
import { connect, disconnect, getState, patchAssistant, refresh, refreshAssistant, reset, upsertSession } from "../lib/store";
import type { AssistantInfo, Session } from "../lib/types";
import { Toasts } from "../ui/atoms";
import { Sidebar } from "./shell/navigation/Sidebar";
import { HOLD_MS } from "./assistant/hold-arrange";
import { preloadHoldArrange } from "./assistant/hold-arrange-trigger";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const AT = "2026-12-01T10:00:00Z";
const conv = (session_id: string, title: string, extra: Partial<Session> = {}): Session => ({
  machine_id: "hub",
  session_id,
  title,
  cwd: "/persona",
  status: "idle",
  state: "idle",
  assistant: true,
  origin: "user",
  updated_at: AT,
  ...extra,
});

let host: HTMLDivElement;
let root: Root;
let assistantBody: AssistantInfo;
let plansBody: Record<string, TaskPlan>;
let directionTree: DirectionTree | undefined;
let writes: unknown[];
let failPut: boolean;
let conflictGroupWrite: boolean;
let lostListResponse: "drop" | "unknown" | undefined;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const groupEl = (tag: string) => host.querySelector<HTMLElement>(`[data-tag-group="${CSS.escape(tag)}"]`);
const groupToggle = (tag: string) => groupEl(tag)?.querySelector<HTMLButtonElement>("button[aria-expanded]") ?? null;
const groupLinks = (tag: string) => [...(groupEl(tag)?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])]
  .filter((a) => !a.closest("[inert]"))
  .map((a) => /\/persona\/([^?]+)/.exec(a.getAttribute("href") ?? "")?.[1]);
const allSidebarChatLinks = () => [...host.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]')]
  .map((a) => /\/persona\/([^?]+)/.exec(a.getAttribute("href") ?? "")?.[1])
  .filter((id): id is string => Boolean(id) && id !== "new");
const setInput = (input: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  localStorage.clear();
  setRecentCount(5);
  await initI18n("zh-Hans");
  writes = [];
  failPut = false;
  conflictGroupWrite = false;
  lostListResponse = undefined;
  plansBody = {};
  directionTree = undefined;
  assistantBody = {
    manager: "assistant",
    machine_id: "hub",
    main: "main",
    leaders: ["lead-1"],
    conversation_tag_filters: null,
    conversation_groups_conditional: true,
    conversations: [
      conv("main", "Persona", { updated_at: "2026-12-01T10:10:00Z" }),
      conv("lead-1", "Pinned direction", { tags: ["planning"], updated_at: "2026-12-01T10:09:00Z" }),
      conv("c-both", "Roadmap & travel", { tags: ["trip", "planning"], updated_at: "2026-12-01T10:08:00Z" }),
      conv("c-plan", "Quarterly plan", { tags: ["planning"], state: "unread", status: "done", updated_at: "2026-12-01T10:07:00Z" }),
      conv("c-trip", "Kyoto itinerary", { tags: ["trip"], updated_at: "2026-12-01T10:06:00Z" }),
      conv("c-plain", "General chat", { updated_at: "2026-12-01T10:05:00Z" }),
      conv("c-archived", "Old trip", { tags: ["trip"], archived: true, updated_at: "2026-12-01T10:04:00Z" }),
    ],
  };
  const expectedMatches = (expected: AssistantInfo["conversation_groups"]) => Array.isArray(expected) && sameGroups(expected, conversationGroups(assistantBody));
  const rejected = (error = "conversation groups changed") => Promise.resolve(Response.json({ error }, { status: 409 }));
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
    const path = new URL(url, "http://hub.example.com").pathname;
    if (path === "/api/v1/assistant" && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as Partial<AssistantInfo>;
      writes.push(body);
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      assistantBody = { ...assistantBody, ...body };
      return Promise.resolve(Response.json(assistantBody));
    }
    // Atomic whole-list writes compare the exact effective snapshot before replacing it.
    if (path === "/api/v1/assistant/conversation-groups" && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as {
        conversation_groups?: AssistantInfo["conversation_groups"];
        expected_conversation_groups?: AssistantInfo["conversation_groups"];
      };
      writes.push(body);
      if (conflictGroupWrite) {
        conflictGroupWrite = false;
        assistantBody = { ...assistantBody, conversation_groups: [{ tag: "remote", color: "purple" }] };
        return Promise.resolve(new Response(JSON.stringify({ error: "conversation groups changed" }), { status: 409, headers: { "Content-Type": "application/json" } }));
      }
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      if (!expectedMatches(body.expected_conversation_groups)) return rejected(`list changed: ${body.expected_conversation_groups?.[0]?.tag}`);
      assistantBody = { ...assistantBody, conversation_groups: body.conversation_groups };
      if (lostListResponse === "unknown") return Promise.resolve(Response.json({ code: "timeout", delivered: "unknown" }, { status: 504 }));
      if (lostListResponse === "drop") return Promise.reject(new TypeError("Failed to fetch"));
      return Promise.resolve(Response.json({ ok: true, changed: true }));
    }
    // the hub's group routes (convtags): a move changes the chat's group tags and adds a new group at the end
    const moved = /^\/api\/v1\/assistant\/conversations\/([^/]+)\/group$/.exec(path);
    if (moved && init?.method === "PUT") {
      const body = JSON.parse(String(init.body ?? "{}")) as { group: string; color?: string; expected_conversation_groups?: AssistantInfo["conversation_groups"] };
      writes.push({ move: moved[1], ...body });
      if (!expectedMatches(body.expected_conversation_groups)) return rejected();
      if (failPut) return Promise.resolve(new Response(JSON.stringify({ error: "offline" }), { status: 503, headers: { "Content-Type": "application/json" } }));
      const groups = conversationGroups(assistantBody);
      assistantBody = {
        ...assistantBody,
        conversation_groups: body.group && !groups.some((g) => g.tag === body.group) ? [...groups, { tag: body.group, color: body.color as "blue" }] : assistantBody.conversation_groups,
        conversations: assistantBody.conversations.map((c) => (c.session_id === moved[1] ? { ...c, tags: movedTags(c.tags, groups, body.group) } : c)),
      };
      return Promise.resolve(Response.json({ ok: true, changed: true }));
    }
    if (path === "/api/v1/assistant/conversation-groups/rename" && init?.method === "POST") {
      const body = JSON.parse(String(init.body)) as { from: string; to: string; expected_conversation_groups?: AssistantInfo["conversation_groups"] };
      writes.push({ rename: body });
      if (!expectedMatches(body.expected_conversation_groups)) return rejected();
      const { from, to } = body;
      const groups = conversationGroups(assistantBody);
      if (!groups.some(g => g.tag === from)) return rejected();
      const renamed = (tags: string[]) => [...new Set(tags.map(x => x === from ? to : x))];
      assistantBody = {
        ...assistantBody, conversation_groups: groups.map(g => g.tag === from ? { ...g, tag: to } : g),
        conversation_tag_filters: assistantBody.conversation_tag_filters?.includes(from) ? renamed(assistantBody.conversation_tag_filters) : assistantBody.conversation_tag_filters,
        conversations: assistantBody.conversations.map(c => c.tags?.includes(from) ? { ...c, tags: renamed(c.tags) } : c),
      };
      return Promise.resolve(Response.json({ ok: true, changed: true }));
    }
    if (path === "/api/v1/assistant") return Promise.resolve(Response.json(assistantBody));
    if (directionTree && url.endsWith("/assistant/directions/tree?conversation_homes=1")) return Promise.resolve(Response.json(directionTree));
    if (path === "/api/v1/assistant/conversations/main/feed") return Promise.resolve(Response.json({ items: [], plans: plansBody, task_cards: [] }));
    if (path === "/api/v1/machines") return Promise.resolve(Response.json({ machines: [{ id: "hub", name: "Hub", online: true }] }));
    return Promise.resolve(Response.json({}));
  }));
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
  resetDirectionTree();
  getFeedState().plans = {};
  delete getFeedState().feeds["main"];
  delete getFeedState().taskCards["main"];
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function showSidebar(route: Parameters<typeof Sidebar>[0]["route"] = { name: "home" }, withToasts = false) {
  await act(async () => root.render(<><Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />{withToasts && <Toasts />}</>));
  await flush();
}

async function renderSidebar(route?: Parameters<typeof Sidebar>[0]["route"], withToasts = false) {
  await act(() => refresh());
  await showSidebar(route, withToasts);
}

describe("Sidebar Recent keeps the open conversation in view", () => {
  const row = (id: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${id}"]`);
  const recentIds = () => [...(host.querySelector('a[href="/history"]')?.parentElement
    ?.querySelectorAll<HTMLAnchorElement>('a[href^="/persona/"]') ?? [])].map((a) => a.pathname.split("/").at(-1));
  const toggle = (label: string) => [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
    .find((button) => button.textContent === label);
  const top = ["recent-a", "recent-b", "recent-c", "recent-d", "recent-e"];
  const overflow = () => {
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona"),
      conv("lead-1", "Pinned direction"),
      conv("tagged", "Tagged chat", { tags: ["trip"] }),
      ...top.map((id) => conv(id, id)),
      conv("older", "Older chat", { updated_at: "2026-11-01T10:00:00Z" }),
    ];
  };

  it("opens both folds for each selected older chat and restores the five rows on departure", async () => {
    overflow();
    assistantBody.conversations.push(conv("older-2", "Another older chat", { updated_at: "2026-10-01T10:00:00Z" }));
    plansBody = { review: { id: "review", conversation: "older", state: "open", created_at: AT, tasks: [] } };
    localStorage.setItem("fold:persona", "1");
    localStorage.setItem("fold:recent-chats", "1");
    await renderSidebar();
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("false");

    await showSidebar({ name: "persona", sid: "older" });
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(row("older")?.getAttribute("aria-current")).toBe("page");
    expect(row("older")?.closest("[inert]")).toBeNull();
    expect(recentIds()).toEqual(["older", ...top]);
    expect(host.querySelector("[data-direction-counts]")?.textContent).toBe(t("sidebar.leader_needs_you", { count: 1 }));
    expect(localStorage.getItem("fold:persona")).toBe("1");
    expect(localStorage.getItem("fold:recent-chats")).toBe("1");

    act(() => toggle(t("sidebar.recent_chats"))!.click());
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle(t("sidebar.persona_chats"))!.click());
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("false");
    await showSidebar({ name: "persona", sid: "older-2" });
    expect(toggle(t("sidebar.persona_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle(t("sidebar.recent_chats"))?.getAttribute("aria-expanded")).toBe("true");
    expect(row("older-2")?.getAttribute("aria-current")).toBe("page");
    expect(recentIds()).toEqual(["older-2", ...top]);

    await showSidebar({ name: "persona", sid: top[0] });
    expect(recentIds()).toEqual(top);
    expect(row("older")).toBeNull();
    expect(row(top[0])?.getAttribute("aria-current")).toBe("page");
    expect(host.querySelector("[data-direction-counts]")).toBeNull();
    expect(writes).toEqual([]);
  });

  it("leaves the main chat, new chat, pinned directions, pinned tags, and the top five in their existing places", async () => {
    overflow();
    await renderSidebar();
    for (const sid of ["main", "lead-1", "tagged", top[4]!]) {
      await showSidebar({ name: "persona", sid });
      expect(recentIds()).toEqual(top);
      if (sid !== "main") expect(host.querySelectorAll(`a[href="/persona/${sid}"][aria-current="page"]`)).toHaveLength(1);
    }
    await showSidebar({ name: "persona-new" });
    expect(recentIds()).toEqual(top);
  });

  it.each([
    { id: "task", extra: { origin: "task" }, fromStore: false, withDirection: true },
    { id: "background", extra: { origin: "task" }, fromStore: false, withDirection: false },
    { id: "archived", extra: { archived: true }, fromStore: true, withDirection: true },
    { id: "archived", extra: { archived: true }, fromStore: false, withDirection: false },
  ])("shows the open $id chat with an empty Recent list (live only: $fromStore, grouped: $withDirection)", async ({ id, extra, fromStore, withDirection }) => {
    const selected = conv(id, "Opened from history", extra);
    if (!withDirection) assistantBody.leaders = [];
    if (id === "background") assistantBody.background_supervisor = id;
    assistantBody.conversations = [conv("main", "Persona"), ...(withDirection ? [conv("lead-1", "Pinned direction")] : [])];
    if (!fromStore) assistantBody.conversations.push(selected);
    await renderSidebar({ name: "persona", sid: id });
    if (fromStore) {
      expect(row(id)).toBeNull();
      await act(async () => { upsertSession(selected); });
    }
    expect(recentIds()).toEqual([id]);
    expect(row(id)?.getAttribute("aria-current")).toBe("page");
    expect(row(id)?.hasAttribute("data-arrange-row")).toBe(false);
    await showSidebar({ name: "persona" });
    expect(row(id)).toBeNull();
  });

  it("reveals a folded Code projects row in Other and shows a filtered task in Recent", async () => {
    overflow();
    assistantBody.conversations.push(conv("task", "Scheduled task chat", { origin: "task" }));
    localStorage.setItem(CODE_PROJECTS_LABS_KEY, "1");
    localStorage.setItem(CODE_PROJECTS_VIEW_KEY, "1");
    localStorage.setItem("fold:agents", "1");
    localStorage.setItem("fold:code-projects-other", "1");
    await renderSidebar({ name: "persona", sid: "older" });
    expect(row("older")?.getAttribute("aria-current")).toBe("page");
    expect(row("older")?.closest("[data-code-project-other]")).toBeTruthy();
    expect(row("older")?.closest("[inert]")).toBeNull();
    expect(toggle(t("sidebar.recent_chats"))).toBeUndefined();
    expect(localStorage.getItem("fold:agents")).toBe("1");

    await showSidebar({ name: "persona", sid: "task" });
    expect(recentIds()).toEqual(["task"]);
    expect(row("task")?.getAttribute("aria-current")).toBe("page");
    expect(row("task")?.closest("[data-code-project-other]")).toBeNull();
  });

  it("keeps the open older chat's standard menu actions available", async () => {
    overflow();
    await renderSidebar({ name: "persona", sid: "older" });
    const older = row("older")!;
    expect(older.getAttribute("aria-current")).toBe("page");
    act(() => { older.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    const menu = document.querySelector('[role="menu"]');
    expect(menu?.textContent).toContain(t("conversation-menu.rename"));
    expect(menu?.textContent).toContain(t("conversation-menu.archive"));
    expect(menu?.textContent).toContain(t("conversation-menu.make_leader"));
    expect(menu?.textContent).not.toContain(t("conversation-order.menu_move_up"));
  });

  it("keeps reorder gestures and order writes on the ordinary rows", async () => {
    overflow();
    assistantBody.conversation_tag_filters = null;
    assistantBody.conversation_order = [...top];
    await renderSidebar({ name: "persona", sid: "older" });
    const older = row("older")!;
    expect(older.getAttribute("aria-current")).toBe("page");
    expect(older.hasAttribute("data-arrange-row")).toBe(false);
    expect(row("recent-a")?.dataset.arrangeRow).toBe("recent-a");
    preloadHoldArrange();
    await flush();
    const hit = vi.fn((): Element => older);
    const point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
    Object.defineProperty(document, "elementFromPoint", { configurable: true, value: hit });
    const pointer = (target: EventTarget, type: string) => target.dispatchEvent(new PointerEvent(type, {
      bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1,
    }));
    vi.useFakeTimers();
    try {
      act(() => {
        pointer(older, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
      });
      expect(older.hasAttribute("data-arrange-lifted")).toBe(false);
      act(() => pointer(window, "pointerup"));
      act(() => {
        pointer(row("recent-a")!, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
        pointer(window, "pointermove");
      });
      expect(row("recent-a")?.hasAttribute("data-arrange-lifted")).toBe(true);
      expect(older.hasAttribute("data-arrange-over")).toBe(false);
      await act(async () => { pointer(window, "pointerup"); await vi.runOnlyPendingTimersAsync(); });
      expect(writes).toEqual([]);
      expect(getState().assistant?.conversation_order).toEqual(top);

      hit.mockReturnValue(row("recent-c")!);
      await act(async () => {
        pointer(row("recent-a")!, "pointerdown");
        vi.advanceTimersByTime(HOLD_MS);
        pointer(window, "pointermove");
        pointer(window, "pointerup");
        await vi.runOnlyPendingTimersAsync();
      });
      expect(writes).toEqual([{ conversation_order: ["recent-b", "recent-c", "recent-a", "recent-d", "recent-e", "tagged", "older"] }]);
    } finally {
      vi.useRealTimers();
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
    }
  });
});

describe("Sidebar collapsible pinned tag groups", () => {
  it("keeps the history footer in Recent when tags group every recent chat", async () => {
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    assistantBody.conversations = assistantBody.conversations.filter((c) => c.session_id !== "c-plain");
    localStorage.setItem("fold:recent-chats", "1");
    await renderSidebar();

    const recent = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent === t("sidebar.recent_chats"))!;
    const help = () => host.querySelector(`button[aria-label="${t("ui-atoms.about", { name: t("sidebar.recent_chats") })}"]`);
    expect(recent.getAttribute("aria-expanded")).toBe("false");
    expect(help()).toBeNull();
    expect(host.querySelector('a[href="/history"]')).toBeNull();
    expect(groupLinks("trip")).toContain("c-trip");
    act(() => recent.click());
    const footer = host.querySelector<HTMLAnchorElement>('a[href="/history"]')!;
    expect(footer.textContent).toContain(t("sidebar.view_all_chats"));
    expect(footer.parentElement!.children).toHaveLength(1);
    expect(footer.closest("[data-tag-group]")).toBeNull();
    expect(recent.parentElement!.parentElement!.contains(help())).toBe(true);
  });

  it("renders no tag groups by default when conversation_tag_filters is null, empty, or unsupported", async () => {
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);
    expect(allSidebarChatLinks()).toEqual(["lead-1", "c-both", "c-plan", "c-trip", "c-plain"]);

    assistantBody.conversation_tag_filters = [];
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);

    delete assistantBody.conversation_tag_filters;
    await renderSidebar();
    expect(host.querySelectorAll("[data-tag-group]")).toHaveLength(0);
    expect(host.querySelector("[data-conversation-group-editor]")).toBeNull();
  });

  it("groups conversations by first matching pinned tag, preserves main/leaders/ungrouped, and handles empty groups", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip", "reading"];
    await renderSidebar();

    expect([...host.querySelectorAll<HTMLElement>("[data-tag-group]")].map((el) => el.dataset.tagGroup)).toEqual(["planning", "trip", "reading"]);
    // c-both carries ["trip", "planning"] -> appears ONLY in "planning" (first pinned match), never duplicated.
    expect(groupLinks("planning")).toEqual(["c-both", "c-plan"]);
    expect(groupLinks("trip")).toEqual(["c-trip"]);
    // An empty group starts collapsed with count 0; opening it shows where chats can be dragged.
    expect(groupToggle("reading")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupEl("reading")?.textContent).toContain("0");
    act(() => groupToggle("reading")!.click());
    await flush();
    expect(groupToggle("reading")?.getAttribute("aria-expanded")).toBe("true");
    expect(groupEl("reading")?.textContent).toContain(t("conversation-groups.drop_here"));

    // Main chat stays pinned, leader stays in Pinned, archived stays hidden, ungrouped chat stays in Recent, and no chat id duplicates.
    expect(host.querySelector('a[aria-description="Persona 主对话"]')).not.toBeNull();
    const visibleIds = allSidebarChatLinks();
    expect(visibleIds).toEqual(["lead-1", "c-both", "c-plan", "c-trip", "c-plain"]);
    expect(new Set(visibleIds).size).toBe(visibleIds.length);
  });

  it("includes older tagged conversations beyond recentCount inside their pinned tag group", async () => {
    setRecentCount(5);
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona", { updated_at: "2026-12-01T10:20:00Z" }),
      conv("u1", "Recent 1", { updated_at: "2026-12-01T10:16:00Z" }),
      conv("u2", "Recent 2", { updated_at: "2026-12-01T10:15:00Z" }),
      conv("u3", "Recent 3", { updated_at: "2026-12-01T10:14:00Z" }),
      conv("u4", "Recent 4", { updated_at: "2026-12-01T10:13:00Z" }),
      conv("u5", "Recent 5", { updated_at: "2026-12-01T10:12:00Z" }),
      conv("u6", "Recent 6", { updated_at: "2026-12-01T10:11:00Z" }),
      conv("c-old-trip", "Archived-age trip", { tags: ["trip"], updated_at: "2026-12-01T10:01:00Z" }),
    ];
    await renderSidebar();
    // c-old-trip is older than the 5-chat Recent window, yet stays visible under its pinned tag group.
    expect(groupLinks("trip")).toEqual(["c-old-trip"]);
    // Recent holds the 5 newest ungrouped chats (u1..u5), capping u6.
    expect(allSidebarChatLinks()).toEqual(["c-old-trip", "u1", "u2", "u3", "u4", "u5"]);
  });

  it("tallies only drawn chats in Persona chats header: excludes hidden truncated ungrouped chats while counting older pinned-group chats", async () => {
    setRecentCount(5);
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["trip"];
    assistantBody.conversations = [
      conv("main", "Persona", { updated_at: "2026-12-01T10:20:00Z" }),
      conv("u1", "Visible Recent 1", { updated_at: "2026-12-01T10:16:00Z" }),
      conv("u2", "Visible Recent 2", { updated_at: "2026-12-01T10:15:00Z" }),
      conv("u3", "Visible Recent 3", { updated_at: "2026-12-01T10:14:00Z" }),
      conv("u4", "Visible Recent 4", { updated_at: "2026-12-01T10:13:00Z" }),
      conv("u5", "Visible Recent 5", { updated_at: "2026-12-01T10:12:00Z" }),
      // Truncated beyond recentCount and not in any pinned tag group -> never drawn in sidebar.
      conv("u6", "Hidden Ungrouped", { updated_at: "2026-12-01T10:11:00Z" }),
      // Beyond recentCount too, but unread -> drawn under Recent all the same (#28535), so counted.
      conv("u7", "Unread Ungrouped", { state: "unread", status: "done", updated_at: "2026-12-01T10:10:00Z" }),
      // Older than recentCount, but rendered inside the pinned "trip" group -> must stay counted.
      conv("c-old-trip", "Older Pinned Trip", { tags: ["trip"], updated_at: "2026-12-01T10:01:00Z" }),
    ];
    plansBody = {
      pVisibleRecent: { id: "pVisibleRecent", conversation: "u1", state: "open", created_at: AT, tasks: [] },
      pHiddenUngrouped: { id: "pHiddenUngrouped", conversation: "u6", state: "open", created_at: AT, tasks: [] },
      pUnreadUngrouped: { id: "pUnreadUngrouped", conversation: "u7", state: "open", created_at: AT, tasks: [] },
      pOldPinnedTag: { id: "pOldPinnedTag", conversation: "c-old-trip", state: "open", created_at: AT, tasks: [] },
    };
    await renderSidebar();

    expect(host.querySelector('a[href="/persona/u6"]')).toBeNull();
    expect(host.querySelector('a[href="/persona/u1"]')).not.toBeNull();
    expect(host.querySelector('a[href="/persona/u7"]')).not.toBeNull();
    expect(host.querySelector('a[href="/persona/c-old-trip"]')).not.toBeNull();

    // Header must count u1 and u7 (visible Recent) + c-old-trip (drawn in pinned group) = 3, excluding hidden u6.
    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 3 }));

    // Folding Recent hides u1 and u7 -> header drops to 1 (c-old-trip only).
    const recentToggle = [...host.querySelectorAll<HTMLButtonElement>('[role="heading"] button')].find((b) => b.textContent?.includes(t("sidebar.recent_chats")))!;
    act(() => recentToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));
  });

  it("keeps a fold independent when a group name matches an object property", async () => {
    assistantBody.conversation_groups = [{ tag: "constructor", color: "green" }, { tag: "trip", color: "blue" }];
    assistantBody.conversations = [conv("main", "Persona"), conv("code", "Code", { tags: ["constructor"] }), conv("trip", "Trip", { tags: ["trip"] })];
    await renderSidebar();
    expect(groupLinks("constructor")).toEqual(["code"]);
    act(() => groupToggle("constructor")!.click());
    await flush();
    expect(groupToggle("constructor")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupLinks("trip")).toEqual(["trip"]);
    act(() => root.render(<Sidebar route={{ name: "persona", sid: "code" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("constructor")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem("fold:" + tagGroupFoldKey("constructor"))).toBe("1");
  });

  it("excludes folded pinned tag groups from Persona chats header tally and restores them on expand or active-chat reveal", async () => {
    assistantBody.leaders = [];
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    plansBody = {
      pPlan: { id: "pPlan", conversation: "c-plan", state: "open", created_at: AT, tasks: [] },
      pTrip: { id: "pTrip", conversation: "c-trip", state: "open", created_at: AT, tasks: [] },
    };
    await renderSidebar();

    const headerTally = () => host.querySelector<HTMLElement>("[data-sidebar-rows] [data-direction-counts]")?.textContent ?? "";
    const groupNeedsYouTally = (tag: string) => groupEl(tag)?.querySelector('[data-testid="state-tally"] [data-state="needs_you"]')?.textContent ?? null;

    // Both groups expanded: header counts c-plan + c-trip = 2; neither group shows a folded tally.
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));
    expect(groupNeedsYouTally("planning")).toBeNull();

    // Fold "planning": its rows hide, its own heading shows needs_you=1, and Persona chats header drops to 1 (c-trip only).
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");
    expect(groupLinks("planning")).toEqual([]);
    expect(groupNeedsYouTally("planning")).toBe("1");
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Folding the whole Persona chats section still preserves the folded UnreadTally for hidden unread chats (c-plan).
    const personaToggle = [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")].find((b) => b.textContent?.includes(t("sidebar.persona_chats")))!;
    act(() => personaToggle.click());
    await flush();
    expect(personaToggle.getAttribute("aria-expanded")).toBe("false");
    expect(personaToggle.parentElement?.querySelector('[data-testid="state-tally"] [data-state="unread"]')?.textContent).toBe("1");
    act(() => personaToggle.click());
    await flush();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    // Re-expanding "planning" hides its folded tally and restores Persona chats header to 2.
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(groupLinks("planning")).toEqual(["lead-1", "c-both", "c-plan"]);
    expect(groupNeedsYouTally("planning")).toBeNull();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));

    // Fold "planning" again, then navigate to c-plan: active-chat reveal opens the group without overwriting localStorage
    // and immediately restores Persona chats header tally to 2.
    act(() => groupToggle("planning")!.click());
    await flush();
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 1 }));

    act(() => root.render(<Sidebar route={{ name: "persona", sid: "c-plan" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    expect(groupNeedsYouTally("planning")).toBeNull();
    expect(headerTally()).toBe(t("sidebar.leader_needs_you", { count: 2 }));
  });

  it("persists collapse/expand state to localStorage, shows folded unread tally, and auto-reveals active chat", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    await renderSidebar();

    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    act(() => groupToggle("planning")!.click());
    await flush();

    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
    // Folded group shows its unread tally (c-plan is unread).
    expect(groupEl("planning")?.querySelector('[data-testid="state-tally"] [data-state="unread"]')?.textContent).toBe("1");

    // Remount keeps "planning" folded from localStorage.
    act(() => root.unmount());
    root = createRoot(host);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("false");

    // Navigating to a conversation inside the folded group opens it without overwriting localStorage.
    act(() => root.render(<Sidebar route={{ name: "persona", sid: "c-both" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(groupToggle("planning")?.getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(`fold:${tagGroupFoldKey("planning")}`)).toBe("1");
  });

  it("respects custom conversation_order within tag groups", async () => {
    assistantBody.conversation_tag_filters = ["planning", "trip"];
    assistantBody.conversation_order = ["c-plan", "c-both"];
    await renderSidebar();
    expect(groupLinks("planning")).toEqual(["c-plan", "c-both"]);
  });

  it("localizes tag group copy in en, zh-Hans, and ja", async () => {
    assistantBody.conversation_tag_filters = ["reading"];
    await renderSidebar();
    for (const [lang, expectedEmpty] of [
      ["en", "Drag chats here"],
      ["zh-Hans", "把对话拖到这里"],
      ["ja", "ここにチャットをドラッグ"],
    ] as const) {
      await initI18n(lang);
      act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
      await flush();
      if (groupToggle("reading")?.getAttribute("aria-expanded") === "false") {
        act(() => groupToggle("reading")!.click());
        await flush();
      }
      expect(groupEl("reading")?.textContent).toContain(expectedEmpty);
    }
  });
});

describe.each([false, true])("Sidebar conversation groups (#25940, derived=%s)", derived => {
  beforeEach(() => { writeSidebarDerivedNav(derived); });
  const writeIds = () => vi.mocked(fetch).mock.calls.filter(([, init]) => ["POST", "PUT"].includes(init?.method ?? "")).map(([, init]) => new Headers(init?.headers).get(OP_HEADER));
  const row = (id: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${id}"]`);
  const openMenu = async (id: string) => {
    act(() => { row(id)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
  };
  const menuItem = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('[role="menu"] button')].find((b) => b.textContent?.includes(label));
  const choose = async (label: string) => {
    act(() => menuItem(label)!.click());
    await flush();
  };
  const openCapsule = async (tag: string) => {
    await act(async () => { groupToggle(tag)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
  };
  const editCapsule = async (tag: string) => {
    await act(async () => { host.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.edit_named", { name: tag })}"]`)!.click(); });
    await flush();
  };
  const twoGroups = () => ([{ tag: "planning", color: "blue" }, { tag: "trip", color: "green" }] as const).map(g => ({ ...g }));
  const editor = (mode: "new" | "edit") => document.querySelector<HTMLElement>(`[data-conversation-group-editor="${mode}"]`);
  const enter = async (input: HTMLInputElement, value: string) => {
    act(() => setInput(input, value));
    act(() => { input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })); });
    await flush();
  };

  it("moves a chat into a new group, into another group and out again from its menu", async () => {
    assistantBody.conversation_groups = [{ tag: "trip", color: "green" }];
    await renderSidebar();
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);

    await openMenu("c-plain");
    expect(menuItem(t("conversation-groups.remove_from_group"))).toBeUndefined();
    await choose(t("conversation-groups.new_group"));
    // c-both carries planning but is in trip already, so only c-plan would join a planning group
    act(() => setInput(editor("new")!.querySelector("input")!, "planning"));
    await flush();
    expect(editor("new")!.textContent).toContain(t("conversation-groups.others_join", { count: 1, name: "planning" }));
    await enter(editor("new")!.querySelector("input")!, "reading");
    expect(writes.at(-1)).toEqual({ move: "c-plain", group: "reading", color: "blue", expected_conversation_groups: [{ tag: "trip", color: "green" }] });
    expect(groupLinks("reading")).toEqual(["c-plain"]);
    expect(editor("new")).toBeNull();

    await openMenu("c-plain");
    await choose(t("conversation-groups.move_to_group"));
    await choose("trip");
    expect(writes.at(-1)).toEqual({ move: "c-plain", group: "trip", expected_conversation_groups: [{ tag: "trip", color: "green" }, { tag: "reading", color: "blue" }] });
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip", "c-plain"]);
    expect(groupLinks("reading")).toEqual([]);

    await openMenu("c-plain");
    await choose(t("conversation-groups.remove_from_group"));
    expect(writes.at(-1)).toEqual({ move: "c-plain", group: "", expected_conversation_groups: [{ tag: "trip", color: "green" }, { tag: "reading", color: "blue" }] });
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);
    // the main chat and a pinned direction have no group items
    await openMenu("lead-1");
    expect(menuItem(t("conversation-groups.new_group"))).toBeUndefined();
  });

  it("moves a conversation tree from its row menu and reserves the disclosure column only in its current group", async () => {
    const groups = twoGroups();
    assistantBody.conversation_groups = groups;
    writeSidebarConversationTreeEnabled(true);
    directionTree = { directions: [], conversations: [{
      id: "c-both", name: "", running: true, counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
      sessions: [{ machine_id: "hub", session_id: "worker", title: "Trip notes", state: "working", source: "leader" }],
    }] };
    await renderSidebar();
    const slot = (id: string) => row(id)?.closest(".group\\/row")?.querySelector<HTMLElement>("[data-conversation-slot]");
    expect(slot("c-both")?.dataset.conversationSlot).toBe("disclosure");
    expect(slot("c-plan")?.dataset.conversationSlot).toBe("spacer");
    expect(slot("c-trip")).toBeNull();
    act(() => slot("c-both")!.click());
    await flush();
    expect(groupEl("planning")?.querySelector('a[href="/s/hub/worker"]')).not.toBeNull();

    await openMenu("c-both");
    await choose(t("conversation-groups.move_to_group"));
    await choose("trip");
    expect(writes).toEqual([{ move: "c-both", group: "trip", expected_conversation_groups: groups }]);
    expect(groupLinks("trip")).toContain("c-both");
    expect(slot("c-both")?.dataset.conversationSlot).toBe("disclosure");
    expect(slot("c-trip")?.dataset.conversationSlot).toBe("spacer");
    expect(slot("c-plan")).toBeNull();
  });

  it("recolors, renames and ungroups a group from its capsule", async () => {
    assistantBody.conversation_groups = [{ tag: "planning", color: "blue" }, { tag: "trip", color: "green" }];
    await renderSidebar();
    const edit = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.edit_named", { name: "planning" })}"]`)!;
    act(() => edit.click());
    await flush();
    act(() => editor("edit")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.color_pink")}"]`)!.click());
    await flush();
    expect(writes.at(-1)).toEqual({ conversation_groups: [{ tag: "planning", color: "pink" }, { tag: "trip", color: "green" }], expected_conversation_groups: [{ tag: "planning", color: "blue" }, { tag: "trip", color: "green" }] });

    await enter(editor("edit")!.querySelector("input")!, "plans");
    expect(writes.at(-1)).toEqual({ rename: { from: "planning", to: "plans", expected_conversation_groups: [{ tag: "planning", color: "pink" }, { tag: "trip", color: "green" }] } });
    expect(writeIds().every(Boolean)).toBe(true);
    expect(new Set(writeIds()).size).toBe(2);
    expect(groupLinks("plans")).toEqual(["c-both", "c-plan"]);
    expect(groupEl("planning")).toBeNull();

    const capsule = groupEl("trip")!.querySelector<HTMLButtonElement>("[data-arrange-group-head]")!;
    act(() => { capsule.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 10, clientY: 10 })); });
    await flush();
    await choose(t("conversation-groups.ungroup"));
    expect(writes.at(-1)).toEqual({ conversation_groups: [{ tag: "plans", color: "pink" }], expected_conversation_groups: [{ tag: "plans", color: "pink" }, { tag: "trip", color: "green" }] });
    expect(groupEl("trip")).toBeNull();
    // its chat keeps the tag and is back among the ungrouped
    expect(allSidebarChatLinks()).toContain("c-trip");
  });

  it("reconciles a 409 with the remote whole-list snapshot instead of restoring stale optimistic state", async () => {
    assistantBody.conversation_groups = [{ tag: "planning", color: "blue" }];
    await renderSidebar();
    conflictGroupWrite = true;
    const edit = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.edit_named", { name: "planning" })}"]`)!;
    act(() => edit.click());
    await flush();
    act(() => editor("edit")!.querySelector<HTMLButtonElement>(`button[aria-label="${t("conversation-groups.color_pink")}"]`)!.click());
    await flush();
    expect(assistantBody.conversation_groups).toEqual([{ tag: "remote", color: "purple" }]);
    expect(groupEl("remote")).not.toBeNull();
    expect(groupEl("planning")).toBeNull();
  });

  it.each(["retry refused", "unknown", "unknown then list changed"])("only offers Undo for a confirmed ungroup: %s", async delivery => {
    const tag = `${derived ? "B" : "A"} ${delivery}`;
    const before = [{ tag, color: "blue" } as const];
    assistantBody.conversation_groups = before;
    await renderSidebar(undefined, true);
    await openCapsule(tag);
    vi.mocked(fetch).mockClear();
    const refused = delivery === "retry refused";
    lostListResponse = refused ? "drop" : "unknown";
    await choose(t("conversation-groups.ungroup"));
    const reads = () => vi.mocked(fetch).mock.calls.filter(([url]) => url === "/api/v1/assistant");
    await act(async () => { await vi.waitFor(() => expect(reads()).toHaveLength(1), { timeout: 3000 }); });
    expect(getState().assistant?.conversation_groups).toEqual([]);
    expect(groupEl(tag)).toBeNull();
    expect(new Headers(reads()[0][1]?.headers).get(MANAGER_HEADER)).toBe("assistant");
    expect(new Headers(reads()[0][1]?.headers).has("If-None-Match")).toBe(false);
    expect(writes).toEqual(Array(refused ? 2 : 1).fill({ conversation_groups: [], expected_conversation_groups: before }));
    const ids = writeIds();
    expect(ids[0]).toBeTruthy();
    expect(new Set(ids).size).toBe(1);
    const undo = [...document.querySelectorAll<HTMLButtonElement>('[aria-live="polite"] button')].find(b =>
      b.textContent === t("conversation-groups.undo") && b.parentElement?.textContent?.includes(t("conversation-groups.ungrouped", { name: tag })));
    if (refused) {
      expect(undo).toBeUndefined();
      expect(document.body.textContent).toContain(t("conversation-groups.save_failed", { error: `list changed: ${tag}` }));
      return;
    }
    expect(undo).toBeDefined();
    lostListResponse = undefined;
    if (delivery === "unknown then list changed") {
      assistantBody.conversation_groups = twoGroups();
      await act(async () => { await refreshAssistant(); });
    }
    await act(async () => { undo!.click(); });
    await flush();
    if (delivery === "unknown then list changed") {
      expect(writes).toHaveLength(1);
      expect(getState().assistant?.conversation_groups).toEqual(twoGroups());
    } else {
      expect(writes[1]).toEqual({ conversation_groups: before, expected_conversation_groups: [] });
      expect(writeIds()[1]).toBeTruthy();
      expect(writeIds()[1]).not.toBe(ids[0]);
      expect(groupEl(tag)).not.toBeNull();
    }
  });

  it.each([
    { target: "capsule", replaced: false }, { target: "row", replaced: false }, { target: "row", replaced: true },
  ])("binds a cross-group row move on pointerdown (target: $target; profile replaced: $replaced)", async ({ target, replaced }) => {
    assistantBody.conversation_groups = [{ tag: "trip", color: "green" }];
    await renderSidebar();
    preloadHoldArrange();
    await flush();
    const landing = () => target === "capsule" ? groupToggle("trip")! : row("c-trip")!;
    const point = Object.getOwnPropertyDescriptor(document, "elementFromPoint");
    Object.defineProperty(document, "elementFromPoint", { configurable: true, value: landing });
    const pointer = (target: EventTarget, type: string) => target.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, pointerType: "mouse", pointerId: 1 }));
    vi.useFakeTimers();
    try {
      const held = row("c-plain")!;
      act(() => { pointer(held, "pointerdown"); });
      if (replaced) await act(async () => { await refreshAssistant(); });
      expect(held).toBe(row("c-plain"));
      act(() => { vi.advanceTimersByTime(HOLD_MS); pointer(window, "pointermove"); });
      expect(landing().dataset.arrangeOver).toBe(target === "capsule" ? "into" : "before");
      await act(async () => { pointer(window, "pointerup"); await vi.runOnlyPendingTimersAsync(); });
    } finally {
      vi.useRealTimers();
      if (point) Object.defineProperty(document, "elementFromPoint", point);
      else Reflect.deleteProperty(document, "elementFromPoint");
    }
    await flush();
    expect(writes).toEqual(replaced ? [] : [{ move: "c-plain", group: "trip", expected_conversation_groups: [{ tag: "trip", color: "green" }] }]);
    expect(groupLinks("trip")).toEqual(replaced ? ["c-both", "c-trip"] : ["c-both", "c-trip", "c-plain"]);
  });

  it("creates the first group with an explicit [] even if the chat list has saved filters", async () => {
    assistantBody.conversation_groups = [];
    assistantBody.conversation_tag_filters = ["trip"];
    await renderSidebar();
    expect(groupEl("trip")).toBeNull();
    await openMenu("c-plain");
    await choose(t("conversation-groups.new_group"));
    await enter(editor("new")!.querySelector("input")!, "first");
    expect(writes).toEqual([{ move: "c-plain", group: "first", color: "blue", expected_conversation_groups: [] }]);
    expect(groupLinks("first")).toEqual(["c-plain"]);
  });

  describe("live conversation updates", () => {
    let socket: WebSocket;
    beforeEach(async () => {
      assistantBody.settings_revision = "rev-a";
      assistantBody.conversation_groups = twoGroups();
      await renderSidebar();
      vi.stubGlobal("WebSocket", class {
        constructor() { socket = this as unknown as WebSocket; }
        close() {}
      });
      act(() => connect());
    });
    afterEach(() => act(() => disconnect()));

    const chat = (id: string) => getState().assistant!.conversations.find(row => row.session_id === id)!;
    const push = async (id: string, change: Partial<Session>) => {
      const data = JSON.stringify({ type: "sessions_delta", machine_id: "hub", upsert: [{ ...chat(id), ...change }], remove: [] });
      await act(async () => {
        socket.onmessage!(new MessageEvent("message", { data }));
        await new Promise(resolve => requestAnimationFrame(resolve));
      });
      await flush();
    };
    const working = { state: "working", status: "working" } as const;

    it("keeps New group and its draft through another chat's status pushes", async () => {
      const profile = getState().assistant!;
      const target = chat("c-plain");
      await openMenu("c-plain");
      const create = menuItem(t("conversation-groups.new_group"))!;
      expect(create).toBeTruthy();
      await push("c-trip", working);
      expect(chat("c-trip").state).toBe("working");
      expect(chat("c-plain")).toBe(target);
      expect(getState().assistant).not.toBe(profile);
      expect(getState().assistant!.settings_revision).toBe(profile.settings_revision);
      expect(getState().assistant!.conversation_groups).toBe(profile.conversation_groups);
      act(() => create.click());
      await flush();
      expect(editor("new")).toBeTruthy();
      const field = editor("new")!.querySelector("input")!;
      act(() => setInput(field, "reading"));
      await push("c-trip", { state: "idle", status: "idle" });
      expect(editor("new")?.querySelector("input")?.value).toBe("reading");
      await enter(field, "reading");
      expect(writes).toEqual([{ move: "c-plain", group: "reading", color: "amber", expected_conversation_groups: twoGroups() }]);
      expect(groupLinks("reading")).toContain("c-plain");
    });

    it("does not replay stale tags from another row when moving a newly grouped chat", async () => {
      await push("c-plain", { tags: [] });
      await openMenu("c-plain");
      await choose(t("conversation-groups.new_group"));
      await enter(editor("new")!.querySelector("input")!, "reading");
      expect(chat("c-plain").tags).toEqual(["reading"]);
      await openMenu("c-plain");
      await choose(t("conversation-groups.move_to_group"));
      await push("c-trip", working);
      expect(chat("c-plain").tags).toEqual(["reading"]);
      await choose("trip");
      expect(writes).toHaveLength(2);
      expect(groupLinks("trip")).toContain("c-plain");
    });

    it("keeps the open move submenu usable through a status push", async () => {
      await openMenu("c-plain");
      await choose(t("conversation-groups.move_to_group"));
      await push("c-trip", working);
      expect(menuItem("trip")).toBeTruthy();
      await choose("trip");
      expect(writes).toEqual([{ move: "c-plain", group: "trip", expected_conversation_groups: twoGroups() }]);
      expect(groupLinks("trip")).toContain("c-plain");
    });

    it("keeps the capsule draft through a status push", async () => {
      await editCapsule("planning");
      const field = editor("edit")!.querySelector("input")!;
      act(() => setInput(field, "plans"));
      await push("c-trip", working);
      expect(editor("edit")?.querySelector("input")?.value).toBe("plans");
      await enter(field, "plans");
      expect(writes).toEqual([{ rename: { from: "planning", to: "plans", expected_conversation_groups: twoGroups() } }]);
    });

    it.each(["c-plain", "c-trip"])("retires an editor when tags change on %s", async id => {
      await openMenu("c-plain");
      await choose(t("conversation-groups.new_group"));
      expect(editor("new")).toBeTruthy();
      await push(id, { tags: ["changed"] });
      expect(editor("new")).toBeNull();
      expect(writes).toEqual([]);
    });
  });

  it("does not let an open row submenu borrow authority after a manager round trip", async () => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    await openMenu("c-plain");
    await choose(t("conversation-groups.move_to_group"));
    const old = menuItem("trip")!;
    expect(old).toBeDefined();
    await act(async () => { chooseManager("other"); chooseManager(null); await refreshAssistant(); });
    if (old.isConnected) await act(async () => { old.click(); });
    await flush();
    expect(writes).toEqual([]);
    expect(groupLinks("trip")).not.toContain("c-plain");
  });

  it("does not recolor, rename, or create from an editor after an identical-looking profile replaced its source", async () => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    await editCapsule("planning");
    const field = editor("edit")!.querySelector("input")!;
    act(() => setInput(field, "retired edit"));
    // Even a replacement that reuses every field (including the list references) retires the old editor.
    const before = getState().assistant;
    act(() => patchAssistant({}));
    expect(getState().assistant).not.toBe(before);
    expect(getState().assistant).toEqual(before);
    expect(editor("edit")).toBeNull();
    await openMenu("c-plain");
    await choose(t("conversation-groups.new_group"));
    const create = editor("new")!.querySelector("input")!;
    act(() => setInput(create, "retired creation"));
    await act(async () => { await refreshAssistant(); });
    expect(editor("new")).toBeNull();
    expect(writes).toEqual([]);
  });

  it.each([false, true])("binds the capsule menu order to the original list (profile replaced: %s)", async replaced => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    await openCapsule("trip");
    const up = menuItem(t("conversation-groups.move_up"))!;
    expect(up).toBeDefined();
    if (replaced) await act(async () => { await refreshAssistant(); });
    await act(async () => { up.click(); });
    await flush();
    expect(writes).toEqual(replaced ? [] : [{ conversation_groups: twoGroups().reverse(), expected_conversation_groups: twoGroups() }]);
  });

  it.each([false, true])("binds capsule reorder at dragstart (same-token pairing before drop: %s)", async repaired => {
    assistantBody.conversation_groups = twoGroups();
    await renderSidebar();
    const drag = (element: Element, type: string) => {
      const event = new MouseEvent(type, { bubbles: true, cancelable: true, clientY: -1 });
      Object.defineProperty(event, "dataTransfer", { value: { setData() {} } });
      element.dispatchEvent(event);
    };
    act(() => drag(groupToggle("trip")!, "dragstart"));
    const target = groupEl("planning")!;
    act(() => drag(target, "dragover"));
    expect(target.querySelector('[data-group-drop-line="before"]')).not.toBeNull();
    if (repaired) await act(async () => { setPairedToken(getToken()); await refreshAssistant(); });
    act(() => drag(target, "drop"));
    await flush();
    expect(writes).toEqual(repaired ? [] : [{ conversation_groups: twoGroups().reverse(), expected_conversation_groups: twoGroups() }]);
  });

  it("draws an older hub's filter entries as groups without offering to change them", async () => {
    delete assistantBody.conversation_groups_conditional;
    assistantBody.conversation_tag_filters = ["trip"];
    await renderSidebar();
    expect(groupLinks("trip")).toEqual(["c-both", "c-trip"]);
    expect(host.querySelector(`button[aria-label="${t("conversation-groups.edit_named", { name: "trip" })}"]`)).toBeNull();
    await openMenu("c-plain");
    expect(menuItem(t("conversation-groups.new_group"))).toBeUndefined();
  });
});
