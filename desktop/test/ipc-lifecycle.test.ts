import assert from "node:assert/strict";
import type { ChildProcessWithoutNullStreams } from "node:child_process";
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import { PassThrough } from "node:stream";
import test from "node:test";
import type { BrowserWindow } from "electron";
import { PageRoutes } from "../src/page-routes.js";
import { parseHubAddress } from "../src/urls.js";

const STUB_KEY = "__personaDesktopIpcLifecycleStub";
let stubSeq = 0;

class FakeChild extends EventEmitter {
  stdin = new PassThrough();
  stdout = new PassThrough();
  stderr = new PassThrough();
  killed = false;
  killedSignal: NodeJS.Signals | number | undefined;
  kill(signal?: NodeJS.Signals | number): boolean {
    this.killed = true;
    this.killedSignal = signal;
    return true;
  }
}

class FakeNotification extends EventEmitter {
  static isSupported(): boolean { return true; }
  shown = false;
  closed = false;
  constructor(public readonly options: unknown) {
    super();
    const state = (globalThis as Record<string, unknown>)[STUB_KEY] as StubState;
    state.notifications.push(this);
  }
  show(): void { this.shown = true; }
  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.emit("close");
  }
}

interface FakeFrame {
  url: string;
  detached?: boolean;
}

interface FakeWindow extends EventEmitter {
  readonly webContents: EventEmitter & {
    ipc: StubState["ipcMain"];
    mainFrame: FakeFrame | null;
    destroyed: boolean;
    isDestroyed(): boolean;
    readonly sent: Array<{ channel: string; payload: unknown }>;
    send(channel: string, payload: unknown): void;
  };
  overlayIcons: Array<{ image: unknown; description: string }>;
  setOverlayIcon(image: unknown, description?: string): void;
  destroyed: boolean;
  isDestroyed(): boolean;
}

function createFakeWindow(url: string): FakeWindow {
  let currentMainFrame: FakeFrame | null = { url, detached: false };
  const sent: Array<{ channel: string; payload: unknown }> = [];
  const emitter = new EventEmitter();
  const baseRemoveListener = emitter.removeListener.bind(emitter);
  const webContents = Object.assign(emitter, {
    ipc: createFakeIPC(),
    destroyed: false,
    isDestroyed() { return webContents.destroyed; },
    sent,
    send(channel: string, payload: unknown) {
      if (webContents.destroyed) throw new TypeError("Object has been destroyed");
      sent.push({ channel, payload });
    },
    removeListener(eventName: string | symbol, listener: (...args: unknown[]) => void) {
      if (webContents.destroyed) throw new TypeError("Object has been destroyed");
      return baseRemoveListener(eventName, listener);
    },
  });
  Object.defineProperty(webContents, "mainFrame", {
    enumerable: true,
    get() {
      if (webContents.destroyed) throw new TypeError("Object has been destroyed");
      return currentMainFrame;
    },
    set(value: FakeFrame | null) {
      currentMainFrame = value;
    },
  });
  const win = Object.assign(new EventEmitter(), {
    webContents: webContents as FakeWindow["webContents"],
    overlayIcons: [] as FakeWindow["overlayIcons"],
    setOverlayIcon(image: unknown, description = "") {
      this.overlayIcons.push({ image, description });
    },
    destroyed: false,
    isDestroyed() { return win.destroyed; },
  });
  return win;
}

interface StubState {
  notifications: FakeNotification[];
  children: FakeChild[];
  openExternalCalls: string[];
  launch: () => ChildProcessWithoutNullStreams;
  app: EventEmitter & {
    getAppPath(): string;
    getLoginItemSettings(): { openAtLogin: boolean; status: string };
    setLoginItemSettings(): void;
    badgeCounts: number[];
    setBadgeCount(count: number): boolean;
    dock: { setBadge(): void };
  };
  ipcMain: {
    listeners: Map<string, Array<(event: unknown, ...args: unknown[]) => void>>;
    handlers: Map<string, (event: unknown, ...args: unknown[]) => unknown>;
    on(channel: string, fn: (event: unknown, ...args: unknown[]) => void): void;
    removeAllListeners(channel: string): void;
    removeListener(channel: string, fn: (event: unknown, ...args: unknown[]) => void): void;
    handle(channel: string, fn: (event: unknown, ...args: unknown[]) => unknown): void;
    removeHandler(channel: string): void;
  };
}

function createFakeIPC(): StubState["ipcMain"] {
  const listeners: StubState["ipcMain"]["listeners"] = new Map();
  const handlers: StubState["ipcMain"]["handlers"] = new Map();
  return {
    listeners,
    handlers,
    on(channel: string, fn: (event: unknown, ...args: unknown[]) => void) {
      const list = listeners.get(channel) ?? [];
      list.push(fn);
      listeners.set(channel, list);
    },
    removeListener(channel: string, fn: (event: unknown, ...args: unknown[]) => void) {
      const remaining = (listeners.get(channel) ?? []).filter(listener => listener !== fn);
      if (remaining.length) listeners.set(channel, remaining);
      else listeners.delete(channel);
    },
    removeAllListeners(channel: string) {
      listeners.delete(channel);
    },
    handle(channel: string, fn: (event: unknown, ...args: unknown[]) => unknown) {
      handlers.set(channel, fn);
    },
    removeHandler(channel: string) {
      handlers.delete(channel);
    },
  };

}

async function loadIPCWithStubs(t: test.TestContext) {
  const notifications: FakeNotification[] = [];
  const children: FakeChild[] = [];
  const openExternalCalls: string[] = [];

  const badgeCounts: number[] = [];
  const app = Object.assign(new EventEmitter(), {
    getAppPath: () => "/fake/app",
    getLoginItemSettings: () => ({ openAtLogin: false, status: "not-registered" }),
    setLoginItemSettings: () => {},
    badgeCounts,
    setBadgeCount: (count: number) => { badgeCounts.push(count); return true; },
    dock: { setBadge: () => {} },
  });

  const ipcMain = createFakeIPC();

  const state: StubState = {
    notifications,
    children,
    openExternalCalls,
    launch: () => {
      const child = new FakeChild();
      children.push(child);
      return child as unknown as ChildProcessWithoutNullStreams;
    },
    app,
    ipcMain,
  };
  (globalThis as Record<string, unknown>)[STUB_KEY] = state;

  const caseId = ++stubSeq;
  const electronUrl = `virtual:electron-ipc-lifecycle?case=${caseId}`;
  const dictationProxyUrl = `virtual:dictation-ipc-lifecycle?case=${caseId}`;
  const realDictationUrl = new URL("../src/dictation.js", import.meta.url).href;
  const meetingProxyUrl = `virtual:meeting-ipc-lifecycle?case=${caseId}`;
  const realMeetingUrl = new URL("../src/meeting-transcription.js", import.meta.url).href;
  const realBadgeUrl = new URL(`../src/badge.js?case=${caseId}`, import.meta.url).href;

  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: electronUrl, shortCircuit: true };
      if (specifier === "./badge.js" && context.parentURL?.includes("/src/ipc.js")) {
        return { url: realBadgeUrl, shortCircuit: true };
      }
      if (specifier === "./dictation.js" && context.parentURL?.includes("/src/ipc.js")) {
        return { url: dictationProxyUrl, shortCircuit: true };
      }
      if (specifier === "./meeting-transcription.js" && context.parentURL?.includes("/src/ipc.js")) {
        return { url: meetingProxyUrl, shortCircuit: true };
      }
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === electronUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `const s = globalThis[${JSON.stringify(STUB_KEY)}];
export const app = s.app;
export const ipcMain = s.ipcMain;
export const Notification = s.Notification;
export const nativeImage = { createFromDataURL: () => ({}) };
export const shell = { openExternal: (url) => { s.openExternalCalls.push(url); } };`,
        };
      }
      if (url === dictationProxyUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `import { DesktopDictation as RealDesktopDictation, dictationHelperPath } from ${JSON.stringify(realDictationUrl)};
const s = globalThis[${JSON.stringify(STUB_KEY)}];
export { dictationHelperPath };
export class DesktopDictation extends RealDesktopDictation {
  constructor(send, helper) {
    super(send, helper, s.launch, () => true);
  }
}`,
        };
      }
      if (url === meetingProxyUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `import { DesktopMeetingTranscription as RealMeetingTranscription, meetingTranscriptionHelperPath } from ${JSON.stringify(realMeetingUrl)};
const s = globalThis[${JSON.stringify(STUB_KEY)}];
export { meetingTranscriptionHelperPath };
export class DesktopMeetingTranscription extends RealMeetingTranscription {
  constructor(send, helper) {
    super(send, helper, s.launch, () => true);
  }
}`,
        };
      }
      return nextLoad(url, context);
    },
  });
  (state as unknown as Record<string, unknown>).Notification = FakeNotification;

  t.after(() => {
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[STUB_KEY];
  });

  const mod = await import(`../src/ipc.js?case=${caseId}`) as typeof import("../src/ipc.js");
  return { state, installDesktopIPC: mod.installDesktopIPC, DesktopNotifications: mod.DesktopNotifications };
}

