import { describe, expect, it } from "vitest";
import { LIFE_KEEP, LOOK_MS, SLEEP_MS, startPageLife } from "./page-life";

function harness(hidden = false) {
  let t = 1_000;
  let wall = 1_800_000_000_000;
  const looks: (() => void)[] = [];
  const doc = Object.assign(new EventTarget(), { visibilityState: hidden ? "hidden" : "visible" });
  const win = new EventTarget();
  const life = startPageLife({
    now: () => t,
    wall: () => wall + t,
    every: (fn, ms) => {
      expect(ms).toBe(LOOK_MS);
      looks.push(fn);
      return () => looks.splice(looks.indexOf(fn), 1);
    },
    doc,
    win,
  });
  return {
    life,
    doc,
    win,
    looks,
    advance: (ms: number) => (t += ms),
    sleep: (ms: number) => (wall += ms),
    setWall: (ms: number) => (wall += ms),
    show: (state: "hidden" | "visible") => {
      doc.visibilityState = state;
      doc.dispatchEvent(new Event("visibilitychange"));
    },
    fire: (target: EventTarget, type: string) => target.dispatchEvent(new Event(type)),
    now: () => t,
  };
}

describe("startPageLife", () => {
  it("says how much of a span the page was hidden, including a stretch still open", () => {
    const h = harness();
    h.advance(1_000);
    h.show("hidden"); // 2_000
    h.advance(3_000);
    h.show("visible"); // 5_000
    h.advance(1_000);
    h.show("hidden"); // 6_000
    h.advance(500);
    expect(h.life.away(1_500, 6_500)).toEqual({ hidden_ms: 3_500, frozen_ms: 0, slept_ms: 0 });
    expect(h.life.away(5_000, 6_000)).toEqual({ hidden_ms: 0, frozen_ms: 0, slept_ms: 0 });
    // a page that started hidden counts from its start
    const g = harness(true);
    g.advance(2_000);
    expect(g.life.away(0, g.now()).hidden_ms).toBe(2_000);
  });

  it("says how long the browser froze it, from freeze to resume", () => {
    const h = harness();
    h.fire(h.doc, "freeze"); // 1_000
    h.advance(4_000);
    h.fire(h.doc, "resume"); // 5_000
    h.fire(h.doc, "resume"); // a second resume ends nothing more
    expect(h.life.away(0, 10_000).frozen_ms).toBe(4_000);
    expect(h.life.away(3_000, 4_000).frozen_ms).toBe(1_000);
  });

  it("notices a sleep when the wall clock gets ahead of the page's, and gives it to the spans around it", () => {
    const h = harness();
    h.advance(10_000); // 11_000
    h.sleep(SLEEP_MS - 1); // too little to be a sleep: the clocks drift
    h.looks[0]!();
    h.advance(10_000); // 21_000
    h.sleep(90_000);
    h.fire(h.win, "focus"); // the page looks again: the sleep was between 11_000 and 21_000
    expect(h.life.away(5_000, 25_000).slept_ms).toBe(90_000);
    expect(h.life.away(21_000, 30_000).slept_ms).toBe(0);
    // a span that starts after the wake, before anything looked, is not given the sleep (mark looks first)
    h.advance(1_000); // 22_000
    h.sleep(30_000);
    const start = h.life.mark();
    h.advance(500);
    expect(h.life.away(start, h.now()).slept_ms).toBe(0);
    expect(h.life.away(start - 1, h.now()).slept_ms).toBe(30_000);
    // a wall clock set back is not a sleep, and is the new reference
    h.setWall(-50_000);
    h.advance(1_000);
    expect(h.life.away(start, h.now()).slept_ms).toBe(0);
  });

  it("keeps the last LIFE_KEEP stretches, and stops listening when stopped", () => {
    const h = harness();
    for (let i = 0; i < LIFE_KEEP + 20; i++) {
      h.show("hidden");
      h.advance(10);
      h.show("visible");
      h.advance(10);
    }
    expect(h.life.away(0, h.now()).hidden_ms).toBe(LIFE_KEEP * 10);
    h.life.stop();
    expect(h.looks).toHaveLength(0);
    h.show("hidden");
    h.advance(1_000);
    expect(h.life.away(h.now() - 1_000, h.now()).hidden_ms).toBe(0);
  });
});
