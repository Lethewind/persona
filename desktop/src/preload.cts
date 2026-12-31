import { contextBridge, ipcRenderer } from "electron";
import type { DesktopBridge, DesktopDictationEvent, DesktopHtmlSandbox, DesktopHtmlSandboxEvent, DesktopHtmlSandboxOpenOptions, DesktopHtmlSandboxStatus, DesktopHtmlSandboxUpdateOptions, DesktopIslandState, DesktopLive, DesktopLiveAction, DesktopMeetingTranscriptionEvent, DesktopNotification, DesktopRing, DesktopRingAction, DesktopPresence, DesktopPortTunnel, DesktopPortTunnelRequest, DesktopPortTunnelResult, DesktopSurfaceStyle, DesktopThemeSource, DesktopWindowChrome, DesktopHubRosterReport, DesktopHubRosterEntry, DesktopKnownHubEntry, DesktopOpenExternalResult, DesktopHubGroup, DesktopHubSessionReport, DesktopPairHubOptions, DesktopSwitchHubResult } from "../../spec/desktop-bridge";
import type { DesktopTerminalLocal } from "../../spec/desktop-bridge";

// The annotation makes every version-1 capability, including its signature, a compile-time requirement.
// A route for this page waits in the main process until the page's app listens (page-routes.ts, #10282): a new
// document does not listen yet, and onOpenNotification says when it does, after its listener is in place.
ipcRenderer.send("desktop:page-started");

interface HandoffSavedHub {
  url: string;
  name?: string;
  label?: string;
  added?: number;
}

interface HandoffRemovedHub {
  url: string;
  at: number;
}

const HUBS_STORAGE_KEY = "persona.hubs";
const HUBS_REMOVED_KEY = "persona.hubs.removed";
const MAX_HANDOFF_HUBS = 20;
const MAX_HANDOFF_REMOVED = 50;
// Must stay aligned with PAGE_SEGMENTS in web/src/lib/hubs.ts so page routes are never stored as hub addresses.
const HUB_PAGE_SEGMENTS = new Set([
  "s", "t", "j", "a", "overview", "history", "assistant", "inbox", "messages",
  "starred", "published", "routines", "kb", "machines", "terminal", "agents",
  "settings", "todos", "extension", "plugin", "workspace-board", "screen",
  "api", "admin", "assets",
]);

function normalizeHandoffHubUrl(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const trimmed = raw.trim();
  if (!trimmed || /\s/.test(trimmed)) return undefined;
  try {
    const u = new URL(trimmed);
    if ((u.protocol !== "http:" && u.protocol !== "https:") || u.username || u.password || u.search || u.hash) {
      return undefined;
    }
    if (!/^(\[[0-9a-f:.]+\]|[a-z0-9_-]+(\.[a-z0-9_-]+)*\.?)$/i.test(u.hostname)) return undefined;
    const path = u.pathname.replace(/\/+$/, "");
    if (path && !/^(\/[A-Za-z0-9._~-]+)+$/.test(path)) return undefined;
    if (path.split("/").some(seg => HUB_PAGE_SEGMENTS.has(seg.toLowerCase()))) return undefined;
    return u.origin + path;
  } catch {
    return undefined;
  }
}

function cleanHandoffHubs(list: unknown): HandoffSavedHub[] {
  if (!Array.isArray(list)) return [];
  const byUrl = new Map<string, HandoffSavedHub>();
  for (const item of list) {
    if (!item || typeof item !== "object" || Array.isArray(item)) continue;
    const r = item as Record<string, unknown>;
    const url = normalizeHandoffHubUrl(r.url);
    if (!url || byUrl.has(url)) continue;
    const h: HandoffSavedHub = { url };
    if (typeof r.name === "string" && r.name.trim()) h.name = r.name.trim().slice(0, 80);
    if (typeof r.label === "string" && r.label.trim()) h.label = r.label.trim().slice(0, 80);
    if (typeof r.added === "number" && Number.isFinite(r.added) && r.added > 0) h.added = r.added;
    byUrl.set(url, h);
    if (byUrl.size >= MAX_HANDOFF_HUBS) break;
  }
  return Array.from(byUrl.values());
}

