// @vitest-environment jsdom
// A reload shows the main chat's cached page at once, before the hub's newest page comes (useTranscript). That page can
// be older than the turn's reply: a hub that holds the read (a node connection stalled for 15 s at every main-chat turn
// end, #16214) kept it on screen through several reloads. Until the newest page lands, its unanswered last turn is not
// "No response returned", and Retry is not offered: pressing it sent the question again although the reply existed
// (#16286).
// The real page against a fake hub (sync/fake-hub.ts), as the sync scenarios run it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";
import { project } from "./sync/project";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover|prefers-reduced-motion/.test(q), addEventListener() {}, removeEventListener() {} });
  g.CSS = { escape: (value: string) => value };
  Element.prototype.scrollIntoView = () => {};
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null, step: null, blocked: undefined, dialog: null, help() {}, confirm() {} }),
  ReadinessCard: () => null,
  ChatOnlyNote: () => null,
  FailureCard: () => null,
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const { clearFeedCache, feedCacheScope, writeFeedCache, writeMemoryPage } = await import("../../lib/feed-cache");
const { jumpWhenOpen } = await import("../../lib/forward");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m1";
const SID = "s1";
const question: Item = { id: "q#0", seq: 10, role: "user", kind: "text", text: "Which cloud credits do I get?", ts: "2026-01-02T03:00:00Z" };
const search: Item = { id: "t#0", seq: 11, role: "assistant", kind: "tool_use", tool_use_id: "toolu_1", tool_name: "WebSearch", ts: "2026-01-02T03:00:05Z" };
const found: Item = { id: "r#0", seq: 12, role: "user", kind: "tool_result", tool_use_id: "toolu_1", text: "Three results", ts: "2026-01-02T03:00:20Z" };
const reply: Item = { id: "a#0", seq: 13, role: "assistant", kind: "text", text: "You get a monthly cloud credit.", ts: "2026-01-02T03:00:52Z" };

const chat = (lines: Item[]): SyncCase => ({
  name: "cached_turn", description: "", chat: { machine_id: MID, session_id: SID, assistant: true }, devices: ["a"],
  start: { hub: { history: "h1", lines, to_seq: lines.at(-1)!.seq, interactions: [], session: { state: "idle" }, event_stream: "e1", event_seq: 0 } },
  steps: [], end: {},
});

let host: HTMLDivElement;
let root: Root;
let hub: SyncHub;

beforeEach(() => {
  history.replaceState(null, "", "/");
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-01-02T03:05:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
  clearFeedCache();
  host = document.createElement("div");
  document.body.appendChild(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  store.disconnect();
  store.reset();
  resetStalePullsForTests();
  FakeSocket.hub = null;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17);
    });
  }
}

async function connectHub(lines: Item[]) {
  hub = new SyncHub(chat(lines), "a");
  FakeSocket.hub = hub;
  vi.stubGlobal("fetch", vi.fn(hub.fetch));
  store.connect();
  await settle();
}

/** Opens the main chat on a reload: the cached page holds the question and its work, not the reply. */
async function reload(lines: Item[], onFirstItemsRead?: () => void, onNewestItemsRequested?: () => void) {
  await connectHub(lines);
  const scope = feedCacheScope()!;
  expect(writeFeedCache(scope, { machineID: MID, sessionID: SID, items: [question, search, found], hasMore: false, history: "h1" })).toBe(true);
  hub.hold("/items"); // the hub answers the newest page only at the release
  root = createRoot(host);
  await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} onFirstItemsRead={onFirstItemsRead} onNewestItemsRequested={onNewestItemsRequested} />));
  await settle(100);
}

const noReply = () => host.textContent?.includes(t("chat-empty-response.no_response")) ?? false;
const retry = () => [...host.querySelectorAll("button")].find((b) => b.textContent === t("chat-lines.retry"));
const shown = () => project(host, []).messages;
// The lazy input index can also read /items, outside transcript paging.
const transcriptReads = () => vi.mocked(fetch).mock.calls.map(([input]) =>
  new URL(input instanceof Request ? input.url : String(input), location.origin),
).filter((url) => url.pathname.endsWith("/items") && !url.searchParams.has("user_inputs"));

