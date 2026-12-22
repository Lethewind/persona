// @vitest-environment jsdom
// The right-hand workspace on the side panel (#30419, Settings › Labs "Right-hand workspace"): beside an Agent chat, a
// row of tabs over the panel, ⤢ and × at its end and the panel's header a slim bar; off, one panel as before.
import { act, Profiler } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

const waits = vi.hoisted(() => ({ on: false }));
vi.mock("../lib/session-view", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../lib/session-view")>()),
  canShowTerminal: () => true,
  terminalWaits: () => waits.on,
}));

// the New tab's placement (#35847, core/shell.side-workspace-new-tab) as the owner's layout has it
const layout = vi.hoisted(() => ({ newTab: "pinned" as "pinned" | "hidden" | undefined }));
vi.mock("../lib/ui-placements-client", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/ui-placements-client")>();
  const wire = await import("../lib/ui-placements-wire");
  return {
    ...real,
    usePublicUIPlacements: (): import("../lib/ui-placements-client").PublicPlacements => ({
      layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: wire.uIPlacementManagerID("owner") },
        revision: wire.uIPlacementRevision("one"), baseline: [], overrides: [] },
      recommendation: { digest: "test", baseline: [] },
      effective: (["web:regular", "web:compact"] as const).map((scope) => ({
        scope: wire.uIPlacementScope(scope), region_id: wire.uIPlacementRegionID("core/shell.side-workspace"),
        entries: layout.newTab ? [{ id: wire.uIPlacementID("core/shell.side-workspace-new-tab"), visibility: layout.newTab, binding: { hosts: ["web"] } }] : [],
      })),
    }),
  };
});

vi.mock("../core/module-host", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../core/module-host")>()),
  standaloneOn: () => true,
}));

import { t } from "../i18n";
import { setSidebarCollapsed } from "../lib/layout";
import { closePanel, getPanel, openPanel, type Panel } from "../lib/panel";
import { currentPlatform } from "../lib/platform";
import { getState } from "../lib/store";
import type { Session } from "../lib/types";
import { resetWorkspace, WORKSPACE_LAB_KEY } from "../lib/workspace";
import { PanelHeader } from "../ui/PanelHeader";
import { parseAnsiRows } from "../lib/terminal-cells";
import { TerminalPanel } from "./session/TerminalPanel";
import { TerminalFeed } from "./session/terminal/feed";
import { SidePanel } from "./shell/overlays/SidePanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const files: Panel = { kind: "files", mid: "m1", sid: "s1", cwd: "/code" };
const terminal: Panel = { kind: "terminal", mid: "m1", sid: "s1" };
let host: HTMLDivElement;
let root: Root;

