// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, HubTimeoutError, HubUnreachableError, READ_TIMEOUT_MS } from "../../lib/api";
import { clearFeedCache, feedCacheScope, writeFeedCache } from "../../lib/feed-cache";
import { deferMainRestCatalog, openFirstScreenGate } from "../../lib/first-screen-gate";
import { markConversationDeleted, type ItemsEvent, type listenSession } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import {
  classifyItemsError,
  ITEMS_AUTO_RETRY_DELAYS_MS,
  resetStalePullsForTests,
  useTranscript,
  type Transcript,
} from "./useTranscript";

interface PendingCall {
  path: string;
  signal?: AbortSignal;
  resolve: (page: ItemsPage) => void;
  reject: (err: unknown) => void;
}

const calls: PendingCall[] = [];
const sent: Record<string, unknown>[] = [];
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
const activeListeners = new Set<Listener>();
let autoHandler: ((path: string, signal?: AbortSignal) => Promise<ItemsPage>) | null = null;

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn((path: string, init?: { signal?: AbortSignal }) => {
    // The store re-reads the to-do list whenever the tab comes back (#24205); that read is not the transcript's, so it
    // never reaches the handlers that count the transcript's attempts.
    if (path === "/todos") return new Promise<never>(() => {});
    if (autoHandler) return autoHandler(path, init?.signal);
    return new Promise<ItemsPage>((resolve, reject) => {
      const entry: PendingCall = { path, signal: init?.signal, resolve, reject };
      calls.push(entry);
      init?.signal?.addEventListener(
        "abort",
        () => reject(new DOMException("aborted", "AbortError")),
        { once: true },
      );
    });
  }),
}));

vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  send: vi.fn((msg: Record<string, unknown>) => {
    sent.push(msg);
  }),
  listenSession: (_mid: string, _sid: string, l: Listener) => {
    listener = l;
    activeListeners.add(l);
    return () => {
      activeListeners.delete(l);
      if (listener === l) listener = [...activeListeners].at(-1);
    };
  },
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (id: string, seq: number, text = id): Item => ({
  id,
  seq,
  role: "assistant",
  kind: "text",
  text,
  ts: "2026-11-15T10:00:00Z",
});

let tr: Transcript;
let root: Root;
let host: HTMLDivElement;
let visibility: DocumentVisibilityState = "visible";
let hiddenFlag = false;
let onlineFlag = true;

function Probe({ mid = "m1", sid = "s1", cacheScope, onFirstItemsRead }: { mid?: string; sid?: string; cacheScope?: string; onFirstItemsRead?: () => void }) {
  tr = useTranscript(mid, sid, {
    assistant: true,
    cache: cacheScope ? { scope: cacheScope } : undefined,
    onFirstItemsRead,
  });
  return null;
}

const flush = () => act(async () => { await Promise.resolve(); });

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-11-15T10:05:00Z"));
  calls.length = 0;
  sent.length = 0;
  autoHandler = null;
  listener = undefined;
  activeListeners.clear();
  visibility = "visible";
  hiddenFlag = false;
  onlineFlag = true;
  localStorage.clear();
  clearFeedCache();
  resetStalePullsForTests();
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hiddenFlag);
  vi.spyOn(navigator, "onLine", "get").mockImplementation(() => onlineFlag);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  clearFeedCache();
  resetStalePullsForTests();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

it.each(["empty", "failure", "refusal"])("signals the first items read once on %s", async (result) => {
  const onFirstItemsRead = vi.fn(openFirstScreenGate);
  const ready = vi.fn();
  void deferMainRestCatalog()!.then(ready);
  localStorage.setItem("persona.token", "tok");
  const scope = feedCacheScope()!;
  expect(writeFeedCache(scope, { machineID: "m1", sessionID: "s1", items: [item("cached", 1)], hasMore: true, history: "h1" })).toBe(true);
  act(() => root.render(<Probe cacheScope={scope} onFirstItemsRead={onFirstItemsRead} />));
  expect(onFirstItemsRead).not.toHaveBeenCalled();
  expect(ready).not.toHaveBeenCalled();

  await act(async () => {
    if (result === "failure") calls[0].reject(new HubTimeoutError());
    else if (result === "refusal") calls[0].reject(new ApiError(409, "not loaded", { code: "not_loaded" }));
    else calls[0].resolve({ items: [], has_more: true });
  });
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
  expect(ready).toHaveBeenCalledOnce();

  act(() => tr.reload());
  await act(async () => calls[1].resolve({ items: [], has_more: false }));
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
});

const fold: Item = { id: "work", seq: 20, role: "assistant", kind: "fold", fold: { items: 1, tools: 1, thoughts: 0, through_seq: 20 } };