describe("opening the first-screen gate", () => {
  it("starts the items cap and warms Markdown while waiting for the first read with a visible cached message", async () => {
    const onFirstItemsRead = vi.fn();
    const onNewestItemsRequested = vi.fn(transcriptReads);
    const warm = vi.spyOn(await import("../../ui/MarkdownOnDemand"), "warmMarkdown").mockImplementation(transcriptReads);
    const older = [
      { ...question, id: "older-1#0", seq: 1, ts: "2026-01-02T02:58:00Z" },
      { ...question, id: "older-2#0", seq: 2, ts: "2026-01-02T02:59:00Z" },
    ];
    await reload([...older, question, search, found, reply], onFirstItemsRead, onNewestItemsRequested);
    expect(onNewestItemsRequested).toHaveBeenCalledOnce();
    expect(warm).toHaveBeenCalledOnce();
    const requestsAtSignal = onNewestItemsRequested.mock.results[0].value;
    expect(warm).toHaveReturnedWith(requestsAtSignal);
    expect(requestsAtSignal).toHaveLength(1);
    expect(requestsAtSignal[0].searchParams.has("before_seq")).toBe(false);
    expect(requestsAtSignal[0].searchParams.has("after_seq")).toBe(false);
    expect(shown()).toHaveLength(1);
    expect(onFirstItemsRead).not.toHaveBeenCalled();
    expect(hub.truth.latest(2).has_more).toBe(true);
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(4_000);
    await act(async () => hub.release("/items"));
    await settle();
    expect(onFirstItemsRead).toHaveBeenCalledOnce();
    expect(transcriptReads()).toEqual(requestsAtSignal);
  });

  it.each(["work steps", "background round", "work steps with an error banner"])("waits for an older message after folded %s", async (kind) => {
    const folded: Item = {
      id: "fold:work#0", seq: 15, role: "assistant", kind: "fold", ts: "2026-01-02T03:01:01Z",
      fold: { items: 3, tools: 1, thoughts: 1, through_seq: 17 },
    };
    const background: Item = {
      id: "relay#0", seq: 14, role: "user", kind: "text", ts: "2026-01-02T03:01:00Z",
      text: '<persona-context kind="message-source">{"kind":"conversation","conversation_id":"side-1"}</persona-context>Check the release notes.',
    };
    const error: Item = { ...reply, id: "error#0", seq: 18, ts: "2026-01-02T03:01:05Z", text: "API Error: 529 overloaded" };
    const newest = kind === "background round" ? [background, folded] :
      kind === "work steps with an error banner" ? [folded, error] : [folded];
    hub = new SyncHub(chat([question, reply, ...newest]), "a");
    if (newest.includes(error)) store.upsertSession({ machine_id: MID, session_id: SID, title: "Chat", cwd: "", status: "idle", assistant: true });
    let resolveEarlier!: (response: Response) => void;
    const pageEarlier = vi.fn(() => new Promise<Response>((resolve) => { resolveEarlier = resolve; }));
    vi.stubGlobal("fetch", (input: RequestInfo | URL, init: RequestInit) => {
      const url = new URL(String(input), location.origin);
      if (!url.pathname.endsWith("/items") || url.searchParams.has("after_seq")) return hub.fetch(input, init);
      const before = url.searchParams.get("before_seq");
      if (!before) return Promise.resolve(Response.json({ items: newest, history: "h1", has_more: true }));
      if (Number(before) === newest[0].seq) return pageEarlier();
      return new Promise<Response>(() => {}); // More history still exists after the page with a message.
    });
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(800);
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(200);
    const onFirstItemsRead = vi.fn(shown);
    const onNewestItemsRequested = vi.fn();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope: feedCacheScope()! }} onFirstItemsRead={onFirstItemsRead} onNewestItemsRequested={onNewestItemsRequested} />));
    expect(shown()).toEqual([]);
    if (newest.includes(error)) expect(host.querySelector("[data-error-banner]")).not.toBeNull();
    expect(pageEarlier).toHaveBeenCalledOnce();
    expect(onNewestItemsRequested).toHaveBeenCalledOnce();
    expect(onFirstItemsRead).not.toHaveBeenCalled();

    await act(async () => resolveEarlier(Response.json({ items: [question, reply], history: "h1", has_more: true })));
    await settle();
    expect(onFirstItemsRead).toHaveBeenCalledOnce();
    expect(onFirstItemsRead.mock.results[0].value).toContainEqual({ from: "agent", text: reply.text });
  });
});

