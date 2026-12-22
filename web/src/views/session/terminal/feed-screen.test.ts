// @vitest-environment jsdom
// A terminal read by screen (#19343: an Orca terminal, or a node or herdr too old to stream): what is typed goes through
// `POST …/keys`, a request at a time; on a touch device the page has the hub fit the terminal to the panel while it
// drives it (`fit`, docs/integrations/terminal.md "32. Orca terminals at the phone's size"), and Watch, leaving and the
// page going give the computer's size back.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  open: true,
  conn: "online",
  features: ["terminal_stream", "terminal_control", "terminal_fit"] as string[],
  sent: [] as Record<string, unknown>[],
  machines: [{ id: "m1", name: "Mac Studio", online: true }],
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
}));

vi.mock("../../../lib/store", () => ({
  onAppSocket: () => () => {},
  getState: () => ({ features: hub.features, conn: hub.conn, machines: hub.machines }),
  getSession: () => undefined,
  isOpen: () => hub.open,
  appSocketReady: () => hub.open,
  send: (msg: Record<string, unknown>) => {
    if (hub.open) hub.sent.push(msg);
  },
  onHubEvent: (type: string, l: (msg: Record<string, unknown>) => void) => {
    const set = hub.listeners.get(type) ?? new Set();
    set.add(l);
    hub.listeners.set(type, set);
    return () => set.delete(l);
  },
}));

const term = vi.hoisted(() => ({ onData: null as ((d: string) => void) | null, size: [0, 0], stdinOff: true }));

vi.mock("./xterm", () => {
  const disposable = { dispose() {} };
  class Terminal {
    options: Record<string, unknown>;
    cols = 80;
    rows = 24;
    element: HTMLElement | undefined;
    modes = { applicationCursorKeysMode: false };
    constructor(options: Record<string, unknown>) {
      // what the page lets xterm take: typed keys only while they go somewhere
      this.options = new Proxy({ ...options }, {
        set(o, k, v) {
          o[k as string] = v;
          if (k === "disableStdin") term.stdinOff = Boolean(v);
          return true;
        },
      });
      term.stdinOff = Boolean(options.disableStdin);
    }
    loadAddon() {}
    open(host: HTMLElement) {
      this.element = host;
    }
    onData(cb: (d: string) => void) {
      term.onData = cb;
      return disposable;
    }
    onResize() {
      return disposable;
    }
    onWriteParsed() {
      return disposable;
    }
    onSelectionChange() {
      return disposable;
    }
    attachCustomKeyEventHandler() {}
    attachCustomWheelEventHandler() {}
    resize(cols: number, rows: number) {
      this.cols = cols;
      this.rows = rows;
      term.size = [cols, rows];
    }
    reset() {}
    write() {}
    focus() {}
    blur() {}
    hasSelection() {
      return false;
    }
    clearSelection() {}
    dispose() {}
  }
  class FitAddon {
    proposeDimensions() {
      return { cols: 46, rows: 30 };
    }
  }
  class SearchAddon {
    onDidChangeResults() {
      return disposable;
    }
  }
  return { Terminal, FitAddon, SearchAddon, ClipboardAddon: class {}, WebLinksAddon: class {}, matchHerdrWidths: () => {} };
});

vi.mock("./cjk", () => ({ cjkFontStack: () => Promise.resolve(null), terminalFontReady: () => Promise.resolve() }));

const keys = vi.hoisted(() => ({ refuse: null as Error | null, hold: null as Promise<void> | null }));
vi.mock("../../../lib/api", async (load) => ({
  ...(await load<typeof import("../../../lib/api")>()),
  api: vi.fn(async (path: string) => {
    if (String(path).endsWith("/keys")) {
      if (keys.hold) await keys.hold;
      if (keys.refuse) throw keys.refuse;
      return { ok: true };
    }
    return { text: "$ ", refresh_ms: 250 };
  }),
}));

const toasts = vi.hoisted(() => [] as string[]);
/** The panel's ResizeObserver: it reports at once unless a test holds it back (`report` then reports). */
const sizes = vi.hoisted(() => ({ hold: false, report: [] as (() => void)[] }));
vi.mock("../../../ui/atoms", async (load) => ({
  ...(await load<typeof import("../../../ui/atoms")>()),
  toast: (text: string) => toasts.push(text),
}));

