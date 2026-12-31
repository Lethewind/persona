// @vitest-environment jsdom
// A 常驻 row's disclosure (#4352): each leader row (#4610's, with "Doing N · Needs you N") folds open to the tasks the
// hub's direction tree lists under it, each task to its agents and theirs; folded by default, kept per leader. The
// secretary's group has no row of its own (the main chat's row is it). A hub without the tree keeps the plain rows.
import { readFileSync } from "node:fs";
import { writeSidebarDerivedNav } from "../lib/labs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const screen = vi.hoisted(() => ({ narrow: false }));
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ get matches() { return query === "(max-width: 1023px)" && screen.narrow; }, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { t } from "../i18n";
import { noteArchived, noteArchivedList } from "../lib/agent-archive-state";
import { resetDirectionNames } from "../lib/direction-names";
import { DIRECTION_SESSIONS_FEATURE, resetDirectionSessions } from "../lib/direction-sessions";
import { refreshDirectionTree, resetDirectionTree, type DirectionTree } from "../lib/direction-tree";
import { writeSidebarConversationTreeEnabled } from "../lib/sidebar-conversation-tree";
import { setSidebarRowDisplayOption } from "../lib/sidebar-display";
import { SIDEBAR_KEEP_PLACE_KEY } from "../lib/labs-sidebar-keep-place";
import { holdSidebarScroll, sidebarScrollHeld } from "../lib/sidebar-api";
import { refresh, reset } from "../lib/store";
import type { Session } from "../lib/types";
import { Sidebar } from "./shell/navigation/Sidebar";
import { SidebarDirectionsSection } from "./SidebarDirections";
import { SessionRow } from "./shell/navigation/SidebarRows";
import { NAV_CONVERSATION_CREATE_DIRECTION, NAV_CONVERSATION_DIRECTION_TODO_TREE, SIDEBAR_CONVERSATIONS_REGION } from "./sidebar-placements";
import type { PublicPlacements } from "../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../lib/ui-placements-wire";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const conversation = (session_id: string, title: string): Session => ({
  machine_id: "hub", session_id, title, cwd: "/persona", status: "idle", state: "idle", assistant: true, origin: "user", updated_at: "2026-11-10T09:00:00Z",
});
const counts = (working: number, needs_you: number) => ({ working, needs_you, stuck: 0, review: 0 });
const SECRETARY = {
  id: "main", name: "", secretary: true, counts: counts(1, 0), running: false,
  tasks: [{ id: "t-own", title: "Own task", state: "stuck", agents: [{ machine_id: "mac", session_id: "main-worker", title: "Own task Agent", state: "idle" }] }],
} satisfies DirectionTree["directions"][number];
const TREE: DirectionTree = {
  directions: [
    {
      id: "lead-a",
      name: "Product",
      counts: counts(1, 1),
      running: true,
      tasks: [
        { id: "t-ask", title: "Pick the icon", state: "needs_you", agents: [{ machine_id: "mac", session_id: "s1", title: "Icon work", state: "needs_you", children: [{ machine_id: "mac", session_id: "s2", title: "Sub agent", state: "working" }] }] },
        { id: "t-run", title: "Write tests", state: "working", agents: [] },
      ],
    },
    { id: "lead-b", name: "Infrastructure", counts: counts(0, 0), running: false, tasks: [] },
    SECRETARY,
  ],
};
let leaders: string[] | undefined;
let tree: DirectionTree | undefined;
let conversations: Session[];
let pinnedTags: string[] | undefined;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const direction = (id: string) => host.querySelector<HTMLElement>(`[data-direction="${id}"]`);
const disclosure = (id: string) => direction(id)!.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
const taskLinks = () => [...host.querySelectorAll<HTMLAnchorElement>('a[href^="/todos?id="]')].map((a) => a.textContent);
const mainChatRow = () => host.querySelector<HTMLAnchorElement>("[data-main-chat-row]")!;

beforeEach(() => {
  localStorage.clear();
  noteArchivedList([]);
  writeSidebarDerivedNav(false);
  screen.narrow = false;
  leaders = ["lead-a", "lead-b"];
  tree = TREE;
  conversations = [
    conversation("main", "Persona"),
    conversation("lead-a", "Growth"),
    conversation("lead-b", "Payments"),
    conversation("other", "Trip plan"),
    conversation("plain", "Favorite books"),
  ];
  pinnedTags = undefined;
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    const path = new URL(url, "http://x").pathname;
    if (path === "/api/v1/assistant/directions/tree" && !tree) return Promise.resolve(new Response(JSON.stringify({ error: "not found" }), { status: 404, headers: { "Content-Type": "application/json" } }));
    const body = path === "/api/v1/assistant"
      ? { machine_id: "hub", main: "main", leaders, conversations, conversation_tag_filters: pinnedTags }
      : path === "/api/v1/assistant/directions/tree" ? tree
      : path === "/api/v1/assistant/leaders" ? { leaders: [{ id: "lead-a", name: "Product" }, { id: "lead-b", name: "Infrastructure" }] }
      : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] } : {};
    return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
  }));
  history.replaceState(null, "", "/overview");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetDirectionNames();
  resetDirectionTree();
  resetDirectionSessions();
  vi.unstubAllGlobals();
});

async function drawSidebar() {
  act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
}

async function renderSidebar() {
  await act(() => refresh());
  await drawSidebar();
}