describe("automatic older paging on open", () => {
  const older: Item = { ...question, id: "older#0", seq: 8, text: "An earlier question" };

  async function open(scrollHeight = 200, clientHeight = 800) {
    hub = new SyncHub(chat([older, question, reply]), "a");
    let resolveEarlier!: (response: Response) => void;
    const pageEarlier = vi.fn((_sid: string, _before: string) => new Promise<Response>((resolve) => { resolveEarlier = resolve; }));
    let releaseNextPage!: () => void;
    const nextPage = new Promise<void>((resolve) => { releaseNextPage = resolve; });
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init: RequestInit) => {
      const url = new URL(String(input), location.origin);
      if (!url.pathname.endsWith("/items") || url.searchParams.has("after_seq")) return hub.fetch(input, init);
      const sid = url.pathname.split("/").at(-2)!;
      const before = url.searchParams.get("before_seq");
      if (before) return pageEarlier(sid, before);
      if (sid !== SID) await nextPage;
      return Response.json({ items: [question, reply], history: "h1", has_more: true });
    });
    let top = 0;
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(clientHeight);
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(scrollHeight);
    vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
    vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation((value) => {
      top = Math.max(0, Math.min(value, scrollHeight - clientHeight));
    });
    root = createRoot(host);
    const renderChat = (sid: string) => act(async () => root.render(<ChatView mid={MID} sid={sid} assistant />));
    await renderChat(SID);
    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const releaseEarlier = () => act(async () => resolveEarlier(Response.json({ items: [older], history: "h1", has_more: true })));
    return { pageEarlier, renderChat, scroller, releaseEarlier, releaseNextPage };
  }

  it("waits for the first visible messages to paint before requesting the older page", async () => {
    const { pageEarlier, scroller, releaseEarlier } = await open();
    const messages = [question.text, reply.text];
    expect(shown().map((m) => m.text)).toEqual(messages);
    expect(pageEarlier).not.toHaveBeenCalled();

    act(() => scroller.dispatchEvent(new Event("scroll"))); // the initial pin's scroll event
    act(() => vi.advanceTimersToNextFrame());
    expect(pageEarlier).not.toHaveBeenCalled();
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(pageEarlier.mock.calls).toEqual([[SID, "10"]]);
    expect(shown().map((m) => m.text)).toEqual(messages);

    await releaseEarlier();
    expect(pageEarlier.mock.calls).toEqual([[SID, "10"], [SID, "8"]]);
  });

  it("reads immediately when the user scrolls up before the first paint", async () => {
    const { pageEarlier, scroller, releaseEarlier } = await open(400, 320);
    expect(scroller.scrollTop).toBe(80);
    expect(pageEarlier).not.toHaveBeenCalled();
    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -80, bubbles: true }));
      scroller.scrollTop = 0;
      scroller.dispatchEvent(new Event("scroll"));
    });
    expect(pageEarlier.mock.calls).toEqual([[SID, "10"]]);
    await releaseEarlier();
    expect(pageEarlier.mock.calls).toEqual([[SID, "10"], [SID, "8"]]);
  });

  it.each(["frame", "task"])("cancels the deferred %s when switching conversations", async (stage) => {
    const { pageEarlier, renderChat, releaseNextPage } = await open();
    if (stage === "task") act(() => vi.advanceTimersToNextFrame());
    await renderChat("s2");
    if (stage === "frame") act(() => vi.advanceTimersToNextFrame());
    await act(async () => releaseNextPage());
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(pageEarlier).not.toHaveBeenCalled();

    act(() => vi.advanceTimersToNextFrame());
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(pageEarlier.mock.calls).toEqual([["s2", "10"]]);
  });
});

