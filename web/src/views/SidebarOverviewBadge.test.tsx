// @vitest-environment jsdom
// Overview and Inbox badges say what they count in their tooltip and to a screen reader in every shipped language.
import { act, useMemo } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import type { Route } from "../lib/router";
import type { InboxItem } from "../lib/inbox";
import type { Interaction, Session } from "../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const at = "2026-01-01T00:00:00Z";
const agent: Session = { machine_id: "mac", session_id: "waiting", title: "Waiting agent", cwd: "/work", status: "idle", state: "needs_you", updated_at: at };
const inboxItem: InboxItem = { id: "unread", source: "mail", account: "example", account_name: "Example mail", kind: "mail", title: "Unread example", preview: "Synthetic", tier: "action", read: false, count: 1, updated_at: at };
let host: HTMLDivElement;
let root: Root;
let sidebar: typeof import("./shell/navigation/Sidebar");
let gate: typeof import("../lib/first-screen-gate");
let inboxStore: typeof import("../lib/inbox");
let store: typeof import("../lib/store");
let managerChoice: typeof import("../lib/manager-choice");
let managers: typeof import("../lib/managers");
let i18n: typeof import("../i18n");
let inboxPaths: string[];
let inboxItems: InboxItem[];
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const link = (path: string) => host.querySelector<HTMLAnchorElement>(`a[href="${path}"]`)!;
const attentionRead = "/api/v1/inbox?sources=all&folded=omit&since=0";
const renderSidebar = (route: Route) => root.render(<sidebar.Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />);
async function openColdApp(path: string) {
  history.replaceState(null, "", path);
  store.getState().loaded = false; // the assistant and its first messages are still on the way
  await renderApp();
}

async function renderApp() {
  const { setToken } = await import("../lib/api");
  setToken("jd_example_first");
  vi.spyOn(store, "connect").mockImplementation(() => {});
  const { App } = await import("../App");
  await act(async () => root.render(<App />));
}

function DrawerPages() {
  const { pages } = sidebar.useNavPages();
  return <sidebar.NavGrid pages={pages} activeKey="home" go={() => () => {}} />;
}

// Cold-transform the i18n/store/Sidebar/App/lazy-Inbox graph outside the 5s per-test and 10s per-hook budgets; the original cold cost sat in beforeEach (docs/lessons/testing.md). Each test still resets modules and re-imports.
beforeAll(async () => {
  await Promise.all([
    import("../i18n/test-setup"),
    import("../i18n"),
    import("../lib/first-screen-gate"),
    import("../lib/store"),
    import("../lib/inbox"),
    import("../lib/managers"),
    import("../lib/manager-choice"),
    import("./shell/navigation/Sidebar"),
    import("../lib/api"),
    import("../App"),
    import("./inbox/Inbox"),
  ]);
}, 60_000);

beforeEach(async () => {
  vi.resetModules();
  await import("../i18n/test-setup");
  i18n = await import("../i18n");
  gate = await import("../lib/first-screen-gate");
  store = await import("../lib/store");
  inboxStore = await import("../lib/inbox");
  managers = await import("../lib/managers");
  managerChoice = await import("../lib/manager-choice");
  sidebar = await import("./shell/navigation/Sidebar");
  localStorage.clear();
  inboxPaths = [];
  inboxItems = [inboxItem];
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    const inbox = url.pathname.endsWith("/inbox");
    if (inbox) inboxPaths.push(url.pathname + url.search);
    const body = inbox ? { items: inboxItems, cursor: "first" } : {};
    return Promise.resolve(new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } }));
  }));
  Object.assign(store.getState(), { sessions: { mac: [agent] }, sessionSummaries: [], interactions: [], features: [], loaded: true });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  inboxStore.resetInboxForTests();
  store.reset();
  managers.resetRoster();
  managerChoice.resetManagerChoice();
  gate.openFirstScreenGate();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  localStorage.clear();
  history.replaceState(null, "", "/");
});

