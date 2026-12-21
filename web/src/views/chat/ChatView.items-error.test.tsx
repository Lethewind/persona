// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Item } from "../../lib/types";
import { FakeSocket, SyncHub, type SyncCase } from "./sync/fake-hub";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (q: string) => ({ matches: /pointer: *fine|hover: *hover|prefers-reduced-motion/.test(q), addEventListener() {}, removeEventListener() {} });
  g.CSS = { escape: (value: string) => value };
  Element.prototype.scrollIntoView = () => {};
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("../../lib/panel", async (orig) => ({ ...(await orig<typeof import("../../lib/panel")>()), usePanel: () => null }));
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

const feedState = vi.hoisted(() => ({
  feeds: {} as Record<string, FeedItem[]>,
  listeners: new Set<() => void>(),
  set(sid: string, next: FeedItem[]) {
    feedState.feeds = { ...feedState.feeds, [sid]: next };
    feedState.listeners.forEach((l) => l());
  },
  reset() {
    feedState.feeds = {};
    feedState.listeners.clear();
  },
}));

vi.mock("../../lib/feed", async (orig) => {
  const real = await orig<typeof import("../../lib/feed")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...real,
    loadFeed: async () => {},
    loadToday: async () => {},
    useFeed: <T,>(select: (s: ReturnType<typeof real.getFeedState>) => T): T =>
      useSyncExternalStore(
        (l) => {
          feedState.listeners.add(l);
          return () => feedState.listeners.delete(l);
        },
        () => select({ ...real.getFeedState(), feeds: feedState.feeds }),
        () => select({ ...real.getFeedState(), feeds: feedState.feeds }),
      ),
  };
});

const store = await import("../../lib/store");
const { setToken } = await import("../../lib/api");
const { clearFeedCache, feedCacheScope, writeFeedCache } = await import("../../lib/feed-cache");
const { t } = await import("../../i18n");
const { ChatView } = await import("../shell/chat/ChatView");
const { resetStalePullsForTests } = await import("./useTranscript");
const { loadPages } = await import("../../lib/lazy-page");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const MID = "m-main";
const SID = "main-conv";
const SID_B = "other-conv";
const history: Item[] = [
  { id: "u1#0", seq: 10, role: "user", kind: "text", text: "Summarize this week's work", ts: "2026-11-15T09:00:00Z" },
  { id: "a1#0", seq: 11, role: "assistant", kind: "text", text: "Here is your weekly summary.", ts: "2026-11-15T09:01:00Z" },
];
const feedCards: FeedItem[] = [
  { id: "f-startup", conversation: SID, at: "2026-11-15T08:00:00Z", kind: "notice", body: { text: "Service started" } },
  { id: "f-today", conversation: SID, at: "2026-11-15T09:30:00Z", kind: "notice", body: { text: "Today's overview card" } },
];

const syncCase = (sid = SID): SyncCase => ({
  name: "items-error-retry",
  description: "",
  chat: { machine_id: MID, session_id: sid, assistant: true },
  devices: ["web"],
  start: {
    hub: {
      history: "h1",
      lines: history,
      to_seq: 11,
      interactions: [],
      session: { state: "idle" },
      event_stream: "e1",
      event_seq: 1,
    },
  },
  steps: [],
  end: {},
});

/** SyncHub whose WS subscribe does not auto-send a backlog unless the test explicitly pushes one. */
class FailingItemsHub extends SyncHub {
  override fromPage() {
    // Keep subscribe quiet so HTTP /items failures stay failed until retry or explicit WS push.
  }

  sendBacklog() {
    this.push({ type: "items", machine_id: MID, session_id: SID, backlog: true, ...this.truth.latest(2) });
  }
}

let host: HTMLDivElement;
let root: Root;
let hub: FailingItemsHub;

