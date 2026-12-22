// @vitest-environment jsdom
// Single pane snapshots the Labs choice when opened and keeps its input and settings through renderer changes.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  open: true,
  conn: "online",
  sent: [] as Record<string, unknown>[],
  machines: [] as { id: string; name: string; online: boolean }[],
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
}));

vi.mock("../../../lib/store", () => ({
  onAppSocket: () => () => {},
  getState: () => ({ features: ["terminal_stream", "terminal_control"], conn: hub.conn, machines: hub.machines }),
  isOpen: () => hub.open,
  appSocketReady: () => hub.open,
  send: (msg: Record<string, unknown>) => {
    if (hub.open) hub.sent.push(msg); // the real store drops what it cannot send
  },
  onHubEvent: (type: string, l: (msg: Record<string, unknown>) => void) => {
    const set = hub.listeners.get(type) ?? new Set();
    set.add(l);
    hub.listeners.set(type, set);
    return () => set.delete(l);
  },
}));

const typed = vi.hoisted(() => ({ onData: null as ((d: string) => void) | null }));

vi.mock("./xterm", () => {
  const disposable = { dispose() {} };
  class Terminal {
    options: Record<string, unknown>;
    cols = 80;
    rows = 24;
    element: HTMLElement | undefined;
    modes = { applicationCursorKeysMode: false };
    constructor(options: Record<string, unknown>) {
      this.options = { ...options };
    }
    loadAddon(addon: { activate?: (t: unknown) => void }) {
      addon.activate?.(this);
    }
    open(host: HTMLElement) {
      this.element = host;
    }
    onData(cb: (d: string) => void) {
      typed.onData = cb;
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
      return { cols: 100, rows: 30 };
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

const renderers = vi.hoisted(() => [] as {
  update: (state: TerminalRendererState) => void;
  dispose: () => void;
}[]);

vi.mock("./webgl-manager", () => ({
  TerminalWebgl: class {
    dispose = vi.fn();
    constructor(_term: unknown, _host: HTMLElement, readonly update: (state: TerminalRendererState) => void) {
      renderers.push(this);
      update({ renderer: "webgl", rendererFellBack: false });
    }
  },
}));

import { TerminalFeed } from "./feed";
import type { TerminalRendererState } from "./webgl-manager";

const KEY = "persona.terminal.webgl";

function emit(type: string, msg: Record<string, unknown>) {
  hub.listeners.get(type)?.forEach((l) => l(msg));
}

const inputs = () => hub.sent.filter((m) => m.type === "terminal_input" && "text" in m);
describe("the terminal renderer (WebGL for every terminal since #36568)", () => {
  const feeds: TerminalFeed[] = [];
  async function open(sid = "s1") {
    const feed = new TerminalFeed("m1", sid);
    feeds.push(feed);
    await feed.mount(document.createElement("div"), document.createElement("div"));
    return feed;
  }

  beforeEach(() => {
    hub.open = true;
    hub.conn = "online";
    hub.sent = [];
    hub.machines = [];
    hub.listeners.clear();
    typed.onData = null;
    renderers.length = 0;
    localStorage.clear();
    globalThis.ResizeObserver ??= class {
      observe() {}
      unobserve() {}
      disconnect() {}
    } as unknown as typeof ResizeObserver;
  });

  afterEach(() => {
    feeds.splice(0).forEach((f) => f.dispose());
    localStorage.clear();
  });

  it("draws with WebGL without writing anything", async () => {
    const feed = await open();
    expect(feed.snapshot()).toMatchObject({ renderer: "webgl", rendererFellBack: false });
    expect(renderers).toHaveLength(1);
    expect(localStorage.getItem(KEY)).toBeNull();
  });

  it("starts WebGL even where a Standard choice was saved before it graduated", async () => {
    localStorage.setItem(KEY, "0");
    const feed = await open();
    expect(feed.snapshot()).toMatchObject({ renderer: "webgl", rendererFellBack: false });
    expect(renderers).toHaveLength(1);
    expect(localStorage.getItem(KEY)).toBe("0");
  });

  it("keeps its input when this instance falls back, and the next terminal tries WebGL again", async () => {
    const feed = await open();
    const renderer = renderers[0];
    emit("terminal_control", { machine_id: "m1", session_id: "s1", state: "active" });

    renderer.update({ renderer: "standard", rendererFellBack: false });
    expect(feed.snapshot()).toMatchObject({ renderer: "standard", rendererFellBack: false });
    typed.onData!("during recovery");
    renderer.update({ renderer: "standard", rendererFellBack: true });
    expect(feed.snapshot()).toMatchObject({ renderer: "standard", rendererFellBack: true });
    typed.onData!("still typing");
    expect(inputs().map((m) => m.text)).toEqual(["during recovery", "still typing"]);
    expect((await open("s2")).snapshot().renderer).toBe("webgl");
  });

  it("disposes the WebGL manager when the pane closes", async () => {
    const feed = await open();
    feed.dispose();
    expect(renderers[0].dispose).toHaveBeenCalledOnce();
  });
});
