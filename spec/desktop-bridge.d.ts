/**
 * The versioned boundary between the hub-hosted web renderer and its optional Electron shell.
 *
 * This file is types only. Both sides import it with `import type`; it emits no runtime module and owns no IPC.
 * The desktop may be older than the web it loads: version 1 is additive only. The web must feature-detect a method
 * added after an older shell before calling it. An incompatible change increments `version` and needs a migration path.
 */
export interface DesktopNotification {
  readonly title: string;
  readonly body: string;
  readonly tag: string;
  /** Existing BASE-prefixed SPA path, never a complete remote URL. */
  readonly route: string;
  readonly silent?: boolean;
  readonly ix?: string;
}

export interface DesktopPresence {
  readonly active: boolean;
  readonly notifies: boolean;
}

export interface DesktopLaunchAtLogin {
  readonly enabled: boolean;
  readonly requiresApproval?: boolean;
}

/** The island at the MacBook notch (#7669): whether this shell can draw it here (macOS) and whether it is on. */
export interface DesktopIsland {
  readonly supported: boolean;
  readonly enabled: boolean;
}

/** One row of the island's list, its words already in the user's language. */
export interface DesktopIslandRow {
  readonly title: string;
  /** `needs_you`, `working` or `unread`: the color and symbol of its mark. */
  readonly state: string;
  /** The state's name, as the Agents list says it. */
  readonly label: string;
  /** The line the Agents list shows under it, "" when none. */
  readonly line: string;
  /** Existing BASE-prefixed SPA path, as a notification's. */
  readonly route: string;
}

/** What the island shows: the Agents by state as the Agents list counts them, and the first rows, most urgent first. */
export interface DesktopIslandState {
  readonly needsYou: number;
  readonly working: number;
  readonly unread: number;
  readonly rows: readonly DesktopIslandRow[];
  /** What the pill says to VoiceOver: "2 need you, 3 working". */
  readonly summary: string;
}

/** A call going on in the page (#21379): who it is with, in the user's language, and whether its microphone is off. */
export interface DesktopLiveCall {
  readonly name: string;
  readonly muted: boolean;
  /** When it started (epoch ms), for the island's clock (#21418); absent from pages before it. */
  readonly since?: number;
}

/** A meeting the page records (#21379): its name and whether it is paused. */
export interface DesktopLiveRecording {
  readonly name: string;
  readonly paused: boolean;
}

/** What the page keeps live and what it can start (#21379, docs/desktop/desktop.md "Calls and meetings"): the shell
 *  keeps the computer awake while a call or a recording is live, offers their actions in the tray and asks before
 *  quitting. `offers`: the tray's Call Persona and Start Meeting, while the page can act on them. */
export interface DesktopLive {
  readonly call?: DesktopLiveCall;
  readonly recording?: DesktopLiveRecording;
  readonly offers: { readonly call: boolean; readonly meeting: boolean };
}

/** A tray entry the page acts on. */
export type DesktopLiveAction = "call" | "start-meeting" | "mute" | "unmute" | "hang-up" | "stop-recording" | "pause-recording" | "resume-recording";

/** A call ringing in the page (#21403): its id, what the notification says and its buttons' words, in the user's
 *  language. */
export interface DesktopRing {
  readonly id: string;
  readonly title: string;
  readonly body: string;
  readonly answer: string;
  readonly decline: string;
}

/** What the person did with a ringing call's notification: its Answer or Decline, or a click on it (open). */
export type DesktopRingAction = "answer" | "decline" | "open";

/** Window frame state for the macOS unified titlebar (#16607). */
export interface DesktopWindowChrome {
  readonly unifiedTitlebar: boolean;
  readonly fullScreen: boolean;
  readonly focused: boolean;
}

/** Optional macOS window surface style synced with Settings › Advanced › Appearance. */
export type DesktopSurfaceStyle = "default" | "liquid-glass";

/** Web appearance choice synced with Electron nativeTheme.themeSource so macOS vibrancy matches the page (#16776). */
export type DesktopThemeSource = "system" | "light" | "dark";

