// The page's operations as spans (docs/web/web.md "Telemetry"): which page it is, what the user did, how long each
// stage took, which script held a frame, and a W3C trace on the page's own requests so the Persona server can continue
// it. Loaded by lib/error-reports-start.ts only while the hello's `features` has `telemetry_rum`, never on the first
// screen: it hooks in from outside (listeners in the capture phase, PerformanceObserver, the global fetch, the store's
// hub events). Every name comes from lib/rum/names.ts. Never throws.
//
// An operation starts at an input (pointer, Enter / Space / Escape, a scroll) or at a route change with no input. Its
// name, strongest first: the control's data-testid in OP_BY_TESTID, its first request in OP_BY_REQUEST, the route
// change it caused (chat.switch, nav), the control's region and action (sidebar.expand, main.toggle), any other
// request (ui.request). An input that gets none of these is not an operation. It ends once its requests are back, what
// it waits for has come (a send's receipt or echo, a switched chat's items) and the page has painted after that.
// Typing in the composer is its own operation, composer.input: one a stretch of keys, with how many and each one's time
// to the next frame painted (keyStats), never a key or a word. Every span carries the page's own build (entryBuild).
// Every operation and page view also carries the connection as it was when it started (lib/rum/link.ts, which sends
// the page's link spans itself), and an operation the number of its requests that were sent again.

import type { Route } from "../router";
import { hookFetch, type RequestHook } from "./fetch-hook";
import { frameStats, keyStats, LONG_FRAME_MS, longFrameAttrs, MAX_FRAMES, type LongFrameEntry } from "./frames";
import { pageCounts, probeLayout, ruleCounts, sheetCount, type RuleCounts } from "./layout-probe";
import { BISECT_RUNS, bisectAttributes, bisectHasRules, bisectOrder, bisectSheets, browserBrand, entryHasRules, HAS_RUNS, hasRunAttributes, pageForeign, pageSheets } from "./sheet-bisect";
import { startLink, type LinkDeps } from "./link";
import { pageLife, type PageLife } from "./page-life";
import { actionOf, chatOf, controlOf, inComposer, OP_BY_REQUEST, pageType, regionOf, REQUEST_OP, testidOp, typingTarget } from "./names";
import { SpanSender, type SendReply, type WebSpan } from "./sender";
import { newSpanId, newTraceId, traceparent } from "./trace";

export const RUM_FEATURE = "telemetry_rum";
/** The wall clock and the page's this far apart: the page's clock stood still (a sleep), and spans move with the wall clock. */
export const CLOCK_DRIFT_MS = 1_000;
/** After a click (or a key), how long what it causes still names the operation. */
export const NAME_WINDOW_MS = 100;
/** A pointer pressed that never clicks is given up after this. */
export const PRESS_MS = 1_000;
/** After an operation starts, how long a new request still belongs to it; after its last request ends, CASCADE_MS. */
export const ATTACH_MS = 2_000;
export const CASCADE_MS = 300;
/** While a request of its own is out, an operation takes new ones for this long after its start. */
const PENDING_ATTACH_MS = 10_000;
/** With nothing left to wait for, this much quiet and then a paint end an operation. */
export const QUIET_MS = 50;
export const SCROLL_END_MS = 300;
export const OP_MAX_MS = 15_000;
export const SEND_MAX_MS = 30_000;
export const SWITCH_MAX_MS = 10_000;
/** A reply waits for the model: followed this long for its first token. */
export const REPLY_MAX_MS = 300_000;
/** Typing in the composer is one operation (composer.input) until a key is TYPING_PAUSE_MS after the one before, or
 *  the stretch has run TYPING_MOST_MS or taken TYPING_KEYS keys; the next key starts another. */
export const TYPING_PAUSE_MS = 1_000;
export const TYPING_MOST_MS = 30_000;
export const TYPING_KEYS = 500;
/** Keys that type nothing by themselves. Read only to leave them out: no key is collected. */
const MODIFIERS = new Set(["Shift", "Control", "Alt", "AltGraph", "Meta", "CapsLock", "Fn", "OS"]);
/** Frame intervals are counted for an operation's first FRAMES_MS. */
export const FRAMES_MS = 10_000;
/** The layout probe (layout-probe.ts): at most once a minute, when the browser is next idle. */
export const PROBE_MS = 60_000;
/** An ended send still takes its late receipt, and a long frame its ended operation, this long. */
const RECENT_MS = 60_000;
const MAX_RECENT = 50;
const MAX_OPEN = 6;
const MAX_VIEW_BUFFER = 20;
/** The page's own reports are not anyone's operation. */
const IGNORED = new Set(["/telemetry/web", "/telemetry/envelope", "/error-reports"]);
const SEND = "POST /sessions/:id/:id/messages";

