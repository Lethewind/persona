import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { readFile } from "node:fs/promises";
import { registerHooks } from "node:module";
import { join } from "node:path";
import test from "node:test";
import type { BrowserWindow, OnBeforeRequestListenerDetails, Session, WebContents, WebContentsView } from "electron";
import type { DesktopHtmlSandboxEvent } from "../../spec/desktop-bridge.js";
import {
  HTML_SANDBOX_FRAME_MARKER,
  HTML_SANDBOX_MAX_VIEWS,
  HTML_SANDBOX_MODE,
  HTML_SANDBOX_PARTITION,
  allowDetachedSandboxRequest,
  allowHubSessionRequest,
  encodeDetachedHtmlDataURL,
  isAboutSrcdocURL,
  isAllowedBridgeOpenURL,
  isAllowedInlineDataSubresource,
  isSandboxedFrame,
  isSandboxedSessionRequest,
  isSandboxedWindowOpen,
  prepareDetachedHtmlDocument,
  shouldBlockFrameNavigation,
  unverifiedHtmlSandboxStatus,
  verifyHtmlSandboxPolicies,
} from "../src/html-sandbox-policy.js";
import type { FrameLike } from "../src/html-sandbox-policy.js";
import { PageRoutes } from "../src/page-routes.js";
import { parseHubAddress } from "../src/urls.js";

const STUB_KEY = "__personaDesktopHtmlSandboxStub";
let stubSeq = 0;

const VALID_PIN = {
  origin: "https://hub.example:18662",
  fp: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
};

interface FakeSession {
  readonly persistent: boolean;
  onBeforeRequestHandler: ((details: OnBeforeRequestListenerDetails, cb: (resp: { cancel?: boolean }) => void) => void) | null;
  permissionRequestHandler: ((...args: unknown[]) => void) | null;
  permissionCheckHandler: ((...args: unknown[]) => boolean) | null;
  displayMediaHandler: ((...args: unknown[]) => void) | null;
  certVerifyHandler: ((...args: unknown[]) => void) | null;
  isPersistent(): boolean;
  readonly webRequest: {
    onBeforeRequest(handler: FakeSession["onBeforeRequestHandler"]): void;
  };
  setPermissionRequestHandler(handler: FakeSession["permissionRequestHandler"]): void;
  setPermissionCheckHandler(handler: FakeSession["permissionCheckHandler"]): void;
  setDisplayMediaRequestHandler(handler: FakeSession["displayMediaHandler"]): void;
  setCertificateVerifyProc(handler: FakeSession["certVerifyHandler"]): void;
}

function createFakeSession(persistent: boolean): FakeSession {
  const ses: FakeSession = {
    persistent,
    onBeforeRequestHandler: null,
    permissionRequestHandler: null,
    permissionCheckHandler: null,
    displayMediaHandler: null,
    certVerifyHandler: null,
    isPersistent() { return ses.persistent; },
    webRequest: {
      onBeforeRequest(handler) { ses.onBeforeRequestHandler = handler; },
    },
    setPermissionRequestHandler(handler) { ses.permissionRequestHandler = handler; },
    setPermissionCheckHandler(handler) { ses.permissionCheckHandler = handler; },
    setDisplayMediaRequestHandler(handler) { ses.displayMediaHandler = handler; },
    setCertificateVerifyProc(handler) { ses.certVerifyHandler = handler; },
  };
  return ses;
}

function queryBeforeRequest(ses: FakeSession, details: Partial<OnBeforeRequestListenerDetails> & { url: string }): boolean {
  assert.ok(ses.onBeforeRequestHandler, "expected webRequest.onBeforeRequest handler to be installed");
  let cancelled: boolean | undefined;
  ses.onBeforeRequestHandler(details as OnBeforeRequestListenerDetails, resp => {
    cancelled = resp.cancel === true;
  });
  assert.equal(typeof cancelled, "boolean", "callback must be invoked synchronously");
  return !cancelled;
}

interface FakeDetachedContents extends EventEmitter {
  readonly mainFrame: { url: string };
  windowOpenHandler: ((details: unknown) => { action: string }) | null;
  readonly loadedURLs: string[];
  destroyed: boolean;
  failNextLoad: boolean;
  setWindowOpenHandler(handler: (details: unknown) => { action: string }): void;
  getURL(): string;
  loadURL(url: string): Promise<void>;
  isDestroyed(): boolean;
  close(): void;
}

interface FakeDetachedView {
  readonly webPreferences: Electron.WebPreferences;
  readonly webContents: FakeDetachedContents;
  bounds: { x: number; y: number; width: number; height: number } | undefined;
  backgroundColor: string | undefined;
  visible: boolean;
  setBounds(bounds: { x: number; y: number; width: number; height: number }): void;
  setBackgroundColor(color: string): void;
  setVisible(visible: boolean): void;
}

function createFakeDetachedView(webPreferences: Electron.WebPreferences, detachedSession: FakeSession): FakeDetachedView {
  const mainFrame = { url: "about:blank" };
  const loadedURLs: string[] = [];
  const webContents = Object.assign(new EventEmitter(), {
    mainFrame,
    windowOpenHandler: null as ((details: unknown) => { action: string }) | null,
    loadedURLs,
    destroyed: false,
    failNextLoad: false,
    setWindowOpenHandler(handler: (details: unknown) => { action: string }) {
      webContents.windowOpenHandler = handler;
    },
    getURL() { return mainFrame.url; },
    async loadURL(url: string) {
      if (webContents.failNextLoad) {
        webContents.failNextLoad = false;
        throw new Error("ERR_FAILED");
      }
      // Exercise the real will-frame-navigate and detached session onBeforeRequest guards.
      let navPrevented = false;
      webContents.emit("will-frame-navigate", {
        url,
        isMainFrame: true,
        frame: mainFrame,
        initiator: null,
        preventDefault() { navPrevented = true; },
      });
      if (navPrevented) throw new Error("ERR_ABORTED");
      const allowed = queryBeforeRequest(detachedSession, { url, resourceType: "mainFrame" });
      if (!allowed) throw new Error("ERR_BLOCKED_BY_CLIENT");
      mainFrame.url = url;
      loadedURLs.push(url);
    },
    isDestroyed() { return webContents.destroyed; },
    close() { webContents.destroyed = true; },
  });
  const view: FakeDetachedView = {
    webPreferences,
    webContents,
    bounds: undefined,
    backgroundColor: undefined,
    visible: true,
    setBounds(bounds) { view.bounds = bounds; },
    setBackgroundColor(color) { view.backgroundColor = color; },
    setVisible(visible) { view.visible = visible; },
  };
  return view;
}