function newestHandoffRemoved(list: HandoffRemovedHub[]): HandoffRemovedHub[] {
  const byUrl = new Map<string, HandoffRemovedHub>();
  for (const r of [...list].sort((a, b) => b.at - a.at)) {
    if (!byUrl.has(r.url)) byUrl.set(r.url, r);
  }
  return Array.from(byUrl.values()).slice(0, MAX_HANDOFF_REMOVED);
}

function cleanHandoffRemoved(list: unknown, field: "url" | "removed"): HandoffRemovedHub[] {
  if (!Array.isArray(list)) return [];
  const entries = list.flatMap((item): HandoffRemovedHub[] => {
    if (!item || typeof item !== "object" || Array.isArray(item)) return [];
    const r = item as Record<string, unknown>;
    const url = normalizeHandoffHubUrl(r[field]);
    if (!url || typeof r.at !== "number" || !Number.isFinite(r.at) || r.at <= 0) return [];
    return [{ url, at: r.at }];
  });
  return newestHandoffRemoved(entries);
}

function applyHubsHandoff(raw: unknown): void {
  if (typeof localStorage === "undefined") return;
  const incoming = cleanHandoffHubs(raw);
  const removedIncoming = cleanHandoffRemoved(raw, "removed");
  if (!incoming.length && !removedIncoming.length) return;

  let localHubs: HandoffSavedHub[] = [];
  let localRemoved: HandoffRemovedHub[] = [];
  try {
    localHubs = cleanHandoffHubs(JSON.parse(localStorage.getItem(HUBS_STORAGE_KEY) ?? "[]"));
  } catch {
    localHubs = [];
  }
  try {
    localRemoved = cleanHandoffRemoved(JSON.parse(localStorage.getItem(HUBS_REMOVED_KEY) ?? "[]"), "url");
  } catch {
    localRemoved = [];
  }

  const removed = newestHandoffRemoved([...localRemoved, ...removedIncoming]);
  const withoutRemoved = (list: HandoffSavedHub[]) =>
    list.filter(h => !removed.some(r => r.url === h.url && r.at >= (h.added ?? 0)));

  const mergedByUrl = new Map<string, HandoffSavedHub>(
    withoutRemoved(localHubs).map(h => [h.url, { ...h }]),
  );
  for (const h of withoutRemoved(incoming)) {
    const mine = mergedByUrl.get(h.url);
    if (mine) {
      if (!mine.name && h.name) mine.name = h.name;
      if (!mine.label && h.label) mine.label = h.label;
      if ((h.added ?? 0) > (mine.added ?? 0)) {
        if (h.added !== undefined) mine.added = h.added;
      }
    } else if (mergedByUrl.size < MAX_HANDOFF_HUBS) {
      mergedByUrl.set(h.url, { ...h });
    }
  }

  const merged = Array.from(mergedByUrl.values());
  const keptRemoved = newestHandoffRemoved(removed.filter(r => !mergedByUrl.has(r.url)));
  const keptHubs = cleanHandoffHubs(merged);
  try {
    if (keptRemoved.length) localStorage.setItem(HUBS_REMOVED_KEY, JSON.stringify(keptRemoved));
    else localStorage.removeItem(HUBS_REMOVED_KEY);
    localStorage.setItem(HUBS_STORAGE_KEY, JSON.stringify(keptHubs));
  } catch {
    // storage blocked or full
  }
  try {
    if (typeof window !== "undefined" && typeof window.dispatchEvent === "function" && typeof StorageEvent === "function") {
      window.dispatchEvent(new StorageEvent("storage", { key: HUBS_STORAGE_KEY }));
    }
  } catch {
    // synthetic or restricted environment
  }
}

let closeRequestHandler: (() => boolean) | undefined;

if (process.isMainFrame && typeof ipcRenderer.on === "function") {
  ipcRenderer.on("desktop:hubs-handoff", (_event: Electron.IpcRendererEvent, entries: unknown) => {
    applyHubsHandoff(entries);
  });
  ipcRenderer.on("desktop:close-request", (_event: Electron.IpcRendererEvent, requestId: unknown) => {
    if (typeof requestId !== "number" || !Number.isSafeInteger(requestId) || requestId <= 0) return;
    let handled = false;
    if (closeRequestHandler) {
      try {
        handled = closeRequestHandler() === true;
      } catch {
        handled = false;
      }
    }
    ipcRenderer.send("desktop:close-request-reply", requestId, handled);
  });
}