import { TerminalFeed } from "./feed";
import { api, ApiError } from "../../../lib/api";
import { t } from "../../../i18n";

const TICK_MS = 250;
const SID = "s1";

function emit(type: string, msg: Record<string, unknown>) {
  hub.listeners.get(type)?.forEach((l) => l({ machine_id: "m1", session_id: SID, ...msg }));
}

/** The pointer: a finger (a phone) or a mouse. */
function pointer(coarse: boolean) {
  window.matchMedia = ((q: string) => ({ matches: coarse && q === "(pointer: coarse)", media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
}

const subscribes = () => hub.sent.filter((m) => m.type === "terminal_subscribe");
const keyCalls = () => vi.mocked(api).mock.calls.filter(([p]) => String(p).endsWith("/keys")).map(([, init]) => (init as { json: unknown }).json);
const screenReads = () => vi.mocked(api).mock.calls.filter(([p]) => String(p).includes("/screen?")).map(([p]) => String(p));
/** A stream that cannot be: the hub's word for a terminal nothing streams (an Orca one). */
const unsupported = () => emit("terminal", { error: "unsupported: no terminal stream", unsupported: true });

async function opened(sid = SID) {
  const feed = new TerminalFeed("m1", sid);
  await feed.mount(document.createElement("div"), document.createElement("div"));
  return feed;
}

describe("a terminal read by screen (#19343)", () => {
  let feed: TerminalFeed;

  beforeEach(() => {
    vi.useFakeTimers();
    hub.open = true;
    hub.conn = "online";
    hub.features = ["terminal_stream", "terminal_control", "terminal_fit"];
    hub.sent = [];
    hub.listeners.clear();
    term.onData = null;
    keys.refuse = null;
    keys.hold = null;
    toasts.length = 0;
    vi.mocked(api).mockClear();
    localStorage.clear();
    sizes.hold = false;
    sizes.report = [];
    globalThis.ResizeObserver = class {
      cb: () => void;
      constructor(cb: () => void) {
        this.cb = cb;
      }
      observe() {
        if (sizes.hold) sizes.report.push(() => this.cb());
        else this.cb();
      }
      unobserve() {}
      disconnect() {}
    } as unknown as typeof ResizeObserver;
  });

  afterEach(() => {
    feed?.dispose();
    vi.useRealTimers();
  });

  describe("in a desktop browser", () => {
    beforeEach(() => pointer(false));

    it.each(["screen", "screen/before", "keys"])("stops polling and input after an unsupported %s", async (endpoint) => {
      feed = await opened();
      unsupported(); // Stream refusal alone still permits screen reads.
      if (endpoint !== "screen") await vi.advanceTimersByTimeAsync(TICK_MS);
      vi.mocked(api).mockRejectedValueOnce(new ApiError(409, "Messages only", { code: "unsupported" }));
      if (endpoint === "screen/before") await feed.loadOlder();
      if (endpoint === "keys") feed.pressKey("enter");
      await vi.advanceTimersByTimeAsync(TICK_MS);
      expect(vi.mocked(api).mock.calls.some(([path]) => path.split("?")[0].endsWith("/" + endpoint))).toBe(true);
      expect(feed.snapshot()).toMatchObject({ unavailable: true, typing: false, screenKeys: false });
      const reads = screenReads().length;
      await vi.advanceTimersByTimeAsync(60_000);
      expect(screenReads()).toHaveLength(reads);
      expect(subscribes()).toHaveLength(1);
    });

    it("retries a transient screen failure and recovers", async () => {
      feed = await opened();
      unsupported();
      vi.mocked(api).mockRejectedValueOnce(new ApiError(502, "Disconnected", { code: "internal" }));
      await vi.advanceTimersByTimeAsync(TICK_MS);
      expect(feed.snapshot().failure).toBeTruthy();
      await vi.advanceTimersByTimeAsync(10_000);
      expect(screenReads().length).toBeGreaterThan(1);
      expect(feed.snapshot()).toMatchObject({ failure: null, typing: true });
    });

    it("keeps the computer's size and types through /keys", async () => {
      feed = await opened();
      const asked = subscribes()[0];
      expect(asked.control).toEqual({ cols: 46, rows: 30 });
      expect(asked.fit).toBeUndefined(); // the fit is a touch device's
      unsupported();
      const v = feed.snapshot();
      expect([v.mode, v.control, v.screenKeys, v.typing, v.fit]).toEqual(["poll", "off", true, true, null]);
      expect(feed.driving).toBe(true);
      expect(term.stdinOff).toBe(false);

      term.onData!("ls -la");
      term.onData!("\r");
      await vi.advanceTimersByTimeAsync(0);
      expect(keyCalls()).toEqual([{ text: "ls -la", keys: [] }, { text: "", keys: ["enter"] }]);
      expect(hub.sent.filter((m) => m.type === "terminal_input")).toEqual([]); // no stream to type into
      feed.pressKey("up");
      feed.typeText("git status", true);
      await vi.advanceTimersByTimeAsync(0);
      expect(keyCalls().slice(2)).toEqual([{ text: "", keys: ["up"] }, { text: "git status", keys: ["enter"] }]);
    });

    it("sends one request at a time, what is typed meanwhile in the next, and reads the screen right after", async () => {
      feed = await opened();
      unsupported();
      let release!: () => void;
      keys.hold = new Promise((r) => (release = r));
      term.onData!("e");
      await vi.advanceTimersByTimeAsync(0);
      for (const d of ["c", "h", "o", "x", "\x7f", "\r"]) term.onData!(d);
      expect(keyCalls()).toHaveLength(1);
      const reads = screenReads().length;
      keys.hold = null;
      release();
      await vi.advanceTimersByTimeAsync(0);
      // the backspace took back the x before it went: text first, then the keys
      expect(keyCalls()).toEqual([{ text: "e", keys: [] }, { text: "cho", keys: ["enter"] }]);
      expect(screenReads().length).toBeGreaterThan(reads); // the echo shows at once
    });

    it("drops what waits behind a refused request and says so", async () => {
      feed = await opened();
      unsupported();
      let release!: () => void;
      keys.hold = new Promise((r) => (release = r));
      keys.refuse = new Error("This terminal takes only whole messages");
      term.onData!("rm");
      await vi.advanceTimersByTimeAsync(0);
      term.onData!("\r"); // must not land after the lost text
      keys.hold = null;
      release();
      await vi.advanceTimersByTimeAsync(0);
      expect(keyCalls()).toEqual([{ text: "rm", keys: [] }]);
      expect(toasts).toEqual([t("session-terminal-feed.keys_not_sent", { error: "This terminal takes only whole messages" })]);
    });

    it("types nothing while watching", async () => {
      localStorage.setItem("persona.terminal.watch", "1");
      feed = await opened();
      unsupported();
      expect(feed.snapshot().typing).toBe(false);
      expect(term.stdinOff).toBe(true);
      feed.pressKey("enter");
      feed.typeText("ls", true);
      await vi.advanceTimersByTimeAsync(0);
      expect(keyCalls()).toEqual([]);
      hub.sent = [];
      feed.setWants(true); // Control (type): typed into as it is, nothing asked of the hub
      expect(feed.snapshot().typing).toBe(true);
      expect(subscribes()).toEqual([]);
    });

    it("a pane address takes no keys (it has no session)", async () => {
      feed = await opened("pane:w1:p3");
      emit("terminal", { session_id: "pane:w1:p3", error: "unsupported: no terminal stream", unsupported: true });
      expect(feed.snapshot().mode).toBe("poll");
      expect(feed.snapshot().screenKeys).toBe(false);
      expect(feed.driving).toBe(false);
    });
  });

  describe("on a touch device", () => {
    beforeEach(() => pointer(true));

    it("asks for the fit, reads the screen at the size given and types through /keys", async () => {
      feed = await opened();
      expect(subscribes()[0]).toMatchObject({ control: { cols: 46, rows: 30 }, fit: true });
      expect(feed.snapshot().control).toBe("starting");
      expect(feed.snapshot().typing).toBe(false); // not before the hub's answer

      emit("terminal_control", { state: "fitted", cols: 46, rows: 28 });
      const v = feed.snapshot();
      expect([v.mode, v.control, v.typing, v.fit]).toEqual(["poll", "fitted", true, { cols: 46, rows: 28 }]);
      expect(v.pinned).toBe(true); // the panel scrolls over the fitted size
      await vi.advanceTimersByTimeAsync(TICK_MS);
      expect(screenReads().at(-1)).toContain("lines=28");
      expect(term.size).toEqual([46, 28]);

      term.onData!("y");
      await vi.advanceTimersByTimeAsync(0);
      expect(keyCalls()).toEqual([{ text: "y", keys: [] }]);

      hub.sent = [];
      await vi.advanceTimersByTimeAsync(60_000);
      expect(subscribes()).toEqual([]); // fitted once: nothing asks again
      expect(feed.snapshot().control).toBe("fitted");
    });

    it("a herdr terminal on the same page streams as before", async () => {
      feed = await opened();
      emit("terminal_control", { state: "active", cols: 46, rows: 30 });
      expect(feed.snapshot().mode).toBe("stream");
      term.onData!("ls\r");
      await vi.advanceTimersByTimeAsync(0);
      expect(keyCalls()).toEqual([]);
      expect(hub.sent.filter((m) => m.type === "terminal_input")).toEqual([{ type: "terminal_input", machine_id: "m1", session_id: SID, text: "ls\r" }]);
    });

    it("Watch gives the computer's size back, Control fits it again", async () => {
      feed = await opened();
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      hub.sent = [];
      feed.setWants(false);
      expect(hub.sent).toEqual([{ type: "terminal_subscribe", machine_id: "m1", session_id: SID, pace: "mobile" }]); // no control: the hub gives the size back
      expect(feed.snapshot().typing).toBe(false);
      unsupported(); // the hub's word that follows
      expect(feed.snapshot().control).toBe("off");

      hub.sent = [];
      feed.setWants(true);
      expect(subscribes()).toEqual([{ type: "terminal_subscribe", machine_id: "m1", session_id: SID, pace: "mobile", control: { cols: 46, rows: 30 }, fit: true }]);
      expect(feed.snapshot().control).toBe("starting");
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      expect(feed.snapshot().typing).toBe(true);
    });

    it("leaving the panel and the page going let the terminal go", async () => {
      feed = await opened();
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      hub.sent = [];
      window.dispatchEvent(new PageTransitionEvent("pagehide", { persisted: true }));
      expect(hub.sent).toEqual([{ type: "terminal_unsubscribe", machine_id: "m1", session_id: SID }]);
      hub.sent = [];
      window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true })); // back from the back-forward cache
      expect(subscribes()).toEqual([{ type: "terminal_subscribe", machine_id: "m1", session_id: SID, pace: "mobile", control: { cols: 46, rows: 30 }, fit: true }]);
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      hub.sent = [];
      feed.dispose();
      expect(hub.sent).toEqual([{ type: "terminal_unsubscribe", machine_id: "m1", session_id: SID }]);
    });

    it("asks for the fit again on a new connection", async () => {
      feed = await opened();
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      hub.sent = [];
      emit("hello", {});
      expect(subscribes()).toEqual([{ type: "terminal_subscribe", machine_id: "m1", session_id: SID, pace: "mobile", control: { cols: 46, rows: 30 }, fit: true }]);
      expect(feed.snapshot().control).toBe("starting");
    });

    it("taken back at the computer: says so, types nothing and does not fit it again on its own", async () => {
      feed = await opened();
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      emit("terminal_control", { state: "taken", error: "Someone at the computer took this terminal back" });
      unsupported();
      const v = feed.snapshot();
      expect([v.control, v.why, v.note, v.typing, v.fit]).toEqual(["declined", "taken", "Someone at the computer took this terminal back", false, null]);
      hub.sent = [];
      await vi.advanceTimersByTimeAsync(30_000);
      expect(subscribes()).toEqual([]);

      feed.takeOver(); // the banner's Take control
      expect(subscribes()).toEqual([{ type: "terminal_subscribe", machine_id: "m1", session_id: SID, pace: "mobile", control: { cols: 46, rows: 30 }, fit: true, takeover: true }]);
    });

    it("in the page's words when the hub gives none", async () => {
      feed = await opened();
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      emit("terminal_control", { state: "taken" });
      expect(feed.snapshot().note).toBe(t("session-terminal-feed.taken_back"));
    });

    it("Orca's phone app has it: the question stays while the screen is read, and Take control fits it", async () => {
      feed = await opened();
      emit("terminal_control", { state: "busy", error: "Another program on the computer is using this terminal" });
      unsupported();
      expect(feed.snapshot().control).toBe("busy");
      expect(feed.snapshot().mode).toBe("poll");
      hub.sent = [];
      feed.takeOver();
      expect(subscribes()).toEqual([{ type: "terminal_subscribe", machine_id: "m1", session_id: SID, pace: "mobile", control: { cols: 46, rows: 30 }, fit: true, takeover: true }]);
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      expect(feed.snapshot().control).toBe("fitted");
    });

    it("a fit nobody answers is given up at the hub and asked again later", async () => {
      feed = await opened();
      emit("terminal_control", { state: "fitted", cols: 46, rows: 30 });
      emit("terminal_control", { state: "lost", error: "The terminal went back to the computer’s size" });
      unsupported();
      hub.sent = [];
      feed.takeOver();
      expect(subscribes()).toHaveLength(1);
      hub.sent = [];
      await vi.advanceTimersByTimeAsync(10_250);
      expect(hub.sent.map((m) => m.type)).toEqual(["terminal_unsubscribe"]);
      expect(feed.snapshot().control).toBe("starting");
      await vi.advanceTimersByTimeAsync(1_250);
      expect(subscribes()).toHaveLength(1);
      expect(subscribes()[0].fit).toBe(true);
    });

    it("asks for the fit only once the panel is laid out (one fit per drive: the key bar must be in place)", async () => {
      sizes.hold = true;
      feed = await opened();
      expect(subscribes()).toEqual([]);
      await vi.advanceTimersByTimeAsync(TICK_MS * 2);
      expect(subscribes()).toEqual([]);
      sizes.report.forEach((r) => r()); // laid out, at the size measured
      await vi.advanceTimersByTimeAsync(TICK_MS);
      expect(subscribes()[0]).toMatchObject({ control: { cols: 46, rows: 30 }, fit: true });
    });

    it("never on a hub that cannot fit, nor for a pane address", async () => {
      hub.features = ["terminal_stream", "terminal_control"];
      feed = await opened();
      expect(subscribes()[0].fit).toBeUndefined();
      feed.dispose();
      hub.features = ["terminal_stream", "terminal_control", "terminal_fit"];
      hub.sent = [];
      feed = await opened("pane:w1:p3");
      expect(subscribes()[0].fit).toBeUndefined();
    });

    it("suspends hidden screen redraws while hidden and flushes once when shown again", async () => {
      hub.features = [];
      localStorage.setItem("persona.terminal.watch", "1");
      feed = await opened();
      feed.setWrap(true);
      await vi.advanceTimersByTimeAsync(100);
      expect(feed.snapshot().screen?.rows.length).toBeGreaterThan(0);

      const snapshots: number[] = [];
      const stop = feed.subscribe(() => snapshots.push(feed.snapshot().screen?.rows.length ?? 0));
      feed.setShown(false);
      snapshots.length = 0;

      // Hidden screen updates must not schedule rAF screen reads or keep polling.
      const callsBefore = vi.mocked(api).mock.calls.length;
      feed.setWrap(true);
      await vi.advanceTimersByTimeAsync(2_000);
      expect(snapshots).toHaveLength(0);
      expect(vi.mocked(api).mock.calls.length).toBe(callsBefore);

      // Showing the panel again resumes polling and flushes the deferred screen redraw.
      feed.setShown(true);
      await vi.advanceTimersByTimeAsync(100);
      expect(snapshots.length).toBeGreaterThanOrEqual(1);
      expect(vi.mocked(api).mock.calls.length).toBeGreaterThan(callsBefore);
      stop();
    });
  });
});
