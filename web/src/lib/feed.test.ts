import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import {
  answeredItems,
  cardFiled,
  cardSent,
  dayLabel,
  displayLines,
  feedClearFloorAt,
  field,
  loadedFrom,
  getFeedState,
  loadBeforeClearFeed,
  loadEarlierFeed,
  loadFeed,
  loadToday,
  mergeInto,
  onFeedClearFloor,
  quickResult,
  receiptState,
  recordPlanDecision,
  sendRouted,
  setFeedClearFloor,
  setRoute,
  startFailure,
  startInFlight,
  type FeedItem,
  type TaskPlan,
} from "./feed";
import { dismissPlan, draftPlaceholder, removeTask, retryKey, retryTask, sendMessage } from "./feed-actions";
import { conversationCards } from "./assistant-views";
import { BUILTIN_MANAGER, MANAGER_HEADER, noteConversation, resetManagerChoice } from "./manager-choice";
import { loadRoster, resetRoster, setRoster, type Manager } from "./managers";
import { retryOnLauncher, TASK_RETRY_LAUNCHER_FEATURE } from "./start-retry";
import { getPanel, openPanel } from "./panel";
import { connect, disconnect, getState, markConversationDeleted, refreshTodos, reset } from "./store";
import { resetInboxForTests } from "./inbox";
import type { Todo } from "./todos";
import type { ChatLine, Segment } from "./turns";
import type { Item } from "./types";

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();

function seg(id: string, userMin: number, steps: Segment["steps"] = []): ChatLine {
  const s = { id, user: { id: id + "u", text: "m", images: [], ts: ago(userMin), contexts: [] }, steps, start: ago(userMin), tools: 0, thoughts: 0, replies: 0, folds: [] } as Segment;
  return { kind: "segment", id, seg: s, live: false };
}

const feed = (id: string, min: number, kind: FeedItem["kind"] = "task"): FeedItem => ({ id, conversation: "c1", at: ago(min), kind, ref: "t" });

