import { networkInterfaces } from "node:os";
import { join } from "node:path";
import { BrowserWindow, Menu, app, desktopCapturer, dialog, nativeTheme, net, protocol, screen, shell, powerMonitor, powerSaveBlocker, Notification } from "electron";
import { parseDeepLink, parseHubAddress, inHub, allowHubPermission } from "./urls.js";
import { AdminWindow, keepNavigation, openNewWindowLink } from "./hub-links.js";
import type { HubAddress } from "./urls.js";
import { appPairingURL } from "./pairing.js";
import { parseConnectInput, usesViaPairing, withInitialToken } from "./connect-input.js";
import { classifyConnectError } from "./connect-errors.js";
import {
  HubRouteController,
  HubRoutePreferences,
  buildSavedHubRoute,
  isConnectivityFailureError,
  pairingCandidates,
  parseSavedHubRoute,
  pickRoute,
  probePairing,
  routeCandidates,
} from "./hub-route.js";
import type { SavedHubRoute } from "./hub-route.js";
import { allowPinnedSessionRequest, isValidPin, verifyPinnedCertificate } from "./tls-pin.js";
import type { HubPin } from "./tls-pin.js";
import { HtmlSandboxController, isSandboxedWindowOpen } from "./html-sandbox.js";
import { setBadge } from "./badge.js";
import { installDesktopIPC, DesktopNotifications } from "./ipc.js";
import { installTerminalLocalIPC } from "./terminal-local-ipc.js";
import { applyDesktopThemeSource, parseDesktopThemeSource } from "./theme-source.js";
import { applyMacSurfaceStyle, liquidGlassVibrancy, seedMacSurfaceState } from "./surface-style.js";
import { PageRoutes } from "./page-routes.js";
import { installSetupIPC, installSetupProtocol } from "./setup-ipc.js";
import type { ConnectResponse } from "./setup-ipc.js";
import { SETUP_SCHEME, SETUP_URL } from "./setup-page.js";
import { EntryPreferences, type SavedEntries } from "./entry-preferences.js";
import { JSONStore } from "./store.js";
import { restoreWindow, DEFAULT_WINDOW } from "./window-state.js";
import { WindowZoom } from "./window-zoom.js";
import { closeToTray, installTray } from "./tray.js";
import { openDesktop, trayLabels } from "./tray-menu.js";
import type { DesktopTray } from "./tray.js";
import { desktopLocale, loadStrings, type DesktopStrings } from "./strings.js";
import { appMenuTemplate } from "./app-menu.js";
import { installFileMenu } from "./file-menu.js";
import { updateMenu } from "./update-state.js";
import type { UpdateMenuItem } from "./update-state.js";
import { hubPartition } from "./sessions.js";
import { confirmRouteSession } from "./route-session.js";
import { installSmokeCapture } from "./smoke.js";
import { installAutoUpdate } from "./updater.js";
import { HubWindowLifecycle, installHubBadgeReset } from "./hub-window-lifecycle.js";
import { desktopPresence } from "./presence.js";
import { NotchIsland, installIslandProtocol } from "./island.js";
import { SHORTCUTS, LIVE } from "./shell-actions.js";
import { DesktopLiveState, liveMenu, startsLive } from "./live.js";
import { DesktopRinger } from "./ring.js";
import { grantDisplay, pickScreen, screenSound } from "./display-capture.js";
import type { LiveLabels } from "./live.js";
import type { DesktopLive, DesktopLiveAction } from "../../spec/desktop-bridge.js";
import { ISLAND_SCHEME } from "./island-page.js";

installSmokeCapture();
// Electron takes this registration once, before the app is ready: every scheme of the app's own pages belongs here.
protocol.registerSchemesAsPrivileged([
  { scheme: ISLAND_SCHEME, privileges: { standard: true, secure: true } },
  { scheme: SETUP_SCHEME, privileges: { standard: true, secure: true } },
]);

let mainWindow: BrowserWindow | undefined;
let desktopStrings: DesktopStrings;
let entries: EntryPreferences;
let hub: HubAddress | undefined;
let hubRoute: SavedHubRoute | undefined;
let routeController: HubRouteController | undefined;
let controllerRoute: SavedHubRoute | undefined;
const routePreferences = new WeakMap<SavedHubRoute, HubRoutePreferences>();
let hubPins: Record<string, string> = {};
const verifiedLinkPins = new Map<string, string>();
let pendingInitialURL: { readonly origin: string; readonly href: string } | undefined;
let connectionFailed = false;
let quitting = false;
let pendingDeepLink: string | undefined;
let setupWindow: BrowserWindow | undefined;
let screenLocked = false;
let presenceTimer: ReturnType<typeof setInterval> | undefined;
const hubWindow = new HubWindowLifecycle<BrowserWindow | undefined>();
const store = () => JSONStore.inUserData(app.getPath("userData"));
const windowZoom = new WindowZoom(process.platform, zoomFactor => store().update({ zoomFactor }));

// Calls and meetings (live.ts, #21379): what the page keeps live, which the tray offers to act on; the system is kept
// from suspending the app while one is, and Quit asks first. The tray's words come with the strings, once loaded.
let liveLabels: LiveLabels | undefined;
let drawLive: (live: DesktopLive) => void = () => {};
const live = new DesktopLiveState(powerSaveBlocker, next => {
  drawLive(next);
  island.setLive(next);
});
let quitConfirmed = false;
let quitWords: { call: string; recording: string; detail: string; quit: string; cancel: string } | undefined;

/** The tray's choice goes to the page; Call Persona and Start Meeting bring the window forward too. */
function liveAction(action: DesktopLiveAction): void {
  const window = mainWindow;
  if (!window || window.isDestroyed()) return;
  if (startsLive(action)) {
    // An open native menu can outlive the offer or the user's choice.
    if (!liveLabels || !liveMenu(live.get(), liveLabels, entries).some(item => item.action === action)) return;
    window.show();
    window.focus();
  }
  window.webContents.send("desktop:live-action", action);
}

/** Whether the app may quit now: always, unless a call or a recording is live, when the person is asked first and Quit
 *  is remembered (so the quit that follows does not ask again). */