describe("the 常驻 rows' disclosure", () => {
  it("starts folded on #4610's row, with its name and what it has going, and no row for the secretary when conversation trees are off", async () => {
    writeSidebarConversationTreeEnabled(false);
    await renderSidebar();
    const rows = [...host.querySelectorAll<HTMLElement>("[data-direction]")].map((el) => el.dataset.direction);
    expect(rows).toEqual(["lead-a", "lead-b"]);
    const lead = direction("lead-a")!;
    expect(lead.querySelector('a[href="/persona/lead-a"]')!.textContent).toContain("Product");
    // Needs-you subtasks take priority: blue alert ring-dot and "等你 1" badge
    expect(lead.querySelector('a[href="/persona/lead-a"]')!.textContent).toContain("等你 1");
    expect(lead.querySelector('a[href="/persona/lead-a"]')!.textContent).not.toContain("进行中");
    expect(lead.querySelector('a[href="/persona/lead-a"] [data-shape="alert"][data-state="needs_you"]')).not.toBeNull();
    expect(host.textContent).not.toContain("书记官");
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    // #6214: the fold says the action in words, and flips to "collapse" once open
    expect(disclosure("lead-a").getAttribute("aria-label")).toBe(t("sidebar.direction_tasks_expand", { name: "Product" }));
    expect(disclosure("lead-a").getAttribute("title")).toBe(t("sidebar.direction_tasks_expand", { name: "Product" }));
    // a direction with no task has nothing to open, and says nothing of a fold: an invisible spacer keeps the column
    expect(direction("lead-b")!.querySelector("button[aria-expanded]")).toBeNull();
    expect(direction("lead-b")!.querySelector("span[aria-hidden].invisible")).not.toBeNull();
    // folded, its tasks are not drawn at all (a folded group mounts no rows)
    expect(host.querySelector("[data-direction] a[href^='/todos']")).toBeNull();
  });

  it("opens directly to flattened sub-Agents and queued task placeholders with no todo links or checkboxes; the fold is kept", async () => {
    await renderSidebar();
    act(() => disclosure("lead-a").click());
    await flush();
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("true");
    expect(disclosure("lead-a").getAttribute("aria-label")).toBe(t("sidebar.direction_tasks_collapse", { name: "Product" }));
    expect(localStorage.getItem("fold:direction:lead-a")).toBe("0");
    const open = direction("lead-a")!;
    await act(async () => { await vi.dynamicImportSettled(); });
    // No to-do hierarchy checkboxes, no inline chat icons, and no bottom "Direction details" link in default flat mode.
    expect(open.querySelector('a[href^="/todos?id=t-ask"]')).toBeNull();
    expect(open.querySelector("[data-conversation-agent-todo]")).toBeNull();
    expect(open.querySelector("[data-direction-view-all]")).toBeNull();
    expect(open.querySelector("[data-tree-branch-row]")).toBeNull();
    // Sub-Agents (including spawned child agents) appear directly under the direction disclosure.
    expect([...open.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/s1",
      "/s/mac/s2",
    ]);
    expect(open.querySelector('a[href="/s/mac/s1"]')!.textContent).toContain("Icon work");
    expect(open.querySelector('a[href="/s/mac/s2"]')!.textContent).toContain("Sub agent");
    // Tasks with zero created agents still render as clickable links to /todos?id=... so waiting tasks can be inspected.
    const queued = open.querySelector<HTMLAnchorElement>('[data-direction-queued-task="t-run"]');
    expect(queued).not.toBeNull();
    expect(queued?.tagName).toBe("A");
    expect(queued?.getAttribute("href")).toBe("/todos?id=t-run");
    expect(queued?.textContent).toContain("Write tests");
    expect(queued?.querySelector("[data-task-state]")?.textContent).toBe("进行中");
    expect(queued?.querySelector("svg")).toBeNull();
  });

  it("drops archived linked agents immediately instead of rendering ghost stand-in rows, promoting live children", async () => {
    await renderSidebar();
    act(() => disclosure("lead-a").click());
    await flush();
    const open = direction("lead-a")!;
    expect([...open.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/s1",
      "/s/mac/s2",
    ]);

    // Archiving parent s1 removes s1 immediately while keeping its live spawned child s2 visible.
    act(() => {
      noteArchived({ machine_id: "mac", session_id: "s1", title: "Review checkout", cwd: "", status: "idle", state: "idle" }, true);
    });
    await flush();
    expect([...open.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/s2",
    ]);

    // Archiving s2 as well leaves no ghost agent rows; the open needs_you task falls back to its non-agent row.
    act(() => {
      noteArchived({ machine_id: "mac", session_id: "s2", title: "Check metrics", cwd: "", status: "idle", state: "idle" }, true);
    });
    await flush();
    expect([...open.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")]).toHaveLength(0);
    expect(open.querySelector('[data-direction-queued-task="t-ask"]')).not.toBeNull();

    // Unarchiving s1 restores its row immediately.
    act(() => {
      noteArchived({ machine_id: "mac", session_id: "s1", title: "Review checkout", cwd: "", status: "idle", state: "idle" }, false);
    });
    await flush();
    expect([...open.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/s1",
    ]);
  });

  it("stays folded while one of its agents is open, and leaves that agent's row and highlight to the Agents list", async () => {
    history.replaceState(null, "", "/s/mac/s1");
    await act(() => refresh());
    act(() => root.render(<Sidebar route={{ name: "session", mid: "mac", sid: "s1" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    expect(localStorage.getItem("fold:direction:lead-a")).toBeNull();
    act(() => disclosure("lead-a").click());
    await flush();
    const open = direction("lead-a")!;
    expect(open.querySelector('a[href="/s/mac/s1"]')).not.toBeNull();
    expect(open.querySelector('a[href="/s/mac/s2"]')).not.toBeNull();
    // the copy inside is never the open row
    expect(open.querySelector('[aria-current="page"]')).toBeNull();
  });

  it("is not there on a hub without the tree: the plain rows of #4610", async () => {
    tree = undefined;
    await renderSidebar();
    expect(host.querySelector("[data-direction]")).toBeNull();
    expect(host.querySelector('a[href="/persona/lead-a"]')!.textContent).toContain("Product");
    expect(taskLinks()).toEqual([]);
  });

  it("leaves the sidebar as it was with no leader when conversation trees are off", async () => {
    writeSidebarConversationTreeEnabled(false);
    leaders = undefined;
    tree = { directions: [TREE.directions[2]] };
    await renderSidebar();
    expect(host.querySelector("[data-direction]")).toBeNull();
    expect(host.textContent).not.toContain("书记官");
    expect(taskLinks()).toEqual([]);
  });
});

describe("opening an Agent under a to-do (#21604)", () => {
  beforeEach(() => {
    // Expire any scroll hold on this row from a previous test.
    holdSidebarScroll("s:mac/s1", 0);
  });

  const openIcon = async () => {
    await renderSidebar();
    act(() => disclosure("lead-a").click());
    await flush();
    const row = direction("lead-a")!.querySelector<HTMLAnchorElement>('a[href="/s/mac/s1"]');
    expect(row).not.toBeNull();
    act(() => row!.click());
  };

  it("keeps the sidebar's scroll where it is when the lab is on", async () => {
    localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, "1");
    await openIcon();
    expect(sidebarScrollHeld("s:mac/s1")).toBe(true);
  });

  it("changes nothing when the lab is off (the default)", async () => {
    await openIcon();
    expect(sidebarScrollHeld("s:mac/s1")).toBe(false);
  });
});

describe("direction_sessions filed rows without sidebar details link (#24314)", () => {
  it("opens directions with tasks or live filed sessions, omits the bottom details link, and leaves an empty direction without a disclosure", async () => {
    const withSessions: DirectionTree = {
      directions: [
        {
          ...TREE.directions[0],
          sessions: [
            { machine_id: "mac", session_id: "ext-1", title: "External audit", source: "owner", at: "2026-12-04T08:00:00Z", state: "working" },
            { machine_id: "mac", session_id: "ext-2", title: "Urgent check", source: "leader", at: "2026-12-04T07:00:00Z", state: "needs_you" },
          ],
        },
        TREE.directions[1],
        { ...TREE.directions[0], id: "tasks-only" },
        { ...TREE.directions[1], id: "sessions-only", sessions: [
          { machine_id: "mac", session_id: "linked", title: "Linked session", source: "owner", state: "working" },
        ] },
      ],
    };
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={withSessions.directions.map(({ id, name }) => ({ id, conversation: conversation(id, name) }))}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => <span>{d.conversation?.title}</span>}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={withSessions}
          agentSessions={[]}
          features={[DIRECTION_SESSIONS_FEATURE]}
        />,
      );
    });
    await flush();

    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    expect(disclosure("lead-b")).toBeNull();
    expect(direction("lead-b")!.querySelector("[data-direction-view-all]")).toBeNull();

    // Task sub-Agents appear above unplaced filed sessions, and no bottom "Direction details" link is rendered.
    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(direction("lead-a")!.querySelector("[data-direction-filed]")).not.toBeNull());
    const leadA = direction("lead-a")!;
    expect(leadA.querySelector('a[href^="/todos?id=t-ask"]')).toBeNull();
    expect(leadA.querySelector<HTMLAnchorElement>('[data-direction-queued-task="t-run"]')?.getAttribute("href")).toBe("/todos?id=t-run");
    expect(leadA.querySelector("[data-direction-view-all]")).toBeNull();
    expect([...leadA.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/s1",
      "/s/mac/s2",
    ]);
    const filedLinks = [...leadA.querySelectorAll<HTMLAnchorElement>("[data-direction-filed]")];
    expect(filedLinks.map((a) => a.getAttribute("href"))).toEqual(["/s/mac/ext-2", "/s/mac/ext-1"]);
    expect(filedLinks[0].textContent).toContain("Urgent check");
    expect(filedLinks[1].textContent).toContain("External audit");

    act(() => disclosure("tasks-only").click());
    await vi.waitFor(() => expect(direction("tasks-only")!.querySelector("[data-conversation-agent]")).not.toBeNull());
    expect(direction("tasks-only")!.querySelector("[data-direction-view-all]")).toBeNull();
    expect(direction("tasks-only")!.querySelector('[data-direction-queued-task="t-run"]')).not.toBeNull();

    act(() => disclosure("sessions-only").click());
    await vi.waitFor(() => expect(direction("sessions-only")!.querySelector("[data-direction-filed]")).not.toBeNull());
    expect(direction("sessions-only")!.querySelector("[data-direction-view-all]")).toBeNull();
    expect(direction("sessions-only")!.querySelector("[data-direction-filed]")?.textContent).toContain("Linked session");

    // Filed rows sit inside .sidebar-direction-children (which owns the tree guide and child indent) with compact inner pl-2 and trailing alignment.
    expect(leadA.querySelector(".sidebar-direction-children")).not.toBeNull();
    for (const filed of filedLinks) {
      expect(filed.closest(".sidebar-direction-children")).not.toBeNull();
      expect(filed.className.split(/\s+/)).toContain("pl-2");
      expect(filed.className.split(/\s+/)).toContain("sidebar-direction-end");
      expect(filed.className.split(/\s+/)).toContain("sidebar-row");
      expect(filed.className.split(/\s+/)).toContain("text-label");
      expect(filed.className.split(/\s+/)).toContain("text-ink-2");
    }
  });
});