function readVerifiedHtmlSandbox(): DesktopHtmlSandbox | undefined {
  let raw: unknown;
  try {
    raw = ipcRenderer.sendSync("desktop:html-sandbox-status");
  } catch {
    return undefined;
  }
  if (!raw || typeof raw !== "object") return undefined;
  const status = raw as Partial<DesktopHtmlSandboxStatus>;
  if (
    status.mode !== "electron-webrequest" ||
    status.verified !== true ||
    typeof status.frameMarker !== "string" ||
    status.frameMarker.length === 0 ||
    status.partition !== "persona-assistant-html"
  ) {
    return undefined;
  }
  return Object.freeze({
    mode: status.mode,
    verified: true,
    frameMarker: status.frameMarker,
    partition: status.partition,
    openDetached(options: DesktopHtmlSandboxOpenOptions) {
      return ipcRenderer.invoke("desktop:html-sandbox-open", options);
    },
    updateDetached(options: DesktopHtmlSandboxUpdateOptions) {
      return ipcRenderer.invoke("desktop:html-sandbox-update", options);
    },
    closeDetached(id?: string) {
      return ipcRenderer.invoke("desktop:html-sandbox-close", id);
    },
    onEvent(callback: (event: DesktopHtmlSandboxEvent) => void): () => void {
      const listener = (_event: Electron.IpcRendererEvent, event: DesktopHtmlSandboxEvent) => callback(event);
      ipcRenderer.on("desktop:html-sandbox-event", listener);
      return () => { ipcRenderer.removeListener("desktop:html-sandbox-event", listener); };
    },
  });
}

