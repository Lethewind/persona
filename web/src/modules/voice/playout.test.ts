import { describe, expect, it } from "vitest";
import { PlayoutTracker } from "./playout";

describe("PlayoutTracker (#33179)", () => {
  it("reports what was received of the reply less what is still to be heard, only when it moved", () => {
    const t = new PlayoutTracker();
    expect(t.report(0)).toBeNull(); // no reply yet
    t.begin(4);
    t.add(0.5);
    t.add(0.5);
    expect(t.report(0.6)).toEqual({ replyID: 4, playedMs: 400 });
    expect(t.report(0.6)).toBeNull();
    expect(t.report(0.6, true)).toEqual({ replyID: 4, playedMs: 400 });
    expect(t.report(0)).toEqual({ replyID: 4, playedMs: 1000 });
  });

  it("counts the previous reply's audio still queued as not this reply's", () => {
    const t = new PlayoutTracker();
    t.begin(5);
    t.add(1);
    // 1.5 s still to be heard: 0.5 s of the reply before it, then all of this one
    expect(t.report(1.5)).toEqual({ replyID: 5, playedMs: 0 });
  });

  it("reports nothing for a reply without an id, or after a reset", () => {
    const t = new PlayoutTracker();
    t.begin(undefined);
    t.add(1);
    expect(t.active).toBe(false);
    expect(t.report(0, true)).toBeNull();
    t.begin(6);
    t.add(1);
    t.reset();
    expect(t.report(0, true)).toBeNull();
  });
});
