// The right-hand workspace (#30419; Settings › Labs "Right-hand workspace", lib/labs-workspace.ts): while the trial is on,
// the panel beside an Agent chat is a row of tabs (views/WorkspaceTabs.tsx). lib/panel.ts still holds what is shown and
// its back stack; this module files every change of it under a tab and keeps each tab's stack, so choosing a tab again
// puts its panels back as they were, and switching tabs is never a step on the back stack.
//
// Where a panel goes: one drilled into from inside the panel (pushed, popped or replaced in place) stays in the tab it
// was opened from; one opened from outside goes to its kind's tab: the Agent's Overview (the session overview and a
// detail it opened, D3), its Files (and Git), its Terminal, the screen of the computer it runs on, else the one temporary
// tab, which the next such panel replaces. Terminals, screens and a Persona worker's files move to their own tabs even
// when opened from another tab. Closing the panel closes the temporary tab and keeps the others.
//
// A Persona chat's workspace (the owner's D12) follows one of the Agents the chat handed work to, its subject: Tasks (the
// chat's to-dos), then the Agent's Chat, Files, Terminal and Screen. Opening a task or one of the Agent's panels follows
// that Agent; the picker (views/WorkspaceTabs.tsx) changes the subject and stays on the tab shown.
//
// The New tab (#35847, panel kind "new-tab"): + beside the tabs puts it in the temporary tab's place, and it is what the
// workspace shows when its last tab closes with no tab to go back to. It lists what the conversation can open; a page
// with a tab of its own shows that tab as it was (one of each), any other takes the New tab's place.
import { useSyncExternalStore } from "react";
import { executionMachineId } from "./mesh";
import { taskChatAgents, taskRoute } from "./handoff";
import { canGoBack, closePanel, getPanel, openPanel, popPanel, subscribePanel, type Panel } from "./panel";
import { routeAt, type Route } from "./router";
import { getSession } from "./store";
import { splitSubagentLink } from "./subagent-link";
import type { Todo, TodoAgent } from "./todos";

// The trial's switch as the side panel reads it; Settings › Labs writes it (lib/labs-workspace.ts spells the same key, a
// test holds them equal). Neither the chat's first screen nor a module the two lazy parts share carries it: a shared one
// would be a chunk of its own, whose name the first screen's preload map would list.
export const WORKSPACE_LAB_KEY = "persona.labs.side_workspace";

export function workspaceLab(): boolean {
  try {
    return localStorage.getItem(WORKSPACE_LAB_KEY) === "1";
  } catch {
    return false;
  }
}

function subscribeWorkspaceLab(l: () => void): () => void {
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === WORKSPACE_LAB_KEY) l();
  };
  window.addEventListener("storage", storage);
  return () => window.removeEventListener("storage", storage);
}

/** The switch, kept current (the Labs page in this tab, or another tab). */
export function useWorkspaceLab(): boolean {
  return useSyncExternalStore(subscribeWorkspaceLab, workspaceLab, () => false);
}

export type WorkspaceTab = "tasks" | "chat" | "overview" | "files" | "terminal" | "screen" | "temp";

/** The conversation a page shows, the one the workspace belongs to: an Agent's chat, or a Persona chat (`persona`, `sid`
 *  its id, "" for the main chat; `mid` ""). */
export interface WorkspacePage {
  mid: string;
  sid: string;
  persona?: true;
}

/** The Agent a Persona chat's workspace follows (D12): its session once known, and the to-do it works on, if any. */
export interface WorkspaceSubject {
  mid?: string;
  sid?: string;
  todo?: string;
  manager?: string;
}

/** A Persona chat's to-dos: the ones it opened or supervises, of its manager (`fallbackManager` stands for a to-do that
 *  names none). The same rule as the chat's Tasks panel (views/chat/ConversationTasksPanel.tsx conversationTasks; a test
 *  holds them equal), written here so the side panel does not load that panel's chunk to list the chat's Agents. */