function makeDeps(hubUrl: string, notifications: import("../src/ipc.js").DesktopNotifications, live: unknown[] = [], rings: unknown[] = []) {
  const hub = parseHubAddress(hubUrl);
  return {
    live: { set: (value: unknown) => void live.push(value), clear: () => void live.push("cleared") },
    ring: { ring: (value: unknown) => void rings.push(value), stop: (id: unknown) => void rings.push(`stop ${String(id)}`), stopAll: () => void rings.push("stop all") },
    hub: () => hub,
    notifications,
    presence: () => ({ active: true, notifies: true }),
    openLocalSettings: () => {},
    routes: new PageRoutes(() => {}),
    island: {
      status: () => ({ supported: false, enabled: false }),
      set: async () => ({ supported: false, enabled: false }),
      state: () => {},
    },
    windowChrome: () => ({ unifiedTitlebar: false, fullScreen: false, focused: true }),
    setSurfaceStyle: () => {},
    setThemeSource: () => {},
  };
}

function sendSync(state: StubState, win: FakeWindow, channel: string, ...args: unknown[]): unknown {
  const list = win.webContents.ipc.listeners.get(channel) ?? [];
  assert.ok(list.length > 0, `expected listener on ${channel}`);
  const event: { sender: FakeWindow["webContents"]; senderFrame: FakeWindow["webContents"]["mainFrame"]; returnValue?: unknown } = {
    sender: win.webContents,
    senderFrame: win.webContents.mainFrame,
  };
  for (const fn of list) fn(event, ...args);
  return event.returnValue;
}

async function invoke(state: StubState, win: FakeWindow, channel: string, ...args: unknown[]): Promise<unknown> {
  const fn = win.webContents.ipc.handlers.get(channel);
  assert.ok(fn, `expected handler on ${channel}`);
  return fn({ sender: win.webContents, senderFrame: win.webContents.mainFrame }, ...args);
}

test("retired hub-window cleanup still closes its own notifications alongside another Hub view", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win1 = createFakeWindow(hubUrl);
  const win2 = createFakeWindow(hubUrl);
  const opened: string[] = [];

  const notifications1 = new DesktopNotifications(route => { opened.push(`win1:${route}`); });
  const notifications2 = new DesktopNotifications(route => { opened.push(`win2:${route}`); });

  const cleanup1 = installDesktopIPC(win1 as unknown as BrowserWindow, makeDeps(hubUrl, notifications1));
  const shown1 = sendSync(state, win1, "desktop:notify", { title: "Alert 1", body: "body 1", tag: "t1", route: "/s/one" });
  assert.equal(shown1, true);
  assert.equal(state.notifications.length, 1);
  const notif1 = state.notifications[0]!;
  assert.equal(notif1.shown, true);
  assert.equal(notif1.closed, false);

  // A replacement hub window installs IPC before the retired window's cleanup runs.
  const cleanup2 = installDesktopIPC(win2 as unknown as BrowserWindow, makeDeps(hubUrl, notifications2));
  const shown2 = sendSync(state, win2, "desktop:notify", { title: "Alert 2", body: "body 2", tag: "t2", route: "/s/two" });
  assert.equal(shown2, true);
  assert.equal(state.notifications.length, 2);
  const notif2 = state.notifications[1]!;

  // Retired window closes: its notifications must be closed, while the replacement's IPC channels and notifications remain intact.
  win1.destroyed = true;
  cleanup1();
  assert.equal(notif1.closed, true, "retired window cleanup must close its own notifications alongside another Hub view");
  assert.equal(notif2.closed, false, "retired window cleanup must not close the replacement window's notifications");
  assert.ok(win2.webContents.ipc.listeners.has("desktop:notify"), "replacement window must keep IPC channel listeners");
  assert.ok(win2.webContents.ipc.handlers.has("desktop:dictation-start"), "replacement window must keep IPC invoke handlers");

  // Cleanup of the active replacement window closes its notifications and clears only its own IPC channels.
  cleanup2();
  assert.equal(notif2.closed, true);
  assert.equal(win2.webContents.ipc.listeners.has("desktop:notify"), false);
  assert.equal(win2.webContents.ipc.handlers.has("desktop:dictation-start"), false);
  assert.deepEqual(opened, []);
});

test("renderer crash cancels active dictation helper and cleanup detaches the listener", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const notifications = new DesktopNotifications(() => {});

  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, notifications));
  const firstStart = await invoke(state, win, "desktop:dictation-start", { lang: "en-US" });
  assert.deepEqual(firstStart, { ok: true });
  assert.equal(state.children.length, 1);
  const child1 = state.children[0]!;
  assert.equal(child1.killed, false);

  // Renderer process crashes while dictation is active: helper must be killed and dictation must not remain wedged.
  win.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  assert.equal(child1.killed, true, "render-process-gone must kill the active dictation helper process");
  assert.equal(child1.killedSignal, "SIGKILL");

  // After the renderer reloads, starting dictation again must succeed.
  const secondStart = await invoke(state, win, "desktop:dictation-start", { lang: "en-US" });
  assert.deepEqual(secondStart, { ok: true }, "dictation must be restartable after render-process-gone");
  assert.equal(state.children.length, 2);
  const child2 = state.children[1]!;

  // Cleanup on a live window must kill the active dictation child and remove webContents listeners.
  cleanup();
  assert.equal(child2.killed, true);
  assert.equal(win.webContents.listenerCount("render-process-gone"), 0);
  assert.equal(win.webContents.listenerCount("did-start-navigation"), 0);
  assert.equal(state.app.listenerCount("before-quit"), 0);
});

test("the page's live calls and recordings reach the shell, and a document that goes takes them with it (#21379)", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const live: unknown[] = [];
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, new DesktopNotifications(() => {}), live));
  const value = { call: { name: "Persona", muted: false }, offers: { call: true, meeting: true } };
  sendSync(state, win, "desktop:live", value);
  assert.deepEqual(live, [value]);
  // A quit kept on (a call is live and the user said Cancel) ends nothing; one that goes does.
  state.app.emit("before-quit", { defaultPrevented: true });
  assert.deepEqual(live, [value]);
  state.app.emit("before-quit", { defaultPrevented: false });
  assert.deepEqual(live, [value, "cleared"]);
  // The page navigating away clears it too.
  win.webContents.emit("did-start-navigation", {}, hubUrl, false, true);
  assert.deepEqual(live, [value, "cleared", "cleared"]);
  cleanup();
});

test("a ringing call reaches the shell and stops as the page says, and a document that goes stops every ring (#21403)", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const rings: unknown[] = [];
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, new DesktopNotifications(() => {}), [], rings));
  const ring = { id: "call_ring", title: "Urgent call", body: "x", answer: "Answer", decline: "Decline" };
  sendSync(state, win, "desktop:ring", ring);
  sendSync(state, win, "desktop:ring-stop", "call_ring");
  assert.deepEqual(rings, [ring, "stop call_ring"]);
  win.webContents.emit("did-start-navigation", {}, hubUrl, false, true);
  assert.deepEqual(rings.at(-1), "stop all");
  cleanup();
});

