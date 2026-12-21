// @vitest-environment jsdom
// A page nobody looks at (#36064): its window lost the focus, or it is hidden. The hints it gets wait AWAY_HINT_MS for
// their read instead of the shown page's 2 s, and looking at it again reads at once what waited, at the shown pace.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import { AWAY_HINT_MS, pageAway, SessionList, type ListPage } from "./session-list";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));

type Row = { id: string; rank: number };
const page = (patch: Partial<ListPage<Row>> = {}): ListPage<Row> => ({
  sessions: [{ id: "a", rank: 1 }], remove: [], has_more: false, revision: "r1", total: 1, ...patch,
});
const make = () => new SessionList<Row>("/sessions", (r) => r.id, (a, b) => b.rank - a.rank, undefined, undefined, { counts: false });
const reads = () => vi.mocked(api).mock.calls.length;
const blur = () => window.dispatchEvent(new Event("blur")); // jsdom's document.hasFocus() is false: nothing has it
const focus = () => window.dispatchEvent(new Event("focus"));

beforeEach(() => {
  vi.useFakeTimers();
  vi.mocked(api).mockReset().mockResolvedValue(page({ revision: "r2" }) as never);
  focus();
});
afterEach(() => {
  focus();
  vi.useRealTimers();
});

describe("SessionList on a page nobody looks at", () => {
  it("reads a hint once AWAY_HINT_MS after its last read while the window has no focus, and at once when it has it again", async () => {
    const list = make();
    await list.load();
    blur();
    expect(pageAway()).toBe(true);
    list.invalidate({ revision: "r3" }); // the first after a quiet stretch reads at once, as on a shown page
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toBe(2);
    list.invalidate({ revision: "r4" });
    await vi.advanceTimersByTimeAsync(2_000 + 100);
    expect(reads()).toBe(2); // the shown page's window is over, the away one is not
    await vi.advanceTimersByTimeAsync(AWAY_HINT_MS - 2_000);
    expect(reads()).toBe(3);

    list.invalidate({ revision: "r5" });
    await vi.advanceTimersByTimeAsync(3_000);
    expect(reads()).toBe(3);
    focus(); // looked at again, more than 2 s after the last read: the waiting read goes now
    expect(pageAway()).toBe(false);
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toBe(4);
    await vi.advanceTimersByTimeAsync(AWAY_HINT_MS);
    expect(reads()).toBe(4); // and nothing of the away wait is left
  });

  it("reads a focused, shown page's hints at the shown pace", async () => {
    const list = make();
    await list.load();
    list.invalidate({ revision: "r3" });
    await vi.advanceTimersByTimeAsync(0);
    expect(reads()).toBe(2);
    list.invalidate({ revision: "r4" });
    await vi.advanceTimersByTimeAsync(2_000);
    expect(reads()).toBe(3);
  });
});
