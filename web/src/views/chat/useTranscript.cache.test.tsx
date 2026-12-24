// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearFeedCache, FEED_CACHE_MAX_BYTES, feedCacheRunner, feedCacheScope, readFeedCache, readMemoryPage, writeFeedCache, writeMemoryPage, type FeedCache } from "../../lib/feed-cache";
import { displayLines, loadedFrom, type FeedItem } from "../../lib/feed";
import { chatLines } from "../../lib/turns";
import { getState, markConversationDeleted, type listenSession, type ItemsEvent } from "../../lib/store";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import type { Item, ItemsPage } from "../../lib/types";
import { FEED_CACHE_SAVE_MS, resetStalePullsForTests, useTranscript, type Transcript, type TranscriptTimelineRead } from "./useTranscript";

interface Pending {
  path: string;
  resolve: (page: ItemsPage) => void;
  reject: (reason: Error) => void;
}
const calls: Pending[] = [];
type Listener = Parameters<typeof listenSession>[2];
let listener: Listener | undefined;
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: (path: string) => new Promise((resolve, reject) => calls.push({ path, resolve, reject })),
}));
vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  listenSession: (_mid: string, _sid: string, next: Listener) => {
    listener = next;
    return () => { listener = undefined; };
  },
  send: () => {},
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let shown: Transcript;
let renders: { loading: boolean; ids: string[] }[];
let histories: (string | undefined)[]; // each render's
let scope: string;
const item = (id: string, seq: number, text = id, role: Item["role"] = "assistant"): Item => ({ id, seq, role, kind: "text", text });
const saved = (patch: Partial<FeedCache> = {}): FeedCache => ({
  machineID: "m", sessionID: "main", items: [item("question", 10, "Question", "user"), item("answer", 11, "Cached answer")], hasMore: true, history: "v1", ...patch,
});
function Probe({ sid = "main", main = true, manager = "", isFollowing, readOnly, updatedAt, rev, clearFloorSeq, cachedAssistant, cacheMain, foldBackground, timeline, skipCacheSave }: {
  sid?: string; main?: boolean; manager?: string; isFollowing?: () => boolean; readOnly?: boolean;
  updatedAt?: string; rev?: number; clearFloorSeq?: number; cachedAssistant?: boolean; cacheMain?: boolean;
  foldBackground?: boolean; timeline?: TranscriptTimelineRead; skipCacheSave?: boolean;
}) {
  const cache = cachedAssistant ? { scope, manager, main: false }
    : cacheMain !== undefined ? { scope, manager, main: cacheMain }
    : main ? { scope, manager } : undefined;
  shown = useTranscript("m", sid, { cache, isFollowing, readOnly, updatedAt, rev, clearFloorSeq, foldBackground, timeline, skipCacheSave });
  renders.push({ loading: shown.loading, ids: shown.items.map((row) => row.id) });
  histories.push(shown.history);
  return <div>{shown.items.map((row) => row.text).join("|")}</div>;
}
const render = (props: Parameters<typeof Probe>[0] = {}) => act(() => root.render(<Probe {...props} />));
const answer = (page: ItemsPage, index = 0) => act(async () => calls.splice(index, 1)[0].resolve(page));
const settle = async () => { await act(async () => { await vi.dynamicImportSettled(); }); };
const fail = () => act(async () => calls.shift()!.reject(new Error("offline")));
const push = (page: Partial<ItemsEvent>) => act(() => listener!.items!(page as ItemsEvent));
const ids = () => shown.items.map((row) => row.id);