export function chatTasks<T extends { manager?: string; origin?: string; supervision?: { supervisor?: string } | null }>(
  todos: readonly T[], sid: string, manager: string, fallbackManager: string,
): T[] {
  return todos.filter((todo) => (todo.manager ?? fallbackManager) === manager && (todo.origin === sid || todo.supervision?.supervisor === sid));
}

/** The conversation `route` shows: an Agent's (a session's page, or a tab's page at its pane, `/t/…/<sid>`, where an
 *  Agent's page settles; a subagent's link shows its parent's chat) or a Persona chat's. Null on any other page. */
export function pageOfRoute(route: Route | null): WorkspacePage | null {
  if (route?.name === "persona") return { mid: "", sid: route.sid ?? "", persona: true };
  if ((route?.name !== "session" && route?.name !== "tab") || !route.sid) return null;
  const sub = splitSubagentLink(route.sid);
  return { mid: route.mid, sid: sub ? sub.parent : route.sid };
}

function pageNow(): WorkspacePage | null {
  return typeof location === "undefined" ? null : pageOfRoute(routeAt(location.href));
}

/** The computer whose screen the page's Screen tab shows: the one the Agent runs on (a Persona chat's: its subject's). */
export function screenMachine(page: WorkspacePage): string {
  const agent = page.persona ? memoryOf(page).subject : page;
  const s = agent?.mid && agent.sid ? getSession(agent.mid, agent.sid) : undefined;
  return s ? executionMachineId(s) : (agent?.mid ?? "");
}

/** The tab a panel opened from outside goes to on `page`. */
export function homeTab(page: WorkspacePage, p: Panel): WorkspaceTab {
  if (page.persona) {
    if (p.kind === "conversation-tasks") return "tasks";
    if (p.kind === "task" || p.kind === "agent") return "chat";
    if ((p.kind === "files" || p.kind === "git") && p.sid) return "files";
    if (p.kind === "terminal") return "terminal";
    if (p.kind === "screen") return "screen";
    return "temp";
  }
  const own = "sid" in p && p.mid === page.mid && p.sid === page.sid;
  // the overview and a detail it opened (#30419, D3): the Overview tab
  if (own && (p.kind === "overview" || ((p.kind === "background" || p.kind === "subagent") && p.from === "overview"))) return "overview";
  if ((p.kind === "files" || p.kind === "git") && own) return "files";
  if (p.kind === "terminal" && own) return "terminal";
  if (p.kind === "screen" && p.mid === screenMachine(page)) return "screen";
  return "temp";
}

const SUBJECT_STACKS = new Set<WorkspaceTab>(["chat", "files", "terminal", "screen"]);

interface Memory {
  active?: WorkspaceTab;
  /** The last fixed tab shown: where closing the temporary tab goes back to. */
  lastFixed?: Exclude<WorkspaceTab, "temp">;
  /** The worker view to resume when reopening the workspace from the chat header. */
  workerTab?: "chat" | "files";
  /** Each tab's stack, its shown panel last. */
  stacks: Partial<Record<WorkspaceTab, readonly Panel[]>>;
  /** A Persona chat's: the Agent its Chat, Files, Terminal and Screen tabs show. */
  subject?: WorkspaceSubject;
}

/** The Agent a Persona chat's panel stands for, as a subject (`was`: the subject now, whose to-do the same Agent's files
 *  and terminal keep); undefined for any other panel. A task shows its lead Agent unless it names one. */
function subjectOf(p: Panel, was?: WorkspaceSubject): WorkspaceSubject | undefined {
  if (p.kind === "agent") return { mid: p.mid, sid: p.sid };
  if (p.kind === "terminal" || ((p.kind === "files" || p.kind === "git") && p.sid)) {
    return was?.mid === p.mid && was.sid === p.sid ? was : { mid: p.mid, sid: p.sid };
  }
  if (p.kind !== "task") return undefined;
  const lead = p.agent ?? (() => {
    const r = taskRoute(p.todo, p.manager);
    return r.name === "session" ? { mid: r.mid, sid: r.sid } : undefined;
  })();
  return { todo: p.todo, manager: p.manager, mid: lead?.mid, sid: lead?.sid };
}