function createFakeMainWindow(hubUrl: string, hubSession: FakeSession) {
  const mainFrame = { parent: null, url: hubUrl, origin: new URL(hubUrl).origin, frameTreeNodeId: 1 };
  const sent: Array<{ channel: string; payload: unknown }> = [];
  const childViews: FakeDetachedView[] = [];
  const webContents = Object.assign(new EventEmitter(), {
    mainFrame,
    session: hubSession,
    sent,
    isDestroyed: () => false,
    getURL: () => mainFrame.url,
    send(channel: string, payload: unknown) { sent.push({ channel, payload }); },
  });
  const win = Object.assign(new EventEmitter(), {
    webContents,
    contentView: {
      childViews,
      addChildView(view: FakeDetachedView) {
        if (!childViews.includes(view)) childViews.push(view);
      },
      removeChildView(view: FakeDetachedView) {
        const idx = childViews.indexOf(view);
        if (idx >= 0) childViews.splice(idx, 1);
      },
    },
    destroyed: false,
    isDestroyed() { return win.destroyed; },
  });
  return win;
}

async function loadSandboxWithStubs(t: test.TestContext) {
  const listeners = new Map<string, Array<(event: unknown, ...args: unknown[]) => void>>();
  const handlers = new Map<string, (event: unknown, ...args: unknown[]) => unknown>();
  const app = Object.assign(new EventEmitter(), {
    getAppPath: () => "/fake/app",
    getLoginItemSettings: () => ({ openAtLogin: false, status: "not-registered" }),
    setLoginItemSettings: () => {},
    setBadgeCount: () => true,
    dock: { setBadge: () => {} },
  });
  const ipcMain = {
    listeners,
    handlers,
    on(channel: string, fn: (event: unknown, ...args: unknown[]) => void) {
      const list = listeners.get(channel) ?? [];
      list.push(fn);
      listeners.set(channel, list);
    },
    removeListener(channel: string, fn: (event: unknown, ...args: unknown[]) => void) {
      const list = listeners.get(channel);
      if (!list) return;
      const next = list.filter(item => item !== fn);
      if (next.length === 0) listeners.delete(channel);
      else listeners.set(channel, next);
    },
    removeAllListeners(channel: string) { listeners.delete(channel); },
    handle(channel: string, fn: (event: unknown, ...args: unknown[]) => unknown) { handlers.set(channel, fn); },
    removeHandler(channel: string) { handlers.delete(channel); },
    emit(channel: string, event: unknown, ...args: unknown[]) {
      for (const fn of listeners.get(channel) ?? []) fn(event, ...args);
    },
  };
  const partitions = new Map<string, FakeSession>();
  const session = {
    fromPartition(name: string) {
      let ses = partitions.get(name);
      if (!ses) {
        ses = createFakeSession(name.startsWith("persist:"));
        partitions.set(name, ses);
      }
      return ses;
    },
  };
  class FakeNotification extends EventEmitter {
    static isSupported() { return true; }
    show() {}
    close() {}
  }

  (globalThis as Record<string, unknown>)[STUB_KEY] = { app, ipcMain, session, Notification: FakeNotification };
  const caseId = ++stubSeq;
  const electronUrl = `virtual:electron-html-sandbox?case=${caseId}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: electronUrl, shortCircuit: true };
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
export const session = s.session;
export const Notification = s.Notification;
export const nativeImage = { createFromDataURL: () => ({}) };
export class WebContentsView {}`,
        };
      }
      return nextLoad(url, context);
    },
  });
  t.after(() => {
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[STUB_KEY];
  });

  const sandboxMod = await import(`../src/html-sandbox.js?case=${caseId}`) as typeof import("../src/html-sandbox.js");
  const ipcMod = await import(`../src/ipc.js?case=${caseId}`) as typeof import("../src/ipc.js");
  return { app, ipcMain, session, partitions, HtmlSandboxController: sandboxMod.HtmlSandboxController, installDesktopIPC: ipcMod.installDesktopIPC, DesktopNotifications: ipcMod.DesktopNotifications };
}

test("pure inline frame classification identifies srcdoc, marker, opaque origin, tracked IDs and descendants without touching mainFrame", () => {
  const main: FrameLike = { parent: null, url: "https://hub.example/", name: "", origin: "https://hub.example", frameTreeNodeId: 1 };
  const srcdoc: FrameLike = { parent: main, url: "about:srcdoc", name: "", origin: "null", frameTreeNodeId: 2 };
  const marked: FrameLike = { parent: main, url: "about:blank", name: `${HTML_SANDBOX_FRAME_MARKER}card-1`, origin: "https://hub.example", frameTreeNodeId: 3 };
  const opaque: FrameLike = { parent: main, url: "about:blank", name: "", origin: "null", frameTreeNodeId: 4 };
  const tracked: FrameLike = { parent: main, url: "about:blank", name: "", origin: "https://hub.example", frameTreeNodeId: 5 };
  const nested: FrameLike = { parent: srcdoc, url: "https://attacker.invalid/", name: "nested", origin: "https://attacker.invalid", frameTreeNodeId: 6 };
  const normalSub: FrameLike = { parent: main, url: "https://hub.example/embed", name: "regular", origin: "https://hub.example", frameTreeNodeId: 7 };

  assert.equal(isAboutSrcdocURL("about:srcdoc"), true);
  assert.equal(isAboutSrcdocURL("ABOUT:SRCDOC#section"), true);
  assert.equal(isAboutSrcdocURL("about:srcdoc?x=1"), true);
  assert.equal(isAboutSrcdocURL("about:blank"), false);

  assert.equal(isSandboxedFrame(main), false, "main frame must never be classified as sandboxed");
  assert.equal(isSandboxedFrame(srcdoc), true);
  assert.equal(isSandboxedFrame(marked), true);
  assert.equal(isSandboxedFrame(opaque), true);
  assert.equal(isSandboxedFrame(tracked, new Set([5])), true);
  assert.equal(isSandboxedFrame(nested), true, "descendant of sandboxed frame must stay classified as sandboxed");
  assert.equal(isSandboxedFrame(normalSub), false);
});