const render = (narrow?: boolean) => act(async () => {
  root.render(
    // The stack suite covers browser Back. A pending jsdom history traversal can change the next test's route.
    <SidePanel deps={{ narrow, closeOnBack: false, renderPanel: (p, { onClose }) => <div data-kind={p.kind}><PanelHeader icon="folder" title={p.kind} onClose={onClose} /></div> }} />,
  );
  // the tab row loads apart from the panel (views/WorkspaceRow.tsx)
  await import("./WorkspaceRow");
});
const tabs = () => [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
const tab = (id: string) => tabs().find((b) => b.dataset.tab === id)!;

beforeEach(() => {
  history.replaceState(null, "", "/s/m1/s1");
  Object.assign(getState(), { sessions: { m1: [{ machine_id: "m1", session_id: "s1", cwd: "/code" } as Session] }, machines: [] });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  waits.on = false;
  layout.newTab = "pinned";
  act(() => root.unmount());
  host.remove();
  act(() => closePanel());
  localStorage.removeItem(WORKSPACE_LAB_KEY);
  resetWorkspace();
  setSidebarCollapsed(false, { persist: false });
  history.replaceState(null, "", "/");
});

it("draws one panel as before while the trial is off", async () => {
  act(() => openPanel(files));
  await render();
  expect(host.querySelector('[role="tablist"]')).toBeNull();
  expect(host.querySelector("[data-panel-header]")).toBeNull();
  expect(host.querySelectorAll(`button[aria-label="${t("sidepanel.close")}"]`)).toHaveLength(1);
});

it("puts the panel under a row of tabs beside an Agent chat", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  act(() => openPanel(files));
  await render();
  // The Agent page keeps its original order.
  expect(tabs().map((b) => b.dataset.tab)).toEqual(["overview", "files", "terminal"]);
  expect(tab("files").getAttribute("aria-selected")).toBe("true");
  expect(host.querySelector('[data-panel-header="compact"]')).not.toBeNull();
  // ⤢ and × sit once, at the row's end
  expect(host.querySelectorAll(`button[aria-label="${t("sidepanel.close")}"]`)).toHaveLength(1);
  expect(host.querySelector("[data-workspace-tabs]")!.contains(host.querySelector(`button[aria-label="${t("sidepanel.close")}"]`))).toBe(true);
  act(() => tab("terminal").click());
  expect(getPanel()).toEqual(terminal);
  expect(tab("terminal").getAttribute("aria-selected")).toBe("true");
  // ⌥⌘1 (Ctrl+Alt+1 off a Mac) chooses the first tab, the overview; ⌥⌘2 Files again
  const mac = currentPlatform() === "mac";
  const chord = (n: number) => act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { code: `Digit${n}`, key: String(n), altKey: true, metaKey: mac, ctrlKey: !mac, bubbles: true })); });
  chord(1);
  expect(getPanel()).toEqual({ kind: "overview", mid: "m1", sid: "s1" });
  chord(2);
  expect(getPanel()).toEqual(files);
});

it("files the session overview and a detail it opened under the Overview tab (D3)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  act(() => openPanel({ kind: "overview", mid: "m1", sid: "s1" }));
  await render();
  expect(tab("overview").getAttribute("aria-selected")).toBe("true");
  expect(host.querySelector('[data-kind="overview"]')).not.toBeNull();
  act(() => openPanel({ kind: "background", mid: "m1", sid: "s1", run: "r1", from: "overview" }));
  expect(tab("overview").getAttribute("aria-selected")).toBe("true");
  expect(host.querySelector('[data-kind="background"]')).not.toBeNull();
  // the same detail opened from elsewhere is the temporary tab's
  act(() => openPanel({ kind: "background", mid: "m1", sid: "s1", run: "r1" }));
  expect(tab("temp").getAttribute("aria-selected")).toBe("true");
});

it("shows no tabs beside a page that is not an Agent chat", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/persona");
  act(() => openPanel(files));
  await render();
  expect(host.querySelector('[role="tablist"]')).toBeNull();
});

// the New tab (#35847): + after the tabs, and what the workspace shows with nothing in it
const addButton = () => host.querySelector<HTMLButtonElement>('[data-testid="workspace-new-tab"]')!;
const cards = () => [...host.querySelectorAll<HTMLButtonElement>("[data-workspace-page]")];
const card = (id: string) => cards().find((b) => b.dataset.workspacePage === id)!;