describe("negotiated feed windows", () => {
  const manager: Manager = { id: "tail-manager", name: "Tail", online: true, feed_tail: true };
  const legacy: Manager = { id: BUILTIN_MANAGER, name: "Legacy", online: true };
  const at = (minute: string) => `2026-11-10T08:${minute}:00Z`;
  const item = (conversation: string, id: string, minute: string): FeedItem => ({ id, conversation, at: at(minute), kind: "notice" });
  const setup = (conversation: string, reply: (query: URLSearchParams) => Response | Promise<Response>, owner = manager) => {
    setRoster({ managers: [legacy, manager], default: owner === legacy ? manager.id : legacy.id });
    noteConversation(conversation, owner.id);
    vi.stubGlobal("localStorage", { getItem: () => "tok" });
    const queries: string[] = [];
    const fetcher = vi.fn(async (input: string, init: RequestInit) => {
      const url = new URL(input, "http://localhost");
      if (url.pathname.endsWith("/today")) return Response.json({ item: { ...item(conversation, "today", "55"), kind: "today" } });
      if (!url.pathname.endsWith("/feed")) return Response.json({});
      expect(new Headers(init.headers).get(MANAGER_HEADER)).toBe(owner.id);
      queries.push(url.search);
      return reply(url.searchParams);
    });
    vi.stubGlobal("fetch", fetcher);
    return queries;
  };
  afterEach(() => {
    resetRoster();
    resetManagerChoice();
    vi.unstubAllGlobals();
  });

  it("joins the initial roster read before choosing the main feed's request", async () => {
    const conversation = "tail-await-roster";
    noteConversation(conversation, manager.id);
    vi.stubGlobal("localStorage", { getItem: () => "tok" });
    let release!: (response: Response) => void;
    const paths: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (path: string) => {
      paths.push(path);
      if (path.endsWith("/managers")) return new Promise((resolve) => { release = resolve; });
      return Response.json({ items: [], watermark: at("31") });
    }));
    const roster = loadRoster();
    const opening = loadFeed(conversation);
    try {
      expect(paths).toEqual(["/api/v1/managers"]);
    } finally {
      release(Response.json({ managers: [legacy, manager], default: legacy.id }));
      await Promise.all([roster, opening]);
    }
    expect(paths).toEqual(["/api/v1/managers", `/api/v1/assistant/conversations/${conversation}/feed?tail=200&plans=ref`]);
  });

  it("opens with a tail, completes the pending snapshot, then refreshes from server watermarks", async () => {
    const conversation = "tail-pending";
    const recent = item(conversation, "recent", "30");
    const draft = { ...item(conversation, "draft", "05"), kind: "message" };
    const evidence = { ...item(conversation, "report", "06"), kind: "report" };
    const plan: TaskPlan = { id: "open-from-continuation", conversation, tasks: [], state: "open" };
    const planItem = { ...item(conversation, "pending-plan-card", "07"), kind: "plan", ref: plan.id };
    const card = { id: "task:pending", at: at("01"), updated_at: at("06"), state: "working", report_id: evidence.id };
    const firstWatermark = "2026-11-10T08:31:00.123456789Z";
    const nextWatermark = at("32");
    const latestWatermark = at("33");
    const replies = [
      { items: [recent], pending_items: [draft], pending_cursor: "pending+2", older_cursor: "history", watermark: firstWatermark,
        pending_plan_ids: [], view_blocks: ["choice"] },
      { items: [], pending_items: [evidence, planItem], pending_plan_ids: [plan.id], plans: { [plan.id]: plan }, task_cards: [card] },
      { items: [], watermark: nextWatermark, next_cursor: "delta" },
      { items: [], next_cursor: "" },
      { items: [], watermark: latestWatermark, next_cursor: "" },
      { items: [], next_cursor: "" },
      { items: [], next_cursor: "" },
    ];
    const queries = setup(conversation, () => Response.json(replies.shift()));
    await loadToday(conversation);
    await loadFeed(conversation);
    expect(queries).toEqual(["?tail=200&plans=ref", "?pending_cursor=pending%2B2&plans=ref"]);
    expect(getFeedState().feeds[conversation].slice(0, 4)).toEqual([draft, evidence, planItem, recent]);
    expect(getFeedState().plans[plan.id]?.state).toBe("open");
    expect(getFeedState().taskCards[conversation]).toEqual([card]);
    expect(conversationCards(conversation).blocks.choice).toBe(true);
    await loadFeed(conversation);
    await loadFeed(conversation);
    await loadFeed(conversation);
    await loadFeed(conversation);
    expect(queries.slice(2)).toEqual([
      `?paginate=1&since=${encodeURIComponent(firstWatermark)}`, "?cursor=delta&snapshot=0",
      `?paginate=1&since=${encodeURIComponent(nextWatermark)}`, `?paginate=1&since=${encodeURIComponent(latestWatermark)}`,
      `?paginate=1&since=${encodeURIComponent(latestWatermark)}`,
    ]);
  });

  it.each(["started", "dismissed"] as const)("recovers a missed %s decision from the tail plan index", async (state) => {
    const conversation = `tail-missed-${state}`;
    const open: TaskPlan = { id: `missed-${state}`, conversation, tasks: [], state: "open" };
    recordPlanDecision(open, manager.id);
    const card: FeedItem = { ...item(conversation, "plan-card", "15"), kind: "plan", ref: open.id };
    const plan = { ...open, state };
    const queries = setup(conversation, () => Response.json({
      items: [card], plans: { [plan.id]: plan }, watermark: at("31"),
    }));

    await loadFeed(conversation);

    expect(queries).toEqual(["?tail=200&plans=ref"]);
    expect(getFeedState().feeds[conversation]).toEqual([card]);
    expect(getFeedState().plans[plan.id]).toEqual({ ...plan, manager: manager.id });
  });

  it("pages through equal times and pending duplicates while keeping live updates", async () => {
    const conversation = "tail-history";
    const recent = item(conversation, "recent", "30");
    const pending = item(conversation, "pending", "02");
    const overlap = item(conversation, "pending-overlap", "21");
    const duplicate = item(conversation, "shared", "20");
    const equal = item(conversation, "equal", "20");
    const old = item(conversation, "older", "19");
    let release!: (response: Response) => void;
    const queries = setup(conversation, (query) => {
      if (query.has("tail")) return Response.json({ items: [recent], pending_items: [pending, overlap], watermark: at("31"), older_cursor: "one" });
      if (query.get("older_cursor") === "one") return new Promise((resolve) => { release = resolve; });
      return Response.json({ items: [old, equal], older_cursor: "unused" });
    });
    await loadFeed(conversation);
    await loadEarlierFeed(conversation, Date.parse(at("40")));
    expect(queries).toEqual(["?tail=200&plans=ref"]);
    let socket!: Socket;
    class Socket {
      onmessage?: (message: { data: string }) => void;
      constructor() { socket = this; }
      close() {}
    }
    vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
    vi.stubGlobal("WebSocket", Socket);
    connect();
    try {
      const earlier = loadEarlierFeed(conversation, Date.parse(overlap.at));
      const joined = loadEarlierFeed(conversation, Date.parse(equal.at));
      expect(joined).toBe(earlier);
      await vi.waitFor(() => expect(release).toBeTypeOf("function"));
      const live = { ...duplicate, body: { text: "Updated live" } };
      socket.onmessage?.({ data: JSON.stringify({ type: "assistant_feed", item: live, manager: manager.id }) });
      release(Response.json({ items: [duplicate, overlap], older_cursor: "two" }));
      await earlier;
      expect(queries.slice(1)).toEqual(["?older_cursor=one&plans=ref", "?older_cursor=two&plans=ref"]);
      expect(getFeedState().feeds[conversation]).toEqual([pending, old, equal, live, overlap, recent]);
    } finally {
      disconnect();
    }
  });

  it("keeps known plan decisions and the first watermark when an older page arrives", async () => {
    const conversation = "tail-history-decisions";
    const started: TaskPlan = { id: "already-started", conversation, tasks: [], state: "started" };
    const dismissed: TaskPlan = { ...started, id: "already-dismissed", state: "dismissed" };
    const pending: TaskPlan = { ...started, id: "still-pending", state: "open" };
    const recovered: TaskPlan = { ...dismissed, id: "recovered-from-history" };
    const planItem = (plan: TaskPlan): FeedItem => ({
      ...item(conversation, plan.id, "20"), kind: "plan", ref: plan.id, body: { plan },
    });
    const queries = setup(conversation, (query) => {
      if (query.has("tail")) return Response.json({
        items: [item(conversation, "recent", "30")], watermark: at("31"), older_cursor: "history",
        plans: { [started.id]: started, [dismissed.id]: dismissed, [pending.id]: pending },
      });
      if (query.has("older_cursor")) return Response.json({
        items: [planItem({ ...pending, state: "dismissed" }), planItem(recovered)],
        plans: { [started.id]: { ...started, state: "open" }, [dismissed.id]: { ...dismissed, state: "started" } },
        pending_plan_ids: [], watermark: at("59"),
      });
      return Response.json({ items: [] });
    });
    await loadFeed(conversation, { main: true });
    await loadEarlierFeed(conversation, Date.parse(at("25")));
    expect(getFeedState().plans[started.id]?.state).toBe("started");
    expect(getFeedState().plans[dismissed.id]?.state).toBe("dismissed");
    expect(getFeedState().plans[pending.id]?.state).toBe("open");
    expect(getFeedState().plans[recovered.id]?.state).toBe("dismissed");
    await loadFeed(conversation);
    const [first, history, delta] = queries.map((query) => new URLSearchParams(query));
    expect(first.get("tail")).toBe("40");
    expect(history.get("older_cursor")).toBe("history");
    expect(delta.get("since")).toBe(at("31"));
  });

  it("uses only the first answer's watermark and prunes after draining pending pages", async () => {
    const conversation = "tail-pending-boundary";
    const kept: TaskPlan = { id: "pending-on-last-page", conversation, tasks: [], state: "open" };
    const obsolete = { ...kept, id: "missing-from-pending-snapshot" };
    let release!: (response: Response) => void;
    const queries = setup(conversation, (query) => {
      if (query.has("tail")) return Response.json({ items: [], watermark: at("31"), pending_plan_ids: [], pending_cursor: "one" });
      if (query.get("pending_cursor") === "one") return Response.json({ items: [], pending_plan_ids: [], pending_cursor: "two" });
      if (query.get("pending_cursor") === "two") return new Promise((resolve) => { release = resolve; });
      return Response.json({ items: [] });
    });
    recordPlanDecision(kept, manager.id);
    recordPlanDecision(obsolete, manager.id);
    const opening = loadFeed(conversation, { main: true });
    await vi.waitFor(() => expect(release).toBeTypeOf("function"));
    try {
      expect(getFeedState().plans[kept.id]?.state).toBe("open");
      expect(getFeedState().plans[obsolete.id]?.state).toBe("open");
    } finally {
      release(Response.json({ items: [], pending_plan_ids: [kept.id], watermark: at("59") }));
      await opening;
    }
    expect(getFeedState().plans[kept.id]?.state).toBe("open");
    expect(getFeedState().plans[obsolete.id]).toBeUndefined();
    await loadFeed(conversation);
    expect(new URLSearchParams(queries.at(-1)).get("since")).toBe(at("31"));
  });

  it("uses the legacy cursor and timestamp paths for a manager without feed_tail", async () => {
    const conversation = "legacy-feed-requests";
    const later = item(conversation, "legacy-new", "11");
    const replies = [
      { items: [item(conversation, "legacy-old", "10")], next_cursor: "legacy-cursor" },
      { items: [later], next_cursor: "" },
      { items: [], next_cursor: "" },
    ];
    const queries = setup(conversation, () => Response.json(replies.shift()), legacy);
    await loadFeed(conversation);
    await loadEarlierFeed(conversation, Date.parse(at("01")));
    await loadFeed(conversation);
    expect(queries).toEqual(["?paginate=1", "?cursor=legacy-cursor&snapshot=0", `?paginate=1&since=${encodeURIComponent(later.at)}`]);
  });

  it("exposes the authoritative clear floor and notifies only when it advances", () => {
    const conversation = "tail-clear-floor-listeners";
    const first = "2026-11-10T08:35:00.123456789Z";
    const second = "2026-11-10T08:36:00Z";
    const heard: [string, number][] = [];
    const stop = onFeedClearFloor((key, floor) => { if (key === conversation) heard.push([key, floor]); });
    try {
      expect(feedClearFloorAt(conversation)).toBeUndefined();
      setFeedClearFloor(conversation, first);
      expect(feedClearFloorAt(conversation)).toBe(Date.parse(first));
      setFeedClearFloor(conversation, first);
      setFeedClearFloor(conversation, "2026-11-10T08:34:00Z");
      expect(heard).toEqual([[conversation, Date.parse(first)]]);
      setFeedClearFloor(conversation, second);
      expect(heard).toEqual([[conversation, Date.parse(first)], [conversation, Date.parse(second)]]);
      expect(feedClearFloorAt(conversation)).toBe(Date.parse(second));
    } finally {
      stop();
    }
  });

  it("drops a cleared tail's cursors and ignores its in-flight history", async () => {
    const conversation = "tail-cleared";
    const floor = at("35");
    const before = item(conversation, "old-tail", "30");
    const after = item(conversation, "new-tail", "40");
    const beforePlan: TaskPlan = { id: "old-plan", conversation, tasks: [], state: "open" };
    let release!: (response: Response) => void;
    let cleared = false;
    const queries = setup(conversation, (query) => {
      if (query.get("older_cursor") === "invalidated") return new Promise((resolve) => { release = resolve; });
      if (query.has("older_cursor")) return Response.json({ items: [], older_cursor: "" });
      if (!cleared) return Response.json({ items: [before], watermark: at("31"), older_cursor: "invalidated" });
      if (query.has("tail")) return Response.json({ items: [after], watermark: at("41"), clear_floor_at: floor });
      return Response.json({ items: [], next_cursor: "", clear_floor_at: floor });
    });
    await loadFeed(conversation);
    const earlier = loadEarlierFeed(conversation, Date.parse(at("02")));
    await vi.waitFor(() => expect(release).toBeTypeOf("function"));
    cleared = true;
    setFeedClearFloor(conversation, floor);
    try {
      expect(loadEarlierFeed(conversation, Date.parse(at("38")))).toBeUndefined();
      await loadFeed(conversation);
    } finally {
      release(Response.json({ items: [before], older_cursor: "stale", plans: { [beforePlan.id]: beforePlan } }));
      await earlier;
    }
    await loadFeed(conversation);
    expect(queries).toEqual(["?tail=200&plans=ref", "?older_cursor=invalidated&plans=ref", "?tail=200&plans=ref", `?paginate=1&since=${encodeURIComponent(at("41"))}`]);
    expect(getFeedState().feeds[conversation]).toEqual([after]);
    expect(getFeedState().plans[beforePlan.id]).toBeUndefined();
  });

  it("restarts the tail after a clear learned from an incremental response, then drops it on deletion", async () => {
    const conversation = "tail-remote-clear";
    const floor = at("35");
    const replies = [
      { items: [item(conversation, "before", "30")], watermark: at("31"), older_cursor: "before-clear" },
      { items: [], clear_floor_at: floor, next_cursor: "" },
      { items: [item(conversation, "after", "40")], clear_floor_at: floor, watermark: at("41"), older_cursor: "after-clear" },
    ];
    let release!: (response: Response) => void;
    const queries = setup(conversation, () => replies.length ? Response.json(replies.shift()) : new Promise((resolve) => { release = resolve; }));
    await loadFeed(conversation);
    await loadFeed(conversation);
    const earlier = loadEarlierFeed(conversation, Date.parse(at("38")));
    await vi.waitFor(() => expect(release).toBeTypeOf("function"));
    markConversationDeleted("machine", conversation);
    try {
      expect(loadEarlierFeed(conversation, Date.parse(at("38")))).toBeUndefined();
    } finally {
      release(Response.json({ items: [item(conversation, "late", "37")], clear_floor_at: floor, older_cursor: "" }));
      await earlier;
    }
    await loadFeed(conversation);
    expect(queries).toEqual(["?tail=200&plans=ref", `?paginate=1&since=${encodeURIComponent(at("31"))}`, "?tail=200&plans=ref", "?older_cursor=after-clear&plans=ref"]);
    expect(getFeedState().feeds[conversation]).toBeUndefined();
  });
});