test("meeting transcription IPC forwards events to renderer and cancels helper on navigation, crash and cleanup", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, new DesktopNotifications(() => {})));

  assert.equal(sendSync(state, win, "desktop:meeting-transcribe-supported"), true);
  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start", { lang: "zh-CN" }), { ok: true });
  assert.equal(state.children.length, 1);
  const child1 = state.children[0]!;
  child1.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
  child1.stdout.write(JSON.stringify({ type: "line", start: 0.5, end: 2.1, text: "会议测试。" }) + "\n");
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.deepEqual(win.webContents.sent, [
    { channel: "desktop:meeting-transcribe-event", payload: { type: "ready" } },
    { channel: "desktop:meeting-transcribe-event", payload: { type: "line", start: 0.5, end: 2.1, text: "会议测试。" } },
  ]);

  // Renderer crash cancels active meeting transcription helper and allows restart.
  win.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  assert.equal(child1.killed, true);
  assert.equal(child1.killedSignal, "SIGKILL");

  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start", { lang: "zh-CN" }), { ok: true });
  const child2 = state.children[1]!;
  win.webContents.emit("did-start-navigation", {}, hubUrl, false, true);
  assert.equal(child2.killed, true);

  cleanup();
  assert.equal(win.webContents.ipc.listeners.has("desktop:meeting-transcribe-supported"), false);
  assert.equal(win.webContents.ipc.handlers.has("desktop:meeting-transcribe-start"), false);
});

test("IPC authorization rejects null or detached senderFrame without throwing", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const badges = { "https://other.example": 3 };
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    hubBadges: () => badges,
  });
  assert.deepEqual(sendSync(state, win, "desktop:hub-badges"), badges);

  // Both senderFrame and mainFrame can be null when an IPC races with frame destruction/navigation.
  win.webContents.mainFrame = null;
  assert.deepEqual(sendSync(state, win, "desktop:presence"), { active: false, notifies: false });
  assert.deepEqual(sendSync(state, win, "desktop:hub-badges"), {});
  assert.equal(sendSync(state, win, "desktop:notify", { title: "Alert", body: "b", tag: "t", route: "/s/1" }), false);
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: false, error: "unavailable" });
  assert.deepEqual(await invoke(state, win, "desktop:island-get"), { supported: false, enabled: false });

  // A detached main frame must not be authorized even if its last URL was on the hub origin.
  win.webContents.mainFrame = { url: hubUrl, detached: true };
  assert.deepEqual(sendSync(state, win, "desktop:presence"), { active: false, notifies: false });
  assert.deepEqual(sendSync(state, win, "desktop:hub-badges"), {});
  assert.equal(sendSync(state, win, "desktop:notify", { title: "Alert", body: "b", tag: "t", route: "/s/1" }), false);
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: false, error: "unavailable" });
  assert.equal(state.children.length, 0);

  cleanup();
});

test("destroyed webContents does not throw during IPC authorization, helper event forwarding, or cleanup", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const liveFrame = win.webContents.mainFrame;
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, new DesktopNotifications(() => {})));

  // Start both helpers while the window and webContents are alive.
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start", { lang: "en-US" }), { ok: true });
  assert.equal(state.children.length, 2);
  const dictationChild = state.children[0]!;
  const meetingChild = state.children[1]!;

  // Simulate webContents tearing down before BrowserWindow.isDestroyed() flips to true.
  win.webContents.destroyed = true;

  // IPC calls with the stale sender must return unauthorized fallbacks instead of throwing.
  const presenceEvent: { sender: FakeWindow["webContents"]; senderFrame: FakeFrame | null; returnValue?: unknown } = {
    sender: win.webContents,
    senderFrame: liveFrame,
  };
  for (const fn of win.webContents.ipc.listeners.get("desktop:presence") ?? []) fn(presenceEvent);
  assert.deepEqual(presenceEvent.returnValue, { active: false, notifies: false });
  const startHandler = win.webContents.ipc.handlers.get("desktop:dictation-start")!;
  assert.deepEqual(await startHandler({ sender: win.webContents, senderFrame: liveFrame }, { lang: "en-US" }), { ok: false, error: "unavailable" });

  // Helper stdout/close events arriving after webContents destruction must be dropped instead of throwing.
  assert.doesNotThrow(() => {
    dictationChild.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
    meetingChild.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
  });
  assert.deepEqual(win.webContents.sent, []);

  // Cleanup must not throw when removing listeners from an already-destroyed webContents,
  // while still cancelling helpers and releasing IPC channels.
  assert.doesNotThrow(() => cleanup());
  assert.equal(dictationChild.killed, true);
  assert.equal(meetingChild.killed, true);
  assert.equal(win.webContents.ipc.listeners.has("desktop:presence"), false);
  assert.equal(win.webContents.ipc.handlers.has("desktop:dictation-start"), false);
});

test("Hub switching requires the owning attached main frame inside the hub and a string argument", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/persona/";
  const win = createFakeWindow(hubUrl);
  const calls: string[] = [];
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    switchHub: async url => { calls.push(url); return { ok: true }; },
  });
  const handler = win.webContents.ipc.handlers.get("desktop:switch-hub")!;
  const frame = win.webContents.mainFrame!;
  for (const senderFrame of [null, { url: hubUrl }, { url: hubUrl, detached: true }]) {
    assert.deepEqual(await handler({ sender: win.webContents, senderFrame }, hubUrl), { ok: false, error: "unavailable" });
  }
  frame.detached = true;
  assert.deepEqual(await invoke(state, win, "desktop:switch-hub", hubUrl), { ok: false, error: "unavailable" });
  frame.detached = false;
  for (const url of ["https://other.example/", "https://hub.example/outside/"]) {
    frame.url = url;
    assert.deepEqual(await invoke(state, win, "desktop:switch-hub", hubUrl), { ok: false, error: "unavailable" });
  }
  frame.url = hubUrl;
  assert.deepEqual(await handler({ sender: createFakeWindow(hubUrl).webContents, senderFrame: frame }, hubUrl), { ok: false, error: "unavailable" });
  for (const value of [undefined, null, {}, 1, true]) {
    assert.deepEqual(await invoke(state, win, "desktop:switch-hub", value), { ok: false, error: "unavailable" });
  }
  assert.deepEqual(calls, []);
  assert.deepEqual(await invoke(state, win, "desktop:switch-hub", "https://next.example/"), { ok: true });
  assert.deepEqual(calls, ["https://next.example/"]);
  win.destroyed = true;
  assert.deepEqual(await handler({ sender: win.webContents, senderFrame: frame }, hubUrl), { ok: false, error: "unavailable" });
  cleanup();
  assert.equal(win.webContents.ipc.handlers.has("desktop:switch-hub"), false);
});

test("retired Hub switch cleanup cannot remove the replacement window's handler", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const old = createFakeWindow("https://first.example/");
  const next = createFakeWindow("https://second.example/");
  const install = (win: FakeWindow, url: string) => installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(url, new DesktopNotifications(() => {})),
    switchHub: async () => ({ ok: false, cancelled: true }),
  });
  const cleanupOld = install(old, "https://first.example/");
  const cleanupNext = install(next, "https://second.example/");
  old.destroyed = true;
  cleanupOld();
  assert.deepEqual(await invoke(state, next, "desktop:switch-hub", "https://first.example/"), { ok: false, cancelled: true });
  cleanupNext();
  assert.equal(next.webContents.ipc.handlers.has("desktop:switch-hub"), false);
});

