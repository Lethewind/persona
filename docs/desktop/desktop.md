# Desktop app and Persona Link

This guide covers the [Electron app](../../desktop/) for macOS and Windows, which is the sole desktop client and loads the hub's web app.
The former Loom-based native macOS client was removed in #45641 ([historical plan](../archive/apple/plan-loom-mac.md)).
The desktop app is separate from [Persona Link](../operations/link.md), which connects a computer to the hub.

## Two independent installations

**Persona desktop** is for everyone who wants to chat and use Agents on any computer. It needs no local node and no Persona Link. It supplies the existing web sign-in and screens, native notifications, the existing Needs-you badge, desktop presence, single-instance behavior, window-state restoration, deep links, a tray with close-to-background behavior, a visible launch-at-login setting and public-release update wiring.

**Persona Link** is only for a computer whose Agents the hub should reach. It stands alone: its CLI and service, and its own Mac menu bar App and Windows tray for pairing and the connection, need nothing from the desktop app, including on Linux and headless computers ([link.md](../operations/link.md), "Tray and menu bar App"). The connector owns the hub connection, node-service management and the Persona Screen recording helper.

When an installed Link is present, the desktop's local setup page can show its redacted status and offer fixed operations for pairing, reconnect and node-service installation. Link remains a separate install; the desktop app never silently installs a background service or bundles one as a prerequisite. When it is absent, those controls are disabled and the page offers the separate installation guide.

After sign-in, **Settings › General › Desktop options and Persona Link** opens that same local options window through the additive `openLocalSettings` bridge capability. A normal browser and an older desktop without the method do not show the entry. The hub renderer can request only that the window open: it receives no Link command, local status, hub address or credential. The separate local window retains its own origin-checked preload for the fixed operations. Merely opening or closing it does not navigate or destroy the signed-in hub window. If the person explicitly chooses **Continue** for a different hub, the shell waits for the old hub window to close and creates a new window with that hub's own persistent session; merely saving the global address cannot leave the old page denied by IPC. The acceptance smoke checks both boundaries, the absent-Link explanation and the second hub's sign-in; it does not perform real pairing.

If a saved hub cannot be reached at launch, the shell keeps its address, generation and persistent per-hub session instead of treating the profile as a new install. The same local setup window shows a plain connection failure with **Retry** and **Local settings**. Retry submits the unchanged address through the existing validated setup bridge and persists nothing when the load fails; Local settings reveals the existing form and desktop options. Closing setup during a pending attempt retires that attempt without reopening a window, and quitting cannot reopen recovery. Closing the onboarding or recovery setup window when no signed-in hub window exists quits the app cleanly instead of reopening setup. A late failure from an older generation cannot clear a replacement hub or its IPC owner.