// Minutes ago of noon `n` days back, `m` minutes later: whatever the time now, never across midnight.
const noon = (n: number, m = 0) => {
  const d = new Date();
  d.setDate(d.getDate() - n);
  d.setHours(12, m, 0, 0);
  return (Date.now() - d.getTime()) / 60_000;
};

describe("the assistant's feed among the chat's lines (docs/assistant/unified-entry.md)", () => {
  afterEach(() => vi.unstubAllGlobals());
  it("retains task-card upserts across partial and empty HTTP pages", async () => {
    const at = "2026-11-10T08:00:00Z";
    const conversation = "c-card-upserts";
    const card = { id: "plan:metadata:0", plan_id: "metadata", index: 0, at, updated_at: at, state: "not_started" };
    const pages = [
      { items: [], task_cards: [card] },
      { items: [], task_cards: [{ ...card, todo_id: "metadata-todo", state: "working", updated_at: "2026-11-10T08:02:00Z" }] },
      { items: [], task_cards: [] },
      { items: [], task_cards: null },
      { items: [] },
    ];
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(pages.shift()), { headers: { "Content-Type": "application/json" } })));
    for (let i = 0; i < 5; i++) await loadFeed(conversation);
    expect(getFeedState().taskCards[conversation]).toEqual([{ ...card, todo_id: "metadata-todo", state: "working", updated_at: "2026-11-10T08:02:00Z" }]);
  });

  it("replaces the feed window while retaining before_clear on earlier continuations", async () => {
    const conversation = "direction-feed";
    const at = "2026-03-01T10:00:00.000000003Z";
    const older = { ...feed("old", 0), conversation, at: "2026-03-01T10:00:00.000000002Z" };
    const newer = { ...older, id: "new", at: "2026-03-01T10:00:00.000000004Z" };
    const reads: URLSearchParams[] = [];
    const replies = [
      { items: [older] },
      { items: [newer], clear_floor_at: at },
      { items: [older], clear_floor_at: at, next_cursor: "older-page-2" },
      { items: [{ ...older, id: "old-next" }], clear_floor_at: at, next_cursor: "" },
    ];
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", vi.fn(async (path) => {
      reads.push(new URL(String(path), "http://localhost").searchParams);
      return Response.json(replies.shift());
    }));
    await loadFeed(conversation);
    expect(getFeedState().feeds[conversation]).toEqual([older]);
    setFeedClearFloor(conversation, at);
    expect(getFeedState().feeds[conversation]).toEqual([]);
    await loadFeed(conversation);
    expect(reads[1].has("since")).toBe(false);
    expect(getFeedState().feeds[conversation]).toEqual([newer]);
    await loadBeforeClearFeed(conversation, new AbortController().signal);
    expect(reads.slice(2).map((query) => [query.get("before_clear"), query.get("cursor")])).toEqual([["1", null], ["1", "older-page-2"]]);
    expect(getFeedState().beforeClearFeeds[conversation].map((item) => item.id)).toEqual(["old", "old-next"]);
    expect(getFeedState().feeds[conversation]).toEqual([newer]);
  });
  it("keeps one copy of each item, oldest first", () => {
    const a = feed("a", 5), b = feed("b", 10);
    expect(mergeInto([a], [b, a]).map((i) => i.id)).toEqual(["b", "a"]);
  });

  it("ignores jsonb object key order when checking whether a feed item body changed", () => {
    const written: FeedItem = {
      id: "today-1",
      conversation: "c",
      at: "2026-12-07T08:00:00Z",
      kind: "today",
      body: {
        date: "2026-12-07",
        done: [{ id: "t1", title: "Ship fix", at: "2026-12-07T07:30:00Z" }],
        waiting: [{ id: "t2", title: "Need review", at: "2026-12-07T07:45:00Z" }],
        working: 2,
        at_me: [{ name: "Alex", unread: 1, preview: "ping" }],
        unread: 3,
      },
    };
    const stored: FeedItem = {
      ...written,
      body: {
        date: "2026-12-07",
        done: [{ at: "2026-12-07T07:30:00Z", id: "t1", title: "Ship fix" }],
        at_me: [{ name: "Alex", unread: 1, preview: "ping" }],
        unread: 3,
        waiting: [{ at: "2026-12-07T07:45:00Z", id: "t2", title: "Need review" }],
        working: 2,
      },
    };
    const list = [written];
    expect(mergeInto(list, [stored])).toBe(list);

    const changedValue: FeedItem = {
      ...stored,
      body: { ...stored.body, working: 3 },
    };
    const afterValue = mergeInto(list, [changedValue]);
    expect(afterValue).not.toBe(list);
    expect(afterValue[0]).toBe(changedValue);

    const changedRowOrder: FeedItem = {
      ...written,
      body: {
        ...written.body,
        done: [
          { id: "t2", title: "Second", at: "2026-12-07T07:40:00Z" },
          { id: "t1", title: "Ship fix", at: "2026-12-07T07:30:00Z" },
        ],
      },
    };
    expect(mergeInto(list, [changedRowOrder])).not.toBe(list);
  });

  it("puts an item at the end of the exchange it happened in, the rest last, with a day line per day", () => {
    // Two days apart at noon: minutes before now crossed midnight between s2 and mid from 00:20 to 00:30 (#3290).
    const lines = [seg("s1", noon(2)), seg("s2", noon(1))];
    const out = displayLines(lines, [feed("early", noon(2, 1)), feed("mid", noon(1, 10))]);
    const ids = out.map((l) => l.id);
    expect(ids.filter((i) => i.startsWith("day-"))).toHaveLength(2);
    expect(ids.filter((i) => !i.startsWith("day-"))).toEqual(["s1", "feed-early", "s2", "feed-mid"]);
  });

  it("keeps a standalone card between two background folds at nanosecond and same-instant boundaries", () => {
    const fold = (id: string, seq: number, ts: string, through: number): Extract<ChatLine, { kind: "background_fold" }> => ({
      kind: "background_fold",
      id,
      item: {
        id, seq, role: "assistant", kind: "fold", ts,
        fold: { items: 4, tools: 1, thoughts: 0, through_seq: through, through_id: `r${through}`, scope: "background", rounds: 1 },
      } as Item,
    });
    const card = (id: string, at: string): FeedItem => ({
      id, conversation: "c1", at, kind: "message", body: { text: `standalone ${id}` },
    });
    const ids = (lines: ChatLine[], cards: FeedItem[], from?: number) =>
      displayLines(lines, cards, from).filter((row) => row.kind !== "day").map((row) => row.id);

    const a = fold("fold-a", 10, "2026-12-21T10:00:00.100000001Z", 13);
    const b = fold("fold-b", 20, "2026-12-21T10:00:00.100000003Z", 23);
    const between = card("card-between", "2026-12-21T10:00:00.100000002Z");
    // Date.parse rounds all three to the same millisecond; timeNs keeps the card between A and B.
    expect(ids([a, b], [between])).toEqual(["fold-a", "feed-card-between", "fold-b"]);

    const same = "2026-12-21T10:00:00.200000000Z";
    const sameA = fold("fold-same-a", 30, same, 33);
    const sameB = fold("fold-same-b", 40, same, 43);
    const sameCard = card("card-same", same);
    expect(ids([sameA, sameB], [sameCard])).toEqual(["fold-same-a", "feed-card-same", "fold-same-b"]);

    // An older page supplies A and a card older than A within the same millisecond. `from` is a millisecond floor,
    // so it must not drop that card; each row is emitted once after the page load.
    const oldCard = card("card-old", "2026-12-21T10:00:00.100000000Z");
    const from = Date.parse(a.item.ts!);
    const loaded = ids([a, b], [oldCard, between], from);
    expect(loaded).toEqual(["feed-card-old", "fold-a", "feed-card-between", "fold-b"]);
    expect(new Set(loaded).size).toBe(loaded.length);
  });

  it("holds back feed items older than the loaded page until that page loads, so the newest page never reads as the start", () => {
    // The main conversation shows its newest page; the feed holds the whole history. Days-old cards and their day lines
    // used to stack on top of that page, as if the conversation began there with its messages gone.
    const lines = [seg("s1", noon(1, 10)), seg("s2", noon(1, 30))];
    const all = [feed("days-ago", noon(3)), feed("before-page", noon(1)), feed("in-page", noon(1, 20))];
    const partial = displayLines(lines, all, Date.parse(ago(noon(1, 10))));
    expect(partial.filter((l) => l.kind !== "day").map((l) => l.id)).toEqual(["s1", "feed-in-page", "s2"]);
    expect(partial.filter((l) => l.kind === "day")).toHaveLength(1);
    const complete = displayLines(lines, all);
    expect(complete.filter((l) => l.kind !== "day").map((l) => l.id)).toEqual(["feed-days-ago", "feed-before-page", "s1", "feed-in-page", "s2"]);
  });

  it("dates the loaded page by its oldest item that has a time", () => {
    const item = (seq: number, ts?: string) => ({ id: `i${seq}#0`, seq, role: "assistant", kind: "text", ts }) as Item;
    expect(loadedFrom([item(1), item(2, "2026-11-11T07:58:14Z"), item(3, "2026-11-11T08:00:00Z")])).toBe(Date.parse("2026-11-11T07:58:14Z"));
    expect(loadedFrom([item(1)])).toBeUndefined();
  });

  it("draws a reminder or an event the phone added after its exchange, not a read or a failure", () => {
    const use = (name: string, id: string) => ({ id, seq: 1, role: "assistant", kind: "tool_use", tool_name: name }) as Item;
    const res = (text: string, err = false) => ({ id: "r", seq: 2, role: "user", kind: "tool_result", text, is_error: err }) as Item;
    const ok = quickResult(use("mcp__persona__phone_reminders_create", "u1"), res(JSON.stringify({ id: "R1", title: "打电话", due: "2026-11-07T10:00:00+08:00", list: "提醒事项" })));
    expect(ok).toMatchObject({ kind: "reminder", title: "打电话", place: "提醒事项" });
    const agyWrapped = quickResult(
      use("mcp_persona_phone_reminders_create", "u1b"),
      res("Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n" + JSON.stringify({ id: "R2", title: "Call back", list: "Reminders" })),
    );
    expect(agyWrapped).toMatchObject({ kind: "reminder", title: "Call back", place: "Reminders" });
    expect(quickResult(use("mcp__persona__phone_reminders_list", "u2"), res(JSON.stringify({ id: "x" })))).toBeUndefined();
    expect(quickResult(use("phone_calendar_create_event", "u3"), res("denied", true))).toBeUndefined();
    const step = { kind: "tool" as const, id: "u1", use: use("phone_reminders_create", "u1"), result: res(JSON.stringify({ id: "R1", title: "t" })), images: [] };
    const out = displayLines([seg("s1", 5, [step])], []).map((l) => l.id);
    expect(out.filter((i) => !i.startsWith("day-"))).toEqual(["s1", "quick-u1"]);
  });

  it("never puts a day line back in time, nor the same one twice, when the lines are out of order (#1996)", () => {
    // yesterday, then a line from two days ago (a clock that was behind), then yesterday again, then a day later
    const lines = [seg("s1", noon(2)), seg("s2", noon(3)), seg("s3", noon(2, 10)), seg("s4", noon(1))];
    const out = displayLines(lines, []);
    const days = out.filter((l) => l.kind === "day");
    expect(new Set(days.map((d) => d.id)).size).toBe(days.length);
    const dates = days.map((d) => (d.kind === "day" ? d.date.getTime() : 0));
    expect(dates).toEqual([...dates].sort((a, b) => a - b));
    expect(days).toHaveLength(2);
    expect(out.map((l) => l.id).filter((i) => !i.startsWith("day-"))).toEqual(["s1", "s2", "s3", "s4"]);
  });

  it("names today and yesterday", () => {
    const now = new Date();
    expect(dayLabel(now, now)).toMatch(/^今天 · /);
    const y = new Date(now);
    y.setDate(now.getDate() - 1);
    expect(dayLabel(y, now)).toMatch(/^昨天 · /);
  });
});