test("foreground gating preserves authorized background Hub traffic and follows view switches", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  let foreground = false;
  let settings = 0;
  const live: unknown[] = [];
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {}), live),
    foreground: () => foreground,
    openLocalSettings: () => { settings++; },
  });
  for (const channel of ["desktop:dictation-supported", "desktop:meeting-transcribe-supported"]) {
    assert.equal(sendSync(state, win, channel), false);
  }
  for (const channel of ["desktop:dictation-start", "desktop:meeting-transcribe-start"]) {
    assert.deepEqual(await invoke(state, win, channel), { ok: false, error: "unavailable" });
  }
  sendSync(state, win, "desktop:open-local-settings");
  assert.equal(settings, 0);
  assert.deepEqual(sendSync(state, win, "desktop:window-chrome"), { unifiedTitlebar: false, fullScreen: false, focused: false });
  assert.deepEqual(sendSync(state, win, "desktop:presence"), { active: true, notifies: true });
  sendSync(state, win, "desktop:live", { call: true });
  assert.deepEqual(live, [{ call: true }]);
  sendSync(state, win, "desktop:badge", 4);
  assert.deepEqual(state.app.badgeCounts, [], "background Hub view must not overwrite foreground Dock badge");
  if (process.platform === "win32") {
    assert.equal(win.overlayIcons.length, 0, "background Hub view must not update the Windows overlay icon");
  }
  assert.equal(sendSync(state, win, "desktop:notify", { title: "Alert", tag: "background", route: "/s/one" }), true);
  assert.equal(state.children.length, 0);
  foreground = true;
  sendSync(state, win, "desktop:badge", 2);
  assert.deepEqual(state.app.badgeCounts, [2]);
  if (process.platform === "win32") {
    assert.equal(win.overlayIcons.length, 1);
    assert.equal(win.overlayIcons[0]?.description ?? "", "Needs you: 2");
  }
  sendSync(state, win, "desktop:open-local-settings");
  assert.equal(settings, 1);
  assert.equal(sendSync(state, win, "desktop:dictation-supported"), true);
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start"), { ok: true });
  cleanup();
});

test("desktop-background settles active dictation once for the originating view and preserves meeting transcription without clearing live, rings, routes or htmlSandbox", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const otherWin = createFakeWindow("https://other-hub.example/");
  const live: unknown[] = [];
  const rings: unknown[] = [];
  const openedRoutes: string[] = [];
  const routes = new PageRoutes(route => openedRoutes.push(route));
  let sandboxClosed = 0;
  let foreground = true;
  let otherForeground = false;
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {}), live, rings),
    routes,
    foreground: () => foreground,
    htmlSandbox: {
      status: () => ({ mode: "electron-webrequest", verified: true, frameMarker: "m", partition: "persona-assistant-html" }),
      openDetached: async () => ({ ok: true }),
      updateDetached: async () => ({ ok: true }),
      closeDetached: async () => {},
      closeAll: () => { sandboxClosed++; },
    },
  });
  const cleanupOther = installDesktopIPC(otherWin as unknown as BrowserWindow, {
    ...makeDeps("https://other-hub.example/", new DesktopNotifications(() => {})),
    foreground: () => otherForeground,
  });
  t.after(() => cleanupOther());

  routes.open("/s/pending");
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start", { lang: "en-US" }), { ok: true });
  assert.equal(state.children.length, 2);
  const [dictationChild, meetingChild] = state.children;
  dictationChild!.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
  dictationChild!.stdout.write(JSON.stringify({ type: "transcript", text: "draft words", final: false }) + "\n");
  await new Promise(resolve => setTimeout(resolve, 20));
  sendSync(state, win, "desktop:live", { call: { name: "Persona", muted: false } });
  sendSync(state, win, "desktop:ring", { id: "r1", title: "Call", body: "x", answer: "A", decline: "D" });

  foreground = false;
  otherForeground = true;
  win.emit("desktop-background");
  assert.equal(dictationChild!.killed, true, "desktop-background must stop active dictation");
  assert.equal(dictationChild!.killedSignal, "SIGKILL");
  assert.deepEqual(
    win.webContents.sent.filter(entry => entry.channel === "desktop:dictation-event"),
    [
      { channel: "desktop:dictation-event", payload: { type: "ready" } },
      { channel: "desktop:dictation-event", payload: { type: "transcript", text: "draft words", final: false } },
      { channel: "desktop:dictation-event", payload: { type: "done", text: "" } },
    ],
    "desktop-background must deliver a single terminal done event to the originating view",
  );
  assert.deepEqual(otherWin.webContents.sent, [], "newly active Hub view must never receive dictation events from the backgrounded view");

  // Duplicate desktop-background and late events from the retired helper must not emit another terminal event.
  win.emit("desktop-background");
  dictationChild!.stdout.write(JSON.stringify({ type: "transcript", text: "late", final: true }) + "\n");
  dictationChild!.stdout.write(JSON.stringify({ type: "done", text: "late" }) + "\n");
  dictationChild!.emit("exit", 0, null);
  dictationChild!.emit("close", 0, null);
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.equal(
    win.webContents.sent.filter(entry => entry.channel === "desktop:dictation-event" && (entry.payload as { type?: string })?.type === "done").length,
    1,
    "dictation done event must remain single-shot across repeated backgrounding and late helper output",
  );

  assert.equal(meetingChild!.killed, false);
  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start"), { ok: false, error: "unavailable" });
  const commands: string[] = [];
  meetingChild!.stdin.on("data", chunk => commands.push(String(chunk).trim()));
  sendSync(state, win, "desktop:meeting-transcribe-pause", true);
  sendSync(state, win, "desktop:meeting-transcribe-pause", false);
  sendSync(state, win, "desktop:meeting-transcribe-stop");
  sendSync(state, win, "desktop:meeting-transcribe-cancel");
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.deepEqual(commands.slice(-4), ["pause", "resume", "stop", "cancel"]);
  assert.equal(meetingChild!.killed, true);
  assert.deepEqual(live, [{ call: { name: "Persona", muted: false } }], "desktop-background must not clear live state");
  assert.deepEqual(rings, [{ id: "r1", title: "Call", body: "x", answer: "A", decline: "D" }], "desktop-background must not clear rings in ipc.ts");
  assert.equal(sandboxClosed, 0, "desktop-background must not close detached HTML sandboxes");

  // Pending route survived backgrounding and delivers once the page listens.
  sendSync(state, win, "desktop:notification-listening");
  assert.deepEqual(openedRoutes, ["/s/pending"]);

  assert.equal(win.listenerCount("desktop-background"), 1);
  cleanup();
  assert.equal(win.listenerCount("desktop-background"), 0, "cleanup must remove desktop-background listener");
});

