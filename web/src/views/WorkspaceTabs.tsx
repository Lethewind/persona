// The right-hand workspace's tab row (#30419; Settings › Labs "Right-hand workspace"): the side panel's top is a row of
// ui/Tabs with ⤢ and × at its end, a segmented control where the panel covers the page. Beside an Agent chat: Overview,
// Files, Terminal, Screen, each while the Agent has it. Beside a Persona chat (D12): Tasks, then Chat, Files, Terminal and
// Screen of the Agent the workspace follows, whose name and computer are a picker in the slim bar of each of those
// panels (lib/workspace.ts chooseSubject). Both have one temporary tab with × for what was opened from a message, and +
// after the tabs for a New tab, which lists what the conversation can open (#35847).
// lib/workspace.ts files each panel under its tab and keeps every tab's back stack; ⌥⌘1–9 (Ctrl+Alt elsewhere) choose
// the row's tabs while it is shown.
import { lazy, Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { standaloneOn } from "../core/module-host";
import { t } from "../i18n";
import type { AgentPhase } from "../lib/agent-view-wire";
import { stateOf } from "../lib/format";
import { taskChatAgents } from "../lib/handoff";
import { executionMachineId } from "../lib/mesh";
import { outboxKey } from "../lib/outbox";
import { getPanel, type Panel } from "../lib/panel";
import { PREVIEW_FEATURE } from "../lib/preview-link";
import { useRoute } from "../lib/router";
import { SCREEN_PAGE, showsScreen } from "../lib/screen-offer";
import { canShowTerminal, terminalWaits } from "../lib/session-view";
import { chordOfEvent } from "../lib/shortcuts";
import { getSession, getState, hubHas, useStore, type State } from "../lib/store";
import type { Todo } from "../lib/todos";
import { REVIEW_FEATURE, type Session } from "../lib/types";
import { chatTasks, chooseSubject, chooseTab, closeTempTab, homeTab, openNewTab, openWorkerTab, pageOfRoute, pickPage, replacementSubject, subscribeWorkspace, useWorkspaceLab, watchWorkspace, workspaceOf, workspaceVersion, type WorkspacePage, type WorkspaceSubject, type WorkspaceTab } from "../lib/workspace";
import type { IconName } from "../ui/icons";
import type { TabItem } from "../ui/Tabs";

// What is drawn (ui/Tabs, the Agent picker's menu and marks) loads apart from the side panel: see views/WorkspaceRow.tsx
const loadRow = () => import("./WorkspaceRow");
const WorkspaceTabRow = lazy(() => loadRow().then((m) => ({ default: m.WorkspaceTabRow })));
const SubjectPicker = lazy(() => loadRow().then((m) => ({ default: m.SubjectPicker })));
const NewTabPage = lazy(() => loadRow().then((m) => ({ default: m.NewTabPage })));

type Fixed = Exclude<WorkspaceTab, "temp">;

// Shortcuts follow the order of the visible tabs.
const AGENT_TABS: readonly Fixed[] = ["overview", "files", "terminal", "screen"];
// Persona replaces the Agent overview with Tasks and Chat, then offers the same worker tools.
const PERSONA_TABS = AGENT_TABS.flatMap((id): Fixed[] => id === "overview" ? ["tasks", "chat"] : [id]);

/** What a panel is called (the side panel's label, the temporary tab's fallback words). */
export function panelLabel(p: Panel) {
  if (p.kind === "conversation-tasks") return t("sidepanel.conversation_tasks");
  if (p.kind === "subagent") return t("sidepanel.subagent");
  if (p.kind === "usage") return t("sidepanel.usage");
  if (p.kind === "inbox-chat") return t("sidepanel.inbox_chat");
  if (p.kind === "extension-conversation") return t("sidepanel.inbox_chat");
  if (p.kind === "extension") return t("extensions-extensionslots.extensions");
  if (p.kind === "card-details") return t("ui-disclosure.details");
  if (p.kind === "message") return t("chat-messagepins.panel_title");
  if (p.kind === "screen") return t("sidepanel.screen");
  if (p.kind === "terminal") return t("session-terminalpanel.title");
  if (p.kind === "overview") return t("chat-chatview.session_overview");
  if (p.kind === "new-tab") return t("sidepanel.new_tab");
  return p.kind === "files" ? t("sidepanel.files") : p.kind === "git" ? "Git" : p.kind === "review" ? t("sidepanel.review") : p.kind === "changes" ? t("sidepanel.changes") : p.kind === "file" ? t("sidepanel.files") : p.kind === "preview" ? t("sidepanel.preview") : p.kind === "team" ? t("sidepanel.team") : p.kind === "sides" ? t("sidepanel.sides") : p.kind === "background" ? t("sidepanel.background") : p.kind === "task" ? t("sidepanel.task") : p.kind === "agent" ? t("sidepanel.agent") : t("sidepanel.link");
}

/** The temporary tab's words: a file's name, a link's title or host, else what the panel is. */
function tempLabel(p: Panel): string {
  if (p.kind === "file") return p.path.split("/").filter(Boolean).pop() || panelLabel(p);
  if (p.kind === "link") {
    if (p.title) return p.title;
    try {
      return new URL(p.url).host || panelLabel(p);
    } catch {
      return panelLabel(p);
    }
  }
  return panelLabel(p);
}

const TEMP_ICON: Partial<Record<Panel["kind"], IconName>> = {
  overview: "list",
  file: "file", link: "link", review: "git", changes: "git", git: "git", files: "folder", preview: "web", background: "history",
  subagent: "robot", task: "todo", agent: "robot", team: "users", sides: "sideSessions", message: "pin",
  "new-tab": "layout-grid", "conversation-tasks": "todo", "inbox-chat": "inbox", "extension-conversation": "chat", extension: "extension", usage: "gauge", terminal: "terminal", screen: "monitor", "card-details": "info",
};

/** The workspace for the panel shown: its tab row, given the controls for its end (⤢, ×); the Terminal and Screen tabs'
 *  own panels, which the panel keeps mounted while another tab is shown; and, beside a Persona chat, the picker of the
 *  Agent it follows for the panels that are that Agent's. Undefined while the trial is off or the page has no tab. */
export interface WorkspaceView {
  row: (end: ReactNode) => ReactNode;
  /** The New tab's page (#35847): what the conversation can open, to choose one. */
  newTab: ReactNode;
  terminal?: Extract<Panel, { kind: "terminal" }>;
  screen?: Extract<Panel, { kind: "screen" }>;
  pickerFor?: (p: Panel) => ReactNode | undefined;
}

/** One of a Persona chat's Agents: an Agent working on one of its to-dos. */
export interface ChatAgent {
  key: string;
  todo: Todo;
  mid: string;
  sid: string;
  label: string;
  state?: AgentPhase;
}

const RANK: Partial<Record<AgentPhase, number>> = { needs_you: 0, working: 1 };

/** A Persona chat's Agents, the most pressing first: waiting for you, then working, then the rest, newest first. */
function chatAgents(todos: readonly Todo[], sessions: State["sessions"]): ChatAgent[] {
  const list = todos.flatMap((todo) => {
    const agents = taskChatAgents(todo);
    return agents.map((a): ChatAgent => {
      const session = (sessions[a.machine_id] ?? []).find((x) => x.session_id === a.session_id);
      const own = session?.title || a.title || a.agent || "";
      return {
        key: `${a.machine_id}/${a.session_id}`, todo, mid: a.machine_id, sid: a.session_id,
        label: agents.length > 1 && own ? `${todo.title} · ${own}` : todo.title, state: session ? stateOf(session) : undefined,
      };
    });
  });
  return list.sort((a, b) => (RANK[a.state!] ?? 2) - (RANK[b.state!] ?? 2) || Date.parse(b.todo.updated_at) - Date.parse(a.todo.updated_at));
}

/** A page the New tab offers: the tab it shows in ("temp": the New tab's own place) and its panel there. */
interface NewTabChoice {
  id: string;
  tab: WorkspaceTab;
  panel: Panel;
  label: string;
  icon: IconName;
  /** A Persona chat's page of its followed Agent: that Agent's name, written once over its pages. */
  agent?: string;
}

const sameAgent = (a: { mid?: string; sid?: string }, b?: { mid?: string; sid?: string }) => Boolean(b && a.mid && a.mid === b.mid && a.sid === b.sid);

/** Whether a computer offers its live screen here (as the chat header asks before its screen button). */
function offersScreen(s: Pick<State, "machines" | "features" | "loaded">, mid: string): boolean {
  const m = mid ? s.machines.find((x) => x.id === mid) : undefined;
  return Boolean(m && showsScreen(m) && standaloneOn(SCREEN_PAGE, s));
}

/** A Persona chat's subject's own panels: its chat (its task's, else its own), its files, its terminal, its computer's screen. */
function subjectPanels(subject: WorkspaceSubject | undefined, session: Session | undefined, screen: boolean): Partial<Record<Fixed, Panel>> {
  if (!subject) return {};
  const agent = subject.mid && subject.sid ? { mid: subject.mid, sid: subject.sid } : undefined;
  const out: Partial<Record<Fixed, Panel>> = {};
  if (subject.todo) out.chat = { kind: "task", todo: subject.todo, ...(subject.manager ? { manager: subject.manager } : {}), ...(agent ? { agent } : {}) };
  else if (agent) out.chat = { kind: "agent", ...agent };
  if (agent && session?.cwd) out.files = { kind: "files", ...agent, cwd: session.cwd };
  if (agent && session && canShowTerminal(session)) out.terminal = { kind: "terminal", ...agent };
  if (session && screen) out.screen = { kind: "screen", mid: executionMachineId(session) };
  return out;
}

function followWorker(page: WorkspacePage, next: WorkspaceSubject) {
  const session = next.mid && next.sid ? getSession(next.mid, next.sid) : undefined;
  const panels = subjectPanels(next, session, Boolean(session && offersScreen(getState(), executionMachineId(session))));
  chooseSubject(page, next, (tab) => panels[tab as Fixed]);
}

function NeedsDot({ label, testId }: { label: string; testId?: string }) {
  return (
    <span data-needs-dot={testId} className="flex shrink-0">
      <span aria-hidden className="size-1.5 rounded-full bg-status-needs" />
      <span className="sr-only">{label}</span>
    </span>
  );
}

/** `narrow`: the panel covers the page (below lg), where the row is a segmented control (views/WorkspaceRow.tsx). */
export function useWorkspaceRow(panel: Panel | null, narrow: boolean, sidebarExpanded: boolean): WorkspaceView | undefined {
  const on = useWorkspaceLab();
  const route = useRoute();
  const page = on ? pageOfRoute(route) : null;
  const persona = Boolean(page?.persona);
  useEffect(() => {
    if (!on) return;
    watchWorkspace();
    void loadRow();
  }, [on]);
  useSyncExternalStore(subscribeWorkspace, workspaceVersion, workspaceVersion);
  const ws = page ? workspaceOf(page) : undefined;

  // a Persona chat: its Agents, and the one its workspace follows (the most pressing until one is chosen)
  const assistant = useStore((s) => (persona ? s.assistant : null));
  const chatSid = persona ? page!.sid || assistant?.main || "" : "";
  const routedManager = route.name === "persona" ? route.manager : undefined;
  // the roster's default manager, whose a to-do naming none is: read from lib/manager-choice on use and kept current.
  // Not a static import: that module is one of main.tsx's own, and naming it would make the side panel's chunk list
  // main.tsx's chunks among the files it needs, a list the first screen carries (#30419)
  const [fallbackManager, setFallbackManager] = useState("");
  useEffect(() => {
    if (!persona) return;
    let live = true;
    let off: (() => void) | undefined;
    void import("../lib/manager-choice").then((m) => {
      if (!live) return;
      const read = () => setFallbackManager(m.defaultManager());
      read();
      off = m.onDefaultManager(read);
    });
    return () => {
      live = false;
      off?.();
    };
  }, [persona]);
  const chatManager = routedManager || assistant?.manager || fallbackManager;
  const todos = useStore((s) => s.todos);
  const sessions = useStore((s) => s.sessions);
  const agents = useMemo(() => (persona && chatSid ? chatAgents(chatTasks(todos, chatSid, chatManager, fallbackManager), sessions) : []), [persona, chatSid, chatManager, fallbackManager, todos, sessions]);
  const first = agents[0];
  const subject: WorkspaceSubject | undefined = persona
    ? ws?.subject ?? (first && { todo: first.todo.id, manager: first.todo.manager, mid: first.mid, sid: first.sid })
    : page ?? undefined;

  // A task can gain or replace a worker without opening a panel. Retarget the stacks before painting the picker.
  useLayoutEffect(() => {
    if (!page?.persona || !panel || panel !== getPanel() || !ws?.subject?.todo) return;
    const { todo, manager } = ws.subject;
    const task = todos.find((t) => t.id === todo && (!manager || (t.manager ?? fallbackManager) === manager));
    if (!task) return;
    const next = replacementSubject(page, task);
    if (next) followWorker(page, next);
  }, [page, panel, ws?.subject, todos, fallbackManager]);

  // the Agent the tabs are about: an Agent chat's own, a Persona chat's subject
  const session = useStore((s) => (subject?.mid && subject.sid ? (s.sessions[subject.mid] ?? []).find((x) => x.session_id === subject.sid) : undefined));
  const screenMid = session ? executionMachineId(session) : "";
  const screenOffered = useStore((s) => offersScreen(s, screenMid));
  // what an Agent chat's header and ⋯ offer for its folder besides Files, for the New tab (#35847)
  const reviews = useStore((s) => hubHas(s.features, REVIEW_FEATURE));
  const previews = useStore((s) => hubHas(s.features, PREVIEW_FEATURE));
  // the terminal waits on a dialog (#7343): the dot the chat header's terminal button has, on the tab
  const waits = useStore((s) => Boolean(session && terminalWaits(
    session,
    s.interactions.filter((ix) => ix.machine_id === session.machine_id && ix.session_id === session.session_id),
    s.outbox[outboxKey(session.machine_id, session.session_id)] ?? [],
  )));
  const shown = Boolean(page && panel && (persona ? chatSid : session && !session.assistant));
  let own: Partial<Record<Fixed, Panel>> = {};
  if (shown && persona) {
    own = { tasks: { kind: "conversation-tasks", mid: assistant?.machine_id ?? "", sid: chatSid, manager: chatManager }, ...subjectPanels(subject, session, screenOffered) };
  } else if (shown && session) {
    own.overview = { kind: "overview", mid: session.machine_id, sid: session.session_id };
    if (session.cwd) own.files = { kind: "files", mid: session.machine_id, sid: session.session_id, cwd: session.cwd };
    if (canShowTerminal(session)) own.terminal = { kind: "terminal", mid: session.machine_id, sid: session.session_id };
    if (screenOffered) own.screen = { kind: "screen", mid: screenMid };
  }
  // Main Chat and Directions already list tasks in the full sidebar. Keep an explicitly opened list selected.
  const sidebarTasks = sidebarExpanded && persona && (chatSid === assistant?.main || assistant?.leaders?.includes(chatSid));
  const chat = own.chat;
  useLayoutEffect(() => {
    if (!sidebarTasks || !page || !first || panel?.kind !== "conversation-tasks" ||
        !panel.workspaceDefault || panel.sid !== chatSid || panel !== getPanel()) return;
    // The last worker may have left while the workspace was closed. Never resume its Files for a new worker.
    if (!agents.some((a) => sameAgent(a, subject))) {
      followWorker(page, { todo: first.todo.id, manager: first.todo.manager, mid: first.mid, sid: first.sid });
      return;
    }
    if (chat && subject) openWorkerTab(page, subject, chat);
  }, [sidebarTasks, page, first, agents, chat, subject, panel, chatSid]);

  const ids = (persona ? PERSONA_TABS : AGENT_TABS).filter((id) => {
    if (id === "tasks" && sidebarTasks && subject?.sid && panel?.kind !== "conversation-tasks" && ws?.active !== "tasks") return false;
    if (ws?.active === id || ws?.held.includes(id)) return true;
    return own[id] && (!persona || id !== "terminal" || waits);
  });
  const words: Record<Fixed, [string, IconName]> = {
    tasks: [t("sidepanel.tab_tasks"), "todo"],
    chat: [t("chat-chatview.chat"), "chat"],
    overview: [t("sidepanel.tab_overview"), "list"],
    files: [t("sidepanel.files"), "folder"],
    terminal: [t("session-terminalpanel.title"), "terminal"],
    screen: [t("chat-chatview.screen"), "monitor"],
  };
  // what waits for you, on the tab where it is: another of the chat's Agents (Tasks), the one followed (Chat), its terminal
  const otherNeeds = persona && agents.some((a) => a.state === "needs_you" && !sameAgent(a, subject));
  const subjectNeeds = persona && session ? stateOf(session) === "needs_you" : false;
  const dots: Partial<Record<Fixed, ReactNode>> = {
    tasks: otherNeeds && ws?.active !== "tasks" && <NeedsDot label={t("sidepanel.agent_needs_you")} testId="tasks" />,
    chat: subjectNeeds && ws?.active !== "chat" && <NeedsDot label={t("sidepanel.agent_needs_you")} testId="chat" />,
    terminal: waits && ws?.active !== "terminal" && <NeedsDot label={t("chat-chatview.terminal_waits_you")} testId="terminal" />,
  };
  const items: TabItem<WorkspaceTab>[] = ids.map((id) => ({
    id, label: words[id][0], icon: words[id][1], closable: false, testId: `workspace-tab-${id}`, trailing: dots[id] || undefined,
  }));
  if (ws?.temp) items.push({ id: "temp", label: tempLabel(ws.temp), icon: TEMP_ICON[ws.temp.kind] ?? "file", testId: "workspace-tab-temp" });
  const value: WorkspaceTab = ws?.active ?? (page && panel ? homeTab(page, panel) : "temp");
  const followed = subject && (agents.find((a) => sameAgent(a, subject)) ?? agents.find((a) => a.todo.id === subject.todo));
  // the New tab's pages (#35847): what the conversation can open now, each tab's own page in the row's order (one there
  // while it is hidden too, as a Persona chat's terminal is until it waits), then an Agent chat's review and preview. A
  // Persona chat's pages but Tasks are the followed Agent's, named once over them
  const pages: NewTabChoice[] = (persona ? PERSONA_TABS : AGENT_TABS).flatMap((id) => {
    const p = own[id];
    const agent = persona && id !== "tasks" ? followed?.label : undefined;
    return p ? [{ id, tab: id, panel: p, label: words[id][0], icon: words[id][1], ...(agent ? { agent } : {}) }] : [];
  });
  if (!persona && session?.cwd) {
    const at = { mid: session.machine_id, sid: session.session_id, cwd: session.cwd };
    if (reviews) pages.push({ id: "review", tab: "temp", panel: { kind: "review", ...at }, label: t("chat-chatview.review_changes"), icon: "pullRequest" });
    if (previews) pages.push({ id: "preview", tab: "temp", panel: { kind: "preview", ...at }, label: t("chat-chatview.preview"), icon: "web" });
  }
  const choose = (id: WorkspaceTab) => {
    if (page) chooseTab(page, id, id === "temp" ? undefined : own[id], subject);
  };
  const live = shown && ids.length > 0;

  // ⌥⌘1–9: the row's tabs by place, while it is shown
  const keys = useRef({ items, choose });
  keys.current = { items, choose };
  useEffect(() => {
    if (!live) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.repeat) return;
      const chord = chordOfEvent(e);
      const n = chord?.match(/^Mod\+Alt\+([1-9])$/)?.[1];
      const item = n ? keys.current.items[Number(n) - 1] : undefined;
      if (!item) return;
      e.preventDefault();
      keys.current.choose(item.id);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [live]);

  if (!live || !page) return undefined;
  const row = (end: ReactNode) => (
    <Suspense fallback={null}>
      <WorkspaceTabRow items={items} value={value} onChange={choose} onClose={(blank) => closeTempTab(page, (id) => own[id], blank)} onAdd={() => openNewTab(page)} end={end} narrow={narrow} />
    </Suspense>
  );
  const open = (id: string) => {
    const p = pages.find((x) => x.id === id);
    if (p) pickPage(page, p.tab, p.panel, subject);
  };
  // a Persona chat that has handed no task to an Agent yet has only its Tasks: say where the rest comes from
  const newTab = (
    <Suspense fallback={null}>
      <NewTabPage pages={pages} onPick={open} onGone={() => closeTempTab(page, (id) => own[id], false)} note={persona && !own.chat ? t("sidepanel.new_tab_no_agent") : undefined} />
    </Suspense>
  );
  const pick = (a: ChatAgent) => {
    followWorker(page, { todo: a.todo.id, manager: a.todo.manager, mid: a.mid, sid: a.sid });
  };
  const belongs = (p: Panel) => Boolean(subject && (
    (p.kind === "task" && p.todo === subject.todo) ||
    ((p.kind === "agent" || p.kind === "terminal" || p.kind === "files" || p.kind === "git") && sameAgent(p, subject)) ||
    (p.kind === "screen" && p.mid === screenMid)
  ));
  const pickerFor = persona && subject && agents.length
    ? (p: Panel) => (belongs(p) ? <Suspense fallback={null}><SubjectPicker agents={agents} shown={followed} onPick={pick} /></Suspense> : undefined)
    : undefined;
  return { row, newTab, terminal: ws?.terminal, screen: ws?.screen, pickerFor };
}