describe("a task whose agent did not start (#1077, #1142)", () => {
  const todo = (patch: Partial<Todo> = {}): Todo => ({
    id: "t1", title: "设置页按钮对齐", created_at: "2026-11-04T10:00:00Z", updated_at: "2026-11-04T10:00:00Z", origin: "c1", plan_id: "p1", agents: [], ...patch,
  });
  const plans: Record<string, TaskPlan> = {
    p1: { id: "p1", conversation: "c1", state: "started", tasks: [{ title: "设置页按钮对齐", prompt: "", machine: "box", cwd: "/code/app", todo_id: "t1", error: "rpc: connection closed" }] },
  };

  it("says why from the todo, else from its plan while it has no agent", () => {
    expect(startFailure(todo({ start_error: "launcher not found" }), {})).toBe("launcher not found");
    expect(startFailure(todo(), plans)).toBe("rpc: connection closed"); // a hub before #1077 left the todo open
    expect(startFailure(todo({ agents: [{ machine_id: "box", session_id: "s1", linked_at: "" }] }), plans)).toBeUndefined();
    expect(startFailure(todo(), {})).toBeUndefined(); // may still be starting
  });

  it("is starting only while a dispatch is in flight, never for a to-do nobody dispatched (#7552)", () => {
    const own = todo({ origin: undefined, plan_id: undefined });
    expect(startInFlight(own, {})).toBe(false); // todo_create, made by hand: no plan, no start
    expect(startInFlight(todo(), {})).toBe(true); // a plan made it and its start has not failed
    expect(startInFlight(todo(), plans)).toBe(false); // that start failed
    expect(startInFlight(todo({ start_error: "launcher not found" }), {})).toBe(false);
    const taking = { p2: { id: "p2", conversation: "c1", state: "started" as const, tasks: [{ title: "", prompt: "", machine: "box", cwd: "/code/app", todo_id: "t1" }] } };
    expect(startInFlight(own, taking)).toBe(true); // a plan took over the to-do (it keeps no plan_id)
    expect(startInFlight(own, { p2: { ...taking.p2, state: "dismissed" } })).toBe(false);
  });

  describe("removing it", () => {
    const ok = (body: unknown) => ({ ok: true, status: 200, text: async () => JSON.stringify(body) });
    afterEach(() => vi.unstubAllGlobals());
    const stub = () => {
      const fetcher = vi.fn().mockResolvedValue(ok({ ok: true, todos: [] }));
      vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
      vi.stubGlobal("fetch", fetcher);
      return fetcher;
    };

    it("asks first even when no agent ever started (#18014), then drops its route and its panel", async () => {
      const fetcher = stub();
      setRoute("c1", "t1");
      openPanel({ kind: "task", todo: "t1" });
      const unstarted = todo({ start_error: "x", done_at: "2026-11-04T10:00:05Z" });
      expect(await removeTask(unstarted, async () => false)).toBe(false);
      expect(fetcher).not.toHaveBeenCalled();
      expect(getFeedState().routes.c1).toBe("t1");
      const ask = vi.fn(async (_message: string) => true);
      expect(await removeTask(unstarted, ask)).toBe(true);
      expect(ask).toHaveBeenCalledOnce();
      expect(ask.mock.calls[0][0]).not.toContain("「Agents」页面");
      expect(fetcher.mock.calls.some(([url, init]) => String(url).endsWith("/tasks/t1") && init?.method === "DELETE")).toBe(true);
      expect(getFeedState().routes.c1).toBeUndefined();
      expect(getPanel()).toBeNull();
    });

    it("retries it in place: one POST however many taps, the todo the hub answers put in at once (#1396)", async () => {
      let answer: (v: unknown) => void = () => {};
      const fetcher = vi.fn((_url: string, init?: RequestInit) =>
        init?.method === "POST" ? new Promise((r) => (answer = r)) : Promise.resolve(ok({ todos: [] })),
      );
      vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
      vi.stubGlobal("fetch", fetcher);
      const failed = todo({ start_error: "claude did not become ready within 1m0s", done_at: "2026-11-04T10:00:05Z" });
      const first = retryTask(failed);
      const second = retryTask(failed);
      expect(getFeedState().busy[retryKey("t1")]).toBe(true);
      answer(ok({ todo: { ...failed, start_error: "", done_at: null } }));
      await Promise.all([first, second]);
      const posts = fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
      expect(posts).toHaveLength(1);
      expect(String(posts[0][0])).toMatch(/\/tasks\/t1\/retry$/);
      expect(getFeedState().busy[retryKey("t1")]).toBe(false);
    });

    it("starts it on another launcher only with a hub that takes it: the body names it, else nothing is sent (#10365)", async () => {
      const fetcher = vi.fn((_url: string, init?: RequestInit) => Promise.resolve(ok(init?.method === "POST" ? { todo: todo() } : { todos: [] })));
      vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
      vi.stubGlobal("fetch", fetcher);
      const failed = todo({ start_error: "x", done_at: "2026-11-04T10:00:05Z" });
      const posts = () => fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
      const features = getState().features;
      Object.assign(getState(), { features: ["todo_seen"] });
      // an older hub ignores the body and would start the launcher that failed again: refused here, nothing sent
      await expect(retryOnLauncher(failed, "claude")).rejects.toThrow(t("lib-start-retry.retry_launcher_unsupported"));
      expect(posts()).toHaveLength(0);
      expect(getFeedState().busy[retryKey("t1")]).toBeFalsy();
      Object.assign(getState(), { features: [TASK_RETRY_LAUNCHER_FEATURE] });
      await retryOnLauncher(failed, "claude");
      await retryTask(failed);
      expect(posts().map(([, init]) => init?.body ?? null)).toEqual([JSON.stringify({ launcher: "claude" }), null]);
      Object.assign(getState(), { features });
    });

    it("says why when the hub refuses the retry, and can be tapped again", async () => {
      vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
      vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: false, status: 409, text: async () => JSON.stringify({ error: "「公司 Mac」现在离线，等它连上再重试" }) }));
      await expect(retryTask(todo({ start_error: "x", done_at: "2026-11-04T10:00:05Z" }))).rejects.toThrow("离线");
      expect(getFeedState().busy[retryKey("t1")]).toBe(false);
    });

    it("asks first when its agents ran, and keeps it when the user says no", async () => {
      const fetcher = stub();
      const ran = todo({ agents: [{ machine_id: "box", session_id: "s1", linked_at: "" }] });
      expect(await removeTask(ran, () => false)).toBe(false);
      expect(fetcher).not.toHaveBeenCalled();
      const ask = vi.fn((_message: string) => true);
      expect(await removeTask(ran, ask)).toBe(true);
      expect(ask.mock.calls[0][0]).toContain("「Agents」页面");
      expect(fetcher.mock.calls.some(([, init]) => init?.method === "DELETE")).toBe(true);
    });
  });
});