describe("sidebar count explanations", () => {
  it.each([
    { lang: "en", page: "Overview", said: "1 item needs your attention" },
    { lang: "zh-Hans", page: "总览", said: "有 1 件事等你处理" },
    { lang: "ja", page: "概要", said: "対応が必要な項目 1 件" },
  ] as const)("explains Overview and Inbox in $lang", async ({ lang, page, said }) => {
    const { initI18n, t } = i18n;
    await initI18n(lang);
    expect(t("sidebar.home_badge_title", { count: 1 })).toBe(said);
    act(() => renderSidebar({ name: "home" }));
    await act(async () => { await vi.dynamicImportSettled(); });

    // the page list's row: the count at its end in the attention tone (the digit hidden from a screen reader), its words
    // in the tooltip and, unseen, after the page's name, so the row is spoken as the name and what the count means
    const badge = (a: HTMLAnchorElement) => [...a.querySelectorAll("span[aria-hidden]")].find((el) => el.textContent === "1" && el.childElementCount === 0)?.parentElement;
    const home = link("/overview");
    expect(home.title).toBe(said);
    expect(home.querySelector(".sr-only")?.textContent).toBe(said);
    expect(home.textContent).toBe(`${page}1${said}`);
    expect(badge(home)?.className).toContain("text-status-needs-ink");

    const inboxSaid = t("sidebar.inbox_badge_title", { count: 1 });
    const verificationEntry = { en: "task acceptance is in the main conversation’s Pending acceptance (To verify) filter", "zh-Hans": "任务验收请到主对话的「待验收」中查看", ja: "タスクの確認はメイン会話の「確認待ち」へ" };
    expect(inboxSaid).toContain(verificationEntry[lang]);
    expect(inboxSaid).not.toContain(page);
    const inbox = link("/inbox");
    expect(inbox.title).toBe(inboxSaid);
    expect(inbox.querySelector(".sr-only")?.textContent).toBe(inboxSaid);
    expect(inbox.textContent).toBe(`${t("sidebar.nav_inbox")}1${inboxSaid}`);
    expect(badge(inbox)?.className).toContain("text-status-needs-ink");

    act(() => root.render(<sidebar.SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(link("/overview").getAttribute("aria-label")).toBe(`${page} ${said}`);
    expect(link("/inbox").getAttribute("aria-label")).toBe(`${t("sidebar.nav_inbox")} ${inboxSaid}`);

    act(() => root.render(<DrawerPages />));
    await flush();
    expect(link("/overview").getAttribute("aria-label")).toBe(`${page} ${said}`);
  });
});

describe("the Inbox baseline and badge on first paint", () => {
  it.each(["/", "/persona"])("waits on %s and reads once after the first messages", async (path) => {
    await openColdApp(path);
    expect(inboxPaths).toEqual([]);
    expect(link("/inbox").textContent).toBe(i18n.t("sidebar.nav_inbox"));

    await act(async () => gate.openFirstScreenGate());
    expect(inboxPaths).toEqual([attentionRead]);
    expect(link("/inbox").title).toBe(i18n.t("sidebar.inbox_badge_title", { count: 1 }));
  });

  it("publishes the direct Inbox route before the lazy page or sidebar can request attention", async () => {
    await openColdApp("/inbox");
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(inboxPaths).toEqual(["/api/v1/inbox?sources=all&since=0&first=50"]);
  });

  it("uses the current manager's unread count including zero without loading an Inbox list", async () => {
    const a = { id: "home", name: "Home", online: true, inbox_needs_you: 9, inbox_unread_needs_you: 0 };
    const b = { id: "work", name: "Work", online: true, inbox_needs_you: 9, inbox_unread_needs_you: 3 };
    managers.watchRoster();
    await managers.initialRosterRead();
    managers.setRoster({ default: a.id, managers: [a, b] });
    act(() => renderSidebar({ name: "home" }));
    await flush();
    expect(inboxPaths).toEqual([]);
    expect(link("/inbox").textContent).toBe(i18n.t("sidebar.nav_inbox"));
    act(() => managerChoice.chooseManager(b.id));
    expect(link("/inbox").title).toBe(i18n.t("sidebar.inbox_badge_title", { count: 3 }));
    act(() => managers.setRoster({ default: a.id, managers: [a, { ...b, inbox_unread_needs_you: 2 }] }));
    expect(link("/inbox").title).toBe(i18n.t("sidebar.inbox_badge_title", { count: 2 }));
    expect(inboxPaths).toEqual([]);
  });

  it("joins a pending roster for handoffs and wakes the list on a positive or legacy answer", async () => {
    const m = { id: "home", name: "Home", online: true, inbox_has_open_handoffs: false };
    let finish!: () => void;
    const held = new Promise<void>((resolve) => { finish = resolve; });
    const serve = fetch;
    vi.stubGlobal("fetch", (url: RequestInfo | URL, init?: RequestInit) => String(url).endsWith("/managers")
      ? held.then(() => Response.json({ default: m.id, managers: [m] }))
      : serve(url, init));
    function WrapUps() {
      inboxStore.useInboxRoster(m.id, "handoffs");
      return null;
    }
    await act(async () => root.render(<WrapUps />));
    expect(inboxPaths).toEqual([]);
    await act(async () => { finish(); await managers.initialRosterRead(); });
    expect(inboxPaths).toEqual([]);
    await act(async () => managers.setRoster({ default: m.id, managers: [{ ...m, inbox_has_open_handoffs: true }] }));
    expect(inboxPaths).toEqual([attentionRead]);
    act(() => root.render(null));
    inboxStore.resetInboxForTests();
    managers.setRoster({ default: m.id, managers: [{ ...m, inbox_has_open_handoffs: undefined }] });
    await act(async () => root.render(<WrapUps />));
    expect(inboxPaths).toEqual([attentionRead, attentionRead]);
  });

  it("requests the full list when navigating to the lazy Inbox page before the gate opens", async () => {
    await openColdApp("/");
    expect(inboxPaths).toEqual([]);
    act(() => link("/inbox").click());
    expect(location.pathname).toBe("/inbox");
    const fullRead = "/api/v1/inbox?sources=all&since=0&first=50";
    expect(inboxPaths).toEqual([fullRead]);
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(inboxPaths).toEqual([fullRead]);
  });

  it("folds pushes, refresh hints, and a non-resumed hello into the baseline", async () => {
    const subscribed = vi.spyOn(store, "onHubEvent");
    const route = { name: "persona" } as const;
    gate.openFirstScreenGateForRoute(route);
    await act(async () => renderSidebar(route));
    const emit = (type: string) => {
      const listeners = subscribed.mock.calls.filter(([event]) => event === type);
      expect(listeners.length).toBeGreaterThan(0);
      listeners.forEach(([, listen]) => listen({}));
    };
    await act(async () => { emit("inbox"); emit("hello"); void inboxStore.reloadInbox(); });
    expect(inboxPaths).toEqual([]);
    await act(async () => gate.openFirstScreenGate());
    expect(inboxPaths).toEqual([attentionRead]);
    expect(link("/inbox").title).toBe(i18n.t("sidebar.inbox_badge_title", { count: 1 }));
    await act(async () => emit("inbox"));
    await act(async () => emit("hello"));
    expect(inboxPaths.slice(1)).toEqual(Array(2).fill("/api/v1/inbox?sources=all&folded=omit&since=first"));
  });

  it("reads at mount on another route", async () => {
    const route = { name: "home" } as const;
    gate.openFirstScreenGateForRoute(route);
    act(() => renderSidebar(route));
    await flush();
    expect(inboxPaths).toEqual([attentionRead]);
  });

  it("scopes the badge from an already loaded list while the first read waits", async () => {
    const home = { id: "home", name: "Home", online: true };
    const work = { id: "work", name: "Work", online: true };
    managers.setRoster({ default: home.id, managers: [home] });
    inboxItems.push({ ...inboxItem, id: "legacy", manager: "legacy-home" }, { ...inboxItem, id: "work", manager: work.id });
    await inboxStore.reloadInbox();
    inboxPaths = [];
    const route = { name: "persona" } as const;
    gate.openFirstScreenGateForRoute(route);
    await act(async () => renderSidebar(route));
    const badgeTitle = (count: number) => i18n.t("sidebar.inbox_badge_title", { count });
    expect(link("/inbox").title).toBe(badgeTitle(3));

    act(() => managers.setRoster({ default: home.id, managers: [home, work] }));
    expect(link("/inbox").title).toBe(badgeTitle(2));
    act(() => managerChoice.chooseManager(work.id));
    expect(link("/inbox").title).toBe(badgeTitle(1));
    expect(inboxPaths).toEqual([]);
  });
});

describe("Overview action list and navigation badge", () => {
  const request = (id: string) => host.querySelector<HTMLAnchorElement>(`[data-overview-request="${id}"]`)!;
  const expectActions = (count: number) => {
    expect(host.querySelectorAll("[data-overview-request], [data-decision-freshness=current]")).toHaveLength(count);
    if (count) {
      expect(host.querySelector("h1")?.textContent).toContain(i18n.t("overview-morning.needs", { count }));
      expect(link("/overview").getAttribute("aria-label")).toContain(i18n.t("sidebar.home_badge_title", { count }));
    } else {
      expect(host.querySelector("[data-overview-needs-you]")).toBeNull();
      expect(link("/overview").getAttribute("aria-label")).toBe(i18n.t("sidebar.nav_home"));
    }
  };
  async function draw() {
    await i18n.initI18n("en");
    const { Home } = await import("./Home");
    await act(async () => root.render(<><DrawerPages /><Home onToggleSidebar={() => {}} /></>));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
  }

  it("opens each card in the same chat, targets a known message, and drops closed rows immediately", async () => {
    const cache = await import("../lib/feed-cache");
    vi.spyOn(cache, "readMemoryPage").mockImplementation((_, machineID, sessionID) => ({
      machineID, sessionID, hasMore: false, items: [
        { id: "source", role: "assistant", kind: "text", seq: 1, text: "Choose a time" },
        { id: "ask", role: "assistant", kind: "tool_use", seq: 2, tool_use_id: "time" },
      ],
    }));
    const question = { id: "time", machine_id: "mac", session_id: "waiting", kind: "question" as const,
      tool_use_id: "time", questions: [{ question: "Morning or afternoon?" }] };
    const permission = { id: "print", machine_id: "mac", session_id: "waiting", kind: "permission" as const,
      tool_input: { command: "synthetic-command --file /sample/private" } };
    const state = store.getState();
    Object.assign(state, {
      interactions: [question, permission, question, { ...permission, id: "mirror", mirror_of: "print" }],
      todos: [
        { id: "linked", title: "Linked task", created_at: at, due_at: new Date().toISOString(), agents: [{ machine_id: "mac", session_id: "waiting" }] },
        { id: "other", title: "Send a postcard", created_at: at, due_at: new Date().toISOString() },
      ],
    });
    await draw();
    expectActions(2);
    expect(host.querySelector("h1")?.textContent).toContain("1 to follow up");
    expect(request("time").textContent).toContain("Answer question");
    expect(request("time").textContent).toContain("Morning or afternoon?");
    expect(request("print").textContent).toContain("Review permission");
    expect(host.textContent).not.toContain("synthetic-command");
    for (const id of ["time", "print"]) {
      act(() => request(id).click());
      expect(location.pathname).toBe("/s/mac/waiting");
      expect(new URL(location.href).searchParams.get("at")).toBe(id === "time" ? "source" : null);
      expect(history.state.card).toBe(id);
    }
    state.interactions = [question];
    await draw();
    expectActions(1);
    expect(request("print")).toBeNull();
    state.interactions = [];
    state.answered = { time: { ix: question, resolution: {}, at: Date.now() } };
    await draw();
    expectActions(0);
  });

  it("opens a visible child's card on its own when the parent is hidden and folds it again when visible", async () => {
    const parent = { ...agent, title: "Hidden parent title", hidden_by_directory: true };
    const child = { ...agent, machine_id: "box", session_id: "child", title: "Museum visit",
      folded_under: parent.session_id, folded_under_machine_id: parent.machine_id };
    const question = { id: "visit", kind: "question", machine_id: child.machine_id, session_id: child.session_id,
      folded_under: child.folded_under, folded_under_machine_id: child.folded_under_machine_id,
      questions: [{ question: "Morning or afternoon?" }] };
    const earlier = { ...question, id: "earlier", questions: [{ question: "Which day?" }] };
    const state = store.getState();
    Object.assign(state, { sessions: { mac: [parent], box: [child] }, interactions: [earlier, question] });
    await draw();
    expectActions(2);
    expect(request("visit").textContent).toContain("Museum visit");
    expect(host.textContent).not.toContain(parent.title);
    act(() => request("visit").click());
    expect(location.pathname + location.search).toBe("/s/box/child?view=chat&standalone=1");
    expect(history.state.card).toBe("visit");

    await renderApp();
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(location.pathname).toBe("/s/box/child");
    expect(host.querySelector("[data-card]")?.getAttribute("data-card")).toBe("visit");
    expect(host.textContent).not.toContain(parent.title);

    state.sessions = { mac: [agent], box: [child] };
    await draw();
    expectActions(2);
    expect(request("visit").getAttribute("href")).toBe("/s/mac/waiting?view=chat");
    act(() => request("visit").click());
    expect(history.state.card).toBe("visit");

    state.sessions = { mac: [agent], box: [{ ...child, hidden_by_directory: true }] };
    await draw();
    expectActions(1);
    expect(request("visit")).toBeNull();
    expect(host.textContent).not.toContain("Morning or afternoon?");
    expect(request("terminal").getAttribute("href")).toBe("/s/mac/waiting?view=term");
  });

  it("opens the correct parent, standalone request or terminal without exposing private content or offering blocked actions", async () => {
    const child = { id: "child", machine_id: "worker", session_id: "sub", folded_under: "parent",
      folded_under_machine_id: "desk", kind: "screen", terminal_only: true, session_title: "Print layout", screen: "raw screen" };
    Object.assign(store.getState(), {
      interactions: [child, { id: "script", machine_id: "mac", session_id: "", kind: "plan", plan: "raw plan" },
        { ...child, id: "private", private: true, session_title: "hidden title", context_view: { fallback: "hidden data" } },
        { ...child, id: "path", session_title: "Open /sample/secret", kind: "question", questions: [{ question: "password=sample-secret" }] }],
    });
    await draw();
    expectActions(5);
    expect(request("child").getAttribute("href")).toBe("/s/desk/parent?view=chat");
    expect(request("child").textContent).toContain("View request");
    expect(request("script").getAttribute("href")).toBe("/requests/script");
    expect(request("script").textContent).toContain("View plan");
    expect(request("private").textContent).toContain("Private request");
    expect(request("terminal").getAttribute("href")).toBe("/s/mac/waiting?view=term");
    expect(host.innerHTML).not.toMatch(/raw screen|raw plan|hidden title|hidden data|sample.secret/);
    expect(host.querySelector('[data-overview-needs-you] a[href="/persona"]')).toBeNull();
  });

  it("keeps isolated requests actionable without previewing titles, questions or fallback names", async () => {
    const ask = (id: string) => ({ id, session_id: id, machine_id: "mac", kind: "question" as const,
      session_title: "Violet title", questions: [{ question: "Which violet day?" }] });
    const cards = [
      { ...ask("private"), private: true },
      { ...ask("secret"), secret: true },
      { ...ask("missing"), cwd: "/sample/.persona/health-notes" },
      ask("session"),
      ask("space"),
      { ...ask("conversation"), session_title: "", task_title: "Violet task" },
      { ...ask("folder"), session_title: "" },
      ask("summary"),
    ];
    Object.assign(store.getState(), {
      interactions: cards,
      sessions: { mac: [
        { ...agent, session_id: "session", cwd: "C:\\sample\\.persona-demo\\tracks\\violet" },
        { ...agent, session_id: "space", space: "health" },
        { ...agent, session_id: "conversation", space: "studio", title: "" },
        { ...agent, session_id: "folder", title: "", cwd: "/sample/violet-folder" },
        { ...agent, session_id: "summary" },
      ] },
      sessionSummaries: [{ ...agent, session_id: "summary", space: "health" }],
      assistant: { machine_id: "mac", conversations: [
        { ...agent, session_id: "conversation", space: "health", title: "" },
        { ...agent, session_id: "folder", cwd: "/sample/.persona/health", title: "" },
      ] },
    });
    await draw();
    expectActions(cards.length);
    expect(host.innerHTML).not.toMatch(/violet/i);
    for (const card of cards) expect(request(card.id).textContent).toContain("Private request");
    act(() => request("missing").click());
    expect(location.pathname).toBe("/s/mac/missing");
    expect(history.state.card).toBe("missing");
  });

  it("keeps an ordinary card visible when another machine or manager has the same session id", async () => {
    const question = { id: "visit", machine_id: "mac", session_id: "waiting", kind: "question",
      questions: [{ question: "Which museum?" }] };
    Object.assign(store.getState(), {
      interactions: [question],
      assistant: { machine_id: "box", conversations: [
        { ...agent, machine_id: "", space: "health", title: "Other machine" },
        { ...agent, machine_id: "box", space: "health", title: "Other computer" },
      ] },
      sessionSummaries: [{ ...agent, manager: "other", space: "health", title: "Other manager" }],
    });
    await draw();
    expectActions(1);
    expect(request("visit").textContent).toContain(agent.title);
    expect(request("visit").textContent).toContain("Which museum?");
    expect(request("visit").getAttribute("href")).toBe("/s/mac/waiting?view=chat");
  });

  it("ignores a different assistant's conversation with an unstamped session row", async () => {
    const question = { id: "visit", machine_id: "mac", session_id: "waiting", kind: "question",
      session_title: "Museum tickets", questions: [{ question: "Which museum?" }] };
    await draw();
    Object.assign(store.getState(), {
      sessions: {}, interactions: [question],
      assistant: { machine_id: "mac", manager: "other", conversations: [
        { ...agent, assistant: true, space: "health", title: "Other assistant" },
      ] },
    });
    await draw();
    expect(store.getState().assistant?.manager).toBe("other");
    expectActions(1);
    expect(request("visit").textContent).toContain("Museum tickets");
    expect(request("visit").textContent).toContain("Which museum?");
    expect(request("visit").getAttribute("href")).toBe("/s/mac/waiting?view=chat");
  });

  it("keeps an isolated terminal wait and its link without displaying its session title", async () => {
    Object.assign(store.getState(), { sessions: { mac: [
      { ...agent, title: "Violet journal", cwd: "/sample/.persona/tracks/journal" },
      { ...agent, session_id: "notes", title: "Violet notes", space: "health" },
    ] } });
    await draw();
    expectActions(2);
    expect(host.innerHTML).not.toMatch(/violet/i);
    expect(link("/s/mac/waiting?view=term")).toBeTruthy();
    expect(link("/s/mac/notes?view=term")).toBeTruthy();
  });

  it.each(["ready", "failed", "skipped", "legacy"])("protects folded requests when pending metadata is %s", async (mode) => {
    const card = { id: "trip", kind: "question", machine_id: "box", session_id: "kid",
      folded_under: "waiting", folded_under_machine_id: "mac", session_title: "Museum visit",
      questions: [{ question: "Which museum?" }] };
    const legacy = mode === "legacy";
    Object.assign(store.getState(), { features: legacy ? [] : ["sessions_list"], sessions: {}, interactions: [card] });
    let finish!: () => void;
    const held = new Promise<void>((done) => { finish = done; });
    const pending = (path: string) => path.startsWith("/sessions?") && path.includes("scope=work");
    const api = vi.spyOn(await import("../lib/api"), "api").mockImplementation(async (path: string) => {
      if (!pending(path)) return { sessions: [], revision: "empty", has_more: false, total: 0, items: [], tasks: [] };
      await held;
      if (mode === "failed") throw new Error("Unavailable");
      return { sessions: [{ ...agent, machine_id: "box", session_id: "kid" }], revision: "one", has_more: false };
    });
    if (mode === "skipped") await (await import("../lib/runtime-list")).runtimeSessions.load();
    await draw();
    expect(api.mock.calls.some(([path]) => pending(path))).toBe(!legacy && mode !== "skipped");
    const child = "/s/box/kid?view=chat&standalone=1";
    const parent = "/s/mac/waiting?view=chat";
    const check = (to: string, visible: boolean) => {
      expect.soft(request("trip").getAttribute("href")).toBe(to);
      if (visible) {
        expect.soft(request("trip").textContent).toContain("Museum visit");
        expect.soft(request("trip").textContent).toContain("Which museum?");
      } else {
        expect.soft(request("trip").textContent).toContain("Private request");
        expect.soft(request("trip").innerHTML).not.toMatch(/Museum visit|Which museum/);
      }
    };
    if (legacy) return check(parent, true);
    check(child, false);
    await act(async () => finish());
    await flush();
    if (mode === "failed") expect(host.textContent).toContain(i18n.t("sidebar.agents_read_failed"));
    check(child, mode === "ready");
    act(() => store.rememberSessionRow({ ...agent, hidden_by_directory: true }));
    await flush();
    check(child, mode === "ready");
    act(() => store.rememberSessionRow(agent));
    await flush();
    check(parent, mode === "ready");
  });

  it("uses off-page pending-work rows before rendering private titles", async () => {
    const card = {
      id: "offpage-health", machine_id: "mac", session_id: "health-offpage", kind: "question" as const,
      session_title: "Violet off-page title", questions: [{ question: "Violet off-page question?" }],
    };
    const pendingRow: Session = {
      ...agent,
      assistant: true,
      session_id: "health-offpage",
      title: "Violet pending health title",
      space: "health",
      cwd: "/sample/.persona/health",
    };
    const api = vi.spyOn(await import("../lib/api"), "api");
    api.mockImplementation(async (path: string) => {
      if (path.startsWith("/sessions?")) {
        return { sessions: [pendingRow], has_more: false, next_cursor: undefined, revision: "pending-1", total: 1 };
      }
      return { tasks: [], items: [], machines: [], sessions: [], revision: "empty", has_more: false };
    });
    Object.assign(store.getState(), {
      features: ["sessions_list", "sessions_page_counts"],
      sessions: { mac: [agent] },
      sessionSummaries: [agent],
      interactions: [card],
    });
    await draw();

    expectActions(1);
    expect(request(card.id).textContent).toContain("Private request");
    expect(host.innerHTML).not.toMatch(/violet/i);
    expect(request(card.id).getAttribute("href")).toBe("/tracks/health/health-offpage");
  });

  it.each([
    ["question", "Answer question"],
    ["permission", "Review permission"],
  ] as const)("uses only the issuing session to label a folded %s", async (kind, action) => {
    const parent = { ...agent, capabilities: { read: true, approve: true } };
    const child = { ...agent, machine_id: "box", session_id: "child", folded_under: "waiting", folded_under_machine_id: "mac" };
    const ix = { id: "folded", kind, machine_id: "box", session_id: "child",
      folded_under: "waiting", folded_under_machine_id: "mac", questions: [{ question: "When?" }] };
    Object.assign(store.getState(), { features: ["sessions_list", "sessions_lookup", "sessions_hierarchy"],
      sessions: {}, sessionSummaries: [parent], interactions: [ix] });
    await draw();
    expect(request(ix.id).getAttribute("href")).toBe("/s/mac/waiting?view=chat");
    expect(request(ix.id).textContent).toContain("View request");
    act(() => store.rememberSessionRow({ ...child, capabilities: { read: true, approve: false } }));
    await flush();
    expect(request(ix.id).textContent).toContain("View request");
    act(() => store.rememberSessionRow({ ...child, capabilities: { read: true, approve: true } }));
    await flush();
    expect(request(ix.id).textContent).toContain(action);
    expect(request(ix.id).getAttribute("href")).toBe("/s/mac/waiting?view=chat");
  });

  it("routes a folded request to the off-page parent's track using the issuer for its title", async () => {
    const child = { ...agent, machine_id: "box", session_id: "kid", title: "Child request",
      folded_under: "waiting", folded_under_machine_id: "mac" };
    const ix = { id: "track-parent", kind: "question", machine_id: "box", session_id: "kid",
      folded_under: "waiting", folded_under_machine_id: "mac", questions: [{ question: "When?" }] };
    Object.assign(store.getState(), { features: ["sessions_list", "sessions_lookup", "sessions_hierarchy"],
      sessions: {}, sessionSummaries: [child], interactions: [ix] });
    await draw();
    act(() => store.rememberSessionRow({ ...agent, assistant: true, space: "craft", title: "Parent notes" }));
    await flush();
    expect(request(ix.id).getAttribute("href")).toBe("/tracks/craft/waiting");
    expect(request(ix.id).textContent).toContain("Child request");
    expect(request(ix.id).textContent).not.toContain("Parent notes");
  });

  it("keeps held requests in Overview while the alert badge follows live push grading", async () => {
    const card = (id: string, push_level: string): Interaction => ({ id, push_level, machine_id: "mac", session_id: "waiting",
      kind: "question", questions: [{ question: "When?" }] });
    const held = [card("one", "P1"), card("two", "P2")];
    Object.assign(store.getState(), { interactions: held, pushGrading: true });
    await draw();
    const label = () => link("/overview").getAttribute("aria-label");
    expect(request("one")).not.toBeNull();
    expect(request("two")).not.toBeNull();
    expect(host.querySelector("h1")?.textContent).toContain(i18n.t("overview-morning.needs", { count: 2 }));
    expect(label()).toBe(i18n.t("sidebar.nav_home"));
    act(() => store.setPushGrading(false));
    await flush();
    expectActions(2);
    store.getState().interactions = [...held, card("urgent", "P0")];
    act(() => store.setPushGrading(true));
    await draw();
    expect(request("urgent")).not.toBeNull();
    expect(label()).toContain(i18n.t("sidebar.home_badge_title", { count: 1 }));
  });

  it("keeps a folded request on its issuer until an off-page home is known to be visible", async () => {
    const child = { ...agent, machine_id: "box", session_id: "kid", folded_under: "waiting", folded_under_machine_id: "mac" };
    const ix = { id: "offpage", kind: "question", machine_id: "box", session_id: "kid",
      folded_under: "waiting", folded_under_machine_id: "mac", questions: [{ question: "When?" }] };
    Object.assign(store.getState(), { features: ["sessions_list", "sessions_lookup", "sessions_hierarchy"],
      sessions: {}, sessionSummaries: [child], interactions: [ix] });
    await draw();
    const href = () => request(ix.id).getAttribute("href");
    expect(href()).toBe("/s/box/kid?view=chat&standalone=1");
    act(() => store.rememberSessionRow({ ...agent, hidden_by_directory: true }));
    await flush();
    expect(href()).toBe("/s/box/kid?view=chat&standalone=1");
    act(() => store.rememberSessionRow(agent));
    await flush();
    expect(href()).toBe("/s/mac/waiting?view=chat");
  });

  it("fails closed until an exact lookup row resolves on lookup-capable hubs", async () => {
    const card = {
      id: "unknown-offpage", machine_id: "mac", session_id: "unknown-offpage", kind: "question" as const,
      session_title: "Secret off-page title", questions: [{ question: "Secret off-page question?" }],
    };
    const api = vi.spyOn(await import("../lib/api"), "api");
    api.mockImplementation(async (path: string) => {
      if (path.startsWith("/sessions?")) return { sessions: [], has_more: false, next_cursor: undefined, revision: "empty-1", total: 0 };
      return { tasks: [], items: [], machines: [], sessions: [], revision: "empty", has_more: false };
    });
    Object.assign(store.getState(), {
      features: ["sessions_list", "sessions_lookup"],
      sessions: {},
      sessionSummaries: [],
      interactions: [card],
    });
    await draw();
    expect(request(card.id).textContent).toContain("Private request");
    expect(host.innerHTML).not.toMatch(/Secret off-page/);
  });

  it("waits for first messages and skips pagination for a complete index with standalone cards", async () => {
    const { currentCountsHub } = await import("../lib/counts-view");
    const home = { id: "home", name: "Home", online: true, counts_view: true, inbox_unread_needs_you: 0 };
    managers.watchRoster();
    await managers.initialRosterRead();
    managers.setRoster({ default: home.id, managers: [home] });
    const count = { n: 2, keys: [{ id: "agent:mac/waiting" }, { id: "card:script", cards: ["script"] }] };
    Object.assign(store.getState(), { sessions: {}, sessionSummaries: [agent], features: ["sessions_list", "counts_view"],
      interactions: [{ id: "script", machine_id: "mac", session_id: "", kind: "question" }],
      countsViews: { [currentCountsHub()]: { home: { counts: { agents_needs_you: count } } } },
    });
    const api = vi.spyOn(await import("../lib/api"), "api");
    gate.openFirstScreenGateForRoute({ name: "persona" });
    await act(async () => root.render(<DrawerPages />));
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(link("/overview").getAttribute("aria-label")).toBe(i18n.t("sidebar.nav_home"));
    await act(async () => gate.openFirstScreenGate());
    await draw();
    expectActions(2);
    expect(api.mock.calls.some(([path]) => path.startsWith("/sessions?"))).toBe(false);
  });

  it("redraws memoized sidebar rows when the module arrives before the first work page", async () => {
    const { usePendingWorkSessions } = await import("./sidebar-pending-sessions");
    const { sidebarPending } = await import("./sidebar-pending");
    const card = { id: "print", machine_id: "mac", session_id: "print", kind: "question" } as const;
    const serve = fetch;
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) =>
      new URL(String(input), "http://localhost").pathname.endsWith("/sessions")
        ? new Promise<Response>(() => {}) : serve(input, init));
    function Pending() {
      const { sessions, loaded } = usePendingWorkSessions(undefined);
      const rows = useMemo(() => sidebarPending(sessions, [card], {}), [sessions]);
      return <div>{loaded ? "loaded" : "loading"} {rows.length}</div>;
    }
    gate.openFirstScreenGateForRoute({ name: "persona" });
    act(() => root.render(<Pending />));
    expect(host.textContent).toBe("loading 0");
    await act(async () => gate.openFirstScreenGate());
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.textContent).toBe("loading 1");
  });

  it("shares the filtered cursor read, isolates assistants, and aborts on the last unmount", async () => {
    const home = { id: "home", name: "Home", online: true, inbox_unread_needs_you: 0 };
    const work = { id: "work", name: "Work", online: true, inbox_unread_needs_you: 0 };
    managers.watchRoster();
    await managers.initialRosterRead();
    managers.setRoster({ default: home.id, managers: [home, work] });
    Object.assign(store.getState(), { sessions: {}, features: ["sessions_list"], interactions: [
      { id: "home-card", manager: "home", machine_id: "mac", session_id: "", kind: "question" },
      { id: "work-card", manager: "work", machine_id: "mac", session_id: "", kind: "plan" },
    ] });
    const reads: URLSearchParams[] = [];
    const api = vi.spyOn(await import("../lib/api"), "api");
    const serve = fetch;
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://localhost");
      if (!url.pathname.endsWith("/sessions")) return serve(input, init);
      const q = url.searchParams;
      reads.push(q);
      const manager = q.get("manager");
      if (manager === work.id) return new Promise<Response>(() => {});
      const older = !!q.get("cursor");
      const row = { ...agent, manager, session_id: older ? "older" : "first", title: older ? "Old print preview" : "First preview" };
      return Promise.resolve(Response.json({ sessions: [row], has_more: !older, next_cursor: "older", revision: "1" }));
    });
    await draw();
    expectActions(3);
    expect(request("work-card")).toBeNull();
    expect(host.textContent).toContain("Old print preview");
    // Home's task metadata keeps a complete roster read separate from the bounded pending-work cursor.
    const pendingHomeReads = reads.filter((q) => q.get("scope") === "work");
    expect(pendingHomeReads.map((q) => q.get("cursor"))).toEqual([null, "older"]);
    for (const q of pendingHomeReads) {
      expect(Object.fromEntries(q)).toMatchObject({ manager: "home", scope: "work", state: "needs_you", summary: "1", limit: "50" });
    }
    await act(async () => managerChoice.chooseManager(work.id));
    expectActions(1);
    expect(request("home-card")).toBeNull();
    expect(host.textContent).not.toContain("Old print preview");
    const pendingReads = reads.filter((q) => q.get("scope") === "work");
    expect(pendingReads.map((q) => q.get("manager"))).toEqual(["home", "home", "work"]);
    // The transport detaches a completed fetch from its outer signal. Inspect the subscriptions' own signals.
    const signals = api.mock.calls
      .filter(([path]) => path.startsWith("/sessions?") && path.includes("scope=work"))
      .map(([, init]) => init!.signal!);
    expect(signals).toHaveLength(3);
    expect(signals[0]).toBe(signals[1]);
    expect(signals[0].aborted).toBe(true);
    act(() => root.render(<DrawerPages />));
    expect(signals[2].aborted).toBe(false);
    act(() => root.render(null));
    expect(signals[2].aborted).toBe(true);
  });
});