it.each([false, true])("signals when folded history runs out (earlier page: %s)", async (hasMore) => {
  const onFirstItemsRead = vi.fn();
  act(() => root.render(<Probe onFirstItemsRead={onFirstItemsRead} />));
  await act(async () => calls.shift()!.resolve({ items: [fold], has_more: hasMore }));
  if (hasMore) {
    expect(onFirstItemsRead).not.toHaveBeenCalled();
    act(() => { void tr.loadEarlier(); });
    await act(async () => calls.shift()!.resolve({ items: [], has_more: false }));
  }
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
});

it("signals when a stale reply leaves history that cannot be paged", async () => {
  const onFirstItemsRead = vi.fn();
  act(() => root.render(<Probe onFirstItemsRead={onFirstItemsRead} />));
  await act(async () => calls.shift()!.resolve({ items: [fold], history: "h1", has_more: true, clear_floor_seq: 19 }));
  expect(onFirstItemsRead).not.toHaveBeenCalled();
  act(() => tr.reload());
  await act(async () => calls.shift()!.resolve({ items: [item("before-clear", 10)], history: "h0", has_more: true }));
  expect(tr.items).toEqual([fold]);
  expect(tr.hasMore).toBe(true);
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
});

it.each(["failure", "refusal", "stale fallback"])("signals on earlier page %s", async (result) => {
  const onFirstItemsRead = vi.fn();
  act(() => root.render(<Probe onFirstItemsRead={onFirstItemsRead} />));
  await act(async () => calls.shift()!.resolve({ items: [fold], history: "h1", has_more: true }));
  expect(onFirstItemsRead).not.toHaveBeenCalled();
  act(() => { void tr.loadEarlier(); });
  expect(calls[0].path).toContain("before_seq=20");
  expect(onFirstItemsRead).not.toHaveBeenCalled();
  await act(async () => {
    if (result === "failure") calls.shift()!.reject(new HubTimeoutError());
    else if (result === "refusal") calls.shift()!.reject(new ApiError(409, "not loaded", { code: "not_loaded" }));
    else calls.shift()!.resolve({ items: [], history: "h0", has_more: true, fallback: true });
  });
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
});

it("releases the catalog after rendering the first items, even when the page reports twice", async () => {
  const onFirstItemsRead = vi.fn(openFirstScreenGate);
  const ready = vi.fn();
  void deferMainRestCatalog()!.then(ready);
  act(() => root.render(<Probe onFirstItemsRead={onFirstItemsRead} />));
  await act(async () => calls.shift()!.resolve({ items: [item("one", 1)], has_more: true }));
  expect(ready).not.toHaveBeenCalled();
  const show = tr.onFirstVisibleItems!;
  await act(async () => { show(); show(); });
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
  expect(ready).toHaveBeenCalledOnce();
});

it("ignores a previous conversation's rendered page and aborted earlier read", async () => {
  const first = vi.fn();
  const second = vi.fn();
  act(() => root.render(<Probe onFirstItemsRead={first} />));
  await act(async () => calls.shift()!.resolve({ items: [fold], has_more: true }));
  const show = tr.onFirstVisibleItems!;
  act(() => { void tr.loadEarlier(); });
  const earlier = calls.shift()!;
  act(() => root.render(<Probe sid="next" onFirstItemsRead={second} />));
  expect(earlier.signal?.aborted).toBe(true);
  await act(async () => show());
  expect(first).not.toHaveBeenCalled();
  expect(second).not.toHaveBeenCalled();
  await act(async () => calls.shift()!.resolve({ items: [], has_more: false }));
  expect(second).toHaveBeenCalledOnce();
});

it("waits for a current items read when the initial request is superseded", async () => {
  const onFirstItemsRead = vi.fn();
  act(() => root.render(<Probe onFirstItemsRead={onFirstItemsRead} />));
  await act(async () => { void tr.reload(); });
  expect(calls[0].signal?.aborted).toBe(true);
  expect(onFirstItemsRead).not.toHaveBeenCalled();

  await act(async () => calls[1].resolve({ items: [], has_more: false }));
  expect(onFirstItemsRead).toHaveBeenCalledOnce();
});