describe("routing the next message to a task", () => {
  const ok = () => ({ ok: true, status: 200, text: async () => "{}" });
  afterEach(() => vi.unstubAllGlobals());
  // A route is only ever set from a task's card, so the task is in the store.
  const tasks = async (...ids: string[]) => {
    const todos = ids.map((id) => ({ id, title: id, created_at: ago(1), updated_at: ago(1), origin: "c1", agents: [] }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce({ ok: true, status: 200, text: async () => JSON.stringify({ todos }) }));
    vi.stubGlobal("localStorage", { getItem: () => "test" });
    await refreshTodos();
  };

  it("leaves the feed unchanged when a routed response has an empty item ID", async () => {
    const conversation = "route-empty-item";
    await tasks("task-empty-item");
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce({
      ...ok(),
      text: async () => JSON.stringify({ item: { id: "" } }),
    }));
    setRoute(conversation, "task-empty-item");
    const feeds = getFeedState().feeds;

    expect(await sendRouted(conversation, "Continue.")).toBe(true);
    expect(getFeedState().feeds).toEqual(feeds);
  });

  it("addresses the original decision round and refreshes its card after a chat answer", async () => {
    await tasks("task-decision");
    const fetcher = vi.fn()
      .mockResolvedValueOnce(ok())
      .mockResolvedValue({ ok: true, status: 200, text: async () => JSON.stringify({ todos: [] }) });
    vi.stubGlobal("fetch", fetcher);
    setRoute("decision-chat", "task-decision", "2026-11-10T12:00:00.123456Z");
    expect(await sendRouted("decision-chat", "Use the alternative, but keep the current limits.")).toBe(true);
    expect(JSON.parse(fetcher.mock.calls[0][1].body)).toEqual({
      todo_id: "task-decision", asked_at: "2026-11-10T12:00:00.123456Z",
      text: "Use the alternative, but keep the current limits.",
    });
    expect(getFeedState().routes["decision-chat"]).toBeUndefined();
    expect(fetcher.mock.calls.some(([url]) => new URL(String(url), "http://hub").pathname === "/api/v1/todos")).toBe(true);
  });

  it("keeps the decision round attached when its answer fails to send", async () => {
    await tasks("task-decision");
    const fetcher = vi.fn().mockResolvedValue({ ok: false, status: 409, text: async () => JSON.stringify({ error: "offline" }) });
    vi.stubGlobal("fetch", fetcher);
    setRoute("decision-retry", "task-decision", "2026-11-10T12:00:00Z");
    await expect(sendRouted("decision-retry", "Use the alternative.")).rejects.toThrow("offline");
    expect(getFeedState().routes["decision-retry"]).toEqual({ todoId: "task-decision", askedAt: "2026-11-10T12:00:00Z" });
    setRoute("decision-retry", null);
  });

  it("keeps the route after a 503 so the retry still goes to the task", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce({ ok: false, status: 503, text: async () => JSON.stringify({ error: "temporarily unavailable" }) })
      .mockResolvedValueOnce(ok());
    await tasks("task-one");
    vi.stubGlobal("fetch", fetcher);
    setRoute("route-retry", "task-one");

    await expect(sendRouted("route-retry", "继续")).rejects.toThrow("temporarily unavailable");
    expect(getFeedState().routes["route-retry"]).toBe("task-one");
    expect(await sendRouted("route-retry", "继续")).toBe(true);
    expect(getFeedState().routes["route-retry"]).toBeUndefined();
    expect(fetcher.mock.calls.map(([url, init]) => [url, JSON.parse(init.body)])).toEqual([
      ["/api/v1/assistant/conversations/route-retry/route", { todo_id: "task-one", text: "继续" }],
      ["/api/v1/assistant/conversations/route-retry/route", { todo_id: "task-one", text: "继续" }],
    ]);
  });

  it("keeps a different route chosen while the previous message is being sent", async () => {
    let answer!: (value: ReturnType<typeof ok>) => void;
    const fetcher = vi.fn().mockReturnValueOnce(new Promise<ReturnType<typeof ok>>((resolve) => { answer = resolve; }));
    await tasks("task-one", "task-two");
    vi.stubGlobal("fetch", fetcher);
    setRoute("route-switch", "task-one");

    const sending = sendRouted("route-switch", "继续");
    setRoute("route-switch", "task-two");
    answer(ok());
    expect(await sending).toBe(true);
    expect(getFeedState().routes["route-switch"]).toBe("task-two");
    expect(JSON.parse(fetcher.mock.calls[0][1].body)).toEqual({ todo_id: "task-one", text: "继续" });
    setRoute("route-switch", null);
  });

  it("gives the conversation back to Persona once the kept task is gone", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce({ ok: false, status: 409, text: async () => JSON.stringify({ error: "这个任务没有在跑的 Agent" }) })
      .mockResolvedValueOnce({ ok: true, status: 200, text: async () => JSON.stringify({ todos: [] }) });
    await tasks("task-gone");
    vi.stubGlobal("fetch", fetcher);
    setRoute("route-gone", "task-gone");

    await expect(sendRouted("route-gone", "继续")).rejects.toThrow("这个任务没有在跑的 Agent");
    await refreshTodos(); // removed elsewhere: the hub's list no longer has it, so its chip is not drawn
    expect(await sendRouted("route-gone", "继续")).toBe(false);
    expect(getFeedState().routes["route-gone"]).toBeUndefined();
    expect(fetcher).toHaveBeenCalledTimes(2);
  });
});

