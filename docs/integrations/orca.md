# Orca: how the node drives it

Audience: maintainers and contributors working on the Orca engine. What a user sees with Orca is in
[engines.md](engines.md) ("Capabilities by engine", "When Orca is not running", "Refusals in the reader's language");
this page is how the node gets there: the connection, how Orca's terminals map onto Persona's sessions, what was
found checking Orca, the cautions, Orca's own chats and the registered bot endpoints. The open decisions and the
streaming transport, a no-go for now, are in [plan-orca-support.md](../plans/plan-orca-support.md). Code: client
`server/internal/orcart`, host `server/internal/node/hostorca*.go`, chat bridge `server/internal/node/orcabridge*.go`, fake
runtime `server/internal/orcart/orcarttest`.

## Orca source

First built against Orca 1.4.245's source; checked since against 1.4.277, on 2026-11-30 against 1.4.284, and on
2026-12-25 against 1.4.322 (their runtime bundles and isolated headless runtimes, "Cautions" below; what changed is in
[plan-orca-support.md](../plans/plan-orca-support.md), "Orca 1.4.322 re-check (2026-12-25)" and "Orca 1.4.284 re-check
(2026-11-30)").

### Connection

- Read `~/Library/Application Support/orca/orca-runtime.json` (0600): Unix socket path and `authToken` (Windows Orca writes `named-pipe` transport,
  `\\.\pipe\orca-<pid>-…`, not `unix`; see [windows.md](../operations/windows.md), "Orca"). Orca changes tokens on every launch;
  reread on connection failure or `unauthorized`. When Orca is not running, the file is absent and the host reports unavailable.
- Protocol: one JSON per line, request `{id, authToken, method, params}`, response `{id, ok, result | error}`. Slow calls may first send `{"_keepalive":true}`; skip it.
- Any process running as the same user can connect, without `ORCA_*` environment variables, including nodes started over ssh or kept running by launchd.
- This socket protocol has no public documentation, only an internal version (`RUNTIME_PROTOCOL_VERSION`, currently 3). Check capabilities with `status.get` at startup; disable if incompatible.
  Connect directly to the socket, not a new `orca` CLI process each time (starting a Node process every second while polling is too heavy).

### Terminals

Orca is an engine of its own (engine name `orca`, display name "Orca"), alone or in a host set beside herdr and the others
([engines.md](engines.md), "Host sets"). Its terminals were the first phase (2026-11-01); everything after built on them.

- **Pane ID**: Orca pane key `<tabId>:<leafId>` (`worktree.ps` reports Agents by it; terminal process `ORCA_PANE_KEY` also contains it), stored as
  `orca:<tabId>:<leafId>`. The host resolves handles required by `terminal.*` (`term_<uuid>`) by pane key from the latest `terminal.list`.
  On expired handles (`terminal_handle_stale`), relist: reads follow normally; writes (send, keys, close) retry only if it is still the same terminal process (`incarnationId` unchanged).
  If the process changed, reject without input. Reads, writes, and closes all carry `expectedIncarnationId`; Orca rejects a handle whose process changed, preventing writes to its replacement.
- **Connection**: open a connection per call (the socket supports multiple requests per connection, but we do not need that). Before the first call and after Orca changes runtime (`runtimeId` changes), call
  `status.get`: `runtimeProtocolVersion` below 3 or `minCompatibleRuntimeClientVersion` above 3 is incompatible, all calls error,
  and `node.info` marks Orca unavailable with a `note`. Missing metadata, no local transport for the platform (macOS / Linux `unix`; Windows `named-pipe`, then `unix`), or missing/refused socket / pipe means "not running" (`host.ErrNotRunning`):
  immediately answer "No terminal", with no logs if never connected. On connection failure or `unauthorized`, reread metadata and retry once (restart changes socket and token).
  If reply `_meta.runtimeId` differs from metadata, reread next time. Orca responds to unreadable requests (bad JSON, too large) with ID `unknown`; treat as rejection of this request.
  Metadata lookup: if `$ORCA_USER_DATA_PATH` is set, use only that. Otherwise check two locations and read the most recently written when both exist (an old runtime may leave a stale file):
  desktop app directory (macOS `~/Library/Application Support/orca/`, Windows `%APPDATA%\orca\`, Linux `$XDG_CONFIG_HOME/orca/`),
  and orcad directory (remote runtime started here over SSH by Orca on another computer, platform-independent: `$ORCA_USER_DATA`, otherwise `$XDG_DATA_HOME/Orca`, otherwise `~/.orca`;
  Orca 1.4.246's orcad, #2070). If unreadable, rediscover next call so Orca can start after node.
- **Timeouts**: `terminal.list`, `worktree.ps` 3 seconds (each refresh); `status.get`, `terminal.read`, `terminal.agentStatus` 5 seconds; `terminal.send` 30 seconds
  (Agent prompts use Orca-side long polling with keepalives); `terminal.close` 10 seconds.
- **No push**: does not implement `Watcher`. Orca machines have no event stream; node polls a snapshot every second, not the slow 10-second snapshot used with herdr event streams.
  Keep it lightweight: normally omit layouts in `terminal.list` (`includeVisualLayouts:false`; Orca says this is expensive), requesting them only when the terminal set or a worktree's `topologyRevisions` changes,
  or after 30 seconds. Pass the previous `afterSnapshotId` to `worktree.ps`, which returns only `unchanged` if unchanged. Scan processes at most every 1.5 seconds,
  in two steps (`ps -o pid=,stat=,etime=,args=` to find Claude Code, Codex, TRAE CLI, omp and the Antigravity CLI (`agy`), then `ps -E` only for them; Linux reads `/proc`). `Agents` after a failed snapshot reuses that attempt's result.
  Local measurement: about 0.2 seconds per refresh (10 terminals).

### Mapping

| Persona requirement | Orca implementation | Status |
| --- | --- | --- |
| List panes | `terminal.list {includeVisualLayouts, includePreview:false}` (layouts requested only under the "No push" rules above): local only (`executionHostId` is `local`; terminals on SSH targets have no node there to manage them), excluding `orphaned` ones except a terminal this host created (#5547, "New sessions" below) | ✅ |
| Identify Agents | Requires a **foreground** Claude Code, Codex, native TRAE CLI, omp or Antigravity CLI (`agy`) process (TRAE CLI and agy on Linux and macOS; `agentOfCmdWithAgy` in `node/agentexec/termhost/orca/proc.go`, `agentOfCmd` in `node/hostorca_procs.go` on Windows) in the pane (`ORCA_PANE_KEY` matches the pane key; fall back to `ORCA_AGENT_PANE`): not suspended (`ps` stat does not start with `T`), in the terminal foreground process group (stat contains `+`; Linux compares pgrp and tpgid in `/proc/<pid>/stat`), without `HERDR_PANE_ID` / `HC_TERMINAL_ID` (claude in herdr / herdr-core nested inside Orca inherits the outer `ORCA_PANE_KEY` but belongs to its own host). Orca's `agentIdentity` and Agent rows can remain after exit, so neither alone suffices. Only if process scanning fails does listing fall back to both `agentIdentity` and a matching Agent row with `hasLivePty` (all writes then reject) | ✅ |
| State | Agent row for this pane key in `worktree.ps` (matching type, `updatedAt` no earlier than 2 seconds before process start, or it may belong to the previous Agent): prefer `mainAgent.state` (main Agent's own state; row `state` includes children, remaining working if the main turn ended but background children run). Keep working / blocked / done, map waiting to blocked. Without a usable row, ask `terminal.agentStatus` (3-second cache): working unchanged, permission → blocked, idle → done; null `status` → unknown. An `agy` pane always takes this path: Orca (1.4.277 and later) names agy `antigravity` in its identity and rows, which Persona does not read; a signed-out agy's sign-in screen reads as permission, so its pane is blocked and a message is refused as `dialog_open` with nothing typed (checked live on Linux, `TestOrcaIsolatedAgy`, #16531) | ✅ Polling |
| Map pane to session | Foreground claude pid for the pane → `sessions/<pid>.json` (shared "process identifies session" path). An `agy` pane's conversation comes from Persona's agy hooks (`ORCA_PANE_KEY`) or, on Linux, from the `presence/<conversation>.lock` its foreground process holds open, as for a classic herdr pane (#16531, [engines.md](../integrations/engines.md), "Capabilities by engine"; checked live on Linux against Orca 1.4.277 and 1.4.284 with a real agy, `TestOrcaIsolatedAgy`). macOS uses two `ps` calls (above), Linux reads `/proc`, Windows reads process PEB ([windows.md](../operations/windows.md), "Orca"). Extract only `ORCA_PANE_KEY` / `ORCA_AGENT_PANE` and the two nested-host exclusion variables; never retain, log, or send environments to hub (they also contain Orca's hook token) | ✅ |
| Spaces / slots | Space is worktree (`worktreeId`), named from branch (strip `refs/heads/`), falling back to path basename; a folder workspace has the name it has in Orca ("Names" below); ordered by `worktree.ps` (Orca sidebar order); a worktree on an SSH target (`hostId` not `local`) is no space of this computer's, in the layout or the workspace catalog (#17050). Slots are tabs in `visualLayouts`, in layout-tree reading order (`first`, then `second` for splits), named by tab title or index if empty | ✅ |
| Pinned worktrees (#19323) | `worktree.ps` rows carry `isPinned`, which Orca's own Pin sets (`worktree.set {isPinned}`). Orca keeps no pin time: `worktree.ps` lists its pinned worktrees first, then by what needs attention and recent activity. The workspace catalog marks a pinned local worktree (an SSH target's is no space of this computer's, #17050) and numbers it in `pin_order`, in the order `worktree.ps` gives it, beside the computer's other native pins (`node/workspace/catalog_pins.go` `RankNativePins`; `docs/protocol/protocol.md`, "Workspace catalog lineage (#1399)"). A missing field (an older Orca) means unpinned. Read only: Persona never calls `worktree.set` for a pin. The Agents workspace tree shows them first with the pin mark, their repositories ahead of unpinned ones, as Paseo's pinned workspaces (`docs/integrations/paseo.md`, "Pinned workspaces"); unpinning in Orca shows at the next catalog refresh, and the catalog snapshot keeps the pins while the computer is unreachable | ✅ |
| Coordinator and workers | `worktree.ps` puts on each agent row Orca's orchestration dispatched the pane of the coordinator that dispatched it (`parentPaneKey`; Orca 1.4.277 and 1.4.284, null on any other agent's row, absent from older runtimes). The node takes it only from a row that is the pane's current agent's (the "State" rule above), maps a coordinator this host made and Orca re-keyed back to the key it was made under (#5547), and carries it as the pane's parent (`host.Agent.ParentPaneID`). A worker reports to its coordinator, which reads its results; nobody reads its turns in Persona. So the session list lists it as the coordinator's **child** (#25242, `linkOrcaWorkers`, `server/internal/node/orcaworkers.go`): `is_subagent`, `agent_introduced`, and `parent_session_id` the session of the nearest listed pane above it, or, when the pane Orca names is an Orca chat's (`structured-agent-session-<id>:…`: a chat coordinates most runs), that chat's Persona session, from the bridge's map of the chats it lists. The managers fold it into the coordinator's chat as a child card, a worker's worker into the same chat (`docs/protocol/protocol.md` "Session hierarchy"): the coordinator's row shows it working, its unseen result is not the coordinator's Unread, and its finished turn is not pushed. A worker waiting for the user (blocked, or a pending card) is a row of its own while it waits and names its coordinator in `asking_parent_session_id` (#4494), so its question is never hidden. A coordinator this node does not list (another computer's, a closed chat, an exited agent) makes the worker an orphan subagent, which the Agents list leaves out. A loop links nothing, and a row an earlier agent in the pane left is no worker. Orca presents a finished dispatch for 30 minutes after it completed (1.4.284) and has been seen to report null for a worker it kept after recreating its terminal handles, and a closed worker is listed from its transcript or runtime: the worker is then told by its first prompt, Orca's dispatch preamble ("You are working inside Orca, a multi-agent IDE. You are a dispatched worker.", which names the coordinator's Orca session id), which the node reads off a Claude or Codex transcript and the Antigravity runtime off its conversation (`integrations/antigravity`, `isOrcaWorkerHead`). A fork the user branched off a worker (its records name `forkedFrom`) is the user's own conversation and no worker. Until #25242 a worker was a side session (`parent_agent_id`, #4575) that kept its own unread and finished push, and was a row of its own under an Orca chat or once Orca stopped naming its coordinator, Unread for good | ✅ |
| Read screen | `terminal.read {terminal, screen:true}`: plain text, current screen only; rejoin soft wraps using `tailRows[].wrapped`; error on `source: screen-unavailable`. Host declares `host.PlainScreen`. The host's `recent` read also returns only the current screen, which the node's own checks read; what a client shows above the screen (`session.screen.before`, `session.screen` `recent`) comes from Orca's output tail and, where it agrees, its log by cursor (`host.Scrollbacker`, #17048, [terminal.md](../integrations/terminal.md) "31. Orca terminals: scrolling up, and a quicker plain view (#17048)"); the screen read is cheap, so a page polling it may read it four times a second while it changes (`host.QuickScreen`). Orca 1.4.277 lifts the text of an Agent's input box out of the rows into `draft`, leaving the prompt row as its bare glyph (`❯`, `›`): the read puts it back in that row (`orcart.Screen.Text`), or the node would take every box for empty and type `/effort` into a draft. The draft has no colors either: checked live on an isolated runtime with Claude Code 2.1.331, a typed draft and Claude's grey suggestion come back alike (Orca's own emulator knows which cells are dim, but no method on the local socket says so, 1.4.284 included), so before a message or one of Persona's slash commands goes into a box that shows text the node probes it ("The box probe (#17042)" below) | ✅ Plain text, scrollback |
| Send message | Do not use Orca's `agentPrompt`: it bracket-pastes only to Agents it has "seen working". Newly launched claude receives raw text + `\r`, submitting a multiline message at its first newline (tested 2026-11-01). Rejections with `accepted:false` (`no-agent` / `permission`) require `requireAgentStatus:"sendable"`, which Orca always rejects alongside "text + Enter", so it is unusable here too. Follow herdr's `agent.prompt`: first verify a foreground Agent (process table has a recognized foreground Agent in the pane, not inside a host nested in it; `terminal.agentStatus` is asked too: permission status returns `dialog_open`, an error means not foreground; its `isRunningAgent` is not required since #5463, because Orca reports false while Claude Code has background tasks and still takes input; failed process scan means not foreground; refusals return `not_delivered` with no input and log the check that refused), then send bracketed paste ourselves: `terminal.send {text: ESC[200~ + text + ESC[201~}` (no `enter`; replace ESC in text with `<ESC>`, like Orca, to prevent premature paste termination). Wait 150 ms plus 10 ms per line, capped at 1 second; verify foreground Agent again, then send `\r` separately. Any failure after paste returns `delivered:unknown` (text may remain in input). Always pass `client: {id:"persona", type:"desktop"}` (`client.id` required; absent yields `invalid_argument`). Pre-send checks: dialogs, then text in Claude's input box is probed, since without colors a draft and Claude's grey suggestion read alike ("The box probe (#17042)" below, #19340): the suggestion lets the message in (the paste replaces it), a typed draft refuses it with `input_draft` and the draft's text (`clearable` when it fills one row of the box), left as it was, and Clear and Send (`clear_draft`) clears that exact draft and confirms the box free before the message goes in ("Clearing a draft (#19340)" below); a probe that cannot tell refuses it (`input_box_unclear`). An Orca that lists terminals without `incarnationId` is not probed: there only dialogs refuse a message. With no supported Agent in front but another program `terminal.inspectProcess` names (a CLI the scan does not know), `Prompt` answers `ErrNoAgent` and the node pastes the text and presses Enter itself while that program is still in front (send.go `typeable`, #17040); a shell in front stays refused | ✅ |
| Session not running | When a session is no longer an Agent pane (exited, suspended, backgrounded), herdr resumes it in a new pane before sending (herdr-core too, since #2532). A message to it is refused with no input on Orca: if its last pane still exists, `agent_not_in_front` (the Agent is not in front; it may be suspended); if gone and Orca cannot continue it, `not_running` ("…reopen it on the computer"). Previously this looked up a launcher and returned the confusing `unsupported: orca cannot do this`. A stopped Agent's Resume opens a new Orca terminal for Claude Code, and since #17044 for Codex, TRAE CLI and pi (`docs/integrations/engines.md`, "Capabilities by engine") | ✅ |
| After a reboot | Orca 1.4.277 keeps the tabs but lists none until a client opens one, then resumes the Agent with its own `claude --plugin-dir <agent view> --resume <id>` from what its Claude hooks reported; `terminal.create`'s `launchAgent` / `launchToken` / `launchConfig` are not used for that over the local socket (checked on an isolated runtime, #17038). So no resume command is given: the session is `interrupted` with Continue until the tab is opened, then `off_launcher` in it, and a switch back to its launcher restarts it there ([engines.md](../integrations/engines.md), "Orca after a reboot (#17038)") | ⚠️ Shown, not restored |
| Type without Enter | `terminal.send {text}` without `enter`: raw bytes, no paste, after the typing gate (`typeGate`, #17040): a foreground Agent from the scan (not permission: free-form dialog input needs it), or a program other than a shell `terminal.inspectProcess` names in front, or the owner's answer to a failed start's kept-tab question in a terminal this host opened under the same incarnation (`withStartTyping`). A shell in front of anything else, an unverifiable answer and an Orca without `inspectProcess` refuse with nothing typed. Orca does not declare `TextTyper` | ✅ |
| Special keys | Key names → xterm bytes: `enter` `\r`, `esc` `\x1b`, `shift+tab` `\x1b[Z`, `backspace` `\x7f`, `ctrl+<letter>` control characters, `ctrl+space` `\x00`, `alt+<character>` prefixed ESC. Modified arrows / Home / End / Insert / Delete / PageUp / PageDown / F1–F12 use xterm parameters (1 + shift 1 + alt 2 + ctrl 4, e.g. `alt+left` `\x1b[1;3D`, `ctrl+left` `\x1b[1;5D`). Send each key separately via `terminal.send`, 40 ms apart (cancel via caller ctx; concatenating `esc` with a following sequence can make an alt key). Reject unknown keys before sending any. Printable keys (letters, digits, space) pass the same typing gate as text; Enter, esc, arrows, ctrl+c do not (stuck panes must remain interruptible/closable) | ✅ |
| No input delivered | Foreground check fails; `terminal.send` returns `accepted:false` (permission → `dialog_open`, others → `not_delivered`); pre-write errors such as `terminal_handle_stale` (including incarnation mismatch), `terminal_not_writable`, `terminal_gone`, `terminal_exited`, `invalid_argument`, `runtime_busy`, `request_too_large` also return `not_delivered` (all `delivered:none`, safe to resend). Uncertain-write errors such as `runtime_error` remain errors | ✅ |
| Close | Like herdr, send ctrl+c (`\x03`) twice, then `terminal.close` (Orca closes the pane, or tab if it was the last pane). An already absent terminal counts as closed | ✅ |
| What runs in a terminal | `terminal.inspectProcess {terminal, expectedIncarnationId}` (`host.ForegroundNamer`, #17039): `foregroundProcess` names the program in front, `null` with `hasChildProcesses:false` is the shell itself (named from the evidence fence's `shellPid`); `idleShellProven` (1.4.277: shell in front, alone, no job behind it or stopped, no output since) is what the grace close needs. An answer whose `foregroundProcessEvidence.verdict` is not `live` (an incarnation that changed: `incarnation_mismatch`), or `childProcessEvidence:"unverifiable"`, says nothing. An Orca without the method (`method_not_found`) leaves the agent process scan, which names only a supported agent: anything else is "can't tell", which closes and types nothing. Orca 1.4.277's terminal daemon marks every answer on Windows unverifiable (`windows_ssh_foreground_unavailable`), so there nothing is closed or typed on its word | ✅ |
| Rename | `RenameSpace` sets a local worktree's display name (`worktree.set {displayName}`); `RenameSlot` renames the tab (`terminal.rename` on one of its terminals). On a runtime with no window the layout keeps the tab's first title (Orca 1.4.277, checked live): slot labels take the tab's custom name from `session.tabs.list` (the phone's tab model, which follows renames) whenever the layouts are read, once per worktree with tabs (a rename of the node's own has the next listing read them), and the guarded rename of an assistant-named tab (#15674) checks the name there; an Orca without it keeps the layouts' titles (#17043) | ✅ |
| Split, close tab | `host.Splitter`: `terminal.split {terminal, expectedIncarnationId, direction}` (`right` → `vertical`, `down` → `horizontal`); the local socket's split takes no folder (only its layout-addressed form does, which it refuses with `host_not_owned`), so a pane working outside the worktree root gets `cd <folder>` as the new shell's `command`. `host.SlotCloser`: `terminal.closeTab` on one of the tab's terminals. Neither holds `expectedIncarnationId` on 1.4.277, so the terminal is looked up afresh first. `method_not_found` → `unsupported`, nothing done, and the panes listing stops offering it for that runtime (#17043) | ✅ |
| Recognize hook pane | With no `HERDR_PANE_ID` or `HC_TERMINAL_ID`, `personad hook` reads `ORCA_PANE_KEY` (fallback `ORCA_AGENT_PANE`) and reports `orca:<tabId>:<leafId>`. node records these only on Orca-engine machines (herdr machines continue ignoring Orca panes). claude launched in Orca usually lacks Persona hooks (only Persona's own launches add them through `--settings`) | ✅ |
| New sessions, mode / thinking-effort changes | Implements `host.Launcher`; `terminal.create` supports creation in registered worktrees or their subdirectories and attempts to register unregistered Git repositories automatically. A directory in no worktree (`~/.persona`, say) gets its terminal in the worktree Orca is showing (`isActive`), else the first local one, and the start `cd`s there: Orca's UI does not adopt a terminal made in a worktree it is not showing, which about 2 s later becomes `orphaned` with its `tabId` / `leafId` rewritten to `pty:<worktreeId>@@…`, the same handle and incarnation (#5547). The node keeps the pane key creation gave, and the host finds a terminal it made (a start's, or the one Orca opens in a new worktree) by its handle and incarnation: one Orca orphaned and re-keyed stays listed under that key, its processes and agent row looked up under both keys, so the start's typing, readiness wait, tab rename and closing still reach it; one the user moved to another tab is listed where it is now. `Run` accepts an orphaned terminal only when it is that re-keyed one; a terminal whose handle changed is not ours (#972). A start whose pane is gone for 6 looks in a row (3 s) fails saying so. A start's terminal is created with the start environment as `terminal.create`'s `env` (`PERSONA_AGENT=1` and the startup switches, `host.EnvLauncher`; an Orca that refuses the field gets the create again without it, #17036). `terminal.create`'s `cwd` is not honoured for this create (Orca 1.4.277), so the start `cd`s through its launch grant, and New Terminal / Open Terminal Here for a folder asks for the terminal with `command: "cd <folder>"` and `startupCommandDelivery: "shell-ready"` (Orca types it into that new shell once it is ready; no launch grant for a user's shell). Mode and effort: the mode by shift+tab; effort, speed and the model by their slash commands once the input box is free, empty or showing only Claude's grey suggestion, which the box probe tells from a draft ("The box probe (#17042)" below; [engines.md](engines.md), "Capabilities by engine") | ✅ |
| Live terminal, colored screen reads | Only over paired encrypted WebSocket; hub falls back to screen reads ([plan-orca-support.md](../plans/plan-orca-support.md), "Streaming transport (#17048)": no-go until Orca adds a method) | ❌ |
| Takeover dimensions (the phone's size while it drives) | `host.Fitter` (#19324, `node/agentexec/termhost/orcahost/fit.go`, `node/agentexec/termhost/fitmgr.go`): an app that drives the terminal and can do so by reading its screen (`fit`) gets it fitted with `terminal.resizeForClient {mode: "mobile-fit", cols, rows, clientId: "persona"}` (looked up afresh: the call takes no incarnation fence), once per drive, and `{mode: "restore"}` on every way the drive ends, the fit recorded in the node's directory meanwhile so a restarted node gives it back. Taken back at the computer (`terminal.restoreFit`: the tty's size or a desktop Orca's display mode changes) ends the drive and is not fitted again; Orca's phone app having it (`terminal.getDisplayMode` `isPhoneFitted`) is `attach_busy`; `terminal.getAutoRestoreFit` is only read (it never applies to a socket fit). `method_not_found` keeps the plain view ([terminal.md](terminal.md), "32. Orca terminals at the phone's size") | ✅ Android, the web on a touch device (#19343; a desktop browser and iOS read at the computer's size) |
| Push changes | Not on the socket (all `*.subscribe` methods are streaming) | — |

### Project groups and exact worktree targets (#43704)

People using Agents on Web and Android can follow the project groups they set up in Orca. A catalog read joins
local `worktree.ps` rows to `projectGroup.list` through `repo.list` or, for a standalone folder, `folderWorkspace.list`.
Folder workspaces can share a synthetic repository ID, so the join uses each folder ID. The node follows group
parents in tab order, includes ancestors in the label and numbers projects by the host's order. These bulk reads
share 500 ms and stay out of the session polling loop. Incomplete or ambiguous metadata leaves a flat listing.
Reading the sidebar never writes back. The existing parent relationship still places a child under a workspace in another project.

For a standalone folder, a worktree's parent can appear only in `workspaceLineage`. The node joins it to a unique
local folder when the parent and child instances match. Renaming such a folder uses `folderWorkspace.update`
with `requireUniqueId` on runtimes with `folder-workspace.unique-id-mutation.v1`. The reply must identify that folder
and its new name. Keep the folder on disk. If a runtime omits the instance needed for a deletion preview, Persona
continues to refuse deletion.

Orca 1.4.323 can limit an ordinary listing to 200 workspaces. A clipped response with a usable total gets one full
read within the original timeout. An incomplete list cannot replace the snapshot or authorize cleanup via Git.
For rename, parent selection and removal, the node uses the local instance key when Orca supplies it. A runtime
without that key keeps the original ID selector. The preview still requires a verified instance and checkout.
If a running Orca cannot confirm its catalog, refresh it before removing a closed Agent's checkout.

`TestOrcaIsolatedGroupedWorktree` creates a group in a disposable profile, moves the project into it, and drives
creation, rename, lookup, removal with preview and branch retention through the node.

### Managing project groups (#43899)

For people using Agents on Web or Android, enable **Manage project groups** in the worktree actions under
**Settings › Interface layout**. Open the actions for an Orca worktree on the computer to organize.
Create a group at the top level or within another group, rename it, or move a project to a group or out of it.
Changing membership affects all of that project's checkouts. The regular picker and sidebar follow the next
inventory refresh. Empty groups are available in the manager even though they have no sidebar rows.

On demand, the node fetches the group, repository and standalone folder inventories. It serializes writes to
the host, checks the revision and exact IDs, makes one native call and verifies the receipt against a fresh read.
Orca 1.4.323 can remove descendant groups and standalone folder registrations when deleting a group. Persona
therefore offers deletion only for ordinary leaf groups without protected settings, hooks, linked directories,
standalone folders or hidden or unsupported members. Confirming deletion dissolves the group and ungroups
its visible Git projects. It leaves their repositories, files and worktrees in place. Use Orca itself for groups
with protected contents. Orca has no atomic conditional delete, so an independent desktop edit during the native
request can still race the node. Refresh after an uncertain result to see what Orca kept.

The operation is documented in [protocol.md](../protocol/protocol.md), "Managing workspace project groups (#43899)".
`TestOrcaIsolatedProjectGroupLifecycle` exercises empty and nested groups in a disposable Orca profile.

### Findings

- **When state rows disappear**: after an Agent exits, Orca removes its row from `worktree.ps` (retaining only recovery rows, which `worktree.ps` does not list). But `agentIdentity`
  and row removal need not synchronize with the process, so Agent identification is process-based.
- **A start does not take Orca's word alone** (#10588): a start once failed as a Claude stall in a tab Orca named claude in, where only empty prompts
  showed and the start line never arrived. A start in an Orca tab now counts claude as come only with Claude Code's screen or its start file run, and a
  line that never showed and never ran ends as `terminal_not_ready` (`node/startevidence.go`, `docs/integrations/claude-integration.md`).
- **`terminal.send` rejection is not an error**: it returns `{send:{accepted:false, bytesWritten:0, refusedReason}}`; inspect `accepted`. However, `no-agent` / `permission`
  appear only with `requireAgentStatus:"sendable"`; without it, Orca writes anyway. Orca directly rejects `requireAgentStatus` together with "text + Enter"
  (requiring two steps: text, then Enter), but that loses bracketed paste, so we must verify foreground Agent via `terminal.agentStatus` before sending.
- **Bracketed-paste conditions**: requires `agentPrompt`, text, `enter`, `client.type: desktop`, and a foreground Agent recognized by Orca **and previously seen working**.
  The reply includes a `send.prompt` receipt. Newly launched claude that has not worked yet does not qualify; Orca writes raw text followed by `\r`. Persona therefore performs bracketed paste itself (see "Send message").
  Text without `enter` is written raw. `client` requires `id` (Persona uses `"persona"`, as Orca CLI does); `type` alone returns `invalid_argument`.
- **Default screen reads switch sources**: `terminal.read` without `screen` reads the output-stream tail (`source: stream`); always pass `screen:true` for the screen.
- **Two kinds of kept output** (Orca 1.4.277, #17048): the output tail (`terminal.read {limit}`) keeps rows a program redrew in place as they ended, as a scrollback does (2000 lines and 256 KiB kept, at most 32 KiB a read, the screen instead on the alternate screen); the log by cursor (`terminal.read {cursor, limit}`, `oldestCursor` / `latestCursor`) is every completed line, each redraw of an agent's live rows included, so it is shown only where it agrees with the tail. `cursor` together with `screen:true` is refused.

### The box probe (#17042)

Orca's screen read has no colors, and its `draft` comes back the same for a typed draft and for Claude Code's grey
suggested next message; Orca 1.4.284 still says on the local socket nothing of the cells' attributes (`terminal.read`
takes only `cursor`, `limit` and `screen`; Orca's own "typed text" check, which skips dim cells, feeds only its
delivery holds). Typing tells them apart: the suggestion gives way to a typed character, a draft keeps its text. So
before Persona types a message (#19340) or one of its own slash commands (an effort, speed, model or queued ultracode
change, or `/rename` for a new title, #19353) into a box that shows text, the node (`node/agentexec/claude/inputbox`):

1. pins the terminal (`orcaHost.PinBox`): an Agent in front and no permission dialog (`front`), then every read and
   key fenced to the process Orca listed (`expectedIncarnationId`), never looked up again;
2. reads the box twice 250 ms apart: it must show the text the check saw both times (nobody typing at the computer);
3. types the sentinel `z`, raw, and reads the box until it changes (at most 2 s): only `z` means it was Claude's
   suggestion, the old text with `z` at one place means a draft (Orca's draft drops trailing spaces, which come back
   in front of a `z` typed after them), anything else stops the probe;
4. presses one backspace (DEL) and reads the box until it changes: it must be as before (or, for a suggestion, empty).

Enter is never pressed. A probe that cannot tell (the box changed before it, never showed the `z`, showed something
else, or was not as before after the backspace) erases nothing on a guess and refuses the message or command with the
box's text (`input_draft`, worded `rpc-errors.input_box_unclear`); a draft refuses as on herdr, a message's refusal
with `clearable` when the draft fills one row. A terminal that cannot be pinned refuses as Orca's send would
(`dialog_open` behind a permission dialog, `not_delivered` with no agent in front). Text in the box that is the
message Persona typed a moment ago is waited on (up to 2 s) rather than probed, as herdr's check does. A draft the probe found is taken as
still there while the box shows the same text (10 minutes), so a retried change or a waiting ultracode switch does not
type into it again; a suggestion is never remembered (Tab turns it into typed text that reads the same). An Orca
that lists terminals without their process (`incarnationId`) is not probed and keeps the checks from before the probe
(effort and speed refuse any text in the box).

herdr panes use the same probe where their colors cannot tell (`herdrHost.PinBox`, #46483): a box read or drawn
without colors, and one that Clear and Send leaves unchanged. Only a message someone sends probes there; a check of
the node's own (a waiting restart, a queued switch, closing a finished task's terminal) types nothing and takes the
text as a draft. herdr lists no process to fence the keys to, so there the two equal reads before the sentinel are the
guard. Checked with herdr 0.9.5 and Claude Code 2.1.358 under `NO_COLOR`.

Checked on an isolated Orca 1.4.284 with Claude Code 2.1.331 (`node/hostorca_iso_claude_test.go`): the `z` replaces
the suggestion (a typed letter does so also when the suggestion starts with it: `r` over "run the tests"), and no
history or command completion opens; one backspace brings the suggestion back; a draft of one line, of two lines, ending in spaces, with the cursor inside it, or the suggestion
taken with Tab gets the `z` at the cursor and is exactly as before after the backspace; nothing reaches the model; the
box answers a key in about 35 ms; `/effort` typed after the probe opens its picker. `z` was picked because Claude
Code gives a leading `z` no meaning (unlike `/ ! # @ ? &` and space) and its vim keys leave it alone in the NORMAL
state, where the probe then sees no change and refuses. The at-rest check before a task's terminal is closed probes
the box too (#19352): a terminal whose box shows only Claude's suggestion is at rest and closes; a draft, or a box the
probe cannot tell, keeps it open. The effort and speed changes read the box themselves after the send check, in words
of their own (`sendOpts.boxByCaller`), so it is probed once.

The probe costs only execution time, and only while the box shows text: the hub shows Processing when it receives
the message, before the node checks anything (#19340). Measured on isolated Orca 1.4.284 and 1.4.277 with Claude Code
2.1.331 (`TestOrcaIsolatedClaudeSend`, median of five): the send check takes about 1 ms over an empty box and about
355 ms over Claude's suggestion, so a whole send (check, paste, Enter) goes from about 185 ms to about 530 ms; a draft
is refused in about 355 ms the first time and in about 1 ms when remembered; Clear and Send's check (probe, clear,
probe again) takes about 0.95 s.

### Clearing a draft (#19340)

A message refused for a draft names it, and when the draft fills one row of the box the refusal says it can be
cleared (`clearable`), as on herdr: the app offers Clear and Send, which sends the message again with that text as
`clear_draft`. Orca's draft puts each row of the box on a line of its own, the rows a long line wraps onto too
(checked live: at 120 columns a line of up to 116 characters is one row, a longer one comes back with a line break
where it wraps), so a draft of one line is one row. The node (`inputbox.Clear` in `node/agentexec/claude/inputbox`):

1. clears only when the box shows exactly that text, on one row, and probes it again (the draft memory is not trusted
   here): if it reads as Claude's suggestion after all, nothing is cleared and the message goes in; a probe that
   cannot tell refuses;
2. presses ctrl+k, then ctrl+u (herdr's clear, `screen.ClearKeys`), each its own write 40 ms apart, through the pinned
   terminal;
3. reads the box until it changes and then reads the same for 150 ms;
4. sends only when the box is then empty or shows only Claude's suggestion (probed once more). Text left refuses with
   `input_draft` and that text; a box that did not change, or that the probe cannot read, refuses with
   `input_box_unclear`. Nothing of the message is typed in either case.

Checked on an isolated Orca 1.4.284 with Claude Code 2.1.331: ctrl+k ctrl+u empty a one-row draft wherever the
cursor is in it (CJK text and a draft ending in spaces too, and in vim mode's INSERT state), and Claude's suggestion
comes back in about 35 ms; over the suggestion alone they change nothing on the screen; a draft of two rows (pasted
lines, or one long line wrapped) loses only the cursor's row, which is why such a draft is never offered for clearing
nor cleared. In vim mode's NORMAL state ctrl+k deletes a character, but there the probe stops first (the sentinel
shows no change).

### Cautions

- The token in `orca-runtime.json` grants full Orca control; claude process environments also contain Orca's hook token (`ORCA_AGENT_HOOK_TOKEN`). node reads only required variables, never logs or sends them to hub.
  The client never prints tokens; tests check logs contain no token.
- `ORCA_TERMINAL_HANDLE` may be absent (set only when a handle was preallocated). Recognize panes only by `ORCA_PANE_KEY`, falling back to `ORCA_AGENT_PANE`, whose name Claude Code does not strip.
- Orca installs its hooks globally in `~/.claude/settings.json`. claude outside Orca also runs them, but scripts exit when Orca variables are absent.
  Persona leaves these hooks alone.
- `~/Library/Application Support/orca/agent-hooks/last-status.json` also has per-pane session IDs (`entries[paneKey].providerSession.id`),
  but is an internal Orca file; do not use it.
- TRAE CLI on Linux and macOS uses the same foreground send check as Claude Code and Codex. The `traecli` command and its older alias identify the same agent. TRAE CLI history identifies the session, and the send check requires the matching foreground process in the pane.
- Live checks: the `orcalive` test against the user's own Orca is read-only, `go test -tags orcalive -run OrcaLive ./internal/node/ -v` uses a read-only client (allowing only `status.get`, `terminal.list`,
  `worktree.ps`, `terminal.read`, `terminal.agentStatus`; all other methods reject before sending) to list the active Orca once, print panes, status, pid, and session ID, and compare against
  `sessions/<pid>.json`, without printing screen content. Orca-mutating calls are tested against fake runtimes: `orcarttest` validates every request against Orca's
  parameter schema (`src/shared/rpc-contract`), returning and recording `invalid_argument` for invalid requests; tests verify none occur. And against a real Orca
  that is not the user's: the `orcaiso` tests start a headless Orca server with a temporary HOME, profile and port and drive start, send, keys, close, split,
  close tab, rename, worktree create / remove and a folder project's worktree made with Git (#13363) through the host
  (and, given a Claude Code binary, the box probe and the send check that uses it), and real bots, chat queues, rewind
  with files and inline visuals through the bridge (`node/hostorca_iso_test.go`,
  `node/agentexec/termhost/orcahost/*_iso_test.go`, [testing.md](../operations/testing.md), "Isolated Orca runtime (#17058)"),
  refusing any profile but the temporary one.
  node's test package points `ORCA_USER_DATA_PATH` at a nonexistent directory, preventing every test from touching real Orca.

## Structured sessions (#2072)

Since Orca 1.4.24x, "structured sessions" wrap Claude Code / Codex in Orca's own chat UI, without terminals. `terminal.list` omits them;
their rows in `worktree.ps` have pane keys `structured-agent-session-<session-id>:<uuid>`. The first phase recognized only terminals, leaving these invisible in Persona.
They are now integrated by the Orca bridge in node (`server/internal/node/orcabridge.go`, client `server/internal/orcart/session.go`) through the
runtime protocol (`docs/integrations/runtimes.md`), like the Paseo bridge but inside node (`net.Pipe` connects to `RuntimeHost`):

- **Activation**: enabled for the Orca engine, closed when switching away. Lists every structured session in local worktrees (`hostId: local`), whatever its provider (`agentType`).
- **Which chats**: the agent rows of `worktree.ps`, and the chat tabs of `session.tabs.listAll` (`type: agent-session`) that `worktree.ps` does not list: Orca reports a
  chat's row only once it has had a turn, so a chat opened and not written to yet is found only among the tabs. The tabs are read every 5 seconds; an Orca without the method
  (`method_not_found`) adds none. Checked on Orca 1.4.277.
- **Content**: a Claude chat's is its Claude transcript (`transcript`, `providerSession.id` from `agentSession.history`), read by the node as usual. A Codex chat is its Codex thread
  (`codex_thread`, the same field), so the node does not list the thread a second time from Codex's history; its content, like every other provider's chat's and a Claude chat's
  before its transcript is written, is Orca's own journal ("What a journal's rows become" below).
  A provider the apps do not know is named in `agent_label` (Antigravity, Gemini, OpenCode…). Rows carry `host: "orca"`, so the apps ask the Orca engine about their worktree.
- **Context use** (#41189): `context_tokens` and `context_window` are `contextUsage.current` of `agentSession.options`: the agent's own report (Claude Code, Codex), else the input
  tokens of its last request (Antigravity, Grok), else a share of the window. A row that names a transcript leaves both out: they come from the transcript.
- **Session IDs**:
  - A Claude chat whose Claude session the bridge knows when it first lists it: that Claude session id, the id the same conversation has in a terminal or "Not running"
    (as before this version, so every link, pin and read state stays).
  - A chat Persona started (#17047) is `persona-<id>` in Orca and `<id>` in Persona: the id the hub named for it.
  - Any other chat (Codex, another provider, a Claude chat seen before its first message): Orca's own session id. A Claude chat listed so keeps that id once its Claude
    session appears; its row names the transcript from then on, and the node lists the transcript under no second id but names it in the row's `aliases`
    (`docs/integrations/runtimes.md`, "Runtimes that run Claude Code").
  - The bridge keeps the id it gave each chat in its **book** (`server/internal/node/agentexec/termhost/orca/book.go`): `<user cache>/persona/orca/chats.json` (0600, in the node's private cache folder, the 300
    chats seen last), so a node that restarts gives each chat the same id. A book that is lost loses only the third rule's memory: such a Claude chat comes back under its
    Claude session id. Space is worktree (`worktreeId`), named as for terminal sessions; child worktrees carry `parent_space_id` and collapse under their parent on
    the web, like terminal sessions (#2073).
- **Names** (#41187, `orcahost/names.go`): one rule for a workspace and one for a chat, wherever they show.
  - A workspace (`SpaceName`: the terminals' spaces, `panes.list`, the chats' rows and the closed chats) is called by its branch when it is a Git worktree, as before; the workspace catalog
    shows the title it has in Orca. A **folder workspace** (`worktree.ps` `workspaceKind: folder-workspace`) has the name it has in Orca (`displayName`) in all of them: a bot's home folder
    is `bot-2` when the bot's name has no Latin letters, while its workspace has the bot's name. When a read of `worktree.ps` fails, or Orca is not running, the workspace keeps the name it
    had. A start still finds a folder's workspace by the folder, never by such a name. Pins, mutes and to-do links of a workspace are kept by its name, as everywhere; when a
    workspace gets another name at its computer, the hub carries them over automatically unless the new name is shared with another workspace (#41280).
  - A chat (`ChatTitle`) has its own title, with one exception. Orca calls every bot's Home Chat "Home" (in whatever language it runs) and names every chat of a bot after the bot in
    `worktree.ps`, so neither tells several bots, or one bot's chats, apart (#38557). A bot's **open Home Chat is therefore listed under the bot's name**, and no other chat of the bot is: its
    side chats and runs have their own titles, an earlier Home Chat is "Home" again once the bot has another one, and a chat Orca has no title for is called by its agent, as on its tab.
    These last two are Orca's words, not a name, and the chat's row says so (`bot.untitled`, #50238). It takes both: the bots' list has no title for the chat (`bots.chats` answers `null` for
    exactly the chats nobody has named), and the title is one Orca puts there itself ("Home", "<Agent> Chat" or none). A chat somebody gave such a name has it in the list. Orca takes "Home" back
    from a Home Chat it replaces, also where its owner had typed it; the book remembers that, and such a chat keeps its name.
    A name somebody gave the Home Chat wins, in Orca (any title but "Home", or the tab's `customTitle`) or in Persona (the book remembers it, so naming it "Home" there holds too).
  - Which chat is the Home Chat comes from the bots' list, read every 20 seconds ("Bots found on a computer" below). `worktree.ps` marks a bot's home folder with `bot` (its name) and
    `botHome: true` (Orca 1.4.272 and later), so a chat titled "Home" there that the list does not know yet, right after a start or a reset, has the bot's name from the first refresh.
  - The book keeps what both rules need, so the names stay while Orca is not running and after the node restarts.
- **Closed chats**: a chat closed in Orca (its tab gone; its record and journal stay) is listed from the book, not running (`offline`), the latest 80 of the last 7 days, as Paseo
  lists its archived agents. Its content is read as when it was open. A message to it opens it in Orca again (`agentSession.reveal`) and goes there, never to a terminal;
  modes are refused until then (`orca_closed`), and closing it in Persona takes it off the list. One Orca no longer has (deleted) answers `session_gone` and leaves the book.
  While Orca is not running every chat of the book is listed this way. So no chat's Claude transcript is left to the node as an ordinary session not running, which a Resume
  would open in an Orca terminal: the bridge sends `unlisted_transcripts: []` (it lists its closed chats itself and names none).
- **State**: poll `worktree.ps` every 1.5 seconds, using row `mainAgent.state` (working / blocked / done); a tab without a turn is idle. Push to hub only when the list changes.
- **Actions**: send text/images (a message sent while the chat works waits, below), interrupt (`agentSession.cancel`),
  close (`agentSession.close`, like Orca's close button; records remain). No terminal, screen reads, keys, or live terminal.
- **Waiting messages** (#41192, `orcahost/bridge_queue.go`, client `orcart/queue.go`; the bridge declares `caps.queue_edit`, `queue_send_now` and `steer`): a message sent
  while the agent works waits in the chat's queue in Orca (`agentSession.send` with `delivery: queue-if-active`), which starts the waiting ones in order, one turn each. The
  send answers `queued: true`, and the row lists in `queued` what people typed that waits, in Orca's own window too, and what came back because the agent could not start. What
  nobody typed there (another agent's mail, a scheduled run, a message Orca wrote: `unattended`, or a body with an `origin`) is left out, and goes in at its turn.
  - Orca does not say on the local socket that a queue changed. The newest page of `agentSession.history` carries it (`queuedMessages`, `submissions`), so the bridge reads that
    page of every working chat at each refresh, of one at rest once it changed, at once after a change made here, every 400 ms while a working chat holds messages, and every 5
    seconds while one at rest does (a queue Orca paused). On Orca 1.4.322 a read takes 2.7 ms (95th percentile 8 ms) and a refresh with eight working chats 15 ms
    (`BenchmarkOrcaRefresh` counts the calls).
  - A message leaves the list when the chat shows it, so it is never shown twice or nowhere. Orca's journal, the content of every chat but Claude's, shows it once Orca hands it over
    (`handedOverAt`; "An open chat" below), also while the agent has not answered yet (its submission is still `pending`). Claude's transcript then has one that starts a turn, but
    one given to the running turn only when Claude gets to it. Until then it stays listed, and taking it back is refused (`queue_taken`). Where somebody has the chat open, the look
    that sends the message to the apps reads the list as well, so both change together.
    One case is left. The page read for the list has one row and names a message only while its row is the newest. When Orca holds one behind a turn that goes on writing (sent now in
    Orca's own window, to an agent that takes none into its turn), it is neither listed nor in the chat until that turn ends.
  - Between two queued turns `worktree.ps` calls the chat done for 10 to 20 ms while the page already says `working` and names the next message's submission. The bridge goes by the
    page there, so nobody is told that the chat finished.
  - Editing (`session.queue.edit`) is `agentSession.queuedMessageMove`, as few as it takes, for the messages that change places, then `queuedMessageDelete` for those that leave: a
    queue that moves on in between costs no message. It answers the queue as it was, long messages whole and pictures read back from their files, so an app can put one back in its box; once
    one message has left it answers so whatever became of the others, or the words of that one would be lost.
    Nothing changes when the queue is no longer the one the row listed, or the one the app says it shows (`expected_queue`),
    or when an edit without `expected_queue` arrives within three seconds of a row change that could move an older row's
    indexes or omit a newly appended message: `queue_changed`. Taking back the newest message alone is never held up: on an
    older row it would be no change.
  - Send now is `agentSession.queuedMessageSend` of the first waiting message, as the apps say of it; the rest follow in order, also a queue Orca paused after a stop or while the
    chat was closed. Orca's `queuedMessagesSendAll` is not used: it makes one message of the queue in words of its own, in which an app cannot find the ones it sent.
  - A message sent with `steer` goes into the running turn where the agent takes one there (`steering: inject` in `agentSession.options`; it is sent with no `delivery`). Elsewhere,
    and on an Orca that does not say (before 1.4.290), the bridge stops the turn and the message starts the next. So does Send now, or Orca would hold the message until the turn
    ends. While a turn waits on the user's answer nothing is stopped: a steered message waits, and Orca refuses a Send now in its words.
    Nor is anything stopped while the message before is on its way to the agent (Send now pressed twice, a steer right after a message at rest): a stop would put that one back in
    the queue, or, had it never waited, keep it from the agent for good. Such a message sent again answers `orca_unknown`.
  - The queue's methods are there with `agent-session.queued-messages.v2`, moving one with `agent-session.queued-message-reorder.v1`; `steering` is named since 1.4.290. On an Orca
    without them messages wait as before, unlisted, and the rows take the actions away (`capabilities.queue_edit`, `queue_send_now`: false). So does a closed chat's row; its
    waiting messages are listed again once a message opens the chat.
- **Controls** (#17046, `orcahost/bridge_controls.go`; the bridge declares `caps.modes`, `model`, `rename`, `rewind` and `seen`):
  - Permission mode, effort and model are `agentSession.setOption`, in that order: model, then the effort chosen with it, then the mode. Persona's `default` /
    `acceptEdits` / `auto` / `bypassPermissions` are Orca's `ask` / `accept-edits` / `auto` / `full-access`. **Plan** is not a permission mode in Orca but its
    interaction mode (`setOption interactionMode plan`, Orca 1.4.277): a row in it reads `permission_mode: plan`, and any other mode picked on it sets
    `interactionMode default` first. A Claude chat takes Claude Code's chips, full access included at any time (`bypass_available`). Another provider's chat lists
    the modes Orca takes for it (`capabilities.permission_modes`, its approval as `default`, from Orca's own table: Codex ask / auto / full-access, Antigravity
    and Hermes ask / accept-edits / full-access, most providers ask / full-access, pi, aug and a provider outside the table none; plus `plan` where its options
    report an interaction mode, as Codex's do) and the efforts its model has that Persona can send (`efforts`, from `agentSession.options`' models); a mode Orca
    does not take for it is refused (`orca_mode_unsupported`) with nothing changed. A model change is offered on every open chat (`capabilities.model`), from
    the models of its provider's launcher (below) where it has one, else the computer's launcher models.
  - Rename is `agentSession.rename {sessionId, name}` (`agent-session.structured.rename.v1`; an Orca without it is refused as `orca_rename_unsupported`).
  - Rewind is `agentSession.rewind {envelope, itemId, expectedEpoch}` (`agent-session.rewind.v1`; a row says `capabilities.rewind` only while Orca has it and
    `agentSession.options` says the chat supports it). The bridge finds the user's message in Orca's journal (the newest 2,000 rows) by its text (white space
    aside; one too long for a page also by what the page shows of it), its occurrence counting from the end and how many of the user's messages came after it,
    and refuses (`rewind_mismatch`) a message not where the app saw it, another with the same words in its place (the app's `target_item_id` and
    `expected_history`, when they are the journal's), and a journal whose epoch moved on (Orca's `stale-epoch`); Orca's `busy` is `rewind_busy`. The app puts
    the message, which comes back whole, in its own input box (`input_cleared: true`). A Claude chat that Orca rewinds goes on in a fork of its Claude
    session: the bridge reads the chat's provider session again at once (and at most every 10 seconds while its row changes), so the row names the new
    transcript and keeps its id.
  - Rewinding with the files (#41193, `restore: "code_and_conversation"`) takes `agent-session.rewind-files.v1` (since Orca 1.4.292; the row says
    `capabilities.rewind_code`; an older Orca rewinds the conversation only). Orca keeps a checkpoint of the chat's folder at the start of each turn, in Git.
    The bridge asks for the message's first (`agentSession.rewindCheckpoint {sessionId, itemId}`), and without one nothing changes: `checkpoint_not_found`,
    `rewind_unsupported` for a folder in no Git repository, `rewind_busy` while another chat works in it. Then `agentSession.rewind` goes with
    `restoreFiles: true`; `filesRestored: true` answers `code_restored: true`. Orca puts the conversation back first and the files after it, so the files can
    fail alone: that is an error which says the conversation went back, `checkpoint_restore_failed` when the files are as before the rewind and `rewind_failed`
    when Orca put some back and could not undo it (`filesRollbackIncomplete`). A success without the files would read "no code changes after this message".
    When an answer to either rewind gets lost, the bridge asks once more as the same operation, which Orca does once and answers as before. Without an answer then
    either, and when Orca itself does not know (`outcome-unknown`), it is `rewind_failed`: nobody is told that nothing changed.
  - **Read receipts** (#41291, checked against Orca 1.4.322). The bridge polls `agentActivity.marks` once for all open chats
    on a host with `agent-activity.marks.v1`, including when `worktree.ps` is unchanged. The first reply is a snapshot.
    Later requests carry its epoch and revision. A null entry removes one mark and a reset replaces the snapshot.
    A read covering the pane's current `done` state (`stateStartedAt`, in milliseconds) lists it as `idle` in Persona.
    A manual unread for this turn can reopen it after a previous Persona read. Clearing an activity alone leaves its read
    state alone. Neither workspace flags nor a missing activity tell whether a chat was read. A finished turn not read yet
    is listed with how far the chat was ever read (`runtime_read_at`): Orca drops a pane's read mark when the user asks to
    be reminded, and after a turn with nothing to say only the answer before it counts (below).
  - For a Persona read, the manager echoes the listed result's opaque `runtime_read_turn`. The bridge checks the
    pane and turn again and sends `agentActivity.setRead` for that pane only, bounded by its completion time.
    The separate `agentSession.acknowledgeAttention` (`agent-session.attention-ack.v1`) acknowledges notifications
    through the observed journal cursor. Older pairs without a turn reference retain only that notification call.
  - A closed chat (above) takes none of these until a message opens it again.
- **Starting a chat** (#17047, `orcahost/bridge_start.go`; `caps.start`):
  - Launchers: one per provider Orca runs as a chat (its structured agents; on Orca 1.4.277 the ones `agentSession.agents` names) and found installed
    (`preflight.installedAgents`; both read at most once a minute), on an Orca whose `agent.launch` takes the chat surface (`agent.launch.surface.v1`):
    `orca-<provider>` (`orca-claude`, `orca-codex`…), display name "Orca chat · <provider>", pushed with `runtime.launchers` as they change. A provider
    other than Claude Code lists the permission modes a start takes (Orca's table, plan aside: the bridge promises no read-only start, `caps.readonly`,
    so the node refuses a plan start), and each lists the models its provider's open chats name in `agentSession.options` (with the efforts among
    Persona's levels). None while Orca is not running or cannot start chats, and none on a computer whose Orca host is off (the bridge does not run
    there). Every open chat's row names its provider's launcher (`launcher`), so the apps' model picker offers Orca's models; a chat Persona started says
    `started_by_persona`.
  - Only where Orca can open the chat (#17684): a provider whose chat runs on a runtime Orca installs itself (Claude Code's, Codex's and most others on
    1.4.277, `agentSession.agents`' `managedRuntime`) opens as a chat only once Orca has that runtime, or finds the provider's own CLI where it launches
    chats; installed agents alone don't say so. Orca tells whether it can open one only to streaming clients (`agentSession.subscribeAvailability`'s
    `chatProgram: available | installable | missing`, `managedRuntime.subscribe`), which the local socket refuses (`method_not_supported`, measured;
    `managedRuntime` is the same before and after the install). So the bridge learns it from Orca's refusal: `agent.launch` answering
    `agent_launch_surface_unavailable` because the chat runtime isn't installed ("…its chat runtime isn't installed on this host (install it from a new
    chat tab in Orca)…") refuses the start as `orca_chat_runtime_missing`, naming the provider, nothing started, and withdraws that provider's launcher at
    once, so New Agent no longer offers it and "Start new Agents as Orca chats" sends its default starts to a terminal. It is offered again when Orca
    shows a chat of that provider it did not have open then, or one of those changes (the person installed the runtime from a new chat tab in Orca and
    used it), and every launcher once Orca stops running (it may come back updated or with the runtime) or Persona Link restarts. Orca refusing the chat
    surface for another reason (a project under WSL, a host that cannot run one there) is `orca_chat_unavailable`, Orca's words as the detail, and keeps
    the launcher: that may hold for one folder only. `agentSession.create` is no way around it: Orca takes it on such a computer, and the chat then
    fails at once ("Claude wasn't found on the computer running this chat").
  - `start({cwd, prompt, client_msg_id, launcher, model, permission_mode, effort, session_id})`: the chat goes into the deepest local Orca worktree holding
    `cwd`, else, for a folder in a Git repository Orca does not have (not the home folder, the root or a temporary folder), the repository added with
    `repo.add` as a terminal start adds it; a folder no worktree holds is refused (`orca_start_folder`), never started in an unrelated workspace. The chat
    starts at its worktree's root (Orca's chat surface takes no start directory). It is `agent.launch {agent, operationId, target: {kind: "existing",
    worktree}, prompt: {text, delivery: "submit"}, chatOptions: {permissionMode, model, effort}, sessionId, surface: "chat", presentation: "background"}`,
    as Orca's own New chat, so Orca's window keeps what it shows; an Orca whose launch has no chat surface gets `agentSession.create` (envelope with no
    fence, `firstMessage`, `options`); one with neither is refused (`orca_start_unsupported`), and one that won't open that provider as a chat
    as above (`orca_chat_runtime_missing`, `orca_chat_unavailable`). Pictures reach it as for any runtime start: the node saves
    them and names their files in the prompt.
  - Never doubled: the Orca session id is `persona-<the id the hub named>` (the book maps it back, above). A start asked for again finds the chat it made
    (the row it answered with stands until Orca lists the chat, at most a minute, else Orca's `agentSession.history` knows the id) and launches nothing.
  - The per-computer default "Start new Agents as Orca chats" (#17650, off by default) routes a person's New Agent start that keeps the default plain
    Claude Code or Codex to `orca-claude` / `orca-codex`. It is decided in the manager (`assistant/models/orca_chat_default.go`, `agents.start_params`), which
    rewrites the start's launcher as an explicit pick would name it, so the node and the bridge need nothing new; the rules and what is never routed are in
    `docs/integrations/engines.md` ("Orca chats as New Agent's default"). The assistant's task Agents stay in terminals either way: an Orca chat carries
    none of Persona's launcher, hooks or MCP config.
- **Cards**: when blocked, read `agentSession.currentRequests`, mapping pending approvals to permission cards (if `detail` is tool-input JSON,
  show commands/files like hook cards), plan approvals to plan cards, and questions to question cards. Return answers with Orca option IDs and `expectedRevision`.
  Cards disappear from the phone if answered on the computer first. Every answer of a question goes: Orca 1.4.277 takes at most four in one reply and refuses more, which
  then counts as an answer not taken. An answer Orca did not take (refused, or its outcome unknown) is never dropped: while Orca still waits on the prompt it goes on the phone
  again as a new card (its own id), a permission card with Orca's words on why in its `reason`. Since Orca 1.4.321, Orca refuses answers over the local socket; see "Requests only Orca takes the answer to" below.
- **Errors**: the bridge's refusals keep their codes (`runtime_away`, `refused` and `session_gone` with `delivered: none`, `unknown` with `delivered: unknown`) and carry a
  `reason` (`orca_away`, `orca_refused`, `orca_unknown`, `orca_session_gone`, `orca_closed`, `orca_mode_in_orca`) the hub words in the request's language (`rpc-errors.<reason>`), Orca's own
  words as the detail.
- **Write envelope**: every write carries `envelope {sessionId, clientOperationId, expectedRuntimeFence, payloadFingerprint}`.
  `clientOperationId` is `<13-digit-milliseconds>-<32-hex-digits>`; the same message (same `client_msg_id`) reuses it, so Orca returns the original result on resend, never sends twice.
  `payloadFingerprint` is SHA-256 of canonical JSON `{method, sessionId, fields}` (sorted keys, no spaces, escaping as JavaScript `JSON.stringify`).
  Approvals and questions use `agentSession.respondTo:approval` / `respondTo:question`. `expectedRuntimeFence` comes from `page.fence` in `history`
  (no longer compared since 1.4.246, but must be a positive integer). `refusal` with `ok:false` means nothing was done; `agent_session_operation_unknown` means completion is unknown.
- **Socket has request/response methods only**: `agentSession.subscribe*` are streaming methods available only on paired WebSocket, so this uses polling ("An open chat" below).
- **Live checks** (2026-11-05, Orca 1.4.246, newly created test sessions closed afterward): `setOption`, `send` (same operation ID resend does not send twice),
  Bash approval card content and deny (file not created), answering an already answered approval, `cancel` (working → stopped), and `close` all matched the behavior above.

### Requests only Orca takes the answer to

Since Orca 1.4.321, `agentSession.respondToApproval`, `agentSession.respondToQuestion`, and `agentSession.setOption`
with `permissionMode` refuse every caller except Orca's own desktop and mobile apps (`invalid_argument`, "Only a person
using Orca…"). The local socket counts as an agent; Orca 1.4.319 and older have no such check. Sending, stopping
(`agentSession.cancel`), `setOption` for `model`, `effort`, and `interactionMode` (plan), queue edits, rewind, close,
and reveal stay open. Persona never presents itself as Orca's desktop app or a paired device, and never answers a
request by stopping the turn and sending text (#41220; code: `server/internal/node/agentexec/termhost/orcahost/answers.go`,
`server/internal/orcart/session.go`).

- **Detection per runtime.** Orca checks the caller right after schema validation and before looking up the session.
  Once per `runtimeId` (whenever open chats exist), the bridge calls `orcart.Client.TakesAnswers` — an
  `agentSession.respondToApproval` naming a nonexistent session (`orcart.NoSession`) that changes nothing in any
  version — and remembers the result for that `runtimeId`. A real answer or mode change refused with `orcart.PersonOnly`
  teaches the bridge the same. When Orca restarts or updates (`runtimeId` changes), the bridge asks again; older
  versions keep answering from Persona unchanged.
- **One card to read.** When Orca takes answers only in its own apps, each pending prompt becomes one read-only card
  (`terminal_only: true`, `answer_in: "orca"`) under a dedicated card-id namespace (`orcaPromptCardID`) so a version
  change across a node restart never reattaches a card to read onto an earlier answerable card. Installed apps lock the
  whole card (including the question pager), so a prompt with several questions is sent as one question text listing
  every numbered question and its choices. The card waits up to 24 hours (`runtimeextras.ReadCardWait`), and the node's
  `resident.CardTimes` keeps creation times for 25 hours so a card to read survives hub and node restarts as one card
  with no second notification. It is withdrawn as soon as the request disappears in Orca (answered or cancelled there),
  and never loops on refusal or immediate dismissal (at most `orcaReadTries` attempts).
- **Owner-only, no answer buttons, row locked.** The manager keeps `AnsweredElsewhere` cards with the owner (never
  routed or delegated), refuses `POST /api/v1/interactions/{id}/resolve` with `409 terminal_only` and the localized
  Orca message (`card-answer_in.orca`), omits secondary actions in `card` and one-tap options (`OneTapQuestion`), omits
  Live Activity and push action buttons (`INTERACTION_INPUT`, `card-answer_in.orca_push`), sends read-only text to
  channels and Feishu, and sets `capabilities.approve: false` on the chat's row while every pending card is to read so
  installed apps lock it too (`fleetinventory.CardsToRead`). The chat still counts once as waiting for the owner on the
  Agents list (even after it was opened or marked read), on a bot's row (`status: "needs_you"`), and in the Inbox, and
  all three clear once answered in Orca.
- **Permission modes.** `orcaControls` narrows `capabilities.permission_modes` (for Claude chats too) to the mode the
  chat already runs in plus `plan`; `setModes` refuses another permission mode with `orca_mode_in_orca` before changing
  model or effort, while `plan`, `model`, `effort`, sending, and Stop stay available.
- **Live checks.** Verified against isolated Orca 1.4.322 and 1.4.319 with the ACP stand-in agent
  (`TestOrcaIsolatedChatAnswers` in `server/internal/node/agentexec/termhost/orcahost/answers_iso_test.go`).

### Codex questions answered by message (#48553)

For people following a native Codex chat in Persona, the standard question card accepts choices and written replies
even while Codex keeps working. Orca 1.4.324 reports the main agent as `waiting` and leaves `currentRequests` empty.
The bridge reads the newest `request_user_input_async` block in an assistant message, looking back past tools and
narration up to the usual 2,000-row limit. It stops at an owner message or interruption. A blocking request takes
precedence and keeps its existing answer restrictions. Prose alone never opens a card.

The card uses the owner-only `orcaitem_` namespace because Orca receives the reply as the user's words. The journal
epoch, message, call and questions identify it across refreshes. Rewriting the same message with unchanged choices
keeps the card. Answering in Orca or choosing **Not now** there withdraws it. Before sending, the bridge checks the
question against the journal, pending requests, queued replies and live session again. Orca's message API has no
atomic check of the question revision. Each explicit submission uses a stable operation ID, and an uncertain result
prompts the user to check the chat before retrying.

Orca quotes each title on one line, followed by a blank line and the person's answer. The bridge sends these pairs
in order as one `agentSession.send` message. Orca can give it to the running turn or queue it. The bridge never stops
the turn to deliver it. Blocking questions, approvals and plan reviews still use the request API described above.

### What Orca writes around a message (#41190)

Orca gives an agent it runs as a chat every message in one text with its own words around it. Read as typed, all of it was the owner's bubble, a scheduled run and
another agent's mail were the owner's words (they could even answer a pending decision, #41246), and a bot's `NO_REPLY` was an answer nobody had read yet.
`server/internal/transcript/orca.go` takes such a text apart, for Claude Code's transcripts and Codex rollouts alike.

- **Which sessions**: what the transcript itself says, so it holds for chats on disk while Orca is closed. Claude Code writes the client that runs it on each line (`entrypoint: "orca"`), a rollout its
  originator on the first (`orca_desktop`). Subagents are left out, and the same words in any other session stay as typed.

| In the text | What it becomes |
| --- | --- |
| Context in front: the bot's other chats, its open items, a changed memory file, results that came in meanwhile, the history of a chat another agent takes over | Taken off. A line that held nothing else is no item |
| Context with no end mark: new rules, `SOUL.md` | Kept as written in front of the words, as a `<persona-context>` block the apps fold beside the bubble. When nothing says where it ends, the whole line is a notice of Orca's. So is one with the conversation of an earlier agent (since 1.4.290) that holds its end mark twice: its words are not set apart, and anyone could have written the other one |
| A run Orca started: a schedule, an event, a wait that is over | `source.kind: "scheduled_task"`, the instructions as its text, with the event's data under them |
| Mail from another agent | Its subject and words, `from` its sender (the word for another session when only an address is given), without the reply commands. Several mails in one line are several items |
| A worker's first message | As written, `from` another session: its coordinator's task behind Orca's rules for workers. The node knows a worker by it ("Mapping" above) |
| An update of the bot's items, Orca's own prompts (a new bot's setup, going on after a restart or a usage limit) | `source.kind: "notice"`, titled Orca |
| A message in a group room | The message without what was said there before: the owner's as theirs, an automation's as a run's, and `from` the bot that asked this one to take a turn, whoever wrote the words first |
| A chat app's message (Slack, Telegram, Lark…) | The words between its markers: the owner's own as typed by them, anyone else's `from` that person |

Two rules decide every doubt. Nothing the owner typed is hidden: an envelope that does not read to its end stays as written. And nothing anyone else wrote is the owner's: a line is theirs only when all of
it was read and nothing in it names another writer, and the owner's mark in a chat app's envelope is taken only in the exact form Orca writes. The text between markers is a person's and is not read again.
Orca adds and rewords these pieces; the fixtures in `orca_test.go` are invented and hold only the structure.

**A quiet end.** A turn whose reply is only `NO_REPLY` had nothing to say. The reply stays an item, flagged `codex_heartbeat_quiet` with a text of Persona's, and no reader takes it for an answer. The node
puts `quiet_end` on the row and shows what the agent said last outside such turns: `last_text`, `asks` (unless the owner wrote since) and `said_at`, when it said so
(`node/sessionexec/transcripttail` `StandingWords`, which reads back at most 64 MB). What the agent wrote on the way in a quiet turn is not shown either. The manager then takes
such an end for no finished turn: the row is unread only when the earlier answer is unseen, there is no push, triage, knowledge note or line of the day, and a task's turn ends with the answer before it, its
receipt and judgment as they were (`docs/protocol/agent-states.md`, "Seen"). A marker beside real words is dropped and the words are the answer. So it is beside a page the
agent shows (below), and a page alone is an answer too.

A chat whose content is Orca's journal (below) follows the same rules: `rowInput` combines Orca's row metadata with `transcript.ReadOrcaInput`, quiet replies become `codex_heartbeat_quiet` items, and the bridge reads a chat's quiet end off the journal once per finished turn (`journal_end.go`).

### What a journal's rows become (#41189)

`agentSession.history` gives a chat's journal in pages of at most 200 rows (`orcart/history.go`, the rows in `orcart/journalwire`). The bridge makes Persona's items of them in
`server/internal/node/agentexec/termhost/orcahost`. The shapes were read from live chats of 1.4.322 and are the same in the bundles since 1.4.277. A field whose shape is new reads as empty.

- **Pages** (`bridge_items.go`). The journal places a row at a `sequence`. A growing reply or a call that ends keeps its place and item IDs
  (`<seq>#<index>`, a call at `n` and its result at `n+1`). A submitted user message can move several times. Its items use
  `orca-msg-<key>#<index>`, with the URL-safe base64 encoding of the row ID after `orca:` and the index within the row. A move updates
  the position and timestamp. Reading a whole message, opening a picture and verifying a rewind all use that same identity.
  The history token `orca:<epoch>.items4` makes clients reload cached position-based IDs. A rewind or cleared context changes the epoch.
  The optional `previous_item_id` identifies the exact block in the old numbering at the current position (#48658).
  A full read at that address returns the stable ID, including for a lazy picture. Web pins and manager stars
  check the chat, block and original timestamp before keeping the stable ID. A later move keeps that binding.
  If the old address was already lost or reused and the original cannot be proved, the saved snapshot stays readable.
  - Back: `turns` goes back to whole questions, at most 2,000 rows; `limit` counts items. A page never starts inside a row, nor between a change and the call that made it,
    however long ago that began.
    The newest page may end on a thought Orca has only begun to write. It stays out of the fold (`transcript.FoldWorkLatest`): it comes again as it grows, and an app takes a fold away
    once one of its steps comes again, with every other step in it.
  - `after_seq` is Orca's `after` page: every row an event touched since, once and as it is now, rows from before `after_seq` among them. The apps replace items by id, so a running call
    becomes the same call with its result. About 500 new items at a time (`more_after`). The page says `committed_to_seq` equal to `to_seq`: the hub then asks the bridge for every catch-up,
    since its own copy of a chat's end is cut by the items' places and would leave out a row written again.
  - A row from before `after_seq` (a command that ran for long, a background task) comes only when every app has its place: within the last two questions and 500 items before `after_seq`.
    An app that does not would take it for the start of what it has loaded, ask for older pages from there, and never load what lies between. That row comes with the older page.
  - A thought something had come after by `after_seq` was finished and is left out, though Orca wrote it again: it does that with every thought of a turn at the turn's end, word for word.
    Alone, one would take the place of the fold an app has it in. (It also writes the replies of earlier turns again when a turn is stopped. A reply is never in a fold.)
  - Orca keeps events for a day, and at most 4,096. A cursor older than that is refused (`reset`), and the bridge reads the rows first written since instead, after the last two exchanges
    before the cursor, any row of which may have changed. Orca reads rows only backwards from a place, so the bridge steps forward by asking for the rows before a place a step ahead. It takes no
    cursor past the journal's last event either: the newest rows are only in a `tail` page.
  - `from_seq` with `through_seq` is a stretch (a fold opened), about 1,000 items at a time (`more`). `session.item` is an item whole: Orca cuts an output or a change at 16 KiB on a page
    and has the row whole in `agentSession.item` (1.4.272 and later). What the page has stands in only when Orca has no more: an older one, or a row that is gone. Any other failure is
    the answer, so the app offers to try again (#41523).
- **Tools** (`journal_tools.go`). A `tool-call` row is the call and, once it ended, its result: failed when Orca says so or the exit code is not 0, interrupted when its turn was stopped, and with the
  whole size where Orca cut the output. `chatTools` is the one table of each provider's tools that are something the apps draw (`Bash`, `Read`, `Edit`, `Write`, `Grep`, `WebSearch`, `TodoWrite`…),
  with their input under the keys the cards read; any other name and input stay as they are. Codex's commands lose the login shell around them. Codex's plan (a status row with Codex's own event) is
  a `TodoWrite`.
- **File changes** (`journal_edits.go`). A `diff` row is drawn once. An agent that speaks ACP edits with a call, and the row's id ends in `diff:["<call id>","<path>"]` (percent-encoded once
  for each id it is inside): the change goes on that call's result as its patch. When the call's input does not show what it changed, the call is drawn as an `Edit` with the change.
  A command's change stays an edit beside the command. Codex's changes name no call: each file is an `Edit` of its own, as its rollout reads.
- **Background work.** A `background-task` or `subagent` block of a system message is a task note, as in a Claude Code transcript, once the work ended. While it runs it makes no item, and
  Orca leaves it `working` for good when the chat closed under it. A command's note holds what the command printed (Antigravity's call had returned before that).
- **Orca's notes** (`journal_notes.go`). A person sees one-line notices for a bot's item that was made or changed status, a scheduled task saved, a run's result (opening to the whole of it) or a
  run that could not start, memory updated, another agent or model, a request sent, work handed to an agent, a compaction, an interruption, and a part of the chat Orca cannot show. The node writes them
  from the `node-orca` catalog in Chinese and the hub words them in the reader's language (`hub/transcripttext`). Warnings and errors stay in Orca's words. Everything else is bookkeeping
  and makes no item: turns, what Orca told a bot, a tidy-up, an offer to connect an app, an item's comments and links.
- **Who wrote a user row** (`journal_writers.go`). `rowInput` combines Orca's row marks with `transcript.ReadOrcaInput` on the text, taking Orca's envelopes and front context off (a line holding only context makes no item). Orca marks a row nobody typed: `origin` and `automationRun` (a scheduled task: `source` with its name), `from` (another agent: `from` with its name), `asker` (someone in a chat app). Either side is enough to rule out the owner: a row is the owner's only when both the row marks and the text leave it so, because words taken for the owner's can settle a decision. When both name someone else, a schedule or specific sender on the row wins, while a row that only says "not the owner" gives way to a more specific sender or source in the text. A compaction Orca ran on its own is not a message. `typedBy` is no such mark: Orca records what Persona sends as typed by an agent (`by: "agent"`, any caller of the local socket), and `own: false` only says that the device is signed in to another Orca account than this computer, which is often the owner's own.
- **Quiet ends** (`journal_end.go`). A reply whose text blocks hold only `NO_REPLY` (with no pictures or inline pages) becomes a `codex_heartbeat_quiet` item, and the marker beside words or inline pages is dropped (`replyWords`, `itemWriter.reply`). For a chat at rest without a local Claude transcript, `Bridge.putEnd` reads back from the journal's end (20 rows first, up to 2,000) once per finished turn, cached by the row's `updatedAt` (retried after `orcaHeadRetry` on failure). A turn's last words decide: words on the way in a quiet turn do not stand, `reply-boundary` starts a new reply within a turn, and a turn that ended without a word is not quiet unless it was a command (such as Orca's idle compaction) or has only begun. On a quiet end, the row carries `quiet_end`, `said_at`, `last_text` (what the agent said or showed last outside quiet turns) and `asks` / `asks_read` (empty when the owner wrote since).
- A row with `agentId` is a subagent's own and is left out. User pictures (`image-ref`) become lazy `image` items carrying the row's and envelope's provenance (skipping paths already listed in `<attached_images>` so a picture never shows twice), and `session.image` serves their bytes from local paths, `file://` URLs or inline `data:` URLs. Assistant `image-ref` blocks are not shown yet.
- The fake runtime answers from `orcarttest.Journal`, which keeps these rules. Tool calls as blocks of a message, an older form, are still read; Codex's `request_user_input_async` block stays out of the tool list.
  Its text stays in the conversation and its live choices appear in the pending area (#48553).

### An open chat (#41424)

While somebody has a chat open whose content is the journal, the hub watches it (`session.watch`) and the bridge pushes what happens in it (`session.items`, `bridge_follow.go`). A chat whose content the node reads from a
Claude transcript is the node's to follow (`transcript: true`). The local socket has no pushes, so the bridge looks at the journal's end: one `agentSession.history` call (`tail`, one row). Only when that moved does it read
what is new, with the same `after_seq` page an app gets that asks. So an open chat shows what opening it again shows.

- **How often** (one call each time; 4 to 10 ms on a live Orca with 29 chats and journals of up to 32,000 events):

  | The chat | Looked at | Calls to Orca in a minute |
  | --- | --- | --- |
  | something happened in the last 10 seconds, or Persona just wrote to it | every 0.4 s | 150, and one or two for each thing that is new |
  | works and says nothing (a long command) | every second | 60 |
  | at rest, or waiting for a person's answer | every 5 s | 12 |
  | closed, not listed, or open nowhere | not at all | 0 |

  It is also looked at once right after Persona wrote to it (a message, a stop, an answer to a card), and when its row in `worktree.ps` changed (a turn began at the computer), which the bridge reads every 1.5 s anyway.
- **How fast.** On an isolated Orca with a stand-in agent, a hub and a browser, a turn with several steps was on the page 0.24 s after the agent wrote it (median; 0.41 s at worst). Before, it came with the apps' own
  safety net: 6.1 s (9.8 s at worst), and the page said that it was not live.
- **Every push goes on from the one before** (`from_seq` is the last `to_seq`). One without items says that the apps have the chat up to there: a turn's bookkeeping, or rows Orca wrote again without a change. Those are
  not sent twice. What was missed comes in at most eight pages; the apps ask for the rest.
- **Where a watch begins.** At the journal's end as it is before the watch is answered, since an app asks for what is before that right after. When the hub or the node was away, the watch goes on from the place the hub
  names, with the exchanges around that place whole: an app that has some of their steps in a fold gives up the fold for the steps. When everybody had left the chat, whoever opens it now reads it, and nothing is
  repeated. A place in another history (rewound, cleared) gets one empty push with the new `history`: the apps read the chat anew.
- **An app that opens a chat others have open** reads its newest page after the others were told what it holds. Else the step that ended last would be pushed after the page, into a fold.
- **A message somebody sends moves.** Orca writes its row at the event of the send, and gives it a new `sequence` when the agent gets it: about 15 ms later while the agent runs, seconds later when it has to start. An
  end without that (stopped first, the agent failed to start, Orca restarted) gives it a place as well. A page leaves the row out while Orca holds it (`orcart/held.go`, from the page's
  `submissions`). After handover the bridge shows it immediately. A later handover of the same answer updates the existing bubble (#48621).
  While Orca holds the message, the app that sent it shows its own copy, and one that waited in the chat's queue stays in the row's list. A stop puts such a one back in the queue
  (`rejected`, with its `queuedMessageId`) and leaves its row behind; it gets another when it goes again, so no page has the first.
- **A read can fail for a moment** while a chat goes on (`agent_session_journal_unreadable`). The client makes a read once more after 0.1 s, a write never.
- **What a row does not show any more is taken back.** The journal has the first piece of a reply while the model writes it, so the line that asks for a page (`::orca-visual`, "Inline visuals" below) can be there by half, as
  words. Once it is whole the row has the page and no words. A catch-up and a push then bring the words' item without a text and `withdrawn`, which every app leaves out (`docs/protocol/protocol.md` "Withdrawn messages");
  a page read anew does not have it.
- **What stays as it is.** The words of a reply while the model writes them: the journal has its first piece, then nothing until it is finished. A row Orca takes out of a journal again (`removedItemIds`; seen for a
  stop's own note and in Claude chats), and the note that background work ended when that goes on after all, stay in an open chat until it is read again.

## Inline visuals (#41194)

An agent in an Orca chat can show an HTML page in its reply: a chart, a diagram, a table. It writes the page into the chat's own folder under Orca's
profile and names the file on a line by itself:

`::orca-visual{file="latency-by-region.html" title="Latency by region"}`

Persona takes the line out of the reply and adds a `visualization` item after it, the kind Codex's pages have ([codex.md](codex.md), "Visualize"). When a client opens
the item, the node asks Orca for the page. Checked on isolated runtimes of Orca 1.4.284 and 1.4.322.

- **Reading the line** (`server/internal/transcript/orca_visual.go`), by Orca's rules: outside fenced code, at most three spaces before it, at most 512 characters.
  `file` is a bare name ending in `.html` (at most 128 characters: letters, digits, `.`, `_` and `-`, a letter or digit first, no `..`, no name Windows keeps for a
  device), `title` has at most 120. Attributes are quoted, without a backslash, none twice; one Persona does not know is passed over. The first eight lines of a reply count. Any other line
  stays in the text as it was written.
- **In which chats.** In a Claude transcript only on lines written in an Orca chat (Claude Code records `"entrypoint":"orca"` on each); elsewhere the text is about the
  feature and stays. A Codex rollout names its client once, at its start, which a read of its end does not see, so Codex replies are read the same whoever ran them.
  Transcripts of other agents keep the line. A chat read from Orca's journal shows its pages the same way (`itemWriter.reply`), whichever agent it has: the page keeps its number while the
  reply grows. A line of another tool's page (`::persona-visual`) stays there as written, since it names a file of the computer and the bridge only reads what the chat's folder has.
- **Getting the page** (`orcahost/visual.go`). `session.visualization` looks up the item, in the transcript or by the bridge in the journal, and asks Orca, by the chat and the bare name (`agentSession.readVisual`).
  Persona opens no path itself. The chat is the one Orca lists for the session or, once it is closed, the one the bridge's book has, so a closed chat's pages can be read
  for as long as Orca keeps them.
- **Pictures** a page shows with `<img src>` from the chat's folder are put into it as data URLs (`agentSession.readVisualImage` with `sharedCopy`, which reads that
  folder only; Orca 1.4.292 and later). A large one is made smaller first, and what does not fit into 1 MiB is left out. Pictures named in CSS or by a script are not
  filled in, and nothing is loaded from the web: a page keeps the sandbox and the network rules every visualization has.
- **Colors.** A page asks for Orca's theme variables (`--background`, `--muted-foreground`, `--chart-1`…). The node gives each the value of Persona's `--p-*` token for the
  same role (`orcaTheme`), so the page follows the app's light or dark theme; the names meet nowhere else, and no color is Orca's. A client may also give its chart colors,
  `--p-chart-1` to `--p-chart-5`; without them the role colors stand in. The web gives them, lets a script read them with `getComputedStyle`, and starts the page
  again when the theme changes.
- **No page.** A page or chat Orca no longer has is `not_found` and an Orca without the method `unsupported`; the card keeps the title and offers Retry. While Orca is not
  running the refusal is `runtime_away` with the reason `orca_away_page`, and the card says to open Orca there.
- **Where only words are shown** the page is named instead: at the end of the reply for an app that does not draw the item (`visualizations`, [protocol.md](../protocol/protocol.md)
  "Pages in a reply (`visualizations`)"), for the assistant's reads of a chat and in Agents → Bots, and in a preview or notification of a reply that is a page alone.

## Registered bot endpoints (#12610)

The bot list shows only explicit manager-owned registrations in **Agents → Bots**. It does not infer bots from structured sessions, create a second transcript store, or add a `/api/v1/bots` chat API. Registration is a `bots.endpoints` entry in the manager's 0600 `manager.json` (`docs/operations/config.md`, "manager.json"); there is deliberately no browser link/add form in this phase. A registration has a stable public endpoint ID and title plus an exact machine and Orca session binding. Its public session ID is `bot_<endpoint id>:endpoint`, never Orca's structured-session identity.

Each registration is an independent `agents.Source`. The manager resolves the bound computer and uses `Machine.call`; the node alone calls Orca through `orcart.Client`. The internal `agentbot.describe`, `agentbot.history` and `agentbot.send` RPCs require an exact, unambiguous local structured-session binding. Missing, stale or duplicate bindings fail closed rather than falling back to a default bot or another session. Existing `/api/v1/agents...` routes, `agents.read` / `agents.control`, full / answer device rules, outbox, invalidation and polling are unchanged.

History comes from `agentSession.history`: stable `itemId`, `sequence`, `observedAt` and message `role` / `blocks`, with `page.window.nextCursor {epoch, sequence}` encoded as the existing API's opaque older-page cursor. `rankTimeMs` is the bound row's update time or the newest history message, whichever is later. Assistant replies are read from this history, never synthesized from a send receipt; acceptance does not mean completion. A page has the owner's words (without Orca's envelopes) and the bot's words (without `NO_REPLY` markers, leaving out quiet replies, #41189). The bot's work between two of them is one `tool-call` block, which the apps keep closed: `name` says which tools, as the apps know them, and how often, `status` and `summary` are the last step's, `input` lists what each was about. It follows the bot's words it came after, or is a message of its own after the owner's. Thinking, Orca's own notes, a subagent's rows and what a schedule or another agent wrote to the bot stay in the chat itself. A page goes back to something said, and to the call of a change, at most five reads.

For writes, the manager persists only idempotency metadata (endpoint binding, SHA-256 of the exact text, operation ID and creation time), not message text or a transcript. It does so before calling the node, and passes that operation ID as Orca's `clientOperationId`; `agentSession.send` computes the exact payload fingerprint. The same client ID and payload therefore replay after a manager/node restart, while a changed payload or binding conflicts before another write. `retryUnknown` is never set and unknown outcomes never auto-repost. A retry is always the user's explicit retry with the same client ID. The book keeps the newest 2,000 operations (four times the outbox's 500), so a client ID outlives its outbox row; only a retry after that many newer sends would get a fresh operation ID.

Registering an endpoint makes it reachable by everything that already holds personal-Agent access: full devices, and extensions granted `agents.read` (history, including what each tool call was about) or `agents.control` (sending). An Orca session is usually a coding agent with tools on that computer, so register only a session you would let those extensions instruct.

## Bots found on a computer (#16891)

Phase 2 finds Orca's bots by itself, so no `bots.endpoints` entry or copied session ID is needed, and follows a bot to each new Home Chat. Everything goes through each computer's local Orca runtime socket (`orcart`); nothing goes through Orca Cloud. Learned from Orca 1.4.274.

- **Discovery.** A node that announces `orca_bots_v1` (`nodeproto.OrcaBots`) answers `agentbot.roster`. It reads three lists, one call each (`orcahost.BotRoster`): `bots.roster` (`withoutChats`, this computer's bots only) for the bots and what each is for, `bots.list` for their open Home Chats and how many of their items wait on the owner, and `worktree.ps` for where their chats run and what they are doing. An Orca without `bots.list` is asked for each bot's `bots.chats` instead. A bot's items (`bots.items.list`: the newest question that waits, how many are open) are read while some wait, once one of its chats has done something or its Home Chat is another one, and otherwise every two minutes. The answer is `proto.OrcaBotRoster`. An Orca that is not running answers `running: false` with no bots, and one without bots (older, or Bots switched off) answers no bots, never an error card. The manager asks each connected computer that announces the capability (`extmgr/orcabots.go`) every 30 seconds, when it connects, and at once when its node says something changed (`agentbot.changed`, "What a bot's row says" below). It keeps one Agents → Bots source per bot. Its registration (`agents.DiscoveredBot`) is bound to the bot, not to a session, with a public id derived from the computer and Orca's bot id (`bot_orca-<hash>:endpoint`). A computer that does not answer keeps its bots; an Orca that is not running, or a bot that is gone, takes them away. `bots.discovery: "off"` in `manager.json` finds none.
- **What a bot's row says (#41188).** The row carries `bot` (`docs/protocol/protocol.md` "An Orca bot's row"): what the bot is doing, how many items wait on the owner and the newest question, the Agent it runs, what it is for, its computer, and the Persona session of its open Home Chat, which a client opens as any Agent's chat. The manager makes the row from the roster it read last (`extmgr/orcabots_rows.go`, `agents/bot_held.go`, `agents/bot_row.go`), so a list asks no computer.
  - The status is the first that holds. `unavailable`: the computer is offline, the bot has no Home Chat open, or its Orca stopped (a bot found there then leaves the list, one an entry registers by hand stays). `needs_you`: an item waits on the owner and is not put off until later, or one of its chats is stopped on an approval or a question. `working`: one of the chats in the bot's home folder works, the runs it starts by itself included. Then `paused`, then `idle`.
  - `previewText` is Orca's `lastAssistantMessage` of the Home Chat and `ask` the first decision of the newest question that waits, each as one line without Markdown. A reply of just `NO_REPLY` says nothing, so the words before it stay: Orca then leaves the row without words (older ones show the marker), and the node reads them from the chat's own history, once for each change of the chat. `rankTimeMs` is when the Home Chat's state last changed (`stateStartedAt`): Orca also moves the chat's own update time for things nobody said.
  - A question the owner answered in Persona waits on them no more once the bot has the answer (#41425), although Orca lists it until the bot has recorded the answer on its item, a turn later or never. The roster leaves out what the bridge has kept as answered ("Kept over a restart" below), so a node that starts again is right at once. A question handed back, one whose answer did not arrive, and the item's next question wait as any does.
  - `sessionId` comes from the chats the bridge lists (`PublishChats`), so it is left out while the computer runs another engine or no Orca.
  - **Changes.** The bridge compares what its chats say of the bots at each refresh (1.5 seconds) and what the bots' own list says at each read (20 seconds; at once when a bot comes to rest, since it may have left a question, and when one of its chats is opened or closed, #50238), and sends `agentbot.changed` when a row would read differently, not for each line a bot at work writes. The manager reads the roster, compares, and tells the apps of the bots that changed and no other. Without a bridge, or with an older node, a change shows at the next 30-second look.
- **Hand-written endpoints keep working.** An entry may now bind `bot_id` instead of `session_id` (exactly one of the two), and is then followed to new Home Chats too; its row carries `bot` as well, under the entry's own title, also with discovery off. One that binds `session_id` has no `bot`. A bot that an entry already registers, by its bot or by its current Home Chat's session, gets no second source.
- **Following Home Chat resets.** `agentbot.describe`, `agentbot.history` and `agentbot.send` take `bot_id`. The node resolves the bot's open Home Chat (`bots.chats`; a closed earlier Home Chat is never it, nor the one somebody the bot is shared with has, `homeOf`) on every call, and a page names the session it was read from. A send stays pinned. The manager resolves the chat, fixes the operation for that exact session in the operation book (`BotSource.binding`), and sends `bot_id` together with that `session_id`. If the bot has started a new Home Chat in between, the node answers `conflict` and writes nothing. The same clientId then conflicts in the book too, so a retry never follows the bot into a chat the user has not seen. A new message goes to the new chat.
- **Items as cards.** While the machine's engine is Orca, the bridge reads the bots every 20 seconds, off its session refresh (`node/agentexec/termhost/orcahost/bots.go`). An item with status `needs_you` and an open question becomes one question card (`orcaitem_<hash>`, from the item and the question's event). The card lives on the Persona session of the chat the item was raised in, also while the bridge lists that chat closed (an earlier Home Chat from its book, "Structured sessions" above): a closed chat folds under the bot's open Home Chat, whose chat shows the card too. Only when no list has that chat does the card go on the open Home Chat (#50238, "Where a question waits" below). Its questions are the ask's decisions, with their quick replies and multi-select. A reply the bot recommends carries "(Recommended)", the mark the agents put on theirs, which every client shows as "Recommended" (a question's `recommend` would say that the assistant recommends it); the bot gets its own label back. The item's title and the ask's context (Markdown, the bot's words) sit above the first question. The card is taken down when the item no longer waits on that question. A card answered on the phone goes to the bot as described next. A card handed back, or left until the hook timeout, is not offered again for that question; Orca's own panel still has it. The card stays one Needs you question for the owner. It is not delegated and not routed to an assistant conversation, because its answer reaches the bot as the owner's own words.
- **Where a question waits (#50238).** A bot's row names what waits on the owner and the chat to open for each (`waiting`): its items that need the owner, and its chats that stand on an approval or a question. The roster and the bridge use one rule for the session (`cardSession`), so a client that opens it finds the card.
  - An entry names its chat only as the title policy of the cards lets it (`assistant.Service.TitlePolicy`, #50636). The manager asks when it makes the row (`agents.HeldBots`), again at each look, and at once when the folder rules of the computer change, also while that computer is away. Where the policy keeps the title back or cannot tell, `chatTitle` alone is left out. It asks about the chat the question was raised in, which is not always the one that has the card: a question from a chat no list has goes on the open Home Chat. The roster says which chat it is from (`raised_in`, its session) and where that runs (`raised_folder`), each as far as the node knows. A chat that a list has is judged by what the list says of it, as its card is; one that no list has, by its folder; with neither known there is no title. An older node says neither, so only a question outside the Home Chat has one there.
  - An item without a question has no card, and neither can an approval be answered from here on an Orca that takes answers only in its own apps. Both say `only_in_orca`.
  - The hub takes a card for the same one only under the same id on the same session. So the bridge keeps each card's id and session with the question ("Kept over a restart" below) and asks for exactly that card after a restart, even if the chat was closed meanwhile: the owner may have answered it. A question whose chat is listed later moves there as a new card, once the hub has said how the first one ended.
  - A question whose card was handed back or ran out is not put up again. Its entry then says `only_in_orca`: the roster knows it of an item from what the bridge keeps of the questions, and of a chat from the bridge itself.
  - **A blocked home folder.** The node leaves out of its answers what the chats of such a bot say and which sessions they are (`orcahost/bots_withheld.go`, `agents.WithoutBlockedChats`), by the check it makes for every session. That goes for the calls that say how a bot is doing (`agentbot.roster`, `agentbot.describe`). Every other call about it is refused (next). `home_session_id` is then `withheld`: the bot has a Home Chat, and not which (one that an entry binds is the exception, next). The manager makes the same check (`devices.Devices.BlocksAgentSession`) of all it is told and of what it keeps, for an older node and for an answer that was on its way when the rule was set. What it leaves out it does not keep either, so a lifted rule shows nothing until the computer is read again, which is once its node has the new rules.
  - **A blocked bot is handled in Orca only (#51007).** `docs/protocol/protocol.md` ("A bot in a blocked folder") says what is refused and what a client sees. It is decided where the source is, twice.
    - *On the computer*, at the entry of every call (`node.orcaBotCall`), so whichever engine or list has the session. A call about a bot goes by where the bot lives (`orcahost.NodeBots.refuse`), read from Orca when no roster has said it yet. A call about a session goes by the bridge's book and what it lists (`orca.BlockedBotChat`): a chat that is or was the bot's, by either of its ids, and a run in the bot's home folder. The book answers while Orca is closed and after a restart too. A session that is no bot's is judged as before.
    - *In the manager*, by its own rules, for a computer that is away, for an older node, and before anything is looked up or kept (`devices.refuseBlockedBot`, `agents.BotSource.refused`). It knows a chat as a bot's from the lists it has had of that computer, which it keeps in the setting `bot_chats/<machine id>` (`devices.botChats`). A chat that was archived, or has a held message, from before that was kept is in no list while its bot is blocked. So the manager asks the computer about those by their ids (`sessions.bots`, `orca.AboutChats`), and the answer is kept too. The node goes by its book of chats, which says of an open chat that it is nobody's once all the bots' lists have been read without it (`orcahost.nobodysOf`), and no longer once one of those lists has it, also after it was closed (`orca.Book.OfBots`). As long as neither is known of a chat that the archive has from Orca in a blocked folder, nobody is given it (`devices.UnknownOwners`, `fleetinventory.Withheld`), and a task that has it tells no word of it (`fleetinventory.TaskVisibility`). Records of archived chats are not changed. For bots found or bound by hand, what the computer said last holds as long as a rule there may be the reason (`agents.HeldBots.blocksBot`), since only the computer can follow links.
    - A chat that an entry binds is judged by the bot that Orca lists it of (`NodeBots.owner`) and by its own folder. `agentbot.describe` says so with `blocked` and `bot_id`. The manager knows Home Chats from the roster. It asks about any other bound chat, such as a side chat, when it reads the computer's bots (`agents.Service.AskBots`), and tells the apps once for each change (`RetoldBots`).
    - *In the bridge*, for an answer to a card (`Bridge.refusesBot`, asked when the answer comes and before a kept one is sent again): it is dropped and the question is left to Orca. A bridge that has just started waits up to a minute for the rules (`rulesUnknown`) before it sends an answer it kept over the restart.
    - The hub keeps nothing of such a chat (`sessioncache.BotChatsGone`): a page from before would answer for a computer that is away.
  - **A blocked Home Chat that an entry binds.** An entry that binds `session_id` is told from a found bot by that id alone, so the id of a blocked Home Chat goes back to the manager that has named it, and to no other. The manager names what it binds on that computer with each roster it asks for (`bound`, `proto.OrcaBotRosterRequest`), and the node says that it went by it (`bound: true`), so `withheld` is then none of them. Nothing else of the bot is told.
    - An older manager does not say `bound`. The node counts a chat as named once that manager has read it by its session id, which it does every minute with each chat an entry binds. A manager that starts gets two minutes for that (`managerBinds`). Until then it is told nothing of a bot whose Home Chat is blocked and not named, or it would list the bot a second time.
    - What the node learns that way is of the manager that asks now, and of no other. Another epoch, higher or lower, is another manager, and so is one that asks for a roster without `bound` after one that said it: a manager from before v0.25.0 says no epoch, and one that goes on with a database put back can say the last one's again. A call whose connection is over counts for nothing, since the node lets go of a connection before it serves the next. Two older managers in a row that say the same epoch, or none, are one to it.
    - An older node may withhold the id without `bound: true`. The manager then leaves out each such bot on a computer where an entry binds a session (`agents.LeaveOutUnsure`), since nobody can tell which one is bound.
  - A card names its bot (`interaction.bot`), so the Inbox can say who asks and in which chat. The node believes only its built-in bridge about that. The manager puts the bot of the session's row there, which also covers cards of an older node. The title comes from the title policy of all cards alone, asked anew each time a card is told or read (`fleetinventory.NameCardBot`, #50569); where it gives none, the card has a generic title or none. The manager keeps with each card what it called the chat when the hub was told last (`cardbook.Book.NoteNamed`), and tells a waiting card again when it would call it something else (`Renamed`, #50482), be it for the row or for the policy: that card alone, once, without a push. The card it holds stays as the node asked it.
- **A bot's chats (#50238).** `agentbot.chats`, `agentbot.chat.open` and `agentbot.chat.start` (`orcahost/botchats.go`) list a bot's chats, open a closed one again and start a new one. The roster says `chats: true` while the bridge runs, since only then is a chat a session a client can open. `docs/protocol/protocol.md` ("A bot's chats") has the client API.
  - *The list* is `bots.chats` with the closed ones, each with the session the bridge lists it under. Orca leaves out the runs a bot starts by itself, so they come from the node's sessions that carry the bot's mark.
  - *What Orca offers* it says nowhere. `bots.session.start` and `bots.chats.open` are asked once per runtime for a bot that is not there: `bot_not_found` means the method exists, and nothing can come of the call. An Orca without them (`bots.chats.open` came after 1.4.272) offers less.
  - *A new chat* is Orca's own New chat for the bot's owner, never an ordinary Agent started in the bot's folder. Measured on 1.4.327: Orca answers with a chat of the bot nobody has written in when there is one, else makes one; `newChatId` is looked at only for people the bot is shared with, so for the owner it guards nothing; four starts at once made four chats.
  - *One request, one chat.* So Persona sees to that. The manager stores the request with the chats the bot had before it, then the chat it led to (`agents/bot_chats.go`, setting `agents.bot.chat_starts`, the newest 500, no words of anybody's). The node lets a bot's starts through one after another, remembers what came of each, and finishes one whose asker went away.
  - *Nothing is made on a guess.* When it is not known whether an earlier try made a chat, the bot's chats are read first. If nobody has written in any chat that is new since the request, the newest of them is the one. If somebody has, it cannot be told, and the answer is `bot_chat_unresolved`. Chats that other requests led to are known and left out. A computer that is away takes its bots' rows along, so the manager looks up what a request led to before it looks for the bot: 404 is only for a request that was never tried.
  - *Listed at once.* A chat opened or started here is kept apart from the bot's runs in the first list that has it, and the call is answered after the hub has that list.
- **How an answer reaches the bot** (#41191, `orcahost/bots_answer.go`). Its text is Orca's own format: a label, labels joined by ", ", own words, or for several decisions one line each, `<question line> → <answer>`.
  - *The comment.* An Orca that takes it gets the owner's comment, `bots.items.owner.comment` with `questionId` and the card's id as `requestId`, and wakes the bot. On the local runtime socket the caller is always `local-cli`, and from Orca 1.4.272 `bots.items.owner.*` refuses that caller with `invalid_argument` and "Only your owner changes items this way, in Orca." The bridge remembers the refusal for the runtime that gave it (`runtimeId`, new each time Orca starts) and tries the comment again on the next one.
  - *The chat.* The answer then goes into the chat the item was raised in, or into the bot's open Home Chat when that one is closed. That is looked up when the answer comes: a chat closed when the card was made and open by then gets it. Orca itself moves nothing (measured on 1.4.327): after a reset the item stays with the chat that raised it, `wasHome`, and still waits there. The answer is sent as the owner's message (`agentSession.send`, queued behind a running turn): `Item <number> “<title>”:`, then the question's line and the answer, in the item's language. Orca tells its bots to record an answer given in chat on the item, which then leaves Needs you. Delivered means Orca took the message, not that the bot has dealt with it.
  - *Once.* The operation id is made from the card's id alone (its time part is always 0), so it is the same after a retry, a node restart or days later, and Orca replays it. Orca keeps a receipt of every message it took for as long as it keeps the chat, looks it up in whichever chat the id comes again, and does not look at how old the id is (`agentSession.send` in 1.4.272 to 1.4.322; other methods refuse an unknown id over 24 hours old with `agent_session_operation_expired`). While Orca does not say whether it took the message, the next reads send that same operation again, three times in all.
  - *Not delivered.* An answer Orca refused, one given while Orca was stopped or the bot had no open chat, and one whose outcome stays unknown bring the question back as a card of its own (the hash then includes the attempt), whose first line says why the bot did not get the last answer. While Orca is stopped its cards are taken down, and the bridge keeps what it knows of each question until it can read the bots again. A card taken down has ended only when the hub says how: an answer the owner gave a moment before still counts.
  - *Kept over a restart.* What the bridge knows of a question is in `<user cache>/persona/orca/bot-questions.json` (0600), next to its book of chats: its card's id and the session that is on, how often it was asked, whether it is settled and the bot has the answer, why the bot did not get the last answer, and an answer from before it is sent until it is settled. So a node that starts again asks under the card's right id (the hub refuses one that has ended), sends a message Orca had not confirmed as the same operation, and brings the question back as "not clear" when the node stopped while Orca had the answer as a comment. An entry goes when the item stops waiting on the question or the bot is removed; without the file only this memory is lost.
- **Automatic runs fold.** Sessions a bot runs on its own in its home folder or below it fold under its open Home Chat as side sessions (`parent_agent_id`, `linkOrcaBotRuns` in the node's session list). These are Look around, Tidy-up and its earlier Home Chats. The bot's other open chats, subagents, sessions that already name a parent, and sessions anywhere else are left alone, as is everything while the Home Chat is not listed. A Home Chat a reset has just opened is listed from Orca's tabs before its first turn, and the fold moves to it at once, on the word of its row: the bots' list still names the one before (#50238). The open Home Chat never folds, and no open chat folds under a closed one. A chat that is new in a bot's folder has the tabs read in the same refresh, because only they tell a new Home Chat from a run and say that the one before is closed. When a chat of a bot was opened or closed, that refresh also asks Orca for this bot's chats before it lists anything (`recheckBots`, #50482): which is the Home Chat, which the bot started by itself, and which have a name. It waits a second at most, and the read of all bots makes up for one that fails. A read of all bots that began before such a change is dropped, as it would undo it; and when one ends meanwhile, the refresh reads this bot's chats again, so that neither undoes the other (#50569). Earlier Home Chats, which the bridge lists closed, fold under it like the runs. Workers the bot dispatches run in other folders and stay ordinary sessions.
- **Bot chats in the session list (#42034).** Every session row of a bot carries `"bot": {"id": "<bot id>", "name": "<bot name>", "home": true|false}` on both full and bounded summary rows (`proto.BotRef`); non-bot sessions omit `"bot"`. Only the bot's open Home Chat has `home: true`; side chats, automatic runs and earlier Home Chats carry `home: false`. `"untitled": true` is there when nobody has named the chat ("Names" above). The mark follows the bot to a new Home Chat on reset, updates immediately when renamed in `worktree.ps` (and on closed rows in `orcahost/names.go`), and stands between 20-second reads of the bots' list and while Orca is not running from the bridge's book (`orca/book.go`, `orca/closedrow.go`). Claude transcripts listed off disk in a bot's home folder inherit `home: false` and clear guessed `asks` in `orcahost.LinkBotRuns` (falling back to listed Home Chat book rows while Orca is away) and `transcripttail.QuietAsks`. A bot chat never turns `unread` on a finished turn by itself, never sets `unseen_result`, and never sets `asks` or `awaits_reply`; `needs_you` comes solely from pending interactions or `status: "blocked"`, while an explicit manual unread mark (`runtime_marked_unread`) still stands (`docs/protocol/agent-states.md`, "Bot chats (#42034)"). Finished-turn pushes for a bot chat fire only when the owner's own message started that turn (`donealert.BotTurnOwnerPrompted` through `turnread.OwnerPrompted`); item/card pushes are unchanged.
- **Assistant tools.** `orca_bot_list`, `orca_bot_read` and `orca_bot_send` (`extmgr/orcabots.go`, descriptions in `server/internal/prompts/mcp/orca/`) are listed to the assistant's conversations only after a bot was found. They read the roster, items and recent Home Chat words live through the same node calls. A send goes through the bot's source and its operation book; accepted is not answered, and the reply is read back later. Both reads change nothing.

Discovered bots are reachable through the same `/api/v1/agents…` routes, scopes and device rules as registered endpoints ("Registered bot endpoints" above): full devices, and extensions granted `agents.read` or `agents.control`. A bot usually runs with full access on its computer, so switch discovery off where those extensions should not reach one.