function mayQuit(): boolean {
  if (quitConfirmed || !live.busy()) return true;
  const now = live.get();
  const words = quitWords ?? { call: "A call is on. Quit Persona anyway?", recording: "A meeting is being recorded. Quit Persona anyway?", detail: "Quitting ends it.", quit: "Quit", cancel: "Cancel" };
  const choice = dialog.showMessageBoxSync({ type: "warning", message: now.call ? words.call : words.recording, detail: words.detail, buttons: [words.quit, words.cancel], defaultId: 1, cancelId: 1 });
  quitConfirmed = choice === 0;
  return quitConfirmed;
}

// First of the before-quit listeners: while a call or a recording is live, Quit asks first (Cmd+Q, the tray, the Dock;
// Restart to update asks before it closes anything: updater.ts). Kept on: the others see defaultPrevented and leave
// everything as it was.
app.prependListener("before-quit", event => {
  if (mayQuit()) return;
  event.preventDefault();
  quitting = false;
});
function windowBackground(surface: "hub" | "setup" = "hub"): string {
  if (surface === "setup") {
    // Match --page in setup.css until the local renderer paints.
    return nativeTheme.shouldUseDarkColors ? "#0b0b0c" : "#f1f1f4";
  }
  // Match the Web shell canvas and its prepaint background.
  return nativeTheme.shouldUseDarkColors ? "#0b0b0c" : "#f1f1f4";
}
function applySurfaceStyle(window: BrowserWindow, style: DesktopSurfaceStyle): void {
  if (process.platform !== "darwin") return;
  applyMacSurfaceStyle(window, style, nativeTheme.shouldUseDarkColors, windowBackground());
}
// Each hub window's routes wait until its page listens (page-routes.ts, #10282): no route is sent around them.
const pageRoutes = new WeakMap<BrowserWindow, PageRoutes>();
function openRoute(window: BrowserWindow | undefined, route: string): void {
  if (window && !window.isDestroyed()) pageRoutes.get(window)?.open(route);
}
function activePinFor(address: HubAddress | undefined): HubPin | undefined {
  if (!address) return undefined;
  const fp = hubPins[address.url.origin];
  if (!fp || !isValidPin(fp)) return undefined;
  return { origin: address.url.origin, fp };
}
const windowPins = new WeakMap<BrowserWindow, string | undefined>();
const windowHtmlSandboxes = new WeakMap<BrowserWindow, HtmlSandboxController>();
function sessionPinKey(pin: HubPin | undefined): string | undefined {
  return pin ? `${pin.origin}#${pin.fp}` : undefined;
}
async function applySessionPin(window: BrowserWindow, owner: HubAddress): Promise<void> {
  if (window.isDestroyed()) return;
  const pin = activePinFor(owner);
  const ses = window.webContents.session;
  const sandbox = windowHtmlSandboxes.get(window);
  if (sandbox) {
    sandbox.applySessionPin(pin);
  } else {
    ses.webRequest.onBeforeRequest(
      pin
        ? (details, callback) => {
            callback({ cancel: !allowPinnedSessionRequest(details.url, pin) });
          }
        : null,
    );
  }
  ses.setCertificateVerifyProc((request, callback) => {
    callback(verifyPinnedCertificate({
      hostname: request.hostname,
      certificateData: request.certificate.data,
      verificationResult: request.verificationResult,
    }, pin));
  });
  windowPins.set(window, sessionPinKey(pin));
  await ses.closeAllConnections();
}

function drawAppMenu(): void {
  const applicationMenu = appMenuTemplate(process.platform, app.name, desktopStrings, entries, { locateInSidebar });
  if (applicationMenu) Menu.setApplicationMenu(Menu.buildFromTemplate(applicationMenu));
}

function locateInSidebar() {
  if (!entries.enabled("locateInSidebar") || !mainWindow || mainWindow.isDestroyed()) return;
  if (!mainWindow.isVisible()) mainWindow.show();
  mainWindow.focus();
  mainWindow.webContents.send("desktop:locate-in-sidebar");
}

// The island at the MacBook notch (#7669): off until the person turns it on; a clicked row opens as a notification does.
// Its calls and meetings (#21418): Answer and Decline go to the window's ringer as the notification's buttons do, a
// live row's words bring the window forward, and the rest go to the page as the tray's choices do.
let currentRinger: DesktopRinger | undefined;
const island = new NotchIsland(route => {
  if (mainWindow && !mainWindow.isDestroyed()) {
    mainWindow.show();
    mainWindow.focus();
    openRoute(mainWindow, route);
  } else void showMain();
}, (action, ringId) => {
  if (action === "answer" || action === "decline") {
    if (ringId) currentRinger?.act(ringId, action);
    return;
  }
  if (action === "open") {
    if (mainWindow && !mainWindow.isDestroyed()) { mainWindow.show(); mainWindow.focus(); }
    return;
  }
  liveAction(action);
});

function allowLoopbackVia(): boolean {
  return !app.isPackaged;
}

function configuredHubAddress(): HubAddress | undefined {
  if (hubRoute) {
    try { return parseHubAddress(hubRoute.primary); } catch { /* fall back to active hub */ }
  }
  return hub;
}

function stopRouteController(): void {
  routeController?.stop();
  routeController = undefined;
  controllerRoute = undefined;
}

/** Main-process hint for online and interface changes. It stays in memory and never authorizes a route. */
function routeNetwork(): string {
  const interfaces = Object.entries(networkInterfaces()).flatMap(([name, addresses]) =>
    (addresses ?? []).filter(address => !address.internal).map(address => JSON.stringify([name, address.cidr ?? address.address])),
  );
  return JSON.stringify([net.isOnline(), ...interfaces.sort()]);
}

function preferencesFor(route: SavedHubRoute): HubRoutePreferences {
  let preferences = routePreferences.get(route);
  if (!preferences) {
    preferences = new HubRoutePreferences();
    routePreferences.set(route, preferences);
  }
  return preferences;
}

async function pickSavedRoute(route: SavedHubRoute, signal?: AbortSignal): Promise<HubAddress | undefined> {
  const candidates = routeCandidates(route, hubPins, { allowLoopbackHTTP: allowLoopbackVia() });
  if (candidates.length === 1) return candidates[0]?.hub;
  const preferences = preferencesFor(route);
  const network = routeNetwork();
  const options = { preferences, network: routeNetwork, ...(signal ? { signal } : {}) };
  const picked = await pickRoute(candidates, options);
  if (signal?.aborted || routeNetwork() === network) return picked?.hub;
  return (await pickRoute(candidates, options))?.hub;
}