describe("the main chat's opt-in disclosure", () => {
  const expectPlainMainChat = () => {
    const pinned = mainChatRow().parentElement!;
    expect(pinned.className).toBe("mb-1");
    expect([...pinned.children]).toEqual([mainChatRow()]);
    expect(pinned.querySelector("button[aria-expanded]")).toBeNull();
    expect(direction("main")).toBeNull();
  };
  const mainChatMarkup = () => {
    const pinned = mainChatRow().parentElement!.cloneNode(true) as HTMLElement;
    // The avatar's SVG definitions have mount-specific IDs.
    pinned.querySelector("svg")?.replaceChildren();
    return pinned.outerHTML;
  };

  it("keeps the original pinned markup when the preference is off even with a saved open fold", async () => {
    writeSidebarConversationTreeEnabled(false);
    localStorage.setItem("fold:direction:main", "0");
    await renderSidebar();
    expectPlainMainChat();
    const original = mainChatMarkup();

    await act(async () => { writeSidebarConversationTreeEnabled(true); });
    await flush();
    expect(direction("main")?.querySelector("button[aria-expanded]")?.getAttribute("aria-expanded")).toBe("true");
    act(() => { writeSidebarConversationTreeEnabled(false); });
    expectPlainMainChat();
    expect(mainChatMarkup()).toBe(original);
  });

  it("opens the secretary's single Agent directly without a second fold", async () => {
    writeSidebarConversationTreeEnabled(true);
    leaders = undefined;
    tree = { directions: [SECRETARY] };
    await renderSidebar();
    const expand = t("sidebar.direction_tasks_expand", { name: t("sidebar.main_chat") });
    const toggle = direction("main")?.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(toggle?.getAttribute("aria-expanded")).toBe("false");
    expect(toggle?.getAttribute("aria-label")).toBe(expand);
    expect(toggle?.title).toBe(expand);
    expect(taskLinks()).toEqual([]);

    act(() => toggle!.click());
    await flush();
    expect(toggle!.getAttribute("aria-expanded")).toBe("true");
    expect(toggle!.getAttribute("aria-label")).toBe(t("sidebar.direction_tasks_collapse", { name: t("sidebar.main_chat") }));
    expect(localStorage.getItem("fold:direction:main")).toBe("0");
    const main = direction("main")!;
    expect(main.querySelector('a[href^="/todos?id="]')).toBeNull();
    expect(main.querySelector("[data-conversation-agent-todo]")).toBeNull();
    expect(main.querySelector("[data-direction-view-all]")).toBeNull();
    const agent = main.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/mac/main-worker"]');
    expect(agent?.textContent).toContain("Own task Agent");
    expect(main.querySelector(`[aria-label="${t("sidebar.task_agents", { name: "Own task" })}"]`)).toBeNull();
    act(() => agent!.click());
    expect(location.pathname).toBe("/s/mac/main-worker");
  });

  it("uses the plain row when the enabled preference has an empty or unavailable tree", async () => {
    writeSidebarConversationTreeEnabled(true);
    await renderSidebar();
    expect(direction("main")?.contains(mainChatRow())).toBe(true);
    tree = { directions: [TREE.directions[0], TREE.directions[1], { ...SECRETARY, tasks: [] }] };
    await act(() => refreshDirectionTree());
    expectPlainMainChat();
    tree = undefined;
    await act(() => refreshDirectionTree());
    expectPlainMainChat();
  });

  it("keeps the secretary's sub-Agents under the main chat while pinned rows still expand", async () => {
    writeSidebarConversationTreeEnabled(true);
    await renderSidebar();
    const main = direction("main");
    expect(main?.contains(mainChatRow())).toBe(true);
    act(() => disclosure("lead-a").click());
    await flush();
    const iconAgent = direction("lead-a")?.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/mac/s1"]');
    expect(iconAgent?.textContent).toContain("Icon work");
    expect(host.querySelector('a[href="/s/mac/main-worker"]')).toBeNull();

    act(() => disclosure("main").click());
    await flush();
    const ownAgent = host.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/mac/main-worker"]');
    expect(ownAgent?.textContent).toContain("Own task Agent");
    expect(ownAgent?.closest("[data-direction]")).toBe(main);
    expect(direction("lead-b")?.querySelector("span[aria-hidden].invisible")).not.toBeNull();
  });

  it("gates the compact waiting and work marks in the drawer's header", async () => {
    writeSidebarConversationTreeEnabled(true);
    tree = { directions: [{ ...SECRETARY, running: true, counts: counts(1, 2) }] };
    await renderSidebar();
    expect(direction("main")?.contains(mainChatRow())).toBe(true);

    screen.narrow = true;
    await drawSidebar();
    expect(mainChatRow()).toBeNull();
    expect(direction("main")).toBeNull();
    const compact = host.querySelector("[data-compact-main-chat]");
    expect(compact?.querySelector("[data-main-compact-badge]")?.textContent).toBe("2");
    // one mark on the small icon: the waiting count stands for it while something waits
    expect(compact?.querySelector("[data-main-compact-status]")).toBeNull();
    act(() => { writeSidebarConversationTreeEnabled(false); });
    expect(compact?.querySelector("[data-main-compact-badge]")).toBeNull();
    expect(compact?.querySelector("[data-main-compact-status]")).toBeNull();
  });

  it("puts task counts in the main row's trailing slot and falls back to time when work is quiet", async () => {
    writeSidebarConversationTreeEnabled(true);
    tree = { directions: [{ ...SECRETARY, running: true, counts: { ...counts(1, 2), user_check: 1 } }] };
    await renderSidebar();
    const row = mainChatRow();
    const orbit = row.querySelector("[data-persona-orbit]");
    expect(orbit?.getAttribute("data-shape")).toBe("bg");
    expect(orbit?.getAttribute("data-state")).toBe("bg_working");
    expect(row.textContent).toContain(`${t("sidebar.leader_needs_you", { count: 2 })} · ${t("sidebar.leader_user_check", { count: 1 })}`);
    expect(row.querySelector("time")).toBeNull();

    tree = { directions: [SECRETARY] };
    await act(() => refreshDirectionTree());
    expect(row.querySelector("[data-persona-orbit]")).toBeNull();
    expect(row.querySelector("time")?.dateTime).toBe(conversations[0].updated_at);
    act(() => setSidebarRowDisplayOption("timestamp", false));
    expect(row.querySelector("time")).toBeNull();
    act(() => setSidebarRowDisplayOption("timestamp", true));
    expect(row.querySelector("time")?.dateTime).toBe(conversations[0].updated_at);
  });
});