describe("an answered record (#1231)", () => {
  const answered = (body: Record<string, unknown>): FeedItem => ({ id: "a", conversation: "c1", at: ago(1), kind: "answered", ref: "t", body });

  it("has every question with its answer in full, newlines kept", () => {
    const it = answered({
      question: "先补哪一块？",
      answer: "重试；假服务器",
      items: [{ question: "先补哪一块？", answer: "重试\n和超时" }, { question: "请求怎么处理？", answer: "假服务器" }, { question: "", answer: "" }, "x"],
    });
    expect(answeredItems(it)).toEqual([
      { question: "先补哪一块？", answer: "重试\n和超时" },
      { question: "请求怎么处理？", answer: "假服务器" },
    ]);
  });

  it("shows a record from before it by its line, and nothing for an empty one", () => {
    expect(answeredItems(answered({ question: "使用 Bash", answer: "批准了" }))).toEqual([{ question: "使用 Bash", answer: "批准了" }]);
    expect(answeredItems(answered({ items: [] }))).toEqual([]);
  });
});

describe("a message card's 发送 (#1519)", () => {
  const ok = (body: unknown) => ({ ok: true, status: 200, text: async () => JSON.stringify(body) });
  afterEach(() => vi.unstubAllGlobals());
  const card = (id: string, body: Record<string, unknown> = {}): FeedItem => ({
    id, conversation: "c1", at: ago(5), kind: "message", ref: "example:1", body: { draft: "在修了", ...body },
  });

  it("reads sent from the card the hub keeps, with what went out (the draft for a card from before)", () => {
    expect(cardSent(card("m"))).toBeUndefined();
    expect(cardSent(card("m", { sent_at: "2026-11-04T10:23:00Z", sent: "修好了" }))).toEqual({ at: "2026-11-04T10:23:00Z", text: "修好了" });
    expect(cardSent(card("m", { sent_at: "2026-11-04T10:23:00Z" }))?.text).toBe("");
  });

  it("reads filed from the hub's filed_at only while the card is not sent (#4797)", () => {
    expect(cardFiled(card("m"))).toBeUndefined();
    expect(cardFiled(card("m", { filed_at: "2026-11-05T09:00:00Z" }))).toEqual({ at: "2026-11-05T09:00:00Z" });
    expect(cardFiled(card("m", { filed_at: "2026-11-05T09:00:00Z", sent_at: "2026-11-04T10:23:00Z" }))).toBeUndefined();
  });

  it("takes a card's new body when the hub sends it again (sent on another device)", () => {
    const before = card("m");
    const list = [before];
    expect(mergeInto(list, [card("m")])).toBe(list); // the same: nothing redraws
    const sent = card("m", { sent_at: "2026-11-04T10:23:00Z" });
    expect(mergeInto(list, [sent])).toEqual([sent]);
  });

  it("finds a blank left to fill in", () => {
    expect(draftPlaceholder("确实是 bug，【预计今晚 / 几点前】修好")).toBe("【预计今晚 / 几点前】");
    expect(draftPlaceholder("MR 在 {{链接}}")).toBe("{{链接}}");
    expect(draftPlaceholder("确实是 bug，修好了告诉你")).toBeUndefined();
  });

  it("sends once however many taps, with the card, and draws it sent", async () => {
    resetInboxForTests();
    let answer: (v: unknown) => void = () => {};
    const fetcher = vi.fn((_url: string, init?: RequestInit) => (init?.method === "POST"
      ? new Promise((r) => (answer = r)) : Promise.resolve(ok({ id: "example:1", status: "noise", now: "folded" }))));
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", fetcher);
    const c = card("m1");
    const first = sendMessage(c, "修好了");
    const second = sendMessage(c, "修好了");
    expect(getFeedState().busy.m1).toBe(true);
    expect(fetcher.mock.calls[0][0]).toBe("/api/v1/inbox/example:1");
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    answer(ok({ id: "example:1", done_by: "replied" }));
    await Promise.all([first, second]);
    const posts = fetcher.mock.calls.filter(([, init]) => init?.method === "POST");
    expect(posts).toHaveLength(1);
    expect(String(posts[0][0])).toMatch(/\/inbox\/example:1\/reply$/);
    expect(JSON.parse(String(posts[0][1]?.body))).toEqual({ text: "修好了", card: "m1" });
    const now = getFeedState().feeds.c1?.find((i) => i.id === "m1");
    expect(now && cardSent(now)?.text).toBe("修好了");
    // Sent: a tap from a stale copy does nothing.
    await sendMessage(c, "修好了");
    expect(fetcher.mock.calls.filter(([, init]) => init?.method === "POST")).toHaveLength(1);
  });

  it("sends nothing for a card whose thing was handled elsewhere (#5095)", async () => {
    const fetcher = vi.fn().mockResolvedValue(ok({}));
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", fetcher);
    await sendMessage(card("m3", { filed_at: "2026-11-05T09:00:00Z" }), "修好了");
    expect(fetcher).not.toHaveBeenCalled();
    expect(getFeedState().busy.m3).toBeFalsy();
  });

  it("does not send a draft with a blank, and can be tapped again after a failure", async () => {
    const fetcher = vi.fn().mockResolvedValue({ ok: false, status: 502, text: async () => JSON.stringify({ error: "github: rate limited" }) });
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", fetcher);
    await expect(sendMessage(card("m2"), "【预计今晚 / 几点前】修好")).rejects.toThrow("【预计今晚 / 几点前】");
    expect(fetcher).not.toHaveBeenCalled();
    await expect(sendMessage(card("m2"), "今晚修好")).rejects.toThrow("rate limited");
    expect(getFeedState().busy.m2).toBe(false);
    expect(getFeedState().feeds.c1?.find((i) => i.id === "m2")).toBeUndefined();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(ok({})));
    await sendMessage(card("m2"), "今晚修好");
    expect(cardSent(getFeedState().feeds.c1!.find((i) => i.id === "m2")!)?.text).toBe("今晚修好");
  });
});