test("desktop-background dictation settle ignores idle views, tolerates destroyed webContents, and isolates rapid A->B->A restarts", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubA = "https://hub-a.example/";
  const hubB = "https://hub-b.example/";
  const winA = createFakeWindow(hubA);
  const winB = createFakeWindow(hubB);
  let foregroundA = true;
  let foregroundB = false;
  const cleanupA = installDesktopIPC(winA as unknown as BrowserWindow, {
    ...makeDeps(hubA, new DesktopNotifications(() => {})),
    foreground: () => foregroundA,
  });
  const cleanupB = installDesktopIPC(winB as unknown as BrowserWindow, {
    ...makeDeps(hubB, new DesktopNotifications(() => {})),
    foreground: () => foregroundB,
  });
  t.after(() => { cleanupA(); cleanupB(); });

  // 1. Backgrounding while idle must emit nothing.
  foregroundA = false;
  foregroundB = true;
  winA.emit("desktop-background");
  assert.equal(winA.webContents.sent.length, 0, "idle view must not receive a dictation done event on desktop-background");
  assert.equal(winB.webContents.sent.length, 0);

  // 2. Active dictation in A -> switch to B -> return to A -> start second dictation; late helper-1 events stay isolated.
  foregroundA = true;
  foregroundB = false;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const firstChild = state.children[0]!;
  firstChild.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
  firstChild.stdout.write(JSON.stringify({ type: "transcript", text: "first draft", final: false }) + "\n");
  await new Promise(resolve => setTimeout(resolve, 20));

  // Switch A -> B: A gets one done event, B gets none, and background A cannot start dictation.
  foregroundA = false;
  foregroundB = true;
  winA.emit("desktop-background");
  assert.equal(firstChild.killed, true);
  assert.deepEqual(
    winA.webContents.sent.map(entry => entry.payload),
    [
      { type: "ready" },
      { type: "transcript", text: "first draft", final: false },
      { type: "done", text: "" },
    ],
  );
  assert.deepEqual(winB.webContents.sent, []);
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: false, error: "unavailable" });

  // Switch B -> A and start a fresh dictation session.
  foregroundB = false;
  foregroundA = true;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const secondChild = state.children[1]!;
  // Stale events from firstChild must never disrupt secondChild or leak into winA.
  firstChild.stdout.write(JSON.stringify({ type: "done", text: "stale" }) + "\n");
  firstChild.emit("close", 1, null);
  secondChild.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.equal(secondChild.killed, false);
  assert.deepEqual(winA.webContents.sent.at(-1), { channel: "desktop:dictation-event", payload: { type: "ready" } });

  // 3. Switching away while stop() is already pending settles immediately with one done and cancels the fallback timer.
  sendSync(state, winA, "desktop:dictation-stop");
  foregroundA = false;
  foregroundB = true;
  winA.emit("desktop-background");
  assert.equal(secondChild.killed, true);
  const doneCountAfterInterrupt = winA.webContents.sent.filter(
    entry => entry.channel === "desktop:dictation-event" && (entry.payload as { type?: string })?.type === "done",
  ).length;
  assert.equal(doneCountAfterInterrupt, 2);

  // 4. Duplicate start while active preserves the originating sender so desktop-background still settles once.
  foregroundA = true;
  foregroundB = false;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const thirdChild = state.children[2]!;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: false, error: "unavailable" });
  foregroundA = false;
  foregroundB = true;
  winA.emit("desktop-background");
  assert.equal(thirdChild.killed, true);
  assert.equal(
    winA.webContents.sent.filter(
      entry => entry.channel === "desktop:dictation-event" && (entry.payload as { type?: string })?.type === "done",
    ).length,
    3,
    "failed duplicate start must preserve originating sender for background settle",
  );

  // 5. Explicit cancel and cross-document navigation stay silent and prevent later background done.
  foregroundA = true;
  foregroundB = false;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const fourthChild = state.children[3]!;
  sendSync(state, winA, "desktop:dictation-cancel");
  assert.equal(fourthChild.killed, true);
  const sentAfterExplicitCancel = winA.webContents.sent.length;
  foregroundA = false;
  foregroundB = true;
  winA.emit("desktop-background");
  assert.equal(winA.webContents.sent.length, sentAfterExplicitCancel, "explicitly cancelled dictation must not emit done on subsequent desktop-background");

  foregroundA = true;
  foregroundB = false;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const fifthChild = state.children[4]!;
  winA.webContents.emit("did-start-navigation", { url: hubA, isMainFrame: true, isSameDocument: false });
  assert.equal(fifthChild.killed, true);
  assert.equal(winA.webContents.sent.length, sentAfterExplicitCancel, "cross-document navigation must cancel dictation silently");
  foregroundA = false;
  foregroundB = true;
  winA.emit("desktop-background");
  assert.equal(winA.webContents.sent.length, sentAfterExplicitCancel);

  // 6. Destroyed BrowserWindow (even while webContents has not flipped yet) or destroyed webContents on desktop-background must kill the helper without throwing or sending.
  foregroundA = true;
  foregroundB = false;
  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const sixthChild = state.children[5]!;
  const sentBeforeWinDestroy = winA.webContents.sent.length;
  winA.destroyed = true;
  assert.doesNotThrow(() => winA.emit("desktop-background"));
  assert.equal(sixthChild.killed, true);
  assert.equal(winA.webContents.sent.length, sentBeforeWinDestroy, "destroyed BrowserWindow must not receive dictation events");
  winA.destroyed = false;

  assert.deepEqual(await invoke(state, winA, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const seventhChild = state.children[6]!;
  const sentBeforeDestroy = winA.webContents.sent.length;
  winA.webContents.destroyed = true;
  assert.doesNotThrow(() => winA.emit("desktop-background"));
  assert.equal(seventhChild.killed, true);
  assert.equal(winA.webContents.sent.length, sentBeforeDestroy, "destroyed webContents must not receive dictation events");
  assert.deepEqual(winB.webContents.sent, []);
});

test("concurrent Hub views keep all bridge channels isolated through cleanup", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const first = createFakeWindow("https://first.example/");
  const second = createFakeWindow("https://second.example/");
  const cleanupFirst = installDesktopIPC(first as unknown as BrowserWindow, makeDeps("https://first.example/", new DesktopNotifications(() => {})));
  const cleanupSecond = installDesktopIPC(second as unknown as BrowserWindow, makeDeps("https://second.example/", new DesktopNotifications(() => {})));
  assert.equal(state.ipcMain.listeners.size, 0);
  assert.equal(state.ipcMain.handlers.size, 0);
  assert.equal(first.webContents.ipc.listeners.size, second.webContents.ipc.listeners.size);
  assert.equal(first.webContents.ipc.handlers.size, second.webContents.ipc.handlers.size);
  const foreign = { sender: second.webContents, senderFrame: second.webContents.mainFrame };
  const handler = first.webContents.ipc.handlers.get("desktop:dictation-start")!;
  assert.deepEqual(await handler(foreign), { ok: false, error: "unavailable" });
  assert.deepEqual(sendSync(state, first, "desktop:presence"), { active: true, notifies: true });
  const secondListeners = second.webContents.ipc.listeners.size;
  const secondHandlers = second.webContents.ipc.handlers.size;
  cleanupFirst();
  cleanupFirst();
  assert.equal(first.webContents.ipc.listeners.size, 0);
  assert.equal(first.webContents.ipc.handlers.size, 0);
  assert.equal(second.webContents.ipc.listeners.size, secondListeners);
  assert.equal(second.webContents.ipc.handlers.size, secondHandlers);
  assert.deepEqual(sendSync(state, second, "desktop:presence"), { active: true, notifies: true });
  assert.deepEqual(await handler({ sender: first.webContents, senderFrame: first.webContents.mainFrame }), { ok: false, error: "unavailable" });
  cleanupSecond();
});

test("throwing Notification.close() does not leak map entries, remaining notifications, or IPC handlers on teardown", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const hub = parseHubAddress(hubUrl);
  const win = createFakeWindow(hubUrl);
  const notifications = new DesktopNotifications(() => {});
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, notifications));

  assert.equal(notifications.show({ title: "First", body: "a", tag: "t1", route: "/s/1" }, hub), true);
  assert.equal(notifications.show({ title: "Second", body: "b", tag: "t2", route: "/s/2" }, hub), true);
  assert.equal(state.notifications.length, 2);

  // Replacing a tag whose old notification throws on close() must still succeed.
  state.notifications[0]!.close = () => { throw new Error("native close failed"); };
  assert.equal(notifications.show({ title: "First replaced", body: "a2", tag: "t1", route: "/s/1" }, hub), true);
  assert.equal(state.notifications.length, 3);

  // Make the replacement t1 throw on close() during IPC teardown; t2 must still close and all IPC listeners/handlers must unregister.
  state.notifications[2]!.close = () => { throw new Error("teardown close failed"); };
  assert.doesNotThrow(() => cleanup());
  assert.equal(state.notifications[1]!.closed, true, "remaining notification must still be closed");
  assert.equal(win.webContents.ipc.listeners.size, 0, "IPC listeners must be removed even when Notification.close() throws");
  assert.equal(win.webContents.ipc.handlers.size, 0, "IPC handlers must be removed even when Notification.close() throws");

  // Calling closeAll() again must not retry the already-deleted throwing entry.
  let retried = 0;
  state.notifications[2]!.close = () => { retried++; };
  notifications.closeAll();
  assert.equal(retried, 0, "throwing entry must have been removed from the map");

  // If show() throws and the cleanup close() also throws, show() must still return false and clear the entry.
  const origShow = FakeNotification.prototype.show;
  const origClose = FakeNotification.prototype.close;
  FakeNotification.prototype.show = () => { throw new Error("show failed"); };
  FakeNotification.prototype.close = () => { throw new Error("cleanup close failed"); };
  try {
    assert.equal(notifications.show({ title: "Broken", body: "x", tag: "t3", route: "/s/3" }, hub), false);
  } finally {
    FakeNotification.prototype.show = origShow;
    FakeNotification.prototype.close = origClose;
  }
  const broken = state.notifications.at(-1)!;
  let brokenClosed = 0;
  broken.close = () => { brokenClosed++; };
  notifications.closeAll();
  assert.equal(brokenClosed, 0, "failed show() entry must not remain tracked");
});

