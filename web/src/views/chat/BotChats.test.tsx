// @vitest-environment jsdom
// A bot's chats dialog and the strip over its former Home Chat (#50239), over the real REST client.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
import { initI18n, t } from "../../i18n";
import { agentsChanged, refreshAgentSessions, resetAgents, type AgentSession } from "../../lib/agents";
import { botChatTarget, fetchBotChats } from "../../lib/bot-chats";
import { storedPageDraft, storePageDraft } from "../../lib/drafts";
import { sessionTitle } from "../../lib/format";
import { setSideFold } from "../../lib/side-fold";
import { applyCompleteSessions, getState, reset } from "../../lib/store";
import type { Interaction, Machine, Session } from "../../lib/types";
import { BotChatsDialog } from "../../pages/bots/BotDialog";
import { BotEyebrow, botChatTitle } from "./BotHeader";
import { ApprovalHostChat } from "./chat-context";
import { InteractionCard } from "./Interactions";
import { SessionRelationBar } from "./SessionRelationBar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const row: AgentSession = {
  id: "bot_orca-1:endpoint", source: "bot_orca-1", sessionKey: "endpoint", provider: "bot", title: "Helper", canSend: true, unreadCount: 0, rankTimeMs: 1,
  bot: { botId: "b-1", machineId: "m1", machineName: "Studio", sessionId: "home1", status: "needs_you", needsYou: 1, chatsAvailable: true, waiting: [{ id: "q", sessionId: "side1", chatTitle: "Paint", ask: "Choose a color?" }] },
};
const CHATS = [
  { chatId: "c1", sessionId: "home1", title: "Home", home: true, lastActiveMs: 5 }, { chatId: "c2", sessionId: "side1", title: "Paint", lastActiveMs: 4 }, { chatId: "c0" },
  { chatId: "c3", sessionId: "run1", title: "Morning check", automatic: true }, { chatId: "c4", title: "Sketch", closed: true, canOpen: true }, { chatId: "c5", title: "Gone", closed: true },
];
const answer = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
let host: HTMLDivElement, root: Root;
let calls: { path: string; method: string; body?: Record<string, string> }[];
let on: (path: string, method: string) => Response | Promise<Response> | undefined;
const settle = async () => { for (let i = 0; i < 4; i++) await act(async () => { await new Promise((r) => setTimeout(r, 5)); }); };
const dialog = () => document.querySelector<HTMLElement>("[role=dialog]");
const button = (name: string) => [...document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent)?.includes(name))!;
const press = async (name: string) => { await act(async () => button(name).click()); await settle(); };
const posts = () => calls.filter((c) => c.method === "POST");
const list = (over: object = {}) => answer({ machineId: "m1", botId: "b-1", canCreate: true, chats: CHATS, ...over });

beforeAll(() => initI18n("en"));
beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  resetAgents();
  calls = [];
  on = () => undefined;
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const path = decodeURIComponent(new URL(url, "https://example.invalid").pathname).replace("/api/v1", ""), method = init?.method ?? "GET";
    calls.push({ path, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const own = on(path, method);
    if (own) return own;
    if (path.endsWith("/chats") && method === "GET") return list();
    if (path === "/agents/sessions") return answer({ sessions: [row] });
    if (path === "/agents") return answer({ sources: [{ source: row.source, enabled: true }] });
    return answer({});
  });
  history.replaceState(null, "", "/s/m1/home1");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetAgents();
  vi.unstubAllGlobals();
});