describe("a cached page before the hub's newest page", () => {
  it("does not say its last turn has no reply, nor offer Retry, while the newest page is on its way", async () => {
    await reload([question, search, found, reply]);
    expect(shown()).toEqual([{ from: "user", text: question.text, state: "shown" }]);
    expect(noReply()).toBe(false);
    expect(retry()).toBeUndefined();

    // the stall ends: the page brings the reply the cache did not have
    await settle(15_000);
    await act(async () => hub.release("/items"));
    await settle();
    expect(shown()).toEqual([{ from: "user", text: question.text, state: "shown" }, { from: "agent", text: reply.text }]);
    expect(noReply()).toBe(false);
    expect(hub.seen.filter((s) => s.post === "messages")).toEqual([]);
  });

  it("still offers Retry once the newest page shows the turn really ended without a reply", async () => {
    await reload([question, search, found]);
    expect(noReply()).toBe(false);
    await act(async () => hub.release("/items"));
    await settle();
    await act(async () => { await vi.dynamicImportSettled(); }); // the note is a lazy chunk
    expect(noReply()).toBe(true);
    expect(retry()).toBeDefined();
  });

  it("folds cached background rounds on cold start before AssistantInfo arrives", async () => {
    const relayed: Item = {
      id: "r1#0", seq: 8, role: "user", kind: "text",
      text: '<persona-context kind="message-source">{"kind":"conversation","conversation_id":"side-1","title":"Release desk"}</persona-context>\nCheck the release notes.',
      ts: "2026-01-02T02:59:00Z",
    };
    const relayedAnswer: Item = { id: "ra1#0", seq: 9, role: "assistant", kind: "text", text: "Checking.", narration: true, ts: "2026-01-02T02:59:10Z" };
    hub = new SyncHub(chat([relayed, relayedAnswer, question, search, found, reply]), "a");
    FakeSocket.hub = hub;
    vi.stubGlobal("fetch", hub.fetch);
    const scope = feedCacheScope()!;
    expect(store.getState().assistant).toBeNull();
    expect(writeFeedCache(scope, { machineID: MID, sessionID: SID, items: [relayed, relayedAnswer, question, reply], hasMore: false, history: "h1" })).toBe(true);
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    expect(store.getState().assistant).toBeNull();
    expect(shown()).toEqual([{ from: "user", text: question.text, state: "shown" }, { from: "agent", text: reply.text }]);
  });
});

