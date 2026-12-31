// @vitest-environment jsdom
// Logical segments preserve the existing integer/history protocol. A boundary
// bridge must not reopen the feed; an actual source rewrite must replace it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import type { ItemsEvent, listenSession } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import type { Transcript } from "./useTranscript";

type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
let phase = 1;
let reads = 0;
let urls: string[] = [];
let transientEmptyOnce = false;
let pendingReadResolve: (() => void) | null = null;
let holdNextRead = false;
const first = (text = "source"): Item => ({ id: "line1#0", seq: 1, kind: "text", role: "user", text });
const second: Item = { id: "segment:two:line1#0", seq: 101, kind: "text", role: "assistant", text: "target" };
const postClear: Item = { id: "line101#0", seq: 101, kind: "text", role: "user", text: "after clear" };

vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: vi.fn(async (url: string): Promise<ItemsPage> => {
    reads++;
    urls.push(url);
    if (holdNextRead) {
      holdNextRead = false;
      await new Promise<void>((resolve) => { pendingReadResolve = resolve; });
      pendingReadResolve = null;
    }
    if (phase === 4) {
      return { items: [postClear], history: "cleared-h3:rev2", clear_floor_seq: 100, from_seq: 100, to_seq: 101, has_more: false };
    }
    if (phase === 5) {
      if (transientEmptyOnce) {
        transientEmptyOnce = false;
        return { items: [], history: "transient-empty-h", from_seq: 0, to_seq: 0, has_more: false };
      }
      return { items: [first("recovered")], history: "recovered-h", from_seq: 0, to_seq: 1, has_more: false };
    }
    if (phase === 6) {
      return { items: [], history: "confirmed-empty-h", from_seq: 0, to_seq: 0, has_more: false };
    }
    if (phase === 3) {
      const boundary = { history: "cleared-h3", clear_floor_seq: 100 };
      if (url.includes("include_before_clear=1&before_seq=101")) {
        return { ...boundary, items: [{ ...first("later history"), id: "line75#0", seq: 75 }], from_seq: 70, to_seq: 100, has_more: true };
      }
      if (url.includes("include_before_clear=1&before_seq=71")) {
        return { ...boundary, items: [first()], from_seq: 0, to_seq: 70, has_more: false };
      }
      return { ...boundary, items: [], from_seq: 100, to_seq: 100, has_more: false };
    }
    return phase === 1
      ? { items: [first()], history: "source-h1", from_seq: 0, to_seq: 100, has_more: false }
      : { items: [first("rewritten source"), second], history: "logical-h2", from_seq: 0, to_seq: 101, has_more: false };
  }),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  send: vi.fn(),
  listenSession: (_machine: string, _session: string, value: Listener) => {
    listener = value;
    return () => { listener = undefined; };
  },
}));
const { useTranscript } = await import("./useTranscript");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let transcript: Transcript;
function Probe({ cache }: { cache?: { scope: string; manager?: string } } = {}) {
  transcript = useTranscript("public-machine", "logical-conversation", { assistant: true, cache });
  return null;
}
beforeAll(async () => {
  // Preload lazy reconcile chunks outside fake timers so op 6 (reconcileCachedResponse) settles deterministically.
  await Promise.all([import("../../lib/transcript-reconcile"), import("./carry-over")]);
}, 30_000);

beforeEach(async () => {
  vi.useFakeTimers(); phase = 1; reads = 0; urls = []; transientEmptyOnce = false; holdNextRead = false; pendingReadResolve = null;
  localStorage.clear();
  root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe />));
  await act(async () => {});
});

it("drops the previous transcript at the clear boundary and only loads it on request", async () => {
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  phase = 3;
  push({ items: [], history: "cleared-h3", from_seq: 100, to_seq: 100, has_more: false, clear_floor_seq: 100 });
  await act(async () => {});
  expect(transcript.items).toEqual([]);
  expect(transcript).toMatchObject({ history: "cleared-h3", clearFloorSeq: 100, hasMore: false });
  await act(async () => { await transcript.loadEarlier(); });
  expect(urls.some(url => url.includes("include_before_clear"))).toBe(false);
  await act(async () => { await transcript.loadEarlier({ beforeClear: true }); });
  expect(urls.at(-1)).toContain("include_before_clear=1&before_seq=101");
  expect(transcript.items.map(item => item.text)).toEqual(["later history"]);
  await act(async () => { await transcript.loadEarlier(); });
  expect(urls.at(-1)).toContain("include_before_clear=1&before_seq=71");
  expect(transcript.items.map(item => item.text)).toEqual(["source", "later history"]);
});
afterEach(() => { act(() => root.unmount()); vi.useRealTimers(); });
const push = (event: Omit<ItemsEvent, "machine_id" | "session_id">) => act(() => listener!.items!({ machine_id: "public-machine", session_id: "logical-conversation", ...event }));

it("keeps first IDs and continuous integer coverage across a later engine, then reloads a real rewrite", async () => {
  expect(transcript.items.map(item => item.id)).toEqual(["line1#0"]);
  const beforeBridge = reads;
  push({ items: [], history: "source-h1", from_seq: 100, to_seq: 100 });
  push({ items: [second], history: "source-h1", from_seq: 100, to_seq: 101 });
  await act(async () => { await vi.advanceTimersByTimeAsync(1700); });
  expect(reads).toBe(beforeBridge);
  expect(transcript.items.map(item => item.id)).toEqual(["line1#0", "segment:two:line1#0"]);
  phase = 2;
  push({ items: [], history: "logical-h2", from_seq: 0, to_seq: 0 });
  await act(async () => {});
  expect(reads).toBeGreaterThan(beforeBridge);
  expect(transcript.items.map(item => item.text)).toEqual(["rewritten source", "target"]);
  expect(transcript.history).toBe("logical-h2");
});