export type DesktopDictationErrorCode = "not-allowed" | "speech-denied" | "audio-capture" | "unavailable" | "failed";
export type DesktopDictationEvent =
  | { readonly type: "ready" }
  | { readonly type: "level"; readonly rms: number }
  | { readonly type: "transcript"; readonly text: string; readonly final: boolean }
  | { readonly type: "done"; readonly text: string }
  | { readonly type: "error"; readonly code: DesktopDictationErrorCode; readonly message?: string };

/** On-device meeting transcription error codes emitted by the macOS native helper. */
export type DesktopMeetingTranscriptionErrorCode =
  | "not-allowed"
  | "speech-denied"
  | "audio-capture"
  | "model-unavailable"
  | "unavailable"
  | "failed";

/** Streaming events from the macOS on-device meeting transcription helper (seconds relative to recording start). */
export type DesktopMeetingTranscriptionEvent =
  | { readonly type: "ready" }
  | { readonly type: "level"; readonly rms: number }
  | { readonly type: "interim"; readonly start: number; readonly end: number; readonly text: string }
  | { readonly type: "line"; readonly start: number; readonly end: number; readonly text: string }
  | { readonly type: "error"; readonly code: DesktopMeetingTranscriptionErrorCode; readonly message?: string }
  | { readonly type: "ended" };

/** Display modes supported by the detached Tier 1 WebContentsView host. */
export type DesktopHtmlSandboxDisplayMode = "side_panel" | "fullscreen";

