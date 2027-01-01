// What the assistant's chat works out again at each new transcript item: a card's time is parsed once, and a background
// round looks up only the to-dos of the cards in its time window.
import { expect, it, vi } from "vitest";
const parsed = vi.hoisted(() => ({ times: 0 }));
vi.mock("./times", async (original) => {
  const real = await original<typeof import("./times")>();
  return { ...real, timeNs: (at?: string | null) => { parsed.times++; return real.timeNs(at); } };
});
import { u7CompareTime } from "./chat-timeline-u7";
import { compareFeedTime, displayLines, mergeInto, type FeedItem } from "./feed";
import { splitBackgroundActivity } from "./quiet-activity";
import type { Todo } from "./todos";
import type { ChatLine } from "./turns";

const START = Date.parse("2026-11-01T10:00:00Z");
const at = (seconds: number) => new Date(START + seconds * 1000).toISOString();
const card = (id: string, time: unknown, kind: FeedItem["kind"] = "task"): FeedItem => ({ id, conversation: "main", at: time as string, kind, ref: id });

it("parses a card's time once, and only the new card's when one arrives", () => {
  const feed = Array.from({ length: 100 }, (_, i) => card(`c${i}`, at(i)));
  parsed.times = 0;
  expect(displayLines([], feed).filter((row) => row.kind === "feed").map((row) => row.id)).toEqual(feed.map((c) => `feed-${c.id}`));
  expect(parsed.times).toBe(feed.length);
  parsed.times = 0;
  displayLines([], feed);
  expect(mergeInto(feed, [card("new", at(50.5))]).map((c) => c.id).indexOf("new")).toBe(51);
  expect(parsed.times).toBe(1);
});

it("orders cards as comparing their times afresh does", () => {
  const times = [at(1), at(1), "2026-11-01T10:00:01.000000001Z", "2026-11-01T18:00:01+08:00", "2026-11-01T10:00:01.5Z", "1970-01-01T00:00:00Z", "2026-11-31T10:00:00Z", "", "soon", undefined, null, 5];
  const cards = times.flatMap((time, i) => [card(`b${i}`, time), card(`a${i}`, time)]);
  for (const a of cards) for (const b of cards) expect(compareFeedTime(a, b)).toBe(u7CompareTime({ id: a.id, at: a.at }, { id: b.id, at: b.at }));
});

it("keeps a card without a time under the lines, and under an anchored card without one", () => {
  const line = { kind: "background_fold", id: "i", item: { id: "i", seq: 1, ts: at(5), role: "user", kind: "text", text: "x" } } as unknown as ChatLine;
  const ids = (feed: FeedItem[], causalFields: boolean) => displayLines([line], feed, undefined, { causalFields }).filter((row) => row.kind !== "day").map((row) => row.id);
  expect(ids([card("c", "soon")], false)).toEqual(["i", "feed-c"]);
  expect(ids([{ ...card("b", "soon"), after_item_id: "i", causal_seq: 2, causal_epoch: 1 }, card("a", "soon")], true)).toEqual(["i", "feed-b", "feed-a"]);
});

const round = (start: string | undefined, until: string | undefined, detached = false) => ({
  kind: "supervision", id: `r-${start}`, activity: true, live: false, detached, start, until,
  lines: [{ kind: "segment", seg: { id: "s", folds: [], steps: [{ kind: "tool", id: "u", use: { id: "u", tool_input: { ids: ["in", "tie", "edge"] } } }], start } }],
}) as unknown as Extract<ChatLine, { kind: "supervision" }>;
const settled = (ids: string[]) => ids.map((id) => ({ id, title: id, created_at: at(0), updated_at: at(0), done_at: at(1) }) as Todo);

it.each([false, true])("takes the cards of a round's window, to the nanosecond at its end when detached (%s)", (detached) => {
  const feed = [card("before", at(9)), card("in", at(10)), card("tie", "2026-11-01T10:00:20.000000001Z"), card("edge", "2026-11-01T10:00:20.000000002Z"), card("after", at(21))];
  const take = (start: string | undefined, until: string | undefined) => splitBackgroundActivity([round(start, until, detached)], feed, undefined, { todos: settled(feed.map((c) => c.id)) }).activity[0].feed.map((c) => c.id);
  expect(take(at(10), "2026-11-01T10:00:20.000000002Z")).toEqual(detached ? ["in", "tie"] : ["in"]);
  expect(take(undefined, at(30))).toEqual([]); // no start: no card is in it
  expect(take(at(10), undefined)).toEqual(detached ? ["in", "tie", "edge"] : ["in", "tie", "edge", "after"]); // still open
  expect(splitBackgroundActivity([round(at(10), at(30), detached)], [card("old", at(11), "task")], START + 12_000, { todos: settled(["old"]) }).activity[0].feed).toEqual([]); // from before the history loaded
});

it("looks up the to-do of the cards in the window alone", () => {
  const feed = Array.from({ length: 200 }, (_, i) => card(`c${i}`, at(i)));
  const todos = settled(feed.map((c) => c.id));
  const find = vi.spyOn(todos, "find");
  const rounds = Array.from({ length: 20 }, (_, i) => round(at(i * 10), at(i * 10 + 5)));
  const split = splitBackgroundActivity(rounds, feed, undefined, { todos });
  expect(split.activity.map((r) => r.feed.length)).toEqual(rounds.map(() => 5));
  expect(find.mock.calls.length).toBeLessThanOrEqual(20 * 6);
});
