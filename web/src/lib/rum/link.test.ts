import { describe, expect, it } from "vitest";
import { CHANGE_MS, connectionAttrs, GET_RETRY_MS, NET_MAX_MS, startLink, WRITE_RETRY_MS, type LinkDeps } from "./link";
import { startPageLife } from "./page-life";
import type { WebSpan } from "./sender";

class Conn extends EventTarget {
  type?: string;
  effectiveType? = "4g";
  rtt? = 100;
  downlink? = 1.55;
  saveData? = false;
}

function harness(opts: { takes?: boolean; live?: boolean } = {}) {
  let t = 10_000;
  let slept = 0; // how far the wall clock got ahead of the page's (lib/rum/page-life.ts)
  let ids = 0;
  const timers: { at: number; id: number; fn: () => void }[] = [];
  const spans: WebSpan[] = [];
  const crumbs: string[] = [];
  const win = new EventTarget();
  const doc = Object.assign(new EventTarget(), { visibilityState: "visible" });
  const connection = new Conn();
  const nav = { onLine: true, connection };
  let socket: ((live: boolean, code?: number) => void) | null = null;
  const stateListeners = new Set<() => void>();
  let state = { nextTry: 0, restarting: false };
  const deps: LinkDeps = {
    now: () => t,
    epoch: (x) => 1_800_000_000_000 + x,
    takes: () => opts.takes ?? true,
    life: startPageLife({ now: () => t, wall: () => 1_800_000_000_000 + t + slept, every: () => () => {}, doc, win }),
    emit: (s) => spans.push(s),
    setTimer: (fn, ms) => {
      timers.push({ at: t + ms, id: ++ids, fn });
      return ids;
    },
    clearTimer: (id) => {
      const i = timers.findIndex((x) => x.id === id);
      if (i >= 0) timers.splice(i, 1);
    },
    crumb: (name, status) => crumbs.push(`${name} ${status}`),
    onAppSocket: (fn) => {
      socket = fn;
      return () => (socket = null);
    },
    socketLive: () => opts.live ?? true,
    subscribe: (fn) => {
      stateListeners.add(fn);
      return () => stateListeners.delete(fn);
    },
    link: () => state,
    nav,
    win,
    doc,
  };
  const link = startLink(deps);
  const advance = (ms: number) => {
    const until = t + ms;
    for (;;) {
      timers.sort((a, b) => a.at - b.at || a.id - b.id);
      const next = timers[0];
      if (!next || next.at > until) break;
      t = next.at;
      timers.shift()!.fn();
    }
    t = until;
  };
  return {
    link,
    spans,
    crumbs,
    nav,
    connection,
    advance,
    fire: (target: EventTarget, type: string) => target.dispatchEvent(new Event(type)),
    win,
    doc,
    socket: (live: boolean, code?: number) => socket?.(live, code),
    sleep: (ms: number) => (slept += ms),
    setState: (next: Partial<typeof state>) => {
      state = { ...state, ...next };
      stateListeners.forEach((f) => f());
    },
  };
}

describe("connectionAttrs", () => {
  it("says what the browser says, in closed sets and whole numbers", () => {
    expect(connectionAttrs({ onLine: true, connection: { type: "cellular", effectiveType: "3g", rtt: 450, downlink: 1.45, saveData: true } })).toEqual({
      "net.state": "online", "net.type": "cellular", "net.effective_type": "3g", "net.rtt": 450, "net.downlink_kbps": 1450, "net.save_data": "on",
    });
    // Safari and Firefox: only online or not
    expect(connectionAttrs({ onLine: false })).toEqual({ "net.state": "offline" });
    expect(connectionAttrs({ onLine: true, connection: { type: "5g", effectiveType: "fast", rtt: -1, downlink: Infinity, saveData: "yes" } })).toEqual({ "net.state": "online" });
    expect(connectionAttrs(undefined)).toEqual({});
  });
});

