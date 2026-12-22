# Terminal: building a real terminal

The Terminal tab should behave like a real terminal: full colors, cursor, alternate screen, wide-character / Chinese alignment, resuming after disconnection, and complete long lines on the phone (wrapping),
**without moving the session out of herdr**. This describes the resulting design; the measurements behind it, from the 2026-10-29 spike on, are in `docs/archive/integrations/terminal-records.md`.

The initial constraint was "don't resize the computer's pane", followed by sections 1–10 (mirror the pane, wrap on the phone). The user changed direction the same day: real phone dimensions like Moshi,
with the phone taking control of the pane when opening the Terminal tab (section 11); mirroring remains as Computer Size mode and fallback when control can't be acquired.
That evening it briefly became view-only (abc18a9: removed key bar, typing and control), before the user decided to restore phone-sized control + typing + key bar. Section 12 explains scrolling upward.

## 1. Data sources (herdr 0.9.3 locally / 0.9.5 on hub, protocol 22, measured)

| Path | What it provides | Conclusion |
| --- | --- | --- |
| `pane.read` (socket RPC) | Grid snapshot: `format` `text` / `ansi`, `source` `visible` / `recent` / `recent_unwrapped` / `detection` | `ansi` carries full SGR (bold, 16 / 256 / truecolor, underline, reverse), Chinese unchanged; **no cursor position**; each line ends `\r\n`, trailing whitespace stripped. About 0.3 ms per read (full Claude screen 4.9 KB). Used to supplement **scrollback**. |
| `pane.updated` / `pane.scroll_changed` events | Pane metadata changes (title, scroll range); `revision` also follows metadata only | **Output itself triggers no event**, so unusable for output pushes; `max_offset_from_bottom` reveals how many lines entered scrollback. |
| `herdr terminal attach <terminal>` (hidden command) | Interactive-client byte stream: **also herdr's redrawn grid** (alternate screen + per-cell CUP), not raw program output; needs a PTY | **Not used**: each terminal has one attach slot (Ovis on the same computer competes for it), and the interactive client resizes the terminal to its own dimensions, changing the computer pane's width. Phone control uses the same slot's pipe version, `session control` (section 11). |
| `herdr terminal session control <pane> --cols C --rows R [--takeover]` | Takes the attach slot; the pane's program sees C × R. One command per stdin line (`terminal.input {text\|bytes}`, `terminal.resize`, `terminal.scroll`, `terminal.mouse`, `terminal.release`); stdout frames match observe | **Used for phone control** (section 11). |
| `herdr terminal session observe <pane> --cols W --rows H` | **Observer stream**: one JSON line `{"type":"terminal.frame","seq","full","width","height","encoding":"ansi","bytes":<base64>}`; bytes are VT sequences redrawing herdr's pane grid | **Use this.** No attach slot, no pane resize (pane remained 172×45 while observed), multiple simultaneous observers; pushes on output, no polling; ordinary pipes, no PTY needed. |

`observe` stream details:

- First frame `full: true` (`ESC[2J` + whole screen); afterward incremental, only changed cells (`CSI row;column H` + SGR + text). Full-screen scrolling also redraws every row (no scroll region),
  so the receiving emulator doesn't generate its own scrollback.