test("an inline extension Web bundle is isolated from the first navigation through a frame rename", () => {
  const main: FrameLike = { parent: null, url: "https://hub.example/" };
  const frame = { parent: main, name: "persona-html-sandbox:web-bundle", url: "about:blank" };
  assert.equal(isSandboxedFrame(frame), true);
  assert.equal(shouldBlockFrameNavigation({ isMainFrame: false, frame, initiator: main, url: "about:srcdoc" }), false);
  assert.equal(allowHubSessionRequest({ frame, resourceType: "subFrame", url: "about:srcdoc" }, undefined), true);
  assert.equal(isSandboxedWindowOpen({ frameName: frame.name }), true);
  frame.url = "about:srcdoc";
  frame.name = "";
  for (const url of ["https://example.com/", "file:///example", "wss://example.com/"]) {
    assert.equal(allowHubSessionRequest({ frame, resourceType: "xhr", url }, undefined), false);
    assert.equal(shouldBlockFrameNavigation({ isMainFrame: false, frame, initiator: frame, url }), true);
  }
});

test("only the opaque Web bundle frame can load its local module blobs as scripts", () => {
  const main = { parent: null, url: "https://hub.example/" };
  const frame = { parent: main, name: "persona-html-sandbox:web-bundle", url: "about:srcdoc", origin: "null" };
  const id = "f0d92244-68be-4700-9b0e-ac37dc06d8cc";
  const request = { frame, resourceType: "script", url: `blob:null/${id}`, initiatorOrigin: "null" };
  for (const pin of [undefined, VALID_PIN]) {
    assert.equal(allowHubSessionRequest(request, pin), true);
    for (const url of [
      `blob:https://hub.example/${id}`, `blob:http://example.com/${id}`, "blob:null/invalid", `${request.url}?extra`,
      "data:text/javascript;base64,NDI=", "data:text/html,hello", "https://example.com/", "http://example.com/",
      "ws://example.com/", "wss://example.com/", "ftp://example.com/", "file:///example",
    ]) {
      assert.equal(allowHubSessionRequest({ ...request, url }, pin), false, url);
    }
    for (const resourceType of ["xhr", "webSocket", "image", "font", "mainFrame", "subFrame", "other"]) {
      for (const url of [request.url, "data:text/html,hello", "https://example.com/"]) {
        assert.equal(allowHubSessionRequest({ ...request, resourceType, url }, pin), false, `${resourceType}: ${url}`);
      }
    }
    for (const other of [null, { ...frame, parent: frame }, { ...frame, name: "persona-html-sandbox:card" },
      { ...frame, origin: "https://hub.example" }, { ...frame, url: "about:blank" }]) {
      assert.equal(allowHubSessionRequest({ ...request, frame: other }, pin), false);
    }
  }
  assert.equal(allowDetachedSandboxRequest(request), false);
  assert.equal(shouldBlockFrameNavigation({ ...request, initiator: frame, isMainFrame: false }), true);
});

test("will-frame-navigate policy blocks location escape, meta refresh, nested iframes and top navigation from sandboxed frames", () => {
  const main: FrameLike = { parent: null, url: "https://hub.example/", origin: "https://hub.example", frameTreeNodeId: 1 };
  const sandboxed: FrameLike = { parent: main, url: "about:srcdoc", name: `${HTML_SANDBOX_FRAME_MARKER}1`, origin: "null", frameTreeNodeId: 2 };
  const nested: FrameLike = { parent: sandboxed, url: "about:blank", origin: "null", frameTreeNodeId: 3 };
  const tracked = new Set([2]);

  // Hub loading initial or updated srcdoc is allowed.
  assert.equal(shouldBlockFrameNavigation({ url: "about:srcdoc", isMainFrame: false, frame: sandboxed, initiator: main }, tracked), false);
  assert.equal(shouldBlockFrameNavigation({ url: "about:srcdoc", isMainFrame: false, frame: { parent: main, url: "", name: `${HTML_SANDBOX_FRAME_MARKER}1` }, initiator: null }, tracked), false);

  // Every escape vector from a sandboxed frame is blocked.
  for (const targetURL of [
    "https://attacker.invalid/?leak=secret",
    "http://127.0.0.1:9999/exfil",
    "file:///etc/hosts",
    "data:text/html,<script>alert(1)</script>",
    "blob:null/1234",
    "javascript:alert(1)",
    "about:blank",
  ]) {
    assert.equal(shouldBlockFrameNavigation({ url: targetURL, isMainFrame: false, frame: sandboxed, initiator: sandboxed }, tracked), true, `self-nav to ${targetURL}`);
    assert.equal(shouldBlockFrameNavigation({ url: targetURL, isMainFrame: false, frame: sandboxed, initiator: null }, tracked), true, `meta-refresh to ${targetURL}`);
  }

  // Sandboxed frame attempting to navigate mainFrame or a nested iframe is blocked.
  assert.equal(shouldBlockFrameNavigation({ url: "https://attacker.invalid/", isMainFrame: true, frame: main, initiator: sandboxed }, tracked), true);
  assert.equal(shouldBlockFrameNavigation({ url: "https://attacker.invalid/nested", isMainFrame: false, frame: nested, initiator: sandboxed }, tracked), true);
  assert.equal(shouldBlockFrameNavigation({ url: "about:srcdoc", isMainFrame: false, frame: nested, initiator: sandboxed }, tracked), true);

  // Regular main-frame navigation initiated by the hub stays allowed (handled by existing will-navigate).
  assert.equal(shouldBlockFrameNavigation({ url: "https://hub.example/inbox", isMainFrame: true, frame: main, initiator: main }, tracked), false);
});