describe("BotChatsDialog", () => {
  let closed: number;
  const show = async (over: Partial<AgentSession> = {}, open = true) => {
    await act(async () => root.render(<BotChatsDialog open={open} onClose={() => { closed++; }} row={{ ...row, ...over }} sid="home1" />));
    await settle();
  };
  beforeEach(() => { closed = 0; });

  it("lists the Home Chat and the other chats, folds runs and closed ones, and marks the open chat and the question", async () => {
    await show();
    const links = () => [...dialog()!.querySelectorAll("a")].map((a) => a.getAttribute("href"));
    expect(dialog()!.textContent).toContain(t("bot-chats.title", { bot: "Helper" }));
    expect(links()).toEqual(["/s/m1/home1?view=chat", "/s/m1/side1?view=chat"]);
    expect(dialog()!.querySelector("[aria-current=page]")!.textContent).toContain(t("bot-chats.home"));
    expect([...dialog()!.querySelectorAll("a")][1].textContent).toContain("Choose a color?");
    expect(dialog()!.querySelector("[aria-disabled]")!.textContent).toBe(t("lib-format.new_chat") + t("bot-chats.not_listed"));
    expect([...dialog()!.querySelectorAll("[aria-expanded]")].map((b) => [b.textContent, b.getAttribute("aria-expanded")])).toEqual([[`${t("bot-chats.automatic")}1`, "false"], [`${t("bot-chats.closed")}2`, "false"]]);
    await act(async () => [...dialog()!.querySelectorAll("a")][1].click());
    expect([location.pathname, closed]).toEqual(["/s/m1/side1", 1]);
  });

  it("brings a closed chat back before it opens it, and leaves one Orca keeps to Orca", async () => {
    on = (path) => (path.endsWith("/chats/open") ? answer({ machineId: "m1", botId: "b-1", chatId: "c4", sessionId: "old1" }) : undefined);
    await show();
    await press(t("bot-chats.closed"));
    expect(dialog()!.textContent).toContain(`Gone${t("bot-chats.open_in_app", { app: "Orca" })}`);
    await press("Sketch");
    expect(posts().map((c) => c.body)).toEqual([{ machineId: "m1", botId: "b-1", chatId: "c4" }]);
    expect(location.pathname).toBe("/s/m1/old1");
  });

  it("starts one chat for a double press and opens it", async () => {
    let release!: (r: Response) => void;
    on = (path, method) => (path.endsWith("/chats") && method === "POST" ? new Promise((r) => { release = r; }) : undefined);
    await show();
    await act(async () => { button(t("bot-chats.new")); document.querySelector<HTMLButtonElement>("[data-testid=bot-chat-new]")!.click(); document.querySelector<HTMLButtonElement>("[data-testid=bot-chat-new]")!.click(); });
    await settle();
    expect(posts()).toHaveLength(1);
    release(answer({ machineId: "m1", botId: "b-1", chatId: "c9", sessionId: "s9" }));
    await settle();
    expect([location.pathname, closed]).toEqual(["/s/m1/s9", 1]);
  });

  it("keeps the same request after a lost answer, says so, and never opens on an error", async () => {
    let n = 0;
    on = (path, method) => {
      if (!path.endsWith("/chats") || method !== "POST") return undefined;
      if (n++ === 0) return Promise.reject(new TypeError("Failed to fetch"));
      return answer({ machineId: "m1", botId: "b-1", chatId: "c9", sessionId: "s9" });
    };
    await show();
    await press(t("bot-chats.new"));
    expect([location.pathname, closed]).toEqual(["/s/m1/home1", 0]);
    expect(dialog()!.querySelector("[role=alert]")!.textContent).toContain("never a second one");
    // closed and opened again, it still knows
    await show({}, false);
    await show();
    expect(dialog()!.textContent).toContain(t("bot-chats.unconfirmed_earlier"));
    await press(t("bot-chats.try_again"));
    expect(new Set(posts().map((c) => c.body!.clientId)).size).toBe(1);
    expect([posts().length, location.pathname]).toEqual([2, "/s/m1/s9"]);
  });

  it.each([
    [502, "bot_chat_unavailable", "bot-chats.why_unavailable", true],
    [404, "bot_chat_unsupported", "bot-chats.why_unsupported", false],
    [403, "forbidden", "bot-chats.why_forbidden", false],
    [500, "internal", "bot-chats.why_refused", true],
    [409, "bot_chat_conflict", "bot-chats.why_refused", false],
  ])("says a %i %s in its own words, never the server's", async (status, code, why, open) => {
    const raw = "agents: the bot's computer did not do it; try again with the same clientId";
    on = (path, method) => (path.endsWith("/chats") && method === "POST" ? answer({ error: raw, code }, status) : undefined);
    await show({ id: `bot_orca-${status}:endpoint` }); // a bot of its own: the page remembers what is unconfirmed
    await press(t("bot-chats.new"));
    const said = dialog()!.querySelector("[role=alert]")!.textContent!;
    expect(said).toBe(t(open ? "bot-chats.unconfirmed" : "bot-chats.new_failed", { reason: t(why) }));
    expect(dialog()!.textContent).not.toMatch(/clientId|agents:|HTTP|bot_chat/);
    expect(button(t(open ? "bot-chats.try_again" : "bot-chats.new"))).toBeTruthy();
  });

  it("does not take a refusal of the retry for the first try's answer", async () => {
    let offline = false, n = 0;
    on = (path, method) => {
      if (!path.endsWith("/chats")) return undefined;
      if (method === "GET") return offline ? answer({ error: "x", code: "bot_chat_unsupported" }, 404) : undefined;
      if (n++ === 0) return Promise.reject(new TypeError("Failed to fetch")); // made there, its answer lost
      return offline ? answer({ error: "x", code: "bot_chat_unsupported" }, 404) : answer({ machineId: "m1", botId: "b-1", chatId: "c9", sessionId: "s9" });
    };
    const over = { id: "bot_orca-retry:endpoint" };
    await show(over);
    await press(t("bot-chats.new"));
    offline = true;
    await press(t("bot-chats.try_again"));
    expect(dialog()!.textContent).toContain(t("bot-chats.unconfirmed", { reason: t("bot-chats.why_unsupported") }));
    expect([posts().length, document.querySelector("[data-testid=bot-chat-new]")]).toEqual([2, null]); // nothing to press while the list cannot be read
    offline = false;
    await act(async () => agentsChanged([over.id]));
    await settle();
    expect(posts()).toHaveLength(2); // nor does it ask by itself once it can
    await press(t("bot-chats.try_again"));
    expect([new Set(posts().map((c) => c.body!.clientId)).size, posts().length, location.pathname]).toEqual([1, 3, "/s/m1/s9"]);
  });

  it("reads the list again when the hub cannot tell, and starts another only on a new press", async () => {
    on = (path, method) => (path.endsWith("/chats") && method === "POST" ? answer({ error: "unresolved", code: "bot_chat_unresolved" }, 409) : undefined);
    await show();
    const reads = calls.filter((c) => c.method === "GET").length;
    await press(t("bot-chats.new"));
    expect(dialog()!.querySelector("[role=alert]")!.textContent).toBe(t("bot-chats.unresolved"));
    expect(calls.filter((c) => c.method === "GET").length).toBeGreaterThan(reads);
    expect([posts().length, location.pathname]).toEqual([1, "/s/m1/home1"]);
    await press(t("bot-chats.new"));
    expect(new Set(posts().map((c) => c.body!.clientId)).size).toBe(2);
  });

  it("does not take the page anywhere once it is closed", async () => {
    let release!: (r: Response) => void;
    on = (path, method) => (path.endsWith("/chats") && method === "POST" ? new Promise((r) => { release = r; }) : undefined);
    await show();
    await press(t("bot-chats.new"));
    act(() => root.render(<p />));
    history.replaceState(null, "", "/inbox");
    release(answer({ machineId: "m1", botId: "b-1", chatId: "c9", sessionId: "s9" }));
    await settle();
    expect(location.pathname).toBe("/inbox");
  });

  it("offers no new chat where the hub does not, and none from a list it could not refresh", async () => {
    on = (path) => (path.endsWith("/chats") ? list({ canCreate: undefined }) : undefined);
    await show();
    expect(document.querySelector("[data-testid=bot-chat-new]")).toBeNull();
    expect(dialog()!.textContent).toContain(t("bot-chats.no_new", { app: "Orca" }));
    on = (path) => (path.endsWith("/chats") ? answer({ error: "gone", code: "bot_chat_unavailable" }, 409) : undefined);
    await act(async () => agentsChanged([row.id]));
    await settle();
    expect(dialog()!.querySelectorAll("a")).toHaveLength(2); // what it knew stays to be opened
    expect(dialog()!.querySelector("[role=alert]")!.textContent).toBe(t("bot-chats.read_failed"));
    on = () => undefined;
    await press(t("sidebar.retry"));
    expect(document.querySelector("[data-testid=bot-chat-new]")).toBeTruthy();
  });

  it("keeps the chats it has when the bot's computer goes out of reach, says so, and offers no new one", async () => {
    await show();
    on = (path, method) => (path.endsWith("/chats") && method === "GET" ? answer({ error: "no such bot chats", code: "bot_chat_unsupported" }, 404) : undefined);
    await show({ bot: { ...row.bot!, chatsAvailable: undefined, status: "unavailable" } });
    await act(async () => agentsChanged([row.id]));
    await settle();
    expect(dialog()!.querySelectorAll("a")).toHaveLength(2);
    expect(dialog()!.textContent).toContain(t("bot-chats.read_failed"));
    expect(document.querySelector("[data-testid=bot-chat-new]")).toBeNull();
    // the dialog is of the bot it was opened for: another bot's row brings none of these
    await show({ id: "bot_orca-2:endpoint", title: "Other", bot: { ...row.bot!, botId: "b-2", chatsAvailable: undefined } });
    expect(dialog()!.querySelectorAll("a")).toHaveLength(0);
  });

  it("shows no chat of an earlier list once the bot's row names none, and what the hub lists now", async () => {
    const bare: Partial<AgentSession> = { bot: { ...row.bot!, sessionId: undefined, waiting: [{ id: "q", terminalOnly: true }] } };
    await show();
    expect(dialog()!.textContent).toContain("Paint");
    await show({}, false);
    // opened again: the answer is on its way, then it cannot be had
    let refuse!: () => void;
    on = (path) => (path.endsWith("/chats") ? new Promise((r) => { refuse = () => r(answer({ error: "gone", code: "bot_chat_unavailable" }, 409)); }) : undefined);
    await show(bare);
    expect(dialog()!.textContent).not.toMatch(/Paint|Morning check|Sketch/);
    refuse();
    await settle();
    expect(dialog()!.querySelector("[role=alert]")!.textContent).toBe(t("bot-chats.read_failed"));
    expect(dialog()!.textContent).not.toMatch(/Paint|Morning check|Sketch/);
    on = (path) => (path.endsWith("/chats") ? list({ chats: [] }) : undefined);
    await press(t("sidebar.retry"));
    expect(dialog()!.textContent).toContain(t("bot-chats.empty"));
    expect(document.querySelector("[data-testid=bot-chat-new]")).toBeTruthy(); // the hub still offers one
    // and while it is open: the row changes, and the list cannot be read again
    on = () => undefined;
    await show();
    await act(async () => agentsChanged([row.id]));
    await settle();
    expect(dialog()!.textContent).toContain("Paint");
    on = (path) => (path.endsWith("/chats") ? answer({ error: "gone", code: "bot_chat_unavailable" }, 409) : undefined);
    await show(bare);
    await act(async () => agentsChanged([row.id]));
    await settle();
    expect(dialog()!.textContent).not.toMatch(/Paint|Morning check|Sketch/);
  });

  it("says that a list as long as the hub makes it is not all of them", async () => {
    let n = 199;
    on = (path, method) => (path.endsWith("/chats") && method === "GET" ? list({ chats: Array.from({ length: n }, (_, i) => ({ chatId: `c${i}`, sessionId: `s${i}`, title: `Chat ${i}`, closed: i > 3 })) }) : undefined);
    await show();
    expect(dialog()!.querySelector("[data-bot-chats-more]")).toBeNull();
    n = 200;
    await act(async () => agentsChanged([row.id]));
    await settle();
    expect(dialog()!.querySelector("[data-bot-chats-more]")!.textContent).toBe(t("bot-chats.newest_only", { count: 200, app: "Orca" }));
    expect(dialog()!.querySelectorAll("a")).toHaveLength(4); // the closed ones stay folded
  });

  it("draws only the latest read, and nothing of another bot's", async () => {
    const held: ((r: Response) => void)[] = [];
    on = (path) => (path.endsWith("/chats") ? new Promise((r) => { held.push(r); }) : undefined);
    await show({ id: "bot_orca-2:endpoint" });
    await act(async () => agentsChanged([]));
    await settle();
    expect(held).toHaveLength(2);
    held[1](list({ chats: [CHATS[0], { chatId: "n", sessionId: "newer", title: "Newer" }] }));
    await settle();
    held[0](list());
    await settle();
    expect(dialog()!.textContent).toContain("Newer");
    expect(dialog()!.textContent).not.toContain("Paint");
  });
});

