// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { pathPattern } from "../error-reports";
import { parse, type Route } from "../router";
import type { LongFrameEntry } from "./frames";
import { FLUSH_MS } from "./sender";
import type { SendReply, WebSpan } from "./sender";
import { BISECT_RUNS } from "./sheet-bisect";
import { CLOCK_DRIFT_MS, NAME_WINDOW_MS, PROBE_MS, startRum, SWITCH_MAX_MS, TYPING_PAUSE_MS, type RumDeps } from "./rum";

type HubMsg = Record<string, unknown>;

function harness(opts: { ratio?: number; reply?: SendReply; build?: string; sdk?: boolean; sdkSpan?: RumDeps["sdkSpan"]; idle?: boolean; link?: RumDeps["link"]; status?: (url: string) => number } = {}) {
  let t = 1_000;
  let slept = 0; // how far the wall clock got ahead of the page's
  let ids = 0;
  const timers: { at: number; id: number; fn: () => void }[] = [];
  let frames: ((at: number) => void)[] = [];
  const setTimer = (fn: () => void, ms: number) => {
    const id = ++ids;
    timers.push({ at: t + Math.max(0, ms), id, fn });
    return id;
  };
  const clearTimer = (id: unknown) => {
    const i = timers.findIndex((x) => x.id === id);
    if (i >= 0) timers.splice(i, 1);
  };
  const flushPromises = async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve();
  };
  // Timers fire at their time, frames on 16 ms boundaries.
  async function advance(ms: number) {
    const until = t + ms;
    await flushPromises();
    for (;;) {
      const timer = timers.reduce((m, x) => Math.min(m, x.at), Infinity);
      const frame = frames.length ? Math.floor(t / 16) * 16 + 16 : Infinity;
      const next = Math.min(timer, frame);
      if (next > until) break;
      t = Math.max(t, next);
      if (frame <= timer) {
        const due = frames;
        frames = [];
        due.forEach((f) => f(t));
      } else {
        timers.sort((a, b) => a.at - b.at || a.id - b.id);
        timers.shift()!.fn();
      }
      await flushPromises();
    }
    t = until;
  }

  let path = "/s/mac-1/sess-1";
  let search = "view=chat";
  const routeListeners = new Set<() => void>();
  const hubListeners = new Map<string, Set<(m: HubMsg) => void>>();
  const sent: WebSpan[][] = [];
  const keepalives: boolean[] = [];
  const crumbs: string[] = [];
  let context: (() => Record<string, string> | null) | null = null;
  let longFrames: ((entries: LongFrameEntry[]) => void) | null = null;
  const requests: { url: string; headers: Headers }[] = [];
  const original = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    requests.push({ url: String(input), headers: new Headers(init?.headers) });
    return new Response("{}", { status: opts.status?.(String(input)) ?? (init?.method === "POST" ? 202 : 200) });
  });
  const scope = { fetch: original as unknown as typeof fetch };

  const stop = startRum({
    send: async (spans, keepalive) => {
      sent.push(spans);
      keepalives.push(keepalive);
      return opts.reply ?? { enabled: true, trace_ratio: opts.ratio ?? 1 };
    },
    enabled: () => true,
    route: () => ({ route: parse(path, search) as Route, search }),
    subscribeRoute: (fn) => {
      routeListeners.add(fn);
      return () => routeListeners.delete(fn);
    },
    onHubEvent: (type, fn) => {
      if (!hubListeners.has(type)) hubListeners.set(type, new Set());
      hubListeners.get(type)!.add(fn);
      return () => hubListeners.get(type)!.delete(fn);
    },
    modules: () => [],
    pathPattern,
    build: opts.build,
    sdk: () => opts.sdk ?? false,
    sdkSpan: opts.sdkSpan,
    link: opts.link,
    crumb: (op, status) => crumbs.push(`${op} ${status}`),
    errorContext: (fn) => (context = fn),
    doc: document,
    scope,
    origin: location.origin,
    href: () => location.href,
    now: () => t,
    timeOrigin: 1_700_000_000_000,
    wall: () => 1_700_000_000_000 + t + slept,
    random: () => 0.5,
    frame: (fn) => frames.push(fn),
    setTimer,
    clearTimer,
    idle: opts.idle ? (fn) => setTimer(fn, 0) : null,
    observe: (type, fn) => {
      if (type !== "long-animation-frame") return null;
      longFrames = fn;
      return () => (longFrames = null);
    },
  });

  const fire = (target: Element, type: string, init: KeyboardEventInit = {}) => {
    const e = type === "keydown" ? new KeyboardEvent(type, { bubbles: true, ...init }) : new Event(type, { bubbles: true });
    target.dispatchEvent(e);
  };
  return {
    advance,
    stop,
    scope,
    original,
    requests,
    crumbs,
    keepalives,
    context: () => context?.() ?? null,
    longFrame: (e: LongFrameEntry) => longFrames?.([e]),
    now: () => t,
    sleep: (ms: number) => (slept += ms),
    spans: () => sent.flat(),
    sentBatches: sent,
    press: async (target: Element) => {
      fire(target, "pointerdown");
      await advance(30);
      fire(target, "click");
    },
    fire,
    go: (p: string, s = "") => {
      path = p;
      search = s;
      routeListeners.forEach((l) => l());
    },
    hub: (type: string, msg: HubMsg) => hubListeners.get(type)?.forEach((l) => l({ type, ...msg })),
    fetch: (url: string, init?: RequestInit) => scope.fetch(url, init),
  };
}