type Status = NonNullable<WebSpan["status"]>;
type Input = "pointer" | "key" | "wheel" | "route" | "hub";
type Source = "none" | "request" | "fallback" | "route" | "table" | "testid" | "fixed";
const RANK: Record<Source, number> = { none: 0, request: 1, fallback: 2, route: 3, table: 4, testid: 5, fixed: 6 };
type Chat = { mid?: string; sid: string };

interface Op {
  name: string | null;
  source: Source;
  fallback: string | null;
  trace: string;
  span: string;
  parent?: string;
  sampled: boolean;
  start: number;
  page: string;
  from?: string;
  input: Input;
  marks: Record<string, number>;
  pending: number;
  paints: number;
  waits: Set<string>;
  frames: number[];
  /** Until when a new request belongs to it; -1: none ever does. */
  attachUntil: number;
  failed: boolean;
  chat?: Chat;
  ended: boolean;
  endAt?: number;
  quiet: unknown;
  limit: unknown;
  nameTimer: unknown;
  requests: number;
  /** Its requests that were sent again after they failed. */
  retries: number;
  /** The connection when it started (lib/rum/link.ts). */
  net: Record<string, string | number>;
  replied?: boolean;
  /** A stretch of typing's times from a key to the next frame painted (composer.input). */
  keys?: number[];
  /** When the last key's frame was painted. */
  typedUntil?: number;
}

interface View {
  trace: string;
  span: string;
  sampled: boolean;
  undecided: boolean;
  buffer: WebSpan[];
  start: number;
  page: string;
  longFrames: number;
  blocking: number;
  ops: number;
  net: Record<string, string | number>;
}

export interface RumDeps {
  send(spans: WebSpan[], keepalive: boolean): Promise<SendReply>;
  /** Whether the hello still says `telemetry_rum`. */
  enabled(): boolean;
  route(): { route: Route; search: string };
  subscribeRoute(fn: () => void): () => void;
  onHubEvent(type: string, fn: (msg: Record<string, unknown>) => void): () => void;
  /** The ids of the app's own modules. */
  modules(): readonly string[];
  /** An API path as a pattern, ids as `:id` (lib/error-reports.ts pathPattern, passed in so this chunk shares none of
   *  the reporter's code, which would make it a chunk of its own on the first screen's preload list). */
  pathPattern(path: string): string;
  /** An operation ended: a breadcrumb for error reports. */
  crumb?(op: string, status: string): void;
  /** What an error report reads of the operation running (its tags); null stops it. */
  errorContext?(fn: (() => Record<string, string> | null) | null): void;
  /** The app's socket and reconnect state, the browser's navigator and window, for lib/rum/link.ts. */
  link?: Pick<LinkDeps, "onAppSocket" | "socketLive" | "subscribe" | "link" | "nav" | "win">;
  /** When the page was hidden or frozen and the computer asleep (lib/rum/page-life.ts); tests pass null for none. */
  life?: PageLife | null;
  /** Whether the Sentry SDK runs (lib/sentry/sentry-start.ts): it then traces the page loads, navigations and requests
   *  itself, so no page view or request span is sent here and no `traceparent` added; operations and long frames are. */
  sdk?(): boolean;
  /** A span the Sentry SDK sends as it is (epoch milliseconds), while it runs; for sheet-bisect.ts, a temporary diagnostic. */
  sdkSpan?(name: string, attrs: Record<string, string | number>, start: number, end: number): void;
  base?: string;
  /** The page's own build (names.ts entryBuild), on every span; none for a development build. */
  build?: string;
  // The page; tests replace them.
  doc?: Document;
  scope?: { fetch: typeof fetch };
  origin?: string;
  href?: () => string;
  now?: () => number;
  timeOrigin?: number;
  /** The wall clock (Date.now()). */
  wall?: () => number;
  random?: () => number;
  afterPaint?: (fn: () => void) => void;
  frame?: (fn: (t: number) => void) => unknown;
  setTimer?: (fn: () => void, ms: number) => unknown;
  clearTimer?: (t: unknown) => void;
  observe?: (type: string, fn: (entries: LongFrameEntry[]) => void) => (() => void) | null;
  /** Runs fn when the browser is idle (requestIdleCallback); without one the layout probe does not run. */
  idle?: ((fn: () => void) => unknown) | null;
}

function observeEntries(type: string, fn: (entries: LongFrameEntry[]) => void): (() => void) | null {
  if (typeof PerformanceObserver === "undefined" || !PerformanceObserver.supportedEntryTypes?.includes(type)) return null;
  try {
    const o = new PerformanceObserver((list) => fn(list.getEntries() as unknown as LongFrameEntry[]));
    o.observe({ type });
    return () => o.disconnect();
  } catch {
    return null;
  }
}

const str = (v: unknown) => (typeof v === "string" ? v : "");

function decode(seg: string | undefined): string {
  try {
    return decodeURIComponent(seg ?? "");
  } catch {
    return seg ?? "";
  }
}