it("opens a New tab from + after the tabs, listing what the Agent chat can open, one of each (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  Object.assign(getState(), { features: ["git_review", "preview"] });
  try {
    act(() => openPanel(files));
    await render();
    // named, right after the tabs and outside them, on its placement
    expect(addButton().getAttribute("aria-label")).toBe(t("sidepanel.new_tab_open"));
    const placed = addButton().closest("[data-ui-placement]")!;
    expect(placed.getAttribute("data-ui-placement")).toBe("core/shell.side-workspace-new-tab");
    expect(placed.previousElementSibling?.getAttribute("role")).toBe("tablist");
    await act(async () => addButton().click());
    expect(getPanel()).toEqual({ kind: "new-tab", mid: "m1", sid: "s1" });
    expect(tab("temp").textContent).toBe(t("sidepanel.new_tab"));
    expect(tab("temp").getAttribute("aria-selected")).toBe("true");
    const page = host.querySelector("[data-workspace-new-tab]")!;
    expect(document.getElementById(page.getAttribute("aria-labelledby")!)!.textContent).toBe(t("sidepanel.new_tab_heading"));
    // the Agent's tabs in the row's order (no screen shared here), then its folder's review and preview
    expect(cards().map((b) => b.dataset.workspacePage)).toEqual(["overview", "files", "terminal", "review", "preview"]);
    expect(card("files").textContent).toBe(t("sidepanel.files"));
    // an Agent chat names no Agent; five pages go three to a row (#36746)
    expect(host.querySelector("[data-workspace-agent]")).toBeNull();
    expect(card("files").parentElement!.classList.contains("max-w-96")).toBe(true);
    // the keyboard goes on from the + into the page
    expect(document.activeElement).toBe(cards()[0]);
    // a page with a tab of its own: that tab as it was, and the New tab goes
    act(() => card("files").click());
    expect(getPanel()).toEqual(files);
    expect(tab("files").getAttribute("aria-selected")).toBe("true");
    expect(tab("temp")).toBeUndefined();
    // any other page takes the New tab's place
    await act(async () => addButton().click());
    act(() => card("review").click());
    expect(getPanel()).toEqual({ kind: "review", mid: "m1", sid: "s1", cwd: "/code" });
    expect(tab("temp").getAttribute("aria-selected")).toBe("true");
    expect(tab("temp").textContent).toBe(t("sidepanel.review"));
  } finally {
    Object.assign(getState(), { features: [] });
  }
});

it("keeps the workspace open on a New tab when its last tab closes, and closes with that one (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  act(() => openPanel({ kind: "link", url: "https://example.com/notes" }));
  await render();
  const closeTab = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("side-question.close_tab")}"]`)!;
  await act(async () => closeTab().click());
  expect(getPanel()).toEqual({ kind: "new-tab", mid: "m1", sid: "s1" });
  expect(host.querySelector("[data-workspace-new-tab]")).not.toBeNull();
  expect(document.activeElement).toBe(cards()[0]);
  act(() => closeTab().click());
  expect(getPanel()).toBeNull();
});

it("closes a New tab when the trial is switched off (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  act(() => openPanel(files));
  await render();
  await act(async () => addButton().click());
  expect(getPanel()?.kind).toBe("new-tab");
  act(() => {
    localStorage.removeItem(WORKSPACE_LAB_KEY);
    window.dispatchEvent(new StorageEvent("storage", { key: WORKSPACE_LAB_KEY }));
  });
  expect(getPanel()).toBeNull();
});

it("shows the + by default, where the layout does not name the New tab's placement (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  layout.newTab = undefined;
  act(() => openPanel(files));
  await render();
  expect(addButton()).not.toBeNull();
});

it("has no +, no New tab and closes as before while the New tab's placement is hidden (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  layout.newTab = "hidden";
  act(() => openPanel({ kind: "link", url: "https://example.com/notes" }));
  await render();
  expect(host.querySelector('[data-testid="workspace-new-tab"]')).toBeNull();
  act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("side-question.close_tab")}"]`)!.click());
  expect(getPanel()).toBeNull();
  // a New tab brought back while hidden (⌘B) shows no page and goes
  await act(async () => openPanel({ kind: "new-tab", mid: "m1", sid: "s1" }));
  expect(cards()).toHaveLength(0);
  expect(getPanel()).toBeNull();
});