/** How many conversations' tabs are kept (this page's life only). */
const KEPT_PAGES = 50;
const memory = new Map<string, Memory>();

function memoryOf(page: WorkspacePage): Memory {
  const key = `${page.mid}/${page.sid}`;
  let m = memory.get(key);
  if (!m) {
    m = { stacks: {} };
    memory.set(key, m);
    if (memory.size > KEPT_PAGES) memory.delete(memory.keys().next().value!);
  }
  return m;
}

/** What the workspace of `page` holds now: the chosen tab, the temporary tab's shown panel, and the Terminal and Screen
 *  tabs' own panels, which the side panel keeps mounted for 30 seconds while another tab is shown, if any. */
export function workspaceOf(page: WorkspacePage): {
  active?: WorkspaceTab;
  temp?: Panel;
  terminal?: Extract<Panel, { kind: "terminal" }>;
  screen?: Extract<Panel, { kind: "screen" }>;
  subject?: WorkspaceSubject;
  /** The tabs that show something now (a tab not offered any more still shows what it held). */
  held: readonly WorkspaceTab[];
} {
  const m = memoryOf(page);
  const temp = m.stacks.temp;
  const terminal = m.stacks.terminal?.find((p): p is Extract<Panel, { kind: "terminal" }> => p.kind === "terminal");
  const screen = m.stacks.screen?.find((p): p is Extract<Panel, { kind: "screen" }> => p.kind === "screen");
  const held = (Object.keys(m.stacks) as WorkspaceTab[]).filter((tab) => m.stacks[tab]?.length);
  return { active: m.active, temp: temp?.[temp.length - 1], terminal, screen, subject: m.subject, held };
}

const listeners = new Set<() => void>();
let version = 0;
const changed = () => {
  version += 1;
  listeners.forEach((l) => l());
};

export function subscribeWorkspace(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}

export const workspaceVersion = () => version;

// What the panel showed last, and whether it had a way back. lib/panel.ts lends no getter for its back stack (one the
// first screen would then have to keep), so each tab's stack is followed here as the panel changes, and read for
// certain by popping it (drain) at the moment it is put aside for another tab's.
let seen: { current: Panel | null; back: boolean } = { current: null, back: false };
let applying = false;
let watching = false;

const remember = (m: Memory, tab: WorkspaceTab, stack: readonly Panel[]) => {
  m.active = tab;
  m.stacks[tab] = stack;
  if (tab !== "temp") m.lastFixed = tab;
  if (tab === "chat" || tab === "files") m.workerTab = tab;
};

/** Shows `stack` (its last panel, the rest under it as the back stack) without filing the steps under any tab. */
function apply(stack: readonly Panel[]) {
  applying = true;
  try {
    openPanel(stack[0]!, { push: false });
    for (const p of stack.slice(1)) openPanel(p, { push: true });
  } finally {
    applying = false;
    seen = { current: getPanel(), back: canGoBack() };
  }
}

/** The panels shown now, the back stack's first: read by popping them all, without filing the steps. The caller shows
 *  another stack at once. */
function drain(): Panel[] {
  const stack: Panel[] = [];
  applying = true;
  try {
    for (let p = getPanel(); p; p = getPanel()) {
      stack.unshift(p);
      if (!canGoBack()) break;
      popPanel();
    }
  } finally {
    applying = false;
  }
  return stack;
}