describe("pinned direction trailing-edge alignment (#25978)", () => {
  const stylesCss = readFileSync(join(__dirname, "../styles.css"), "utf8");
  const ruleSelector = (trailing: "plain" | "menu") => {
    const match = stylesCss.match(
      new RegExp(`(\\.sidebar-direction:has\\([^)]*\\[data-sidebar-trailing="${trailing}"\\][^)]*\\))\\s*\\{([^}]*)\\}`),
    );
    expect(match, `missing .sidebar-direction:has rule for ${trailing}`).not.toBeNull();
    return { selector: match![1]!, body: match![2]! };
  };

  it("matches .sidebar-direction:has(...) for both unwrapped and drag-wrapped pinned directions without matching Collapse descendants", async () => {
    const plainRule = ruleSelector("plain");
    const menuRule = ruleSelector("menu");
    expect(plainRule.body).toContain("--sidebar-direction-end: --spacing(2);");
    expect(menuRule.body).toContain("--sidebar-direction-end: --spacing(2);");
    expect(stylesCss).toMatch(/@media\s*\(hover:\s*none\)\s*\{[^}]*--sidebar-direction-end:\s*calc\(--spacing\(2\.5\) \+ var\(--sidebar-inline-menu-size\)\);/);

    const extLeader = { id: "ext-dir", name: "External", external: true, machine_id: "mac", session_id: "ext-sess" };
    const extTree: DirectionTree = {
      directions: [
        TREE.directions[0],
        { id: "ext-dir", name: "External", external: true, machine_id: "mac", session_id: "ext-sess", counts: counts(1, 0), running: true, tasks: [{ id: "t-ext", title: "Ext task", state: "working", agents: [] }] },
      ],
    };
    vi.stubGlobal("fetch", vi.fn((url: string) => {
      const path = new URL(url, "http://x").pathname;
      const body = path === "/api/v1/assistant"
        ? { machine_id: "hub", main: "main", leaders, conversations: [conversation("main", "Persona"), conversation("lead-a", "Growth")] }
        : path === "/api/v1/assistant/directions/tree" ? extTree
        : path === "/api/v1/assistant/leaders" ? { leaders: [{ id: "lead-a", name: "Product" }, extLeader] }
        : path === "/api/v1/machines" ? { machines: [{ id: "hub", name: "Hub", online: true }] } : {};
      return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
    }));

    // 1. Single pinned conversation direction: direct child [data-sidebar-trailing="menu"], no drag handle.
    leaders = ["lead-a"];
    await renderSidebar();
    const singleMenu = direction("lead-a")!;
    expect(singleMenu.querySelector(":scope > [data-direction-drag-handle]")).toBeNull();
    expect(singleMenu.querySelector(':scope > [data-sidebar-trailing="menu"]')).not.toBeNull();
    expect(singleMenu.matches(menuRule.selector)).toBe(true);
    expect(singleMenu.matches(plainRule.selector)).toBe(false);

    // 2. Single pinned external direction: direct child [data-sidebar-trailing="plain"], no drag handle.
    reset();
    resetDirectionNames();
    resetDirectionTree();
    leaders = ["ext-dir"];
    await renderSidebar();
    const singlePlain = direction("ext-dir")!;
    expect(singlePlain.querySelector(":scope > [data-direction-drag-handle]")).toBeNull();
    expect(singlePlain.querySelector(':scope > [data-sidebar-trailing="plain"]')).not.toBeNull();
    expect(singlePlain.matches(plainRule.selector)).toBe(true);
    expect(singlePlain.matches(menuRule.selector)).toBe(false);

    // 3. Multiple pinned directions (reorderable): wrapped in [data-direction-drag-handle], still matches identically.
    reset();
    resetDirectionNames();
    resetDirectionTree();
    leaders = ["lead-a", "ext-dir"];
    await renderSidebar();
    const wrappedMenu = direction("lead-a")!;
    const wrappedPlain = direction("ext-dir")!;
    expect(wrappedMenu.querySelector(':scope > [data-direction-drag-handle="lead-a"] > [data-sidebar-trailing="menu"]')).not.toBeNull();
    expect(wrappedPlain.querySelector(':scope > [data-direction-drag-handle="ext-dir"] > [data-sidebar-trailing="plain"]')).not.toBeNull();
    expect(wrappedMenu.matches(menuRule.selector)).toBe(true);
    expect(wrappedMenu.matches(plainRule.selector)).toBe(false);
    expect(wrappedPlain.matches(plainRule.selector)).toBe(true);
    expect(wrappedPlain.matches(menuRule.selector)).toBe(false);

    // Expanded queued task placeholders carry sidebar-direction-end and sub-Agent rows are aligned via CSS.
    act(() => disclosure("lead-a").click());
    await flush();
    await act(async () => { await vi.dynamicImportSettled(); });
    const queuedRow = wrappedMenu.querySelector<HTMLElement>("[data-direction-queued-task]")!;
    expect(queuedRow.className.split(/\s+/)).toContain("sidebar-direction-end");
    expect(queuedRow.className.split(/\s+/)).toContain("sidebar-row");
    expect(queuedRow.className.split(/\s+/)).toContain("pl-2");
    expect(queuedRow.className.split(/\s+/)).toContain("text-label");
    expect(wrappedMenu.querySelector(".sidebar-direction-children [data-conversation-agent]")).not.toBeNull();
    expect(stylesCss).toContain(".sidebar-direction-children [data-conversation-agent]");
    expect(stylesCss).toContain(".sidebar-direction-children::before");
    expect(stylesCss).toContain(':root[data-light-theme="paper"]:not(.dark) .sidebar-direction-children::before');
  });

  it("aligns filed session rows on drag-wrapped directions and ignores nested trailing markers inside Collapse", async () => {
    const plainRule = ruleSelector("plain");
    const menuRule = ruleSelector("menu");
    const treeWithFiled: DirectionTree = {
      directions: [
        {
          ...TREE.directions[0],
          sessions: [{ machine_id: "mac", session_id: "ext-1", title: "Filed check", source: "owner", at: "2026-12-04T08:00:00Z", state: "working" }],
        },
        { ...TREE.directions[1], id: "plain-header", name: "Plain header", tasks: [{ id: "t-p", title: "Nested task", state: "working", agents: [] }] },
      ],
    };
    const convs = [conversation("lead-a", "Product"), conversation("plain-header", "Plain header")];

    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={convs.map((c) => ({ id: c.session_id, conversation: c }))}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => (leading) => (
            d.id === "lead-a" ? (
              <SessionRow
                s={d.conversation!}
                k={`j:${d.id}`}
                reg={() => () => {}}
                hover={() => {}}
                active={false}
                to={{ name: "persona", sid: d.id }}
                go={() => () => {}}
                keepTrailing
                leading={leading}
                onMenu={() => {}}
              />
            ) : (
              // Header without [data-sidebar-trailing]; nested child rows must not trigger header trailing rules.
              <div className="flex items-center">
                {leading}
                <span>{d.conversation?.title}</span>
              </div>
            )
          )}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={treeWithFiled}
          agentSessions={[]}
          features={[DIRECTION_SESSIONS_FEATURE]}
          onReorder={vi.fn()}
        />,
      );
    });
    await flush();

    const dirA = direction("lead-a")!;
    expect(dirA.querySelector(':scope > [data-direction-drag-handle="lead-a"] > [data-sidebar-trailing="menu"]')).not.toBeNull();
    expect(dirA.matches(menuRule.selector)).toBe(true);

    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(dirA.querySelector("[data-direction-filed]")).not.toBeNull());
    expect(dirA.querySelector("[data-direction-queued-task]")!.className.split(/\s+/)).toContain("sidebar-direction-end");
    expect(dirA.querySelector("[data-direction-filed]")!.className.split(/\s+/)).toContain("sidebar-direction-end");

    const plainHeaderDir = direction("plain-header")!;
    act(() => disclosure("plain-header").click());
    await vi.waitFor(() => expect(plainHeaderDir.querySelector("[data-direction-queued-task]")!).not.toBeNull());
    // Simulate a nested descendant inside <Collapse> carrying [data-sidebar-trailing="menu"] (must never match).
    const nestedSlot = document.createElement("div");
    nestedSlot.setAttribute("data-sidebar-trailing", "menu");
    plainHeaderDir.querySelector("[data-direction-queued-task]")!.append(nestedSlot);
    expect(plainHeaderDir.matches(menuRule.selector)).toBe(false);
    expect(plainHeaderDir.matches(plainRule.selector)).toBe(false);
  });

  it("flattens child and spawned agent rows directly under .sidebar-direction-children with trailing alignment (#35318)", async () => {
    const updatedAt = "2026-12-18T10:00:00Z";
    const treeWithAgents: DirectionTree = {
      directions: [
        {
          id: "lead-a",
          name: "Product",
          counts: counts(1, 0),
          running: true,
          tasks: [
            {
              id: "t-multi",
              title: "Ship alignment fix",
              state: "waiting",
              wait_kind: "external_event",
              agents: [
                {
                  machine_id: "mac",
                  session_id: "a1",
                  title: "Worker 1",
                  state: "idle",
                  children: [{ machine_id: "mac", session_id: "a1-sub", title: "Spawned helper", state: "working" }],
                },
                { machine_id: "mac", session_id: "a2", title: "Worker 2", state: "working" },
              ],
            },
            { id: "t-single", title: "Single agent task", state: "working", agents: [{ machine_id: "mac", session_id: "a3", title: "Solo", state: "working" }] },
          ],
        },
      ],
    };
    const agentSessions: Session[] = [
      { machine_id: "mac", session_id: "a1", title: "Worker 1", cwd: "/repo", status: "idle", state: "idle", updated_at: updatedAt },
      { machine_id: "mac", session_id: "a1-sub", title: "Spawned helper", cwd: "/repo", status: "working", state: "working", updated_at: updatedAt },
      { machine_id: "mac", session_id: "a2", title: "Worker 2", cwd: "/repo", status: "working", state: "working", updated_at: updatedAt },
      { machine_id: "mac", session_id: "a3", title: "Solo", cwd: "/repo", status: "working", state: "working", updated_at: updatedAt },
    ];
    const leadConv = conversation("lead-a", "Product");

    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={[{ id: leadConv.session_id, conversation: leadConv }]}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => (leading) => (
            <SessionRow
              s={d.conversation!}
              k={`j:${d.id}`}
              reg={() => () => {}}
              hover={() => {}}
              active={false}
              to={{ name: "persona", sid: d.id }}
              go={() => () => {}}
              keepTrailing
              leading={leading}
              onMenu={() => {}}
            />
          )}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={treeWithAgents}
          agentSessions={agentSessions}
          features={[DIRECTION_SESSIONS_FEATURE]}
        />,
      );
    });
    await flush();

    const dirA = direction("lead-a")!;
    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(dirA.querySelector('[data-conversation-agent]')).not.toBeNull());

    // All task agents and spawned children are rendered directly as flat sub-Agent rows inside .sidebar-direction-children.
    expect(dirA.querySelector("[data-tree-branch-row]")).toBeNull();
    expect(dirA.querySelector('a[href^="/todos?id="]')).toBeNull();
    expect(dirA.querySelector("[data-direction-view-all]")).toBeNull();
    const agentLinks = [...dirA.querySelectorAll<HTMLAnchorElement>(".sidebar-direction-children [data-conversation-agent]")];
    expect(agentLinks.map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/a1",
      "/s/mac/a1-sub",
      "/s/mac/a2",
      "/s/mac/a3",
    ]);
    // CSS aligns every flattened [data-conversation-agent] inside .sidebar-direction-children to --sidebar-direction-end,
    // and both .sidebar-conversation-children and .sidebar-direction-children share the 1px tree guide + child indent + tighter desktop row height.
    expect(stylesCss).toMatch(/\.sidebar-direction-children\s+\[data-conversation-agent\]\s*\{[^}]*padding-inline-end:\s*var\(--sidebar-direction-end/);
    expect(stylesCss).toMatch(/\.sidebar-conversation-children,\s*\.sidebar-direction-children\s*\{[^}]*position:\s*relative[^}]*--sidebar-row:\s*27px[^}]*padding-inline-start:/s);
    expect(stylesCss).toMatch(/\.sidebar-conversation-children::before,\s*\.sidebar-direction-children::before\s*\{[^}]*border-inline-start:\s*1px solid var\(--tree-guide,\s*var\(--line\)\)/s);

    // Single icon slot: no side-by-side StatusMark + avatar; active rows show corner status badge, idle rows omit extra status dot.
    const idleRow = dirA.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/mac/a1"]')!;
    const workingRow = dirA.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/mac/a2"]')!;
    for (const row of [idleRow, workingRow]) {
      const cls = row.className.split(/\s+/);
      expect(cls).toContain("sidebar-row");
      expect(cls).toContain("text-ink-2");
      expect(row.parentElement!.className.split(/\s+/)).toContain("text-label");
      const iconSlot = row.querySelector<HTMLElement>(":scope > [data-conversation-agent-icon]");
      expect(iconSlot).not.toBeNull();
      expect(row.querySelector(":scope > .status-mark")).toBeNull();
      expect(iconSlot!.querySelector("[data-coding-agent-avatar], [data-rpg-role]")).not.toBeNull();
    }
    expect(idleRow.querySelector("[data-conversation-agent-status]")).toBeNull();
    expect(idleRow.querySelector(".status-mark")).toBeNull();
    expect(workingRow.querySelector('[data-conversation-agent-status="working"] .status-mark[data-state="working"]')).not.toBeNull();
  });
});