it("names the followed Agent once, over a Persona chat's pages of it (#35847, #36746)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/persona");
  const todo = { id: "t1", title: "Kyoto plan", origin: "main", manager: "home", created_at: "2026-12-12T10:00:00Z", updated_at: "2026-12-12T10:00:00Z", agents: [{ machine_id: "m2", session_id: "a1", title: "a1" }] };
  try {
    Object.assign(getState(), {
      assistant: { machine_id: "hub", main: "main", manager: "home", conversations: [] },
      todos: [todo],
      sessions: { m2: [{ machine_id: "m2", session_id: "a1", title: "a1", cwd: "/trip/a1", status: "working" } as Session] },
      machines: [{ id: "m2", name: "Studio", online: true }],
    });
    act(() => openPanel({ kind: "task", todo: "t1", manager: "home", agent: { mid: "m2", sid: "a1" } }));
    await render();
    await act(async () => addButton().click());
    expect(cards().map((b) => b.dataset.workspacePage)).toEqual(["tasks", "chat", "files", "terminal"]);
    expect(card("tasks").textContent).toBe(t("sidepanel.tab_tasks"));
    expect(card("chat").textContent).toBe(t("chat-chatview.chat"));
    expect(card("files").textContent).toBe(t("sidepanel.files"));
    // once, after the chat's own Tasks and before the Agent's pages, not a cut-off line on each card
    const named = [...host.querySelectorAll("[data-workspace-agent]")];
    expect(named.map((el) => el.textContent)).toEqual(["Kyoto plan"]);
    expect(named[0]!.compareDocumentPosition(card("tasks")) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
    expect(named[0]!.compareDocumentPosition(card("chat")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  } finally {
    Object.assign(getState(), { assistant: null, todos: [] });
  }
});

it("puts + between the segments and × where the panel covers the page (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  act(() => openPanel(files));
  await render(true);
  const row = host.querySelector("[data-workspace-segments]")!;
  const kids = [...row.children];
  const group = kids.findIndex((el) => el.matches('[role="radiogroup"]') || el.querySelector('[role="radiogroup"]'));
  expect(kids.indexOf(addButton().closest("[data-ui-placement]")!)).toBe(group + 1);
  expect(kids[group + 2]!.getAttribute("aria-label")).toBe(t("sidepanel.close"));
  await act(async () => addButton().click());
  const seg = host.querySelector<HTMLButtonElement>('[data-workspace-segment="temp"]')!;
  expect(seg.textContent).toBe(t("sidepanel.new_tab"));
  expect(seg.getAttribute("aria-checked")).toBe("true");
  expect(cards().map((b) => b.dataset.workspacePage)).toEqual(["overview", "files", "terminal"]);
});

it("lists a Persona chat's Tasks on its New tab, saying where the Agent's pages come from (#35847)", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/persona");
  const tasks = { kind: "conversation-tasks", mid: "hub", sid: "main", manager: "home" } as const;
  try {
    Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", manager: "home", conversations: [] }, todos: [] });
    act(() => openPanel(tasks));
    await render();
    await act(async () => addButton().click());
    expect(cards().map((b) => b.dataset.workspacePage)).toEqual(["tasks"]);
    expect(host.querySelector("[data-workspace-new-tab]")!.textContent).toContain(t("sidepanel.new_tab_no_agent"));
    act(() => card("tasks").click());
    expect(getPanel()).toEqual(tasks);
    expect(tab("temp")).toBeUndefined();
  } finally {
    Object.assign(getState(), { assistant: null, todos: [] });
  }
});

it("keeps the Terminal tab's terminal mounted, out of sight and reach, while another tab is shown", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  act(() => openPanel(files));
  await render();
  act(() => tab("terminal").click());
  const term = host.querySelector('[data-kind="terminal"]');
  expect(term).not.toBeNull();
  expect(host.querySelector('[data-kept-panel="terminal"]')!.getAttribute("data-workspace-kept")).toBe("shown");
  act(() => tab("files").click());
  const layer = host.querySelector('[data-kept-panel="terminal"]')!;
  expect(layer.getAttribute("data-workspace-kept")).toBe("kept");
  expect(layer.hasAttribute("inert")).toBe(true);
  expect(layer.getAttribute("aria-hidden")).toBe("true");
  expect(host.querySelector('[data-kind="files"]')).not.toBeNull();
  // the same terminal, never mounted again
  expect(host.querySelector('[data-kind="terminal"]')).toBe(term);
  act(() => tab("terminal").click());
  expect(host.querySelector('[data-kind="terminal"]')).toBe(term);
  expect(host.querySelectorAll('[data-kind="terminal"]')).toHaveLength(1);
  // closing the panel lets it go
  act(() => closePanel());
  expect(host.querySelector('[data-kind="terminal"]')).toBeNull();
});

it("marks the Terminal tab while the terminal waits on a dialog, until it is chosen", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  waits.on = true;
  act(() => openPanel(files));
  await render();
  expect(tab("terminal").querySelector('[data-needs-dot="terminal"]')).not.toBeNull();
  expect(tab("files").querySelector('[data-needs-dot="terminal"]')).toBeNull();
  act(() => tab("terminal").click());
  expect(tab("terminal").querySelector('[data-needs-dot="terminal"]')).toBeNull();
});