test("destroyed BrowserWindow and webContents.ipc do not abort cleanup before removing app listeners and closing notifications", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const baseWinRemove = win.removeListener.bind(win);
  win.removeListener = ((eventName: string | symbol, listener: (...args: unknown[]) => void) => {
    if (win.destroyed) throw new TypeError("Object has been destroyed");
    return baseWinRemove(eventName, listener);
  }) as typeof win.removeListener;

  const live: unknown[] = [];
  const rings: unknown[] = [];
  let sandboxClosed = 0;
  const notifications = new DesktopNotifications(() => {});
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, notifications, live, rings),
    htmlSandbox: {
      status: () => ({ mode: "electron-webrequest", verified: true, frameMarker: "m", partition: "persona-assistant-html" }),
      openDetached: async () => ({ ok: true }),
      updateDetached: async () => ({ ok: true }),
      closeDetached: async () => {},
      closeAll: () => { sandboxClosed++; },
    },
  });

  assert.equal(sendSync(state, win, "desktop:notify", { title: "Alert", body: "body", tag: "t1", route: "/s/1" }), true);
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start", { lang: "en-US" }), { ok: true });
  assert.equal(state.app.listenerCount("before-quit"), 1);

  const notif = state.notifications[0]!;
  const [dictationChild, meetingChild] = state.children;

  // Simulate Electron tearing down both BrowserWindow and its WebContents IPC before cleanup runs (e.g., from "closed").
  win.destroyed = true;
  win.webContents.destroyed = true;
  const origIpcRemoveListener = win.webContents.ipc.removeListener;
  const origIpcRemoveHandler = win.webContents.ipc.removeHandler;
  let firstListenerThrew = false;
  let firstHandlerThrew = false;
  win.webContents.ipc.removeListener = (channel, fn) => {
    if (!firstListenerThrew) {
      firstListenerThrew = true;
      throw new TypeError("Object has been destroyed");
    }
    origIpcRemoveListener(channel, fn);
  };
  win.webContents.ipc.removeHandler = (channel) => {
    if (!firstHandlerThrew) {
      firstHandlerThrew = true;
      throw new TypeError("Object has been destroyed");
    }
    origIpcRemoveHandler(channel);
  };

  assert.doesNotThrow(() => cleanup());
  assert.equal(dictationChild!.killed, true, "dictation helper must be killed on destroyed-window cleanup");
  assert.equal(meetingChild!.killed, true, "meeting helper must be killed on destroyed-window cleanup");
  assert.equal(state.app.listenerCount("before-quit"), 0, "before-quit listener must be removed even when BrowserWindow is already destroyed");
  assert.equal(notif.closed, true, "notifications must still be closed when BrowserWindow is already destroyed");
  assert.equal(live.at(-1), "cleared");
  assert.equal(rings.at(-1), "stop all");
  assert.equal(sandboxClosed, 1);
  assert.equal(win.webContents.ipc.listeners.size, 1, "remaining IPC listeners must still be removed after one throws");
  assert.equal(win.webContents.ipc.handlers.size, 1, "remaining IPC handlers must still be removed after one throws");
});

test("did-start-navigation honors WebContentsDidStartNavigationEventParams without legacy positional arguments", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const live: unknown[] = [];
  const rings: unknown[] = [];
  let sandboxClosed = 0;
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {}), live, rings),
    htmlSandbox: {
      status: () => ({ mode: "electron-webrequest", verified: true, frameMarker: "m", partition: "persona-assistant-html" }),
      openDetached: async () => ({ ok: true }),
      updateDetached: async () => ({ ok: true }),
      closeDetached: async () => {},
      closeAll: () => { sandboxClosed++; },
    },
  });
  t.after(cleanup);

  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  assert.deepEqual(await invoke(state, win, "desktop:meeting-transcribe-start", { lang: "en-US" }), { ok: true });
  const [dictationChild, meetingChild] = state.children;

  // Same-document and subframe navigations must NOT clear active page state.
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: true });
  win.webContents.emit("did-start-navigation", { url: "https://other.example/", isMainFrame: false, isSameDocument: false });
  assert.equal(dictationChild!.killed, false);
  assert.equal(meetingChild!.killed, false);
  assert.equal(live.length, 0);
  assert.equal(rings.length, 0);
  assert.equal(sandboxClosed, 0);

  // Cross-document main-frame navigation with modern Electron details object only must clean everything up.
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: false });
  assert.equal(dictationChild!.killed, true, "modern did-start-navigation details must cancel dictation");
  assert.equal(meetingChild!.killed, true, "modern did-start-navigation details must cancel meeting transcription");
  assert.equal(live.at(-1), "cleared");
  assert.equal(rings.at(-1), "stop all");
  assert.equal(sandboxClosed, 1);
});

test("throwing senderFrame accessors and throwing webContents.send fail closed during IPC and helper events", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, makeDeps(hubUrl, new DesktopNotifications(() => {})));
  t.after(cleanup);

  // Event whose senderFrame getter throws (frame destroyed mid-dispatch in Electron).
  const throwingFrameEvent: { sender: FakeWindow["webContents"]; returnValue?: unknown } = { sender: win.webContents };
  Object.defineProperty(throwingFrameEvent, "senderFrame", {
    get() { throw new TypeError("Render frame was disposed before WebFrameMain could be accessed"); },
  });
  for (const fn of win.webContents.ipc.listeners.get("desktop:presence") ?? []) fn(throwingFrameEvent);
  assert.deepEqual(throwingFrameEvent.returnValue, { active: false, notifies: false });
  assert.deepEqual(
    await win.webContents.ipc.handlers.get("desktop:dictation-start")!(throwingFrameEvent, { lang: "en-US" }),
    { ok: false, error: "unavailable" },
  );

  // Event whose senderFrame.detached getter throws.
  const dyingFrame = {} as FakeFrame;
  Object.defineProperty(dyingFrame, "detached", { get() { throw new TypeError("Object has been destroyed"); } });
  const dyingEvent: { sender: FakeWindow["webContents"]; senderFrame: FakeFrame; returnValue?: unknown } = {
    sender: win.webContents,
    senderFrame: dyingFrame,
  };
  for (const fn of win.webContents.ipc.listeners.get("desktop:notify") ?? []) fn(dyingEvent, { title: "A", body: "b", tag: "t", route: "/s/1" });
  assert.equal(dyingEvent.returnValue, false);

  // Helper stdout event arriving while webContents.send throws (teardown race) must not throw out of readline.
  assert.deepEqual(await invoke(state, win, "desktop:dictation-start", { lang: "en-US" }), { ok: true });
  const child = state.children[0]!;
  win.webContents.send = () => { throw new TypeError("Object has been destroyed"); };
  assert.doesNotThrow(() => {
    child.stdout.write(JSON.stringify({ type: "ready" }) + "\n");
  });
});

