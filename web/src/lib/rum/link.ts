// The page's link (docs/web/web.md "Telemetry"): what the browser says of its connection, and what happened on it, for
// lib/rum/rum.ts. Its own spans, kind `net`, each in a trace of its own; all of them, not sampled (they are few and
// counted), unless the server said it takes none (#38414):
//
//  - net.change: the connection's type, effective type or Save-Data changed (navigator.connection's change event);
//  - net.offline: from the browser's `offline` to its `online`;
//  - ws.drop: from the app's socket going down (lib/store.ts onAppSocket) to its next hello, with the attempts it took,
//    why it went (the server restarting, the browser offline, the page hidden, or other), the socket's close code, and
//    how long of it the page was hidden, offline or frozen and the computer asleep (lib/rum/page-life.ts); a drop still
//    open when the page goes away (pagehide) is sent then, `cancelled`;
//  - http.retry: a request sent again after it failed (lib/api.ts resends a GET after a network failure or a 502, 503 or
//    504, and lib/ops.ts a write with the same X-Persona-Op-Id), from its first try to its last answer, with its tries
//    and the last status.
//
// `snapshot()` is the connection now, which every operation and page view carries. Chrome and Edge have
// navigator.connection (`type` only on Android); Safari and Firefox only navigator.onLine, so their spans say only
// net.state. A span covers at most NET_MAX_MS, the end of a longer drop or offline stretch (the manager takes no span that
// started more than ten minutes before it arrives); `down_ms` is its whole length. An offline stretch the page closes
// during is not sent. Nothing here names a host, an address or a request's ids. Never throws.

import type { PageLife } from "./page-life";
import type { WebSpan } from "./sender";
import { newSpanId, newTraceId } from "./trace";

/** The longest a link span covers: the last minutes of a longer one. */
export const NET_MAX_MS = 8 * 60_000;
/** A GET that failed and is sent again within this is a retry (lib/api.ts waits 300 ms, then 1 s). */
export const GET_RETRY_MS = 2_000;
/** A write sent again with the same op id within this is a retry (lib/ops.ts: every 4 s at most). */
export const WRITE_RETRY_MS = 10_000;
/** Two connection changes this close: only the later one is sent. */
export const CHANGE_MS = 2_000;
const DAY_MS = 7 * 24 * 3600_000;

const TYPES = new Set(["bluetooth", "cellular", "ethernet", "mixed", "none", "other", "unknown", "wifi", "wimax"]);
const EFFECTIVE = new Set(["slow-2g", "2g", "3g", "4g"]);
/** What lib/api.ts and lib/ops.ts send again: no answer, or a gateway's. */
const RETRIED = new Set([0, 502, 503, 504]);

interface Connection extends EventTarget {
  type?: string;
  effectiveType?: string;
  rtt?: number;
  downlink?: number;
  saveData?: boolean;
}

type Attrs = Record<string, string | number>;
type Status = NonNullable<WebSpan["status"]>;

/** The connection as the browser says it now: net.state always, the rest where navigator.connection has it. */
export function connectionAttrs(nav: { onLine?: boolean; connection?: unknown } | undefined): Attrs {
  const out: Attrs = {};
  if (!nav) return out;
  out["net.state"] = nav.onLine === false ? "offline" : "online";
  const c = nav.connection as Connection | undefined;
  if (!c || typeof c !== "object") return out;
  if (typeof c.type === "string" && TYPES.has(c.type)) out["net.type"] = c.type;
  if (typeof c.effectiveType === "string" && EFFECTIVE.has(c.effectiveType)) out["net.effective_type"] = c.effectiveType;
  if (typeof c.rtt === "number" && Number.isFinite(c.rtt) && c.rtt >= 0) out["net.rtt"] = Math.round(c.rtt);
  if (typeof c.downlink === "number" && Number.isFinite(c.downlink) && c.downlink >= 0) out["net.downlink_kbps"] = Math.round(c.downlink * 1000);
  if (typeof c.saveData === "boolean") out["net.save_data"] = c.saveData ? "on" : "off";
  return out;
}

export interface LinkDeps {
  now(): number;
  /** A time from now() in Unix milliseconds. */
  epoch(t: number): number;
  /** Whether the server may take spans: false once it said it takes none. */
  takes(): boolean;
  /** When the page was hidden or frozen and the computer asleep (lib/rum/page-life.ts). */
  life?: PageLife | null;
  emit(span: WebSpan): void;
  setTimer(fn: () => void, ms: number): unknown;
  clearTimer(t: unknown): void;
  /** An event worth a breadcrumb for error reports. */
  crumb?(name: string, status: string): void;
  /** The app's socket: called with true at each hello, false (with the close event's code) when it went down. */
  onAppSocket?(fn: (live: boolean, code?: number) => void): () => void;
  /** Whether the app's socket is live now. */
  socketLive?(): boolean;
  /** Called whenever the app's state changes (lib/store.ts subscribe). */
  subscribe?(fn: () => void): () => void;
  /** The socket's reconnect state: when it tries next, whether the server said it is restarting. */
  link?(): { nextTry?: number; restarting?: boolean };
  nav?: { onLine?: boolean; connection?: unknown };
  win?: EventTarget;
  doc?: { visibilityState?: string } & EventTarget;
}