it("is one segmented control where the panel covers the page (a phone): the same tabs and dots, × at its end", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  waits.on = true;
  act(() => openPanel(files));
  await render(true);
  expect(host.querySelector('[role="tablist"]')).toBeNull();
  const segs = () => [...host.querySelectorAll<HTMLButtonElement>('[data-workspace-segments] [role="radiogroup"] > [role="radio"]')];
  const seg = (id: string) => segs().find((b) => b.dataset.workspaceSegment === id)!;
  expect(segs().map((b) => b.dataset.workspaceSegment)).toEqual(["overview", "files", "terminal"]);
  expect(seg("files").getAttribute("aria-checked")).toBe("true");
  // one keyboard stop, the chosen segment
  expect(segs().map((b) => b.tabIndex)).toEqual([-1, 0, -1]);
  expect(seg("terminal").querySelector('[data-needs-dot="terminal"]')).not.toBeNull();
  // × once, at the row's end (no ⤢ where the panel covers the page)
  const close = host.querySelectorAll(`button[aria-label="${t("sidepanel.close")}"]`);
  expect(close).toHaveLength(1);
  expect(host.querySelector("[data-workspace-segments]")!.contains(close[0]!)).toBe(true);
  expect(host.querySelector(`button[aria-label="${t("sidepanel.expand_fullscreen")}"]`)).toBeNull();
  act(() => seg("terminal").click());
  expect(getPanel()).toEqual(terminal);
  expect(seg("terminal").getAttribute("aria-checked")).toBe("true");
  // the arrow keys choose the segment they reach
  act(() => { seg("terminal").dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true })); });
  expect(getPanel()).toEqual(files);
  // what a message opens is the temporary segment, chosen
  act(() => openPanel({ kind: "link", url: "https://example.com/notes" }));
  expect(segs().map((b) => b.dataset.workspaceSegment)).toEqual(["overview", "files", "terminal", "temp"]);
  expect(seg("temp").getAttribute("aria-checked")).toBe("true");
  expect(seg("temp").textContent).toBe("example.com");
});

it("keeps the Screen tab's screen connected for 30 seconds after another tab is chosen, then lets it go", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    localStorage.setItem(WORKSPACE_LAB_KEY, "1");
    Object.assign(getState(), { machines: [{ id: "m1", name: "Mac", online: true, computer: { enabled: true, screen_sharing: true } }] });
    act(() => openPanel({ kind: "screen", mid: "m1" }));
    await render();
    const screen = host.querySelector('[data-kind="screen"]');
    expect(screen).not.toBeNull();
    act(() => tabs().find((b) => b.dataset.tab === "files")!.click());
    expect(host.querySelector('[data-kept-panel="screen"]')!.getAttribute("data-workspace-kept")).toBe("kept");
    act(() => vi.advanceTimersByTime(29_000));
    act(() => tabs().find((b) => b.dataset.tab === "screen")!.click());
    // back within 30 seconds: the same screen, never connected again
    expect(host.querySelector('[data-kind="screen"]')).toBe(screen);
    act(() => tabs().find((b) => b.dataset.tab === "files")!.click());
    act(() => vi.advanceTimersByTime(30_000));
    expect(host.querySelector('[data-kind="screen"]')).toBeNull();
    // chosen again: a new one
    act(() => tabs().find((b) => b.dataset.tab === "screen")!.click());
    expect(host.querySelector('[data-kind="screen"]')).not.toBeNull();
    expect(host.querySelector('[data-kind="screen"]')).not.toBe(screen);
  } finally {
    vi.useRealTimers();
  }
});