test("main-frame cross-document navigation queues routes until the new page listens while same-document and subframe navigations keep delivering", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const delivered: string[] = [];
  const routes = new PageRoutes(route => delivered.push(route));
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    routes,
  });
  t.after(cleanup);

  sendSync(state, win, "desktop:page-started");
  sendSync(state, win, "desktop:notification-listening");
  routes.open("/s/initial");
  assert.deepEqual(delivered, ["/s/initial"]);

  // Same-document (modern + legacy) and subframe navigations must NOT clear route listening.
  win.webContents.emit("did-start-navigation", { url: `${hubUrl}s/spa`, isMainFrame: true, isSameDocument: true });
  routes.open("/s/after-same-doc-modern");
  win.webContents.emit("did-start-navigation", {}, `${hubUrl}s/spa#hash`, true, true);
  routes.open("/s/after-same-doc-legacy");
  win.webContents.emit("did-start-navigation", { url: "https://sub.example/", isMainFrame: false, isSameDocument: false });
  routes.open("/s/after-subframe-modern");
  win.webContents.emit("did-start-navigation", {}, "https://sub.example/2", false, false);
  routes.open("/s/after-subframe-legacy");
  assert.deepEqual(delivered, [
    "/s/initial",
    "/s/after-same-doc-modern",
    "/s/after-same-doc-legacy",
    "/s/after-subframe-modern",
    "/s/after-subframe-legacy",
  ]);

  // Modern main-frame cross-document navigation must immediately queue routes before preload runs.
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: false });
  routes.open("/s/dropped-if-not-queued");
  routes.open("/s/latest-during-nav");
  assert.deepEqual(delivered.slice(5), [], "routes during main-frame cross-document navigation must wait");

  // Once the reloaded page starts and listens, the latest queued route is delivered.
  sendSync(state, win, "desktop:page-started");
  assert.deepEqual(delivered.slice(5), [], "page-started keeps the route waiting until the app listens");
  sendSync(state, win, "desktop:notification-listening");
  assert.deepEqual(delivered.slice(5), ["/s/latest-during-nav"]);

  // Legacy positional main-frame cross-document navigation also queues routes until reload finishes.
  win.webContents.emit("did-start-navigation", {}, hubUrl, false, true);
  routes.open("/s/legacy-nav-route");
  assert.deepEqual(delivered.slice(5), ["/s/latest-during-nav"]);
  sendSync(state, win, "desktop:notification-listening");
  assert.deepEqual(delivered.slice(5), ["/s/latest-during-nav", "/s/legacy-nav-route"]);
});

test("did-fail-load pauses routes on main-frame error pages, ignores subframes, and handles ERR_ABORTED (-3) boundaries safely", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const delivered: string[] = [];
  const routes = new PageRoutes(route => delivered.push(route));
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    routes,
  });
  t.after(cleanup);

  // Boundary 1: initial load (page has never listened) aborted with ERR_ABORTED (-3) must NOT prematurely flush queued routes.
  routes.open("/s/boot-deep-link");
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: false });
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", hubUrl, true);
  assert.deepEqual(delivered, [], "ERR_ABORTED on an initial load that never listened must keep queued routes waiting");

  // Once the page actually loads and listens, the boot route is delivered.
  sendSync(state, win, "desktop:page-started");
  sendSync(state, win, "desktop:notification-listening");
  assert.deepEqual(delivered, ["/s/boot-deep-link"]);

  // Subframe failures (non -3 and -3) must not disrupt main-frame route delivery.
  win.webContents.emit("did-fail-load", {}, -102, "ERR_CONNECTION_REFUSED", "https://sub.example/", false);
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", "https://sub.example/", false);
  routes.open("/s/after-subframe-fail");
  assert.deepEqual(delivered, ["/s/boot-deep-link", "/s/after-subframe-fail"]);

  // Boundary 2: listening page starts cross-document nav -> route queued -> nav aborted with -3 -> old document resumes listening and receives queued route.
  win.webContents.emit("did-start-navigation", { url: `${hubUrl}slow`, isMainFrame: true, isSameDocument: false });
  routes.open("/s/queued-during-aborted-nav");
  assert.deepEqual(delivered, ["/s/boot-deep-link", "/s/after-subframe-fail"]);
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", `${hubUrl}slow`, true);
  assert.deepEqual(delivered, ["/s/boot-deep-link", "/s/after-subframe-fail", "/s/queued-during-aborted-nav"]);

  // Subsequent routes deliver immediately, and a second aborted navigation also recovers cleanly.
  routes.open("/s/immediate-after-abort");
  assert.equal(delivered.at(-1), "/s/immediate-after-abort");
  win.webContents.emit("did-start-navigation", { url: `${hubUrl}slow-2`, isMainFrame: true, isSameDocument: false });
  routes.open("/s/queued-second-abort");
  assert.equal(delivered.at(-1), "/s/immediate-after-abort");
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", `${hubUrl}slow-2`, true);
  assert.equal(delivered.at(-1), "/s/queued-second-abort");

  // Boundary 3: main-frame non -3 error page keeps routes queued and clears prior listening so a later -3 reload cancel does not flush onto the error page.
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: false });
  win.webContents.emit("did-fail-load", {}, -102, "ERR_CONNECTION_REFUSED", hubUrl, true);
  routes.open("/s/during-error-page");
  assert.equal(delivered.at(-1), "/s/queued-second-abort");
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: false });
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", hubUrl, true);
  assert.equal(delivered.at(-1), "/s/queued-second-abort", "aborted reload from an error page must not deliver routes");
  sendSync(state, win, "desktop:page-started");
  sendSync(state, win, "desktop:notification-listening");
  assert.equal(delivered.at(-1), "/s/during-error-page");

  // Direct main-frame did-fail-load (non -3) without a preceding did-start-navigation also pauses route delivery.
  win.webContents.emit("did-fail-load", {}, -105, "ERR_NAME_NOT_RESOLVED", hubUrl, true);
  routes.open("/s/direct-fail-load");
  assert.equal(delivered.at(-1), "/s/during-error-page");
  sendSync(state, win, "desktop:notification-listening");
  assert.equal(delivered.at(-1), "/s/direct-fail-load");

  // Boundary 4: once a new document commits (did-navigate or page-started), neither ERR_ABORTED nor did-stop-loading may restore listening before it listens.
  win.webContents.emit("did-start-navigation", { url: hubUrl, isMainFrame: true, isSameDocument: false });
  win.webContents.emit("did-navigate", {}, hubUrl, 200, "OK");
  routes.open("/s/after-did-navigate-before-listen");
  win.webContents.emit("did-stop-loading");
  assert.equal(delivered.at(-1), "/s/direct-fail-load", "did-stop-loading after did-navigate must wait for the new document to listen");
  sendSync(state, win, "desktop:page-started");
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", hubUrl, true);
  assert.equal(delivered.at(-1), "/s/direct-fail-load", "ERR_ABORTED after page-started must wait for the new document to listen");
  sendSync(state, win, "desktop:notification-listening");
  assert.equal(delivered.at(-1), "/s/after-did-navigate-before-listen");

  // Boundary 4b: navigation stopped without committing (e.g. download attachment, HTTP 204, or webContents.stop()) emits did-stop-loading without did-navigate or did-fail-load.
  win.webContents.emit("did-start-navigation", { url: `${hubUrl}download.bin`, isMainFrame: true, isSameDocument: false });
  routes.open("/s/queued-during-download");
  assert.equal(delivered.at(-1), "/s/after-did-navigate-before-listen");
  win.webContents.emit("did-stop-loading");
  assert.equal(delivered.at(-1), "/s/queued-during-download", "did-stop-loading on a non-committing navigation must resume listening");

  // Boundary 5: if the main frame is detached or leaves the hub before ERR_ABORTED arrives, fail closed.
  win.webContents.emit("did-start-navigation", { url: `${hubUrl}next`, isMainFrame: true, isSameDocument: false });
  routes.open("/s/detached-before-abort");
  win.webContents.mainFrame = { url: hubUrl, detached: true };
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", `${hubUrl}next`, true);
  assert.equal(delivered.at(-1), "/s/queued-during-download");
});