describe("reading a cached tail while the newest page arrives", () => {
  const olderQuestion: Item = { ...question, id: "older-q#0", seq: 8, text: "An earlier question" };
  const olderReply: Item = { ...reply, id: "older-a#0", seq: 9, text: "An earlier reply" };
  const updatedReply = { ...reply, text: "You get a monthly credit. Here are the details." };
  const rows = (el: Element) => [...el.querySelectorAll("[data-line]")].map((line) => line.firstElementChild!);

  async function openCachedTail(assistant: boolean, { earlier = [], newer = [], landAt }: { earlier?: Item[]; newer?: Item[]; landAt?: string } = {}) {
    await connectHub([...earlier, olderQuestion, olderReply, question, updatedReply, ...newer]);
    const scope = feedCacheScope()!;
    const cached = { machineID: MID, sessionID: SID, items: [question, reply], hasMore: true, history: "h1" };
    if (assistant) expect(writeFeedCache(scope, cached)).toBe(true);
    else writeMemoryPage(scope, cached);
    hub.hold("/items");
    const fetch = vi.fn(hub.fetch);
    vi.stubGlobal("fetch", fetch);
    const earlierReads = () => fetch.mock.calls.filter(([input]) => String(input).includes("before_seq="));

    // A tall exchange is scrollable on its own. The refresh also grows the reply at the bottom of it.
    const rowHeight = (row: Element) => row.textContent?.includes(updatedReply.text) ? 1620 : 1600;
    const height = (lines: Element[]) => lines.reduce((sum, row) => sum + rowHeight(row), 0);
    const viewport = 480;
    let top = 0;
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (this: HTMLElement) {
      return height(rows(this));
    });
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(viewport);
    vi.spyOn(HTMLElement.prototype, "scrollTop", "get").mockImplementation(() => top);
    vi.spyOn(HTMLElement.prototype, "scrollTop", "set").mockImplementation(function (this: HTMLElement, value) {
      top = Math.max(0, Math.min(value, height(rows(this)) - viewport));
    });
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const scroller = this.closest("[data-chat-scroll]");
      if (scroller === this) return new DOMRect(0, 0, 800, viewport);
      const lines = scroller && rows(scroller);
      const index = lines?.indexOf(this) ?? -1;
      return lines && index >= 0 ? new DOMRect(0, height(lines.slice(0, index)) - top, 800, rowHeight(this)) : new DOMRect();
    });

    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant={assistant} mainCache={assistant ? { scope } : undefined} landAt={landAt} inPage />));
    const scroller = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
    expect(shown().map((m) => m.text)).toEqual([question.text, reply.text]);
    return { scroller, earlierReads };
  }

  it.each(["HTTP page", "WebSocket replay"])("keeps the reading row and offset when the %s prepends an overlapping page", async (source) => {
    const assistant = source === "HTTP page";
    const { scroller, earlierReads } = await openCachedTail(assistant);
    expect(scroller.scrollTop).toBe(1120);
    // Also exercise a first upward scroll before the initial pin's scroll event has been dispatched.
    if (assistant) act(() => scroller.dispatchEvent(new Event("scroll")));

    act(() => {
      scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -60, bubbles: true }));
      scroller.scrollTop -= 60;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const offset = rows(scroller)[0].getBoundingClientRect().top;
    expect(offset).toBe(-1060);
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    expect(earlierReads()).toEqual([]);

    await act(async () => {
      if (assistant) hub.release("/items");
      else hub.push({ type: "items", machine_id: MID, session_id: SID, backlog: true, ...hub.truth.latest(2) });
    });
    await settle();

    expect(shown().map((m) => m.text)).toEqual([olderQuestion.text, olderReply.text, question.text, updatedReply.text]);
    expect(scroller.scrollTop).toBe(2660);
    expect(rows(scroller)[1].getBoundingClientRect().top).toBe(offset);
    act(() => scroller.dispatchEvent(new Event("scroll")));
    expect(host.querySelector("[data-jump-pill]")).not.toBeNull();
    expect(earlierReads()).toEqual([]);
  });

  const keep = (item = olderQuestion) => history.replaceState({ chatPlace: { end: false, line: `seg:${item.id}`, offset: -450 } }, "");
  const button = (key: string) => [...host.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === t(key));
  const returnButton = () => button("chat-chatview.return_to_reading_position");

  it("stays at the latest when HTTP brings in the saved row, then lands on it only if asked", async () => {
    keep();
    const { scroller, earlierReads } = await openCachedTail(true);
    expect(returnButton()).toBeDefined();
    expect(history.state?.chatPlace).toBeUndefined();
    await act(async () => hub.release("/items"));
    await settle(4100);
    expect(scroller.scrollTop).toBe(scroller.scrollHeight - scroller.clientHeight);
    expect(earlierReads()).toEqual([]);

    act(() => returnButton()!.click());
    await settle(1100);
    expect(returnButton()).toBeUndefined();
    expect(rows(scroller)[0].getBoundingClientRect().top).toBe(-450);
  });

  it.each([false, true])("pages earlier when the saved line is outside the newest page (automatic: %s)", async (automatic) => {
    if (automatic) localStorage.setItem("persona.main-chat-return-position", "restore");
    const oldest = { ...olderQuestion, id: "oldest#0", seq: 6, text: "Oldest question" };
    const oldestReply = { ...olderReply, id: "oldest-answer#0", seq: 7 };
    keep(oldest);
    const { scroller, earlierReads } = await openCachedTail(true, { earlier: [oldest, oldestReply] });

    if (!automatic) act(() => returnButton()!.click());
    expect(returnButton()).toBeUndefined();
    await act(async () => hub.release("/items"));
    await settle();
    await settle();
    expect(earlierReads()).toHaveLength(1);
    expect(rows(scroller)[0].textContent).toContain(oldest.text);
    expect(rows(scroller)[0].getBoundingClientRect().top).toBe(-450);
  });

  it.each(["dismiss button", "scrolling further up"])("dismisses the reading position via %s", async (action) => {
    keep();
    const { scroller } = await openCachedTail(true);
    if (action === "dismiss button") {
      act(() => button("chat-chatview.dismiss_reading_position")!.click());
      expect(scroller.scrollTop).toBe(scroller.scrollHeight - scroller.clientHeight);
    } else {
      const scrollUp = (distance: number) => act(() => {
        scroller.dispatchEvent(new WheelEvent("wheel", { deltaY: -distance, bubbles: true }));
        scroller.scrollTop -= distance;
        scroller.dispatchEvent(new Event("scroll"));
      });
      scrollUp(60);
      expect(returnButton()).toBeDefined();
      scrollUp(160);
    }
    expect(returnButton()).toBeUndefined();
    await act(async () => hub.release("/items"));
    await settle();
    expect(returnButton()).toBeUndefined();
  });

  it.each([
    { mode: "latest", forward: false }, { mode: "restore", forward: false }, { mode: "restore", forward: true },
  ])("leaves explicit message links in control in $mode mode (forward: $forward)", async ({ mode, forward }) => {
    const scrollIntoView = vi.spyOn(Element.prototype, "scrollIntoView");
    localStorage.setItem("persona.main-chat-return-position", mode);
    keep();
    if (forward) jumpWhenOpen(MID, SID, question.id);
    const { scroller } = await openCachedTail(true, { landAt: forward ? undefined : question.id });
    await act(async () => { await vi.dynamicImportSettled(); });
    await settle();
    await settle();
    expect(scrollIntoView.mock.contexts.map((element) => (element as HTMLElement).dataset.items)).toContain(question.id);
    await act(async () => hub.release("/items"));
    await settle();

    expect(returnButton()).toBeUndefined();
    expect(rows(scroller)[0].getBoundingClientRect().top).not.toBe(-450);
  });

  it("automatically lands on a kept handoff row when the overlapping page brings it in in restore mode", async () => {
    localStorage.setItem("persona.main-chat-return-position", "restore");
    keep();
    const { scroller } = await openCachedTail(true);
    expect(returnButton()).toBeUndefined();
    await act(async () => hub.release("/items"));
    await settle();

    expect(rows(scroller)[0].textContent).toContain(olderQuestion.text);
    expect(rows(scroller)[0].getBoundingClientRect().top).toBe(-450);
  });

  it("keeps the automatic restore target when the cached row is replaced by a disjoint newest page", async () => {
    localStorage.setItem("persona.main-chat-return-position", "restore");
    keep(question);
    const newer: Item[] = [
      { ...question, seq: 20, id: "new-q#0", text: "A new question" },
      { ...reply, seq: 21, id: "new-a#0", text: "A new reply" },
      { ...question, seq: 22, id: "latest-q#0", text: "The latest question" },
      { ...reply, seq: 23, id: "latest-a#0", text: "The latest reply" },
    ];
    const { scroller, earlierReads } = await openCachedTail(true, { newer });
    const target = () => scroller.querySelector('[data-line="seg:q#0"]')?.firstElementChild;
    expect(target()?.getBoundingClientRect().top).toBe(-450);
    await act(async () => hub.release("/items"));
    await settle();
    await settle();

    expect(earlierReads()).toHaveLength(1);
    expect(target()?.getBoundingClientRect().top).toBe(-450);
    expect(returnButton()).toBeUndefined();
  });
});