test("unified hubSession onBeforeRequest blocks all sandbox egress across schemes while preserving hubPartition SPKI pinning", () => {
  const main: FrameLike = { parent: null, url: "https://hub.example:18662/", origin: "https://hub.example:18662", frameTreeNodeId: 1 };
  const sandboxed: FrameLike = { parent: main, url: "about:srcdoc", name: `${HTML_SANDBOX_FRAME_MARKER}1`, origin: "null", frameTreeNodeId: 2 };
  const tracked = new Set([2]);

  for (const egressURL of [
    "https://hub.example:18662/api/v1/auth",
    "https://attacker.invalid/fetch",
    "http://127.0.0.1:8080/xhr",
    "ws://127.0.0.1:8080/ws",
    "wss://hub.example:18662/ws",
    "file:///etc/passwd",
    "ftp://attacker.invalid/x",
    "blob:null/worker-script",
    "data:text/html;base64,PGh0bWw+",
    "data:text/javascript;base64,YWxlcnQoMSk=",
    "data:image/svg+xml;base64,PHN2Zy8+",
  ]) {
    assert.equal(
      allowHubSessionRequest({ url: egressURL, resourceType: "xhr", frame: sandboxed, initiatorOrigin: "null" }, VALID_PIN, tracked),
      false,
      `pinned session must block sandboxed egress to ${egressURL}`,
    );
    assert.equal(
      allowHubSessionRequest({ url: egressURL, resourceType: "xhr", frame: sandboxed, initiatorOrigin: "null" }, undefined, tracked),
      false,
      `unpinned session must block sandboxed egress to ${egressURL}`,
    );
    assert.equal(
      allowHubSessionRequest({ url: egressURL, resourceType: "webSocket", frame: null, initiatorOrigin: "null" }, undefined, tracked),
      false,
      `opaque initiatorOrigin with null frame must block ${egressURL}`,
    );
  }

  // Non-network inline data image/font and initial srcdoc remain permitted for sandboxed subframes.
  assert.equal(allowHubSessionRequest({ url: "about:srcdoc", resourceType: "subFrame", frame: sandboxed }, VALID_PIN, tracked), true);
  assert.equal(allowHubSessionRequest({ url: "data:image/png;base64,iVBORw0KGgo=", resourceType: "image", frame: sandboxed, initiatorOrigin: "null" }, VALID_PIN, tracked), true);
  assert.equal(allowHubSessionRequest({ url: "data:font/woff2;base64,d09GMg==", resourceType: "font", frame: sandboxed, initiatorOrigin: "null" }, VALID_PIN, tracked), true);
  assert.equal(isAllowedInlineDataSubresource("data:image/png;base64,AAAA", "script"), false);

  // Non-sandboxed hub requests keep existing SPKI pinning intact.
  assert.equal(allowHubSessionRequest({ url: "https://hub.example:18662/api/v1/chat", resourceType: "xhr", frame: main, initiatorOrigin: "https://hub.example:18662" }, VALID_PIN, tracked), true);
  assert.equal(allowHubSessionRequest({ url: "wss://hub.example:18662/ws", resourceType: "webSocket", frame: main, initiatorOrigin: "https://hub.example:18662" }, VALID_PIN, tracked), true);
  assert.equal(allowHubSessionRequest({ url: "https://hub.example:8443/wrong-port", resourceType: "xhr", frame: main, initiatorOrigin: "https://hub.example:18662" }, VALID_PIN, tracked), false);
  assert.equal(allowHubSessionRequest({ url: "http://hub.example:18662/downgrade", resourceType: "xhr", frame: main, initiatorOrigin: "https://hub.example:18662" }, VALID_PIN, tracked), false);
  assert.equal(isSandboxedSessionRequest({ url: "https://hub.example:18662/api", frame: main, initiatorOrigin: "https://hub.example:18662" }, tracked), false);
});

test("detached sandbox request policy enforces one-shot authorized data:text/html and cancels every network/file URL", () => {
  const docURL = encodeDetachedHtmlDataURL("<p>Hello Tier 1</p>");
  assert.match(prepareDetachedHtmlDocument("<p>hi</p>"), /Content-Security-Policy/);

  let remaining = 1;
  const consume = (url: string) => {
    if (url === docURL && remaining > 0) {
      remaining--;
      return true;
    }
    return false;
  };

  assert.equal(allowDetachedSandboxRequest({ url: "about:blank", resourceType: "mainFrame" }, consume), true);
  assert.equal(allowDetachedSandboxRequest({ url: docURL, resourceType: "mainFrame" }, consume), true, "first load consumes one-shot token");
  assert.equal(allowDetachedSandboxRequest({ url: docURL, resourceType: "mainFrame" }, consume), false, "second load cannot replay one-shot token");
  assert.equal(allowDetachedSandboxRequest({ url: "data:text/html;charset=utf-8;base64,PGh0bWw+", resourceType: "mainFrame" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "https://attacker.invalid/leak", resourceType: "xhr" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "http://127.0.0.1:8080/leak", resourceType: "image" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "ws://127.0.0.1:8080/ws", resourceType: "webSocket" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "file:///etc/hosts", resourceType: "mainFrame" }, consume), false);
  assert.equal(allowDetachedSandboxRequest({ url: "data:image/webp;base64,UklGRg==", resourceType: "image" }, consume), true);
});