describe("ordinary conversation disclosure", () => {
  beforeEach(() => { writeSidebarConversationTreeEnabled(true); });

  const chatLink = (id: string) => host.querySelector<HTMLAnchorElement>(`a[href="/persona/${id}"]`)!;
  const key = (id: string, key: string) => act(() => chatLink(id).dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true })));
  const slot = (id: string) => chatLink(id).closest(".group\\/row")?.querySelector("[data-conversation-slot]")?.getAttribute("data-conversation-slot");
  const agent = (session_id: string, title: string) => ({ machine_id: "garden", session_id, title, state: "working", agent: "codex" });
  const node = (id: string): NonNullable<DirectionTree["conversations"]>[number] => ({
    id, name: "", running: true, counts: counts(1, 1),
    tasks: [
      { id: "t-map", title: "Choose a map", state: "needs_you", agents: [agent("map", "Map scout")] },
      { id: "t-garden", title: "Plan the garden", state: "working", agents: [agent("soil", "Soil notes"), agent("light", "Sunlight notes")] },
    ],
    sessions: [{ ...agent("weather", "Weather scout"), source: "leader" }],
  });

  it("keeps the default mode flat and out of Recent overflow, and restores saved folds when enabled again", async () => {
    writeSidebarConversationTreeEnabled(false);
    pinnedTags = ["Garden"];
    conversations.push(
      { ...conversation("waiting-tree", "Choose a color"), state: "needs_you" },
      { ...conversation("tag-tree", "Garden project"), tags: ["Garden"] },
      { ...conversation("old", "Older outing"), updated_at: "2026-11-01T09:00:00Z" },
      conversation("recipe", "November recipes"),
      conversation("birds", "Bird lists"),
      conversation("budget", "Travel budget"),
    );
    tree = {
      directions: [TREE.directions[0], TREE.directions[1], { ...SECRETARY, running: true, counts: counts(1, 2) }],
      conversations: [node("old"), node("other"), node("waiting-tree"), node("tag-tree")],
    };
    localStorage.setItem("fold:direction:other", "0");
    await renderSidebar();
    await act(async () => { await vi.dynamicImportSettled(); });
    const waitingHeading = () => host.querySelector('[data-waiting-chats] [role="heading"]')?.textContent?.trim();
    const expectClassic = () => {
      expect(direction("main")).toBeNull();
      expect(mainChatRow().querySelector("[data-persona-orbit], time")).toBeNull();
      expect(mainChatRow().hasAttribute("data-main-waiting")).toBe(false);
      expect(waitingHeading()).toBe(t("sidebar.waiting_chats"));
      expect(chatLink("tag-tree").closest("[data-tag-group]")).not.toBeNull();
      expect(chatLink("old")).toBeNull();
      for (const id of ["other", "plain", "waiting-tree", "tag-tree"]) {
        expect(slot(id)).toBeUndefined();
        expect(direction(id)).toBeNull();
      }
    };
    expectClassic();
    act(() => disclosure("lead-a").click());
    await flush();
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("true");

    act(() => { writeSidebarConversationTreeEnabled(true); });
    await flush();
    expect(disclosure("other").getAttribute("aria-expanded")).toBe("true");
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("true");
    expect(chatLink("old")).not.toBeNull();
    expect(mainChatRow().querySelector("[data-persona-orbit]")).not.toBeNull();
    expect(slot("waiting-tree")).toBe("disclosure");
    expect(slot("tag-tree")).toBe("disclosure");

    act(() => { writeSidebarConversationTreeEnabled(false); });
    await flush();
    expectClassic();
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem("fold:direction:other")).toBe("0");
  });

  it("flattens all task sub-Agents and directly started sessions without todo checkboxes or task branches", async () => {
    tree = { ...TREE, conversations: [node("other")] };
    await renderSidebar();
    expect(slot("other")).toBe("disclosure");
    expect(slot("plain")).toBe("spacer");
    expect(chatLink("other").querySelector('[data-shape="alert"][data-state="needs_you"]')).not.toBeNull();
    expect(chatLink("other").textContent).toContain(t("sidebar.leader_needs_you", { count: 1 }));
    expect(direction("other")?.querySelector("[data-conversation-children]")).toBeNull();

    key("other", "ArrowRight");
    await flush();
    expect(disclosure("other").getAttribute("aria-expanded")).toBe("true");
    const body = direction("other")!.querySelector("[data-conversation-children]")!;
    expect(disclosure("other").getAttribute("aria-controls")).toBe(body.id);
    // Single-agent tasks, multi-agent tasks, and directly started sessions are all flattened into sub-Agent rows.
    expect([...body.querySelectorAll("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/garden/map",
      "/s/garden/soil",
      "/s/garden/light",
      "/s/garden/weather",
    ]);
    expect(body.querySelector('[data-conversation-agent][href="/s/garden/map"]')?.textContent).toContain("Map scout");
    expect(body.querySelector('[data-conversation-agent][href="/s/garden/soil"]')?.textContent).toContain("Soil notes");
    expect(body.querySelector('[data-conversation-agent][href="/s/garden/light"]')?.textContent).toContain("Sunlight notes");
    expect(body.querySelector("[data-conversation-agent-todo]")).toBeNull();
    // Needs-you task agent renders single icon slot with needs_you corner status badge and no side-by-side status mark.
    const mapRow = body.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/garden/map"]')!;
    expect(mapRow.querySelector(":scope > .status-mark")).toBeNull();
    expect(mapRow.querySelector('[data-conversation-agent-icon] [data-conversation-agent-status="needs_you"] .status-mark[data-state="needs_you"]')).not.toBeNull();
    expect(body.querySelector('a[href^="/todos?id="]')).toBeNull();
    expect(body.querySelector("[data-tree-branch-row]")).toBeNull();
    expect(body.querySelector("[data-direction-view-all]")).toBeNull();
    act(() => body.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/garden/map"]')!.click());
    expect(location.pathname).toBe("/s/garden/map");

    key("other", "ArrowLeft");
    expect(disclosure("other").getAttribute("aria-expanded")).toBe("false");
    expect(body.hasAttribute("inert")).toBe(true);
  });

  it("reserves zero chevron space for a pure-chat Recent group", async () => {
    await renderSidebar();
    expect(slot("other")).toBeUndefined();
    expect(slot("plain")).toBeUndefined();
  });

  it("opens an Assistant child from the tree before its conversation list row arrives", async () => {
    const child = { ...agent("research-chat", "Research chat"), machine_id: "hub", source: "leader", assistant: true as const, state: "needs_you" };
    tree = { ...TREE, conversations: [{ ...node("other"), sessions: [child] }] };
    await renderSidebar();
    expect(chatLink("other").textContent).toContain(t("sidebar.leader_needs_you", { count: 2 }));
    key("other", "ArrowRight");
    await flush();
    const link = direction("other")!.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/persona/research-chat"]')!;
    expect(link.textContent).toContain("Research chat");
    act(() => link.click());
    expect(location.pathname).toBe("/persona/research-chat");
  });

  it("shares the disclosure column within each Waiting and tag group independently", async () => {
    pinnedTags = ["Garden"];
    conversations.push(
      { ...conversation("waiting-tree", "Choose a color"), state: "needs_you" },
      { ...conversation("waiting-plain", "Confirm the date"), state: "needs_you" },
      { ...conversation("tag-tree", "Garden project"), tags: ["Garden"] },
      { ...conversation("tag-plain", "Seed notes"), tags: ["Garden"] },
    );
    tree = { ...TREE, conversations: [node("waiting-tree"), node("tag-tree")] };
    await renderSidebar();
    await act(async () => { await vi.dynamicImportSettled(); });
    const waiting = host.querySelector('[data-waiting-chats] [role="heading"]')?.textContent?.trim();
    expect(waiting).toBe(t("sidebar.waiting_chats"));
    expect(slot("waiting-tree")).toBe("disclosure");
    expect(slot("waiting-plain")).toBe("spacer");
    expect(slot("tag-tree")).toBe("disclosure");
    expect(slot("tag-plain")).toBe("spacer");
    expect(slot("other")).toBeUndefined();
    act(() => disclosure("tag-tree").click());
    await flush();
    expect(direction("tag-tree")?.closest('[data-tag-group="Garden"]')?.querySelector('[data-conversation-agent][href="/s/garden/map"]')).not.toBeNull();
  });

  it("renders queued waiting tasks in a calm neutral waiting tone alongside active sub-Agent rows", async () => {
    tree = {
      directions: [
        {
          id: "lead-a",
          name: "Product",
          counts: { working: 1, waiting: 1, needs_you: 0, stuck: 0, review: 0 },
          running: true,
          tasks: [
            {
              id: "t-working",
              title: "Implement parser",
              state: "working",
              agents: [{ machine_id: "mac", session_id: "s-run", title: "Parser worker", state: "working" }],
            },
            {
              id: "t-parked-pr",
              title: "Wait for upstream PR",
              state: "waiting",
              wait_kind: "pr_merge",
              agents: [],
            },
          ],
        },
        {
          id: "lead-b",
          name: "Infrastructure",
          counts: { working: 0, waiting: 1, needs_you: 0, stuck: 0, review: 0 },
          running: false,
          tasks: [
            {
              id: "t-ext",
              title: "Wait for vendor rollout",
              state: "waiting",
              wait_kind: "external_event",
              agents: [],
            },
          ],
        },
        SECRETARY,
      ],
    };
    await renderSidebar();
    // Default folded state is preserved; lead-b with only waiting tasks shows no running arc.
    expect(disclosure("lead-a").getAttribute("aria-expanded")).toBe("false");
    expect(direction("lead-b")!.querySelector('[data-shape="arc"][data-state="working"]')).toBeNull();

    act(() => disclosure("lead-a").click());
    act(() => disclosure("lead-b").click());
    await flush();

    // Active sub-Agent renders directly with its orange working state text and opens the Agent page.
    const workingAgent = direction("lead-a")!.querySelector<HTMLAnchorElement>('[data-conversation-agent][href="/s/mac/s-run"]')!;
    expect(workingAgent.textContent).toContain("Parser worker");
    expect(workingAgent.textContent).toContain(t("lib-state-labels.working"));

    // Queued waiting tasks with no live sub-Agent show calm neutral waiting badges without todo checkboxes or /todos links.
    const prRow = direction("lead-a")!.querySelector<HTMLElement>('[data-direction-queued-task="t-parked-pr"]')!;
    const prBadge = prRow.querySelector<HTMLElement>("[data-task-state]")!;
    expect(prBadge.dataset.taskState).toBe("waiting");
    expect(prBadge.textContent).toBe(t("task-wait.kind_pr_merge"));
    expect(prBadge.className).toContain("text-ink-2");
    expect(prBadge.className).not.toContain("text-orange");

    const extRow = direction("lead-b")!.querySelector<HTMLElement>('[data-direction-queued-task="t-ext"]')!;
    const extBadge = extRow.querySelector<HTMLElement>("[data-task-state]")!;
    expect(extBadge.dataset.taskState).toBe("waiting");
    expect(extBadge.textContent).toBe(t("task-wait.kind_external_event"));
    expect(extBadge.className).toContain("text-ink-2");
    expect(extBadge.className).not.toContain("text-orange");
  });

  it("deduplicates overlapping task agents and filed sessions, skips in-session subagents, and keeps queued placeholders icon-free", async () => {
    const sharedAgent = { machine_id: "mac", session_id: "shared-1", title: "Shared worker", state: "working", agent: "claude" };
    const subagentSplit = { machine_id: "mac", session_id: "shared-1@sub-1", title: "In-session subagent", state: "working", agent: "claude" };
    tree = {
      directions: [
        {
          id: "lead-a",
          name: "Product",
          counts: counts(1, 0),
          running: true,
          tasks: [
            { id: "t-shared", title: "Shared task", state: "working", agents: [sharedAgent, subagentSplit] },
            { id: "t-queued", title: "Queued without agent", state: "working", agents: [] },
          ],
          sessions: [
            { ...sharedAgent, source: "leader" },
            { machine_id: "mac", session_id: "extra-filed", title: "Direct filed worker", source: "owner", state: "idle" },
          ],
        },
        {
          id: "lead-b",
          name: "Infrastructure",
          counts: counts(0, 0),
          running: false,
          tasks: [],
          sessions: [{ machine_id: "hub", session_id: "hidden-child", title: "Hidden", source: "owner", state: "idle", assistant: true }],
        },
        SECRETARY,
      ],
    };
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={[
            { id: "lead-a", conversation: conversation("lead-a", "Product") },
            { id: "lead-b", conversation: conversation("lead-b", "Infrastructure") },
          ]}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => <span>{d.conversation?.title}</span>}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          directionTree={tree}
          agentSessions={[]}
          features={[DIRECTION_SESSIONS_FEATURE]}
          isHiddenFiledSession={(s) => s.session_id === "hidden-child"}
        />,
      );
    });
    await flush();

    // lead-b only had a hidden filed session and no tasks: disclosure arrow must NOT appear.
    expect(disclosure("lead-b")).toBeNull();

    // lead-a deduplicates shared-1 across tasks and filed sessions, omits in-session subagent split, and renders queued placeholder cleanly.
    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(direction("lead-a")!.querySelector("[data-direction-filed]")).not.toBeNull());
    const leadA = direction("lead-a")!;
    expect([...leadA.querySelectorAll<HTMLAnchorElement>("[data-conversation-agent]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/shared-1",
    ]);
    expect([...leadA.querySelectorAll<HTMLAnchorElement>("[data-direction-filed]")].map((a) => a.getAttribute("href"))).toEqual([
      "/s/mac/extra-filed",
    ]);
    expect(leadA.querySelector('[href*="sub-1"]')).toBeNull();
    const queued = leadA.querySelector<HTMLAnchorElement>('[data-direction-queued-task="t-queued"]')!;
    expect(queued).not.toBeNull();
    expect(queued.tagName).toBe("A");
    expect(queued.getAttribute("href")).toBe("/todos?id=t-queued");
    expect(queued.querySelector("svg")).toBeNull();
    expect(leadA.querySelector('a[href^="/todos?id=t-shared"]')).toBeNull();
    expect(leadA.querySelector("[data-direction-view-all]")).toBeNull();
  });

  it("lazy-loads the pre-#45605 to-do tree and Direction details footer when core/navigation.conversation-direction-todo-tree is pinned (#45815)", async () => {
    const withSessions: DirectionTree = {
      directions: [
        {
          id: "lead-a",
          name: "Product",
          counts: counts(1, 0),
          running: true,
          tasks: [
            { id: "t-run", title: "Write tests", state: "working", agents: [{ machine_id: "mac", session_id: "s1", title: "Worker 1", state: "working" }] },
          ],
          sessions: [
            { machine_id: "mac", session_id: "extra-filed", title: "Direct filed worker", source: "owner", state: "idle" },
          ],
        },
        SECRETARY,
      ],
    };
    const todoTreeBucket = {
      scope: uIPlacementScope("web:regular"),
      region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
      entries: [
        { id: uIPlacementID(NAV_CONVERSATION_DIRECTION_TODO_TREE), visibility: "pinned" as const, binding: { hosts: ["web"] } },
      ],
    };
    const todoTreePlacements: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "hub", manager_id: uIPlacementManagerID("assistant") },
        revision: uIPlacementRevision("rev-todo-tree"),
        baseline: [todoTreeBucket],
        overrides: [],
      },
      recommendation: { digest: "d1", baseline: [todoTreeBucket] },
    };
    const navigated: string[] = [];
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={[{ id: "lead-a", conversation: conversation("lead-a", "Product") }]}
          nameOf={(d) => d.conversation?.title ?? d.id}
          renderRow={(d) => <span>{d.conversation?.title}</span>}
          reg={() => () => {}}
          hover={() => {}}
          go={(to) => (e) => {
            e.preventDefault();
            navigated.push(to.name === "todos" ? `${to.name}:${to.direction ?? to.id ?? ""}` : to.name);
          }}
          directionTree={withSessions}
          agentSessions={[]}
          features={[DIRECTION_SESSIONS_FEATURE]}
          placements={todoTreePlacements}
        />,
      );
    });
    await flush();
    act(() => disclosure("lead-a").click());
    await vi.waitFor(() => expect(direction("lead-a")!.querySelector("[data-tree-branch-row]")).not.toBeNull());
    const leadA = direction("lead-a")!;
    expect(leadA.querySelector("[data-direction-todo-tree]")).not.toBeNull();
    expect(leadA.querySelector('a[href^="/todos?id=t-run"]')).not.toBeNull();
    expect(leadA.querySelector('[data-direction-filed="mac/extra-filed"]')).not.toBeNull();
    const details = leadA.querySelector<HTMLAnchorElement>("[data-direction-view-all]");
    expect(details).not.toBeNull();
    expect(details?.getAttribute("href")).toBe("/todos?direction=lead-a");
    expect(details?.getAttribute("data-ui-placement")).toBe(NAV_CONVERSATION_DIRECTION_TODO_TREE);
    expect(details?.textContent).toContain(t("external-sources.direction_details"));
    act(() => details!.click());
    expect(navigated).toContain("todos:lead-a");
    const children = leadA.querySelector(".sidebar-direction-children")!;
    expect(children.querySelector(":scope > [data-direction-todo-tree]")).not.toBeNull();
    const stylesCss = readFileSync(join(__dirname, "../styles.css"), "utf8");
    expect(stylesCss).toContain(".sidebar-direction-children:has(> [data-direction-todo-tree]) { padding-inline-start: 0; }");
    expect(stylesCss).toContain(".sidebar-direction-children:has(> [data-direction-todo-tree])::before { display: none; }");
  });
});