async function rerouteTo(target: HubAddress, signal: AbortSignal, reason: "latency" | "failure"): Promise<boolean> {
  const route = hubRoute;
  const previousHub = hub;
  if (signal.aborted || quitting || !route || !previousHub || previousHub.url.href === target.url.href) return false;
  if (!mainWindow || mainWindow.isDestroyed()) return false;
  if (setupWindow && !setupWindow.isDestroyed()) return false;
  const network = routeNetwork();
  if (reason === "latency") {
    const owner = mainWindow;
    if (!await confirmRouteSession(target, signal, applySessionPin).catch(() => false)) return false;
    if (signal.aborted || quitting || hubRoute !== route || mainWindow !== owner || owner.isDestroyed() ||
        !owner.isVisible() || screenLocked || live.busy() || (setupWindow && !setupWindow.isDestroyed()) ||
        routeNetwork() !== network) return false;
  }
  const replacement = replaceMainWindow(target, window => window.destroy());
  const generation = hubWindow.generation;
  const ownsTarget = () => hubRoute === route && hubWindow.generation === generation && hub?.url.href === target.url.href;
  try {
    await replacement;
    if (!ownsTarget() || quitting) return false;
    if (!signal.aborted && (!setupWindow || setupWindow.isDestroyed())) {
      const loaded = await showMain();
      if (loaded && !loaded.isDestroyed() && ownsTarget() && !signal.aborted && routeNetwork() === network) return true;
    }
  } catch {
    // Restore the previous route if the automatic handoff could not load.
  }
  if (!quitting && ownsTarget()) {
    try {
      const restore = replaceMainWindow(previousHub, window => window.destroy());
      const restoredGeneration = hubWindow.generation;
      await restore;
      if (quitting || hubRoute !== route || hubWindow.generation !== restoredGeneration) return false;
      hub = previousHub;
      await showMain();
    } catch { /* The regular connection recovery flow can retry the previous route. */ }
  }
  return false;
}

function syncRouteController(): void {
  if (quitting || !hub || !hubRoute || !mainWindow || mainWindow.isDestroyed()) {
    stopRouteController();
    return;
  }
  if (routeController && controllerRoute === hubRoute) return;
  stopRouteController();
  const candidates = routeCandidates(hubRoute, hubPins, { allowLoopbackHTTP: allowLoopbackVia() });
  if (candidates.length <= 1) return;
  controllerRoute = hubRoute;
  routeController = new HubRouteController({
    route: hubRoute,
    active: hub,
    pins: hubPins,
    allowLoopbackHTTP: allowLoopbackVia(),
    preferences: preferencesFor(hubRoute),
    network: routeNetwork,
    canRecheck: () => !quitting && !screenLocked && !live.busy() && (!setupWindow || setupWindow.isDestroyed()) &&
      Boolean(mainWindow && !mainWindow.isDestroyed() && mainWindow.isVisible()),
    onReroute: (target, signal, reason) => rerouteTo(target.hub, signal, reason),
  });
  routeController.start();
}

function attachFailoverWatch(window: BrowserWindow, owner: HubAddress): void {
  window.webContents.on("did-fail-load", (_event, _code, errorDescription, validatedURL, isMainFrame) => {
    if (!isMainFrame || window !== mainWindow || window.isDestroyed()) return;
    if (inHub(owner, validatedURL) && isConnectivityFailureError(errorDescription)) {
      void routeController?.handleActiveFailure();
    }
  });
  window.webContents.session.webRequest.onErrorOccurred(details => {
    if (window !== mainWindow || window.isDestroyed()) return;
    if (inHub(owner, details.url) && isConnectivityFailureError(details.error)) {
      void routeController?.handleActiveFailure();
    }
  });
  window.on("show", () => {
    if (window === mainWindow && !window.isDestroyed()) {
      void routeController?.refreshNetwork();
    }
  });
}

function navigateFromDeepLink(raw: string): void {
  const link = parseDeepLink(raw);
  if (!link) return;
  if (!hub || !mainWindow || mainWindow.isDestroyed()) { pendingDeepLink = raw; void showSetup(); return; }
  if (link.kind === "open" && link.route) openRoute(mainWindow, link.route);
  if (link.kind === "pair-app") {
    const pairing = appPairingURL(hub, raw, {
      ...(hubRoute?.hubId ? { hubId: hubRoute.hubId } : {}),
      allowLoopbackHTTP: allowLoopbackVia(),
    });
    if (pairing) {
      void mainWindow?.loadURL(pairing);
    }
  }
  if (link.kind === "pair-link") {
    // Link pairing belongs to the separate local app, not to the hub-loaded page. No automatic pairing here.
    void showSetup();
  }
  mainWindow?.show();
}

/** `openAdmin`: the Assistant window sends Hub Admin to its own window (hub-links.ts, #16992); the admin window has none. */
function secureHubWindow(window: BrowserWindow, openAdmin?: (url: string) => void): void {
  const contents = window.webContents;
  const targets = { admin: openAdmin, browser: (url: string) => { void shell.openExternal(url); } };
  contents.setWindowOpenHandler(details => {
    if (isSandboxedWindowOpen(details)) return { action: "deny" };
    const { url } = details;
    openNewWindowLink(hub, url, { ...targets, here: page => { void window.loadURL(page); } });
    return { action: "deny" };
  });
  contents.on("will-navigate", (event, url) => {
    if (!keepNavigation(hub, url, targets)) event.preventDefault();
  });
  contents.on("will-redirect", (event, url) => {
    if (!keepNavigation(hub, url, targets)) event.preventDefault();
  });
  contents.on("will-attach-webview", event => event.preventDefault());
  contents.session.setPermissionRequestHandler((_contents, permission, callback, details) => {
    callback(allowHubPermission(hub, permission, details.isMainFrame, details.requestingUrl));
  });
  contents.session.setPermissionCheckHandler((_contents, permission, _origin, details) =>
    allowHubPermission(hub, permission, details.isMainFrame, details.requestingUrl));
  // Sharing the screen (display-capture.ts, #21411): the hub's own top document, inside a click, gets the primary
  // screen (with the system's sound on Windows); macOS 15+ asks with the system's picker instead.
  contents.session.setDisplayMediaRequestHandler((request, callback) => {
    const top = request.frame !== null && request.frame.parent === null;
    if (!grantDisplay({ topFrame: top, origin: request.securityOrigin, userGesture: request.userGesture }, hub)) {
      callback({});
      return;
    }
    desktopCapturer.getSources({ types: ["screen"] }).then(sources => {
      const source = pickScreen(sources, String(screen.getPrimaryDisplay().id));
      if (!source) callback({});
      else callback(screenSound(process.platform) && request.audioRequested ? { video: source, audio: "loopback" } : { video: source });
    }, () => callback({}));
  }, { useSystemPicker: true });
}