test("window.open and bridge open URL helpers reject unsafe schemes and sandboxed referrers", () => {
  assert.equal(isSandboxedWindowOpen({ referrer: { url: "about:srcdoc" } }), true);
  assert.equal(isSandboxedWindowOpen({ frameName: `${HTML_SANDBOX_FRAME_MARKER}x` }), true);
  assert.equal(isSandboxedWindowOpen({ referrer: { url: "https://hub.example/" }, frameName: "" }), false);

  assert.equal(isAllowedBridgeOpenURL("https://example.com/docs"), true);
  assert.equal(isAllowedBridgeOpenURL("persona://open/s/m1/s1"), true);
  assert.equal(isAllowedBridgeOpenURL("http://example.com/insecure"), false);
  assert.equal(isAllowedBridgeOpenURL("javascript:alert(1)"), false);
  assert.equal(isAllowedBridgeOpenURL("file:///etc/hosts"), false);
  assert.equal(isAllowedBridgeOpenURL("https://user:pass@example.com/"), false);
  assert.equal(verifyHtmlSandboxPolicies(), true);
});

test("HtmlSandboxController installs guards, preserves SPKI pin across updates, manages detached views and forwards bridge events", async t => {
  const { ipcMain, session, HtmlSandboxController, installDesktopIPC, DesktopNotifications } = await loadSandboxWithStubs(t);
  const hubURL = "https://hub.example:18662/";
  const hubSession = createFakeSession(true);
  const detachedSession = session.fromPartition(HTML_SANDBOX_PARTITION);
  assert.equal(detachedSession.isPersistent(), false, "detached partition must be memory-only (non-persistent)");

  const win = createFakeMainWindow(hubURL, hubSession);
  const createdViews: FakeDetachedView[] = [];
  const emitted: DesktopHtmlSandboxEvent[] = [];

  const controller = new HtmlSandboxController(win as unknown as BrowserWindow, {
    getPin: () => VALID_PIN,
    onEvent: event => { emitted.push(event); },
    getDetachedSession: () => detachedSession as unknown as Session,
    createView: prefs => {
      const view = createFakeDetachedView(prefs, detachedSession);
      createdViews.push(view);
      return view as unknown as WebContentsView;
    },
    ipc: ipcMain as unknown as typeof import("electron").ipcMain,
  });

  const status = controller.install();
  assert.deepEqual(status, {
    mode: HTML_SANDBOX_MODE,
    verified: true,
    frameMarker: HTML_SANDBOX_FRAME_MARKER,
    partition: HTML_SANDBOX_PARTITION,
  });

  // Clearing SPKI pin via applySessionPin(undefined) must NEVER drop the sandbox onBeforeRequest guard.
  controller.applySessionPin(undefined);
  assert.equal(controller.status().verified, true);
  assert.equal(
    queryBeforeRequest(hubSession, {
      url: "https://attacker.invalid/leak",
      resourceType: "xhr",
      initiatorOrigin: "null",
    }),
    false,
    "unpinned hub session must still cancel sandbox egress",
  );
  // Re-applying SPKI pin keeps BOTH pin checks and sandbox checks active.
  controller.applySessionPin(VALID_PIN);
  assert.equal(queryBeforeRequest(hubSession, { url: "https://hub.example:8443/wrong-port", resourceType: "xhr", frame: win.webContents.mainFrame as unknown as Electron.WebFrameMain }), false);
  assert.equal(queryBeforeRequest(hubSession, { url: "https://hub.example:18662/ok", resourceType: "xhr", frame: win.webContents.mainFrame as unknown as Electron.WebFrameMain }), true);

  // Wire production IPC and open a detached side_panel view.
  const hub = parseHubAddress(hubURL);
  const cleanupIPC = installDesktopIPC(win as unknown as BrowserWindow, {
    hub: () => hub,
    notifications: new DesktopNotifications(() => {}),
    presence: () => ({ active: true, notifies: true }),
    openLocalSettings: () => {},
    routes: new PageRoutes(() => {}),
    island: { status: () => ({ supported: false, enabled: false }), set: async () => ({ supported: false, enabled: false }), state: () => {} },
    windowChrome: () => ({ unifiedTitlebar: false, fullScreen: false, focused: true }),
    setSurfaceStyle: () => {},
    setThemeSource: () => {},
    live: { set: () => {}, clear: () => {} },
    ring: { ring: () => {}, stop: () => {}, stopAll: () => {} },
    htmlSandbox: controller,
  });

  const statusEvent = { sender: win.webContents, senderFrame: win.webContents.mainFrame, returnValue: undefined as unknown };
  ipcMain.emit("desktop:html-sandbox-status", statusEvent);
  assert.deepEqual(statusEvent.returnValue, status);

  // Subframe calling IPC gets fail-closed unverified status.
  const subframeEvent = { sender: win.webContents, senderFrame: { url: "about:srcdoc" }, returnValue: undefined as unknown };
  ipcMain.emit("desktop:html-sandbox-status", subframeEvent);
  assert.deepEqual(subframeEvent.returnValue, unverifiedHtmlSandboxStatus());

  const openHandler = ipcMain.handlers.get("desktop:html-sandbox-open")!;
  const updateHandler = ipcMain.handlers.get("desktop:html-sandbox-update")!;
  const closeHandler = ipcMain.handlers.get("desktop:html-sandbox-close")!;
  const authEvent = { sender: win.webContents, senderFrame: win.webContents.mainFrame };

  const opened = await openHandler(authEvent, {
    id: "card-1",
    displayMode: "side_panel",
    html: "<h1>Interactive</h1>",
    nonce: "nonce-1",
    bounds: { x: 400, y: 0, width: 420, height: 640 },
    dark: true,
  });
  assert.deepEqual(opened, { ok: true });
  assert.equal(createdViews.length, 1);
  const view = createdViews[0]!;
  assert.equal(view.webPreferences.session, detachedSession);
  assert.equal(view.webPreferences.nodeIntegration, false);
  assert.equal(view.webPreferences.contextIsolation, true);
  assert.equal(view.webPreferences.sandbox, true);
  assert.equal(view.webPreferences.webviewTag, false);
  assert.equal(win.contentView.childViews.length, 1);

  // Detached view denies window.open and renderer-initiated navigations.
  assert.deepEqual(view.webContents.windowOpenHandler?.({ url: "https://attacker.invalid" }), { action: "deny" });
  let navBlocked = false;
  view.webContents.emit("will-navigate", { preventDefault() { navBlocked = true; } });
  assert.equal(navBlocked, true);
  let frameNavBlocked = false;
  view.webContents.emit("will-frame-navigate", {
    url: "https://attacker.invalid",
    isMainFrame: true,
    frame: view.webContents.mainFrame,
    initiator: view.webContents.mainFrame,
    preventDefault() { frameNavBlocked = true; },
  });
  assert.equal(frameNavBlocked, true);

  // Detached bridge forwards valid reply/open/resize and drops invalid URLs & subframe spoofs.
  ipcMain.emit("html-sandbox:bridge", { sender: view.webContents, senderFrame: view.webContents.mainFrame }, { kind: "reply", text: "Choose B" });
  ipcMain.emit("html-sandbox:bridge", { sender: view.webContents, senderFrame: view.webContents.mainFrame }, { kind: "open", url: "https://example.com/ok" });
  ipcMain.emit("html-sandbox:bridge", { sender: view.webContents, senderFrame: view.webContents.mainFrame }, { kind: "open", url: "javascript:alert(1)" });
  ipcMain.emit("html-sandbox:bridge", { sender: view.webContents, senderFrame: view.webContents.mainFrame }, { kind: "resize", height: 512.4 });
  ipcMain.emit("html-sandbox:bridge", { sender: view.webContents, senderFrame: { url: "about:srcdoc" } }, { kind: "reply", text: "spoofed-subframe" });
  assert.deepEqual(emitted, [
    { id: "card-1", nonce: "nonce-1", kind: "reply", text: "Choose B" },
    { id: "card-1", nonce: "nonce-1", kind: "open", url: "https://example.com/ok" },
    { id: "card-1", nonce: "nonce-1", kind: "resize", height: 512 },
  ]);

  // Update bounds & switch to fullscreen.
  const updated = await updateHandler(authEvent, {
    id: "card-1",
    displayMode: "fullscreen",
    bounds: { x: 0, y: 0, width: 1200, height: 800 },
    visible: true,
    html: "<h1>Updated</h1>",
  });
  assert.deepEqual(updated, { ok: true });
  assert.deepEqual(view.bounds, { x: 0, y: 0, width: 1200, height: 800 });

  // Enforce max concurrent detached views cap.
  for (let i = 2; i <= HTML_SANDBOX_MAX_VIEWS; i++) {
    assert.deepEqual(
      await openHandler(authEvent, { id: `card-${i}`, displayMode: "side_panel", html: "<p>ok</p>", nonce: `n-${i}`, bounds: { x: 0, y: 0, width: 200, height: 200 } }),
      { ok: true },
    );
  }
  assert.deepEqual(
    await openHandler(authEvent, { id: "card-overflow", displayMode: "side_panel", html: "<p>too many</p>", nonce: "n-x", bounds: { x: 0, y: 0, width: 200, height: 200 } }),
    { ok: false, error: "max_views_reached" },
  );

  // Crash event tears down the crashed view and emits crashed.
  const view2 = createdViews[1]!;
  view2.webContents.emit("render-process-gone", {}, { reason: "oom" });
  assert.equal(view2.webContents.destroyed, true);
  assert.deepEqual(emitted.at(-1), { id: "card-2", nonce: "n-2", kind: "crashed", reason: "oom" });

  // Explicit close emits closed and removes child view.
  await closeHandler(authEvent, "card-1");
  assert.equal(view.webContents.destroyed, true);
  assert.deepEqual(emitted.at(-1), { id: "card-1", nonce: "nonce-1", kind: "closed" });

  // Main-frame navigation away closes all remaining detached views.
  win.webContents.emit("did-start-navigation", {}, hubURL, false, true);
  assert.equal(win.contentView.childViews.length, 0);

  cleanupIPC();
  controller.dispose();
  assert.equal(controller.status().verified, false);
});