During first-run setup, entering an explicit pairing link (`persona://pair?…`), a `POST /api/v1/auth/pair-codes` JSON reply, or a hub URL carrying a token (`#token=…` or `?token=…`) extracts the hub address, passes the token through the existing `#token=` web sign-in path in one step, and avoids a second sign-in prompt. When a pairing link or JSON reply includes both `hub` and repeatable `via` member addresses (`#19592`), the shell probes `url`, `alt`, and `via` concurrently via unauthenticated `GET /api/v1/health` (accepting `hub_id == hub` or a member's `center.hub_id == hub`, preferring the primary hub within a 1.5 s grace window), rejects mismatched hubs without sending the token, and saves the candidate list alongside the primary hub address so cold starts and connectivity failures fall back to a reachable member and recheck the primary hub every 5 minutes (and on resume/unlock/show) to switch back once it recovers. Legacy links without `via` or `hub` stay on the direct path unchanged. A `via` address with a parallel `via_fp` is trusted only when its certificate matches that member's own fingerprint, never the primary's `fp`; one without `via_fp` uses system trust. `fp_next` and `via_fp_next` name the key each server announced as its next one, and either key is accepted during the change.

## Existing web behavior

On Mac, people reviewing generated files can right-click a machine file link or the video itself (#30475).
A regular click still opens the existing preview. Browser playback opens the Hub file page in the default
browser, which signs in separately if needed. The default player and Show in Finder act on the original
file only when the installed node identifies this Mac as the file's computer. Finder also works on other
regular files. A missing or remote file never falls through to a matching path on this Mac.
The shell handles the native menu in the main Hub window without adding a renderer API for opening paths.

- The desktop loads only the configured hub origin (including its reverse-proxy prefix). Other HTTP/HTTPS links open in the system browser. A hub page meant for a new window (`target="_blank"`, `window.open`) loads in the same window, except Hub Admin (the hub's `/admin` pages, [admin.md](../operations/admin.md)): the Assistant window sends it, as a new window or as its own navigation, to one admin window beside it, so the Assistant keeps its page (#16992). A second admin link shows that window again, on the link's page. It has the hub's session (its sign-in, TLS pin and permissions), no preload and the system's standard title bar, and closes with the Assistant window (`src/hub-links.ts`). Authentication, service-worker permission actions, notification text/tags/deduplication/withdrawal, quiet hours and the Needs-you count stay in the existing web code.
- Native notification clicks return to the existing SPA route. Native display failure keeps the browser fallback. Signing out clears the previous account's native notices.
- `persona://` links open a page of the route table in the window (`docs/protocol/deep-links.md`, #9931): `persona://open<path>` (the hub's web path after `persona://open`) and the first form `persona://open?route=<path>` go through the same route as a notification click, with only the query keys a page reads (no `hub`, no token). The web app opens the path or says it is no page. A port, a user name, a fragment, or a route that does not start with a single `/` or would leave the hub is refused (`src/urls.ts` `parseDeepLink`, checked against `spec/fixtures/deep-links/cases.json`). The packaged app lists the scheme in `electron-builder.yml` `protocols`, so macOS hands it these links (its Info.plist `CFBundleURLTypes`); Windows registers it at run time. A `persona://pair` link opened from outside goes through the same checks as a pasted one (`src/pairing.ts`). A link for the current group signs in on the address that answers. A link for any other hub is only filled in on the setup page, with its host named, and waits for the person to press **Connect**. `persona://link` stays data, never automatic pairing. A route that comes before the page listens for it (the link that started the app, a notification or island click while the page reloads) waits in the main process until the page's app calls `onOpenNotification`; only the latest one waits (`src/page-routes.ts`, #10282). A link to Persona's main conversation, a new conversation or one conversation may carry `text=` (`persona://open/persona?text=…`, `persona://open/persona/<id>?text=…`): the desktop app hands it on only for those paths and up to `LINK_TEXT_CARRY_MAX` characters, and the web app puts it in that conversation's message box without sending (`docs/protocol/deep-links.md`, "Prefilled text").
- `register_desktop` uses the existing authenticated web socket, never a token in the Electron main process. An active, unlocked, recently used desktop with notifications may register. Locking, idling or disabling notifications withdraws it. New hubs use `unregister_desktop`; older hubs use socket-close withdrawal and reconnect only when active and notifying again. Resume alone does not mean unlocked; only the actual unlock event restores presence.
- Standard platform TLS validation is used by default. When an explicit pairing link supplies an SPKI SHA-256 fingerprint (`fp`) for a direct Hub TLS origin (`tls`), the desktop installs `webRequest.onBeforeRequest` to block off-port or plaintext (`http:`/`ws:`) requests on the pinned hostname so only the exact pinned `https:`/`wss:` origin matches, and verifies its leaf certificate SPKI hash with `setCertificateVerifyProc`. Whenever the Hub window opens or reuses a pinned session or its active pin changes, it refreshes both hooks and closes pooled connections (`closeAllConnections`) first. There is no broad certificate bypass and no unverified saved-pin shortcut.

## Process and privilege boundaries

`desktop/` uses TypeScript and Electron. The hub renderer has `contextIsolation: true`, `nodeIntegration: false`, sandboxing, web security, no webviews, no Node workers/subframes and no production DevTools. The privileged local setup window has a different preload from the hub window.

Preloads expose fixed operations, not arbitrary IPC, WebSocket messages, paths, tokens or process execution. Desktop IPC checks the owning window, current main frame and expected origin. Link commands use only a fixed executable path: `bin/persona-link` under the current Persona home (`PERSONA_HOME`, default `~/.persona`; `.exe` on Windows), with the fixed helper inside `/Applications/Persona Link.app/Contents/Helpers/` accepted as a fallback on macOS when the home copy is absent; fixed argv, no shell and pairing input on stdin. Status returns only the state and names needed by the UI, not `link.json`, internal addresses, PIDs, logs or node errors. Per-window handlers are removed when that window closes. The local window's login-item operations use their own setup-only channels; its cleanup never removes the hub window's public `DesktopBridge` login-item handlers.

### One bridge type, additive compatibility

`spec/desktop-bridge.d.ts` is the single pure-type `DesktopBridge` contract shared by the web renderer and desktop preload. `web/` and `desktop/` remain separate build roots: both use `import type` and neither bundles a runtime module from that file. The hub-window preload annotates its complete implementation with `satisfies DesktopBridge`; web mocks use the same type. Runtime route validation and the local setup-window's separate privileged contract are not part of this type-only file.

**Compatibility rule:** the desktop application may update more slowly than the hub-hosted web it loads. Version 1 therefore only adds capabilities. The web checks for an additive method or field before using it and keeps its browser fallback when an older desktop does not provide it. `openLocalSettings` is such an optional addition: without it, the Settings entry stays absent. A removed or incompatible method, parameter, return value or meaning requires incrementing `version` and an explicit migration, never silently changing the version-1 contract.

The additive version-1 `portTunnel` capability (`open({machineId, port})`, `close({machineId, port})` and optional `closeIfUnused({machineId, port})`) backs the cross-machine link-routing Desktop automatic loopback port tunnel (PR3). Only the foreground Hub window's main frame may call it, with the narrow machine/port input (own data properties only) validated at the IPC boundary; the caller receives `{ok: true, localPort, reused}` (where `reused` is false only for the call that created the listener; older shells omit it) or a closed reason code, never a credential, signed URL or complete target URL. When establishing a listener for a call, the main process requires the owner's own device token for the current Hub address, verifies machine ownership through `GET /api/v1/machines` and requests the port through `POST …/ports/{port}/open`, then listens on `127.0.0.1:0` only; when reusing an existing listener it re-checks the pin, current token and Hub address, repeats the ownership check and `POST …/ports/{port}/open` refresh (concurrent reuses share one refresh and take no extra tunnel slot), and closes the stale listener returning `unavailable` on deterministic invalidations (ownership, credential, Hub address or pin changes, HTTP 401/403/404) while preserving the live listener and active connections (returning the failure to that open call) on transient timeout, network, 429 or 5xx refresh errors, so the web falls back to the in-app remote preview when the listener closes. Ownership and open checks are not repeated for each TCP connection; each accepted local TCP connection re-checks the current token and pin and signs one short-lived WebSocket URL for `GET …/ports/{port}/connect` (the same `port.dial` stream tunnel the phone uses). The web side tunnels only plain HTTP loopback URLs with an explicit port; non-loopback hosts, HTTPS loopback targets and URLs without an explicit port stay in the in-app remote preview with its normal URL policy and private-network confirmation. When the window has a Hub TLS pin configured, including while an open is in flight or before an existing tunnel is reused, the tunnel fails closed with `unavailable` before any further request or credential and closes existing tunnels because Node's network stack bypasses Electron's pinned certificate verification, so links fall back to the Electron-pinned in-app remote preview. After a failed local browser launch the web falls back to the in-app preview and calls `closeIfUnused` only when `open` reported `reused: false`; the main process closes that listener only when no other caller reused it, no reuse refresh is pending and no local TCP connection is active, so a shared tunnel or active connection is never destroyed, while shells without `reused` or `closeIfUnused` leave the listener to idle reclamation. Concurrent opens reserve tunnel capacity synchronously up to the cap. Live tunnels and concurrent connections are capped, idle tunnels are reclaimed, a local TCP half-close keeps the WebSocket for the remote response with progress-reset idle timeouts, remote-to-local writes are backpressured with a bounded queue and graceful flush timeout, and main-frame navigation, renderer crash, window close, app quit and hub session changes close every listener and socket (`desktop/src/port-tunnel.ts`, `desktop/src/ipc.ts`). Credentials and signed URLs stay in memory only and never enter logs or persisted state. Web shells without the capability (pure Web or older Desktop builds) fall back to the in-app remote browser preview described in [preview.md](../web/preview.md).

The optional version-1 `switchHub(url)` bridge serves Assistant and Agents users who move between configured
Persona servers (#42370). The existing switcher, Settings server list and sign-in list use it when available;
custom navigation callbacks, browsers and older desktop shells keep their existing navigation behavior. No menu
entry, layout or single-server default changes. Older Hub pages are not intercepted: their `will-navigate`
behavior stays unchanged.

The additive version-1 `hubBadges()` and `onHubBadgesChange(callback)` capabilities expose positive unread counts
for retained Hub views, keyed by normalized Hub base address without trailing slashes. The switcher menu shows a
count beside a saved Hub with unread items, and the Assistant avatar's waiting indicator covers unread items on
another Hub. Browsers and older desktop shells keep the existing menu and avatar behavior. The shell authorizes
the synchronous snapshot against the calling Hub page and publishes changes only to retained pages still inside
their own Hub origin and path.

The main process authorizes only the current window's attached main frame inside its Hub origin and path. It
accepts bounded HTTP(S) addresses without credentials, normalizes the base path and carries only a nonempty,
valid JSON-array `#hubs=` parameter. Query parameters, tokens and other fragment keys are dropped. Switching to
the identical base address is a no-op. A native warning in English, Simplified Chinese or Japanese asks before
ending an active call or meeting recording; Cancel leaves the existing window alive.

Switches run serially inside one native `BaseWindow`. `HubViewManager` retains up to three Hub
`WebContentsView` instances, each with its persistent `hubPartition`, TLS pin, page routes, Admin window,
HTML sandbox, route controller and local terminal IPC. A retained Hub becomes foreground without navigation or
reload, preserving DOM state, scroll position and live page connections. Detached sandbox views hide with their
Hub and restore their requested visibility when it returns. Resize and fullscreen transitions fit the foreground
view to the host content bounds. Liquid Glass uses transparent view backings as well as a transparent host;
default surfaces use opaque theme colors. No new controls or single-Hub layout changes are introduced.

A new Hub loads in a hidden provisional view. Only a successful load and save commits it to the foreground;
failure disposes the candidate and leaves the current page and saved connection untouched. At capacity, the
least recently foreground idle background view is suspended. The foreground and pages reporting live calls or
recordings or incoming calls are protected; if no idle slot exists the switch is refused. Suspension closes in-memory resources
without deleting the persistent login partition, so returning loads the Hub with its saved sign-in.

Hub bridge channels bind to each `webContents.ipc`, with exact sender, attached main-frame and Hub path checks.
Foreground pages own focus-bound actions, dictation, starting local meeting transcription, file menus and display
capture. Switching Hubs cancels dictation. Calls, recordings, incoming calls and transcription already in progress
continue in the background without a confirmation prompt. The tray and island send controls to the Hub that owns
the call or recording, and new calls and meetings start from the foreground Hub. Answering or opening a ringing call
brings its Hub forward. Declining leaves the foreground where it is. Calls and recordings block latency-based route
rechecks only on the foreground Hub. Quit confirmation and sleep prevention still cover all retained Hubs.

The Dock or taskbar badge sums the Needs-you counts of retained Hubs. Navigating, closing or losing a Hub's
renderer clears its contribution. With multiple retained Hubs, notifications and island rows show the Hub name in
brackets. Clicking one brings its Hub forward and opens the original page without reloading the retained view.
The island adds the counts across Hubs and shows up to five rows in urgency order, with the foreground Hub first
among equally urgent rows. Presence, theme, surface style, zoom and fullscreen changes reach retained views.

The desktop Assistant switcher groups assistants by Hub when multiple Hubs are saved and the desktop bridge supplies the current roster. Each
group shows the Hub status and name, remote assistants keep a neutral built-in avatar for their default assistant, and
an assistant row switches to that Hub and manager in one transaction. A cold Hub or one without a roster remains a clickable Hub row. The subtitle beside the current assistant includes the current Hub name and its waiting dot includes
positive counts from other assistants and Hubs. The browser and single-Hub switcher keep their existing layout.

The shell stores at most three recently opened Hub addresses and up to twenty user labels in `desktop-state.json`.
After the foreground Hub is visible it starts a serial, non-blocking prewarm of recent Hubs. Prewarmed pages stay in
the background and attach to the native window only when selected, because even a hidden attached view can take
keyboard focus while loading. This preserves the foreground and LRU order. A failed, offline or TLS-unavailable prewarm
is discarded silently. Removing a known Hub trims its saved address and label, and replacing the server from Local
Options resets the recent list to the replacement before prewarm can start.

Saved multi-address candidates are indexed by primary address in `desktop-state.json`'s optional `hubRoutes`
map; legacy `hub` and active `hubRoute` fields remain readable and writable. Setup updates both, and switching
consults the target's saved route before loading. Local setup connection attempts and bridge switches cannot overlap.

### Addresses of one hub

All known addresses of a hub form one group (`src/hub-group.ts`): an ordered list of at most 32 entries, each with its
source (`paired`, `manual` or `mesh`), an on/off switch, its own current and next certificate fingerprint, and the linked
hub it belongs to. The list is the `addresses` field of the saved route. `alt`, `via` and `pins` are still written, so an
older app can read the file, and a file without `addresses` is converted when it is read. Two saved routes become one group
only when they name the same `hub_id` and each lists an address that the user paired or added in the other. A `hub_id`, or
one hub listing the other's address, is not enough, because anyone can copy or claim it. `pins` never takes a key from an
address that only a hub reported, and a linked hub that a hub only reported can still be saved and opened as a server of its
own.

A pairing link belongs to a saved group when it shares a paired or added address, or the same `hub_id` and pinned key. Its
one-time token goes only to an address that the link itself names. When a web page asks to pair, the main process shows a
system dialog before it adds an address to a saved group or puts a new current or next certificate fingerprint on a saved address. A link
that gives a saved address to another hub opens Local Settings instead, where the user can check it and connect.

After an authenticated `hello`, the web page reports the hub's ID, addresses, keys and linked hubs through
`reportHubSession`. New addresses are added and the keys of reported ones follow an announced change. The user's order,
switches, hand-added entries and the address in use stay as they are, and a report never puts a key on an address the user
saved without one. A report that names a different `hub_id` than the saved one is ignored. When the hub at an address was
really replaced, connecting to that address again in Local Settings starts a new group and forgets the old sign-in.
Local Settings › Hub › **Connection** shows the address in use, the
linked hubs, and each address with its last test result and round-trip time. There the user can test all addresses, add,
reorder, turn off, remove or use one. The web server list shows a group as one entry and links to that card.

While the current hub has more than one address, the shell compares the computer's network addresses every 1.5 seconds
(`src/network-watch.ts`) and checks the route when they change, as well as on wake, unlock and a dropped connection. A switch to another address always needs a fresh
certificate check and a health answer with the group's `hub_id`, or its `center.hub_id` for a linked hub.

### Sharing one sign-in between a hub's addresses

Each address keeps its own storage partition, so its page starts without a sign-in. After sign-in the web page hands its
`jd_…` device token to the main process with the session report. A read-only view or a temporary link never does. The
token is kept per `hub_id` and saved group in `hub-sign-ins.json` in the app's data folder, encrypted by Electron `safeStorage`
(`src/group-credentials.ts`). When the system offers no encryption, including Linux's `basic_text` backend, it stays in
memory and nothing is written. It never enters `desktop-state.json`, a log or a URL.

The token is released only to an `https:` address the user added, or one listed by the hub while that same token was signed
in there, and only after the checks above. Another address of the group can replace a saved token only when an address that
already holds it accepts the new one, which each window can ask for once a minute. Removing an address, or using a link that
puts a key on it that the hub did not announce, takes the token away from it. The new page can read it once, from the main frame of the exact origin, and
signs in through the existing `jd_` path in `web/src/lib/auth.ts`, so no new device appears. Signing out deletes the saved
token and clears the sign-in of the group's other addresses. If the hub rejects the token, only that token is forgotten.
Older versions ignore the file, so a rollback only needs another sign-in at an address that has none.

On macOS, the optional `terminalLocal` capability lets the Agents terminal read output from the local Node after the Hub authorizes the existing subscription. The main process checks ownership and POSIX permissions on the account's `~/.persona/node.sock` path and rejects symlinks. `prepare` checks the canonical machine ID with `ping` before opening the output socket and returns `not_local` for any other machine. `confirm` checks the socket proof against the Hub's commitment. Each handle binds the output to the exact subscription ID in main. `read` returns bounded batches with `epoch`, `seq`, `full`, `cols`, `rows` and `data`. `close` is idempotent. Reloading, leaving the Hub path, a renderer crash or closing the window releases the document's handles.

The Hub WebSocket remains the path for subscription, input, resize and replay. This bridge requires the canonical machine ID and the standard local service path. An unavailable or incompatible local service leaves the normal Hub transport available. The bridge is an additive shell capability that a Hub-hosted renderer can opt into.

Closing the main window hides it to the tray while the signed-in renderer stays alive. The tray opens the current main window, not a destroyed setup window; explicit Quit exits. Only the desktop app itself is controlled by launch at login, not the Link service. macOS may still require approval in System Settings, which the setting must report rather than claim success.

### Icons

The app and its tray use the Persona helper, the same art as the iPhone, Mac and web icons; no desktop-only mark. `scripts/assets/make_icon.py desktop` makes them all from the iPhone set's `icon.png`, so replacing the art is rerunning it (the script's other modes do the same for the Apple targets).

| File | Where it shows | What it is |
| --- | --- | --- |
| `desktop/build/icon.png` | macOS: Dock, Finder, the installer | The Mac icon (macOS's icon grid: an 824-of-1024 rounded square with its shadow), 1024 px; electron-builder makes the `.icns` |
| `desktop/build/icon.ico` | Windows: the executable, taskbar, Start, the installer | The art in a rounded square, 16 to 256 px |
| `desktop/src/assets/trayTemplate.png`, `trayTemplate@2x.png` | macOS menu bar | A template image (black and alpha; the menu bar colours it for light, dark and highlighted): the helper's outline thickened to read at 18 points, 1x and 2x |
| `desktop/src/assets/tray.ico` | Windows notification area | The colour helper without its paper, 16 to 48 px (100 % to 300 % scaling) |
| `desktop/src/assets/tray.png` | Development runs elsewhere | The colour helper, 32 px |

`desktop/src/tray-icon.ts` picks the tray file by platform; `desktop/scripts/copy-assets.mjs` copies `src/assets` into `dist/assets`. `desktop/test/icons.test.ts` checks every file is there at its sizes and that `electron-builder.yml` names the app icons. The taskbar's Needs-you overlay stays the plain dot in `src/badge-art.ts`.

## Unified macOS titlebar

On macOS (`#16607`), the main window uses `titleBarStyle: "hiddenInset"` with `trafficLightPosition: { x: 14, y: 19 }` so the traffic lights sit inside the same surface rather than above a separate OS title bar strip:

- **Expanded sidebar**: displays the 44 px window drag strip at the top of the sidebar column with the co-linear `MacBayTools` sidebar collapse toggle directly beside the macOS traffic lights (`left: 86, top: 11.5`, `#17136`; adjusted in `#17322`), keeping the toggle pixel-locked across expanded/rail/hidden states while the main inset card keeps standard rounded corners.
- **Collapsed rail / hidden sidebar**: the web shell activates a 44 px co-linear Apple G2 continuous-curvature control bay (`web/src/lib/mac-chrome.ts`, `web/src/views/shell/overlays/MacChrome.tsx`) holding the sidebar expand button and quick search right beside the traffic lights, keeping the header's 45 px divider co-linear with the bay floor across Settings and list pages. Fullscreen retracts the bay and restores standard rounded corners.
- **Hub Admin** (#16992) opens in its own window with the standard title bar (above), so nothing sits under its window controls. A desktop build from before that still loads it in this window; there the admin sidebar takes the expanded sidebar's 38 px inset and 44 px drag strip (the same rule in `web/src/styles.css`, `data-mac-chrome` from `web/src/lib/mac-chrome.ts`), so the controls clear its shield and hub name.
- **Bridge and opt-in Frosted Glass**: `windowChrome`, `onWindowChromeChange`, `setSurfaceStyle` and `setThemeSource` are optional additive v1 methods on `DesktopBridge`. Default appearance stays opaque; on macOS, `showMain()` keeps the window opaque (`transparent: false` default) with `visualEffectState: "active"`, and when **Frosted Glass** (`liquid-glass`) is active (saved in `desktop-state.json` or toggled under Settings › Appearance (**Window style** › **Frosted Glass**)) seeds `vibrancy` (`hud` in dark mode, `popover` in light mode) alongside `#00000000` background. Paired with disabling redundant CSS `backdrop-filter` across the document (including `<main>`, the split panel `<aside>`, portals, and arbitrary `backdrop-*` utilities) under `[data-desktop-glass="1"]` (`web/src/styles.css`), this lets Chromium clear alpha frames cleanly over native vibrancy while avoiding macOS Stage Manager's ~400 ms opaque gray vibrancy dropout triggered by `transparent: true`. Switching back to **Default** clears vibrancy and restores opaque `#0b0b0c` / `#f1f1f4` backing, while `setThemeSource` keeps Electron `nativeTheme.themeSource` aligned with the web theme even when OS appearance differs (#16776, #17012, #17322). Older shells without those methods keep plain frame behavior automatically.

## Island at the MacBook notch

On a Mac the desktop app can show the Agents' state at the notch (#7669), as the iPhone shows it in the Dynamic Island
(`docs/apple/live-activity.md`). It is off by default.

- **Setting**: Settings › Notifications › "Show at the MacBook notch" (`web/src/views/settings/DesktopIslandSettings.tsx`),
  shown only when the bridge has `getIsland` and answers `supported` (the desktop app on macOS). The desktop app keeps the
  choice in its state file (`island`), as it keeps the hub's address, and draws the island again after a restart. It
  saves the choice before applying it: one it cannot save changes nothing, and the switch says why.
- **What it shows**: closed, a black pill around the notch: the most urgent category with its symbol and count on the left
  (Needs you, then Working, then Unread), the next one on the right, the iPhone's preset A (`IslandCell.sides`), in the
  iPhone island's colors. With the pointer over it, it grows downward, at the pill's width, into the agents that need
  you, then the working ones, then the ones that finished unseen (at most five; in each state the one that entered it
  last first, by `state_since`, so a working agent's updates do not move its row), each with its title, state and the
  line its Agents-list row shows. A click shows the desktop window at that session through the notification-click
  path. With nothing to count, it is hidden.
- **Calls and meetings** (#21418, `island-model.ts` `islandLiveRows`, from what the app already knows: the page's live
  call and recording, `live.ts`, and the latest call ringing, `ring.ts`): while one is live it takes the pill's left
  side, the Agents' most urgent count moving to the right. A call (green) shows a phone and its clock, which the page
  ticks from when the call started (the bridge's `call.since`). A ringing call (green, its phone beating) and a
  recording (a red dot) show their mark. The list's first rows are the live ones, a ringing call first, then the call,
  then the recording, each with its buttons:
  - a ringing call: its title, what it is about, **Decline** (red) and **Answer** (green), the notification's words
    and the same actions (the ringer's `act`). While a call rings the island opens by itself, and it closes when the
    ring stops;
  - the call: its name and clock, **Mute** or **Unmute**, **Hang Up** (red);
  - the recording: the meeting's name, Recording or Paused, **Pause** or **Resume**, **Stop** (red).
  The Agents' rows follow. A click on a live row's words brings its Hub forward; its buttons act as the
  tray's (the bridge's `onLiveAction`, which gains `pause-recording` and `resume-recording`) and the notification's.
  The buttons' words are the app's, in the system's language, as the tray's; a ringing call's come with it, in the
  page's.
- **Data**: the web works it out from the Agents list (`web/src/lib/desktop-island.ts`, a leaf beside
  `AttentionSignals`) and sends it with `setIslandState` when it changes, words already in the user's language. The
  counts and the rows come from the same list, so the pill counts no agent its list cannot show: not the Persona
  assistant's conversations, which the Agents list leaves out, and no count ahead of its row. The shell keeps the latest
  even while the island is off, so turning it on shows the current counts at once. No second connection to the hub.
  The counts are the whole hub's, so the rows cover every agent too: on a hub with the paged Agents list, which pushes
  only its first page, they come from the complete list the pins and grouping read
  (`useFullAgentSessions`), and only while the island is on, as the web learns from `getIsland` at start and from the
  Settings switch; the pushed page stands in until it has loaded. A row's line finds its card as the Agents list does,
  including a question from a child session folded under it (`sessionCard`). Signing out, or a credential that stops
  working, sends it an empty state, as signing out clears the native notices: nothing of that account stays at the notch.
  The shell keeps a state only as long as the page that sent it: when that page is gone (a hub change destroys its
  window, its renderer crashes), the island forgets that page's state, not one a newer page has sent since, and stays
  hidden until a signed-in page sends its own.
- **Shell**: `desktop/src/island.ts` draws it from a local page, in a frameless, transparent, always-on-top panel that
  takes no focus and stays on every Space and over full-screen apps, without Electron's default of making the whole app
  a background one for that (no Dock icon or badge; the e2e checks it). The panel has no title bar style
  (`roundedCorners: false` in `ISLAND_WINDOW`, `island-model.ts`): Electron keeps every frameless window titled
  otherwise, and macOS rounds all four corners of a titled window (16 pt on macOS 27), which pulled the island's top
  corners off the top of the screen (#16301). Its page draws its own bottom corners. The page comes from the shell's
  own scheme, `persona-island://app/island.html` (`island-page.ts`), which serves its three files (`island.html`,
  `island.css`, `island.cjs`, in `dist/island/`) and nothing else. It cannot come from `file://`: with
  `grantFileProtocolExtraPrivileges` off, a packaged app's `file://` does not reach into its asar, the page fails with
  `ERR_FILE_NOT_FOUND` and the island's window shows nothing. The page's preload (`island-preload.cts`) has two fixed
  operations: the pointer over it or away, and a clicked row's route. A route is checked as a notification's
  (`contract.cts`) and must be one of the rows shown. The renderer's state is untrusted input: `island-model.ts` keeps
  only numbers, known states, the hub's own routes and bounded text.
- **Where**: Electron does not say where a notch is. The built-in display whose menu bar is taller than a plain one
  (32 pt or more instead of 24) is taken to have one, about 200 pt wide at the top center; the pill is the menu bar's
  height, with 64 pt on each side for a symbol and a count. On another display it is the same pill without the middle,
  at the top center over the menu bar. Open, it keeps the pill's width around the notch (328 pt) and only grows
  downward, so it covers no more of the menu bar than the pill does (it was 400 pt wide and reached the menu bar items
  beside the pill, #16301); on another display it opens to that same width. Moving or adding displays places it again.
- **Not yet**: the iPhone's other presets (tokens per minute, today's tokens), buttons on the island, Windows.

The screenshots are on #7699, captured from the built desktop app against the synthetic hub
(`scripts/mock/mock_hub.py`), in English; the island is always dark, as the notch is. They are captures of the page
(`capturePage`), which show neither the window's shape nor where it sits over the menu bar; the PR for #16301 shows the
island at its place over a notched display, before and after its open width and corners changed. What they show:

- **Settings › Notifications**, light and dark: "Show at the MacBook notch" ("Counts of Agents that need you, are working
  or finished, around the notch; point at it for the list") sits between "Notify this browser" and "Alert sound", off by
  default, with "Only in the Persona desktop app on this Mac. Click a row in the list to open that Agent." under it.
- **Closed**: a black pill around the notch, a red speech bubble and the count of Agents that need you on the left, an
  orange gear and the count of working ones on the right.
- **Open, the pointer over it**: the same counts on top, then one row per Agent: its title, its state in that state's
  color ("Needs you" red, "Working" orange) and, where there is one, what it waits on or is doing ("Has a question: …",
  "Plan awaiting approval", its latest activity).

The check by a person on a real Mac is section 9 of [mac-acceptance.md](mac-acceptance.md).

## Calls and meetings

The page tells the app what it keeps live, a voice call and a meeting being recorded, and what it can start (#21379).
The app acts on it while its window is closed to the tray.

- **Bridge** (`spec/desktop-bridge.d.ts`, additive): `setLive({call?: {name, muted}, recording?: {name, paused}, offers: {call,
  meeting}})` and `onLiveAction(callback)`. The page side is `web/src/lib/desktop-live.ts`: the voice module sets the call as
  the tab title and media controls follow it (`modules/voice/outside.ts`), the recorder sets the recording once it records
  (`modules/recording/meetings/recorder.ts`: not while it starts, when its Stop does nothing yet), and the shell's `DesktopLiveOffers` sets the offers from the modules that are
  on (`lib/desktop-live-offers.ts`). Each is sent only on a change; a browser, and an app from before, get nothing. The app
  keeps it to the bridge's shape (`desktop/src/live.ts`: names on one line, at most 80 characters) and forgets it when the
  page's document goes (navigated, crashed, closed).
- **Tray** (`liveMenu`, between Open and the update section): during a call, "On a call with Persona" (a status line),
  Mute or Unmute, and Hang Up; during a recording, "Recording “Weekly sync”" and Stop Recording; then Call Persona while no call
  is live and the voice module is on, and Start Meeting while nothing records and the recording module is on. Call Persona
  and Start Meeting bring the window forward. Call Persona opens the main conversation, whose page starts the call
  (`lib/voice-request.ts`, as an answered urgent call does); Start Meeting opens `/meetings`. Mute, Unmute, Hang Up and
  Stop Recording act on the call or the recording in place.
- **Awake**: while a call or a recording is live, `powerSaveBlocker.start("prevent-app-suspension")` keeps the computer from
  sleeping while idle and the app from being suspended (the screen may still turn off); it stops as soon as neither is.
  Closing a MacBook's lid still puts it to sleep: nothing keeps a call or a recording going then.
- **Quit**: while one is live, every quit (Cmd+Q, the tray, the Dock) asks first: "A call is on. Quit Persona anyway?" (or
  "A meeting is being recorded…"), Quit or Cancel. Cancel keeps everything as it was: the question (`mayQuit`) is the first
  `before-quit` listener and prevents it, and the others (`quitting`, the dictation's cleanup, the Windows and Linux
  installer of a downloaded update) see `defaultPrevented` and do nothing; the update installs at the quit that goes.
  Restart to update asks the same question before it closes any window (`updater.ts`), so Cancel there keeps the call
  and restarts nothing.
- **Incoming calls** (#21403, `desktop/src/ring.ts`; bridge `ring`, `stopRing`, `onRingAction`): a call that rings while
  the page is not in front (the window closed to the tray, hidden, or another app in front) rings the app instead of
  posting the page's notification (`web/src/views/assistant/IncomingCall.tsx`). The app shows a notification with Answer
  and Decline, makes the Dock bounce (`critical`, until the ring stops; the taskbar flashes on Windows), and shows the
  window in front with `showInactive`: it does not take the keyboard, so a person typing in another app keeps typing
  there (the approved design's "window to the front", the main session's choice B, 2026-12-03). Answer or a click on the
  notification gives the window the keyboard; Answer and Decline then do what the card's own buttons do (report it,
  open the conversation and start the voice call, or decline). Every way the ring ends (answered here or on another
  device, declined, missed, the page gone) takes the notification and the bounce away. An app from before posts the
  page's notification as it always did. macOS shows an app's notifications as banners unless the person chooses Alerts
  for Persona in System Settings › Notifications: a banner shows Answer and Decline under Options when the pointer is
  over it, an alert keeps them as buttons. The app does not change that setting.
- **Sharing the screen** (#21411, `desktop/src/display-capture.ts`, the hub session's `setDisplayMediaRequestHandler`):
  the page's `getDisplayMedia` is granted only to the hub's own top document, inside a click (the `display-capture`
  permission is its alone too). macOS 15+ asks with the system's own picker (`useSystemPicker`); elsewhere the primary
  screen is shared. The system's sound comes with it on Windows only (Electron's `loopback`); on macOS the page gets the
  picture, and the meetings page says so (bridge `displayCapture()`: `{sound}`), offering "The screen's picture + my
  microphone" and pointing a web meeting's sound to Chrome or Edge. The screen gives the meeting its Screenshot button.
  Whether macOS 15's picker brings sound is to be tried on a real Mac; recording macOS's own sound needs a native helper
  (phase 2).
- **Microphone prompt**: macOS asks with "Persona uses the microphone for dictation, calls and recording meetings."
  (`electron-builder.yml`); the dictation helper keeps its own.
- **Not yet**: macOS's own sound for meetings (a native helper). The island's calls and meetings are in "Island at the
  MacBook notch".
- **Tests**: `desktop/test/live.test.ts` (the shape kept, the tray's section in three languages, the menu, the power
  blocker), `desktop/test/ipc-lifecycle.test.ts` (the page's state reaches the app, a quit kept on ends nothing, a
  navigation clears it), `web/src/lib/desktop-live.test.ts`; for incoming calls `desktop/test/ring.test.ts` and
  `web/src/views/assistant/IncomingCall.test.tsx`; for the screen `desktop/test/display-capture.test.ts` and
  `web/src/modules/recording/meetings/meeting-parts.test.ts`.

## Packaging and verification

`electron-builder.yml` defines universal macOS DMG/ZIP and Windows NSIS artifacts, setting `mac.mergeASARs: false` so the pure JS desktop bundle keeps its byte-identical x64/arm64 `app.asar` intact without repacking through `@electron/asar`'s legacy glob dependency. The macOS app declares macOS 15.0 as its minimum. Electron's prebuilt executable has an older Mach-O floor, so `desktop/scripts/macos-after-pack.cjs` rewrites it to 15.0 while retaining its SDK and linker metadata, then the fuse writer restores the development bundle's ad-hoc signatures before electron-builder's normal release-signing step. After either a signed or unsigned Mac package build, `scripts/ci/desktop-package.sh` runs `scripts/release/check_macos_artifact.py`: the app and every bundled `.appex` must declare 15.0 and contain x86_64 and arm64 slices whose own minimum is 15.0, the packaged `Contents/Resources/app.asar` must be non-empty and contain `package.json` and its `main` entrypoint, and `hdiutil verify` must accept the DMG. The check reads the packaged metadata and Mach-O build versions without mounting the image. `electron-builder.unsigned.yml` uses a temporary development app ID and explicitly disables certificate discovery/signing and notarization. It is for development only. Unsigned artifacts do not prove signed distribution, notarization or installation.

`desktop/package.json` overrides two build-time dependencies of electron-builder so `npm audit --audit-level=high` stays
clean (#20499): `minimatch` at a patched 11.0.x, and `tar` at 8.x, a major version above the `^7` that `app-builder-lib`
and `node-gyp` ask for, because every tar 7 release is affected by GHSA-p96f-8xj2-g85p. tar 8 changed its API; the
override is safe only because `npmRebuild: false` keeps `node-gyp` from extracting headers and `app-builder-lib` calls
just `tar.create({ file, … })` and `tar.extract({ file, cwd, strip })`, which tar 8 keeps. Drop the `tar` override once
an electron-builder release depends on tar 8. Regenerate `desktop/package-lock.json` with npm 10 (`npx npm@10 install
--package-lock-only --ignore-scripts`), which reproduces the committed file byte for byte; npm 11 also rewrites unrelated
`peer` flags.

CI has a Linux job (policy tests, the web client's build and the headless acceptance smoke), macOS universal packaging and Windows NSIS jobs, each with the acceptance smoke on its own runner and its screenshots uploaded (`persona-desktop-<os>-smoke`). Windows is built on Windows, not via a failed Wine cross-build. The package steps run whether or not the smoke passed, so each reports its own verdict. The Linux job builds the web client once (`scripts/ci/desktop-web.sh`) and hands the bundle to the other two jobs. The desktop lane needs that bundle, not the web lane's verdict: when the only thing that failed in the web build is its first-screen size budget, checked after every file is written, the script warns and the smoke runs on the complete bundle; any other build failure fails the job. The development workflow builds unsigned packages only and never receives signing credentials; signing and notarization run only in the release workflow. Signed artifacts require explicitly supplied credentials and an authorized run; no certificate is purchased, inferred from App Store signing or sought from a private key store. The secrets and what each must contain are listed under "What the owner must provide" below.

### The acceptance smoke

`scripts/ci/desktop-smoke.sh` (`node desktop/scripts/smoke-with-hub.mjs [output directory]`) runs a real Electron process against the repository's synthetic hubs. A small local gateway (`desktop/scripts/smoke-gateway.mjs`) serves the built web client the way the hub does: its files, `index.html` for page routes, `/api/` and the WebSocket forwarded to the hub. Every service is on a port the script owns and is stopped by it. The hubs refuse every request without a credential; the app signs in with a temporary pairing code made for the run, through the same `persona://pair` path a person's pairing link takes. It needs `web/dist` (built when missing, which needs Go) and ends with one verdict line; `result.json` holds each scenario's steps, and each scenario's directory its screenshots, per-step details and Electron log.

Five scenarios run, each in its own profile:

- **Origin root**, against a hub that lists `desktop_unregister`: the hub's sign-in page, sign-in, then the main chat (light and dark), the Agents list, an Agent session with a waiting card, Inbox and To-dos, each captured once the hub's data is in the page's DOM. With the window closed to the tray, a new Needs-you item from the hub must produce a notification request with the session's title, tag and route, the badge the web's own count, and a click must show the window on that session. Locking withdraws the desktop registration with `unregister_desktop`; unlocking registers again.
- **Reverse-proxy prefix**, against an older hub: the gateway answers only below the prefix and rewrites `<base>` as the hub does, and any request of the page outside the prefix fails the run. Sign-in, the chat and the Agents list load; an in-hub link meant for a new window stays in the window; an off-hub link, an off-hub navigation and the same origin outside the prefix are refused and handed to the system browser. Locking withdraws the registration by closing the socket.
- **Hub change**, against two independent hub origins, plus **same-origin prefix to parent**, against a prefixed hub and its origin-root parent: the signed-in local window submits Continue for the second hub; the old window is destroyed before the new one loads, its desktop registration is withdrawn, and the new origin-isolated session signs in. Notification permission, presence, a native notification request and both public login-item methods cross the production preload and IPC on the new hub. With the island on, none of the first hub's agents stay in it after its window is gone, and the second hub's arrive once it signs in (observed on every runner; only a Mac draws it, and there the island's page, loaded from its scheme, shows the first hub's count on its black pill). Closing the original local window in the root scenario also leaves those login-item methods working.
  The bridge switch also checks a retained round trip without reload, a call and recording continuing across the
  switch, badge totals before and after navigation, and background notification and island clicks opening the right Hub.
- **Multi-Hub Assistant switcher** pairs two independent Hubs and checks both groups, status dots, the current Hub subtitle, and the remote Inbox count in the menu and the shell badge. One click selects a named non-default assistant in the retained view without a reload. A second Electron process starts with the same profile and no Hub override. It checks the recent Hub list, the original foreground, and the prewarmed Hub's group. It captures the open menu in light and dark.

The driver, `desktop/scripts/e2e-main.mjs`, is Electron's entry point for the run and then loads the unmodified production main module. It is not part of `dist/`, so it is never packaged; it refuses to run packaged or without its switch, gives the hub renderer nothing and adds no IPC channel. It only watches or replaces the outer edge of the main process:

| Observed or replaced | What the smoke therefore proves | What it does not |
| --- | --- | --- |
| `Notification.prototype.show` / `close` record the call; a click is the notification's own `click` event | The web's request crosses the production preload and IPC, passes route validation and reaches the system call with the right text; the click handler shows the window and routes | That the OS notification center displays, groups or delivers a click, and its permission prompt |
| `Notification.isSupported` and the idle time answer "supported" and "just used" | Presence logic from those inputs to `register_desktop` / withdrawal on the authenticated socket | Real idle detection and a runner's own notification service |
| `lock-screen` / `unlock-screen` are emitted on the power monitor | The shell's reaction to the events | That the OS emits them when a person locks the computer |
| `shell.openExternal` records the address | The decision for each link | A browser opening |
| `desktop:badge` is read beside the real handler; on macOS the Dock's count is read back | The count sent equals the web's | The Windows taskbar overlay and the Dock's drawing |

On a Linux machine without a display server the smoke uses Chromium's headless platform and leaves out the tray's menu, which GTK cannot build there; Linux is not a shipping platform. The smoke runs the development build, not an installed package: it does not prove installation, signing, notarization, the tray's own interactions, launch at login or an update from a published release. Generated output is cleaned before compilation so deleted tests cannot linger, and a scenario's directory is emptied before it runs. Linux/macOS development evidence does not substitute for Windows acceptance or a published-release update test.

`npm --prefix desktop run smoke` remains the quick check of the first window against a hub already running at `PERSONA_HUB_URL`.

`desktop/scripts/link-real-common.test.mjs` independently checks the development evidence helpers: real child close, nonzero and signal receipts, bounded POSIX process-group termination, a descendant retaining captured pipes, path redaction and provenance vetoes. Observing an empty original process group does not prove that a detached descendant has exited, so the generic process receipt does not authorize removal of the whole run root. These tests do not launch Electron or establish setup, preload, production IPC, successful Link pairing, production Quit, native notification, installation or update acceptance; the driver below uses the helpers for that.

`npm --prefix desktop run test:link-real` (on a computer without a display, `xvfb-run -a npm --prefix desktop run test:link-real`) is the opt-in local check that the setup window runs the real Persona Link CLI (#8724). It is Linux only and is not part of `npm test` or CI. `desktop/scripts/link-real-smoke.mjs` builds `persona-link` from this checkout's `server/cmd/persona-link` into a new temporary home's fixed `.persona/bin`, then starts Electron with the normal Chromium sandbox through `desktop/scripts/link-real-main.mjs`. That entry loads the unmodified production main module. Its own setup window opens and the entry clicks the page's controls, so each call crosses `setup.js` → `setup-preload` → setup IPC (`desktop:link-status`, `desktop:link-command`) → `link.ts` → the real executable:

| Scenario | Control | Real CLI | Expected genuine result |
| --- | --- | --- | --- |
| Status at startup and on Refresh | page load, **Refresh** | `status --json` | exit 1, `running: false`; setup shows an installed Link that is not running |
| Reconnect with no connector | **Reconnect** | `reconnect` | exit 1, "persona-link is not running; start its service first", shown as the page's error |
| Invalid pairing input | the pairing form | `pair -`, the link on stdin | a link with no token: exit 1, "The pairing link has no token", refused before any network access |

The entry only observes production code: it wraps `child_process.spawn` to record each CLI process's argv, stdin bytes, close and output, and wraps the two Link IPC handlers to record sender, arguments and answer around the real handler. It replaces `app.setAsDefaultProtocolClient` and `isDefaultProtocolClient`, so the run never registers Persona as the computer's link handler. It refuses to run packaged, without its switch, outside the run's environment, or with `--no-sandbox` or `ELECTRON_DISABLE_SANDBOX`. The receipt records that the setup renderer runs under seccomp with `NoNewPrivs` and has exactly the production bridge methods and no Node.

Electron and the CLI get a fresh environment: HOME, the XDG directories, TMPDIR and the Electron profile live in the run root, no `PERSONA_*` or `ELECTRON_*` variable passes through, and PATH starts with the helper's `systemctl` double. `status` therefore reaches only the double: four `--user show-environment` calls and no other call where `/run/systemd/system` exists, and none on a host without systemd, where `status` never asks (`systemdMissing` in `server/cmd/persona-link/service.go`). With a Wayland display, `XDG_RUNTIME_DIR` passes too, because libwayland resolves a relative socket name against it. It passes only beside `WAYLAND_DISPLAY` and only as a normalized absolute path, and the check refuses a relative socket name without one. It still reads host facts, such as whether `/run/systemd/system` exists and the current user's linger flag. Nothing is installed, paired or started, and no hub is contacted.

The verdict fails closed. It needs a genuine close for every CLI process with production's fixed executable and argv, no shell, and the isolated home. Status gets no stdin. Pairing gets exactly the normalized link. Each failure must come from the CLI itself and appear unchanged in the page. Every captured command must exit 0 with its original process group observed empty. The digests of the binary, Electron, the Go toolchain, the production files and the scripts must match what the run built. The temporary home must hold only the binary afterwards. `receipt.json` in the printed run directory holds the verdict and every sanitized observation, beside `electron.json`, `electron.log` and `service-calls.log`. The run directory is never removed automatically, since an empty original process group does not prove that every descendant exited; delete it yourself. `desktop/scripts/link-real-verdict.test.mjs`, part of `npm test`, checks the verdict and the environment against substituted successes, a shell, a different executable or stdin, a disabled sandbox and extra bridge methods.

This is development evidence for the current checkout. It does not cover a packaged first run, installation, a service, live pairing (that needs a local TLS link-role fixture), a live reconnect, production Quit, macOS or Windows.

## Updates

**The default, in one sentence:** Persona checks for a new version when it opens and every four hours, downloads it in the background, and installs it only when you quit or choose **Restart to update**. Nothing restarts the app while you are working, and there is no setting to configure.

### What people see

The update state lives in the tray menu, between **Open Persona** and **Quit Persona**. There is no web UI for it and no bridge method.

| State | Tray entry | Enabled |
| --- | --- | --- |
| Nothing to report | Check for updates | yes |
| A check is running | Checking for updates… | no (status line) |
| A new version is downloading | Downloading version 1.2.0… | no (status line) |
| Downloaded, waiting for a restart | Restart to update to 1.2.0 | yes |
| After a check you asked for found nothing | "Persona is up to date", then Check for updates | status line, then yes |
| After a check you asked for failed | "Couldn't check for updates. Persona will try again later.", then Check for updates | status line, then yes |

- **Check for updates** changes to "Checking for updates…" at once, before any network work. Asking again while a check runs does not start a second one.
- Only a check the person asked for leaves a result line. A scheduled check that finds nothing, or fails, changes nothing visible; the next scheduled check retries. A failure never blocks or covers the web UI.
- An update the platform has accepted stays offered until the app restarts. On macOS that is Squirrel.Mac's own acceptance, not electron-updater's earlier file-downloaded event; a refusal returns to the retry schedule instead of offering a restart that cannot work. Quitting installs it silently; **Restart to update** installs it and reopens Persona. No further checks run in that session.
- The schedule is fixed (launch, then every four hours, no random delay), so it is the same on every run and unit-tested with a fake clock (`desktop/test/update.test.ts`).
- Development runs have no update feed. The test-only AppImage exercises the shared updater and install-on-quit path; it is not a shipped Linux client.
- The feed is the one written into the package at build time (`app-update.yml`: this repository's GitHub Releases). No environment variable, setting or hub page can point a packaged app at another feed; `PERSONA_DESKTOP_DISABLE_UPDATE=1` only turns checks off. A test pins that the electron-updater calls which would override the feed are never used.
- Tray labels and update strings come from `desktop/src/locales` in English, Simplified Chinese and Japanese.

### How a release publishes desktop packages

A stable `v<major>.<minor>.<patch>` tag or a `v<major>.<minor>.<patch>-beta.<N>` tag runs `.github/workflows/release.yml` (`docs/operations/release.md`, "Desktop packages on version tags"). Behind the same administrator-only gate as the hub image, it:

1. decides per platform whether every signing secret below is configured (`scripts/ci/desktop-release-gate.sh`; only whether a secret exists reaches the script, never its value);
2. builds on native runners with `scripts/ci/desktop-package.sh`: the universal macOS DMG and ZIP, signed and notarized, and the Windows NSIS installer, signed; plus when Persona Link release secrets are configured, `persona-link-mac` builds the signed and notarized universal `Persona Link.app` bundle (`Persona-Link-<version>-mac-universal.zip` and `.dmg`) and Sparkle 2 EdDSA appcast (`appcast.xml` / `appcast-beta.xml`) with `scripts/app/mac-link.sh release`. The package version is the tag without its `v`; the app IDs come from the `PERSONA_DESKTOP_APP_ID` and `PERSONA_LINK_BUNDLE_ID` secrets and are never written in the repository;
3. verifies the result (`codesign` and Gatekeeper's `spctl` on macOS, `Get-AuthenticodeSignature` on Windows);
4. attaches the packages and their block maps to the GitHub Release the workflow already created, and only then the update metadata (`latest-mac.yml`, `latest.yml`, `appcast.xml` / `appcast-beta.xml`), so an installed app never reads metadata naming a package that is not there yet.

**A release never ships an unsigned package as if it were final.** When a platform's secrets are missing, that platform is skipped, the run's summary names the missing secrets, and the hub image and GitHub Release are published as before. In release mode the package script refuses to build without a certificate or with the placeholder app ID instead of falling back to the unsigned development build. Stable and beta desktop channels are distinct: stable versions use `latest.yml` / `latest-mac.yml`; beta versions use `beta.yml` / `beta-mac.yml` on their immutable prerelease, so the stable update channel does not opt into prereleases. The separate hub beta setting does not silently change a desktop's update channel.

Between the moment the Release is created and the moment its desktop metadata is attached, the newest Release has no update metadata. A check in that window fails quietly and the next scheduled one succeeds.

### What the owner must provide

No certificate exists yet, so no release has published desktop packages. Before adding credentials, the owner must create the `persona-desktop-release` GitHub Environment with required reviewer approval restricted to the administrator, and configure these as **Environment secrets**, not repository secrets. The environment restricts their use to the release jobs on version tags. The development Desktop workflow never receives them. None is ever committed, and nobody should look for them in a key store.

| Secret | What it is |
| --- | --- |
| `PERSONA_DESKTOP_APP_ID` | The app's registered identifier (reverse-DNS, the macOS bundle ID). It must stay the same for every release: macOS ties the signature and Windows ties the installed copy to it. |
| `PERSONA_LINK_BUNDLE_ID` | The registered macOS bundle ID for `Persona Link.app` (`<id>.helper`, `<id>.persona-node`, `<id>.screen`, `<id>.input`, and `SMAppService` agents derive from it). Must stay constant so TCC and `SMAppService` identities persist across Sparkle updates. |
| `MAC_CSC_LINK` | Base64 of a `.p12` export holding a **Developer ID Application** certificate with its private key. Apple Development, Apple Distribution (App Store) and Developer ID Installer certificates do not work. |
| `MAC_CSC_KEY_PASSWORD` | The password chosen when exporting that `.p12`. |
| `APPLE_API_KEY` | The text of an App Store Connect API key file (`AuthKey_<key id>.p8`), used for notarization. The build writes it to a private temporary file and removes it afterwards. |
| `APPLE_API_KEY_ID` | That key's ID. |
| `APPLE_API_ISSUER` | The issuer ID shown on the App Store Connect API keys page. |
| `SPARKLE_EDDSA_PRIVATE_KEY` | Base64 Ed25519 private seed exported by Sparkle `generate_keys`, used by `scripts/release/sparkle_appcast.py` to sign `Persona Link.app` update archives in `appcast.xml` / `appcast-beta.xml`. |
| `SPARKLE_PUBLIC_ED_KEY` | Base64 Ed25519 public key embedded into `Persona Link.app`'s `Info.plist` (`SUPublicEDKey`) and checked against `SPARKLE_EDDSA_PRIVATE_KEY` before publishing an appcast. |
| `WIN_CSC_LINK` | Base64 of a `.pfx` holding an Authenticode code-signing certificate (OV or EV) with its private key. |
| `WIN_CSC_KEY_PASSWORD` | The password of that `.pfx`. |

Two things to know before buying anything:

- **macOS updates need the Developer ID signature, not just the download.** The macOS updater (Squirrel.Mac) installs a new version only into a Developer ID signed app, and only when the new version is signed by the same team. An unsigned or ad-hoc build finds and downloads the update and then cannot install it; the update test below records exactly that. electron-updater's own "downloaded" event fires before Squirrel.Mac has judged the file, so it is not evidence of an installable update on macOS.
- **Windows certificates issued since mid-2023 usually cannot be exported.** Certificate authorities now keep the private key on a hardware token or in a cloud HSM, so there may be no `.pfx` to put in `WIN_CSC_LINK`. Signing with such a certificate needs a cloud-signing step in place of the `.pfx` (for example the authority's signing service). Which service to use is the owner's decision and is not implemented. An unsigned Windows package does update (the updater checks the download's SHA-512 against the metadata), but Windows SmartScreen warns on install and the updater cannot check the publisher.

### The update test

`node desktop/scripts/update-test.mjs` performs a real update with no certificate and no published release. It builds a test-only package (`desktop/electron-builder.update-test.yml`) twice, as version 0.9.0 and 0.9.1, with a local feed address written into the package the same way a release's feed is; serves the new build's directory on a free loopback port; runs the **packaged** old version with a saved hub address and an isolated profile; and checks what it does. The test-only entry (`desktop/update-test/main.mjs`) records the updater's events and quits once the download is ready, then loads the real main process unchanged. It is listed only in the test configuration, and the test build has its own name so its install directory and profile never touch a real install. Each run uses one random test-only identity for its package name, app ID and explicit NSIS GUID, stable between that run's two versions; electron-builder writes the derived updater cache name into `app-update.yml`, and the harness reads it back. The two exact per-run NSIS registry keys must not exist before installation and are checked after cleanup; the disposable package creates no desktop or Start-menu shortcuts. Its entry records `dirname(app.getPath("exe"))` as the running executable directory, compares it with the harness-owned installation directory passed only through the run-scoped `PERSONA_UPDATE_TEST_EXECUTABLE_DIR` environment value, and keeps electron-updater's optional `installDirectory` as `updaterInstallDirectory` for diagnostics. Locked electron-updater does not assign that optional property; it is not evidence of NSIS's destination. The harness never assigns the expected directory to the updater. NSIS chooses its destination through the run GUID's `HKCU\\Software\\<run GUID>\\InstallLocation` and optional `/D`; after the reopened new version and current-feed checks, the harness requires the exact per-run `InstallLocation` to match its actual destination. The instrumentation forwards the updater's complete argument list unchanged. The per-run macOS bundle ID likewise keeps Squirrel's cache and launchd job separate; the job must be absent before launch and is individually removed after the run, with a failure if it remains registered. All platform cache bases, that run's Squirrel cache and the updater-launched AppImage's default profile are under its temporary HOME, with `CFFIXED_USER_HOME` set for macOS processes. Cleanup is restricted to those owned paths and native keys/jobs and its failures make the run fail separately from the update result. A failed final event snapshot is itself a receipt failure, but cannot skip cleanup or report writing. A run deadline rejects into the same cleanup/report path rather than exiting directly; cleanup has its own bounded deadline. A result-report write failure returns a controlled nonzero verdict. `desktop/scripts/update-test-cache.test.mjs` checks the identity derivation and preservation of the unsigned development cache, a concurrent run's cache/ShipIt/profile and unrelated HOME content using only temporary sentinels; it does not exercise a real HOME, registry, launchd job or install.

The exported helpers in `desktop/scripts/update-test-receipts.mjs` read `app-update.yml` from `win-unpacked/resources`, `mac/Persona Update Test.app/Contents/Resources` on x64, `mac-arm64/Persona Update Test.app/Contents/Resources` on arm64, or `linux-unpacked/resources`. On macOS there is no additional `resources` component below `Contents/Resources`. Focused tests use new temporary files to check those exact paths for both macOS architectures and reject missing configs and misplaced decoys. Event tests use the production watcher against real asynchronous `update-test.jsonl` writes: a delayed matching event, a missing event until the deadline, an event from the wrong executable directory, and a matching append after early nonmatching events. The watcher awaits the file read and event before checking the receipt, propagates read/malformed-record failures, and retries an unfinished final line. Its polling sleep accepts the run's cancellation signal and stops reading after cancellation. `desktop/scripts/update-test-native.mjs` keeps native command access behind the existing injected runner; bounded doubles cover exact GUID queries, `InstallLocation` parsing, explicit not-found output, access-denied failures, per-key cleanup and the per-run ShipIt job. None of these unit tests invokes `reg`, PowerShell, `launchctl`, an installer or an installed app, and none assigns the expected directory to the updater.

`desktop/scripts/update-test-lifecycle.mjs` gives main a 70-minute inner deadline, leaving the 80-minute hosted job time for process shutdown, three-minute bounded cleanup and report upload. On deadline it first stops owned children; if the real main promise does not settle, it aborts cooperative waits and waits again. Cleanup cannot start uninstalling or deleting paths until main and every tracked direct child, including a Windows `taskkill`, have emitted `close`. A command timeout or abort therefore settles only after close, not on `exit` or a kill request. If main refuses to settle, the harness exits nonzero and preserves its run paths instead of deleting files under live work. A cleanup deadline prevents later cleanup phases/retries and records the unconfirmed work as a failure; it does not claim to cancel or roll back an already-started filesystem operation. These helpers and their process doubles prove JavaScript ordering, timer disposal and nonzero failure propagation, not real `taskkill` tree membership, detached descendants, native installer completion or OS file-lock release.

| System | What is checked |
| --- | --- |
| Windows (hosted runner) | Silent per-user NSIS install of the old version into a temporary directory; the app finds the new version, downloads it, and the file's SHA-512 equals the metadata's; the awaited NSIS event's actual executable directory must be the owned destination; quitting installs it; the reopened app reports the new version and finds nothing newer; the exact run-GUID `InstallLocation` must match; then uninstall. |
| macOS (hosted runner) | The old version runs from its ZIP with an ad-hoc signature (no certificate). It finds the new version and downloads the ZIP, whose SHA-512 equals the metadata's. The test then follows Squirrel.Mac's own verdict rather than the download event: on the hosted runner Squirrel.Mac refuses the file ("did not pass validation: code failed to satisfy specified code requirement(s)"), and the test reports that refusal instead of an install. Had it accepted, the test would require the install and the reopened version as on Windows. |
| Linux (AppImage) | The same as Windows through an AppImage, under Xvfb. The product ships no Linux package; this exercises the shared feed, differential download and checksum code where no macOS or Windows computer is available. |

The Desktop workflow runs it on all three systems (`update` job in `.github/workflows/desktop-test.yml`) and uploads `result.json` and the app's log.

Not proven by this test: a signed build updating from a published GitHub Release, the macOS install, notarization, and the tray entries as drawn on screen (their text and order are unit-tested; no screenshot of a native menu is taken).

On macOS, `desktop/src/app-menu.ts` reproduces Electron's default application menu with native roles and the same order; only About, Hide and Quit take labels from `desktop/src/locales` (Quit reuses `tray_quit`), unchanged role labels stay with Electron, and the About panel is explicitly named Persona. This does not change `app.name` or the profile folder. `desktop/test/app-menu.test.ts` checks all three languages, the complete item/role order and the macOS-only decision; a development run compares `Menu.getApplicationMenu()` before and after. Like the tray entries, the native application menu is not screenshotted.

# Acceptance evidence

This record covers the [original desktop migration](https://github.com/nwverse/persona/issues/6770).
The findings and outstanding checks describe the snapshot below. They do not establish the status
of subsequent releases or the separate Loom app.

Snapshot: 2026-11-14, against `origin/main` at `b5561c9115`. The merged PRs below are the source of the implementation and
its original verification claims. Their hosted runs were read back by head SHA, and their smoke/update artifacts were read
directly during this audit. Current local commands reproduce the static checks; they do not manufacture native-device,
screenshot or release evidence.

## What each kind of evidence proves

- **A hosted macOS or Windows runner is not a physical Mac or Windows PC.** In particular, no person has installed the
  desktop on a physical Windows machine or checked its taskbar overlay, notification center, lock behavior or tray.
- **The smoke screenshots prove rendered development builds only.** The driver starts the production main module, not an
  installed package. The 2026-11-14 audit inspected the macOS/Windows light and dark chat, sign-in, Agents, waiting card,
  Inbox, To-dos and notification-click captures. These screenshots do not prove first-run setup from an asar, OS-drawn
  notifications, a taskbar overlay, the native tray menu or a signed installation.
- **Notification, click and lock coverage stops at the main-process boundary.** The test replaces notification display,
  idle/support answers and power-monitor events; it asserts the production web/preload/IPC request, route and socket
  behavior. It does not observe an OS notification click or an actual screen lock. The macOS Dock count is read back;
  Windows verifies the count passed to the shell, not the taskbar's drawing.
- **The update test uses a local feed and test-only packages.** Windows installed 0.9.0, verified the 0.9.1 download's
  SHA-512, installed on quit and reopened as 0.9.1. macOS found and downloaded a checksummed 0.9.1 ZIP, but Squirrel.Mac
  **refused the ad-hoc-signed build; it was not installed**. Neither is a signed update from a published GitHub Release.
- **Release tests are static and synthetic.** They check workflow structure, authorization, Environment/credential
  boundaries, gate decisions and refusal to silently produce unsigned release packages. They do not access credentials,
  prove that an Environment is configured, run `codesign`, `spctl` or Authenticode against a release, notarize an app or
  publish an update. No desktop release job has run on a real version tag.

## Acceptance criteria

| Criterion | Merged implementation and evidence | Reproduce / inspect | Unresolved limits and verdict |
| --- | --- | --- | --- |
| Removal of the original `PersonaMac` Xcode target and its tests, with iOS, watchOS and visionOS regression checks | [#7228](https://github.com/nwverse/persona/pull/7228), squash `dce8ed2f`: target/source removal; Xcode 27.1 generic iOS and watchOS builds, iOS test build and shared package tests | Inspect targets with `grep -n PersonaMac apple/project.yml` (no hits); reproduce supported Apple checks with `scripts/ci/apple.sh ios` on the repository's supported Mac/Xcode setup | **Not accepted.** visionOS reproduced existing main failures (`VNCScreenView.swift` / `WindowTextSize`); required iOS 26.0.x simulator tests were not executed and Xcode 26.0.x was not verified. Removal is merged; the platform pass criterion is not met |
| Installed macOS/Windows apps sign in to root/sub-path hubs and run chat, Agents, Inbox, to-dos and approval cards, with screenshots on both | [#7210](https://github.com/nwverse/persona/pull/7210), squash `ee4fabff`; [#7283](https://github.com/nwverse/persona/pull/7283), squash `30d5fb65`; [#7406](https://github.com/nwverse/persona/pull/7406), squash `0bd77c6b`; [#7464](https://github.com/nwverse/persona/pull/7464), squash `14f8fd8d`. Exact-head run [43567591329](https://github.com/nwverse/persona/actions/runs/43567591329) (`c2a4d4b57b`) passed both platforms, root 14/14 and prefix 12/12 | `scripts/ci/desktop-smoke.sh`; `gh run download 43567591329 -R nwverse/persona -n persona-desktop-macos-smoke -D /tmp/persona-desktop-macos-smoke`; repeat with `persona-desktop-windows-smoke` and a fresh output directory, then open `result.json` and the PNGs | **Not accepted.** Hosted screenshots are development builds against a synthetic hub. A waiting question is rendered, not answered/approved. The packaged clean-profile setup failure below blocks installation acceptance. No physical Windows or signed installation |
| Closed-window Needs-you notification and Dock/taskbar badge; click opens the session | [#7162](https://github.com/nwverse/persona/pull/7162), squash `d916689d`; [#7210](https://github.com/nwverse/persona/pull/7210); [#7464](https://github.com/nwverse/persona/pull/7464). Run 43567591329 observed notification title/tag/route, badge 2→3 matching web, macOS Dock count 3 and the simulated click route | Same smoke/artifact command. `desktop/test/notifications.test.ts` checks prefixed routes; `web/src/lib/desktop-attention.test.tsx` checks the web/native boundary | **Not accepted.** Main-process calls and synthetic events only; no OS notification display/click, real Windows overlay or real tray interaction. macOS reads Dock's count, not its pixels |
| `register_desktop` is sent and Phone Muted works while active | [#7162](https://github.com/nwverse/persona/pull/7162) plus [#7464](https://github.com/nwverse/persona/pull/7464). Both runners registered on the authenticated socket; synthetic lock withdrew via `unregister_desktop` (root) or socket close (older hub) and unlock registered again | `scripts/ci/desktop-smoke.sh`; `(cd server && go test ./internal/hub -run 'Desktop|MuteWhileDesktop')`; `desktop/test/presence.test.ts` | **Not accepted.** `server/internal/hub/desktops_test.go` tests the suppression policy and withdrawal; no physical phone received/suppressed a real push, and no real idle/lock occurred |
| Local Link pairing/status/management is in the app; old Mac menu-bar and Windows tray UIs are removed | [#7209](https://github.com/nwverse/persona/pull/7209), squash `0d3d25a8`; [#7210](https://github.com/nwverse/persona/pull/7210); [#7276](https://github.com/nwverse/persona/pull/7276), squash `3f4e8bb9`; [#7282](https://github.com/nwverse/persona/pull/7282), squash `c01e7992`. Fixed CLI/status boundary and independent macOS universal Link package; Windows service retained without the old tray UI | `npm --prefix desktop test`; `(cd server && go test ./cmd/persona-link)`. The only `server/internal/linktray/host.go` left is the non-UI `PairError` type | **Not accepted.** Unit tests and unsigned/ad-hoc packages, not a live installed Link pairing, reconnect, service operation or Screen Recording permission change. No physical Windows scheduled-task acceptance |
| CI builds signed macOS and Windows packages | [#7442](https://github.com/nwverse/persona/pull/7442), squash `6af756ba`: protected release jobs, native packaging and static signature-verification steps. [#7406](https://github.com/nwverse/persona/pull/7406) and [#7442](https://github.com/nwverse/persona/pull/7442) built **unsigned development** macOS/Windows packages | `python3 scripts/ci/test_desktop_release.py`, `python3 scripts/ci/test_ci.py`, `python3 scripts/ci/test_release_authorization.py`. Inspect exact-head update evidence below, not as signing evidence | **Not accepted.** No certificate, signed package, notarization or version-tag desktop release run. The Environment-binding correction in open [#7521](https://github.com/nwverse/persona/pull/7521) is still pending supervisor review and is not on this branch's base |
| Rules/docs describe Electron around the existing web app and independent Link | [#7210](https://github.com/nwverse/persona/pull/7210), [#7276](https://github.com/nwverse/persona/pull/7276), [#7282](https://github.com/nwverse/persona/pull/7282) and [#7442](https://github.com/nwverse/persona/pull/7442) | `python3 scripts/test/test_doc_paths.py`, `test_doc_go_paths.py`, `test_doc_sections.py`, `test_doc_wire.py`; review `CLAUDE.md`, `docs/desktop/desktop.md`, `docs/web/web.md`, `docs/operations/link.md`, `docs/operations/windows.md` and both READMEs | **Static criterion verified; not a substitute for the other acceptance gates.** The old prohibition is replaced with the one-web-UI boundary. Documentation does not prove product behavior |

## Exact-head artifact readback

All three final hosted runs matched the PR head recorded in the merged PR, not an earlier branch revision. They prove their
own steps only; the squash commits are [#7406](https://github.com/nwverse/persona/pull/7406) `0bd77c6b`,
[#7464](https://github.com/nwverse/persona/pull/7464) `14f8fd8d` and [#7442](https://github.com/nwverse/persona/pull/7442)
`6af756ba`.

| Run | PR / exact head | Readback |
| --- | --- | --- |
| [43561725548](https://github.com/nwverse/persona/actions/runs/43561725548) | #7406 / `bd45966510` | Linux, macOS and Windows jobs succeeded; unsigned native packages and initial sign-in smoke. Not a signed or installed release |
| [43567591329](https://github.com/nwverse/persona/actions/runs/43567591329) | #7464 / `c2a4d4b57b` | macOS and Windows: root 14/14, prefix 12/12, 12 screenshots each. Inspected directly for this audit as described above |
| [43569276735](https://github.com/nwverse/persona/actions/runs/43569276735) | #7442 / `4420bc534c` | All six jobs succeeded. Windows update result: 16/16 steps, SHA-512 match, the installed `ProductVersion` in its `result.json` is the 0.9.1 package's four-part form, and the reopened app is 0.9.1. macOS: checksum match followed by explicit Squirrel.Mac signature refusal and `not installed` |

For the update evidence, use a fresh empty directory per artifact and read the files without executing them:

```sh
mkdir -p /tmp/persona-desktop-update-evidence
gh run download 43569276735 -R nwverse/persona -n persona-desktop-update-test-Windows -D /tmp/persona-desktop-update-evidence
# Read /tmp/persona-desktop-update-evidence/result.json and app.log.
# Use a different new directory for persona-desktop-update-test-macOS.
```

To produce new local development-build evidence, run `scripts/ci/desktop-smoke.sh` after `scripts/ci/desktop.sh`; on a
headless Linux machine use an owned Xvfb display, for example `xvfb-run -a scripts/ci/desktop-smoke.sh`. On a native
macOS/Windows machine `node desktop/scripts/update-test.mjs <new result directory>` produces the same local-feed test as
CI. A Linux AppImage update is useful code-path evidence but Linux is not a shipping desktop platform.

## Open first-run blocker and ownership

The original child-agent report in [#7442](https://github.com/nwverse/persona/pull/7442) reproduced a packaged clean-profile
`setup.html` / asar failure with `grantFileProtocolExtraPrivileges: false` (`ERR_FILE_NOT_FOUND`). The [other leader's
claim](https://github.com/nwverse/persona/issues/6770#issuecomment-6873777179) owns reproducing and repairing that path.
This audit preserves that old report; it neither re-runs it nor claims that #7442 fixed it. A preconfigured-hub update test
passing is not first-install acceptance. Do not relax fuses or the existing origin/IPC boundaries to make this evidence look
green.

The notch island's page failed the same way in every packaged app, not only on a first run: its window was on screen and
empty. It now loads from its own scheme ("Island at the MacBook notch"). The setup page now likewise loads from its own
scheme (`persona-setup://app/setup.html`, `desktop/src/setup-page.ts`), which serves only the three page files
(`setup.html`, `setup.css`, `setup.cjs`) and the two app icons (`app-icon.png`, `app-icon-dark.png`): five fixed
resources from `dist/setup/` and nothing else, on the default session with
`grantFileProtocolExtraPrivileges: false` unchanged. Full
signed-release, macOS and physical-device acceptance under #6770 remain separate.

## Owner actions and decisions still required

1. **Protected release configuration:** approve and configure `persona-desktop-release` with administrator-only required
   reviewers, then supply the Environment secrets listed above. Choose a Developer ID Application certificate and Apple
   notarization API key for macOS; choose Authenticode signing for Windows. Modern non-exportable Windows certificates need
   a cloud-signing design decision, not an insecure export workaround. No certificate is available to this repository's
   static tests.
2. **Pending static gate correction:** [#7521](https://github.com/nwverse/persona/pull/7521) binds the gate to that
   Environment. Until it merges, the documented environment-only configuration would make the gate report every secret
   absent and skip both platforms. This was found statically, not observed as a production signing failure. The follow-up
   tests here enforce the same documented Environment for all secret-reading release jobs; they do not duplicate its binding.
3. **Physical platform acceptance:** on an actual Windows PC and a Mac, install the intended packages, exercise first run,
   Link pairing/reconnect, real notifications/clicks, badge/overlay, lock/unlock and Phone Muted, launch at login and the
   tray. Capture platform-labelled screenshots and distinguish an installed package from a development run.
4. **Authorized release:** only the administrator can authorize a real version-tag release. After that actual signed and
   notarized release, install an older signed version on both platforms and verify a real published update through restart,
   not merely a local-feed download. `scripts/ci/test_desktop_release.py` passing never substitutes for this step.

## Small CI selection follow-up

`scripts/ci/paths.py` selects the desktop lane for `desktop/**`, `web/**`, the synthetic hub and its stream helper
and desktop test, `spec/desktop-bridge.d.ts`, the desktop CI scripts and its workflow. The web build also compiles the
sign-in WebAssembly, so `server/cmd/password-wasm/**`, `server/internal/passwordpake/**` and `server/go.mod`/`go.sum`
are inputs too. These are the inputs the lane builds, loads or compiles. A regression in `scripts/ci/test_ci.py` checks each one. This does not change the default full-CI run or
explicit `desktop-test.yml` dispatch.

## Independent-review provenance

Review evidence is separate from test evidence. Only #7442 had the two completed pre-merge independent reviews described
in its PR: workflow `wf_b0758023-e5f`, reviewers `review:update:0` (`ab2093d409085743b`, security/privilege boundaries) and
`review:update:1` (`a1ddbee1a621ded96`, correctness/claims), covering the updater/release diff and leading to its macOS
readiness, signing-boundary, cancellation and test-isolation fixes. Their reviews did not cover the later Environment gate
finding. **#7406 and #7464 have no completed independent-review evidence.** Their implementation/local/hosted results remain
useful but must not be described as independent approval, and #7442's reviews do not cover code outside its diff. The
[issue correction](https://github.com/nwverse/persona/issues/6770#issuecomment-6873821152) is the authoritative provenance
record; this audit does not backdate a new review or imply a prior one.

## Migration boundaries

The 2026 migration retired the Xcode target in `apple/project.yml`, and the subsequent Loom-based native Mac client was removed in #45641, leaving the Electron app as the sole desktop client. Persona Link keeps its own Mac menu bar App and Windows tray (`linktray`) for pairing and the connection, with no notifications; the CLI/service works without the desktop app; Mac uses launchd `com.persona.link`, Windows retains its scheduled task.

Remaining platform acceptance, signed/notarized artifacts, Windows installation and a published auto-update belong to the migration issue (#6770), not to a claim that the shell or independent Link packaging completes the migration.