/** Bounds of a detached Tier 1 HTML sandbox view in CSS pixels relative to the hub window's content area. */
export interface DesktopHtmlSandboxBounds {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

/** Input to open a detached Tier 1 HTML card inside the non-persistent memory partition. */
export interface DesktopHtmlSandboxOpenOptions {
  /** Caller-chosen unique identifier for this detached view. */
  readonly id: string;
  readonly displayMode: DesktopHtmlSandboxDisplayMode;
  /** Self-contained HTML document rendered in the isolated partition. */
  readonly html: string;
  /** Per-instance nonce echoed on every bridge and lifecycle event from this view. */
  readonly nonce: string;
  readonly bounds: DesktopHtmlSandboxBounds;
  readonly dark?: boolean;
}

/** Incremental update for an already open detached Tier 1 HTML view. */
export interface DesktopHtmlSandboxUpdateOptions {
  readonly id: string;
  readonly html?: string;
  readonly bounds?: DesktopHtmlSandboxBounds;
  readonly displayMode?: DesktopHtmlSandboxDisplayMode;
  readonly dark?: boolean;
  readonly visible?: boolean;
}

export interface DesktopHtmlSandboxResult {
  readonly ok: boolean;
  readonly error?: string;
}

/** Bridge and lifecycle events emitted by a detached Tier 1 HTML view back to the hub renderer. */
export type DesktopHtmlSandboxEvent =
  | { readonly id: string; readonly nonce: string; readonly kind: "reply"; readonly text: string }
  | { readonly id: string; readonly nonce: string; readonly kind: "open"; readonly url: string }
  | { readonly id: string; readonly nonce: string; readonly kind: "resize"; readonly height: number }
  | { readonly id: string; readonly nonce: string; readonly kind: "crashed"; readonly reason: string }
  | { readonly id: string; readonly nonce: string; readonly kind: "closed" };

/** Verification status of the Electron Tier 1 native HTML sandbox (ADR-2). */
export interface DesktopHtmlSandboxStatus {
  readonly mode: "electron-webrequest";
  readonly verified: boolean;
  /** Prefix for inline sandboxed iframe `name` attributes (complementing `about:srcdoc` detection). */
  readonly frameMarker: string;
  /** Non-persistent memory-only partition isolated from the hub's persistent session. */
  readonly partition: "persona-assistant-html";
}

/** Electron Tier 1 native HTML sandbox capability and detached `side_panel` / `fullscreen` view lifecycle. */
export interface DesktopHtmlSandbox extends DesktopHtmlSandboxStatus {
  openDetached(options: DesktopHtmlSandboxOpenOptions): Promise<DesktopHtmlSandboxResult>;
  updateDetached(options: DesktopHtmlSandboxUpdateOptions): Promise<DesktopHtmlSandboxResult>;
  closeDetached(id?: string): Promise<void>;
  onEvent(callback: (event: DesktopHtmlSandboxEvent) => void): () => void;
}

export interface DesktopTerminalLocalTarget {
  /** The canonical ID of the machine running the terminal. */
  machineId: string;
  /** The exact Hub subscription ID, including the `pane:` prefix for a standalone pane. */
  sessionId: string;
  /** When supplied for a standalone pane, this must match the address after the `pane:` prefix. */
  paneAddress?: string;
}

/** Output for the handle's session. Data is standard base64 of the VT bytes. */
export interface DesktopTerminalLocalFrame {
  epoch: string;
  seq: number;
  full: boolean;
  cols: number;
  rows: number;
  data: string;
}

/** One loopback port tunnel request: an owned machine and the TCP port on it. Never a URL or credential. */
export interface DesktopPortTunnelRequest {
  readonly machineId: string;
  readonly port: number;
}

/** Why a loopback port tunnel was not opened. No credential, signed URL or target URL is included. */
export type DesktopPortTunnelError = "invalid" | "denied" | "unavailable" | "limit" | "failed";

/**
 * Result of opening a loopback port tunnel. `localPort` listens on 127.0.0.1 only. `reused` is false only for the
 * call that created the listener; older shells omit it, so the web treats an absent value as shared.
 */
export type DesktopPortTunnelResult =
  | { readonly ok: true; readonly localPort: number; readonly reused?: boolean }
  | { readonly ok: false; readonly reason: DesktopPortTunnelError };

/**
 * Desktop automatic loopback port tunnel (cross-machine link routing PR3): forwards one 127.0.0.1 ephemeral port to
 * an owned machine's allowed port through the Hub port stream (`ports/{port}/connect` + `port.dial`). Additive and
 * optional; older shells omit it and the web falls back to the in-app remote browser preview.
 */
export interface DesktopPortTunnel {
  open(request: DesktopPortTunnelRequest): Promise<DesktopPortTunnelResult>;
  /** Stops the tunnel for this machine and port; repeated calls have no effect. */
  close(request: DesktopPortTunnelRequest): Promise<void>;
  /**
   * Stops the tunnel only when this open never got shared: no other caller reused it, no active local TCP connection
   * holds it and no reuse refresh is in flight. Optional so the web keeps working with older shells.
   */
  closeIfUnused?(request: DesktopPortTunnelRequest): Promise<void>;
}

export interface DesktopTerminalLocal {
  /** Reserves a Node socket. Use the nonce and machine ID for the existing Hub terminal authorization. */
  prepare(target: DesktopTerminalLocalTarget): Promise<
    | { ok: true; handle: string; nonce: string; machineId: string }
    | { ok: false; reason: "not_local" | "unavailable" | "unsupported" | "denied" | "timeout" }
  >;
  /** The Hub's unpadded base64url SHA-256 commitment for this reservation. */
  confirm(handle: string, commitment: string): Promise<
    | { ok: true }
    | { ok: false; reason: "mismatch" | "denied" | "closed" | "timeout" | "invalid_handle" }
  >;
  /** Waits for a bounded batch. A second outstanding read is refused without consuming the first read. */
  read(handle: string): Promise<{ frames: DesktopTerminalLocalFrame[]; closed?: boolean; reason?: string }>;
  /** Releases a handle. Repeated calls have no effect. */
  close(handle: string): Promise<void>;
}

export interface DesktopSwitchHubResult {
  readonly ok: boolean;
  readonly cancelled?: boolean;
  readonly error?: string;
}
export type DesktopHubPhase = "online" | "connecting" | "offline";
export interface DesktopHubAssistant {
  readonly id: string; readonly name: string; readonly isDefault: boolean; readonly online: boolean;
  readonly installing?: string; readonly statusLine: string; readonly host?: string;
  readonly tone: "green" | "grey" | "accent"; readonly badge: number; readonly current?: boolean;
}
export interface DesktopHubRosterReport {
  readonly hubName?: string; readonly phase: DesktopHubPhase; readonly hasRoster: boolean;
  readonly defaultId?: string; readonly assistants: readonly DesktopHubAssistant[]; readonly totalBadge: number;
}
export interface DesktopHubRosterEntry extends DesktopHubRosterReport {
  readonly url: string; readonly aliases: readonly string[]; readonly label: string;
}
export interface DesktopSwitchHubOptions { readonly managerId?: string; }
export type DesktopKnownHubEntry =
  | { readonly url: string; readonly name?: string; readonly label?: string; readonly added?: number }
  | { readonly removed: string; readonly at: number };

export interface DesktopMeshHubReport {
  readonly hubId: string;
  readonly name?: string;
  readonly online: boolean;
  readonly self: boolean;
  readonly center: boolean;
  readonly endpoints: readonly string[];
  readonly tlsPort?: number;
  readonly fp?: string;
  readonly fpNext?: string;
}
export interface DesktopHubSessionReport {
  readonly hubId: string;
  readonly hubName?: string;
  readonly endpoints: readonly string[];
  readonly tlsPort?: number;
  readonly fp?: string;
  readonly fpNext?: string;
  readonly mesh: readonly DesktopMeshHubReport[];
  readonly deviceToken?: string;
}
export interface DesktopPairHubOptions {
  readonly label?: string;
  readonly knownHubs?: readonly DesktopKnownHubEntry[];
}
export interface DesktopHubGroupAddress {
  readonly url: string;
  readonly source: "paired" | "manual" | "mesh";
  readonly enabled: boolean;
  readonly online: boolean;
  readonly inUse: boolean;
  readonly member?: boolean;
  readonly memberName?: string;
}
export interface DesktopHubGroup {
  readonly url: string;
  readonly hubId?: string;
  readonly hubName?: string;
  readonly current: boolean;
  readonly activeUrl?: string;
  readonly members: number;
  readonly addresses: readonly DesktopHubGroupAddress[];
}

export interface DesktopOpenExternalResult {
  readonly ok: boolean;
  readonly error?: "invalid" | "denied" | "unavailable" | "failed";
}

export interface DesktopBridge {
  /** Counts for retained Hubs, keyed by normalized Hub base address. Absent in older version-1 shells. */
  hubBadges?(): Readonly<Record<string, number>>;
  /** Retained Hub badge changes. Absent in older version-1 shells. */
  onHubBadgesChange?(callback: (badges: Readonly<Record<string, number>>) => void): () => void;
  /** Replace the hub window in its own persistent session. Absent in older version-1 shells. */
  switchHub?(url: string, options?: DesktopSwitchHubOptions): Promise<DesktopSwitchHubResult>;
  setHubRoster?(report: DesktopHubRosterReport): void;
  hubRosters?(): readonly DesktopHubRosterEntry[];
  onHubRostersChange?(callback: (rosters: readonly DesktopHubRosterEntry[]) => void): () => void;
  onSelectManager?(callback: (managerId: string) => void): () => void;
  syncKnownHubs?(entries: readonly DesktopKnownHubEntry[]): void;
  reportHubSession?(report: DesktopHubSessionReport): void;
  takeHubSignIn?(): Promise<string | undefined>;
  forgetHubSignIn?(rejectedToken?: string): Promise<void>;
  pairHub?(link: string, options?: DesktopPairHubOptions): Promise<DesktopSwitchHubResult>;
  hubGroups?(): readonly DesktopHubGroup[];
  onHubGroupsChange?(callback: (groups: readonly DesktopHubGroup[]) => void): () => void;
  dictationSupported?(): boolean;
  startDictation?(options?: { readonly lang?: string }): Promise<{ readonly ok: boolean; readonly error?: DesktopDictationErrorCode }>;
  stopDictation?(): void;
  cancelDictation?(): void;
  onDictationEvent?(callback: (event: DesktopDictationEvent) => void): () => void;
  /** On-device meeting transcription helper on macOS; absent in older shells and non-macOS builds. */
  meetingTranscribeSupported?(): boolean;
  startMeetingTranscription?(options?: { readonly lang?: string }): Promise<{ readonly ok: boolean; readonly error?: DesktopMeetingTranscriptionErrorCode }>;
  pauseMeetingTranscription?(paused: boolean): void;
  stopMeetingTranscription?(): void;
  cancelMeetingTranscription?(): void;
  onMeetingTranscriptionEvent?(callback: (event: DesktopMeetingTranscriptionEvent) => void): () => void;
  readonly version: 1;
  readonly platform: string;
  readonly deviceName: string;
  /** Triggered from the macOS View menu to locate the active conversation in the sidebar. Absent in older shells. */
  onLocateInSidebar?(callback: () => void): () => void;
  /** Called on macOS when Cmd+W is pressed in the main Hub window; return true if an in-page pane was closed. Absent in older shells. */
  onCloseRequest?(callback: () => boolean): () => void;
  notificationPermission(): string;
  setBadge(count: number): void;
  /** false keeps the existing browser notification fallback. */
  notify(notification: DesktopNotification): boolean;
  closeNotification(tag: string): void;
  clearNotifications(): void;
  onOpenNotification(callback: (route: string) => void): () => void;
  desktopPresence(): DesktopPresence;
  onPresenceChange(callback: (presence: DesktopPresence) => void): () => void;
  setLaunchAtLogin(enabled: boolean): Promise<DesktopLaunchAtLogin>;
  getLaunchAtLogin(): Promise<DesktopLaunchAtLogin>;
  /** Opens the shell-owned local options window. Older shells omit this additive capability. */
  openLocalSettings?(): void;
  /** Opens a validated http(s) URL in the system browser. Older shells omit this additive capability. */
  openExternalURL?(url: string): Promise<DesktopOpenExternalResult>;
  /** The notch island (#7669); absent in shells before it. */
  getIsland?(): Promise<DesktopIsland>;
  setIslandEnabled?(enabled: boolean): Promise<DesktopIsland>;
  /** The island's state; the shell keeps the latest and ignores it while the island is off. */
  setIslandState?(state: DesktopIslandState): void;
  /** Developing Persona (#9675): the shell records its main process while the page's switch is on; off deletes what it
   *  kept. Absent in shells before it. */
  setDevDiagnostics?(on: boolean): Promise<{ on: boolean }>;
  /** What the shell kept, as JSON lines of code-chosen words and numbers, and how many crash dumps it has kept on this
   *  computer since (counted, never read). */
  readDevDiagnostics?(): Promise<{ lines: string[]; crashDumps: number }>;
  /** Unified macOS titlebar window state (#16607); absent in older shells. */
  windowChrome?(): DesktopWindowChrome;
  onWindowChromeChange?(callback: (chrome: DesktopWindowChrome) => void): () => void;
  /** Syncs the optional macOS Liquid Glass vibrancy with Settings › Advanced › Appearance (#16607). */
  setSurfaceStyle?(style: DesktopSurfaceStyle): void;
  /** Syncs Electron nativeTheme.themeSource with the web theme so macOS vibrancy and window backing match (#16776). */
  setThemeSource?(theme: DesktopThemeSource): void;
  /** What the page keeps live (#21379); the shell keeps the latest. Absent in shells before it. */
  setLive?(live: DesktopLive): void;
  /** The tray entries the user picked, for the page to act on. Absent in shells before it. */
  onLiveAction?(callback: (action: DesktopLiveAction) => void): () => void;
  /** The app shares the screen with the page's getDisplayMedia (#21411), and whether the system's sound comes with it
   *  (Windows; macOS gives the picture only). Absent in shells before it, which share nothing. */
  displayCapture?(): { readonly sound: boolean };
  /** A call rings (#21403): a notification with Answer and Decline, the Dock bouncing (the taskbar flashing on Windows),
   *  and the window shown in front without taking the keyboard. Absent in shells before it. */
  ring?(ring: DesktopRing): void;
  /** The call `id` stopped ringing (answered here or elsewhere, declined, missed): its notification and bounce go. */
  stopRing?(id: string): void;
  /** What the person did with a ringing call's notification, for the page to answer or decline as its own buttons do. */
  onRingAction?(callback: (id: string, action: DesktopRingAction) => void): () => void;
  /**
   * Electron Tier 1 native HTML sandbox (ADR-2): exposed only when main-process `will-frame-navigate` and
   * `webRequest.onBeforeRequest` guards are installed and verified. When absent (or `verified !== true`), the web
   * renderer falls back automatically to Lane 2A.
   */
  readonly htmlSandbox?: DesktopHtmlSandbox;
  /** Automatic loopback port tunnel to another owned machine's allowed port. Absent in older shells. */
  readonly portTunnel?: DesktopPortTunnel;
  /** Read-only terminal output for a local Node. Available on macOS shells that support the bridge. */
  readonly terminalLocal?: DesktopTerminalLocal;
}