describe("a receipt's outcome (#1516)", () => {
  const receipt = (body: Record<string, unknown>): FeedItem => ({ id: "r", conversation: "c1", at: ago(1), kind: "receipt", ref: "t", body });
  it("interrupted when the hub says so, or when an older hub's done receipt has the API error as its summary", () => {
    expect(receiptState(receipt({ state: "interrupted", summary: "模型服务出错，中断了", error: "API Error: 529 Overloaded" }))).toBe("interrupted");
    expect(receiptState(receipt({ state: "done", summary: "API Error: Connection lost mid-response. The response above may be incomplete." }))).toBe("interrupted");
    expect(receiptState(receipt({ state: "done", summary: "修好了 API Error: Connection lost 时的崩溃" }))).toBe("done");
    expect(receiptState(receipt({ state: "failed", summary: "没开起来：x" }))).toBe("failed");
    expect(receiptState(receipt({}))).toBe("done");
  });

  it("a line from a clock ahead does not hide the day lines after it (#1996)", () => {
    const noon = (n: number) => {
      const d = new Date();
      d.setDate(d.getDate() - n);
      d.setHours(12, 0, 0, 0);
      return (Date.now() - d.getTime()) / 60_000;
    };
    // three days ago, then one from a clock years ahead, then two days ago, then yesterday
    const out = displayLines([seg("s1", noon(3)), seg("s2", -5 * 365 * 24 * 60), seg("s3", noon(2)), seg("s4", noon(1))], []);
    const days = out.filter((l) => l.kind === "day");
    expect(days).toHaveLength(3);
    const dates = days.map((d) => (d.kind === "day" ? d.date.getTime() : 0));
    expect(dates).toEqual([...dates].sort((a, b) => a - b));
  });
});

describe("loading a conversation's feed (docs/protocol/protocol.md: since, oldest first, at most 500)", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("reads every page, not just the oldest 500", async () => {
    const t0 = Date.parse("2026-01-01T00:00:00Z");
    const all: FeedItem[] = Array.from({ length: 1201 }, (_, i) => ({ id: `f${String(i).padStart(4, "0")}`, conversation: "c-pages", at: new Date(t0 + i * 1000).toISOString(), kind: "routed", ref: "r" }));
    // the hub's page: after since, oldest first, at most 500
    const fetcher = vi.fn(async (url: string) => {
      const since = new URL(url, "http://hub").searchParams.get("since");
      const items = all.filter((it) => !since || Date.parse(it.at) > Date.parse(since)).slice(0, 500);
      return { ok: true, status: 200, text: async () => JSON.stringify({ items }) };
    });
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", fetcher);
    await loadFeed("c-pages");
    const got = getFeedState().feeds["c-pages"] ?? [];
    expect(got.length).toBe(1201);
    expect(got.at(-1)?.id).toBe("f1200");
  });

  it("a page holding two copies of one item keeps the later one, and items of another conversation go to their own feed", async () => {
    const at = (s: number) => new Date(Date.parse("2026-01-03T00:00:00Z") + s * 1000).toISOString();
    const items: FeedItem[] = [
      { id: "d1", conversation: "c-dup", at: at(2), kind: "routed", ref: "r", body: { draft: "first" } },
      { id: "o1", conversation: "c-dup-other", at: at(1), kind: "routed", ref: "r" },
      { id: "d0", conversation: "c-dup", at: at(1), kind: "routed", ref: "r" },
      { id: "d1", conversation: "c-dup", at: at(2), kind: "routed", ref: "r", body: { draft: "second" } },
    ];
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", vi.fn(async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ items }) })));
    await loadFeed("c-dup");
    const feed = getFeedState().feeds["c-dup"] ?? [];
    expect(feed.map((i) => i.id)).toEqual(["d0", "d1"]);
    expect(field(feed[1], "draft")).toBe("second");
    expect(getFeedState().feeds["c-dup-other"]?.map((i) => i.id)).toEqual(["o1"]);
  });

  it("reads past a full page and applies the snapshot when view_actions is an object, as the hub sends it", async () => {
    const t0 = Date.parse("2026-01-02T00:00:00Z");
    const all: FeedItem[] = Array.from({ length: 501 }, (_, i) => ({ id: `g${String(i).padStart(4, "0")}`, conversation: "c-snap", at: new Date(t0 + i * 1000).toISOString(), kind: "routed", ref: "r" }));
    const answer = { key: "item-1/0", action: "b", client_msg_id: "cid-1", status: "sent", revision: 1, at: "2026-01-02T00:00:00Z" };
    const fetcher = vi.fn(async (url: string) => {
      const since = new URL(url, "http://hub").searchParams.get("since");
      const items = all.filter((it) => !since || Date.parse(it.at) > Date.parse(since)).slice(0, 500);
      // the hub's snapshot (server/internal/assistant/tasks.go): a map of answers, even when empty
      const body = { items, plans: {}, views: {}, view_actions: since ? {} : { [answer.key]: answer }, view_blocks: ["item-1/0"] };
      return { ok: true, status: 200, text: async () => JSON.stringify(body) };
    });
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    vi.stubGlobal("fetch", fetcher);
    await loadFeed("c-snap");
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(getFeedState().feeds["c-snap"]?.length).toBe(501);
    const cards = conversationCards("c-snap");
    expect(cards.actions["item-1/0"]?.client_msg_id).toBe("cid-1");
    expect(cards.blocks["item-1/0"]).toBe(true);
  });
});