const page = (markup: string) => {
  document.body.innerHTML = markup;
  return (id: string) => document.getElementById(id)!;
};

afterEach(() => {
  document.body.innerHTML = "";
});

describe("the page's operations", () => {
  it("follow a send from the click to the echo, and its reply to the first token, in one trace", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send to Alice</button></main>`);
    const h = harness();
    await h.advance(0); // the ratio
    await h.press(el("send"));
    await h.fetch("/api/v1/sessions/mac-1/sess-1/messages", { method: "POST", headers: { "X-Persona-Op-Id": "op-7" } });
    await h.advance(40);
    h.hub("message_send_state", { machine_id: "mac-1", session_id: "sess-1", client_msg_id: "c-1", state: "processing" });
    await h.advance(20);
    h.hub("items", { machine_id: "mac-1", session_id: "sess-1", items: [{ role: "user", text: "Send to Alice" }] });
    await h.advance(200);
    h.hub("delta", { machine_id: "mac-1", session_id: "sess-1", text: "Hello Alice" });
    await h.advance(FLUSH_MS);

    const spans = h.spans();
    const send = spans.find((s) => s.name === "chat.send")!;
    const http = spans.find((s) => s.kind === "http")!;
    const reply = spans.find((s) => s.name === "chat.reply")!;
    expect(send).toMatchObject({ kind: "op", status: "ok", attrs: { page: "session.chat", input: "pointer", requests: 1 } });
    for (const mark of ["t.first_paint", "t.response", "t.processing", "t.echo", "t.rendered"]) expect(send.attrs![mark], mark).toEqual(expect.any(Number));
    expect(send.attrs!["t.rendered"]).toBeGreaterThanOrEqual(send.attrs!["t.echo"] as number);
    expect(http).toMatchObject({ trace_id: send.trace_id, parent_id: send.span_id, name: "POST /sessions/:id/:id/messages", status: "ok", attrs: { route: "/sessions/:id/:id/messages", method: "POST", status_code: 202 } });
    expect(reply).toMatchObject({ trace_id: send.trace_id, parent_id: send.span_id, status: "ok", attrs: { input: "hub" } });
    expect(reply.attrs!["t.first_token"]).toEqual(expect.any(Number));

    const sentHeaders = h.requests[0]!.headers;
    expect(sentHeaders.get("traceparent")).toBe(`00-${send.trace_id}-${http.span_id}-01`);
    expect(sentHeaders.get("X-Client-Request-Id")).toBe(http.span_id);
    expect(sentHeaders.get("X-Persona-Op-Id")).toBe("op-7");
    expect(h.crumbs).toEqual(["chat.send ok", "chat.reply ok"]);
    expect(JSON.stringify(spans)).not.toMatch(/mac-1|sess-1|Alice|c-1|op-7/);
  });

  it("leave page views, request spans and trace context to the Sentry SDK while it runs, and still time the operation", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send</button></main>`);
    const h = harness({ sdk: true });
    await h.advance(0);
    await h.press(el("send"));
    await h.fetch("/api/v1/sessions/mac-1/sess-1/messages", { method: "POST" });
    await h.advance(40);
    h.hub("message_send_state", { machine_id: "mac-1", session_id: "sess-1", client_msg_id: "c-1", state: "processing" });
    await h.advance(200);
    h.go("/settings", "tab=labs");
    await h.advance(FLUSH_MS);

    const spans = h.spans();
    expect(spans.find((s) => s.name === "chat.send")).toMatchObject({ kind: "op", status: "ok" });
    expect(spans.filter((s) => s.kind === "http" || s.kind === "page")).toEqual([]);
    expect(h.requests[0]!.headers.get("traceparent")).toBeNull();
    expect(h.requests[0]!.headers.get("X-Client-Request-Id")).toBeNull();
  });

  it("name a switch of chats by the route it caused and wait for the new chat's items", async () => {
    const el = page(`<aside data-sidebar-root><a href="/s/mac-1/sess-2" id="row">Project plans</a></aside>`);
    const h = harness();
    await h.advance(0);
    await h.press(el("row"));
    h.go("/s/mac-1/sess-2", "view=chat");
    await h.fetch("/api/v1/sessions/mac-1/sess-2/info");
    await h.advance(500);
    expect(h.spans().find((s) => s.name === "chat.switch")).toBeUndefined(); // still waiting for the items
    h.hub("items", { machine_id: "mac-1", session_id: "sess-2", items: [] });
    await h.advance(FLUSH_MS);
    const op = h.spans().find((s) => s.name === "chat.switch")!;
    expect(op).toMatchObject({ status: "ok", attrs: { page: "session.chat", from: "session.chat", requests: 1 } });
    expect(op.attrs!["t.data"]).toBeGreaterThan(0);
    expect(h.spans().filter((s) => s.kind === "page").map((s) => s.name)).toEqual(["session.chat"]);
    expect(JSON.stringify(h.spans())).not.toContain("Project");
  });

  it("end a switch the person goes on from before its chat's items came as cancelled, not at the timeout", async () => {
    const el = page(`<aside data-sidebar-root><a href="/s/mac-1/sess-2" id="first">One</a><a href="/s/mac-1/sess-3" id="second">Two</a></aside>`);
    const h = harness();
    await h.advance(0);
    await h.press(el("first"));
    h.go("/s/mac-1/sess-2", "view=chat");
    await h.advance(700);
    await h.press(el("second"));
    h.go("/s/mac-1/sess-3", "view=chat");
    h.hub("items", { machine_id: "mac-1", session_id: "sess-3", items: [] });
    await h.advance(FLUSH_MS);
    const switches = h.spans().filter((s) => s.name === "chat.switch");
    expect(switches.map((s) => s.status)).toEqual(["cancelled", "ok"]);
    expect(switches[0]!.duration).toBeLessThan(SWITCH_MAX_MS);
  });

  it("place its spans by the wall clock once the computer slept, so the manager still takes them", async () => {
    const el = page(`<aside data-sidebar-root><button aria-expanded="false" id="group">Group</button></aside><main><p id="text">Words</p></main>`);
    const h = harness();
    const expand = async () => {
      await h.press(el("group"));
      await h.advance(NAME_WINDOW_MS + 200);
      await h.press(el("text"));
      await h.advance(FLUSH_MS);
      return h.spans().filter((s) => s.kind === "op").at(-1)!;
    };
    await h.advance(0);
    const before = await expand();
    expect(before.start).toBeGreaterThan(1_700_000_000_000 + h.now() - 60_000);
    h.sleep(CLOCK_DRIFT_MS - 1); // the clocks drift a little: nothing moves
    h.sleep(20 * 60_000 - (CLOCK_DRIFT_MS - 1)); // twenty minutes asleep, the page's clock still
    const after = await expand();
    expect(after).not.toBe(before);
    expect(after.start).toBeGreaterThan(1_700_000_000_000 + 20 * 60_000 + h.now() - 60_000);
    expect(after.start).toBeLessThan(1_700_000_000_000 + 20 * 60_000 + h.now());
  });

  it("name an input nothing else names by its region and action", async () => {
    const el = page(`<aside data-sidebar-root><button aria-expanded="false" id="group">Secret group</button></aside><main><p id="text">Words</p></main>`);
    const h = harness();
    await h.advance(0);
    await h.press(el("group"));
    await h.advance(NAME_WINDOW_MS + 200);
    await h.press(el("text")); // not a control, and it causes nothing: not an operation
    await h.advance(FLUSH_MS);
    expect(h.spans().filter((s) => s.kind === "op").map((s) => s.name)).toEqual(["sidebar.expand"]);
    expect(h.crumbs).toEqual(["sidebar.expand ok"]);
    expect(JSON.stringify(h.spans())).not.toContain("Secret");
  });

  it("send no header and no span for an operation it did not sample, and still leave a breadcrumb", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send</button></main>`);
    const h = harness({ ratio: 0 });
    await h.advance(0);
    await h.press(el("send"));
    await h.fetch("/api/v1/sessions/mac-1/sess-1/messages", { method: "POST" });
    h.hub("items", { machine_id: "mac-1", session_id: "sess-1", items: [{ role: "user" }] });
    await h.advance(FLUSH_MS);
    expect(h.requests[0]!.headers.get("traceparent")).toBeNull();
    expect(h.spans()).toEqual([]);
    expect(h.crumbs).toEqual(["chat.send ok"]);
  });

  it("put a long frame under the operation it fell in, with its script", async () => {
    const el = page(`<main><button data-testid="chat-width-toggle" id="w">Width</button></main>`);
    const h = harness();
    await h.advance(0);
    await h.press(el("w"));
    h.longFrame({ startTime: h.now() - 5, duration: 90, blockingDuration: 40, scripts: [{ duration: 70, sourceURL: `${location.origin}/assets/ChatScene-CdV_ZKrE.js`, sourceFunctionName: "Xe", sourceCharPosition: 12, invokerType: "event-listener" }] });
    await h.advance(FLUSH_MS);
    const op = h.spans().find((s) => s.name === "chat.width")!;
    const frame = h.spans().find((s) => s.kind === "long_frame")!;
    expect(frame).toMatchObject({ trace_id: op.trace_id, parent_id: op.span_id, duration: 90, attrs: { op: "chat.width", page: "session.chat", chunk: "ChatScene", chunk_hash: "CdV_ZKrE", fn: "Xe", char_pos: 12 } });
  });

  it("leave its own reports and requests outside an operation alone", async () => {
    const el = page(`<main><button data-testid="chat-width-toggle" id="w">Width</button></main>`);
    const h = harness();
    await h.advance(0);
    await h.fetch("/api/v1/sessions"); // no operation
    await h.press(el("w"));
    await h.fetch("/api/v1/telemetry/web", { method: "POST" });
    expect(h.requests.map((r) => r.headers.get("traceparent"))).toEqual([null, null]);
  });

  it("tag an error report with the running operation", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send</button></main>`);
    const h = harness();
    await h.advance(0);
    await h.press(el("send"));
    const tags = h.context()!;
    expect(tags.op).toBe("chat.send");
    expect(tags.trace).toMatch(/^[0-9a-f]{16}$/);
  });

  it("end what runs as the page hides and send it with keepalive", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send</button></main>`);
    const h = harness();
    await h.advance(0);
    await h.press(el("send"));
    await h.fetch("/api/v1/sessions/mac-1/sess-1/messages", { method: "POST" });
    Object.defineProperty(document, "visibilityState", { value: "hidden", configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
    await h.advance(0);
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    expect(h.spans().find((s) => s.name === "chat.send")?.status).toBe("hidden");
    expect(h.keepalives.at(-1)).toBe(true);
  });

  it("stop, and put fetch back, when the manager says it is off", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send</button></main>`);
    const h = harness({ reply: { enabled: false } });
    await h.advance(0);
    expect(h.scope.fetch).toBe(h.original);
    await h.press(el("send"));
    await h.advance(FLUSH_MS);
    expect(h.crumbs).toEqual([]);
    expect(h.sentBatches).toEqual([[]]);
  });

  it("time typing in the composer as one operation a stretch, with no key in it", async () => {
    const el = page(`<main><div data-testid="composer"><textarea data-composer-input id="c"></textarea></div><input id="search"></main>`);
    const h = harness();
    await h.advance(0);
    for (const key of ["h", "i", "Shift", " ", "x"]) {
      h.fire(el("c"), "keydown", { key });
      await h.advance(60);
    }
    h.fire(el("search"), "keydown", { key: "q" }); // not the composer
    await h.advance(TYPING_PAUSE_MS + 50);
    h.fire(el("c"), "keydown", { key: "y" }); // after a pause: another stretch
    await h.advance(TYPING_PAUSE_MS + FLUSH_MS);
    const ops = h.spans().filter((s) => s.kind === "op");
    expect(ops.map((s) => s.name)).toEqual(["composer.input", "composer.input"]);
    const [first, second] = ops;
    expect(first).toMatchObject({ status: "ok", attrs: { input: "key", page: "session.chat", keys: 4, requests: 0 } });
    expect(first!.attrs!.key_p50).toEqual(expect.any(Number));
    expect(first!.attrs!.key_max).toBeGreaterThanOrEqual(first!.attrs!.key_p50 as number);
    expect(first!.duration).toBeLessThan(TYPING_PAUSE_MS); // it ends at the last key's frame, not after the pause
    expect(second!.attrs).toMatchObject({ keys: 1 });
    expect(h.crumbs).toEqual(["composer.input ok", "composer.input ok"]);
    expect(JSON.stringify(ops)).not.toMatch(/"(?:h|i|x|y|q|Shift| )"/);
  });

  it("put the connection on operations and page views, and count an operation's requests that were sent again", async () => {
    const el = page(`<main><button id="b">Open</button></main>`);
    let failures = 1;
    const h = harness({
      link: { nav: { onLine: true, connection: { effectiveType: "3g", rtt: 350, downlink: 0.7 } }, win: new EventTarget() },
      status: (url) => (url.includes("/todos") && failures-- > 0 ? 503 : 200),
    });
    await h.advance(0);
    await h.press(el("b"));
    await h.fetch("/api/v1/todos");
    await h.advance(300);
    await h.fetch("/api/v1/todos");
    await h.advance(FLUSH_MS);
    h.go("/inbox");
    await h.advance(FLUSH_MS);
    const op = h.spans().find((s) => s.kind === "op")!;
    expect(op.attrs).toMatchObject({ "net.state": "online", "net.effective_type": "3g", "net.rtt": 350, "net.downlink_kbps": 700, requests: 2, retries: 1 });
    const view = h.spans().find((s) => s.kind === "page")!;
    expect(view.attrs).toMatchObject({ "net.effective_type": "3g" });
    const retry = h.spans().find((s) => s.kind === "net")!;
    expect(retry).toMatchObject({ name: "http.retry", status: "ok" });
    expect(retry.attrs).toMatchObject({ route: "/todos", method: "GET", attempts: 2, status_code: 200 });
  });

  it("put the page's own build on every span", async () => {
    const el = page(`<main><button data-testid="composer-send" id="send">Send</button></main>`);
    const h = harness({ build: "AbC_d-12" });
    await h.advance(0);
    await h.press(el("send"));
    await h.fetch("/api/v1/sessions/mac-1/sess-1/messages", { method: "POST" });
    h.hub("items", { machine_id: "mac-1", session_id: "sess-1", items: [{ role: "user" }] });
    await h.advance(FLUSH_MS);
    h.go("/inbox");
    await h.advance(FLUSH_MS);
    const spans = h.spans();
    expect(new Set(spans.map((s) => s.kind))).toEqual(new Set(["op", "http", "page"]));
    for (const s of spans) expect(s.attrs?.build, s.name).toBe("AbC_d-12");
  });
});

