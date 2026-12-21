import { describe, expect, it } from "vitest";
import { keepRecording, RESTART_FIRST_MS, RESTART_MOST_MS, RESTART_SHORT_MS } from "./sentry-replay";

function harness() {
  let now = 1_000_000;
  let hidden = false;
  let end: ((reason: string) => void) | null = null;
  let unhooked = 0;
  const target = new EventTarget();
  const starts: number[] = [];
  const stop = keepRecording(
    () => starts.push(now),
    (cb) => {
      end = cb;
      return () => unhooked++;
    },
    { now: () => now, target, hidden: () => hidden },
  );
  return {
    starts,
    stop,
    unhooked: () => unhooked,
    advance: (ms: number) => (now += ms),
    end: (reason: string) => end!(reason),
    use: (type = "pointerdown") => target.dispatchEvent(new Event(type)),
    hide: (h: boolean) => (hidden = h),
  };
}

describe("keepRecording", () => {
  it("starts another replay at the first activity once RESTART_FIRST_MS have passed since the SDK ended one for good", () => {
    const h = harness();
    h.advance(10 * 60_000);
    h.end("sendError");
    h.use();
    h.advance(RESTART_FIRST_MS - 1);
    h.use("keydown");
    expect(h.starts).toHaveLength(0);
    h.advance(1);
    h.use("wheel");
    h.use("pointerdown");
    expect(h.starts).toHaveLength(1);
  });

  it("leaves alone our own stop and an idle or full replay's end, which the SDK follows itself", () => {
    const h = harness();
    for (const reason of ["manual", "sessionExpired"]) {
      h.end(reason);
      h.advance(RESTART_MOST_MS);
      h.use();
    }
    expect(h.starts).toHaveLength(0);
  });

  it("waits while the page is hidden, and starts when the person comes back to it", () => {
    const h = harness();
    h.end("mutationLimit");
    h.hide(true);
    h.advance(RESTART_FIRST_MS);
    h.use();
    expect(h.starts).toHaveLength(0);
    h.hide(false);
    h.use("visibilitychange");
    expect(h.starts).toHaveLength(1);
  });

  it("doubles the wait while each replay it started ends again soon, and goes back to the first once one lasts", () => {
    const h = harness();
    h.advance(RESTART_SHORT_MS);
    const waits: number[] = [];
    for (let i = 0; i < 7; i++) {
      h.end("sendError");
      const ended = h.starts.length;
      let waited = 0;
      while (h.starts.length === ended) {
        h.advance(1_000);
        waited += 1_000;
        h.use();
      }
      waits.push(waited);
      h.advance(1_000); // each one ends again a second later
    }
    expect(waits).toEqual([30_000, 60_000, 120_000, 240_000, 480_000, 600_000, 600_000]);
    h.advance(RESTART_SHORT_MS);
    h.end("eventBufferOverflow");
    h.advance(RESTART_FIRST_MS);
    h.use();
    expect(h.starts).toHaveLength(8);
  });

  it("stops listening and unhooks from the SDK when stopped", () => {
    const h = harness();
    h.end("sendError");
    h.stop();
    h.advance(RESTART_MOST_MS);
    h.use();
    expect(h.starts).toHaveLength(0);
    expect(h.unhooked()).toBe(1);
  });
});