const htmlSandbox = readVerifiedHtmlSandbox();
const portTunnel = Object.freeze({
  open(request: DesktopPortTunnelRequest): Promise<DesktopPortTunnelResult> {
    return ipcRenderer.invoke("desktop:port-tunnel-open", request)
      .catch(() => ({ ok: false, reason: "unavailable" as const })) as Promise<DesktopPortTunnelResult>;
  },
  close(request: DesktopPortTunnelRequest): Promise<void> {
    return ipcRenderer.invoke("desktop:port-tunnel-close", request).catch(() => undefined) as Promise<void>;
  },
  closeIfUnused(request: DesktopPortTunnelRequest): Promise<void> {
    return ipcRenderer.invoke("desktop:port-tunnel-close-if-unused", request).catch(() => undefined) as Promise<void>;
  },
}) satisfies DesktopPortTunnel;
const terminalLocal = Object.freeze({
  prepare(target) {
    return ipcRenderer.invoke("desktop:terminal-local-prepare", target)
      .catch(() => ({ ok: false, reason: "unavailable" }));
  },
  confirm(handle, commitment) {
    return ipcRenderer.invoke("desktop:terminal-local-confirm", handle, commitment)
      .catch(() => ({ ok: false, reason: "closed" }));
  },
  read(handle) {
    return ipcRenderer.invoke("desktop:terminal-local-read", handle)
      .catch(() => ({ frames: [], closed: true, reason: "closed" }));
  },
  close(handle) {
    return ipcRenderer.invoke("desktop:terminal-local-close", handle).catch(() => undefined);
  },
} satisfies DesktopTerminalLocal);
const api = Object.freeze({
  hubBadges(): Readonly<Record<string, number>> { return ipcRenderer.sendSync("desktop:hub-badges") ?? {}; },
  onHubBadgesChange(callback: (badges: Readonly<Record<string, number>>) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, badges: Readonly<Record<string, number>>) => callback(badges);
    ipcRenderer.on("desktop:hub-badges-changed", listener);
    return () => ipcRenderer.removeListener("desktop:hub-badges-changed", listener);
  },
  version: 1,
  switchHub(url: string, options?: { readonly managerId?: string }) { return ipcRenderer.invoke("desktop:switch-hub", url, options); },
  setHubRoster(report: DesktopHubRosterReport) { ipcRenderer.send("desktop:hub-roster", report); },
  hubRosters(): readonly DesktopHubRosterEntry[] { return ipcRenderer.sendSync("desktop:hub-rosters") ?? []; },
  onHubRostersChange(callback: (rosters: readonly DesktopHubRosterEntry[]) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, rosters: readonly DesktopHubRosterEntry[]) => callback(rosters);
    ipcRenderer.on("desktop:hub-rosters-changed", listener);
    return () => ipcRenderer.removeListener("desktop:hub-rosters-changed", listener);
  },
  onSelectManager(callback: (managerId: string) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, managerId: string) => { if (typeof managerId === "string") callback(managerId); };
    ipcRenderer.on("desktop:select-manager", listener);
    ipcRenderer.send("desktop:select-manager-ready");
    return () => ipcRenderer.removeListener("desktop:select-manager", listener);
  },
  syncKnownHubs(entries: readonly DesktopKnownHubEntry[]) { ipcRenderer.send("desktop:known-hubs", entries); },
  reportHubSession(report: DesktopHubSessionReport) { ipcRenderer.send("desktop:hub-session", report); },
  async takeHubSignIn(): Promise<string | undefined> {
    const token: unknown = await ipcRenderer.invoke("desktop:hub-sign-in-take").catch(() => undefined);
    return typeof token === "string" && token ? token : undefined;
  },
  async forgetHubSignIn(rejectedToken?: string): Promise<void> {
    await ipcRenderer.invoke("desktop:hub-sign-in-forget", rejectedToken).catch(() => undefined);
  },
  pairHub(link: string, options?: DesktopPairHubOptions): Promise<DesktopSwitchHubResult> {
    return ipcRenderer.invoke("desktop:pair-hub", link, options);
  },
  hubGroups(): readonly DesktopHubGroup[] { return ipcRenderer.sendSync("desktop:hub-groups") ?? []; },
  onHubGroupsChange(callback: (groups: readonly DesktopHubGroup[]) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, groups: readonly DesktopHubGroup[]) => callback(groups);
    ipcRenderer.on("desktop:hub-groups-changed", listener);
    return () => ipcRenderer.removeListener("desktop:hub-groups-changed", listener);
  },
  dictationSupported() { return ipcRenderer.sendSync("desktop:dictation-supported") === true; },
  startDictation(options?: { readonly lang?: string }) { return ipcRenderer.invoke("desktop:dictation-start", options); },
  stopDictation() { ipcRenderer.send("desktop:dictation-stop"); },
  cancelDictation() { ipcRenderer.send("desktop:dictation-cancel"); },
  onDictationEvent(callback: (event: DesktopDictationEvent) => void) {
    const listener = (_event: Electron.IpcRendererEvent, event: DesktopDictationEvent) => callback(event);
    ipcRenderer.on("desktop:dictation-event", listener);
    return () => { ipcRenderer.removeListener("desktop:dictation-event", listener); };
  },
  meetingTranscribeSupported() { return ipcRenderer.sendSync("desktop:meeting-transcribe-supported") === true; },
  startMeetingTranscription(options?: { readonly lang?: string }) { return ipcRenderer.invoke("desktop:meeting-transcribe-start", options); },
  pauseMeetingTranscription(paused: boolean) { ipcRenderer.send("desktop:meeting-transcribe-pause", paused); },
  stopMeetingTranscription() { ipcRenderer.send("desktop:meeting-transcribe-stop"); },
  cancelMeetingTranscription() { ipcRenderer.send("desktop:meeting-transcribe-cancel"); },
  onMeetingTranscriptionEvent(callback: (event: DesktopMeetingTranscriptionEvent) => void) {
    const listener = (_event: Electron.IpcRendererEvent, event: DesktopMeetingTranscriptionEvent) => callback(event);
    ipcRenderer.on("desktop:meeting-transcribe-event", listener);
    return () => { ipcRenderer.removeListener("desktop:meeting-transcribe-event", listener); };
  },
  platform: process.platform,
  deviceName: "Persona desktop",
  setBadge(count: number) { ipcRenderer.send("desktop:badge", count); },
  notificationPermission(): string { return ipcRenderer.sendSync("desktop:notification-permission"); },
  notify(notification: DesktopNotification): boolean {
    return ipcRenderer.sendSync("desktop:notify", notification) === true;
  },
  closeNotification(tag: string) { ipcRenderer.send("desktop:notification-close", tag); },
  clearNotifications() { ipcRenderer.send("desktop:notifications-clear"); },
  onOpenNotification(callback: (route: string) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, route: string) => callback(route);
    ipcRenderer.on("desktop:notification-open", listener);
    ipcRenderer.send("desktop:notification-listening");
    return () => { ipcRenderer.removeListener("desktop:notification-open", listener); };
  },
  desktopPresence(): DesktopPresence { return ipcRenderer.sendSync("desktop:presence"); },
  onLocateInSidebar(callback: () => void): () => void {
    const listener = () => callback();
    ipcRenderer.on("desktop:locate-in-sidebar", listener);
    return () => { ipcRenderer.removeListener("desktop:locate-in-sidebar", listener); };
  },
  onCloseRequest(callback: () => boolean): () => void {
    if (!process.isMainFrame) return () => {};
    closeRequestHandler = callback;
    return () => {
      if (closeRequestHandler === callback) closeRequestHandler = undefined;
    };
  },
  onPresenceChange(callback: (presence: DesktopPresence) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, presence: DesktopPresence) => callback(presence);
    ipcRenderer.on("desktop:presence-changed", listener);
    return () => { ipcRenderer.removeListener("desktop:presence-changed", listener); };
  },
  setLaunchAtLogin(enabled: boolean) { return ipcRenderer.invoke("desktop:login-set", enabled); },
  getLaunchAtLogin() { return ipcRenderer.invoke("desktop:login-get"); },
  openLocalSettings() { ipcRenderer.send("desktop:open-local-settings"); },
  openExternalURL(url: string) {
    return ipcRenderer.invoke("desktop:open-external-url", url) as Promise<DesktopOpenExternalResult>;
  },
  getIsland() { return ipcRenderer.invoke("desktop:island-get"); },
  setIslandEnabled(enabled: boolean) { return ipcRenderer.invoke("desktop:island-set", enabled); },
  setIslandState(state: DesktopIslandState) { ipcRenderer.send("desktop:island-state", state); },
  setDevDiagnostics(on: boolean) { return ipcRenderer.invoke("desktop:dev-diagnostics-set", on); },
  readDevDiagnostics() { return ipcRenderer.invoke("desktop:dev-diagnostics-read"); },
  windowChrome(): DesktopWindowChrome { return ipcRenderer.sendSync("desktop:window-chrome"); },
  onWindowChromeChange(callback: (chrome: DesktopWindowChrome) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, chrome: DesktopWindowChrome) => callback(chrome);
    ipcRenderer.on("desktop:window-chrome-changed", listener);
    return () => { ipcRenderer.removeListener("desktop:window-chrome-changed", listener); };
  },
  setSurfaceStyle(style: DesktopSurfaceStyle) { ipcRenderer.send("desktop:surface-style", style); },
  setThemeSource(theme: DesktopThemeSource) { ipcRenderer.send("desktop:theme-source", theme); },
  setLive(live: DesktopLive) { ipcRenderer.send("desktop:live", live); },
  onLiveAction(callback: (action: DesktopLiveAction) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, action: DesktopLiveAction) => callback(action);
    ipcRenderer.on("desktop:live-action", listener);
    return () => { ipcRenderer.removeListener("desktop:live-action", listener); };
  },
  // the main process grants the page's screen share (display-capture.ts, #21411); the system's sound comes with it on
  // Windows only
  displayCapture() { return { sound: process.platform === "win32" }; },
  ring(ring: DesktopRing) { ipcRenderer.send("desktop:ring", ring); },
  stopRing(id: string) { ipcRenderer.send("desktop:ring-stop", id); },
  onRingAction(callback: (id: string, action: DesktopRingAction) => void): () => void {
    const listener = (_event: Electron.IpcRendererEvent, id: string, action: DesktopRingAction) => callback(id, action);
    ipcRenderer.on("desktop:ring-action", listener);
    return () => { ipcRenderer.removeListener("desktop:ring-action", listener); };
  },
  ...(htmlSandbox ? { htmlSandbox } : {}),
  ...(process.isMainFrame ? { portTunnel } : {}),
  ...(process.platform === "darwin" && process.isMainFrame ? { terminalLocal } : {}),
} satisfies DesktopBridge);

contextBridge.exposeInMainWorld("personaDesktop", api);