it.each(["main", "trip", "other"])("opens the right workspace for %s and keeps explicit Tasks available", async (sid) => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", sid === "main" ? "/persona" : "/persona/" + sid);
  const tasks = { kind: "conversation-tasks", mid: "hub", sid, manager: "home" } as const;
  const start = { ...tasks, workspaceDefault: true };
  const agent = { machine_id: "m1", session_id: "s1" };
  const todo = { id: "t1", title: "Trip", origin: sid, manager: "home", agents: [agent] };
  try {
    Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", manager: "home", conversations: [], leaders: ["trip"] }, todos: [] });
    act(() => openPanel(start));
    await render(false);
    expect(tab("tasks").getAttribute("aria-selected")).toBe("true");
    Object.assign(getState(), { todos: [todo] });
    await render(false);
    if (sid === "other") {
      expect(getPanel()).toEqual(start);
      expect(tab("tasks").getAttribute("aria-selected")).toBe("true");
      return;
    }
    expect(getPanel()).toMatchObject({ kind: "task", todo: "t1", agent: { mid: "m1", sid: "s1" } });
    expect(tabs().map((b) => b.dataset.tab)).toEqual(["chat", "files"]);
    expect(tab("chat").getAttribute("aria-selected")).toBe("true");
    act(() => tab("files").click());
    act(() => setSidebarCollapsed(true, { persist: false }));
    expect(tab("tasks")).toBeDefined();
    expect(getPanel()).toEqual(files);
    act(() => setSidebarCollapsed(false, { persist: false }));
    expect(tab("tasks")).toBeUndefined();
    expect(getPanel()).toEqual(files);
    act(() => closePanel());
    act(() => openPanel(start));
    expect(getPanel()).toEqual(files);
    await render(true);
    expect(host.querySelector('[data-workspace-segment="tasks"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-workspace-segment="tasks"]')!.click());
    await render(false);
    expect(tab("tasks").getAttribute("aria-selected")).toBe("true");
    act(() => tab("chat").click());
    expect(tab("tasks")).toBeUndefined();
    act(() => openPanel(tasks));
    expect(getPanel()).toEqual(tasks);
    expect(tab("tasks").getAttribute("aria-selected")).toBe("true");
    act(() => tab("files").click());
    act(() => closePanel());
    Object.assign(getState(), { todos: [{ ...todo, id: "t2", agents: [{ ...agent, session_id: "s2" }] }] });
    act(() => openPanel(start));
    expect(getPanel()).toMatchObject({ kind: "task", todo: "t2", agent: { mid: "m1", sid: "s2" } });
    expect(tab("files")).toBeUndefined();
  } finally {
    Object.assign(getState(), { assistant: null, todos: [] });
  }
});