describe("startLink", () => {
  it("sends an offline stretch when the browser is back online, with how long it was hidden", () => {
    const h = harness();
    h.fire(h.win, "offline");
    h.advance(3_000);
    h.doc.visibilityState = "hidden";
    h.fire(h.doc, "visibilitychange");
    h.advance(2_000);
    h.doc.visibilityState = "visible";
    h.fire(h.doc, "visibilitychange");
    h.advance(1_000);
    h.fire(h.win, "online");
    expect(h.spans).toHaveLength(1);
    const s = h.spans[0]!;
    expect(s).toMatchObject({ kind: "net", name: "net.offline", status: "ok", duration: 6_000, start: 1_800_000_000_000 + 10_000 });
    expect(s.attrs).toMatchObject({ "net.state": "online", "net.effective_type": "4g", hidden_ms: 2_000, down_ms: 6_000 });
    expect(h.crumbs).toEqual(["net.offline ok"]);
  });

  it("covers only the last minutes of a long stretch, and says its whole length", () => {
    const h = harness();
    h.fire(h.win, "offline");
    h.advance(NET_MAX_MS + 60_000);
    h.fire(h.win, "online");
    expect(h.spans[0]).toMatchObject({ duration: NET_MAX_MS, start: 1_800_000_000_000 + 10_000 + 60_000 });
    expect(h.spans[0]!.attrs!.down_ms).toBe(NET_MAX_MS + 60_000);
  });

  it("sends a dropped socket at its next hello, with its attempts and why it went", () => {
    const h = harness();
    h.socket(false);
    h.setState({ nextTry: 20_000 }); // the drop's own close schedules the first try
    h.advance(600);
    h.setState({ nextTry: 21_000 }); // that try failed
    h.setState({ nextTry: 21_000 }); // nothing new
    h.advance(1_400);
    h.socket(true);
    expect(h.spans).toHaveLength(1);
    expect(h.spans[0]).toMatchObject({ name: "ws.drop", status: "ok", duration: 2_000 });
    expect(h.spans[0]!.attrs).toMatchObject({ attempts: 2, cause: "other", hidden_ms: 0, offline_ms: 0, down_ms: 2_000, "net.state": "online" });
    // a hello on a live socket is no drop
    h.socket(true);
    expect(h.spans).toHaveLength(1);
  });

  it("names the cause: the server restarting before the browser being offline before the page being hidden", () => {
    const restart = harness();
    restart.socket(false);
    restart.setState({ nextTry: 20_000, restarting: true });
    restart.advance(500);
    restart.socket(true);
    expect(restart.spans[0]!.attrs!.cause).toBe("restart");

    const off = harness();
    off.nav.onLine = false;
    off.socket(false);
    off.advance(4_000);
    off.nav.onLine = true;
    off.fire(off.win, "online");
    off.advance(500);
    off.socket(true);
    const drop = off.spans.find((s) => s.name === "ws.drop")!;
    expect(drop.attrs).toMatchObject({ cause: "offline", offline_ms: 4_000, attempts: 1 });

    const hidden = harness();
    hidden.doc.visibilityState = "hidden";
    hidden.socket(false);
    hidden.advance(30_000);
    hidden.doc.visibilityState = "visible";
    hidden.fire(hidden.doc, "visibilitychange");
    hidden.socket(true);
    expect(hidden.spans[0]!.attrs).toMatchObject({ cause: "hidden", hidden_ms: 30_000 });
  });

  it("says how the socket closed, and how long of the drop the page was frozen and the computer asleep", () => {
    const h = harness();
    h.socket(false, 1006);
    h.advance(1_000);
    h.fire(h.doc, "freeze");
    h.advance(3_000);
    h.sleep(60_000); // the computer slept: the page's clock stood still
    h.fire(h.doc, "resume");
    h.advance(1_000);
    h.socket(true);
    expect(h.spans[0]!.attrs).toMatchObject({ close_code: 1006, frozen_ms: 3_000, slept_ms: 60_000, down_ms: 5_000 });
    // no code (the app closed it itself) or one outside the protocol's range: none said
    for (const code of [undefined, 99, 1006.5]) {
      const g = harness();
      g.socket(false, code);
      g.socket(true);
      expect(g.spans[0]!.attrs).not.toHaveProperty("close_code");
      expect(g.spans[0]!.attrs).toMatchObject({ frozen_ms: 0, slept_ms: 0 });
    }
  });

  it("sends a drop still open when the page goes away, cancelled", () => {
    const h = harness();
    h.socket(false, 4000);
    h.advance(2_500);
    h.fire(h.win, "pagehide");
    expect(h.spans).toHaveLength(1);
    expect(h.spans[0]).toMatchObject({ name: "ws.drop", status: "cancelled", duration: 2_500 });
    expect(h.spans[0]!.attrs).toMatchObject({ close_code: 4000, down_ms: 2_500 });
    // the next hello ends nothing more, and a page going away with no drop sends nothing
    h.socket(true);
    h.fire(h.win, "pagehide");
    expect(h.spans).toHaveLength(1);
  });

  it("starts no drop while the socket was not live", () => {
    const h = harness({ live: false });
    h.socket(false);
    h.socket(true);
    expect(h.spans).toHaveLength(0);
  });

  it("sends a connection change once it settles, only when its type, effective type or Save-Data changed", () => {
    const h = harness();
    h.connection.rtt = 150;
    h.fire(h.connection, "change");
    h.advance(CHANGE_MS);
    expect(h.spans).toHaveLength(0);
    h.connection.effectiveType = "3g";
    h.fire(h.connection, "change");
    h.advance(500);
    h.connection.effectiveType = "2g";
    h.fire(h.connection, "change");
    h.advance(CHANGE_MS);
    expect(h.spans).toHaveLength(1);
    expect(h.spans[0]).toMatchObject({ name: "net.change", duration: 0 });
    expect(h.spans[0]!.attrs).toMatchObject({ "net.effective_type": "2g", "net.rtt": 150 });
  });

  it("sends a request that was sent again, with its tries and how the last one ended", () => {
    const h = harness();
    let r = h.link.request("GET", "/sessions/m/s/items", "/sessions/:id/:id/items", "", 10_000);
    expect(r.retry).toBe(false);
    r.end(0, 10_400);
    h.advance(300);
    r = h.link.request("GET", "/sessions/m/s/items", "/sessions/:id/:id/items", "", 10_700);
    expect(r.retry).toBe(true);
    r.end(503, 11_000);
    h.advance(1_000);
    r = h.link.request("GET", "/sessions/m/s/items", "/sessions/:id/:id/items", "", 12_000);
    expect(r.retry).toBe(true);
    r.end(200, 12_300);
    expect(h.spans).toHaveLength(1);
    expect(h.spans[0]).toMatchObject({ name: "http.retry", status: "ok" });
    expect(h.spans[0]!.attrs).toMatchObject({ route: "/sessions/:id/:id/items", method: "GET", attempts: 3, status_code: 200 });
  });

  it("gives a retried write up as failed when no try comes within the gap, and sends nothing for one try", () => {
    const h = harness();
    let r = h.link.request("POST", "/sessions/m/s/messages", "/sessions/:id/:id/messages", "op-1", 10_000);
    r.end(0, 10_100);
    h.advance(2_000);
    r = h.link.request("POST", "/sessions/m/s/messages", "/sessions/:id/:id/messages", "op-1", 12_100);
    expect(r.retry).toBe(true);
    r.end(502, 12_200);
    h.advance(WRITE_RETRY_MS + 1);
    expect(h.spans).toHaveLength(1);
    expect(h.spans[0]).toMatchObject({ name: "http.retry", status: "failed" });
    expect(h.spans[0]!.attrs).toMatchObject({ method: "POST", attempts: 2, status_code: 502 });

    // one try that failed and was not sent again: the SDK's own request span has it, nothing here
    const one = h.link.request("GET", "/agents", "/agents", "", 29_900);
    one.end(0, 30_000);
    h.advance(GET_RETRY_MS + 1);
    // a write without an op id is never sent again by the app: not followed
    const plain = h.link.request("POST", "/x", "/x", "", 40_000);
    expect(plain.retry).toBe(false);
    plain.end(0, 40_100);
    expect(h.spans).toHaveLength(1);
  });

  it("sends every span, unsampled, until the server says it takes none; nothing once stopped", () => {
    const none = harness({ takes: false });
    none.fire(none.win, "offline");
    none.fire(none.win, "online");
    expect(none.spans).toHaveLength(0);
    expect(none.crumbs).toEqual(["net.offline ok"]);
    const h = harness();
    h.link.stop();
    h.fire(h.win, "offline");
    h.fire(h.win, "online");
    h.socket(false);
    h.socket(true);
    expect(h.spans).toHaveLength(0);
  });
});