describe("what a bot's list calls a chat", () => {
  const target = () => botChatTarget(row)!;
  const called = (sid = "u1", mid = "m1") => botChatTitle({ machine_id: mid, session_id: sid, title: "Home", cwd: "/x", status: "offline", bot: { id: "b-1", name: "Helper", home: false, untitled: true } } as Session, "");
  const titled = (title?: string, over: object = {}) => list({ chats: title ? [{ chatId: "u", sessionId: "u1", title, closed: true }] : [], ...over });
  const refused = () => answer({ error: "gone", code: "bot_chat_unavailable" }, 409);
  let out: ((r: Response) => void)[];
  /** Reads that are all on their way, answered in the order the test says. */
  const reads = (n: number) => Array.from({ length: n }, () => fetchBotChats(target()).catch(() => undefined));
  const answered = async (i: number, r: Response) => { out[i](r); await settle(); };
  beforeEach(async () => {
    out = [];
    on = (path) => (path.endsWith("/chats") ? titled("Tidy the notes") : undefined);
    await fetchBotChats(target());
    expect(called()).toBe("Tidy the notes");
    on = (path) => (path.endsWith("/chats") ? new Promise((r) => { out.push(r); }) : undefined);
  });

  it("is the last word of the newest read, in whatever order the answers come", async () => {
    reads(3);
    await settle();
    expect(out).toHaveLength(3);
    await answered(1, titled());
    expect(called()).toBe("");
    await answered(0, titled("Tidy the notes"));
    expect(called()).toBe("");
    await answered(2, titled("Sort the photos"));
    expect(called()).toBe("Sort the photos");
  });

  it("is not lost with a read that fails, nor brought back by an older one after it", async () => {
    reads(3);
    await settle();
    await answered(2, refused());
    expect(called()).toBe("Tidy the notes");
    await answered(1, titled());
    expect(called()).toBe("");
    await answered(0, titled("Tidy the notes"));
    expect(called()).toBe("");
    // a read that failed says nothing of the one before it
    reads(2);
    await settle();
    await answered(4, refused());
    await answered(3, titled("Sort the photos"));
    expect(called()).toBe("Sort the photos");
  });

  it("is each computer's own, though bot and chat have the same ids there", async () => {
    const there = { ...target(), machineId: "m2" };
    const [here, away] = [fetchBotChats(target()), fetchBotChats(there)];
    await settle();
    await answered(1, titled("On the other computer", { machineId: "m2" }));
    await answered(0, titled());
    await Promise.all([here, away]);
    expect([called(), called("u1", "m2")]).toEqual(["", "On the other computer"]);
  });

  it("stays gone when the dialog's own read is the late one", async () => {
    const show = (open: boolean) => act(async () => root.render(<BotChatsDialog open={open} onClose={() => {}} row={row} sid="home1" />));
    await show(true);
    await settle();
    reads(1); // the line over a closed chat's card asks too (BotAnswerPlace.tsx)
    await settle();
    await answered(1, titled());
    await answered(0, titled("Tidy the notes"));
    expect(called()).toBe("");
    await show(false);
  });
});