function observe() {
  const current = getPanel();
  const back = canGoBack();
  const was = seen;
  seen = { current, back };
  if (applying || !workspaceLab()) return;
  const page = pageNow();
  if (!page) return;
  const m = memoryOf(page);
  if (!current) {
    // closed: the temporary tab goes with it, the others keep where they were
    if (m.stacks.temp) {
      delete m.stacks.temp;
      if (m.active === "temp") m.active = m.lastFixed;
      changed();
    }
    return;
  }
  const shown = m.active ? m.stacks[m.active] : undefined;
  if (current === was.current) {
    // the back stack cleared under the same panel (the page moved on, the panel stayed): filed on this page as if opened
    // from outside, unless it is already what this page's chosen tab shows
    if (back || !was.back || shown?.[shown.length - 1] === current) return;
    remember(m, homeTab(page, current), [current]);
    changed();
    return;
  }
  // with a way back the panel was drilled into (pushed, popped to an earlier one, replaced in place): the tab it was
  // opened from; without one it was opened from outside (or popped to its first): its kind's tab
  const inPlace = back && Boolean(was.current) && m.active !== undefined;
  const home = homeTab(page, current);
  if (!inPlace) {
    remember(m, home, [current]);
  } else {
    const at = shown?.indexOf(current) ?? -1;
    // A Tasks row opens the worker's Chat so its Files and Terminal follow that worker too.
    const fromTasks = page.persona && m.active === "tasks" && home === "chat";
    const dedicated = home === "terminal" || home === "screen" || (page.persona && home === "files") || fromTasks;
    if (at < 0 && dedicated && m.active !== home) {
      // a dedicated panel opened from inside another tab: that tab goes back to what it showed, this one to its own tab
      const stack = drain();
      m.stacks[m.active!] = stack.slice(0, -1);
      remember(m, home, [current]);
      apply([current]);
    } else {
      remember(m, m.active!, at >= 0 ? shown!.slice(0, at + 1) : [...(shown ?? []), current]);
    }
  }
  // Opening another worker directly also changes the subject. Do not restore the previous worker's files or terminal.
  if (page.persona && (m.active === "chat" || m.active === "files" || m.active === "terminal")) {
    const next = subjectOf(current, m.subject);
    if (next && (next.mid !== m.subject?.mid || next.sid !== m.subject?.sid)) {
      for (const tab of SUBJECT_STACKS) if (tab !== m.active) delete m.stacks[tab];
    }
    if (next) m.subject = next;
  }
  changed();
}

/** Starts filing the panel's changes (once): what is open now is filed as opened from outside. */
export function watchWorkspace() {
  if (watching) return;
  watching = true;
  seen = { current: null, back: false };
  subscribePanel(observe);
  observe();
}

/** Chooses `tab` on `page`: what it showed last, else `fallback` (a fixed tab's own panel). */
export function chooseTab(page: WorkspacePage, tab: WorkspaceTab, fallback?: Panel, subject?: WorkspaceSubject) {
  const m = memoryOf(page);
  if (getPanel() && m.active) m.stacks[m.active] = drain();
  const kept = m.stacks[tab];
  const stack = kept?.length ? kept.slice() : fallback ? [fallback] : undefined;
  if (!stack) return;
  // Selecting Tasks is explicit even when the saved panel came from the Workspace button.
  const top = stack.at(-1);
  if (top?.kind === "conversation-tasks" && top.workspaceDefault) {
    stack[stack.length - 1] = { ...top, workspaceDefault: false };
  }
  // A first click from Tasks pins the suggested worker even if the roster is reordered later.
  if (page.persona && SUBJECT_STACKS.has(tab)) m.subject ??= subject ?? subjectOf(stack[0]!);
  remember(m, tab, stack);
  apply(stack);
  changed();
}

/** Resolve the Workspace button's fallback once a worker is available. Restore Files with its own back stack. */
export function openWorkerTab(page: WorkspacePage, subject: WorkspaceSubject, chat: Panel) {
  const m = memoryOf(page);
  if (m.workerTab === "files" && m.stacks.files?.length) chooseTab(page, "files", undefined, subject);
  else chooseTab(page, "chat", chat, subject);
}