it("discards a feed response arriving after deletion, including its plan and cards", async () => {
  const sid = "deleted-feed-race";
  let release!: (r: Response) => void;
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((r) => { release = r; })));
  const read = loadFeed(sid);
  markConversationDeleted("hub", sid);
  release(Response.json({ items: [{ id: "late", conversation: sid, kind: "plan", at: new Date().toISOString() }], plans: { late: { id: "late", conversation: sid, tasks: [], state: "open" } }, task_cards: [] }));
  await read;
  expect(getFeedState().feeds[sid]).toBeUndefined();
  expect(getFeedState().plans.late).toBeUndefined();
  expect(getFeedState().taskCards[sid]).toBeUndefined();
  reset();
});


it("keeps an owner-dismissed plan when an older Main feed snapshot arrives", async () => {
  const conversation = "pending-plan-race";
  const plan: TaskPlan = { id: "pending-race", conversation, tasks: [], state: "open" };
  let release!: (r: Response) => void;
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  vi.stubGlobal("fetch", vi.fn((url: string) => url.includes("/dismiss")
    ? Promise.resolve(Response.json({ plan: { ...plan, state: "dismissed" } }))
    : new Promise<Response>((resolve) => { release = resolve; })));
  try {
    const reading = loadFeed(conversation);
    await dismissPlan(plan);
    release(Response.json({ items: [], plans: { [plan.id]: plan } }));
    await reading;
    expect(getFeedState().plans[plan.id]?.state).toBe("dismissed");
  } finally {
    vi.unstubAllGlobals();
  }
});


it("removes a pending plan after a reconnect snapshot no longer includes it", async () => {
  const conversation = "pending-snapshot-main";
  const plan: TaskPlan = { id: "snapshot-pending", conversation: "routine-snapshot", tasks: [], state: "open" };
  let pending = true;
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ items: [], plans: pending ? { [plan.id]: plan } : {}, pending_plan_ids: pending ? [plan.id] : [] })));
  try {
    await loadFeed(conversation);
    expect(getFeedState().plans[plan.id]?.state).toBe("open");
    pending = false;
    await loadFeed(conversation);
    expect(getFeedState().plans[plan.id]).toBeUndefined();
  } finally { vi.unstubAllGlobals(); }
});

it("clears an already-loaded side plan on the first authoritative empty Main snapshot", async () => {
  const plan: TaskPlan = { id: "side-before-main", conversation: "side-before-main-chat", tasks: [], state: "open" };
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  vi.stubGlobal("fetch", vi.fn(async (url: string) => Response.json(url.includes("side-before-main-chat")
    ? { items: [], plans: { [plan.id]: plan } }
    : { items: [], plans: {}, pending_plan_ids: [] })));
  try {
    await loadFeed(plan.conversation);
    expect(getFeedState().plans[plan.id]?.state).toBe("open");
    await loadFeed("first-empty-main-snapshot");
    expect(getFeedState().plans[plan.id]).toBeUndefined();
  } finally { vi.unstubAllGlobals(); }
});

it("keeps a Today card unchanged when read back from the feed with jsonb key order", async () => {
  const conversation = "today-jsonb-order";
  const written: FeedItem = {
    id: "today-jsonb",
    conversation,
    at: "2026-12-07T08:00:00Z",
    kind: "today",
    body: {
      date: "2026-12-07",
      done: [{ id: "t1", title: "Ship fix", at: "2026-12-07T07:30:00Z" }],
      working: 1,
      unread: 2,
    },
  };
  const stored: FeedItem = {
    ...written,
    body: {
      date: "2026-12-07",
      done: [{ at: "2026-12-07T07:30:00Z", id: "t1", title: "Ship fix" }],
      unread: 2,
      working: 1,
    },
  };
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  vi.stubGlobal("fetch", vi.fn(async (input: string) => {
    const url = new URL(input, "http://localhost");
    if (url.pathname.endsWith("/today")) return Response.json({ item: written });
    return Response.json({ items: [stored] });
  }));
  try {
    await loadToday(conversation);
    const before = getFeedState().feeds[conversation];
    expect(before).toEqual([written]);
    await loadFeed(conversation);
    expect(getFeedState().feeds[conversation]).toBe(before);
    expect(getFeedState().feeds[conversation][0]).toBe(before[0]);
    expect(Object.keys(getFeedState().feeds[conversation][0].body ?? {})).toEqual(["date", "done", "working", "unread"]);
  } finally { vi.unstubAllGlobals(); }
});

it("does not bump a message card revision when re-received with jsonb key order", async () => {
  const conversation = "message-jsonb-revision";
  const initial: FeedItem = {
    id: "msg-jsonb",
    conversation,
    at: "2026-12-07T08:00:00Z",
    kind: "message",
    body: { draft: "hello", target: "alice", channel: "lark" },
  };
  const reordered: FeedItem = {
    ...initial,
    body: { draft: "hello", channel: "lark", target: "alice" },
  };
  const sent: FeedItem = {
    ...initial,
    body: { sent: "hello", draft: "hello", target: "alice", channel: "lark", sent_at: "2026-12-07T08:01:00Z" },
  };
  let feedCalls = 0;
  let release!: (r: Response) => void;
  let socket!: { onmessage?: (message: { data: string }) => void; close(): void };
  class Socket {
    onmessage?: (message: { data: string }) => void;
    constructor() { socket = this; }
    close() {}
  }
  vi.stubGlobal("localStorage", { getItem: () => "tok", setItem() {}, removeItem() {} });
  vi.stubGlobal("location", { protocol: "http:", host: "localhost" });
  vi.stubGlobal("WebSocket", Socket);
  vi.stubGlobal("fetch", vi.fn((input: string) => {
    const url = new URL(input, "http://localhost");
    if (!url.pathname.endsWith("/feed")) return Promise.resolve(Response.json({}));
    feedCalls++;
    if (feedCalls === 1) return Promise.resolve(Response.json({ items: [initial] }));
    return new Promise<Response>((resolve) => { release = resolve; });
  }));
  connect();
  try {
    await loadFeed(conversation);
    const reading = loadFeed(conversation);
    await vi.waitFor(() => expect(release).toBeTypeOf("function"));
    // A live echo with only jsonb-reordered keys must not bump itemRevisions and suppress the in-flight sent update.
    socket.onmessage?.({ data: JSON.stringify({ type: "assistant_feed", item: reordered }) });
    release(Response.json({ items: [sent] }));
    await reading;
    expect(cardSent(getFeedState().feeds[conversation][0])).toEqual({ at: "2026-12-07T08:01:00Z", text: "hello" });
  } finally {
    disconnect();
    vi.unstubAllGlobals();
  }
});