describe("cache freshness pill", () => {
  const UPDATED = "2026-01-02T03:04:05Z";

  it("shows a non-blocking updating pill for a stale cached page until the tail read settles", async () => {
    await connectHub([question, search, found, reply]);
    const scope = feedCacheScope()!;
    expect(writeFeedCache(scope, {
      machineID: MID, sessionID: SID, items: [question, reply], hasMore: true, history: "h1", rev: 99, updatedAt: Date.parse(UPDATED),
    })).toBe(true);
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    await settle(100);
    expect(shown().map((m) => m.text)).toEqual([question.text, reply.text]);
    const pill = host.querySelector('[data-testid="chat-cache-updating"]');
    expect(pill).not.toBeNull();
    expect(pill?.getAttribute("role")).toBe("status");
    expect(pill?.textContent).toContain(t("chat-chatview.updating"));
    await act(async () => hub.release("/items"));
    await settle();
    await act(async () => { await vi.dynamicImportSettled(); });
    await settle();
    expect(host.querySelector('[data-testid="chat-cache-updating"]')).toBeNull();
  });

  it("keeps a fresh cached page silent at 0ms", async () => {
    await connectHub([question, reply]);
    const scope = feedCacheScope()!;
    expect(writeFeedCache(scope, {
      machineID: MID, sessionID: SID, items: [question, reply], hasMore: false, history: "h1", rev: 100, updatedAt: Date.parse(UPDATED),
    })).toBe(true);
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    await settle(100);
    expect(shown().map((m) => m.text)).toEqual([question.text, reply.text]);
    expect(host.querySelector('[data-testid="chat-cache-updating"]')).toBeNull();
    await act(async () => hub.release("/items"));
    await settle();
  });
});

