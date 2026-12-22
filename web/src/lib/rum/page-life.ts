// The page's own life (docs/web/web.md "Telemetry", #38414): when it was hidden, when the browser froze it (the
// document's freeze and resume events, Chrome's) and when the computer slept (the wall clock got ahead of the page's
// clock, which stands still in sleep on some systems), so a span can say how much of it the page was away for: a
// request or a dropped socket of a background tab is then told from one on a bad network. Times are the page's clock
// (performance.now() milliseconds). It keeps the last LIFE_KEEP stretches of each kind. Never throws.

/** Stretches kept of each kind. */
export const LIFE_KEEP = 100;
/** The wall clock got this much further than the page's since the last look: the computer slept in between. */
export const SLEEP_MS = 2_000;
/** How often it looks at the clocks while nothing happens (a hidden page's timers may run less often). */
export const LOOK_MS = 30_000;
const WEEK_MS = 7 * 24 * 3600_000;

/** How much of a span the page was away for, in whole milliseconds. */
export interface Away {
  hidden_ms: number;
  frozen_ms: number;
  slept_ms: number;
}

export interface PageLife {
  /** The page's clock now, after a look at the clocks: a sleep that ended before now is placed before it, so a span
   *  that starts here is not given a sleep it did not span. */
  mark(): number;
  /** How much of from..to (the page's clock) the page was hidden or frozen, and the sleeps noticed in it. */
  away(from: number, to: number): Away;
  stop(): void;
}

export interface PageLifeDeps {
  /** The page's clock. */
  now(): number;
  /** The wall clock (Date.now()). */
  wall(): number;
  every(fn: () => void, ms: number): () => void;
  doc?: { visibilityState?: string } & EventTarget;
  win?: EventTarget;
}

/** A stretch of the page's clock; an open one has no end yet. */
type Stretch = { from: number; to: number | null };
/** A sleep noticed between two looks, and how long it was by the wall clock. */
type Sleep = { from: number; to: number; ms: number };

export function startPageLife(deps: PageLifeDeps): PageLife {
  const hidden: Stretch[] = [];
  const frozen: Stretch[] = [];
  const slept: Sleep[] = [];
  const stops: (() => void)[] = [];
  const trim = (list: unknown[]) => {
    if (list.length > LIFE_KEEP) list.splice(0, list.length - LIFE_KEEP);
  };
  let lastLook = deps.now();
  let lead = deps.wall() - lastLook;

  function look(): number {
    const at = deps.now();
    const next = deps.wall() - at;
    if (next - lead > SLEEP_MS) {
      slept.push({ from: lastLook, to: at, ms: next - lead });
      trim(slept);
    }
    // a wall clock set back (or forward by less than a sleep) is the new reference
    lead = next;
    lastLook = at;
    return at;
  }
  const begin = (list: Stretch[]) => {
    const at = look();
    const last = list.at(-1);
    if (!last || last.to !== null) list.push({ from: at, to: null });
    trim(list);
  };
  const end = (list: Stretch[]) => {
    const at = look();
    const last = list.at(-1);
    if (last && last.to === null) last.to = at;
  };
  const listen = (target: EventTarget | undefined, type: string, fn: () => void) => {
    if (!target) return;
    target.addEventListener(type, fn);
    stops.push(() => target.removeEventListener(type, fn));
  };

  if (deps.doc?.visibilityState === "hidden") hidden.push({ from: lastLook, to: null });
  listen(deps.doc, "visibilitychange", () => (deps.doc?.visibilityState === "hidden" ? begin(hidden) : end(hidden)));
  listen(deps.doc, "freeze", () => begin(frozen));
  listen(deps.doc, "resume", () => end(frozen));
  for (const type of ["focus", "pageshow", "online"]) listen(deps.win, type, look);
  stops.push(deps.every(look, LOOK_MS));

  const overlap = (list: Stretch[], from: number, to: number) =>
    list.reduce((sum, s) => sum + Math.max(0, Math.min(s.to ?? to, to) - Math.max(s.from, from)), 0);
  const whole = (ms: number) => Math.round(Math.min(Math.max(0, ms), WEEK_MS));

  return {
    mark() {
      try {
        return look();
      } catch {
        return deps.now();
      }
    },
    away(from, to) {
      try {
        look();
        const sleeps = slept.reduce((sum, s) => (s.from < to && s.to > from ? sum + s.ms : sum), 0);
        return { hidden_ms: whole(overlap(hidden, from, to)), frozen_ms: whole(overlap(frozen, from, to)), slept_ms: whole(sleeps) };
      } catch {
        return { hidden_ms: 0, frozen_ms: 0, slept_ms: 0 };
      }
    },
    stop() {
      for (const stop of stops.splice(0)) stop();
    },
  };
}

let shared: PageLife | null = null;

/** The page's own, started on first use; none outside a browser. */
export function pageLife(): PageLife | null {
  if (shared || typeof document === "undefined" || typeof performance === "undefined") return shared;
  shared = startPageLife({
    now: () => performance.now(),
    wall: () => Date.now(),
    every: (fn, ms) => {
      const id = setInterval(fn, ms);
      return () => clearInterval(id);
    },
    doc: document,
    win: typeof window === "undefined" ? undefined : window,
  });
  return shared;
}