/** Hub Admin's window (#16992): the Assistant window's hub session (its sign-in cookies, TLS pin and permission
 *  handlers) and the same link rules, but no preload, since the admin page uses no desktop capability, and the
 *  system's standard title bar, so no inset under the window controls is needed. */
function createAdminWindow(owner: HubAddress | undefined): BrowserWindow {
  const admin = new BrowserWindow({
    width: 1180,
    height: 800,
    minWidth: 760,
    minHeight: 560,
    show: false,
    title: "Persona",
    autoHideMenuBar: true,
    backgroundColor: windowBackground(),
    webPreferences: {
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      allowRunningInsecureContent: false,
      devTools: !app.isPackaged,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      webviewTag: false,
      spellcheck: true,
      ...(owner ? { partition: hubPartition(owner) } : {}),
    },
  });
  windowZoom.attach(admin.webContents);
  secureHubWindow(admin);
  admin.once("ready-to-show", () => {
    if (!quitting && !admin.isDestroyed()) admin.show();
  });
  return admin;
}

// A different hub needs a new window and its own persistent session, not navigation of the old window.
async function replaceMainWindow(next: HubAddress, close: (window: BrowserWindow) => void): Promise<void> {
  const previous = mainWindow;
  if (!previous || previous.isDestroyed()) { hubWindow.replace(); return; }
  // Sub-path containment is not equality: /old/ is inside a new / hub, but still needs its own origin-isolated session.
  if (inHub(next, previous.webContents.getURL()) && (() => { try { return parseHubAddress(previous.webContents.getURL()).url.href === next.url.href; } catch { return false; } })()) return;
  // Setting hub first lets closeToTray destroy this window without putting the old hub back on screen.
  hub = next;
  hubWindow.replace();
  const closed = new Promise<void>(done => previous.once("closed", done));
  close(previous);
  await closed;
  mainWindow = undefined;
}