/** Keep the selected worker until it leaves. Only then use the same task route as a newly opened Chat. */
export function replacementSubject(page: WorkspacePage, todo: Todo): WorkspaceSubject | undefined {
  const m = memoryOf(page);
  const current = m.subject;
  if (!current || current.todo !== todo.id) return;
  const matches = (a: TodoAgent) => a.machine_id === current.mid && a.session_id === current.sid;
  if (taskChatAgents(todo).some(matches)) return;
  // Clear Context selects a new session before its link is published. Do not restore the old one in that gap.
  const chat = m.stacks.chat?.at(-1);
  if (chat?.kind === "task" && chat.agent?.awaitingLink && !todo.agents?.some(matches)) return;
  const next = subjectOf({ kind: "task", todo: todo.id, manager: todo.manager ?? current.manager });
  if (next && (next.mid !== current.mid || next.sid !== current.sid)) return next;
}

/** Makes `subject` the Agent a Persona chat's workspace follows (the picker): its Chat, Files, Terminal and Screen tabs forget
 *  the last Agent's panels, and the tab shown stays, now showing this Agent's (`own`: a tab's own panel for it; a tab it
 *  has none of shows its Chat). */
export function chooseSubject(page: WorkspacePage, subject: WorkspaceSubject, own: (tab: WorkspaceTab) => Panel | undefined) {
  const m = memoryOf(page);
  m.subject = subject;
  for (const tab of SUBJECT_STACKS) delete m.stacks[tab];
  if (m.active && SUBJECT_STACKS.has(m.active)) {
    const tab = own(m.active) ? m.active : "chat";
    const panel = own(tab);
    if (panel) {
      remember(m, tab, [panel]);
      apply([panel]);
    }
  }
  changed();
}

/** Closes the temporary tab: the last fixed tab comes back (`fallback` gives a fixed tab's own panel), else a New tab
 *  (the workspace open with nothing in it) where `blank` allows one (its placement shows), else, and when that was the
 *  New tab, the panel closes. */
export function closeTempTab(page: WorkspacePage, fallback: (tab: Exclude<WorkspaceTab, "temp">) => Panel | undefined, blank: boolean) {
  const m = memoryOf(page);
  const was = m.stacks.temp?.at(-1);
  delete m.stacks.temp;
  if (m.active !== "temp") {
    changed();
    return;
  }
  const back = m.lastFixed;
  const kept = back ? m.stacks[back] : undefined;
  const own = back ? fallback(back) : undefined;
  const stack = kept?.length ? kept : own ? [own] : undefined;
  if (back && stack) {
    remember(m, back, stack);
    apply(stack);
  } else if (blank && was && was.kind !== "new-tab") {
    showNewTab(m, page);
  } else {
    m.active = undefined;
    closePanel();
  }
  changed();
}

function showNewTab(m: Memory, page: WorkspacePage) {
  const stack: Panel[] = [{ kind: "new-tab", mid: page.mid, sid: page.sid }];
  remember(m, "temp", stack);
  apply(stack);
}

/** + beside the tabs: a New tab in the temporary tab's place (the next panel from outside replaces it, as any). */
export function openNewTab(page: WorkspacePage) {
  const m = memoryOf(page);
  if (getPanel() && m.active) m.stacks[m.active] = drain();
  showNewTab(m, page);
  changed();
}

/** A page chosen on the New tab: `tab`'s own page (`panel`, its fallback) shows that tab as it was, the New tab going;
 *  a page of no tab of its own ("temp") takes the New tab's place. */
export function pickPage(page: WorkspacePage, tab: WorkspaceTab, panel: Panel, subject?: WorkspaceSubject) {
  const m = memoryOf(page);
  if (m.stacks.temp?.at(-1)?.kind === "new-tab") {
    delete m.stacks.temp;
    if (m.active === "temp") m.active = undefined;
  }
  if (tab !== "temp") return chooseTab(page, tab, panel, subject);
  remember(m, "temp", [panel]);
  apply([panel]);
  changed();
}

/** Forgets every conversation's tabs (tests). */
export function resetWorkspace() {
  memory.clear();
  seen = { current: getPanel(), back: canGoBack() };
  changed();
}