/** What the request hook is told of a request, and tells back. */
export interface LinkRequest {
  /** It is the same request sent again. */
  retry: boolean;
  /** What a try of it and the tries after it share ("" for a request that is never sent again). */
  key: string;
  /** How long it may still be sent again after ending with status: 0 when it will not be. */
  retryWithin(status: number): number;
  end(status: number, at: number): void;
}

interface Stretch {
  at: number;
  hidden: number;
  hiddenSince: number | null;
  offline: number;
  offlineSince: number | null;
  snapshot: Attrs;
}

interface Drop extends Stretch {
  attempts: number;
  lastTry: number | undefined;
  restart: boolean;
  code: number | undefined;
  offlineAtStart: boolean;
  hiddenAtStart: boolean;
}

interface Chain {
  key: string;
  method: string;
  route: string;
  start: number;
  attempts: number;
  failedAt: number | null;
  timer: unknown;
}

export interface Link {
  snapshot(): Attrs;
  request(method: string, path: string, route: string, opId: string, at: number): LinkRequest;
  stop(): void;
}

export function startLink(deps: LinkDeps): Link {
  const nav: { onLine?: boolean; connection?: unknown } | undefined = deps.nav ?? (typeof navigator === "undefined" ? undefined : navigator);
  const win = deps.win ?? (typeof window === "undefined" ? undefined : window);
  const doc = deps.doc ?? (typeof document === "undefined" ? undefined : document);
  const stops: (() => void)[] = [];
  let stopped = false;
  const snapshot = () => connectionAttrs(nav);
  const hidden = () => doc?.visibilityState === "hidden";
  const offline = () => nav?.onLine === false;

  function send(name: string, start: number, end: number, status: Status, attrs: Attrs) {
    if (stopped) return;
    try {
      deps.crumb?.(name, status);
    } catch {
      // a breadcrumb is never worth an error
    }
    if (!deps.takes()) return;
    const whole = Math.max(0, end - start);
    const covered = Math.min(whole, NET_MAX_MS);
    deps.emit({
      trace_id: newTraceId(),
      span_id: newSpanId(),
      kind: "net",
      name,
      start: deps.epoch(end - covered),
      duration: Math.round(covered),
      status,
      attrs,
    });
  }

  const listen = (target: EventTarget | undefined, type: string, fn: () => void) => {
    if (!target) return;
    target.addEventListener(type, fn);
    stops.push(() => target.removeEventListener(type, fn));
  };

  // ── hidden and offline time inside a stretch ───────────

  function open(at: number): Stretch {
    return { at, hidden: 0, hiddenSince: hidden() ? at : null, offline: 0, offlineSince: offline() ? at : null, snapshot: snapshot() };
  }

  function close(s: Stretch, at: number) {
    if (s.hiddenSince !== null) s.hidden += at - s.hiddenSince;
    if (s.offlineSince !== null) s.offline += at - s.offlineSince;
    s.hiddenSince = s.offlineSince = null;
  }

  const lengths = (s: Stretch, at: number): Attrs => {
    const away = deps.life?.away(s.at, at);
    return {
      hidden_ms: Math.round(Math.min(s.hidden, DAY_MS)),
      offline_ms: Math.round(Math.min(s.offline, DAY_MS)),
      down_ms: Math.round(Math.min(at - s.at, DAY_MS)),
      ...(away && { frozen_ms: away.frozen_ms, slept_ms: away.slept_ms }),
    };
  };

  // ── offline stretches ──────────────────────────────────

  let off: Stretch | null = offline() ? open(deps.now()) : null;
  listen(win, "offline", () => {
    if (!off) off = open(deps.now());
    if (drop && drop.offlineSince === null) drop.offlineSince = deps.now();
  });
  listen(win, "online", () => {
    const at = deps.now();
    if (drop && drop.offlineSince !== null) {
      drop.offline += at - drop.offlineSince;
      drop.offlineSince = null;
    }
    const s = off;
    off = null;
    if (!s) return;
    close(s, at);
    const { hidden_ms, down_ms } = lengths(s, at);
    send("net.offline", s.at, at, "ok", { ...snapshot(), hidden_ms, down_ms });
  });
  listen(doc, "visibilitychange", () => {
    const at = deps.now();
    for (const s of [off, drop]) {
      if (!s) continue;
      if (hidden() && s.hiddenSince === null) s.hiddenSince = at;
      else if (!hidden() && s.hiddenSince !== null) {
        s.hidden += at - s.hiddenSince;
        s.hiddenSince = null;
      }
    }
  });

  // ── connection changes ─────────────────────────────────

  const shape = (a: Attrs) => `${a["net.type"] ?? ""}|${a["net.effective_type"] ?? ""}|${a["net.save_data"] ?? ""}`;
  let lastShape = shape(snapshot());
  let changeTimer: unknown = null;
  const conn = nav?.connection as Connection | undefined;
  if (conn && typeof conn.addEventListener === "function") {
    listen(conn, "change", () => {
      if (changeTimer !== null) deps.clearTimer(changeTimer);
      changeTimer = deps.setTimer(() => {
        changeTimer = null;
        const now = snapshot();
        const next = shape(now);
        if (next === lastShape) return;
        lastShape = next;
        const at = deps.now();
        send("net.change", at, at, "ok", now);
      }, CHANGE_MS);
    });
  }

  // ── the app's socket ───────────────────────────────────

  let live = deps.socketLive?.() ?? false;
  let drop: Drop | null = null;
  if (deps.onAppSocket) {
    stops.push(
      deps.onAppSocket((up, code) => {
        if (stopped) return;
        const at = deps.now();
        if (up) {
          live = true;
          endDrop("ok", at);
        } else if (live) {
          live = false;
          const s = open(at);
          drop = { ...s, attempts: 0, lastTry: deps.link?.().nextTry, restart: Boolean(deps.link?.().restarting), code, offlineAtStart: s.offlineSince !== null, hiddenAtStart: s.hiddenSince !== null };
        }
      }),
    );
  }
  // a drop the page goes away during: sent now (lib/rum/rum.ts flushes the queue with keepalive on pagehide after this)
  listen(win, "pagehide", () => endDrop("cancelled", deps.now()));

  function endDrop(status: Status, at: number) {
    const d = drop;
    drop = null;
    if (!d) return;
    close(d, at);
    const cause = d.restart ? "restart" : d.offlineAtStart || d.offline > 0 ? "offline" : d.hiddenAtStart ? "hidden" : "other";
    const attrs: Attrs = { ...d.snapshot, attempts: Math.max(1, d.attempts), cause, ...lengths(d, at) };
    // a close event's code (1000-4999); none when the app closed the socket itself
    if (d.code !== undefined && Number.isInteger(d.code) && d.code >= 1000 && d.code <= 4999) attrs.close_code = d.code;
    send("ws.drop", d.at, at, status, attrs);
  }
  if (deps.subscribe && deps.link) {
    const link = deps.link;
    stops.push(
      deps.subscribe(() => {
        const d = drop;
        if (!d) return;
        const l = link();
        if (l.restarting) d.restart = true;
        // each failed attempt (and the drop itself) sets when the next one is
        if (l.nextTry && l.nextTry !== d.lastTry) {
          d.lastTry = l.nextTry;
          d.attempts++;
        }
      }),
    );
  }

  // ── requests sent again ────────────────────────────────

  const chains = new Map<string, Chain>();

  function finish(c: Chain, status: Status, code: number, at: number) {
    if (c.timer !== null) deps.clearTimer(c.timer);
    if (chains.get(c.key) === c) chains.delete(c.key);
    if (c.attempts > 1) send("http.retry", c.start, at, status, { ...snapshot(), route: c.route, method: c.method, attempts: c.attempts, status_code: Math.max(0, code) });
  }

  function request(method: string, path: string, route: string, opId: string, at: number): LinkRequest {
    const key = opId ? `op ${opId}` : method === "GET" ? `GET ${path}` : "";
    if (!key || stopped) return { retry: false, key: "", retryWithin: () => 0, end() {} };
    const gap = opId ? WRITE_RETRY_MS : GET_RETRY_MS;
    let chain = chains.get(key);
    let retry = false;
    if (chain && chain.failedAt !== null && at - chain.failedAt <= gap) {
      retry = true;
      chain.attempts++;
      chain.failedAt = null;
      if (chain.timer !== null) deps.clearTimer(chain.timer);
      chain.timer = null;
    } else {
      chain = { key, method, route, start: at, attempts: 1, failedAt: null, timer: null };
      chains.set(key, chain);
    }
    const c = chain;
    return {
      retry,
      key,
      retryWithin: (status) => (RETRIED.has(status) ? gap : 0),
      end(status, endAt) {
        if (stopped || chains.get(key) !== c) return;
        if (status < 0) finish(c, "cancelled", 0, endAt);
        else if (!RETRIED.has(status)) finish(c, status >= 400 ? "failed" : "ok", status, endAt);
        else {
          // it may be sent again: wait for that, and give up after the gap
          c.failedAt = endAt;
          c.timer = deps.setTimer(() => {
            c.timer = null;
            finish(c, "failed", status, endAt);
          }, gap);
        }
      },
    };
  }

  return {
    snapshot,
    request,
    stop() {
      if (stopped) return;
      stopped = true;
      if (changeTimer !== null) deps.clearTimer(changeTimer);
      for (const c of chains.values()) if (c.timer !== null) deps.clearTimer(c.timer);
      chains.clear();
      stops.forEach((s) => {
        try {
          s();
        } catch {
          // stopping goes on
        }
      });
    },
  };
}