describe("pinned direction drag handle styles", () => {
  const stylesCss = readFileSync(join(__dirname, "../styles.css"), "utf8");
  const ruleBody = (selector: string) => {
    const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const match = new RegExp(`${escaped}\\s*\\{([^}]*)\\}`).exec(stylesCss);
    expect(match, `missing CSS rule ${selector}`).not.toBeNull();
    return match![1]!;
  };

  it("makes the whole header a grab surface without negative margin gutters or floating grip icons", () => {
    const handle = ruleBody("[data-direction-drag-handle]");
    expect(handle).toContain("cursor: grab");
    expect(handle).toContain("position: relative");
    expect(handle).not.toContain("margin-inline-start");
    expect(handle).not.toContain("padding-inline-start");
    expect(ruleBody('[data-direction-dragging] [data-direction-drag-handle]')).toContain("cursor: grabbing");
    expect(stylesCss).not.toContain(".direction-drag-grip");
  });
});

describe("SidebarDirectionsSection create-direction action", () => {
  const makePlacements = (visibility: "hidden" | "pinned"): PublicPlacements => {
    const bucket = {
      scope: uIPlacementScope("global"),
      region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION),
      entries: [{ id: uIPlacementID(NAV_CONVERSATION_CREATE_DIRECTION), visibility, binding: { hosts: ["web"] } }],
    };
    return {
      layout: {
        owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: uIPlacementManagerID("default") },
        revision: uIPlacementRevision("rev-1"),
        baseline: [bucket],
        overrides: [],
      },
      recommendation: { digest: "d1", baseline: [bucket] },
    };
  };

  it("renders nothing for 0 directions when hidden or without onCreateDirection, and shows the heading + button when enabled", () => {
    const onCreate = vi.fn();

    // 1. Default hidden: 0 directions returns null even if callback is provided.
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={[]}
          nameOf={(d) => d.id}
          renderRow={(d) => <span>{d.id}</span>}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          onCreateDirection={onCreate}
          placements={makePlacements("hidden")}
        />,
      );
    });
    expect(host.querySelector("[data-directions-section]")).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${NAV_CONVERSATION_CREATE_DIRECTION}"]`)).toBeNull();

    // 2. Enabled + onCreateDirection: renders heading + button even with 0 directions, and invokes callback on click.
    act(() => {
      root.render(
        <SidebarDirectionsSection
          directions={[]}
          nameOf={(d) => d.id}
          renderRow={(d) => <span>{d.id}</span>}
          reg={() => () => {}}
          hover={() => {}}
          go={() => (e) => e.preventDefault()}
          onCreateDirection={onCreate}
          createPlacementId={NAV_CONVERSATION_CREATE_DIRECTION}
          placements={makePlacements("pinned")}
        />,
      );
    });
    expect(host.querySelector("[data-directions-section]")).not.toBeNull();
    const btn = host.querySelector<HTMLButtonElement>(`[data-ui-placement="${NAV_CONVERSATION_CREATE_DIRECTION}"]`)!;
    expect(btn).not.toBeNull();
    expect(btn.getAttribute("aria-label")).toBe(t("sidebar.new_direction"));
    act(() => btn.click());
    expect(onCreate).toHaveBeenCalledTimes(1);
  });
});