- Each frame uses synchronized output (`ESC[?2026h … ESC[?2026l`), ending with cursor position and visibility (`ESC[45;16H ESC[?25h`): **there is a cursor**, with live typing echo.
- Few sequences: CUP, ED(2J), SGR (full forms such as `0;1;38;5;N;49m`), DECTCEM, 2026, OSC 8 links (`ESC]8;;url ESC\`, passed through unchanged).
- **`--cols/--rows` must equal pane dimensions**: smaller crops the top-left (not reflow); larger adds blank space. Without flags, uses the caller's terminal size.
  The node takes the size from the pane's terminal (`herdr.Client.TermSize`: `pane.process_info`'s shell → its tty's window size; macOS through `sysctl kern.proc.pid`, Linux through `/proc`, no process started),
  with `rect` in `pane.layout` as the fallback. The layout alone is right only while a herdr client is attached: with none it reports herdr's headless default (120×40) while the pane keeps the last client's size,
  and observing at 120×40 a pane that is really 193×59 lost the right edge and the bottom rows (measured, herdr 0.9.3, #5409). Resizing a pane makes herdr send another `full` frame, but still at the dimensions
  specified when observing, so the node checks the size every 2 s and reopens observe at the new size.
- Observers see the screen currently displayed in the pane: if someone scrolls up on the computer (herdr scroll offset), observers see that scrolled content too; same for alternate screen (whatever herdr displays).
- OSC 52 (clipboard write) and bells from the program are handled by herdr and **never appear in the stream**; title comes from `terminal_title` in `pane.get`.
  Tested on herdr 0.9.5 on 2026-11-04 for observe, control and `terminal attach`; see section 18.
- Volume: working Claude pane (spinner moving) about 11 frames/s; first frame 13.5 KB, then about 3 KB/s. Idle produces no frames.

## 2. Design

**herdr is the real terminal emulator**: raw program bytes go into herdr's emulator; Persona mirrors its computed grid (observe stream),
reconstructing it at pane size before deciding how to display it on the phone (wrap / no wrap). No extra PTY, no attach, no pane resizing.

```
herdr pane ──observe(pane size)──▶ node (one observe process per pane, only while watched)
                                   │ terminal.frame {epoch, seq, full, cols, rows, data}
                                   ▼
                                  hub (per session: latest full frame + subsequent deltas for replay)
                                   │ WebSocket terminal event
                                   ▼
                                  App: TerminalGrid (VT subset → cells) → TerminalGridView (wrap / no wrap, select and copy)
```

- **Replay**: each stream has an `epoch` (changed whenever the node opens observe) and increasing `seq`. App reconnect includes its `epoch` and last `seq`;
  the hub sends later deltas. On mismatch (hub restart, node reopened observe, too many deltas), replay from the latest full frame. If deltas after a full frame exceed 256 KB, the node reopens observe for a new full frame.
- **Size**: emulated grid always matches pane size; phone width and text size only affect drawing and are never sent back.
- **Scrollback**: observe only has the current screen. Scrolling up still uses `/screen/before` (content-anchor pagination, herdr capped at about 1000 lines), switched to `format=ansi` for colors.
  Full-screen Claude (alternate screen) has no pane scrollback anyway; history is in Chat.
- **Wrapping**: default wraps each row at phone width (after stripping trailing spaces with default background), Chinese occupies two cells; No Wrap · Swipe Sideways is for TUI borders,
  drawing at pane width with horizontal scrolling.
- **Compatibility**: old Apps don't send the new subscription and keep polling `/screen`; old node / herdr that don't recognize `terminal.watch` (or can't start observe) make the hub return
  `unsupported`. The App falls back to screen polling (`format=ansi` snapshots retain colors, but no cursor and one refresh per second).

Viewer presence follows the visible page, not the stream transport. Android and iOS send a read-only
`terminal_subscribe` even when the first hub hello omits `terminal_stream`; screen polling continues without a grid,
control or takeover request. An unsupported stream keeps that presence. Leaving the page sends `terminal_unsubscribe`,
and a still-visible page registers again after reconnect. This lets automatic task retirement distinguish reading
from inactivity without tying the owner's presence to a working stream.

## 3. iOS emulator choice

| | SwiftTerm | libghostty (GhosttyKit) | Custom VT subset |
| --- | --- | --- | --- |
| License | MIT | MIT | — |
| Integration | SPM; 1.99.1 Package.swift includes swift-argument-parser, swift-docc-plugin and swift-png (all need local mirrors), plus a build tool plugin requiring trust in Xcode / xcodebuild | Build xcframework with Zig (not installed locally); embedding API not stable yet (only libghostty-vt has a stable C API) | No dependencies |
| Size | 3.2 MB source, several MB added binary | Tens of MB (including Metal renderer) | Tens of KB |
| CJK / wide characters | Yes (wcwidth table) | Yes | Two cells via East Asian Width |
| Reflow | Yes (xterm.js port) | Yes | Unneeded: fixed pane-sized grid, wrapping is display-layer work |
| Accepted input | Arbitrary VT | Arbitrary VT | herdr observe subset + common CSI, unknown sequences ignored |

**Choose custom** (`TerminalGrid`): input isn't arbitrary program bytes; it's a grid herdr has already emulated and redraws with a small fixed set of sequences.
The hard parts (program-output parsing, alternate screen, scroll regions, wide-character cursor semantics) are already handled by herdr. Existing emulators' reflow isn't useful (grid must match pane size),
and their views don't support "172-column grid displayed with 45-column wrapping", so rendering and selection need custom work anyway. The cost is extending the parser if herdr changes its output.
Unknown sequences are always ignored, never crash, and real recorded observe frames are unit-test fixtures. If raw program bytes become available later (herdr would need a raw observer stream),
switching to SwiftTerm's `Terminal` (headless engine) affects only this layer.

Rendering (`TerminalGridView`) is cell-based: each character is placed in its own cell (wide characters occupy two), not by font glyph width, so Chinese and borders always align.
No huge monospaced CJK font required for alignment; the font only affects appearance (D: a bundled OFL Latin monospace font is possible, with system Chinese glyphs drawn in two cells).

## 4. Limits

- Program OSC 52 clipboard writes and bells never reach the phone (herdr handles them on the computer). Phone copying uses its own selection (web: section 18).
- When someone browses history on the computer, the phone sees the same scrolled screen (herdr has one viewport).
- Windows: Ovis comments say herdr attach is Unix-only; observe on Windows wasn't checked. If it can't start, fall back to screen polling.

## 5. Implementation notes

- Files: node `server/internal/node/terminal.go`, hub `server/internal/hub/terminal.go`, herdr `server/internal/herdr/observe.go`;
  App `apple/Persona/Views/Session/Terminal/` (`TerminalGrid` parsing, `TerminalFeed` subscription / replay / fallback, `TerminalView` rendering, `TerminalWrap` wrapping,
  `TerminalInput` direct typing, `BoxDrawing`, `TerminalTheme`).
- Default palette is Ink (near-black 0x0C0C0E, independent of App light/dark mode; Moshi defaults to pure black). Terminal-card buttons, key bar and keyboard choose light/dark appearance from the palette's background.
  Also Midnight (dark gray), Persona and Solarized (the latter two follow the system).
- herdr converts reverse video (SGR 7) directly to foreground/background truecolor from **its own theme** (`38;2;40;44;52;48;2;255;255;255`); the phone sees herdr's reverse colors, not Persona's theme.
  Ordinary 16 / 256 colors retain indices, resolved by Persona's theme.
- Box drawing (U+2500–257F) and blocks (U+2580–259F) aren't font-rendered: fallback glyphs are narrower than cells, making borders dashed. Draw lines by cell (quadratic curves for rounded corners),
  merging a cell's segments into one path and stroking once; otherwise translucent dim colors brighten at overlaps and still look dashed.
- Symbols with emoji forms (⏺ ⏵, common in Claude Code) get U+FE0E when drawn to request text presentation, avoiding colored emoji instead of cell colors.
- Draw only through the last text row or cursor: after `clear`, the prompt is at the first row with forty-plus blank rows below; following the bottom would show only blanks.
- Wide-character width uses East Asian Width (Wide / Fullwidth) plus emoji presentation; disagreement with herdr only misaligns the rest of one row, corrected by the next CUP.
- Measured fixtures: real frames in `apple/PersonaTests/Fixtures/terminal-observe.jsonl` (recorded from a scratch pane running an example script, no personal data);
  `go test -tags herdrlive -run TestLiveObserve ./internal/herdr/` verifies observe itself on a machine with herdr.

## 6. Font (decision D)

Default **JetBrains Mono** (OFL-1.1, v2.304 Regular / Bold ttf files, about 550 KB total, `apple/Persona/Resources/Fonts`, full license in
`THIRD_PARTY_NOTICES.md`); Settings can switch back to system SF Mono. Registered with `CTFontManagerRegisterFontsForURL` on first use, no Info.plist changes.
Chinese and symbols use system fallback fonts, each glyph placed in its own two cells.

Before 2026-10-29, none was bundled because cell-based rendering makes alignment independent of fonts. The decision changed after comparison with Moshi (JetBrains Mono 14pt by default):
glyph shapes are what makes it "look like a terminal", and a Latin font is only a few hundred KB; no need to wait for a CJK monospace font (10–20 MB).

- Default size 13 (previously 11). Line height always `ceil(font size × 1.42)`, not the font's own spacing, so changing fonts doesn't change row count.
- Chinese glyphs are about 1 em wide, while two cells are 1.2 em, leaving visible gaps at native size (one cause of tab4's uneven-spacing report).
  Wide glyphs now grow to about 92% of two cells, capped at 86% of line height and 1.25×.

## 7. Typing directly in the terminal

- The terminal view (`TerminalScrollView`) implements `UITextInput` itself (`TerminalInput.swift`); tap makes it first responder, with the keyboard acting directly on the terminal.
  - Its document only holds the IME's composing marked text (pinyin), drawn at the cursor and sent only after commit.
  - `insertText` / `replace(range:)` (dictation) both count as typing.
  - Return and Tab send key names; deletion sends `backspace`.
  - Hardware arrows, Esc and Ctrl+letter use `keyCommands`.
- Key-bar Ctrl / Alt / ⇧ applies to the next typed key (Ctrl then c means `ctrl+c`). The bar sits above the keyboard when shown.
  Keyboard button at the far right; the only way to dismiss it is that button.
- Sending uses `KeyStream` + `KeyBatcher`: only one `/keys` request in flight, with typing during it accumulated for the next request.
  - Request format is text first, keys second; text after a key goes in the next request.
  - Backspace removes unsent text locally.
  - Fast typing thus sends only a few requests, in order.
- Cursor follows herdr's: filled block while typing in the terminal, hollow outline otherwise.
- Page header (title, space bar, tabs) collapses to a narrow strip when the keyboard appears, implemented by `ChatView`.
  iPhone 17 Pro at 13pt shows about 20 rows with keyboard (previously 13), about 27 without.
- Settings › Input Mode can restore the old Input Field: compose a line, send as one; the field has completion.

## 8. Wrapping at phone width (`TerminalWrap.swift`)

The pane lays out at computer width (often 170 columns); the phone fits forty-something cells per row, so it wraps again. Real-frame fixture tests (`TerminalWrapTests`) cover all rules:

- **Break between words**: after spaces or beside Chinese characters; not before closing punctuation such as `，。）` or after opening punctuation such as `（「`.
  Search only the latter half of the row for breaks; split within a word only if longer than half a row. Break spaces aren't carried to the next row's start.
- **Hanging indent**: continuation aligns with the body's start, after leading spaces and list markers.
  - Markers include `⏺ ⎿ ❯ • - *`, `2.`, `3)`.
  - Vertical borders `│ ┃ ║` in the indent are redrawn; indent cells retain the row's background.
  - At most half a row of indentation.
- **Don't wrap padding**: if the rest of a row is only padding, stop at the phone edge rather than wrapping into several rows of dashes or solid background. Padding includes:
  - spaces with any background color;
  - pane-wide separators: `─ ━ ═ ╌ ┄`, such as Claude input-box borders and `╌` in permission dialogs;
  - gray user-message backgrounds in Claude (48;2;55;55;55).
- Never truncate the cursor row; the typing position must remain visible.

## 9. herdr wide-character redraw pitfall ("missing characters")

In herdr deltas, each streaming Chinese character is separately positioned with CUP, often overwriting the same wide-character position (`ESC[35;7H无`, with 无 as the example glyph).
Previously the left half was written first, then the right half (zero-width placeholder). Writing the right half triggered "overwriting a wide character's right half clears its left", erasing the glyph just written.
This caused missing Chinese characters and apparently large spacing in tab4 screenshots.

Now the right half is written separately (`putRightHalf`), clearing only the next wide character it overlaps. Verification: two real recordings from lab panes replay identically, row by row, to
`herdr pane read` (`terminal-observe-mixed` / `-permission` `.jsonl` + `.txt`).

## 10. Latency and frame coalescing

Measured on a lab pane on 2026-10-29 (the tables, the per-segment breakdown and the retest after #48 are in `docs/archive/integrations/terminal-records.md`):
- typing echo through the production hub has a median of about 37 ms;
- the phone parses, wraps and draws a frame in about 12 ms (`TerminalFrameCostTests`);
- Claude Code redraws about every 110 ms while streaming, which is slower than the pacing intervals below.

For people watching or driving a terminal from Agents, the target depends on the optional `pace` hint on
`terminal_subscribe`. A fast-changing pane can provide roughly 60 frames per second with classic herdr. The target
sets the minimum time between writes when there is output to send.

| Hint | Target interval |
| --- | --- |
| `desktop_local` | 8 ms |
| `desktop_remote` | 16 ms |
| `mobile`, omitted or unrecognized | 30 ms |

Web sends the hint on every subscription, including fit and view-only requests. A coarse primary pointer selects
`mobile`, using the same pointer test as terminal fitting. Desktop web uses `desktop_local` on exact loopback hosts
(`localhost`, `127.0.0.1`, `::1`, `[::1]`) and `desktop_remote` on other hosts.

The hub chooses the fastest active viewer's target for the shared watch. It includes the hint on `terminal.watch`.
When viewers join, leave or change their hint, a capable node applies the new target in place, keeping the epoch and
sequence. Each viewer has a bounded outbound queue. A viewer that falls behind disconnects and can resume from its
last sequence, while other viewers keep receiving frames.

The first frame after idle goes straight to the writer, so a typing echo pays no coalescing delay. While output is
continuous, the node measures how long writes take and whether more frames arrived during the write. A contended
slow write can widen the interval up to 60 ms. Faster writes bring it back toward the profile target. A transport
write can itself take longer than 60 ms.

The node joins waiting deltas as bytes, including chunks that split a UTF-8 character or a VT escape sequence. A
full frame replaces the waiting frames it covers. The last buffered frame still goes out after output stops, and
normal stream teardown drains pending frames before reporting the end. The deterministic Go tests exercise these
paths with a simulated clock and transport.

## 11. Phone control: real phone dimensions (option A)

When mirroring, Claude Code thinks the terminal is 172 columns wide and lays out for the computer, then the phone wraps again: the wrong experience. Opening the Terminal tab now **takes control** of the terminal:
the program sees columns × rows computed from the phone's current font size; Claude lays out at phone width (permission dialogs, diffs and spinner all drawn by Claude),
and keys go directly into the terminal. Settings › Terminal Size can switch back to Computer Size (mirroring, section 2).

### What herdr provides (measured, herdr 0.9.3)

- `herdr terminal session control <pane> --cols C --rows R`: pipes for stdin/stdout, no PTY; **shares the slot with `terminal attach`**.
  Immediately resizes the pane to C × R (`viewport_rows` in `pane get` and Claude separator width both change). stdout is the same `terminal.frame` as observe.
  One JSON per stdin line: `{"type":"terminal.input","text":"…"}` (or base64 `bytes`), `{"type":"terminal.resize","cols":C,"rows":R}`, `{"type":"terminal.release"}`.
- **Disconnects restore the size only while a herdr client is attached**: stdin EOF, `kill -TERM`, `kill -9`, `release` all restore the original dimensions (172×45), with Claude redrawing at computer width,
  when the computer's herdr window (or any other herdr client) is attached. **With no client attached, herdr leaves the pane at the controller's size** (measured in a throwaway herdr 0.9.3 session:
  123×44 → 57×41 under control → still 57×41 after release; with a client attached, back to 123×44), until a client attaches and lays every pane out again (#5339).
  `pane.layout` does not say what to go back to then: with no client it reports herdr's headless default (120×40) while the pane keeps the last client's size.
- Slot occupied (Ovis, another herdr client): without `--takeover`, immediately returns `{"type":"terminal.closed","reason":"terminal attach failed: … already has an attached client; retry with --takeover"}`;
  with `--takeover`, claims the slot and the old client exits after `terminal attach taken over`. We receive the same reason if someone takes it from us.
- A resize gives a full frame after about 6 ms; **same-size resize also gives a full frame**, with no SIGWINCH to the program (dimensions unchanged). The node uses this to obtain a fresh full frame when deltas exceed 256 KB,
  without reopening as observe does (which would restore computer size then switch back, redrawing Claude twice).
- `terminal attach` also emits herdr's redrawn grid (`ESC[?1049h` alternate screen + per-cell CUP), **not raw program bytes**. So "switch to SwiftTerm for raw bytes" is invalid:
  SwiftTerm would also receive in-place redraws and generate no scrollback. The existing VT subset already matches `herdr pane read` row by row, so no new Swift package (or `/tmp/persona-spm` mirror) is introduced.
- **herdr has no scrollback during control**: `pane read --source recent` returns only the current screen (31 rows), `max_offset_from_bottom` stays 0 even after Claude writes 60 lines;
  releasing to computer size restores the original 172-column history.

### Route

```
App ──terminal_subscribe {control:{cols,rows}, takeover?}──▶ hub ──terminal.watch {control}──▶ node ──session control──▶ herdr
App ──terminal_input {text, control?}────────────────────▶ hub ──terminal.input / terminal.resize (ordered events)──▶ node ──stdin──▶ herdr
App ◀──terminal (frames, same as mirror), terminal_control {state}── hub ◀──terminal.frame / terminal.end {control, taken}── node
```

- Keys use WebSocket → hub → node **events** (RPC methods run concurrently at the recipient, events run in arrival order); the node writes the control process's stdin instead of starting `herdr pane send-keys` per batch.
  The App converts key names to terminal bytes (`TerminalKeyBytes`: Return `\r`, arrows `CSI A–D`, modified `CSI 1;m X`, Ctrl+letter control characters, Alt ESC prefix, Shift+Enter `ESC \r`),
  with multiline paste wrapped as bracketed paste (`ESC[200~ … ESC[201~`).
- Size: terminal view computes columns × rows from font size (`onGrid`), uses the first immediately (subscription waits for it), then debounces keyboard changes, rotation and font pinching 250 ms before sending (`terminal_input` with `control`).
- One driving device per terminal: latest control subscription takes over; previous device gets `taken` and becomes view-only. Other devices can still watch (phone-sized frames).
- Hub serializes watch/unwatch per session (`callLock`), asking the node for the currently desired state each time; the final call leaves the hub's desired result.
- Release: App leaves Terminal tab / backgrounds / is killed → `terminal_unsubscribe` or WebSocket closes → no driver at the hub: switch to mirroring if viewers remain, otherwise `terminal.unwatch` → node resizes the pane back, then closes stdin.
  Phone disappearing without TCP close is detected by hub WebSocket ping (every 20 s, 15 s timeout). Node also has a lease: hub sends `terminal.keepalive` every 20 s; 75 s without it releases control.
- **Size after release** (#5339): before taking the pane the node reads the size its programs see from the pane's tty (`herdr.Client.TermSize`: `pane.process_info`'s shell → its terminal's window size;
  `pane.layout` when that fails). Letting go (unwatch, a watch that replaces the control, the lease, the hub connection ending) first sends `terminal.resize` to that size, then closes stdin (`Control.CloseAt`); frames after that are not forwarded.
  - **A herdr client attached** (the computer's window, a web Full view): herdr then lays the pane out at that client's size, as before; if several are attached, the most recently active one's (section 24).
  - **No client attached**: the pane keeps the size it had before the phone took it, not the phone's.
  - **Phone to phone** (the same phone subscribing again, another phone taking over): the next control inherits the first recorded size and the first lets go without resizing, so Claude is not redrawn at computer width in between.
    If the next control then fails to start, the node takes the pane at the recorded size and lets go at once (no takeover: a slot someone else holds is left alone).
  - **Taken over by another client** (Ovis, `terminal attach`) or ended by herdr: nothing is resized; the client holding the slot owns the size.
  - Only a node killed outright (stdin closed with no resize first) still leaves the phone's size, until a herdr client attaches.
- Slot occupied: node returns `attach_busy`; hub sends `busy` to App and mirrors first. App dialog "Another program on the computer is using this terminal" → Take Over resubscribes with `takeover`; View Only mirrors.
  Control taken away: node sends `terminal.end {control, taken}`, hub tells App `taken` and switches to mirror; App shows View Only · Take Over to reclaim it.
- Old node (ignores `control`, mirrors without `control: true`) / old herdr (no `session control`): hub reports `unsupported`, App mirrors. Old hub without `terminal_control` feature: App sends no control.

### Scrollback on the phone

During control herdr has no history and frames redraw in place, so the phone must accumulate history itself. Compare grids before/after each frame: if the first rows of the new screen equal old rows starting at k,
it scrolled upward k rows, and the old top k enter history (`TerminalGrid.scrolled`: at least the remaining third must match, including at least two nonblank, nonseparator rows, because spinner and input box keep changing).
Content scrolling more than a screen within one frame can't be recovered (herdr doesn't retain it either); the full process is in Chat.
Pre-control content isn't carried over (previously computer-width pane history was read once and placed above, wrapping unreadably on the phone; removed). Scrolling up shows only output produced since control began; see section 12.
Real-frame verification: replaying `terminal-control-scroll.jsonl` (Claude writing 60 lines at 44×30) gives history + screen with 1. through 60. exactly once, whether replayed frame-by-frame, node 30 ms coalescing, or coarse 250 ms merging (`TerminalControlTests`).

### Latency

Through the production hub, acquiring control takes under 100 ms and typing under control echoes in about 40–50 ms median; the slow tail is half that of `POST /keys`, because typing no longer queues behind separate HTTP requests and herdr processes.
Control returns to the computer as soon as the tab closes, about 5 s after the App goes to the background, and about 27 s after a phone vanishes without closing its connection (hub ping timeout).
A node without `session control` still observes and returns `control: false`; the App gets `unsupported` and only mirrors (`TestTerminalControlOnAnOldNodeOnlyWatches`).
The measurements are in `docs/archive/integrations/terminal-records.md`.

## 12. What scrolling up shows

The user wants the terminal to be a phone-sized PTY, with upward swipes scrolling within it; Claude Code in default mode, no environment variables or fullscreen configuration.
**Cleared history after resize / resume is normal and expected.** Upward scrolling therefore shows output since control began (phone width), not pre-control history or appended transcripts.

Measured (lab pane, herdr 0.9.3, Claude 2.1.312, controlled at 45×30):

| Case | herdr scrollback | `terminal.scroll {lines, direction}` (herdr wheel) |
| --- | --- | --- |
| Shell (`seq 1 100`) | Grows normally (579 → 680 lines) | Scrolls herdr history; frames show the scrolled viewport (offset 0 → 20 → 0) |
| Claude default mode, 70-line reply | **Always 0** (`pane read recent` only one screen, 31 rows) | Nothing to scroll, no change |
| Claude fullscreen (`"tui": "fullscreen"` or `CLAUDE_CODE_NO_FLICKER=1`) | 0 (alternate screen) | Forwarded to Claude, which scrolls its own UI at 45 columns; 46 PageUps reach the chat start. SGR wheel bytes `ESC[<64;x;yM` work too |

Also: Claude Code clears terminal scrollback on resize and only redraws the current screen (main-session measurement), so a controlled pane restored on the computer also retains only about one screen; the conversation itself is unaffected.
herdr resizing doesn't lose history (shell pane retained 300 lines before and after control).

**Correction (2026-10-30)**: the same lab Claude process later accepted wheel events—the user scrolled upward in herdr on the computer, and Claude drew a pinned question and "Jump to bottom (click) ↓";
the phone could scroll it through herdr `terminal.scroll` too. Claude 2.1.312 has a fullscreen trial that switches rendering without user configuration (default profile settings.json already had `"tui": "fullscreen"`);
the reason it didn't respond at 23:00 above wasn't established. Moshi scrolls without configuration because it runs a herdr client: that client always captures the mouse, sends wheels to herdr,
which forwards to programs with mouse reporting enabled (Claude fullscreen), letting them redraw chat history, or scrolls its own history otherwise (shell, classic Claude rendering).
So the phone follows Moshi: under control, vertical finger swipes = wheel events, via hub (`terminal_input.scroll`) → node → herdr `terminal.scroll`; herdr decides the recipient (feature `terminal_scroll`; old hub/node only scroll local phone history).

Before takeover (evening 2026-10-29), phone history was locally accumulated by comparing grids and keeping rows scrolled off the top (section 11 "Scrollback on the phone", verified with real-frame replay).
Now all swipes under control are herdr wheel events; locally accumulated history is only used without control (mirroring). Section 16 covers wheel coordinates and event count.

Tried, not adopted: render the transcript in Claude style above the terminal on the phone (branch `lane/terminal-transcript`, `TerminalHistory.swift`, sanitized long-chat fixtures and seam alignment).
User rejected it: the terminal should contain only what it emitted.

## 14. Terminal rises from the bottom, Moshi-style key bar

- Previously Terminal was a chat-page tab under the header (title, companion bar, tabs). Scrolling or keyboard-driven header expansion changed terminal height, **resizing the pane under control** and making Claude reflow every time.
- Tapping Terminal now opens from the bottom over the full page (`TerminalCover`, fullScreenCover + transparent background). Only a thin top bar (size, handle, settings, Close), following a downward drag;
  dismiss after 140pt or projected travel over 420pt, otherwise spring back. Tapping the handle or Close (Close Terminal, 44pt, test `terminal-close`; the bar is `terminal-bar`) closes too, as does VoiceOver's escape. Dimensions only change with keyboard. Measured 47×35 (previous tab 45×29).
- The bar sits above the screen, so it is there in every state (#4328: the no-terminal state used to replace the view that held it, and nothing closed the cover). With no terminal (the stream ends "not running") the screen is an `EmptyStateView`: a Claude Code session offers **Resume Session** (`POST /api/v1/sessions` with `resume_session_id`; the node keeps the launcher, model, modes, directory and tab name it ran with), other agents say a message resumes them; the key bar is hidden and the area drags down like the bar (`TerminalNotRunningTests`).
  Android (#4345) shows the same empty state in place of the terminal, drawn in the dark palette since the terminal is dark in either appearance (`TerminalScreen.kt` `TerminalNotRunning`); Resume Session retries the stream at once on success and shows the hub's words on failure (`TerminalViewModel.resume`, `TerminalCriticalPathTest`). Its key bar stays: the page has its own Back.
- Key bar follows Moshi's Toolbar (measured its settings preview): glass capsule (`TerminalKeyBar`), 44pt high, padding 5 horizontal / 4 vertical, 36pt keys, gap 6.
  Ctrl / Esc / Tab use JetBrains Mono, others SF Symbols (Moshi uses Lucide; not added). Double-tap Keyboard = Return. Previously separate 40pt glass circles.
- Chat top bar no longer has Chat / Terminal / Git / Files tabs: Terminal is top-right button; Files / Git via left swipe or ··· menu (`docs/apple/ios.md`).
- Keyboard reduces terminal rows (`testDrivingTheTerminalSendsItsBytes`). Caveat: XCUITest typing switches the simulator to hardware-keyboard mode; afterward soft keyboard doesn't appear and terminal doesn't yield rows,
  failing this test (also on clean master). Without Simulator.app this can't be reversed; create a new simulator through `scripts/app/sim-boot.sh "<new name>"`.

## 15. Tap terminal = click inside it; keyboard only from the key-bar button

- Claude Code fullscreen has clickable areas: pinned top questions (jump to them), Jump to bottom. Previously every phone terminal tap opened the keyboard.
- Now like Moshi: under control, tap = left-click that cell (`terminal_input.click` → hub → node `terminal.click` → herdr `terminal.mouse` press + release, zero-based column/row;
  verified Jump to bottom returns Claude to the bottom). Links still open, double-tap still pastes. Only the right-side Keyboard button opens the keyboard (double-tap sends Return), avoiding accidental keyboard activation. Feature `terminal_click`.
- Default size 15 (Moshi on 6.9-inch screen fits about 46 characters; previous 13 fitted 56). Key-bar keys normally show only text/icons, with background only while pressed/locked, like Moshi.
- Selection / copying (like Moshi): long-press a word, drag without releasing to expand; after release, system-style handles at both ends (`SelectionHandle`: line + dot above start / below end, 44pt touch width).
  Dragging moves that endpoint; Copy / Select All menu returns afterward beside the selection without covering it (`editMenuInteraction(_:targetRectFor:)` returns the whole selection).
  A drag starting on a handle neither scrolls the view nor sends terminal wheel events (`gestureRecognizerShouldBegin`).


## 16. Codex won't scroll upward: wheel events need a cell and one event per line

User: phone-controlled Codex terminal won't scroll upward, while Claude does. Measured on a Linux development machine (herdr 0.9.3, Codex 0.163.0) and hub machine (herdr 0.9.5, same Codex),
lab pane at 45×30. Codex config was temporarily overridden with `-c`, never changing user config:

**Codex terminal behavior** (raw output recorded with `script`): enables alternate screen (`?1049h`) and mouse reporting (`?1000h ?1002h ?1003h ?1006h`, SGR),
disables alternate scroll (`?1007l`). Main UI is a scrollable chat: scrolling up shows "↓ Back to bottom · esc" at bottom; `enter/esc` returns to latest.
**After a chat turn, its question is pinned on screen row 0** (like Claude fullscreen); chat below, input/status occupy the bottom 5–6 rows.
No separate transcript overlay: Ctrl+T only expands collapsed tool output in place ("… +71 lines (^t to view transcript)").

| Input sent to Codex under control | Result |
| --- | --- |
| `terminal.scroll {lines, direction}` (old input) | **No movement** (0.9.3, pinned question). Codex on 0.9.5 had only run `!` commands, no pinned question, so could scroll one row |
| SGR wheel `ESC[<64;x;yM` in chat area (rows 1–23) | One row per event |
| Same, row 0 (pinned question) or input/status | No movement |
| PageUp / PageDown | About one screen (22 rows), can return |
| Shift+↑ / Shift+↓ | Not scrolling (input history/editing) |

**What herdr `terminal.scroll` actually does** (identical in 0.9.3/0.9.5, verified with a program recording received bytes):

- With mouse reporting (any 1000/1002/1003, with or without 1006): **one command = one wheel event regardless of `lines`**; position is zero-based `column` / `row`,
  defaulting to top-left 1;1. Also numeric `modifiers` (shift = 1 → `ESC[<68;…`).
- Alternate screen + 1007, no mouse reporting: one command = one ↑ / ↓.
- Neither (shell): scrolls herdr history; `lines` works, N one-line commands = one N-line command; position irrelevant.

Two causes: missing position puts the wheel at 1;1, on Codex's pinned question where it ignores it; even at the right position, a swipe of N rows emits one event, moving Codex only one row.
Claude works because it accepts wheels anywhere (row 0 and input included) and accelerates (1 / 2 / 4 / 8 events scroll 0 / 1 / 3 / 10 rows).

**Fix** (real-terminal / Moshi behavior: Ghostty sends one wheel event per finger-traversed row to mouse-reporting programs, at the finger's cell):

- App records the initial touch cell (`TerminalScrollView.wheelAt`, screen coordinates, zero-based), used for the entire drag and momentum;
  `terminal_input` carries `at: [column, row]`.
- Hub forwards unchanged to node (`terminal.scroll {session_id, lines, up, column, row}`), omitting position if App didn't supply it.
- Node (`herdr.Control.Scroll`) splits `lines` into N `lines: 1` commands at that cell; without position (old App/hub), use screen center, never 1;1.
  Thus **old Apps such as TestFlight 28 can scroll Codex after hub/node deployment alone**; new App adds finger position. Maximum 120 events per call.
- Verification: `TestLiveControlWheel` (`-tags herdrlive`, `PERSONA_LIVE_WHEEL_PANE=<pane>`) controls a real pane via node code, scrolls up 5 rows (screen must change), then down 5 (must restore);
  passed on the development machine's pinned-question Codex (0.9.3), hub Codex (0.9.5), and local lab Claude.

Remaining difference (same as Moshi/real terminals): starting a swipe on Codex input/status or pinned question doesn't scroll, since it only accepts wheels in the chat area; Claude accepts anywhere.

## 17. Control is sluggish over a slow link

User: a development machine connected through a SOCKS5 proxy on the hub machine (`docs/server/server.md`, NAS section step 7) becomes very sluggish for scrolling and input when its terminal is controlled.

**Link measurements** (requests locally on the hub machine, excluding phone → hub; `fs.list` of a small directory represents hub → node → hub round-trip, reading the first 512 KB of a file represents throughput):

| Machine | Round trip (ms, n=11) | Throughput (KB/s, n=5, fewer than 10 samples, not a baseline) |
| --- | --- | --- |
| Proxied development machine | min 158 / p50 159 / p90 198 / max 210 / mean 167 | min 75 / p50 520 / max 626 / mean 443 |
| Same-LAN Mac (persona-link) | min 6 / p50 7 / p90 9 / max 10 / mean 8 | min 1477 / p50 1999 / max 2432 / mean 1916 |

Under control, each key or wheel movement needs that round trip before echo; unavoidable link cost. Three other delays were ours:

1. **Synchronous node frame sending**: `frameGate` held its lock while calling `peer.Notify`, directly writing stdout. Slow links blocked writes and herdr reading,
   queuing frames in order while the phone kept drawing old screens. Time-only 30 ms merging concatenated deltas without reducing bytes.
   Sending now uses a separate goroutine. Frames that arrive during a write merge and go out once the link and the
   pacing interval allow. When waiting deltas exceed the last full-frame size or 16 KiB, whichever is larger, a
   control stream that can redraw asks herdr for a full frame using a same-size resize. If the backlog reaches the
   last full-frame size or 256 KiB, whichever is larger, the host reader waits for room. One incoming frame can
   cross that limit. The reader can resume when the pending frame is sent or replaced by a full frame. This also
   bounds the waiting buffer on observe streams and when a redraw is delayed.
   At stream end, the gate waits for the active write and sends the remainder before the node reports `terminal.end`.
2. **App sent N messages for N scroll rows**: `TerminalWheel` called back per row, `wheel` sent `terminal_input` per row. Hub/node already accept `scroll: N`, with node splitting into N wheel events beside herdr (section 16). Now one movement sends one message.
3. **Glass over terminal**: in the glass style the terminal was a blur source for top bar, key bar and two edge areas, recalculated each frame.
   Terminal pages now use opaque panels in every style (`LocalGlassLevel provides GlassLevel.Solid`). Canvas no longer draws background rectangles/glyphs for default-background spaces,
   so frame drawing cost depends only on visible text.

Phone rendering (`dumpsys gfxinfo`) and real-session key/wheel round trips weren't measured: the former needs the user's phone on adb, the latter requires injecting keys into active user sessions.

## 18. Web clipboard: paste images/files, copy, OSC 52

Web terminal clipboard works both inward (screenshots/files, like Moshi web) and outward (selected text, program OSC 52). Both share `lib/terminal-clipboard.ts` (pure logic) and
`session/terminal/clipboard.ts` (browser side); hints use page toasts, upload status appears at the terminal top. `escapePastePath` and
`dragHasFiles` live in the import-free `lib/paste-path.ts` (re-exported by `terminal-clipboard.ts`), because a composer's file drop on the first screen uses them too.

### Pasting images / files

Paste screenshots with ⌘V / Ctrl+V or drag files from a file manager. Files upload to **the computer hosting the pane**, then their paths are typed into the pane, letting Claude Code / Codex read images as attachments by path.

**Flow** (`lib/terminal-clipboard.ts`, `session/terminal/clipboard.ts`, `uploadFiles` in `feed.ts`):

1. Capture `paste` on the panel container: `clipboardData.files`, falling back to `items` with `kind=file`; drag/drop uses the same path.
   Key-bar Paste first tries images from `navigator.clipboard.read()` (when permitted), otherwise text. ⌘V (Mac) and Ctrl+Shift+V trigger `paste` with files;
   **Ctrl+V on Windows/Linux doesn't**: xterm sends `^V` and cancels the key event, preventing browser paste (measured in #2700 on 2026-11-05 and confirmed in xterm source; this was previously documented incorrectly).
   Still true in Single pane (use Ctrl+Shift+V or key-bar Paste); Full view handles Ctrl+V now, see section 26. Text-only clipboard uses the original text-paste path unchanged.
2. Accept only **while controlling**: View Only (or control taken elsewhere) shows "Take over the terminal before pasting files", uploading nothing.
3. Each file: `POST /api/v1/machines/{mid}/files?name=<filename>&dest=terminal` (raw bytes, `application/octet-stream`, same API as chat Send File and new-Agent attachments,
   `docs/protocol/protocol.md`, "Sending files"; web also shares `sendFile` in `lib/attachments.ts`). Hub forwards 1 MB chunks to that node (`file.upload.begin / chunk / end`, `begin` carries `dest`),
   never holding the whole file in memory. Timeout 60 seconds + 1 second per 100 KB. Unnamed clipboard images get type-based names (`image.png`, `image.jpg`…).
4. Node stores at `<node directory>/uploads/terminal/<YYYY-MM-DD>/<16 random hex digits>-<sanitized filename>` (directories 0700, files 0600), returning an absolute path.
   Separate from chat image attachments (`uploads/<date>`), so cleanup doesn't affect those.
5. After all uploads, xterm `term.paste()` types paths: `paths.map(escape).join(" ") + " "`; xterm adds `ESC[200~ … ESC[201~` when bracketed paste is enabled.
   `escape` adds a backslash before characters other than letters, digits, `_@%+=:,./-` and non-ASCII (`escapePastePath`), so paths with spaces, quotes or `$` remain one shell word.
   No automatic Return.
6. **Guard**: during upload, the user may switch session, close panel, lose control or switch to View Only. Recheck on completion (`pasteVerdict`): destroyed feed says "Terminal changed during upload; not pasted";
   no longer controlling says "Terminal control ended during upload; not pasted". Neither types into the pane (files already exist on the computer, just aren't pasted).
7. UI: "Uploading xxx.png…" bar at terminal top, multiple files shown as "and N files"; failures, limits and guard rejection use toasts (errors disappear after 5 seconds); dragging over the panel draws an accent outline.

**Security (paste / drop)**

- No new API or unauthenticated entry: existing hub `POST /machines/{mid}/files`, same device-token auth. `dest` only accepts `terminal`; other values return 400.
- Filename is only a name: node replaces `/`, `\`, control characters with `_`, `..` or empty with `file`, truncates long names. Node constructs the final path inside the date directory; clients cannot inject paths.
  Tests cover `../../../etc/passwd`, absolute paths, `..\..\x`, NUL, `a/../../b.png`; all stay in today's directory.
- 50 MB limit (`proto.MaxTerminalUploadBytes`; hub rejects from `Content-Length`, node rechecks at `begin`, web checks after selection). Chat Send File remains 200 MB.
- Files 0600, directories 0700, random prefixes: other local users can't read or guess filenames. No executable bit.
- No type allowlist: screenshots, PDFs, logs and CSVs are intentional user drops, only stored, never executed. Image type only names extensionless clipboard images.
- Cleanup: on startup the node deletes date directories older than 7 days under `uploads/terminal/` (only date-named directories, other entries untouched). A resident node doesn't rescan until restart, so files may remain several extra days.
- Old hub/node ignore unknown `dest`: uploads still work but land in system temporary storage without cleanup (a new hub before an old node still enforces 50 MB).

**Can iOS / Android reuse this API?** Yes, no server changes. They already use `POST /machines/{mid}/files` (chat Send File, uploading to computer temp storage);
adding `dest=terminal` stores under Persona. Escape returned paths as above, then type through `terminal_input.text` (wrap `ESC[200~ … ESC[201~` yourself).
Android not implemented yet.

### iOS / Mac (#3083)

Same route/rules as web (UI test `TerminalFilesUITests`: hold Paste for menu, tap Files for picker). Pure logic in `apple/Persona/Views/Session/Terminal/TerminalFiles.swift` (`TerminalPaste`: escaping, naming, guards, messages; `TerminalUploads`: uploads/path typing), unit test `TerminalFilesTests`.

- **Entry**: iOS Paste key tap still pastes text; **hold** opens Paste Text / Photos / Files: multi-select photo library including videos, or Files App.
  Settings › Key Bar can enable a separate paperclip Photos / Files key (hidden by default: another key exceeds phone width and makes the bar horizontally scroll).
  Mac ⌘V pastes Finder-copied files or screenshots (only if clipboard contains images without text; with text, original text paste, same decision as composer `MacPaste`). Files can also be dropped on terminal (accent outline while dragging, only under control); key bar works too.
- **Upload**: `APIClient.upload(…, dest: "terminal")`, sequentially; reject over 50 MB or empty files; directories aren't uploaded, with "Can't upload folders; drag files from inside".
  HEIC / TIFF etc. from photo library convert to JPEG (`image.jpg`); PNG / JPEG / GIF / WebP and videos unchanged. Unnamed items named by type (`image.png`, `video.mov`).
- **Paths**: same escaping as `escapePastePath` (`TerminalPaste.escape`), space-separated with trailing space; whole string bracketed (`ESC[200~ … ESC[201~`; App doesn't know whether `?2004` is enabled, always wraps like multiline paste), sent through `terminal_input.text`, no Return.
- **Guard**: only while controlling (otherwise "Take over the terminal before pasting files"); session changed or terminal closed during upload: "Terminal changed during upload; not pasted"; no longer controlling: "Terminal control ended during upload; not pasted".
  Upload status at terminal top; failures use toast.

### Drag file-panel entries into terminal / composer (#2333)

Like Moshi web (`application/x-moshi-file`, inserts `@relative-path `): file/folder rows are draggable; terminal drop types `@path `, composer drop inserts at cursor.
Rows look unchanged, only become draggable. Pure logic `lib/entry-drag.ts`; terminal `dropEntry` in `feed.ts` (before upload handling in `drop`); composer `dropEntry` in `Composer.tsx`.

1. **Payload**: custom `application/x-persona-file`, JSON `{mid, path, dir}` (machine id, absolute path, directory flag). No `text/plain`, so dropping elsewhere doesn't paste an absolute path.
2. **Terminal**: same accent outline as desktop file drops; **no upload** on drop, path relative to pane working directory:
   - inside working directory: relative (`src/a.ts`); directories end `/` (`src/`), working directory itself `./`;
   - outside or unknown working directory: absolute;
   - another computer: "This file is on another computer and can't be dropped into this terminal", no typing;
   - only type under control, otherwise same "Take over the terminal before pasting files" (View Only accepts drop to explain why rather than showing forbidden cursor);
   - escape with `escapePastePath` (same as file paste; spaces, parentheses, `$` remain one shell word), prefix `@`, suffix space, use `term.paste()` (xterm brackets `ESC[200~ … ESC[201~` if enabled), no Return.
3. **Working directory**: standalone terminal uses pane-list `cwd` (herdr's pane directory, refreshed every 8 seconds), falling back to session directory (`cwd` prop on `TerminalPanel` → `TerminalFeed.cwd`).
4. **Seeing both**: only one side panel at a time, so standalone pane header has Files (wide screens only, touch can't drag), opening its directory's file panel beside the terminal.
   Switching pane while file panel is open leaves it in the original directory, causing outside-directory or another-machine cases above.
5. **Composer**: same drag inserts `@path ` at cursor (adds preceding space if needed), relative to session directory like @ menu, without escaping (not shell; paths with spaces aren't read as one `@` by Claude Code, also true of menu, unchanged); files from another machine can't be referenced.

End-to-end: `scripts/test/web_files_drag_e2e.py` (fake hub `MOCK_TERMINAL_STREAM=1 MOCK_TERMINAL_CONTROL=1 MOCK_TERMINAL_PANES=1`, usage at script top), asserts fake hub's `terminal_input`; unit test `web/src/lib/entry-drag.test.ts`.

### Copying, OSC 52, IME and fonts

Copying was prompted by Moshi's browser copying herdr content on the user's machine. It works because Moshi is a full herdr client (herdr emits OSC 52 when considered remote;
user forced this with `SSH_CONNECTION` in a systemd drop-in, otherwise herdr invokes `wl-copy` on the computer). Browser `@xterm/addon-clipboard` writes received content to `navigator.clipboard`.
Single pane reads herdr's observe/control streams, which don't carry it ("Program OSC 52 and color queries never reach pane streams" below). Web implements:

- **Copy selected text** (`keyDecision` in `lib/terminal.ts`, `copyWith` / `copyNotice` in `lib/terminal-clipboard.ts`, `terminal/clipboard.ts`): with selection, ⌃C / ⌘C / ⌃⇧C copies; without, ^C goes to the program as before.
  Clear selection after success (otherwise next ⌃C copies again instead of interrupting). Try `navigator.clipboard.writeText`, then hidden textarea + `execCommand("copy")` if denied or non-HTTPS, explaining
  "This page isn't HTTPS; browser clipboard API unavailable, compatibility method used". If both fail, report failure. Key bar offers Copy Selected Text, enabled with selection.
  Touch xterm.js lacks drag selection; phones currently select in wrapping mode (View Only screen drawn by page, system long-press selection available).
- **OSC 52**: load pinned `@xterm/addon-clipboard` 0.2.0 (for `@xterm/xterm` 6.0.0). Program clipboard writes directly; browsers requiring a gesture (Safari, Firefox) show "The terminal program wants to copy text" + Copy if blocked.
  **Read queries (`OSC 52;c;?`) always denied**: provider `readText` returns empty; programs cannot read the user's clipboard (empty-clipboard response). Empty writes and writes over 1 MiB ignored.
  Unreachable in Single pane streams ("Program OSC 52 and color queries never reach pane streams" below); Full view loads the same addon and receives it (section 24).
- **IME**: page key handling (Shift+Enter, copy) yields on `isComposing` or `keyCode === 229`, leaving composition to xterm.
- **Fonts**: before opening xterm, wait for `document.fonts.load("<size>px <font stack>", "W中")` (中 is the CJK measurement glyph), up to 1.5 seconds, avoiding late fonts and wrong cell measurements. JetBrains Mono in `--font-mono` currently has no `@font-face`, using local fonts,
  so this returns nearly immediately today; useful once web fonts are bundled.
  The shared stack includes DejaVu Sans Mono and Liberation Mono before UI/platform fallbacks for Linux (#5768).
  A missing desktop family can resolve through Fontconfig to a proportional face, inflating xterm's W-based cell
  width and its letter-spacing correction. The range-limited, size-adjusted CJK face goes first in the terminal stack
  so a named fallback containing CJK glyphs cannot shadow it.
- **Shift+Enter → `ESC CR`** already existed (`encodeKey` and key handling in `feed.ts`); moved to `keyDecision` with IME exception added.

### Program OSC 52 and color queries never reach pane streams

None of herdr's three pane-level streams (`session observe`, `session control --takeover`, `terminal attach --takeover`) carries program OSC 52 or color queries: they are VT redraws of herdr's pane grid, not raw program output.
herdr (libghostty-vt based) handles program OSC 52 with its own clipboard writes and sends them only to full herdr TUI clients. Full view is one (section 24), so OSC 52 works there and not in Single pane.
The measurement, in a temporary tab, is in `docs/archive/integrations/terminal-records.md`.

### Can herdr's own copying reach the web?

No API for it in herdr 0.9.5 (protocol 22):

- `herdr api schema --json` has no clipboard / OSC requests, events or subscriptions; only `pane.copy_motion` and `pane.copy_search` (moving/searching in copy mode, not retrieving text).
- Events: `layout_updated`, `pane_*`, `tab_*`, `workspace_*`, `worktree_*`, `pane_output_changed` (no content).
- Possible approach: node maintains a hidden full herdr client (`herdr session attach` in PTY), parsing OSC 52 from its output. Expensive: extra-client size/focus, resources, and user must set `SSH_CONNECTION`. Not done here.
  If herdr adds clipboard events later: node subscribes → hub forwards → web shows "Copied to clipboard" + Copy (browser needs gesture). Web button already exists for incoming program OSC 52, above.
  **(2026-11-05: section 24 implements this path—Full view is a node-run full client in a PTY, and OSC 52 works there; still absent from Single pane streams.)**

### Color queries: not implemented because they never reach the browser

Measured `CSI ? 996 n` → `CSI ? 997 ; 1 n`; `OSC 10;?` / `OSC 11;?` → `rgb:c8c8/c8c8/cece` / `rgb:1b1b/1e1e/1c1c`: **herdr answers itself**, using its theme.
Queries never appear in any of the three streams (browser xterm never sees them), whether control is active or not. Consequences:

- Browser query handlers would be dead code. Even if passed through later, herdr already answered; a second web reply would inject unwanted input into shell or Claude input fields.
- Programs see herdr's dark/light colors, not the web's current appearance. Switching web to light leaves Claude Code believing the terminal dark. Change herdr's theme on the computer, or wait for client-specific color reporting.
- Same for DEC 2031 (color-scheme change notification): no recipient.

Not verified: whether herdr proactively emits `CSI ? 997 ; n n` on theme changes after DEC 2031 is enabled (only query/reply tested).

## 19. Standalone terminal: open without an Agent (web)

User asked "Doesn't Persona have a terminal?" It always did, but only in an Agent session's side panel (`sessionCan(s, "terminal")`),
not ordinary shell panes without Agents, new shells on a computer, or herdr spaces/tabs/panes. Moshi web has a computer → herdr workspace → tab → pane tree,
allowing any pane as terminal and new tabs. Follow that, **reuse the same stream and `TerminalPanel`, no second terminal implementation**.

### Pane address: `pane:<pane id>`

Previously streams (sections 2/11) resolved pane from session id (`paneFor`: `agents[id].PaneID`). Non-Agent panes lack session ids, so add
`pane:w1:p2` (herdr pane id prefixed `pane:`; other hosts already prefix pane ids, e.g. `pane:orca:…`). **Only three terminal calls accept this address**:
`terminal.watch` / `terminal.unwatch` (including control, keys, wheel, click, keepalive, which resolve by stream id whether session or address), `session.screen`, `session.screen.before`
(old node/herdr without live streaming: screen polling and history). Other `session.*` (`send`, `interrupt`, `keys`…) remain session-id-only:
**can't use the address to send messages into a shell** (`TestPaneAddressReachesOnlyTheTerminal`).

On an address, node validates the pane against the host's latest snapshot (refresh once if missing); otherwise `pane … is not running`, never pointing outside snapshots.
Web opens panes with Agent sessions by **session id** (sharing the exact hub stream with chat terminal panels, same control/taken rules); only sessionless panes use addresses.
The iOS app opens a plain terminal by its address too (the Terminals page, Open Terminal Here); such an address has no session row, so the app's gate for streams and keys lets it through on its own (section 30).

### List panes: `panes.list`

No new polling: `lookAt` (node's `session.snapshot` on each herdr change) already receives all panes (`Layout.Panes`, Agent or shell), now retained with spaces/tabs in node `layouts`.
`panes.list` reads this cache, taking a snapshot only if over 3 seconds old (or host never captured). Response grouped by host:
`{hosts: [{kind, stream, control, new_tab, workspaces, tabs, panes}]}`; panes include `agent` / `status` (host-reported) / `title` / `cwd` / `session_id` (with Agent session) / `terminal` (address above).
Hub: `GET /api/v1/machines/{mid}/panes`, feature `terminal_panes`.
A pane with no Agent carries `foreground`, the program in front as the host names it (`zsh` at its prompt, `vim`, `npm`…; herdr `pane.process_info`, Orca `terminal.inspectProcess` (#17039), asked for each such pane on every list, at most 1.5 s, nothing on the screen read; #4754). A pane Persona opened for a stopped Agent carries `agent_session`, the stopped Agent's session (#4754). Herdr identifies the pane by its `persona_tab` mark. On Orca the node uses its live record or, after a restart, a matching saved terminal identity. Clients label the pane as that Agent's terminal. **Close finished terminals** (`POST /api/v1/machines/{mid}/panes/close_finished`, `docs/protocol/protocol.md`) closes the confirmed panes only after rechecking them; see [Cleanup by hand](engines.md#agents-run-in-a-terminal).

### New terminal: `panes.new` (optional, explicit action)

`POST /api/v1/machines/{mid}/panes {workspace_id, kind?}` → node calls host `CreateSlot` (herdr `tab create --no-focus`, computer view doesn't jump) to open a tab in that space,
named `shell` (`-2` suffix on collision), at **the space's own directory** (host-reported, otherwise home). Returns `{pane, terminal, tab_id}`, then web opens it. Called when the user clicks + beside a space, or Open Terminal Here in the file page.

**No workspace yet**: a computer whose engine opens tabs (`new_tab`) but has no workspace still gets a terminal. Where the hub has the `pane_new_space` feature, clients show "No terminals open on this computer." with **New Terminal** (and a home-folder entry in the computer's menu), which sends `{kind, cwd: "~", new_space: true}`. The node finds no workspace to put the tab in and calls the host's `CreateSpace` in that folder (the home folder for `~`), the way an Agent start does, and names its first tab `shell`; Open Terminal Here on such a computer takes the same path. A node without the `pane_new_space` capability would answer "no workspace", so the hub answers 409 `node_outdated` ("update this computer") to `new_space` instead. With no host that opens tabs, or a hub without `pane_new_space`, clients say terminals appear when an Agent starts there.

**Open Terminal Here** (#5832; hub feature and node capability `pane_cwd`): the request may carry `cwd`, a folder (`~/…` or absolute). The node checks it with the read guard (a key folder or iCloud Drive is refused) and that it is a folder, and gives it to the host as the new tab's starting directory; with `cwd` and no `workspace_id` the tab opens in the first workspace of a host that opens tabs. The folder is never typed into the shell, so a request still cannot run a command (the rule below). Orca is the exception in form, not in effect: its `terminal.create` does not honour a starting directory for this kind of create (Orca 1.4.277), so the node asks for the terminal with `command: "cd <folder>"` (the folder checked and quoted, delivered by Orca once the shell is ready), and only when the folder is not the worktree's own. That line is part of the request that makes the terminal and reaches no other shell; the request still names only a folder, and a user's terminal gets no launch grant (`orcaHost.OpenShell`, #17036). With `cwd` and no `workspace_id`, Orca's terminal goes into the worktree that holds the folder, else the one Orca shows. The hub answers 409 `node_outdated` for `cwd` to a node without the capability rather than open the terminal elsewhere. The earlier rule that a request could not name a directory is relaxed for this: a full device can `cd` anywhere in the shell it opens, so starting there gives nothing more.

### Home space: `panes.home` (#24420)

Each computer keeps one workspace for the user's own shells, apart from the Agents' workspaces; the clients call it **My terminals** and never show its herdr label.

- **Which workspace**: the node decides, and says so in `panes.list`: on the computer's own classic herdr server (never herdr-core, Orca or a named herdr session, whose ids are qualified `@<session>:<id>` and whose labels carry the session's name in front), the workspace labelled exactly `Persona ~/`, the lowest id (string order) when several are. Its `workspaces[]` entry has `role: "home"` (`proto.PaneSpaceRole`, a closed type; an unknown role reads as an ordinary workspace), and the classic herdr host's `abilities` has `home_space: true`. A node without the `pane_home_space` capability sets neither. Sessions running in it, and the sub-Agents listed in their root's space there, carry `space_role: "home"` beside `space_id` / `space_name` ([agent-states.md](../protocol/agent-states.md)). Clients find the space by its role, never by matching a label.
- **Why that label**: herdr names a workspace it opens without a name after its folder, and a workspace opened in the home folder `~`, so herdr's own `~` workspace (often the first one, full of Agents) is an ordinary Agent workspace everywhere. `Persona ~/` ends in a `/`, which no folder's name or git branch can hold, so herdr never gives it; herdr keeps custom labels and workspace ids across its restarts, so the node keeps no state of its own about which workspace it is.
- **Not an Agent's**: nothing done through Persona makes or unmakes the home space. A workspace the node makes or renames on classic herdr with a label it was given (a task's title, a new space's name, a rename) never gets `Persona ~/`: that label becomes `Persona ~` (`ordinarySpaceLabel`, in `herdrHost.CreateSpaceEnv` and `herdrHost.RenameSpace`). A rename of the home space itself (`space.rename`, `worktree.rename`) is refused `home_space_rename` (`rpc-errors.home_space_rename`, worded in the reader's language) with nothing renamed. Every reader that places an Agent or a folder leaves the home space, and any other `Persona ~/` workspace of the own server that could take over from it, out through one test (`homeSpaceCandidate`): Open Terminal Here with no workspace (`firstLaunchSpace`), the workspace that holds a folder (`herdrHost.directorySpaces`, so neither a runtime's terminal through `launchSpaceHolding` nor a worktree made from a folder alone goes under it), the folder spaces other sessions join (`terminalWorkspaces`, "One folder, one space": an agy or desktop app session in the home folder keeps its folder's own space) and the workspace catalog (`workspaces.list`, so the Agents workspace tree, the workspace board and the task pickers neither show it nor offer it). An Agent's start (`workspaceFor`) looks for a workspace named after its folder, which is never it. Anything else that labels a workspace `Persona ~/` on the computer (the user in herdr, a local Agent renaming one) makes it a candidate: that is accepted, since such a process already runs as the user beside those shells.
- **`panes.home {reuse, cwd}`** (a node method of its own, `node/panes_home.go`; an older node answers it as an unknown method): calls take turns on the node; each takes herdr's snapshot afresh, then finds or makes the space, then opens or picks a shell. The space is made on first use with `workspace.create {cwd: <home folder>, label: "Persona ~/", focus: false}`, its first tab renamed `shell`. With `reuse`, the answer is the space's highest-numbered tab whose every pane is a plain shell (no `agent`, no `session_id`, no `agent_session`), its first pane; with none, a new tab. Without `reuse`, always a new `shell` tab (`shell-2`… as the space's names leave free), in `cwd` when given (checked as `panes.new` checks it: the read guard, a folder; never typed into the shell), else the home folder; when the space was only just made, that tab opens beside its first one. Nothing is focused on the computer, and its panes get no `persona_tab` mark, so **Close finished terminals** never takes them. The answer is `panes.new`'s: `{pane, terminal: "pane:<id>", tab_id}`.
- **Refusals**: herdr not running is started as for an Agent's start (`ensureHerdr`, where the node may start it); still not answering is `engine_missing` with the engine's words as `detail`. A computer whose engine has no classic herdr host (Herdr App's herdr-core, Orca, Tern) is refused `home_space_unavailable` (`rpc-errors.home_space_unavailable`, worded in the reader's language).
- **Hub**: `POST /api/v1/machines/{mid}/panes {home: true, reuse?, cwd?, kind?}` (feature `pane_home_space`), full devices only like every pane route. `home` with `workspace_id` or `new_space` is a 400; a node without the `pane_home_space` capability, or one without `pane_cwd` for `cwd`, is answered 409 `node_outdated` before the node is asked, and an older node the hub has not heard from yet (it then counts as able) answers `panes.home` as an unknown method, which the hub answers 409 `node_outdated` too. Only `{reuse, cwd}` reach the node; `kind` is ignored (the node uses the host that keeps the space). An older hub ignores `home`: without `cwd` it answers 400 `workspace_id is required`, but with `cwd` it opens an ordinary shell (`panes.new`) in the first workspace, or a new one for the folder. So a client sends every home request, above all one with `cwd`, only where the hub lists the feature `pane_home_space` and the computer's listing says `home_space`.

### Permissions

A pane terminal is a full shell on that computer, stricter than an Agent-session terminal:

- Requires authenticated device token, no new unauthenticated path. Hub `allowed()` has no `GET/POST /machines/{mid}/panes` in `answer` (watch) allowlist or extension-token `extwire.RouteScopes` (`route_scopes.txt`: `-`, full credentials only).
- WebSocket `terminal_subscribe` with `pane:` **rejects every non-`full` role, even View Only** (Agent-session terminals remain viewable to `answer`, requiring `full` only for control); `panes.new` and the home space's `panes.home` also `full`-only.
- HTTP can't bypass it: `GET …/sessions/{mid}/{sid}/screen` (extensions with `agents.read` can read Agent screens) requires `full` for a `pane:` sid (`paneAddressFullOnly`).
- Control, `attach_busy`, `taken`, 75-second lease and restoration to computer size all unchanged from section 11.
- The assistant's `home_terminal_read` (#24424, `docs/assistant/assistant.md` "Reading the owner's terminal") reads a
  pane's screen through the node, not through these routes, so it holds itself to the same bar: it reads only the
  plain shells of the computer's home space (My terminals), and only for a turn every message of which the owner's own
  app sent from a `full` device, as the hub vouched. What it reads is cleaned, masked (`transcript.MaskSecrets`), cut
  to about 8 KB and becomes a tool result of that conversation, so it is as visible as the conversation's other items
  (like a `mail_read` result): a device with a weaker role that may read the conversation (the watch, an extension
  with `agents.read`) can see that text, though none of them can start the read. This is a decision, not an
  oversight: the owner asked for that output in that conversation.

### Web

- The terminal inventory (`/terminal?view=terminals`, **Tabs** beside the sidebar's History, only with hub `terminal_panes`); `/terminal/<machine>/<terminal id>` identifies the open terminal, colons encoded (`pane%3Aw1%3Ap2`). The sidebar's **Terminal** row is the Terminal page below.
- Wide: computer → space → tab → pane on left (Agent status dot from session, otherwise host `status`; shell terminal icon), terminal on right. Narrow: separate list/terminal pages, × in terminal header returns to list.
  Full page rather than side panel: a side panel sits beside a chat, with nothing to sit beside here; full page has a bookmarkable address and browser history.
- Input above list is Jump To: filters title, directory, branch, tab, machine name; ↑/↓ select, Enter opens, Esc clears.
- Last 2 terminals per machine stay mounted (hidden at original dimensions, streams live), instantly visible on return (`keepRecent`). They still **control panes** at web dimensions until evicted from those 2, × clicked,
  page exited (component unmount, `terminal_unsubscribe`) or browser tab backgrounded (keep only shown terminal, `keepOnlyShown`).
- Old hub without `terminal_panes`: no entry. Old node without `panes.list`: list error and Retry.
- **App shortcuts don't reach programs** (#2330, `lib/shortcuts.ts`, `key` in `feed.ts`): terminal focus plus registered ⌘ (Mac) / Ctrl (Windows/Linux) shortcuts (⌘K palette, ⌘J terminal ⇄ chat, ⌘B panel…)
  are checked by `passesToApp`; `attachCustomKeyEventHandler` returns `false`, xterm sends nothing, page keydown handles it. Ctrl+K opens the palette rather than sending `^K` (`\x0b`).
  Unregistered keys still reach programs: plain keys, Shift+Enter, Ctrl+C / R / Z / D, Alt+B… Mac's real ⌃ never counts as Mod, preserving readline ^K ^E ^J. Windows/Linux Ctrl shortcuts override same-name program keys; rebind in Settings › Shortcuts.

### Web: the Terminal page (#24421)

A shell on your computer without picking a workspace: `/shell` (`web/src/views/terminal/ShellPage.tsx`, rules in
`web/src/lib/home-terminal.ts`; `docs/web/web.md`, "Pages" › **Terminal**). Each computer keeps one **home space** for the
user's own shells, shown as **My terminals**: the node marks its workspace `role: "home"` in `GET /api/v1/machines/{mid}/panes`
and says on the host that keeps it `abilities.home_space`; `POST /api/v1/machines/{mid}/panes {home: true, reuse}` opens a
shell there (`reuse: true`: the highest-numbered plain shell tab, else a new one; `false`: always a new tab), the space made
on the first one, in the home folder. Only with the hub's `pane_home_space`.

- **What `/shell` opens**: the address's computer, else the one this browser used last, else the only online one that keeps
  a home space; an offline last computer is said, never swapped for another. On it the address's shell, else the one shown
  there last while the home space lists it, else the hub's pick (`reuse: true`); the address becomes
  `/shell/<machine>/<terminal id>` in place. **+** asks for `reuse: false`. Recency is per browser (`localStorage`), ids only.
- **Plain shells only**: the strip lists the home space's panes with no Agent, no session and no stopped Agent's
  (`agent`, `session_id`, `agent_session` all empty); an Agent started in one of its tabs stays an Agent elsewhere.
- **Single pane**: the full interface would show every herdr space and move the computer's focus; the page offers no switch.
  Same stream, control rules and keys as every pane terminal (`pane:` address, full devices only).
- **Its label**: the web says **My terminals** for the space, not the node's own name for it (`Persona ~/`), in the
  sidebar's shell listing (a group of its own at the top, or the Agents' group of the space once an Agent runs there, so
  it is never drawn twice), the Agents list and every place that names an Agent's space, ⌘K's trail and the node menu.
  Clients know the space only by `role: "home"` in the listing and `space_role: "home"` on its sessions
  (`web/src/lib/space-name.ts`), never by a label: a workspace herdr itself calls `~` is an ordinary Agent workspace.
  The hub's catalog (the paged list's By space) marks the space `role: "home"` when its rows say so, and the web names
  that group from it. A hub from before that role leaves it out; the web then names the group from the rows and
  listings it has read (`noteHomeRows`, `noteHomeListing`), so a group none of whose sessions nor its computer's listing
  has been read yet shows `Persona ~/` until one is. No web menu offers a rename there (the space menu, a chat's ⋯, the
  node menu, ⌘K).
- **A computer's page**: its Terminal button opens `/shell/<machine>` only once that computer's listing has a host with
  `abilities.home_space`; otherwise (and before it is read) it opens its shells as before.
- **Version pairs**: old hub (no `pane_home_space`): no entry, and `/shell` says to update the hub. New hub, old node (no
  role, no ability; a request answers 409 `node_outdated`): the computer is listed with "Needs a Persona update" and the
  page says to update Persona there, never asking it for a shell. That is said only where a classic herdr opens tabs (the
  only host a node keeps the home space on); a computer whose only hosts are others (Orca, herdr-core, tmux…): "can't
  keep your terminals"; one with no host that opens tabs: "can't open terminals".
- **Tabs: rename and close (#24422)**: each tab of the strip has a menu (right click or its ⋯ with a mouse, a long press
  with a finger, a tap on the tab already open; the open tab's also in the header's ⋯) with **Rename tab…** and
  **Close tab**, the node menu's `POST /api/v1/machines/{mid}/tabs/rename {tab_id, label, kind}` and
  `POST /api/v1/machines/{mid}/tabs/close {tab_id, kind}`, offered only where the host says `abilities.rename` /
  `abilities.close_tab` and the computer is online. A new name is made one line and kept to 80 characters as the node
  keeps it (`maxLabel`), shows at once and goes back, with the hub's words, if it is refused. A tab closes at once when
  every pane in it is a plain shell at its prompt (`foreground` zsh, bash, fish or sh); with anything else in front, an
  Agent, or a pane that does not say, the page asks first and names the program (an Agent by its product name). Closing
  the tab on screen shows the next one (to the right, else the last to the left) or **This terminal was closed**; the
  page never asks the hub for a new shell by itself. Rules: `web/src/lib/home-tabs.ts`; the strip:
  `web/src/views/terminal/ShellTabs.tsx`.
- **Saved commands (#24422)**: the web's browser-local list (`persona.terminal.shortcuts`); on this page a list nobody
  edited shows a shell's commands (`ls -la`, `cd ~`, `git status`, `git pull`, `df -h`), an edited one as it is. The key
  bar has it where the key bar shows, a header button where it does not; a pick types the command without Return, ↵ or
  the user's own Return runs it.
- **Mock and acceptance**: `MOCK_HOME_TERMINAL=1|seeded|old|node_old` (`scripts/mock/home_terminal_mock.py`, its tests in
  `scripts/mock/test_home_terminal_mock.py`): the home space labelled `Persona ~/`, an ordinary `~` workspace on the server
  holding an Agent, and (seeded, or `GET /mock/home_terminal?agent=<machine>`) an Agent in My terminals whose session says
  `space_role: "home"`; `node web/e2e/home-terminal.mjs <web URL> --hub <mock hub URL> --shots <dir>` (`--mode paged`
  with `MOCK_SESSIONS_LIST=1 MOCK_SESSIONS_CATALOG=1 MOCK_MANAGERS=1`: the paged list's By space). The mock renames and
  closes My terminals' tabs (`tabs/rename` refuses `offline`, `unsupported` and `closed` as the node would) and keeps what
  reached a terminal (`GET /mock/terminal_input`); `node web/e2e/shell-tabs.mjs <web URL> --hub <mock hub URL> --shots <dir>`
  renames, closes and picks a saved command (no Return reaches the terminal with the pick) at 1280 and 390 (touch), light
  and dark.

### Web: Put in terminal (#24423)

A shell command in a chat's reply goes into a terminal of My terminals and waits for Enter (`docs/web/web.md`, "Pages" ›
**Put in terminal**; the button's look in `docs/design/DESIGN_SYSTEM.md` §3.11). The web uses only what the Terminal page
uses: `pane_home_space`, `abilities.home_space`, `POST /api/v1/machines/{mid}/panes {home: true, reuse: false, cwd}` and the
pane terminal's control; the hub and the node have nothing of their own for it.

- **Who sees it**: a full device (`GET /api/v1/auth/tokens` answers it; the pane routes are full devices' only), a hub with
  `pane_home_space`, a computer online with `abilities.home_space` (in an Agent's chat, the Agent's own: its command goes
  nowhere else), and the browser's switch on (Settings › Agents › Agent preferences). Never while the reply is still
  being written; only on a shell's fences.
- **Where it goes**: an Agent's chat opens a new tab in the Agent's folder (`cwd`, which the node takes with `pane_cwd`; a
  node that became older since the listing was read answers 409 `node_outdated`, said as "update Persona on <computer>"); Persona's chat uses the shell this
  browser used last (`persona.terminal.home`) while a shell is in front of it, else a new tab there, else the only
  computer that can; with several and none used it says to open Terminal once.
- **Never runs**: what is typed has no control characters but tab and new line, no new line at its end, and never a CR after
  it; several lines go as one bracketed paste (`ESC[200~ … ESC[201~`, `pasteBytes`) and only into zsh or fish, whose line
  editors take it as one edit; one line is typed as keys, with its tabs as spaces (a tab there is completion). A console
  block keeps only its prompted commands (output and comments go). The Terminal page types it only once it controls the
  shell and the listing's `foreground` is a shell (not an Agent, not another program), or, for one line in a tab this
  press just opened, when the host cannot say what is in front; otherwise it copies it and says why, at once when the
  page will not show that shell (closed meanwhile, its computer offline or out of reach), and 15 s after the press
  wherever the user is by then.
- **Mock and acceptance**: `MOCK_PUT_IN_TERMINAL=1` beside `MOCK_HOME_TERMINAL=1` (`scripts/mock/put_in_terminal_mock.py`;
  the home shells there take `cwd`, draw their folder in the prompt, take a bracketed paste as one edit and list under `ran`
  in `GET /mock/home_terminal` each line a CR outside one ran); `node web/e2e/put-in-terminal.mjs <web URL> --hub <mock hub
  URL> --shots <dir> [--mode old]`.

### Not implemented

- iOS, Android and HarmonyOS have no Terminal page or My terminals yet (#24425, `spec/cross-client-tracking.yaml`).
- Saved commands kept on the hub for every device: the web's list stays in the browser for now; syncing it needs a
  decision on secrets typed into a command, consent and edits made on two devices (a follow-up to #24422).
- iOS, Android and HarmonyOS have no Put in terminal: their Terminal pages come first (#24425).
- iOS: **Agents › ⋯ (list menu) › Terminals**, and **Terminals** on a computer's page (#4754, `apple/Persona/Views/Chats/TerminalsView.swift`): every pane of each computer, the Agents' under their titles, plain ones labelled Terminal with their `foreground` program and folder, a stopped Agent's left behind as "Finished: <title>". A plain pane opens in the existing terminal cover by its `pane:` address (watch and type); an Agent's, and a stopped Agent's, by its session, whose terminal page offers Resume (#4328). Each computer's header menu has New Terminal per workspace and Close Finished Terminals (preview, then confirm); a plain pane closes by swipe or long press, after a confirmation. A plain pane on herdr or Tern renames its tab from its long press and its terminal page's ⋯ (#6996, `tabs/rename`, as the web's node menu; `docs/apple/ios.md`, "Information architecture"), and the page reads the panes again every 8 seconds while it is in front. Android has it too (#2972): Terminal in Agents List Settings, see `docs/android/android.md` ("App shell and direct page entry").
- Close tabs and split on iOS: outside this version, do it on the computer when needed (iOS closes a pane and renames a plain pane's tab, above).
- Hosts without sessions or herdr (Paseo, botmux): no panes, empty list.
- ⌘K palette now searches panes too (#2330, `docs/web/web.md`, "Pages"): reads each online computer's `panes.list` once on opening, lists ordinary shells and sessionless panes (Agent panes with sessions already appear as session results); terminal page Jump To unchanged.

### Tests

`TestPanesListHasShellsAndAgents`, `TestPanesListRefreshesAStaleLayout`, `TestPaneAddressReachesOnlyTheTerminal`, `TestTerminalWatchStreamsAShellByPaneAddress`,
`TestNewShellOpensATabInTheWorkspace`, the home space's `TestHomeShell*`, `TestHomeSpaceIsTheOwnServersPersonaWorkspace`, `TestHerdrsOwnTildeWorkspaceStaysOrdinary`, `TestAutomaticPlacementLeavesTheHomeSpaceOut`, `TestRenamingNeverMakesOrUnmakesTheHomeSpace` and `TestFolderSpacesLeaveTheHomeSpaceOut` (node, `panes_home_test.go`); `TestPaneTerminalNeedsAFullDevice`, `TestPaneScreenReadsNeedAFullDevice`, `TestNewShellIsAFullDevicesAndNamesNoDirectory`,
`TestPaneRoutesAreNotForAnswerOnlyDevices`, `TestNewShellHomeIsGatedAndPassesOnlyReuseAndCwd`, `TestNewShellHomeThroughTheMiddleware` (hub, the last through the real middleware with real credentials); `web/src/lib/terminals.test.ts`. Screenshots use fake hub `MOCK_TERMINAL_STREAM=1 MOCK_TERMINAL_CONTROL=1 MOCK_TERMINAL_PANES=1` (fabricated pane tree; `pane:` address is a fabricated zsh).
Real herdr: `PERSONA_LIVE_PANES=1 go test -tags herdrlive -run TestLivePanes ./internal/node/` (`panes_live_test.go`): list spaces/tabs/panes (snapshot includes sessionless panes, herdr 0.9.5),
create a temporary tab with `tab create --no-focus`, receive frames via addressed `terminal.watch`, then close it; no existing panes touched or typing injected.

## 20. Web terminal details: URLs, context menu, search, cursor options, focus (#2331)

Interactions added after comparison with Moshi web. All web-side: `web/src/lib/terminal-details.ts`, `web/src/lib/terminal-search.ts` (tested pure logic), `web/src/views/session/terminal/` (`feed.ts`, `FindBar.tsx`, `focus.ts`, `TerminalOptions.tsx`), `TerminalPanel.tsx`. No protocol/hub/node changes.

### What search covers

Web xterm uses `scrollback: 0` (herdr redraws in place, nothing enters xterm history), so search has two sources:

| State | Searchable | Method |
| --- | --- | --- |
| Control | Current screen (panel columns × rows) | `@xterm/addon-search`, outlined matches, current match selected |
| View Only (no wrap) | Loaded herdr history + current screen | Page-rendered history via `findInLines`, whole-row color; screen via addon |
| View Only (wrapped, page-rendered screen) | Loaded history + screen, all page-rendered rows | All `findInLines`, whole-row color (xterm hidden) |
| Polling (hub/node can't stream) | Same as View Only | Same |

- Reuses history loader (`loadOlder`), but search doesn't load pages for you: only already loaded content. Scrolling to top loads the next page as usual; new matches join the total without jumping the current match.
- Program-owned history under control (herdr `terminal.scroll`, Claude/Codex fullscreen history) isn't searchable: not in the web client, which only sees the current screen. For earlier output, switch to View Only and load history (herdr retains about 1000 lines).
- Order: history then screen; Enter next, Shift+Enter previous, wraps end-to-start. New query starts at the bottom-most match (latest output).
- History matches color whole rows, not individual characters (`DrawnRows` draws rows, without split runs).
- Shortcut: ⌘F (Mac); Ctrl+Shift+F elsewhere, Ctrl+F also when not controlling (under control ^F is readline forward-char / vim next-page, don't steal it). Only with focus inside the terminal panel (`tabIndex=-1` on root, clicking focuses), handled in `onKeyDownCapture` in `TerminalPanel`, not a global shortcut, and not xterm custom key handling (only one line for Mac editing keys there).
- Measured pitfall: `@xterm/addon-search` 0.16 `findNext / findPrevious` with decorations requires `allowProposedApi: true`, otherwise throws and breaks the entire find bar.
  Changing only case sensitivity without changing the query doesn't recompute highlights (addon writes new options before comparing), so `clearDecorations()` before every new search.

### Back to latest under control: not implemented

View Only already has Back to latest (screen pauses while reading history). Under control, wheel events go to herdr (`terminal_scroll`), which chooses whether to scroll its own shell history or let mouse-reporting programs (Claude fullscreen, Codex) redraw theirs.
The page cannot know whether the program's viewport has scrolled upward:

- Frames only carry `cols / rows / data`, no scroll position (`TerminalFrame`). herdr `pane.scroll_changed` carries `max_offset_from_bottom`, but node doesn't forward it and hub `terminal` pushes lack it.
- Estimating from sent wheel counts is unreliable: programs stop at the top, scroll variable rows per event (Claude accelerates), and typing/new output can return to the bottom.
- Guessing from screen text (Codex Back to bottom) only works for specific programs/versions.

Correct implementation needs node to include herdr scroll offset in frames or a separate event, hub forwarding, and web Back to latest based on offset, sending End / scroll-to-bottom. Server work, outside this batch.

### Other details

- Output URLs: `@xterm/addon-web-links`, http(s) only, click through `openLink`; no simultaneous `terminal_click` (`linkHit`).
- Context menu: Copy / Paste / Select All / Find… / Clear Selection, existing `Menu` in `ui/atoms.tsx` unchanged. Since `Menu` anchors only to elements, a zero-size fixed element is placed at the mouse position. Blur xterm while menu is open (focused xterm swallows keys; Esc goes to program instead of closing menu).
- Mac line-editing keys: ⌘⌫ → `\x15`, ⌘← → `\x01`, ⌘→ → `\x05`, only while controlling and with ⌘ alone (`lineEditBytes`).
- Options include cursor shape, cursor blink, renderer and appearance. Cursor defaults leave their storage keys unset
  (`persona.terminal.cursorStyle` and `persona.terminal.cursorBlink`). Both terminal modes show the current renderer under
  Terminal settings and can open Labs without leaving the page. See section 27 for renderer and width behavior, and
  section 29 for appearance.
- Focus: under control, clicking panel or refocusing window returns keyboard to terminal unless text is selected, a dialog/menu/popover is open, focus is in another input (including Find) or outside-panel control, or terminal is hidden beneath another retained terminal (`inert`).

### Verification

`web/src/lib/terminal-details.test.ts` (Mac keys, link filtering, context menu, focus decisions, options), `web/src/lib/terminal-search.test.ts` (line matches, ordering two result sources, find-bar state, shortcuts).
Screenshots/interactions use fake hub `MOCK_TERMINAL_STREAM=1 MOCK_TERMINAL_CONTROL=1 MOCK_TERMINAL_PANES=1` (controlled shell echoes typed text, used to insert URLs; View Only has 430 fabricated history lines).
Not tested on real herdr: these changes don't touch protocol.

### Faster local output for Single pane (Phase 2A, Step 3)

**Settings → Labs → Faster local terminal output** is off by default and applies to Single pane in Persona Desktop.
The Hub paints the first screen and continues delivering output. When the Hub advertises `terminal_local_output`,
the visible pane can use the Desktop bridge's `prepare`, `confirm`, `read` and `close` operations to receive output
directly from the Node on this computer. Desktop checks machine identity before opening a local output stream. After
Desktop identifies a remote computer, every pane on it uses only the Hub until the Hub reconnects or the Lab is
re-enabled. Panes on the same computer share the identity check while it is in progress.
The Hub authorizes the current subscription through `terminal_output_auth`, and Desktop checks the Hub's commitment
against the Node's proof. Keyboard, paste, wheel, mouse, resize, takeover, fit and keepalive still use the Hub.

One serial xterm queue merges both sources in the Hub-confirmed epoch. A frame already retained, including a full
frame, is skipped. Reconnect uses the last contiguous retained sequence, including bytes still waiting to be parsed.
A local attempt has one second to finish authorization and retries availability failures after 1, 2, 4 seconds and
up to 30 seconds while visible. EOF, invalid output, a gap, a full queue or switching the Lab off closes only the
local path. A Hub disconnect or Node replacement invalidates its generation.

For a same-epoch hole, `terminal_replay` asks the current Hub watch for the missing suffix (`caught_up`) or a
reconstructible snapshot (`full_rebuild`). An older response cannot replace newer retained output. `watch_gone`
uses ordinary subscription recovery. The current screen stays visible while recovery runs.

[Core transport and replay](#33-same-machine-terminal-output-phase-2a-step-1) describe Hub and Node setup.

## 21. Node menus: close, split, rename, start an Agent in a shell, Git (2026-11-05, web, #2329)

Computer-changing actions in terminal/sidebar-tree node menus (`docs/web/web.md`, "Node menu"). Hub routes are **`full`-device-only** (`nodeAction` in `hub/panes.go`: `answer` devices and extension tokens 403, `route_scopes.txt` `-`),
with node methods `panes.close` / `panes.split` / `panes.agent` / `panes.git` / `tabs.close` / `tabs.rename` (`node/panes_actions.go`). Common rules: only host-listed panes/tabs/workspaces (refresh snapshot once if missing), directory comes from the pane, no request field for arbitrary directory or command.

- **Host capability**: `host.Organizer` (rename a workspace or tab, close a pane), `host.SlotCloser` (whole tab), `host.Splitter` (split); herdr, Rex and Orca (#17043) split and close tabs. A host without one returns `unsupported`.
  `panes.list` reports what each host does as `abilities` (#17053, `paneAbilities` in `node/panes.go`): `rename` and `close_pane` from `host.Organizer`, `split` and `close_tab` from the other two (an Orca that lacks the call reports false: `canSplit` / `canCloseTab`),
  `git` for every host whose terminals the node drives (not botmux), and `run_here` for the default engine's host when it can name a pane's foreground programs.
  The web's menus follow it (`web/src/lib/host-abilities.ts`), so a host that gains an interface gets its items with no client change; for an older node
  that sends none they keep a table of what it did: herdr everything, Orca rename, close pane and Git, Tern and Rex rename. herdr uses `tab close` / `pane split` / `tab rename` / `pane close` (socket `pane.split` etc., CLI fallback `herdr pane split <pane> --direction right --no-focus --cwd …`).
- **On Orca** (`agentexec/termhost/orcahost/panes.go`, checked on an isolated Orca 1.4.277): a split is `terminal.split` on the pane's terminal, `right` as Orca's `vertical` and `down` as its `horizontal`. The local socket's split takes no folder, so the new shell starts in the worktree and a pane working elsewhere gets `cd <folder>` as the new shell's first command. Close tab is `terminal.closeTab` on one of the tab's terminals. Orca 1.4.277 does not hold `expectedIncarnationId` on either call (it is sent all the same), so the node looks the terminal up afresh just before. An Orca that answers `method_not_found` is refused as `unsupported` with nothing done, and its `abilities` stop offering that action until Orca starts again. Renaming a tab is `terminal.rename`. On a runtime with no window the layouts keep the tab's first title, so the node takes a tab's name from Orca's phone tab model (`session.tabs.list`, its custom name) whenever it reads the layouts (after a rename of its own at once), and the assistant's guarded rename (#15674) checks the name there before renaming; an Orca without that model keeps the layouts' titles.
- **Close pane**: Agent pane through `session.close` (^C twice to request exit, then close); shell via host `Close`—close tab if last pane, otherwise only pane. **Close tab** directly closes entire tab.
- **New pane**: `pane split <pane> --direction right|down`, no computer focus stealing, in source pane's directory; returns `pane:<id>`.
- **Rename tab**: 1–80 characters, whitespace collapsed to single spaces. Agent tabs use existing `session.rename`; others `tabs.rename`.
- **Run Agent Here…**: only panes at shell prompts (no Agent, no bound session, all foreground programs shells; unreadable foreground also rejected). herdr on Windows names only a pane's own shell, so there the node reads what runs inside it from the computer's process table (`node/panefront.go`, [windows.md](../operations/windows.md) "herdr"). On Orca the start's one command goes in through a single-use grant that Orca's `Run` checks again right before typing: the same terminal process, only its shell in front (`terminal.inspectProcess`; an Orca without it refuses, #17039). `panes.agent {pane, launcher}` reuses the full `start` pipeline—
  same launcher command, trust-dialog handling, readiness wait, pane binding, continuation command—without creating a tab, replacing `newTab` with selected pane in `context` (`withAdoptedPane`). Failure **doesn't** close this pane (new-tab failures do close the new tab).
  It answers `{session_id}`, and the clients open that agent's chat as New Agent opens the one it starts (#3287).
  Web and iOS list Claude Code launchers, and Codex or Antigravity CLI (`agy`) launchers that carry `run_here: true` (#5504, #37993; web `launchableHere` in `web/src/lib/node-actions.ts`, iOS `NodeMenu.launchableHere`).
  The node starts such a Codex in the pane with no first message and answers its waiting row (`docs/integrations/codex.md`, "Starting without a first message"), which the clients open. A start that fails never closes the pane or queues it for cleanup (`startCodex`, `node/codex_start.go`); a Codex whose box never comes is `codex_no_box_here`.
  Shell-runnable Antigravity CLI launchers (`agy`, `agy-remote-cli`, `agy` shell aliases, PATH wrappers, and Persona-managed `agy` launchers when the node advertises `agy` `run_here`) also carry `run_here: true`—preserved when the connected companion replaces the discovered CLI fallback or matching PATH wrapper (`runtimereg.MergeShellLaunchers`)—while runtime-only launchers with no local CLI and managed isolated `agy@<id>` profiles stay excluded (`runAgentInPane` also refuses `agy@<id>`). Failed `agy` starts in an adopted pane leave the pane open (`startTabFailed`, `abandonStart`).
  An older node's Codex launchers lack `run_here`: there a failed start would close its pane, here the user's own shell, so they stay out and Codex starts from New Agent in a tab of its own (#5275). iOS's footer says so only on a computer with such a launcher (`NodeMenu.runHereFooter`).
  Tests: `node/run_here_codex_test.go` (the start in a shell pane with history above Codex, its waiting row and first message; a failed start leaving the pane), `node/agytranscripttest/run_here_agy_test.go` (starting `agy` in a shell pane, keeping the pane on failed start, and refusing `agy@<id>`), `agentexec/runtimereg/shell_pathwrapper_rules_whitebox_test.go` (exact-agent `run_here` merge rules), `assistant/models/models_launchers_runhere_test.go`, the clients' unit tests. Checked live on a Mac (Codex 0.153.4, herdr 0.9.3, 2026-11-12): Codex came up in a scratch shell pane under its history, the pane listed as its waiting row, and `/quit` left the shell.
- **Git**: run in pane directory (workspace uses its own), reject non-repositories (`not_a_repository`).
  Results and refusals are codes (#1888): success carries an `outcome` (`fetched`, `up_to_date`, `pulled`, `nothing_to_push`, `pushed`) that web and iOS say in their own strings, with an English `message` for older clients; each refusal is a coded 409 the hub words in the client's language (`rpc-errors`: `no_directory`, `detached_head`, `no_upstream`, `uncommitted_changes`, `not_fast_forward`, `push_rejected`; `pull_failed` / `push_failed` / `fetch_failed` carry git's words), the node's words as `detail`. **Pull** uses existing `gitPull`: fast-forward only, reject uncommitted changes; **Fetch** `git fetch --no-recurse-submodules`.
  **Push** asks first in every client (#1883, like the Git panel's Push; Pull and Fetch don't change the remote and run at once). It requires branch/upstream and pending commits (otherwise the `nothing_to_push` outcome), explicit `refs/heads/<branch>:<upstream branch>` without `+`, preventing force push even if `remote.<name>.push = +…` is configured. A remote that rejects a branch behind it is `push_rejected` (pull first; git's words in `detail`).
  All timeout after 60 seconds, don't prompt for passwords (`GIT_TERMINAL_PROMPT=0`, askpass `false`), retain only last 2 KB output.
- **iOS / Mac** (#3098): Agent-row long-press menus add Split, Git, Close Tab; space ⋯ adds Run Agent Here…, Git, same routes, each where the host's `abilities` say it works, with the web's table for an older node (#17056; `docs/apple/ios.md`, "Information architecture"). No standalone terminal; shell pane chosen in Run Agent Here… sheet, which lists the free shells of the space's own host (herdr or Orca) and opens its new tab there.
- **Apple errors** (#3586): an uncoded node refusal reaches the hub as 502 `internal`. `APIClient.nodeAction` marks that call so the existing sheet / toast keeps the node's actionable reason; other `internal` 5xx responses stay generic instead of exposing private exceptions.
- **Coded since #17057**: the node's refusals and failures here are coded (`tab_gone`, `pane_gone`, `tab_close_failed`, `pane_close_failed`, `pane_split_failed`, `tab_name_invalid`, Run Agent Here's `pane_has_agent`, `pane_not_at_prompt`, `pane_foreground_unknown`, `pane_directory_unknown`, a host's `unsupported`), so the hub answers a 409 worded in the client's language with the engine's own words as `detail` (`docs/integrations/engines.md`, "Refusals in the reader's language"); an older node's still reach it as 502 `internal`.
- **Measured** (herdr 0.9.5, local temporary tab): `go test -tags herdrlive -run TestLiveMenuActions ./internal/herdr/` (`HERDR_LIVE_WORKSPACE=<workspace id>`) creates/renames tab, splits twice, closes pane/tab, matching fake herdr node tests.
  On Orca, the `orcaiso` tests split a pane and close it, rename a tab and close one whole against an isolated Orca server (`node/hostorca_iso_test.go`, `docs/operations/testing.md`, "Isolated Orca runtime (#17058)").
- **Tests**: `node/panes_actions_test.go` (fake herdr close/rename/split calls, rejection doesn't touch herdr, run in shell pane, rejection/failure preserves pane; real Git fetch/pull/push, force-push config ineffective, reject nonrepo/dirty/detached HEAD),
  `hub/panes_test.go` (every route denies `answer`/extension tokens before node receives it, forwards only named fields, absent from `answer` allowlist, route scopes `-`).

## 22. Web: switch terminal and chat in place on the session page (2026-11-05, #2419)

User feedback: terminal/chat switching still felt odd; Moshi's interaction was better. Previously terminal lived in the chat page's right side panel (`togglePanel({kind:"terminal"})`) or standalone `/terminal`, and ⌘J opened/closed panels or changed pages.
Moshi switches Term/Chat in the same session page's center (top segmented control and shortcut, `?view=chat|term`, last view remembered per node; Agent panes opened from sidebar land here). Web follows this (details, addresses, memory, keepalive: `docs/web/web.md`, "Terminal ⇄ Chat"):

- Same `TerminalPanel`, unchanged props `mid`, `sid`, `onClose`, `label`, `cwd`, `onFiles`, not another terminal; mounted on first switch to terminal.
- Switching to chat **doesn't unmount** terminal: box size unchanged, only invisible (`invisible` + `inert`, not `display:none`), so pane isn't resized to a 100px box, stream stays live and switching back doesn't resubscribe (`terminal_subscribe` only first time). Only leaving the session page or backgrounding the tab while viewing chat calls `dispose` and releases the pane.
- Controlled size is the session-page center; a right Files/Git panel narrows it, with debounced resize sent (same as dragging the old side panel narrower).
- Verification: count outgoing WebSocket `terminal_subscribe` / `terminal_unsubscribe` on fake hub (`MOCK_TERMINAL_STREAM=1 MOCK_TERMINAL_CONTROL=1 MOCK_TERMINAL_PANES=1`): page open 0, terminal switch 1, repeated ⌘J/segmented switches still 1 and no unsubscribe, changing page unsubscribes.

## 23. New worktree…: create a Git worktree from a workspace repository (web, #2431)

Workspace context/⋯ menu New Worktree… (W), same command in palette. Dialog has **Branch** and **Checkout Path**; Create and Open adds a worktree on the computer, opens it as a herdr workspace grouped under the original, and navigates web to its first terminal.
Same shape as Moshi `worktree/prepare` + `worktree/create`.

The Agents space menu also offers **New child worktree…**. A native space uses its catalog identity. A runtime-only
space can suggest supported native workspaces at its verified Git worktree directory, with the source shown in the
creation dialog. Several matches open a source submenu. An unavailable source leaves the entry disabled with guidance.
These suggestions apply only to creation and do not establish ownership for closing or deleting runtime spaces.

- **Routes** (`nodeActions` in `hub/panes.go`, **`full` devices only** like other menu actions, `answer`/extension tokens 403, `route_scopes.txt` `-`):
  - `POST /machines/{mid}/worktree/prepare {workspace_id, kind?}` → `{root, repoName, branch, path}`: `root` Git top-level, `repoName` repo name (main repo name even from linked worktree), `branch` workspace branch (empty for detached HEAD), `path` herdr checkout directory `<worktrees directory>/<repo name>`.
  - `POST /machines/{mid}/worktree/create {workspace_id, branch, path, kind?}` → `{workspace_id, tab_id?, pane?, terminal?, path, branch}`.
  - Only these fields accepted; no base commit, `--force` or command. Node `worktree.prepare` / `worktree.create` (`taskworkspace/local/worktree.go`).
- **Task branch inspection** (#8357): the node-only `worktree.prepare` request may additionally name a `branch`.
  If already checked out in this repository, `existing: {path, branch}` is returned only after status and complete
  live-Agent checks. Explicit branches require a clean tree. For its own generated branch the task manager sends
  `allow_untracked: true`. The node honors this only for `task/` branches inside the checkouts folder and still refuses
  tracked or staged changes. An older node ignores the flag and requires a clean tree. The task manager separately
  checks unfinished-task ownership before reuse. Older nodes omit `existing`; ordinary creation still refuses duplicate checkouts.
  Since #10365 `existing.path` is the checkouts folder's own spelling (`<path>/<dir name of the branch>`) when it is that
  checkout, else the home's spelling of git's resolved path (`node/selfprogram.go` `visiblePath`), `in_checkouts` says whether it lies in
  the checkouts folder (not the main checkout or a folder of the user's own), and once it is known to be the branch's
  checkout of this repository its git links are made portable (`taskworkspace/local/worktree_links.go`), whether it is then handed back or
  refused (a refusal names it for a workspace `{existing}`). Not on Windows, where Git for Windows misreads a link written
  with backslashes and no terminal sees only one spelling of the home. The refusals carry codes, `checkout_dirty`, `checkout_in_use`,
  `checkout_changed`, `checkout_unverified`, with `branch`, `path` and `owner` as data where applicable. A `checkout_dirty`
  refusal includes up to three changed paths in `files`. A create whose checkout path holds
  something is refused with code `worktree_path_taken` (data `path`), worded in the request's `locale`; nothing there is adopted.
- **Unnamed worktrees** (#1399): prepare advertises `automatic_name: true`. A full device may send `{workspace_id, kind: "orca", parent_workspace_id?, auto_name: true}` without a branch or path. Only a boolean `true` enables this alternative; strings and missing fields remain invalid. The node verifies the source repository and parent, then sends Orca a random creature-name seed with `nameWasGenerated: true`, the source HEAD and the chosen parent, omitting `branchNameOverride`. Orca owns branch prefixes, retired names, collision retries and subsequent first-work branch naming. The result returns the actual branch and directory. Explicit branch/path creates keep the existing checks; combining overrides with automatic naming is refused. For other hosts that support worktree creation, the node chooses a unique `persona/worktree-<random>` branch and checkout path, then uses the same checked creation route. Content-based renaming is host-specific. Older nodes keep the manual form; an older hub refuses the new boolean mode safely, so update both before using it.
- **Creation retries** use the existing operation receipt header on `worktree/create`. Apple keeps one operation ID for unchanged source, parent and naming parameters, so a lost success response can be replayed without creating another randomly named checkout. Changing the target or parameters starts a new operation. A timeout with an unknown outcome keeps its receipt and never dispatches the same operation again; clients must not treat a pending or unknown receipt as a created worktree. This protection requires a hub with the worktree receipt route; older clients without the header retain the original behavior.
- **Delegate to herdr**: herdr 0.9 has `worktree create` (socket `worktree.create {workspace_id, branch, path, focus}`, CLI fallback `herdr worktree create --workspace … --branch … --path … --no-focus`):
  check out existing branch, otherwise create from workspace HEAD. New workspace carries worktree provenance, grouped under original, recognized by herdr sidebar grouping too. No computer focus stealing (like other menu actions); web navigates itself.
  herdr and Orca implement `host.Worktreer` (`CanWorktree` checks `herdr worktree --help`, `WorktreesDir`, `CreateWorktree`).
  When no herdr workspace holds the repository (none is open there, or the one there has tabs in different folders, so it is no
  reliable source), the node calls `herdr worktree create --cwd <repository root>` instead of opening a plain workspace: herdr
  makes it from that repository, and the workspace still carries its `worktree.repo_key`, so the sidebar files it under the repository.
  When an Agent's tab opens in a worktree the assistant made for it, the worktree's first shell (marked, below and
  `docs/integrations/engines.md`) closes at once if nothing is in it, so the workspace holds the Agent's tab, named for its task, not an empty `1` beside it.
- **Delegate to Orca** (#5325, `agentexec/termhost/orcahost/worktree.go`): Orca runtime's `worktree.create {repo: "id:<project id>", name, branchNameOverride, baseBranch?, parentWorktree, activate: false}` (the one call `orca worktree create` makes).
  The new worktree is Orca's own: listed under the source workspace in Orca's sidebar (`parentWorktree`) and in Persona's workspaces; not activated, no setup hooks, no focus stealing. Orca opens a terminal in it itself; the node waits up to 5 seconds for it and points the web client at it.
  - Branch: an existing local branch is checked out as is (no `baseBranch`), otherwise created from the source workspace's HEAD like herdr (`baseBranch` is the current branch as git reads it now, the commit on a detached HEAD; Orca uses the local branch, unpushed commits included, measured 2026-11-05).
  - **The folder is Orca's**: Orca puts worktrees under its own workspace directory setting (`<dir>/<repo name>/<name>`, default `~/orca/workspaces`). The runtime does not report that setting, so the dialog's default is the default directory and `name` is the checkout path's last element; when Orca puts it elsewhere the answer's `path` is where it is.
  - **Conflicts Orca does not fail on are stopped by the node**: for a branch checked out in another worktree, or a folder that exists (an empty one too), Orca 1.4 does not fail but quietly makes `<branch>-2` in `<name>-2` (measured on Orca 1.4.250 on 2026-11-05; `branchIntent` does not prevent it).
    So the node reads `git worktree list --porcelain` first (and creates nothing when it cannot), answers "branch … is already checked out at …" for a branch in use, and refuses an existing checkout path (an empty directory git could use, Orca cannot); Orca is not called in either case.
    An answer on another branch all the same (checked out elsewhere meanwhile, or Orca's own folder setting taken) is an error naming what Orca made and where (nothing is deleted), not a success.
  - **A folder project's worktree is made with Git** (#13363): Orca holds each repository as a Git project or as a *folder* project (`repo.show`'s `kind`), and keeps that kind: a later `repo.add` of the same folder as Git answers with the folder project. For a folder project, even one whose folder is a Git checkout, `worktree.create` answers ok without running `git worktree add` or making a branch, whatever the selector (`id:`, `path:`) or `branchIntent`: a directory-level workspace in the existing checkout (id `<repo id>::<path>::workspace:<uuid>`, `path` the checkout's, `branch` and `head` empty), with a terminal open in it (measured on Orca 1.4.277 and 1.4.284 on 2026-11-30, isolated runtimes).
    So the node asks `repo.show` first and does not ask a folder project for a worktree. It makes the worktree as herdr's Git fallback does, after the checks above (`git worktree add` on the asked branch: an existing one as it is, else a new one from the source workspace's HEAD), then has Orca take the checkout in: `repo.add` makes it a Git project of its own, rooted at the checkout, and `worktree.set` lists it under the source workspace (`parentWorktree`) with a comment saying why (`worktree-composer.orca_folder_project_note`, in the request's language). The answer is that project's worktree, on the asked branch, and the Agent starts there, never in the source checkout. A checkout Orca does not take in is kept, and the error says where (`orca_folder_project_unlisted`).
    An Orca whose `repo.show` does not tell the kind is asked as before; a directory-level workspace in its answer (told by the id, or by the source workspace's own checkout coming back as `path`, compared with links resolved) gets the same Git worktree for a named branch. For an automatic name, whose branch prefix and generated name are Orca's, it is the error `worktree-composer.orca_directory_workspace` instead. The directory-level workspace such an Orca made stays (nothing in the user's checkout is deleted). Orca can turn a folder project into a Git one (`repo.update {kind: "git"}`, refused while the project has other directory-level workspaces), but that changes the user's project and is the user's call, so the node never does it. Orca's refusal of a repository selector through a linked path is left to Orca (the node selects by `id:`).
- **Delegate to Paseo** (#6295, `node/runtimeworkspaces.go`): on a Paseo Git workspace (web only), the bridge has Paseo make the worktree as a workspace of
  its own (runtime `workspace.create`, Paseo's `workspace.create.request`), after the node's guards below. The folder is Paseo's: prepare's `path` is
  Paseo's worktrees folder for the repository and the checkout path must be in it (only its last element can be chosen, taken as Paseo names a folder:
  `[a-z0-9]` runs joined by single hyphens, at most 50 characters; one whose folder exists at all, an empty one too, is refused, since Paseo would make
  `<name>-1` instead). No terminal opens; the dialog's next step is Start Agent in the new workspace. Details in `docs/integrations/paseo.md` ("Spaces and workspaces").
- **Old herdr without `worktree`, and Herdr App**: node falls back to `git worktree add` (existing local branch unchanged, otherwise `-b` from repository HEAD, no `--force`), then the host opens an ordinary workspace in the checkout (no native worktree grouping).
  If checkout succeeds but workspace creation fails, keep checkout and explain in error. Other hosts (Tern, botmux) don't support it; menu hidden.
- **Local files**: whichever way it is made, the new checkout gets the ignored files the repository's `.worktreeinclude` names, such as `.env` ("Local files in a new worktree" below, #20492).
- **Capability**: each host in `GET /machines/{mid}/panes` adds boolean `worktree` alongside `new_tab`; older nodes without it hide menu.
- **Default path**: herdr convention `<worktrees.directory>/<repo name>/<branch slug>`, reading `[worktrees] directory` from the config file herdr reads (`$HERDR_CONFIG_PATH`, else `$XDG_CONFIG_HOME/herdr/config.toml`, else `~/.config/herdr/config.toml`, `%APPDATA%\herdr\config.toml` on Windows), default `~/.herdr/worktrees`; `~`/relative paths resolved against user home.
  Slug matches herdr: lowercase, consecutive non-ASCII-alphanumeric characters become one `-`, stripped from ends (`Feat/A_b.c` → `feat-a-b-c`, `fix/中文` → `fix`, demonstrating CJK stripping). Measured on herdr 0.9.5 on 2026-11-05; `herdr.WorktreeSlug` and web `branchSlug` both tested.
- **Node guards** (`worktreeCreate`, before herdr/git): workspace must be host-listed and in Git repo; branch passes `git check-ref-format --branch`, can't start `-` or be a revision expression such as `@{-1}`.
  Checkout path absolute (`~/` expanded), not an existing file, existing directory must be empty (Git can reuse it), never inside repo `.git`. Git rejection (branch checked out elsewhere, bad path…) returns original `fatal:` line, after an earlier line that names the cause when there is one (a program the shell could not find, else the last `error:` line): an LFS filter whose `git-lfs` is not on PATH says `git-lfs filter-process: git-lfs: command not found; the remote end hung up unexpectedly`, not only the second half (#10127). No forcing, deleting or partial artifacts on failure.
- **Dialog** (`views/NewWorktree.tsx`, logic `lib/worktree.ts`): reads repo on open ("Reading repository…"); path follows branch until manually changed, clears to restore auto-follow; immediate branch validation (empty: "Enter a branch name").
  Creation shows spinner and disables dismissal; failure inside dialog ("Couldn't create worktree: …"), missing old-hub/node API says "Persona on this computer is too old; update to create worktrees". Success: toast, reload tree, open new workspace terminal.
- **iOS / Mac** (#3099): space ⋯ in Agents list has New Worktree…, same two routes/form rules (`WorktreeForm`); success opens New Chat prefilled with new workspace instead of terminal (`docs/apple/ios.md`, "Information architecture").
- **Tests**: `node/worktree_test.go` (real Git + fake herdr: prepare repo name/branch/config directory/linked worktree/detached HEAD/nonrepo; herdr creation with new/existing branches; rejected paths/branches never touch herdr; Git errors; Git fallback/repeated checkout; `panes.list` includes `worktree`),
  `node/hostorca_worktree_test.go` (real Git + a fake Orca whose `worktree.create` behaves like Orca 1.4: Orca's default folder; a new branch from the source workspace's branch, under it, not activated, to the terminal Orca opened; an existing branch without a base; a detached HEAD's commit; a branch in use and an existing empty folder refused without asking Orca; Orca's own folder taken as it is; a renamed branch is an error; a folder project's worktree made with Git and taken in by Orca under the source workspace, Orca not asked, or after its directory-level workspace told by the id, and kept with an error naming it when Orca does not take it in; an automatic create's directory-level workspace, by its id or by the source's own path through a link, an error saying so; a workspace Orca does not list),
  `herdr/worktrees_test.go` (config parsing, slug, folder name, socket args, CLI fallback), `hub/panes_test.go` (permissions, named fields only), `web/src/lib/worktree.test.ts`, `node-actions.test.ts`, `node-palette.test.ts`, `views/NewWorktree.test.tsx`.

### Advanced Orca worktree actions

The local Orca adapter also provides a capability-gated composer, GitHub issue/PR source lookup, sparse presets and preview-confirmed workspace removal. The exact HTTP fields, adapter/runtime capability distinction, receipt handling and deletion reconciliation are specified in [the protocol](../protocol/protocol.md#orca-worktree-composer-and-removal). Legacy branch/path creation remains available. Removal keeps branches by default, unregisters folder workspaces without deleting their directories, removes a folder project's worktree the node made with Git by git and has Orca forget its project (#13363), and requires a fresh instance-bound preview when identity or dirty content changes. A background acknowledgement is not completion; clients reconcile without automatically repeating the destructive request.

The sidebar also offers **Close workspace** for herdr. Confirmation ends its terminals and keeps the directory, files
and branches, including a main checkout or a workspace whose directory has disappeared. A linked Git checkout also
offers **Delete worktree** after its directory is verified. Deletion previews the checkout's changed files and keeps
its branch by default. The optional merged-branch cleanup uses Git's safe branch deletion. Each confirmation binds
the workspace, pane membership, available native socket identity and, for deletion, the checkout and reviewed file contents.
An uncertain response is reconciled through the live catalog and filesystem. Reconciliation preserves one-use dispatch. A herdr parent with linked workspaces requires closing those child workspaces first.

Paseo's rows (#6297) offer **Rename**, which sets the workspace's title in Paseo, and **Delete worktree** on a worktree Paseo made: the same
preview and confirmation, also bound to the Agents in the workspace, then Paseo archives the workspace, removing the folder and keeping the
branch (`docs/integrations/paseo.md` ("Spaces and workspaces")). Paseo has no Close: archiving while keeping the folder stays in its own app.

### A new agent in a worktree (#6115)

A new agent can start in a Git worktree of its own, so agents on the same repository don't step on each other (after Claude Desktop, which gives each session a worktree under the repository and asks to keep or discard it on archive).

- `worktree/add` (node `worktree.add`, `taskworkspace/local/agentworktree.go`) makes one from the agent's folder:
  - **Branch:** `persona/<the agent's name as a slug>`; `-2`, `-3`… while the branch or its folder is taken; `persona/agent` for a name with no ASCII letters or digits.
  - **Path:** `<checkouts directory of section 23>/<herdr.WorktreeDirName(branch)>`: the slug, plus a short hash of the whole name when the slug drops letters (a Chinese name) or is empty, as `agent_start` does (#5775).
  - **How:** a plain `git worktree add -b` from the repository's HEAD. It opens no workspace; the agent's start does.
  - **A branch given** is used as it is: an existing one is checked out, a new one is made.
- `worktree/status` says whether a folder is a linked worktree and whether it is one of Persona's: it lies under that checkouts directory, so no state is kept. It also reports what removing it would lose: changed files (`dirty`), and commits not on the branch the main checkout is on (`unmerged`, `main_branch`). For any folder in a repository it also gives that checkouts directory (`checkouts`), so New agent can show where the worktree will go.
- `worktree/remove` takes one away when the user says so:
  - **Refused:** a folder that is not one of Persona's worktrees (the worktree's own folder, not one inside it), and one a live agent still runs in.
  - **Refused unless `force`:** uncommitted changes (`worktree_dirty`, with the count), and deleting a branch with unmerged commits (`worktree_unmerged`). The client asks the user before sending `force`.
  - **The branch** goes only with `delete_branch` (`git branch -d`, or `-D` with `force`).
- **The engine that makes it**: `worktree/add` and New Agent's `worktree/status` carry the engine the agent opens in (`kind`), Close and Delete the one it
  ran in (the session's `host`); without one, the computer's default engine. The web, iOS and Android send it where they know it.
- **Paseo** (#6295): where the engine is Paseo, Paseo makes the worktree (same branch and folder name, as Paseo names folders, in Paseo's worktrees
  folder; a name whose folder exists, an empty one too, is taken) as a workspace of its own, which the agent's start then uses; `worktree/add` answers its
  `workspace_id`. `worktree/status` gives Paseo's folder as `checkouts`, and calls a worktree Persona's (`ours`) only when it is the folder of a
  worktree workspace Paseo made (#6297); `worktree/remove` then archives that workspace through Paseo, which removes the folder, with Delete
  worktree's guards (below): refused while a session in the workspace still runs (the closed agent has stopped by then; the clients try again for
  a few seconds) or an agent of another engine runs in the folder, and for uncommitted changes or an unmerged branch unless `force`; the branch goes after the folder only with `delete_branch`.
- **Orca** (#17050, `node/hostorca_agentworktree.go`): where the engine is Orca and the folder's checkout is one of Orca's local git worktrees,
  Orca makes the worktree as a child of that one (`worktree.create` with `parentWorktree`, same branch and folder name, from that worktree's
  branch), so Orca's sidebar lists it under its parent; `worktree/add` answers its `workspace_id`. A main checkout Orca does not hold yet is
  registered first (`repo.add`), under the rules a start in it follows (not the home, the root or a temporary folder); a folder Orca can't
  hold, or an Orca that isn't running, keeps the plain `git worktree add`. The terminal Orca opens in the new worktree is Persona's first shell:
  it closes once the Agent's tab opens there, whether the start names the workspace or only the folder. `worktree/status` calls a worktree
  Persona's (`ours`) when it is under the checkouts directory or Orca lists it as one of its own linked worktrees (not the main checkout, not
  an SSH target's), wherever Orca's workspace folder is; `worktree/remove` then has Orca remove it (`worktree.rm`, Orca's archive hooks run,
  the branch kept unless `delete_branch`), after the guards above. An Orca without `worktree.remove-branch-policy.v1` leaves it to git, as
  before. New Agent on the web and Android offers the switch for a picked Orca workspace too, and the start goes into the worktree Orca made.
  A repository Orca holds as a folder project gets its worktree from Git, taken in by Orca as a project of its own (section 23's
  folder-project bullet, #13363). Orca's `worktree.rm` refuses a project's own folder ("Refusing to delete protected worktree
  path", Orca 1.4.277 and 1.4.284), so `worktree/remove` removes such a worktree with git, after the same guards, and then has Orca forget
  that project (`repo.rm`, which keeps files; `orcaProjectRootAt` in `node/hostorca_agentworktree.go`).
- All three are full-device routes like section 23's, and extension tokens never reach them. The body is read field by field, plus the two switches (`flags`, booleans only).

### Cached folders in a new worktree (#23207)

A new worktree also lacks the repository's ignored dependency and build caches (`node_modules`, `.venv`, `target`), so
its first install or build starts from nothing and every finished task leaves one more full copy on the disk.
`.worktreeinclude` (next section) copies small files byte for byte and is no way to carry them. A `.worktreeclone` file
at the top of the main checkout names what to bring along as copy-on-write clones instead, an idea taken from
Worktrunk's `copy-ignored` step:

```text
# one path per line, relative to the top of the main checkout
.venv
web/node_modules
packages/*/node_modules
target
```

- **Where**: every worktree that gets the `.worktreeinclude` files below, at the same moment and just before them, so a
  file both name comes with the clone (`taskworkspace/local/worktree_clone.go`, called from `copyLocalFiles`).
- **How**: macOS clones each entry with `clonefile(2)`: on APFS a whole tree in milliseconds, with no extra blocks until
  either side writes. Linux runs `cp -a --reflink=auto` only after a clone ioctl from one of the entry's files into
  the new checkout has worked (Btrfs, XFS with reflink, bcachefs, OpenZFS with block cloning). Another volume, a file
  system without clones (HFS+, ext4) or another system leaves the entry out: never a full copy.
- **What**: a line is a literal path whose components may hold `*`, `?` and `[…]`; `**`, `..`, `.git`, a backslash,
  a negation and an absolute path that leaves the checkout are refused. An entry is cloned only when it is a real
  folder or regular file in the main checkout, no component of its path is a symbolic link on either side, Git tracks
  nothing at or under it, Git ignores it in both checkouts, and the new checkout has nothing there yet. At most 64
  entries, within two minutes; links inside a cloned tree stay links, as in the source.
- **Lock files**: what a running tool keeps while it works is removed from the clone, never from the source: Cargo's
  `.cargo-lock`, `.lock`, `LOCK`, `index.lock`, `*.lck`, `*.pid`, and sockets, named pipes and devices.
- **Caveats**: a clone is a snapshot of the main checkout's cache, made while a build there may be running. Tools that
  write absolute paths into their cache (a Python virtual environment's scripts and `pyvenv.cfg`) still point at the
  main checkout's copy; recreate such an environment in the worktree when that matters.
- **Failures**: what was cloned, kept or left out, and whether the file system cannot clone, goes to the node's log
  (`worktree <path>: cloned …`). The worktree and the Agent's start go on without the missing entries.
- **Tests**: `taskworkspace/local/worktree_clone_test.go`: parsing and refused lines, cloning at listed depths and through globs,
  links kept as links, lock files removed, tracked, unignored and differently ignored entries left out, links on
  either side refused, existing entries kept, the entry limit, an unsupported file system leaving nothing behind, the
  order against `.worktreeinclude`, and the real clone of the system the test runs on (clonefile on macOS; a reflink
  where Linux has one, skipped otherwise).

### Warm build caches in a new worktree (#26264)

Opt-in behind **Settings › Labs** (`worktree_build_cache`, off by default), persisted in assistant settings with `expected_worktree_build_cache` compare-and-swap (`server/internal/assistant/profile.go`, `server/internal/assistant/profile_write.go`), surfaced across Web and Apple clients (`web/src/lib/labs-collaboration-workspace.ts`, `apple/Shared/APIClient.swift`, `apple/Persona/Views/Settings/LabsSettingsView.swift`), and pushed to connected nodes via `node.configure` (`server/internal/assistant/idle_compact_settings.go`, `server/internal/node/node.go`).

- **Where & proactive cache governance (`server/internal/taskworkspace/local/worktree_cache_gc.go`)**: stores per-repository caches keyed by `Cargo.lock` (`cargo-<hash>`, or `cargo-ws-<dirhash>-<hash>` for nested Cargo workspaces up to depth 3) and package lockfile (`node-<hash>`, at repo root or 1-level subdirectories such as `<package>/node_modules`) under `<git-common-dir>/persona-worktree-cache` with `flock` locking on Unix (`server/internal/taskworkspace/local/worktree_target_cache_unix.go`) and `LockFileEx`/`GetFileInformationByHandle`/`GetDiskFreeSpaceEx` on Windows (`server/internal/taskworkspace/local/worktree_target_cache_windows.go`, `server/internal/taskworkspace/local/worktree_target_cache_other.go`). Marks the cache root and seeded `node_modules/` with `com.apple.metadata:com_apple_backup_excludeItem` on macOS (`server/internal/taskworkspace/local/worktree_cache_darwin.go`, `server/internal/taskworkspace/local/worktree_cache_nondarwin.go`) so Time Machine skips redundant backup copies. Retains at most `maxWarmTargetCaches = 1` entry per workspace bucket per repository, enforces a 7-day LRU TTL (`targetCacheMaxAge`, refreshed via `meta.json` mtime on cache hits), counts only unique-inode physical blocks (`nlink == 1`) under a global cap of `min(4 GiB, 5% of free disk)` (`targetCacheDefaultBudget`, dropping to `0` budget and skipping harvests/ext4 live copies below `10 GiB` free disk), runs a startup, post-harvest, and 6-hour sweep loop, immediately purges registered caches when toggled off, and cleans redundant caches when the last linked worktree closes. Seeds new checkouts right after `.worktreeclone` (`server/internal/taskworkspace/local/worktree_include.go`), so an explicit `.worktreeclone` entry still takes precedence.
- **CoW tracked checkout (`server/internal/taskworkspace/local/worktree_cow_checkout.go`)**: when `worktree_build_cache` is enabled on copy-on-write filesystems (APFS `clonefileat`, Linux Btrfs/XFS reflink via direct `IoctlFileClone` for regular files and cached per-device unsupported results), `addWorktree` (`server/internal/taskworkspace/local/worktree_links.go`) runs `git worktree add --no-checkout`, clones clean tracked subtrees in O(1), materializes dirty, untracked (`--untracked-files=normal`), ignored, or branch-diffed paths via `git checkout-index -f -z --stdin` (skipped when zero paths differ), and verifies the populated destination is pristine via `git status` before finishing (falling back to plain `git worktree add` on unsupported filesystems, submodules, smudge filters, or concurrent root modifications).
- **Cargo `target/` (`server/internal/taskworkspace/local/worktree_target_cache.go`)**:
  - `cow-full`: on copy-on-write filesystems, clones `target/` (at repo root or nested workspaces up to depth 3), strips `<profile>/incremental/` directories and lock files via `removeCloneLocks`, relocates `SourceTargetRoots` -> destination `target/` inside `*.d`, `root-output`, `output`, and per-unit `run/stdout` while preserving mtimes, and updates mtimes on files changed between the cached base commit and `HEAD` (`git diff --name-only`).
  - `ext4-3p-ro`: on non-CoW same-device volumes (Linux ext4 and Windows NTFS), parses `[package]`/`[workspace.members]` in `Cargo.toml`, `*.d` dependency files (handling Windows drive colons, `\\?\` verbatim/8.3 paths via `longPath`, case-insensitive path matching, and `# env-dep:OUT_DIR` paths inside `targetRoots` so third-party `build.rs` crates stay shareable), and Cargo `.fingerprint/*.json` dependency graphs to exclude workspace crates and any workspace-tainted crates transitively across both classic (`deps/`, `.fingerprint/`, `build/<pkg>-<hash>/`, including `.exe`/`.lib`/`.exp`/`.dll.lib`/`.dll.exp` MSVC/GNU artifacts) and per-unit (`build/<crate>/<hash>/{out,fingerprint,run}`) layouts; keeps artifact directories `0755` writable, writes one private 3p copy into the cache on live bootstrap so source `main` permissions are never altered (`mode &^ 0222` on Unix; writable-unlinkable via `freezeSharedCacheFiles = false` on Windows NTFS so `FILE_ATTRIBUTE_READONLY` never breaks `git worktree remove`, `cargo`, or `npm`), hardlinks cached 3p files across `wt1..wtN` on the same device with copy fallback (e.g. NTFS 1023 hardlink limit or non-NTFS filesystems), and copies writable `*.d`, `root-output`, `output`, `invoked.timestamp`, and `fingerprint`/`run` metadata with case-insensitive / `\\?\` `target/` relocation and preserved mtimes.
- **Node `node_modules/` (`server/internal/taskworkspace/local/worktree_node_cache.go`)**:
  - `cow-full`: clones `node_modules` via `cloneEntry`, strips mutable tool caches (`.vite`, `.vite-temp`, `.cache`, `.tmp`, `.turbo`, `.parcel-cache`, `.next`, `.eslintcache`), and strips lock files.
  - `ext4-3p-ro`: creates one private cache snapshot (`mode &^ 0222`, preserving `+x` on Unix; writable-unlinkable on Windows NTFS) from live checkouts without changing `main` permissions, keeps top-level `.package-lock.json` writable and unshared, recreates safe internal relative symlinks (such as `.bin/*`, falling back to regular-file links or copies on Windows when symlink privileges are absent) while dropping escaping symlinks, skips mutable tool caches, and hardlinks immutable package files from the cache into `wt1..wtN`.
- **Harvest, closed-task reclaim & lossless rollback**: when worktrees are deleted or reclaimed (`server/internal/taskworkspace/local/agentworktree.go`, `server/internal/node/hostherdr_workspace_delete.go`, `server/internal/node/worktree_composer_delete.go`, `server/internal/taskworkspace/local/task_workspace_reclaim.go`), warm caches are harvested before removal when `worktree_build_cache` is on and `.persona-worktree-cache`-marked directories (including nested Cargo workspace targets up to depth 3) do not block closed-worktree reclaim (`server/internal/taskworkspace/local/managedworkspace/reclaim.go`). Turning the Labs switch off purges shared repository caches and leaves existing checkouts functional with clean rollback removal (`prepareForcedTreeDelete` in `removeTreeForced` deletes directly and on permission error chmods only directories on Unix without modifying shared read-only regular-file inodes, and clears read-only attributes on Windows).
- **Tests**: `server/internal/assistant/worktree_build_cache_test.go`, `server/internal/taskworkspace/local/worktree_target_cache_test.go`, `server/internal/taskworkspace/local/worktree_target_cache_windows_test.go`, `server/internal/taskworkspace/local/worktree_node_cache_test.go`, `server/internal/taskworkspace/local/worktree_cow_checkout_test.go`, `server/internal/taskworkspace/local/worktree_cache_gc_test.go`, and `server/internal/taskworkspace/local/managedworkspace/reclaim_test.go`.

### Local files in a new worktree (#20492)

A checkout holds only tracked files, so a new worktree lacks what the repository keeps out of Git: `.env`, signing
settings, local config. A `.worktreeinclude` file at the top of the main checkout names them, in gitignore syntax. It is
the file Claude Code reads for its own worktrees (Claude Code docs, "Worktrees", "Copy gitignored files into
worktrees"), so one file serves both:

```gitignore
.env
.env.*
!.env.example
config/secrets.json
```

- **Where**: every worktree the node makes, or asks its engine to make, on this computer: an Agent's own (`worktree.add`,
  git or Orca), section 23's New worktree… (herdr, Orca, the git fallback, automatic names, checkout-only task
  worktrees), Paseo's (`workspace.create`), a reviewer's copy (`worktree.snapshot`, after its copied change) and a task
  workspace made from a local checkout (`task.workspace.prepare`). The node copies once the checkout exists and before
  it answers, so the Agent starts with the files (`taskworkspace/local/worktree_include.go`).
- **What**: files that match a pattern, are untracked and ignored in the main checkout, and are ignored in the new
  checkout too (its branch's `.gitignore` may differ), so a copy never shows as a change and is never committed there.
  Git's own matcher decides (`git ls-files --others --ignored --exclude-from`, `git check-ignore`), negations included;
  a file inside an ignored folder counts. A worktree made from a linked worktree still takes them from the main
  checkout; one of a bare repository from the checkout it was made from. A task workspace from a mirror gets none.
- **Safety**: regular files only. A symbolic link, a path through one on either side, anything in `.git` or outside the
  checkout is left out. A file the checkout already has is kept as it is. At most 1,000 files and 64 MiB per worktree,
  within 30 seconds; the rest is left out. A `.worktreeinclude` that is a link or larger than 64 KiB is not read.
- **Failures**: what was copied, kept or left out, and any error, goes to the node's log (`worktree <path>: …`). The
  worktree and the Agent's start go on without the missing files.
- **Not covered**: a worktree an engine makes on its own, outside Persona: Claude Code's `--worktree` and its desktop
  app's sessions (they copy the same files themselves), and worktrees created in Orca's, herdr's or Codex's own
  interface. An Orca SSH target's checkout is not on this computer and gets nothing. Removing a worktree removes its
  copies: ignored files are no change to `worktree/remove` or `git worktree remove`.
- **Tests**: `node/worktree_include_test.go`, on temporary repositories: matching at any depth and under ignored
  folders, permissions kept, tracked, unignored, negated and unnamed files left out, a file the new branch does not
  ignore left out, existing files kept, the count and byte bounds, links on either side and paths out of the checkout
  refused, another repository refused, `includePathspecs`; and the node's ways in: `worktree.add`, `worktree.create`
  through herdr, `worktree.snapshot` and a local task workspace. `node/worktree_live_test.go` (`herdrlive`) checks the
  `.env` in a worktree a real herdr makes.

### Ports for a worktree's dev servers (#23209)

Agents working in parallel worktrees of one repository would all start their dev servers on the framework defaults
(3000, 5173, 8000…), so the second one fails or talks to the first one's server. Borrowing Worktrunk's `hash_port`, every
linked worktree gets a block of 10 ports of its own in 20000–29999 (below the Linux and macOS ephemeral ranges), and the
shell of each start tab the node opens in it is given:

| Variable | Value |
| --- | --- |
| `PERSONA_PORT` | the block's first port, for example `24130` |
| `PERSONA_PORT_RANGE` | the whole block, for example `24130-24139` |
| `PORT` | the same as `PERSONA_PORT`: the variable most dev servers already read |

- **Which block**: FNV-1a of the worktree's branch (a task's `task/<todo id>`; the folder when detached) picks one of
  1,000 blocks, so restarts, resumes and every Agent in the worktree get the same ports. The repository's worktrees are
  taken together: in the order of their keys, each takes its own block or the next free one, so two worktrees of one
  repository never share a block. The answer depends only on which worktrees exist. Its limit: a new worktree whose
  key sorts earlier and lands on an existing worktree's block takes it for later starts; Agents already running keep
  the environment they started with.
- **Where**: start tabs on engines that take an environment for a new shell (herdr, the Herdr App, Orca), in a linked
  worktree. The main checkout, a folder outside a repository and a bare repository get nothing and keep the defaults;
  so do Tern's tabs (no environment) and terminals the user opens. The variables are not startup switches: the typed
  start line keeps them (`node/startenv.go`).
- **Metadata**: `worktree.status` reports the block as `port` and `port_range` (`docs/protocol/protocol.md`).
- **Not a reservation**: nothing holds the ports; a program outside Persona can still take one. The range only keeps
  Persona's worktrees apart from each other and from the defaults.
- **Tests**: `node/worktree_ports_test.go`: the hash's range and determinism, collision probing, order independence,
  the main checkout and folders outside a repository, two real `git worktree add` worktrees, and the start tab's
  environment.

## 24. Full herdr UI: a PTY client, switchable beside Single pane (#2357)

Moshi web defaults to a full herdr client (herdr sidebar, tabs, splits); Control mode shows only the selected pane, Persona's original observe/control approach (sections 1–20). User wants both, easy switching and a little animation,
**and decided on 2026-11-05 that opening terminal defaults to Full view** (Single pane remains switchable, and automatic fallback when machine/herdr/system is unsupported or client can't start).

### Why reject `terminal attach` / `session attach` before, and why now?

Sections 1/11 rejected them because `terminal attach` occupies a pane's sole attach slot, resizes it to client dimensions, and outputs herdr's grid redraw rather than raw program bytes.
**This section uses something different**: `herdr session attach <session name>`, the full TUI seen by typing `herdr` on the computer. It occupies no pane attach slot;
its bytes draw the entire client UI (alternate screen + cursor positioning), exactly what browser xterm should display unchanged. Cost: shared layout with the computer's herdr window, measured below.
Section 18's "OSC 52 only reaches full clients" is realized here.

### Route

```
Browser xterm ──herdr_open / herdr_input / herdr_resize / herdr_ack / herdr_close──▶ hub ──herdr.client.open (RPC) + .input / .resize / .ack / .close / .keepalive (events)──▶ node
Browser xterm ◀──herdr_state / herdr_data (base64) / herdr_end──────────────────── hub ◀──herdr.client.data / .end (events)──────────────────────────────────── node ◀─PTY─ herdr session attach <session name>
```

**Why not reuse `terminal_subscribe`**: that relay shares one stream per (machine, session), retaining full frames for reconnect replay (epoch/seq). A full client is one process per browser view, with no replayable frames (reconnect creates a new view),
flow-controlled by browser ack. Forcing it into the same mechanism adds conditions everywhere; a separate `herdr_*` message family is clearer and doesn't affect old Apps (they never send it).

### node (`server/internal/node/fullclient.go`, `server/internal/herdr/fullclient*.go`)

- **Start**: `herdr session attach <session name>` in a new PTY (`github.com/creack/pty` v1.1.24, already in go.sum via tailscale; promoted to direct dependency, no new download).
  Users cannot supply session names. The node's herdr client has a socket path, matched against `socket_path` from `herdr session list --json` (default session `default`); unmatched socket returns `unsupported`.
  Since `session attach` starts stopped sessions too, node only opens the socket already used by the host.
- **Environment**: inherit node's, stripping `HERDR_*`, `TMUX*`, `STY`, `SSH_*` (avoid being mistaken for a pane/another multiplexer), add `TERM=xterm-256color`, `COLORTERM=truecolor`,
  `SSH_CONNECTION=127.0.0.1 1 127.0.0.1 2` (loopback placeholder makes herdr consider itself remote, copying via OSC 52 instead of local tools; same as a moshi-hook systemd drop-in).
- **Initial focus**: open carries `focus`; node focuses the pane first (herdr 0.9.5 socket `pane.focus {pane_id}`; older versions only `workspace.focus` / `tab.focus`, so focus its space/tab, with herdr's last-focused pane in that tab; section 28).
  **Focus is shared across the whole herdr session** (measured below), so the computer window jumps too, like clicking a tab in a full client; enabled by default. Moshi web doesn't select, showing current herdr focus.
- **Limits**: 4 full clients per computer (`fullMaxClients`), fifth returns `too_many`; at most 4 views per browser connection on the hub.
- **Flow control**: if bytes sent to hub but not browser-acked exceed 256 KB (`fullWindow`), stop reading PTY. herdr blocks on full terminal buffer, nothing accumulates in node. Acks are cumulative byte counts; values beyond sent bytes ignored.
  No ack for 60 seconds while window stays full ends the view as unread. Hub additionally ends a view and closes its node client over 1 MiB unacked bytes, bounding misuse by node/browser; full browser send queue ends only that view, not the connection.
- **Input**: separate goroutine writes hub keys to PTY in order (256-message queue). Unresponsive client input doesn't block node event loop; full queue ends client.
- **No leftover processes**: every ending kills the client—hub close (`herdr.client.close`), hub disconnect (`closeFulls` when `Serve` returns), lease expiry (hub `herdr.client.keepalive` every 20 seconds, close after 75 seconds silent), unread browser, or client exit (`herdr client exited: N`, reported to hub).
  Close PTY master first (HUP exits **only client, not herdr service/panes**, verified); after 2 seconds send TERM to its process group, after another 2 KILL. Windows returns `unsupported`.
- **Tests**: `TestFullClient…` (node stream/resize/input/close, full-window stops reading, invalid ack doesn't open window, unread browser ends, lease, exit, limits, no process after `closeFulls`) and herdr PTY lifecycle (HUP/TERM-ignoring client gets KILL), using fake `herdr` scripts;
  `-tags herdrlive` `TestLiveFullClient` / `TestLiveFocusPane` run real herdr in our own temporary session (`PERSONA_LIVE_FULL_SESSION=<session name>`, never default).

### hub (`server/internal/hub/herdrclient.go`)

| Browser → hub | Fields |
| --- | --- |
| `herdr_open` | `id` (browser-chosen, ≤64 characters), `machine_id`, `session_id` (optional session id or `pane:` address, focus first), `cols`, `rows`, `focus` |
| `herdr_input` | `id`, `data` (text, written unchanged) or `b64` (bytes); at most 1 MiB per message (web splits into 32K) |
| `herdr_resize` | `id`, `cols`, `rows` (1–500 × 1–300) |
| `herdr_ack` | `id`, `bytes`: total bytes parsed by browser, cumulative |
| `herdr_close` | `id` |

hub → browser: `herdr_state {id, state: "open", cols, rows}`, `herdr_data {id, data}` (base64, at most 32 KB per message), `herdr_end {id, error?, code?, unsupported?}` (`code`: `forbidden`, `too_many`, `bad_request`, `offline`).

- **Permissions**: only `full` devices (full client can do anything in that computer's herdr, including arbitrary pane commands/closing panes). Answer-only devices like watch return `forbidden`, **even viewing denied**. Extension tokens cannot connect to WebSocket (`GET /api/v1/ws` already `-` in `route_scopes.txt`), so no new routes to register.
  View belongs only to its opening connection: guessing id from another connection doesn't grant access (`fullOf` resolves per connection). Node data/end only accepted for views on its own machine.
- **Hub lifecycle**: connection closes → `fullDrop`, node closes each client; computer offline → `fullsOffline`, browser `herdr_end {code: "offline"}`. Hub sends `herdr.client.keepalive` every 20 seconds (75-second node lease).
- **Compatibility**: feature `herdr_client`. Old hub hides switch and setting, keeping Single pane. New hub with old node (`unknown method herdr.client.open`) or unsupported herdr/system ends with `unsupported`, automatically falls back to Single pane with reason.

### Web (`web/src/views/session/TerminalPanel.tsx`, `terminal/FullTerminal.tsx`, `terminal/full.ts`, `terminal/Surface.tsx`, `lib/terminal-mode.ts`)

- **Switch**: panel header (same component for side panel and /terminal) segmented Single pane / Full view, icons-only when narrow; only last choice remembered (`persona.terminal.mode`). Mod+Alt+F also switches (`terminal-mode` shortcut registry, only foreground panel).
  Props unchanged (`mid, sid, onClose, label, cwd, onFiles`); each UI renders header buttons into the same slot, switch stays in place.
  In the session page, terminal is an in-place view (section 22, page already titled with Terminal | Chat). Extra `embedded` prop reduces panel header to 40px toolbar (switch left; state, Files, key bar, Reconnect right), no second title bar.
- **Settings › Terminal view**: Full view (default, no stored key) / Single pane / Remember last (new terminals use previous choice). Hidden without hub `herdr_client`.
- **Animation**: incoming slide/fade, outgoing slide/fade (14px, 220ms, `--ease-out-strong`), CSS transitions only, no new library. Existing reduced-motion rules in `styles.css` reduce to 1ms; panel also immediately unmounts outgoing view then.
  No transform remains after animation (transformed boxes trap fixed menus). Single pane → Full view waits for fade-out before opening full client (Single pane retains control during fade); reverse releases full client immediately.
- **Full view**: ordinary xterm (5000-line scrollback, `@xterm/addon-clipboard` OSC 52 writes with reads denied, `addon-web-links`, `addon-search`), line height 1 (herdr borders/bars use box characters, gaps make dashed lines).
  Shares key bar, Find (⌘F / Ctrl+Shift+F), context menu (Copy / Paste / Select All / Find… / Clear Selection), saved commands with Single pane. With herdr mouse reporting on, right-click belongs to herdr; Persona menu via Shift+right-click (section 26, old "web menu only with selection" removed). Shift-drag uses xterm selection.
- **Answer herdr queries** (same as Moshi): at startup herdr asks `CSI ? 996 n` (color scheme), enables DEC 2031 (scheme notifications), asks `OSC 10;? / 11;?` (foreground/background), `CSI ? u` (kitty keyboard), DA1, `CSI 16 t`. Web answers `CSI ? 997 ; 1|2 n` (dark/light), `CSI ? 2031 ; 1|2 $ y`;
  appearance changes proactively report colors/scheme if herdr enabled 2031; xterm answers OSC 10/11 and DA1 itself. (Section 18's unreachable color queries refer to Single pane; they reach the browser here.)
  The scheme and colors are the terminal's, which are the page's unless Terminal settings › Appearance says Light or Dark (section 29).
- **Flow control**: after each xterm `write` callback, accumulate parsed bytes; send `herdr_ack` at 64 KB or 250ms since last ack (same Moshi thresholds).
- **State**: header dot + Connecting / Connected / Disconnected / Error / Unsupported / No Permission, plus grid size; reason on hover. On end, muted reason line in terminal (like Moshi `close.reason`), Reconnect floating at bottom.
  Hub WebSocket reconnect: old view died with connection; clear screen and open new view automatically.
- **Inactive**: retained but hidden terminals (`inert`) and fading-out views release computer clients (don't occupy four slots or compete for layout), reconnect when shown.
- **Automatic Single pane fallback**: view ends **before ever connecting** (`unsupported`, `forbidden`, `too_many`, immediate client exit… except offline). Show "Full view couldn't open: reason. Switched to Single pane" and switch;
  remember machine unsupported for this page's lifetime, other terminals on it use Single pane immediately (manually selecting Full view retries).
- **Terminals of other hosts** (#2449): Full view is herdr's own client, so a terminal of any other host (a botmux session, in botmux's own tmux) is never in it. Its panel opens as Single pane with no switch (`inHerdrClient`, from the session's `pane_id` or the `pane:` address).
- **First-use hint**: once on first connection: "Full view is herdr's own client. Operations here lay out the computer's panes at this panel's size; operating on the computer changes them back." (`persona.terminal.fullHint`).

### Two clients on one session

Measured with two `herdr --session` clients on a temporary session (herdr 0.9.5; the size table and the startup sequences are in `docs/archive/integrations/terminal-records.md`):

- **Most recently active client wins** (connect, resize, typing), not smallest/largest. Layout and program-visible dimensions are session-wide—**with browser Full view connected, Claude on the computer reflows at browser size until a computer keypress switches it back**;
  alternating input alternates size. Same class of cost as Single pane control (section 11), explained in first-use hint; default was therefore user-decided, not chosen by us.
- **Focus (current space/tab) is session-wide**: `tab focus` makes both A/B jump; B opens displaying current tab. Initial focus on the requested pane therefore requires changing shared focus (Initial Focus above).
- **OSC 52**: mouse selection in herdr (SGR press/drag/release) emits `ESC ] 52 ; c ; <base64> BEL`; program-issued OSC 52 also appears unchanged in client output.
  Without a display environment (or nonexistent `WAYLAND_DISPLAY`), this machine emits OSC 52 with or without `SSH_CONNECTION`. Behavior with display/clipboard tools wasn't measured (avoid writing user's real clipboard), so `SSH_CONNECTION` remains set.
  **Real herdr → browser clipboard**: `scripts/test/web_herdr_full_live.py` passes (fake hub `MOCK_TERMINAL_FULL_EXEC` runs real `herdr session attach` in PTY; Chrome drag-selects `LIVE_COPY_MARK`, clipboard reads `LIVE_COPY_MARK`).
- herdr `[ui] mobile_width_threshold = 64`: ≤64 columns uses single-column layout, so phone Full view (390px, about 46 columns) has no sidebar, only pane and tab bar.
- `sidebar_collapsed_mode` is herdr **shared config**; Moshi Hide collapsed Herdr sidebar changes it (`POST /gateway/v1/pty?mux=herdr&hideSidebar=…`, warns "Changes Herdr's shared config"). Persona doesn't change user herdr config; collapse sidebar with herdr prefix+b.

### Differences from Moshi

| Moshi | Here | Why |
| --- | --- | --- |
| Separate `GET /gateway/v1/pty?mux=herdr…` binary WebSocket | Existing App WebSocket, JSON + base64 | No extra connection/auth; ~33% byte overhead, not bottleneck on LAN/public links, ack bounds it |
| Default full UI, Control mode (`herdrPaneStreams`) separate setting | User-decided Full view default, switch in header, default in Settings | Switch where needed, optional Remember last |
| Ack cumulative bytes every 64 KB or 250ms | Same | |
| Reconnect kicks two recent detached local terminals, then retries | Four slots per computer, `too_many` when full; hidden retained terminals release clients | Node owns limits, no clients kicking one another |
| Hide collapsed Herdr sidebar changes shared config | Not implemented | Don't change user's herdr config |
| No session/pane selection, current herdr focus | Focus requested pane's tab on open | Clicking a pane in /terminal should show it |
| `pagehide` destroys all terminals | Hub closes on disconnect, unmount sends `herdr_close`, lease fallback | No leftover node processes, tested |

### Tests

- Go: `go test -count=1 ./internal/herdr ./internal/host ./internal/node ./internal/hub ./internal/proto`; real herdr: `PERSONA_LIVE_FULL_SESSION=<temporary session> go test -tags herdrlive -run 'TestLiveFullClient|TestLiveFocusPane' ./internal/herdr/`.
- Web: `cd web && npm test && npm run build` (`terminal-mode.test.ts`, `Surface.test.tsx`, shortcut registry).
- End-to-end: `scripts/test/web_herdr_full_e2e.py` (fake hub `MOCK_TERMINAL_FULL=1`, usage at script top: default Full view, ack, color replies, typing, OSC 52 clipboard, switching/mid-animation/remember choice/shortcut/resize/close, Settings, Reduce Motion, reconnect after end, unsupported fallback, old hub hides switch; dark/light × wide/390px screenshots), and `scripts/test/web_herdr_full_live.py` (real herdr, above).

## 25. Mouse: click, drag, buttons and modifiers (web, #2441)

User: "Old terminal doesn't even support mouse clicks". Previously control only supported non-dragged left-click (`terminal_input.click`), no drag/right/middle/modifiers. Now full mouse input reaches herdr.

### herdr `terminal.mouse` (measured 0.9.5, control stdin protocol)

Sources: serde errors in herdr binary (`unknown variant … expected one of …`), `herdr api schema` (socket API only, no terminal-stream messages),
and individual messages in a temporary herdr tab with `cat -v` + `printf '\e[?1000h\e[?1002h\e[?1006h'` and vim (`set mouse=a`), checking received bytes.

```json
{"type":"terminal.mouse","action":"down","button":"left","column":10,"row":5,"modifiers":0}
```

| Field | Values (measured) |
| --- | --- |
| `action` | `down`, `up`, `drag` (button-held movement), `move` (no button). **No** double/triple: programs count timed `down`/`up` sequences, recognized from live timing (vim double-click word selection works) |
| `button` | `left`, `right`, `middle`; wheel uses `terminal.scroll` (section 16) |
| `modifiers` | Number (u8); array/string rejected (`invalid type … expected u8`). Bits: shift 1, ctrl 2, alt 4; add combinations (`3` shift+ctrl receives `<20`, `5` shift+alt receives `<12`). No meta, other bits ignored; default 0 |
| `column`, `row` | u16, zero-based; program receives one-based (`ESC[<0;11;6M`). Out-of-pane positions (200, 65535) dropped by herdr, so send only `0 ≤ value < 4096` |

herdr uses program-requested encoding: with `?1006` SGR, `ESC[<b;x;yM` / release `m`; `down` `<0`, `drag` `<32`, `move` `<35`, right `<2`, middle `<1`, shift +4, alt +8, ctrl +16.
Without mouse reporting (`?1000/1002/1003` off), events are **dropped**, not used for herdr selection/scrolling; `move` only reaches programs with `?1003` (any movement).
Unknown `action` / `button` / field types log `terminal session control input ignored: invalid json command` on stderr without ending session.

### herdr doesn't expose program mouse mode

Searched control frames (`terminal.frame`: seq/full/width/height/encoding/bytes only; bytes redraw grid, no `?1000h` mode sequences),
`pane get` / `pane process-info` / `pane layout`, `herdr api schema` / `snapshot`, `pane read --raw` (empty), `terminal attach` (needs tty; without, prints `?…l` resets then exits). No mouse mode.
Binary contains internal `mouse_tracking_enabled`, not exposed; web can't automatically switch local selection/program input.

### Selection versus program (local by default, Shift program)

Because herdr does not yet expose `mouse_tracking_enabled`, plain shells (bash/zsh) drop forwarded mouse events silently. The web therefore defaults to local selection so direct drag-to-copy and right-click work out of the box (#27676):

| Setting (Terminal Settings › Mouse, `persona.terminal.mouse`) | Without Shift | With Shift |
| --- | --- | --- |
| Select locally (default, no key stored) | xterm local drag selection, right-click Persona menu, non-drag click still `terminal_input.click` | Send press/drag/release, left/middle/right, Ctrl/Alt modifiers to program (Shift routes, no longer sent as modifier) |
| Send to program | Send press/drag/release, left/middle/right, Ctrl/Alt modifiers; no page selection/context menu | xterm local drag selection, right-click Persona menu |

- ⌘ (meta) and touch always stay local: ⌘-click links opens as before; touch scrolls/long-press selects, tap `click`.
- Send only while driving, nothing in View Only; after a local selection, the next program mouse-down clears selection first.
- Trade-off without mode information: in a TUI that wants mouse input (such as vim or tmux), hold Shift or switch Terminal Settings › Mouse to **Send to program**;
  if herdr exposes `mouse_tracking_enabled` later, forward automatically when program mouse mode is enabled.
- Drag: one `drag` per new cell (`CellThrottle`), tracked outside terminal and clamped to nearest edge; always send `up`, including on window blur.
- Hover (`move`) **not implemented**: without knowing `?1003`, every mouse move would waste link messages; add once mode is known if needed.
- Double/triple clicks: no special handling; live `down`/`up` retains timing and program counts it.

### Protocol and code

- Web → hub: `terminal_input` adds `mouse: {action, button, at: [column, row], mods}` (feature `terminal_mouse`; old `click` retained for old clients and Select locally).
  Hub accepts only the driving connection (`terminalMouse`, same order as keys/wheels), validates action/button/cells and forwards node `terminal.mouse` event; `mods` keeps only three bits.
- Node → herdr: `host.Mouser` (`herdr.Control.Mouse`) writes `terminal.mouse`, also validating first. Old nodes ignore unknown events; web sends only with hub `terminal_mouse`.
- Web pure logic in `web/src/lib/terminal-mouse.ts` (button/modifier mapping, routing, context-menu decisions, cell throttling); "the mouse" in `feed.ts` only wires events. Context menu uses `feed.wantsMenu`.
- File drops (uploads, Files entries) unaffected: `dragenter` / `drop`, while mouse forwarding handles `mousedown` / `mouseup` / `mousemove` only.

### Mac (#3336)

Same routes/messages as web: the retired native Mac terminal used a pure button/routing/modifier/cell-throttle/edge-clamping helper; its `mouseDown` / `rightMouseDown` / `otherMouseDown` and corresponding drag/release handlers first called `forwardDown` / `forwardDrag` / `forwardUp`, then `AppModel.terminalMouse` (`terminal_input.mouse`).

- Forward only under control with hub `terminal_mouse`; old hub/View Only retains drag selection, context menu, single `terminal_input.click`.
- Terminal Settings › Mouse (`terminalMouseMode`, Mac only): To Program default / Select Locally; Shift routes, not modifier; ⌘ always local (⌘-click links). Ctrl/Option modifiers 2/4.
- Buttons by event type (left/right), otherwise `buttonNumber` (2 middle); other button-down while one held is swallowed. Drag once per entered cell, outside window clamped to nearest edge, always `up` (AppKit delivers release to down-view).
- Cells follow rendered rows: feed omits blank tail rows; clicks below last row count downward and clamp to requested grid. History retained above screen after control isn't program content, still locally selected.
- Wheel unchanged `terminal_input.scroll`; hover `move` not implemented, like web.
- Unit tests `PersonaMacTests/MacTerminalMouseTests` (routing, bits, throttling, clamping), `MacTerminalMouseViewTests` (AppKit events: down/drag/outside/up, right, Shift selection, Select locally, legacy click without forwarding).

### Tests

`go test ./internal/herdr ./internal/hub ./internal/node` (encoding, driver-only, order), `npm test` (`terminal-mouse.test.ts`),
`scripts/test/web_terminal_mouse_e2e.py` (fake hub records `terminal_input.mouse`, Playwright click/drag/right/Shift/settings),
`go test -tags herdrlive -run TestLiveControlMouse` (`PERSONA_LIVE_MOUSE_PANE`, vim in temporary real herdr tab: click moves cursor to cell, drag creates visual selection).

## 26. Full view conflicts: herdr right-click, prefix, mouse and paste (web, #2700)

User feedback after deployment: "Right-click seems to conflict with herdr, and images can't be pasted", asking for an audit of similar conflicts. Same principle as Moshi (give the terminal area to herdr):
**herdr owns Full view; Persona only keeps unused actions or actions requiring modifiers herdr doesn't bind.** Single pane behavior unchanged.

### herdr 0.9.5 bindings and mouse (measured)

Sources: `herdr --default-config`, `herdr config check`, full paginated `prefix+?` binding table, `herdr --skill`, and our temporary session (`herdr --session persona-conflict-test`,
PTY SGR mouse/keys, checking `pane read` / OSC 52; `session stop` + `session delete` afterward). User `config.toml` only had `[ui]` appearance settings, no key changes.

- **Prefix** `ctrl+b`; **no other direct key** (`remote_image_paste = ctrl+v` only with `herdr --remote`, not here). Others are prefix + key:
  `?` bindings · `s` settings · `q` detach · `shift+r` reload config · `o` notification target · `w` workspace navigation · `g` session navigation · `shift+n` new space · `shift+g` new worktree · `shift+w` rename space · `shift+d` close space ·
  `c` new tab · `shift+t` rename tab · `p` / `n` previous/next tab · `1..9` switch tab · `shift+x` close tab · `v` vertical split · `-` horizontal split · `x` close pane · `shift+p` rename pane · `e` edit scrollback ·
  `[` copy mode (in bindings table, not default config) · `z` zoom · `r` resize mode · `b` collapse sidebar · `h j k l` focus pane · `tab` / `shift+tab` cycle panes.
  Navigation mode: `esc` back, up/down choose space, `h j k l` / left/right move focus, `tab` cycle, `enter` open, `1..9` switch space.
  Unbound by default (user can bind direct keys like `ctrl+alt+…`): previous/next space, previous/next Agent, move tab, resize pane, clear screen, recent pane.
- **Mouse** (client starts with `?1000/1002/1003/1006`):
  - Pane **right-click**: herdr menu Rename pane / Split right / Split down / Zoom / Send right-clicks to pane / Close pane; space row right-click Rename.
    `right_click_passthrough_modifier` sends right-click to pane program (Shift unsupported; herdr notes terminals reserve Shift+mouse locally).
  - **Left drag**: herdr draws selection, emits OSC 52 on release (`copy_on_select`, on by default); **double-click** selects/copies word immediately (verified `bash` selection and OSC 52). Triple-click copy not established (probe too fast, inconclusive).
  - **Middle**: herdr ignores (nothing observed). **Wheel**: pane scrollback by `mouse_scroll_lines` (default 3), or forwarded to mouse-enabled program.
  - Bracketed paste: client enables `?2004`; herdr strips `ESC[200~ … ESC[201~` when pane program doesn't support it (verified plain text in `cat -v`), otherwise forwards unchanged.

### Conflict table

| Persona binding / behavior | herdr binding / behavior | Decision in Full view |
| --- | --- | --- |
| Right-click → Persona terminal menu (Copy / Paste / Select All / Find… / Clear Selection) | Pane/space context menu | **herdr**: right-click sent via xterm mouse reporting, browser menu suppressed with `preventDefault`; **Shift+right-click** opens Persona menu (like Single pane #2441). Without herdr mouse mode (startup, `mouse_capture = false`), ordinary right-click still opens Persona menu. Touch long-press reserved for phone selection |
| xterm selects word under right-click (Mac default `rightClickSelectsWord`) | Right-click belongs to herdr menu, no local selection | Disable (`rightClickSelectsWord: false`) |
| Ordinary right-click opens Persona menu with xterm selection (old exception) | Same | Remove, Shift only |
| Shift-drag xterm selection | Left-drag herdr selection + OSC 52 copy | Keep both: plain drag herdr (OSC 52 reaches clipboard, Copied hint), Shift-drag page |
| Ctrl/⌘C copies xterm selection, otherwise `^C` | herdr Ctrl+C copies its selection when `copy_on_select = false` | No conflict: Persona intercepts only xterm selection; herdr selection isn't in xterm, so `^C` passes through |
| Double/triple click | Double-click selects and copies | herdr (xterm doesn't select words with mouse reporting) |
| Middle-click | herdr ignores | Unchanged: report sent, Linux browser PRIMARY paste remains (browser+xterm behavior, not Persona) |
| Wheel (Single pane has whole-line handling) | Scrollback/program wheel | herdr: no Full view wheel handler, xterm sends SGR only (e2e: only `ESC[<64;…M`, no arrows or second handler) |
| URL click (previously every click opened) | Click focuses/selects, double-click selects word | With herdr mouse mode, **⌘/Ctrl-click** required to open (otherwise double-click opens twice); touch tap and no mouse mode retain ordinary click |
| **Mod+B right panel** = **Ctrl+B on Windows/Linux** | **`ctrl+b` prefix** | **herdr**: Ctrl+B passes unchanged, no right panel (`herdrOwnsKey` in xterm and global `dispatchKey`). Open panel via Mod+Shift+P palette or Ctrl+B outside Full view. Mac Mod=⌘, ⌘B doesn't conflict |
| Other Mod shortcuts: Mod+K Jump To · Mod+Shift+P commands · Mod+/ shortcuts · Mod+, settings · Mod+1..9 computers · Mod+Alt+B sidebar · Mod+Shift+Enter maximize · Mod+J terminal⇄chat · Mod+Alt+F UI · Mod+I composer · Mod+Alt+←/→ tabs · Mod+E · Mod+Alt+↑/↓ | None bound by default (herdr prefix only, others prefix + plain/Shift keys; Persona uses Mod) | Persona (`terminal-conflicts.test.ts` checks all: only non-Mac Mod+B overlaps herdr default direct keys). Unknown user direct bindings (`ctrl+alt+…`) discussed below |
| ⌘⌫ / ⌘← / ⌘→ → `^U` / `^A` / `^E` | Browser doesn't send ⌘ to terminal, herdr doesn't bind it | Keep: send to herdr, handled by focused pane program |
| Shift+Enter → `ESC CR` (Claude Code newline) | Unbound, passes to pane | Keep |
| Find ⌘F / Ctrl+Shift+F / Ctrl+F in View Only | Unbound (`/` in `prefix+?` filters binding table) | Keep, searches only herdr-drawn xterm screen (alternate screen, no searchable scrollback) |
| Key-bar Ctrl/Alt/Shift + key | Ctrl then B is prefix | Unchanged (no dedicated prefix key, below) |
| Refocus xterm on panel/window focus (`shouldRefocus`) | herdr dialogs/menus rendered in terminal, no DOM focus; `?1004` sends `CSI I/O` only on real focus changes (`redraw_on_focus_gained` full redraw) | No conflict: already-focused `focus()` sends no new event; selections/popovers/other input already prevent stealing focus |
| Text paste (⌘V / Ctrl+Shift+V / bar/menu) | Client enables bracketed paste | Unchanged: xterm `paste` brackets text, herdr strips or keeps according to pane program |
| **Windows/Linux Ctrl+V** (xterm sends `^V`, cancels browser paste) | `remote_image_paste = ctrl+v` only with `--remote` | **Persona checks clipboard first in Full view**: images/files upload and paste paths; otherwise `^V` remains for quoted-insert/vim block selection. Text paste via Ctrl+Shift+V or bar |
| **Mac ⌘V** `paste` carries files, Full view previously only accepted text | — | Capture `clipboardData.files` first; upload if present (below), otherwise xterm |
| OS / Files-panel drops (`@path`), previously unwired in Full view | herdr doesn't handle drops | Wire like Single pane (below) |

### Paste and drop in Full view

Shared `views/session/terminal/transfer.ts` (`FileTransfer`, also used by Single pane `feed.ts`, one implementation for upload/hints/bracketed paste):

- Sources: `clipboardData.files` in `paste`, images from `navigator.clipboard.read()` via bar/menu Paste, Windows/Linux Ctrl+V (same clipboard check), dropped OS files, Files-panel entries.
- Upload `POST /machines/{mid}/files?dest=terminal` to pane's computer (section 18), then escaped paths + space via `term.paste`: herdr enables brackets, so `herdr_input` sends `ESC[200~path ESC[201~`; herdr handles according to pane program.
- Same upload status and drop outline component (`UploadStatus.tsx`, also replacing `TerminalPanel` implementation without appearance changes); failure/oversize/empty-file hints match Single pane. Offline client: "Connect Full view before pasting files"; disconnect or terminal change during upload prevents paste with a hint.
- Files-panel entries use **absolute paths** (`@/abs/path `): web doesn't determine herdr's focused pane or know its cwd. Reject other-computer entries.

### Intentionally not implemented

- **Persona doesn't read herdr `config.toml`**: custom prefix or direct bindings (`ctrl+alt+…`) may still lose to Persona shortcuts; rebind conflicting Persona shortcut in Settings. Later node could report herdr bindings in `herdr_state` for web passthrough.
- **Single pane Windows/Linux Ctrl+V still sends `^V`** (xterm behavior, section 18 corrected); outside #2700, fixable with the same two lines.
- No dedicated prefix key in key bar (phone: Ctrl then B).
- Persona terminal menu inaccessible on touch (long-press reserved for phone selection); no ⋯ menu in Full view header.
- Linux PRIMARY middle-paste and triple-click copying unchanged, measurements inconclusive.
- Mouse: Select locally setting only affects Single pane. Full view always sends to herdr, with Shift reserved for page.

### Tests

- `cd web && npm test`: `terminal-conflicts.test.ts` (right-click/link/prefix/Ctrl+V decisions, only Mod+B among Persona defaults overlaps herdr), `transfer.test.ts` (upload, escaping, disconnect/switch guards, drops, Files entries), `shortcuts.test.ts` (Full view Ctrl+B doesn't open panel, unchanged in Single pane/page).
- `scripts/test/web_herdr_full_conflicts_e2e.py` (fake hub `MOCK_TERMINAL_FULL=1`; fake herdr enables mouse/bracketed paste like real, right-click menu, displays bracketed text after prompt, full `herdr_input` recorded in `/mock/herdr_client`):
  right-click → report + herdr menu, no Persona menu, browser menu suppressed (failed before fix); Shift-right-click → Persona menu, no herdr right-click; same on Mac; Ctrl+B → `\x02` to herdr; Ctrl+K still command palette;
  wheel only SGR; left drag reports, Shift-drag doesn't; Ctrl+Shift+V text, text-only Ctrl+V still `^V`; Ctrl+V image → upload + bracketed paths; bar image/text paste; file drop outline; Files entries; other-computer rejected; Mac file `paste` event.
- `scripts/test/web_herdr_full_conflicts_live.py` (real herdr, temporary `persona-conflict-test`, stop/delete afterward): right-click herdr pane menu without Persona; Shift-right-click Persona without herdr; Ctrl+V image path reaches real pane prompt.

## 27. Character width and CJK alignment: crooked Chinese table borders in Full view (web, #2751)

User screenshot: Claude table rows containing Chinese/fullwidth punctuation shift right border by 1–2 cells, adjacent fish pane's left border becomes jagged `||`. Moshi web lacks the issue, so its implementation was checked:

- Moshi registers no Unicode-width addon (xterm default Unicode 6), no CJK font handling. Uses WebGL cell-grid rendering, bundled JetBrainsMono Nerd Font Mono, waiting on `document.fonts.load` before opening.
- At the time of the alignment investigation, Persona used DOM by default. Its font stack was `"JetBrains Mono", "SF Mono", ui-monospace, …`; fonts and CJK fallback (`cjk.ts`, `size-adjust` to exactly two cells) already existed, with `terminalFontReady` before opening.

The investigation measured both renderers in a temporary session.

### Cause

- herdr positions the cursor before each wide glyph, so xterm's width decisions never shift buffer columns; they leave dirty cells instead.
- In the DOM renderer, the browser's `text-spacing-trim: normal` (Chrome 123+ default) compresses fullwidth punctuation, and xterm's letter-spacing correction then draws `「` `」` `）` `，` about three cells wide, so borders after them drift.
- xterm's default Unicode 6 width table disagrees with herdr on emoji (herdr draws them two cells wide and skips the second); Unicode 15 with grapheme clusters leaves only characters added after Unicode 15.
- Font fallback did not explain the drift. The CJK fallback in `cjk.ts` already sized its glyphs to two cells. WebGL drew the borders straight.

The measurements (a temporary herdr session, headless Chrome) are in `docs/archive/integrations/terminal-records.md`.

### Changes

- `terminal.css`: `.xterm { text-spacing-trim: space-all; text-autospace: no-autospace }`. First fixes the measured cause; second (automatic CJK/Latin spacing) already defaults to `no-autospace` in Chrome 156, with no observed impact, but set explicitly because it also changes widths and browser-version defaults vary. **Not verified on a browser exhibiting that second issue**. Shared by Full view/Single pane, so both benefit. Safari `text-spacing-trim` support wasn't tested on a real Mac.
- `widths.ts` (`matchHerdrWidths`, exported by `xterm.ts`): both xterms load `@xterm/addon-unicode-graphemes` (pinned 0.4.0, MIT, 34 KB mjs, dynamically loaded with xterm, not main bundle), activating `15-graphemes`.
- Font stack, line height, `document.fonts.load`, `cjk.ts` unchanged: measurements ruled them out; no new bundled font/CJK fallback needed (Moshi bundles JetBrainsMono Nerd Font; Persona `--font-mono` falls back to system monospace if missing, cell width measured by xterm, border columns independent of font).

### Renderer selection and recovery

WebGL2 draws Single pane and Full view. The Labs choice of the DOM renderer graduated in #36568: a saved
`persona.terminal.webgl` is no longer read, and a terminal falls back to the DOM renderer only when WebGL cannot start
or recover. See [the Labs lifecycle](../web/web.md#labs).

The shared WebGL manager loads the xterm addon on demand and keeps up to eight active contexts per page.
A kept surface gives up its context when it is hidden or inert. A visible terminal that needs a slot can evict the
least recently used renderer. Switching back or interacting with a visible evicted terminal lets it request a context
again. Closing a surface or giving up a slot disposes the addon and releases its context through `WEBGL_lose_context`
when the browser exposes that extension.
Full view pauses WebGL when the shared machine terminal changes containers. It fits and redraws the existing xterm
in the new container before attaching a fresh WebGL renderer.

If the browser loses the context, the DOM renderer redraws the same buffer immediately, and the terminal tries
WebGL again after 100 ms and, if needed, after 200 ms. If WebGL2 is unavailable or the retries fail, that terminal
continues to use the DOM renderer. The saved preference still applies to other terminals. Both renderers use the
same buffer, Unicode widths, input handlers, search and selection.

### Unresolved / caveats

- Slow 0.04 … 0.27-cell drift from cell-width rounding (rightmost at 175 columns +0.27) is xterm DOM measurement rounding, identical per row, not jagged; unchanged.
- 85 characters added after Unicode 15 still occupy one cell in xterm versus two in herdr, leaving dirty cells; update when xterm supplies newer tables.
- `a🏿` (skin-tone modifier after non-emoji) is 3 cells in herdr, 2 in xterm; unhandled.

### Tests

- `cd web && npm test`: new `widths.test.ts` (default 😀 ✅ width 1; with addon, emoji/ZWJ family/flags/`❤️` width 2; ideographs/fullwidth punctuation 2; Latin/borders/`⌘ ✓ ★ →` 1).
- After building the web app, run `npx playwright test --project=webgl` from `web/`. The mock-hub suite uses real
  Chromium WebGL2 contexts to check release, recovery, both terminal modes, atlas paging and sharing, and grid
  alignment at DPR 1, 1.25 and 2. It also exercises links, search and selection.
- `scripts/test/web_herdr_full_cjk_e2e.py` (fake hub acting as client, positions each wide glyph like real herdr): four `│` borders per row within 0.25 cells of ASCII row (after fix max 0.08, without CSS max 4.77); second emoji cell has no previous-frame residue (without width table, `Z` remains); light/dark each once.
- `scripts/test/web_herdr_full_live.py` / `web_herdr_full_conflicts_live.py` use same approach with real temporary herdr session; the archived measurements (`docs/archive/integrations/terminal-records.md`) used it.

## 28. Focus synchronization: herdr and Persona sidebars move together (web, #3021)

User: "The selected session in Persona's herdr sidebar and the outer sidebar don't seem linked; Moshi links them, learn from it." Neither direction worked:
herdr sidebar/tab pane changes didn't change Persona page/sidebar; choosing another pane in Persona sidebar/palette//terminal tree didn't reliably focus herdr
(each session page opened its own client, and a retained /terminal client's focus may have changed elsewhere).

### Moshi → Persona (read Moshi web bundle only, didn't run it)

| Question | Moshi (`/gateway/events` and routing) | Persona |
| --- | --- | --- |
| Know focused herdr pane | WebSocket `/gateway[/hosts/<host>]/events`: page `{watch:{workspaces:true, agent, context, usage, mux}}`, gateway entire `{workspaces:{groups:[…]}}` tree, with `focused` per space/group, tab/child and pane. **No dedicated focus event or source** | node subscribes `workspace.focused` / `tab.focused` / `pane.focused` through `events.subscribe`, waits for burst, reads snapshot `focused_*`, emits `herdr.focus.changed` only on change; adds source absent from Moshi (below) |
| Sidebar follows | Terminal view (`view=term`) computes effective node `rz(state, URL node, tree-focused node)`: URL change prefers URL, tree focus change (`n !== treeFocus`) prefers tree, `iz` chooses. Sidebar `activeNodeId` uses effective node, **URL unchanged**; `_I` scrolls partially hidden active row to center (instant under Reduce Motion). Chat doesn't follow | Follow **route**: navigate to pane address (Agent session terminal / `pane:` terminal page), existing route-driven sidebar highlight/visible-row scrolling (`useGlide` in `Sidebar.tsx`), no new implementation |
| Sidebar click focuses herdr | Row `onClick`: `POST /gateway[/hosts/<host>]/v1/workspaces/focus?mux=…`, `{workspaceId, tabId?, paneId?, allowParentFallback:true}` (tmux `{session, window?, paneId?}`), fire-and-forget (failure false), navigation doesn't wait | After route change, **open Full view** (one per computer, below) sends existing WebSocket `herdr_focus {id, session_id}` → hub → node → herdr `pane.focus`, also doesn't wait |
| Prevent loops | State machine: click changes URL → `preferUrl`; resulting tree focus equals URL node, so `treeFocus` hasn't changed and page isn't pulled back. **No source distinction**: computer/other browser focus can pull terminal page too (no Moshi isolation) | Explicit source (`persona` requested / `client` this App full client recently used / `other`), hub tells each view ownership; follow own changes only, others small hint; page-local `FocusGuard` in `lib/herdr-focus.ts`. See "Loop prevention" |

### herdr 0.9.5 capabilities (measured in our temporary `persona-focus-test` session, `session stop` + `session delete` afterward)

- **`pane.focus {pane_id}`** (socket; CLI `herdr pane focus` only offers neighbor `--direction`): works on any pane (same tab, other tab, other space), focusing its whole space/tab/pane chain. Section 24's previous "no focus by pane id" is false for 0.9.5; older versions return `unknown variant`, falling back to `workspace.focus` + `tab.focus` (`FocusPane`).
- **Events**: subscribe `workspace.focused`, `tab.focused`, `pane.focused`; event names underscore (`workspace_focused`), id-only data `{workspace_id}`, `{tab_id, workspace_id}`, `{pane_id, workspace_id}`. **Each focus emits all three**, even unchanged space/tab (switching panes within tab); focusing same pane emits none. Events, snapshots and `events.subscribe` schema (`herdr api schema --json`) have **no client field**: herdr doesn't identify who changed it.
- **Snapshot** (`session.snapshot`): top-level `focused_workspace_id` / `focused_tab_id` / `focused_pane_id`, plus `focused` on each space/tab/pane.

### Design

**node** (`server/internal/node/focus.go`, herdr host implements `host.Focuser`):

- Separate `events.subscribe` connection for these three events (only one subscription per connection, separate from lifecycle). Wait 30ms on arrival (three-event burst), read snapshot, emit only changes: `herdr.focus.changed {workspace_id, tab_id, pane_id, session_id?, source, client_id?}`. First snapshot only baseline. `session_id` is pane's Agent session, absent for shell.
- **Source** (heuristic because herdr doesn't report it, priority order): ① requested this pane for a view within 3 seconds (`herdr.client.focus`) → `persona`, view client id; ② a local full client had **real keyboard/click input** within 1.5 seconds (bytes in `herdr.client.input` after removing SGR no-button mouse movement, `CSI I/O` focus, terminal replies for colors/kitty/DA1/size) → `client`, most recent id; ③ `other` (computer window, other tool).
  Limits: simultaneous computer/browser activity within 1.5 seconds attributes computer changes to browser; with two browser views, most recently used wins.
- **Request focus**: `herdr.client.focus {client_id, session_id}` (session or `pane:` address). Requests per view replace older ones (rapid sidebar clicks only need latest), execute serially. Pane must be host-listed (`terminalPane`), view still open on this node. Mark "requested by us" before `pane.focus`, remove marker on failure.

**hub** (`hub/herdrclient.go`):

- Browser → hub `herdr_focus {id, session_id}`: **`full` devices only**, owning connection only (`fullOf`); empty or >256-character `session_id` not forwarded. **Changes computer state** (session-wide focus also jumps computer window), no new HTTP route, `route_scopes.txt` unchanged; extension tokens cannot use WebSocket, `answer` cannot open view or send focus.
- Node → hub `herdr.focus.changed`: hub sends each computer view `herdr_focus {id, machine_id, workspace_id, tab_id, pane_id, session_id?, source, mine}`; `mine` means its client/request caused it. Unknown `source` becomes `other`. Feature `herdr_focus`.

**Web**:

- **One client per computer** (`terminal/full-registry.ts`). Previously each session page/retained terminal had its own `FullFeed` (herdr client), switching sessions closed/opened clients. Now `FullFeed` is shared by computer: `FullTerminal` mounts `acquireFeed(mid)`; foreground instance `claim`s (moves xterm DOM into its box, sends `herdr_resize`/`herdr_focus` if needed), calls `yield` on leaving (release after 1.2 seconds without a new claimant; Single pane switch releases immediately), destroy 1.5 seconds after last page unmount.
  Thus session → session and session ⇄ terminal pages (whole-page navigation) retain **the same xterm and screen**, no client restart/flicker; only `herdr_focus`.
- **Limits/retention**: four clients per computer (`fullMaxClients`) remains, but one browser page uses one per computer, independent of opened sessions. Last-two retained terminal policy adds no Full view clients (one active, other only holds position); Single pane still one stream each. Changing computers opens its client, releases previous after 1.2 seconds.
- **herdr → page** (`lib/herdr-focus.ts`, `decideFocus`): foreground connected view follows `source=client` and `mine` with **full-page navigation** (`replace`, no history pileup). Agent pane → session terminal (`terminalTarget`); unsupported session terminals and shells → `pane:` terminal page. Sidebar uses route highlight/visible scrolling.
  **External changes don't drag the page**: computer window (`other`), other browser client (`client`, not `mine`), other browser sidebar (`persona`, not mine), or background view only shows toolbar Focus moved (orange dot), followed on click.
- **Page → herdr**: route changes to same-computer session/pane, with Full view shown, send `herdr_focus` in `claim`. Sidebar/palette/terminal-tree all navigate identically. If remembered session view is Chat, no Full view or focus request.
  Old hub without `herdr_focus`: don't send, but retain client/screen across sessions anyway.

### Loop prevention

- **Our focus request comes back**: node marks `persona` + requesting view id; hub gives that view `mine=true` → `decideFocus` returns `echo`, no navigation. Page also remembers addresses sent within 3 seconds (`FocusGuard.wasSent`), treating them as echoes even if node lost marker on restart and `source` isn't `persona`.
- **Follow navigation doesn't request focus again**: `followTo` calls `FocusGuard.noteFollow(address)` before navigation; new page `claim` consumes `consumeFollow(address)` and only records "herdr is already here", without `herdr_focus` (one-use, 2-second validity).
- Already at address (`same`): no action; `mine` changes followed only when foreground and connected.

### Tests

- Go: `node/focus_test.go` (input activity, all source attribution, most recent client, mouse motion excluded, request/echo, replaced requests, reject missing view/pane, old-herdr fallback), `hub/herdrclient_test.go` (full-only, own view, bad parameters not forwarded, `mine` per view, other-computer node rejected), `-tags herdrlive` `TestLiveFocusSync`.
- Web: `lib/herdr-focus.test.ts` (follow decisions, echoes, guards, routes), `terminal/full-registry.test.ts` (one per computer, retained on page change, destroyed only after last leaves).
- End-to-end: `scripts/test/web_herdr_focus_e2e.py` (fake hub + browser, usage at script top); `TestLiveFocusSync` runs against a temporary session named by `PERSONA_LIVE_FULL_SESSION`. Their last runs are in `docs/archive/integrations/terminal-records.md`.

### Not implemented

- Exact client attribution: herdr doesn't provide the field, so heuristic; if client ids appear in events later, replace `focusSource` with exact attribution.
- Chat-view pages following herdr (Moshi also follows only in terminal view).
- When a tab has several panes but Persona session page shows one Agent, switching between them in herdr navigates pages (one page per Agent pane); non-Agent panes use terminal page.

## 29. Appearance: the web terminal's light / dark apart from the page's (web, #6260)

Both surfaces took their colors from the page (`terminalPalette` over `<html>`'s tokens), and Full view answered herdr's color questions with the page's scheme, so the page's theme decided which scheme herdr heard from the browser.
The herdr server is the one the computer's own herdr window uses too. iOS keeps its terminal's colors apart from the app's (Ink and Midnight always dark, Persona and Solarized follow the system; section 5); the web now has the light / dark part of that.

### Setting

- Terminal settings › **Appearance**: Match page (the default, no key stored) / Light / Dark, `persona.terminal.appearance`, kept in this browser (`web/src/lib/terminal-appearance.ts`). One setting for both surfaces.
- Single pane's gear menu has it with the other options. Full view's header has a gear with only this row: Full view is the default surface and the one herdr hears the answer from.
- The row is the menu's segmented control with the icons Settings uses for the same choices (app window, sun, moon): the three words do not fit beside the label in the 280 px menu. Each choice is named for screen readers and on hover, and the line under the label says the one chosen.

### Colors: the page's tokens of the terminal's scheme

- Match page reads `<html>`'s tokens, as before.
- Light / Dark: `[data-terminal-scheme="light"]` / `[data-terminal-scheme="dark"]` is in the selector lists of `web/src/styles.css`'s light and dark token blocks (the main pair and the pair with `--term-magenta` / `--term-cyan`), so an element with it has that scheme's values whatever the page's.
  A theme color adds its tokens on the same scope (`accentCSS` in `web/src/ui/look.ts`, `[data-accent] [data-terminal-scheme=…]`) and an extension theme adds its own above that (`scopedThemeCSS` in `web/src/ui/extension-theme.ts`, `:root[data-extension-theme] [data-terminal-scheme=…]`), the order they have on `<html>`. No palette of its own.
- The feeds read the palette and the find marks off a hidden element with the attribute (`terminal/colors.ts`): a custom property is read where it is declared, and the result does not wait for React to have rendered the attribute.
  The screen box (Single pane's viewport, Full view's) carries the attribute and `bg-page`, so its padding, the find marks of the rows the page draws and xterm's IME box are in the terminal's scheme; the header, the overlays and the key bar keep the page's.
- The attribute goes before `:root` / `.dark` in those selector lists. `web/page-tokens.ts` and the contrast tests find the blocks with a regular expression that ends at the brace, and it matches inside comments too: a comment quoting a selector and its brace is found first.

### What herdr is told (Full view)

- `CSI ? 996 n` → `CSI ? 997 ; 1|2 n` with the terminal's scheme; xterm answers `OSC 10;?` / `OSC 11;?` from its theme, which is the terminal's palette.
- With DEC 2031 on: a page switch under Match page sends OSC 10/11 and `CSI ? 997` as before; under Light or Dark it sends nothing, since the terminal did not change. Changing Appearance sends them when what herdr would hear changes (Match page on a light page → Light sends nothing).
- herdr keeps what each client reports and applies the **foreground (most recently active) client's** report to the panes and, with `[theme] auto_switch = true`, to its own theme. Read in herdr v0.9.3's source (its theme sync, and the headless server test `client_shell_host_theme_follows_foreground_client`), not measured.
  So with the computer's herdr window in a light terminal and Full view dark, herdr follows whichever client was used last; giving the web terminal the computer terminal's scheme stops that.

### Tests

- `cd web && npm test`: `lib/terminal-appearance.test.ts` (default, stored values, notifications), `terminal/colors.test.ts` (`styles.css` scopes every token the terminal reads; a dark terminal on a light page is Match page on a dark page, with a theme color and with an extension theme), `terminal/appearance.test.ts` (both feeds: palette; Full view's 996 answers and 2031 reports on page and setting changes), `terminal/TerminalOptions.test.tsx` (the row), `terminal/FullTerminal.test.tsx` (Full view's gear: only Appearance).

## 30. A subscription nobody answers: the wait is bounded (iOS and web, #6327)

Open Terminal Here on the iPhone sat on **Taking over…** with a spinner for good. The app never sent `terminal_subscribe`: it allowed streams and keys only for a session whose row says it has a terminal (`canTerminal`), and a `pane:` address (section 19) has no row. `AppModel.canUseTerminal` now lets a `pane:` address through for the subscription, the keys, the wheel, clicks and the mouse. `keys()` over HTTP stays session-only, as the node's `session.keys` does. The mock UI tests had missed it because they run without `MOCK_TERMINAL_STREAM`, where the feed polls `GET …/screen` and never subscribes.

The same page could also wait forever on a subscription the hub never answers, for example a takeover whose `terminal.watch` went with a node connection that a deploy closed. Both feeds (`TerminalFeed.swift`, `web/src/views/session/terminal/feed.ts`) now bound that wait:

- **What counts as an answer**: a subscription from a whole frame is answered by its first frame. One that asks to drive needs the hub's `terminal_control` too, together with a frame or the screen it continues. A subscription that continues the frames the page already has, and only watches, is not timed: an idle pane sends nothing.
- **From 4 seconds** without a first screen, the link status says **No terminal yet · Waiting for the computer…** with Retry, as the web already did (`TerminalLinkStatus` counts from `waitingSince` until a screen came).
- **At 10 seconds** (`answerLimit`, `ANSWER_LIMIT_MS`) the feed unsubscribes at the hub and fails with a reason: **<computer> is offline** when the hub lists it offline, else **<computer> isn't answering**. The spinner gives way to the reason, and the backoff (1, 2, 4, 8, 15 s) subscribes again from a whole frame. A hub error for an offline computer is shown in those words too, never the hub's raw text, which can name the machine by id.
- **Retry** while a subscription is still unanswered unsubscribes first. Otherwise the hub would treat it as the same subscription again and start no new watch (`terminalSubscribe`: same device, same size).
- **The computer comes back online** (the `machines` push): the feed subscribes again, and takes the terminal over, at once rather than at the backoff's turn.
- **The size chip** (iOS) and the size label (web) say **Taking over…** between tries: the feed still takes the terminal over, and the next try asks again. Before, a failed try set it back to off, and the chip showed Wrap (the web: View only), the controls of a mirror that had given up. Only a session that isn't running, or a node that can't stream (the feed reads the screen instead), goes back to watching. On iOS the chip also goes back to Taking over… while the hub link is down, as the web's does: the hub no longer knows who drives.

Hub: when a computer's connection ends (`connectionEnded` → `terminalsEnded`), a `terminal.watch` still on its way to that connection is cancelled (`termRelay.life`). Before, it held the session's call lock until its 20-second deadline, so the next takeover, on the node's new connection, waited behind it. A node's own `terminal.end` does not cancel anything: watches to a live connection stay one at a time.

### Tests

- Hub: `terminal_reconnect_test.go`. The node's connection closes with the takeover's watch on its way: the app is told at once, and subscribing again takes over on the new connection. The hub hears of the reconnect before the old call fails: the next takeover goes through within 3 seconds, not after 20.
- iOS: `TerminalTakeoverTests` (a `pane:` terminal takes over and takes keys; the 10-second limit, its reason and the fresh subscription; Retry unsubscribes first; back online subscribes at once). `TerminalTakeoverHangTests` is the UI flow with screenshots, against the mock's `/mock/terminal_node?state=stalled|gone|back`.
- Web: `terminal/feed.test.ts` (the same three cases).

## 31. Orca terminals: scrolling up, and a quicker plain view (#17048)

Orca has no terminal stream Persona can use on its local socket, so an Orca terminal is the plain view: the apps read
`GET …/screen` themselves. Two things were missing next to herdr: scrolling up found nothing above the screen (the
iPhone, reading fewer lines than it asked for, said **— Beginning of output —** at once), and the view changed once a
second.

### What is above the screen

Orca's screen read (`terminal.read {screen:true}`) is the screen alone, so the host's "recent" read is the screen too. Orca
keeps the output apart from it, in two forms (measured on Orca 1.4.277 against an isolated runtime):

| Read | What it is | Kept |
| --- | --- | --- |
| `terminal.read {terminal, limit}` (no screen, no cursor) | The output tail: the newest lines, escapes stripped, rows a program redrew in place as they ended (a spinner shows once, its last state), the line being written last. For a program on the alternate screen Orca answers with the screen (`source: "screen"`) | 2000 lines and 256 KiB; one read sends at most 32 KiB, the newest (`limited`) |
| `terminal.read {terminal, cursor, limit}` | The log: every completed line from the cursor on, also each redraw of a program's live rows (an agent's spinner and input box, again and again). `oldestCursor` / `latestCursor` say what is kept | 2000 lines and 256 KiB |

So the tail is the scrollback (`host.Scrollbacker`, `agentexec/termhost/orcahost/scrollback.go`). When one read sends less than Orca
keeps, the log reaches further back only where it agrees with the tail line for line (plain output: a build, a shell);
a log of redraws is never shown. The node puts the screen below that output (`aboveScreen` in `node/panescreen.go`: the
output is cut where the screen's rows start, passing over blank lines the screen read leaves out) and pages it as it
pages herdr's scrollback: `session.screen.before` by anchor, and `session.screen` with `source=recent`. The node's own
checks of a pane (dialogs, readiness, exits) keep reading the screen: the log and the tail can hold rows the pane no
longer shows.

Where the kept output begins is said, not guessed: `screen/before` answers `dropped: true` when the page reached the
oldest line kept and Orca let older output go (or holds it only as a log that does not line up), and the web's top line
says **— Older output isn't kept —**; without `dropped` it says **— Beginning of output —**, which is then true. A node
that predates `dropped` sends `at_limit` alone, worded as herdr's ~1000-line cap; `at_limit` is set with `dropped` for
apps that know only it. Orca reads no output by cursor before the version that added it (no cursors in the answer): the
tail alone is shown then. A program on the alternate screen (vim, a full-screen agent) has nothing above its screen, as
under herdr.

### A quicker plain view

`GET …/screen` answers `refresh_ms` for a host whose screen read is cheap (`host.QuickScreen`; Orca: 250, one request
on its local socket that Orca answers from its own emulator's state). The web (`pollDelay` in `web/src/lib/terminal.ts`)
reads at that pace while the screen changes and for 3 seconds after, then once a second again; a hidden page reads once a
second. An idle terminal costs what it did; keys still read again at once. The size label's hint says the screen is read
several times a second while it changes.

Measured on an isolated Orca 1.4.277 runtime on Linux, reading one terminal through the node's `session.screen` path for
60 s at each pace: Orca's server and terminal-daemon processes, and the node side (in the same process as the reads),
as a share of one core.

| Terminal | Pace | Orca CPU | Node CPU |
| --- | --- | --- | --- |
| Busy (a 4-row live region redrawn ten times a second, a line printed each second) | No reads | 1.67 % (its own output handling) | — |
| Busy | Once a second (before) | 1.98 % | 0.06 % |
| Busy | Four times a second (now, while it changes) | 2.03 % | 0.31 % |
| Idle shell | Once a second | 0.22 % | 0.07 % |
| Idle shell | Four times a second | 0.65 % | 0.33 % |

A read costs Orca about a millisecond and the node under one. The quicker pace is used only while the screen changes
and for 3 seconds after, so an idle terminal stays on the once-a-second row; while it changes, a watching page costs
under 1 % of one core more (Orca and the node together). Each read is also one request through the hub, as before.

### Tests

- Node: `hostorca_scrollback_test.go` (a short shell paged to where its output began; a long build log reaching back
  through the log to the oldest kept line, `dropped`; a log of redraws left out, also on an Orca without cursor reads;
  the alternate screen as before; `refresh_ms` for Orca and not herdr; where the screen begins in the output). The fake
  runtime (`orcarttest`) answers tail and cursor reads as Orca 1.4.277 does, its 32 KiB cut included.
- `orcart`: `TestReadTailAndLog`. Web: `lib/terminal.test.ts` ("history anchor", "poll pace").

## 32. Orca terminals at the phone's size (#19324)

On herdr, taking control of a terminal from the phone gives its programs the phone's grid (section 11). Orca streams
nothing over its local socket (section 31), so an Orca terminal was only read at the computer's size: a 120-column
screen arrived shrunk or wrapped. Orca's local socket does have the sizing its own phone app uses, as plain requests
(checked on isolated Orca 1.4.277 and 1.4.284 runtimes):

| Request | What it does |
| --- | --- |
| `terminal.resizeForClient {terminal, mode: "mobile-fit", cols, rows, clientId}` | The terminal takes `cols × rows` (Orca keeps 20–1024 × 8–500) for that client; Orca's window shows it as phone-fitted. The answer has the size given and `previousCols` / `previousRows` (the computer's size for a first fit, the last fit's for a fit over a fit). |
| `terminal.resizeForClient {terminal, mode: "restore", clientId}` | The size from before the first fit comes back. Refused with `no_active_override` when no fit is on the terminal (it was taken back, never made), `not_override_owner` when another client's is, `no_connected_pty` when the terminal has no process. |
| `terminal.restoreFit {terminal}` | What the person at the computer does (Orca's restore): any fit goes, the computer's size comes back. A later `restore` answers `no_active_override`. |
| `terminal.getDisplayMode {terminal}` | `{mode, isPhoneFitted}`: a desktop Orca's `auto` turns `desktop` after its restore (a headless Orca is `desktop` throughout); `isPhoneFitted` is Orca's own phone app (its streaming viewers), never a socket client's fit. |
| `terminal.getAutoRestoreFit {}` | Orca's own setting for giving a fit back after its phone app leaves (`ms`, or `null`: off). Persona only reads it: it applies to Orca's phone app and paired devices, never to a fit made over the socket (checked on 1.4.284 with it at 5 s: a socket fit stayed). |

### What has control

The same action as on herdr: an app that drives the terminal (`terminal_subscribe` with `control`) and says it can
drive one by reading its screen (`fit: true`, feature `terminal_fit`). Android says so, and the web on a touch device
(`(pointer: coarse)`, #19343, "The web" below); a desktop browser does not, and keeps the computer's size (the fit is
Orca's phone mode), and iOS follows in #17056. Watching without control keeps the computer's size.

### The web (#19343)

The terminal panel (`web/src/views/session/terminal/feed.ts`) types into any terminal it reads by screen (an Orca
terminal, or a node or herdr too old to stream), as Android and iOS do: what xterm and the key bar make goes through
`POST …/keys` as text and key names (`web/src/lib/terminal-keys.ts`: the bytes turned back into the names `encodeKey`
makes bytes of, ESC before a character read as alt, reports no key stands for left out). One request is on its way at
a time; what is typed meanwhile rides in the next (text first, then keys; a backspace takes back text not sent yet,
Android's `KeyBatcher`), and the screen is read again as soon as one is through, at the node's quicker pace for a while.
A request the hub refuses (the node's typing gate: a shell in front of an Orca terminal takes no typed text) drops what
waits behind it and says so in a toast with the hub's words. A pane address has no session, so it takes no `/keys`
and is never fitted.

The panel's **Control (type)** / **Watch** switch decides whether keys go in, as for a stream. On a touch device, a hub
with `terminal_fit` and `terminal_control`, every control subscription says `fit: true` (a node that streams the
terminal pays no attention); `fitted` gives the switch the phone's grid in its hint (`data-grid`), the screen is read
at that size, and xterm keeps it while the panel changes size (the panel scrolls over it: one fit per drive). Like
driving a stream, a fitted terminal reads no history above its screen. `taken`
(someone at the computer took it back, Orca's phone app, another device) shows the hub's words with **Take control**,
which asks for the fit again (with `takeover`); nothing fits it again on its own. `busy` (Orca's phone app has it)
asks first, as for a herdr terminal, in words about a phone app holding it once the terminal is read by screen (the
words name no engine). A fit nobody answers within ten seconds is given up at the hub and asked again at the backoff's
turn, as a stream's subscription is.
The size goes back on **Watch** (a subscription without `control`), on leaving the panel (`terminal_unsubscribe`), on
`pagehide` (the page closing or going into the back-forward cache; `pageshow` from it, and a new connection's `hello`,
ask for the fit again) and when the socket closes. A desktop browser reads the screen at the panel's width and types
at the computer's size.

### Route

```
App ──terminal_subscribe {control:{cols,rows}, fit:true}──▶ hub ──terminal.watch {control:{cols,rows,fit:true}}──▶ node ──resizeForClient mobile-fit──▶ Orca
App ◀──terminal_control {state:"fitted", cols, rows}────── hub ◀──{cols, rows, control:true, fitted:true}──────── node
other apps ◀──terminal {unsupported:true}: read the screen
```

- No frames come. The driving app reads the screen (`GET …/screen`, at Orca's quick pace while it changes, section
  31) at its own size, and types through `POST …/keys` as before: the typing gate stays Orca's (`docs/integrations/orca.md`,
  Mapping, "Type without Enter"), so a plain shell still takes no typed text from the phone.
- One fit per terminal per drive. A later size from the app (the keyboard, a rotation) is not fitted: a terminal the
  person at the computer took back is never fitted against them by a resize. Another device taking control is a drive
  of its own (fitted to it, with no size given back in between, as herdr's handover).
- An app that does not say `fit` (a desktop browser's panel, which asks for control by default) asking for a terminal
  fitted to a phone cannot take it: it reads the screen at the phone's size, and the phone keeps it.
- Orca's own phone app having the terminal (`isPhoneFitted`) is `attach_busy`: the app asks before it takes it over
  (`takeover`), as for a herdr terminal another client holds.
- The fit is made under Persona's client id (`persona`), the same on every run, so the node that restarts can give back
  what an earlier run fitted.

### Release

The node gives the size back (`restore`) on every way the drive ends: the app lets go or leaves the page, goes to the
background or is killed (`terminal_unsubscribe`, the connection closing, the hub's ping), a watch without control
replaces it, the hub's connection to the node ends (a hub or node restart), the lease runs out (no `terminal.keepalive`
for 75 s), the engine set changes, the terminal closes. `restore` answering that nothing of Persona's is on the
terminal counts as given back.

- **Taken back at the computer** (Orca's restore, its window laying the terminal out again): every 2 s the drive checks
  the window size of the terminal's tty (the shell's, from `terminal.inspectProcess`), and on a desktop Orca its display
  mode turning `desktop`. The drive then ends as `taken` (`terminal.end` `taken_back`: "Someone at the computer took
  this terminal back" in the app; Orca's phone app fitting it ends it as taken by another program) and is not fitted
  again until someone takes control again.
- **Never left at the phone's size**: before the fit, the node writes it to `terminal-fits.json` in its directory
  (there only while a fit is), and drops it once given back. A node killed before it gave one back finds it when it
  starts again and gives it back first, through Orca even when the machine's engine set no longer holds it; a record
  Orca cannot be asked about yet (not running) is tried again every minute and dropped after a day. A record that cannot
  be written means no fit is made.
- One limit: Orca keeps fits in memory. An Orca restarted while a terminal is fitted has no fit to give back
  (`no_active_override`), and its terminal daemon may keep the phone's size until Orca's window lays the terminal out
  again.
- An Orca without `terminal.resizeForClient` (`method_not_found`) keeps the plain view, and the host stops offering it
  for that runtime.

### Tests

- Node (`terminal_fit_test.go`, the fake runtime checking every request against Orca's schema): the fit and its record,
  unwatch, a watch without control, the connection ending, the lease, keepalives holding it, taken back by size and by
  display mode, the terminal closing, an engine switch, an Orca without the method, an app that does not say `fit`,
  Orca's phone app (busy, takeover), the handover, a record an earlier run left (also without Orca in the engine set),
  Orca down during the sweep, no record no fit.
- Hub (`terminal_fit_test.go`): fitted for the driver and plain for the others, keepalive kept, the driver leaving, the
  last app leaving, no fit without `fit`, an app that cannot drive it kept off it, taken back, the next device, busy and
  takeover.
- `orcart`: `TestFitAndUnfit`, `TestAutoRestoreFitIsRead`, `TestFitOnAnOlderOrca`. `orcaiso`:
  `TestOrcaIsolatedFitAndGiveBack` (the tty's size follows the fit and comes back; Orca's restore noticed).
- Android: `TerminalFitTest`, `TerminalFitShotsTest`, `HubTerminalTransportTest`, `RealtimeContractTest`.
- Web: `web/src/lib/terminal-keys.test.ts` (bytes to key names, every key bar key back to its name, the batching),
  `web/src/views/session/terminal/feed-screen.test.ts` (typing through `/keys` on a desktop and a touch device, one
  request at a time, a refusal, Watch, a pane address; the fit asked only on touch with `terminal_fit`, read at the size
  given, Watch / Control, `pagehide` / `pageshow`, a new connection, taken back, Orca's phone app, an unanswered fit),
  and the browser check `web/e2e/orca-terminal-typing.mjs` (390 and 1440 wide, light and dark).

## 33. Same-machine terminal output (Phase 2A, Step 1)

This Core protocol serves terminal viewers running on the computer that hosts the pane. The Hub enables
`terminal_local_output` and `terminal_replay` by default. For emergency rollback, start the Hub with
`PERSONA_TERMINAL_LOCAL_OUTPUT=0` or `PERSONA_TERMINAL_LOCAL_OUTPUT=false` (case-insensitive) to disable both.
The Desktop/Web **Settings → Labs → Faster local terminal output** toggle remains off by default.
The Node and Hub keep the existing WebSocket path for viewers. A Manager has to advertise support and a Node must
acknowledge the optional `output_watch_id` on `terminal.watch` with `local_output: true`. Mixed-version connections
keep the normal stream when either announcement is missing. A fitted terminal has no local frame stream.

1. Keep the normal `terminal_subscribe` on the Hub WebSocket. Get the local Node's machine ID from `ping`.
2. After terminal streaming starts, open `terminal.output.open` on the owner-only Node socket with a fresh nonce. After `pending: true`, send
   `terminal_output_auth` on the same WebSocket with the subscribed IDs, the local machine ID and the nonce.
3. The Hub checks full permission, exact subscription, machine aliases, the current relay and Node generation.
   It sends the one-time proof through `devices.terminal_output` and `terminal.output.grant`. The socket returns
   the proof and canonical machine ID. Compare the machine ID and the Hub's commitment before using local frames.
4. The Hub renews the socket every 5 seconds through `terminal.output.lease`. The Node expires it after 15 seconds
   without renewal. Unsubscribe, loss of permission, a replaced watch, disconnection or hot upgrade actively
   closes the stream. Reconnecting uses a fresh nonce and the ordinary Hub subscription.

Observe and control use the same Node frame publisher. The frame gate coalesces host output and the Node assigns
the epoch and sequence and scrubs the frame before sharing it. Local output has the same grid and VT bytes as the
Hub's relay for the same frame. Each local viewer can have up to 64 frames or 1 MiB outstanding, whichever fills
first. An individual encoded frame is limited to 256 KiB for the local socket. A blocked viewer or oversized
frame closes the local stream and the Hub keeps receiving frames.

Use the Hub's `terminal_replay` on the active subscription to get an ordered suffix (`caught_up`) or a full frame
and its deltas (`full_rebuild`). Both include the end sequence of that snapshot. `watch_gone` means the caller
should use ordinary subscription recovery. The Hub remains responsible for input, resize, takeover and watch
recovery. See [the terminal wire protocol](../protocol/protocol.md#local-terminal-output) for the full message
shapes.