async function showMain(): Promise<BrowserWindow | undefined> {
  if (quitting) return undefined;
  return hubWindow.show(async (): Promise<BrowserWindow | undefined> => {
  const generation = hubWindow.generation;
  const owner = hub;
  if (!owner) {
    pendingInitialURL = undefined;
    if (!setupWindow || setupWindow.isDestroyed()) await showSetup();
    return undefined;
  }
  if (mainWindow && !mainWindow.isDestroyed()) {
    connectionFailed = false;
    const initial = pendingInitialURL && pendingInitialURL.origin === owner.url.origin && inHub(owner, pendingInitialURL.href)
      ? pendingInitialURL.href
      : undefined;
    pendingInitialURL = undefined;
    if (initial || windowPins.get(mainWindow) !== sessionPinKey(activePinFor(owner))) {
      await applySessionPin(mainWindow, owner);
      if (quitting || owner !== hub || generation !== hubWindow.generation || mainWindow.isDestroyed()) return undefined;
    }
    if (initial) await mainWindow.loadURL(initial);
    if (quitting || owner !== hub || generation !== hubWindow.generation || mainWindow.isDestroyed()) return undefined;
    mainWindow.show();
    syncRouteController();
    return mainWindow;
  }
  const saved = await store().read<{ window?: unknown; surfaceStyle?: unknown; themeSource?: unknown }>();
  const state = restoreWindow(saved?.window, screen.getAllDisplays().map(d => d.workArea));
  if (owner !== hub || generation !== hubWindow.generation) return undefined;
  const savedTheme = parseDesktopThemeSource(saved?.themeSource);
  if (savedTheme && nativeTheme.themeSource !== savedTheme) nativeTheme.themeSource = savedTheme;
  const initialStyle: DesktopSurfaceStyle = saved?.surfaceStyle === "liquid-glass" ? "liquid-glass" : "default";
  const initialVibrancy = liquidGlassVibrancy(nativeTheme.shouldUseDarkColors);
  const initialBackground = initialStyle === "liquid-glass" ? "#00000000" : windowBackground();
  const current = new BrowserWindow({
    ...DEFAULT_WINDOW,
    ...state,
    show: false,
    title: "Persona",
    autoHideMenuBar: true,
    backgroundColor: initialBackground,
    ...(process.platform === "darwin" ? {
      titleBarStyle: "hiddenInset" as const,
      trafficLightPosition: { x: 14, y: 19 },
      ...(initialStyle === "liquid-glass" ? { vibrancy: initialVibrancy } : {}),
      visualEffectState: "active" as const,
    } : {}),
    webPreferences: {
      preload: join(import.meta.dirname, "preload.cjs"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      allowRunningInsecureContent: false,
      devTools: !app.isPackaged,
      nodeIntegrationInWorker: false,
      nodeIntegrationInSubFrames: false,
      webviewTag: false,
      backgroundThrottling: false,
      spellcheck: true,
      ...(owner ? { partition: hubPartition(owner) } : {}),
    },
  });
  mainWindow = current;
  windowZoom.attach(current.webContents);
  installHubBadgeReset(current, () => mainWindow, setBadge);
  let surfaceStyle: DesktopSurfaceStyle = initialStyle;
  if (process.platform === "darwin") {
    seedMacSurfaceState(current, {
      vibrancy: initialStyle === "liquid-glass" ? initialVibrancy : null,
      background: initialBackground,
    });
  }
  const readWindowChrome = (): DesktopWindowChrome => ({
    unifiedTitlebar: process.platform === "darwin",
    fullScreen: !current.isDestroyed() && current.isFullScreen(),
    focused: !current.isDestroyed() && current.isFocused(),
  });
  const publishChrome = () => {
    if (!current.isDestroyed()) current.webContents.send("desktop:window-chrome-changed", readWindowChrome());
  };
  current.on("enter-full-screen", publishChrome);
  current.on("leave-full-screen", publishChrome);
  const onThemeUpdated = () => {
    if (current.isDestroyed()) return;
    if (process.platform === "darwin") applySurfaceStyle(current, surfaceStyle);
    else current.setBackgroundColor(windowBackground());
  };
  nativeTheme.on("updated", onThemeUpdated);
  const routes = new PageRoutes(route => {
    if (!current.isDestroyed()) current.webContents.send("desktop:notification-open", route);
  });
  pageRoutes.set(current, routes);
  const page = current.webContents.id; // whose island state is whose (NotchIsland.forget)
  if (!app.isPackaged && process.env.PERSONA_DESKTOP_DEBUG === "1") {
    const log = (value: unknown) => {
      const line = `${typeof value === "string" ? value : JSON.stringify(value)}\n`;
      void import("node:fs/promises").then(({ appendFile }) => appendFile(process.env.PERSONA_DESKTOP_DEBUG_LOG ?? "/tmp/persona-desktop-debug.log", line, "utf8"));
    };
    current.webContents.openDevTools({ mode: "detach" });
    current.webContents.on("console-message", event => log(event.message));
    current.webContents.on("preload-error", (_event, _path, error) => log(error));
    current.webContents.on("render-process-gone", (_event, details) => log(details));
    current.webContents.on("did-finish-load", () => {
      void current.webContents.executeJavaScript("({title: document.title, text: document.body.innerText.slice(0, 500), html: document.body.innerHTML.slice(0, 500)})").then(value => log(value));
    });
  }
  // Hub Admin opens beside this window, never in it; it closes with this window, whose hub it belongs to.
  const admin = new AdminWindow(() => createAdminWindow(owner));
  secureHubWindow(current, url => { admin.open(url); });
  if (process.platform === "darwin") {
    installFileMenu(current, () => mainWindow === current ? hub : undefined, desktopStrings, { Menu, shell, dialog }, entries);
  }
  // Tier 1 native HTML sandbox (ADR-2): frame-level navigation + webRequest blocking and non-persistent detached views.
  const htmlSandbox = new HtmlSandboxController(current, {
    getPin: () => activePinFor(owner),
  });
  windowHtmlSandboxes.set(current, htmlSandbox);
  htmlSandbox.install();
  closeToTray(current, () => quitting);
  if (process.platform === "darwin") installTerminalLocalIPC(current, owner);
  // A call ringing in this window's page (ring.ts, #21403): its notification's Answer and Decline, the Dock bouncing
  // (the taskbar flashing elsewhere), and the window shown in front without taking the keyboard.
  const ringer = new DesktopRinger({
    notify: (n, on) => {
      const note = new Notification({ title: n.title, body: n.body, actions: n.buttons.map(text => ({ type: "button" as const, text })), timeoutType: "never", urgency: "critical" });
      note.on("action", (details, index) => on.action(typeof details?.actionIndex === "number" ? details.actionIndex : index));
      note.on("click", on.click);
      note.show();
      return { close: () => note.close() };
    },
    attention: () => {
      if (process.platform === "darwin" && app.dock) {
        const id = app.dock.bounce("critical");
        return () => app.dock?.cancelBounce(id);
      }
      if (!current.isDestroyed()) current.flashFrame(true);
      return () => { if (!current.isDestroyed()) current.flashFrame(false); };
    },
    showInactive: () => { if (!current.isDestroyed()) current.showInactive(); },
    focus: () => { if (!current.isDestroyed()) { current.show(); current.focus(); } },
    send: (id, action) => { if (!current.isDestroyed()) current.webContents.send("desktop:ring-action", id, action); },
  }, rings => island.setRings(rings));
  currentRinger = ringer;
  const removeIPC = installDesktopIPC(current, {
    // The partition is immutable, so derive authorization from this window's actual origin, never a later global hub.
    hub: () => {
      const url = current.webContents.getURL();
      if (owner && inHub(owner, url)) return owner;
      try { return parseHubAddress(url); } catch { return undefined; }
    },
    presence: () => desktopPresence(powerMonitor.getSystemIdleTime(), screenLocked, Notification.isSupported()),
    openLocalSettings: () => { void showSetup(); },
    routes,
    island: {
      status: () => island.status(),
      set: async enabled => {
        await entries.setIsland(enabled);
        return island.applyPreference(entries);
      },
      state: value => island.setState(value, page),
    },
    notifications: new DesktopNotifications(route => {
      if (current.isDestroyed()) return;
      current.show();
      current.focus();
      routes.open(route);
    }),
    windowChrome: readWindowChrome,
    live: { set: value => live.set(value), clear: () => live.clear() },
    ring: { ring: value => ringer.ring(value), stop: id => ringer.stop(id), stopAll: () => ringer.stopAll() },
    setSurfaceStyle: style => {
      surfaceStyle = style;
      applySurfaceStyle(current, style);
      void store().update({ surfaceStyle: style });
    },
    setThemeSource: theme => {
      applyDesktopThemeSource(nativeTheme, theme, () => applySurfaceStyle(current, surfaceStyle));
      void store().update({ themeSource: theme });
    },
    htmlSandbox,
  });
  const save = () => {
    if (current.isDestroyed() || current.isMinimized()) return;
    const maximized = current.isMaximized();
    const bounds = maximized ? current.getNormalBounds() : current.getBounds();
    void store().saveWindow({ ...bounds, maximized });
  };
  current.on("resize", save);
  current.on("move", save);
  current.on("maximize", save);
  current.on("unmaximize", save);
  current.on("close", save);
  current.once("ready-to-show", () => {
    if (quitting || owner !== hub || generation !== hubWindow.generation || current.isDestroyed()) return;
    if (state.maximized) current.maximize();
    current.show();
    if (pendingDeepLink) navigateFromDeepLink(pendingDeepLink);
    pendingDeepLink = undefined;
  });
  // The island's state is this page's (#7669): once the page is gone (a hub change destroys this window, its renderer
  // crashed), the island forgets it, so nothing of this hub stays at the notch; a newer page's state stays.
  current.webContents.on("render-process-gone", () => island.forget(page));
  current.once("closed", () => { nativeTheme.removeListener("updated", onThemeUpdated); removeIPC(); htmlSandbox.dispose(); island.forget(page); admin.close(); if (mainWindow === current) mainWindow = undefined; });
  if (owner) {
    await applySessionPin(current, owner);
    const targetURL = pendingInitialURL && pendingInitialURL.origin === owner.url.origin && inHub(owner, pendingInitialURL.href)
      ? pendingInitialURL.href
      : owner.url.href;
    pendingInitialURL = undefined;
    try {
      await current.loadURL(targetURL);
    } catch (error) {
      removeIPC();
      htmlSandbox.dispose();
      if (mainWindow === current) mainWindow = undefined;
      if (!current.isDestroyed()) current.destroy();
      if (owner === hub && generation === hubWindow.generation) connectionFailed = true;
      if (owner === hub && generation === hubWindow.generation) throw error;
      return undefined;
    }
    if (quitting || owner !== hub || generation !== hubWindow.generation || current.isDestroyed()) {
      removeIPC();
      htmlSandbox.dispose();
      if (mainWindow === current) mainWindow = undefined;
      if (!current.isDestroyed()) current.destroy();
      return undefined;
    }
    connectionFailed = false;
    attachFailoverWatch(current, owner);
    syncRouteController();
    return current;
  }
  return undefined;
  });
}

async function showSetup(): Promise<void> {
  // A second instance can queue a link during startup. Let startup open the window once its preferences are ready.
  if (quitting || !entries) return;
  const isSettings = Boolean(mainWindow && !mainWindow.isDestroyed());
  if (!isSettings) setBadge(undefined, 0);
  if (setupWindow && !setupWindow.isDestroyed()) { setupWindow.show(); setupWindow.focus(); return; }
  const isRecovery = !isSettings && connectionFailed && Boolean(hub);
  const bounds = isSettings
    ? { width: 760, height: 560, minWidth: 640, minHeight: 480 }
    : isRecovery
      ? { width: 460, height: 440, minWidth: 400, minHeight: 380 }
      : { width: 480, height: 620, minWidth: 420, minHeight: 480 };
  const setup = new BrowserWindow({
    ...bounds,
    show: false,
    title: isSettings ? "Persona Settings" : "Persona",
    autoHideMenuBar: true,
    backgroundColor: windowBackground("setup"),
    ...(process.platform === "darwin" ? { titleBarStyle: "hiddenInset", trafficLightPosition: { x: 16, y: 16 } } : {}),
    webPreferences: {
      preload: join(import.meta.dirname, "setup-preload.cjs"),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: true,
      webSecurity: true,
      devTools: !app.isPackaged,
      webviewTag: false,
    },
  });
  setupWindow = setup;
  windowZoom.attach(setup.webContents);
  setup.once("ready-to-show", () => {
    if (!quitting && !setup.isDestroyed()) setup.show();
  });
  type ConnectionAttempt = {
    generation?: number;
    next: HubAddress;
    previousHub: HubAddress | undefined;
    previousRoute: SavedHubRoute | undefined;
    previousPins: Record<string, string>;
    previousConnectionFailed: boolean;
    persisting?: boolean;
  };
  let activeConnection: ConnectionAttempt | undefined;
  let connectQueue: Promise<unknown> = Promise.resolve();
  setup.setMenu(null);
  setup.webContents.setWindowOpenHandler(() => ({ action: "deny" }));
  setup.webContents.on("will-navigate", event => event.preventDefault());
  setup.once("closed", () => {
    removeIPC();
    if (setupWindow === setup) setupWindow = undefined;
    // Quitting closes setup too; closing onboarding or recovery exits cleanly instead of respawning (#9458).
    if (quitting) return;
    const attempt = activeConnection;
    if (attempt && !attempt.persisting) {
      activeConnection = undefined;
      const currentGeneration = attempt.generation === undefined || attempt.generation === hubWindow.generation;
      const currentOwner = hub === attempt.next || hub === attempt.previousHub;
      if (currentGeneration && currentOwner) {
        hub = attempt.previousHub;
        hubRoute = attempt.previousRoute;
        hubPins = attempt.previousPins;
        connectionFailed = attempt.previousConnectionFailed;
        pendingInitialURL = undefined;
        hubWindow.replace();
        if (mainWindow && !mainWindow.isDestroyed()) mainWindow.destroy();
      }
      if ((!mainWindow || mainWindow.isDestroyed()) && (!attempt.previousHub || attempt.previousConnectionFailed)) {
        quitting = true;
        app.quit();
      }
      return;
    }
    // Retire a pending connection when its setup closes. A late result must not reopen the last window.
    if (hubWindow.pending) {
      pendingInitialURL = undefined;
      hubWindow.replace();
      if (mainWindow && !mainWindow.isDestroyed()) mainWindow.destroy();
      if (!mainWindow || mainWindow.isDestroyed()) {
        quitting = true;
        app.quit();
      }
      return;
    }
    if (!mainWindow || mainWindow.isDestroyed()) {
      quitting = true;
      app.quit();
    }
  });
  const removeIPC = installSetupIPC(setup, {
    entries,
    shortcutChanged: surface => {
      if (surface === "view") drawAppMenu();
      if (surface === "tray") drawLive(live.get());
      // The file menu reads the current choice on each right-click.
    },
    hub: () => configuredHubAddress(),
    hasMainWindow: () => Boolean(mainWindow && !mainWindow.isDestroyed()),
    connectionFailed: () => connectionFailed,
    onVerifiedLinkPin: pin => {
      if (isValidPin(pin.fp)) verifiedLinkPins.set(pin.origin, pin.fp);
    },
    connect: async (raw: string): Promise<ConnectResponse> => {
      const parsed = parseConnectInput(raw, { allowLoopbackHTTP: allowLoopbackVia() });
      if (parsed.kind === "link-pair") {
        return {
          ok: false,
          errorCode: "link_pair_input",
          linkURL: parsed.linkURL,
          ...(parsed.suggestedHub ? { suggestedHub: parsed.suggestedHub.url.href } : {}),
          error: "This is a Persona Link pairing code for running Agents on this computer.",
        };
      }
      const verifiedPin = parsed.pin ?? (() => {
        const fp = verifiedLinkPins.get(parsed.hub.url.origin);
        return fp && isValidPin(fp) ? { origin: parsed.hub.url.origin, fp } : undefined;
      })();
      let next: HubAddress = parsed.hub;
      let nextInitialURL: string | undefined = parsed.autoSignIn ? parsed.initialURL : undefined;
      let nextRoute: SavedHubRoute | undefined;

      const candidates = pairingCandidates({ ...parsed, ...(verifiedPin ? { pin: verifiedPin } : {}) });
      if (candidates.length > 1) {
        const preferences = new HubRoutePreferences();
        const probeAbort = new AbortController();
        const cancelProbe = () => probeAbort.abort();
        setup.once("closed", cancelProbe);
        let probed;
        try {
          probed = await probePairing(candidates, { signal: probeAbort.signal, preferences, network: routeNetwork });
        } finally {
          if (!setup.isDestroyed()) setup.removeListener("closed", cancelProbe);
        }
        if (quitting || setup.isDestroyed()) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        if (!probed.winner) {
          if (probed.tried.some(t => t.outcome === "not_your_hub")) {
            return {
              ok: false,
              errorCode: "unknown",
              error: "This hub does not match the pairing link.",
            };
          }
          const primaryError = probed.tried[0]?.error;
          const info = classifyConnectError(primaryError ?? new Error("ERR_CONNECTION_REFUSED"), Boolean(verifiedPin));
          return {
            ok: false,
            errorCode: info.code,
            ...(info.technical ? { technical: info.technical } : {}),
            error: "Could not connect to the hub.",
          };
        }
        next = probed.winner.hub;
        nextInitialURL = withInitialToken(probed.winner.hub, parsed.initialURL);
        nextRoute = buildSavedHubRoute({
          primary: parsed.hub,
          ...(parsed.hubId ? { hubId: parsed.hubId } : {}),
          ...(parsed.alt ? { alt: parsed.alt } : {}),
          ...(usesViaPairing(parsed) ? { via: parsed.via } : {}),
          ...(!probed.winner.center ? { answeredMember: probed.winner.hub } : {}),
        });
        if (nextRoute) routePreferences.set(nextRoute, preferences);
      } else if (!parsed.autoSignIn && hubRoute && parsed.hub.url.href === hubRoute.primary) {
        nextRoute = hubRoute;
        const probeAbort = new AbortController();
        const cancelProbe = () => probeAbort.abort();
        setup.once("closed", cancelProbe);
        try {
          next = await pickSavedRoute(nextRoute, probeAbort.signal) ?? next;
        } finally {
          if (!setup.isDestroyed()) setup.removeListener("closed", cancelProbe);
        }
      }

      const previous = connectQueue;
      let generation: number | undefined;
      const run = async (): Promise<ConnectResponse> => {
      if (quitting || setup.isDestroyed()) return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
      const previousHub = hub;
      const previousRoute = hubRoute;
      const previousPins = { ...hubPins };
      const attempt: ConnectionAttempt = { next, previousHub, previousRoute, previousPins, previousConnectionFailed: connectionFailed };
      activeConnection = attempt;
      try {
        stopRouteController();
        await replaceMainWindow(next, window => window.destroy());
        if (quitting || setup.isDestroyed()) return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        const generationValue = hubWindow.generation;
        generation = generationValue;
        attempt.generation = generationValue;
        hub = next;
        hubRoute = nextRoute;
        if (verifiedPin || parsed.altPins) {
          hubPins = {
            ...hubPins,
            ...(parsed.altPins ?? {}),
            ...(verifiedPin ? { [verifiedPin.origin]: verifiedPin.fp } : {}),
          };
        }
        pendingInitialURL = nextInitialURL ? { origin: next.url.origin, href: nextInitialURL } : undefined;
        const loadedWindow = await showMain();
        // An obsolete or destroyed load cannot persist or close setup.
        if (generation !== hubWindow.generation || hub?.url.href !== next.url.href ||
            !loadedWindow || loadedWindow !== mainWindow || loadedWindow.isDestroyed()) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        try {
          attempt.persisting = true;
          await store().update({
            hub: nextRoute?.primary ?? next.url.href,
            hubRoute: nextRoute,
            ...(verifiedPin || parsed.altPins ? { pins: hubPins } : {}),
          });
        } catch (error) {
          // Do not leave a live window using a hub that the setup state no longer owns.
          if (generation === hubWindow.generation && hub?.url.href === next.url.href) {
            hub = undefined;
            hubRoute = previousRoute;
            hubPins = previousPins;
            stopRouteController();
            hubWindow.replace();
            const failedWindow = mainWindow;
            mainWindow = undefined;
            if (failedWindow && !failedWindow.isDestroyed()) failedWindow.destroy();
          }
          if (!quitting && !setup.isDestroyed() && (!setupWindow || setupWindow.isDestroyed())) void showSetup().catch(() => {});
          return { ok: false, error: error instanceof Error ? error.message : "Could not save the hub connection." };
        }
        if (generation !== hubWindow.generation || hub?.url.href !== next.url.href ||
            loadedWindow !== mainWindow || loadedWindow.isDestroyed()) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        if (activeConnection === attempt) activeConnection = undefined;
        if (!setup.isDestroyed()) setup.close();
        return { ok: true };
      } catch (error) {
        if (generation !== hubWindow.generation || hub?.url.href !== next.url.href) {
          return { ok: false, replaced: true, error: "The hub connection was replaced before it finished." };
        }
        const failedWindow = mainWindow;
        if (failedWindow && !failedWindow.isDestroyed()) {
          // A failed connection must not leave a live window after its generation is retired.
          mainWindow = undefined;
          hubWindow.replace();
          failedWindow.destroy();
        }
        const info = classifyConnectError(error, Boolean(activePinFor(next)));
        hub = previousHub;
        hubRoute = previousRoute;
        hubPins = previousPins;
        pendingInitialURL = undefined;
        connectionFailed = attempt.previousConnectionFailed;
        hubWindow.replace();
        syncRouteController();
        return {
          ok: false,
          errorCode: info.code,
          ...(info.technical ? { technical: info.technical } : {}),
          error: error instanceof Error ? error.message : "Could not connect to the hub.",
        };
      } finally {
        if (activeConnection === attempt) activeConnection = undefined;
      }
      };
      const result = previous.catch(() => {}).then(run);
      connectQueue = result.catch(() => {});
      return result;
    },
  });
  await setup.loadURL(SETUP_URL);
}

const locked = app.requestSingleInstanceLock();
if (!locked) app.quit();
else {
  // Windows and Linux start the app with the link as an argument when it is not running (macOS: open-url below); it
  // waits like any link that comes before the window, and its route then waits for the page (#10282).
  pendingDeepLink = process.argv.find(value => /^(?:persona|jarvis):\/\//i.test(value));
  app.on("second-instance", (_event, argv) => {
    const raw = argv.find(value => /^(?:persona|jarvis):\/\//i.test(value));
    if (raw) navigateFromDeepLink(raw);
    if (mainWindow && !mainWindow.isDestroyed()) {
      if (mainWindow.isMinimized()) mainWindow.restore();
      mainWindow.show();
      mainWindow.focus();
    } else if (setupWindow && !setupWindow.isDestroyed()) {
      if (setupWindow.isMinimized()) setupWindow.restore();
      setupWindow.show();
      setupWindow.focus();
    }
  });
  app.on("open-url", (event, raw) => {
    event.preventDefault();
    navigateFromDeepLink(raw);
  });
  app.whenReady().then(async () => {
    installIslandProtocol();
    installSetupProtocol();
    const publishPresence = () => {
      if (!mainWindow || mainWindow.isDestroyed()) return;
      const presence = desktopPresence(powerMonitor.getSystemIdleTime(), screenLocked, Notification.isSupported());
      mainWindow.webContents.send("desktop:presence-changed", presence);
      void routeController?.refreshNetwork();
    };
    powerMonitor.on("lock-screen", () => { screenLocked = true; publishPresence(); });
    powerMonitor.on("unlock-screen", () => { screenLocked = false; publishPresence(); });
    powerMonitor.on("suspend", () => { screenLocked = true; publishPresence(); });
    // Resume by itself is not proof that the person unlocked the computer; only unlock-screen restores presence.
    powerMonitor.on("resume", publishPresence);
    presenceTimer = setInterval(publishPresence, 30_000);
    const strings = await loadStrings(join(import.meta.dirname, "locales"), desktopLocale(app.getLocale()));
    desktopStrings = strings;
    liveLabels = {
      call: strings[SHORTCUTS[LIVE.call.tray].title] ?? "Call Persona",
      startMeeting: strings[SHORTCUTS[LIVE["start-meeting"].tray].title] ?? "Start Meeting",
      onCall: strings.tray_on_call ?? "On a call with {name}", mute: strings.tray_mute ?? "Mute", unmute: strings.tray_unmute ?? "Unmute",
      hangUp: strings.tray_hang_up ?? "Hang Up", recording: strings.tray_recording ?? "Recording “{name}”", stopRecording: strings.tray_stop_recording ?? "Stop Recording",
    };
    island.setLiveWords({
      mute: liveLabels.mute, unmute: liveLabels.unmute, hangUp: liveLabels.hangUp, stop: strings.island_stop ?? "Stop",
      pause: strings.island_pause ?? "Pause", resume: strings.island_resume ?? "Resume",
      recording: strings.island_recording ?? "Recording", paused: strings.island_paused ?? "Paused",
    });
    quitWords = {
      call: strings.quit_live_call ?? "A call is on. Quit Persona anyway?", recording: strings.quit_live_recording ?? "A meeting is being recorded. Quit Persona anyway?",
      detail: strings.quit_live_detail ?? "Quitting ends it.", quit: strings.quit_live_quit ?? "Quit", cancel: strings.quit_live_cancel ?? "Cancel",
    };
    // The first check starts here, before any window loads; its state is kept until the tray exists to show it.
    let tray: DesktopTray | undefined;
    let updateItems: readonly UpdateMenuItem[] = [];
    const updates = installAutoUpdate({
      changed: state => { updateItems = updateMenu(state, strings); tray?.setUpdate(updateItems); },
      prepareQuit: () => { quitting = true; },
      mayQuit,
    });
    const saved = await store().read<SavedEntries & { hub?: string; hubRoute?: unknown; pins?: Record<string, string>; zoomFactor?: unknown }>();
    entries = new EntryPreferences(process.platform, store(), saved);
    drawAppMenu();
    if (process.platform === "darwin") {
      app.setAboutPanelOptions({ applicationName: "Persona" });
    } else {
      windowZoom.connectMenu(Menu.getApplicationMenu());
    }
    windowZoom.restore(saved?.zoomFactor);
    if (saved?.pins && typeof saved.pins === "object" && !Array.isArray(saved.pins)) {
      for (const [origin, fp] of Object.entries(saved.pins)) {
        if (typeof fp === "string" && isValidPin(fp)) {
          try {
            hubPins[new URL(origin).origin] = fp;
          } catch { /* ignore invalid saved pin origin */ }
        }
      }
    }
    try { hub = parseHubAddress(process.env.PERSONA_HUB_URL ?? saved?.hub ?? ""); } catch { hub = undefined; }
    hubRoute = hub && !process.env.PERSONA_HUB_URL
      ? parseSavedHubRoute(saved?.hubRoute, { expectedPrimary: hub, allowLoopbackHTTP: allowLoopbackVia() })
      : undefined;
    if (hub && hubRoute) {
      hub = await pickSavedRoute(hubRoute) ?? hub;
    }
    island.applyPreference(entries);
    for (const scheme of ["persona", "jarvis"]) {
      if (!app.isDefaultProtocolClient(scheme)) app.setAsDefaultProtocolClient(scheme);
    }
    if (hub) await showMain().catch(() => {});
    if (quitting) return;
    if (!mainWindow) await showSetup();
    tray = installTray(trayLabels(strings), () => {
      openDesktop(mainWindow, hub ? showMain : undefined, showSetup);
    }, () => { quitting = true; app.quit(); }, action => {
      updates?.[action]();
    }, liveAction);
    tray.setUpdate(updateItems);
    const shownTray = tray;
    drawLive = next => shownTray.setLive(liveLabels ? liveMenu(next, liveLabels, entries) : []);
    drawLive(live.get());
  }).catch(error => {
    if (quitting) return;
    dialog.showErrorBox("Persona could not start", error instanceof Error ? error.message : String(error));
    app.quit();
  });
}
app.on("before-quit", event => {
  if (event.defaultPrevented) return; // kept on (a call or a recording is live, above)
  quitting = true;
  if (presenceTimer) clearInterval(presenceTimer);
  stopRouteController();
});
app.on("will-quit", event => {
  // Preserve the last zoom when a shortcut is immediately followed by a normal quit.
  const savingZoom = windowZoom.pendingSave();
  if (!savingZoom) return;
  event.preventDefault();
  void savingZoom.then(() => app.quit());
});
app.on("window-all-closed", () => {
  // Closing to the tray deliberately keeps the app alive; an explicit Quit exits on every platform.
});

// Developing Persona (#9675): the shell's own record while the page's switch is on (dev-diagnostics.ts).
import { installDevDiagnostics } from "./dev-diagnostics.js";
import type { DesktopSurfaceStyle, DesktopThemeSource, DesktopWindowChrome } from "../../spec/desktop-bridge.js";
installDevDiagnostics();