it("beside a Persona chat: Files follows the picker and Terminal appears on demand", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/persona");
  const todo = (id: string, title: string, agent: string, at: string) => ({
    id, title, origin: "main", manager: "home", created_at: at, updated_at: at, agents: [{ machine_id: "m2", session_id: agent, title }],
  });
  const agent = (sid: string, state: string) => ({ machine_id: "m2", session_id: sid, title: sid, cwd: "/trip/" + sid, status: state === "needs_you" ? "blocked" : "working", state } as Session);
  try {
    Object.assign(getState(), {
      assistant: { machine_id: "hub", main: "main", manager: "home", conversations: [] },
      todos: [todo("t1", "Kyoto plan", "a1", "2026-12-12T10:00:00Z"), todo("t2", "Hotel prices", "a2", "2026-12-12T11:00:00Z")],
      sessions: { m2: [agent("a1", "working"), agent("a2", "needs_you")] },
      machines: [{ id: "m2", name: "Studio", online: true }],
    });
    act(() => openPanel({ kind: "task", todo: "t1", manager: "home", agent: { mid: "m2", sid: "a1" } }));
    await render();
    expect(tab("tasks")).toBeUndefined();
    act(() => setSidebarCollapsed(true, { persist: false }));
    expect(tabs().map((b) => b.dataset.tab)).toEqual(["tasks", "chat", "files"]);
    expect(tabs()[1]!.getAttribute("aria-selected")).toBe("true");
    // the other Agent waits for you: the Tasks tab says so
    expect(tabs()[0]!.querySelector('[data-needs-dot="tasks"]')).not.toBeNull();
    act(() => setSidebarCollapsed(false, { persist: false }));
    const picker = () => host.querySelector<HTMLButtonElement>("[data-workspace-subject]")!;
    expect(picker().dataset.workspaceSubject).toBe("m2/a1");
    expect(picker().textContent).toContain("Kyoto plan");
    expect(picker().textContent).toContain("Studio");
    const pick = (label: string) => {
      act(() => picker().click());
      const item = [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')].find((x) => x.textContent?.includes(label));
      act(() => item!.click());
    };
    act(() => tab("files").click());
    expect(getPanel()).toEqual({ kind: "files", mid: "m2", sid: "a1", cwd: "/trip/a1" });
    pick("Hotel prices");
    expect(getPanel()).toEqual({ kind: "files", mid: "m2", sid: "a2", cwd: "/trip/a2" });
    expect(tab("files").getAttribute("aria-selected")).toBe("true");
    act(() => openPanel({ kind: "git", mid: "m2", sid: "a2", cwd: "/trip/a2" }, { push: true }));
    expect(tab("files").getAttribute("aria-selected")).toBe("true");
    expect(picker().dataset.workspaceSubject).toBe("m2/a2");
    pick("Kyoto plan");
    expect(getPanel()).toEqual({ kind: "files", mid: "m2", sid: "a1", cwd: "/trip/a1" });

    waits.on = true;
    await render();
    expect(tab("terminal").querySelector('[data-needs-dot="terminal"]')).not.toBeNull();
    waits.on = false;
    await render();
    expect(tab("terminal")).toBeUndefined();
    act(() => tab("chat").click());
    act(() => openPanel({ kind: "terminal", mid: "m2", sid: "a1" }, { push: true }));
    expect(tab("terminal").getAttribute("aria-selected")).toBe("true");
    pick("Hotel prices");
    expect(getPanel()).toEqual({ kind: "terminal", mid: "m2", sid: "a2" });
    expect(picker().dataset.workspaceSubject).toBe("m2/a2");
    act(() => tab("files").click());
    expect(tab("terminal").getAttribute("aria-selected")).toBe("false");
    act(() => setSidebarCollapsed(true, { persist: false }));
    act(() => tab("tasks").click());
    expect(getPanel()).toEqual({ kind: "conversation-tasks", mid: "hub", sid: "main", manager: "home" });
    // Tasks opens a row by its todo ID alone. Resolve the worker before reusing any tab.
    act(() => openPanel({ kind: "task", todo: "t1" }, { push: true }));
    expect(tab("chat").getAttribute("aria-selected")).toBe("true");
    expect(picker().dataset.workspaceSubject).toBe("m2/a1");
    expect(tab("terminal")).toBeUndefined();
    act(() => tab("files").click());
    expect(getPanel()).toEqual({ kind: "files", mid: "m2", sid: "a1", cwd: "/trip/a1" });
  } finally {
    Object.assign(getState(), { assistant: null, todos: [] });
  }
});

it("replaces an open Git stack only when the followed task loses its worker", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/persona/main");
  const first = { machine_id: "m1", session_id: "s1" };
  const next = { machine_id: "m2", session_id: "s2" };
  const todo = { id: "t1", title: "Trip", origin: "main", manager: "home", agents: [first, next] };
  try {
    Object.assign(getState(), {
      assistant: { machine_id: "hub", main: "main", manager: "home", conversations: [] },
      todos: [todo],
      sessions: { m1: [{ ...first, cwd: "/code" }], m2: [{ ...next, cwd: "/trip", state: "needs_you" }] },
    });
    act(() => openPanel({ kind: "task", todo: "t1", manager: "home", agent: { mid: "m1", sid: "s1" } }));
    await render();
    act(() => tab("files").click());
    const git = { ...files, kind: "git" } as const;
    act(() => openPanel(git, { push: true }));
    Object.assign(getState(), { todos: [{ ...todo, agents: [next, first] }] });
    await render();
    expect(getPanel()).toEqual(git);

    Object.assign(getState(), { todos: [{ ...todo, agents: [next] }] });
    await render();
    expect(getPanel()).toEqual({ kind: "files", mid: "m2", sid: "s2", cwd: "/trip" });
    expect(tab("files").getAttribute("aria-selected")).toBe("true");
    act(() => tab("chat").click());
    expect(getPanel()).toMatchObject({ kind: "task", todo: "t1", agent: { mid: "m2", sid: "s2" } });
    act(() => tab("files").click());
    Object.assign(getState(), { todos: [{ ...todo, agents: [] }] });
    await render();
    expect(tab("chat").getAttribute("aria-selected")).toBe("true");
    expect(tab("files")).toBeUndefined();
  } finally {
    Object.assign(getState(), { assistant: null, todos: [] });
  }
});