test("render-process-gone queues routes until renderer recovery and dispose removes all lifecycle listeners", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const delivered: string[] = [];
  const routes = new PageRoutes(route => delivered.push(route));
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    routes,
  });

  sendSync(state, win, "desktop:page-started");
  sendSync(state, win, "desktop:notification-listening");
  routes.open("/s/before-crash");
  assert.deepEqual(delivered, ["/s/before-crash"]);

  // Renderer crash while listening must immediately pause route delivery; a trailing -3 abort must not resume it.
  win.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  routes.open("/s/during-crash");
  win.webContents.emit("did-fail-load", {}, -3, "ERR_ABORTED", hubUrl, true);
  assert.deepEqual(delivered, ["/s/before-crash"], "routes arriving while renderer is gone must stay queued");

  // Recovery delivers the queued route once the reloaded page registers its listener.
  sendSync(state, win, "desktop:page-started");
  sendSync(state, win, "desktop:notification-listening");
  assert.deepEqual(delivered, ["/s/before-crash", "/s/during-crash"]);

  assert.equal(win.webContents.listenerCount("did-start-navigation"), 1);
  assert.equal(win.webContents.listenerCount("did-navigate"), 1);
  assert.equal(win.webContents.listenerCount("did-fail-load"), 1);
  assert.equal(win.webContents.listenerCount("did-stop-loading"), 1);
  assert.equal(win.webContents.listenerCount("render-process-gone"), 1);
  assert.equal(win.listenerCount("closed"), 1);
  assert.equal(win.listenerCount("desktop-background"), 1);
  assert.equal(state.app.listenerCount("before-quit"), 1);

  cleanup();
  assert.equal(win.webContents.listenerCount("did-start-navigation"), 0);
  assert.equal(win.webContents.listenerCount("did-navigate"), 0);
  assert.equal(win.webContents.listenerCount("did-fail-load"), 0);
  assert.equal(win.webContents.listenerCount("did-stop-loading"), 0);
  assert.equal(win.webContents.listenerCount("render-process-gone"), 0);
  assert.equal(win.listenerCount("closed"), 0);
  assert.equal(win.listenerCount("desktop-background"), 0);
  assert.equal(state.app.listenerCount("before-quit"), 0);
});


test("desktop:close-request-reply requires foreground hub authorization and lifecycle teardown cancels cleanly", async t => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  let foreground = true;
  const events: string[] = [];
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    foreground: () => foreground,
    closeRequest: {
      handleReply: (requestId, handled) => { events.push(`reply:${String(requestId)}:${String(handled)}`); },
      cancel: (fallbackClose) => { events.push(`cancel:${String(Boolean(fallbackClose))}`); },
    },
  });

  // Foreground mainFrame from the Hub is accepted.
  sendSync(state, win, "desktop:close-request-reply", 1, true);
  assert.deepEqual(events, ["reply:1:true"]);

  // Background view is rejected.
  foreground = false;
  sendSync(state, win, "desktop:close-request-reply", 2, false);
  assert.deepEqual(events, ["reply:1:true"]);

  // Subframe or cross-origin sender is rejected even when foreground.
  foreground = true;
  const replyListeners = win.webContents.ipc.listeners.get("desktop:close-request-reply") ?? [];
  assert.equal(replyListeners.length, 1);
  replyListeners[0]!({ sender: win.webContents, senderFrame: { url: hubUrl, detached: false } }, 3, false);
  replyListeners[0]!({ sender: win.webContents, senderFrame: { url: "https://evil.example/", detached: false } }, 4, false);
  assert.deepEqual(events, ["reply:1:true"]);

  // Background switch and main-frame navigation cancel without closing the host window.
  win.emit("desktop-background");
  win.webContents.emit("did-start-navigation", { url: `${hubUrl}other`, isMainFrame: true, isSameDocument: false });
  assert.deepEqual(events, ["reply:1:true", "cancel:false", "cancel:false"]);

  // Renderer crash cancels with fallbackClose=true so Cmd+W still closes the window.
  events.length = 0;
  win.webContents.emit("render-process-gone", {}, { reason: "crashed", exitCode: 1 });
  assert.equal(events[0], "cancel:true");

  cleanup();
});

test("port tunnel IPC validates input, requires the foreground Hub frame, and cleans up on navigation and quit", async (t) => {
  const { state, installDesktopIPC, DesktopNotifications } = await loadIPCWithStubs(t);
  const hubUrl = "https://hub.example/";
  const win = createFakeWindow(hubUrl);
  const opened: unknown[] = [];
  const closed: unknown[] = [];
  const closedIfUnused: unknown[] = [];
  let closeAllCalls = 0;
  let foreground = true;
  const portTunnel = {
    open: async (value: unknown) => {
      opened.push(value);
      return { ok: true as const, localPort: 43210, reused: false };
    },
    close: (value: unknown) => { closed.push(value); },
    closeIfUnused: (value: unknown) => { closedIfUnused.push(value); },
    closeAll: () => { closeAllCalls += 1; },
  };
  const cleanup = installDesktopIPC(win as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    foreground: () => foreground,
    portTunnel,
  });

  assert.deepEqual(await invoke(state, win, "desktop:port-tunnel-open", { machineId: "m1", port: 5173 }), { ok: true, localPort: 43210, reused: false });
  assert.deepEqual(opened, [{ machineId: "m1", port: 5173 }]);
  assert.deepEqual(await invoke(state, win, "desktop:port-tunnel-open", { machineId: "m1", port: 0 }), { ok: false, reason: "invalid" });
  assert.deepEqual(await invoke(state, win, "desktop:port-tunnel-open", { machineId: "m1", port: 5173, url: "https://example.com/secret" }), { ok: false, reason: "invalid" });
  assert.equal(opened.length, 1);

  const handler = win.webContents.ipc.handlers.get("desktop:port-tunnel-open")!;
  const other = createFakeWindow(hubUrl);
  assert.deepEqual(
    await handler({ sender: other.webContents, senderFrame: other.webContents.mainFrame }, { machineId: "m1", port: 5173 }),
    { ok: false, reason: "denied" },
  );
  assert.deepEqual(
    await handler({ sender: win.webContents, senderFrame: { url: "https://evil.example/", detached: false } }, { machineId: "m1", port: 5173 }),
    { ok: false, reason: "denied" },
  );

  // Background Hub views may not create listeners.
  foreground = false;
  assert.deepEqual(await invoke(state, win, "desktop:port-tunnel-open", { machineId: "m1", port: 5173 }), { ok: false, reason: "denied" });
  foreground = true;

  await invoke(state, win, "desktop:port-tunnel-close", { machineId: "m1", port: 5173 });
  assert.deepEqual(closed, [{ machineId: "m1", port: 5173 }]);
  await invoke(state, win, "desktop:port-tunnel-close", { machineId: "m1", port: 0 });
  await invoke(state, win, "desktop:port-tunnel-close", "bad");
  assert.equal(closed.length, 1);

  const closeIfUnusedHandler = win.webContents.ipc.handlers.get("desktop:port-tunnel-close-if-unused")!;
  await invoke(state, win, "desktop:port-tunnel-close-if-unused", { machineId: "m1", port: 5173 });
  assert.deepEqual(closedIfUnused, [{ machineId: "m1", port: 5173 }]);
  await invoke(state, win, "desktop:port-tunnel-close-if-unused", { machineId: "m1", port: 0 });
  await invoke(state, win, "desktop:port-tunnel-close-if-unused", { machineId: "m1", port: 5173, url: "https://example.com/secret" });
  await invoke(state, win, "desktop:port-tunnel-close-if-unused", "bad");
  closeIfUnusedHandler({ sender: other.webContents, senderFrame: other.webContents.mainFrame }, { machineId: "m1", port: 5173 });
  assert.equal(closedIfUnused.length, 1);

  win.webContents.emit("did-start-navigation", { url: `${hubUrl}other`, isMainFrame: true, isSameDocument: false });
  assert.equal(closeAllCalls, 1, "main-frame navigation must release every tunnel");
  state.app.emit("before-quit", { defaultPrevented: false });
  assert.equal(closeAllCalls, 2, "app quit must release every tunnel");
  await invoke(state, win, "desktop:hub-sign-in-forget", "jd_previous_session_token");
  assert.equal(closeAllCalls, 3, "forgetting a hub sign-in must release every tunnel");
  cleanup();
  assert.equal(win.webContents.ipc.handlers.has("desktop:port-tunnel-open"), false);
  assert.equal(win.webContents.ipc.handlers.has("desktop:port-tunnel-close"), false);
  assert.equal(win.webContents.ipc.handlers.has("desktop:port-tunnel-close-if-unused"), false);

  // A shell without the service fails closed as unavailable.
  const bare = createFakeWindow(hubUrl);
  const cleanupBare = installDesktopIPC(bare as unknown as BrowserWindow, {
    ...makeDeps(hubUrl, new DesktopNotifications(() => {})),
    foreground: () => true,
  });
  assert.deepEqual(await invoke(state, bare, "desktop:port-tunnel-open", { machineId: "m1", port: 5173 }), { ok: false, reason: "unavailable" });
  cleanupBare();
});