it("does not synchronously blank post-clear messages when history rotates with unchanged clear_floor_seq", async () => {
  phase = 3;
  push({ items: [], history: "cleared-h3", from_seq: 100, to_seq: 100, has_more: false, clear_floor_seq: 100 });
  await act(async () => {});
  expect(transcript.items).toEqual([]);

  push({ items: [postClear], history: "cleared-h3", from_seq: 100, to_seq: 101, clear_floor_seq: 100 });
  expect(transcript.items.map(item => item.text)).toEqual(["after clear"]);

  // A mid-conversation history rotation with the SAME clear_floor_seq must keep current items rendered while reloading.
  phase = 4;
  push({ items: [], history: "cleared-h3:rev2", from_seq: 101, to_seq: 101, clear_floor_seq: 100 });
  expect(transcript.items.map(item => item.text)).toEqual(["after clear"]);
  await act(async () => {});
  expect(transcript.items.map(item => item.text)).toEqual(["after clear"]);
  expect(transcript.history).toBe("cleared-h3:rev2");
  expect(transcript.clearFloorSeq).toBe(100);
});

it("confirms a single transient empty page before blanking an already-authoritative transcript", async () => {
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  phase = 5;
  transientEmptyOnce = true;
  push({ items: [], history: "transient-empty-h", from_seq: 0, to_seq: 0 });
  await act(async () => {});
  // First empty response must NOT wipe rendered items; it schedules a confirmation read.
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  expect(transcript.notLive).toBe(true);

  await act(async () => { await vi.advanceTimersByTimeAsync(400); });
  expect(transcript.items.map(item => item.text)).toEqual(["recovered"]);
  expect(transcript.notLive).toBe(false);

  // If a second consecutive confirmation read is also empty, it commits the empty state cleanly.
  phase = 6;
  push({ items: [], history: "confirmed-empty-h", from_seq: 0, to_seq: 0 });
  await act(async () => {});
  expect(transcript.items.map(item => item.text)).toEqual(["recovered"]);
  await act(async () => { await vi.advanceTimersByTimeAsync(400); });
  expect(transcript.items).toEqual([]);
});

it("preserves rendered items when cacheScope toggles in both directions on the same session and auth scope", async () => {
  act(() => root.unmount());
  localStorage.setItem("persona.token", "same-scope-token");
  const { clearFeedCache, discardFeedCache, feedCacheScope, readFeedCache } = await import("../../lib/feed-cache");
  clearFeedCache();
  const auth = feedCacheScope()!;

  // Direction 1 (persistent -> memory): mount with persistent cache, load items, then toggle cache off while refetch is held.
  root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe cache={{ scope: auth, manager: "" }} />));
  await act(async () => {});
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);

  holdNextRead = true;
  act(() => root.render(<Probe cache={undefined} />));
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  await act(async () => { pendingReadResolve?.(); });
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);

  // Direction 2 (memory -> persistent) with cold target cache: items stay visible synchronously while refetch is held.
  discardFeedCache(auth);
  expect(readFeedCache(auth)).toBeNull();
  holdNextRead = true;
  act(() => root.render(<Probe cache={{ scope: auth, manager: "" }} />));
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  await act(async () => { pendingReadResolve?.(); await vi.dynamicImportSettled(); });
  await act(async () => { await vi.advanceTimersByTimeAsync(2500); });
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  expect(readFeedCache(auth)?.items.map(item => item.text)).toEqual(["source"]);
});

it("does not synchronously blank rendered items when enabling cacheScope over a valid empty persistent cache", async () => {
  // Establish the same auth token before mounting the memory-backed view.
  act(() => root.unmount());
  localStorage.setItem("persona.token", "same-scope-empty-token");
  const { clearFeedCache, feedCacheScope, readFeedCache, writeFeedCache } = await import("../../lib/feed-cache");
  clearFeedCache();
  const auth = feedCacheScope()!;

  root = createRoot(document.createElement("div"));
  act(() => root.render(<Probe cache={undefined} />));
  await act(async () => {});
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);

  // Pre-populate the persistent target bucket with a valid empty FeedCache page for the same session.
  expect(writeFeedCache(auth, {
    machineID: "public-machine",
    sessionID: "logical-conversation",
    manager: "",
    items: [],
    hasMore: false,
    history: "stale-empty-h",
  })).toBe(true);
  expect(readFeedCache(auth)?.items).toEqual([]);

  // Enable cacheScope on the exact same (authScope, cacheManager, mid, sid) with the refetch held:
  // rendered items must stay visible synchronously instead of being cleared to [] by the empty cached page.
  holdNextRead = true;
  act(() => root.render(<Probe cache={{ scope: auth, manager: "" }} />));
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  await act(async () => { pendingReadResolve?.(); await vi.dynamicImportSettled(); });
  await act(async () => { await vi.advanceTimersByTimeAsync(2500); });
  expect(transcript.items.map(item => item.text)).toEqual(["source"]);
  expect(readFeedCache(auth)?.items.map(item => item.text)).toEqual(["source"]);
});