it("keeps the Clear Context replacement while its task link is pending", async () => {
  localStorage.setItem(WORKSPACE_LAB_KEY, "1");
  history.replaceState(null, "", "/persona/main");
  const agent = { mid: "m1", sid: "s1", awaitingLink: true };
  try {
    Object.assign(getState(), { todos: [{ id: "t1", origin: "main", title: "Trip", agents: [{ machine_id: "m1", session_id: "old" }] }] });
    act(() => openPanel({ kind: "task", todo: "t1", agent }));
    await render();
    expect(getPanel()).toMatchObject({ kind: "task", agent });
    act(() => tab("files").click());
    expect(getPanel()).toEqual(files);
  } finally {
    Object.assign(getState(), { todos: [] });
  }
});

it("freezes hidden TerminalPanel rows and layout, catches up on return and releases the feed after 30 seconds", async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  localStorage.setItem("persona.terminal.keyBar", "0");
  const commits = vi.fn();
  const height = vi.fn(() => 500);
  const listeners = new Set<() => void>();
  let write: (text: string) => void;
  const mount = vi.spyOn(TerminalFeed.prototype, "mount").mockImplementation(async function (this: TerminalFeed, _host, viewport) {
    Object.defineProperty(viewport, "scrollHeight", { get: height });
    let view = this.snapshot();
    this.snapshot = () => view;
    this.subscribe = (listener) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    };
    write = (text) => {
      view = { ...view, loaded: true, screen: { rows: parseAnsiRows(text), cursor: null } };
      listeners.forEach((listener) => listener());
    };
  });
  const dispose = vi.spyOn(TerminalFeed.prototype, "dispose");
  try {
    localStorage.setItem(WORKSPACE_LAB_KEY, "1");
    act(() => openPanel(terminal));
    await act(async () => {
      root.render(<SidePanel deps={{ renderPanel: (p, { onClose }) => p.kind === "terminal" ? (
        <Profiler id="terminal" onRender={commits}><TerminalPanel mid={p.mid} sid={p.sid} onClose={onClose} /></Profiler>
      ) : null }} />);
      await import("./WorkspaceRow");
    });
    act(() => write("first frame"));
    const layer = host.querySelector('[data-kept-panel="terminal"]')!;
    expect(layer.textContent).toContain("first frame");
    height.mockClear();
    await act(async () => tab("files").click());
    expect(listeners.size).toBe(0);
    commits.mockClear();
    for (let frame = 1; frame <= 100; frame++) act(() => write("output " + frame));
    expect(commits).not.toHaveBeenCalled();
    expect(layer.textContent).toContain("first frame");
    expect(height).not.toHaveBeenCalled();

    act(() => vi.advanceTimersByTime(29_999));
    act(() => tab("terminal").click());
    expect(host.querySelector('[data-kept-panel="terminal"]')).toBe(layer);
    expect(mount).toHaveBeenCalledTimes(1);
    expect(layer.textContent).toContain("output 100");
    expect(height).toHaveBeenCalledTimes(1);
    act(() => write("live again"));
    expect(layer.textContent).toContain("live again");

    act(() => tab("files").click());
    act(() => vi.advanceTimersByTime(29_999));
    expect(dispose).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(1));
    expect(dispose).toHaveBeenCalledTimes(1);
    expect(layer.isConnected).toBe(false);
    act(() => tab("terminal").click());
    expect(mount).toHaveBeenCalledTimes(2);
  } finally {
    localStorage.removeItem("persona.terminal.keyBar");
    vi.restoreAllMocks();
    vi.useRealTimers();
  }
});