/** Starts following the page's operations; the returned function stops it all and sends nothing more. */
export function startRum(deps: RumDeps): () => void {
  const doc = deps.doc ?? document;
  const now = deps.now ?? (() => performance.now());
  const timeOrigin = deps.timeOrigin ?? performance.timeOrigin;
  const random = deps.random ?? Math.random;
  const setTimer = deps.setTimer ?? ((fn: () => void, ms: number) => setTimeout(fn, ms));
  const clearTimer = deps.clearTimer ?? ((t: unknown) => clearTimeout(t as ReturnType<typeof setTimeout>));
  const frame = deps.frame ?? ((fn: (t: number) => void) => requestAnimationFrame(fn));
  const afterPaint = deps.afterPaint ?? ((fn: () => void) => void frame(() => setTimer(fn, 0)));
  const origin = deps.origin ?? location.origin;
  const observe = deps.observe ?? observeEntries;
  const wall = deps.wall ?? (() => Date.now());
  // A span's Unix time: the page's clock from its origin, the origin moved on once the wall clock and the page's have
  // drifted more than CLOCK_DRIFT_MS apart (the page's clock stands still while the computer sleeps, on some systems),
  // as the Sentry SDK does with its own. Kept fixed, every span fell behind by each sleep, and the manager takes none
  // that started over ten minutes ago: a tab left open across a sleep sent nothing more (#38414).
  let clockOrigin = timeOrigin;
  const epoch = (t: number) => {
    const current = wall() - now();
    if (Math.abs(current - clockOrigin) > CLOCK_DRIFT_MS) clockOrigin = current;
    return Math.round((clockOrigin + t) * 10) / 10;
  };
  const ms = (n: number) => Math.max(0, Math.round(n));

  let stopped = false;
  let ratio = 0;
  let ratioKnown = false;
  const open: Op[] = [];
  let recent: Op[] = [];
  const stops: (() => void)[] = [];

  const sender = new SpanSender({ send: deps.send, now, setTimer, clearTimer, onReply });
  const emit = (span: WebSpan) => {
    if (stopped) return;
    sender.push(deps.build ? { ...span, attrs: { ...span.attrs, build: deps.build } } : span);
  };

  const link = startLink({
    ...deps.link,
    doc,
    now,
    epoch,
    takes: () => !ratioKnown || ratio > 0,
    life: deps.life === undefined ? pageLife() : deps.life,
    emit,
    setTimer,
    clearTimer,
    crumb: deps.crumb,
  });
  stops.push(link.stop);

  function onReply(reply: SendReply) {
    if (reply.enabled === false) {
      stop();
      return;
    }
    const r = reply.trace_ratio;
    if (typeof r !== "number" || !(r >= 0 && r <= 1)) return;
    ratio = r;
    if (!ratioKnown) {
      ratioKnown = true;
      if (view?.undecided) decideView(view);
    }
  }

  // ── page views ─────────────────────────────────────────

  const here = () => {
    const { route, search } = deps.route();
    return { page: pageType(route, search, deps.modules()), chat: chatOf(route) };
  };
  let last = here();
  let view: View | null = null;

  function beginView(page: string) {
    view = { trace: newTraceId(), span: newSpanId(), sampled: ratioKnown && random() < ratio, undecided: !ratioKnown, buffer: [], start: now(), page, longFrames: 0, blocking: 0, ops: 0, net: link.snapshot() };
  }

  function decideView(v: View) {
    v.undecided = false;
    v.sampled = random() < ratio;
    if (v.sampled) v.buffer.forEach(emit);
    v.buffer = [];
  }

  function endView(status: Status) {
    const v = view;
    view = null;
    if (!v || !v.sampled || deps.sdk?.()) return;
    emit({
      trace_id: v.trace,
      span_id: v.span,
      kind: "page",
      name: v.page,
      start: epoch(v.start),
      duration: ms(now() - v.start),
      status,
      attrs: { page: v.page, long_frames: v.longFrames, blocking: Math.round(v.blocking), ops: v.ops, ...v.net },
    });
  }

  // ── operations ─────────────────────────────────────────

  function begin(input: Input, at: number, opts: { name?: string | null; source?: Source; fallback?: string | null; parent?: Op; max?: number; attach?: boolean; page?: string; paint?: boolean }): Op {
    while (open.length >= MAX_OPEN) end(open[0]!, "cancelled");
    const parent = opts.parent;
    const op: Op = {
      name: opts.name ?? null,
      source: opts.name ? (opts.source ?? "fixed") : "none",
      fallback: opts.fallback ?? null,
      trace: parent?.trace ?? newTraceId(),
      span: newSpanId(),
      parent: parent?.span,
      sampled: parent ? parent.sampled : ratioKnown && random() < ratio,
      start: at,
      page: opts.page ?? view?.page ?? last.page,
      input,
      marks: {},
      pending: 0,
      paints: 0,
      waits: new Set(),
      frames: [],
      attachUntil: opts.attach === false ? -1 : at + ATTACH_MS,
      failed: false,
      ended: false,
      quiet: null,
      limit: null,
      nameTimer: null,
      requests: 0,
      retries: 0,
      net: link.snapshot(),
    };
    open.push(op);
    limit(op, opts.max ?? OP_MAX_MS);
    if (opts.paint !== false) paintMark(op, "first_paint");
    if (input !== "hub") startFrames();
    return op;
  }

  function limit(op: Op, max: number) {
    if (op.limit !== null) clearTimer(op.limit);
    op.limit = setTimer(() => end(op, "timeout"), Math.max(0, op.start + max - now()));
  }

  /** Names it if `source` says more than what named it so far. */
  function rename(op: Op, name: string, source: Source) {
    if (RANK[source] <= RANK[op.source]) return;
    op.name = name;
    op.source = source;
  }

  function nameWindow(op: Op, wait: number) {
    if (op.nameTimer !== null) clearTimer(op.nameTimer);
    op.nameTimer = setTimer(() => {
      op.nameTimer = null;
      if (op.ended) return;
      if (op.fallback) rename(op, op.fallback, "fallback");
      if (op.name) settle(op);
      else drop(op);
    }, wait);
  }

  function drop(op: Op) {
    for (const t of [op.quiet, op.limit, op.nameTimer]) if (t !== null) clearTimer(t);
    op.ended = true;
    const i = open.indexOf(op);
    if (i >= 0) open.splice(i, 1);
  }

  function paintMark(op: Op, key: string, then?: () => void) {
    op.paints++;
    afterPaint(() => {
      op.paints--;
      if (op.ended) return;
      if (!(key in op.marks)) op.marks[key] = ms(now() - op.start);
      if (then) then();
      else settle(op);
    });
  }

  function settle(op: Op) {
    if (op.ended || !op.name || op.nameTimer !== null) return;
    if (op.quiet !== null) {
      clearTimer(op.quiet);
      op.quiet = null;
    }
    if (op.pending > 0 || op.paints > 0 || op.waits.size > 0) return;
    op.quiet = setTimer(() => {
      op.quiet = null;
      if (op.ended || op.pending > 0 || op.paints > 0 || op.waits.size > 0) return;
      paintMark(op, "rendered", () => {
        if (op.pending > 0 || op.waits.size > 0) {
          delete op.marks.rendered;
          settle(op);
        } else end(op, op.failed ? "failed" : "ok");
      });
    }, QUIET_MS);
  }

  function end(op: Op, status: Status, at = now()) {
    if (op.ended) return;
    drop(op);
    op.endAt = at;
    if (!op.name) return; // never named: not an operation
    if (view) view.ops++;
    recent.push(op);
    const cutoff = at - RECENT_MS;
    recent = recent.filter((o) => (o.endAt ?? 0) > cutoff).slice(-MAX_RECENT);
    try {
      deps.crumb?.(op.name, status);
    } catch {
      // a breadcrumb is never worth an error
    }
    if (!op.sampled) return;
    const attrs: Record<string, string | number> = { page: op.page, input: op.input, requests: op.requests, ...frameStats(op.frames), ...(op.keys ? keyStats(op.keys) : {}), ...op.net };
    if (op.from) attrs.from = op.from;
    if (op.retries > 0) attrs.retries = op.retries;
    for (const [key, value] of Object.entries(op.marks)) attrs[`t.${key}`] = value;
    emit({ trace_id: op.trace, span_id: op.span, parent_id: op.parent, kind: "op", name: op.name, start: epoch(op.start), duration: ms(at - op.start), status, attrs });
  }

  const matches = (chat: Chat | undefined, mid: string, sid: string) => !!chat && chat.sid === sid && (!chat.mid || !mid || chat.mid === mid);

  function findChat(name: string, mid: string, sid: string): Op | undefined {
    for (const list of [open, recent]) {
      for (let i = list.length - 1; i >= 0; i--) {
        const op = list[i]!;
        if (op.name === name && matches(op.chat, mid, sid)) return op;
      }
    }
    return undefined;
  }

  // ── inputs ─────────────────────────────────────────────

  function plausible(ts: number): number {
    const t = now();
    return Number.isFinite(ts) && ts > 0 && ts <= t && t - ts < 10_000 ? ts : t;
  }

  function input(kind: Input, target: EventTarget | null, ts: number, key?: string) {
    if (stopped || !(target instanceof Element)) return;
    // A new input replaces one that nothing has named yet.
    for (const op of [...open]) if (!op.name) drop(op);
    const named = testidOp(target);
    const control = controlOf(target);
    const action = key === "Escape" ? "dismiss" : control ? actionOf(control) : null;
    const fallback = action ? `${regionOf(control ?? target)}.${action}` : null;
    const op = begin(kind, plausible(ts), { name: named, source: "testid", fallback, paint: kind !== "pointer" });
    if (!op.name) nameWindow(op, kind === "pointer" ? PRESS_MS : NAME_WINDOW_MS);
  }

  const onPointer = (e: Event) => input("pointer", e.target, e.timeStamp);
  const onKey = (e: Event) => {
    const k = e as KeyboardEvent;
    if (k.isComposing || k.repeat) return;
    if (k.key === " " && typingTarget(k.target)) return; // typing, not pressing a control
    if (k.key === "Enter" || k.key === " " || k.key === "Escape") input("key", k.target, k.timeStamp, k.key);
  };

  // Typing in the composer: each key's time to the next frame painted, one operation a stretch.
  let typing: Op | null = null;
  let typingTimer: unknown = null;
  function endTyping(op: Op) {
    if (typing === op) typing = null;
    end(op, "ok", op.typedUntil ?? now());
  }
  const onType = (e: Event) => {
    const k = e as KeyboardEvent;
    if (stopped || MODIFIERS.has(k.key) || !inComposer(k.target)) return;
    const at = plausible(k.timeStamp);
    if (typing && !typing.ended && (at - typing.start > TYPING_MOST_MS || (typing.keys?.length ?? 0) >= TYPING_KEYS)) endTyping(typing);
    if (!typing || typing.ended) {
      typing = begin("key", at, { name: "composer.input", attach: false, max: TYPING_MOST_MS + TYPING_PAUSE_MS + 5_000, paint: false });
      typing.keys = [];
    }
    const op = typing;
    afterPaint(() => {
      if (op.ended) return;
      const painted = now();
      op.keys!.push(Math.max(0, painted - at));
      op.typedUntil = Math.max(op.typedUntil ?? 0, painted);
    });
    if (typingTimer !== null) clearTimer(typingTimer);
    typingTimer = setTimer(() => {
      typingTimer = null;
      endTyping(op);
    }, TYPING_PAUSE_MS);
  };
  // The click a press ends in: what it causes from here names the operation, and its paint is the first one.
  const onClick = () => {
    if (stopped) return;
    const op = open[open.length - 1];
    if (!op || op.input !== "pointer" || now() - op.start > PRESS_MS) return;
    if (!("first_paint" in op.marks)) paintMark(op, "first_paint");
    if (!op.name || op.nameTimer !== null) nameWindow(op, NAME_WINDOW_MS);
  };

  let scrollOp: Op | null = null;
  let scrollTimer: unknown = null;
  const onScroll = (e: Event) => {
    if (stopped) return;
    const at = now();
    if (!scrollOp || scrollOp.ended) {
      const region = e.target instanceof Element ? regionOf(e.target) : "other";
      scrollOp = begin("wheel", at, { name: `${region}.scroll`, attach: false, max: FRAMES_MS, paint: false });
    }
    const op = scrollOp;
    if (scrollTimer !== null) clearTimer(scrollTimer);
    scrollTimer = setTimer(() => {
      scrollTimer = null;
      end(op, "ok", at);
      if (scrollOp === op) scrollOp = null;
    }, SCROLL_END_MS);
  };

  const listen = (type: string, fn: (e: Event) => void) => {
    doc.addEventListener(type, fn, { capture: true, passive: true });
    stops.push(() => doc.removeEventListener(type, fn, { capture: true }));
  };
  listen("pointerdown", onPointer);
  listen("keydown", onKey);
  listen("keydown", onType);
  listen("click", onClick);
  listen("wheel", onScroll);
  listen("touchmove", onScroll);

  // ── requests ───────────────────────────────────────────

  function attachTarget(at: number): Op | null {
    for (let i = open.length - 1; i >= 0; i--) {
      const op = open[i]!;
      if (op.attachUntil < 0 || at < op.start) continue;
      if (at <= op.attachUntil || (op.pending > 0 && at - op.start <= PENDING_ATTACH_MS)) return op;
    }
    return null;
  }

  function onRequest(method: string, path: string, at: number, opId: string): RequestHook | null {
    if (stopped || !deps.enabled()) return null;
    if (IGNORED.has(path)) return null;
    const pattern = deps.pathPattern(path);
    const tried = link.request(method, path, pattern, opId, at);
    const op = attachTarget(at);
    if (!op) return { headers: {}, end: tried.end };
    const route = `${method} ${pattern}`;
    const byTable = Object.hasOwn(OP_BY_REQUEST, route) ? OP_BY_REQUEST[route]! : null;
    if (op.requests === 0 && byTable) rename(op, byTable, "table");
    else if (!op.name) rename(op, op.fallback ?? REQUEST_OP, op.fallback ? "fallback" : "request");
    if (op.nameTimer !== null) {
      clearTimer(op.nameTimer);
      op.nameTimer = null;
    }
    if (route === SEND && op.name === "chat.send" && !op.chat) {
      const [, , mid, sid] = path.split("/");
      op.chat = { mid: decode(mid), sid: decode(sid) };
      op.waits.add("receipt");
      limit(op, SEND_MAX_MS);
    }
    op.pending++;
    op.requests++;
    if (tried.retry) {
      op.retries++;
      op.waits.delete(`retry ${tried.key}`);
    }
    const span = newSpanId();
    // the SDK's own request spans and trace context while it runs
    const traced = op.sampled && !deps.sdk?.();
    const headers: Record<string, string> = traced ? { traceparent: traceparent(op.trace, span, true), "X-Client-Request-Id": span } : {};
    return {
      headers,
      end(status, endAt) {
        tried.end(status, endAt);
        op.pending--;
        if (!op.ended && !("response" in op.marks)) op.marks.response = ms(endAt - op.start);
        // a request the app sends again (lib/api.ts, lib/ops.ts): the operation waits for that try, and fails only
        // when none comes
        const again = op.ended ? 0 : tried.retryWithin(status);
        if (again > 0) {
          const wait = `retry ${tried.key}`;
          op.waits.add(wait);
          op.attachUntil = Math.max(op.attachUntil, endAt + again);
          setTimer(() => {
            if (!op.waits.delete(wait)) return;
            op.failed = true;
            settle(op);
          }, again);
        } else if (status === 0 || status >= 500) op.failed = true;
        if (op.pending === 0) op.attachUntil = Math.max(op.attachUntil, endAt + CASCADE_MS);
        if (traced && !stopped) {
          emit({
            trace_id: op.trace,
            span_id: span,
            parent_id: op.span,
            kind: "http",
            name: route,
            start: epoch(at),
            duration: ms(endAt - at),
            status: status < 0 ? "cancelled" : status === 0 || status >= 400 ? "failed" : "ok",
            attrs: { route: pattern, method, status_code: Math.max(0, status) },
          });
        }
        settle(op);
      },
    };
  }

  stops.push(hookFetch(deps.scope ?? globalThis, { origin, base: deps.base ?? "", href: deps.href ?? (() => location.href), now, onRequest }));

  // ── route changes ──────────────────────────────────────

  stops.push(
    deps.subscribeRoute(() => {
      if (stopped) return;
      const next = here();
      const prev = last;
      last = next;
      const sameChat = (prev.chat?.sid ?? "") === (next.chat?.sid ?? "");
      if (next.page === prev.page && sameChat) return;
      const at = now();
      routeAt = at;
      if (next.page === "inbox") inboxSeen = true;
      endView("ok");
      beginView(next.page);
      const name = next.chat && !sameChat ? "chat.switch" : "nav";
      const latest = open[open.length - 1];
      const op = latest && latest.attachUntil >= 0 && at - latest.start <= PRESS_MS ? latest : begin("route", at, { name, source: "route", page: next.page });
      rename(op, name, "route");
      // A switch still waiting for its chat's data when the person goes on never gets it: it ends cancelled now, not
      // at SWITCH_MAX_MS as a timeout that counts a wait nobody had.
      for (const o of [...open]) if (o !== op && o.name === "chat.switch" && o.waits.has("data")) end(o, "cancelled", at);
      op.page = next.page;
      op.from = prev.page;
      if (op.nameTimer !== null) {
        clearTimer(op.nameTimer);
        op.nameTimer = null;
      }
      if (op.name === "chat.switch" && next.chat) {
        op.chat = next.chat;
        op.waits.add("data");
        limit(op, SWITCH_MAX_MS);
      }
      paintMark(op, "route_paint");
    }),
  );

  // ── the hub's events ───────────────────────────────────

  function firstToken(op: Op) {
    if (!op.waits.delete("first_token")) return;
    paintMark(op, "first_token", () => end(op, "ok"));
  }

  stops.push(
    deps.onHubEvent("message_send_state", (m) => {
      if (stopped) return;
      const state = str(m.state);
      const send = findChat("chat.send", str(m.machine_id), str(m.session_id));
      if (!send) return;
      if (state === "failed") send.failed = true;
      if (!send.ended && send.waits.delete("receipt")) {
        if (state === "processing") paintMark(send, "processing");
        else settle(send);
      }
      if (state === "processing" && !send.replied) {
        send.replied = true;
        const reply = begin("hub", now(), { name: "chat.reply", parent: send, max: REPLY_MAX_MS, attach: false, page: send.page, paint: false });
        reply.chat = send.chat;
        reply.waits.add("first_token");
      }
    }),
  );

  stops.push(
    deps.onHubEvent("items", (m) => {
      if (stopped) return;
      const mid = str(m.machine_id);
      const sid = str(m.session_id);
      const roles = new Set((Array.isArray(m.items) ? m.items : []).map((i: unknown) => (i && typeof i === "object" ? (i as { role?: unknown }).role : undefined)));
      for (const op of [...open]) {
        if (!matches(op.chat, mid, sid)) continue;
        if (op.name === "chat.send" && roles.has("user") && !("echo" in op.marks)) {
          op.waits.delete("receipt");
          paintMark(op, "echo");
        } else if (op.name === "chat.reply" && roles.has("assistant")) firstToken(op);
        else if (op.name === "chat.switch" && op.waits.delete("data")) paintMark(op, "data");
      }
    }),
  );

  stops.push(
    deps.onHubEvent("delta", (m) => {
      if (stopped) return;
      for (const op of [...open]) if (op.name === "chat.reply" && matches(op.chat, str(m.machine_id), str(m.session_id))) firstToken(op);
    }),
  );

  // ── frames ─────────────────────────────────────────────

  let ticking = false;
  let lastFrame: number | null = null;

  function startFrames() {
    if (ticking || stopped) return;
    ticking = true;
    lastFrame = null;
    frame(tick);
  }

  function tick(t: number) {
    ticking = false;
    if (stopped) return;
    const live = open.filter((o) => o.input !== "hub" && t - o.start <= FRAMES_MS);
    if (lastFrame !== null) {
      const interval = t - lastFrame;
      for (const op of live) if (t > op.start && op.frames.length < MAX_FRAMES) op.frames.push(interval);
    }
    lastFrame = t;
    if (live.length && doc.visibilityState !== "hidden") {
      ticking = true;
      frame(tick);
    }
  }

  const stopFrames = observe("long-animation-frame", (entries) => {
    if (stopped) return;
    for (const e of entries) {
      if (!(e.duration >= LONG_FRAME_MS)) continue;
      const attrs = longFrameAttrs(e, origin);
      let owner: Op | undefined;
      for (const list of [open, recent]) {
        for (let i = list.length - 1; i >= 0 && !owner; i--) {
          const o = list[i]!;
          if (o.name && o.start <= e.startTime && e.startTime <= (o.endAt ?? Infinity)) owner = o;
        }
      }
      attrs.page = owner?.page ?? view?.page ?? last.page;
      if (owner?.name) attrs.op = owner.name;
      if (view) {
        view.longFrames++;
        view.blocking += Number(attrs.blocking) || 0;
      }
      const span = (trace: string, parent: string): WebSpan => ({ trace_id: trace, span_id: newSpanId(), parent_id: parent, kind: "long_frame", name: "long_frame", start: epoch(e.startTime), duration: ms(e.duration), attrs });
      if (owner?.sampled) emit(span(owner.trace, owner.span));
      else if (view?.undecided) {
        if (view.buffer.length < MAX_VIEW_BUFFER) view.buffer.push(span(view.trace, view.span));
      } else if (view?.sampled) emit(span(view.trace, view.span));
    }
  });
  if (stopFrames) stops.push(stopFrames);

  // ── layout probe ───────────────────────────────────────

  // Once a minute, at the browser's next idle moment, on a sampled page view that is shown and while no operation
  // runs: one forced layout and one style pass, the composer's own measure, and the page's counts (layout-probe.ts).
  const idle = deps.idle === undefined ? (typeof requestIdleCallback === "function" ? (fn: () => void) => requestIdleCallback(() => fn()) : null) : deps.idle;
  let routeAt = now();
  let inboxSeen = last.page === "inbox";
  let rules: RuleCounts | null = null;
  const probe = () => {
    const v = view;
    if (stopped || !v?.sampled || doc.visibilityState === "hidden" || open.some((o) => o.name)) return;
    const at = now();
    const measured = probeLayout(doc, now, true);
    const counted = now();
    if (rules?.sheets !== sheetCount(doc)) rules = ruleCounts(doc);
    const counts = pageCounts(doc);
    const end = now();
    emit({
      trace_id: v.trace,
      span_id: newSpanId(),
      parent_id: v.span,
      kind: "probe",
      name: "layout",
      start: epoch(at),
      duration: ms(end - at),
      attrs: { page: v.page, ...measured, ...rules, ...counts, counts_us: Math.round((end - counted) * 1000), inbox: inboxSeen ? 1 : 0, since_route_s: Math.round((at - routeAt) / 1000), age_s: Math.round(at / 1000) },
    });
    // Temporary diagnostics (sheet-bisect.ts), sent through the Sentry SDK while it runs: once the sheets have changed,
    // a sheet run at the next idle moment (at most BISECT_RUNS a page session); on the other minutes, the entry sheet's
    // :has() rules one by one (at most HAS_RUNS); and what else is on the page, sent again only when that changes.
    if (!idleSoon || !deps.sdkSpan || !deps.sdk?.()) return;
    const sheets = sheetCount(doc);
    if (sheets !== bisectAt && bisectRuns < BISECT_RUNS && !bisectWaiting) {
      bisectAt = sheets;
      bisectWaiting = true;
      idleSoon(bisect);
    } else if (hasNext < hasTotal && hasRuns < HAS_RUNS && !hasWaiting) {
      hasWaiting = true;
      idleSoon(hasRun);
    }
    // keyed on what something else put there, not on the app's own menus and dialogs
    if (pageSpans < PAGE_SPANS) {
      const counted = now();
      const c = pageForeign(doc, origin);
      const key = [c.outside_root_unmanaged, c.shadow_roots, c.foreign_sheets, c.foreign_style_nodes, c.foreign_link_nodes].join();
      if (key !== pageKey) {
        pageKey = key;
        pageSpans++;
        deps.sdkSpan("layout.page", { ...brandNow(), ...c, elements: counts.elements }, epoch(counted), epoch(now()));
      }
    }
  };
  const brandNow = () => browserBrand(globalThis.navigator as Parameters<typeof browserBrand>[0]);
  let hasNext = 0, hasTotal = Infinity, hasRuns = 0, hasWaiting = false;
  let pageKey = "", pageSpans = 0;
  const PAGE_SPANS = 20;
  const hasRun = () => {
    hasWaiting = false;
    if (stopped || !deps.sdkSpan || !deps.sdk?.() || doc.visibilityState === "hidden" || open.some((o) => o.name)) return;
    const rules = entryHasRules(doc, origin);
    hasTotal = rules.length;
    if (!rules.length) return;
    hasRuns++;
    const at = now();
    const run = bisectHasRules(doc, now, rules, hasNext);
    hasNext = run.next;
    deps.sdkSpan("layout.has_rules", hasRunAttributes(run, brandNow(), { run: hasRuns, elements: doc.getElementsByTagName("*").length }), epoch(at), epoch(now()));
  };
  const bisectSeen = new WeakSet<object>();
  let bisectAt = -1, bisectRuns = 0, bisectWaiting = false;
  const idleSoon = deps.idle === undefined
    ? (typeof requestIdleCallback === "function" ? (fn: () => void) => requestIdleCallback(() => fn(), { timeout: 10_000 }) : null)
    : deps.idle;
  const bisect = () => {
    bisectWaiting = false;
    if (stopped || !deps.sdkSpan || !deps.sdk?.() || doc.visibilityState === "hidden" || open.some((o) => o.name)) return;
    const order = bisectOrder(pageSheets(doc), bisectSeen, origin);
    if (!order.length) return;
    bisectRuns++;
    const at = now();
    const run = bisectSheets(doc, now, order, bisectSeen, origin);
    deps.sdkSpan("layout.sheets", bisectAttributes(run, brandNow(), { run: bisectRuns, elements: doc.getElementsByTagName("*").length }), epoch(at), epoch(now()));
  };
  if (idle) {
    let probeTimer: unknown = null;
    const tick = () => {
      if (stopped) return;
      probeTimer = setTimer(tick, PROBE_MS);
      idle(probe);
    };
    probeTimer = setTimer(tick, PROBE_MS);
    stops.push(() => clearTimer(probeTimer));
  }

  // ── hidden, errors, start ──────────────────────────────

  const onVisibility = () => {
    if (stopped) return;
    if (doc.visibilityState === "hidden") {
      for (const op of [...open]) end(op, "hidden");
      endView("hidden");
      void sender.flush(true);
    } else if (!view) {
      last = here();
      beginView(last.page);
    }
  };
  doc.addEventListener("visibilitychange", onVisibility);
  stops.push(() => doc.removeEventListener("visibilitychange", onVisibility));
  // after the link's own pagehide (a drop still open), whatever is queued goes out before the page does
  const onPageHide = () => void sender.flush(true);
  const win = deps.link?.win ?? (typeof window === "undefined" ? undefined : window);
  win?.addEventListener("pagehide", onPageHide);
  stops.push(() => win?.removeEventListener("pagehide", onPageHide));

  deps.errorContext?.(() => {
    const at = now();
    let op: Op | undefined;
    for (let i = open.length - 1; i >= 0 && !op; i--) if (open[i]!.name) op = open[i];
    if (!op) op = recent.filter((o) => (o.endAt ?? 0) > at - 10_000).at(-1);
    if (!op?.name) return null;
    const tags: Record<string, string> = { op: op.name };
    if (op.sampled) tags.trace = op.trace.slice(0, 16);
    return tags;
  });

  beginView(last.page);
  sender.hello();

  function stop() {
    if (stopped) return;
    stopped = true;
    for (const op of [...open]) drop(op);
    if (scrollTimer !== null) clearTimer(scrollTimer);
    if (typingTimer !== null) clearTimer(typingTimer);
    stops.forEach((s) => {
      try {
        s();
      } catch {
        // stopping goes on
      }
    });
    sender.stop();
    deps.errorContext?.(null);
  }
  return stop;
}