test("fail-closed fallback reports verified: false when guard installation or verification fails", async t => {
  const { ipcMain, HtmlSandboxController } = await loadSandboxWithStubs(t);
  const hubURL = "https://hub.example/";
  const hubSession = createFakeSession(true);

  // Case 1: detached session is mistakenly persistent -> fails verification.
  const persistentBadSession = createFakeSession(true);
  const win1 = createFakeMainWindow(hubURL, hubSession);
  const c1 = new HtmlSandboxController(win1 as unknown as BrowserWindow, {
    getDetachedSession: () => persistentBadSession as unknown as Session,
    ipc: ipcMain as unknown as typeof import("electron").ipcMain,
  });
  assert.equal(c1.install().verified, false);
  assert.deepEqual(await c1.openDetached({ id: "c1", displayMode: "side_panel", html: "<p>x</p>", nonce: "n", bounds: { x: 0, y: 0, width: 100, height: 100 } }), {
    ok: false,
    error: "sandbox_unverified",
  });
  c1.dispose();

  // Case 2: detached session accidentally aliases hubSession -> fails verification.
  const win2 = createFakeMainWindow(hubURL, hubSession);
  const c2 = new HtmlSandboxController(win2 as unknown as BrowserWindow, {
    getDetachedSession: () => hubSession as unknown as Session,
    ipc: ipcMain as unknown as typeof import("electron").ipcMain,
  });
  assert.equal(c2.install().verified, false);
  c2.dispose();

  // Case 3: verifier fails -> verified: false and detached updates refuse.
  const goodMemSession = createFakeSession(false);
  const win3 = createFakeMainWindow(hubURL, hubSession);
  const c3 = new HtmlSandboxController(win3 as unknown as BrowserWindow, {
    getDetachedSession: () => goodMemSession as unknown as Session,
    verifyOverride: () => false,
    ipc: ipcMain as unknown as typeof import("electron").ipcMain,
  });
  const s3 = c3.install();
  assert.equal(s3.mode, HTML_SANDBOX_MODE);
  assert.equal(s3.verified, false);
  assert.deepEqual(await c3.updateDetached({ id: "c1", visible: false }), { ok: false, error: "sandbox_unverified" });
  c3.dispose();

  // Case 4: blocked escape ERR_ABORTED after dataURL commit keeps view alive, whereas genuine load failure tears it down.
  const win4 = createFakeMainWindow(hubURL, hubSession);
  const mem4 = createFakeSession(false);
  let mode4: "escape-abort" | "real-fail" = "escape-abort";
  const c4 = new HtmlSandboxController(win4 as unknown as BrowserWindow, {
    getDetachedSession: () => mem4 as unknown as Session,
    createView: prefs => {
      const view = createFakeDetachedView(prefs, mem4);
      const origLoad = view.webContents.loadURL.bind(view.webContents);
      view.webContents.loadURL = async (url: string) => {
        if (mode4 === "escape-abort") {
          await origLoad(url);
          throw Object.assign(new Error("ERR_ABORTED (-3) loading 'http://attacker.invalid/'"), { code: "ERR_ABORTED" });
        }
        throw Object.assign(new Error("ERR_FAILED (-2)"), { code: "ERR_FAILED" });
      };
      return view as unknown as WebContentsView;
    },
    ipc: ipcMain as unknown as typeof import("electron").ipcMain,
  });
  assert.equal(c4.install().verified, true);
  assert.deepEqual(
    await c4.openDetached({ id: "escaped", displayMode: "side_panel", html: "<p>ok</p>", nonce: "n1", bounds: { x: 0, y: 0, width: 300, height: 300 } }),
    { ok: true },
  );
  assert.equal(win4.contentView.childViews.length, 1);
  mode4 = "real-fail";
  assert.deepEqual(
    await c4.openDetached({ id: "broken", displayMode: "side_panel", html: "<p>fail</p>", nonce: "n2", bounds: { x: 0, y: 0, width: 300, height: 300 } }),
    { ok: false, error: "load_failed" },
  );
  assert.equal(win4.contentView.childViews.length, 1, "failed load must not leave an orphan child view");
  c4.dispose();
});