describe("the layout probe", () => {
  it("sends one probe a minute at an idle moment of a sampled view, with the inbox seen and the time since the route", async () => {
    page(`<main><div><textarea data-composer-input></textarea></div></main>`);
    const h = harness({ idle: true });
    await h.advance(1_000);
    h.go("/inbox");
    await h.advance(5_000);
    h.go("/s/mac-1/sess-1", "view=chat");
    await h.advance(PROBE_MS - 6_000 + FLUSH_MS);
    const probes = h.spans().filter((s) => s.kind === "probe");
    expect(probes).toHaveLength(1);
    const p = probes[0]!;
    expect(p.name).toBe("layout");
    expect(p.parent_id).toMatch(/^[0-9a-f]{16}$/);
    expect(p.attrs).toMatchObject({ inbox: 1, since_route_s: 54, age_s: 61 });
    for (const key of ["layout_us", "style_us", "composer_us", "counts_us", "elements", "sheets", "rules", "has_rules", "fonts", "fonts_loading", "animations"]) {
      expect(typeof p.attrs?.[key], key).toBe("number");
    }
    await h.advance(PROBE_MS);
    expect(h.spans().filter((s) => s.kind === "probe")).toHaveLength(2);
  });

  it("sends none while an operation runs, and none without an idle callback", async () => {
    const el = page(`<main><textarea data-composer-input id="c"></textarea></main>`);
    const h = harness({ idle: true });
    await h.advance(PROBE_MS - 500);
    h.fire(el("c"), "keydown", { key: "a" });
    await h.advance(500 + FLUSH_MS);
    expect(h.spans().filter((s) => s.kind === "probe")).toHaveLength(0);
    const quiet = harness({ idle: false });
    await quiet.advance(2 * PROBE_MS + FLUSH_MS);
    expect(quiet.spans().filter((s) => s.kind === "probe")).toHaveLength(0);
  });

  it("bisects the style sheets through the SDK once they change, at most BISECT_RUNS times, and never without the SDK", async () => {
    page(`<main><p>words</p></main>`);
    const addSheet = () => document.head.append(Object.assign(document.createElement("style"), { textContent: ".x { color: red }" }));
    addSheet();
    const all: { name: string; attrs: Record<string, string | number> }[] = [];
    const runs = () => all.filter((r) => r.name === "layout.sheets");
    const h = harness({ idle: true, sdk: true, sdkSpan: (name, attrs) => all.push({ name, attrs }) });
    await h.advance(PROBE_MS + FLUSH_MS);
    expect(runs()).toHaveLength(1);
    expect(runs()[0]).toMatchObject({ name: "layout.sheets", attrs: { run: 1, measured: 1, left: 0, "sheet.0.src": "other", "sheet.0.kind": "style" } });
    expect(JSON.stringify(all)).not.toContain("words");
    await h.advance(PROBE_MS);
    expect(runs()).toHaveLength(1); // the same sheets: nothing to run again
    for (let i = 0; i < BISECT_RUNS + 2; i++) {
      addSheet();
      await h.advance(PROBE_MS);
    }
    expect(runs().map((r) => r.attrs.run)).toEqual(Array.from({ length: BISECT_RUNS }, (_, i) => i + 1));
    expect(runs().slice(1).every((r) => r.attrs.measured === 1)).toBe(true); // only the sheet new since the last run
    // no entry sheet on this page: no :has() rule run
    expect(all.filter((r) => r.name === "layout.has_rules")).toEqual([]);

    const off: unknown[] = [];
    const without = harness({ idle: true, sdk: false, sdkSpan: (...a) => off.push(a) });
    await without.advance(2 * PROBE_MS + FLUSH_MS);
    expect(off).toEqual([]);
    document.head.innerHTML = "";
  });

  it("sends what else is on the page through the SDK, again only when something else adds to it", async () => {
    page(`<main><p>words</p></main>`);
    const all: { name: string; attrs: Record<string, string | number> }[] = [];
    const pages = () => all.filter((r) => r.name === "layout.page").map((r) => r.attrs);
    const h = harness({ idle: true, sdk: true, sdkSpan: (name, attrs) => all.push({ name, attrs }) });
    await h.advance(PROBE_MS + FLUSH_MS);
    expect(pages()).toHaveLength(1);
    expect(pages()[0]).toMatchObject({ shadow_roots: 0, foreign_style_nodes: 0 });
    for (const key of ["outside_root", "outside_root_unmanaged", "shadow_roots", "foreign_sheets", "foreign_style_nodes", "foreign_link_nodes", "elements"]) {
      expect(typeof pages()[0][key], key).toBe("number");
    }
    await h.advance(PROBE_MS);
    expect(pages()).toHaveLength(1);
    const injected = document.createElement("div");
    injected.attachShadow({ mode: "open" });
    document.body.append(injected);
    await h.advance(PROBE_MS);
    expect(pages()).toHaveLength(2);
    expect(pages()[1]).toMatchObject({ shadow_roots: 1 });
    injected.remove();
  });
});