async function settle(ms = 0) {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 17);
    });
  }
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "requestAnimationFrame", "cancelAnimationFrame"] });
  vi.setSystemTime(new Date("2026-11-15T10:00:00Z"));
  vi.stubGlobal("WebSocket", FakeSocket);
  localStorage.clear();
  setToken("tok");
  clearFeedCache();
  feedState.reset();
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  host.remove();
  store.disconnect();
  store.reset();
  resetStalePullsForTests();
  clearFeedCache();
  feedState.reset();
  FakeSocket.hub = null;
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  localStorage.clear();
});

const banner = () => host.querySelector<HTMLElement>('[data-testid="chat-items-load-error"]');
const retryBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="chat-items-retry"]');
const scroller = () => host.querySelector<HTMLElement>("[data-chat-scroll]");
// A newest-tail read is either the plain first page (`turns=`) or, since #33768, the cached-cursor reconcile
// (`after_seq=<covered>`) used when reopening a conversation that already has a cached page. Older-page reads carry
// `before_seq=` and are not tail failures.
const isNewestPageRead = (url: string, sid = SID) =>
  url.includes(`/sessions/${MID}/${sid}/items?`) &&
  !url.includes("before_seq=") &&
  (url.includes("turns=") || url.includes("after_seq="));

describe("ChatView /items load error visibility and recovery", () => {
  it("shows pinned timeout banner + Retry above scroller even when assistant_feed cards are rendered, and clears on manual Retry", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let mode: "timeout" | "hold" | "ok" = "timeout";
    let releaseHold: (() => void) | undefined;
    let itemsCalls = 0;

    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        itemsCalls++;
        if (mode === "timeout") {
          return new Response(JSON.stringify({ error: "RPC timeout", code: "timeout" }), {
            status: 504,
            headers: { "Content-Type": "application/json" },
          });
        }
        if (mode === "hold") {
          await new Promise<void>((resolve) => { releaseHold = resolve; });
        }
      }
      return hub.fetch(input, init);
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    Object.assign(store.getState(), { assistant: { machine_id: MID, main: SID, conversations: [] } });

    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);

    // Independent assistant_feed cards are visible AND the timeout notice is pinned outside the scroller.
    expect(host.textContent).toContain("Today's overview card");
    expect(host.textContent).toContain("Service started");
    expect(banner()).not.toBeNull();
    expect(scroller()?.contains(banner()!)).toBe(false);
    expect(banner()?.getAttribute("role")).toBe("alert");
    expect(banner()?.getAttribute("data-error-kind")).toBe("timeout");
    expect(banner()?.textContent).toContain(t("chat-chatview.items_load_timeout"));
    expect(banner()?.textContent).toContain(t("chat-chatview.items_auto_retrying"));
    expect(host.querySelector('[data-testid="chat-not-live"]')).toBeNull();

    const btn = retryBtn()!;
    expect(btn).not.toBeNull();
    expect(btn.disabled).toBe(false);
    expect(btn.textContent).toContain(t("chat-chatview.retry"));
    expect(itemsCalls).toBe(1);

    // Click Retry -> enters explicit busy loading state, cancels pending auto-retry timer, then clears on success.
    mode = "hold";
    act(() => btn.click());
    await act(async () => { await Promise.resolve(); });
    expect(itemsCalls).toBe(2);
    expect(retryBtn()?.disabled).toBe(true);
    expect(retryBtn()?.getAttribute("aria-busy")).toBe("true");
    expect(retryBtn()?.textContent).toContain(t("chat-chatview.items_retrying"));
    // Feed cards do not flash away while retrying.
    expect(host.textContent).toContain("Today's overview card");

    mode = "ok";
    await act(async () => { releaseHold?.(); });
    await settle(100);

    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Summarize this week's work");
    expect(host.textContent).toContain("Here is your weekly summary.");
  });

  it("shows pinned error banner when cached messages exist but newest tail page fails (unanchored), and recovers via auto-retry", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let itemsCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        itemsCalls++;
        if (itemsCalls === 1) {
          return new Response(JSON.stringify({ error: "temporary backend error", code: "internal" }), {
            status: 500,
            headers: { "Content-Type": "application/json" },
          });
        }
      }
      return hub.fetch(input, init);
    });

    store.connect();
    await settle();
    const scope = feedCacheScope()!;
    expect(writeFeedCache(scope, {
      machineID: MID,
      sessionID: SID,
      items: [{ id: "cached#0", seq: 1, role: "assistant", kind: "text", text: "Older cached reply", ts: "2026-11-15T08:30:00Z" }],
      hasMore: true,
      history: "h1",
    })).toBe(true);

    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant mainCache={{ scope }} />));
    await settle(100);

    // Cached message stays on screen while pinned banner warns that newest tail failed to load (no duplicate NotLivePill).
    expect(host.textContent).toContain("Older cached reply");
    expect(banner()).not.toBeNull();
    expect(banner()?.getAttribute("data-error-kind")).toBe("failed");
    expect(banner()?.textContent).toContain(t("chat-chatview.items_load_failed"));
    expect(host.querySelector('[data-testid="chat-not-live"]')).toBeNull();

    // Auto-retry fires at 2s and clears banner once anchored.
    await settle(2_000);
    expect(itemsCalls).toBe(2);
    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Here is your weekly summary.");
  });

  it("clears the banner immediately when a live WebSocket event supplies items or when switching conversations", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let failSidA = true;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (failSidA && isNewestPageRead(url, SID)) {
        return new Response(JSON.stringify({ error: "RPC timeout", code: "timeout" }), {
          status: 504,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (isNewestPageRead(url, SID_B)) {
        return new Response(JSON.stringify({ items: [{ id: "b1", seq: 1, role: "assistant", kind: "text", text: "Conversation B reply", ts: "2026-11-15T09:50:00Z" }], history: "hb", to_seq: 1, has_more: false }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return hub.fetch(input, init);
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);
    expect(banner()).not.toBeNull();

    // Live WS replay clears the error banner immediately.
    await act(async () => {
      hub.sendBacklog();
    });
    await settle(50);
    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Here is your weekly summary.");

    // Trigger another failed reload then switch to another conversation -> banner disappears with no leaked error.
    await act(async () => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);
    expect(banner()).not.toBeNull();

    await act(async () => root.render(<ChatView mid={MID} sid={SID_B} assistant />));
    await settle(100);
    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Conversation B reply");
  });

  it("keeps the error banner visible and hides 'Start of chat' when an incremental WS push arrives before initial /items is anchored", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        return new Response(JSON.stringify({ error: "RPC timeout", code: "timeout" }), {
          status: 504,
          headers: { "Content-Type": "application/json" },
        });
      }
      return hub.fetch(input, init);
    });

    store.connect();
    await settle();
    root = createRoot(host);
    // Test on a non-assistant chat too so the "Start of chat" label is directly exercised.
    await act(async () => root.render(<ChatView mid={MID} sid={SID} />));
    await settle(100);
    expect(banner()).not.toBeNull();

    // A single incremental WS push (has_more omitted, mid-stream seq 201) arrives while history is unanchored.
    await act(async () => {
      hub.push({
        type: "items",
        machine_id: MID,
        session_id: SID,
        history: "h1",
        from_seq: 200,
        to_seq: 201,
        items: [{ id: "live-201", seq: 201, role: "assistant", kind: "text", text: "Live incremental reply", ts: "2026-11-15T09:59:00Z" }],
      });
    });
    await settle(50);

    expect(host.textContent).toContain("Live incremental reply");
    expect(banner()).not.toBeNull();
    expect(host.textContent).not.toContain(t("chat-chatview.chat_start"));

    // Once an authoritative backlog replay (has_more defined, non-fallback) anchors the tail, the banner clears.
    await act(async () => {
      hub.sendBacklog();
    });
    await settle(50);
    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Here is your weekly summary.");
  });

  it("shows unavailable notice without auto-retry on 404/401 errors", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let itemsCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        itemsCalls++;
        return new Response(JSON.stringify({ error: "Not found", code: "not_found", reason: "no_transcript" }), {
          status: 404,
          headers: { "Content-Type": "application/json" },
        });
      }
      return hub.fetch(input, init);
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);

    expect(banner()).not.toBeNull();
    expect(banner()?.getAttribute("data-error-kind")).toBe("unavailable");
    expect(banner()?.textContent).toContain(t("chat-chatview.items_load_unavailable"));
    expect(host.querySelector('[data-testid="chat-items-auto-retry"]')).toBeNull();
    expect(retryBtn()).not.toBeNull();

    await settle(20_000);
    expect(itemsCalls).toBe(1);
  });

  // #28383: a first page that failed left the page blank under the notice (it read as broken on a phone): the middle
  // says what still works, with a Retry within a thumb's reach, and no "start a new conversation" state.
  it("says in the middle of a blank page what still works, with a Retry there", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let itemsCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        itemsCalls++;
        return new Response(JSON.stringify({ error: "Persona can't find the record of this conversation on the computer it's on.",
          code: "not_found", reason: "no_transcript" }), { status: 404, headers: { "Content-Type": "application/json" } });
      }
      return hub.fetch(input, init);
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);

    const hint = host.querySelector<HTMLElement>('[data-testid="chat-items-load-hint"]');
    expect(banner()).not.toBeNull();
    expect(hint).not.toBeNull();
    expect(hint?.textContent).toContain(t("chat-chatview.items_load_hint_compose"));
    expect(host.textContent).not.toContain(t("chat-emptystate.new_chat"));

    const inline = host.querySelector<HTMLButtonElement>('[data-testid="chat-items-retry-inline"]');
    expect(inline).not.toBeNull();
    await act(async () => inline!.click());
    await settle(100);
    expect(itemsCalls).toBe(2);
  });

  // #35788: a read of a computer that is being updated answers 503 node_updating. The chat says the computer is
  // updating, not that its history failed, and reads again once the machine list shows the update over.
  it("says the computer is updating instead of an error, and reads again when the update ends", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let updating = true;
    let itemsCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        itemsCalls++;
        if (updating) {
          return new Response(JSON.stringify({ error: "This computer is updating Persona. Try again in a moment.", code: "node_updating",
            retryable: true, delivered: "none", user_message: "Hub machine is updating Persona. Try again in a moment." }), {
            status: 503,
            headers: { "Content-Type": "application/json" },
          });
        }
      }
      return hub.fetch(input, init);
    });
    const machines = (update: object) => act(async () => {
      hub.push({ type: "machines", machines: [{ id: MID, name: "Hub machine", online: true, ...update }] });
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    await machines({ deploying: true, deploy_phase: "transferring" });
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);

    expect(banner()?.getAttribute("data-error-kind")).toBe("updating");
    expect(banner()?.getAttribute("role")).toBe("status");
    expect(banner()?.textContent).toContain(t("chat-itemsupdatingnotice.title"));
    expect(banner()?.textContent).toContain(t("chat-itemsupdatingnotice.detail"));
    expect(banner()?.textContent).not.toContain("HTTP 503");
    expect(host.querySelector('[data-testid="chat-items-auto-retry"]')).toBeNull();
    expect(host.querySelector('[data-testid="chat-items-load-hint"]')?.textContent).toContain(t("chat-itemsupdatingnotice.hint"));
    const calls = itemsCalls;

    updating = false;
    await machines({});
    await settle(100);
    expect(itemsCalls).toBe(calls + 1);
    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Here is your weekly summary.");
  });

  // #35788, what "comes back by itself" really is: the newest page refused with node_updating is read again 3 times
  // (2 s, 5 s, 10 s), then not until the machine list shows the update over, once; a read that then fails (the computer
  // offline) is an ordinary failure with its own 3 tries, and then it stops. Nothing retries until it succeeds, so the
  // notice asks for a Retry once the update finishes instead of promising the chat back.
  it("reads a page refused while updating 3 times, once more when the update ends, and then stops", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let answer: "updating" | "offline" = "updating";
    let itemsCalls = 0;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        itemsCalls++;
        const body = answer === "updating"
          ? { error: "This computer is updating Persona. Try again in a moment.", code: "node_updating", retryable: true, delivered: "none" }
          : { error: "This computer is offline.", code: "node_unreachable", retryable: true, delivered: "none" };
        return new Response(JSON.stringify(body), { status: 503, headers: { "Content-Type": "application/json" } });
      }
      return hub.fetch(input, init);
    });
    const machines = (update: object) => act(async () => {
      hub.push({ type: "machines", machines: [{ id: MID, name: "Hub machine", online: true, ...update }] });
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    await machines({ deploying: true, deploy_phase: "restarting" });
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);
    expect(itemsCalls).toBe(1);
    expect(banner()?.getAttribute("data-error-kind")).toBe("updating");
    await settle(2_000);
    expect(itemsCalls).toBe(2);
    await settle(5_000);
    expect(itemsCalls).toBe(3);
    await settle(10_000);
    expect(itemsCalls).toBe(4);
    await settle(5 * 60_000); // the update goes on: no more reads meanwhile
    expect(itemsCalls).toBe(4);
    expect(banner()?.getAttribute("data-error-kind")).toBe("updating");

    answer = "offline";
    await machines({ online: false });
    await settle(100);
    expect(itemsCalls).toBe(5); // the one read when the update ends
    expect(banner()?.getAttribute("data-error-kind")).toBe("failed");
    await settle(2_000);
    await settle(5_000);
    await settle(10_000);
    expect(itemsCalls).toBe(8);
    await settle(5 * 60_000);
    expect(itemsCalls).toBe(8); // and then it stops
    expect(retryBtn()?.disabled).toBe(false);
  });

  // Only the hub says a computer is updating (node_updating). A read that times out while the machine list shows an
  // update (waiting for idle, say, when reads go on as usual) is an ordinary timeout.
  it("keeps a timeout during an update an ordinary timeout", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (isNewestPageRead(url)) {
        return new Response(JSON.stringify({ error: "The request timed out.", code: "timeout" }), {
          status: 502,
          headers: { "Content-Type": "application/json" },
        });
      }
      return hub.fetch(input, init);
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    await act(async () => {
      hub.push({ type: "machines", machines: [{ id: MID, name: "Hub machine", online: true, deploying: true, deploy_phase: "waiting_idle" }] });
    });
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);
    expect(banner()?.getAttribute("data-error-kind")).toBe("timeout");
    expect(banner()?.textContent).toContain(t("chat-chatview.items_load_timeout"));
  });

  it("stops bounded auto-retry after 3 attempts and keeps manual Retry available", async () => {
    hub = new FailingItemsHub(syncCase(), "web");
    FakeSocket.hub = hub;
    let itemsCalls = 0;
    let fail = true;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const isPageRead = isNewestPageRead(url);
      if (isPageRead) itemsCalls++;
      if (fail && isPageRead) {
        return new Response(JSON.stringify({ error: "RPC timeout", code: "timeout" }), {
          status: 504,
          headers: { "Content-Type": "application/json" },
        });
      }
      return hub.fetch(input, init);
    });

    feedState.set(SID, feedCards);
    store.connect();
    await settle();
    root = createRoot(host);
    await act(async () => root.render(<ChatView mid={MID} sid={SID} assistant />));
    await settle(100);

    expect(itemsCalls).toBe(1);
    expect(host.querySelector('[data-testid="chat-items-auto-retry"]')).not.toBeNull();

    // 2s + 5s + 10s = 3 automatic retries, then stops.
    await settle(2_000);
    expect(itemsCalls).toBe(2);
    await settle(5_000);
    expect(itemsCalls).toBe(3);
    await settle(10_000);
    expect(itemsCalls).toBe(4);
    expect(host.querySelector('[data-testid="chat-items-auto-retry"]')).toBeNull();

    await settle(60_000);
    expect(itemsCalls).toBe(4);
    expect(banner()).not.toBeNull();
    expect(retryBtn()?.disabled).toBe(false);

    // Manual retry still recovers after automatic retries are exhausted.
    fail = false;
    act(() => retryBtn()!.click());
    await settle(100);
    expect(itemsCalls).toBe(5);
    expect(banner()).toBeNull();
    expect(host.textContent).toContain("Here is your weekly summary.");
  });
});