beforeEach(() => {
  resetStalePullsForTests();
  resetManagerChoice();
  Object.assign(getState(), { assistant: null });
  localStorage.clear();
  clearFeedCache();
  localStorage.setItem("persona.token", "test-credential");
  scope = feedCacheScope()!;
  calls.length = 0;
  renders = [];
  histories = [];
  root = createRoot(document.createElement("div"));
});
afterEach(() => {
  act(() => root.unmount());
  localStorage.clear();
  Object.assign(getState(), { assistant: null });
  resetManagerChoice();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("main conversation first-screen cache", () => {
  it("keeps complete line groups in the following window and pages evicted turns back", async () => {
    let following = true;
    render({ isFollowing: () => following });
    await answer({ history: "v1", items: [item("first", 1)], to_seq: 1, has_more: false });
    const turns = Array.from({ length: 66 }, (_, index) => {
      const seq = index + 2;
      return [item(`${seq}#0`, seq, "Question", "user"), item(`${seq}#1`, seq, "Reply")];
    }).flat();
    push({ history: "v1", items: turns, from_seq: 1, to_seq: 67 });
    expect(shown.items.length).toBeLessThanOrEqual(128);
    expect(shown.items.at(-1)?.id).toBe("67#1");
    expect(shown.items.slice(0, 2).map(row => row.id)).toEqual([`${shown.items[0].seq}#0`, `${shown.items[0].seq}#1`]);
    expect(shown.hasMore).toBe(true);
    const first = shown.items[0].seq;
    following = false;
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain(`before_seq=${first}`);
    await answer({ history: "v1", items: [item("first", 1), ...turns.filter(row => row.seq < first)], has_more: false });
    push({ history: "v1", items: [item("next", 68, "Next", "user")], from_seq: 67, to_seq: 68 });
    expect(shown.items[0]?.id).toBe("first");
    expect(shown.hasMore).toBe(false);
    expect(shown.items.at(-1)?.id).toBe("next");
  });

  it("bounds a single oversized turn in DOM while keeping the full continuous cache intact", async () => {
    vi.useFakeTimers();
    let following = true;
    render({ isFollowing: () => following });
    await answer({ history: "v1", items: [item("first", 1)], to_seq: 1, has_more: false });
    const rows = Array.from({ length: 140 }, (_, index) => item(`long-${index}#${index}`, 2, `part-${index}`));
    push({ history: "v1", items: rows, from_seq: 1, to_seq: 2 });
    expect(shown.items).toHaveLength(128);
    expect(shown.items.at(-1)?.id).toBe("long-139#139");
    expect(shown.hasMore).toBe(true);
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    // trimVisible shrinks only the DOM array; the continuous cache retains the full untrimmed sequence.
    expect(readMemoryPage(scope, "m", "main")?.items).toHaveLength(141);
    expect(readFeedCache(scope)?.items).toHaveLength(141);

    push({ history: "v1", items: [item("after-gap", 6)], from_seq: 5, to_seq: 6 });
    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls[0].path).toContain("after_seq=2");
    await answer({ history: "v1", items: [], to_seq: 2, more_after: false });

    following = false;
    render({ isFollowing: () => following, readOnly: true });
    await fail();
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=3");
    await answer({ history: "v1", items: [item("first", 1), ...rows], to_seq: 2, has_more: false });
    expect(shown.items).toHaveLength(142);
    expect(shown.items[0].id).toBe("first");
    expect(shown.items.some(row => row.id === "long-0#0")).toBe(true);
    expect(shown.items.at(-1)?.id).toBe("after-gap");
    expect(shown.hasMore).toBe(false);
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    expect(readFeedCache(scope)?.items).toHaveLength(142);
    expect(readFeedCache(scope)?.items[0].id).toBe("first");
    expect(readFeedCache(scope)?.hasMore).toBe(false);
  });

  it("resumes cache writes when a full page restores a cut sequence", async () => {
    vi.useFakeTimers();
    let following = true;
    render({ isFollowing: () => following });
    await answer({ history: "v1", items: [item("first", 1)], to_seq: 1, has_more: false });
    const rows = Array.from({ length: 140 }, (_, index) => item(`long-${index}#${index}`, 2));
    push({ history: "v1", items: rows, from_seq: 1, to_seq: 2 });
    expect(shown.items).toHaveLength(128);

    act(() => { void shown.refresh?.(); });
    await answer({ history: "v1", items: [item("first", 1), ...rows], to_seq: 2, has_more: false });
    following = false;
    push({ history: "v1", items: [item("next", 3)], from_seq: 2, to_seq: 3 });
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    expect(readFeedCache(scope)?.items).toHaveLength(142);
    expect(readFeedCache(scope)?.items.at(-1)?.id).toBe("next");
  });

  it.each(["queued", "open fold", "agent task"])("keeps a protected %s row when one turn exceeds the window", async (protectedKind) => {
    render({ isFollowing: () => true });
    const first: Item = protectedKind === "queued"
      ? { ...item("protected", 1, "Queued question", "user"), queued: true }
      : protectedKind === "open fold"
        ? { id: "protected", seq: 1, role: "assistant", kind: "fold", fold: { through_seq: 2, items: 140, tools: 1, thoughts: 0 } } as Item
        : { ...item("protected", 1), kind: "tool_use", tool_name: "Agent" };
    await answer({ history: "v1", items: [first], to_seq: 1, has_more: false });
    if (protectedKind === "open fold") {
      act(() => { void shown.expandFold(first); });
      await answer({ history: "v1", items: [item("expanded-detail", 1)] });
      expect(ids()).toEqual(["expanded-detail"]);
    }
    const rows = Array.from({ length: 140 }, (_, index) => item(`long-${index}#${index}`, 2, `part-${index}`));
    push({ history: "v1", items: rows, from_seq: 1, to_seq: 2 });
    expect(shown.items).toHaveLength(141);
    expect(shown.items[0].id).toBe(protectedKind === "open fold" ? "expanded-detail" : "protected");
  });

  // A long conversation of turns; the subagent called in turn 10 ends as given, and turn 20 is the one it is kept from.
  const withSubagent = (end: Item[]) => {
    const rows = Array.from({ length: 200 }, (_, turn) => [item(`ask-${turn}`, turn * 10 + 1, `Question ${turn}`, "user"), item(`say-${turn}`, turn * 10 + 2)]).flat();
    const use: Item = { ...item("call", 105), kind: "tool_use", tool_name: "Agent", tool_use_id: "call-1", text: undefined };
    return [...rows, use, ...end].sort((a, b) => a.seq - b.seq);
  };
  const result = (patch: Partial<Item>): Item => ({ ...item("result", 106, "The branch is ready.", "user"), kind: "tool_result", tool_use_id: "call-1", ...patch });
  const receipt = result({ text: "Async agent launched successfully.\nagentId: a1" });
  const note = (status: string): Item => ({ ...item(`note-${status}`, 1500, "Subagent", "system"), kind: "notice", task: { kind: "agent", status, tool_use_id: "call-1", task_id: "a1" } as Item["task"] });

  it.each<[string, Item[]]>([
    ["with a result", [result({})]],
    ["with an error", [result({ is_error: true, text: "Failed" })]],
    ["in the background, with its report", [receipt, note("completed")]],
    ["in the background, stopped", [receipt, note("stopped")]],
  ])("cuts a chat whose subagent has finished %s, and pages it back (#39468)", async (_how, end) => {
    render({ isFollowing: () => true });
    const rows = withSubagent(end);
    await answer({ history: "v1", items: rows, to_seq: 1999, has_more: false });
    push({ history: "v1", items: [item("next", 2001, "Next", "user")], from_seq: 1999, to_seq: 2001 });
    expect(shown.items.length).toBeLessThanOrEqual(128);
    expect(shown.items[0].id).toMatch(/^ask-/);
    expect(shown.hasMore).toBe(true);
    const first = shown.items[0].seq;
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain(`before_seq=${first}`);
    await answer({ history: "v1", items: rows.filter((row) => row.seq < first), has_more: false });
    expect(ids()).toEqual([...rows.map((row) => row.id), "next"]);
  });

  it.each<[string, Item[], string]>([
    ["a subagent without a result", [], "ask-10"],
    ["a background subagent that has not reported", [receipt], "ask-10"],
    ["a background subagent at work again", [receipt, note("completed"), { ...note("running"), seq: 1510 }], "ask-10"],
    ["a subagent whose report is among the newest", [receipt, { ...note("completed"), seq: 1950 }], "ask-10"],
    ["a queued message", [result({}), { ...item("queued", 305, "Later", "user"), queued: true }], "ask-30"],
  ])("cuts what is older than the turn of %s, and nothing after it (#39468)", async (_what, end, from) => {
    render({ isFollowing: () => true });
    const rows = withSubagent(end);
    await answer({ history: "v1", items: rows, to_seq: 1999, has_more: false });
    push({ history: "v1", items: [item("next", 2001, "Next", "user")], from_seq: 1999, to_seq: 2001 });
    expect(shown.items[0].id).toBe(from);
    expect(shown.hasMore).toBe(true);
    expect(ids()).toEqual([...rows.slice(rows.findIndex((row) => row.id === from)).map((row) => row.id), "next"]);
  });

  it("still trims when an expanded fold lies wholly inside the retained tail", async () => {
    render({ isFollowing: () => true });
    const rows = Array.from({ length: 140 }, (_, index) => item(`row-${index + 1}`, index + 1));
    const fold: Item = { id: "recent-fold", seq: 100, role: "assistant", kind: "fold", fold: { through_seq: 101, items: 2, tools: 1, thoughts: 0 } };
    rows[99] = fold;
    await answer({ history: "v1", items: rows, to_seq: 140, has_more: false });
    act(() => { void shown.expandFold(fold); });
    await answer({ history: "v1", items: [item("recent-detail", 100)] });

    push({ history: "v1", items: [item("next", 141)], from_seq: 140, to_seq: 141 });
    expect(shown.items).toHaveLength(128);
    expect(shown.hasMore).toBe(true);
  });

  it("keeps a reader's window when new turns first cross the limit", async () => {
    let following = false;
    render({ isFollowing: () => following });
    await answer({ history: "v1", items: [item("first", 1)], to_seq: 1 });
    const rows = Array.from({ length: 130 }, (_, index) => item(`turn-${index}`, index + 2, "Question", "user"));
    push({ history: "v1", items: rows, from_seq: 1, to_seq: 131 });
    expect(shown.items).toHaveLength(131);
    following = true;
    push({ history: "v1", items: [item("next", 132, "Next", "user")], from_seq: 131, to_seq: 132 });
    expect(shown.items.length).toBeLessThanOrEqual(128);
    expect(shown.items.at(-1)?.id).toBe("next");
  });

  it("preserves an older fold while its manually requested details are in flight", async () => {
    render({ isFollowing: () => true });
    const fold: Item = { id: "fold", seq: 2, role: "assistant", kind: "fold", fold: { through_seq: 3, items: 2, tools: 2, thoughts: 0 } };
    await answer({ history: "v1", items: [item("question", 1, "Question", "user"), fold], to_seq: 3 });
    act(() => { void shown.expandFold(fold); });
    const rows = Array.from({ length: 130 }, (_, index) => item(`turn-${index}`, index + 4, "Question", "user"));
    push({ history: "v1", items: rows, from_seq: 3, to_seq: 133 });
    expect(ids().slice(0, 2)).toEqual(["question", "fold"]);
    await answer({ history: "v1", items: [item("detail", 2)] });
    expect(ids().slice(0, 2)).toEqual(["question", "detail"]);
  });

  it.each(["text", "tool view"])("recovers a discarded replacement tail when %s frames exceed the payload budget", async (field) => {
    vi.useFakeTimers();
    render();
    await answer({ history: "v1", items: [item("previous", 1)], to_seq: 1 });
    push({ history: "v2", items: [] });
    for (let seq = 2; seq <= 6; seq++) {
      const text = "line\n".repeat(14000);
      const row = field === "text" ? item(`body-${seq}`, seq, text) : { ...item(`tool-${seq}`, seq), tool_views: [{ body: { text } }] };
      push({ history: "v2", from_seq: seq - 1, to_seq: seq, items: [row] });
    }
    await answer({ history: "v2", items: [item("stale", 1)], to_seq: 1 });
    expect(ids()).toEqual(["previous"]);
    expect(calls).toHaveLength(1);
    await answer({ history: "v2", items: [item("current", 1)], to_seq: 1 });
    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=1");
    await answer({ history: "v2", items: [item("landed", 6)], to_seq: 6 });
    expect(ids()).toEqual(["current", "landed"]);
  });

  it("lets the next HTTP read update an item pushed during a failed read", async () => {
    render();
    push({ history: "v1", items: [item("reply", 1, "during failed read")] });
    await fail();
    act(() => shown.reload());
    await answer({ history: "v1", items: [item("reply", 1, "corrected")] });
    expect(shown.items[0]?.text).toBe("corrected");
  });

  it("keeps a live history rotation when an earlier snapshot arrives afterward", async () => {
    render();
    const oldPage = { history: "v1", items: [item("old", 1)], to_seq: 1 };
    await answer(oldPage);
    act(() => shown.reload());
    push({ history: "v2", items: [item("new", 1)], to_seq: 1, has_more: false });
    expect(ids()).toEqual(["new"]);
    await answer(oldPage);
    expect(shown.history).toBe("v2");
    expect(ids()).toEqual(["new"]);
    await answer({ history: "v2", items: [item("new", 1)], to_seq: 1 });
    expect(shown.replacing).toBe(false);
  });

  it("reads a fresh snapshot once after exhausting the overlap budget", async () => {
    render();
    await answer({ history: "v1", items: [item("reply", 1)], to_seq: 1 });
    act(() => shown.reload());
    act(() => {
      for (let seq = 2; seq <= 67; seq++) {
        listener!.items!({ history: "v1", items: [item(`row-${seq}`, seq)], from_seq: seq - 1, to_seq: seq } as ItemsEvent);
      }
    });
    expect(calls).toHaveLength(1);
    await answer({ history: "v1", items: [item("reply", 1, "obsolete")], to_seq: 1 });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("turns=2");
    expect(shown.items[0]?.text).toBe("reply");
    await answer({ history: "v1", items: [item("row-67", 67, "confirmed")], to_seq: 67 });
    expect(shown.items).toHaveLength(67);
    expect(shown.items.at(-1)?.text).toBe("confirmed");
    expect(calls).toHaveLength(0);
  });

  it("keeps the folded latest page when a legacy same-history replay spans several live frames", async () => {
    const fold: Item = { id: "work", seq: 11, kind: "fold", role: "assistant", fold: { items: 9, tools: 2, thoughts: 0, through_seq: 19 } };
    const current = [item("question", 10, "Question", "user"), fold, item("answer", 20)];
    writeFeedCache(scope, saved({ items: current }));
    render();
    await answer({ items: current, history: "v1", has_more: true, to_seq: 20 });

    push({ from_seq: 0, to_seq: 5, history: "v1", items: [item("old", 1, "Old question", "user")] });
    push({ from_seq: 5, to_seq: 12, history: "v1", items: [item("earlier", 7), item("step", 12)] });
    push({ from_seq: 12, to_seq: 21, history: "v1", items: [item("another-step", 14), item("new", 21, "New question", "user")] });
    expect(ids()).toEqual(["question", "work", "answer", "new"]);
    expect(shown.hasMore).toBe(true);

    push({ from_seq: 21, to_seq: 22, history: "v1", items: [item("next", 22, "Next update", "system")] });
    expect(ids()).toEqual(["question", "work", "answer", "new", "next"]);
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=10");
    await answer({ items: [item("earlier", 7)], history: "v1", has_more: false });
    expect(ids()).toEqual(["earlier", "question", "work", "answer", "new", "next"]);
    expect(shown.hasMore).toBe(false);
  });

  it("lets a same-history prefix replay fill missing items before a more recent push", async () => {
    const current = [item("question", 10, "Question", "user"), item("answer", 20)];
    writeFeedCache(scope, saved({ items: current }));
    render();
    await answer({ items: current, history: "v1", has_more: true, to_seq: 20 });

    push({ from_seq: 25, to_seq: 26, history: "v1", items: [item("out-of-order", 26)] });
    push({ from_seq: 0, to_seq: 27, history: "v1", items: [
      item("old", 1), item("missing", 21), item("new", 27, "New question", "user"),
    ] });

    expect(ids()).toEqual(["question", "answer", "missing", "out-of-order", "new"]);
  });

  it("renders cached items synchronously while the latest page is pending", () => {
    writeFeedCache(scope, saved());
    render();
    expect(renders[0]).toEqual({ ids: ["question", "answer"], loading: false });
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.loading).toBe(false);
    expect(shown.hasMore).toBe(true);
    expect(calls).toHaveLength(1);
  });

  it("names the cached page's history from its first render, so what is read for it is not read twice", () => {
    writeFeedCache(scope, saved());
    render();
    expect(renders[0]).toEqual({ loading: false, ids: ["question", "answer"] });
    expect(new Set(histories)).toEqual(new Set(["v1"]));
  });

  it("reports the first read only when the hub answered, not on the cached page", async () => {
    writeFeedCache(scope, saved());
    render();
    expect(shown.loading).toBe(false);
    expect(shown.firstRead).toBe(false);
    await answer({ items: [item("question", 10, "Question", "user"), item("answer", 11, "Cached answer")], history: "v1" });
    expect(shown.firstRead).toBe(true);
  });

  it("keeps cached content and storage after failure and while retrying", async () => {
    writeFeedCache(scope, saved());
    render();
    const before = readFeedCache(scope);
    await fail();
    expect(shown.error).toContain("offline");
    expect(shown.items[1].text).toBe("Cached answer");
    expect(readFeedCache(scope)).toEqual(before);
    act(() => shown.reload());
    expect(shown.loading).toBe(false);
    expect(shown.items[1].text).toBe("Cached answer");
    await answer({ items: [item("answer", 11, "Updated answer")], history: "v1", has_more: true });
    expect(shown.error).toBe("");
    expect(shown.items[1].text).toBe("Updated answer");
  });

  it("merges by id and keeps a newer push over an older HTTP answer", async () => {
    writeFeedCache(scope, saved());
    render();
    push({ items: [item("answer", 11, "Pushed answer"), item("live", 12)], history: "v1", to_seq: 12 });
    await answer({ items: [item("question", 10, "Updated question", "user"), item("answer", 11, "HTTP answer")], history: "v1", has_more: true, to_seq: 11 });
    expect(ids()).toEqual(["question", "answer", "live"]);
    expect(shown.items[0].text).toBe("Updated question");
    expect(shown.items[1].text).toBe("Pushed answer");
    expect(readFeedCache(scope)?.items.map((row) => row.text)).toEqual(["Updated question", "Pushed answer", "live"]);
  });

  it("does not cache a gapped pending push during initial read and heals it via after_seq", async () => {
    vi.useFakeTimers();
    render();
    // Push arrives while readPage() is in flight, skipping seq 12..13.
    push({ items: [item("later-q", 15, "Later Q", "user"), item("later-a", 16, "Later A")], history: "v1", from_seq: 13, to_seq: 16 });
    await answer({ items: [item("question", 10, "Question", "user"), item("answer", 11, "Answer")], history: "v1", has_more: true, to_seq: 11 });
    expect(ids()).toEqual(["question", "answer", "later-q", "later-a"]);
    expect(readFeedCache(scope)).toBeNull();

    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=11");
    await answer({ items: [item("mid-q", 12, "Mid Q", "user"), item("mid-a", 13, "Mid A")], history: "v1", to_seq: 14 });
    expect(ids()).toEqual(["question", "answer", "mid-q", "mid-a", "later-q", "later-a"]);

    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["mid-q", "mid-a", "later-q", "later-a"]);
  });

  it("does not re-save a cached hole past page to_seq and schedules gap fill", async () => {
    vi.useFakeTimers();
    writeFeedCache(scope, saved({
      items: [item("question", 10, "Question", "user"), item("answer", 11, "Cached answer"), item("stale-later", 15, "Stale later")],
    }));
    render();
    await answer({ items: [item("question", 10, "Question", "user"), item("answer", 11, "Answer")], history: "v1", has_more: true, to_seq: 11 });
    expect(readFeedCache(scope)?.items.find((row) => row.id === "answer")?.text).toBe("Cached answer");

    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=11");
    await answer({ items: [item("mid-q", 12, "Mid Q", "user"), item("mid-a", 13, "Mid A")], history: "v1", to_seq: 15 });
    expect(ids()).toEqual(["question", "answer", "mid-q", "mid-a", "stale-later"]);

    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer", "mid-q", "mid-a", "stale-later"]);
    expect(readFeedCache(scope)?.items.find((row) => row.id === "answer")?.text).toBe("Answer");
  });

  it.each([
    { items: [item("rewritten", 1)], history: "v2", has_more: false },
    { items: [], history: "v1", has_more: false },
  ])("replaces stale cached history with an authoritative page: %j", async (page) => {
    writeFeedCache(scope, saved());
    render();
    await answer(page);
    expect(shown.items).toEqual(page.items);
    expect(readFeedCache(scope)?.items).toEqual(page.items);
  });

  it("merges older pages into continuous memory cache without persisting expanded folds", async () => {
    vi.useFakeTimers();
    const fold: Item = { id: "fold", seq: 11, role: "assistant", kind: "fold", fold: { through_seq: 15, items: 4, tools: 4, thoughts: 0 } };
    render();
    await answer({ items: [item("question", 10, "Question", "user"), fold, item("answer", 16)], has_more: true, history: "v1", to_seq: 16 });
    act(() => { void shown.loadEarlier(); });
    await answer({ items: [item("older", 1, "Older question", "user")], has_more: false, history: "v1" });
    act(() => { void shown.expandFold(fold); });
    await answer({ items: [{ ...item("tool", 12), kind: "tool_use", tool_name: "Read" }] });
    expect(ids()).toEqual(["older", "question", "tool", "answer"]);
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    // Continuous memory cache keeps the earlier page while keeping expanded fold details unpersisted.
    expect(readMemoryPage(scope, "m", "main")?.items.map((row) => row.id)).toEqual(["older", "question", "fold", "answer"]);
    expect(readMemoryPage(scope, "m", "main")?.hasMore).toBe(false);
    push({ items: [item("later", 17)], history: "v1", to_seq: 17 });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    expect(readMemoryPage(scope, "m", "main")?.items.map((row) => row.id)).toEqual(["older", "question", "fold", "answer", "later"]);
    expect(readFeedCache(scope)?.items.map((row) => row.id)).not.toContain("tool");
  });

  it("preserves fetched history, exhausted pagination and a manually expanded fold on a newest-page replay", async () => {
    vi.useFakeTimers();
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    act(() => { void shown.loadEarlier(); });
    await answer({ items: [item("old", 1, "Old turn", "user")], history: "v1", has_more: false });
    const fold: Item = { id: "fold", seq: 15, role: "assistant", kind: "fold", fold: { through_seq: 16, items: 1, tools: 1, thoughts: 0 } };
    const newest = [item("u2", 12, "Next", "user"), item("a2", 13), item("u3", 14, "Last", "user"), fold, item("a3", 17)];
    push({ items: newest, history: "v1", from_seq: 11, to_seq: 17 });
    act(() => { void shown.expandFold(fold); });
    await answer({ items: [{ ...item("tool", 16), kind: "tool_use", tool_name: "Read" }] });
    push({ items: newest, history: "v1", has_more: true, to_seq: 17 });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS); });
    expect(ids()).toEqual(["old", "question", "answer", "u2", "a2", "u3", "tool", "a3"]);
    expect(shown.hasMore).toBe(false);
    expect(readFeedCache(scope)?.items.map(i => i.id)).toContain("fold");
  });

  it("does not hydrate or write a non-main conversation", async () => {
    writeFeedCache(scope, saved());
    const before = readFeedCache(scope);
    render({ main: false });
    expect(shown.items).toEqual([]);
    expect(shown.loading).toBe(true);
    await answer({ items: [item("other", 1)] });
    expect(readFeedCache(scope)).toEqual(before);
  });

  it("does not hydrate another session or manager", () => {
    writeFeedCache(scope, saved());
    render({ sid: "other" });
    expect(shown.items).toEqual([]);
    render({ sid: "main", manager: "other-manager" });
    expect(shown.items).toEqual([]);
  });

  it("drops a pending old-account response after the auth scope changes", async () => {
    writeFeedCache(scope, saved());
    render();
    clearFeedCache();
    localStorage.setItem("persona.token", "another-test-credential");
    scope = feedCacheScope()!;
    render();
    await answer({ items: [item("private-old", 1)] });
    expect(shown.items).toEqual([]);
    expect(readFeedCache(scope)).toBeNull();
    await answer({ items: [item("new-account", 1)] });
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["new-account"]);
  });

  it("does not recreate the old main cache after the store accepts a different main", async () => {
    writeFeedCache(scope, saved());
    render();
    Object.assign(getState(), { assistant: { main: "new-main", machine_id: "m", conversations: [] } });
    // The store discards this cache before notifying React; the old request can finish in between.
    const { discardFeedCache } = await import("../../lib/feed-cache");
    discardFeedCache(scope);
    await answer({ items: saved().items, history: "v1" });
    expect(readFeedCache(scope)).toBeNull();
  });

  it("does not write the old manager's feed after a manager switch", async () => {
    writeFeedCache(scope, saved());
    render();
    chooseManager("another-manager");
    const before = readFeedCache(scope);
    await answer({ items: [item("old-manager", 20)], history: "v1" });
    expect(readFeedCache(scope)).toEqual(before);
  });

  it("ignores a stale HTTP response that resolves during a rewrite push", async () => {
    writeFeedCache(scope, saved());
    render();
    await act(async () => {
      listener!.items!({ machine_id: "m", session_id: "main", items: [], history: "v2" });
      calls.shift()!.resolve({ items: saved().items, history: "v1" });
    });
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.loading).toBe(false);
    expect(readFeedCache(scope)).toBeNull();
    await answer({ items: [item("new-history", 1)], history: "v2" });
    expect(ids()).toEqual(["new-history"]);
  });

  it("keeps the visible page on rewrite and read failure without caching stale history", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true });
    push({ items: [item("new-history", 1, "preliminary")], history: "v2" });
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.loading).toBe(false);
    expect(readFeedCache(scope)).toBeNull();
    push({ items: [item("during-read", 2)], history: "v2", to_seq: 2 });
    await fail();
    expect(ids()).toEqual(["question", "answer"]);
    act(() => shown.reload());
    await answer({ items: [item("new-history", 1)], history: "v2", to_seq: 1 });
    expect(ids()).toEqual(["new-history", "during-read"]);
    expect(shown.items[0].text).toBe("new-history");
    expect(shown.history).toBe("v2");
  });

  it("buffers replacement pushes across reconnect and ignores superseded histories and earlier HTTP replies", async () => {
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [item("v2", 20)], history: "v2", to_seq: 20 });
    const obsolete = calls.shift()!;
    push({ items: [], history: "v3" });
    push({ items: [item("later", 3)], history: "v3", to_seq: 3 });
    push({ items: [item("backlog", 1)], history: "v3", to_seq: 1, has_more: false });
    expect(ids()).toEqual(["question", "answer"]);
    await act(async () => obsolete.resolve({ items: [item("obsolete", 6)], history: "v2" }));
    expect(ids()).toEqual(["question", "answer"]);
    await answer({ items: [item("backlog", 1), item("second", 2)], history: "v3", to_seq: 2 });
    expect(ids()).toEqual(["backlog", "second", "later"]);
  });

  it("resolves a first-read history conflict without retrying indefinitely or merging the wrong push", async () => {
    render();
    push({ items: [item("unconfirmed", 8)], history: "v1", to_seq: 8 });
    await answer({ items: [item("new-file", 1)], history: "v2", to_seq: 1 });
    expect(calls).toHaveLength(1);
    await answer({ items: [item("new-file", 1)], history: "v2", to_seq: 1 });
    expect(ids()).toEqual(["new-file"]);
    expect(calls).toHaveLength(0);
  });

  it("checks the newest page on reconnect even if the rewritten file has no lines beyond the old cursor", async () => {
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    act(() => listener!.reconnected!());
    expect(ids()).toEqual(["question", "answer"]);
    expect(calls[0].path).toContain("turns=2");
    await answer({ items: [item("short-file", 1)], history: "v2", to_seq: 1 });
    expect(ids()).toEqual(["short-file"]);
    expect(listener!.watchCursor?.()).toBe(1);
  });

  it("recovers a failed replacement from a newest-page replay and isolates a later session switch", async () => {
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    push({ items: [], history: "v2" });
    await fail();
    expect(ids()).toEqual(["question", "answer"]);
    push({ items: [item("replacement", 1)], history: "v2", has_more: false, to_seq: 1 });
    expect(ids()).toEqual(["replacement"]);
    push({ items: [], history: "v3" });
    render({ sid: "other" });
    await answer({ items: [item("late-old", 1)], history: "v3" });
    expect(ids()).toEqual([]);
    await answer({ items: [item("other-session", 1)] });
    expect(ids()).toEqual(["other-session"]);
  });

  it("does not merge a pre-page replay without the pending history token into a replacement", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [], history: "v2" });
    expect(calls).toHaveLength(1); // the replacement's newest page is still on its way
    // An older node's backlog carries no history token: this pre-page replay still describes the superseded file.
    push({ items: [item("old-opening", 1, "Old opening"), item("old-tail", 2, "Old tail")], from_seq: 0, to_seq: 11, has_more: true });
    expect(ids()).toEqual(["question", "answer"]); // the kept view must not change while replacing
    await answer({ items: [item("new-history", 1)], history: "v2", has_more: false, to_seq: 1 });
    expect(ids()).toEqual(["new-history"]);
    expect(shown.history).toBe("v2");
  });

  it("drops every chunk of a split untagged backlog while a replacement is in flight", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [], history: "v2" });
    expect(calls).toHaveLength(1); // the replacement's newest page is still on its way
    // A span-less node's oversized backlog is split at the 512 KiB frame budget. Every chunk keeps
    // backlog=true, but only the first carries has_more; no chunk names a history. Both describe the
    // superseded file, so neither may reach the replacement's pending pushes.
    push({ items: [item("old-opening", 1, "Old opening")], backlog: true, has_more: true });
    push({ items: [item("old-tail", 2, "Old tail")], backlog: true });
    expect(ids()).toEqual(["question", "answer"]); // the kept view must not change while replacing
    await answer({ items: [item("new-history", 1)], history: "v2", has_more: false, to_seq: 1 });
    expect(ids()).toEqual(["new-history"]); // the continuation chunk must not merge in as a pending push
    expect(shown.history).toBe("v2");
  });

  it("accepts split continuation chunks that carry the pending history token", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [], history: "v2" });
    // A modern node tags every split chunk with the span: the same backlog flag is safe to accept here.
    push({ items: [item("replay-head", 1, "Replay head")], history: "v2", backlog: true, has_more: false, from_seq: 0, to_seq: 1 });
    push({ items: [item("replay-tail", 2, "Replay tail")], history: "v2", backlog: true, from_seq: 1, to_seq: 2 });
    await answer({ items: [item("new-history", 3, "New history")], history: "v2", has_more: false, to_seq: 3 });
    expect(ids()).toEqual(["replay-head", "replay-tail", "new-history"]);
    expect(shown.history).toBe("v2");
  });

  it("still buffers live pushes without the backlog flag during a replacement", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [], history: "v2" });
    // A live push frame carries neither backlog nor has_more: it is a genuine new item, not a replay.
    push({ items: [item("live-late", 5, "Live late item")], to_seq: 5 });
    await answer({ items: [item("new-history", 1, "New history")], history: "v2", has_more: false, to_seq: 1 });
    expect(ids()).toEqual(["new-history", "live-late"]);
  });

  it("keeps the committed view when a history-less empty replay precedes a failed replacement read", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [], history: "v2" });
    // An empty pre-page replay from the old watch cannot stand in for the replacement's page.
    push({ items: [], from_seq: 0, to_seq: 0, has_more: false });
    await fail();
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.hasMore).toBe(true);
  });

  it("accepts a pre-page replay that carries the pending history token", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });
    push({ items: [], history: "v2" });
    push({ items: [item("replacement", 1)], history: "v2", from_seq: 0, to_seq: 1, has_more: false });
    await fail();
    expect(ids()).toEqual(["replacement"]);
    expect(shown.history).toBe("v2");
  });

  it("drops pre-window multi-frame from_seq: 0 replay with a new history during replacement and ignores later early chunks", async () => {
    const yesterday = "2026-05-01T08:00:00Z";
    const todayStart = "2026-05-02T10:00:00Z";
    const todayEnd = "2026-05-02T10:05:00Z";
    const initialV1 = [
      { ...item("v1-q", 4900, "Prior question", "user"), ts: todayStart },
      { ...item("v1-a", 5000, "Prior answer"), ts: todayEnd },
    ];
    writeFeedCache(scope, saved({ items: initialV1, hasMore: true, history: "v1" }));
    render();
    await answer({ items: initialV1, history: "v1", has_more: true, to_seq: 5000 });

    // Multi-frame from_seq: 0 replay carrying the new history arrives while GET /items?turns=2 is in flight.
    push({
      history: "v2", from_seq: 0, to_seq: 100,
      items: [
        { ...item("old-1", 1, "Yesterday prompt", "user"), ts: yesterday },
        { ...item("old-100", 100, "Yesterday reply"), ts: "2026-05-01T08:05:00Z" },
      ],
    });
    expect(calls).toHaveLength(1);
    expect(ids()).toEqual(["v1-q", "v1-a"]);
    push({
      history: "v2", from_seq: 100, to_seq: 200,
      items: [
        { ...item("old-101", 101, "Yesterday prompt 2", "user"), ts: "2026-05-01T09:00:00Z" },
        { ...item("old-200", 200, "Yesterday reply 2"), ts: "2026-05-01T09:05:00Z" },
      ],
    });

    const fold: Item = {
      id: "work-4901", seq: 4901, role: "assistant", kind: "fold", ts: "2026-05-02T10:01:00Z",
      fold: { items: 98, tools: 4, thoughts: 1, through_seq: 4999 },
    };
    await answer({
      history: "v2", has_more: true, to_seq: 5000,
      items: [
        { ...item("q-4900", 4900, "Today prompt", "user"), ts: todayStart },
        fold,
        { ...item("a-5000", 5000, "Today answer"), ts: todayEnd },
      ],
    });

    expect(ids()).toEqual(["q-4900", "work-4901", "a-5000"]);
    expect(shown.history).toBe("v2");
    expect(shown.hasMore).toBe(true);
    const from = loadedFrom(shown.items);
    expect(from).toBe(Date.parse(todayStart));
    const feed: FeedItem[] = [
      { id: "old-task", conversation: "main", at: "2026-05-01T12:00:00Z", kind: "task", ref: "todo-old" },
      { id: "today-task", conversation: "main", at: "2026-05-02T10:03:00Z", kind: "task", ref: "todo-today" },
    ];
    const displayedFeedIDs = displayLines(chatLines(shown.items), feed, from)
      .filter((line) => line.kind === "feed")
      .map((line) => line.item.id);
    expect(displayedFeedIDs).toEqual(["today-task"]);

    // Subsequent early and straddling replay chunks must not prepend into the partial window or break folds.
    push({ history: "v2", from_seq: 200, to_seq: 300, items: [{ ...item("old-201", 201, "Old"), ts: yesterday }] });
    push({ history: "v2", from_seq: 400, to_seq: 500, items: [{ ...item("old-401", 401, "Old"), ts: yesterday }] });
    push({
      history: "v2", from_seq: 4800, to_seq: 4950,
      items: [
        { ...item("old-4801", 4801, "Pre-window"), ts: yesterday },
        { ...item("folded-4910", 4910, "Folded step"), kind: "tool_use", tool_name: "Read", ts: "2026-05-02T10:02:00Z" },
      ],
    });
    push({
      history: "v2", from_seq: 4950, to_seq: 5000,
      items: [{ ...item("a-5000", 5000, "Today answer"), ts: todayEnd }],
    });

    expect(ids()).toEqual(["q-4900", "work-4901", "a-5000"]);
    expect(loadedFrom(shown.items)).toBe(Date.parse(todayStart));
    expect(shown.hasMore).toBe(true);

    // Genuine live tail pushes and manual loadEarlier continue to work normally.
    push({ history: "v2", from_seq: 5000, to_seq: 5001, items: [{ ...item("live-5001", 5001, "Follow-up", "user"), ts: "2026-05-02T10:06:00Z" }] });
    expect(ids()).toEqual(["q-4900", "work-4901", "a-5000", "live-5001"]);

    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=4900");
    await answer({ items: [{ ...item("older-4850", 4850, "Earlier turn", "user"), ts: "2026-05-02T09:00:00Z" }], history: "v2", has_more: true });
    expect(ids()).toEqual(["older-4850", "q-4900", "work-4901", "a-5000", "live-5001"]);
  });

  it("preserves a genuine live tail push buffered alongside pre-window from_seq: 0 replay chunks during replacement", async () => {
    writeFeedCache(scope, saved({ hasMore: true, history: "v1" }));
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });

    push({ history: "v2", from_seq: 0, to_seq: 100, items: [item("old-1", 1, "Yesterday", "user")] });
    push({ history: "v2", from_seq: 5000, to_seq: 5001, items: [item("live-5001", 5001, "Live tail", "user")] });
    push({ history: "v2", from_seq: 100, to_seq: 200, items: [item("old-101", 101, "Yesterday 2", "user")] });

    await answer({
      history: "v2", has_more: true, to_seq: 5000,
      items: [item("q-4900", 4900, "Newest prompt", "user"), item("a-5000", 5000, "Newest answer")],
    });

    expect(ids()).toEqual(["q-4900", "a-5000", "live-5001"]);
    push({ history: "v2", from_seq: 200, to_seq: 300, items: [item("old-201", 201, "Yesterday 3")] });
    expect(ids()).toEqual(["q-4900", "a-5000", "live-5001"]);
  });

  it("ignores gapped early replay continuation frames while has_more is true", async () => {
    const today = "2026-05-02T10:00:00Z";
    const page = [
      { ...item("q-4900", 4900, "Today", "user"), ts: today },
      { ...item("a-5000", 5000, "Answer"), ts: "2026-05-02T10:01:00Z" },
    ];
    writeFeedCache(scope, saved({ items: page, hasMore: true, history: "v1" }));
    render();
    await answer({ items: page, history: "v1", has_more: true, to_seq: 5000 });

    push({
      history: "v1", from_seq: 100, to_seq: 200,
      items: [{ ...item("old-101", 101, "Yesterday", "user"), ts: "2026-05-01T08:00:00Z" }],
    });
    expect(ids()).toEqual(["q-4900", "a-5000"]);
    expect(loadedFrom(shown.items)).toBe(Date.parse(today));
  });

  it("reloads instead of committing a partial from_seq: 0 frame carrying has_more: true on a history change", async () => {
    writeFeedCache(scope, saved({ hasMore: true, history: "v1" }));
    render();
    await answer({ items: saved().items, history: "v1", has_more: true, to_seq: 11 });

    push({ history: "v2", from_seq: 0, to_seq: 2, has_more: true, items: [item("early-1", 1, "Old", "user")] });
    expect(ids()).toEqual(["question", "answer"]);
    expect(calls).toHaveLength(1);

    await answer({
      history: "v2", has_more: true, to_seq: 51,
      items: [item("q-50", 50, "Latest", "user"), item("a-51", 51, "Reply")],
    });
    expect(ids()).toEqual(["q-50", "a-51"]);
    expect(shown.history).toBe("v2");
  });

  it("drops an older page that resolves after a rewrite push but before effect cleanup", async () => {
    render();
    await answer({ items: saved().items, history: "v1", has_more: true });
    let read!: Promise<symbol | undefined>;
    act(() => { read = shown.loadEarlier(); });
    const older = calls.shift()!;
    expect(older.path).toContain("before_seq=10");

    await act(async () => {
      listener!.items!({ machine_id: "m", session_id: "main", items: [], history: "v2" });
      expect(calls).toHaveLength(1); // the same socket is already collecting replacement history
      older.resolve({ items: [item("stale-older", 5)], history: "v1", has_more: true });
      expect(await read).toBeUndefined();
    });

    expect(renders.some(({ ids }) => ids.includes("stale-older"))).toBe(false);
    await answer({ items: [item("replacement", 1)], history: "v2" });
    expect(ids()).toEqual(["replacement"]);
    expect(shown.loadingEarlier).toBe(false);
  });

  it("retains the visible page when an older read finds a rewrite and the replacement fails", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: saved().items, history: "v1", has_more: true });
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=10");
    await answer({ items: [item("older-v2", 1)], history: "v2", has_more: true });
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.loading).toBe(false);
    expect(readFeedCache(scope)).toBeNull();
    await fail();
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.loading).toBe(false);
    expect(readFeedCache(scope)).toBeNull();
  });

  it("saves a multi-page gap fill only after the continuation closes", async () => {
    vi.useFakeTimers();
    render();
    await answer({ items: [item("u100", 100, "u100", "user")], history: "v1", to_seq: 100 });
    push({ items: [item("u150", 150, "u150", "user")], history: "v1", from_seq: 150, to_seq: 150 });
    await act(async () => { vi.advanceTimersByTime(1600); await Promise.resolve(); });
    expect(calls[0].path).toContain("after_seq=100");
    await answer({
      items: [item("u110", 110, "u110", "user"), item("u111", 111, "u111", "user")],
      history: "v1", to_seq: 111, more_after: true,
    });
    expect(calls[0].path).toContain("after_seq=111");
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["u100"]);

    calls.shift(); // leave the continuation unanswered while the chat remounts
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    render();
    await answer({
      items: [item("u140", 140, "u140", "user"), item("u141", 141, "u141"), item("u150", 150, "u150", "user")],
      history: "v1", to_seq: 150, has_more: true,
    });
    await settle();
    expect(calls[0].path).toContain("turns=2");
    await answer({
      items: [item("u140", 140, "u140", "user"), item("u141", 141, "u141"), item("u150", 150, "u150", "user")],
      history: "v1", to_seq: 150, has_more: true,
    });
    expect(ids()).toEqual(["u140", "u141", "u150"]);
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=140");
  });

  it("coalesces rapid WS item pushes into one deferred write and schedules via requestIdleCallback when available", async () => {
    vi.useFakeTimers();
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    expect(setItemSpy).toHaveBeenCalledTimes(1);
    setItemSpy.mockClear();

    for (let seq = 12; seq <= 21; seq++) {
      push({ items: [item(`live-${seq}`, seq)], history: "v1", from_seq: seq - 1, to_seq: seq });
    }
    expect(setItemSpy).not.toHaveBeenCalled();
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS - 1); });
    expect(setItemSpy).not.toHaveBeenCalled();
    act(() => { vi.advanceTimersByTime(1); });
    expect(setItemSpy).toHaveBeenCalledTimes(1);
    expect(readFeedCache(scope)?.items.at(-1)?.id).toBe("live-21");

    // When requestIdleCallback is available, the timer hands off serialization to an idle slot.
    setItemSpy.mockClear();
    const idleCallbacks: IdleRequestCallback[] = [];
    const origRic = window.requestIdleCallback;
    const origCic = window.cancelIdleCallback;
    window.requestIdleCallback = vi.fn((cb: IdleRequestCallback) => {
      idleCallbacks.push(cb);
      return idleCallbacks.length;
    }) as typeof window.requestIdleCallback;
    window.cancelIdleCallback = vi.fn();
    try {
      push({ items: [item("idle-22", 22)], history: "v1", from_seq: 21, to_seq: 22 });
      push({ items: [item("idle-23", 23)], history: "v1", from_seq: 22, to_seq: 23 });
      act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS); });
      expect(window.requestIdleCallback).toHaveBeenCalledTimes(1);
      expect(setItemSpy).not.toHaveBeenCalled();
      act(() => { idleCallbacks[0]({ didTimeout: false, timeRemaining: () => 50 }); });
      expect(setItemSpy).toHaveBeenCalledTimes(1);
      expect(readFeedCache(scope)?.items.at(-1)?.id).toBe("idle-23");
    } finally {
      window.requestIdleCallback = origRic;
      window.cancelIdleCallback = origCic;
    }
  });

  it("flushes pending live writes on hidden tab, pagehide and unmount without duplicate writes", async () => {
    vi.useFakeTimers();
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    setItemSpy.mockClear();

    push({ items: [item("hide-12", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    const visSpy = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    expect(setItemSpy).toHaveBeenCalledTimes(1);
    expect(readFeedCache(scope)?.items.at(-1)?.id).toBe("hide-12");
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(setItemSpy).toHaveBeenCalledTimes(1);
    visSpy.mockReturnValue("visible");

    push({ items: [item("pagehide-13", 13)], history: "v1", from_seq: 12, to_seq: 13 });
    act(() => { window.dispatchEvent(new Event("pagehide")); });
    expect(setItemSpy).toHaveBeenCalledTimes(2);
    expect(readFeedCache(scope)?.items.at(-1)?.id).toBe("pagehide-13");

    push({ items: [item("unmount-14", 14)], history: "v1", from_seq: 13, to_seq: 14 });
    act(() => root.unmount());
    expect(setItemSpy).toHaveBeenCalledTimes(3);
    expect(readFeedCache(scope)?.items.at(-1)?.id).toBe("unmount-14");
    root = createRoot(document.createElement("div"));
  });

  it("cancels pending deferred writes on rewrite, gap, deletion, logout, manager switch and main change", async () => {
    vi.useFakeTimers();
    // 1) Rewrite cancels pending write and keeps discarded cache empty.
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    push({ items: [item("pending-12", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    push({ items: [], history: "v2" });
    expect(readFeedCache(scope)).toBeNull();
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readFeedCache(scope)).toBeNull();
    await answer({ items: [item("v2-1", 1)], history: "v2", to_seq: 1 });

    // 2) Gap cancels an already-pending write so items after a hole are never persisted before gap fill.
    push({ items: [item("v2-2", 2)], history: "v2", from_seq: 1, to_seq: 2 });
    push({ items: [item("v2-50", 50)], history: "v2", from_seq: 50, to_seq: 50 });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS); });
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["v2-1"]);

    // 3) Manager switch prevents pending flush on unmount from overwriting storage.
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    const beforeSwitch = readFeedCache(scope);
    push({ items: [item("old-mgr-12", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    chooseManager("other-manager");
    act(() => root.unmount());
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readFeedCache(scope)).toEqual(beforeSwitch);

    // 4) Store switching to a new main prevents pending flush from recreating discarded cache.
    resetManagerChoice();
    root = createRoot(document.createElement("div"));
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    push({ items: [item("old-main-12", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    Object.assign(getState(), { assistant: { main: "new-main", machine_id: "m", conversations: [] } });
    const { discardFeedCache } = await import("../../lib/feed-cache");
    discardFeedCache(scope);
    act(() => root.unmount());
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readFeedCache(scope)).toBeNull();

    // 5) Logout / credential change prevents old pending write from persisting.
    Object.assign(getState(), { assistant: null });
    root = createRoot(document.createElement("div"));
    render();
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    push({ items: [item("secret-12", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    clearFeedCache();
    localStorage.setItem("persona.token", "another-credential");
    const nextScope = feedCacheScope()!;
    act(() => root.unmount());
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readFeedCache(nextScope)).toBeNull();

    // 6) Conversation deletion cancels pending write and keeps storage empty.
    clearFeedCache();
    localStorage.setItem("persona.token", "test-credential");
    scope = feedCacheScope()!;
    root = createRoot(document.createElement("div"));
    render({ sid: "deletable-main" });
    await answer({ items: saved().items, history: "v1", to_seq: 11 });
    push({ items: [item("del-12", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    act(() => { markConversationDeleted("m", "deletable-main"); });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readFeedCache(scope)).toBeNull();
  });

  it("keeps the existing snapshot when an oversized answer cannot be cached, then caches a bounded tail as small steps arrive", async () => {
    vi.useFakeTimers();
    writeFeedCache(scope, saved());
    render();
    await answer({
      items: [item("q1", 1, "Question", "user"), item("big", 2, "x".repeat(FEED_CACHE_MAX_BYTES + 4096))],
      history: "v1",
      to_seq: 2,
    });
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer"]);
    for (let seq = 3; seq <= 12; seq++) {
      push({ items: [item(`step-${seq}`, seq, `Step ${seq}`)], history: "v1", from_seq: seq - 1, to_seq: seq });
    }
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    const cached = readFeedCache(scope)!;
    expect(cached.items.at(-1)?.id).toBe("step-12");
    expect(cached.hasMore).toBe(true);
  });
});

describe("stale-while-revalidate freshness", () => {
  const stamp = 1_000_000;
  const cachedAt = (patch: Partial<FeedCache> = {}) => saved({ rev: 9, updatedAt: stamp, clearFloorSeq: 0, coveredSeq: 11, ...patch });

  it("renders a fresh cache silently at 0ms and reconciles in the background", async () => {
    writeFeedCache(scope, cachedAt());
    render({ rev: 9, updatedAt: new Date(stamp).toISOString() });
    expect(renders[0]).toEqual({ loading: false, ids: ["question", "answer"] });
    expect(shown.cacheRefreshing).toBe(false);
    expect(calls[0].path).toContain("after_seq=11");
    await answer({ items: [item("next", 12)], history: "v1", to_seq: 12 });
    await settle();
    expect(shown.cacheRefreshing).toBe(false);
    expect(ids()).toEqual(["question", "answer", "next"]);
  });

  it("keeps a stale cached page readable while surfacing refreshing until the tail read settles", async () => {
    writeFeedCache(scope, cachedAt({ rev: 4 }));
    render({ rev: 9, updatedAt: new Date(stamp).toISOString() });
    expect(renders[0]).toEqual({ loading: false, ids: ["question", "answer"] });
    expect(shown.loading).toBe(false);
    expect(shown.cacheRefreshing).toBe(true);
    expect(calls[0].path).toContain("after_seq=11");
    await answer({ items: [item("later", 12)], history: "v1", to_seq: 12 });
    await settle();
    expect(shown.cacheRefreshing).toBe(false);
    expect(ids()).toEqual(["question", "answer", "later"]);
    expect(readFeedCache(scope)).toMatchObject({ rev: 9 });
  });

  it("treats a materially newer session.updated_at as stale even when rev matches", () => {
    writeFeedCache(scope, cachedAt());
    render({ rev: 9, updatedAt: new Date(stamp + 60_000).toISOString() });
    expect(renders[0]).toEqual({ loading: false, ids: ["question", "answer"] });
    expect(shown.cacheRefreshing).toBe(true);
  });

  it("compares cached freshness against the sidebar store's live session row", () => {
    writeFeedCache(scope, cachedAt({ rev: 4 }));
    Object.assign(getState(), {
      sessions: {
        m: [{ machine_id: "m", session_id: "main", updated_at: new Date(stamp + 60_000).toISOString(), rev: 9 } as never],
      },
    });
    try {
      render();
      expect(renders[0]).toEqual({ loading: false, ids: ["question", "answer"] });
      expect(shown.cacheRefreshing).toBe(true);
    } finally {
      Object.assign(getState(), { sessions: {} });
    }
  });

  it("drops cached items at or before an advanced clear floor immediately so cleared history never flashes", () => {
    writeMemoryPage(scope, {
      machineID: "m", sessionID: "main", items: [item("old", 10, "Old"), item("kept", 20, "Kept")], hasMore: false, history: "v1", clearFloorSeq: 15,
    });
    render();
    expect(renders[0]).toEqual({ loading: false, ids: ["kept"] });
    expect(shown.items.map((row) => row.id)).toEqual(["kept"]);
  });

  it("invalidates the cached page at once when the clear floor advanced past all cached items", () => {
    writeMemoryPage(scope, {
      machineID: "m", sessionID: "main", items: [item("old", 10, "Old"), item("old2", 20, "Old2")], hasMore: false, history: "v1", clearFloorSeq: 50,
    });
    render();
    expect(renders[0]).toEqual({ loading: true, ids: [] });
    expect(shown.items).toEqual([]);
    expect(readMemoryPage(scope, "m", "main")).toBeNull();
  });

  it("drops stale cached items when the live clear boundary advanced past them", () => {
    writeMemoryPage(scope, {
      machineID: "m", sessionID: "main", items: [item("old", 10, "Old"), item("old2", 20, "Old2")], hasMore: false, history: "v1",
    });
    render({ clearFloorSeq: 50 });
    expect(renders[0]).toEqual({ loading: true, ids: [] });
    expect(readMemoryPage(scope, "m", "main")).toBeNull();
  });

  it("caches a heavy Assistant conversation at 0ms and hits by memory on switch", async () => {
    vi.useFakeTimers();
    render({ sid: "heavy", main: false });
    const heavy = [
      item("q1", 1, "Question", "user"),
      ...Array.from({ length: 99 }, (_, i) => item(`a-${i}`, i + 2, "x".repeat(3000))),
      item("q2", 200, "Question 2", "user"),
      ...Array.from({ length: 99 }, (_, i) => item(`b-${i}`, i + 201, "y".repeat(3000))),
    ];
    await answer({ history: "h1", items: heavy, to_seq: 299, has_more: false });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readMemoryPage(scope, "m", "heavy")?.items).toHaveLength(200);
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    render({ sid: "other", main: false });
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    calls.length = 0;
    render({ sid: "heavy", main: false });
    expect(renders[0].loading).toBe(false);
    expect(renders[0].ids).toHaveLength(200);
    expect(calls[0].path).toContain("after_seq=299");
  });

  it("caches a non-main Assistant conversation in memory without touching the main localStorage page", async () => {
    vi.useFakeTimers();
    const mainBefore = readFeedCache(scope);
    render({ sid: "pinned", main: false, cachedAssistant: true, manager: "" });
    await answer({ history: "p1", items: [item("pq", 1, "Pinned Q", "user"), item("pa", 2, "Pinned A")], to_seq: 2, has_more: false });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS * 2); });
    expect(readMemoryPage(scope, "m", "pinned")?.items.map((row) => row.id)).toEqual(["pq", "pa"]);
    expect(readFeedCache(scope)).toEqual(mainBefore);
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    calls.length = 0;
    render({ sid: "pinned", main: false, cachedAssistant: true, manager: "" });
    expect(renders[0]).toEqual({ loading: false, ids: ["pq", "pa"] });
  });

  it("wipes heavy and freshness metadata on logout and credential change", async () => {
    writeMemoryPage(scope, {
      machineID: "m", sessionID: "heavy", items: [item("q", 1, "Q", "user"), item("a", 2, "A")],
      hasMore: false, rev: 9, updatedAt: stamp, coveredSeq: 2, clearFloorSeq: 0,
    });
    expect(readMemoryPage(scope, "m", "heavy")).not.toBeNull();
    clearFeedCache();
    expect(readMemoryPage(scope, "m", "heavy")).toBeNull();
    localStorage.setItem("persona.token", "another-test-credential");
    expect(readFeedCache(scope)).toBeNull();
    expect(readMemoryPage(scope, "m", "heavy")).toBeNull();
    expect(readMemoryPage(feedCacheScope(), "m", "heavy")).toBeNull();
  });
});

describe("other chats' memory cache", () => {
  const page = { items: [item("question", 10, "Question", "user"), item("answer", 11, "Answer")], has_more: true, history: "v1", to_seq: 11 };
  const reopen = () => {
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    render({ sid: "agent", main: false });
  };
  const readOnce = async () => {
    render({ sid: "agent", main: false });
    await answer(page);
  };

  it("shows a chat read before at once, then refreshes it in the background", async () => {
    await readOnce();
    reopen();
    expect(renders[0]).toEqual({ ids: ["question", "answer"], loading: false });
    expect(shown.hasMore).toBe(true);
    expect(calls).toHaveLength(1);
    await answer({ ...page, items: [item("answer", 11, "Fresh answer"), item("next", 12)], to_seq: 12 });
    expect(ids()).toEqual(["question", "answer", "next"]);
    expect(shown.items[1].text).toBe("Fresh answer");
    expect(readMemoryPage(scope, "m", "agent")?.items.map((row) => row.id)).toEqual(["question", "answer", "next"]);
    expect(readFeedCache(scope)).toBeNull();
  });

  it("keeps the page through a failed read", async () => {
    await readOnce();
    reopen();
    await fail();
    expect(ids()).toEqual(["question", "answer"]);
    expect(shown.loading).toBe(false);
    expect(shown.error).toContain("offline");
  });

  it("merges live pushes over the page and remembers them", async () => {
    await readOnce();
    push({ items: [item("live", 12)], history: "v1", to_seq: 12 });
    reopen();
    expect(ids()).toEqual(["question", "answer", "live"]);
  });

  it("does not show a page across a hole in the transcript", async () => {
    await readOnce();
    reopen();
    await answer({ items: [item("q2", 40, "Later question", "user"), item("a2", 41)], has_more: true, history: "v1", to_seq: 41 });
    await settle();
    expect(calls[0].path).toContain("turns=2");
    await answer({ items: [item("q2", 40, "Later question", "user"), item("a2", 41)], has_more: true, history: "v1", to_seq: 41 });
    expect(ids()).toEqual(["q2", "a2"]);
    expect(shown.hasMore).toBe(true);
  });

  it("lets a fold of the refreshed page stand for raw work the page held", async () => {
    await readOnce();
    const step: Item = { id: "tool", seq: 12, role: "assistant", kind: "tool_use", tool_use_id: "t1" };
    push({ items: [step], history: "v1", to_seq: 12 }); // still running when the reader left
    reopen();
    expect(ids()).toEqual(["question", "answer", "tool"]);
    const fold: Item = { id: "fold:tool", seq: 12, role: "assistant", kind: "fold", fold: { items: 9, tools: 4, thoughts: 1, through_seq: 20 } };
    await answer({ items: [item("question", 10, "Question", "user"), item("answer", 11), fold, item("done", 21)], has_more: true, history: "v1", to_seq: 21 });
    await settle();
    expect(ids()).toEqual(["question", "answer", "fold:tool", "done"]);
  });

  it("drops an older page still on its way when the refresh leaves a hole", async () => {
    await readOnce();
    await act(async () => { void shown.loadEarlier(); await Promise.resolve(); });
    expect(shown.loadingEarlier).toBe(true);
    reopen();
    expect(shown.loadingEarlier).toBe(false);
    await answer({ items: [item("q2", 40, "Later question", "user"), item("a2", 41)], has_more: true, history: "v1", to_seq: 41 }, 1);
    await settle();
    await answer({ items: [item("q2", 40, "Later question", "user"), item("a2", 41)], has_more: true, history: "v1", to_seq: 41 }, 1);
    await answer({ items: [item("older", 5, "Older", "user")], has_more: false }, 0);
    expect(ids()).toEqual(["q2", "a2"]);
    expect(shown.hasMore).toBe(true);
  });

  it("does not remember a push that lost the items before it", async () => {
    await readOnce();
    push({ items: [item("after-gap", 50)], history: "v1", from_seq: 30, to_seq: 50 });
    expect(ids()).toContain("after-gap");
    reopen();
    expect(ids()).toEqual(["question", "answer"]);
  });

  it("forgets a page whose transcript was rewritten", async () => {
    await readOnce();
    push({ items: [], history: "v2" });
    expect(readMemoryPage(scope, "m", "agent")).toBeNull();
  });

  it("does not overwrite the cached page with a degraded partial durable fallback", async () => {
    writeFeedCache(scope, saved());
    render();
    await answer({ items: [item("question", 10, "Question", "user")], has_more: true, history: "v1", to_seq: 10, partial: true, fallback: true });
    expect(shown.partial).toBe(true);
    expect(shown.notLive).toBe(true);
    // Preserves the newer cached answer in storage instead of replacing it with the truncated partial page.
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer"]);
  });
});

describe("recovering from a failed first read", () => {
  it("takes has_more from the replay, so older history can still load", async () => {
    render({ sid: "agent", main: false });
    await fail();
    expect(shown.hasMore).toBe(false);
    push({ items: [item("question", 10, "Question", "user")], history: "v1", to_seq: 10, backlog: true, has_more: true });
    expect(shown.hasMore).toBe(true);
    expect(shown.error).toBe("");
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=10");
  });

  it("does not join a cached page to a replay that starts after it", async () => {
    writeFeedCache(scope, saved());
    render();
    await fail();
    push({ items: [item("later", 30)], history: "v1", to_seq: 30, backlog: true, has_more: true });
    expect(ids()).toEqual(["later"]);
  });

  it("advances covered cursor on live pushes after a partial first read without false gaps", async () => {
    vi.useFakeTimers();
    render({ sid: "agent", main: false });
    await answer({ items: [item("question", 10, "Question", "user")], has_more: true, history: "v1", to_seq: 10, partial: true, fallback: true });
    push({ items: [item("a1", 11)], history: "v1", from_seq: 10, to_seq: 11 });
    push({ items: [item("a2", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=12");
    await answer({ items: [], history: "v1", to_seq: 12 });
    expect(shown.partial).toBe(false);
    expect(shown.notLive).toBe(false);
  });

  it("advances covered cursor and detects real gaps on live pushes after a failed first read", async () => {
    vi.useFakeTimers();
    render({ sid: "agent", main: false });
    await fail();
    push({ items: [item("u1", 1, "Hi", "user")], history: "v1", from_seq: 0, to_seq: 1 });
    push({ items: [item("a1", 2)], history: "v1", from_seq: 1, to_seq: 2 });
    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls).toHaveLength(0);

    push({ items: [item("a3", 6)], history: "v1", from_seq: 5, to_seq: 6 });
    await act(async () => void vi.advanceTimersByTime(1500));
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=2");
    expect((readMemoryPage(scope, "m", "agent")?.items ?? []).map((row) => row.id)).not.toContain("a3");
  });
});

describe("main cache identity resolved after mount", () => {
  const first = { history: "v1", items: [item("question", 10, "Question", "user"), item("answer", 11, "Answer")], to_seq: 11, has_more: false };

  it("mirrors the page to main localStorage once a linked chat is known to be main", async () => {
    vi.useFakeTimers();
    writeFeedCache(scope, saved({ items: [item("stale", 1, "Stale")], history: "v0" }));
    render({ cacheMain: false });
    expect(renders[0]).toEqual({ loading: true, ids: [] });
    await answer(first);
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    expect(readMemoryPage(scope, "m", "main")?.items.map((row) => row.id)).toEqual(["question", "answer"]);
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["stale"]);
    render({ cacheMain: true });
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer"]);
    push({ items: [item("next", 12)], history: "v1", from_seq: 11, to_seq: 12 });
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer", "next"]);
  });

  it("drops a stale main snapshot cleared before the chat was known to be main", async () => {
    vi.useFakeTimers();
    writeFeedCache(scope, saved({ items: [item("stale", 1, "Stale")], history: "v0" }));
    render({ cacheMain: false });
    await answer(first);
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    push({ history: "v2", items: [], clear_floor_seq: 50 });
    expect(readMemoryPage(scope, "m", "main")).toBeNull();
    render({ cacheMain: true });
    expect(readFeedCache(scope)).toBeNull();
    await answer({ history: "v2", items: [], to_seq: 50, has_more: false, clear_floor_seq: 50 });
  });

  it("drops the main snapshot when a chat already known to be main is cleared", async () => {
    vi.useFakeTimers();
    render({ cacheMain: false });
    await answer(first);
    await act(async () => void vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100));
    render({ cacheMain: true });
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer"]);
    push({ history: "v2", items: [], clear_floor_seq: 50 });
    const after = readFeedCache(scope);
    expect(after?.items ?? []).toEqual([]);
    expect(after?.clearFloorSeq).toBe(50);
    await answer({ history: "v2", items: [], to_seq: 50, has_more: false, clear_floor_seq: 50 });
  });
});

describe("Batch 2 cached continuation and reconcile fencing", () => {
  const seedComplete = (patch: Partial<FeedCache> = {}) =>
    writeFeedCache(scope, saved({
      items: [item("question", 10, "Question", "user"), item("answer", 11, "Cached answer")],
      hasMore: false, history: "v1", coveredSeq: 11, clearFloorSeq: 0, rev: 9, updatedAt: 1_000_000,
      ...patch,
    }));

  it("continues a multi-page cold backlog with no pushes and keeps the complete snapshot until catch-up closes", async () => {
    vi.useFakeTimers();
    seedComplete();
    render();
    expect(calls[0].path).toContain("after_seq=11");

    await answer({ history: "v1", items: [item("p1-12", 12), item("p1-13", 13)], to_seq: 13, from_seq: 11, more_after: true });
    await settle();
    // The partial first page must not overwrite the last complete cached snapshot.
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer"]);
    expect(readFeedCache(scope)?.coveredSeq).toBe(11);

    // The continuation requirement survives the unified commit and schedules the follow-up fetch.
    await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=13");

    await answer({ history: "v1", items: [item("p2-14", 14), item("p2-15", 15)], to_seq: 15, more_after: true });
    expect(calls[0].path).toContain("after_seq=15");
    await answer({ history: "v1", items: [item("p3-16", 16)], to_seq: 16, more_after: false });
    await act(async () => { await vi.advanceTimersByTimeAsync(FEED_CACHE_SAVE_MS + 100); });

    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual([
      "question", "answer", "p1-12", "p1-13", "p2-14", "p2-15", "p3-16",
    ]);
    expect(readFeedCache(scope)?.coveredSeq).toBe(16);
  });

  it("continues the cold backlog in read-only mode", async () => {
    vi.useFakeTimers();
    seedComplete();
    render({ readOnly: true });
    expect(calls[0].path).toContain("after_seq=11");

    await answer({ history: "v1", items: [item("p1-12", 12), item("p1-13", 13)], to_seq: 13, more_after: true });
    await settle();
    expect(readFeedCache(scope)?.coveredSeq).toBe(11);

    await act(async () => { await vi.advanceTimersByTimeAsync(1600); });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("after_seq=13");
    await answer({ history: "v1", items: [item("p2-14", 14)], to_seq: 14, more_after: false });
    await act(async () => { await vi.advanceTimersByTimeAsync(FEED_CACHE_SAVE_MS + 100); });
    expect(readFeedCache(scope)?.coveredSeq).toBe(14);
  });

  it("refetches the authoritative latest page on a same-generation tail shrink while keeping the old frame", async () => {
    seedComplete();
    render();
    await answer({ history: "v1", items: [], to_seq: 8 });
    await settle();

    // The rendered cached frame stays visible until the authoritative page commits.
    expect(ids()).toEqual(["question", "answer"]);
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("turns=2");

    await answer({ history: "v1", items: [item("fresh-1", 1, "Fresh", "user")], to_seq: 1, has_more: false });
    await settle();
    expect(ids()).toEqual(["fresh-1"]);
  });

  it("falls back to the authoritative page when the lazy reconcile chunk fails to load and never commits an empty delta", async () => {
    const runner = feedCacheRunner as Required<typeof feedCacheRunner>;
    const originalRun = runner.run;
    vi.spyOn(runner, "run").mockImplementation((op: number, ...args: unknown[]) => {
      if (op === 6) return Promise.resolve(undefined); // lazy reconciliation module failed to load
      return originalRun(op, ...args);
    });

    seedComplete();
    render();
    // An empty delta is the dangerous case: it must not become a full-page commit that wipes the cache.
    await answer({ history: "v1", items: [], to_seq: 11 });
    await settle();

    expect(ids()).toEqual(["question", "answer"]);
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("turns=2");
    expect(readFeedCache(scope)?.items.map((row) => row.id)).toEqual(["question", "answer"]);

    await answer({ history: "v1", items: [item("fresh-12", 12)], to_seq: 12, has_more: false });
    await settle();
    expect(ids()).toEqual(["fresh-12"]);
  });

  it("ignores a stale reconcile result when a clear lands while reconciliation is pending and keeps the frame hidden", async () => {
    let resolveReconcile: (verdict: unknown) => void = () => {};
    const held = new Promise((resolve) => { resolveReconcile = resolve; });
    const runner = feedCacheRunner as Required<typeof feedCacheRunner>;
    const originalRun = runner.run;
    vi.spyOn(runner, "run").mockImplementation((op: number, ...args: unknown[]) => {
      if (op === 6) return held;
      return originalRun(op, ...args);
    });

    seedComplete();
    render();
    await answer({ history: "v1", items: [item("late-12", 12)], to_seq: 12 });
    await act(async () => { await Promise.resolve(); await Promise.resolve(); });

    // Clear arrives while the lazy reconciliation is still in flight.
    act(() => shown.applyClear!("v2", 20));
    expect(ids()).toEqual([]);
    // The clear rewrites the snapshot as an empty page at the new floor; the stale items must not survive it.
    expect(readFeedCache(scope)?.items ?? []).toEqual([]);
    expect(readFeedCache(scope)?.clearFloorSeq).toBe(20);
    // The clear's authoritative read is queued.
    expect(calls.some((call) => call.path.includes("turns=2"))).toBe(true);

    // The stale reconciliation resolves afterwards; it must not resurrect the cleared frame.
    await act(async () => {
      resolveReconcile({ status: "merged", page: { history: "v1", items: [item("late-12", 12)], to_seq: 12 } });
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(ids()).toEqual([]);

    const authoritative = calls.find((call) => call.path.includes("turns=2"))!;
    await act(async () => { authoritative.resolve({ history: "v2", items: [item("after-clear-21", 21)], to_seq: 21, clear_floor_seq: 20, has_more: false }); });
    await settle();
    expect(ids()).toEqual(["after-clear-21"]);
  });

  it("hides the frame immediately when the conversation is removed during a cold reconcile", async () => {
    seedComplete();
    render();
    expect(calls[0].path).toContain("after_seq=11");
    act(() => { markConversationDeleted("m", "main"); });
    expect(ids()).toEqual([]);
    // The late delta must not repopulate the removed conversation.
    await answer({ history: "v1", items: [item("late-12", 12)], to_seq: 12, more_after: true });
    await settle();
    expect(ids()).toEqual([]);
  });
});

describe("Phase 2 fold_background=1, background fold lazy expansion, and continuous history window (#35466)", () => {
  it("attaches fold_background=1 only on turns/before_seq reads and omits it on after_seq and fold range reads", async () => {
    const bgFold: Item = {
      id: "bg:10:15", seq: 10, role: "assistant", kind: "fold",
      fold: { through_seq: 15, items: 6, tools: 1, thoughts: 0, scope: "background", rounds: 2, categories: [{ kind: "patrol", count: 2 }] },
    };
    render({ sid: "leader", main: false, cachedAssistant: true, foldBackground: true });
    expect(calls[0].path).toContain("turns=2");
    expect(calls[0].path).toContain("fold_background=1");
    await answer({ items: [bgFold, item("q20", 20, "Owner", "user"), item("a21", 21, "Reply")], has_more: true, history: "v1", to_seq: 21 });

    // loadEarlier carries fold_background=1
    act(() => { void shown.loadEarlier(); });
    expect(calls[0].path).toContain("before_seq=10");
    expect(calls[0].path).toContain("fold_background=1");
    await answer({ items: [item("q5", 5, "Earlier", "user"), item("a6", 6, "Earlier reply")], has_more: false, history: "v1" });

    // expandBackgroundFold fetches from_seq..through_seq&fold_work=1&lazy_images=1 WITHOUT fold_background=1
    let detail!: Promise<unknown>;
    await act(async () => {
      detail = shown.expandBackgroundFold!(bgFold);
      await vi.dynamicImportSettled();
    });
    expect(calls[0].path).toContain("from_seq=10&through_seq=15&fold_work=1&lazy_images=1");
    expect(calls[0].path).not.toContain("fold_background=1");
    await answer({ items: [item("bg-10", 10, "Patrol 1", "user"), item("bg-12", 12, "Clear 1")], more: true, to_seq: 12, history: "v1" });
    await detail;
    expect(shown.backgroundFoldCache?.get("bg:10:15")?.items.map((r) => r.id)).toEqual(["bg-10", "bg-12"]);
    expect(shown.backgroundFoldCache?.get("bg:10:15")?.more).toBe(true);

    // Re-calling expandBackgroundFold without continueFrom serves from session memory cache (0 HTTP calls)
    await act(async () => { await shown.expandBackgroundFold!(bgFold); });
    expect(calls).toHaveLength(0);

    // Calling with continueFrom fetches remaining range and appends to session cache
    await act(async () => {
      void shown.expandBackgroundFold!(bgFold, { continueFrom: 13 });
      await vi.dynamicImportSettled();
    });
    expect(calls[0].path).toContain("from_seq=13&through_seq=15&fold_work=1&lazy_images=1");
    expect(calls[0].path).not.toContain("fold_background=1");
    await answer({ items: [item("bg-13", 13, "Patrol 2", "user"), item("bg-15", 15, "Clear 2")], more: false, to_seq: 15, history: "v1" });
    expect(shown.backgroundFoldCache?.get("bg:10:15")?.items.map((r) => r.id)).toEqual(["bg-10", "bg-12", "bg-13", "bg-15"]);
    expect(shown.backgroundFoldCache?.get("bg:10:15")?.more).toBe(false);

    // Expanded background detail is NOT persisted into Memory cache
    expect(readMemoryPage(scope, "m", "leader")?.items.map((r) => r.id)).not.toContain("bg-10");

    // Remounting hydrates continuous cache and sends after_seq WITHOUT fold_background=1
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    render({ sid: "leader", main: false, cachedAssistant: true, foldBackground: true });
    expect(renders[0]).toEqual({ loading: false, ids: ["q5", "a6", "bg:10:15", "q20", "a21"] });
    expect(calls[0].path).toContain("after_seq=21");
    expect(calls[0].path).not.toContain("fold_background=1");
  });

  it("reloads without fold_background=1 on temporary full-log toggle and skips overwriting the folded cache", async () => {
    vi.useFakeTimers();
    const bgFold: Item = {
      id: "bg:10:15", seq: 10, role: "assistant", kind: "fold",
      fold: { through_seq: 15, items: 6, tools: 0, thoughts: 0, scope: "background", rounds: 2 },
    };
    render({ sid: "leader", main: false, cachedAssistant: true, foldBackground: true, skipCacheSave: false });
    expect(calls[0].path).toContain("fold_background=1");
    await answer({ items: [bgFold, item("q20", 20, "Owner", "user"), item("a21", 21, "Reply")], has_more: false, history: "v1", to_seq: 21 });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    expect(readMemoryPage(scope, "m", "leader")?.items.map((r) => r.id)).toEqual(["bg:10:15", "q20", "a21"]);

    // Flip to temporary full log: refetches without fold_background=1 and preserves folded cache.
    render({ sid: "leader", main: false, cachedAssistant: true, foldBackground: false, skipCacheSave: true });
    expect(calls[0].path).toContain("turns=2");
    expect(calls[0].path).not.toContain("fold_background=1");
    await answer({ items: [item("raw-10", 10, "Raw patrol", "user"), item("raw-11", 11, "Raw reply"), item("q20", 20, "Owner", "user"), item("a21", 21, "Reply")], has_more: false, history: "v1", to_seq: 21 });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    expect(ids()).toEqual(["raw-10", "raw-11", "q20", "a21"]);
    expect(readMemoryPage(scope, "m", "leader")?.items.map((r) => r.id)).toEqual(["bg:10:15", "q20", "a21"]);
  });

  it("forward-merges loadEarlier pages into Memory + IndexedDB continuous cache, decouples trimVisible, and trims oldest end at 2000 items with hasMore=true", async () => {
    vi.useFakeTimers();
    const idbWrites: FeedCache[] = [];
    const runner = feedCacheRunner as Required<typeof feedCacheRunner>;
    const origRun = runner.run;
    vi.spyOn(runner, "run").mockImplementation((op: number, ...args: unknown[]) => {
      if (op === 4) idbWrites.push(args[1] as FeedCache);
      return origRun(op, ...args);
    });

    let following = true;
    render({ sid: "continuous", main: false, cachedAssistant: true, isFollowing: () => following });
    await answer({ items: [item("u300", 300, "Latest Q", "user"), item("a301", 301, "Latest A")], has_more: true, history: "v1", to_seq: 301 });

    // Page back earlier history twice
    following = false;
    act(() => { void shown.loadEarlier(); });
    await answer({ items: [item("u200", 200, "Mid Q", "user"), item("a201", 201, "Mid A")], has_more: true, history: "v1" });
    act(() => { void shown.loadEarlier(); });
    await answer({ items: [item("u100", 100, "Old Q", "user"), item("a101", 101, "Old A")], has_more: false, history: "v1" });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });

    const cached = readMemoryPage(scope, "m", "continuous");
    expect(cached?.items.map((r) => r.id)).toEqual(["u100", "a101", "u200", "a201", "u300", "a301"]);
    expect(cached?.hasMore).toBe(false);
    expect(idbWrites.some((entry) => entry.items.map((r) => r.id).join(",") === "u100,a101,u200,a201,u300,a301")).toBe(true);

    // Follow at bottom and push >128 live items so trimVisible shrinks DOM while Memory/IDB keeps continuous history
    following = true;
    const liveBurst = Array.from({ length: 140 }, (_, i) => item(`live-${302 + i}`, 302 + i, `Live ${i}`));
    push({ history: "v1", items: liveBurst, from_seq: 301, to_seq: 441 });
    expect(shown.items.length).toBeLessThanOrEqual(128);
    expect(shown.hasMore).toBe(true);
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    const afterTrim = readMemoryPage(scope, "m", "continuous");
    expect(afterTrim?.items[0].id).toBe("u100");
    expect(afterTrim?.items).toHaveLength(146);
    expect(afterTrim?.hasMore).toBe(false);

    // Re-enter session: opens continuous cached history immediately and syncs only via after_seq=441
    act(() => root.unmount());
    root = createRoot(document.createElement("div"));
    renders = [];
    calls.length = 0;
    render({ sid: "continuous", main: false, cachedAssistant: true });
    expect(renders[0].loading).toBe(false);
    expect(renders[0].ids[0]).toBe("u100");
    expect(renders[0].ids).toHaveLength(146);
    expect(calls[0].path).toContain("after_seq=441");

    // Push past 2,000 items to verify oldest-end trimming preserves hasMore=true
    await answer({ history: "v1", items: [], to_seq: 441 });
    const huge = Array.from({ length: 1900 }, (_, i) => item(`bulk-${442 + i}`, 442 + i, `B${i}`));
    push({ history: "v1", items: huge, from_seq: 441, to_seq: 2341 });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    const capped = readMemoryPage(scope, "m", "continuous");
    expect(capped?.items).toHaveLength(2000);
    expect(capped?.items.at(-1)?.id).toBe("bulk-2341");
    expect(capped?.hasMore).toBe(true);
  });

  it("ignores cached scope=background folded pages when foldBackground=false and preserves cache in readOnly/skipCacheSave mode (#24004)", async () => {
    vi.useFakeTimers();
    const bgFold: Item = {
      id: "bg:10:15", seq: 10, role: "assistant", kind: "fold",
      fold: { through_seq: 15, items: 6, tools: 0, thoughts: 0, scope: "background", rounds: 2 },
    };
    const foldedPage = saved({
      sessionID: "bg-drawer",
      items: [bgFold, item("q20", 20, "Owner", "user"), item("a21", 21, "Reply")],
      hasMore: false,
      history: "v1",
    });
    writeMemoryPage(scope, foldedPage);
    writeFeedCache(scope, foldedPage);

    // BackgroundActivity reads with foldBackground=false, readOnly=true, skipCacheSave=true:
    // must NOT hydrate the server-folded cache or send after_seq, and must NOT delete or overwrite the folded cache.
    render({ sid: "bg-drawer", main: true, foldBackground: false, readOnly: true, skipCacheSave: true });
    expect(renders[0]).toEqual({ loading: true, ids: [] });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("turns=2");
    expect(calls[0].path).not.toContain("after_seq=");
    expect(calls[0].path).not.toContain("fold_background=1");

    await answer({
      items: [item("raw-10", 10, "Raw patrol", "user"), item("raw-11", 11, "Quiet reply"), item("q20", 20, "Owner", "user"), item("a21", 21, "Reply")],
      has_more: false,
      history: "v1",
      to_seq: 21,
    });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    expect(ids()).toEqual(["raw-10", "raw-11", "q20", "a21"]);
    // Folded cache was preserved intact because readOnly+skipCacheSave never evicts or overwrites it.
    expect(readMemoryPage(scope, "m", "bg-drawer")?.items[0]?.id).toBe("bg:10:15");
    expect(readFeedCache(scope)?.items[0]?.id).toBe("bg:10:15");
  });

  it("does not reuse a cached page from another timeline policy and tags the replacement with the new identity", async () => {
    vi.useFakeTimers();
    writeMemoryPage(scope, saved({
      sessionID: "policy-session",
      timelineKey: "old-policy",
      items: [item("old-10", 10, "Old policy row", "user"), item("old-11", 11, "Old reply")],
    }));

    render({
      sid: "policy-session", cacheMain: false, foldBackground: true,
      timeline: { meta: true, foldClasses: "mode_change", cacheKey: "hub-a|owner-a|entry|policy-b" },
    });
    expect(renders[0]).toEqual({ loading: true, ids: [] });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("timeline_meta=1");
    expect(calls[0].path).toContain("fold_classes=mode_change");
    expect(calls[0].path).not.toContain("fold_background=1");

    await answer({
      items: [item("new-10", 10, "New policy row", "user"), item("new-11", 11, "New reply")],
      has_more: false, history: "v2", to_seq: 11,
      timeline_entries: [{
        id: "feed:new-10" as never, class_id: "mode_change", eligibility: "movable",
        anchor: { source_kind: "feed", item_id: "new-10" as never },
      }],
    });
    act(() => { vi.advanceTimersByTime(FEED_CACHE_SAVE_MS + 100); });
    const cached = readMemoryPage(scope, "m", "policy-session");
    expect(cached?.items.map((row) => row.id)).toEqual(["new-10", "new-11"]);
    expect(cached?.timelineKey).toContain("hub-a|owner-a|entry|policy-b");
  });

  it("rejects an untagged legacy cache page under an explicit timeline policy, including folded legacy pages", async () => {
    writeMemoryPage(scope, saved({
      sessionID: "untagged-policy",
      items: [item("legacy-10", 10, "Legacy row", "user"), item("legacy-11", 11, "Legacy reply")],
    }));

    render({
      sid: "untagged-policy", cacheMain: false, foldBackground: true,
      timeline: { meta: true, foldClasses: "mode_change", cacheKey: "hub-a|owner-a|entry|policy-a" },
    });
    expect(renders[0]).toEqual({ loading: true, ids: [] });
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("fold_classes=mode_change");
    expect(calls[0].path).not.toContain("after_seq=");

    await answer({ items: [item("new-10", 10)], has_more: false, history: "v2", to_seq: 10 });
    expect(ids()).toEqual(["new-10"]);
  });

  it("keeps accepting untagged pages in the legacy fold modes when their item shape fits", async () => {
    writeMemoryPage(scope, saved({
      sessionID: "legacy-mode", coveredSeq: 11,
      items: [item("legacy-10", 10, "Legacy row", "user"), item("legacy-11", 11, "Legacy reply")],
    }));
    render({ sid: "legacy-mode", cacheMain: false, foldBackground: true });
    expect(renders[0].ids).toEqual(["legacy-10", "legacy-11"]);
    expect(calls[0].path).toContain("after_seq=11");
  });

  it("does not let a slow IndexedDB hydration from the previous policy replace the new policy frame or read", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("indexedDB", {});
    type Hydration = { foldKey: unknown; resolve: (page: FeedCache | null) => void };
    const hydrations: Hydration[] = [];
    const runner = feedCacheRunner as Required<typeof feedCacheRunner>;
    const originalRun = runner.run;
    vi.spyOn(runner, "run").mockImplementation((op: number, ...args: unknown[]) => {
      if (op === 5) {
        let resolve!: (page: FeedCache | null) => void;
        const promise = new Promise<FeedCache | null>((done) => { resolve = done; });
        hydrations.push({ foldKey: args[4], resolve });
        return promise;
      }
      return originalRun(op, ...args);
    });

    const policyA = { meta: true, foldClasses: "mode_change", cacheKey: "policy-a" };
    const policyB = { meta: true, foldClasses: "patrol_followup", cacheKey: "policy-b" };
    render({ sid: "race-session", cacheMain: false, foldBackground: true, timeline: policyA });
    expect(hydrations).toHaveLength(1);
    expect(hydrations[0].foldKey).toBe("policy-a");
    // The first full read is waiting while hydration is pending (the read starts after hydration settles).
    expect(calls).toHaveLength(0);

    render({ sid: "race-session", cacheMain: false, foldBackground: true, timeline: policyB });
    // A policy change reloads the active read directly; it does not mount a second IDB hydration.
    expect(hydrations).toHaveLength(1);
    expect(calls).toHaveLength(1);
    expect(calls[0].path).toContain("fold_classes=patrol_followup");
    const policyBRead = calls[0];
    await answer({ items: [item("b-10", 10, "Policy B", "user")], has_more: false, history: "v2", to_seq: 10 });
    expect(ids()).toEqual(["b-10"]);

    await act(async () => {
      hydrations[0].resolve(saved({
        sessionID: "race-session", timelineKey: "policy-a",
        items: [item("stale-a-10", 10, "Stale A", "user"), item("stale-a-11", 11, "Stale A reply")],
      }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(ids()).toEqual(["b-10"]);
    // The discarded hydration must not trigger its deferred readPage() on top of policy B's read.
    expect(calls).toHaveLength(0);
    expect(policyBRead.path).toContain("fold_classes=patrol_followup");
  });

  it("drops a stale deeper-history IDB page when the fold policy changes while it is pending", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("indexedDB", {});
    let resolveHydration: (page: FeedCache | null) => void = () => {};
    const runner = feedCacheRunner as Required<typeof feedCacheRunner>;
    const originalRun = runner.run;
    vi.spyOn(runner, "run").mockImplementation((op: number, ...args: unknown[]) => {
      if (op === 5) {
        expect(args[4]).toBe("policy-a");
        return new Promise<FeedCache | null>((done) => { resolveHydration = done; });
      }
      return originalRun(op, ...args);
    });

    // A synchronous localStorage/newest page exists, so this mount takes the deeper-history hydration branch.
    writeFeedCache(scope, saved({
      sessionID: "deep-race", coveredSeq: 11, timelineKey: "policy-a",
      items: [item("new-10", 10, "Current A", "user"), item("new-11", 11, "Current A reply")],
    }));
    const policyA = { meta: true, foldClasses: "mode_change", cacheKey: "policy-a" };
    const policyB = { meta: true, foldClasses: "patrol_followup", cacheKey: "policy-b" };
    render({ sid: "deep-race", cacheMain: true, foldBackground: true, timeline: policyA });
    expect(calls[0].path).toContain("after_seq=11");

    render({ sid: "deep-race", cacheMain: true, foldBackground: true, timeline: policyB });
    const policyBIndex = calls.findIndex((call) => call.path.includes("fold_classes=patrol_followup"));
    expect(policyBIndex).toBeGreaterThanOrEqual(0);
    await answer({ items: [item("b-20", 20, "Current B", "user")], has_more: false, history: "v1", to_seq: 20 }, policyBIndex);
    expect(ids()).toEqual(["b-20"]);

    await act(async () => {
      resolveHydration(saved({
        sessionID: "deep-race", timelineKey: "policy-a",
        items: [item("stale-1", 1, "Stale older", "user"), item("stale-2", 2, "Stale older reply")],
      }));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(ids()).toEqual(["b-20"]);
  });

  it("preserves inherited ownerAlertAttempt and protectedSpan in saved memory cache across reconciliation (B04)", async () => {
    vi.useFakeTimers();
    const wideAlertFold: Item = {
      id: "fold:2", seq: 2, role: "assistant", kind: "fold",
      fold: { items: 8, tools: 4, thoughts: 1, through_seq: 10, supervision_user: true, owner_alert: "attempt" },
    };
    render({ sid: "b04-cache", main: true });
    await answer({
      items: [item("u1", 1, "Relay", "user"), wideAlertFold, item("a11", 11, "Done")],
      history: "v1", has_more: false, to_seq: 11, committed_to_seq: 11,
    });
    // Partial real step inside 2..10 replaces the wide fold while transferring ownerAlertAttempt + protectedSpan.
    push({
      items: [{ id: "step-8#0", seq: 8, role: "assistant", kind: "thinking", text: "checking" }],
      history: "v1", from_seq: 7, to_seq: 11,
    });
    expect(shown.items.find((i) => i.id === "step-8#0")?.ownerAlertAttempt).toBe(true);

    // Reload reconciles overlapping tail [7..12] with a shorter clean fold [7..10]: BOTH live items AND saved cache keep step-8#0 protection.
    shown.reload();
    const cleanSuffixFold: Item = {
      id: "fold:7", seq: 7, role: "assistant", kind: "fold",
      fold: { items: 4, tools: 1, thoughts: 1, through_seq: 10, supervision_user: false, owner_alert: "none" },
    };
    await answer({
      items: [cleanSuffixFold, item("a11", 11, "Done"), item("a12", 12, "More")],
      history: "v1", has_more: true, to_seq: 12, committed_to_seq: 12,
    });
    expect(shown.items.find((i) => i.id === "step-8#0")?.ownerAlertAttempt).toBe(true);
    const cachedStep8 = readMemoryPage(scope, "m", "b04-cache")?.items.find((i) => i.id === "step-8#0");
    expect(cachedStep8?.ownerAlertAttempt).toBe(true);
    expect(cachedStep8?.protectedSpan).toBeDefined();
  });
});