describe("a bot's chat page", () => {
  const session = (home: boolean, over: Partial<Session> = {}): Session => ({ machine_id: "m1", session_id: "home1", title: "Helper", cwd: "/x", status: "idle", state: "idle", bot: { id: "b-1", name: "Helper", home }, ...over }) as Session;

  it("names the bot over the chat, the Home Chat as one, and its computer only where another bot shares the name", async () => {
    expect(botChatTitle(session(true), "Helper")).toBe(t("bot-chats.home"));
    expect(botChatTitle(session(true), "War room")).toBe("War room");
    expect(botChatTitle(session(false), "Paint")).toBe("Paint");
    // nobody named it: the words for one, or what the bot's list calls it once that was read. A name somebody gave stands
    const unnamed = (status: string, sid = "u1") => session(false, { session_id: sid, title: "Grok Chat", status, bot: { id: "b-1", name: "Helper", home: false, untitled: true } });
    expect([sessionTitle(unnamed("idle")), sessionTitle(unnamed("offline")), sessionTitle(session(false, { title: "Grok Chat" })), sessionTitle(session(false, { title: "Home", status: "offline" }))])
      .toEqual([t("lib-format.new_chat"), t("lib-format.earlier_chat"), "Grok Chat", "Home"]);
    expect(botChatTitle(unnamed("idle"), sessionTitle(unnamed("idle")))).toBe(t("lib-format.new_chat"));
    on = (path) => (path.endsWith("/chats") ? list({ chats: [{ chatId: "u", sessionId: "u1", title: "Tidy the notes", closed: true }, { chatId: "v", sessionId: "u2" }] }) : undefined);
    await fetchBotChats(botChatTarget(row)!);
    expect(botChatTitle(unnamed("offline"), sessionTitle(unnamed("offline")))).toBe("Tidy the notes");
    expect(botChatTitle(unnamed("idle", "u2"), sessionTitle(unnamed("idle", "u2")))).toBe(t("lib-format.new_chat"));
    // a list without the chat takes its words along; another bot's list does not touch them
    const words = () => botChatTitle(unnamed("offline"), sessionTitle(unnamed("offline")));
    on = (path) => (path.endsWith("/chats") ? list({ botId: "b-2", chats: [] }) : undefined);
    await fetchBotChats({ ...botChatTarget(row)!, rowId: "bot_orca-2:endpoint", botId: "b-2" });
    expect(words()).toBe("Tidy the notes");
    on = (path) => (path.endsWith("/chats") ? list({ chats: [] }) : undefined);
    await fetchBotChats(botChatTarget(row)!);
    expect(words()).toBe(t("lib-format.earlier_chat"));
    on = () => undefined;
    await act(async () => { await refreshAgentSessions(); });
    const draw = () => act(async () => root.render(<BotEyebrow session={session(false)} row={{ ...row, bot: { ...row.bot!, status: "paused" } }} machineName="Studio" />));
    await draw();
    expect(host.querySelector("[data-chat-bot]")!.getAttribute("title")).toBe("Helper · Paused");
    on = (path) => (path === "/agents/sessions" ? answer({ sessions: [row, { ...row, id: "twin", bot: { ...row.bot!, machineId: "m2", machineName: "Attic" } }] }) : undefined);
    await act(async () => { await refreshAgentSessions(); });
    await draw();
    expect(host.querySelector("[data-chat-bot]")!.getAttribute("title")).toBe("Helper · Studio · Paused");
  });

  it("says when the Home Chat moved, keeps the draft here, and goes over only when asked", async () => {
    const draw = (s: Session) => act(async () => root.render(<SessionRelationBar session={s} assistant={null} />));
    await act(async () => { await refreshAgentSessions(); });
    await draw(session(true));
    expect(host.innerHTML).toBe("");
    storePageDraft("m1/home1", "half a sentence");
    on = (path) => (path === "/agents/sessions" ? answer({ sessions: [{ ...row, bot: { ...row.bot!, sessionId: "home2" } }] }) : undefined);
    await act(async () => { await refreshAgentSessions(); });
    await draw(session(false, { title: "Home" }));
    expect(host.querySelector("[role=status]")!.textContent).toContain(t("bot-chats.moved", { bot: "Helper" }));
    expect(location.pathname).toBe("/s/m1/home1");
    await act(async () => host.querySelector("a")!.click());
    expect([location.pathname, storedPageDraft("m1/home1"), storedPageDraft("m1/home2")]).toEqual(["/s/m1/home2", "half a sentence", ""]);
    // a chat this tab never showed as the Home Chat has nothing to say
    await draw(session(false, { session_id: "side1", title: "Paint" }));
    expect(host.innerHTML).toBe("");
  });

  it("says before the answer that it goes to the Home Chat once the chat that asked is closed, and leads there", async () => {
    const card = { id: "i1", machine_id: "m1", session_id: "old1", kind: "question", bot: { id: "b-1", name: "Helper", home: false }, session_title: "Home", folded_under: "home2", folded_as: "side", created_at: "2026-01-01T00:00:00Z", questions: [{ question: "Which color?", multi_select: false, options: [{ label: "Red" }, { label: "Blue" }] }] } as unknown as Interaction;
    const bot = (over: object) => { on = (path) => (path === "/agents/sessions" ? answer({ sessions: [{ ...row, bot: { ...row.bot!, sessionId: "home2", waiting: [{ id: "q", sessionId: "old1", closed: true }], ...over } }] })
      : path.endsWith("/chats") ? list({ chats: [{ chatId: "o", sessionId: "old1", closed: true }] })
      : path === "/sessions" ? answer({ sessions: [session(false, { session_id: "old1", status: "offline" })], remove: [], total: 1, has_more: false, revision: "r1" }) : undefined); return act(async () => { await refreshAgentSessions(); }); };
    const draw = async (status: string, page = "old1") => {
      const old = session(false, { session_id: "old1", title: "Home", status, capabilities: { read: true, send: true, interrupt: true, approve: true } } as Partial<Session>);
      await act(async () => applyCompleteSessions([old]));
      await act(async () => root.render(<ApprovalHostChat.Provider value={{ mid: "m1", sid: page }}><SessionRelationBar session={old} assistant={null} /><InteractionCard ix={card} /></ApprovalHostChat.Provider>));
      await settle(); // Orca is asked whether the chat is closed
    };
    const place = () => host.querySelector("[data-bot-answer-place]");
    setSideFold(true);
    const from = t("lib-elicitation.from_side", { agent: "Home" });
    getState().machines = [{ id: "m1", name: "Studio", online: true, engines: [{ id: "orca", name: "Orca", available: true, version: "1.4.327" }] }] as Machine[];
    try {
      storePageDraft("m1/old1", "half a sentence");
      await act(async () => { getState().interactions = [card]; });
      await bot({}); // the bot's row calls the chat closed, its own row open: the answer stays, and nothing is said
      await draw("idle");
      expect([place(), host.querySelector("nav")]).toEqual([null, null]);
      await bot({ waiting: [{ id: "q", sessionId: "old1" }] }); // and the other way round
      await draw("offline");
      await vi.waitFor(async () => {
        await settle();
        expect(place()).not.toBeNull();
      }, { timeout: 4000 });
      expect(place()!.textContent).toBe(t("bot-chats.answers_home", { bot: "Helper" }));
      expect(place()!.compareDocumentPosition([...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Red"))!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy(); // read before the choices
      expect(host.querySelector("nav a")!.getAttribute("href")).toBe("/s/m1/home2?view=chat");
      expect(host.textContent).not.toContain(from); // it is this chat's own page
      await draw("done"); // a message opened it again: the line still says closed, the answer stays here
      expect(place()).toBeNull();
      await draw("offline", "home2"); // on the Home Chat's page the chat's row is read by itself
      expect(place()).not.toBeNull();
      expect(host.textContent).toContain(from);
      await act(async () => { getState().interactions = []; });
      await bot({ waiting: [] }); // answered: the way there stays
      expect(host.querySelector("nav a")!.textContent).toBe(t("bot-chats.home"));
      expect([location.pathname, posts().length, storedPageDraft("m1/old1"), storedPageDraft("m1/home2")]).toEqual(["/s/m1/home1", 0, "half a sentence", ""]);
    } finally {
      reset();
      setSideFold(false);
    }
  });
});