describe("classifyItemsError", () => {
  it("distinguishes timeout, retryable server/network errors, and non-retryable 4xx/program errors", () => {
    expect(classifyItemsError(new HubTimeoutError())).toEqual({ kind: "timeout", retryable: true });
    expect(classifyItemsError(new ApiError(504, "RPC timeout", { code: "timeout" }))).toEqual({ kind: "timeout", retryable: true });
    expect(classifyItemsError(new ApiError(408, "Request Timeout", {}))).toEqual({ kind: "timeout", retryable: true });
    expect(classifyItemsError(new ApiError(500, "Internal", { code: "internal" }))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new ApiError(502, "Bad Gateway", {}))).toEqual({ kind: "failed", retryable: true });
    // #35788: the hub refused the read while the computer is being updated.
    expect(classifyItemsError(new ApiError(503, "This computer is updating Persona.", { code: "node_updating" }))).toEqual({ kind: "updating", retryable: true });
    expect(classifyItemsError(new ApiError(503, "Unavailable", {}))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new ApiError(429, "Rate limit", {}))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new HubUnreachableError(new TypeError("Failed to fetch")))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new TypeError("Failed to fetch"))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new TypeError("Load failed"))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new TypeError("NetworkError when attempting to fetch resource."))).toEqual({ kind: "failed", retryable: true });
    expect(classifyItemsError(new Error("request timed out"))).toEqual({ kind: "timeout", retryable: true });

    expect(classifyItemsError(new ApiError(401, "Unauthorized", { code: "unauthorized" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new ApiError(403, "Forbidden", { code: "forbidden" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new ApiError(404, "Not found", { code: "not_found" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new ApiError(409, "Runtime away", { code: "runtime_away" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new ApiError(409, "Not loaded", { code: "not_loaded" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new ApiError(409, "Agent stopped", { code: "agent_stopped" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new ApiError(503, "Assistant offline", { code: "assistant_offline" }))).toEqual({ kind: "unavailable", retryable: false });
    expect(classifyItemsError(new TypeError("Cannot read properties of undefined"))).toEqual({ kind: "failed", retryable: false });
    expect(classifyItemsError(new Error("unexpected client error"))).toEqual({ kind: "failed", retryable: false });
    expect(classifyItemsError(new DOMException("aborted", "AbortError"))).toEqual({ kind: "failed", retryable: false });
  });
});

describe("useTranscript bounded auto-retry", () => {
  it("retries failed initial /items with 2s -> 5s -> 10s backoff, stops after 3 retries, and clears state on success", async () => {
    let attempts = 0;
    const requestedAt: number[] = [];
    autoHandler = async () => {
      attempts++;
      requestedAt.push(Date.now());
      throw new ApiError(504, "RPC timeout", { code: "timeout" });
    };

    const start = Date.now();
    act(() => root.render(<Probe sid="bounded-backoff" />));
    await flush();

    expect(attempts).toBe(1);
    expect(tr.pageError).toBeTruthy();
    expect(tr.pageErrorKind).toBe("timeout");
    expect(tr.anchored).toBe(false);
    expect(tr.autoRetryPending).toBe(true);
    expect(tr.retrying).toBe(false);

    for (let i = 0; i < ITEMS_AUTO_RETRY_DELAYS_MS.length; i++) {
      const wait = ITEMS_AUTO_RETRY_DELAYS_MS[i];
      await act(async () => { await vi.advanceTimersByTimeAsync(wait - 1); });
      expect(attempts).toBe(i + 1);
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      expect(attempts).toBe(i + 2);
    }

    // Backoff budget is exhausted after 3 automatic retries: no infinite retries.
    expect(attempts).toBe(4);
    expect(tr.autoRetryPending).toBe(false);
    expect(tr.retrying).toBe(false);
    expect(requestedAt.map((ts) => ts - start)).toEqual([0, 2_000, 7_000, 17_000]);

    await act(async () => { await vi.advanceTimersByTimeAsync(120_000); });
    expect(attempts).toBe(4);
  });

  it("recovers automatically on retry and clears error + retry flags", async () => {
    let attempts = 0;
    autoHandler = async () => {
      attempts++;
      if (attempts < 3) throw new HubTimeoutError();
      return { items: [item("m1", 10, "Recovered message")], history: "h1", to_seq: 10, has_more: false };
    };

    act(() => root.render(<Probe sid="auto-recover" />));
    await flush();
    expect(attempts).toBe(1);
    expect(tr.pageErrorKind).toBe("timeout");
    expect(tr.autoRetryPending).toBe(true);

    // Retry #1 at 2s fails, retry #2 at +5s succeeds.
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(attempts).toBe(2);
    expect(tr.pageError).toBeTruthy();
    expect(tr.autoRetryPending).toBe(true);

    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(attempts).toBe(3);
    expect(tr.items.map((x) => x.text)).toEqual(["Recovered message"]);
    expect(tr.error).toBe("");
    expect(tr.pageError).toBe("");
    expect(tr.pageErrorKind).toBeUndefined();
    expect(tr.anchored).toBe(true);
    expect(tr.autoRetryPending).toBe(false);
    expect(tr.retrying).toBe(false);

    // No further automatic retries after recovery.
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(attempts).toBe(3);
  });

  it("auto-retries when cached items are present but newest tail page fails (unanchored)", async () => {
    localStorage.setItem("persona.token", "tok");
    const scope = feedCacheScope()!;
    writeFeedCache(scope, {
      machineID: "m1",
      sessionID: "cached-tail",
      items: [item("cached-1", 1, "Cached message")],
      hasMore: true,
      history: "h1",
    });

    let attempts = 0;
    autoHandler = async () => {
      attempts++;
      if (attempts === 1) throw new ApiError(504, "RPC timeout", { code: "timeout" });
      return { items: [item("cached-1", 1, "Cached message"), item("fresh-2", 2, "Newest message")], history: "h1", to_seq: 2, has_more: true };
    };

    act(() => root.render(<Probe sid="cached-tail" cacheScope={scope} />));
    await flush();

    expect(tr.items.map((x) => x.id)).toEqual(["cached-1"]);
    expect(tr.anchored).toBe(false);
    expect(tr.pageErrorKind).toBe("timeout");
    expect(tr.autoRetryPending).toBe(true);

    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(attempts).toBe(2);
    expect(tr.anchored).toBe(true);
    expect(tr.pageError).toBe("");
    expect(tr.items.map((x) => x.id)).toEqual(["cached-1", "fresh-2"]);
  });

  it.each([
    [401, "unauthorized"],
    [403, "forbidden"],
    [404, "not_found"],
    [409, "runtime_away"],
  ])("does not blindly auto-retry non-transient HTTP %i (%s) errors", async (status, code) => {
    let attempts = 0;
    autoHandler = async () => {
      attempts++;
      throw new ApiError(status, `HTTP ${status}`, { code });
    };

    act(() => root.render(<Probe sid={`non-retry-${status}`} />));
    await flush();

    expect(attempts).toBe(1);
    expect(tr.pageError).toBeTruthy();
    expect(tr.pageErrorKind).toBe("unavailable");
    expect(tr.autoRetryPending).toBe(false);
    expect(tr.retrying).toBe(false);

    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(attempts).toBe(1);

    // Visibility / online transitions must not retry non-retryable 4xx errors either.
    visibility = "hidden";
    hiddenFlag = true;
    act(() => document.dispatchEvent(new Event("visibilitychange")));
    visibility = "visible";
    hiddenFlag = false;
    act(() => document.dispatchEvent(new Event("visibilitychange")));
    act(() => window.dispatchEvent(new Event("online")));
    await flush();
    expect(attempts).toBe(1);
  });

  it("cancels pending timer on manual reload and aborts in-flight auto-retry", async () => {
    act(() => root.render(<Probe sid="manual-cancels-auto" />));
    expect(calls).toHaveLength(1);

    await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    expect(tr.autoRetryPending).toBe(true);

    // Start auto-retry #1 at 2s and hold it open.
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(calls).toHaveLength(1);
    const autoCall = calls[0];
    expect(tr.retrying).toBe(true);

    // Manual reload aborts the in-flight auto-retry and runs a fresh request.
    act(() => tr.reload());
    expect(autoCall.signal?.aborted).toBe(true);
    expect(tr.retrying).toBe(false);
    expect(tr.reloading).toBe(true);
    expect(calls).toHaveLength(2);

    const manualCall = calls[1];
    await act(async () => {
      manualCall.resolve({ items: [item("ok", 1, "Manual OK")], history: "h1", to_seq: 1, has_more: false });
    });
    expect(tr.reloading).toBe(false);
    expect(tr.pageError).toBe("");
    expect(tr.anchored).toBe(true);
    expect(tr.items.map((x) => x.text)).toEqual(["Manual OK"]);

    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toHaveLength(2);
  });

  it("clears error, anchors, and cancels auto-retry only on an authoritative WS replay (has_more defined, non-fallback)", async () => {
    act(() => root.render(<Probe sid="ws-authoritative-replay" />));
    await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    expect(tr.pageError).toBeTruthy();
    expect(tr.anchored).toBe(false);
    expect(tr.autoRetryPending).toBe(true);

    // Advance to 2s so auto-retry #1 is in flight.
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(calls).toHaveLength(1);
    const inFlightAuto = calls[0];
    expect(tr.retrying).toBe(true);

    // An authoritative WebSocket replay (has_more defined, not fallback) anchors the tail and aborts auto-retry.
    act(() => {
      listener?.items?.({
        machine_id: "m1",
        session_id: "ws-authoritative-replay",
        items: [item("replay-10", 10, "Authoritative replay")],
        history: "h1",
        has_more: true,
        to_seq: 10,
      } as ItemsEvent);
    });
    await flush();

    expect(inFlightAuto.signal?.aborted).toBe(true);
    expect(tr.anchored).toBe(true);
    expect(tr.error).toBe("");
    expect(tr.pageError).toBe("");
    expect(tr.retrying).toBe(false);
    expect(tr.autoRetryPending).toBe(false);
    expect(tr.items.map((x) => x.text)).toEqual(["Authoritative replay"]);
    expect(listener?.watchCursor?.()).toBe(10);

    // No subsequent retries fire.
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toHaveLength(1);
  });

  it("keeps pageError, unanchored state, covered=0, and auto-retry running when a single incremental WS push arrives before anchoring", async () => {
    act(() => root.render(<Probe sid="ws-incremental-unanchored" />));
    await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    expect(tr.pageError).toBeTruthy();
    expect(tr.anchored).toBe(false);
    expect(tr.autoRetryPending).toBe(true);

    // A single incremental WS push (has_more undefined, mid-stream seq 201) renders live without masking missing history.
    act(() => {
      listener?.items?.({
        machine_id: "m1",
        session_id: "ws-incremental-unanchored",
        items: [item("live-201", 201, "Single live event")],
        history: "h1",
        from_seq: 200,
        to_seq: 201,
      } as ItemsEvent);
    });
    await flush();

    expect(tr.items.map((x) => x.text)).toEqual(["Single live event"]);
    expect(tr.anchored).toBe(false);
    expect(tr.pageError).toBeTruthy();
    expect(tr.pageErrorKind).toBe("timeout");
    expect(tr.autoRetryPending).toBe(true);
    // covered.current must NOT jump to 201 (which would skip seq 1..200 on subscribe).
    expect(listener?.watchCursor?.()).toBe(0);

    // A degraded fallback WS replay (fallback: true) also must not clear pageError or abort auto-retry.
    act(() => {
      listener?.items?.({
        machine_id: "m1",
        session_id: "ws-incremental-unanchored",
        items: [],
        history: "h1",
        has_more: true,
        fallback: true,
        to_seq: 0,
      } as ItemsEvent);
    });
    await flush();
    expect(tr.anchored).toBe(false);
    expect(tr.pageError).toBeTruthy();
    expect(tr.autoRetryPending).toBe(true);

    // The scheduled 2s auto-retry still fires and anchors the full tail.
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(calls).toHaveLength(1);
    await act(async () => {
      calls.shift()!.resolve({
        items: [item("hist-200", 200, "History 200"), item("live-201", 201, "Single live event")],
        history: "h1",
        to_seq: 201,
        has_more: true,
      });
    });
    expect(tr.anchored).toBe(true);
    expect(tr.pageError).toBe("");
    expect(tr.items.map((x) => x.seq)).toEqual([200, 201]);
  });

  it("resubscribes after WS reconnect occurs while an auto-retry or online recovery read is in flight", async () => {
    // Case A: cached history matches retry response (same history token) -> subscribe must still be sent after reconnect.
    localStorage.setItem("persona.token", "tok");
    const scope = feedCacheScope()!;
    writeFeedCache(scope, {
      machineID: "m1",
      sessionID: "reconn-same-history",
      items: [item("c1", 1, "Cached")],
      hasMore: true,
      history: "h1",
    });

    act(() => root.render(<Probe sid="reconn-same-history" cacheScope={scope} />));
    await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    const subscribesBefore = sent.filter((m) => m.type === "subscribe").length;
    expect(subscribesBefore).toBe(1);

    // Auto-retry #1 enters in-flight (ready === false, subscribed === true).
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(calls).toHaveLength(1);
    const retryCall = calls.shift()!;

    // WS reconnects while auto-retry is in flight.
    act(() => { listener?.reconnected?.(); });
    expect(sent.filter((m) => m.type === "subscribe")).toHaveLength(subscribesBefore);

    // Retry succeeds with the same history "h1" -> pendingResubscribe triggers subscribe().
    await act(async () => {
      retryCall.resolve({ items: [item("c1", 1, "Cached"), item("n2", 2, "Fresh")], history: "h1", to_seq: 2, has_more: true });
    });
    const afterSuccess = sent.filter((m) => m.type === "subscribe");
    expect(afterSuccess).toHaveLength(subscribesBefore + 1);
    expect(afterSuccess.at(-1)?.since_seq).toBe(2);

    // Case B: reconnect while an online recovery read is in flight AND that read fails again -> still resubscribes!
    act(() => root.render(<Probe sid="reconn-fail-again" />));
    await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    for (const wait of ITEMS_AUTO_RETRY_DELAYS_MS) {
      await act(async () => { await vi.advanceTimersByTimeAsync(wait); });
      await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    }
    const subBeforeOnline = sent.filter((m) => m.type === "subscribe" && m.session_id === "reconn-fail-again").length;
    expect(subBeforeOnline).toBe(1);

    // Trigger post-budget online recovery read and fire WS reconnect while it is in flight.
    act(() => window.dispatchEvent(new Event("online")));
    expect(calls).toHaveLength(1);
    const onlineCall = calls.shift()!;
    act(() => { listener?.reconnected?.(); });

    await act(async () => { onlineCall.reject(new HubTimeoutError()); });
    const subAfterFail = sent.filter((m) => m.type === "subscribe" && m.session_id === "reconn-fail-again");
    expect(subAfterFail).toHaveLength(subBeforeOnline + 1);
    expect(subAfterFail.at(-1)?.since_seq).toBeUndefined();
  });

  it("does not jump the backoff queue or spend resumeRetryUsed when online/visibilitychange fires while a timer is pending", async () => {
    let attempts = 0;
    autoHandler = async () => {
      attempts++;
      throw new ApiError(504, "RPC timeout", { code: "timeout" });
    };

    act(() => root.render(<Probe sid="no-jump-timer" />));
    await flush();
    expect(attempts).toBe(1);
    expect(tr.autoRetryPending).toBe(true);

    // While the 2s backoff timer is queued, online and visibilitychange must not fire early or consume resumeRetryUsed.
    await act(async () => { await vi.advanceTimersByTimeAsync(500); });
    act(() => window.dispatchEvent(new Event("online")));
    act(() => document.dispatchEvent(new Event("visibilitychange")));
    await flush();
    expect(attempts).toBe(1);

    // Complete the 3 bounded backoff retries (remaining 1.5s + 5s + 10s).
    await act(async () => { await vi.advanceTimersByTimeAsync(1_500); });
    expect(attempts).toBe(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(attempts).toBe(3);
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(attempts).toBe(4);
    expect(tr.autoRetryPending).toBe(false);

    // Because resumeRetryUsed was NOT spent early, a post-exhaustion online event still gets its single gentle try.
    act(() => window.dispatchEvent(new Event("online")));
    await flush();
    expect(attempts).toBe(5);

    // A second online event after resumeRetryUsed is spent must not retry again.
    act(() => window.dispatchEvent(new Event("online")));
    await flush();
    expect(attempts).toBe(5);
  });

  it("defers auto-retry during a sibling view's readPage and reschedules once the shared pageHub becomes idle", async () => {
    let trA!: Transcript;
    let trB!: Transcript;
    function DualProbe({ mountB }: { mountB: boolean }) {
      trA = useTranscript("m1", "shared-chat", { assistant: true });
      return mountB ? <SiblingB /> : null;
    }
    function SiblingB() {
      trB = useTranscript("m1", "shared-chat", { assistant: true });
      return null;
    }

    act(() => root.render(<DualProbe mountB={false} />));
    expect(calls).toHaveLength(1);
    await act(async () => { calls.shift()!.reject(new HubTimeoutError()); });
    expect(trA.autoRetryPending).toBe(true);

    // At 1.5s, sibling view B mounts and opens a slow readPage on the same pageHub.
    await act(async () => { await vi.advanceTimersByTimeAsync(1_500); });
    act(() => root.render(<DualProbe mountB />));
    expect(calls).toHaveLength(1);
    const siblingRead = calls.shift()!;

    // At 2.0s, View A's timer fires while sibling B's read is in flight -> defers instead of dropping or colliding.
    await act(async () => { await vi.advanceTimersByTimeAsync(500); });
    expect(calls).toHaveLength(0);
    expect(trA.autoRetryPending).toBe(false);

    // Sibling B's read fails -> pageHub becomes idle -> View A reschedules its auto-retry instead of losing it.
    await act(async () => { siblingRead.reject(new ApiError(404, "not found", { code: "not_found" })); });
    expect(trB.pageErrorKind).toBe("unavailable");
    expect(trA.autoRetryPending).toBe(true);

    // 2s later, View A retries and recovers both views via publishPageRead.
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(calls).toHaveLength(1);
    await act(async () => {
      calls.shift()!.resolve({ items: [item("shared-1", 1, "Shared OK")], history: "h1", to_seq: 1, has_more: false });
    });
    expect(trA.anchored).toBe(true);
    expect(trA.pageError).toBe("");
    expect(trB.anchored).toBe(true);
    expect(trB.pageError).toBe("");
  });

  it("clears pending not_loaded refused timer when the conversation is deleted", async () => {
    act(() => root.render(<Probe sid="deleted-not-loaded" />));
    await act(async () => {
      calls.shift()!.reject(new ApiError(409, "not loaded", { code: "not_loaded" }));
    });
    expect(tr.error).toBe("");
    expect(tr.pageError).toBe("");

    act(() => { markConversationDeleted("m1", "deleted-not-loaded"); });
    await act(async () => { await vi.advanceTimersByTimeAsync(READ_TIMEOUT_MS + 5_000); });
    expect(tr.error).toBe("");
    expect(tr.pageError).toBe("");
  });

  it("isolates loadEarlier failures from pageError and anchored state without starting newest-page auto-retry", async () => {
    act(() => root.render(<Probe sid="earlier-isolated" />));
    await act(async () => {
      calls.shift()!.resolve({
        items: [item("n10", 10, "Newest item")],
        history: "h1",
        to_seq: 10,
        has_more: true,
      });
    });
    expect(tr.anchored).toBe(true);
    expect(tr.pageError).toBe("");

    let earlierPromise!: Promise<symbol | undefined>;
    act(() => { earlierPromise = tr.loadEarlier(); });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("before_seq=10");
    await act(async () => {
      calls.shift()!.reject(new ApiError(504, "RPC timeout", { code: "timeout" }));
      await earlierPromise;
    });

    expect(tr.error).toBeTruthy();
    expect(tr.pageError).toBe("");
    expect(tr.anchored).toBe(true);
    expect(tr.autoRetryPending).toBe(false);

    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toHaveLength(0);
  });

  it("resets the 3-attempt backoff budget when a manual reload fails again", async () => {
    let attempts = 0;
    autoHandler = async () => {
      attempts++;
      throw new ApiError(504, "RPC timeout", { code: "timeout" });
    };

    act(() => root.render(<Probe sid="manual-resets-budget" />));
    await flush();
    for (const wait of ITEMS_AUTO_RETRY_DELAYS_MS) {
      await act(async () => { await vi.advanceTimersByTimeAsync(wait); });
    }
    expect(attempts).toBe(4);
    expect(tr.autoRetryPending).toBe(false);

    // User clicks manual Retry and it times out again -> gets a fresh 3-attempt bounded backoff cycle.
    act(() => { tr.reload(); });
    await flush();
    expect(attempts).toBe(5);
    expect(tr.autoRetryPending).toBe(true);

    for (const wait of ITEMS_AUTO_RETRY_DELAYS_MS) {
      await act(async () => { await vi.advanceTimersByTimeAsync(wait); });
    }
    expect(attempts).toBe(8);
    expect(tr.autoRetryPending).toBe(false);

    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(attempts).toBe(8);
  });

  it("handles rapid A -> B -> A session switching without stale timers or response leaks", async () => {
    act(() => root.render(<Probe sid="rapid-a" />));
    const a1 = calls.shift()!;
    await act(async () => { a1.reject(new HubTimeoutError()); });
    expect(tr.autoRetryPending).toBe(true);

    // Switch quickly to B while A's 2s timer is pending.
    act(() => root.render(<Probe sid="rapid-b" />));
    const b1 = calls.shift()!;
    expect(b1.path).toContain("/m1/rapid-b/items");

    // Immediately switch back to A before B resolves -> B must be aborted and A starts clean.
    act(() => root.render(<Probe sid="rapid-a" />));
    expect(b1.signal?.aborted).toBe(true);
    expect(calls).toHaveLength(1);
    const a2 = calls.shift()!;
    expect(a2.path).toContain("/m1/rapid-a/items");

    await act(async () => {
      a2.resolve({ items: [item("a-ok", 1, "Recovered A")], history: "ha", to_seq: 1, has_more: false });
    });
    expect(tr.anchored).toBe(true);
    expect(tr.pageError).toBe("");
    expect(tr.items.map((x) => x.text)).toEqual(["Recovered A"]);

    // Old A1 timer must never fire.
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toHaveLength(0);
  });

  it("allows loadEarlier() when the first /items page returns a degraded fallback snapshot (has_more: true, fallback: true)", async () => {
    act(() => root.render(<Probe sid="fallback-load-earlier" />));
    expect(calls).toHaveLength(1);
    await act(async () => {
      calls.shift()!.resolve({
        items: [item("fb-20", 20, "Fallback tail")],
        history: "h1",
        to_seq: 20,
        has_more: true,
        fallback: true,
      });
    });
    expect(tr.partial).toBe(true);
    expect(tr.hasMore).toBe(true);

    let earlierPromise!: Promise<symbol | undefined>;
    act(() => { earlierPromise = tr.loadEarlier(); });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("before_seq=20");

    await act(async () => {
      calls.shift()!.resolve({
        items: [item("fb-10", 10, "Older fallback history")],
        history: "h1",
        to_seq: 10,
        has_more: false,
      });
      await earlierPromise;
    });
    expect(tr.items.map((x) => x.seq)).toEqual([10, 20]);
    expect(tr.hasMore).toBe(false);
  });

  it("keeps pageError and loadEarlier() usable and stops after 3 bounded retries when auto-retries keep returning fallback pages", async () => {
    let newestReads = 0;
    let beforeSeqCalls = 0;
    const newestAt: number[] = [];
    const start = Date.now();
    autoHandler = async (path) => {
      if (path.includes("before_seq=")) {
        beforeSeqCalls++;
        return {
          items: [item("older-5", 5, "Earlier page")],
          history: "h1",
          to_seq: 5,
          has_more: false,
        };
      }
      if (path.includes("after_seq=")) {
        return { items: [], history: "h1", to_seq: 20, partial: true, fallback: true };
      }
      newestReads++;
      newestAt.push(Date.now() - start);
      if (newestReads === 1) throw new HubTimeoutError();
      return {
        items: [item("fb-20", 20, "Degraded fallback tail")],
        history: "h1",
        to_seq: 20,
        has_more: true,
        fallback: true,
      };
    };

    act(() => root.render(<Probe sid="timeout-then-fallback-loop" />));
    await flush();
    expect(newestReads).toBe(1);
    expect(tr.pageErrorKind).toBe("timeout");
    expect(tr.autoRetryPending).toBe(true);

    // Retry #1 at 2s returns a degraded fallback page: keeps pageError, allows loadEarlier(), and schedules retry #2 (+5s).
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(newestReads).toBe(2);
    expect(tr.pageError).toBeTruthy();
    expect(tr.anchored).toBe(false);
    expect(tr.autoRetryPending).toBe(true);

    let earlierPromise!: Promise<symbol | undefined>;
    act(() => { earlierPromise = tr.loadEarlier(); });
    await act(async () => { await earlierPromise; });
    expect(beforeSeqCalls).toBe(1);
    expect(tr.items.map((x) => x.seq)).toEqual([5, 20]);

    // Retry #2 at +5s and Retry #3 at +10s also return fallback pages -> bounded retry stops cleanly after 3 retries.
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(newestReads).toBe(3);
    expect(tr.pageError).toBeTruthy();
    expect(tr.autoRetryPending).toBe(true);

    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(newestReads).toBe(4);
    expect(tr.pageError).toBeTruthy();
    expect(tr.anchored).toBe(false);
    expect(tr.autoRetryPending).toBe(false);
    expect(newestAt).toEqual([0, 2_000, 7_000, 17_000]);

    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(newestReads).toBe(4);
  });

  it("cancels timers, aborts requests, and ignores stale responses on session switch and unmount", async () => {
    act(() => root.render(<Probe mid="m1" sid="old-chat" />));
    const oldInitial = calls.shift()!;
    await act(async () => { oldInitial.reject(new HubTimeoutError()); });
    expect(tr.autoRetryPending).toBe(true);

    // Switch to a new session before the 2s timer fires.
    act(() => root.render(<Probe mid="m2" sid="new-chat" />));
    expect(tr.pageError).toBe("");
    expect(tr.autoRetryPending).toBe(false);
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("/m2/new-chat/items");

    // Resolve the new session and advance timers well past the old backoff window.
    await act(async () => {
      calls.shift()!.resolve({ items: [item("new-1", 1, "New chat body")], history: "h2", to_seq: 1, has_more: false });
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toHaveLength(0);
    expect(tr.pageError).toBe("");
    expect(tr.items.map((x) => x.text)).toEqual(["New chat body"]);

    // Trigger another failure then unmount: timer must be cleaned up with zero calls after unmount.
    act(() => tr.reload());
    const reloadCall = calls.shift()!;
    act(() => root.unmount());
    expect(reloadCall.signal?.aborted).toBe(true);
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(calls).toHaveLength(0);
    root = createRoot(host);
  });

  it("pauses auto-retry while hidden or offline, then gently retries once on visible/online without looping", async () => {
    let attempts = 0;
    autoHandler = async () => {
      attempts++;
      throw new ApiError(504, "RPC timeout", { code: "timeout" });
    };

    // Fail while tab is hidden: no timer should fire in background.
    visibility = "hidden";
    hiddenFlag = true;
    act(() => root.render(<Probe sid="hidden-offline" />));
    await flush();
    expect(attempts).toBe(1);
    expect(tr.autoRetryPending).toBe(false);

    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(attempts).toBe(1);

    // Becoming visible triggers one gentle retry from the budget (attempt #2), then remaining backoff runs while visible.
    visibility = "visible";
    hiddenFlag = false;
    act(() => document.dispatchEvent(new Event("visibilitychange")));
    await flush();
    expect(attempts).toBe(2);

    // Going offline pauses the pending 5s retry timer.
    onlineFlag = false;
    act(() => window.dispatchEvent(new Event("offline")));
    expect(tr.autoRetryPending).toBe(false);
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000); });
    expect(attempts).toBe(2);

    // Returning online gently triggers attempt #3, then attempt #4 at 10s exhausts budget.
    onlineFlag = true;
    act(() => window.dispatchEvent(new Event("online")));
    await flush();
    expect(attempts).toBe(3);

    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    expect(attempts).toBe(4);
    expect(tr.autoRetryPending).toBe(false);

    // After budget is exhausted, returning online triggers at most ONE gentle recovery try and never loops.
    act(() => window.dispatchEvent(new Event("online")));
    await flush();
    expect(attempts).toBe(5);

    for (let i = 0; i < 3; i++) {
      visibility = "hidden";
      hiddenFlag = true;
      act(() => document.dispatchEvent(new Event("visibilitychange")));
      visibility = "visible";
      hiddenFlag = false;
      act(() => document.dispatchEvent(new Event("visibilitychange")));
      act(() => window.dispatchEvent(new Event("online")));
      await flush();
    }
    expect(attempts).toBe(5);
  });
});