describe("cache updating pill stacking", () => {
  const UPDATED = "2026-01-02T03:04:05Z";
  const stalePage = () => {
    const scope = feedCacheScope()!;
    expect(writeFeedCache(scope, {
      machineID: MID, sessionID: SID, items: [question, reply], hasMore: true, history: "h1", rev: 99, updatedAt: Date.parse(UPDATED),
    })).toBe(true);
    return scope;
  };
  const updating = () => host.querySelector('[data-testid="chat-cache-updating"]');
  const expectInStack = (element: Element | null | undefined) => {
    expect(element).not.toBeNull();
    expect(host.querySelector("[data-chat-top-overlays]")?.contains(element!)).toBe(true);
  };
  const expectAbove = (above: Element | null | undefined, below: Element | null | undefined) => {
    expectInStack(above);
    expectInStack(below);
    expect(above!.compareDocumentPosition(below!) & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
  };

  it("stacks alone and below a visible not-live pill", async () => {
    await connectHub([question, search, found, reply]);
    const scope = stalePage();
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    await settle(100);
    expectInStack(updating());
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} refreshError="offline" />));
    await settle();
    expectAbove(host.querySelector('[data-testid="chat-not-live"]'), updating());
    await act(async () => hub.release("/items"));
    await settle();
  });

  it("stacks below the reading-position pill and a visible not-live pill", async () => {
    await connectHub([question, search, found, reply]);
    const scope = stalePage();
    history.replaceState({ chatPlace: { end: false, line: `seg:${question.id}`, offset: -450 } }, "");
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    await settle(100);
    const readingPosition = () => [...host.querySelectorAll("button")].find((button) => button.textContent === t("chat-chatview.return_to_reading_position"));
    expectAbove(readingPosition(), updating());
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} refreshError="offline" />));
    await settle();
    expectAbove(host.querySelector('[data-testid="chat-not-live"]'), readingPosition());
    expectAbove(readingPosition(), updating());
    await act(async () => hub.release("/items"));
    await settle();
  });

  it("stacks below a search return pill and a not-live pill", async () => {
    await connectHub([question, search, found, reply]);
    store.upsertSession({ machine_id: MID, session_id: SID, title: "Chat", cwd: "/w", status: "idle", state: "idle" } as never);
    const scope = stalePage();
    vi.stubGlobal("CSS", { escape: (value: string) => value });
    hub.hold("/items");
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} refreshError="offline" topCenter={<span>Assistant</span>} />));
    await settle(100);
    const trigger = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.search_menu")}"]`)
      ?? host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`)!;
    expect(trigger).not.toBeNull();
    await act(async () => trigger.click());
    await settle();
    const searchItem = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((item) => item.textContent?.includes(t("chat-chatview.search_menu")));
    expect(searchItem).toBeTruthy();
    await act(async () => { searchItem!.click(); await import("./ChatSearch"); });
    await settle();
    const input = document.querySelector<HTMLInputElement>("[data-chat-search] input")!;
    expect(input).not.toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "cloud");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(300); });
    await settle();
    const hit = [...document.querySelectorAll<HTMLButtonElement>("[data-chat-search] button")].find((button) => button.textContent?.includes("cloud credits"));
    expect(hit).toBeTruthy();
    await act(async () => { hit!.click(); await vi.dynamicImportSettled(); });
    await settle();
    expectAbove(host.querySelector("[data-search-return]"), host.querySelector('[data-testid="chat-not-live"]'));
    expectAbove(host.querySelector('[data-testid="chat-not-live"]'), updating());
    await act(async () => hub.release("/items"));
    await settle();
  });
});