test("preload.cts gates htmlSandbox strictly on verified === true and main.ts wires HtmlSandboxController with applySessionPin", async () => {
  const preload = await readFile(join(import.meta.dirname, "..", "..", "src", "preload.cts"), "utf8");
  assert.match(preload, /ipcRenderer\.sendSync\("desktop:html-sandbox-status"\)/);
  assert.match(preload, /status\.verified !== true/);
  assert.match(preload, /\.\.\.\(htmlSandbox \? \{ htmlSandbox \} : \{\}\)/);

  const main = await readFile(join(import.meta.dirname, "..", "..", "src", "main.ts"), "utf8");
  assert.match(main, /new HtmlSandboxController\(current/);
  assert.match(main, /sandbox\.applySessionPin\(pin\)/);
  assert.match(main, /if \(isSandboxedWindowOpen\(details\)\) return \{ action: "deny" \};/);
  assert.match(main, /htmlSandbox\.dispose\(\)/);
});

test("prepareDetachedHtmlDocument always injects strict CSP into the real head despite permissive meta, comments, attributes, or body tags", () => {
  const hostCspNeedle = `<meta http-equiv="Content-Security-Policy" content="default-src 'none';`;

  // Permissive CSP meta must not suppress host CSP injection (browsers intersect multiple CSP metas).
  const permissive = `<html><head><meta http-equiv="Content-Security-Policy" content="default-src * 'unsafe-eval'"><script>eval('1')</script></head><body>ok</body></html>`;
  const preparedPermissive = prepareDetachedHtmlDocument(permissive);
  assert.ok(
    preparedPermissive.startsWith(`<html><head>${hostCspNeedle}`),
    "host CSP must be injected at the start of <head> even when document has its own CSP meta",
  );

  // Literal text or comment containing http-equiv=content-security-policy must not suppress host CSP.
  const literalText = `<p>http-equiv="content-security-policy"</p>`;
  const preparedLiteral = prepareDetachedHtmlDocument(literalText);
  assert.ok(preparedLiteral.includes(hostCspNeedle), "literal text must not suppress host CSP");

  // Leading HTML comments containing <head> or <html> must not capture CSP injection inside the comment.
  const commentHead = `<!doctype html><!-- <head> --><html><!-- <head> --><head><title>t</title></head><body>x</body></html>`;
  const preparedCommentHead = prepareDetachedHtmlDocument(commentHead);
  assert.ok(
    preparedCommentHead.startsWith(`<!doctype html><!-- <head> --><html><!-- <head> --><head>${hostCspNeedle}`),
    "CSP must be injected after the real <head>, not inside leading comments",
  );

  const commentHtml = `<!-- <html> --><html><body><p>x</p></body></html>`;
  const preparedCommentHtml = prepareDetachedHtmlDocument(commentHtml);
  assert.ok(
    preparedCommentHtml.startsWith(`<!-- <html> --><html><head>${hostCspNeedle}`),
    "CSP must be injected after the real <html>, not inside a leading comment",
  );

  const abruptComment = `<!-- <head> --!><html><head></head></html>`;
  const preparedAbrupt = prepareDetachedHtmlDocument(abruptComment);
  assert.ok(
    preparedAbrupt.startsWith(`<!-- <head> --!><html><head>${hostCspNeedle}`),
    "HTML5 abruptly-closed comment must not capture CSP injection",
  );

  // Quoted '>' and '<head>' inside <html> attributes, plus unquoted HTML5 attribute containing '"'.
  const quotedAttr = `<html data-x="> <head>"><head><p>x</p></head></html>`;
  assert.ok(
    prepareDetachedHtmlDocument(quotedAttr).startsWith(`<html data-x="> <head>"><head>${hostCspNeedle}`),
    "quoted attribute containing '>' and '<head>' must not split the tag or divert CSP",
  );

  const unquotedQuote = `<html a=foo"><head><p>x</p></head><x a=">">`;
  assert.ok(
    prepareDetachedHtmlDocument(unquotedQuote).startsWith(`<html a=foo"><head>${hostCspNeedle}`),
    "quote inside an unquoted HTML5 attribute must not swallow the real closing '>'",
  );

  // A stray <head> inside <body> or after body text must not cause injection inside <body> where CSP is ignored.
  const bodyHead = `<body><script>eval('1')</script><head></head></body>`;
  const preparedBodyHead = prepareDetachedHtmlDocument(bodyHead);
  assert.ok(
    preparedBodyHead.startsWith(`<!doctype html><html><head><meta charset="utf-8">${hostCspNeedle}`),
    "stray <head> inside <body> must fall back to a real wrapping <head>",
  );

  const fragmentWithLaterHead = `<p>hi</p><head></head>`;
  assert.ok(
    prepareDetachedHtmlDocument(fragmentWithLaterHead).startsWith(`<!doctype html><html><head><meta charset="utf-8">${hostCspNeedle}`),
    "later <head> after body fragment must not receive CSP inside body",
  );

  // Leading UTF-8 BOM and DOCTYPE are preserved before real <head>.
  const bomDoc = `\uFEFF<!DOCTYPE html><html lang="en"><head><title>ok</title></head><body>hi</body></html>`;
  assert.ok(
    prepareDetachedHtmlDocument(bomDoc).startsWith(`\uFEFF<!DOCTYPE html><html lang="en"><head>${hostCspNeedle}`),
    "leading BOM + DOCTYPE must still inject CSP into real <head>",
  );

  // Per HTML5 attribute tokenization (§13.2.5.33 -> §13.2.5.40), '/' inside an attribute name
  // switches to self-closing start tag state, so a following '=' begins a new attribute name
  // rather than an attribute value and cannot open a quoted value that swallows the real '>'.
  const headSolidusEquals = `<head a/="><script>eval('1')</script></head><body><!--">`;
  assert.ok(
    prepareDetachedHtmlDocument(headSolidusEquals).startsWith(`<head a/=">${hostCspNeedle}`),
    "solidus before '=\"' in <head> must not skip past '>' into <body>",
  );

  const headSecondAttrSolidus = `<head a="1" b/="><script>eval('1')</script></head><body><!--">`;
  assert.ok(
    prepareDetachedHtmlDocument(headSecondAttrSolidus).startsWith(`<head a="1" b/=">${hostCspNeedle}`),
    "solidus before '=\"' on a later attribute in <head> must close at the real '>'",
  );

  const htmlSolidusEquals = `<html a/="><body><script>eval('1')</script><!--">`;
  assert.ok(
    prepareDetachedHtmlDocument(htmlSolidusEquals).startsWith(`<html a/="><head>${hostCspNeedle}`),
    "solidus before '=\"' in <html> must not skip past '>' into <body>",
  );

  // When a second '=' follows '/=' (attribute name '=', then value delimiter '='), HTML5 DOES
  // enter a quoted attribute value, so '>' inside quotes stays part of the opening tag.
  const headSolidusDoubleEquals = `<head a/==">"><title>t</title></head>`;
  assert.ok(
    prepareDetachedHtmlDocument(headSolidusDoubleEquals).startsWith(`<head a/==">">${hostCspNeedle}`),
    "double '=' after solidus still opens a quoted attribute value per HTML5",
  );
});

test("isSandboxedFrame fails closed beyond 32 nested levels and isAllowedBridgeOpenURL restricts persona: to safe open links", () => {
  const main: FrameLike = { parent: null, url: "https://hub.example/", origin: "https://hub.example", frameTreeNodeId: 1 };
  let current: FrameLike = { parent: main, url: "about:srcdoc", name: `${HTML_SANDBOX_FRAME_MARKER}root`, origin: "null", frameTreeNodeId: 2 };
  for (let i = 0; i < 35; i++) {
    current = { parent: current, url: "https://hub.example/embed", name: `nest-${i}`, origin: "https://hub.example", frameTreeNodeId: 100 + i };
  }
  assert.equal(isSandboxedFrame(current), true, "deeply nested subframe beyond depth 32 must fail closed as sandboxed");
  assert.equal(
    shouldBlockFrameNavigation({ url: "https://attacker.invalid/leak", isMainFrame: false, frame: current, initiator: current }),
    true,
  );
  assert.equal(
    allowHubSessionRequest({ url: "https://attacker.invalid/leak", resourceType: "xhr", frame: current, initiatorOrigin: "https://hub.example" }, undefined),
    false,
  );

  // Bridge open() must allow safe persona://open links and reject pairing or malformed persona: URLs.
  assert.equal(isAllowedBridgeOpenURL("persona://open/s/m1/s1"), true);
  assert.equal(isAllowedBridgeOpenURL("persona://open?route=%2Fpersona"), true);
  assert.equal(isAllowedBridgeOpenURL("persona://pair?url=https%3A%2F%2Fevil.example&token=abc"), false);
  assert.equal(isAllowedBridgeOpenURL("persona://link?url=https%3A%2F%2Fevil.example&code=abc"), false);
  assert.equal(isAllowedBridgeOpenURL("persona://open//evil.example"), false);
  assert.equal(isAllowedBridgeOpenURL("persona://open?route=javascript:alert(1)"), false);
  assert.equal(isAllowedBridgeOpenURL("persona:arbitrary"), false);
});
